package dashboard

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

type redesignWorkCheckResult struct {
	Failures []string `json:"failures"`
	Checks   int      `json:"checks"`
}

const redesignWorkHarnessPrefix = `(async () => {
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
  const i18n = await import("/shared/i18n.js");
  const ui = await import("/shared/ui.js");
  const modelMod = await import("/redesign/model.js");
  const patch = await import("/redesign/patch.js");
  const work = await import("/redesign/views/work.js");
  const viewsMod = await import("/redesign/views.js");
  const kernel = await import("/redesign/kernel.js");
  const flush = async () => {
    for (let i = 0; i < 200; i += 1) await Promise.resolve();
  };
  // kernelUi gives a view the page state the kernel gives it: a change renders
  // the view again at once, or right after the render that made the change.
  // Renders made by the test go through the returned render.
  const kernelUi = (store, renderView) => {
    let depth = 0;
    let queued = false;
    const render = (...args) => {
      depth += 1;
      try {
        return renderView(...args);
      } finally {
        depth -= 1;
      }
    };
    const changed = () => {
      if (depth > 0) {
        if (!queued) {
          queued = true;
          Promise.resolve().then(() => {
            queued = false;
            changed();
          });
        }
        return;
      }
      render();
    };
    const ui = Object.freeze({
      get: (key, fallback) => store.get(key, fallback),
      has: (key) => store.has(key),
      set(key, value) {
        const differs = !store.has(key) || !Object.is(store.get(key), value);
        store.set(key, value);
        if (differs) changed();
      },
      delete(key) {
        const removed = store.delete(key);
        if (removed) changed();
        return removed;
      },
    });
    return { ui: ui, render: render };
  };
  // The sticky header changes its height with its language and its reading
  // status at narrow widths; the page then keeps Work where it was in the
  // viewport, so the window scroll moves by the header's change.
  const viewAnchor = () => ({
    scroll: window.scrollY,
    header: document.querySelector(".topbar").getBoundingClientRect().height,
    work: document.querySelector("#content #work").getBoundingClientRect().top,
  });
  const checkViewKept = (saved, label) => {
    const now = viewAnchor();
    check(Math.abs(now.work - saved.work) <= 1, label + ": Work stays where it was in the viewport: " + JSON.stringify([saved, now]));
    check(
      Math.abs((now.scroll - saved.scroll) - (now.header - saved.header)) <= 1,
      label + ": the window scroll moves only by the header's height change: " + JSON.stringify([saved, now]),
    );
  };
  const textOfNode = (node) => (node ? node.textContent : null);
  const attrOfNode = (node, name) => (node ? node.getAttribute(name) : null);
  const NOW_ISO = "2026-12-20T12:00:00Z";
  const NOW_MS = Date.parse(NOW_ISO);
  const iso = (ms) => new Date(ms).toISOString();
  const mkItem = (id, kind, status, project, title) => ({
    id: id,
    kind: kind,
    status: status,
    project: project,
    title: title || (kind + " " + id),
    issue: project + "#" + id,
  });
  const mkUnit = (project, id, status, extra) => {
    const x = extra || {};
    return {
      project: project,
      item: mkItem(id, "unit", status, project),
      session: "engineer",
      session_role: "assignee",
      status_at: x.status_at || iso(NOW_MS - 7200000),
      usual_seconds: x.usual_seconds === undefined ? null : x.usual_seconds,
      usual_count: 8,
      blocked: x.blocked || [],
      waits: [],
    };
  };
  const mkDep = (project, id, status) => ({
    kind: "dependency",
    text: "waiting for Unit " + id,
    item: mkItem(id, "unit", status || "In progress", project),
  });
  const mkPending = (text) => ({ kind: "pending", text: text, item: null });
  const fixtureRaw = () => {
    const taskItem = mkItem(900, "task", "In progress", "example/app", "Task Nine Hundred");
    const taskUnit = mkUnit("example/app", 901, "Dispatched");
    const queued = [
      mkUnit("example/app", 10, "Dispatched"),
      mkUnit("example/app", 11, "Dispatched", { blocked: [mkDep("example/app", 12)] }),
      mkUnit("example/app", 12, "Dispatched"),
      mkUnit("example/app", 13, "Reopened", { blocked: [mkDep("example/app", 12)] }),
      mkUnit("example/app", 14, "Created", { blocked: [mkDep("example/app", 13)] }),
      mkUnit("example/web", 15, "Dispatched", { blocked: [mkPending("waiting on a decision")] }),
      mkUnit("example/web", 16, "Dispatched", { blocked: [mkDep("example/web", 999)] }),
      mkUnit("example/web", 17, "Dispatched", { blocked: [mkDep("example/app", 12)] }),
      mkUnit("example/app", 18, "Reopened", { blocked: [mkDep("example/app", 10)] }),
      mkUnit("example/app", 19, "Reopened"),
      mkUnit("example/app", 20, "Created"),
      mkUnit("example/app", 21, "Dispatched"),
      mkUnit("example/web", 22, "Dispatched"),
    ];
    const progress = [
      mkUnit("example/app", 501, "In progress"),
      mkUnit("example/app", 502, "Returned"),
      mkUnit("example/web", 503, "In progress", {
        usual_seconds: 100,
        status_at: iso(NOW_MS - 1000 * 1000),
      }),
      mkUnit("example/app", 504, "In progress", {
        usual_seconds: 100,
        status_at: iso(NOW_MS - 1000 * 1000),
      }),
      mkUnit("example/web", 505, "Returned"),
    ];
    const review = [];
    for (let id = 400; id < 436; id += 1) {
      review.push(mkUnit("example/app", id, "Submitted"));
    }
    const other = [
      mkUnit("example/web", 701, "Replanned", { blocked: [mkPending("unknown block")] }),
      mkUnit("example/app", 702, "Replanned"),
    ];
    const finished = [
      {
        project: "example/app",
        item: mkItem(801, "unit", "Landed", "example/app"),
        ended_at: iso(NOW_MS - 3600000),
        task: taskItem,
        session: "engineer",
      },
      {
        project: "example/web",
        item: mkItem(802, "unit", "Completed", "example/web"),
        ended_at: iso(NOW_MS - 7200000),
        task: null,
        session: null,
      },
      {
        project: "example/app",
        item: mkItem(803, "unit", "Landed", "example/app"),
        ended_at: iso(NOW_MS - 7 * 24 * 3600 * 1000),
        task: null,
        session: null,
      },
      {
        project: "example/app",
        item: mkItem(804, "unit", "Landed", "example/app"),
        ended_at: iso(NOW_MS - 7 * 24 * 3600 * 1000 - 1),
        task: null,
        session: null,
      },
      {
        project: "example/app",
        item: mkItem(805, "unit", "Landed", "example/app"),
        ended_at: "bad",
        task: null,
        session: null,
      },
      {
        project: "example/web",
        item: mkItem(806, "unit", "Withdrawn", "example/web"),
        ended_at: iso(NOW_MS - 10800000),
        task: null,
        session: null,
      },
    ];
    return {
      now: NOW_ISO,
      projects: ["example/app", "example/web"],
      waiting: [],
      anomalies: [],
      stats: [],
      finished: finished,
      decisions: [],
      sessions: [],
      active: {
        tasks: [{
          project: "example/app",
          item: taskItem,
          owner: "architect",
          waits: [],
          units: [taskUnit],
          all_units: [taskUnit],
          total_units: 1,
          landed_units: 0,
        }],
        units: [...queued, ...progress, ...review, ...other],
      },
    };
  };
`

func evaluateRedesignWorkChecks(t *testing.T, ctx context.Context, body string) {
	t.Helper()
	const suffix = `
  return { failures: failures, checks: checks };
})()`
	got := homepageEval[redesignWorkCheckResult](t, ctx, redesignWorkHarnessPrefix+body+suffix)
	if len(got.Failures) != 0 {
		t.Errorf("work checks failed (%d of %d):\n%s", len(got.Failures), got.Checks, strings.Join(got.Failures, "\n"))
	}
	if got.Checks == 0 {
		t.Error("work test evaluated zero checks")
	}
}

// TestRedesignWorkBoard checks the Board columns, their order and paging, the layout switch and the unit and done cards.
func TestRedesignWorkBoard(t *testing.T) {
	t.Run("source boundaries and registration", func(t *testing.T) {
		workSource := readSharedWebFile(t, "redesign/views/work.js")
		for _, want := range []string{
			"export const workView",
			`from "/shared/ui.js"`, `from "/shared/i18n.js"`, `from "../patch.js"`,
			`from "./units.js"`, "displayContext", "unitDetails", "waitsFor", "waitPhrase",
			"stableSignature", "work-mode:", "card-detail", "card-task",
		} {
			if !strings.Contains(workSource, want) {
				t.Errorf("redesign/views/work.js missing %q", want)
			}
		}
		for _, forbidden := range []string{
			"fetch(", "localStorage", "sessionStorage", "setInterval", "setTimeout",
			"document.", "window.", "innerHTML", "outerHTML", "insertAdjacentHTML",
		} {
			if strings.Contains(workSource, forbidden) {
				t.Errorf("redesign/views/work.js contains forbidden API %q", forbidden)
			}
		}
		css := readSharedWebFile(t, "redesign/style.css")
		workStyleIndex := strings.Index(css, "/* ---- Work ---- */")
		if workStyleIndex < 0 {
			t.Fatal("redesign/style.css has no Work style section")
		}
		workStyle := css[workStyleIndex:]
		for _, want := range []string{
			".board", ".board-column", ".board-head", "overflow-x: auto",
			".card", "min-height: 38px", "-webkit-line-clamp: 2", "text-overflow: ellipsis",
			".card-detail", ".card-session", ".card-foot",
		} {
			if !strings.Contains(workStyle, want) {
				t.Errorf("redesign/style.css Work section missing %q", want)
			}
		}
		if strings.Contains(workSource, "pager-status") || strings.Contains(workStyle, ".pager-status") {
			t.Error("Work pager control carries an extra status element; the remaining statuses belong in its tooltip")
		}
		if match := regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b`).FindString(workStyle); match != "" {
			t.Errorf("redesign/style.css Work section has hardcoded color %q", match)
		}
	})

	t.Run("board columns sorting paging and view module", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const raw = fixtureRaw();
  const model = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  eq([model.units.length, model.tasks.length], [57, 1], "fixture model counts");
  const uiStore = patch.createUiStore();
  const root = document.createElement("div");
  root.id = "work-test-root";
  document.body.appendChild(root);
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const navCalls = [];
  const ctx = {
    model: model,
    view: "work",
    project: "",
    layout: "board",
    ui: uiStore,
    locale: "en",
    lastSeen: 0,
    navigate(viewKey, anchor) { navCalls.push([viewKey, anchor]); },
    rerender() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  };
  const workView = work.workView;
  let lastModel = model;
  let lastCtx = ctx;
  const page = kernelUi(uiStore, () => renderer.render(workView, lastModel, lastCtx));
  ctx.ui = page.ui;
  const render = (nextModel, nextCtx) => {
    lastModel = nextModel;
    lastCtx = nextCtx;
    const result = page.render();
    check(result.ok, "render ok: " + (result.error ? result.error.message : ""));
    return result;
  };
  const initialBlock = work.workView.blocks(model, ctx)[0];
  check(Boolean(initialBlock), "work blocks returns a block");
  const initialSignature = initialBlock.signature;
  render(model, ctx);

  const panelNode = root.querySelector("#work");
  check(Boolean(panelNode), "work panel exists");
  eq(panelNode.id, "work", "work panel id");
  eq(panelNode.className, "panel panel-wide", "work panel classes");
  eq(panelNode.getAttribute("data-block-key"), "work", "work block key");
  eq(panelNode.getAttribute("data-render-key"), "block:work", "work block render key");
  eq(panelNode.getAttribute("data-key"), "work", "work panel data key");
  eq(panelNode.querySelector(".panel-head h2").textContent, "Board", "board panel title");
  eq(
    [panelNode.querySelector(".work-counts").children.length, panelNode.querySelector(".work-counts").textContent],
    [0, "57 open units · 1 open task"],
    "panel counts are one run of text",
  );
  const layoutGroup = panelNode.querySelector(".work-layout");
  check(Boolean(layoutGroup), "layout group exists");
  eq(layoutGroup.getAttribute("role"), "group", "layout group role");
  eq(layoutGroup.getAttribute("aria-label"), "Work layout", "layout group label");
  const modeButtons = Array.from(layoutGroup.querySelectorAll("button"));
  eq(modeButtons.map((b) => b.getAttribute("data-key")), ["work-mode:board", "work-mode:plan"], "mode data-key");
  eq(modeButtons.map((b) => b.getAttribute("data-render-key")), ["work-mode:board", "work-mode:plan"], "mode data-render-key");
  eq(modeButtons.map((b) => b.getAttribute("data-focus-key")), ["work-mode:board", "work-mode:plan"], "mode data-focus-key");
  eq(modeButtons.map((b) => b.textContent), ["Board", "Plan"], "mode labels");
  eq(modeButtons.map((b) => b.getAttribute("aria-pressed")), ["true", "false"], "board pressed");
  modeButtons[1].click();
  modeButtons[0].click();
  eq(navCalls, [["work", "plan"], ["work", "board"]], "layout buttons navigate work board and plan");

  const boardNode = panelNode.querySelector(".board");
  check(Boolean(boardNode), "board container exists");
  eq(boardNode.getAttribute("data-key"), "board", "board data-key");
  eq(boardNode.getAttribute("data-render-key"), "board", "board data-render-key");
  eq(boardNode.getAttribute("data-scroll-key"), "board", "board scroll key");
  let columns = Array.from(boardNode.querySelectorAll(".board-column"));
  const expectedStages = ["queued", "in-progress", "in-review", "ready", "done", "other"];
  eq(columns.map((c) => c.getAttribute("data-stage")), expectedStages, "column order");
  eq(
    columns.map((c) => c.getAttribute("data-key")),
    expectedStages.map((stage) => "board-column:" + stage),
    "column data-key",
  );
  eq(
    columns.map((c) => c.getAttribute("data-render-key")),
    expectedStages.map((stage) => "board-column:" + stage),
    "column data-render-key",
  );
  eq(
    columns.map((c) => c.querySelector(".board-head h3").textContent),
    ["Queued", "In progress", "In review", "Ready to land", "Done, last 7 days", "Other"],
    "column labels",
  );
  eq(
    columns.map((c) => c.querySelector(".board-head .count").textContent),
    ["14", "5", "36", "0", "6", "2"],
    "column counts",
  );
  eq(
    columns.map((c) => c.getAttribute("aria-label")),
    ["Queued, 14", "In progress, 5", "In review, 36", "Ready to land, 0", "Done, last 7 days, 6", "Other, 2"],
    "column aria labels",
  );
  eq(
    columns.map((c) => c.getAttribute("data-empty")),
    ["false", "false", "false", "true", "false", "false"],
    "column empty flags",
  );
  eq(
    columns.map((c) => {
      const note = c.querySelector(".board-note");
      return note ? note.textContent : null;
    }),
    ["7 waiting on dependencies", null, null, null, null, "1 waiting on dependencies"],
    "column blocked notes",
  );
  check(Boolean(columns[3].querySelector(".empty")), "empty column has empty state");
  eq(columns[3].querySelector(".empty").textContent, "None", "empty column text");
  check(!columns[3].querySelector(".card"), "empty column has no cards");

  const cardUnits = (column) => Array.from(column.querySelectorAll(".card")).map((card) => card.getAttribute("data-unit"));
  const expectedQueued = [
    "example/app:12",
    "example/app:10",
    "example/app:21",
    "example/app:901",
    "example/web:22",
    "example/app:19",
    "example/app:20",
    "example/app:13",
    "example/app:11",
    "example/web:15",
    "example/web:16",
    "example/web:17",
    "example/app:18",
    "example/app:14",
  ];
  eq(cardUnits(columns[0]), expectedQueued.slice(0, 8), "queued first eight order");
  const queuedInitial = Array.from(columns[0].querySelectorAll(".card"));
  const u12Card = queuedInitial.find((card) => card.getAttribute("data-unit") === "example/app:12");
  check(Boolean(u12Card), "u12 card rendered");
  eq(u12Card.getAttribute("data-key"), "card:example/app:12", "card data-key");
  eq(u12Card.getAttribute("data-render-key"), "card:example/app:12", "card data-render-key");
  eq(u12Card.getAttribute("data-focus-key"), "card:example/app:12", "card focus key");
  eq(u12Card.getAttribute("data-root-unit"), "true", "root unit marker");
  check(!u12Card.hasAttribute("data-task-key"), "root unit has no task key");
  const u901Card = queuedInitial.find((card) => card.getAttribute("data-unit") === "example/app:901");
  eq(u901Card.getAttribute("data-task-key"), "task:example/app:900", "task unit key");
  check(!u901Card.hasAttribute("data-root-unit"), "task unit has no root marker");

  const queuedPager = columns[0].querySelector('[data-render-key="pager:board:queued"]');
  check(Boolean(queuedPager), "queued pager wrapper keyed");
  eq(queuedPager.getAttribute("data-key"), "pager:board:queued", "queued pager wrapper data-key");
  const queuedMore = queuedPager.querySelector(".pager-more");
  check(Boolean(queuedMore), "queued pager button exists");
  eq(queuedMore.getAttribute("data-focus-key"), "pager:board:queued", "queued pager focus key");
  check(queuedMore.textContent.includes("Show 6 more"), "queued show more label: " + queuedMore.textContent);
  check(queuedMore.textContent.includes("6 not shown"), "queued not shown label: " + queuedMore.textContent);
  eq(queuedMore.querySelector(".pager-status"), null, "queued pager has no extra status element");
  eq(
    queuedMore.getAttribute("title"),
    "4 Dispatched · 1 Reopened · 1 Created",
    "queued remaining statuses in the pager tooltip",
  );
  queuedMore.click();
  eq(cardUnits(columns[0]), expectedQueued, "queued full order after paging");
  eq(columns[0].querySelectorAll(".card").length, 14, "queued card count after paging");
  check(!queuedPager.querySelector(".pager-more"), "queued pager button removed at end");
  eq(uiStore.get("pager:board:queued", 0), 14, "queued pager state stored");
  check(work.workView.blocks(model, ctx)[0].signature !== initialSignature, "pager state changes signature");

  eq(
    cardUnits(columns[1]),
    ["example/app:502", "example/web:505", "example/app:504", "example/web:503", "example/app:501"],
    "in progress warning and long sorting",
  );
  eq(
    Array.from(columns[1].querySelectorAll(".card")).map((c) => c.getAttribute("data-tone")),
    ["warn", "warn", "warn", "warn", ""],
    "warning and long tone",
  );

  eq(cardUnits(columns[2]), Array.from({ length: 8 }, (_, i) => "example/app:" + (400 + i)), "in review first eight");
  const reviewPager = columns[2].querySelector('[data-render-key="pager:board:in-review"]');
  const reviewMore = reviewPager.querySelector(".pager-more");
  check(reviewMore.textContent.includes("Show 24 more"), "review first pager shows 24: " + reviewMore.textContent);
  check(reviewMore.textContent.includes("28 not shown"), "review first pager not shown 28");
  eq(reviewMore.getAttribute("title"), "28 Submitted", "review first remaining statuses tooltip");
  reviewMore.click();
  eq(columns[2].querySelectorAll(".card").length, 32, "review 32 cards after one page");
  eq(uiStore.get("pager:board:in-review", 0), 32, "review pager state 32");
  const reviewMore2 = reviewPager.querySelector(".pager-more");
  check(Boolean(reviewMore2), "review pager remains after first page");
  check(reviewMore2.textContent.includes("Show 4 more"), "review second pager shows 4: " + reviewMore2.textContent);
  check(reviewMore2.textContent.includes("4 not shown"), "review second pager not shown 4");
  eq(reviewMore2.getAttribute("title"), "4 Submitted", "review second remaining statuses tooltip");
  reviewMore2.click();
  eq(columns[2].querySelectorAll(".card").length, 36, "review 36 cards after second page");
  eq(
    cardUnits(columns[2]),
    Array.from({ length: 36 }, (_, i) => "example/app:" + (400 + i)),
    "review full order",
  );
  check(!reviewPager.querySelector(".pager-more"), "review pager removed at end");
  eq(uiStore.get("pager:board:in-review", 0), 36, "review pager state 36");

  const doneCards = Array.from(columns[4].querySelectorAll(".card"));
  eq(
    doneCards.map((c) => c.getAttribute("data-unit")),
    ["example/app:801", "example/web:802", "example/web:806", "example/app:803", "example/app:804", "example/app:805"],
    "done column is finished[] in model order without a second 7-day filter",
  );
  eq(doneCards.map((c) => c.getAttribute("data-done")), ["true", "true", "true", "true", "true", "true"], "done marker");
  eq(
    doneCards.map((c) => c.querySelector(".pill").textContent),
    ["Landed", "Completed", "Withdrawn", "Landed", "Landed", "Landed"],
    "done statuses",
  );
  eq(doneCards[0].getAttribute("data-task-key"), "task:example/app:900", "done task key");
  eq(doneCards[1].getAttribute("data-root-unit"), "true", "done root unit marker");
  eq(doneCards[5].querySelector(".card-time").textContent, "—", "invalid ended_at shows a dash");

  eq(
    cardUnits(columns[5]),
    ["example/web:701", "example/app:702"],
    "other column item id then project order",
  );
  check(!cardUnits(columns[0]).includes("example/web:701"), "other unit not counted in queued");

  const rawWithoutOther = JSON.parse(JSON.stringify(raw));
  rawWithoutOther.active.units = rawWithoutOther.active.units.filter((u) => u.item.status !== "Replanned");
  const modelWithoutOther = modelMod.buildModel(rawWithoutOther, "", {}, { now: NOW_MS });
  const root2 = document.createElement("div");
  document.body.appendChild(root2);
  const renderer2 = patch.createRenderer({ root: root2, document: document, window: window });
  const render2 = renderer2.render(workView, modelWithoutOther, { ...ctx, model: modelWithoutOther, ui: patch.createUiStore() });
  check(render2.ok, "render without other ok");
  eq(
    Array.from(root2.querySelectorAll(".board-column")).map((c) => c.getAttribute("data-stage")),
    ["queued", "in-progress", "in-review", "ready", "done"],
    "other column omitted without unknown status",
  );

  const workEntry = viewsMod.VIEWS.find((entry) => entry.key === "work");
  eq(viewsMod.VIEWS.map((entry) => entry.key), ["now", "work", "audit", "stats"], "view registry order");
  eq(viewsMod.VIEWS.map((entry) => entry.label), ["Now", "Work", "Audit", "Stats"], "view labels");
  check(viewsMod.VIEWS[1] === work.workView, "the Work entry is the one work.js exports");
  eq(Object.keys(work.workView), ["key", "label", "usesObserve", "badge", "blocks"], "Work entry fields");
  eq(workEntry.placeholder, undefined, "the Work entry is no longer a placeholder");
  eq(workEntry.usesObserve, false, "the Work entry declares that it reads no observe data");
  eq(workEntry.badge(model), { text: "57", label: "57 open units" }, "work badge");
  eq(workEntry.badge({ units: [], needs: [] }), { text: "0", label: "0 open units" }, "work badge without open units");
  eq(work.workView.badge(null), null, "empty model badge is null");
  const registered = workEntry.blocks(model, ctx);
  eq(registered.length, 1, "registered work returns one block");
  eq(registered[0].key, "work", "registered block key");
  check(typeof registered[0].signature === "string", "registered signature string");
  check(!registered[0].signature.includes(String(model.now)), "signature excludes raw now");
  eq(work.workView.blocks(null, ctx).length, 0, "no blocks for null model");
  const planSignature = work.workView.blocks(model, { ...ctx, layout: "plan" })[0].signature;
  check(planSignature !== work.workView.blocks(model, ctx)[0].signature, "plan signature differs from board");
  const planNode = work.workView.blocks(model, { ...ctx, layout: "plan" })[0].build();
  eq(planNode.querySelector(".panel-head h2").textContent, "Plan", "plan panel title");
  check(!planNode.querySelector(".board"), "plan stub has no board");
  eq(
    Array.from(planNode.querySelectorAll(".work-layout button")).map((b) => b.getAttribute("aria-pressed")),
    ["false", "true"],
    "plan layout pressed",
  );
  const unknownNode = work.workView.blocks(model, { ...ctx, layout: "sideways" })[0].build();
  eq(unknownNode.querySelector(".panel-head h2").textContent, "Board", "unknown layout falls back to board");
  check(Boolean(unknownNode.querySelector(".board")), "unknown layout renders board");

  i18n.setLocale("zh");
  const zhCtx = { ...ctx, locale: "zh" };
  render(model, zhCtx);
  eq(root.querySelector("#work .panel-head h2").textContent, "看板", "Chinese board title");
  eq(
    Array.from(root.querySelectorAll(".board-column .board-head h3")).map((n) => n.textContent),
    ["排队", "进行中", "评审中", "待落地", "近 7 天结束", "其他"],
    "Chinese column labels",
  );
  eq(
    root.querySelector(".work-counts").textContent,
    "57 个未结束单元 · 1 个未结束任务",
    "Chinese panel counts",
  );
  eq(
    Array.from(root.querySelectorAll(".work-layout button")).map((b) => b.textContent),
    ["看板", "计划"],
    "Chinese layout buttons",
  );
  eq(root.querySelectorAll(".board-column[data-stage='queued'] .card").length, 14, "queued paging kept after language switch");
  eq(root.querySelectorAll(".board-column[data-stage='in-review'] .card").length, 36, "review paging kept after language switch");
  eq(
    Array.from(root.querySelectorAll(".board-column .board-note")).map((n) => n.textContent),
    ["7 个在等依赖", "1 个在等依赖"],
    "Chinese blocked notes",
  );
  eq(work.workView.badge(model), { text: "57", label: "57 个未结束单元" }, "Chinese badge label");

  i18n.setLocale("en");
  render(model, { ...ctx, locale: "en" });
  eq(root.querySelector("#work .panel-head h2").textContent, "Board", "English title restored");
  eq(root.querySelectorAll(".board-column[data-stage='queued'] .card").length, 14, "queued paging kept after language restore");

  const refreshedRaw = JSON.parse(JSON.stringify(raw));
  const refreshedU12 = refreshedRaw.active.units.find((u) => u.item.id === 12);
  refreshedU12.item.title = "Changed Title";
  const refreshedModel = modelMod.buildModel(refreshedRaw, "", {}, { now: NOW_MS });
  render(refreshedModel, { ...ctx, model: refreshedModel });
  eq(root.querySelectorAll(".board-column[data-stage='queued'] .card").length, 14, "queued paging kept after refresh");
  const refreshedCard = Array.from(root.querySelectorAll(".board-column[data-stage='queued'] .card"))
    .find((card) => card.getAttribute("data-unit") === "example/app:12");
  check(Boolean(refreshedCard), "changed card present after refresh");
  check(refreshedCard.textContent.includes("Changed Title"), "changed title rendered after refresh");
`)
	})

	t.Run("layout address history and requests", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const raw = {
    now: NOW_ISO,
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    stats: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: {
      tasks: [],
      units: [
        mkUnit("example/app", 1, "In progress"),
        mkUnit("example/app", 2, "Dispatched"),
      ],
    },
  };
  const jsonResponse = (status, body) => ({
    status: status,
    ok: status >= 200 && status < 300,
    json: async () => body,
    text: async () => JSON.stringify(body),
  });
  const calls = [];
  const fetchImpl = (input, init) => {
    const url = String(input);
    calls.push({ url: url, method: init && init.method, cache: init && init.cache });
    if (url === "/api/v1/dashboard" || url.startsWith("/api/v1/dashboard?")) {
      return Promise.resolve(jsonResponse(200, raw));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return Promise.resolve(jsonResponse(200, { schema: "devflow.observe.fleet/v1", targets: [] }));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      return Promise.resolve(jsonResponse(200, {
        schema: "devflow.observe.report/v1",
        from: NOW_ISO,
        to: NOW_ISO,
        targets: [],
        total: {},
        errors: [],
      }));
    }
    return Promise.resolve(jsonResponse(404, { type: "urn:devflow:not-found" }));
  };
  const dashCalls = () => calls.filter((call) => call.url === "/api/v1/dashboard" || call.url.startsWith("/api/v1/dashboard?"));
  const historyCalls = [];
  const location = { search: "?view=work", pathname: "/redesign/", href: "http://local/redesign/?view=work" };
  const historyObj = {
    pushState(_state, _title, url) {
      historyCalls.push(String(url));
      const resolved = new URL(String(url), "http://local/redesign/");
      location.pathname = resolved.pathname;
      location.search = resolved.search;
      location.href = resolved.href;
    },
  };
  const timers = {
    setInterval(fn, ms) { return window.setInterval(fn, ms); },
    clearInterval(id) { window.clearInterval(id); },
    setTimeout(fn, ms) { return window.setTimeout(fn, ms); },
    clearTimeout(id) { window.clearTimeout(id); },
  };
  const storage = {
    getItem() { return null; },
    setItem() {},
  };
  const controller = kernel.createController({
    doc: document,
    win: window,
    fetchImpl: fetchImpl,
    now: () => NOW_MS,
    timers: timers,
    storage: storage,
    history: historyObj,
    location: location,
  });
  controller.start();
  await flush();
  const title = () => {
    const node = document.querySelector("#content #work .panel-head h2");
    return node ? node.textContent : "";
  };
  const pressed = () => Array.from(document.querySelectorAll("#content #work .work-layout button"))
    .map((button) => button.getAttribute("aria-pressed"));
  eq(dashCalls().length, 1, "initial dashboard request count");
  eq(title(), "Board", "initial work board title");
  check(Boolean(document.querySelector("#content #work .board")), "initial board rendered");
  eq(pressed(), ["true", "false"], "initial board pressed");
  const badge = document.querySelector("#views a[data-view='work'] .badge");
  check(Boolean(badge), "work header badge exists");
  eq(badge.textContent, "2", "work header badge text");
  eq(badge.getAttribute("aria-label"), "2 open units", "work header badge label");
  eq(
    document.querySelector("#content #work .work-counts").textContent,
    "2 open units · 0 open tasks",
    "panel header counts in controller",
  );
  document.querySelector('[data-focus-key="work-mode:plan"]').click();
  await flush();
  eq(historyCalls.length, 1, "plan switch pushes one history entry");
  check(historyCalls[0].includes("view=work"), "plan URL keeps view=work: " + historyCalls[0]);
  check(historyCalls[0].includes("layout=plan"), "plan URL writes layout=plan: " + historyCalls[0]);
  eq(title(), "Plan", "plan title after switch");
  eq(pressed(), ["false", "true"], "plan pressed after switch");
  check(!document.querySelector("#content #work .board"), "plan switch removes board");
  eq(dashCalls().length, 1, "plan switch adds no dashboard request");
  document.querySelector('[data-focus-key="work-mode:board"]').click();
  await flush();
  eq(historyCalls.length, 2, "board switch pushes one history entry");
  check(historyCalls[1].includes("view=work"), "board URL keeps view=work: " + historyCalls[1]);
  check(!historyCalls[1].includes("layout="), "board URL drops layout=plan: " + historyCalls[1]);
  eq(title(), "Board", "board title after switch");
  eq(pressed(), ["true", "false"], "board pressed after switch");
  check(Boolean(document.querySelector("#content #work .board")), "board restored after switch");
  eq(dashCalls().length, 1, "board switch adds no dashboard request");
  location.search = "?view=work&layout=plan";
  location.href = "http://local/redesign/?view=work&layout=plan";
  window.dispatchEvent(new Event("popstate"));
  await flush();
  eq(title(), "Plan", "popstate restores plan layout");
  check(!document.querySelector("#content #work .board"), "popstate plan removes board");
  eq(dashCalls().length, 1, "popstate to plan adds no dashboard request");
  location.search = "?view=work";
  location.href = "http://local/redesign/?view=work";
  window.dispatchEvent(new Event("popstate"));
  await flush();
  eq(title(), "Board", "popstate restores board layout");
  check(Boolean(document.querySelector("#content #work .board")), "popstate board renders board");
  eq(dashCalls().length, 1, "popstate to board adds no dashboard request");
  location.search = "?view=work&layout=unexpected";
  location.href = "http://local/redesign/?view=work&layout=unexpected";
  window.dispatchEvent(new Event("popstate"));
  await flush();
  eq(title(), "Board", "unknown layout in address falls back to board");
  check(Boolean(document.querySelector("#content #work .board")), "unknown layout renders board");
  eq(dashCalls().length, 1, "unknown layout adds no dashboard request");
  controller.stop();
`)
	})

	t.Run("unit and done cards", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const taskItem = mkItem(900, "task", "In progress", "example/app", "Task Nine Hundred");
  const mkCardUnit = (project, id, status, extra) => {
    const x = extra || {};
    return {
      project: project,
      item: mkItem(id, "unit", status, project, x.title),
      session: x.session === undefined ? "engineer" : x.session,
      session_role: x.role === undefined ? "assignee" : x.role,
      status_at: x.status_at || iso(NOW_MS - 7200000),
      usual_seconds: x.usual_seconds === undefined ? null : x.usual_seconds,
      usual_count: 8,
      blocked: x.blocked || [],
      waits: x.waits || [],
    };
  };
  const wait1 = {
    kind: "answer",
    waited_session: "architect",
    reason: "Need answer",
    started_at: iso(NOW_MS - 300000),
    work_item: null,
  };
  const wait2 = {
    kind: "external",
    reason: "External system",
    started_at: "",
    work_item: { title: "Ticket 5", issue: "example/app#55", id: 55, kind: "work_item", status: "In progress" },
  };
  const u1 = mkCardUnit("example/app", 101, "In progress", {
    role: "assignee",
    usual_seconds: 100,
    blocked: [
      mkDep("example/app", 10, "In progress"),
      mkDep("example/app", 11, "Submitted"),
      mkPending("Need decision"),
    ],
    waits: [wait1, wait2],
  });
  const u2 = mkCardUnit("example/app", 102, "Returned", {
    session: "",
    blocked: [mkDep("example/app", 101, "In progress")],
    waits: [],
  });
  const u3 = mkCardUnit("example/app", 103, "Dispatched", {
    session: "bot",
    status_at: iso(NOW_MS - 3600000),
  });
  const u4 = mkCardUnit("example/app", 104, "In progress", {
    usual_seconds: 100,
    status_at: iso(NOW_MS - 1000 * 1000),
  });
  const u5 = mkCardUnit("example/app", 105, "In progress", {
    usual_seconds: 100,
    status_at: iso(NOW_MS - 499 * 1000),
  });
  const u6 = mkCardUnit("example/app", 106, "In progress", {
    usual_seconds: null,
    status_at: iso(NOW_MS - 1000 * 1000),
  });
  const u7 = mkCardUnit("example/app", 107, "In progress", {
    usual_seconds: 100,
    status_at: iso(NOW_MS - 1000 * 1000),
    blocked: [mkPending("waiting on decision")],
  });
  const u8 = mkCardUnit("example/app", 108, "Unboarded", {});
  const u9 = mkCardUnit("example/app", 109, "In progress", {
    title: '<img src=x onerror="window.__xss=1">',
    session: '<svg onload="window.__xss=2">',
    blocked: [mkPending("<b>blocked raw</b>")],
  });
  const raw = {
    now: NOW_ISO,
    projects: ["example/app", "example/web"],
    waiting: [],
    anomalies: [],
    stats: [],
    decisions: [],
    sessions: [],
    finished: [
      {
        project: "example/app",
        item: mkItem(201, "unit", "Landed", "example/app", "Done 201"),
        ended_at: iso(NOW_MS - 3600000),
        task: taskItem,
        session: "engineer",
      },
      {
        project: "example/web",
        item: mkItem(202, "unit", "Completed", "example/web", "Done 202"),
        ended_at: iso(NOW_MS - 7200000),
        task: null,
        session: null,
      },
      {
        project: "example/app",
        item: mkItem(203, "task", "Completed", "example/app", "Done Task"),
        ended_at: iso(NOW_MS - 10800000),
        task: null,
        session: null,
      },
      {
        project: "example/app",
        item: mkItem(204, "unit", "Landed", "example/app", "Too old"),
        ended_at: iso(NOW_MS - 7 * 24 * 3600 * 1000 - 1),
        task: null,
        session: null,
      },
    ],
    active: {
      tasks: [{
        project: "example/app",
        item: taskItem,
        owner: "architect",
        waits: [],
        units: [u1],
        all_units: [u1],
        total_units: 1,
        landed_units: 0,
      }],
      units: [
        mkCardUnit("example/app", 10, "In progress", {}),
        mkCardUnit("example/app", 11, "Submitted", {}),
        u2,
        u3,
        u4,
        u5,
        u6,
        u7,
        u8,
        u9,
      ],
    },
  };
  const model = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const uiStore = patch.createUiStore();
  const root = document.createElement("div");
  document.body.appendChild(root);
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const ctx = {
    model: model,
    view: "work",
    project: "",
    layout: "board",
    ui: uiStore,
    locale: "en",
    lastSeen: 0,
    navigate() {},
    rerender() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  };
  const workView = work.workView;
  const render = (nextModel, nextCtx) => {
    const result = renderer.render(workView, nextModel, nextCtx);
    check(result.ok, "card render ok: " + (result.error ? result.error.message : ""));
    return result;
  };
  const cardByKey = (rootNode, key) => rootNode.querySelector('[data-key="' + key + '"]');
  const issueLink = (card) => card.querySelector(".card-title .ref");
  const dispatchMouse = (node) => {
    node.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };
  const dispatchKey = (node, key) => {
    node.dispatchEvent(new KeyboardEvent("keydown", { key: key, bubbles: true, cancelable: true }));
  };
  const detailRows = (card) => Array.from(card.querySelectorAll(".card-detail .detail-row"));
  const rowByLabel = (card, label) => detailRows(card).find(
    (row) => row.querySelector("dt") && row.querySelector("dt").textContent === label,
  );
  render(model, ctx);

  const u1Card = cardByKey(root, "card:example/app:101");
  check(Boolean(u1Card), "u1 card exists");
  eq(u1Card.tagName, "ARTICLE", "card tag");
  check(u1Card.classList.contains("card"), "card class");
  eq(u1Card.getAttribute("role"), "button", "card role");
  eq(u1Card.getAttribute("tabindex"), "0", "card tabindex");
  eq(u1Card.getAttribute("aria-expanded"), "false", "card initially collapsed");
  eq(u1Card.getAttribute("data-unit"), "example/app:101", "card data-unit");
  eq(u1Card.getAttribute("data-task-key"), "task:example/app:900", "task card key");
  check(!u1Card.hasAttribute("data-root-unit"), "task card is not root");
  eq(
    u1Card.getAttribute("aria-label"),
    "example/app#101 unit 101, In progress",
    "card aria label includes issue title status",
  );
  const u1Detail = u1Card.querySelector(".card-detail");
  check(Boolean(u1Detail), "card detail container exists");
  eq(u1Card.getAttribute("aria-controls"), u1Detail.id, "aria-controls matches detail id");
  eq(u1Detail.hidden, true, "card detail hidden initially");
  const u1Issue = issueLink(u1Card);
  check(Boolean(u1Issue), "u1 issue link exists");
  eq(u1Issue.tagName, "A", "issue link anchor");
  eq(u1Issue.textContent, "app#101", "multi-project issue label");
  eq(u1Issue.querySelector(".ref-repo").textContent, "app", "repo span present");
  eq(u1Issue.getAttribute("href"), "https://github.com/example/app/issues/101", "issue href");
  eq(u1Issue.getAttribute("title"), "example/app#101 unit 101", "issue full title");
  eq(u1Issue.getAttribute("aria-label"), "example/app#101 unit 101", "issue full aria label");
  eq(u1Issue.getAttribute("data-focus-key"), "card-issue:example/app:101", "issue focus key");
  eq(u1Card.querySelector(".project"), null, "multi-project card carries no project badge");
  eq(u1Card.querySelector(".card-text").textContent, "unit 101", "card title text");
  eq(u1Card.querySelector(".pill").textContent, "In progress", "card status pill");
  eq(u1Card.querySelector(".card-session").textContent, "engineer", "card session");
  eq(
    Array.from(u1Card.querySelector(".card-meta").children).map((node) => node.classList.contains("pill") ? "pill" : node.className),
    ["pill", "muted card-session"],
    "card meta holds the status and the session",
  );
  check(!u1Card.querySelector(".stuck-cue"), "blocked unit has no long tag");
  check(Boolean(u1Card.querySelector(".card-foot .waits-for")), "blocked card shows waits for chips");
  check(!u1Card.querySelector(".card-foot .elapsed"), "blocked card replaces elapsed meter");
  eq(u1Card.querySelector(".summary-blocked"), null, "blocked card has no blocked-count tag");
  check(!/\d+ blocked/.test(u1Card.textContent), "blocked card summary has no N blocked text: " + u1Card.textContent);
  eq(u1Card.querySelector(".summary-waits").textContent, "2 waiting", "waiting count");
  eq(u1Card.querySelectorAll(".card-foot .waits-for .dep").length, 2, "summary dependency chips");
  check(u1Card.querySelector(".card-foot .waits-for").textContent.includes("a decision"), "summary pending tag");

  u1Card.click();
  eq(u1Card.getAttribute("aria-expanded"), "true", "click expands card");
  eq(u1Detail.hidden, false, "detail shown after click");
  eq(uiStore.get("card:example/app:101", false), true, "card open state stored");
  check(Boolean(u1Detail.querySelector(".details")), "detail uses unitDetails dl");
  const taskRow = rowByLabel(u1Card, "Task");
  check(Boolean(taskRow), "detail task row");
  const taskLink = taskRow.querySelector("a.ref");
  eq(taskLink.textContent, "app#900", "detail task link label");
  eq(taskLink.getAttribute("title"), "example/app#900 Task Nine Hundred", "detail task link title");
  check(taskRow.textContent.includes("Task Nine Hundred"), "detail task row title");
  const projectRow = rowByLabel(u1Card, "Project");
  check(Boolean(projectRow), "detail project row");
  eq(projectRow.querySelector("dd").textContent, "example/app", "detail project value");
  const sessionRow = rowByLabel(u1Card, "Assignee");
  check(Boolean(sessionRow), "detail assignee row");
  eq(sessionRow.querySelector("dd").textContent, "engineer", "detail session value");
  check(Boolean(rowByLabel(u1Card, "In this status since")), "detail status time row");
  const usualRow = rowByLabel(u1Card, "Usual duration");
  check(Boolean(usualRow), "detail usual row");
  eq(usualRow.querySelector("dd").textContent, "1m (median of 8 records)", "detail usual text");
  const blockedRow = rowByLabel(u1Card, "Blocked by");
  check(Boolean(blockedRow), "detail blocked by row");
  eq(blockedRow.querySelectorAll("li").length, 2, "detail dependency rows");
  check(blockedRow.textContent.includes("Submitted"), "detail dependency status");
  const pendingRows = detailRows(u1Card).filter(
    (row) => row.querySelector("dt") && row.querySelector("dt").textContent === "Waiting for a decision",
  );
  eq(pendingRows.length, 1, "detail pending row");
  eq(pendingRows[0].querySelector("dd").textContent, "Need decision", "detail pending text");
  eq(
    blockedRow.querySelectorAll("li").length + pendingRows.length,
    3,
    "blocked count matches detail rows",
  );
  const waitsRow = rowByLabel(u1Card, "Open waits");
  check(Boolean(waitsRow), "detail open waits row");
  eq(waitsRow.querySelectorAll(".wait-line").length, 2, "waiting count matches detail rows");
  check(waitsRow.textContent.includes("Waiting for an answer from architect"), "answer wait phrase");
  check(waitsRow.textContent.includes("5m"), "answer wait elapsed");
  check(waitsRow.textContent.includes("Waiting for an external condition"), "external wait phrase");
  check(waitsRow.textContent.includes("Ticket 5"), "wait work item title");
  check(waitsRow.textContent.includes("External system"), "wait reason");
  check(waitsRow.textContent.includes("time unknown"), "invalid wait time text");
  const unblocksRow = rowByLabel(u1Card, "Unblocks");
  check(Boolean(unblocksRow), "detail unblocks row");
  const dependentLink = unblocksRow.querySelector("a.ref");
  eq(dependentLink.textContent, "app#102", "detail dependent link");
  eq(dependentLink.getAttribute("title"), "example/app#102 unit 102", "detail dependent title");

  const issueClick = issueLink(u1Card);
  issueClick.addEventListener("click", (event) => event.preventDefault());
  dispatchMouse(issueClick);
  eq(u1Card.getAttribute("aria-expanded"), "true", "clicking issue link does not toggle");
  const detailLink = taskRow.querySelector("a.ref");
  detailLink.addEventListener("click", (event) => event.preventDefault());
  dispatchMouse(detailLink);
  eq(u1Card.getAttribute("aria-expanded"), "true", "clicking detail link does not toggle");
  u1Card.click();
  eq(u1Card.getAttribute("aria-expanded"), "false", "second click collapses card");
  eq(u1Detail.hidden, true, "detail hidden after collapse");
  eq(uiStore.get("card:example/app:101", false), false, "card closed state stored");
  u1Card.querySelector(".card-text").dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  eq(u1Card.getAttribute("aria-expanded"), "true", "clicking card content toggles card");
  u1Card.click();

  const u2Card = cardByKey(root, "card:example/app:102");
  eq(u2Card.getAttribute("data-tone"), "warn", "returned card tone");
  const u2Pill = u2Card.querySelector(".pill");
  eq(u2Pill.getAttribute("data-tone"), "warn", "returned pill tone");
  check(Boolean(u2Pill.querySelector("svg")), "returned pill warning icon");
  eq(u2Pill.textContent, "Returned", "returned pill text");
  eq(u2Card.querySelector(".card-session").textContent, "unassigned", "unit without session shows unassigned");
  eq(u2Card.querySelector(".summary-blocked"), null, "u2 has no blocked-count tag");
  check(!u2Card.querySelector(".summary-waits"), "zero waiting count hidden");
  check(!u2Card.querySelector(".card-foot .elapsed"), "u2 blocked card has no elapsed meter");

  const u3Card = cardByKey(root, "card:example/app:103");
  const readyTag = u3Card.querySelector('.card-foot .tag[data-tone="good"]');
  check(Boolean(readyTag), "ready unit has ready tag");
  eq(readyTag.textContent, "ready to start", "ready tag text");
  check(!u3Card.querySelector(".card-foot .elapsed"), "ready unit hides elapsed meter");
  check(!u3Card.querySelector(".summary-blocked"), "ready unit has no blocked tag");
  check(!u3Card.querySelector(".summary-waits"), "ready unit has no waiting tag");

  const u4Card = cardByKey(root, "card:example/app:104");
  check(Boolean(u4Card.querySelector(".card-foot .stuck-cue")), "long unit shows long tag at the card foot");
  eq(u4Card.querySelector(".card-meta .stuck-cue"), null, "long tag is not on the status line");
  eq(textOfNode(u4Card.querySelector(".stuck-cue")), "5× usual", "long tag uses the short wording");
  check(Boolean(u4Card.querySelector('.stuck-cue[data-tone="warn"] .icon-clock')), "long tag keeps the warn tone and clock icon");
  eq(u4Card.getAttribute("data-tone"), "warn", "long card tone");
  check(Boolean(u4Card.querySelector(".card-foot .elapsed")), "long unit shows elapsed meter");
  check(parseFloat(window.getComputedStyle(u4Card).minHeight) >= 38, "card min height at least 38px");
  check(!cardByKey(root, "card:example/app:105").querySelector(".stuck-cue"), "slightly below 5x hides long tag");
  check(!cardByKey(root, "card:example/app:106").querySelector(".stuck-cue"), "no usual duration hides long tag");
  check(cardByKey(root, "card:example/app:106").textContent.includes("no usual yet"), "no usual text shown");
  check(!cardByKey(root, "card:example/app:107").querySelector(".stuck-cue"), "blocked long unit hides long tag");
  const u7Waits = cardByKey(root, "card:example/app:107").querySelector(".card-foot .waits-for");
  eq(
    u7Waits ? Array.from(u7Waits.children).map((node) => node.textContent) : null,
    ["after", "a decision"],
    "a card blocked only by a decision reads after a decision",
  );

  const u8Pill = cardByKey(root, "card:example/app:108").querySelector(".pill");
  eq(u8Pill.getAttribute("data-tone"), "warn", "unboarded pill tone");
  check(Boolean(u8Pill.querySelector("svg")), "unboarded pill icon");
  eq(u8Pill.textContent, "Unboarded", "unboarded pill text");
  eq(cardByKey(root, "card:example/app:108").getAttribute("data-tone"), "warn", "unboarded card tone");

  const u9Card = cardByKey(root, "card:example/app:109");
  check(Boolean(u9Card), "raw text card exists");
  check(window.__xss === undefined, "card content does not execute HTML");
  eq(u9Card.querySelector("img"), null, "card creates no img element");
  eq(u9Card.querySelector("b"), null, "card creates no b element");
  eq(u9Card.querySelector(".card-text").textContent, '<img src=x onerror="window.__xss=1">', "title literal text");
  eq(u9Card.querySelector(".card-session").textContent, '<svg onload="window.__xss=2">', "session literal text");
  u9Card.click();
  const u9Detail = u9Card.querySelector(".card-detail");
  check(u9Detail.textContent.includes("<b>blocked raw</b>"), "detail raw blocked text literal");
  eq(u9Detail.querySelector("b"), null, "detail creates no b element");
  check(window.__xss === undefined, "expanded raw text does not execute");

  const doneColumn = root.querySelector('.board-column[data-stage="done"]');
  eq(
    Array.from(doneColumn.querySelectorAll(".card")).map((card) => card.getAttribute("data-key")),
    ["card:example/app:201", "card:example/web:202", "card:example/app:203", "card:example/app:204"],
    "done cards list finished[] without a second 7-day filter",
  );
  const d1 = cardByKey(root, "card:example/app:201");
  check(d1.classList.contains("card-done"), "done card class");
  eq(d1.getAttribute("data-done"), "true", "done card marker");
  eq(d1.getAttribute("data-task-key"), "task:example/app:900", "done card task key");
  eq(
    ["role", "tabindex", "aria-expanded", "aria-controls"].map((name) => d1.getAttribute(name)),
    [null, null, null, null],
    "done card is not an expandable control",
  );
  eq(d1.querySelector(".card-detail"), null, "done card has no detail container");
  eq(d1.querySelector(".pill").textContent, "Landed", "done status");
  eq(d1.querySelector(".card-session").textContent, "engineer", "done session");
  check(!d1.textContent.includes("unassigned"), "done unit with session omits unassigned");
  check(!d1.querySelector(".card-kind"), "done unit has no task label");
  const d1Time = d1.querySelector(".card-time time");
  check(Boolean(d1Time), "done time element");
  eq(d1Time.textContent, "1h ago", "done relative time");
  eq(d1Time.getAttribute("title"), "2026-12-20 11:00:00 UTC+00:00", "done full title time");
  const d1Task = d1.querySelector(".card-meta .card-task");
  check(Boolean(d1Task), "done card names its task on the card");
  eq(textOfNode(d1Task), "task app#900", "done card task marker and reference");
  const d1TaskLink = d1Task ? d1Task.querySelector("a.ref") : null;
  eq(attrOfNode(d1TaskLink, "href"), "https://github.com/example/app/issues/900", "done task href");
  eq(attrOfNode(d1TaskLink, "title"), "example/app#900 Task Nine Hundred", "done task title attr");
  eq(attrOfNode(d1TaskLink, "data-focus-key"), "card-task:example/app:201", "done task focus key");
  d1.click();
  dispatchKey(d1, "Enter");
  eq(d1.getAttribute("aria-expanded"), null, "clicking a done card does not expand it");
  eq(uiStore.has("card:example/app:201"), false, "done card stores no open state");

  const d2 = cardByKey(root, "card:example/web:202");
  eq(d2.querySelector(".card-session"), null, "done unit without session omits session");
  check(!d2.textContent.includes("unassigned"), "done unit without session omits unassigned");
  eq(d2.querySelector(".card-time time").textContent, "2h ago", "d2 relative time");
  eq(d2.querySelector(".card-time time").getAttribute("title"), "2026-12-20 10:00:00 UTC+00:00", "d2 title time");
  eq(d2.querySelector(".card-task"), null, "done unit without a task shows no task marker");

  const d3 = cardByKey(root, "card:example/app:203");
  eq(d3.querySelector(".card-kind").textContent, "task", "done task entry labeled task");
  eq(d3.querySelector(".card-session"), null, "done task entry omits session");
  eq(d3.querySelector(".card-time time").textContent, "3h ago", "d3 relative time");
  eq(d3.querySelector(".card-time time").getAttribute("title"), "2026-12-20 09:00:00 UTC+00:00", "d3 title time");
  eq(d3.querySelector(".card-task"), null, "done task entry without a parent task shows no task reference");

  dispatchKey(u4Card, "Enter");
  eq(u4Card.getAttribute("aria-expanded"), "true", "card Enter expands");
  dispatchKey(u4Card, " ");
  eq(u4Card.getAttribute("aria-expanded"), "false", "card Space collapses");
  dispatchKey(u4Card, "Enter");
  eq(u4Card.getAttribute("aria-expanded"), "true", "card Enter expands again");
  eq(cardByKey(root, "card:example/app:105").getAttribute("aria-expanded"), "false", "other card stays closed");

  check(window.__xss === undefined, "raw text still inert after interactions");
  check(!d1.querySelector("img"), "done card creates no img element");

  const singleModel = modelMod.buildModel(raw, "example/app", {}, { now: NOW_MS });
  const singleRoot = document.createElement("div");
  document.body.appendChild(singleRoot);
  const singleRenderer = patch.createRenderer({ root: singleRoot, document: document, window: window });
  const singleResult = singleRenderer.render(workView, singleModel, {
    ...ctx,
    model: singleModel,
    project: "example/app",
    ui: patch.createUiStore(),
  });
  check(singleResult.ok, "single-project render ok");
  const singleCard = cardByKey(singleRoot, "card:example/app:101");
  check(Boolean(singleCard), "single-project card exists");
  const singleLink = issueLink(singleCard);
  eq(singleLink.textContent, "#101", "single-project issue label");
  eq(singleLink.querySelector(".ref-repo"), null, "single-project omits repo span");
  eq(singleLink.getAttribute("title"), "example/app#101 unit 101", "single-project full issue title");
  eq(singleLink.getAttribute("aria-label"), "example/app#101 unit 101", "single-project full issue aria");
  eq(singleCard.getAttribute("aria-label"), "example/app#101 unit 101, In progress", "single-project card aria");
  eq(singleCard.querySelector(".project"), null, "single-project omits project badge");

  if (u1Card.getAttribute("aria-expanded") !== "true") u1Card.click();
  if (u4Card.getAttribute("aria-expanded") !== "true") dispatchKey(u4Card, "Enter");
  const focusKeys = Array.from(root.querySelectorAll("[data-focus-key]"))
    .map((node) => node.getAttribute("data-focus-key"));
  check(focusKeys.length > 10, "many focus keys rendered");
  check(focusKeys.every((key) => typeof key === "string" && key !== ""), "focus keys non-empty");
  eq(new Set(focusKeys).size, focusKeys.length, "focus keys unique across cards and details");
  for (const expectedKey of [
    "card-issue:example/app:101",
    "card-issue:example/app:201",
    "card-task:example/app:201",
    "unit-task:example/app:101",
    "unit-blocked:example/app:101:0",
    "unit-unblocks:example/app:101:0",
    "unit-waiting:example/app:101:0",
  ]) {
    check(focusKeys.includes(expectedKey), "focus key present: " + expectedKey);
  }

  i18n.setLocale("zh");
  render(model, { ...ctx, locale: "zh" });
  eq(root.querySelector("#work .panel-head h2").textContent, "看板", "Chinese Work title");
  eq(
    root.querySelector('.board-column[data-stage="in-progress"] .board-head h3').textContent,
    "进行中",
    "Chinese in progress heading",
  );
  eq(cardByKey(root, "card:example/app:104").getAttribute("aria-expanded"), "true", "open card survives language switch");
  eq(cardByKey(root, "card:example/app:104").querySelector(".card-detail").hidden, false, "open detail survives language switch");
  eq(cardByKey(root, "card:example/app:105").getAttribute("aria-expanded"), "false", "closed card survives language switch");
  eq(textOfNode(cardByKey(root, "card:example/app:201").querySelector(".card-task")), "任务 app#900", "Chinese done task marker");
  eq(textOfNode(cardByKey(root, "card:example/app:201").querySelector(".card-time")), "1 小时前", "Chinese done relative time");
  i18n.setLocale("en");
  render(model, { ...ctx, locale: "en" });
  eq(cardByKey(root, "card:example/app:104").getAttribute("aria-expanded"), "true", "open card survives language restore");
  eq(cardByKey(root, "card:example/app:105").getAttribute("aria-expanded"), "false", "closed card survives language restore");

  const failingView = {
    key: "work",
    label: "Work",
    badge() { return null; },
    blocks() {
      return [{
        key: "work",
        signature: "failing-render",
        build() { throw new Error("card build failed"); },
      }];
    },
  };
  const failed = renderer.render(failingView, model, ctx);
  check(failed.ok === false, "failing render is rejected");
  eq(cardByKey(root, "card:example/app:104").getAttribute("aria-expanded"), "true", "open card survives failed render");
  eq(cardByKey(root, "card:example/app:104").querySelector(".card-detail").hidden, false, "open detail survives failed render");
  eq(cardByKey(root, "card:example/app:105").getAttribute("aria-expanded"), "false", "closed card survives failed render");
  render(model, ctx);
  eq(cardByKey(root, "card:example/app:104").getAttribute("aria-expanded"), "true", "open card remains after recovery");
  eq(uiStore.get("card:example/app:104", false), true, "open state remains in ui after recovery");

  const refreshedRaw = JSON.parse(JSON.stringify(raw));
  refreshedRaw.active.units.push(mkCardUnit("example/app", 110, "Dispatched", {
    status_at: iso(NOW_MS - 3600000),
  }));
  const refreshedModel = modelMod.buildModel(refreshedRaw, "", {}, { now: NOW_MS });
  render(refreshedModel, { ...ctx, model: refreshedModel });
  eq(cardByKey(root, "card:example/app:104").getAttribute("aria-expanded"), "true", "open card survives refresh");
  eq(cardByKey(root, "card:example/app:105").getAttribute("aria-expanded"), "false", "closed card survives refresh");
  const newCard = cardByKey(root, "card:example/app:110");
  check(Boolean(newCard), "new card rendered on refresh");
  eq(newCard.getAttribute("aria-expanded"), "false", "new card defaults collapsed");
  eq(Boolean(uiStore.get("card:example/app:110", false)), false, "new card has no open state");
`)
	})
}

// TestRedesignWorkPlan checks the Plan task groups, step columns, default expansion, paging and the selection with its details.
func TestRedesignWorkPlan(t *testing.T) {
	t.Run("plan task groups steps paging and state", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const app = "example/app";
  const web = "example/web";
  const mkPlanUnit = (project, id, status, extra) => {
    const x = extra || {};
    const unit = mkUnit(project, id, status, {
      status_at: x.status_at || iso(NOW_MS - 3600000),
      usual_seconds: x.usual_seconds,
    });
    unit.item.title = x.title || ("Plan " + id);
    if (x.blocked) unit.blocked = x.blocked;
    if (x.session !== undefined) unit.session = x.session;
    unit.waits = x.waits || [];
    return unit;
  };
  const mkTask = (project, id, title, owner, units, extra) => {
    const x = extra || {};
    const all = x.all_units === undefined ? units : x.all_units;
    return {
      project: project,
      item: mkItem(id, "task", "In progress", project, title),
      owner: owner,
      waits: x.waits || [],
      units: units,
      all_units: all,
      total_units: x.total_units === undefined ? all.length : x.total_units,
      landed_units: x.landed_units === undefined ? 0 : x.landed_units,
    };
  };

  const task1Unit = mkPlanUnit(app, 101, "Dispatched");
  const t201 = mkPlanUnit(app, 201, "In progress");
  const t202 = mkPlanUnit(app, 202, "Submitted");
  const t203 = mkPlanUnit(app, 203, "Replanned");
  const t204 = mkPlanUnit(app, 204, "Unboarded");
  const t205 = mkPlanUnit(app, 205, "Dispatched");
  const readyUnits = [];
  for (let id = 500; id <= 527; id += 1) {
    readyUnits.push(mkPlanUnit(app, id, "Dispatched"));
  }
  readyUnits.push(mkPlanUnit(web, 600, "Dispatched"));
  const t206 = mkPlanUnit(app, 206, "Dispatched", { blocked: [mkDep(app, 201)] });
  const t207 = mkPlanUnit(app, 207, "Created", {
    blocked: [mkDep(app, 206), mkDep(app, 201)],
  });
  const t208 = mkPlanUnit(app, 208, "Created", {
    blocked: [mkDep(app, 207), mkDep(app, 205)],
  });
  const t209 = mkPlanUnit(app, 209, "Dispatched", {
    blocked: [mkDep(app, 9999), mkPending("waiting for Unit 9")],
  });
  const betaUnits = [
    t201, t202, t203, t204, t205,
    ...readyUnits,
    t206, t207, t208, t209,
  ];
  const betaAll = [
    mkPlanUnit(app, 981, "Landed"),
    mkPlanUnit(app, 982, "Landed"),
    mkPlanUnit(app, 983, "Approved"),
    mkPlanUnit(app, 984, "In progress"),
    mkPlanUnit(app, 985, "Dispatched"),
    mkPlanUnit(app, 986, "Dispatched"),
  ];
  const c301 = mkPlanUnit(app, 301, "Created", { blocked: [mkDep(app, 302)] });
  const c302 = mkPlanUnit(app, 302, "Dispatched", { blocked: [mkDep(app, 301)] });
  const c310 = mkPlanUnit(app, 310, "Created", { blocked: [mkDep(app, 8888)] });
  const tasks = [
    mkTask(app, 1, "Task Alpha", "architect", [task1Unit]),
    mkTask(app, 2, "Task Beta", "engineer", betaUnits, {
      all_units: betaAll,
      total_units: 6,
      landed_units: 2,
      waits: [{
        kind: "answer",
        waited_session: "architect",
        reason: "Need answer",
        started_at: iso(NOW_MS - 300000),
        work_item: null,
      }],
    }),
    mkTask(app, 3, "Task Cycle", null, [c301, c302, c310]),
  ];
  for (let id = 4; id <= 12; id += 1) {
    if (id === 11) {
      tasks.push(mkTask(app, id, "Task Empty", null, [], {
        all_units: [],
        total_units: 0,
        landed_units: 0,
      }));
    } else {
      const unit = mkPlanUnit(app, 600 + id, "Dispatched");
      tasks.push(mkTask(app, id, "Task " + id, "owner" + id, [unit]));
    }
  }
  const rootUnits = [
    mkPlanUnit(app, 701, "In progress"),
    mkPlanUnit(web, 702, "Approved"),
    mkPlanUnit(app, 703, "Created", { blocked: [mkDep(web, 702)] }),
    mkPlanUnit(app, 704, "Dispatched"),
  ];
  const raw = {
    now: NOW_ISO,
    projects: [app, web],
    waiting: [],
    anomalies: [],
    stats: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: tasks, units: rootUnits },
  };
  let currentModel = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const uiStore = patch.createUiStore();
  const root = document.createElement("div");
  root.style.width = "420px";
  document.body.appendChild(root);
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const ctx = {
    model: currentModel,
    view: "work",
    project: "",
    layout: "plan",
    ui: uiStore,
    locale: "en",
    lastSeen: 0,
    navigate() {},
    rerender() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  };
  const workView = work.workView;
  const render = (nextModel, nextCtx) => {
    currentModel = nextModel;
    const result = renderer.render(workView, nextModel, nextCtx);
    check(result.ok, "plan render ok: " + (result.error ? result.error.message : ""));
    return result;
  };
  const groupByKey = (key) => root.querySelector('.plan-group[data-key="' + key + '"]');
  const toggleOf = (key) => {
    const group = groupByKey(key);
    return group ? group.querySelector(".plan-toggle") : null;
  };
  const columnByKey = (key) => root.querySelector('.plan-column[data-key="' + key + '"]');
  const nodeKeys = (column) => Array.from(column.querySelectorAll(".plan-node"))
    .map((node) => node.getAttribute("data-key"));
  const dispatchMouse = (node) => {
    node.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };
  const dispatchKey = (node, key) => {
    node.dispatchEvent(new KeyboardEvent("keydown", { key: key, bubbles: true, cancelable: true }));
  };

  render(currentModel, ctx);
  eq(root.querySelector("#work .panel-head h2").textContent, "Plan", "plan panel title");
  eq(
    root.querySelector("#work .plan-hint").textContent,
    "Each step can start once the step before it is done. Select a unit to trace what it waits for and what waits for it. Steps count unmet dependencies only.",
    "plan hint text",
  );
  check(!root.querySelector(".board"), "plan has no board");
  eq(uiStore.get("plan:default", null), "plan:task:example/app:2", "plan default recorded at the first Plan render");
  let groups = Array.from(root.querySelectorAll(".plan-group"));
  eq(groups.length, 10, "initial plan task page shows ten groups");
  eq(
    groups.slice(0, 3).map((group) => group.getAttribute("data-key")),
    ["plan:task:example/app:1", "plan:task:example/app:2", "plan:task:example/app:3"],
    "plan group keys preserve task order",
  );
  eq(
    groups.slice(0, 3).map((group) => group.querySelector(".plan-toggle").getAttribute("aria-expanded")),
    ["false", "true", "false"],
    "default opens first task with moving units",
  );
  const taskPager = root.querySelector('[data-render-key="pager:plan:tasks"]');
  check(Boolean(taskPager), "plan task pager wrapper keyed");
  eq(taskPager.getAttribute("data-key"), "pager:plan:tasks", "plan task pager data-key");
  const taskMore = Array.from(taskPager.children).find((node) => node.classList.contains("pager-more"));
  check(Boolean(taskMore), "plan task pager button exists");
  eq(taskMore.getAttribute("data-focus-key"), "pager:plan:tasks", "plan task pager focus key");
  check(taskMore.textContent.includes("Show 3 more"), "plan task pager show more text");
  check(taskMore.textContent.includes("3 not shown"), "plan task pager not shown text");

  const group2 = groupByKey("plan:task:example/app:2");
  check(Boolean(group2), "preferred task group exists");
  eq(group2.getAttribute("data-state-key"), null, "plan group itself has no state key");
  eq(toggleOf("plan:task:example/app:2").getAttribute("data-state-key"), "plan:task:example/app:2", "plan toggle state key");
  eq(group2.getAttribute("data-render-key"), "plan-group:task:example/app:2", "plan group render key");
  const toggle2 = toggleOf("plan:task:example/app:2");
  eq(toggle2.tagName, "BUTTON", "plan toggle is button");
  eq(toggle2.getAttribute("data-focus-key"), "plan:task:example/app:2", "plan toggle focus key");
  eq(toggle2.getAttribute("aria-expanded"), "true", "preferred task expanded");
  eq(toggle2.getAttribute("aria-controls"), group2.querySelector(".disclosure-body").id, "plan toggle controls body");
  check(toggle2.querySelector(".icon"), "plan toggle has chevron icon");
  const taskHead = toggle2.querySelector(".task-head");
  const taskRef = taskHead.querySelector("ref") || taskHead.querySelector(".ref");
  eq(taskRef.tagName, "SPAN", "task reference is not a link");
  eq(taskRef.textContent, "app#2", "task reference label");
  eq(taskRef.querySelector(".ref-repo").textContent, "app", "task reference repo span");
  eq(taskRef.getAttribute("title"), "example/app#2 Task Beta", "task reference full title");
  eq(taskHead.querySelector(".task-title").textContent, "Task Beta", "task summary title");
  eq(taskHead.querySelector(".plan-owner").textContent, "owner engineer", "task summary owner");
  const taskProgress = toggle2.querySelector(".task-progress .progress");
  const taskBreakdown = "2 done · 1 ready to land · 1 in progress · 2 queued";
  eq(taskProgress.getAttribute("aria-label"), taskBreakdown, "task progress aria label");
  eq(toggle2.querySelector(".plan-progress-text").textContent, taskBreakdown, "task progress visible breakdown");
  eq(toggle2.querySelectorAll(".task-progress .progress-seg").length, 4, "task progress segments");
  eq(toggle2.querySelector(".task-landed").textContent, "2 / 6 landed", "task landed text");
  eq(toggle2.querySelector(".plan-steps").textContent, "3 dependency steps to go", "task steps left text");
  const summaryRows = (summary) => Array.from(summary.children).map((row) => ({
    row: row.className,
    parts: Array.from(row.children).map((part) => part.classList.contains("ref") ? "ref" : part.className),
  }));
  eq(
    summaryRows(toggle2.querySelector(".plan-task")),
    [
      { row: "task-head", parts: ["ref", "task-title", "muted nowrap plan-owner"] },
      { row: "task-progress", parts: ["progress", "task-landed nowrap"] },
      { row: "task-foot", parts: ["muted plan-progress-text", "muted nowrap plan-steps"] },
    ],
    "task summary is three rows: title and owner, bar and landed, counts and steps",
  );
  const taskWaits = group2.querySelector(".plan-task-waits");
  check(Boolean(taskWaits), "task waits rendered in summary");
  eq(taskWaits.querySelectorAll(".wait-line").length, 1, "task wait line count");
  check(taskWaits.textContent.includes("Waiting for an answer from architect: Need answer"), "task wait phrase");
  check(taskWaits.textContent.includes("5m"), "task wait elapsed");

  eq(groupByKey("plan:task:example/app:1").querySelector(".plan-toggle").getAttribute("aria-expanded"), "false", "first queued task collapsed by default");
  eq(groupByKey("plan:task:example/app:1").querySelector(".disclosure-body").hidden, true, "collapsed body hidden");
  eq(groupByKey("plan:task:example/app:3").querySelector(".plan-toggle").getAttribute("aria-expanded"), "false", "second queued task collapsed");

  const grid = group2.querySelector(".plan-grid");
  check(Boolean(grid), "open task builds plan grid");
  eq(grid.getAttribute("data-key"), "plan-grid:task:example/app:2", "plan grid data-key");
  eq(grid.getAttribute("data-render-key"), "plan-grid:task:example/app:2", "plan grid render key");
  eq(grid.getAttribute("data-scroll-key"), "plan:example/app:201", "plan grid scroll key");
  const gridColumns = Array.from(grid.querySelectorAll(".plan-column"));
  eq(
    gridColumns.map((column) => column.getAttribute("data-key")),
    [
      "plan:task:example/app:2:flight",
      "plan:task:example/app:2:ready",
      "plan:task:example/app:2:step1",
      "plan:task:example/app:2:step2",
      "plan:task:example/app:2:step3",
    ],
    "plan column order and keys",
  );
  eq(
    gridColumns.map((column) => column.getAttribute("data-render-key")),
    [
      "plan-column:task:example/app:2:flight",
      "plan-column:task:example/app:2:ready",
      "plan-column:task:example/app:2:step1",
      "plan-column:task:example/app:2:step2",
      "plan-column:task:example/app:2:step3",
    ],
    "plan column render keys",
  );
  eq(
    gridColumns.map((column) => column.querySelector(".plan-head h4").textContent.replace(/\d+$/, "").trim()),
    ["Moving now", "Ready to start", "Step", "Step", "Step"],
    "plan column titles",
  );
  eq(
    gridColumns.map((column) => column.querySelector(".plan-head .count").textContent),
    ["4", "30", "2", "1", "1"],
    "plan column counts",
  );
  eq(
    gridColumns.map((column) => column.querySelector(".plan-head .muted").textContent),
    [
      "in progress, in review, landing",
      "nothing in the way",
      "after the units moving now",
      "after step 1",
      "after step 2",
    ],
    "plan column notes",
  );
  eq(
    nodeKeys(gridColumns[0]),
    ["plan:example/app:201", "plan:example/app:202", "plan:example/app:203", "plan:example/app:204"],
    "flight sorting by dependents then project and id",
  );
  check(nodeKeys(gridColumns[0]).includes("plan:example/app:203"), "moving now includes unknown stage unit");
  eq(nodeKeys(gridColumns[2]), ["plan:example/app:206", "plan:example/app:209"], "step 1 order");
  eq(nodeKeys(gridColumns[3]), ["plan:example/app:207"], "step 2 order");
  eq(nodeKeys(gridColumns[4]), ["plan:example/app:208"], "step 3 order");
  check(!grid.querySelector('[data-key="plan:example/app:2:step4"]'), "fake Unit 9 text does not create extra step");
  eq(
    nodeKeys(gridColumns[1]).slice(0, 10),
    [
      "plan:example/app:205",
      "plan:example/app:500",
      "plan:example/app:501",
      "plan:example/app:502",
      "plan:example/app:503",
      "plan:example/app:504",
      "plan:example/app:505",
      "plan:example/app:506",
      "plan:example/app:507",
      "plan:example/app:508",
    ],
    "ready column first page order",
  );

  const node201 = grid.querySelector('[data-key="plan:example/app:201"]');
  eq(node201.tagName, "BUTTON", "plan node is button");
  eq(node201.getAttribute("type"), "button", "plan node type");
  eq(node201.getAttribute("aria-pressed"), "false", "plan node default not pressed");
  eq(node201.getAttribute("data-render-key"), "plan-node:example/app:201", "plan node render key");
  eq(node201.getAttribute("data-focus-key"), "plan:example/app:201", "plan node focus key");
  eq(node201.getAttribute("data-unit"), "example/app:201", "plan node data-unit");
  eq(node201.getAttribute("data-stage"), "in-progress", "plan node stage");
  eq(node201.getAttribute("data-tone"), "", "plan node normal tone");
  eq(node201.querySelector(".plan-node-ref").textContent, "#201", "plan node inside its task writes #N");
  eq(node201.getAttribute("title"), "example/app#201 Plan 201", "plan node tooltip carries the full issue and title");
  eq(node201.querySelector(".plan-node-head .muted").textContent, "unblocks 2", "plan node unblocks count");
  eq(node201.querySelector(".plan-node-title").textContent, "Plan 201", "plan node title");
  eq(node201.querySelector(".plan-node-meta").textContent, "In progress · engineer", "plan node status and session");
  const node204 = grid.querySelector('[data-key="plan:example/app:204"]');
  eq(node204.getAttribute("data-tone"), "warn", "plan warning node tone");
  check(!grid.querySelector('[data-key="plan:example/app:208"] .muted.nowrap'), "plan node without dependents omits unblocks");
  const node206 = grid.querySelector('[data-key="plan:example/app:206"]');
  eq(node206.querySelector(".plan-node-head .muted").textContent, "unblocks 1", "step node unblocks one");
  const node209 = grid.querySelector('[data-key="plan:example/app:209"]');
  eq(node209.getAttribute("data-stage"), "queued", "missing target node stays queued");

  grid.scrollLeft = 140;
  const savedScroll = grid.scrollLeft;
  check(savedScroll > 0, "plan grid is horizontally scrollable");
  const changedRaw = JSON.parse(JSON.stringify(raw));
  changedRaw.active.units[0].item.title = "Root Changed";
  const changedModel = modelMod.buildModel(changedRaw, "", {}, { now: NOW_MS });
  render(changedModel, { ...ctx, model: changedModel });
  const gridAfterRefresh = groupByKey("plan:task:example/app:2").querySelector(".plan-grid");
  eq(
    gridAfterRefresh.getAttribute("data-scroll-key"),
    "plan:example/app:201",
    "plan scroll key stable after refresh",
  );
  eq(gridAfterRefresh.scrollLeft, savedScroll, "plan grid scroll position preserved after refresh");

  const readyColumn = columnByKey("plan:task:example/app:2:ready");
  const readyWrapper = readyColumn.querySelector('[data-render-key="pager:plan:task:example/app:2:ready"]');
  check(Boolean(readyWrapper), "ready column pager wrapper keyed");
  eq(readyColumn.querySelectorAll(".plan-node").length, 10, "ready column initial ten nodes");
  const readyMore = readyWrapper.querySelector(".pager-more");
  check(Boolean(readyMore), "ready column pager button");
  eq(readyMore.getAttribute("data-focus-key"), "pager:plan:task:example/app:2:ready", "ready pager focus key");
  readyMore.click();
  eq(readyColumn.querySelectorAll(".plan-node").length, 30, "ready column shows thirty nodes after step twenty");
  eq(uiStore.get("pager:plan:task:example/app:2:ready", 0), 30, "ready pager state stored");
  check(!readyWrapper.querySelector(".pager-more"), "ready pager removed when all shown");
  eq(nodeKeys(readyColumn).slice(-1)[0], "plan:example/web:600", "ready column cross-project ordering");
  const crossNode = readyColumn.querySelector('[data-key="plan:example/web:600"]');
  eq(textOfNode(crossNode && crossNode.querySelector(".plan-node-ref")), "web#600", "a unit from another project keeps repo#N in the task");
  eq(textOfNode(crossNode && crossNode.querySelector(".plan-node-ref .ref-repo")), "web", "the repository part is the truncatable span");

  const toggle1 = toggleOf("plan:task:example/app:1");
  toggle1.click();
  eq(toggle1.getAttribute("aria-expanded"), "true", "click expands first task");
  eq(groupByKey("plan:task:example/app:1").querySelector(".disclosure-body").hidden, false, "first task body visible");
  eq(uiStore.get("plan:task:example/app:1", false), true, "explicit open state stored");
  eq(uiStore.get("plan:default", null), "plan:task:example/app:2", "default key fixed on first plan interaction");
  eq(groupByKey("plan:task:example/app:2").querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "other task stays explicitly independent");

  const liveToggle2 = toggleOf("plan:task:example/app:2");
  const liveGroup2 = groupByKey("plan:task:example/app:2");
  liveToggle2.click();
  eq(liveToggle2.getAttribute("aria-expanded"), "false", "click collapses task two");
  eq(liveGroup2.querySelector(".disclosure-body").hidden, true, "collapsed task body hidden");
  eq(uiStore.get("plan:task:example/app:2", true), false, "explicit false stored");

  const toggle3 = toggleOf("plan:task:example/app:3");
  dispatchKey(toggle3, "Enter");
  eq(toggle3.getAttribute("aria-expanded"), "true", "keyboard Enter expands task");
  eq(uiStore.get("plan:task:example/app:3", false), true, "keyboard open stored");
  dispatchKey(toggle3, " ");
  eq(toggle3.getAttribute("aria-expanded"), "false", "keyboard Space collapses task");
  eq(uiStore.get("plan:task:example/app:3", true), false, "keyboard close stored");

  render(currentModel, { ...ctx, model: currentModel });
  eq(
    groupByKey("plan:task:example/app:1").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "true",
    "open state survives refresh",
  );
  eq(
    groupByKey("plan:task:example/app:2").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "false",
    "closed state survives refresh",
  );
  eq(
    columnByKey("plan:task:example/app:2:ready"),
    null,
    "closed task does not build grid",
  );
  const reopenedToggle2 = toggleOf("plan:task:example/app:2");
  check(Boolean(reopenedToggle2) && reopenedToggle2.isConnected, "reopened toggle connected");
  reopenedToggle2.click();
  eq(reopenedToggle2.getAttribute("aria-expanded"), "true", "reopened task after refresh");
  const reopenedReady = columnByKey("plan:task:example/app:2:ready");
  check(Boolean(reopenedReady), "reopened task builds ready column");
  if (reopenedReady) {
    eq(
      reopenedReady.querySelectorAll(".plan-node").length,
      30,
      "step pager state survives task reopen",
    );
  }

  i18n.setLocale("zh");
  render(currentModel, { ...ctx, model: currentModel, locale: "zh" });
  eq(root.querySelector("#work .panel-head h2").textContent, "计划", "Chinese plan title");
  eq(
    root.querySelector("#work .plan-hint").textContent,
    "每一步要等前一步做完才能开始。选中一个单元，可以看它在等谁、谁在等它。步数只算还没满足的依赖。",
    "Chinese plan hint",
  );
  const zhGrid = groupByKey("plan:task:example/app:2").querySelector(".plan-grid");
  check(Boolean(zhGrid), "zh task grid exists");
  if (zhGrid) {
  eq(
    Array.from(zhGrid.querySelectorAll(".plan-column")).map((column) => column.querySelector(".plan-head h4").textContent.replace(/\d+$/, "").trim()),
    ["在途", "可以开工", "第 1 步", "第 2 步", "第 3 步"],
    "Chinese plan column titles",
  );
  eq(
    Array.from(zhGrid.querySelectorAll(".plan-column")).map((column) => column.querySelector(".plan-head .muted").textContent),
    ["进行中、评审中、待落地", "没有阻塞", "等在途的单元", "等第 1 步", "等第 2 步"],
    "Chinese plan notes",
  );
  }
  eq(
    groupByKey("plan:task:example/app:2").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "true",
    "open task survives language switch",
  );
  eq(
    groupByKey("plan:task:example/app:1").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "true",
    "other open task survives language switch",
  );
  eq(
    groupByKey("plan:task:example/app:3").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "false",
    "closed task survives language switch",
  );
  eq(uiStore.get("plan:default", null), "plan:task:example/app:2", "default key survives language switch");
  eq(
    columnByKey("plan:task:example/app:2:ready").querySelectorAll(".plan-node").length,
    30,
    "ready paging survives language switch",
  );
  i18n.setLocale("en");
  render(currentModel, { ...ctx, model: currentModel, locale: "en" });
  eq(
    groupByKey("plan:task:example/app:2").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "true",
    "open task survives language restore",
  );
  eq(
    columnByKey("plan:task:example/app:2:ready").querySelectorAll(".plan-node").length,
    30,
    "ready paging survives language restore",
  );

  const liveTaskMore = root.querySelector('[data-render-key="pager:plan:tasks"] .pager-more');
  check(Boolean(liveTaskMore), "task pager button exists after language restore");
  liveTaskMore.click();
  groups = Array.from(root.querySelectorAll(".plan-group"));
  eq(groups.length, 13, "task pager reveals remaining tasks and root group");
  eq(uiStore.get("pager:plan:tasks", 0), 13, "task pager state stored");
  check(!root.querySelector('[data-render-key="pager:plan:tasks"] .pager-more'), "task pager removed when all shown");
  eq(
    groups.slice(-3).map((group) => group.getAttribute("data-key")),
    ["plan:task:example/app:11", "plan:task:example/app:12", "plan:task:root"],
    "last task page order includes root",
  );
  eq(
    groupByKey("plan:task:example/app:11").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "false",
    "new page tasks default collapsed",
  );

  const emptyTaskGroup = groupByKey("plan:task:example/app:11");
  emptyTaskGroup.querySelector(".plan-toggle").click();
  eq(emptyTaskGroup.querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "empty task expands");
  eq(emptyTaskGroup.querySelector(".disclosure-body .empty").textContent, "No open unit.", "empty task body text");
  check(!emptyTaskGroup.querySelector(".plan-grid"), "empty task has no grid");

  const cycleGroup = groupByKey("plan:task:example/app:3");
  cycleGroup.querySelector(".plan-toggle").click();
  eq(cycleGroup.querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "cycle task expands");
  const cycleGrid = cycleGroup.querySelector(".plan-grid");
  eq(
    Array.from(cycleGrid.querySelectorAll(".plan-column")).map((column) => column.getAttribute("data-key")),
    ["plan:task:example/app:3:step1", "plan:task:example/app:3:step2"],
    "cycle task columns stop at model max rank",
  );
  eq(nodeKeys(cycleGrid.querySelector('[data-key="plan:task:example/app:3:step1"]')), ["plan:example/app:302", "plan:example/app:310"], "cycle step1 order");
  eq(nodeKeys(cycleGrid.querySelector('[data-key="plan:task:example/app:3:step2"]')), ["plan:example/app:301"], "cycle step2 order");
  const cycleSummary = cycleGroup.querySelector(".plan-task");
  eq(cycleSummary.querySelector(".plan-owner").textContent, "no owner", "task without owner label");
  eq(cycleSummary.querySelector(".plan-progress-text").textContent, "3 queued", "cycle task breakdown");
  eq(cycleSummary.querySelector(".task-landed").textContent, "0 / 3 landed", "cycle task landed text");
  eq(cycleSummary.querySelector(".plan-steps").textContent, "2 dependency steps to go", "cycle task steps left");

  const rootGroup = groupByKey("plan:task:root");
  check(Boolean(rootGroup), "root unit group exists");
  eq(rootGroup.querySelector(".plan-toggle").getAttribute("aria-expanded"), "false", "root group collapsed by default");
  const rootSummary = rootGroup.querySelector(".plan-task");
  eq(rootSummary.querySelector(".task-title").textContent, "Units without a task", "root summary title");
  eq(rootSummary.querySelector(".plan-open").textContent, "4 open", "root summary open count");
  eq(rootSummary.querySelector(".ref"), null, "root summary has no task reference");
  eq(rootSummary.querySelector(".plan-owner"), null, "root summary has no owner");
  eq(rootSummary.querySelector(".task-landed"), null, "root summary has no landed count");
  eq(rootSummary.querySelector(".plan-steps"), null, "root summary has no dependency steps");
  eq(rootSummary.querySelector(".progress"), null, "root summary has no progress bar");
  eq(rootSummary.querySelector(".plan-progress-text"), null, "root summary has no stage counts");
  eq(
    summaryRows(rootSummary),
    [{ row: "task-head", parts: ["task-title", "muted nowrap plan-open"] }],
    "root summary is one row: title and open count",
  );
  rootGroup.querySelector(".plan-toggle").click();
  eq(rootGroup.querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "root group expands");
  const rootGrid = rootGroup.querySelector(".plan-grid");
  eq(rootGrid.getAttribute("data-key"), "plan-grid:root", "root grid data-key");
  eq(rootGrid.getAttribute("data-render-key"), "plan-grid:root", "root grid render key");
  eq(rootGrid.getAttribute("data-scroll-key"), "plan:example/app:701", "root grid scroll key");
  const rootColumns = Array.from(rootGrid.querySelectorAll(".plan-column"));
  eq(
    rootColumns.map((column) => column.getAttribute("data-key")),
    ["plan:root:flight", "plan:root:ready", "plan:root:step1"],
    "root column keys",
  );
  eq(nodeKeys(rootColumns[0]), ["plan:example/web:702", "plan:example/app:701"], "root flight sorting by dependents then project");
  eq(
    Array.from(rootColumns[0].querySelectorAll(".plan-node-ref")).map((node) => [node.textContent, textOfNode(node.querySelector(".ref-repo"))]),
    [["web#702", "web"], ["app#701", "app"]],
    "root group nodes across projects write repo#N with a truncatable repository",
  );
  eq(nodeKeys(rootColumns[1]), ["plan:example/app:704"], "root ready column");
  eq(nodeKeys(rootColumns[2]), ["plan:example/app:703"], "root step column");

  render(currentModel, { ...ctx, model: currentModel });
  eq(root.querySelectorAll(".plan-group").length, 13, "task paging survives refresh");
  eq(uiStore.get("pager:plan:tasks", 0), 13, "task pager state survives refresh");
  eq(
    groupByKey("plan:task:example/app:3").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "true",
    "expanded cycle task survives refresh",
  );
  eq(
    groupByKey("plan:task:example/app:11").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "true",
    "expanded empty task survives refresh",
  );
  eq(
    groupByKey("plan:task:root").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "true",
    "expanded root survives refresh",
  );
  eq(
    columnByKey("plan:task:example/app:2:ready").querySelectorAll(".plan-node").length,
    30,
    "step paging survives refresh",
  );

  const newTaskRaw = JSON.parse(JSON.stringify(changedRaw));
  const newTaskUnit = mkPlanUnit(app, 1301, "In progress", { title: "Plan 1301" });
  newTaskRaw.active.tasks.unshift(mkTask(app, 13, "Task New", "engineer", [newTaskUnit]));
  const newTaskModel = modelMod.buildModel(newTaskRaw, "", {}, { now: NOW_MS });
  render(newTaskModel, { ...ctx, model: newTaskModel });
  const newGroup = groupByKey("plan:task:example/app:13");
  check(Boolean(newGroup), "new task appears after refresh");
  eq(newGroup.querySelector(".plan-toggle").getAttribute("aria-expanded"), "false", "new task defaults collapsed after default fixed");
  check(!uiStore.has("plan:task:example/app:13"), "new task has no explicit open state");
  eq(uiStore.get("plan:default", null), "plan:task:example/app:2", "default key remains fixed");
  eq(
    groupByKey("plan:task:example/app:2").querySelector(".plan-toggle").getAttribute("aria-expanded"),
    "true",
    "previous default task state remains",
  );
  const newTaskMore = Array.from(root.querySelector('[data-render-key="pager:plan:tasks"]').children)
    .find((node) => node.classList.contains("pager-more"));
  check(Boolean(newTaskMore), "new task keeps pager for remaining section");
  newTaskMore.click();
  eq(root.querySelectorAll(".plan-group").length, 14, "new task pager reveals root group");
  check(Boolean(groupByKey("plan:task:root")), "root group present after new task paging");

  const focusKeys = Array.from(root.querySelectorAll("[data-focus-key]"))
    .map((node) => node.getAttribute("data-focus-key"));
  check(focusKeys.length > 20, "plan renders many focus keys");
  check(focusKeys.every((key) => typeof key === "string" && key !== ""), "plan focus keys non-empty");
  eq(new Set(focusKeys).size, focusKeys.length, "plan focus keys unique");
  for (const expectedKey of [
    "plan:task:example/app:1",
    "plan:task:example/app:2",
    "plan:task:example/app:3",
    "plan:task:root",
    "plan:example/app:201",
    "plan:example/web:702",
    "plan:task:example/app:11",
  ]) {
    check(focusKeys.includes(expectedKey), "plan focus key present: " + expectedKey);
  }

  const emptyRaw = {
    now: NOW_ISO, projects: [app], waiting: [], anomalies: [], stats: [],
    finished: [], decisions: [], sessions: [], active: { tasks: [], units: [] },
  };
  const emptyModel = modelMod.buildModel(emptyRaw, "", {}, { now: NOW_MS });
  const emptyUi = patch.createUiStore();
  const emptyNode = work.workView.blocks(emptyModel, { ...ctx, layout: "plan", ui: emptyUi, model: emptyModel })[0].build();
  eq(emptyNode.querySelector(".panel-head h2").textContent, "Plan", "empty plan title");
  check(Boolean(emptyNode.querySelector(".plan-hint")), "empty plan still shows hint");
  eq(emptyNode.querySelector(".plan > .empty").textContent, "No open task.", "no open task empty state");
  eq(emptyNode.querySelectorAll(".plan-group").length, 0, "no groups when no tasks or root units");
  check(!emptyUi.has("plan:default"), "empty plan build does not write default");

  const queuedRaw = JSON.parse(JSON.stringify(emptyRaw));
  queuedRaw.active.tasks = [
    mkTask(app, 21, "Queued One", "a", [mkPlanUnit(app, 2101, "Dispatched")]),
    mkTask(app, 22, "Queued Two", "b", [mkPlanUnit(app, 2201, "Dispatched")]),
  ];
  const queuedModel = modelMod.buildModel(queuedRaw, "", {}, { now: NOW_MS });
  const queuedNode = work.workView.blocks(queuedModel, { ...ctx, layout: "plan", ui: patch.createUiStore(), model: queuedModel })[0].build();
  const queuedToggles = Array.from(queuedNode.querySelectorAll(".plan-toggle"));
  eq(queuedToggles.map((node) => node.getAttribute("aria-expanded")), ["true", "false"], "fallback default opens first task when none moving");
  check(!queuedNode.querySelector('[data-key="plan:task:root"]'), "root group omitted without root units");

  const rootOnlyRaw = JSON.parse(JSON.stringify(emptyRaw));
  rootOnlyRaw.active.units = [mkPlanUnit(app, 2301, "Dispatched")];
  const rootOnlyModel = modelMod.buildModel(rootOnlyRaw, "", {}, { now: NOW_MS });
  const rootOnlyNode = work.workView.blocks(rootOnlyModel, { ...ctx, layout: "plan", ui: patch.createUiStore(), model: rootOnlyModel })[0].build();
  eq(rootOnlyNode.querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "fallback default opens root group when only root units");
  eq(rootOnlyNode.querySelector(".plan-group").getAttribute("data-key"), "plan:task:root", "root-only group key");

  const lazyUnits = [];
  for (let id = 3000; id < 3035; id += 1) {
    lazyUnits.push(mkPlanUnit(app, id, "Dispatched"));
  }
  const lazyRaw = JSON.parse(JSON.stringify(emptyRaw));
  lazyRaw.active.tasks = [
    mkTask(app, 31, "Task Lazy", "architect", lazyUnits),
    mkTask(app, 32, "Task Moving", "engineer", [mkPlanUnit(app, 3100, "In progress")]),
  ];
  const lazyModel = modelMod.buildModel(lazyRaw, "", {}, { now: NOW_MS });
  const lazyUi = patch.createUiStore();
  const lazyRoot = document.createElement("div");
  lazyRoot.style.width = "420px";
  document.body.appendChild(lazyRoot);
  const lazyRenderer = patch.createRenderer({ root: lazyRoot, document: document, window: window });
  const lazyCtx = { ...ctx, model: lazyModel, layout: "plan", ui: lazyUi };
  const lazyRender = (nextModel) => {
    const result = lazyRenderer.render(workView, nextModel, { ...lazyCtx, model: nextModel });
    check(result.ok, "lazy plan render ok");
  };
  lazyRender(lazyModel);
  const lazyGroup = lazyRoot.querySelector('.plan-group[data-key="plan:task:example/app:31"]');
  eq(lazyGroup.querySelector(".plan-toggle").getAttribute("aria-expanded"), "false", "lazy task starts collapsed");
  lazyGroup.querySelector(".plan-toggle").click();
  eq(lazyGroup.querySelectorAll(".plan-node").length, 10, "lazy open builds first ten nodes");
  lazyRender(lazyModel);
  const lazyLiveGroup = lazyRoot.querySelector('.plan-group[data-key="plan:task:example/app:31"]');
  eq(lazyLiveGroup.querySelectorAll(".plan-node").length, 10, "lazy grid survives refresh");
  const lazyMore = Array.from(lazyLiveGroup.querySelector('.plan-column[data-key="plan:task:example/app:31:ready"] [data-render-key="pager:plan:task:example/app:31:ready"]').children)
    .find((node) => node.classList.contains("pager-more"));
  check(Boolean(lazyMore), "lazy pager button exists after refresh");
  lazyMore.click();
  eq(lazyLiveGroup.querySelectorAll(".plan-node").length, 30, "lazy pager adds twenty nodes once");
  eq(lazyUi.get("pager:plan:task:example/app:31:ready", 0), 30, "lazy pager stores shown once");
  const lazyMore2 = Array.from(lazyLiveGroup.querySelector('.plan-column[data-key="plan:task:example/app:31:ready"] [data-render-key="pager:plan:task:example/app:31:ready"]').children)
    .find((node) => node.classList.contains("pager-more"));
  check(Boolean(lazyMore2), "lazy pager still has second page");
  lazyMore2.click();
  eq(lazyLiveGroup.querySelectorAll(".plan-node").length, 35, "lazy pager adds final page once");
  eq(lazyUi.get("pager:plan:task:example/app:31:ready", 0), 35, "lazy pager final state");
`)
	})

	t.Run("plan layout address history and requests", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const app = "example/app";
  const taskItem = mkItem(1, "task", "In progress", app, "Plan task");
  const taskUnit = mkUnit(app, 2, "In progress");
  const raw = {
    now: NOW_ISO,
    projects: [app],
    waiting: [],
    anomalies: [],
    stats: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: {
      tasks: [{
        project: app,
        item: taskItem,
        owner: "architect",
        waits: [],
        units: [taskUnit],
        all_units: [taskUnit],
        total_units: 1,
        landed_units: 0,
      }],
      units: [],
    },
  };
  const jsonResponse = (status, body) => ({
    status: status,
    ok: status >= 200 && status < 300,
    json: async () => body,
    text: async () => JSON.stringify(body),
  });
  const calls = [];
  const fetchImpl = (input, init) => {
    const url = String(input);
    calls.push({ url: url, method: init && init.method, cache: init && init.cache });
    if (url === "/api/v1/dashboard" || url.startsWith("/api/v1/dashboard?")) {
      return Promise.resolve(jsonResponse(200, raw));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return Promise.resolve(jsonResponse(200, { schema: "devflow.observe.fleet/v1", targets: [] }));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      return Promise.resolve(jsonResponse(200, {
        schema: "devflow.observe.report/v1",
        from: NOW_ISO,
        to: NOW_ISO,
        targets: [],
        total: {},
        errors: [],
      }));
    }
    return Promise.resolve(jsonResponse(404, { type: "urn:devflow:not-found" }));
  };
  const dashCalls = () => calls.filter((call) => call.url === "/api/v1/dashboard" || call.url.startsWith("/api/v1/dashboard?"));
  const historyCalls = [];
  const location = { search: "?view=work&layout=plan", pathname: "/redesign/", href: "http://local/redesign/?view=work&layout=plan" };
  const historyObj = {
    pushState(_state, _title, url) {
      historyCalls.push(String(url));
      const resolved = new URL(String(url), "http://local/redesign/");
      location.pathname = resolved.pathname;
      location.search = resolved.search;
      location.href = resolved.href;
    },
  };
  const timers = {
    setInterval(fn, ms) { return window.setInterval(fn, ms); },
    clearInterval(id) { window.clearInterval(id); },
    setTimeout(fn, ms) { return window.setTimeout(fn, ms); },
    clearTimeout(id) { window.clearTimeout(id); },
  };
  const storage = { getItem() { return null; }, setItem() {} };
  const controller = kernel.createController({
    doc: document,
    win: window,
    fetchImpl: fetchImpl,
    now: () => NOW_MS,
    timers: timers,
    storage: storage,
    history: historyObj,
    location: location,
  });
  controller.start();
  await flush();
  const title = () => {
    const node = document.querySelector("#content #work .panel-head h2");
    return node ? node.textContent : "";
  };
  const pressed = () => Array.from(document.querySelectorAll("#content #work .work-layout button"))
    .map((button) => button.getAttribute("aria-pressed"));
  eq(dashCalls().length, 1, "initial plan dashboard request count");
  eq(title(), "Plan", "initial plan layout from address");
  eq(pressed(), ["false", "true"], "initial plan layout pressed");
  check(Boolean(document.querySelector("#content #work .plan-group")), "initial plan group rendered");
  check(Boolean(document.querySelector("#content #work .plan-hint")), "initial plan hint rendered");
  check(!document.querySelector("#content #work .board"), "initial plan has no board");
  const planGroup = document.querySelector("#content #work .plan-group");
  eq(planGroup.querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "initial plan default group open");
  planGroup.querySelector(".plan-toggle").click();
  eq(planGroup.querySelector(".plan-toggle").getAttribute("aria-expanded"), "false", "plan group closes without request");
  eq(dashCalls().length, 1, "plan group toggle adds no dashboard request");

  document.querySelector('[data-focus-key="work-mode:board"]').click();
  await flush();
  eq(historyCalls.length, 1, "board switch pushes one history entry");
  check(historyCalls[0].includes("view=work"), "board URL keeps view=work: " + historyCalls[0]);
  check(!historyCalls[0].includes("layout="), "board URL drops layout=plan: " + historyCalls[0]);
  eq(title(), "Board", "board title after switch");
  eq(pressed(), ["true", "false"], "board pressed after switch");
  check(Boolean(document.querySelector("#content #work .board")), "board rendered after switch");
  eq(dashCalls().length, 1, "board switch adds no dashboard request");

  document.querySelector('[data-focus-key="work-mode:plan"]').click();
  await flush();
  eq(historyCalls.length, 2, "plan switch pushes one history entry");
  check(historyCalls[1].includes("view=work"), "plan URL keeps view=work: " + historyCalls[1]);
  check(historyCalls[1].includes("layout=plan"), "plan URL writes layout=plan: " + historyCalls[1]);
  eq(title(), "Plan", "plan title after switch");
  eq(pressed(), ["false", "true"], "plan pressed after switch");
  check(!document.querySelector("#content #work .board"), "plan switch removes board");
  eq(
    document.querySelector("#content #work .plan-group .plan-toggle").getAttribute("aria-expanded"),
    "false",
    "plan group state survives board round trip",
  );
  eq(dashCalls().length, 1, "plan switch adds no dashboard request");

  location.search = "?view=work";
  location.href = "http://local/redesign/?view=work";
  window.dispatchEvent(new Event("popstate"));
  await flush();
  eq(title(), "Board", "popstate restores board layout");
  check(Boolean(document.querySelector("#content #work .board")), "popstate board renders board");
  eq(dashCalls().length, 1, "popstate to board adds no dashboard request");

  location.search = "?view=work&layout=plan";
  location.href = "http://local/redesign/?view=work&layout=plan";
  window.dispatchEvent(new Event("popstate"));
  await flush();
  eq(title(), "Plan", "popstate restores plan layout");
  check(Boolean(document.querySelector("#content #work .plan-group")), "popstate plan renders plan");
  eq(dashCalls().length, 1, "popstate to plan adds no dashboard request");

  location.search = "?view=work&layout=unexpected";
  location.href = "http://local/redesign/?view=work&layout=unexpected";
  window.dispatchEvent(new Event("popstate"));
  await flush();
  eq(title(), "Board", "unknown layout falls back to board");
  eq(dashCalls().length, 1, "unknown layout adds no dashboard request");
  controller.stop();
`)
	})
	t.Run("plan selection highlighting and details", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const app = "example/app";
  const web = "example/web";
  const mkSelUnit = (project, id, status, extra) => {
    const x = extra || {};
    const unit = mkPlanUnitForSelection(project, id, status, x);
    return unit;
  };
  const mkPlanUnitForSelection = (project, id, status, extra) => {
    const x = extra || {};
    const unit = mkUnit(project, id, status, {
      status_at: x.status_at || iso(NOW_MS - 7200000),
      usual_seconds: x.usual_seconds,
    });
    unit.item.title = x.title || ("Unit " + id);
    unit.session = x.session === undefined ? "engineer" : x.session;
    unit.session_role = x.role || "assignee";
    if (x.blocked) unit.blocked = x.blocked;
    unit.waits = x.waits || [];
    return unit;
  };
  const mkSelTask = (project, id, title, owner, units, extra) => {
    const x = extra || {};
    const all = x.all_units === undefined ? units : x.all_units;
    return {
      project: project,
      item: mkItem(id, "task", "In progress", project, title),
      owner: owner,
      waits: x.waits || [],
      units: units,
      all_units: all,
      total_units: all.length,
      landed_units: 0,
    };
  };
  const waitAnswer = {
    kind: "answer",
    waited_session: "architect",
    reason: "Need answer",
    started_at: iso(NOW_MS - 300000),
    work_item: null,
  };
  const s100 = mkSelUnit(app, 100, "In progress", {
    title: "Selected Unit",
    session: "engineer",
    usual_seconds: 100,
    status_at: iso(NOW_MS - 200000),
    blocked: [
      mkDep(app, 101),
      mkDep(web, 201),
      mkDep(app, 106),
      mkPending("Need decision"),
    ],
    waits: [waitAnswer],
  });
  const b101 = mkSelUnit(app, 101, "In progress", {
    title: "Blocker One",
    blocked: [mkDep(app, 102), mkDep(web, 202)],
  });
  const i102 = mkSelUnit(app, 102, "In progress", {
    title: "Indirect One",
    blocked: [mkDep(app, 101)],
  });
  const o106 = mkSelUnit(app, 106, "In progress", {
    title: "Overlap Unit",
    blocked: [mkDep(app, 100)],
  });
  const i103 = mkSelUnit(app, 103, "In progress", { title: "Indirect Three" });
  const n104 = mkSelUnit(app, 104, "In progress", { title: "Other One" });
  const n105 = mkSelUnit(app, 105, "Submitted", { title: "Other Two" });
  const d110 = mkSelUnit(app, 110, "Created", {
    title: "Dependent One",
    blocked: [mkDep(app, 100)],
  });
  const d111 = mkSelUnit(app, 111, "Created", {
    title: "Dependent Three",
    blocked: [mkDep(app, 110)],
  });
  const v170 = mkSelUnit(app, 170, "Created", {
    title: "V One",
    blocked: [mkDep(app, 104)],
  });
  const v171 = mkSelUnit(app, 171, "Created", {
    title: "V Two",
    blocked: [mkDep(app, 170)],
  });
  const v172 = mkSelUnit(app, 172, "Created", {
    title: "V Three",
    blocked: [mkDep(app, 170)],
  });
  const u140 = mkSelUnit(app, 140, "Created", {
    title: "U One",
    blocked: [mkDep(app, 104)],
  });
  const u141 = mkSelUnit(app, 141, "Created", {
    title: "U Two",
    blocked: [mkDep(app, 140)],
  });
  const u142 = mkSelUnit(app, 142, "Created", {
    title: "U Three",
    blocked: [mkDep(app, 104)],
  });
  const c160 = mkSelUnit(app, 160, "Created", {
    title: "Cycle One",
    blocked: [mkDep(app, 161)],
  });
  const c161 = mkSelUnit(app, 161, "Created", {
    title: "Cycle Two",
    blocked: [mkDep(app, 160)],
  });
  const r150 = mkSelUnit(app, 150, "Dispatched", { title: "Ready One" });
  const r151 = mkSelUnit(app, 151, "Dispatched", { title: "Ready Two" });
  const taskAUnits = [
    s100, b101, i102, o106, i103, n104, n105,
    d110, d111, v170, v171, v172, u140, u141, u142,
    c160, c161, r150, r151,
  ];
  const b201 = mkSelUnit(web, 201, "In progress", {
    title: "Blocker Two",
    blocked: [mkDep(web, 202), mkDep(app, 103)],
  });
  const i202 = mkSelUnit(web, 202, "In progress", { title: "Indirect Two" });
  const nw290 = mkSelUnit(web, 290, "In progress", { title: "Web Other" });
  const d210 = mkSelUnit(web, 210, "Created", {
    title: "Dependent Two",
    blocked: [mkDep(app, 100)],
  });
  const d211 = mkSelUnit(web, 211, "Created", {
    title: "Dependent Four",
    blocked: [mkDep(web, 210), mkDep(app, 111)],
  });
  const taskBUnits = [b201, i202, nw290, d210, d211];
  let raw = {
    now: NOW_ISO,
    projects: [app, web],
    waiting: [],
    anomalies: [],
    stats: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: {
      tasks: [
        mkSelTask(app, 10, "Task Alpha", "architect", taskAUnits),
        mkSelTask(web, 20, "Task Beta", "engineer", taskBUnits),
      ],
      units: [],
    },
  };
  let currentModel = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const uiStore = patch.createUiStore();
  const root = document.createElement("div");
  root.style.width = "420px";
  document.body.appendChild(root);
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  let currentCtx = null;
  const workView = work.workView;
  const page = kernelUi(uiStore, () => renderer.render(workView, currentModel, currentCtx));
  const render = (nextModel, nextCtx) => {
    currentModel = nextModel;
    currentCtx = nextCtx;
    const result = page.render();
    check(result.ok, "selection render ok: " + (result.error ? result.error.message : ""));
    return result;
  };
  const makeCtx = (model, extra) => {
    const opts = extra || {};
    return {
      model: model,
      view: "work",
      project: "",
      layout: opts.layout || "plan",
      ui: page.ui,
      locale: opts.locale || "en",
      lastSeen: 0,
      navigate() {},
      rerender() {
        page.render();
      },
      refreshNow() { return Promise.resolve(false); },
      ensureTrainDetail() { return Promise.resolve(null); },
    };
  };
  const groupByKey = (key) => root.querySelector('.plan-group[data-key="' + key + '"]');
  const toggleOf = (key) => {
    const group = groupByKey(key);
    return group ? group.querySelector(".plan-toggle") : null;
  };
  const columnByKey = (key) => root.querySelector('.plan-column[data-key="' + key + '"]');
  const nodeKeys = (column) => Array.from(column.querySelectorAll(".plan-node"))
    .map((node) => node.getAttribute("data-key"));
  const columnOrder = (key) => {
    const column = columnByKey(key);
    return column ? nodeKeys(column) : null;
  };
  const nodeByKey = (key) => root.querySelector('.plan-node[data-key="' + key + '"]');
  const relationOf = (key) => {
    const node = nodeByKey(key);
    return node ? node.getAttribute("data-relation") : null;
  };
  const pressedOf = (key) => {
    const node = nodeByKey(key);
    return node ? node.getAttribute("aria-pressed") : null;
  };
  const dispatchKey = (node, key) => {
    node.dispatchEvent(new KeyboardEvent("keydown", { key: key, bubbles: true, cancelable: true }));
  };
  const detailRows = () => Array.from(root.querySelectorAll(".plan-selected .detail-row"));
  const rowByLabel = (label) => detailRows().find(
    (row) => row.querySelector("dt") && row.querySelector("dt").textContent === label,
  );

  render(currentModel, makeCtx(currentModel));
  const groupA = "plan:task:example/app:10";
  const groupB = "plan:task:example/web:20";
  eq(toggleOf(groupA).getAttribute("aria-expanded"), "true", "task A open by default");
  eq(toggleOf(groupB).getAttribute("aria-expanded"), "false", "task B closed by default");
  toggleOf(groupB).click();
  eq(toggleOf(groupB).getAttribute("aria-expanded"), "true", "task B expanded for cross-task checks");
  eq(root.querySelector(".plan").getAttribute("data-selecting"), "false", "not selecting initially");
  eq(root.querySelector(".plan-selected"), null, "no selected detail initially");
  const initialOrders = {
    aFlight: columnOrder("plan:task:example/app:10:flight"),
    aReady: columnOrder("plan:task:example/app:10:ready"),
    aStep1: columnOrder("plan:task:example/app:10:step1"),
    aStep2: columnOrder("plan:task:example/app:10:step2"),
    bFlight: columnOrder("plan:task:example/web:20:flight"),
    bStep1: columnOrder("plan:task:example/web:20:step1"),
    bStep3: columnOrder("plan:task:example/web:20:step3"),
  };
  eq(
    initialOrders.aFlight,
    [
      "plan:example/app:100",
      "plan:example/app:104",
      "plan:example/app:101",
      "plan:example/app:102",
      "plan:example/app:103",
      "plan:example/app:106",
      "plan:example/app:105",
    ],
    "initial flight order",
  );
  eq(
    initialOrders.aStep1,
    [
      "plan:example/app:170",
      "plan:example/app:110",
      "plan:example/app:140",
      "plan:example/app:161",
      "plan:example/app:142",
    ],
    "initial step 1 order",
  );
  eq(
    initialOrders.aStep2,
    [
      "plan:example/app:111",
      "plan:example/app:160",
      "plan:example/app:141",
      "plan:example/app:171",
      "plan:example/app:172",
    ],
    "initial step 2 order",
  );
  eq(initialOrders.aReady, ["plan:example/app:150", "plan:example/app:151"], "initial ready order");
  eq(
    initialOrders.bFlight,
    ["plan:example/web:202", "plan:example/web:201", "plan:example/web:290"],
    "initial task B flight order",
  );
  eq(initialOrders.bStep1, ["plan:example/web:210"], "initial task B step 1");
  eq(initialOrders.bStep3, ["plan:example/web:211"], "initial task B step 3");
  for (const key of Object.values(initialOrders).flat()) {
    eq(pressedOf(key), "false", "initial aria-pressed false: " + key);
    eq(relationOf(key), "", "initial relation empty: " + key);
  }

  let fetchCalls = 0;
  const originalFetch = window.fetch;
  window.fetch = (...args) => {
    fetchCalls += 1;
    return originalFetch ? originalFetch(...args) : Promise.reject(new Error("unexpected fetch"));
  };
  let storageWrites = 0;
  const originalSetItem = Storage.prototype.setItem;
  Storage.prototype.setItem = function (...args) {
    storageWrites += 1;
    return originalSetItem.apply(this, args);
  };
  const hrefBefore = location.href;
  nodeByKey("plan:example/app:100").click();
  eq(uiStore.get("plan:selected", ""), "example/app:100", "selection stored in ui");
  eq(fetchCalls, 0, "selection makes no fetch request");
  eq(storageWrites, 0, "selection writes no local storage");
  eq(location.href, hrefBefore, "selection does not change address");
  Storage.prototype.setItem = originalSetItem;
  window.fetch = originalFetch;

  eq(root.querySelector(".plan").getAttribute("data-selecting"), "true", "plan selecting marker");
  eq(pressedOf("plan:example/app:100"), "true", "selected node aria-pressed");
  eq(relationOf("plan:example/app:100"), "selected", "selected node relation");
  eq(pressedOf("plan:example/app:101"), "false", "blocker not pressed");
  for (const key of [
    "plan:example/app:101",
    "plan:example/app:102",
    "plan:example/web:201",
    "plan:example/web:202",
    "plan:example/app:103",
  ]) {
    eq(relationOf(key), "blocker", "direct and indirect blocker: " + key);
  }
  for (const key of [
    "plan:example/app:110",
    "plan:example/app:111",
    "plan:example/web:210",
    "plan:example/web:211",
  ]) {
    eq(relationOf(key), "dependent", "direct and indirect dependent: " + key);
  }
  eq(relationOf("plan:example/app:106"), "blocker", "blocker wins over dependent in overlap cycle");
  for (const key of [
    "plan:example/app:104",
    "plan:example/app:105",
    "plan:example/app:150",
    "plan:example/app:151",
    "plan:example/app:140",
    "plan:example/app:141",
    "plan:example/app:142",
    "plan:example/app:160",
    "plan:example/app:161",
    "plan:example/app:170",
    "plan:example/app:171",
    "plan:example/app:172",
    "plan:example/web:290",
  ]) {
    eq(relationOf(key), "", "unrelated node relation empty: " + key);
    eq(pressedOf(key), "false", "unrelated node not pressed: " + key);
  }
  eq(
    columnOrder("plan:task:example/app:10:flight"),
    [
      "plan:example/app:100",
      "plan:example/app:101",
      "plan:example/app:102",
      "plan:example/app:103",
      "plan:example/app:106",
      "plan:example/app:104",
      "plan:example/app:105",
    ],
    "flight related nodes sorted first and non-related order kept",
  );
  eq(
    columnOrder("plan:task:example/app:10:step1"),
    [
      "plan:example/app:110",
      "plan:example/app:170",
      "plan:example/app:140",
      "plan:example/app:161",
      "plan:example/app:142",
    ],
    "step 1 related node moves first and non-related order kept",
  );
  eq(
    columnOrder("plan:task:example/app:10:step2"),
    [
      "plan:example/app:111",
      "plan:example/app:160",
      "plan:example/app:141",
      "plan:example/app:171",
      "plan:example/app:172",
    ],
    "step 2 related node first and non-related order kept",
  );
  eq(
    columnOrder("plan:task:example/app:10:ready"),
    initialOrders.aReady,
    "ready column order unchanged",
  );
  eq(
    columnOrder("plan:task:example/web:20:flight"),
    ["plan:example/web:202", "plan:example/web:201", "plan:example/web:290"],
    "task B flight keeps relation order",
  );
  eq(relationOf("plan:example/web:202"), "blocker", "task B flight I2 blocker");
  eq(relationOf("plan:example/web:201"), "blocker", "task B flight B2 blocker");
  eq(relationOf("plan:example/web:290"), "", "task B flight unrelated");
  eq(relationOf("plan:example/web:210"), "dependent", "task B step 1 dependent");
  eq(relationOf("plan:example/web:211"), "dependent", "task B step 3 dependent");
  const nonRelated = nodeByKey("plan:example/app:104");
  const related = nodeByKey("plan:example/app:101");
  eq(window.getComputedStyle(nonRelated).opacity, "1", "unrelated node is subdued without opacity");
  check(parseFloat(window.getComputedStyle(related).opacity) === 1, "related node stays opaque");
  check(
    window.getComputedStyle(nonRelated).backgroundColor !== window.getComputedStyle(related).backgroundColor,
    "unrelated node sits on a different background from the related one",
  );
  check(
    window.getComputedStyle(nonRelated.querySelector(".plan-node-title")).color !==
      window.getComputedStyle(related.querySelector(".plan-node-title")).color,
    "unrelated title is lighter than the related one",
  );
  const relatedMuted = related.querySelector(".plan-node-meta");
  const unrelatedMuted = nonRelated.querySelector(".plan-node-meta");
  eq(
    window.getComputedStyle(unrelatedMuted).color,
    window.getComputedStyle(relatedMuted).color,
    "subduing does not darken the secondary text of unrelated nodes",
  );

  const selected = root.querySelector(".plan-selected");
  check(Boolean(selected), "selected detail rendered");
  eq(selected.getAttribute("data-key"), "plan-selected:task:example/app:10", "selected detail data-key");
  eq(
    selected.getAttribute("data-render-key"),
    "plan-selected:task:example/app:10",
    "selected detail render key",
  );
  check(selected.parentNode.classList.contains("disclosure-body"), "selected detail sits under its group body");
  eq(
    Array.from(groupByKey(groupA).querySelector(".disclosure-body").children).map((n) => n.className),
    ["plan-grid", "plan-selected"],
    "selected detail follows group step columns",
  );
  const selectedRef = selected.querySelector(".plan-selected-head a.ref");
  check(Boolean(selectedRef), "selected detail reference link");
  eq(selectedRef.textContent, "app#100", "selected detail reference label");
  eq(selectedRef.getAttribute("href"), "https://github.com/example/app/issues/100", "selected detail href");
  eq(selectedRef.getAttribute("title"), "example/app#100 Selected Unit", "selected detail ref title");
  eq(selectedRef.getAttribute("aria-label"), "example/app#100 Selected Unit", "selected detail ref aria label");
  eq(selectedRef.getAttribute("data-focus-key"), "plan-selected-link:example/app:100", "selected detail ref focus key");
  eq(selected.querySelector(".plan-selected-title").textContent, "Selected Unit", "selected detail title");
  eq(selected.querySelector(".pill").textContent, "In progress", "selected detail status pill");
  eq(
    Array.from(selected.querySelectorAll(".legend-key")).map((node) => node.textContent),
    ["must finish first", "waits for this"],
    "selected detail legend text",
  );
  eq(
    Array.from(selected.querySelectorAll(".legend-key")).map((node) => node.getAttribute("data-relation")),
    ["blocker", "dependent"],
    "selected detail legend relations",
  );
  const clearButton = selected.querySelector(".plan-clear");
  check(Boolean(clearButton), "clear selection button exists");
  eq(clearButton.tagName, "BUTTON", "clear selection is button");
  eq(clearButton.textContent, "Clear selection", "clear selection label");
  eq(clearButton.getAttribute("data-focus-key"), "plan-clear", "clear selection focus key");

  const taskRow = rowByLabel("Task");
  check(Boolean(taskRow), "selected detail task row");
  const taskLink = taskRow.querySelector("a.ref");
  eq(taskLink.textContent, "app#10", "selected detail task link label");
  eq(taskLink.getAttribute("data-focus-key"), "unit-task:example/app:100", "selected detail task focus key");
  check(taskRow.textContent.includes("Task Alpha"), "selected detail task title");
  const projectRow = rowByLabel("Project");
  check(Boolean(projectRow), "selected detail project row");
  eq(projectRow.querySelector("dd").textContent, "example/app", "selected detail project");
  const sessionRow = rowByLabel("Assignee");
  check(Boolean(sessionRow), "selected detail assignee row");
  eq(sessionRow.querySelector("dd").textContent, "engineer", "selected detail session");
  check(Boolean(rowByLabel("In this status since")), "selected detail status time row");
  const usualRow = rowByLabel("Usual duration");
  check(Boolean(usualRow), "selected detail usual row");
  eq(usualRow.querySelector("dd").textContent, "1m (median of 8 records)", "selected detail usual text");
  const blockedRow = rowByLabel("Blocked by");
  check(Boolean(blockedRow), "selected detail blocked by row");
  eq(blockedRow.querySelectorAll("li").length, 3, "selected detail blocked rows");
  eq(
    Array.from(blockedRow.querySelectorAll("a.ref")).map((node) => node.textContent),
    ["app#101", "web#201", "app#106"],
    "selected detail blocker links",
  );
  eq(
    Array.from(blockedRow.querySelectorAll("a.ref")).map((node) => node.getAttribute("data-focus-key")),
    [
      "unit-blocked:example/app:100:0",
      "unit-blocked:example/app:100:1",
      "unit-blocked:example/app:100:2",
    ],
    "selected detail blocker focus keys",
  );
  const pendingRows = detailRows().filter(
    (row) => row.querySelector("dt") && row.querySelector("dt").textContent === "Waiting for a decision",
  );
  eq(pendingRows.length, 1, "selected detail pending decision row");
  eq(pendingRows[0].querySelector("dd").textContent, "Need decision", "selected detail pending text");
  const waitsRow = rowByLabel("Open waits");
  check(Boolean(waitsRow), "selected detail open waits row");
  eq(waitsRow.querySelectorAll(".wait-line").length, 1, "selected detail wait line count");
  check(waitsRow.textContent.includes("Waiting for an answer from architect: Need answer"), "selected detail wait phrase");
  check(waitsRow.textContent.includes("5m"), "selected detail wait elapsed");
  const unblocksRow = rowByLabel("Unblocks");
  check(Boolean(unblocksRow), "selected detail unblocks row");
  eq(unblocksRow.querySelectorAll("a.ref").length, 3, "selected detail unblocks links");
  eq(
    Array.from(unblocksRow.querySelectorAll("a.ref")).map((node) => node.textContent),
    ["app#106", "app#110", "web#210"],
    "selected detail unblocks labels",
  );
  eq(
    Array.from(unblocksRow.querySelectorAll("a.ref")).map((node) => node.getAttribute("data-focus-key")),
    [
      "unit-unblocks:example/app:100:0",
      "unit-unblocks:example/app:100:1",
      "unit-unblocks:example/app:100:2",
    ],
    "selected detail unblocks focus keys",
  );
  const allFocusKeys = Array.from(root.querySelectorAll("[data-focus-key]"))
    .map((node) => node.getAttribute("data-focus-key"));
  check(allFocusKeys.length > 30, "many focus keys with selected detail");
  eq(new Set(allFocusKeys).size, allFocusKeys.length, "selected detail and plan focus keys unique");
  for (const key of ["plan-clear", "plan-selected-link:example/app:100"]) {
    check(allFocusKeys.includes(key), "focus key present: " + key);
  }

  nodeByKey("plan:example/app:100").click();
  eq(uiStore.get("plan:selected", "x"), "", "second click clears selection");
  eq(root.querySelector(".plan-selected"), null, "cleared detail removed");
  eq(root.querySelector(".plan").getAttribute("data-selecting"), "false", "cleared selecting marker");
  eq(pressedOf("plan:example/app:100"), "false", "cleared node aria-pressed");
  for (const key of Object.values(initialOrders).flat()) {
    eq(relationOf(key), "", "cleared relation empty: " + key);
  }
  eq(columnOrder("plan:task:example/app:10:flight"), initialOrders.aFlight, "cleared flight order restored");
  eq(columnOrder("plan:task:example/app:10:step1"), initialOrders.aStep1, "cleared step 1 order restored");
  eq(columnOrder("plan:task:example/app:10:step2"), initialOrders.aStep2, "cleared step 2 order restored");
  eq(columnOrder("plan:task:example/web:20:flight"), initialOrders.bFlight, "cleared task B order restored");
  check(
    parseFloat(window.getComputedStyle(nodeByKey("plan:example/app:104")).opacity) === 1,
    "cleared unrelated node opacity restored",
  );

  const gridA = groupByKey(groupA).querySelector(".plan-grid");
  gridA.scrollLeft = 140;
  const scrollBeforeSelect = gridA.scrollLeft;
  check(scrollBeforeSelect > 0, "plan grid scrollable before keyboard selection");
  const keyboardNode = nodeByKey("plan:example/app:100");
  keyboardNode.focus();
  dispatchKey(keyboardNode, "Enter");
  eq(uiStore.get("plan:selected", ""), "example/app:100", "Enter selects node");
  eq(pressedOf("plan:example/app:100"), "true", "Enter selected aria-pressed");
  eq(
    groupByKey(groupA).querySelector(".plan-grid").scrollLeft,
    scrollBeforeSelect,
    "grid scroll preserved after selection rerender",
  );
  eq(document.activeElement, nodeByKey("plan:example/app:100"), "node focus preserved after selection rerender");

  const clearForKeyboard = root.querySelector(".plan-clear");
  clearForKeyboard.focus();
  dispatchKey(clearForKeyboard, "Enter");
  eq(uiStore.get("plan:selected", "x"), "", "clear button Enter clears selection");
  eq(root.querySelector(".plan-selected"), null, "clear button Enter removes detail");
  eq(document.activeElement, nodeByKey("plan:example/app:100"), "clear focuses selected node");
  eq(columnOrder("plan:task:example/app:10:flight"), initialOrders.aFlight, "clear Enter restores order");

  const spaceNode = nodeByKey("plan:example/app:100");
  spaceNode.focus();
  dispatchKey(spaceNode, " ");
  eq(uiStore.get("plan:selected", ""), "example/app:100", "Space selects node");
  eq(pressedOf("plan:example/app:100"), "true", "Space selected aria-pressed");
  const clearByClick = root.querySelector(".plan-clear");
  clearByClick.focus();
  clearByClick.click();
  eq(uiStore.get("plan:selected", "x"), "", "clear button click clears selection");
  eq(root.querySelector(".plan-selected"), null, "clear button click removes detail");
  eq(document.activeElement, nodeByKey("plan:example/app:100"), "clear click focuses selected node");

  nodeByKey("plan:example/app:100").click();
  eq(uiStore.get("plan:selected", ""), "example/app:100", "reselect before persistence checks");
  i18n.setLocale("zh");
  render(currentModel, makeCtx(currentModel, { locale: "zh" }));
  eq(pressedOf("plan:example/app:100"), "true", "zh selection preserved");
  check(Boolean(root.querySelector(".plan-selected")), "zh selected detail preserved");
  eq(
    Array.from(root.querySelectorAll(".plan-selected .legend-key")).map((node) => node.textContent),
    ["要先完成", "在等它"],
    "zh selected legend",
  );
  eq(root.querySelector(".plan-selected .plan-clear").textContent, "清除选择", "clear label translated");
  i18n.setLocale("en");
  render(currentModel, makeCtx(currentModel, { locale: "en" }));

  const refreshedRaw = JSON.parse(JSON.stringify(raw));
  refreshedRaw.active.tasks[0].units[0].item.title = "Selected Unit Updated";
  refreshedRaw.active.tasks[0].units.push(mkSelUnit(app, 900, "In progress", { title: "New Unit" }));
  const refreshedModel = modelMod.buildModel(refreshedRaw, "", {}, { now: NOW_MS });
  render(refreshedModel, makeCtx(refreshedModel));
  eq(pressedOf("plan:example/app:100"), "true", "selection survives refresh");
  eq(root.querySelector(".plan-selected-title").textContent, "Selected Unit Updated", "detail title updates on refresh");
  eq(pressedOf("plan:example/app:900"), "false", "new node default unselected");
  eq(relationOf("plan:example/app:900"), "", "new node relation empty");
  eq(uiStore.get("plan:selected", ""), "example/app:100", "selection state remains after refresh");

  const failingView = {
    key: "work",
    label: "Work",
    badge() { return null; },
    blocks() {
      return [{
        key: "work",
        signature: "failing-plan-render",
        build() { throw new Error("plan render failed"); },
      }];
    },
  };
  const failed = renderer.render(failingView, refreshedModel, currentCtx);
  check(failed.ok === false, "failing plan render rejected");
  eq(pressedOf("plan:example/app:100"), "true", "selection survives failed render");
  check(Boolean(root.querySelector(".plan-selected")), "selected detail survives failed render");
  render(refreshedModel, makeCtx(refreshedModel));
  eq(pressedOf("plan:example/app:100"), "true", "selection remains after recovery");
  check(Boolean(root.querySelector(".plan-selected")), "selected detail remains after recovery");

  render(refreshedModel, makeCtx(refreshedModel, { layout: "board" }));
  check(Boolean(root.querySelector(".board")), "board rendered for round trip");
  eq(root.querySelector(".plan"), null, "plan absent in board");
  eq(uiStore.get("plan:selected", ""), "example/app:100", "selection stays while on board");
  render(refreshedModel, makeCtx(refreshedModel, { layout: "plan" }));
  eq(pressedOf("plan:example/app:100"), "true", "selection survives board and plan round trip");
  check(Boolean(root.querySelector(".plan-selected")), "detail survives board and plan round trip");
  eq(root.querySelector(".plan").getAttribute("data-selecting"), "true", "selecting marker after round trip");
  eq(columnOrder("plan:task:example/app:10:flight")[0], "plan:example/app:100", "related sort after round trip");

  uiStore.set("plan:selected", "example/app:9999");
  render(refreshedModel, makeCtx(refreshedModel));
  eq(root.querySelector(".plan-selected"), null, "missing selected unit shows no detail");
  eq(root.querySelector(".plan").getAttribute("data-selecting"), "false", "missing selected unit not selecting");
  eq(pressedOf("plan:example/app:100"), "false", "missing selection leaves nodes unpressed");
  eq(relationOf("plan:example/app:101"), "", "missing selection leaves relations empty");
  check(Array.isArray(columnOrder("plan:task:example/app:10:flight")), "missing selection still renders plan columns");

  const limitRaw = {
    now: NOW_ISO,
    projects: [app],
    waiting: [],
    anomalies: [],
    stats: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: {
      tasks: [mkSelTask(app, 40, "Limit Task", "architect", [])],
      units: [],
    },
  };
  const limitUnits = [];
  const limitSelected = mkSelUnit(app, 400, "In progress", { title: "Limit Selected" });
  limitUnits.push(limitSelected);
  const dependents = [];
  for (let id = 401; id <= 426; id += 1) {
    const dependent = mkSelUnit(app, id, "Created", {
      title: "Limit Dependent " + id,
      blocked: [mkDep(app, 400)],
    });
    dependents.push(dependent);
  }
  const limitTaskUnits = [...limitUnits, ...dependents];
  limitRaw.active.tasks[0].units = limitTaskUnits;
  limitRaw.active.tasks[0].all_units = limitTaskUnits;
  limitRaw.active.tasks[0].total_units = limitTaskUnits.length;
  const limitModel = modelMod.buildModel(limitRaw, "", {}, { now: NOW_MS });
  const limitUi = patch.createUiStore();
  limitUi.set("plan:selected", "example/app:400");
  const limitRoot = document.createElement("div");
  document.body.appendChild(limitRoot);
  const limitRenderer = patch.createRenderer({ root: limitRoot, document: document, window: window });
  const limitCtx = {
    ...makeCtx(limitModel),
    ui: limitUi,
    rerender() {
      limitRenderer.render(workView, limitModel, limitCtx);
    },
  };
  const limitRender = limitRenderer.render(workView, limitModel, limitCtx);
  check(limitRender.ok, "limit render ok");
  const limitUnblocks = Array.from(limitRoot.querySelectorAll(".plan-selected .detail-row"))
    .find((row) => row.querySelector("dt") && row.querySelector("dt").textContent === "Unblocks");
  check(Boolean(limitUnblocks), "limit unblocks row exists");
  eq(limitUnblocks.querySelectorAll("a.ref").length, 24, "unblocks capped at twenty-four links");
  check(limitUnblocks.textContent.includes("and 2 more"), "unblocks shows remaining count");
  eq(limitUnblocks.querySelector("a.ref").getAttribute("data-focus-key"), "unit-unblocks:example/app:400:0", "limit unblocks first focus key");

  const noopUi = patch.createUiStore();
  const noopRoot = document.createElement("div");
  noopRoot.style.width = "420px";
  document.body.appendChild(noopRoot);
  const noopRenderer = patch.createRenderer({ root: noopRoot, document: document, window: window });
  const noopPage = kernelUi(noopUi, () => noopRenderer.render(workView, refreshedModel, noopCtx));
  const noopCtx = {
    ...makeCtx(refreshedModel),
    ui: noopPage.ui,
    rerender() {},
  };
  const noopResult = noopPage.render();
  check(noopResult.ok, "noop rerender plan render ok");
  const noopGrid = noopRoot.querySelector(".plan-grid");
  noopGrid.scrollLeft = 120;
  const noopScroll = noopGrid.scrollLeft;
  noopRoot.querySelector('.plan-node[data-unit="example/app:100"]').click();
  eq(noopUi.get("plan:selected", ""), "example/app:100", "noop rerender stores selection");
  eq(
    noopRoot.querySelector('.plan-node[data-unit="example/app:100"]').getAttribute("aria-pressed"),
    "true",
    "noop rerender updates selected node",
  );
  check(Boolean(noopRoot.querySelector(".plan-selected")), "noop rerender renders selected detail");
  eq(noopRoot.querySelector(".plan").getAttribute("data-selecting"), "true", "noop rerender sets selecting");
  eq(noopRoot.querySelector(".plan-grid").scrollLeft, noopScroll, "noop rerender preserves grid scroll");
  noopRoot.querySelector(".plan-clear").click();
  eq(noopUi.get("plan:selected", "x"), "", "noop rerender clear stores empty");
  eq(noopRoot.querySelector(".plan-selected"), null, "noop rerender clear removes detail");
  eq(
    noopRoot.querySelector('.plan-node[data-unit="example/app:100"]').getAttribute("aria-pressed"),
    "false",
    "noop rerender clear resets node",
  );

`)
	})
}

func redesignWorkEmulateMedia(t *testing.T, ctx context.Context, feature, value string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: feature, Value: value}},
		})
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("emulating %s=%s: %v", feature, value, err)
	}
}

// TestRedesignWorkState checks that Work keeps nodes and state across unchanged refreshes, relative times and read or render failures.
func TestRedesignWorkState(t *testing.T) {
	t.Run("unchanged refresh reuse and relative time", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const makeCtx = (model, ui, layout) => ({
    model,
    view: "work",
    project: "",
    layout,
    ui,
    locale: "en",
    lastSeen: 0,
    navigate() {},
    rerender() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  });
  const workView = work.workView;
  const waitMutations = async () => {
    for (let i = 0; i < 8; i += 1) await Promise.resolve();
    await new Promise((resolve) => queueMicrotask(resolve));
  };
  const observe = (node) => {
    const records = [];
    const observer = new MutationObserver((batch) => {
      for (const record of batch) records.push(record);
    });
    observer.observe(node, {
      subtree: true,
      childList: true,
      attributes: true,
      characterData: true,
    });
    return {
      records,
      async flush() {
        await waitMutations();
        for (const record of observer.takeRecords()) records.push(record);
      },
      stop() { observer.disconnect(); },
    };
  };

  const raw = fixtureRaw();
  raw.finished = raw.finished.filter((entry) => entry.item.id !== 803);
  const boardUi = patch.createUiStore();
  const root = document.createElement("div");
  root.id = "state-board-root";
  document.body.appendChild(root);
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const model = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const initialCtx = makeCtx(model, boardUi, "board");
  const first = renderer.render(workView, model, initialCtx);
  check(first.ok && first.changed, "initial state board render");
  const workBlock = root.querySelector("#work");
  const queuedColumn = root.querySelector('.board-column[data-stage="queued"]');
  const reviewColumn = root.querySelector('.board-column[data-stage="in-review"]');
  const card10 = root.querySelector('.card[data-key="card:example/app:10"]');
  const card12 = root.querySelector('.card[data-key="card:example/app:12"]');
  const reviewCard = reviewColumn.querySelector(".card");
  const queuedPager = queuedColumn.querySelector(".pager-more");
  const reviewPager = reviewColumn.querySelector(".pager-more");
  const doneCard = root.querySelector('.card[data-key="card:example/app:801"]');
  const doneTime = doneCard.querySelector(".card-time time");
  check(Boolean(workBlock && queuedColumn && reviewColumn && card10 && card12 && reviewCard), "board state nodes exist");
  check(Boolean(queuedPager && reviewPager && doneCard && doneTime), "board pager and done time exist");
  const doneTitle = doneTime.getAttribute("title");
  eq(doneTime.textContent, "1h ago", "initial done relative time");

  const observer = observe(workBlock);
  let creates = 0;
  let clones = 0;
  const originalCreate = document.createElement;
  const originalCreateNS = document.createElementNS;
  const originalClone = Node.prototype.cloneNode;
  document.createElement = function(...args) { creates += 1; return originalCreate.apply(document, args); };
  document.createElementNS = function(...args) { creates += 1; return originalCreateNS.apply(document, args); };
  Node.prototype.cloneNode = function(...args) { clones += 1; return originalClone.apply(this, args); };
  const sameRaw = structuredClone(raw);
  sameRaw.now = iso(NOW_MS + 1000);
  const sameModel = modelMod.buildModel(sameRaw, "", {}, { now: NOW_MS + 1000 });
  let sameResult;
  try {
    sameResult = renderer.render(workView, sameModel, makeCtx(sameModel, boardUi, "board"));
  } finally {
    document.createElement = originalCreate;
    document.createElementNS = originalCreateNS;
    Node.prototype.cloneNode = originalClone;
  }
  await observer.flush();
  check(sameResult.ok && sameResult.changed === false, "unchanged display skips rebuild");
  eq(creates, 0, "unchanged display creates no elements");
  eq(clones, 0, "unchanged display clones no nodes");
  eq(observer.records.length, 0, "unchanged display has no DOM mutations");
  check(root.querySelector("#work") === workBlock, "unchanged work block node reused");
  check(root.querySelector('.board-column[data-stage="queued"]') === queuedColumn, "unchanged queued column reused");
  check(root.querySelector('.board-column[data-stage="in-review"]') === reviewColumn, "unchanged review column reused");
  check(root.querySelector('.card[data-key="card:example/app:10"]') === card10, "unchanged card node reused");
  check(reviewColumn.querySelector(".card") === reviewCard, "unchanged review card reused");
  check(queuedColumn.querySelector(".pager-more") === queuedPager, "unchanged queued pager reused");
  check(reviewColumn.querySelector(".pager-more") === reviewPager, "unchanged review pager reused");

  await observer.flush();
  observer.records.length = 0;
  const changedRaw = structuredClone(sameRaw);
  const changedUnit = changedRaw.active.units.find((unit) =>
    unit.project === "example/app" && unit.item.id === 10);
  changedUnit.item.title = "Updated Unit 10";
  const changedModel = modelMod.buildModel(changedRaw, "", {}, { now: NOW_MS + 1000 });
  const changedResult = renderer.render(workView, changedModel, makeCtx(changedModel, boardUi, "board"));
  await observer.flush();
  check(changedResult.ok && changedResult.changed, "single unit update changes block");
  check(root.querySelector("#work") === workBlock, "single unit update keeps work block node");
  check(root.querySelector('.board-column[data-stage="queued"]') === queuedColumn, "single unit update keeps queued column node");
  check(root.querySelector('.board-column[data-stage="in-review"]') === reviewColumn, "single unit update keeps review column node");
  check(root.querySelector('.card[data-key="card:example/app:10"]') === card10, "single unit update keeps changed card node");
  check(root.querySelector('.card[data-key="card:example/app:12"]') === card12, "single unit update keeps sibling card node");
  check(reviewColumn.querySelector(".card") === reviewCard, "single unit update keeps unrelated card node");
  check(queuedColumn.querySelector(".pager-more") === queuedPager, "single unit update keeps queued pager node");
  check(reviewColumn.querySelector(".pager-more") === reviewPager, "single unit update keeps review pager node");
  eq(card10.querySelector(".card-text").textContent, "Updated Unit 10", "changed card title updated");
  check(card10.getAttribute("aria-label").includes("Updated Unit 10"), "changed card aria label updated");
  check(changedResult.ok, "single unit render ok");
  observer.stop();

  const relativeRaw = {
    now: NOW_ISO,
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    stats: [],
    decisions: [],
    sessions: [],
    active: {
      tasks: [],
      units: [mkUnit("example/app", 1, "Dispatched", {
        status_at: iso(NOW_MS - 7200000),
      })],
    },
    finished: [{
      project: "example/app",
      item: mkItem(2, "unit", "Landed", "example/app"),
      ended_at: iso(NOW_MS - 3598000),
      task: null,
      session: null,
    }],
  };
  const relativeRoot = document.createElement("div");
  relativeRoot.id = "state-relative-root";
  document.body.appendChild(relativeRoot);
  const relativeRenderer = patch.createRenderer({ root: relativeRoot, document: document, window: window });
  const relativeUi = patch.createUiStore();
  const relativeModel = modelMod.buildModel(relativeRaw, "", {}, { now: NOW_MS });
  const relativeFirst = relativeRenderer.render(
    workView,
    relativeModel,
    makeCtx(relativeModel, relativeUi, "board"),
  );
  check(relativeFirst.ok, "relative initial render ok");
  const relativeWork = relativeRoot.querySelector("#work");
  const activeCard = relativeRoot.querySelector('.card[data-key="card:example/app:1"]');
  const relativeCard = relativeRoot.querySelector('.card[data-key="card:example/app:2"]');
  const relativeTime = relativeCard.querySelector(".card-time time");
  const relativeTitle = relativeTime.getAttribute("title");
  eq(relativeTime.textContent, "59m ago", "relative time initial text");
  const relativeObserver = observe(relativeWork);
  const laterRaw = structuredClone(relativeRaw);
  laterRaw.now = iso(NOW_MS + 3000);
  const laterModel = modelMod.buildModel(laterRaw, "", {}, { now: NOW_MS + 3000 });
  const relativeSecond = relativeRenderer.render(
    workView,
    laterModel,
    makeCtx(laterModel, relativeUi, "board"),
  );
  await relativeObserver.flush();
  check(relativeSecond.ok && relativeSecond.changed, "relative boundary render changed");
  eq(relativeTime.textContent, "1h ago", "relative time crossed boundary");
  eq(relativeTime.getAttribute("title"), relativeTitle, "relative time title kept");
  check(relativeRoot.querySelector("#work") === relativeWork, "relative refresh keeps work block");
  check(relativeRoot.querySelector('.card[data-key="card:example/app:1"]') === activeCard, "relative refresh keeps active card");
  check(relativeRoot.querySelector('.card[data-key="card:example/app:2"]') === relativeCard, "relative refresh keeps done card");
  check(relativeCard.querySelector(".card-time time") === relativeTime, "relative refresh keeps time node");
  check(relativeObserver.records.length > 0, "relative refresh records text mutation");
  check(
    relativeObserver.records.every((record) =>
      record.type === "characterData" &&
      record.target &&
      record.target.parentElement &&
      record.target.parentElement.closest(".card-time time") === relativeTime),
    "relative refresh mutates only affected time text",
  );
  check(!activeCard.textContent.includes("1h ago"), "relative refresh does not touch active card");
  relativeObserver.stop();

  const planRaw = fixtureRaw();
  const planUi = patch.createUiStore();
  planUi.set("plan:task:root", true);
  const planRoot = document.createElement("div");
  planRoot.id = "state-plan-root";
  document.body.appendChild(planRoot);
  const planRenderer = patch.createRenderer({ root: planRoot, document: document, window: window });
  const planModel = modelMod.buildModel(planRaw, "", {}, { now: NOW_MS });
  const planFirst = planRenderer.render(workView, planModel, makeCtx(planModel, planUi, "plan"));
  check(planFirst.ok, "plan initial render ok");
  const initialPlanWork = planRoot.querySelector("#work");
  const planNode = planRoot.querySelector('.plan-node[data-unit="example/app:901"]');
  const planOther = planRoot.querySelector('.plan-node[data-unit="example/app:10"]');
  const planGroup = planNode.closest(".plan-group");
  const planColumn = planNode.closest(".plan-column");
  const planGrid = planOther.closest(".plan-grid");
  check(Boolean(planNode && planOther && planGroup && planColumn && planGrid), "plan state nodes exist");
  const planChangedRaw = structuredClone(planRaw);
  planChangedRaw.active.tasks[0].units[0].item.title = "Updated Plan Unit";
  const planChangedModel = modelMod.buildModel(planChangedRaw, "", {}, { now: NOW_MS });
  const planSecond = planRenderer.render(
    workView,
    planChangedModel,
    makeCtx(planChangedModel, planUi, "plan"),
  );
  check(planSecond.ok && planSecond.changed, "plan single unit update changes");
  check(planRoot.querySelector("#work") === initialPlanWork, "plan work block node stable");
  check(planRoot.querySelector('.plan-node[data-unit="example/app:901"]') === planNode, "plan changed node reused");
  check(planRoot.querySelector('.plan-node[data-unit="example/app:10"]') === planOther, "plan unrelated node reused");
  check(planNode.closest(".plan-group") === planGroup, "plan group node reused");
  check(planNode.closest(".plan-column") === planColumn, "plan column node reused");
  check(planOther.closest(".plan-grid") === planGrid, "plan grid node reused");
  eq(planNode.querySelector(".plan-node-title").textContent, "Updated Plan Unit", "plan node title updated");
  eq(planOther.querySelector(".plan-node-title").textContent, "unit 10", "plan unrelated node untouched");
`)
	})

	t.Run("read and render failures rollback and recover", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t, chromedp.EmulateViewport(400, 900))
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const app = "example/app";
  const mkPlanUnit = (project, id, status, extra) => {
    const x = extra || {};
    const unit = mkUnit(project, id, status, {
      status_at: x.status_at || iso(NOW_MS - 7200000),
      usual_seconds: x.usual_seconds,
    });
    unit.item.title = x.title || ("Failure Unit " + id);
    unit.session = x.session === undefined ? "engineer" : x.session;
    if (x.blocked) unit.blocked = x.blocked;
    unit.waits = x.waits || [];
    return unit;
  };
  const mkTask = (project, id, title, units) => ({
    project: project,
    item: mkItem(id, "task", "In progress", project, title),
    owner: "architect",
    waits: [],
    units: units,
    all_units: units,
    total_units: units.length,
    landed_units: 0,
  });
  const failureRaw = () => {
    const task1Units = [
      mkPlanUnit(app, 101, "In progress", { title: "Selected Failure Unit" }),
      mkPlanUnit(app, 102, "Dispatched"),
      mkPlanUnit(app, 103, "Created", { blocked: [mkDep(app, 101)] }),
    ];
    for (let id = 110; id < 122; id += 1) {
      task1Units.push(mkPlanUnit(app, id, "Dispatched"));
    }
    const tasks = [mkTask(app, 1, "Failure Task 1", task1Units)];
    for (let id = 2; id <= 12; id += 1) {
      tasks.push(mkTask(app, id, "Failure Task " + id, [mkPlanUnit(app, 200 + id, "Dispatched")]));
    }
    return {
      now: NOW_ISO,
      projects: [app],
      waiting: [],
      anomalies: [],
      stats: [],
      finished: [],
      decisions: [],
      sessions: [],
      active: { tasks: tasks, units: [] },
    };
  };
  const jsonResponse = (status, body) => ({
    status: status,
    ok: status >= 200 && status < 300,
    json: async () => body,
    text: async () => JSON.stringify(body),
  });
  const badJSONResponse = () => ({
    status: 200,
    ok: true,
    json: async () => { throw new Error("invalid json"); },
    text: async () => "{",
  });
  const pendingResponse = (call) => new Promise((resolve, reject) => {
    call.signal = call.signal || null;
  });
  let raw = failureRaw();
  let mode = "ok";
  const calls = [];
  const fetchImpl = (input, init) => {
    const url = String(input);
    calls.push({ url: url, method: init && init.method });
    if (url === "/api/v1/dashboard" || url.startsWith("/api/v1/dashboard?")) {
      if (mode === "500") return Promise.resolve(jsonResponse(500, {}));
      if (mode === "malformed") return Promise.resolve(badJSONResponse());
      if (mode === "structure") return Promise.resolve(jsonResponse(200, { projects: [] }));
      if (mode === "timeout") {
        return new Promise((resolve, reject) => {
          const signal = init && init.signal;
          if (signal && typeof signal.addEventListener === "function") {
            signal.addEventListener("abort", () => reject(Object.assign(new Error("aborted"), { name: "AbortError" })));
          }
        });
      }
      return Promise.resolve(jsonResponse(200, raw));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return Promise.resolve(jsonResponse(200, { schema: "devflow.observe.fleet/v1", targets: [] }));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      return Promise.resolve(jsonResponse(200, {
        schema: "devflow.observe.report/v1",
        from: NOW_ISO,
        to: NOW_ISO,
        targets: [],
        total: {},
        errors: [],
      }));
    }
    return Promise.resolve(jsonResponse(404, { type: "urn:devflow:not-found" }));
  };
  const timerState = globalThis[Symbol.for("devflow.testkit.browser.timers")];
  const timers = {
    setInterval(fn, ms) { return window.setInterval(fn, ms); },
    clearInterval(id) { window.clearInterval(id); },
    setTimeout(fn, ms) { return window.setTimeout(fn, ms); },
    clearTimeout(id) { window.clearTimeout(id); },
  };
  const historyCalls = [];
  const location = {
    search: "?view=work&layout=plan",
    pathname: "/redesign/",
    href: "http://local/redesign/?view=work&layout=plan",
  };
  const historyObj = {
    pushState(_state, _title, url) {
      historyCalls.push(String(url));
      const resolved = new URL(String(url), "http://local/redesign/");
      location.pathname = resolved.pathname;
      location.search = resolved.search;
      location.href = resolved.href;
    },
  };
  const storage = { getItem() { return null; }, setItem() {} };
  let failRender = false;
  const workView = viewsMod.VIEWS.find((view) => view.key === "work");
  const wrappedViews = viewsMod.VIEWS.map((view) => {
    if (view.key !== "work") return view;
    return {
      key: view.key,
      label: view.label,
      badge: view.badge,
      blocks(model, viewCtx) {
        const blocks = view.blocks(model, viewCtx);
        if (!failRender) return blocks;
        return blocks.map((block) => ({
          key: block.key,
          signature: block.signature + ":fail",
          build() { throw new Error("forced Work render failure"); },
        }));
      },
    };
  });
  const controller = kernel.createController({
    doc: document,
    win: window,
    fetchImpl: fetchImpl,
    now: () => NOW_MS,
    timers: timers,
    storage: storage,
    history: historyObj,
    location: location,
    views: wrappedViews,
  });
  controller.start();
  await flush();
  const status = () => document.getElementById("status");
  const workNode = () => document.querySelector("#content #work");
  const selectedNode = () => document.querySelector('#content #work .plan-node[data-unit="example/app:101"]');
  const selectedDetail = () => document.querySelector("#content #work .plan-selected");
  const firstGroup = () => document.querySelector('#content #work .plan-group[data-section="task:example/app:1"]');
  const secondGroup = () => document.querySelector('#content #work .plan-group[data-section="task:example/app:2"]');
  const grid = () => firstGroup().querySelector(".plan-grid");
  eq(status().dataset.state, "ok", "initial controller status ok");
  eq(document.querySelectorAll("#content #work .plan-group").length, 10, "task pager initial 10");
  document.querySelector("#content #work .plan > .pager > .pager-more").click();
  await flush();
  eq(document.querySelectorAll("#content #work .plan-group").length, 12, "task pager shows all 12");
  secondGroup().querySelector(".plan-toggle").click();
  eq(secondGroup().querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "second group opened");
  selectedNode().click();
  await flush();
  const initialDetail = selectedDetail();
  check(Boolean(initialDetail), "selected detail rendered");
  eq(selectedNode().getAttribute("aria-pressed"), "true", "selected node pressed");
  const initialWork = workNode();
  const initialGroup = firstGroup();
  const initialGrid = grid();
  const initialSelected = selectedNode();
  const initialSecond = secondGroup();
  check(initialGrid.scrollWidth > initialGrid.clientWidth, "plan grid has horizontal overflow");
  initialGrid.scrollLeft = 64;
  window.scrollTo(0, 120);
  await flush();
  const savedGridScroll = initialGrid.scrollLeft;
  const savedWindowScroll = window.scrollY;
  const savedView = viewAnchor();
  check(savedGridScroll > 0, "plan grid scroll set");
  check(savedWindowScroll > 0, "window scroll set");
  initialSelected.focus();
  eq(document.activeElement.getAttribute("data-focus-key"), "plan:example/app:101", "selected node focused");
  const assertPreserved = (label) => {
    check(workNode() === initialWork, label + ": work content retained");
    check(firstGroup() === initialGroup, label + ": first group retained");
    check(secondGroup() === initialSecond, label + ": second group retained");
    eq(document.querySelectorAll("#content #work .plan-group").length, 12, label + ": task pager retained");
    check(Boolean(selectedDetail()), label + ": selection retained");
    eq(selectedNode().getAttribute("aria-pressed"), "true", label + ": selected aria pressed retained");
    check(secondGroup().querySelector(".plan-toggle").getAttribute("aria-expanded") === "true", label + ": expansion retained");
    eq(document.activeElement.getAttribute("data-focus-key"), "plan:example/app:101", label + ": focus retained");
    eq(grid().scrollLeft, savedGridScroll, label + ": grid scroll retained");
    checkViewKept(savedView, label);
  };

  mode = "500";
  await controller.refreshNow();
  await flush();
  eq(status().dataset.state, "stale", "500 status stale");
  eq(status().textContent, "Cannot reach the service", "500 status text");
  assertPreserved("500");

  mode = "malformed";
  await controller.refreshNow();
  await flush();
  eq(status().dataset.state, "stale", "malformed JSON status stale");
  assertPreserved("malformed JSON");

  mode = "structure";
  await controller.refreshNow();
  await flush();
  eq(status().dataset.state, "stale", "structure mismatch status stale");
  assertPreserved("structure mismatch");

  mode = "timeout";
  const timed = controller.refreshNow();
  await timerState.advance(10000);
  await timed;
  await flush();
  eq(status().dataset.state, "stale", "timeout status stale");
  assertPreserved("timeout");

  mode = "ok";
  raw = failureRaw();
  raw.active.tasks[0].units[0].item.title = "Read Recovery Unit";
  await controller.refreshNow();
  await flush();
  eq(status().dataset.state, "ok", "read recovery clears stale");
  check(status().textContent !== "Cannot reach the service", "read recovery clears stale text");
  eq(selectedNode().querySelector(".plan-node-title").textContent, "Read Recovery Unit", "read recovery updates selected node");
  check(Boolean(selectedDetail()), "read recovery keeps selection");
  eq(document.querySelectorAll("#content #work .plan-group").length, 12, "read recovery keeps task pager");
  check(secondGroup().querySelector(".plan-toggle").getAttribute("aria-expanded") === "true", "read recovery keeps expansion");
  eq(document.activeElement.getAttribute("data-focus-key"), "plan:example/app:101", "read recovery keeps focus");
  eq(grid().scrollLeft, savedGridScroll, "read recovery keeps grid scroll");
  checkViewKept(savedView, "read recovery");

  const beforeRenderFailure = workNode();
  const beforeFailureGrid = grid();
  const beforeFailureSelected = selectedNode();
  failRender = true;
  raw = failureRaw();
  raw.active.tasks[0].units[0].item.title = "Should Not Appear";
  await controller.refreshNow();
  await flush();
  eq(status().dataset.state, "stale", "render failure status stale");
  eq(status().textContent, "Cannot display data", "render failure status text");
  check(workNode() === beforeRenderFailure, "render failure retains work node");
  check(grid() === beforeFailureGrid, "render failure retains grid node");
  check(selectedNode() === beforeFailureSelected, "render failure retains selected node");
  check(Boolean(selectedDetail()), "render failure retains selection detail");
  check(!workNode().textContent.includes("Should Not Appear"), "render failure does not show failed data");
  eq(document.querySelectorAll("#content #work .plan-group").length, 12, "render failure retains task pager");
  check(secondGroup().querySelector(".plan-toggle").getAttribute("aria-expanded") === "true", "render failure retains expansion");
  eq(document.activeElement.getAttribute("data-focus-key"), "plan:example/app:101", "render failure retains focus");
  eq(grid().scrollLeft, savedGridScroll, "render failure retains grid scroll");
  checkViewKept(savedView, "render failure");

  failRender = false;
  raw = failureRaw();
  raw.active.tasks[0].units[0].item.title = "Render Recovery Unit";
  await controller.refreshNow();
  await flush();
  eq(status().dataset.state, "ok", "render recovery clears stale");
  eq(selectedNode().querySelector(".plan-node-title").textContent, "Render Recovery Unit", "render recovery updates node");
  check(Boolean(selectedDetail()), "render recovery keeps selection");
  eq(document.querySelectorAll("#content #work .plan-group").length, 12, "render recovery keeps task pager");
  check(secondGroup().querySelector(".plan-toggle").getAttribute("aria-expanded") === "true", "render recovery keeps expansion");
  eq(document.activeElement.getAttribute("data-focus-key"), "plan:example/app:101", "render recovery keeps focus");
  eq(grid().scrollLeft, savedGridScroll, "render recovery keeps grid scroll");
  checkViewKept(savedView, "render recovery");
  controller.stop();
  await flush();
`)
	})

	t.Run("signatures cover shown pages and open sections", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const workView = work.workView;
  const raw = {
    now: NOW_ISO,
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    stats: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
  };
  const task = (id, title, start, count) => {
    const item = mkItem(id, "task", "In progress", "example/app", title);
    const units = [];
    for (let i = 0; i < count; i += 1) {
      units.push(mkUnit("example/app", start + i, "In progress"));
    }
    return {
      project: "example/app",
      item: item,
      owner: "architect",
      waits: [],
      units: units,
      all_units: units,
      total_units: units.length,
      landed_units: 0,
    };
  };
  raw.active.tasks.push(task(1000, "Task One", 100, 30));
  raw.active.tasks.push(task(2000, "Task Two", 200, 12));
  const withTitle = (id, title) => {
    const copy = structuredClone(raw);
    for (const entry of copy.active.tasks) {
      for (const unit of entry.units) {
        if (unit.item.id === id) {
          unit.item.title = title;
        }
      }
    }
    return copy;
  };
  const makeCtx = (nextModel, nextUi, layout) => ({
    model: nextModel,
    view: "work",
    project: "",
    layout: layout,
    ui: nextUi,
    locale: "en",
    lastSeen: 0,
    navigate() {},
    rerender() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  });

  const boardUi = patch.createUiStore();
  const boardRoot = document.createElement("div");
  boardRoot.id = "signature-board-root";
  document.body.appendChild(boardRoot);
  const boardRenderer = patch.createRenderer({ root: boardRoot, document: document, window: window });
  const boardModel = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const boardInitial = boardRenderer.render(workView, boardModel, makeCtx(boardModel, boardUi, "board"));
  check(boardInitial.ok && boardInitial.changed, "board signature initial render");
  const boardWork = boardRoot.querySelector("#work");
  const boardShown = new Set(Array.from(boardRoot.querySelectorAll(".board-column .card"))
    .map((node) => node.getAttribute("data-key")));
  check(boardShown.has("card:example/app:100"), "first board unit shown");
  check(!boardShown.has("card:example/app:115"), "later board unit hidden by pager");
  const boardHiddenModel = modelMod.buildModel(withTitle(115, "Hidden Board Unit"), "", {}, { now: NOW_MS });
  const boardHidden = boardRenderer.render(workView, boardHiddenModel, makeCtx(boardHiddenModel, boardUi, "board"));
  check(boardHidden.ok && boardHidden.changed === false, "hidden board unit does not change signature");
  check(boardRoot.querySelector("#work") === boardWork, "hidden board refresh keeps work node");
  const boardVisibleModel = modelMod.buildModel(withTitle(100, "Visible Board Unit"), "", {}, { now: NOW_MS });
  const boardVisible = boardRenderer.render(workView, boardVisibleModel, makeCtx(boardVisibleModel, boardUi, "board"));
  check(boardVisible.ok && boardVisible.changed, "shown board unit changes signature");

  const planUi = patch.createUiStore();
  const planRoot = document.createElement("div");
  planRoot.id = "signature-plan-root";
  document.body.appendChild(planRoot);
  const planRenderer = patch.createRenderer({ root: planRoot, document: document, window: window });
  const planInitial = planRenderer.render(workView, boardModel, makeCtx(boardModel, planUi, "plan"));
  check(planInitial.ok && planInitial.changed, "plan signature initial render");
  const planWork = planRoot.querySelector("#work");
  const planShown = new Set(Array.from(planRoot.querySelectorAll(".plan-node"))
    .map((node) => node.getAttribute("data-unit")));
  check(planShown.has("example/app:100"), "first plan unit shown");
  check(!planShown.has("example/app:115"), "later plan unit hidden by pager");
  check(!planShown.has("example/app:200"), "collapsed task unit not rendered");
  eq(planRoot.querySelector(".plan-head .count").textContent, "30", "plan column keeps total count");
  const planHidden = planRenderer.render(workView, boardHiddenModel, makeCtx(boardHiddenModel, planUi, "plan"));
  check(planHidden.ok && planHidden.changed === false, "hidden plan page unit does not change signature");
  const collapsedModel = modelMod.buildModel(withTitle(200, "Collapsed Task Unit"), "", {}, { now: NOW_MS });
  const planCollapsed = planRenderer.render(workView, collapsedModel, makeCtx(collapsedModel, planUi, "plan"));
  check(planCollapsed.ok && planCollapsed.changed === false, "collapsed task unit does not change signature");
  check(planRoot.querySelector("#work") === planWork, "hidden plan refresh keeps work node");
  const planVisible = planRenderer.render(workView, boardVisibleModel, makeCtx(boardVisibleModel, planUi, "plan"));
  check(planVisible.ok && planVisible.changed, "shown plan unit changes signature");
`)
	})
}

// TestRedesignWorkI18n checks the Work messages in both languages, recorded content shown as is, and state kept across a language switch.
func TestRedesignWorkI18n(t *testing.T) {
	t.Run("catalog and raw content", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const workView = work.workView;
  const app = "example/app";
  const raw = fixtureRaw();
  const manyDeps = mkUnit(app, 30, "Dispatched", {
    blocked: [
      mkDep(app, 10), mkDep(app, 11), mkDep(app, 12),
      mkDep(app, 13), mkDep(app, 14), mkDep(app, 15),
    ],
  });
  const rawUnit = mkUnit(app, 34, "In progress", {
    blocked: [mkPending("blocked raw <u>说明</u>")],
  });
  rawUnit.item.title = "Raw <b>Title</b> & 保持";
  rawUnit.session = "session-raw";
  rawUnit.waits = [{
    kind: "answer",
    waited_session: "architect",
    reason: "error raw <b>原因</b>",
    started_at: iso(NOW_MS - 300000),
    work_item: null,
  }];
  raw.active.units.push(manyDeps, rawUnit);
  raw.active.tasks[0].waits = [{
    kind: "answer",
    waited_session: "architect",
    reason: "task wait raw",
    started_at: iso(NOW_MS - 300000),
    work_item: {
      id: 1,
      kind: "task",
      project: app,
      title: "Task Wait Raw",
      issue: app + "#1",
    },
  }];
  const model = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const boardUi = patch.createUiStore();
  for (const unit of model.units) boardUi.set("card:" + unit.key, true);
  for (const entry of model.finished) boardUi.set("card:" + entry.key, true);
  for (const stage of ["queued", "in-progress", "in-review", "ready", "done", "other"]) {
    boardUi.set("pager:board:" + stage, 100);
  }
  const root = document.createElement("div");
  root.id = "i18n-root";
  document.body.appendChild(root);
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const makeCtx = (nextModel, nextUi, layout) => ({
    model: nextModel,
    view: "work",
    project: "",
    layout: layout,
    ui: nextUi,
    locale: i18n.locale(),
    lastSeen: 0,
    navigate() {},
    rerender() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  });
  const first = renderer.render(workView, model, makeCtx(model, boardUi, "board"));
  check(first.ok, "english board render ok");
  eq(Array.from(i18n.missingKeys()), [], "english render has no missing keys");
  i18n.setLocale("zh");
  const second = renderer.render(workView, model, makeCtx(model, boardUi, "board"));
  check(second.ok, "chinese board render ok");
  eq(Array.from(i18n.missingKeys()), [], "chinese board render has no missing keys");
  eq(root.querySelector("#work .panel-head h2").textContent, "看板", "chinese board title");
  eq(root.querySelector("#work .work-layout").getAttribute("aria-label"), "工作视图的布局", "chinese layout label");
  eq(
    Array.from(root.querySelectorAll("#work .work-layout button")).map((node) => node.textContent),
    ["看板", "计划"],
    "chinese layout buttons",
  );
  eq(
    Array.from(root.querySelectorAll('#work .board-column[data-stage="ready"] .empty')).map((node) => node.textContent),
    ["无"],
    "chinese empty column",
  );
  const rawCard = root.querySelector('.card[data-key="card:example/app:34"]');
  check(Boolean(rawCard), "raw content card exists");
  eq(rawCard.querySelector(".card-text").textContent, "Raw <b>Title</b> & 保持", "raw title preserved in chinese");
  eq(rawCard.querySelector(".card-session").textContent, "session-raw", "raw session preserved in chinese");
  check(rawCard.textContent.includes("blocked raw <u>说明</u>"), "raw blocked text preserved in chinese");
  check(rawCard.textContent.includes("error raw <b>原因</b>"), "raw wait reason preserved in chinese");
  eq(rawCard.querySelectorAll("b, u").length, 0, "raw content creates no markup elements");
  const manyWaits = root.querySelector('.card[data-key="card:example/app:30"] .card-foot .waits-for');
  eq(manyWaits ? manyWaits.querySelectorAll(".dep").length : -1, 3, "card shows three wait targets like the demo");
  eq(manyWaits ? manyWaits.lastElementChild.textContent : null, "+3", "extra blockers counted as +N");
  eq(
    textOfNode(root.querySelector('.card[data-key="card:example/web:503"] .stuck-cue')),
    "超过平时 5 倍",
    "long cue translated",
  );
  eq(
    root.querySelector('.card[data-key="card:example/app:11"] .summary-blocked'),
    null,
    "no blocked-count tag in Chinese either",
  );
  const planUi = patch.createUiStore();
  planUi.set("plan:task:root", true);
  planUi.set("plan:selected", "example/app:10");
  const third = renderer.render(workView, model, makeCtx(model, planUi, "plan"));
  check(third.ok, "chinese plan render ok");
  eq(Array.from(i18n.missingKeys()), [], "chinese plan render has no missing keys");
  eq(root.querySelector("#work .panel-head h2").textContent, "计划", "chinese plan title");
  check(root.querySelector("#work .plan-hint").textContent.includes("每一步"), "chinese plan hint");
  eq(root.querySelector("#work .plan-clear").textContent, "清除选择", "chinese clear selection");
  eq(
    Array.from(root.querySelectorAll("#work .plan-selected .legend-key")).map((node) => node.textContent),
    ["要先完成", "在等它"],
    "chinese relation legend",
  );
  check(root.querySelector(".plan-selected").textContent.includes("unit 10"), "selected raw title preserved in chinese");
  check(
    root.querySelector('#work .plan-group[data-section="task:example/app:900"]').textContent.includes("task wait raw"),
    "raw task wait reason preserved in chinese",
  );
  check(
    root.querySelector('#work .plan-group[data-section="task:example/app:900"]').textContent.includes("Task Wait Raw"),
    "raw task wait title preserved in chinese",
  );
  check(
    Array.from(root.querySelectorAll("#work .plan-column .plan-head h4"))
      .some((node) => node.textContent.includes("可以开工")),
    "chinese plan column title translated",
  );
  eq(Array.from(i18n.missingKeys()), [], "all work messages catalogued");
`)
	})

	t.Run("board language switch preserves state without requests", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t, chromedp.EmulateViewport(400, 900))
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const raw = fixtureRaw();
  const jsonResponse = (status, body) => ({
    status: status,
    ok: status >= 200 && status < 300,
    json: async () => body,
    text: async () => JSON.stringify(body),
  });
  const calls = [];
  const fetchImpl = (input, init) => {
    const url = String(input);
    calls.push({ url: url, method: init && init.method });
    if (url === "/api/v1/dashboard" || url.startsWith("/api/v1/dashboard?")) {
      return Promise.resolve(jsonResponse(200, raw));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return Promise.resolve(jsonResponse(200, { schema: "devflow.observe.fleet/v1", targets: [] }));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      return Promise.resolve(jsonResponse(200, {
        schema: "devflow.observe.report/v1",
        from: NOW_ISO,
        to: NOW_ISO,
        targets: [],
        total: {},
        errors: [],
      }));
    }
    return Promise.resolve(jsonResponse(404, { type: "urn:devflow:not-found" }));
  };
  const dashCalls = () => calls.filter((call) => call.url === "/api/v1/dashboard" || call.url.startsWith("/api/v1/dashboard?"));
  const observeCalls = () => calls.filter((call) => call.url.startsWith("/api/v1/observe/"));
  const timers = {
    setInterval(fn, ms) { return window.setInterval(fn, ms); },
    clearInterval(id) { window.clearInterval(id); },
    setTimeout(fn, ms) { return window.setTimeout(fn, ms); },
    clearTimeout(id) { window.clearTimeout(id); },
  };
  const location = { search: "?view=work", pathname: "/redesign/", href: "http://local/redesign/?view=work" };
  const historyObj = { pushState(_state, _title, url) { location.href = "http://local/" + String(url); } };
  const storage = { getItem() { return null; }, setItem() {} };
  const controller = kernel.createController({
    doc: document,
    win: window,
    fetchImpl: fetchImpl,
    now: () => NOW_MS,
    timers: timers,
    storage: storage,
    history: historyObj,
    location: location,
  });
  controller.start();
  await flush();
  const card10 = document.querySelector('#content #work .card[data-key="card:example/app:10"]');
  const card502 = document.querySelector('#content #work .card[data-key="card:example/app:502"]');
  const readyColumn = document.querySelector('#content #work .board-column[data-stage="ready"]');
  const reviewColumn = document.querySelector('#content #work .board-column[data-stage="in-review"]');
  const board = document.querySelector("#content #work .board");
  check(Boolean(card10 && card502 && readyColumn && reviewColumn && board), "board nodes exist");
  const doneTimeTitle = document.querySelector('#content #work .card[data-key="card:example/app:801"] .card-time time').getAttribute("title");
  card10.click();
  eq(card10.getAttribute("aria-expanded"), "true", "card expanded before language switch");
  reviewColumn.querySelector(".pager-more").click();
  eq(reviewColumn.querySelectorAll(".card").length, 32, "review pager advanced before language switch");
  const reviewPager = reviewColumn.querySelector(".pager-more");
  check(board.scrollWidth > board.clientWidth, "board has horizontal overflow");
  board.scrollLeft = 60;
  window.scrollTo(0, 120);
  await flush();
  card10.focus();
  const titleNode = card10.querySelector(".card-text").firstChild;
  const range = document.createRange();
  range.setStart(titleNode, 0);
  range.setEnd(titleNode, 4);
  const selection = window.getSelection();
  selection.removeAllRanges();
  selection.addRange(range);
  const savedBoardScroll = board.scrollLeft;
  const savedWindowScroll = window.scrollY;
  const savedView = viewAnchor();
  check(savedBoardScroll > 0, "board scroll saved");
  check(savedWindowScroll > 0, "window scroll saved");
  eq(selection.toString(), "unit", "selection saved");
  eq(card10.querySelector(".card-text").getAttribute("title"), "unit 10", "raw tooltip saved");
  const beforeDash = dashCalls().length;
  const beforeObserve = observeCalls().length;
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await flush();
  eq(dashCalls().length, beforeDash, "language switch sends no dashboard request");
  eq(observeCalls().length, beforeObserve, "language switch sends no observe request");
  eq(document.querySelector("#content #work .panel-head h2").textContent, "看板", "board title translated");
  eq(document.querySelector("#content #work .work-layout").getAttribute("aria-label"), "工作视图的布局", "layout label translated");
  eq(
    Array.from(document.querySelectorAll("#content #work .work-layout button")).map((node) => node.textContent),
    ["看板", "计划"],
    "layout buttons translated",
  );
  eq(
    Array.from(document.querySelectorAll("#content #work .board-column .board-head h3")).map((node) => node.textContent),
    ["排队", "进行中", "评审中", "待落地", "近 7 天结束", "其他"],
    "board columns translated",
  );
  eq(readyColumn.querySelector(".empty").textContent, "无", "empty state translated");
  eq(readyColumn.getAttribute("aria-label"), "待落地，0", "column aria label translated with a full-width comma");
  eq(card502.querySelector(".pill").textContent, "已退回", "status translated");
  eq(card10.getAttribute("aria-label"), "example/app#10 unit 10，已派发", "card aria label translated with a full-width comma");
  eq(card10.querySelector(".card-text").textContent, "unit 10", "raw title kept after switch");
  eq(card10.querySelector(".card-text").getAttribute("title"), "unit 10", "raw tooltip kept after switch");
  eq(document.querySelector('#content #work .card[data-key="card:example/app:801"] .card-time time').getAttribute("title"), doneTimeTitle, "done tooltip kept after switch");
  check(reviewColumn.querySelector(".pager-more").textContent.includes("再显示 4 项"), "pager text translated");
  check(!reviewColumn.querySelector(".pager-more").textContent.includes("Show"), "pager English removed");
  check(document.querySelector('#content #work .card[data-key="card:example/app:10"]') === card10, "expanded card node reused after switch");
  eq(card10.getAttribute("aria-expanded"), "true", "expanded state kept after switch");
  eq(card10.querySelector(".card-detail").hidden, false, "card detail stays visible");
  check(Boolean(card10.querySelector(".card-detail .details")), "card detail content stays");
  eq(reviewColumn.querySelectorAll(".card").length, 32, "page size kept after switch");
  check(reviewColumn.querySelector(".pager-more") === reviewPager, "pager control node reused after switch");
  eq(document.activeElement.getAttribute("data-focus-key"), "card:example/app:10", "focus kept after switch");
  eq(board.scrollLeft, savedBoardScroll, "board scroll kept after switch");
  checkViewKept(savedView, "board language switch");
  eq(window.getSelection().toString(), "unit", "selection kept after switch");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await flush();
  eq(dashCalls().length, beforeDash, "switching back sends no dashboard request");
  eq(document.querySelector("#content #work .panel-head h2").textContent, "Board", "board title switches back");
  eq(card502.querySelector(".pill").textContent, "Returned", "status switches back");
  eq(card10.getAttribute("aria-expanded"), "true", "expanded state kept after switching back");
  eq(card10.querySelector(".card-detail").hidden, false, "card detail stays visible after switching back");
  eq(reviewColumn.querySelectorAll(".card").length, 32, "page size kept after switching back");
  controller.stop();
  await flush();
`)
	})

	t.Run("plan language switch preserves selection and state", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t, chromedp.EmulateViewport(400, 900))
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const raw = fixtureRaw();
  const jsonResponse = (status, body) => ({
    status: status,
    ok: status >= 200 && status < 300,
    json: async () => body,
    text: async () => JSON.stringify(body),
  });
  const calls = [];
  const fetchImpl = (input, init) => {
    const url = String(input);
    calls.push({ url: url, method: init && init.method });
    if (url === "/api/v1/dashboard" || url.startsWith("/api/v1/dashboard?")) {
      return Promise.resolve(jsonResponse(200, raw));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return Promise.resolve(jsonResponse(200, { schema: "devflow.observe.fleet/v1", targets: [] }));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      return Promise.resolve(jsonResponse(200, {
        schema: "devflow.observe.report/v1",
        from: NOW_ISO,
        to: NOW_ISO,
        targets: [],
        total: {},
        errors: [],
      }));
    }
    return Promise.resolve(jsonResponse(404, { type: "urn:devflow:not-found" }));
  };
  const dashCalls = () => calls.filter((call) => call.url === "/api/v1/dashboard" || call.url.startsWith("/api/v1/dashboard?"));
  const observeCalls = () => calls.filter((call) => call.url.startsWith("/api/v1/observe/"));
  const timers = {
    setInterval(fn, ms) { return window.setInterval(fn, ms); },
    clearInterval(id) { window.clearInterval(id); },
    setTimeout(fn, ms) { return window.setTimeout(fn, ms); },
    clearTimeout(id) { window.clearTimeout(id); },
  };
  const location = {
    search: "?view=work&layout=plan",
    pathname: "/redesign/",
    href: "http://local/redesign/?view=work&layout=plan",
  };
  const historyObj = { pushState(_state, _title, url) { location.href = "http://local/" + String(url); } };
  const storage = { getItem() { return null; }, setItem() {} };
  const controller = kernel.createController({
    doc: document,
    win: window,
    fetchImpl: fetchImpl,
    now: () => NOW_MS,
    timers: timers,
    storage: storage,
    history: historyObj,
    location: location,
  });
  controller.start();
  await flush();
  const rootToggle = document.querySelector('#content #work [data-focus-key="plan:task:root"]');
  check(Boolean(rootToggle), "root group toggle exists");
  rootToggle.click();
  const rootGroup = document.querySelector('#content #work .plan-group[data-section="root"]');
  const taskGroup = document.querySelector('#content #work .plan-group[data-section="task:example/app:900"]');
  const node10 = rootGroup.querySelector('.plan-node[data-unit="example/app:10"]');
  check(Boolean(node10), "root plan node rendered");
  node10.click();
  await flush();
  const selectedNode = document.querySelector('#content #work .plan-node[data-unit="example/app:10"]');
  const grid = selectedNode.closest(".plan-grid");
  check(Boolean(grid), "root grid exists");
  check(grid.scrollWidth > grid.clientWidth, "plan grid has horizontal overflow");
  grid.scrollLeft = 64;
  window.scrollTo(0, 100);
  await flush();
  selectedNode.focus();
  const savedGridScroll = grid.scrollLeft;
  const savedWindowScroll = window.scrollY;
  const savedView = viewAnchor();
  check(savedGridScroll > 0, "plan grid scroll saved");
  check(savedWindowScroll > 0, "window scroll saved");
  const nodeTitle = selectedNode.getAttribute("title");
  const selectedTitle = document.querySelector("#content #work .plan-selected-title").textContent;
  const beforeDash = dashCalls().length;
  const beforeObserve = observeCalls().length;
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await flush();
  eq(dashCalls().length, beforeDash, "plan language switch sends no dashboard request");
  eq(observeCalls().length, beforeObserve, "plan language switch sends no observe request");
  eq(document.querySelector("#content #work .panel-head h2").textContent, "计划", "plan title translated");
  eq(document.querySelector("#content #work .work-layout").getAttribute("aria-label"), "工作视图的布局", "plan layout label translated");
  check(document.querySelector("#content #work .plan-hint").textContent.includes("每一步"), "plan hint translated");
  check(document.querySelector("#content #work .plan-selected").textContent.includes("清除选择"), "clear selection translated");
  eq(
    Array.from(document.querySelectorAll("#content #work .plan-selected .legend-key")).map((node) => node.textContent),
    ["要先完成", "在等它"],
    "plan relation legend translated",
  );
  check(
    Array.from(document.querySelectorAll("#content #work .plan-column .plan-head h4"))
      .some((node) => node.textContent.includes("可以开工")),
    "plan column title translated",
  );
  check(
    Array.from(document.querySelectorAll("#content #work .plan-column .plan-head h4"))
      .some((node) => node.textContent.includes("第 1 步")),
    "plan step title translated",
  );
  check(
    Array.from(document.querySelectorAll("#content #work .plan-group .task-title"))
      .some((node) => node.textContent === "不属于任务的单元"),
    "root summary translated",
  );
  check(
    Array.from(document.querySelectorAll("#content #work .plan-group .task-title"))
      .some((node) => node.textContent === "Task Nine Hundred"),
    "raw task title preserved",
  );
  eq(document.querySelector('#content #work .plan-group[data-section="root"]').querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "root group stays open");
  eq(document.querySelector('#content #work .plan-group[data-section="task:example/app:900"]').querySelector(".plan-toggle").getAttribute("aria-expanded"), "true", "task group stays open");
  eq(document.querySelector('#content #work .plan-node[data-unit="example/app:10"]').getAttribute("aria-pressed"), "true", "selected node stays pressed");
  check(Boolean(document.querySelector("#content #work .plan-selected")), "selected detail stays visible");
  eq(document.querySelector("#content #work .plan-selected-title").textContent, selectedTitle, "selected raw title kept");
  eq(document.querySelector('#content #work .plan-node[data-unit="example/app:10"]').getAttribute("title"), nodeTitle, "plan node raw hint kept");
  eq(document.activeElement.getAttribute("data-focus-key"), "plan:example/app:10", "plan focus kept after switch");
  eq(document.querySelector('#content #work .plan-node[data-unit="example/app:10"]').closest(".plan-grid").scrollLeft, savedGridScroll, "plan grid scroll kept after switch");
  checkViewKept(savedView, "plan language switch");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await flush();
  eq(dashCalls().length, beforeDash, "plan switch back sends no dashboard request");
  eq(document.querySelector("#content #work .panel-head h2").textContent, "Plan", "plan title switches back");
  eq(document.querySelector("#content #work .plan-clear").textContent, "Clear selection", "clear selection switches back");
  eq(document.querySelector('#content #work .plan-node[data-unit="example/app:10"]').getAttribute("aria-pressed"), "true", "selection stays after switching back");
  controller.stop();
  await flush();
`)
	})
}

const redesignWorkColorHelpers = `
  const cssColor = (value) => {
    const match = /rgba?\(([^)]+)\)/.exec(String(value || ""));
    if (!match) return null;
    const parts = match[1].split(/[,\s\/]+/).filter(Boolean).map(Number);
    if (parts.length < 3 || parts.some((part) => !Number.isFinite(part))) return null;
    return [parts[0], parts[1], parts[2], parts.length > 3 ? parts[3] : 1];
  };
  const linearChannel = (value) => {
    const c = value / 255;
    return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
  };
  const luminance = (color) =>
    0.2126 * linearChannel(color[0]) +
    0.7152 * linearChannel(color[1]) +
    0.0722 * linearChannel(color[2]);
  const contrastRatio = (left, right) => {
    const a = luminance(left);
    const b = luminance(right);
    return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
  };
  const blended = (foreground, background, opacity) => [
    foreground[0] * opacity + background[0] * (1 - opacity),
    foreground[1] * opacity + background[1] * (1 - opacity),
    foreground[2] * opacity + background[2] * (1 - opacity),
    1,
  ];
  const visibleContrast = (foreground, background, opacity) =>
    contrastRatio(blended(foreground, background, opacity === undefined ? 1 : opacity), background);
  const backgroundOf = (node) => {
    for (let current = node; current && current.nodeType === 1; current = current.parentElement) {
      const color = cssColor(window.getComputedStyle(current).backgroundColor);
      if (color && color[3] > 0) return color;
    }
    return cssColor(window.getComputedStyle(document.body).backgroundColor);
  };
  const tokenColor = (name) => {
    const probe = document.createElement("span");
    probe.style.color = "var(" + name + ")";
    document.body.appendChild(probe);
    const color = cssColor(window.getComputedStyle(probe).color);
    probe.remove();
    return color;
  };
  // Text inside a faded ancestor is composited with that ancestor over the
  // background behind it, so the contrast is taken between the composites.
  const textContrast = (node) => {
    const foreground = cssColor(window.getComputedStyle(node).color);
    const background = backgroundOf(node);
    let faded = null;
    for (let current = node; current && current.nodeType === 1; current = current.parentElement) {
      if (parseFloat(window.getComputedStyle(current).opacity) < 1) {
        faded = current;
        break;
      }
    }
    if (!faded) return contrastRatio(foreground, background);
    const opacity = parseFloat(window.getComputedStyle(faded).opacity);
    const behind = backgroundOf(faded.parentElement);
    return contrastRatio(blended(foreground, behind, opacity), blended(background, behind, opacity));
  };
  // Unrelated nodes during a selection are subdued without opacity: the text
  // stays readable and the node still differs from the related ones.
  const checkSubduedSelection = (planRoot, theme) => {
    const node = (id) => planRoot.querySelector('.plan-node[data-unit="example/app:' + id + '"]');
    const unrelated = node(10);
    const related = { selected: node(13), blocker: node(12), dependent: node(14) };
    check(Boolean(unrelated && related.selected && related.blocker && related.dependent), theme + ": relation nodes exist");
    eq(unrelated.getAttribute("data-relation"), "", theme + ": unrelated relation");
    const style = (target) => window.getComputedStyle(target);
    eq(style(unrelated).opacity, "1", theme + ": unrelated node keeps full opacity");
    for (const part of [".plan-node-ref", ".plan-node-title", ".plan-node-meta", ".plan-node-head .muted"]) {
      const target = unrelated.querySelector(part);
      if (!target) continue;
      check(textContrast(target) >= 4.5, theme + ": unrelated " + part + " contrast " + textContrast(target).toFixed(2));
    }
    eq(cssColor(style(unrelated).backgroundColor), tokenColor("--surface-2"), theme + ": unrelated background is --surface-2");
    eq(cssColor(style(unrelated).borderTopColor), tokenColor("--line"), theme + ": unrelated border is the lightest line");
    eq(cssColor(style(unrelated.querySelector(".plan-node-title")).color), tokenColor("--ink-2"), theme + ": unrelated title is --ink-2");
    eq(cssColor(style(unrelated.querySelector(".plan-node-ref")).color), tokenColor("--ink-2"), theme + ": unrelated reference is --ink-2");
    check(Number(style(unrelated.querySelector(".plan-node-head")).fontWeight) <= 400, theme + ": unrelated head is not bold");
    const unrelatedDots = Array.from(planRoot.querySelectorAll('.plan-node[data-relation=""] .plan-node-head .dot'));
    const unrelatedStages = new Set(unrelatedDots.map((dot) => dot.closest(".plan-node").dataset.stage));
    check(
      unrelatedStages.has("ready") && unrelatedStages.has("in-progress") && unrelatedStages.has("in-review") && unrelatedStages.has("other"),
      theme + ": unrelated nodes span several stages: " + Array.from(unrelatedStages).join(","),
    );
    eq(
      Array.from(new Set(unrelatedDots.map((dot) => String(cssColor(style(dot).backgroundColor))))),
      [String(tokenColor("--stage-other"))],
      theme + ": every unrelated status dot is the --stage-other grey",
    );
    eq(
      tokenColor("--stage-other"),
      theme === "dark" ? [107, 116, 128, 1] : [138, 146, 158, 1],
      theme + ": the unrelated dot grey is #8a929e in light and #6b7480 in dark",
    );
    eq(Array.from(new Set(unrelatedDots.map((dot) => style(dot).filter))), ["none"], theme + ": unrelated dots are not filtered");
    for (const [name, target] of Object.entries(related)) {
      check(
        cssColor(style(target).backgroundColor).join() !== cssColor(style(unrelated).backgroundColor).join() ||
          style(target).borderTopStyle !== style(unrelated).borderTopStyle ||
          style(target).boxShadow !== style(unrelated).boxShadow,
        theme + ": " + name + " node box differs from the unrelated node",
      );
      eq(cssColor(style(target.querySelector(".plan-node-title")).color), tokenColor("--ink"), theme + ": " + name + " title keeps --ink");
      check(Number(style(target.querySelector(".plan-node-head")).fontWeight) >= 600, theme + ": " + name + " head stays bold");
      eq(style(target.querySelector(".plan-node-head .dot")).filter, "none", theme + ": " + name + " dot keeps its colour");
    }
    eq(
      [style(related.blocker).borderLeftWidth, cssColor(style(related.blocker).borderLeftColor), cssColor(style(related.blocker).backgroundColor)],
      ["1px", tokenColor("--accent"), tokenColor("--accent-wash")],
      theme + ": blocker has the demo's 1px accent border on the accent wash",
    );
    eq(style(related.dependent).borderTopStyle, "dashed", theme + ": dependent has the dashed border");
    eq(cssColor(style(related.selected).borderTopColor), tokenColor("--accent"), theme + ": selected has the accent border");
    check(/2px/.test(style(related.selected).boxShadow), theme + ": selected has the 2px accent ring");
  };
  // Column heads, status pills and the Other column read at AA contrast, and
  // their colour marks are decorative next to the text.
  const checkBoardContrast = (root, theme) => {
    const columns = Array.from(root.querySelectorAll(".board-column"));
    check(columns.some((column) => column.dataset.stage === "other"), theme + ": Other column present");
    const dotColor = (stage) => {
      const column = columns.find((entry) => entry.dataset.stage === stage);
      return column ? cssColor(window.getComputedStyle(column.querySelector(".board-head .dot")).backgroundColor) : null;
    };
    for (const stage of ["queued", "in-progress", "in-review", "ready", "done", "other"]) {
      eq(dotColor(stage), tokenColor("--stage-" + stage), theme + ": " + stage + " head uses its stage colour");
    }
    const blues = ["in-progress", "in-review", "ready"].map((stage) => luminance(dotColor(stage)));
    check(
      theme === "dark" ? blues[0] < blues[1] && blues[1] < blues[2] : blues[0] > blues[1] && blues[1] > blues[2],
      theme + ": the three blues run " + (theme === "dark" ? "dark to light" : "light to dark") + " across the columns",
    );
    for (const column of columns) {
      const stage = column.dataset.stage;
      for (const part of ["h3", ".count", ".board-note"]) {
        const target = column.querySelector(".board-head " + part);
        if (!target) continue;
        check(textContrast(target) >= 4.5, theme + ": " + stage + " head " + part + " contrast " + textContrast(target).toFixed(2));
      }
      eq(attrOfNode(column.querySelector(".board-head .dot"), "aria-hidden"), "true", theme + ": " + stage + " head dot is decorative");
      const pills = Array.from(column.querySelectorAll(".card .pill"));
      check(column.dataset.empty === "true" || pills.length > 0, theme + ": " + stage + " has status pills");
      for (const pill of pills) {
        check(pill.textContent.trim() !== "", theme + ": " + stage + " pill names its status in text");
        check(textContrast(pill) >= 4.5, theme + ": " + stage + " pill " + pill.textContent + " contrast " + textContrast(pill).toFixed(2));
      }
    }
    // Graphics that carry meaning alone read at 3:1: the focus ring and the meter tick.
    const card = root.querySelector(".board-column .card");
    const accent = tokenColor("--accent");
    for (const [name, background] of [["card", backgroundOf(card)], ["column", backgroundOf(card.parentElement)]]) {
      check(contrastRatio(accent, background) >= 3, theme + ": focus ring colour on the " + name + " " + contrastRatio(accent, background).toFixed(2));
    }
    const tick = root.querySelector(".card .meter-tick");
    check(Boolean(tick), theme + ": a card shows an elapsed meter");
    if (tick) {
      const tickColor = cssColor(window.getComputedStyle(tick).backgroundColor);
      const track = cssColor(window.getComputedStyle(tick.parentElement).backgroundColor);
      check(contrastRatio(tickColor, track) >= 3, theme + ": meter tick on its track " + contrastRatio(tickColor, track).toFixed(2));
      check(contrastRatio(tickColor, backgroundOf(tick.closest(".card"))) >= 3, theme + ": meter tick on the card");
    }
  };
  const renderWorkForMedia = (layout) => {
    const raw = fixtureRaw();
    if (layout === "plan") raw.active.units.push(mkUnit("example/app", 520, "Approved"));
    const model = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
    const workView = work.workView;
    const content = document.getElementById("content");
    content.replaceChildren();
    const renderer = patch.createRenderer({ root: content, document: document, window: window });
    const uiStore = patch.createUiStore();
    if (layout === "plan") {
      uiStore.set("plan:task:root", true);
      uiStore.set("plan:task:example/app:900", true);
      uiStore.set("plan:selected", "example/app:13");
      uiStore.set("pager:plan:root:flight", 100);
    }
    const ctx = {
      model: model,
      view: "work",
      project: "",
      layout: layout,
      ui: uiStore,
      locale: "en",
      lastSeen: 0,
      navigate() {},
      rerender() {},
      refreshNow() { return Promise.resolve(false); },
      ensureTrainDetail() { return Promise.resolve(null); },
    };
    const result = renderer.render(workView, model, ctx);
    check(result.ok, layout + " render for media ok");
    return { content: content, renderer: renderer, workView: workView, model: model, uiStore: uiStore, ctx: ctx };
  };
`

// TestRedesignWorkStatic checks the Work source and style contracts, accessibility, widths, themes and keyboard use.
func TestRedesignWorkStatic(t *testing.T) {
	t.Run("source and shared token contract", func(t *testing.T) {
		workSource := readSharedWebFile(t, "redesign/views/work.js")
		for _, want := range []string{
			`t("Clear selection")`,
			`t("Unusually long (5× usual)")`,
			`t("5× usual")`,
			`t("+{n}"`,
			`"aria-expanded"`, `"aria-controls"`, `"aria-pressed"`,
			`"data-focus-key"`, `scrollKey: "board"`, `"data-render-key"`,
		} {
			if !strings.Contains(workSource, want) {
				t.Errorf("redesign/views/work.js missing %q", want)
			}
		}
		for _, forbidden := range []string{
			"aria-live", "<script", "<style", "style=", "style:", "innerHTML",
			"outerHTML", "insertAdjacentHTML", "localStorage", "sessionStorage",
			"fetch(", "setInterval", "setTimeout", "document.", "window.", "demo-", "data-demo",
		} {
			if strings.Contains(workSource, forbidden) {
				t.Errorf("redesign/views/work.js contains forbidden %q", forbidden)
			}
		}
		css := readSharedWebFile(t, "redesign/style.css")
		index := strings.Index(css, "/* ---- Work ---- */")
		if index < 0 {
			t.Fatal("redesign/style.css has no Work style section")
		}
		workStyle := css[index:]
		for _, want := range []string{
			".board", "overflow-x: auto", ".plan-grid", "min-width: 24px",
			"min-height: 24px", "min-height: 38px", "-webkit-line-clamp: 2",
			"text-overflow: ellipsis", "overflow-wrap: anywhere", "box-shadow: inset 3px 0 0 var(--warn)",
			"var(--accent)", "var(--surface-2)", "@media (forced-colors: active)",
			"CanvasText", "Highlight", "border-left-width: 4px", "border-style: dashed",
		} {
			if !strings.Contains(workStyle, want) {
				t.Errorf("redesign/style.css Work section missing %q", want)
			}
		}
		if match := regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b|\brgba?\(|\bhsla?\(`).FindString(workStyle); match != "" {
			t.Errorf("redesign/style.css Work section has hardcoded color %q", match)
		}
		if strings.Contains(workStyle, "var(--warn-ink)") {
			t.Error("redesign/style.css Work section marks warnings with --warn-ink; the demo uses the amber --warn")
		}
		baseCSS := readSharedWebFile(t, "shared/base.css")
		for _, want := range []string{
			":focus-visible", "outline: 2px solid var(--accent)", "outline-offset: 2px",
			"prefers-reduced-motion: reduce", "forced-colors: active", "[hidden]",
		} {
			if !strings.Contains(baseCSS, want) {
				t.Errorf("shared/base.css missing %q", want)
			}
		}
		tokensCSS := readSharedWebFile(t, "shared/tokens.css")
		for _, want := range []string{"@media (prefers-color-scheme: dark)", "--surface-2", "--ink-2", "--accent"} {
			if !strings.Contains(tokensCSS, want) {
				t.Errorf("shared/tokens.css missing %q", want)
			}
		}
	})

	t.Run("accessibility semantics focus keys and hit targets", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const workView = work.workView;
  const raw = fixtureRaw();
  const model = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const root = document.getElementById("content");
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const makeCtx = (nextUi, layout) => ({
    model: model,
    view: "work",
    project: "",
    layout: layout,
    ui: nextUi,
    locale: "en",
    lastSeen: 0,
    navigate() {},
    rerender() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  });
  const boardUi = patch.createUiStore();
  for (const unit of model.units) boardUi.set("card:" + unit.key, true);
  for (const entry of model.finished) boardUi.set("card:" + entry.key, true);
  for (const stage of ["queued", "in-progress", "in-review", "ready", "done", "other"]) {
    boardUi.set("pager:board:" + stage, 100);
  }
  const boardFirst = renderer.render(workView, model, makeCtx(boardUi, "board"));
  check(boardFirst.ok, "semantics board render ok");
  const audit = (label) => {
    const workRoot = root.querySelector("#work");
    const interactive = Array.from(workRoot.querySelectorAll('button, a[href], [role="button"]'));
    check(interactive.length > 0, label + ": has interactive controls");
    const focusKeys = interactive.map((node) => node.getAttribute("data-focus-key") || "");
    check(focusKeys.every((key) => key !== ""), label + ": every control has a focus key");
    eq(new Set(focusKeys).size, focusKeys.length, label + ": focus keys are unique");
    const ids = Array.from(workRoot.querySelectorAll("[id]")).map((node) => node.id);
    eq(new Set(ids).size, ids.length, label + ": element ids are unique");
    check(workRoot.querySelectorAll("[aria-live]").length === 0, label + ": no aria-live region");
    check(workRoot.querySelectorAll("script, style").length === 0, label + ": no inline script or style elements");
    check(
      Array.from(workRoot.querySelectorAll("*")).every((node) => {
        if (node.hasAttribute("style")) {
          const names = [];
          for (let i = 0; i < node.style.length; i += 1) names.push(node.style.item(i));
          if (!names.every((name) => name.startsWith("--"))) return false;
          if (!node.classList.contains("meter") && !node.classList.contains("progress-seg")) return false;
        }
        return !Array.from(node.attributes).some((attr) => attr.name.toLowerCase().startsWith("on"));
      }),
      label + ": no authored inline styles or event attributes",
    );
    check(workRoot.querySelectorAll("[data-demo], [data-sample], .demo").length === 0, label + ": no demo elements");
    check(
      Array.from(workRoot.querySelectorAll("svg")).every((svg) => svg.getAttribute("aria-hidden") === "true"),
      label + ": decorative icons are aria-hidden",
    );
    // WCAG 2.2 target size: 24x24, or an undersized target whose 24px circle
    // meets no other target and no other undersized target's circle.
    const targets = interactive
      .map((node) => ({ node: node, rect: node.getBoundingClientRect() }))
      .filter((entry) => entry.rect.width > 0 || entry.rect.height > 0);
    const centerOf = (rect) => ({ x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 });
    const circleMeetsRect = (center, rect) => {
      const dx = Math.max(rect.left - center.x, 0, center.x - rect.right);
      const dy = Math.max(rect.top - center.y, 0, center.y - rect.bottom);
      return dx * dx + dy * dy < 12 * 12;
    };
    const undersized = targets.filter((entry) => entry.rect.width < 24 || entry.rect.height < 24);
    for (const entry of undersized) {
      const name = entry.node.getAttribute("data-focus-key") || entry.node.tagName;
      const center = centerOf(entry.rect);
      const blockers = targets.filter((other) => other.node !== entry.node && circleMeetsRect(center, other.rect));
      const crowded = undersized.filter((other) => {
        if (other.node === entry.node) return false;
        const otherCenter = centerOf(other.rect);
        return Math.hypot(otherCenter.x - center.x, otherCenter.y - center.y) < 24;
      });
      check(
        blockers.length === 0 && crowded.length === 0,
        label + ": undersized target " + name + " " + entry.rect.width + "x" + entry.rect.height +
          " has no 24px spacing from " + blockers.concat(crowded).map((other) => other.node.getAttribute("data-focus-key") || other.node.tagName).join(","),
      );
    }
    for (const card of Array.from(workRoot.querySelectorAll(".card-done"))) {
      eq(
        ["role", "tabindex", "aria-expanded", "aria-controls"].map((name) => card.getAttribute(name)),
        [null, null, null, null],
        label + ": done card is not a control for " + card.getAttribute("data-key"),
      );
      eq(card.querySelector(".card-detail"), null, label + ": done card has no detail for " + card.getAttribute("data-key"));
    }
    for (const card of Array.from(workRoot.querySelectorAll(".card:not(.card-done)"))) {
      const rect = card.getBoundingClientRect();
      check(rect.height >= 38, label + ": card visual height >= 38 for " + card.getAttribute("data-key"));
      eq(card.getAttribute("role"), "button", label + ": card role button");
      eq(card.getAttribute("tabindex"), "0", label + ": card focusable");
      const expanded = card.getAttribute("aria-expanded");
      check(expanded === "true" || expanded === "false", label + ": card aria-expanded value");
      const controls = card.getAttribute("aria-controls") || "";
      const detail = controls === "" ? null : workRoot.querySelector("#" + CSS.escape(controls));
      check(Boolean(detail), label + ": card aria-controls resolves for " + card.getAttribute("data-key"));
      check(detail && detail.classList.contains("card-detail"), label + ": card controls its detail");
      check(detail && detail.hidden === (expanded !== "true"), label + ": card expanded matches detail hidden");
    }
    for (const group of Array.from(workRoot.querySelectorAll(".plan-group"))) {
      const toggle = group.querySelector(".plan-toggle");
      const body = group.querySelector(".disclosure-body");
      check(Boolean(toggle && body), label + ": plan group has toggle and body");
      eq(toggle.getAttribute("aria-expanded"), body.hidden ? "false" : "true", label + ": group expanded matches body");
      eq(toggle.getAttribute("aria-controls"), body.id, label + ": group aria-controls id");
      check(body.id !== "", label + ": group body has id");
    }
    for (const node of Array.from(workRoot.querySelectorAll(".plan-node"))) {
      eq(node.getAttribute("type"), "button", label + ": plan node button type");
      check(
        node.getAttribute("aria-pressed") === "true" || node.getAttribute("aria-pressed") === "false",
        label + ": plan node aria-pressed",
      );
      check(
        ["", "selected", "blocker", "dependent"].includes(node.getAttribute("data-relation") || ""),
        label + ": plan node relation value",
      );
    }
    for (const button of Array.from(workRoot.querySelectorAll(".work-layout button"))) {
      check(
        button.getAttribute("aria-pressed") === "true" || button.getAttribute("aria-pressed") === "false",
        label + ": layout aria-pressed",
      );
    }
  };
  audit("board");
  const board = root.querySelector("#work .board");
  eq(window.getComputedStyle(board).overflowX, "auto", "board internal horizontal scroll");
  const cardTitle = root.querySelector("#work .card .card-title");
  eq(window.getComputedStyle(cardTitle).webkitLineClamp, "2", "card title clamps to two lines");
  const cardSession = root.querySelector("#work .card .card-session");
  eq(window.getComputedStyle(cardSession).textOverflow, "ellipsis", "card session truncates");
  eq(root.querySelector("#work .card .project"), null, "cards carry no project badge");
  check(
    window.getComputedStyle(root.querySelector("#work .card .card-text")).overflowWrap === "anywhere",
    "card free text wraps",
  );

  const planUi = patch.createUiStore();
  planUi.set("plan:task:root", true);
  planUi.set("plan:task:example/app:900", true);
  planUi.set("plan:selected", "example/app:13");
  const planResult = renderer.render(workView, model, makeCtx(planUi, "plan"));
  check(planResult.ok, "semantics plan render ok");
  audit("plan");
  eq(window.getComputedStyle(root.querySelector("#work .plan-grid")).overflowX, "auto", "plan grid internal horizontal scroll");
  check(Boolean(root.querySelector("#work .plan-selected")), "selected detail present");
  eq(
    window.getComputedStyle(root.querySelector("#work .plan-node-title")).webkitLineClamp,
    "2",
    "plan node title clamps to two lines",
  )
`)
	})

	t.Run("responsive widths and internal scroll preservation", func(t *testing.T) {
		for _, width := range []int{360, 400, 820, 1100, 1440} {
			t.Run(fmt.Sprintf("%dpx", width), func(t *testing.T) {
				ctx := openRedesignKernelTestPage(t, chromedp.EmulateViewport(int64(width), 900))
				body := fmt.Sprintf(`
  i18n.setLocale("en");
  const width = %d;
  const raw = fixtureRaw();
  const chain = [];
  for (let i = 0; i < 6; i += 1) {
    const depId = i === 0 ? 501 : 800 + i - 1;
    chain.push(mkUnit("example/app", 800 + i, "Created", {
      blocked: [mkDep("example/app", depId)],
    }));
  }
  raw.active.units.push(...chain);
  const model = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const workView = work.workView;
  const content = document.getElementById("content");
  content.replaceChildren();
  const renderer = patch.createRenderer({ root: content, document: document, window: window });
  const makeCtx = (nextModel, nextUi, layout) => ({
    model: nextModel,
    view: "work",
    project: "",
    layout: layout,
    ui: nextUi,
    locale: "en",
    lastSeen: 0,
    navigate() {},
    rerender() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  });
  const noPageOverflow = (label) => check(
    document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1 &&
      document.body.scrollWidth <= document.documentElement.clientWidth + 1,
    label + ": no page horizontal overflow at " + width + " (" +
      document.documentElement.scrollWidth + " > " + document.documentElement.clientWidth + ")",
  );
  const boardUi = patch.createUiStore();
  const first = renderer.render(workView, model, makeCtx(model, boardUi, "board"));
  check(first.ok, "responsive board render ok at " + width);
  noPageOverflow("board");
  const board = content.querySelector("#work .board");
  check(Boolean(board), "board rendered at " + width);
  eq(window.getComputedStyle(board).overflowX, "auto", "board overflow x auto at " + width);
  check(board.scrollWidth > board.clientWidth, "board scrollable at " + width);
  const tops = Array.from(board.querySelectorAll(".board-column"))
    .map((column) => Math.round(column.getBoundingClientRect().top));
  eq(new Set(tops).size, 1, "board columns stay in one row at " + width);
  board.scrollLeft = Math.min(80, board.scrollWidth - board.clientWidth);
  const boardScroll = board.scrollLeft;
  check(boardScroll > 0, "board internal scroll moved at " + width);
  const boardRaw = structuredClone(raw);
  boardRaw.active.units.find((unit) => unit.project === "example/app" && unit.item.id === 10)
    .item.title = "Responsive Board Title";
  const boardModel = modelMod.buildModel(boardRaw, "", {}, { now: NOW_MS });
  const boardRefresh = renderer.render(workView, boardModel, makeCtx(boardModel, boardUi, "board"));
  check(boardRefresh.ok && boardRefresh.changed, "responsive board refresh changed at " + width);
  eq(
    content.querySelector("#work .board").scrollLeft,
    boardScroll,
    "board scroll preserved after refresh at " + width,
  );

  const planUi = patch.createUiStore();
  planUi.set("plan:task:root", true);
  planUi.set("plan:task:example/app:900", true);
  const planFirst = renderer.render(workView, boardModel, makeCtx(boardModel, planUi, "plan"));
  check(planFirst.ok, "responsive plan render ok at " + width);
  noPageOverflow("plan");
  const grid = content.querySelector('#work .plan-group[data-section="root"] .plan-grid');
  check(Boolean(grid), "plan grid rendered at " + width);
  eq(window.getComputedStyle(grid).overflowX, "auto", "plan grid overflow x auto at " + width);
  check(grid.scrollWidth > grid.clientWidth, "plan grid scrollable at " + width);
  grid.scrollLeft = Math.min(80, grid.scrollWidth - grid.clientWidth);
  const gridScroll = grid.scrollLeft;
  check(gridScroll > 0, "plan grid internal scroll moved at " + width);
  const planRaw = structuredClone(boardRaw);
  planRaw.active.units.find((unit) => unit.project === "example/app" && unit.item.id === 10)
    .item.title = "Responsive Plan Title";
  const planModel = modelMod.buildModel(planRaw, "", {}, { now: NOW_MS });
  const planRefresh = renderer.render(workView, planModel, makeCtx(planModel, planUi, "plan"));
  check(planRefresh.ok && planRefresh.changed, "responsive plan refresh changed at " + width);
  eq(
    content.querySelector('#work .plan-group[data-section="root"] .plan-grid').scrollLeft,
    gridScroll,
    "plan grid scroll preserved after refresh at " + width,
  );
`, width)
				evaluateRedesignWorkChecks(t, ctx, body)
			})
		}
	})

	t.Run("themes forced colors and reduced motion", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		redesignWorkEmulateMedia(t, ctx, "prefers-color-scheme", "light")
		evaluateRedesignWorkChecks(t, ctx, redesignWorkColorHelpers+`
  i18n.setLocale("en");
  const state = renderWorkForMedia("board");
  const card = state.content.querySelector('#work .card[data-key="card:example/app:10"]');
  const warnCard = state.content.querySelector('#work .card[data-key="card:example/app:502"]');
  check(Boolean(card && warnCard), "light board cards exist");
  check(!window.matchMedia("(prefers-color-scheme: dark)").matches, "light scheme active");
  const bodyBg = cssColor(window.getComputedStyle(document.body).backgroundColor);
  check(bodyBg && luminance(bodyBg) > 0.7, "light page background");
  const cardBg = cssColor(window.getComputedStyle(card).backgroundColor);
  const titleColor = cssColor(window.getComputedStyle(card.querySelector(".card-text")).color);
  const mutedColor = cssColor(window.getComputedStyle(card.querySelector(".card-session")).color);
  const linkColor = cssColor(window.getComputedStyle(card.querySelector("a.ref")).color);
  check(visibleContrast(titleColor, cardBg) >= 4.5, "light card title contrast");
  check(visibleContrast(mutedColor, cardBg) >= 4.5, "light card muted contrast");
  check(visibleContrast(linkColor, cardBg) >= 4.5, "light card link contrast");
  const warnColor = cssColor(window.getComputedStyle(document.documentElement).getPropertyValue("--warn").trim()
    .replace(/^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i, (_, r, g, b) => "rgb(" + parseInt(r, 16) + ", " + parseInt(g, 16) + ", " + parseInt(b, 16) + ")"));
  const stripeOf = (node) => {
    const shadow = window.getComputedStyle(node).boxShadow;
    return { color: cssColor(shadow), inset: /\binset\b/.test(shadow) && /\b3px 0px 0px\b/.test(shadow), border: window.getComputedStyle(node).borderLeftWidth };
  };
  eq(stripeOf(warnCard), { color: warnColor, inset: true, border: "1px" }, "light warning stripe is a 3px amber inset like the demo");
  check(Boolean(warnCard.querySelector(".pill .icon")), "light warning pill has an icon");
  check(warnCard.textContent.includes("Returned"), "light warning pill has text");
  check(
    state.content.querySelector('#work .card[data-key="card:example/web:503"] .stuck-cue').textContent.includes("5×"),
    "light long cue has text",
  );
  checkBoardContrast(state.content, "light");

  const planState = renderWorkForMedia("plan");
  const planRoot = planState.content.querySelector("#work");
  const selected = planRoot.querySelector('.plan-node[data-unit="example/app:13"]');
  const blocker = planRoot.querySelector('.plan-node[data-unit="example/app:12"]');
  const dependent = planRoot.querySelector('.plan-node[data-unit="example/app:14"]');
  const nonrelated = planRoot.querySelector('.plan-node[data-unit="example/app:10"]');
  const planWarn = planRoot.querySelector('.plan-node[data-unit="example/app:502"]');
  check(Boolean(selected && blocker && dependent && nonrelated && planWarn), "light plan relation nodes exist");
  eq(selected.getAttribute("data-relation"), "selected", "selected relation");
  eq(selected.getAttribute("aria-pressed"), "true", "selected is pressed");
  eq(blocker.getAttribute("data-relation"), "blocker", "blocker relation");
  eq(dependent.getAttribute("data-relation"), "dependent", "dependent relation");
  eq(nonrelated.getAttribute("data-relation"), "", "nonrelated relation");
  eq(stripeOf(planWarn), { color: warnColor, inset: true, border: "1px" }, "plan warning stripe is a 3px amber inset like the demo");
  checkSubduedSelection(planRoot, "light");
  const blockerBg = cssColor(window.getComputedStyle(blocker).backgroundColor);
  const blockerText = cssColor(window.getComputedStyle(blocker.querySelector(".plan-node-title")).color);
  check(visibleContrast(blockerText, blockerBg) >= 4.5, "blocker node contrast");
  eq(planRoot.querySelectorAll(".plan-selected .legend-key").length, 2, "selection legend has two keys");
`)
		redesignWorkEmulateMedia(t, ctx, "prefers-color-scheme", "dark")
		evaluateRedesignWorkChecks(t, ctx, redesignWorkColorHelpers+`
  i18n.setLocale("en");
  const state = renderWorkForMedia("board");
  const card = state.content.querySelector('#work .card[data-key="card:example/app:10"]');
  check(Boolean(card), "dark board card exists");
  check(window.matchMedia("(prefers-color-scheme: dark)").matches, "dark scheme active");
  const bodyBg = cssColor(window.getComputedStyle(document.body).backgroundColor);
  check(bodyBg && luminance(bodyBg) < 0.2, "dark page background");
  const cardBg = cssColor(window.getComputedStyle(card).backgroundColor);
  const titleColor = cssColor(window.getComputedStyle(card.querySelector(".card-text")).color);
  const mutedColor = cssColor(window.getComputedStyle(card.querySelector(".card-session")).color);
  const linkColor = cssColor(window.getComputedStyle(card.querySelector("a.ref")).color);
  check(visibleContrast(titleColor, cardBg) >= 4.5, "dark card title contrast");
  check(visibleContrast(mutedColor, cardBg) >= 4.5, "dark card muted contrast");
  check(visibleContrast(linkColor, cardBg) >= 4.5, "dark card link contrast");
  const board = state.content.querySelector("#work .board");
  check(board.scrollWidth > board.clientWidth, "dark board still scrolls internally");
  checkBoardContrast(state.content, "dark");

  const planState = renderWorkForMedia("plan");
  const planRoot = planState.content.querySelector("#work");
  const selected = planRoot.querySelector('.plan-node[data-unit="example/app:13"]');
  const blocker = planRoot.querySelector('.plan-node[data-unit="example/app:12"]');
  const dependent = planRoot.querySelector('.plan-node[data-unit="example/app:14"]');
  const nonrelated = planRoot.querySelector('.plan-node[data-unit="example/app:10"]');
  check(Boolean(selected && blocker && dependent && nonrelated), "dark plan relation nodes exist");
  checkSubduedSelection(planRoot, "dark");
  const blockerBg = cssColor(window.getComputedStyle(blocker).backgroundColor);
  const blockerText = cssColor(window.getComputedStyle(blocker.querySelector(".plan-node-title")).color);
  check(visibleContrast(blockerText, blockerBg) >= 4.5, "dark blocker node contrast");
  eq(window.getComputedStyle(dependent).borderTopStyle, "dashed", "dark dependent dashed shape");
  check(Boolean(planRoot.querySelector(".plan-selected")), "dark selected detail present");
`)
		redesignWorkEmulateMedia(t, ctx, "forced-colors", "active")
		evaluateRedesignWorkChecks(t, ctx, redesignWorkColorHelpers+`
  i18n.setLocale("en");
  const state = renderWorkForMedia("plan");
  check(window.matchMedia("(forced-colors: active)").matches, "forced colors active");
  const planRoot = state.content.querySelector("#work");
  const selected = planRoot.querySelector('.plan-node[data-unit="example/app:13"]');
  const blocker = planRoot.querySelector('.plan-node[data-unit="example/app:12"]');
  const dependent = planRoot.querySelector('.plan-node[data-unit="example/app:14"]');
  const nonrelated = planRoot.querySelector('.plan-node[data-unit="example/app:10"]');
  const planWarn = planRoot.querySelector('.plan-node[data-unit="example/app:502"]');
  check(Boolean(selected && blocker && dependent && nonrelated && planWarn), "forced plan nodes exist");
  eq(window.getComputedStyle(selected).outlineStyle, "solid", "forced selected outline");
  eq(window.getComputedStyle(selected).outlineWidth, "3px", "forced selected outline width");
  eq(window.getComputedStyle(blocker).borderLeftStyle, "double", "forced blocker border style");
  eq(window.getComputedStyle(blocker).borderLeftWidth, "4px", "forced blocker border width");
  eq(window.getComputedStyle(dependent).borderTopStyle, "dashed", "forced dependent dashed border");
  eq(window.getComputedStyle(nonrelated).opacity, "1", "forced nonrelated stays readable");
  eq(window.getComputedStyle(planWarn).borderLeftWidth, "4px", "forced warning border width");
  const legend = planRoot.querySelectorAll(".plan-selected .legend-key");
  eq(legend.length, 2, "forced selection legend present");
  eq(window.getComputedStyle(legend[0]).borderLeftStyle, "double", "forced blocker legend shape");
  eq(window.getComputedStyle(legend[1]).borderTopStyle, "dashed", "forced dependent legend shape");

  const boardState = renderWorkForMedia("board");
  const warnCard = boardState.content.querySelector('#work .card[data-key="card:example/app:502"]');
  check(Boolean(warnCard), "forced warning card exists");
  eq(window.getComputedStyle(warnCard).borderLeftWidth, "4px", "forced warning card border width");
  eq(window.getComputedStyle(warnCard).borderLeftStyle, "solid", "forced warning card border style");
  check(visibleContrast(
    cssColor(window.getComputedStyle(warnCard.querySelector(".card-text")).color),
    cssColor(window.getComputedStyle(warnCard).backgroundColor),
  ) >= 4.5, "forced card text contrast");
`)
		redesignWorkEmulateMedia(t, ctx, "prefers-reduced-motion", "reduce")
		evaluateRedesignWorkChecks(t, ctx, redesignWorkColorHelpers+`
  i18n.setLocale("en");
  const state = renderWorkForMedia("plan");
  check(window.matchMedia("(prefers-reduced-motion: reduce)").matches, "reduced motion active");
  const icon = state.content.querySelector("#work .plan-toggle > .icon");
  check(Boolean(icon), "plan toggle icon exists");
  const transition = window.getComputedStyle(icon).transitionDuration;
  check(transition.split(",").every((part) => parseFloat(part) === 0), "reduced motion disables transition: " + transition);
  const animation = window.getComputedStyle(icon).animationDuration;
  check(animation.split(",").every((part) => parseFloat(part) === 0), "reduced motion disables animation: " + animation);
  const card = state.renderer && state.content.querySelector("#work .plan-node");
  check(Boolean(card), "reduced motion plan remains rendered");
`)
	})

	t.Run("keyboard tab enter and space interactions", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t, chromedp.EmulateViewport(1000, 900))
		evaluateRedesignWorkChecks(t, ctx, `
  i18n.setLocale("en");
  const raw = fixtureRaw();
  const model = modelMod.buildModel(raw, "", {}, { now: NOW_MS });
  const workView = work.workView;
  const root = document.getElementById("content");
  root.replaceChildren();
  const renderer = patch.createRenderer({ root: root, document: document, window: window });
  const uiStore = patch.createUiStore();
  const page = kernelUi(uiStore, () => renderer.render(workView, ctx.model, ctx));
  const ctx = {
    model: model,
    view: "work",
    project: "",
    layout: "board",
    ui: page.ui,
    locale: "en",
    lastSeen: 0,
    navigate(view, anchor) {
      if (view === "work" && (anchor === "board" || anchor === "plan")) {
        ctx.layout = anchor;
        page.render();
      }
    },
    rerender() { page.render(); },
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  };
  window.__workKeyboard = { root: root, renderer: renderer, workView: workView, model: model, uiStore: uiStore, ctx: ctx };
  const first = page.render();
  check(first.ok, "keyboard setup render ok");
  const card = root.querySelector('#work .card[data-key="card:example/app:10"]');
  check(Boolean(card), "keyboard setup card exists");
  card.focus();
  eq(document.activeElement, card, "keyboard setup focuses card");
`)
		press := func(key string) {
			t.Helper()
			if _, err := chromedp.Run(ctx, chromedp.KeyEvent(key)); err != nil {
				t.Fatalf("pressing %q: %v", key, err)
			}
		}
		focus := func(selector string) {
			t.Helper()
			expr := fmt.Sprintf(
				`(() => { const node = document.querySelector(%s); if (!node) return false; node.focus(); return document.activeElement === node; })()`,
				homepageJSString(selector),
			)
			if !homepageEval[bool](t, ctx, expr) {
				t.Fatalf("failed to focus %s", selector)
			}
		}
		press("\t")
		evaluateRedesignWorkChecks(t, ctx, redesignWorkColorHelpers+`
  const active = document.activeElement;
  eq(active.getAttribute("data-focus-key"), "card-issue:example/app:10", "Tab moves focus to the next Work control");
  check(active.matches(":focus-visible"), "Tab focus matches focus-visible");
  const style = window.getComputedStyle(active);
  eq(style.outlineStyle, "solid", "focus outline style");
  eq(style.outlineWidth, "2px", "focus outline width");
  const outline = cssColor(style.outlineColor);
  const background = cssColor(window.getComputedStyle(active.closest(".card")).backgroundColor);
  check(visibleContrast(outline, background) >= 3, "focus outline contrast");
  const rect = active.getBoundingClientRect();
  check(rect.width >= 24 && rect.height >= 24, "keyboard target is at least 24x24");
`)
		focus(`#content #work .card[data-key="card:example/app:10"]`)
		press("\r")
		evaluateRedesignWorkChecks(t, ctx, `
  const card = document.querySelector('#content #work .card[data-key="card:example/app:10"]');
  eq(card.getAttribute("aria-expanded"), "true", "Enter expands card");
  eq(card.querySelector(".card-detail").hidden, false, "Enter card detail visible");
  check(Boolean(card.querySelector(".card-detail .details")), "Enter card detail built");
`)
		press(" ")
		evaluateRedesignWorkChecks(t, ctx, `
  const card = document.querySelector('#content #work .card[data-key="card:example/app:10"]');
  eq(card.getAttribute("aria-expanded"), "false", "Space collapses card");
  eq(card.querySelector(".card-detail").hidden, true, "Space card detail hidden");
`)
		focus(`#content #work .board-column[data-stage="in-review"] .pager-more`)
		press("\r")
		evaluateRedesignWorkChecks(t, ctx, `
  const column = document.querySelector('#content #work .board-column[data-stage="in-review"]');
  eq(column.querySelectorAll(".card").length, 32, "Enter advances pager");
  eq(window.__workKeyboard.uiStore.get("pager:board:in-review", 0), 32, "Enter pager state stored");
  check(Boolean(column.querySelector(".pager-more")), "pager control remains after Enter");
  eq(document.activeElement.getAttribute("data-focus-key"), "card:example/app:408", "Enter on the pager moves focus to the first revealed card");
`)
		focus(`#content #work .board-column[data-stage="in-review"] .pager-more`)
		press(" ")
		evaluateRedesignWorkChecks(t, ctx, `
  const column = document.querySelector('#content #work .board-column[data-stage="in-review"]');
  eq(column.querySelectorAll(".card").length, 36, "Space finishes pager");
  eq(window.__workKeyboard.uiStore.get("pager:board:in-review", 0), 36, "Space pager state stored");
  eq(column.querySelector(".pager-more"), null, "pager control removed at end");
  eq(document.activeElement.getAttribute("data-focus-key"), "card:example/app:432", "Space on the pager moves focus to the first revealed card");
`)
		focus(`#content #work [data-focus-key="work-mode:plan"]`)
		press("\r")
		evaluateRedesignWorkChecks(t, ctx, `
  const ctx = window.__workKeyboard.ctx;
  eq(ctx.layout, "plan", "Enter switches layout state");
  eq(document.querySelector("#content #work .panel-head h2").textContent, "Plan", "Enter layout title Plan");
  eq(document.querySelector('#content #work [data-focus-key="work-mode:plan"]').getAttribute("aria-pressed"), "true", "Enter layout pressed");
  check(Boolean(document.querySelector("#content #work .plan")), "Enter renders plan");
  eq(document.activeElement.getAttribute("data-focus-key"), "work-mode:plan", "layout switch keeps focus");
`)
		focus(`#content #work [data-focus-key="plan:task:root"]`)
		press("\r")
		evaluateRedesignWorkChecks(t, ctx, `
  const toggle = document.querySelector('#content #work [data-focus-key="plan:task:root"]');
  eq(toggle.getAttribute("aria-expanded"), "true", "Enter opens plan group");
  eq(toggle.closest(".plan-group").querySelector(".disclosure-body").hidden, false, "Enter plan body visible");
  check(Boolean(toggle.closest(".plan-group").querySelector(".plan-grid")), "Enter builds plan grid");
  eq(document.activeElement.getAttribute("data-focus-key"), "plan:task:root", "group keeps focus after Enter");
`)
		press(" ")
		evaluateRedesignWorkChecks(t, ctx, `
  const toggle = document.querySelector('#content #work [data-focus-key="plan:task:root"]');
  eq(toggle.getAttribute("aria-expanded"), "false", "Space closes plan group");
  eq(toggle.closest(".plan-group").querySelector(".disclosure-body").hidden, true, "Space plan body hidden");
`)
		press("\r")
		focus(`#content #work .plan-node[data-unit="example/app:10"]`)
		press("\r")
		evaluateRedesignWorkChecks(t, ctx, `
  const node = document.querySelector('#content #work .plan-node[data-unit="example/app:10"]');
  eq(node.getAttribute("aria-pressed"), "true", "Enter selects plan node");
  check(Boolean(document.querySelector("#content #work .plan-selected")), "Enter shows selected detail");
  eq(document.activeElement.getAttribute("data-focus-key"), "plan:example/app:10", "selection keeps node focus");
`)
		press(" ")
		evaluateRedesignWorkChecks(t, ctx, `
  const node = document.querySelector('#content #work .plan-node[data-unit="example/app:10"]');
  eq(node.getAttribute("aria-pressed"), "false", "Space clears plan node selection");
  eq(document.querySelector("#content #work .plan-selected"), null, "Space removes selected detail");
`)
		press(" ")
		evaluateRedesignWorkChecks(t, ctx, `
  const node = document.querySelector('#content #work .plan-node[data-unit="example/app:10"]');
  eq(node.getAttribute("aria-pressed"), "true", "Space selects plan node");
  check(Boolean(document.querySelector("#content #work .plan-selected")), "Space shows selected detail");
`)
		focus(`#content #work [data-focus-key="plan-clear"]`)
		press("\r")
		evaluateRedesignWorkChecks(t, ctx, `
  const node = document.querySelector('#content #work .plan-node[data-unit="example/app:10"]');
  eq(node.getAttribute("aria-pressed"), "false", "Enter clear button clears selection");
  eq(document.querySelector("#content #work .plan-selected"), null, "Enter clear removes selected detail");
  eq(document.activeElement.getAttribute("data-focus-key"), "plan:example/app:10", "clear returns focus to selected node");
`)
		press(" ")
		evaluateRedesignWorkChecks(t, ctx, `
  const node = document.querySelector('#content #work .plan-node[data-unit="example/app:10"]');
  eq(node.getAttribute("aria-pressed"), "true", "Space reselects plan node");
  check(Boolean(document.querySelector("#content #work .plan-selected")), "Space reselect shows detail");
`)
		focus(`#content #work [data-focus-key="plan-clear"]`)
		press(" ")
		evaluateRedesignWorkChecks(t, ctx, `
  const node = document.querySelector('#content #work .plan-node[data-unit="example/app:10"]');
  eq(node.getAttribute("aria-pressed"), "false", "Space clear button clears selection");
  eq(document.querySelector("#content #work .plan-selected"), null, "Space clear removes selected detail");
`)
		focus(`#content #work [data-focus-key="work-mode:board"]`)
		press(" ")
		evaluateRedesignWorkChecks(t, ctx, `
  const ctx = window.__workKeyboard.ctx;
  eq(ctx.layout, "board", "Space switches back to board");
  eq(document.querySelector("#content #work .panel-head h2").textContent, "Board", "Space layout title Board");
  eq(document.querySelector('#content #work [data-focus-key="work-mode:board"]').getAttribute("aria-pressed"), "true", "Space board pressed");
  check(Boolean(document.querySelector("#content #work .board")), "Space renders board");
  eq(document.activeElement.getAttribute("data-focus-key"), "work-mode:board", "board switch keeps focus");
`)
	})
}
