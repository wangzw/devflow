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
	"github.com/vislake/speed/pkg/core/coretest"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

const redesignServiceCaptureSource = `(() => {
  window.__redesignConsoleErrors = [];
  window.__redesignCSPViolations = [];
  const originalError = console.error.bind(console);
  console.error = (...args) => {
    window.__redesignConsoleErrors.push(args.map((arg) => {
      if (typeof arg === "string") return arg;
      if (arg && typeof arg.message === "string") return arg.message;
      try { return JSON.stringify(arg); } catch (_) { return String(arg); }
    }).join(" "));
    originalError(...args);
  };
  document.addEventListener("securitypolicyviolation", (event) => {
    window.__redesignCSPViolations.push(
      String(event.violatedDirective || "") + " " + String(event.blockedURI || ""));
  });
})();`

func redesignServiceOpen(t *testing.T, base, path string, scripts ...string) (context.Context, *pageRequestLog) {
	t.Helper()
	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("redesign: setting viewport: %v", err)
	}
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	pageInstallScriptOnNewDocument(t, ctx, redesignServiceCaptureSource)
	for _, script := range scripts {
		pageInstallScriptOnNewDocument(t, ctx, script)
	}
	requests := pageListenRequests(t, ctx)
	pageNavigate(t, ctx, base+path)
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	return ctx, requests
}

func redesignServiceAssertClean(t *testing.T, ctx context.Context) {
	t.Helper()
	capture := pageEval[struct {
		Ready      bool     `json:"ready"`
		Errors     []string `json:"errors"`
		Violations []string `json:"violations"`
	}](t, ctx, `(() => ({
  ready: Array.isArray(window.__redesignConsoleErrors) && Array.isArray(window.__redesignCSPViolations),
  errors: window.__redesignConsoleErrors || [],
  violations: window.__redesignCSPViolations || [],
}))()`)
	if !capture.Ready {
		t.Fatal("redesign: console and CSP capture was not installed")
	}
	if len(capture.Errors) != 0 {
		t.Errorf("redesign: console errors = %v, want none", capture.Errors)
	}
	if len(capture.Violations) != 0 {
		t.Errorf("redesign: CSP violations = %v, want none", capture.Violations)
	}
}

func redesignServiceAssertReads(t *testing.T, requests *pageRequestLog, base string, paths ...string) {
	t.Helper()
	origin, err := url.Parse(base)
	if err != nil {
		t.Fatalf("redesign: parsing service URL: %v", err)
	}
	entries := requests.snapshot()
	if len(entries) == 0 {
		t.Fatal("redesign: browser recorded no requests")
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		if entry.Method != http.MethodGet {
			t.Errorf("redesign: request %s %s did not use GET", entry.Method, entry.URL)
		}
		parsed, err := url.Parse(entry.URL)
		if err != nil {
			t.Errorf("redesign: parsing request URL %q: %v", entry.URL, err)
			continue
		}
		if parsed.Scheme != origin.Scheme || parsed.Host != origin.Host {
			t.Errorf("redesign: request %s %s left the service origin %s", entry.Method, entry.URL, base)
			continue
		}
		seen[parsed.Path] = true
	}
	for _, path := range paths {
		if !seen[path] {
			t.Errorf("redesign: page did not request %s", path)
		}
	}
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

func redesignNowWaitDashboard(t *testing.T, ctx context.Context, requests *pageRequestLog, before int) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, coretest.Scale(pageWaitBase))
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

// TestRedesignNowPage checks that every panel of the Now view shows what the
// real service holds, that a refresh picks up new service data and that the
// page only reads the service.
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
	unitIDs := dataCreateItems(t, architect, []map[string]any{
		{"kind": "unit", "title": "Task active unit", "parent": taskRef, "issue": 2},
		{"kind": "unit", "title": "Task done unit", "parent": taskRef, "issue": 3},
		{"kind": "unit", "title": "Root ready unit", "issue": 5},
		{"kind": "unit", "title": "Returned root unit", "issue": 7},
		{"kind": "unit", "title": "Decision waiting unit", "issue": 8},
	})
	taskActiveID, taskDoneID, readyID, returnedID, pendingUnitID := unitIDs[0], unitIDs[1], unitIDs[2], unitIDs[3], unitIDs[4]
	activeRef := strconv.FormatInt(taskActiveID, 10)
	taskBlockedID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Task blocked unit", "parent": taskRef, "issue": 4,
		"depends_on": []map[string]any{{
			"on": activeRef, "until": "landed", "blocks": "start",
			"reason": "needs the active task unit",
		}},
	})
	laterID := dataCreateItem(t, architect, map[string]any{
		"kind": "unit", "title": "Root later unit", "issue": 6,
		"depends_on": []map[string]any{{
			"on": strconv.FormatInt(taskBlockedID, 10), "until": "landed", "blocks": "start",
			"reason": "needs the blocked task unit",
		}},
	})
	dataRecord(t, architect, "dispatched",
		[]int64{taskActiveID, taskBlockedID, readyID, laterID, returnedID, pendingUnitID},
		map[string]any{"assignee": "engineer-now"})
	dataRecord(t, engineer, "started", []int64{taskActiveID, returnedID}, nil)
	dataRecord(t, engineer, "returned", []int64{returnedID}, map[string]any{"note": "needs rework for Now"})
	dataRecord(t, architect, "completed", []int64{taskDoneID}, map[string]any{"note": "finished for Now"})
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
	for i, kind := range []string{"blocker", "decision"} {
		dataAdvance(t, h, time.Second)
		dataRaise(t, architect, map[string]any{
			"kind":     kind,
			"question": fmt.Sprintf("Pending Now item %02d", i+1),
			"context":  fmt.Sprintf("Raw context %02d", i+1),
		})
	}
	if firstPending == 0 {
		t.Fatal("redesign now: first pending ID is zero")
	}
	dataAdvance(t, h, time.Second)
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
	if len(api.Waiting) != 3 || len(api.Active.Tasks) != 1 || len(api.Active.Units) != 4 ||
		len(api.Sessions) != 3 || len(api.Anomalies) != 2 {
		t.Fatalf("redesign now: API fixture waiting/tasks/root units/sessions/anomalies = %d/%d/%d/%d/%d, want 3/1/4/3/2",
			len(api.Waiting), len(api.Active.Tasks), len(api.Active.Units), len(api.Sessions), len(api.Anomalies))
	}
	if got := api.Waiting[0].ID; got != firstPending {
		t.Errorf("redesign now: oldest pending ID = %d, want %d", got, firstPending)
	}

	lastSeenScript := fmt.Sprintf(`(() => {
  try {
    window.localStorage.setItem("devflow.dashboard.last-seen", %s);
  } catch (_) {}
})();`, pageJS(strconv.FormatInt(lastSeenAt.UnixMilli(), 10)))
	ctx, requests := redesignServiceOpen(t, h.URL(), "/", lastSeenScript)
	pageWait(t, ctx, 10*time.Second, "Now blocks and unavailable trains", `(() => {
  const content = document.getElementById("content");
  if (!content || content.querySelectorAll("[data-block-key]").length !== 10) return false;
  const trains = document.getElementById("trains");
  return Boolean(trains && (trains.textContent || "").includes("Trains data unavailable."));
})()`)

	top := pageEval[struct {
		Title           string   `json:"title"`
		BadgeText       string   `json:"badgeText"`
		AttentionLabels []string `json:"attentionLabels"`
		FlowCounts      []string `json:"flowCounts"`
	}](t, ctx, `(() => {
  const badge = document.querySelector('[data-view="now"] .badge');
  return {
    title: document.title,
    badgeText: badge ? (badge.textContent || "") : "",
    attentionLabels: Array.from(document.querySelectorAll(".banner .chip[data-key]"))
      .map((node) => (node.textContent || "").trim()),
    flowCounts: Array.from(document.querySelectorAll(".flow .flow-cell .flow-count"))
      .map((node) => (node.textContent || "").trim()),
  };
})()`)
	if top.Title != "(3) devflow Dashboard" {
		t.Errorf("redesign now: title = %q, want %q", top.Title, "(3) devflow Dashboard")
	}
	if top.BadgeText != "4" {
		t.Errorf("redesign now: Now badge = %q, want 4 attention items", top.BadgeText)
	}
	if got, want := strings.Join(top.AttentionLabels, "|"),
		"3 decisions need you|1 unit returned|1 unit queued|2 anomalies unassigned"; got != want {
		t.Errorf("redesign now: attention labels = %q, want %q", got, want)
	}
	if got, want := strings.Join(top.FlowCounts, "|"), "4|2|0|0|0"; got != want {
		t.Errorf("redesign now: flow counts = %q, want %q", got, want)
	}

	needs := pageEval[struct {
		Count     string   `json:"count"`
		Full      int      `json:"full"`
		Question  string   `json:"question"`
		Context   string   `json:"context"`
		Options   []string `json:"options"`
		Recommend string   `json:"recommendation"`
	}](t, ctx, `(() => {
  const panel = document.getElementById("needs");
  const first = panel.querySelector("article.need");
  return {
    count: (panel.querySelector(".panel-head .count") || {}).textContent || "",
    full: panel.querySelectorAll("article.need").length,
    question: ((first && first.querySelector(".need-question")) || {}).textContent || "",
    context: ((first && first.querySelector(".need-context")) || {}).textContent || "",
    options: first ? Array.from(first.querySelectorAll(".need-fields ol li")).map((node) => node.textContent || "") : [],
    recommendation: ((first && first.querySelector(".need-recommend dd")) || {}).textContent || "",
  };
})()`)
	if needs.Count != "3" || needs.Full != 3 || needs.Question != "Which deployment window should Now use?" {
		t.Errorf("redesign now: needs count/full/first question = %q/%d/%q, want 3/3/the oldest pending item",
			needs.Count, needs.Full, needs.Question)
	}
	if !strings.Contains(needs.Context, "Raw context for the Now fixture") ||
		!strings.Contains(needs.Recommend, "Today") ||
		strings.Join(needs.Options, "|") != "Today|Tomorrow" {
		t.Errorf("redesign now: rich need fields context/options/recommendation = %q / %v / %q",
			needs.Context, needs.Options, needs.Recommend)
	}

	left := pageEval[struct {
		FlightRows   []string `json:"flightRows"`
		TaskTitles   []string `json:"taskTitles"`
		TaskOwner    string   `json:"taskOwner"`
		TaskSteps    string   `json:"taskSteps"`
		RootRow      string   `json:"rootRow"`
		QueueCount   string   `json:"queueCount"`
		GroupTitles  []string `json:"groupTitles"`
		LaterSummary string   `json:"laterSummary"`
	}](t, ctx, `(() => {
  const tasks = document.getElementById("tasks");
  const taskRow = tasks.querySelector("article.task[data-render-key='task:example/app:`+strconv.FormatInt(taskID, 10)+`']");
  const rootRow = tasks.querySelector("article.task.task-root");
  const queue = document.getElementById("queue");
  const later = queue.querySelector("details.disclosure summary");
  return {
    flightRows: Array.from(document.querySelectorAll("#flight .urow[data-mode='flight']"))
      .map((node) => node.getAttribute("data-unit") || ""),
    taskTitles: Array.from(tasks.querySelectorAll("article.task"))
      .map((node) => ((node.querySelector(".task-title") || {}).textContent || "")),
    taskOwner: ((taskRow && taskRow.querySelector(".task-owner")) || {}).textContent || "",
    taskSteps: ((taskRow && taskRow.querySelector(".task-steps")) || {}).textContent || "",
    rootRow: rootRow ? (rootRow.textContent || "") : "",
    queueCount: ((queue.querySelector(".panel-head .count")) || {}).textContent || "",
    groupTitles: Array.from(queue.querySelectorAll("h3.group-title")).map((node) => node.textContent || ""),
    laterSummary: later ? (later.textContent || "") : "",
  };
})()`)
	wantFlight := []string{fmt.Sprintf("%s:%d", dataApp, returnedID), fmt.Sprintf("%s:%d", dataApp, taskActiveID)}
	if strings.Join(left.FlightRows, "|") != strings.Join(wantFlight, "|") {
		t.Errorf("redesign now: flight rows = %v, want %v", left.FlightRows, wantFlight)
	}
	if strings.Join(left.TaskTitles, "|") != "Now seeded task|Units without a task" {
		t.Errorf("redesign now: task row titles = %v, want the seeded task and the root row", left.TaskTitles)
	}
	if !strings.Contains(left.TaskOwner, "architect-now") || !strings.Contains(left.TaskSteps, "1 dependency step to go") {
		t.Errorf("redesign now: task owner/steps = %q / %q, want architect-now and 1 dependency step",
			left.TaskOwner, left.TaskSteps)
	}
	if !strings.Contains(left.RootRow, "Units without a task") || !strings.Contains(left.RootRow, "4 open") {
		t.Errorf("redesign now: root task row = %q, want 4 open units without a task", left.RootRow)
	}
	if left.QueueCount != "4" || len(left.GroupTitles) < 2 ||
		!strings.Contains(left.GroupTitles[0], "Dependencies met") || !strings.Contains(left.GroupTitles[0], "1") ||
		!strings.Contains(left.GroupTitles[1], "Next") || !strings.Contains(left.GroupTitles[1], "2") ||
		!strings.Contains(left.LaterSummary, "Later") || !strings.Contains(left.LaterSummary, "1") {
		t.Errorf("redesign now: queue count/groups/later = %q / %v / %q, want 4 split 1 dependencies met, 2 next, 1 later",
			left.QueueCount, left.GroupTitles, left.LaterSummary)
	}

	blockedQueueRow := fmt.Sprintf(`#queue .urow[data-unit=%s]`, pageJS(fmt.Sprintf("%s:%d", dataApp, taskBlockedID)))
	redesignNowFocusClick(t, ctx, blockedQueueRow+" .row-toggle")
	blocked := pageEval[struct {
		Present  bool   `json:"present"`
		Hidden   bool   `json:"hidden"`
		Text     string `json:"text"`
		LinkText string `json:"linkText"`
		LinkHref string `json:"linkHref"`
		Status   string `json:"status"`
	}](t, ctx, fmt.Sprintf(`(() => {
  const detail = document.querySelector(%s);
  if (!detail) return { present: false };
  const blocked = Array.from(detail.querySelectorAll(".detail-row"))
    .find((node) => node.textContent.startsWith("Blocked by"));
  if (!blocked) return { present: false, hidden: detail.hidden };
  const link = blocked.querySelector("a.ref");
  return {
    present: true,
    hidden: detail.hidden,
    text: blocked.textContent || "",
    linkText: link ? (link.textContent || "") : "",
    linkHref: link ? link.getAttribute("href") || "" : "",
    status: (blocked.querySelector(".pill") || {}).textContent || "",
  };
})()`, pageJS(blockedQueueRow+" .urow-detail")))
	if !blocked.Present || blocked.Hidden || blocked.LinkText != "app#2" ||
		blocked.LinkHref != fmt.Sprintf("https://github.com/example/app/issues/%d", taskActiveID) ||
		!strings.Contains(blocked.Text, "Task active unit") ||
		!strings.Contains(blocked.Text, "In progress · waiting for it to land") ||
		strings.Contains(blocked.Text, "waiting for Unit") ||
		blocked.Status != "In progress" {
		t.Errorf("redesign now: blocked dependency detail = %+v, want the active unit, its issue link and its status", blocked)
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
		AnomalyKinds  []string `json:"anomalyKinds"`
		ActivityCount int      `json:"activityCount"`
		FreshCount    int      `json:"freshCount"`
		DividerCount  int      `json:"dividerCount"`
	}](t, ctx, `(() => {
  const sessions = document.getElementById("sessions");
  const engineer = sessions.querySelector("article.session[data-render-key='session:engineer-now']");
  const quiet = sessions.querySelector("article.session[data-render-key='session:quiet-now']");
  const anomalies = document.getElementById("anomalies-now");
  const activity = document.getElementById("activity");
  const rows = (node) => Array.from(node.querySelectorAll(".detail-row")).map((row) => row.querySelector("dt").textContent + ": " + row.querySelector("dd").textContent).join(" | ");
  return {
    sessionsCount: ((sessions.querySelector(".panel-head .count")) || {}).textContent || "",
    flagged: ((sessions.querySelector(".panel-aside .tag")) || {}).textContent || "",
    sessions: Array.from(sessions.querySelectorAll("article.session"))
      .map((node) => ((node.querySelector(".session-name") || {}).textContent || "")),
    engineerMeta: rows(engineer.querySelector(".session-meta")),
    quietMeta: rows(quiet.querySelector(".session-meta")),
    engineerLoad: ((engineer && engineer.querySelector(".session-load")) || {}).textContent || "",
    engineerFlags: ((engineer && engineer.querySelector(".session-flags")) || {}).textContent || "",
    engineerWaits: ((engineer && engineer.querySelector(".session-waits")) || {}).textContent || "",
    trainText: (document.getElementById("trains") || {}).textContent || "",
    anomalyCount: ((anomalies.querySelector(".panel-head .count")) || {}).textContent || "",
    anomalyKinds: Array.from(anomalies.querySelectorAll(".anomaly-kind")).map((node) => node.textContent || ""),
    activityCount: activity.querySelectorAll(".activity").length,
    freshCount: activity.querySelectorAll(".activity[data-fresh='true']").length,
    dividerCount: activity.querySelectorAll(".activity-divider").length,
  };
})()`)
	if right.SessionsCount != "3" || right.Flagged != "2 flagged" ||
		strings.Join(right.Sessions, "|") != "architect-now|engineer-now|quiet-now" {
		t.Errorf("redesign now: sessions count/flagged/order = %q / %q / %v, want 3 / 2 flagged / architect, engineer, quiet",
			right.SessionsCount, right.Flagged, right.Sessions)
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
	if right.EngineerMeta != "Telemetry: Never | Last queried: 0s ago | Wake: none | Unread: 0" ||
		right.QuietMeta != "Telemetry: Never | Last queried: Never | Wake: none | Unread: 0" {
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
	if right.AnomalyCount != "2" ||
		strings.Join(right.AnomalyKinds, "|") != "waiting for machine load while the machine is idle|waiting longer than the time limit" {
		t.Errorf("redesign now: anomaly count/kinds = %q/%v", right.AnomalyCount, right.AnomalyKinds)
	}
	if right.ActivityCount == 0 || right.ActivityCount > 12 || right.FreshCount != 3 || right.DividerCount != 1 {
		t.Errorf("redesign now: activity count/fresh/divider = %d/%d/%d, want <=12 / 3 / 1",
			right.ActivityCount, right.FreshCount, right.DividerCount)
	}

	dataAdvance(t, h, 2*time.Minute)
	dataRaise(t, architect, map[string]any{
		"kind": "decision", "question": "Pending Now item 99", "context": "Raw context 99",
	})
	h.Settle()
	beforeRefresh := len(requests.snapshot())
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("redesign now: advancing manual timers for refresh: %v", err)
	}
	redesignNowWaitDashboard(t, ctx, requests, beforeRefresh)
	pageWait(t, ctx, 10*time.Second, "refreshed pending count and last query time", `(() => {
  const needs = document.querySelector("#needs .panel-head .count");
  const engineer = document.querySelector("#sessions article.session[data-render-key='session:engineer-now'] .session-meta");
  return document.title === "(4) devflow Dashboard" &&
    Boolean(needs && needs.textContent === "4") &&
    Boolean(engineer && Array.from(engineer.querySelectorAll(".detail-row")).map((row) => row.querySelector("dt").textContent + ": " + row.querySelector("dd").textContent).join(" | ") === "Telemetry: Never | Last queried: 2m ago | Wake: none | Unread: 0");
})()`)
	if got := pageEval[string](t, ctx, `(() => Array.from(document.querySelectorAll("#sessions article.session[data-render-key='session:quiet-now'] .session-meta .detail-row")).map((row) => row.querySelector("dt").textContent + ": " + row.querySelector("dd").textContent).join(" | "))()`); got != "Telemetry: Never | Last queried: Never | Wake: none | Unread: 0" {
		t.Errorf("redesign now: quiet session meta after refresh = %q, want never queried", got)
	}

	redesignServiceAssertClean(t, ctx)
	redesignServiceAssertReads(t, requests, h.URL(),
		"/", "/api/v1/dashboard", "/api/v1/observe/trains", "/api/v1/observe/report")
}
