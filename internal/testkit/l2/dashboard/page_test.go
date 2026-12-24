package dashboard

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

type pageUnitColumnState struct {
	Key            string   `json:"key"`
	Classes        []string `json:"classes"`
	Priority       string   `json:"priority"`
	Collapsible    string   `json:"collapsible"`
	Expanded       string   `json:"expanded"`
	Label          string   `json:"label"`
	LabelVisible   bool     `json:"labelVisible"`
	Count          string   `json:"count"`
	CountVisible   bool     `json:"countVisible"`
	Blocked        string   `json:"blocked"`
	BlockedVisible bool     `json:"blockedVisible"`
	TogglePresent  bool     `json:"togglePresent"`
	ToggleExpanded string   `json:"toggleExpanded"`
	ToggleControls string   `json:"toggleControls"`
	ToggleFocusKey string   `json:"toggleFocusKey"`
	BodyID         string   `json:"bodyId"`
	BodyHidden     bool     `json:"bodyHidden"`
	BodyVisible    bool     `json:"bodyVisible"`
	Cards          int      `json:"cards"`
	VisibleCards   int      `json:"visibleCards"`
	EmptyText      string   `json:"emptyText"`
	EmptyData      bool     `json:"emptyData"`
}

func pageUnitColumnStates(t *testing.T, ctx context.Context) []pageUnitColumnState {
	t.Helper()
	return pageEval[[]pageUnitColumnState](t, ctx, `Array.from(document.querySelectorAll("#units .unit-column")).map((column) => {
		const visible = (node) => Boolean(node && node.getClientRects().length > 0);
		const header = column.querySelector(":scope > h3");
		const toggle = header ? header.querySelector(":scope > .column-toggle") : null;
		const controls = toggle ? (toggle.getAttribute("aria-controls") || "") : "";
		const body = controls === "" ? null : document.getElementById(controls);
		const cards = Array.from(column.querySelectorAll(".unit-card"));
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
			label: label ? label.textContent : "",
			labelVisible: visible(label),
			count: count ? count.textContent : "",
			countVisible: visible(count),
			blocked: blocked ? blocked.textContent : "",
			blockedVisible: visible(blocked),
			togglePresent: Boolean(toggle),
			toggleExpanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			toggleControls: controls,
			toggleFocusKey: toggle ? (toggle.dataset.focusKey || "") : "",
			bodyId: body ? body.id : "",
			bodyHidden: body ? body.hidden : false,
			bodyVisible: visible(body),
			cards: cards.length,
			visibleCards: cards.filter(visible).length,
			emptyText: empty ? empty.textContent : "",
			emptyData: Boolean(empty),
		};
	})`)
}

func pageFindUnitColumn(t *testing.T, ctx context.Context, key string) pageUnitColumnState {
	t.Helper()
	for _, column := range pageUnitColumnStates(t, ctx) {
		if column.Key == key {
			return column
		}
	}
	t.Fatalf("page: unit column %q not found", key)
	return pageUnitColumnState{}
}

func pageExpandUnitColumn(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const column = document.querySelector(%s);
		const toggle = column ? column.querySelector(".column-toggle") : null;
		const body = document.getElementById(%s);
		if (!column || !toggle || !body) return false;
		if (toggle.getAttribute("aria-expanded") !== "true") toggle.click();
		return toggle.getAttribute("aria-expanded") === "true" &&
			!body.hidden &&
			column.dataset.expanded === "true" &&
			body.getClientRects().length > 0;
	})()`, pageJS(fmt.Sprintf(`#units .unit-column[data-column="%s"]`, key)), pageJS("units-column-"+key+"-body"))
	if !pageEval[bool](t, ctx, expr) {
		t.Fatalf("page: unit column %s did not expand", key)
	}
}

func pageNodeVisible(t *testing.T, ctx context.Context, selector string) bool {
	t.Helper()
	return pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		return Boolean(node && node.getClientRects().length > 0);
	})()`, pageJS(selector)))
}

type pageTopBlockerItem struct {
	Text   string `json:"text"`
	Count  string `json:"count"`
	Href   string `json:"href"`
	Title  string `json:"title"`
	IsLink bool   `json:"isLink"`
}

type pageTopBlockersState struct {
	Heading  string               `json:"heading"`
	Count    string               `json:"count"`
	Empty    string               `json:"empty"`
	EmptySet bool                 `json:"emptySet"`
	Items    []pageTopBlockerItem `json:"items"`
	More     string               `json:"more"`
}

func pageReadTopBlockers(t *testing.T, ctx context.Context) pageTopBlockersState {
	t.Helper()
	return pageEval[pageTopBlockersState](t, ctx, `(() => {
		const section = document.querySelector("#units .top-blockers");
		if (!section) return null;
		const heading = section.querySelector(".top-blockers-heading");
		const count = section.querySelector(".top-blockers-count");
		const empty = section.querySelector(".top-blockers-empty");
		const main = section.querySelector(":scope > ul.top-blockers-list");
		const more = section.querySelector("details.blocker-collapse");
		return {
			heading: heading ? heading.textContent : "",
			count: count ? count.textContent : "",
			empty: empty ? empty.textContent : "",
			emptySet: Boolean(empty),
			items: main ? Array.from(main.querySelectorAll(":scope > li.top-blocker")).map((item) => {
				const link = item.querySelector(":scope > a.issue-link");
				const label = link || item.querySelector(":scope > .top-blocker-text") || item.querySelector(":scope > span.issue-ref");
				const title = item.querySelector(":scope > .top-blocker-title");
				const itemCount = item.querySelector(":scope > .top-blocker-count");
				return {
					text: label ? label.textContent : "",
					count: itemCount ? itemCount.textContent : "",
					href: link ? (link.getAttribute("href") || "") : "",
					title: title ? title.textContent : "",
					isLink: Boolean(link),
				};
			}) : [],
			more: more ? (more.querySelector(":scope > summary")?.textContent || "") : "",
		};
	})()`)
}

// TestPageAutoRefresh checks REQ-dashboard-004: an open page refreshes on its
// own with real timers and shows Submitted after a session records submission.
func TestPageAutoRefresh(t *testing.T) {
	h := pageStartHarness(t)
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	unit := pageCreateUnit(t, architect, "refresh unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	h.Settle()

	ctx := browser.New(t)
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	cardSelector := fmt.Sprintf(`article.unit-card[data-id="%d"]`, unit)
	pageWaitTextContains(t, ctx, 10*time.Second, "initial unit status",
		fmt.Sprintf(`#units .column-in-progress %s .status-pill`, cardSelector), "In progress")
	inProgress := pageFindUnitColumn(t, ctx, "in-progress")
	if inProgress.Priority != "true" || inProgress.TogglePresent || inProgress.Expanded != "" ||
		inProgress.Count != "1" || inProgress.VisibleCards != 1 ||
		!pageNodeVisible(t, ctx, fmt.Sprintf(`#units .column-in-progress %s .status-pill`, cardSelector)) {
		t.Fatalf("page: in-progress column = %+v, want expanded priority column with visible card", inProgress)
	}

	pageRecordEvents(t, engineer, "submitted", []int64{unit}, map[string]any{"note": "ready for review"})
	h.Settle()

	reviewStatusSelector := fmt.Sprintf(`#units .column-in-review %s .status-pill`, cardSelector)
	pageWaitTextContains(t, ctx, 20*time.Second, "page refresh to Submitted", reviewStatusSelector, "Submitted")
	inReview := pageFindUnitColumn(t, ctx, "in-review")
	if inReview.Collapsible != "true" || inReview.Expanded != "false" || !inReview.TogglePresent ||
		inReview.ToggleExpanded != "false" || inReview.ToggleControls != "units-column-in-review-body" ||
		inReview.ToggleFocusKey != "units-column:in-review" || inReview.BodyID != "units-column-in-review-body" ||
		!inReview.BodyHidden || inReview.BodyVisible || inReview.VisibleCards != 0 || inReview.Cards != 1 ||
		inReview.Count != "1" || !inReview.CountVisible {
		t.Fatalf("page: new in-review column = %+v, want collapsed by default with visible count", inReview)
	}
	if pageNodeVisible(t, ctx, reviewStatusSelector) {
		t.Error("page: Submitted card is visible before expanding the in-review column")
	}
	pageExpandUnitColumn(t, ctx, "in-review")
	expanded := pageFindUnitColumn(t, ctx, "in-review")
	if expanded.Expanded != "true" || expanded.ToggleExpanded != "true" || expanded.BodyHidden ||
		!expanded.BodyVisible || expanded.VisibleCards != 1 || !pageNodeVisible(t, ctx, reviewStatusSelector) {
		t.Errorf("page: in-review after expansion = %+v, want visible Submitted card", expanded)
	}
	emptyInProgress := pageFindUnitColumn(t, ctx, "in-progress")
	if !slices.Contains(emptyInProgress.Classes, "is-empty") || emptyInProgress.TogglePresent ||
		emptyInProgress.Cards != 0 || emptyInProgress.EmptyText != "None" || !emptyInProgress.EmptyData {
		t.Errorf("page: in-progress after submission = %+v, want compact empty column", emptyInProgress)
	}
}

type pageSectionWithCollapse struct {
	pageSection
	HasToggle   bool   `json:"hasToggle"`
	Expanded    string `json:"expanded"`
	Controls    string `json:"controls"`
	BodyID      string `json:"bodyId"`
	BodyHidden  bool   `json:"bodyHidden"`
	BodyDisplay string `json:"bodyDisplay"`
	Count       string `json:"count"`
}

func pageStatsCompact(value int64) string {
	if value < 1000 {
		return strconv.FormatInt(value, 10)
	}
	for _, unit := range []struct {
		size   int64
		suffix string
	}{
		{1000000000, "B"},
		{1000000, "M"},
		{1000, "K"},
	} {
		if value >= unit.size {
			tenths := (value*10 + unit.size/2) / unit.size
			if tenths%10 == 0 {
				return fmt.Sprintf("%d%s", tenths/10, unit.suffix)
			}
			return fmt.Sprintf("%d.%d%s", tenths/10, tenths%10, unit.suffix)
		}
	}
	return strconv.FormatInt(value, 10)
}

func pageStatsExact(value int64) string {
	text := strconv.FormatInt(value, 10)
	var out strings.Builder
	for i, digit := range text {
		if i > 0 && (len(text)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(digit)
	}
	return out.String()
}

func pageStatsDuration(seconds int64) string {
	plural := func(count int64, unit string) string {
		if count == 1 {
			return fmt.Sprintf("%d %s", count, unit)
		}
		return fmt.Sprintf("%d %ss", count, unit)
	}
	switch {
	case seconds < 60:
		return "under 1 minute"
	case seconds < 3600:
		return plural(seconds/60, "minute")
	case seconds < 86400:
		hours := seconds / 3600
		minutes := (seconds % 3600) / 60
		if minutes == 0 {
			return plural(hours, "hour")
		}
		return plural(hours, "hour") + " " + plural(minutes, "minute")
	default:
		days := seconds / 86400
		hours := (seconds % 86400) / 3600
		if hours == 0 {
			return plural(days, "day")
		}
		return plural(days, "day") + " " + plural(hours, "hour")
	}
}

func pageStatsKeyCard(t *testing.T, ctx context.Context, project, card, selector string) string {
	t.Helper()
	article := fmt.Sprintf(`#stats article.item.stats[data-project=%s]`, pageJS(project))
	return strings.TrimSpace(pageText(t, ctx, fmt.Sprintf(`%s .key-card[data-card=%s] %s`, article, pageJS(card), selector)))
}

// TestPageSectionOrder checks REQ-dashboard-005 and REQ-dashboard-019: with
// real data, the page shows the eight sections in the required order, Needs
// you has no anomaly cards while Agent anomalies shows them, and Decisions
// shows the newest decision first with its source and correction.
func TestPageSectionOrder(t *testing.T) {
	h := pageStartHarness(t)
	h.Register(pageOtherProject)
	h.Settle()
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")

	task := pageCreateItems(t, architect, []map[string]any{{"kind": "task", "title": "ordering task"}}).Items[0].ID
	unit := pageCreateItems(t, architect, []map[string]any{{
		"kind":   "unit",
		"title":  "ordering active unit",
		"parent": strconv.FormatInt(task, 10),
	}}).Items[0].ID
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	pageRecordEvents(t, engineer, "submitted", []int64{unit}, map[string]any{"note": "ready for review"})

	pending := pageRecordID(t, architect, "ledger.raise", map[string]any{
		"item":           strconv.FormatInt(unit, 10),
		"kind":           "decision",
		"question":       "Which layout should the page use?",
		"context":        "The page has two layout options.",
		"options":        []string{"single column", "two columns"},
		"recommendation": "single column",
	})
	decision := pageRecordID(t, architect, "ledger.decide", map[string]any{
		"item":     strconv.FormatInt(unit, 10),
		"question": "Which heading style?",
		"options":  []string{"plain", "bold"},
		"choice":   "plain",
		"reason":   "keeps the page consistent",
		"undo":     "change the heading style back",
	})
	dataAdvance(t, h, time.Minute)
	userDecisionAt := h.Clock().Now()
	userDecision := pageRecordID(t, architect, "ledger.decide", map[string]any{
		"item":     strconv.FormatInt(unit, 10),
		"source":   "user",
		"question": "Which export format should the page use?",
		"choice":   "CSV",
	})
	dataAdvance(t, h, 2*time.Minute)
	correctedAt := h.Clock().Now()
	pageCallOK(t, architect, "ledger.correct", map[string]any{
		"decision": userDecision,
		"why":      "The recorded export format was wrong",
		"choice":   "JSON",
	})
	newestAgent := pageRecordID(t, architect, "ledger.decide", map[string]any{
		"item":     strconv.FormatInt(unit, 10),
		"question": "Which chart renderer should the page use?",
		"options":  []string{"CSS", "SVG"},
		"choice":   "CSS",
		"reason":   "keeps the page small",
		"undo":     "switch back to SVG",
	})
	dashboard := dataGetDashboard(t, h.URL(), pageProject)
	if len(dashboard.Decisions) != 3 || dashboard.Decisions[0].ID != newestAgent ||
		dashboard.Decisions[1].ID != userDecision || dashboard.Decisions[2].ID != decision {
		t.Fatalf("page: API decision order = %+v, want newest agent %d, user %d, agent %d",
			dashboard.Decisions, newestAgent, userDecision, decision)
	}
	userResp := dataFindDecision(t, dashboard.Decisions, userDecision)
	if userResp.Source != "user" || userResp.By != "architect-a" ||
		userResp.Options == nil || len(userResp.Options) != 0 ||
		userResp.Reason != "" || userResp.Undo != "" || userResp.Choice != "JSON" {
		t.Fatalf("page: user decision response = %+v, want source user and corrected choice", userResp)
	}
	if userResp.CorrectedAt == nil {
		t.Fatalf("page: user decision response = %+v, want corrected_at set", userResp)
	}
	if !userResp.CorrectedAt.Equal(correctedAt) {
		t.Fatalf("page: user decision corrected_at = %s, want %s", userResp.CorrectedAt, correctedAt)
	}
	finished := pageCreateUnit(t, architect, "ordering finished unit")
	pageRecordEvents(t, architect, "completed", []int64{finished}, nil)
	waitsInsertAnomaly(t, h, pageProject, "wait-overdue", h.Clock().Now())
	h.Settle()
	pageStats := dataGetDashboard(t, h.URL(), pageProject)

	ctx := browser.New(t, browser.WithManualTimers())
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWaitTextContains(t, ctx, 10*time.Second, "waiting entry",
		fmt.Sprintf(`#needs article.waiting-item[data-id="%d"]`, pending), "Which layout should the page use?")
	pageWait(t, ctx, 10*time.Second, "overview items", `document.querySelectorAll("#overview .overview-item").length === 10`)
	overview := pageReadOverview(t, ctx)
	if overview.Hidden || overview.Display == "none" {
		t.Fatalf("page: overview is hidden: %+v", overview)
	}
	pageAssertOverviewItems(t, overview, []pageOverviewExpectation{
		{"needs", "Needs you", "1", "needs"},
		{"anomalies", "Active anomalies", "1", "anomalies"},
		{"open-tasks", "Open tasks", "1", "tasks"},
		{"open-units", "Open units", "1", "units"},
		{"in-progress", "In progress", "0", "units"},
		{"returned", "Returned", "0", "units"},
		{"waiting", "Waiting", "0", "units"},
		{"blocked", "Blocked", "1", "units"},
		{"decisions-changed", "Decisions changed", "1", "decisions"},
		{"sessions-flagged", "Sessions flagged", "0", "sessions"},
	})
	if got := pageEval[bool](t, ctx, `(() => {
		const overview = document.getElementById("overview");
		const needs = document.getElementById("needs");
		return Boolean(overview && needs && (overview.compareDocumentPosition(needs) & Node.DOCUMENT_POSITION_FOLLOWING));
	})()`); !got {
		t.Error("page: overview should appear before Needs you")
	}
	pageWaitTextContains(t, ctx, 10*time.Second, "active unit",
		fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, unit), "ordering active unit")
	pageWaitTextContains(t, ctx, 10*time.Second, "finished unit",
		fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, finished), "ordering finished unit")
	pageWaitTextContains(t, ctx, 10*time.Second, "decision",
		fmt.Sprintf(`#decisions details.decision-item[data-id="%d"]`, decision), "Which heading style?")
	userSelector := fmt.Sprintf(`#decisions details.decision-item[data-id="%d"]`, userDecision)
	decisionSelector := fmt.Sprintf(`#decisions details.decision-item[data-id="%d"]`, decision)
	newestAgentSelector := fmt.Sprintf(`#decisions details.decision-item[data-id="%d"]`, newestAgent)
	pageWaitTextContains(t, ctx, 10*time.Second, "user decision", userSelector, "JSON")
	pageWaitTextContains(t, ctx, 10*time.Second, "newest agent decision", newestAgentSelector, "Which chart renderer should the page use?")
	decisionOrder := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#decisions details.decision-item")).map((node) => node.dataset.id)`)
	if got, want := strings.Join(decisionOrder, "|"), fmt.Sprintf("%d|%d|%d", userDecision, newestAgent, decision); got != want {
		t.Errorf("page: decision order = %q, want %q", got, want)
	}
	pageWait(t, ctx, 10*time.Second, "session health grouping", `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		const names = Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card'))
			.map((card) => card.dataset.name || "");
		const note = document.querySelector('#sessions .sessions-healthy-note');
		return Boolean(!document.querySelector('#sessions .sessions-flagged') && details && !details.open &&
			summary && summary.textContent === 'Healthy sessions (2)' &&
			names.join('|') === 'architect-a|engineer-1' &&
			note && note.checkVisibility() && note.textContent === 'No sessions need attention.');
	})()`)
	if !pageEval[bool](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		if (!details || !summary) return false;
		summary.click();
		return details.open;
	})()`) {
		t.Fatal("page: healthy sessions details did not expand")
	}
	pageWait(t, ctx, 10*time.Second, "healthy session cards visible", `Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card')).every((card) => card.checkVisibility())`)
	pageWaitTextContains(t, ctx, 10*time.Second, "session",
		`#sessions article.item.session[data-name="architect-a"]`, "architect-a")
	sessionCard := `#sessions article.item.session[data-name="architect-a"]`
	if got := strings.Join(pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
		pageJS(sessionCard+" .session-times dt"),
	)), "|"); got != "Last recorded|Name registered|Last queried|Wake" {
		t.Errorf("page: session card labels = %q, want Last recorded|Name registered|Last queried|Wake", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, sessionCard+" .last-queried")); got != "Never" {
		t.Errorf("page: session last queried = %q, want Never", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, sessionCard+" .wake")); got != "none" {
		t.Errorf("page: session wake = %q, want none", got)
	}
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#anomalies .shelved-changes").length`); n != 0 {
		t.Errorf("page: shelved changes blocks without shelved rows = %d, want 0", n)
	}
	pageWaitTextContains(t, ctx, 10*time.Second, "agent anomaly",
		`#anomalies article.anomaly .kind-tag`, "Anomaly: waiting longer than the time limit")
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#needs article.anomaly").length`); n != 0 {
		t.Errorf("page: Needs you shows %d anomaly cards, want 0", n)
	}

	structure := pageEval[struct {
		SkipFirst     bool   `json:"skipFirst"`
		SkipHref      string `json:"skipHref"`
		SkipKey       string `json:"skipKey"`
		SkipText      string `json:"skipText"`
		MainID        string `json:"mainId"`
		MainTabIndex  string `json:"mainTabIndex"`
		ReplayCount   int    `json:"replayCount"`
		TopSame       bool   `json:"topSame"`
		TopKey        string `json:"topKey"`
		NavReplay     int    `json:"navReplay"`
		FocusKeysOK   bool   `json:"focusKeysOK"`
		ToggleText    string `json:"toggleText"`
		ToggleKey     string `json:"toggleKey"`
		NowText       string `json:"nowText"`
		NowKey        string `json:"nowKey"`
		MarkerHidden  bool   `json:"markerHidden"`
		MarkerRole    string `json:"markerRole"`
		MarkerLive    string `json:"markerLive"`
		MarkText      string `json:"markText"`
		MarkKey       string `json:"markKey"`
		ProgressCount int    `json:"progressCount"`
		ProgressOK    bool   `json:"progressOK"`
	}](t, ctx, `(() => {
		const skip = document.body.firstElementChild;
		const main = document.getElementById("content");
		const replay = document.getElementById("replay-link");
		const replayNamed = Array.from(document.querySelectorAll("a")).filter((a) => a.textContent.trim() === "Replay");
		const keys = Array.from(document.querySelectorAll("[data-focus-key]")).map((node) => node.dataset.focusKey || "");
		const bars = Array.from(document.querySelectorAll("main .progress-bar")).map((bar) => {
			const summary = bar.closest("summary");
			const breakdown = summary ? summary.querySelector(".progress-breakdown") : null;
			const aria = bar.getAttribute("aria-label") || "";
			const want = aria === "No units" ? "No units" : aria.replace(/^Unit progress: /, "");
			return {
				aria,
				match: Boolean(breakdown && breakdown.textContent === want && want !== ""),
				role: bar.getAttribute("role") || "",
				title: bar.getAttribute("title") || "",
			};
		});
		const toggle = document.getElementById("refresh-toggle");
		const now = document.getElementById("refresh-now");
		const marker = document.getElementById("changed-marker");
		const mark = document.getElementById("mark-viewed");
		return {
			skipFirst: Boolean(skip && skip.matches("a.skip-link")),
			skipHref: skip ? (skip.getAttribute("href") || "") : "",
			skipKey: skip ? (skip.dataset.focusKey || "") : "",
			skipText: skip ? (skip.textContent || "").trim() : "",
			mainId: main ? (main.id || "") : "",
			mainTabIndex: main ? (main.getAttribute("tabindex") || "") : "",
			replayCount: replayNamed.length,
			topSame: replayNamed.length === 1 && replayNamed[0] === replay && Boolean(replay),
			topKey: replay ? (replay.dataset.focusKey || "") : "",
			navReplay: document.querySelectorAll("nav#projects a.replay-link[data-project]").length,
			focusKeysOK: keys.length > 0 && new Set(keys).size === keys.length && keys.every((key) => key !== ""),
			toggleText: toggle ? (toggle.textContent || "").trim() : "",
			toggleKey: toggle ? (toggle.dataset.focusKey || "") : "",
			nowText: now ? (now.textContent || "").trim() : "",
			nowKey: now ? (now.dataset.focusKey || "") : "",
			markerHidden: Boolean(marker && marker.hidden),
			markerRole: marker ? (marker.getAttribute("role") || "") : "",
			markerLive: marker ? (marker.getAttribute("aria-live") || "") : "",
			markText: mark ? (mark.textContent || "").trim() : "",
			markKey: mark ? (mark.dataset.focusKey || "") : "",
			progressCount: bars.length,
			progressOK: bars.length > 0 && bars.every((bar) =>
				bar.match && bar.role === "img" && bar.title === bar.aria && bar.aria !== ""),
		};
	})()`)
	if !structure.SkipFirst || structure.SkipHref != "#content" || structure.SkipKey != "skip-link" ||
		structure.SkipText != "Skip to content" || structure.MainID != "content" || structure.MainTabIndex != "-1" {
		t.Errorf("page: skip link/main = %+v", structure)
	}
	if structure.ReplayCount != 1 || !structure.TopSame || structure.TopKey != "replay-link" || structure.NavReplay != 0 {
		t.Errorf("page: replay links = %+v, want only the header replay link", structure)
	}
	if !structure.FocusKeysOK {
		t.Error("page: data-focus-key values are empty or duplicated")
	}
	if structure.ToggleText != "Pause refresh" || structure.ToggleKey != "refresh-toggle" ||
		structure.NowText != "Refresh now" || structure.NowKey != "refresh-now" ||
		!structure.MarkerHidden || structure.MarkerRole != "status" || structure.MarkerLive != "polite" ||
		structure.MarkText != "Mark as viewed" || structure.MarkKey != "mark-viewed" {
		t.Errorf("page: refresh controls = %+v", structure)
	}
	if structure.ProgressCount == 0 || !structure.ProgressOK {
		t.Errorf("page: progress bars = %d ok=%v, want bars with matching breakdowns", structure.ProgressCount, structure.ProgressOK)
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\t")); err != nil {
		t.Fatalf("page: pressing Tab: %v", err)
	}
	if key := pageEval[string](t, ctx, `document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || "") : ""`); key != "skip-link" {
		t.Errorf("page: first Tab stop = %q, want skip-link", key)
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("page: pressing Enter on skip link: %v", err)
	}
	pageWait(t, ctx, 10*time.Second, "skip link moves focus to main",
		`window.location.hash === "#content" && document.activeElement === document.getElementById("content")`)

	reviewCardSelector := fmt.Sprintf(`#units .column-in-review article.unit-card[data-id="%d"]`, unit)
	doneCardSelector := fmt.Sprintf(`#units .column-done article.unit-card[data-id="%d"]`, finished)
	unitColumns := pageUnitColumnStates(t, ctx)
	gotColumnKeys := make([]string, len(unitColumns))
	for i, column := range unitColumns {
		gotColumnKeys[i] = column.Key
	}
	wantColumnKeys := []string{"queued", "in-progress", "in-review", "ready-to-land", "done"}
	if !slices.Equal(gotColumnKeys, wantColumnKeys) {
		t.Fatalf("page: unit columns = %v, want %v", gotColumnKeys, wantColumnKeys)
	}
	for _, key := range []string{"queued", "in-progress", "ready-to-land"} {
		column := pageFindUnitColumn(t, ctx, key)
		if !slices.Contains(column.Classes, "is-empty") || column.TogglePresent || column.BodyID != "" ||
			column.Count != "0" || !column.CountVisible || column.EmptyText != "None" || !column.EmptyData ||
			column.Cards != 0 || column.VisibleCards != 0 {
			t.Errorf("page: %s default column = %+v, want compact empty column", key, column)
		}
	}
	inReviewColumn := pageFindUnitColumn(t, ctx, "in-review")
	if inReviewColumn.Collapsible != "true" || inReviewColumn.Priority != "" || inReviewColumn.Expanded != "false" ||
		!slices.Contains(inReviewColumn.Classes, "is-collapsible") || inReviewColumn.Label != "In review" ||
		!inReviewColumn.LabelVisible || inReviewColumn.Count != "1" || !inReviewColumn.CountVisible ||
		inReviewColumn.Blocked != "1 blocked" || !inReviewColumn.BlockedVisible ||
		!inReviewColumn.TogglePresent || inReviewColumn.ToggleExpanded != "false" ||
		inReviewColumn.ToggleControls != "units-column-in-review-body" ||
		inReviewColumn.ToggleFocusKey != "units-column:in-review" ||
		inReviewColumn.BodyID != "units-column-in-review-body" || !inReviewColumn.BodyHidden ||
		inReviewColumn.BodyVisible || inReviewColumn.Cards != 1 || inReviewColumn.VisibleCards != 0 {
		t.Errorf("page: in-review default column = %+v, want collapsed column with visible count and blocked count", inReviewColumn)
	}
	if pageNodeVisible(t, ctx, reviewCardSelector) {
		t.Error("page: in-review card is visible while its column is collapsed")
	}
	doneColumn := pageFindUnitColumn(t, ctx, "done")
	if doneColumn.Collapsible != "true" || doneColumn.Expanded != "false" || !doneColumn.TogglePresent ||
		doneColumn.ToggleExpanded != "false" || doneColumn.ToggleControls != "units-column-done-body" ||
		doneColumn.ToggleFocusKey != "units-column:done" || doneColumn.BodyID != "units-column-done-body" ||
		!doneColumn.BodyHidden || doneColumn.BodyVisible || doneColumn.Cards != 1 || doneColumn.VisibleCards != 0 ||
		doneColumn.Count != "1" || !doneColumn.CountVisible {
		t.Errorf("page: done default column = %+v, want collapsed column with visible count", doneColumn)
	}
	if pageNodeVisible(t, ctx, doneCardSelector) {
		t.Error("page: done card is visible while its column is collapsed")
	}
	top := pageReadTopBlockers(t, ctx)
	if top.Heading != "Top blockers (1)" || top.Count != "(1)" || top.EmptySet || top.More != "" || len(top.Items) != 1 {
		t.Errorf("page: Top blockers = %+v, want Top blockers (1) with one text item", top)
	}
	if len(top.Items) == 1 {
		item := top.Items[0]
		if item.IsLink || item.Text != "Waiting for a decision: Which layout should the page use?" ||
			item.Title != "" || item.Count != "1 unit" || item.Href != "" {
			t.Errorf("page: Top blocker item = %+v, want pending decision text counted once", item)
		}
	}

	pageExpandUnitColumn(t, ctx, "in-review")
	expandedReview := pageFindUnitColumn(t, ctx, "in-review")
	if expandedReview.Expanded != "true" || expandedReview.ToggleExpanded != "true" ||
		expandedReview.BodyHidden || !expandedReview.BodyVisible || expandedReview.VisibleCards != 1 ||
		!pageNodeVisible(t, ctx, reviewCardSelector) || !pageNodeVisible(t, ctx, reviewCardSelector+" .status-pill") {
		t.Errorf("page: in-review after expansion = %+v, want visible Submitted card", expandedReview)
	}
	if got := strings.TrimSpace(pageText(t, ctx, reviewCardSelector+" .status-pill")); got != "Submitted" {
		t.Errorf("page: in-review status = %q, want Submitted", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, reviewCardSelector+" .summary-blocked")); got != "1 blocked" ||
		!pageNodeVisible(t, ctx, reviewCardSelector+" .summary-blocked") {
		t.Errorf("page: in-review summary blocked = %q (visible=%v), want visible 1 blocked",
			got, pageNodeVisible(t, ctx, reviewCardSelector+" .summary-blocked"))
	}
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const card = document.querySelector(%s);
		const toggle = card ? card.querySelector(".unit-toggle") : null;
		if (!toggle) return false;
		toggle.click();
		const details = document.getElementById(toggle.getAttribute("aria-controls") || "");
		return Boolean(toggle.getAttribute("aria-expanded") === "true" && details && !details.hidden &&
			details.getClientRects().length > 0);
	})()`, pageJS(reviewCardSelector))) {
		t.Fatal("page: in-review card details did not expand")
	}
	pageWaitTextContains(t, ctx, 10*time.Second, "blocked detail",
		reviewCardSelector+" .blocked-row", "Waiting for a decision: Which layout should the page use?")
	if !pageNodeVisible(t, ctx, reviewCardSelector+" .blocked-row") {
		t.Error("page: expanded in-review card blocked detail is not visible")
	}

	pageExpandUnitColumn(t, ctx, "done")
	expandedDone := pageFindUnitColumn(t, ctx, "done")
	if expandedDone.Expanded != "true" || expandedDone.ToggleExpanded != "true" ||
		expandedDone.BodyHidden || !expandedDone.BodyVisible || expandedDone.VisibleCards != 1 ||
		!pageNodeVisible(t, ctx, doneCardSelector) || !pageNodeVisible(t, ctx, doneCardSelector+" .status-pill") {
		t.Errorf("page: done after expansion = %+v, want visible finished card", expandedDone)
	}
	if got := strings.TrimSpace(pageText(t, ctx, doneCardSelector+" .status-pill")); got != "Completed" {
		t.Errorf("page: done card status = %q, want Completed", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, doneCardSelector+" .title")); got != "ordering finished unit" {
		t.Errorf("page: done card title = %q, want ordering finished unit", got)
	}

	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .decision-category")); got != "User decision" {
		t.Errorf("page: user decision category = %q, want User decision", got)
	}
	if got := strings.TrimSpace(pageEval[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).dataset.category || ""`, pageJS(userSelector+" .decision-category"),
	))); got != "user" {
		t.Errorf("page: user decision category attribute = %q, want user", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, newestAgentSelector+" .decision-category")); got != "Agent decision" {
		t.Errorf("page: newest agent decision category = %q, want Agent decision", got)
	}
	if got := strings.TrimSpace(pageEval[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).dataset.category || ""`, pageJS(newestAgentSelector+" .decision-category"),
	))); got != "agent" {
		t.Errorf("page: newest agent decision category attribute = %q, want agent", got)
	}
	userLabels := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
		pageJS(userSelector+" dt"),
	))
	if got, want := strings.Join(userLabels, "|"), "Item"; got != want {
		t.Errorf("page: user decision labels = %q, want %q", got, want)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .decision-source")); got != "user" {
		t.Errorf("page: user decision source = %q, want user", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .decision-who")); got != "User" {
		t.Errorf("page: user decision summary decided by = %q, want User", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .decided-by")); got != "User" {
		t.Errorf("page: user decision decided by = %q, want User", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .by")); got != "architect-a" {
		t.Errorf("page: user decision recorded by = %q, want architect-a", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .choice")); got != "JSON" {
		t.Errorf("page: user decision choice = %q, want JSON", got)
	}
	wantAt := pageLocalTime(t, userDecisionAt, pageBrowserTimezone)
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .at")); got != wantAt {
		t.Errorf("page: user decision time = %q, want %q", got, wantAt)
	}
	wantCorrected := pageLocalTime(t, correctedAt, pageBrowserTimezone)
	if got := strings.TrimSpace(pageText(t, ctx, userSelector+" .corrected-at")); got != wantCorrected {
		t.Errorf("page: user decision corrected time = %q, want %q", got, wantCorrected)
	}
	userArticle := strings.ToLower(pageText(t, ctx, userSelector))
	for _, forbidden := range []string{"options", "reason", "how to undo", "no options", "none", "null", "undefined", "nan"} {
		if strings.Contains(userArticle, forbidden) {
			t.Errorf("page: user decision article mentions %q: %s", forbidden, userArticle)
		}
	}
	if got := strings.TrimSpace(pageText(t, ctx, fmt.Sprintf(`#decisions details.decision-item[data-id="%d"] .decided-by`, decision))); got != "Agent" {
		t.Errorf("page: agent decision decided by = %q, want Agent", got)
	}

	sections := pageEval[[]pageSectionWithCollapse](t, ctx, `Array.from(document.querySelectorAll("main > section")).map((section) => {
		const toggle = section.querySelector(":scope > h2 > .section-toggle");
		const body = section.querySelector(":scope > [data-section-body]");
		const controls = toggle ? (toggle.getAttribute("aria-controls") || "") : "";
		const target = controls === "" ? null : document.getElementById(controls);
		const count = section.querySelector(":scope > h2 [data-section-count]");
		return {
			id: section.id,
			heading: (section.querySelector(":scope > h2")?.textContent || "").trim(),
			top: section.getBoundingClientRect().top,
			hidden: section.hidden,
			hasToggle: Boolean(toggle),
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			controls: controls,
			bodyId: target ? target.id : "",
			bodyHidden: body ? body.hidden : false,
			bodyDisplay: body ? getComputedStyle(body).display : "",
			count: count ? count.textContent : "",
		};
	})`)
	wantIDs := []string{"needs", "anomalies", "tasks", "units", "trains", "sessions", "decisions", "stats"}
	wantHeadings := []string{
		"Needs you (1)",
		"Agent anomalies (active 1 · main waiting longer than the time limit)",
		"Tasks (1)",
		"Units",
		"Trains",
		"Sessions",
		"Decisions (3 · 1 user)",
		"Statistics",
	}
	wantCounts := map[string]string{
		"needs":     "(1)",
		"anomalies": "(active 1 · main waiting longer than the time limit)",
		"tasks":     "(1)",
		"decisions": "(3 · 1 user)",
	}
	if len(sections) != len(wantIDs) {
		t.Fatalf("page: sections = %+v, want %d sections", sections, len(wantIDs))
	}
	lastTop := 0.0
	for i, section := range sections {
		if section.ID != wantIDs[i] {
			t.Errorf("page: section %d id = %q, want %q", i, section.ID, wantIDs[i])
		}
		if section.Heading != wantHeadings[i] {
			t.Errorf("page: section %d heading = %q, want %q", i, section.Heading, wantHeadings[i])
		}
		if section.Hidden {
			t.Errorf("page: section %d (%s) is hidden", i, section.ID)
		}
		if wantCount, collapsible := wantCounts[section.ID]; collapsible {
			if !section.HasToggle || section.Expanded != "false" || section.Controls != section.ID+"-body" ||
				section.BodyID != section.ID+"-body" || !section.BodyHidden || section.BodyDisplay != "none" ||
				section.Count != wantCount {
				t.Errorf("page: section %d (%s) initial collapse state = %+v, want count %q collapsed", i, section.ID, section, wantCount)
			}
		} else if section.HasToggle || section.BodyHidden || section.BodyDisplay == "none" || section.Count != "" {
			t.Errorf("page: section %d (%s) should stay open without a toggle: %+v", i, section.ID, section)
		}
		if i > 0 && section.Top <= lastTop {
			t.Errorf("page: section %d (%s) top = %v, want greater than previous top %v", i, section.ID, section.Top, lastTop)
		}
		lastTop = section.Top
	}

	if expanded := pageEval[bool](t, ctx, `(() => {
		const ids = ["needs", "anomalies", "tasks", "decisions"];
		for (const id of ids) {
			const toggle = document.querySelector("#" + id + " > h2 > .section-toggle");
			if (!toggle) return false;
			toggle.click();
		}
		return ids.every((id) => {
			const toggle = document.querySelector("#" + id + " > h2 > .section-toggle");
			const body = document.getElementById(id + "-body");
			return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden &&
				getComputedStyle(body).display !== "none" && body.getClientRects().length > 0);
		});
	})()`); !expanded {
		t.Fatal("page: collapsible sections did not expand")
	}
	taskRowSelector := fmt.Sprintf(`#tasks details.task-row[data-id="%d"]`, task)
	if got := strings.TrimSpace(pageText(t, ctx, taskRowSelector+" > summary .blocked-count")); got != "1 blocked" {
		t.Errorf("page: task row blocked count = %q, want 1 blocked", got)
	}
	if !pageNodeVisible(t, ctx, taskRowSelector+" > summary .blocked-count") {
		t.Error("page: task row blocked count is not visible after expanding Tasks")
	}
	categoryLabels := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#decisions details.decision-item .decision-category")).map((node) => (node.textContent || "").trim())`)
	if got, want := strings.Join(categoryLabels, "|"), "User decision|Agent decision|Agent decision"; got != want {
		t.Errorf("page: decision category labels = %q, want %q", got, want)
	}
	categoryAttrs := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#decisions details.decision-item .decision-category")).map((node) => node.dataset.category || "")`)
	if got, want := strings.Join(categoryAttrs, "|"), "user|agent|agent"; got != want {
		t.Errorf("page: decision category attributes = %q, want %q", got, want)
	}
	for _, row := range []string{decisionSelector, userSelector, newestAgentSelector} {
		if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
			const details = document.querySelector(%s);
			if (!details) return false;
			details.open = true;
			return details.open;
		})()`, pageJS(row))) {
			t.Fatalf("page: decision row %s did not open", row)
		}
	}
	for _, row := range []string{decisionSelector, newestAgentSelector} {
		labels := pageEval[[]string](t, ctx, fmt.Sprintf(
			`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
			pageJS(row+" dt"),
		))
		if got, want := strings.Join(labels, "|"), "Options|Reason|How to undo|Item"; got != want {
			t.Errorf("page: agent decision labels = %q, want %q", got, want)
		}
	}
	if after := dataGetDashboard(t, h.URL(), pageProject); len(after.Decisions) != 3 ||
		after.Decisions[0].ID != newestAgent || after.Decisions[1].ID != userDecision ||
		after.Decisions[2].ID != decision {
		t.Errorf("page: API decision order changed after expanding decisions: %+v", after.Decisions)
	}

	groupSelector := `#anomalies details[data-key="anomaly-group:example/app:wait-overdue:unassigned"]`
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const group = document.querySelector(%s);
		return Boolean(group && !group.open);
	})()`, pageJS(groupSelector))) {
		t.Fatal("page: anomaly group should start collapsed")
	}
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const group = document.querySelector(%s);
		const summary = group ? group.querySelector(":scope > summary.anomaly-group-summary") : null;
		if (!group || !summary) return false;
		summary.click();
		return group.open && summary.getClientRects().length > 0;
	})()`, pageJS(groupSelector))) {
		t.Fatal("page: anomaly group did not open when its summary was clicked")
	}
	groupText := pageText(t, ctx, groupSelector+" > summary.anomaly-group-summary")
	for _, want := range []string{"1 active", "Unassigned", "oldest fresh"} {
		if !strings.Contains(groupText, want) {
			t.Errorf("page: anomaly group summary = %q, want %q", groupText, want)
		}
	}
	assertNotContains := func(text, unwanted, context string) {
		t.Helper()
		if strings.Contains(text, unwanted) {
			t.Errorf("%s should not contain %q, actual %q", context, unwanted, text)
		}
	}
	anomalySelector := `#anomalies article.anomaly`
	anomalyText := pageText(t, ctx, anomalySelector)
	for _, want := range []string{
		"example/app", "Anomaly: waiting longer than the time limit", "wait anomaly label test",
		"Active, no session assigned yet", "Unassigned", "No item", "None",
		"Assign an owner or assignee session to handle it.", "The wait ends.",
		"First occurrence", "No repeated dismissal signal.",
	} {
		if !strings.Contains(anomalyText, want) {
			t.Errorf("page: anomaly card = %q, want %q", anomalyText, want)
		}
	}
	assertNotContains(anomalyText, "null", "anomaly card")
	assertNotContains(anomalyText, "undefined", "anomaly card")
	note := strings.TrimSpace(pageText(t, ctx, "#anomalies .anomalies-note"))
	const wantNote = "These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up."
	if note != wantNote {
		t.Errorf("page: anomalies note = %q, want %q", note, wantNote)
	}
	anomalyLabels := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
		pageJS(anomalySelector+" dt"),
	))
	if got, want := strings.Join(anomalyLabels, "|"), "Item|Handled by|Last recorded|Discovered|Age grade|Next step|Close when|Recurrence|Related dismiss reason|Improvement tracker"; got != want {
		t.Errorf("page: anomaly card labels = %q, want %q", got, want)
	}
	if got := strings.TrimSpace(pageText(t, ctx, anomalySelector+" dd.age-grade")); got != "fresh" {
		t.Errorf("page: anomaly age grade = %q, want fresh", got)
	}
	if got := strings.TrimSpace(pageEval[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).dataset.age || ""`, pageJS(anomalySelector+" dd.age-grade"),
	))); got != "fresh" {
		t.Errorf("page: anomaly age grade attribute = %q, want fresh", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, anomalySelector+" dd.recipients")); got != "None" {
		t.Errorf("page: unassigned anomaly handled by = %q, want None", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, anomalySelector+" dd.last-recorded")); got != "None" {
		t.Errorf("page: unassigned anomaly last recorded = %q, want None", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, anomalySelector+" dd.since")); !strings.HasPrefix(got, "discovered ") || !strings.HasSuffix(got, " ago") {
		t.Errorf("page: anomaly discovered = %q, want discovered ... ago", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, anomalySelector+" dd.recurrence")); got != "First occurrence" {
		t.Errorf("page: anomaly recurrence = %q, want First occurrence", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, anomalySelector+" dd.related-dismiss-reason")); got != "None" {
		t.Errorf("page: anomaly related dismiss reason = %q, want None", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, anomalySelector+" dd.improvement-tracker")); got != "No repeated dismissal signal." {
		t.Errorf("page: anomaly improvement tracker = %q, want No repeated dismissal signal.", got)
	}
	if visible := pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const check = (selector) => {
			const node = document.querySelector(selector);
			return Boolean(node && node.getClientRects().length > 0);
		};
		return check(%s) && check(%s) && check(%s) && check(%s);
	})()`,
		pageJS(fmt.Sprintf(`#needs article.waiting-item[data-id="%d"]`, pending)),
		pageJS(`#anomalies article.anomaly .kind-tag`),
		pageJS(decisionSelector),
		pageJS(userSelector+` dt`),
	)); !visible {
		t.Error("page: expanded sections do not show their waiting, anomaly and decision content")
	}

	if len(pageStats.Stats) != 1 || pageStats.Stats[0].Project != pageProject {
		t.Fatalf("page: statistics = %+v, want only %s", pageStats.Stats, pageProject)
	}
	stats := pageStats.Stats[0]
	if len(stats.Outcomes.Trend) != 30 {
		t.Fatalf("page: outcome trend has %d dates, want 30", len(stats.Outcomes.Trend))
	}
	firstDate := stats.Outcomes.Trend[0].Date
	lastDate := stats.Outcomes.Trend[len(stats.Outcomes.Trend)-1].Date
	wantWindow := fmt.Sprintf("Window: %s to %s (last 30 local calendar days)", firstDate, lastDate)
	wantRange := fmt.Sprintf("Date range: %s to %s", firstDate, lastDate)
	statsArticle := fmt.Sprintf(`#stats article.item.stats[data-project=%s]`, pageJS(pageProject))
	if got := strings.TrimSpace(pageText(t, ctx, statsArticle+" .stats-project")); got != pageProject {
		t.Errorf("page: statistics project = %q, want %q", got, pageProject)
	}
	if got := strings.TrimSpace(pageText(t, ctx, statsArticle+" .stats-window")); got != wantWindow {
		t.Errorf("page: statistics window = %q, want %q", got, wantWindow)
	}
	times := "times"
	if stats.Returned.Count == 1 {
		times = "time"
	}
	cardChecks := []struct {
		card     string
		selector string
		want     string
	}{
		{"returns", ".stat-label", "Returns"},
		{"returns", ".stat-value", fmt.Sprintf("%d %s", stats.Returned.Count, times)},
		{"returns", ".stat-meta", "Last 30 days"},
		{"ci-duration", ".stat-label", "CI duration"},
		{"tokens", ".stat-label", "Token usage"},
		{"tokens", ".stat-value", fmt.Sprintf("%s tokens", pageStatsCompact(stats.Tokens.Sum))},
		{"tokens", ".stat-meta", fmt.Sprintf("Exact: %s tokens", pageStatsExact(stats.Tokens.Sum))},
		{"units-finished", ".stat-label", "Units finished"},
		{"units-finished", ".stat-value", strconv.Itoa(stats.Outcomes.UnitsLanded + stats.Outcomes.UnitsCompleted)},
		{"units-finished", ".stat-meta", fmt.Sprintf("%d landed · %d completed",
			stats.Outcomes.UnitsLanded, stats.Outcomes.UnitsCompleted)},
	}
	if stats.CI.Count == 0 || stats.CI.MedianSeconds == nil {
		cardChecks = append(cardChecks,
			struct{ card, selector, want string }{"ci-duration", ".stat-value", "None"},
			struct{ card, selector, want string }{"ci-duration", ".stat-meta", "No CI records in the last 30 days"},
		)
	} else {
		runs := "runs"
		if stats.CI.Count == 1 {
			runs = "run"
		}
		cardChecks = append(cardChecks,
			struct{ card, selector, want string }{"ci-duration", ".stat-value", "median " + pageStatsDuration(*stats.CI.MedianSeconds)},
			struct{ card, selector, want string }{"ci-duration", ".stat-meta", fmt.Sprintf("%d %s", stats.CI.Count, runs)},
		)
	}
	for _, want := range cardChecks {
		if got := pageStatsKeyCard(t, ctx, pageProject, want.card, want.selector); got != want.want {
			t.Errorf("page: key card %s %s = %q, want %q", want.card, want.selector, got, want.want)
		}
	}
	method := pageEval[struct {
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
	})()`, pageJS(statsArticle+" details.stats-method")))
	if !method.Present || method.Open || method.Summary != "How these numbers are counted" ||
		method.Key != "stats-method:"+pageProject {
		t.Errorf("page: statistics method details = %+v", method)
	}
	groupTitles := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((el) => el.querySelector(":scope > h4")?.textContent || "")`,
		pageJS(statsArticle+" > .stat-group")))
	if !slices.Equal(groupTitles, []string{"Key numbers", "Cycle time", "Flow and quality", "Token usage"}) {
		t.Errorf("page: statistics group headings = %v", groupTitles)
	}
	kindNames := map[string]string{"task": "Task", "unit": "Unit", "work-item": "Work item"}
	hasPhaseCharts := false
	for _, phase := range stats.Phases {
		if len(phase.Trend) > 0 {
			hasPhaseCharts = true
			break
		}
	}
	wantTitles := []string{
		"Phase duration", "CI duration", "Units landed", "Units completed",
		"Work items completed", "Tasks completed", "Returns",
		"Token usage by day", "Token usage by class",
	}
	wantChartCount := 9
	if len(stats.Phases) > 0 && hasPhaseCharts {
		wantChartCount += len(stats.Phases)
		for _, phase := range stats.Phases {
			kind := kindNames[phase.Kind]
			if kind == "" {
				kind = phase.Kind
			}
			wantTitles = append(wantTitles, fmt.Sprintf("Time for %s (%s → %s)", kind, phase.FromLabel, phase.ToLabel))
		}
	}
	renderedTitles := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => node.textContent || "")`,
		pageJS(statsArticle+" .stat-chart .chart-title")))
	if len(renderedTitles) != wantChartCount || len(renderedTitles) != len(wantTitles) {
		t.Fatalf("page: chart titles = %v, want %d titles %v", renderedTitles, wantChartCount, wantTitles)
	}
	for _, want := range wantTitles {
		if !slices.Contains(renderedTitles, want) {
			t.Errorf("page: chart titles = %v, missing %q", renderedTitles, want)
		}
	}
	type pageChartInfo struct {
		Key        string `json:"key"`
		Title      string `json:"title"`
		Unit       string `json:"unit"`
		Current    string `json:"current"`
		Range      string `json:"range"`
		Label      string `json:"label"`
		DetailsKey string `json:"detailsKey"`
		Summary    string `json:"summary"`
		Open       bool   `json:"open"`
		Caption    string `json:"caption"`
	}
	charts := pageEval[[]pageChartInfo](t, ctx, fmt.Sprintf(`Array.from(document.querySelectorAll(%s)).map((fig) => {
		const plot = fig.querySelector(".chart-plot");
		const details = fig.querySelector(":scope > details.trend-details");
		const summary = details ? details.querySelector(":scope > summary") : null;
		const caption = details ? details.querySelector("caption") : null;
		return {
			key: fig.dataset.chartKey || "",
			title: fig.querySelector(".chart-title")?.textContent || "",
			unit: fig.querySelector(".chart-unit")?.textContent || "",
			current: fig.querySelector(".chart-current")?.textContent || "",
			range: fig.querySelector(".chart-range")?.textContent || "",
			label: plot ? (plot.getAttribute("aria-label") || "") : "",
			detailsKey: details ? (details.dataset.key || "") : "",
			summary: summary ? (summary.textContent || "") : "",
			open: Boolean(details && details.open),
			caption: caption ? (caption.textContent || "") : "",
		};
	})`, pageJS(statsArticle+" .stat-chart")))
	if len(charts) != wantChartCount {
		t.Fatalf("page: statistic charts = %d, want %d", len(charts), wantChartCount)
	}
	keys := make(map[string]bool, len(charts))
	for _, chart := range charts {
		if chart.Key == "" || chart.Title == "" || chart.Unit == "" || chart.Current == "" || chart.Range != wantRange {
			t.Errorf("page: chart headings = %+v, want title, unit, current and %q", chart, wantRange)
		}
		for _, part := range []string{chart.Title, chart.Unit, chart.Current, chart.Range} {
			if !strings.Contains(chart.Label, part) {
				t.Errorf("page: chart %q aria-label = %q, should contain %q", chart.Key, chart.Label, part)
			}
		}
		if chart.DetailsKey != chart.Key || chart.Summary != "Data table" || chart.Open || chart.Caption != chart.Title {
			t.Errorf("page: chart %q data table = key %q summary %q open %v caption %q",
				chart.Key, chart.DetailsKey, chart.Summary, chart.Open, chart.Caption)
		}
		if keys[chart.Key] {
			t.Errorf("page: duplicate chart key %q", chart.Key)
		}
		keys[chart.Key] = true
	}
	if got := pageEval[int](t, ctx, fmt.Sprintf(
		`document.querySelectorAll(%s).length`,
		pageJS(statsArticle+" .stat-chart > details.trend-details"))); got != wantChartCount {
		t.Errorf("page: data tables = %d, want %d", got, wantChartCount)
	}
	if got := pageEval[int](t, ctx, fmt.Sprintf(
		`document.querySelectorAll(%s).length`,
		pageJS(statsArticle+" .stat-chart > details.trend-details[open]"))); got != 0 {
		t.Errorf("page: open data tables by default = %d, want 0", got)
	}
	summaries := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => node.textContent || "")`,
		pageJS(statsArticle+" .stat-chart > details.trend-details > summary")))
	for i, summary := range summaries {
		if summary != "Data table" {
			t.Errorf("page: data table %d summary = %q, want Data table", i, summary)
		}
	}
	captions := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => node.textContent || "")`,
		pageJS(statsArticle+" .stat-chart > details.trend-details caption")))
	if !slices.Equal(captions, renderedTitles) {
		t.Errorf("page: data table captions = %v, want chart titles %v", captions, renderedTitles)
	}
	plotState := pageEval[struct {
		Count int  `json:"count"`
		Ok    bool `json:"ok"`
		Keys  int  `json:"keys"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const plots = Array.from(document.querySelectorAll(%s));
		return {
			count: plots.length,
			ok: plots.every((plot) => {
				const fig = plot.closest(".stat-chart");
				return plot.getAttribute("tabindex") === "0" && plot.getAttribute("role") === "img" &&
					(plot.getAttribute("aria-label") || "").length > 0 &&
					fig && plot.dataset.focusKey === "chart-plot:" + (fig.dataset.chartKey || "");
			}),
			keys: new Set(plots.map((plot) => plot.dataset.focusKey || "")).size,
		};
	})()`, pageJS(statsArticle+" .stat-chart .chart-plot")))
	if plotState.Count != wantChartCount || !plotState.Ok || plotState.Keys != wantChartCount {
		t.Errorf("page: chart plots = %+v, want %d focusable uniquely keyed plots", plotState, wantChartCount)
	}
	if got := pageEval[int](t, ctx, fmt.Sprintf(
		`document.querySelectorAll(%s).length`,
		pageJS(statsArticle+" .stat-chart [style]"))); got != 0 {
		t.Errorf("page: inline style attributes in charts = %d, want 0", got)
	}
	if got := pageEval[int](t, ctx, fmt.Sprintf(
		`document.querySelectorAll(%s).length`,
		pageJS(statsArticle+" .phases .tile, "+statsArticle+" .phase.tile"))); got != 0 {
		t.Errorf("page: old phase tiles = %d, want 0", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, statsArticle+" .reported-content h4")); got != "Reported content" {
		t.Errorf("page: reported content heading = %q", got)
	}
	reportedLabels := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
		pageJS(statsArticle+" .reported-content dt")))
	if !slices.Equal(reportedLabels, []string{"Required", "Missing", "Mismatched", "Corrected"}) {
		t.Errorf("page: reported content labels = %v", reportedLabels)
	}
	if got := pageEval[int](t, ctx, fmt.Sprintf(
		`document.querySelectorAll(%s).length`,
		pageJS(statsArticle+" .reported-content svg, "+statsArticle+" .reported-content canvas, "+
			statsArticle+" .reported-content .chart, "+statsArticle+" .reported-content .stat-chart"))); got != 0 {
		t.Errorf("page: reported content charts or graphics = %d, want 0", got)
	}
	if got := pageEval[int](t, ctx, `document.querySelectorAll('#stats > .section-toggle, #stats [data-section-body][hidden]').length`); got != 0 {
		t.Errorf("page: statistics collapse controls = %d, want 0", got)
	}

	pageNavigate(t, ctx, h.URL()+"/?project="+url.QueryEscape(pageProject))
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	filteredProjects := pageEval[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#stats article.item.stats")).map((node) => node.dataset.project || "")`)
	if !slices.Equal(filteredProjects, []string{pageProject}) {
		t.Errorf("page: filtered statistics projects = %v, want [%s]", filteredProjects, pageProject)
	}
	if got := pageStatsKeyCard(t, ctx, pageProject, "units-finished", ".stat-value"); got != strconv.Itoa(stats.Outcomes.UnitsLanded+stats.Outcomes.UnitsCompleted) {
		t.Errorf("page: filtered units finished = %q, want %d", got, stats.Outcomes.UnitsLanded+stats.Outcomes.UnitsCompleted)
	}

	pageNavigate(t, ctx, h.URL()+"/?project="+url.QueryEscape(pageOtherProject))
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	otherProjects := pageEval[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#stats article.item.stats")).map((node) => node.dataset.project || "")`)
	if !slices.Equal(otherProjects, []string{pageOtherProject}) {
		t.Errorf("page: other project statistics = %v, want [%s]", otherProjects, pageOtherProject)
	}
	for _, want := range []struct{ card, selector, want string }{
		{"returns", ".stat-value", "0 times"},
		{"ci-duration", ".stat-value", "None"},
		{"ci-duration", ".stat-meta", "No CI records in the last 30 days"},
		{"tokens", ".stat-value", "0 tokens"},
		{"units-finished", ".stat-value", "0"},
		{"units-finished", ".stat-meta", "0 landed · 0 completed"},
	} {
		if got := pageStatsKeyCard(t, ctx, pageOtherProject, want.card, want.selector); got != want.want {
			t.Errorf("page: other project key card %s %s = %q, want %q", want.card, want.selector, got, want.want)
		}
	}
	otherArticle := fmt.Sprintf(`#stats article.item.stats[data-project=%s]`, pageJS(pageOtherProject))
	if got := pageEval[int](t, ctx, fmt.Sprintf(
		`document.querySelectorAll(%s).length`,
		pageJS(otherArticle+" .stat-chart > details.trend-details[open]"))); got != 0 {
		t.Errorf("page: other project open data tables = %d, want 0", got)
	}
	if !pageEval[bool](t, ctx, `Array.from(document.querySelectorAll("main .progress-bar")).every((bar) => {
		const summary = bar.closest("summary");
		const breakdown = summary ? summary.querySelector(".progress-breakdown") : null;
		const aria = bar.getAttribute("aria-label") || "";
		const want = aria === "No units" ? "No units" : aria.replace(/^Unit progress: /, "");
		return Boolean(breakdown && breakdown.getClientRects().length > 0 && breakdown.textContent === want && want !== "");
	})`) {
		t.Error("page: visible progress bars are missing matching text breakdowns")
	}
}

// TestPageBoardedUnit checks REQ-dashboard-017: a boarded unit shows its
// boarded elapsed time and no merge-train queue position or check results.
func TestPageBoardedUnit(t *testing.T) {
	h := pageStartHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 2 * time.Hour
		c.Reconcile.Interval = 2 * time.Hour
	}))
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")

	repo := h.Repo(pageProject)
	dir := repo.Path()
	heads := repo.RemoteHeads()
	base := heads["main"]
	if base == "" {
		t.Fatalf("page: project %q has no main branch: %+v", pageProject, heads)
	}
	const branch = "page-boarded"
	if _, err := repo.Git(dir, "checkout", "-q", "-b", branch); err != nil {
		t.Fatalf("page: creating branch %q: %v", branch, err)
	}
	commit := repo.Commit(dir, map[string]string{"feature.txt": "boarded feature\n"})

	unit := pageCreateUnit(t, architect, "boarded unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, map[string]any{"branch": branch})
	pageRecordEvents(t, engineer, "submitted", []int64{unit}, map[string]any{"commit": commit})
	pageRecordEvents(t, architect, "approved", []int64{unit}, map[string]any{"commit": commit})
	pageRecordEvents(t, engineer, "boarded", []int64{unit}, map[string]any{
		"branch": branch,
		"commit": commit,
		"base":   base,
	})
	h.Settle()
	h.Clock().Advance(40 * time.Minute)
	h.Settle()

	ctx := browser.New(t, browser.WithManualTimers())
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	articleSelector := fmt.Sprintf(`#units .column-ready-to-land article.unit-card[data-id="%d"]`, unit)
	pageWaitTextContains(t, ctx, 10*time.Second, "boarded unit", articleSelector+` .status-pill`, "Boarded")
	readyColumn := pageFindUnitColumn(t, ctx, "ready-to-land")
	if readyColumn.Collapsible != "true" || readyColumn.Expanded != "false" || !readyColumn.TogglePresent ||
		readyColumn.ToggleExpanded != "false" || readyColumn.ToggleControls != "units-column-ready-to-land-body" ||
		readyColumn.ToggleFocusKey != "units-column:ready-to-land" ||
		readyColumn.BodyID != "units-column-ready-to-land-body" || !readyColumn.BodyHidden ||
		readyColumn.BodyVisible || readyColumn.Cards != 1 || readyColumn.VisibleCards != 0 ||
		readyColumn.Count != "1" || !readyColumn.CountVisible {
		t.Fatalf("page: ready-to-land default column = %+v, want collapsed with visible count", readyColumn)
	}
	if pageNodeVisible(t, ctx, articleSelector) {
		t.Error("page: boarded card is visible while ready-to-land is collapsed")
	}
	top := pageReadTopBlockers(t, ctx)
	if top.Heading != "Top blockers (0)" || top.Count != "(0)" || !top.EmptySet ||
		top.Empty != "No blocked units." || len(top.Items) != 0 || top.More != "" {
		t.Errorf("page: Top blockers for unblocked unit = %+v, want empty state", top)
	}
	pageExpandUnitColumn(t, ctx, "ready-to-land")
	expandedReady := pageFindUnitColumn(t, ctx, "ready-to-land")
	if expandedReady.Expanded != "true" || expandedReady.ToggleExpanded != "true" ||
		expandedReady.BodyHidden || !expandedReady.BodyVisible || expandedReady.VisibleCards != 1 ||
		!pageNodeVisible(t, ctx, articleSelector) || !pageNodeVisible(t, ctx, articleSelector+` .status-pill`) {
		t.Errorf("page: ready-to-land after expansion = %+v, want visible boarded card", expandedReady)
	}

	status := strings.TrimSpace(pageText(t, ctx, articleSelector+` .status-pill`))
	session := strings.TrimSpace(pageText(t, ctx, articleSelector+` .session`))
	timing := strings.TrimSpace(pageText(t, ctx, articleSelector+` .timing`))
	const wantTiming = "40 minutes, no usual duration"
	if status != "Boarded" || session != "engineer-1" || timing != wantTiming {
		t.Fatalf("page: boarded unit status/session/timing = %q/%q/%q, want %q/%q/%q",
			status, session, timing, "Boarded", "engineer-1", wantTiming)
	}
	articleText := strings.ToLower(pageText(t, ctx, articleSelector))
	for _, forbidden := range []string{"queue", "position", "check", "merge-train", "merge train"} {
		if strings.Contains(articleText, forbidden) {
			t.Errorf("page: boarded unit article mentions %q: %s", forbidden, articleText)
		}
	}
}

// TestPageReadOnlyClicks checks REQ-dashboard-001: clicking every clickable
// element sends only GET requests and leaves the ledger unchanged.
func TestPageReadOnlyClicks(t *testing.T) {
	h := pageStartHarness(t)
	h.Register(pageOtherProject)
	h.Settle()
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	unit := pageCreateUnit(t, architect, "read only unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	reviewUnit := pageCreateUnit(t, architect, "read only review unit")
	pageRecordEvents(t, architect, "dispatched", []int64{reviewUnit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{reviewUnit}, nil)
	pageRecordEvents(t, engineer, "submitted", []int64{reviewUnit}, map[string]any{"note": "ready for review"})
	h.Settle()
	before := pageShowRaw(t, architect)

	ctx := browser.New(t, browser.WithManualTimers())
	requests := pageListenRequests(t, ctx)
	base := h.URL()
	pageNavigate(t, ctx, base+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWaitTextContains(t, ctx, 10*time.Second, "read only unit",
		fmt.Sprintf(`#units .column-in-progress article.unit-card[data-id="%d"]`, unit), "In progress")
	reviewCardSelector := fmt.Sprintf(`#units .column-in-review article.unit-card[data-id="%d"]`, reviewUnit)
	pageWaitTextContains(t, ctx, 10*time.Second, "read only review unit", reviewCardSelector, "read only review unit")
	if column := pageFindUnitColumn(t, ctx, "in-review"); column.Collapsible != "true" || column.Expanded != "false" ||
		!column.TogglePresent || column.ToggleExpanded != "false" || !column.BodyHidden || column.VisibleCards != 0 ||
		column.Cards != 1 {
		t.Fatalf("page: in-review default column = %+v, want collapsed with one hidden card", column)
	}

	links := pageLinks(t, ctx)
	hrefs := make(map[string]bool, len(links))
	for _, link := range links {
		hrefs[link.Href] = true
	}
	for _, want := range []string{"/", "/?project=example%2Fapp", "/?project=example%2Fweb"} {
		if !hrefs[want] {
			t.Fatalf("page: links = %+v, want link %q", links, want)
		}
	}
	var navigationLinks []pageLink
	var fragmentHrefs []string
	seenFragments := map[string]bool{}
	for _, link := range links {
		if strings.HasPrefix(link.Href, "#") {
			if link.Nav && !seenFragments[link.Href] {
				seenFragments[link.Href] = true
				fragmentHrefs = append(fragmentHrefs, link.Href)
			}
			continue
		}
		if !strings.HasPrefix(link.Href, "/") {
			continue
		}
		navigationLinks = append(navigationLinks, link)
	}
	if len(fragmentHrefs) == 0 {
		t.Fatal("page: no overview or internal fragment links found")
	}
	for _, link := range navigationLinks {
		pageNavigate(t, ctx, base+"/")
		pageWaitStatus(t, ctx, 10*time.Second, "ok")
		pageClickLinkByIndex(t, ctx, link.Index)
		pageWaitAfterClick(t, ctx, 10*time.Second, "ok")
	}

	pageNavigate(t, ctx, base+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWaitTextContains(t, ctx, 10*time.Second, "read only review unit", reviewCardSelector, "read only review unit")
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const toggle = document.querySelector(%s);
		if (!toggle) return false;
		toggle.click();
		const body = document.getElementById(toggle.getAttribute("aria-controls") || "");
		return Boolean(body && toggle.getAttribute("aria-expanded") === "true" && !body.hidden);
	})()`, pageJS(`#units .unit-column[data-column="in-review"] .column-toggle`))) {
		t.Fatal("page: column toggle did not expand in-review")
	}
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const card = document.querySelector(%s);
		if (!card || card.getClientRects().length === 0) return false;
		const toggle = card.querySelector(".unit-toggle");
		if (!toggle) return false;
		toggle.click();
		const details = document.getElementById(toggle.getAttribute("aria-controls") || "");
		return Boolean(details && toggle.getAttribute("aria-expanded") === "true" && !details.hidden &&
			details.getClientRects().length > 0);
	})()`, pageJS(reviewCardSelector))) {
		t.Fatal("page: Details button did not expand the in-review card")
	}
	pageNextFrames(t, ctx)
	beforeFragments := len(requests.snapshot())
	for _, href := range fragmentHrefs {
		expr := fmt.Sprintf(`(() => {
			const link = Array.from(document.querySelectorAll("a[href]"))
				.find((node) => node.getAttribute("href") === %s);
			if (!link) return false;
			link.click();
			return true;
		})()`, pageJS(href))
		if !pageEval[bool](t, ctx, expr) {
			t.Fatalf("page: cannot click fragment link %q", href)
		}
		pageNextFrames(t, ctx)
	}
	afterFragments := requests.snapshot()
	if len(afterFragments) != beforeFragments {
		t.Errorf("page: fragment clicks made %d requests, want 0: %+v", len(afterFragments)-beforeFragments, afterFragments[beforeFragments:])
	}
	if hash := pageEval[string](t, ctx, `window.location.hash`); hash != "" {
		t.Errorf("page: fragment clicks changed URL hash to %q", hash)
	}

	pageNavigate(t, ctx, base+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if clicked := pageClickNonLinkElements(t, ctx); clicked == 0 {
		t.Fatal("page: no clickable non-link element found")
	}
	pageNextFrames(t, ctx)

	pageNavigate(t, ctx, base+"/?project=missing%2Frepo")
	pageWaitStatus(t, ctx, 10*time.Second, "unknown-project")
	pageClickSelector(t, ctx, `#status a[href="/"]`)
	pageWaitAfterClick(t, ctx, 10*time.Second, "ok")

	pageNavigate(t, ctx, base+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if got := strings.TrimSpace(pageText(t, ctx, "#refresh-toggle")); got != "Pause refresh" {
		t.Errorf("page: refresh toggle after reload = %q, want Pause refresh", got)
	}
	beforeAutoRefresh := len(requests.snapshot())
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("page: advancing timers after reload: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := browser.WaitFor(waitCtx, func(context.Context) (bool, error) {
		for _, entry := range requests.snapshot()[beforeAutoRefresh:] {
			parsed, err := url.Parse(entry.URL)
			if err == nil && entry.Method == http.MethodGet && parsed.Path == "/api/v1/dashboard" {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		t.Fatalf("page: automatic refresh did not resume after reload: %v", err)
	}

	entries := requests.snapshot()
	if len(entries) == 0 {
		t.Fatal("page: the browser recorded no requests")
	}
	sawDocument := false
	sawDashboard := false
	for _, entry := range entries {
		if entry.Method != http.MethodGet {
			t.Errorf("page: request %s %s did not use GET", entry.Method, entry.URL)
		}
		parsed, err := url.Parse(entry.URL)
		if err != nil {
			t.Errorf("page: parsing request URL %q: %v", entry.URL, err)
			continue
		}
		switch parsed.Path {
		case "/":
			sawDocument = true
		case "/api/v1/dashboard":
			sawDashboard = true
		}
	}
	if !sawDocument || !sawDashboard {
		t.Errorf("page: recorded requests missing document=%v dashboard=%v: %+v", sawDocument, sawDashboard, entries)
	}

	h.Settle()
	after := pageShowRaw(t, architect)
	if !bytes.Equal(before, after) {
		t.Fatalf("page: ledger.show changed after page interactions\nbefore: %s\nafter: %s", before, after)
	}
}

// TestPageServiceStopped checks the stopped-service behavior in
// design-dashboard.md: the open page keeps its content with its time, and
// recovers on its own after the service starts again.
func TestPageServiceStopped(t *testing.T) {
	h := pageStartHarness(t)
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	unit := pageCreateUnit(t, architect, "stop start unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	h.Settle()

	ctx := browser.New(t, browser.WithManualTimers())
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	articleSelector := fmt.Sprintf(`#units .column-in-progress article.unit-card[data-id="%d"]`, unit)
	pageWaitTextContains(t, ctx, 10*time.Second, "unit content", articleSelector, "In progress")
	inProgressColumn := pageFindUnitColumn(t, ctx, "in-progress")
	if inProgressColumn.Priority != "true" || inProgressColumn.TogglePresent || inProgressColumn.VisibleCards != 1 ||
		!pageNodeVisible(t, ctx, articleSelector) {
		t.Errorf("page: in-progress column = %+v, want visible priority card", inProgressColumn)
	}
	contentBefore := pageText(t, ctx, articleSelector)
	timeBefore := strings.TrimSpace(pageText(t, ctx, "#status-time"))
	if !strings.HasPrefix(timeBefore, "content as of ") {
		t.Fatalf("page: initial status time = %q, want content as of ...", timeBefore)
	}

	h.Stop()
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("page: advancing timers after stop: %v", err)
	}
	pageWaitStatus(t, ctx, 10*time.Second, "stale")
	if status := pageText(t, ctx, "#status"); !strings.Contains(status, "Cannot reach the service") {
		t.Errorf("page: stale status = %q, want Cannot reach the service", status)
	}
	if contentAfter := pageText(t, ctx, articleSelector); contentAfter != contentBefore {
		t.Errorf("page: content after stop = %q, want %q", contentAfter, contentBefore)
	}
	if timeAfter := strings.TrimSpace(pageText(t, ctx, "#status-time")); timeAfter != timeBefore {
		t.Errorf("page: stale content time = %q, want %q", timeAfter, timeBefore)
	}

	h.Start()
	h.Settle()
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("page: advancing timers after start: %v", err)
	}
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if status := pageText(t, ctx, "#status"); !strings.Contains(status, "Updated") {
		t.Errorf("page: recovered status = %q, want Updated", status)
	}
	pageWaitTextContains(t, ctx, 10*time.Second, "content after restart", articleSelector, "In progress")
}

type pageCSPProbe struct {
	Found             bool   `json:"found"`
	Text              string `json:"text"`
	ChildElements     int    `json:"childElements"`
	BodyHasText       bool   `json:"bodyHasText"`
	InlineScripts     int    `json:"inlineScripts"`
	InlineRan         bool   `json:"inlineRan"`
	ListenerInstalled bool   `json:"listenerInstalled"`
	Violations        int    `json:"violations"`
}

// TestPageContentSecurityPolicy checks that the real page response carries the
// Content Security Policy and nosniff headers, that a title containing a
// script tag is rendered as text without executing, and that the page reports
// no policy violations.
func TestPageContentSecurityPolicy(t *testing.T) {
	h := pageStartHarness(t)
	status, header, _ := pageHTTPGet(t, h.URL()+"/")
	if status != http.StatusOK {
		t.Fatalf("page: GET / answered %d, want 200", status)
	}
	const wantCSP = "default-src 'self'; frame-ancestors 'none'"
	if got := header.Get("Content-Security-Policy"); got != wantCSP {
		t.Errorf("page: Content-Security-Policy = %q, want %q", got, wantCSP)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("page: X-Content-Type-Options = %q, want nosniff", got)
	}

	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	title := `unit <script>window.__devflowCspExecuted = true</script>`
	unit := pageCreateUnit(t, architect, title)
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	h.Settle()

	ctx := browser.New(t, browser.WithManualTimers())
	pageInstallScriptOnNewDocument(t, ctx, `(() => {
		window.__pageCspListenerInstalled = true;
		window.__pageCspViolationCount = 0;
		document.addEventListener("securitypolicyviolation", () => {
			window.__pageCspViolationCount += 1;
		});
	})();`)
	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWaitTextContains(t, ctx, 10*time.Second, "script title rendered as text",
		fmt.Sprintf(`#units .column-in-progress article.unit-card[data-id="%d"]`, unit), title)
	pageNextFrames(t, ctx)

	probe := pageEval[pageCSPProbe](t, ctx, fmt.Sprintf(`(() => {
		const title = %s;
		const nodes = Array.from(document.querySelectorAll("#units article.unit-card .title"));
		const node = nodes.find((item) => item.textContent === title);
		const scripts = Array.from(document.querySelectorAll("script"));
		return {
			found: node !== undefined,
			text: node ? node.textContent : "",
			childElements: node ? node.children.length : -1,
			bodyHasText: (document.body.textContent || "").includes(title),
			inlineScripts: scripts.filter((script) => !script.src && (script.textContent || "").trim() !== "").length,
			inlineRan: Boolean(window.__devflowCspExecuted),
			listenerInstalled: Boolean(window.__pageCspListenerInstalled),
			violations: typeof window.__pageCspViolationCount === "number" ? window.__pageCspViolationCount : -1,
		};
	})()`, pageJS(title)))
	if !probe.Found {
		t.Errorf("page: title element not found; probe = %+v", probe)
	}
	if probe.Text != title {
		t.Errorf("page: title text = %q, want %q", probe.Text, title)
	}
	if probe.ChildElements != 0 {
		t.Errorf("page: title has %d child elements, want none", probe.ChildElements)
	}
	if !probe.BodyHasText {
		t.Error("page: body text does not contain the literal script title")
	}
	if probe.InlineScripts != 0 {
		t.Errorf("page: found %d inline script elements, want none", probe.InlineScripts)
	}
	if probe.InlineRan {
		t.Error("page: script in the title executed")
	}
	if !probe.ListenerInstalled {
		t.Error("page: securitypolicyviolation listener was not installed")
	}
	if probe.Violations != 0 {
		t.Errorf("page: reported %d Content Security Policy violations, want 0", probe.Violations)
	}
}
