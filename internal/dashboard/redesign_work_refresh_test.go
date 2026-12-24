package dashboard

import "testing"

// redesignWorkControllerHelpers drives the real kernel with the registered
// views, a controlled server clock and the page's manual timers.
const redesignWorkControllerHelpers = `
  const timerState = globalThis[Symbol.for("devflow.testkit.browser.timers")];
  const jsonReply = (status, body) => ({
    status: status,
    ok: status >= 200 && status < 300,
    json: async () => body,
    text: async () => JSON.stringify(body),
  });
  const startWorkController = (options) => {
    const o = options || {};
    const calls = [];
    const harness = { calls: calls, serverNow: o.serverNow || NOW_MS, raw: o.raw, fleet: o.fleet || [] };
    const fetchImpl = (input) => {
      const url = String(input);
      calls.push(url);
      if (url === "/api/v1/dashboard" || url.startsWith("/api/v1/dashboard?")) {
        return Promise.resolve(jsonReply(200, { ...harness.raw(harness.serverNow) }));
      }
      if (url.startsWith("/api/v1/observe/trains?")) {
        return Promise.resolve(jsonReply(200, { schema: "devflow.observe.fleet/v1", targets: harness.fleet }));
      }
      if (url.startsWith("/api/v1/observe/report?")) {
        return Promise.resolve(jsonReply(200, {
          schema: "devflow.observe.report/v1", from: NOW_ISO, to: NOW_ISO, targets: [], total: {}, errors: [],
        }));
      }
      return Promise.resolve(jsonReply(404, { type: "urn:devflow:not-found" }));
    };
    const search = o.search || "?view=work";
    harness.controller = kernel.createController({
      doc: document,
      win: window,
      fetchImpl: fetchImpl,
      now: () => harness.serverNow,
      timers: window,
      storage: { getItem() { return null; }, setItem() {} },
      history: { pushState() {}, replaceState() {} },
      location: { search: search, pathname: "/redesign/", href: "http://local/redesign/" + search },
    });
    harness.dashboardCalls = () => calls.filter((url) => url === "/api/v1/dashboard" || url.startsWith("/api/v1/dashboard?")).length;
    harness.advance = async (ms) => {
      harness.serverNow += ms;
      await timerState.advance(ms);
      await flush();
    };
    return harness;
  };
  const untilFrame = async (predicate) => {
    for (let frame = 0; frame < 100 && !predicate(); frame += 1) {
      await new Promise((resolve) => requestAnimationFrame(() => resolve()));
      await flush();
    }
    return predicate();
  };
`

// TestRedesignWorkRefresh checks that content revealed after a refresh shows current data and that refresh rounds update times and the header.
func TestRedesignWorkRefresh(t *testing.T) {
	t.Parallel()
	t.Run("rows revealed by a pager show current data", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const queued = [];
  for (let id = 1; id <= 12; id += 1) queued.push(mkUnit(app, id, "Dispatched"));
  const raw = workRaw(queued);
  const board = mountWork(raw);
  const column = () => board.root.querySelector('.board-column[data-stage="queued"]');
  eq(column().querySelectorAll(".card").length, 8, "queued shows eight cards");
  const changed = clone(raw);
  changed.active.units.find((unit) => unit.item.id === 10).item.title = "Fresh hidden title";
  eq(board.load(changed).changed, false, "a change to a hidden card keeps the signature");
  column().querySelector(".pager-more").click();
  eq(
    textOfNode(board.root.querySelector('.card[data-key="card:example/app:10"] .card-text')),
    "Fresh hidden title",
    "the card revealed by Show more carries the current title",
  );

  const units = [];
  for (let id = 100; id < 114; id += 1) units.push(mkUnit(app, id, "Dispatched"));
  const planRaw = workRaw([], { active: { tasks: [workTask(app, 900, "Plan task", "architect", units)], units: [] } });
  const plan = mountWork(planRaw, { layout: "plan" });
  const ready = () => plan.root.querySelector('.plan-column[data-key="plan:task:example/app:900:ready"]');
  eq(ready().querySelectorAll(".plan-node").length, 10, "ready column shows ten nodes");
  const planChanged = clone(planRaw);
  planChanged.active.tasks[0].units.find((unit) => unit.item.id === 112).item.title = "Fresh hidden node";
  eq(plan.load(planChanged).changed, false, "a change to a hidden node keeps the signature");
  ready().querySelector(".pager-more").click();
  eq(
    textOfNode(plan.root.querySelector('.plan-node[data-unit="example/app:112"] .plan-node-title')),
    "Fresh hidden node",
    "the node revealed by Show more carries the current title",
  );
`)
	})

	t.Run("collapsed cards and plan groups open with current data", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const waitOf = (reason) => [{ kind: "answer", waited_session: "architect", reason: reason, started_at: iso(NOW_MS - 60000), work_item: null }];
  const unit = mkUnit(app, 40, "In progress");
  unit.waits = waitOf("Old reason");
  const raw = workRaw([unit]);
  const board = mountWork(raw);
  const card = () => board.root.querySelector('.card[data-key="card:example/app:40"]');
  const detailText = () => String(textOfNode(card().querySelector(".card-detail")));
  const second = clone(raw);
  second.active.units[0].waits = waitOf("Second reason");
  board.load(second);
  card().click();
  check(detailText().includes("Second reason") && !detailText().includes("Old reason"), "first expand shows the current wait reason: " + detailText());
  card().click();
  const third = clone(second);
  third.active.units[0].waits = waitOf("Third reason");
  board.load(third);
  card().click();
  check(detailText().includes("Third reason") && !detailText().includes("Second reason"), "expand after a collapse shows the current wait reason: " + detailText());

  const moving = mkUnit(app, 1, "In progress");
  const waiting = mkUnit(app, 2, "Dispatched");
  waiting.item.title = "B old";
  const planRaw = workRaw([], {
    active: { tasks: [workTask(app, 10, "Task A", "architect", [moving]), workTask(app, 11, "Task B", "architect", [waiting])], units: [] },
  });
  const plan = mountWork(planRaw, { layout: "plan" });
  const toggleB = () => plan.root.querySelector('[data-focus-key="plan:task:example/app:11"]');
  const nodeTitle = () => textOfNode(plan.root.querySelector('.plan-node[data-unit="example/app:2"] .plan-node-title'));
  eq(attrOfNode(toggleB(), "aria-expanded"), "false", "task B starts closed");
  const retitle = (source, title) => {
    const next = clone(source);
    next.active.tasks[1].units[0].item.title = title;
    next.active.tasks[1].all_units[0].item.title = title;
    return next;
  };
  const planSecond = retitle(planRaw, "B new");
  plan.load(planSecond);
  toggleB().click();
  eq(nodeTitle(), "B new", "opening a closed task shows its current units");
  toggleB().click();
  plan.load(retitle(planSecond, "B third"));
  toggleB().click();
  eq(nodeTitle(), "B third", "reopening a task shows its current units");
`)
	})

	t.Run("plan default stays on the task first shown", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const raw = workRaw([], {
    active: {
      tasks: [
        workTask(app, 10, "Task A", "architect", [mkUnit(app, 1, "In progress")]),
        workTask(app, 11, "Task B", "architect", [mkUnit(app, 2, "Dispatched")]),
      ],
      units: [],
    },
  });
  const plan = mountWork(raw, { layout: "plan" });
  const groups = () => Array.from(plan.root.querySelectorAll(".plan-group")).map((group) => ({
    key: group.getAttribute("data-key"),
    expanded: group.querySelector(".plan-toggle").getAttribute("aria-expanded"),
    hidden: group.querySelector(".disclosure-body").hidden,
    grid: Boolean(group.querySelector(".plan-grid")),
  }));
  const expected = [
    { key: "plan:task:example/app:10", expanded: "true", hidden: false, grid: true },
    { key: "plan:task:example/app:11", expanded: "false", hidden: true, grid: false },
  ];
  eq(groups(), expected, "first render opens the task with moving units");
  eq(plan.ui.get("plan:default", null), "plan:task:example/app:10", "first render records the default task");
  const next = clone(raw);
  for (const list of [next.active.tasks[0].units, next.active.tasks[0].all_units]) list[0].item.status = "Dispatched";
  for (const list of [next.active.tasks[1].units, next.active.tasks[1].all_units]) list[0].item.status = "In progress";
  plan.load(next);
  eq(groups(), expected, "the first default stays open and every toggle matches its body after the moving task changes");
`)
	})

	t.Run("plan default is chosen again when the default task leaves the list", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, redesignWorkControllerHelpers+`
  i18n.setLocale("en");
  const app = "example/app";
  const task = (id, unitId, status) => workTask(app, id, "Task " + id, "architect", [mkUnit(app, unitId, status)]);
  let tasks = [task(10, 1, "In progress"), task(11, 2, "Dispatched"), task(12, 3, "Dispatched")];
  const harness = startWorkController({
    search: "?view=work&layout=plan",
    raw: () => workRaw([], { projects: [app], active: { tasks: tasks, units: [] } }),
  });
  harness.controller.start();
  await flush();
  const keyOf = (id) => "plan:task:example/app:" + id;
  const groups = () => Array.from(document.querySelectorAll("#content .plan-group")).map((group) => ({
    key: group.getAttribute("data-key"),
    expanded: group.querySelector(".plan-toggle").getAttribute("aria-expanded"),
    hidden: group.querySelector(".disclosure-body").hidden,
    grid: Boolean(group.querySelector(".plan-grid")),
  }));
  const open = (id) => ({ key: keyOf(id), expanded: "true", hidden: false, grid: true });
  const closed = (id) => ({ key: keyOf(id), expanded: "false", hidden: true, grid: false });
  const toggle = (id) => document.querySelector('#content .plan-toggle[data-focus-key="' + keyOf(id) + '"]');
  eq(groups(), [open(10), closed(11), closed(12)], "the first Plan opens the task with a moving unit");

  tasks = [task(11, 2, "Dispatched"), task(12, 3, "In progress")];
  await harness.advance(5000);
  eq(harness.dashboardCalls(), 2, "the refresh timer fetched the dashboard once more");
  eq(groups(), [closed(11), open(12)], "after the default task left the list, the task with a moving unit opens");

  tasks = [task(11, 2, "In progress"), task(12, 3, "Dispatched")];
  await harness.advance(5000);
  eq(groups(), [closed(11), open(12)], "the default chosen again stays on its task when another task starts moving");

  toggle(11).click();
  toggle(11).click();
  eq(groups(), [closed(11), open(12)], "task 11 is collapsed by hand");
  tasks = [task(11, 2, "In progress"), task(13, 4, "Dispatched")];
  await harness.advance(5000);
  eq(harness.dashboardCalls(), 4, "two more refresh rounds");
  eq(groups(), [closed(11), closed(13)], "a task collapsed by hand stays collapsed when the default is chosen again");
  harness.controller.stop();
  await flush();
`)
	})

	t.Run("relative times move on the refresh timer", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, redesignWorkControllerHelpers+`
  i18n.setLocale("en");
  const app = "example/app";
  const crossing = mkUnit(app, 1, "In progress", { status_at: "2026-12-20T11:01:00Z" });
  const steady = mkUnit(app, 2, "In progress", { status_at: "2026-12-20T10:30:30Z" });
  const harness = startWorkController({
    serverNow: Date.parse("2026-12-20T12:00:58Z"),
    raw: (ms) => ({ ...workRaw([crossing, steady], { projects: [app] }), now: new Date(ms).toISOString() }),
  });
  harness.controller.start();
  await flush();
  const card = (id) => document.querySelector('#content .card[data-key="card:example/app:' + id + '"]');
  const elapsedOf = (id) => textOfNode(card(id) && card(id).querySelector(".elapsed-value"));
  eq([elapsedOf(1), elapsedOf(2)], ["59m", "1h 30m"], "initial relative times");
  const steadyNode = card(2);
  const records = [];
  const observer = new MutationObserver((batch) => { for (const record of batch) records.push(record); });
  observer.observe(document.getElementById("content"), { subtree: true, childList: true, attributes: true, characterData: true });
  await harness.advance(5000);
  for (const record of observer.takeRecords()) records.push(record);
  observer.disconnect();
  eq(harness.dashboardCalls(), 2, "the refresh timer fetched the dashboard once more");
  eq([elapsedOf(1), elapsedOf(2)], ["1h", "1h 30m"], "the time that crossed the hour moved on the refresh");
  check(card(2) === steadyNode, "the card whose time did not change is the same node");
  const changedCard = card(1);
  const outside = records.filter((record) => {
    const target = record.target.nodeType === 1 ? record.target : record.target.parentElement;
    return !(target && changedCard && changedCard.contains(target));
  });
  eq(outside.map((record) => record.type + ":" + (record.target.nodeType === 1 ? record.target.className : record.target.parentElement && record.target.parentElement.className)), [], "only the changed card was touched");
  harness.controller.stop();
  await flush();
`)
	})

	t.Run("observe round while Work is shown refreshes the header badge", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, redesignWorkControllerHelpers+`
  i18n.setLocale("en");
  const app = "example/app";
  const target = (broken) => ({
    target: "main", source: "test", phase: "idle", cursor: 1, head: "head-main", next_base: "base-main",
    open_segments: 0, failed_segments: 0, broken: broken, paused: false, observed_at: NOW_ISO,
  });
  const harness = startWorkController({
    raw: () => workRaw([mkUnit(app, 1, "In progress")], { projects: [app] }),
    fleet: [target(false)],
  });
  const fleetCalls = () => harness.calls.filter((url) => url.startsWith("/api/v1/observe/trains?")).length;
  const nowBadge = () => {
    const node = document.querySelector('#views a[data-view="now"] .badge');
    return node ? { text: node.textContent, tone: node.getAttribute("data-tone") } : null;
  };
  const workEntry = viewsMod.VIEWS.find((view) => view.key === "work");
  const renders = { blocks: 0, builds: 0 };
  const workBlocks = workEntry.blocks;
  workEntry.blocks = function (...args) {
    renders.blocks += 1;
    return workBlocks.apply(this, args).map((block) => ({
      ...block,
      build() {
        renders.builds += 1;
        return block.build();
      },
    }));
  };
  harness.controller.start();
  check(await untilFrame(() => fleetCalls() === 1), "the first observe round asked for the fleet");
  await flush();
  check(Boolean(document.querySelector("#content #work")), "Work view is shown");
  check(renders.builds === 1, "the first round built Work once: " + JSON.stringify(renders));
  const before = nowBadge();
  const rendersBefore = { ...renders };
  harness.fleet = [target(true)];
  await harness.advance(5000);
  check(await untilFrame(() => fleetCalls() === 2 && nowBadge() !== null && nowBadge().tone === "critical"), "the next observe round reached the header");
  eq(harness.dashboardCalls(), 2, "one more dashboard round");
  eq(renders, rendersBefore, "an observe round with unchanged dashboard data does not render the Work view");
  const after = nowBadge();
  check(Boolean(after) && after.tone === "critical", "a broken train shows on the Now badge while Work is shown: " + JSON.stringify(after));
  check(Number(after && after.text) === Number(before ? before.text : 0) + 1, "the Now badge counts the broken train: " + JSON.stringify([before, after]));
  harness.controller.stop();
  await flush();
`)
	})
}
