package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

type redesignNowUnitsCheckResult struct {
	Failures []string `json:"failures"`
	Checks   int      `json:"checks"`
}

func evaluateRedesignNowUnitsChecks(t *testing.T, ctx context.Context, body string) {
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
  const mod = await import("/redesign/views/units.js");
  const i18n = await import("/shared/i18n.js");
  const uiStore = () => {
    const state = new Map();
    return {
      get(key, fallback) { return state.has(key) ? state.get(key) : fallback; },
      set(key, value) { state.set(key, value); },
      has(key) { return state.has(key); },
      delete(key) { return state.delete(key); },
    };
  };
  let fixture = document.getElementById("fixture");
  if (!fixture) {
    fixture = document.createElement("div");
    fixture.id = "fixture";
    document.body.appendChild(fixture);
  }
  const append = (node) => {
    fixture.replaceChildren(node);
    return node;
  };
  const textOf = (node) => (node ? node.textContent : "");
`
	const suffix = `
  return { failures: failures, checks: checks };
})()`
	got := homepageEval[redesignNowUnitsCheckResult](t, ctx, prefix+body+suffix)
	if len(got.Failures) != 0 {
		t.Errorf("units checks failed (%d of %d):\n%s", len(got.Failures), got.Checks, strings.Join(got.Failures, "\n"))
	}
	if got.Checks == 0 {
		t.Error("units test evaluated zero checks")
	}
}

// TestRedesignNowUnits verifies the shared unit row, details, wait and task row
// helpers that the Now and Work views build their unit rows from.
func TestRedesignNowUnits(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModelTestPage(t, "UTC")

	t.Run("messageText and displayContext", func(t *testing.T) {
		evaluateRedesignNowUnitsChecks(t, ctx, `
  i18n.setLocale("en");
  eq(mod.messageText("Now"), "Now", "plain string unchanged in en");
  eq(mod.messageText({ key: "Paused" }), "Paused", "descriptor en");
  eq(mod.messageText({ key: "{n} decisions need you", one: "{n} decision needs you", count: 1 }),
    "1 decision needs you", "singular descriptor en");
  eq(mod.messageText({ key: "{n} decisions need you", one: "{n} decision needs you", count: 3 }),
    "3 decisions need you", "plural descriptor en");
  const nested = { key: "Train {name}: {state}", params: { name: "app main", state: { key: "Paused" } } };
  eq(mod.messageText(nested), "Train app main: Paused", "nested descriptor en");
  i18n.setLocale("zh");
  eq(mod.messageText("Now"), "Now", "recorded plain string unchanged in zh");
  eq(mod.messageText("Paused"), "Paused", "recorded status text unchanged in zh");
  eq(mod.messageText({ key: "Paused" }), "已暂停", "descriptor zh");
  eq(mod.messageText(nested), "合并列车 app main：已暂停", "nested descriptor zh");
  const nestedCount = {
    key: "{what}: {reason}",
    params: {
      what: { key: "Waiting for machine load" },
      reason: { key: "{n} decisions", one: "a decision", count: 2, params: {} },
    },
  };
  eq(mod.messageText(nestedCount), "等本机负载：2 个决定", "nested counted descriptor zh");
  eq(mod.messageText(null), "", "null message text");
  eq(mod.messageText(undefined), "", "undefined message text");
  const frozen = Object.freeze({ marker: 7, ui: uiStore() });
  const model = { now: 1234, ctx: { single: true } };
  const display = mod.displayContext(model, frozen);
  check(display !== frozen, "displayContext returns a copy");
  eq(display.single, true, "displayContext injects single");
  eq(display.now, 1234, "displayContext injects now");
  eq(display.marker, 7, "displayContext keeps other fields");
  check(!("single" in frozen) && !("now" in frozen), "displayContext does not mutate ctx");
  const multi = mod.displayContext({ now: 50, ctx: { single: false } }, { marker: 1 });
  eq(multi.single, false, "displayContext single false");
  eq(multi.now, 50, "displayContext now fallback");
  eq(multi.project, "", "displayContext multi project empty");
  const selected = mod.displayContext({
    now: 80, ctx: { single: true }, project: "example/app",
    projects: ["example/app", "example/web"],
  }, {});
  eq(selected.project, "example/app", "displayContext keeps selected project");
  const sole = mod.displayContext({
    now: 80, ctx: { single: true }, project: "", projects: ["example/app"],
  }, {});
  eq(sole.project, "example/app", "displayContext derives sole registered project");
  const many = mod.displayContext({
    now: 80, ctx: { single: false }, project: "example/app",
    projects: ["example/app", "example/web"],
  }, {});
  eq(many.project, "example/app", "displayContext keeps explicit project with single false");
  i18n.setLocale("en");
`)
	})

	t.Run("waitPhrase and waitLine", func(t *testing.T) {
		evaluateRedesignNowUnitsChecks(t, ctx, `
  i18n.setLocale("en");
  const now = Date.parse("2026-12-20T12:00:00Z");
  const view = { single: true, now };
  eq(mod.waitPhrase({ kind: "answer", waited_session: "architect" }, view),
    "Waiting for an answer from architect", "answer phrase");
  eq(mod.waitPhrase({ kind: "answer" }, view),
    "Waiting for an answer from no session", "answer missing session");
  eq(mod.waitPhrase({ kind: "load" }, view), "Waiting for machine load", "load phrase");
  eq(mod.waitPhrase({ kind: "conflict", waited_item: { issue: "example/app#12", id: 12 } }, view),
    "Waiting because of a conflict with #12", "conflict phrase single");
  const scopedView = { single: true, project: "example/app", now };
  eq(mod.waitPhrase({ kind: "conflict", waited_item: { issue: "example/app#12", id: 12 } }, scopedView),
    "Waiting because of a conflict with #12", "conflict phrase selected project");
  eq(mod.waitPhrase({ kind: "conflict", waited_item: { issue: "example/web#12", id: 12 } }, scopedView),
    "Waiting because of a conflict with web#12", "conflict phrase cross project");
  eq(mod.waitPhrase({ kind: "conflict" }, view),
    "Waiting because of a conflict with an item", "conflict missing item");
  eq(mod.waitPhrase({ kind: "external" }, view),
    "Waiting for an external condition", "external phrase");
  eq(mod.waitPhrase({ kind: "mystery" }, view), "Waiting (mystery)", "unknown kind phrase");
  eq(mod.waitPhrase({}, view), "Waiting (unknown kind)", "missing kind phrase");
  eq(mod.waitPhrase(null, view), "Waiting (unknown kind)", "null wait phrase");
  const line = append(mod.waitLine({
    kind: "answer", waited_session: "architect", reason: "Which environment?",
    started_at: "2026-12-20T11:50:00Z", work_item: { title: "Deploy" },
  }, view));
  check(textOf(line).includes("Deploy · Waiting for an answer from architect: Which environment?"),
    "waitLine subject and phrase");
  eq(textOf(line.querySelector(".muted.nowrap")), "10m", "waitLine elapsed");
  const unknown = mod.waitLine({ kind: "load", reason: "", started_at: "bad" }, view);
  check(textOf(unknown).includes("Waiting for machine load: no reason"), "waitLine no reason");
  check(textOf(unknown).includes("time unknown"), "waitLine time unknown");
  i18n.setLocale("zh");
  const zhLine = mod.waitLine({
    kind: "load", reason: "r", started_at: "2026-12-20T11:50:00Z", work_item: { title: "Now" },
  }, view);
  check(textOf(zhLine).includes("Now · 等本机负载：r"), "waitLine zh subject and phrase");
  i18n.setLocale("en");
`)
	})

	t.Run("waitLine load registration", func(t *testing.T) {
		evaluateRedesignNowUnitsChecks(t, ctx, `
  i18n.setLocale("en");
  const now = Date.parse("2026-12-20T12:00:00Z");
  const view = { single: true, now };
  const loadWait = {
    kind: "load", reason: "waiting", started_at: "2026-12-20T11:50:00Z",
    host_load1: 13.2, host_cpus: 128, host_mem_available_ratio: 0.92,
  };
  const line = append(mod.waitLine(loadWait, view));
  check(textOf(line).includes("at registration: load 13.2 on 128 CPUs, 92% memory available"),
    "load wait line shows registration load");
  const emptyWait = {
    kind: "load", reason: "waiting", started_at: "2026-12-20T11:50:00Z",
    host_load1: null, host_cpus: null, host_mem_available_ratio: null,
  };
  const emptyLine = append(mod.waitLine(emptyWait, view));
  check(!textOf(emptyLine).includes("at registration"), "load wait without sample has no registration load");
  i18n.setLocale("zh");
  const zhLine = append(mod.waitLine(loadWait, view));
  check(textOf(zhLine).includes("登记时负载 13.2，128 核，可用内存 92%"),
    "load wait line shows registration load in Chinese");
  i18n.setLocale("en");
`)
	})

	t.Run("unitDetails", func(t *testing.T) {
		evaluateRedesignNowUnitsChecks(t, ctx, `
  i18n.setLocale("en");
  const now = Date.parse("2026-12-20T12:00:00Z");
  const view = { single: true, now };
  const taskItem = { id: 9, kind: "task", title: "Task nine", issue: "example/app#9", status: "In progress" };
  const depItem = { id: 17, kind: "unit", title: "Unit seventeen", issue: "example/app#17", status: "In progress" };
  const dependents = Array.from({ length: 30 }, (_, index) => ({
    item: { id: 200 + index, kind: "unit", title: "Dependent " + (200 + index), issue: "example/app#" + (200 + index), status: "Queued" },
    stage: "queued",
  }));
  const unit = {
    key: "example/app:110", project: "example/app",
    item: { id: 110, kind: "unit", title: "Chart", issue: "example/app#110", status: "Dispatched" },
    status: "Dispatched", stage: "queued", session: "engineer", role: "assignee",
    at: Date.parse("2026-12-20T10:00:00Z"), usual: 90, usualCount: 6,
    blocked: [{ kind: "pending", text: "pending block", item: null }],
    deps: [{ item: depItem, unit: { status: "In progress", stage: "in-progress" }, text: "waiting for Unit 17 to land", until: "landed" }],
    pending: [
      { kind: "pending", text: "Waiting for a decision: Deploy to test?", item: null },
      { kind: "dependency", text: "Blocked on decision", item: null },
    ],
    waits: [{ id: 1, kind: "answer", waited_session: "architect", reason: "Which one?",
      started_at: "2026-12-20T11:50:00Z", work_item: null }],
    dependents,
    task: { project: "example/app", item: taskItem },
  };
  const node = append(mod.unitDetails(unit, view));
  const rowText = (prefix) => {
    const row = Array.from(node.querySelectorAll(".detail-row")).find((entry) => entry.textContent.startsWith(prefix));
    return row ? row.textContent : "";
  };
  check(rowText("Task").includes("#9") && rowText("Task").includes("Task nine"), "task row");
  check(rowText("Project") === "", "single context hides project row");
  check(rowText("Assignee").includes("engineer"), "assignee row");
  check(rowText("In this status since").includes("2026-12-20 10:00:00 UTC+00:00"), "status time row");
  check(rowText("Usual duration").includes("1m (median of 6 records)"), "usual duration row");
  const blockedRow = Array.from(node.querySelectorAll(".detail-row")).find((row) => row.textContent.startsWith("Blocked by"));
  check(blockedRow, "blocked by row");
  check(blockedRow.querySelector("a.ref"), "structured dependency link");
  check(blockedRow.textContent.includes("Unit seventeen"), "dependency title");
  check(blockedRow.textContent.includes("In progress"), "dependency status");
  eq(blockedRow.querySelector(".detail-list li").textContent,
    "#17 Unit seventeen In progress · waiting for it to land",
    "dependency is described by the event it waits for");
  check(!blockedRow.textContent.includes("Unit 17"), "dependency text omits the unit number");
  check(node.textContent.includes("Waiting for a decision"), "pending label");
  check(node.textContent.includes("Waiting for a decision: Deploy to test?"), "pending text");
  check(node.textContent.includes("Blocked"), "null-item dependency label");
  check(node.textContent.includes("Blocked on decision"), "null-item dependency text");
  eq(node.querySelectorAll(".wait-line").length, 1, "open wait line");
  check(node.textContent.includes("Waiting for an answer from architect: Which one?"), "open wait text");
  const unblocksRow = Array.from(node.querySelectorAll(".detail-row")).find((row) => row.textContent.startsWith("Unblocks"));
  eq(unblocksRow.querySelectorAll(".ref-list > .dep").length, 24, "unblocks capped at 24");
  const unblockLinks = Array.from(unblocksRow.querySelectorAll("a.ref"));
  check(unblockLinks[23].getAttribute("aria-label").includes("example/app#223 Dependent 223"), "last shown unblock");
  check(unblocksRow.textContent.includes("and 6 more"), "unblocks remainder");

  const multiView = { single: false, now };
  const multi = append(mod.unitDetails({
    ...unit,
    deps: [
      { item: null, text: "Raw blocked note" },
      { item: depItem, unit: null, text: "" },
    ],
    pending: [],
    waits: [],
    dependents: [],
    task: null,
  }, multiView));
  check(multi.textContent.includes("Project") && multi.textContent.includes("example/app"), "multi project row");
  check(multi.textContent.includes("Raw blocked note"), "null item dependency text");
  check(multi.querySelector(".detail-row a.ref").getAttribute("aria-label").includes("app#17"), "multi issue label");
  check(multi.textContent.includes("Blocked"), "null item dependency label");

  const scopedView = { single: true, project: "example/app", now };
  const scoped = append(mod.unitDetails({
    ...unit,
    task: null,
    deps: [{
      item: { id: 17, kind: "unit", title: "Unit seventeen", issue: "example/web#17", status: "In progress" },
      unit: null, text: "waiting for Unit 17 to land",
    }],
    pending: [],
    waits: [{
      kind: "conflict", waited_item: { issue: "example/web#22", title: "Other" },
      reason: "keep scope", started_at: "2026-12-20T11:50:00Z",
    }],
    dependents: [],
  }, scopedView));
  const scopedBlocked = Array.from(scoped.querySelectorAll(".detail-row"))
    .find((row) => row.textContent.startsWith("Blocked by"));
  check(Boolean(scopedBlocked), "scoped blocked row");
  eq(scopedBlocked.querySelector("a.ref").textContent, "web#17", "scoped cross-project blocked label keeps repo");
  check(scoped.textContent.includes("Unit seventeen") && scoped.textContent.includes("In progress"),
    "scoped dependency title and status");
  check(scoped.textContent.includes("Waiting because of a conflict with web#22"),
    "scoped cross-project wait label keeps repo");

  const bare = append(mod.unitDetails({
    key: "example/app:111", project: "example/app",
    item: { id: 111, title: "No usual", issue: "example/app#111", status: "In progress" },
    status: "In progress", stage: "in-progress", session: "", role: "",
    at: Number.NaN, usual: null, usualCount: 0,
    blocked: [], deps: [], pending: [], waits: [], dependents: [], task: null,
  }, view));
  check(bare.textContent.includes("Usual duration"), "active no usual row");
  check(bare.textContent.includes("No usual duration, fewer than 5 records"), "no usual text");

  const owner = append(mod.unitDetails({
    ...unit, session: "architect", role: "owner", task: null, deps: [], pending: [], waits: [], dependents: [],
  }, view));
  check(owner.textContent.includes("Owner") && owner.textContent.includes("architect"), "owner row");

  const done = append(mod.unitDetails({
    key: "example/app:112", project: "example/app",
    item: { id: 112, title: "Done", issue: "example/app#112", status: "Landed" },
    status: "Landed", stage: "done", session: "engineer", role: "assignee",
    at: Date.parse("2026-12-20T11:00:00Z"), usual: null, usualCount: 0,
    blocked: [{ kind: "pending", text: "hidden block", item: null }],
    deps: [{ item: depItem, unit: null, text: "hidden dep" }],
    pending: [{ kind: "pending", text: "hidden decision", item: null }],
    waits: [{ id: 2, kind: "load", reason: "hidden wait", started_at: "2026-12-20T11:50:00Z" }],
    dependents: [{ item: depItem, stage: "queued" }],
    task: null,
  }, view));
  check(!done.textContent.includes("hidden"), "finished hides blocked and waits");
  check(!done.textContent.includes("Blocked by"), "finished hides blocked by row");
  check(!done.textContent.includes("Open waits"), "finished hides waits row");
  check(!done.textContent.includes("Unblocks"), "finished hides unblocks row");
  check(!done.textContent.includes("Usual duration"), "finished no usual row hidden");
`)
	})

	t.Run("unitRow modes and interactions", func(t *testing.T) {
		evaluateRedesignNowUnitsChecks(t, ctx, `
  i18n.setLocale("en");
  const now = Date.parse("2026-12-20T12:00:00Z");
  const ui = uiStore();
  const view = { ui, single: true, now };
  const depItem = { id: 17, kind: "unit", title: "Unit 17", issue: "example/app#17", status: "In progress" };
  const dep = { item: depItem, unit: { status: "In progress", stage: "in-progress" }, text: "waiting for Unit 17 to land" };
  const unit = {
    key: "example/app:110", project: "example/app",
    item: { id: 110, kind: "unit", title: "Chart", issue: "example/app#110", status: "In progress" },
    status: "In progress", stage: "in-progress", session: "engineer", role: "assignee",
    at: Date.parse("2026-12-20T11:00:00Z"), elapsed: 3600, usual: 60, usualCount: 5,
    blocked: [], deps: [], pending: [{ kind: "pending", text: "pending", item: null }],
    waits: [{ id: 1, kind: "load", reason: "busy", started_at: "2026-12-20T11:50:00Z" }],
    dependents: [], unblocks: 0, warn: false, long: true, ready: false, rank: 0,
  };
  const row = append(mod.unitRow(unit, view, "flight"));
  eq(row.getAttribute("data-tone"), "warn", "warn row tone");
  const toggle = row.querySelector(".row-toggle");
  eq(toggle.getAttribute("aria-expanded"), "false", "row starts closed");
  check(row.querySelector(".urow-detail").hidden, "detail starts hidden");
  const longFlag = Array.from(row.querySelectorAll(".urow-title .tag"))
    .find((node) => node.querySelector("svg.icon-clock"));
  eq(longFlag ? longFlag.textContent : "", "5× usual", "long flag short label");
  check(row.textContent.includes("1 waiting"), "wait count flag");
  check(row.textContent.includes("needs a decision"), "pending flag");
  check(row.querySelector(".urow-status .pill").textContent.includes("In progress"), "status pill");
  check(row.querySelector(".urow-time .elapsed"), "elapsed meter");
  eq(row.querySelector(".urow-title .urow-text").getAttribute("title"), "Chart", "title tooltip");
  const issueLink = row.querySelector(".urow-ref a.ref");
  check(issueLink, "issue link");

  toggle.click();
  eq(toggle.getAttribute("aria-expanded"), "true", "toggle opens row");
  check(!row.querySelector(".urow-detail").hidden, "detail opens");
  check(row.querySelector(".urow-detail .details"), "details built on open");
  eq(ui.get("unit:example/app:110"), true, "ui stores open");
  row.querySelector(".urow-title").click();
  eq(toggle.getAttribute("aria-expanded"), "false", "row click closes");
  eq(ui.get("unit:example/app:110"), false, "ui stores closed");
  issueLink.addEventListener("click", (event) => event.preventDefault());
  issueLink.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  eq(toggle.getAttribute("aria-expanded"), "false", "link click does not toggle");
  row.querySelector(".urow-title").click();
  eq(toggle.getAttribute("aria-expanded"), "true", "row click opens");

  ui.set("unit:example/app:110", true);
  const openRow = append(mod.unitRow(unit, view, "flight"));
  eq(openRow.querySelector(".row-toggle").getAttribute("aria-expanded"), "true", "open state restored");
  check(openRow.querySelector(".urow-detail .details"), "open details restored");
  ui.delete("unit:example/app:110");

  const queueUnit = {
    ...unit, stage: "queued", status: "Dispatched",
    item: { ...unit.item, status: "Dispatched" },
    ready: true, long: false, pending: [], waits: [], blocked: [], deps: [],
    dependents: [{ item: depItem, stage: "in-progress" }, { item: depItem, stage: "in-progress" }],
    unblocks: 2,
  };
  const queueRow = append(mod.unitRow(queueUnit, view, "queue"));
  check(queueRow.querySelector(".urow-deps .tag").textContent.includes("ready to start"), "ready tag");
  check(queueRow.querySelector(".urow-unblocks").textContent.includes("unblocks 2"), "unblocks count");
  queueRow.querySelector(".row-toggle").click();
  check(!queueRow.querySelector(".urow-detail").hidden, "queue toggle opens");
  ui.delete("unit:example/app:110");

  const blockedQueue = {
    ...queueUnit, ready: false,
    blocked: [
      { kind: "pending", text: "pending", item: null },
      dep,
    ],
    deps: [dep],
    pending: [{ kind: "pending", text: "pending", item: null }],
  };
  const blockedRow = append(mod.unitRow(blockedQueue, view, "queue"));
  eq(Array.from(blockedRow.querySelectorAll(".urow-deps .waits-for > *")).map((node) => node.textContent),
    ["after", "#17", "a decision"], "waitsFor reads after, the dependency and the decision");

  const decisionOnly = {
    ...queueUnit, ready: false,
    blocked: [{ kind: "pending", text: "pending", item: null }],
    deps: [],
    pending: [{ kind: "pending", text: "pending", item: null }],
  };
  const decisionRow = append(mod.unitRow(decisionOnly, view, "queue"));
  eq(Array.from(decisionRow.querySelectorAll(".urow-deps .waits-for > *")).map((node) => node.textContent),
    ["after", "a decision"], "decision-only queue row reads after a decision");
  const decisionWaits = mod.waitsFor({ ...decisionOnly, pending: [decisionOnly.pending[0], decisionOnly.pending[0]] }, view);
  eq(Array.from(decisionWaits.children).map((node) => node.textContent),
    ["after", "2 decisions"], "decision-only waitsFor keeps after before a decision count");

  const threeDeps = { ...unit, blocked: [{}, {}, {}], deps: [dep, dep, dep], pending: [], waits: [], long: false };
  const flightBlocked = append(mod.unitRow(threeDeps, view, "flight"));
  eq(flightBlocked.querySelectorAll(".urow-time .waits-for .dep").length, 2, "flight wait chips capped at 2");
  check(flightBlocked.querySelector(".urow-time .waits-for").textContent.includes("+1"), "flight chip remainder");

  const unassigned = append(mod.unitRow({
    ...unit, session: "", elapsed: null, usual: null, long: false, waits: [], pending: [],
    item: { ...unit.item, title: "" },
  }, view, "flight"));
  check(unassigned.textContent.includes("unassigned"), "unassigned session");
  check(unassigned.textContent.includes("Untitled"), "untitled unit");

  eq(Array.from(mod.unitTableHead("flight").children).map((entry) => entry.textContent),
    ["", "Unit", "", "Status", "Session", "Time in status"], "flight head labels");
  eq(Array.from(mod.unitTableHead("queue").children).map((entry) => entry.textContent),
    ["", "Unit", "", "Starts after", ""], "queue head labels");
`)
	})

	t.Run("taskUnitRow", func(t *testing.T) {
		evaluateRedesignNowUnitsChecks(t, ctx, `
  i18n.setLocale("en");
  const now = Date.parse("2026-12-20T12:00:00Z");
  const view = { single: true, now, ui: uiStore() };
  const taskItem = { id: 9, kind: "task", title: "Task nine", issue: "example/app#9", status: "In progress" };
  const depItem = { id: 17, kind: "unit", title: "Unit 17", issue: "example/app#17", status: "In progress" };
  const unit = {
    key: "example/app:110", project: "example/app",
    item: { id: 110, kind: "unit", title: "Chart", issue: "example/app#110", status: "Dispatched" },
    status: "Dispatched", stage: "in-progress", session: "engineer", role: "assignee",
    at: Date.parse("2026-12-20T11:00:00Z"), elapsed: 120, usual: 60, usualCount: 5,
    blocked: [
      { kind: "dependency", item: depItem, text: "waiting for Unit 17 to land" },
      { kind: "pending", item: null, text: "Waiting for a decision: Deploy?" },
    ],
    deps: [{ item: depItem, unit: { status: "In progress", stage: "in-progress" }, text: "waiting for Unit 17 to land" }],
    pending: [{ kind: "pending", item: null, text: "Waiting for a decision: Deploy?" }],
    waits: [{ id: 1, kind: "answer", waited_session: "architect",
      reason: "Which?", started_at: "2026-12-20T11:50:00Z" }],
    dependents: [], unblocks: 0, warn: false, long: true, ready: false, rank: 0,
    task: { project: "example/app", item: taskItem },
  };
  const row = append(mod.taskUnitRow(unit, view));
  check(!row.querySelector(".row-toggle"), "task unit has no row toggle");
  check(!row.querySelector(".urow-detail"), "task unit has no detail toggle");
  eq(Array.from(row.querySelectorAll(".urow-time .waits-for > *")).map((node) => node.textContent),
    ["after", "#17", "a decision"], "blocked task unit reads after, the dependency and the decision");
  const flightWaits = append(mod.unitRow({ ...unit, task: null }, view, "flight")).querySelector(".urow-time .waits-for");
  const taskWaits = row.querySelector(".urow-time .waits-for");
  eq(taskWaits ? taskWaits.textContent : "", flightWaits.textContent,
    "blocked task unit is written as in In flight");
  eq(Array.from(row.querySelectorAll(".urow-time .waits-for .dep a.ref")).map((node) => node.getAttribute("data-focus-key")),
    ["task-unit-waiting:example/app:110:0"], "task unit chips keep focus keys apart from In flight");
  check(!row.textContent.includes("waiting for Unit 17 to land"), "dependency explanation moves to the unit details");
  check(!row.textContent.includes("Waiting for a decision: Deploy?"), "decision explanation moves to the unit details");
  eq(row.querySelectorAll(".waits .wait-line").length, 1, "task unit wait lines");
  check(row.querySelector(".task-marker"), "task marker");
  check(row.textContent.includes("task #9"), "task marker text");
  check(row.querySelector(".urow-status .pill").textContent.includes("Dispatched"), "task unit status");
  check(row.querySelector(".urow-session").textContent.includes("engineer"), "task unit session");
  eq(row.querySelector(".urow-blocked"), null, "blocked task unit has no explanation text");
  check(!row.querySelector(".urow-time .elapsed"), "blocked row omits meter");
  const taskLong = Array.from(row.querySelectorAll(".urow-title .tag"))
    .find((node) => node.querySelector("svg.icon-clock"));
  eq(taskLong ? taskLong.textContent : "", "5× usual", "task unit long flag short label");

  const rootRow = append(mod.taskUnitRow({ ...unit, task: null, blocked: [], waits: [], long: false, elapsed: 300 },
    view));
  check(rootRow.querySelector(".urow-time .elapsed"), "unblocked active uses elapsed meter");
  check(!rootRow.querySelector(".task-marker"), "root unit has no task marker");

  const done = {
    ...unit, task: null, status: "Landed", stage: "done",
    at: Date.parse("2026-12-20T10:00:00Z"), status_at: "2026-12-20T10:00:00Z",
    blocked: [{ kind: "pending", item: null, text: "blocked should hide" }],
    waits: [{ id: 2, kind: "load", reason: "hide wait", started_at: "2026-12-20T11:50:00Z" }],
    pending: [{ kind: "pending", item: null, text: "pending hide" }],
    long: true,
  };
  const doneRow = append(mod.taskUnitRow(done, view));
  check(!doneRow.textContent.includes("blocked should hide"), "finished unit hides blocked");
  check(!doneRow.textContent.includes("pending hide"), "finished unit hides pending");
  check(!doneRow.textContent.includes("hide wait"), "finished unit hides waits");
  eq(doneRow.querySelectorAll(".wait-line").length, 0, "finished unit wait lines omitted");
  check(doneRow.textContent.includes("2h ago"), "finished unit elapsed text");
  check(doneRow.querySelector(".urow-status .pill").textContent.includes("Landed"), "finished unit status");
  check(!doneRow.querySelector(".task-marker"), "finished root unit no task marker");
  check(!doneRow.textContent.includes("5× usual"), "finished unit no long cue");
`)
	})

	t.Run("dependency states the page does not know stay as sent", func(t *testing.T) {
		evaluateRedesignNowUnitsChecks(t, ctx, `
  const now = Date.parse("2026-12-20T12:00:00Z");
  const view = { ui: uiStore(), single: true, now };
  const target = (id, status) => ({
    id, kind: "unit", title: "Target " + id, issue: "example/app#" + id,
    ...(status === undefined ? {} : { status }),
  });
  const deps = [
    { item: target(17, "Paused"), unit: null, text: "" },
    { item: target(18, "Frozen"), unit: null, text: "" },
    { item: target(19, "Dispatched"), unit: { status: "In progress", stage: "in-progress" }, text: "" },
    { item: target(20), unit: null, text: "" },
  ];
  const unit = {
    key: "example/app:110", project: "example/app",
    item: { id: 110, kind: "unit", title: "Chart", issue: "example/app#110", status: "Dispatched" },
    status: "Dispatched", stage: "queued", session: "", role: "",
    blocked: deps.map((dep) => ({ kind: "dependency", item: dep.item, text: "" })),
    deps, pending: [], waits: [], dependents: [], ready: false, rank: 1,
  };
  const read = () => {
    const row = append(mod.unitRow(unit, view, "queue"));
    const chips = Array.from(row.querySelectorAll(".urow-deps .waits-for .dep"))
      .map((node) => node.getAttribute("title"));
    const details = append(mod.unitDetails(unit, view));
    const blockedBy = Array.from(details.querySelectorAll(".detail-row"))
      .find((entry) => entry.querySelector("dt").textContent === i18n.t("Blocked by"));
    const pills = blockedBy
      ? Array.from(blockedBy.querySelectorAll(".pill")).map((node) => node.textContent)
      : [];
    return { chips, pills };
  };
  i18n.setLocale("en");
  eq(read(), {
    chips: ["Target 17 — Paused", "Target 18 — Frozen", "Target 19 — In progress", "Target 20 — not in view"],
    pills: ["Paused", "Frozen", "In progress", "not in view"],
  }, "English dependency states");
  i18n.setLocale("zh");
  eq(read(), {
    chips: ["Target 17 — Paused", "Target 18 — Frozen", "Target 19 — 进行中", "Target 20 — 不在当前范围"],
    pills: ["Paused", "Frozen", "进行中", "不在当前范围"],
  }, "Chinese translates known states and keeps unknown ones as sent");
  const missing = Array.from(i18n.missingKeys());
  check(!missing.includes("Paused") && !missing.includes("Frozen"),
    "unknown states are not looked up: " + JSON.stringify(missing));
  i18n.setLocale("en");
`)
	})
}

func evaluateRedesignNowKernelChecks(t *testing.T, ctx context.Context, body string) {
	t.Helper()
	const setup = `
  const nowMod = await import("/redesign/views/now.js");
  const captureNow = (h) => ({
    key: nowMod.nowView.key,
    label: nowMod.nowView.label,
    badge(model) { return nowMod.nowView.badge(model); },
    blocks(model, ctx) {
      h.nowModel = model;
      h.nowCtx = ctx;
      return nowMod.nowView.blocks(model, ctx);
    },
  });
  const nowViews = (h) => [captureNow(h), ...h.views.filter((view) => view.key !== "now")];
`
	evaluateRedesignKernelChecks(t, ctx, setup+body)
}

func evaluateRedesignWorkMergeTrainChecks(t *testing.T, ctx context.Context, body string) {
	t.Helper()
	const override = `
  const workMod = await import("/redesign/views/work.js");
  const captureWork = (h) => ({
    key: workMod.workView.key,
    label: workMod.workView.label,
    usesObserve(layout) { return workMod.workView.usesObserve(layout); },
    badge(model) { return workMod.workView.badge(model); },
    blocks(model, ctx) {
      h.workModel = model;
      h.workCtx = ctx;
      return workMod.workView.blocks(model, ctx);
    },
  });
  await (async (baseMakeHarness) => {
    const nowViews = (h) => [
      captureNow(h),
      captureWork(h),
      ...h.views.filter((view) => view.key !== "now" && view.key !== "work"),
    ];
    const makeHarness = (options) => {
      const opts = options || {};
      const search = opts.search ? opts.search + "&view=work" : "?view=work";
      return baseMakeHarness({ ...opts, search });
    };
`
	const close = `
  })(makeHarness);
`
	evaluateRedesignNowKernelChecks(t, ctx, override+body+close)
}

// TestRedesignNowBanner covers the status banner: the attention items in their
// order, the Now badge, attention navigation and the no-attention summary.
func TestRedesignNowBanner(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("attention order labels badge and navigation", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    waiting: [{
      project: "example/app", id: 77, kind: "decision",
      question: "Ship now?", context: "",
      options: ["Yes", "No"], recommendation: "Yes", raised_by: "architect",
      raised_at: "2026-12-20T10:00:00Z",
      item: { id: 19, kind: "unit", title: "Held unit", issue: "example/app#19", status: "Dispatched" },
    }],
    active: { tasks: [], units: [
      mkUnit("example/app", 1, "Returned", { status_at: "2026-12-20T11:00:00Z" }),
      mkUnit("example/web", 2, "Unboarded", { status_at: "2026-12-20T11:00:00Z" }),
      mkUnit("example/app", 3, "In progress", { status_at: "2026-12-20T11:59:00Z", usual_seconds: 10, usual_count: 6 }),
    ]},
    sessions: [mkSession("engineer", { no_telemetry_received: true })],
    anomalies: [
      { project: "example/app", id: "a1", kind: "overdue", since: "2026-12-20T11:30:00Z", recipients: [] },
      { project: "example/app", id: "a2", kind: "overdue", since: "2026-12-18T10:00:00Z", recipients: ["architect"] },
    ],
    shelved_changes: [{
      source: "notify", sequence: 1, failures: 2, last_error: "disk full",
      first_failed_at: "2026-12-20T10:00:00Z", last_failed_at: "2026-12-20T11:00:00Z",
    }],
  });
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
      if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
      if (url.startsWith("/api/v1/observe/trains?")) {
        const project = urlProject(url);
        if (project === "example/app") {
          return jsonResponse(200, fleetBody([
            fleetTarget("main", 0, 0, { phase: "broken" }),
            fleetTarget("paused", 0, 0, { phase: "paused" }),
            fleetTarget("runner", 1, 2, { phase: "running" }),
          ]));
        }
        if (project === "example/web") {
          return jsonResponse(200, fleetBody([fleetTarget("main", 0, 0, { phase: "failed" })]));
        }
        return jsonResponse(200, fleetBody([]));
      }
      if (url.startsWith("/api/v1/observe/report?")) {
        return jsonResponse(200, reportBody([reportTarget("main", [])]));
      }
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const expectedKeys = [
    "needs", "train-down", "train-paused", "train-failed", "returned",
    "unboarded", "long", "telemetry", "unassigned", "stalled", "shelved",
  ];
  const expectedLabels = [
    "1 decision needs you",
    "2 trains broken or failed",
    "Train app paused: Paused",
    "2 failed on train app runner",
    "1 unit returned",
    "1 unit unboarded",
    "1 unit running long",
    "1 session without telemetry",
    "1 anomaly unassigned",
    "1 anomaly open over a day",
    "1 shelved notification change",
  ];
  eq(h.nowModel.ctx.single, false, "multi-project fixture");
  eq(h.nowModel.attention.map((item) => item.key), expectedKeys, "model attention order");

  const banner = document.querySelector("#content .banner");
  check(Boolean(banner), "banner exists");
  eq(banner.getAttribute("data-tone"), "critical", "banner critical tone");
  eq(banner.querySelector("strong").textContent, "Waiting for you", "banner title");
  const chips = Array.from(banner.querySelectorAll(".banner-chips .chip"));
  eq(chips.map((chip) => chip.textContent), expectedLabels, "attention English labels");

  const nowBadge = document.querySelector('[data-view="now"] .badge');
  check(Boolean(nowBadge), "Now badge exists");
  eq(nowBadge.textContent, "13", "badge count");
  eq(nowMod.nowView.badge({ attention: [] }), null, "badge without attention");
  const summed = nowMod.nowView.badge({ attention: [{ count: 3, tone: "critical" }] });
  eq(summed.text, "3", "badge sums attention counts");
  eq(summed.label, "3 attention items", "badge label uses summed count");
  eq(summed.tone, "critical", "badge critical tone");
  eq(nowMod.nowView.badge({ attention: [{ tone: "warn" }] }).text, "1",
    "badge counts an attention item without count as 1");

  const beforeSearch = h.location.search;
  const beforeHistory = h.history.calls.length;
  const beforeCalls = h.calls.length;
  const flowBefore = document.querySelector(".flow");
  document.querySelector('[data-key="attention:needs"]').click();
  await h.flush();
  eq(h.location.search, beforeSearch, "same-view click keeps URL");
  eq(h.history.calls.length, beforeHistory, "same-view click does not push history");
  eq(h.calls.length, beforeCalls, "same-view click makes no request");
  check(document.querySelector(".flow") === flowBefore, "same-view click keeps flow panel");
  eq(document.activeElement && document.activeElement.id, "needs", "same-view click focuses anchor");

  const spyCalls = [];
  const spyCtx = {
    ...h.nowCtx,
    ui: patch.createUiStore(),
    navigate(view, anchor, options) { spyCalls.push([view, anchor, options]); },
  };
  const spyBanner = nowMod.nowView.blocks(h.nowModel, spyCtx).find((block) => block.key === "banner").build();
  spyBanner.querySelector('[data-key="attention:unassigned"]').click();
  eq(spyCalls[0], ["audit", "anomalies", null], "cross-view navigate call");
  spyBanner.querySelector('[data-key="attention:needs"]').click();
  eq(spyCalls[1], ["now", "needs", null], "same-view navigate call");
  await h.cleanup();
`)
	})

	t.Run("no attention summary and last landing", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [
          mkUnit("example/app", 1, "In progress", { status_at: "2026-12-20T11:00:00Z" }),
          mkUnit("example/app", 2, "In progress", { status_at: "2026-12-20T11:00:00Z" }),
          mkUnit("example/app", 3, "Submitted", { status_at: "2026-12-20T11:00:00Z" }),
          mkUnit("example/app", 4, "Approved", { status_at: "2026-12-20T11:00:00Z" }),
          mkUnit("example/app", 5, "Dispatched", { status_at: "2026-12-20T11:00:00Z" }),
        ]},
        finished: [
          { project: "example/app", item: { id: 10, kind: "unit", title: "Landed",
            issue: "example/app#10", status: "Landed" }, ended_at: "2026-12-20T11:30:00Z" },
          { project: "example/app", item: { id: 11, kind: "unit", title: "Completed",
            issue: "example/app#11", status: "Completed" }, ended_at: "2026-12-20T11:45:00Z" },
        ],
      }),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  eq(h.nowModel.attention.length, 0, "no attention items");
  const banner = document.querySelector(".banner");
  eq(banner.getAttribute("data-tone"), "good", "good banner tone");
  eq(banner.querySelector("strong").textContent, "Nothing needs you", "good banner title");
  eq(banner.querySelectorAll(".chip").length, 0, "good banner has no chips");
  eq(banner.querySelector(".banner-note").textContent,
    "2 in progress · 1 in review · 1 ready to land, last landing 30m ago",
    "good banner summary");
  eq(document.querySelector('[data-view="now"] .badge'), null, "no badge without attention");
  await h.cleanup();

  const empty = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"] }),
    }),
  });
  empty.create({ views: nowViews(empty) }).start();
  await empty.flush();
  eq(document.querySelector(".banner .banner-note").textContent, "no unit is moving", "empty banner summary");
  await empty.cleanup();
`)
	})
}

// TestRedesignNowNeeds covers the Needs you panel: full cards for the three
// longest-waiting items, folded rows for the rest and their lazy expansion.
func TestRedesignNowNeeds(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const waiting = [];
  for (let i = 0; i < 15; i += 1) {
    const question = i === 2 ? "" : i === 3 ? ("Long question " + "x".repeat(140) + " END") : ("Question " + i);
    waiting.push({
      project: "example/app",
      id: 500 + i,
      kind: i === 0 ? "decision" : i === 1 ? "blocker" : i === 2 ? "other" : "decision",
      question,
      context: i === 0 ? "Context 0" : i === 1 || i === 2 ? "" : ("Context " + i),
      options: i === 0 ? ["Canary", "Full"] : i === 1 || i === 2 ? [] : ["Yes"],
      recommendation: i === 0 ? "Canary" : i === 1 ? "Resolve it" : i === 2 ? "" : ("Recommendation " + i),
      raised_by: i === 1 ? "" : i === 2 ? "engineer" : "architect",
      raised_at: new Date(Date.parse("2026-12-20T09:00:00Z") + i * 60000).toISOString(),
      item: i === 0 ? { id: 19, kind: "unit", title: "Held unit",
        issue: "example/app#19", status: "Dispatched" } : null,
    });
  }
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    waiting,
    active: { tasks: [], units: [] },
    sessions: [],
    anomalies: [],
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("needs");
  check(Boolean(panel), "needs panel exists");
  eq(panel.querySelector(".panel-head .count").textContent, "15", "needs count");

  const articles = Array.from(panel.querySelectorAll("article.need"));
  eq(articles.length, 3, "first three needs open");
  eq(articles[0].querySelector(".need-head .tag").textContent, "Decision needed", "need kind tag");
  eq(articles[0].querySelector(".need-head time").textContent, "waiting 3h", "need waiting duration");
  eq(articles[0].querySelector(".need-head .pending-id").textContent, "Pending 500",
    "open need shows its pending id");
  eq(articles[0].querySelector("h3.need-question").textContent, "Question 0", "need question");
  eq(articles[0].querySelector(".need-context").textContent, "Context 0", "need context");
  eq(Array.from(articles[0].querySelectorAll("dl.need-fields dt")).map((node) => node.textContent),
    ["Options", "Recommendation", "Raised by"], "need fields labels");
  eq(Array.from(articles[0].querySelectorAll("dl.need-fields dd ol li")).map((node) => node.textContent),
    ["Canary", "Full"], "need options");
  const dds0 = articles[0].querySelectorAll("dl.need-fields dd");
  eq(dds0[1].textContent, "Canary", "need recommendation");
  check(dds0[2].textContent.includes("architect") && dds0[2].textContent.includes("blocks")
    && dds0[2].textContent.includes("Held unit"), "need raised by and blocked item");
  check(Boolean(dds0[2].querySelector("a.ref")), "blocked item link");

  eq(articles[1].querySelector(".need-head .tag").textContent, "Resolution needed",
    "blocker kind tag");
  eq(articles[1].querySelectorAll(".need-context").length, 0, "empty context omitted");
  check(!articles[1].querySelector("dl.need-fields dt").textContent.includes("Options"),
    "no options label");
  eq(articles[1].querySelector(".need-recommend dd").textContent, "Resolve it",
    "blocker recommendation");
  const dds1 = articles[1].querySelectorAll("dl.need-fields dd");
  eq(dds1[dds1.length - 1].textContent, "unknown", "missing raised by fallback");
  eq(articles[1].querySelector("a.ref"), null, "no blocker link without item");

  eq(articles[2].querySelector(".need-head .tag").textContent, "Pending item",
    "pending kind tag");
  eq(articles[2].querySelector("h3.need-question").textContent, "Pending item",
    "empty question fallback");
  eq(articles[2].querySelectorAll(".need-context").length, 0, "empty pending context omitted");
  check(!articles[2].querySelector(".need-recommend"), "empty pending recommendation omitted");
  eq(Array.from(articles[2].querySelectorAll("dl.need-fields dt")).map((node) => node.textContent),
    ["Raised by"], "pending only raised by");

  const restRows = Array.from(panel.querySelectorAll(".pager details.disclosure"));
  eq(restRows.length, 10, "first page of folded needs");
  eq(restRows.map((row) => row.getAttribute("data-state-key")),
    Array.from({ length: 10 }, (_, index) => "need:example/app:" + (503 + index)),
    "first page need keys");
  const firstRest = restRows[0];
  eq(firstRest.querySelector(".need-head .tag").textContent, "Decision needed",
    "folded kind tag");
  eq(firstRest.querySelector(".need-head .pending-id").textContent, "Pending 503",
    "folded need shows its pending id");
  const line0 = firstRest.querySelector(".need-line");
  eq(line0.textContent, raw.waiting[3].question, "folded question shown in full for the style to clamp");
  eq(line0.getAttribute("title"), raw.waiting[3].question, "folded question full title");
  eq(firstRest.querySelector(".need-folded"), null, "closed folded body is lazy");

  const details505 = panel.querySelector('details[data-state-key="need:example/app:505"]');
  check(Boolean(details505), "folded need 505 exists");
  details505.querySelector("summary").click();
  details505.dispatchEvent(new Event("toggle"));
  await h.flush();
  check(details505.open, "folded need opens on click");
  check(Boolean(details505.querySelector(".need-folded")), "folded body built on open");
  check(details505.textContent.includes("Question 5"), "folded body question");
  check(details505.textContent.includes("Context 5"), "folded body context");
  check(details505.textContent.includes("Recommendation 5"), "folded body recommendation");

  const htmlNeeds = nowMod.nowView.blocks({
    ...h.nowModel, ctx: { single: true, now: h.nowModel.now },
    needs: [{
      ...h.nowModel.needs[0],
      question_html: "Use <code>canary</code>",
      context_html: "<ul><li>First</li><li>Second</li></ul>",
      options_html: ["<strong>Canary</strong>", "Full"],
      recommendation_html: "<p>Canary</p>",
    }],
  }, { ui: patch.createUiStore(), locale: "en" }).find((block) => block.key === "needs").build();
  const htmlNeed = htmlNeeds.querySelector("article.need");
  eq(htmlNeed.querySelectorAll(".need-context ul > li").length, 2, "context list rendered");
  eq(htmlNeed.querySelector("h3.need-question code")?.textContent, "canary", "question markup rendered");
  eq(htmlNeed.querySelector("dl.need-fields dd ol li strong")?.textContent, "Canary", "option markup rendered");
  eq(htmlNeed.querySelector(".need-recommend dd p")?.textContent, "Canary", "recommendation markup rendered");

  i18n.setLocale("zh");
  const zhNeeds = nowMod.nowView.blocks({
    ...h.nowModel, ctx: { single: true, now: h.nowModel.now },
  }, { ui: patch.createUiStore(), locale: "zh" }).find((block) => block.key === "needs").build();
  eq(zhNeeds.querySelector("article.need .need-head .pending-id").textContent, "待定事项 500",
    "pending id follows the locale");
  i18n.setLocale("en");

  const noNeeds = nowMod.nowView.blocks({
    ...h.nowModel, ctx: { single: true, now: h.nowModel.now }, needs: [],
  }, { ui: patch.createUiStore(), locale: "en" });
  eq(noNeeds.find((block) => block.key === "needs").build(), null, "empty needs block returns null");
  await h.cleanup();
`)
}

// TestRedesignNowFlow covers the five-cell flow strip, its notes and warnings
// and its navigation to the Work Board.
func TestRedesignNowFlow(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("five cells notes warnings landed today and click", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const units = [
    mkUnit("example/app", 1, "Dispatched", { status_at: "2026-12-20T11:00:00Z" }),
    mkUnit("example/app", 2, "Dispatched", { status_at: "2026-12-20T11:00:00Z",
      blocked: [{ kind: "pending", item: null, text: "waiting decision" }] }),
    mkUnit("example/app", 3, "Returned", { status_at: "2026-12-20T11:00:00Z" }),
    mkUnit("example/app", 4, "In progress", { status_at: "2026-12-20T11:59:00Z",
      usual_seconds: 10, usual_count: 6 }),
    mkUnit("example/app", 5, "Submitted", { status_at: "2026-12-20T11:00:00Z" }),
    mkUnit("example/app", 6, "Boarded", { status_at: "2026-12-20T11:00:00Z" }),
    mkUnit("example/app", 7, "Approved", { status_at: "2026-12-20T11:00:00Z" }),
    mkUnit("example/app", 8, "Unboarded", { status_at: "2026-12-20T11:00:00Z" }),
  ];
  const finished = [
    { project: "example/app", item: { id: 10, kind: "unit", title: "Landed in the last hour",
      issue: "example/app#10", status: "Landed" }, ended_at: "2026-12-20T11:30:00Z" },
    { project: "example/app", item: { id: 14, kind: "unit", title: "Landed in the last 8 hours",
      issue: "example/app#14", status: "Landed" }, ended_at: "2026-12-20T08:00:00Z" },
    { project: "example/app", item: { id: 11, kind: "unit", title: "Landed in the last day",
      issue: "example/app#11", status: "Landed" }, ended_at: "2026-12-19T23:55:00Z" },
    { project: "example/app", item: { id: 12, kind: "unit", title: "Today completed",
      issue: "example/app#12", status: "Completed" }, ended_at: "2026-12-20T10:00:00Z" },
    { project: "example/app", item: { id: 13, kind: "task", title: "Finished task",
      issue: "example/app#13", status: "Completed" }, ended_at: "2026-12-20T10:30:00Z" },
  ];
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units },
        finished,
        sessions: [],
        anomalies: [],
      }),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const flow = document.querySelector(".flow");
  check(Boolean(flow), "flow strip exists");
  const cells = Array.from(flow.querySelectorAll(".flow-cell"));
  eq(cells.map((cell) => cell.getAttribute("data-stage")),
    ["queued", "in-progress", "in-review", "ready", "done"], "flow stages");
  eq(cells.map((cell) => cell.querySelector(".flow-count").textContent),
    ["2", "2", "1", "3", "3"], "flow counts");
  eq(cells.map((cell) => cell.querySelector(".flow-label").textContent),
    ["Queued", "In progress", "In review", "Ready to land", "Landed today"],
    "flow labels");
  eq(cells.map((cell) => cell.querySelector(".flow-note").textContent), [
    "1 ready · 1 waiting on dependencies · 1 on a decision",
    "1 returned · 1 running long",
    "waiting up to 1h",
    "1 on the train · 1 approved · 1 unboarded",
    "1 unit in 1 hour · 2 units in 8 hours",
  ], "flow notes");
  eq(cells.map((cell) => cell.getAttribute("data-tone")),
    [null, "warn", null, "warn", null], "flow warning tones");
  eq(cells.map((cell) => cell.getAttribute("data-empty")),
    ["false", "false", "false", "false", "false"], "stations with units are not empty");

  const calls = [];
  const directFlow = nowMod.nowView.blocks(h.nowModel, {
    ui: patch.createUiStore(), locale: "en", navigate(...args) { calls.push(args); },
  }).find((block) => block.key === "flow").build();
  for (const cell of Array.from(directFlow.querySelectorAll(".flow-cell"))) cell.click();
  eq(calls, Array.from({ length: 5 }, () => ["work", "board"]), "every flow cell navigates to the Work Board");

  const beforeCalls = h.calls.length;
  const beforeHistory = h.history.calls.length;
  cells[0].click();
  await h.flush();
  eq(h.history.calls.length, beforeHistory + 1, "flow click pushes Work URL");
  check(h.location.search.includes("view=work"), "flow location view");
  check(Boolean(document.getElementById("board")), "Work Board anchor rendered");
  eq(h.calls.length, beforeCalls, "flow navigation makes no request");
  await h.cleanup();
`)
	})

	t.Run("empty and longest flow notes", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const empty = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"] }),
    }),
  });
  empty.create({ views: nowViews(empty) }).start();
  await empty.flush();
  const emptyFlow = document.querySelector(".flow");
  eq(Array.from(emptyFlow.querySelectorAll(".flow-count")).map((node) => node.textContent),
    ["0", "0", "0", "0", "0"], "empty flow counts");
  eq(Array.from(emptyFlow.querySelectorAll(".flow-cell")).map((cell) => cell.getAttribute("data-empty")),
    ["true", "true", "true", "true", "true"], "stations without units are empty");
  eq(Array.from(emptyFlow.querySelectorAll(".flow-note")).map((node) => node.textContent), [
    "Nothing queued", "Nothing in progress", "Nothing in review", "Nothing ready",
    "0 units in 1 hour · 0 units in 8 hours",
  ], "empty flow notes");
  await empty.cleanup();

  const normal = {
    now: 1765000000000, ctx: { single: false }, attention: [], needs: [],
    units: [
      { stage: "in-progress", status: "In progress", elapsed: 900, warn: false, long: false },
      { stage: "queued", status: "Dispatched", ready: true, pending: [] },
      { stage: "queued", status: "Dispatched", ready: false, pending: [{ kind: "pending" }],
        blocked: [{ kind: "pending" }] },
      { stage: "ready", status: "Approved" },
    ],
    finishedUnits: [], landedCounts: { hour: 0, eightHours: 0, day: 0 }, stageCounts: { "in-progress": 1, ready: 1 },
  };
  const normalFlow = nowMod.nowView.blocks(normal, {
    ui: patch.createUiStore(), locale: "en", navigate() {},
  }).find((block) => block.key === "flow").build();
  eq(normalFlow.querySelector('[data-stage="queued"] .flow-note').textContent,
    "1 ready · 1 waiting on dependencies · 1 on a decision", "queued note branches");
  eq(normalFlow.querySelector('[data-stage="in-progress"] .flow-note').textContent,
    "longest 15m", "longest elapsed note");
  eq(normalFlow.querySelector('[data-stage="ready"] .flow-note').textContent,
    "1 approved", "ready note branch");
`)
	})
}

// TestRedesignNowFlight covers In flight: its ordering, long and blocked rows,
// expansion, state kept across a refresh and the Board entry.
func TestRedesignNowFlight(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("sorting meters waits expansion and refresh", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const depItem = (id, status, title) => ({
    id, kind: "unit", title: title || ("Target " + id),
    issue: "example/app#" + id, status: status || "In progress",
  });
  const dep = (id, status, title) => ({
    kind: "dependency", item: depItem(id, status, title), text: "waiting for " + id,
  });
  const units = [
    mkUnit("example/app", 1, "Returned", { status_at: at(100) }),
    mkUnit("example/app", 2, "In progress", { status_at: at(300), usual_seconds: 60, usual_count: 5 }),
    mkUnit("example/app", 3, "Boarded", { status_at: at(50) }),
    mkUnit("example/app", 4, "Submitted", { status_at: at(400) }),
    mkUnit("example/app", 5, "In progress", { status_at: at(600) }),
    mkUnit("example/app", 6, "In progress", { status_at: at(200) }),
    mkUnit("example/app", 7, "In progress", {
      status_at: at(700),
      blocked: [
        dep(101), dep(102), dep(103),
        { kind: "pending", item: null, text: "Need a decision" },
      ],
      waits: [{
        project: "example/app", id: 70, kind: "answer", waited_session: "architect",
        waited_item: null, reason: "which environment", started_at: at(120),
        work_item: { id: 7, kind: "unit", title: "Blocked work",
          issue: "example/app#7", status: "In progress" },
      }],
    }),
  ];
  for (let id = 10; id <= 46; id += 1) {
    units.push(mkUnit("example/app", id, "In progress", { status_at: at(5 + (id - 10)) }));
  }
  for (let id = 200; id <= 225; id += 1) {
    units.push(mkUnit("example/app", id, "Dispatched", {
      status_at: at(600),
      blocked: [dep(7, "In progress", "Unit 7")],
    }));
  }
  units.push(mkUnit("example/app", 500, "Dispatched", { status_at: at(600) }));
  const raw = baseRaw({
    projects: ["example/app"],
    active: { tasks: [], units },
    sessions: [],
    anomalies: [],
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panelNode = document.getElementById("flight");
  check(Boolean(panelNode), "flight panel exists");
  eq(panelNode.querySelector(".panel-head .count").textContent, "44", "flight count");
  let rows = Array.from(panelNode.querySelectorAll(".urow[data-mode='flight']"));
  eq(rows.length, 15, "flight first page");
  eq(rows.slice(0, 7).map((row) => row.getAttribute("data-unit")), [
    "example/app:2", "example/app:1", "example/app:3", "example/app:4",
    "example/app:7", "example/app:5", "example/app:6",
  ], "flight sorting");

  const row2 = panelNode.querySelector(".urow[data-unit='example/app:2']");
  eq(row2.getAttribute("data-tone"), "warn", "long row tone");
  const row2Long = row2.querySelector(".urow-title svg.icon-clock");
  eq(row2Long ? row2Long.closest(".tag").textContent : "", "5× usual", "long flag label");
  eq(row2.querySelector(".elapsed-value").textContent, "5m", "long elapsed value");
  check(row2.querySelector(".elapsed-usual").textContent.includes("usual 1m"), "long usual text");
  check(Boolean(row2.querySelector(".meter")), "long elapsed meter");

  const row1 = panelNode.querySelector(".urow[data-unit='example/app:1']");
  eq(row1.getAttribute("data-tone"), "warn", "returned row tone");

  const row7 = panelNode.querySelector(".urow[data-unit='example/app:7']");
  eq(row7.getAttribute("data-tone"), "", "blocked normal row tone");
  const waits = row7.querySelector(".urow-time .waits-for");
  check(Boolean(waits), "blocked row waiting targets");
  eq(waits.querySelectorAll(".dep").length, 2, "waiting targets capped at two");
  check(waits.textContent.includes("+1"), "waiting target remainder");
  const pendingTag = waits.querySelector(".tag");
  check(Boolean(pendingTag) && pendingTag.textContent.includes("a decision"), "pending decision label");
  eq(row7.querySelector(".urow-time .elapsed"), null, "blocked row hides elapsed meter");

  panelNode.querySelector(".pager-more").click();
  await h.flush();
  eq(panelNode.querySelectorAll(".urow[data-mode='flight']").length, 40, "flight second page");
  check(Boolean(panelNode.querySelector('.panel-aside [data-key="flight:open-board"]')), "flight Board button");

  const toggle7 = panelNode.querySelector(".urow[data-unit='example/app:7'] .row-toggle");
  eq(toggle7.getAttribute("aria-expanded"), "false", "unit row starts closed");
  toggle7.click();
  await h.flush();
  const row7Live = panelNode.querySelector(".urow[data-unit='example/app:7']");
  eq(row7Live.querySelector(".row-toggle").getAttribute("aria-expanded"), "true",
    "unit row opens");
  const detail = row7Live.querySelector(".urow-detail");
  check(detail && !detail.hidden, "unit detail visible");
  check(detail.textContent.includes("Blocked by"), "blocked by details");
  eq(detail.querySelectorAll(".detail-list li").length, 3, "all dependency targets listed");
  check(detail.textContent.includes("Waiting for a decision"), "pending block detail");
  check(detail.querySelector(".wait-line").textContent.includes("Blocked work"),
    "open wait work title");

  panelNode.querySelector(".urow[data-unit='example/app:7'] .row-toggle").focus();
  await h.advance(5000);
  await h.flush();
  check(h.dashboardCalls().length >= 2, "flight refresh requested");
  const refreshed = document.getElementById("flight");
  eq(refreshed.querySelectorAll(".urow[data-mode='flight']").length, 40,
    "flight pager kept after refresh");
  const refreshed7 = refreshed.querySelector(".urow[data-unit='example/app:7']");
  eq(refreshed7.querySelector(".row-toggle").getAttribute("aria-expanded"), "true",
    "unit open kept after refresh");
  check(!refreshed7.querySelector(".urow-detail").hidden, "unit detail visible after refresh");
  eq(document.activeElement.getAttribute("data-focus-key"), "unit:example/app:7",
    "unit focus kept after refresh");

  const beforeCalls = h.calls.length;
  const beforeHistory = h.history.calls.length;
  document.querySelector('[data-key="flight:open-board"]').click();
  await h.flush();
  eq(h.history.calls.length, beforeHistory + 1, "Board click updates history");
  check(h.location.search.includes("view=work"), "Board location view");
  check(Boolean(document.getElementById("board")), "Board anchor rendered");
  eq(h.calls.length, beforeCalls, "Board click makes no request");
  await h.cleanup();
`)
	})

	t.Run("empty flight", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const h = makeHarness({
    responder: baseResponder({ raw: baseRaw({ projects: ["example/app"] }) }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const panelNode = document.getElementById("flight");
  eq(panelNode.querySelector(".panel-head .count").textContent, "0", "empty flight count");
  eq(panelNode.querySelector(".empty").textContent,
    "No unit is in progress, in review or ready to land.", "empty flight message");
  await h.cleanup();
`)
	})
}

// TestRedesignNowTasks covers the Tasks panel: task ordering, progress and
// status breakdown, expansion to every unit of a task, the row of units
// without a task and Open plan.
func TestRedesignNowTasks(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("cards expansion root row and open plan", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const mkItem = (project, id, kind, title, status) => ({
    id, kind, title, issue: project + "#" + id, status,
  });
  const dep = (project, id, status) => ({
    kind: "dependency",
    text: "waiting for Unit " + id,
    item: { id, kind: "unit", title: "Unit " + id, issue: project + "#" + id, status: status || "In progress" },
  });
  const specialAll = [
    mkUnit("example/app", 91, "Landed", { status_at: at(10000) }),
    mkUnit("example/app", 92, "Completed", { status_at: at(20000) }),
    mkUnit("example/app", 93, "Withdrawn", { status_at: at(30000) }),
    mkUnit("example/app", 94, "Boarded", { status_at: at(600) }),
    mkUnit("example/app", 95, "Approved", { status_at: at(600) }),
    mkUnit("example/app", 96, "Submitted", { status_at: at(600) }),
    mkUnit("example/app", 97, "In progress", {
      status_at: at(600),
      blocked: [{ kind: "pending", item: null, text: "Need decision" }],
    }),
    mkUnit("example/app", 98, "Dispatched", {
      status_at: at(600),
      blocked: [dep("example/app", 97, "In progress")],
    }),
    mkUnit("example/app", 99, "Dispatched", {
      status_at: at(600),
      blocked: [dep("example/app", 98, "Dispatched")],
    }),
    mkUnit("example/app", 100, "Mystery", { status_at: at(600) }),
  ];
  const specialItem = mkItem("example/app", 9, "task", "Special task", "In progress");
  const specialActiveIds = new Set([94, 95, 96, 97, 98, 99, 100]);
  const special = {
    project: "example/app",
    item: specialItem,
    owner: "architect",
    summary: "10 units",
    waits: [{
      project: "example/app", id: 80, kind: "answer", waited_session: "architect",
      waited_item: null, reason: "task wait reason", started_at: at(900),
      work_item: specialItem,
    }],
    units: specialAll.filter((unit) => specialActiveIds.has(unit.item.id)),
    all_units: specialAll,
    total_units: 10,
    landed_units: 2,
  };
  const blank = {
    project: "example/app",
    item: mkItem("example/app", 3, "task", "", "In progress"),
    owner: null,
    waits: [],
    units: [],
    all_units: [],
    total_units: 0,
    landed_units: 0,
  };
  const webTasks = [];
  for (let i = 0; i < 13; i += 1) {
    const id = 200 + i;
    webTasks.push({
      project: "example/web",
      item: mkItem("example/web", id, "task", "Web task " + id, "In progress"),
      owner: i === 0 ? "webowner" : null,
      waits: [],
      units: [],
      all_units: [],
      total_units: 0,
      landed_units: 0,
    });
  }
  const root50 = mkUnit("example/app", 50, "In progress", {
    status_at: at(600),
    blocked: [{ kind: "pending", item: null, text: "root decision" }],
  });
  const root51 = mkUnit("example/app", 51, "Dispatched", { status_at: at(600) });
  const finished = [
    { project: "example/app", item: mkItem("example/app", 51, "unit", "Unit 51", "Landed"),
      ended_at: at(3600), task: null, session: "engineer" },
    { project: "example/app", item: mkItem("example/app", 52, "unit", "Finished root 52", "Completed"),
      ended_at: at(7200), task: null, session: "engineer" },
    { project: "example/app", item: mkItem("example/app", 53, "unit", "Withdrawn root 53", "Withdrawn"),
      ended_at: at(10800), task: null, session: "engineer" },
    { project: "example/app", item: mkItem("example/app", 54, "unit", "Task finished 54", "Landed"),
      ended_at: at(1800), task: specialItem, session: "engineer" },
  ];
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    active: {
      tasks: [special, ...webTasks, blank],
      units: [root50, root51],
    },
    finished,
    sessions: [],
    anomalies: [],
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("tasks");
  check(Boolean(panel), "tasks panel exists");
  eq(panel.querySelector(".panel-head .count").textContent, "15", "tasks panel count");
  let rows = Array.from(panel.querySelectorAll("article.task"));
  eq(rows.map((row) => row.getAttribute("data-render-key")), [
    "task:example/app:3", "task:example/app:9",
    "task:example/web:200", "task:example/web:201",
    "task:example/web:202", "task:example/web:203",
  ], "tasks sorting");

  const blankRow = rows[0];
  eq(blankRow.querySelector(".task-title").textContent, "Untitled task", "empty task title");
  eq(blankRow.querySelector(".task-owner").textContent, "no owner", "missing owner label");
  eq(blankRow.querySelector(".task-breakdown").textContent, "No units", "empty task breakdown");
  eq(blankRow.querySelector(".task-landed").textContent, "0 / 0 landed", "empty task landed");
  eq(blankRow.querySelector(".task-steps"), null, "empty task no steps");

  const specialRow = rows[1];
  eq(specialRow.querySelector(".task-title").textContent, "Special task", "special title");
  eq(specialRow.querySelector(".task-owner").textContent, "owner architect", "task owner");
  const specialToggle = specialRow.querySelector('[data-state-key="task:example/app:9"]');
  eq(specialToggle.getAttribute("aria-expanded"), "false", "special task starts closed");
  const specialBodyInitial = specialRow.querySelector(".task-body");
  check(specialBodyInitial && specialBodyInitial.hidden, "closed task body hidden");
  eq(specialBodyInitial.querySelectorAll(".urow").length, 0, "closed task body lazy");

  const breakdown = "2 done · 2 ready to land · 1 in review · 1 in progress · 2 queued · 1 other · 1 withdrawn";
  check(Boolean(specialRow.querySelector(".task-progress .progress")), "task progress bar");
  eq(specialRow.querySelector(".task-progress .task-landed").textContent,
    "2 / 10 landed", "task landed text");
  eq(Array.from(specialRow.querySelector(".task-foot").children).map((node) => node.textContent),
    [breakdown, "2 dependency steps to go"], "task foot has the breakdown and the steps to go");
  const taskWaits = specialRow.querySelector(".task-waits");
  eq(taskWaits.querySelectorAll(".wait-line").length, 1, "task wait line count");
  check(taskWaits.textContent.includes("Special task")
    && taskWaits.textContent.includes("task wait reason")
    && taskWaits.textContent.includes("architect"), "task wait line content");

  panel.querySelector(".pager-more").click();
  await h.flush();
  rows = Array.from(panel.querySelectorAll("article.task"));
  eq(rows.length, 16, "tasks second page");
  eq(rows.slice(14).map((row) => row.getAttribute("data-render-key")),
    ["task:example/web:212", "task:root"], "tasks last rows");

  const rootRow = rows[15];
  eq(rootRow.querySelector(".task-title").textContent, "Units without a task", "root title");
  check(rootRow.querySelector(".task-head").textContent.includes("2 open"), "root open text");
  eq(rootRow.querySelector(".task-breakdown").textContent, "1 in progress · 1 queued",
    "root breakdown");
  eq(rootRow.querySelector('[data-state-key="task:root"]').getAttribute("aria-expanded"),
    "false", "root row starts closed");

  const specialLive = panel.querySelector('[data-render-key="task:example/app:9"]');
  specialLive.querySelector('[data-state-key="task:example/app:9"]').click();
  await h.flush();
  eq(specialLive.querySelector('[data-state-key="task:example/app:9"]').getAttribute("aria-expanded"),
    "true", "special task opens");
  const specialBody = specialLive.querySelector(".task-body");
  check(!specialBody.hidden, "special task body visible");
  eq(Array.from(specialBody.querySelectorAll(".urow")).map((row) => row.getAttribute("data-render-key")),
    Array.from({ length: 10 }, (_, index) => "unit:example/app:" + (91 + index)),
    "task all units order");
  check(Boolean(specialBody.querySelector(".task-marker")), "task unit marker");

  const rootLive = panel.querySelector('[data-render-key="task:root"]');
  rootLive.querySelector('[data-state-key="task:root"]').click();
  await h.flush();
  const rootBody = rootLive.querySelector(".task-body");
  check(!rootBody.hidden, "root body visible");
  eq(Array.from(rootBody.querySelectorAll(".urow")).map((row) => row.getAttribute("data-render-key")),
    ["unit:example/app:50", "unit:example/app:51", "unit:example/app:52", "unit:example/app:53"],
    "root merged units sorted and deduped");
  eq(rootBody.querySelector('[data-render-key="unit:example/app:54"]'), null,
    "task-owned finished unit excluded from root");
  const finishedRoot = rootBody.querySelector('[data-render-key="unit:example/app:52"]');
  check(Boolean(finishedRoot.querySelector(".urow-time time")), "finished root unit relative time");
  eq(finishedRoot.querySelector(".wait-line"), null, "finished root unit no waits");
  eq(Array.from(rootBody.querySelectorAll('[data-render-key="unit:example/app:50"] .urow-time .waits-for > *'))
    .map((node) => node.textContent), ["after", "a decision"], "active blocked root unit reads after a decision");
  check(!rootBody.textContent.includes("root decision"), "root unit decision text stays in the unit details");

  const blankLive = panel.querySelector('[data-render-key="task:example/app:3"]');
  const blankLink = blankLive.querySelector(".task-head a.ref");
  blankLink.addEventListener("click", (event) => event.preventDefault());
  blankLink.click();
  await h.flush();
  eq(blankLive.querySelector('[data-state-key="task:example/app:3"]').getAttribute("aria-expanded"),
    "false", "task issue link does not toggle");
  blankLive.querySelector(".task-title").click();
  await h.flush();
  eq(blankLive.querySelector('[data-state-key="task:example/app:3"]').getAttribute("aria-expanded"),
    "true", "task head click toggles");
  check(blankLive.querySelector(".task-body .empty").textContent.includes("No units"),
    "empty task body message");

  i18n.setLocale("zh");
  await h.flush();
  const zhRow = document.querySelector('#tasks [data-render-key="task:example/app:9"]');
  const zhLabel = zhRow.querySelector(".task-breakdown").textContent + "；10 个里 2 个已落地";
  const zhBar = zhRow.querySelector(".task-progress .progress");
  eq([zhBar.getAttribute("aria-label"), zhBar.getAttribute("title")], [zhLabel, zhLabel],
    "Chinese progress label joins its parts with a full-width semicolon");
  i18n.setLocale("en");
  await h.flush();

  const callsBeforePlan = h.calls.length;
  const historyBeforePlan = h.history.calls.length;
  document.querySelector('[data-key="tasks:open-work"]').click();
  await h.flush();
  eq(h.history.calls.length, historyBeforePlan + 1, "Open plan updates history");
  check(h.location.search.includes("view=work") && h.location.search.includes("layout=plan"),
    "Open plan location");
  check(Boolean(document.getElementById("plan")), "Plan anchor rendered");
  eq(h.calls.length, callsBeforePlan, "Open plan makes no request");
  await h.cleanup();
`)
	})

	t.Run("root row beyond the visible page updates the hidden count", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const tasks = [];
  for (let id = 1; id <= 8; id += 1) {
    tasks.push({
      project: "example/app",
      item: { id, kind: "task", title: "Task " + id, issue: "example/app#" + id, status: "In progress" },
      owner: null, waits: [], units: [], all_units: [], total_units: 0, landed_units: 0,
    });
  }
  let rootUnits = [];
  const h = makeHarness({
    responder: baseResponder({
      dashboard: () => jsonResponse(200, baseRaw({ projects: ["example/app"], active: { tasks, units: rootUnits } })),
    }),
  });
  const controller = h.create({ views: nowViews(h) });
  controller.start();
  await h.flush();
  const more = () => document.querySelector("#tasks .pager-more");
  const rows = () => Array.from(document.querySelectorAll("#tasks article.task"));
  eq(rows().length, 6, "first task page");
  eq(more().textContent, "Show 2 more2 not shown", "eight tasks leave two hidden");

  rootUnits = [mkUnit("example/app", 50, "In progress")];
  await controller.refreshNow();
  await h.flush();
  eq(rows().length, 6, "root row stays beyond the first page");
  eq(more().textContent, "Show 3 more3 not shown", "new hidden root row is counted");

  rootUnits = [];
  await controller.refreshNow();
  await h.flush();
  eq(more().textContent, "Show 2 more2 not shown", "removed hidden root row leaves the count");

  rootUnits = [mkUnit("example/app", 51, "Dispatched")];
  await controller.refreshNow();
  await h.flush();
  more().click();
  await h.flush();
  eq(rows().map((row) => row.getAttribute("data-render-key")),
    tasks.map((task) => "task:example/app:" + task.item.id).concat(["task:root"]),
    "showing more reveals the remaining tasks and the root row");
  eq(more(), null, "no pager once every row is shown");
  await h.cleanup();
`)
	})
}

// TestRedesignNowProjectBadges checks where the Now view shows project badges:
// entries numbered repo#N, units and tasks, never carry one; pending items and
// anomaly groups carry one when several projects are on screen and none when
// one project is.
func TestRedesignNowProjectBadges(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const appTask = { id: 9, kind: "task", title: "App task", issue: "example/app#9", status: "In progress" };
  const unit10 = mkUnit("example/app", 10, "In progress", { status_at: "2026-12-20T11:30:00Z" });
  const unit11 = mkUnit("example/app", 11, "Created", {
    session: "architect",
    session_role: "owner",
    blocked: [{ kind: "dependency", text: "waiting for Unit 10 to land", item: unit10.item }],
  });
  const unit20 = mkUnit("example/web", 20, "Submitted", { status_at: "2026-12-20T11:00:00Z" });
  const unit21 = mkUnit("example/web", 21, "Created", { session: "architect", session_role: "owner" });
  const rawFor = (projects) => {
    const keep = (entry) => projects.includes(entry.project);
    return baseRaw({
      projects: ["example/app", "example/web"],
      waiting: [
        { ...mkWaiting("example/app", 4, "2026-12-20T10:00:00Z"), item: unit10.item },
        { ...mkWaiting("example/web", 5, "2026-12-20T10:30:00Z"), item: unit20.item },
      ].filter(keep),
      active: {
        tasks: [{
          project: "example/app", item: appTask, owner: "architect", summary: "3 units", waits: [],
          units: [unit10, unit11], all_units: [unit10, unit11], total_units: 3, landed_units: 1,
        }].filter(keep),
        units: [unit20, unit21].filter(keep),
      },
      anomalies: [
        { project: "example/app", id: "a1", kind: "overdue", since: "2026-12-20T11:30:00Z", recipients: [] },
        { project: "example/web", id: "a2", kind: "branch-missing", since: "2026-12-20T11:00:00Z",
          recipients: ["architect"] },
      ].filter(keep),
      finished: [
        { project: "example/app", item: { id: 12, kind: "unit", title: "Unit 12", issue: "example/app#12",
          status: "Landed" }, ended_at: "2026-12-20T11:50:00Z", task: appTask },
        { project: "example/web", item: { id: 22, kind: "task", title: "Web task", issue: "example/web#22",
          status: "Completed" }, ended_at: "2026-12-20T11:40:00Z", task: null },
      ].filter(keep),
      decisions: [
        { project: "example/app", id: 1, source: "user", question: "Ship it?", options: [], choice: "Yes",
          reason: "", undo: "", by: "architect", at: "2026-12-20T11:55:00Z", corrected_at: null, item: null,
          category: "user", dismiss_anomaly_ids: [] },
      ].filter(keep),
      sessions: [mkSession("engineer"), mkSession("architect")],
    });
  };
  const responder = (projects) => baseResponder({
    dashboard: (call) => jsonResponse(200, rawFor(urlProject(call.url) === "" ? projects : [urlProject(call.url)])),
    fleetBody: fleetBody([fleetTarget("main", 1, 0)]),
    reportBody: reportBody([reportTarget("main", [landing(7, "v7")])]),
  });
  // Each badge as "<panel id>: <badge text>", in document order.
  const badges = () => Array.from(document.querySelectorAll("#content .project")).map((node) => {
    const panel = node.closest("#content section[id]");
    return (panel ? panel.id : "?") + ": " + node.textContent;
  });
  const badgeHosts = () => Array.from(document.querySelectorAll("#content .project"))
    .map((node) => node.closest(".need-head, #anomalies-now li") ? "allowed" : node.parentElement.className);

  const all = makeHarness({ responder: responder(["example/app", "example/web"]) });
  all.create({ views: nowViews(all) }).start();
  await all.flush();
  eq(all.nowModel.ctx.single, false, "two projects are on screen");
  eq(Array.from(document.querySelectorAll("#tasks article.task")).map((row) => row.getAttribute("data-render-key")),
    ["task:example/app:9", "task:root"], "the task row and the row of units without a task are shown");
  check(document.querySelectorAll("#flight .urow").length === 2, "both in-flight units are shown");
  check(document.querySelectorAll("#queue .urow").length === 2, "both queued units are shown");
  check(document.querySelectorAll("#activity li.activity").length >= 4, "Latest lists the unit, task and decision events");
  eq(badges(), [
    "needs: example/app", "needs: example/web",
    "anomalies-now: example/app", "anomalies-now: example/web",
  ], "only pending items and anomaly groups carry a project badge");
  eq(badgeHosts().filter((host) => host !== "allowed"), [], "no badge outside the need heads and anomaly groups");
  document.querySelector('#tasks [data-state-key="task:example/app:9"]').click();
  await all.flush();
  document.querySelector('#flight [data-state-key="unit:example/app:10"]').click();
  await all.flush();
  check(document.querySelectorAll("#tasks .task-body .urow").length === 2, "the task shows its units");
  check(Boolean(document.querySelector("#flight dl.details")), "the unit shows its details");
  eq(badges(), [
    "needs: example/app", "needs: example/web",
    "anomalies-now: example/app", "anomalies-now: example/web",
  ], "expanded tasks and units add no project badge");
  await all.cleanup();

  const one = makeHarness({ responder: responder(["example/app", "example/web"]), search: "?project=example/app" });
  one.create({ views: nowViews(one) }).start();
  await one.flush();
  eq(one.nowModel.ctx.single, true, "one project is on screen");
  check(document.querySelectorAll("#needs .need-head").length === 1, "the pending item is shown");
  check(document.querySelectorAll("#anomalies-now li").length === 1, "the anomaly group is shown");
  check(document.querySelectorAll("#tasks article.task").length === 1, "the task row is shown");
  document.querySelector('#tasks [data-state-key="task:example/app:9"]').click();
  await one.flush();
  eq(badges(), [], "one project on screen shows no project badge");
  await one.cleanup();
`)
}

// TestRedesignNowUpNext covers Up next: the split of queued units by
// dependency steps into Dependencies met, Next and Later, their ordering and the
// collapsed Later group.
func TestRedesignNowUpNext(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("groups ordering and later disclosure", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const mkDep = (project, id, status, title) => ({
    kind: "dependency",
    text: "waiting for " + id,
    item: {
      project, id, kind: "unit", title: title || ("Unit " + id),
      issue: project + "#" + id, status: status || "Dispatched",
    },
  });
  const units = [];
  for (let id = 100; id <= 109; id += 1) {
    units.push(mkUnit("example/app", id, "Dispatched", { status_at: at(600) }));
  }
  const addBlocked = (project, id, blocked) => {
    units.push(mkUnit(project, id, "Dispatched", { status_at: at(600), blocked }));
  };
  addBlocked("example/app", 141, [mkDep("example/app", 101)]);
  addBlocked("example/app", 142, [mkDep("example/app", 101)]);
  addBlocked("example/app", 143, [mkDep("example/app", 101)]);
  addBlocked("example/app", 144, [mkDep("example/app", 100)]);
  addBlocked("example/app", 145, [mkDep("example/app", 102)]);
  addBlocked("example/app", 110, [mkDep("example/app", 100)]);
  units[units.length - 1].project = "example/web";
  units[units.length - 1].item.issue = "example/web#110";
  addBlocked("example/app", 111, [mkDep("example/app", 9999, "In progress", "Missing target")]);
  addBlocked("example/app", 112, [{ kind: "pending", item: null, text: "Need a decision" }]);
  addBlocked("example/app", 201, [mkDep("example/app", 141)]);
  addBlocked("example/app", 202, [mkDep("example/app", 144)]);
  addBlocked("example/app", 203, [mkDep("example/app", 144)]);
  addBlocked("example/app", 204, [mkDep("example/app", 201)]);
  for (let id = 205; id <= 222; id += 1) {
    addBlocked("example/app", id, [mkDep("example/app", id - 1)]);
  }
  units.push(mkUnit("example/app", 300, "In progress", { status_at: at(600) }));
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    active: { tasks: [], units },
    sessions: [],
    anomalies: [],
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("queue");
  check(Boolean(panel), "queue panel exists");
  eq(panel.querySelector(".panel-head .count").textContent, "40", "queue panel count");

  const titles = Array.from(panel.querySelectorAll("h3.group-title"));
  eq(titles.length, 2, "visible group titles initially");
  check(titles[0].textContent.includes("Dependencies met")
    && titles[0].querySelector(".count").textContent === "10", "ready group title");
  check(titles[1].textContent.includes("Next")
    && titles[1].querySelector(".count").textContent === "8", "next group title");

  const readyPager = panel.querySelector('[data-render-key="pager:queue:ready"]');
  check(Boolean(readyPager), "ready pager exists");
  const readyRows = Array.from(readyPager.querySelectorAll(".urow[data-mode='queue']"));
  eq(readyRows.map((row) => row.getAttribute("data-unit")), [
    "example/app:101", "example/app:100", "example/app:102", "example/app:103",
    "example/app:104", "example/app:105", "example/app:106", "example/app:107",
  ], "ready ordering");
  check(readyRows[0].querySelector(".urow-deps .tag").textContent.includes("ready to start"), "ready tag label");
  eq(readyRows[0].querySelector(".urow-unblocks").textContent, "unblocks 3", "ready unblocks 3");
  eq(readyRows[1].querySelector(".urow-unblocks").textContent, "unblocks 2", "ready unblocks 2");
  eq(readyRows[2].querySelector(".urow-unblocks").textContent, "unblocks 1", "ready unblocks 1");
  eq(readyRows[3].querySelector(".urow-unblocks").textContent, "", "ready unblocks zero omitted");

  const nextPager = panel.querySelector('[data-render-key="pager:queue:next"]');
  check(Boolean(nextPager), "next pager exists");
  const nextRows = Array.from(nextPager.querySelectorAll(".urow[data-mode='queue']"));
  eq(nextRows.map((row) => row.getAttribute("data-unit")), [
    "example/app:144", "example/app:141", "example/web:110", "example/app:111",
    "example/app:112", "example/app:142", "example/app:143", "example/app:145",
  ], "next ordering");

  const row144 = nextRows[0];
  eq(row144.querySelector(".urow-unblocks").textContent, "unblocks 2", "next unblocks 2");
  const dep144 = row144.querySelector(".urow-deps .dep");
  eq(dep144.getAttribute("title"), "Unit 100 — Dispatched", "dependency chip title");
  check(dep144.querySelector("a.ref").textContent.includes("app#100"), "multi-project dependency label");
  eq(nextRows[1].querySelector(".urow-unblocks").textContent, "unblocks 1", "next unblocks 1");
  eq(nextRows[2].querySelector(".urow-deps .dep").getAttribute("title"), "Unit 100 — Dispatched",
    "cross-project dependency title");
  const missingDep = nextRows[3].querySelector(".urow-deps .dep");
  eq(missingDep.getAttribute("title"), "Missing target — In progress", "missing target title");
  eq(missingDep.getAttribute("data-stage"), "outside", "missing target stage");
  const pendingOnly = nextRows[4].querySelector(".urow-deps .waits-for");
  eq(pendingOnly.querySelectorAll(".dep").length, 0, "pending-only has no dependency links");
  check(pendingOnly.querySelector(".tag").textContent.includes("a decision"), "pending-only tag text");

  const later = panel.querySelector('details.disclosure[data-state-key="queue:later"]');
  check(Boolean(later), "Later disclosure exists");
  eq(later.open, false, "Later starts closed");
  const laterSummary = later.querySelector("summary");
  check(laterSummary.textContent.includes("Later")
    && laterSummary.textContent.includes("22")
    && laterSummary.textContent.includes("2 to 21 dependency steps away"), "Later summary text");
  eq(later.querySelector(".pager"), null, "Later body lazy while closed");

  laterSummary.click();
  later.dispatchEvent(new Event("toggle"));
  await h.flush();
  const laterLive = panel.querySelector('details[data-state-key="queue:later"]');
  check(laterLive.open, "Later opens");
  const laterRows = Array.from(laterLive.querySelectorAll('[data-render-key="pager:queue:later"] .urow[data-mode="queue"]'));
  eq(laterRows.slice(0, 5).map((row) => row.getAttribute("data-unit")), [
    "example/app:201", "example/app:202", "example/app:203",
    "example/app:204", "example/app:205",
  ], "Later ordering");
  await h.cleanup();
`)
	})

	t.Run("empty queue and dependency cycle", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const empty = makeHarness({
    responder: baseResponder({ raw: baseRaw({ projects: ["example/app"] }) }),
  });
  empty.create({ views: nowViews(empty) }).start();
  await empty.flush();
  const emptyQueue = document.getElementById("queue");
  eq(emptyQueue.querySelector(".panel-head .count").textContent, "0", "empty queue count");
  eq(emptyQueue.querySelector(".empty").textContent, "Nothing is queued.", "empty queue message");
  eq(emptyQueue.querySelector('details[data-state-key="queue:later"]'), null,
    "empty queue has no Later disclosure");
  await empty.cleanup();

  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const mkDep = (id, status) => ({
    kind: "dependency",
    text: "waiting for " + id,
    item: { id, kind: "unit", title: "Unit " + id, issue: "example/app#" + id, status: status || "Dispatched" },
  });
  const cycleRaw = baseRaw({
    projects: ["example/app"],
    active: { tasks: [], units: [
      mkUnit("example/app", 120, "Dispatched", { status_at: at(600), blocked: [mkDep(121)] }),
      mkUnit("example/app", 121, "Dispatched", { status_at: at(600), blocked: [mkDep(120)] }),
      mkUnit("example/app", 130, "Dispatched", { status_at: at(600), blocked: [mkDep(9999, "In progress")] }),
    ] },
    sessions: [],
    anomalies: [],
  });
  const cycle = makeHarness({ responder: baseResponder({ raw: cycleRaw }) });
  cycle.create({ views: nowViews(cycle) }).start();
  await cycle.flush();
  const cycleQueue = document.getElementById("queue");
  eq(cycleQueue.querySelector(".panel-head .count").textContent, "3", "cycle queue count");
  const cycleTitles = Array.from(cycleQueue.querySelectorAll("h3.group-title"));
  eq(cycleTitles.length, 1, "cycle visible group title count");
  check(cycleTitles[0].textContent.includes("Next"), "cycle next title");
  const cycleNext = cycleQueue.querySelector('[data-render-key="pager:queue:next"]');
  eq(Array.from(cycleNext.querySelectorAll(".urow")).map((row) => row.getAttribute("data-unit")),
    ["example/app:121", "example/app:130"], "cycle and missing target in Next");
  const cycleLater = cycleQueue.querySelector('details[data-state-key="queue:later"]');
  check(Boolean(cycleLater), "cycle Later exists");
  check(cycleLater.querySelector("summary").textContent.includes("2 dependency steps away"),
    "cycle Later summary exact two steps");
  cycleLater.querySelector("summary").click();
  cycleLater.dispatchEvent(new Event("toggle"));
  await cycle.flush();
  const cycleLaterLive = cycleQueue.querySelector('details[data-state-key="queue:later"]');
  eq(Array.from(cycleLaterLive.querySelectorAll(".urow")).map((row) => row.getAttribute("data-unit")),
    ["example/app:120"], "cycle remaining unit in Later");
  await cycle.cleanup();
`)
	})
}

// TestRedesignNowSessions covers the Sessions panel: flagged sessions first,
// the content of a card, the times in the expanded detail and sessions that
// share a name.
func TestRedesignNowSessions(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("cards order content and details", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const unitRef = (id, status) => ({
    project: "example/app",
    item: { id, kind: "unit", title: "Unit " + id, issue: "example/app#" + id, status },
  });
  const sessions = [
    { ...mkSession("quiet", {
      owner_units: [unitRef(41, "In progress")],
      last_recorded: at(-600), last_received: at(-1800), last_queried_at: at(-180),
    }) },
    { ...mkSession("engineer", {
      owner_units: [unitRef(42, "Dispatched"), unitRef(43, "Dispatched")],
      assignee_units: [
        unitRef(31, "Returned"), unitRef(32, "In progress"), unitRef(33, "In progress"),
      ],
      waits: [{
        kind: "answer", waited_session: "architect", waited_item: null,
        reason: "Which env?", started_at: at(-600), work_item: null,
      }],
      last_recorded: at(-300), registered_at: at(-7200), last_received: at(-60),
      last_queried_at: at(-120), wake: "peers",
    }) },
    { ...mkSession("lazy", {
      last_recorded: null, last_received: at(-120),
      last_queried_at: "not-a-time", wake: "bogus",
    }) },
    { ...mkSession("architect", {
      no_telemetry_received: true, last_recorded: null, registered_at: null,
      last_received: null, last_queried_at: null, wake: "ineffective",
    }) },
  ];
  for (let i = 0; i < 5; i += 1) {
    sessions.push({ ...mkSession("extra" + i, {
      last_recorded: at(-1200), last_received: at(-120),
    }) });
  }
  const raw = baseRaw({ projects: ["example/app"], sessions });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("sessions");
  check(Boolean(panel), "sessions panel exists");
  eq(panel.querySelector(".panel-head .count").textContent, "9", "sessions total count");
  eq(panel.querySelector(".panel-aside .tag").textContent, "2 flagged", "flagged aside text");
  eq(panel.querySelector('details[data-state-key="sessions:offline"]'), null, "no offline group without offline sessions");

  const cards = Array.from(panel.querySelectorAll("article.session"));
  eq(cards.map((card) => card.querySelector(".session-name").textContent),
    ["engineer", "architect", "quiet", "lazy", "extra0", "extra1"], "flagged sessions first on the first page");
  eq(cards.map((card) => card.getAttribute("data-tone")),
    ["warn", "warn", "", "", "", ""], "session card tones");

  const engineer = cards[0];
  const engineerHead = engineer.querySelector(".session-head");
  eq(engineer.querySelector(".session-name").getAttribute("title"), "engineer", "session name title");
  check(engineerHead.textContent.includes("active 1m ago"), "head shows the latest of the four times");
  check(!engineerHead.textContent.includes("recorded"), "recorded time left the head");
  const engineerActive = engineerHead.querySelector("time");
  check(engineerActive.getAttribute("title").includes("2026-12-20 11:59:00 UTC+00:00"),
    "head time title has the full local time");
  check(engineerActive.getAttribute("title").includes("last telemetry"),
    "head time title names the source of the latest time");
  const engineerLoad = engineer.querySelector(".session-load");
  check(engineerLoad.textContent.includes("assignee of 3 · owner of 2"), "session load counts");
  eq(Array.from(engineerLoad.querySelectorAll(".session-status .nowrap")).map((node) => node.textContent),
    ["Returned1", "In progress2"], "status pills in stage order with counts");
  eq(Array.from(engineer.querySelectorAll(".session-flags .tag")).map((node) => node.textContent),
    ["1 open wait", "1 returned or unboarded"], "engineer reason tags");
  const engineerWait = engineer.querySelector(".session-waits .wait-line");
  check(Boolean(engineerWait), "engineer wait line exists");
  check(engineerWait.textContent.includes("Waiting for an answer from architect: Which env?"),
    "engineer wait phrase");
  check(engineerWait.textContent.includes("10m"), "engineer wait elapsed");

  const architect = cards[1];
  check(architect.querySelector(".session-head").textContent.includes("active Never"),
    "architect active Never");
  eq(architect.querySelector(".session-load").textContent, "no open units", "architect load empty");
  eq(Array.from(architect.querySelectorAll(".session-flags .tag")).map((node) => node.textContent),
    ["No telemetry received"], "architect reason tag");
  eq(architect.querySelector(".session-waits"), null, "architect has no waits");

  const quiet = cards[2];
  check(quiet.querySelector(".session-head").textContent.includes("active 3m ago"),
    "quiet shows the recent query, not the older record");
  check(quiet.querySelector(".session-load").textContent.includes("owner of 1"), "quiet load");
  eq(Array.from(quiet.querySelectorAll(".session-status .pill")).map((node) => node.textContent),
    ["In progress"], "quiet status pill");
  eq(quiet.querySelector(".session-flags"), null, "quiet has no flags");
  eq(quiet.querySelector(".session-waits"), null, "quiet has no waits");

  const lazy = cards[3];
  check(lazy.querySelector(".session-head").textContent.includes("active 2m ago"), "lazy active from telemetry");
  eq(lazy.querySelector(".session-load").textContent, "no open units", "lazy no open units");

  const engineerDetails = engineer.querySelector("details");
  engineerDetails.querySelector("summary").click();
  engineerDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  check(engineerDetails.open, "session card opens");
  const detailBody = engineerDetails.querySelector(".session-detail");
  check(Boolean(detailBody), "session detail body built on open");
  eq(detailBody.querySelector("dt").textContent, "Name registered", "session detail label");
  eq(detailBody.querySelector("dd time").textContent, "2026-12-20 10:00:00 UTC+00:00",
    "Name registered full local time");
  eq(detailBody.querySelectorAll("dt")[1].textContent, "Last recorded", "Last recorded detail label");
  eq(detailBody.querySelectorAll("dd time")[1].textContent, "2026-12-20 11:55:00 UTC+00:00",
    "Last recorded full local time");
  await h.cleanup();
`)
	})

	t.Run("assignee oldest wait times", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const unitRef = (id, status) => ({
    project: "example/app",
    item: { id, kind: "unit", title: "Unit " + id, issue: "example/app#" + id, status },
  });
  const units = [
    mkUnit("example/app", 61, "Dispatched", { status_at: at(-10800) }),
    mkUnit("example/app", 62, "Dispatched", { status_at: at(-600) }),
    mkUnit("example/app", 63, "In progress", { status_at: at(-1200) }),
    mkUnit("example/app", 64, "Approved", { status_at: at(-2400) }),
    mkUnit("example/app", 71, "Dispatched", { session: "architect", role: "owner", status_at: at(-18000) }),
    mkUnit("example/app", 72, "Approved", { session: "architect", role: "owner", status_at: at(-18000) }),
  ];
  const sessions = [
    mkSession("engineer", {
      assignee_units: [
        unitRef(61, "Dispatched"), unitRef(62, "Dispatched"),
        unitRef(63, "In progress"), unitRef(64, "Approved"),
      ],
      last_recorded: at(-60), last_received: at(-60),
    }),
    mkSession("architect", {
      owner_units: [unitRef(71, "Dispatched"), unitRef(72, "Approved")],
      last_recorded: at(-60), last_received: at(-60),
    }),
  ];
  const raw = baseRaw({ projects: ["example/app"], active: { tasks: [], units }, sessions });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const panel = document.getElementById("sessions");
  const card = (name) => Array.from(panel.querySelectorAll("article.session"))
    .find((entry) => entry.querySelector(".session-name").textContent === name);
  const engineer = card("engineer");
  check(Boolean(engineer), "engineer card exists");
  const statusEntries = Array.from(engineer.querySelectorAll(".session-load .session-status .nowrap"));
  eq(statusEntries.map((entry) => entry.querySelector(".pill").textContent),
    ["Dispatched", "In progress", "Approved"], "engineer status pills keep their order");
  eq(statusEntries.map((entry) => entry.textContent),
    ["Dispatched2, oldest 3h ago", "In progress1", "Approved1, oldest 40m ago"],
    "engineer status counts with the oldest wait time");
  const dispatchedTime = statusEntries[0].querySelector("time");
  check(Boolean(dispatchedTime), "Dispatched draws a time element");
  eq(dispatchedTime && dispatchedTime.textContent, "3h ago", "Dispatched oldest relative text");
  eq(dispatchedTime && dispatchedTime.getAttribute("datetime"), "2026-12-20T09:00:00.000Z",
    "Dispatched oldest datetime");
  check(Boolean(dispatchedTime) && dispatchedTime.getAttribute("title").includes("2026-12-20 09:00:00 UTC+00:00"),
    "Dispatched oldest title holds the full local time");
  eq(statusEntries[1].querySelector("time"), null, "In progress writes no oldest time");
  const approvedTime = statusEntries[2].querySelector("time");
  check(Boolean(approvedTime), "Approved draws a time element");
  eq(approvedTime && approvedTime.textContent, "40m ago", "Approved oldest relative text");
  eq(approvedTime && approvedTime.getAttribute("datetime"), "2026-12-20T11:20:00.000Z",
    "Approved oldest datetime");
  check(Boolean(approvedTime) && approvedTime.getAttribute("title").includes("2026-12-20 11:20:00 UTC+00:00"),
    "Approved oldest title holds the full local time");

  const architect = card("architect");
  check(Boolean(architect), "architect card exists");
  const architectLoad = architect.querySelector(".session-load");
  check(architectLoad.textContent.includes("owner of 2"), "architect counts its owner units");
  eq(Array.from(architectLoad.querySelectorAll(".session-status .nowrap")).map((entry) => entry.textContent),
    ["Dispatched1", "Approved1"], "owner-counted statuses write counts only");
  eq(architectLoad.querySelectorAll("time").length, 0, "owner-counted card draws no time element");
  check(!architectLoad.textContent.includes("oldest"), "owner-counted card writes no oldest text");
  await h.cleanup();
`)
	})

	t.Run("offline sessions are grouped after running ones", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const unitRef = (id, status) => ({
    project: "example/app",
    item: { id, kind: "unit", title: "Unit " + id, issue: "example/app#" + id, status },
  });
  const sessions = [
    mkSession("away", {
      owner_units: [unitRef(51, "In progress")], unread: 3,
      offline_since: at(-3600), last_call_at: at(-5400), no_telemetry_received: true,
    }),
    mkSession("old", { offline_since: at(-7200), last_call_at: null }),
    mkSession("running", { last_recorded: at(-60), last_received: at(-60), offline_since: null, last_call_at: at(-30) }),
  ];
  for (let index = 0; index < 6; index += 1) {
    sessions.push(mkSession("gone" + index, { offline_since: at(-10800), last_call_at: at(-14400) }));
  }
  const h = makeHarness({ responder: baseResponder({ raw: baseRaw({ projects: ["example/app"], sessions }) }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("sessions");
  eq(panel.querySelector(".panel-aside"), null, "an offline session is not flagged");
  const group = panel.querySelector('details.disclosure[data-state-key="sessions:offline"]');
  check(Boolean(group), "offline group disclosure exists");
  const summary = group && group.querySelector("summary");
  const summaryText = (selector) => {
    const node = summary && summary.querySelector(selector);
    return node ? node.textContent : null;
  };
  eq(summaryText("strong"), "Offline", "offline group title text");
  eq(summaryText(".count"), "8", "offline group count");
  eq(summary && summary.getAttribute("aria-expanded"), "false", "offline group starts collapsed");
  eq(panel.querySelectorAll("article.session").length, 1, "collapsed offline group draws no cards");
  if (summary) {
    summary.click();
    group.dispatchEvent(new Event("toggle"));
    await h.flush();
  }
  const openSummary = panel.querySelector('details[data-state-key="sessions:offline"] summary');
  eq(openSummary && openSummary.getAttribute("aria-expanded"), "true", "offline group opens");
  const cards = Array.from(panel.querySelectorAll("article.session"));
  eq(cards.map((card) => card.querySelector(".session-name").textContent),
    ["running", "away", "old", "gone0", "gone1", "gone2", "gone3"],
    "offline sessions listed after the running one");
  eq(document.querySelector('[data-key="attention:telemetry"]'), null, "offline sessions are not counted as without telemetry");
  eq(panel.querySelectorAll(".session-head .dot.live").length, 1, "only the running card draws the live dot");
  eq(cards[0].querySelector(".session-head .dot.live") !== null, true, "running card draws the live dot");
  const away = cards[1];
  eq(away.getAttribute("data-tone"), "", "offline card is not warn toned");
  const metaRows = (card) => Array.from(card.querySelectorAll(".session-meta .detail-row"))
    .map((row) => [row.querySelector("dt").textContent, row.querySelector("dd").textContent]);
  const awayRows = metaRows(away);
  eq(awayRows[0], ["Offline since", "1h ago"], "offline since is the first row");
  eq(awayRows[1], ["Last call", "1h 30m ago"], "last call follows offline since");
  eq(awayRows[awayRows.length - 1], ["Unread", "3"], "unread is the last row");
  eq(metaRows(cards[2])[1], ["Last call", "unknown"], "unknown last call");
  check(away.querySelector(".session-load").textContent.includes("owner of 1"), "offline owner units shown");
  eq(metaRows(cards[0]).some((row) => row[0] === "Offline since"), false,
    "running card has no offline row");

  const offlineNames = () =>
    Array.from(document.querySelectorAll('#sessions details[data-state-key="sessions:offline"] article.session'))
      .map((card) => card.querySelector(".session-name").textContent);
  const secondPage = ["away", "old", "gone0", "gone1", "gone2", "gone3", "gone4", "gone5"];
  panel.querySelector('.pager-more[data-focus-key="pager:sessions-offline"]').click();
  await h.flush();
  eq(offlineNames(), secondPage, "the offline group shows its second page");
  await h.advance(5000);
  await h.flush();
  eq(offlineNames(), secondPage, "the offline second page is kept after a refresh");
  i18n.setLocale("zh");
  await h.flush();
  eq(offlineNames(), secondPage, "the offline second page is kept after a language switch");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})

	t.Run("only offline sessions show no empty text", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const sessions = [mkSession("away", { offline_since: at(-3600), last_call_at: at(-5400) })];
  const h = makeHarness({ responder: baseResponder({ raw: baseRaw({ projects: ["example/app"], sessions }) }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const panel = document.getElementById("sessions");
  eq(panel.querySelector(".empty"), null, "no empty text when only offline sessions exist");
  const offlineCount = panel.querySelector('details[data-state-key="sessions:offline"] summary .count');
  eq(offlineCount && offlineCount.textContent, "1", "the offline group title and count are listed");
  eq(panel.querySelectorAll("article.session").length, 0, "the collapsed offline card is not drawn");
  await h.cleanup();
`)
	})

	t.Run("a session card draws at most three waits", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const waits = [];
  for (let index = 1; index <= 6; index += 1) {
    waits.push({
      kind: "answer", waited_session: "architect", waited_item: null,
      reason: "Question " + index, started_at: at(-600 * index), work_item: null,
    });
  }
  const sessions = [
    mkSession("quiet", { last_recorded: at(-60), last_received: at(-60) }),
    mkSession("busy", { waits, last_recorded: at(-60), last_received: at(-60) }),
  ];
  const h = makeHarness({ responder: baseResponder({ raw: baseRaw({ projects: ["example/app"], sessions }) }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const panel = document.getElementById("sessions");
  const cards = Array.from(panel.querySelectorAll("article.session"));
  eq(cards.map((card) => card.querySelector(".session-name").textContent), ["busy", "quiet"],
    "the session with waits is ranked with the flagged sessions");
  const busy = cards[0];
  eq(busy.querySelectorAll(".session-waits .wait-line").length, 3, "three wait lines drawn");
  const more = busy.querySelector(".session-waits .waits-more");
  eq(more && more.textContent, "and 3 more", "remaining waits counted");
  eq(Array.from(busy.querySelectorAll(".session-flags .tag")).map((node) => node.textContent), ["6 open waits"],
    "the open waits tag counts every wait");
  await h.cleanup();
`)
	})

	t.Run("empty and duplicate session names", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"], sessions: [] }),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const emptyPanel = document.getElementById("sessions");
  eq(emptyPanel.querySelector(".panel-head .count").textContent, "0", "empty session count");
  eq(emptyPanel.querySelector(".empty").textContent, "None", "empty session text");
  await h.cleanup();

  const duplicate = makeHarness({
    responder: baseResponder({
      raw: baseRaw({
        projects: ["example/app"],
        sessions: [mkSession("dup"), mkSession("dup", { no_telemetry_received: true })],
      }),
    }),
  });
  duplicate.create({ views: nowViews(duplicate) }).start();
  await duplicate.flush();
  const dupCards = Array.from(document.querySelectorAll("#sessions article.session"));
  eq(dupCards.map((card) => card.getAttribute("data-key")),
    ["session:dup", "session:dup:2"], "flagged duplicate comes first with unique suffix");
  const second = dupCards[1];
  second.querySelector("summary").click();
  second.querySelector("details").dispatchEvent(new Event("toggle"));
  await duplicate.flush();
  eq(duplicate.nowCtx.ui.get("session:dup:2", false), true, "second duplicate open state");
  eq(duplicate.nowCtx.ui.get("session:dup", false), false, "first duplicate stays closed");
  await duplicate.cleanup();
`)
	})
}

// TestRedesignNowOptionalFields covers the optional notify fields in the Now
// view: last query and wake on session cards, present, null and invalid, and
// shelved changes as one attention item.
func TestRedesignNowOptionalFields(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const baseSession = (name, extra) => ({ ...mkSession(name, {
    last_recorded: at(-60), last_received: at(-60),
  }), ...(extra || {}) });
  const sessions = [
    baseSession("missing"),
    baseSession("null-query", { last_queried_at: null }),
    baseSession("valid", { last_queried_at: at(-120), wake: "peers" }),
    baseSession("invalid", { last_queried_at: "not-a-time", wake: "bogus" }),
    baseSession("none-wake", { last_queried_at: at(-60), wake: "none" }),
    baseSession("ineffective-wake", { last_queried_at: at(-60), wake: "ineffective" }),
  ];
  const raw = baseRaw({
    projects: ["example/app"],
    sessions,
    shelved_changes: [{
      source: "notify", sequence: 4, failures: 2, last_error: "disk full",
      first_failed_at: at(-7200), last_failed_at: at(-3600),
    }],
  });
  const h = makeHarness({
    responder: baseResponder({ raw }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  eq(h.nowModel.sessions.map((session) => session.flagged), [false, false, false, false, false, false],
    "optional fields do not flag sessions");
  eq(document.querySelector("#sessions .panel-aside"), null, "no flagged aside from optional fields");

  const card = (name) => Array.from(document.querySelectorAll("#sessions article.session"))
    .find((entry) => entry.getAttribute("data-key") === "session:" + name);
  const metaText = (name) => {
    const meta = card(name).querySelector(".session-meta");
    return meta ? Array.from(meta.querySelectorAll(".detail-row")).map((row) =>
      row.querySelector("dt").textContent + ": " + row.querySelector("dd").textContent).join(" | ") : "";
  };

  eq(metaText("missing"), "Telemetry: 1m ago | Unread: 0", "missing optional fields omitted");
  eq(metaText("null-query"), "Telemetry: 1m ago | Last queried: Never | Unread: 0", "null last queried shows Never");
  eq(metaText("valid"), "Telemetry: 1m ago | Last queried: 2m ago | Wake: peers | Unread: 0",
    "valid optional fields shown");
  eq(metaText("invalid"), "Telemetry: 1m ago | Unread: 0", "invalid optional fields omitted");
  eq(metaText("none-wake"), "Telemetry: 1m ago | Last queried: 1m ago | Wake: none | Unread: 0",
    "wake none raw");
  eq(metaText("ineffective-wake"),
    "Telemetry: 1m ago | Last queried: 1m ago | Wake: ineffective | Unread: 0",
    "wake ineffective raw");

  const shelved = document.querySelector('.banner [data-key="attention:shelved"]');
  check(Boolean(shelved), "shelved changes become an attention chip");
  eq(shelved.textContent, "1 shelved notification change", "shelved attention label");
  eq(document.querySelector(".banner").querySelectorAll(".chip").length, 1,
    "only shelved attention chip rendered");
  check(!document.getElementById("content").textContent.includes("disk full"),
    "Now does not expand shelved change details");
  check(!document.getElementById("content").textContent.includes("sequence 4"),
    "Now does not list shelved change sequence");
  await h.cleanup();
`)
}

// TestRedesignNowMergeTrainSummary covers the Merge train summary on Now: one
// row per visible target, the last landing, the Details link and banner
// attention navigation to Work's Merge train panel.
func TestRedesignNowMergeTrainSummary(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("emulate summary viewport: %v", err)
	}
	evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const landingAt = (id, tag, seconds) => ({
    segment_id: id, tag, base: "b", head: "h", landed_at: at(seconds), duration_seconds: 60,
  });
  let webFleetFails = false;
  let webReportFails = false;
  const appFleet = () => fleetBody([
    fleetTarget("idle-1", 0, 0, { phase: "idle" }),
    fleetTarget("down", 0, 0, { phase: "failed", source: "configured", head: "down-head" }),
    fleetTarget("paused", 0, 0, { phase: "paused", paused: true }),
    fleetTarget("runner", 3, 1, { phase: "running", source: "configured", head: "runner-head" }),
  ]);
  const webFleet = () => fleetBody([
    fleetTarget("main", 0, 0, { phase: "running" }),
  ]);
  const appReport = reportBody([
    reportTarget("down", [
      landingAt(11, "v1", -7200),
      landingAt(12, "v2", -1800),
    ]),
    reportTarget("runner", [landingAt(21, "v3", -3600)]),
  ]);
  const webReport = reportBody([reportTarget("main", [])]);
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        return jsonResponse(200, baseRaw({ projects: ["example/app", "example/web"] }));
      }
      if (url.startsWith("/api/v1/observe/trains/")) return pendingResponse(call);
      if (url.startsWith("/api/v1/observe/trains?")) {
        const project = urlProject(url);
        if (project === "example/web" && webFleetFails) {
          return Promise.reject(new Error("down"));
        }
        return jsonResponse(200, project === "example/app" ? appFleet() : webFleet());
      }
      if (url.startsWith("/api/v1/observe/report?")) {
        if (urlProject(url) === "example/web" && webReportFails) {
          return Promise.reject(new Error("down"));
        }
        return jsonResponse(200, urlProject(url) === "example/app" ? appReport : webReport);
      }
      return jsonResponse(404, {});
    },
  });
  const workMod = await import("/redesign/views/work.js");
  const controller = h.create({
    views: [
      nowMod.nowView,
      workMod.workView,
      ...h.views.filter((view) => view.key !== "now" && view.key !== "work"),
    ],
  });
  controller.start();
  await h.flush();

  const panel = document.getElementById("trains");
  check(Boolean(panel), "trains summary panel exists");
  eq(panel.querySelector(".panel-head h2").textContent, "Merge train", "summary panel title");
  const detailsButton = panel.querySelector('[data-key="trains:open-work"]');
  check(Boolean(detailsButton), "summary Details control exists");
  eq(detailsButton ? detailsButton.textContent : "", "Details", "summary Details label");
  eq(panel.querySelectorAll("details").length, 0, "summary has no expansion controls");
  eq(panel.querySelectorAll(".train-queue").length, 0, "summary has no queue");
  eq(panel.querySelectorAll(".trains-report").length, 0, "summary has no recent landings");
  check(!panel.textContent.includes("Source:"), "summary omits Source");
  check(!panel.textContent.includes("Head:"), "summary omits Head");
  check(!panel.textContent.includes("Observed:"), "summary omits Observed");
  eq(h.trainCalls().length, 0, "Now summary requests no TrainView on load");

  const row = (project, target) =>
    panel.querySelector('.train-line[data-render-key="train-line:' + project + ':' + target + '"]');
  eq(Array.from(panel.querySelectorAll(".train-project")).map((node) => node.textContent),
    ["example/app", "example/web"], "summary project group order");
  eq(Array.from(panel.querySelectorAll(".train-line")).map((node) => node.getAttribute("data-render-key")), [
    "train-line:example/app:down",
    "train-line:example/app:paused",
    "train-line:example/app:runner",
    "train-line:example/web:main",
  ], "summary target rows for each project");
  const appGroup = panel.querySelector('.train-group[data-render-key="train-group:example/app"]');
  check(appGroup && appGroup.querySelector(".train-idle").textContent.includes("1 idle target"),
    "summary folds idle target into one line");
  eq(row("example/app", "idle-1"), null, "folded idle target has no row");

  const down = row("example/app", "down");
  eq(down ? down.querySelector(".train-name").textContent : null, "down", "failed target name");
  eq(down ? down.querySelector(".train-name").getAttribute("title") : null, "down", "target full name title");
  eq(down ? down.querySelector(".state").textContent : null, "Failed", "failed target status text");
  check(down && (down.querySelector(".state").getAttribute("data-tone") || "") !== "",
    "failed target status tone is set");
  check(down && down.textContent.includes("0 open, 0 failed"), "failed target queue counts");
  check(down && down.textContent.includes("Last landed: 30m ago"), "failed target latest landing time");
  const downTime = down ? down.querySelector("time") : null;
  check(Boolean(downTime), "last landed time element exists");
  eq(downTime ? downTime.textContent : null, "30m ago", "last landed relative time");
  eq(downTime ? downTime.getAttribute("title") : null, ui.absTime(Date.parse(at(-1800))),
    "last landed full local time in title");

  const paused = row("example/app", "paused");
  eq(paused ? paused.querySelector(".train-name").textContent : null, "paused", "paused target name");
  eq(paused ? paused.querySelector(".state").textContent : null, "Paused", "paused target status text");
  check(paused && (paused.querySelector(".state").getAttribute("data-tone") || "") !== "",
    "paused target status tone is set");
  check(paused && paused.textContent.includes("0 open, 0 failed"), "paused target queue counts");
  check(paused && paused.textContent.includes("Last landed: —"), "target without landing shows a dash");
  eq(paused ? paused.querySelector("time") : null, null, "target without landing has no time element");

  const runner = row("example/app", "runner");
  eq(runner ? runner.querySelector(".train-name").textContent : null, "runner", "running target name");
  eq(runner ? runner.querySelector(".state").textContent : null, "Running", "running target status text");
  check(runner && (runner.querySelector(".state").getAttribute("data-tone") || "") !== "",
    "running target status tone is set");
  check(runner && runner.textContent.includes("3 open, 1 failed"), "running target queue counts");
  check(runner && runner.textContent.includes("Last landed: 1h ago"), "running target landing time");

  const webMain = row("example/web", "main");
  eq(webMain ? webMain.querySelector(".train-name").textContent : null, "main", "second project target name");
  eq(webMain ? webMain.querySelector(".state").textContent : null, "Running", "second project target status");
  check(webMain && webMain.textContent.includes("Last landed: —"), "second project target without landing");

  webFleetFails = true;
  await controller.refreshNow();
  await h.flush();
  const webGroup = panel.querySelector('.train-group[data-render-key="train-group:example/web"]');
  check(Boolean(webGroup), "second project group stays after fleet failure");
  check(webGroup ? webGroup.textContent.includes("Train status unavailable: Request failed") : false,
    "second project fleet failure text");
  check(webGroup ? webGroup.textContent.includes("Stale data, last updated " + ui.absTime(h.fakeNow)) : false,
    "fleet failure marks the summary stale with the update time");
  const staleWebMain = panel.querySelector('.train-line[data-render-key="train-line:example/web:main"]');
  check(Boolean(staleWebMain) && staleWebMain.textContent.includes("Running") &&
    staleWebMain.textContent.includes("0 open, 0 failed") &&
    staleWebMain.textContent.includes("Last landed: —"),
    "fleet failure keeps the old summary row content");
  eq(document.getElementById("status").dataset.state, "ok", "fleet failure keeps the header ok");
  eq(document.getElementById("status").textContent, "Updated", "fleet failure keeps the header text");
  eq(h.trainCalls().length, 0, "fleet failure on Now requests no TrainView");

  webFleetFails = false;
  await controller.refreshNow();
  await h.flush();
  const recoveredGroup = panel.querySelector('.train-group[data-render-key="train-group:example/web"]');
  check(recoveredGroup && !recoveredGroup.textContent.includes("Train status unavailable"),
    "second project fleet error clears");
  check(recoveredGroup && !recoveredGroup.textContent.includes("Stale data"),
    "second project fleet recovery clears the stale note");

  webReportFails = true;
  await controller.refreshNow();
  await h.flush();
  const reportFailedGroup = panel.querySelector('.train-group[data-render-key="train-group:example/web"]');
  check(reportFailedGroup &&
    reportFailedGroup.textContent.includes("Recent landings unavailable: Request failed"),
    "second project report failure text");
  check(reportFailedGroup &&
    reportFailedGroup.textContent.includes("Stale data, last updated " + ui.absTime(h.fakeNow)),
    "report failure marks the summary stale with the update time");
  const reportFailedRow = panel.querySelector('.train-line[data-render-key="train-line:example/web:main"]');
  check(Boolean(reportFailedRow) && reportFailedRow.textContent.includes("Running") &&
    reportFailedRow.textContent.includes("0 open, 0 failed"),
    "report failure keeps the old summary row content");
  eq(document.getElementById("status").dataset.state, "ok", "report failure keeps the header ok");
  eq(document.getElementById("status").textContent, "Updated", "report failure keeps the header text");
  webReportFails = false;
  await controller.refreshNow();
  await h.flush();
  const reportRecoveredGroup = panel.querySelector('.train-group[data-render-key="train-group:example/web"]');
  check(reportRecoveredGroup &&
    !reportRecoveredGroup.textContent.includes("Recent landings unavailable") &&
    !reportRecoveredGroup.textContent.includes("Stale data"),
    "second project report recovery clears the error and stale note");

  check(Boolean(detailsButton), "summary Details control available for navigation");
  if (detailsButton) {
    const historyBefore = h.history.calls.length;
    detailsButton.click();
    await h.flush();
    eq(h.history.calls.length, historyBefore + 1, "Details adds one history entry");
    eq(h.history.calls.slice(-1)[0], "./?view=work", "Details writes the Work Board URL");
    eq(document.querySelector('[data-view="work"]').getAttribute("aria-current"), "page",
      "Details opens the Work view");
    check(Boolean(document.querySelector("#work .board")), "Details shows Work Board");
    const workTrains = document.getElementById("trains");
    eq(document.activeElement, workTrains, "Details focuses Work Merge train panel");
    eq(document.activeElement.id, "trains", "Details focus lands on #trains");
    check(Boolean(workTrains.querySelector(".trains-report")), "Work shows the full Merge train panel");

    const detailCall = h.trainCalls().slice(-1)[0];
    check(Boolean(detailCall && typeof detailCall.resolve === "function"),
      "Work Board requests busy target detail");
    eq(detailCall ? urlTarget(detailCall.url) : "", "runner", "busy target detail URL");
    if (detailCall && typeof detailCall.resolve === "function") {
      detailCall.resolve(jsonResponse(500, {
        type: "urn:devflow:internal", title: "Internal error", status: 500, detail: "detail failed",
      }));
      await h.flush();
      const workText = document.getElementById("trains").textContent;
      check(workText.includes("Train details unavailable"), "Work shows failed target detail");
      check(workText.includes("Stale data"), "Work panel becomes stale on target detail failure");
    }

    const trainCallsOnWork = h.trainCalls().length;
    document.querySelector('#views [data-focus-key="nav:now"]').click();
    await h.flush();
    eq(document.querySelector('[data-view="now"]').getAttribute("aria-current"), "page",
      "returning shows the Now view");
    const nowText = document.getElementById("trains").textContent;
    check(!nowText.includes("Stale data"), "target detail failure does not mark Now summary stale");
    check(!nowText.includes("Train details unavailable"), "Now summary omits target detail failure");
    eq(h.trainCalls().length, trainCallsOnWork, "returning to Now requests no TrainView");

    const chip = document.querySelector('[data-key="attention:train-down"]');
    check(Boolean(chip), "banner has a Merge train attention item");
    if (chip) {
      const chipHistoryBefore = h.history.calls.length;
      chip.click();
      await h.flush();
      eq(h.history.calls.length, chipHistoryBefore + 1, "banner attention adds one history entry");
      eq(h.history.calls.slice(-1)[0], "./?view=work", "banner attention writes the Work Board URL");
      eq(document.querySelector('[data-view="work"]').getAttribute("aria-current"), "page",
        "banner attention opens Work");
      check(Boolean(document.querySelector("#work .board")), "banner attention shows Work Board");
      eq(document.activeElement, document.getElementById("trains"),
        "banner attention focuses Work Merge train panel");
      eq(document.activeElement.id, "trains", "banner attention focus lands on #trains");
    }
  }
  await h.cleanup();

  const manyProjects = ["p/a", "p/b", "p/c", "p/d"];
  let fleetPhase = "running";
  let fleetPaused = false;
  const h2 = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        return jsonResponse(200, baseRaw({ projects: manyProjects }));
      }
      if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
      if (url.startsWith("/api/v1/observe/trains?")) {
        return jsonResponse(200, fleetBody([
          fleetTarget("main", 0, 0, { phase: fleetPhase, paused: fleetPaused }),
        ]));
      }
      if (url.startsWith("/api/v1/observe/report?")) {
        return jsonResponse(200, reportBody([reportTarget("main", [])]));
      }
      return jsonResponse(404, {});
    },
  });
  const controller2 = h2.create({
    views: [
      nowMod.nowView,
      workMod.workView,
      ...h2.views.filter((view) => view.key !== "now" && view.key !== "work"),
    ],
  });
  controller2.start();
  await h2.flush();
  const groupNames = () => Array.from(document.querySelectorAll("#content #trains .train-project"))
    .map((node) => node.textContent);
  eq(groupNames(), ["p/a", "p/b", "p/c"], "summary shows the first page of project groups");
  check(Boolean(document.querySelector('#content [data-focus-key="pager:trains-summary"]')),
    "summary pager control uses its own key");
  document.querySelector('#content [data-focus-key="pager:trains-summary"]').click();
  await h2.flush();
  eq(groupNames(), manyProjects, "summary pager shows the remaining project group");

  document.querySelector('#views [data-focus-key="nav:work"]').click();
  await h2.flush();
  eq(groupNames(), ["p/a", "p/b", "p/c"], "Work panel starts on its own first page");
  check(Boolean(document.querySelector('#content [data-focus-key="pager:trains"]')),
    "Work panel pager control uses the trains key");
  eq(document.querySelector('#content [data-focus-key="pager:trains-summary"]'), null,
    "Work panel has no summary pager control");
  document.querySelector('#content [data-focus-key="pager:trains"]').click();
  await h2.flush();
  eq(groupNames(), manyProjects, "Work panel pager shows the remaining project group");

  fleetPhase = "paused";
  fleetPaused = true;
  await controller2.refreshNow();
  await h2.flush();
  eq(groupNames(), manyProjects, "Work panel page survives a refresh that rebuilds it");
  check(document.querySelector("#content #trains").textContent.includes("Paused"),
    "Work panel shows the refreshed target status");
  document.querySelector('#views [data-focus-key="nav:now"]').click();
  await h2.flush();
  eq(groupNames(), manyProjects, "summary page survives Work paging and shows the refreshed data");
  check(document.querySelector("#content #trains").textContent.includes("Paused"),
    "summary shows the refreshed target status");
  eq(document.querySelector('#content [data-focus-key="pager:trains-summary"]'), null,
    "summary keeps its own expanded page without a pager control");
  await h2.cleanup();
`)
}

// TestRedesignWorkMergeTrain covers the Merge train panel in the Board layout
// of Work: busy queues, detail loading, idle folding, group ordering, recent
// landings and observe errors.
func TestRedesignWorkMergeTrain(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("a target whose detail fails is asked for once when opened", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const fleet = fleetBody([
    fleetTarget("main", 0, 0, { phase: "idle" }),
    fleetTarget("release", 0, 0, { phase: "idle" }),
  ]);
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, baseRaw({ projects: ["example/app"] }));
      if (url.startsWith("/api/v1/observe/trains/")) {
        return jsonResponse(500, { type: "urn:devflow:internal", title: "Internal error", status: 500, detail: "detail failed" });
      }
      if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleet);
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const releaseCalls = () => h.trainCalls().filter((call) => urlTarget(call.url) === "release").length;
  eq(releaseCalls(), 0, "an idle target is not asked for before it is opened");
  const details = document.querySelector("#trains article.train[data-target='release'] details");
  check(Boolean(details), "release target row");
  const toggled = new Promise((resolve) => details.addEventListener("toggle", resolve, { once: true }));
  details.open = true;
  await toggled;
  await h.flush();
  // Toggle events of details elements run in order, so once a probe's toggle
  // has fired, every toggle queued before it has run too.
  for (let round = 0; round < 3; round += 1) {
    const probe = document.createElement("details");
    const fired = new Promise((resolve) => probe.addEventListener("toggle", resolve, { once: true }));
    probe.open = true;
    await fired;
    await h.flush();
  }
  eq(releaseCalls(), 1, "a failed detail is asked for once");
  const live = document.querySelector("#trains article.train[data-target='release']");
  check(live.querySelector("details").open, "the target stays open");
  check(live.textContent.includes("Train details unavailable"), "the failure is shown");
  await h.cleanup();
`)
	})

	t.Run("busy queue direct display and detail expansion", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const longDetail = "x".repeat(120);
  const mainSegments = [
    { id: 1, position: 1, kind: "fix", state: "failed", phase: "", tag: "",
      requested_by: "engineer-f", accepted_at: at(-120), age_seconds: 120,
      blocker: { reason: "", detail: null }, failure: { job: "test", log: "boom" } },
    { id: 2, position: 2, kind: "fix", state: "", phase: "checking", tag: "f2",
      requested_by: "", accepted_at: at(-30), age_seconds: 30,
      blocker: { reason: "conflict", detail: null }, failure: "boom" },
    { id: 10, position: 3, kind: "fix", state: "checking", phase: "waiting", tag: "#41",
      requested_by: "eng10", accepted_at: at(-90), age_seconds: 90, check_pr: 101,
      blocker: { reason: "", detail: { files: ["a.go", "b.go"] } }, failure: null },
    { id: 11, position: 4, kind: "docs", state: "", phase: "", tag: "",
      requested_by: "", accepted_at: at(0), age_seconds: 0,
      blocker: { reason: "", detail: longDetail }, failure: null },
    { id: 12, position: 5, kind: "fix", state: "passed", phase: "ready", tag: "t12",
      requested_by: "eng12", accepted_at: at(-1800), age_seconds: 1800,
      blocker: { reason: "", detail: null }, failure: null },
  ];
  for (let i = 13; i <= 22; i += 1) {
    mainSegments.push({
      id: i, position: i, kind: "fix", state: "accepted", phase: "queued", tag: "t" + i,
      requested_by: "eng" + i, accepted_at: at(-60), age_seconds: 60,
      blocker: { reason: "", detail: null }, failure: null,
    });
  }
  const mainDetail = {
    ...trainBody("main", mainSegments),
    head: "head-main", next_base: "next-main", phase: "running",
    observed_at: at(-30), paused: null, breakage: null, resources: [],
  };
  const quietDetail = {
    ...trainBody("quiet", [
      { id: 7, position: 2, kind: "fix", branch: "b", base: "ba", head: "h",
        state: "checking", phase: "waiting", tag: "#52", requested_by: "engineer-2",
        accepted_at: at(-200), age_seconds: 90, check_pr: 107,
        blocker: { reason: "conflict", detail: { files: ["a.go"] } }, failure: null },
      { id: 8, position: 3, kind: "docs", branch: "b", base: "ba", head: "h",
        state: "passed", phase: "", tag: "", requested_by: "",
        accepted_at: at(-3600), age_seconds: 3600,
        blocker: { reason: "", detail: null }, failure: { job: "lint" } },
      { id: 9, position: 4, kind: "fix", branch: "b", base: "ba", head: "h",
        state: "orbiting", phase: "drifting", tag: "v9", requested_by: "engineer-9",
        accepted_at: at(-30), age_seconds: 30,
        blocker: { reason: "", detail: null }, failure: null },
    ]),
    head: "hq", next_base: "bq", phase: "paused", observed_at: at(-45),
    paused: { since: at(-300), reason: "GitHub incident" },
    breakage: { since: at(-600), last_passed: "abc123", failing: { check: "unit", attempts: 2 } },
    resources: [
      { pool: "hosted", kind: "github", online: 1, busy: 0, pending: 0,
        max_concurrent_jobs: null, in_progress: 0, available: 2 },
      { pool: "", kind: "", online: 0, busy: 0, pending: 0,
        max_concurrent_jobs: 4, in_progress: 0, available: null },
    ],
  };
  const emptyDetail = {
    ...trainBody("empty", []),
    head: "he", next_base: "be", phase: "idle", observed_at: at(-90),
    paused: null, breakage: null, resources: [],
  };
  const fleet = fleetBody([
    fleetTarget("main", 15, 2, {
      source: "configured", head: "abcdef1234567890", observed_at: at(-30),
    }),
    fleetTarget("quiet", 0, 0, {
      phase: "running", source: "", head: "head-quiet", observed_at: at(-45),
    }),
    fleetTarget("empty", 0, 0, {
      phase: "idle", source: "cfg", head: "head-empty", observed_at: at(-90),
    }),
  ]);
  let quietPending = true;
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        return jsonResponse(200, baseRaw({ projects: ["example/app"] }));
      }
      if (url.startsWith("/api/v1/observe/trains/")) {
        const target = urlTarget(url);
        if (target === "main") return jsonResponse(200, mainDetail);
        if (target === "quiet" && quietPending) return pendingResponse(call);
        if (target === "quiet") return jsonResponse(200, quietDetail);
        if (target === "empty") return jsonResponse(200, emptyDetail);
        return jsonResponse(404, {});
      }
      if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleet);
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("trains");
  check(Boolean(panel), "trains panel exists");
  eq(panel.querySelector(".train-project"), null, "single project hides project heading");

  const articles = Array.from(panel.querySelectorAll("article.train"));
  eq(articles.map((article) => article.getAttribute("data-key")),
    ["train:example/app:main", "train:example/app:quiet", "train:example/app:empty"],
    "target row order and keys");

  const [main, quiet, emptyTarget] = articles;
  eq(main.querySelector(".train-name").textContent, "main", "main target name");
  eq(main.querySelector(".state").textContent, "Running", "main status text");
  check(main.querySelector(".train-head .muted").textContent.includes("15 open, 2 failed"),
    "main queue counts");
  const mainMeta = main.querySelector(".train-meta");
  check(mainMeta.textContent.includes("Source: configured"), "main source shown");
  check(mainMeta.textContent.includes("Head: abcdef1"), "main head short text");
  check(mainMeta.querySelector(".mono").getAttribute("title") === "abcdef1234567890",
    "main head full title");
  check(mainMeta.textContent.includes("Observed: 30s ago"), "main observed");

  eq(quiet.querySelector(".state").textContent, "Running", "quiet fleet status");
  check(!quiet.querySelector(".train-meta").textContent.includes("Source"), "empty source omitted");
  eq(emptyTarget.querySelector(".state").textContent, "Idle", "empty target idle status");

  eq(h.trainCalls().length, 1, "only busy target detail requested initially");
  eq(urlTarget(h.trainCalls()[0].url), "main", "busy target detail URL");
  check(h.trainCalls()[0].url.includes("project=example%2Fapp"), "detail request project query");
  check(h.fleetCalls().length === 1 && h.reportCalls().length === 1, "fleet and report requested once");

  check(!main.querySelector("details").open, "busy queue shows while target is collapsed");
  const mainQueue = main.querySelector("ol.segments.train-queue");
  check(Boolean(mainQueue), "main direct queue exists");
  const rows = Array.from(mainQueue.querySelectorAll("li.segment"));
  eq(rows.length, 5, "failed segments plus three queued head shown directly");
  eq(rows.map((row) => row.querySelector(".segment-main > :first-child").textContent),
    ["segment 1", "f2", "#41", "segment 11", "t12"], "direct queue labels");
  const rowLinks = (row) => Array.from(row.querySelectorAll(".segment-main a")).map((link) =>
    [link.textContent, link.getAttribute("href"), link.getAttribute("target"), link.getAttribute("rel")]);
  eq(rows.map(rowLinks), [[], [], [
    ["#41", "https://github.com/example/app/issues/41", "_blank", "noopener"],
    ["PR #101", "https://github.com/example/app/pull/101", "_blank", "noopener"],
  ], [], []], "a #N tag links to its issue and a check pull request follows it");
  eq(rows.map((row) => row.querySelector(".segment-main .tag").textContent),
    ["failed", "checking", "checking", "queued", "passed"], "direct queue state labels");
  eq(rows.map((row) => row.querySelector(".segment-main .nowrap").textContent),
    ["2m", "30s", "1m", "0s", "30m"], "direct queue ages");
  eq(rows.map((row) => row.querySelectorAll(".segment-main .muted")[1].textContent),
    ["engineer-f", "", "eng10", "", "eng12"], "direct queue requested by");
  eq(rows[0].querySelector('.segment-note[data-tone="critical"]').textContent,
    "Failure: Failed", "unknown failure shape falls back to Failed");
  eq(rows[1].querySelector('.segment-note[data-tone="critical"]').textContent, "Failure: boom",
    "string failure raw");
  const jsonBlocker = rows[2].querySelector(".segment-note.muted");
  eq(jsonBlocker.textContent, "Unknown", "object blocker detail falls back to Unknown");
  eq(jsonBlocker.getAttribute("title"), "Unknown", "object blocker full title falls back to Unknown");
  const longBlocker = rows[3].querySelector(".segment-note.muted");
  eq(longBlocker.textContent.length, 90, "long blocker detail truncated");
  check(longBlocker.textContent.endsWith("…"), "truncated blocker ellipsis");
  eq(longBlocker.getAttribute("title"), longDetail, "long blocker full title");
  eq(rows[4].querySelector(".segment-note"), null, "no blocker or failure note when absent");
  eq(mainQueue.querySelectorAll('li.segment .tag[data-tone="critical"]').length, 2, "failed segments first");
  const segmentPager = mainQueue.querySelector('[data-render-key="pager:segments:example/app:main"]');
  check(Boolean(segmentPager), "segment queue pager exists");
  if (segmentPager) {
    segmentPager.querySelector(".pager-more").click();
    eq(mainQueue.querySelectorAll("li.segment").length, 15, "segment queue next page to total");
    eq(mainQueue.querySelector(".pager-more"), null, "segment queue pager finished");
  }

  const quietDetails = quiet.querySelector("details");
  const quietSummary = quietDetails.querySelector("summary");
  quietSummary.click();
  quietDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  const quietCalls = h.trainCalls().filter((call) => urlTarget(call.url) === "quiet");
  eq(quietCalls.length, 1, "non-busy target requests detail on expand");
  check(quietCalls[0].url.includes("project=example%2Fapp"), "expanded detail project query");
  check(quietDetails.open, "quiet target opens");
  check(quietDetails.querySelector(".train-detail").textContent.includes("Loading train details..."),
    "expanded target shows loading text");
  quietSummary.click();
  quietDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  quietSummary.click();
  quietDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  eq(h.trainCalls().filter((call) => urlTarget(call.url) === "quiet").length, 1,
    "reopening while loading does not duplicate request");

  quietPending = false;
  quietCalls[0].resolve(jsonResponse(200, quietDetail));
  await h.flush();
  const quietBody = quietDetails.querySelector(".train-detail");
  check(Boolean(quietBody), "quiet detail body exists");
  eq(quietBody.querySelector(".train-detail-meta .state").textContent, "Paused", "detail status paused wins");
  const fieldRows = (list) => list === null ? null :
    Array.from(list.querySelectorAll(":scope > .detail-row")).map((row) =>
      [row.querySelector("dt").textContent, row.querySelector("dd").textContent]);
  eq(fieldRows(quietBody.querySelector(".train-detail-meta")), [
    ["Status", "Paused"],
    ["Head", "hq"],
    ["Next base", "bq"],
    ["Observed", ui.absTime(Date.parse(at(-45)))],
  ], "detail status, head, next base and observed fields");
  eq(fieldRows(quietBody.querySelector(".train-detail-paused")), [
    ["Paused since", ui.absTime(Date.parse(at(-300)))],
    ["Reason", "GitHub incident"],
  ], "detail paused fields");
  eq(fieldRows(quietBody.querySelector(".train-detail-breakage")), [
    ["Breakage since", ui.absTime(Date.parse(at(-600)))],
    ["Last passed", "abc123"],
    ["Failing", "Unknown"],
  ], "detail breakage fields");
  eq(Array.from(quietBody.querySelectorAll(".train-detail-heading")).map((node) => node.textContent),
    ["Queued segments", "Resources"], "detail headings");
  const quietSegments = Array.from(quietBody.querySelectorAll(".train-segments .train-segment"));
  eq(quietSegments.length, 3, "detail segment count");
  eq(fieldRows(quietSegments[0].querySelector(".train-segment-meta")), [
    ["Position", "2"], ["Segment ID", "7"], ["Kind", "fix"], ["State", "checking"],
    ["Phase", "waiting"], ["Tag", "#52"], ["PR", "#107"], ["Requested by", "engineer-2"], ["Age", "1m"],
  ], "detail segment fields");
  eq(Array.from(quietSegments[0].querySelectorAll(".train-segment-meta a")).map((link) =>
    [link.textContent, link.getAttribute("href"), link.getAttribute("target"), link.getAttribute("rel")]), [
    ["#52", "https://github.com/example/app/issues/52", "_blank", "noopener"],
    ["#107", "https://github.com/example/app/pull/107", "_blank", "noopener"],
  ], "detail segment #N tag links to its issue and PR links to the check pull request");
  eq(quietSegments[0].querySelector(".train-segment-blocker").textContent,
    "Blocker reason: conflict; Detail: Unknown", "detail segment blocker");
  eq(fieldRows(quietSegments[1].querySelector(".train-segment-meta")), [
    ["Position", "3"], ["Segment ID", "8"], ["Kind", "docs"], ["State", "passed"],
    ["Phase", "—"], ["Tag", "—"], ["PR", "—"], ["Requested by", "—"], ["Age", "1h"],
  ], "detail segment empty values");
  eq(quietSegments[1].querySelector(".train-segment-blocker"), null, "detail blocker omitted");
  eq(quietSegments[1].querySelector(".train-segment-failure").textContent,
    "Failed", "detail segment unknown failure shape");
  eq(fieldRows(quietSegments[2].querySelector(".train-segment-meta")), [
    ["Position", "4"], ["Segment ID", "9"], ["Kind", "fix"], ["State", "orbiting"],
    ["Phase", "drifting"], ["Tag", "v9"], ["PR", "—"], ["Requested by", "engineer-9"], ["Age", "30s"],
  ], "detail segment state and phase the page does not know stay as sent");
  const quietResources = Array.from(quietBody.querySelectorAll(".train-resources .train-resource"));
  eq(quietResources.map((node) => fieldRows(node.querySelector("dl.details"))), [
    [["Pool", "hosted"], ["Kind", "github"], ["Online", "1"], ["Busy", "0"], ["Pending", "0"],
      ["In progress", "0"], ["Max concurrent jobs", "unlimited"], ["Available", "2"]],
    [["Pool", "—"], ["Kind", "—"], ["Online", "0"], ["Busy", "0"], ["Pending", "0"],
      ["In progress", "0"], ["Max concurrent jobs", "4"], ["Available", "—"]],
  ], "detail resources");

  const emptyDetails = emptyTarget.querySelector("details");
  emptyDetails.querySelector("summary").click();
  emptyDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  eq(h.trainCalls().filter((call) => urlTarget(call.url) === "empty").length, 1,
    "idle target requests detail once when expanded");
  await h.flush();
  const emptyBody = emptyDetails.querySelector(".train-detail");
  eq(emptyBody.querySelector(".train-detail-meta .state").textContent, "Idle", "empty detail status");
  check(emptyBody.textContent.includes("No queued segments."), "empty detail segments state");
  check(emptyBody.textContent.includes("No resource status."), "empty detail resources state");
  const reportDisclosure = panel.querySelector('details[data-state-key="trains:recent-landings"]');
  reportDisclosure.querySelector("summary").click();
  reportDisclosure.dispatchEvent(new Event("toggle"));
  await h.flush();
  eq(panel.querySelector(".trains-report .empty").textContent, "No recent landings.",
    "recent landings empty state");
  await h.cleanup();
`)
	})

	t.Run("a structured failure shows checks tests and counts instead of JSON", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const diffFiles = Array.from({ length: 40 }, (_, index) => "pkg/file-" + index + ".go");
  const failure = {
    checks: [
      { check: "unit", app_id: 1, source: "check_run", run_id: 9, job: "unit",
        tests: ["TestAlpha", "TestBeta"], conclusion: "failure", state: null,
        log_url: "https://example.test/logs/unit", target_url: null },
      { check: "lint", app_id: 0, source: "commit_status", run_id: null, job: null,
        tests: [], conclusion: null, state: "failure",
        log_url: null, target_url: "https://example.test/status/lint" },
    ],
    diff_files: diffFiles,
    diff_file_count: 42,
    attempts: 3,
  };
  const segments = [
    { id: 1, position: 1, kind: "fix", state: "failed", phase: "failed", tag: "",
      requested_by: "engineer", accepted_at: at(-60), age_seconds: 60,
      blocker: { reason: "", detail: null }, failure },
  ];
  const detail = {
    ...trainBody("main", segments),
    head: "head-main", next_base: "next-main", phase: "running",
    observed_at: at(-30), paused: null, breakage: null, resources: [],
  };
  const fleet = fleetBody([
    fleetTarget("main", 1, 1, { source: "configured", head: "head-main", observed_at: at(-30) }),
  ]);
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, baseRaw({ projects: ["example/app"] }));
      if (url.startsWith("/api/v1/observe/trains/main")) return jsonResponse(200, detail);
      if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleet);
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("trains");
  check(!panel.textContent.includes('{"') && !panel.textContent.includes("diff_files")
    && !panel.textContent.includes("diff_file_count"), "no failure JSON fragments in the page");
  const main = panel.querySelector("article.train[data-target='main']");
  const queueRow = main.querySelector("ol.segments.train-queue li.segment");
  const failureNote = queueRow.querySelector(".segment-note[data-tone='critical']");
  eq(failureNote.textContent,
    "Failure: unit, lint · TestAlpha and 1 more · Attempt 3", "queue failure summary");
  eq(failureNote.getAttribute("title"),
    "unit, lint · TestAlpha and 1 more · Attempt 3", "queue failure full summary title");

  const details = main.querySelector("details");
  details.querySelector("summary").click();
  details.dispatchEvent(new Event("toggle"));
  await h.flush();
  const detailSegment = details.querySelector(".train-detail .train-segments .train-segment");
  check(Boolean(detailSegment), "segment detail exists");
  const failureTable = detailSegment === null ? null : detailSegment.querySelector("dl.train-segment-failure");
  check(Boolean(failureTable), "structured failure renders as a field table");
  const rows = failureTable === null ? [] : Array.from(failureTable.querySelectorAll(":scope > .detail-row"));
  eq(rows.map((row) => row.querySelector("dt").textContent),
    ["Failed checks", "Attempts", "Changed files"], "failure field labels");
  eq(rows.length === 3 ? [rows[1].querySelector("dd").textContent, rows[2].querySelector("dd").textContent] : null,
    ["3", "42"], "attempts and changed file count");
  const checkItems = rows.length > 0 ? Array.from(rows[0].querySelectorAll(":scope > dd > ul > li")) : [];
  eq(checkItems.length, 2, "one failed check item per check");
  const linkAttrs = (item) => {
    const link = item === undefined ? null : item.querySelector("a");
    return link === null ? null : [link.textContent, link.getAttribute("href"), link.getAttribute("target"), link.getAttribute("rel")];
  };
  eq(linkAttrs(checkItems[0]),
    ["unit", "https://example.test/logs/unit", "_blank", "noopener"], "check name links to the job log");
  eq(checkItems.length > 0 ? Array.from(checkItems[0].querySelectorAll("ul > li")).map((item) => item.textContent) : null,
    ["TestAlpha", "TestBeta"], "failed tests listed under their check");
  eq(linkAttrs(checkItems[1]),
    ["lint", "https://example.test/status/lint", "_blank", "noopener"], "check name falls back to the status link");
  eq(checkItems.length > 1 ? checkItems[1].querySelector("ul") : null, null, "check without tests has no test list");

  check(!panel.textContent.includes("pkg/file-39.go"), "changed file names are not listed");
  await h.cleanup();
`)
	})

	t.Run("object blocker details and breakage failing arrays show text instead of JSON", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const segments = [
    { id: 1, position: 1, kind: "fix", state: "checking", phase: "blocked", tag: "t1",
      requested_by: "engineer", accepted_at: at(-60), age_seconds: 60,
      blocker: { reason: "resources", detail: { pool: "linux", demand: 2, available: 1 } },
      failure: null },
  ];
  const detail = {
    ...trainBody("main", segments),
    head: "head-main", next_base: "next-main", phase: "broken",
    observed_at: at(-30), paused: null,
    breakage: { since: at(-600), last_passed: "abc123", failing: [
      { check: "unit", tests: ["TestAlpha", "TestBeta"] },
      { check: "lint", tests: [] },
    ] },
    resources: [],
  };
  const fleet = fleetBody([
    fleetTarget("main", 1, 0, { phase: "broken", source: "configured", head: "head-main", observed_at: at(-30) }),
  ]);
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, baseRaw({ projects: ["example/app"] }));
      if (url.startsWith("/api/v1/observe/trains/main")) return jsonResponse(200, detail);
      if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleet);
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("trains");
  const jsonFragments = () => ['{"', '["', '"pool"', '"check"', '"tests"'].filter(
    (fragment) => panel.textContent.includes(fragment));
  eq(jsonFragments(), [], "no JSON fragments in the page");

  const main = panel.querySelector("article.train[data-target='main']");
  const rows = Array.from(main.querySelectorAll("ol.segments.train-queue li.segment"));
  eq(rows.length, 1, "queue rows");
  const blockerNote = rows[0].querySelector(".segment-note.muted");
  eq(blockerNote === null ? null : [blockerNote.textContent, blockerNote.getAttribute("title")],
    ["Unknown", "Unknown"], "object blocker detail falls back to Unknown");

  const details = main.querySelector("details");
  details.querySelector("summary").click();
  details.dispatchEvent(new Event("toggle"));
  await h.flush();
  const breakageRows = Array.from(details.querySelectorAll(".train-detail-breakage > .detail-row"));
  eq(breakageRows.map((row) => [row.querySelector("dt").textContent, row.querySelector("dd").textContent])[2],
    ["Failing", "unit, lint · TestAlpha and 1 more"], "breakage failing checks shown by content");
  eq(details.querySelector(".train-segment-blocker").textContent,
    "Blocker reason: resources; Detail: Unknown", "detail blocker object detail falls back to Unknown");
  eq(jsonFragments(), [], "no JSON fragments after expanding details");
  await h.cleanup();
`)
	})

	t.Run("predecessor blockers name the segment they wait for", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const segment = (id, position, extra) => ({
    id, position, kind: "fix", state: "passed", phase: "waiting", tag: "t" + id,
    requested_by: "", accepted_at: "2026-12-20T11:59:00Z", age_seconds: 60,
    blocker: { reason: "", detail: null }, failure: null, ...extra,
  });
  const failed = (id, position, extra) => segment(id, position, {
    state: "failed", phase: "failed", blocker: { reason: "failure_pending", detail: null },
    failure: { job: "test" }, ...extra,
  });
  const waitsFor = (id) => ({ blocker: { reason: "predecessor_not_landed", detail: String(id) } });
  const details = {
    main: trainBody("main", [
      failed(30, 1, { tag: "#41" }),
      segment(31, 2, waitsFor(30)),
      failed(32, 3, { tag: "v32", check_pr: 107 }),
      segment(33, 4, waitsFor(32)),
      failed(34, 5, { tag: "" }),
      segment(35, 6, waitsFor(34)),
    ]),
    release: trainBody("release", [
      segment(50, 1, waitsFor(99)),
      segment(51, 2, { state: "accepted", phase: "queued",
        blocker: { reason: "resources", detail: "no runner online" } }),
    ]),
  };
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, baseRaw({ projects: ["example/app"] }));
      if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, details[urlTarget(url)]);
      if (url.startsWith("/api/v1/observe/trains?")) {
        return jsonResponse(200, fleetBody([fleetTarget("main", 6, 3), fleetTarget("release", 2, 0)]));
      }
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const article = (target) => document.querySelector("#trains article.train[data-target='" + target + "']");
  const note = (row) => {
    const node = row.querySelector(".segment-note.muted");
    const link = node.querySelector("a");
    return [node.textContent, node.getAttribute("title"), link ? link.getAttribute("href") : ""];
  };
  const mainRows = Array.from(article("main").querySelectorAll("li.segment"));
  eq(mainRows.slice(3).map(note), [
    ["Waiting for #41 to land", "Waiting for example/app#41 to land", "https://github.com/example/app/issues/41"],
    ["Waiting for PR #107 to land", "Waiting for PR example/app#107 to land", "https://github.com/example/app/pull/107"],
    ["Waiting for segment 34 to land", "Waiting for segment 34 to land", ""],
  ], "a predecessor is named by its issue, else its check pull request, else its segment number");
  i18n.setLocale("zh");
  await h.flush();
  eq(Array.from(article("release").querySelectorAll("li.segment")).map(note), [
    ["等合并段 99 落地", "等合并段 99 落地", ""],
    ["no runner online", "no runner online", ""],
  ], "a predecessor missing from the view is written as one segment phrase and other reasons stay as sent");
  i18n.setLocale("en");
  await h.flush();
  const mainDetails = article("main").querySelector("details");
  mainDetails.querySelector("summary").click();
  mainDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  const blocker = (row) => {
    const node = row.querySelector(".train-segment-blocker");
    const link = node.querySelector("a");
    return [node.textContent, link ? link.getAttribute("href") : ""];
  };
  const detailRows = Array.from(article("main").querySelectorAll(".train-detail .train-segment"));
  eq([detailRows[1], detailRows[3], detailRows[5]].map(blocker), [
    ["Blocker reason: predecessor_not_landed; Detail: Waiting for #41 to land", "https://github.com/example/app/issues/41"],
    ["Blocker reason: predecessor_not_landed; Detail: Waiting for PR #107 to land", "https://github.com/example/app/pull/107"],
    ["Blocker reason: predecessor_not_landed; Detail: Waiting for segment 34 to land", ""],
  ], "the detail blocker line names the predecessor with the same phrase");
  await h.cleanup();
`)
	})

	t.Run("single-project context keeps cross-project dependency chips", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const webDep = {
    kind: "dependency",
    text: "waiting for Unit 100",
    item: { project: "example/web", id: 100, kind: "unit", title: "Web blocker",
      issue: "example/web#100", status: "In progress" },
  };
  const appDep = {
    kind: "dependency",
    text: "waiting for Unit 9",
    item: { project: "example/app", id: 9, kind: "unit", title: "App blocker",
      issue: "example/app#9", status: "In progress" },
  };
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    active: { tasks: [], units: [
      mkUnit("example/app", 9, "In progress"),
      mkUnit("example/app", 10, "Dispatched", { blocked: [appDep] }),
      mkUnit("example/app", 11, "Dispatched", { blocked: [webDep] }),
    ] },
  });
  const h = makeHarness({ search: "?project=example%2Fapp", responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  eq(h.workModel.ctx.single, true, "selected project is single context");
  eq(h.workModel.project, "example/app", "selected project kept");
  const cardOf = (id) => document.querySelector('#work .card[data-unit="example/app:' + id + '"]');
  eq(cardOf(10).querySelector(".waits-for .dep a.ref").textContent, "#9",
    "same-project dependency uses compact label");
  eq(cardOf(11).querySelector(".waits-for .dep a.ref").textContent, "web#100",
    "cross-project dependency keeps repository");
  await h.cleanup();
`)
	})

	t.Run("idle folding group order paging and target status priority", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const fleetByProject = {};
  const longIdle = "idle-target-with-a-very-long-name-that-must-be-truncated-in-the-idle-line";
  fleetByProject["example/app"] = fleetBody([
    fleetTarget("idle-1", 0, 0, { phase: "idle" }),
    fleetTarget(longIdle, 0, 0, { phase: "idle" }),
    fleetTarget("run", 0, 0, { phase: "running" }),
    fleetTarget("both", 0, 0, { phase: "broken", broken: true, paused: true }),
    fleetTarget("broken", 0, 0, { phase: "broken" }),
  ]);
  fleetByProject["example/web"] = fleetBody([
    fleetTarget("main", 0, 0, { phase: "idle" }),
  ]);
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        return jsonResponse(200, baseRaw({ projects: ["example/app", "example/web"] }));
      }
      if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
      if (url.startsWith("/api/v1/observe/trains?")) {
        return jsonResponse(200, fleetByProject[urlProject(url)] || fleetBody([]));
      }
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const panel = document.getElementById("trains");
  eq(Array.from(panel.querySelectorAll(".train-project")).map((node) => node.textContent),
    ["example/app", "example/web"], "two project groups on the first page");
  const appGroup = panel.querySelector('.train-group[data-render-key="train-group:example/app"]');
  const appTargets = Array.from(appGroup.querySelectorAll("article.train"));
  eq(appTargets.map((article) => article.getAttribute("data-target")),
    ["broken", "both", "run"], "targets sorted by severity and idle folded in multi view");
  eq(appTargets.map((article) => article.querySelector(".state").textContent),
    ["Broken", "Paused", "Running"], "paused status wins over broken");
  const idleLine = appGroup.querySelector(".train-idle");
  check(Boolean(idleLine), "idle targets folded into one line");
  eq(idleLine.getAttribute("title"), "idle-1, " + longIdle, "idle line full names in title");
  check(idleLine.textContent.startsWith("2 idle targets: "), "idle line count text");
  check(idleLine.textContent.endsWith("…"), "idle line names truncated");
  const webGroup = panel.querySelector('.train-group[data-render-key="train-group:example/web"]');
  eq(webGroup.querySelectorAll("article.train").length, 0, "multi idle target folded");
  check(webGroup.querySelector(".train-idle").textContent.startsWith("1 idle target"), "singular idle fold");
  await h.cleanup();

  const projectOrder = [
    "p/idle", "p/active", "p/warn", "p/critical", "p/fail-a", "p/fail-b",
  ];
  const fleet = (name) => {
    if (name === "p/idle") return fleetBody([fleetTarget("main", 0, 0, { phase: "idle" })]);
    if (name === "p/active") return fleetBody([fleetTarget("main", 0, 0, { phase: "running" })]);
    if (name === "p/warn") return fleetBody([fleetTarget("main", 0, 0, { phase: "paused", paused: true })]);
    if (name === "p/critical") return fleetBody([fleetTarget("main", 0, 0, { phase: "broken" })]);
    if (name === "p/fail-a") return fleetBody([fleetTarget("main", 0, 1, { phase: "running" })]);
    if (name === "p/fail-b") return fleetBody([fleetTarget("main", 0, 1, { phase: "idle" })]);
    return fleetBody([]);
  };
  const multi = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        return jsonResponse(200, baseRaw({ projects: projectOrder }));
      }
      if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
      if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleet(urlProject(url)));
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  multi.create({ views: nowViews(multi) }).start();
  await multi.flush();
  const multiPanel = document.getElementById("trains");
  const multiNames = () => Array.from(multiPanel.querySelectorAll(".train-project"))
    .map((node) => node.textContent);
  eq(multiNames(), ["p/fail-a", "p/fail-b", "p/critical"],
    "failed segment projects first then worst status, first page of three");
  multiPanel.querySelector('.pager-more[data-focus-key="pager:trains"]').click();
  await multi.flush();
  eq(multiNames(),
    ["p/fail-a", "p/fail-b", "p/critical", "p/warn", "p/active", "p/idle"],
    "group ordering after paging");
  await multi.cleanup();

  const single = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"] }),
      fleet: () => jsonResponse(200, fleetBody([
        fleetTarget("one", 0, 0, { phase: "idle" }),
        fleetTarget("two", 0, 0, { phase: "idle" }),
      ])),
      report: () => jsonResponse(200, reportBody([])),
    }),
  });
  single.create({ views: nowViews(single) }).start();
  await single.flush();
  const singlePanel = document.getElementById("trains");
  eq(Array.from(singlePanel.querySelectorAll("article.train")).map((node) => node.getAttribute("data-target")),
    ["one", "two"], "single project with at most three targets keeps idle rows");
  eq(singlePanel.querySelector(".train-idle"), null, "single project does not fold idle targets");
  await single.cleanup();
`)
	})

	t.Run("empty fleet state and same-name target isolation", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const empty = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"] }),
      fleet: () => jsonResponse(200, fleetBody([])),
      report: () => jsonResponse(200, reportBody([])),
    }),
  });
  empty.create({ views: nowViews(empty) }).start();
  await empty.flush();
  const emptyPanel = document.getElementById("trains");
  const emptyGroup = emptyPanel.querySelector(".train-group");
  check(Boolean(emptyGroup), "empty fleet keeps project group");
  eq(emptyGroup.querySelector(".empty").textContent, "No trains configured.", "empty fleet text");
  eq(emptyPanel.querySelectorAll("article.train").length, 0, "empty fleet has no target rows");
  const emptyReport = emptyPanel.querySelector('details[data-state-key="trains:recent-landings"]');
  emptyReport.querySelector("summary").click();
  emptyReport.dispatchEvent(new Event("toggle"));
  await empty.flush();
  eq(emptyPanel.querySelector(".trains-report .empty").textContent, "No recent landings.",
    "empty fleet still shows recent landings empty");
  await empty.cleanup();

  const requested = [];
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        return jsonResponse(200, baseRaw({ projects: ["example/app", "example/web"] }));
      }
      if (url.startsWith("/api/v1/observe/trains/")) {
        const project = urlProject(url);
        const targetName = urlTarget(url);
        requested.push(project + ":" + targetName);
        return jsonResponse(200, {
          ...trainBody(targetName),
          head: "head-" + project + "-" + targetName,
        });
      }
      if (url.startsWith("/api/v1/observe/trains?")) {
        return jsonResponse(200, fleetBody([
          fleetTarget("main", 0, 0, { phase: "running" }),
        ]));
      }
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const panel = document.getElementById("trains");
  const appNode = () => panel.querySelector('article.train[data-key="train:example/app:main"]');
  const webNode = () => panel.querySelector('article.train[data-key="train:example/web:main"]');
  check(Boolean(appNode() && webNode()), "same-name targets keyed separately by project");
  eq(appNode().querySelector("details").open, false, "app target starts closed");
  eq(webNode().querySelector("details").open, false, "web target starts closed");

  appNode().querySelector("summary").click();
  appNode().querySelector("details").dispatchEvent(new Event("toggle"));
  await h.flush();
  eq(requested.slice(), ["example/app:main"], "app expansion requests only app detail");
  eq(appNode().querySelector("details").open, true, "app expansion opens app target");
  eq(webNode().querySelector("details").open, false, "web target remains closed");
  check(appNode().querySelector(".train-detail").textContent.includes("head-example/app-main"),
    "app detail content isolated");
  check(!webNode().querySelector(".train-detail"), "web detail not built before expansion");

  webNode().querySelector("summary").click();
  webNode().querySelector("details").dispatchEvent(new Event("toggle"));
  await h.flush();
  eq(requested.slice(), ["example/app:main", "example/web:main"], "web expansion requests web detail");
  eq(webNode().querySelector("details").open, true, "web expansion opens web target");
  check(appNode().querySelector(".train-detail").textContent.includes("head-example/app-main"),
    "app detail content remains isolated");
  check(webNode().querySelector(".train-detail").textContent.includes("head-example/web-main"),
    "web detail content isolated");

  h.controller.refreshNow();
  await h.flush();
  eq(requested.slice(), ["example/app:main", "example/web:main", "example/app:main", "example/web:main"],
    "refresh re-requests both open same-name targets independently");
  eq(appNode().querySelector("details").open, true, "app target stays open after refresh");
  eq(webNode().querySelector("details").open, true, "web target stays open after refresh");
  await h.cleanup();
`)
	})

	t.Run("recent landings cross project ordering fields and totals", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const mkLanding = (id, tag, seconds, duration, checkPr) => ({
    segment_id: id, tag, base: "b", head: "h",
    landed_at: seconds === null ? "bad" : at(seconds), duration_seconds: duration,
    check_pr: checkPr,
  });
  const landingSegment = (row) => {
    const node = row.querySelector(".train-landing-segment");
    const link = node.querySelector("a");
    return link
      ? [node.textContent, link.getAttribute("href"), link.getAttribute("target"), link.getAttribute("rel")]
      : [node.textContent];
  };
  const openRecent = async (harness, panel) => {
    const report = panel.querySelector('details[data-state-key="trains:recent-landings"]');
    report.querySelector("summary").click();
    report.dispatchEvent(new Event("toggle"));
    await harness.flush();
  };
  const singleFleet = fleetBody([fleetTarget("main", 0, 0, { phase: "running" })]);
  const singleReport = reportBody([{
    ...reportTarget("main", [
      mkLanding(11, "v1.1", -60, 90, 101),
      mkLanding(12, "", -120, 30),
      mkLanding(13, "#41", -180, 3600),
      mkLanding(14, "t4", -240, 5),
      mkLanding(15, "t5", -300, 60),
      mkLanding(16, "t6", -360, 45),
      mkLanding(17, "t7", -420, 10),
    ]),
  }]);
  const single = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"] }),
      fleet: () => jsonResponse(200, singleFleet),
      report: () => jsonResponse(200, singleReport),
    }),
  });
  single.create({ views: nowViews(single) }).start();
  await single.flush();
  const singlePanel = document.getElementById("trains");
  await openRecent(single, singlePanel);
  const singleRows = Array.from(singlePanel.querySelectorAll(".landings .train-landing"));
  eq(singleRows.length, 5, "recent landings show five");
  eq(singlePanel.querySelector(".trains-report-heading").textContent,
    "Recent landings7 in the report window", "single project window total");
  eq(singleRows.map(landingSegment),
    [["PR #101", "https://github.com/example/app/pull/101", "_blank", "noopener"],
      ["segment 12"], ["segment 13"], ["segment 14"], ["segment 15"]],
    "single landings newest first, a checked landing linked to its pull request");
  const landingTag = (row) => {
    const node = row.querySelector(".train-landing-tag");
    const link = node.querySelector("a");
    return [node.textContent, link ? link.getAttribute("href") : ""];
  };
  eq(singleRows.map(landingTag), [
    ["v1.1", ""], ["—", ""], ["#41", "https://github.com/example/app/issues/41"], ["t4", ""], ["t5", ""],
  ], "landing tags, a #N tag linked to its issue");
  eq(singleRows.map((row) => row.querySelector(".train-landing-duration").textContent),
    ["1m", "30s", "1h", "5s", "1m"], "landing durations");
  eq(singleRows[0].querySelector(".landing-where").textContent, "main", "single landing target");
  eq(singleRows[0].querySelector(".train-landing-time").textContent, "1m ago",
    "landing landed time");
  await single.cleanup();

  const appReport = reportBody([{
    ...reportTarget("main", [
      mkLanding(21, "#7", -30, 60, 201),
      mkLanding(22, "", -200, 15),
      mkLanding(23, "app3", -500, 20),
      mkLanding(24, "app-invalid", null, 5),
    ]),
  }], [{ target: "main", cause: "boom" }, { target: "", cause: "x" }]);
  const webReport = reportBody([{
    ...reportTarget("main", [
      mkLanding(31, "#7", -10, 30, 301),
      mkLanding(32, "web2", -90, 40),
      mkLanding(33, "web3", -150, 50),
      mkLanding(34, "web4", -400, 60),
    ]),
  }]);
  const multi = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        return jsonResponse(200, baseRaw({ projects: ["example/app", "example/web"] }));
      }
      if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
      if (url.startsWith("/api/v1/observe/trains?")) {
        return jsonResponse(200, fleetBody([fleetTarget("main", 0, 0, { phase: "running" })]));
      }
      if (url.startsWith("/api/v1/observe/report?")) {
        return jsonResponse(200, urlProject(url) === "example/app" ? appReport : webReport);
      }
      return jsonResponse(404, {});
    },
  });
  multi.create({ views: nowViews(multi) }).start();
  await multi.flush();
  const multiPanel = document.getElementById("trains");
  await openRecent(multi, multiPanel);
  eq(multiPanel.querySelector(".trains-report-heading").textContent,
    "Recent landings8 in the report window", "cross project window total");
  const multiRows = Array.from(multiPanel.querySelectorAll(".landings .train-landing"));
  eq(multiRows.map(landingSegment),
    [["PR #301", "https://github.com/example/web/pull/301", "_blank", "noopener"],
      ["PR #201", "https://github.com/example/app/pull/201", "_blank", "noopener"],
      ["segment 32"], ["segment 33"], ["segment 22"]],
    "cross project landings newest first, each pull request linked in its own project");
  eq(multiRows.map((row) => row.querySelector(".landing-where").textContent),
    ["web · main", "app · main", "web · main", "web · main", "app · main"],
    "cross project landing project and target");
  eq(multiRows[0].querySelector(".landing-where").getAttribute("title"),
    "example/web main", "cross project landing full title");
  eq(multiRows.map(landingTag), [
    ["web#7", "https://github.com/example/web/issues/7"],
    ["app#7", "https://github.com/example/app/issues/7"],
    ["web2", ""], ["web3", ""], ["—", ""],
  ], "cross project tags, a #N tag linked to the issue of its own project");
  const appGroup = multiPanel.querySelector('.train-group[data-render-key="train-group:example/app"]');
  eq(Array.from(appGroup.querySelectorAll(".trains-report-error")).map((node) => node.textContent),
    ["main: recent landings unavailable", "unknown target: recent landings unavailable"],
    "report target errors");
  eq(multiPanel.querySelector(".trains-report-error") === appGroup.querySelector(".trains-report-error"),
    true, "report errors stay in their project group");
  await multi.cleanup();

  const invalid = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"] }),
      fleet: () => jsonResponse(200, fleetBody([fleetTarget("main", 0, 0, { phase: "running" })])),
      report: () => jsonResponse(200, reportBody([{
        ...reportTarget("main", [
          { segment_id: 41, tag: "ok", base: "b", head: "h", landed_at: at(-30), duration_seconds: 10 },
          { segment_id: 42, tag: "bad", base: "b", head: "h", landed_at: "not-a-time", duration_seconds: 10 },
        ]),
      }])),
    }),
  });
  invalid.create({ views: nowViews(invalid) }).start();
  await invalid.flush();
  await openRecent(invalid, document.getElementById("trains"));
  const invalidRows = Array.from(document.querySelectorAll("#trains .landings .train-landing"));
  eq(invalidRows.map((row) => row.querySelector(".train-landing-segment").textContent),
    ["segment 41", "segment 42"], "invalid landing still shown and sorted last");
  eq(invalidRows[1].querySelector(".train-landing-time").textContent, "—",
    "invalid landing landed dash");
  await invalid.cleanup();
`)
	})

	t.Run("observe failures stale recovery and unavailable", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const modes = { fleet: "ok", report: "ok", train: "ok" };
  let reportLanding = 51;
  const mainSegments = (tag) => [{
    id: 1, position: 1, kind: "fix", branch: "b", base: "ba", head: "h",
    state: "accepted", phase: "queued", tag, requested_by: "eng", accepted_at: "2026-12-20T11:59:00Z",
    age_seconds: 60, blocker: { reason: "", detail: null }, failure: null,
  }];
  const h = makeHarness();
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      if (modes.train === "pending") return pendingResponse(call);
      if (modes.train === "unavailable") return jsonResponse(404, {});
      if (modes.train === "schema") return jsonResponse(200, { schema: "bad" });
      return jsonResponse(200, trainBody(urlTarget(url), mainSegments("v1")));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      if (modes.fleet === "pending") return pendingResponse(call);
      if (modes.fleet === "error") return Promise.reject(new Error("down"));
      if (modes.fleet === "unavailable") return jsonResponse(404, {});
      if (modes.fleet === "schema") return jsonResponse(200, { schema: "bad" });
      return jsonResponse(200, fleetBody([
        fleetTarget("main", 1, 0, { phase: "running", source: "src", head: "h-main" }),
      ]));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      if (modes.report === "pending") return pendingResponse(call);
      if (modes.report === "error") return Promise.reject(new Error("down"));
      if (modes.report === "unavailable") return jsonResponse(404, {});
      if (modes.report === "schema") return jsonResponse(200, { schema: "bad" });
      return jsonResponse(200, reportBody([
        reportTarget("main", [landing(reportLanding)]),
      ]));
    }
    return jsonResponse(404, {});
  });
  const controller = h.create({ views: nowViews(h) });
  controller.start();
  await h.flush();
  const recentReport = document.querySelector('#trains details[data-state-key="trains:recent-landings"]');
  recentReport.querySelector("summary").click();
  recentReport.dispatchEvent(new Event("toggle"));
  await h.flush();
  const panelText = () => document.getElementById("trains").textContent;
  const statusState = () => document.getElementById("status").dataset.state;
  const statusText = () => document.getElementById("status").textContent;
  const timeTitle = () => document.getElementById("status-time").getAttribute("title");

  eq(statusState(), "ok", "initial header ok");
  eq(statusText(), "Updated", "initial header updated");
  const initialStatus = statusText();
  const initialTime = timeTitle();
  const bannerBefore = document.querySelector("#content .banner");
  const sessionsBefore = document.getElementById("sessions");
  check(panelText().includes("v1"), "initial queue segment rendered");
  check(panelText().includes("segment 51"), "initial landing rendered");
  check(!panelText().includes("Stale data"), "initial trains not stale");
  const mainDetails = document.querySelector('#trains article[data-key="train:example/app:main"] details');
  mainDetails.querySelector("summary").click();
  mainDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  check(mainDetails.open, "main target expanded before errors");
  check(mainDetails.textContent.includes("v1"), "expanded detail rendered initially");

  modes.fleet = "error";
  modes.report = "ok";
  reportLanding = 52;
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "fleet failure keeps header ok");
  eq(statusText(), initialStatus, "fleet failure keeps header text");
  eq(timeTitle(), initialTime, "fleet failure keeps header time title");
  check(document.querySelector("#content .banner") === bannerBefore, "fleet failure keeps banner node");
  check(document.getElementById("sessions") === sessionsBefore, "fleet failure keeps sessions node");
  check(panelText().includes("Train status unavailable: Request failed"), "fleet failure error");
  check(panelText().includes("Stale data, last updated " + ui.absTime(h.fakeNow)),
    "fleet failure stale label with update time");
  check(panelText().includes("v1"), "fleet failure keeps old queue");
  check(panelText().includes("segment 52"), "report update survives fleet failure");
  check(h.workModel.trains[0].stale === true, "fleet failure marks model stale");

  modes.fleet = "ok";
  modes.report = "error";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "report failure keeps header ok");
  check(panelText().includes("Recent landings unavailable: Request failed"), "report failure error");
  check(panelText().includes("Stale data, last updated"), "report failure keeps stale label");
  check(panelText().includes("segment 52"), "report failure keeps old landing");
  check(panelText().includes("v1"), "report failure keeps fleet and detail");

  modes.report = "ok";
  modes.fleet = "schema";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Train status unavailable: Unexpected observe response"),
    "fleet schema error");
  check(panelText().includes("v1"), "fleet schema keeps old fleet");
  check(panelText().includes("Stale data"), "fleet schema marks stale");

  modes.fleet = "ok";
  modes.report = "ok";
  reportLanding = 53;
  modes.train = "schema";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Train details unavailable: Unexpected observe response"),
    "detail schema error");
  check(panelText().includes("v1"), "detail failure keeps old detail");
  check(panelText().includes("segment 53"), "detail failure keeps fresh landings");
  check(document.querySelector('#trains article[data-key="train:example/app:main"] details').open,
    "detail failure keeps target open");

  document.getElementById("refresh-toggle").click();
  await h.flush();
  eq(statusState(), "paused", "paused before detail timeout");
  modes.train = "pending";
  controller.refreshNow();
  await h.flush();
  const pendingDetail = h.trainCalls().slice(-1)[0];
  check(Boolean(pendingDetail && typeof pendingDetail.resolve === "function"),
    "detail request pending");
  await h.advance(10000);
  check(pendingDetail.aborted, "detail timeout aborts request");
  check(panelText().includes("Train details unavailable: Request timed out"),
    "detail timeout error");
  check(panelText().includes("v1"), "detail timeout keeps old detail");
  eq(statusState(), "paused", "detail timeout keeps paused header state");
  check(panelText().includes("Stale data"), "detail timeout marks stale");
  document.getElementById("refresh-toggle").click();
  await h.flush();

  modes.train = "ok";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "resumed after detail timeout");
  check(!panelText().includes("Train details unavailable"), "detail recovery clears error");
  check(!panelText().includes("Stale data"), "detail recovery clears stale");

  modes.train = "unavailable";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Train details unavailable: Trains data unavailable."),
    "detail 404 safe error");
  check(panelText().includes("v1"), "detail 404 keeps old detail");
  check(panelText().includes("Stale data"), "detail 404 marks stale");
  check(!panelText().includes("HTTP 404") && !panelText().includes("urn:devflow"),
    "detail 404 hides internal text");

  modes.train = "ok";
  modes.fleet = "unavailable";
  modes.report = "unavailable";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Trains data unavailable."), "both 404 with old content note");
  check(panelText().includes("Stale data, last updated"), "both 404 with old content stale");
  check(panelText().includes("v1"), "both 404 keeps old queue");
  check(panelText().includes("segment 53"), "both 404 keeps old landing");
  eq(statusState(), "ok", "both 404 keeps header ok");
  check(!panelText().includes("HTTP 404") && !panelText().includes("urn:devflow"),
    "both 404 hides internal text");

  modes.fleet = "ok";
  modes.report = "ok";
  controller.refreshNow();
  await h.flush();
  check(!panelText().includes("Stale data"), "recovery clears stale");
  check(!panelText().includes("Trains data unavailable."), "recovery clears unavailable note");
  check(panelText().includes("segment 53"), "recovery keeps landing");
  await h.cleanup();

  const h2 = makeHarness();
  h2.setResponder(baseResponder({
    dashboard: () => jsonResponse(200, baseRaw({ projects: ["example/app", "example/web"] })),
    fleet: () => jsonResponse(404, {}),
    report: () => jsonResponse(404, {}),
  }));
  h2.create({ views: nowViews(h2) }).start();
  await h2.flush();
  const panel2 = document.getElementById("trains");
  eq(h2.workModel.trains.every((group) => group.unavailable === true && group.stale === false),
    true, "both 404 without old content unavailable");
  eq(h2.trainCalls().length, 0, "both 404 does not request details");
  eq(panel2.querySelectorAll(".train-group").length, 0, "all unavailable panel omits groups");
  eq(panel2.querySelectorAll(".trains-report").length, 0, "all unavailable panel omits landings");
  eq(panel2.querySelector(".empty").textContent,
    "Trains data unavailable.", "all unavailable panel single line");
  const text2 = panel2.textContent;
  check(!text2.includes("HTTP 404") && !text2.includes("urn:devflow") && !text2.includes("Request failed"),
    "unavailable hides internal text");
  eq(document.getElementById("status").dataset.state, "ok", "unavailable keeps header ok");
  await h2.cleanup();
`)
	})

	t.Run("recent landings collapsed by default and expanded on demand", func(t *testing.T) {
		evaluateRedesignWorkMergeTrainChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const mkLanding = (id, tag, seconds, checkPr) => ({
    segment_id: id, tag, base: "b", head: "h", landed_at: at(seconds),
    duration_seconds: 30, check_pr: checkPr || null,
  });
  const fleet = fleetBody([fleetTarget("main", 0, 0, { phase: "running" })]);
  const buildReport = (version) => reportBody([{
    ...reportTarget("main", [
      mkLanding(10 + version, "v" + version + ".1", -60, 100 + version),
      mkLanding(12, "v1.2", -120),
      mkLanding(13, "v1.3", -180),
      mkLanding(14, "v1.4", -240),
      mkLanding(15, "v1.5", -300),
      mkLanding(16, "v1.6", -360),
      mkLanding(17, "v1.7", -420),
    ]),
  }]);
  let reportVersion = 1;
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"] }),
      fleet: () => jsonResponse(200, fleet),
      report: () => jsonResponse(200, buildReport(reportVersion)),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const panel = document.getElementById("trains");
  eq(panel.querySelectorAll(".landings .train-landing").length, 0,
    "recent landings start collapsed with no rows drawn");
  const disclosure = panel.querySelector('details.disclosure[data-state-key="trains:recent-landings"]');
  check(Boolean(disclosure), "recent landings disclosure exists");
  const summary = disclosure && disclosure.querySelector("summary");
  eq(summary && summary.getAttribute("aria-expanded"), "false",
    "recent landings summary starts collapsed");
  eq(summary ? summary.textContent : null, "Recent landings7 in the report window",
    "summary writes the title and report window count over five");
  eq(summary ? summary.getAttribute("title") : "missing", null,
    "summary adds no title attribute");
  if (summary) {
    summary.click();
    disclosure.dispatchEvent(new Event("toggle"));
    await h.flush();
  }
  const openSummary = panel.querySelector('details[data-state-key="trains:recent-landings"] summary');
  eq(openSummary && openSummary.getAttribute("aria-expanded"), "true", "recent landings opens");
  const rows = Array.from(panel.querySelectorAll(".landings .train-landing"));
  eq(rows.length, 5, "expanded recent landings show five rows");
  const link = rows[0].querySelector(".train-landing-segment a");
  eq(link ? link.textContent : null, "PR #101", "recent landing pull request link text");
  eq(link ? link.getAttribute("href") : null, "https://github.com/example/app/pull/101",
    "recent landing pull request link address");
  reportVersion = 2;
  await h.advance(5000);
  await h.flush();
  const refreshedSummary = panel.querySelector('details[data-state-key="trains:recent-landings"] summary');
  eq(refreshedSummary && refreshedSummary.getAttribute("aria-expanded"), "true",
    "expanded recent landings stay open after a refresh that rebuilds the panel");
  eq(panel.querySelectorAll(".landings .train-landing").length, 5,
    "expanded recent landings rows stay after a refresh that rebuilds the panel");
  const refreshedLink = panel.querySelector(".landings .train-landing .train-landing-segment a");
  eq(refreshedLink ? refreshedLink.textContent : null, "PR #102",
    "expanded recent landings show the refreshed data after the rebuild");
  eq(refreshedLink ? refreshedLink.getAttribute("href") : null, "https://github.com/example/app/pull/102",
    "expanded recent landings refresh link address");
  i18n.setLocale("zh");
  await h.flush();
  const zhSummary = panel.querySelector('details[data-state-key="trains:recent-landings"] summary');
  eq(zhSummary && zhSummary.getAttribute("aria-expanded"), "true",
    "expanded recent landings stay open after language switch");
  eq(panel.querySelectorAll(".landings .train-landing").length, 5,
    "expanded recent landings rows stay after language switch");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})
}

// TestRedesignNowAnomalies covers the anomaly summary: group ordering, the
// six-group cap, its Audit entry points and the weekly summary.
func TestRedesignNowAnomalies(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("summary ordering limits and navigation", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const mkAnomaly = (project, id, kind, since, recipients) => ({
    project, id, kind, since, recipients, text: "raw anomaly " + id,
  });
  const anomalies = [
    mkAnomaly("example/app", 1, "overdue", "2026-12-20T11:50:00Z", []),
    mkAnomaly("example/app", 2, "overdue", "2026-12-20T11:50:00Z", []),
    mkAnomaly("example/app", 3, "branch-missing", "2026-12-18T10:00:00Z", []),
    mkAnomaly("example/app", 4, "issue-unrecorded", "2026-12-18T10:00:00Z", ["architect"]),
    mkAnomaly("example/app", 5, "issue-unrecorded", "2026-12-18T10:00:00Z", ["architect"]),
    mkAnomaly("example/app", 6, "issue-unrecorded", "2026-12-18T10:00:00Z", ["architect"]),
    mkAnomaly("example/web", 7, "branch-missing", "2026-12-19T10:00:00Z", ["engineer"]),
    mkAnomaly("example/app", 8, "commits-after-submit", "2026-12-20T11:30:00Z", ["bot"]),
    mkAnomaly("example/app", 9, "commits-after-submit", "2026-12-20T11:30:00Z", ["bot"]),
    mkAnomaly("example/app", 10, "issue-closed-early", "2026-12-20T11:30:00Z", ["architect"]),
    mkAnomaly("example/app", 11, "overdue", "2026-12-20T11:00:00Z", ["bot"]),
    mkAnomaly("example/web", 12, "branch-missing", "2026-12-20T11:15:00Z", ["bot"]),
  ];
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    anomalies,
    anomaly_summary: {
      active: 12,
      windows: { "7d": { raised: 5, cleared: 2, dismissed: 1, recurring: 0 } },
      improvement_signals: [{ kind: "repeated-dismissal" }],
      active_details: [{ id: "1", title: "detail not shown in summary" }],
    },
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("anomalies-now");
  check(Boolean(panel), "anomaly summary panel exists");
  eq(panel.querySelector(".panel-head .count").textContent, "12", "anomaly count");
  eq(panel.querySelectorAll("details").length, 0, "summary does not expand cards");
  check(!panel.textContent.includes("detail not shown"), "no anomaly detail in summary");

  const rows = Array.from(panel.querySelectorAll(".anomaly-groups > li"));
  eq(rows.map((row) => row.getAttribute("data-render-key")), [
    "anomaly-group:example/app:overdue:unassigned",
    "anomaly-group:example/app:branch-missing:unassigned",
    "anomaly-group:example/app:issue-unrecorded:architect",
    "anomaly-group:example/web:branch-missing:engineer",
    "anomaly-group:example/app:commits-after-submit:bot",
    "anomaly-group:example/app:issue-closed-early:architect",
  ], "anomaly group sort order and six-group cap");
  eq(rows.map((row) => row.querySelector(".anomaly-kind").textContent), [
    "overdue", "branch missing", "issue not recorded", "branch missing",
    "new commits after submission", "issue closed early",
  ], "anomaly group kinds");
  eq(rows.map((row) => row.querySelector(".count").textContent),
    ["2", "1", "3", "1", "2", "1"], "anomaly group counts");
  eq(rows[0].querySelectorAll(".tag")[0].textContent, "unassigned", "unassigned tag");
  eq(rows[0].querySelectorAll(".tag")[1].textContent, "fresh", "fresh age label");
  eq(rows[1].querySelectorAll(".tag")[1].textContent, "stalled", "stalled age label");
  eq(rows[2].querySelector(".muted").textContent, "handled by architect", "handled text");
  eq(rows[2].querySelectorAll(".tag").length, 1, "handled row only age tag");
  eq(rows[2].querySelector(".tag").textContent, "stalled", "handled stalled age");
  eq(rows[3].querySelector(".muted").textContent, "handled by engineer", "second handled text");
  eq(rows[4].querySelector(".muted").textContent, "handled by bot", "third handled text");
  eq(rows[4].querySelector(".tag").textContent, "fresh", "handled fresh age");
  eq(rows[5].querySelector(".muted").textContent, "handled by architect", "tied key group handled");

  eq(panel.querySelector('.more-line button[data-key="anomalies:more-groups"]').textContent,
    "2 more groups", "more groups label");
  eq(panel.querySelector(".anomaly-week").textContent,
    "Last 7 days: 5 raised · 2 cleared · 1 dismissed · 0 recurring", "weekly summary text");

  const calls = [];
  const spyPanel = nowMod.nowView.blocks(h.nowModel, {
    ui: patch.createUiStore(), locale: "en", lastSeen: 0,
    navigate(...args) { calls.push(args); },
  }).find((block) => block.key === "anomalies").build();
  spyPanel.querySelector('[data-key="anomalies:open-audit"]').click();
  spyPanel.querySelector('[data-key="anomalies:more-groups"]').click();
  eq(calls, [["audit", "anomalies"], ["audit", "anomalies"]], "the two anomaly links open Audit");
  await h.cleanup();

  const emptyRaw = baseRaw({
    projects: ["example/app"],
    anomalies: [],
    anomaly_summary: {
      active: 0,
      windows: { "7d": { raised: 2 } },
      improvement_signals: [],
      active_details: [],
    },
  });
  const empty = makeHarness({ responder: baseResponder({ raw: emptyRaw }) });
  empty.create({ views: nowViews(empty) }).start();
  await empty.flush();
  const emptyPanel = document.getElementById("anomalies-now");
  check(Boolean(emptyPanel), "empty anomaly panel still rendered");
  eq(emptyPanel.querySelector(".panel-head .count").textContent, "0", "empty anomaly count");
  eq(emptyPanel.querySelector(".empty").textContent,
    "No active anomalies.", "empty anomaly state");
  eq(emptyPanel.querySelector(".more-line"), null, "no more groups link without anomalies");
  eq(emptyPanel.querySelector(".anomaly-week").textContent,
    "Last 7 days: 2 raised · 0 cleared · 0 dismissed · 0 recurring", "zero-filled weekly summary");
  await empty.cleanup();

  const bare = makeHarness({
    responder: baseResponder({ raw: baseRaw({ projects: ["example/app"] }) }),
  });
  bare.create({ views: nowViews(bare) }).start();
  await bare.flush();
  const barePanel = document.getElementById("anomalies-now");
  eq(barePanel.querySelector(".empty").textContent, "No active anomalies.", "bare empty state");
  eq(barePanel.querySelector(".anomaly-week"), null, "no weekly summary without anomaly_summary");
  await bare.cleanup();
`)
	})

	t.Run("custom group order and weekly window", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const nowMs = Date.parse("2026-12-20T12:00:00Z");
  const custom = {
    now: nowMs,
    ctx: { single: true, now: nowMs },
    anomalies: [{}, {}, {}, {}, {}, {}],
    anomalyGroups: [
      { key: "z", project: "example/app", kind: "overdue", recipients: ["bot"], items: [{}], age: "fresh" },
      { key: "b", project: "example/app", kind: "overdue", recipients: [], items: [{}], age: "stalled" },
      { key: "c", project: "example/app", kind: "branch-missing", recipients: ["architect"], items: [{}, {}], age: "stalled" },
      { key: "y", project: "example/app", kind: "issue-reopened", recipients: ["bot"], items: [{}, {}], age: "fresh" },
      { key: "a", project: "example/app", kind: "issue-closed-early", recipients: ["bot"], items: [{}], age: "fresh" },
    ],
    anomalySummary: { windows: { "7d": { raised: 3 } } },
  };
  const build = (model) => nowMod.nowView.blocks(model, {
    ui: patch.createUiStore(), locale: "en", navigate() {},
  }).find((block) => block.key === "anomalies").build();
  const panel = build(custom);
  eq(panel.querySelector(".panel-head .count").textContent, "6", "direct anomaly count");
  const rows = Array.from(panel.querySelectorAll(".anomaly-groups > li"));
  eq(rows.map((row) => row.getAttribute("data-render-key")), [
    "anomaly-group:example/app:overdue:unassigned",
    "anomaly-group:example/app:branch-missing:architect",
    "anomaly-group:example/app:issue-reopened:bot",
    "anomaly-group:example/app:issue-closed-early:bot",
    "anomaly-group:example/app:overdue:bot",
  ], "tier count and key ordering");
  eq(rows.map((row) => row.querySelector(".count").textContent),
    ["1", "2", "2", "1", "1"], "custom group counts");
  eq(panel.querySelector(".more-line"), null, "five groups need no more link");
  eq(panel.querySelector(".anomaly-week").textContent,
    "Last 7 days: 3 raised · 0 cleared · 0 dismissed · 0 recurring", "custom weekly summary");
  eq(build({ ...custom, anomalySummary: { windows: { "7d": "bad" } } }).querySelector(".anomaly-week"),
    null, "malformed weekly window omitted");
`)
	})
}

// TestRedesignNowActivity covers the Latest panel: the twelve newest events of
// all kinds, their text, the marks for events since the last visit and the
// recorded text shown as text.
func TestRedesignNowActivity(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const longQuestion = "Should we ship <b>now</b> " + "x".repeat(90) + " END";
  const unit101 = mkUnit("example/app", 101, "In progress", {
    status_at: "2026-12-20T11:55:00Z",
    session: "engineer",
    item: { id: 101, kind: "unit", title: "Raw <b>unit</b>", issue: "example/app#101", status: "In progress" },
  });
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    waiting: [
      { project: "example/app", id: 301, kind: "decision",
        question: "Need <b>question</b> " + "y".repeat(80) + " END",
        context: "", options: [], recommendation: "", raised_by: "engineer",
        raised_at: "2026-12-20T11:35:00Z", item: null },
      { project: "example/app", id: 302, kind: "decision", question: "Older need",
        context: "", options: [], recommendation: "", raised_by: "engineer",
        raised_at: "2026-12-20T11:05:00Z", item: null },
    ],
    anomalies: [
      { project: "example/web", id: "a1", kind: "issue-unrecorded",
        since: "2026-12-20T11:30:00Z", recipients: ["architect"], text: "raw anomaly <script>" },
    ],
    active: { tasks: [], units: [
      unit101,
      mkUnit("example/web", 104, "Returned", {
        status_at: "2026-12-20T11:20:00Z", session: "",
      }),
      mkUnit("example/app", 105, "Dispatched", {
        status_at: "2026-12-20T11:10:00Z", session: "architect",
      }),
      mkUnit("example/app", 107, "In progress", { status_at: "2026-12-20T10:55:00Z" }),
      mkUnit("example/app", 108, "In progress", { status_at: "2026-12-20T10:50:00Z" }),
    ] },
    finished: [
      { project: "example/app", item: { id: 102, kind: "unit", title: "Landed unit",
        issue: "example/app#102", status: "Landed" }, ended_at: "2026-12-20T11:50:00Z" },
      { project: "example/app", item: { id: 103, kind: "task", title: "Task raw",
        issue: "example/app#103", status: "Completed" }, ended_at: "2026-12-20T11:25:00Z" },
      { project: "example/app", item: { id: 106, kind: "unit", title: "Completed unit",
        issue: "example/app#106", status: "Completed" }, ended_at: "2026-12-20T11:00:00Z" },
    ],
    decisions: [
      { project: "example/app", id: 201, source: "user", question: longQuestion,
        options: [], choice: "Yes", reason: "", undo: "", by: "architect",
        at: "2026-12-20T11:45:00Z", corrected_at: null, item: null,
        category: "user", dismiss_anomaly_ids: [] },
      { project: "example/app", id: 202, source: "agent",
        question: "Agent choice <script>alert(1)</script>",
        options: [], choice: "No", reason: "", undo: "", by: "engineer",
        at: "2026-12-20T11:40:00Z", corrected_at: null, item: null,
        category: "agent", dismiss_anomaly_ids: [] },
      { project: "example/app", id: 203, source: "agent", question: "Dismiss an anomaly",
        options: [], choice: "Dismiss", reason: "", undo: "", by: "engineer",
        at: "2026-12-20T11:15:00Z", corrected_at: null, item: null,
        category: "anomaly_dismissal", dismiss_anomaly_ids: [1] },
    ],
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const panel = document.getElementById("activity");
  check(Boolean(panel), "latest panel exists");
  const rows = Array.from(panel.querySelectorAll("ul.activities > li.activity"));
  eq(rows.map((row) => row.getAttribute("data-render-key")), [
    "activity:unit:example/app:101",
    "activity:finished:example/app:102",
    "activity:decision:example/app:201",
    "activity:decision:example/app:202",
    "activity:needs:example/app:301",
    "activity:anomaly:example/web:a1",
    "activity:finished:example/app:103",
    "activity:unit:example/web:104",
    "activity:unit:example/app:105",
    "activity:needs:example/app:302",
    "activity:finished:example/app:106",
    "activity:unit:example/app:107",
  ], "the twelve newest events in order");
  check(!panel.textContent.includes("Dismiss an anomaly"), "anomaly dismissal excluded");
  eq(panel.querySelector(".activity-divider"), null, "no divider with zero lastSeen");
  check(rows.every((row) => row.getAttribute("data-fresh") === "false"),
    "no fresh marker with zero lastSeen");
  eq(rows.map((row) => row.querySelector("time").textContent), [
    "11:55", "11:50", "11:45", "11:40", "11:35", "11:30",
    "11:25", "11:20", "11:10", "11:05", "11:00", "10:55",
  ], "local HH:MM times");

  const unitBody = rows[0].querySelector(".activity-body");
  eq(unitBody.querySelector("a.ref").textContent, "app#101", "unit issue label");
  eq(unitBody.querySelector("a.ref").getAttribute("title"), "example/app#101 Raw <b>unit</b>",
    "unit issue raw title");
  eq(unitBody.querySelector(".pill").textContent, "In progress", "unit status pill");
  eq(unitBody.querySelector(".muted").textContent, "engineer", "unit session");
  eq(rows[0].querySelector("b"), null, "unit title markup not parsed");

  const finishedUnitBody = rows[1].querySelector(".activity-body");
  eq(finishedUnitBody.querySelector("a.ref").textContent, "app#102",
    "finished unit issue label");
  eq(finishedUnitBody.querySelector(".pill").textContent, "Landed",
    "finished unit status pill");
  eq(finishedUnitBody.querySelectorAll(".muted").length, 0,
    "finished unit has no task label");

  eq(rows[2].querySelector(".tag").textContent, "User decision", "user decision label");
  const userText = rows[2].querySelector(".activity-text");
  eq(userText.getAttribute("title"), longQuestion, "full decision question title");
  eq(userText.textContent, longQuestion, "decision question shown in full for the style to clamp");
  eq(rows[2].querySelector("b"), null, "decision markup not parsed");

  eq(rows[3].querySelector(".tag").textContent, "Agent decision", "agent decision label");
  eq(rows[3].querySelector(".activity-text").textContent,
    "Agent choice <script>alert(1)</script>", "agent decision raw question");
  eq(rows[3].querySelector("script"), null, "agent question script not parsed");

  eq(rows[4].querySelector(".tag").textContent, "Needs you", "needs label");
  const needsText = rows[4].querySelector(".activity-text");
  check(needsText.textContent.startsWith("Need <b>question</b>") && needsText.textContent.endsWith("END"),
    "needs recorded question shown in full as text");
  eq(rows[4].querySelector("b"), null, "needs markup not parsed");

  eq(rows[5].querySelector(".tag").textContent, "Anomaly", "anomaly label");
  eq(rows[5].querySelector(".activity-text").textContent, "issue not recorded",
    "anomaly readable kind");

  const finishedTaskBody = rows[6].querySelector(".activity-body");
  eq(finishedTaskBody.querySelector("a.ref").textContent, "app#103",
    "finished task issue label");
  eq(finishedTaskBody.querySelector(".muted").textContent, "task", "finished task label");
  eq(finishedTaskBody.querySelector(".pill").textContent, "Completed",
    "finished task status pill");

  eq(rows[7].querySelector("a.ref").textContent, "web#104", "second project issue label");
  eq(rows[7].querySelector(".pill").textContent, "Returned", "returned unit pill");
  eq(rows[7].querySelector(".activity-body .muted").textContent, "",
    "missing session renders empty");

  const buildActivity = (lastSeen) => nowMod.nowView.blocks(h.nowModel, {
    ui: patch.createUiStore(), locale: "en", lastSeen, navigate() {},
  }).find((block) => block.key === "activity").build();
  const freshKeys = Array.from(rows).slice(0, 4).map((row) => row.getAttribute("data-render-key"));
  const beforeAll = buildActivity(Date.parse("2026-12-20T09:00:00Z"));
  check(Array.from(beforeAll.querySelectorAll("ul.activities > li.activity"))
    .every((row) => row.getAttribute("data-fresh") === "true"),
    "all events fresh when lastSeen precedes all");
  eq(beforeAll.querySelectorAll(".activity-divider").length, 0,
    "no divider when all events fresh");

  const middle = buildActivity(Date.parse("2026-12-20T11:35:00Z"));
  const middleRows = Array.from(middle.querySelectorAll("ul.activities > li.activity"));
  eq(middleRows.map((row) => row.getAttribute("data-render-key"))
    .filter((key, index) => middleRows[index].getAttribute("data-fresh") === "true"),
    freshKeys, "fresh markers stop at lastSeen boundary");
  const middleList = Array.from(middle.querySelectorAll("ul.activities > li"));
  eq(middleList.length, 13, "middle list includes divider");
  eq(middleList[4].className, "activity-divider", "divider position in middle");
  eq(middleList[4].textContent, "Earlier than your last visit", "divider text");
  eq(middleList[5].getAttribute("data-render-key"), "activity:needs:example/app:301",
    "divider precedes first older event");
  eq(middleList[5].getAttribute("data-fresh"), "false", "equal timestamp is not fresh");

  const late = buildActivity(Date.parse("2026-12-20T12:00:00Z"));
  check(Array.from(late.querySelectorAll("ul.activities > li.activity"))
    .every((row) => row.getAttribute("data-fresh") === "false"),
    "all events old when lastSeen is later than all");
  eq(late.querySelectorAll(".activity-divider").length, 0,
    "no divider when lastSeen is later than all events");
  const badSeen = buildActivity("bad");
  eq(badSeen.querySelectorAll(".activity-divider").length, 0,
    "malformed lastSeen behaves as zero");
  check(Array.from(badSeen.querySelectorAll("li.activity"))
    .every((row) => row.getAttribute("data-fresh") === "false"),
    "malformed lastSeen has no fresh markers");
  await h.cleanup();

  const emptyActivity = nowMod.nowView.blocks({
    now: Date.parse("2026-12-20T12:00:00Z"),
    ctx: { single: true, now: Date.parse("2026-12-20T12:00:00Z") },
    attention: [], needs: [], units: [], finishedUnits: [], stageCounts: {}, activity: [],
  }, {
    ui: patch.createUiStore(), locale: "en", navigate() {},
  }).find((block) => block.key === "activity").build();
  eq(emptyActivity.querySelector(".empty").textContent, "Nothing recorded yet.",
    "empty activity state");
  eq(emptyActivity.querySelector("ul.activities"), null, "empty activity has no list");
`)
}

// TestRedesignNowView verifies the Now registration, default routing, the ten
// blocks in order, the title count and cross-view attention navigation.
func TestRedesignNowView(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const raw = baseRaw({
    projects: ["example/app"],
    waiting: [mkWaiting("example/app", 1, "2026-12-20T11:50:00Z")],
    anomalies: [
      { project: "example/app", id: "a1", kind: "overdue",
        since: "2026-12-20T11:30:00Z", recipients: [] },
    ],
    active: {
      tasks: [],
      units: [mkUnit("example/app", 1, "In progress", {
        status_at: "2026-12-20T11:55:00Z",
        session: "engineer",
      })],
    },
    sessions: [
      mkSession("solo", {
        last_recorded: "2026-12-20T11:59:30Z",
        last_received: "2026-12-20T11:59:00Z",
      }),
    ],
    finished: [
      { project: "example/app",
        item: { id: 2, kind: "unit", title: "Landed item", issue: "example/app#2", status: "Landed" },
        ended_at: "2026-12-20T11:55:00Z", session: "engineer" },
    ],
  });
  const h = makeHarness({
    responder: baseResponder({
      raw,
      fleetBody: fleetBody([fleetTarget("main", 0, 0)]),
      reportBody: reportBody([reportTarget("main", [landing(7)])]),
    }),
  });
  h.create({ views: viewsMod.VIEWS }).start();
  await h.flush();

  eq(viewsMod.VIEWS.map((view) => view.key), ["now", "work", "audit", "stats"],
    "registered view keys");
  eq(viewsMod.VIEWS.map((view) => view.label), ["Now", "Work", "Audit", "Stats"],
    "registered view labels");
  check(viewsMod.VIEWS[0] === nowMod.nowView, "first registered view is nowView");
  eq(document.querySelector('[data-view="now"]').getAttribute("aria-current"), "page", "Now is the default view");
  eq(Array.from(document.querySelectorAll("#content [data-block-key]"))
    .map((node) => node.getAttribute("data-block-key")), [
    "banner", "needs", "flow", "flight", "tasks", "queue",
    "trains", "anomalies", "activity", "sessions",
  ], "default view renders ten Now blocks");
  eq(document.title, "(1) devflow Dashboard", "title includes pending count");

  const chip = document.querySelector('[data-key="attention:unassigned"]');
  check(Boolean(chip), "unassigned attention chip exists");
  const beforeClickHistory = h.history.calls.length;
  const beforeClickRequests = h.calls.length;
  chip.click();
  await h.flush();
  eq(document.querySelector('[data-view="audit"]').getAttribute("aria-current"), "page",
    "attention chip switches to Audit");
  eq(document.querySelector('[data-view="now"]').getAttribute("aria-current"), null,
    "Now no longer current after cross-view navigation");
  check(h.location.href.includes("view=audit"), "attention navigation writes Audit URL");
  eq(h.history.calls.length, beforeClickHistory + 1, "attention navigation adds history entry");
  eq(h.calls.length, beforeClickRequests, "attention navigation sends no requests");
  await h.cleanup();
`)
}

// TestRedesignNowIncremental verifies Now block signatures skip unchanged
// refreshes, rebuild only changed panels, preserve interactive state across
// locale and view switches, and dispatch render commit events.
func TestRedesignNowIncremental(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("unchanged and changed refreshes and state across switches", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  let rawNow = "2026-12-20T12:00:00Z";
  let extraSession = false;
  const finished = [
    { project: "example/app",
      item: { id: 900, kind: "unit", title: "Landed item", issue: "example/app#900", status: "Landed" },
      ended_at: "2026-12-20T11:59:30Z", session: "engineer" },
    { project: "example/app",
      item: { id: 901, kind: "unit", title: "Done item", issue: "example/app#901", status: "Completed" },
      ended_at: "2026-12-20T11:59:00Z", session: "architect" },
  ];
  const session = (name, extra) => mkSession(name, {
    last_recorded: "2026-12-20T11:59:30Z",
    last_received: "2026-12-20T11:59:00Z",
    registered_at: "2026-12-20T09:00:00Z",
    ...(extra || {}),
  });
  const waiting = [];
  for (let id = 1; id <= 15; id += 1) {
    waiting.push(mkWaiting("example/app", id, "2026-12-20T10:" + String(id).padStart(2, "0") + ":00Z"));
  }
  const makeRaw = () => baseRaw({
    now: rawNow,
    projects: ["example/app"],
    waiting,
    anomalies: [
      { project: "example/app", id: "a1", kind: "overdue",
        since: "2026-12-20T11:30:00Z", recipients: [] },
    ],
    sessions: [
      session("alpha", { last_queried_at: null, wake: "peers", owner_units: [], assignee_units: [], waits: [] }),
      session("beta", { owner_units: [], assignee_units: [], waits: [] }),
    ].concat(extraSession ? [session("gamma", { owner_units: [], assignee_units: [], waits: [] })] : []),
    finished,
    active: {
      tasks: [],
      units: [
        mkUnit("example/app", 1, "In progress", {
          status_at: "2026-12-20T11:55:00Z",
          usual_seconds: 60,
          usual_count: 6,
          session: "engineer",
          item: {
            id: 1, kind: "unit", title: "Raw <b>title</b>",
            issue: "example/app#1", status: "In progress",
          },
        }),
        mkUnit("example/app", 2, "Dispatched", {
          status_at: "2026-12-20T11:58:00Z",
          session: "engineer",
        }),
      ],
    },
  });
  const responder = (call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, makeRaw());
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    if (url.startsWith("/api/v1/observe/trains?")) {
      return jsonResponse(200, fleetBody([fleetTarget("main", 0, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      return jsonResponse(200, reportBody([reportTarget("main", [landing(42)])]));
    }
    return jsonResponse(404, {});
  };
  const counts = {};
  const events = [];
  document.addEventListener("devflow:render-commit", () => events.push(true));
  const wrapView = (harness) => ({
    key: nowMod.nowView.key,
    label: nowMod.nowView.label,
    badge(model) { return nowMod.nowView.badge(model); },
    blocks(model, ctx) {
      harness.ctx = ctx;
      return nowMod.nowView.blocks(model, ctx).map((block) => ({
        key: block.key,
        signature: block.signature,
        build() {
          counts[block.key] = (counts[block.key] || 0) + 1;
          return block.build();
        },
      }));
    },
  });
  const resetCounts = () => {
    for (const key of Object.keys(counts)) delete counts[key];
  };
  const blockNodes = () => Object.fromEntries(
    Array.from(document.querySelectorAll("#content > [data-block-key]"))
      .map((node) => [node.getAttribute("data-block-key"), node]),
  );
  const h = makeHarness({ responder });
  const controller = h.create({
    views: [wrapView(h), ...h.views.filter((view) => view.key !== "now")],
  });
  controller.start();
  await h.flush();
  await h.flush();

  eq(Object.keys(blockNodes()), [
    "banner", "needs", "flow", "flight", "tasks", "queue",
    "trains", "anomalies", "activity", "sessions",
  ], "all Now blocks rendered initially");

  resetCounts();
  events.length = 0;
  const content = document.getElementById("content");
  const mutations = [];
  const observer = new MutationObserver((records) => {
    for (const record of records) mutations.push(record.type);
  });
  observer.observe(content, { subtree: true, childList: true, characterData: true, attributes: true });
  rawNow = "2026-12-20T12:00:00.500Z";
  await controller.refreshNow();
  await h.flush();
  observer.disconnect();
  eq(Object.values(counts).reduce((sum, value) => sum + value, 0), 0,
    "unchanged refresh builds zero blocks");
  eq(mutations.length, 0, "unchanged refresh makes zero DOM mutations");
  eq(events.length, 0, "unchanged refresh dispatches no commit");

  resetCounts();
  events.length = 0;
  const roots = blockNodes();
  const alphaNode = document.querySelector('.session[data-render-key="session:alpha"]');
  extraSession = true;
  await controller.refreshNow();
  await h.flush();
  check((counts.sessions || 0) >= 1, "changed sessions block rebuilt");
  for (const key of Object.keys(counts)) {
    eq(key, "sessions", "only sessions block built");
  }
  const updatedRoots = blockNodes();
  for (const key of Object.keys(roots)) {
    if (key !== "sessions") {
      check(updatedRoots[key] === roots[key], "unchanged block root kept: " + key);
    }
  }
  eq(document.querySelector('.session[data-render-key="session:alpha"]'), alphaNode,
    "existing session node reused");
  eq(document.querySelectorAll("#sessions .session").length, 3, "new session rendered");
  check(events.length >= 1, "changed render dispatches commit event");

  const unitToggle = document.querySelector('#flight .urow[data-unit="example/app:1"] .row-toggle');
  unitToggle.click();
  eq(unitToggle.getAttribute("aria-expanded"), "true", "unit row opens");
  const alphaDetails = alphaNode.querySelector("details");
  alphaDetails.open = true;
  alphaDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  eq(document.querySelector('.session[data-render-key="session:alpha"] details').open, true,
    "session opens");
  document.querySelector("#needs .pager-more").click();
  eq(document.querySelectorAll("#needs details.disclosure").length, 12,
    "needs pager shows all folded needs");
  const liveUnitToggle = document.querySelector('#flight .urow[data-unit="example/app:1"] .row-toggle');
  liveUnitToggle.focus();
  const rawTitleNode = document.querySelector('#flight .urow[data-unit="example/app:1"] .urow-text').firstChild;
  const range = document.createRange();
  range.setStart(rawTitleNode, 0);
  range.setEnd(rawTitleNode, 3);
  const selection = window.getSelection();
  selection.removeAllRanges();
  selection.addRange(range);
  eq(selection.toString(), "Raw", "selection established");
  window.scrollTo(0, 200);
  const beforeScroll = window.scrollY;
  check(beforeScroll > 0, "page scrolled");
  const beforeUrl = h.location.href;
  const beforeHistory = h.history.calls.length;
  const beforeCalls = h.calls.length;
  events.length = 0;

  i18n.setLocale("zh");
  await h.flush();
  eq(document.documentElement.lang, "zh-CN", "language switch updates html lang");
  eq(document.querySelector('#flight .urow[data-unit="example/app:1"] .row-toggle')
    .getAttribute("aria-expanded"), "true", "open row survives language switch");
  eq(document.querySelector('.session[data-render-key="session:alpha"] details').open, true,
    "open session survives language switch");
  eq(document.querySelectorAll("#needs details.disclosure").length, 12,
    "needs pager survives language switch");
  eq(document.activeElement.getAttribute("data-focus-key"), "unit:example/app:1",
    "focus survives language switch");
  eq(window.getSelection().toString(), "Raw", "selection survives language switch");
  check(Math.abs(window.scrollY - beforeScroll) <= 1, "scroll survives language switch");
  eq(h.location.href, beforeUrl, "language switch keeps URL");
  eq(h.history.calls.length, beforeHistory, "language switch keeps history");
  eq(h.calls.length, beforeCalls, "language switch sends no requests");
  check(events.length >= 1, "language switch dispatches commit event");
  eq(Array.from(i18n.missingKeys()).sort(), [], "Chinese Now render has no missing keys");

  const nav = h.ctx.navigate;
  const beforeRoundTripCalls = h.calls.length;
  nav("work", "plan");
  await h.flush();
  eq(document.querySelector('[data-view="work"]').getAttribute("aria-current"), "page",
    "work view active after navigation");
  check(document.getElementById("content").textContent.includes("work|"),
    "work fixture rendered");
  nav("now");
  await h.flush();
  eq(document.querySelector('[data-view="now"]').getAttribute("aria-current"), "page",
    "now view active after return");
  eq(document.querySelector('#flight .urow[data-unit="example/app:1"] .row-toggle')
    .getAttribute("aria-expanded"), "true", "open row restored after view return");
  eq(document.querySelector('.session[data-render-key="session:alpha"] details').open, true,
    "open session restored after view return");
  eq(document.querySelectorAll("#needs details.disclosure").length, 12,
    "needs pager restored after view return");
  eq(h.calls.length, beforeRoundTripCalls, "view round-trip sends no requests");
  i18n.setLocale("en");
  await h.flush();
  window.scrollTo(0, 0);
  await h.cleanup();
`)
	})

	t.Run("needs signature tracks structured item kind id and project", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const pending = {
    ...mkWaiting("example/app", 1, "2026-12-20T10:00:00Z"),
    kind: "blocker",
    question: "Held item identity",
    item: {
      kind: "unit", id: 1, project: "example/app", title: "Held target",
      issue: "", status: "Dispatched",
    },
  };
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"], waiting: [pending] }),
      fleet: () => jsonResponse(200, fleetBody([])),
      report: () => jsonResponse(200, reportBody([])),
    }),
  });
  const builds = {};
  const wrappedNow = (harness) => [{
    key: nowMod.nowView.key,
    label: nowMod.nowView.label,
    badge(model) { return nowMod.nowView.badge(model); },
    blocks(model, ctx) {
      harness.nowCtx = ctx;
      return nowMod.nowView.blocks(model, ctx).map((block) => ({
        key: block.key,
        signature: block.signature,
        build() {
          builds[block.key] = (builds[block.key] || 0) + 1;
          return block.build();
        },
      }));
    },
  }, ...harness.views.filter((view) => view.key !== "now")];
  const controller = h.create({ views: wrappedNow(h) });
  controller.start();
  await h.flush();
  const needsText = () => document.getElementById("needs").textContent;
  check(needsText().includes("unit 1"), "empty issue renders structured kind and id");

  builds.needs = 0;
  pending.item.kind = "task";
  pending.item.id = 2;
  await controller.refreshNow();
  await h.flush();
  eq(builds.needs, 1, "kind and id change rebuilds Needs block");
  check(needsText().includes("task 2"), "changed kind and id rendered");

  builds.needs = 0;
  pending.item.project = "example/web";
  await controller.refreshNow();
  await h.flush();
  eq(builds.needs, 1, "project change rebuilds Needs block");
  check(needsText().includes("task 2"), "project change keeps structured label");
  await h.cleanup();
`)
	})
}

// TestRedesignNowAccessibility checks that the Now controls have accessible
// names, sit in the tab order, expose their expanded state and open from the
// keyboard.
func TestRedesignNowAccessibility(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t,
		installPersistentConsoleErrorCapture(),
		redesignAddInitScript(redesignCSPCaptureSource),
	)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("emulate accessibility viewport: %v", err)
	}
	evaluateRedesignNowKernelChecks(t, ctx, `
  const waiting = [];
  for (let id = 1; id <= 23; id += 1) {
    waiting.push(mkWaiting("example/app", id, "2026-12-20T10:" + String(id).padStart(2, "0") + ":00Z"));
  }
  const taskUnit = mkUnit("example/app", 10, "In progress", {
    status_at: "2026-12-20T11:50:00Z",
    session: "engineer",
  });
  const dependency = {
    kind: "dependency",
    item: { id: 1, project: "example/app", kind: "unit", title: "Active unit",
      issue: "example/app#1", status: "In progress" },
    text: "waiting for 1",
  };
  const raw = baseRaw({
    projects: ["example/app"],
    waiting,
    anomalies: [
      { project: "example/app", id: "a1", kind: "overdue",
        since: "2026-12-20T11:30:00Z", recipients: ["architect"] },
      { project: "example/app", id: "a2", kind: "overdue",
        since: "2026-12-20T11:30:00Z", recipients: [] },
    ],
    active: {
      tasks: [{
        project: "example/app", owner: "owner",
        item: { id: 9, kind: "task", title: "Accessible task",
          issue: "example/app#9", status: "In progress" },
        total_units: 1, landed_units: 0,
        units: [taskUnit], all_units: [taskUnit], waits: [],
      }],
      units: [
        mkUnit("example/app", 1, "In progress", {
          status_at: "2026-12-20T11:55:00Z", session: "engineer",
        }),
        mkUnit("example/app", 2, "Dispatched", {
          status_at: "2026-12-20T11:58:00Z", session: "engineer",
        }),
        mkUnit("example/app", 3, "Dispatched", {
          status_at: "2026-12-20T11:58:00Z", session: "architect",
          blocked: [dependency],
        }),
      ],
    },
    sessions: [
      mkSession("alpha", {
        last_recorded: "2026-12-20T11:59:30Z",
        last_received: "2026-12-20T11:59:00Z",
        registered_at: "2026-12-20T09:00:00Z",
        last_queried_at: null,
        wake: "peers",
        owner_units: [], assignee_units: [], waits: [],
      }),
    ],
    finished: [
      { project: "example/app",
        item: { id: 4, kind: "unit", title: "Landed item", issue: "example/app#4", status: "Landed" },
        ended_at: "2026-12-20T11:55:00Z", session: "engineer" },
    ],
  });
  const h = makeHarness({
    responder: baseResponder({
      raw,
      fleetBody: fleetBody([fleetTarget("main", 0, 0)]),
      reportBody: reportBody([reportTarget("main", [landing(5, "#5")])]),
    }),
  });
  const controller = h.create({ views: nowViews(h) });
  controller.start();
  await h.flush();
  const content = document.getElementById("content");
  const visible = (node) => {
    const style = getComputedStyle(node);
    const rect = node.getBoundingClientRect();
    return style.display !== "none" && style.visibility !== "hidden" && rect.width > 0 && rect.height > 0;
  };
  const controls = Array.from(content.querySelectorAll("button, a[href], summary")).filter(visible);
  check(controls.length >= 15, "many visible interactive controls");
  for (const control of controls) {
    const name = (control.getAttribute("aria-label") || control.textContent || "").trim();
    check(name !== "", "accessible name on " + control.tagName + "." + control.className);
    check(control.tabIndex >= 0, "control in tab order: " + control.tagName + "." + control.className);
  }
  const focusKeys = controls.map((control) => control.getAttribute("data-focus-key")).filter(Boolean);
  eq(new Set(focusKeys).size, focusKeys.length, "visible focus keys are unique");
  const required = [
    ".banner .chip", "#needs details.disclosure summary", "#flight .row-toggle",
    "#tasks .row-toggle", "#queue .row-toggle", "#sessions .session summary",
    "#trains [data-key=\"trains:open-work\"]", "#needs .pager-more", "#anomalies-now .link",
  ];
  for (const selector of required) {
    const control = content.querySelector(selector);
    check(Boolean(control) && control.tabIndex >= 0, "required keyboard control present and tabbable: " + selector);
  }
  const unitToggle = content.querySelector("#flight .urow .row-toggle");
  const unitDetail = document.getElementById(unitToggle.getAttribute("aria-controls"));
  eq(unitToggle.getAttribute("aria-expanded"), "false", "unit toggle starts collapsed");
  check(Boolean(unitDetail) && unitDetail.hidden, "unit detail hidden initially");
  const taskToggle = content.querySelector("#tasks .task .row-toggle");
  const taskBody = document.getElementById(taskToggle.getAttribute("aria-controls"));
  eq(taskToggle.getAttribute("aria-expanded"), "false", "task toggle starts collapsed");
  check(Boolean(taskBody) && taskBody.hidden, "task body hidden initially");
  const sessionSummary = content.querySelector("#sessions .session summary");
  eq(sessionSummary.getAttribute("aria-expanded"), "false", "session summary starts collapsed");
  check(Boolean(document.getElementById(sessionSummary.getAttribute("aria-controls"))),
    "session summary controls detail body");
  globalThis.__nowA11y = { h, controller };
`)
	focus := func(selector string) {
		t.Helper()
		ok := homepageEval[bool](t, ctx, `(() => {
  const el = document.querySelector(`+jsLiteral(selector)+`);
  if (!el) return false;
  el.focus();
  return document.activeElement === el;
})()`)
		if !ok {
			t.Fatalf("failed to focus %s", selector)
		}
	}
	press := func(key string) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent(key)); err != nil {
			t.Fatalf("press %q: %v", key, err)
		}
	}
	flush := func() {
		t.Helper()
		homepageEval[bool](t, ctx, `(async () => {
  await globalThis.__nowA11y.h.flush();
  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))));
  return true;
})()`)
	}
	expect := func(script, message string) {
		t.Helper()
		if !homepageEval[bool](t, ctx, `(() => { const content = document.getElementById("content"); return Boolean(`+script+`); })()`) {
			t.Errorf("%s", message)
		}
	}

	focus("#flight .urow .row-toggle")
	press("\r")
	flush()
	expect(`document.querySelector("#flight .urow .row-toggle").getAttribute("aria-expanded") === "true" && !document.getElementById(document.querySelector("#flight .urow .row-toggle").getAttribute("aria-controls")).hidden`,
		"Enter opens the focused unit row")

	focus("#tasks .task .row-toggle")
	press(" ")
	flush()
	expect(`document.querySelector("#tasks .task .row-toggle").getAttribute("aria-expanded") === "true" && !document.getElementById(document.querySelector("#tasks .task .row-toggle").getAttribute("aria-controls")).hidden`,
		"Space opens the focused task row")

	focus("#needs details.disclosure summary")
	press(" ")
	flush()
	expect(`document.querySelector("#needs details.disclosure").open === true && document.querySelector("#needs details.disclosure summary").getAttribute("aria-expanded") === "true"`,
		"Space opens the focused folded need")

	focus("#sessions .session summary")
	press("\r")
	flush()
	expect(`document.querySelector("#sessions .session details").open === true && document.querySelector("#sessions .session summary").getAttribute("aria-expanded") === "true"`,
		"Enter opens the focused session")

	homepageEval[bool](t, ctx, `(async () => {
  await globalThis.__nowA11y.h.cleanup();
  return true;
})()`)
	assertRedesignClean(t, ctx)
}

// TestRedesignNowQueuedUnits checks that queued units drop the long cue, are
// counted separately in the banner, and show their wait instead of ready to
// start in Up next.
func TestRedesignNowQueuedUnits(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)

	t.Run("banner lists queued units separately", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const wait = (kind) => ({
    kind, reason: "busy", started_at: at(300), waited_session: null,
    waited_item: kind === "conflict"
      ? { id: 99, kind: "unit", title: "Other", issue: "example/app#99", status: "In progress" }
      : null,
    work_item: null,
  });
  const base = { usual_seconds: 60, usual_count: 6, status_at: at(600) };
  const units = [
    mkUnit("example/app", 61, "Dispatched", { ...base, waits: [wait("load")] }),
    mkUnit("example/app", 62, "Dispatched", { ...base, waits: [wait("conflict")] }),
    mkUnit("example/app", 63, "Dispatched", base),
  ];
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"], active: { tasks: [], units }, sessions: [], anomalies: [] }),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const attention = h.nowModel.attention;
  eq(attention.map((item) => item.key), ["long", "queued"], "long comes before queued");
  const queuedItem = attention.find((item) => item.key === "queued") || {};
  eq([queuedItem.tone, queuedItem.target], ["warn", { view: "now", anchor: "tasks" }],
    "queued warns and opens Tasks");
  eq(attention.find((item) => item.key === "long").target, { view: "now", anchor: "flight" },
    "long still opens In flight");
  const chips = Array.from(document.querySelectorAll("#content .banner .banner-chips .chip"));
  eq(chips.map((chip) => chip.textContent), ["1 unit running long", "2 units queued"], "banner English labels");
  eq(chips[1] ? chips[1].getAttribute("title") : null,
    "1 waiting for machine load, 1 waiting because of a conflict",
    "queued chip title counts each wait kind");

  i18n.setLocale("zh");
  await h.flush();
  const zhChips = Array.from(document.querySelectorAll("#content .banner .banner-chips .chip"));
  eq(zhChips.map((chip) => chip.textContent), ["1 个单元超过平时 5 倍", "2 个单元在排队"],
    "banner Chinese labels");
  eq(zhChips[1] ? zhChips[1].getAttribute("title") : null, "1 个等本机负载、1 个等冲突解除",
    "queued chip Chinese title");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})

	t.Run("flow note counts queued units by wait kind", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const wait = (kind) => ({
    kind, reason: "busy", started_at: at(300), waited_session: null, waited_item: null, work_item: null,
  });
  const base = { status_at: at(600) };
  const units = [
    mkUnit("example/app", 71, "Dispatched", base),
    mkUnit("example/app", 72, "Dispatched", {
      ...base, blocked: [{ kind: "pending", item: null, text: "waiting decision" }],
    }),
    mkUnit("example/app", 73, "Dispatched", { ...base, waits: [wait("load")] }),
    mkUnit("example/app", 74, "Dispatched", { ...base, waits: [wait("conflict")] }),
    mkUnit("example/app", 75, "Dispatched", { ...base, waits: [wait("external")] }),
    mkUnit("example/app", 76, "Dispatched", { ...base, waits: [wait("load"), wait("conflict")] }),
  ];
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"], active: { tasks: [], units }, sessions: [], anomalies: [] }),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const note = () => document.querySelector('.flow-cell[data-stage="queued"] .flow-note').textContent;
  eq(note(),
    "1 ready · 1 waiting on dependencies · 2 waiting for machine load · 2 waiting because of a conflict · 1 waiting for an external condition · 1 on a decision",
    "queued flow note");
  i18n.setLocale("zh");
  await h.flush();
  eq(note(),
    "1 个可以开工 · 1 个在等依赖 · 2 个等本机负载 · 2 个等冲突解除 · 1 个等外部条件 · 1 个在等决定",
    "queued flow note in Chinese");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})

	t.Run("Up next shows the wait instead of ready to start", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const wait = {
    kind: "load", reason: "busy", started_at: at(300), waited_session: null,
    waited_item: null, work_item: null,
  };
  const base = { usual_seconds: 60, usual_count: 6, status_at: at(600) };
  const units = [
    mkUnit("example/app", 61, "Dispatched", { ...base, waits: [wait] }),
    mkUnit("example/app", 62, "Dispatched", base),
  ];
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"], active: { tasks: [], units }, sessions: [], anomalies: [] }),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const queue = document.getElementById("queue");
  const row = (id) => queue.querySelector('.urow[data-unit="example/app:' + id + '"]');
  const queuedRow = row(61);
  check(Boolean(queuedRow), "queued unit row exists");
  check(!queuedRow.textContent.includes("ready to start"), "queued row is not ready to start");
  check(!queuedRow.textContent.includes("5× usual"), "queued row has no 5× usual flag");
  eq(queuedRow.querySelector(".urow-deps .tag").textContent, "Waiting for machine load",
    "queued row shows its wait");
  check(row(62).textContent.includes("ready to start"), "control row keeps ready to start");
  check(row(62).textContent.includes("5× usual"), "control row keeps the long flag");

  i18n.setLocale("zh");
  await h.flush();
  const zhQueued = row(61);
  check(!zhQueued.textContent.includes("可以开工"), "queued row is not ready to start in Chinese");
  check(!zhQueued.textContent.includes("超过平时 5 倍"), "queued row has no long flag in Chinese");
  check(zhQueued.textContent.includes("等本机负载"), "queued row shows its wait in Chinese");
  check(row(62).textContent.includes("可以开工"), "control row keeps ready to start in Chinese");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})

	t.Run("only the unit's own load conflict or external wait queues it", func(t *testing.T) {
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const base = { usual_seconds: 60, usual_count: 6, status_at: at(600) };
  const load = { kind: "load", reason: "r", started_at: at(300), work_item: null };
  const conflict = {
    kind: "conflict", reason: "r", started_at: at(300), work_item: null,
    waited_item: { id: 99, kind: "unit", title: "Other", issue: "example/app#99", status: "In progress" },
  };
  const external = { kind: "external", reason: "r", started_at: at(300), work_item: null };
  const workItemLoad = {
    kind: "load", reason: "r", started_at: at(300),
    work_item: { id: 40, kind: "work_item", title: "Work", issue: "example/app#40", status: "In progress" },
  };
  const answer = {
    kind: "answer", waited_session: "architect", reason: "r", started_at: at(300), work_item: null,
  };
  const units = [
    mkUnit("example/app", 61, "Returned", { ...base, waits: [load] }),
    mkUnit("example/app", 62, "Unboarded", { ...base, waits: [external] }),
    mkUnit("example/app", 63, "Dispatched", { ...base, waits: [conflict] }),
    mkUnit("example/app", 64, "Dispatched", { ...base, waits: [workItemLoad] }),
    mkUnit("example/app", 65, "Dispatched", { ...base, waits: [answer] }),
    mkUnit("example/app", 66, "Reopened", { ...base, waits: [load] }),
  ];
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"], active: { tasks: [], units }, sessions: [], anomalies: [] }),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const byKey = Object.fromEntries(h.nowModel.attention.map((item) => [item.key, item]));
  eq(byKey.long && byKey.long.count, 3, "work item, answer and reopened units still run long");
  eq(byKey.queued && byKey.queued.count, 3, "only own load conflict or external waits queue a unit");
  const queuedChip = document.querySelector('#content .banner [data-key="attention:queued"]');
  eq(
    queuedChip && queuedChip.getAttribute("title"),
    "1 waiting for machine load, 1 waiting because of a conflict, 1 waiting for an external condition",
    "queued chip title counts each wait kind",
  );
  await h.cleanup();
`)
	})
}
