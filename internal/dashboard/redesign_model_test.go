package dashboard

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type redesignModelCheckResult struct {
	Failures []string `json:"failures"`
	Checks   int      `json:"checks"`
}

// openRedesignModelTestPage serves the embedded web files from a blank page so
// model tests can import modules without creating view DOM or sending API
// requests.
func openRedesignModelTestPage(t *testing.T, timezone string) context.Context {
	t.Helper()
	files := http.FileServerFS(WebFS())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/blank" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><html lang=\"en\"><body></body></html>")
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	ctx := browser.New(t)
	setHomepageBrowserTimezone(t, ctx, timezone)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/blank")); err != nil {
		t.Fatalf("failed to open blank model page: %v", err)
	}
	return ctx
}

func evaluateRedesignModelChecks(t *testing.T, ctx context.Context, body string) {
	t.Helper()
	const prefix = `(async () => {
  const failures = [];
  let checks = 0;
  const check = (condition, message) => {
    checks += 1;
    if (!condition) failures.push(message);
  };
  const eq = (actual, expected, message) => {
    checks += 1;
    const a = JSON.stringify(actual);
    const b = JSON.stringify(expected);
    if (a !== b) failures.push(message + ": got " + a + ", expected " + b);
  };
  const trainsMod = await import("/trains.js");
  const trainsLoader = await import("/redesign/trains-loader.js");
  await trainsLoader.loadTrains();
  const mod = await import("/redesign/model.js");
`
	const suffix = `
  return { failures: failures, checks: checks };
})()`
	got := homepageEval[redesignModelCheckResult](t, ctx, prefix+body+suffix)
	if len(got.Failures) != 0 {
		t.Errorf("model checks failed (%d of %d):\n%s", len(got.Failures), got.Checks, strings.Join(got.Failures, "\n"))
	}
	if got.Checks == 0 {
		t.Error("model test evaluated zero checks")
	}
}

const redesignModelFixtureJS = `
const nowIso = "2026-12-20T12:00:00Z";
const nowMs = Date.parse(nowIso);
const iso = (seconds) => new Date(nowMs + seconds * 1000).toISOString();
const mkItem = (id, kind, status, project) => ({
  id: id,
  kind: kind,
  title: kind + " " + id,
  issue: project + "#" + id,
  status: status,
});
const mkUnit = (project, id, status, extra) => {
  const x = extra || {};
  return {
    project: project,
    item: mkItem(id, "unit", status, project),
    session: x.session === undefined ? "engineer" : x.session,
    session_role: x.role === undefined ? "assignee" : x.role,
    status_at: x.status_at === undefined ? iso(-7200) : x.status_at,
    usual_seconds: x.usual_seconds === undefined ? null : x.usual_seconds,
    usual_count: x.usual_count === undefined ? 0 : x.usual_count,
    blocked: x.blocked === undefined ? [] : x.blocked,
    waits: x.waits === undefined ? [] : x.waits,
  };
};
const mkDep = (project, id, status) => ({
  kind: "dependency",
  text: "waiting for Unit " + id,
  until: "landed",
  item: mkItem(id, "unit", status || "In progress", project),
});
const mkPending = (text) => ({ kind: "pending", text: text, item: null });
const taskItem1 = mkItem(1, "task", "In progress", "example/app");
const u110 = mkUnit("example/app", 110, "Dispatched", { blocked: [mkDep("example/app", 111)] });
const u111 = mkUnit("example/app", 111, "In progress");
const u112 = mkUnit("example/app", 112, "Dispatched", { blocked: [mkDep("example/app", 110)] });
const u113 = mkUnit("example/app", 113, "Dispatched", { blocked: [mkDep("example/app", 999)] });
const u114 = mkUnit("example/app", 114, "Dispatched", { blocked: [mkDep("example/app", 115)] });
const u115 = mkUnit("example/app", 115, "Dispatched", { blocked: [mkDep("example/app", 114)] });
const u116 = mkUnit("example/app", 116, "Dispatched", { blocked: [mkDep("example/web", 201)] });
const u105 = mkUnit("example/app", 105, "Landed", { status_at: iso(-10000) });
const u106 = mkUnit("example/app", 106, "Completed", { status_at: iso(-20000) });
const u107 = mkUnit("example/app", 107, "Withdrawn", { status_at: iso(-30000) });
const taskAll = [u110, u111, u112, u113, u114, u115, u116, u105, u106, u107];
const p2u201 = mkUnit("example/web", 201, "In progress", { session: "webber" });
const waitP1 = {
  project: "example/app", id: 7, kind: "answer", waited_session: "architect",
  waited_item: null, reason: "which?", started_at: iso(-600), work_item: null,
};
const taskWait = {
  project: "example/app", id: 8, kind: "answer", waited_session: "architect",
  waited_item: null, reason: "task wait", started_at: iso(-900), work_item: null,
};
const task1 = {
  project: "example/app",
  item: taskItem1,
  owner: "architect",
  summary: "10 units",
  waits: [taskWait],
  units: [u110, u111, u112, u113, u114, u115, u116],
  all_units: taskAll,
  total_units: taskAll.length,
  landed_units: 1,
};
const u102 = mkUnit("example/app", 102, "In progress", { usual_seconds: 60, usual_count: 5, status_at: iso(-300), session: "eng2" });
const u103 = mkUnit("example/app", 103, "In progress", { usual_seconds: 60, usual_count: 5, status_at: iso(-299) });
const u104 = mkUnit("example/app", 104, "In progress", { usual_seconds: 60, usual_count: 5, status_at: iso(-600), blocked: [mkPending("Waiting for a decision: x")] });
const u117 = mkUnit("example/app", 117, "Dispatched");
const u118 = mkUnit("example/app", 118, "Created", { blocked: [mkPending("Waiting for a decision: y")] });
const u119 = mkUnit("example/app", 119, "Mystery", { status_at: iso(-50) });
const u120 = mkUnit("example/app", 120, "Returned");
const u121 = mkUnit("example/app", 121, "Unboarded");
const u122 = mkUnit("example/app", 122, "In progress", { status_at: iso(-600) });
const waiting1 = { project: "example/app", id: 1, kind: "decision", question: "q1", context: "c1", options: ["a"], recommendation: "r", raised_by: "eng", raised_at: iso(-7200), item: null };
const waiting2 = { project: "example/app", id: 2, kind: "decision", question: "q2", context: "", options: [], recommendation: "", raised_by: "eng", raised_at: iso(-3600), item: null };
const waiting3 = { project: "example/web", id: 3, kind: "blocker", question: "q3", context: "", options: [], recommendation: "", raised_by: "eng", raised_at: iso(-1800), item: null };
const anomalySummary = {
  active: 5,
  windows: {
    "7d": { raised: 1, cleared: 0, dismissed: 0, recurring: 0, by_kind: [], top_dismiss_reasons: [] },
    "30d": { raised: 2, cleared: 0, dismissed: 0, recurring: 0, by_kind: [], top_dismiss_reasons: [] },
  },
  improvement_signals: [],
  active_details: [
    { id: 1, recurrence: 2, related_dismiss_reason: "why", related_dismiss_count: 1, improvement_reason: "", improvement_dismissed: 0 },
    { id: 4, recurrence: 5, related_dismiss_reason: "", related_dismiss_count: 0, improvement_reason: "", improvement_dismissed: 0 },
  ],
};
const anomalies = [
  { project: "example/app", id: 1, kind: "issue-unrecorded", item: null, text: "a1", since: iso(-7200), recipients: ["z", "a", null] },
  { project: "example/app", id: 2, kind: "issue-unrecorded", item: null, text: "a2", since: iso(-1800), recipients: ["a", "z"] },
  { project: "example/app", id: 3, kind: "overdue", item: null, text: "a3", since: iso(-90000), recipients: [] },
  { project: "example/app", id: 4, kind: "overdue", item: null, text: "a4", since: iso(-93600), recipients: ["bot"] },
  { project: "example/app", id: 5, kind: "ref-left-behind", item: null, text: "a5", since: "bad", recipients: ["bot"] },
  { project: "example/web", id: 6, kind: "issue-unrecorded", item: null, text: "a6", since: iso(-600), recipients: [] },
];
const mkDecision = (project, id, source, at, extra) => {
  const x = extra || {};
  const decision = {
    project: project, id: id, source: source, question: "question " + id,
    options: ["x"], choice: "yes", reason: "why", undo: "none",
    by: "architect", at: at, corrected_at: null, item: null, dismiss_anomaly_ids: [],
  };
  for (const key of Object.keys(x)) decision[key] = x[key];
  return decision;
};
const decisions = [
  mkDecision("example/app", 1, "user", iso(-3000)),
  mkDecision("example/app", 2, "agent", iso(-2400)),
  mkDecision("example/web", 3, "agent", iso(-1800), { category: "anomaly_dismissal", dismiss_anomaly_ids: [1] }),
  mkDecision("example/app", 4, "agent", iso(-1200), { category: "anomaly_dismissal", dismiss_anomaly_ids: [2] }),
  mkDecision("example/app", 5, "user", iso(-600), { category: "bogus" }),
];
const stats = [
  { project: "example/app", mark: "app", phases: [] },
  { project: "example/web", mark: "web", phases: [] },
];
const finished = [
  { project: "example/app", item: mkItem(2010, "unit", "Landed", "example/app"), ended_at: iso(-3600), task: taskItem1, session: "eng1" },
  { project: "example/app", item: mkItem(2011, "unit", "Landed", "example/app"), ended_at: iso(-7200), task: null },
  { project: "example/web", item: mkItem(2012, "unit", "Withdrawn", "example/web"), ended_at: iso(-1800), task: null },
  { project: "example/app", item: mkItem(1, "task", "Completed", "example/app"), ended_at: iso(-10800), task: null },
  { project: "example/app", item: mkItem(2013, "unit", "Landed", "example/app"), ended_at: "bad", task: null },
];
const brief = (project, item) => ({ project: project, item: item });
const sessions = [
  {
    name: "engineer", owner_units: [brief("example/app", u117.item)],
    assignee_units: [brief("example/app", u102.item), brief("example/web", p2u201.item)],
    waits: [], last_recorded: null, registered_at: iso(-7200), last_received: iso(-60),
    no_telemetry_received: false, last_queried_at: null, wake: "ineffective",
    unread: 2, oldest_unread_at: iso(-900), oldest_unoffered_at: null,
  },
  {
    name: "architect", owner_units: [brief("example/app", u120.item)], assignee_units: [],
    waits: [waitP1], last_recorded: iso(-600), registered_at: iso(-3600), last_received: null,
    no_telemetry_received: true, last_queried_at: iso(-120), wake: "peers",
    unread: 1, oldest_unread_at: iso(-720), oldest_unoffered_at: iso(-720),
  },
  {
    name: "quiet", owner_units: [], assignee_units: [], waits: [],
    last_recorded: null, registered_at: iso(-3600), last_received: iso(-60),
    no_telemetry_received: false,
    unread: 0, oldest_unread_at: null, oldest_unoffered_at: null,
  },
  {
    name: "lazy", owner_units: [], assignee_units: [], waits: [],
    last_recorded: null, registered_at: iso(-3600), last_received: iso(-60),
    no_telemetry_received: false, last_queried_at: "not-a-time", wake: "none",
    unread: 0, oldest_unread_at: null, oldest_unoffered_at: null,
  },
  {
    name: "weird", owner_units: [], assignee_units: [], waits: [],
    last_recorded: null, registered_at: iso(-3600), last_received: iso(-60),
    no_telemetry_received: false, last_queried_at: null, wake: "bogus",
    unread: 0, oldest_unread_at: null, oldest_unoffered_at: null,
  },
];
const raw = {
  now: nowIso,
  projects: ["example/app", "example/web"],
  waiting: [waiting1, waiting2, waiting3],
  active: {
    tasks: [task1],
    units: [u102, u103, u104, u117, u118, u119, u120, u121, u122, p2u201],
  },
  anomalies: anomalies,
  anomaly_summary: anomalySummary,
  stats: stats,
  finished: finished,
  decisions: decisions,
  sessions: sessions,
};
const observedAt = iso(-60);
const fleetApp = trainsMod.normalizeFleetView({
  schema: "devflow.observe.fleet/v1",
  targets: [
    { target: "main", source: "configured", phase: "running", cursor: 3, head: "h1", next_base: "b1", open_segments: 2, failed_segments: 1, broken: false, paused: false, observed_at: observedAt },
    { target: "release/1", source: "configured", phase: "idle", cursor: 0, head: "", next_base: "", open_segments: 0, failed_segments: 0, broken: false, paused: false, observed_at: observedAt },
    { target: "paused", source: "", phase: "", cursor: 0, head: "", next_base: "", open_segments: 0, failed_segments: 0, broken: true, paused: true, observed_at: "" },
    { target: "broken", source: "", phase: "", cursor: 0, head: "", next_base: "", open_segments: 0, failed_segments: 3, broken: true, paused: false, observed_at: "" },
    { target: "failed", source: "", phase: "failed", cursor: 0, head: "", next_base: "", open_segments: 0, failed_segments: 0, broken: false, paused: false, observed_at: "" },
  ],
});
const landing = (segment, tag, secondsAgo, duration, checkPr) => ({
  segment_id: segment, tag: tag, base: "b", head: "h",
  landed_at: iso(-secondsAgo), duration_seconds: duration, check_pr: checkPr,
});
const reportApp = trainsMod.normalizeReportView({
  schema: "devflow.observe.report/v1", from: iso(-7200), to: nowIso,
  targets: [
    { target: "main", landed: [landing(1, "t1", 600, 10), landing(6, "t6", 60, 65, 101), landing(2, "t2", 500, 20), landing(5, "t5", 120, 30), landing(3, "t3", 400, 40), landing(4, "t4", 200, 50)] },
    { target: "release/1", landed: [landing(7, "t7", 900, 5)] },
  ],
  total: { landed: 7 },
  errors: [{ target: "main", cause: "boom" }, { target: "release/1", cause: "" }],
});
const detailApp = trainsMod.normalizeTrainView({
  schema: "devflow.observe.train/v1", target: "main", cursor: 3, observed_at: observedAt,
  head: "h1", next_base: "b1", phase: "running",
  segments: [{
    id: 9, position: 1, kind: "fix", branch: "b", base: "ba", head: "h",
    state: "passed", phase: "waiting", tag: "v1", requested_by: "eng",
    accepted_at: iso(-120), age_seconds: 60,
    blocker: { reason: "conflict", detail: { a: 1 } }, failure: null, check_pr: 101,
  }, { id: 10 }, ...[null, 0, -4, 1.5, "102"].map((value, index) => ({ id: 11 + index, check_pr: value }))],
  breakage: null, paused: null,
  resources: [{
    pool: "p", kind: "k", online: 1, busy: 0, pending: 0,
    max_concurrent_jobs: null, in_progress: 0, available: 2,
  }],
});
const observe = {
  "example/app": {
    fleet: fleetApp, report: reportApp, details: { main: detailApp },
    fleetError: "", reportError: "",
    detailErrors: { "release/1": "Train details unavailable: boom" },
    loading: { main: false, "release/1": true },
    updatedAt: "2026-12-20T11:59:00Z", stale: true, unavailable: false,
  },
  "example/web": {
    fleet: null, report: null, details: {}, fleetError: "Request timed out",
    reportError: "Recent landings unavailable: unavailable", detailErrors: {},
    loading: {}, updatedAt: "", stale: true, unavailable: false,
  },
};
const clone = (value) => JSON.parse(JSON.stringify(value));
const byId = (entries, id) => entries.find((entry) => entry.item.id === id);
`

// TestRedesignModel checks building the model and loading the trains module.
// Keep the subtest order: the loader check needs trains.js unloaded and the
// time cache check needs no earlier build.
func TestRedesignModel(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModelTimeCountPage(t)
	t.Run("trains loader falls back until trains.js loads", func(t *testing.T) {
		checkRedesignTrainsLoaderFallbackAndDelegation(t, ctx)
	})
	t.Run("time cache", func(t *testing.T) { checkRedesignModelTimeCache(t, ctx) })
	t.Run("core", func(t *testing.T) { checkRedesignModelCore(t, ctx) })
	t.Run("project filter and optional fields", func(t *testing.T) {
		checkRedesignModelProjectFilterAndOptional(t, ctx)
	})
	t.Run("observe attention and activity", func(t *testing.T) {
		checkRedesignModelObserveAttentionAndActivity(t, ctx)
	})
	t.Run("unknown shape and immutability", func(t *testing.T) {
		checkRedesignModelUnknownShapeAndImmutability(t, ctx)
	})
	t.Run("landed counts use rolling windows", func(t *testing.T) {
		checkRedesignModelLandedCounts(t, ctx)
	})
}

func checkRedesignModelCore(t *testing.T, ctx context.Context) {
	t.Helper()
	evaluateRedesignModelChecks(t, ctx, redesignModelFixtureJS+`
eq(mod.ANOMALY_KIND_NAMES["notification-shelved"], "notification changes shelved", "shelved kind name");
eq(mod.anomalyKindName("notification-shelved"), "notification changes shelved", "anomalyKindName known");
eq(mod.anomalyKindName("issue-unrecorded"), "issue not recorded", "anomalyKindName mapped");
eq(mod.anomalyKindName("custom-kind"), "custom-kind", "anomalyKindName unknown");
eq(mod.anomalyKindName(""), "unknown", "anomalyKindName empty");
const i18nMod = await import("/shared/i18n.js");
for (const prototypeKind of ["constructor", "toString", "__proto__"]) {
  const kindName = mod.anomalyKindName(prototypeKind);
  check(typeof kindName === "string", "anomalyKindName prototype kind is string: " + prototypeKind);
  eq(kindName, prototypeKind, "anomalyKindName prototype kind passes through: " + prototypeKind);
  check(typeof i18nMod.t(kindName) === "string", "i18n.t receives a string kind: " + prototypeKind);
  eq(i18nMod.t(kindName), prototypeKind, "i18n.t key for prototype kind: " + prototypeKind);
}

const mkCmp = (stage, status, project, id) => ({ stage: stage, status: status, project: project, item: { id: id } });
check(mod.compareUnits(mkCmp("queued", "Dispatched", "a", 5), mkCmp("queued", "Created", "a", 1)) < 0, "Dispatched before Created");
check(mod.compareUnits(mkCmp("in-progress", "Returned", "a", 1), mkCmp("in-progress", "In progress", "a", 1)) < 0, "Returned before In progress");
check(mod.compareUnits(mkCmp("done", "Landed", "a", 1), mkCmp("other", "Mystery", "a", 1)) < 0, "Other sorts last");
check(mod.compareUnits(mkCmp("queued", "Dispatched", "a", 5), mkCmp("queued", "Dispatched", "a", 2)) > 0, "item id ascending");
check(mod.compareUnits(mkCmp("queued", "Dispatched", "a", 1), mkCmp("queued", "Dispatched", "b", 1)) < 0, "project ascending");
eq(mod.compareUnits(mkCmp("queued", "Dispatched", "a", 1), mkCmp("queued", "Dispatched", "a", 1)), 0, "equal units");

const model = mod.buildModel(raw, "", {}, { now: 1 });
const fields = ["now", "projects", "project", "ctx", "stageCounts", "units", "tasks", "rootUnits", "finished", "finishedUnits", "landedCounts", "needs", "sessions", "anomalies", "anomalyGroups", "anomalySummary", "decisions", "stats", "trains", "shelved", "shelvedAvailable", "attention", "activity"];
eq(Object.keys(model).sort(), fields.slice().sort(), "model fields");
eq(model.now, nowMs, "raw.now wins over options.now");
eq(model.projects, ["example/app", "example/web"], "projects full");
eq(model.project, "", "project empty");
eq(model.ctx, { single: false, now: nowMs }, "ctx all projects");
eq(model.stageCounts, { queued: 8, "in-progress": 7, ready: 1, other: 1 }, "stageCounts");
eq(model.shelved, [], "missing shelved_changes");
eq(model.shelvedAvailable, false, "missing shelved_changes availability");
eq(model.anomalySummary, anomalySummary, "anomalySummary preserved");

for (let i = 1; i < model.units.length; i += 1) {
  check(mod.compareUnits(model.units[i - 1], model.units[i]) <= 0, "units sorted at index " + i);
}
eq(model.units.length, 17, "unit count");
eq(model.units[model.units.length - 1].item.id, 119, "other column unit last");
const unitFields = ["key", "project", "item", "status", "stage", "session", "role", "at", "elapsed", "usual", "usualCount", "blocked", "waits", "task", "warn", "long", "queued", "deps", "pending", "dependents", "unblocks", "rank", "ready"];
eq(Object.keys(byId(model.units, 102)).sort(), unitFields.slice().sort(), "unit field set");

const found102 = byId(model.units, 102);
eq([found102.long, found102.elapsed, found102.usual, found102.usualCount], [true, 300, 60, 5], "long exact boundary");
eq(byId(model.units, 103).long, false, "just below long boundary");
eq(byId(model.units, 104).long, false, "blocked unit not long");
eq(byId(model.units, 122).long, false, "no usual duration not long");
eq(byId(model.units, 120).warn, true, "Returned warns");
eq(byId(model.units, 121).warn, true, "Unboarded warns");
eq(byId(model.units, 119).stage, "other", "unknown status stage");
eq([byId(model.units, 117).ready, byId(model.units, 117).rank], [true, 0], "queued unblocked ready");
eq([byId(model.units, 118).ready, byId(model.units, 118).rank, byId(model.units, 118).pending.length], [false, 1, 1], "queued pending blocker");

const found110 = byId(model.units, 110);
const found111 = byId(model.units, 111);
const found112 = byId(model.units, 112);
const found113 = byId(model.units, 113);
const found114 = byId(model.units, 114);
const found115 = byId(model.units, 115);
const found116 = byId(model.units, 116);
const found201 = byId(model.units, 201);
eq([found110.rank, found111.rank, found112.rank, found113.rank], [1, 0, 2, 1], "dependency ranks");
check(found110.deps.length === 1 && found110.deps[0].unit === found111 && found110.deps[0].item.id === 111 && found110.deps[0].text === "waiting for Unit 111" && found110.deps[0].until === "landed", "local dependency shape");
eq([found111.unblocks, found111.dependents.length, found111.dependents[0].item.id], [1, 1, 110], "local unblocks");
eq([found110.unblocks, found112.unblocks, found113.unblocks], [1, 0, 0], "unblocks direct only");
check(found113.deps.length === 1 && found113.deps[0].unit === null, "missing dependency target");
check(Number.isFinite(found114.rank) && found114.rank > 0 && Number.isFinite(found115.rank) && found115.rank > 0, "cycle ranks finite and positive");
check(found114.deps[0].unit === found115 && found115.deps[0].unit === found114, "cycle links resolved");
check(found116.deps[0].unit === found201 && found116.rank === 1, "cross-project dependency resolved by item id");
eq(found201.unblocks, 1, "cross-project unblocks counted");

eq(model.tasks.length, 1, "task count");
const task = model.tasks[0];
eq(Object.keys(task).sort(), ["key", "project", "item", "owner", "waits", "units", "all", "counts", "total", "landed", "stepsLeft"].sort(), "task field set");
eq([task.key, task.project, task.item.id, task.owner, task.waits.length], ["task:example/app:1", "example/app", 1, "architect", 1], "task identity");
eq([task.units.length, task.all.length, task.total, task.landed, task.stepsLeft], [7, 10, 10, 1, 2], "task counts");
eq(task.counts, { queued: 6, "in-progress": 1, done: 2, withdrawn: 1 }, "task all-unit counts");
eq(task.all.map((unit) => unit.status), ["Dispatched", "In progress", "Dispatched", "Dispatched", "Dispatched", "Dispatched", "Dispatched", "Landed", "Completed", "Withdrawn"], "task all includes ended units");
check(task.units.every((unit) => unit.task && unit.task.project === "example/app" && unit.task.item.id === 1), "task units carry task ref");
eq(model.rootUnits.length, 10, "root units");
check(model.rootUnits.every((unit) => unit.task === null), "root units have no task");

eq(model.finished.map((entry) => entry.item.id), [2012, 2010, 2011, 1, 2013], "finished newest first invalid last");
eq(model.finishedUnits.map((entry) => entry.item.id), [2012, 2010, 2011, 2013], "finished units");
const fin = model.finished.find((entry) => entry.item.id === 2010);
eq([fin.project, fin.at, fin.task.id, fin.session, fin.ended_at], ["example/app", nowMs - 3600000, 1, "eng1", iso(-3600)], "finished fields and raw");
const finTask = model.finished.find((entry) => entry.item.id === 1);
eq(finTask.task, null, "finished task has no task");

eq(model.needs.map((entry) => entry.id), [1, 2, 3], "needs ascending");
eq(model.needs.map((entry) => entry.atMs), [nowMs - 7200000, nowMs - 3600000, nowMs - 1800000], "needs parsed times");
eq(model.needs[0].question, "q1", "need raw field");

eq(model.sessions.map((session) => session.name), ["architect", "engineer", "quiet", "lazy", "weird"], "flagged sessions first, order kept");
const architect = model.sessions[0];
const engineer = model.sessions[1];
const quiet = model.sessions[2];
const lazy = model.sessions[3];
const weird = model.sessions[4];
eq([architect.owner, architect.assignee, architect.waits.length], [1, 0, 1], "architect counts");
eq(architect.statusCounts, [["Returned", 1]], "architect status counts");
eq(architect.reasons, [
  { key: "No telemetry received", params: {} },
  { key: "{n} open waits", one: "{n} open wait", count: 1, params: {} },
  { key: "{n} returned or unboarded", params: { n: 1 } },
  { key: "Notifications not offered for over 10m", params: {} },
], "architect reason descriptors");
eq([architect.flagged, architect.noTelemetry], [true, true], "architect flagged");
check(Number.isNaN(architect.lastReceived), "missing lastReceived NaN");
eq([architect.lastRecorded, architect.registeredAt, architect.lastQueried, architect.wake], [nowMs - 600000, nowMs - 3600000, nowMs - 120000, "peers"], "architect times and wake");
eq([architect.registered_at, architect.waits[0].id], [iso(-3600), 7], "architect raw and filtered waits");
eq([engineer.owner, engineer.assignee, engineer.flagged], [1, 2, false], "engineer counts");
eq(engineer.statusCounts, [["In progress", 2]], "engineer status counts");
eq([engineer.wake, engineer.reasons, engineer.flagged], ["ineffective", [], false], "engineer optional fields");
check(engineer.lastQueried === null, "engineer null queried");
check(Number.isNaN(engineer.lastRecorded) && engineer.lastReceived === nowMs - 60000, "engineer times");
check(quiet.lastQueried === undefined && quiet.wake === undefined && quiet.flagged === false, "quiet optional fields missing");
check(lazy.lastQueried === undefined && lazy.wake === "none" && lazy.flagged === false, "lazy invalid queried, valid wake");
check(weird.lastQueried === null && weird.wake === undefined && weird.flagged === false, "weird null queried, invalid wake");
eq(architect.lastActivity, { at: nowMs - 120000, source: "queried" }, "latest of the four times wins, with its source");
eq(engineer.lastActivity, { at: nowMs - 60000, source: "telemetry" }, "null queried and recorded do not take part");
eq(lazy.lastActivity, { at: nowMs - 60000, source: "telemetry" }, "unparsable queried does not take part");
const activityRaw = clone(raw);
const baseSession = { owner_units: [], assignee_units: [], waits: [], no_telemetry_received: false, unread: 0, oldest_unread_at: null, oldest_unoffered_at: null };
activityRaw.sessions = [
  { ...baseSession, name: "only-registered", last_recorded: null, registered_at: iso(-3600), last_received: null },
  { ...baseSession, name: "recorded-latest", last_recorded: iso(-30), registered_at: iso(-3600), last_received: iso(-60) },
  { ...baseSession, name: "nothing", last_recorded: null, registered_at: null, last_received: null },
];
const activitySessions = mod.buildModel(activityRaw, "", {}, { now: 1 }).sessions;
eq(activitySessions.map((session) => session.lastActivity), [
  { at: nowMs - 3600000, source: "registered" },
  { at: nowMs - 30000, source: "recorded" },
  null,
], "registered only, recorded latest, no time at all");

eq(model.anomalies.map((anomaly) => anomaly.id), [1, 2, 3, 4, 5, 6], "anomaly order");
eq(model.anomalies[0].recipients, ["a", "z"], "recipients sorted and cleaned");
eq([model.anomalies[0].age, model.anomalies[2].age, model.anomalies[3].age, model.anomalies[4].age, model.anomalies[5].age], ["aging", "stalled", "stalled", "unknown", "fresh"], "anomaly ages");
eq(model.anomalies[0].detail.recurrence, 2, "anomaly detail attached");
eq(model.anomalies[3].detail.recurrence, 5, "anomaly detail second");
eq(model.anomalies[2].detail, null, "anomaly detail absent");
eq(model.anomalies[0].text, "a1", "anomaly raw text");
eq(model.anomalyGroups.map((group) => group.key), [
  "example/app|overdue|bot",
  "example/app|overdue|unassigned",
  "example/web|issue-unrecorded|unassigned",
  "example/app|issue-unrecorded|a,z",
  "example/app|ref-left-behind|bot",
], "anomaly group ordering");
const merged = model.anomalyGroups.find((group) => group.key === "example/app|issue-unrecorded|a,z");
eq([merged.items.map((item) => item.id), merged.age, merged.oldest, merged.recipients], [[1, 2], "aging", nowMs - 7200000, ["a", "z"]], "anomaly group merge");
const unknownGroup = model.anomalyGroups.find((group) => group.key === "example/app|ref-left-behind|bot");
eq(unknownGroup.age, "unknown", "anomaly group unknown age");
check(!Number.isFinite(unknownGroup.oldest), "anomaly group invalid oldest");

eq(model.decisions.map((decision) => decision.id), [1, 2, 3, 4, 5], "decision input order");
eq(model.decisions.map((decision) => decision.category), ["user", "agent", "anomaly_dismissal", "anomaly_dismissal", "user"], "decision categories");
eq(model.decisions.map((decision) => decision.atMs), [nowMs - 3000000, nowMs - 2400000, nowMs - 1800000, nowMs - 1200000, nowMs - 600000], "decision atMs");
eq(model.decisions[3].dismiss_anomaly_ids, [2], "decision raw dismissed ids");
eq(model.stats.map((entry) => entry.mark), ["app", "web"], "stats raw items");
eq(model.stats[0].phases, [], "stats raw nested field");

eq(model.trains.map((group) => group.project), ["example/app", "example/web"], "empty observe groups projects");
check(model.trains.every((group) => group.targets.length === 0 && group.landings.length === 0 && group.fleetError === "" && group.reportError === "" && group.stale === false && group.unavailable === false && group.updatedAt === ""), "missing observe cache treated empty");

eq(model.attention.map((item) => item.key), ["needs", "returned", "unboarded", "long", "telemetry", "unassigned", "stalled"], "core attention keys");
eq(model.attention.map((item) => item.count), [3, 1, 1, 1, 1, 2, 1], "core attention counts");
eq(model.attention.map((item) => item.label), [
  { key: "{n} decisions need you", one: "{n} decision needs you", count: 3, params: {} },
  { key: "{n} units returned", one: "{n} unit returned", count: 1, params: {} },
  { key: "{n} units unboarded", one: "{n} unit unboarded", count: 1, params: {} },
  { key: "{n} units running long", one: "{n} unit running long", count: 1, params: {} },
  { key: "{n} sessions without telemetry", one: "{n} session without telemetry", count: 1, params: {} },
  { key: "{n} anomalies unassigned", one: "{n} anomaly unassigned", count: 2, params: {} },
  { key: "{n} anomalies open over a day", one: "{n} anomaly open over a day", count: 1, params: {} },
], "core attention label descriptors");
eq(model.attention.map((item) => item.tone), ["critical", "warn", "warn", "warn", "warn", "warn", "warn"], "core attention tones");
eq(model.attention[0].target, { view: "now", anchor: "needs" }, "needs target");
eq(model.attention[1].target, { view: "now", anchor: "flight" }, "flight target");
eq(model.attention[4].target, { view: "now", anchor: "sessions" }, "sessions target");
eq(model.attention[5].target, { view: "audit", anchor: "anomalies" }, "audit target");
check(model.attention.every((item) => !("shelved" === item.key)), "missing shelved not in attention");
`)
}

func checkRedesignModelProjectFilterAndOptional(t *testing.T, ctx context.Context) {
	t.Helper()
	evaluateRedesignModelChecks(t, ctx, redesignModelFixtureJS+`
const filtered = mod.buildModel(raw, " example/app ", observe, {});
eq([filtered.project, filtered.ctx.single, filtered.ctx.now], ["example/app", true, nowMs], "selected project context");
eq(filtered.projects, ["example/app", "example/web"], "projects stay full when filtered");
check(filtered.units.every((unit) => unit.project === "example/app"), "filtered units");
eq(filtered.units.length, 16, "filtered unit count");
eq(filtered.rootUnits.length, 9, "filtered root units");
eq(byId(filtered.units, 116).deps[0].unit, null, "cross-project target absent after filter");
eq(byId(filtered.units, 116).rank, 1, "filtered cross target rank");
eq(filtered.tasks.length, 1, "filtered tasks");
eq(filtered.finished.map((entry) => entry.item.id), [2010, 2011, 1, 2013], "filtered finished");
eq(filtered.finishedUnits.map((entry) => entry.item.id), [2010, 2011, 2013], "filtered finished units");
eq(filtered.needs.map((entry) => entry.id), [1, 2], "filtered needs");
eq(filtered.anomalies.map((anomaly) => anomaly.id), [1, 2, 3, 4, 5], "filtered anomalies");
eq(filtered.anomalyGroups.map((group) => group.project), ["example/app", "example/app", "example/app", "example/app"], "filtered anomaly groups");
eq(filtered.decisions.map((decision) => decision.id), [1, 2, 4, 5], "filtered decisions");
eq(filtered.decisions.map((decision) => decision.category), ["user", "agent", "anomaly_dismissal", "user"], "filtered categories");
eq(filtered.stats.map((entry) => entry.mark), ["app"], "filtered stats");
eq(filtered.trains.map((group) => group.project), ["example/app"], "filtered trains");
eq(filtered.trains[0].targets.length, 5, "filtered observe targets kept");

eq(filtered.sessions.length, 5, "sessions all kept");
const arch = filtered.sessions.find((session) => session.name === "architect");
eq([arch.owner, arch.assignee, arch.waits.length, arch.statusCounts, arch.reasons, arch.flagged], [1, 0, 1, [["Returned", 1]], [
  { key: "No telemetry received", params: {} },
  { key: "{n} open waits", one: "{n} open wait", count: 1, params: {} },
  { key: "{n} returned or unboarded", params: { n: 1 } },
  { key: "Notifications not offered for over 10m", params: {} },
], true], "filtered session keeps selected project relations");
const eng = filtered.sessions.find((session) => session.name === "engineer");
eq([eng.owner, eng.assignee, eng.statusCounts, eng.waits.length], [1, 1, [["In progress", 1]], 0], "filtered engineer relations");

eq(filtered.attention.map((item) => [item.key, item.count]), [
  ["needs", 2], ["train-down", 2], ["train-paused", 1], ["train-failed", 1],
  ["returned", 1], ["unboarded", 1], ["long", 1], ["telemetry", 1], ["unassigned", 1], ["stalled", 1],
], "filtered attention counts");

const mixedCase = mod.buildModel(raw, " EXAMPLE/APP ", observe, {});
eq([mixedCase.project, mixedCase.ctx.single], ["example/app", true], "mixed case project resolves to registered name");
eq(mixedCase.units.length, 16, "mixed case project filters units");
eq(mixedCase.rootUnits.length, 9, "mixed case project filters root units");
eq(mixedCase.finished.map((entry) => entry.item.id), [2010, 2011, 1, 2013], "mixed case project filters finished");
eq(mixedCase.needs.map((entry) => entry.id), [1, 2], "mixed case project filters needs");
eq(mixedCase.anomalies.map((anomaly) => anomaly.id), [1, 2, 3, 4, 5], "mixed case project filters anomalies");
eq(mixedCase.decisions.map((decision) => decision.id), [1, 2, 4, 5], "mixed case project filters decisions");
eq(mixedCase.stats.map((entry) => entry.mark), ["app"], "mixed case project filters stats");
eq(mixedCase.trains.map((group) => group.project), ["example/app"], "mixed case project keeps canonical train group");
eq(mixedCase.trains[0].targets.length, 5, "mixed case project finds observe cache");
const mixedObserve = { "Example/App": observe["example/app"] };
const mixedObserveModel = mod.buildModel(raw, "EXAMPLE/APP", mixedObserve, {});
eq(mixedObserveModel.trains.map((group) => group.project), ["example/app"], "mixed case observe key resolves canonical group");
eq(mixedObserveModel.trains[0].targets.length, 5, "mixed case observe cache entry used");

const recase = (value) => {
  if (Array.isArray(value)) return value.map(recase);
  if (value !== null && typeof value === "object") {
    const out = {};
    for (const key of Object.keys(value)) {
      if (key === "project" && typeof value[key] === "string") {
        out[key] = value[key].toUpperCase();
      } else if (key === "projects" && Array.isArray(value[key])) {
        out[key] = value[key].map((entry) => typeof entry === "string" ? entry.toUpperCase() : recase(entry));
      } else {
        out[key] = recase(value[key]);
      }
    }
    return out;
  }
  return value;
};
const upperRaw = recase(raw);
const upperModel = mod.buildModel(upperRaw, "example/app", {}, {});
eq([upperModel.project, upperModel.units.length, upperModel.rootUnits.length, upperModel.tasks.length, upperModel.finished.length, upperModel.needs.length, upperModel.anomalies.length, upperModel.decisions.length, upperModel.stats.length], ["EXAMPLE/APP", 16, 9, 1, 4, 2, 5, 4, 1], "lowercase selection matches uppercase response projects");
check(upperModel.units.every((unit) => unit.project === "EXAMPLE/APP"), "uppercase response projects filtered");
const unknownCase = mod.buildModel(raw, "Example/Other", {}, {});
eq([unknownCase.project, unknownCase.units.length, unknownCase.trains.map((group) => group.project)], ["Example/Other", 0, ["Example/Other"]], "unknown mixed case project keeps trimmed name and filters all");

const singleProject = clone(raw);
singleProject.projects = ["example/app"];
const oneProject = mod.buildModel(singleProject, "", {}, {});
eq([oneProject.projects, oneProject.ctx.single], [["example/app"], true], "single registered project sets single");

const noShelved = clone(raw);
noShelved.shelved_changes = null;
const nullShelved = mod.buildModel(noShelved, "", {}, {});
eq([nullShelved.shelved, nullShelved.shelvedAvailable], [[], false], "null shelved_changes");
noShelved.shelved_changes = "not-an-array";
const badShelved = mod.buildModel(noShelved, "", {}, {});
eq([badShelved.shelved, badShelved.shelvedAvailable], [[], false], "non-array shelved_changes");
noShelved.shelved_changes = [];
const emptyShelved = mod.buildModel(noShelved, "", {}, {});
eq([emptyShelved.shelved, emptyShelved.shelvedAvailable], [[], true], "empty shelved_changes available");
check(!emptyShelved.attention.some((item) => item.key === "shelved"), "empty shelved not in attention");

const withShelved = clone(raw);
withShelved.shelved_changes = [
  { source: "ledger", sequence: 2, failures: 3, last_error: "boom", first_failed_at: "2026-12-20T10:00:00Z", last_failed_at: "2026-12-20T11:00:00Z" },
  { source: "train", sequence: 1, failures: 1, last_error: null, first_failed_at: "bad", last_failed_at: null },
  { source: "ledger", sequence: 1, failures: 2, last_error: "err1", first_failed_at: "2026-12-20T09:00:00Z", last_failed_at: "2026-12-20T10:30:00Z" },
  null,
];
const shelvedModel = mod.buildModel(withShelved, "example/app", {}, {});
eq([shelvedModel.shelvedAvailable, shelvedModel.shelved.length], [true, 3], "shelved normalized and not project filtered");
eq(shelvedModel.shelved.map((change) => [change.source, change.sequence, change.failures, change.lastError]), [
  ["ledger", 1, 2, "err1"],
  ["ledger", 2, 3, "boom"],
  ["train", 1, 1, ""],
], "shelved sorted fields");
eq([shelvedModel.shelved[0].firstFailedAt, shelvedModel.shelved[0].firstFailedAtMs, shelvedModel.shelved[0].lastFailedAt, shelvedModel.shelved[0].lastFailedAtMs], [
  "2026-12-20T09:00:00Z", Date.parse("2026-12-20T09:00:00Z"), "2026-12-20T10:30:00Z", Date.parse("2026-12-20T10:30:00Z"),
], "shelved times");
check(Number.isNaN(shelvedModel.shelved[2].firstFailedAtMs) && Number.isNaN(shelvedModel.shelved[2].lastFailedAtMs), "shelved invalid times");
check(shelvedModel.shelved[2].firstFailedAt === "bad" && shelvedModel.shelved[2].lastFailedAt === "", "shelved text fallback");
eq(shelvedModel.attention.filter((item) => item.key === "shelved").map((item) => item.count), [3], "shelved attention when present");
`)
}

func checkRedesignTrainsLoaderFallbackAndDelegation(t *testing.T, ctx context.Context) {
	t.Helper()
	got := homepageEval[struct {
		BeforeFleet     map[string]string `json:"beforeFleet"`
		BeforeView      map[string]string `json:"beforeView"`
		BeforeDuration  string            `json:"beforeDuration"`
		BeforeLandings  int               `json:"beforeLandings"`
		Loaded          bool              `json:"loaded"`
		SameModule      bool              `json:"sameModule"`
		MatchesFleet    bool              `json:"matchesFleet"`
		MatchesView     bool              `json:"matchesView"`
		MatchesDuration bool              `json:"matchesDuration"`
		MatchesLandings bool              `json:"matchesLandings"`
	}](t, ctx, `(async () => {
  const loader = await import("/redesign/trains-loader.js");
  const fleetEntry = { phase: "running", paused: false, broken: false };
  const view = { phase: "running", paused: null, breakage: null };
  const report = { targets: [{ target: "main", landed: [{
    segment_id: 1, tag: "v1", landed_at: "2026-12-20T11:00:00Z", duration_seconds: 90,
  }] }] };
  const beforeFleet = loader.fleetStatus(fleetEntry);
  const beforeView = loader.trainViewStatus(view);
  const beforeDuration = loader.formatTrainDuration(90);
  const beforeLandings = loader.collectRecentLandings(report);
  const mod = await loader.loadTrains();
  const trains = await import("/trains.js");
  const afterFleet = loader.fleetStatus(fleetEntry);
  const afterView = loader.trainViewStatus(view);
  const afterDuration = loader.formatTrainDuration(90);
  const afterLandings = loader.collectRecentLandings(report);
  return {
    beforeFleet,
    beforeView,
    beforeDuration,
    beforeLandings: beforeLandings.length,
    loaded: Boolean(mod),
    sameModule: mod === trains,
    matchesFleet: JSON.stringify(afterFleet) === JSON.stringify(trains.fleetStatus(fleetEntry)),
    matchesView: JSON.stringify(afterView) === JSON.stringify(trains.trainViewStatus(view)),
    matchesDuration: afterDuration === trains.formatTrainDuration(90),
    matchesLandings: JSON.stringify(afterLandings) === JSON.stringify(trains.collectRecentLandings(report)),
  };
})()`)
	if got.BeforeFleet["key"] != "unknown" || got.BeforeFleet["label"] != "Disconnected" ||
		got.BeforeView["key"] != "unknown" || got.BeforeView["label"] != "Disconnected" ||
		got.BeforeDuration != "—" || got.BeforeLandings != 0 {
		t.Errorf("unloaded fallback = fleet %v view %v duration %q landings %d, want safe neutral fallback",
			got.BeforeFleet, got.BeforeView, got.BeforeDuration, got.BeforeLandings)
	}
	if !got.Loaded || !got.SameModule || !got.MatchesFleet || !got.MatchesView ||
		!got.MatchesDuration || !got.MatchesLandings {
		t.Errorf("loaded delegation = %+v, want loaded module delegation to trains.js", got)
	}
}

func checkRedesignModelObserveAttentionAndActivity(t *testing.T, ctx context.Context) {
	t.Helper()
	evaluateRedesignModelChecks(t, ctx, redesignModelFixtureJS+`
const observed = mod.buildModel(raw, "", observe, {});
eq(observed.trains.map((group) => group.project), ["example/app", "example/web"], "train groups by project");
const appGroup = observed.trains[0];
const webGroup = observed.trains[1];
eq(Object.keys(appGroup).sort(), ["project", "targets", "landings", "landingsTotal", "reportErrors", "fleetError", "reportError", "stale", "unavailable", "updatedAt"].sort(), "train group fields");
eq([appGroup.fleetError, appGroup.reportError, appGroup.stale, appGroup.unavailable, appGroup.updatedAt], ["", "", true, false, "2026-12-20T11:59:00Z"], "train group state");
eq(appGroup.targets.map((target) => target.target), ["main", "release/1", "paused", "broken", "failed"], "target order");
const mainTarget = appGroup.targets[0];
const releaseTarget = appGroup.targets[1];
const pausedTarget = appGroup.targets[2];
const brokenTarget = appGroup.targets[3];
const failedTarget = appGroup.targets[4];
eq(mainTarget.status, { key: "running", label: "Running", tone: "active" }, "running status");
eq([mainTarget.busy, mainTarget.detailError, mainTarget.loading, mainTarget.head, mainTarget.next_base, mainTarget.open_segments, mainTarget.failed_segments], [true, "", false, "h1", "b1", 2, 1], "main target fields");
eq(mainTarget.detail.segments[0].id, 9, "main detail attached");
eq(mainTarget.detail.segments.map((segment) => segment.check_pr), [101, null, null, null, null, null, null],
  "check_pr keeps a positive integer and turns a missing or invalid value into null");
eq(releaseTarget.status, { key: "idle", label: "Idle", tone: "idle" }, "idle status");
eq([releaseTarget.busy, releaseTarget.detail, releaseTarget.detailError, releaseTarget.loading], [false, null, "Train details unavailable: boom", true], "release target detail state");
eq(pausedTarget.status, { key: "paused", label: "Paused", tone: "warn" }, "paused wins over broken");
eq(brokenTarget.status, { key: "broken", label: "Broken", tone: "critical" }, "broken status");
eq(failedTarget.status, { key: "failed", label: "Failed", tone: "critical" }, "failed status");
eq([brokenTarget.busy, failedTarget.busy], [true, false], "busy flags");
eq(appGroup.landings.length, 5, "recent landings capped at five");
eq(appGroup.landingsTotal, 7, "landings total counts raw report window before cap");
eq(appGroup.landings, trainsMod.collectRecentLandings(reportApp), "landings reuse trains.js");
eq(appGroup.landings[0], { target: "main", segment_id: 6, tag: "t6", landed_at: iso(-60), duration_seconds: 65, check_pr: 101 }, "first landing");
eq(appGroup.landings.some((entry) => entry.target === "release/1"), false, "release landing outside recent top five");
eq([mainTarget.lastLandedAt, releaseTarget.lastLandedAt, pausedTarget.lastLandedAt], [iso(-60), iso(-900), ""], "last landed comes from each target report");
const invalidLastReport = trainsMod.normalizeReportView({
  schema: "devflow.observe.report/v1", from: iso(-7200), to: nowIso,
  targets: [{ target: "main", landed: [
    { ...landing(1, "bad", 30, 1), landed_at: "not-a-time" },
    landing(2, "valid", 60, 1),
  ] }],
  total: { landed: 2 }, errors: [],
});
const invalidLastModel = mod.buildModel(raw, "example/app", {
  "example/app": {
    fleet: fleetApp, report: invalidLastReport, details: {}, fleetError: "", reportError: "",
    detailErrors: {}, loading: {}, updatedAt: "", stale: false, unavailable: false,
  },
}, {});
eq(invalidLastModel.trains[0].targets[0].lastLandedAt, iso(-60), "invalid landed_at skipped for lastLandedAt");
const checkPrReport = trainsMod.normalizeReportView({
  schema: "devflow.observe.report/v1", from: iso(-7200), to: nowIso,
  targets: [{ target: "main", landed: [101, undefined, null, 0, -4, 1.5, "102"].map((value, index) => landing(index + 1, "t", 60, 1, value)) }],
  total: { landed: 7 }, errors: [],
});
eq(checkPrReport.targets[0].landed.map((entry) => entry.check_pr), [101, null, null, null, null, null, null],
  "landed check_pr keeps a positive integer and turns a missing or invalid value into null");
eq(appGroup.reportErrors, [{ target: "main", cause: "boom" }, { target: "release/1", cause: "" }], "report errors preserved");
eq([webGroup.targets, webGroup.landings, webGroup.landingsTotal, webGroup.fleetError, webGroup.reportError, webGroup.stale, webGroup.unavailable, webGroup.updatedAt], [[], [], 0, "Request timed out", "Recent landings unavailable: unavailable", true, false, ""], "failed project group");

const failedFetch = clone(observe);
failedFetch["example/app"].fleetError = "Train status unavailable: boom";
failedFetch["example/app"].reportError = "Recent landings unavailable: bang";
failedFetch["example/app"].detailErrors = { main: "Train details unavailable: lost" };
failedFetch["example/app"].loading = { main: true };
failedFetch["example/app"].updatedAt = "2026-12-20T11:00:00Z";
const staleModel = mod.buildModel(raw, "", failedFetch, {});
const staleApp = staleModel.trains[0];
eq([staleApp.targets.length, staleApp.landings.length, staleApp.fleetError, staleApp.reportError, staleApp.stale], [5, 5, "Train status unavailable: boom", "Recent landings unavailable: bang", true], "fleet and report failures retain content");
eq([staleApp.targets[0].detail.segments[0].id, staleApp.targets[0].detailError, staleApp.targets[0].loading], [9, "Train details unavailable: lost", true], "single detail failure keeps old detail");
eq([staleApp.targets[1].detailError, staleApp.targets[1].loading], ["", false], "other detail state");

const emptyObserve = {
  "example/app": {
    fleet: trainsMod.normalizeFleetView({ schema: "devflow.observe.fleet/v1", targets: [] }),
    report: trainsMod.normalizeReportView({ schema: "devflow.observe.report/v1", targets: [], errors: [] }),
    details: {}, fleetError: "", reportError: "", detailErrors: {}, loading: {},
    updatedAt: "", stale: false, unavailable: true,
  },
};
const emptyModel = mod.buildModel(raw, "example/app", emptyObserve, {});
const emptyGroup = emptyModel.trains[0];
eq([emptyGroup.targets, emptyGroup.landings, emptyGroup.landingsTotal, emptyGroup.reportErrors, emptyGroup.fleetError, emptyGroup.reportError, emptyGroup.stale, emptyGroup.unavailable], [[], [], 0, [], "", "", false, true], "unavailable empty observe");
check(!emptyModel.attention.some((item) => item.key.startsWith("train-")), "empty observe has no train attention");

const attentionRaw = clone(raw);
attentionRaw.shelved_changes = [
  { source: "ledger", sequence: 2, failures: 3, last_error: "boom", first_failed_at: "2026-12-20T10:00:00Z", last_failed_at: "2026-12-20T11:00:00Z" },
  { source: "train", sequence: 1, failures: 1, last_error: null, first_failed_at: "bad", last_failed_at: null },
  { source: "ledger", sequence: 1, failures: 2, last_error: "err1", first_failed_at: "2026-12-20T09:00:00Z", last_failed_at: "2026-12-20T10:30:00Z" },
  null,
];
const attentionObserve = {
  "example/app": {
    fleet: trainsMod.normalizeFleetView({
      schema: "devflow.observe.fleet/v1",
      targets: [
        { target: "main", phase: "running", open_segments: 1, failed_segments: 2, broken: false, paused: false },
        { target: "broken", phase: "idle", open_segments: 0, failed_segments: 0, broken: true, paused: false },
        { target: "paused", phase: "running", open_segments: 0, failed_segments: 0, broken: true, paused: true },
      ],
    }),
    report: null, details: {}, fleetError: "", reportError: "", detailErrors: {}, loading: {},
    updatedAt: "", stale: false, unavailable: false,
  },
};
const attentionModel = mod.buildModel(attentionRaw, "", attentionObserve, {});
eq(attentionModel.attention.map((item) => item.key), ["needs", "train-down", "train-paused", "train-failed", "returned", "unboarded", "long", "telemetry", "unassigned", "stalled", "shelved"], "full attention order");
eq(attentionModel.attention.map((item) => item.count), [3, 1, 1, 2, 1, 1, 1, 1, 2, 1, 3], "full attention counts");
eq(attentionModel.attention.map((item) => item.label), [
  { key: "{n} decisions need you", one: "{n} decision needs you", count: 3, params: {} },
  { key: "Train {name}: {state}", params: { name: "app broken", state: { key: "Broken", params: {} } } },
  { key: "Train {name}: {state}", params: { name: "app paused", state: { key: "Paused", params: {} } } },
  { key: "{n} failed on train {name}", params: { n: 2, name: "app main" } },
  { key: "{n} units returned", one: "{n} unit returned", count: 1, params: {} },
  { key: "{n} units unboarded", one: "{n} unit unboarded", count: 1, params: {} },
  { key: "{n} units running long", one: "{n} unit running long", count: 1, params: {} },
  { key: "{n} sessions without telemetry", one: "{n} session without telemetry", count: 1, params: {} },
  { key: "{n} anomalies unassigned", one: "{n} anomaly unassigned", count: 2, params: {} },
  { key: "{n} anomalies open over a day", one: "{n} anomaly open over a day", count: 1, params: {} },
  { key: "{n} shelved notification changes", one: "{n} shelved notification change", count: 3, params: {} },
], "full attention label descriptors");
eq(attentionModel.attention.map((item) => item.tone), ["critical", "critical", "warn", "warn", "warn", "warn", "warn", "warn", "warn", "warn", "warn"], "full attention tones");
eq(attentionModel.attention[1].target, { view: "work", anchor: "trains" }, "train attention target");
eq(attentionModel.attention[10].target, { view: "audit", anchor: "anomalies" }, "shelved attention target");

const singleAttention = mod.buildModel(attentionRaw, "example/app", attentionObserve, {});
const trainLabels = singleAttention.attention.filter((item) => item.key.startsWith("train-")).map((item) => item.label);
eq(trainLabels, [
  { key: "Train {name}: {state}", params: { name: "broken", state: { key: "Broken", params: {} } } },
  { key: "Train {name}: {state}", params: { name: "paused", state: { key: "Paused", params: {} } } },
  { key: "{n} failed on train {name}", params: { n: 2, name: "main" } },
], "single project train label descriptors");

const actRaw = {
  now: nowIso,
  projects: ["p"],
  waiting: [{ project: "p", id: 1, kind: "decision", question: "q", raised_at: iso(-300) }],
  active: {
    tasks: [],
    units: Array.from({ length: 9 }, (_, index) => mkUnit("p", 300 + index, "In progress", { status_at: index === 0 ? iso(-60) : iso(-(600 + (index - 1) * 60)) })),
  },
  anomalies: [{ project: "p", id: 1, kind: "overdue", text: "t", since: iso(-360), recipients: ["bot"] }],
  anomaly_summary: { active: 1, windows: {}, improvement_signals: [], active_details: [] },
  stats: [],
  finished: [{ project: "p", item: mkItem(400, "unit", "Landed", "p"), ended_at: iso(-120), task: null }],
  decisions: [
    { project: "p", id: 1, source: "user", question: "q1", options: [], choice: "c", reason: "", undo: "", by: "a", at: iso(-180), corrected_at: null, item: null, category: "user", dismiss_anomaly_ids: [] },
    { project: "p", id: 2, source: "agent", question: "q2", options: [], choice: "c", reason: "", undo: "", by: "a", at: iso(-240), corrected_at: null, item: null, category: "agent", dismiss_anomaly_ids: [] },
    { project: "p", id: 3, source: "agent", question: "dismiss", options: [], choice: "Dismiss", reason: "", undo: "", by: "a", at: iso(-1), corrected_at: null, item: null, category: "anomaly_dismissal", dismiss_anomaly_ids: [1] },
  ],
  sessions: [],
  shelved_changes: [],
};
const actModel = mod.buildModel(actRaw, "", {}, {});
eq(actModel.ctx.single, true, "one project single");
eq(actModel.activity.length, 12, "activity capped at twelve");
eq(actModel.activity.map((event) => event.kind), ["unit", "finished", "decision", "decision", "needs", "anomaly", "unit", "unit", "unit", "unit", "unit", "unit"], "activity kinds newest first");
eq(actModel.activity.map((event) => event.at), [iso(-60), iso(-120), iso(-180), iso(-240), iso(-300), iso(-360), iso(-600), iso(-660), iso(-720), iso(-780), iso(-840), iso(-900)].map((value) => Date.parse(value)), "activity times descending");
check(actModel.activity.every((event) => event.kind !== "decision" || event.decision.category !== "anomaly_dismissal"), "activity excludes anomaly dismissals");
check(!actModel.activity.some((event) => event.at === nowMs - 1000), "anomaly dismissal newest event excluded");
eq(Object.keys(actModel.activity[0]).sort(), ["at", "kind", "unit"], "unit activity shape");
eq(Object.keys(actModel.activity[1]).sort(), ["at", "entry", "kind"], "finished activity shape");
eq(Object.keys(actModel.activity[2]).sort(), ["at", "decision", "kind"], "decision activity shape");
eq(Object.keys(actModel.activity[4]).sort(), ["at", "kind", "pending"], "needs activity shape");
eq(Object.keys(actModel.activity[5]).sort(), ["anomaly", "at", "kind"], "anomaly activity shape");
eq(actModel.activity[0].unit.item.id, 300, "recent unit activity");
eq(actModel.activity[1].entry.item.id, 400, "finished activity entry");
eq(actModel.activity[4].pending.question, "q", "needs activity pending");
eq(actModel.activity[5].anomaly.text, "t", "anomaly activity item");
`)
}

func checkRedesignModelUnknownShapeAndImmutability(t *testing.T, ctx context.Context) {
	t.Helper()
	evaluateRedesignModelChecks(t, ctx, redesignModelFixtureJS+`
const empty = mod.buildModel(null, "", undefined, undefined);
eq([empty.projects, empty.project, empty.ctx.single, empty.units, empty.tasks, empty.rootUnits, empty.finished, empty.finishedUnits, empty.landedCounts, empty.needs, empty.sessions, empty.anomalies, empty.anomalyGroups, empty.decisions, empty.stats, empty.trains, empty.shelved, empty.shelvedAvailable, empty.attention, empty.activity], [[], "", true, [], [], [], [], [], { hour: 0, eightHours: 0, day: 0 }, [], [], [], [], [], [], [], [], false, [], []], "null raw model");
check(Number.isFinite(empty.now) && empty.now > 0, "null raw now finite");
eq(empty.stageCounts, {}, "null raw stage counts");
eq(empty.anomalySummary, null, "null raw anomaly summary");

const weird = mod.buildModel({
  now: "bad",
  projects: [1, "", "p"],
  waiting: [null, 3, { project: "p" }],
  active: {
    tasks: [null, { project: "p", item: null, units: [null, { project: "p" }], all_units: "bad" }],
    units: "bad",
  },
  anomalies: [null, { project: "p", recipients: "bad" }],
  stats: [null, 1],
  finished: [null, { project: "p", item: {} }],
  decisions: [{ project: "p", source: "user" }],
  sessions: [null, {
    name: "", owner_units: [null], assignee_units: "bad", waits: [null],
    last_queried_at: "bad", wake: "wat",
    unread: "many", oldest_unread_at: "bad", oldest_unoffered_at: "bad",
  }],
}, "p", null, { now: 1700000000000 });
eq(weird.now, 1700000000000, "options.now fallback when raw.now invalid");
eq(weird.projects, ["p"], "projects filter non-strings");
eq([weird.tasks.length, weird.tasks[0].all.length, weird.tasks[0].total, weird.tasks[0].landed], [1, 0, 0, 0], "malformed task tolerated");
eq([weird.rootUnits.length, weird.needs.length, weird.anomalies.length, weird.stats.length, weird.finished.length, weird.decisions.length], [0, 1, 1, 0, 1, 1], "malformed arrays tolerated");
check(Number.isNaN(weird.needs[0].atMs) && Number.isNaN(weird.finished[0].at) && Number.isNaN(weird.decisions[0].atMs), "malformed times are NaN");
eq([weird.anomalies[0].age, weird.anomalies[0].recipients, weird.decisions[0].category], ["unknown", [], "user"], "malformed values normalized");
const weirdSession = weird.sessions.find((session) => session.name === "unnamed");
eq([weirdSession.owner, weirdSession.assignee, weirdSession.statusCounts, weirdSession.waits, weirdSession.flagged], [0, 0, [], [], false], "malformed session tolerated");
check(weirdSession.lastQueried === undefined && weirdSession.wake === undefined, "malformed optional fields undefined");
eq(weird.trains.map((group) => group.project), ["p"], "missing cache yields empty group");

const stringFallback = mod.buildModel({ now: "bad" }, "", {}, { now: nowIso });
eq(stringFallback.now, nowMs, "options.now string fallback");
const rawWins = mod.buildModel({ now: nowIso, projects: ["p"] }, "", {}, { now: 5 });
eq(rawWins.now, nowMs, "raw now prevents options fallback");
const dateFallback = mod.buildModel({ now: "bad" }, "", {}, { now: new Date(nowMs) });
eq(dateFallback.now, nowMs, "options.now Date fallback");
const invalidFallback = mod.buildModel({ now: "bad" }, "", {}, { now: "bad" });
check(Number.isFinite(invalidFallback.now) && invalidFallback.now > 0, "infinite fallback now finite");

const deepFreeze = (value) => {
  if (value !== null && typeof value === "object") {
    Object.freeze(value);
    for (const key of Object.keys(value)) deepFreeze(value[key]);
  }
  return value;
};
const frozenRaw = deepFreeze(clone(raw));
const frozenObserve = deepFreeze(clone(observe));
const beforeRaw = JSON.stringify(frozenRaw);
const beforeObserve = JSON.stringify(frozenObserve);
let froze = false;
try {
  mod.buildModel(frozenRaw, "", frozenObserve, Object.freeze({ now: 5 }));
  mod.buildModel(frozenRaw, "example/app", frozenObserve, Object.freeze({}));
} catch (error) {
  froze = true;
  failures.push("frozen input threw: " + error.message);
}
check(!froze, "frozen inputs accepted");
eq(JSON.stringify(frozenRaw), beforeRaw, "raw input unchanged");
eq(JSON.stringify(frozenObserve), beforeObserve, "observe input unchanged");
`)
}

func checkRedesignModelLandedCounts(t *testing.T, ctx context.Context) {
	t.Helper()
	evaluateRedesignModelChecks(t, ctx, `
const nowMs = Date.parse("2026-12-20T12:00:00Z");
const ended = (project, id, kind, status, minutesAgo) => ({
  project: project,
  item: { id: id, kind: kind, status: status },
  ended_at: new Date(nowMs - minutesAgo * 60000).toISOString(),
  task: null,
});
const raw = {
  now: new Date(nowMs).toISOString(),
  projects: ["p", "q"],
  finished: [
    ended("p", 1, "unit", "Landed", 59),
    ended("p", 2, "unit", "Landed", 61),
    ended("p", 3, "unit", "Landed", 7 * 60 + 59),
    ended("p", 4, "unit", "Landed", 8 * 60 + 1),
    ended("p", 5, "unit", "Landed", 23 * 60 + 59),
    ended("p", 6, "unit", "Landed", 24 * 60 + 1),
    ended("p", 7, "unit", "Completed", 30),
    ended("p", 8, "unit", "Withdrawn", 30),
    ended("p", 9, "task", "Completed", 30),
    ended("q", 10, "unit", "Landed", 30),
    ended("p", 11, "unit", "Landed", 60),
    ended("p", 12, "unit", "Landed", -1),
  ],
};
eq(mod.buildModel(raw, "", {}, {}).landedCounts, { hour: 3, eightHours: 5, day: 7 }, "landed units of every project in the last hour, 8 hours and day");
eq(mod.buildModel(raw, "p", {}, {}).landedCounts, { hour: 2, eightHours: 4, day: 6 }, "landed units of the selected project only");
`)
}

// redesignTimeCountModule stands in for /shared/time.js on the time counting
// page: it re-exports the real module and records every parseTime argument.
const redesignTimeCountModule = `import * as real from "/shared/time-real.js";
export * from "/shared/time-real.js";
export function parseTime(value) {
  (globalThis.__timeParses || (globalThis.__timeParses = [])).push(value);
  return real.parseTime(value);
}
`

// openRedesignModelTimeCountPage serves the embedded web files from a blank
// page like openRedesignModelTestPage, with /shared/time.js replaced by
// redesignTimeCountModule and the real module at /shared/time-real.js.
func openRedesignModelTimeCountPage(t *testing.T) context.Context {
	t.Helper()
	realTime := readSharedWebFile(t, "shared/time.js")
	files := http.FileServerFS(WebFS())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/blank":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><html lang=\"en\"><body></body></html>")
		case "/shared/time.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = io.WriteString(w, redesignTimeCountModule)
		case "/shared/time-real.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = io.WriteString(w, realTime)
		default:
			files.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	ctx := browser.New(t)
	setHomepageBrowserTimezone(t, ctx, "UTC")
	if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/blank")); err != nil {
		t.Fatalf("failed to open blank time counting page: %v", err)
	}
	return ctx
}

// checkRedesignModelTimeCache checks that building the model reuses parsed time
// strings up to its 20,000-string bound and parses each as the uncached parser.
func checkRedesignModelTimeCache(t *testing.T, ctx context.Context) {
	t.Helper()
	evaluateRedesignModelChecks(t, ctx, redesignModelFixtureJS+`
const time = await import("/shared/time-real.js");
const parsed = () => (globalThis.__timeParses || []).filter((value) => typeof value === "string");
const build = (input) => {
  globalThis.__timeParses = [];
  const model = mod.buildModel(clone(input), "", {}, { now: nowMs });
  return { model, parses: parsed() };
};

const first = build(raw);
check(first.parses.length > 0, "the first build parses the time strings of the response");
const known = new Set(first.parses);
eq(known.size, first.parses.length, "the first build parses each distinct time string once");
eq(build(raw).parses, [], "a second build from the same time strings parses none of them again");
const changed = clone(raw);
changed.decisions[0].at = "2026-12-20T11:58:00.250Z";
eq(build(changed).parses, ["2026-12-20T11:58:00.250Z"], "a changed time string is parsed alone");
known.add("2026-12-20T11:58:00.250Z");

const limit = 20000;
const decisionsAt = (times) => ({
  now: times[0],
  projects: ["p"],
  waiting: [],
  active: { tasks: [], units: [] },
  anomalies: [],
  stats: [],
  finished: [],
  sessions: [],
  decisions: times.slice(1).map((at, index) => ({
    project: "p", id: index + 1, source: "user", question: "Q", options: [], choice: "C",
    reason: "", undo: "", by: "u", at, corrected_at: null, item: null, category: "user",
    dismiss_anomaly_ids: [],
  })),
});
const fresh = (count, base) => Array.from({ length: count }, (_, index) =>
  new Date(Date.UTC(2031, 0, 1) + (base + index) * 1000).toISOString());
const fill = fresh(limit - known.size, 0);
eq(build(decisionsAt(fill)).parses.length, fill.length, "new strings up to the limit are parsed once");
eq(build(decisionsAt(fill)).parses, [], "the cache holds the limit of strings");
const over = [...fill, fresh(1, limit)[0]];
eq(build(decisionsAt(over)).parses, [over[over.length - 1]], "one string beyond the limit is parsed");
eq(build(decisionsAt(fill)).parses.length, fill.length, "the string beyond the limit cleared the cache");

const inputs = [
  "2026-12-20T12:00:00Z", "2026-12-20T12:00:00.123456789Z", "2026-12-20T20:00:00+08:00",
  "2026-12-20t12:00:00z", "2024-02-29T00:00:00Z", "2026-12-20T12:00:00.5-05:30",
  " 2026-12-20T12:00:00Z", "2026-12-20T12:00Z", "2026-12-20T12:00:00+0800",
  "2026-12-20T12:00:00.1234567890Z", "2026-12-31T23:59:60Z", "2026-02-29T00:00:00Z",
  "2026-13-01T00:00:00Z", "2026-12-20T24:00:00Z", "2026-12-20T12:00:00+24:00",
  "2026-12-20 12:00:00Z", "not-a-time", "", null, undefined, 0, 1767225600000, {}, [],
];
const oddRaw = decisionsAt(["2026-12-20T12:00:00Z", ...inputs]);
for (const round of ["first", "cached"]) {
  const model = build(oddRaw).model;
  const got = model.decisions.map((decision) => decision.atMs);
  const want = inputs.map((value) => time.parseTime(value));
  eq(got.length, want.length, round + " build keeps every decision");
  for (let index = 0; index < inputs.length; index += 1) {
    check(Object.is(got[index], want[index]),
      round + " build parses " + JSON.stringify(inputs[index]) + " as " + want[index] + ", got " + got[index]);
  }
}
`)
}
