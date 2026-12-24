// Stress data the redesigned main page is measured on: 8 projects, 60 open
// tasks, about 1,800 open units with dependencies, 45 sessions, 400
// anomalies, 6,000 decisions, 5,000 finished items and busy merge trains.
// Some titles are very long and some are Chinese. Deterministic. Loaded as a
// classic script, it defines stressData(nowMs), which returns the dashboard
// response and the observe answers of each project.

const LONG = "Migrate the notification delivery pipeline to the unified event contract, including retries, shelving, wake confirmation and every legacy call site that still reads the old list endpoint, without changing behavior for projects that have not enabled the train module";
const CJK = "统一通知事件契约并迁移全部旧调用点，覆盖重试、搁置与唤醒确认，不改变未启用合并列车的项目的行为";
const PROJECTS = ["acme/platform", "acme/web-console", "acme/mobile", "acme/data-pipeline-with-a-very-long-repository-name", "acme/docs", "acme/infra", "acme/sdk", "acme/tools"];
const KINDS = ["overdue", "shared-idle-prerequisite", "target-commit-unrecorded", "ref-unrecorded", "over-limit", "content-incorrect", "wait-overdue", "issue-state-mismatch", "origin-unknown", "branch-missing", "commits-after-submit", "issue-unrecorded"];

function random(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function stressData(nowMs) {
  const rand = random(716);
  const pick = (values) => values[Math.floor(rand() * values.length)];
  const at = (minutesAgo) => new Date(nowMs - minutesAgo * 60000).toISOString();
  const architects = Array.from({ length: 4 }, (_, i) => `architect-${String.fromCharCode(97 + i)}`);
  const engineers = Array.from({ length: 41 }, (_, i) => `engineer-${String(i + 1).padStart(2, "0")}`);
  let id = 100;
  const title = (n) => (n % 29 === 0 ? LONG : n % 31 === 0 ? CJK : `${pick(["Add", "Fix", "Refactor", "Remove", "Test", "Expose"])} ${pick(["peers wake", "segment recipients", "CI history", "issue comments", "shelved changes", "train events", "session addresses", "golden records"])} ${pick(["storage", "queries", "handlers", "schema", "integration", "metrics"])}`);
  const item = (project, kind, status, n) => {
    id += 1;
    return { id, kind, title: title(n), issue: `${project}#${id}`, status };
  };
  const statuses = ["Created", "Created", "Created", "Created", "Created", "Dispatched", "Dispatched", "In progress", "In progress", "Returned", "Submitted", "Approved", "Boarded", "Unboarded", "Created", "Dispatched", "In progress", "Submitted", "Created", "Boarded"];

  const owned = new Map([...architects, ...engineers].map((name) => [name, { owner: [], assignee: [] }]));
  const unitEntry = (project, n, earlier) => {
    const status = statuses[Math.floor(rand() * statuses.length)];
    const queued = status === "Created" || status === "Dispatched";
    const session = queued && status === "Created" ? architects[n % architects.length] : engineers[n % engineers.length];
    const role = status === "Created" ? "owner" : "assignee";
    const entry = { project, item: item(project, "unit", status, n), session, session_role: role, status_at: at(1 + rand() * rand() * 4000), usual_seconds: rand() < 0.1 ? null : Math.round(120 + rand() * 3000), usual_count: 5 + Math.floor(rand() * 300), blocked: [], waits: [] };
    if (queued && earlier.length && rand() < 0.75) {
      const count = 1 + Math.floor(rand() * 3);
      for (let k = 0; k < count; k += 1) {
        const dep = earlier[Math.floor(rand() * earlier.length)];
        if (!entry.blocked.some((block) => block.item.id === dep.item.id)) entry.blocked.push({ kind: "dependency", text: `waiting for Unit ${dep.item.id} to land`, item: dep.item });
      }
    }
    if (rand() < 0.04) entry.waits.push({ project, id: id * 3, kind: pick(["answer", "load", "conflict", "external"]), waited_session: pick(architects), waited_item: null, reason: "The owner has to answer an open question about the contract before the next work item can start.", started_at: at(5 + rand() * 300), work_item: null });
    owned.get(session)[role].push({ project, item: entry.item });
    owned.get(architects[n % architects.length]).owner.push({ project, item: entry.item });
    return entry;
  };

  const tasks = [];
  let n = 0;
  for (let t = 0; t < 60; t += 1) {
    const project = PROJECTS[t % PROJECTS.length];
    const task = item(project, "task", "Created", t * 7 + 1);
    const units = [];
    const size = 8 + Math.floor(rand() * 40);
    for (let u = 0; u < size; u += 1) units.push(unitEntry(project, (n += 1), units));
    const landed = Array.from({ length: Math.floor(rand() * 30) }, () => ({ project, item: item(project, "unit", "Landed", (n += 1)), session: pick(engineers), session_role: "assignee", status_at: at(rand() * 9000), usual_seconds: null, usual_count: 0, blocked: [], waits: [] }));
    tasks.push({ project, item: task, owner: architects[t % architects.length], summary: `${size + landed.length} units`, waits: [], units, total_units: size + landed.length, landed_units: landed.length, all_units: [...landed, ...units] });
  }
  const rootUnits = [];
  for (let u = 0; u < 300; u += 1) rootUnits.push(unitEntry(PROJECTS[u % PROJECTS.length], (n += 1), rootUnits));

  const waiting = Array.from({ length: 12 }, (_, i) => ({
    project: PROJECTS[i % PROJECTS.length],
    id: i + 1,
    kind: i % 3 === 0 ? "blocker" : "decision",
    question: i % 4 === 0 ? `${LONG}?` : `Question ${i + 1}: may the container service be redeployed from main now?`,
    context: "The service on main carries three landed fixes. Two units are still on the merge train and one of them changes the schema, so a redeploy now needs a second one after it lands. ".repeat(i % 3 === 0 ? 4 : 1),
    options: ["Redeploy now", "Wait for the train to drain", "Redeploy tonight"],
    recommendation: "Wait for the train to drain; it is about forty minutes.",
    raised_by: pick(architects),
    raised_at: at(20 + i * 95),
    item: tasks[i].units[0].item,
  }));

  const anomalies = [];
  for (let i = 0; i < 400; i += 1) {
    const kind = KINDS[Math.floor(rand() * rand() * KINDS.length)];
    anomalies.push({ project: PROJECTS[Math.floor(rand() * rand() * PROJECTS.length)], id: i + 1, kind, item: null, text: `Unit ${200 + i} matches ${kind}: the expected event was not recorded within the time limit set by the project rules.`, since: at(rand() * rand() * 6000), recipients: i % 13 === 0 ? [] : [architects[i % architects.length]] });
  }
  const byKind = KINDS.map((kind, i) => ({ kind, raised: 4000 - i * 310, cleared: 600 - i * 40, dismissed: 3200 - i * 260, recurring: 2500 - i * 200 }));
  const reason = (i) => `Deferred batch ${i + 1}: these units stay behind the current fixes by the user's priority decision, with unmet recorded dependencies; the owner dispatches them when priority and dependencies allow. No user action is needed.`;
  const window = (scale) => ({ raised: 21000 * scale, cleared: 3400 * scale, dismissed: 16800 * scale, recurring: 12000 * scale, by_kind: byKind.map((entry) => ({ ...entry, raised: entry.raised * scale, cleared: entry.cleared * scale, dismissed: entry.dismissed * scale, recurring: entry.recurring * scale })), top_dismiss_reasons: Array.from({ length: 5 }, (_, i) => ({ reason: reason(i), dismissed: 900 - i * 120, kinds: [KINDS[i]] })) });

  const decisions = [];
  for (let i = 0; i < 6000; i += 1) {
    const category = i % 20 === 0 ? "user" : i % 20 < 3 ? "agent" : "anomaly_dismissal";
    const batch = Math.floor(i / 14);
    decisions.push({ project: PROJECTS[i % PROJECTS.length], id: i + 1, source: category === "user" ? "user" : "session", question: category === "anomaly_dismissal" ? `Dismiss anomaly ${i}?` : `Decision ${i + 1}: ${i % 7 === 0 ? LONG : "which contract version applies to the wake confirmation"}?`, options: ["Option A", "Option B"], choice: category === "anomaly_dismissal" ? "Dismiss" : "Implement everything else to the integer contract and treat zero as omission until the upstream change lands.", reason: category === "anomaly_dismissal" ? reason(batch % 40) : "It keeps the existing call sites working while the new contract lands.", undo: category === "agent" ? "Revert the unit." : "", by: pick(architects), at: category === "anomaly_dismissal" ? at(10 + batch * 9) : at(5 + i * 1.6), corrected_at: i % 240 === 0 ? at(3) : null, item: null, category, dismiss_anomaly_ids: category === "anomaly_dismissal" ? [i] : [] });
  }

  const finished = Array.from({ length: 5000 }, (_, i) => {
    const project = PROJECTS[i % PROJECTS.length];
    return { project, item: item(project, i % 40 === 0 ? "task" : "unit", i % 40 === 0 ? "Completed" : i % 55 === 0 ? "Withdrawn" : "Landed", i), ended_at: at(3 + i * 2), task: i % 40 === 0 ? null : tasks[i % tasks.length].item };
  });

  const sessions = [...architects, ...engineers].map((name, i) => ({
    name: i === 7 ? "engineer-with-an-unusually-long-session-name-for-the-nightly-migration-rehearsal" : name,
    owner_units: owned.get(name).owner,
    assignee_units: owned.get(name).assignee,
    waits: i % 9 === 5 ? [{ project: PROJECTS[0], id: 9000 + i, kind: "answer", waited_session: architects[0], waited_item: null, reason: "Is the CSV export in scope for this task?", started_at: at(18 + i), work_item: null }] : [],
    last_recorded: at(rand() * 40),
    registered_at: at(600 + i * 30),
    last_received: i % 15 === 4 ? null : at(rand() * 3),
    no_telemetry_received: i % 15 === 4,
    last_queried_at: at(rand() * 10),
    wake: i % 11 === 0 ? "ineffective" : "peers",
  }));

  const days = Array.from({ length: 30 }, (_, i) => new Date(nowMs - (29 - i) * 86400000).toISOString().slice(0, 10));
  const phase = (kind, from, fromLabel, to, toLabel, median, count) => ({ kind, name: `${from}..${to}`, from, from_label: fromLabel, to, to_label: toLabel, median_seconds: median, count, trend: days.map((date, i) => ({ date, median_seconds: Math.round(median * (0.6 + 0.8 * Math.abs(Math.sin(i / 4)))), count: 20 + (i % 9) * 11 })) });
  const stats = PROJECTS.map((project, p) => {
    const scale = 40 * (p + 1);
    const outcomes = days.map((date, i) => ({ date, units_landed: Math.round(scale * (1 + Math.sin(i / 3))), units_completed: i % 5, work_items_completed: Math.round(scale * 3.4 * (1 + Math.sin(i / 2.5))), tasks_completed: i % 4 }));
    const tokens = days.map((date, i) => {
      const input = Math.round(9e8 * (p + 1) * (1.2 + Math.sin(i / 3)));
      return { date, sum: input * 16, input, output: Math.round(input * 0.2), cache_read: Math.round(input * 14.8), cache_creation: 0 };
    });
    const total = (rows, key) => rows.reduce((sum, row) => sum + row[key], 0);
    return {
      project,
      phases: [
        phase("unit", "created", "Created", "dispatched", "Dispatched", 293, 3150), phase("unit", "dispatched", "Dispatched", "started", "In progress", 29, 3151), phase("unit", "started", "In progress", "submitted", "Submitted", 2234, 5278), phase("unit", "submitted", "Submitted", "approved", "Approved", 115, 4194), phase("unit", "submitted", "Submitted", "returned", "Returned", 277, 1084), phase("unit", "returned", "Returned", "started", "In progress", 14, 1091), phase("unit", "approved", "Approved", "boarded", "Boarded", 55, 3168), phase("unit", "approved", "Approved", "started", "In progress", 1646, 423), phase("unit", "boarded", "Boarded", "landed", "Landed", 589, 3148), phase("unit", "boarded", "Boarded", "unboarded", "Unboarded", 649, 549), phase("unit", "unboarded", "Unboarded", "boarded", "Boarded", 138, 529), phase("unit", "unboarded", "Unboarded", "returned", "Returned", 71, 107),
        phase("work-item", "created", "Created", "started", "In progress", 722, 10485), phase("work-item", "started", "In progress", "completed", "Completed", 319, 10490), phase("work-item", "completed", "Completed", "reopened", "Reopened", 511, 206), phase("task", "created", "Created", "completed", "Completed", 1432800, 320),
      ],
      returned: { count: scale * 31, trend: days.map((date, i) => ({ date, count: Math.round(scale * (1 + Math.cos(i / 2))) })) },
      ci: { median_seconds: 742, count: 5120, trend: days.map((date, i) => ({ date, median_seconds: 700 + 60 * (i % 5), count: 150 + i })) },
      tokens: { sum: total(tokens, "sum"), input: total(tokens, "input"), output: total(tokens, "output"), cache_read: total(tokens, "cache_read"), cache_creation: 0, trend: tokens },
      reported_content: { required: 245300 + p, missing: 212, mismatched: 44, corrected: 2210 },
      outcomes: { units_landed: total(outcomes, "units_landed"), units_completed: total(outcomes, "units_completed"), work_items_completed: total(outcomes, "work_items_completed"), tasks_completed: total(outcomes, "tasks_completed"), trend: outcomes },
    };
  });

  const sha = (seed) => Array.from({ length: 40 }, (_, i) => "0123456789abcdef"[(seed * 7 + i * 11) % 16]).join("");
  const trains = {};
  PROJECTS.forEach((project, p) => {
    const targets = ["main", "release/2026.12", "hotfix/urgent-rollback-of-the-notification-contract"].map((target, t) => ({ target, source: "configured", phase: t === 0 ? "running" : p === 3 && t === 1 ? "failed" : "idle", cursor: 100 + p, head: sha(p * 10 + t), next_base: sha(p * 10 + t + 1), open_segments: t === 0 ? 14 : 0, failed_segments: t === 0 ? 2 : p === 3 && t === 1 ? 1 : 0, broken: p === 5 && t === 2, paused: p === 6 && t === 1, observed_at: at(0.2) }));
    trains[project] = {
      fleet: { schema: "devflow.observe.fleet/v1", targets },
      report: { schema: "devflow.observe.report/v1", targets: [{ target: "main", landed: Array.from({ length: 40 }, (_, i) => ({ segment_id: 900 - i, tag: `#${4000 - i}`, base: sha(i), head: sha(i + 1), landed_at: at(8 + i * 17), duration_seconds: 500 + (i % 7) * 90 })) }], errors: [] },
      details: { main: { schema: "devflow.observe.train/v1", target: "main", segments: Array.from({ length: 14 }, (_, i) => ({ id: 950 + i, position: i + 1, kind: "segment", state: i === 3 || i === 9 ? "failed" : i === 0 ? "checking" : "queued", phase: i === 0 ? "checking" : "queued", tag: `#${4100 + i}`, requested_by: engineers[i], age_seconds: 300 + i * 420, blocker: i === 0 ? { reason: "waiting_for_check", detail: "5 required checks pending: go-test-l2, go-test-scenarios, go-test-ledger, go-test-services, check" } : { reason: "waiting_for_predecessor", detail: `waits for segment ${949 + i}` }, failure: i === 3 || i === 9 ? "check go-test-scenarios failed: 3 scenarios, see the run for details" : null })) } },
    };
  });

  const dashboard = {
    now: new Date(nowMs).toISOString(),
    projects: PROJECTS,
    waiting,
    active: { tasks, units: rootUnits },
    anomalies,
    anomaly_summary: { active: anomalies.length, windows: { "7d": window(1), "30d": window(3) }, improvement_signals: Array.from({ length: 300 }, (_, i) => ({ reason: reason(i), dismissed: 600 - i, kinds: [KINDS[i % KINDS.length], KINDS[(i + 3) % KINDS.length]], last_at: at(i * 40) })), active_details: anomalies.map((anomaly, i) => ({ id: anomaly.id, recurrence: i % 6, related_dismiss_reason: i % 4 === 0 ? reason(i % 40) : "", related_dismiss_count: i % 4 === 0 ? 3 : 0, improvement_reason: "", improvement_dismissed: 0 })) },
    stats,
    finished,
    decisions,
    sessions,
    shelved_changes: Array.from({ length: 6 }, (_, i) => ({ source: "github", sequence: 88100 + i, failures: 3 + i, last_error: "project not found for repository id 99817", first_failed_at: at(900 - i * 10), last_failed_at: at(40 + i) })),
  };
  return { dashboard, trains };
}
