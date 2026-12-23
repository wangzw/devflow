package dashboard

import (
	"context"
	"strings"
	"testing"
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
  const fixture = document.createElement("div");
  fixture.id = "fixture";
  document.body.appendChild(fixture);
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
// helpers against the explicit message catalog, DOM keys and state handling.
func TestRedesignNowUnits(t *testing.T) {
	t.Parallel()

	t.Run("messageText and displayContext", func(t *testing.T) {
		ctx := openRedesignModelTestPage(t, "UTC")
		evaluateRedesignNowUnitsChecks(t, ctx, `
  eq(Object.keys(mod).sort(), [
    "displayContext", "messageText", "taskUnitRow", "unitDetails",
    "unitRow", "unitTableHead", "waitLine", "waitPhrase", "waitsFor",
  ], "exports");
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
  eq(mod.messageText({ key: "{n} decisions need you", one: "{n} decision needs you", count: 1 }),
    "1 个待定事项等你处理", "singular descriptor zh");
  eq(mod.messageText({ key: "{n} decisions need you", one: "{n} decision needs you", count: 1200 }),
    "1,200 个待定事项等你处理", "plural descriptor grouped zh");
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
  i18n.setLocale("en");
`)
	})

	t.Run("waitPhrase and waitLine", func(t *testing.T) {
		ctx := openRedesignModelTestPage(t, "UTC")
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
  check(line.classList.contains("wait-line"), "wait-line class");
  check(textOf(line).includes("Deploy · Waiting for an answer from architect: Which environment?"),
    "waitLine subject and phrase");
  eq(textOf(line.querySelector(".muted.nowrap")), "10m", "waitLine elapsed");
  eq(line.querySelector("svg").getAttribute("aria-hidden"), "true", "wait icon hidden");
  const unknown = mod.waitLine({ kind: "load", reason: "", started_at: "bad" }, view);
  check(textOf(unknown).includes("Waiting for machine load: no reason"), "waitLine no reason");
  check(textOf(unknown).includes("time unknown"), "waitLine time unknown");
  i18n.setLocale("zh");
  const zhLine = mod.waitLine({
    kind: "load", reason: "r", started_at: "2026-12-20T11:50:00Z", work_item: { title: "Now" },
  }, view);
  check(textOf(zhLine).includes("Now · 等本机负载：r"), "waitLine zh subject and phrase");
  check(textOf(zhLine).includes("10 分钟"), "waitLine zh elapsed");
  i18n.setLocale("en");
`)
	})

	t.Run("unitDetails", func(t *testing.T) {
		ctx := openRedesignModelTestPage(t, "UTC")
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
    deps: [{ item: depItem, unit: { status: "In progress", stage: "in-progress" }, text: "waiting for Unit 17 to land" }],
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
  const depLink = blockedRow.querySelector("a.ref");
  check(depLink, "structured dependency link");
  eq(depLink.getAttribute("href"), "https://github.com/example/app/issues/17", "dependency issue href");
  check(depLink.getAttribute("aria-label").includes("example/app#17 Unit seventeen"), "dependency full label");
  check(blockedRow.textContent.includes("Unit seventeen"), "dependency title");
  check(blockedRow.textContent.includes("In progress"), "dependency status");
  check(blockedRow.querySelector(".pill"), "dependency pill");
  check(node.textContent.includes("Waiting for a decision"), "pending label");
  check(node.textContent.includes("Waiting for a decision: Deploy to test?"), "pending text");
  check(node.textContent.includes("Blocked"), "null-item dependency label");
  check(node.textContent.includes("Blocked on decision"), "null-item dependency text");
  eq(node.querySelectorAll(".wait-line").length, 1, "open wait line");
  check(node.textContent.includes("Waiting for an answer from architect: Which one?"), "open wait text");
  const unblocksRow = Array.from(node.querySelectorAll(".detail-row")).find((row) => row.textContent.startsWith("Unblocks"));
  eq(unblocksRow.querySelectorAll(".ref-list > .dep").length, 24, "unblocks capped at 24");
  const unblockLinks = Array.from(unblocksRow.querySelectorAll("a.ref"));
  eq(unblockLinks.length, 24, "unblock anchor count");
  check(unblockLinks[23].getAttribute("aria-label").includes("example/app#223 Dependent 223"), "last shown unblock");
  check(unblockLinks.every((link) => !link.getAttribute("href").endsWith("/224")), "unblock after cap hidden");
  check(unblocksRow.textContent.includes("and 6 more"), "unblocks remainder");
  check(node.querySelector(".detail-row a.ref[data-focus-key]"), "dependency link focus key");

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
		ctx := openRedesignModelTestPage(t, "UTC")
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
  eq(row.getAttribute("data-mode"), "flight", "flight mode");
  eq(row.getAttribute("data-unit"), "example/app:110", "row unit key");
  eq(row.getAttribute("data-render-key"), "unit:example/app:110", "row render key");
  eq(row.getAttribute("data-tone"), "warn", "warn row tone");
  const toggle = row.querySelector(".row-toggle");
  eq(toggle.getAttribute("data-focus-key"), "unit:example/app:110", "toggle focus key");
  eq(toggle.getAttribute("data-state-key"), "unit:example/app:110", "toggle state key");
  eq(toggle.getAttribute("data-key"), "unit:example/app:110", "toggle data key");
  eq(toggle.getAttribute("aria-expanded"), "false", "row starts closed");
  eq(toggle.getAttribute("aria-label"), "Details for #110", "toggle accessible name");
  check(row.querySelector(".urow-detail").hidden, "detail starts hidden");
  check(row.textContent.includes("Unusually long (5× usual)"), "long flag");
  check(row.textContent.includes("1 waiting"), "wait count flag");
  check(row.textContent.includes("needs a decision"), "pending flag");
  check(row.querySelector(".urow-status .pill").textContent.includes("In progress"), "status pill");
  check(row.querySelector(".urow-time .elapsed"), "elapsed meter");
  eq(row.querySelector(".urow-title .urow-text").getAttribute("title"), "Chart", "title tooltip");
  const issueLink = row.querySelector(".urow-ref a.ref");
  check(issueLink, "issue link");
  eq(issueLink.getAttribute("data-focus-key"), "unit-issue:example/app:110", "issue focus key");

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
  eq(queueRow.getAttribute("data-mode"), "queue", "queue mode");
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
  check(blockedRow.querySelector(".urow-deps .waits-for"), "queue blocked waitsFor");
  check(blockedRow.textContent.includes("after"), "waitsFor after label");
  check(blockedRow.textContent.includes("a decision"), "pending decision tag");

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

  const head = mod.unitTableHead("flight");
  eq(head.getAttribute("data-mode"), "flight", "flight head mode");
  eq(head.getAttribute("aria-hidden"), "true", "head hidden");
  eq(Array.from(head.children).map((entry) => entry.textContent),
    ["", "Unit", "", "Status", "Session", "Time in status"], "flight head labels");
  const queueHead = mod.unitTableHead("queue");
  eq(Array.from(queueHead.children).map((entry) => entry.textContent),
    ["", "Unit", "", "Starts after", ""], "queue head labels");
`)
	})

	t.Run("taskUnitRow", func(t *testing.T) {
		ctx := openRedesignModelTestPage(t, "UTC")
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
    deps: [], pending: [], waits: [{ id: 1, kind: "answer", waited_session: "architect",
      reason: "Which?", started_at: "2026-12-20T11:50:00Z" }],
    dependents: [], unblocks: 0, warn: false, long: true, ready: false, rank: 0,
    task: { project: "example/app", item: taskItem },
  };
  const row = append(mod.taskUnitRow(unit, view));
  check(!row.querySelector(".row-toggle"), "task unit has no row toggle");
  check(!row.querySelector(".urow-detail"), "task unit has no detail toggle");
  eq(row.getAttribute("data-mode"), "task", "task row mode");
  eq(row.getAttribute("data-render-key"), "unit:example/app:110", "task row render key");
  check(row.textContent.includes("waiting for Unit 17 to land"), "blocked explanation");
  check(row.textContent.includes("Waiting for a decision: Deploy?"), "pending explanation");
  eq(row.querySelectorAll(".waits .wait-line").length, 1, "task unit wait lines");
  check(row.querySelector(".task-marker"), "task marker");
  check(row.querySelector(".task-badge a.ref"), "task marker link");
  check(row.textContent.includes("task #9"), "task marker text");
  check(row.querySelector(".urow-status .pill").textContent.includes("Dispatched"), "task unit status");
  check(row.querySelector(".urow-session").textContent.includes("engineer"), "task unit session");
  check(row.querySelector(".urow-time .urow-blocked"), "blocked replaces elapsed");
  check(!row.querySelector(".urow-time .elapsed"), "blocked row omits meter");
  eq(row.querySelector(".urow-ref a.ref").getAttribute("data-focus-key"),
    "task-unit-issue:example/app:110", "task unit issue focus key");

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
  check(!doneRow.querySelector(".urow-blocked"), "finished unit no blocked text");
  check(doneRow.querySelector(".urow-time time"), "finished unit relative time");
  check(doneRow.textContent.includes("2h ago"), "finished unit elapsed text");
  check(doneRow.querySelector(".urow-status .pill").textContent.includes("Landed"), "finished unit status");
  check(!doneRow.querySelector(".task-marker"), "finished root unit no task marker");
  check(!doneRow.textContent.includes("Unusually long (5× usual)"), "finished unit no long cue");
`)
	})

	t.Run("Chinese fixture has no missing keys", func(t *testing.T) {
		ctx := openRedesignModelTestPage(t, "UTC")
		evaluateRedesignNowUnitsChecks(t, ctx, `
  i18n.setLocale("zh");
  const now = Date.parse("2026-12-20T12:00:00Z");
  const ui = uiStore();
  const view = { ui, single: false, now };
  mod.messageText({ key: "Train {name}: {state}", params: { name: "app", state: { key: "Broken" } } });
  mod.messageText({ key: "{n} decisions need you", one: "{n} decision needs you", count: 2 });
  const waits = [
    { kind: "answer" }, { kind: "load" }, { kind: "conflict" }, { kind: "external" }, { kind: "other" }, {},
  ];
  for (const wait of waits) {
    mod.waitPhrase(wait, view);
    mod.waitLine({ ...wait, reason: "", started_at: "bad", work_item: { title: "W" } }, view);
  }
  mod.waitLine({ kind: "conflict", waited_item: { issue: "example/web#12", id: 12 }, reason: "r",
    started_at: "2026-12-20T11:50:00Z", work_item: null }, view);
  const dep = { item: { id: 17, kind: "unit", title: "Target", issue: "example/web#17", status: "In progress" },
    unit: { status: "In progress", stage: "in-progress" }, text: "dep text" };
  const noStatusDep = { item: { id: 18, kind: "unit", title: "Missing", issue: "example/web#18" },
    unit: null, text: "" };
  const unit = {
    key: "example/web:300", project: "example/web",
    item: { id: 300, kind: "unit", title: "Now", issue: "example/web#300", status: "Returned" },
    status: "Returned", stage: "in-progress", session: "", role: "assignee",
    at: Date.parse("2026-12-20T11:00:00Z"), usual: null, usualCount: 0,
    blocked: [
      { kind: "pending", item: null, text: "raw block" },
      { kind: "dependency", item: dep.item, text: "dep text" },
    ],
    deps: [dep, noStatusDep, { item: null, text: "raw dep" }],
    pending: [
      { kind: "pending", item: null, text: "pending text" },
      { kind: "dependency", item: null, text: "dep pending" },
    ],
    waits: [{ id: 1, kind: "answer", waited_session: "architect", reason: "why",
      started_at: "2026-12-20T11:50:00Z", work_item: { title: "Work" } }],
    dependents: Array.from({ length: 26 }, (_, index) => ({
      item: { id: 400 + index, kind: "unit", title: "D" + index, issue: "example/web#" + (400 + index), status: "Queued" },
      stage: "queued",
    })),
    task: { project: "example/web", item: { id: 9, kind: "task", title: "Now",
      issue: "example/web#9", status: "In progress" } },
    long: true, warn: true, ready: false, elapsed: 300, unblocks: 2,
  };
  check(mod.unitDetails(unit, view).classList.contains("details"), "zh details");
  mod.unitDetails({ ...unit, session: "architect", role: "owner" }, view);
  mod.unitDetails({ ...unit, session: "engineer", role: "assignee", usual: 90, usualCount: 5 }, view);
  mod.unitDetails({ ...unit, stage: "done", status: "Landed", blocked: [], deps: [], pending: [],
    waits: [], dependents: [] }, view);
  check(mod.unitRow(unit, view, "flight").classList.contains("urow"), "zh flight row");
  check(mod.unitRow({ ...unit, item: { ...unit.item, title: "" }, session: "", waits: [], pending: [] },
    view, "flight").classList.contains("urow"), "zh empty title row");
  check(mod.unitRow({ ...unit, stage: "queued", status: "Dispatched", ready: true, pending: [], blocked: [] },
    view, "queue").classList.contains("urow"), "zh ready queue row");
  check(mod.unitRow({ ...unit, stage: "queued", status: "Dispatched", ready: false },
    view, "queue").querySelector(".waits-for"), "zh blocked queue row");
  check(mod.unitTableHead("flight").classList.contains("urow-head"), "zh flight head");
  check(mod.unitTableHead("queue").classList.contains("urow-head"), "zh queue head");
  check(mod.taskUnitRow(unit, view).querySelector(".wait-line"), "zh task unit row");
  check(mod.taskUnitRow({ ...unit, task: null, blocked: [], waits: [], long: false },
    view).classList.contains("urow"), "zh root unit row");
  check(mod.taskUnitRow({ ...unit, task: null, stage: "done", status: "Landed", blocked: [], waits: [],
    long: false }, view).classList.contains("urow"), "zh finished task unit row");
  eq(Array.from(i18n.missingKeys()).sort(), [], "missing Chinese keys for units fixture");
  i18n.setLocale("en");
`)
	})
}
