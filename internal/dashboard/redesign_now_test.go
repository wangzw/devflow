package dashboard

import (
	"context"
	"os"
	"path/filepath"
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
  eq(blockedRow.querySelector(".detail-list li").textContent,
    "#17 Unit seventeen In progress · waiting for Unit 17 to land",
    "dependency carries the explanation the service gives");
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
  const scopedLink = scopedBlocked.querySelector("a.ref");
  eq(scopedLink.textContent, "web#17", "scoped cross-project blocked label keeps repo");
  eq(scopedLink.querySelector(".ref-repo").textContent, "web", "scoped cross-project repo span");
  check(scopedLink.getAttribute("aria-label").includes("example/web#17 Unit seventeen"),
    "scoped cross-project full issue label");
  eq(scopedLink.getAttribute("href"), "https://github.com/example/web/issues/17",
    "scoped cross-project link href");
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
  const longFlag = Array.from(row.querySelectorAll(".urow-title .tag"))
    .find((node) => node.querySelector("svg.icon-clock"));
  check(Boolean(longFlag), "long flag carries the clock icon");
  eq(longFlag ? longFlag.textContent : "", "5× usual", "long flag short label");
  eq(longFlag ? longFlag.getAttribute("data-tone") : "", "warn", "long flag tone");
  eq(longFlag ? longFlag.getAttribute("title") : "", "Unusually long (5× usual)", "long flag tooltip");
  eq(longFlag ? longFlag.getAttribute("role") : "", "img", "long flag role");
  eq(longFlag ? longFlag.getAttribute("aria-label") : "", "Unusually long (5× usual)",
    "long flag accessible name");
  check(!row.textContent.includes("Unusually long"), "long flag full phrase not visible");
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
  eq(row.getAttribute("data-mode"), "task", "task row mode");
  eq(row.getAttribute("data-render-key"), "unit:example/app:110", "task row render key");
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
  check(row.querySelector(".task-badge a.ref"), "task marker link");
  check(row.textContent.includes("task #9"), "task marker text");
  check(row.querySelector(".urow-status .pill").textContent.includes("Dispatched"), "task unit status");
  check(row.querySelector(".urow-session").textContent.includes("engineer"), "task unit session");
  eq(row.querySelector(".urow-blocked"), null, "blocked task unit has no explanation text");
  check(!row.querySelector(".urow-time .elapsed"), "blocked row omits meter");
  eq(row.querySelector(".urow-ref a.ref").getAttribute("data-focus-key"),
    "task-unit-issue:example/app:110", "task unit issue focus key");
  const taskLong = Array.from(row.querySelectorAll(".urow-title .tag"))
    .find((node) => node.querySelector("svg.icon-clock"));
  eq(taskLong ? taskLong.textContent : "", "5× usual", "task unit long flag short label");
  eq(taskLong ? taskLong.getAttribute("title") : "", "Unusually long (5× usual)",
    "task unit long flag tooltip");
  eq(taskLong ? taskLong.getAttribute("aria-label") : "", "Unusually long (5× usual)",
    "task unit long flag accessible name");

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
  check(!doneRow.textContent.includes("5× usual"), "finished unit no long cue");
  eq(doneRow.querySelector(".urow-title svg.icon-clock"), null, "finished unit no long cue icon");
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
  const zhLong = Array.from(mod.unitRow(unit, view, "flight").querySelectorAll(".urow-title .tag"))
    .find((node) => node.querySelector("svg.icon-clock"));
  eq(zhLong ? [zhLong.textContent, zhLong.getAttribute("title"), zhLong.getAttribute("aria-label")] : [],
    ["超过平时 5 倍", "用时超过平时 5 倍", "用时超过平时 5 倍"], "zh long flag label, tooltip and name");
  check(mod.unitRow({ ...unit, item: { ...unit.item, title: "" }, session: "", waits: [], pending: [] },
    view, "flight").classList.contains("urow"), "zh empty title row");
  check(mod.unitRow({ ...unit, stage: "queued", status: "Dispatched", ready: true, pending: [], blocked: [] },
    view, "queue").classList.contains("urow"), "zh ready queue row");
  check(mod.unitRow({ ...unit, stage: "queued", status: "Dispatched", ready: false },
    view, "queue").querySelector(".waits-for"), "zh blocked queue row");
  const zhDecision = mod.waitsFor({ ...unit, deps: [], pending: [unit.pending[0]] }, view);
  eq(Array.from(zhDecision.children).map((node) => node.textContent), ["要等", "1 个决定"],
    "zh decision-only waitsFor");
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

	t.Run("dependency states the page does not know stay as sent", func(t *testing.T) {
		ctx := openRedesignModelTestPage(t, "UTC")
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
  eq(document.getElementById("needs").getAttribute("data-focus-key"), "section:needs",
    "same-view click sets anchor focus key");

  const spyCalls = [];
  const spyCtx = {
    ...h.nowCtx,
    ui: patch.createUiStore(),
    navigate(view, anchor, options) { spyCalls.push([view, anchor, options]); },
  };
  const spyBlocks = nowMod.nowView.blocks(h.nowModel, spyCtx);
  eq(spyBlocks.map((block) => block.key),
    ["banner", "needs", "flow", "flight", "tasks", "queue", "sessions", "trains", "anomalies", "activity"], "WI2 and WI3 block keys");
  const spyBanner = spyBlocks.find((block) => block.key === "banner").build();
  const pageHref = window.location.href;
  const spyStorage = storageSnapshot(h);
  const spyRequests = h.calls.length;
  spyBanner.querySelector('[data-key="attention:unassigned"]').click();
  eq(spyCalls[0], ["audit", "anomalies", null], "cross-view navigate call");
  spyBanner.querySelector('[data-key="attention:needs"]').click();
  eq(spyCalls[1], ["now", "needs", null], "same-view navigate call");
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
    eq(emptyBlocks.map((block) => block.key),
      ["banner", "needs", "flow", "flight", "tasks", "queue", "sessions", "trains", "anomalies", "activity"], "empty model blocks");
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

// TestRedesignNowFlight covers the In flight filtering, ordering, paging,
// elapsed meters, blocked waiting rows, expansion and navigation.
func TestRedesignNowFlight(t *testing.T) {
	t.Run("sorting paging meters waits and expansion", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
  check(panelNode.tagName === "SECTION", "flight is a section");
  check(panelNode.classList.contains("now-block"), "flight now-block");
  check(panelNode.querySelector("h2").textContent.includes("In flight"), "flight heading");
  eq(panelNode.querySelector(".panel-head .count").textContent, "44", "flight count");
  const head = panelNode.querySelector(".urow-head");
  check(Boolean(head), "flight table head");
  eq(head.getAttribute("data-mode"), "flight", "flight table head mode");
  eq(head.getAttribute("aria-hidden"), "true", "flight table head aria-hidden");
  eq(Array.from(head.querySelectorAll("span")).map((node) => node.textContent),
    ["", "Unit", "", "Status", "Session", "Time in status"], "flight table labels");

  let rows = Array.from(panelNode.querySelectorAll(".urow[data-mode='flight']"));
  eq(rows.length, 15, "flight first page");
  eq(rows.slice(0, 7).map((row) => row.getAttribute("data-unit")), [
    "example/app:2", "example/app:1", "example/app:3", "example/app:4",
    "example/app:7", "example/app:5", "example/app:6",
  ], "flight sorting");

  const row2 = panelNode.querySelector(".urow[data-unit='example/app:2']");
  eq(row2.getAttribute("data-tone"), "warn", "long row tone");
  const row2Long = row2.querySelector(".urow-title svg.icon-clock");
  check(Boolean(row2Long), "long clock icon");
  const row2Tag = row2Long ? row2Long.closest(".tag") : null;
  eq(row2Tag ? [row2Tag.textContent, row2Tag.getAttribute("aria-label"), row2Tag.getAttribute("title")] : [],
    ["5× usual", "Unusually long (5× usual)", "Unusually long (5× usual)"], "long flag label, name and tooltip");
  eq(row2.querySelector(".elapsed-value").textContent, "5m", "long elapsed value");
  check(row2.querySelector(".elapsed-usual").textContent.includes("usual 1m"), "long usual text");
  const meter = row2.querySelector(".meter");
  check(Boolean(meter), "long elapsed meter");
  eq(meter.getAttribute("role"), "img", "meter role");
  eq(meter.getAttribute("aria-label"), "5m in this status, usually 1m (5.0× usual)",
    "meter aria label");

  const row1 = panelNode.querySelector(".urow[data-unit='example/app:1']");
  eq(row1.getAttribute("data-tone"), "warn", "returned row tone");
  const returnedPill = row1.querySelector(".urow-status .pill");
  eq(returnedPill.getAttribute("data-tone"), "warn", "returned pill tone");
  check(returnedPill.querySelector("svg.icon-alert"), "returned alert icon");

  const row7 = panelNode.querySelector(".urow[data-unit='example/app:7']");
  eq(row7.getAttribute("data-tone"), "", "blocked normal row tone");
  const waits = row7.querySelector(".urow-time .waits-for");
  check(Boolean(waits), "blocked row waiting targets");
  eq(waits.querySelectorAll(".dep").length, 2, "waiting targets capped at two");
  check(waits.textContent.includes("+1"), "waiting target remainder");
  const pendingTag = waits.querySelector(".tag");
  check(Boolean(pendingTag), "pending decision tag");
  eq(pendingTag.getAttribute("data-tone"), "critical", "pending decision tone");
  check(pendingTag.textContent.includes("a decision"), "pending decision label");
  eq(row7.querySelector(".urow-time .elapsed"), null, "blocked row hides elapsed meter");

  let more = panelNode.querySelector(".pager-more");
  check(Boolean(more), "flight pager control");
  eq(more.getAttribute("data-focus-key"), "pager:flight", "flight pager focus key");
  check(more.textContent.includes("Show 25 more"), "flight pager step label");
  check(more.textContent.includes("29 not shown"), "flight pager remainder");
  more.click();
  await h.flush();
  rows = Array.from(panelNode.querySelectorAll(".urow[data-mode='flight']"));
  eq(rows.length, 40, "flight second page");
  more = panelNode.querySelector(".pager-more");
  check(Boolean(more), "flight pager control after second page");
  check(more.textContent.includes("Show 4 more"), "flight last pager step");
  check(more.textContent.includes("4 not shown"), "flight last pager remainder");
  more.click();
  await h.flush();
  eq(panelNode.querySelectorAll(".urow[data-mode='flight']").length, 44, "flight all rows");
  eq(panelNode.querySelector(".pager-more"), null, "flight pager removed at end");
  eq(h.nowCtx.ui.get("pager:flight", 0), 44, "flight pager state");

  const aside = panelNode.querySelector(".panel-aside");
  check(Boolean(aside), "flight overflow aside");
  check(aside.textContent.includes("units that need a look come first"), "flight aside note");
  const boardButton = aside.querySelector('[data-key="flight:open-board"]');
  check(Boolean(boardButton), "flight Board button");
  check(boardButton.textContent.includes("Board"), "flight Board label");

  const toggle7 = panelNode.querySelector(".urow[data-unit='example/app:7'] .row-toggle");
  eq(toggle7.tagName, "BUTTON", "unit toggle is a button");
  eq(toggle7.getAttribute("aria-expanded"), "false", "unit row starts closed");
  toggle7.click();
  await h.flush();
  const row7Live = panelNode.querySelector(".urow[data-unit='example/app:7']");
  eq(row7Live.querySelector(".row-toggle").getAttribute("aria-expanded"), "true",
    "unit row opens");
  const detail = row7Live.querySelector(".urow-detail");
  check(detail && !detail.hidden, "unit detail visible");
  check(Boolean(detail.querySelector("dl.details")), "unit details built");
  check(detail.textContent.includes("Blocked by"), "blocked by details");
  eq(detail.querySelectorAll(".detail-list li").length, 3, "all dependency targets listed");
  check(detail.textContent.includes("Waiting for a decision"), "pending block detail");
  check(detail.querySelector(".wait-line").textContent.includes("Blocked work"),
    "open wait work title");
  const unblocks = detail.querySelector(".ref-list");
  check(Boolean(unblocks), "unblocks list");
  eq(unblocks.querySelectorAll(".ref").length, 24, "unblocks capped at 24");
  check(unblocks.textContent.includes("and 2 more"), "unblocks remainder");

  const row5 = panelNode.querySelector(".urow[data-unit='example/app:5']");
  const link = row5.querySelector(".urow-ref a.ref");
  check(Boolean(link), "unit issue link");
  link.addEventListener("click", (event) => event.preventDefault());
  link.click();
  await h.flush();
  eq(row5.querySelector(".row-toggle").getAttribute("aria-expanded"), "false",
    "issue link does not toggle row");
  row5.querySelector(".urow-title").click();
  await h.flush();
  eq(row5.querySelector(".row-toggle").getAttribute("aria-expanded"), "true",
    "row line toggles detail");

  panelNode.querySelector(".urow[data-unit='example/app:7'] .row-toggle").focus();
  await h.advance(5000);
  await h.flush();
  check(h.dashboardCalls().length >= 2, "flight refresh requested");
  const refreshed = document.getElementById("flight");
  eq(refreshed.querySelectorAll(".urow[data-mode='flight']").length, 44,
    "flight pager kept after refresh");
  const refreshed7 = refreshed.querySelector(".urow[data-unit='example/app:7']");
  eq(refreshed7.querySelector(".row-toggle").getAttribute("aria-expanded"), "true",
    "unit open kept after refresh");
  check(!refreshed7.querySelector(".urow-detail").hidden, "unit detail visible after refresh");
  eq(h.nowCtx.ui.get("pager:flight", 0), 44, "flight pager ui kept");
  eq(document.activeElement.getAttribute("data-focus-key"), "unit:example/app:7",
    "unit focus kept after refresh");

  const beforeCalls = h.calls.length;
  const beforeHistory = h.history.calls.length;
  document.querySelector('[data-key="flight:open-board"]').click();
  await h.flush();
  eq(h.history.calls.length, beforeHistory + 1, "Board click updates history");
  check(h.history.calls[h.history.calls.length - 1].includes("view=work"), "Board URL view");
  check(h.location.search.includes("view=work"), "Board location view");
  check(Boolean(document.querySelector(".fixture-view")), "Board renders Work");
  check(Boolean(document.getElementById("board")), "Board anchor rendered");
  eq(h.calls.length, beforeCalls, "Board click makes no request");
  await h.cleanup();
`)
	})

	t.Run("empty flight", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
  eq(panelNode.querySelector(".urow-head"), null, "empty flight has no table head");
  eq(panelNode.querySelector(".panel-aside"), null, "empty flight has no aside");
  eq(panelNode.querySelector(".pager"), null, "empty flight has no pager");
  await h.cleanup();
`)
	})

	t.Run("cross-project references stay inside the reference column", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		for _, width := range []int{1440, 820, 360} {
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
				t.Fatalf("emulate viewport %d: %v", width, err)
			}
			evaluateRedesignNowKernelChecks(t, ctx, `
  const viewport = window.innerWidth;
  const longRepo = "acme/data-pipeline-with-a-very-long-repository-name";
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const taskUnit = mkUnit(longRepo, 2583, "In progress", { status_at: at(300) });
  const raw = baseRaw({
    projects: ["example/app", longRepo],
    active: {
      tasks: [{
        project: longRepo,
        item: { id: 2580, kind: "task", title: "Pipeline task", issue: longRepo + "#2580", status: "In progress" },
        owner: "architect",
        waits: [],
        units: [taskUnit],
        all_units: [taskUnit],
        total_units: 1,
        landed_units: 0,
      }],
      units: [
        mkUnit(longRepo, 2581, "In progress", { status_at: at(600) }),
        mkUnit(longRepo, 2582, "Dispatched", { status_at: at(600) }),
      ],
    },
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  eq(document.getElementById("content").getAttribute("data-single"), "false",
    "all-projects content is multi-project at " + viewport);
  const taskToggle = document.querySelector("#tasks .task .row-toggle");
  taskToggle.click();
  await h.flush();
  const cells = Array.from(document.querySelectorAll("#content .urow .urow-ref"));
  eq(cells.map((cell) => cell.closest(".urow").getAttribute("data-mode")).sort(),
    ["flight", "flight", "queue", "task"], "reference cells of every row mode at " + viewport);
  for (const cell of cells) {
    const row = cell.closest(".urow");
    const label = row.getAttribute("data-mode") + " " + row.getAttribute("data-unit") + " at " + viewport;
    const box = cell.getBoundingClientRect();
    const anchor = cell.querySelector(".ref");
    const number = Array.from(anchor.childNodes).find((node) => node.nodeType === 3 && node.nodeValue.startsWith("#"));
    check(Boolean(number), "issue number text of " + label);
    const range = document.createRange();
    range.selectNodeContents(number);
    const numberBox = range.getBoundingClientRect();
    check(numberBox.width > 0, "issue number visible for " + label);
    check(anchor.getBoundingClientRect().right <= box.right + 0.5,
      "reference ends inside its column for " + label + ": " + anchor.getBoundingClientRect().right + " > " + box.right);
    check(numberBox.right <= box.right + 0.5,
      "issue number ends inside its column for " + label + ": " + numberBox.right + " > " + box.right);
    const repo = anchor.querySelector(".ref-repo");
    check(repo && repo.scrollWidth > repo.clientWidth, "long repository name is shortened for " + label);
    const title = row.querySelector(".urow-title").getBoundingClientRect();
    check(title.left >= anchor.getBoundingClientRect().right,
      "title starts after the reference for " + label + ": " + title.left + " < " + anchor.getBoundingClientRect().right);
  }
  await h.cleanup();
`)
		}
	})
}

// TestRedesignNowTasks covers task summary cards, progress details, paging,
// expansion rows, root rows, refreshes, localization and Open plan.
func TestRedesignNowTasks(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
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
  eq(h.nowModel.tasks.length, 15, "task count");
  eq(h.nowModel.rootUnits.length, 2, "active root unit count");

  const panel = document.getElementById("tasks");
  check(Boolean(panel), "tasks panel exists");
  check(panel.tagName === "SECTION", "tasks is a section");
  check(panel.classList.contains("now-block"), "tasks now-block");
  check(panel.querySelector("h2").textContent.includes("Tasks"), "tasks heading");
  eq(panel.querySelector(".panel-head .count").textContent, "15", "tasks panel count");
  const openPlan = panel.querySelector('[data-key="tasks:open-work"]');
  check(Boolean(openPlan), "Open plan button exists");
  check(openPlan.textContent.includes("Open plan"), "Open plan label");

  let rows = Array.from(panel.querySelectorAll("article.task"));
  eq(rows.length, 6, "tasks first page");
  eq(rows.map((row) => row.getAttribute("data-render-key")), [
    "task:example/app:3", "task:example/app:9",
    "task:example/web:200", "task:example/web:201",
    "task:example/web:202", "task:example/web:203",
  ], "tasks sorting");

  const blankRow = rows[0];
  eq(blankRow.querySelector(".task-title").textContent, "Untitled task", "empty task title");
  eq(blankRow.querySelector(".task-owner").textContent, "no owner", "missing owner label");
  eq(blankRow.querySelector(".project"), null, "task row carries its project in repo#N, no badge");
  eq(blankRow.querySelector(".task-head a.ref").getAttribute("aria-label"),
    "example/app#3", "task issue label");
  eq(blankRow.querySelector(".task-breakdown").textContent, "No units", "empty task breakdown");
  eq(blankRow.querySelector(".task-landed").textContent, "0 / 0 landed", "empty task landed");
  eq(blankRow.querySelector(".task-status-breakdown"), null, "empty task no unit status");
  eq(Array.from(blankRow.querySelector(".task-foot").children).map((node) => node.textContent),
    ["No units"], "empty task foot");
  eq(blankRow.querySelector(".task-steps"), null, "empty task no steps");

  const specialRow = rows[1];
  eq(specialRow.querySelector(".task-head a.ref").getAttribute("aria-label"),
    "example/app#9 Special task", "special issue label");
  eq(specialRow.querySelector(".task-title").textContent, "Special task", "special title");
  eq(specialRow.querySelector(".task-owner").textContent, "owner architect", "task owner");
  eq(specialRow.querySelector(".project"), null, "special task row has no project badge");
  const specialToggle = specialRow.querySelector('[data-state-key="task:example/app:9"]');
  eq(specialToggle.tagName, "BUTTON", "task toggle button");
  eq(specialToggle.getAttribute("aria-expanded"), "false", "special task starts closed");
  eq(specialToggle.getAttribute("data-focus-key"), "task:example/app:9", "task toggle focus key");
  const specialBodyId = specialToggle.getAttribute("aria-controls");
  check(Boolean(specialBodyId), "task toggle controls body");
  const specialBodyInitial = specialRow.querySelector(".task-body");
  check(specialBodyInitial && specialBodyInitial.id === specialBodyId && specialBodyInitial.hidden,
    "closed task body hidden");
  eq(specialBodyInitial.querySelectorAll(".urow").length, 0, "closed task body lazy");

  const breakdown = "2 done · 2 ready to land · 1 in review · 1 in progress · 2 queued · 1 other · 1 withdrawn";
  const expectedLabel = breakdown + "; 2 of 10 landed";
  eq(specialRow.querySelector(".task-foot .task-breakdown").textContent, breakdown,
    "task breakdown text");
  const bar = specialRow.querySelector(".task-progress .progress");
  check(Boolean(bar), "task progress bar");
  eq(bar.getAttribute("role"), "img", "task progress role");
  eq(bar.getAttribute("aria-label"), expectedLabel, "task progress aria label");
  eq(bar.getAttribute("title"), expectedLabel, "task progress title");
  eq(bar.querySelectorAll(".progress-seg").length, 7, "task progress segments");
  eq(specialRow.querySelector(".task-progress .task-landed").textContent,
    "2 / 10 landed", "task landed text");
  eq(specialRow.querySelector(".task-progress .task-landed strong").textContent,
    "2", "task landed strong");
  eq(specialRow.querySelector(".task-status-breakdown"), null,
    "task row omits duplicate status line");
  eq(Array.from(specialRow.querySelector(".task-foot").children).map((node) => node.textContent),
    [breakdown, "2 dependency steps to go"], "task foot has no blocked count");
  const steps = specialRow.querySelector(".task-steps");
  check(Boolean(steps), "task steps node");
  eq(steps.textContent, "2 dependency steps to go", "task steps text");
  eq(steps.getAttribute("title"),
    "Longest chain of unmet dependencies behind the units that are moving now",
    "task steps title");
  const taskWaits = specialRow.querySelector(".task-waits");
  check(Boolean(taskWaits), "task waits container");
  eq(taskWaits.querySelectorAll(".wait-line").length, 1, "task wait line count");
  check(taskWaits.textContent.includes("Special task")
    && taskWaits.textContent.includes("task wait reason")
    && taskWaits.textContent.includes("architect"), "task wait line content");

  let more = panel.querySelector(".pager-more");
  check(Boolean(more), "tasks pager control");
  eq(more.getAttribute("data-focus-key"), "pager:tasks", "tasks pager focus key");
  check(more.textContent.includes("Show 10 more"), "tasks pager step label");
  check(more.textContent.includes("10 not shown"), "tasks pager remainder");
  more.click();
  await h.flush();
  rows = Array.from(panel.querySelectorAll("article.task"));
  eq(rows.length, 16, "tasks second page");
  eq(rows.slice(14).map((row) => row.getAttribute("data-render-key")),
    ["task:example/web:212", "task:root"], "tasks last rows");
  eq(panel.querySelector(".pager-more"), null, "tasks pager removed at end");
  eq(h.nowCtx.ui.get("pager:tasks", 0), 16, "tasks pager state");

  const rootRow = rows[15];
  check(rootRow.classList.contains("task-root"), "root row class");
  eq(rootRow.getAttribute("data-render-key"), "task:root", "root row key");
  eq(rootRow.querySelector(".task-title").textContent, "Units without a task", "root title");
  check(rootRow.querySelector(".task-head").textContent.includes("2 open"), "root open text");
  const rootBar = rootRow.querySelector(".task-progress .progress");
  eq(rootBar.getAttribute("aria-label"), "1 in progress · 1 queued", "root progress label");
  eq(rootBar.getAttribute("title"), "1 in progress · 1 queued", "root progress title");
  eq(rootRow.querySelector(".task-breakdown").textContent, "1 in progress · 1 queued",
    "root breakdown");
  eq(rootRow.querySelector(".task-status-breakdown"), null,
    "root row omits duplicate status line");
  eq(Array.from(rootRow.querySelector(".task-foot").children).map((node) => node.textContent),
    ["1 in progress · 1 queued"], "root foot has no blocked count");
  eq(rootRow.querySelector(".task-landed"), null, "root row has no landed text");
  eq(rootRow.querySelector('[data-state-key="task:root"]').getAttribute("aria-expanded"),
    "false", "root row starts closed");

  const specialLive = panel.querySelector('[data-render-key="task:example/app:9"]');
  specialLive.querySelector('[data-state-key="task:example/app:9"]').click();
  await h.flush();
  eq(specialLive.querySelector('[data-state-key="task:example/app:9"]').getAttribute("aria-expanded"),
    "true", "special task opens");
  const specialBody = specialLive.querySelector(".task-body");
  check(!specialBody.hidden, "special task body visible");
  eq(specialBody.querySelectorAll(".urow.urow-compact").length, 10, "all task units rendered");
  eq(Array.from(specialBody.querySelectorAll(".urow")).map((row) => row.getAttribute("data-render-key")),
    Array.from({ length: 10 }, (_, index) => "unit:example/app:" + (91 + index)),
    "task all units order");
  check(specialBody.textContent.includes("Withdrawn"), "withdrawn unit listed");
  check(specialBody.textContent.includes("Completed"), "completed unit listed");
  check(specialBody.textContent.includes("Landed"), "landed unit listed");
  check(Boolean(specialBody.querySelector(".task-marker")), "task unit marker");
  eq(h.nowCtx.ui.get("task:example/app:9", false), true, "special open state stored");

  const rootLive = panel.querySelector('[data-render-key="task:root"]');
  rootLive.querySelector('[data-state-key="task:root"]').click();
  await h.flush();
  eq(rootLive.querySelector('[data-state-key="task:root"]').getAttribute("aria-expanded"),
    "true", "root row opens");
  const rootBody = rootLive.querySelector(".task-body");
  check(!rootBody.hidden, "root body visible");
  eq(Array.from(rootBody.querySelectorAll(".urow")).map((row) => row.getAttribute("data-render-key")),
    ["unit:example/app:50", "unit:example/app:51", "unit:example/app:52", "unit:example/app:53"],
    "root merged units sorted and deduped");
  eq(rootBody.querySelector('[data-render-key="unit:example/app:54"]'), null,
    "task-owned finished unit excluded from root");
  eq(rootBody.querySelectorAll('[data-render-key="unit:example/app:51"]').length, 1,
    "duplicate root unit deduped");
  const finishedRoot = rootBody.querySelector('[data-render-key="unit:example/app:52"]');
  check(Boolean(finishedRoot.querySelector(".urow-time time")), "finished root unit relative time");
  eq(finishedRoot.querySelector(".wait-line"), null, "finished root unit no waits");
  eq(Array.from(rootBody.querySelectorAll('[data-render-key="unit:example/app:50"] .urow-time .waits-for > *'))
    .map((node) => node.textContent), ["after", "a decision"], "active blocked root unit reads after a decision");
  check(!rootBody.textContent.includes("root decision"), "root unit decision text stays in the unit details");

  const blankLive = panel.querySelector('[data-render-key="task:example/app:3"]');
  const blankToggle = blankLive.querySelector('[data-state-key="task:example/app:3"]');
  eq(blankToggle.getAttribute("aria-expanded"), "false", "blank task starts closed");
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
  eq(blankLive.querySelector(".task-body").hidden, false, "blank task body visible");
  check(blankLive.querySelector(".task-body .empty").textContent.includes("No units"),
    "empty task body message");

  document.querySelector('[data-state-key="task:example/app:9"]').focus();
  await h.advance(5000);
  await h.flush();
  check(h.dashboardCalls().length >= 2, "tasks refresh requested");
  const refreshed = document.getElementById("tasks");
  eq(refreshed.querySelectorAll("article.task").length, 16, "tasks rows kept after refresh");
  eq(refreshed.querySelector('[data-state-key="task:example/app:9"]').getAttribute("aria-expanded"),
    "true", "special task open kept after refresh");
  eq(refreshed.querySelector('[data-state-key="task:root"]').getAttribute("aria-expanded"),
    "true", "root open kept after refresh");
  eq(refreshed.querySelector('[data-render-key="task:example/app:9"] .task-body').hidden,
    false, "special body kept visible after refresh");
  eq(refreshed.querySelector('[data-render-key="task:root"] .task-body').hidden,
    false, "root body kept visible after refresh");
  eq(h.nowCtx.ui.get("pager:tasks", 0), 16, "tasks pager ui kept");
  eq(h.nowCtx.ui.get("task:example/app:9", false), true, "task ui kept");
  eq(h.nowCtx.ui.get("task:root", false), true, "root ui kept");
  eq(document.activeElement.getAttribute("data-focus-key"), "task:example/app:9",
    "task focus kept after refresh");

  const callsBeforeLocale = h.calls.length;
  const searchBeforeLocale = h.location.search;
  const historyBeforeLocale = h.history.calls.length;
  i18n.setLocale("zh");
  await h.flush();
  eq(h.calls.length, callsBeforeLocale, "task locale switch makes no request");
  eq(h.location.search, searchBeforeLocale, "task locale switch keeps URL");
  eq(h.history.calls.length, historyBeforeLocale, "task locale switch keeps history");
  const zhPanel = document.getElementById("tasks");
  check(zhPanel.querySelector("h2").textContent.includes("任务"), "Chinese tasks heading");
  eq(zhPanel.querySelectorAll("article.task").length, 16, "Chinese tasks rows kept");
  eq(zhPanel.querySelector('[data-state-key="task:example/app:9"]').getAttribute("aria-expanded"),
    "true", "Chinese special task open");
  eq(zhPanel.querySelector('[data-state-key="task:root"]').getAttribute("aria-expanded"),
    "true", "Chinese root open");
  eq(zhPanel.querySelector('[data-render-key="task:example/app:9"] .task-body').hidden,
    false, "Chinese special body visible");
  eq(zhPanel.querySelector('[data-render-key="task:root"] .task-body').hidden,
    false, "Chinese root body visible");
  eq(h.nowCtx.ui.get("pager:tasks", 0), 16, "Chinese tasks pager kept");
  check(zhPanel.querySelector('[data-render-key="task:example/app:9"] .task-breakdown')
    .textContent.startsWith("2 已结束"), "Chinese task breakdown");
  const zhLabel = zhPanel.querySelector('[data-render-key="task:example/app:9"] .task-breakdown').textContent +
    "；10 个里 2 个已落地";
  const zhBar = zhPanel.querySelector('[data-render-key="task:example/app:9"] .task-progress .progress');
  eq([zhBar.getAttribute("aria-label"), zhBar.getAttribute("title")], [zhLabel, zhLabel],
    "Chinese progress label joins its parts with a full-width semicolon");
  check(zhPanel.querySelector('[data-render-key="task:example/app:9"] .wait-line')
    .textContent.includes("Special task"), "Chinese wait work title raw");
  eq(document.activeElement.getAttribute("data-focus-key"), "task:example/app:9",
    "task focus kept across language switch");
  i18n.setLocale("en");
  await h.flush();

  const callsBeforePlan = h.calls.length;
  const historyBeforePlan = h.history.calls.length;
  document.querySelector('[data-key="tasks:open-work"]').click();
  await h.flush();
  eq(h.history.calls.length, historyBeforePlan + 1, "Open plan updates history");
  const planUrl = h.history.calls[h.history.calls.length - 1];
  check(planUrl.includes("view=work") && planUrl.includes("layout=plan"), "Open plan URL");
  check(h.location.search.includes("view=work") && h.location.search.includes("layout=plan"),
    "Open plan location");
  check(Boolean(document.getElementById("plan")), "Plan anchor rendered");
  eq(h.calls.length, callsBeforePlan, "Open plan makes no request");
  await h.cleanup();
`)

	t.Run("root row beyond the visible page updates the hidden count", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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

// TestRedesignNowUpNext covers the queued groups, dependency ranks, impact
// ordering, Later disclosure, paging, state preservation and empty/malformed data.
func TestRedesignNowUpNext(t *testing.T) {
	t.Run("groups ordering later disclosure paging and state", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
  eq(h.nowModel.units.filter((unit) => unit.stage === "queued").length, 40, "queued model count");
  const modelLater = h.nowModel.units.filter((unit) => unit.stage === "queued" && !unit.ready && unit.rank >= 2);
  eq(modelLater.length, 22, "later model count");
  eq(Math.max(...modelLater.map((unit) => unit.rank)), 21, "maximum later rank");

  const panel = document.getElementById("queue");
  check(Boolean(panel), "queue panel exists");
  check(panel.tagName === "SECTION", "queue is a section");
  check(panel.classList.contains("now-block"), "queue now-block");
  check(panel.querySelector("h2").textContent.includes("Up next"), "queue heading");
  eq(panel.querySelector(".panel-head .count").textContent, "40", "queue panel count");
  eq(panel.querySelector(".panel-aside").textContent,
    "Queued units, in the order their dependencies allow", "queue aside");

  const titles = Array.from(panel.querySelectorAll("h3.group-title"));
  eq(titles.length, 2, "visible group titles initially");
  check(titles[0].textContent.includes("Ready to start")
    && titles[0].querySelector(".count").textContent === "10"
    && titles[0].textContent.includes("nothing in the way, most unblocking first"),
    "ready group title");
  check(titles[1].textContent.includes("Next")
    && titles[1].querySelector(".count").textContent === "8"
    && titles[1].textContent.includes("waiting only on units that are moving now"),
    "next group title");

  let readyPager = panel.querySelector('[data-render-key="pager:queue:ready"]');
  check(Boolean(readyPager), "ready pager exists");
  let readyRows = Array.from(readyPager.querySelectorAll(".urow[data-mode='queue']"));
  eq(readyRows.length, 8, "ready first page");
  eq(readyRows.map((row) => row.getAttribute("data-unit")), [
    "example/app:101", "example/app:100", "example/app:102", "example/app:103",
    "example/app:104", "example/app:105", "example/app:106", "example/app:107",
  ], "ready ordering");
  const readyTag = readyRows[0].querySelector(".urow-deps .tag");
  check(Boolean(readyTag), "ready tag exists");
  eq(readyTag.getAttribute("data-tone"), "good", "ready tag tone");
  check(Boolean(readyTag.querySelector("svg.icon-check")), "ready check icon");
  check(readyTag.textContent.includes("ready to start"), "ready tag label");
  eq(readyRows[0].querySelector(".urow-unblocks").textContent, "unblocks 3", "ready unblocks 3");
  eq(readyRows[1].querySelector(".urow-unblocks").textContent, "unblocks 2", "ready unblocks 2");
  eq(readyRows[2].querySelector(".urow-unblocks").textContent, "unblocks 1", "ready unblocks 1");
  eq(readyRows[3].querySelector(".urow-unblocks").textContent, "", "ready unblocks zero omitted");

  let readyMore = readyPager.querySelector(".pager-more");
  check(Boolean(readyMore), "ready pager control");
  eq(readyMore.getAttribute("data-focus-key"), "pager:queue:ready", "ready pager focus key");
  check(readyMore.textContent.includes("Show 2 more"), "ready pager step label");
  check(readyMore.textContent.includes("2 not shown"), "ready pager remainder");
  readyMore.click();
  await h.flush();
  readyPager = panel.querySelector('[data-render-key="pager:queue:ready"]');
  readyRows = Array.from(readyPager.querySelectorAll(".urow[data-mode='queue']"));
  eq(readyRows.length, 10, "ready second page");
  eq(readyRows.slice(-2).map((row) => row.getAttribute("data-unit")),
    ["example/app:108", "example/app:109"], "ready end order");
  eq(readyPager.querySelector(".pager-more"), null, "ready pager gone");
  eq(h.nowCtx.ui.get("pager:queue:ready", 0), 10, "ready pager state");

  const nextPager = panel.querySelector('[data-render-key="pager:queue:next"]');
  check(Boolean(nextPager), "next pager exists");
  const nextRows = Array.from(nextPager.querySelectorAll(".urow[data-mode='queue']"));
  eq(nextRows.length, 8, "next group rows");
  eq(nextRows.map((row) => row.getAttribute("data-unit")), [
    "example/app:144", "example/app:141", "example/web:110", "example/app:111",
    "example/app:112", "example/app:142", "example/app:143", "example/app:145",
  ], "next ordering");
  eq(nextPager.querySelector(".pager-more"), null, "next group fits on one page");

  const row144 = nextRows[0];
  eq(row144.querySelector(".urow-unblocks").textContent, "unblocks 2", "next unblocks 2");
  const dep144 = row144.querySelector(".urow-deps .dep");
  check(Boolean(dep144), "next row dependency chip");
  eq(dep144.getAttribute("title"), "Unit 100 — Dispatched", "dependency chip title");
  check(dep144.querySelector("a.ref").textContent.includes("app#100"), "multi-project dependency label");
  const row141 = nextRows[1];
  eq(row141.querySelector(".urow-unblocks").textContent, "unblocks 1", "next unblocks 1");
  const row110 = nextRows[2];
  const dep110 = row110.querySelector(".urow-deps .dep");
  check(Boolean(dep110), "cross-project dependency chip");
  eq(dep110.getAttribute("title"), "Unit 100 — Dispatched", "cross-project dependency title");
  const row111 = nextRows[3];
  const missingDep = row111.querySelector(".urow-deps .dep");
  check(Boolean(missingDep), "missing-target dependency chip");
  eq(missingDep.getAttribute("title"), "Missing target — In progress", "missing target title");
  eq(missingDep.getAttribute("data-stage"), "outside", "missing target stage");
  const row112 = nextRows[4];
  const pendingOnly = row112.querySelector(".urow-deps .waits-for");
  check(Boolean(pendingOnly), "pending-only waiting tag");
  eq(pendingOnly.querySelectorAll(".dep").length, 0, "pending-only has no dependency links");
  check(pendingOnly.querySelector(".tag").textContent.includes("a decision"), "pending-only tag text");
  eq(pendingOnly.querySelector(".tag").getAttribute("data-tone"), "critical", "pending-only tag tone");

  const later = panel.querySelector('details.disclosure[data-state-key="queue:later"]');
  check(Boolean(later), "Later disclosure exists");
  eq(later.open, false, "Later starts closed");
  const laterSummary = later.querySelector("summary");
  eq(laterSummary.getAttribute("data-focus-key"), "disclosure:queue:later", "Later summary focus key");
  check(laterSummary.textContent.includes("Later")
    && laterSummary.textContent.includes("22")
    && laterSummary.textContent.includes("2 to 21 dependency steps away"), "Later summary text");
  eq(later.querySelector(".pager"), null, "Later body lazy while closed");

  laterSummary.click();
  later.dispatchEvent(new Event("toggle"));
  await h.flush();
  const laterLive = panel.querySelector('details[data-state-key="queue:later"]');
  check(laterLive.open, "Later opens");
  eq(h.nowCtx.ui.get("queue:later", false), true, "Later state stored");
  let laterPager = laterLive.querySelector('[data-render-key="pager:queue:later"]');
  check(Boolean(laterPager), "Later pager exists");
  let laterRows = Array.from(laterPager.querySelectorAll(".urow[data-mode='queue']"));
  eq(laterRows.length, 20, "Later first page");
  eq(laterRows.slice(0, 5).map((row) => row.getAttribute("data-unit")), [
    "example/app:201", "example/app:202", "example/app:203",
    "example/app:204", "example/app:205",
  ], "Later ordering");
  let laterMore = laterPager.querySelector(".pager-more");
  check(Boolean(laterMore), "Later pager control");
  eq(laterMore.getAttribute("data-focus-key"), "pager:queue:later", "Later pager focus key");
  check(laterMore.textContent.includes("Show 2 more"), "Later pager step label");
  check(laterMore.textContent.includes("2 not shown"), "Later pager remainder");
  laterMore.click();
  await h.flush();
  laterPager = laterLive.querySelector('[data-render-key="pager:queue:later"]');
  laterRows = Array.from(laterPager.querySelectorAll(".urow[data-mode='queue']"));
  eq(laterRows.length, 22, "Later second page");
  eq(laterRows.slice(-2).map((row) => row.getAttribute("data-unit")),
    ["example/app:221", "example/app:222"], "Later end order");
  eq(laterLive.querySelector(".pager-more"), null, "Later pager gone");
  eq(h.nowCtx.ui.get("pager:queue:later", 0), 22, "Later pager state");

  row111.querySelector(".row-toggle").click();
  await h.flush();
  eq(row111.querySelector(".row-toggle").getAttribute("aria-expanded"), "true",
    "queue row opens");
  const detail111 = row111.querySelector(".urow-detail");
  check(detail111 && !detail111.hidden && detail111.querySelector("dl.details"),
    "queue row detail built");
  check(detail111.textContent.includes("Blocked by")
    && detail111.textContent.includes("Missing target"), "queue detail blocked target");

  panel.querySelector('details[data-state-key="queue:later"] summary').focus();
  await h.advance(5000);
  await h.flush();
  check(h.dashboardCalls().length >= 2, "queue refresh requested");
  const refreshed = document.getElementById("queue");
  eq(refreshed.querySelectorAll('[data-render-key="pager:queue:ready"] .urow').length, 10,
    "ready pager kept after refresh");
  eq(refreshed.querySelectorAll('[data-render-key="pager:queue:next"] .urow').length, 8,
    "next rows kept after refresh");
  const refreshedLater = refreshed.querySelector('details[data-state-key="queue:later"]');
  check(refreshedLater && refreshedLater.open, "Later open kept after refresh");
  eq(refreshedLater.querySelectorAll(".urow").length, 22, "Later rows kept after refresh");
  eq(refreshed.querySelector(".pager-more"), null, "pagers stay complete after refresh");
  eq(h.nowCtx.ui.get("pager:queue:ready", 0), 10, "ready pager ui kept");
  eq(h.nowCtx.ui.get("pager:queue:later", 0), 22, "Later pager ui kept");
  eq(h.nowCtx.ui.get("queue:later", false), true, "Later ui kept");
  eq(document.activeElement.getAttribute("data-focus-key"), "disclosure:queue:later",
    "Later focus kept after refresh");

  const callsBeforeLocale = h.calls.length;
  const searchBeforeLocale = h.location.search;
  const historyBeforeLocale = h.history.calls.length;
  i18n.setLocale("zh");
  await h.flush();
  eq(h.calls.length, callsBeforeLocale, "queue locale switch makes no request");
  eq(h.location.search, searchBeforeLocale, "queue locale switch keeps URL");
  eq(h.history.calls.length, historyBeforeLocale, "queue locale switch keeps history");
  const zh = document.getElementById("queue");
  check(zh.querySelector("h2").textContent.includes("接下来"), "Chinese Up next heading");
  check(zh.querySelector(".panel-aside").textContent.includes("排队的单元"), "Chinese queue aside");
  const zhTitles = Array.from(zh.querySelectorAll("h3.group-title"));
  check(zhTitles[0].textContent.includes("可以开工"), "Chinese ready title");
  check(zhTitles[1].textContent.includes("下一步"), "Chinese next title");
  eq(zh.querySelectorAll('[data-render-key="pager:queue:ready"] .urow').length, 10,
    "Chinese ready rows kept");
  const zhLater = zh.querySelector('details[data-state-key="queue:later"]');
  check(zhLater && zhLater.open, "Chinese Later open kept");
  check(zhLater.querySelector("summary").textContent.includes("更靠后")
    && zhLater.querySelector("summary").textContent.includes("还差 2 到 21 步依赖"),
    "Chinese Later summary");
  eq(zhLater.querySelectorAll(".urow").length, 22, "Chinese Later rows kept");
  eq(document.activeElement.getAttribute("data-focus-key"), "disclosure:queue:later",
    "Later focus kept across language switch");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})

	t.Run("empty cycle missing target and malformed data", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
  const empty = makeHarness({
    responder: baseResponder({ raw: baseRaw({ projects: ["example/app"] }) }),
  });
  empty.create({ views: nowViews(empty) }).start();
  await empty.flush();
  const emptyQueue = document.getElementById("queue");
  eq(emptyQueue.querySelector(".panel-head .count").textContent, "0", "empty queue count");
  eq(emptyQueue.querySelector(".empty").textContent, "Nothing is queued.", "empty queue message");
  eq(emptyQueue.querySelector(".group-title"), null, "empty queue has no group titles");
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
  eq(cycleLater.open, false, "cycle Later starts closed");
  check(cycleLater.querySelector("summary").textContent.includes("2 dependency steps away"),
    "cycle Later summary exact two steps");
  cycleLater.querySelector("summary").click();
  cycleLater.dispatchEvent(new Event("toggle"));
  await cycle.flush();
  const cycleLaterLive = cycleQueue.querySelector('details[data-state-key="queue:later"]');
  eq(Array.from(cycleLaterLive.querySelectorAll(".urow")).map((row) => row.getAttribute("data-unit")),
    ["example/app:120"], "cycle remaining unit in Later");
  await cycle.cleanup();

  const testUi = patch.createUiStore();
  let malformedError = "";
  let malformedBlocks = [];
  try {
    const malformed = {
      ctx: { single: false }, now: 1765000000000,
      units: "bad", tasks: "bad", rootUnits: "bad", finishedUnits: "bad",
    };
    malformedBlocks = nowMod.nowView.blocks(malformed, {
      ui: testUi, locale: "en", navigate() {},
    });
  } catch (error) {
    malformedError = String(error);
  }
  eq(malformedError, "", "malformed model does not throw");
  if (malformedError === "") {
    eq(malformedBlocks.map((block) => block.key),
      ["banner", "needs", "flow", "flight", "tasks", "queue", "sessions", "trains", "anomalies", "activity"], "malformed block keys");
    eq(malformedBlocks.find((block) => block.key === "flight").build()
      .querySelector(".empty").textContent,
      "No unit is in progress, in review or ready to land.", "malformed flight empty");
    eq(malformedBlocks.find((block) => block.key === "tasks").build()
      .querySelector(".empty").textContent,
      "No open task.", "malformed tasks empty");
    eq(malformedBlocks.find((block) => block.key === "queue").build()
      .querySelector(".empty").textContent,
      "Nothing is queued.", "malformed queue empty");
  }

  let weirdError = "";
  try {
    const weird = {
      ctx: { single: false }, now: 1765000000000,
      units: [
        null, "bad",
        { stage: "queued", status: "Dispatched", ready: true, item: null, dependents: "bad" },
        { stage: "queued", status: "Dispatched", ready: false, rank: "bad",
          item: { id: 5, title: "" }, blocked: [{ kind: "pending", item: null, text: "x" }] },
        { stage: "in-progress", status: "In progress", item: null },
      ],
      tasks: [null, { project: "p", item: null, all: "bad", units: "bad", waits: "bad" }],
      rootUnits: null,
      finishedUnits: {},
    };
    const weirdBlocks = nowMod.nowView.blocks(weird, {
      ui: testUi, locale: "en", navigate() {},
    });
    for (const block of weirdBlocks) {
      if (block.key === "flight" || block.key === "tasks" || block.key === "queue") {
        block.build();
      }
    }
  } catch (error) {
    weirdError = String(error);
  }
  eq(weirdError, "", "malformed arrays do not throw");
`)
	})
}

// TestRedesignNowSessions covers session ordering, cards, optional fields,
// paging, Name registered details and state preservation.
func TestRedesignNowSessions(t *testing.T) {
	t.Run("cards paging details refresh and language", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const unitRef = (id, status) => ({
    project: "example/app",
    item: { id, kind: "unit", title: "Unit " + id, issue: "example/app#" + id, status },
  });
  const sessions = [
    { ...mkSession("quiet", {
      owner_units: [unitRef(41, "In progress")],
      last_recorded: at(-600), last_received: at(-120),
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
  const updated = {
    ...raw,
    sessions: raw.sessions.map((session) =>
      session.name === "quiet" ? { ...session, last_recorded: at(-30) } : session),
  };
  let dashboardReads = 0;
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        dashboardReads += 1;
        return jsonResponse(200, dashboardReads === 1 ? raw : updated);
      }
      if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  eq(h.nowModel.sessions.map((session) => session.name),
    ["engineer", "architect", "quiet", "lazy", "extra0", "extra1", "extra2", "extra3", "extra4"],
    "flagged sessions first then model order");

  const panel = document.getElementById("sessions");
  check(Boolean(panel), "sessions panel exists");
  check(panel.tagName === "SECTION", "sessions panel is a section");
  check(panel.classList.contains("panel-sessions") && panel.classList.contains("now-block"),
    "sessions panel classes");
  eq(panel.getAttribute("data-render-key"), "block:sessions", "sessions panel block key");
  check(panel.querySelector("h2").textContent.includes("Sessions"), "sessions heading");
  eq(panel.querySelector(".panel-head .count").textContent, "9", "sessions total count");
  const asideTag = panel.querySelector(".panel-aside .tag");
  check(Boolean(asideTag), "flagged aside tag exists");
  eq(asideTag.textContent, "2 flagged", "flagged aside text");
  eq(asideTag.getAttribute("data-tone"), "warn", "flagged aside tone");
  check(Boolean(asideTag.querySelector("svg.icon-alert")), "flagged aside alert icon");

  let cards = Array.from(panel.querySelectorAll("article.session"));
  eq(cards.length, 6, "first page shows six sessions");
  eq(cards.map((card) => card.querySelector(".session-name").textContent),
    ["engineer", "architect", "quiet", "lazy", "extra0", "extra1"], "session order on first page");
  eq(cards.map((card) => card.getAttribute("data-tone")),
    ["warn", "warn", "", "", "", ""], "session card tones");
  eq(cards.map((card) => card.getAttribute("data-render-key")),
    ["session:engineer", "session:architect", "session:quiet", "session:lazy",
      "session:extra0", "session:extra1"], "session card render keys");
  eq(cards.map((card) => card.querySelector("details").getAttribute("data-state-key")),
    cards.map((card) => card.getAttribute("data-render-key")), "session disclosure state keys");
  eq(cards.map((card) => card.querySelector("summary").getAttribute("data-focus-key")),
    ["disclosure:session:engineer", "disclosure:session:architect", "disclosure:session:quiet",
      "disclosure:session:lazy", "disclosure:session:extra0", "disclosure:session:extra1"],
    "session summary focus keys");
  check(cards.every((card) => card.querySelector("summary").getAttribute("aria-expanded") === "false"),
    "session summaries start collapsed");
  check(cards.every((card) => {
    const summary = card.querySelector("summary");
    const body = card.querySelector(".disclosure-body");
    return body && summary.getAttribute("aria-controls") === body.id;
  }), "session aria-controls points to body");

  const engineer = cards[0];
  const engineerHead = engineer.querySelector(".session-head");
  const engineerAlert = engineerHead.querySelector("svg.icon-alert");
  check(Boolean(engineerAlert), "flagged session alert icon");
  eq(engineerAlert.getAttribute("aria-label"), "Needs attention", "flagged alert label");
  eq(engineer.querySelector(".session-name").textContent, "engineer", "session name raw");
  eq(engineer.querySelector(".session-name").getAttribute("title"), "engineer", "session name title");
  const recordedTime = engineerHead.querySelector("time");
  check(Boolean(recordedTime), "recorded relative time element");
  eq(recordedTime.textContent, "5m ago", "recorded relative text");
  eq(recordedTime.getAttribute("datetime"), at(-300), "recorded datetime");
  eq(recordedTime.getAttribute("title"), ui.absTime(Date.parse(at(-300))), "recorded full title");
  check(engineerHead.textContent.includes("recorded 5m ago"), "recorded prefix");
  const engineerLoad = engineer.querySelector(".session-load");
  check(engineerLoad.textContent.includes("assignee of 3 · owner of 2"), "session load counts");
  eq(Array.from(engineerLoad.querySelectorAll(".session-status .pill")).map((node) => node.textContent),
    ["Returned", "In progress"], "status pills in stage order");
  eq(Array.from(engineerLoad.querySelectorAll(".session-status .nowrap")).map((node) => node.textContent),
    ["Returned1", "In progress2"], "status pill counts");
  const engineerMeta = engineer.querySelector(".session-meta");
  check(Boolean(engineerMeta), "engineer meta exists");
  eq(engineerMeta.textContent,
    "telemetry 1m ago · Last queried: 2m ago · Wake: peers", "engineer meta text");
  const metaTimes = Array.from(engineerMeta.querySelectorAll("time"));
  eq(metaTimes.map((node) => node.textContent), ["1m ago", "2m ago"], "meta relative times");
  eq(metaTimes.map((node) => node.getAttribute("datetime")), [at(-60), at(-120)], "meta datetimes");
  eq(metaTimes.map((node) => node.getAttribute("title")),
    [ui.absTime(Date.parse(at(-60))), ui.absTime(Date.parse(at(-120)))], "meta full titles");
  eq(Array.from(engineer.querySelectorAll(".session-flags .tag")).map((node) => node.textContent),
    ["1 open wait", "1 returned or unboarded"], "engineer reason tags");
  check(Array.from(engineer.querySelectorAll(".session-flags .tag"))
    .every((node) => node.getAttribute("data-tone") === "warn"), "reason tag tone");
  const engineerWait = engineer.querySelector(".session-waits .wait-line");
  check(Boolean(engineerWait), "engineer wait line exists");
  check(engineerWait.textContent.includes("Waiting for an answer from architect: Which env?"),
    "engineer wait phrase");
  check(engineerWait.textContent.includes("10m"), "engineer wait elapsed");

  const architect = cards[1];
  check(Boolean(architect.querySelector(".session-head svg.icon-alert")), "architect flagged alert");
  check(architect.querySelector(".session-head .dot") === null, "flagged architect has no status dot");
  check(architect.querySelector(".session-head").textContent.includes("recorded Never"),
    "architect recorded Never");
  eq(architect.querySelector(".session-load").textContent, "no open units", "architect load empty");
  const architectMeta = architect.querySelector(".session-meta");
  eq(architectMeta.textContent, "Last queried: Never · Wake: ineffective", "architect meta");
  eq(architectMeta.querySelectorAll("time").length, 0, "architect meta has no time elements");
  eq(Array.from(architect.querySelectorAll(".session-flags .tag")).map((node) => node.textContent),
    ["No telemetry received"], "architect reason tag");
  eq(architect.querySelector(".session-waits"), null, "architect has no waits");

  const quiet = cards[2];
  check(Boolean(quiet.querySelector(".session-head .dot.live")), "healthy session status dot");
  eq(quiet.querySelector(".session-head .dot").getAttribute("aria-hidden"), "true", "dot hidden");
  check(quiet.querySelector(".session-head").textContent.includes("recorded 10m ago"),
    "quiet recorded");
  check(quiet.querySelector(".session-load").textContent.includes("owner of 1"), "quiet load");
  eq(Array.from(quiet.querySelectorAll(".session-status .pill")).map((node) => node.textContent),
    ["In progress"], "quiet status pill");
  const quietMeta = quiet.querySelector(".session-meta");
  eq(quietMeta.textContent, "telemetry 2m ago", "quiet meta only telemetry");
  eq(quietMeta.textContent.includes("Last queried"), false, "quiet omits last queried");
  eq(quietMeta.textContent.includes("Wake"), false, "quiet omits wake");
  eq(quiet.querySelector(".session-flags"), null, "quiet has no flags");
  eq(quiet.querySelector(".session-waits"), null, "quiet has no waits");

  const lazy = cards[3];
  check(lazy.querySelector(".session-head").textContent.includes("recorded Never"), "lazy recorded Never");
  eq(lazy.querySelector(".session-load").textContent, "no open units", "lazy no open units");
  eq(lazy.querySelector(".session-meta").textContent, "telemetry 2m ago", "lazy invalid optional omitted");

  const pagerNode = panel.querySelector(".pager");
  const more = pagerNode.querySelector(".pager-more");
  check(Boolean(more), "sessions pager control exists");
  eq(more.getAttribute("data-focus-key"), "pager:sessions", "sessions pager focus key");
  check(more.textContent.includes("Show 3 more"), "sessions pager label");
  check(more.textContent.includes("3 not shown"), "sessions pager remainder");
  more.click();
  await h.flush();
  cards = Array.from(panel.querySelectorAll("article.session"));
  eq(cards.length, 9, "second page shows all sessions");
  eq(cards.slice(6).map((card) => card.getAttribute("data-key")),
    ["session:extra2", "session:extra3", "session:extra4"], "remaining session keys");
  eq(panel.querySelector(".pager-more"), null, "pager removed after all shown");
  eq(h.nowCtx.ui.get("pager:sessions", 0), 9, "session pager state stored");

  const engineerDetails = panel.querySelector('article[data-key="session:engineer"] details');
  const engineerSummary = engineerDetails.querySelector("summary");
  engineerSummary.click();
  engineerDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  check(engineerDetails.open, "session card opens");
  eq(engineerSummary.getAttribute("aria-expanded"), "true", "open session aria-expanded");
  const detailBody = engineerDetails.querySelector(".session-detail");
  check(Boolean(detailBody), "session detail body built on open");
  eq(detailBody.querySelector("dt").textContent, "Name registered", "session detail label");
  const registered = detailBody.querySelector("dd time");
  check(Boolean(registered), "Name registered uses time element");
  eq(registered.textContent, "2026-12-20 10:00:00 UTC+00:00", "Name registered full local time");
  eq(registered.getAttribute("datetime"), at(-7200), "Name registered datetime");
  eq(h.nowCtx.ui.get("session:engineer", false), true, "session open state stored");
  engineerSummary.focus();
  eq(document.activeElement.getAttribute("data-focus-key"),
    "disclosure:session:engineer", "session summary focused before refresh");

  await h.advance(5000);
  await h.flush();
  check(h.dashboardCalls().length >= 2, "refresh fetched dashboard");
  eq(document.getElementById("sessions").querySelectorAll("article.session").length, 9,
    "pager page kept after refresh");
  const refreshedEngineer = document.getElementById("sessions")
    .querySelector('article[data-key="session:engineer"] details');
  check(refreshedEngineer.open, "session open state kept after refresh");
  check(Boolean(refreshedEngineer.querySelector(".session-detail")), "session body kept after refresh");
  eq(document.getElementById("sessions").querySelector('article[data-key="session:quiet"] .session-head time')
    .textContent, "30s ago", "refreshed session content rendered");
  eq(document.activeElement.getAttribute("data-focus-key"),
    "disclosure:session:engineer", "session focus kept after refresh");
  eq(h.nowCtx.ui.get("pager:sessions", 0), 9, "pager state kept after refresh");
  eq(h.nowCtx.ui.get("session:engineer", false), true, "session ui state kept after refresh");

  const callsBeforeLocale = h.calls.length;
  const searchBeforeLocale = h.location.search;
  const historyBeforeLocale = h.history.calls.length;
  i18n.setLocale("zh");
  await h.flush();
  eq(h.calls.length, callsBeforeLocale, "session language switch makes no request");
  eq(h.location.search, searchBeforeLocale, "session language switch keeps URL");
  eq(h.history.calls.length, historyBeforeLocale, "session language switch keeps history");
  const zhPanel = document.getElementById("sessions");
  check(zhPanel.querySelector("h2").textContent.includes("会话"), "Chinese sessions heading");
  eq(zhPanel.querySelector(".panel-head .count").textContent, "9", "Chinese session count");
  eq(zhPanel.querySelector(".panel-aside .tag").textContent, "2 个需要关注", "Chinese flagged aside");
  const zhEngineer = zhPanel.querySelector('article[data-key="session:engineer"]');
  eq(zhEngineer.querySelector(".session-head svg.icon-alert").getAttribute("aria-label"),
    "需要关注", "Chinese alert label");
  check(zhEngineer.querySelector(".session-head").textContent.includes("最近登记 5 分钟前"),
    "Chinese recorded text");
  check(zhEngineer.querySelector(".session-load").textContent.includes(
    "作为 assignee 负责 3 个 · 作为 owner 负责 2 个"), "Chinese load text");
  eq(Array.from(zhEngineer.querySelectorAll(".session-status .pill")).map((node) => node.textContent),
    ["已退回", "进行中"], "Chinese status pills");
  eq(zhEngineer.querySelector(".session-meta").textContent,
    "遥测 1 分钟前 · 最近查询：2 分钟前 · 唤醒：peers", "Chinese meta text");
  eq(Array.from(zhEngineer.querySelectorAll(".session-flags .tag")).map((node) => node.textContent),
    ["1 条等待未结束", "1 个已退回或已下车"], "Chinese reason tags");
  check(zhEngineer.querySelector(".session-waits .wait-line").textContent.includes(
    "等 architect 答复：Which env?"), "Chinese wait phrase");
  const zhDetails = zhEngineer.querySelector("details");
  check(zhDetails.open && zhDetails.querySelector(".session-detail"), "Chinese open state kept");
  eq(zhDetails.querySelector("dt").textContent, "登记名字时间", "Chinese detail label");
  eq(zhDetails.querySelector("dd time").textContent, "2026-12-20 10:00:00 UTC+00:00",
    "Chinese detail full local time raw");
  eq(zhEngineer.querySelector(".session-flags").querySelectorAll(".tag").length, 2,
    "Chinese reason tag count");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese session keys");
  eq(document.activeElement.getAttribute("data-focus-key"),
    "disclosure:session:engineer", "Chinese focus kept");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})

	t.Run("recorded time aligns with the card edge", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		for _, width := range []int{1440, 820, 360} {
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
				t.Fatalf("emulate viewport %d: %v", width, err)
			}
			evaluateRedesignNowKernelChecks(t, ctx, `
  const viewport = window.innerWidth;
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const unitRef = (id, status) => ({
    project: "example/app",
    item: { id, kind: "unit", title: "Unit " + id, issue: "example/app#" + id, status },
  });
  const raw = baseRaw({
    projects: ["example/app"],
    sessions: [
      mkSession("engineer-3", {
        owner_units: [unitRef(1, "In progress"), unitRef(2, "In review"), unitRef(3, "Approved")],
        assignee_units: [unitRef(4, "Returned"), unitRef(5, "Dispatched")],
        waits: [{
          kind: "answer", waited_session: "architect-a", waited_item: null,
          reason: "Which environment should the preview use?", started_at: at(-600), work_item: null,
        }],
        last_recorded: at(-480), last_received: at(-60), last_queried_at: at(-120), wake: "peers",
      }),
      mkSession("architect-a", { last_recorded: at(-30), no_telemetry_received: true }),
      mkSession("q", { last_recorded: at(-7200), last_received: at(-60) }),
    ],
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const cards = Array.from(document.querySelectorAll("#sessions article.session"));
  eq(cards.length, 3, "three session cards at " + viewport);
  const edges = cards.map((card) => {
    const summary = card.querySelector("summary");
    const style = getComputedStyle(summary);
    const contentRight = summary.getBoundingClientRect().right - parseFloat(style.paddingRight)
      - parseFloat(style.borderRightWidth);
    const recorded = card.querySelector(".session-head > .muted").getBoundingClientRect();
    return { name: card.querySelector(".session-name").textContent, contentRight, recordedRight: recorded.right };
  });
  for (const edge of edges) {
    check(Math.abs(edge.recordedRight - edge.contentRight) <= 1,
      "recorded time of " + edge.name + " ends at the card content edge at " + viewport + ": " +
      edge.recordedRight + " vs " + edge.contentRight);
  }
  const rights = edges.map((edge) => edge.recordedRight);
  check(Math.max(...rights) - Math.min(...rights) <= 1,
    "recorded times share one right edge at " + viewport + ": " + JSON.stringify(rights));
  await h.cleanup();
`)
		}
	})

	t.Run("empty and duplicate session names", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
  eq(emptyPanel.querySelector(".pager"), null, "empty sessions have no pager");
  eq(emptyPanel.querySelector(".panel-aside"), null, "empty sessions have no aside");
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
  eq(dupCards.map((card) => card.querySelector("details").getAttribute("data-state-key")),
    ["session:dup", "session:dup:2"], "duplicate state keys");
  eq(dupCards.map((card) => card.querySelector("summary").getAttribute("data-focus-key")),
    ["disclosure:session:dup", "disclosure:session:dup:2"], "duplicate focus keys");
  const second = dupCards[1];
  const secondSummary = second.querySelector("summary");
  secondSummary.click();
  second.querySelector("details").dispatchEvent(new Event("toggle"));
  await duplicate.flush();
  eq(duplicate.nowCtx.ui.get("session:dup:2", false), true, "second duplicate open state");
  eq(duplicate.nowCtx.ui.get("session:dup", false), false, "first duplicate stays closed");
  await duplicate.cleanup();
`)
	})
}

// TestRedesignNowOptionalFields covers the three optional notify fields in the
// Now view: presence, null, invalid values and shelved changes attention.
func TestRedesignNowOptionalFields(t *testing.T) {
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
  eq(Array.from(document.querySelectorAll("#sessions article.session")).map((card) => card.getAttribute("data-tone")),
    ["", "", "", "", "", ""], "optional fields keep empty tone");
  eq(document.querySelectorAll("#sessions article.session").length, 6, "six optional session cards");

  const card = (name) => Array.from(document.querySelectorAll("#sessions article.session"))
    .find((entry) => entry.getAttribute("data-key") === "session:" + name);
  const metaText = (name) => {
    const meta = card(name).querySelector(".session-meta");
    return meta ? meta.textContent : "";
  };

  eq(metaText("missing"), "telemetry 1m ago", "missing optional fields omitted");
  eq(metaText("null-query"), "telemetry 1m ago · Last queried: Never", "null last queried shows Never");
  eq(card("null-query").querySelectorAll(".session-meta time").length, 1,
    "null last queried adds no time element");
  eq(metaText("valid"), "telemetry 1m ago · Last queried: 2m ago · Wake: peers",
    "valid optional fields shown");
  const validQueried = card("valid").querySelectorAll(".session-meta time")[1];
  check(Boolean(validQueried), "valid last queried time element");
  eq(validQueried.getAttribute("datetime"), at(-120), "valid last queried datetime");
  eq(validQueried.getAttribute("title"), ui.absTime(Date.parse(at(-120))),
    "valid last queried full title");
  eq(card("valid").querySelector(".session-meta").textContent.includes("Wake: peers"), true,
    "wake peers raw");
  eq(metaText("invalid"), "telemetry 1m ago", "invalid optional fields omitted");
  eq(card("invalid").querySelector(".session-meta").textContent.includes("Last queried"), false,
    "invalid last queried omitted");
  eq(card("invalid").querySelector(".session-meta").textContent.includes("Wake"), false,
    "invalid wake omitted");
  eq(metaText("none-wake"), "telemetry 1m ago · Last queried: 1m ago · Wake: none",
    "wake none raw");
  eq(metaText("ineffective-wake"),
    "telemetry 1m ago · Last queried: 1m ago · Wake: ineffective",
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

  i18n.setLocale("zh");
  await h.flush();
  eq(metaText("valid"), "遥测 1 分钟前 · 最近查询：2 分钟前 · 唤醒：peers",
    "Chinese optional fields preserve raw wake");
  eq(metaText("null-query"), "遥测 1 分钟前 · 最近查询：从未",
    "Chinese null last queried");
  eq(metaText("none-wake"), "遥测 1 分钟前 · 最近查询：1 分钟前 · 唤醒：none",
    "Chinese wake none stays raw");
  eq(shelved.textContent, "1 条搁置的通知变化", "Chinese shelved attention label");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese optional keys");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();

  const modelMod = await import("/redesign/model.js");
  const base = {
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app"],
    waiting: [], anomalies: [], stats: [], finished: [], decisions: [], sessions: [],
    active: { tasks: [], units: [] },
  };
  const without = modelMod.buildModel(base, "", {}, {});
  eq(without.attention.some((item) => item.key === "shelved"), false,
    "missing shelved changes produce no attention item");
  const wrongType = modelMod.buildModel({ ...base, shelved_changes: "bad" }, "", {}, {});
  eq(wrongType.attention.some((item) => item.key === "shelved"), false,
    "non-array shelved changes produce no attention item");
  const emptyList = modelMod.buildModel({ ...base, shelved_changes: [] }, "", {}, {});
  eq(emptyList.attention.some((item) => item.key === "shelved"), false,
    "empty shelved changes produce no attention item");
  const populated = modelMod.buildModel({
    ...base,
    shelved_changes: [{ source: "train", sequence: 1, failures: 1, last_error: "x" }],
  }, "", {}, {});
  eq(populated.attention.some((item) => item.key === "shelved"), true,
    "non-empty shelved changes produce attention item");
`)
}

// TestRedesignNowMergeTrain covers the Merge train panel: busy queues, detail
// expansion, idle folding, group ordering, recent landings and observe errors.
func TestRedesignNowMergeTrain(t *testing.T) {
	t.Run("a target whose detail fails is asked for once when opened", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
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
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const longDetail = "x".repeat(120);
  const mainSegments = [
    { id: 1, position: 1, kind: "fix", state: "failed", phase: "", tag: "",
      requested_by: "engineer-f", accepted_at: at(-120), age_seconds: 120,
      blocker: { reason: "", detail: null }, failure: { job: "test", log: "boom" } },
    { id: 2, position: 2, kind: "fix", state: "", phase: "checking", tag: "f2",
      requested_by: "", accepted_at: at(-30), age_seconds: 30,
      blocker: { reason: "conflict", detail: null }, failure: "boom" },
    { id: 10, position: 3, kind: "fix", state: "checking", phase: "waiting", tag: "t10",
      requested_by: "eng10", accepted_at: at(-90), age_seconds: 90,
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
        state: "checking", phase: "waiting", tag: "v2", requested_by: "engineer-2",
        accepted_at: at(-200), age_seconds: 90,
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
  check(panel.tagName === "SECTION", "trains panel is a section");
  check(panel.classList.contains("panel-trains") && panel.classList.contains("now-block"),
    "trains panel classes");
  eq(panel.getAttribute("data-render-key"), "block:trains", "trains panel block key");
  check(panel.querySelector("h2").textContent.includes("Merge train"), "merge train heading");
  eq(panel.querySelector(".train-project"), null, "single project hides project heading");

  const articles = Array.from(panel.querySelectorAll("article.train"));
  eq(articles.length, 3, "three target rows shown");
  eq(articles.map((article) => article.getAttribute("data-key")),
    ["train:example/app:main", "train:example/app:quiet", "train:example/app:empty"],
    "target row order and keys");
  eq(articles.map((article) => article.getAttribute("data-render-key")), articles.map((article) => article.getAttribute("data-key")),
    "target render keys");
  eq(articles.map((article) => article.getAttribute("data-project")),
    ["example/app", "example/app", "example/app"], "target project attributes");
  eq(articles.map((article) => article.getAttribute("data-target")), ["main", "quiet", "empty"],
    "target attributes");
  check(articles.every((article) => article.querySelector("details").getAttribute("data-state-key") === article.getAttribute("data-key")),
    "target state keys");
  check(articles.every((article) => {
    const summary = article.querySelector("summary");
    const body = article.querySelector(".disclosure-body");
    return summary.getAttribute("aria-expanded") === "false"
      && summary.getAttribute("aria-controls") === body.id;
  }), "target disclosures start collapsed with aria controls");
  check(articles.every((article) => article.querySelector("summary").getAttribute("data-focus-key") === "disclosure:" + article.getAttribute("data-key")),
    "target summary focus keys");

  const [main, quiet, emptyTarget] = articles;
  eq(main.querySelector(".train-name").textContent, "main", "main target name");
  eq(main.querySelector(".train-name").getAttribute("title"), "main", "main target title");
  eq(main.querySelector(".state").textContent, "Running", "main status text");
  eq(main.querySelector(".state").getAttribute("data-tone"), "active", "main status tone");
  check(main.querySelector(".train-head .muted").textContent.includes("15 open, 2 failed"),
    "main queue counts");
  const mainMeta = main.querySelector(".train-meta");
  check(mainMeta.textContent.includes("Source: configured"), "main source shown");
  check(mainMeta.querySelector(".mono").textContent === "abcdef1", "main head summary short text");
  check(mainMeta.querySelector(".mono").getAttribute("title") === "abcdef1234567890",
    "main head full title");
  check(mainMeta.textContent.includes("Head: abcdef1"), "main head label");
  const mainObserved = mainMeta.querySelector("time");
  check(Boolean(mainObserved), "main observed time element");
  eq(mainObserved.textContent, "30s ago", "main observed relative");
  eq(mainObserved.getAttribute("datetime"), at(-30), "main observed datetime");
  eq(mainObserved.getAttribute("title"), ui.absTime(Date.parse(at(-30))), "main observed title");
  check(mainMeta.textContent.includes("Observed: 30s ago"), "main observed label");

  eq(quiet.querySelector(".state").textContent, "Running", "quiet fleet status");
  check(!quiet.querySelector(".train-meta").textContent.includes("Source"), "empty source omitted");
  check(quiet.querySelector(".train-meta").textContent.includes("Head: head-qu"),
    "quiet head summary");
  check(quiet.querySelector(".train-meta .mono").getAttribute("title") === "head-quiet",
    "quiet head full title");
  eq(emptyTarget.querySelector(".state").textContent, "Idle", "empty target idle status");
  eq(emptyTarget.querySelector(".state").getAttribute("data-tone"), "idle", "idle tone");
  eq(emptyTarget.querySelector(".train-meta time").textContent, "1m ago", "empty observed relative");

  eq(h.trainCalls().length, 1, "only busy target detail requested initially");
  eq(urlTarget(h.trainCalls()[0].url), "main", "busy target detail URL");
  check(h.trainCalls()[0].url.includes("project=example%2Fapp"), "detail request project query");
  check(h.fleetCalls().length === 1 && h.reportCalls().length === 1, "fleet and report requested once");
  for (const call of h.observeCalls()) {
    eq(call.method, "GET", "observe call is GET");
    eq(call.accept, "application/vnd.devflow.observe+json; version=1", "observe Accept header");
    eq(call.headerKeys, ["Accept"], "observe sends only Accept header");
    eq(call.cache, "no-store", "observe cache no-store");
  }

  check(!main.querySelector("details").open, "busy queue shows while target is collapsed");
  const mainQueue = main.querySelector("ol.segments.train-queue");
  check(Boolean(mainQueue), "main direct queue exists");
  let rows = Array.from(mainQueue.querySelectorAll("li.segment"));
  eq(rows.length, 5, "failed segments plus three queued head shown directly");
  eq(rows.map((row) => row.querySelector(".segment-main .mono").textContent),
    ["segment 1", "f2", "t10", "segment 11", "t12"], "direct queue labels");
  eq(rows.map((row) => row.querySelector(".segment-main .tag").textContent),
    ["failed", "checking", "checking", "queued", "passed"], "direct queue state labels");
  eq(rows.map((row) => row.querySelector(".segment-main .tag").getAttribute("data-tone")),
    ["critical", "critical", "info", "info", "info"], "direct queue failure tone");
  eq(rows.map((row) => row.querySelector(".segment-main .nowrap").textContent),
    ["2m", "30s", "1m", "0s", "30m"], "direct queue ages");
  eq(rows.map((row) => row.querySelectorAll(".segment-main .muted")[1].textContent),
    ["engineer-f", "", "eng10", "", "eng12"], "direct queue requested by");
  const firstFailure = rows[0].querySelector('.segment-note[data-tone="critical"]');
  check(Boolean(firstFailure), "failure note rendered");
  eq(firstFailure.textContent, 'Failure: {"job":"test","log":"boom"}', "failure object JSON");
  eq(rows[1].querySelector('.segment-note[data-tone="critical"]').textContent, "Failure: boom",
    "string failure raw");
  const jsonBlocker = rows[2].querySelector(".segment-note.muted");
  eq(jsonBlocker.textContent, '{"files":["a.go","b.go"]}', "object blocker detail JSON");
  eq(jsonBlocker.getAttribute("title"), '{"files":["a.go","b.go"]}', "object blocker full title");
  const longBlocker = rows[3].querySelector(".segment-note.muted");
  eq(longBlocker.textContent.length, 90, "long blocker detail truncated");
  check(longBlocker.textContent.endsWith("…"), "truncated blocker ellipsis");
  eq(longBlocker.getAttribute("title"), longDetail, "long blocker full title");
  eq(rows[4].querySelector(".segment-note"), null, "no blocker or failure note when absent");

  const mainPager = main.querySelector(".pager-more");
  check(Boolean(mainPager), "main queue pager exists");
  eq(mainPager.getAttribute("data-focus-key"), "pager:segments:example/app:main",
    "queue pager focus key");
  check(mainPager.textContent.includes("Show 10 more"), "queue pager label");
  check(mainPager.textContent.includes("10 not shown"), "queue pager remainder");
  mainPager.click();
  await h.flush();
  rows = Array.from(main.querySelectorAll("ol.train-queue li.segment"));
  eq(rows.length, 15, "queue pager shows ten more segments");
  eq(rows[14].querySelector(".segment-main .mono").textContent, "t22", "last queue segment");
  eq(main.querySelector(".pager-more"), null, "queue pager removed when all shown");
  eq(h.nowCtx.ui.get("pager:segments:example/app:main", 0), 10, "queue pager state stored");

  const quietDetails = quiet.querySelector("details");
  const quietSummary = quietDetails.querySelector("summary");
  quietSummary.click();
  quietDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  const quietCalls = h.trainCalls().filter((call) => urlTarget(call.url) === "quiet");
  eq(quietCalls.length, 1, "non-busy target requests detail on expand");
  check(quietCalls[0].url.includes("project=example%2Fapp"), "expanded detail project query");
  check(quietDetails.open, "quiet target opens");
  eq(quietSummary.getAttribute("aria-expanded"), "true", "quiet open aria-expanded");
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
  const quietStatus = quietBody.querySelector(".train-detail-meta .state");
  eq(quietStatus.textContent, "Paused", "detail status paused wins");
  eq(quietStatus.getAttribute("data-tone"), "warn", "detail paused tone");
  check(quietStatus.classList.contains("train-status-paused"), "detail status class");
  eq(quietBody.querySelector(".trains-head").textContent, "Head: hq", "detail head");
  eq(quietBody.querySelector(".trains-next-base").textContent, "Next base: bq", "detail next base");
  eq(quietBody.querySelector(".trains-observed").textContent,
    "Observed: " + ui.absTime(Date.parse(at(-45))), "detail observed full local time");
  eq(quietBody.querySelector(".train-detail-paused").textContent,
    "Paused since: " + ui.absTime(Date.parse(at(-300))) + "; Reason: GitHub incident",
    "detail paused text");
  eq(quietBody.querySelector(".train-detail-breakage").textContent,
    "Breakage since: " + ui.absTime(Date.parse(at(-600))) +
      '; Last passed: abc123; Failing: {"check":"unit","attempts":2}',
    "detail breakage text");
  eq(Array.from(quietBody.querySelectorAll(".train-detail-heading")).map((node) => node.textContent),
    ["Queued segments", "Resources"], "detail headings");
  const quietSegments = Array.from(quietBody.querySelectorAll(".train-segments .train-segment"));
  eq(quietSegments.length, 3, "detail segment count");
  eq(quietSegments[0].querySelector(".train-segment-meta").textContent,
    "Position: 2 · ID: 7 · Kind: fix · State: checking · Phase: waiting · Tag: v2 · Requested by: engineer-2 · Age: 1m",
    "detail segment fields");
  eq(quietSegments[0].querySelector(".train-segment-blocker").textContent,
    'Blocker reason: conflict; Detail: {"files":["a.go"]}', "detail segment blocker");
  eq(quietSegments[1].querySelector(".train-segment-meta").textContent,
    "Position: 3 · ID: 8 · Kind: docs · State: passed · Phase: — · Tag: — · Requested by: — · Age: 1h",
    "detail segment empty values");
  eq(quietSegments[1].querySelector(".train-segment-blocker"), null, "detail blocker omitted");
  eq(quietSegments[1].querySelector(".train-segment-failure").textContent,
    'Failure: {"job":"lint"}', "detail segment failure");
  eq(quietSegments[2].querySelector(".train-segment-meta").textContent,
    "Position: 4 · ID: 9 · Kind: fix · State: orbiting · Phase: drifting · Tag: v9 · Requested by: engineer-9 · Age: 30s",
    "detail segment state and phase the page does not know stay as sent");
  const quietResources = Array.from(quietBody.querySelectorAll(".train-resources .train-resource"));
  eq(quietResources.length, 2, "detail resource count");
  eq(quietResources[0].textContent,
    "Pool: hosted · Kind: github · Online: 1 · Busy: 0 · Pending: 0 · In progress: 0 · Max concurrent jobs: unlimited · Available: 2",
    "detail first resource");
  eq(quietResources[1].textContent,
    "Pool: — · Kind: — · Online: 0 · Busy: 0 · Pending: 0 · In progress: 0 · Max concurrent jobs: 4 · Available: —",
    "detail resource empty values");

  const emptyDetails = emptyTarget.querySelector("details");
  const emptySummary = emptyDetails.querySelector("summary");
  emptySummary.click();
  emptyDetails.dispatchEvent(new Event("toggle"));
  await h.flush();
  const emptyCalls = h.trainCalls().filter((call) => urlTarget(call.url) === "empty");
  eq(emptyCalls.length, 1, "idle target requests detail once when expanded");
  await h.flush();
  const emptyBody = emptyDetails.querySelector(".train-detail");
  eq(emptyBody.querySelector(".train-detail-meta .state").textContent, "Idle", "empty detail status");
  check(emptyBody.textContent.includes("No queued segments."), "empty detail segments state");
  check(emptyBody.textContent.includes("No resource status."), "empty detail resources state");

  check(panel.querySelector(".trains-report-heading").textContent.includes("Recent landings"),
    "recent landings heading");
  eq(panel.querySelector(".trains-report .empty").textContent, "No recent landings.",
    "recent landings empty state");
  i18n.setLocale("zh");
  await h.flush();
  eq(document.querySelector('#trains article.train[data-target="main"] .train-head .muted').textContent,
    "15 个未落地，2 个失败", "Chinese main queue counts");
  eq(Array.from(document.querySelectorAll('#trains article.train[data-target="main"] ol.train-queue li.segment .segment-main .tag'))
    .map((node) => node.textContent),
    ["失败", "检查中", "检查中", "排队", "已通过", ...Array(10).fill("已接收")],
    "Chinese direct queue state labels");
  eq(Array.from(document.querySelectorAll('#trains article.train[data-target="quiet"] .train-segments .train-segment-meta'))
    .map((node) => node.textContent.split(" · ").find((field) => field.startsWith("状态"))),
    ["状态：检查中", "状态：已通过", "状态：orbiting"], "Chinese detail segment states");
  eq(Array.from(document.querySelectorAll('#trains article.train[data-target="quiet"] .train-segments .train-segment-meta'))
    .map((node) => node.textContent.split(" · ").find((field) => field.startsWith("阶段"))),
    ["阶段：等前序合并段落地", "阶段：—", "阶段：drifting"], "Chinese detail segment phases");
  eq(Array.from(i18n.missingKeys()).sort(), [], "Merge train fixture has no missing Chinese keys");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})

	t.Run("single-project context keeps cross-project dependency chips", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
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
  eq(h.nowModel.ctx.single, true, "selected project is single context");
  eq(h.nowModel.project, "example/app", "selected project kept");
  const rowOf = (id) => document.querySelector("#queue .urow[data-unit='example/app:" + id + "']");
  const row10 = rowOf(10);
  const row11 = rowOf(11);
  check(Boolean(row10 && row11), "selected project queue rows rendered");

  const sameChip = row10.querySelector(".urow-deps .dep a.ref");
  check(Boolean(sameChip), "same-project dependency link");
  eq(sameChip.textContent, "#9", "same-project dependency uses compact label");
  eq(sameChip.querySelector(".ref-repo"), null, "same-project dependency omits repo span");

  const crossChip = row11.querySelector(".urow-deps .dep a.ref");
  check(Boolean(crossChip), "cross-project dependency link");
  eq(crossChip.textContent, "web#100", "cross-project dependency keeps repository");
  eq(crossChip.querySelector(".ref-repo").textContent, "web", "cross-project dependency repo span");
  check(crossChip.getAttribute("aria-label").includes("example/web#100 Web blocker"),
    "cross-project dependency full aria label");
  eq(crossChip.getAttribute("href"), "https://github.com/example/web/issues/100",
    "cross-project dependency href");

  row11.querySelector(".row-toggle").click();
  await h.flush();
  const detail = row11.querySelector(".urow-detail");
  const detailBlocked = Array.from(detail.querySelectorAll(".detail-row"))
    .find((row) => row.textContent.startsWith("Blocked by"));
  check(Boolean(detailBlocked), "cross-project dependency detail row");
  const detailLink = detailBlocked.querySelector("a.ref");
  eq(detailLink.textContent, "web#100", "detail keeps cross-project repository");
  eq(detailLink.querySelector(".ref-repo").textContent, "web", "detail repo span");
  check(detailBlocked.textContent.includes("Web blocker") && detailBlocked.textContent.includes("In progress"),
    "detail dependency title and status");
  await h.cleanup();
`)
	})

	t.Run("idle folding group order paging and target status priority", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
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
  const groupNames = () => Array.from(panel.querySelectorAll(".train-project")).map((node) => node.textContent);
  eq(groupNames(), ["example/app", "example/web"], "two project groups on first page?");
  eq(panel.querySelector(".pager-more"), null, "two projects fit on one page");
  const appGroup = panel.querySelector('.train-group[data-render-key="train-group:example/app"]');
  const appTargets = Array.from(appGroup.querySelectorAll("article.train"));
  eq(appTargets.map((article) => article.getAttribute("data-target")),
    ["broken", "both", "run"], "targets sorted by severity and idle folded in multi view");
  eq(appTargets.map((article) => article.querySelector(".state").textContent),
    ["Broken", "Paused", "Running"], "paused status wins over broken");
  eq(appTargets.map((article) => article.querySelector(".state").getAttribute("data-tone")),
    ["critical", "warn", "active"], "target status tones");
  const idleLine = appGroup.querySelector(".train-idle");
  check(Boolean(idleLine), "idle targets folded into one line");
  const idleNames = "idle-1, " + longIdle;
  eq(idleLine.getAttribute("title"), idleNames, "idle line full names in title");
  check(idleLine.textContent.startsWith("2 idle targets: "), "idle line count text");
  check(idleLine.textContent.endsWith("…"), "idle line names truncated");
  eq(appGroup.querySelectorAll("article.train").length, 3, "folded idle targets are not expandable");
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
  const groupPager = multiPanel.querySelector('.pager-more[data-focus-key="pager:trains"]');
  check(Boolean(groupPager), "group pager exists");
  check(groupPager.textContent.includes("Show 3 more"), "group pager label");
  check(groupPager.textContent.includes("3 not shown"), "group pager remainder");
  groupPager.click();
  await multi.flush();
  eq(multiNames(),
    ["p/fail-a", "p/fail-b", "p/critical", "p/warn", "p/active", "p/idle"],
    "group ordering after paging");
  eq(multiPanel.querySelector(".pager-more"), null, "group pager removed after all shown");
  eq(multi.nowCtx.ui.get("pager:trains", 0), 6, "group pager state stored");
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
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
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
  eq(emptyPanel.querySelector(".trains-report .empty").textContent, "No recent landings.",
    "empty fleet still shows recent landings empty");
  i18n.setLocale("zh");
  await empty.flush();
  check(document.querySelector("#trains .train-group .empty").textContent.includes("没有配置合并列车。"),
    "empty fleet Chinese text");
  i18n.setLocale("en");
  await empty.flush();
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
  eq(appNode().getAttribute("data-project"), "example/app", "app target project");
  eq(webNode().getAttribute("data-project"), "example/web", "web target project");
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
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (seconds) => new Date(Date.parse("2026-12-20T12:00:00Z") + seconds * 1000).toISOString();
  const mkLanding = (id, tag, seconds, duration) => ({
    segment_id: id, tag, base: "b", head: "h",
    landed_at: seconds === null ? "bad" : at(seconds), duration_seconds: duration,
  });
  const singleFleet = fleetBody([fleetTarget("main", 0, 0, { phase: "running" })]);
  const singleReport = reportBody([{
    ...reportTarget("main", [
      mkLanding(11, "v1.1", -60, 90),
      mkLanding(12, "", -120, 30),
      mkLanding(13, "v3", -180, 3600),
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
  eq(single.nowModel.trains[0].landings.length, 5, "model caps landings per project");
  eq(single.nowModel.trains[0].landingsTotal, 7, "model landings total before cap");
  const singlePanel = document.getElementById("trains");
  const singleRows = Array.from(singlePanel.querySelectorAll(".landings .train-landing"));
  eq(singleRows.length, 5, "recent landings show five");
  eq(singlePanel.querySelector(".trains-report-heading").textContent,
    "Recent landings7 in the report window", "single project window total");
  eq(singleRows.map((row) => row.querySelector(".train-landing-segment").textContent),
    ["#11", "#12", "#13", "#14", "#15"],
    "single landings newest first");
  eq(singleRows.map((row) => row.querySelector(".train-landing-tag").textContent),
    ["v1.1", "—", "v3", "t4", "t5"], "landing tags");
  eq(singleRows.map((row) => row.querySelector(".train-landing-duration").textContent),
    ["1m", "30s", "1h", "5s", "1m"], "landing durations");
  eq(singleRows[0].querySelector(".landing-where").textContent, "main", "single landing target");
  const landedTime = singleRows[0].querySelector(".train-landing-time time");
  check(Boolean(landedTime), "landing landed time element");
  eq(landedTime.textContent, "1m ago", "landing landed relative");
  eq(landedTime.getAttribute("datetime"), at(-60), "landing landed datetime");
  eq(landedTime.getAttribute("title"), ui.absTime(Date.parse(at(-60))), "landing landed title");
  eq(singleRows[0].querySelector(".train-landing-time").textContent, "1m ago",
    "landing landed compact time");
  await single.cleanup();

  const appReport = reportBody([{
    ...reportTarget("main", [
      mkLanding(21, "app1", -30, 60),
      mkLanding(22, "", -200, 15),
      mkLanding(23, "app3", -500, 20),
      mkLanding(24, "app-invalid", null, 5),
    ]),
  }], [{ target: "main", cause: "boom" }, { target: "", cause: "x" }]);
  const webReport = reportBody([{
    ...reportTarget("main", [
      mkLanding(31, "web1", -10, 30),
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
  eq(multiPanel.querySelector(".trains-report-heading").textContent,
    "Recent landings8 in the report window", "cross project window total");
  const multiRows = Array.from(multiPanel.querySelectorAll(".landings .train-landing"));
  eq(multiRows.length, 5, "cross project landings show five");
  eq(multiRows.map((row) => row.querySelector(".train-landing-segment").textContent),
    ["#31", "#21", "#32", "#33", "#22"],
    "cross project landings newest first");
  eq(multiRows.map((row) => row.querySelector(".landing-where").textContent),
    ["web · main", "app · main", "web · main", "web · main", "app · main"],
    "cross project landing project and target");
  eq(multiRows[0].querySelector(".landing-where").getAttribute("title"),
    "example/web main", "cross project landing full title");
  eq(multiRows.map((row) => row.querySelector(".train-landing-tag").textContent),
    ["web1", "app1", "web2", "web3", "—"], "cross project tags");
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
  const invalidRows = Array.from(document.querySelectorAll("#trains .landings .train-landing"));
  eq(invalidRows.length, 2, "invalid landing still shown when under limit");
  eq(invalidRows.map((row) => row.querySelector(".train-landing-segment").textContent),
    ["#41", "#42"], "invalid landing sorts last");
  eq(invalidRows[1].querySelector(".train-landing-time").textContent, "—",
    "invalid landing landed dash");
  await invalid.cleanup();
`)
	})

	t.Run("observe failures stale recovery and unavailable", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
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
  check(panelText().includes("#51"), "initial landing rendered");
  check(!panelText().includes("Stale data"), "initial trains not stale");
  const mainDetails = document.querySelector('#trains article[data-key="train:example/app:main"] details');
  const mainSummary = mainDetails.querySelector("summary");
  mainSummary.click();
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
  check(panelText().includes("#52"), "report update survives fleet failure");
  check(h.nowModel.trains[0].stale === true, "fleet failure marks model stale");
  check(document.querySelector('#trains article[data-key="train:example/app:main"]') !== null,
    "old target kept on fleet failure");

  modes.fleet = "ok";
  modes.report = "error";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "report failure keeps header ok");
  check(panelText().includes("Recent landings unavailable: Request failed"), "report failure error");
  check(panelText().includes("Stale data, last updated"), "report failure keeps stale label");
  check(panelText().includes("#52"), "report failure keeps old landing");
  check(panelText().includes("v1"), "report failure keeps fleet and detail");
  eq(statusText(), initialStatus, "report failure keeps header text");

  modes.report = "ok";
  modes.fleet = "schema";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Train status unavailable: Unexpected observe response"),
    "fleet schema error");
  check(panelText().includes("v1"), "fleet schema keeps old fleet");
  check(panelText().includes("Stale data"), "fleet schema marks stale");
  eq(statusState(), "ok", "fleet schema keeps header ok");

  modes.fleet = "ok";
  modes.report = "ok";
  reportLanding = 53;
  modes.train = "schema";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Train details unavailable: Unexpected observe response"),
    "detail schema error");
  check(panelText().includes("v1"), "detail failure keeps old detail");
  check(panelText().includes("#53"), "detail failure keeps fresh landings");
  check(document.querySelector('#trains article[data-key="train:example/app:main"] details').open,
    "detail failure keeps target open");

  document.getElementById("refresh-toggle").click();
  await h.flush();
  eq(statusState(), "paused", "paused before detail timeout");
  eq(statusText(), "Paused", "paused header text");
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
  modes.report = "ok";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Train status unavailable: Trains data unavailable."),
    "fleet 404 error with report content");
  check(panelText().includes("v1"), "fleet 404 keeps old target");
  check(panelText().includes("#53"), "report survives fleet 404");
  check(panelText().includes("Stale data"), "fleet 404 marks stale");

  modes.fleet = "ok";
  modes.report = "unavailable";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Recent landings unavailable: Trains data unavailable."),
    "report 404 error with fleet content");
  check(panelText().includes("#53"), "report 404 keeps old landing");
  check(panelText().includes("v1"), "fleet survives report 404");

  modes.fleet = "unavailable";
  modes.report = "unavailable";
  controller.refreshNow();
  await h.flush();
  check(panelText().includes("Trains data unavailable."), "both 404 with old content note");
  check(panelText().includes("Stale data, last updated"), "both 404 with old content stale");
  check(panelText().includes("v1"), "both 404 keeps old queue");
  check(panelText().includes("#53"), "both 404 keeps old landing");
  eq(statusState(), "ok", "both 404 keeps header ok");
  check(!panelText().includes("HTTP 404") && !panelText().includes("urn:devflow"),
    "both 404 hides internal text");

  modes.fleet = "ok";
  modes.report = "ok";
  controller.refreshNow();
  await h.flush();
  check(!panelText().includes("Stale data"), "recovery clears stale");
  check(!panelText().includes("Trains data unavailable."), "recovery clears unavailable note");
  check(panelText().includes("#53"), "recovery keeps landing");

  i18n.setLocale("zh");
  await h.flush();
  const zhPanel = document.getElementById("trains");
  check(zhPanel.querySelector("h2").textContent.includes("合并列车"), "Chinese merge train heading");
  check(zhPanel.textContent.includes("运行中"), "Chinese target status");
  check(zhPanel.textContent.includes("来源：src"), "Chinese source label");
  check(zhPanel.textContent.includes("位置：1"), "Chinese detail field label");
  check(zhPanel.textContent.includes("没有资源状态。"), "Chinese empty resources text");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese train keys");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();

  const h2 = makeHarness();
  h2.setResponder(baseResponder({
    dashboard: () => jsonResponse(200, baseRaw({ projects: ["example/app", "example/web"] })),
    fleet: () => jsonResponse(404, {}),
    report: () => jsonResponse(404, {}),
  }));
  const controller2 = h2.create({ views: nowViews(h2) });
  controller2.start();
  await h2.flush();
  const panel2 = document.getElementById("trains");
  eq(h2.nowModel.trains.every((group) => group.unavailable === true && group.stale === false),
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
  i18n.setLocale("zh");
  await h2.flush();
  check(panel2.textContent.includes("读不到合并列车的数据。"), "Chinese unavailable text");
  eq(h2.fleetCalls().length, 2, "unavailable language switch does not refetch");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese unavailable keys");
  i18n.setLocale("en");
  await h2.flush();
  await h2.cleanup();
`)
	})
}

// TestRedesignNowAnomalies covers the always-visible anomaly summary, its
// priority ordering, six-group cap, Audit entry points, weekly summary, labels
// and the localized/raw boundaries.
func TestRedesignNowAnomalies(t *testing.T) {
	t.Run("summary ordering limits navigation and Chinese", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
  eq(h.nowModel.ctx.single, false, "multi-project anomaly fixture");
  eq(h.nowModel.anomalies.length, 12, "model anomaly count");
  eq(h.nowModel.anomalyGroups.length, 8, "model anomaly groups");

  const panel = document.getElementById("anomalies-now");
  check(Boolean(panel), "anomaly summary panel exists");
  eq(panel.tagName, "SECTION", "anomaly summary is a section");
  check(panel.classList.contains("panel") && panel.classList.contains("panel-anomalies")
    && panel.classList.contains("now-block"), "anomaly summary classes");
  eq(panel.querySelector("h2").textContent, "Agent anomalies12", "anomaly heading and count");
  eq(panel.querySelector(".panel-head .count").textContent, "12", "anomaly count");
  eq(panel.querySelector(".panel-note").textContent,
    "Handled by agent sessions, not by you.", "anomaly note");
  const audit = panel.querySelector('.panel-aside button[data-key="anomalies:open-audit"]');
  check(Boolean(audit), "audit button exists");
  eq(audit.textContent, "Audit", "audit button label");
  eq(audit.getAttribute("data-focus-key"), "anomalies:open-audit", "audit focus key");
  check(audit.classList.contains("link"), "audit button link class");
  check(Boolean(audit.querySelector("svg.icon-arrow")), "audit arrow icon");
  eq(panel.querySelector(".empty"), null, "no empty state with active anomalies");
  eq(panel.querySelectorAll("details").length, 0, "summary does not expand cards");
  check(!panel.textContent.includes("Convergence"), "no convergence chart in summary");
  check(!panel.textContent.includes("Top dismiss reasons"), "no top dismiss reasons in summary");
  check(!panel.textContent.includes("Rule improvement signals"), "no improvement signals in summary");
  check(!panel.textContent.includes("detail not shown"), "no anomaly detail in summary");

  const rows = Array.from(panel.querySelectorAll(".anomaly-groups > li"));
  eq(rows.length, 6, "anomaly summary caps at six groups");
  eq(rows.map((row) => row.getAttribute("data-render-key")), [
    "anomaly-group:example/app:overdue:unassigned",
    "anomaly-group:example/app:branch-missing:unassigned",
    "anomaly-group:example/app:issue-unrecorded:architect",
    "anomaly-group:example/web:branch-missing:engineer",
    "anomaly-group:example/app:commits-after-submit:bot",
    "anomaly-group:example/app:issue-closed-early:architect",
  ], "anomaly group sort order and keys");
  eq(rows.map((row) => row.querySelector(".anomaly-kind").textContent), [
    "overdue", "branch missing", "issue not recorded", "branch missing",
    "new commits after submission", "issue closed early",
  ], "anomaly group kinds");
  eq(rows.map((row) => row.querySelector(".count").textContent),
    ["2", "1", "3", "1", "2", "1"], "anomaly group counts");
  eq(rows.map((row) => row.querySelector(".project").textContent), [
    "example/app", "example/app", "example/app", "example/web",
    "example/app", "example/app",
  ], "project badges");
  eq(rows.map((row) => row.querySelector(".project").getAttribute("title")), [
    "example/app", "example/app", "example/app", "example/web",
    "example/app", "example/app",
  ], "project badge titles");
  eq(rows[0].querySelectorAll(".tag").length, 2, "unassigned row tags");
  eq(rows[0].querySelectorAll(".tag")[0].textContent, "unassigned", "unassigned tag");
  eq(rows[0].querySelectorAll(".tag")[0].getAttribute("data-tone"), "warn", "unassigned tone");
  check(Boolean(rows[0].querySelector(".tag svg.icon-alert")), "unassigned alert icon");
  eq(rows[0].querySelectorAll(".tag")[1].textContent, "fresh", "fresh age label");
  eq(rows[0].querySelectorAll(".tag")[1].getAttribute("data-tone"), "info", "fresh age tone");
  eq(rows[1].querySelectorAll(".tag")[1].textContent, "stalled", "stalled age label");
  eq(rows[1].querySelectorAll(".tag")[1].getAttribute("data-tone"), "warn", "stalled age tone");
  eq(rows[2].querySelector(".muted").textContent, "handled by architect", "handled text");
  eq(rows[2].querySelectorAll(".tag").length, 1, "handled row only age tag");
  eq(rows[2].querySelector(".tag").textContent, "stalled", "handled stalled age");
  eq(rows[2].querySelector(".tag").getAttribute("data-tone"), "warn", "handled stalled tone");
  eq(rows[3].querySelector(".muted").textContent, "handled by engineer", "second handled text");
  eq(rows[4].querySelector(".muted").textContent, "handled by bot", "third handled text");
  eq(rows[4].querySelector(".tag").textContent, "fresh", "handled fresh age");
  eq(rows[4].querySelector(".tag").getAttribute("data-tone"), "info", "handled fresh tone");
  eq(rows[5].querySelector(".muted").textContent, "handled by architect", "tied key group handled");
  eq(rows[5].querySelector(".anomaly-kind").textContent, "issue closed early",
    "model key breaks group count ties");

  const more = panel.querySelector('.more-line button[data-key="anomalies:more-groups"]');
  check(Boolean(more), "more groups link exists");
  eq(more.textContent, "2 more groups", "more groups label");
  eq(more.getAttribute("data-focus-key"), "anomalies:more-groups", "more groups focus key");
  check(Boolean(more.querySelector("svg.icon-arrow")), "more groups arrow icon");
  const week = panel.querySelector(".anomaly-week");
  check(Boolean(week) && week.classList.contains("muted"), "weekly summary exists");
  eq(week.textContent,
    "Last 7 days: 5 raised · 2 cleared · 1 dismissed · 0 recurring", "weekly summary text");
  eq(Array.from(panel.children).map((child) => child.className), [
    "panel-head", "muted panel-note", "anomaly-groups", "more-line", "muted anomaly-week",
  ], "anomaly summary child order");

  const calls = [];
  const spyBlocks = nowMod.nowView.blocks(h.nowModel, {
    ui: patch.createUiStore(), locale: "en", lastSeen: 0,
    navigate(...args) { calls.push(args); },
  });
  const spyPanel = spyBlocks.find((block) => block.key === "anomalies").build();
  eq(spyPanel.getAttribute("data-render-key"), "panel:anomalies-now", "direct panel render key");
  spyPanel.querySelector('[data-key="anomalies:open-audit"]').click();
  eq(calls[0], ["audit", "anomalies"], "audit navigation call");
  spyPanel.querySelector('[data-key="anomalies:more-groups"]').click();
  eq(calls[1], ["audit", "anomalies"], "more groups navigation call");
  eq(calls.length, 2, "only the two anomaly links navigate");

  const beforeCalls = h.calls.length;
  const beforeSearch = h.location.search;
  const beforeHistory = h.history.calls.length;
  i18n.setLocale("zh");
  await h.flush();
  eq(h.calls.length, beforeCalls, "language switch makes no request");
  eq(h.location.search, beforeSearch, "language switch keeps URL");
  eq(h.history.calls.length, beforeHistory, "language switch keeps history");
  const zhPanel = document.getElementById("anomalies-now");
  eq(zhPanel.querySelector(".panel-head .count").textContent, "12", "Chinese anomaly count");
  check(zhPanel.querySelector("h2").textContent.includes("Agent 异常"), "Chinese heading");
  eq(zhPanel.querySelector(".panel-aside button").textContent, "审计", "Chinese audit label");
  eq(zhPanel.querySelector(".panel-note").textContent,
    "由 Agent 会话处理，不需要你处理。", "Chinese anomaly note");
  const zhRows = Array.from(zhPanel.querySelectorAll(".anomaly-groups > li"));
  eq(zhRows.map((row) => row.querySelector(".anomaly-kind").textContent), [
    "超时", "分支不存在", "issue 没有登记", "分支不存在", "送审之后有新提交", "issue 提前关闭",
  ], "Chinese anomaly kinds");
  eq(zhRows[0].querySelectorAll(".tag")[0].textContent, "没有负责的会话", "Chinese unassigned");
  eq(zhRows[0].querySelectorAll(".tag")[1].textContent, "不到 1 小时", "Chinese fresh age");
  eq(zhRows[1].querySelectorAll(".tag")[1].textContent, "超过 1 天", "Chinese stalled age");
  eq(zhRows[2].querySelector(".muted").textContent, "由 architect 处理", "Chinese handled text");
  eq(zhRows[0].querySelector(".project").textContent, "example/app", "Chinese project raw");
  eq(zhPanel.querySelector(".more-line button").textContent, "另有 2 组", "Chinese more groups");
  eq(zhPanel.querySelector(".anomaly-week").textContent,
    "近 7 天：提出 5 · 消失 2 · 说明原因 1 · 重现 0", "Chinese weekly summary");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese keys in anomalies fixture");
  i18n.setLocale("en");
  await h.flush();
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
  eq(emptyPanel.querySelector(".panel-note").textContent,
    "Handled by agent sessions, not by you.", "empty anomaly note");
  eq(emptyPanel.querySelector(".empty").textContent,
    "No active anomalies.", "empty anomaly state");
  eq(emptyPanel.querySelector(".anomaly-groups"), null, "no groups without anomalies");
  eq(emptyPanel.querySelector(".more-line"), null, "no more groups link without anomalies");
  eq(emptyPanel.querySelector(".anomaly-week").textContent,
    "Last 7 days: 2 raised · 0 cleared · 0 dismissed · 0 recurring", "zero-filled weekly summary");
  eq(Array.from(emptyPanel.children).map((child) => child.className), [
    "panel-head", "muted panel-note", "empty", "muted anomaly-week",
  ], "empty anomaly child order");
  i18n.setLocale("zh");
  await empty.flush();
  const zhEmpty = document.getElementById("anomalies-now");
  eq(zhEmpty.querySelector(".panel-note").textContent,
    "由 Agent 会话处理，不需要你处理。", "Chinese empty note");
  eq(zhEmpty.querySelector(".empty").textContent, "当前没有异常。", "Chinese empty state");
  eq(zhEmpty.querySelector(".anomaly-week").textContent,
    "近 7 天：提出 2 · 消失 0 · 说明原因 0 · 重现 0", "Chinese zero-filled weekly summary");
  eq(zhEmpty.querySelector(".panel-aside button").textContent, "审计", "Chinese empty audit label");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese keys in empty anomalies");
  i18n.setLocale("en");
  await empty.flush();
  await empty.cleanup();

  const bare = makeHarness({
    responder: baseResponder({ raw: baseRaw({ projects: ["example/app"] }) }),
  });
  bare.create({ views: nowViews(bare) }).start();
  await bare.flush();
  const barePanel = document.getElementById("anomalies-now");
  check(Boolean(barePanel), "summary shown without anomaly_summary");
  eq(barePanel.querySelector(".panel-head .count").textContent, "0", "bare anomaly count");
  eq(barePanel.querySelector(".empty").textContent, "No active anomalies.", "bare empty state");
  eq(barePanel.querySelector(".anomaly-week"), null, "no weekly summary without anomaly_summary");
  await bare.cleanup();
`)
	})

	t.Run("single project, custom order and malformed data", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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
  const blocks = nowMod.nowView.blocks(custom, {
    ui: patch.createUiStore(), locale: "en", navigate() {},
  });
  eq(blocks.map((block) => block.key).slice(-2), ["anomalies", "activity"], "WI5 block keys");
  const panel = blocks.find((block) => block.key === "anomalies").build();
  eq(panel.id, "anomalies-now", "direct anomaly panel id");
  eq(panel.querySelector(".panel-head .count").textContent, "6", "direct anomaly count");
  const rows = Array.from(panel.querySelectorAll(".anomaly-groups > li"));
  eq(rows.map((row) => row.getAttribute("data-render-key")), [
    "anomaly-group:example/app:overdue:unassigned",
    "anomaly-group:example/app:branch-missing:architect",
    "anomaly-group:example/app:issue-reopened:bot",
    "anomaly-group:example/app:issue-closed-early:bot",
    "anomaly-group:example/app:overdue:bot",
  ], "tier count and key ordering");
  eq(rows.map((row) => row.querySelector(".anomaly-kind").textContent), [
    "overdue", "branch missing", "issue reopened", "issue closed early", "overdue",
  ], "custom group kinds");
  eq(rows.map((row) => row.querySelector(".count").textContent),
    ["1", "2", "2", "1", "1"], "custom group counts");
  check(rows.every((row) => row.querySelector(".project") === null),
    "single project hides project badges");
  eq(rows[0].querySelectorAll(".tag")[0].textContent, "unassigned",
    "unassigned stalled group sorts first");
  eq(panel.querySelector(".more-line"), null, "five groups need no more link");
  eq(panel.querySelector(".anomaly-week").textContent,
    "Last 7 days: 3 raised · 0 cleared · 0 dismissed · 0 recurring", "custom weekly summary");

  const badWeek = {
    ...custom,
    anomalySummary: { windows: { "7d": "bad" } },
  };
  const badWeekPanel = nowMod.nowView.blocks(badWeek, {
    ui: patch.createUiStore(), locale: "en", navigate() {},
  }).find((block) => block.key === "anomalies").build();
  eq(badWeekPanel.querySelector(".anomaly-week"), null, "malformed weekly window omitted");

  const malformed = {
    now: nowMs,
    ctx: { single: true },
    anomalies: "bad",
    anomalyGroups: "bad",
    anomalySummary: "bad",
    activity: "bad",
  };
  const malformedBlocks = nowMod.nowView.blocks(malformed, {
    ui: patch.createUiStore(), locale: "en", navigate() {},
  });
  eq(malformedBlocks.map((block) => block.key),
    ["banner", "needs", "flow", "flight", "tasks", "queue", "sessions", "trains", "anomalies", "activity"], "malformed block keys");
  const malformedPanel = malformedBlocks.find((block) => block.key === "anomalies").build();
  check(malformedPanel.classList.contains("now-block"), "malformed anomaly now-block");
  eq(malformedPanel.querySelector(".panel-head .count").textContent, "0",
    "malformed anomaly count");
  eq(malformedPanel.querySelector(".empty").textContent, "No active anomalies.",
    "malformed anomaly empty state");
  eq(malformedPanel.querySelector(".anomaly-week"), null, "malformed anomaly week omitted");
  const malformedActivity = malformedBlocks.find((block) => block.key === "activity").build();
  eq(malformedActivity.querySelector(".empty").textContent, "Nothing recorded yet.",
    "malformed activity empty state");
  eq(malformedActivity.querySelector("ul.activities"), null, "malformed activity no list");
`)
	})
}

// TestRedesignNowActivity covers the Latest panel, all five event kinds, local
// clock titles, freshness markers, the last-visit divider, empty state,
// Chinese text boundaries and node reuse by stable render key.
func TestRedesignNowActivity(t *testing.T) {
	t.Run("events descriptions freshness Chinese and reuse", func(t *testing.T) {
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
  eq(h.nowModel.ctx.single, false, "multi-project activity fixture");
  eq(h.nowModel.activity.length, 12, "model activity capped at twelve");
  eq(h.nowModel.activity.map((event) => event.kind), [
    "unit", "finished", "decision", "decision", "needs", "anomaly",
    "finished", "unit", "unit", "needs", "finished", "unit",
  ], "model activity kinds and order");

  const panel = document.getElementById("activity");
  check(Boolean(panel), "latest panel exists");
  eq(panel.tagName, "SECTION", "latest panel is a section");
  check(panel.classList.contains("panel") && panel.classList.contains("panel-activity")
    && panel.classList.contains("now-block"), "latest panel classes");
  eq(panel.querySelector("h2").textContent, "Latest", "latest heading");
  eq(panel.querySelector(".panel-head .count"), null, "latest has no count");
  eq(panel.querySelector(".panel-aside"), null, "latest has no aside");
  const list = panel.querySelector("ul.activities");
  check(Boolean(list), "activity list exists");
  const rows = Array.from(panel.querySelectorAll("ul.activities > li.activity"));
  eq(rows.length, 12, "latest renders twelve events");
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
  ], "activity stable render keys and order");
  eq(document.querySelector('#activity li[data-render-key="activity:unit:example/app:108"]'), null,
    "thirteenth activity event omitted");
  check(!panel.textContent.includes("Dismiss an anomaly"), "anomaly dismissal excluded");
  eq(panel.querySelector(".activity-divider"), null, "no divider with zero lastSeen");
  check(rows.every((row) => row.getAttribute("data-fresh") === "false"),
    "no fresh marker with zero lastSeen");

  eq(rows.map((row) => row.querySelector("time").textContent), [
    "11:55", "11:50", "11:45", "11:40", "11:35", "11:30",
    "11:25", "11:20", "11:10", "11:05", "11:00", "10:55",
  ], "local HH:MM times");
  check(rows.every((row) => {
    const time = row.querySelector("time");
    return time.classList.contains("mono") && time.classList.contains("muted");
  }), "time has muted mono classes");
  eq(rows[0].querySelector("time").getAttribute("title"),
    ui.absTime(Date.parse("2026-12-20T11:55:00Z")), "full local time title");
  eq(rows[0].querySelector("time").getAttribute("datetime"),
    "2026-12-20T11:55:00.000Z", "time datetime");

  const unitBody = rows[0].querySelector(".activity-body");
  const unitLink = unitBody.querySelector("a.ref");
  check(Boolean(unitLink), "unit issue link");
  eq(unitLink.textContent, "app#101", "unit issue label");
  eq(unitLink.getAttribute("href"), "https://github.com/example/app/issues/101",
    "unit issue href");
  eq(unitLink.getAttribute("title"), "example/app#101 Raw <b>unit</b>",
    "unit issue raw title");
  eq(unitLink.getAttribute("data-focus-key"),
    "activity-issue:activity:unit:example/app:101", "unit issue focus key");
  eq(unitBody.querySelector(".pill").textContent, "In progress", "unit status pill");
  eq(unitBody.querySelector(".muted").textContent, "engineer", "unit session");
  eq(rows[0].querySelector("b"), null, "unit title markup not parsed");
  const focusKeys = Array.from(panel.querySelectorAll("a.ref"))
    .map((link) => link.getAttribute("data-focus-key"));
  check(new Set(focusKeys).size === focusKeys.length && focusKeys.every((key) => key),
    "activity link focus keys unique");

  const finishedUnitBody = rows[1].querySelector(".activity-body");
  eq(finishedUnitBody.querySelector("a.ref").textContent, "app#102",
    "finished unit issue label");
  eq(finishedUnitBody.querySelector(".pill").textContent, "Landed",
    "finished unit status pill");
  eq(finishedUnitBody.querySelectorAll(".muted").length, 0,
    "finished unit has no task label");

  const userTag = rows[2].querySelector(".tag");
  eq(userTag.textContent, "User decision", "user decision label");
  eq(userTag.getAttribute("data-tone"), "user", "user decision tone");
  check(Boolean(userTag.querySelector("svg.icon-user")), "user decision icon");
  eq(userTag.querySelector("svg.icon-bot"), null, "user decision has no bot icon");
  const userText = rows[2].querySelector(".activity-text");
  eq(userText.getAttribute("title"), longQuestion, "full decision question title");
  check(userText.textContent.length <= 70 && userText.textContent.endsWith("…"),
    "decision question truncated");
  check(!userText.textContent.includes("END"), "decision question tail hidden");
  eq(rows[2].querySelector("b"), null, "decision markup not parsed");

  const agentTag = rows[3].querySelector(".tag");
  eq(agentTag.textContent, "Agent decision", "agent decision label");
  eq(agentTag.getAttribute("data-tone"), "info", "agent decision tone");
  check(Boolean(agentTag.querySelector("svg.icon-bot")), "agent decision bot icon");
  eq(rows[3].querySelector(".activity-text").textContent,
    "Agent choice <script>alert(1)</script>", "agent decision raw question");
  eq(rows[3].querySelector("script"), null, "agent question script not parsed");

  const needsTag = rows[4].querySelector(".tag");
  eq(needsTag.textContent, "Needs you", "needs label");
  eq(needsTag.getAttribute("data-tone"), "critical", "needs tone");
  check(Boolean(needsTag.querySelector("svg.icon-stop")), "needs stop icon");
  const needsText = rows[4].querySelector(".activity-text");
  check(needsText.textContent.length <= 70 && needsText.textContent.endsWith("…"),
    "needs question truncated");
  check(needsText.textContent.startsWith("Need <b>question</b>"),
    "needs recorded question raw prefix");
  eq(rows[4].querySelector("b"), null, "needs markup not parsed");

  const anomalyTag = rows[5].querySelector(".tag");
  eq(anomalyTag.textContent, "Anomaly", "anomaly label");
  eq(anomalyTag.getAttribute("data-tone"), "info", "anomaly tone");
  eq(anomalyTag.querySelector("svg"), null, "anomaly tag has no icon");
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
  const zeroSeen = buildActivity(0);
  const zeroRows = Array.from(zeroSeen.querySelectorAll("ul.activities > li.activity"));
  eq(zeroRows.length, 12, "zero lastSeen rows");
  check(zeroRows.every((row) => row.getAttribute("data-fresh") === "false"),
    "zero lastSeen no fresh markers");
  eq(zeroSeen.querySelectorAll(".activity-divider").length, 0, "zero lastSeen no divider");

  const beforeAll = buildActivity(Date.parse("2026-12-20T09:00:00Z"));
  const beforeAllRows = Array.from(beforeAll.querySelectorAll("ul.activities > li.activity"));
  check(beforeAllRows.every((row) => row.getAttribute("data-fresh") === "true"),
    "all events fresh when lastSeen precedes all");
  eq(beforeAll.querySelectorAll(".activity-divider").length, 0,
    "no divider when all events fresh");

  const middle = buildActivity(Date.parse("2026-12-20T11:35:00Z"));
  const middleRows = Array.from(middle.querySelectorAll("ul.activities > li.activity"));
  eq(middleRows.map((row) => row.getAttribute("data-render-key"))
    .filter((key, index) => middleRows[index].getAttribute("data-fresh") === "true"),
    freshKeys, "fresh markers stop at lastSeen boundary");
  eq(middleRows.filter((row) => row.getAttribute("data-fresh") === "true").length, 4,
    "four events are newer than lastSeen");
  const middleList = Array.from(middle.querySelectorAll("ul.activities > li"));
  eq(middleList.length, 13, "middle list includes divider");
  eq(middleList[4].className, "activity-divider", "divider position in middle");
  eq(middleList[4].textContent, "Earlier than your last visit", "divider text");
  eq(middleList[4].getAttribute("data-render-key"), "activity:divider", "divider render key");
  eq(middleList[5].getAttribute("data-render-key"), "activity:needs:example/app:301",
    "divider precedes first older event");
  eq(middleList[5].getAttribute("data-fresh"), "false", "equal timestamp is not fresh");

  const late = buildActivity(Date.parse("2026-12-20T12:00:00Z"));
  const lateRows = Array.from(late.querySelectorAll("ul.activities > li.activity"));
  check(lateRows.every((row) => row.getAttribute("data-fresh") === "false"),
    "all events old when lastSeen is later than all");
  eq(late.querySelectorAll(".activity-divider").length, 0,
    "no divider when lastSeen is later than all events");
  const badSeen = buildActivity("bad");
  eq(badSeen.querySelectorAll(".activity-divider").length, 0,
    "malformed lastSeen behaves as zero");
  check(Array.from(badSeen.querySelectorAll("li.activity"))
    .every((row) => row.getAttribute("data-fresh") === "false"),
    "malformed lastSeen has no fresh markers");

  const beforeCalls = h.calls.length;
  const beforeSearch = h.location.search;
  const beforeHistory = h.history.calls.length;
  i18n.setLocale("zh");
  await h.flush();
  eq(h.calls.length, beforeCalls, "Chinese switch makes no request");
  eq(h.location.search, beforeSearch, "Chinese switch keeps URL");
  eq(h.history.calls.length, beforeHistory, "Chinese switch keeps history");
  const zhPanel = document.getElementById("activity");
  eq(zhPanel.querySelector("h2").textContent, "最近动态", "Chinese latest heading");
  const zhRows = Array.from(zhPanel.querySelectorAll("ul.activities > li.activity"));
  eq(zhRows.length, 12, "Chinese latest rows");
  eq(zhRows[0].querySelector(".pill").textContent, "进行中", "Chinese unit status");
  eq(zhRows[0].querySelector("a.ref").textContent, "app#101", "Chinese issue raw");
  eq(zhRows[0].querySelector(".activity-body .muted").textContent, "engineer",
    "Chinese session raw");
  eq(zhRows[1].querySelector(".pill").textContent, "已落地", "Chinese landed status");
  eq(zhRows[2].querySelector(".tag").textContent, "用户决策", "Chinese user decision label");
  eq(zhRows[3].querySelector(".tag").textContent, "Agent 决策", "Chinese agent decision label");
  eq(zhRows[4].querySelector(".tag").textContent, "等你处理", "Chinese needs label");
  eq(zhRows[5].querySelector(".tag").textContent, "异常", "Chinese anomaly label");
  eq(zhRows[5].querySelector(".activity-text").textContent, "issue 没有登记",
    "Chinese anomaly kind");
  eq(zhRows[6].querySelector(".activity-body .muted").textContent, "任务", "Chinese task label");
  eq(zhRows[2].querySelector(".activity-text").getAttribute("title"), longQuestion,
    "Chinese decision full title raw");
  eq(zhRows[3].querySelector(".activity-text").textContent,
    "Agent choice <script>alert(1)</script>", "Chinese agent question raw");
  eq(zhPanel.querySelector("b"), null, "Chinese recorded markup not parsed");
  eq(zhPanel.querySelector("script"), null, "Chinese script text not parsed");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese keys in activity fixture");
  i18n.setLocale("en");
  await h.flush();

  const beforeUnitNode = document.querySelector(
    '#activity li[data-render-key="activity:unit:example/app:101"]'
  );
  const beforeDecisionNode = document.querySelector(
    '#activity li[data-render-key="activity:decision:example/app:201"]'
  );
  const beforeDashboard = h.dashboardCalls().length;
  unit101.session = "architect";
  await h.advance(5000);
  await h.flush();
  check(h.dashboardCalls().length > beforeDashboard, "refresh fetched dashboard");
  const afterUnitNode = document.querySelector(
    '#activity li[data-render-key="activity:unit:example/app:101"]'
  );
  const afterDecisionNode = document.querySelector(
    '#activity li[data-render-key="activity:decision:example/app:201"]'
  );
  check(afterUnitNode === beforeUnitNode, "unit activity node reused by render key");
  check(afterDecisionNode === beforeDecisionNode, "decision activity node reused by render key");
  check(afterUnitNode.textContent.includes("architect"), "reused node shows updated session");
  check(!afterUnitNode.textContent.includes("engineer"), "reused node drops old session");
  await h.cleanup();

  const emptyModel = {
    now: Date.parse("2026-12-20T12:00:00Z"),
    ctx: { single: true, now: Date.parse("2026-12-20T12:00:00Z") },
    attention: [], needs: [], units: [], finishedUnits: [], stageCounts: {}, activity: [],
  };
  const emptyBlocks = nowMod.nowView.blocks(emptyModel, {
    ui: patch.createUiStore(), locale: "en", navigate() {},
  });
  const emptyActivity = emptyBlocks.find((block) => block.key === "activity").build();
  eq(emptyActivity.id, "activity", "direct activity panel id");
  eq(emptyActivity.getAttribute("data-render-key"), "panel:activity",
    "direct activity panel render key");
  eq(emptyActivity.querySelector("h2").textContent, "Latest", "direct activity heading");
  eq(emptyActivity.querySelector(".empty").textContent, "Nothing recorded yet.",
    "empty activity state");
  eq(emptyActivity.querySelector("ul.activities"), null, "empty activity has no list");
  i18n.setLocale("zh");
  const zhEmptyActivity = nowMod.nowView.blocks(emptyModel, {
    ui: patch.createUiStore(), locale: "zh", navigate() {},
  }).find((block) => block.key === "activity").build();
  eq(zhEmptyActivity.querySelector(".empty").textContent, "还没有登记过任何事。",
    "Chinese empty activity state");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese keys in empty activity");
  i18n.setLocale("en");
`)
	})
}

// TestRedesignNowView verifies Now registration, default routing, the header
// badge, language updates and the registered view's attention navigation.
func TestRedesignNowView(t *testing.T) {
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
  for (const view of viewsMod.VIEWS.filter((entry) => entry.placeholder === true)) {
    eq(view.badge({ attention: [{ tone: "warn" }], units: [], needs: [] }), null,
      "placeholder badge for " + view.key);
    eq(view.blocks({}, {}).length, 0, "placeholder blocks for " + view.key);
  }
  const nowLink = document.querySelector('[data-view="now"]');
  eq(nowLink.getAttribute("aria-current"), "page", "Now is the default view");
  eq(nowLink.firstChild.textContent, "Now", "Now label");
  eq(Array.from(document.querySelectorAll("#content [data-block-key]"))
    .map((node) => node.getAttribute("data-block-key")), [
    "banner", "needs", "flow", "flight", "tasks", "queue",
    "sessions", "trains", "anomalies", "activity",
  ], "default view renders ten Now blocks");
  eq(document.title, "(1) devflow Dashboard", "title includes pending count");

  const badge = nowLink.querySelector(".badge");
  check(Boolean(badge), "Now badge exists");
  eq(badge.textContent, "2", "Now badge count");
  eq(badge.getAttribute("aria-label"), "2 attention items", "Now badge label");
  eq(badge.getAttribute("data-tone"), "critical", "Now badge tone");
  eq(nowMod.nowView.badge({ attention: [{ tone: "warn" }] }),
    { text: "1", label: "1 attention items", tone: "warn" }, "warn badge direct");
  eq(nowMod.nowView.badge({ attention: [] }), null, "no attention badge direct");
  eq(nowMod.nowView.badge(null), null, "null model badge");

  const beforeUrl = h.location.href;
  const beforeHistory = h.history.calls.length;
  const beforeRequests = h.calls.length;
  i18n.setLocale("zh");
  await h.flush();
  eq(document.documentElement.lang, "zh-CN", "language switch updates html lang");
  const zhLink = document.querySelector('[data-view="now"]');
  eq(zhLink.firstChild.textContent, "当前", "Chinese Now label");
  eq(zhLink.querySelector(".badge").getAttribute("aria-label"), "2 项需要关注",
    "Chinese badge label");
  eq(document.title, "(1) devflow Dashboard", "Chinese title keeps pending count");
  eq(h.location.href, beforeUrl, "language switch keeps URL");
  eq(h.history.calls.length, beforeHistory, "language switch keeps history");
  eq(h.calls.length, beforeRequests, "language switch sends no requests");
  i18n.setLocale("en");
  await h.flush();

  const chip = document.querySelector('[data-key="attention:unassigned"]');
  check(Boolean(chip), "unassigned attention chip exists");
  const beforeClickUrl = h.location.href;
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
  eq(Array.from(i18n.missingKeys()).sort(), [], "registered Now fixture has no missing Chinese keys");
  await h.cleanup();
`)
}

// TestRedesignNowIncremental verifies Now block signatures skip unchanged
// refreshes, rebuild only changed panels, preserve interactive state across
// locale and view switches, and dispatch render commit events.
func TestRedesignNowIncremental(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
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
    "sessions", "trains", "anomalies", "activity",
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
  check(document.getElementById("tasks").querySelector("h2").textContent.includes("任务"),
    "Chinese Tasks heading");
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
  await h.cleanup();
`)

	t.Run("needs signature tracks structured item kind id and project", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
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

// TestRedesignNowAccessibility verifies the responsive two-column layout,
// control sizing, accessible names, ARIA relationship and keyboard operation.
func TestRedesignNowAccessibility(t *testing.T) {
	t.Run("responsive columns and hit targets at five widths", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t,
			installPersistentConsoleErrorCapture(),
			redesignAddInitScript(redesignCSPCaptureSource),
		)
		for _, width := range []int{360, 400, 820, 1100, 1440} {
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
				t.Fatalf("emulate viewport %d: %v", width, err)
			}
			evaluateRedesignNowKernelChecks(t, ctx, `
  const longQuestion = "Long" + "x".repeat(170);
  const raw = baseRaw({
    projects: ["example/app"],
    waiting: [
      { ...mkWaiting("example/app", 1, "2026-12-20T11:00:00Z"), question: longQuestion },
      mkWaiting("example/app", 2, "2026-12-20T11:05:00Z"),
      mkWaiting("example/app", 3, "2026-12-20T11:10:00Z"),
    ],
    anomalies: [
      { project: "example/app", id: "a1", kind: "overdue",
        since: "2026-12-20T11:30:00Z", recipients: [] },
    ],
    active: {
      tasks: [],
      units: [
        mkUnit("example/app", 1, "In progress", {
          status_at: "2026-12-20T11:55:00Z",
          usual_seconds: 60,
          usual_count: 6,
          item: { id: 1, kind: "unit", title: longQuestion, issue: "example/app#1", status: "In progress" },
        }),
        mkUnit("example/app", 2, "Dispatched", { status_at: "2026-12-20T11:58:00Z" }),
      ],
    },
    sessions: [
      mkSession("session-" + "s".repeat(48), {
        last_recorded: "2026-12-20T11:59:30Z",
        last_received: "2026-12-20T11:59:00Z",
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
      reportBody: reportBody([reportTarget("main", [landing(5)])]),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const content = document.getElementById("content");
  const selectors = {
    banner: ".banner", needs: "#needs", flow: ".flow", flight: "#flight",
    tasks: "#tasks", queue: "#queue", sessions: "#sessions", trains: "#trains",
    anomalies: "#anomalies-now", activity: "#activity",
  };
  const rects = {};
  for (const [key, selector] of Object.entries(selectors)) {
    const node = content.querySelector(selector);
    check(Boolean(node), "block present: " + key);
    if (node) rects[key] = node.getBoundingClientRect();
  }
  const viewport = window.innerWidth;
  check(document.documentElement.scrollWidth <= viewport + 1,
    "document scroll width fits viewport " + viewport);
  check(document.body.scrollWidth <= viewport + 1,
    "body scroll width fits viewport " + viewport);
  for (const [key, rect] of Object.entries(rects)) {
    check(rect.left >= -1 && rect.right <= viewport + 1,
      key + " fits viewport at " + viewport);
  }
  const mainRect = rects.banner;
  if (viewport > 1080) {
    check(mainRect.width > rects.sessions.width + 80, "wide left column wider than right");
    check(Math.abs(rects.needs.width - mainRect.width) <= 2, "needs spans both columns");
    check(Math.abs(rects.flow.width - mainRect.width) <= 2, "flow spans both columns");
    check(rects.banner.right >= rects.activity.right - 1, "banner spans right edge");
    for (const key of ["tasks", "queue"]) {
      check(Math.abs(rects[key].left - rects.flight.left) <= 1, key + " in left column");
    }
    for (const key of ["trains", "anomalies", "activity"]) {
      check(Math.abs(rects[key].left - rects.sessions.left) <= 1, key + " in right column");
    }
    check(rects.sessions.left >= rects.flight.right, "right column starts after left column");
  } else {
    for (const [key, rect] of Object.entries(rects)) {
      check(Math.abs(rect.left - mainRect.left) <= 1, key + " single column left at " + viewport);
      check(Math.abs(rect.width - mainRect.width) <= 2, key + " single column width at " + viewport);
    }
  }
  const rowLine = document.querySelector("#flight .urow-line");
  check(Boolean(rowLine) && rowLine.getBoundingClientRect().height >= 38,
    "unit row is at least 38px high");
  for (const selector of [".banner .chip", "#flight .row-toggle", "#tasks .row-toggle", "#tasks .link"]) {
    const control = document.querySelector(selector);
    check(Boolean(control), "sized control present: " + selector);
    if (control) {
      const rect = control.getBoundingClientRect();
      check(rect.width >= 24 && rect.height >= 24,
        "control hit area at least 24px: " + selector);
    }
  }
  check(h.calls.every((call) => call.method === "GET"), "layout fixture only sends GET");
  await h.cleanup();
`)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("keyboard controls names and ARIA state", func(t *testing.T) {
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
      reportBody: reportBody([reportTarget("main", [landing(5)])]),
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
    "#trains .train summary", "#needs .pager-more", "#anomalies-now .link",
  ];
  for (const selector of required) {
    const control = content.querySelector(selector);
    check(Boolean(control), "required keyboard control present: " + selector);
    if (control) {
      check(control.tabIndex >= 0, "required control tabbable: " + selector);
      const rect = control.getBoundingClientRect();
      check(rect.width >= 24 && rect.height >= 24, "required control target >=24px: " + selector);
    }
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
  const targetSummary = content.querySelector("#trains .train summary");
  eq(targetSummary.getAttribute("aria-expanded"), "false", "target summary starts collapsed");
  check(Boolean(document.getElementById(targetSummary.getAttribute("aria-controls"))),
    "target summary controls detail body");
  for (const row of Array.from(content.querySelectorAll(".urow-line")).filter(visible)) {
    check(row.getBoundingClientRect().height >= 38, "visible unit row >=38px");
  }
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

		focus(".banner .chip")
		press("\t")
		expect(`document.activeElement && document.activeElement !== document.querySelector(".banner .chip") && content.contains(document.activeElement) && document.activeElement.getAttribute("data-focus-key") !== null`,
			"Tab moves from the banner chip to another Now control")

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

		focus("#needs .pager-more")
		press("\r")
		flush()
		expect(`document.querySelectorAll("#needs details.disclosure").length === 20`,
			"Enter activates the Needs pager")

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

		focus("#trains .train summary")
		press("\r")
		flush()
		expect(`document.querySelector("#trains .train details").open === true && document.querySelector("#trains .train summary").getAttribute("aria-expanded") === "true"`,
			"Enter opens the focused train target")

		onlyGet := homepageEval[bool](t, ctx, `(() => globalThis.__nowA11y.h.calls.every((call) => call.method === "GET"))()`)
		if !onlyGet {
			t.Error("keyboard fixture sent a non-GET request")
		}
		homepageEval[bool](t, ctx, `(async () => {
  await globalThis.__nowA11y.h.cleanup();
  return true;
})()`)
		assertRedesignClean(t, ctx)
	})
}

// redesignNowStressNamesJS renders the Now view in Chinese on the stress data
// that makeStress(nowMs) returns, opens one of each kind of disclosure, and
// checks the accessible names and tooltips for a half-width comma or
// semicolon next to Chinese text.
const redesignNowStressNamesJS = `
  const nowMs = Date.parse("2026-12-20T12:00:00Z");
  const set = makeStress(nowMs);
  const notFound = () => jsonResponse(404, { type: "urn:devflow:not-found" });
  const respond = (call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, set.dashboard);
    const entry = set.trains[urlProject(url)];
    if (url.startsWith("/api/v1/observe/trains/")) {
      const detail = entry && entry.details ? entry.details[urlTarget(url)] : null;
      return detail ? jsonResponse(200, detail) : notFound();
    }
    if (url.startsWith("/api/v1/observe/trains?")) return entry ? jsonResponse(200, entry.fleet) : notFound();
    if (url.startsWith("/api/v1/observe/report?")) return entry ? jsonResponse(200, entry.report) : notFound();
    return notFound();
  };
  const h = makeHarness({ responder: respond, now: nowMs, locale: "zh" });
  // A toggled details element reports in a task of its own, after the
  // microtasks the harness flushes.
  const settle = async () => {
    for (let round = 0; round < 4; round += 1) {
      await h.flush();
      await new Promise((resolve) => {
        const channel = new MessageChannel();
        channel.port1.onmessage = () => resolve();
        channel.port2.postMessage(0);
      });
    }
    await h.flush();
  };
  h.create({ views: nowViews(h) }).start();
  await settle();
  eq(document.documentElement.lang, "zh-CN", "the page is in Chinese");
  check(document.querySelectorAll("#flight .urow").length > 0, "In flight shows the stress units");
  check(document.querySelectorAll("#trains .train").length > 0, "Merge train shows the stress targets");
  for (const selector of [
    "#needs details.disclosure > summary",
    "#flight .urow .row-toggle",
    "#tasks article.task .task-head .row-toggle",
    "#queue details.disclosure > summary",
    "#sessions .session details.disclosure > summary",
    "#trains .train details.disclosure > summary",
  ]) {
    const node = document.querySelector(selector);
    check(Boolean(node), "found " + selector);
    if (node) {
      node.click();
      await settle();
    }
  }
  check(Boolean(document.querySelector("#flight dl.details")), "a unit shows its details");
  check(Boolean(document.querySelector("#tasks .task-body .urow")), "a task shows its units");
  check(Boolean(document.querySelector("#trains .train details[open]")), "a train target is open");

  const chinese = /[\u3000-\u303f\u3400-\u9fff\uf900-\ufaff\uff00-\uffef]/;
  // A half-width comma or semicolon whose nearest character on either side
  // is Chinese joins Chinese parts.
  const halfWidthJoin = (value) => {
    for (let at = 0; at < value.length; at += 1) {
      if (value[at] !== "," && value[at] !== ";") continue;
      let left = at - 1;
      while (left >= 0 && /\s/.test(value[left])) left -= 1;
      let right = at + 1;
      while (right < value.length && /\s/.test(value[right])) right += 1;
      if ((left >= 0 && chinese.test(value[left])) || (right < value.length && chinese.test(value[right]))) {
        return true;
      }
    }
    return false;
  };
  eq([
    halfWidthJoin("已更新, 3 秒前"),
    halfWidthJoin("2 排队; 10 个里 2 个已落地"),
    halfWidthJoin("Fix a, b 的详情"),
    halfWidthJoin("共 1,234 个单元"),
    halfWidthJoin("Migrate the pipeline, including retries; then land"),
  ], [true, true, false, false, false], "the check tells Chinese parts from numbers and ledger text");

  const names = [];
  for (const node of document.querySelectorAll("header.topbar, header.topbar *, #content, #content *")) {
    for (const attr of ["aria-label", "title", "alt", "aria-description", "aria-roledescription", "placeholder"]) {
      const value = node.getAttribute(attr);
      if (value) names.push({ attr, value });
    }
    const labelledBy = node.getAttribute("aria-labelledby");
    if (labelledBy) {
      const value = labelledBy.split(/\s+/)
        .map((id) => (document.getElementById(id) ? document.getElementById(id).textContent : ""))
        .join(" ");
      names.push({ attr: "aria-labelledby", value });
    }
  }
  check(names.length > 200, "the stress data yields many accessible names: " + names.length);
  check(names.filter((name) => chinese.test(name.value)).length > 50,
    "many accessible names are in Chinese");
  eq(names.filter((name) => halfWidthJoin(name.value)).map((name) => name.attr + ": " + name.value), [],
    "no accessible name or tooltip joins Chinese parts with a half-width comma or semicolon");
  await h.cleanup();
`

// TestRedesignNowStressAccessibleNames checks on the stress data that, in
// Chinese, no accessible name or tooltip of the Now view joins its parts with a
// half-width comma or semicolon next to Chinese text.
func TestRedesignNowStressAccessibleNames(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("testdata", "redesign", "stress.js"))
	if err != nil {
		t.Fatalf("reading the stress data: %v", err)
	}
	ctx := openRedesignKernelTestPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("setting viewport: %v", err)
	}
	evaluateRedesignNowKernelChecks(t, ctx, "\n  const makeStress = (() => {\n"+string(source)+"\n  return stressData;\n  })();\n"+redesignNowStressNamesJS)
}
