package dashboard

import (
	"fmt"
	"testing"

	"github.com/chromedp/chromedp"
)

// redesignWorkMountHelpers renders the Work view the way the kernel does: a
// change of page state renders the latest model again synchronously.
const redesignWorkMountHelpers = `
  const workView = work.workView;
  const clone = (value) => JSON.parse(JSON.stringify(value));
  const mountWork = (raw, options) => {
    const o = options || {};
    const uiStore = o.ui || patch.createUiStore();
    let root = o.root;
    if (!root) {
      root = document.createElement("div");
      if (o.width) root.style.width = o.width;
      document.body.appendChild(root);
    }
    const renderer = patch.createRenderer({ root: root, document: document, window: window });
    const state = { root: root, ui: uiStore, layout: o.layout || "board", project: o.project || "", model: null, renders: 0 };
    const page = kernelUi(uiStore, () => {
      state.renders += 1;
      const result = renderer.render(workView, state.model, state.ctx());
      check(result.ok, "work render ok: " + (result.error ? result.error.message : ""));
      return result;
    });
    state.ctx = () => ({
      model: state.model,
      view: "work",
      project: state.project,
      layout: state.layout,
      ui: page.ui,
      locale: i18n.locale(),
      lastSeen: 0,
      navigate(view, layout) {
        if (o.followLayout && layout) {
          state.layout = layout;
          state.render();
        }
      },
      rerender() { page.render(); },
      refreshNow() { return Promise.resolve(false); },
      ensureTrainDetail() { return Promise.resolve(null); },
    });
    state.render = page.render;
    state.load = (nextRaw) => {
      state.model = modelMod.buildModel(nextRaw, state.project, {}, { now: NOW_MS });
      return state.render();
    };
    state.load(raw);
    return state;
  };
  const workRaw = (units, extra) => ({
    now: NOW_ISO,
    projects: ["example/app", "example/web"],
    waiting: [],
    anomalies: [],
    stats: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: units },
    ...(extra || {}),
  });
  const workTask = (project, id, title, owner, units) => ({
    project: project,
    item: mkItem(id, "task", "In progress", project, title),
    owner: owner,
    waits: [],
    units: units,
    all_units: units,
    total_units: units.length,
    landed_units: 0,
  });
`

func evaluateRedesignWorkLayout(t *testing.T, body string, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := openRedesignKernelTestPage(t, actions...)
	evaluateRedesignWorkChecks(t, ctx, redesignWorkMountHelpers+body)
}

// TestRedesignWorkBoardLayout checks the parts a card and a done card show, a boarded card and the references to other projects.
func TestRedesignWorkBoardLayout(t *testing.T) {
	t.Parallel()
	t.Run("cards and done cards show their parts", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const web = "example/web";
  const taskItem = mkItem(900, "task", "In progress", app, "Task Nine Hundred");
  const long = mkUnit(app, 41, "In progress", { usual_seconds: 100, status_at: iso(NOW_MS - 1000 * 1000) });
  long.session = "engineer-2";
  long.waits = [{ kind: "answer", waited_session: "architect", reason: "Why", started_at: iso(NOW_MS - 60000), work_item: null }];
  const dep = mkUnit(app, 42, "Dispatched", { blocked: [mkDep(app, 41)] });
  const returned = mkUnit(app, 44, "Returned");
  const paused = mkUnit(web, 45, "Paused");
  const raw = workRaw([long, dep, returned, paused], {
    finished: [
      { project: app, item: mkItem(201, "unit", "Landed", app, "Done with task"), ended_at: iso(NOW_MS - 3600000), task: taskItem, session: "engineer-7" },
    ],
  });
  const content = document.getElementById("content");
  content.replaceChildren();
  const state = mountWork(raw, { root: content });
  const card = (key) => content.querySelector('.card[data-key="card:' + key + '"]');
  const column = (stage) => content.querySelector('.board-column[data-stage="' + stage + '"]');

  eq(content.querySelectorAll("#work .card .project").length, 0, "cards carry no project badge with several projects");
  const longCard = card("example/app:41");
  eq(
    Array.from(longCard.querySelector(".card-foot").children).map((node) => node.classList.contains("elapsed") ? "elapsed" : node.textContent),
    ["elapsed", "5× usual", "1 waiting"],
    "card foot carries time, the short long cue and the wait count",
  );
  eq(
    ["title", "role", "aria-label"].map((name) => attrOfNode(longCard.querySelector(".stuck-cue"), name)),
    ["Unusually long (5× usual)", "img", "Unusually long (5× usual)"],
    "long cue keeps the full wording in its tooltip and accessible name",
  );
  eq(attrOfNode(longCard, "aria-label"), "example/app#41 unit 41, In progress, Unusually long (5× usual)", "long card names the full cue");
  const firstDone = column("done").querySelector(".card");
  eq(
    Array.from(firstDone.querySelector(".card-meta").children).map((node) => node.classList.contains("pill") ? "pill" : node.className),
    ["pill", "muted card-time", "muted card-session", "muted nowrap card-task"],
    "done meta: status, time, session and task",
  );

  i18n.setLocale("zh");
  state.render();
  const pausedCard = card("example/web:45");
  check(Boolean(column("other") && column("other").contains(pausedCard)), "unknown status sits in Other");
  eq(textOfNode(pausedCard && pausedCard.querySelector(".pill")), "Paused", "unknown status shows as recorded in Chinese");
  eq(attrOfNode(pausedCard, "aria-label"), "example/web#45 unit 45，Paused", "unknown status keeps its recorded name in the card label");
  const names = Array.from(content.querySelectorAll("#work .card[aria-label], #work .board-column[aria-label]"))
    .map((node) => node.getAttribute("aria-label"));
  check(names.length > 6, "Chinese accessible names collected: " + names.length);
  eq(names.filter((name) => name.includes(",")), [], "no Chinese card or column name has a half-width comma");
  i18n.setLocale("en");
`)
	})

	t.Run("boarded card shows its boarded time and no check PR link when no segment matches", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const boarded = mkUnit(app, 61, "Boarded", { usual_seconds: 1200, status_at: iso(NOW_MS - 600000) });
  const raw = workRaw([boarded, mkUnit(app, 62, "Approved")]);
  const observe = {
    [app]: {
      fleet: { targets: [{ target: "main", phase: "checking", open_segments: 1, failed_segments: 0 }] },
      report: null,
      details: {
        main: {
          target: "main",
          segments: [{ id: 5, position: 1, kind: "fix", state: "checking", phase: "checking", tag: "seg-61", requested_by: "engineer", age_seconds: 600 }],
        },
      },
    },
  };
  const store = patch.createUiStore();
  store.set("card:example/app:61", true);
  const root = document.createElement("div");
  document.body.appendChild(root);
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const model = modelMod.buildModel(raw, "", observe, { now: NOW_MS });
  check(model.trains.length > 0 && model.trains[0].targets.length === 1, "model carries the train of the boarded unit");
  const ctx = {
    model: model, view: "work", project: "", layout: "board", ui: store, locale: "en", lastSeen: 0,
    navigate() {}, rerender() {}, refreshNow() { return Promise.resolve(false); }, ensureTrainDetail() { return Promise.resolve(null); },
  };
  check(renderer.render(work.workView, model, ctx).ok, "boarded render ok");
  const card = root.querySelector('.card[data-key="card:example/app:61"]');
  check(Boolean(card && root.querySelector('.board-column[data-stage="ready"]').contains(card)), "boarded card sits in Ready to land");
  eq(textOfNode(card.querySelector(".card-meta .pill")), "Boarded", "card says the unit is boarded");
  eq(
    Array.from(card.querySelector(".card-foot").children).map((node) => node.className),
    ["elapsed"],
    "card foot shows the time since boarding without a check PR link",
  );
  eq(textOfNode(card.querySelector(".card-foot .elapsed-value")), "10m", "card shows how long the unit has been boarded");
  const text = card.textContent;
  for (const word of ["seg-61", "position", "Position", "checking", "Checking", "queue", "Queue", "#5"]) {
    check(!text.includes(word), "boarded card and its detail carry no train field: " + word);
  }
`)
	})

	t.Run("single project keeps the repository of other projects", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const web = "example/web";
  const blocker = mkUnit(app, 12, "In progress");
  const webTarget = { kind: "dependency", text: "wait for web", item: mkItem(999, "unit", "In progress", web, "Web blocker") };
  const unit = mkUnit(app, 20, "Dispatched", { blocked: [mkDep(app, 12), webTarget] });
  unit.waits = [{
    kind: "conflict",
    waited_item: mkItem(77, "unit", "Submitted", web, "Web conflict"),
    reason: "same files",
    started_at: iso(NOW_MS - 60000),
    work_item: null,
  }];
  const raw = workRaw([blocker, unit, mkUnit(web, 999, "In progress")]);
  const store = patch.createUiStore();
  store.set("card:example/app:20", true);
  const state = mountWork(raw, { project: app, ui: store });
  const card = state.root.querySelector('.card[data-key="card:example/app:20"]');
  eq(
    Array.from(card.querySelectorAll(".card-foot .waits-for .dep .ref")).map((node) => [node.textContent, textOfNode(node.querySelector(".ref-repo"))]),
    [["#12", null], ["web#999", "web"]],
    "card chips: same project #N, other project repo#N",
  );
  const blockedRow = Array.from(card.querySelectorAll(".card-detail .detail-row"))
    .find((row) => row.querySelector("dt").textContent === "Blocked by");
  eq(
    blockedRow ? Array.from(blockedRow.querySelectorAll(".ref")).map((node) => node.textContent) : null,
    ["#12", "web#999"],
    "Blocked by keeps the other project's repository",
  );
  check(card.textContent.includes("Waiting because of a conflict with web#77"), "wait phrase keeps the other project's repository");
  state.layout = "plan";
  store.set("plan:task:root@" + app, true);
  store.set("plan:selected", "example/app:20");
  state.render();
  const selected = state.root.querySelector(".plan-selected");
  const selectedRow = selected
    ? Array.from(selected.querySelectorAll(".detail-row")).find((row) => row.querySelector("dt").textContent === "Blocked by")
    : null;
  eq(
    selectedRow ? Array.from(selectedRow.querySelectorAll(".ref")).map((node) => node.textContent) : null,
    ["#12", "web#999"],
    "Plan selected detail keeps the other project's repository",
  );
  eq(
    textOfNode(state.root.querySelector('.plan-node[data-unit="example/app:20"] .plan-node-ref')),
    "#20",
    "Plan node of the selected project writes #N",
  );
`)
	})
}

// TestRedesignWorkPlanLayout checks that Plan nodes and task summaries keep full names in their tooltips, mark long units in text and order nodes by the demo's rules.
func TestRedesignWorkPlanLayout(t *testing.T) {
	t.Parallel()
	t.Run("nodes and summaries keep full names and mark long units in text", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const longName = "engineer-with-an-unusually-long-session-name-for-the-nightly-migration-rehearsal";
  const longTitle = "Migrate the notification delivery pipeline to the unified event contract, including retries, shelving, wake confirmation and every legacy call site";
  const a1 = mkUnit(app, 41, "In progress", { usual_seconds: 100, status_at: iso(NOW_MS - 1000 * 1000) });
  a1.session = longName;
  const a2 = mkUnit(app, 42, "Returned");
  const a3 = mkUnit(app, 43, "In progress");
  const raw = workRaw([], { active: { tasks: [workTask(app, 1, longTitle, longName, [a1, a2, a3])], units: [] } });
  const state = mountWork(raw, { layout: "plan", width: "1100px" });
  const node = (id) => state.root.querySelector('.plan-node[data-unit="example/app:' + id + '"]');
  eq(textOfNode(node(41).querySelector(".plan-node-cue")), "Unusually long (5× usual)", "long node carries the cue as text");
  eq(node(42).querySelector(".plan-node-cue"), null, "warning node has no long cue");
  check(node(42).textContent.includes("Returned"), "warning node names its status");
  eq(node(43).querySelector(".plan-node-cue"), null, "normal node has no long cue");
  eq(attrOfNode(node(41), "title"), "example/app#41 unit 41", "node tooltip carries the full issue and title");

  const session = node(41).querySelector(".plan-node-session");
  check(Boolean(session), "node session has its own element");
  eq(attrOfNode(session, "title"), longName, "node session keeps the full name in its tooltip");
  eq(textOfNode(session), longName, "node session shows the whole name");

  const summary = state.root.querySelector('.plan-group[data-key="plan:task:example/app:1"] .plan-task');
  eq(attrOfNode(summary.querySelector(".task-title"), "title"), longTitle, "task title keeps the full text in its tooltip");
  eq(attrOfNode(summary.querySelector(".plan-owner"), "title"), "owner " + longName, "owner keeps the full name in its tooltip");
`)
	})

	t.Run("flight nodes with the same unblocks count order by number, not project", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const web = "example/web";
  const roots = [mkUnit(web, 5, "In progress"), mkUnit(app, 7, "In progress"), mkUnit(web, 3, "In progress"), mkUnit(app, 9, "Submitted")];
  const store = patch.createUiStore();
  store.set("plan:task:root", true);
  const state = mountWork(workRaw(roots), { layout: "plan", ui: store });
  eq(
    Array.from(state.root.querySelectorAll('.plan-group[data-section="root"] .plan-column[data-group="flight"] .plan-node'))
      .map((node) => node.getAttribute("data-unit")),
    ["example/web:3", "example/web:5", "example/app:7", "example/app:9"],
    "same unblocks count orders by number, not project",
  );
`)
	})

	t.Run("a project switch opens the default task of the new project", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const web = "example/web";
  const appTask = workTask(app, 1, "App task", "architect-a", [mkUnit(app, 11, "In progress"), mkUnit(app, 12, "Dispatched")]);
  const webQueued = workTask(web, 2, "Web queued task", "architect-b", [mkUnit(web, 21, "Dispatched")]);
  const webMoving = workTask(web, 3, "Web moving task", "architect-b", [mkUnit(web, 31, "Submitted")]);
  const raw = workRaw([], { active: { tasks: [appTask, webQueued, webMoving], units: [] } });
  const state = mountWork(raw, { layout: "plan" });
  const openGroups = () => Array.from(state.root.querySelectorAll(".plan-group"))
    .filter((group) => group.querySelector(".plan-toggle").getAttribute("aria-expanded") === "true")
    .map((group) => group.getAttribute("data-key"));
  eq(openGroups(), ["plan:task:example/app:1"], "all projects open the first task with a moving unit");
  state.project = web;
  state.load(raw);
  eq(
    Array.from(state.root.querySelectorAll(".plan-group")).map((group) => group.getAttribute("data-key")),
    ["plan:task:example/web:2", "plan:task:example/web:3"],
    "example/web lists only its own tasks",
  );
  eq(openGroups(), ["plan:task:example/web:3"], "switching to example/web opens its first task with a moving unit");
  const webBody = state.root.querySelector('.plan-group[data-key="plan:task:example/web:3"] .disclosure-body');
  check(!webBody.hidden && webBody.querySelector(".plan-node") !== null, "the opened default task shows its plan");
  check(state.root.querySelector('.plan-group[data-key="plan:task:example/web:2"] .disclosure-body').hidden, "the other task stays folded");
  state.project = "";
  state.load(raw);
  eq(openGroups(), ["plan:task:example/app:1"], "switching back to all projects opens its default task again");
`)
	})

	t.Run("selected and related nodes lead by unblocks count", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const lead = mkUnit(app, 40, "In progress");
  const follower = mkUnit(app, 41, "In progress", { blocked: [mkDep(app, 40)] });
  const other = mkUnit(app, 39, "In progress");
  const waiting = mkUnit(app, 42, "Dispatched", { blocked: [mkDep(app, 40)] });
  const raw = workRaw([], { active: { tasks: [workTask(app, 1, "Task", "architect", [lead, follower, other, waiting])], units: [] } });
  const store = patch.createUiStore();
  store.set("plan:task:example/app:1", true);
  store.set("plan:selected", "example/app:41");
  const state = mountWork(raw, { layout: "plan", ui: store });
  const order = Array.from(state.root.querySelectorAll('.plan-column[data-group="flight"] .plan-node'))
    .map((node) => [node.getAttribute("data-unit"), node.getAttribute("data-relation")]);
  eq(
    order,
    [["example/app:40", "blocker"], ["example/app:41", "selected"], ["example/app:39", ""]],
    "related nodes come first, ordered by unblocks count like the demo",
  );
`)
	})

	t.Run("the selected head shows the long cue only for a long unit", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const lead = mkUnit(app, 40, "In progress", { usual_seconds: 100, status_at: iso(NOW_MS - 1000 * 1000) });
  const follower = mkUnit(app, 41, "Dispatched", { blocked: [mkDep(app, 40)] });
  const plain = mkUnit(app, 42, "In progress");
  const raw = workRaw([], { active: { tasks: [workTask(app, 1, "Task", "architect", [lead, follower, plain])], units: [] } });
  const store = patch.createUiStore();
  const state = mountWork(raw, { layout: "plan", ui: store });

  store.set("plan:selected", "example/app:40");
  state.render();
  const head = state.root.querySelector(".plan-selected .plan-selected-head");
  const kind = (node) => ["pill", "stuck-cue", "plan-clear", "legend", "plan-selected-title", "ref"].find((name) => node.classList.contains(name)) || node.className;
  eq(
    Array.from(head.children).map(kind),
    ["ref", "plan-selected-title", "pill", "stuck-cue", "legend", "plan-clear"],
    "the head reads reference, title, status, long cue, the legend and Clear selection",
  );
  const chip = head.querySelector(".stuck-cue");
  eq(textOfNode(chip), "5× usual", "the long cue reads 5× usual");
  check(Boolean(chip && chip.querySelector("svg.icon")), "the long cue has the clock icon");
  eq(
    ["title", "role", "aria-label"].map((name) => attrOfNode(chip, name)),
    ["Unusually long (5× usual)", "img", "Unusually long (5× usual)"],
    "the long cue carries the full wording in its tooltip and accessible name",
  );
  eq(attrOfNode(chip, "data-tone"), "warn", "the long cue uses the warning tone");

  store.set("plan:selected", "example/app:42");
  state.render();
  eq(state.root.querySelector(".plan-selected-head .stuck-cue"), null, "a unit that is not running long has no long cue");
`)
	})
}

// TestRedesignWorkWidths checks at 360, 820 and 1440 pixels that Board and Plan cause no page overflow and scroll inside themselves, and that a refresh keeps the Board scroll.
func TestRedesignWorkWidths(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	for _, width := range []int64{360, 820, 1440} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(width, 900)); err != nil {
			t.Fatalf("setting the viewport to %dpx: %v", width, err)
		}
		evaluateRedesignWorkChecks(t, ctx, redesignWorkMountHelpers+fmt.Sprintf(`
  i18n.setLocale("en");
  const width = %d;
  const raw = fixtureRaw();
  for (let i = 0; i < 6; i += 1) {
    raw.active.units.push(mkUnit("example/app", 800 + i, "Created", {
      blocked: [mkDep("example/app", i === 0 ? 501 : 800 + i - 1)],
    }));
  }
  const longProject = "acme/data-pipeline-with-a-very-long-repository-name";
  const longUnit = mkUnit(longProject, 259, "In progress");
  longUnit.session = "engineer-with-an-unusually-long-session-name-for-the-nightly-migration-rehearsal";
  raw.projects.push(longProject);
  raw.active.units.push(longUnit);
  const content = document.getElementById("content");
  content.replaceChildren();
  const pageFits = (label) => check(
    document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1,
    label + ": no page horizontal overflow at " + width + " (" +
      document.documentElement.scrollWidth + " > " + document.documentElement.clientWidth + ")",
  );
  const store = patch.createUiStore();
  store.set("card:" + longProject + ":259", true);
  const state = mountWork(raw, { root: content, ui: store });
  pageFits("board");
  const board = content.querySelector("#work .board");
  check(board.scrollWidth > board.clientWidth, "board scrolls inside itself at " + width);
  if (width === 360) {
    board.scrollLeft = 80;
    const saved = board.scrollLeft;
    check(saved > 0, "board scroll moved at " + width);
    const changed = clone(raw);
    changed.active.units.find((unit) => unit.project === "example/app" && unit.item.id === 10).item.title = "Refreshed title";
    check(state.load(changed).changed, "board refresh changed the block at " + width);
    eq(content.querySelector("#work .board").scrollLeft, saved, "board scroll preserved after a refresh at " + width);
  }
  state.layout = "plan";
  store.set("plan:task:root", true);
  store.set("plan:task:example/app:900", true);
  state.render();
  pageFits("plan");
  const grid = content.querySelector('#work .plan-group[data-section="root"] .plan-grid');
  check(Boolean(grid) && grid.scrollWidth > grid.clientWidth, "plan grid scrolls inside itself at " + width);
`, width))
	}
}

// TestRedesignWorkQueuedUnits checks that a queued unit on the Board drops the
// long cue and shows its wait instead of the ready tag, while a unit with the
// same age and no wait keeps both.
func TestRedesignWorkQueuedUnits(t *testing.T) {
	t.Parallel()
	t.Run("queued unit shows its wait instead of ready to start", func(t *testing.T) {
		t.Parallel()
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const wait = {
    kind: "load", reason: "busy", started_at: iso(NOW_MS - 300 * 1000),
    waited_session: null, waited_item: null, work_item: null,
  };
  const queued = mkUnit(app, 61, "Dispatched", {
    usual_seconds: 60, status_at: iso(NOW_MS - 600 * 1000),
  });
  queued.waits = [wait];
  const control = mkUnit(app, 62, "Dispatched", {
    usual_seconds: 60, status_at: iso(NOW_MS - 600 * 1000),
  });
  const raw = workRaw([queued, control]);
  const content = document.getElementById("content");
  content.replaceChildren();
  const state = mountWork(raw, { root: content });
  const card = (id) => content.querySelector('.card[data-key="card:example/app:' + id + '"]');
  const queuedCard = card(61);
  const controlCard = card(62);
  check(!queuedCard.querySelector(".stuck-cue"), "queued unit has no long cue");
  check(!queuedCard.textContent.includes("5× usual"), "queued unit has no 5× usual text");
  check(!queuedCard.textContent.includes("ready to start"), "queued unit is not ready to start");
  eq(
    textOfNode(queuedCard.querySelector(".card-foot .tag")),
    "Waiting for machine load",
    "queued unit shows its wait",
  );
  check(Boolean(controlCard.querySelector(".stuck-cue")), "control unit keeps the long cue");
  eq(
    textOfNode(controlCard.querySelector('.card-foot .tag[data-tone="good"]')),
    "ready to start",
    "control unit keeps the ready tag",
  );
  check(!controlCard.textContent.includes("Waiting for machine load"), "control unit shows no wait");

  i18n.setLocale("zh");
  state.render();
  const zhQueued = card(61);
  check(!zhQueued.textContent.includes("可以开工"), "queued unit is not ready to start in Chinese");
  check(!zhQueued.textContent.includes("超过平时 5 倍"), "queued unit has no long cue in Chinese");
  check(zhQueued.textContent.includes("等本机负载"), "queued unit shows its wait in Chinese");
  check(card(62).textContent.includes("可以开工"), "control unit keeps the ready tag in Chinese");
  check(card(62).textContent.includes("超过平时 5 倍"), "control unit keeps the long cue in Chinese");
  i18n.setLocale("en");
`)
	})
}
