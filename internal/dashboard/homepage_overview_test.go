package dashboard

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

type homepageOverviewItem struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Count     string `json:"count"`
	Text      string `json:"text"`
	Href      string `json:"href"`
	Target    string `json:"target"`
	AriaLabel string `json:"ariaLabel"`
	FocusKey  string `json:"focusKey"`
}

type homepageOverviewState struct {
	Hidden  bool                   `json:"hidden"`
	Display string                 `json:"display"`
	Items   []homepageOverviewItem `json:"items"`
}

func readHomepageOverview(t *testing.T, ctx context.Context) homepageOverviewState {
	t.Helper()
	return evalValue[homepageOverviewState](t, ctx, `(() => {
		const nav = document.getElementById("overview");
		if (!nav) return { hidden: true, display: "missing", items: [] };
		return {
			hidden: nav.hidden,
			display: getComputedStyle(nav).display,
			items: Array.from(nav.querySelectorAll(".overview-item")).map((link) => ({
				key: link.dataset.overviewKey || "",
				label: (link.querySelector(".overview-label") || {}).textContent || "",
				count: (link.querySelector(".overview-count") || {}).textContent || "",
				text: link.textContent,
				href: link.getAttribute("href") || "",
				target: link.dataset.overviewTarget || "",
				ariaLabel: link.getAttribute("aria-label") || "",
				focusKey: link.dataset.focusKey || "",
			})),
		};
	})()`)
}

type overviewExpectation struct {
	key    string
	label  string
	count  string
	target string
}

func assertHomepageOverviewItems(t *testing.T, state homepageOverviewState, want []overviewExpectation) {
	t.Helper()
	if len(state.Items) != len(want) {
		t.Fatalf("overview item count = %d, want %d: %+v", len(state.Items), len(want), state.Items)
	}
	for i, expected := range want {
		got := state.Items[i]
		if got.Key != expected.key || got.Label != expected.label || got.Count != expected.count {
			t.Errorf("overview item %d = %s/%s/%s, want %s/%s/%s",
				i, got.Key, got.Label, got.Count, expected.key, expected.label, expected.count)
			continue
		}
		if got.Target != expected.target || got.Href != "#"+expected.target {
			t.Errorf("overview item %s target = %q href = %q, want %q", expected.key, got.Target, got.Href, expected.target)
		}
		if got.Text != expected.label+" "+expected.count {
			t.Errorf("overview item %s text = %q, want %q", expected.key, got.Text, expected.label+" "+expected.count)
		}
		if got.AriaLabel != expected.label+": "+expected.count {
			t.Errorf("overview item %s aria-label = %q, want %q", expected.key, got.AriaLabel, expected.label+": "+expected.count)
		}
		if got.FocusKey != "overview:"+expected.key {
			t.Errorf("overview item %s focus key = %q, want %q", expected.key, got.FocusKey, "overview:"+expected.key)
		}
	}
}

func walkthroughOverviewExpectations() []overviewExpectation {
	return []overviewExpectation{
		{"needs", "Needs you", "1", "needs"},
		{"anomalies", "Active anomalies", "1", "anomalies"},
		{"open-tasks", "Open tasks", "1", "tasks"},
		{"open-units", "Open units", "5", "units"},
		{"in-progress", "In progress", "2", "units"},
		{"returned", "Returned", "0", "units"},
		{"waiting", "Waiting", "2", "units"},
		{"blocked", "Blocked", "2", "units"},
		{"unusually-long", "Unusually long", "0", "units"},
		{"decisions-changed", "Decisions changed", "1", "decisions"},
		{"sessions-flagged", "Sessions flagged", "1", "sessions"},
	}
}

func homepageOverviewWait(project string, id int) map[string]any {
	return map[string]any{
		"project":        project,
		"id":             id,
		"kind":           "load",
		"waited_session": nil,
		"waited_item":    nil,
		"reason":         "machine load",
		"started_at":     "2026-12-17T09:30:00+08:00",
		"work_item":      nil,
	}
}

func homepageOverviewSession(name string, owned, assigned, waits []any, noTelemetry bool) map[string]any {
	return map[string]any{
		"name":                  name,
		"owner_units":           owned,
		"assignee_units":        assigned,
		"waits":                 waits,
		"last_recorded":         "2026-12-17T09:55:00+08:00",
		"registered_at":         "2026-12-16T09:00:00+08:00",
		"no_telemetry_received": noTelemetry,
		"unread":                0,
		"oldest_unread_at":      nil,
		"oldest_unoffered_at":   nil,
	}
}

func homepageOverviewUnitStatus(project string, id int, status string) map[string]any {
	unit := homepageUnitsUnit(id, project, status)
	return map[string]any{"project": project, "item": unit["item"]}
}

// TestHomepageOverviewHiddenBeforeRenderAndUpdatesOnRefresh checks the
// overview stays hidden until the first successful render, shows the exact
// walkthrough counts and links, and updates after a five-second refresh.
func TestHomepageOverviewHiddenBeforeRenderAndUpdatesOnRefresh(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	before := readHomepageOverview(t, ctx)
	if !before.Hidden || before.Display != "none" || len(before.Items) != 0 {
		t.Fatalf("overview before first render = %+v, want hidden with no items", before)
	}

	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	settleAppFrames(t, ctx)

	state := readHomepageOverview(t, ctx)
	if state.Hidden || state.Display == "none" {
		t.Fatalf("overview after first render is hidden: %+v", state)
	}
	assertHomepageOverviewItems(t, state, walkthroughOverviewExpectations())
	if got := appFetch(t, ctx).Count; got != 1 {
		t.Errorf("fetch count after first render = %d, want 1", got)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:00:00+08:00"
	doc["waiting"] = append(doc["waiting"].([]any), map[string]any{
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
	doc["anomalies"] = append(doc["anomalies"].([]any), map[string]any{
		"project":    "example/app",
		"id":         4,
		"kind":       "issue-unrecorded",
		"item":       nil,
		"text":       "issue example/app#58 is open and has no recorded item",
		"since":      "2026-12-17T09:30:00+08:00",
		"recipients": []any{},
	})
	blockedUnit := homepageUnitsUnit(60, "example/app", "Returned")
	blockedUnit["blocked"] = []any{map[string]any{"kind": "dependency", "text": "waiting for task", "item": nil}}
	blockedUnit["waits"] = []any{homepageOverviewWait("example/app", 6)}
	longUnit := homepageUnitsUnit(61, "example/app", "In progress")
	longUnit["usual_seconds"] = 60
	longUnit["status_at"] = "2026-12-17T09:00:00+08:00"
	active := doc["active"].(map[string]any)
	active["units"] = append(active["units"].([]any), blockedUnit, longUnit)
	decisions := doc["decisions"].([]any)
	decisions[0].(map[string]any)["corrected_at"] = "2026-12-17T09:45:00+08:00"
	sessions := doc["sessions"].([]any)
	for _, value := range sessions {
		session := value.(map[string]any)
		if session["name"] == "engineer-2" {
			session["no_telemetry_received"] = true
		}
	}
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)

	updated := readHomepageOverview(t, ctx)
	if updated.Hidden {
		t.Fatalf("overview hidden after refresh: %+v", updated)
	}
	assertHomepageOverviewItems(t, updated, []overviewExpectation{
		{"needs", "Needs you", "2", "needs"},
		{"anomalies", "Active anomalies", "2", "anomalies"},
		{"open-tasks", "Open tasks", "1", "tasks"},
		{"open-units", "Open units", "7", "units"},
		{"in-progress", "In progress", "4", "units"},
		{"returned", "Returned", "1", "units"},
		{"waiting", "Waiting", "3", "units"},
		{"blocked", "Blocked", "3", "units"},
		{"unusually-long", "Unusually long", "1", "units"},
		{"decisions-changed", "Decisions changed", "2", "decisions"},
		{"sessions-flagged", "Sessions flagged", "2", "sessions"},
	})
	if got := appFetch(t, ctx).Count; got != 2 {
		t.Errorf("fetch count after refresh = %d, want 2", got)
	}
}

// TestHomepageOverviewProjectFilteringAndOmission checks counts follow the
// selected project, sessions use the attention predicate, and malformed or
// missing sources are omitted rather than shown as zero.
func TestHomepageOverviewProjectFilteringAndOmission(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	before := readHomepageOverview(t, ctx)
	if !before.Hidden || len(before.Items) != 0 {
		t.Fatalf("overview before first render = %+v, want hidden and empty", before)
	}

	u1 := homepageUnitsUnit(11, "example/app", "In progress")
	u1["waits"] = []any{homepageOverviewWait("example/app", 1)}
	u1["usual_seconds"] = 3600
	u1["status_at"] = "2026-12-17T09:00:00+08:00"
	u2 := homepageUnitsUnit(12, "example/app", "Returned")
	u2["blocked"] = []any{map[string]any{"kind": "dependency", "text": "blocked", "item": nil}}
	u2["usual_seconds"] = 3600
	u2["status_at"] = "2026-12-17T09:00:00+08:00"
	u3 := homepageUnitsUnit(13, "other/repo", "In progress")
	r1 := homepageUnitsUnit(21, "example/app", "Boarded")
	r1["usual_seconds"] = nil
	r2 := homepageUnitsUnit(22, "other/repo", "Landed")

	taskApp := homepageUnitsTask("example/app", 9, []any{u1, u2, u3})
	taskOther := homepageUnitsTask("other/repo", 10, []any{})
	decision := func(project string, id int, corrected any) map[string]any {
		return map[string]any{
			"project":      project,
			"id":           id,
			"question":     "Question?",
			"choice":       "Yes",
			"source":       "agent",
			"by":           "architect",
			"at":           "2026-12-17T09:00:00+08:00",
			"corrected_at": corrected,
			"item":         nil,
			"reason":       "",
			"undo":         "",
		}
	}
	data := map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app", "other/repo"},
		"waiting": []any{
			map[string]any{"project": "example/app", "id": 1, "kind": "decision", "question": "Q"},
			map[string]any{"project": "other/repo", "id": 2, "kind": "decision", "question": "Q"},
		},
		"anomalies": []any{
			map[string]any{"project": "example/app", "id": 3, "kind": "overdue", "text": "A", "since": "2026-12-17T09:00:00+08:00"},
			map[string]any{"project": "other/repo", "id": 4, "kind": "overdue", "text": "B", "since": "2026-12-17T09:00:00+08:00"},
		},
		"active": map[string]any{
			"tasks": []any{taskApp, taskOther},
			"units": []any{r1, r2},
		},
		"finished": []any{homepageUnitsFinished("example/app", 30, "Landed", "2026-12-16T10:00:00+08:00")},
		"decisions": []any{
			decision("example/app", 1, "2026-12-17T09:30:00+08:00"),
			decision("example/app", 2, nil),
			decision("other/repo", 3, "2026-12-17T09:40:00+08:00"),
		},
		"sessions": []any{
			homepageOverviewSession("healthy", []any{homepageOverviewUnitStatus("example/app", 11, "In progress")}, nil, nil, false),
			homepageOverviewSession("no-telemetry", nil, nil, nil, true),
			homepageOverviewSession("waiting", nil, nil, []any{homepageOverviewWait("example/app", 9)}, false),
			homepageOverviewSession("other-returned", []any{homepageOverviewUnitStatus("other/repo", 40, "Returned")}, nil, nil, false),
			homepageOverviewSession("unboarded", nil, []any{homepageOverviewUnitStatus("example/app", 41, "Unboarded")}, nil, false),
		},
	}

	renderValue(t, ctx, data, "example/app")
	single := readHomepageOverview(t, ctx)
	if single.Hidden {
		t.Fatal("overview hidden in single-project view with data")
	}
	assertHomepageOverviewItems(t, single, []overviewExpectation{
		{"needs", "Needs you", "1", "needs"},
		{"anomalies", "Active anomalies", "1", "anomalies"},
		{"open-tasks", "Open tasks", "1", "tasks"},
		{"open-units", "Open units", "3", "units"},
		{"in-progress", "In progress", "2", "units"},
		{"returned", "Returned", "1", "units"},
		{"waiting", "Waiting", "1", "units"},
		{"blocked", "Blocked", "1", "units"},
		{"unusually-long", "Unusually long", "0", "units"},
		{"decisions-changed", "Decisions changed", "1", "decisions"},
		{"sessions-flagged", "Sessions flagged", "3", "sessions"},
	})

	renderValue(t, ctx, data, "")
	all := readHomepageOverview(t, ctx)
	assertHomepageOverviewItems(t, all, []overviewExpectation{
		{"needs", "Needs you", "2", "needs"},
		{"anomalies", "Active anomalies", "2", "anomalies"},
		{"open-tasks", "Open tasks", "2", "tasks"},
		{"open-units", "Open units", "5", "units"},
		{"in-progress", "In progress", "3", "units"},
		{"returned", "Returned", "1", "units"},
		{"waiting", "Waiting", "1", "units"},
		{"blocked", "Blocked", "1", "units"},
		{"unusually-long", "Unusually long", "0", "units"},
		{"decisions-changed", "Decisions changed", "2", "decisions"},
		{"sessions-flagged", "Sessions flagged", "4", "sessions"},
	})

	renderValue(t, ctx, map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"waiting":   "bad",
		"anomalies": map[string]any{},
		"active":    map[string]any{"tasks": "bad"},
		"decisions": nil,
		"sessions":  "bad",
	}, "example/app")
	omitted := readHomepageOverview(t, ctx)
	if !omitted.Hidden || omitted.Display != "none" || len(omitted.Items) != 0 {
		t.Errorf("overview with malformed sources = %+v, want hidden with no items", omitted)
	}

	renderValue(t, ctx, map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"waiting":   []any{},
		"anomalies": []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"decisions": []any{},
		"sessions":  []any{},
	}, "example/app")
	zero := readHomepageOverview(t, ctx)
	if zero.Hidden {
		t.Fatal("overview hidden with available zero sources")
	}
	wantZero := []overviewExpectation{
		{"needs", "Needs you", "0", "needs"},
		{"anomalies", "Active anomalies", "0", "anomalies"},
		{"open-tasks", "Open tasks", "0", "tasks"},
		{"open-units", "Open units", "0", "units"},
		{"in-progress", "In progress", "0", "units"},
		{"returned", "Returned", "0", "units"},
		{"waiting", "Waiting", "0", "units"},
		{"blocked", "Blocked", "0", "units"},
		{"decisions-changed", "Decisions changed", "0", "decisions"},
		{"sessions-flagged", "Sessions flagged", "0", "sessions"},
	}
	assertHomepageOverviewItems(t, zero, wantZero)

	renderValue(t, ctx, map[string]any{
		"now":    "2026-12-17T10:00:00+08:00",
		"active": map[string]any{"tasks": []any{}},
	}, "example/app")
	partial := readHomepageOverview(t, ctx)
	assertHomepageOverviewItems(t, partial, []overviewExpectation{
		{"open-tasks", "Open tasks", "0", "tasks"},
	})
}

// TestHomepageOverviewClickKeyboardFocusAndNoRequests checks overview links
// expand only their target, move focus and scroll, stay within the page, send
// no requests, and keep focus across refresh.
func TestHomepageOverviewClickKeyboardFocusAndNoRequests(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, base := openAppPage(t, api, "/")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 320)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	beforeURL := evalValue[string](t, ctx, `window.location.href`)
	beforeFetch := appFetch(t, ctx)

	clicked := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="needs"]');
		if (!link) return false;
		link.click();
		return true;
	})()`)
	if !clicked {
		t.Fatal("cannot find Needs you overview link")
	}
	settleAppFrames(t, ctx)
	afterClick := evalValue[struct {
		Expanded   string  `json:"expanded"`
		BodyHidden bool    `json:"bodyHidden"`
		ActiveID   string  `json:"activeId"`
		TabIndex   string  `json:"tabIndex"`
		FocusKey   string  `json:"focusKey"`
		ScrollY    float64 `json:"scrollY"`
		Hash       string  `json:"hash"`
		Href       string  `json:"href"`
		TasksOpen  string  `json:"tasksOpen"`
	}](t, ctx, `(() => {
		const needs = document.getElementById("needs");
		const toggle = needs ? needs.querySelector(":scope > h2 > .section-toggle") : null;
		const body = document.getElementById("needs-body");
		const tasksToggle = document.querySelector("#tasks > h2 > .section-toggle");
		const active = document.activeElement;
		return {
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			bodyHidden: body ? body.hidden : true,
			activeId: active && active.id ? active.id : "",
			tabIndex: needs ? (needs.getAttribute("tabindex") || "") : "",
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			scrollY: window.scrollY,
			hash: window.location.hash,
			href: window.location.href,
			tasksOpen: tasksToggle ? (tasksToggle.getAttribute("aria-expanded") || "") : "",
		};
	})()`)
	if afterClick.Expanded != "true" || afterClick.BodyHidden {
		t.Errorf("Needs you section after click = expanded %q hidden %v, want expanded", afterClick.Expanded, afterClick.BodyHidden)
	}
	if afterClick.ActiveID != "needs" || afterClick.TabIndex != "-1" || afterClick.FocusKey != "section:needs" {
		t.Errorf("focus after Needs you click = id %q tabindex %q focusKey %q",
			afterClick.ActiveID, afterClick.TabIndex, afterClick.FocusKey)
	}
	if afterClick.ScrollY <= 0 {
		t.Errorf("scrollY after Needs you click = %v, want scrolled to section", afterClick.ScrollY)
	}
	if afterClick.Hash != "" || afterClick.Href != beforeURL || afterClick.TasksOpen != "false" {
		t.Errorf("click side effects = hash %q href %q tasksOpen %q, want unchanged url and tasks closed",
			afterClick.Hash, afterClick.Href, afterClick.TasksOpen)
	}
	if after := appFetch(t, ctx); after.Count != beforeFetch.Count {
		t.Errorf("fetch count after overview click = %d, want %d", after.Count, beforeFetch.Count)
	}

	unitsClicked := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="open-units"]');
		if (!link) return false;
		link.click();
		return true;
	})()`)
	if !unitsClicked {
		t.Fatal("cannot find Open units overview link")
	}
	unitsState := evalValue[struct {
		ActiveID    string `json:"activeId"`
		FocusKey    string `json:"focusKey"`
		NeedsOpen   string `json:"needsOpen"`
		NeedsHidden bool   `json:"needsHidden"`
	}](t, ctx, `(() => {
		const needs = document.getElementById("needs");
		const toggle = needs ? needs.querySelector(":scope > h2 > .section-toggle") : null;
		const body = document.getElementById("needs-body");
		const active = document.activeElement;
		return {
			activeId: active && active.id ? active.id : "",
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			needsOpen: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			needsHidden: body ? body.hidden : true,
		};
	})()`)
	if unitsState.ActiveID != "units" || unitsState.FocusKey != "section:units" {
		t.Errorf("focus after Open units click = id %q focusKey %q", unitsState.ActiveID, unitsState.FocusKey)
	}
	if unitsState.NeedsOpen != "true" || unitsState.NeedsHidden {
		t.Error("Open units click collapsed the previously expanded Needs you section")
	}

	if focused := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="decisions-changed"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`); !focused {
		t.Fatal("failed to focus Decisions changed overview link")
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("key event Enter failed: %v", err)
	}
	settleAppFrames(t, ctx)
	keyboard := evalValue[struct {
		Expanded   string `json:"expanded"`
		BodyHidden bool   `json:"bodyHidden"`
		ActiveID   string `json:"activeId"`
		FocusKey   string `json:"focusKey"`
		Hash       string `json:"hash"`
	}](t, ctx, `(() => {
		const decisions = document.getElementById("decisions");
		const toggle = decisions ? decisions.querySelector(":scope > h2 > .section-toggle") : null;
		const body = document.getElementById("decisions-body");
		const active = document.activeElement;
		return {
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			bodyHidden: body ? body.hidden : true,
			activeId: active && active.id ? active.id : "",
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			hash: window.location.hash,
		};
	})()`)
	if keyboard.Expanded != "true" || keyboard.BodyHidden || keyboard.ActiveID != "decisions" || keyboard.FocusKey != "section:decisions" {
		t.Errorf("keyboard Activated Decisions changed = %+v, want expanded and focused section", keyboard)
	}
	if keyboard.Hash != "" {
		t.Errorf("keyboard activation changed URL hash to %q", keyboard.Hash)
	}
	if after := appFetch(t, ctx); after.Count != beforeFetch.Count {
		t.Errorf("fetch count after keyboard navigation = %d, want %d", after.Count, beforeFetch.Count)
	}

	if focused := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="waiting"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`); !focused {
		t.Fatal("failed to focus Waiting overview link")
	}
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replySample(t, second, "walkthrough")
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	afterRefresh := evalValue[struct {
		FocusKey        string `json:"focusKey"`
		DecisionsOpen   string `json:"decisionsOpen"`
		DecisionsHidden bool   `json:"decisionsHidden"`
		Href            string `json:"href"`
	}](t, ctx, `(() => {
		const active = document.activeElement;
		const toggle = document.querySelector("#decisions > h2 > .section-toggle");
		const body = document.getElementById("decisions-body");
		return {
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			decisionsOpen: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			decisionsHidden: body ? body.hidden : true,
			href: window.location.href,
		};
	})()`)
	if afterRefresh.FocusKey != "overview:waiting" {
		t.Errorf("focus key after refresh = %q, want overview:waiting", afterRefresh.FocusKey)
	}
	if afterRefresh.DecisionsOpen != "true" || afterRefresh.DecisionsHidden {
		t.Errorf("expanded Decisions section after refresh = open %q hidden %v", afterRefresh.DecisionsOpen, afterRefresh.DecisionsHidden)
	}
	if afterRefresh.Href != beforeURL || !strings.HasPrefix(afterRefresh.Href, base+"/") {
		t.Errorf("URL after refresh = %q, want unchanged page URL %q", afterRefresh.Href, beforeURL)
	}
	if after := appFetch(t, ctx); after.Count != 2 {
		t.Errorf("fetch count after one refresh = %d, want 2", after.Count)
	}
	if got := appFetch(t, ctx).Settled; got != 2 {
		t.Errorf("settled fetch count after refresh = %d, want 2", got)
	}
}

// TestHomepageOverviewTouchTargetsAndFocus checks overview links meet the
// 44px touch target, fit the desktop width and show a focus-visible outline.
func TestHomepageOverviewTouchTargetsAndFocus(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	metrics := evalValue[struct {
		InnerWidth  int       `json:"innerWidth"`
		ScrollWidth int       `json:"scrollWidth"`
		Heights     []float64 `json:"heights"`
	}](t, ctx, `(() => {
		const links = Array.from(document.querySelectorAll("#overview .overview-item"));
		return {
			innerWidth: window.innerWidth,
			scrollWidth: document.documentElement.scrollWidth,
			heights: links.map((link) => link.getBoundingClientRect().height),
		};
	})()`)
	if metrics.ScrollWidth > metrics.InnerWidth {
		t.Errorf("desktop scrollWidth = %d, greater than viewport %d", metrics.ScrollWidth, metrics.InnerWidth)
	}
	if len(metrics.Heights) != 11 {
		t.Fatalf("overview link count = %d, want 11", len(metrics.Heights))
	}
	for i, height := range metrics.Heights {
		if height < 44 {
			t.Errorf("overview link %d height = %.1fpx, want at least 44px", i, height)
		}
	}
	focus := evalValue[struct {
		FocusVisible bool    `json:"focusVisible"`
		OutlineStyle string  `json:"outlineStyle"`
		OutlineWidth float64 `json:"outlineWidth"`
		OutlineColor string  `json:"outlineColor"`
	}](t, ctx, `(() => {
		const link = document.querySelector("#overview .overview-item");
		if (!link) return {};
		link.focus();
		const style = getComputedStyle(link);
		return {
			focusVisible: link.matches(":focus-visible"),
			outlineStyle: style.outlineStyle,
			outlineWidth: parseFloat(style.outlineWidth) || 0,
			outlineColor: style.outlineColor,
		};
	})()`)
	if !focus.FocusVisible || focus.OutlineStyle == "none" || focus.OutlineWidth < 2 || focus.OutlineColor == "" {
		t.Errorf("overview link focus-visible outline = %+v", focus)
	}
}

// TestHomepageOverviewRollbackAndUnknownProject checks failed renders restore
// the overview nodes, counts, hidden state and focus, and unknown projects
// hide the overview until a valid project renders.
func TestHomepageOverviewRollbackAndUnknownProject(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	before := readHomepageOverview(t, ctx)
	beforeHTML := evalValue[string](t, ctx, `document.getElementById("overview").innerHTML`)
	if focused := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="needs"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`); !focused {
		t.Fatal("failed to focus overview link before display failure")
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	installConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		window.__appOrigGetElementById = document.getElementById.bind(document);
		document.getElementById = function (id) {
			if (id === "sessions") {
				throw new Error("display failed midway");
			}
			return window.__appOrigGetElementById(id);
		};
		return true;
	})()`)
	doc := sampleDocument(t, "walkthrough")
	doc["waiting"] = append(doc["waiting"].([]any), map[string]any{
		"project":        "example/app",
		"id":             2,
		"kind":           "decision",
		"question":       "New question during failure",
		"raised_by":      "architect",
		"raised_at":      "2026-12-17T09:30:00+08:00",
		"item":           nil,
		"context":        "Second waiting entry",
		"options":        []any{"Yes", "No"},
		"recommendation": "Yes",
	})
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "stale")
	settleAppFrames(t, ctx)

	after := readHomepageOverview(t, ctx)
	if after.Hidden != before.Hidden {
		t.Errorf("overview hidden after rollback = %v, want %v", after.Hidden, before.Hidden)
	}
	assertHomepageOverviewItems(t, after, walkthroughOverviewExpectations())
	if afterHTML := evalValue[string](t, ctx, `document.getElementById("overview").innerHTML`); afterHTML != beforeHTML {
		t.Errorf("overview content after rollback = %q, want %q", afterHTML, beforeHTML)
	}
	if focusKey := evalValue[string](t, ctx,
		`document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || "") : ""`,
	); focusKey != "overview:needs" {
		t.Errorf("focus key after rollback = %q, want overview:needs", focusKey)
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || !strings.Contains(strings.Join(errors, "\n"), "display failed midway") {
		t.Errorf("console.error output on display failure = %v, want display error", errors)
	}
	restoreConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		document.getElementById = window.__appOrigGetElementById;
		delete window.__appOrigGetElementById;
		return true;
	})()`)

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:01:00+08:00", "Recovered question after rollback"))
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	recovered := readHomepageOverview(t, ctx)
	if recovered.Hidden || len(recovered.Items) == 0 {
		t.Errorf("overview after recovery = %+v, want visible items", recovered)
	}
	if got := recovered.Items[0]; got.Key != "needs" || got.Count != "1" {
		t.Errorf("first overview item after recovery = %+v, want needs with count 1", got)
	}

	unknownAPI := newScriptedAPI()
	unknownCtx, _ := openAppPage(t, unknownAPI, "/?project=missing%2Frepo")
	unknownFirst := waitAppRequest(t, unknownAPI)
	assertDashboardRequest(t, unknownFirst, "project=missing%2Frepo")
	replyApp(t, unknownFirst, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
	waitAppState(t, unknownCtx, "unknown-project")
	unknownState := readHomepageOverview(t, unknownCtx)
	if !unknownState.Hidden || unknownState.Display != "none" {
		t.Errorf("overview in unknown-project state = %+v, want hidden", unknownState)
	}
	advanceApp(t, unknownCtx, 5*time.Second)
	unknownSecond := waitAppRequest(t, unknownAPI)
	replyApp(t, unknownSecond, http.StatusOK, "application/json",
		appSampleProjectWithNow(t, "missing/repo", "2026-12-17T10:02:00+08:00", ""))
	waitAppState(t, unknownCtx, "ok")
	settleAppFrames(t, unknownCtx)
	restored := readHomepageOverview(t, unknownCtx)
	if restored.Hidden {
		t.Fatalf("overview hidden after unknown-project recovery: %+v", restored)
	}
	assertHomepageOverviewItems(t, restored, walkthroughOverviewExpectations())
}
