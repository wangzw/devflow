package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

func homepageIntegrationExtraUnit(id int, project, status string) map[string]any {
	title := fmt.Sprintf("Extra unit %d", id)
	if status != "In progress" {
		title = "Unknown status unit"
	}
	return map[string]any{
		"project": project,
		"item": map[string]any{
			"id":     id,
			"kind":   "unit",
			"title":  title,
			"issue":  fmt.Sprintf("%s#%d", project, id),
			"status": status,
		},
		"session":       "engineer-1",
		"session_role":  "assignee",
		"status_at":     "2026-12-17T09:50:00+08:00",
		"usual_seconds": 3600,
		"usual_count":   1,
		"blocked":       []any{},
		"waits":         []any{},
	}
}

func homepageIntegrationMutatedWalkthrough(t *testing.T, now, question string, extraUnits bool) map[string]any {
	t.Helper()
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = now
	waiting := append([]any{}, doc["waiting"].([]any)...)
	waiting[0].(map[string]any)["question"] = question
	waiting = append(waiting, map[string]any{
		"project":        "example/app",
		"id":             2,
		"kind":           "decision",
		"question":       "Additional question after refresh",
		"raised_by":      "architect",
		"raised_at":      "2026-12-17T09:30:00+08:00",
		"item":           nil,
		"context":        "Second waiting entry for count updates.",
		"options":        []any{"Yes", "No"},
		"recommendation": "Yes",
	})
	doc["waiting"] = waiting
	anomalies := append([]any{}, doc["anomalies"].([]any)...)
	anomalies = append(anomalies, map[string]any{
		"project":    "example/app",
		"id":         4,
		"kind":       "issue-unrecorded",
		"item":       nil,
		"text":       "issue example/app#58 (Second anomaly) is open and has no recorded item",
		"since":      "2026-12-17T09:30:00+08:00",
		"recipients": []any{},
	})
	doc["anomalies"] = anomalies
	if extraUnits {
		active := doc["active"].(map[string]any)
		units := active["units"].([]any)
		for id := 30; id <= 34; id++ {
			units = append(units, homepageIntegrationExtraUnit(id, "example/app", "In progress"))
		}
		units = append(units, homepageIntegrationExtraUnit(41, "example/app", "Mystery"))
		active["units"] = units
	}
	statsEntries := doc["stats"].([]any)
	stat := statsEntries[0].(map[string]any)
	tokens := stat["tokens"].(map[string]any)
	tokens["sum"] = float64(150000)
	tokens["input"] = float64(80000)
	tokens["output"] = float64(25000)
	tokens["cache_read"] = float64(30000)
	tokens["cache_creation"] = float64(15000)
	trend := tokens["trend"].([]any)
	lastPoint := trend[len(trend)-1].(map[string]any)
	lastPoint["sum"] = float64(40000)
	lastPoint["input"] = float64(20000)
	lastPoint["output"] = float64(6000)
	lastPoint["cache_read"] = float64(12000)
	lastPoint["cache_creation"] = float64(2000)
	summary := doc["anomaly_summary"].(map[string]any)
	summary["active"] = 2
	windows := summary["windows"].(map[string]any)
	days7 := windows["7d"].(map[string]any)
	days7["raised"] = 2
	byKind := days7["by_kind"].([]any)
	byKind[0].(map[string]any)["raised"] = 2
	activeDetails := summary["active_details"].([]any)
	summary["active_details"] = append(activeDetails, map[string]any{
		"id": 4, "recurrence": 0,
		"related_dismiss_reason": "", "related_dismiss_count": 0,
		"improvement_reason": "", "improvement_dismissed": 0,
	})
	homepageIntegrationAddDismissalBatch(t, doc)
	return doc
}

func homepageIntegrationAddDismissalBatch(t *testing.T, doc map[string]any) {
	t.Helper()
	decisions, ok := doc["decisions"].([]any)
	if !ok {
		t.Fatal("sample decisions is not an array")
	}
	const at = "2026-12-17T09:45:00+08:00"
	for i, anomalyID := range []int{3, 4} {
		decisions = append(decisions, map[string]any{
			"project":             "example/app",
			"id":                  101 + i,
			"source":              "session",
			"question":            fmt.Sprintf("%d issue dismissed as known upstream", anomalyID),
			"options":             []any{"Handle", "Do not handle"},
			"choice":              "Do not handle",
			"reason":              "known upstream issue",
			"undo":                "No undo is needed after correcting it",
			"by":                  "architect-a",
			"at":                  at,
			"corrected_at":        nil,
			"item":                nil,
			"category":            "anomaly_dismissal",
			"dismiss_anomaly_ids": []any{anomalyID},
		})
	}
	doc["decisions"] = decisions
}

func homepageIntegrationBatchSample(t *testing.T, now, question string) []byte {
	t.Helper()
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = now
	if question != "" {
		waiting := doc["waiting"].([]any)
		waiting[0].(map[string]any)["question"] = question
	}
	homepageIntegrationAddDismissalBatch(t, doc)
	return marshalDocument(t, doc)
}

func homepageAnomalyGroupOpen(t *testing.T, ctx context.Context, key string) bool {
	t.Helper()
	return evalValue[bool](t, ctx, fmt.Sprintf(
		`Boolean(document.querySelector('#anomalies details[data-key=%s]')?.open)`,
		jsLiteral(key),
	))
}

func assertHomepageDecisionView(t *testing.T, ctx context.Context, want decisionFilterView) {
	t.Helper()
	got := readDecisionFilterView(t, ctx)
	if !slices.Equal(got.Pressed, want.Pressed) || !slices.Equal(got.Hidden, want.Hidden) ||
		!slices.Equal(got.VisibleRows, want.VisibleRows) || got.VisibleBatches != want.VisibleBatches ||
		got.FoldOpen != want.FoldOpen || got.FoldHidden != want.FoldHidden ||
		got.Expanded != want.Expanded || got.BodyHidden != want.BodyHidden {
		t.Errorf("decision filter view = %+v, want %+v", got, want)
	}
}

type homepageControlState struct {
	OpenKeys []string `json:"openKeys"`
	Focus    string   `json:"focus"`
	ScrollY  float64  `json:"scrollY"`
}

type homepageTopBlockerRow struct {
	Key         string `json:"key"`
	LinkPresent bool   `json:"linkPresent"`
	RefPresent  bool   `json:"refPresent"`
	LinkText    string `json:"linkText"`
	LinkHref    string `json:"linkHref"`
	LinkClass   string `json:"linkClass"`
	LinkTarget  string `json:"linkTarget"`
	LinkRel     string `json:"linkRel"`
	Title       string `json:"title"`
	Text        string `json:"text"`
	Count       string `json:"count"`
}

type homepageTopBlockersState struct {
	Role        string                  `json:"role"`
	LabelledBy  string                  `json:"labelledBy"`
	HeadingID   string                  `json:"headingId"`
	Heading     string                  `json:"heading"`
	Count       string                  `json:"count"`
	Empty       string                  `json:"empty"`
	EmptyData   bool                    `json:"emptyData"`
	MainItems   int                     `json:"mainItems"`
	MorePresent bool                    `json:"morePresent"`
	MoreKey     string                  `json:"moreKey"`
	MoreSummary string                  `json:"moreSummary"`
	MoreFocus   string                  `json:"moreFocusKey"`
	MoreOpen    bool                    `json:"moreOpen"`
	MainRows    []homepageTopBlockerRow `json:"mainRows"`
	MoreRows    []homepageTopBlockerRow `json:"moreRows"`
}

func readHomepageTopBlockers(t *testing.T, ctx context.Context) homepageTopBlockersState {
	t.Helper()
	const expr = `(() => {
		const section = document.querySelector("#units .top-blockers");
		if (!section) return null;
		const readRows = (root) => Array.from(root.querySelectorAll(":scope > ul.top-blockers-list > li.top-blocker")).map((item) => {
			const link = item.querySelector(":scope > a.issue-link");
			const ref = item.querySelector(":scope > span.issue-ref");
			const label = link || ref;
			const title = item.querySelector(":scope > .top-blocker-title");
			const text = item.querySelector(":scope > .top-blocker-text");
			const count = item.querySelector(":scope > .top-blocker-count");
			return {
				key: item.dataset.blockerKey || "",
				linkPresent: Boolean(link),
				refPresent: Boolean(ref),
				linkText: label ? label.textContent : "",
				linkHref: link ? (link.getAttribute("href") || "") : "",
				linkClass: label ? (label.className || "") : "",
				linkTarget: link ? (link.getAttribute("target") || "") : "",
				linkRel: link ? (link.getAttribute("rel") || "") : "",
				title: title ? title.textContent : "",
				text: text ? text.textContent : "",
				count: count ? count.textContent : "",
			};
		});
		const heading = section.querySelector(".top-blockers-heading");
		const count = section.querySelector(".top-blockers-count");
		const empty = section.querySelector(".top-blockers-empty");
		const main = section.querySelector(":scope > ul.top-blockers-list");
		const more = section.querySelector("details.blocker-collapse[data-key='units-blockers-more']");
		const moreSummary = more ? more.querySelector(":scope > summary") : null;
		return {
			role: section.getAttribute("role") || "",
			labelledBy: section.getAttribute("aria-labelledby") || "",
			headingId: heading ? heading.id : "",
			heading: heading ? heading.textContent : "",
			count: count ? count.textContent : "",
			empty: empty ? empty.textContent : "",
			emptyData: Boolean(empty && empty.hasAttribute("data-empty")),
			mainItems: main ? main.querySelectorAll(":scope > li.top-blocker").length : 0,
			morePresent: Boolean(more),
			moreKey: more ? (more.dataset.key || "") : "",
			moreSummary: moreSummary ? moreSummary.textContent : "",
			moreFocusKey: moreSummary ? (moreSummary.dataset.focusKey || "") : "",
			moreOpen: Boolean(more && more.open),
			mainRows: main ? readRows(section) : [],
			moreRows: more ? readRows(more) : [],
		};
	})()`
	return evalValue[homepageTopBlockersState](t, ctx, expr)
}

func appOpenUnitColumnKeys(t *testing.T, ctx context.Context) []string {
	t.Helper()
	return evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("#units .unit-column[data-collapsible='true']")).filter((column) => {
		if (column.dataset.expanded !== "true") return false;
		const toggle = column.querySelector(":scope > h3 .column-toggle");
		const body = toggle ? document.getElementById(toggle.getAttribute("aria-controls") || "") : null;
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden && body.getClientRects().length > 0);
	}).map((column) => column.dataset.column || "")`)
}

func homepageIntegrationClick(t *testing.T, ctx context.Context, selector string) {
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
	})()`, jsLiteral(selector)))
	if point.X <= 0 || point.Y <= 0 {
		t.Fatalf("%s is not clickable in the viewport", selector)
	}
	if _, err := chromedp.Run(ctx, chromedp.MouseClickXY(point.X, point.Y)); err != nil {
		t.Fatalf("mouse click on %s failed: %v", selector, err)
	}
}

type homepageIntegrationChart struct {
	Key        string `json:"key"`
	Title      string `json:"title"`
	Unit       string `json:"unit"`
	Current    string `json:"current"`
	RangeText  string `json:"rangeText"`
	Label      string `json:"label"`
	FocusKey   string `json:"focusKey"`
	Role       string `json:"role"`
	TabIndex   string `json:"tabIndex"`
	DetailsKey string `json:"detailsKey"`
	Summary    string `json:"summary"`
	Open       bool   `json:"open"`
	Caption    string `json:"caption"`
}

type homepageIntegrationTip struct {
	Hidden         bool   `json:"hidden"`
	Text           string `json:"text"`
	Active         int    `json:"active"`
	ActiveDate     string `json:"activeDate"`
	WithinPlot     bool   `json:"withinPlot"`
	OverlapsLabels bool   `json:"overlapsLabels"`
}

type homepageUnitCardState struct {
	ID                    string `json:"id"`
	ToggleText            string `json:"toggleText"`
	AriaLabel             string `json:"ariaLabel"`
	Expanded              string `json:"expanded"`
	Controls              string `json:"controls"`
	DetailsID             string `json:"detailsId"`
	DetailsHidden         bool   `json:"detailsHidden"`
	DetailsDisplay        string `json:"detailsDisplay"`
	Timing                string `json:"timing"`
	TimingVisible         bool   `json:"timingVisible"`
	SummaryBlocked        string `json:"summaryBlocked"`
	SummaryBlockedVisible bool   `json:"summaryBlockedVisible"`
	SummaryWaits          string `json:"summaryWaits"`
	SummaryWaitsVisible   bool   `json:"summaryWaitsVisible"`
	BlockedText           string `json:"blockedText"`
	BlockedVisible        bool   `json:"blockedVisible"`
	BlockedHref           string `json:"blockedHref"`
	WaitsText             string `json:"waitsText"`
	WaitsVisible          bool   `json:"waitsVisible"`
	TaskBadgeText         string `json:"taskBadgeText"`
	TaskBadgeVisible      bool   `json:"taskBadgeVisible"`
	StatusText            string `json:"statusText"`
	SessionText           string `json:"sessionText"`
}

func readHomepageUnitCard(t *testing.T, ctx context.Context, selector string) homepageUnitCardState {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const card = document.querySelector(%s);
		if (!card) return null;
		const meta = card.querySelector(":scope > .row.meta");
		const toggle = card.querySelector(".unit-toggle");
		const controls = toggle ? (toggle.getAttribute("aria-controls") || "") : "";
		const details = controls === "" ? null : document.getElementById(controls);
		const visible = (node) => Boolean(node && node.getClientRects().length > 0);
		const timing = meta ? meta.querySelector(":scope > .timing") : null;
		const summaryBlocked = meta ? meta.querySelector(":scope > .summary-blocked") : null;
		const summaryWaits = meta ? meta.querySelector(":scope > .summary-waits") : null;
		const blocked = details ? details.querySelector(".blocked-row") : null;
		const blockedLink = details ? details.querySelector(".blocked-row a.issue-link") : null;
		const waits = details ? details.querySelector(".waits") : null;
		const taskBadge = details ? details.querySelector(".task-badge") : null;
		const status = meta ? meta.querySelector(":scope > .status-pill") : null;
		const session = meta ? meta.querySelector(":scope > .session") : null;
		return {
			id: card.dataset.id || "",
			toggleText: toggle ? toggle.textContent : "",
			ariaLabel: toggle ? (toggle.getAttribute("aria-label") || "") : "",
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			controls: controls,
			detailsId: details ? details.id : "",
			detailsHidden: details ? details.hidden : true,
			detailsDisplay: details ? getComputedStyle(details).display : "",
			timing: timing ? timing.textContent : "",
			timingVisible: visible(timing),
			summaryBlocked: summaryBlocked ? summaryBlocked.textContent : "",
			summaryBlockedVisible: visible(summaryBlocked),
			summaryWaits: summaryWaits ? summaryWaits.textContent : "",
			summaryWaitsVisible: visible(summaryWaits),
			blockedText: blocked ? blocked.textContent : "",
			blockedVisible: visible(blocked),
			blockedHref: blockedLink ? (blockedLink.getAttribute("href") || "") : "",
			waitsText: waits ? waits.textContent : "",
			waitsVisible: visible(waits),
			taskBadgeText: taskBadge ? taskBadge.textContent : "",
			taskBadgeVisible: visible(taskBadge),
			statusText: status ? status.textContent : "",
			sessionText: session ? session.textContent : "",
		};
	})()`, jsLiteral(selector))
	return evalValue[homepageUnitCardState](t, ctx, expr)
}

// TestHomepageIntegrationWalkthrough exercises the whole served page with
// walkthrough.json under an overridden browser time zone, covering all eight
// sections, task and board controls, lower sections, links/favicon, CSP and
// layout, plus 5-second refresh preservation across open controls and focus.
func TestHomepageIntegrationWalkthrough(t *testing.T) {
	t.Parallel()
	const timezone = "America/Phoenix"
	api := newScriptedAPI()
	base := servePage(t, api)
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil,
		homepageTimezoneAction(timezone),
		installPersistentConsoleErrorCapture(),
	)

	collapsibleLabels := map[string]string{
		"needs":     "Needs you",
		"anomalies": "Agent anomalies",
		"tasks":     "Tasks",
		"decisions": "Decisions",
	}
	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	beforeOverview := readHomepageOverview(t, ctx)
	if !beforeOverview.Hidden || beforeOverview.Display != "none" || len(beforeOverview.Items) != 0 {
		t.Fatalf("overview before first render = %+v, want hidden with no items", beforeOverview)
	}
	beforeFirst := appSectionStates(t, ctx)
	if len(beforeFirst) != 8 {
		t.Fatalf("sections before first render = %d, want 8", len(beforeFirst))
	}
	for _, state := range beforeFirst {
		wantLabel, collapsible := collapsibleLabels[state.ID]
		if !collapsible {
			if state.HasToggle || state.BodyHidden || state.Count != "" {
				t.Errorf("section %s before first render = %+v, want open without a count", state.ID, state)
			}
			continue
		}
		if state.Label != wantLabel || !state.HasToggle || state.Expanded != "false" || state.Count != "" ||
			state.Controls != state.ID+"-body" || state.BodyID != state.ID+"-body" ||
			!state.BodyHidden || state.BodyDisplay != "none" {
			t.Errorf("section %s before first render = %+v, want collapsed with an empty count", state.ID, state)
		}
	}
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-16 19:00:00 UTC-07:00")

	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("set desktop viewport: %v", err)
	}
	settleAppFrames(t, ctx)

	overview := readHomepageOverview(t, ctx)
	if overview.Hidden || overview.Display == "none" {
		t.Fatalf("overview after walkthrough load is hidden: %+v", overview)
	}
	assertHomepageOverviewItems(t, overview, walkthroughOverviewExpectations())

	wantInitialCounts := map[string]string{
		"needs":     "(1)",
		"anomalies": "(active 1 · main issue not recorded)",
		"tasks":     "(2)",
		"decisions": "(4 · 2 user)",
	}
	for _, state := range appSectionStates(t, ctx) {
		wantLabel, collapsible := collapsibleLabels[state.ID]
		if state.OuterHidden {
			t.Errorf("section %s is hidden after walkthrough load", state.ID)
		}
		if !collapsible {
			if state.HasToggle || state.BodyHidden || state.BodyDisplay == "none" || state.Count != "" {
				t.Errorf("section %s after load = %+v, want open without a toggle or count", state.ID, state)
			}
			continue
		}
		wantCount := wantInitialCounts[state.ID]
		if state.Label != wantLabel || state.Heading != wantLabel+" "+wantCount || !state.HasToggle ||
			state.Expanded != "false" || state.Count != wantCount || state.Controls != state.ID+"-body" ||
			state.BodyID != state.ID+"-body" || !state.BodyHidden || state.BodyDisplay != "none" {
			t.Errorf("section %s after load = %+v, want count %q collapsed", state.ID, state, wantCount)
		}
	}
	collapsedItems := countNodes(t, ctx, `#needs .waiting-item, #anomalies .anomaly, #tasks .task-row, #decisions .decision-row`)
	if collapsedItems == 0 {
		t.Fatal("collapsed sections have no item rows to check")
	}
	if visible := evalValue[int](t, ctx, `Array.from(document.querySelectorAll('#needs .waiting-item, #anomalies .anomaly, #tasks .task-row, #decisions .decision-row')).filter((node) => node.getClientRects().length > 0).length`); visible != 0 {
		t.Errorf("%d item rows in collapsed sections are visible, want 0", visible)
	}

	checkOnlyExpanded := func(what, openID string, open bool) {
		t.Helper()
		for _, state := range appSectionStates(t, ctx) {
			if _, collapsible := collapsibleLabels[state.ID]; !collapsible {
				continue
			}
			wantOpen := open && state.ID == openID
			wantExpanded := "false"
			if wantOpen {
				wantExpanded = "true"
			}
			wantHidden := !wantOpen
			wantDisplay := "none"
			if wantOpen {
				wantDisplay = ""
			}
			if state.Expanded != wantExpanded || state.BodyHidden != wantHidden ||
				(wantOpen && state.BodyDisplay == "none") || (!wantOpen && wantDisplay != "" && state.BodyDisplay != wantDisplay) {
				t.Errorf("%s: section %s = %+v, want expanded=%q hidden=%v", what, state.ID, state, wantExpanded, wantHidden)
			}
		}
	}
	pressKey := func(keys string) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent(keys)); err != nil {
			t.Fatalf("key event %q failed: %v", keys, err)
		}
	}
	needsFocused := func() bool {
		return evalValue[bool](t, ctx, `document.activeElement === document.querySelector("#needs > h2 > .section-toggle")`)
	}
	if !evalValue[bool](t, ctx, `(() => {
		const button = document.querySelector("#needs > h2 > .section-toggle");
		if (!button) return false;
		button.focus();
		return document.activeElement === button;
	})()`) {
		t.Fatal("could not focus Needs you toggle")
	}
	pressKey("\r")
	checkOnlyExpanded("Needs you after Enter", "needs", true)
	if got := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item').getClientRects().length`); got == 0 {
		t.Error("Needs you waiting item should be visible after Enter")
	}
	if !needsFocused() {
		t.Error("Needs you toggle lost focus after Enter")
	}
	pressKey(" ")
	checkOnlyExpanded("Needs you after Space", "needs", false)
	if got := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item').getClientRects().length`); got != 0 {
		t.Error("Needs you waiting item should be hidden after Space")
	}
	if !needsFocused() {
		t.Error("Needs you toggle lost focus after Space")
	}
	pressKey(" ")
	checkOnlyExpanded("Needs you after second Space", "needs", true)
	pressKey("\r")
	checkOnlyExpanded("Needs you after second Enter", "needs", false)

	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
			const label = document.querySelector(%s);
			if (!label) return false;
			label.click();
			return true;
		})()`, jsLiteral("#"+id+" .section-toggle-label"))) {
			t.Fatalf("cannot click %s heading label", id)
		}
		checkOnlyExpanded(id+" heading label click", id, true)
		if got := evalValue[int](t, ctx, fmt.Sprintf(`document.getElementById(%s).getClientRects().length`, jsLiteral(id+"-body"))); got == 0 {
			t.Errorf("section %s body should be visible after heading label click", id)
		}
		if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
			const button = document.querySelector(%s);
			if (!button) return false;
			button.click();
			return true;
		})()`, jsLiteral("#"+id+" .section-toggle"))) {
			t.Fatalf("cannot click %s toggle", id)
		}
		checkOnlyExpanded(id+" toggle click", id, false)
	}
	overviewURL := evalValue[string](t, ctx, `window.location.href`)
	beforeOverviewFetch := appFetch(t, ctx).Count
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="needs"]');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("cannot find Needs you overview link")
	}
	settleAppFrames(t, ctx)
	checkOnlyExpanded("Needs you overview click", "needs", true)
	overviewClick := evalValue[struct {
		ActiveID   string  `json:"activeId"`
		FocusKey   string  `json:"focusKey"`
		TabIndex   string  `json:"tabIndex"`
		ScrollY    float64 `json:"scrollY"`
		Hash       string  `json:"hash"`
		URL        string  `json:"url"`
		FetchCount int     `json:"fetchCount"`
	}](t, ctx, `(() => {
		const section = document.getElementById("needs");
		const active = document.activeElement;
		return {
			activeId: active && active.id ? active.id : "",
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			tabIndex: section ? (section.getAttribute("tabindex") || "") : "",
			scrollY: window.scrollY,
			hash: window.location.hash,
			url: window.location.href,
			fetchCount: globalThis.__devflowFetchCounter ? globalThis.__devflowFetchCounter.count : -1,
		};
	})()`)
	if overviewClick.ActiveID != "needs" || overviewClick.FocusKey != "section:needs" || overviewClick.TabIndex != "-1" {
		t.Errorf("overview Needs you focus = %+v, want focused #needs section", overviewClick)
	}
	if overviewClick.ScrollY <= 0 {
		t.Errorf("overview Needs you scrollY = %v, want scrolled to section", overviewClick.ScrollY)
	}
	if overviewClick.Hash != "" || overviewClick.URL != overviewURL || overviewClick.FetchCount != beforeOverviewFetch {
		t.Errorf("overview Needs you click side effects = %+v, want unchanged URL and fetch count %d", overviewClick, beforeOverviewFetch)
	}

	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="decisions-changed"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`) {
		t.Fatal("cannot focus Decisions changed overview link")
	}
	pressKey("\r")
	settleAppFrames(t, ctx)
	keyboardOverview := evalValue[struct {
		DecisionsOpen   string `json:"decisionsOpen"`
		DecisionsHidden bool   `json:"decisionsHidden"`
		NeedsOpen       string `json:"needsOpen"`
		ActiveID        string `json:"activeId"`
		FocusKey        string `json:"focusKey"`
		Hash            string `json:"hash"`
		FetchCount      int    `json:"fetchCount"`
	}](t, ctx, `(() => {
		const decisions = document.getElementById("decisions");
		const toggle = decisions ? decisions.querySelector(":scope > h2 > .section-toggle") : null;
		const body = document.getElementById("decisions-body");
		const needsToggle = document.querySelector("#needs > h2 > .section-toggle");
		const active = document.activeElement;
		return {
			decisionsOpen: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			decisionsHidden: body ? body.hidden : true,
			needsOpen: needsToggle ? (needsToggle.getAttribute("aria-expanded") || "") : "",
			activeId: active && active.id ? active.id : "",
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			hash: window.location.hash,
			fetchCount: globalThis.__devflowFetchCounter ? globalThis.__devflowFetchCounter.count : -1,
		};
	})()`)
	if keyboardOverview.DecisionsOpen != "true" || keyboardOverview.DecisionsHidden ||
		keyboardOverview.ActiveID != "decisions" || keyboardOverview.FocusKey != "section:decisions" {
		t.Errorf("overview Decisions changed keyboard activation = %+v, want expanded and focused #decisions", keyboardOverview)
	}
	if keyboardOverview.NeedsOpen != "true" || keyboardOverview.Hash != "" || keyboardOverview.FetchCount != beforeOverviewFetch {
		t.Errorf("overview Decisions changed keyboard side effects = %+v", keyboardOverview)
	}

	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	for _, state := range appSectionStates(t, ctx) {
		if _, collapsible := collapsibleLabels[state.ID]; collapsible {
			if state.Expanded != "true" || state.BodyHidden || state.BodyDisplay == "none" {
				t.Errorf("section %s after explicit expansion = %+v", state.ID, state)
			}
		}
	}

	for _, id := range []string{"needs", "anomalies", "tasks", "units", "trains", "sessions", "decisions", "stats"} {
		bodyText := strings.TrimSpace(queryText(t, ctx, "#"+id+" [data-section-body]"))
		if bodyText == "" {
			t.Errorf("section %s is empty", id)
		}
		if id != "units" {
			if n := countNodes(t, ctx, "#"+id+" [data-empty]"); n != 0 {
				t.Errorf("section %s has %d empty markers, want 0", id, n)
			}
		}
		if n := evalValue[int](t, ctx, fmt.Sprintf(`document.querySelector(%s).getClientRects().length`, jsLiteral("#"+id+" [data-section-body]"))); n == 0 {
			t.Errorf("section %s body is not visible after expansion", id)
		}
	}
	if n := countNodes(t, ctx, "#units article.unit-card"); n != 7 {
		t.Errorf("unit cards = %d, want 7", n)
	}
	if n := countNodes(t, ctx, "main > section > h2"); n != 8 {
		t.Errorf("section headings = %d, want 8", n)
	}
	if n := countNodes(t, ctx, "#needs .waiting-item"); n != 1 {
		t.Errorf("waiting cards = %d, want 1", n)
	}
	if n := countNodes(t, ctx, "#needs .anomaly"); n != 0 {
		t.Errorf("#needs anomaly cards = %d, want 0", n)
	}
	if n := countNodes(t, ctx, "#anomalies article.anomaly"); n != 1 {
		t.Errorf("#anomalies anomaly cards = %d, want 1", n)
	}
	anomalyGroupKey := "anomaly-group:example/app:issue-unrecorded:architect"
	if got := evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const group = document.querySelector(%s);
		const summary = group ? group.querySelector(":scope > summary.anomaly-group-summary") : null;
		if (!group || !summary) return false;
		summary.click();
		return group.open && summary.getClientRects().length > 0;
	})()`, jsLiteral(`#anomalies details[data-key="`+anomalyGroupKey+`"]`))); !got {
		t.Fatal("anomaly group did not open")
	}
	anomalyCard := `#anomalies .anomaly[data-id="3"]`
	for _, want := range []string{
		"example/app", "Anomaly: issue not recorded",
		"issue example/app#57 (Add CSV export) is open and has no recorded item",
		"Active, handled by session", "No item", "architect", "discovered 1 hour ago",
		"architect: 2026-12-16 18:30:00 UTC-07:00", "aging",
		"Record the issue as a task, or have the architect confirm it is not work.",
		"The issue is recorded or has a recorded item.", "First occurrence",
		"No repeated dismissal signal.",
	} {
		assertContains(t, queryText(t, ctx, anomalyCard), want, "Agent anomalies card")
	}
	wantAnomalyLabels := []string{
		"Item", "Handled by", "Last recorded", "Discovered", "Age grade",
		"Next step", "Close when", "Recurrence", "Related dismiss reason", "Improvement tracker",
	}
	if got := attrTexts(t, ctx, anomalyCard+" dt"); !slices.Equal(got, wantAnomalyLabels) {
		t.Errorf("Agent anomalies card labels = %v, want %v", got, wantAnomalyLabels)
	}
	if got := attrValues(t, ctx, anomalyCard+" dd.age-grade", "age"); !slices.Equal(got, []string{"aging"}) {
		t.Errorf("Agent anomalies card age grade = %v, want [aging]", got)
	}
	if got := queryText(t, ctx, anomalyCard+" .recipients"); got != "architect" {
		t.Errorf("Agent anomalies card Handled by = %q, want architect", got)
	}
	if got := queryText(t, ctx, anomalyCard+" .agent-status"); got != "Active, handled by session" {
		t.Errorf("Agent anomalies card status = %q, want Active, handled by session", got)
	}
	if got := queryText(t, ctx, anomalyCard+" .related-dismiss-reason"); got != "None" {
		t.Errorf("Agent anomalies card Related dismiss reason = %q, want None", got)
	}
	assertContains(t, queryText(t, ctx, "#anomalies .anomalies-note"),
		"These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up.", "Agent anomalies note")

	// Task progress bar, all-unit expansion and the trailing root-unit row.
	taskRow := `#tasks details[data-key="task:example/app:9"]`
	if got := attrValues(t, ctx, taskRow+" .progress-segment", "column"); !slices.Equal(got, []string{"done", "ready-to-land", "done", "in-progress", "queued", "queued"}) {
		t.Errorf("task progress segments = %v", got)
	}
	if got := evalValue[string](t, ctx, `document.querySelector(`+jsLiteral(taskRow+" .progress-bar")+`).getAttribute("aria-label")`); got != "Unit progress: 2 Done, 1 Ready to land, 1 In progress, 2 Queued" {
		t.Errorf("task progress aria-label = %q", got)
	}
	assertContains(t, queryText(t, ctx, taskRow+" .task-landed"), "2 / 6 landed", "task progress")
	if got := queryText(t, ctx, taskRow+" > summary > .task-status-breakdown"); got != "Unit status: 2 Done, 1 Ready to land, 1 In progress, 2 Queued" {
		t.Errorf("task 9 status breakdown = %q", got)
	}
	if got := readTaskLink(t, ctx, taskRow+" > summary > .task-units-link"); got != (taskLinkState{
		Href: "#units", Text: "View units", NavTarget: "units",
		TaskKey: "task:example/app:9", AriaLabel: "View units for example/app#9",
	}) {
		t.Errorf("task 9 View units link = %+v", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const d = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		const s = d.querySelector(':scope > summary');
		s.click();
		return d.open;
	})()`); !got {
		t.Fatal("task row did not expand")
	}
	if got := attrValues(t, ctx, taskRow+" .task-unit", "id"); !slices.Equal(got, []string{"11", "12", "13", "17", "18", "19"}) {
		t.Errorf("expanded task unit ids = %v", got)
	}
	assertContains(t, queryText(t, ctx, taskRow+` .task-unit[data-id="11"]`), "Landed", "ended unit in task expansion")
	rootRow := `#tasks details[data-key="units-without-task"]`
	if got := attrValues(t, ctx, rootRow+" .task-unit", "id"); !slices.Equal(got, []string{"21"}) {
		t.Errorf("root units = %v, want [21]", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const row = document.querySelector('#tasks details[data-key="units-without-task"]');
		return Boolean(row && row.parentElement.lastElementChild === row);
	})()`); !got {
		t.Error("Units without a task is not the last Tasks row")
	}
	assertContains(t, queryText(t, ctx, rootRow+" .task-landed"), "1 open", "root unit row")
	if got := queryText(t, ctx, taskRow+" > summary .blocked-count"); got != "2 blocked" {
		t.Errorf("task row blocked count = %q, want 2 blocked", got)
	}
	if !evalValue[bool](t, ctx, `(() => {
		const badge = document.querySelector(`+jsLiteral(taskRow+" > summary .badge.blocked-count")+`);
		return Boolean(badge && badge.getClientRects().length > 0);
	})()`) {
		t.Error("task row blocked count should be visible")
	}
	if n := countNodes(t, ctx, rootRow+" > summary .blocked-count"); n != 0 {
		t.Errorf("root units row has %d blocked badges, want 0", n)
	}
	if got := queryText(t, ctx, rootRow+" > summary > .task-status-breakdown"); got != "Unit status: 1 In progress" {
		t.Errorf("root row status breakdown = %q", got)
	}
	if got := readTaskLink(t, ctx, rootRow+" > summary > .task-units-link"); got != (taskLinkState{
		Href: "#units", Text: "View units", NavTarget: "units",
		UnitsRoot: "true", AriaLabel: "View units without a task",
	}) {
		t.Errorf("root row View units link = %+v", got)
	}

	// Board columns and ordering from the real sample.
	wantColumns := []string{"queued", "in-progress", "in-review", "ready-to-land", "done"}
	if got := attrValues(t, ctx, "#units .unit-column", "column"); !slices.Equal(got, wantColumns) {
		t.Errorf("board columns = %v, want %v", got, wantColumns)
	}
	wantCounts := map[string]string{"queued": "2", "in-progress": "2", "in-review": "0", "ready-to-land": "1", "done": "2"}
	for column, want := range wantCounts {
		if got := queryText(t, ctx, fmt.Sprintf(`#units [data-column="%s"] .column-count`, column)); got != want {
			t.Errorf("%s column count = %q, want %q", column, got, want)
		}
	}
	wantCardIDs := map[string][]string{
		"queued":        {"18", "19"},
		"in-progress":   {"17", "21"},
		"in-review":     {},
		"ready-to-land": {"12"},
		"done":          {"13", "11"},
	}
	for column, want := range wantCardIDs {
		if got := attrValues(t, ctx, fmt.Sprintf(`#units [data-column="%s"] .unit-card`, column), "id"); !slices.Equal(got, want) {
			t.Errorf("%s column cards = %v, want %v", column, got, want)
		}
	}
	if n := countNodes(t, ctx, `#units [data-column="other"]`); n != 0 {
		t.Errorf("Other column rendered without unknown units: %d", n)
	}

	order := evalValue[[]string](t, ctx, `Array.from(document.querySelector('#units > [data-section-body]').children).map((child) => child.className)`)
	if !slices.Equal(order, []string{"top-blockers", "board units-board"}) {
		t.Errorf("units body children = %v, want Top blockers before the board", order)
	}
	top := readHomepageTopBlockers(t, ctx)
	if top.Role != "region" || top.LabelledBy != "units-blockers-heading" || top.HeadingID != "units-blockers-heading" ||
		top.Heading != "Top blockers (2)" || top.Count != "(2)" || top.MainItems != 2 || top.MorePresent || top.Empty != "" {
		t.Errorf("Top blockers summary = %+v, want region with Top blockers (2) and two items", top)
	}
	if len(top.MainRows) != 2 {
		t.Fatalf("Top blocker rows = %d, want 2", len(top.MainRows))
	}
	firstBlocker := top.MainRows[0]
	if firstBlocker.Key != "issue:example/app#17" || !firstBlocker.LinkPresent || firstBlocker.RefPresent ||
		firstBlocker.LinkText != "example/app#17" || !strings.Contains(firstBlocker.LinkClass, "issue-id") ||
		firstBlocker.LinkHref != "https://github.com/example/app/issues/17" ||
		firstBlocker.LinkTarget != "_blank" || !strings.Contains(firstBlocker.LinkRel, "noopener") ||
		firstBlocker.Title != "Statistics trend chart" || firstBlocker.Text != "" || firstBlocker.Count != "1 unit" {
		t.Errorf("first Top blocker = %+v, want issue #17 link with one unit", firstBlocker)
	}
	secondBlocker := top.MainRows[1]
	if !strings.HasPrefix(secondBlocker.Key, "text:example/app:") || secondBlocker.LinkPresent || secondBlocker.RefPresent ||
		secondBlocker.Text != "Waiting for a decision: Deploy to the test environment?" ||
		secondBlocker.Title != "" || secondBlocker.Count != "1 unit" {
		t.Errorf("second Top blocker = %+v, want pending decision text with one unit", secondBlocker)
	}

	queuedCol := homepageUnitColumnStateFor(t, ctx, "queued")
	if !slices.Contains(queuedCol.Classes, "is-priority") || queuedCol.Priority != "true" || queuedCol.Collapsible != "" ||
		queuedCol.TogglePresent || queuedCol.BodyPresent || queuedCol.Expanded != "" ||
		queuedCol.Count != "2" || !queuedCol.CountVisible || queuedCol.Blocked != "2 blocked" || !queuedCol.BlockedVisible ||
		queuedCol.VisibleCards != 2 || queuedCol.DirectCards != 2 {
		t.Errorf("queued default column = %+v, want priority with two visible cards and two blocked", queuedCol)
	}
	inProgressCol := homepageUnitColumnStateFor(t, ctx, "in-progress")
	if !slices.Contains(inProgressCol.Classes, "is-priority") || inProgressCol.Priority != "true" || inProgressCol.Collapsible != "" ||
		inProgressCol.TogglePresent || inProgressCol.BodyPresent || inProgressCol.Expanded != "" ||
		inProgressCol.Count != "2" || !inProgressCol.CountVisible || inProgressCol.Blocked != "" ||
		inProgressCol.VisibleCards != 2 || inProgressCol.DirectCards != 2 {
		t.Errorf("in-progress default column = %+v, want priority with two visible cards", inProgressCol)
	}
	inReviewCol := homepageUnitColumnStateFor(t, ctx, "in-review")
	if !slices.Contains(inReviewCol.Classes, "is-empty") || inReviewCol.Priority != "" || inReviewCol.Collapsible != "" ||
		inReviewCol.TogglePresent || inReviewCol.BodyPresent || inReviewCol.Count != "0" || !inReviewCol.CountVisible ||
		inReviewCol.Blocked != "" || inReviewCol.EmptyText != "None" || !inReviewCol.EmptyData || inReviewCol.Cards != 0 {
		t.Errorf("empty in-review column = %+v, want compact None without a toggle", inReviewCol)
	}
	readyCol := homepageUnitColumnStateFor(t, ctx, "ready-to-land")
	if !slices.Contains(readyCol.Classes, "is-collapsible") || readyCol.Collapsible != "true" || readyCol.Priority != "" ||
		readyCol.Expanded != "false" || !readyCol.TogglePresent || readyCol.ToggleType != "button" ||
		readyCol.ToggleExpanded != "false" || readyCol.ToggleControls != "units-column-ready-to-land-body" ||
		readyCol.ToggleFocusKey != "units-column:ready-to-land" || readyCol.BodyID != "units-column-ready-to-land-body" ||
		readyCol.BodyColumnKey != "units-column:ready-to-land" || !readyCol.BodyHidden || readyCol.BodyVisible ||
		readyCol.VisibleCards != 0 || readyCol.Cards != 1 || readyCol.DirectCards != 0 ||
		readyCol.Count != "1" || !readyCol.CountVisible || readyCol.Blocked != "" {
		t.Errorf("ready-to-land default column = %+v, want collapsed column with hidden card", readyCol)
	}
	doneCol := homepageUnitColumnStateFor(t, ctx, "done")
	if !slices.Contains(doneCol.Classes, "is-collapsible") || doneCol.Collapsible != "true" || doneCol.Priority != "" ||
		doneCol.Expanded != "false" || !doneCol.TogglePresent || doneCol.ToggleExpanded != "false" ||
		doneCol.ToggleControls != "units-column-done-body" || doneCol.ToggleFocusKey != "units-column:done" ||
		doneCol.BodyID != "units-column-done-body" || doneCol.BodyColumnKey != "units-column:done" ||
		!doneCol.BodyHidden || doneCol.BodyVisible || doneCol.VisibleCards != 0 || doneCol.Cards != 2 ||
		doneCol.Count != "2" || !doneCol.CountVisible || doneCol.Blocked != "" {
		t.Errorf("done default column = %+v, want collapsed column with hidden cards", doneCol)
	}
	for _, selector := range []string{
		`#units .unit-card[data-id="12"]`,
		`#units .unit-card[data-id="13"]`,
		`#units .unit-card[data-id="11"]`,
	} {
		if rects := evalValue[int](t, ctx, fmt.Sprintf(`document.querySelector(%s).getClientRects().length`, jsLiteral(selector))); rects != 0 {
			t.Errorf("%s has %d client rects in a collapsed column, want 0", selector, rects)
		}
	}

	// Real mouse and keyboard clicks toggle columns independently.
	homepageIntegrationClick(t, ctx, `#units .unit-column[data-column="ready-to-land"] .column-toggle`)
	readyOpen := homepageUnitColumnStateFor(t, ctx, "ready-to-land")
	if readyOpen.Expanded != "true" || readyOpen.ToggleExpanded != "true" || readyOpen.BodyHidden || !readyOpen.BodyVisible ||
		readyOpen.VisibleCards != 1 || !readyOpen.CountVisible {
		t.Errorf("ready-to-land after click = %+v, want expanded column with visible card and header", readyOpen)
	}
	if doneStill := homepageUnitColumnStateFor(t, ctx, "done"); doneStill.Expanded != "false" || !doneStill.BodyHidden || doneStill.VisibleCards != 0 {
		t.Errorf("done changed while ready-to-land opened: %+v", doneStill)
	}
	if queuedStill := homepageUnitColumnStateFor(t, ctx, "queued"); queuedStill.VisibleCards != 2 {
		t.Errorf("queued cards changed while ready-to-land opened: %+v", queuedStill)
	}
	homepageIntegrationClick(t, ctx, `#units .unit-column[data-column="ready-to-land"] .column-toggle`)
	if collapsedReady := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); collapsedReady.Expanded != "false" ||
		collapsedReady.ToggleExpanded != "false" || !collapsedReady.BodyHidden || collapsedReady.BodyVisible || collapsedReady.VisibleCards != 0 {
		t.Errorf("ready-to-land after second click = %+v, want collapsed", collapsedReady)
	}
	homepageIntegrationClick(t, ctx, `#units .unit-column[data-column="ready-to-land"] .column-toggle`)
	if reopenedReady := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); reopenedReady.Expanded != "true" || reopenedReady.BodyHidden {
		t.Fatalf("ready-to-land did not reopen before card checks: %+v", reopenedReady)
	}

	activeFocusKey := func() string {
		t.Helper()
		return evalValue[string](t, ctx, `document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || "") : ""`)
	}
	if !evalValue[bool](t, ctx, `(() => {
		const button = document.querySelector('#units .unit-column[data-column="done"] .column-toggle');
		if (!button) return false;
		button.scrollIntoView({ block: "center", inline: "center" });
		button.focus();
		return document.activeElement === button;
	})()`) {
		t.Fatal("could not focus Done column toggle")
	}
	pressKey("\r")
	if doneOpen := homepageUnitColumnStateFor(t, ctx, "done"); doneOpen.Expanded != "true" || doneOpen.ToggleExpanded != "true" ||
		doneOpen.BodyHidden || !doneOpen.BodyVisible || doneOpen.VisibleCards != 2 {
		t.Errorf("done after Enter = %+v, want expanded with two visible cards", doneOpen)
	}
	if got := activeFocusKey(); got != "units-column:done" {
		t.Errorf("focus after Done column Enter = %q, want units-column:done", got)
	}
	pressKey(" ")
	if doneClosed := homepageUnitColumnStateFor(t, ctx, "done"); doneClosed.Expanded != "false" || doneClosed.ToggleExpanded != "false" ||
		!doneClosed.BodyHidden || doneClosed.BodyVisible || doneClosed.VisibleCards != 0 {
		t.Errorf("done after Space = %+v, want collapsed", doneClosed)
	}
	if got := activeFocusKey(); got != "units-column:done" {
		t.Errorf("focus after Done column Space = %q, want units-column:done", got)
	}
	pressKey("\r")
	if doneReopened := homepageUnitColumnStateFor(t, ctx, "done"); doneReopened.Expanded != "true" || doneReopened.ToggleExpanded != "true" ||
		doneReopened.BodyHidden || !doneReopened.BodyVisible || doneReopened.VisibleCards != 2 {
		t.Fatalf("done after second Enter = %+v, want expanded before card checks", doneReopened)
	}
	if readyAfterDone := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); readyAfterDone.Expanded != "true" || readyAfterDone.VisibleCards != 1 {
		t.Errorf("ready-to-land changed while Done was keyboard-toggled: %+v", readyAfterDone)
	}

	// Unit cards start compact and expose their details through .unit-toggle.
	card18 := `#units .unit-card[data-id="18"]`
	card19 := `#units .unit-card[data-id="19"]`
	card12 := `#units .unit-card[data-id="12"]`
	card13 := `#units .unit-card[data-id="13"]`
	state18 := readHomepageUnitCard(t, ctx, card18)
	if state18.ID != "18" || state18.ToggleText != "Details" || state18.AriaLabel != "Details for example/app#18" ||
		state18.Expanded != "false" || state18.Controls == "" || state18.DetailsID != state18.Controls ||
		!state18.DetailsHidden || state18.DetailsDisplay != "none" ||
		state18.StatusText != "Dispatched" || state18.SessionText != "engineer-2" ||
		state18.SummaryBlocked != "1 blocked" || !state18.SummaryBlockedVisible ||
		state18.BlockedVisible || state18.WaitsVisible || state18.TaskBadgeVisible {
		t.Errorf("unit card 18 initial state = %+v, want compact summary with hidden details", state18)
	}
	state19 := readHomepageUnitCard(t, ctx, card19)
	if state19.Expanded != "false" || state19.AriaLabel != "Details for example/app#19" ||
		!state19.DetailsHidden || state19.DetailsDisplay != "none" ||
		state19.SummaryBlocked != "1 blocked" || !state19.SummaryBlockedVisible ||
		state19.SummaryWaits != "1 waiting" || !state19.SummaryWaitsVisible ||
		state19.BlockedVisible || state19.WaitsVisible || state19.TaskBadgeVisible {
		t.Errorf("unit card 19 initial state = %+v, want blocked and waiting summary with hidden details", state19)
	}
	state12 := readHomepageUnitCard(t, ctx, card12)
	if !state12.TimingVisible || !strings.Contains(state12.Timing, "40 minutes") ||
		!strings.Contains(state12.Timing, "usual 45 minutes") || state12.SummaryBlockedVisible || state12.SummaryWaitsVisible {
		t.Errorf("unit card 12 summary = %+v, want visible timing without blocked or waits counts", state12)
	}
	state13 := readHomepageUnitCard(t, ctx, card13)
	if !state13.TimingVisible || !strings.Contains(state13.Timing, "ended 18 hours 15 minutes ago") ||
		!state13.DetailsHidden || state13.TaskBadgeVisible {
		t.Errorf("finished unit card 13 initial state = %+v, want summary timing with hidden task badge", state13)
	}

	appToggleSelector(t, ctx, card18+" .unit-toggle")
	open18 := readHomepageUnitCard(t, ctx, card18)
	if open18.Expanded != "true" || open18.DetailsHidden || open18.DetailsDisplay == "none" ||
		!open18.BlockedVisible || !strings.Contains(open18.BlockedText, "blocked") ||
		!strings.Contains(open18.BlockedText, "example/app#17") ||
		!strings.Contains(open18.BlockedText, "Statistics trend chart") ||
		open18.BlockedHref != "https://github.com/example/app/issues/17" ||
		!open18.SummaryBlockedVisible || open18.SummaryBlocked != "1 blocked" {
		t.Errorf("unit card 18 after Details click = %+v, want visible blocked detail link", open18)
	}
	appToggleSelector(t, ctx, card19+" .unit-title .title")
	open19 := readHomepageUnitCard(t, ctx, card19)
	if open19.Expanded != "true" || open19.DetailsHidden || open19.DetailsDisplay == "none" ||
		!open19.BlockedVisible || !strings.Contains(open19.BlockedText, "Waiting for a decision: Deploy to the test environment?") ||
		!open19.WaitsVisible || !strings.Contains(open19.WaitsText, "Verify deployment checklist") ||
		!strings.Contains(open19.WaitsText, "Waiting for an answer from architect: Which environment to verify?, 15 minutes") ||
		!open19.SummaryBlockedVisible || !open19.SummaryWaitsVisible {
		t.Errorf("unit card 19 after title click = %+v, want blocked and waits details", open19)
	}
	appToggleSelector(t, ctx, card19+" .unit-toggle")
	if collapsed19 := readHomepageUnitCard(t, ctx, card19); collapsed19.Expanded != "false" || !collapsed19.DetailsHidden || collapsed19.DetailsDisplay != "none" {
		t.Errorf("unit card 19 after collapse = %+v, want details hidden", collapsed19)
	}
	appToggleSelector(t, ctx, card13+" .unit-toggle")
	open13 := readHomepageUnitCard(t, ctx, card13)
	if open13.Expanded != "true" || open13.DetailsHidden || open13.DetailsDisplay == "none" ||
		!open13.TaskBadgeVisible || !strings.Contains(open13.TaskBadgeText, "task example/app#9") {
		t.Errorf("finished unit card 13 after Details click = %+v, want visible task badge", open13)
	}
	if got := readTaskLink(t, ctx, card13+" .task-view-link"); got != (taskLinkState{
		Href: "#tasks", Text: "View task", NavTarget: "tasks",
		TaskKey: "task:example/app:9", AriaLabel: "View task example/app#9 in Tasks",
	}) {
		t.Errorf("finished card 13 View task link = %+v", got)
	}
	if got := evalValue[map[string]string](t, ctx, `(() => {
		const badge = document.querySelector('#units .unit-card[data-id="13"] .task-badge');
		const link = document.querySelector('#units .unit-card[data-id="13"] .task-view-link');
		return {
			href: badge ? (badge.getAttribute("href") || "") : "",
			target: badge ? (badge.getAttribute("target") || "") : "",
			rel: badge ? (badge.getAttribute("rel") || "") : "",
			afterBadge: link && badge && link.previousElementSibling === badge ? "true" : "",
		};
	})()`); got["href"] != "https://github.com/example/app/issues/9" || got["target"] != "_blank" ||
		!strings.Contains(got["rel"], "noopener") || got["afterBadge"] != "true" {
		t.Errorf("finished card 13 external badge/link layout = %+v", got)
	}

	taskAnchorURL := evalValue[string](t, ctx, `window.location.href`)
	taskAnchorFetch := appFetch(t, ctx).Count
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#tasks details[data-task-key="task:example/app:9"] > summary > .task-units-link');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("cannot click task 9 View units link")
	}
	settleAppFrames(t, ctx)
	unitsAnchor := evalValue[struct {
		TaskOpen      bool     `json:"taskOpen"`
		Anchors       []string `json:"anchors"`
		FocusKey      string   `json:"focusKey"`
		FocusVisible  bool     `json:"focusVisible"`
		FocusIsToggle bool     `json:"focusIsToggle"`
		Hash          string   `json:"hash"`
		URL           string   `json:"url"`
		FetchCount    int      `json:"fetchCount"`
	}](t, ctx, `(() => {
		const row = document.querySelector('#tasks details[data-task-key="task:example/app:9"]');
		const active = document.activeElement;
		return {
			taskOpen: Boolean(row && row.open),
			anchors: Array.from(document.querySelectorAll("#units .unit-card.anchor-target"))
				.map((card) => card.dataset.id || ""),
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			focusVisible: Boolean(active && active.getClientRects().length > 0),
			focusIsToggle: Boolean(active && active.classList.contains("unit-toggle")),
			hash: window.location.hash,
			url: window.location.href,
			fetchCount: globalThis.__devflowFetchCounter ? globalThis.__devflowFetchCounter.count : -1,
		};
	})()`)
	if !unitsAnchor.TaskOpen {
		t.Error("View units toggled the task row")
	}
	if got := unitsAnchor.Anchors; !slices.Equal(got, []string{"18", "19", "17", "12", "13", "11"}) {
		t.Errorf("task 9 View units anchor cards = %v, want [18 19 17 12 13 11]", got)
	}
	if !unitsAnchor.FocusIsToggle || !unitsAnchor.FocusVisible || unitsAnchor.FocusKey != "unit-toggle:unit:active:example/app:18" {
		t.Errorf("task 9 View units focus = %+v, want visible card 18 toggle", unitsAnchor)
	}
	if unitsAnchor.Hash != "" || unitsAnchor.URL != taskAnchorURL || unitsAnchor.FetchCount != taskAnchorFetch {
		t.Errorf("task 9 View units side effects = %+v, want unchanged URL and fetch count %d", unitsAnchor, taskAnchorFetch)
	}

	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#units .unit-card[data-id="13"] .task-view-link');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("cannot click card 13 View task link")
	}
	settleAppFrames(t, ctx)
	tasksAnchor := evalValue[struct {
		TasksOpen       string   `json:"tasksOpen"`
		RowOpen         bool     `json:"rowOpen"`
		RowAnchor       bool     `json:"rowAnchor"`
		Anchors         []string `json:"anchors"`
		ActiveIsSummary bool     `json:"activeIsSummary"`
		FocusKey        string   `json:"focusKey"`
		CardExpanded    string   `json:"cardExpanded"`
		CardHidden      bool     `json:"cardHidden"`
		Hash            string   `json:"hash"`
		URL             string   `json:"url"`
		FetchCount      int      `json:"fetchCount"`
	}](t, ctx, `(() => {
		const toggle = document.querySelector("#tasks > h2 > .section-toggle");
		const row = document.querySelector('#tasks details[data-task-key="task:example/app:9"]');
		const summary = row ? row.querySelector(":scope > summary") : null;
		const active = document.activeElement;
		const card = document.querySelector('#units .unit-card[data-id="13"]');
		const cardToggle = card ? card.querySelector(".unit-toggle") : null;
		const cardDetails = card ? card.querySelector(".unit-card-details") : null;
		return {
			tasksOpen: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			rowOpen: Boolean(row && row.open),
			rowAnchor: Boolean(row && row.classList.contains("anchor-target")),
			anchors: Array.from(document.querySelectorAll("#units .unit-card.anchor-target"))
				.map((el) => el.dataset.id || ""),
			activeIsSummary: Boolean(summary && active === summary),
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			cardExpanded: cardToggle ? (cardToggle.getAttribute("aria-expanded") || "") : "",
			cardHidden: cardDetails ? cardDetails.hidden : true,
			hash: window.location.hash,
			url: window.location.href,
			fetchCount: globalThis.__devflowFetchCounter ? globalThis.__devflowFetchCounter.count : -1,
		};
	})()`)
	if tasksAnchor.TasksOpen != "true" || !tasksAnchor.RowOpen || !tasksAnchor.RowAnchor {
		t.Errorf("View task task row state = %+v, want open anchored row", tasksAnchor)
	}
	if len(tasksAnchor.Anchors) != 0 {
		t.Errorf("View task left card anchors %v, want cleared", tasksAnchor.Anchors)
	}
	if !tasksAnchor.ActiveIsSummary || tasksAnchor.FocusKey != "task:example/app:9" {
		t.Errorf("View task focus = %+v, want task 9 summary", tasksAnchor)
	}
	if tasksAnchor.CardExpanded != "true" || tasksAnchor.CardHidden {
		t.Errorf("View task changed card 13 details = %+v", tasksAnchor)
	}
	if tasksAnchor.Hash != "" || tasksAnchor.URL != taskAnchorURL || tasksAnchor.FetchCount != taskAnchorFetch {
		t.Errorf("View task side effects = %+v, want unchanged URL and fetch count %d", tasksAnchor, taskAnchorFetch)
	}

	clickWithoutNavigation := func(selector string) {
		t.Helper()
		expr := fmt.Sprintf(`(() => {
			const node = document.querySelector(%s);
			if (!node) return false;
			const prevent = (event) => event.preventDefault();
			node.addEventListener("click", prevent, { once: true });
			node.click();
			return true;
		})()`, jsLiteral(selector))
		if !evalValue[bool](t, ctx, expr) {
			t.Fatalf("cannot click %s without navigation", selector)
		}
	}
	appToggleSelector(t, ctx, card18+" .unit-toggle")
	if collapsed18 := readHomepageUnitCard(t, ctx, card18); collapsed18.Expanded != "false" || !collapsed18.DetailsHidden {
		t.Fatalf("unit card 18 did not collapse before link click checks: %+v", collapsed18)
	}
	clickWithoutNavigation(card18 + " .unit-title a.issue-link")
	if afterLink := readHomepageUnitCard(t, ctx, card18); afterLink.Expanded != "false" || !afterLink.DetailsHidden {
		t.Errorf("issue link click toggled collapsed unit card 18: %+v", afterLink)
	}
	appToggleSelector(t, ctx, card18+" .unit-title .title")
	if expanded18 := readHomepageUnitCard(t, ctx, card18); expanded18.Expanded != "true" || expanded18.DetailsHidden {
		t.Errorf("title click did not expand unit card 18: %+v", expanded18)
	}
	clickWithoutNavigation(card18 + " .unit-title a.issue-link")
	clickWithoutNavigation(card18 + " .unit-card-details .blocked-row a.issue-link")
	if afterLinks := readHomepageUnitCard(t, ctx, card18); afterLinks.Expanded != "true" || afterLinks.DetailsHidden {
		t.Errorf("link click collapsed expanded unit card 18: %+v", afterLinks)
	}

	checkToggleMetrics := func(width int64) {
		t.Helper()
		metrics := evalValue[struct {
			InnerWidth  int       `json:"innerWidth"`
			ScrollWidth int       `json:"scrollWidth"`
			Heights     []float64 `json:"heights"`
			Classes     []string  `json:"classes"`
		}](t, ctx, `(() => {
			const toggles = Array.from(document.querySelectorAll(".section-toggle, .column-toggle, .unit-toggle"))
				.filter((node) => node.getClientRects().length > 0);
			return {
				innerWidth: window.innerWidth,
				scrollWidth: document.documentElement.scrollWidth,
				heights: toggles.map((node) => node.getBoundingClientRect().height),
				classes: toggles.map((node) => node.className),
			};
		})()`)
		if metrics.InnerWidth != int(width) {
			t.Errorf("viewport width = %d, want %d", metrics.InnerWidth, width)
		}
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
		if sectionCount != 4 || columnCount < 2 || unitCount < 7 {
			t.Errorf("at %dpx toggle counts = section %d column %d unit %d, want 4, at least 2 and at least 7",
				width, sectionCount, columnCount, unitCount)
		}
	}
	checkToggleMetrics(1280)
	focusStyles := evalValue[map[string]struct {
		FocusVisible bool    `json:"focusVisible"`
		OutlineStyle string  `json:"outlineStyle"`
		OutlineWidth float64 `json:"outlineWidth"`
	}](t, ctx, `(() => {
		const out = {};
		for (const [name, selector] of [
			["section", "#needs .section-toggle"],
			["column", "#units .column-toggle"],
			["unit", "#units .unit-toggle"],
		]) {
			const node = document.querySelector(selector);
			if (!node) continue;
			node.focus();
			const style = getComputedStyle(node);
			out[name] = {
				focusVisible: node.matches(":focus-visible"),
				outlineStyle: style.outlineStyle,
				outlineWidth: parseFloat(style.outlineWidth) || 0,
			};
		}
		return out;
	})()`)
	for _, name := range []string{"section", "column", "unit"} {
		got, ok := focusStyles[name]
		if !ok || !got.FocusVisible || got.OutlineStyle == "none" || got.OutlineWidth < 2 {
			t.Errorf("%s toggle focus-visible style = %+v", name, got)
		}
	}
	node := readHomepageUnitCard(t, ctx, card18)
	if node.Expanded != "true" || node.DetailsHidden {
		t.Errorf("unit card 18 should stay expanded before refresh: %+v", node)
	}

	// Sessions, decisions, statistics and collapsed trends.
	sessions := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('#sessions [data-name]')).map((el) => el.dataset.name || '')`)
	if !slices.Equal(sessions, []string{"engineer-1", "architect", "engineer-2"}) {
		t.Errorf("sessions = %v, want flagged engineer-1 before healthy architect and engineer-2", sessions)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "name"); !slices.Equal(got, []string{"engineer-1"}) {
		t.Errorf("flagged sessions = %v, want [engineer-1]", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-healthy-grid article.session-card", "name"); !slices.Equal(got, []string{"architect", "engineer-2"}) {
		t.Errorf("healthy sessions = %v, want [architect engineer-2]", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "sessionHealth"); !slices.Equal(got, []string{"flagged"}) {
		t.Errorf("flagged session health attributes = %v", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-healthy-grid article.session-card", "sessionHealth"); !slices.Equal(got, []string{"healthy", "healthy"}) {
		t.Errorf("healthy session health attributes = %v", got)
	}
	healthyDetails := `#sessions details[data-key="sessions-healthy"]`
	if got := queryText(t, ctx, healthyDetails+" > summary"); got != "Healthy sessions (2)" {
		t.Errorf("healthy sessions summary = %q, want Healthy sessions (2)", got)
	}
	if got := evalValue[string](t, ctx, fmt.Sprintf(`document.querySelector(%s).dataset.focusKey || ""`, jsLiteral(healthyDetails+" > summary"))); got != "sessions-healthy" {
		t.Errorf("healthy sessions summary focus key = %q", got)
	}
	healthyInitial := evalValue[struct {
		Open        bool `json:"open"`
		Visible     bool `json:"visible"`
		FlaggedNote int  `json:"flaggedNote"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const card = document.querySelector('#sessions article.session-card[data-name="architect"]');
		return {
			open: Boolean(details && details.open),
			visible: Boolean(card && card.checkVisibility()),
			flaggedNote: document.querySelectorAll("#sessions .sessions-healthy-note").length,
		};
	})()`)
	if healthyInitial.Open || healthyInitial.Visible || healthyInitial.FlaggedNote != 0 {
		t.Errorf("healthy sessions initial state = %+v, want collapsed, hidden and no note with flagged sessions", healthyInitial)
	}
	session := queryText(t, ctx, `#sessions [data-name="engineer-1"]`)
	for _, want := range []string{
		"owner of 0", "assignee of 3", "1 Boarded", "1 In progress", "1 Dispatched",
		"2026-12-16 18:55:00 UTC-07:00", "2026-12-15 18:00:00 UTC-07:00",
		"Waiting for an answer from architect: Which deployment window should we use?, 30 minutes",
	} {
		assertContains(t, session, want, "engineer-1 session")
	}
	assertNotContains(t, session, "Embed web files", "engineer-1 session compactness")
	if !evalValue[bool](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		if (!details || !summary) return false;
		summary.click();
		return details.open;
	})()`) {
		t.Fatal("healthy sessions details did not expand")
	}
	settleAppFrames(t, ctx)
	healthyExpanded := evalValue[struct {
		Open        bool     `json:"open"`
		FlaggedOpen bool     `json:"flaggedOpen"`
		Visible     []string `json:"visible"`
		Healthy     bool     `json:"healthy"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		return {
			open: Boolean(details && details.open),
			flaggedOpen: Boolean(document.querySelector('#sessions article[data-name="engineer-1"]')?.checkVisibility()),
			visible: Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card'))
				.filter((card) => card.checkVisibility())
				.map((card) => card.dataset.name || ""),
			healthy: Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card'))
				.every((card) => card.dataset.sessionHealth === "healthy"),
		};
	})()`)
	if !healthyExpanded.Open || !healthyExpanded.FlaggedOpen || !healthyExpanded.Healthy ||
		!slices.Equal(healthyExpanded.Visible, []string{"architect", "engineer-2"}) {
		t.Errorf("healthy sessions after expansion = %+v, want visible flagged engineer-1 and healthy architect/engineer-2", healthyExpanded)
	}
	architectSession := queryText(t, ctx, `#sessions article[data-name="architect"]`)
	for _, want := range []string{
		"owner of 1", "assignee of 0", "1 In progress",
		"2026-12-16 18:30:00 UTC-07:00", "2026-12-15 17:30:00 UTC-07:00",
	} {
		assertContains(t, architectSession, want, "architect healthy session")
	}
	engineer2Session := queryText(t, ctx, `#sessions article[data-name="engineer-2"]`)
	for _, want := range []string{
		"owner of 0", "assignee of 2", "1 In progress", "1 Dispatched",
		"2026-12-16 18:50:00 UTC-07:00", "2026-12-15 18:30:00 UTC-07:00",
	} {
		assertContains(t, engineer2Session, want, "engineer-2 healthy session")
	}

	if got := attrValues(t, ctx, "#decisions details.decision-row", "id"); !slices.Equal(got, []string{"10", "11", "8", "9"}) {
		t.Errorf("decision order = %v", got)
	}
	if got := attrTexts(t, ctx, "#decisions details.decision-row .decision-category"); !slices.Equal(got, []string{"User decision", "User decision", "Agent decision", "Agent decision"}) {
		t.Errorf("decision categories = %v", got)
	}
	if got := attrValues(t, ctx, "#decisions details.decision-row .decision-category", "category"); !slices.Equal(got, []string{"user", "user", "agent", "agent"}) {
		t.Errorf("decision category attributes = %v", got)
	}
	if got := attrTexts(t, ctx, `#decisions details[data-key="decision:example/app:11"] dt`); !slices.Equal(got, []string{"Item"}) {
		t.Errorf("user decision 11 labels = %v, want [Item]", got)
	}
	if !evalValue[bool](t, ctx, `(() => {
		const row = document.querySelector('#decisions details[data-key="decision:example/app:9"]');
		const summary = row ? row.querySelector(':scope > summary') : null;
		if (!summary) return false;
		summary.click();
		return row.open && summary.getClientRects().length > 0;
	})()`) {
		t.Fatal("decision 9 row did not expand when its summary was clicked")
	}
	decision := queryText(t, ctx, `#decisions details[data-key="decision:example/app:9"]`)
	for _, want := range []string{
		"What should the statistics trend chart be drawn with?", "Inline SVG", "source session",
		"decided by Agent", "recorded by architect", "2026-12-16 17:00:00 UTC-07:00", "Unit 17",
		"Agent decision", "It also needs no extra dependencies.",
	} {
		assertContains(t, decision, want, "decision 9")
	}
	wantDecisionLabels := []string{"Options", "Reason", "How to undo", "Item"}
	if got := attrTexts(t, ctx, `#decisions details[data-key="decision:example/app:9"] dt`); !slices.Equal(got, wantDecisionLabels) {
		t.Errorf("decision 9 labels = %v, want %v", got, wantDecisionLabels)
	}
	corrected := queryText(t, ctx, `#decisions details[data-id="11"] .corrected-indicator`)
	assertContains(t, corrected, "2026-12-16 18:40:00 UTC-07:00", "corrected decision 11")

	statsArticle := `#stats article.stats[data-project="example/app"]`
	statsText := queryText(t, ctx, statsArticle)
	for _, want := range []string{
		"example/app", "Window: 2026-11-18 to 2026-12-17 (last 30 local calendar days)",
		"How these numbers are counted", "Key numbers", "Cycle time", "Flow and quality", "Token usage",
		"Returns", "3 times", "Last 30 days", "CI duration", "median 10 minutes", "20 runs",
		"120K tokens", "Exact: 120,000 tokens", "Units finished", "3 landed · 1 completed",
		"Phase duration", "Median time per transition", "Slowest: 2 hours (Task (In progress → Completed))",
		"Unit (In progress → Submitted)", "median 1 hour · 12 times",
		"Unit (Submitted → Approved)", "Unit (Submitted → Returned)",
		"Units landed", "Units completed", "Work items completed", "Tasks completed", "Returns per day",
		"Reported content", "Required", "Missing", "Mismatched", "Corrected",
		"Token usage by day", "Token usage by class", "Total: 120K tokens (exact 120,000)",
		"Input", "60K", "Cache read", "Output", "Cache creation", "Data table",
	} {
		assertContains(t, statsText, want, "Statistics")
	}
	if n := countNodes(t, ctx, `#stats > .section-toggle, #stats [data-section-body][hidden]`); n != 0 {
		t.Errorf("#stats collapsed controls = %d, want 0", n)
	}
	chartDetailLabels := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('#stats figure.stat-chart details.trend-details > summary')).map((summary) => summary.getAttribute('aria-label') || '')`)
	if len(chartDetailLabels) == 0 {
		t.Fatal("no chart detail summaries")
	}
	seenLabels := map[string]bool{}
	for _, label := range chartDetailLabels {
		if !strings.HasPrefix(label, "Data table: ") || len(label) <= len("Data table: ") {
			t.Errorf("chart detail summary aria-label = %q, want chart label context", label)
		}
		if seenLabels[label] {
			t.Errorf("chart detail summary aria-label %q is not distinct", label)
		}
		seenLabels[label] = true
	}
	if !slices.Contains(chartDetailLabels, "Data table: Token usage by day (chart:example/app:tokens)") {
		t.Errorf("chart detail summary labels = %v, want token usage chart label", chartDetailLabels)
	}
	if n := countNodes(t, ctx, `#stats .phases .tile, #stats .phase.tile`); n != 0 {
		t.Errorf("old phase tile wall elements = %d, want 0", n)
	}
	for _, want := range []struct {
		card     string
		selector string
		want     string
	}{
		{"returns", ".stat-label", "Returns"},
		{"returns", ".stat-value", "3 times"},
		{"returns", ".stat-meta", "Last 30 days"},
		{"ci-duration", ".stat-label", "CI duration"},
		{"ci-duration", ".stat-value", "median 10 minutes"},
		{"ci-duration", ".stat-meta", "20 runs"},
		{"tokens", ".stat-label", "Token usage"},
		{"tokens", ".stat-value", "120K tokens"},
		{"tokens", ".stat-meta", "Exact: 120,000 tokens"},
		{"units-finished", ".stat-label", "Units finished"},
		{"units-finished", ".stat-value", "4"},
		{"units-finished", ".stat-meta", "3 landed · 1 completed"},
	} {
		got := queryText(t, ctx, fmt.Sprintf(`%s .key-card[data-card=%s] %s`, statsArticle, jsLiteral(want.card), want.selector))
		if got != want.want {
			t.Errorf("key card %s %s = %q, want %q", want.card, want.selector, got, want.want)
		}
	}
	method := evalValue[struct {
		Present bool   `json:"present"`
		Open    bool   `json:"open"`
		Summary string `json:"summary"`
		Key     string `json:"key"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const details = document.querySelector(%s);
		const summary = details ? details.querySelector(":scope > summary") : null;
		return {
			present: Boolean(details),
			open: Boolean(details && details.open),
			summary: summary ? summary.textContent : "",
			key: details ? (details.dataset.key || "") : "",
		};
	})()`, jsLiteral(statsArticle+" details.stats-method")))
	if !method.Present || method.Open || method.Summary != "How these numbers are counted" ||
		method.Key != "stats-method:example/app" {
		t.Errorf("statistics method details = %+v", method)
	}
	groupTitles := evalValue[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((el) => el.querySelector(":scope > h4")?.textContent || "")`,
		jsLiteral(statsArticle+" > .stat-group")))
	if !slices.Equal(groupTitles, []string{"Key numbers", "Cycle time", "Flow and quality", "Token usage"}) {
		t.Errorf("statistics group headings = %v", groupTitles)
	}
	phaseLabels := attrTexts(t, ctx, statsArticle+" .phase-compare-plot .bar-label")
	wantPhaseLabels := []string{
		"Unit (In progress → Submitted)", "Unit (Submitted → Approved)",
		"Unit (Submitted → Returned)", "Work item (In progress → Completed)",
		"Task (In progress → Completed)",
	}
	if !slices.Equal(phaseLabels, wantPhaseLabels) {
		t.Errorf("phase labels = %v, want %v", phaseLabels, wantPhaseLabels)
	}
	if got := attrTexts(t, ctx, statsArticle+" .phase-compare-plot .chart-group-title"); !slices.Equal(got, []string{"Unit", "Work item", "Task"}) {
		t.Errorf("phase group titles = %v, want Unit, Work item, Task", got)
	}
	phaseValues := attrTexts(t, ctx, statsArticle+" .phase-compare-plot .bar-value")
	wantPhaseValues := []string{
		"median 1 hour · 12 times", "median 30 minutes · 8 times",
		"median 20 minutes · 4 times", "median 15 minutes · 6 times",
		"median 2 hours · 5 times",
	}
	if !slices.Equal(phaseValues, wantPhaseValues) {
		t.Errorf("phase values = %v, want %v", phaseValues, wantPhaseValues)
	}

	titles := attrTexts(t, ctx, `#stats .stat-chart .chart-title`)
	wantTitles := []string{
		"Phase duration", "Time for Unit (In progress → Submitted)",
		"Time for Unit (Submitted → Approved)", "Time for Unit (Submitted → Returned)",
		"Time for Work item (In progress → Completed)", "Time for Task (In progress → Completed)",
		"CI duration", "Units landed", "Units completed", "Work items completed",
		"Tasks completed", "Returns", "Token usage by day", "Token usage by class",
	}
	if !slices.Equal(titles, wantTitles) {
		t.Errorf("statistics chart titles = %v, want %v", titles, wantTitles)
	}
	charts := evalValue[[]homepageIntegrationChart](t, ctx, `Array.from(document.querySelectorAll("#stats .stat-chart")).map((fig) => {
		const plot = fig.querySelector(".chart-plot");
		const details = fig.querySelector(":scope > details.trend-details");
		const summary = details ? details.querySelector(":scope > summary") : null;
		const caption = details ? details.querySelector("caption") : null;
		return {
			key: fig.dataset.chartKey || "",
			title: fig.querySelector(".chart-title")?.textContent || "",
			unit: fig.querySelector(".chart-unit")?.textContent || "",
			current: fig.querySelector(".chart-current")?.textContent || "",
			rangeText: fig.querySelector(".chart-range")?.textContent || "",
			label: plot ? (plot.getAttribute("aria-label") || "") : "",
			focusKey: plot ? (plot.dataset.focusKey || "") : "",
			role: plot ? (plot.getAttribute("role") || "") : "",
			tabIndex: plot ? (plot.getAttribute("tabindex") || "") : "",
			detailsKey: details ? (details.dataset.key || "") : "",
			summary: summary ? (summary.textContent || "") : "",
			open: Boolean(details && details.open),
			caption: caption ? (caption.textContent || "") : "",
		};
	})`)
	if len(charts) != 14 {
		t.Fatalf("statistics charts = %d, want 14", len(charts))
	}
	chartByKey := make(map[string]homepageIntegrationChart, len(charts))
	focusKeys := make(map[string]bool, len(charts))
	for _, chart := range charts {
		if chart.Role != "img" || chart.TabIndex != "0" || chart.FocusKey != "chart-plot:"+chart.Key {
			t.Errorf("chart %q plot = role %q tabindex %q focus %q", chart.Key, chart.Role, chart.TabIndex, chart.FocusKey)
		}
		if chart.Title == "" || chart.Unit == "" || chart.Current == "" ||
			chart.RangeText != "Date range: 2026-11-18 to 2026-12-17" {
			t.Errorf("chart %q headings = %+v", chart.Key, chart)
		}
		for _, part := range []string{chart.Title, chart.Unit, chart.Current, chart.RangeText} {
			if !strings.Contains(chart.Label, part) {
				t.Errorf("chart %q aria-label = %q, should contain %q", chart.Key, chart.Label, part)
			}
		}
		if chart.DetailsKey != chart.Key || chart.Summary != "Data table" || chart.Open || chart.Caption != chart.Title {
			t.Errorf("chart %q data table = key %q summary %q open %v caption %q",
				chart.Key, chart.DetailsKey, chart.Summary, chart.Open, chart.Caption)
		}
		if focusKeys[chart.FocusKey] {
			t.Errorf("duplicate chart plot focus key %q", chart.FocusKey)
		}
		focusKeys[chart.FocusKey] = true
		chartByKey[chart.Key] = chart
	}
	for key, want := range map[string]struct{ title, unit, current string }{
		"chart:example/app:phase-compare": {
			"Phase duration", "Median time per transition", "Slowest: 2 hours (Task (In progress → Completed))",
		},
		"chart:example/app:ci": {
			"CI duration", "Median duration", "Latest: 9 minutes (2026-12-16)",
		},
		"chart:example/app:outcomes:units_landed": {
			"Units landed", "Count per day", "Latest: 0 (2026-12-17)",
		},
		"chart:example/app:returned": {
			"Returns", "Returns per day", "Latest: 0 (2026-12-17)",
		},
		"chart:example/app:tokens": {
			"Token usage by day", "Tokens", "Latest: 10K tokens (exact 10,000)",
		},
		"chart:example/app:token-classes": {
			"Token usage by class", "Tokens", "Total: 120K tokens (exact 120,000)",
		},
	} {
		chart, ok := chartByKey[key]
		if !ok {
			t.Errorf("chart %q not found", key)
			continue
		}
		if chart.Title != want.title || chart.Unit != want.unit || chart.Current != want.current {
			t.Errorf("chart %q headings = %q / %q / %q, want %q / %q / %q",
				key, chart.Title, chart.Unit, chart.Current, want.title, want.unit, want.current)
		}
	}
	if got := countNodes(t, ctx, `#stats .stat-chart > details.trend-details`); got != 14 {
		t.Errorf("data tables = %d, want 14", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart > details.trend-details[open]`); got != 0 {
		t.Errorf("open data tables by default = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart .table-scroll`); got != 14 {
		t.Errorf("table scrollers = %d, want 14", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart [style]`); got != 0 {
		t.Errorf("inline style attributes in statistics charts = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#stats .chart-tooltip[role="tooltip"][hidden]`); got != 14 {
		t.Errorf("hidden chart tooltips = %d, want 14", got)
	}
	if got := countNodes(t, ctx, `#stats details[data-key^="stats-trends:"], #stats details.trends`); got != 0 {
		t.Errorf("old Trends by day outer details = %d, want 0", got)
	}

	reported := statsArticle + " .reported-content"
	if got := queryText(t, ctx, reported+" h4"); got != "Reported content" {
		t.Errorf("reported content heading = %q", got)
	}
	if got := countNodes(t, ctx, reported+" .reported-content-values"); got != 1 {
		t.Errorf("reported content values list = %d, want 1", got)
	}
	if got := attrTexts(t, ctx, reported+" dt"); !slices.Equal(got, []string{"Required", "Missing", "Mismatched", "Corrected"}) {
		t.Errorf("reported content labels = %v", got)
	}
	for i, field := range []string{"required", "missing", "mismatched", "corrected"} {
		want := []string{"40", "3", "1", "5"}[i]
		if got := queryText(t, ctx, fmt.Sprintf("%s dd[data-field=%s]", reported, jsLiteral(field))); got != want {
			t.Errorf("reported content %s = %q, want %q", field, got, want)
		}
	}
	if got := countNodes(t, ctx, reported+" .field.tile"); got != 4 {
		t.Errorf("reported content tiles = %d, want 4", got)
	}
	if got := countNodes(t, ctx, reported+" svg, "+reported+" canvas, "+reported+" .chart, "+reported+" .stat-chart"); got != 0 {
		t.Errorf("reported content charts or graphics = %d, want 0", got)
	}

	statsRequestCount := appFetch(t, ctx).Count
	ciPoint := evalValue[*struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}](t, ctx, `(() => {
		const plot = document.querySelector('#stats [data-focus-key="chart-plot:chart:example/app:ci"]');
		if (!plot) return null;
		plot.scrollIntoView({ block: "center" });
		const rect = plot.getBoundingClientRect();
		return { x: rect.left + 4, y: rect.top + 4 };
	})()`)
	if ciPoint == nil {
		t.Fatal("cannot find CI chart plot")
	}
	if _, err := chromedp.Run(ctx, chromedp.MouseClickXY(ciPoint.X, ciPoint.Y)); err != nil {
		t.Fatalf("mouse click on CI chart: %v", err)
	}
	if got := evalValue[string](t, ctx, `document.activeElement && document.activeElement.dataset
		? (document.activeElement.dataset.focusKey || "") : ""`); got != "chart-plot:chart:example/app:ci" {
		t.Fatalf("focused chart after click = %q, want chart-plot:chart:example/app:ci", got)
	}
	readChartTip := func(key string) homepageIntegrationTip {
		t.Helper()
		return evalValue[homepageIntegrationTip](t, ctx, fmt.Sprintf(`(() => {
			const plot = document.querySelector('#stats [data-focus-key=%s]');
			const tooltip = plot ? plot.querySelector(":scope > .chart-tooltip") : null;
			const active = plot ? plot.querySelector('[data-point][data-active="true"]') : null;
			const plotRect = plot ? plot.getBoundingClientRect() : null;
			const tipRect = tooltip ? tooltip.getBoundingClientRect() : null;
			const overlaps = Boolean(plot && tipRect && !tooltip.hidden &&
				Array.from(plot.querySelectorAll('.trend-label,.chart-empty,.bar-label,.bar-value,.bar-details,.chart-group-title')).some((node) => {
					const rect = node.getBoundingClientRect();
					return rect.width > 0 && rect.height > 0 &&
						tipRect.left < rect.right - 0.5 && rect.left < tipRect.right - 0.5 &&
						tipRect.top < rect.bottom - 0.5 && rect.top < tipRect.bottom - 0.5;
				}));
			return {
				hidden: tooltip ? tooltip.hidden : true,
				text: tooltip ? tooltip.textContent : "",
				active: plot ? plot.querySelectorAll('[data-point][data-active="true"]').length : 0,
				activeDate: active ? (active.dataset.date || "") : "",
				withinPlot: Boolean(plotRect && tipRect && !tooltip.hidden &&
					tipRect.left >= plotRect.left - 1 && tipRect.right <= plotRect.right + 1 &&
					tipRect.top >= plotRect.top - 1 && tipRect.bottom <= plotRect.bottom + 1),
				overlapsLabels: overlaps,
			};
		})()`, jsLiteral("chart-plot:"+key)))
	}
	ciKey := "chart:example/app:ci"
	focusChart := func(key string) {
		t.Helper()
		evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
			const plot = document.querySelector('#stats [data-focus-key=%s]');
			if (!plot) return false;
			plot.focus();
			return true;
		})()`, jsLiteral("chart-plot:"+key)))
	}
	pressChartKey := func(keys string) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent(keys)); err != nil {
			t.Fatalf("chart key event %q failed: %v", keys, err)
		}
	}
	if initial := readChartTip(ciKey); !initial.Hidden || initial.Active != 0 || initial.Text != "" {
		t.Errorf("initial CI tooltip = %+v, want hidden and empty", initial)
	}
	pressChartKey(kb.ArrowRight)
	if firstTip := readChartTip(ciKey); firstTip.Hidden || firstTip.Active != 1 ||
		firstTip.ActiveDate != "2026-12-15" || firstTip.Text != "2026-12-15: 10 minutes, 3 runs" ||
		!firstTip.WithinPlot || firstTip.OverlapsLabels {
		t.Errorf("CI first point tooltip = %+v", firstTip)
	}
	pressChartKey(kb.ArrowRight)
	if secondTip := readChartTip(ciKey); secondTip.Hidden || secondTip.ActiveDate != "2026-12-16" ||
		secondTip.Text != "2026-12-16: 9 minutes, 4 runs" || secondTip.OverlapsLabels {
		t.Errorf("CI second point tooltip = %+v", secondTip)
	}
	pressChartKey(kb.End)
	if endTip := readChartTip(ciKey); endTip.ActiveDate != "2026-12-16" {
		t.Errorf("CI End active date = %q", endTip.ActiveDate)
	}
	pressChartKey(kb.ArrowLeft)
	if leftTip := readChartTip(ciKey); leftTip.ActiveDate != "2026-12-15" {
		t.Errorf("CI ArrowLeft active date = %q", leftTip.ActiveDate)
	}
	pressChartKey(kb.Home)
	if homeTip := readChartTip(ciKey); homeTip.ActiveDate != "2026-12-15" {
		t.Errorf("CI Home active date = %q", homeTip.ActiveDate)
	}
	pressChartKey(kb.Escape)
	if cleared := readChartTip(ciKey); !cleared.Hidden || cleared.Active != 0 || cleared.Text != "" {
		t.Errorf("CI Escape tooltip = %+v, want hidden and cleared", cleared)
	}

	returnedKey := "chart:example/app:returned"
	focusChart(returnedKey)
	pressChartKey(kb.End)
	if tip := readChartTip(returnedKey); tip.Hidden || tip.Active != 1 || tip.ActiveDate != "2026-12-17" ||
		!tip.WithinPlot || tip.OverlapsLabels {
		t.Errorf("returns bar chart tooltip = %+v", tip)
	}
	pressChartKey(kb.Escape)
	compareKey := "chart:example/app:phase-compare"
	focusChart(compareKey)
	pressChartKey(kb.ArrowRight)
	if tip := readChartTip(compareKey); tip.Hidden || tip.Active != 1 ||
		tip.Text != "Unit (In progress → Submitted): median 1 hour · 12 times" ||
		!tip.WithinPlot || tip.OverlapsLabels {
		t.Errorf("phase compare row tooltip = %+v", tip)
	}
	pressChartKey(kb.Escape)
	assertNoAppRequest(t, ctx, statsRequestCount)

	bodyText := queryText(t, ctx, "body")
	for _, raw := range []string{
		"2026-12-17 09:55:00", "2026-12-17 08:00:00", "2026-12-16 09:00:00",
	} {
		assertNotContains(t, bodyText, raw, "body local times")
	}

	// Links, favicon, CSP, no external subresources and no console errors.
	if got := evalValue[string](t, ctx, `(() => {
		const link = document.querySelector('link[rel="icon"]');
		return link ? (link.getAttribute("href") || "") : "";
	})()`); got != "/favicon.ico" {
		t.Errorf("favicon link href = %q, want /favicon.ico", got)
	}
	issueLink := evalValue[struct {
		Href   string `json:"href"`
		Target string `json:"target"`
		Rel    string `json:"rel"`
	}](t, ctx, `(() => {
		const link = document.querySelector('#tasks details[data-key="task:example/app:9"] a.issue-link');
		return {
			href: link ? (link.getAttribute("href") || "") : "",
			target: link ? (link.getAttribute("target") || "") : "",
			rel: link ? (link.getAttribute("rel") || "") : "",
		};
	})()`)
	if issueLink.Href != "https://github.com/example/app/issues/9" || issueLink.Target != "_blank" || !strings.Contains(issueLink.Rel, "noopener") {
		t.Errorf("task issue link = %+v", issueLink)
	}
	if got := topReplayLink(t, ctx); got != (appTopReplayLink{Href: "/replay/"}) {
		t.Errorf("top replay link = %+v", got)
	}
	if got := navLinks(t, ctx); !slices.Equal(got, []appLink{
		{Href: "/", Text: "All projects", Current: "page", FocusKey: "project:all"},
		{Href: "/?project=example%2Fapp", Text: "example/app", Current: "", FocusKey: "project:example/app"},
	}) {
		t.Errorf("project nav = %+v", got)
	}
	shell := evalValue[struct {
		SkipFirst        bool    `json:"skipFirst"`
		SkipText         string  `json:"skipText"`
		SkipHref         string  `json:"skipHref"`
		SkipKey          string  `json:"skipKey"`
		MainTag          string  `json:"mainTag"`
		MainTabIndex     string  `json:"mainTabIndex"`
		MainScrollMargin float64 `json:"mainScrollMargin"`
		ReplayKey        string  `json:"replayKey"`
		ReplayCount      int     `json:"replayCount"`
		NavReplayLinks   int     `json:"navReplayLinks"`
	}](t, ctx, `(() => {
		const skip = document.querySelector('.skip-link');
		const main = document.getElementById('content');
		return {
			skipFirst: Boolean(skip) && document.body.firstElementChild === skip,
			skipText: skip ? skip.textContent.trim() : '',
			skipHref: skip ? (skip.getAttribute('href') || '') : '',
			skipKey: skip ? (skip.dataset.focusKey || '') : '',
			mainTag: main ? main.tagName : '',
			mainTabIndex: main ? (main.getAttribute('tabindex') || '') : '',
			mainScrollMargin: main ? (parseFloat(getComputedStyle(main).scrollMarginTop) || 0) : 0,
			replayKey: document.getElementById('replay-link')?.dataset.focusKey || '',
			replayCount: Array.from(document.querySelectorAll('a')).filter((a) => a.textContent.trim() === 'Replay').length,
			navReplayLinks: document.querySelectorAll('nav#projects a.replay-link[data-project]').length,
		};
	})()`)
	if !shell.SkipFirst || shell.SkipText != "Skip to content" || shell.SkipHref != "#content" || shell.SkipKey != "skip-link" {
		t.Errorf("skip link = %+v", shell)
	}
	if shell.MainTag != "MAIN" || shell.MainTabIndex != "-1" || shell.MainScrollMargin <= 0 {
		t.Errorf("main content target = %+v", shell)
	}
	if shell.ReplayKey != "replay-link" || shell.ReplayCount != 1 || shell.NavReplayLinks != 0 {
		t.Errorf("replay link uniqueness = %+v", shell)
	}
	favicon := evalValue[struct {
		Status int `json:"status"`
		Bytes  int `json:"bytes"`
	}](t, ctx, `(async () => {
		const response = await fetch("/favicon.ico");
		const body = await response.arrayBuffer();
		return { status: response.status, bytes: body.byteLength };
	})()`)
	if favicon.Status != http.StatusOK || favicon.Bytes == 0 {
		t.Errorf("GET /favicon.ico = status %d, %d bytes; want 200 with body", favicon.Status, favicon.Bytes)
	}
	subresources := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('script[src], link[href], img[src], iframe[src]')).map((el) =>
		el.getAttribute("src") || el.getAttribute("href") || "")`)
	if len(subresources) == 0 {
		t.Fatal("page has no subresources")
	}
	for _, ref := range subresources {
		if !strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "//") {
			t.Errorf("page loads non-local subresource %q", ref)
		}
	}
	crossOrigin := evalValue[[]string](t, ctx, `performance.getEntriesByType('resource')
		.map((entry) => entry.name)
		.filter((name) => !name.startsWith(location.origin))`)
	if len(crossOrigin) != 0 {
		t.Errorf("page requested external resources: %v", crossOrigin)
	}
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console errors after walkthrough load = %v, want none", errors)
	}

	// Desktop layout: all board columns share a row and the page does not overflow.
	desktopLayout := evalValue[struct {
		ScrollWidth int       `json:"scrollWidth"`
		InnerWidth  int       `json:"innerWidth"`
		ColumnTops  []float64 `json:"columnTops"`
	}](t, ctx, `(() => {
		const columns = Array.from(document.querySelectorAll('#units .unit-column'));
		return {
			scrollWidth: document.documentElement.scrollWidth,
			innerWidth: window.innerWidth,
			columnTops: columns.map((column) => column.getBoundingClientRect().top),
		};
	})()`)
	if desktopLayout.ScrollWidth > desktopLayout.InnerWidth {
		t.Errorf("desktop scrollWidth = %d, greater than viewport %d", desktopLayout.ScrollWidth, desktopLayout.InnerWidth)
	}
	for _, top := range desktopLayout.ColumnTops[1:] {
		if top != desktopLayout.ColumnTops[0] {
			t.Errorf("desktop board columns are not in one row: tops=%v", desktopLayout.ColumnTops)
			break
		}
	}

	// Keep a mix of collapsed and expanded sections and unit cards, then open
	// task, decision and trends controls, focus a summary and scroll, and refresh
	// at 5 seconds with a mutated walkthrough sample.
	appToggleSelector(t, ctx, "#needs .section-toggle")
	beforeRefreshStates := appSectionStates(t, ctx)
	for _, state := range beforeRefreshStates {
		wantExpanded := "false"
		switch state.ID {
		case "anomalies", "tasks", "decisions":
			wantExpanded = "true"
		case "needs":
			wantExpanded = "false"
		}
		if _, collapsible := collapsibleLabels[state.ID]; collapsible {
			if state.Expanded != wantExpanded || (wantExpanded == "true" && state.BodyHidden) || (wantExpanded == "false" && !state.BodyHidden) {
				t.Errorf("section %s before refresh = %+v, want expanded=%q", state.ID, state, wantExpanded)
			}
		}
	}
	beforeRefreshUnits := appOpenUnitCardIDs(t, ctx)
	if !slices.Equal(beforeRefreshUnits, []string{"18", "13"}) {
		t.Fatalf("expanded unit cards before refresh = %v, want [18 13]", beforeRefreshUnits)
	}
	beforeRefreshColumns := appOpenUnitColumnKeys(t, ctx)
	if !slices.Equal(beforeRefreshColumns, []string{"ready-to-land", "done"}) {
		t.Fatalf("expanded unit columns before refresh = %v, want [ready-to-land done]", beforeRefreshColumns)
	}
	if got := queryText(t, ctx, statsArticle+" .key-card[data-card=tokens] .stat-value"); got != "120K tokens" {
		t.Errorf("token card before refresh = %q, want 120K tokens", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:tokens"] .chart-current`); got != "Latest: 10K tokens (exact 10,000)" {
		t.Errorf("token chart current before refresh = %q", got)
	}
	opened := evalValue[homepageControlState](t, ctx, `(() => {
		const task = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		const decision = document.querySelector('#decisions details[data-key="decision:example/app:9"]');
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const healthy = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		if (!task || !decision || !method || !token || !healthy) return { openKeys: [], focus: '', scrollY: -1 };
		task.open = true;
		decision.open = true;
		method.open = true;
		token.open = true;
		healthy.open = true;
		const summary = token.querySelector(':scope > summary');
		summary.focus();
		window.scrollTo(0, 500);
		return {
			openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
			focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
			scrollY: window.scrollY,
		};
	})()`)
	if opened.Focus != "chart:example/app:tokens" {
		t.Fatalf("focused control = %q, want chart:example/app:tokens", opened.Focus)
	}
	if opened.ScrollY <= 0 {
		t.Fatalf("page did not scroll, scrollY = %v", opened.ScrollY)
	}
	sticky := evalValue[struct {
		HeaderPosition string  `json:"headerPosition"`
		ScrollY        float64 `json:"scrollY"`
		StatusTop      float64 `json:"statusTop"`
		StatusBottom   float64 `json:"statusBottom"`
		StatusVisible  bool    `json:"statusVisible"`
		InnerHeight    float64 `json:"innerHeight"`
	}](t, ctx, `(() => {
		const header = document.querySelector('header');
		const status = document.getElementById('status');
		const rect = status ? status.getBoundingClientRect() : null;
		return {
			headerPosition: header ? getComputedStyle(header).position : '',
			scrollY: window.scrollY,
			statusTop: rect ? rect.top : -1,
			statusBottom: rect ? rect.bottom : -1,
			statusVisible: Boolean(status && status.getClientRects().length > 0),
			innerHeight: window.innerHeight,
		};
	})()`)
	if sticky.HeaderPosition != "sticky" || sticky.ScrollY <= 0 || !sticky.StatusVisible ||
		sticky.StatusTop < 0 || sticky.StatusBottom > sticky.InnerHeight {
		t.Errorf("sticky status after scroll = %+v, want visible inside viewport", sticky)
	}

	beforeRefresh := appFetch(t, ctx).Count
	advanceApp(t, ctx, 4900*time.Millisecond)
	assertNoAppRequest(t, ctx, beforeRefresh)
	advanceApp(t, ctx, 100*time.Millisecond)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:05:00+08:00", "Updated integration question", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-16 19:05:00 UTC-07:00")
	refreshedOverview := readHomepageOverview(t, ctx)
	if refreshedOverview.Hidden || refreshedOverview.Display == "none" {
		t.Errorf("overview after refresh is hidden: %+v", refreshedOverview)
	}
	assertHomepageOverviewItems(t, refreshedOverview, []overviewExpectation{
		{"needs", "Needs you", "2", "needs"},
		{"anomalies", "Active anomalies", "2", "anomalies"},
		{"open-tasks", "Open tasks", "1", "tasks"},
		{"open-units", "Open units", "11", "units"},
		{"in-progress", "In progress", "7", "units"},
		{"returned", "Returned", "0", "units"},
		{"waiting", "Waiting", "2", "units"},
		{"blocked", "Blocked", "2", "units"},
		{"unusually-long", "Unusually long", "0", "units"},
		{"decisions-changed", "Decisions changed", "1", "decisions"},
		{"sessions-flagged", "Sessions flagged", "1", "sessions"},
	})

	afterRefresh := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	for _, want := range []string{
		"task:example/app:9", "decision:example/app:9",
		"stats-method:example/app", "chart:example/app:tokens", "sessions-healthy",
	} {
		if !slices.Contains(afterRefresh.OpenKeys, want) {
			t.Errorf("open controls after refresh = %v, missing %q", afterRefresh.OpenKeys, want)
		}
	}
	if afterRefresh.Focus != opened.Focus {
		t.Errorf("focus after refresh = %q, want %q", afterRefresh.Focus, opened.Focus)
	}
	if afterRefresh.ScrollY != opened.ScrollY {
		t.Errorf("scrollY after refresh = %v, want %v", afterRefresh.ScrollY, opened.ScrollY)
	}
	if got := queryText(t, ctx, statsArticle+" .key-card[data-card=tokens] .stat-value"); got != "150K tokens" {
		t.Errorf("token card after refresh = %q, want 150K tokens", got)
	}
	if got := queryText(t, ctx, statsArticle+" .key-card[data-card=tokens] .stat-meta"); got != "Exact: 150,000 tokens" {
		t.Errorf("token card meta after refresh = %q", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:tokens"] .chart-current`); got != "Latest: 40K tokens (exact 40,000)" {
		t.Errorf("token chart current after refresh = %q", got)
	}
	if got := evalValue[[]string](t, ctx, `(() => {
		const details = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const rows = details ? Array.from(details.querySelectorAll("tbody tr")) : [];
		const last = rows[rows.length - 1];
		return last ? Array.from(last.children).map((td) => td.textContent || "") : [];
	})()`); !slices.Equal(got, []string{"2026-12-17", "40,000", "20,000", "6,000", "12,000", "2,000"}) {
		t.Errorf("token data table last row after refresh = %v", got)
	}
	wantRefreshedCounts := map[string]string{
		"needs":     "(2)",
		"anomalies": "(active 2 · main issue not recorded)",
		"tasks":     "(2)",
		"decisions": "(6 · 2 user)",
	}
	for _, state := range appSectionStates(t, ctx) {
		before, collapsible := findSectionState(beforeRefreshStates, state.ID)
		if !collapsible {
			t.Errorf("section %s missing before refresh", state.ID)
			continue
		}
		if state.OuterHidden != before.OuterHidden || state.HasToggle != before.HasToggle ||
			state.Expanded != before.Expanded || state.Controls != before.Controls ||
			state.BodyID != before.BodyID || state.BodyHidden != before.BodyHidden ||
			state.BodyDisplay != before.BodyDisplay || state.Label != before.Label {
			t.Errorf("section %s state after refresh = %+v, want collapse state of %+v", state.ID, state, before)
		}
		if want, ok := wantRefreshedCounts[state.ID]; ok && state.Count != want {
			t.Errorf("section %s count after refresh = %q, want %q", state.ID, state.Count, want)
		}
	}
	if afterUnits := appOpenUnitCardIDs(t, ctx); !slices.Equal(afterUnits, beforeRefreshUnits) {
		t.Errorf("expanded unit cards after refresh = %v, want %v", afterUnits, beforeRefreshUnits)
	}
	if afterColumns := appOpenUnitColumnKeys(t, ctx); !slices.Equal(afterColumns, beforeRefreshColumns) {
		t.Errorf("expanded unit columns after refresh = %v, want %v", afterColumns, beforeRefreshColumns)
	}
	if newCard := readHomepageUnitCard(t, ctx, `#units .unit-card[data-id="41"]`); newCard.Expanded != "false" || !newCard.DetailsHidden {
		t.Errorf("new unit card 41 after refresh = %+v, want collapsed", newCard)
	}
	if n := countNodes(t, ctx, "#anomalies article.anomaly"); n != 2 {
		t.Errorf("#anomalies anomaly cards after refresh = %d, want 2", n)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Updated integration question", "content after refresh")
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="2"]`), "Additional question after refresh", "second waiting item after refresh")

	// The refreshed sample adds an anomaly dismissal batch: selecting the
	// dismissal filter and opening the batch must not send requests.
	beforeFilterClick := appFetch(t, ctx)
	clickDecisionFilter(t, ctx, `#decisions .decision-filter-button[data-decision-filter="anomaly_dismissal"]`)
	clickDecisionSummary(t, ctx, "dismissal batch", `#decisions details.decision-batch`)
	if after := appFetch(t, ctx); after.Count != beforeFilterClick.Count {
		t.Errorf("decision filter and batch clicks made %d new fetches, want 0", after.Count-beforeFilterClick.Count)
	}
	beforeView := readDecisionFilterView(t, ctx)
	if !slices.Equal(beforeView.Pressed, []string{"false", "false", "false", "true"}) ||
		!slices.Equal(beforeView.Hidden, []string{"user", "agent"}) ||
		!beforeView.FoldOpen || beforeView.FoldHidden || beforeView.Expanded != "true" {
		t.Errorf("decision filter view after clicks = %+v", beforeView)
	}
	batchSummary := queryText(t, ctx, `#decisions details[data-key="decision-batch:101,102"] > summary`)
	if want := "2 decisions · 2 anomalies · known upstream issue · 2026-12-16 18:45:00 UTC-07:00"; batchSummary != want {
		t.Errorf("dismissal batch summary = %q, want %q", batchSummary, want)
	}
	if got := attrValues(t, ctx, `#decisions details[data-key="decision-batch:101,102"] details.decision-row`, "id"); !slices.Equal(got, []string{"101", "102"}) {
		t.Errorf("dismissal batch row ids = %v, want [101 102]", got)
	}
	if got := queryText(t, ctx, `#decisions details[data-key="decision:example/app:101"] .decision-category`); got != "Anomaly dismissal" {
		t.Errorf("dismissal decision category = %q, want Anomaly dismissal", got)
	}

	// The refreshed sample adds unknown-status and overflowing-column units:
	// Other appears, and the in-progress remainder sits in a collapse control.
	if got := attrValues(t, ctx, "#units .unit-column", "column"); !slices.Equal(got, []string{"queued", "in-progress", "in-review", "ready-to-land", "done", "other"}) {
		t.Errorf("board columns after refresh = %v", got)
	}
	otherCol := homepageUnitColumnStateFor(t, ctx, "other")
	if otherCol.Collapsible != "true" || otherCol.Expanded != "false" || !otherCol.TogglePresent ||
		otherCol.ToggleExpanded != "false" || otherCol.ToggleControls != "units-column-other-body" ||
		otherCol.ToggleFocusKey != "units-column:other" || otherCol.BodyID != "units-column-other-body" ||
		!otherCol.BodyHidden || otherCol.BodyVisible || otherCol.VisibleCards != 0 || otherCol.Cards != 1 ||
		otherCol.Count != "1" || !otherCol.CountVisible {
		t.Errorf("new Other column after refresh = %+v, want collapsed by default with visible header count", otherCol)
	}
	otherCard := queryText(t, ctx, `#units [data-column="other"] .unit-card[data-id="41"]`)
	for _, want := range []string{"example/app#41", "Unknown status unit", "Mystery"} {
		assertContains(t, otherCard, want, "Other column card")
	}
	homepageIntegrationClick(t, ctx, `#units .unit-column[data-column="other"] .column-toggle`)
	if openedOther := homepageUnitColumnStateFor(t, ctx, "other"); openedOther.Expanded != "true" || openedOther.ToggleExpanded != "true" ||
		openedOther.BodyHidden || !openedOther.BodyVisible || openedOther.VisibleCards != 1 {
		t.Errorf("Other column after click = %+v, want expanded with visible card", openedOther)
	}
	expandedWithOther := appOpenUnitColumnKeys(t, ctx)
	if !slices.Equal(expandedWithOther, []string{"ready-to-land", "done", "other"}) {
		t.Errorf("expanded unit columns after opening Other = %v, want [ready-to-land done other]", expandedWithOther)
	}
	assertContains(t, queryText(t, ctx, `#units [data-column="in-progress"] .column-count`), "7", "in-progress count")
	collapse := `#units details[data-key="units-collapse:in-progress"]`
	assertContains(t, queryText(t, ctx, collapse+" > summary"), "2 more: 2 In progress", "collapse summary")
	if got := evalValue[string](t, ctx, `document.querySelector('#units details[data-key="units-collapse:in-progress"] > summary')?.getAttribute("aria-label") || ""`); got != "More in In progress: 2 more: 2 In progress" {
		t.Errorf("collapse summary aria-label = %q", got)
	}
	if got := attrValues(t, ctx, collapse+" .unit-card", "id"); !slices.Equal(got, []string{"33", "34"}) {
		t.Errorf("collapsed in-progress cards = %v, want [33 34]", got)
	}

	if got := evalValue[bool](t, ctx, `(() => {
		const collapse = document.querySelector('#units details[data-key="units-collapse:in-progress"]');
		if (!collapse) return false;
		collapse.open = true;
		const summary = collapse.querySelector(':scope > summary');
		summary.focus();
		window.scrollTo(0, 450);
		return collapse.open && document.activeElement === summary && window.scrollY > 0;
	})()`); !got {
		t.Fatal("collapse control did not open, focus and scroll")
	}
	secondState := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	if secondState.Focus != "units-collapse:in-progress" {
		t.Fatalf("collapse focus = %q, want units-collapse:in-progress", secondState.Focus)
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:10:00+08:00", "Refreshed integration question", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-16 19:10:00 UTC-07:00")

	thirdState := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	for _, want := range []string{
		"task:example/app:9", "decision:example/app:9",
		"stats-method:example/app", "chart:example/app:tokens", "units-collapse:in-progress",
		"decision-batch:101,102", anomalyGroupKey, "sessions-healthy",
	} {
		if !slices.Contains(thirdState.OpenKeys, want) {
			t.Errorf("open controls after second refresh = %v, missing %q", thirdState.OpenKeys, want)
		}
	}
	assertHomepageDecisionView(t, ctx, beforeView)
	if !homepageAnomalyGroupOpen(t, ctx, anomalyGroupKey) {
		t.Error("anomaly group closed after second refresh")
	}
	if thirdState.Focus != secondState.Focus {
		t.Errorf("focus after second refresh = %q, want %q", thirdState.Focus, secondState.Focus)
	}
	if thirdState.ScrollY != secondState.ScrollY {
		t.Errorf("scrollY after second refresh = %v, want %v", thirdState.ScrollY, secondState.ScrollY)
	}
	if afterUnits := appOpenUnitCardIDs(t, ctx); !slices.Equal(afterUnits, beforeRefreshUnits) {
		t.Errorf("expanded unit cards after second refresh = %v, want %v", afterUnits, beforeRefreshUnits)
	}
	if afterColumns := appOpenUnitColumnKeys(t, ctx); !slices.Equal(afterColumns, expandedWithOther) {
		t.Errorf("expanded unit columns after second refresh = %v, want %v", afterColumns, expandedWithOther)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Refreshed integration question", "content after second refresh")

	if !evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector('#units .unit-card[data-id="18"] .unit-toggle');
		if (!toggle) return false;
		toggle.focus({ preventScroll: true });
		return document.activeElement === toggle;
	})()`) {
		t.Fatal("could not focus expanded unit card 18 toggle")
	}
	beforeThird := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	if beforeThird.Focus != "unit-toggle:unit:active:example/app:18" {
		t.Fatalf("unit toggle focus = %q, want unit-toggle:unit:active:example/app:18", beforeThird.Focus)
	}
	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:15:00+08:00", "Third refresh integration question", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-16 19:15:00 UTC-07:00")
	fourthState := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	for _, want := range []string{
		"task:example/app:9", "decision:example/app:9",
		"stats-method:example/app", "chart:example/app:tokens", "units-collapse:in-progress",
		"decision-batch:101,102", anomalyGroupKey, "sessions-healthy",
	} {
		if !slices.Contains(fourthState.OpenKeys, want) {
			t.Errorf("open controls after third refresh = %v, missing %q", fourthState.OpenKeys, want)
		}
	}
	assertHomepageDecisionView(t, ctx, beforeView)
	if !homepageAnomalyGroupOpen(t, ctx, anomalyGroupKey) {
		t.Error("anomaly group closed after third refresh")
	}
	if fourthState.Focus != beforeThird.Focus {
		t.Errorf("focus after third refresh = %q, want %q", fourthState.Focus, beforeThird.Focus)
	}
	if fourthState.ScrollY != beforeThird.ScrollY {
		t.Errorf("scrollY after third refresh = %v, want %v", fourthState.ScrollY, beforeThird.ScrollY)
	}
	if afterUnits := appOpenUnitCardIDs(t, ctx); !slices.Equal(afterUnits, beforeRefreshUnits) {
		t.Errorf("expanded unit cards after third refresh = %v, want %v", afterUnits, beforeRefreshUnits)
	}
	if afterColumns := appOpenUnitColumnKeys(t, ctx); !slices.Equal(afterColumns, expandedWithOther) {
		t.Errorf("expanded unit columns after third refresh = %v, want %v", afterColumns, expandedWithOther)
	}
	if after19 := readHomepageUnitCard(t, ctx, `#units .unit-card[data-id="19"]`); after19.Expanded != "false" || !after19.DetailsHidden {
		t.Errorf("collapsed unit card 19 after third refresh = %+v, want collapsed", after19)
	}
	for _, state := range appSectionStates(t, ctx) {
		before, ok := findSectionState(beforeRefreshStates, state.ID)
		if !ok {
			t.Errorf("section %s missing before refresh", state.ID)
			continue
		}
		if state.OuterHidden != before.OuterHidden || state.HasToggle != before.HasToggle ||
			state.Expanded != before.Expanded || state.Controls != before.Controls ||
			state.BodyID != before.BodyID || state.BodyHidden != before.BodyHidden ||
			state.BodyDisplay != before.BodyDisplay || state.Label != before.Label {
			t.Errorf("section %s state after third refresh = %+v, want collapse state of %+v", state.ID, state, before)
		}
		if want, ok := wantRefreshedCounts[state.ID]; ok && state.Count != want {
			t.Errorf("section %s count after third refresh = %q, want %q", state.ID, state.Count, want)
		}
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Third refresh integration question", "content after third refresh")

	if !evalValue[bool](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		if (!details || !summary) return false;
		details.open = true;
		summary.focus();
		return details.open && document.activeElement === summary;
	})()`) {
		t.Fatal("could not open and focus healthy sessions summary before refresh")
	}
	beforeHealthy := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	if beforeHealthy.Focus != "sessions-healthy" {
		t.Fatalf("healthy sessions focus = %q, want sessions-healthy", beforeHealthy.Focus)
	}
	advanceApp(t, ctx, 5*time.Second)
	fifth := waitAppRequest(t, api)
	assertDashboardRequest(t, fifth, "")
	replyApp(t, fifth, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:20:00+08:00", "Fourth refresh integration question", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-16 19:20:00 UTC-07:00")
	fifthState := evalValue[homepageControlState](t, ctx, `(() => ({
		openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
		focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
		scrollY: window.scrollY,
	}))()`)
	if !slices.Contains(fifthState.OpenKeys, "sessions-healthy") || fifthState.Focus != "sessions-healthy" {
		t.Errorf("healthy sessions state after refresh = %+v, want open and focused summary", fifthState)
	}
	if fifthState.ScrollY != beforeHealthy.ScrollY {
		t.Errorf("scrollY after healthy sessions refresh = %v, want %v", fifthState.ScrollY, beforeHealthy.ScrollY)
	}
	if visible := evalValue[int](t, ctx, `Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card'))
		.filter((card) => card.checkVisibility()).length`); visible != 2 {
		t.Errorf("visible healthy session cards after refresh = %d, want 2", visible)
	}
	if finalOverview := readHomepageOverview(t, ctx); len(finalOverview.Items) != 11 || finalOverview.Hidden {
		t.Errorf("overview after fourth refresh = %+v, want 11 visible items", finalOverview)
	}

	// 360px layout: no page overflow and fields stack in one column.
	expandSection(t, ctx, "needs")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("set narrow viewport: %v", err)
	}
	settleAppFrames(t, ctx)
	narrow := evalValue[struct {
		ScrollWidth     int  `json:"scrollWidth"`
		BodyScrollWidth int  `json:"bodyScrollWidth"`
		InnerWidth      int  `json:"innerWidth"`
		Stacked         bool `json:"stacked"`
		SameLeft        bool `json:"sameLeft"`
	}](t, ctx, `(() => {
		const fields = document.querySelector('#needs .waiting-item .fields');
		const dt = fields.querySelector('dt');
		const dd = fields.querySelector('dd');
		return {
			scrollWidth: document.documentElement.scrollWidth,
			bodyScrollWidth: document.body.scrollWidth,
			innerWidth: window.innerWidth,
			stacked: dd.getBoundingClientRect().top >= dt.getBoundingClientRect().bottom - 1,
			sameLeft: Math.abs(dd.getBoundingClientRect().left - dt.getBoundingClientRect().left) <= 1,
		};
	})()`)
	if narrow.InnerWidth != 360 {
		t.Errorf("narrow viewport width = %d, want 360", narrow.InnerWidth)
	}
	if narrow.ScrollWidth > narrow.InnerWidth || narrow.BodyScrollWidth > narrow.InnerWidth {
		t.Errorf("narrow page scrollWidth = %d / %d, greater than viewport %d", narrow.ScrollWidth, narrow.BodyScrollWidth, narrow.InnerWidth)
	}
	if !narrow.Stacked || !narrow.SameLeft {
		t.Errorf("narrow fields are not in a single column: stacked=%v sameLeft=%v", narrow.Stacked, narrow.SameLeft)
	}
	checkToggleMetrics(360)
}

func homepageIntegrationSingleProjectSample(t *testing.T) map[string]any {
	t.Helper()
	doc := sampleDocument(t, "walkthrough")
	active, ok := doc["active"].(map[string]any)
	if !ok {
		t.Fatal("walkthrough sample active section is invalid")
	}
	units, ok := active["units"].([]any)
	if !ok || len(units) == 0 {
		t.Fatal("walkthrough sample has no root units")
	}
	unit, ok := units[0].(map[string]any)
	if !ok {
		t.Fatal("walkthrough sample root unit is invalid")
	}
	unit["blocked"] = []any{map[string]any{
		"kind": "dependency",
		"text": "waiting for Unit 5 in example/web to land",
		"item": map[string]any{
			"id": 5, "kind": "unit", "title": "Web shared component",
			"issue": "example/web#5", "status": "In progress",
		},
	}}
	return doc
}

type homepageCardLinkState struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Text        string `json:"text"`
	Href        string `json:"href"`
	Class       string `json:"class"`
	ToggleLabel string `json:"toggleLabel"`
}

func readHomepageCardLinks(t *testing.T, ctx context.Context) []homepageCardLinkState {
	t.Helper()
	return evalValue[[]homepageCardLinkState](t, ctx, `Array.from(document.querySelectorAll("#units .unit-card")).map((card) => {
		const link = card.querySelector(":scope > .unit-title a.issue-link");
		const toggle = card.querySelector(".unit-toggle");
		return {
			id: card.dataset.id || "",
			project: card.dataset.project || "",
			text: link ? link.textContent : "",
			href: link ? (link.getAttribute("href") || "") : "",
			class: link ? (link.className || "") : "",
			toggleLabel: toggle ? (toggle.getAttribute("aria-label") || "") : "",
		};
	})`)
}

// TestHomepageIntegrationSingleProjectDedup checks that a selected project
// shortens same-project issue text and omits row project labels while keeping
// cross-project labels, data attributes, hrefs and all-project rendering.
func TestHomepageIntegrationSingleProjectDedup(t *testing.T) {
	t.Parallel()

	t.Run("selected project", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/?project=example%2Fapp")
		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "project=example%2Fapp")
		replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationSingleProjectSample(t)))
		waitAppState(t, ctx, "ok")
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
			t.Fatalf("set desktop viewport: %v", err)
		}
		settleAppFrames(t, ctx)
		expandSection(t, ctx, "tasks")
		expandUnitColumn(t, ctx, "ready-to-land")
		expandUnitColumn(t, ctx, "done")
		expandUnitCard(t, ctx, `#units .unit-card[data-id="13"]`)
		expandUnitCard(t, ctx, `#units .unit-card[data-id="18"]`)
		expandUnitCard(t, ctx, `#units .unit-card[data-id="21"]`)

		top := readHomepageTopBlockers(t, ctx)
		if top.Heading != "Top blockers (3)" || top.Count != "(3)" || top.MainItems != 3 {
			t.Errorf("single-project Top blockers = %+v, want Top blockers (3)", top)
		}
		if len(top.MainRows) != 3 {
			t.Fatalf("single-project Top blocker rows = %d, want 3", len(top.MainRows))
		}
		if got := top.MainRows[0]; !got.LinkPresent || got.LinkText != "#17" || !strings.Contains(got.LinkClass, "issue-id") ||
			got.LinkHref != "https://github.com/example/app/issues/17" || got.Title != "Statistics trend chart" || got.Count != "1 unit" {
			t.Errorf("single-project first Top blocker = %+v, want shortened #17 link", got)
		}
		if got := top.MainRows[1]; !got.LinkPresent || got.LinkText != "example/web#5" ||
			got.LinkHref != "https://github.com/example/web/issues/5" || got.Title != "Web shared component" || got.Count != "1 unit" {
			t.Errorf("single-project cross-project Top blocker = %+v, want full example/web#5 link", got)
		}
		if got := top.MainRows[2]; got.LinkPresent || got.Text != "Waiting for a decision: Deploy to the test environment?" || got.Count != "1 unit" {
			t.Errorf("single-project pending Top blocker = %+v, want pending decision text", got)
		}

		links := readHomepageCardLinks(t, ctx)
		if len(links) != 7 {
			t.Fatalf("card links = %d, want 7", len(links))
		}
		for _, link := range links {
			if link.Project != "example/app" || link.Text != "#"+link.ID || !strings.Contains(link.Class, "issue-id") ||
				link.Href != "https://github.com/example/app/issues/"+link.ID ||
				link.ToggleLabel != "Details for example/app#"+link.ID {
				t.Errorf("single-project card link = %+v, want shortened #%s with full details label", link, link.ID)
			}
		}
		if got := queryText(t, ctx, `#units .unit-card[data-id="13"] .task-badge`); got != "task #9" {
			t.Errorf("single-project task badge = %q, want task #9", got)
		}
		if got := evalValue[string](t, ctx, `document.querySelector('#units .unit-card[data-id="13"] .task-badge').getAttribute('href') || ''`); got != "https://github.com/example/app/issues/9" {
			t.Errorf("single-project task badge href = %q, want example/app issue 9", got)
		}
		if got := queryText(t, ctx, `#units .unit-card[data-id="18"] .blocked-row a.issue-link`); got != "#17" {
			t.Errorf("single-project blocked link = %q, want #17", got)
		}
		if got := evalValue[string](t, ctx, `document.querySelector('#units .unit-card[data-id="18"] .blocked-row a.issue-link').getAttribute('href') || ''`); got != "https://github.com/example/app/issues/17" {
			t.Errorf("single-project blocked link href = %q, want example/app issue 17", got)
		}
		if got := queryText(t, ctx, `#units .unit-card[data-id="21"] .blocked-row a.issue-link`); got != "example/web#5" {
			t.Errorf("single-project cross-project blocked link = %q, want example/web#5", got)
		}
		if got := queryText(t, ctx, `#units .unit-card[data-id="21"] .summary-blocked`); got != "1 blocked" {
			t.Errorf("single-project card 21 blocked summary = %q, want 1 blocked", got)
		}

		taskRow := `#tasks details[data-key="task:example/app:9"]`
		if n := countNodes(t, ctx, taskRow+" > summary > .project"); n != 0 {
			t.Errorf("single-project task summary has %d project labels, want 0", n)
		}
		if got := queryText(t, ctx, taskRow+" > summary a.issue-link"); got != "#9" {
			t.Errorf("single-project task issue link = %q, want #9", got)
		}
		if got := queryText(t, ctx, taskRow+" > summary .blocked-count"); got != "2 blocked" {
			t.Errorf("single-project task blocked count = %q, want 2 blocked", got)
		}
		if evalValue[bool](t, ctx, `(() => {
			const row = document.querySelector(`+jsLiteral(taskRow)+`);
			const summary = row ? row.querySelector(":scope > summary") : null;
			if (!summary) return false;
			summary.click();
			return row.open;
		})()`) != true {
			t.Fatal("single-project task row did not expand")
		}
		if n := countNodes(t, ctx, taskRow+" .task-unit .project"); n != 0 {
			t.Errorf("single-project expanded task units have %d project labels, want 0", n)
		}
		unitLinks := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll(`+jsLiteral(taskRow+` .task-unit > .meta > a.issue-link`)+`)).map((node) => node.textContent || "")`)
		if len(unitLinks) == 0 {
			t.Fatal("single-project expanded task has no unit links")
		}
		for i, text := range unitLinks {
			if !strings.HasPrefix(text, "#") {
				t.Errorf("single-project expanded task unit link %d = %q, want shortened #N", i, text)
			}
		}
		rootRow := `#tasks details[data-key="units-without-task"]`
		if got := queryText(t, ctx, rootRow+" > summary .blocked-count"); got != "1 blocked" {
			t.Errorf("single-project root units blocked count = %q, want 1 blocked", got)
		}
		if got := queryText(t, ctx, rootRow+` .task-unit[data-id="21"] > .meta > a.issue-link`); got != "#21" {
			t.Errorf("single-project root unit issue link = %q, want #21", got)
		}
		if n := countNodes(t, ctx, rootRow+` .task-unit[data-id="21"] > .meta > .project`); n != 0 {
			t.Errorf("single-project root unit has %d project labels, want 0", n)
		}
	})

	t.Run("all projects", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/")
		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "")
		replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationSingleProjectSample(t)))
		waitAppState(t, ctx, "ok")
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
			t.Fatalf("set desktop viewport: %v", err)
		}
		settleAppFrames(t, ctx)
		expandSection(t, ctx, "tasks")
		expandUnitColumn(t, ctx, "ready-to-land")
		expandUnitColumn(t, ctx, "done")
		expandUnitCard(t, ctx, `#units .unit-card[data-id="13"]`)

		top := readHomepageTopBlockers(t, ctx)
		if top.Heading != "Top blockers (3)" || len(top.MainRows) != 3 {
			t.Fatalf("all-project Top blockers = %+v, want Top blockers (3)", top)
		}
		if got := top.MainRows[0]; got.LinkText != "example/app#17" || got.LinkHref != "https://github.com/example/app/issues/17" {
			t.Errorf("all-project first Top blocker = %+v, want full example/app#17", got)
		}
		if got := top.MainRows[1]; got.LinkText != "example/web#5" || got.LinkHref != "https://github.com/example/web/issues/5" {
			t.Errorf("all-project second Top blocker = %+v, want full example/web#5", got)
		}
		for _, link := range readHomepageCardLinks(t, ctx) {
			if link.Text != "example/app#"+link.ID || link.Href != "https://github.com/example/app/issues/"+link.ID ||
				link.Project != "example/app" || link.ToggleLabel != "Details for example/app#"+link.ID {
				t.Errorf("all-project card link = %+v, want full example/app#%s", link, link.ID)
			}
		}
		if got := queryText(t, ctx, `#units .unit-card[data-id="13"] .task-badge`); got != "task example/app#9" {
			t.Errorf("all-project task badge = %q, want task example/app#9", got)
		}
		taskRow := `#tasks details[data-key="task:example/app:9"]`
		if got := queryText(t, ctx, taskRow+" > summary > .project"); got != "example/app" {
			t.Errorf("all-project task summary project = %q, want example/app", got)
		}
		if got := queryText(t, ctx, taskRow+" > summary a.issue-link"); got != "example/app#9" {
			t.Errorf("all-project task issue link = %q, want example/app#9", got)
		}
		if got := queryText(t, ctx, taskRow+` .task-unit[data-id="12"] > .meta > .project`); got != "example/app" {
			t.Errorf("all-project task unit project = %q, want example/app", got)
		}
		if got := queryText(t, ctx, taskRow+` .task-unit[data-id="12"] > .meta > a.issue-link`); got != "example/app#12" {
			t.Errorf("all-project task unit issue link = %q, want example/app#12", got)
		}
		if got := queryText(t, ctx, `#units .unit-card[data-id="21"] .blocked-row a.issue-link`); got != "example/web#5" {
			t.Errorf("all-project cross-project blocked link = %q, want example/web#5", got)
		}
	})
}

func findSectionState(states []appSectionState, id string) (appSectionState, bool) {
	for _, state := range states {
		if state.ID == id {
			return state, true
		}
	}
	return appSectionState{}, false
}

func overviewCounts(state homepageOverviewState) []string {
	out := make([]string, len(state.Items))
	for i, item := range state.Items {
		out[i] = item.Key + "=" + item.Count
	}
	return out
}

func zeroOverviewExpectations() []overviewExpectation {
	return []overviewExpectation{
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
}

// TestHomepageIntegrationErrorAndStaleRecovery checks that refresh errors and
// missing-section responses keep the displayed homepage content and that a
// later successful refresh replaces it.
func TestHomepageIntegrationErrorAndStaleRecovery(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replyApp(t, first, http.StatusOK, "application/json", homepageIntegrationBatchSample(t, "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	for _, state := range appSectionStates(t, ctx) {
		if want, ok := map[string]string{
			"needs":     "(1)",
			"anomalies": "(active 1 · main issue not recorded)",
			"tasks":     "(2)",
			"decisions": "(6 · 2 user)",
		}[state.ID]; ok {
			if state.Count != want || state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none" {
				t.Errorf("section %s after initial load = %+v, want count %q collapsed", state.ID, state, want)
			}
		}
	}
	readyBefore := homepageUnitColumnStateFor(t, ctx, "ready-to-land")
	if readyBefore.Collapsible != "true" || readyBefore.Expanded != "false" || readyBefore.ToggleExpanded != "false" ||
		!readyBefore.BodyHidden || readyBefore.VisibleCards != 0 || readyBefore.Count != "1" || !readyBefore.CountVisible {
		t.Errorf("ready-to-land after initial load = %+v, want collapsed with visible header count", readyBefore)
	}
	doneBefore := homepageUnitColumnStateFor(t, ctx, "done")
	if doneBefore.Collapsible != "true" || doneBefore.Expanded != "false" || !doneBefore.BodyHidden ||
		doneBefore.VisibleCards != 0 || doneBefore.Count != "2" || !doneBefore.CountVisible {
		t.Errorf("done after initial load = %+v, want collapsed with visible header count", doneBefore)
	}
	beforeOverview := readHomepageOverview(t, ctx)
	if beforeOverview.Hidden || beforeOverview.Display == "none" {
		t.Fatalf("overview after initial load is hidden: %+v", beforeOverview)
	}
	assertHomepageOverviewItems(t, beforeOverview, walkthroughOverviewExpectations())
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	expandUnitColumn(t, ctx, "ready-to-land")
	expandUnitCard(t, ctx, `#units .unit-card[data-id="12"]`)
	clickDecisionFilter(t, ctx, `#decisions .decision-filter-button[data-decision-filter="anomaly_dismissal"]`)
	clickDecisionSummary(t, ctx, "dismissal batch", `#decisions details.decision-batch`)
	anomalyGroupKey := "anomaly-group:example/app:issue-unrecorded:architect"
	if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const summary = document.querySelector(%s);
		if (!summary) return false;
		summary.click();
		return true;
	})()`, jsLiteral(`#anomalies details[data-key="`+anomalyGroupKey+`"] > summary`))) {
		t.Fatal("cannot open anomaly group before error")
	}
	beforeView := readDecisionFilterView(t, ctx)
	if !slices.Equal(beforeView.Pressed, []string{"false", "false", "false", "true"}) ||
		!beforeView.FoldOpen || beforeView.FoldHidden ||
		!homepageAnomalyGroupOpen(t, ctx, anomalyGroupKey) {
		t.Fatalf("state before refresh error = view %+v groupOpen %v", beforeView, homepageAnomalyGroupOpen(t, ctx, anomalyGroupKey))
	}
	before := appSectionStates(t, ctx)
	beforeColumns := appOpenUnitColumnKeys(t, ctx)
	if !slices.Equal(beforeColumns, []string{"ready-to-land"}) {
		t.Fatalf("expanded unit columns before error = %v, want [ready-to-land]", beforeColumns)
	}
	beforeCards := appOpenUnitCardIDs(t, ctx)
	if !slices.Equal(beforeCards, []string{"12"}) {
		t.Fatalf("expanded unit cards before error = %v, want [12]", beforeCards)
	}
	statsState := evalValue[homepageControlState](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		if (!method || !token) return { openKeys: [], focus: '', scrollY: -1 };
		method.open = true;
		token.open = true;
		const summary = token.querySelector(":scope > summary");
		summary.focus();
		window.scrollTo(0, 400);
		return {
			openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
			focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
			scrollY: window.scrollY,
		};
	})()`)
	if statsState.Focus != "chart:example/app:tokens" || statsState.ScrollY <= 0 {
		t.Fatalf("statistics open/focus/scroll = %+v", statsState)
	}
	statsArticleSelector := `#stats article.stats[data-project="example/app"]`
	statsContent := queryText(t, ctx, statsArticleSelector)
	checkStatsAfter := func(what string) {
		t.Helper()
		got := evalValue[homepageControlState](t, ctx, `(() => ({
			openKeys: Array.from(document.querySelectorAll('main section details[data-key][open]')).map((el) => el.dataset.key),
			focus: document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || '') : '',
			scrollY: window.scrollY,
		}))()`)
		for _, key := range []string{"stats-method:example/app", "chart:example/app:tokens"} {
			if !slices.Contains(got.OpenKeys, key) {
				t.Errorf("%s: open statistics details = %v, missing %q", what, got.OpenKeys, key)
			}
		}
		if got.Focus != statsState.Focus {
			t.Errorf("%s: focus = %q, want %q", what, got.Focus, statsState.Focus)
		}
		if got.ScrollY != statsState.ScrollY {
			t.Errorf("%s: scrollY = %v, want %v", what, got.ScrollY, statsState.ScrollY)
		}
		if content := queryText(t, ctx, statsArticleSelector); content != statsContent {
			t.Errorf("%s: displayed statistics changed", what)
		}
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "stale after error")
	assertContains(t, status, appLocalTime("2026-12-17T10:00:00+08:00"), "stale after error")
	if got := appSectionStates(t, ctx); !slices.Equal(got, before) {
		t.Errorf("section states after refresh error = %+v, want %+v", got, before)
	}
	assertHomepageDecisionView(t, ctx, beforeView)
	if !homepageAnomalyGroupOpen(t, ctx, anomalyGroupKey) {
		t.Error("anomaly group closed after refresh error")
	}
	if got := attrValues(t, ctx, `#decisions details.decision-batch details.decision-row`, "id"); !slices.Equal(got, []string{"101", "102"}) {
		t.Errorf("dismissal batch rows after refresh error = %v, want [101 102]", got)
	}
	if got := readHomepageOverview(t, ctx); got.Hidden != beforeOverview.Hidden || !slices.Equal(overviewCounts(got), overviewCounts(beforeOverview)) {
		t.Errorf("overview after refresh error = %+v, want %+v", got, beforeOverview)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content after error")
	assertContains(t, queryText(t, ctx, "#tasks"), "Deliver the Dashboard web page", "content after error")
	if n := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item[data-id="1"]').getClientRects().length`); n == 0 {
		t.Error("expanded Needs you content should stay visible after error")
	}
	if n := appUnexpectedEmptyMarkers(t, ctx); n != 0 {
		t.Errorf("error wrote %d unexpected empty section markers", n)
	}
	if got := appOpenUnitColumnKeys(t, ctx); !slices.Equal(got, beforeColumns) {
		t.Errorf("expanded unit columns after refresh error = %v, want %v", got, beforeColumns)
	}
	if got := appOpenUnitCardIDs(t, ctx); !slices.Equal(got, beforeCards) {
		t.Errorf("expanded unit cards after refresh error = %v, want %v", got, beforeCards)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); got.Expanded != "true" || got.BodyHidden ||
		!got.BodyVisible || got.VisibleCards != 1 || !got.CountVisible {
		t.Errorf("ready-to-land after refresh error = %+v, want expanded with visible card", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "done"); got.Expanded != "false" || !got.BodyHidden || got.VisibleCards != 0 {
		t.Errorf("done after refresh error = %+v, want collapsed hidden cards", got)
	}
	if top := readHomepageTopBlockers(t, ctx); top.Heading != "Top blockers (2)" || top.MainItems != 2 {
		t.Errorf("Top blockers after refresh error = %+v, want two items", top)
	}
	checkStatsAfter("refresh error")

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T11:00:00+08:00"
	delete(doc, "stats")
	homepageIntegrationAddDismissalBatch(t, doc)
	replyApp(t, third, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "stale after missing sections")
	assertContains(t, status, appLocalTime("2026-12-17T10:00:00+08:00"), "stale after missing sections")
	assertNotContains(t, status, appLocalTime("2026-12-17T11:00:00+08:00"), "stale after missing sections")
	if got := appSectionStates(t, ctx); !slices.Equal(got, before) {
		t.Errorf("section states after missing sections = %+v, want %+v", got, before)
	}
	assertHomepageDecisionView(t, ctx, beforeView)
	if !homepageAnomalyGroupOpen(t, ctx, anomalyGroupKey) {
		t.Error("anomaly group closed after missing sections")
	}
	if got := readHomepageOverview(t, ctx); got.Hidden != beforeOverview.Hidden || !slices.Equal(overviewCounts(got), overviewCounts(beforeOverview)) {
		t.Errorf("overview after missing sections = %+v, want %+v", got, beforeOverview)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content after missing sections")
	if got := appOpenUnitColumnKeys(t, ctx); !slices.Equal(got, beforeColumns) {
		t.Errorf("expanded unit columns after missing sections = %v, want %v", got, beforeColumns)
	}
	if got := appOpenUnitCardIDs(t, ctx); !slices.Equal(got, beforeCards) {
		t.Errorf("expanded unit cards after missing sections = %v, want %v", got, beforeCards)
	}
	checkStatsAfter("missing sections")

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusOK, "application/json", homepageIntegrationBatchSample(t, "2026-12-17T10:05:00+08:00", "Recovered integration question"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	if got := appSectionStates(t, ctx); !slices.Equal(got, before) {
		t.Errorf("section states after stale recovery = %+v, want %+v", got, before)
	}
	assertHomepageDecisionView(t, ctx, beforeView)
	if !homepageAnomalyGroupOpen(t, ctx, anomalyGroupKey) {
		t.Error("anomaly group closed after stale recovery")
	}
	recoveredOverview := readHomepageOverview(t, ctx)
	if recoveredOverview.Hidden || recoveredOverview.Display == "none" {
		t.Errorf("overview hidden after stale recovery: %+v", recoveredOverview)
	}
	assertHomepageOverviewItems(t, recoveredOverview, walkthroughOverviewExpectations())
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Recovered integration question", "content after stale recovery")
	if n := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item[data-id="1"]').getClientRects().length`); n == 0 {
		t.Error("expanded Needs you content should stay visible after stale recovery")
	}
	if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
		t.Errorf("section hidden states after recovery = %v, want all visible", hidden)
	}
	if got := appOpenUnitColumnKeys(t, ctx); !slices.Equal(got, beforeColumns) {
		t.Errorf("expanded unit columns after stale recovery = %v, want %v", got, beforeColumns)
	}
	if got := appOpenUnitCardIDs(t, ctx); !slices.Equal(got, beforeCards) {
		t.Errorf("expanded unit cards after stale recovery = %v, want %v", got, beforeCards)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); got.Expanded != "true" || got.BodyHidden ||
		!got.BodyVisible || got.VisibleCards != 1 {
		t.Errorf("ready-to-land after stale recovery = %+v, want expanded with visible card", got)
	}
	if got := homepageUnitColumnStateFor(t, ctx, "done"); got.Expanded != "false" || !got.BodyHidden || got.VisibleCards != 0 {
		t.Errorf("done after stale recovery = %+v, want collapsed hidden cards", got)
	}
	if top := readHomepageTopBlockers(t, ctx); top.Heading != "Top blockers (2)" || top.MainItems != 2 {
		t.Errorf("Top blockers after stale recovery = %+v, want two items", top)
	}
	checkStatsAfter("stale recovery")
}

// TestHomepageIntegrationUnknownProjectAndNoProjects checks the unknown-project
// and empty-sample states and their recovery through normal refreshes.
func TestHomepageIntegrationUnknownProjectAndNoProjects(t *testing.T) {
	t.Parallel()

	t.Run("unknown project", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/?project=missing%2Frepo")

		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "project=missing%2Frepo")
		if initialOverview := readHomepageOverview(t, ctx); !initialOverview.Hidden || len(initialOverview.Items) != 0 {
			t.Errorf("overview before first response = %+v, want hidden and empty", initialOverview)
		}
		replyApp(t, first, http.StatusNotFound, "application/problem+json",
			[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
		waitAppState(t, ctx, "unknown-project")
		if hidden := sectionHiddenStates(t, ctx); !allTrue(hidden) {
			t.Errorf("section hidden states = %v, want all hidden", hidden)
		}
		if unknownOverview := readHomepageOverview(t, ctx); !unknownOverview.Hidden || unknownOverview.Display != "none" {
			t.Errorf("overview in unknown-project state = %+v, want hidden", unknownOverview)
		}
		for _, state := range appSectionStates(t, ctx) {
			if state.Count != "" || !state.OuterHidden {
				t.Errorf("section %s in unknown-project state = %+v, want outer hidden with empty count", state.ID, state)
			}
			if state.HasToggle && (state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none") {
				t.Errorf("section %s inner state changed in unknown-project state: %+v", state.ID, state)
			}
		}
		assertNoStatsPlaceholders(t, ctx)
		status := queryStatusText(t, ctx)
		assertContains(t, status, "missing/repo", "unknown-project status")
		assertContains(t, status, "available projects: example/app", "unknown-project status")
		if got := evalValue[string](t, ctx, `document.querySelector('#status a[href="/"]')?.textContent || ""`); got != "All projects" {
			t.Errorf("unknown-project All projects link = %q", got)
		}

		advanceApp(t, ctx, 5*time.Second)
		second := waitAppRequest(t, api)
		assertDashboardRequest(t, second, "project=missing%2Frepo")
		replyApp(t, second, http.StatusOK, "application/json", appSampleProjectWithNow(t, "missing/repo", "2026-12-17T10:00:00+08:00", ""))
		waitAppState(t, ctx, "ok")
		waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
		recoveredOverview := readHomepageOverview(t, ctx)
		if recoveredOverview.Hidden || recoveredOverview.Display == "none" {
			t.Errorf("overview hidden after unknown-project recovery: %+v", recoveredOverview)
		}
		assertHomepageOverviewItems(t, recoveredOverview, walkthroughOverviewExpectations())
		if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
			t.Errorf("section hidden states after recovery = %v, want all visible", hidden)
		}
		for _, state := range appSectionStates(t, ctx) {
			want, collapsible := map[string]string{
				"needs":     "(1)",
				"anomalies": "(active 1 · main issue not recorded)",
				"tasks":     "(2)",
				"decisions": "(4 · 2 user)",
			}[state.ID]
			if !collapsible {
				if state.HasToggle || state.BodyHidden || state.Count != "" {
					t.Errorf("section %s after unknown-project recovery = %+v, want open without a count", state.ID, state)
				}
				continue
			}
			if state.OuterHidden || state.Count != want || state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none" {
				t.Errorf("section %s after unknown-project recovery = %+v, want outer visible with count %q collapsed", state.ID, state, want)
			}
		}
		queuedCol := homepageUnitColumnStateFor(t, ctx, "queued")
		if queuedCol.Priority != "true" || queuedCol.Count != "2" || !queuedCol.CountVisible ||
			queuedCol.Blocked != "2 blocked" || !queuedCol.BlockedVisible || queuedCol.VisibleCards != 2 {
			t.Errorf("queued column after unknown-project recovery = %+v, want priority with two visible cards", queuedCol)
		}
		inProgressCol := homepageUnitColumnStateFor(t, ctx, "in-progress")
		if inProgressCol.Priority != "true" || inProgressCol.VisibleCards != 2 {
			t.Errorf("in-progress column after unknown-project recovery = %+v, want priority with two visible cards", inProgressCol)
		}
		readyCol := homepageUnitColumnStateFor(t, ctx, "ready-to-land")
		if readyCol.Expanded != "false" || !readyCol.BodyHidden || readyCol.VisibleCards != 0 || readyCol.Count != "1" {
			t.Errorf("ready-to-land column after unknown-project recovery = %+v, want collapsed hidden card", readyCol)
		}
		doneCol := homepageUnitColumnStateFor(t, ctx, "done")
		if doneCol.Expanded != "false" || !doneCol.BodyHidden || doneCol.VisibleCards != 0 || doneCol.Count != "2" {
			t.Errorf("done column after unknown-project recovery = %+v, want collapsed hidden cards", doneCol)
		}
		if top := readHomepageTopBlockers(t, ctx); top.Heading != "Top blockers (2)" || top.MainItems != 2 {
			t.Errorf("Top blockers after unknown-project recovery = %+v, want two items", top)
		}
		assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content after unknown-project recovery")
		expandSection(t, ctx, "needs")
		if n := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item[data-id="1"]').getClientRects().length`); n == 0 {
			t.Error("Needs you content should be visible after expanding the recovered section")
		}
	})

	t.Run("no projects", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/")

		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "")
		replySample(t, first, "empty")
		waitAppState(t, ctx, "no-projects")
		assertContains(t, queryStatusText(t, ctx), "No projects registered", "no-projects status")
		noProjectsOverview := readHomepageOverview(t, ctx)
		if noProjectsOverview.Hidden || noProjectsOverview.Display == "none" {
			t.Errorf("overview hidden in no-projects state: %+v", noProjectsOverview)
		}
		assertHomepageOverviewItems(t, noProjectsOverview, zeroOverviewExpectations())
		wantEmpties := map[string][]string{
			"needs":     {"Nothing is waiting for you."},
			"anomalies": {"No anomalies."},
			"tasks":     {"No open task."},
			"units":     {"None", "None", "None", "None", "None"},
			"sessions":  {"None"},
			"decisions": {"None"},
			"stats":     {"None"},
		}
		for id, want := range wantEmpties {
			if got := attrTexts(t, ctx, fmt.Sprintf("#%s [data-empty]", id)); !slices.Equal(got, want) {
				t.Errorf("section %s empty markers = %v, want %v", id, got, want)
			}
		}
		top := readHomepageTopBlockers(t, ctx)
		if top.Heading != "Top blockers (0)" || top.Count != "(0)" || top.Empty != "No blocked units." ||
			top.EmptyData || top.MainItems != 0 || top.MorePresent {
			t.Errorf("no-projects Top blockers = %+v, want empty state without fake counts", top)
		}
		for _, key := range []string{"queued", "in-progress", "in-review", "ready-to-land", "done"} {
			column := homepageUnitColumnStateFor(t, ctx, key)
			if !slices.Contains(column.Classes, "is-empty") || column.Count != "0" || !column.CountVisible ||
				column.EmptyText != "None" || !column.EmptyData || column.TogglePresent || column.BodyPresent ||
				column.Cards != 0 || column.VisibleCards != 0 || column.Priority != "" || column.Collapsible != "" {
				t.Errorf("no-projects %s column = %+v, want compact empty column", key, column)
			}
		}
		if n := countNodes(t, ctx, `#stats .stat-chart, #stats .key-card, #stats .reported-content, #stats .stats-window`); n != 0 {
			t.Errorf("no-projects statistics rendered %d chart or key card nodes, want 0", n)
		}
		for _, state := range appSectionStates(t, ctx) {
			want, collapsible := map[string]string{"needs": "(0)", "anomalies": "(0)", "tasks": "(0)", "decisions": "(0)"}[state.ID]
			if !collapsible {
				if state.HasToggle || state.BodyHidden || state.Count != "" {
					t.Errorf("section %s in no-projects state = %+v, want open without a count", state.ID, state)
				}
				continue
			}
			if state.Count != want || state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none" {
				t.Errorf("section %s in no-projects state = %+v, want count %q collapsed", state.ID, state, want)
			}
		}
		for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
			expandSection(t, ctx, id)
		}
		expanded := appSectionStates(t, ctx)
		for _, state := range expanded {
			if _, collapsible := map[string]string{"needs": "", "anomalies": "", "tasks": "", "decisions": ""}[state.ID]; collapsible {
				if state.Expanded != "true" || state.BodyHidden || state.BodyDisplay == "none" {
					t.Errorf("section %s should be expanded in no-projects state: %+v", state.ID, state)
				}
				body := queryText(t, ctx, "#"+state.ID+" [data-section-body]")
				for _, part := range map[string][]string{
					"needs":     {"Nothing is waiting for you."},
					"anomalies": {"These anomalies are handled by agent sessions, not by you.", "No anomalies."},
					"tasks":     {"No open task."},
					"decisions": {"None"},
				}[state.ID] {
					assertContains(t, body, part, "expanded "+state.ID+" body in no-projects state")
				}
				if n := evalValue[int](t, ctx, fmt.Sprintf(`document.querySelector(%s).getClientRects().length`, jsLiteral("#"+state.ID+" [data-empty]"))); n == 0 {
					t.Errorf("section %s empty state should be visible after expanding", state.ID)
				}
			}
		}

		advanceApp(t, ctx, 5*time.Second)
		second := waitAppRequest(t, api)
		assertDashboardRequest(t, second, "")
		replySample(t, second, "walkthrough")
		waitAppState(t, ctx, "ok")
		waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
		recoveredOverview := readHomepageOverview(t, ctx)
		if recoveredOverview.Hidden || recoveredOverview.Display == "none" {
			t.Errorf("overview hidden after projects recover: %+v", recoveredOverview)
		}
		assertHomepageOverviewItems(t, recoveredOverview, walkthroughOverviewExpectations())
		before := expanded
		for _, state := range appSectionStates(t, ctx) {
			prev, ok := findSectionState(before, state.ID)
			if !ok {
				t.Errorf("section %s missing before recovery", state.ID)
				continue
			}
			if state.Expanded != prev.Expanded || state.BodyHidden != prev.BodyHidden || state.BodyDisplay != prev.BodyDisplay {
				t.Errorf("section %s state after projects recover = %+v, want %+v", state.ID, state, prev)
			}
			if want, ok := map[string]string{
				"needs":     "(1)",
				"anomalies": "(active 1 · main issue not recorded)",
				"tasks":     "(2)",
				"decisions": "(4 · 2 user)",
			}[state.ID]; ok && state.Count != want {
				t.Errorf("section %s count after projects recover = %q, want %q", state.ID, state.Count, want)
			}
		}
		assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content after projects recover")
		if n := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item[data-id="1"]').getClientRects().length`); n == 0 {
			t.Error("Needs you content should stay visible after projects recover")
		}
		if got := navLinks(t, ctx); len(got) != 2 {
			t.Errorf("project nav after projects recover = %+v, want All projects and project links", got)
		}
		if top := readHomepageTopBlockers(t, ctx); top.Heading != "Top blockers (2)" || top.MainItems != 2 {
			t.Errorf("Top blockers after projects recover = %+v, want two items", top)
		}
		if column := homepageUnitColumnStateFor(t, ctx, "queued"); column.Priority != "true" || column.VisibleCards != 2 {
			t.Errorf("queued column after projects recover = %+v, want priority with two visible cards", column)
		}
		if column := homepageUnitColumnStateFor(t, ctx, "in-progress"); column.Priority != "true" || column.VisibleCards != 2 {
			t.Errorf("in-progress column after projects recover = %+v, want priority with two visible cards", column)
		}
		if column := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); column.Expanded != "false" || !column.BodyHidden || column.VisibleCards != 0 {
			t.Errorf("ready-to-land column after projects recover = %+v, want collapsed hidden card", column)
		}
		if column := homepageUnitColumnStateFor(t, ctx, "done"); column.Expanded != "false" || !column.BodyHidden || column.VisibleCards != 0 {
			t.Errorf("done column after projects recover = %+v, want collapsed hidden cards", column)
		}
	})
}

// TestHomepageIntegrationIncompleteModuleRecovery checks that a failed module
// load shows the incomplete hint without content and recovers on the next read
// without reloading the page.
func TestHomepageIntegrationIncompleteModuleRecovery(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var pageLoads atomic.Int32
	var mu sync.Mutex
	failedOnce := false
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		switch r.URL.Path {
		case "/":
			pageLoads.Add(1)
		case "/render.js":
			mu.Lock()
			first := !failedOnce
			failedOnce = true
			mu.Unlock()
			if first {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return true
			}
		}
		return false
	})
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installPersistentConsoleErrorCapture())

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count after incomplete render = %d, want 1", got)
	}
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("incomplete render wrote %d empty section markers", n)
	}
	if n := countNodes(t, ctx, "#needs .waiting-item"); n != 0 {
		t.Errorf("incomplete render showed %d waiting items", n)
	}
	assertNoStatsPlaceholders(t, ctx)
	if incompleteOverview := readHomepageOverview(t, ctx); !incompleteOverview.Hidden || len(incompleteOverview.Items) != 0 {
		t.Errorf("overview during incomplete load = %+v, want hidden and empty", incompleteOverview)
	}
	for _, state := range appSectionStates(t, ctx) {
		if state.Count != "" || state.BodyHidden != state.HasToggle {
			t.Errorf("section %s during incomplete load = %+v, want empty count and initial hidden body", state.ID, state)
		}
		if state.HasToggle && state.Expanded != "false" {
			t.Errorf("section %s toggled during incomplete load: %+v", state.ID, state)
		}
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "Restored after incomplete"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	if got := pageLoads.Load(); got != 1 {
		t.Errorf("page reloaded during incomplete recovery: load count = %d, want 1", got)
	}
	recoveredOverview := readHomepageOverview(t, ctx)
	if recoveredOverview.Hidden || recoveredOverview.Display == "none" {
		t.Errorf("overview hidden after incomplete recovery: %+v", recoveredOverview)
	}
	assertHomepageOverviewItems(t, recoveredOverview, walkthroughOverviewExpectations())
	for _, state := range appSectionStates(t, ctx) {
		if want, ok := map[string]string{
			"needs":     "(1)",
			"anomalies": "(active 1 · main issue not recorded)",
			"tasks":     "(2)",
			"decisions": "(4 · 2 user)",
		}[state.ID]; ok {
			if state.Count != want || state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none" {
				t.Errorf("section %s after incomplete recovery = %+v, want count %q collapsed", state.ID, state, want)
			}
		}
		if state.OuterHidden {
			t.Errorf("section %s stayed hidden after incomplete recovery", state.ID)
		}
	}
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	for _, id := range []string{"needs", "anomalies", "tasks", "units", "trains", "sessions", "decisions", "stats"} {
		if got := strings.TrimSpace(queryText(t, ctx, "#"+id+" [data-section-body]")); got == "" {
			t.Errorf("section %s did not recover after incomplete state", id)
		}
		if n := evalValue[int](t, ctx, fmt.Sprintf(`document.querySelector(%s).getClientRects().length`, jsLiteral("#"+id+" [data-section-body]"))); n == 0 {
			t.Errorf("section %s body did not recover visibly after incomplete state", id)
		}
	}
	top := readHomepageTopBlockers(t, ctx)
	if top.Heading != "Top blockers (2)" || top.MainItems != 2 {
		t.Errorf("Top blockers after incomplete recovery = %+v, want two items", top)
	}
	if column := homepageUnitColumnStateFor(t, ctx, "queued"); column.Priority != "true" || column.VisibleCards != 2 || column.Blocked != "2 blocked" {
		t.Errorf("queued column after incomplete recovery = %+v, want priority with two visible blocked cards", column)
	}
	if column := homepageUnitColumnStateFor(t, ctx, "in-progress"); column.Priority != "true" || column.VisibleCards != 2 {
		t.Errorf("in-progress column after incomplete recovery = %+v, want priority with two visible cards", column)
	}
	if column := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); column.Expanded != "false" || !column.BodyHidden || column.VisibleCards != 0 {
		t.Errorf("ready-to-land column after incomplete recovery = %+v, want collapsed hidden card", column)
	}
	if column := homepageUnitColumnStateFor(t, ctx, "done"); column.Expanded != "false" || !column.BodyHidden || column.VisibleCards != 0 {
		t.Errorf("done column after incomplete recovery = %+v, want collapsed hidden cards", column)
	}
	expandUnitColumn(t, ctx, "ready-to-land")
	if card := readHomepageUnitCard(t, ctx, `#units .unit-card[data-id="12"]`); card.StatusText != "Boarded" || !card.TimingVisible ||
		!strings.Contains(card.Timing, "45 minutes") {
		t.Errorf("ready-to-land card 12 after incomplete recovery = %+v, want visible Boarded timing", card)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Restored after incomplete", "content after incomplete recovery")
	if n := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item[data-id="1"]').getClientRects().length`); n == 0 {
		t.Error("Needs you waiting item should be visible after incomplete recovery")
	}
	if got := countNodes(t, ctx, "#stats .stat-chart"); got != 14 {
		t.Errorf("statistics charts after incomplete recovery = %d, want 14", got)
	}
	if got := queryText(t, ctx, `#stats .key-card[data-card="tokens"] .stat-value`); got != "120K tokens" {
		t.Errorf("token key card after incomplete recovery = %q, want 120K tokens", got)
	}
	if errors := appConsoleErrors(t, ctx); len(errors) == 0 {
		t.Error("expected the failed render module load to be logged")
	}
}

// TestHomepageIntegrationRefreshControls checks pause, manual refresh, the
// changed-since-last-viewed marker and sticky status visibility on the served
// walkthrough page.
func TestHomepageIntegrationRefreshControls(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("set desktop viewport: %v", err)
	}
	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	controls := evalValue[struct {
		ToggleText   string `json:"toggleText"`
		MarkerHidden bool   `json:"markerHidden"`
		MarkerText   string `json:"markerText"`
		MarkText     string `json:"markText"`
	}](t, ctx, `(() => {
		const marker = document.getElementById("changed-marker");
		return {
			toggleText: (document.getElementById("refresh-toggle")?.textContent || "").trim(),
			markerHidden: marker ? marker.hidden : false,
			markerText: marker ? (marker.textContent || "").trim() : "",
			markText: (document.getElementById("mark-viewed")?.textContent || "").trim(),
		};
	})()`)
	if controls.ToggleText != "Pause refresh" || !controls.MarkerHidden ||
		!strings.Contains(controls.MarkerText, "Changed since last viewed") || controls.MarkText != "Mark as viewed" {
		t.Errorf("initial refresh controls = %+v", controls)
	}

	appToggleSelector(t, ctx, "#refresh-toggle")
	fetchBefore := appFetch(t, ctx).Count
	advanceApp(t, ctx, 5*time.Second)
	assertNoAppRequest(t, ctx, fetchBefore)

	appToggleSelector(t, ctx, "#refresh-now")
	manual := waitAppRequest(t, api)
	assertDashboardRequest(t, manual, "")
	replyApp(t, manual, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:05:00+08:00", "Integration manual question", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	if got := readAppRefreshControls(t, ctx); got.ToggleText != "Resume refresh" || got.MarkerHidden {
		t.Errorf("controls after manual refresh while paused = %+v", got)
	}
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil {
		t.Error("manual refresh did not keep a last-viewed baseline")
	}

	fetchBefore = appFetch(t, ctx).Count
	appToggleSelector(t, ctx, "#mark-viewed")
	if got := readAppRefreshControls(t, ctx); !got.MarkerHidden {
		t.Errorf("changed marker after Mark as viewed = %+v", got)
	}
	assertNoAppRequest(t, ctx, fetchBefore)

	appToggleSelector(t, ctx, "#refresh-toggle")
	if got := readAppRefreshControls(t, ctx).ToggleText; got != "Pause refresh" {
		t.Errorf("refresh toggle text after resume = %q", got)
	}
	advanceApp(t, ctx, 5*time.Second)
	scheduled := waitAppRequest(t, api)
	assertDashboardRequest(t, scheduled, "")
	replyApp(t, scheduled, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:10:00+08:00", "Integration manual question", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:10:00+08:00"))
	if got := readAppRefreshControls(t, ctx); !got.MarkerHidden {
		t.Errorf("changed marker shown for now-only refresh = %+v", got)
	}

	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	sticky := evalValue[struct {
		ScrollY       float64 `json:"scrollY"`
		StatusTop     float64 `json:"statusTop"`
		StatusBottom  float64 `json:"statusBottom"`
		ToggleBottom  float64 `json:"toggleBottom"`
		NowBottom     float64 `json:"nowBottom"`
		InnerHeight   float64 `json:"innerHeight"`
		StatusLeft    float64 `json:"statusLeft"`
		StatusRight   float64 `json:"statusRight"`
		InnerWidth    float64 `json:"innerWidth"`
		StatusVisible bool    `json:"statusVisible"`
	}](t, ctx, `(() => {
		window.scrollTo(0, document.documentElement.scrollHeight);
		const status = document.getElementById("status").getBoundingClientRect();
		const toggle = document.getElementById("refresh-toggle").getBoundingClientRect();
		const now = document.getElementById("refresh-now").getBoundingClientRect();
		return {
			scrollY: window.scrollY,
			statusTop: status.top,
			statusBottom: status.bottom,
			toggleBottom: toggle.bottom,
			nowBottom: now.bottom,
			innerHeight: window.innerHeight,
			statusLeft: status.left,
			statusRight: status.right,
			innerWidth: window.innerWidth,
			statusVisible: document.getElementById("status").getClientRects().length > 0,
		};
	})()`)
	if sticky.ScrollY <= 0 {
		t.Fatalf("page did not scroll before sticky check: %+v", sticky)
	}
	if !sticky.StatusVisible || sticky.StatusTop < 0 || sticky.StatusBottom > sticky.InnerHeight ||
		sticky.StatusLeft < 0 || sticky.StatusRight > sticky.InnerWidth ||
		sticky.ToggleBottom > sticky.InnerHeight || sticky.NowBottom > sticky.InnerHeight {
		t.Errorf("status or refresh controls hidden while scrolled = %+v", sticky)
	}
}

type homepageIntegrationRefreshState struct {
	Focus         string         `json:"focus"`
	Selection     string         `json:"selection"`
	BoardScroll   float64        `json:"boardScroll"`
	ScrollY       float64        `json:"scrollY"`
	OpenTask      bool           `json:"openTask"`
	OpenDecision  bool           `json:"openDecision"`
	OpenTrends    bool           `json:"openTrends"`
	OpenChart     bool           `json:"openChart"`
	OpenCollapse  bool           `json:"openCollapse"`
	OpenCard      bool           `json:"openCard"`
	SegmentTitle  string         `json:"segmentTitle"`
	Breakdown     string         `json:"breakdown"`
	Mutations     map[string]int `json:"mutations"`
	MainMutations int            `json:"mainMutations"`
}

func installHomepageIntegrationObservers(t *testing.T, ctx context.Context) {
	t.Helper()
	if !evalValue[bool](t, ctx, `(() => {
		for (const observer of window.__integrationObservers || []) observer.disconnect();
		window.__integrationObservers = [];
		window.__integrationMutations = {};
		window.__integrationMainMutations = 0;
		for (const section of document.querySelectorAll("main > section")) {
			const body = section.querySelector("[data-section-body]");
			if (!body) continue;
			window.__integrationMutations[section.id] = 0;
			const observer = new MutationObserver((records) => {
				window.__integrationMutations[section.id] += records.length;
			});
			observer.observe(body, { subtree: true, childList: true, attributes: true, characterData: true });
			window.__integrationObservers.push(observer);
		}
		const main = document.querySelector("main");
		if (main) {
			const observer = new MutationObserver((records) => {
				window.__integrationMainMutations += records.length;
			});
			observer.observe(main, { subtree: true, childList: true, attributes: true, characterData: true });
			window.__integrationObservers.push(observer);
		}
		return Boolean(main);
	})()`) {
		t.Fatal("failed to install integration mutation observers")
	}
}

func resetHomepageIntegrationMutations(t *testing.T, ctx context.Context) {
	t.Helper()
	if !evalValue[bool](t, ctx, `(() => {
		for (const key of Object.keys(window.__integrationMutations || {})) window.__integrationMutations[key] = 0;
		window.__integrationMainMutations = 0;
		return true;
	})()`) {
		t.Fatal("failed to reset integration mutation counts")
	}
}

func waitHomepageIntegrationCondition(t *testing.T, ctx context.Context, expr string) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err := browser.WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Evaluate[bool](expr))
	})
	if err != nil {
		t.Fatalf("failed waiting for page condition: %v", err)
	}
}

// TestHomepageIntegrationRefreshPreservesInteractiveState checks that 5-second
// refreshes keep focus, selection, inner and window scroll, open details,
// #486 section and card state and tooltips for every interactive control kind
// while changed data updates only its own section.
func TestHomepageIntegrationRefreshPreservesInteractiveState(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(700, 800)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
	doc := sampleDocument(t, "walkthrough")
	doc["projects"] = []any{"example/app", "example/web"}
	active := doc["active"].(map[string]any)
	units := append([]any{}, active["units"].([]any)...)
	for id := 30; id <= 34; id++ {
		units = append(units, homepageIntegrationExtraUnit(id, "example/app", "In progress"))
	}
	units = append(units, homepageIntegrationExtraUnit(41, "example/app", "Mystery"))
	active["units"] = units
	waitTrainsRefresh := func(t *testing.T, observeBefore, projects int) {
		t.Helper()
		waitAppObserveSettled(t, ctx, observeBefore+2*projects)
		waitHomepageIntegrationCondition(t, ctx, `document.querySelector('#trains [data-section-body]')?.textContent === "Trains data unavailable."`)
	}
	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	observeBefore := appFetch(t, ctx).ObserveCount
	replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "ok")
	waitTrainsRefresh(t, observeBefore, len(doc["projects"].([]any)))
	for _, id := range []string{"needs", "anomalies", "tasks", "decisions"} {
		expandSection(t, ctx, id)
	}
	expandUnitColumn(t, ctx, "ready-to-land")
	setup := evalValue[struct {
		BoardScroll float64 `json:"boardScroll"`
		ScrollY     float64 `json:"scrollY"`
		Selection   string  `json:"selection"`
		Segment     string  `json:"segment"`
		Breakdown   string  `json:"breakdown"`
	}](t, ctx, `(() => {
		for (const key of [
			"task:example/app:9",
			"decision:example/app:10",
			"stats-method:example/app",
			"chart:example/app:tokens",
			"units-collapse:in-progress",
		]) {
			const details = document.querySelector('main details[data-key="' + key + '"]');
			if (details) details.open = true;
		}
		const toggle18 = document.querySelector('#units .unit-card[data-id="18"] .unit-toggle');
		if (toggle18) toggle18.click();
		const board = document.querySelector('#units .units-board');
		board.scrollLeft = 140;
		window.scrollTo(0, 260);
		const title = document.querySelector('#units .unit-card[data-id="18"] .title');
		let selection = "";
		if (title && title.firstChild) {
			const range = document.createRange();
			range.setStart(title.firstChild, 0);
			range.setEnd(title.firstChild, Math.min(5, title.firstChild.textContent.length));
			const current = window.getSelection();
			current.removeAllRanges();
			current.addRange(range);
			selection = current.toString();
		}
		const segment = document.querySelector('#tasks details[data-key="task:example/app:9"] .progress-segment');
		const breakdown = document.querySelector('#tasks details[data-key="task:example/app:9"] .progress-breakdown');
		return {
			boardScroll: board.scrollLeft,
			scrollY: window.scrollY,
			selection,
			segment: segment ? (segment.getAttribute("title") || "") : "",
			breakdown: breakdown ? (breakdown.textContent || "") : "",
		};
	})()`)
	if setup.BoardScroll <= 0 || setup.ScrollY <= 0 || setup.Selection == "" ||
		setup.Segment == "" || setup.Breakdown == "" {
		t.Fatalf("integration refresh setup = %+v", setup)
	}
	setUnitTitle := func(doc map[string]any, id int, title string) {
		for _, raw := range doc["active"].(map[string]any)["units"].([]any) {
			entry := raw.(map[string]any)
			item := entry["item"].(map[string]any)
			if fmt.Sprint(item["id"]) == fmt.Sprint(id) {
				item["title"] = title
			}
		}
	}
	captureState := func() homepageIntegrationRefreshState {
		t.Helper()
		return evalValue[homepageIntegrationRefreshState](t, ctx, `(async () => {
			await new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
			const toggle18 = document.querySelector('#units .unit-card[data-id="18"] .unit-toggle');
			const details18 = toggle18 ? document.getElementById(toggle18.getAttribute("aria-controls") || "") : null;
			const segment = document.querySelector('#tasks details[data-key="task:example/app:9"] .progress-segment');
			const breakdown = document.querySelector('#tasks details[data-key="task:example/app:9"] .progress-breakdown');
			return {
				focus: document.activeElement && document.activeElement.dataset
					? (document.activeElement.dataset.focusKey || "") : "",
				selection: window.getSelection().toString(),
				boardScroll: (document.querySelector("#units .units-board") || {}).scrollLeft || 0,
				scrollY: window.scrollY,
				openTask: Boolean(document.querySelector('#tasks details[data-key="task:example/app:9"]')?.open),
				openDecision: Boolean(document.querySelector('#decisions details[data-key="decision:example/app:10"]')?.open),
				openTrends: Boolean(document.querySelector('#stats details[data-key="stats-method:example/app"]')?.open),
				openChart: Boolean(document.querySelector('#stats details[data-key="chart:example/app:tokens"]')?.open),
				openCollapse: Boolean(document.querySelector('#units details[data-key="units-collapse:in-progress"]')?.open),
				openCard: Boolean(toggle18 && toggle18.getAttribute("aria-expanded") === "true" &&
					details18 && !details18.hidden),
				segmentTitle: segment ? (segment.getAttribute("title") || "") : "",
				breakdown: breakdown ? (breakdown.textContent || "") : "",
				mutations: Object.assign({}, window.__integrationMutations || {}),
				mainMutations: window.__integrationMainMutations || 0,
			};
		})()`)
	}
	focusSelector := func(selector string) string {
		t.Helper()
		key := evalValue[string](t, ctx, fmt.Sprintf(`(() => {
			const node = document.querySelector(%s);
			if (!node) return "";
			node.focus({ preventScroll: true });
			if (document.activeElement !== node) return "";
			return node.dataset.focusKey || "";
		})()`, jsLiteral(selector)))
		if key == "" {
			t.Fatalf("could not focus %s", selector)
		}
		return key
	}

	steps := []struct {
		name     string
		selector string
		sections []string
		waitExpr string
		mutate   func(map[string]any)
	}{
		{
			name:     "chart details summary",
			selector: `#stats details[data-key="chart:example/app:tokens"] > summary`,
			sections: []string{"stats"},
			waitExpr: `document.querySelector('#stats [data-card="tokens"] .stat-value')?.textContent === "17K tokens"`,
			mutate: func(doc map[string]any) {
				tokens := doc["stats"].([]any)[0].(map[string]any)["tokens"].(map[string]any)
				tokens["sum"] = 17000
				trend := tokens["trend"].([]any)
				trend[len(trend)-1].(map[string]any)["sum"] = 7000
			},
		},
		{
			name:     "task summary",
			selector: `#tasks details[data-key="task:example/app:9"] > summary`,
			sections: []string{"tasks"},
			waitExpr: `(document.querySelector('#tasks details[data-key="task:example/app:9"] .title')?.textContent || "").includes("Refreshed task title")`,
			mutate: func(doc map[string]any) {
				tasks := doc["active"].(map[string]any)["tasks"].([]any)
				tasks[0].(map[string]any)["item"].(map[string]any)["title"] = "Refreshed task title"
			},
		},
		{
			name:     "decision summary",
			selector: `#decisions details[data-key="decision:example/app:10"] > summary`,
			sections: []string{"decisions"},
			waitExpr: `(document.querySelector('#decisions details[data-key="decision:example/app:10"] .decision-question')?.textContent || "").includes("Refreshed decision question?")`,
			mutate: func(doc map[string]any) {
				for _, raw := range doc["decisions"].([]any) {
					entry := raw.(map[string]any)
					if entry["id"] == float64(10) {
						entry["question"] = "Refreshed decision question?"
					}
				}
			},
		},
		{
			name:     "units collapse summary",
			selector: `#units details[data-key="units-collapse:in-progress"] > summary`,
			sections: []string{"tasks", "units"},
			waitExpr: `document.querySelector('#units .unit-card[data-id="30"] .title')?.textContent === "Refreshed unit 30"`,
			mutate: func(doc map[string]any) {
				setUnitTitle(doc, 30, "Refreshed unit 30")
			},
		},
		{
			name:     "unit card toggle",
			selector: `#units .unit-card[data-id="18"] .unit-toggle`,
			sections: []string{"tasks", "units"},
			waitExpr: `document.querySelector('#units .unit-card[data-id="31"] .title')?.textContent === "Refreshed unit 31"`,
			mutate: func(doc map[string]any) {
				setUnitTitle(doc, 31, "Refreshed unit 31")
			},
		},
		{
			name: "project link",
			// Adding a registered project also refreshes the trains panel
			// groups, while the other dashboard sections stay untouched.
			selector: `nav#projects a[href="/?project=example%2Fapp"]`,
			sections: []string{"trains"},
			waitExpr: `document.querySelectorAll("nav#projects a").length === 4 && Array.from(document.querySelectorAll("nav#projects a")).some((a) => (a.textContent || "").trim() === "example/extra")`,
			mutate: func(doc map[string]any) {
				doc["projects"] = append(doc["projects"].([]any), "example/extra")
			},
		},
		{
			name:     "section toggle",
			selector: `#needs > h2 > .section-toggle`,
			sections: []string{"needs"},
			waitExpr: `(document.querySelector('#needs .waiting-item[data-id="1"]')?.textContent || "").includes("Refreshed waiting question")`,
			mutate: func(doc map[string]any) {
				doc["waiting"].([]any)[0].(map[string]any)["question"] = "Refreshed waiting question"
			},
		},
		{
			name:     "unit issue link",
			selector: `#units .unit-card[data-id="12"] .issue-link`,
			sections: []string{"tasks", "units"},
			waitExpr: `document.querySelector('#units .unit-card[data-id="32"] .title')?.textContent === "Refreshed unit 32"`,
			mutate: func(doc map[string]any) {
				setUnitTitle(doc, 32, "Refreshed unit 32")
			},
		},
	}
	installHomepageIntegrationObservers(t, ctx)
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			wantKey := focusSelector(step.selector)
			resetHomepageIntegrationMutations(t, ctx)
			advanceApp(t, ctx, 5*time.Second)
			req := waitAppRequest(t, api)
			assertDashboardRequest(t, req, "")
			observeBefore := appFetch(t, ctx).ObserveCount
			step.mutate(doc)
			replyApp(t, req, http.StatusOK, "application/json", marshalDocument(t, doc))
			waitHomepageIntegrationCondition(t, ctx, step.waitExpr)
			waitAppState(t, ctx, "ok")
			waitTrainsRefresh(t, observeBefore, len(doc["projects"].([]any)))
			state := captureState()
			if state.Focus != wantKey {
				t.Errorf("focus after refresh = %q, want %q", state.Focus, wantKey)
			}
			if state.Selection != setup.Selection {
				t.Errorf("selection after refresh = %q, want %q", state.Selection, setup.Selection)
			}
			if state.BoardScroll != setup.BoardScroll || state.ScrollY != setup.ScrollY {
				t.Errorf("scroll after refresh = %v/%v, want %v/%v",
					state.BoardScroll, state.ScrollY, setup.BoardScroll, setup.ScrollY)
			}
			if !state.OpenTask || !state.OpenDecision || !state.OpenTrends || !state.OpenChart ||
				!state.OpenCollapse || !state.OpenCard {
				t.Errorf("open state after refresh = %+v, want all sessions/details open", state)
			}
			if state.SegmentTitle != setup.Segment || state.Breakdown != setup.Breakdown {
				t.Errorf("progress tooltip/breakdown after refresh = %q/%q, want %q/%q",
					state.SegmentTitle, state.Breakdown, setup.Segment, setup.Breakdown)
			}
			expected := map[string]bool{}
			for _, id := range step.sections {
				expected[id] = true
				if state.Mutations[id] == 0 {
					t.Errorf("refresh did not mutate changed section %s: %v", id, state.Mutations)
				}
			}
			if len(step.sections) == 0 {
				if state.MainMutations != 0 {
					t.Errorf("project nav refresh mutated main %d times, want 0", state.MainMutations)
				}
			} else if state.MainMutations == 0 {
				t.Error("refresh recorded no mutations in main")
			}
			for id, count := range state.Mutations {
				if !expected[id] && count != 0 {
					t.Errorf("refresh mutated unchanged section %s %d times, want 0", id, count)
				}
			}
		})
	}
}

// TestHomepageIntegrationChangedMarkerFallback checks that the
// changed-since-last-viewed marker still works with unavailable localStorage,
// without console errors or extra requests.
func TestHomepageIntegrationChangedMarkerFallback(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	base := servePage(t, api)
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installPersistentConsoleErrorCapture(), disableAppLocalStorage())
	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	if got := readAppRefreshControls(t, ctx); !got.MarkerHidden {
		t.Errorf("changed marker on first load with unavailable storage = %+v", got)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:05:00+08:00"
	doc["waiting"].([]any)[0].(map[string]any)["question"] = "Fallback integration question"
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitHomepageIntegrationCondition(t, ctx, `(() => {
		const marker = document.getElementById("changed-marker");
		return Boolean(marker && !marker.hidden);
	})()`)
	waitAppState(t, ctx, "ok")
	fetchBefore := appFetch(t, ctx).Count
	appToggleSelector(t, ctx, "#mark-viewed")
	if got := readAppRefreshControls(t, ctx); !got.MarkerHidden {
		t.Errorf("changed marker after Mark as viewed with unavailable storage = %+v", got)
	}
	assertNoAppRequest(t, ctx, fetchBefore)

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	doc["now"] = "2026-12-17T10:10:00+08:00"
	doc["waiting"].([]any)[0].(map[string]any)["question"] = "Fallback integration question two"
	replyApp(t, third, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitHomepageIntegrationCondition(t, ctx, `(() => {
		const marker = document.getElementById("changed-marker");
		return Boolean(marker && !marker.hidden);
	})()`)
	waitAppState(t, ctx, "ok")
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("unavailable storage logged console errors: %v", errors)
	}
}

// TestHomepageIntegrationSingleProjectDedupe checks the served single-project
// page omits duplicate project badges, shortens matching issue prefixes while
// keeping full accessible names and links, preserves cross-project textual
// issue prefixes and free text, and groups healthy sessions behind a collapsed
// control that can be expanded.
func TestHomepageIntegrationSingleProjectDedupe(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/?project=example%2Fapp")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "project=example%2Fapp")
	if initialOverview := readHomepageOverview(t, ctx); !initialOverview.Hidden || len(initialOverview.Items) != 0 {
		t.Fatalf("overview before first render = %+v, want hidden and empty", initialOverview)
	}
	doc := sampleDocument(t, "walkthrough")
	active := doc["active"].(map[string]any)
	task := active["tasks"].([]any)[0].(map[string]any)
	for _, value := range task["units"].([]any) {
		unit := value.(map[string]any)
		item := unit["item"].(map[string]any)
		if id, ok := item["id"].(float64); ok && id == 18 {
			unit["blocked"] = append(unit["blocked"].([]any), map[string]any{
				"kind": "dependency",
				"text": "waiting on example/web#88 to land",
				"item": map[string]any{
					"id":     88,
					"kind":   "unit",
					"title":  "Other project unit",
					"issue":  "example/web#88",
					"status": "In progress",
				},
			})
		}
	}
	replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	settleAppFrames(t, ctx)

	overview := readHomepageOverview(t, ctx)
	if overview.Hidden || overview.Display == "none" {
		t.Fatalf("overview after walkthrough load is hidden: %+v", overview)
	}
	assertHomepageOverviewItems(t, overview, walkthroughOverviewExpectations())

	if got := countNodes(t, ctx, "main > section .project"); got != 0 {
		t.Errorf("single-project page project badges = %d, want 0", got)
	}
	issueState := func(selector string) struct {
		Text      string `json:"text"`
		AriaLabel string `json:"ariaLabel"`
		Title     string `json:"title"`
		Href      string `json:"href"`
		Target    string `json:"target"`
		Rel       string `json:"rel"`
	} {
		t.Helper()
		return evalValue[struct {
			Text      string `json:"text"`
			AriaLabel string `json:"ariaLabel"`
			Title     string `json:"title"`
			Href      string `json:"href"`
			Target    string `json:"target"`
			Rel       string `json:"rel"`
		}](t, ctx, fmt.Sprintf(`(() => {
			const node = document.querySelector(%s);
			if (!node) return { text: "", ariaLabel: "", title: "", href: "", target: "", rel: "" };
			return {
				text: (node.textContent || "").trim(),
				ariaLabel: node.getAttribute("aria-label") || "",
				title: node.getAttribute("title") || "",
				href: node.getAttribute("href") || "",
				target: node.getAttribute("target") || "",
				rel: node.getAttribute("rel") || "",
			};
		})()`, jsLiteral(selector)))
	}
	linked := issueState(`#tasks details[data-task-key="task:example/app:9"] > summary .task-title-wrap > a.issue-link`)
	if linked.Text != "#9" || linked.AriaLabel != "example/app#9" ||
		linked.Href != "https://github.com/example/app/issues/9" || linked.Target != "_blank" || !strings.Contains(linked.Rel, "noopener") {
		t.Errorf("single-project task issue link = %+v, want #9 with full label and GitHub link", linked)
	}
	unitLink := issueState(`#units .unit-card[data-id="18"] .unit-title a.issue-link`)
	if unitLink.Text != "#18" || unitLink.AriaLabel != "example/app#18" ||
		unitLink.Href != "https://github.com/example/app/issues/18" {
		t.Errorf("single-project unit issue link = %+v, want #18 with full label", unitLink)
	}
	if got := issueState(`#needs .waiting-item[data-id="1"] .item-issue`); got.Text != "#19" || got.Title != "example/app#19" {
		t.Errorf("single-project waiting item issue = %+v, want #19 with full title", got)
	}
	if got := issueState(`#decisions details[data-id="9"] .item-issue`); got.Text != "#17" || got.Title != "example/app#17" {
		t.Errorf("single-project decision item issue = %+v, want #17 with full title", got)
	}
	assertContains(t, queryText(t, ctx, `#anomalies .anomaly[data-id="3"] .text`), "example/app#57", "single-project free text")
	if got := queryText(t, ctx, `#stats .stats-project`); got != "example/app" {
		t.Errorf("statistics project heading = %q, want example/app", got)
	}
	badge := issueState(`#units .unit-card[data-id="13"] .task-badge`)
	if badge.Text != "task #9" || badge.AriaLabel != "task example/app#9" ||
		badge.Href != "https://github.com/example/app/issues/9" || badge.Target != "_blank" || !strings.Contains(badge.Rel, "noopener") {
		t.Errorf("single-project task badge = %+v, want task #9 with full label", badge)
	}
	if got := issueState(`#tasks details[data-task-key="task:example/app:9"] > summary > .task-units-link`); got.Text != "View units" || got.AriaLabel != "View units for example/app#9" || got.Href != "#units" {
		t.Errorf("single-project View units link = %+v", got)
	}
	if got := issueState(`#units .unit-card[data-id="13"] .task-view-link`); got.Text != "View task" || got.AriaLabel != "View task example/app#9 in Tasks" || got.Href != "#tasks" {
		t.Errorf("single-project View task link = %+v", got)
	}
	crossProject := issueState(`#units .unit-card[data-id="18"] .blocked-row a.issue-link[href="https://github.com/example/web/issues/88"]`)
	if crossProject.Text != "example/web#88" || crossProject.AriaLabel != "" ||
		crossProject.Href != "https://github.com/example/web/issues/88" {
		t.Errorf("cross-project blocked target = %+v, want full example/web#88", crossProject)
	}
	if got := evalValue[string](t, ctx, `(() => {
		const row = Array.from(document.querySelectorAll('#units .unit-card[data-id="18"] .blocked-row'))
			.find((node) => node.querySelector('a.issue-link[href="https://github.com/example/web/issues/88"]'));
		const title = row ? row.querySelector('.blocked-title') : null;
		return title ? (title.textContent || '') : '';
	})()`); got != "Other project unit" {
		t.Errorf("cross-project blocked title = %q, want Other project unit", got)
	}

	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "name"); !slices.Equal(got, []string{"engineer-1"}) {
		t.Errorf("single-project flagged sessions = %v, want [engineer-1]", got)
	}
	if got := queryText(t, ctx, `#sessions details[data-key="sessions-healthy"] > summary`); got != "Healthy sessions (2)" {
		t.Errorf("single-project healthy summary = %q, want Healthy sessions (2)", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		if (!details || !summary) return false;
		const collapsed = !details.open && !document.querySelector('#sessions article[data-name="architect"]').checkVisibility();
		summary.click();
		return collapsed && details.open && document.querySelector('#sessions article[data-name="architect"]').checkVisibility();
	})()`); !got {
		t.Error("single-project healthy sessions did not start collapsed and expand visibly")
	}
	if got := queryText(t, ctx, `#sessions article[data-name="architect"]`); !strings.Contains(got, "owner of 1") || !strings.Contains(got, "1 In progress") {
		t.Errorf("single-project healthy architect session = %q, want owner and status fields", got)
	}
	assertContains(t, queryText(t, ctx, `#sessions article[data-name="engineer-2"]`), "1 Dispatched", "single-project healthy engineer-2 session")
}
