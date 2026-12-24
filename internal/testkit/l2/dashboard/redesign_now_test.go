package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

type redesignNowPageProbe struct {
	Title           string   `json:"title"`
	HTMLang         string   `json:"htmlLang"`
	NowCurrent      string   `json:"nowCurrent"`
	NowLabel        string   `json:"nowLabel"`
	BadgeText       string   `json:"badgeText"`
	BadgeLabel      string   `json:"badgeLabel"`
	BadgeTone       string   `json:"badgeTone"`
	BlockKeys       []string `json:"blockKeys"`
	AttentionKeys   []string `json:"attentionKeys"`
	AttentionLabels []string `json:"attentionLabels"`
	AttentionTones  []string `json:"attentionTones"`
	FlowCounts      []string `json:"flowCounts"`
	ConsoleErrors   []string `json:"consoleErrors"`
	CSPViolations   int      `json:"cspViolations"`
	CSPViolation    string   `json:"cspViolation"`
}

type redesignNowStateProbe struct {
	UnitOpen      bool    `json:"unitOpen"`
	NeedOpen      bool    `json:"needOpen"`
	NeedFolded    int     `json:"needFolded"`
	NeedPager     bool    `json:"needPager"`
	SessionOpen   bool    `json:"sessionOpen"`
	LaterOpen     bool    `json:"laterOpen"`
	FocusKey      string  `json:"focusKey"`
	FocusTag      string  `json:"focusTag"`
	Title         string  `json:"title"`
	TrainsText    string  `json:"trainsText"`
	EngineerMeta  string  `json:"engineerMeta"`
	QuietMeta     string  `json:"quietMeta"`
	NeedsHeading  string  `json:"needsHeading"`
	NowLabel      string  `json:"nowLabel"`
	SelectedLang  string  `json:"selectedLang"`
	StatusState   string  `json:"statusState"`
	StatusText    string  `json:"statusText"`
	ActivityCount int     `json:"activityCount"`
	FreshCount    int     `json:"freshCount"`
	DividerCount  int     `json:"dividerCount"`
	ScrollY       float64 `json:"scrollY"`
}

func redesignNowFocusClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
  const node = document.querySelector(%s);
  if (!node) return false;
  node.focus();
  node.click();
  return true;
})()`, pageJS(selector))
	if !pageEval[bool](t, ctx, expr) {
		t.Fatalf("redesign now: cannot focus and click %s", selector)
	}
	pageNextFrames(t, ctx)
}

func redesignNowOpenDetails(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
  const details = document.querySelector(%s);
  if (!details) return false;
  details.open = true;
  details.dispatchEvent(new Event("toggle"));
  return details.open;
})()`, pageJS(selector))
	if !pageEval[bool](t, ctx, expr) {
		t.Fatalf("redesign now: cannot open details %s", selector)
	}
	pageNextFrames(t, ctx)
}

func redesignNowWaitDashboard(t *testing.T, ctx context.Context, requests *pageRequestLog, before int) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := browser.WaitFor(waitCtx, func(context.Context) (bool, error) {
		for _, entry := range requests.snapshot()[before:] {
			parsed, err := url.Parse(entry.URL)
			if err == nil && entry.Method == http.MethodGet && parsed.Path == "/api/v1/dashboard" {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		t.Fatalf("redesign now: waiting for dashboard refresh: %v", err)
	}
}

type redesignNowSessionNotify struct {
	LastQueriedAt *time.Time `json:"last_queried_at"`
	Wake          *string    `json:"wake"`
}

// redesignNowServiceSessions returns the last query time and wake value the
// real dashboard response gives each session, by session name.
func redesignNowServiceSessions(t *testing.T, h *testkit.Harness) map[string]redesignNowSessionNotify {
	t.Helper()
	status, _, body := pageHTTPGet(t, h.URL()+"/api/v1/dashboard")
	if status != http.StatusOK {
		t.Fatalf("redesign now: GET /api/v1/dashboard status = %d, want 200", status)
	}
	var response struct {
		Sessions []struct {
			Name string `json:"name"`
			redesignNowSessionNotify
		} `json:"sessions"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("redesign now: decoding /api/v1/dashboard: %v", err)
	}
	sessions := make(map[string]redesignNowSessionNotify, len(response.Sessions))
	for _, session := range response.Sessions {
		sessions[session.Name] = session.redesignNowSessionNotify
	}
	return sessions
}

// TestRedesignNowPage verifies the real host's /redesign/ Now view with
// FakeSession ledger, session and notify fixtures under the baseline
// observe-disabled harness, manual timers, and request/console/CSP checks.
func TestRedesignNowPage(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	h := testkit.NewHarness(t,
		testkit.WithClockStart(base),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 24 * time.Hour
			c.Reconcile.Interval = 24 * time.Hour
		}),
	)
	h.Start()
	if h.Config().TrainEnabled || h.Config().Observe.Enabled {
		t.Fatalf("redesign now: baseline harness train=%v observe=%v, want both disabled",
			h.Config().TrainEnabled, h.Config().Observe.Enabled)
	}
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	architect := h.Session(dataApp, "architect-now")
	engineer := h.Session(dataApp, "engineer-now")
	_ = h.Session(dataApp, "quiet-now")
	h.Settle()

	taskID := dataCreateItem(t, architect, map[string]any{
		"kind": "task", "title": "Now seeded task", "issue": 1,
	})
	taskRef := strconv.FormatInt(taskID, 10)
	taskActiveID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Task active unit", "parent": taskRef, "issue": 2,
	})
	dataRecord(t, architect, "dispatched", []int64{taskActiveID}, map[string]any{"assignee": "engineer-now"})
	dataRecord(t, engineer, "started", []int64{taskActiveID}, nil)
	activeRef := strconv.FormatInt(taskActiveID, 10)
	taskDoneID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Task done unit", "parent": taskRef, "issue": 3,
	})
	dataRecord(t, architect, "completed", []int64{taskDoneID}, map[string]any{"note": "finished for Now"})
	taskBlockedID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Task blocked unit", "parent": taskRef, "issue": 4,
		"depends_on": []map[string]any{{
			"on": activeRef, "until": "landed", "blocks": "start",
			"reason": "needs the active task unit",
		}},
	})
	dataRecord(t, architect, "dispatched", []int64{taskBlockedID}, map[string]any{"assignee": "engineer-now"})
	blockedRef := strconv.FormatInt(taskBlockedID, 10)

	readyID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Root ready unit", "issue": 5,
	})
	dataRecord(t, architect, "dispatched", []int64{readyID}, map[string]any{"assignee": "engineer-now"})
	laterID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Root later unit", "issue": 6,
		"depends_on": []map[string]any{{
			"on": blockedRef, "until": "landed", "blocks": "start",
			"reason": "needs the blocked task unit",
		}},
	})
	dataRecord(t, architect, "dispatched", []int64{laterID}, map[string]any{"assignee": "engineer-now"})
	returnedID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Returned root unit", "issue": 7,
	})
	dataRecord(t, architect, "dispatched", []int64{returnedID}, map[string]any{"assignee": "engineer-now"})
	dataRecord(t, engineer, "started", []int64{returnedID}, nil)
	dataRecord(t, engineer, "returned", []int64{returnedID}, map[string]any{"note": "needs rework for Now"})
	pendingUnitID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Decision waiting unit", "issue": 8,
	})
	dataRecord(t, architect, "dispatched", []int64{pendingUnitID}, map[string]any{"assignee": "engineer-now"})
	pendingUnitRef := strconv.FormatInt(pendingUnitID, 10)

	waitsStart(t, h, engineer, map[string]any{
		"item": pendingUnitRef, "kind": "load", "reason": "Now seeded load wait",
	})
	waitsStart(t, h, engineer, map[string]any{
		"kind": "answer", "waited_session": "architect-now", "reason": "Now seeded answer wait",
	})
	dataAdvance(t, h, 10*time.Second)

	firstPending := dataRaise(t, architect, map[string]any{
		"item":           pendingUnitRef,
		"kind":           "decision",
		"question":       "Which deployment window should Now use?",
		"context":        "Raw context for the Now fixture",
		"options":        []string{"Today", "Tomorrow"},
		"recommendation": "Today",
	})
	for i := 1; i < 14; i++ {
		kind := "decision"
		if i == 1 {
			kind = "blocker"
		}
		dataRaise(t, architect, map[string]any{
			"kind":     kind,
			"question": fmt.Sprintf("Pending Now item %02d", i),
			"context":  fmt.Sprintf("Raw context %02d", i),
		})
		dataAdvance(t, h, time.Second)
	}
	if firstPending == 0 {
		t.Fatal("redesign now: first pending ID is zero")
	}
	lastSeenAt := h.Clock().Now()
	dataAdvance(t, h, time.Second)
	userDecisionID := dataDecide(t, architect, map[string]any{
		"item": activeRef, "source": "user", "question": "Which Now user decision?", "choice": "Keep",
	})
	if userDecisionID == 0 {
		t.Fatal("redesign now: user decision ID is zero")
	}
	dataAdvance(t, h, time.Second)
	agentDecisionID := dataDecide(t, architect, map[string]any{
		"item": activeRef, "question": "Which Now agent decision?",
		"options": []string{"A", "B"}, "choice": "A", "reason": "agent fixture",
		"undo": "Undo agent fixture",
	})
	if agentDecisionID == 0 {
		t.Fatal("redesign now: agent decision ID is zero")
	}
	freshAnomalyAt := h.Clock().Now()
	waitsInsertAnomaly(t, h, dataApp, "wait-load-idle", base.Add(-2*time.Hour))
	waitsInsertAnomaly(t, h, dataApp, "wait-overdue", freshAnomalyAt)
	engineer.Notifications(0)
	architect.Notifications(0)
	h.Settle()

	api := dataGetDashboard(t, h.URL(), "")
	if len(api.Waiting) != 14 || len(api.Active.Tasks) != 1 || len(api.Active.Units) != 4 ||
		len(api.Sessions) != 3 || len(api.Anomalies) != 2 {
		t.Fatalf("redesign now: API fixture waiting/tasks/root units/sessions/anomalies = %d/%d/%d/%d/%d, want 14/1/4/3/2",
			len(api.Waiting), len(api.Active.Tasks), len(api.Active.Units), len(api.Sessions), len(api.Anomalies))
	}
	if got := api.Waiting[0].ID; got != firstPending {
		t.Errorf("redesign now: oldest pending ID = %d, want %d", got, firstPending)
	}

	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("redesign now: setting viewport: %v", err)
	}
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	initScript := fmt.Sprintf(`(() => {
  try {
    window.localStorage.setItem("devflow.dashboard.last-seen", %s);
  } catch (_) {}
  window.__redesignConsoleErrors = [];
  const originalError = console.error.bind(console);
  console.error = (...args) => {
    window.__redesignConsoleErrors.push(args.map((arg) => {
      if (typeof arg === "string") return arg;
      if (arg && typeof arg.message === "string") return arg.message;
      try { return JSON.stringify(arg); } catch (_) { return String(arg); }
    }).join(" "));
    originalError(...args);
  };
  window.__redesignCSPViolations = 0;
  window.__redesignCSPViolationText = "";
  document.addEventListener("securitypolicyviolation", (event) => {
    window.__redesignCSPViolations += 1;
    window.__redesignCSPViolationText =
      String(event.violatedDirective || "") + " " + String(event.blockedURI || "");
  });
})();`, pageJS(strconv.FormatInt(lastSeenAt.UnixMilli(), 10)))
	pageInstallScriptOnNewDocument(t, ctx, initScript)
	requests := pageListenRequests(t, ctx)
	pageNavigate(t, ctx, h.URL()+"/redesign/")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageWait(t, ctx, 10*time.Second, "Now blocks and unavailable trains", `(() => {
  const content = document.getElementById("content");
  if (!content || content.querySelectorAll("[data-block-key]").length !== 10) return false;
  const trains = document.getElementById("trains");
  return Boolean(trains && (trains.textContent || "").includes("Trains data unavailable."));
})()`)

	probe := pageEval[redesignNowPageProbe](t, ctx, `(() => {
  const now = document.querySelector('[data-view="now"]');
  const badge = now ? now.querySelector(".badge") : null;
  const content = document.getElementById("content");
  const attention = Array.from(document.querySelectorAll(".banner .chip[data-key]"));
  return {
    title: document.title,
    htmlLang: document.documentElement.lang,
    nowCurrent: now ? (now.getAttribute("aria-current") || "") : "",
    nowLabel: now ? (now.firstChild ? now.firstChild.textContent : "") : "",
    badgeText: badge ? (badge.textContent || "") : "",
    badgeLabel: badge ? (badge.getAttribute("aria-label") || "") : "",
    badgeTone: badge ? (badge.getAttribute("data-tone") || "") : "",
    blockKeys: Array.from(content.querySelectorAll("[data-block-key]"))
      .map((node) => node.getAttribute("data-block-key") || ""),
    attentionKeys: attention.map((node) => node.getAttribute("data-key") || ""),
    attentionLabels: attention.map((node) => (node.textContent || "").trim()),
    attentionTones: attention.map((node) => node.getAttribute("data-tone") || ""),
    flowCounts: Array.from(document.querySelectorAll(".flow .flow-cell .flow-count"))
      .map((node) => (node.textContent || "").trim()),
    consoleErrors: window.__redesignConsoleErrors || [],
    cspViolations: Number(window.__redesignCSPViolations || 0),
    cspViolation: String(window.__redesignCSPViolationText || ""),
  };
})()`)
	if probe.Title != "(14) devflow Dashboard" {
		t.Errorf("redesign now: title = %q, want %q", probe.Title, "(14) devflow Dashboard")
	}
	if probe.HTMLang != "en" || probe.NowCurrent != "page" || probe.NowLabel != "Now" {
		t.Errorf("redesign now: header now current/lang/label = %q/%q/%q, want page/en/Now",
			probe.NowCurrent, probe.HTMLang, probe.NowLabel)
	}
	if probe.BadgeText != "3" || probe.BadgeLabel != "3 attention items" || probe.BadgeTone != "critical" {
		t.Errorf("redesign now: badge = %q / %q / %q, want 3 / 3 attention items / critical",
			probe.BadgeText, probe.BadgeLabel, probe.BadgeTone)
	}
	if got, want := strings.Join(probe.BlockKeys, "|"),
		"banner|needs|flow|flight|tasks|queue|sessions|trains|anomalies|activity"; got != want {
		t.Errorf("redesign now: block keys = %q, want %q", got, want)
	}
	if got, want := strings.Join(probe.AttentionKeys, "|"), "attention:needs|attention:returned|attention:unassigned"; got != want {
		t.Errorf("redesign now: attention keys = %q, want %q", got, want)
	}
	if got, want := strings.Join(probe.AttentionLabels, "|"),
		"14 decisions need you|1 unit returned|2 anomalies unassigned"; got != want {
		t.Errorf("redesign now: attention labels = %q, want %q", got, want)
	}
	if got, want := strings.Join(probe.AttentionTones, "|"), "critical|warn|warn"; got != want {
		t.Errorf("redesign now: attention tones = %q, want %q", got, want)
	}
	if got, want := strings.Join(probe.FlowCounts, "|"), "4|2|0|0|0"; got != want {
		t.Errorf("redesign now: flow counts = %q, want %q", got, want)
	}

	needs := pageEval[struct {
		Count      string   `json:"count"`
		Full       int      `json:"full"`
		Questions  []string `json:"questions"`
		Context    string   `json:"context"`
		Options    []string `json:"options"`
		Recommend  string   `json:"recommendation"`
		Folded     int      `json:"folded"`
		PagerText  string   `json:"pagerText"`
		FirstTitle string   `json:"firstTitle"`
	}](t, ctx, `(() => {
  const panel = document.getElementById("needs");
  const full = Array.from(panel.querySelectorAll("article.need"));
  const pager = panel.querySelector(".pager-more");
  return {
    count: (panel.querySelector(".panel-head .count") || {}).textContent || "",
    full: full.length,
    questions: full.map((node) => ((node.querySelector(".need-question") || {}).textContent || "")),
    context: ((full[0] && full[0].querySelector(".need-context")) || {}).textContent || "",
    options: full[0] ? Array.from(full[0].querySelectorAll(".need-fields ol li")).map((node) => node.textContent || "") : [],
    recommendation: ((full[0] && full[0].querySelector(".need-recommend dd")) || {}).textContent || "",
    folded: panel.querySelectorAll(".pager details.disclosure").length,
    pagerText: pager ? (pager.textContent || "") : "",
    firstTitle: ((panel.querySelector("article.need .need-question") || {}).textContent) || "",
  };
})()`)
	if needs.Count != "14" || needs.Full != 3 || needs.Folded != 10 {
		t.Errorf("redesign now: needs count/full/folded = %q/%d/%d, want 14/3/10", needs.Count, needs.Full, needs.Folded)
	}
	if needs.Questions[0] != "Which deployment window should Now use?" || needs.FirstTitle != "Which deployment window should Now use?" {
		t.Errorf("redesign now: first need question = %q / %q", needs.Questions[0], needs.FirstTitle)
	}
	if !strings.Contains(needs.Context, "Raw context for the Now fixture") ||
		!strings.Contains(needs.Recommend, "Today") ||
		strings.Join(needs.Options, "|") != "Today|Tomorrow" {
		t.Errorf("redesign now: rich need fields context/options/recommendation = %q / %v / %q",
			needs.Context, needs.Options, needs.Recommend)
	}
	if !strings.Contains(needs.PagerText, "Show 1 more") || !strings.Contains(needs.PagerText, "1 not shown") {
		t.Errorf("redesign now: needs pager text = %q, want Show 1 more and 1 not shown", needs.PagerText)
	}

	left := pageEval[struct {
		FlightRows   []string `json:"flightRows"`
		FlightTitles []string `json:"flightTitles"`
		TaskTitles   []string `json:"taskTitles"`
		TaskOwner    string   `json:"taskOwner"`
		TaskFoot     string   `json:"taskFoot"`
		TaskSteps    string   `json:"taskSteps"`
		RootRow      string   `json:"rootRow"`
		QueueCount   string   `json:"queueCount"`
		ReadyCount   string   `json:"readyCount"`
		NextCount    string   `json:"nextCount"`
		LaterClosed  bool     `json:"laterClosed"`
		LaterSummary string   `json:"laterSummary"`
	}](t, ctx, `(() => {
  const flight = document.getElementById("flight");
  const flightRows = Array.from(flight.querySelectorAll(".urow[data-mode='flight']"));
  const tasks = document.getElementById("tasks");
  const taskRows = Array.from(tasks.querySelectorAll("article.task"));
  const taskRow = tasks.querySelector("article.task[data-render-key='task:example/app:`+strconv.FormatInt(taskID, 10)+`']");
  const rootRow = tasks.querySelector("article.task.task-root");
  const queue = document.getElementById("queue");
  const ready = queue.querySelector("h3.group-title");
  const titles = Array.from(queue.querySelectorAll("h3.group-title"));
  const later = queue.querySelector("details.disclosure");
  return {
    flightRows: flightRows.map((node) => node.getAttribute("data-unit") || ""),
    flightTitles: flightRows.map((node) => ((node.querySelector(".urow-text") || {}).textContent || "")),
    taskTitles: taskRows.map((node) => ((node.querySelector(".task-title") || {}).textContent || "")),
    taskOwner: ((taskRow && taskRow.querySelector(".task-owner")) || {}).textContent || "",
    taskFoot: ((taskRow && taskRow.querySelector(".task-foot")) || {}).textContent || "",
    taskSteps: ((taskRow && taskRow.querySelector(".task-steps")) || {}).textContent || "",
    rootRow: rootRow ? (rootRow.textContent || "") : "",
    queueCount: ((queue.querySelector(".panel-head .count")) || {}).textContent || "",
    readyCount: titles.length > 0 ? (titles[0].textContent || "") : "",
    nextCount: titles.length > 1 ? (titles[1].textContent || "") : "",
    laterClosed: Boolean(later && !later.open),
    laterSummary: later ? (later.querySelector("summary").textContent || "") : "",
  };
})()`)
	wantFlight := []string{fmt.Sprintf("%s:%d", dataApp, returnedID), fmt.Sprintf("%s:%d", dataApp, taskActiveID)}
	if strings.Join(left.FlightRows, "|") != strings.Join(wantFlight, "|") {
		t.Errorf("redesign now: flight rows = %v, want %v", left.FlightRows, wantFlight)
	}
	if len(left.FlightTitles) != 2 || left.FlightTitles[0] != "Returned root unit" || left.FlightTitles[1] != "Task active unit" {
		t.Errorf("redesign now: flight titles = %v", left.FlightTitles)
	}
	if len(left.TaskTitles) != 2 || left.TaskTitles[0] != "Now seeded task" || left.TaskTitles[1] != "Units without a task" {
		t.Errorf("redesign now: task row titles = %v", left.TaskTitles)
	}
	if !strings.Contains(left.TaskOwner, "architect-now") || strings.Contains(left.TaskFoot, "blocked") ||
		!strings.Contains(left.TaskFoot, "1 dependency step to go") ||
		!strings.Contains(left.TaskSteps, "1 dependency step to go") {
		t.Errorf("redesign now: task owner/foot/steps = %q / %q / %q, want no blocked count",
			left.TaskOwner, left.TaskFoot, left.TaskSteps)
	}
	if !strings.Contains(left.RootRow, "Units without a task") || !strings.Contains(left.RootRow, "4 open") {
		t.Errorf("redesign now: root task row = %q", left.RootRow)
	}
	if left.QueueCount != "4" || !strings.Contains(left.ReadyCount, "Ready to start") ||
		!strings.Contains(left.ReadyCount, "1") || !strings.Contains(left.NextCount, "Next") ||
		!strings.Contains(left.NextCount, "2") {
		t.Errorf("redesign now: queue count/ready/next = %q / %q / %q",
			left.QueueCount, left.ReadyCount, left.NextCount)
	}
	if !left.LaterClosed || !strings.Contains(left.LaterSummary, "Later") || !strings.Contains(left.LaterSummary, "1") {
		t.Errorf("redesign now: later disclosure closed=%v summary=%q", left.LaterClosed, left.LaterSummary)
	}

	taskToggleSelector := fmt.Sprintf(`#tasks article.task[data-render-key=%s] .row-toggle`,
		pageJS(fmt.Sprintf("task:%s:%d", dataApp, taskID)))
	redesignNowFocusClick(t, ctx, taskToggleSelector)
	taskBlockedRowSelector := fmt.Sprintf(`#tasks .urow[data-unit=%s]`,
		pageJS(fmt.Sprintf("%s:%d", dataApp, taskBlockedID)))
	taskBlocked := pageEval[struct {
		Present     bool     `json:"present"`
		Title       string   `json:"title"`
		Status      string   `json:"status"`
		Waits       []string `json:"waits"`
		ChipHref    string   `json:"chipHref"`
		Explanation bool     `json:"explanation"`
		RefTitle    string   `json:"refTitle"`
		RefHref     string   `json:"refHref"`
	}](t, ctx, fmt.Sprintf(`(() => {
  const row = document.querySelector(%s);
  if (!row) return { present: false };
  const ref = row.querySelector(".urow-ref a.ref, .urow-ref span.ref");
  const chip = row.querySelector(".urow-time .waits-for .dep a.ref");
  return {
    present: true,
    title: (row.querySelector(".urow-text") || {}).textContent || "",
    status: ((row.querySelector(".urow-status .pill")) || {}).textContent || "",
    waits: Array.from(row.querySelectorAll(".urow-time .waits-for > *")).map((node) => node.textContent),
    chipHref: chip ? chip.getAttribute("href") || "" : "",
    explanation: Boolean(row.querySelector(".urow-blocked")) || row.textContent.includes("to land"),
    refTitle: ref ? ref.getAttribute("title") || "" : "",
    refHref: ref ? ref.getAttribute("href") || "" : "",
  };
})()`, pageJS(taskBlockedRowSelector)))
	if !taskBlocked.Present || taskBlocked.Title != "Task blocked unit" ||
		taskBlocked.Status != "Dispatched" ||
		strings.Join(taskBlocked.Waits, "|") != "after|app#2" ||
		taskBlocked.ChipHref != fmt.Sprintf("https://github.com/example/app/issues/%d", taskActiveID) ||
		taskBlocked.Explanation ||
		taskBlocked.RefTitle != "example/app#4 Task blocked unit" ||
		taskBlocked.RefHref != "https://github.com/example/app/issues/4" {
		t.Errorf("redesign now: blocked task unit row = %+v, want title/status/after and dependency chip without the explanation/ref", taskBlocked)
	}

	blockedQueueRowSelector := fmt.Sprintf(`#queue .urow[data-unit=%s]`,
		pageJS(fmt.Sprintf("%s:%d", dataApp, taskBlockedID)))
	blockedQueueToggle := blockedQueueRowSelector + " .row-toggle"
	redesignNowFocusClick(t, ctx, blockedQueueToggle)
	blockedDetail := pageEval[struct {
		Present     bool   `json:"present"`
		Hidden      bool   `json:"hidden"`
		BlockedText string `json:"blockedText"`
		LinkText    string `json:"linkText"`
		RepoText    string `json:"repoText"`
		LinkTitle   string `json:"linkTitle"`
		LinkAria    string `json:"linkAria"`
		LinkHref    string `json:"linkHref"`
		TitleText   string `json:"titleText"`
		StatusText  string `json:"statusText"`
	}](t, ctx, fmt.Sprintf(`(() => {
  const row = document.querySelector(%s);
  if (!row) return { present: false };
  const detail = row.querySelector(".urow-detail");
  if (!detail) return { present: false };
  const blocked = Array.from(detail.querySelectorAll(".detail-row"))
    .find((node) => node.textContent.startsWith("Blocked by"));
  if (!blocked) return { present: false, hidden: detail.hidden };
  const link = blocked.querySelector("a.ref");
  return {
    present: true,
    hidden: detail.hidden,
    blockedText: blocked.textContent || "",
    linkText: link ? (link.textContent || "") : "",
    repoText: link && link.querySelector(".ref-repo") ? link.querySelector(".ref-repo").textContent || "" : "",
    linkTitle: link ? link.getAttribute("title") || "" : "",
    linkAria: link ? link.getAttribute("aria-label") || "" : "",
    linkHref: link ? link.getAttribute("href") || "" : "",
    titleText: blocked.textContent || "",
    statusText: (blocked.querySelector(".pill") || {}).textContent || "",
  };
})()`, pageJS(blockedQueueRowSelector)))
	if !blockedDetail.Present || blockedDetail.Hidden ||
		blockedDetail.LinkText != "app#2" || blockedDetail.RepoText != "app" ||
		blockedDetail.LinkTitle != "example/app#2 Task active unit" ||
		blockedDetail.LinkAria != "example/app#2 Task active unit" ||
		blockedDetail.LinkHref != fmt.Sprintf("https://github.com/example/app/issues/%d", taskActiveID) ||
		!strings.Contains(blockedDetail.TitleText, "Task active unit") ||
		!strings.Contains(blockedDetail.BlockedText, fmt.Sprintf("In progress · waiting for Unit %d to land", taskActiveID)) ||
		blockedDetail.StatusText != "In progress" {
		t.Errorf("redesign now: blocked dependency detail = %+v", blockedDetail)
	}

	right := pageEval[struct {
		SessionsCount string   `json:"sessionsCount"`
		Flagged       string   `json:"flagged"`
		Sessions      []string `json:"sessions"`
		EngineerMeta  string   `json:"engineerMeta"`
		QuietMeta     string   `json:"quietMeta"`
		EngineerLoad  string   `json:"engineerLoad"`
		EngineerFlags string   `json:"engineerFlags"`
		EngineerWaits string   `json:"engineerWaits"`
		TrainText     string   `json:"trainText"`
		AnomalyCount  string   `json:"anomalyCount"`
		AnomalyGroups int      `json:"anomalyGroups"`
		AnomalyKinds  []string `json:"anomalyKinds"`
		AnomalyWeek   string   `json:"anomalyWeek"`
		ActivityCount int      `json:"activityCount"`
		FreshCount    int      `json:"freshCount"`
		DividerCount  int      `json:"dividerCount"`
		StatusState   string   `json:"statusState"`
		StatusText    string   `json:"statusText"`
	}](t, ctx, `(() => {
  const sessions = document.getElementById("sessions");
  const cards = Array.from(sessions.querySelectorAll("article.session"));
  const engineer = sessions.querySelector("article.session[data-render-key='session:engineer-now']");
  const quiet = sessions.querySelector("article.session[data-render-key='session:quiet-now']");
  const trains = document.getElementById("trains");
  const anomalies = document.getElementById("anomalies-now");
  const activity = document.getElementById("activity");
  const status = document.getElementById("status");
  return {
    sessionsCount: ((sessions.querySelector(".panel-head .count")) || {}).textContent || "",
    flagged: ((sessions.querySelector(".panel-aside .tag")) || {}).textContent || "",
    sessions: cards.map((node) => ((node.querySelector(".session-name") || {}).textContent || "")),
    engineerMeta: ((engineer && engineer.querySelector(".session-meta")) || {}).textContent || "",
    quietMeta: ((quiet && quiet.querySelector(".session-meta")) || {}).textContent || "",
    engineerLoad: ((engineer && engineer.querySelector(".session-load")) || {}).textContent || "",
    engineerFlags: ((engineer && engineer.querySelector(".session-flags")) || {}).textContent || "",
    engineerWaits: ((engineer && engineer.querySelector(".session-waits")) || {}).textContent || "",
    trainText: trains ? (trains.textContent || "") : "",
    anomalyCount: ((anomalies.querySelector(".panel-head .count")) || {}).textContent || "",
    anomalyGroups: anomalies.querySelectorAll(".anomaly-groups li").length,
    anomalyKinds: Array.from(anomalies.querySelectorAll(".anomaly-kind")).map((node) => node.textContent || ""),
    anomalyWeek: ((anomalies.querySelector(".anomaly-week")) || {}).textContent || "",
    activityCount: activity.querySelectorAll(".activity").length,
    freshCount: activity.querySelectorAll(".activity[data-fresh='true']").length,
    dividerCount: activity.querySelectorAll(".activity-divider").length,
    statusState: status ? (status.getAttribute("data-state") || "") : "",
    statusText: status ? (status.textContent || "") : "",
  };
})()`)
	if right.SessionsCount != "3" || right.Flagged != "2 flagged" {
		t.Errorf("redesign now: sessions count/flagged = %q / %q, want 3 / 2 flagged",
			right.SessionsCount, right.Flagged)
	}
	if strings.Join(right.Sessions, "|") != "architect-now|engineer-now|quiet-now" {
		t.Errorf("redesign now: session order = %v, want architect-now|engineer-now|quiet-now", right.Sessions)
	}
	if !strings.Contains(right.EngineerLoad, "assignee of 6") ||
		!strings.Contains(right.EngineerFlags, "1 open wait") ||
		!strings.Contains(right.EngineerFlags, "1 returned or unboarded") ||
		!strings.Contains(right.EngineerWaits, "Now seeded answer wait") {
		t.Errorf("redesign now: engineer session load/flags/waits = %q / %q / %q",
			right.EngineerLoad, right.EngineerFlags, right.EngineerWaits)
	}
	service := redesignNowServiceSessions(t, h)
	engineerNotify, quietNotify := service["engineer-now"], service["quiet-now"]
	if engineerNotify.LastQueriedAt == nil || !engineerNotify.LastQueriedAt.Equal(h.Clock().Now()) ||
		engineerNotify.Wake == nil || *engineerNotify.Wake != "none" {
		t.Errorf("redesign now: service notify fields for engineer-now = %+v, want last queried now and wake none",
			engineerNotify)
	}
	if quietNotify.LastQueriedAt != nil || quietNotify.Wake == nil || *quietNotify.Wake != "none" {
		t.Errorf("redesign now: service notify fields for quiet-now = %+v, want never queried and wake none", quietNotify)
	}
	if right.EngineerMeta != "telemetry Never · Last queried: 0s ago · Wake: none" ||
		right.QuietMeta != "telemetry Never · Last queried: Never · Wake: none" {
		t.Errorf("redesign now: session meta = %q / %q, want the service's last queried and wake values",
			right.EngineerMeta, right.QuietMeta)
	}
	for _, forbidden := range []string{
		"HTTP 404", "urn:devflow", "Unexpected observe response", "Request failed",
		"Train status unavailable", "Recent landings unavailable",
	} {
		if strings.Contains(right.TrainText, forbidden) {
			t.Errorf("redesign now: unavailable trains text contains internal marker %q: %q", forbidden, right.TrainText)
		}
	}
	if !strings.Contains(right.TrainText, "Trains data unavailable.") {
		t.Errorf("redesign now: trains text = %q, want Trains data unavailable.", right.TrainText)
	}
	if right.AnomalyCount != "2" || right.AnomalyGroups != 2 ||
		strings.Join(right.AnomalyKinds, "|") != "waiting for machine load with nothing in progress|waiting longer than the time limit" {
		t.Errorf("redesign now: anomaly count/groups/kinds = %q/%d/%v",
			right.AnomalyCount, right.AnomalyGroups, right.AnomalyKinds)
	}
	if !strings.HasPrefix(right.AnomalyWeek, "Last 7 days:") {
		t.Errorf("redesign now: anomaly week summary = %q, want Last 7 days prefix", right.AnomalyWeek)
	}
	if right.ActivityCount == 0 || right.ActivityCount > 12 || right.FreshCount != 3 || right.DividerCount != 1 {
		t.Errorf("redesign now: activity count/fresh/divider = %d/%d/%d, want <=12 / 3 / 1",
			right.ActivityCount, right.FreshCount, right.DividerCount)
	}
	if right.StatusState != "ok" || right.StatusText != "Updated" {
		t.Errorf("redesign now: header status = %q/%q, want ok/Updated", right.StatusState, right.StatusText)
	}

	// Expand a unit row, a folded need, the Later group and a session, then page
	// Needs once. The open/expanded state and focus must survive refresh.
	unitSelector := fmt.Sprintf(`#flight .urow[data-unit=%s] .row-toggle`,
		pageJS(fmt.Sprintf("%s:%d", dataApp, taskActiveID)))
	redesignNowFocusClick(t, ctx, unitSelector)
	redesignNowOpenDetails(t, ctx, "#needs details.disclosure")
	redesignNowFocusClick(t, ctx, "#needs .pager-more")
	redesignNowOpenDetails(t, ctx, "#queue details.disclosure")
	sessionSelector := `article.session[data-render-key='session:engineer-now']`
	redesignNowOpenDetails(t, ctx, "#sessions "+sessionSelector+" details")
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
  const summary = document.querySelector(%s);
  if (!summary) return false;
  summary.focus();
  return document.activeElement === summary;
})()`, pageJS("#sessions "+sessionSelector+" summary"))) {
		t.Fatal("redesign now: cannot focus engineer session summary")
	}
	pageNextFrames(t, ctx)
	state := pageEval[redesignNowStateProbe](t, ctx, fmt.Sprintf(`(() => {
  const unit = document.querySelector(%s);
  const need = document.querySelector("#needs details.disclosure");
  const session = document.querySelector(%s);
  const later = document.querySelector("#queue details.disclosure");
  const active = document.activeElement;
  return {
    unitOpen: Boolean(unit && unit.getAttribute("aria-expanded") === "true"),
    needOpen: Boolean(need && need.open),
    needFolded: document.querySelectorAll("#needs .pager details.disclosure").length,
    needPager: Boolean(document.querySelector("#needs .pager-more")),
    sessionOpen: Boolean(session && session.open),
    laterOpen: Boolean(later && later.open),
    focusKey: active ? (active.getAttribute("data-focus-key") || "") : "",
    focusTag: active ? active.tagName : "",
  };
})()`, pageJS(unitSelector), pageJS("#sessions "+sessionSelector+" details")))
	if !state.UnitOpen || !state.NeedOpen || state.NeedFolded != 11 || state.NeedPager ||
		!state.SessionOpen || !state.LaterOpen {
		t.Errorf("redesign now: expanded state = %+v, want unit/need/session/later open, 11 folded, no pager", state)
	}
	if state.FocusKey != "disclosure:session:engineer-now" {
		t.Errorf("redesign now: focus key = %q, want disclosure:session:engineer-now", state.FocusKey)
	}
	scrollBefore := pageEval[float64](t, ctx, `(() => {
  window.scrollTo(0, Math.min(320, Math.max(0, document.documentElement.scrollHeight - window.innerHeight)));
  return window.scrollY;
})()`)
	if scrollBefore <= 0 {
		t.Fatal("redesign now: page did not scroll before refresh")
	}

	// Add one real pending item, then run the automatic refresh through the
	// manual browser timer. The page must show the new count while preserving
	// expanded rows, page position and focus.
	dataAdvance(t, h, time.Second)
	dataRaise(t, architect, map[string]any{
		"kind": "decision", "question": "Pending Now item 99", "context": "Raw context 99",
	})
	h.Settle()
	beforeFirstRefresh := len(requests.snapshot())
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("redesign now: advancing manual timers for refresh: %v", err)
	}
	redesignNowWaitDashboard(t, ctx, requests, beforeFirstRefresh)
	pageWait(t, ctx, 10*time.Second, "refreshed Now count and state", fmt.Sprintf(`(() => {
  const title = document.title;
  const needs = document.querySelector("#needs .panel-head .count");
  const need = document.querySelector("#needs details.disclosure");
  const unit = document.querySelector(%s);
  const session = document.querySelector(%s);
  const active = document.activeElement;
  return title === "(15) devflow Dashboard" &&
    Boolean(needs && needs.textContent === "15") &&
    document.querySelectorAll("#needs .pager details.disclosure").length === 11 &&
    Boolean(document.querySelector("#needs .pager-more")) &&
    Boolean(need && need.open) &&
    Boolean(unit && unit.getAttribute("aria-expanded") === "true") &&
    Boolean(session && session.open) &&
    Boolean(active && active.getAttribute("data-focus-key") === "disclosure:session:engineer-now");
})()`, pageJS(unitSelector), pageJS("#sessions "+sessionSelector+" details")))
	afterRefresh := pageEval[redesignNowStateProbe](t, ctx, fmt.Sprintf(`(() => {
  const unit = document.querySelector(%s);
  const need = document.querySelector("#needs details.disclosure");
  const session = document.querySelector(%s);
  const later = document.querySelector("#queue details.disclosure");
  const active = document.activeElement;
  return {
    unitOpen: Boolean(unit && unit.getAttribute("aria-expanded") === "true"),
    needOpen: Boolean(need && need.open),
    needFolded: document.querySelectorAll("#needs .pager details.disclosure").length,
    needPager: Boolean(document.querySelector("#needs .pager-more")),
    sessionOpen: Boolean(session && session.open),
    laterOpen: Boolean(later && later.open),
    focusKey: active ? (active.getAttribute("data-focus-key") || "") : "",
    title: document.title,
    trainsText: (document.getElementById("trains") || {}).textContent || "",
    statusState: (document.getElementById("status") || {}).getAttribute("data-state") || "",
    statusText: (document.getElementById("status") || {}).textContent || "",
    scrollY: window.scrollY,
  };
})()`, pageJS(unitSelector), pageJS("#sessions "+sessionSelector+" details")))
	if !afterRefresh.UnitOpen || !afterRefresh.NeedOpen || afterRefresh.NeedFolded != 11 ||
		!afterRefresh.NeedPager || !afterRefresh.SessionOpen || !afterRefresh.LaterOpen ||
		afterRefresh.FocusKey != "disclosure:session:engineer-now" ||
		afterRefresh.Title != "(15) devflow Dashboard" ||
		afterRefresh.StatusState != "ok" || afterRefresh.StatusText != "Updated" {
		t.Errorf("redesign now: state after manual refresh = %+v", afterRefresh)
	}
	if !strings.Contains(afterRefresh.TrainsText, "Trains data unavailable.") {
		t.Errorf("redesign now: trains unavailable after refresh = %q", afterRefresh.TrainsText)
	}
	if diff := afterRefresh.ScrollY - scrollBefore; diff < -1 || diff > 1 {
		t.Errorf("redesign now: scroll position after refresh = %.0f, want %.0f", afterRefresh.ScrollY, scrollBefore)
	}

	// Two minutes on, the service still reports the engineer's last query and
	// both wake values; the refreshed cards show them against the new time and
	// keep the open state, focus and scroll position.
	dataAdvance(t, h, 2*time.Minute)
	beforeQueriedRefresh := len(requests.snapshot())
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("redesign now: advancing manual timers for the last query time: %v", err)
	}
	redesignNowWaitDashboard(t, ctx, requests, beforeQueriedRefresh)
	pageWait(t, ctx, 10*time.Second, "last query time two minutes on", `(() => {
  const engineer = document.querySelector("#sessions article.session[data-render-key='session:engineer-now']");
  const engineerMeta = engineer ? (engineer.querySelector(".session-meta") || {}).textContent || "" : "";
  return engineerMeta.includes("Last queried: 2m ago");
})()`)
	queriedProbe := pageEval[redesignNowStateProbe](t, ctx, fmt.Sprintf(`(() => {
  const unit = document.querySelector(%s);
  const need = document.querySelector("#needs details.disclosure");
  const session = document.querySelector(%s);
  const active = document.activeElement;
  const engineer = document.querySelector("#sessions article.session[data-render-key='session:engineer-now']");
  const quiet = document.querySelector("#sessions article.session[data-render-key='session:quiet-now']");
  return {
    unitOpen: Boolean(unit && unit.getAttribute("aria-expanded") === "true"),
    needOpen: Boolean(need && need.open),
    needFolded: document.querySelectorAll("#needs .pager details.disclosure").length,
    needPager: Boolean(document.querySelector("#needs .pager-more")),
    sessionOpen: Boolean(session && session.open),
    focusKey: active ? (active.getAttribute("data-focus-key") || "") : "",
    engineerMeta: engineer ? (engineer.querySelector(".session-meta") || {}).textContent || "" : "",
    quietMeta: quiet ? (quiet.querySelector(".session-meta") || {}).textContent || "" : "",
    scrollY: window.scrollY,
  };
})()`, pageJS(unitSelector), pageJS("#sessions "+sessionSelector+" details")))
	if !queriedProbe.UnitOpen || !queriedProbe.NeedOpen || !queriedProbe.SessionOpen ||
		queriedProbe.NeedFolded != 11 || !queriedProbe.NeedPager ||
		queriedProbe.FocusKey != "disclosure:session:engineer-now" ||
		queriedProbe.EngineerMeta != "telemetry Never · Last queried: 2m ago · Wake: none" ||
		queriedProbe.QuietMeta != "telemetry Never · Last queried: Never · Wake: none" {
		t.Errorf("redesign now: last query probe = %+v", queriedProbe)
	}
	if diff := queriedProbe.ScrollY - scrollBefore; diff < -1 || diff > 1 {
		t.Errorf("redesign now: scroll position after the last query refresh = %.0f, want %.0f",
			queriedProbe.ScrollY, scrollBefore)
	}

	// Switch the real interface to Chinese while focus is on the open session.
	// The address, history and request count must stay unchanged.
	beforeLocaleURL := pageEval[string](t, ctx, `window.location.href`)
	beforeLocaleRequests := len(requests.snapshot())
	if !pageEval[bool](t, ctx, `(async () => {
  const i18n = await import("/shared/i18n.js");
  i18n.setLocale("zh");
  return document.documentElement.lang === "zh-CN";
})()`) {
		t.Fatal("redesign now: failed to switch locale to zh")
	}
	pageNextFrames(t, ctx)
	zhState := pageEval[redesignNowStateProbe](t, ctx, fmt.Sprintf(`(() => {
  const unit = document.querySelector(%s);
  const need = document.querySelector("#needs details.disclosure");
  const session = document.querySelector(%s);
  const later = document.querySelector("#queue details.disclosure");
  const active = document.activeElement;
  const engineer = document.querySelector("#sessions article.session[data-render-key='session:engineer-now']");
  const quiet = document.querySelector("#sessions article.session[data-render-key='session:quiet-now']");
  return {
    unitOpen: Boolean(unit && unit.getAttribute("aria-expanded") === "true"),
    needOpen: Boolean(need && need.open),
    needFolded: document.querySelectorAll("#needs .pager details.disclosure").length,
    needPager: Boolean(document.querySelector("#needs .pager-more")),
    sessionOpen: Boolean(session && session.open),
    laterOpen: Boolean(later && later.open),
    focusKey: active ? (active.getAttribute("data-focus-key") || "") : "",
    title: document.title,
    trainsText: (document.getElementById("trains") || {}).textContent || "",
    engineerMeta: engineer ? (engineer.querySelector(".session-meta") || {}).textContent || "" : "",
    quietMeta: quiet ? (quiet.querySelector(".session-meta") || {}).textContent || "" : "",
    needsHeading: (document.querySelector("#needs h2") || {}).textContent || "",
    nowLabel: (document.querySelector('[data-view="now"]') || {}).firstChild
      ? document.querySelector('[data-view="now"]').firstChild.textContent : "",
    selectedLang: (document.querySelector('[data-focus-key="language:zh"]') || {}).getAttribute
      ? document.querySelector('[data-focus-key="language:zh"]').getAttribute("aria-pressed") || "" : "",
  };
})()`, pageJS(unitSelector), pageJS("#sessions "+sessionSelector+" details")))
	if zhState.Title != "(15) devflow Dashboard" || zhState.NowLabel != "当前" ||
		zhState.SelectedLang != "true" || !strings.Contains(zhState.NeedsHeading, "等你处理") ||
		!zhState.UnitOpen || !zhState.NeedOpen || !zhState.SessionOpen || !zhState.LaterOpen ||
		zhState.NeedFolded != 11 || !zhState.NeedPager ||
		zhState.FocusKey != "disclosure:session:engineer-now" {
		t.Errorf("redesign now: Chinese state = %+v", zhState)
	}
	if zhState.EngineerMeta != "遥测 从未 · 最近查询：2 分钟前 · 唤醒：none" ||
		zhState.QuietMeta != "遥测 从未 · 最近查询：从未 · 唤醒：none" {
		t.Errorf("redesign now: Chinese session meta = %q / %q", zhState.EngineerMeta, zhState.QuietMeta)
	}
	if !strings.Contains(zhState.TrainsText, "读不到合并列车的数据。") {
		t.Errorf("redesign now: Chinese unavailable trains text = %q", zhState.TrainsText)
	}
	if got := pageEval[string](t, ctx, `document.documentElement.lang`); got != "zh-CN" {
		t.Errorf("redesign now: html lang = %q, want zh-CN", got)
	}
	if got := pageEval[string](t, ctx, `window.location.href`); got != beforeLocaleURL {
		t.Errorf("redesign now: language switch changed URL from %q to %q", beforeLocaleURL, got)
	}
	if got := len(requests.snapshot()); got != beforeLocaleRequests {
		t.Errorf("redesign now: language switch made %d requests, want 0 extra", got-beforeLocaleRequests)
	}

	// The EN header button switches back and keeps the open state.
	if !pageEval[bool](t, ctx, `(() => {
  const button = document.querySelector('[data-focus-key="language:en"]');
  if (!button) return false;
  button.click();
  return document.documentElement.lang === "en";
})()`) {
		t.Fatal("redesign now: clicking EN language button failed")
	}
	pageNextFrames(t, ctx)
	enState := pageEval[redesignNowStateProbe](t, ctx, fmt.Sprintf(`(() => {
  const unit = document.querySelector(%s);
  const need = document.querySelector("#needs details.disclosure");
  const session = document.querySelector(%s);
  return {
    unitOpen: Boolean(unit && unit.getAttribute("aria-expanded") === "true"),
    needOpen: Boolean(need && need.open),
    needFolded: document.querySelectorAll("#needs .pager details.disclosure").length,
    needPager: Boolean(document.querySelector("#needs .pager-more")),
    sessionOpen: Boolean(session && session.open),
    title: document.title,
    nowLabel: (document.querySelector('[data-view="now"]') || {}).firstChild
      ? document.querySelector('[data-view="now"]').firstChild.textContent : "",
  };
})()`, pageJS(unitSelector), pageJS("#sessions "+sessionSelector+" details")))
	if !enState.UnitOpen || !enState.NeedOpen || !enState.SessionOpen ||
		enState.NeedFolded != 11 || !enState.NeedPager ||
		enState.Title != "(15) devflow Dashboard" || enState.NowLabel != "Now" {
		t.Errorf("redesign now: state after switching back to English = %+v", enState)
	}

	final := pageEval[redesignNowPageProbe](t, ctx, `(() => ({
  consoleErrors: window.__redesignConsoleErrors || [],
  cspViolations: Number(window.__redesignCSPViolations || 0),
  cspViolation: String(window.__redesignCSPViolationText || ""),
}))()`)
	if len(final.ConsoleErrors) != 0 {
		t.Errorf("redesign now: console errors = %v, want none", final.ConsoleErrors)
	}
	if final.CSPViolations != 0 {
		t.Errorf("redesign now: CSP violations = %d (%s), want 0", final.CSPViolations, final.CSPViolation)
	}

	status, header, _ := pageHTTPGet(t, h.URL()+"/redesign/")
	if status != http.StatusOK {
		t.Errorf("redesign now: GET /redesign/ status = %d, want 200", status)
	}
	if got, want := header.Get("Content-Security-Policy"), "default-src 'self'; frame-ancestors 'none'"; got != want {
		t.Errorf("redesign now: Content-Security-Policy = %q, want %q", got, want)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("redesign now: X-Content-Type-Options = %q, want nosniff", got)
	}

	parsedBase, err := url.Parse(h.URL())
	if err != nil {
		t.Fatalf("redesign now: parsing harness URL: %v", err)
	}
	entries := requests.snapshot()
	if len(entries) == 0 {
		t.Fatal("redesign now: browser recorded no requests")
	}
	sawDashboard := false
	sawRedesign := false
	sawFleet := false
	sawReport := false
	for _, entry := range entries {
		if entry.Method != http.MethodGet {
			t.Errorf("redesign now: request %s %s did not use GET", entry.Method, entry.URL)
		}
		parsed, parseErr := url.Parse(entry.URL)
		if parseErr != nil {
			t.Errorf("redesign now: parsing request URL %q: %v", entry.URL, parseErr)
			continue
		}
		if parsed.Scheme != parsedBase.Scheme || parsed.Host != parsedBase.Host {
			t.Errorf("redesign now: external request %s %s, want origin %s", entry.Method, entry.URL, parsedBase.String())
			continue
		}
		switch parsed.Path {
		case "/redesign/":
			sawRedesign = true
		case "/api/v1/dashboard":
			sawDashboard = true
		case "/api/v1/observe/trains":
			sawFleet = true
		case "/api/v1/observe/report":
			sawReport = true
		}
	}
	if !sawRedesign || !sawDashboard || !sawFleet || !sawReport {
		t.Errorf("redesign now: recorded requests missing redesign=%v dashboard=%v fleet=%v report=%v",
			sawRedesign, sawDashboard, sawFleet, sawReport)
	}
}
