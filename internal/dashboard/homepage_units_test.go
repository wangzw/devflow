package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

type homepageUnitsLink struct {
	Href      string `json:"href"`
	Text      string `json:"text"`
	Target    string `json:"target"`
	Rel       string `json:"rel"`
	AriaLabel string `json:"ariaLabel"`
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
	for _, key := range []string{"in-review", "ready-to-land", "done", "other"} {
		expandUnitColumn(t, ctx, key)
	}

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

// TestHomepageUnitsProgressBreakdownMatchesColumns checks the task progress
// text breakdown matches the units board columns, keeps all segments and the
// aria-label, and updates when unit statuses change.
func TestHomepageUnitsProgressBreakdownMatchesColumns(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	buildTask := func(statuses ...string) map[string]any {
		units := make([]any, 0, len(statuses))
		for i, status := range statuses {
			units = append(units, homepageUnitsUnit(i+1, "example/app", status))
		}
		return homepageUnitsTask("example/app", 9, units)
	}
	type progressState struct {
		Role      string            `json:"role"`
		Aria      string            `json:"aria"`
		Title     string            `json:"title"`
		Breakdown string            `json:"breakdown"`
		Visible   bool              `json:"visible"`
		Segments  []string          `json:"segments"`
		Columns   []string          `json:"columns"`
		Counts    map[string]string `json:"counts"`
	}
	read := func() progressState {
		t.Helper()
		return evalValue[progressState](t, ctx, `(() => {
			const summary = document.querySelector('#tasks details[data-key="task:example/app:9"] > summary');
			if (!summary) return {};
			const bar = summary.querySelector('.progress-bar');
			const breakdown = summary.querySelector('.progress-breakdown');
			if (!bar || !breakdown) return {};
			const counts = {};
			for (const column of document.querySelectorAll('#units .unit-column')) {
				const key = column.dataset.column || '';
				const count = column.querySelector(':scope > h3 .column-count');
				counts[key] = count ? (count.textContent || '') : '';
			}
			return {
				role: bar.getAttribute('role') || '',
				aria: bar.getAttribute('aria-label') || '',
				title: bar.getAttribute('title') || '',
				breakdown: breakdown.textContent || '',
				visible: breakdown.getClientRects().length > 0,
				segments: Array.from(bar.querySelectorAll('.progress-segment'))
					.map((segment) => segment.dataset.column || ''),
				columns: Array.from(document.querySelectorAll('#units .unit-column'))
					.map((column) => column.dataset.column || ''),
				counts,
			};
		})()`)
	}
	check := func(label string, got progressState, breakdown string, segments []string, counts map[string]string) {
		t.Helper()
		wantAria := "Unit progress: " + breakdown
		if got.Role != "img" || got.Aria != wantAria || got.Title != wantAria {
			t.Errorf("%s progress bar = %+v, want role img aria/title %q", label, got, wantAria)
		}
		if got.Breakdown != breakdown || !got.Visible {
			t.Errorf("%s progress breakdown = %q visible=%v, want %q", label, got.Breakdown, got.Visible, breakdown)
		}
		if !slices.Equal(got.Segments, segments) {
			t.Errorf("%s progress segments = %v, want %v", label, got.Segments, segments)
		}
		for column, want := range counts {
			if got.Counts[column] != want {
				t.Errorf("%s units column %s count = %q, want %q", label, column, got.Counts[column], want)
			}
		}
	}

	renderValue(t, ctx, homepageUnitsData(
		[]any{buildTask("Dispatched", "In progress", "Submitted", "Boarded", "Landed", "Mystery")},
		nil,
		nil,
	), "example/app")
	expandSection(t, ctx, "tasks")
	first := read()
	check("initial", first,
		"1 Done, 1 Ready to land, 1 In review, 1 In progress, 1 Queued, 1 Other",
		[]string{"queued", "in-progress", "in-review", "ready-to-land", "done", "other"},
		map[string]string{
			"queued": "1", "in-progress": "1", "in-review": "1",
			"ready-to-land": "1", "done": "1", "other": "1",
		})
	if !slices.Equal(first.Columns, []string{"queued", "in-progress", "in-review", "ready-to-land", "done", "other"}) {
		t.Errorf("initial units columns = %v", first.Columns)
	}
	if got := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] > summary .task-landed`); got != "1 / 6 landed" {
		t.Errorf("initial task landed = %q, want 1 / 6 landed", got)
	}

	renderValue(t, ctx, homepageUnitsData(
		[]any{buildTask("Completed", "In progress", "Submitted", "Boarded", "Landed", "Mystery")},
		nil,
		nil,
	), "example/app")
	second := read()
	check("updated", second,
		"2 Done, 1 Ready to land, 1 In review, 1 In progress, 1 Other",
		[]string{"done", "in-progress", "in-review", "ready-to-land", "done", "other"},
		map[string]string{
			"queued": "0", "in-progress": "1", "in-review": "1",
			"ready-to-land": "1", "done": "2", "other": "1",
		})
	if got := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] > summary .task-landed`); got != "1 / 6 landed" {
		t.Errorf("updated task landed = %q, want 1 / 6 landed", got)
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
	for _, key := range []string{"ready-to-land", "done"} {
		expandUnitColumn(t, ctx, key)
	}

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
	for _, key := range []string{"in-review", "done"} {
		expandUnitColumn(t, ctx, key)
	}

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
	if got := countNodes(t, ctx, reviewSel+" > .column-body > .unit-card"); got != 5 {
		t.Errorf("in-review visible cards = %d, want 5", got)
	}
	if got := countNodes(t, ctx, reviewSel+" details"); got != 0 {
		t.Errorf("in-review collapse details = %d, want 0 for 5 cards", got)
	}

	doneSel := `#units [data-column="done"]`
	if got := countNodes(t, ctx, doneSel+" > .column-body > .unit-card"); got != 5 {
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
		if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
			ariaLabel: a.getAttribute("aria-label") || "",
		};
	})()`, jsLiteral(structuredRow+" a.issue-link")))
	if link.Href != "https://github.com/example/app/issues/17" {
		t.Errorf("structured blocked href = %q, want issue 17", link.Href)
	}
	if link.Text != "#17" {
		t.Errorf("structured blocked link text = %q, want #17 in single-project view", link.Text)
	}
	if link.AriaLabel != "example/app#17" {
		t.Errorf("structured blocked link aria-label = %q, want full issue", link.AriaLabel)
	}
	if link.Target != "_blank" || !strings.Contains(link.Rel, "noopener") {
		t.Errorf("structured blocked link target=%q rel=%q", link.Target, link.Rel)
	}
	rowText := queryText(t, ctx, structuredRow)
	for _, want := range []string{"blocked", "#17", "Target unit title"} {
		assertContains(t, rowText, want, "structured blocked row")
	}
	assertNotContains(t, rowText, "example/app#17", "structured blocked row")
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
	expandUnitColumn(t, ctx, "done")
	for _, id := range []string{"41", "42", "43", "44"} {
		expandUnitCard(t, ctx, fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id))
	}

	cardSel := `#units .unit-card[data-id="41"]`
	badge := evalValue[homepageUnitsLink](t, ctx, fmt.Sprintf(`(() => {
		const a = document.querySelector(%s);
		if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
			ariaLabel: a.getAttribute("aria-label") || "",
		};
	})()`, jsLiteral(cardSel+" .task-badge")))
	if badge.Href != "https://github.com/example/app/issues/9" {
		t.Errorf("finished owning task badge href = %q", badge.Href)
	}
	if badge.Text != "task #9" {
		t.Errorf("finished owning task badge text = %q, want task #9", badge.Text)
	}
	if badge.AriaLabel != "task example/app#9" {
		t.Errorf("finished owning task badge aria-label = %q, want task example/app#9", badge.AriaLabel)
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
		if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
			ariaLabel: a.getAttribute("aria-label") || "",
		};
	})()`)
	if badge.Href != "https://github.com/example/app/issues/9" {
		t.Errorf("active task badge href = %q", badge.Href)
	}
	if badge.Text != "task #9" {
		t.Errorf("active task badge text = %q, want task #9", badge.Text)
	}
	if badge.AriaLabel != "task example/app#9" {
		t.Errorf("active task badge aria-label = %q, want task example/app#9", badge.AriaLabel)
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
	expandUnitColumn(t, ctx, "ready-to-land")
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
		if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
			ariaLabel: a.getAttribute("aria-label") || "",
		};
	})()`, jsLiteral(cardSel+" .unit-title a.issue-link")))
	if link.Href != "https://github.com/example/app/issues/60" {
		t.Errorf("card issue href = %q", link.Href)
	}
	if link.Text != "#60" {
		t.Errorf("card issue text = %q, want #60 in single-project view", link.Text)
	}
	if link.AriaLabel != "example/app#60" {
		t.Errorf("card issue aria-label = %q, want example/app#60", link.AriaLabel)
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
	expandUnitColumn(t, ctx, "other")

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
	expandUnitColumn(t, ctx, "done")
	expandUnitColumn(t, ctx, "other")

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
	anchorsSafe := evalValue[bool](t, ctx, `Array.from(document.querySelectorAll("#units a[href]")).every((a) => {
		const href = a.getAttribute("href") || "";
		return href.startsWith("https://github.com/example/app/issues/") ||
			(a.classList.contains("task-view-link") && href === "#tasks");
	})`)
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
	expandUnitColumn(t, ctx, "done")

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
	expandUnitColumn(t, ctx, "done")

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
	expandUnitColumn(t, ctx, "done")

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
	for _, key := range []string{"ready-to-land", "done"} {
		expandUnitColumn(t, ctx, key)
	}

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
			const toggles = Array.from(document.querySelectorAll(".section-toggle, .column-toggle, .unit-toggle"));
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
		sectionCount, columnCount, unitCount := 0, 0, 0
		for i, height := range metrics.Heights {
			if strings.Contains(metrics.Classes[i], "section-toggle") {
				sectionCount++
			}
			if strings.Contains(metrics.Classes[i], "column-toggle") {
				columnCount++
			}
			if strings.Contains(metrics.Classes[i], "unit-toggle") {
				unitCount++
			}
			if height < 44 {
				t.Errorf("at %dpx %s height = %.1fpx, want at least 44px", width, metrics.Classes[i], height)
			}
		}
		if sectionCount != 4 || columnCount == 0 || unitCount == 0 {
			t.Errorf("at %dpx toggle counts = section %d column %d unit %d, want 4 and nonzero",
				width, sectionCount, columnCount, unitCount)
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
			["column", "#units .column-toggle"],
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
	for _, name := range []string{"section", "column", "unit"} {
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

func homepageUnitsBlocker(kind, text string, item any) map[string]any {
	return map[string]any{"kind": kind, "text": text, "item": item}
}

type homepageUnitColumnState struct {
	Key            string   `json:"key"`
	Classes        []string `json:"classes"`
	Priority       string   `json:"priority"`
	Collapsible    string   `json:"collapsible"`
	Expanded       string   `json:"expanded"`
	HeaderClass    string   `json:"headerClass"`
	HeaderTag      string   `json:"headerTag"`
	TogglePresent  bool     `json:"togglePresent"`
	ToggleType     string   `json:"toggleType"`
	ToggleExpanded string   `json:"toggleExpanded"`
	ToggleControls string   `json:"toggleControls"`
	ToggleFocusKey string   `json:"toggleFocusKey"`
	BodyPresent    bool     `json:"bodyPresent"`
	BodyID         string   `json:"bodyId"`
	BodyColumnKey  string   `json:"bodyColumnKey"`
	BodyHidden     bool     `json:"bodyHidden"`
	BodyVisible    bool     `json:"bodyVisible"`
	Label          string   `json:"label"`
	LabelVisible   bool     `json:"labelVisible"`
	Count          string   `json:"count"`
	CountVisible   bool     `json:"countVisible"`
	Blocked        string   `json:"blocked"`
	BlockedVisible bool     `json:"blockedVisible"`
	Cards          int      `json:"cards"`
	VisibleCards   int      `json:"visibleCards"`
	DirectCards    int      `json:"directCards"`
	EmptyText      string   `json:"emptyText"`
	EmptyData      bool     `json:"emptyData"`
}

func homepageUnitColumnStateFor(t *testing.T, ctx context.Context, key string) homepageUnitColumnState {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const column = document.querySelector(%s);
		if (!column) return null;
		const header = column.querySelector(":scope > h3");
		const toggle = header ? header.querySelector(":scope > .column-toggle") : null;
		const controls = toggle ? (toggle.getAttribute("aria-controls") || "") : "";
		const body = controls ? document.getElementById(controls) : null;
		const cards = body ? Array.from(body.querySelectorAll(".unit-card")) : Array.from(column.querySelectorAll(".unit-card"));
		const visible = (el) => Boolean(el && el.getClientRects().length > 0);
		const label = header ? header.querySelector(".column-label") : null;
		const count = header ? header.querySelector(".column-count") : null;
		const blocked = header ? header.querySelector(".column-blocked-count") : null;
		const empty = column.querySelector(":scope > p.empty[data-empty]");
		return {
			key: column.dataset.column || "",
			classes: Array.from(column.classList),
			priority: column.dataset.priority || "",
			collapsible: column.dataset.collapsible || "",
			expanded: column.dataset.expanded || "",
			headerClass: header ? header.className : "",
			headerTag: header ? header.tagName : "",
			togglePresent: Boolean(toggle),
			toggleType: toggle ? (toggle.getAttribute("type") || "") : "",
			toggleExpanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			toggleControls: controls,
			toggleFocusKey: toggle ? (toggle.dataset.focusKey || "") : "",
			bodyPresent: Boolean(body),
			bodyId: body ? body.id : "",
			bodyColumnKey: body ? (body.dataset.columnKey || "") : "",
			bodyHidden: body ? body.hidden : false,
			bodyVisible: visible(body),
			label: label ? label.textContent : "",
			labelVisible: visible(label),
			count: count ? count.textContent : "",
			countVisible: visible(count),
			blocked: blocked ? blocked.textContent : "",
			blockedVisible: visible(blocked),
			cards: cards.length,
			visibleCards: cards.filter(visible).length,
			directCards: Array.from(column.children).filter((el) => el.classList.contains("unit-card")).length,
			emptyText: empty ? empty.textContent : "",
			emptyData: Boolean(empty),
		};
	})()`, jsLiteral(fmt.Sprintf(`#units .unit-column[data-column="%s"]`, key)))
	return evalValue[homepageUnitColumnState](t, ctx, expr)
}

type homepageUnitColumnRect struct {
	Key   string  `json:"key"`
	Top   float64 `json:"top"`
	Left  float64 `json:"left"`
	Width float64 `json:"width"`
}

func homepageUnitColumnRects(t *testing.T, ctx context.Context) []homepageUnitColumnRect {
	t.Helper()
	return evalValue[[]homepageUnitColumnRect](t, ctx, `Array.from(document.querySelectorAll("#units .unit-column")).map((column) => {
		const rect = column.getBoundingClientRect();
		return { key: column.dataset.column || "", top: rect.top, left: rect.left, width: rect.width };
	})`)
}

// TestHomepageUnitsColumnPriorityCollapseAndLayout checks default column
// states, compact empty columns, header counts and desktop/narrow layouts.
func TestHomepageUnitsColumnPriorityCollapseAndLayout(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}

	queuedBlocked := homepageUnitsUnit(1, "example/app", "Dispatched")
	queuedBlocked["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#17", homepageUnitsItem(17, "unit", "Target", "example/app#17", "In progress")),
	}
	queuedNormal := homepageUnitsUnit(2, "example/app", "Dispatched")
	inProgressBlocked := homepageUnitsUnit(3, "example/app", "In progress")
	inProgressBlocked["blocked"] = []any{homepageUnitsBlocker("pending", "Waiting for a decision", nil)}
	inProgressNormal := homepageUnitsUnit(4, "example/app", "In progress")
	reviewBlocked := homepageUnitsUnit(5, "example/app", "Submitted")
	reviewBlocked["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#17", homepageUnitsItem(17, "unit", "Target", "example/app#17", "In progress")),
	}
	reviewNormal := homepageUnitsUnit(6, "example/app", "Submitted")
	other := homepageUnitsUnit(7, "example/app", "Mystery")
	other["blocked"] = []any{homepageUnitsBlocker("dependency", "Other blocker", nil)}
	finished := []any{
		homepageUnitsFinished("example/app", 101, "Landed", "2026-12-16T10:00:00+08:00"),
		homepageUnitsFinished("example/app", 102, "Completed", "2026-12-16T11:00:00+08:00"),
	}
	renderValue(t, ctx, homepageUnitsData(
		nil,
		[]any{queuedBlocked, queuedNormal, inProgressBlocked, inProgressNormal, reviewBlocked, reviewNormal, other},
		finished,
	), "example/app")

	wantOrder := []string{"queued", "in-progress", "in-review", "ready-to-land", "done", "other"}
	states := make(map[string]homepageUnitColumnState, len(wantOrder))
	for _, key := range wantOrder {
		states[key] = homepageUnitColumnStateFor(t, ctx, key)
		if states[key].Key != key {
			t.Fatalf("column %s state key = %q", key, states[key].Key)
		}
	}
	for _, key := range []string{"queued", "in-progress"} {
		got := states[key]
		if !slices.Contains(got.Classes, "is-priority") || got.Priority != "true" || got.Collapsible != "" || got.Expanded != "" {
			t.Errorf("%s priority state = %+v", key, got)
		}
		if got.HeaderTag != "H3" || got.HeaderClass != "column-header" || got.TogglePresent {
			t.Errorf("%s priority header = tag %q class %q toggle %v, want plain h3", key, got.HeaderTag, got.HeaderClass, got.TogglePresent)
		}
		if got.BodyPresent || got.DirectCards != 2 || got.VisibleCards != 2 {
			t.Errorf("%s priority card layout = body %v direct %d visible %d, want 2 direct visible cards", key, got.BodyPresent, got.DirectCards, got.VisibleCards)
		}
		wantLabel := map[string]string{"queued": "Queued", "in-progress": "In progress"}[key]
		if got.Label != wantLabel {
			t.Errorf("%s label = %q, want %q", key, got.Label, wantLabel)
		}
		if got.Count != "2" || got.Blocked != "1 blocked" || !got.LabelVisible || !got.CountVisible || !got.BlockedVisible {
			t.Errorf("%s header visibility = %+v", key, got)
		}
	}
	for _, key := range []string{"in-review", "done", "other"} {
		got := states[key]
		if !slices.Contains(got.Classes, "is-collapsible") || got.Collapsible != "true" || got.Expanded != "false" {
			t.Errorf("%s collapsed state = %+v", key, got)
		}
		wantCount := "2"
		wantBlocked := "1 blocked"
		wantCards := 2
		if key == "other" {
			wantCount = "1"
			wantCards = 1
		}
		if key == "done" {
			wantBlocked = ""
		}
		if !got.TogglePresent || got.ToggleType != "button" || got.ToggleExpanded != "false" ||
			got.ToggleControls != "units-column-"+key+"-body" ||
			got.ToggleFocusKey != "units-column:"+key {
			t.Errorf("%s toggle = %+v", key, got)
		}
		if !got.BodyPresent || got.BodyID != "units-column-"+key+"-body" ||
			got.BodyColumnKey != "units-column:"+key || !got.BodyHidden || got.BodyVisible {
			t.Errorf("%s column body = %+v", key, got)
		}
		if got.Cards != wantCards || got.VisibleCards != 0 {
			t.Errorf("%s cards = %d visible %d, want %d collapsed", key, got.Cards, got.VisibleCards, wantCards)
		}
		if !got.LabelVisible || !got.CountVisible || got.Count != wantCount ||
			got.Blocked != wantBlocked || got.BlockedVisible != (wantBlocked != "") {
			t.Errorf("%s collapsed header = %+v, want count %q blocked %q", key, got, wantCount, wantBlocked)
		}
	}
	empty := states["ready-to-land"]
	if !slices.Contains(empty.Classes, "is-empty") || slices.Contains(empty.Classes, "is-priority") ||
		slices.Contains(empty.Classes, "is-collapsible") || empty.TogglePresent || empty.BodyPresent {
		t.Errorf("empty column state = %+v", empty)
	}
	if empty.Label != "Ready to land" || empty.Count != "0" || empty.EmptyText != "None" || !empty.EmptyData ||
		!empty.LabelVisible || !empty.CountVisible || empty.Cards != 0 {
		t.Errorf("empty compact column = %+v", empty)
	}

	controls := evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#units .column-toggle")).map((button) => button.getAttribute("aria-controls") || "")`)
	if !slices.Equal(controls, []string{"units-column-in-review-body", "units-column-done-body", "units-column-other-body"}) {
		t.Errorf("column toggle controls = %v", controls)
	}
	if !evalValue[bool](t, ctx, `(() => {
		const ids = Array.from(document.querySelectorAll("#units .column-toggle")).map((button) => button.getAttribute("aria-controls") || "");
		return new Set(ids).size === ids.length && ids.every((id) => {
			const target = document.getElementById(id);
			return Boolean(target && target.hasAttribute("data-column-body") && target.dataset.columnKey === "units-column:" + id.replace(/^units-column-([^-]+(?:-[^-]+)*)-body$/, "$1"));
		});
	})()`) {
		t.Error("column toggle aria-controls targets should exist and have unique matching ids")
	}

	rects := homepageUnitColumnRects(t, ctx)
	if len(rects) != len(wantOrder) {
		t.Fatalf("column rects = %d, want %d", len(rects), len(wantOrder))
	}
	for i, rect := range rects {
		if rect.Key != wantOrder[i] {
			t.Errorf("column rect %d key = %q, want %q", i, rect.Key, wantOrder[i])
		}
		if i > 0 {
			if rect.Left <= rects[i-1].Left {
				t.Errorf("column %s left = %.1f, want after %s left %.1f", rect.Key, rect.Left, rects[i-1].Key, rects[i-1].Left)
			}
			if v := rect.Top - rects[0].Top; v > 0.5 || v < -0.5 {
				t.Errorf("column %s top = %.1f, want same row as %.1f", rect.Key, rect.Top, rects[0].Top)
			}
		}
	}
	width := func(key string) float64 {
		t.Helper()
		for _, rect := range homepageUnitColumnRects(t, ctx) {
			if rect.Key == key {
				return rect.Width
			}
		}
		t.Fatalf("column %s has no rect", key)
		return 0
	}
	priorityMin := width("queued")
	if width("in-progress") < priorityMin {
		priorityMin = width("in-progress")
	}
	collapsedMax := width("in-review")
	for _, key := range []string{"done", "other"} {
		if w := width(key); w > collapsedMax {
			collapsedMax = w
		}
	}
	emptyWidth := width("ready-to-land")
	if priorityMin <= collapsedMax || priorityMin <= emptyWidth {
		t.Errorf("priority width %.1f should exceed collapsed %.1f and empty %.1f", priorityMin, collapsedMax, emptyWidth)
	}
	if emptyWidth > collapsedMax+0.5 {
		t.Errorf("empty width %.1f should not exceed collapsed width %.1f", emptyWidth, collapsedMax)
	}
	reviewCollapsed := width("in-review")
	expandUnitColumn(t, ctx, "in-review")
	if got := width("in-review"); got <= reviewCollapsed || got <= emptyWidth {
		t.Errorf("expanded in-review width = %.1f, want wider than collapsed %.1f and empty %.1f", got, reviewCollapsed, emptyWidth)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.Expanded != "true" || got.BodyHidden || !got.BodyVisible || got.VisibleCards != 2 {
		t.Errorf("expanded in-review state = %+v", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "done"); got.Expanded != "false" || !got.BodyHidden {
		t.Errorf("expanding in-review changed done column: %+v", got)
	}

	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("failed to set narrow viewport: %v", err)
	}
	narrow := evalValue[struct {
		InnerWidth      int     `json:"innerWidth"`
		ScrollWidth     int     `json:"scrollWidth"`
		BodyScrollWidth int     `json:"bodyScrollWidth"`
		BoardScroll     int     `json:"boardScroll"`
		BoardClient     int     `json:"boardClient"`
		TopBlockers     float64 `json:"topBlockers"`
		SameRow         bool    `json:"sameRow"`
	}](t, ctx, `(() => {
		const board = document.querySelector("#units .units-board");
		const top = document.querySelector("#units .top-blockers");
		const tops = Array.from(document.querySelectorAll("#units .unit-column")).map((column) => column.getBoundingClientRect().top);
		return {
			innerWidth: window.innerWidth,
			scrollWidth: document.documentElement.scrollWidth,
			bodyScrollWidth: document.body.scrollWidth,
			boardScroll: board ? board.scrollWidth : 0,
			boardClient: board ? board.clientWidth : 0,
			topBlockers: top ? top.getBoundingClientRect().right : 0,
			sameRow: tops.every((value) => Math.abs(value - tops[0]) <= 0.5),
		};
	})()`)
	if narrow.InnerWidth != 360 {
		t.Errorf("narrow viewport width = %d, want 360", narrow.InnerWidth)
	}
	if narrow.ScrollWidth > narrow.InnerWidth || narrow.BodyScrollWidth > narrow.InnerWidth {
		t.Errorf("at 360px page scrollWidth = %d body = %d, want at most %d",
			narrow.ScrollWidth, narrow.BodyScrollWidth, narrow.InnerWidth)
	}
	if narrow.BoardScroll <= narrow.BoardClient {
		t.Errorf("at 360px board should scroll horizontally: scroll %d client %d", narrow.BoardScroll, narrow.BoardClient)
	}
	if !narrow.SameRow {
		t.Error("at 360px board columns should stay on one row with internal horizontal scroll")
	}
	if narrow.TopBlockers > float64(narrow.InnerWidth)+0.5 {
		t.Errorf("at 360px Top blockers right = %.1f, beyond viewport %d", narrow.TopBlockers, narrow.InnerWidth)
	}
}

// TestHomepageUnitsColumnToggleInteractionAndPersistence checks real mouse and
// keyboard column toggles, their independence and state persistence on refresh.
func TestHomepageUnitsColumnToggleInteractionAndPersistence(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}

	review1 := homepageUnitsUnit(21, "example/app", "Submitted")
	review1["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#17", homepageUnitsItem(17, "unit", "Target", "example/app#17", "In progress")),
	}
	review2 := homepageUnitsUnit(22, "example/app", "Submitted")
	done1 := homepageUnitsFinished("example/app", 31, "Landed", "2026-12-17T07:00:00+08:00")
	done2 := homepageUnitsFinished("example/app", 32, "Completed", "2026-12-17T08:00:00+08:00")
	data := homepageUnitsData(nil, []any{review1, review2}, []any{done1, done2})

	renderValue(t, ctx, data, "example/app")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "false" || !got.BodyHidden || got.Expanded != "false" {
		t.Fatalf("in-review initial state = %+v", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "done"); got.ToggleExpanded != "false" || !got.BodyHidden || got.Expanded != "false" {
		t.Fatalf("done initial state = %+v", got)
	}

	clickToggle := func(key string) {
		t.Helper()
		point := evalValue[struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
		}](t, ctx, fmt.Sprintf(`(() => {
			const button = document.querySelector(%s);
			if (!button) return { x: 0, y: 0 };
			button.scrollIntoView({ block: "center", inline: "center" });
			const rect = button.getBoundingClientRect();
			const x = rect.left + rect.width / 2;
			const y = rect.top + rect.height / 2;
			const hit = document.elementFromPoint(x, y);
			if (x <= 0 || y <= 0 || x >= window.innerWidth || y >= window.innerHeight) return { x: 0, y: 0 };
			if (!hit || !button.contains(hit)) return { x: 0, y: 0 };
			return { x, y };
		})()`, jsLiteral(fmt.Sprintf(`#units .unit-column[data-column="%s"] .column-toggle`, key))))
		if point.X <= 0 || point.Y <= 0 {
			t.Fatalf("column %s toggle is not clickable in the viewport", key)
		}
		if _, err := chromedp.Run(ctx, chromedp.MouseClickXY(point.X, point.Y)); err != nil {
			t.Fatalf("mouse click on %s toggle failed: %v", key, err)
		}
	}

	clickToggle("in-review")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "true" || got.BodyHidden || !got.BodyVisible || got.Expanded != "true" || got.VisibleCards != 2 {
		t.Fatalf("in-review after mouse click = %+v", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "done"); got.ToggleExpanded != "false" || !got.BodyHidden || got.Expanded != "false" {
		t.Errorf("done changed when in-review opened: %+v", got)
	}
	if got := evalValue[string](t, ctx, `document.querySelector("#needs .section-toggle").getAttribute("aria-expanded") || ""`); got != "false" {
		t.Errorf("Needs you section changed to %q after column click", got)
	}
	clickToggle("in-review")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "false" || !got.BodyHidden || got.Expanded != "false" || got.VisibleCards != 0 {
		t.Fatalf("in-review after second mouse click = %+v", got)
	}

	// Native keyboard activation via Enter and Space keeps focus on the toggle.
	focusToggle := func(key string) {
		t.Helper()
		if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
			const button = document.querySelector(%s);
			if (!button) return false;
			button.scrollIntoView({ block: "center", inline: "center" });
			button.focus();
			return document.activeElement === button;
		})()`, jsLiteral(fmt.Sprintf(`#units .unit-column[data-column="%s"] .column-toggle`, key)))) {
			t.Fatalf("failed to focus %s column toggle", key)
		}
	}
	pressKey := func(keys string) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent(keys)); err != nil {
			t.Fatalf("key event %q failed: %v", keys, err)
		}
	}
	activeFocus := func() string {
		t.Helper()
		return evalValue[string](t, ctx, `document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || "") : ""`)
	}

	focusToggle("in-review")
	pressKey("\r")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "true" || got.BodyHidden || got.Expanded != "true" || got.VisibleCards != 2 {
		t.Fatalf("in-review after Enter = %+v", got)
	}
	if got := activeFocus(); got != "units-column:in-review" {
		t.Errorf("focus after Enter = %q, want units-column:in-review", got)
	}
	pressKey(" ")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "false" || !got.BodyHidden || got.Expanded != "false" {
		t.Fatalf("in-review after Space = %+v", got)
	}
	if got := activeFocus(); got != "units-column:in-review" {
		t.Errorf("focus after Space = %q, want units-column:in-review", got)
	}
	pressKey(" ")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "true" || got.BodyHidden || got.VisibleCards != 2 {
		t.Fatalf("in-review after second Space = %+v", got)
	}
	if got := activeFocus(); got != "units-column:in-review" {
		t.Errorf("focus after second Space = %q, want units-column:in-review", got)
	}

	// Column toggles do not change other columns, top blocker links or open cards.
	clickToggle("done")
	if got := homepageUnitColumnStateFor(t, ctx, "done"); got.ToggleExpanded != "true" || got.BodyHidden || got.Expanded != "true" || got.VisibleCards != 2 {
		t.Fatalf("done after mouse click = %+v", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "true" || got.BodyHidden || got.Expanded != "true" {
		t.Errorf("done click changed in-review: %+v", got)
	}
	expandUnitCard(t, ctx, `#units .unit-card[data-id="31"]`)
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector("#units .top-blocker a.issue-link");
		if (!link) return false;
		const prevent = (event) => event.preventDefault();
		link.addEventListener("click", prevent);
		link.click();
		link.removeEventListener("click", prevent);
		return true;
	})()`) {
		t.Fatal("failed to click Top blockers link")
	}
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "true" || got.BodyHidden || got.Expanded != "true" {
		t.Errorf("Top blockers link click changed in-review: %+v", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "done"); got.ToggleExpanded != "true" || got.BodyHidden || got.Expanded != "true" || got.VisibleCards != 2 {
		t.Errorf("Top blockers link click changed done: %+v", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector('#units .unit-card[data-id="31"] .unit-toggle');
		const details = toggle ? document.getElementById(toggle.getAttribute("aria-controls") || "") : null;
		return Boolean(toggle && details && toggle.getAttribute("aria-expanded") === "true" && !details.hidden);
	})()`); !got {
		t.Error("open card details should stay open after column and Top blockers link clicks")
	}
	clickToggle("in-review")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "false" || !got.BodyHidden {
		t.Errorf("in-review after collapse = %+v", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector('#units .unit-card[data-id="31"] .unit-toggle');
		const details = toggle ? document.getElementById(toggle.getAttribute("aria-controls") || "") : null;
		return Boolean(toggle && details && toggle.getAttribute("aria-expanded") === "true" && !details.hidden);
	})()`); !got {
		t.Error("collapsing another column closed card details")
	}

	// Refresh keeps open columns and focus; a newly appearing column starts collapsed.
	focusToggle("in-review")
	pressKey("\r")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "true" || got.BodyHidden {
		t.Fatalf("in-review before refresh = %+v", got)
	}
	ready := homepageUnitsUnit(24, "example/app", "Boarded")
	data = homepageUnitsData(nil, []any{review1, review2, ready}, []any{done1, done2})
	renderValue(t, ctx, data, "example/app")
	if got := homepageUnitColumnStateFor(t, ctx, "in-review"); got.ToggleExpanded != "true" || got.BodyHidden || !got.BodyVisible || got.Expanded != "true" || got.VisibleCards != 2 {
		t.Errorf("in-review after refresh = %+v", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "done"); got.ToggleExpanded != "true" || got.BodyHidden || got.Expanded != "true" {
		t.Errorf("done after refresh = %+v", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); got.TogglePresent != true || got.ToggleExpanded != "false" || !got.BodyHidden || got.Expanded != "false" {
		t.Errorf("new ready-to-land column should start collapsed: %+v", got)
	}
	if got := activeFocus(); got != "units-column:in-review" {
		t.Errorf("focus after refresh = %q, want units-column:in-review", got)
	}
}

// TestHomepageUnitsTopBlockers checks aggregation, ordering, the five item
// limit, details expansion, project filtering, links and the empty state.
func TestHomepageUnitsTopBlockers(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	target17 := homepageUnitsItem(17, "unit", "Statistics trend chart", "example/app#17", "In progress")
	target17Case := homepageUnitsItem(17, "unit", "Statistics trend chart", "Example/App#17", "In progress")
	target18 := homepageUnitsItem(18, "unit", "Fetch data", "example/app#18", "In progress")
	target19 := homepageUnitsItem(19, "unit", "Verify deployment", "example/app#19", "In progress")
	noIssueTarget := homepageUnitsItem(20, "unit", "Structured no issue", "", "In progress")
	units := []any{
		homepageUnitsUnit(1, "example/app", "Dispatched"),
		homepageUnitsUnit(2, "example/app", "Dispatched"),
		homepageUnitsUnit(3, "example/app", "Dispatched"),
		homepageUnitsUnit(4, "example/app", "Dispatched"),
		homepageUnitsUnit(5, "example/app", "Dispatched"),
		homepageUnitsUnit(6, "example/app", "Dispatched"),
		homepageUnitsUnit(7, "example/app", "Dispatched"),
		homepageUnitsUnit(8, "example/app", "Dispatched"),
		homepageUnitsUnit(9, "example/app", "Dispatched"),
		homepageUnitsUnit(10, "example/app", "Dispatched"),
		homepageUnitsUnit(11, "example/app", "Dispatched"),
	}
	units[0].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#999 (Unit 888) to land", target17),
		homepageUnitsBlocker("dependency", "waiting for example/app#999 (Unit 888) to land", target17),
	}
	units[1].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#999 to land", target17Case),
	}
	units[2].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#17 again", target17),
	}
	units[3].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#18", target18),
	}
	units[4].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#18", target18),
	}
	units[5].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("pending", "Waiting for a decision: Deploy?", nil),
	}
	units[6].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("pending", "Waiting for a decision: Deploy?", nil),
	}
	units[7].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("external", "CI queue", nil),
	}
	units[8].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#19", target19),
	}
	units[9].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for Unit 20", noIssueTarget),
	}
	units[10].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("external", "Zeta blocker", nil),
	}
	renderValue(t, ctx, homepageUnitsData(nil, units, nil), "example/app")

	top := evalValue[struct {
		Tag          string `json:"tag"`
		Role         string `json:"role"`
		LabelledBy   string `json:"labelledBy"`
		HeadingID    string `json:"headingId"`
		Heading      string `json:"heading"`
		Count        string `json:"count"`
		MainItems    int    `json:"mainItems"`
		MorePresent  bool   `json:"morePresent"`
		MoreKey      string `json:"moreKey"`
		MoreSummary  string `json:"moreSummary"`
		MoreFocusKey string `json:"moreFocusKey"`
		MoreOpen     bool   `json:"moreOpen"`
	}](t, ctx, `(() => {
		const section = document.querySelector("#units .top-blockers");
		const heading = section ? section.querySelector(".top-blockers-heading") : null;
		const count = section ? section.querySelector(".top-blockers-count") : null;
		const more = section ? section.querySelector("details.blocker-collapse") : null;
		const summary = more ? more.querySelector(":scope > summary") : null;
		const list = section ? section.querySelector(":scope > ul.top-blockers-list") : null;
		return {
			tag: section ? section.tagName : "",
			role: section ? (section.getAttribute("role") || "") : "",
			labelledBy: section ? (section.getAttribute("aria-labelledby") || "") : "",
			headingId: heading ? heading.id : "",
			heading: heading ? heading.textContent : "",
			count: count ? count.textContent : "",
			mainItems: list ? list.querySelectorAll(":scope > li.top-blocker").length : 0,
			morePresent: Boolean(more),
			moreKey: more ? (more.dataset.key || "") : "",
			moreSummary: summary ? summary.textContent : "",
			moreFocusKey: summary ? (summary.dataset.focusKey || "") : "",
			moreOpen: Boolean(more && more.open),
		};
	})()`)
	if top.Role != "region" || top.LabelledBy != "units-blockers-heading" || top.HeadingID != "units-blockers-heading" {
		t.Errorf("Top blockers ARIA = %+v", top)
	}
	if top.Heading != "Top blockers (7)" || top.Count != "(7)" {
		t.Errorf("Top blockers heading/count = %q/%q, want Top blockers (7)/(7)", top.Heading, top.Count)
	}
	if top.MainItems != 5 || !top.MorePresent || top.MoreKey != "units-blockers-more" ||
		top.MoreSummary != "2 more blockers" || top.MoreFocusKey != "units-blockers-more" || top.MoreOpen {
		t.Errorf("Top blockers limit/details = %+v", top)
	}

	type topBlockerRow struct {
		Key      string `json:"key"`
		Text     string `json:"text"`
		Href     string `json:"href"`
		LinkText string `json:"linkText"`
		LinkID   bool   `json:"linkId"`
		Target   string `json:"target"`
		Rel      string `json:"rel"`
		Title    string `json:"title"`
		TextBody string `json:"textBody"`
		Count    string `json:"count"`
		Anchors  int    `json:"anchors"`
	}
	readRows := func(selector string) []topBlockerRow {
		t.Helper()
		return evalValue[[]topBlockerRow](t, ctx, fmt.Sprintf(`Array.from(document.querySelectorAll(%s)).map((item) => {
			const link = item.querySelector("a.issue-link");
			const ref = item.querySelector(".issue-ref");
			const title = item.querySelector(".top-blocker-title");
			const text = item.querySelector(".top-blocker-text");
			const count = item.querySelector(".top-blocker-count");
			return {
				key: item.dataset.blockerKey || "",
				text: item.textContent || "",
				href: link ? (link.getAttribute("href") || "") : "",
				linkText: link ? link.textContent : (ref ? ref.textContent : ""),
				linkId: Boolean((link || ref) && (link || ref).classList.contains("issue-id")),
				target: link ? (link.getAttribute("target") || "") : "",
				rel: link ? (link.getAttribute("rel") || "") : "",
				title: title ? title.textContent : "",
				textBody: text ? text.textContent : "",
				count: count ? count.textContent : "",
				anchors: item.querySelectorAll("a").length,
			};
		})`, jsLiteral(selector)))
	}
	mainRows := readRows("#units .top-blockers > ul.top-blockers-list > li.top-blocker")
	if len(mainRows) != 5 {
		t.Fatalf("main Top blocker rows = %d, want 5", len(mainRows))
	}
	if mainRows[0].LinkText != "#17" || mainRows[0].Href != "https://github.com/example/app/issues/17" ||
		mainRows[0].Target != "_blank" || !strings.Contains(mainRows[0].Rel, "noopener") ||
		!mainRows[0].LinkID || mainRows[0].Title != "Statistics trend chart" ||
		mainRows[0].Count != "3 units" || mainRows[0].Anchors != 1 {
		t.Errorf("top blocker 0 = %+v", mainRows[0])
	}
	for _, unwanted := range []string{"999", "888", "waiting for"} {
		assertNotContains(t, mainRows[0].Text, unwanted, "structured Top blocker ignores prose")
	}
	if mainRows[1].LinkText != "#18" || mainRows[1].Title != "Fetch data" || mainRows[1].Count != "2 units" {
		t.Errorf("top blocker 1 = %+v", mainRows[1])
	}
	if mainRows[2].TextBody != "Waiting for a decision: Deploy?" || mainRows[2].Count != "2 units" || mainRows[2].Anchors != 0 {
		t.Errorf("top blocker 2 = %+v", mainRows[2])
	}
	if mainRows[3].TextBody != "CI queue" || mainRows[3].Count != "1 unit" || mainRows[3].Anchors != 0 {
		t.Errorf("top blocker 3 = %+v", mainRows[3])
	}
	if mainRows[4].LinkText != "#19" || mainRows[4].Title != "Verify deployment" || mainRows[4].Count != "1 unit" {
		t.Errorf("top blocker 4 = %+v", mainRows[4])
	}
	moreRows := readRows("#units details.blocker-collapse ul.top-blockers-list > li.top-blocker")
	if len(moreRows) != 2 {
		t.Fatalf("more Top blocker rows = %d, want 2", len(moreRows))
	}
	if moreRows[0].LinkText != "Unit 20" || moreRows[0].Title != "Structured no issue" ||
		moreRows[0].Count != "1 unit" || moreRows[0].Anchors != 0 || moreRows[0].LinkID {
		t.Errorf("top blocker 5 = %+v", moreRows[0])
	}
	if moreRows[1].TextBody != "Zeta blocker" || moreRows[1].Count != "1 unit" || moreRows[1].Anchors != 0 {
		t.Errorf("top blocker 6 = %+v", moreRows[1])
	}
	if mainRows[0].Key == "" || moreRows[0].Key == "" || mainRows[0].Key == moreRows[0].Key {
		t.Errorf("Top blocker keys = %q / %q, want stable distinct keys", mainRows[0].Key, moreRows[0].Key)
	}

	// Details expansion and open state survive a content-changing refresh.
	if !evalValue[bool](t, ctx, `(() => {
		const summary = document.querySelector('#units details[data-key="units-blockers-more"] > summary');
		if (!summary) return false;
		summary.click();
		return Boolean(summary.parentElement && summary.parentElement.open);
	})()`) {
		t.Fatal("Top blockers details did not expand from summary click")
	}
	units[7].(map[string]any)["blocked"] = []any{
		homepageUnitsBlocker("external", "CI queue updated", nil),
	}
	renderValue(t, ctx, homepageUnitsData(nil, units, nil), "example/app")
	if !evalValue[bool](t, ctx, `(() => {
		const more = document.querySelector('#units details[data-key="units-blockers-more"]');
		return Boolean(more && more.open);
	})()`) {
		t.Error("Top blockers details closed after refresh")
	}
	if texts := attrTexts(t, ctx, "#units .top-blockers > ul.top-blockers-list .top-blocker-text"); !slices.Contains(texts, "CI queue updated") {
		t.Errorf("updated Top blocker texts = %v, want CI queue updated", texts)
	}

	// Project filtering and cross-project issue labels.
	appUnit := homepageUnitsUnit(41, "example/app", "Dispatched")
	appUnit["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#17", target17),
		homepageUnitsBlocker("pending", "Same blocker", nil),
	}
	webUnit := homepageUnitsUnit(42, "example/web", "Dispatched")
	webUnit["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#17", target17),
		homepageUnitsBlocker("pending", "Same blocker", nil),
	}
	projectData := homepageUnitsData(nil, []any{appUnit, webUnit}, nil)

	renderValue(t, ctx, projectData, "example/app")
	appRows := readRows("#units .top-blocker")
	if len(appRows) != 2 || appRows[0].LinkText != "#17" || appRows[0].Count != "1 unit" ||
		appRows[1].TextBody != "Same blocker" || appRows[1].Count != "1 unit" {
		t.Errorf("app project Top blockers = %+v", appRows)
	}
	renderValue(t, ctx, projectData, "example/web")
	webRows := readRows("#units .top-blocker")
	if len(webRows) != 2 || webRows[0].LinkText != "example/app#17" || webRows[0].Count != "1 unit" ||
		webRows[1].TextBody != "Same blocker" || webRows[1].Count != "1 unit" {
		t.Errorf("web project Top blockers = %+v", webRows)
	}
	renderValue(t, ctx, projectData, "")
	allRows := readRows("#units .top-blocker")
	if len(allRows) != 3 || allRows[0].LinkText != "example/app#17" || allRows[0].Count != "2 units" {
		t.Errorf("all-project Top blockers = %+v", allRows)
	}
	if allRows[1].TextBody != "Same blocker" || allRows[1].Count != "1 unit" ||
		allRows[2].TextBody != "Same blocker" || allRows[2].Count != "1 unit" ||
		allRows[1].Key == allRows[2].Key {
		t.Errorf("all-project text blockers = %+v, want two source-project groups", allRows)
	}

	renderValue(t, ctx, homepageUnitsData(nil, nil, nil), "")
	empty := evalValue[struct {
		Heading string `json:"heading"`
		Count   string `json:"count"`
		Empty   string `json:"empty"`
		Data    bool   `json:"data"`
		Lists   int    `json:"lists"`
		More    bool   `json:"more"`
	}](t, ctx, `(() => {
		const section = document.querySelector("#units .top-blockers");
		const heading = section ? section.querySelector(".top-blockers-heading") : null;
		const empty = section ? section.querySelector(".top-blockers-empty") : null;
		return {
			heading: heading ? heading.textContent : "",
			count: section ? (section.querySelector(".top-blockers-count") || {}).textContent || "" : "",
			empty: empty ? empty.textContent : "",
			data: Boolean(empty && empty.hasAttribute("data-empty")),
			lists: section ? section.querySelectorAll("ul").length : 0,
			more: Boolean(section && section.querySelector("details")),
		};
	})()`)
	if empty.Heading != "Top blockers (0)" || empty.Count != "(0)" || empty.Empty != "No blocked units." ||
		empty.Data || empty.Lists != 0 || empty.More {
		t.Errorf("empty Top blockers = %+v", empty)
	}
	if got := countNodes(t, ctx, "#units [data-empty]"); got != 5 {
		t.Errorf("empty units data-empty markers = %d, want 5 columns only", got)
	}
}

// TestHomepageUnitsSingleProjectDeduplicationAndIssueID checks shortened issue
// text and nowrap IDs in single-project views while all-project views stay full.
func TestHomepageUnitsSingleProjectDeduplicationAndIssueID(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	longURL := "https://example.com/" + strings.Repeat("b", 200)

	sameProject := homepageUnitsUnit(60, "example/app", "In progress")
	crossProject := homepageUnitsUnit(61, "example/app", "In progress")
	crossProject["item"] = homepageUnitsItem(61, "unit", "Cross project", "other/repo#61", "In progress")
	fallback := homepageUnitsUnit(62, "example/app", "In progress")
	fallback["item"] = homepageUnitsItem(62, "unit", "Fallback", longURL, "In progress")
	taskUnit := homepageUnitsUnit(70, "example/app", "In progress")
	taskUnit["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#17", homepageUnitsItem(17, "unit", "Target", "example/app#17", "In progress")),
	}
	taskUnit2 := homepageUnitsUnit(71, "example/app", "In progress")
	taskUnit2["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for other/repo#22", homepageUnitsItem(22, "unit", "Other target", "other/repo#22", "In progress")),
	}
	task := homepageUnitsTask("example/app", 9, []any{taskUnit, taskUnit2})
	finished := homepageUnitsFinished("example/app", 80, "Landed", "2026-12-16T10:00:00+08:00")
	finished["task"] = homepageUnitsItem(91, "task", "Other task", "other/repo#9", "In progress")
	data := homepageUnitsData([]any{task}, []any{sameProject, crossProject, fallback}, []any{finished})

	readIssue := func(selector string) homepageUnitsLink {
		t.Helper()
		return evalValue[homepageUnitsLink](t, ctx, fmt.Sprintf(`(() => {
			const node = document.querySelector(%s);
			if (!node) return { href: "", text: "", target: "", rel: "" };
			return {
				href: node.getAttribute("href") || "",
				text: node.textContent || "",
				target: node.getAttribute("target") || "",
				rel: node.getAttribute("rel") || "",
			};
		})()`, jsLiteral(selector)))
	}
	renderValue(t, ctx, data, " EXAMPLE/APP ")
	expandUnitColumn(t, ctx, "done")

	sameCard := `#units .unit-card[data-id="60"]`
	if got := readIssue(sameCard + " .unit-title .issue-link"); got.Text != "#60" ||
		got.Href != "https://github.com/example/app/issues/60" || got.Target != "_blank" || !strings.Contains(got.Rel, "noopener") {
		t.Errorf("single-project same repo card link = %+v", got)
	}
	if got := evalValue[string](t, ctx, `document.querySelector('#units .unit-card[data-id="60"] .unit-toggle').getAttribute("aria-label") || ""`); got != "Details for example/app#60" {
		t.Errorf("card Details aria-label = %q, want full issue", got)
	}
	if got := evalValue[string](t, ctx, `document.querySelector('#units .unit-card[data-id="60"]').dataset.project || ""`); got != "example/app" {
		t.Errorf("card data-project = %q, want example/app", got)
	}
	if got := evalValue[string](t, ctx, `document.querySelector('#units .unit-card[data-id="60"]').dataset.id || ""`); got != "60" {
		t.Errorf("card data-id = %q, want 60", got)
	}
	if got := readIssue(`#units .unit-card[data-id="61"] .unit-title .issue-link`); got.Text != "other/repo#61" ||
		got.Href != "https://github.com/other/repo/issues/61" {
		t.Errorf("single-project cross repo card link = %+v", got)
	}
	fallbackNode := evalValue[struct {
		Tag  string `json:"tag"`
		Text string `json:"text"`
		ID   bool   `json:"id"`
		WS   string `json:"ws"`
	}](t, ctx, `(() => {
		const node = document.querySelector('#units .unit-card[data-id="62"] .unit-title .issue-ref');
		if (!node) return { tag: "", text: "", id: false, ws: "" };
		return { tag: node.tagName, text: node.textContent, id: node.classList.contains("issue-id"), ws: getComputedStyle(node).whiteSpace };
	})()`)
	if fallbackNode.Tag != "SPAN" || fallbackNode.Text != longURL || fallbackNode.ID || fallbackNode.WS == "nowrap" {
		t.Errorf("fallback issue = %+v, want wrapping non-issue-id span", fallbackNode)
	}
	for _, selector := range []string{sameCard + " .unit-title .issue-link", `#units .unit-card[data-id="61"] .unit-title .issue-link`} {
		if got := evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
			const node = document.querySelector(%s);
			return Boolean(node && node.classList.contains("issue-id") && getComputedStyle(node).whiteSpace === "nowrap");
		})()`, jsLiteral(selector))); !got {
			t.Errorf("%s should have issue-id class and nowrap white-space", selector)
		}
	}

	expandUnitCard(t, ctx, `#units .unit-card[data-id="70"]`)
	expandUnitCard(t, ctx, `#units .unit-card[data-id="71"]`)
	if got := readIssue(`#units .unit-card[data-id="70"] .blocked-row a.issue-link`); got.Text != "#17" ||
		got.Href != "https://github.com/example/app/issues/17" {
		t.Errorf("single-project blocked link = %+v", got)
	}
	if got := readIssue(`#units .unit-card[data-id="71"] .blocked-row a.issue-link`); got.Text != "other/repo#22" ||
		got.Href != "https://github.com/other/repo/issues/22" {
		t.Errorf("single-project cross blocked link = %+v", got)
	}
	if got := queryText(t, ctx, `#units .unit-card[data-id="70"] .task-badge`); got != "task #9" {
		t.Errorf("single-project task badge = %q, want task #9", got)
	}
	topLinks := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("#units .top-blocker .issue-link, #units .top-blocker .issue-ref")).map((node) => node.textContent || "")`)
	if !slices.Equal(topLinks, []string{"#17", "other/repo#22"}) {
		t.Errorf("single-project Top blocker issue labels = %v", topLinks)
	}
	expandUnitCard(t, ctx, `#units .unit-card[data-id="80"]`)
	if got := queryText(t, ctx, `#units .unit-card[data-id="80"] .task-badge`); got != "task other/repo#9" {
		t.Errorf("single-project cross task badge = %q, want task other/repo#9", got)
	}

	renderValue(t, ctx, data, "")
	expandUnitColumn(t, ctx, "done")
	if got := readIssue(`#units .unit-card[data-id="60"] .unit-title .issue-link`); got.Text != "example/app#60" {
		t.Errorf("all-project same repo card link = %+v", got)
	}
	if got := readIssue(`#units .unit-card[data-id="61"] .unit-title .issue-link`); got.Text != "other/repo#61" {
		t.Errorf("all-project cross repo card link = %+v", got)
	}
	expandUnitCard(t, ctx, `#units .unit-card[data-id="70"]`)
	expandUnitCard(t, ctx, `#units .unit-card[data-id="71"]`)
	if got := readIssue(`#units .unit-card[data-id="70"] .blocked-row a.issue-link`); got.Text != "example/app#17" {
		t.Errorf("all-project blocked link = %+v", got)
	}
	if got := queryText(t, ctx, `#units .unit-card[data-id="70"] .task-badge`); got != "task example/app#9" {
		t.Errorf("all-project task badge = %q, want task example/app#9", got)
	}
	if got := queryText(t, ctx, `#units .unit-card[data-id="71"] .blocked-row a.issue-link`); got != "other/repo#22" {
		t.Errorf("all-project cross blocked link = %q", got)
	}
	expandUnitCard(t, ctx, `#units .unit-card[data-id="80"]`)
	if got := queryText(t, ctx, `#units .unit-card[data-id="80"] .task-badge`); got != "task other/repo#9" {
		t.Errorf("all-project cross task badge = %q", got)
	}
	allTopLinks := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("#units .top-blocker .issue-link, #units .top-blocker .issue-ref")).map((node) => node.textContent || "")`)
	if !slices.Equal(allTopLinks, []string{"example/app#17", "other/repo#22"}) {
		t.Errorf("all-project Top blocker issue labels = %v", allTopLinks)
	}
}

// TestHomepageUnitsBoardContrast checks new Units text and counts meet AA
// contrast in both light and dark color schemes.
func TestHomepageUnitsBoardContrast(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	blocked := homepageUnitsUnit(1, "example/app", "Dispatched")
	blocked["blocked"] = []any{
		homepageUnitsBlocker("dependency", "waiting for example/app#17", homepageUnitsItem(17, "unit", "Statistics trend chart", "example/app#17", "In progress")),
		homepageUnitsBlocker("pending", "Waiting for a decision: Deploy?", nil),
	}
	taskBlocked := homepageUnitsUnit(2, "example/app", "Dispatched")
	taskBlocked["blocked"] = []any{
		homepageUnitsBlocker("pending", "Waiting for a decision: Ship?", nil),
	}
	task := homepageUnitsTask("example/app", 9, []any{taskBlocked})
	renderValue(t, ctx, homepageUnitsData([]any{task}, []any{blocked}, nil), "example/app")
	expandSection(t, ctx, "tasks")

	type contrastSample struct {
		Color      string `json:"color"`
		Background string `json:"background"`
	}
	measure := func() map[string]contrastSample {
		t.Helper()
		return evalValue[map[string]contrastSample](t, ctx, `(() => {
			const backgroundOf = (el) => {
				let node = el;
				while (node) {
					const bg = getComputedStyle(node).backgroundColor;
					if (bg && bg !== "transparent" && bg !== "rgba(0, 0, 0, 0)") return bg;
					node = node.parentElement;
				}
				return getComputedStyle(document.body).backgroundColor;
			};
			const out = {};
			for (const [name, selector] of [
				["top-blocker-count", "#units .top-blocker-count"],
				["top-blocker-title", "#units .top-blocker-title"],
				["top-blocker-text", "#units .top-blocker-text"],
				["top-blocker-link", "#units .top-blocker .issue-link"],
				["top-blockers-count", "#units .top-blockers-count"],
				["top-blockers-empty", "#units .top-blockers-empty"],
				["column-blocked-count", "#units .column-blocked-count"],
				["column-label", "#units .column-label"],
				["column-count", "#units .column-count"],
				["task-blocked-count", "#tasks details[data-key=\"task:example/app:9\"] > summary .badge.blocked-count"],
				["root-blocked-count", "#tasks details[data-key=\"units-without-task\"] > summary .badge.blocked-count"],
			]) {
				const el = document.querySelector(selector);
				if (!el) continue;
				out[name] = { color: getComputedStyle(el).color, background: backgroundOf(el) };
			}
			return out;
		})()`)
	}
	checkContrast := func(label string, light, dark map[string]contrastSample, wantSamples []string) {
		t.Helper()
		changed := false
		for _, scheme := range []struct {
			name    string
			samples map[string]contrastSample
		}{{"light", light}, {"dark", dark}} {
			for _, name := range wantSamples {
				got, ok := scheme.samples[name]
				if !ok {
					t.Errorf("%s %s %s sample not found", label, scheme.name, name)
					continue
				}
				if ratio := contrastRatio(parseRGB(t, got.Color), parseRGB(t, got.Background)); ratio < 4.5 {
					t.Errorf("%s %s %s contrast = %.2f (%s on %s), want at least 4.5", label, scheme.name, name, ratio, got.Color, got.Background)
				}
			}
		}
		for _, name := range wantSamples {
			if light[name].Color != dark[name].Color || light[name].Background != dark[name].Background {
				changed = true
			}
		}
		if !changed {
			t.Errorf("%s: light and dark schemes produced identical computed colors", label)
		}
	}

	emulateColorScheme(t, ctx, "light")
	light := measure()
	emulateColorScheme(t, ctx, "dark")
	dark := measure()
	checkContrast("blocked board", light, dark, []string{
		"top-blocker-count", "top-blocker-title", "top-blocker-text",
		"top-blocker-link", "top-blockers-count", "column-blocked-count",
		"column-label", "column-count", "task-blocked-count", "root-blocked-count",
	})

	renderValue(t, ctx, homepageUnitsData(nil, []any{homepageUnitsUnit(3, "example/app", "Dispatched")}, nil), "example/app")
	emulateColorScheme(t, ctx, "light")
	emptyLight := measure()
	emulateColorScheme(t, ctx, "dark")
	emptyDark := measure()
	checkContrast("empty blockers", emptyLight, emptyDark, []string{
		"top-blockers-count", "top-blockers-empty",
	})
}

// TestHomepageUnitsUnusuallyLongCueBoundaries checks the five-times usual
// threshold, exclusions and non-color cue text in card summaries and task rows.
func TestHomepageUnitsUnusuallyLongCueBoundaries(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	long := func(id int, status, statusAt string, usual any) map[string]any {
		unit := homepageUnitsUnit(id, "example/app", status)
		unit["status_at"] = statusAt
		unit["usual_seconds"] = usual
		return unit
	}
	exact := long(80, "In progress", "2026-12-17T09:55:00+08:00", 60)
	below := long(81, "In progress", "2026-12-17T09:55:01+08:00", 60)
	noUsual := long(82, "In progress", "2026-12-17T09:55:00+08:00", nil)
	zeroUsual := long(83, "In progress", "2026-12-17T09:55:00+08:00", 0)
	blocked := long(84, "In progress", "2026-12-17T09:55:00+08:00", 60)
	blocked["blocked"] = []any{map[string]any{"kind": "dependency", "text": "waiting", "item": nil}}
	finished := homepageUnitsFinished("example/app", 85, "Landed", "2026-12-17T09:00:00+08:00")
	finished["status_at"] = "2026-12-17T09:55:00+08:00"
	finished["usual_seconds"] = 60
	finished["blocked"] = []any{}
	finished["waits"] = []any{}
	taskExact := long(90, "In progress", "2026-12-17T09:55:00+08:00", 60)
	taskBelow := long(91, "In progress", "2026-12-17T09:55:01+08:00", 60)
	taskBlocked := long(92, "In progress", "2026-12-17T09:55:00+08:00", 60)
	taskBlocked["blocked"] = []any{map[string]any{"kind": "dependency", "text": "waiting", "item": nil}}
	taskFinished := long(93, "Landed", "2026-12-17T09:55:00+08:00", 60)
	task := homepageUnitsTask("example/app", 95, []any{taskExact, taskBelow, taskBlocked, taskFinished})
	renderValue(t, ctx, homepageUnitsData(
		[]any{task},
		[]any{exact, below, noUsual, zeroUsual, blocked},
		[]any{finished},
	), "example/app")

	cueCases := []struct {
		selector string
		want     bool
	}{
		{`#units .unit-card[data-id="80"] > .row.meta > .stuck-cue`, true},
		{`#units .unit-card[data-id="81"] > .row.meta > .stuck-cue`, false},
		{`#units .unit-card[data-id="82"] > .row.meta > .stuck-cue`, false},
		{`#units .unit-card[data-id="83"] > .row.meta > .stuck-cue`, false},
		{`#units .unit-card[data-id="84"] > .row.meta > .stuck-cue`, false},
		{`#units .unit-card[data-id="85"] > .row.meta > .stuck-cue`, false},
		{`#units .unit-card[data-id="90"] > .row.meta > .stuck-cue`, true},
		{`#units .unit-card[data-id="93"] > .row.meta > .stuck-cue`, false},
		{`#tasks details[data-task-key="task:example/app:95"] .task-unit[data-id="90"] > .meta > .stuck-cue`, true},
		{`#tasks details[data-task-key="task:example/app:95"] .task-unit[data-id="91"] > .meta > .stuck-cue`, false},
		{`#tasks details[data-task-key="task:example/app:95"] .task-unit[data-id="92"] > .meta > .stuck-cue`, false},
		{`#tasks details[data-task-key="task:example/app:95"] .task-unit[data-id="93"] > .meta > .stuck-cue`, false},
	}
	for _, tc := range cueCases {
		got := countNodes(t, ctx, tc.selector)
		if tc.want && got != 1 {
			t.Errorf("%s count = %d, want 1", tc.selector, got)
		}
		if !tc.want && got != 0 {
			t.Errorf("%s count = %d, want 0", tc.selector, got)
		}
	}

	type cueState struct {
		Text          string `json:"text"`
		Stuck         string `json:"stuck"`
		HiddenByAria  bool   `json:"hiddenByAria"`
		PrevClass     string `json:"prevClass"`
		Background    string `json:"background"`
		Color         string `json:"color"`
		ExpectedBg    string `json:"expectedBg"`
		ExpectedColor string `json:"expectedColor"`
	}
	for _, selector := range []string{
		`#units .unit-card[data-id="80"] > .row.meta > .stuck-cue`,
		`#tasks details[data-task-key="task:example/app:95"] .task-unit[data-id="90"] > .meta > .stuck-cue`,
	} {
		got := evalValue[cueState](t, ctx, fmt.Sprintf(`(() => {
			const cue = document.querySelector(%s);
			if (!cue) return { text: "", stuck: "", hiddenByAria: false, prevClass: "", background: "", color: "", expectedBg: "", expectedColor: "" };
			const prev = cue.previousElementSibling;
			const probe = document.createElement("span");
			document.body.append(probe);
			probe.style.backgroundColor = "var(--warn-bg)";
			probe.style.color = "var(--warn-fg)";
			const style = getComputedStyle(probe);
			const expectedBg = style.backgroundColor;
			const expectedColor = style.color;
			probe.remove();
			const actual = getComputedStyle(cue);
			return {
				text: cue.textContent || "",
				stuck: cue.dataset.stuck || "",
				hiddenByAria: Boolean(cue.closest('[aria-hidden="true"]')),
				prevClass: prev ? prev.className : "",
				background: actual.backgroundColor,
				color: actual.color,
				expectedBg,
				expectedColor,
			};
		})()`, jsLiteral(selector)))
		if got.Text != "Unusually long (5× usual)" {
			t.Errorf("%s text = %q, want Unusually long (5× usual)", selector, got.Text)
		}
		if got.Stuck != "true" {
			t.Errorf("%s data-stuck = %q, want true", selector, got.Stuck)
		}
		if got.HiddenByAria {
			t.Errorf("%s is inside aria-hidden", selector)
		}
		if !strings.Contains(got.PrevClass, "status-pill") {
			t.Errorf("%s previous sibling = %q, want status-pill", selector, got.PrevClass)
		}
		if got.Background != got.ExpectedBg || got.Color != got.ExpectedColor {
			t.Errorf("%s colors = %q/%q, want warn %q/%q", selector, got.Background, got.Color, got.ExpectedBg, got.ExpectedColor)
		}
	}
	if got := queryText(t, ctx, `#units .unit-card[data-id="80"] > .row.meta > .timing`); got != "5 minutes, usual 1 minute" {
		t.Errorf("card 80 timing = %q, want the unchanged active timing text", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-task-key="task:example/app:95"] .task-unit[data-id="90"] > .line`); got != "In progress, engineer-1, 5 minutes, usual 1 minute" {
		t.Errorf("task unit 90 line = %q, want the unchanged unit line", got)
	}
}

type taskLinkState struct {
	Href      string `json:"href"`
	Text      string `json:"text"`
	NavTarget string `json:"navTarget"`
	TaskKey   string `json:"taskKey"`
	UnitsRoot string `json:"unitsRoot"`
	AriaLabel string `json:"ariaLabel"`
}

func readTaskLink(t *testing.T, ctx context.Context, selector string) taskLinkState {
	t.Helper()
	return evalValue[taskLinkState](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		if (!link) return { href: "", text: "", navTarget: "", taskKey: "", unitsRoot: "", ariaLabel: "" };
		return {
			href: link.getAttribute("href") || "",
			text: link.textContent || "",
			navTarget: link.dataset.navTarget || "",
			taskKey: link.dataset.taskKey || "",
			unitsRoot: link.dataset.unitsRoot || "",
			ariaLabel: link.getAttribute("aria-label") || "",
		};
	})()`, jsLiteral(selector)))
}

// TestHomepageUnitsTaskAnchorsAndTaskViewLink checks card task keys, internal
// View task links and navigation to the matching task row without toggling.
func TestHomepageUnitsTaskAnchorsAndTaskViewLink(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	taskUnit := homepageUnitsUnit(70, "example/app", "In progress")
	task := homepageUnitsTask("example/app", 9, []any{taskUnit})
	rootUnit := homepageUnitsUnit(71, "example/app", "In progress")
	finishedActive := homepageUnitsFinished("example/app", 72, "Landed", "2026-12-17T07:00:00+08:00")
	finishedActive["task"] = homepageUnitsItem(9, "task", "Task 9", "example/app#9", "In progress")
	finishedOther := homepageUnitsFinished("example/app", 73, "Landed", "2026-12-17T07:10:00+08:00")
	finishedOther["task"] = homepageUnitsItem(99, "task", "Task 99", "example/app#99", "Withdrawn")
	finishedNoTask := homepageUnitsFinished("example/app", 74, "Landed", "2026-12-17T07:20:00+08:00")
	finishedTaskSelf := map[string]any{
		"project":  "example/app",
		"item":     homepageUnitsItem(75, "task", "Finished task", "example/app#75", "Withdrawn"),
		"ended_at": "2026-12-17T07:30:00+08:00",
		"task":     nil,
	}
	renderValue(t, ctx, homepageUnitsData(
		[]any{task},
		[]any{rootUnit},
		[]any{finishedActive, finishedOther, finishedNoTask, finishedTaskSelf},
	), "example/app")
	for _, id := range []string{"70", "72", "73", "74", "75"} {
		expandUnitCard(t, ctx, fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id))
	}

	attrs := evalValue[map[string]map[string]string](t, ctx, `(() => {
		const out = {};
		for (const id of ["70", "71", "72", "73", "74", "75"]) {
			const card = document.querySelector('#units .unit-card[data-id="' + id + '"]');
			out[id] = {
				taskKey: card ? (card.dataset.taskKey || "") : "missing",
				rootUnit: card ? (card.dataset.rootUnit || "") : "missing",
			};
		}
		return out;
	})()`)
	if attrs["70"]["taskKey"] != "task:example/app:9" || attrs["70"]["rootUnit"] != "" {
		t.Errorf("card 70 task/root attrs = %+v", attrs["70"])
	}
	if attrs["71"]["taskKey"] != "" || attrs["71"]["rootUnit"] != "true" {
		t.Errorf("root card 71 task/root attrs = %+v", attrs["71"])
	}
	if attrs["72"]["taskKey"] != "task:example/app:9" {
		t.Errorf("finished card 72 task attr = %+v, want active task key", attrs["72"])
	}
	if got := countNodes(t, ctx, `#units .unit-card[data-id="71"] .task-badge, #units .unit-card[data-id="71"] .task-view-link`); got != 0 {
		t.Errorf("root card 71 task links = %d, want 0", got)
	}

	viewLink := readTaskLink(t, ctx, `#units .unit-card[data-id="70"] .task-view-link`)
	wantView := taskLinkState{
		Href: "#tasks", Text: "View task", NavTarget: "tasks",
		TaskKey: "task:example/app:9", AriaLabel: "View task example/app#9 in Tasks",
	}
	if viewLink != wantView {
		t.Errorf("card 70 task view link = %+v, want %+v", viewLink, wantView)
	}
	badge := evalValue[homepageUnitsLink](t, ctx, `(() => {
		const a = document.querySelector('#units .unit-card[data-id="70"] > .unit-card-details > .task-badge');
		if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
			ariaLabel: a.getAttribute("aria-label") || "",
		};
	})()`)
	if badge.Href != "https://github.com/example/app/issues/9" || badge.Text != "task #9" ||
		badge.AriaLabel != "task example/app#9" ||
		badge.Target != "_blank" || !strings.Contains(badge.Rel, "noopener") {
		t.Errorf("card 70 external task badge = %+v", badge)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#units .unit-card[data-id="70"] .task-view-link');
		const prev = link ? link.previousElementSibling : null;
		return Boolean(prev && prev.classList.contains("task-badge"));
	})()`); !got {
		t.Error("card 70 task view link should follow the external task badge")
	}
	if got := countNodes(t, ctx, `#units .unit-card[data-id="72"] .task-view-link`); got != 1 {
		t.Errorf("finished card 72 task view links = %d, want 1 when owning task is still active", got)
	}
	if got := countNodes(t, ctx, `#units .unit-card[data-id="73"] .task-view-link`); got != 0 {
		t.Errorf("finished card 73 task view links = %d, want 0 when task left Tasks", got)
	}
	otherBadge := evalValue[homepageUnitsLink](t, ctx, `(() => {
		const a = document.querySelector('#units .unit-card[data-id="73"] .task-badge');
		if (!a) return { href: "", text: "", target: "", rel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
		};
	})()`)
	if otherBadge.Href != "https://github.com/example/app/issues/99" || otherBadge.Target != "_blank" {
		t.Errorf("finished card 73 external badge = %+v", otherBadge)
	}
	if got := countNodes(t, ctx, `#units .unit-card[data-id="74"] .task-badge, #units .unit-card[data-id="74"] .task-view-link`); got != 0 {
		t.Errorf("finished card 74 task markers = %d, want 0", got)
	}
	if got := queryText(t, ctx, `#units .unit-card[data-id="75"] .task-badge`); got != "task" {
		t.Errorf("finished task card 75 badge = %q, want task", got)
	}
	if got := countNodes(t, ctx, `#units .unit-card[data-id="75"] .task-view-link`); got != 0 {
		t.Errorf("finished task card 75 task view links = %d, want 0", got)
	}

	if !evalValue[bool](t, ctx, `(() => {
		const stale = document.querySelector('#units .unit-card[data-id="71"]');
		if (stale) stale.classList.add("anchor-target");
		window.__fetchCount = 0;
		const original = window.fetch;
		window.fetch = (...args) => {
			window.__fetchCount += 1;
			return original(...args);
		};
		const link = document.querySelector('#units .unit-card[data-id="70"] .task-view-link');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("failed to click card 70 task view link")
	}
	type navResult struct {
		Expanded     string `json:"expanded"`
		BodyHidden   bool   `json:"bodyHidden"`
		RowOpen      bool   `json:"rowOpen"`
		RowAnchor    bool   `json:"rowAnchor"`
		ActiveTag    string `json:"activeTag"`
		ActiveFocus  string `json:"activeFocus"`
		ActiveIsSum  bool   `json:"activeIsSummary"`
		CardTarget   bool   `json:"cardTarget"`
		CardHidden   bool   `json:"cardHidden"`
		CardExpanded string `json:"cardExpanded"`
		StaleCleared bool   `json:"staleCleared"`
		Hash         string `json:"hash"`
		FetchCount   int    `json:"fetchCount"`
	}
	got := evalValue[navResult](t, ctx, `(() => {
		const toggle = document.querySelector("#tasks .section-toggle");
		const body = document.getElementById("tasks-body");
		const row = document.querySelector('#tasks details[data-task-key="task:example/app:9"]');
		const summary = row ? row.querySelector(":scope > summary") : null;
		const active = document.activeElement;
		const card = document.querySelector('#units .unit-card[data-id="70"]');
		const cardToggle = card ? card.querySelector(".unit-toggle") : null;
		const cardDetails = card ? card.querySelector(".unit-card-details") : null;
		const stale = document.querySelector('#units .unit-card[data-id="71"]');
		return {
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			bodyHidden: body ? body.hidden : true,
			rowOpen: Boolean(row && row.open),
			rowAnchor: Boolean(row && row.classList.contains("anchor-target")),
			activeTag: active ? active.tagName : "",
			activeFocus: active && active.dataset ? (active.dataset.focusKey || "") : "",
			activeIsSummary: Boolean(summary && active === summary),
			cardTarget: Boolean(card && card.classList.contains("anchor-target")),
			cardHidden: cardDetails ? cardDetails.hidden : true,
			cardExpanded: cardToggle ? (cardToggle.getAttribute("aria-expanded") || "") : "",
			staleCleared: Boolean(stale && !stale.classList.contains("anchor-target")),
			hash: window.location.hash,
			fetchCount: window.__fetchCount || 0,
		};
	})()`)
	if got.Expanded != "true" || got.BodyHidden {
		t.Errorf("Tasks section after View task = %+v, want expanded", got)
	}
	if !got.RowOpen || !got.RowAnchor {
		t.Errorf("task row after View task = %+v, want open and anchor-target", got)
	}
	if got.ActiveTag != "SUMMARY" || !got.ActiveIsSum || got.ActiveFocus != "task:example/app:9" {
		t.Errorf("focus after View task = %+v, want task summary", got)
	}
	if got.CardTarget || got.CardHidden || got.CardExpanded != "true" {
		t.Errorf("card after View task = %+v, want unchanged expanded details", got)
	}
	if !got.StaleCleared {
		t.Error("old anchor-target was not cleared")
	}
	if got.Hash != "" || got.FetchCount != 0 {
		t.Errorf("View task changed hash=%q or fetched %d times", got.Hash, got.FetchCount)
	}
}

// TestHomepageUnitsTaskViewKeyboardEnter checks native keyboard activation of
// View task opens the matching task row and keeps focus on its summary.
func TestHomepageUnitsTaskViewKeyboardEnter(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	taskUnit := homepageUnitsUnit(70, "example/app", "In progress")
	task := homepageUnitsTask("example/app", 9, []any{taskUnit})
	renderValue(t, ctx, homepageUnitsData([]any{task}, nil, nil), "example/app")
	expandUnitCard(t, ctx, `#units .unit-card[data-id="70"]`)
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#units .unit-card[data-id="70"] .task-view-link');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`) {
		t.Fatal("failed to focus View task link")
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("Enter key failed: %v", err)
	}
	state := evalValue[struct {
		Expanded string `json:"expanded"`
		RowOpen  bool   `json:"rowOpen"`
		FocusKey string `json:"focusKey"`
		Focused  bool   `json:"focused"`
		Hash     string `json:"hash"`
	}](t, ctx, `(() => {
		const toggle = document.querySelector("#tasks .section-toggle");
		const row = document.querySelector('#tasks details[data-task-key="task:example/app:9"]');
		const summary = row ? row.querySelector(":scope > summary") : null;
		const active = document.activeElement;
		return {
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			rowOpen: Boolean(row && row.open),
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			focused: Boolean(summary && active === summary),
			hash: window.location.hash,
		};
	})()`)
	if state.Expanded != "true" || !state.RowOpen || !state.Focused || state.FocusKey != "task:example/app:9" {
		t.Errorf("Enter on View task state = %+v, want expanded task row focused", state)
	}
	if state.Hash != "" {
		t.Errorf("Enter on View task changed hash to %q", state.Hash)
	}
}

// TestHomepageUnitsSingleProjectDedupe checks single-project issue shortening,
// cross-project prefixes, full accessible names and the multi-project view.
func TestHomepageUnitsSingleProjectDedupe(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	taskUnit := homepageUnitsUnit(70, "example/app", "In progress")
	task := homepageUnitsTask("example/app", 9, []any{taskUnit})
	rootUnit := homepageUnitsUnit(71, "example/app", "In progress")
	rootUnit["blocked"] = []any{map[string]any{
		"kind": "dependency",
		"text": "waiting for example/web#88 to land",
		"item": homepageUnitsItem(88, "unit", "Other project target", "example/web#88", "In progress"),
	}}
	rootProse := homepageUnitsUnit(73, "example/app", "In progress")
	rootProse["blocked"] = []any{map[string]any{
		"kind": "dependency",
		"text": "waiting for example/app#999 to land",
		"item": nil,
	}}
	finishedOther := homepageUnitsFinished("example/app", 72, "Landed", "2026-12-17T07:00:00+08:00")
	finishedOther["task"] = homepageUnitsItem(8, "task", "Other task", "example/web#8", "In progress")
	data := homepageUnitsData([]any{task}, []any{rootUnit, rootProse}, []any{finishedOther})

	renderValue(t, ctx, data, "example/app")
	expandUnitCard(t, ctx, `#units .unit-card[data-id="70"]`)
	expandUnitCard(t, ctx, `#units .unit-card[data-id="71"]`)
	expandUnitCard(t, ctx, `#units .unit-card[data-id="72"]`)
	expandUnitCard(t, ctx, `#units .unit-card[data-id="73"]`)
	expandSection(t, ctx, "tasks")

	linkInfo := func(selector string) homepageUnitsLink {
		t.Helper()
		return evalValue[homepageUnitsLink](t, ctx, fmt.Sprintf(`(() => {
			const a = document.querySelector(%s);
			if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
			return {
				href: a.getAttribute("href") || "",
				text: a.textContent || "",
				target: a.getAttribute("target") || "",
				rel: a.getAttribute("rel") || "",
				ariaLabel: a.getAttribute("aria-label") || "",
			};
		})()`, jsLiteral(selector)))
	}
	if got := linkInfo(`#units .unit-card[data-id="70"] .unit-title a.issue-link`); got.Text != "#70" ||
		got.AriaLabel != "example/app#70" || got.Href != "https://github.com/example/app/issues/70" ||
		got.Target != "_blank" || !strings.Contains(got.Rel, "noopener") {
		t.Errorf("matching unit issue link = %+v", got)
	}
	if got := linkInfo(`#units .unit-card[data-id="70"] .task-badge`); got.Text != "task #9" ||
		got.AriaLabel != "task example/app#9" || got.Href != "https://github.com/example/app/issues/9" {
		t.Errorf("matching task badge = %+v", got)
	}
	if got := linkInfo(`#units .unit-card[data-id="71"] .blocked-row a.issue-link`); got.Text != "example/web#88" ||
		got.AriaLabel != "" || got.Href != "https://github.com/example/web/issues/88" {
		t.Errorf("cross-project blocked target = %+v", got)
	}
	if got := queryText(t, ctx, `#units .unit-card[data-id="73"] .blocked-row .blocked-text`); got != "waiting for example/app#999 to land" {
		t.Errorf("free blocked text = %q, want unrewritten prose", got)
	}
	if got := linkInfo(`#units .unit-card[data-id="72"] .task-badge`); got.Text != "task example/web#8" ||
		got.AriaLabel != "" || got.Href != "https://github.com/example/web/issues/8" {
		t.Errorf("cross-project finished task badge = %+v", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-task-key="task:example/app:9"] > summary`); got != "#9 Task 9owner: architect1 In progress0 / 1 landedUnit status: 1 In progressView units" {
		t.Errorf("matching task summary = %q", got)
	}
	if got := countNodes(t, ctx, `#tasks details[data-task-key="task:example/app:9"] > summary > .project`); got != 0 {
		t.Errorf("matching task project badges = %d, want 0", got)
	}

	renderValue(t, ctx, data, "EXAMPLE/APP")
	if got := linkInfo(`#units .unit-card[data-id="70"] .unit-title a.issue-link`); got.Text != "#70" ||
		got.AriaLabel != "example/app#70" {
		t.Errorf("case-insensitive unit issue link = %+v", got)
	}

	renderValue(t, ctx, data, "")
	expandUnitCard(t, ctx, `#units .unit-card[data-id="70"]`)
	if got := linkInfo(`#units .unit-card[data-id="70"] .unit-title a.issue-link`); got.Text != "example/app#70" ||
		got.AriaLabel != "" {
		t.Errorf("all-project unit issue link = %+v", got)
	}
	if got := linkInfo(`#units .unit-card[data-id="70"] .task-badge`); got.Text != "task example/app#9" ||
		got.AriaLabel != "" {
		t.Errorf("all-project task badge = %+v", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-task-key="task:example/app:9"] > summary > .project`); got != "example/app" {
		t.Errorf("all-project task project badge = %q, want example/app", got)
	}
	expandSection(t, ctx, "tasks")
	if got := queryText(t, ctx, `#tasks details[data-task-key="task:example/app:9"] > summary > .task-title-wrap > a.issue-link`); got != "example/app#9" {
		t.Errorf("all-project task issue link = %q, want full issue", got)
	}
}
