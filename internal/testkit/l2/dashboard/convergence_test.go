package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

func convergenceInsertAnomaly(t *testing.T, h *testkit.Harness, projectID int64, kind, key string, itemID int64, since time.Time, text, tell string, raisedAt, clearedAt time.Time, raisedTo string) int64 {
	t.Helper()
	var itemArg any
	if itemID != 0 {
		itemArg = itemID
	}
	var clearedArg any
	if !clearedAt.IsZero() {
		clearedArg = clearedAt.UTC()
	}
	var id int64
	err := h.DB().Raw(
		`INSERT INTO anomalies (project_id, kind, "key", item_id, since, "text", tell, basis, raised_at, raised_to, cleared_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		projectID, kind, key, itemArg, since.UTC(), text, tell,
		`{"basis":"convergence fixture","tips":[]}`, raisedAt.UTC(), raisedTo, clearedArg,
	).Scan(&id).Error
	if err != nil || id == 0 {
		t.Fatalf("convergence: inserting anomaly %q: id=%d err=%v", key, id, err)
	}
	return id
}

func convergenceDismissDecision(t *testing.T, h *testkit.Harness, anomalyID int64) int64 {
	t.Helper()
	var id int64
	if err := h.DB().Raw(`SELECT dismiss_decision FROM anomalies WHERE id = ?`, anomalyID).Scan(&id).Error; err != nil || id == 0 {
		t.Fatalf("convergence: reading dismiss decision for anomaly %d: id=%d err=%v", anomalyID, id, err)
	}
	return id
}

type convergenceWindowKindView struct {
	Kind   string `json:"kind"`
	Values string `json:"values"`
}

type convergenceWindowView struct {
	Window    string                      `json:"window"`
	Raised    string                      `json:"raised"`
	Cleared   string                      `json:"cleared"`
	Dismissed string                      `json:"dismissed"`
	Recurring string                      `json:"recurring"`
	Kinds     []convergenceWindowKindView `json:"kinds"`
	Reasons   []string                    `json:"reasons"`
}

type convergenceGroupView struct {
	Key        string `json:"key"`
	Summary    string `json:"summary"`
	Count      string `json:"count"`
	Recipients string `json:"recipients"`
	Age        string `json:"age"`
	Open       bool   `json:"open"`
}

type convergenceFilterButtonView struct {
	Filter  string `json:"filter"`
	Label   string `json:"label"`
	Pressed string `json:"pressed"`
}

type convergenceFilterState struct {
	Pressed     []string `json:"pressed"`
	UserHidden  bool     `json:"userHidden"`
	AgentHidden bool     `json:"agentHidden"`
	FoldHidden  bool     `json:"foldHidden"`
	FoldOpen    bool     `json:"foldOpen"`
}

type convergenceDecisionRowView struct {
	ID            string `json:"id"`
	Category      string `json:"category"`
	CategoryLabel string `json:"categoryLabel"`
	Source        string `json:"source"`
	Who           string `json:"who"`
	By            string `json:"by"`
	At            string `json:"at"`
}

type convergenceObserveFetchEntry struct {
	Queued  int `json:"queued"`
	Started int `json:"started"`
	Settled int `json:"settled"`
}

type convergenceObserveFetchState struct {
	Trains convergenceObserveFetchEntry `json:"trains"`
	Report convergenceObserveFetchEntry `json:"report"`
}

func convergenceObserveFetchScript(hold bool) string {
	holdLiteral := "false"
	if hold {
		holdLiteral = "true"
	}
	return fmt.Sprintf(`(() => {
  if (globalThis.__devflowConvergenceObserveFetch) {
    return;
  }
  const original = globalThis.fetch.bind(globalThis);
  const state = {
    trains: { queued: 0, started: 0, settled: 0 },
    report: { queued: 0, started: 0, settled: 0 },
  };
  let release = null;
  const gate = %s ? new Promise((resolve) => { release = resolve; }) : null;
  globalThis.__devflowConvergenceObserveFetch = state;
  globalThis.__devflowConvergenceObserveRelease = () => {
    if (release !== null) {
      release();
      release = null;
    }
  };
  function endpoint(url) {
    let path = "";
    try {
      path = new URL(url, globalThis.location.href).pathname;
    } catch (_) {
      return "";
    }
    if (path === "/api/v1/observe/trains") return "trains";
    if (path === "/api/v1/observe/report") return "report";
    return "";
  }
  globalThis.fetch = (...args) => {
    const input = args[0];
    const url = typeof input === "string" ? input : (input && input.url ? input.url : "");
    const key = endpoint(url);
    if (key === "") {
      return original(...args);
    }
    const entry = state[key];
    entry.queued += 1;
    const start = () => {
      entry.started += 1;
      const pending = original(...args);
      const done = () => {
        entry.settled += 1;
      };
      pending.then(done, done);
      return pending;
    };
    return gate === null ? start() : gate.then(start);
  };
})();`, holdLiteral)
}

func convergenceObserveFetch(t *testing.T, ctx context.Context) convergenceObserveFetchState {
	t.Helper()
	return pageEval[convergenceObserveFetchState](t, ctx, `(() => {
  const state = globalThis.__devflowConvergenceObserveFetch;
  return state ? { trains: state.trains, report: state.report } : {
    trains: { queued: 0, started: 0, settled: 0 },
    report: { queued: 0, started: 0, settled: 0 },
  };
})()`)
}

func convergenceWaitInitialObserveRequests(t *testing.T, ctx context.Context) {
	t.Helper()
	pageWait(t, ctx, 10*time.Second, "initial observe requests started and settled", `(() => {
  const state = globalThis.__devflowConvergenceObserveFetch;
  return Boolean(state &&
    state.trains.started === 1 && state.trains.settled === 1 &&
    state.report.started === 1 && state.report.settled === 1);
})()`)
	pageNextFrames(t, ctx)
}

// TestPageConvergence checks real anomaly history and dismissal decisions from
// reconcile.dismiss through the API, unchanged replay, and the open page.
func TestPageConvergence(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 720 * time.Hour
		c.Reconcile.Interval = 1000 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Settle()

	start := h.Clock().Now()
	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	itemA := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "anomaly item A"})
	itemB := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "anomaly item B"})
	itemC := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "anomaly item C"})
	dataRecord(t, architect, "dispatched", []int64{itemA}, map[string]any{"assignee": "engineer-1"})
	dataRecord(t, engineer, "started", []int64{itemA}, nil)

	olderAgentDecision := dataDecide(t, architect, map[string]any{
		"item":     strconv.FormatInt(itemA, 10),
		"question": "Which cache should item A use?",
		"options":  []string{"memory", "disk"},
		"choice":   "memory",
		"reason":   "fits the workload",
		"undo":     "switch to disk",
	})
	dataAdvance(t, h, time.Minute)
	userDecisionAt := h.Clock().Now()
	userDecision := dataDecide(t, architect, map[string]any{
		"item":     strconv.FormatInt(itemA, 10),
		"source":   "user",
		"question": "Should item A ship now?",
		"choice":   "Ship",
	})
	dataAdvance(t, h, time.Minute)
	newestAgentAt := h.Clock().Now()
	newestAgentDecision := dataDecide(t, architect, map[string]any{
		"item":     strconv.FormatInt(itemB, 10),
		"question": "Which worker should item B use?",
		"options":  []string{"pool-a", "pool-b"},
		"choice":   "pool-a",
		"reason":   "pool-a is idle",
		"undo":     "switch back to pool-b",
	})
	dataAdvance(t, h, 10*time.Minute)
	finalNow := h.Clock().Now()

	projectID := replayPageProjectID(t, h, dataApp)
	engineerID := replayPagingSessionID(t, h, "engineer-1")
	engineerRaisedTo := fmt.Sprintf("[%d]", engineerID)

	const (
		oldOverdueText = "old overdue outside thirty days"
		oldWindowText  = "old dependency outside seven days"
		recentText     = "recent dependency cleared"
		dismissedAText = "item A overdue before dismissal"
		dismissedBText = "item B reported content mismatch"
		activeAText    = "item A is overdue now"
		activeBText    = "item B is overdue unassigned"
	)
	convergenceInsertAnomaly(t, h, projectID, "overdue", "convergence/old-overdue", itemA,
		finalNow.Add(-40*24*time.Hour), oldOverdueText, `["assignee"]`,
		finalNow.Add(-40*24*time.Hour), finalNow.Add(-39*24*time.Hour), engineerRaisedTo)
	convergenceInsertAnomaly(t, h, projectID, "dependency-never-met", "convergence/old-dependency", itemC,
		finalNow.Add(-10*24*time.Hour), oldWindowText, `[]`,
		finalNow.Add(-10*24*time.Hour), finalNow.Add(-9*24*time.Hour), `[]`)
	convergenceInsertAnomaly(t, h, projectID, "dependency-never-met", "convergence/recent-dependency", itemC,
		finalNow.Add(-4*time.Hour), recentText, `[]`,
		finalNow.Add(-4*time.Hour), finalNow.Add(-3*time.Hour), `[]`)
	dismissedA := convergenceInsertAnomaly(t, h, projectID, "overdue", "convergence/dismissed-a", itemA,
		finalNow.Add(-24*time.Hour), dismissedAText, `["assignee"]`,
		finalNow.Add(-24*time.Hour), time.Time{}, engineerRaisedTo)
	dismissedB := convergenceInsertAnomaly(t, h, projectID, "content-incorrect", "convergence/dismissed-b", itemB,
		finalNow.Add(-2*time.Hour), dismissedBText, `[]`,
		finalNow.Add(-2*time.Hour), time.Time{}, `[]`)
	activeA := convergenceInsertAnomaly(t, h, projectID, "overdue", "convergence/active-a", itemA,
		finalNow.Add(-6*time.Hour), activeAText, `["assignee"]`,
		finalNow.Add(-5*time.Hour), time.Time{}, engineerRaisedTo)
	activeB := convergenceInsertAnomaly(t, h, projectID, "overdue", "convergence/active-b", itemB,
		finalNow.Add(-40*time.Minute), activeBText, `[]`,
		finalNow.Add(-30*time.Minute), time.Time{}, `[]`)

	var dismissed struct {
		Dismissed []int64 `json:"dismissed"`
		Gone      []int64 `json:"gone"`
	}
	dataDoJSON(t, architect, "reconcile.dismiss", map[string]any{
		"ids":    []int64{dismissedA, dismissedB},
		"reason": "known upstream",
	}, &dismissed)
	if !reflect.DeepEqual(dismissed.Dismissed, []int64{dismissedA, dismissedB}) || len(dismissed.Gone) != 0 {
		t.Fatalf("convergence: reconcile.dismiss = %+v, want anomalies [%d %d] dismissed", dismissed, dismissedA, dismissedB)
	}
	dismissDecisionA := convergenceDismissDecision(t, h, dismissedA)
	dismissDecisionB := convergenceDismissDecision(t, h, dismissedB)
	if dismissDecisionA == dismissDecisionB {
		t.Fatalf("convergence: dismissal decisions for different items = %d, want two decisions", dismissDecisionA)
	}
	firstDismissDecision, secondDismissDecision := dismissDecisionA, dismissDecisionB
	if firstDismissDecision > secondDismissDecision {
		firstDismissDecision, secondDismissDecision = secondDismissDecision, firstDismissDecision
	}
	h.Settle()

	resp := dataGetDashboard(t, h.URL(), dataApp)
	dataRequireTime(t, "convergence now", resp.Now, finalNow)
	if !reflect.DeepEqual(resp.Projects, []string{dataApp}) {
		t.Fatalf("convergence: projects = %v, want [%s]", resp.Projects, dataApp)
	}
	if len(resp.Anomalies) != 2 {
		t.Fatalf("convergence: active anomalies = %+v, want 2", resp.Anomalies)
	}
	if got := resp.Anomalies[0]; got.ID != activeA || got.Project != dataApp || got.Kind != "overdue" ||
		got.Text != activeAText || got.Item == nil || got.Item.ID != itemA ||
		!reflect.DeepEqual(got.Recipients, []string{"engineer-1"}) || !got.Since.Equal(finalNow.Add(-6*time.Hour)) {
		t.Fatalf("convergence: active anomaly A = %+v, want overdue on item %d handled by engineer-1", got, itemA)
	}
	if got := resp.Anomalies[1]; got.ID != activeB || got.Project != dataApp || got.Kind != "overdue" ||
		got.Text != activeBText || got.Item == nil || got.Item.ID != itemB ||
		got.Recipients == nil || len(got.Recipients) != 0 || !got.Since.Equal(finalNow.Add(-40*time.Minute)) {
		t.Fatalf("convergence: active anomaly B = %+v, want unassigned overdue on item %d", got, itemB)
	}

	if len(resp.Decisions) != 5 {
		t.Fatalf("convergence: decisions = %+v, want 5", resp.Decisions)
	}
	wantDecisionIDs := []int64{
		firstDismissDecision, secondDismissDecision, newestAgentDecision, userDecision, olderAgentDecision,
	}
	for i, decision := range resp.Decisions {
		if decision.ID != wantDecisionIDs[i] {
			t.Fatalf("convergence: decision %d = %d, want order %v", i, decision.ID, wantDecisionIDs)
		}
	}
	checkDismissDecision := func(decision dataDecisionEntry, anomalyID, itemID int64, anomalyText string) {
		t.Helper()
		wantQuestion := fmt.Sprintf("%d %s", anomalyID, anomalyText)
		if decision.Project != dataApp || decision.Source != "session" ||
			decision.Question != wantQuestion ||
			!reflect.DeepEqual(decision.Options, []string{"Handle", "Do not handle"}) ||
			decision.Choice != "Do not handle" || decision.Reason != "known upstream" ||
			decision.Undo != "No undo is needed after correcting it" ||
			decision.By != "architect-a" || decision.CorrectedAt != nil ||
			decision.Item == nil || decision.Item.ID != itemID ||
			decision.Category != "anomaly_dismissal" ||
			!reflect.DeepEqual(decision.DismissAnomalyIDs, []int64{anomalyID}) {
			t.Fatalf("convergence: dismissal decision = %+v, want question %q for item %d and anomaly %d",
				decision, wantQuestion, itemID, anomalyID)
		}
		dataRequireTime(t, "dismissal decision at", decision.At, finalNow)
	}
	checkDismissDecision(dataFindDecision(t, resp.Decisions, dismissDecisionA), dismissedA, itemA, dismissedAText)
	checkDismissDecision(dataFindDecision(t, resp.Decisions, dismissDecisionB), dismissedB, itemB, dismissedBText)

	older := dataFindDecision(t, resp.Decisions, olderAgentDecision)
	if older.Project != dataApp || older.Source != "session" || older.Question != "Which cache should item A use?" ||
		!reflect.DeepEqual(older.Options, []string{"memory", "disk"}) || older.Choice != "memory" ||
		older.Reason != "fits the workload" || older.Undo != "switch to disk" ||
		older.By != "architect-a" || older.CorrectedAt != nil ||
		older.Item == nil || older.Item.ID != itemA ||
		older.Category != "agent" || older.DismissAnomalyIDs == nil || len(older.DismissAnomalyIDs) != 0 {
		t.Fatalf("convergence: older agent decision = %+v, want old fields and category agent", older)
	}
	dataRequireTime(t, "older agent decision at", older.At, start)
	newest := dataFindDecision(t, resp.Decisions, newestAgentDecision)
	if newest.Project != dataApp || newest.Source != "session" || newest.Question != "Which worker should item B use?" ||
		!reflect.DeepEqual(newest.Options, []string{"pool-a", "pool-b"}) || newest.Choice != "pool-a" ||
		newest.Reason != "pool-a is idle" || newest.Undo != "switch back to pool-b" ||
		newest.By != "architect-a" || newest.CorrectedAt != nil ||
		newest.Item == nil || newest.Item.ID != itemB ||
		newest.Category != "agent" || newest.DismissAnomalyIDs == nil || len(newest.DismissAnomalyIDs) != 0 {
		t.Fatalf("convergence: newest agent decision = %+v, want item %d and category agent", newest, itemB)
	}
	dataRequireTime(t, "newest agent decision at", newest.At, newestAgentAt)
	user := dataFindDecision(t, resp.Decisions, userDecision)
	if user.Project != dataApp || user.Source != "user" || user.Question != "Should item A ship now?" ||
		user.Options == nil || len(user.Options) != 0 || user.Choice != "Ship" ||
		user.Reason != "" || user.Undo != "" || user.By != "architect-a" ||
		user.CorrectedAt != nil || user.Item == nil || user.Item.ID != itemA ||
		user.Category != "user" || user.DismissAnomalyIDs == nil || len(user.DismissAnomalyIDs) != 0 {
		t.Fatalf("convergence: user decision = %+v, want user category and old fields", user)
	}
	dataRequireTime(t, "user decision at", user.At, userDecisionAt)

	wantReason := dataAnomalyReasonSummary{
		Reason: "known upstream", Dismissed: 2, Kinds: []string{"content-incorrect", "overdue"},
	}
	want7d := dataAnomalyWindow{
		Raised: 5, Cleared: 1, Dismissed: 2, Recurring: 2,
		ByKind: []dataAnomalyKindSummary{
			{Kind: "content-incorrect", Raised: 1, Dismissed: 1},
			{Kind: "dependency-never-met", Raised: 1, Cleared: 1, Recurring: 1},
			{Kind: "overdue", Raised: 3, Dismissed: 1, Recurring: 1},
		},
		TopDismissReasons: []dataAnomalyReasonSummary{wantReason},
	}
	want30d := dataAnomalyWindow{
		Raised: 6, Cleared: 2, Dismissed: 2, Recurring: 2,
		ByKind: []dataAnomalyKindSummary{
			{Kind: "content-incorrect", Raised: 1, Dismissed: 1},
			{Kind: "dependency-never-met", Raised: 2, Cleared: 2, Recurring: 1},
			{Kind: "overdue", Raised: 3, Dismissed: 1, Recurring: 1},
		},
		TopDismissReasons: []dataAnomalyReasonSummary{wantReason},
	}
	if resp.AnomalySummary.Active != 2 {
		t.Fatalf("convergence: anomaly summary active = %d, want 2", resp.AnomalySummary.Active)
	}
	if !reflect.DeepEqual(resp.AnomalySummary.Windows.Days7, want7d) {
		t.Fatalf("convergence: anomaly summary 7d = %+v, want %+v", resp.AnomalySummary.Windows.Days7, want7d)
	}
	if !reflect.DeepEqual(resp.AnomalySummary.Windows.Days30, want30d) {
		t.Fatalf("convergence: anomaly summary 30d = %+v, want %+v", resp.AnomalySummary.Windows.Days30, want30d)
	}
	if len(resp.AnomalySummary.ImprovementSignals) != 1 {
		t.Fatalf("convergence: improvement signals = %+v, want one", resp.AnomalySummary.ImprovementSignals)
	}
	signal := resp.AnomalySummary.ImprovementSignals[0]
	if signal.Reason != "known upstream" || signal.Dismissed != 2 ||
		!reflect.DeepEqual(signal.Kinds, []string{"content-incorrect", "overdue"}) {
		t.Fatalf("convergence: improvement signal = %+v, want known upstream over two kinds", signal)
	}
	dataRequireTime(t, "improvement signal last_at", signal.LastAt, finalNow)
	wantDetails := []dataAnomalyActiveDetail{
		{
			ID: activeA, Recurrence: 1,
			RelatedDismissReason: "known upstream", RelatedDismissCount: 1,
			ImprovementReason: "known upstream", ImprovementDismissed: 2,
		},
		{
			ID: activeB, Recurrence: 0,
			RelatedDismissReason: "", RelatedDismissCount: 0,
			ImprovementReason: "known upstream", ImprovementDismissed: 2,
		},
	}
	if !reflect.DeepEqual(resp.AnomalySummary.ActiveDetails, wantDetails) {
		t.Fatalf("convergence: active details = %+v, want %+v", resp.AnomalySummary.ActiveDetails, wantDetails)
	}

	replay := replayGet(t, h.URL(), dataApp, start.Add(-time.Minute), finalNow.Add(time.Second))
	if len(replay.Decisions) != 5 || len(replay.Anomalies) != 4 {
		t.Fatalf("convergence: replay decisions=%d anomalies=%d, want 5 and 4", len(replay.Decisions), len(replay.Anomalies))
	}
	findReplayDecision := func(id int64) replayDecisionWire {
		t.Helper()
		for _, decision := range replay.Decisions {
			if decision.ID == id {
				return decision
			}
		}
		t.Fatalf("convergence: replay decision %d not found in %+v", id, replay.Decisions)
		return replayDecisionWire{}
	}
	for _, entry := range []struct {
		id       int64
		question string
		options  []string
		choice   string
		reason   string
		undo     string
		source   string
		at       time.Time
	}{
		{dismissDecisionA, fmt.Sprintf("%d %s", dismissedA, dismissedAText), []string{"Handle", "Do not handle"}, "Do not handle", "known upstream", "No undo is needed after correcting it", "session", finalNow},
		{dismissDecisionB, fmt.Sprintf("%d %s", dismissedB, dismissedBText), []string{"Handle", "Do not handle"}, "Do not handle", "known upstream", "No undo is needed after correcting it", "session", finalNow},
		{olderAgentDecision, "Which cache should item A use?", []string{"memory", "disk"}, "memory", "fits the workload", "switch to disk", "session", start},
		{userDecision, "Should item A ship now?", []string{}, "Ship", "", "", "user", userDecisionAt},
		{newestAgentDecision, "Which worker should item B use?", []string{"pool-a", "pool-b"}, "pool-a", "pool-a is idle", "switch back to pool-b", "session", newestAgentAt},
	} {
		got := findReplayDecision(entry.id)
		if got.Source != entry.source || got.Question != entry.question ||
			!reflect.DeepEqual(got.Options, entry.options) || got.Choice != entry.choice ||
			got.Reason != entry.reason || got.Undo != entry.undo || got.By != "architect-a" ||
			!got.At.Equal(entry.at) || len(got.Corrections) != 0 {
			t.Fatalf("convergence: replay decision = %+v, want old fields for decision %d", got, entry.id)
		}
	}
	findReplayAnomaly := func(id int64) replayAnomalyWire {
		t.Helper()
		for _, anomaly := range replay.Anomalies {
			if anomaly.ID == id {
				return anomaly
			}
		}
		t.Fatalf("convergence: replay anomaly %d not found in %+v", id, replay.Anomalies)
		return replayAnomalyWire{}
	}
	for _, entry := range []struct {
		id         int64
		kind       string
		raisedAt   time.Time
		dismissed  bool
		decisionID int64
	}{
		{dismissedA, "overdue", finalNow.Add(-24 * time.Hour), true, dismissDecisionA},
		{dismissedB, "content-incorrect", finalNow.Add(-2 * time.Hour), true, dismissDecisionB},
		{activeA, "overdue", finalNow.Add(-5 * time.Hour), false, 0},
		{activeB, "overdue", finalNow.Add(-30 * time.Minute), false, 0},
	} {
		got := findReplayAnomaly(entry.id)
		if got.Kind != entry.kind || !got.RaisedAt.Equal(entry.raisedAt) || got.ClearedAt != nil {
			t.Fatalf("convergence: replay anomaly = %+v, want kind %q raised at %s and uncleared", got, entry.kind, entry.raisedAt)
		}
		if entry.dismissed {
			if got.DismissedAt == nil || !got.DismissedAt.Equal(finalNow) ||
				got.DismissReason == nil || *got.DismissReason != "known upstream" ||
				got.DismissDecision == nil || *got.DismissDecision != entry.decisionID {
				t.Fatalf("convergence: replay anomaly = %+v, want dismissed at %s with decision %d", got, finalNow, entry.decisionID)
			}
		} else if got.DismissedAt != nil || got.DismissReason != nil || got.DismissDecision != nil {
			t.Fatalf("convergence: replay active anomaly = %+v, want no dismissal fields", got)
		}
	}

	status, header, _ := pageHTTPGet(t, h.URL()+"/")
	if status != http.StatusOK {
		t.Fatalf("convergence: GET / answered %d, want 200", status)
	}
	const wantCSP = "default-src 'self'; frame-ancestors 'none'"
	if got := header.Get("Content-Security-Policy"); got != wantCSP {
		t.Errorf("convergence: Content-Security-Policy = %q, want %q", got, wantCSP)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("convergence: X-Content-Type-Options = %q, want nosniff", got)
	}

	beforeLedger := string(pageShowRaw(t, architect))
	ctx := browser.New(t, browser.WithManualTimers())
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	requests := pageListenRequests(t, ctx)
	pageInstallScriptOnNewDocument(t, ctx, convergenceObserveFetchScript(false))
	pageNavigate(t, ctx, h.URL()+"/?project="+url.QueryEscape(dataApp))
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageNextFrames(t, ctx)
	convergenceWaitInitialObserveRequests(t, ctx)
	loadedRequests := requests.snapshot()
	if len(loadedRequests) == 0 {
		t.Fatal("convergence: the browser recorded no requests")
	}
	sawDocument, sawDashboard := false, false
	for _, entry := range loadedRequests {
		if entry.Method != http.MethodGet {
			t.Errorf("convergence: initial request %s %s did not use GET", entry.Method, entry.URL)
		}
		parsed, err := url.Parse(entry.URL)
		if err != nil {
			t.Fatalf("convergence: parsing request URL %q: %v", entry.URL, err)
		}
		switch parsed.Path {
		case "/":
			sawDocument = true
		case "/api/v1/dashboard":
			sawDashboard = true
		}
	}
	if !sawDocument || !sawDashboard {
		t.Fatalf("convergence: initial requests missing document=%v dashboard=%v: %+v", sawDocument, sawDashboard, loadedRequests)
	}

	if got := strings.TrimSpace(pageText(t, ctx, "#decisions > h2")); got != "Decisions (5 · 1 user)" {
		t.Errorf("convergence: Decisions heading = %q, want Decisions (5 · 1 user)", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, "#anomalies > h2")); got != "Agent anomalies (active 2 · 7d cleared 1, dismissed 2 · main overdue)" {
		t.Errorf("convergence: Agent anomalies heading = %q", got)
	}
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#needs article.anomaly").length`); n != 0 {
		t.Errorf("convergence: #needs shows %d anomaly cards, want 0", n)
	}

	if !pageEval[bool](t, ctx, `(() => {
		for (const id of ["decisions", "anomalies"]) {
			const toggle = document.querySelector("#" + id + " > h2 > .section-toggle");
			if (!toggle) return false;
			toggle.click();
		}
		return ["decisions", "anomalies"].every((id) => {
			const body = document.getElementById(id + "-body");
			return Boolean(body && !body.hidden && getComputedStyle(body).display !== "none");
		});
	})()`) {
		t.Fatal("convergence: Decisions and Agent anomalies sections did not expand")
	}

	controls := pageEval[struct {
		Role  string `json:"role"`
		Label string `json:"label"`
	}](t, ctx, `(() => {
		const node = document.querySelector("#decisions .decision-controls");
		return { role: node ? (node.getAttribute("role") || "") : "", label: node ? (node.getAttribute("aria-label") || "") : "" };
	})()`)
	if controls.Role != "group" || controls.Label != "Decision categories" {
		t.Errorf("convergence: decision controls semantics = %+v, want group Decision categories", controls)
	}
	buttons := pageEval[[]convergenceFilterButtonView](t, ctx, `Array.from(document.querySelectorAll("#decisions .decision-filter-button")).map((node) => ({
		filter: node.dataset.decisionFilter || "",
		label: (node.textContent || "").trim(),
		pressed: node.getAttribute("aria-pressed") || "",
	}))`)
	wantButtons := []convergenceFilterButtonView{
		{"all", "All", "true"},
		{"user", "User", "false"},
		{"agent", "Agent", "false"},
		{"anomaly_dismissal", "Anomaly dismissals", "false"},
	}
	if !reflect.DeepEqual(buttons, wantButtons) {
		t.Errorf("convergence: decision filter buttons = %+v, want %+v", buttons, wantButtons)
	}
	if got := strings.TrimSpace(pageText(t, ctx, `#decisions .decision-group[data-decision-category="user"] h3`)); got != "User decisions (1)" {
		t.Errorf("convergence: user decision group heading = %q", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, `#decisions .decision-group[data-decision-category="agent"] h3`)); got != "Agent decisions (2)" {
		t.Errorf("convergence: agent decision group heading = %q", got)
	}
	wallRows := pageEval[[]convergenceDecisionRowView](t, ctx, `Array.from(document.querySelectorAll("#decisions .decision-group details.decision-row")).map((row) => ({
		id: row.dataset.id || "",
		category: (row.querySelector(".decision-category")?.dataset.category) || "",
		categoryLabel: ((row.querySelector(".decision-category")?.textContent) || "").trim(),
		source: ((row.querySelector(".decision-source")?.textContent) || "").trim(),
		who: ((row.querySelector(".decision-who")?.textContent) || "").trim(),
		by: ((row.querySelector(".by")?.textContent) || "").trim(),
		at: ((row.querySelector(".at")?.textContent) || "").trim(),
	}))`)
	wantWall := []convergenceDecisionRowView{
		{
			ID: strconv.FormatInt(userDecision, 10), Category: "user", CategoryLabel: "User decision",
			Source: "user", Who: "User", By: "architect-a",
			At: pageLocalTime(t, userDecisionAt, pageBrowserTimezone),
		},
		{
			ID: strconv.FormatInt(newestAgentDecision, 10), Category: "agent", CategoryLabel: "Agent decision",
			Source: "session", Who: "Agent", By: "architect-a",
			At: pageLocalTime(t, newestAgentAt, pageBrowserTimezone),
		},
		{
			ID: strconv.FormatInt(olderAgentDecision, 10), Category: "agent", CategoryLabel: "Agent decision",
			Source: "session", Who: "Agent", By: "architect-a",
			At: pageLocalTime(t, start, pageBrowserTimezone),
		},
	}
	if !reflect.DeepEqual(wallRows, wantWall) {
		t.Errorf("convergence: decision wall rows = %+v, want %+v", wallRows, wantWall)
	}

	foldSummary := strings.TrimSpace(pageText(t, ctx, "#decisions details.decision-dismissals-fold > summary"))
	if foldSummary != "Anomaly dismissals: 2 decisions · 2 anomalies" {
		t.Errorf("convergence: dismissal fold summary = %q", foldSummary)
	}
	if pageEval[bool](t, ctx, `Boolean(document.querySelector("#decisions details.decision-dismissals-fold")?.open)`) {
		t.Error("convergence: dismissal fold should start collapsed")
	}
	foldRows := pageEval[[]convergenceDecisionRowView](t, ctx, `Array.from(document.querySelectorAll("#decisions details.decision-dismissals-fold details.decision-row")).map((row) => ({
		id: row.dataset.id || "",
		category: (row.querySelector(".decision-category")?.dataset.category) || "",
		categoryLabel: ((row.querySelector(".decision-category")?.textContent) || "").trim(),
		source: ((row.querySelector(".decision-source")?.textContent) || "").trim(),
		who: ((row.querySelector(".decision-who")?.textContent) || "").trim(),
		by: ((row.querySelector(".by")?.textContent) || "").trim(),
		at: ((row.querySelector(".at")?.textContent) || "").trim(),
	}))`)
	wantFoldRows := []convergenceDecisionRowView{
		{
			ID: strconv.FormatInt(firstDismissDecision, 10), Category: "anomaly_dismissal",
			CategoryLabel: "Anomaly dismissal", Source: "session", Who: "Agent",
			By: "architect-a", At: pageLocalTime(t, finalNow, pageBrowserTimezone),
		},
		{
			ID: strconv.FormatInt(secondDismissDecision, 10), Category: "anomaly_dismissal",
			CategoryLabel: "Anomaly dismissal", Source: "session", Who: "Agent",
			By: "architect-a", At: pageLocalTime(t, finalNow, pageBrowserTimezone),
		},
	}
	if !reflect.DeepEqual(foldRows, wantFoldRows) {
		t.Errorf("convergence: dismissal fold rows = %+v, want %+v", foldRows, wantFoldRows)
	}

	openDecisionRow := func(selector string) {
		t.Helper()
		if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
			const row = document.querySelector(%s);
			const summary = row ? row.querySelector(":scope > summary") : null;
			if (!row || !summary) return false;
			summary.click();
			return row.open;
		})()`, pageJS(selector))) {
			t.Fatalf("convergence: decision row %s did not open", selector)
		}
	}
	decisionLabels := func(selector string) string {
		t.Helper()
		labels := pageEval[[]string](t, ctx, fmt.Sprintf(
			`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
			pageJS(selector+" dt"),
		))
		return strings.Join(labels, "|")
	}
	userRowSelector := fmt.Sprintf(`#decisions details[data-key="decision:example/app:%d"]`, userDecision)
	openDecisionRow(userRowSelector)
	if got := decisionLabels(userRowSelector); got != "Item" {
		t.Errorf("convergence: user decision labels = %q, want Item", got)
	}
	if pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const row = document.querySelector(%s);
		return Boolean(row && !row.querySelector("dd.options-wrap") && !row.querySelector("dd.reason") && !row.querySelector("dd.undo"));
	})()`, pageJS(userRowSelector))) == false {
		t.Error("convergence: user decision should hide empty options, reason and undo")
	}
	userText := pageText(t, ctx, userRowSelector)
	for _, want := range []string{
		"Should item A ship now?", "User decision", "source user", "decided by User",
		"recorded by architect-a", fmt.Sprintf("Unit %d anomaly item A", itemA),
	} {
		if !strings.Contains(userText, want) {
			t.Errorf("convergence: user decision row = %q, want %q", userText, want)
		}
	}
	newestRowSelector := fmt.Sprintf(`#decisions details[data-key="decision:example/app:%d"]`, newestAgentDecision)
	openDecisionRow(newestRowSelector)
	if got := decisionLabels(newestRowSelector); got != "Options|Reason|How to undo|Item" {
		t.Errorf("convergence: agent decision labels = %q, want Options|Reason|How to undo|Item", got)
	}
	newestText := pageText(t, ctx, newestRowSelector)
	for _, want := range []string{
		"Which worker should item B use?", "Agent decision", "source session", "decided by Agent",
		"recorded by architect-a", "pool-a", "pool-b", "pool-a is idle", "switch back to pool-b",
		fmt.Sprintf("Unit %d anomaly item B", itemB),
	} {
		if !strings.Contains(newestText, want) {
			t.Errorf("convergence: newest agent decision row = %q, want %q", newestText, want)
		}
	}

	filterState := func() convergenceFilterState {
		t.Helper()
		return pageEval[convergenceFilterState](t, ctx, `(() => {
			const section = document.getElementById("decisions");
			const fold = section.querySelector("details.decision-dismissals-fold");
			return {
				pressed: Array.from(section.querySelectorAll(".decision-filter-button[data-decision-filter]"))
					.map((node) => node.getAttribute("aria-pressed") || ""),
				userHidden: Boolean(section.querySelector('.decision-group[data-decision-category="user"]')?.hidden),
				agentHidden: Boolean(section.querySelector('.decision-group[data-decision-category="agent"]')?.hidden),
				foldHidden: Boolean(fold?.hidden),
				foldOpen: Boolean(fold?.open),
			};
		})()`)
	}
	clickFilter := func(filter string) convergenceFilterState {
		t.Helper()
		if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
			const button = document.querySelector(%s);
			if (!button) return false;
			button.click();
			return button.getAttribute("aria-pressed") === "true";
		})()`, pageJS(fmt.Sprintf(`#decisions .decision-filter-button[data-decision-filter="%s"]`, filter)))) {
			t.Fatalf("convergence: decision filter %q did not become pressed", filter)
		}
		return filterState()
	}
	if got := filterState(); !reflect.DeepEqual(got, convergenceFilterState{
		Pressed: []string{"true", "false", "false", "false"},
	}) {
		t.Errorf("convergence: initial decision filter state = %+v", got)
	}
	if got := clickFilter("user"); !reflect.DeepEqual(got, convergenceFilterState{
		Pressed: []string{"false", "true", "false", "false"}, UserHidden: false, AgentHidden: true, FoldHidden: true,
	}) {
		t.Errorf("convergence: User filter state = %+v", got)
	}
	if got := clickFilter("agent"); !reflect.DeepEqual(got, convergenceFilterState{
		Pressed: []string{"false", "false", "true", "false"}, UserHidden: true, AgentHidden: false, FoldHidden: true,
	}) {
		t.Errorf("convergence: Agent filter state = %+v", got)
	}
	if got := clickFilter("anomaly_dismissal"); !reflect.DeepEqual(got, convergenceFilterState{
		Pressed: []string{"false", "false", "false", "true"}, UserHidden: true, AgentHidden: true, FoldHidden: false, FoldOpen: true,
	}) {
		t.Errorf("convergence: Anomaly dismissals filter state = %+v", got)
	}

	batchSelector := fmt.Sprintf(`#decisions details[data-key="decision-batch:%d,%d"]`, firstDismissDecision, secondDismissDecision)
	batchSummary := strings.TrimSpace(pageText(t, ctx, batchSelector+" > summary"))
	wantBatchSummary := fmt.Sprintf("2 decisions · 2 anomalies · known upstream · %s", pageLocalTime(t, finalNow, pageBrowserTimezone))
	if batchSummary != wantBatchSummary {
		t.Errorf("convergence: dismissal batch summary = %q, want %q", batchSummary, wantBatchSummary)
	}
	if pageEval[bool](t, ctx, fmt.Sprintf(`Boolean(document.querySelector(%s)?.open)`, pageJS(batchSelector))) {
		t.Error("convergence: dismissal batch should start collapsed")
	}
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const batch = document.querySelector(%s);
		const summary = batch ? batch.querySelector(":scope > summary") : null;
		if (!batch || !summary) return false;
		summary.click();
		return batch.open;
	})()`, pageJS(batchSelector))) {
		t.Fatal("convergence: dismissal batch did not open")
	}
	batchRows := pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((row) => row.dataset.id || "")`,
		pageJS(batchSelector+" details.decision-row"),
	))
	wantBatchRows := []string{strconv.FormatInt(firstDismissDecision, 10), strconv.FormatInt(secondDismissDecision, 10)}
	if !reflect.DeepEqual(batchRows, wantBatchRows) {
		t.Errorf("convergence: batch row IDs = %v, want %v", batchRows, wantBatchRows)
	}
	for _, entry := range []struct {
		decisionID int64
		anomalyID  int64
		itemID     int64
		text       string
		title      string
	}{
		{dismissDecisionA, dismissedA, itemA, dismissedAText, "anomaly item A"},
		{dismissDecisionB, dismissedB, itemB, dismissedBText, "anomaly item B"},
	} {
		rowSelector := fmt.Sprintf(`#decisions details[data-key="decision:example/app:%d"]`, entry.decisionID)
		openDecisionRow(rowSelector)
		if got := decisionLabels(rowSelector); got != "Options|Reason|How to undo|Item" {
			t.Errorf("convergence: dismissal decision labels = %q, want Options|Reason|How to undo|Item", got)
		}
		options := pageEval[[]string](t, ctx, fmt.Sprintf(
			`Array.from(document.querySelectorAll(%s)).map((node) => (node.textContent || "").trim())`,
			pageJS(rowSelector+" dd.options-wrap li.option"),
		))
		if !reflect.DeepEqual(options, []string{"Handle", "Do not handle"}) {
			t.Errorf("convergence: dismissal decision options = %v, want [Handle Do not handle]", options)
		}
		row := pageText(t, ctx, rowSelector)
		wantQuestion := fmt.Sprintf("%d %s", entry.anomalyID, entry.text)
		for _, want := range []string{
			wantQuestion, "Do not handle", "known upstream", "No undo is needed after correcting it",
			fmt.Sprintf("Unit %d %s", entry.itemID, entry.title), "Anomaly dismissal",
		} {
			if !strings.Contains(row, want) {
				t.Errorf("convergence: dismissal decision row = %q, want %q", row, want)
			}
		}
	}
	if got := clickFilter("all"); !reflect.DeepEqual(got, convergenceFilterState{
		Pressed: []string{"true", "false", "false", "false"}, FoldOpen: true,
	}) {
		t.Errorf("convergence: All filter state = %+v", got)
	}

	const wantNote = "These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up."
	if got := strings.TrimSpace(pageText(t, ctx, "#anomalies .anomalies-note")); got != wantNote {
		t.Errorf("convergence: anomalies note = %q, want %q", got, wantNote)
	}
	if got := strings.TrimSpace(pageText(t, ctx, "#anomalies .anomaly-summary-title")); got != "Convergence" {
		t.Errorf("convergence: anomaly summary title = %q, want Convergence", got)
	}
	windows := pageEval[[]convergenceWindowView](t, ctx, `Array.from(document.querySelectorAll("#anomalies .anomaly-window")).map((node) => ({
		window: node.dataset.window || "",
		raised: ((node.querySelector(".window-raised")?.textContent) || "").trim(),
		cleared: ((node.querySelector(".window-cleared")?.textContent) || "").trim(),
		dismissed: ((node.querySelector(".window-dismissed")?.textContent) || "").trim(),
		recurring: ((node.querySelector(".window-recurring")?.textContent) || "").trim(),
		kinds: Array.from(node.querySelectorAll(".kind-row")).map((row) => ({
			kind: row.dataset.kind || "",
			values: ((row.querySelector(".kind-values")?.textContent) || "").trim(),
		})),
		reasons: Array.from(node.querySelectorAll(".top-reason")).map((item) => (item.textContent || "").trim()),
	}))`)
	wantWindows := []convergenceWindowView{
		{
			Window: "7d", Raised: "5", Cleared: "1", Dismissed: "2", Recurring: "2",
			Kinds: []convergenceWindowKindView{
				{"content-incorrect", "Raised 1 · Cleared 0 · Dismissed 1 · Recurring 0"},
				{"dependency-never-met", "Raised 1 · Cleared 1 · Dismissed 0 · Recurring 1"},
				{"overdue", "Raised 3 · Cleared 0 · Dismissed 1 · Recurring 1"},
			},
			Reasons: []string{"known upstream (2)"},
		},
		{
			Window: "30d", Raised: "6", Cleared: "2", Dismissed: "2", Recurring: "2",
			Kinds: []convergenceWindowKindView{
				{"content-incorrect", "Raised 1 · Cleared 0 · Dismissed 1 · Recurring 0"},
				{"dependency-never-met", "Raised 2 · Cleared 2 · Dismissed 0 · Recurring 1"},
				{"overdue", "Raised 3 · Cleared 0 · Dismissed 1 · Recurring 1"},
			},
			Reasons: []string{"known upstream (2)"},
		},
	}
	if !reflect.DeepEqual(windows, wantWindows) {
		t.Errorf("convergence: convergence windows = %+v, want %+v", windows, wantWindows)
	}
	if got := strings.TrimSpace(pageText(t, ctx, "#anomalies .improvement-signal")); got != `Reason "known upstream": 2 dismissals (reported content incorrect, overdue)` {
		t.Errorf("convergence: improvement signal = %q", got)
	}
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#anomalies .improvement-none").length`); n != 0 {
		t.Errorf("convergence: rendered %d empty improvement notes, want 0", n)
	}

	groups := pageEval[[]convergenceGroupView](t, ctx, `Array.from(document.querySelectorAll("#anomalies details.anomaly-group")).map((group) => {
		const summary = group.querySelector(":scope > summary.anomaly-group-summary");
		return {
			key: group.dataset.key || "",
			summary: summary ? ((summary.textContent || "").trim()) : "",
			count: ((group.querySelector(":scope > summary .anomaly-group-count")?.textContent) || "").trim(),
			recipients: ((group.querySelector(":scope > summary .anomaly-group-recipients")?.textContent) || "").trim(),
			age: ((group.querySelector(":scope > summary .anomaly-group-age")?.textContent) || "").trim(),
			open: group.open,
		};
	})`)
	const (
		assignedGroupKey   = "anomaly-group:example/app:overdue:engineer-1"
		unassignedGroupKey = "anomaly-group:example/app:overdue:unassigned"
	)
	if len(groups) != 2 {
		t.Fatalf("convergence: anomaly groups = %+v, want 2", groups)
	}
	if groups[0].Key != assignedGroupKey || groups[0].Open || groups[0].Count != "1 active" ||
		groups[0].Recipients != "Handled by engineer-1" || groups[0].Age != "oldest aging" ||
		!strings.Contains(groups[0].Summary, "example/app") || !strings.Contains(groups[0].Summary, "Anomaly: overdue") {
		t.Errorf("convergence: assigned anomaly group = %+v", groups[0])
	}
	if groups[1].Key != unassignedGroupKey || groups[1].Open || groups[1].Count != "1 active" ||
		groups[1].Recipients != "Unassigned" || groups[1].Age != "oldest fresh" ||
		!strings.Contains(groups[1].Summary, "Anomaly: overdue") {
		t.Errorf("convergence: unassigned anomaly group = %+v", groups[1])
	}
	if !pageEval[bool](t, ctx, `(() => {
		const groups = Array.from(document.querySelectorAll("#anomalies details.anomaly-group"));
		if (groups.length !== 2) return false;
		for (const group of groups) {
			const summary = group.querySelector(":scope > summary.anomaly-group-summary");
			if (!summary) return false;
			summary.click();
		}
		return groups.every((group) => {
			const summary = group.querySelector(":scope > summary.anomaly-group-summary");
			return Boolean(group.open && summary && summary.getClientRects().length > 0 &&
				group.querySelector("article.anomaly")?.getClientRects().length > 0);
		});
	})()`) {
		t.Fatal("convergence: anomaly groups did not open")
	}

	engineerResp := dataFindSession(t, resp.Sessions, "engineer-1")
	if engineerResp.LastRecorded == nil {
		t.Fatal("convergence: engineer-1 has no last_recorded")
	}
	dataRequireTime(t, "engineer-1 last_recorded", *engineerResp.LastRecorded, start)
	wantAnomalyLabels := "Item|Handled by|Last recorded|Discovered|Age grade|Next step|Close when|Recurrence|Related dismiss reason|Improvement tracker"
	assignedCard := fmt.Sprintf(`#anomalies details[data-key="%s"] article.anomaly`, assignedGroupKey)
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.dataset.id || ""`, pageJS(assignedCard))); got != strconv.FormatInt(activeA, 10) {
		t.Errorf("convergence: assigned card ID = %q, want %d", got, activeA)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.dataset.project || ""`, pageJS(assignedCard))); got != dataApp {
		t.Errorf("convergence: assigned card project = %q, want %q", got, dataApp)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.dataset.anomalyIds || ""`, pageJS(assignedCard))); got != strconv.FormatInt(activeA, 10) {
		t.Errorf("convergence: assigned card anomaly IDs = %q, want %d", got, activeA)
	}
	if got := decisionLabels(assignedCard); got != wantAnomalyLabels {
		t.Errorf("convergence: assigned anomaly labels = %q, want %q", got, wantAnomalyLabels)
	}
	if n := pageEval[int](t, ctx, fmt.Sprintf(`document.querySelectorAll(%s).length`, pageJS(assignedCard+" .unassigned-marker"))); n != 0 {
		t.Errorf("convergence: assigned anomaly has %d unassigned markers, want 0", n)
	}
	assignedText := pageText(t, ctx, assignedCard)
	wantLastRecorded := fmt.Sprintf("engineer-1: %s", pageLocalTime(t, *engineerResp.LastRecorded, pageBrowserTimezone))
	for _, want := range []string{
		"Anomaly: overdue", activeAText, "Active, handled by session",
		"engineer-1", wantLastRecorded, "discovered 6 hours ago", "aging",
		"Complete the expected event or report the blocker.",
		"The expected event is recorded or the item ends.",
		"Recurred 1 time", "known upstream (1 dismissal)",
		`Rule improvement candidate: reason "known upstream" dismissed 2 times`,
		fmt.Sprintf("Unit %d anomaly item A", itemA),
	} {
		if !strings.Contains(assignedText, want) {
			t.Errorf("convergence: assigned anomaly card = %q, want %q", assignedText, want)
		}
	}
	if got := strings.TrimSpace(pageText(t, ctx, assignedCard+" dd.age-grade")); got != "aging" {
		t.Errorf("convergence: assigned anomaly age grade = %q, want aging", got)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.dataset.age || ""`, pageJS(assignedCard+" dd.age-grade"))); got != "aging" {
		t.Errorf("convergence: assigned anomaly age attribute = %q, want aging", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, assignedCard+" dd.recipients")); got != "engineer-1" {
		t.Errorf("convergence: assigned anomaly handled by = %q, want engineer-1", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, assignedCard+" dd.last-recorded")); got != wantLastRecorded {
		t.Errorf("convergence: assigned anomaly last recorded = %q, want %q", got, wantLastRecorded)
	}
	if got := strings.TrimSpace(pageText(t, ctx, assignedCard+" dd.recurrence")); got != "Recurred 1 time" {
		t.Errorf("convergence: assigned anomaly recurrence = %q, want Recurred 1 time", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, assignedCard+" dd.related-dismiss-reason")); got != "known upstream (1 dismissal)" {
		t.Errorf("convergence: assigned anomaly related dismiss = %q", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, assignedCard+" dd.improvement-tracker")); got != `Rule improvement candidate: reason "known upstream" dismissed 2 times` {
		t.Errorf("convergence: assigned anomaly improvement tracker = %q", got)
	}

	unassignedCard := fmt.Sprintf(`#anomalies details[data-key="%s"] article.anomaly`, unassignedGroupKey)
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.dataset.id || ""`, pageJS(unassignedCard))); got != strconv.FormatInt(activeB, 10) {
		t.Errorf("convergence: unassigned card ID = %q, want %d", got, activeB)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.dataset.project || ""`, pageJS(unassignedCard))); got != dataApp {
		t.Errorf("convergence: unassigned card project = %q, want %q", got, dataApp)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.dataset.anomalyIds || ""`, pageJS(unassignedCard))); got != strconv.FormatInt(activeB, 10) {
		t.Errorf("convergence: unassigned card anomaly IDs = %q, want %d", got, activeB)
	}
	if got := decisionLabels(unassignedCard); got != wantAnomalyLabels {
		t.Errorf("convergence: unassigned anomaly labels = %q, want %q", got, wantAnomalyLabels)
	}
	if got := strings.TrimSpace(pageText(t, ctx, unassignedCard+" .agent-status")); got != "Active, no session assigned yet" {
		t.Errorf("convergence: unassigned anomaly status = %q", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, unassignedCard+" .unassigned-marker")); got != "Unassigned" {
		t.Errorf("convergence: unassigned marker = %q, want Unassigned", got)
	}
	unassignedText := pageText(t, ctx, unassignedCard)
	for _, want := range []string{
		"Anomaly: overdue", activeBText, "Active, no session assigned yet",
		"discovered 40 minutes ago", "fresh",
		"Assign an owner or assignee session to handle it.",
		"The expected event is recorded or the item ends.",
		"First occurrence", "None",
		`Rule improvement candidate: reason "known upstream" dismissed 2 times`,
		fmt.Sprintf("Unit %d anomaly item B", itemB),
	} {
		if !strings.Contains(unassignedText, want) {
			t.Errorf("convergence: unassigned anomaly card = %q, want %q", unassignedText, want)
		}
	}
	if got := strings.TrimSpace(pageText(t, ctx, unassignedCard+" dd.age-grade")); got != "fresh" {
		t.Errorf("convergence: unassigned anomaly age grade = %q, want fresh", got)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.dataset.age || ""`, pageJS(unassignedCard+" dd.age-grade"))); got != "fresh" {
		t.Errorf("convergence: unassigned anomaly age attribute = %q, want fresh", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, unassignedCard+" dd.recipients")); got != "None" {
		t.Errorf("convergence: unassigned anomaly handled by = %q, want None", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, unassignedCard+" dd.last-recorded")); got != "None" {
		t.Errorf("convergence: unassigned anomaly last recorded = %q, want None", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, unassignedCard+" dd.recurrence")); got != "First occurrence" {
		t.Errorf("convergence: unassigned anomaly recurrence = %q, want First occurrence", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, unassignedCard+" dd.related-dismiss-reason")); got != "None" {
		t.Errorf("convergence: unassigned anomaly related dismiss = %q, want None", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, unassignedCard+" dd.improvement-tracker")); got != `Rule improvement candidate: reason "known upstream" dismissed 2 times` {
		t.Errorf("convergence: unassigned anomaly improvement tracker = %q", got)
	}

	finalRequests := requests.snapshot()
	if len(finalRequests) != len(loadedRequests) {
		t.Errorf("convergence: page interactions sent %d new requests: %+v", len(finalRequests)-len(loadedRequests), finalRequests[len(loadedRequests):])
	}
	for _, entry := range finalRequests {
		if entry.Method != http.MethodGet {
			t.Errorf("convergence: request %s %s did not use GET", entry.Method, entry.URL)
		}
	}
	h.Settle()
	if afterLedger := string(pageShowRaw(t, architect)); afterLedger != beforeLedger {
		t.Fatalf("convergence: ledger.show changed after page interactions\nbefore: %s\nafter: %s", beforeLedger, afterLedger)
	}
}

// TestPageConvergenceDelayedInitialObserveRefresh checks that interactions are
// not charged for the initial fleet and report observe requests when they start
// after the page reaches status ok.
func TestPageConvergenceDelayedInitialObserveRefresh(t *testing.T) {
	h := pageStartHarness(t)
	architect := h.Session(pageProject, "architect-a")
	engineer := h.Session(pageProject, "engineer-1")
	unit := pageCreateUnit(t, architect, "delayed observe unit")
	pageRecordEvents(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	pageRecordEvents(t, engineer, "started", []int64{unit}, nil)
	h.Settle()

	ctx := browser.New(t, browser.WithManualTimers())
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	requests := pageListenRequests(t, ctx)
	pageInstallScriptOnNewDocument(t, ctx, convergenceObserveFetchScript(true))
	pageNavigate(t, ctx, h.URL()+"/?project="+url.QueryEscape(pageProject))
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	pageNextFrames(t, ctx)

	pageWait(t, ctx, 10*time.Second, "initial observe requests queued behind fixture gate", `(() => {
  const state = globalThis.__devflowConvergenceObserveFetch;
  return Boolean(state && state.trains.queued === 1 && state.report.queued === 1);
})()`)
	queued := convergenceObserveFetch(t, ctx)
	if queued.Trains.Started != 0 || queued.Report.Started != 0 || queued.Trains.Settled != 0 || queued.Report.Settled != 0 {
		t.Fatalf("convergence: delayed observe requests started before release: %+v", queued)
	}
	observeCounts := func(entries []pageRequest) (trains, report int) {
		for _, entry := range entries {
			parsed, err := url.Parse(entry.URL)
			if err != nil {
				t.Fatalf("convergence: parsing request URL %q: %v", entry.URL, err)
			}
			switch parsed.Path {
			case "/api/v1/observe/trains":
				trains++
			case "/api/v1/observe/report":
				report++
			}
		}
		return trains, report
	}
	if trains, report := observeCounts(requests.snapshot()); trains != 0 || report != 0 {
		t.Fatalf("convergence: delayed observe requests were sent before release: trains=%d report=%d", trains, report)
	}

	if !pageEval[bool](t, ctx, `(() => { globalThis.__devflowConvergenceObserveRelease(); return true; })()`) {
		t.Fatal("convergence: releasing delayed observe requests failed")
	}
	convergenceWaitInitialObserveRequests(t, ctx)
	loadedRequests := requests.snapshot()
	if trains, report := observeCounts(loadedRequests); trains != 1 || report != 1 {
		t.Fatalf("convergence: baseline captured before delayed observe refresh settled: trains=%d report=%d", trains, report)
	}

	if !pageEval[bool](t, ctx, `(() => {
  const toggle = document.querySelector("#decisions > h2 > .section-toggle");
  if (!toggle) return false;
  toggle.click();
  return true;
})()`) {
		t.Fatal("convergence: cannot click decisions toggle")
	}
	pageNextFrames(t, ctx)
	finalRequests := requests.snapshot()
	if len(finalRequests) != len(loadedRequests) {
		t.Errorf("convergence: page interactions sent %d new requests: %+v", len(finalRequests)-len(loadedRequests), finalRequests[len(loadedRequests):])
	}
}
