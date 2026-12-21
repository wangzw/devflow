package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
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
		"example/app", "Decision needed", "Deploy to the test environment?",
		"Unit 19 has passed local checks", "Deploy to the test environment", "Check locally only",
		"Unit 19", "3 hours",
	} {
		assertContains(t, waiting, want, "Needs you")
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
		"Waiting for an answer from architect: Which deployment environment?, 20 minutes",
	} {
		assertContains(t, task, want, "Task 9")
	}
	assertNotContains(t, task, "example/app#9", "Task 9 single-project issue")
	assertNotContains(t, task, "6 units, 2 landed", "Task 9 summary prose")
	if got := queryText(t, ctx, `#tasks details[data-key="task:example/app:9"] > summary .badge.blocked-count`); got != "2 blocked" {
		t.Errorf("Task 9 blocked count = %q, want 2 blocked", got)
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
	assertContains(t, queryText(t, ctx, "#anomalies"), "These anomalies are handled by agent sessions, not by you.", "Agent anomalies")

	stats := queryText(t, ctx, `#stats [data-project="example/app"]`)
	for _, want := range []string{
		"example/app", "Time per phase", "Unit (In progress → Submitted)", "median 1 hour, 12 times",
		"Unit (Submitted → Approved)", "Unit (Submitted → Returned)",
		"Returns", "3 times", "CI duration", "median 10 minutes, 20 times",
		"Token usage", "120000", "Input", "60000", "Output", "20000",
		"Cache read", "30000", "Cache creation", "10000",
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
		"task #9", "ended 18 hours 15 minutes ago",
	} {
		assertContains(t, finished, want, "Done, last 7 days")
	}
	assertNotContains(t, finished, "2026-12-16 15:45:00", "Done, last 7 days")
	assertContains(t, queryText(t, ctx, "#units .top-blockers"), "Top blockers (2)", "Top blockers")
	assertContains(t, queryText(t, ctx, "#units .top-blockers-list"), "#17", "Top blockers")
	assertContains(t, queryText(t, ctx, "#units .top-blockers-list"), "Statistics trend chart", "Top blockers")
	assertContains(t, queryText(t, ctx, "#units .top-blockers-list"), "Waiting for a decision: Deploy to the test environment?", "Top blockers")

	decision := queryText(t, ctx, `#decisions details[data-id="9"]`)
	for _, want := range []string{
		"What should the statistics trend chart be drawn with?", "Decided by", "Agent",
		"Inline SVG", "Canvas", "Reason", "It also needs no extra dependencies.",
		"How to undo", "Switch back to Canvas and rewrite trend.js.",
		"Recorded by", "architect", "2026-12-17 00:00:00 UTC+00:00", "Unit 17",
	} {
		assertContains(t, decision, want, "Decisions")
	}
	assertNotContains(t, decision, "2026-12-17 08:00:00", "Decisions")
	serviceDecision := queryText(t, ctx, `#decisions details[data-id="8"]`)
	for _, want := range []string{"Decided by", "Agent", "service", "No item"} {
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
	for _, want := range []string{"Boarded", "engineer-1", "40 minutes, usual 45 minutes"} {
		assertContains(t, card, want, "boarded unit card")
	}
	for _, forbidden := range []string{"merge train", "queue", "check result", "merge-train"} {
		assertNotContains(t, card, forbidden, "boarded unit card")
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
		"Waiting because of a conflict with Unit 12 Embed web files example/app#12: Conflicting deployment, 30 minutes",
		"Waiting for an external condition: Waiting for the CI window, 10 minutes",
	}
	if !slices.Equal(unitWaits, wantUnitWaits) {
		t.Errorf("unit waits = %v, want %v", unitWaits, wantUnitWaits)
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
	assertContains(t, anomaliesText, "These anomalies are handled by agent sessions, not by you.", "Agent anomalies note")
	if got := queryText(t, ctx, "#anomalies .anomalies-note"); got != "These anomalies are handled by agent sessions, not by you." {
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
		}]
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
	if got := attrTexts(t, ctx, `#anomalies .anomaly[data-id="1"] dt`); !slices.Equal(got, []string{"Item", "Handled by", "Discovered"}) {
		t.Errorf("anomaly field labels = %v, want [Item Handled by Discovered]", got)
	}
	decision := queryText(t, ctx, `#decisions details[data-id="2"]`)
	for _, want := range []string{"Decided by", "Agent", "No options", "No session", "No item", "2026-12-17 01:30:00 UTC+00:00"} {
		assertContains(t, decision, want, "Decisions")
	}
	wantDecisionLabels := []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"}
	if got := attrTexts(t, ctx, `#decisions details[data-id="2"] dt`); !slices.Equal(got, wantDecisionLabels) {
		t.Errorf("decision field labels = %v, want %v", got, wantDecisionLabels)
	}
	assertNotContains(t, decision, "Corrected", "Decisions")
	session := queryText(t, ctx, `#sessions [data-name="engineer-new"]`)
	for _, want := range []string{"Last recorded", "Never", "Name registered", "2026-12-17 01:00:00 UTC+00:00"} {
		assertContains(t, session, want, "Sessions")
	}
	if got := attrTexts(t, ctx, `#sessions [data-name="engineer-new"] dt`); !slices.Equal(got, []string{"Last recorded", "Name registered"}) {
		t.Errorf("session field labels = %v, want [Last recorded Name registered]", got)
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
	for _, want := range []string{"Last recorded", "Never", "Name registered", "2026-12-16 01:00:00 UTC+00:00", "owner of 0", "assignee of 0"} {
		assertContains(t, queryText(t, ctx, off), want, "engineer-off session")
	}
	if got := attrTexts(t, ctx, off+" dt"); !slices.Equal(got, []string{"Last recorded", "Name registered"}) {
		t.Errorf("session field labels = %v, want [Last recorded Name registered]", got)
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
			"text": "offset", "since": tc.since, "recipients": []any{},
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
			"last_recorded": "2026-12-17T09:55:00+08:00",
			"registered_at": "2026-12-16T09:00:00+08:00",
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
	sessions := queryText(t, ctx, "#sessions")
	assertNotContains(t, sessions, "2026-12-17 09:55:00", "sessions local time")
	assertNotContains(t, sessions, "2026-12-16 09:00:00", "sessions local time")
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
	check("Anomalies", "#anomalies .anomaly[data-id]", "id", []string{"9", "4", "6"})
	check("Tasks", "#tasks details.task-row:not(.root-units-row)[data-id]", "id", []string{"8", "3"})
	check("Units without a task", `#tasks details[data-key='units-without-task'] .task-unit[data-id]`, "id", []string{"7", "1"})
	check("Statistics", "#stats [data-project]", "project", []string{"z/proj", "a/proj"})
	expandUnitColumn(t, ctx, "done")
	check("Done, last 7 days", `#units [data-column='done'] .unit-card[data-id]`, "id", []string{"2", "5", "10"})
	check("Decisions", "#decisions details[data-id]", "id", []string{"4", "1"})
	check("Sessions", "#sessions [data-name]", "name", []string{"zeta", "alpha", "mike"})

	gotSections := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("main section")).map(el => el.id)`)
	wantSections := []string{"needs", "anomalies", "tasks", "units", "sessions", "decisions", "stats"}
	if !slices.Equal(gotSections, wantSections) {
		t.Errorf("section order = %v, want %v", gotSections, wantSections)
	}
	for id, want := range map[string]string{"needs": "(3)", "anomalies": "(3)", "tasks": "(3)", "decisions": "(2)"} {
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
// carries its project and shows its project label where the layout displays
// one, while single-project Tasks rows omit the label and shorten same-repo
// issue text.
func TestRenderWritesProjectOnEveryItem(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "")
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}

	items := evalValue[[]projectItemText](t, ctx, `Array.from(document.querySelectorAll(
		'#needs [data-project], #anomalies [data-project], #tasks details.task-row[data-project], #tasks .task-unit[data-project], #decisions details[data-project]'
	)).map(el => {
		let project = null;
		if (el.matches('details.task-row, details.decision-row')) {
			project = el.querySelector(':scope > summary > .project');
		} else {
			project = el.querySelector(':scope > .meta > .project');
		}
		return { project: el.dataset.project || '', text: project ? project.textContent : null };
	})`)
	assertOwnProject(t, "section items", items)

	stats := evalValue[[]projectItemText](t, ctx, `Array.from(document.querySelectorAll('#stats [data-project]')).map(el => {
		const project = el.querySelector('.stats-project');
		return { project: el.dataset.project || '', text: project ? project.textContent : null };
	})`)
	assertOwnProject(t, "Statistics", stats)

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
	wantDecisionLabels := []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"}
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
	if got := attrTexts(t, ctx, `#anomalies .anomaly[data-id="3"] dt`); !slices.Equal(got, []string{"Item", "Handled by", "Discovered"}) {
		t.Errorf("anomaly field labels = %v, want [Item Handled by Discovered]", got)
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

	checkLabels(1, []string{"Question", "Choice", "Decided by", "Recorded by", "Item"})
	checkText(1, ".decided-by", "User")
	checkText(1, ".by", "architect-a")
	checkText(1, ".at", "2026-12-17 00:00:00 UTC+00:00")
	article1 := queryText(t, ctx, `#decisions details[data-id="1"]`)
	for _, unwanted := range []string{"Options", "Reason", "How to undo", "No options", "None"} {
		assertNotContains(t, article1, unwanted, "decision 1")
	}
	assertNoCorrected(1)

	checkLabels(2, []string{"Question", "Options", "Choice", "Decided by", "Recorded by", "Item"})
	checkText(2, ".decided-by", "User")
	if got := attrTexts(t, ctx, `#decisions details[data-id="2"] .options li`); !slices.Equal(got, []string{"Deploy", "Wait"}) {
		t.Errorf("decision 2 options = %v, want [Deploy Wait]", got)
	}
	article2 := queryText(t, ctx, `#decisions details[data-id="2"]`)
	assertNotContains(t, article2, "Reason", "decision 2")
	assertNotContains(t, article2, "How to undo", "decision 2")
	assertNotContains(t, article2, "No options", "decision 2")
	assertNoCorrected(2)

	checkLabels(3, []string{"Question", "Choice", "Reason", "Decided by", "Recorded by", "Item"})
	checkText(3, ".decided-by", "User")
	checkText(3, ".reason", "Only a reason")
	article3 := queryText(t, ctx, `#decisions details[data-id="3"]`)
	assertNotContains(t, article3, "Options", "decision 3")
	assertNotContains(t, article3, "How to undo", "decision 3")
	assertNoCorrected(3)

	checkLabels(4, []string{"Question", "Choice", "How to undo", "Decided by", "Recorded by", "Item"})
	checkText(4, ".decided-by", "User")
	checkText(4, ".undo", "Revert it")
	article4 := queryText(t, ctx, `#decisions details[data-id="4"]`)
	assertNotContains(t, article4, "Options", "decision 4")
	assertNotContains(t, article4, "Reason", "decision 4")
	assertNoCorrected(4)

	checkLabels(5, []string{"Question", "Choice", "Decided by", "Recorded by", "Item"})
	checkText(5, ".decided-by", "User")
	checkText(5, ".corrected-at", "2026-12-17 01:30:00 UTC+00:00")
	checkText(5, ".corrected-indicator", "corrected 2026-12-17 01:30:00 UTC+00:00")

	checkLabels(6, []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"})
	checkText(6, ".decided-by", "Agent")
	checkText(6, ".options-wrap", "No options")
	checkText(6, ".reason", "None")
	checkText(6, ".undo", "None")
	assertNoCorrected(6)

	checkLabels(7, []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"})
	checkText(7, ".decided-by", "Agent")
	checkText(7, ".by", "service")
	checkText(7, ".corrected-at", "2026-12-17 02:05:00 UTC+00:00")

	checkLabels(8, []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"})
	checkText(8, ".decided-by", "Agent")
	checkText(8, ".by", "No session")
	assertNoCorrected(8)

	checkLabels(9, []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"})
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
	if len(wantHeadings) != 7 {
		t.Fatalf("index.html has %d headings, want 7", len(wantHeadings))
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
		if len(states) != 7 {
			t.Errorf("%s: section count = %d, want 7", sampleName, len(states))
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
	check("walkthrough", map[string]string{"needs": "(1)", "anomalies": "(1)", "tasks": "(2)", "decisions": "(4)"})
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
		"anomalies": "(1)",
		"tasks":     "(2)",
		"decisions": "(4)",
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

type walkthroughStats struct {
	Stats []struct {
		Project string `json:"project"`
		Phases  []struct {
			Kind          string  `json:"kind"`
			Name          string  `json:"name"`
			From          string  `json:"from"`
			FromLabel     string  `json:"from_label"`
			To            string  `json:"to"`
			ToLabel       string  `json:"to_label"`
			MedianSeconds float64 `json:"median_seconds"`
			Trend         []struct {
				Date          string  `json:"date"`
				MedianSeconds float64 `json:"median_seconds"`
			} `json:"trend"`
		} `json:"phases"`
		Returned struct {
			Trend []struct {
				Date  string  `json:"date"`
				Count float64 `json:"count"`
			} `json:"trend"`
		} `json:"returned"`
		CI struct {
			Trend []struct {
				Date          string  `json:"date"`
				MedianSeconds float64 `json:"median_seconds"`
			} `json:"trend"`
		} `json:"ci"`
		Tokens struct {
			Trend []struct {
				Date string  `json:"date"`
				Sum  float64 `json:"sum"`
			} `json:"trend"`
		} `json:"tokens"`
	} `json:"stats"`
}

type renderedChart struct {
	Aria   string   `json:"aria"`
	Max    string   `json:"max"`
	Dates  []string `json:"dates"`
	Values []string `json:"values"`
	Titles []string `json:"titles"`
}

type expectedChart struct {
	label    string
	duration bool
	dates    []string
	raw      []float64
	display  []string
}

func formatPageDuration(seconds int64) string {
	plural := func(count int64, unit string) string {
		if count == 1 {
			return fmt.Sprintf("%d %s", count, unit)
		}
		return fmt.Sprintf("%d %ss", count, unit)
	}
	if seconds < 60 {
		return "under 1 minute"
	}
	if seconds < 3600 {
		return plural(seconds/60, "minute")
	}
	if seconds < 86400 {
		hours := seconds / 3600
		minutes := (seconds % 3600) / 60
		if minutes == 0 {
			return plural(hours, "hour")
		}
		return plural(hours, "hour") + " " + plural(minutes, "minute")
	}
	days := seconds / 86400
	hours := (seconds % 86400) / 3600
	if hours == 0 {
		return plural(days, "day")
	}
	return plural(days, "day") + " " + plural(hours, "hour")
}

func rawNumber(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// TestRenderPhaseTransitionLabelsAndKeys checks that phase labels include the
// destination, transitions sharing a source stay distinct in labels and chart
// keys, and legacy phase data without the new fields still renders safely.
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

	labels := attrTexts(t, ctx, "#stats .phases .phase .phase-label")
	wantLabels := []string{
		"Unit (In progress → Submitted)",
		"Unit (In progress → Returned)",
		"Unit (Approved)",
		"Unit (Approved → Boarded)",
		"Unit (In progress → submitted)",
	}
	if !slices.Equal(labels, wantLabels) {
		t.Errorf("phase labels = %v, want %v", labels, wantLabels)
	}
	keys := attrValues(t, ctx, "#stats details.trend-details", "key")
	wantKeys := []string{
		"chart:example/app:phase:unit:started..submitted",
		"chart:example/app:phase:unit:started..returned",
		"chart:example/app:phase:unit:approved:2",
		"chart:example/app:phase:unit:approved..boarded",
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
	chartLabels := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('#stats .chart svg')).map((svg) => svg.getAttribute('aria-label') || '')`)
	wantChartParts := []string{
		"Time for Unit (In progress → Submitted)",
		"Time for Unit (In progress → Returned)",
		"Time for Unit (Approved)",
		"Time for Unit (Approved → Boarded)",
	}
	for _, want := range wantChartParts {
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
	assertNoNullish(t, ctx)
}

// TestRenderStatsTrends checks the data and formatting of every statistics
// chart against the walkthrough sample.
func TestRenderStatsTrends(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	var sampleData walkthroughStats
	if err := json.Unmarshal(sample(t, "walkthrough"), &sampleData); err != nil {
		t.Fatalf("failed to parse walkthrough sample: %v", err)
	}
	if len(sampleData.Stats) != 1 {
		t.Fatalf("walkthrough sample has %d statistics groups, want 1", len(sampleData.Stats))
	}
	stat := sampleData.Stats[0]
	kindNames := map[string]string{"task": "Task", "unit": "Unit", "work-item": "Work item"}
	var expected []expectedChart
	for _, phase := range stat.Phases {
		detail := phase.FromLabel
		if phase.ToLabel != "" {
			detail = fmt.Sprintf("%s → %s", phase.FromLabel, phase.ToLabel)
		}
		label := fmt.Sprintf("%s (%s)", kindNames[phase.Kind], detail)
		chart := expectedChart{label: "Time for " + label, duration: true}
		for _, point := range phase.Trend {
			chart.dates = append(chart.dates, point.Date)
			chart.raw = append(chart.raw, point.MedianSeconds)
			chart.display = append(chart.display, formatPageDuration(int64(point.MedianSeconds)))
		}
		expected = append(expected, chart)
	}
	returned := expectedChart{label: "Returns"}
	for _, point := range stat.Returned.Trend {
		returned.dates = append(returned.dates, point.Date)
		returned.raw = append(returned.raw, point.Count)
		returned.display = append(returned.display, rawNumber(point.Count))
	}
	expected = append(expected, returned)
	ci := expectedChart{label: "CI duration", duration: true}
	for _, point := range stat.CI.Trend {
		ci.dates = append(ci.dates, point.Date)
		ci.raw = append(ci.raw, point.MedianSeconds)
		ci.display = append(ci.display, formatPageDuration(int64(point.MedianSeconds)))
	}
	expected = append(expected, ci)
	tokens := expectedChart{label: "Token usage"}
	for _, point := range stat.Tokens.Trend {
		tokens.dates = append(tokens.dates, point.Date)
		tokens.raw = append(tokens.raw, point.Sum)
		tokens.display = append(tokens.display, rawNumber(point.Sum))
	}
	expected = append(expected, tokens)

	charts := evalValue[[]renderedChart](t, ctx, `Array.from(document.querySelectorAll('#stats .chart')).map((chart) => {
		const svg = chart.querySelector('svg');
		if (!svg) return { aria: '', max: '', dates: [], values: [], titles: [] };
		const max = svg.querySelector('.trend-max-label');
		return {
			aria: svg.getAttribute('aria-label') || '',
			max: max ? max.textContent : '',
			dates: Array.from(svg.querySelectorAll('circle')).map((c) => c.getAttribute('data-date') || ''),
			values: Array.from(svg.querySelectorAll('circle')).map((c) => c.getAttribute('data-value') || ''),
			titles: Array.from(svg.querySelectorAll('circle title')).map((t) => t.textContent),
		};
	})`)
	if len(charts) != len(expected) {
		t.Fatalf("statistics has %d charts, want %d", len(charts), len(expected))
	}
	for i, want := range expected {
		got := charts[i]
		if !strings.Contains(got.Aria, want.label) {
			t.Errorf("chart %d aria-label = %q, want it to contain %q", i, got.Aria, want.label)
		}
		if strings.Contains(got.Aria, "after In progress") {
			t.Errorf("chart %d aria-label contains \"after In progress\": %q", i, got.Aria)
		}
		if strings.Count(got.Aria, ":") != 1 {
			t.Errorf("chart %d aria-label has %d colons: %q", i, strings.Count(got.Aria, ":"), got.Aria)
		}
		if !slices.Equal(got.Dates, want.dates) {
			t.Errorf("chart %d (%s) dates = %v, want %v", i, want.label, got.Dates, want.dates)
		}
		wantRaw := make([]string, len(want.raw))
		for j, value := range want.raw {
			wantRaw[j] = rawNumber(value)
		}
		if !slices.Equal(got.Values, wantRaw) {
			t.Errorf("chart %d (%s) data values = %v, want %v", i, want.label, got.Values, wantRaw)
		}
		wantTitles := make([]string, len(want.dates))
		for j := range want.dates {
			wantTitles[j] = want.dates[j] + ": " + want.display[j]
		}
		if !slices.Equal(got.Titles, wantTitles) {
			t.Errorf("chart %d (%s) point titles = %v, want %v", i, want.label, got.Titles, wantTitles)
		}
		if len(want.dates) == 0 {
			if !strings.Contains(got.Aria, "No data") {
				t.Errorf("chart %d (%s) empty data aria-label = %q, should say No data", i, want.label, got.Aria)
			}
			continue
		}
		maxValue := want.raw[0]
		for _, value := range want.raw[1:] {
			if value > maxValue {
				maxValue = value
			}
		}
		wantMax := rawNumber(maxValue)
		if want.duration {
			wantMax = formatPageDuration(int64(maxValue))
		}
		if got.Max != wantMax {
			t.Errorf("chart %d (%s) max value = %q, want %q", i, want.label, got.Max, wantMax)
		}
		last := want.display[len(want.display)-1]
		if !strings.Contains(got.Aria, "latest value "+last) {
			t.Errorf("chart %d (%s) aria-label = %q, should say latest value %q", i, want.label, got.Aria, last)
		}
		if want.duration {
			for _, raw := range wantRaw {
				for _, text := range append(append([]string{}, got.Titles...), got.Max, got.Aria) {
					if strings.Contains(text, raw) {
						t.Errorf("chart %d (%s) displayed text %q contains raw seconds %q", i, want.label, text, raw)
					}
				}
			}
		}
	}
}

// TestRenderReportedContent checks that the Statistics section shows the four
// reported-content figures with their labels, no trend chart, zero values, and
// values that update and stay with their project across refreshes and switches.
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
		if n := countNodes(t, ctx, prefix+" .chart"); n != 0 {
			t.Errorf("%s has %d trend charts, want 0", context, n)
		}
		if n := countNodes(t, ctx, prefix+" svg"); n != 0 {
			t.Errorf("%s has %d SVGs, want 0", context, n)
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
	assertNoNullish(t, ctx)
}

// TestRenderTokenUsageCategories checks that Token usage shows the total and
// the four token categories under their labels and updates on refresh.
func TestRenderTokenUsageCategories(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	assertTokenGroup := func(project string, wantSum string, labels, values []string, context string) {
		t.Helper()
		prefix := fmt.Sprintf(`#stats [data-project=%s] .stat-group`, jsLiteral(project))
		group := evalValue[string](t, ctx, fmt.Sprintf(`(() => {
			const group = Array.from(document.querySelectorAll(%s))
				.find((el) => el.querySelector('h4')?.textContent === 'Token usage');
			return group ? group.textContent : '';
		})()`, jsLiteral(prefix)))
		if group == "" {
			t.Fatalf("%s has no Token usage group", context)
		}
		gotLabels := evalValue[[]string](t, ctx, fmt.Sprintf(`(() => {
			const group = Array.from(document.querySelectorAll(%s))
				.find((el) => el.querySelector('h4')?.textContent === 'Token usage');
			return Array.from(group.querySelectorAll('.token-values dt')).map((el) => el.textContent);
		})()`, jsLiteral(prefix)))
		if !slices.Equal(gotLabels, labels) {
			t.Errorf("%s token labels = %v, want %v", context, gotLabels, labels)
		}
		fields := []string{"input", "output", "cache_read", "cache_creation"}
		var gotValues []string
		for _, field := range fields {
			gotValues = append(gotValues, queryText(t, ctx, fmt.Sprintf(
				`#stats [data-project=%s] .token-values dd[data-field=%s]`, jsLiteral(project), jsLiteral(field))))
		}
		if !slices.Equal(gotValues, values) {
			t.Errorf("%s token values = %v, want %v", context, gotValues, values)
		}
		sum := evalValue[string](t, ctx, fmt.Sprintf(`(() => {
			const group = Array.from(document.querySelectorAll(%s))
				.find((el) => el.querySelector('h4')?.textContent === 'Token usage');
			const value = group ? group.querySelector('.stat-value') : null;
			return value ? value.textContent : '';
		})()`, jsLiteral(prefix)))
		if sum != wantSum {
			t.Errorf("%s token sum = %q, want %q", context, sum, wantSum)
		}
	}
	labels := []string{"Input", "Output", "Cache read", "Cache creation"}

	renderSample(t, ctx, "walkthrough", "example/app")
	assertTokenGroup("example/app", "120000", labels, []string{"60000", "20000", "30000", "10000"}, "walkthrough")

	tokenStatsData := func(project string, sum, input, output, cacheRead, cacheCreation int64) map[string]any {
		return map[string]any{
			"project":          project,
			"phases":           []any{},
			"returned":         map[string]any{"count": 0, "trend": []any{}},
			"ci":               map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":           map[string]any{"sum": sum, "input": input, "output": output, "cache_read": cacheRead, "cache_creation": cacheCreation, "trend": []any{}},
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
			tokenStatsData("z/proj", 0, 0, 0, 0, 0),
			tokenStatsData("a/proj", 100, 10, 20, 30, 40),
		},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
	renderValue(t, ctx, data, "")
	assertTokenGroup("z/proj", "0", labels, []string{"0", "0", "0", "0"}, "zero values")
	assertTokenGroup("a/proj", "100", labels, []string{"10", "20", "30", "40"}, "second project")

	data["stats"] = []any{
		tokenStatsData("z/proj", 7, 1, 2, 3, 1),
		tokenStatsData("a/proj", 250, 100, 50, 60, 40),
	}
	renderValue(t, ctx, data, "")
	assertTokenGroup("z/proj", "7", labels, []string{"1", "2", "3", "1"}, "refreshed project")
	assertTokenGroup("a/proj", "250", labels, []string{"100", "50", "60", "40"}, "refreshed second project")

	data["stats"] = []any{tokenStatsData("a/proj", 5, 5, 0, 0, 0)}
	renderValue(t, ctx, data, "a/proj")
	assertTokenGroup("a/proj", "5", labels, []string{"5", "0", "0", "0"}, "switched project")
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

// TestRenderStatsWithoutCI checks that a missing CI median shows None.
func TestRenderStatsWithoutCI(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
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
	ciValue := evalValue[string](t, ctx, `(() => {
		const group = Array.from(document.querySelectorAll('#stats .stat-group'))
			.find((el) => el.querySelector('h4')?.textContent === 'CI duration');
		const value = group ? group.querySelector('.stat-value') : null;
		return value ? value.textContent : '';
	})()`)
	if ciValue != "None" {
		t.Errorf("CI value with no records = %q, want None", ciValue)
	}
	aria := evalValue[string](t, ctx, `(() => {
		const svg = Array.from(document.querySelectorAll('#stats .chart svg'))
			.find((node) => (node.getAttribute('aria-label') || '').includes('CI duration'));
		return svg ? (svg.getAttribute('aria-label') || '') : '';
	})()`)
	if !strings.Contains(aria, "CI duration") || !strings.Contains(aria, "No data") {
		t.Errorf("CI chart aria-label with no records = %q, should say CI duration and No data", aria)
	}
}

type chartDetailsState struct {
	Present            bool       `json:"present"`
	Open               bool       `json:"open"`
	FocusKey           string     `json:"focusKey"`
	Rows               [][]string `json:"rows"`
	Replaced           bool       `json:"replaced"`
	TokenSum           string     `json:"tokenSum"`
	TrendPresent       bool       `json:"trendPresent"`
	TrendOpen          bool       `json:"trendOpen"`
	TrendOpenByDefault bool       `json:"trendOpenByDefault"`
	TrendTitle         string     `json:"trendTitle"`
	TrendKey           string     `json:"trendKey"`
	TrendReplaced      bool       `json:"trendReplaced"`
}

// TestRenderChartDetailsAccessibleAndPreserved checks that the collapsed
// Trends by day details contains each chart with its own accessible details
// list, and that open state and focus survive a refresh.
func TestRenderChartDetailsAccessibleAndPreserved(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	before := evalValue[chartDetailsState](t, ctx, `(() => {
		const trends = document.querySelector('#stats details.trends');
		if (!trends) return { present: false };
		window.__trendsDetails = trends;
		const trendsSummary = trends.querySelector(':scope > summary');
		const trendOpenByDefault = trends.open;
		const trendTitle = trendsSummary ? trendsSummary.textContent : '';
		const trendKey = trends.dataset.key || '';
		if (trendsSummary) trendsSummary.click();
		const details = document.querySelector('#stats .chart details');
		if (!details) return { present: false, trendPresent: true };
		window.__chartDetails = details;
		const summary = details.querySelector('summary');
		if (!summary) return { present: true, trendPresent: true };
		summary.click();
		summary.focus();
		return {
			present: true,
			open: details.open,
			focusKey: summary.dataset.focusKey || '',
			rows: Array.from(details.querySelectorAll('tbody tr')).map((tr) =>
				Array.from(tr.children).map((td) => td.textContent)),
			trendPresent: true,
			trendOpen: trends.open,
			trendOpenByDefault: trendOpenByDefault,
			trendTitle: trendTitle,
			trendKey: trendKey,
		};
	})()`)
	if !before.TrendPresent {
		t.Fatal("no Trends by day details under Statistics")
	}
	if before.TrendOpenByDefault {
		t.Error("Trends by day details should start collapsed")
	}
	if before.TrendTitle != "Trends by day" {
		t.Errorf("trends details summary = %q, want Trends by day", before.TrendTitle)
	}
	if before.TrendKey != "stats-trends:example/app" {
		t.Errorf("trends details key = %q, want stats-trends:example/app", before.TrendKey)
	}
	if !before.TrendOpen {
		t.Error("Trends by day details did not open")
	}
	if !before.Present {
		t.Fatal("no expandable details under statistics charts")
	}
	if !before.Open {
		t.Error("details.open is false after expanding details")
	}
	if before.FocusKey == "" {
		t.Error("details summary has no data-focus-key; focus cannot be restored after refresh")
	}
	wantRows := [][]string{{"2026-12-15", "55 minutes"}, {"2026-12-16", "1 hour"}}
	if !slices.EqualFunc(before.Rows, wantRows, slices.Equal) {
		t.Errorf("details rows = %v, want %v", before.Rows, wantRows)
	}

	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("failed to parse walkthrough sample: %v", err)
	}
	stats := data["stats"].([]any)
	entry := stats[0].(map[string]any)
	tokens := entry["tokens"].(map[string]any)
	tokens["sum"] = float64(120001)
	renderValue(t, ctx, data, "example/app")

	after := evalValue[chartDetailsState](t, ctx, `(() => {
		const trends = document.querySelector('#stats details.trends');
		const current = document.querySelector('#stats .chart details');
		const summary = current ? current.querySelector('summary') : null;
		const group = Array.from(document.querySelectorAll('#stats .stat-group'))
			.find((el) => el.querySelector('h4')?.textContent === 'Token usage');
		const value = group ? group.querySelector('.stat-value') : null;
		return {
			present: Boolean(current),
			open: Boolean(current && current.open),
			focusKey: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			replaced: current !== window.__chartDetails,
			tokenSum: value ? value.textContent : '',
			trendPresent: Boolean(trends),
			trendOpen: Boolean(trends && trends.open),
			trendReplaced: trends !== window.__trendsDetails,
		};
	})()`)
	if !after.TrendPresent {
		t.Fatal("cannot find Trends by day details after refresh")
	}
	if !after.TrendOpen {
		t.Error("Trends by day details collapsed after refresh")
	}
	if !after.TrendReplaced {
		t.Error("Trends by day details element was not rebuilt after statistics changed")
	}
	if !after.Present {
		t.Fatal("cannot find statistics chart details after refresh")
	}
	if after.TokenSum != "120001" {
		t.Errorf("token usage after refresh = %q, want 120001", after.TokenSum)
	}
	if !after.Replaced {
		t.Error("details element was not rebuilt after statistics changed; test did not verify restoration")
	}
	if !after.Open {
		t.Error("expanded details collapsed after refresh")
	}
	if after.FocusKey != before.FocusKey {
		t.Errorf("focus after refresh is %q, want %q", after.FocusKey, before.FocusKey)
	}
}

type cardStyleState struct {
	WaitingBorder      string       `json:"waitingBorder"`
	AnomalyBorder      string       `json:"anomalyBorder"`
	AnomalyBg          string       `json:"anomalyBg"`
	FinishedBg         string       `json:"finishedBg"`
	FieldGroups        []fieldGroup `json:"fieldGroups"`
	NavDistinct        bool         `json:"navDistinct"`
	ChartHeights       []float64    `json:"chartHeights"`
	ChartTops          []float64    `json:"chartTops"`
	StatsTitleSpans    bool         `json:"statsTitleSpans"`
	StatsFirstGroupRow bool         `json:"statsFirstGroupRow"`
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
		return {
			waitingBorder: w.borderLeftWidth,
			anomalyBorder: a.borderLeftWidth,
			anomalyBg: a.backgroundColor,
			finishedBg: f.backgroundColor,
			fieldGroups: groups,
			navDistinct: navDistinct,
			chartHeights: Array.from(document.querySelectorAll('#stats .chart'))
				.map((chart) => chart.getBoundingClientRect().height),
			chartTops: Array.from(document.querySelectorAll('#stats .chart'))
				.map((chart) => chart.getBoundingClientRect().top),
			statsTitleSpans: spansFull(statsArticle.querySelector(':scope > h3')),
			statsFirstGroupRow: spansFull(statsArticle.querySelector(':scope > .stat-group')),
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
