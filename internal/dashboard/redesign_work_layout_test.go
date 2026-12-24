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
  const boxOf = (node) => (node ? node.getBoundingClientRect() : { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0 });
  const sameLine = (a, b) => {
    if (!a || !b) return false;
    const left = boxOf(a);
    const right = boxOf(b);
    return left.top < right.bottom && right.top < left.bottom;
  };
  const cut = (node) => Boolean(node && node.scrollWidth > node.clientWidth);
  const textRects = (node) => {
    const range = document.createRange();
    range.selectNodeContents(node);
    return Array.from(range.getClientRects()).filter((rect) => rect.width > 0);
  };
  const lineCount = (node) => {
    const tops = textRects(node).map((rect) => ({ top: rect.top, height: rect.height })).sort((a, b) => a.top - b.top);
    let lines = 0;
    let last = null;
    for (const rect of tops) {
      if (last === null || rect.top > last.top + last.height / 2) {
        lines += 1;
        last = rect;
      }
    }
    return lines;
  };
  // Text laid out past a clipping box still has its rects there, so a cut name
  // shows up as a rect outside the content box of its container.
  const textInside = (inner, outer) => {
    if (!inner || !outer) return false;
    const box = boxOf(outer);
    const style = window.getComputedStyle(outer);
    const left = box.left + parseFloat(style.borderLeftWidth) + parseFloat(style.paddingLeft);
    const right = box.right - parseFloat(style.borderRightWidth) - parseFloat(style.paddingRight);
    const rects = textRects(inner);
    return rects.length > 0 && rects.every((rect) => rect.left >= left - 0.5 && rect.right <= right + 0.5);
  };
`

func evaluateRedesignWorkLayout(t *testing.T, body string, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := openRedesignKernelTestPage(t, actions...)
	evaluateRedesignWorkChecks(t, ctx, redesignWorkMountHelpers+body)
}

// TestRedesignWorkBoardLayout checks that the Board pager, cards, done cards and columns are laid out as in the demo.
func TestRedesignWorkBoardLayout(t *testing.T) {
	t.Run("column pager is one line with the remaining statuses in its tooltip", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const content = document.getElementById("content");
  content.replaceChildren();
  const state = mountWork(fixtureRaw(), { root: content });
  const pagerOf = (stage) => content.querySelector('.board-column[data-stage="' + stage + '"] .pager-more');
  const shape = (button) => button
    ? Array.from(button.children).map((node) => node.tagName.toLowerCase() + (node.classList.contains("muted") ? ".muted" : ""))
    : null;
  for (const stage of ["queued", "in-review"]) {
    const button = pagerOf(stage);
    check(Boolean(button), stage + " pager exists");
    eq(shape(button), ["svg", "span", "span.muted"], stage + " pager holds only the shared icon and two labels");
  }
  const wide = mountWork(fixtureRaw(), { width: "2600px" });
  for (const button of Array.from(wide.root.querySelectorAll(".board-column .pager-more"))) {
    const style = window.getComputedStyle(button);
    const label = button.querySelector("span");
    const line = boxOf(label).height;
    check(
      boxOf(button).height <= line + parseFloat(style.paddingTop) + parseFloat(style.paddingBottom) + 2,
      button.closest(".board-column").dataset.stage + " pager is one line when the column has room: " + boxOf(button).height,
    );
  }
  eq(attrOfNode(pagerOf("queued"), "title"), "4 Dispatched · 1 Reopened · 1 Created", "queued remaining statuses");
  eq(attrOfNode(pagerOf("in-review"), "title"), "28 Submitted", "review remaining statuses");
  pagerOf("in-review").click();
  eq(content.querySelectorAll('.board-column[data-stage="in-review"] .card').length, 32, "review shows 32 after one page");
  eq(attrOfNode(pagerOf("in-review"), "title"), "4 Submitted", "tooltip follows the remaining rows");
  i18n.setLocale("zh");
  state.render();
  eq(attrOfNode(pagerOf("in-review"), "title"), "4 已送审", "Chinese tooltip uses the catalog message");
  eq(
    pagerOf("in-review") ? Array.from(pagerOf("in-review").querySelectorAll("span")).map((node) => node.textContent) : null,
    ["再显示 4 项", "还有 4 项没有显示"],
    "Chinese pager labels stay whole",
  );
  i18n.setLocale("en");
`, chromedp.EmulateViewport(1440, 900))
	})

	for _, width := range []int{1440, 820} {
		t.Run(fmt.Sprintf("layout toggle marks the pressed button in its text colour, its ground and aria-pressed and the head keeps the demo's height at %dpx", width), func(t *testing.T) {
			ctx := openRedesignKernelTestPage(t, chromedp.EmulateViewport(int64(width), 900))
			for _, theme := range []string{"light", "dark"} {
				redesignWorkEmulateMedia(t, ctx, "prefers-color-scheme", theme)
				evaluateRedesignWorkChecks(t, ctx, redesignWorkMountHelpers+redesignWorkColorHelpers+fmt.Sprintf(`
  i18n.setLocale("en");
  const width = %d;
  const theme = %q;
  const at = " at " + width + " in " + theme;
  check(window.matchMedia("(prefers-color-scheme: dark)").matches === (theme === "dark"), theme + " scheme active");
  const content = document.getElementById("content");
  content.replaceChildren();
  mountWork(fixtureRaw(), { root: content, followLayout: true });
  const group = () => content.querySelector("#work .work-layout");
  const segment = (label) => Array.from(group().querySelectorAll(".seg")).find((node) => textOfNode(node) === label);
  const textColor = (node) => cssColor(window.getComputedStyle(node).color);
  const ground = (node) => cssColor(window.getComputedStyle(node).backgroundColor);
  const transparent = (color) => color[3] === 0;
  const checkPair = (pressedLabel, unpressedLabel, step) => {
    const pressed = segment(pressedLabel);
    const unpressed = segment(unpressedLabel);
    eq(pressed.getAttribute("aria-pressed"), "true", step + ": " + pressedLabel + " is aria-pressed true" + at);
    eq(unpressed.getAttribute("aria-pressed"), "false", step + ": " + unpressedLabel + " is aria-pressed false" + at);
    check(String(textColor(pressed)) !== String(textColor(unpressed)), step + ": the text colours differ" + at);
    check(!transparent(ground(pressed)), step + ": the pressed segment has a ground" + at + ": " + ground(pressed));
    check(transparent(ground(unpressed)), step + ": the unpressed segment has none" + at + ": " + ground(unpressed));
  };
  eq(Array.from(group().querySelectorAll(".seg")).map(textOfNode), ["Board", "Plan"], "the toggle holds Board and Plan" + at);
  checkPair("Board", "Plan", "board");
  eq(textColor(segment("Board")), tokenColor("--ink"), "the pressed text is --ink" + at);
  eq(textColor(segment("Plan")), tokenColor("--ink-2"), "the unpressed text is --ink-2" + at);
  segment("Plan").click();
  checkPair("Plan", "Board", "after a click on Plan");
  segment("Board").click();
  checkPair("Board", "Plan", "after a click back on Board");
  const pressed = segment("Board");
  const unpressed = segment("Plan");
  const demoSeg = 13 * 1.45 + 4;
  const head = content.querySelector("#work .panel-head");
  for (const button of [pressed, unpressed]) {
    check(Math.abs(boxOf(button).height - demoSeg) <= 0.5, button.textContent + " is as high as the demo's button" + at + ": " + boxOf(button).height);
  }
  check(Math.abs(boxOf(group()).height - (demoSeg + 6)) <= 0.5, "the toggle is as high as the demo's" + at + ": " + boxOf(group()).height);
  check(Math.abs(boxOf(head).height - (demoSeg + 6)) <= 0.5, "the Work panel head is as high as the demo's" + at + ": " + boxOf(head).height);
`, width, theme))
			}
		})
	}

	t.Run("cards done cards and columns follow the demo", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const web = "example/web";
  const taskItem = mkItem(900, "task", "In progress", app, "Task Nine Hundred");
  const long = mkUnit(app, 41, "In progress", { usual_seconds: 100, status_at: iso(NOW_MS - 1000 * 1000) });
  long.session = "engineer-2";
  long.waits = [{ kind: "answer", waited_session: "architect", reason: "Why", started_at: iso(NOW_MS - 60000), work_item: null }];
  const dep = mkUnit(app, 42, "Dispatched", { blocked: [mkDep(app, 41)] });
  const decision = mkUnit(app, 43, "Dispatched", { blocked: [mkPending("pick a percentile")] });
  const returned = mkUnit(app, 44, "Returned");
  const paused = mkUnit(web, 45, "Paused");
  const raw = workRaw([long, dep, decision, returned, paused], {
    finished: [
      { project: app, item: mkItem(201, "unit", "Landed", app, "Done with task"), ended_at: iso(NOW_MS - 3600000), task: taskItem, session: "engineer-7" },
      { project: app, item: mkItem(202, "unit", "Landed", app, "Done eight days ago"), ended_at: iso(NOW_MS - 8 * 24 * 3600000), task: null, session: null },
      { project: web, item: mkItem(203, "unit", "Completed", web, "Done without time"), ended_at: "", task: null, session: null },
    ],
  });
  const content = document.getElementById("content");
  content.replaceChildren();
  const state = mountWork(raw, { root: content });
  const card = (key) => content.querySelector('.card[data-key="card:' + key + '"]');
  const column = (stage) => content.querySelector('.board-column[data-stage="' + stage + '"]');

  eq(content.querySelectorAll("#work .card .project").length, 0, "cards carry no project badge with several projects");
  const longCard = card("example/app:41");
  const meta = longCard.querySelector(".card-meta");
  eq(
    Array.from(meta.children).map((node) => node.classList.contains("pill") ? "pill" : node.className),
    ["pill", "muted card-session"],
    "status line holds the pill and the session",
  );
  check(sameLine(meta.querySelector(".pill"), meta.querySelector(".card-session")), "session sits beside the status pill");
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
  const lineHeight = (node) => parseFloat(window.getComputedStyle(node).lineHeight);
  const titleRow = longCard.querySelector(".card-title");
  const titleStyle = window.getComputedStyle(titleRow);
  const titleSpace = boxOf(titleRow).height + parseFloat(titleStyle.marginTop) + parseFloat(titleStyle.marginBottom);
  check(
    Math.abs(titleSpace - lineHeight(titleRow)) <= 0.5,
    "one-line title row takes one line box: " + titleSpace + " vs " + lineHeight(titleRow),
  );
  const titleRef = titleRow.querySelector("a.ref");
  check(boxOf(titleRef).height >= 24 && boxOf(titleRef).width >= 24, "title link keeps a 24px target: " + boxOf(titleRef).width + "x" + boxOf(titleRef).height);

  const depCard = card("example/app:42");
  eq(depCard.querySelector(".summary-blocked"), null, "blocked card has no blocked-count tag");
  check(!/\d+ blocked/.test(depCard.textContent), "blocked card has no N blocked text");
  const depFoot = depCard.querySelector(".card-foot");
  const depChip = depFoot.querySelector(".dep");
  check(
    Math.abs(boxOf(depChip).height - (lineHeight(depChip) + 2)) <= 0.5,
    "dependency chip is its line plus the border: " + boxOf(depChip).height,
  );
  check(Math.abs(boxOf(depFoot).height - boxOf(depChip).height) <= 0.5, "chip row is as high as the chip: " + boxOf(depFoot).height);
  const chipRef = depChip.querySelector("a.ref");
  check(boxOf(chipRef).height >= 24 && boxOf(chipRef).width >= 24, "chip link keeps a 24px target: " + boxOf(chipRef).width + "x" + boxOf(chipRef).height);
  const decisionWaits = card("example/app:43").querySelector(".card-foot .waits-for");
  eq(
    decisionWaits ? Array.from(decisionWaits.children).map((node) => node.textContent) : null,
    ["after", "a decision"],
    "decision-only card reads after a decision",
  );

  const warnColor = window.getComputedStyle(document.documentElement).getPropertyValue("--warn").trim().toLowerCase();
  const hexColor = (value) => {
    const match = /rgba?\((\d+),\s*(\d+),\s*(\d+)/.exec(value || "");
    return match ? "#" + match.slice(1, 4).map((part) => Number(part).toString(16).padStart(2, "0")).join("") : "";
  };
  for (const key of ["example/app:44", "example/app:41"]) {
    const style = window.getComputedStyle(card(key));
    eq(
      { shadow: /inset/.test(style.boxShadow) && /3px 0px 0px/.test(style.boxShadow), color: hexColor(style.boxShadow), border: style.borderLeftWidth },
      { shadow: true, color: warnColor, border: "1px" },
      key + " warning stripe is the amber inset",
    );
  }

  const heights = Array.from(content.querySelectorAll(".board-column")).map((node) => Math.round(boxOf(node).height));
  check(Math.max(...heights) - Math.min(...heights) > 20, "columns end with their content: " + heights.join(","));
  const queuedHead = column("queued").querySelector(".board-head");
  const note = queuedHead.querySelector(".board-note");
  const headStyle = window.getComputedStyle(queuedHead);
  check(
    note && Math.abs(boxOf(note).right - (boxOf(queuedHead).right - parseFloat(headStyle.paddingRight))) <= 2,
    "queued note sits at the right of the column head",
  );

  const doneCards = Array.from(column("done").querySelectorAll(".card"));
  eq(doneCards.map((node) => node.getAttribute("data-unit")), ["example/app:201", "example/app:202", "example/web:203"], "done column is finished[]");
  const firstDone = doneCards[0];
  eq(
    Array.from(firstDone.querySelector(".card-meta").children).map((node) => node.classList.contains("pill") ? "pill" : node.className),
    ["pill", "muted card-time", "muted card-session", "muted nowrap card-task"],
    "done meta: status, time, session and task",
  );
  eq(textOfNode(firstDone.querySelector(".card-meta")), "Landed1h agoengineer-7task app#900", "done card summary text");
  const doneTask = firstDone.querySelector(".card-task");
  check(
    Math.abs(boxOf(doneTask).height - lineHeight(doneTask)) <= 0.5,
    "done task reference is one line box high: " + boxOf(doneTask).height + " vs " + lineHeight(doneTask),
  );
  const doneTaskRef = doneTask.querySelector("a.ref");
  check(boxOf(doneTaskRef).height >= 24 && boxOf(doneTaskRef).width >= 24, "done task link keeps a 24px target");
  eq(doneCards[1].querySelector(".card-session"), null, "done card without a session shows no session");
  eq(firstDone.getAttribute("role"), null, "done card is not a button");
  eq(textOfNode(doneCards[2] ? doneCards[2].querySelector(".card-time") : null), "—", "done card without an end time shows a dash");

  i18n.setLocale("zh");
  state.render();
  const pausedCard = card("example/web:45");
  check(Boolean(column("other") && column("other").contains(pausedCard)), "unknown status sits in Other");
  eq(textOfNode(pausedCard && pausedCard.querySelector(".pill")), "Paused", "unknown status shows as recorded in Chinese");
  eq(attrOfNode(pausedCard, "aria-label"), "example/web#45 unit 45，Paused", "unknown status keeps its recorded name in the card label");
  eq(attrOfNode(card("example/app:41"), "aria-label"), "example/app#41 unit 41，进行中，用时超过平时 5 倍", "Chinese card name joins its parts with full-width commas");
  eq(attrOfNode(column("queued"), "aria-label"), "排队，2", "Chinese column name joins its parts with a full-width comma");
  const names = Array.from(content.querySelectorAll("#work .card[aria-label], #work .board-column[aria-label]"))
    .map((node) => node.getAttribute("aria-label"));
  check(names.length > 6, "Chinese accessible names collected: " + names.length);
  eq(names.filter((name) => name.includes(",")), [], "no Chinese card or column name has a half-width comma");
  eq(textOfNode(card("example/app:44").querySelector(".pill")), "已退回", "known statuses still translate");
  eq(textOfNode(card("example/app:41").querySelector(".stuck-cue")), "超过平时 5 倍", "long cue translates");
  eq(textOfNode(card("example/app:44").querySelector(".elapsed-usual")), "无平时用时", "Chinese wording for a unit without a usual duration");
  i18n.setLocale("en");
`, chromedp.EmulateViewport(1440, 900))
	})

	t.Run("boarded card shows only how long it has been boarded", func(t *testing.T) {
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
    "card foot holds only the time since boarding",
  );
  eq(textOfNode(card.querySelector(".card-foot .elapsed-value")), "10m", "card shows how long the unit has been boarded");
  const text = card.textContent;
  for (const word of ["seg-61", "position", "Position", "checking", "Checking", "queue", "Queue", "#5"]) {
    check(!text.includes(word), "boarded card and its detail carry no train field: " + word);
  }
`, chromedp.EmulateViewport(1440, 900))
	})

	t.Run("queued note shares the title line when the column has room", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const state = mountWork(fixtureRaw(), { width: "2600px" });
  const head = state.root.querySelector('.board-column[data-stage="queued"] .board-head');
  check(sameLine(head.querySelector("h3"), head.querySelector(".board-note")), "note stays on the title line");
`)
	})

	t.Run("single project keeps the repository of other projects", func(t *testing.T) {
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
  store.set("plan:task:root", true);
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

// TestRedesignWorkPlanLayout checks that Plan nodes and task summaries truncate long names, mark long units in text and keep the middle dot in Chinese.
func TestRedesignWorkPlanLayout(t *testing.T) {
	t.Run("nodes and summaries truncate long names and mark long units in text", func(t *testing.T) {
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
  const cue = node(41).querySelector(".plan-node-cue");
  eq(textOfNode(cue), "Unusually long (5× usual)", "long node carries the cue as text");
  check(cue && boxOf(cue).width <= 1 && boxOf(cue).height <= 1, "long cue text is visually hidden");
  eq(node(42).querySelector(".plan-node-cue"), null, "warning node has no long cue");
  check(node(42).textContent.includes("Returned"), "warning node names its status");
  eq(node(43).querySelector(".plan-node-cue"), null, "normal node has no long cue");
  eq(attrOfNode(node(41), "title"), "example/app#41 unit 41", "node tooltip carries the full issue and title");

  const session = node(41).querySelector(".plan-node-session");
  check(Boolean(session), "node session has its own element");
  eq(attrOfNode(session, "title"), longName, "node session keeps the full name in its tooltip");
  eq(textOfNode(session), longName, "node session shows the whole name");
  check(textInside(session, node(41)), "a session name too long for the node breaks inside it instead of being cut");
  check(boxOf(node(41)).right <= boxOf(node(41).closest(".plan-column")).right + 1, "node stays inside its column");

  const summary = state.root.querySelector('.plan-group[data-key="plan:task:example/app:1"] .plan-task');
  const title = summary.querySelector(".task-title");
  eq(attrOfNode(title, "title"), longTitle, "task title keeps the full text in its tooltip");
  const titleStyle = window.getComputedStyle(title);
  eq([titleStyle.whiteSpace, titleStyle.textOverflow], ["nowrap", "ellipsis"], "task title is one line with an ellipsis");
  check(boxOf(title).height <= 2 * (parseFloat(titleStyle.lineHeight) || 20), "task title stays within two lines");
  const owner = summary.querySelector(".plan-owner");
  eq(attrOfNode(owner, "title"), "owner " + longName, "owner keeps the full name in its tooltip");
  eq(owner ? window.getComputedStyle(owner).textOverflow : null, "ellipsis", "owner truncates");
  check(cut(owner), "long owner is cut");
  check(boxOf(owner).right <= boxOf(summary).right + 1, "owner stays inside the summary");
  const bar = summary.querySelector(".task-progress .progress");
  check(bar && boxOf(bar).width >= 0.6 * boxOf(summary).width, "progress bar spans the summary width");
  check(sameLine(summary.querySelector(".plan-progress-text"), summary.querySelector(".task-foot")), "counts sit on the third row");
`)
	})

	t.Run("node numbers root summary owner and column order follow the demo", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const web = "example/web";
  const longTitle = "Redesign the settings page so every preference, notification rule and integration token lives on one screen, " +
    "with search, keyboard shortcuts, an audit trail for each change and a migration path for the settings stored by older releases";
  const taskUnits = [mkUnit(app, 31, "In progress"), mkUnit(app, 32, "In progress")];
  const roots = [mkUnit(web, 5, "In progress"), mkUnit(app, 7, "In progress"), mkUnit(web, 3, "In progress"), mkUnit(app, 9, "Submitted")];
  const raw = workRaw(roots, { active: { tasks: [workTask(app, 1, longTitle, "architect-a", taskUnits)], units: roots } });
  const store = patch.createUiStore();
  store.set("plan:task:root", true);
  const content = document.getElementById("content");
  content.replaceChildren();
  const state = mountWork(raw, { root: content, layout: "plan", ui: store });
  const root = content.querySelector('.plan-group[data-section="root"]');

  const refNode = content.querySelector('.plan-node[data-unit="example/app:31"] .plan-node-ref');
  const mono = window.getComputedStyle(document.documentElement).getPropertyValue("--font-mono").trim();
  const refStyle = window.getComputedStyle(refNode);
  eq(refNode.classList.contains("mono"), true, "node number uses the mono face");
  eq(refStyle.fontFamily.replace(/\s+/g, ""), mono.replace(/\s+/g, ""), "node number font family");
  check(Math.abs(parseFloat(refStyle.fontSize) - 0.93 * 14) <= 0.05, "node number font size: " + refStyle.fontSize);
  eq(refStyle.fontWeight, "650", "node number weight");
  check(Math.abs(parseFloat(refStyle.lineHeight) - 1.45 * 0.93 * 14) <= 0.05, "node number line height: " + refStyle.lineHeight);
  eq(textOfNode(refNode), "#31", "node inside its task writes #N");
  const rootRef = root.querySelector('.plan-node[data-unit="example/web:5"] .plan-node-ref');
  eq(textOfNode(rootRef), "web#5", "root node keeps repo#N");

  const summary = root.querySelector(".plan-task");
  eq(Array.from(summary.children).map((node) => node.className), ["task-head"], "root summary is one row");
  eq(root.querySelector(".plan-toggle .progress"), null, "root summary has no progress bar");
  eq(textOfNode(summary), "Units without a task4 open", "root summary text");
  check(Math.abs(boxOf(summary).height - boxOf(summary.querySelector(".task-head")).height) <= 0.5, "root summary is as high as its one row");

  const taskHead = content.querySelector('.plan-group[data-key="plan:task:example/app:1"] .task-head');
  const owner = taskHead.querySelector(".plan-owner");
  eq(textOfNode(owner), "owner architect-a", "owner text");
  check(!cut(owner), "owner is not cut beside a long title: " + owner.clientWidth + " of " + owner.scrollWidth);
  check(cut(taskHead.querySelector(".task-title")), "the long title gives way instead");
  check(sameLine(owner, taskHead.querySelector(".task-title")), "owner shares the title's row at 1440px");
  check(Math.abs(boxOf(owner).right - boxOf(taskHead).right) <= 1, "owner sits on the right of the row at 1440px");

  const flight = (section) => Array.from(content.querySelectorAll('.plan-group[data-section="' + section + '"] .plan-column[data-group="flight"] .plan-node'))
    .map((node) => node.getAttribute("data-unit"));
  eq(flight("root"), ["example/web:3", "example/web:5", "example/app:7", "example/app:9"], "same unblocks count orders by number, not project");
`, chromedp.EmulateViewport(1440, 900))
	})

	t.Run("a project switch opens the default task of the new project", func(t *testing.T) {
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

	t.Run("Chinese keeps the middle dot between different fields", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("zh");
  const app = "example/app";
  const units = [mkUnit(app, 51, "In progress"), mkUnit(app, 52, "Dispatched"), mkUnit(app, 53, "Submitted")];
  const raw = workRaw([], { active: { tasks: [workTask(app, 1, "Task", "architect", units)], units: [] } });
  const state = mountWork(raw, { layout: "plan" });
  eq(
    textOfNode(state.root.querySelector('.plan-node[data-unit="example/app:51"] .plan-node-meta')),
    "进行中 · engineer",
    "status and session are joined by a middle dot",
  );
  eq(textOfNode(state.root.querySelector(".work-counts")), "3 个未结束单元 · 1 个未结束任务", "the two counts are joined by a middle dot");
  eq(textOfNode(state.root.querySelector(".plan-progress-text")), "1 评审中 · 1 进行中 · 1 排队", "stage counts are joined by a middle dot");
  eq(
    Array.from(state.root.querySelectorAll(".plan-column")).map((column) => column.getAttribute("aria-label")),
    ["在途，2", "可以开工，1"],
    "Chinese column names join their parts with a full-width comma",
  );
  i18n.setLocale("en");
  state.render();
  eq(
    Array.from(state.root.querySelectorAll(".plan-column")).map((column) => column.getAttribute("aria-label")),
    ["Moving now, 2", "Ready to start, 1"],
    "English column names join their parts with a comma and a space",
  );
`)
	})

	t.Run("hint, task body, selected head and counts are spaced like the demo", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const lead = mkUnit(app, 40, "In progress", { usual_seconds: 100, status_at: iso(NOW_MS - 1000 * 1000) });
  const follower = mkUnit(app, 41, "Dispatched", { blocked: [mkDep(app, 40)] });
  const plain = mkUnit(app, 42, "In progress");
  const raw = workRaw([], { active: { tasks: [workTask(app, 1, "Task", "architect", [lead, follower, plain])], units: [] } });
  const content = document.getElementById("content");
  content.replaceChildren();
  const store = patch.createUiStore();
  const state = mountWork(raw, { root: content, layout: "plan", ui: store });

  const panelHead = content.querySelector("#work .panel-head");
  const hint = content.querySelector("#work .plan-hint");
  const hintStyle = window.getComputedStyle(hint);
  eq([hintStyle.marginTop, hintStyle.marginBottom], ["0px", "0px"], "the hint has no margins of its own");
  check(
    Math.abs(boxOf(hint).top - boxOf(panelHead).bottom - parseFloat(window.getComputedStyle(panelHead).marginBottom)) <= 0.5,
    "the hint starts after the panel head's margin: " + boxOf(hint).top + " vs " + boxOf(panelHead).bottom,
  );
  const group = content.querySelector('.plan-group[data-key="plan:task:example/app:1"]');
  check(Math.abs(boxOf(group).top - boxOf(hint).bottom) <= 0.5, "the first task starts right below the hint: " + boxOf(group).top + " vs " + boxOf(hint).bottom);
  const summary = group.querySelector(".plan-toggle .plan-task");
  const grid = group.querySelector(".plan-grid");
  eq(Math.round(boxOf(grid).top - boxOf(summary).bottom), 15, "the columns start 15px below the summary of the open task");

  const counts = content.querySelector("#work .work-counts");
  eq(counts.children.length, 0, "the counts are one run of text");
  eq(counts.innerText, "3 open units · 1 open task", "copying the counts gives one line");
  check(
    Math.abs(boxOf(counts).width - textRects(counts).reduce((sum, rect) => sum + rect.width, 0)) <= 0.5,
    "the counts are as wide as their text: " + boxOf(counts).width,
  );

  store.set("plan:selected", "example/app:40");
  state.render();
  const selected = content.querySelector(".plan-selected");
  eq(Math.round(boxOf(selected).top - boxOf(grid).bottom), 10, "the selected unit's details start 10px below the columns");
  const head = selected.querySelector(".plan-selected-head");
  const kind = (node) => ["pill", "stuck-cue", "plan-clear", "legend", "plan-selected-title", "ref"].find((name) => node.classList.contains(name)) || node.className;
  eq(
    Array.from(head.children).map(kind),
    ["ref", "plan-selected-title", "pill", "stuck-cue", "legend", "plan-clear"],
    "the head reads reference, title, status, long cue, the legend and Clear selection",
  );
  const legend = head.querySelector(".legend");
  const clear = head.querySelector(".plan-clear");
  const headStyle = window.getComputedStyle(head);
  check(
    Math.abs(boxOf(clear).right - (boxOf(head).right - parseFloat(headStyle.paddingRight))) <= 0.5,
    "Clear selection sits at the right end of the head: " + boxOf(clear).right + " vs " + boxOf(head).right,
  );
  check(
    Math.abs(boxOf(clear).left - boxOf(legend).right - parseFloat(headStyle.columnGap)) <= 0.5,
    "the legend sits right before Clear selection: " + boxOf(legend).right + " vs " + boxOf(clear).left,
  );
  check(
    sameLine(legend, head.querySelector(".pill")) && sameLine(clear, head.querySelector(".pill")),
    "the legend and Clear selection share the head row at 1440px",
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
  eq(content.querySelector(".plan-selected-head .stuck-cue"), null, "a unit that is not running long has no long cue");

  i18n.setLocale("zh");
  store.set("plan:selected", "example/app:40");
  state.render();
  const zhChip = content.querySelector(".plan-selected-head .stuck-cue");
  eq(
    [textOfNode(zhChip), attrOfNode(zhChip, "title"), attrOfNode(zhChip, "aria-label")],
    ["超过平时 5 倍", "用时超过平时 5 倍", "用时超过平时 5 倍"],
    "the long cue translates",
  );
  eq(content.querySelector("#work .work-counts").innerText, "3 个未结束单元 · 1 个未结束任务", "Chinese counts are one line");
  i18n.setLocale("en");
`, chromedp.EmulateViewport(1440, 900))
	})

	for _, width := range []int{820, 360} {
		t.Run(fmt.Sprintf("node session wraps whole onto a second line at %dpx", width), func(t *testing.T) {
			evaluateRedesignWorkLayout(t, fmt.Sprintf(`
  i18n.setLocale("en");
  const width = %d;
  const app = "example/app";
  const moving = mkUnit(app, 81, "In progress");
  moving.session = "engineer-longer-06";
  const ready = mkUnit(app, 82, "Dispatched");
  const step1 = mkUnit(app, 83, "Dispatched", { blocked: [mkDep(app, 81)] });
  const step2 = mkUnit(app, 84, "Dispatched", { blocked: [mkDep(app, 83)] });
  const step3 = mkUnit(app, 85, "Dispatched", { blocked: [mkDep(app, 84)] });
  const raw = workRaw([], { active: { tasks: [workTask(app, 1, "Task", "architect", [moving, ready, step1, step2, step3])], units: [] } });
  const content = document.getElementById("content");
  content.replaceChildren();
  mountWork(raw, { root: content, layout: "plan" });
  eq(content.querySelectorAll(".plan-column").length, 5, "five step columns at " + width);
  const node = content.querySelector('.plan-node[data-unit="example/app:81"]');
  check(boxOf(node.closest(".plan-column")).width <= 171, "the columns are at their narrowest at " + width + ": " + boxOf(node.closest(".plan-column")).width);
  const meta = node.querySelector(".plan-node-meta");
  const session = meta.querySelector(".plan-node-session");
  eq(textOfNode(meta), "In progress · engineer-longer-06", "node meta text at " + width);
  eq(lineCount(meta), 2, "status and session take two lines at " + width);
  eq(lineCount(session), 1, "the session name stays whole on its line at " + width);
  check(boxOf(session).top > boxOf(meta).top + 1, "the session name moves to the second line at " + width);
  check(textInside(session, node), "the session name is not cut at " + width);
  check(document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1, "no page overflow at " + width);
`, width), chromedp.EmulateViewport(int64(width), 900))
		})
	}
}

// TestRedesignWorkWidths checks the details, the layout toggle and long Chinese content at 1440, 820 and 360 pixels.
func TestRedesignWorkWidths(t *testing.T) {
	for _, width := range []int{1440, 820, 360} {
		t.Run(fmt.Sprintf("card details stack labels over values at %dpx", width), func(t *testing.T) {
			evaluateRedesignWorkLayout(t, fmt.Sprintf(`
  i18n.setLocale("en");
  const width = %d;
  const app = "example/app";
  const taskItem = mkItem(900, "task", "In progress", app, "Redesign the settings page");
  const target = mkUnit(app, 18, "Dispatched", { blocked: [mkDep(app, 17), mkPending("Which percentile should the phase chart show?")] });
  target.waits = [{
    kind: "answer",
    waited_session: "architect-a",
    reason: "two end-to-end test runs use all cores",
    started_at: iso(NOW_MS - 3600000),
    work_item: { id: 5, kind: "work_item", status: "In progress", title: "Ship the statistics page", issue: app + "#5" },
  }];
  const raw = workRaw([], {
    active: {
      tasks: [{
        project: app, item: taskItem, owner: "architect-a", waits: [],
        units: [target, mkUnit(app, 17, "In progress")], all_units: [target], total_units: 2, landed_units: 0,
      }],
      units: [],
    },
  });
  const content = document.getElementById("content");
  content.replaceChildren();
  const store = patch.createUiStore();
  store.set("card:example/app:18", true);
  const state = mountWork(raw, { root: content, ui: store });
  const card = content.querySelector('.card[data-key="card:example/app:18"]');
  const rows = Array.from(card.querySelectorAll(".card-detail .detail-row"));
  check(rows.length >= 5, "detail rows rendered: " + rows.length);
  for (const row of rows) {
    const label = row.querySelector("dt");
    const value = row.querySelector("dd");
    check(boxOf(label).bottom <= boxOf(value).top + 1, label.textContent + ": label sits above its value at " + width);
    check(boxOf(value).width >= boxOf(row).width - 1, label.textContent + ": value spans the row at " + width);
  }
  const cardBox = boxOf(card);
  const outside = Array.from(card.querySelectorAll(".card-detail *"))
    .filter((node) => boxOf(node).width > 0 && boxOf(node).right > cardBox.right + 1);
  eq(outside.map((node) => node.className || node.tagName), [], "nothing in the detail leaves the card at " + width);

  state.layout = "plan";
  store.set("plan:selected", "example/app:18");
  state.render();
  const selectedRows = Array.from(content.querySelectorAll(".plan-selected .detail-row"));
  check(selectedRows.length >= 5, "selected detail rows rendered at " + width);
  const stacked = selectedRows.every((row) => boxOf(row.querySelector("dt")).bottom <= boxOf(row.querySelector("dd")).top + 1);
  eq(stacked, width <= 760, "selected detail stacks below 760px and keeps two columns above at " + width);
  check(
    document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1,
    "no page overflow at " + width,
  );
`, width), chromedp.EmulateViewport(int64(width), 900))
		})
	}

	t.Run("task owner and wait line stay readable at 360px", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const task = workTask(app, 9, "Ship the statistics page", "architect-a", [mkUnit(app, 18, "In progress")]);
  task.waits = [{
    kind: "answer",
    waited_session: "architect-a",
    reason: "Which percentile should the phase chart show?",
    started_at: iso(NOW_MS - 35 * 60000),
    work_item: null,
  }];
  const longTask = workTask(app, 10, "Migrate the notification delivery pipeline to the unified event contract, including retries, shelving and wake confirmation", "architect-a", [mkUnit(app, 19, "Dispatched")]);
  const raw = workRaw([], { active: { tasks: [task, longTask], units: [] } });
  const content = document.getElementById("content");
  content.replaceChildren();
  mountWork(raw, { root: content, layout: "plan" });
  const head = content.querySelector('.plan-group[data-key="plan:task:example/app:9"] .task-head');
  const owner = head.querySelector(".plan-owner");
  const title = head.querySelector(".task-title");
  eq(textOfNode(owner), "owner architect-a", "owner text at 360px");
  check(!cut(owner), "owner is not cut at 360px: " + owner.clientWidth + " of " + owner.scrollWidth);
  check(!cut(title), "title reads in full at 360px: " + title.clientWidth + " of " + title.scrollWidth);
  check(boxOf(owner).top >= boxOf(title).bottom - 1, "owner wraps below the title at 360px: " + boxOf(owner).top + " vs " + boxOf(title).bottom);
  check(Math.abs(boxOf(owner).right - boxOf(head).right) <= 1, "wrapped owner sits on the right: " + boxOf(owner).right + " vs " + boxOf(head).right);
  const longHead = content.querySelector('.plan-group[data-key="plan:task:example/app:10"] .task-head');
  const longTitle = longHead.querySelector(".task-title");
  const longOwner = longHead.querySelector(".plan-owner");
  const longRef = longHead.querySelector(".ref");
  check(cut(longTitle), "a long title ends in an ellipsis at 360px");
  check(
    boxOf(longTitle).width >= boxOf(longHead).width - boxOf(longRef).width - 9,
    "a long title takes the rest of the first row: " + boxOf(longTitle).width + " of " + boxOf(longHead).width,
  );
  check(!cut(longOwner), "the owner beside a long title is not cut at 360px");
  check(boxOf(longOwner).top >= boxOf(longTitle).bottom - 1, "the owner beside a long title wraps below it");
  check(Math.abs(boxOf(longOwner).right - boxOf(longHead).right) <= 1, "the owner beside a long title sits on the right");
  const line = content.querySelector(".plan-task-waits .wait-line");
  check(Boolean(line), "task wait line rendered");
  const icon = line.querySelector(".icon");
  const textNode = line.children[1];
  const elapsed = line.querySelector(".muted.nowrap");
  check(boxOf(icon).top >= boxOf(textNode).top - 1 && boxOf(icon).bottom <= boxOf(textNode).bottom + 1, "wait icon shares the text's rows instead of taking its own");
  check(boxOf(icon).right <= boxOf(textNode).left, "wait icon is left of the text");
  check(Math.abs(boxOf(elapsed).top - boxOf(textNode).top) <= 2, "wait time sits on the first text line: " + boxOf(elapsed).top + " vs " + boxOf(textNode).top);
  check(boxOf(elapsed).left >= boxOf(textNode).right - 1, "wait time is right of the text");
  check(Math.abs(boxOf(line).height - boxOf(textNode).height) <= 1, "wait line is as high as its text: " + boxOf(line).height + " vs " + boxOf(textNode).height);
  check(document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1, "no page overflow at 360px");
`, chromedp.EmulateViewport(360, 900))
	})

	t.Run("layout toggle keeps the button padding at 360px", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const content = document.getElementById("content");
  content.replaceChildren();
  mountWork(fixtureRaw(), { root: content });
  const group = content.querySelector("#work .work-layout");
  const buttons = Array.from(group.querySelectorAll(".seg"));
  eq(
    buttons.map((button) => [window.getComputedStyle(button).paddingLeft, window.getComputedStyle(button).paddingRight]),
    [["10px", "10px"], ["10px", "10px"]],
    "Board and Plan keep the 10px side padding of the demo",
  );
  eq(window.getComputedStyle(group).paddingLeft, "2px", "the toggle frame keeps its 2px padding");
  for (const button of buttons) {
    check(button.scrollWidth <= button.clientWidth, button.textContent + " text fits its button");
  }
  const languageButton = document.querySelector("#language .seg");
  check(Boolean(languageButton), "header language button exists");
  eq(window.getComputedStyle(languageButton).paddingLeft, "8px", "header language buttons keep the padding of the shared header rule");
`, chromedp.EmulateViewport(360, 900))
	})

	t.Run("card titles wrap between words and break only a word too long for the line", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("en");
  const app = "example/app";
  const words = mkUnit(app, 70, "In progress");
  words.item.title = "Redesign the settings page so every preference lives on one screen";
  const token = mkUnit(app, 71, "In progress");
  token.item.title = "notification_delivery_pipeline_unified_event_contract_migration_rehearsal";
  const content = document.getElementById("content");
  content.replaceChildren();
  mountWork(workRaw([words, token]), { root: content });
  const titleText = (id) => content.querySelector('.card[data-unit="example/app:' + id + '"] .card-text');
  const linesOf = (rects) => new Set(Array.from(rects).filter((rect) => rect.width > 0).map((rect) => Math.round(rect.top))).size;
  const wordLines = (span) => {
    const node = span.firstChild;
    const result = [];
    let index = 0;
    for (const word of node.textContent.split(" ")) {
      const range = document.createRange();
      range.setStart(node, index);
      range.setEnd(node, index + word.length);
      result.push({ word: word, lines: linesOf(range.getClientRects()) });
      index += word.length + 1;
    }
    return result;
  };
  const wordsTitle = titleText(70);
  check(linesOf(wordsTitle.getClientRects()) >= 2, "the title wraps at 360px");
  for (const entry of wordLines(wordsTitle)) {
    eq(entry.lines, 1, "word stays whole on one line: " + entry.word);
  }
  const tokenLines = wordLines(titleText(71));
  eq(tokenLines.length, 1, "the long title is a single word");
  check(tokenLines[0].lines >= 2, "a word wider than the card breaks inside it: " + tokenLines[0].lines + " lines");
  check(document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1, "no page overflow at 360px");
`, chromedp.EmulateViewport(360, 900))
	})

	t.Run("360px Chinese with long names", func(t *testing.T) {
		evaluateRedesignWorkLayout(t, `
  i18n.setLocale("zh");
  const longProject = "acme/data-pipeline-with-a-very-long-repository-name";
  const longName = "engineer-with-an-unusually-long-session-name-for-the-nightly-migration-rehearsal";
  const app = "example/app";
  const remote = mkUnit(longProject, 259, "In progress", { usual_seconds: 600, status_at: iso(NOW_MS - 25 * 60000) });
  remote.session = longName;
  const local = mkUnit(app, 60, "Dispatched", { blocked: [mkDep(longProject, 259)] });
  local.session = longName;
  const raw = workRaw([], {
    projects: [app, longProject],
    active: {
      tasks: [workTask(longProject, 7, "Long project task", longName, [remote]), workTask(app, 8, "App task", "architect", [local])],
      units: [],
    },
  });
  const content = document.getElementById("content");
  content.replaceChildren();
  const store = patch.createUiStore();
  store.set("card:example/app:60", true);
  const state = mountWork(raw, { root: content, ui: store });
  const pageFits = (label) => check(
    document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1 &&
      content.scrollWidth <= content.clientWidth + 1,
    label + ": no horizontal page overflow (" + document.documentElement.scrollWidth + ")",
  );
  pageFits("board");
  const remoteCard = content.querySelector('.card[data-unit="' + longProject + ':259"]');
  const remoteSession = remoteCard.querySelector(".card-session");
  eq(attrOfNode(remoteSession, "title"), longName, "card session keeps the full name");
  check(cut(remoteSession), "card session is cut at 360px");
  eq(textOfNode(remoteCard.querySelector(".card-title .ref")), "data-pipeline-with-a-very-long-repository-name#259", "card issue keeps repo#N");
  const repo = remoteCard.querySelector(".card-title .ref-repo");
  check(
    cut(repo) && boxOf(repo).width <= parseFloat(window.getComputedStyle(repo).maxWidth) + 0.5,
    "long repository name is cut to its fixed width",
  );
  eq(textOfNode(remoteCard.querySelector(".elapsed-value")), "25 分钟", "durations are Chinese");
  eq(textOfNode(content.querySelector(".work-counts")), "2 个未结束单元 · 2 个未结束任务", "counts joined by a middle dot");
  const localCard = content.querySelector('.card[data-key="card:example/app:60"]');
  check(localCard.querySelector(".card-foot").textContent.includes("要等"), "Chinese wait lead");
  check(localCard.querySelector(".card-detail").textContent.includes("挡住它的"), "Chinese detail labels");
  const projectRow = Array.from(localCard.querySelectorAll(".detail-row")).find((row) => row.querySelector("dt").textContent === "项目");
  check(Boolean(projectRow), "project row present across projects");
  check(boxOf(localCard).right <= document.documentElement.clientWidth, "open card stays inside the viewport");
  for (const node of Array.from(content.querySelectorAll("#work *"))) {
    for (const child of Array.from(node.childNodes)) {
      if (child.nodeType !== 3) continue;
      const text = child.textContent;
      if (/[\u4e00-\u9fff][,:;()]|[,:;()][\u4e00-\u9fff]/.test(text)) {
        check(false, "half-width punctuation next to Chinese: " + text);
      }
    }
  }

  state.layout = "plan";
  store.set("plan:task:" + longProject + ":7", true);
  state.render();
  pageFits("plan");
  const node = content.querySelector('.plan-node[data-unit="' + longProject + ':259"]');
  check(Boolean(node), "long project node rendered");
  eq(textOfNode(node && node.querySelector(".plan-node-ref")), "#259", "node inside its task writes #N");
  const nodeSession = node ? node.querySelector(".plan-node-session") : null;
  eq(attrOfNode(nodeSession, "title"), longName, "node session keeps the full name");
  check(textInside(nodeSession, node), "node session wraps inside the node instead of being cut");
  eq(String(textOfNode(node && node.querySelector(".plan-node-meta"))).startsWith("进行中 · "), true, "node meta joins status and session with a middle dot");
  eq(Array.from(i18n.missingKeys()), [], "no missing Chinese messages");
  i18n.setLocale("en");
`, chromedp.EmulateViewport(360, 900))
	})
}
