package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"testing"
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
