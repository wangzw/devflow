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
  const storageSnapshot = (h) => JSON.stringify(Array.from(h.storageData.entries()));
`
	evaluateRedesignKernelChecks(t, ctx, setup+body)
}

// TestRedesignNowBanner covers the status banner, all eleven attention
// classes, its navigation, the no-attention summary and the Now badge.
func TestRedesignNowBanner(t *testing.T) {
	t.Run("attention order labels tones badge and navigation", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    waiting: [{
      project: "example/app", id: 77, kind: "decision",
      question: "Ship <b>now</b>?", context: "Raw <img src=x>",
      options: ["Yes", "No"], recommendation: "Yes", raised_by: "architect",
      raised_at: "2026-12-20T10:00:00Z",
      item: { id: 19, kind: "unit", title: "Held <unit>", issue: "example/app#19", status: "Dispatched" },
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
  const expectedTones = [
    "critical", "critical", "warn", "warn", "warn", "warn",
    "warn", "warn", "warn", "warn", "warn",
  ];
  eq(h.nowModel.ctx.single, false, "multi-project fixture");
  eq(h.nowModel.attention.map((item) => item.key), expectedKeys, "model attention order");
  eq(h.nowModel.attention.length, 11, "model attention count");

  const banner = document.querySelector("#content .banner");
  check(Boolean(banner), "banner exists");
  check(banner.classList.contains("now-block"), "banner now-block");
  eq(banner.getAttribute("aria-label"), "Attention", "banner aria-label");
  eq(banner.getAttribute("data-tone"), "critical", "banner critical tone");
  eq(banner.querySelector("strong").textContent, "Waiting for you", "banner title");
  check(Boolean(banner.querySelector("svg.icon-stop")), "banner critical icon");

  const chips = Array.from(banner.querySelectorAll(".banner-chips .chip"));
  eq(chips.length, 11, "attention chip count");
  eq(chips.map((chip) => chip.getAttribute("data-key")),
    expectedKeys.map((key) => "attention:" + key), "attention data keys");
  eq(chips.map((chip) => chip.textContent), expectedLabels, "attention English labels");
  eq(chips.map((chip) => chip.getAttribute("data-tone")), expectedTones, "attention chip tones");
  const focusKeys = chips.map((chip) => chip.getAttribute("data-focus-key"));
  eq(new Set(focusKeys).size, 11, "attention focus keys are unique");
  for (const key of focusKeys) {
    check(typeof key === "string" && key !== "", "attention focus key non-empty");
  }

  const nowBadge = document.querySelector('[data-view="now"] .badge');
  check(Boolean(nowBadge), "Now badge exists");
  eq(nowBadge.textContent, "11", "badge count");
  eq(nowBadge.getAttribute("aria-label"), "11 attention items", "badge label");
  eq(nowBadge.getAttribute("data-tone"), "critical", "badge critical tone");
  eq(nowMod.nowView.key, "now", "nowView key");
  eq(nowMod.nowView.label, "Now", "nowView label");
  eq(nowMod.nowView.badge(null), null, "badge without model");
  eq(nowMod.nowView.badge({ attention: [] }), null, "badge without attention");
  eq(nowMod.nowView.badge({ attention: "bad" }), null, "badge malformed attention");
  eq(nowMod.nowView.badge({ attention: [{ tone: "warn" }] }),
    { text: "1", label: "1 attention items", tone: "warn" }, "warn badge");

  const need = document.querySelector("#needs article.need");
  check(Boolean(need), "needs card rendered");
  eq(need.querySelector(".need-question").textContent, "Ship <b>now</b>?", "question raw text");
  eq(need.querySelector(".need-context").textContent, "Raw <img src=x>", "context raw text");
  eq(need.querySelector("b"), null, "raw question has no markup");
  eq(need.querySelector("img"), null, "raw context has no markup");

  i18n.setLocale("zh");
  await h.flush();
  const zhChips = Array.from(document.querySelectorAll(".banner .chip"));
  eq(zhChips.map((chip) => chip.textContent), [
    "1 个待定事项等你处理",
    "2 个合并列车断枝或失败",
    "合并列车 app paused：已暂停",
    "合并列车 app runner 有 2 个合并段失败",
    "1 个单元已退回",
    "1 个单元已下车",
    "1 个单元超过平时 5 倍",
    "1 个会话没有遥测",
    "1 条异常没有接收者",
    "1 条异常超过一天未结",
    "1 条搁置的通知变化",
  ], "attention Chinese labels");
  eq(document.querySelector(".banner strong").textContent, "等你处理", "Chinese banner title");
  eq(document.querySelector('[data-view="now"] .badge').getAttribute("aria-label"),
    "11 项需要关注", "Chinese badge label");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese keys in banner fixture");

  i18n.setLocale("en");
  await h.flush();
  const beforeSearch = h.location.search;
  const beforeHistory = h.history.calls.length;
  const beforeCalls = h.calls.length;
  const beforeStorage = storageSnapshot(h);
  const flowBefore = document.querySelector(".flow");
  document.querySelector('[data-key="attention:needs"]').click();
  await h.flush();
  eq(h.location.search, beforeSearch, "same-view click keeps URL");
  eq(h.history.calls.length, beforeHistory, "same-view click does not push history");
  eq(h.calls.length, beforeCalls, "same-view click makes no request");
  eq(storageSnapshot(h), beforeStorage, "same-view click keeps storage");
  check(document.querySelector(".flow") === flowBefore, "same-view click keeps flow panel");
  eq(document.activeElement && document.activeElement.id, "needs", "same-view click focuses anchor");

  const spyCalls = [];
  const spyCtx = {
    ...h.nowCtx,
    ui: patch.createUiStore(),
    navigate(view, anchor, options) { spyCalls.push([view, anchor, options]); },
  };
  const spyBlocks = nowMod.nowView.blocks(h.nowModel, spyCtx);
  eq(spyBlocks.map((block) => block.key), ["banner", "needs", "flow"], "WI2 block keys");
  const spyBanner = spyBlocks.find((block) => block.key === "banner").build();
  const pageHref = window.location.href;
  const spyStorage = storageSnapshot(h);
  const spyRequests = h.calls.length;
  spyBanner.querySelector('[data-key="attention:unassigned"]').click();
  eq(spyCalls[0], ["audit", "anomalies", { keepUrl: true }], "cross-view navigate call");
  spyBanner.querySelector('[data-key="attention:needs"]').click();
  eq(spyCalls[1], ["now", "needs", { keepUrl: true }], "same-view navigate call");
  eq(window.location.href, pageHref, "spy navigation keeps page URL");
  eq(storageSnapshot(h), spyStorage, "spy navigation keeps storage");
  eq(h.calls.length, spyRequests, "spy navigation makes no request");
  await h.cleanup();
`)
	})

	t.Run("no attention summary and last landing", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
  eq(banner.getAttribute("aria-label"), "Attention", "good banner label");
  check(Boolean(banner.querySelector("svg.icon-check")), "good banner icon");
  eq(banner.querySelector("strong").textContent, "Nothing needs you", "good banner title");
  eq(banner.querySelectorAll(".chip").length, 0, "good banner has no chips");
  const note = banner.querySelector(".banner-note");
  eq(note.textContent,
    "2 in progress · 1 in review · 1 ready to land · last landing 30m ago",
    "good banner summary");
  const lastTime = note.querySelector("time");
  check(Boolean(lastTime), "last landing uses a time element");
  eq(lastTime.getAttribute("datetime"), "2026-12-20T11:30:00.000Z", "last landing datetime");
  eq(lastTime.textContent, "30m ago", "last landing relative text");
  eq(lastTime.getAttribute("title"), ui.absTime(Date.parse("2026-12-20T11:30:00Z")),
    "last landing full title");
  eq(document.querySelector('[data-view="now"] .badge'), null, "no badge without attention");
  await h.cleanup();

  const empty = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"] }),
    }),
  });
  empty.create({ views: nowViews(empty) }).start();
  await empty.flush();
  const emptyBanner = document.querySelector(".banner");
  eq(emptyBanner.getAttribute("data-tone"), "good", "empty banner tone");
  eq(emptyBanner.querySelector("strong").textContent, "Nothing needs you", "empty banner title");
  eq(emptyBanner.querySelector(".banner-note").textContent, "no unit is moving", "empty banner summary");
  eq(emptyBanner.querySelector(".banner-note time"), null, "empty banner has no last landing");
  await empty.cleanup();

  const malformed = {
    attention: [null, "bad"], needs: null, stageCounts: { "in-progress": "bad" },
    finishedUnits: "bad", now: Date.now(),
  };
  const malformedBanner = nowMod.nowView.blocks(malformed, {
    ui: patch.createUiStore(), locale: "en", navigate() {},
  }).find((block) => block.key === "banner").build();
  eq(malformedBanner.getAttribute("data-tone"), "good", "malformed banner tone");
  eq(malformedBanner.querySelector(".banner-note").textContent, "no unit is moving",
    "malformed banner summary");
`)
	})
}

// TestRedesignNowNeeds covers the Needs you panel, full cards, folded rows,
// pagination, refresh and language preservation of open state.
func TestRedesignNowNeeds(t *testing.T) {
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
  let dashboardReads = 0;
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        dashboardReads += 1;
        if (dashboardReads === 1) return jsonResponse(200, raw);
        const updated = {
          ...raw,
          waiting: raw.waiting.map((entry, index) => index === 0
            ? { ...entry, question: "Question 0 after refresh" }
            : entry),
        };
        return jsonResponse(200, updated);
      }
      if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  eq(h.dashboardCalls().length, 1, "initial dashboard read");
  eq(h.nowModel.ctx.single, false, "multi-project needs fixture");
  eq(h.nowModel.needs.length, 15, "model needs count");

  const panel = document.getElementById("needs");
  check(Boolean(panel), "needs panel exists");
  check(panel.tagName === "SECTION", "needs panel is a section");
  check(panel.classList.contains("panel-needs") && panel.classList.contains("now-block"),
    "needs panel classes");
  check(panel.querySelector("h2").textContent.includes("Needs you"), "needs heading");
  eq(panel.querySelector(".panel-head .count").textContent, "15", "needs count");
  eq(panel.querySelector(".panel-aside").textContent,
    "Answer in any session; the session records your decision.", "needs aside");

  const articles = Array.from(panel.querySelectorAll("article.need"));
  eq(articles.length, 3, "first three needs open");
  eq(articles[0].getAttribute("data-focus-key"), "need:example/app:500", "open need focus key");
  eq(articles[0].getAttribute("data-render-key"), "need:example/app:500", "open need render key");
  eq(articles[0].querySelector(".need-head .tag").textContent, "Decision needed", "need kind tag");
  eq(articles[0].querySelector(".need-head .project").textContent, "example/app",
    "multi-project badge");
  const time0 = articles[0].querySelector(".need-head time");
  check(Boolean(time0), "need waiting time element");
  eq(time0.textContent, "waiting 3h", "need waiting duration");
  eq(time0.getAttribute("datetime"), "2026-12-20T09:00:00.000Z", "need waiting datetime");
  eq(time0.getAttribute("title"), ui.absTime(Date.parse("2026-12-20T09:00:00Z")),
    "need waiting full title");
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
  const blockLink = dds0[2].querySelector("a.ref");
  check(Boolean(blockLink), "blocked item link");
  eq(blockLink.getAttribute("data-focus-key"), "need-blocks:need:example/app:500",
    "blocked item focus key");
  eq(blockLink.getAttribute("href"), "https://github.com/example/app/issues/19",
    "blocked item href");
  eq(blockLink.getAttribute("aria-label"), "example/app#19 Held unit", "blocked item label");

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

  const pagerNode = panel.querySelector(".pager");
  check(Boolean(pagerNode), "needs pager exists");
  let restRows = Array.from(pagerNode.querySelectorAll("details.disclosure"));
  eq(restRows.length, 10, "first page of folded needs");
  eq(restRows.map((row) => row.getAttribute("data-state-key")),
    Array.from({ length: 10 }, (_, index) => "need:example/app:" + (503 + index)),
    "first page need keys");
  const more = pagerNode.querySelector(".pager-more");
  check(Boolean(more), "needs pager more control");
  eq(more.getAttribute("data-focus-key"), "pager:needs", "pager focus key");
  check(more.textContent.includes("Show 2 more"), "pager more label");
  check(more.textContent.includes("2 not shown"), "pager remaining count");

  const firstRest = restRows[0];
  eq(firstRest.getAttribute("data-render-key"), "disclosure:need:example/app:503",
    "folded disclosure render key");
  const summary0 = firstRest.querySelector("summary");
  check(summary0.classList.contains("disclosure-toggle")
    && summary0.classList.contains("group-toggle"), "folded summary classes");
  eq(summary0.getAttribute("data-focus-key"), "disclosure:need:example/app:503",
    "folded summary focus key");
  eq(summary0.getAttribute("aria-expanded"), "false", "folded summary collapsed state");
  check(Boolean(summary0.getAttribute("aria-controls")), "folded summary controls body");
  eq(firstRest.querySelector(".disclosure-body").id, summary0.getAttribute("aria-controls"),
    "folded controls points to body");
  eq(firstRest.querySelector(".need-head .tag").textContent, "Decision needed",
    "folded kind tag");
  eq(firstRest.querySelector(".need-head .project").textContent, "example/app",
    "folded project badge");
  const line0 = firstRest.querySelector(".need-line");
  check(line0.textContent.length <= 120 && line0.textContent.endsWith("…"),
    "folded question truncated");
  eq(line0.getAttribute("title"), raw.waiting[3].question, "folded question full title");
  eq(firstRest.querySelector(".need-folded"), null, "closed folded body is lazy");

  more.click();
  await h.flush();
  restRows = Array.from(panel.querySelectorAll(".pager details.disclosure"));
  eq(restRows.length, 12, "second page shows all folded needs");
  eq(panel.querySelector(".pager-more"), null, "pager control removed after all shown");
  eq(h.nowCtx.ui.get("pager:needs", 0), 12, "pager state stored");

  const details505 = panel.querySelector('details[data-state-key="need:example/app:505"]');
  check(Boolean(details505), "folded need 505 exists");
  const summary505 = details505.querySelector("summary");
  summary505.click();
  details505.dispatchEvent(new Event("toggle"));
  await h.flush();
  check(details505.open, "folded need opens on click");
  eq(summary505.getAttribute("aria-expanded"), "true", "folded summary expanded state");
  check(Boolean(details505.querySelector(".need-folded")), "folded body built on open");
  check(details505.textContent.includes("Question 5"), "folded body question");
  check(details505.textContent.includes("Context 5"), "folded body context");
  check(details505.textContent.includes("Recommendation 5"), "folded body recommendation");
  eq(h.nowCtx.ui.get("need:example/app:505", false), true, "open state stored");
  summary505.focus();
  eq(document.activeElement.getAttribute("data-focus-key"),
    "disclosure:need:example/app:505", "summary focused before refresh");

  await h.advance(5000);
  await h.flush();
  check(h.dashboardCalls().length >= 2, "refresh fetched dashboard");
  const refreshed = document.getElementById("needs");
  eq(refreshed.querySelector("article.need h3.need-question").textContent,
    "Question 0 after refresh", "refreshed question rendered");
  eq(refreshed.querySelectorAll(".pager details.disclosure").length, 12,
    "pager count kept after refresh");
  eq(refreshed.querySelector(".pager-more"), null, "pager control stays gone after refresh");
  const refreshed505 = refreshed.querySelector('details[data-state-key="need:example/app:505"]');
  check(refreshed505 && refreshed505.open, "open state kept after refresh");
  check(Boolean(refreshed505.querySelector(".need-folded")), "open body kept after refresh");
  eq(h.nowCtx.ui.get("pager:needs", 0), 12, "pager ui state kept after refresh");
  eq(h.nowCtx.ui.get("need:example/app:505", false), true, "open ui state kept after refresh");
  eq(document.activeElement.getAttribute("data-focus-key"),
    "disclosure:need:example/app:505", "focus kept after refresh");

  const callsBeforeLocale = h.calls.length;
  const searchBeforeLocale = h.location.search;
  const historyBeforeLocale = h.history.calls.length;
  i18n.setLocale("zh");
  await h.flush();
  eq(h.calls.length, callsBeforeLocale, "language switch makes no request");
  eq(h.location.search, searchBeforeLocale, "language switch keeps URL");
  eq(h.history.calls.length, historyBeforeLocale, "language switch keeps history");
  const zhPanel = document.getElementById("needs");
  check(zhPanel.querySelector("h2").textContent.includes("等你处理"), "Chinese needs heading");
  eq(zhPanel.querySelector(".panel-aside").textContent,
    "在任意一个会话里答复，由会话登记你的决定。", "Chinese needs aside");
  eq(zhPanel.querySelectorAll("article.need").length, 3, "Chinese open needs count");
  eq(zhPanel.querySelector("article.need .tag").textContent, "需要决定", "Chinese kind tag");
  eq(zhPanel.querySelector("article.need .project").textContent, "example/app",
    "Chinese project badge raw");
  eq(zhPanel.querySelector("article.need h3.need-question").textContent,
    "Question 0 after refresh", "Chinese question raw");
  check(zhPanel.querySelector("article.need .need-head time").textContent.startsWith("已等 "),
    "Chinese waiting duration");
  eq(Array.from(zhPanel.querySelector("article.need dl.need-fields").querySelectorAll("dt"))
    .map((node) => node.textContent), ["选项", "建议", "提出人"], "Chinese field labels");
  eq(zhPanel.querySelectorAll(".pager details.disclosure").length, 12,
    "Chinese pager count kept");
  const zh505 = zhPanel.querySelector('details[data-state-key="need:example/app:505"]');
  check(zh505 && zh505.open, "Chinese open state kept");
  check(zh505.querySelector(".need-folded"), "Chinese expanded body kept");
  check(zh505.textContent.includes("Question 5"), "Chinese folded question raw");
  check(zh505.textContent.includes("选项"), "Chinese folded body labels");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese keys in needs fixture");
  eq(document.activeElement.getAttribute("data-focus-key"),
    "disclosure:need:example/app:505", "focus kept across language switch");

  const singleModel = {
    ...h.nowModel,
    ctx: { single: true, now: h.nowModel.now },
    needs: [h.nowModel.needs[0]],
  };
  const singleUi = patch.createUiStore();
  const singleBlocks = nowMod.nowView.blocks(singleModel, { ui: singleUi, locale: "en" });
  const singlePanel = singleBlocks.find((block) => block.key === "needs").build();
  eq(singlePanel.getAttribute("data-render-key"), "panel:needs", "direct panel render key");
  eq(singlePanel.querySelector(".need-head .project"), null, "single project hides badge");
  const noNeeds = nowMod.nowView.blocks({ ...singleModel, needs: [] },
    { ui: singleUi, locale: "en" });
  eq(noNeeds.find((block) => block.key === "needs").build(), null, "empty needs block returns null");
  i18n.setLocale("en");
  await h.cleanup();
`)
}

// TestRedesignNowFlow covers the five-cell flow strip, its notes and warnings,
// the Landed today boundary, empty/malformed data and Work Board navigation.
func TestRedesignNowFlow(t *testing.T) {
	t.Run("five cells notes warnings landed today and click", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
    { project: "example/app", item: { id: 10, kind: "unit", title: "Today landed",
      issue: "example/app#10", status: "Landed" }, ended_at: "2026-12-20T00:05:00Z" },
    { project: "example/app", item: { id: 11, kind: "unit", title: "Yesterday landed",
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
  eq(h.nowModel.landedToday, 1, "landed today local-date boundary");
  eq(h.nowModel.finishedUnits.length, 3, "finished units exclude finished tasks");

  const flow = document.querySelector(".flow");
  check(Boolean(flow), "flow strip exists");
  eq(flow.tagName, "SECTION", "flow strip is a section");
  check(flow.classList.contains("now-block"), "flow strip now-block");
  eq(flow.getAttribute("aria-label"), "Unit flow", "flow strip label");
  const cells = Array.from(flow.querySelectorAll(".flow-cell"));
  eq(cells.length, 5, "five flow cells");
  eq(cells.map((cell) => cell.getAttribute("data-stage")),
    ["queued", "in-progress", "in-review", "ready", "done"], "flow stages");
  eq(cells.map((cell) => cell.getAttribute("data-key")),
    ["flow:queued", "flow:in-progress", "flow:in-review", "flow:ready", "flow:done"],
    "flow data keys");
  eq(cells.map((cell) => cell.getAttribute("data-focus-key")),
    ["flow:queued", "flow:in-progress", "flow:in-review", "flow:ready", "flow:done"],
    "flow focus keys");
  eq(cells.map((cell) => cell.querySelector(".flow-count").textContent),
    ["2", "2", "1", "3", "1"], "flow counts");
  eq(cells.map((cell) => cell.querySelector(".flow-label").textContent),
    ["Queued", "In progress", "In review", "Ready to land", "Landed today"],
    "flow labels");
  eq(cells.map((cell) => cell.querySelector(".flow-note").textContent), [
    "1 ready · 1 waiting on dependencies · 1 on a decision",
    "1 returned · 1 running long",
    "waiting up to 1h",
    "1 on the train · 1 approved · 1 unboarded",
    "3 units finished in 7 days",
  ], "flow notes");
  eq(cells.map((cell) => cell.getAttribute("data-tone")),
    [null, "warn", null, "warn", null], "flow warning tones");
  check(cells[1].querySelector(".flow-note svg.icon-alert"), "in-progress warning icon");
  check(cells[3].querySelector(".flow-note svg.icon-alert"), "ready warning icon");
  check(!cells[0].querySelector(".flow-note svg.icon-alert"), "queued has no warning icon");
  check(!cells[2].querySelector(".flow-note svg.icon-alert"), "review has no warning icon");
  check(!cells[4].querySelector(".flow-note svg.icon-alert"), "done has no warning icon");
  const arrows = Array.from(flow.querySelectorAll(".flow-arrow"));
  eq(arrows.length, 4, "flow arrows");
  for (const arrow of arrows) {
    eq(arrow.getAttribute("aria-hidden"), "true", "arrow aria-hidden");
    check(Boolean(arrow.querySelector("svg.icon-chevron")), "arrow chevron");
  }

  const calls = [];
  const directFlow = nowMod.nowView.blocks(h.nowModel, {
    ui: patch.createUiStore(), locale: "en", navigate(...args) { calls.push(args); },
  }).find((block) => block.key === "flow").build();
  const directCells = Array.from(directFlow.querySelectorAll(".flow-cell"));
  for (const cell of directCells) cell.click();
  eq(calls.length, 5, "every flow cell navigates");
  for (let index = 0; index < 5; index += 1) {
    eq(calls[index], ["work", "board"], "flow navigate call " + index);
  }

  const beforeCalls = h.calls.length;
  const beforeHistory = h.history.calls.length;
  cells[0].click();
  await h.flush();
  eq(h.history.calls.length, beforeHistory + 1, "flow click pushes Work URL");
  check(h.history.calls[h.history.calls.length - 1].includes("view=work"), "flow URL view");
  check(h.location.search.includes("view=work"), "flow location view");
  check(Boolean(document.querySelector(".fixture-view")), "Work view rendered");
  check(Boolean(document.getElementById("board")), "Work Board anchor rendered");
  eq(document.querySelector('[data-view="work"]').getAttribute("aria-current"), "page",
    "Work nav current");
  eq(h.calls.length, beforeCalls, "flow navigation makes no request");
  await h.cleanup();
`)
	})

	t.Run("empty longest and malformed flow data", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
  eq(Array.from(emptyFlow.querySelectorAll(".flow-note")).map((node) => node.textContent), [
    "Nothing queued", "Nothing in progress", "Nothing in review", "Nothing ready",
    "0 units finished in 7 days",
  ], "empty flow notes");
  eq(Array.from(emptyFlow.querySelectorAll(".flow-cell")).map((cell) => cell.getAttribute("data-tone")),
    [null, null, null, null, null], "empty flow no warnings");
  eq(emptyFlow.querySelector("svg.icon-alert"), null, "empty flow has no alert icon");
  await empty.cleanup();

  const testUi = patch.createUiStore();
  const normal = {
    now: 1765000000000, ctx: { single: false }, attention: [], needs: [],
    units: [
      { stage: "in-progress", status: "In progress", elapsed: 900, warn: false, long: false },
      { stage: "queued", status: "Dispatched", ready: true, pending: [] },
      { stage: "queued", status: "Dispatched", ready: false, pending: [{ kind: "pending" }],
        blocked: [{ kind: "pending" }] },
      { stage: "ready", status: "Approved" },
    ],
    finishedUnits: [], landedToday: 0, stageCounts: { "in-progress": 1, ready: 1 },
  };
  const normalFlow = nowMod.nowView.blocks(normal, {
    ui: testUi, locale: "en", navigate() {},
  }).find((block) => block.key === "flow").build();
  eq(normalFlow.querySelector('[data-stage="queued"] .flow-note').textContent,
    "1 ready · 1 waiting on dependencies · 1 on a decision", "queued note branches");
  eq(normalFlow.querySelector('[data-stage="in-progress"] .flow-note').textContent,
    "longest 15m", "longest elapsed note");
  eq(normalFlow.querySelector('[data-stage="in-review"] .flow-note').textContent,
    "Nothing in review", "review empty note");
  eq(normalFlow.querySelector('[data-stage="ready"] .flow-note').textContent,
    "1 approved", "ready note branch");
  eq(normalFlow.querySelector('[data-stage="done"] .flow-note').textContent,
    "0 units finished in 7 days", "done empty note");

  let threw = false;
  let emptyBlocks;
  try {
    emptyBlocks = nowMod.nowView.blocks({}, { ui: testUi, locale: "en", navigate() {} });
  } catch (error) {
    threw = true;
    check(false, "empty model threw: " + error);
  }
  if (!threw) {
    eq(emptyBlocks.map((block) => block.key), ["banner", "needs", "flow"], "empty model blocks");
    eq(emptyBlocks[0].build().querySelector(".banner-note").textContent,
      "no unit is moving", "empty model banner");
    eq(emptyBlocks[1].build(), null, "empty model needs");
    eq(Array.from(emptyBlocks[2].build().querySelectorAll(".flow-count"))
      .map((node) => node.textContent), ["0", "0", "0", "0", "0"], "empty model counts");
  }

  const weird = {
    now: 1765000000000, ctx: { single: false }, attention: "bad", needs: {},
    stageCounts: "bad",
    units: [
      null, "bad",
      { stage: "queued", ready: true, pending: "bad" },
      { stage: "in-progress", status: "In progress", elapsed: "bad", warn: false, long: false },
      { stage: "ready", status: "Unboarded", warn: true },
    ],
    finishedUnits: [null, "bad", { item: { status: "Completed" } }],
    landedToday: "bad",
  };
  let weirdThrew = false;
  let weirdBlocks;
  try {
    weirdBlocks = nowMod.nowView.blocks(weird, { ui: testUi, locale: "en", navigate() {} });
  } catch (error) {
    weirdThrew = true;
    check(false, "malformed model threw: " + error);
  }
  if (!weirdThrew) {
    eq(weirdBlocks[0].build().querySelector(".banner-note").textContent,
      "no unit is moving", "malformed banner safe");
    eq(weirdBlocks[1].build(), null, "malformed needs null");
    const weirdFlow = weirdBlocks[2].build();
    eq(Array.from(weirdFlow.querySelectorAll(".flow-count")).map((node) => node.textContent),
      ["1", "1", "0", "1", "0"], "malformed flow counts");
    eq(weirdFlow.querySelector('[data-stage="queued"] .flow-note').textContent,
      "1 ready · 0 waiting on dependencies", "malformed pending safe");
    eq(weirdFlow.querySelector('[data-stage="in-progress"] .flow-note').textContent,
      "longest —", "malformed elapsed safe");
    eq(weirdFlow.querySelector('[data-stage="ready"] .flow-note').textContent,
      "1 unboarded", "malformed ready note");
    eq(weirdFlow.querySelector('[data-stage="ready"]').getAttribute("data-tone"),
      "warn", "malformed ready warning");
    eq(weirdFlow.querySelector('[data-stage="done"] .flow-note').textContent,
      "1 unit finished in 7 days", "malformed finished plural");
  }
`)
	})
}
