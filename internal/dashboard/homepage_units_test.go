package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

type homepageUnitsLink struct {
	Href   string `json:"href"`
	Text   string `json:"text"`
	Target string `json:"target"`
	Rel    string `json:"rel"`
}

func homepageUnitsItem(id int, kind, title, issue, status string) map[string]any {
	item := map[string]any{
		"id":     id,
		"kind":   kind,
		"title":  title,
		"status": status,
	}
	if issue != "" {
		item["issue"] = issue
	} else {
		item["issue"] = nil
	}
	return item
}

func homepageUnitsUnit(id int, project, status string) map[string]any {
	issue := ""
	if project != "" {
		issue = fmt.Sprintf("%s#%d", project, id)
	}
	return map[string]any{
		"project": project,
		"item": homepageUnitsItem(
			id,
			"unit",
			fmt.Sprintf("Unit %d title", id),
			issue,
			status,
		),
		"session":       fmt.Sprintf("engineer-%d", id%2+1),
		"session_role":  "assignee",
		"status_at":     "2026-12-17T09:00:00+08:00",
		"usual_seconds": 3600,
		"usual_count":   5,
		"blocked":       []any{},
		"waits":         []any{},
	}
}

func homepageUnitsTask(project string, id int, units []any) map[string]any {
	landed := 0
	for _, value := range units {
		unit, ok := value.(map[string]any)
		if !ok {
			continue
		}
		item, ok := unit["item"].(map[string]any)
		if ok && item["status"] == "Landed" {
			landed++
		}
	}
	return map[string]any{
		"project": project,
		"item": homepageUnitsItem(
			id,
			"task",
			fmt.Sprintf("Task %d", id),
			fmt.Sprintf("%s#%d", project, id),
			"In progress",
		),
		"owner":        "architect",
		"summary":      "",
		"waits":        []any{},
		"units":        units,
		"total_units":  len(units),
		"landed_units": landed,
		"all_units":    units,
	}
}

func homepageUnitsFinished(project string, id int, status, endedAt string) map[string]any {
	return map[string]any{
		"project": project,
		"item": homepageUnitsItem(
			id,
			"unit",
			fmt.Sprintf("Finished unit %d", id),
			fmt.Sprintf("%s#%d", project, id),
			status,
		),
		"ended_at": endedAt,
		"task":     nil,
	}
}

func homepageUnitsData(tasks, rootUnits, finished []any) map[string]any {
	return map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting":  []any{},
		"active": map[string]any{
			"tasks": tasks,
			"units": rootUnits,
		},
		"anomalies": []any{},
		"stats":     []any{},
		"finished":  finished,
		"decisions": []any{},
		"sessions":  []any{},
	}
}

// TestHomepageUnitsColumnsStatusMappingAndCounts checks all columns, exact
// status mapping for active and finished entries, headers/counts and colors.
func TestHomepageUnitsColumnsStatusMappingAndCounts(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	activeStatuses := []string{
		"Dispatched", "Reopened", "Created",
		"Returned", "In progress",
		"Submitted",
		"Boarded", "Unboarded", "Approved",
		"Mystery",
	}
	units := make([]any, 0, len(activeStatuses))
	for i, status := range activeStatuses {
		units = append(units, homepageUnitsUnit(i+1, "example/app", status))
	}
	task := homepageUnitsTask("example/app", 9, units)
	finished := []any{
		homepageUnitsFinished("example/app", 101, "Landed", "2026-12-16T10:00:00+08:00"),
		homepageUnitsFinished("example/app", 102, "Completed", "2026-12-16T11:00:00+08:00"),
		homepageUnitsFinished("example/app", 103, "Withdrawn", "2026-12-16T12:00:00+08:00"),
		homepageUnitsFinished("example/app", 104, "GhostStatus", "2026-12-16T13:00:00+08:00"),
		homepageUnitsFinished("example/app", 105, "Submitted", "2026-12-16T14:00:00+08:00"),
	}
	renderValue(t, ctx, homepageUnitsData([]any{task}, nil, finished), "example/app")

	columns := evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#units .unit-column")).map((el) => el.dataset.column || "")`)
	wantColumns := []string{"queued", "in-progress", "in-review", "ready-to-land", "done", "other"}
	if !slices.Equal(columns, wantColumns) {
		t.Fatalf("unit columns = %v, want %v", columns, wantColumns)
	}
	headers := map[string]struct {
		label string
		count string
		ids   []string
	}{
		"queued":        {"Queued", "3", []string{"1", "2", "3"}},
		"in-progress":   {"In progress", "2", []string{"4", "5"}},
		"in-review":     {"In review", "2", []string{"6", "105"}},
		"ready-to-land": {"Ready to land", "3", []string{"7", "8", "9"}},
		"done":          {"Done, last 7 days", "3", []string{"103", "102", "101"}},
		"other":         {"Other", "2", []string{"10", "104"}},
	}
	for key, want := range headers {
		columnSel := fmt.Sprintf(`#units [data-column="%s"]`, key)
		if got := queryText(t, ctx, columnSel+" > h3 .column-label"); got != want.label {
			t.Errorf("%s column label = %q, want %q", key, got, want.label)
		}
		if got := queryText(t, ctx, columnSel+" > h3 .column-count"); got != want.count {
			t.Errorf("%s column count = %q, want %q", key, got, want.count)
		}
		if got := attrValues(t, ctx, columnSel+" .unit-card", "id"); !slices.Equal(got, want.ids) {
			t.Errorf("%s column card ids = %v, want %v", key, got, want.ids)
		}
	}
	if got := attrValues(t, ctx, `#units [data-column="queued"] .unit-card`, "status"); slices.Contains(got, "Mystery") || slices.Contains(got, "GhostStatus") {
		t.Errorf("unknown statuses in Queued column: %v", got)
	}

	colors := evalValue[map[string]map[string]string](t, ctx, `(() => {
		const vars = {
			queued: "--column-queued",
			"in-progress": "--column-in-progress",
			"in-review": "--column-in-review",
			"ready-to-land": "--column-ready",
			done: "--column-done",
			other: "--column-other",
		};
		const probe = document.createElement("span");
		document.body.append(probe);
		const out = {};
		for (const [key, name] of Object.entries(vars)) {
			const header = document.querySelector('#units [data-column="' + key + '"] > h3');
			const card = document.querySelector('#units [data-column="' + key + '"] .unit-card:not(.warn)');
			probe.style.color = "var(" + name + ")";
			const expected = getComputedStyle(probe).color;
			out[key] = {
				expected,
				header: header ? getComputedStyle(header).color : "",
				border: header ? getComputedStyle(header).borderBottomColor : "",
				card: card ? getComputedStyle(card).borderLeftColor : "",
			};
		}
		probe.remove();
		return out;
	})()`)
	distinct := map[string]bool{}
	for key, got := range colors {
		if got["header"] == "" || got["header"] == "rgba(0, 0, 0, 0)" || got["header"] == "transparent" {
			t.Errorf("%s column header color = %q", key, got["header"])
		}
		if got["header"] != got["expected"] || got["border"] != got["expected"] || got["card"] != got["expected"] {
			t.Errorf("%s column colors = %v, want header/border/card %q", key, got, got["expected"])
		}
		distinct[got["header"]] = true
	}
	if len(distinct) != 6 {
		t.Errorf("column header colors are not distinct by column: %v", colors)
	}

	// Without unknown statuses, the Other column is omitted.
	knownUnits := units[:9]
	renderValue(t, ctx, homepageUnitsData(
		[]any{homepageUnitsTask("example/app", 9, knownUnits)},
		nil,
		finished[:3],
	), "example/app")
	columns = evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#units .unit-column")).map((el) => el.dataset.column || "")`)
	if !slices.Equal(columns, []string{"queued", "in-progress", "in-review", "ready-to-land", "done"}) {
		t.Errorf("columns without unknown statuses = %v, want five columns", columns)
	}
	if got := countNodes(t, ctx, `#units [data-column="other"]`); got != 0 {
		t.Errorf("Other column count without unknown statuses = %d, want 0", got)
	}
}

// TestHomepageUnitsActiveOrderingAndDoneOrdering checks display-order and id
// tie-breaks for active columns and newest-ended/project/id ordering for Done.
func TestHomepageUnitsActiveOrderingAndDoneOrdering(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	rootUnits := []any{
		homepageUnitsUnit(20, "example/app", "Dispatched"),
		homepageUnitsUnit(3, "example/app", "Dispatched"),
		homepageUnitsUnit(15, "example/app", "Reopened"),
		homepageUnitsUnit(4, "example/app", "Created"),
		homepageUnitsUnit(100, "example/app", "Returned"),
		homepageUnitsUnit(8, "example/app", "In progress"),
		homepageUnitsUnit(1, "example/app", "In progress"),
		homepageUnitsUnit(30, "example/app", "Boarded"),
		homepageUnitsUnit(12, "example/app", "Boarded"),
		homepageUnitsUnit(9, "example/app", "Unboarded"),
		homepageUnitsUnit(2, "example/app", "Approved"),
	}
	invalid := homepageUnitsFinished("c/proj", 7, "Landed", "")
	finished := []any{
		homepageUnitsFinished("b/proj", 1, "Landed", "2026-12-16T12:00:00+08:00"),
		homepageUnitsFinished("a/proj", 5, "Completed", "2026-12-16T12:00:00+08:00"),
		homepageUnitsFinished("a/proj", 2, "Withdrawn", "2026-12-16T12:00:00+08:00"),
		homepageUnitsFinished("b/proj", 9, "Landed", "2026-12-16T10:00:00+08:00"),
		invalid,
	}
	renderValue(t, ctx, homepageUnitsData(nil, rootUnits, finished), "")

	wantByColumn := map[string][]string{
		"queued":        {"3", "20", "15", "4"},
		"in-progress":   {"100", "1", "8"},
		"ready-to-land": {"12", "30", "9", "2"},
	}
	for key, want := range wantByColumn {
		if got := attrValues(t, ctx, fmt.Sprintf(`#units [data-column="%s"] .unit-card`, key), "id"); !slices.Equal(got, want) {
			t.Errorf("%s column order = %v, want %v", key, got, want)
		}
	}
	gotDone := evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll('#units [data-column="done"] .unit-card')).map((el) => (el.dataset.project || "") + ":" + (el.dataset.id || ""))`)
	wantDone := []string{"a/proj:2", "a/proj:5", "b/proj:1", "b/proj:9", "c/proj:7"}
	if !slices.Equal(gotDone, wantDone) {
		t.Errorf("Done column order = %v, want %v", gotDone, wantDone)
	}
}

// TestHomepageUnitsCollapseLimitAndSummary checks the 5-card limit and the
// collapse summary remaining count and per-status counts.
func TestHomepageUnitsCollapseLimitAndSummary(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	inProgress := make([]any, 0, 6)
	for id := 11; id <= 16; id++ {
		inProgress = append(inProgress, homepageUnitsUnit(id, "example/app", "In progress"))
	}
	review := make([]any, 0, 5)
	for id := 21; id <= 25; id++ {
		review = append(review, homepageUnitsUnit(id, "example/app", "Submitted"))
	}
	rootUnits := append(inProgress, review...)

	doneStatuses := []struct {
		id     int
		status string
		ended  string
	}{
		{1, "Landed", "2026-12-17T09:00:00+08:00"},
		{2, "Completed", "2026-12-17T08:00:00+08:00"},
		{3, "Withdrawn", "2026-12-17T07:00:00+08:00"},
		{4, "Landed", "2026-12-17T06:00:00+08:00"},
		{5, "Completed", "2026-12-17T05:00:00+08:00"},
		{6, "Withdrawn", "2026-12-17T04:00:00+08:00"},
		{6, "Landed", "2026-12-17T03:00:00+08:00"},
	}
	finished := make([]any, 0, len(doneStatuses))
	for i, entry := range doneStatuses {
		finished = append(finished, homepageUnitsFinished("example/app", 100+entry.id+i, entry.status, entry.ended))
	}
	renderValue(t, ctx, homepageUnitsData(nil, rootUnits, finished), "example/app")

	inProgressSel := `#units [data-column="in-progress"]`
	if got := attrValues(t, ctx, inProgressSel+` > .unit-card`, "id"); !slices.Equal(got, []string{"11", "12", "13", "14", "15"}) {
		t.Errorf("first in-progress cards = %v, want 5 cards", got)
	}
	collapseSel := inProgressSel + ` details[data-key="units-collapse:in-progress"]`
	if got := countNodes(t, ctx, collapseSel); got != 1 {
		t.Fatalf("in-progress collapse details = %d, want 1", got)
	}
	if got := attrValues(t, ctx, collapseSel+" .unit-card", "id"); !slices.Equal(got, []string{"16"}) {
		t.Errorf("collapsed in-progress cards = %v, want [16]", got)
	}
	if got := queryText(t, ctx, collapseSel+" > summary"); got != "1 more: 1 In progress" {
		t.Errorf("in-progress collapse summary = %q", got)
	}
	if got := queryText(t, ctx, inProgressSel+" > h3 .column-count"); got != "6" {
		t.Errorf("in-progress column count = %q, want 6", got)
	}

	reviewSel := `#units [data-column="in-review"]`
	if got := countNodes(t, ctx, reviewSel+" > .unit-card"); got != 5 {
		t.Errorf("in-review visible cards = %d, want 5", got)
	}
	if got := countNodes(t, ctx, reviewSel+" details"); got != 0 {
		t.Errorf("in-review collapse details = %d, want 0 for 5 cards", got)
	}

	doneSel := `#units [data-column="done"]`
	if got := countNodes(t, ctx, doneSel+" > .unit-card"); got != 5 {
		t.Errorf("Done visible cards = %d, want 5", got)
	}
	doneCollapse := doneSel + ` details[data-key="units-collapse:done"]`
	if got := countNodes(t, ctx, doneCollapse); got != 1 {
		t.Fatalf("Done collapse details = %d, want 1", got)
	}
	if got := countNodes(t, ctx, doneCollapse+" .unit-card"); got != 2 {
		t.Errorf("Done collapsed cards = %d, want 2", got)
	}
	if got := queryText(t, ctx, doneCollapse+" > summary"); got != "2 more: 1 Landed, 1 Withdrawn" {
		t.Errorf("Done collapse summary = %q, want remaining and per-status counts", got)
	}
	if got := queryText(t, ctx, doneSel+" > h3 .column-count"); got != "7" {
		t.Errorf("Done column count = %q, want 7", got)
	}
	if got := countNodes(t, ctx, `#units [data-column="queued"] details`); got != 0 {
		t.Errorf("empty queued column collapse details = %d, want 0", got)
	}
}

// TestHomepageUnitsCollapseOpenPersistence checks the stable collapse key keeps
// its open state and focus after a refresh replaces the section content.
func TestHomepageUnitsCollapseOpenPersistence(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	units := make([]any, 0, 6)
	for id := 1; id <= 6; id++ {
		units = append(units, homepageUnitsUnit(id, "example/app", "In progress"))
	}
	data := homepageUnitsData(nil, units, nil)
	renderValue(t, ctx, data, "example/app")

	before := evalValue[struct {
		Key         string `json:"key"`
		FocusKey    string `json:"focusKey"`
		Open        bool   `json:"open"`
		ActiveFocus string `json:"activeFocus"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#units details[data-key="units-collapse:in-progress"]');
		const summary = details ? details.querySelector(":scope > summary") : null;
		if (details) details.open = true;
		if (summary) summary.focus();
		return {
			key: details ? (details.dataset.key || "") : "",
			focusKey: summary ? (summary.dataset.focusKey || "") : "",
			open: Boolean(details && details.open),
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
		};
	})()`)
	if before.Key != "units-collapse:in-progress" || before.FocusKey != "units-collapse:in-progress" {
		t.Fatalf("collapse key/focus = %+v", before)
	}
	if !before.Open || before.ActiveFocus != "units-collapse:in-progress" {
		t.Fatalf("collapse initial open/focus = %+v", before)
	}

	lastUnit := units[5].(map[string]any)
	lastUnit["item"].(map[string]any)["title"] = "Changed collapsed title"
	renderValue(t, ctx, data, "example/app")

	after := evalValue[struct {
		Open        bool   `json:"open"`
		ActiveFocus string `json:"activeFocus"`
		Title       string `json:"title"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#units details[data-key="units-collapse:in-progress"]');
		const card = details ? details.querySelector('.unit-card[data-id="6"] .title') : null;
		return {
			open: Boolean(details && details.open),
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
			title: card ? (card.textContent || "") : "",
		};
	})()`)
	if after.Title != "Changed collapsed title" {
		t.Errorf("re-rendered collapsed title = %q, want changed content", after.Title)
	}
	if !after.Open {
		t.Error("collapse details closed after re-render")
	}
	if after.ActiveFocus != "units-collapse:in-progress" {
		t.Errorf("focus key after re-render = %q, want units-collapse:in-progress", after.ActiveFocus)
	}
}

// TestHomepageUnitsStructuredBlockedAndProseIgnored checks dependency targets
// come from structured blocked[].item, null-item falls back to text, and prose
// is never parsed for issue numbers.
func TestHomepageUnitsStructuredBlockedAndProseIgnored(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	structured := homepageUnitsUnit(30, "example/app", "Dispatched")
	structured["blocked"] = []any{map[string]any{
		"kind": "dependency",
		"text": "waiting for example/app#999 (Unit 888) to land",
		"item": homepageUnitsItem(17, "unit", "Target unit title", "example/app#17", "In progress"),
	}}
	nullItem := homepageUnitsUnit(31, "example/app", "Dispatched")
	nullItem["blocked"] = []any{map[string]any{
		"kind": "dependency",
		"text": "waiting for example/app#42 to land",
		"item": nil,
	}}
	pending := homepageUnitsUnit(32, "example/app", "Dispatched")
	pending["blocked"] = []any{map[string]any{
		"kind": "pending",
		"text": "Waiting for a decision: Deploy?",
		"item": nil,
	}}
	noIssueTarget := homepageUnitsUnit(33, "example/app", "Dispatched")
	noIssueTarget["blocked"] = []any{map[string]any{
		"kind": "dependency",
		"text": "waiting for example/app#77",
		"item": homepageUnitsItem(20, "unit", "Structured no issue", "", "In progress"),
	}}
	normal := homepageUnitsUnit(34, "example/app", "In progress")

	renderValue(t, ctx, homepageUnitsData(nil, []any{structured, nullItem, pending, noIssueTarget, normal}, nil), "example/app")
	for _, id := range []string{"30", "31", "32", "33", "34"} {
		expandUnitCard(t, ctx, fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id))
	}

	structuredRow := `#units .unit-card[data-id="30"] .blocked-row`
	link := evalValue[homepageUnitsLink](t, ctx, fmt.Sprintf(`(() => {
		const a = document.querySelector(%s);
		if (!a) return { href: "", text: "", target: "", rel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
		};
	})()`, jsLiteral(structuredRow+" a.issue-link")))
	if link.Href != "https://github.com/example/app/issues/17" {
		t.Errorf("structured blocked href = %q, want issue 17", link.Href)
	}
	if link.Text != "example/app#17" {
		t.Errorf("structured blocked link text = %q", link.Text)
	}
	if link.Target != "_blank" || !strings.Contains(link.Rel, "noopener") {
		t.Errorf("structured blocked link target=%q rel=%q", link.Target, link.Rel)
	}
	rowText := queryText(t, ctx, structuredRow)
	for _, want := range []string{"blocked", "example/app#17", "Target unit title"} {
		assertContains(t, rowText, want, "structured blocked row")
	}
	for _, unwanted := range []string{"999", "888", "waiting for"} {
		assertNotContains(t, rowText, unwanted, "structured blocked row ignores prose")
	}
	if got := countNodes(t, ctx, `#units .unit-card[data-id="30"] .timing`); got != 0 {
		t.Errorf("blocked card timing count = %d, want 0 (blocked state shown instead)", got)
	}

	nullRow := `#units .unit-card[data-id="31"] .blocked-row`
	if got := queryText(t, ctx, nullRow+" .blocked-text"); got != "waiting for example/app#42 to land" {
		t.Errorf("null-item fallback text = %q", got)
	}
	if got := countNodes(t, ctx, nullRow+" a"); got != 0 {
		t.Errorf("null-item blocked row anchors = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#units a[href*="/issues/42"]`); got != 0 {
		t.Errorf("prose issue 42 was linked: %d anchors", got)
	}

	pendingRow := `#units .unit-card[data-id="32"] .blocked-row`
	if got := queryText(t, ctx, pendingRow+" .blocked-text"); got != "Waiting for a decision: Deploy?" {
		t.Errorf("pending fallback text = %q", got)
	}
	if got := countNodes(t, ctx, pendingRow+" a"); got != 0 {
		t.Errorf("pending blocked row anchors = %d, want 0", got)
	}

	noIssueRow := `#units .unit-card[data-id="33"] .blocked-row`
	noIssueText := queryText(t, ctx, noIssueRow)
	for _, want := range []string{"blocked", "Unit 20", "Structured no issue"} {
		assertContains(t, noIssueText, want, "structured target without issue")
	}
	assertNotContains(t, noIssueText, "77", "structured target without issue ignores prose")
	if got := countNodes(t, ctx, noIssueRow+" a"); got != 0 {
		t.Errorf("structured target without issue anchors = %d, want 0", got)
	}

	if got := queryText(t, ctx, `#units .unit-card[data-id="34"] .timing`); got != "1 hour, usual 1 hour" {
		t.Errorf("unblocked card timing = %q, want 1 hour, usual 1 hour", got)
	}
}

// TestHomepageUnitsFinishedTaskBadgesAndDoneCards checks finished cards use
// finished[].task for badges, show "task" for finished tasks, and invent no
// badge when the task is null.
func TestHomepageUnitsFinishedTaskBadgesAndDoneCards(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	withTask := homepageUnitsFinished("example/app", 41, "Landed", "2026-12-17T07:00:00+08:00")
	withTask["task"] = homepageUnitsItem(9, "task", "Owning task", "example/app#9", "In progress")
	withoutTask := homepageUnitsFinished("example/app", 42, "Completed", "2026-12-17T08:00:00+08:00")
	finishedTask := map[string]any{
		"project":  "example/app",
		"item":     homepageUnitsItem(43, "task", "Finished task", "example/app#43", "Withdrawn"),
		"ended_at": "2026-12-17T09:00:00+08:00",
		"task":     nil,
	}
	noIssue := homepageUnitsFinished("example/app", 44, "Landed", "2026-12-17T07:30:00+08:00")
	noIssue["task"] = homepageUnitsItem(10, "task", "Task without issue", "", "In progress")
	renderValue(t, ctx, homepageUnitsData(nil, nil, []any{withTask, withoutTask, finishedTask, noIssue}), "example/app")
	for _, id := range []string{"41", "42", "43", "44"} {
		expandUnitCard(t, ctx, fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id))
	}

	cardSel := `#units .unit-card[data-id="41"]`
	badge := evalValue[homepageUnitsLink](t, ctx, fmt.Sprintf(`(() => {
		const a = document.querySelector(%s);
		if (!a) return { href: "", text: "", target: "", rel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
		};
	})()`, jsLiteral(cardSel+" .task-badge")))
	if badge.Href != "https://github.com/example/app/issues/9" {
		t.Errorf("finished owning task badge href = %q", badge.Href)
	}
	if badge.Text != "task example/app#9" {
		t.Errorf("finished owning task badge text = %q, want task example/app#9", badge.Text)
	}
	if badge.Target != "_blank" || !strings.Contains(badge.Rel, "noopener") {
		t.Errorf("finished owning task badge target=%q rel=%q", badge.Target, badge.Rel)
	}
	assertContains(t, queryText(t, ctx, cardSel), "ended 3 hours ago", "finished card timing")
	if !strings.Contains(evalValue[string](t, ctx, fmt.Sprintf(`document.querySelector(%s).className`, jsLiteral(cardSel))), "ended") {
		t.Error("finished card missing ended class")
	}

	if got := countNodes(t, ctx, `#units .unit-card[data-id="42"] .task-badge`); got != 0 {
		t.Errorf("finished unit badge with null task = %d, want 0", got)
	}

	taskBadge := `#units .unit-card[data-id="43"] .task-badge`
	if got := queryText(t, ctx, taskBadge); got != "task" {
		t.Errorf("finished task badge text = %q, want task", got)
	}
	if got := countNodes(t, ctx, taskBadge+"[href]"); got != 0 {
		t.Errorf("finished task badge anchors = %d, want 0", got)
	}
	if !strings.Contains(evalValue[string](t, ctx, `document.querySelector('#units .unit-card[data-id="43"]').className`), "withdrawn") {
		t.Error("withdrawn finished card missing withdrawn class")
	}

	noIssueBadge := `#units .unit-card[data-id="44"] .task-badge`
	if got := queryText(t, ctx, noIssueBadge); got != "task 10" {
		t.Errorf("task badge without issue text = %q, want task 10", got)
	}
	if got := countNodes(t, ctx, noIssueBadge+"[href]"); got != 0 {
		t.Errorf("task badge without issue anchors = %d, want 0", got)
	}
}

// TestHomepageUnitsActiveTaskBadge checks active units under a task link the
// parent task issue and root units do not invent a task badge.
func TestHomepageUnitsActiveTaskBadge(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	taskUnit := homepageUnitsUnit(70, "example/app", "In progress")
	task := homepageUnitsTask("example/app", 9, []any{taskUnit})
	rootUnit := homepageUnitsUnit(71, "example/app", "In progress")
	renderValue(t, ctx, homepageUnitsData([]any{task}, []any{rootUnit}, nil), "example/app")
	for _, id := range []string{"70", "71"} {
		expandUnitCard(t, ctx, fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id))
	}

	badge := evalValue[homepageUnitsLink](t, ctx, `(() => {
		const a = document.querySelector('#units .unit-card[data-id="70"] .task-badge');
		if (!a) return { href: "", text: "", target: "", rel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
		};
	})()`)
	if badge.Href != "https://github.com/example/app/issues/9" {
		t.Errorf("active task badge href = %q", badge.Href)
	}
	if badge.Text != "task example/app#9" {
		t.Errorf("active task badge text = %q, want task example/app#9", badge.Text)
	}
	if badge.Target != "_blank" || !strings.Contains(badge.Rel, "noopener") {
		t.Errorf("active task badge target=%q rel=%q", badge.Target, badge.Rel)
	}
	if got := countNodes(t, ctx, `#units .unit-card[data-id="71"] .task-badge`); got != 0 {
		t.Errorf("root unit task badge count = %d, want 0", got)
	}
}

// TestHomepageUnitsWarningStyles checks Returned and Unboarded cards and pills
// get warning classes and warning styling.
func TestHomepageUnitsWarningStyles(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	rootUnits := []any{
		homepageUnitsUnit(50, "example/app", "Returned"),
		homepageUnitsUnit(51, "example/app", "Unboarded"),
		homepageUnitsUnit(52, "example/app", "In progress"),
	}
	renderValue(t, ctx, homepageUnitsData(nil, rootUnits, nil), "example/app")
	for _, id := range []string{"50", "51", "52"} {
		expandUnitCard(t, ctx, fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id))
	}

	for _, id := range []string{"50", "51"} {
		selector := fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id)
		if !evalValue[bool](t, ctx, fmt.Sprintf(`document.querySelector(%s).classList.contains("warn")`, jsLiteral(selector))) {
			t.Errorf("card %s missing warn class", id)
		}
		if !evalValue[bool](t, ctx, fmt.Sprintf(`document.querySelector(%s + " .status-pill").classList.contains("warn")`, jsLiteral(selector))) {
			t.Errorf("card %s status pill missing warn class", id)
		}
	}
	if evalValue[bool](t, ctx, `document.querySelector('#units .unit-card[data-id="52"]').classList.contains("warn")`) {
		t.Error("In progress card should not have warn class")
	}

	styles := evalValue[map[string]string](t, ctx, `(() => {
		const probe = document.createElement("span");
		document.body.append(probe);
		probe.style.backgroundColor = "var(--warn-bg)";
		const warnBg = getComputedStyle(probe).backgroundColor;
		probe.style.color = "var(--warn-fg)";
		const warnFg = getComputedStyle(probe).color;
		probe.remove();
		const normal = document.querySelector('#units .unit-card[data-id="52"]');
		const normalPill = document.querySelector('#units .unit-card[data-id="52"] .status-pill');
		return {
			warnBg,
			warnFg,
			returnedBg: getComputedStyle(document.querySelector('#units .unit-card[data-id="50"]')).backgroundColor,
			unboardedBg: getComputedStyle(document.querySelector('#units .unit-card[data-id="51"]')).backgroundColor,
			normalBg: normal ? getComputedStyle(normal).backgroundColor : "",
			returnedPill: getComputedStyle(document.querySelector('#units .unit-card[data-id="50"] .status-pill')).color,
			unboardedPill: getComputedStyle(document.querySelector('#units .unit-card[data-id="51"] .status-pill')).color,
			normalPill: normalPill ? getComputedStyle(normalPill).color : "",
		};
	})()`)
	if styles["returnedBg"] != styles["warnBg"] || styles["unboardedBg"] != styles["warnBg"] {
		t.Errorf("warning card backgrounds = %v, want %q", styles, styles["warnBg"])
	}
	if styles["normalBg"] == styles["warnBg"] || styles["normalBg"] == "" {
		t.Errorf("normal card background = %q, want distinct from warn %q", styles["normalBg"], styles["warnBg"])
	}
	if styles["returnedPill"] != styles["warnFg"] || styles["unboardedPill"] != styles["warnFg"] {
		t.Errorf("warning pill colors = %v, want %q", styles, styles["warnFg"])
	}
	if styles["normalPill"] == styles["warnFg"] {
		t.Errorf("normal pill color = %q, want distinct from warn %q", styles["normalPill"], styles["warnFg"])
	}
}

// TestHomepageUnitsCardFieldsAndWaits checks card issue link, title, status,
// session, timing and open waits with work item titles.
func TestHomepageUnitsCardFieldsAndWaits(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	unit := homepageUnitsUnit(60, "example/app", "In progress")
	unit["session"] = "engineer-1"
	unit["waits"] = []any{
		map[string]any{
			"project": "example/app", "id": 1, "kind": "answer",
			"waited_session": "architect", "waited_item": nil,
			"reason":     "Which environment to verify?",
			"started_at": "2026-12-17T09:45:00+08:00",
			"work_item": map[string]any{
				"id": 40, "kind": "work-item", "title": "Verify deployment checklist",
				"issue": nil, "status": "In progress",
			},
		},
		map[string]any{
			"project": "example/app", "id": 2, "kind": "external",
			"waited_session": nil, "waited_item": nil,
			"reason":     "CI queue",
			"started_at": "2026-12-17T09:30:00+08:00",
			"work_item": map[string]any{
				"id": 41, "kind": "work-item", "title": "Second work item",
				"issue": nil, "status": "In progress",
			},
		},
	}
	renderValue(t, ctx, homepageUnitsData(nil, []any{unit}, nil), "example/app")
	expandUnitCard(t, ctx, `#units .unit-card[data-id="60"]`)

	cardSel := `#units .unit-card[data-id="60"]`
	link := evalValue[homepageUnitsLink](t, ctx, fmt.Sprintf(`(() => {
		const a = document.querySelector(%s);
		if (!a) return { href: "", text: "", target: "", rel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
		};
	})()`, jsLiteral(cardSel+" .unit-title a.issue-link")))
	if link.Href != "https://github.com/example/app/issues/60" {
		t.Errorf("card issue href = %q", link.Href)
	}
	if link.Text != "example/app#60" {
		t.Errorf("card issue text = %q", link.Text)
	}
	if link.Target != "_blank" || !strings.Contains(link.Rel, "noopener") {
		t.Errorf("card issue link target=%q rel=%q", link.Target, link.Rel)
	}
	if got := queryText(t, ctx, cardSel+" .unit-title .title"); got != "Unit 60 title" {
		t.Errorf("card title = %q", got)
	}
	if got := queryText(t, ctx, cardSel+" .status-pill"); got != "In progress" {
		t.Errorf("card status pill = %q", got)
	}
	if got := queryText(t, ctx, cardSel+" .session"); got != "engineer-1" {
		t.Errorf("card session = %q", got)
	}
	if got := queryText(t, ctx, cardSel+" .timing"); got != "1 hour, usual 1 hour" {
		t.Errorf("card timing = %q", got)
	}
	waitLines := attrTexts(t, ctx, cardSel+" .waits .wait")
	wantWaits := []string{
		"Verify deployment checklist: Waiting for an answer from architect: Which environment to verify?, 15 minutes",
		"Second work item: Waiting for an external condition: CI queue, 30 minutes",
	}
	if !slices.Equal(waitLines, wantWaits) {
		t.Errorf("card waits = %v, want %v", waitLines, wantWaits)
	}
}

// TestHomepageUnitsProjectFiltering checks the project argument filters task
// units, root units and finished entries, case-insensitively, with empty
// showing all.
func TestHomepageUnitsProjectFiltering(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	taskA := homepageUnitsTask("a/proj", 1, []any{homepageUnitsUnit(1, "a/proj", "Dispatched")})
	taskB := homepageUnitsTask("b/proj", 2, []any{
		homepageUnitsUnit(2, "b/proj", "Dispatched"),
		homepageUnitsUnit(7, "", "Dispatched"),
	})
	rootA := homepageUnitsUnit(3, "a/proj", "In progress")
	rootB := homepageUnitsUnit(4, "b/proj", "In progress")
	finishedA := homepageUnitsFinished("a/proj", 5, "Landed", "2026-12-16T10:00:00+08:00")
	finishedB := homepageUnitsFinished("b/proj", 6, "Landed", "2026-12-16T11:00:00+08:00")
	data := homepageUnitsData([]any{taskA, taskB}, []any{rootA, rootB}, []any{finishedA, finishedB})

	cardIDs := func() []string {
		ids := attrValues(t, ctx, "#units .unit-card", "id")
		slices.Sort(ids)
		return ids
	}
	cardProjects := func() []string {
		projects := evalValue[[]string](t, ctx,
			`Array.from(document.querySelectorAll("#units .unit-card")).map((el) => el.dataset.project || "")`)
		slices.Sort(projects)
		return projects
	}

	renderValue(t, ctx, data, "b/proj")
	if got := cardIDs(); !slices.Equal(got, []string{"2", "4", "6", "7"}) {
		t.Errorf("b/proj unit ids = %v, want [2 4 6 7]", got)
	}
	for _, project := range cardProjects() {
		if project != "b/proj" {
			t.Errorf("b/proj filter rendered card with project %q", project)
		}
	}

	renderValue(t, ctx, data, "B/PROJ")
	if got := cardIDs(); !slices.Equal(got, []string{"2", "4", "6", "7"}) {
		t.Errorf("case-insensitive b/proj unit ids = %v, want [2 4 6 7]", got)
	}

	renderValue(t, ctx, data, "a/proj")
	if got := cardIDs(); !slices.Equal(got, []string{"1", "3", "5"}) {
		t.Errorf("a/proj unit ids = %v, want [1 3 5]", got)
	}

	renderValue(t, ctx, data, "")
	if got := cardIDs(); !slices.Equal(got, []string{"1", "2", "3", "4", "5", "6", "7"}) {
		t.Errorf("all-project unit ids = %v, want [1 2 3 4 5 6 7]", got)
	}
}

// TestHomepageUnitsNullAndEscaping checks malformed or null unit data renders
// safe fallbacks and untrusted text stays literal.
func TestHomepageUnitsNullAndEscaping(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	malformedUnit := map[string]any{
		"project": "example/app", "item": nil, "session": nil, "status_at": nil,
		"usual_seconds": nil, "blocked": nil, "waits": nil,
	}
	renderValue(t, ctx, map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{},
		"waiting": nil, "anomalies": nil, "stats": nil, "decisions": nil, "sessions": nil,
		"active": map[string]any{
			"tasks": []any{nil, map[string]any{
				"project": "example/app", "item": nil,
				"units": []any{nil, malformedUnit},
			}},
			"units": "bad",
		},
		"finished": []any{
			nil,
			map[string]any{
				"project": "example/app", "item": nil, "task": nil, "ended_at": nil,
			},
		},
	}, "")

	otherSel := `#units [data-column="other"]`
	if got := queryText(t, ctx, otherSel+" > h3 .column-count"); got != "2" {
		t.Errorf("unknown/null status Other count = %q, want 2", got)
	}
	cards := queryText(t, ctx, otherSel)
	for _, want := range []string{
		"Status unknown", "Unit ?", "No session",
		"Time unknown, no usual duration", "Ended time unknown",
	} {
		assertContains(t, cards, want, "null unit cards")
	}
	if !evalValue[bool](t, ctx, `(() => {
		const cards = Array.from(document.querySelectorAll("#units .unit-card"));
		if (cards.length === 0) return false;
		const ids = new Set();
		return cards.every((card) => {
			const toggle = card.querySelector(".unit-toggle");
			if (!toggle) return false;
			const details = document.getElementById(toggle.getAttribute("aria-controls") || "");
			if (!details || !details.hidden || ids.has(details.id)) return false;
			ids.add(details.id);
			return toggle.textContent === "Details" &&
				(toggle.getAttribute("aria-label") || "") === "Details for Unit ?" &&
				toggle.getAttribute("aria-expanded") === "false";
		});
	})()`) {
		t.Error("null unit cards should have collapsed unique details controls with Unit ? label")
	}
	assertNoNullish(t, ctx)

	renderValue(t, ctx, homepageUnitsData(nil, nil, nil), "")
	columns := evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#units .unit-column")).map((el) => el.dataset.column || "")`)
	if !slices.Equal(columns, []string{"queued", "in-progress", "in-review", "ready-to-land", "done"}) {
		t.Errorf("empty unit columns = %v, want five columns", columns)
	}
	for _, key := range columns {
		if got := queryText(t, ctx, fmt.Sprintf(`#units [data-column="%s"] > h3 .column-count`, key)); got != "0" {
			t.Errorf("empty %s column count = %q, want 0", key, got)
		}
	}
	if got := countNodes(t, ctx, "#units [data-empty]"); got != 5 {
		t.Errorf("empty column markers = %d, want 5", got)
	}
	assertNoNullish(t, ctx)

	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	evilUnit := homepageUnitsUnit(70, "example/app", evilImg)
	evilUnit["item"] = homepageUnitsItem(70, "unit", evilScript, evilImg, evilImg)
	evilUnit["session"] = evilScript
	evilUnit["blocked"] = []any{map[string]any{
		"kind": "dependency", "text": evilImg, "item": nil,
	}}
	evilUnit["waits"] = []any{map[string]any{
		"project": "example/app", "id": 3, "kind": "answer",
		"waited_session": evilScript, "waited_item": nil,
		"reason":     evilImg,
		"started_at": "2026-12-17T09:00:00+08:00",
		"work_item": map[string]any{
			"id": 40, "kind": "work-item", "title": quoted,
			"issue": nil, "status": "In progress",
		},
	}}
	evilTask := homepageUnitsTask("example/app", 9, []any{evilUnit})
	evilTask["item"] = homepageUnitsItem(9, "task", evilImg, "example/app#9", "In progress")
	evilFinished := homepageUnitsFinished("example/app", 71, "Landed", "2026-12-17T08:00:00+08:00")
	evilFinished["item"] = homepageUnitsItem(71, "unit", evilScript, "", "Landed")
	renderValue(t, ctx, homepageUnitsData([]any{evilTask}, nil, []any{evilFinished}), "example/app")

	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in Units data was executed")
	}
	if n := countNodes(t, ctx, "#units script, #units img, #units b"); n != 0 {
		t.Errorf("HTML in Units data was inserted as %d elements", n)
	}
	text := queryText(t, ctx, "#units")
	for _, want := range []string{evilScript, evilImg, quoted} {
		assertContains(t, text, want, "Units escaped text")
	}
	anchorsSafe := evalValue[bool](t, ctx, `Array.from(document.querySelectorAll("#units a[href]")).every((a) =>
		(a.getAttribute("href") || "").startsWith("https://github.com/example/app/issues/"))`)
	if !anchorsSafe {
		t.Error("Units rendered an unsafe or prose-derived anchor href")
	}
	assertNoNullish(t, ctx)
}

type homepageUnitCardSummaryState struct {
	Project               string `json:"project"`
	CardID                string `json:"cardId"`
	Key                   string `json:"key"`
	DetailsKey            string `json:"detailsKey"`
	DetailsData           string `json:"detailsData"`
	DetailsID             string `json:"detailsId"`
	Controls              string `json:"controls"`
	ToggleText            string `json:"toggleText"`
	ToggleType            string `json:"toggleType"`
	ToggleLabel           string `json:"toggleLabel"`
	Expanded              string `json:"expanded"`
	FocusKey              string `json:"focusKey"`
	Hidden                bool   `json:"hidden"`
	Display               string `json:"display"`
	TimingText            string `json:"timingText"`
	TimingVisible         bool   `json:"timingVisible"`
	SummaryBlocked        string `json:"summaryBlocked"`
	SummaryBlockedVisible bool   `json:"summaryBlockedVisible"`
	SummaryWaits          string `json:"summaryWaits"`
	SummaryWaitsVisible   bool   `json:"summaryWaitsVisible"`
	TaskBadgeCount        int    `json:"taskBadgeCount"`
	BlockedCount          int    `json:"blockedCount"`
	WaitsCount            int    `json:"waitsCount"`
	HiddenDetailNodes     int    `json:"hiddenDetailNodes"`
	MetaDetailNodes       int    `json:"metaDetailNodes"`
	DetailsSummaryNodes   int    `json:"detailsSummaryNodes"`
	HiddenSummaryChilds   int    `json:"hiddenSummaryChilds"`
	Session               string `json:"session"`
	HasSession            bool   `json:"hasSession"`
	TitleText             string `json:"titleText"`
	StatusText            string `json:"statusText"`
	CardVisible           bool   `json:"cardVisible"`
}

// TestHomepageUnitsCardSummaryAndDetails checks every card starts with a
// visible summary, collapsed hidden details, unique detail ids and stable keys.
func TestHomepageUnitsCardSummaryAndDetails(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	unit60 := homepageUnitsUnit(60, "example/app", "In progress")
	unit60["waits"] = []any{map[string]any{
		"project": "example/app", "id": 1, "kind": "load",
		"waited_session": nil, "waited_item": nil,
		"reason": "full load", "started_at": "2026-12-17T09:50:00+08:00", "work_item": nil,
	}}
	unit61 := homepageUnitsUnit(61, "example/app", "Dispatched")
	unit61["blocked"] = []any{map[string]any{
		"kind": "dependency", "text": "waiting for example/app#17",
		"item": homepageUnitsItem(17, "unit", "Target", "example/app#17", "In progress"),
	}}
	unit61["waits"] = []any{map[string]any{
		"project": "example/app", "id": 2, "kind": "external",
		"waited_session": nil, "waited_item": nil,
		"reason": "CI queue", "started_at": "2026-12-17T09:40:00+08:00", "work_item": nil,
	}}
	taskUnit70 := homepageUnitsUnit(70, "example/app", "In progress")
	taskUnit70["waits"] = []any{map[string]any{
		"project": "example/app", "id": 3, "kind": "external",
		"waited_session": nil, "waited_item": nil,
		"reason": "task wait", "started_at": "2026-12-17T09:30:00+08:00", "work_item": nil,
	}}
	task := homepageUnitsTask("example/app", 9, []any{taskUnit70})
	finished62 := homepageUnitsFinished("example/app", 62, "Landed", "2026-12-17T07:00:00+08:00")
	finished63 := homepageUnitsFinished("example/app", 63, "Landed", "2026-12-17T08:00:00+08:00")
	finished63["session"] = "engineer-2"
	finished63["task"] = homepageUnitsItem(9, "task", "Owning task", "example/app#9", "In progress")
	collisionA := homepageUnitsUnit(1, "a-b", "In progress")
	collisionB := homepageUnitsUnit(1, "a/b", "In progress")

	renderValue(t, ctx, homepageUnitsData(
		[]any{task},
		[]any{unit60, unit61, collisionA, collisionB},
		[]any{finished62, finished63},
	), "")

	cards := evalValue[[]homepageUnitCardSummaryState](t, ctx, `Array.from(document.querySelectorAll("#units .unit-card")).map((card) => {
		const meta = card.querySelector(":scope > .row.meta");
		const toggle = meta ? meta.querySelector(":scope > .unit-toggle") : null;
		const controls = toggle ? (toggle.getAttribute("aria-controls") || "") : "";
		const details = controls ? document.getElementById(controls) : null;
		const session = meta ? meta.querySelector(":scope > .session") : null;
		const timing = meta ? meta.querySelector(":scope > .timing") : null;
		const summaryBlocked = meta ? meta.querySelector(":scope > .summary-blocked") : null;
		const summaryWaits = meta ? meta.querySelector(":scope > .summary-waits") : null;
		const visible = (el) => Boolean(el && el.getClientRects().length > 0);
		const detailNodes = details
			? Array.from(details.querySelectorAll(".task-badge, .blocked-row, .waits"))
			: [];
		return {
			project: card.dataset.project || "",
			cardId: card.dataset.id || "",
			key: details ? (details.dataset.unitKey || "") : "",
			detailsKey: details ? (details.dataset.unitKey || "") : "",
			detailsData: details ? (details.dataset.unitDetails || "") : "",
			detailsId: details ? details.id : "",
			controls: controls,
			toggleText: toggle ? toggle.textContent : "",
			toggleType: toggle ? (toggle.getAttribute("type") || "") : "",
			toggleLabel: toggle ? (toggle.getAttribute("aria-label") || "") : "",
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			focusKey: toggle ? (toggle.dataset.focusKey || "") : "",
			hidden: details ? details.hidden : false,
			display: details ? getComputedStyle(details).display : "",
			timingText: timing ? timing.textContent : "",
			timingVisible: visible(timing),
			summaryBlocked: summaryBlocked ? summaryBlocked.textContent : "",
			summaryBlockedVisible: visible(summaryBlocked),
			summaryWaits: summaryWaits ? summaryWaits.textContent : "",
			summaryWaitsVisible: visible(summaryWaits),
			taskBadgeCount: details ? details.querySelectorAll(".task-badge").length : 0,
			blockedCount: details ? details.querySelectorAll(".blocked-row").length : 0,
			waitsCount: details ? details.querySelectorAll(".waits").length : 0,
			hiddenDetailNodes: detailNodes.filter((el) => el.getClientRects().length === 0).length,
			metaDetailNodes: meta
				? meta.querySelectorAll(".task-badge, .blocked-row, .waits").length
				: 0,
			detailsSummaryNodes: details
				? details.querySelectorAll(".timing, .summary-blocked, .summary-waits").length
				: 0,
			hiddenSummaryChilds: Array.from(card.children)
				.filter((el) => el !== details && getComputedStyle(el).display === "none").length,
			session: session ? session.textContent : "",
			hasSession: session !== null,
			titleText: card.querySelector(".unit-title") ? card.querySelector(".unit-title").textContent : "",
			statusText: meta && meta.querySelector(".status-pill") ? meta.querySelector(".status-pill").textContent : "",
			cardVisible: card.getClientRects().length > 0,
		};
	})`)
	if len(cards) != 7 {
		t.Fatalf("unit cards = %d, want 7", len(cards))
	}
	expected := map[string]struct {
		label          string
		timing         string
		summaryBlocked string
		summaryWaits   string
		taskBadge      int
		blocked        int
		waits          int
		hasSession     bool
	}{
		"unit:active:example/app:70":   {"Details for example/app#70", "1 hour, usual 1 hour", "", "1 waiting", 1, 0, 1, true},
		"unit:active:example/app:60":   {"Details for example/app#60", "1 hour, usual 1 hour", "", "1 waiting", 0, 0, 1, true},
		"unit:active:example/app:61":   {"Details for example/app#61", "", "1 blocked", "1 waiting", 0, 1, 1, true},
		"unit:active:a-b:1":            {"Details for a-b#1", "1 hour, usual 1 hour", "", "", 0, 0, 0, true},
		"unit:active:a/b:1":            {"Details for a/b#1", "1 hour, usual 1 hour", "", "", 0, 0, 0, true},
		"unit:finished:example/app:62": {"Details for example/app#62", "ended 3 hours ago", "", "", 0, 0, 0, false},
		"unit:finished:example/app:63": {"Details for example/app#63", "ended 2 hours ago", "", "", 1, 0, 0, true},
	}
	seenKeys := map[string]bool{}
	seenIDs := map[string]bool{}
	collisionIDs := []string{}
	for _, card := range cards {
		want, ok := expected[card.Key]
		if !ok {
			t.Errorf("unexpected unit key %q on card %s:%s", card.Key, card.Project, card.CardID)
			continue
		}
		seenKeys[card.Key] = true
		if card.DetailsKey != card.Key || card.DetailsData != card.Key {
			t.Errorf("card %s details key/data = %q/%q, want %q", card.Key, card.DetailsKey, card.DetailsData, card.Key)
		}
		if card.ToggleText != "Details" || card.ToggleType != "button" || card.ToggleLabel != want.label {
			t.Errorf("card %s toggle text/type/label = %q/%q/%q, want Details/button/%q",
				card.Key, card.ToggleText, card.ToggleType, card.ToggleLabel, want.label)
		}
		if card.Expanded != "false" || !card.Hidden || card.Display != "none" {
			t.Errorf("card %s initial details state = expanded %q hidden %v display %q",
				card.Key, card.Expanded, card.Hidden, card.Display)
		}
		if !card.CardVisible || card.HiddenSummaryChilds != 0 || card.MetaDetailNodes != 0 || card.DetailsSummaryNodes != 0 {
			t.Errorf("card %s summary visibility = visible %v hidden children %d meta details %d details summary %d",
				card.Key, card.CardVisible, card.HiddenSummaryChilds, card.MetaDetailNodes, card.DetailsSummaryNodes)
		}
		detailCount := card.TaskBadgeCount + card.BlockedCount + card.WaitsCount
		if card.HiddenDetailNodes != detailCount {
			t.Errorf("card %s hidden detail nodes = %d, want %d", card.Key, card.HiddenDetailNodes, detailCount)
		}
		if card.TimingText != want.timing || card.TimingVisible != (want.timing != "") {
			t.Errorf("card %s summary timing = %q visible %v, want %q", card.Key, card.TimingText, card.TimingVisible, want.timing)
		}
		if card.SummaryBlocked != want.summaryBlocked || card.SummaryBlockedVisible != (want.summaryBlocked != "") {
			t.Errorf("card %s summary blocked = %q visible %v, want %q",
				card.Key, card.SummaryBlocked, card.SummaryBlockedVisible, want.summaryBlocked)
		}
		if card.SummaryWaits != want.summaryWaits || card.SummaryWaitsVisible != (want.summaryWaits != "") {
			t.Errorf("card %s summary waits = %q visible %v, want %q",
				card.Key, card.SummaryWaits, card.SummaryWaitsVisible, want.summaryWaits)
		}
		if card.TaskBadgeCount != want.taskBadge || card.BlockedCount != want.blocked || card.WaitsCount != want.waits {
			t.Errorf("card %s detail counts = task %d blocked %d waits %d, want %d/%d/%d",
				card.Key, card.TaskBadgeCount, card.BlockedCount, card.WaitsCount,
				want.taskBadge, want.blocked, want.waits)
		}
		if card.HasSession != want.hasSession {
			t.Errorf("card %s hasSession = %v, want %v", card.Key, card.HasSession, want.hasSession)
		}
		if !strings.HasPrefix(card.DetailsID, "unit-details-") || card.Controls != card.DetailsID {
			t.Errorf("card %s details id/controls = %q/%q", card.Key, card.DetailsID, card.Controls)
		}
		if seenIDs[card.DetailsID] {
			t.Errorf("card %s duplicate details id %q", card.Key, card.DetailsID)
		}
		seenIDs[card.DetailsID] = true
		if card.FocusKey != "unit-toggle:"+card.Key {
			t.Errorf("card %s focus key = %q, want %q", card.Key, card.FocusKey, "unit-toggle:"+card.Key)
		}
		if card.Key == "unit:active:a-b:1" || card.Key == "unit:active:a/b:1" {
			collisionIDs = append(collisionIDs, card.DetailsID)
		}
	}
	if len(seenKeys) != len(expected) {
		t.Errorf("rendered keys = %d, want %d", len(seenKeys), len(expected))
	}
	slices.Sort(collisionIDs)
	if !slices.Equal(collisionIDs, []string{"unit-details-a-b-1", "unit-details-a-b-1-2"}) {
		t.Errorf("colliding sanitized details ids = %v, want base and -2 suffix", collisionIDs)
	}
}

type homepageUnitToggleState struct {
	Expanded              string `json:"expanded"`
	Hidden                bool   `json:"hidden"`
	Display               string `json:"display"`
	TimingVisible         bool   `json:"timingVisible"`
	SummaryBlocked        string `json:"summaryBlocked"`
	SummaryBlockedVisible bool   `json:"summaryBlockedVisible"`
	SummaryWaits          string `json:"summaryWaits"`
	SummaryWaitsVisible   bool   `json:"summaryWaitsVisible"`
	TaskBadgeVisible      bool   `json:"taskBadgeVisible"`
	BlockedVisible        bool   `json:"blockedVisible"`
	WaitsVisible          bool   `json:"waitsVisible"`
}

// TestHomepageUnitsCardToggleInteraction checks button, card-area, link and
// keyboard toggles along with independence between cards and sections.
func TestHomepageUnitsCardToggleInteraction(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	taskUnit := homepageUnitsUnit(70, "example/app", "In progress")
	taskUnit["waits"] = []any{map[string]any{
		"project": "example/app", "id": 1, "kind": "load",
		"waited_session": nil, "waited_item": nil,
		"reason": "full load", "started_at": "2026-12-17T09:50:00+08:00", "work_item": nil,
	}}
	task := homepageUnitsTask("example/app", 9, []any{taskUnit})
	blocked := homepageUnitsUnit(71, "example/app", "Dispatched")
	blocked["blocked"] = []any{map[string]any{
		"kind": "dependency", "text": "waiting for example/app#17",
		"item": homepageUnitsItem(17, "unit", "Target", "example/app#17", "In progress"),
	}}
	blocked["waits"] = []any{map[string]any{
		"project": "example/app", "id": 2, "kind": "external",
		"waited_session": nil, "waited_item": nil,
		"reason": "CI queue", "started_at": "2026-12-17T09:40:00+08:00", "work_item": nil,
	}}
	finished := homepageUnitsFinished("example/app", 13, "Landed", "2026-12-16T15:45:00+08:00")
	finished["task"] = homepageUnitsItem(9, "task", "Owning task", "example/app#9", "In progress")
	renderValue(t, ctx, homepageUnitsData([]any{task}, []any{blocked}, []any{finished}), "example/app")

	readState := func(selector string) homepageUnitToggleState {
		t.Helper()
		expr := fmt.Sprintf(`(() => {
			const card = document.querySelector(%s);
			const meta = card ? card.querySelector(":scope > .row.meta") : null;
			const toggle = card ? card.querySelector(".unit-toggle") : null;
			const details = toggle ? document.getElementById(toggle.getAttribute("aria-controls") || "") : null;
			const visible = (el) => Boolean(el && el.getClientRects().length > 0);
			const timing = meta ? meta.querySelector(":scope > .timing") : null;
			const summaryBlocked = meta ? meta.querySelector(":scope > .summary-blocked") : null;
			const summaryWaits = meta ? meta.querySelector(":scope > .summary-waits") : null;
			return {
				expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
				hidden: details ? details.hidden : true,
				display: details ? getComputedStyle(details).display : "",
				timingVisible: visible(timing),
				summaryBlocked: summaryBlocked ? summaryBlocked.textContent : "",
				summaryBlockedVisible: visible(summaryBlocked),
				summaryWaits: summaryWaits ? summaryWaits.textContent : "",
				summaryWaitsVisible: visible(summaryWaits),
				taskBadgeVisible: visible(details && details.querySelector(".task-badge")),
				blockedVisible: visible(details && details.querySelector(".blocked-row")),
				waitsVisible: visible(details && details.querySelector(".waits")),
			};
		})()`, jsLiteral(selector))
		return evalValue[homepageUnitToggleState](t, ctx, expr)
	}
	requireCollapsed := func(selector, what string) {
		t.Helper()
		got := readState(selector)
		if got.Expanded != "false" || !got.Hidden || got.Display != "none" ||
			got.TaskBadgeVisible || got.BlockedVisible || got.WaitsVisible {
			t.Errorf("%s should be collapsed with hidden detail nodes: %+v", what, got)
		}
	}
	requireOpen := func(selector, what string, taskBadge, blockedRow, waits bool) {
		t.Helper()
		got := readState(selector)
		if got.Expanded != "true" || got.Hidden || got.Display == "none" {
			t.Errorf("%s should be expanded: %+v", what, got)
		}
		if got.TaskBadgeVisible != taskBadge || got.BlockedVisible != blockedRow || got.WaitsVisible != waits {
			t.Errorf("%s detail visibility = task %v blocked %v waits %v, want %v/%v/%v",
				what, got.TaskBadgeVisible, got.BlockedVisible, got.WaitsVisible, taskBadge, blockedRow, waits)
		}
	}
	checkSummary := func(selector, what string, timing bool, blocked, waits string) {
		t.Helper()
		got := readState(selector)
		if got.TimingVisible != timing {
			t.Errorf("%s summary timing visibility = %v, want %v", what, got.TimingVisible, timing)
		}
		if got.SummaryBlocked != blocked || got.SummaryBlockedVisible != (blocked != "") {
			t.Errorf("%s summary blocked = %q visible %v, want %q", what, got.SummaryBlocked, got.SummaryBlockedVisible, blocked)
		}
		if got.SummaryWaits != waits || got.SummaryWaitsVisible != (waits != "") {
			t.Errorf("%s summary waits = %q visible %v, want %q", what, got.SummaryWaits, got.SummaryWaitsVisible, waits)
		}
	}
	clickCard := func(selector, part string) {
		t.Helper()
		expr := fmt.Sprintf(`(() => {
			const card = document.querySelector(%s);
			const target = card ? card.querySelector(%s) : null;
			if (!target) return false;
			target.click();
			return true;
		})()`, jsLiteral(selector), jsLiteral(part))
		if !evalValue[bool](t, ctx, expr) {
			t.Fatalf("cannot click %s in %s", part, selector)
		}
	}
	clickLinkWithoutNavigation := func(selector string) {
		t.Helper()
		expr := fmt.Sprintf(`(() => {
			const link = document.querySelector(%s);
			if (!link) return false;
			const prevent = (event) => event.preventDefault();
			link.addEventListener("click", prevent);
			link.click();
			link.removeEventListener("click", prevent);
			return true;
		})()`, jsLiteral(selector))
		if !evalValue[bool](t, ctx, expr) {
			t.Fatalf("cannot click link %s", selector)
		}
	}
	card70 := `#units .unit-card[data-id="70"]`
	card71 := `#units .unit-card[data-id="71"]`
	card13 := `#units .unit-card[data-id="13"]`
	for _, selector := range []string{card70, card71, card13} {
		requireCollapsed(selector, selector)
	}
	checkSummary(card70, "card 70 summary", true, "", "1 waiting")
	checkSummary(card71, "card 71 summary", false, "1 blocked", "1 waiting")
	checkSummary(card13, "card 13 summary", true, "", "")

	clickCard(card70, ".unit-toggle")
	requireOpen(card70, "card 70 after toggle click", true, false, true)
	requireCollapsed(card71, "card 71 after card 70 expanded")
	requireCollapsed(card13, "card 13 after card 70 expanded")
	if got := evalValue[string](t, ctx, `document.querySelector("#needs .section-toggle").getAttribute("aria-expanded") || ""`); got != "false" {
		t.Errorf("Needs you toggle changed to %q after unit card click", got)
	}
	clickCard(card70, ".unit-toggle")
	requireCollapsed(card70, "card 70 after second toggle click")

	clickCard(card70, ".row.meta .session")
	requireOpen(card70, "card 70 after session click", true, false, true)
	checkSummary(card70, "card 70 summary after session click", true, "", "1 waiting")
	clickCard(card70, ".row.meta .session")
	requireCollapsed(card70, "card 70 after second session click")
	clickCard(card70, ".unit-title .title")
	requireOpen(card70, "card 70 after title click", true, false, true)
	clickCard(card70, ".unit-title .title")
	requireCollapsed(card70, "card 70 after second title click")

	clickLinkWithoutNavigation(card70 + " .unit-title a.issue-link")
	requireCollapsed(card70, "card 70 after issue link click")
	clickCard(card70, ".unit-toggle")
	requireOpen(card70, "card 70 reopened before link click", true, false, true)
	clickLinkWithoutNavigation(card70 + " .unit-card-details a.task-badge")
	requireOpen(card70, "card 70 after task badge link click", true, false, true)

	clickCard(card71, ".row.meta .status-pill")
	requireOpen(card71, "card 71 after status click", false, true, true)
	clickLinkWithoutNavigation(card71 + " .unit-card-details .blocked-row a.issue-link")
	requireOpen(card71, "card 71 after blocked link click", false, true, true)
	clickCard(card71, ".unit-toggle")
	requireCollapsed(card71, "card 71 after collapse")
	clickLinkWithoutNavigation(card71 + " .unit-card-details .blocked-row a.issue-link")
	requireCollapsed(card71, "card 71 after collapsed blocked link click")

	clickCard(card13, ".unit-toggle")
	requireOpen(card13, "finished card 13 after toggle click", true, false, false)

	// Keyboard activation uses the native button behavior and keeps focus.
	clickCard(card70, ".unit-toggle")
	requireCollapsed(card70, "card 70 before keyboard test")
	focusExpr := fmt.Sprintf(`(() => {
		const button = document.querySelector(%s);
		if (!button) return false;
		button.focus();
		return document.activeElement === button;
	})()`, jsLiteral(card70+" .unit-toggle"))
	if !evalValue[bool](t, ctx, focusExpr) {
		t.Fatal("failed to focus unit Details button")
	}
	key := func(keys string) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent(keys)); err != nil {
			t.Fatalf("key event %q failed: %v", keys, err)
		}
	}
	key("\r")
	requireOpen(card70, "card 70 after Enter", true, false, true)
	key(" ")
	requireCollapsed(card70, "card 70 after Space")
	key(" ")
	requireOpen(card70, "card 70 after second Space", true, false, true)
	key("\r")
	requireCollapsed(card70, "card 70 after second Enter")
	if got := evalValue[string](t, ctx,
		`document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || "") : ""`,
	); got != "unit-toggle:unit:active:example/app:70" {
		t.Errorf("focus key after keyboard toggles = %q, want unit-toggle:unit:active:example/app:70", got)
	}
}

type homepageUnitExpansionState struct {
	Expanded  string `json:"expanded"`
	Hidden    bool   `json:"hidden"`
	Title     string `json:"title"`
	FocusKey  string `json:"focusKey"`
	FocusCard string `json:"focusCard"`
}

// TestHomepageUnitsCardExpansionPersistence checks expanded unit cards and
// their focus survive refresh, while collapsed and new cards stay collapsed.
func TestHomepageUnitsCardExpansionPersistence(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	unit10 := homepageUnitsUnit(10, "example/app", "In progress")
	unit11 := homepageUnitsUnit(11, "example/app", "In progress")
	unit12 := homepageUnitsUnit(12, "example/app", "In progress")
	finished14 := homepageUnitsFinished("example/app", 14, "Landed", "2026-12-17T07:00:00+08:00")
	finished14["task"] = homepageUnitsItem(9, "task", "Owning task", "example/app#9", "In progress")
	data := homepageUnitsData(nil, []any{unit10, unit11, unit12}, []any{finished14})
	renderValue(t, ctx, data, "example/app")

	expandUnitCard(t, ctx, `#units .unit-card[data-id="11"]`)
	expandUnitCard(t, ctx, `#units .unit-card[data-id="14"]`)
	if !evalValue[bool](t, ctx, `(() => {
		const button = document.querySelector('#units .unit-card[data-id="11"] .unit-toggle');
		if (!button) return false;
		button.focus();
		return document.activeElement === button;
	})()`) {
		t.Fatal("failed to focus expanded card 11 toggle")
	}
	read := func(selector string) homepageUnitExpansionState {
		t.Helper()
		expr := fmt.Sprintf(`(() => {
			const card = document.querySelector(%s);
			const toggle = card ? card.querySelector(".unit-toggle") : null;
			const details = toggle ? document.getElementById(toggle.getAttribute("aria-controls") || "") : null;
			const title = card ? card.querySelector(".unit-title .title") : null;
			const active = document.activeElement;
			const activeCard = active && active.closest ? active.closest(".unit-card") : null;
			return {
				expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
				hidden: details ? details.hidden : true,
				title: title ? title.textContent : "",
				focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
				focusCard: activeCard ? (activeCard.dataset.id || "") : "",
			};
		})()`, jsLiteral(selector))
		return evalValue[homepageUnitExpansionState](t, ctx, expr)
	}
	before11 := read(`#units .unit-card[data-id="11"]`)
	before14 := read(`#units .unit-card[data-id="14"]`)
	if before11.Expanded != "true" || before11.Hidden || before14.Expanded != "true" || before14.Hidden {
		t.Fatalf("cards before refresh = 11 %+v, 14 %+v", before11, before14)
	}
	if before11.FocusKey != "unit-toggle:unit:active:example/app:11" || before11.FocusCard != "11" {
		t.Fatalf("focus before refresh = %+v", before11)
	}

	unit11["item"].(map[string]any)["title"] = "Changed expanded title"
	finished14["item"].(map[string]any)["title"] = "Changed finished title"
	unit13 := homepageUnitsUnit(13, "example/app", "In progress")
	data = homepageUnitsData(nil, []any{unit10, unit11, unit12, unit13}, []any{finished14})
	renderValue(t, ctx, data, "example/app")

	after11 := read(`#units .unit-card[data-id="11"]`)
	after14 := read(`#units .unit-card[data-id="14"]`)
	if after11.Expanded != "true" || after11.Hidden || after11.Title != "Changed expanded title" {
		t.Errorf("card 11 after refresh = %+v", after11)
	}
	if after14.Expanded != "true" || after14.Hidden || after14.Title != "Changed finished title" {
		t.Errorf("finished card 14 after refresh = %+v", after14)
	}
	if after11.FocusKey != "unit-toggle:unit:active:example/app:11" || after11.FocusCard != "11" {
		t.Errorf("focus after refresh = %+v", after11)
	}
	for _, id := range []string{"10", "12", "13"} {
		got := read(fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id))
		if got.Expanded != "false" || !got.Hidden {
			t.Errorf("collapsed or new card %s after refresh = %+v", id, got)
		}
	}
}

// TestHomepageUnitsToggleTouchTargetsAndFocus checks section and unit Details
// controls meet the 44px touch target, fit at 360px and show focus-visible.
func TestHomepageUnitsToggleTouchTargetsAndFocus(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	for _, width := range []int64{1280, 360} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(width, 800)); err != nil {
			t.Fatalf("failed to set viewport width %d: %v", width, err)
		}
		metrics := evalValue[struct {
			InnerWidth  int       `json:"innerWidth"`
			ScrollWidth int       `json:"scrollWidth"`
			Heights     []float64 `json:"heights"`
			Classes     []string  `json:"classes"`
		}](t, ctx, `(() => {
			const toggles = Array.from(document.querySelectorAll(".section-toggle, .unit-toggle"));
			return {
				innerWidth: window.innerWidth,
				scrollWidth: document.documentElement.scrollWidth,
				heights: toggles.map((el) => el.getBoundingClientRect().height),
				classes: toggles.map((el) => el.className),
			};
		})()`)
		if metrics.ScrollWidth > metrics.InnerWidth {
			t.Errorf("at %dpx scrollWidth = %d, greater than viewport %d", width, metrics.ScrollWidth, metrics.InnerWidth)
		}
		sectionCount, unitCount := 0, 0
		for i, height := range metrics.Heights {
			if strings.Contains(metrics.Classes[i], "section-toggle") {
				sectionCount++
			}
			if strings.Contains(metrics.Classes[i], "unit-toggle") {
				unitCount++
			}
			if height < 44 {
				t.Errorf("at %dpx %s height = %.1fpx, want at least 44px", width, metrics.Classes[i], height)
			}
		}
		if sectionCount != 4 || unitCount == 0 {
			t.Errorf("at %dpx toggle counts = section %d unit %d, want 4 and nonzero", width, sectionCount, unitCount)
		}
	}

	focus := evalValue[map[string]struct {
		FocusVisible bool    `json:"focusVisible"`
		OutlineStyle string  `json:"outlineStyle"`
		OutlineWidth float64 `json:"outlineWidth"`
		OutlineColor string  `json:"outlineColor"`
	}](t, ctx, `(() => {
		const out = {};
		for (const [name, selector] of [
			["section", "#needs .section-toggle"],
			["unit", "#units .unit-toggle"],
		]) {
			const el = document.querySelector(selector);
			if (!el) continue;
			el.focus();
			const style = getComputedStyle(el);
			out[name] = {
				focusVisible: el.matches(":focus-visible"),
				outlineStyle: style.outlineStyle,
				outlineWidth: parseFloat(style.outlineWidth) || 0,
				outlineColor: style.outlineColor,
			};
		}
		return out;
	})()`)
	for _, name := range []string{"section", "unit"} {
		got, ok := focus[name]
		if !ok {
			t.Errorf("%s toggle not found for focus check", name)
			continue
		}
		if !got.FocusVisible || got.OutlineStyle == "none" || got.OutlineWidth < 2 || got.OutlineColor == "" {
			t.Errorf("%s toggle focus-visible outline = %+v", name, got)
		}
	}
}
