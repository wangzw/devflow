package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

const renderTestTimezone = "UTC"

func openRenderPage(t *testing.T) context.Context {
	t.Helper()
	return openRenderPageInTimezone(t, renderTestTimezone)
}

func openRenderPageInTimezone(t *testing.T, timezone string) context.Context {
	t.Helper()
	base := servePage(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	ctx := browser.New(t, browser.WithManualTimers())
	setHomepageBrowserTimezone(t, ctx, timezone)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to open page: %v", err)
	}
	const load = `(async () => { window.__render = (await import("/render.js")).render; return true; })()`
	loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := browser.Retry(loadCtx, func(ctx context.Context) error {
		_, err := chromedp.Run(ctx, chromedp.Evaluate[bool](load, chromedp.EvalAwaitPromise))
		return err
	}); err != nil {
		t.Fatalf("failed to load render.js: %v", err)
	}
	return ctx
}

func renderJSON(t *testing.T, ctx context.Context, data []byte, project string) {
	t.Helper()
	dataLiteral, err := json.Marshal(string(data))
	if err != nil {
		t.Fatalf("failed to encode JSON: %v", err)
	}
	projectLiteral, err := json.Marshal(project)
	if err != nil {
		t.Fatalf("failed to encode project: %v", err)
	}
	expr := fmt.Sprintf(
		`(async () => { await window.__render(JSON.parse(%s), %s); return true; })()`,
		dataLiteral, projectLiteral,
	)
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expr, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatalf("render call failed: %v", err)
	}
}

func renderValue(t *testing.T, ctx context.Context, value any, project string) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("failed to encode test data: %v", err)
	}
	renderJSON(t, ctx, data, project)
}

func renderSample(t *testing.T, ctx context.Context, name, project string) {
	t.Helper()
	renderJSON(t, ctx, sample(t, name), project)
}

func expandSection(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const section = document.getElementById(%s);
		const button = section ? section.querySelector(":scope > h2 > .section-toggle") : null;
		const body = document.getElementById(%s + "-body");
		if (!button || !body) return false;
		if (button.getAttribute("aria-expanded") !== "true") button.click();
		return button.getAttribute("aria-expanded") === "true" && !body.hidden;
	})()`, jsLiteral(id), jsLiteral(id))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("section %s did not expand", id)
	}
}

func expandUnitColumn(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const column = document.querySelector(%s);
		const button = column ? column.querySelector(".column-toggle") : null;
		const body = document.getElementById(%s);
		if (!button || !body) return false;
		if (button.getAttribute("aria-expanded") !== "true") button.click();
		return button.getAttribute("aria-expanded") === "true" &&
			!body.hidden &&
			column.dataset.expanded === "true" &&
			body.getClientRects().length > 0;
	})()`, jsLiteral(`#units .unit-column[data-column="`+key+`"]`), jsLiteral("units-column-"+key+"-body"))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("unit column %s did not expand", key)
	}
}

func expandUnitCard(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const card = document.querySelector(%s);
		const button = card ? card.querySelector(".unit-toggle") : null;
		if (!button) return false;
		if (button.getAttribute("aria-expanded") !== "true") button.click();
		const details = document.getElementById(button.getAttribute("aria-controls") || "");
		return button.getAttribute("aria-expanded") === "true" && details !== null && !details.hidden;
	})()`, jsLiteral(selector))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("unit card %s did not expand", selector)
	}
}

func evalValue[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	evalCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var value T
	err := browser.Retry(evalCtx, func(ctx context.Context) error {
		got, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
		if err != nil {
			return err
		}
		value = got
		return nil
	})
	if err != nil {
		t.Fatalf("failed to evaluate %s: %v", expr, err)
	}
	return value
}

func jsLiteral(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func queryText(t *testing.T, ctx context.Context, selector string) string {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { const el = document.querySelector(%s); return el ? el.textContent : null; })()`,
		jsLiteral(selector),
	)
	value := evalValue[*string](t, ctx, expr)
	if value == nil {
		t.Fatalf("cannot find element %s", selector)
	}
	return *value
}

func attrValues(t *testing.T, ctx context.Context, selector, attr string) []string {
	t.Helper()
	expr := fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map(el => el.dataset[%s] ?? "")`,
		jsLiteral(selector), jsLiteral(attr),
	)
	return evalValue[[]string](t, ctx, expr)
}

func countNodes(t *testing.T, ctx context.Context, selector string) int {
	t.Helper()
	return evalValue[int](t, ctx, fmt.Sprintf(`document.querySelectorAll(%s).length`, jsLiteral(selector)))
}

func assertContains(t *testing.T, text, want, context string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Errorf("%s should contain %q, actual %q", context, want, text)
	}
}

func assertNotContains(t *testing.T, text, unwanted, context string) {
	t.Helper()
	if strings.Contains(strings.ToLower(text), strings.ToLower(unwanted)) {
		t.Errorf("%s should not contain %q, actual %q", context, unwanted, text)
	}
}

var nullishRE = regexp.MustCompile(`\b(null|undefined|NaN)\b`)

func assertNoNullish(t *testing.T, ctx context.Context) {
	t.Helper()
	text := queryText(t, ctx, "body")
	if match := nullishRE.FindString(text); match != "" {
		t.Errorf("page contains %q: %q", match, text)
	}
}

// TestRenderWalkthrough checks every row of the walkthrough table and the
// remaining blocks of the walkthrough sample.
func TestRenderWalkthrough(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	waiting := queryText(t, ctx, `#needs .waiting-item[data-id="1"]`)
	for _, want := range []string{
		"Decision needed", "Deploy to the test environment?",
		"Unit 19 has passed local checks", "Deploy to the test environment", "Check locally only",
		"Unit 19", "#19", "3 hours",
	} {
		assertContains(t, waiting, want, "Needs you")
	}
	assertNotContains(t, waiting, "example/app", "Needs you single-project dedupe")
	if got := countNodes(t, ctx, `#needs .waiting-item[data-id="1"] > .meta > .project`); got != 0 {
		t.Errorf("walkthrough waiting project badges = %d, want 0", got)
	}
	contextText := queryText(t, ctx, `#needs .waiting-item[data-id="1"] .context`)
	assertContains(t, contextText, "only the test environment is left.\nDeploying occupies the test environment", "Context")
	if whiteSpace := evalValue[string](t, ctx, `getComputedStyle(document.querySelector('#needs .context')).whiteSpace`); whiteSpace != "pre-wrap" {
		t.Errorf("multi-line text white-space = %q, want pre-wrap", whiteSpace)
	}

	task := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"]`)
	for _, want := range []string{
		"#9", "Deliver the Dashboard web page",
		"owner: architect", "2 / 6 landed", "2 blocked",
		"2 Done, 1 Ready to land, 1 In progress, 2 Queued",
		"Unit status: 2 Done, 1 Ready to land, 1 In progress, 2 Queued",
		"Waiting for an answer from architect: Which deployment environment?, 20 minutes",
	} {
		assertContains(t, task, want, "Task 9")
	}
	assertNotContains(t, task, "example/app#9", "Task 9 single-project issue")
	assertNotContains(t, queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] > summary`), "example/app", "Task 9 summary single-project dedupe")
	assertNotContains(t, task, "6 units, 2 landed", "Task 9 summary prose")
	if got := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] > summary .badge.blocked-count`); got != "2 blocked" {
		t.Errorf("Task 9 blocked count = %q, want 2 blocked", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] > summary .progress-breakdown`); got != "2 Done, 1 Ready to land, 1 In progress, 2 Queued" {
		t.Errorf("Task 9 progress breakdown = %q", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-key="units-without-task"] > summary .progress-breakdown`); got != "1 In progress" {
		t.Errorf("root units progress breakdown = %q, want 1 In progress", got)
	}
	if got := readTaskLink(t, ctx, `#tasks details[data-key="task:example/app:9"] > summary > .task-units-link`); got != (taskLinkState{
		Href: "#units", Text: "View units", NavTarget: "units",
		TaskKey: "task:example/app:9", AriaLabel: "View units for example/app#9",
	}) {
		t.Errorf("Task 9 View units link = %+v", got)
	}
	rootRow := queryText(t, ctx, `#tasks details[data-key="units-without-task"] > summary`)
	for _, want := range []string{"Unit status: 1 In progress", "View units"} {
		assertContains(t, rootRow, want, "Units without a task summary")
	}
	if got := readTaskLink(t, ctx, `#tasks details[data-key="units-without-task"] > summary > .task-units-link`); got != (taskLinkState{
		Href: "#units", Text: "View units", NavTarget: "units",
		UnitsRoot: "true", AriaLabel: "View units without a task",
	}) {
		t.Errorf("root row View units link = %+v", got)
	}
	if got := countNodes(t, ctx, `#units .stuck-cue, #tasks .task-unit .stuck-cue`); got != 0 {
		t.Errorf("walkthrough unusually long cues = %d, want 0", got)
	}

	unitLines := map[string]string{
		"12": "Boarded, engineer-1, 40 minutes, usual 45 minutes",
		"17": "In progress, engineer-2, 1 hour 20 minutes, no usual duration",
		"18": "Dispatched, engineer-2, waiting for Unit 17 to land",
		"19": "Dispatched, engineer-1, Waiting for a decision: Deploy to the test environment?",
	}
	for id, want := range unitLines {
		got := queryText(t, ctx, fmt.Sprintf(`#tasks details[data-key="task:example/app:9"] .task-unit[data-id="%s"] .line`, id))
		if got != want {
			t.Errorf("unit %s line = %q, want %q", id, got, want)
		}
	}
	unit18 := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] .task-unit[data-id="18"]`)
	assertNotContains(t, unit18, "usual", "Unit 18")
	assertNotContains(t, unit18, "minute", "Unit 18")
	assertNotContains(t, unit18, "hour", "Unit 18")

	unit19 := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] .task-unit[data-id="19"]`)
	assertContains(t, unit19, "Verify deployment checklist: Waiting for an answer from architect: Which environment to verify?, 15 minutes", "Unit 19 wait")
	unit21 := queryText(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit[data-id="21"]`)
	assertContains(t, unit21, "In progress, engineer-1, 2 hours, usual 1 hour", "Unit 21")
	assertContains(t, unit21, "Waiting for machine load: two end-to-end test runs use all cores, 25 minutes", "Unit 21 wait")
	afterTasks := evalValue[bool](t, ctx, `(() => {
		const task = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		const rootRow = document.querySelector('#tasks details[data-key="units-without-task"]');
		return Boolean(task && rootRow && !task.contains(rootRow) && (task.compareDocumentPosition(rootRow) & Node.DOCUMENT_POSITION_FOLLOWING) && rootRow.parentElement.lastElementChild === rootRow);
	})()`)
	if !afterTasks {
		t.Error("Units without a task should be the last Tasks row, after Task 9")
	}

	anomaly := queryText(t, ctx, `#anomalies .anomaly[data-id="3"]`)
	for _, want := range []string{"issue example/app#57 (Add CSV export) is open and has no recorded item", "discovered 1 hour ago", "Anomaly: issue not recorded", "Handled by", "architect", "Active, handled by session"} {
		assertContains(t, anomaly, want, "Agent anomalies")
	}
	if n := countNodes(t, ctx, "#needs .anomaly"); n != 0 {
		t.Errorf("#needs anomaly cards = %d, want 0", n)
	}
	assertContains(t, queryText(t, ctx, "#anomalies"), homepageAnomalyNote, "Agent anomalies")

	stats := queryText(t, ctx, `#stats [data-project="example/app"]`)
	for _, want := range []string{
		"example/app", "Window: 2026-11-18 to 2026-12-17 (last 30 local calendar days)",
		"How these numbers are counted", "Key numbers", "Cycle time", "Flow and quality", "Token usage",
		"Unit (In progress → Submitted)", "median 1 hour · 12 times",
		"Unit (Submitted → Approved)", "Unit (Submitted → Returned)",
		"Returns", "3 times", "CI duration", "median 10 minutes", "20 runs",
		"120K tokens", "Exact: 120,000 tokens", "Input", "60,000", "Output", "20,000",
		"Cache read", "30,000", "Cache creation", "10,000",
		"Reported content", "Required", "Missing",
		"Mismatched", "Corrected",
	} {
		assertContains(t, stats, want, "Statistics")
	}
	assertNotContains(t, stats, "after In progress", "Statistics")

	expandUnitColumn(t, ctx, "done")
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="13"]`)
	finished := queryText(t, ctx, `#units article.unit-card[data-id="13"]`)
	for _, want := range []string{
		"#13", "Browser test harness", "Landed",
		"task #9", "View task", "ended 18 hours 15 minutes ago",
	} {
		assertContains(t, finished, want, "Done, last 7 days")
	}
	assertNotContains(t, finished, "example/app#", "Done, last 7 days single-project dedupe")
	assertNotContains(t, finished, "2026-12-16 15:45:00", "Done, last 7 days")
	assertContains(t, queryText(t, ctx, "#units .top-blockers"), "Top blockers (2)", "Top blockers")
	assertContains(t, queryText(t, ctx, "#units .top-blockers-list"), "#17", "Top blockers")
	assertContains(t, queryText(t, ctx, "#units .top-blockers-list"), "Statistics trend chart", "Top blockers")
	assertContains(t, queryText(t, ctx, "#units .top-blockers-list"), "Waiting for a decision: Deploy to the test environment?", "Top blockers")
	if got := readTaskLink(t, ctx, `#units article.unit-card[data-id="13"] .task-view-link`); got != (taskLinkState{
		Href: "#tasks", Text: "View task", NavTarget: "tasks",
		TaskKey: "task:example/app:9", AriaLabel: "View task example/app#9 in Tasks",
	}) {
		t.Errorf("finished card 13 View task link = %+v", got)
	}

	decision := queryText(t, ctx, `#decisions details[data-id="9"]`)
	for _, want := range []string{
		"What should the statistics trend chart be drawn with?", "decided by", "Agent",
		"Inline SVG", "Canvas", "Reason", "It also needs no extra dependencies.",
		"How to undo", "Switch back to Canvas and rewrite trend.js.",
		"recorded by", "architect", "2026-12-17 00:00:00 UTC+00:00", "Unit 17",
	} {
		assertContains(t, decision, want, "Decisions")
	}
	assertNotContains(t, decision, "2026-12-17 08:00:00", "Decisions")
	serviceDecision := queryText(t, ctx, `#decisions details[data-id="8"]`)
	for _, want := range []string{"decided by", "Agent", "service", "No item"} {
		assertContains(t, serviceDecision, want, "decisions 8")
	}

	session := queryText(t, ctx, `#sessions [data-name="engineer-1"]`)
	for _, want := range []string{
		"engineer-1", "2026-12-17 01:55:00 UTC+00:00", "2026-12-16 01:00:00 UTC+00:00",
		"owner of 0", "assignee of 3", "1 Boarded", "1 In progress", "1 Dispatched",
		"Waiting for an answer from architect: Which deployment window should we use?, 30 minutes",
	} {
		assertContains(t, session, want, "session engineer-1")
	}
	for _, compact := range []string{"Embed web files", "Verify deployment in the test environment", "Complete end-to-end tests"} {
		assertNotContains(t, session, compact, "session engineer-1")
	}

	assertNoNullish(t, ctx)
}

// TestRenderOverviewRendersCountsAndPreservesFocus checks the overview strip
// stays hidden before render, renders every item from walkthrough data, updates
// counts on re-render while keeping the focused item, and hides on malformed
// sources.
func TestRenderOverviewRendersCountsAndPreservesFocus(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	initial := readHomepageOverview(t, ctx)
	if !initial.Hidden || len(initial.Items) != 0 {
		t.Fatalf("overview before render = %+v, want hidden and empty", initial)
	}

	renderSample(t, ctx, "walkthrough", "example/app")
	state := readHomepageOverview(t, ctx)
	if state.Hidden || state.Display == "none" {
		t.Fatalf("overview after render is hidden: %+v", state)
	}
	assertHomepageOverviewItems(t, state, walkthroughOverviewExpectations())

	if focused := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="anomalies"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`); !focused {
		t.Fatal("failed to focus overview item")
	}

	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("failed to parse walkthrough sample: %v", err)
	}
	data["waiting"] = append(data["waiting"].([]any), map[string]any{
		"project":        "example/app",
		"id":             2,
		"kind":           "decision",
		"question":       "Second question",
		"raised_by":      "architect",
		"raised_at":      "2026-12-17T09:30:00+08:00",
		"item":           nil,
		"context":        "Second waiting entry",
		"options":        []any{"Yes", "No"},
		"recommendation": "Yes",
	})
	renderValue(t, ctx, data, "example/app")
	updated := readHomepageOverview(t, ctx)
	if got := updated.Items[0]; got.Key != "needs" || got.Count != "2" {
		t.Errorf("Needs you item after re-render = %+v, want count 2", got)
	}
	if focusKey := evalValue[string](t, ctx,
		`document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || "") : ""`,
	); focusKey != "overview:anomalies" {
		t.Errorf("focus key after re-render = %q, want overview:anomalies", focusKey)
	}

	renderValue(t, ctx, map[string]any{"waiting": "bad", "sessions": map[string]any{}}, "example/app")
	hidden := readHomepageOverview(t, ctx)
	if !hidden.Hidden || hidden.Display != "none" || len(hidden.Items) != 0 {
		t.Errorf("overview with malformed sources = %+v, want hidden with no items", hidden)
	}
}

// TestRenderBoardedUnit checks that a boarded unit shows only its status,
// session, time in that state and usual time.
func TestRenderBoardedUnit(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	line := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] .task-unit[data-id="12"] .line`)
	const want = "Boarded, engineer-1, 40 minutes, usual 45 minutes"
	if line != want {
		t.Errorf("boarded unit line = %q, want %q", line, want)
	}
	unit := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] .task-unit[data-id="12"]`)
	for _, forbidden := range []string{"merge train", "queue", "check result", "merge-train"} {
		assertNotContains(t, unit, forbidden, "boarded unit")
	}
	expandUnitColumn(t, ctx, "ready-to-land")
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="12"]`)
	card := queryText(t, ctx, `#units article.unit-card[data-id="12"]`)
	for _, want := range []string{"Boarded", "engineer-1", "40 minutes, usual 45 minutes", "View task"} {
		assertContains(t, card, want, "boarded unit card")
	}
	for _, forbidden := range []string{"merge train", "queue", "check result", "merge-train"} {
		assertNotContains(t, card, forbidden, "boarded unit card")
	}
	if got := countNodes(t, ctx, `#units article.unit-card[data-id="12"] .stuck-cue, #tasks details[data-key="task:example/app:9"] .task-unit[data-id="12"] .stuck-cue`); got != 0 {
		t.Errorf("boarded unit unusually long cues = %d, want 0", got)
	}
	if got := readTaskLink(t, ctx, `#units article.unit-card[data-id="12"] .task-view-link`); got != (taskLinkState{
		Href: "#tasks", Text: "View task", NavTarget: "tasks",
		TaskKey: "task:example/app:9", AriaLabel: "View task example/app#9 in Tasks",
	}) {
		t.Errorf("boarded card 12 View task link = %+v", got)
	}
}

// TestRenderWaitLines checks that task, unit, work-item and session waits show
// their kind, waited target, reason and duration without replacing the unit line.
func TestRenderWaitLines(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	unitItem := map[string]any{"id": 12, "kind": "unit", "title": "Waiting unit", "issue": "example/app#12", "status": "In progress"}
	unitEntry := map[string]any{
		"project": "example/app", "item": unitItem,
		"session": "engineer-1", "session_role": "assignee",
		"status_at": "2026-12-17T08:40:00+08:00", "usual_seconds": 3600, "usual_count": 5,
		"blocked": []any{},
		"waits": []any{
			map[string]any{
				"project": "example/app", "id": 2, "kind": "load",
				"waited_session": nil, "waited_item": nil,
				"reason": "two end-to-end tests use all cores", "started_at": "2026-12-17T09:35:00+08:00", "work_item": nil,
			},
			map[string]any{
				"project": "example/app", "id": 3, "kind": "answer",
				"waited_session": "architect-a", "waited_item": nil,
				"reason": "Which environment?", "started_at": "2026-12-17T09:45:00+08:00",
				"work_item": map[string]any{"id": 40, "kind": "work-item", "title": "Verify deployment checklist", "issue": nil, "status": "In progress"},
			},
			map[string]any{
				"project": "example/app", "id": 4, "kind": "conflict",
				"waited_session": nil,
				"waited_item":    map[string]any{"id": 12, "kind": "unit", "title": "Embed web files", "issue": "example/app#12", "status": "Dispatched"},
				"reason":         "Conflicting deployment", "started_at": "2026-12-17T09:30:00+08:00", "work_item": nil,
			},
			map[string]any{
				"project": "example/app", "id": 5, "kind": "external",
				"waited_session": nil, "waited_item": nil,
				"reason": "Waiting for the CI window", "started_at": "2026-12-17T09:50:00+08:00", "work_item": nil,
			},
		},
	}
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting":  []any{},
		"active": map[string]any{
			"tasks": []any{map[string]any{
				"project": "example/app",
				"item":    map[string]any{"id": 9, "kind": "task", "title": "Waiting task", "issue": "example/app#9", "status": "In progress"},
				"owner":   "architect-a", "summary": "1 unit, 0 landed",
				"total_units": 1, "landed_units": 0,
				"waits": []any{map[string]any{
					"project": "example/app", "id": 1, "kind": "answer",
					"waited_session": "architect-a", "waited_item": nil,
					"reason": "Which deployment window?", "started_at": "2026-12-17T09:40:00+08:00", "work_item": nil,
				}},
				"units":     []any{unitEntry},
				"all_units": []any{unitEntry},
			}},
			"units": []any{},
		},
		"anomalies": []any{},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions": []any{
			map[string]any{
				"name": "engineer-wait", "owner_units": []any{}, "assignee_units": []any{},
				"waits": []any{map[string]any{
					"project": "example/app", "id": 6, "kind": "answer",
					"waited_session": "architect-a", "waited_item": nil,
					"reason": "Itemless question", "started_at": "2026-12-17T09:55:00+08:00", "work_item": nil,
				}},
				"last_recorded": nil, "registered_at": "2026-12-16T09:00:00+08:00",
			},
			map[string]any{
				"name": "engineer-idle", "owner_units": []any{}, "assignee_units": []any{},
				"waits": []any{}, "last_recorded": nil, "registered_at": "2026-12-16T09:00:00+08:00",
			},
		},
	}
	renderValue(t, ctx, data, "example/app")

	wantLines := map[string]string{
		`#tasks details[data-key="task:example/app:9"] .task-waits .wait`:              "Waiting for an answer from architect-a: Which deployment window?, 20 minutes",
		`#tasks details[data-key="task:example/app:9"] .task-unit[data-id="12"] .line`: "In progress, engineer-1, 1 hour 20 minutes, usual 1 hour",
	}
	for selector, want := range wantLines {
		if got := queryText(t, ctx, selector); got != want {
			t.Errorf("%s = %q, want %q", selector, got, want)
		}
	}
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="12"]`)
	unitWaits := attrTexts(t, ctx, `#units article.unit-card[data-id="12"] > .unit-card-details > .waits > .wait`)
	wantUnitWaits := []string{
		"Waiting for machine load: two end-to-end tests use all cores, 25 minutes",
		"Verify deployment checklist: Waiting for an answer from architect-a: Which environment?, 15 minutes",
		"Waiting because of a conflict with Unit 12 Embed web files #12: Conflicting deployment, 30 minutes",
		"Waiting for an external condition: Waiting for the CI window, 10 minutes",
	}
	if !slices.Equal(unitWaits, wantUnitWaits) {
		t.Errorf("unit waits = %v, want %v", unitWaits, wantUnitWaits)
	}
	if got := evalValue[string](t, ctx, `document.querySelector('#units article.unit-card[data-id="12"] > .unit-card-details > .waits > .wait .item-issue').getAttribute("title") || ""`); got != "example/app#12" {
		t.Errorf("conflict wait item issue title = %q, want example/app#12", got)
	}
	if got := attrValues(t, ctx, `#units article.unit-card[data-id="12"] > .unit-card-details > .waits > .wait`, "waitId"); !slices.Equal(got, []string{"2", "3", "4", "5"}) {
		t.Errorf("unit wait ids = %v, want [2 3 4 5]", got)
	}
	sessionWait := queryText(t, ctx, `#sessions [data-name="engineer-wait"] .session-waits .wait`)
	const wantSessionWait = "Waiting for an answer from architect-a: Itemless question, 5 minutes"
	if sessionWait != wantSessionWait {
		t.Errorf("session wait = %q, want %q", sessionWait, wantSessionWait)
	}
	if got := queryText(t, ctx, `#sessions [data-name="engineer-wait"] .session-waits h4`); got != "Waiting" {
		t.Errorf("session waiting heading = %q, want Waiting", got)
	}
	if got := queryText(t, ctx, `#sessions [data-name="engineer-idle"] .session-waits .waits-none`); got != "None" {
		t.Errorf("session without waits = %q, want None", got)
	}
	assertNoNullish(t, ctx)
}

type renderedWaitLine struct {
	Project *string `json:"project"`
	Text    string  `json:"text"`
}

func renderedWaitLines(t *testing.T, ctx context.Context, selector string) []renderedWaitLine {
	t.Helper()
	expr := fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => {
			const project = node.querySelector(':scope > .project');
			return { project: project ? (project.textContent || '') : null, text: (node.textContent || '') };
		})`,
		jsLiteral(selector),
	)
	return evalValue[[]renderedWaitLine](t, ctx, expr)
}

// TestRenderWaitProjectLabels checks that wait lines show their project label
// in the all-projects view or when the wait project differs from the selected
// project, and omit it when the selected project is the same.
func TestRenderWaitProjectLabels(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app", "example/web"},
		"waiting":  []any{},
		"active": map[string]any{
			"tasks": []any{
				map[string]any{
					"project": "example/app",
					"item":    map[string]any{"id": 9, "kind": "task", "title": "App task", "issue": nil, "status": "In progress"},
					"owner":   "architect-a", "summary": "App task summary",
					"waits": []any{map[string]any{
						"project": "example/app", "id": 1, "kind": "answer",
						"waited_session": "architect-a", "waited_item": nil,
						"reason": "App task wait", "started_at": "2026-12-17T09:40:00+08:00", "work_item": nil,
					}},
					"units": []any{map[string]any{
						"project": "example/app",
						"item":    map[string]any{"id": 12, "kind": "unit", "title": "App unit", "issue": nil, "status": "In progress"},
						"session": "engineer-a", "session_role": "assignee",
						"status_at": "2026-12-17T08:40:00+08:00", "usual_seconds": 3600, "usual_count": 5,
						"blocked": []any{},
						"waits": []any{
							map[string]any{
								"project": "example/app", "id": 2, "kind": "load",
								"waited_session": nil, "waited_item": nil,
								"reason": "Unit load", "started_at": "2026-12-17T09:35:00+08:00", "work_item": nil,
							},
							map[string]any{
								"project": "example/app", "id": 3, "kind": "answer",
								"waited_session": "architect-a", "waited_item": nil,
								"reason": "Which column?", "started_at": "2026-12-17T09:45:00+08:00",
								"work_item": map[string]any{"id": 40, "kind": "work-item", "title": "App work item", "issue": nil, "status": "In progress"},
							},
						},
					}},
				},
				map[string]any{
					"project": "example/web",
					"item":    map[string]any{"id": 19, "kind": "task", "title": "Web task", "issue": nil, "status": "In progress"},
					"owner":   "architect-w", "summary": "Web task summary",
					"waits": []any{map[string]any{
						"project": "example/web", "id": 4, "kind": "external",
						"waited_session": nil, "waited_item": nil,
						"reason": "Web task wait", "started_at": "2026-12-17T09:50:00+08:00", "work_item": nil,
					}},
					"units": []any{},
				},
			},
			"units": []any{map[string]any{
				"project": "example/web",
				"item":    map[string]any{"id": 22, "kind": "unit", "title": "Web unit", "issue": nil, "status": "In progress"},
				"session": "engineer-w", "session_role": "assignee",
				"status_at": "2026-12-17T08:40:00+08:00", "usual_seconds": 3600, "usual_count": 5,
				"blocked": []any{},
				"waits": []any{map[string]any{
					"project": "example/web", "id": 7, "kind": "load",
					"waited_session": nil, "waited_item": nil,
					"reason": "Web unit load", "started_at": "2026-12-17T09:52:00+08:00", "work_item": nil,
				}},
			}},
		},
		"anomalies": []any{},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions": []any{
			map[string]any{
				"name": "engineer-app", "owner_units": []any{}, "assignee_units": []any{},
				"waits": []any{map[string]any{
					"project": "example/app", "id": 5, "kind": "answer",
					"waited_session": "architect-a", "waited_item": nil,
					"reason": "App session wait", "started_at": "2026-12-17T09:55:00+08:00", "work_item": nil,
				}},
				"last_recorded": nil, "registered_at": "2026-12-16T09:00:00+08:00",
			},
			map[string]any{
				"name": "engineer-web", "owner_units": []any{}, "assignee_units": []any{},
				"waits": []any{map[string]any{
					"project": "example/web", "id": 6, "kind": "answer",
					"waited_session": "architect-w", "waited_item": nil,
					"reason": "Web session wait", "started_at": "2026-12-17T09:57:00+08:00", "work_item": nil,
				}},
				"last_recorded": nil, "registered_at": "2026-12-16T09:00:00+08:00",
			},
		},
	}

	checkWaitLabels := func(what, selector string, wantProjects, wantTexts []string) {
		t.Helper()
		lines := renderedWaitLines(t, ctx, selector)
		gotProjects := make([]string, 0, len(lines))
		gotTexts := make([]string, 0, len(lines))
		for _, line := range lines {
			if line.Project == nil {
				t.Errorf("%s: a wait line has no project label: %q", what, line.Text)
				gotProjects = append(gotProjects, "")
			} else {
				gotProjects = append(gotProjects, *line.Project)
			}
			gotTexts = append(gotTexts, line.Text)
		}
		if !slices.Equal(gotProjects, wantProjects) {
			t.Errorf("%s project labels = %v, want %v", what, gotProjects, wantProjects)
		}
		if !slices.Equal(gotTexts, wantTexts) {
			t.Errorf("%s wait lines = %v, want %v", what, gotTexts, wantTexts)
		}
	}
	checkNoWaitLabels := func(what, selector string, wantTexts []string) {
		t.Helper()
		lines := renderedWaitLines(t, ctx, selector)
		gotTexts := make([]string, 0, len(lines))
		for _, line := range lines {
			if line.Project != nil {
				t.Errorf("%s: wait %q shows project label %q", what, line.Text, *line.Project)
			}
			gotTexts = append(gotTexts, line.Text)
		}
		if !slices.Equal(gotTexts, wantTexts) {
			t.Errorf("%s wait lines = %v, want %v", what, gotTexts, wantTexts)
		}
	}

	renderValue(t, ctx, data, "")
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="12"]`)
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="22"]`)
	checkWaitLabels(
		"all-project task wait", `#tasks details[data-key="task:example/app:9"] .task-waits > .waits > .wait`,
		[]string{"example/app"},
		[]string{"example/app Waiting for an answer from architect-a: App task wait, 20 minutes"},
	)
	checkWaitLabels(
		"all-project other-project task wait", `#tasks details[data-key="task:example/web:19"] .task-waits > .waits > .wait`,
		[]string{"example/web"},
		[]string{"example/web Waiting for an external condition: Web task wait, 10 minutes"},
	)
	checkWaitLabels(
		"all-project unit waits", `#units article.unit-card[data-id="12"] > .unit-card-details > .waits > .wait`,
		[]string{"example/app", "example/app"},
		[]string{
			"example/app Waiting for machine load: Unit load, 25 minutes",
			"example/app App work item: Waiting for an answer from architect-a: Which column?, 15 minutes",
		},
	)
	checkWaitLabels(
		"all-project other-project unit wait", `#units article.unit-card[data-id="22"] > .unit-card-details > .waits > .wait`,
		[]string{"example/web"},
		[]string{"example/web Waiting for machine load: Web unit load, 8 minutes"},
	)
	checkWaitLabels(
		"all-project session wait", `#sessions article.session[data-name="engineer-app"] .session-waits .wait`,
		[]string{"example/app"},
		[]string{"example/app Waiting for an answer from architect-a: App session wait, 5 minutes"},
	)
	checkWaitLabels(
		"all-project other-project session wait", `#sessions article.session[data-name="engineer-web"] .session-waits .wait`,
		[]string{"example/web"},
		[]string{"example/web Waiting for an answer from architect-w: Web session wait, 3 minutes"},
	)

	renderValue(t, ctx, data, "example/app")
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="12"]`)
	checkNoWaitLabels(
		"selected-project task wait", `#tasks details[data-key="task:example/app:9"] .task-waits > .waits > .wait`,
		[]string{"Waiting for an answer from architect-a: App task wait, 20 minutes"},
	)
	checkNoWaitLabels(
		"selected-project unit waits", `#units article.unit-card[data-id="12"] > .unit-card-details > .waits > .wait`,
		[]string{
			"Waiting for machine load: Unit load, 25 minutes",
			"App work item: Waiting for an answer from architect-a: Which column?, 15 minutes",
		},
	)
	checkNoWaitLabels(
		"selected-project session wait", `#sessions article.session[data-name="engineer-app"] .session-waits .wait`,
		[]string{"Waiting for an answer from architect-a: App session wait, 5 minutes"},
	)
	if n := countNodes(t, ctx, `#tasks details[data-key="task:example/web:19"]`); n != 0 {
		t.Errorf("selected-project other-project task rows = %d, want 0", n)
	}
	if n := countNodes(t, ctx, `#units article.unit-card[data-id="22"]`); n != 0 {
		t.Errorf("selected-project other-project unit cards = %d, want 0", n)
	}
	checkWaitLabels(
		"selected-project other-project session wait", `#sessions article.session[data-name="engineer-web"] .session-waits .wait`,
		[]string{"example/web"},
		[]string{"example/web Waiting for an answer from architect-w: Web session wait, 3 minutes"},
	)

	renderValue(t, ctx, data, "EXAMPLE/APP")
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="12"]`)
	checkNoWaitLabels(
		"case-insensitive selected-project task wait", `#tasks details[data-key="task:example/app:9"] .task-waits > .waits > .wait`,
		[]string{"Waiting for an answer from architect-a: App task wait, 20 minutes"},
	)
	checkNoWaitLabels(
		"case-insensitive selected-project session wait", `#sessions article.session[data-name="engineer-app"] .session-waits .wait`,
		[]string{"Waiting for an answer from architect-a: App session wait, 5 minutes"},
	)
	checkWaitLabels(
		"case-insensitive other-project session wait", `#sessions article.session[data-name="engineer-web"] .session-waits .wait`,
		[]string{"example/web"},
		[]string{"example/web Waiting for an answer from architect-w: Web session wait, 3 minutes"},
	)
	assertNoNullish(t, ctx)
}

// TestRenderEmptyBlocks checks that every block of an empty response shows a
// heading and the empty marker without any item.
func TestRenderEmptyBlocks(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "empty", "")
	assertContains(t, queryText(t, ctx, "#units .top-blockers"), "Top blockers (0)", "empty Top blockers")
	if got := queryText(t, ctx, "#units .top-blockers-empty"); got != "No blocked units." {
		t.Errorf("empty Top blockers text = %q, want No blocked units.", got)
	}
	if got := countNodes(t, ctx, "#units .top-blockers-empty[data-empty]"); got != 0 {
		t.Errorf("Top blockers empty state should not use data-empty, found %d", got)
	}

	sections := map[string]struct {
		title   string
		count   string
		empties []string
	}{
		"needs":     {"Needs you", "(0)", []string{"Nothing is waiting for you."}},
		"anomalies": {"Agent anomalies", "(0)", []string{"No anomalies."}},
		"tasks":     {"Tasks", "(0)", []string{"No open task."}},
		"units":     {"Units", "", []string{"None", "None", "None", "None", "None"}},
		"sessions":  {"Sessions", "", []string{"None"}},
		"decisions": {"Decisions", "(0)", []string{"None"}},
		"stats":     {"Statistics", "", []string{"None"}},
	}
	for id, want := range sections {
		heading := queryText(t, ctx, "#"+id+" > h2")
		wantHeading := want.title
		if want.count != "" {
			wantHeading += " " + want.count
			if got := queryText(t, ctx, "#"+id+" [data-section-count]"); got != want.count {
				t.Errorf("section %s heading count = %q, want %q", id, got, want.count)
			}
			if got := evalValue[string](t, ctx, fmt.Sprintf(
				`document.querySelector(%s).getAttribute("aria-expanded") || ""`, jsLiteral("#"+id+" .section-toggle"),
			)); got != "false" {
				t.Errorf("section %s toggle aria-expanded = %q, want false", id, got)
			}
			if got := evalValue[bool](t, ctx, fmt.Sprintf(
				`document.getElementById(%s).hidden`, jsLiteral(id+"-body"),
			)); !got {
				t.Errorf("section %s body should stay hidden", id)
			}
		}
		if heading != wantHeading {
			t.Errorf("section %s heading = %q, want %q", id, heading, wantHeading)
		}
		text := queryText(t, ctx, "#"+id)
		assertContains(t, text, want.title, "section "+id)
		empties := attrTexts(t, ctx, fmt.Sprintf("#%s [data-empty]", id))
		if !slices.Equal(empties, want.empties) {
			t.Errorf("section %s empty markers = %v, want %v", id, empties, want.empties)
		}
		if n := countNodes(t, ctx, fmt.Sprintf("#%s [data-id], #%s [data-name], #%s [data-project]", id, id, id)); n != 0 {
			t.Errorf("section %s should have no items, actual %d", id, n)
		}
	}
	anomaliesText := queryText(t, ctx, "#anomalies")
	assertContains(t, anomaliesText, homepageAnomalyNote, "Agent anomalies note")
	if got := queryText(t, ctx, "#anomalies .anomalies-note"); got != homepageAnomalyNote {
		t.Errorf("anomalies note = %q", got)
	}
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	visible := evalValue[bool](t, ctx, `(() => {
		const ids = ["needs", "anomalies", "tasks", "decisions"];
		return ids.every((id) => {
			const section = document.getElementById(id);
			const body = document.getElementById(id + "-body");
			const empty = section.querySelector("[data-empty]");
			return body && !body.hidden && empty && empty.getClientRects().length > 0;
		});
	})()`)
	if !visible {
		t.Error("expanded empty sections should show their empty state")
	}
	if got := evalValue[string](t, ctx, `getComputedStyle(document.querySelector("#anomalies .anomalies-note")).display`); got == "none" {
		t.Error("expanded anomalies note should be visible")
	}
	assertNoNullish(t, ctx)
}

func attrTexts(t *testing.T, ctx context.Context, selector string) []string {
	t.Helper()
	expr := fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map(el => el.textContent)`,
		jsLiteral(selector),
	)
	return evalValue[[]string](t, ctx, expr)
}

// TestRenderNullFields checks that null fields and an empty options list have
// their own wording and no null, undefined or NaN appears on the page.
func TestRenderNullFields(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const data = `{
		"now": "2026-12-17T10:00:00+08:00",
		"projects": ["example/app"],
		"waiting": [{
			"project": "example/app", "id": 1, "kind": "blocker",
			"question": "Need a decision", "context": "", "options": [],
			"recommendation": null, "raised_by": null,
			"raised_at": "2026-12-17T09:00:00+08:00", "item": null
		}],
		"active": {
			"tasks": [{
				"project": "example/app",
				"item": {"id": 5, "kind": "task", "title": "Task with no owner", "issue": null, "status": "In progress"},
				"owner": null, "summary": null,
				"total_units": 1, "landed_units": 0,
				"units": [{
					"project": "example/app",
					"item": {"id": 6, "kind": "unit", "title": "Unit with no session", "issue": null, "status": "Dispatched"},
					"session": null, "session_role": null,
					"status_at": "2026-12-17T09:00:00+08:00",
					"usual_seconds": null, "usual_count": 0, "blocked": []
				}],
				"all_units": [{
					"project": "example/app",
					"item": {"id": 6, "kind": "unit", "title": "Unit with no session", "issue": null, "status": "Dispatched"},
					"session": null, "session_role": null,
					"status_at": "2026-12-17T09:00:00+08:00",
					"usual_seconds": null, "usual_count": 0, "blocked": []
				}]
			}],
			"units": []
		},
		"anomalies": [{
			"project": "example/app", "id": 1, "kind": "overdue", "item": null,
			"text": "There is an anomaly", "since": "2026-12-17T09:00:00+08:00", "recipients": []
		}],
		"stats": [],
		"finished": [],
		"decisions": [{
			"project": "example/app", "id": 2, "source": "session", "question": "Question",
			"options": [], "choice": "", "reason": "", "undo": "",
			"by": null, "at": "2026-12-17T09:30:00+08:00", "corrected_at": null, "item": null
		}],
		"sessions": [{
			"name": "engineer-new", "owner_units": [], "assignee_units": [],
			"last_recorded": null, "registered_at": "2026-12-17T09:00:00+08:00"
		}],
		"shelved_changes": [null, {"source": "ledger", "sequence": null, "failures": 1}]
	}`
	renderJSON(t, ctx, []byte(data), "example/app")

	waiting := queryText(t, ctx, `#needs .waiting-item[data-id="1"]`)
	for _, want := range []string{"Resolution needed", "No item", "No options", "None", "No session", "1 hour"} {
		assertContains(t, waiting, want, "Needs you")
	}
	task := queryText(t, ctx, `#tasks details[data-id="5"]`)
	for _, want := range []string{"owner: Unspecified", "0 / 1 landed"} {
		assertContains(t, task, want, "task 5")
	}
	unitLine := queryText(t, ctx, `#tasks details[data-id="5"] .task-unit[data-id="6"] .line`)
	const wantLine = "Dispatched, No session, 1 hour, no usual duration"
	if unitLine != wantLine {
		t.Errorf("unit 6 line = %q, want %q", unitLine, wantLine)
	}
	anomaly := queryText(t, ctx, `#anomalies .anomaly[data-id="1"]`)
	for _, want := range []string{"No item", "Handled by", "None", "discovered 1 hour ago", "Active, no session assigned yet"} {
		assertContains(t, anomaly, want, "Agent anomalies")
	}
	assertNotContains(t, anomaly, "Recipients", "Agent anomalies")
	wantAnomalyLabels := []string{
		"Item", "Handled by", "Last recorded", "Discovered", "Age grade",
		"Next step", "Close when", "Recurrence", "Related dismiss reason", "Improvement tracker",
	}
	if got := attrTexts(t, ctx, `#anomalies .anomaly[data-id="1"] dt`); !slices.Equal(got, wantAnomalyLabels) {
		t.Errorf("anomaly field labels = %v, want %v", got, wantAnomalyLabels)
	}
	decision := queryText(t, ctx, `#decisions details[data-id="2"]`)
	for _, want := range []string{"decided by", "Agent", "No options", "No session", "No item", "2026-12-17 01:30:00 UTC+00:00"} {
		assertContains(t, decision, want, "Decisions")
	}
	wantDecisionLabels := []string{"Options", "Reason", "How to undo", "Item"}
	if got := attrTexts(t, ctx, `#decisions details[data-id="2"] dt`); !slices.Equal(got, wantDecisionLabels) {
		t.Errorf("decision field labels = %v, want %v", got, wantDecisionLabels)
	}
	assertNotContains(t, decision, "Corrected", "Decisions")
	session := queryText(t, ctx, `#sessions [data-name="engineer-new"]`)
	for _, want := range []string{
		"Last recorded", "Never", "Name registered", "2026-12-17 01:00:00 UTC+00:00",
		"Last queried", "Wake", "none",
	} {
		assertContains(t, session, want, "Sessions")
	}
	wantSessionLabels := []string{"Last recorded", "Name registered", "Last queried", "Wake"}
	if got := attrTexts(t, ctx, `#sessions [data-name="engineer-new"] dt`); !slices.Equal(got, wantSessionLabels) {
		t.Errorf("session field labels = %v, want %v", got, wantSessionLabels)
	}
	if got := countNodes(t, ctx, "#anomalies .shelved-changes"); got != 0 {
		t.Errorf("malformed shelved changes nodes = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestRenderSessionNoTelemetry checks that a session marked without telemetry
// shows the literal fact without an anomaly or changes to its other fields.
func TestRenderSessionNoTelemetry(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions": []any{
			map[string]any{
				"name": "engineer-off", "owner_units": []any{}, "assignee_units": []any{},
				"waits": []any{}, "last_recorded": nil, "registered_at": "2026-12-16T09:00:00+08:00",
				"last_received": nil, "no_telemetry_received": true,
			},
			map[string]any{
				"name": "engineer-on", "owner_units": []any{}, "assignee_units": []any{},
				"waits": []any{}, "last_recorded": "2026-12-17T09:55:00+08:00",
				"registered_at": "2026-12-16T09:00:00+08:00",
				"last_received": "2026-12-17T09:56:00+08:00", "no_telemetry_received": false,
			},
		},
	}
	renderValue(t, ctx, data, "example/app")

	off := `#sessions [data-name="engineer-off"]`
	if got := queryText(t, ctx, off+" .no-telemetry"); got != "No telemetry received" {
		t.Errorf("no telemetry marker = %q", got)
	}
	for _, want := range []string{
		"Last recorded", "Never", "Name registered", "2026-12-16 01:00:00 UTC+00:00",
		"Last queried", "Wake", "none", "owner of 0", "assignee of 0",
	} {
		assertContains(t, queryText(t, ctx, off), want, "engineer-off session")
	}
	wantSessionLabels := []string{"Last recorded", "Name registered", "Last queried", "Wake"}
	if got := attrTexts(t, ctx, off+" dt"); !slices.Equal(got, wantSessionLabels) {
		t.Errorf("session field labels = %v, want %v", got, wantSessionLabels)
	}
	assertNotContains(t, queryText(t, ctx, off), "Anomaly", "engineer-off session")
	if got := countNodes(t, ctx, `#sessions [data-name="engineer-on"] .no-telemetry`); got != 0 {
		t.Errorf("engineer-on has %d no-telemetry markers, want 0", got)
	}
	if got := countNodes(t, ctx, "#anomalies .anomaly"); got != 0 {
		t.Errorf("anomalies = %d, want none for missing telemetry", got)
	}
	if got := countNodes(t, ctx, "#needs .anomaly"); got != 0 {
		t.Errorf("#needs anomalies = %d, want none", got)
	}
	assertNoNullish(t, ctx)
}

// TestRenderEscapesUntrustedText checks that HTML and quotes from the data are
// shown as literal text and no element or script is created from them.
func TestRenderEscapesUntrustedText(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	unitItem := func(id int, title string) map[string]any {
		return map[string]any{"id": id, "kind": "unit", "title": title, "issue": evilImg, "status": "In progress"}
	}
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "decision",
			"question": evilScript, "context": evilImg + "\nsecond line",
			"options": []any{evilScript, quoted}, "recommendation": evilImg,
			"raised_by": evilScript, "raised_at": "2026-12-17T09:00:00+08:00",
			"item": unitItem(19, evilScript),
		}},
		"active": map[string]any{
			"tasks": []any{map[string]any{
				"project": "example/app",
				"item":    map[string]any{"id": 9, "kind": "task", "title": evilImg, "issue": "example/app#9", "status": "In progress"},
				"owner":   evilScript, "summary": quoted,
				"units": []any{map[string]any{
					"project": "example/app", "item": unitItem(12, evilScript),
					"session": "engineer-1", "session_role": "assignee",
					"status_at":     "2026-12-17T09:00:00+08:00",
					"usual_seconds": 3600, "usual_count": 5,
					"blocked": []any{
						map[string]any{"kind": "dependency", "text": evilImg},
						map[string]any{"kind": "dependency", "text": evilImg, "item": unitItem(77, evilScript)},
					},
					"waits": []any{map[string]any{
						"project": "example/app", "id": 2, "kind": "answer",
						"waited_session": evilScript, "waited_item": nil,
						"reason": evilImg, "started_at": "2026-12-17T09:00:00+08:00",
						"work_item": map[string]any{"id": 40, "kind": "work-item", "title": quoted, "issue": nil, "status": "In progress"},
					}},
				}},
			}},
			"units": []any{},
		},
		"anomalies": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "overdue", "item": nil,
			"text": evilScript, "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{evilImg},
		}},
		"stats": []any{map[string]any{
			"project": "example/app",
			"phases": []any{map[string]any{
				"kind": evilImg, "name": evilScript,
				"from": "started", "from_label": quoted,
				"to": "submitted", "to_label": evilScript,
				"median_seconds": 60, "count": 1,
				"trend": []any{map[string]any{"date": "2026-12-16", "median_seconds": 60, "count": 1}},
			}},
			"returned":         map[string]any{"count": 0, "trend": []any{}},
			"ci":               map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":           map[string]any{"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0, "trend": []any{}},
			"reported_content": map[string]any{"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
		}},
		"finished": []any{},
		"decisions": []any{map[string]any{
			"project": "example/app", "id": 9, "source": "user", "question": evilScript,
			"options": []any{evilImg}, "choice": quoted, "reason": evilScript,
			"undo": evilImg, "by": evilScript, "at": "2026-12-17T08:00:00+08:00",
			"corrected_at": nil, "item": unitItem(17, evilScript),
		}},
		"sessions": []any{map[string]any{
			"name": evilScript, "owner_units": []any{},
			"assignee_units": []any{map[string]any{"project": "example/app", "item": unitItem(21, evilImg)}},
			"waits": []any{map[string]any{
				"project": "example/app", "id": 3, "kind": "conflict",
				"waited_session": nil,
				"waited_item":    unitItem(22, evilScript),
				"reason":         evilImg, "started_at": "2026-12-17T09:00:00+08:00", "work_item": nil,
			}},
			"last_recorded": nil, "registered_at": "2026-12-16T09:00:00+08:00",
		}},
		"shelved_changes": []any{map[string]any{
			"source": "ledger", "sequence": 1, "failures": 2,
			"last_error":      evilScript + " " + quoted,
			"first_failed_at": "2026-12-17T09:00:00+08:00",
			"last_failed_at":  "2026-12-17T09:05:00+08:00",
		}},
	}
	renderValue(t, ctx, data, "example/app")

	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in data was executed")
	}
	if n := countNodes(t, ctx, "main script, main img, main b"); n != 0 {
		t.Errorf("HTML in data was inserted as %d elements", n)
	}
	text := queryText(t, ctx, "main")
	for _, want := range []string{evilScript, evilImg, quoted, "second line"} {
		assertContains(t, text, want, "page text")
	}
	if got := queryText(t, ctx, "#needs .waiting-item[data-id=\"1\"] .question"); got != evilScript {
		t.Errorf("question displayed literally = %q, want %q", got, evilScript)
	}
	if got := queryText(t, ctx, "#needs .waiting-item[data-id=\"1\"] .context"); got != evilImg+"\nsecond line" {
		t.Errorf("context displayed literally = %q, want %q", got, evilImg+"\nsecond line")
	}
	anomalyText := queryText(t, ctx, `#anomalies .anomaly[data-id="1"]`)
	for _, want := range []string{evilScript, evilImg} {
		assertContains(t, anomalyText, want, "anomaly escaped text")
	}
	if got := queryText(t, ctx, `#anomalies .anomaly[data-id="1"] .text`); got != evilScript {
		t.Errorf("anomaly text displayed literally = %q, want %q", got, evilScript)
	}
	shelved := queryText(t, ctx, `#anomalies .shelved-changes`)
	for _, want := range []string{evilScript, quoted} {
		assertContains(t, shelved, want, "shelved changes escaped text")
	}
	if got := countNodes(t, ctx, `#anomalies .shelved-changes script, #anomalies .shelved-changes b`); got != 0 {
		t.Errorf("HTML in shelved changes inserted %d elements, want 0", got)
	}
	if got := queryText(t, ctx, `#units .top-blocker-text`); got != evilImg {
		t.Errorf("top blocker text displayed literally = %q, want %q", got, evilImg)
	}
	if got := queryText(t, ctx, `#units .top-blocker-title`); got != evilScript {
		t.Errorf("top blocker title displayed literally = %q, want %q", got, evilScript)
	}
	if got := countNodes(t, ctx, `#units .issue-id`); got != 0 {
		t.Errorf("fallback units issue-id markers = %d, want 0", got)
	}
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="12"]`)
	unitWait := queryText(t, ctx, `#units article.unit-card[data-id="12"] > .unit-card-details > .waits > .wait`)
	for _, want := range []string{evilScript, evilImg, quoted} {
		assertContains(t, unitWait, want, "unit wait text")
	}
	sessionWait := queryText(t, ctx, `#sessions article.session .session-waits .wait`)
	for _, want := range []string{evilScript, evilImg} {
		assertContains(t, sessionWait, want, "session wait text")
	}
	statsText := queryText(t, ctx, "#stats")
	for _, want := range []string{evilScript, evilImg, quoted} {
		assertContains(t, statsText, want, "statistics escaped text")
	}
}

type detailState struct {
	Open    bool    `json:"open"`
	ScrollY float64 `json:"scrollY"`
	Focus   string  `json:"focus"`
}

// TestRenderPreservesOpenDetailsFocusAndScroll checks that an expanded group,
// keyboard focus and scroll position survive a render with new data.
func TestRenderPreservesOpenDetailsFocusAndScroll(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 250)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	expandSection(t, ctx, "tasks")

	before := evalValue[detailState](t, ctx, `(() => {
		const d = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		if (!d) return { open: false, scrollY: 0, focus: '' };
		const summary = d.querySelector('summary');
		summary.click();
		summary.focus();
		window.scrollTo(0, 120);
		return {
			open: d.open,
			scrollY: window.scrollY,
			focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		};
	})()`)
	if !before.Open {
		t.Fatal("task row was not expanded")
	}
	if before.Focus != "task:example/app:9" {
		t.Fatalf("focus = %q, want %q", before.Focus, "task:example/app:9")
	}
	if before.ScrollY <= 0 {
		t.Fatalf("page did not scroll, scrollY = %v", before.ScrollY)
	}

	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("failed to parse walkthrough sample: %v", err)
	}
	active := data["active"].(map[string]any)
	tasks := active["tasks"].([]any)
	tasks[0].(map[string]any)["item"].(map[string]any)["title"] = "Updated task title"
	renderValue(t, ctx, data, "example/app")

	after := evalValue[detailState](t, ctx, `(() => {
		const d = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		return {
			open: Boolean(d && d.open),
			scrollY: window.scrollY,
			focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		};
	})()`)
	if !after.Open {
		t.Error("expanded task row collapsed after re-render")
	}
	if after.Focus != before.Focus {
		t.Errorf("focus after re-render = %q, want %q", after.Focus, before.Focus)
	}
	if after.ScrollY != before.ScrollY {
		t.Errorf("scrollY after re-render = %v, want %v", after.ScrollY, before.ScrollY)
	}
	if title := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] summary .title`); title != "Updated task title" {
		t.Errorf("task title after re-render = %q, want new data", title)
	}
}

// TestRenderDurationTiers checks every duration tier, its boundaries and
// elapsed time across different RFC 3339 offsets.
func TestRenderDurationTiers(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const nowText = "2026-12-17T10:00:00+08:00"
	now, err := time.Parse(time.RFC3339, nowText)
	if err != nil {
		t.Fatalf("failed to parse now: %v", err)
	}
	cases := []struct {
		seconds int64
		want    string
	}{
		{0, "under 1 minute"},
		{59, "under 1 minute"},
		{60, "1 minute"},
		{61, "1 minute"},
		{119, "1 minute"},
		{3599, "59 minutes"},
		{3600, "1 hour"},
		{3601, "1 hour"},
		{3659, "1 hour"},
		{3660, "1 hour 1 minute"},
		{5400, "1 hour 30 minutes"},
		{86399, "23 hours 59 minutes"},
		{86400, "1 day"},
		{86460, "1 day"},
		{90000, "1 day 1 hour"},
		{172800, "2 days"},
		{190800, "2 days 5 hours"},
		{259199, "2 days 23 hours"},
	}
	anomalies := make([]any, 0, len(cases)+2)
	for i, tc := range cases {
		anomalies = append(anomalies, map[string]any{
			"project": "example/app", "id": i + 1, "kind": "overdue", "item": nil,
			"text":       fmt.Sprintf("case %d", i+1),
			"since":      now.Add(-time.Duration(tc.seconds) * time.Second).Format(time.RFC3339),
			"recipients": []any{},
		})
	}
	offsetCases := []struct {
		since string
		want  string
	}{
		{"2026-12-16T21:00:00-05:00", "discovered under 1 minute ago"},
		{"2026-12-16T20:00:00-05:00", "discovered 1 hour ago"},
	}
	for i, tc := range offsetCases {
		anomalies = append(anomalies, map[string]any{
			"project": "example/app", "id": len(cases) + i + 1, "kind": "overdue", "item": nil,
			"text": fmt.Sprintf("offset %d", i+1), "since": tc.since, "recipients": []any{},
		})
	}
	renderValue(t, ctx, map[string]any{
		"now": nowText, "projects": []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": anomalies, "stats": []any{}, "finished": []any{},
		"decisions": []any{}, "sessions": []any{},
	}, "example/app")

	for i, tc := range cases {
		selector := fmt.Sprintf(`#anomalies .anomaly[data-id="%d"] .since`, i+1)
		got := queryText(t, ctx, selector)
		if want := "discovered " + tc.want + " ago"; got != want {
			t.Errorf("duration %d seconds: displayed %q, want %q", tc.seconds, got, want)
		}
	}
	for i, tc := range offsetCases {
		selector := fmt.Sprintf(`#anomalies .anomaly[data-id="%d"] .since`, len(cases)+i+1)
		if got := queryText(t, ctx, selector); got != tc.want {
			t.Errorf("time with different offset %s: displayed %q, want %q", tc.since, got, tc.want)
		}
	}
}

// TestRenderLocalTimes checks that timestamps are converted to the browser
// time zone with an explicit UTC offset label and do not show the server literal.
func TestRenderLocalTimes(t *testing.T) {
	t.Parallel()
	ctx := openRenderPageInTimezone(t, "America/Phoenix")
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats":     []any{},
		"finished": []any{map[string]any{
			"project":  "example/app",
			"item":     map[string]any{"id": 13, "kind": "unit", "title": "Unit", "issue": nil, "status": "Landed"},
			"ended_at": "2026-12-16T15:45:00+08:00",
		}},
		"decisions": []any{map[string]any{
			"project": "example/app", "id": 9, "source": "session", "question": "Time", "options": []any{},
			"choice": "Choice", "reason": "Reason", "undo": "Undo", "by": "architect",
			"at": "2026-12-17T08:00:00-05:00", "corrected_at": "2026-12-16T21:30:00-05:00", "item": nil,
		}},
		"sessions": []any{map[string]any{
			"name": "engineer-1", "owner_units": []any{}, "assignee_units": []any{},
			"last_recorded":   "2026-12-17T09:55:00+08:00",
			"registered_at":   "2026-12-16T09:00:00+08:00",
			"last_queried_at": "2026-12-17T09:50:00+08:00", "wake": "peers",
			"unread": 2, "oldest_unread_at": "2026-12-17T09:45:00+08:00", "oldest_unoffered_at": nil,
		}},
	}
	renderValue(t, ctx, data, "example/app")

	if got := queryText(t, ctx, `#decisions details[data-id="9"] .at`); got != "2026-12-17 06:00:00 UTC-07:00" {
		t.Errorf("decision time = %q, want local date and time with zone", got)
	}
	if got := queryText(t, ctx, `#decisions details[data-id="9"] .corrected-at`); got != "2026-12-16 19:30:00 UTC-07:00" {
		t.Errorf("decision corrected time = %q, want local date and time with zone", got)
	}
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="13"]`)
	finished := queryText(t, ctx, `#units article.unit-card[data-id="13"]`)
	assertContains(t, finished, "ended 18 hours 15 minutes ago", "done card")
	assertNotContains(t, finished, "2026-12-16 15:45:00", "done card")
	assertNotContains(t, finished, "2026-12-16 00:45:00", "done card")
	if got := queryText(t, ctx, `#sessions [data-name="engineer-1"] .last-recorded`); got != "2026-12-16 18:55:00 UTC-07:00" {
		t.Errorf("last recorded = %q", got)
	}
	if got := queryText(t, ctx, `#sessions [data-name="engineer-1"] .registered`); got != "2026-12-15 18:00:00 UTC-07:00" {
		t.Errorf("name registered time = %q", got)
	}
	if got := queryText(t, ctx, `#sessions [data-name="engineer-1"] .last-queried`); got != "2026-12-16 18:50:00 UTC-07:00" {
		t.Errorf("last queried time = %q", got)
	}
	if got := queryText(t, ctx, `#sessions [data-name="engineer-1"] .wake`); got != "peers" {
		t.Errorf("wake = %q, want peers", got)
	}
	sessions := queryText(t, ctx, "#sessions")
	assertNotContains(t, sessions, "2026-12-17 09:55:00", "sessions local time")
	assertNotContains(t, sessions, "2026-12-16 09:00:00", "sessions local time")
	assertNotContains(t, sessions, "2026-12-17 09:50:00", "sessions local time")
}

type viewportMetrics struct {
	ScrollWidth     int `json:"scrollWidth"`
	BodyScrollWidth int `json:"bodyScrollWidth"`
	InnerWidth      int `json:"innerWidth"`
}

// TestRenderLongTextAt360 checks that long unbroken text does not make the page
// wider than a 360 pixel viewport.
func TestRenderLongTextAt360(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	long := strings.Repeat("a", 400)
	longURL := "https://example.com/" + strings.Repeat("b", 300)
	unitItem := func(id int, title string) map[string]any {
		return map[string]any{"id": id, "kind": "unit", "title": title, "issue": longURL, "status": "In progress"}
	}
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "decision",
			"question": long, "context": longURL, "options": []any{long, longURL},
			"recommendation": longURL, "raised_by": long,
			"raised_at": "2026-12-17T09:00:00+08:00",
			"item":      unitItem(19, long),
		}},
		"active": map[string]any{
			"tasks": []any{map[string]any{
				"project": "example/app",
				"item":    map[string]any{"id": 9, "kind": "task", "title": long, "issue": longURL, "status": "In progress"},
				"owner":   long, "summary": longURL,
				"units": []any{map[string]any{
					"project": "example/app", "item": unitItem(12, long),
					"session": long, "session_role": "assignee",
					"status_at":     "2026-12-17T09:00:00+08:00",
					"usual_seconds": 3600, "usual_count": 5, "blocked": []any{},
				}},
			}},
			"units": []any{},
		},
		"anomalies": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "overdue", "item": nil,
			"text": longURL, "since": "2026-12-17T09:00:00+08:00", "recipients": []any{long},
		}},
		"stats": []any{map[string]any{
			"project": "example/app", "phases": []any{},
			"returned": map[string]any{"count": 0, "trend": []any{}},
			"ci":       map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":   map[string]any{"sum": 0, "trend": []any{}},
		}},
		"finished": []any{map[string]any{
			"project": "example/app", "item": unitItem(13, long),
			"ended_at": "2026-12-16T15:45:00+08:00",
		}},
		"decisions": []any{map[string]any{
			"project": "example/app", "id": 9, "question": long,
			"options": []any{longURL}, "choice": long, "reason": longURL,
			"undo": long, "by": long, "at": "2026-12-17T08:00:00+08:00",
			"item": unitItem(17, long),
		}},
		"sessions": []any{map[string]any{
			"name": "session-" + long, "owner_units": []any{},
			"assignee_units": []any{map[string]any{"project": "example/app", "item": unitItem(21, long)}},
			"last_recorded":  nil, "registered_at": "2026-12-16T09:00:00+08:00",
		}},
	}
	renderValue(t, ctx, data, "example/app")
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	evalValue[bool](t, ctx, `(() => {
		const summary = document.querySelector("#anomalies details.anomaly-group > summary.anomaly-group-summary");
		if (!summary) return false;
		if (!summary.parentElement.open) summary.click();
		return summary.parentElement.open;
	})()`)
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="12"]`)
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="13"]`)

	metrics := evalValue[viewportMetrics](t, ctx, `(() => ({
		scrollWidth: document.documentElement.scrollWidth,
		bodyScrollWidth: document.body.scrollWidth,
		innerWidth: window.innerWidth,
	}))()`)
	if metrics.InnerWidth != 360 {
		t.Errorf("viewport width = %d, want 360", metrics.InnerWidth)
	}
	if metrics.ScrollWidth > metrics.InnerWidth {
		t.Errorf("page scrollWidth = %d, greater than viewport width %d", metrics.ScrollWidth, metrics.InnerWidth)
	}
	if metrics.BodyScrollWidth > metrics.InnerWidth {
		t.Errorf("body scrollWidth = %d, greater than viewport width %d", metrics.BodyScrollWidth, metrics.InnerWidth)
	}
	if got := queryText(t, ctx, "#needs .waiting-item .question"); got != long {
		t.Errorf("long title was not displayed literally")
	}
	if got := queryText(t, ctx, "#anomalies .anomaly .text"); got != longURL {
		t.Errorf("long anomaly text was not displayed literally")
	}
	if got := queryText(t, ctx, "#anomalies .anomaly .recipients"); got != long {
		t.Errorf("long anomaly recipients were not displayed literally")
	}
	if got := queryText(t, ctx, `#tasks details[data-task-key="task:example/app:9"] > summary > .task-units-link`); got != "View units" {
		t.Errorf("long-text task units link = %q, want View units", got)
	}
	if got := queryText(t, ctx, `#units article.unit-card[data-id="12"] .task-view-link`); got != "View task" {
		t.Errorf("long-text task view link = %q, want View task", got)
	}
}

// TestRenderKeepsJSONOrder checks that sections and entries are displayed in
// the order the JSON gives without re-sorting.
func TestRenderKeepsJSONOrder(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	waiting := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "kind": "decision",
			"question": fmt.Sprintf("q%d", id), "context": "", "options": []any{},
			"recommendation": "", "raised_by": "architect",
			"raised_at": "2026-12-17T09:00:00+08:00", "item": nil,
		}
	}
	task := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app",
			"item":    map[string]any{"id": id, "kind": "task", "title": "Task", "issue": nil, "status": "In progress"},
			"owner":   "architect", "summary": "", "units": []any{},
		}
	}
	unit := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app",
			"item":    map[string]any{"id": id, "kind": "unit", "title": "Unit", "issue": nil, "status": "In progress"},
			"session": "engineer-1", "session_role": "assignee",
			"status_at": "2026-12-17T09:00:00+08:00", "usual_seconds": 3600,
			"usual_count": 5, "blocked": []any{},
		}
	}
	anomaly := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "kind": "overdue", "item": nil,
			"text": fmt.Sprintf("a%d", id), "since": "2026-12-17T09:00:00+08:00", "recipients": []any{},
		}
	}
	stats := func(project string) map[string]any {
		return map[string]any{"project": project, "phases": []any{}}
	}
	finished := func(id int) map[string]any {
		return map[string]any{
			"project":  "example/app",
			"item":     map[string]any{"id": id, "kind": "unit", "title": "Unit", "issue": nil, "status": "Landed"},
			"ended_at": "2026-12-16T09:00:00+08:00",
		}
	}
	decision := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "question": "Question",
			"options": []any{}, "choice": "", "reason": "", "undo": "",
			"by": "architect", "at": "2026-12-17T09:00:00+08:00", "item": nil,
		}
	}
	session := func(name string) map[string]any {
		return map[string]any{
			"name": name, "owner_units": []any{}, "assignee_units": []any{},
			"last_recorded": nil, "registered_at": "2026-12-16T09:00:00+08:00",
		}
	}
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{waiting(5), waiting(2), waiting(9)},
		"active":    map[string]any{"tasks": []any{task(8), task(3)}, "units": []any{unit(7), unit(1)}},
		"anomalies": []any{anomaly(9), anomaly(4), anomaly(6)},
		"stats":     []any{stats("z/proj"), stats("a/proj")},
		"finished":  []any{finished(10), finished(2), finished(5)},
		"decisions": []any{decision(4), decision(1)},
		"sessions":  []any{session("zeta"), session("alpha"), session("mike")},
	}
	renderValue(t, ctx, data, "")

	check := func(name, selector, attr string, want []string) {
		t.Helper()
		if got := attrValues(t, ctx, selector, attr); !slices.Equal(got, want) {
			t.Errorf("%s order = %v, want %v", name, got, want)
		}
	}
	check("Waiting for someone", "#needs .waiting-item[data-id]", "id", []string{"5", "2", "9"})
	if got := countNodes(t, ctx, "#needs .anomaly"); got != 0 {
		t.Errorf("#needs anomalies = %d, want 0", got)
	}
	check("Anomalies", "#anomalies .anomaly[data-id]", "id", []string{"4", "6", "9"})
	check("Tasks", "#tasks details.task-row:not(.root-units-row)[data-id]", "id", []string{"8", "3"})
	check("Units without a task", `#tasks details[data-key='units-without-task'] .task-unit[data-id]`, "id", []string{"7", "1"})
	check("Statistics", "#stats [data-project]", "project", []string{"z/proj", "a/proj"})
	expandUnitColumn(t, ctx, "done")
	check("Done, last 7 days", `#units [data-column='done'] .unit-card[data-id]`, "id", []string{"2", "5", "10"})
	check("Decisions", "#decisions details[data-id]", "id", []string{"4", "1"})
	check("Sessions", "#sessions [data-name]", "name", []string{"zeta", "alpha", "mike"})

	gotSections := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("main section")).map(el => el.id)`)
	wantSections := []string{"needs", "anomalies", "tasks", "units", "trains", "sessions", "decisions", "stats"}
	if !slices.Equal(gotSections, wantSections) {
		t.Errorf("section order = %v, want %v", gotSections, wantSections)
	}
	for id, want := range map[string]string{"needs": "(3)", "anomalies": "(3)", "tasks": "(3)", "decisions": "(2 · 0 user)"} {
		if got := queryText(t, ctx, "#"+id+" [data-section-count]"); got != want {
			t.Errorf("section %s count = %q, want %q", id, got, want)
		}
		if got := evalValue[bool](t, ctx, fmt.Sprintf(
			`document.getElementById(%s).hidden`, jsLiteral(id+"-body"),
		)); !got {
			t.Errorf("section %s body should stay hidden", id)
		}
	}
}

type projectItemText struct {
	Project string  `json:"project"`
	Text    *string `json:"text"`
}

func assertOwnProject(t *testing.T, context string, items []projectItemText) {
	t.Helper()
	if len(items) == 0 {
		t.Fatalf("%s: found no section items", context)
	}
	for _, item := range items {
		if item.Project == "" {
			t.Errorf("%s: an item has no data-project", context)
			continue
		}
		if item.Text == nil {
			t.Errorf("%s: item of project %q has no .project element", context, item.Project)
			continue
		}
		if *item.Text != item.Project {
			t.Errorf("%s: own .project text = %q, want %q", context, *item.Text, item.Project)
		}
	}
}

// TestRenderWritesProjectOnEveryItem checks that every project-scoped item
// carries its project, omits the matching badge in a single-project view and
// shows its project label in the all-project view, while single-project Tasks
// rows omit the label and shorten same-repo issue text.
func TestRenderWritesProjectOnEveryItem(t *testing.T) {
	t.Parallel()
	projectsExpr := `Array.from(document.querySelectorAll(
		'#needs [data-project], #anomalies [data-project], #tasks details.task-row[data-project], #tasks .task-unit[data-project], #decisions details[data-project]'
	)).map(el => {
		let project = null;
		if (el.matches('details.task-row, details.decision-row, details.anomaly-group')) {
			project = el.querySelector(':scope > summary > .project');
		} else {
			project = el.querySelector(':scope > .meta > .project');
		}
		return { project: el.dataset.project || '', text: project ? project.textContent : null };
	})`
	statsExpr := `Array.from(document.querySelectorAll('#stats [data-project]')).map(el => {
		const project = el.querySelector('.stats-project');
		return { project: el.dataset.project || '', text: project ? project.textContent : null };
	})`
	checkMatchingItemsOmitProject := func(context, project string, items []projectItemText) {
		t.Helper()
		if len(items) == 0 {
			t.Fatalf("%s: found no section items", context)
		}
		for _, item := range items {
			if item.Project == "" {
				t.Errorf("%s: an item has no data-project", context)
				continue
			}
			if item.Text != nil {
				t.Errorf("%s: item of project %q still shows .project %q in single-project view", context, item.Project, *item.Text)
			}
		}
	}

	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	checkMatchingItemsOmitProject("single-project section items", "example/app",
		evalValue[[]projectItemText](t, ctx, projectsExpr))
	assertOwnProject(t, "Statistics", evalValue[[]projectItemText](t, ctx, statsExpr))

	renderSample(t, ctx, "walkthrough", " EXAMPLE/APP ")
	checkMatchingItemsOmitProject("case-insensitive section items", "example/app",
		evalValue[[]projectItemText](t, ctx, projectsExpr))

	renderSample(t, ctx, "walkthrough", "")
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	assertOwnProject(t, "all-project section items", evalValue[[]projectItemText](t, ctx, projectsExpr))
	assertOwnProject(t, "Statistics", evalValue[[]projectItemText](t, ctx, statsExpr))

	cards := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('#units article.unit-card')).map(el => el.dataset.project || '')`)
	if len(cards) == 0 {
		t.Fatal("Units board rendered no cards")
	}
	for _, project := range cards {
		if project != "example/app" {
			t.Errorf("unit card project = %q, want example/app", project)
		}
	}
	if n := countNodes(t, ctx, "#sessions .unit-ref"); n != 0 {
		t.Errorf("compact session cards should not list unit references, found %d", n)
	}
	if n := countNodes(t, ctx, "#sessions [data-name]"); n == 0 {
		t.Error("Sessions rendered no cards")
	}

	renderSample(t, ctx, "walkthrough", "example/app")
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	for _, selector := range []string{
		"#tasks details.task-row[data-project] > summary > .project",
		"#tasks .task-unit[data-project] > .meta > .project",
	} {
		if n := countNodes(t, ctx, selector); n != 0 {
			t.Errorf("single-project %s count = %d, want 0", selector, n)
		}
	}
	for _, selector := range []string{
		"#tasks details.task-row[data-project]",
		"#tasks .task-unit[data-project]",
	} {
		projects := attrValues(t, ctx, selector, "project")
		if len(projects) == 0 {
			t.Fatalf("single-project %s found no items", selector)
		}
		for _, project := range projects {
			if project != "example/app" {
				t.Errorf("single-project %s data-project = %q, want example/app", selector, project)
			}
		}
	}
	if got := attrTexts(t, ctx, `#tasks details.task-row:not(.root-units-row) > summary a.issue-link`); !slices.Equal(got, []string{"#9"}) {
		t.Errorf("single-project task issue text = %v, want [#9]", got)
	}
	if got := attrTexts(t, ctx, `#tasks .task-unit a.issue-link`); !slices.Equal(got, []string{"#11", "#12", "#13", "#17", "#18", "#19", "#21"}) {
		t.Errorf("single-project unit issue texts = %v", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] > summary a.issue-link`); got != "#9" {
		t.Errorf("single-project task issue link = %q, want #9", got)
	}
	if got := evalValue[string](t, ctx, `document.querySelector('#tasks details[data-key="task:example/app:9"] > summary a.issue-link').getAttribute('href') || ''`); got != "https://github.com/example/app/issues/9" {
		t.Errorf("single-project task issue href = %q", got)
	}
}

// TestRenderWaitingAndDecisionsShowRequiredFields checks that the fields
// required for waiting items and decisions are visible without expanding and
// compare by field class against the sample values.
func TestRenderWaitingAndDecisionsShowRequiredFields(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	for _, id := range []string{"needs", "decisions"} {
		expandSection(t, ctx, id)
	}

	fold := evalValue[map[string]int](t, ctx, `(() => {
		const hiddenWaiting = Array.from(document.querySelectorAll('#needs .waiting-item'))
			.filter(el => el.getClientRects().length === 0).length;
		const decisionRows = document.querySelectorAll('#decisions details.decision-row').length;
		const hiddenSummaries = Array.from(document.querySelectorAll('#decisions details.decision-row > summary'))
			.filter(el => el.getClientRects().length === 0).length;
		const openRow = document.querySelector('#decisions details[data-id="9"]');
		if (openRow) openRow.open = true;
		const hiddenFields = Array.from(document.querySelectorAll('#decisions details[data-id="9"] .fields'))
			.filter(el => el.getClientRects().length === 0).length;
		return {
			hiddenWaiting: hiddenWaiting,
			decisionRows: decisionRows,
			hiddenSummaries: hiddenSummaries,
			hiddenFields: hiddenFields,
		};
	})()`)
	if fold["hiddenWaiting"] != 0 {
		t.Errorf("%d waiting items are invisible", fold["hiddenWaiting"])
	}
	if fold["decisionRows"] != 4 {
		t.Errorf("decision rows = %d, want 4", fold["decisionRows"])
	}
	if fold["hiddenSummaries"] != 0 {
		t.Errorf("%d decision summaries are invisible", fold["hiddenSummaries"])
	}
	if fold["hiddenFields"] != 0 {
		t.Errorf("%d expanded decision fields are invisible", fold["hiddenFields"])
	}

	waitingLabels := attrTexts(t, ctx, `#needs .waiting-item[data-id="1"] dt`)
	wantWaitingLabels := []string{"Context", "Options", "Recommendation", "Raised by", "Item", "Waiting"}
	if !slices.Equal(waitingLabels, wantWaitingLabels) {
		t.Errorf("waiting field labels = %v, want %v", waitingLabels, wantWaitingLabels)
	}
	waitingFields := map[string]string{
		".context":        "Unit 19 has passed local checks; only the test environment is left.\nDeploying occupies the test environment for about 10 minutes, after which the engineer verifies the API once more.",
		".recommendation": "Deploy to the test environment",
		".raised-by":      "architect",
		".waited":         "3 hours",
	}
	for selector, want := range waitingFields {
		if got := queryText(t, ctx, `#needs .waiting-item[data-id="1"] `+selector); got != want {
			t.Errorf("waiting %s = %q, want %q", selector, got, want)
		}
	}
	if got := attrTexts(t, ctx, `#needs .waiting-item[data-id="1"] .options li`); !slices.Equal(got, []string{"Deploy to the test environment", "Check locally only"}) {
		t.Errorf("waiting options = %v, want [Deploy to the test environment Check locally only]", got)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"] .item-field`), "Unit 19", "waiting item")

	decisionLabels := attrTexts(t, ctx, `#decisions details[data-id="9"] dt`)
	wantDecisionLabels := []string{"Options", "Reason", "How to undo", "Item"}
	if !slices.Equal(decisionLabels, wantDecisionLabels) {
		t.Errorf("decision field labels = %v, want %v", decisionLabels, wantDecisionLabels)
	}
	decisionFields := map[string]string{
		".decided-by": "Agent",
		".choice":     "Inline SVG",
		".reason":     "There are few trend points; SVG makes text alternatives and light/dark theme support easy.\nIt also needs no extra dependencies.",
		".undo":       "Switch back to Canvas and rewrite trend.js.",
		".by":         "architect",
		".at":         "2026-12-17 00:00:00 UTC+00:00",
	}
	for selector, want := range decisionFields {
		if got := queryText(t, ctx, `#decisions details[data-id="9"] `+selector); got != want {
			t.Errorf("decision %s = %q, want %q", selector, got, want)
		}
	}
	if got := attrTexts(t, ctx, `#decisions details[data-id="9"] .options li`); !slices.Equal(got, []string{"Inline SVG", "Canvas"}) {
		t.Errorf("decision options = %v, want [Inline SVG Canvas]", got)
	}
	assertContains(t, queryText(t, ctx, `#decisions details[data-id="9"] .item-field`), "Unit 17", "decision item")
	if got := queryText(t, ctx, `#decisions details[data-id="8"] .decided-by`); got != "Agent" {
		t.Errorf("service decision .decided-by = %q, want Agent", got)
	}

	recipients := queryText(t, ctx, `#anomalies .anomaly[data-id="3"] .recipients`)
	if recipients != "architect" {
		t.Errorf("anomaly recipients = %q, want %q", recipients, "architect")
	}
	wantAnomalyLabels := []string{
		"Item", "Handled by", "Last recorded", "Discovered", "Age grade",
		"Next step", "Close when", "Recurrence", "Related dismiss reason", "Improvement tracker",
	}
	if got := attrTexts(t, ctx, `#anomalies .anomaly[data-id="3"] dt`); !slices.Equal(got, wantAnomalyLabels) {
		t.Errorf("anomaly field labels = %v, want %v", got, wantAnomalyLabels)
	}
	if got := queryText(t, ctx, `#anomalies .anomaly[data-id="3"] .agent-status`); got != "Active, handled by session" {
		t.Errorf("anomaly status = %q, want Active, handled by session", got)
	}
}

// TestRenderDecisionSourceAndCorrection checks that decisions show who decided,
// hide empty user decision fields, and show a correction time only when corrected.
func TestRenderDecisionSourceAndCorrection(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	decision := func(id int, source any, options []any, choice, reason, undo string, by any, at string, correctedAt any) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "source": source,
			"question": fmt.Sprintf("Question %d", id), "options": options,
			"choice": choice, "reason": reason, "undo": undo, "by": by,
			"at": at, "corrected_at": correctedAt, "item": nil,
		}
	}
	const at = "2026-12-17T08:00:00+08:00"
	decisions := []any{
		decision(1, "user", []any{}, "Yes", "", "", "architect-a", at, nil),
		decision(2, "user", []any{"Deploy", "Wait"}, "Deploy", "", "", "architect-a", at, nil),
		decision(3, "user", []any{}, "Keep", "Only a reason", "", "architect-a", at, nil),
		decision(4, "user", []any{}, "Keep", "", "Revert it", "architect-a", at, nil),
		decision(5, "user", []any{}, "Ship", "", "", "architect-a", at, "2026-12-17T09:30:00+08:00"),
		decision(6, "session", []any{}, "", "", "", "architect", at, nil),
		decision(7, "session", []any{"A"}, "A", "Because", "Reverse it", "service", at, "2026-12-16T21:05:00-05:00"),
		decision(8, nil, []any{}, "", "", "", nil, at, nil),
		map[string]any{
			"project": "example/app", "id": 9, "question": "No source",
			"options": []any{}, "choice": "", "reason": "", "undo": "",
			"by": "architect", "at": at, "corrected_at": nil, "item": nil,
		},
	}
	renderValue(t, ctx, map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{"example/app"},
		"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{}, "stats": []any{}, "finished": []any{},
		"decisions": decisions, "sessions": []any{},
	}, "example/app")

	checkLabels := func(id int, want []string) {
		t.Helper()
		got := attrTexts(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"] dt`, id))
		if !slices.Equal(got, want) {
			t.Errorf("decision %d labels = %v, want %v", id, got, want)
		}
	}
	checkText := func(id int, selector, want string) {
		t.Helper()
		got := queryText(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"] %s`, id, selector))
		if got != want {
			t.Errorf("decision %d %s = %q, want %q", id, selector, got, want)
		}
	}
	assertNoCorrected := func(id int) {
		t.Helper()
		if n := countNodes(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"] .corrected-at`, id)); n != 0 {
			t.Errorf("decision %d has %d corrected-at elements, want 0", id, n)
		}
	}

	checkLabels(1, []string{"Item"})
	checkText(1, ".decided-by", "User")
	checkText(1, ".by", "architect-a")
	checkText(1, ".at", "2026-12-17 00:00:00 UTC+00:00")
	article1 := queryText(t, ctx, `#decisions details[data-id="1"]`)
	for _, unwanted := range []string{"Options", "Reason", "How to undo", "No options", "None"} {
		assertNotContains(t, article1, unwanted, "decision 1")
	}
	assertNoCorrected(1)

	checkLabels(2, []string{"Options", "Item"})
	checkText(2, ".decided-by", "User")
	if got := attrTexts(t, ctx, `#decisions details[data-id="2"] .options li`); !slices.Equal(got, []string{"Deploy", "Wait"}) {
		t.Errorf("decision 2 options = %v, want [Deploy Wait]", got)
	}
	article2 := queryText(t, ctx, `#decisions details[data-id="2"]`)
	assertNotContains(t, article2, "Reason", "decision 2")
	assertNotContains(t, article2, "How to undo", "decision 2")
	assertNotContains(t, article2, "No options", "decision 2")
	assertNoCorrected(2)

	checkLabels(3, []string{"Reason", "Item"})
	checkText(3, ".decided-by", "User")
	checkText(3, ".reason", "Only a reason")
	article3 := queryText(t, ctx, `#decisions details[data-id="3"]`)
	assertNotContains(t, article3, "Options", "decision 3")
	assertNotContains(t, article3, "How to undo", "decision 3")
	assertNoCorrected(3)

	checkLabels(4, []string{"How to undo", "Item"})
	checkText(4, ".decided-by", "User")
	checkText(4, ".undo", "Revert it")
	article4 := queryText(t, ctx, `#decisions details[data-id="4"]`)
	assertNotContains(t, article4, "Options", "decision 4")
	assertNotContains(t, article4, "Reason", "decision 4")
	assertNoCorrected(4)

	checkLabels(5, []string{"Item"})
	checkText(5, ".decided-by", "User")
	checkText(5, ".corrected-at", "2026-12-17 01:30:00 UTC+00:00")
	checkText(5, ".corrected-indicator", "Corrected 2026-12-17 01:30:00 UTC+00:00")

	checkLabels(6, []string{"Options", "Reason", "How to undo", "Item"})
	checkText(6, ".decided-by", "Agent")
	checkText(6, ".options-wrap", "No options")
	checkText(6, ".reason", "None")
	checkText(6, ".undo", "None")
	assertNoCorrected(6)

	checkLabels(7, []string{"Options", "Reason", "How to undo", "Item"})
	checkText(7, ".decided-by", "Agent")
	checkText(7, ".by", "service")
	checkText(7, ".corrected-at", "2026-12-17 02:05:00 UTC+00:00")

	checkLabels(8, []string{"Options", "Reason", "How to undo", "Item"})
	checkText(8, ".decided-by", "Agent")
	checkText(8, ".by", "No session")
	assertNoCorrected(8)

	checkLabels(9, []string{"Options", "Reason", "How to undo", "Item"})
	checkText(9, ".decided-by", "Agent")
	assertNoCorrected(9)

	assertNoNullish(t, ctx)
}

type sectionHeadingState struct {
	Section  string `json:"section"`
	Labelled string `json:"labelledBy"`
	Found    bool   `json:"found"`
	Direct   bool   `json:"direct"`
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Same     bool   `json:"same"`
	Content  string `json:"content"`
}

func indexHeadings(t *testing.T) map[string]string {
	t.Helper()
	headings := map[string]string{}
	labelRE := regexp.MustCompile(`(?is)<span class="section-toggle-label">(.*?)</span>`)
	for _, match := range h2RE.FindAllSubmatch(readIndex(t), -1) {
		attrs := tagAttrs("<h2" + string(match[1]) + ">")
		id, _ := attrValue(attrs, "id")
		text := string(match[2])
		if label := labelRE.FindSubmatch(match[2]); label != nil {
			text = string(label[1])
		}
		headings[id] = strings.TrimSpace(text)
	}
	return headings
}

// TestRenderSectionHeadings checks that rendering keeps the h2 headings from
// index.html, updates the four collapsed section counts and keeps
// aria-labelledby resolving.
func TestRenderSectionHeadings(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if !evalValue[bool](t, ctx, `(() => {
		window.__headings = Array.from(document.querySelectorAll("main > section"))
			.map((section) => section.querySelector(":scope > h2"));
		for (const id of ["needs", "anomalies", "tasks", "decisions"]) {
			const toggle = document.querySelector("#" + id + " .section-toggle");
			const count = document.querySelector("#" + id + " [data-section-count]");
			if (!toggle || !count || toggle.getAttribute("aria-expanded") !== "false" || count.textContent !== "") {
				return false;
			}
		}
		return true;
	})()`) {
		t.Fatal("collapsible sections should start collapsed with empty counts")
	}
	wantHeadings := indexHeadings(t)
	if len(wantHeadings) != 8 {
		t.Fatalf("index.html has %d headings, want 8", len(wantHeadings))
	}
	check := func(sampleName string, counts map[string]string) {
		t.Helper()
		states := evalValue[[]sectionHeadingState](t, ctx, `Array.from(document.querySelectorAll("main > section")).map((section, index) => {
			const labelledBy = section.getAttribute("aria-labelledby") || "";
			const heading = labelledBy === "" ? null : document.getElementById(labelledBy);
			return {
				section: section.id,
				labelledBy: labelledBy,
				found: heading !== null,
				direct: heading !== null && heading.parentElement === section,
				tag: heading ? heading.tagName : "",
				text: heading ? heading.textContent : "",
				same: window.__headings[index] === section.querySelector(":scope > h2"),
				content: section.textContent,
			};
		})`)
		if len(states) != 8 {
			t.Errorf("%s: section count = %d, want 8", sampleName, len(states))
		}
		for _, state := range states {
			want, ok := wantHeadings[state.Labelled]
			if !ok {
				t.Errorf("%s: section %s aria-labelledby = %q has no matching heading in index.html", sampleName, state.Section, state.Labelled)
				continue
			}
			if !state.Found {
				t.Errorf("%s: section %s aria-labelledby target %s not found", sampleName, state.Section, state.Labelled)
			}
			if !state.Direct || state.Tag != "H2" {
				t.Errorf("%s: section %s heading is not an h2 inside the section (direct=%v tag=%q)", sampleName, state.Section, state.Direct, state.Tag)
			}
			if !state.Same {
				t.Errorf("%s: section %s h2 was replaced", sampleName, state.Section)
			}
			wantText := want
			if count, ok := counts[state.Section]; ok {
				wantText = want + " " + count
				if got := queryText(t, ctx, "#"+state.Section+" .section-toggle-label"); got != want {
					t.Errorf("%s: section %s toggle label = %q, want %q", sampleName, state.Section, got, want)
				}
				if got := queryText(t, ctx, "#"+state.Section+" [data-section-count]"); got != count {
					t.Errorf("%s: section %s count = %q, want %q", sampleName, state.Section, got, count)
				}
			}
			if state.Text != wantText {
				t.Errorf("%s: section %s heading = %q, want %q", sampleName, state.Section, state.Text, wantText)
			}
		}
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	check("walkthrough", map[string]string{
		"needs": "(1)", "anomalies": "(active 1 · main issue not recorded)", "tasks": "(2)", "decisions": "(4 · 2 user)",
	})
	renderSample(t, ctx, "empty", "")
	check("empty", map[string]string{"needs": "(0)", "anomalies": "(0)", "tasks": "(0)", "decisions": "(0)"})
}

type sectionToggleState struct {
	Expanded string `json:"expanded"`
	Hidden   bool   `json:"hidden"`
	Display  string `json:"display"`
	Controls string `json:"controls"`
	BodyID   string `json:"bodyId"`
	Body     bool   `json:"body"`
	Count    string `json:"count"`
	Label    string `json:"label"`
}

// TestRenderSectionHeadingsCollapsedCountsAndToggles checks default collapse,
// counts, independent click toggles, refresh persistence and zero-count empty
// states for the four summary sections.
func TestRenderSectionHeadingsCollapsedCountsAndToggles(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	labels := map[string]string{
		"needs":     "Needs you",
		"anomalies": "Agent anomalies",
		"tasks":     "Tasks",
		"decisions": "Decisions",
	}
	readState := func(id string) sectionToggleState {
		t.Helper()
		expr := fmt.Sprintf(`(() => {
			const section = document.getElementById(%s);
			const button = section ? section.querySelector(":scope > h2 > .section-toggle") : null;
			const controls = button ? (button.getAttribute("aria-controls") || "") : "";
			const body = controls ? document.getElementById(controls) : null;
			const count = section ? section.querySelector("[data-section-count]") : null;
			const label = section ? section.querySelector(".section-toggle-label") : null;
			return {
				expanded: button ? (button.getAttribute("aria-expanded") || "") : "",
				hidden: body ? body.hidden : false,
				display: body ? getComputedStyle(body).display : "",
				controls: controls,
				bodyId: body ? body.id : "",
				body: Boolean(body && body.hasAttribute("data-section-body")),
				count: count ? count.textContent : "",
				label: label ? label.textContent : "",
			};
		})()`, jsLiteral(id))
		return evalValue[sectionToggleState](t, ctx, expr)
	}
	ids := []string{"needs", "anomalies", "tasks", "decisions"}
	for _, id := range ids {
		got := readState(id)
		if got.Label != labels[id] || got.Expanded != "false" || !got.Hidden || got.Display != "none" ||
			got.Controls != id+"-body" || got.BodyID != id+"-body" || !got.Body || got.Count != "" {
			t.Errorf("initial %s state = %+v", id, got)
		}
	}
	for _, id := range []string{"units", "sessions", "stats"} {
		if got := countNodes(t, ctx, "#"+id+" .section-toggle"); got != 0 {
			t.Errorf("section %s toggles = %d, want 0", id, got)
		}
		if got := evalValue[bool](t, ctx, fmt.Sprintf(`document.querySelector("#%s > [data-section-body]").hidden`, id)); got {
			t.Errorf("section %s should stay open", id)
		}
	}

	renderSample(t, ctx, "walkthrough", "example/app")
	wantCounts := map[string]string{
		"needs":     "(1)",
		"anomalies": "(active 1 · main issue not recorded)",
		"tasks":     "(2)",
		"decisions": "(4 · 2 user)",
	}
	for _, id := range ids {
		got := readState(id)
		if got.Count != wantCounts[id] || got.Label != labels[id] || got.Expanded != "false" || !got.Hidden || got.Display != "none" {
			t.Errorf("rendered %s state = %+v, want count %q collapsed", id, got, wantCounts[id])
		}
		if got := queryText(t, ctx, "#"+id+" > h2"); got != labels[id]+" "+wantCounts[id] {
			t.Errorf("section %s heading = %q, want %q", id, got, labels[id]+" "+wantCounts[id])
		}
	}

	// Clicking the heading label expands only that section; clicking again collapses it.
	evalValue[bool](t, ctx, `(() => { document.querySelector("#needs .section-toggle-label").click(); return true; })()`)
	if got := readState("needs"); got.Expanded != "true" || got.Hidden || got.Display == "none" {
		t.Errorf("needs after label click = %+v", got)
	}
	if got := evalValue[int](t, ctx, `document.querySelector("#needs .waiting-item").getClientRects().length`); got == 0 {
		t.Error("expanded Needs you waiting item should be visible")
	}
	for _, id := range []string{"anomalies", "tasks", "decisions"} {
		if got := readState(id); got.Expanded != "false" || !got.Hidden {
			t.Errorf("%s changed when Needs you was expanded: %+v", id, got)
		}
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#needs .section-toggle").click(); return true; })()`)
	if got := readState("needs"); got.Expanded != "false" || !got.Hidden || got.Display != "none" {
		t.Errorf("needs after second click = %+v", got)
	}

	for _, id := range []string{"anomalies", "tasks", "decisions", "needs"} {
		evalValue[bool](t, ctx, fmt.Sprintf(`(() => { document.querySelector(%s).click(); return true; })()`, jsLiteral("#"+id+" .section-toggle")))
		if got := readState(id); got.Expanded != "true" || got.Hidden || got.Display == "none" {
			t.Errorf("%s after expand click = %+v", id, got)
		}
	}
	if got := evalValue[int](t, ctx, `document.querySelector("#decisions details.decision-row > summary").getClientRects().length`); got == 0 {
		t.Error("expanded Decisions row should be visible")
	}

	// Collapse one section and refresh with new data; each section keeps its state
	// while counts update for the new payload.
	evalValue[bool](t, ctx, `(() => { document.querySelector("#needs .section-toggle").click(); return true; })()`)
	renderSample(t, ctx, "empty", "")
	for id, want := range map[string]string{"needs": "(0)", "anomalies": "(0)", "tasks": "(0)", "decisions": "(0)"} {
		got := readState(id)
		if got.Count != want {
			t.Errorf("empty %s count = %q, want %q", id, got.Count, want)
		}
	}
	for _, id := range []string{"needs"} {
		if got := readState(id); got.Expanded != "false" || !got.Hidden {
			t.Errorf("collapsed %s should stay collapsed after refresh: %+v", id, got)
		}
	}
	for _, id := range []string{"anomalies", "tasks", "decisions"} {
		if got := readState(id); got.Expanded != "true" || got.Hidden {
			t.Errorf("expanded %s should stay expanded after refresh: %+v", id, got)
		}
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#needs .section-toggle").click(); return true; })()`)
	emptyVisible := evalValue[bool](t, ctx, `(() => {
		for (const id of ["needs", "anomalies", "tasks", "decisions"]) {
			const empty = document.querySelector("#" + id + " [data-empty]");
			if (!empty || empty.getClientRects().length === 0) return false;
		}
		return true;
	})()`)
	if !emptyVisible {
		t.Error("expanded zero-count sections should show their empty states")
	}
}

// TestRenderPreservesScrollWhenRefreshingSections checks that refreshing with
// the same data keeps the scroll position for the lower homepage sections.
func TestRenderPreservesScrollWhenRefreshingSections(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	cases := []struct {
		width, height int64
		sections      []string
	}{
		{1280, 800, []string{"units", "decisions", "stats"}},
		{360, 800, []string{"units", "decisions", "stats"}},
		{600, 250, []string{"units", "decisions", "stats"}},
	}
	for _, tc := range cases {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(tc.width, tc.height)); err != nil {
			t.Fatalf("failed to set viewport %dx%d: %v", tc.width, tc.height, err)
		}
		renderSample(t, ctx, "walkthrough", "example/app")
		for _, id := range tc.sections {
			before := evalValue[float64](t, ctx, fmt.Sprintf(`(async () => {
				const el = document.getElementById(%s);
				if (!el) return -1;
				window.scrollTo(0, el.getBoundingClientRect().top + window.scrollY);
				await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
				return window.scrollY;
			})()`, jsLiteral(id)))
			if before < 0 {
				t.Fatalf("cannot find section %s", id)
			}
			renderSample(t, ctx, "walkthrough", "example/app")
			after := evalValue[float64](t, ctx, `(async () => {
				await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
				return window.scrollY;
			})()`)
			if math.Abs(after-before) > 1 {
				t.Errorf("viewport %dx%d section %s: scrollY changed from %v to %v after refresh", tc.width, tc.height, id, before, after)
			}
		}
	}
}

type selectionState struct {
	Selected       string `json:"selected"`
	SameContext    bool   `json:"sameContext"`
	SameBodies     bool   `json:"sameBodies"`
	SameFirstNodes bool   `json:"sameFirstNodes"`
}

// TestRenderPreservesSelectionWhenContentUnchanged checks that a section whose
// displayed content is unchanged keeps its elements and the user's selection.
func TestRenderPreservesSelectionWhenContentUnchanged(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	expandSection(t, ctx, "needs")
	before := evalValue[selectionState](t, ctx, `(() => {
		const el = document.querySelector('#needs .waiting-item .context');
		window.__waitingContext = el;
		const bodies = Array.from(document.querySelectorAll('main > section'))
			.map((section) => section.querySelector('[data-section-body]') || section);
		window.__bodies = bodies;
		window.__firstNodes = bodies.map((body) => body.firstElementChild);
		const range = document.createRange();
		range.setStart(el.firstChild, 0);
		range.setEnd(el.firstChild, 12);
		const selection = window.getSelection();
		selection.removeAllRanges();
		selection.addRange(range);
		return { selected: selection.toString() };
	})()`)
	if before.Selected == "" {
		t.Fatal("no text was selected")
	}

	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("failed to parse walkthrough sample: %v", err)
	}
	data["now"] = "2026-12-17T10:00:01+08:00"
	renderValue(t, ctx, data, "example/app")

	after := evalValue[selectionState](t, ctx, `(() => {
		const el = document.querySelector('#needs .waiting-item .context');
		const bodies = Array.from(document.querySelectorAll('main > section'))
			.map((section) => section.querySelector('[data-section-body]') || section);
		const firstNodes = bodies.map((body) => body.firstElementChild);
		return {
			selected: window.getSelection().toString(),
			sameContext: el === window.__waitingContext,
			sameBodies: bodies.every((body, index) => body === window.__bodies[index]),
			sameFirstNodes: firstNodes.every((node, index) => node === window.__firstNodes[index]),
		};
	})()`)
	if after.Selected != before.Selected {
		t.Errorf("selected text after refresh = %q, want %q", after.Selected, before.Selected)
	}
	if !after.SameContext {
		t.Error("#needs .waiting-item .context element was replaced when content did not change")
	}
	if !after.SameBodies {
		t.Error("section container was replaced when content did not change")
	}
	if !after.SameFirstNodes {
		t.Error("element in section was replaced when content did not change")
	}
}

// TestRenderPhaseTransitionLabelsAndKeys checks that phase labels include the
// destination, transitions sharing a source stay distinct in labels and chart
// keys, phase trends are sorted and grouped, and legacy phase data without the
// new fields still renders safely.
func TestRenderPhaseTransitionLabelsAndKeys(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	phase := func(kind, name, from, fromLabel, to, toLabel string, trend []any) map[string]any {
		entry := map[string]any{
			"kind": kind, "median_seconds": 600, "count": 2, "trend": trend,
		}
		for key, value := range map[string]string{
			"name": name, "from": from, "from_label": fromLabel, "to": to, "to_label": toLabel,
		} {
			if value != "" {
				entry[key] = value
			}
		}
		return entry
	}
	trendPoint := func(date string, seconds int) []any {
		return []any{map[string]any{"date": date, "median_seconds": seconds, "count": 1}}
	}
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats": []any{map[string]any{
			"project": "example/app",
			"phases": []any{
				phase("unit", "started..submitted", "started", "In progress", "submitted", "Submitted", trendPoint("2026-12-16", 600)),
				phase("unit", "started..returned", "started", "In progress", "returned", "Returned", trendPoint("2026-12-15", 300)),
				phase("unit", "", "approved", "Approved", "", "", trendPoint("2026-12-14", 120)),
				phase("unit", "", "approved", "Approved", "boarded", "Boarded", trendPoint("2026-12-13", 60)),
				phase("unit", "", "started", "In progress", "submitted", "", []any{}),
			},
			"returned":         map[string]any{"count": 0, "trend": []any{}},
			"ci":               map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":           map[string]any{"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0, "trend": []any{}},
			"reported_content": map[string]any{"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
		}},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "example/app")

	labels := attrTexts(t, ctx, "#stats .phase-compare-plot .bar-label")
	wantLabels := []string{
		"Unit (Approved)",
		"Unit (Approved → Boarded)",
		"Unit (In progress → submitted)",
		"Unit (In progress → Returned)",
		"Unit (In progress → Submitted)",
	}
	if !slices.Equal(labels, wantLabels) {
		t.Errorf("phase labels = %v, want %v", labels, wantLabels)
	}
	displayValues := attrTexts(t, ctx, "#stats .phase-compare-plot .bar-value")
	for i, got := range displayValues {
		if got != "median 10 minutes · 2 times" {
			t.Errorf("phase compare value %d = %q, want median 10 minutes · 2 times", i, got)
		}
	}
	groupTitles := attrTexts(t, ctx, "#stats .phase-compare-plot .chart-group-title")
	if !slices.Equal(groupTitles, []string{"Unit"}) {
		t.Errorf("phase compare group titles = %v, want [Unit]", groupTitles)
	}
	if got := countNodes(t, ctx, "#stats .phases .tile, #stats .phase.tile"); got != 0 {
		t.Errorf("old phase tile wall elements = %d, want 0", got)
	}

	keys := attrValues(t, ctx, "#stats .stats-cycle-time details.trend-details", "key")
	wantKeys := []string{
		"chart:example/app:phase-compare",
		"chart:example/app:phase:unit:approved:2",
		"chart:example/app:phase:unit:approved..boarded",
		"chart:example/app:phase:unit:started..submitted",
		"chart:example/app:phase:unit:started..returned",
		"chart:example/app:phase:unit:started..submitted:2",
		"chart:example/app:ci",
	}
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("phase trend keys = %v, want %v", keys, wantKeys)
	}
	seen := map[string]bool{}
	for _, key := range keys {
		if seen[key] {
			t.Errorf("duplicate phase trend key %q in %v", key, keys)
		}
		seen[key] = true
	}
	titles := attrTexts(t, ctx, "#stats .stats-cycle-time .stat-chart .chart-title")
	wantTitles := []string{
		"Phase duration",
		"Time for Unit (Approved)",
		"Time for Unit (Approved → Boarded)",
		"Time for Unit (In progress → submitted)",
		"Time for Unit (In progress → Returned)",
		"Time for Unit (In progress → Submitted)",
		"CI duration",
	}
	if !slices.Equal(titles, wantTitles) {
		t.Errorf("cycle time chart titles = %v, want %v", titles, wantTitles)
	}
	chartLabels := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('#stats .stats-cycle-time .chart-plot svg')).map((svg) => svg.getAttribute('aria-label') || '')`)
	for _, want := range []string{
		"Time for Unit (In progress → Submitted)",
		"Time for Unit (In progress → Returned)",
		"Time for Unit (Approved)",
		"Time for Unit (Approved → Boarded)",
		"Time for Unit (In progress → submitted)",
	} {
		found := false
		for _, label := range chartLabels {
			if strings.HasPrefix(label, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("chart labels %v have no chart starting with %q", chartLabels, want)
		}
	}
	if got := countNodes(t, ctx, `#stats .phase-trends-empty`); got != 0 {
		t.Errorf("unexpected all-empty phase trend note count = %d", got)
	}
	assertNoNullish(t, ctx)
}

// TestRenderStatsPhaseGroupingSort checks fixed kind grouping and median,
// count, name ordering for phase comparisons and phase trend charts.
func TestRenderStatsPhaseGroupingSort(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	phase := func(kind, name, label string, median, count int) map[string]any {
		return map[string]any{
			"kind": kind, "name": name, "from": name, "from_label": label,
			"median_seconds": median, "count": count, "trend": []any{},
		}
	}
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats": []any{map[string]any{
			"project": "example/app",
			"phases": []any{
				phase("unit", "a", "A", 600, 2),
				phase("unit", "b", "B", 900, 1),
				phase("unit", "c", "C", 900, 3),
				phase("unit", "d", "D", 600, 5),
				phase("unit", "e", "E", 900, 3),
				phase("work-item", "w", "W", 100, 1),
				phase("task", "t", "T", 1000, 4),
				phase("misc", "m", "M", 50, 1),
			},
		}},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "example/app")

	labels := attrTexts(t, ctx, "#stats .phase-compare-plot .bar-label")
	wantLabels := []string{
		"Unit (C)",
		"Unit (E)",
		"Unit (B)",
		"Unit (D)",
		"Unit (A)",
		"Work item (W)",
		"Task (T)",
		"misc (M)",
	}
	if !slices.Equal(labels, wantLabels) {
		t.Errorf("sorted phase labels = %v, want %v", labels, wantLabels)
	}
	groups := attrTexts(t, ctx, "#stats .phase-compare-plot .chart-group-title")
	if !slices.Equal(groups, []string{"Unit", "Work item", "Task", "misc"}) {
		t.Errorf("phase groups = %v, want Unit, Work item, Task, misc", groups)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:phase-compare"] .chart-current`); got != "Slowest: 16 minutes (Task (T))" {
		t.Errorf("slowest phase = %q, want Slowest: 16 minutes (Task (T))", got)
	}
	if got := queryText(t, ctx, `#stats .phase-trends-empty`); got != "No phase trends in the last 30 days" {
		t.Errorf("all-empty phase trend note = %q", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart[data-chart="phase"]`); got != 0 {
		t.Errorf("phase trend charts without data = %d, want 0", got)
	}
	rows := evalValue[[][]string](t, ctx, `(() => {
		const details = document.querySelector('#stats details[data-key="chart:example/app:phase-compare"]');
		return Array.from(details.querySelectorAll('tbody tr')).map((tr) =>
			Array.from(tr.children).map((td) => td.textContent));
	})()`)
	wantRows := [][]string{
		{"Unit (C)", "15 minutes", "900", "3"},
		{"Unit (E)", "15 minutes", "900", "3"},
		{"Unit (B)", "15 minutes", "900", "1"},
		{"Unit (D)", "10 minutes", "600", "5"},
		{"Unit (A)", "10 minutes", "600", "2"},
		{"Work item (W)", "1 minute", "100", "1"},
		{"Task (T)", "16 minutes", "1000", "4"},
		{"misc (M)", "under 1 minute", "50", "1"},
	}
	if !slices.EqualFunc(rows, wantRows, slices.Equal) {
		t.Errorf("phase compare table rows = %v, want %v", rows, wantRows)
	}
	assertNoNullish(t, ctx)
}

// TestRenderStatsTrends checks every statistics figure, chart series, tooltip
// data and accessible data table against the walkthrough sample.
func TestRenderStatsTrends(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	type point struct {
		Date    string `json:"date"`
		Value   string `json:"value"`
		Label   string `json:"label"`
		Tooltip string `json:"tooltip"`
		Exact   string `json:"exact"`
		Share   string `json:"share"`
	}
	type chart struct {
		Key       string     `json:"key"`
		Chart     string     `json:"chart"`
		Title     string     `json:"title"`
		Unit      string     `json:"unit"`
		Current   string     `json:"current"`
		Range     string     `json:"range"`
		PlotAria  string     `json:"plotAria"`
		SvgAria   string     `json:"svgAria"`
		EmptyText string     `json:"emptyText"`
		Max       string     `json:"max"`
		Points    []point    `json:"points"`
		Open      bool       `json:"open"`
		Summary   string     `json:"summary"`
		TableKey  string     `json:"tableKey"`
		Caption   string     `json:"caption"`
		Columns   []string   `json:"columns"`
		Rows      [][]string `json:"rows"`
	}
	charts := evalValue[[]chart](t, ctx, `Array.from(document.querySelectorAll('#stats article.stats[data-project="example/app"] .stat-chart')).map((fig) => {
		const plot = fig.querySelector('.chart-plot');
		const svg = plot ? plot.querySelector('svg') : null;
		const max = svg ? svg.querySelector('.trend-max-label') : null;
		const details = fig.querySelector('details.trend-details');
		return {
			key: fig.dataset.chartKey || '',
			chart: fig.dataset.chart || '',
			title: fig.querySelector('.chart-title')?.textContent || '',
			unit: fig.querySelector('.chart-unit')?.textContent || '',
			current: fig.querySelector('.chart-current')?.textContent || '',
			range: fig.querySelector('.chart-range')?.textContent || '',
			plotAria: plot ? (plot.getAttribute('aria-label') || '') : '',
			svgAria: svg ? (svg.getAttribute('aria-label') || '') : '',
			emptyText: plot ? Array.from(plot.querySelectorAll('.chart-empty')).map((n) => n.textContent).join(' | ') : '',
			max: max ? (max.textContent || '') : '',
			points: plot ? Array.from(plot.querySelectorAll('[data-point]')).map((p) => ({
				date: p.dataset.date || '',
				value: p.dataset.value || '',
				label: p.dataset.label || '',
				tooltip: p.dataset.tooltip || '',
				exact: p.dataset.exact || '',
				share: p.dataset.share || '',
			})) : [],
			open: Boolean(details && details.open),
			summary: details ? (details.querySelector(':scope > summary')?.textContent || '') : '',
			tableKey: details ? (details.dataset.key || '') : '',
			caption: details ? (details.querySelector('caption')?.textContent || '') : '',
			columns: details ? Array.from(details.querySelectorAll('thead th')).map((th) => th.textContent || '') : [],
			rows: details ? Array.from(details.querySelectorAll('tbody tr')).map((tr) =>
				Array.from(tr.children).map((td) => td.textContent || '')) : [],
		};
	})`)
	wantMeta := []struct {
		key     string
		chart   string
		title   string
		unit    string
		current string
	}{
		{"chart:example/app:phase-compare", "phase-compare", "Phase duration", "Median time per transition", "Slowest: 2 hours (Task (In progress → Completed))"},
		{"chart:example/app:phase:unit:started..submitted", "phase", "Time for Unit (In progress → Submitted)", "Median duration", "Latest: 1 hour (2026-12-16)"},
		{"chart:example/app:phase:unit:submitted..approved", "phase", "Time for Unit (Submitted → Approved)", "Median duration", "Latest: 30 minutes (2026-12-16)"},
		{"chart:example/app:phase:unit:submitted..returned", "phase", "Time for Unit (Submitted → Returned)", "Median duration", "Latest: None"},
		{"chart:example/app:phase:work-item:started..completed", "phase", "Time for Work item (In progress → Completed)", "Median duration", "Latest: None"},
		{"chart:example/app:phase:task:started..completed", "phase", "Time for Task (In progress → Completed)", "Median duration", "Latest: 2 hours (2026-12-16)"},
		{"chart:example/app:ci", "ci", "CI duration", "Median duration", "Latest: 9 minutes (2026-12-16)"},
		{"chart:example/app:outcomes:units_landed", "outcomes", "Units landed", "Count per day", "Latest: 0 (2026-12-17)"},
		{"chart:example/app:outcomes:units_completed", "outcomes", "Units completed", "Count per day", "Latest: 0 (2026-12-17)"},
		{"chart:example/app:outcomes:work_items_completed", "outcomes", "Work items completed", "Count per day", "Latest: 0 (2026-12-17)"},
		{"chart:example/app:outcomes:tasks_completed", "outcomes", "Tasks completed", "Count per day", "Latest: 0 (2026-12-17)"},
		{"chart:example/app:returned", "returned", "Returns", "Returns per day", "Latest: 0 (2026-12-17)"},
		{"chart:example/app:tokens", "tokens", "Token usage by day", "Tokens", "Latest: 10K tokens (exact 10,000)"},
		{"chart:example/app:token-classes", "token-classes", "Token usage by class", "Tokens", "Total: 120K tokens (exact 120,000)"},
	}
	if len(charts) != len(wantMeta) {
		t.Fatalf("statistics has %d charts, want %d", len(charts), len(wantMeta))
	}
	for i, want := range wantMeta {
		got := charts[i]
		if got.Key != want.key || got.Chart != want.chart || got.Title != want.title ||
			got.Unit != want.unit || got.Current != want.current {
			t.Errorf("chart %d meta = (%q, %q, %q, %q, %q), want (%q, %q, %q, %q, %q)",
				i, got.Key, got.Chart, got.Title, got.Unit, got.Current,
				want.key, want.chart, want.title, want.unit, want.current)
		}
		if got.Range != "Date range: 2026-11-18 to 2026-12-17" {
			t.Errorf("chart %d range = %q, want walkthrough date range", i, got.Range)
		}
		for _, wantPart := range []string{want.title, want.unit, "Date range: 2026-11-18 to 2026-12-17", want.current} {
			if !strings.Contains(got.PlotAria, wantPart) {
				t.Errorf("chart %d plot aria = %q, should contain %q", i, got.PlotAria, wantPart)
			}
		}
		if got.Summary != "Data table" || got.Open || got.TableKey != got.Key || got.Caption != want.title {
			t.Errorf("chart %d data table = summary %q open %v key %q caption %q", i, got.Summary, got.Open, got.TableKey, got.Caption)
		}
		if len(got.Columns) == 0 || len(got.Rows) == 0 && i != 3 && i != 4 {
			t.Errorf("chart %d data table columns=%v rows=%d", i, got.Columns, len(got.Rows))
		}
	}
	byKey := func(key string) chart {
		t.Helper()
		for _, c := range charts {
			if c.Key == key {
				return c
			}
		}
		t.Fatalf("chart %s not found", key)
		return chart{}
	}

	compare := byKey("chart:example/app:phase-compare")
	if len(compare.Points) != 5 {
		t.Errorf("phase compare rows = %d, want 5", len(compare.Points))
	}
	for i, want := range []point{
		{Value: "3600", Label: "Unit (In progress → Submitted)", Tooltip: "Unit (In progress → Submitted): median 1 hour · 12 times"},
		{Value: "1800", Label: "Unit (Submitted → Approved)", Tooltip: "Unit (Submitted → Approved): median 30 minutes · 8 times"},
		{Value: "1200", Label: "Unit (Submitted → Returned)", Tooltip: "Unit (Submitted → Returned): median 20 minutes · 4 times"},
		{Value: "900", Label: "Work item (In progress → Completed)", Tooltip: "Work item (In progress → Completed): median 15 minutes · 6 times"},
		{Value: "7200", Label: "Task (In progress → Completed)", Tooltip: "Task (In progress → Completed): median 2 hours · 5 times"},
	} {
		got := compare.Points[i]
		if got.Value != want.Value || got.Label != want.Label || got.Tooltip != want.Tooltip {
			t.Errorf("phase compare row %d = %+v, want %+v", i, got, want)
		}
	}
	if !slices.Equal(compare.Columns, []string{"Phase", "Median", "Median (seconds)", "Count"}) {
		t.Errorf("phase compare columns = %v", compare.Columns)
	}
	wantCompareRows := [][]string{
		{"Unit (In progress → Submitted)", "1 hour", "3600", "12"},
		{"Unit (Submitted → Approved)", "30 minutes", "1800", "8"},
		{"Unit (Submitted → Returned)", "20 minutes", "1200", "4"},
		{"Work item (In progress → Completed)", "15 minutes", "900", "6"},
		{"Task (In progress → Completed)", "2 hours", "7200", "5"},
	}
	if !slices.EqualFunc(compare.Rows, wantCompareRows, slices.Equal) {
		t.Errorf("phase compare rows = %v, want %v", compare.Rows, wantCompareRows)
	}

	phaseOne := byKey("chart:example/app:phase:unit:started..submitted")
	if len(phaseOne.Points) != 2 ||
		phaseOne.Points[0].Date != "2026-12-15" || phaseOne.Points[0].Value != "3300" ||
		phaseOne.Points[0].Tooltip != "2026-12-15: 55 minutes, 2 times" ||
		phaseOne.Points[1].Date != "2026-12-16" || phaseOne.Points[1].Value != "3600" ||
		phaseOne.Points[1].Label != "1 hour" || phaseOne.Points[1].Tooltip != "2026-12-16: 1 hour, 2 times" {
		t.Errorf("phase trend one points = %+v", phaseOne.Points)
	}
	if phaseOne.Max != "1 hour" || !strings.Contains(phaseOne.SvgAria, "latest value 1 hour") {
		t.Errorf("phase trend one max/aria = %q / %q", phaseOne.Max, phaseOne.SvgAria)
	}
	wantPhaseRows := [][]string{{"2026-12-15", "55 minutes", "3300", "2"}, {"2026-12-16", "1 hour", "3600", "2"}}
	if !slices.EqualFunc(phaseOne.Rows, wantPhaseRows, slices.Equal) {
		t.Errorf("phase trend one rows = %v, want %v", phaseOne.Rows, wantPhaseRows)
	}
	for _, key := range []string{
		"chart:example/app:phase:unit:submitted..returned",
		"chart:example/app:phase:work-item:started..completed",
	} {
		empty := byKey(key)
		if len(empty.Points) != 0 || empty.EmptyText != "No daily data for this phase" ||
			!strings.Contains(empty.PlotAria, "No daily data for this phase") || len(empty.Rows) != 0 {
			t.Errorf("empty phase chart %s = %+v", key, empty)
		}
	}
	phaseTwo := byKey("chart:example/app:phase:unit:submitted..approved")
	if len(phaseTwo.Points) != 1 || phaseTwo.Points[0].Value != "1800" ||
		phaseTwo.Points[0].Tooltip != "2026-12-16: 30 minutes, 1 time" ||
		phaseTwo.Points[0].Label != "30 minutes" || phaseTwo.Max != "30 minutes" {
		t.Errorf("phase trend two = %+v", phaseTwo)
	}

	ci := byKey("chart:example/app:ci")
	if len(ci.Points) != 2 || ci.Points[0].Date != "2026-12-15" || ci.Points[0].Value != "600" ||
		ci.Points[0].Tooltip != "2026-12-15: 10 minutes, 3 runs" ||
		ci.Points[1].Value != "550" || ci.Points[1].Tooltip != "2026-12-16: 9 minutes, 4 runs" ||
		ci.Max != "10 minutes" || !strings.Contains(ci.SvgAria, "latest value 9 minutes") {
		t.Errorf("CI chart = %+v", ci)
	}
	if !slices.Equal(ci.Columns, []string{"Date", "Median", "Median (seconds)", "Runs"}) {
		t.Errorf("CI columns = %v", ci.Columns)
	}
	wantCIRows := [][]string{{"2026-12-15", "10 minutes", "600", "3"}, {"2026-12-16", "9 minutes", "550", "4"}}
	if !slices.EqualFunc(ci.Rows, wantCIRows, slices.Equal) {
		t.Errorf("CI rows = %v, want %v", ci.Rows, wantCIRows)
	}

	outcomeValues := map[string]map[string]string{
		"units_landed":         {"2026-12-10": "2", "2026-12-15": "1"},
		"units_completed":      {"2026-12-12": "1"},
		"work_items_completed": {"2026-12-10": "4", "2026-12-12": "2"},
		"tasks_completed":      {"2026-12-15": "1", "2026-12-16": "1"},
	}
	outcomeMax := map[string]string{
		"units_landed": "2", "units_completed": "1", "work_items_completed": "4", "tasks_completed": "1",
	}
	for field, nonzero := range outcomeValues {
		got := byKey("chart:example/app:outcomes:" + field)
		if len(got.Rows) != 30 || len(got.Points) != 30 {
			t.Errorf("outcomes %s points/rows = %d/%d, want 30/30", field, len(got.Points), len(got.Rows))
		}
		if !slices.Equal(got.Columns, []string{"Date", "Count"}) {
			t.Errorf("outcomes %s columns = %v", field, got.Columns)
		}
		if got.Max != outcomeMax[field] {
			t.Errorf("outcomes %s max = %q, want %q", field, got.Max, outcomeMax[field])
		}
		byDate := map[string]string{}
		for _, p := range got.Points {
			byDate[p.Date] = p.Value
		}
		for date, value := range nonzero {
			if byDate[date] != value {
				t.Errorf("outcomes %s on %s = %q, want %q", field, date, byDate[date], value)
			}
		}
		if len(got.Rows) == 30 && (got.Rows[29][0] != "2026-12-17" || got.Rows[29][1] != "0") {
			t.Errorf("outcomes %s last row = %v, want 2026-12-17 0", field, got.Rows[29])
		}
	}

	returned := byKey("chart:example/app:returned")
	if len(returned.Points) != 30 || len(returned.Rows) != 30 || returned.Max != "2" {
		t.Errorf("returns chart points/rows/max = %d/%d/%q", len(returned.Points), len(returned.Rows), returned.Max)
	}
	if !slices.Equal(returned.Columns, []string{"Date", "Returns"}) {
		t.Errorf("returns columns = %v", returned.Columns)
	}
	returnedByDate := map[string]string{}
	for _, p := range returned.Points {
		returnedByDate[p.Date] = p.Value
	}
	if returnedByDate["2026-12-10"] != "2" || returnedByDate["2026-12-16"] != "1" || returnedByDate["2026-12-17"] != "0" {
		t.Errorf("returns values = %v", returnedByDate)
	}

	tokens := byKey("chart:example/app:tokens")
	if len(tokens.Points) != 30 || len(tokens.Rows) != 30 || tokens.Max != "60K" {
		t.Errorf("tokens chart points/rows/max = %d/%d/%q", len(tokens.Points), len(tokens.Rows), tokens.Max)
	}
	if !slices.Equal(tokens.Columns, []string{"Date", "Total", "Input", "Output", "Cache read", "Cache creation"}) {
		t.Errorf("tokens columns = %v", tokens.Columns)
	}
	lastToken := tokens.Points[len(tokens.Points)-1]
	if lastToken.Date != "2026-12-17" || lastToken.Value != "10000" || lastToken.Label != "10K" ||
		lastToken.Tooltip != "2026-12-17: 10,000 tokens (Input 5,000, Output 2,000, Cache read 3,000, Cache creation 0)" {
		t.Errorf("last token point = %+v", lastToken)
	}
	wantTokenRows := [][]string{
		{"2026-12-15", "50,000", "25,000", "8,000", "12,000", "5,000"},
		{"2026-12-16", "60,000", "30,000", "10,000", "15,000", "5,000"},
		{"2026-12-17", "10,000", "5,000", "2,000", "3,000", "0"},
	}
	if !slices.EqualFunc(tokens.Rows[27:], wantTokenRows, slices.Equal) {
		t.Errorf("token rows tail = %v, want %v", tokens.Rows[27:], wantTokenRows)
	}

	classes := byKey("chart:example/app:token-classes")
	if !slices.Equal(classes.Columns, []string{"Class", "Tokens", "Share"}) {
		t.Errorf("token class columns = %v", classes.Columns)
	}
	wantClassRows := [][]string{
		{"Input", "60,000", "50.0%"},
		{"Cache read", "30,000", "25.0%"},
		{"Output", "20,000", "16.7%"},
		{"Cache creation", "10,000", "8.3%"},
	}
	if !slices.EqualFunc(classes.Rows, wantClassRows, slices.Equal) {
		t.Errorf("token class rows = %v, want %v", classes.Rows, wantClassRows)
	}
	if len(classes.Points) != 4 {
		t.Fatalf("token class bars = %d, want 4", len(classes.Points))
	}
	for i, want := range []point{
		{Value: "60000", Label: "Input", Tooltip: "Input: 60K (Exact: 60,000, 50.0%)", Exact: "60,000", Share: "50.0%"},
		{Value: "30000", Label: "Cache read", Tooltip: "Cache read: 30K (Exact: 30,000, 25.0%)", Exact: "30,000", Share: "25.0%"},
		{Value: "20000", Label: "Output", Tooltip: "Output: 20K (Exact: 20,000, 16.7%)", Exact: "20,000", Share: "16.7%"},
		{Value: "10000", Label: "Cache creation", Tooltip: "Cache creation: 10K (Exact: 10,000, 8.3%)", Exact: "10,000", Share: "8.3%"},
	} {
		got := classes.Points[i]
		if got.Value != want.Value || got.Label != want.Label || got.Tooltip != want.Tooltip ||
			got.Exact != want.Exact || got.Share != want.Share {
			t.Errorf("token class bar %d = %+v, want %+v", i, got, want)
		}
	}

	groups := evalValue[struct {
		Cycle  []string `json:"cycle"`
		Flow   []string `json:"flow"`
		Tokens []string `json:"tokens"`
	}](t, ctx, `({
		cycle: Array.from(document.querySelectorAll('#stats .stats-cycle-time .chart-title')).map((n) => n.textContent),
		flow: Array.from(document.querySelectorAll('#stats .stats-flow-quality > .stat-chart .chart-title')).map((n) => n.textContent),
		tokens: Array.from(document.querySelectorAll('#stats .stats-tokens .chart-title')).map((n) => n.textContent),
	})`)
	if len(groups.Cycle) != 7 || len(groups.Flow) != 5 || len(groups.Tokens) != 2 {
		t.Errorf("chart group counts = cycle %d, flow %d, tokens %d, want 7, 5, 2", len(groups.Cycle), len(groups.Flow), len(groups.Tokens))
	}
	if got := countNodes(t, ctx, `#stats .reported-content .stat-chart, #stats .reported-content svg, #stats .reported-content canvas`); got != 0 {
		t.Errorf("reported content charts/svgs/canvas = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

type statPoint struct {
	Date    string `json:"date"`
	Value   string `json:"value"`
	Label   string `json:"label"`
	Tooltip string `json:"tooltip"`
	Exact   string `json:"exact"`
	Share   string `json:"share"`
}

// TestRenderStatsKeyNumbers checks the derived key numbers, missing-object
// fallbacks and zero formatting.
func TestRenderStatsKeyNumbers(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	type card struct {
		Label string `json:"label"`
		Value string `json:"value"`
		Meta  string `json:"meta"`
	}
	readCards := func(project string) map[string]card {
		t.Helper()
		return evalValue[map[string]card](t, ctx, fmt.Sprintf(`(() => {
			const article = document.querySelector('#stats article.stats[data-project=%s]');
			const result = {};
			for (const node of article.querySelectorAll('.tile.key-card')) {
				result[node.dataset.card || ''] = {
					label: node.querySelector('.stat-label')?.textContent || '',
					value: node.querySelector('.stat-value')?.textContent || '',
					meta: node.querySelector('.stat-meta')?.textContent || '',
				};
			}
			return result;
		})()`, jsLiteral(project)))
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	cards := readCards("example/app")
	for name, want := range map[string][3]string{
		"returns":        {"Returns", "3 times", "Last 30 days"},
		"ci-duration":    {"CI duration", "median 10 minutes", "20 runs"},
		"tokens":         {"Token usage", "120K tokens", "Exact: 120,000 tokens"},
		"units-finished": {"Units finished", "4", "3 landed · 1 completed"},
	} {
		got := cards[name]
		if got.Label != want[0] || got.Value != want[1] || got.Meta != want[2] {
			t.Errorf("key card %s = %+v, want %v", name, got, want)
		}
	}

	entry := func(project string, fields map[string]any) map[string]any {
		base := map[string]any{"project": project}
		for key, value := range fields {
			base[key] = value
		}
		return base
	}
	zeroData := map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{"zero/app"},
		"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{}, "finished": []any{}, "decisions": []any{}, "sessions": []any{},
		"stats": []any{entry("zero/app", map[string]any{
			"returned": map[string]any{"count": 0, "trend": []any{}},
			"ci":       map[string]any{"median_seconds": 60, "count": 1, "trend": []any{map[string]any{"date": "2026-12-16", "median_seconds": 60, "count": 1}}},
			"tokens":   map[string]any{"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0, "trend": []any{}},
			"outcomes": map[string]any{"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0, "trend": []any{}},
		})},
	}
	renderValue(t, ctx, zeroData, "zero/app")
	cards = readCards("zero/app")
	for name, want := range map[string][3]string{
		"returns":        {"Returns", "0 times", "Last 30 days"},
		"ci-duration":    {"CI duration", "median 1 minute", "1 run"},
		"tokens":         {"Token usage", "0 tokens", "Exact: 0 tokens"},
		"units-finished": {"Units finished", "0", "0 landed · 0 completed"},
	} {
		got := cards[name]
		if got.Label != want[0] || got.Value != want[1] || got.Meta != want[2] {
			t.Errorf("zero key card %s = %+v, want %v", name, got, want)
		}
	}

	for _, tc := range []struct {
		name  string
		entry map[string]any
	}{
		{"missing", entry("old/app", map[string]any{"phases": []any{}})},
		{"malformed", entry("old/app", map[string]any{
			"returned": map[string]any{"count": "bad", "trend": []any{}},
			"ci":       map[string]any{"median_seconds": "bad", "count": 5, "trend": []any{}},
			"tokens":   map[string]any{"sum": "bad", "trend": []any{}},
			"outcomes": map[string]any{"units_landed": 1, "units_completed": nil, "trend": []any{}},
		})},
	} {
		data := map[string]any{
			"now": "2026-12-17T10:00:00+08:00", "projects": []any{"old/app"},
			"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
			"anomalies": []any{}, "finished": []any{}, "decisions": []any{}, "sessions": []any{},
			"stats": []any{tc.entry},
		}
		renderValue(t, ctx, data, "old/app")
		cards = readCards("old/app")
		for _, name := range []string{"ci-duration", "tokens", "units-finished"} {
			if got := cards[name]; got.Value != "Unavailable" || got.Meta != "Unavailable" {
				t.Errorf("%s key card %s = %+v, want Unavailable", tc.name, name, got)
			}
		}
		if got := cards["returns"]; got.Value != "Unavailable" || got.Meta != "Last 30 days" {
			t.Errorf("%s returns card = %+v, want Unavailable with Last 30 days", tc.name, got)
		}
	}
	assertNoNullish(t, ctx)
}

// TestRenderReportedContent checks that the Statistics section shows the four
// reported-content figures with their labels, no chart, zero values, missing
// fallback, and values that update and stay with their project.
func TestRenderReportedContent(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	assertGroup := func(project string, labels, values []string, context string) {
		t.Helper()
		prefix := fmt.Sprintf(`#stats [data-project=%s] .reported-content`, jsLiteral(project))
		if got := queryText(t, ctx, prefix+" h4"); got != "Reported content" {
			t.Errorf("%s heading = %q, want Reported content", context, got)
		}
		if got := attrTexts(t, ctx, prefix+" dt"); !slices.Equal(got, labels) {
			t.Errorf("%s labels = %v, want %v", context, got, labels)
		}
		fields := []string{"required", "missing", "mismatched", "corrected"}
		var got []string
		for _, field := range fields {
			got = append(got, queryText(t, ctx, fmt.Sprintf("%s dd[data-field=%s]", prefix, jsLiteral(field))))
		}
		if !slices.Equal(got, values) {
			t.Errorf("%s values = %v, want %v", context, got, values)
		}
		for _, selector := range []string{" .chart", " .stat-chart", " svg", " canvas"} {
			if n := countNodes(t, ctx, prefix+selector); n != 0 {
				t.Errorf("%s has %d %s, want 0", context, n, strings.TrimSpace(selector))
			}
		}
		if inFlow := evalValue[bool](t, ctx, fmt.Sprintf(
			`Boolean(document.querySelector(%s)?.closest('.stats-flow-quality'))`, jsLiteral(prefix),
		)); !inFlow {
			t.Errorf("%s is not inside Flow and quality", context)
		}
	}
	labels := []string{"Required", "Missing", "Mismatched", "Corrected"}

	renderSample(t, ctx, "walkthrough", "example/app")
	assertGroup("example/app", labels, []string{"40", "3", "1", "5"}, "walkthrough")

	statsEntry := func(project string, required, missing, mismatched, corrected int) map[string]any {
		return map[string]any{
			"project":  project,
			"phases":   []any{},
			"returned": map[string]any{"count": 0, "trend": []any{}},
			"ci":       map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":   map[string]any{"sum": 0, "trend": []any{}},
			"reported_content": map[string]any{
				"required": required, "missing": missing, "mismatched": mismatched, "corrected": corrected,
			},
		}
	}
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"z/proj", "a/proj"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats":     []any{statsEntry("z/proj", 0, 0, 0, 0), statsEntry("a/proj", 7, 2, 0, 1)},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}

	renderValue(t, ctx, data, "")
	assertGroup("z/proj", labels, []string{"0", "0", "0", "0"}, "zero values")
	assertGroup("a/proj", labels, []string{"7", "2", "0", "1"}, "second project")

	data["stats"] = []any{statsEntry("z/proj", 8, 1, 2, 3), statsEntry("a/proj", 7, 2, 0, 1)}
	renderValue(t, ctx, data, "")
	assertGroup("z/proj", labels, []string{"8", "1", "2", "3"}, "refreshed project")

	data["stats"] = []any{statsEntry("a/proj", 9, 0, 1, 2)}
	renderValue(t, ctx, data, "a/proj")
	if got := attrValues(t, ctx, "#stats [data-project]", "project"); !slices.Equal(got, []string{"a/proj"}) {
		t.Errorf("stats projects after switch = %v, want [a/proj]", got)
	}
	assertGroup("a/proj", labels, []string{"9", "0", "1", "2"}, "switched project")

	missing := statsEntry("a/proj", 0, 0, 0, 0)
	delete(missing, "reported_content")
	data["stats"] = []any{missing}
	renderValue(t, ctx, data, "a/proj")
	assertGroup("a/proj", labels, []string{"Unavailable", "Unavailable", "Unavailable", "Unavailable"}, "missing object")
	assertNoNullish(t, ctx)
}

// TestRenderTokenUsageCategories checks the compact and exact token totals,
// the daily token totals, the four ranked token classes, shares, ties, zero
// totals, missing tokens and refresh updates.
func TestRenderTokenUsageCategories(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	type tokenState struct {
		CardValue        string      `json:"cardValue"`
		CardMeta         string      `json:"cardMeta"`
		DailyCurrent     string      `json:"dailyCurrent"`
		DailyColumns     []string    `json:"dailyColumns"`
		DailyRows        [][]string  `json:"dailyRows"`
		ClassCurrent     string      `json:"classCurrent"`
		ClassRows        [][]string  `json:"classRows"`
		Bars             []statPoint `json:"bars"`
		DailyEmpty       string      `json:"dailyEmpty"`
		ClassEmpty       string      `json:"classEmpty"`
		DailyHasBaseline bool        `json:"dailyHasBaseline"`
	}
	readState := func(project string) tokenState {
		t.Helper()
		return evalValue[tokenState](t, ctx, fmt.Sprintf(`(() => {
			const article = document.querySelector('#stats article.stats[data-project=%s]');
			if (!article) return {};
			const card = article.querySelector('.key-card[data-card="tokens"]');
			const daily = article.querySelector('.stat-chart[data-chart-key=%s]');
			const classes = article.querySelector('.stat-chart[data-chart-key=%s]');
			const dailyDetails = daily ? daily.querySelector('details.trend-details') : null;
			const classDetails = classes ? classes.querySelector('details.trend-details') : null;
			const svg = daily ? daily.querySelector('svg') : null;
			return {
				cardValue: card ? (card.querySelector('.stat-value')?.textContent || '') : '',
				cardMeta: card ? (card.querySelector('.stat-meta')?.textContent || '') : '',
				dailyCurrent: daily ? (daily.querySelector('.chart-current')?.textContent || '') : '',
				dailyColumns: dailyDetails ? Array.from(dailyDetails.querySelectorAll('thead th')).map((n) => n.textContent || '') : [],
				dailyRows: dailyDetails ? Array.from(dailyDetails.querySelectorAll('tbody tr')).map((tr) =>
					Array.from(tr.children).map((td) => td.textContent || '')) : [],
				classCurrent: classes ? (classes.querySelector('.chart-current')?.textContent || '') : '',
				classRows: classDetails ? Array.from(classDetails.querySelectorAll('tbody tr')).map((tr) =>
					Array.from(tr.children).map((td) => td.textContent || '')) : [],
				bars: classes ? Array.from(classes.querySelectorAll('.bar-row')).map((row) => ({
					date: '',
					value: row.dataset.value || '',
					label: row.querySelector('.bar-label')?.textContent || '',
					tooltip: row.dataset.tooltip || '',
					exact: row.dataset.exact || '',
					share: row.dataset.share || '',
				})) : [],
				dailyEmpty: daily ? Array.from(daily.querySelectorAll('.chart-empty')).map((n) => n.textContent).join(' | ') : '',
				classEmpty: classes ? Array.from(classes.querySelectorAll('.chart-empty')).map((n) => n.textContent).join(' | ') : '',
				dailyHasBaseline: Boolean(svg && svg.querySelector('.chart-baseline')),
			};
		})()`, jsLiteral(project), jsLiteral("chart:"+project+":tokens"), jsLiteral("chart:"+project+":token-classes")))
	}

	renderSample(t, ctx, "walkthrough", "example/app")
	walk := readState("example/app")
	if walk.CardValue != "120K tokens" || walk.CardMeta != "Exact: 120,000 tokens" {
		t.Errorf("walkthrough token card = %q / %q", walk.CardValue, walk.CardMeta)
	}
	if walk.DailyCurrent != "Latest: 10K tokens (exact 10,000)" {
		t.Errorf("walkthrough token daily current = %q", walk.DailyCurrent)
	}
	if !slices.Equal(walk.DailyColumns, []string{"Date", "Total", "Input", "Output", "Cache read", "Cache creation"}) {
		t.Errorf("walkthrough token daily columns = %v", walk.DailyColumns)
	}
	if len(walk.DailyRows) != 30 || !slices.Equal(walk.DailyRows[29], []string{"2026-12-17", "10,000", "5,000", "2,000", "3,000", "0"}) {
		t.Errorf("walkthrough token daily rows = %d last %v", len(walk.DailyRows), walk.DailyRows[len(walk.DailyRows)-1])
	}
	if walk.ClassCurrent != "Total: 120K tokens (exact 120,000)" {
		t.Errorf("walkthrough token class current = %q", walk.ClassCurrent)
	}
	wantClassRows := [][]string{
		{"Input", "60,000", "50.0%"},
		{"Cache read", "30,000", "25.0%"},
		{"Output", "20,000", "16.7%"},
		{"Cache creation", "10,000", "8.3%"},
	}
	if !slices.EqualFunc(walk.ClassRows, wantClassRows, slices.Equal) {
		t.Errorf("walkthrough token class rows = %v, want %v", walk.ClassRows, wantClassRows)
	}
	if len(walk.Bars) != 4 || walk.Bars[0].Label != "Input" || walk.Bars[0].Exact != "60,000" || walk.Bars[0].Share != "50.0%" {
		t.Errorf("walkthrough token class bars = %+v", walk.Bars)
	}

	tokenStatsData := func(project string, sum, input, output, cacheRead, cacheCreation int64, trend []any) map[string]any {
		return map[string]any{
			"project":          project,
			"phases":           []any{},
			"returned":         map[string]any{"count": 0, "trend": []any{}},
			"ci":               map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":           map[string]any{"sum": sum, "input": input, "output": output, "cache_read": cacheRead, "cache_creation": cacheCreation, "trend": trend},
			"reported_content": map[string]any{"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
		}
	}
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"z/proj", "a/proj"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats": []any{
			tokenStatsData("z/proj", 0, 0, 0, 0, 0, []any{}),
			tokenStatsData("a/proj", 100, 10, 20, 30, 40, []any{map[string]any{
				"date": "2026-12-16", "sum": 100, "input": 10, "output": 20, "cache_read": 30, "cache_creation": 40,
			}}),
		},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "")
	zero := readState("z/proj")
	if zero.CardValue != "0 tokens" || zero.CardMeta != "Exact: 0 tokens" {
		t.Errorf("zero token card = %q / %q, want 0 tokens exact", zero.CardValue, zero.CardMeta)
	}
	if zero.DailyCurrent != "Latest: None" || zero.DailyEmpty != "No attributed tokens in the last 30 days" || !zero.DailyHasBaseline {
		t.Errorf("zero token daily = %+v", zero)
	}
	if zero.ClassCurrent != "Total: 0 tokens (exact 0)" || len(zero.Bars) != 0 ||
		zero.ClassEmpty != "No attributed tokens in the last 30 days" {
		t.Errorf("zero token classes = %+v", zero)
	}
	if !slices.EqualFunc(zero.ClassRows, [][]string{
		{"Input", "0", "None"}, {"Output", "0", "None"}, {"Cache read", "0", "None"}, {"Cache creation", "0", "None"},
	}, slices.Equal) {
		t.Errorf("zero token class rows = %v", zero.ClassRows)
	}
	second := readState("a/proj")
	if second.CardValue != "100 tokens" || second.CardMeta != "Exact: 100 tokens" ||
		second.DailyCurrent != "Latest: 100 tokens (exact 100)" ||
		second.ClassCurrent != "Total: 100 tokens (exact 100)" {
		t.Errorf("second token project = %+v", second)
	}
	if !slices.EqualFunc(second.ClassRows, [][]string{
		{"Cache creation", "40", "40.0%"},
		{"Cache read", "30", "30.0%"},
		{"Output", "20", "20.0%"},
		{"Input", "10", "10.0%"},
	}, slices.Equal) {
		t.Errorf("second token class rows = %v", second.ClassRows)
	}

	tieData := map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{"tie/app"},
		"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{}, "finished": []any{}, "decisions": []any{}, "sessions": []any{},
		"stats": []any{tokenStatsData("tie/app", 20, 10, 5, 5, 0, []any{})},
	}
	renderValue(t, ctx, tieData, "tie/app")
	tie := readState("tie/app")
	if !slices.EqualFunc(tie.ClassRows, [][]string{
		{"Input", "10", "50.0%"},
		{"Output", "5", "25.0%"},
		{"Cache read", "5", "25.0%"},
		{"Cache creation", "0", "0.0%"},
	}, slices.Equal) {
		t.Errorf("tie token class rows = %v", tie.ClassRows)
	}
	if len(tie.Bars) != 4 || tie.Bars[1].Label != "Output" || tie.Bars[2].Label != "Cache read" {
		t.Errorf("tie token bars order = %+v", tie.Bars)
	}

	data["stats"] = []any{
		tokenStatsData("z/proj", 7, 1, 2, 3, 1, []any{map[string]any{"date": "2026-12-17", "sum": 7, "input": 1, "output": 2, "cache_read": 3, "cache_creation": 1}}),
		tokenStatsData("a/proj", 250, 100, 50, 60, 40, []any{map[string]any{"date": "2026-12-16", "sum": 250, "input": 100, "output": 50, "cache_read": 60, "cache_creation": 40}}),
	}
	renderValue(t, ctx, data, "")
	refreshed := readState("z/proj")
	if refreshed.CardValue != "7 tokens" || refreshed.ClassCurrent != "Total: 7 tokens (exact 7)" ||
		refreshed.DailyRows[0][1] != "7" {
		t.Errorf("refreshed token project = %+v", refreshed)
	}
	second = readState("a/proj")
	if second.CardValue != "250 tokens" || second.DailyCurrent != "Latest: 250 tokens (exact 250)" {
		t.Errorf("refreshed second token project = %+v", second)
	}

	data["stats"] = []any{tokenStatsData("a/proj", 5, 5, 0, 0, 0, []any{})}
	renderValue(t, ctx, data, "a/proj")
	if got := attrValues(t, ctx, "#stats [data-project]", "project"); !slices.Equal(got, []string{"a/proj"}) {
		t.Errorf("token projects after switch = %v, want [a/proj]", got)
	}
	switched := readState("a/proj")
	if switched.CardValue != "5 tokens" || switched.ClassRows[0][0] != "Input" || switched.Bars[0].Share != "100.0%" {
		t.Errorf("switched token project = %+v", switched)
	}

	missingTokens := map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{"none/app"},
		"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{}, "finished": []any{}, "decisions": []any{}, "sessions": []any{},
		"stats": []any{map[string]any{"project": "none/app", "phases": []any{}}},
	}
	renderValue(t, ctx, missingTokens, "none/app")
	missing := readState("none/app")
	if missing.CardValue != "Unavailable" || missing.CardMeta != "Unavailable" ||
		missing.DailyCurrent != "Unavailable" || missing.ClassCurrent != "Unavailable" {
		t.Errorf("missing token state = %+v", missing)
	}
	assertNoNullish(t, ctx)
}

// TestRenderContentIncorrectAnomaly checks that content-incorrect anomalies
// show a readable label instead of the raw kind name.
func TestRenderContentIncorrectAnomaly(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting":  []any{},
		"active":   map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{map[string]any{
			"project":    "example/app",
			"id":         9,
			"kind":       "content-incorrect",
			"item":       nil,
			"text":       "submission 20 is missing reason",
			"since":      "2026-12-17T09:00:00+08:00",
			"recipients": []any{"architect"},
		}},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "example/app")
	label := queryText(t, ctx, `#anomalies .anomaly[data-id="9"] .kind-tag`)
	if label != "Anomaly: reported content incorrect" {
		t.Errorf("content-incorrect label = %q, want Anomaly: reported content incorrect", label)
	}
	assertNotContains(t, label, "content-incorrect", "content-incorrect anomaly")
}

// TestRenderOverLimitAnomaly checks that over-limit anomalies show a readable
// label instead of the raw kind name.
func TestRenderOverLimitAnomaly(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting":  []any{},
		"active":   map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{map[string]any{
			"project":    "example/app",
			"id":         9,
			"kind":       "over-limit",
			"item":       15,
			"text":       "Unit 15 (example/app#44 Export to CSV): plan has 10 work items; limit 7 (dispatched, event 312)",
			"since":      "2026-12-17T09:00:00+08:00",
			"recipients": []any{"owner"},
		}},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "example/app")
	label := queryText(t, ctx, `#anomalies .anomaly[data-id="9"] .kind-tag`)
	if label != "Anomaly: unit over the size limit" {
		t.Errorf("over-limit label = %q, want Anomaly: unit over the size limit", label)
	}
	if label == "Anomaly: over-limit" {
		t.Errorf("over-limit label = %q, want readable label instead of raw kind name", label)
	}
}

// TestRenderUnitStartDependencyGap checks that a unit-start-dependency-gap
// anomaly shows a readable label instead of the raw kind name.
func TestRenderUnitStartDependencyGap(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting":  []any{},
		"active":   map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{map[string]any{
			"project":    "example/app",
			"id":         9,
			"kind":       "unit-start-dependency-gap",
			"item":       15,
			"text":       "Unit 15 (example/app#44 Export to CSV): no unmet start dependency; all 2 active work items have unmet start dependencies (61, 62)",
			"since":      "2026-12-17T09:00:00+08:00",
			"recipients": []any{"owner"},
		}},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "example/app")
	label := queryText(t, ctx, `#anomalies .anomaly[data-id="9"] .kind-tag`)
	if label != "Anomaly: unit start blocked by all work items" {
		t.Errorf("unit-start-dependency-gap label = %q, want Anomaly: unit start blocked by all work items", label)
	}
	if label == "Anomaly: unit-start-dependency-gap" {
		t.Errorf("unit-start-dependency-gap label = %q, want readable label instead of raw kind name", label)
	}
}

// TestRenderAdvisoryAnomalyLabels checks that the three advisory anomaly kinds
// show readable labels instead of their raw kind names.
func TestRenderAdvisoryAnomalyLabels(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	kinds := []string{
		"parallelism-imbalance",
		"shared-idle-prerequisite",
		"task-closeout-gate",
	}
	labels := []string{
		"low parallel throughput",
		"units waiting on idle prerequisite",
		"units waiting on task closeout",
	}
	anomalies := make([]any, 0, len(kinds))
	for i, kind := range kinds {
		anomalies = append(anomalies, map[string]any{
			"project": "example/app", "id": i + 1, "kind": kind, "item": nil,
			"text":       "advisory anomaly " + kind,
			"since":      "2026-12-17T09:00:00+08:00",
			"recipients": []any{"owner"},
		})
	}
	renderValue(t, ctx, map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{"example/app"},
		"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": anomalies, "stats": []any{}, "finished": []any{},
		"decisions": []any{}, "sessions": []any{},
	}, "example/app")

	for i, kind := range kinds {
		want := "Anomaly: " + labels[i]
		selector := fmt.Sprintf(`#anomalies .anomaly[data-id="%d"] .kind-tag`, i+1)
		got := queryText(t, ctx, selector)
		if got != want {
			t.Errorf("anomaly %s label = %q, want %q", kind, got, want)
		}
		if got == "Anomaly: "+kind {
			t.Errorf("anomaly %s label = %q, want readable label instead of raw kind name", kind, got)
		}
	}
	assertNoNullish(t, ctx)
}

// TestRenderOriginAnomaly checks that the three origin anomaly kinds show
// readable labels instead of their raw kind names.
func TestRenderOriginAnomaly(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	kinds := []string{"origin-conflict", "origin-unrecorded", "origin-unknown"}
	labels := []string{
		"introduced-by conflicts with code trace",
		"bug-fix unit has no introduced-by record",
		"bug-fix unit submitted with unknown introduced-by",
	}
	anomalies := make([]any, 0, len(kinds))
	for i, kind := range kinds {
		anomalies = append(anomalies, map[string]any{
			"project": "example/app", "id": i + 1, "kind": kind, "item": 75,
			"text":       "origin anomaly " + kind,
			"since":      "2026-12-17T09:00:00+08:00",
			"recipients": []any{"owner"},
		})
	}
	renderValue(t, ctx, map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{"example/app"},
		"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": anomalies, "stats": []any{}, "finished": []any{},
		"decisions": []any{}, "sessions": []any{},
	}, "example/app")

	for i, kind := range kinds {
		want := "Anomaly: " + labels[i]
		selector := fmt.Sprintf(`#anomalies .anomaly[data-id="%d"] .kind-tag`, i+1)
		got := queryText(t, ctx, selector)
		if got != want {
			t.Errorf("anomaly %s label = %q, want %q", kind, got, want)
		}
		if got == "Anomaly: "+kind {
			t.Errorf("anomaly %s label = %q, want readable label instead of raw kind name", kind, got)
		}
	}
	assertNoNullish(t, ctx)
}

// TestRenderWaitAnomalyLabels checks that the three wait anomaly kinds show
// readable labels rather than their raw kind names, and unknown kinds fall back.
func TestRenderWaitAnomalyLabels(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	kinds := []string{"wait-conflict-ended", "wait-load-idle", "wait-overdue", "wait-unknown"}
	anomalies := make([]any, 0, len(kinds))
	for i, kind := range kinds {
		anomalies = append(anomalies, map[string]any{
			"project": "example/app", "id": i + 1, "kind": kind, "item": nil,
			"text":       "wait anomaly " + kind,
			"since":      "2026-12-17T09:00:00+08:00",
			"recipients": []any{"architect"},
		})
	}
	renderValue(t, ctx, map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{"example/app"},
		"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": anomalies, "stats": []any{}, "finished": []any{},
		"decisions": []any{}, "sessions": []any{},
	}, "example/app")

	want := []string{
		"Anomaly: waiting for a conflicting item that has ended",
		"Anomaly: waiting for machine load with nothing in progress",
		"Anomaly: waiting longer than the time limit",
		"Anomaly: wait-unknown",
	}
	for i, label := range want {
		selector := fmt.Sprintf(`#anomalies .anomaly[data-id="%d"] .kind-tag`, i+1)
		if got := queryText(t, ctx, selector); got != label {
			t.Errorf("anomaly %s label = %q, want %q", kinds[i], got, label)
		}
		if i < 3 {
			raw := "Anomaly: " + kinds[i]
			if label == raw {
				t.Errorf("anomaly %s label is the raw kind name", kinds[i])
			}
		}
	}
	assertNoNullish(t, ctx)
}

// TestRenderStatsWithoutCI checks that CI with no records shows None and an
// explicit no-records message with a zero baseline, while a missing CI object
// shows Unavailable.
func TestRenderStatsWithoutCI(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	readCI := func(project string) struct {
		Value    string `json:"value"`
		Meta     string `json:"meta"`
		Current  string `json:"current"`
		Empty    string `json:"empty"`
		Aria     string `json:"aria"`
		Baseline bool   `json:"baseline"`
		SvgAria  string `json:"svgAria"`
		Rows     int    `json:"rows"`
		Columns  int    `json:"columns"`
	} {
		t.Helper()
		return evalValue[struct {
			Value    string `json:"value"`
			Meta     string `json:"meta"`
			Current  string `json:"current"`
			Empty    string `json:"empty"`
			Aria     string `json:"aria"`
			Baseline bool   `json:"baseline"`
			SvgAria  string `json:"svgAria"`
			Rows     int    `json:"rows"`
			Columns  int    `json:"columns"`
		}](t, ctx, fmt.Sprintf(`(() => {
			const article = document.querySelector('#stats article.stats[data-project=%s]');
			const card = article.querySelector('.key-card[data-card="ci-duration"]');
			const chart = article.querySelector('.stat-chart[data-chart-key=%s]');
			const plot = chart ? chart.querySelector('.chart-plot') : null;
			const svg = plot ? plot.querySelector('svg') : null;
			const details = chart ? chart.querySelector('details.trend-details') : null;
			return {
				value: card ? (card.querySelector('.stat-value')?.textContent || '') : '',
				meta: card ? (card.querySelector('.stat-meta')?.textContent || '') : '',
				current: chart ? (chart.querySelector('.chart-current')?.textContent || '') : '',
				empty: plot ? Array.from(plot.querySelectorAll('.chart-empty')).map((n) => n.textContent).join(' | ') : '',
				aria: plot ? (plot.getAttribute('aria-label') || '') : '',
				baseline: Boolean(svg && svg.querySelector('.chart-baseline')),
				svgAria: svg ? (svg.getAttribute('aria-label') || '') : '',
				rows: details ? details.querySelectorAll('tbody tr').length : -1,
				columns: details ? details.querySelectorAll('thead th').length : -1,
			};
		})()`, jsLiteral(project), jsLiteral("chart:"+project+":ci")))
	}
	stripCI := func(entry map[string]any) map[string]any {
		delete(entry, "ci")
		return entry
	}

	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats": []any{map[string]any{
			"project":  "example/app",
			"phases":   []any{},
			"returned": map[string]any{"count": 0, "trend": []any{}},
			"ci":       map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":   map[string]any{"sum": 0, "trend": []any{}},
		}},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "example/app")
	got := readCI("example/app")
	if got.Value != "None" || got.Meta != "No CI records in the last 30 days" || got.Current != "Latest: None" {
		t.Errorf("CI no-records card/current = %+v", got)
	}
	if got.Empty != "No CI records in the last 30 days" || !got.Baseline || got.Rows != 0 || got.Columns != 4 {
		t.Errorf("CI no-records chart = %+v", got)
	}
	if !strings.Contains(got.Aria, "No CI records in the last 30 days") ||
		!strings.Contains(got.SvgAria, "No CI records in the last 30 days") {
		t.Errorf("CI no-records aria = %q / %q", got.Aria, got.SvgAria)
	}

	data["stats"] = []any{stripCI(map[string]any{
		"project": "example/app", "phases": []any{},
		"returned": map[string]any{"count": 0, "trend": []any{}},
		"tokens":   map[string]any{"sum": 0, "trend": []any{}},
	})}
	renderValue(t, ctx, data, "example/app")
	got = readCI("example/app")
	if got.Value != "Unavailable" || got.Meta != "Unavailable" || got.Current != "Unavailable" ||
		got.Empty != "Unavailable" || got.Baseline || got.Rows != 0 {
		t.Errorf("missing CI state = %+v", got)
	}
	assertNoNullish(t, ctx)
}

// TestRenderStatsEmptyAndZeroStates checks explicit no-data text, zero
// baselines, zero totals and zero shares without fake data.
func TestRenderStatsEmptyAndZeroStates(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	trendDates := []any{"2026-12-15", "2026-12-16", "2026-12-17"}
	outcomeTrend := make([]any, 0, len(trendDates))
	tokenTrend := make([]any, 0, len(trendDates))
	returnedTrend := make([]any, 0, len(trendDates))
	for _, date := range trendDates {
		outcomeTrend = append(outcomeTrend, map[string]any{
			"date": date, "units_landed": 0, "units_completed": 0,
			"work_items_completed": 0, "tasks_completed": 0,
		})
		tokenTrend = append(tokenTrend, map[string]any{
			"date": date, "sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
		})
		returnedTrend = append(returnedTrend, map[string]any{"date": date, "count": 0})
	}
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"zero/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats": []any{map[string]any{
			"project":  "zero/app",
			"phases":   []any{},
			"returned": map[string]any{"count": 0, "trend": returnedTrend},
			"ci":       map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":   map[string]any{"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0, "trend": tokenTrend},
			"outcomes": map[string]any{
				"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0,
				"trend": outcomeTrend,
			},
			"reported_content": map[string]any{"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
		}},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "zero/app")

	if got := queryText(t, ctx, `#stats [data-chart-key="chart:zero/app:phase-compare"] .chart-empty`); got != "No completed items in the last 30 days" {
		t.Errorf("empty phases message = %q", got)
	}
	if got := queryText(t, ctx, `#stats .phase-trends-empty`); got != "No phase trends in the last 30 days" {
		t.Errorf("empty phase trends message = %q", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart[data-chart="phase"]`); got != 0 {
		t.Errorf("phase trend figures with empty phases = %d, want 0", got)
	}
	for _, tc := range []struct {
		key  string
		text string
	}{
		{"chart:zero/app:outcomes:units_landed", "No units landed in the last 30 days"},
		{"chart:zero/app:outcomes:units_completed", "No units completed in the last 30 days"},
		{"chart:zero/app:outcomes:work_items_completed", "No work items completed in the last 30 days"},
		{"chart:zero/app:outcomes:tasks_completed", "No tasks completed in the last 30 days"},
		{"chart:zero/app:returned", "No returns in the last 30 days"},
		{"chart:zero/app:tokens", "No attributed tokens in the last 30 days"},
	} {
		got := evalValue[struct {
			Empty    string `json:"empty"`
			Baseline bool   `json:"baseline"`
			Current  string `json:"current"`
		}](t, ctx, fmt.Sprintf(`(() => {
			const chart = document.querySelector('#stats .stat-chart[data-chart-key=%s]');
			const plot = chart ? chart.querySelector('.chart-plot') : null;
			const svg = plot ? plot.querySelector('svg') : null;
			return {
				empty: plot ? Array.from(plot.querySelectorAll('.chart-empty')).map((n) => n.textContent).join(' | ') : '',
				baseline: Boolean(svg && svg.querySelector('.chart-baseline')),
				current: chart ? (chart.querySelector('.chart-current')?.textContent || '') : '',
			};
		})()`, jsLiteral(tc.key)))
		if got.Empty != tc.text || !got.Baseline {
			t.Errorf("zero chart %s = %+v, want empty %q with baseline", tc.key, got, tc.text)
		}
		if !strings.Contains(got.Current, "Latest: 0 (2026-12-17)") && !strings.Contains(got.Current, "Latest: 0 tokens (exact 0)") {
			t.Errorf("zero chart %s current = %q", tc.key, got.Current)
		}
	}
	classes := evalValue[struct {
		Empty  string     `json:"empty"`
		Rows   [][]string `json:"rows"`
		Bars   int        `json:"bars"`
		Tracks int        `json:"tracks"`
	}](t, ctx, `(() => {
		const chart = document.querySelector('#stats .stat-chart[data-chart-key="chart:zero/app:token-classes"]');
		const details = chart ? chart.querySelector('details.trend-details') : null;
		return {
			empty: chart ? Array.from(chart.querySelectorAll('.chart-empty')).map((n) => n.textContent).join(' | ') : '',
			rows: details ? Array.from(details.querySelectorAll('tbody tr')).map((tr) =>
				Array.from(tr.children).map((td) => td.textContent || '')) : [],
			bars: chart ? chart.querySelectorAll('.bar-row').length : -1,
			tracks: chart ? chart.querySelectorAll('.bar-track').length : -1,
		};
	})()`)
	if classes.Empty != "No attributed tokens in the last 30 days" || classes.Bars != 0 || classes.Tracks != 0 {
		t.Errorf("zero token classes = %+v", classes)
	}
	if !slices.EqualFunc(classes.Rows, [][]string{
		{"Input", "0", "None"}, {"Output", "0", "None"}, {"Cache read", "0", "None"}, {"Cache creation", "0", "None"},
	}, slices.Equal) {
		t.Errorf("zero token class rows = %v", classes.Rows)
	}
	if got := queryText(t, ctx, `#stats [data-chart="phase-compare"] .chart-current`); got != "None" {
		t.Errorf("phase compare current with no phases = %q, want None", got)
	}
	if got := queryText(t, ctx, `#stats .stats-window`); got != "Window: 2026-12-15 to 2026-12-17 (last 30 local calendar days)" {
		t.Errorf("zero data window = %q", got)
	}

	data["stats"] = []any{map[string]any{
		"project": "zero/app",
		"phases": []any{map[string]any{
			"kind": "unit", "name": "started..submitted", "from": "started", "from_label": "In progress",
			"to": "submitted", "to_label": "Submitted", "median_seconds": 600, "count": 2, "trend": []any{},
		}},
		"returned": map[string]any{"count": 0, "trend": returnedTrend},
	}}
	renderValue(t, ctx, data, "zero/app")
	if got := queryText(t, ctx, `#stats .phase-trends-empty`); got != "No phase trends in the last 30 days" {
		t.Errorf("all-empty phase trends note = %q", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart[data-chart="phase"]`); got != 0 {
		t.Errorf("all-empty phase trend figures = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestRenderStatsMissingAndMalformed checks missing and malformed objects
// degrade per chart to Unavailable without fake zeros, and null trend values
// remain gaps instead of becoming zero.
func TestRenderStatsMissingAndMalformed(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"bad/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats": []any{map[string]any{
			"project": "bad/app", "phases": "bad", "returned": nil,
			"ci": nil, "tokens": nil, "reported_content": nil, "outcomes": nil,
		}},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "bad/app")

	if got := queryText(t, ctx, `#stats [data-chart-key="chart:bad/app:phase-compare"] .chart-current`); got != "Unavailable" {
		t.Errorf("malformed phases current = %q, want Unavailable", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:bad/app:phase-compare"] .chart-empty`); got != "Unavailable" {
		t.Errorf("malformed phases plot = %q, want Unavailable", got)
	}
	if got := queryText(t, ctx, `#stats .phase-trends-empty`); got != "Unavailable" {
		t.Errorf("malformed phase trends note = %q, want Unavailable", got)
	}
	for _, key := range []string{
		"chart:bad/app:ci", "chart:bad/app:returned", "chart:bad/app:tokens",
		"chart:bad/app:token-classes", "chart:bad/app:outcomes:units_landed",
		"chart:bad/app:outcomes:units_completed", "chart:bad/app:outcomes:work_items_completed",
		"chart:bad/app:outcomes:tasks_completed",
	} {
		if got := queryText(t, ctx, fmt.Sprintf(`#stats [data-chart-key=%s] .chart-current`, jsLiteral(key))); got != "Unavailable" {
			t.Errorf("malformed chart %s current = %q, want Unavailable", key, got)
		}
		if got := queryText(t, ctx, fmt.Sprintf(`#stats [data-chart-key=%s] .chart-empty`, jsLiteral(key))); got != "Unavailable" {
			t.Errorf("malformed chart %s plot = %q, want Unavailable", key, got)
		}
	}
	for _, field := range []string{"required", "missing", "mismatched", "corrected"} {
		if got := queryText(t, ctx, fmt.Sprintf(`#stats .reported-content dd[data-field=%s]`, jsLiteral(field))); got != "Unavailable" {
			t.Errorf("malformed reported content %s = %q, want Unavailable", field, got)
		}
	}

	partialData := map[string]any{
		"now": "2026-12-17T10:00:00+08:00", "projects": []any{"part/app"},
		"waiting": []any{}, "active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{}, "finished": []any{}, "decisions": []any{}, "sessions": []any{},
		"stats": []any{map[string]any{
			"project": "part/app",
			"phases":  []any{},
			"returned": map[string]any{"count": 2, "trend": []any{
				map[string]any{"date": "2026-12-14", "count": 2},
				map[string]any{"date": "2026-12-15", "count": nil},
				map[string]any{"date": "2026-12-16", "count": 1},
			}},
			"tokens": map[string]any{
				"sum": 100, "input": 10, "output": 20, "cache_read": 30,
				"trend": []any{map[string]any{
					"date": "2026-12-16", "sum": 100, "input": 10, "output": 20, "cache_read": 30,
				}},
			},
		}},
	}
	renderValue(t, ctx, partialData, "part/app")
	gaps := evalValue[struct {
		PointCount int        `json:"pointCount"`
		Dates      []string   `json:"dates"`
		Current    string     `json:"current"`
		Rows       [][]string `json:"rows"`
	}](t, ctx, `(() => {
		const chart = document.querySelector('#stats .stat-chart[data-chart-key="chart:part/app:returned"]');
		const plot = chart ? chart.querySelector('.chart-plot') : null;
		const details = chart ? chart.querySelector('details.trend-details') : null;
		return {
			pointCount: plot ? plot.querySelectorAll('[data-point]').length : 0,
			dates: plot ? Array.from(plot.querySelectorAll('[data-point]')).map((p) => p.dataset.date || '') : [],
			current: chart ? (chart.querySelector('.chart-current')?.textContent || '') : '',
			rows: details ? Array.from(details.querySelectorAll('tbody tr')).map((tr) =>
				Array.from(tr.children).map((td) => td.textContent || '')) : [],
		};
	})()`)
	if gaps.PointCount != 2 || !slices.Equal(gaps.Dates, []string{"2026-12-14", "2026-12-16"}) ||
		gaps.Current != "Latest: 1 (2026-12-16)" {
		t.Errorf("returned gap chart = %+v", gaps)
	}
	if !slices.EqualFunc(gaps.Rows, [][]string{
		{"2026-12-14", "2"}, {"2026-12-15", "None"}, {"2026-12-16", "1"},
	}, slices.Equal) {
		t.Errorf("returned gap rows = %v", gaps.Rows)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:part/app:tokens"] .chart-current`); got != "Latest: 100 tokens (exact 100)" {
		t.Errorf("partial token daily current = %q", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:part/app:token-classes"] .chart-current`); got != "Unavailable" {
		t.Errorf("missing token component class current = %q, want Unavailable", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:part/app:tokens"] details caption`); got != "Token usage by day" {
		t.Errorf("partial token daily caption = %q", got)
	}
	assertNoNullish(t, ctx)
}

// TestRenderStatsKeyboardAndTooltip checks delegated keyboard traversal and
// pointer tooltips on chart plots without extra requests.
func TestRenderStatsKeyboardAndTooltip(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	if n := countNodes(t, ctx, `#stats .chart-tooltip[role="tooltip"][hidden]`); n != 14 {
		t.Errorf("hidden chart tooltips = %d, want 14", n)
	}
	if n := countNodes(t, ctx, `#stats [style]`); n != 0 {
		t.Errorf("initial inline style attributes in statistics = %d, want 0", n)
	}

	type tipState struct {
		Hidden         bool   `json:"hidden"`
		Text           string `json:"text"`
		Active         int    `json:"active"`
		ActiveDate     string `json:"activeDate"`
		WithinPlot     bool   `json:"withinPlot"`
		OverlapsLabels bool   `json:"overlapsLabels"`
		Style          bool   `json:"style"`
	}
	ciPlot := `document.querySelector('#stats [data-focus-key="chart-plot:chart:example/app:ci"]')`
	readTip := func(plotExpr string) tipState {
		t.Helper()
		return evalValue[tipState](t, ctx, fmt.Sprintf(`(() => {
			const plot = %s;
			const tooltip = plot ? plot.querySelector(':scope > .chart-tooltip') : null;
			const active = plot ? plot.querySelector('[data-point][data-active="true"]') : null;
			const plotRect = plot ? plot.getBoundingClientRect() : null;
			const tipRect = tooltip ? tooltip.getBoundingClientRect() : null;
			const within = Boolean(plotRect && tipRect && !tooltip.hidden &&
				tipRect.left >= plotRect.left - 1 && tipRect.right <= plotRect.right + 1 &&
				tipRect.top >= plotRect.top - 1 && tipRect.bottom <= plotRect.bottom + 1);
			const overlapsLabels = Boolean(plot && tipRect && !tooltip.hidden &&
				Array.from(plot.querySelectorAll('.trend-label,.chart-empty,.bar-label,.bar-value,.bar-details,.chart-group-title')).some((node) => {
					const rect = node.getBoundingClientRect();
					return rect.width > 0 && rect.height > 0 &&
						tipRect.left < rect.right - 0.5 && rect.left < tipRect.right - 0.5 &&
						tipRect.top < rect.bottom - 0.5 && rect.top < tipRect.bottom - 0.5;
				}));
			return {
				hidden: tooltip ? tooltip.hidden : true,
				text: tooltip ? tooltip.textContent : '',
				active: plot ? plot.querySelectorAll('[data-point][data-active="true"]').length : 0,
				activeDate: active ? (active.dataset.date || '') : '',
				withinPlot: within,
				overlapsLabels: overlapsLabels,
				style: tooltip ? tooltip.hasAttribute('style') : false,
			};
		})()`, plotExpr))
	}
	press := func(plotExpr, key string) {
		t.Helper()
		evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
			const plot = %s;
			if (!plot) return false;
			plot.focus();
			plot.dispatchEvent(new KeyboardEvent('keydown', {key: %s, bubbles: true, cancelable: true}));
			return true;
		})()`, plotExpr, jsLiteral(key)))
	}

	initial := readTip(ciPlot)
	if !initial.Hidden || initial.Text != "" || initial.Active != 0 || initial.Style {
		t.Errorf("initial CI tooltip = %+v", initial)
	}
	press(ciPlot, "ArrowRight")
	first := readTip(ciPlot)
	if first.Hidden || first.Text != "2026-12-15: 10 minutes, 3 runs" || first.Active != 1 ||
		first.ActiveDate != "2026-12-15" || !first.WithinPlot || first.OverlapsLabels || !first.Style {
		t.Errorf("CI first point tooltip = %+v", first)
	}
	press(ciPlot, "ArrowRight")
	second := readTip(ciPlot)
	if second.Hidden || second.Text != "2026-12-16: 9 minutes, 4 runs" || second.ActiveDate != "2026-12-16" {
		t.Errorf("CI second point tooltip = %+v", second)
	}
	press(ciPlot, "End")
	if end := readTip(ciPlot); end.ActiveDate != "2026-12-16" {
		t.Errorf("CI End active date = %q", end.ActiveDate)
	}
	press(ciPlot, "ArrowLeft")
	if left := readTip(ciPlot); left.ActiveDate != "2026-12-15" {
		t.Errorf("CI ArrowLeft active date = %q", left.ActiveDate)
	}
	press(ciPlot, "Home")
	if home := readTip(ciPlot); home.ActiveDate != "2026-12-15" {
		t.Errorf("CI Home active date = %q", home.ActiveDate)
	}
	press(ciPlot, "Escape")
	if cleared := readTip(ciPlot); !cleared.Hidden || cleared.Text != "" || cleared.Active != 0 || cleared.Style {
		t.Errorf("CI Escape tooltip = %+v", cleared)
	}

	comparePlot := `document.querySelector('#stats [data-focus-key="chart-plot:chart:example/app:phase-compare"]')`
	press(comparePlot, "ArrowRight")
	firstCompare := evalValue[struct {
		Hidden         bool   `json:"hidden"`
		Text           string `json:"text"`
		Label          string `json:"label"`
		Active         int    `json:"active"`
		WithinPlot     bool   `json:"withinPlot"`
		OverlapsLabels bool   `json:"overlapsLabels"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const plot = %s;
		const tooltip = plot ? plot.querySelector(':scope > .chart-tooltip') : null;
		const active = plot ? plot.querySelector('[data-point][data-active="true"]') : null;
		const plotRect = plot ? plot.getBoundingClientRect() : null;
		const tipRect = tooltip ? tooltip.getBoundingClientRect() : null;
		const within = Boolean(plotRect && tipRect && !tooltip.hidden &&
			tipRect.left >= plotRect.left - 1 && tipRect.right <= plotRect.right + 1 &&
			tipRect.top >= plotRect.top - 1 && tipRect.bottom <= plotRect.bottom + 1);
		const overlaps = Boolean(plot && tipRect && !tooltip.hidden &&
			Array.from(plot.querySelectorAll('.bar-label,.bar-value,.bar-details,.chart-group-title')).some((node) => {
				const rect = node.getBoundingClientRect();
				return rect.width > 0 && rect.height > 0 &&
					tipRect.left < rect.right - 0.5 && rect.left < tipRect.right - 0.5 &&
					tipRect.top < rect.bottom - 0.5 && rect.top < tipRect.bottom - 0.5;
			}));
		return {
			hidden: tooltip ? tooltip.hidden : true,
			text: tooltip ? tooltip.textContent : '',
			label: active ? (active.dataset.label || '') : '',
			active: plot ? plot.querySelectorAll('[data-point][data-active="true"]').length : 0,
			withinPlot: within,
			overlapsLabels: overlaps,
		};
	})()`, comparePlot))
	if firstCompare.Hidden || firstCompare.Active != 1 || firstCompare.Label != "Unit (In progress → Submitted)" ||
		!strings.Contains(firstCompare.Text, "median 1 hour · 12 times") ||
		!firstCompare.WithinPlot || firstCompare.OverlapsLabels {
		t.Errorf("phase compare first bar tooltip = %+v", firstCompare)
	}
	press(comparePlot, "ArrowRight")
	secondCompare := evalValue[struct {
		Label          string `json:"label"`
		Text           string `json:"text"`
		WithinPlot     bool   `json:"withinPlot"`
		OverlapsLabels bool   `json:"overlapsLabels"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const plot = %s;
		const active = plot ? plot.querySelector('[data-point][data-active="true"]') : null;
		const tooltip = plot ? plot.querySelector(':scope > .chart-tooltip') : null;
		const plotRect = plot ? plot.getBoundingClientRect() : null;
		const tipRect = tooltip ? tooltip.getBoundingClientRect() : null;
		const within = Boolean(plotRect && tipRect && !tooltip.hidden &&
			tipRect.left >= plotRect.left - 1 && tipRect.right <= plotRect.right + 1 &&
			tipRect.top >= plotRect.top - 1 && tipRect.bottom <= plotRect.bottom + 1);
		const overlaps = Boolean(plot && tipRect && !tooltip.hidden &&
			Array.from(plot.querySelectorAll('.bar-label,.bar-value,.bar-details,.chart-group-title')).some((node) => {
				const rect = node.getBoundingClientRect();
				return rect.width > 0 && rect.height > 0 &&
					tipRect.left < rect.right - 0.5 && rect.left < tipRect.right - 0.5 &&
					tipRect.top < rect.bottom - 0.5 && rect.top < tipRect.bottom - 0.5;
			}));
		return {label: active ? (active.dataset.label || '') : '', text: tooltip ? tooltip.textContent : '', withinPlot: within, overlapsLabels: overlaps};
	})()`, comparePlot))
	if secondCompare.Label != "Unit (Submitted → Approved)" || !strings.Contains(secondCompare.Text, "median 30 minutes · 8 times") ||
		!secondCompare.WithinPlot || secondCompare.OverlapsLabels {
		t.Errorf("phase compare second bar = %+v", secondCompare)
	}
	press(comparePlot, "Escape")

	returnedPlot := `document.querySelector('#stats [data-focus-key="chart-plot:chart:example/app:returned"]')`
	press(returnedPlot, "End")
	returnedTip := readTip(returnedPlot)
	if returnedTip.Hidden || returnedTip.Active != 1 || returnedTip.ActiveDate != "2026-12-17" ||
		!returnedTip.WithinPlot || returnedTip.OverlapsLabels {
		t.Errorf("returns bar chart tooltip = %+v", returnedTip)
	}
	press(returnedPlot, "Escape")

	evalValue[bool](t, ctx, `(() => {
		window.__chartFetchCalls = 0;
		const original = window.fetch.bind(window);
		window.fetch = (...args) => { window.__chartFetchCalls += 1; return original(...args); };
		return true;
	})()`)
	hover := evalValue[struct {
		Hidden      bool   `json:"hidden"`
		Text        string `json:"text"`
		Active      int    `json:"active"`
		AfterHidden bool   `json:"afterHidden"`
		AfterActive int    `json:"afterActive"`
	}](t, ctx, `(() => {
		const plot = document.querySelector('#stats [data-focus-key="chart-plot:chart:example/app:ci"]');
		const point = plot.querySelector('[data-point]');
		point.dispatchEvent(new PointerEvent('pointerover', {bubbles: true}));
		const tooltip = plot.querySelector(':scope > .chart-tooltip');
		const shown = {
			hidden: tooltip.hidden,
			text: tooltip.textContent,
			active: plot.querySelectorAll('[data-point][data-active="true"]').length,
		};
		point.dispatchEvent(new PointerEvent('pointermove', {bubbles: true}));
		point.dispatchEvent(new PointerEvent('pointerout', {bubbles: true, relatedTarget: null}));
		shown.afterHidden = tooltip.hidden;
		shown.afterActive = plot.querySelectorAll('[data-point][data-active="true"]').length;
		return shown;
	})()`)
	if hover.Hidden || hover.Text != "2026-12-15: 10 minutes, 3 runs" || hover.Active != 1 {
		t.Errorf("pointer hover tooltip = %+v", hover)
	}
	if !hover.AfterHidden || hover.AfterActive != 0 {
		t.Errorf("pointer leave tooltip = hidden %v active %d, want hidden true active 0", hover.AfterHidden, hover.AfterActive)
	}
	if calls := evalValue[int](t, ctx, `window.__chartFetchCalls`); calls != 0 {
		t.Errorf("chart interactions made %d fetch calls, want 0", calls)
	}
}

type chartDetailsState struct {
	MethodPresent       bool       `json:"methodPresent"`
	MethodOpen          bool       `json:"methodOpen"`
	MethodOpenByDefault bool       `json:"methodOpenByDefault"`
	MethodTitle         string     `json:"methodTitle"`
	MethodKey           string     `json:"methodKey"`
	TableCount          int        `json:"tableCount"`
	TableOpen           int        `json:"tableOpen"`
	TableSummaries      []string   `json:"tableSummaries"`
	TablePresent        bool       `json:"tablePresent"`
	Open                bool       `json:"open"`
	FocusKey            string     `json:"focusKey"`
	Rows                [][]string `json:"rows"`
	Replaced            bool       `json:"replaced"`
	CiOpen              bool       `json:"ciOpen"`
	CiReplaced          bool       `json:"ciReplaced"`
	TokenCard           string     `json:"tokenCard"`
	TokenCurrent        string     `json:"tokenCurrent"`
	LastTokenValue      string     `json:"lastTokenValue"`
	ScrollY             float64    `json:"scrollY"`
}

// TestRenderChartDetailsAccessibleAndPreserved checks that every chart has a
// collapsed accessible Data table, the counting method details is collapsed,
// no old outer Trends by day wrapper remains, and open details, focus and
// scroll survive a refresh while chart values update.
func TestRenderChartDetailsAccessibleAndPreserved(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 250)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	renderSample(t, ctx, "walkthrough", "example/app")

	before := evalValue[chartDetailsState](t, ctx, `(() => {
		const method = document.querySelector('#stats details.stats-method');
		const methodSummary = method ? method.querySelector(':scope > summary') : null;
		const tables = Array.from(document.querySelectorAll('#stats details.trend-details'));
		const methodOpenByDefault = method ? method.open : false;
		if (methodSummary) methodSummary.click();
		const tokenTable = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		if (!tokenTable) return { methodPresent: Boolean(method), methodOpenByDefault };
		window.__chartDetails = tokenTable;
		const summary = tokenTable.querySelector(':scope > summary');
		if (summary) {
			summary.click();
			summary.focus();
		}
		const details = document.querySelector('#stats details[data-key="chart:example/app:ci"]');
		window.__ciDetails = details;
		if (details) details.open = true;
		window.scrollTo(0, 160);
		return {
			methodPresent: Boolean(method),
			methodOpen: Boolean(method && method.open),
			methodOpenByDefault: methodOpenByDefault,
			methodTitle: methodSummary ? methodSummary.textContent : '',
			methodKey: method ? (method.dataset.key || '') : '',
			tableCount: tables.length,
			tableOpen: tables.filter((node) => node.open).length,
			tableSummaries: tables.map((node) => (node.querySelector(':scope > summary')?.textContent || '')),
			tablePresent: Boolean(tokenTable),
			open: tokenTable.open,
			focusKey: summary ? (summary.dataset.focusKey || '') : '',
			rows: Array.from(tokenTable.querySelectorAll('tbody tr')).map((tr) =>
				Array.from(tr.children).map((td) => td.textContent)),
			scrollY: window.scrollY,
			replaced: false,
		};
	})()`)
	if !before.MethodPresent {
		t.Fatal("no How these numbers are counted details under Statistics")
	}
	if before.MethodOpenByDefault {
		t.Error("How these numbers are counted details should start collapsed")
	}
	if before.MethodTitle != "How these numbers are counted" || before.MethodKey != "stats-method:example/app" {
		t.Errorf("method details = %q / %q", before.MethodTitle, before.MethodKey)
	}
	if !before.MethodOpen {
		t.Error("How these numbers are counted details did not open")
	}
	if before.TableCount != 14 || before.TableOpen < 1 {
		t.Errorf("chart data tables count/open = %d/%d, want 14 and at least 1", before.TableCount, before.TableOpen)
	}
	for i, summary := range before.TableSummaries {
		if summary != "Data table" {
			t.Errorf("data table %d summary = %q, want Data table", i, summary)
		}
	}
	if !before.TablePresent || !before.Open {
		t.Fatalf("token data table present/open = %v/%v", before.TablePresent, before.Open)
	}
	if before.FocusKey != "chart:example/app:tokens" {
		t.Errorf("token details focus key = %q", before.FocusKey)
	}
	if !slices.Equal(before.Rows[29], []string{"2026-12-17", "10,000", "5,000", "2,000", "3,000", "0"}) {
		t.Errorf("token table last row = %v", before.Rows[29])
	}
	if before.ScrollY <= 0 {
		t.Fatalf("page did not scroll, scrollY = %v", before.ScrollY)
	}
	methodText := queryText(t, ctx, `#stats details.stats-method`)
	for _, want := range []string{
		"last 30 local calendar days", "Landed", "Completed", "Withdrawn", "token", "target-ci",
		"Reported content", "current snapshot", "no history",
	} {
		if !strings.Contains(methodText, want) {
			t.Errorf("method details text = %q, should contain %q", methodText, want)
		}
	}

	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("failed to parse walkthrough sample: %v", err)
	}
	stats := data["stats"].([]any)
	entry := stats[0].(map[string]any)
	tokens := entry["tokens"].(map[string]any)
	tokens["sum"] = float64(150000)
	trendPoints := tokens["trend"].([]any)
	lastPoint := trendPoints[len(trendPoints)-1].(map[string]any)
	lastPoint["sum"] = float64(7000)
	renderValue(t, ctx, data, "example/app")

	after := evalValue[chartDetailsState](t, ctx, `(() => {
		const method = document.querySelector('#stats details.stats-method');
		const current = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const ci = document.querySelector('#stats details[data-key="chart:example/app:ci"]');
		const summary = current ? current.querySelector(':scope > summary') : null;
		const card = document.querySelector('#stats [data-card="tokens"]');
		const tokenChart = document.querySelector('#stats .stat-chart[data-chart-key="chart:example/app:tokens"]');
		const points = tokenChart ? Array.from(tokenChart.querySelectorAll('[data-point]')) : [];
		const last = points.length ? points[points.length - 1] : null;
		return {
			methodPresent: Boolean(method),
			methodOpen: Boolean(method && method.open),
			tablePresent: Boolean(current),
			open: Boolean(current && current.open),
			replaced: current !== window.__chartDetails,
			ciOpen: Boolean(ci && ci.open),
			ciReplaced: ci !== window.__ciDetails,
			focusKey: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			tokenCard: card ? (card.querySelector('.stat-value')?.textContent || '') : '',
			tokenCurrent: tokenChart ? (tokenChart.querySelector('.chart-current')?.textContent || '') : '',
			lastTokenValue: last ? (last.dataset.value || '') : '',
			rows: current ? Array.from(current.querySelectorAll('tbody tr')).map((tr) =>
				Array.from(tr.children).map((td) => td.textContent)) : [],
			scrollY: window.scrollY || 0,
		};
	})()`)
	if !after.MethodPresent || !after.MethodOpen {
		t.Error("How these numbers are counted details closed after refresh")
	}
	if !after.TablePresent || !after.Open {
		t.Error("token data table closed after refresh")
	}
	if after.Replaced {
		t.Error("token chart details element was replaced during refresh")
	}
	if after.CiReplaced {
		t.Error("CI chart details element was replaced during refresh")
	}
	if !after.CiOpen {
		t.Error("opened CI data table collapsed after refresh")
	}
	if after.FocusKey != before.FocusKey {
		t.Errorf("focus after refresh = %q, want %q", after.FocusKey, before.FocusKey)
	}
	if after.TokenCard != "150K tokens" || after.TokenCurrent != "Latest: 7K tokens (exact 7,000)" ||
		after.LastTokenValue != "7000" {
		t.Errorf("refreshed token values = card %q current %q last %q", after.TokenCard, after.TokenCurrent, after.LastTokenValue)
	}
	if !slices.Equal(after.Rows[29], []string{"2026-12-17", "7,000", "5,000", "2,000", "3,000", "0"}) {
		t.Errorf("refreshed token table last row = %v", after.Rows[29])
	}
	if after.ScrollY != before.ScrollY {
		t.Errorf("scrollY after refresh = %v, want %v", after.ScrollY, before.ScrollY)
	}

	plotBefore := evalValue[string](t, ctx, `(() => {
		const plot = document.querySelector('#stats [data-focus-key="chart-plot:chart:example/app:ci"]');
		plot.focus();
		return document.activeElement?.dataset?.focusKey || '';
	})()`)
	if plotBefore != "chart-plot:chart:example/app:ci" {
		t.Fatalf("chart plot focus = %q", plotBefore)
	}
	tokens["sum"] = float64(160000)
	renderValue(t, ctx, data, "example/app")
	plotAfter := evalValue[string](t, ctx, `document.activeElement?.dataset?.focusKey || ''`)
	if plotAfter != plotBefore {
		t.Errorf("chart plot focus after refresh = %q, want %q", plotAfter, plotBefore)
	}
	assertNoNullish(t, ctx)
}

type cardStyleState struct {
	WaitingBorder        string       `json:"waitingBorder"`
	AnomalyBorder        string       `json:"anomalyBorder"`
	AnomalyBg            string       `json:"anomalyBg"`
	FinishedBg           string       `json:"finishedBg"`
	FieldGroups          []fieldGroup `json:"fieldGroups"`
	NavDistinct          bool         `json:"navDistinct"`
	ChartHeights         []float64    `json:"chartHeights"`
	ChartTops            []float64    `json:"chartTops"`
	StatsTitleSpans      bool         `json:"statsTitleSpans"`
	StatsFirstGroupRow   bool         `json:"statsFirstGroupRow"`
	BreakdownText        string       `json:"breakdownText"`
	BreakdownVisible     bool         `json:"breakdownVisible"`
	TaskBreakdownVisible bool         `json:"taskBreakdownVisible"`
	TaskUnitsLinkVisible bool         `json:"taskUnitsLinkVisible"`
	TaskViewLinkVisible  bool         `json:"taskViewLinkVisible"`
}

type fieldGroup struct {
	Section string    `json:"section"`
	Lefts   []float64 `json:"lefts"`
}

// TestRenderCardStylesAndFieldAlignment checks highlight styles, field column
// alignment, current-project link styling and the narrow single-column layout.
func TestRenderCardStylesAndFieldAlignment(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	expandUnitColumn(t, ctx, "done")
	expandUnitCard(t, ctx, `#units article.unit-card[data-id="13"]`)
	styles := evalValue[cardStyleState](t, ctx, `(() => {
		const waiting = document.querySelector('#needs .waiting-item');
		const anomaly = document.querySelector('#anomalies .anomaly');
		const finished = document.querySelector('#units article.unit-card.ended[data-id="13"]');
		for (const row of document.querySelectorAll('#decisions details.decision-row')) row.open = true;
		const trends = document.querySelector('#stats details.trends');
		if (trends) trends.open = true;
		const w = getComputedStyle(waiting), a = getComputedStyle(anomaly), f = getComputedStyle(finished);
		const groups = Array.from(document.querySelectorAll('.fields:not(.stat-tiles)')).map((fields) => ({
			section: fields.closest('section').id,
			lefts: Array.from(fields.querySelectorAll('dd')).map((dd) => dd.getBoundingClientRect().left),
		}));
		const nav = document.getElementById('projects');
		const other = document.createElement('a');
		other.href = '/?project=a/b';
		other.textContent = 'a/b';
		const current = document.createElement('a');
		current.href = '/?project=c/d';
		current.textContent = 'c/d';
		current.setAttribute('aria-current', 'page');
		nav.append(other, current);
		const so = getComputedStyle(other), sc = getComputedStyle(current);
		const navDistinct = so.fontWeight !== sc.fontWeight ||
			so.textDecorationLine !== sc.textDecorationLine ||
			so.borderBottomWidth !== sc.borderBottomWidth ||
			so.borderBottomStyle !== sc.borderBottomStyle;
		const tb = document.querySelector('#tasks details[data-key="task:example/app:9"] > summary > .task-status-breakdown');
		const tul = document.querySelector('#tasks details[data-key="task:example/app:9"] > summary > .task-units-link');
		const tvl = document.querySelector('#units article.unit-card[data-id="13"] .task-view-link');
		const statsArticle = document.querySelector('#stats article.stats');
		const statsStyle = getComputedStyle(statsArticle);
		const statsRect = statsArticle.getBoundingClientRect();
		const statsInnerLeft = statsRect.left + parseFloat(statsStyle.paddingLeft) + parseFloat(statsStyle.borderLeftWidth);
		const statsInnerRight = statsRect.right - parseFloat(statsStyle.paddingRight) - parseFloat(statsStyle.borderRightWidth);
		const spansFull = (element) => {
			if (!element) return false;
			const rect = element.getBoundingClientRect();
			return Math.abs(rect.left - statsInnerLeft) <= 1 && Math.abs(rect.right - statsInnerRight) <= 1;
		};
		const breakdown = document.querySelector('#tasks details[data-key="task:example/app:9"] > summary .progress-breakdown');
		return {
			waitingBorder: w.borderLeftWidth,
			anomalyBorder: a.borderLeftWidth,
			anomalyBg: a.backgroundColor,
			finishedBg: f.backgroundColor,
			fieldGroups: groups,
			navDistinct: navDistinct,
			chartHeights: Array.from(document.querySelectorAll('#stats .stat-chart .chart-plot svg'))
				.map((chart) => chart.getBoundingClientRect().height),
			chartTops: Array.from(document.querySelectorAll('#stats .stat-chart .chart-plot svg'))
				.map((chart) => chart.getBoundingClientRect().top),
			statsTitleSpans: spansFull(statsArticle.querySelector(':scope > h3')),
			statsFirstGroupRow: spansFull(statsArticle.querySelector(':scope > .stat-group')),
			breakdownText: breakdown ? (breakdown.textContent || '') : '',
			breakdownVisible: breakdown ? breakdown.getClientRects().length > 0 : false,
			taskBreakdownVisible: Boolean(tb && tb.getClientRects().length > 0),
			taskUnitsLinkVisible: Boolean(tul && tul.getClientRects().length > 0),
			taskViewLinkVisible: Boolean(tvl && tvl.getClientRects().length > 0),
		};
	})()`)
	if styles.WaitingBorder != "4px" {
		t.Errorf("waiting card left border = %q, want 4px", styles.WaitingBorder)
	}
	if styles.AnomalyBorder != "4px" {
		t.Errorf("anomaly card left border = %q, want 4px", styles.AnomalyBorder)
	}
	if styles.AnomalyBg == styles.FinishedBg {
		t.Errorf("anomaly card background = %q, same as finished card", styles.AnomalyBg)
	}
	if !styles.NavDistinct {
		t.Error("aria-current=page link looks the same as other links")
	}
	if len(styles.ChartHeights) == 0 {
		t.Fatal("statistics has no charts")
	}
	for i, height := range styles.ChartHeights {
		if height > 120 {
			t.Errorf("at 1280 width, trend chart %d height is %.1fpx, should be at most 120px", i, height)
		}
	}
	maxChartRow := 0
	for _, top := range styles.ChartTops {
		row := 0
		for _, other := range styles.ChartTops {
			if math.Abs(top-other) <= 12 {
				row++
			}
		}
		if row > maxChartRow {
			maxChartRow = row
		}
	}
	if maxChartRow < 2 {
		t.Errorf("at 1280 width, at most %d trend charts per row, should be at least two: tops=%v", maxChartRow, styles.ChartTops)
	}
	if !styles.StatsTitleSpans {
		t.Error("at 1280 width, statistics project heading does not span the full row")
	}
	if !styles.StatsFirstGroupRow {
		t.Error("at 1280 width, first statistics group (Time per phase) does not span the full row")
	}
	if styles.BreakdownText != "2 Done, 1 Ready to land, 1 In progress, 2 Queued" || !styles.BreakdownVisible {
		t.Errorf("progress breakdown = %q visible=%v", styles.BreakdownText, styles.BreakdownVisible)
	}
	if !styles.TaskBreakdownVisible || !styles.TaskUnitsLinkVisible || !styles.TaskViewLinkVisible {
		t.Errorf("task anchors visibility = breakdown %v units link %v view link %v, want all visible",
			styles.TaskBreakdownVisible, styles.TaskUnitsLinkVisible, styles.TaskViewLinkVisible)
	}
	for _, group := range styles.FieldGroups {
		if len(group.Lefts) < 2 {
			continue
		}
		minLeft, maxLeft := group.Lefts[0], group.Lefts[0]
		for _, left := range group.Lefts[1:] {
			minLeft = math.Min(minLeft, left)
			maxLeft = math.Max(maxLeft, left)
		}
		if maxLeft-minLeft > 0.5 {
			t.Errorf("section %s: field contents in one group have different left positions: %v", group.Section, group.Lefts)
		}
	}

	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	narrow := evalValue[struct {
		ScrollWidth int  `json:"scrollWidth"`
		InnerWidth  int  `json:"innerWidth"`
		Stacked     bool `json:"stacked"`
		SameLeft    bool `json:"sameLeft"`
	}](t, ctx, `(() => {
		const fields = document.querySelector('#decisions .fields');
		const dt = fields.querySelector('dt');
		const dd = fields.querySelector('dd');
		return {
			scrollWidth: document.documentElement.scrollWidth,
			innerWidth: window.innerWidth,
			stacked: dd.getBoundingClientRect().top >= dt.getBoundingClientRect().bottom - 1,
			sameLeft: Math.abs(dd.getBoundingClientRect().left - dt.getBoundingClientRect().left) <= 1,
		};
	})()`)
	if narrow.ScrollWidth > narrow.InnerWidth {
		t.Errorf("at 360 width, scrollWidth = %d, greater than viewport %d", narrow.ScrollWidth, narrow.InnerWidth)
	}
	if !narrow.Stacked || !narrow.SameLeft {
		t.Errorf("at 360 width, fields are not in a single column: stacked=%v sameLeft=%v", narrow.Stacked, narrow.SameLeft)
	}
}

// TestRenderStatusTimeOutsideLiveRegion checks that the status bar keeps the
// updating time outside the live region element.
func TestRenderStatusTimeOutsideLiveRegion(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	got := evalValue[struct {
		Role    string `json:"role"`
		HasTime bool   `json:"hasTime"`
		Sibling bool   `json:"sibling"`
	}](t, ctx, `(() => {
		const live = document.getElementById('status');
		const time = document.getElementById('status-time');
		return {
			role: live ? (live.getAttribute('role') || '') : '',
			hasTime: time !== null,
			sibling: Boolean(live && time && !live.contains(time) && live.nextElementSibling === time),
		};
	})()`)
	if got.Role != "status" {
		t.Errorf("#status role = %q, want status", got.Role)
	}
	if !got.HasTime || !got.Sibling {
		t.Errorf("#status-time should be a sibling outside #status: hasTime=%v sibling=%v", got.HasTime, got.Sibling)
	}
}

func installSectionMutationObservers(t *testing.T, ctx context.Context) {
	t.Helper()
	ok := evalValue[bool](t, ctx, `(() => {
		if (window.__sectionObservers) {
			for (const observer of window.__sectionObservers) observer.disconnect();
		}
		window.__sectionMutations = {};
		window.__sectionObservers = [];
		for (const section of document.querySelectorAll("main > section")) {
			const body = section.querySelector("[data-section-body]");
			if (!body) continue;
			window.__sectionMutations[section.id] = 0;
			const observer = new MutationObserver((records) => {
				window.__sectionMutations[section.id] += records.length;
			});
			observer.observe(body, { subtree: true, childList: true, attributes: true, characterData: true });
			window.__sectionObservers.push(observer);
		}
		return true;
	})()`)
	if !ok {
		t.Fatal("failed to install section mutation observers")
	}
}

func sectionMutationCounts(t *testing.T, ctx context.Context) map[string]int {
	t.Helper()
	counts := evalValue[map[string]int](t, ctx, `(async () => {
		await new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
		return window.__sectionMutations || {};
	})()`)
	if counts == nil {
		t.Fatal("section mutation counts unavailable")
	}
	return counts
}

func resetSectionMutationCounts(t *testing.T, ctx context.Context) {
	t.Helper()
	ok := evalValue[bool](t, ctx, `(() => {
		for (const key of Object.keys(window.__sectionMutations || {})) {
			window.__sectionMutations[key] = 0;
		}
		return true;
	})()`)
	if !ok {
		t.Fatal("failed to reset section mutation counts")
	}
}

type unchangedRenderState struct {
	Create        int            `json:"create"`
	Clone         int            `json:"clone"`
	Mutations     map[string]int `json:"mutations"`
	SameWaiting   bool           `json:"sameWaiting"`
	SameAnomaly   bool           `json:"sameAnomaly"`
	SameTask      bool           `json:"sameTask"`
	SameBoard     bool           `json:"sameBoard"`
	SameCard      bool           `json:"sameCard"`
	SameSession   bool           `json:"sameSession"`
	SameDecision  bool           `json:"sameDecision"`
	SameStats     bool           `json:"sameStats"`
	SameChart     bool           `json:"sameChart"`
	SameSegment   bool           `json:"sameSegment"`
	SameBreakdown bool           `json:"sameBreakdown"`
	SameBodies    bool           `json:"sameBodies"`
	SegmentTitle  string         `json:"segmentTitle"`
	BreakdownText string         `json:"breakdownText"`
}

// TestRenderSkipsUnchangedSectionsAndReusesNodes checks that advancing now
// without changing any displayed duration performs zero DOM mutations and no
// node creation or cloning, preserving every rendered node and tooltip.
func TestRenderSkipsUnchangedSectionsAndReusesNodes(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	installSectionMutationObservers(t, ctx)
	if !evalValue[bool](t, ctx, `(() => {
		window.__renderRefs = {
			waiting: document.querySelector('#needs .waiting-item'),
			anomaly: document.querySelector('#anomalies .anomaly'),
			task: document.querySelector('#tasks details[data-key="task:example/app:9"]'),
			board: document.querySelector('#units .units-board'),
			card: document.querySelector('#units .unit-card[data-id="12"]'),
			session: document.querySelector('#sessions .session-card'),
			decision: document.querySelector('#decisions details[data-key="decision:example/app:9"]'),
			stats: document.querySelector('#stats article.stats'),
			chart: document.querySelector('#stats .stat-chart'),
			segment: document.querySelector('#tasks details[data-key="task:example/app:9"] .progress-segment'),
			breakdown: document.querySelector('#tasks details[data-key="task:example/app:9"] .progress-breakdown'),
			bodies: Array.from(document.querySelectorAll('main > section > [data-section-body]')),
		};
		window.__createCount = 0;
		window.__cloneCount = 0;
		window.__origCreateElement = document.createElement.bind(document);
		window.__origCloneNode = Node.prototype.cloneNode;
		document.createElement = function (...args) {
			window.__createCount += 1;
			return window.__origCreateElement(...args);
		};
		Node.prototype.cloneNode = function (...args) {
			window.__cloneCount += 1;
			return window.__origCloneNode.apply(this, args);
		};
		return true;
	})()`) {
		t.Fatal("failed to install DOM spies")
	}

	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:00:01+08:00"
	renderValue(t, ctx, doc, "example/app")

	after := evalValue[unchangedRenderState](t, ctx, `(async () => {
		await new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
		const refs = window.__renderRefs;
		const bodies = Array.from(document.querySelectorAll('main > section > [data-section-body]'));
		const segment = document.querySelector('#tasks details[data-key="task:example/app:9"] .progress-segment');
		const breakdown = document.querySelector('#tasks details[data-key="task:example/app:9"] .progress-breakdown');
		const state = {
			create: window.__createCount,
			clone: window.__cloneCount,
			mutations: {},
			sameWaiting: refs.waiting === document.querySelector('#needs .waiting-item'),
			sameAnomaly: refs.anomaly === document.querySelector('#anomalies .anomaly'),
			sameTask: refs.task === document.querySelector('#tasks details[data-key="task:example/app:9"]'),
			sameBoard: refs.board === document.querySelector('#units .units-board'),
			sameCard: refs.card === document.querySelector('#units .unit-card[data-id="12"]'),
			sameSession: refs.session === document.querySelector('#sessions .session-card'),
			sameDecision: refs.decision === document.querySelector('#decisions details[data-key="decision:example/app:9"]'),
			sameStats: refs.stats === document.querySelector('#stats article.stats'),
			sameChart: refs.chart === document.querySelector('#stats .stat-chart'),
			sameSegment: refs.segment === segment,
			sameBreakdown: refs.breakdown === breakdown,
			sameBodies: bodies.every((body, index) => body === refs.bodies[index]),
			segmentTitle: segment ? (segment.getAttribute('title') || '') : '',
			breakdownText: breakdown ? (breakdown.textContent || '') : '',
		};
		for (const key of Object.keys(window.__sectionMutations || {})) {
			state.mutations[key] = window.__sectionMutations[key];
		}
		document.createElement = window.__origCreateElement;
		Node.prototype.cloneNode = window.__origCloneNode;
		return state;
	})()`)
	if after.Create != 0 {
		t.Errorf("unchanged refresh created %d elements, want 0", after.Create)
	}
	if after.Clone != 0 {
		t.Errorf("unchanged refresh cloned %d nodes, want 0", after.Clone)
	}
	for id, count := range after.Mutations {
		if count != 0 {
			t.Errorf("unchanged refresh mutated section %s %d times, want 0", id, count)
		}
	}
	if !after.SameWaiting || !after.SameAnomaly || !after.SameTask || !after.SameBoard || !after.SameCard ||
		!after.SameSession || !after.SameDecision || !after.SameStats || !after.SameChart || !after.SameSegment ||
		!after.SameBreakdown || !after.SameBodies {
		t.Errorf("unchanged refresh replaced nodes: %+v", after)
	}
	if after.SegmentTitle == "" {
		t.Error("progress segment tooltip title was lost after unchanged refresh")
	}
	if after.BreakdownText != "2 Done, 1 Ready to land, 1 In progress, 2 Queued" {
		t.Errorf("progress breakdown text after unchanged refresh = %q", after.BreakdownText)
	}
}

// TestRenderRebuildsOnlySectionsWhoseTimingTextChanges checks that advancing
// now without crossing a displayed duration boundary leaves sections alone, and
// crossing one section's boundary updates only that section.
func TestRenderRebuildsOnlySectionsWhoseTimingTextChanges(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "decision",
			"question": "Question", "context": "Context", "options": []any{},
			"recommendation": "Recommendation", "raised_by": "architect",
			"raised_at": "2026-12-17T07:00:00+08:00", "item": nil,
		}},
		"active": map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{map[string]any{
			"project": "example/app", "id": 3, "kind": "overdue", "item": nil,
			"text": "Anomaly", "since": "2026-12-17T09:59:30+08:00", "recipients": []any{},
		}},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "example/app")
	installSectionMutationObservers(t, ctx)
	if !evalValue[bool](t, ctx, `(() => {
		window.__timingRefs = {
			waiting: document.querySelector('#needs .waiting-item'),
			anomaly: document.querySelector('#anomalies .anomaly'),
		};
		return true;
	})()`) {
		t.Fatal("failed to capture timing section nodes")
	}

	data["now"] = "2026-12-17T10:00:40+08:00"
	renderValue(t, ctx, data, "example/app")
	anomalyCounts := sectionMutationCounts(t, ctx)
	if anomalyCounts["anomalies"] == 0 {
		t.Error("crossing the anomaly duration boundary should update the anomalies section")
	}
	for _, id := range []string{"needs", "tasks", "units", "sessions", "decisions", "stats"} {
		if anomalyCounts[id] != 0 {
			t.Errorf("advancing without a %s duration change mutated it %d times", id, anomalyCounts[id])
		}
	}
	if got := queryText(t, ctx, `#anomalies .anomaly .since`); got != "discovered 1 minute ago" {
		t.Errorf("anomaly duration = %q, want discovered 1 minute ago", got)
	}
	if got := queryText(t, ctx, `#needs .waiting-item .waited`); got != "3 hours" {
		t.Errorf("waiting duration = %q, want 3 hours", got)
	}
	if !evalValue[bool](t, ctx, `window.__timingRefs.waiting === document.querySelector('#needs .waiting-item')`) {
		t.Error("unchanged needs item was replaced when its timing text did not change")
	}
	if !evalValue[bool](t, ctx, `window.__timingRefs.anomaly === document.querySelector('#anomalies .anomaly')`) {
		t.Error("changed anomaly item was replaced instead of updated in place")
	}

	resetSectionMutationCounts(t, ctx)
	data["now"] = "2026-12-17T10:01:00+08:00"
	renderValue(t, ctx, data, "example/app")
	waitingCounts := sectionMutationCounts(t, ctx)
	if waitingCounts["needs"] == 0 {
		t.Error("crossing the waiting duration boundary should update the needs section")
	}
	for _, id := range []string{"anomalies", "tasks", "units", "sessions", "decisions", "stats"} {
		if waitingCounts[id] != 0 {
			t.Errorf("crossing the waiting boundary mutated %s %d times", id, waitingCounts[id])
		}
	}
	if got := queryText(t, ctx, `#needs .waiting-item .waited`); got != "3 hours 1 minute" {
		t.Errorf("waiting duration = %q, want 3 hours 1 minute", got)
	}
	if got := queryText(t, ctx, `#anomalies .anomaly .since`); got != "discovered 1 minute ago" {
		t.Errorf("anomaly duration = %q, want unchanged discovered 1 minute ago", got)
	}
}

type singleCardChangeState struct {
	BoardSame       bool            `json:"boardSame"`
	BoardScrollKey  string          `json:"boardScrollKey"`
	BoardScrollLeft float64         `json:"boardScrollLeft"`
	ColumnsSame     bool            `json:"columnsSame"`
	CardsSame       map[string]bool `json:"cardsSame"`
	ChangedTitle    string          `json:"changedTitle"`
	OpenCard        bool            `json:"openCard"`
	OpenCardHidden  bool            `json:"openCardHidden"`
	ActiveFocus     string          `json:"activeFocus"`
	Selection       string          `json:"selection"`
	OtherSame       bool            `json:"otherSame"`
	Mutations       map[string]int  `json:"mutations"`
}

// TestRenderUpdatesOnlyChangedUnitCardAndPreservesState checks that changing a
// single unit card keeps the board, columns, other cards, other sections,
// internal scroll, open card details, focus and selection intact.
func TestRenderUpdatesOnlyChangedUnitCardAndPreservesState(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	expandUnitColumn(t, ctx, "ready-to-land")
	expandUnitCard(t, ctx, `#units .unit-card[data-id="18"]`)
	installSectionMutationObservers(t, ctx)
	before := evalValue[struct {
		ScrollLeft float64  `json:"scrollLeft"`
		ScrollY    float64  `json:"scrollY"`
		ActiveKey  string   `json:"activeKey"`
		Selected   string   `json:"selected"`
		Open       bool     `json:"open"`
		CardKeys   []string `json:"cardKeys"`
	}](t, ctx, `(() => {
		window.__board = document.querySelector('#units .units-board');
		window.__columns = new Map(Array.from(document.querySelectorAll('#units .unit-column'))
			.map((column) => [column.dataset.column || '', column]));
		window.__cards = new Map(Array.from(document.querySelectorAll('#units .unit-card'))
			.map((card) => [card.dataset.renderKey || '', card]));
		window.__otherBodies = Array.from(document.querySelectorAll('main > section'))
			.filter((section) => section.id !== 'units')
			.map((section) => section.querySelector('[data-section-body]').firstElementChild);
		if (window.__board) {
			window.__board.scrollLeft = 120;
		}
		const unitsSection = document.getElementById('units');
		if (unitsSection) {
			window.scrollTo(0, unitsSection.getBoundingClientRect().top + window.scrollY);
		}
		const link = document.querySelector('#units .unit-card[data-id="12"] .issue-link');
		if (link) link.focus();
		const title = document.querySelector('#units .unit-card[data-id="12"] .title');
		let selected = '';
		if (title && title.firstChild) {
			const range = document.createRange();
			range.setStart(title.firstChild, 0);
			range.setEnd(title.firstChild, Math.min(4, title.firstChild.textContent.length));
			const selection = window.getSelection();
			selection.removeAllRanges();
			selection.addRange(range);
			selected = selection.toString();
		}
		const toggle = document.querySelector('#units .unit-card[data-id="18"] .unit-toggle');
		const details = toggle ? document.getElementById(toggle.getAttribute('aria-controls') || '') : null;
		return {
			scrollLeft: window.__board ? window.__board.scrollLeft : 0,
			scrollY: window.scrollY,
			activeKey: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			selected,
			open: Boolean(toggle && toggle.getAttribute('aria-expanded') === 'true' && details && !details.hidden),
			cardKeys: Array.from(window.__cards.keys()),
		};
	})()`)
	if before.ScrollLeft <= 0 {
		t.Fatalf("units board did not scroll horizontally, scrollLeft = %v", before.ScrollLeft)
	}
	if before.Selected == "" {
		t.Fatal("no card title text was selected")
	}
	if !before.Open {
		t.Fatal("unit card was not expanded")
	}
	if before.ActiveKey != "unit-link:unit:active:example/app:12" {
		t.Fatalf("focused link key = %q, want unit card link", before.ActiveKey)
	}

	doc := sampleDocument(t, "walkthrough")
	finished := doc["finished"].([]any)
	finished[0].(map[string]any)["item"].(map[string]any)["title"] = "Changed finished card"
	renderValue(t, ctx, doc, "example/app")

	after := evalValue[singleCardChangeState](t, ctx, `(async () => {
		await new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
		const columns = Array.from(document.querySelectorAll('#units .unit-column'));
		const cards = Array.from(document.querySelectorAll('#units .unit-card'));
		const sameCards = {};
		for (const card of cards) {
			const key = card.dataset.renderKey || '';
			sameCards[key] = window.__cards.get(key) === card;
		}
		const toggle = document.querySelector('#units .unit-card[data-id="18"] .unit-toggle');
		const details = toggle ? document.getElementById(toggle.getAttribute('aria-controls') || '') : null;
		const otherBodies = Array.from(document.querySelectorAll('main > section'))
			.filter((section) => section.id !== 'units')
			.map((section) => section.querySelector('[data-section-body]').firstElementChild);
		const state = {
			boardSame: window.__board === document.querySelector('#units .units-board'),
			boardScrollKey: (document.querySelector('#units .units-board') || {dataset: {}}).dataset.scrollKey || '',
			boardScrollLeft: (document.querySelector('#units .units-board') || {}).scrollLeft || 0,
			columnsSame: columns.length === window.__columns.size && columns.every((column) =>
				window.__columns.get(column.dataset.column || '') === column),
			cardsSame: sameCards,
			changedTitle: (document.querySelector('#units .unit-card[data-id="13"] .title') || {}).textContent || '',
			openCard: Boolean(toggle && toggle.getAttribute('aria-expanded') === 'true'),
			openCardHidden: details ? details.hidden : true,
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			selection: window.getSelection().toString(),
			otherSame: otherBodies.every((body, index) => body === window.__otherBodies[index]),
			mutations: Object.assign({}, window.__sectionMutations || {}),
		};
		return state;
	})()`)
	if !after.BoardSame || !after.ColumnsSame || !after.OtherSame {
		t.Errorf("single card change replaced stable containers: board=%v columns=%v other=%v",
			after.BoardSame, after.ColumnsSame, after.OtherSame)
	}
	for key, same := range after.CardsSame {
		if !same {
			t.Errorf("unit card %s was replaced after another card changed", key)
		}
	}
	for _, key := range before.CardKeys {
		if _, ok := after.CardsSame[key]; !ok {
			t.Errorf("unit card %s disappeared after refresh", key)
		}
	}
	if after.ChangedTitle != "Changed finished card" {
		t.Errorf("changed card title = %q, want Changed finished card", after.ChangedTitle)
	}
	if after.BoardScrollKey != "units-board" {
		t.Errorf("units board scroll key = %q, want units-board", after.BoardScrollKey)
	}
	if math.Abs(after.BoardScrollLeft-before.ScrollLeft) > 0.5 {
		t.Errorf("units board scrollLeft = %v, want %v", after.BoardScrollLeft, before.ScrollLeft)
	}
	if !after.OpenCard || after.OpenCardHidden {
		t.Errorf("expanded unit card state = open %v hidden %v, want open and visible", after.OpenCard, after.OpenCardHidden)
	}
	if after.ActiveFocus != before.ActiveKey {
		t.Errorf("focus after card change = %q, want %q", after.ActiveFocus, before.ActiveKey)
	}
	if after.Selection != before.Selected {
		t.Errorf("selection after card change = %q, want %q", after.Selection, before.Selected)
	}
	for id, count := range after.Mutations {
		if id != "units" && count != 0 {
			t.Errorf("single card change mutated section %s %d times, want 0", id, count)
		}
	}
	if after.Mutations["units"] == 0 {
		t.Error("single card change did not update the units section")
	}
	if scrollY := evalValue[float64](t, ctx, `window.scrollY`); math.Abs(scrollY-before.ScrollY) > 1 {
		t.Errorf("window scrollY after card change = %v, want %v", scrollY, before.ScrollY)
	}
}

type focusKeyState struct {
	Keys          []string `json:"keys"`
	Missing       []string `json:"missing"`
	Nonempty      bool     `json:"nonempty"`
	Unique        bool     `json:"unique"`
	MissingRender []string `json:"missingRender"`
}

func readFocusKeyState(t *testing.T, ctx context.Context) focusKeyState {
	t.Helper()
	return evalValue[focusKeyState](t, ctx, `(() => {
		const nodes = Array.from(document.querySelectorAll('[data-focus-key]'));
		const keys = nodes.map((node) => node.dataset.focusKey || '');
		const interactive = Array.from(document.querySelectorAll('main a, main button, main summary'));
		const selectors = [
			'#needs .waiting-item',
			'#anomalies .anomaly',
			'#tasks details.task-row',
			'#units .unit-column',
			'#units .unit-card',
			'#sessions .session-card',
			'#decisions details.decision-row',
			'#stats article.stats',
			'#stats .stat-chart',
		];
		const missingRender = [];
		for (const selector of selectors) {
			for (const node of document.querySelectorAll(selector)) {
				if (!node.getAttribute('data-render-key')) {
					missingRender.push(selector);
				}
			}
		}
		return {
			keys,
			missing: interactive
				.filter((node) => !(node.dataset.focusKey || ''))
				.map((node) => node.tagName + ':' + (node.textContent || '').trim().slice(0, 24)),
			nonempty: keys.every((key) => key.length > 0),
			unique: new Set(keys).size === keys.length,
			missingRender,
		};
	})()`)
}

// TestRenderFocusKeysUniqueAndPreservedAcrossUpdates checks that every
// interactive element has a unique focus key, repeated items carry render keys,
// focus survives a card moving between columns, and removing a focused item
// does not throw.
func TestRenderFocusKeysUniqueAndPreservedAcrossUpdates(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	state := readFocusKeyState(t, ctx)
	if !state.Nonempty || !state.Unique {
		t.Errorf("focus keys invalid: nonempty=%v unique=%v duplicate or empty keys", state.Nonempty, state.Unique)
	}
	if len(state.Missing) != 0 {
		t.Errorf("interactive elements without focus keys: %v", state.Missing)
	}
	if len(state.MissingRender) != 0 {
		t.Errorf("repeated items without render keys: %v", state.MissingRender)
	}
	wantKeys := []string{
		"section-toggle:needs",
		"section-toggle:anomalies",
		"section-toggle:tasks",
		"section-toggle:decisions",
		"task:example/app:9",
		"units-without-task",
		"task-link:task:example/app:9",
		"task-unit-link:task:example/app:9:example/app:12",
		"task-unit-link:units-without-task:example/app:21",
		"unit-toggle:unit:active:example/app:21",
		"unit-link:unit:active:example/app:21",
		"unit-link:unit:active:example/app:12",
		"unit-task:unit:active:example/app:12",
		"unit-blocked:unit:active:example/app:18:0",
		"decision:example/app:10",
		"stats-method:example/app",
		"chart:example/app:phase:unit:started..submitted",
		"chart:example/app:tokens",
	}
	keySet := map[string]bool{}
	for _, key := range state.Keys {
		keySet[key] = true
	}
	for _, key := range wantKeys {
		if !keySet[key] {
			t.Errorf("missing focus key %q", key)
		}
	}

	doc := sampleDocument(t, "walkthrough")
	active := doc["active"].(map[string]any)
	activeUnits := active["units"].([]any)
	activeUnits[0].(map[string]any)["item"].(map[string]any)["status"] = "Submitted"
	renderValue(t, ctx, doc, "example/app")
	moved := evalValue[struct {
		ActiveFocus string `json:"activeFocus"`
		CardColumn  string `json:"cardColumn"`
	}](t, ctx, `(() => {
		const card = document.querySelector('#units .unit-card[data-id="21"]');
		return {
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			cardColumn: card ? (card.closest('.unit-column').dataset.column || '') : '',
		};
	})()`)
	// The card move happens after focusing its link in the next step.
	if moved.CardColumn != "in-review" {
		t.Errorf("moved card column = %q, want in-review", moved.CardColumn)
	}
	expandUnitColumn(t, ctx, "in-review")
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#units .unit-card[data-id="21"] .issue-link');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`) {
		t.Fatal("failed to focus moved unit card link")
	}
	activeUnits[0].(map[string]any)["item"].(map[string]any)["status"] = "In progress"
	renderValue(t, ctx, doc, "example/app")
	if got := evalValue[string](t, ctx, `document.activeElement && document.activeElement.dataset
		? (document.activeElement.dataset.focusKey || '') : ''`); got != "unit-link:unit:active:example/app:21" {
		t.Errorf("focus after card moved column = %q, want unit card link key", got)
	}
	state = readFocusKeyState(t, ctx)
	if !state.Nonempty || !state.Unique || len(state.Missing) != 0 {
		t.Errorf("focus keys after update invalid: %+v", state)
	}

	active["units"] = []any{}
	renderValue(t, ctx, doc, "example/app")
	afterRemoval := evalValue[struct {
		ActiveFocus string `json:"activeFocus"`
		Tag         string `json:"tag"`
	}](t, ctx, `(() => {
		const active = document.activeElement;
		return {
			activeFocus: active && active.dataset ? (active.dataset.focusKey || '') : '',
			tag: active ? active.tagName : '',
		};
	})()`)
	if afterRemoval.ActiveFocus != "" || afterRemoval.Tag != "BODY" {
		t.Errorf("focus after focused item was removed = tag %q key %q, want body with no focus key",
			afterRemoval.Tag, afterRemoval.ActiveFocus)
	}
}

// TestRenderFailureKeepsSectionsUnchanged checks that a failure while building
// a later section's candidate leaves every live section, open state, focus and
// scroll position untouched.
func TestRenderFailureKeepsSectionsUnchanged(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 400)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	renderSample(t, ctx, "walkthrough", "example/app")
	expandSection(t, ctx, "needs")
	expandSection(t, ctx, "tasks")
	expandSection(t, ctx, "decisions")
	expandUnitCard(t, ctx, `#units .unit-card[data-id="18"]`)
	before := evalValue[struct {
		Sections  []string `json:"sections"`
		Hidden    []bool   `json:"hidden"`
		OpenKeys  []string `json:"openKeys"`
		CardOpen  []string `json:"cardOpen"`
		FocusKey  string   `json:"focusKey"`
		ScrollY   float64  `json:"scrollY"`
		BoardLeft float64  `json:"boardLeft"`
	}](t, ctx, `(() => {
		const board = document.querySelector('#units .units-board');
		if (board) board.scrollLeft = 60;
		window.scrollTo(0, 120);
		const summary = document.querySelector('#tasks details[data-key="task:example/app:9"] > summary');
		if (summary) summary.focus();
		window.__failedBoard = board;
		return {
			sections: Array.from(document.querySelectorAll('main > section')).map((section) => section.innerHTML),
			hidden: Array.from(document.querySelectorAll('main > section')).map((section) => section.hidden),
			openKeys: Array.from(document.querySelectorAll('main section details[data-key]'))
				.filter((details) => details.open).map((details) => details.dataset.key || ''),
			cardOpen: Array.from(document.querySelectorAll('#units [data-unit-details]'))
				.filter((details) => !details.hidden).map((details) => details.dataset.unitKey || ''),
			focusKey: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			scrollY: window.scrollY,
			boardLeft: board ? board.scrollLeft : 0,
		};
	})()`)
	if before.FocusKey != "task:example/app:9" {
		t.Fatalf("focused task summary key = %q", before.FocusKey)
	}
	if before.ScrollY <= 0 {
		t.Fatalf("page did not scroll, scrollY = %v", before.ScrollY)
	}
	if before.BoardLeft <= 0 {
		t.Fatalf("units board did not scroll, scrollLeft = %v", before.BoardLeft)
	}

	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:06:00+08:00"
	doc["waiting"].([]any)[0].(map[string]any)["question"] = "Changed before failure"
	doc["anomalies"].([]any)[0].(map[string]any)["text"] = "Changed anomaly before failure"
	doc["decisions"].([]any)[0].(map[string]any)["question"] = "Changed decision before failure"
	doc["stats"].([]any)[0].(map[string]any)["tokens"].(map[string]any)["sum"] = 999999
	dataLiteral := jsLiteral(string(marshalDocument(t, doc)))
	expr := `(async () => {
		const original = document.getElementById.bind(document);
		document.getElementById = function (id) {
			if (id === 'sessions') throw new Error('candidate failed');
			return original(id);
		};
		let message = '';
		try {
			await window.__render(JSON.parse(` + dataLiteral + `), 'example/app');
		} catch (error) {
			message = String(error && error.message ? error.message : error);
		} finally {
			document.getElementById = original;
		}
		return message;
	})()`
	message := evalValue[string](t, ctx, expr)
	if !strings.Contains(message, "candidate failed") {
		t.Fatalf("render failure message = %q, want candidate failed", message)
	}

	after := evalValue[struct {
		Sections  []string `json:"sections"`
		Hidden    []bool   `json:"hidden"`
		OpenKeys  []string `json:"openKeys"`
		CardOpen  []string `json:"cardOpen"`
		FocusKey  string   `json:"focusKey"`
		ScrollY   float64  `json:"scrollY"`
		BoardLeft float64  `json:"boardLeft"`
		BoardSame bool     `json:"boardSame"`
	}](t, ctx, `(() => {
		const board = document.querySelector('#units .units-board');
		return {
			sections: Array.from(document.querySelectorAll('main > section')).map((section) => section.innerHTML),
			hidden: Array.from(document.querySelectorAll('main > section')).map((section) => section.hidden),
			openKeys: Array.from(document.querySelectorAll('main section details[data-key]'))
				.filter((details) => details.open).map((details) => details.dataset.key || ''),
			cardOpen: Array.from(document.querySelectorAll('#units [data-unit-details]'))
				.filter((details) => !details.hidden).map((details) => details.dataset.unitKey || ''),
			focusKey: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			scrollY: window.scrollY,
			boardLeft: board ? board.scrollLeft : 0,
			boardSame: board === window.__failedBoard,
		};
	})()`)
	if !slices.Equal(after.Sections, before.Sections) {
		t.Error("failed render changed section HTML")
	}
	if !slices.Equal(after.Hidden, before.Hidden) {
		t.Errorf("failed render changed section hidden states: %v, want %v", after.Hidden, before.Hidden)
	}
	if !slices.Equal(after.OpenKeys, before.OpenKeys) {
		t.Errorf("failed render changed open details: %v, want %v", after.OpenKeys, before.OpenKeys)
	}
	if !slices.Equal(after.CardOpen, before.CardOpen) {
		t.Errorf("failed render changed open unit cards: %v, want %v", after.CardOpen, before.CardOpen)
	}
	if after.FocusKey != before.FocusKey {
		t.Errorf("failed render changed focus from %q to %q", before.FocusKey, after.FocusKey)
	}
	if math.Abs(after.ScrollY-before.ScrollY) > 1 {
		t.Errorf("failed render changed scrollY from %v to %v", before.ScrollY, after.ScrollY)
	}
	if !after.BoardSame || math.Abs(after.BoardLeft-before.BoardLeft) > 0.5 {
		t.Errorf("failed render changed units board: same=%v scrollLeft=%v want %v",
			after.BoardSame, after.BoardLeft, before.BoardLeft)
	}
}

// TestRenderUpdatesOpenChartDetailsInPlace checks that refreshed chart data
// updates the open chart table rows while keeping the details element, open
// state and focused summary in place.
func TestRenderUpdatesOpenChartDetailsInPlace(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	before := evalValue[struct {
		Open     bool   `json:"open"`
		FocusKey string `json:"focusKey"`
		LastRow  string `json:"lastRow"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		if (!details) return { open: false, focusKey: '', lastRow: '' };
		window.__openChartDetails = details;
		details.open = true;
		const summary = details.querySelector(':scope > summary');
		if (summary) summary.focus();
		const rows = details.querySelectorAll('tbody tr');
		const last = rows.length ? rows[rows.length - 1] : null;
		return {
			open: details.open,
			focusKey: summary ? (summary.dataset.focusKey || '') : '',
			lastRow: last ? last.textContent : '',
		};
	})()`)
	if !before.Open || before.FocusKey != "chart:example/app:tokens" {
		t.Fatalf("chart details before update = %+v", before)
	}
	if before.LastRow != "2026-12-1710,0005,0002,0003,0000" {
		t.Fatalf("chart last row before update = %q, want 2026-12-1710,0005,0002,0003,0000", before.LastRow)
	}

	doc := sampleDocument(t, "walkthrough")
	stats := doc["stats"].([]any)
	entry := stats[0].(map[string]any)
	tokens := entry["tokens"].(map[string]any)
	tokens["sum"] = float64(17000)
	trend := tokens["trend"].([]any)
	lastPoint := trend[len(trend)-1].(map[string]any)
	lastPoint["sum"] = float64(7000)
	renderValue(t, ctx, doc, "example/app")

	after := evalValue[struct {
		Same     bool   `json:"same"`
		Open     bool   `json:"open"`
		FocusKey string `json:"focusKey"`
		LastRow  string `json:"lastRow"`
		Total    string `json:"total"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		const rows = details ? details.querySelectorAll('tbody tr') : [];
		const last = rows.length ? rows[rows.length - 1] : null;
		const total = document.querySelector('#stats [data-card="tokens"] .stat-value');
		return {
			same: details === window.__openChartDetails,
			open: Boolean(details && details.open),
			focusKey: summary ? (summary.dataset.focusKey || '') : '',
			lastRow: last ? last.textContent : '',
			total: total ? total.textContent : '',
		};
	})()`)
	if !after.Same {
		t.Error("open chart details element was replaced when its content changed")
	}
	if !after.Open {
		t.Error("open chart details closed after refresh")
	}
	if after.FocusKey != before.FocusKey {
		t.Errorf("chart summary focus key = %q, want %q", after.FocusKey, before.FocusKey)
	}
	if after.LastRow != "2026-12-177,0005,0002,0003,0000" {
		t.Errorf("chart last row after refresh = %q, want 2026-12-177,0005,0002,0003,0000", after.LastRow)
	}
	if after.Total != "17K tokens" {
		t.Errorf("token total after refresh = %q, want 17K tokens", after.Total)
	}
}
