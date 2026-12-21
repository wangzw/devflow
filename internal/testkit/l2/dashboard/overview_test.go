package dashboard

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

type pageOverviewItem struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Count     string `json:"count"`
	Text      string `json:"text"`
	Href      string `json:"href"`
	Target    string `json:"target"`
	AriaLabel string `json:"ariaLabel"`
	FocusKey  string `json:"focusKey"`
}

type pageOverviewState struct {
	Hidden  bool               `json:"hidden"`
	Display string             `json:"display"`
	Items   []pageOverviewItem `json:"items"`
}

type pageOverviewExpectation struct {
	key    string
	label  string
	count  string
	target string
}

func pageReadOverview(t *testing.T, ctx context.Context) pageOverviewState {
	t.Helper()
	return pageEval[pageOverviewState](t, ctx, `(() => {
		const nav = document.getElementById("overview");
		if (!nav) return { hidden: true, display: "missing", items: [] };
		return {
			hidden: nav.hidden,
			display: getComputedStyle(nav).display,
			items: Array.from(nav.querySelectorAll(".overview-item")).map((link) => ({
				key: link.dataset.overviewKey || "",
				label: (link.querySelector(".overview-label") || {}).textContent || "",
				count: (link.querySelector(".overview-count") || {}).textContent || "",
				text: link.textContent || "",
				href: link.getAttribute("href") || "",
				target: link.dataset.overviewTarget || "",
				ariaLabel: link.getAttribute("aria-label") || "",
				focusKey: link.dataset.focusKey || "",
			})),
		};
	})()`)
}

func pageAssertOverviewItems(t *testing.T, state pageOverviewState, want []pageOverviewExpectation) {
	t.Helper()
	if len(state.Items) != len(want) {
		t.Fatalf("page: overview item count = %d, want %d: %+v", len(state.Items), len(want), state.Items)
	}
	for i, expected := range want {
		got := state.Items[i]
		if got.Key != expected.key || got.Label != expected.label || got.Count != expected.count {
			t.Errorf("page: overview item %d = %s/%s/%s, want %s/%s/%s",
				i, got.Key, got.Label, got.Count, expected.key, expected.label, expected.count)
			continue
		}
		if got.Target != expected.target || got.Href != "#"+expected.target {
			t.Errorf("page: overview item %s target = %q href = %q, want %q", expected.key, got.Target, got.Href, expected.target)
		}
		if got.Text != expected.label+" "+expected.count {
			t.Errorf("page: overview item %s text = %q, want %q", expected.key, got.Text, expected.label+" "+expected.count)
		}
		if got.AriaLabel != expected.label+": "+expected.count {
			t.Errorf("page: overview item %s aria-label = %q, want %q", expected.key, got.AriaLabel, expected.label+": "+expected.count)
		}
		if got.FocusKey != "overview:"+expected.key {
			t.Errorf("page: overview item %s focus key = %q, want overview:%s", expected.key, got.FocusKey, expected.key)
		}
	}
}

func TestPageOverviewCountsAndNavigation(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	for _, issue := range []int{101, 102, 103, 104, 105} {
		h.GitHub().SetIssue(dataApp, fakegithub.Issue{
			Number: issue,
			Title:  fmt.Sprintf("Overview issue %d", issue),
			State:  "open",
		})
	}
	h.GitHub().SetIssue(dataWeb, fakegithub.Issue{Number: 201, Title: "Web overview issue", State: "open"})

	architect := h.Session(dataApp, "architect-overview")
	engineer := h.Session(dataApp, "engineer-overview")
	h.Session(dataApp, "healthy-overview")
	webArchitect := h.Session(dataWeb, "architect-web-overview")
	webEngineer := h.Session(dataWeb, "engineer-web-overview")
	h.Settle()

	taskID := dataCreateItem(t, architect, map[string]any{"kind": "task", "title": "Overview task", "issue": 101})
	taskUnitID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Task overview unit", "issue": 102, "parent": strconv.FormatInt(taskID, 10),
	})
	rootUnitID := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "Root overview unit", "issue": 103})
	returnedUnitID := dataCreateItem(t, engineer, map[string]any{"kind": "unit", "title": "Returned overview unit", "issue": 104})
	loadUnitID := dataCreateItem(t, engineer, map[string]any{"kind": "unit", "title": "Load overview unit", "issue": 105})
	webUnitID := dataCreateItem(t, webArchitect, map[string]any{"kind": "unit", "title": "Web overview unit", "issue": 201})

	dataRecord(t, architect, "dispatched", []int64{taskUnitID}, map[string]any{"assignee": "engineer-overview"})
	dataRecord(t, engineer, "started", []int64{taskUnitID}, nil)
	dataRecord(t, architect, "dispatched", []int64{rootUnitID}, map[string]any{"assignee": "engineer-overview"})
	dataRecord(t, engineer, "dispatched", []int64{returnedUnitID}, map[string]any{"assignee": "engineer-overview"})
	dataRecord(t, engineer, "started", []int64{returnedUnitID}, nil)
	dataRecord(t, engineer, "returned", []int64{returnedUnitID}, map[string]any{"note": "needs rework for overview"})
	dataRecord(t, webArchitect, "dispatched", []int64{webUnitID}, map[string]any{"assignee": "engineer-web-overview"})
	dataRecord(t, webEngineer, "started", []int64{webUnitID}, nil)

	taskUnitRef := strconv.FormatInt(taskUnitID, 10)
	rootUnitRef := strconv.FormatInt(rootUnitID, 10)
	loadUnitRef := strconv.FormatInt(loadUnitID, 10)
	webUnitRef := strconv.FormatInt(webUnitID, 10)
	waitsStart(t, h, engineer, map[string]any{"item": loadUnitRef, "kind": "load", "reason": "Overview load wait"})
	waitsStart(t, h, engineer, map[string]any{
		"item": rootUnitRef, "kind": "conflict", "waited_item": webUnitRef, "reason": "Cross project conflict",
	})
	waitsStart(t, h, engineer, map[string]any{
		"kind": "answer", "waited_session": "architect-overview", "reason": "Itemless overview wait",
	})
	dataRaise(t, architect, map[string]any{
		"item":           taskUnitRef,
		"kind":           "decision",
		"question":       "Which overview layout should the page use?",
		"context":        "The overview has two layout options.",
		"options":        []string{"compact", "wide"},
		"recommendation": "compact",
	})
	decisionID := dataDecide(t, architect, map[string]any{
		"item":     taskUnitRef,
		"source":   "user",
		"question": "Which overview heading style?",
		"choice":   "plain",
	})
	pageCallOK(t, architect, "ledger.correct", map[string]any{
		"decision": decisionID,
		"why":      "The recorded overview heading choice was wrong",
		"choice":   "bold",
	})
	waitsInsertAnomaly(t, h, dataApp, "wait-overdue", h.Clock().Now())
	dataAdvance(t, h, 2*time.Minute)

	appExpectations := []pageOverviewExpectation{
		{"needs", "Needs you", "1", "needs"},
		{"anomalies", "Active anomalies", "1", "anomalies"},
		{"open-tasks", "Open tasks", "1", "tasks"},
		{"open-units", "Open units", "4", "units"},
		{"in-progress", "In progress", "2", "units"},
		{"returned", "Returned", "1", "units"},
		{"waiting", "Waiting", "2", "units"},
		{"blocked", "Blocked", "1", "units"},
		{"decisions-changed", "Decisions changed", "1", "decisions"},
		{"sessions-flagged", "Sessions flagged", "1", "sessions"},
	}
	allExpectations := []pageOverviewExpectation{
		{"needs", "Needs you", "1", "needs"},
		{"anomalies", "Active anomalies", "1", "anomalies"},
		{"open-tasks", "Open tasks", "1", "tasks"},
		{"open-units", "Open units", "5", "units"},
		{"in-progress", "In progress", "3", "units"},
		{"returned", "Returned", "1", "units"},
		{"waiting", "Waiting", "2", "units"},
		{"blocked", "Blocked", "1", "units"},
		{"decisions-changed", "Decisions changed", "1", "decisions"},
		{"sessions-flagged", "Sessions flagged", "1", "sessions"},
	}

	ctx := browser.New(t, browser.WithManualTimers())
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 320)); err != nil {
		t.Fatalf("page: setting viewport: %v", err)
	}
	requests := pageListenRequests(t, ctx)
	appURL := h.URL() + "/?project=" + url.QueryEscape(dataApp)
	pageNavigate(t, ctx, appURL)
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWait(t, ctx, 10*time.Second, "overview items", `document.querySelectorAll("#overview .overview-item").length === 10`)

	overview := pageReadOverview(t, ctx)
	if overview.Hidden || overview.Display == "none" {
		t.Fatalf("page: overview is hidden in single-project view: %+v", overview)
	}
	pageAssertOverviewItems(t, overview, appExpectations)
	if got := pageEval[bool](t, ctx, `(() => {
		const overview = document.getElementById("overview");
		const needs = document.getElementById("needs");
		return Boolean(overview && needs && (overview.compareDocumentPosition(needs) & Node.DOCUMENT_POSITION_FOLLOWING));
	})()`); !got {
		t.Error("page: overview should appear before Needs you")
	}

	healthyDetails := `#sessions details[data-key="sessions-healthy"]`
	pageWait(t, ctx, 10*time.Second, "session health grouping", `(() => {
		const flagged = document.querySelector('#sessions .sessions-flagged article.session-card[data-name="engineer-overview"]');
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const names = Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card'))
			.map((card) => card.dataset.name || "");
		return Boolean(flagged && flagged.checkVisibility() && details && !details.open &&
			names.join('|') === 'architect-overview|healthy-overview');
	})()`)
	if got := strings.TrimSpace(pageText(t, ctx, healthyDetails+" > summary")); got != "Healthy sessions (2)" {
		t.Errorf("page: healthy sessions summary = %q, want Healthy sessions (2)", got)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s).dataset.focusKey || ""`, pageJS(healthyDetails+" > summary"))); got != "sessions-healthy" {
		t.Errorf("page: healthy sessions summary focus key = %q, want sessions-healthy", got)
	}
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const summary = document.querySelector(%s);
		if (!summary) return false;
		summary.focus();
		return document.activeElement === summary;
	})()`, pageJS(healthyDetails+" > summary"))) {
		t.Fatal("page: cannot focus healthy sessions summary")
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("page: Enter on healthy sessions summary failed: %v", err)
	}
	pageWait(t, ctx, 10*time.Second, "healthy sessions expanded by Enter", `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const cards = Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card'));
		return Boolean(details && details.open && cards.length === 2 && cards.every((card) => card.checkVisibility()));
	})()`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(" ")); err != nil {
		t.Fatalf("page: Space on healthy sessions summary failed: %v", err)
	}
	pageWait(t, ctx, 10*time.Second, "healthy sessions collapsed by Space", `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		return Boolean(details && !details.open);
	})()`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(" ")); err != nil {
		t.Fatalf("page: second Space on healthy sessions summary failed: %v", err)
	}
	pageWait(t, ctx, 10*time.Second, "healthy sessions reopened by Space", `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		return Boolean(details && details.open);
	})()`)
	if got := pageText(t, ctx, `#sessions article[data-name="architect-overview"]`); !strings.Contains(got, "architect-overview") || !strings.Contains(got, "In progress") {
		t.Errorf("page: architect-overview healthy card = %q", got)
	}

	requestCount := len(requests.snapshot())
	beforeURL := pageEval[string](t, ctx, `window.location.href`)
	if !pageEval[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="needs"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`) {
		t.Fatal("page: cannot focus Needs you overview link")
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("page: Enter on overview link failed: %v", err)
	}
	pageWait(t, ctx, 10*time.Second, "overview Needs you navigation", `(() => {
		const needs = document.getElementById("needs");
		const toggle = needs ? needs.querySelector(":scope > h2 > .section-toggle") : null;
		const body = document.getElementById("needs-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden &&
			document.activeElement === needs && needs.getAttribute("tabindex") === "-1" &&
			needs.dataset.focusKey === "section:needs" && window.scrollY > 0 && window.location.hash === "");
	})()`)
	if after := pageEval[string](t, ctx, `window.location.href`); after != beforeURL {
		t.Errorf("page: overview keyboard navigation changed URL to %q, want %q", after, beforeURL)
	}
	if got := len(requests.snapshot()); got != requestCount {
		t.Errorf("page: overview keyboard navigation made %d extra requests", got-requestCount)
	}

	if !pageEval[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="open-tasks"]');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("page: cannot click Open tasks overview link")
	}
	pageWait(t, ctx, 10*time.Second, "overview Tasks navigation", `(() => {
		const tasks = document.getElementById("tasks");
		const toggle = tasks ? tasks.querySelector(":scope > h2 > .section-toggle") : null;
		const body = document.getElementById("tasks-body");
		const needsToggle = document.querySelector("#needs > h2 > .section-toggle");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden &&
			document.activeElement === tasks && tasks.dataset.focusKey === "section:tasks" &&
			needsToggle && needsToggle.getAttribute("aria-expanded") === "true");
	})()`)

	taskRow := fmt.Sprintf(`#tasks details[data-key="task:%s:%d"]`, dataApp, taskID)
	taskUnitCard := fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, taskUnitID)
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`, pageJS(taskRow+" > summary > .task-units-link"))) {
		t.Fatal("page: cannot focus task View units link")
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("page: Enter on View units failed: %v", err)
	}
	pageWait(t, ctx, 10*time.Second, "task View units anchor", fmt.Sprintf(`(() => {
		const row = document.querySelector(%s);
		const card = document.querySelector(%s);
		const toggle = card ? card.querySelector(".unit-toggle") : null;
		return Boolean(row && !row.open && card && card.classList.contains("anchor-target") &&
			toggle && document.activeElement === toggle &&
			toggle.dataset.focusKey === "unit-toggle:unit:active:%s:%d" && window.location.hash === "");
	})()`, pageJS(taskRow), pageJS(taskUnitCard), dataApp, taskUnitID))
	if got := len(requests.snapshot()); got != requestCount {
		t.Errorf("page: task View units made %d extra requests", got-requestCount)
	}

	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const toggle = document.querySelector(%s);
		if (!toggle) return false;
		toggle.click();
		const card = document.querySelector(%s);
		const details = card ? card.querySelector(".unit-card-details") : null;
		return Boolean(details && !details.hidden);
	})()`, pageJS(taskUnitCard+" .unit-toggle"), pageJS(taskUnitCard))) {
		t.Fatal("page: task unit card did not expand")
	}
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`, pageJS(taskUnitCard+" .task-view-link"))) {
		t.Fatal("page: cannot focus View task link")
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("page: Enter on View task failed: %v", err)
	}
	pageWait(t, ctx, 10*time.Second, "unit View task anchor", fmt.Sprintf(`(() => {
		const row = document.querySelector(%s);
		const summary = row ? row.querySelector(":scope > summary") : null;
		const card = document.querySelector(%s);
		const toggle = card ? card.querySelector(".unit-toggle") : null;
		const details = card ? card.querySelector(".unit-card-details") : null;
		return Boolean(row && row.open && row.classList.contains("anchor-target") &&
			summary && document.activeElement === summary &&
			summary.dataset.focusKey === "task:%s:%d" &&
			card && !card.classList.contains("anchor-target") && toggle &&
			toggle.getAttribute("aria-expanded") === "true" && details && !details.hidden &&
			window.location.hash === "");
	})()`, pageJS(taskRow), pageJS(taskUnitCard), dataApp, taskID))
	if got := len(requests.snapshot()); got != requestCount {
		t.Errorf("page: unit View task made %d extra requests", got-requestCount)
	}

	badge := pageEval[struct {
		Href      string `json:"href"`
		Text      string `json:"text"`
		Target    string `json:"target"`
		Rel       string `json:"rel"`
		AriaLabel string `json:"ariaLabel"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const badge = document.querySelector(%s);
		if (!badge) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: badge.getAttribute("href") || "",
			text: (badge.textContent || "").trim(),
			target: badge.getAttribute("target") || "",
			rel: badge.getAttribute("rel") || "",
			ariaLabel: badge.getAttribute("aria-label") || "",
		};
	})()`, pageJS(taskUnitCard+" .task-badge")))
	if badge.Href != "https://github.com/example/app/issues/101" || badge.Text != "task #101" ||
		badge.AriaLabel != "task example/app#101" || badge.Target != "_blank" || !strings.Contains(badge.Rel, "noopener") {
		t.Errorf("page: task badge = %+v, want deduped task #101 with full label and GitHub link", badge)
	}

	if got := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		return link ? (link.textContent || "") : "";
	})()`, pageJS(taskRow+" > summary .task-title-wrap > a.issue-link"))); got != "#101" {
		t.Errorf("page: task issue prefix = %q, want #101", got)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		return link ? (link.getAttribute("aria-label") || "") : "";
	})()`, pageJS(taskRow+" > summary .task-title-wrap > a.issue-link"))); got != "example/app#101" {
		t.Errorf("page: task issue aria-label = %q, want example/app#101", got)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		return link ? (link.textContent || "") : "";
	})()`, pageJS(taskUnitCard+" .unit-title a.issue-link"))); got != "#102" {
		t.Errorf("page: task unit issue prefix = %q, want #102", got)
	}
	if got := pageEval[string](t, ctx, `(() => {
		const node = document.querySelector("#decisions details .item-issue");
		return node ? (node.textContent || "") : "";
	})()`); got != "#102" {
		t.Errorf("page: decision item issue prefix = %q, want #102", got)
	}
	if got := pageEval[string](t, ctx, `(() => {
		const node = document.querySelector("#decisions details .item-issue");
		return node ? (node.getAttribute("title") || "") : "";
	})()`); got != "example/app#102" {
		t.Errorf("page: decision item issue title = %q, want example/app#102", got)
	}
	if got := pageEval[int](t, ctx, `document.querySelectorAll("main > section .project").length`); got != 0 {
		t.Errorf("page: single-project project badges = %d, want 0", got)
	}
	if got := pageEval[int](t, ctx, `document.querySelectorAll(".wait > .project").length`); got != 0 {
		t.Errorf("page: single-project wait project labels = %d, want 0", got)
	}
	rootCard := fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, rootUnitID)
	pageWait(t, ctx, 10*time.Second, "cross-project wait target", fmt.Sprintf(`(() => {
		const wait = document.querySelector(%s);
		return Boolean(wait && (wait.textContent || "").includes("example/web#201") &&
			(wait.textContent || "").includes("Web overview unit"));
	})()`, pageJS(rootCard+" .unit-card-details .waits .wait")))
	returnedCard := fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, returnedUnitID)
	if got := pageEval[struct {
		Text      string `json:"text"`
		AriaLabel string `json:"ariaLabel"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		return link ? { text: (link.textContent || ""), ariaLabel: link.getAttribute("aria-label") || "" } : { text: "", ariaLabel: "" };
	})()`, pageJS(returnedCard+" .unit-title a.issue-link"))); got.Text != "#104" || got.AriaLabel != "example/app#104" {
		t.Errorf("page: returned unit issue link = %+v, want #104 with full label", got)
	}
	if got := len(requests.snapshot()); got != requestCount {
		t.Errorf("page: single-project interactions made %d extra requests", got-requestCount)
	}

	pageNavigate(t, ctx, h.URL()+"/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWait(t, ctx, 10*time.Second, "all-project overview items", `document.querySelectorAll("#overview .overview-item").length === 10`)
	allOverview := pageReadOverview(t, ctx)
	if allOverview.Hidden || allOverview.Display == "none" {
		t.Fatalf("page: overview is hidden in all-project view: %+v", allOverview)
	}
	pageAssertOverviewItems(t, allOverview, allExpectations)
	if got := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const summary = document.querySelector(%s);
		const project = summary ? summary.querySelector(":scope > .project") : null;
		return project ? (project.textContent || "") : "";
	})()`, pageJS(taskRow+" > summary"))); got != dataApp {
		t.Errorf("page: all-project task project label = %q, want %q", got, dataApp)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		return link ? (link.textContent || "") : "";
	})()`, pageJS(taskRow+" > summary .task-title-wrap > a.issue-link"))); got != "example/app#101" {
		t.Errorf("page: all-project task issue prefix = %q, want example/app#101", got)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		return link ? (link.textContent || "") : "";
	})()`, pageJS(fmt.Sprintf(`#units article.unit-card[data-id="%d"] .unit-title a.issue-link`, webUnitID)))); got != "example/web#201" {
		t.Errorf("page: all-project web unit issue prefix = %q, want example/web#201", got)
	}
	if got := pageEval[int](t, ctx, `document.querySelectorAll("#sessions .sessions-flagged article.session-card").length`); got != 1 {
		t.Errorf("page: all-project flagged sessions = %d, want 1", got)
	}
	if got := pageEval[string](t, ctx, `(() => {
		const summary = document.querySelector('#sessions details[data-key="sessions-healthy"] > summary');
		const details = summary ? summary.closest("details") : null;
		return summary && details && !details.open ? (summary.textContent || "") : "";
	})()`); got != "Healthy sessions (4)" {
		t.Errorf("page: all-project healthy summary = %q, want Healthy sessions (4)", got)
	}
	if got := pageEval[int](t, ctx, `document.querySelectorAll(".wait > .project").length`); got == 0 {
		t.Error("page: all-project wait lines should keep project labels")
	}
}
