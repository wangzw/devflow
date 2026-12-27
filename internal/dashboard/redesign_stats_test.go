package dashboard

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type redesignStatsCheckResult struct {
	Failures []string `json:"failures"`
	Checks   int      `json:"checks"`
}

// openRedesignStatsTestPage serves the real entry document with its CSP
// headers, but replaces boot.js so the module test can build the Stats view
// without starting the dashboard controller.
func openRedesignStatsTestPage(t *testing.T) context.Context {
	t.Helper()
	base := serveRedesignTestPage(t, func(req *http.Request, w http.ResponseWriter) bool {
		if req.URL.Path == "/redesign/boot.js" {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = io.WriteString(w, "/* boot disabled for the Stats module test */\n")
			return true
		}
		return false
	})
	ctx := browser.New(t, browser.WithManualTimers())
	if err := chromedp.Do(ctx, installPersistentConsoleErrorCapture(), redesignAddInitScript(redesignCSPCaptureSource)); err != nil {
		t.Fatalf("failed to install Stats page scripts: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("setting Stats test viewport: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to open redesign page for Stats test: %v", err)
	}
	waitAppCondition(t, ctx, `(() => {
		if (document.readyState !== "complete") return false;
		if (!document.getElementById("content")) return false;
		return Boolean(document.querySelector(".skip-link"));
	})()`)
	return ctx
}

func evaluateRedesignStatsChecks(t *testing.T, ctx context.Context, body string) {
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
  const i18n = await import("/shared/i18n.js");
  const statsMod = await import("/redesign/views/stats.js");
  const viewsMod = await import("/redesign/views.js");
  const modelMod = await import("/redesign/model.js");
  const patchMod = await import("/redesign/patch.js");
  const createUiStore = (initial) => {
    const store = patchMod.createUiStore(initial);
    store.set("stats-window", 30);
    return store;
  };
  const patch = { ...patchMod, createUiStore };
  const statsView = statsMod.statsView;
`
	const suffix = `
  return { failures: failures, checks: checks };
})()`
	got := homepageEval[redesignStatsCheckResult](t, ctx, prefix+body+suffix)
	if len(got.Failures) != 0 {
		t.Errorf("stats checks failed (%d of %d):\n%s", len(got.Failures), got.Checks, strings.Join(got.Failures, "\n"))
	}
	if got.Checks == 0 {
		t.Error("stats test evaluated zero checks")
	}
}

// TestRedesignStats checks the content, rules and interactions of the Stats
// view module on the redesigned page.
func TestRedesignStats(t *testing.T) {
	ctx := openRedesignStatsTestPage(t)
	t.Run("WI1 module contracts", func(t *testing.T) {
		evaluateRedesignStatsChecks(t, ctx, `
  const trendDates = (() => {
    const dates = [];
    for (let day = 21; day <= 30; day += 1) dates.push("2026-11-" + String(day).padStart(2, "0"));
    for (let day = 1; day <= 20; day += 1) dates.push("2026-12-" + String(day).padStart(2, "0"));
    return dates;
  })();
  const lastDate = trendDates[trendDates.length - 1];
  const fullEntry = (project, overrides) => ({
    project,
    outcomes: {
      units_landed: 7,
      units_completed: 5,
      work_items_completed: 3,
      tasks_completed: 2,
      trend: trendDates.map((date, index) => ({
        date,
        units_landed: index === trendDates.length - 1 ? 7 : 0,
        units_completed: index === trendDates.length - 1 ? 5 : 0,
        work_items_completed: index === trendDates.length - 1 ? 3 : 0,
        tasks_completed: index === trendDates.length - 1 ? 2 : 0,
      })),
    },
    returned: {
      count: 3,
      trend: trendDates.map((date, index) => ({ date, count: index === trendDates.length - 1 ? 3 : 0 })),
    },
    ci: {
      median_seconds: 120,
      count: 4,
      trend: [{ date: lastDate, median_seconds: 120, count: 4 }],
    },
    tokens: {
      sum: 1300,
      input: 1000,
      output: 200,
      cache_read: 100,
      cache_creation: 0,
      attribution: { attributed: 800, main_sessions: 300, unlinked_subagents: 200 },
      trend: trendDates.map((date, index) => ({
        date,
        sum: index === trendDates.length - 1 ? 1300 : 0,
        input: index === trendDates.length - 1 ? 1000 : 0,
        output: index === trendDates.length - 1 ? 200 : 0,
        cache_read: index === trendDates.length - 1 ? 100 : 0,
        cache_creation: 0,
      })),
    },
    reported_content: { required: 5, missing: 1, mismatched: 0, corrected: 2 },
    phases: [
      {
        kind: "unit",
        name: "approved..boarded",
        from: "approved",
        from_label: "Approved",
        to: "boarded",
        to_label: "Boarded",
        median_seconds: 3600,
        count: 2,
        trend: [{ date: lastDate, median_seconds: 3600, count: 2 }],
      },
      {
        kind: "unit",
        name: "approved..started",
        from: "approved",
        from_label: "Approved",
        to: "started",
        to_label: "In progress",
        median_seconds: 6,
        count: 1,
        trend: [],
      },
      {
        kind: "work-item",
        name: "created..completed",
        from: "created",
        from_label: "Created",
        to: "completed",
        to_label: "Completed",
        median_seconds: 7200,
        count: 1,
        trend: [],
      },
      {
        kind: "task",
        name: "",
        from: "created",
        from_label: "Created",
        to: "completed",
        to_label: "Completed",
        median_seconds: 60,
        count: 1,
        trend: [],
      },
    ],
    ...(overrides || {}),
  });
  const partialEntry = (project) => ({
    project,
    outcomes: { units_landed: 2 },
    returned: { trend: [] },
    ci: { count: 0, median_seconds: null, trend: [] },
    tokens: { trend: [] },
    reported_content: { required: 0, missing: 0, mismatched: 0, corrected: 0 },
    phases: [],
  });
  const rawFixture = (overrides) => ({
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app", "example/web"],
    waiting: [],
    anomalies: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    stats: [fullEntry("example/web"), partialEntry("example/app")],
    ...(overrides || {}),
  });
  const makeModel = (raw) => modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
  let rerenderCalls = 0;
  const makeCtx = (model, store, localeValue) => ({
    model,
    view: "stats",
    project: model.project || "",
    layout: "board",
    ui: store,
    locale: localeValue || i18n.locale(),
    lastSeen: 0,
    rerender() {
      rerenderCalls += 1;
    },
    navigate() {},
    refreshNow() {
      return Promise.resolve(false);
    },
    ensureTrainDetail() {
      return Promise.resolve(null);
    },
  });
  const buildView = (raw, options) => {
    const opts = options || {};
    const store = opts.store || patch.createUiStore();
    const localeValue = opts.locale || i18n.locale();
    const model = opts.model || makeModel(raw);
    const ctx = makeCtx(model, store, localeValue);
    const blocks = statsView.blocks(model, ctx);
    check(Array.isArray(blocks) && blocks.length === 1, "stats blocks returns one descriptor");
    const block = blocks[0];
    check(block && block.key === "stats", "stats block key");
    check(block && typeof block.signature === "string" && block.signature.length > 0, "stats block signature string");
    check(block && typeof block.build === "function", "stats block build function");
    const root = block.build();
    check(root && root.classList && root.classList.contains("stats-view"), "stats build root class");
    check(root && root.isConnected === false, "stats build root is detached");
    return { model, ctx, store, block, root, signature: block.signature };
  };

  eq(statsView.key, "stats", "stats key");
  eq(statsView.label, "Stats", "stats label");
  eq(statsView.badge({ units: [], needs: [] }), null, "stats badge null");
  const registered = viewsMod.VIEWS.find((view) => view.key === "stats");
  check(registered === statsView, "views.js registers statsView");

  const emptyModel = makeModel(rawFixture({ stats: [] }));
  const emptyStore = patch.createUiStore();
  const emptyBlocks = statsView.blocks(emptyModel, makeCtx(emptyModel, emptyStore, "en"));
  const emptyRoot = emptyBlocks[0].build();
  eq(emptyRoot.className, "stats-view", "empty root class");
  eq(emptyRoot.querySelector(".empty") && emptyRoot.querySelector(".empty").textContent, "No statistics yet.", "empty state text");
  check(emptyRoot.querySelector("#stats-projects") === null, "empty has no compare panel");
  check(emptyRoot.querySelector(".stats-project") === null, "empty has no project panel");
  check(emptyRoot.querySelector("details") === null, "empty has no method details");

  const singleRaw = rawFixture({ projects: ["example/app"], stats: [fullEntry("example/app")] });
  const single = buildView(singleRaw, { locale: "en" });
  check(single.model.ctx.single === true, "single fixture ctx.single");
  check(single.root.querySelector("#stats-projects") === null, "single hides compare panel");
  check(single.root.querySelector("h2.stats-title") === null, "single hides project title");
  eq(
    single.root.querySelector(".stats-window") && single.root.querySelector(".stats-window").textContent,
    "Window: 2026-11-21 to 2026-12-20 (last 30 local calendar days)",
    "single window text",
  );
  const singleColumns = single.root.querySelector(".columns.columns-even");
  check(singleColumns !== null, "two-column Stats layout");
  check(singleColumns && singleColumns.querySelector(".column-main > .stats-cycle-time") !== null,
    "left column holds Cycle time");
  check(singleColumns && singleColumns.querySelector(".column-side > .stats-flow-quality") !== null,
    "right column starts with Flow and quality");
  check(singleColumns && singleColumns.querySelector(".column-side > .stats-tokens") !== null,
    "right column holds Token usage");
  const outline = (root) => Array.from(root.querySelectorAll("h1, h2, h3, h4, h5, h6"))
    .map((node) => node.tagName + ":" + (node.firstChild ? node.firstChild.textContent : ""));
  eq(
    outline(single.root),
    ["H2:Cycle time", "H3:Unit", "H3:Work item", "H3:Task", "H2:Flow and quality", "H2:Token usage", "H2:Reported content"],
    "single project heading outline starts at panel h2 and groups at h3",
  );
  const singleKpis = single.root.querySelector(".stats-key-numbers");
  check(singleKpis && singleKpis.parentElement === single.root.querySelector(".stats-project"),
    "key numbers sit directly in the project section");
  check(singleKpis && !singleKpis.closest(".panel"), "key numbers have no panel around them");
  eq(single.root.querySelector(".stats-cycle-time > .panel-head .panel-aside")?.textContent, "open a row for its daily trend",
    "Cycle time aside");
  const singleReported = single.root.querySelector(".reported-content");
  check(singleReported && singleReported.classList.contains("stat-group"), "Reported content is a standalone panel");
  check(singleReported && !singleReported.closest(".stats-flow-quality"), "Reported content is outside Flow and quality");
  eq(
    singleReported && singleReported.querySelector(".reported-content-aside") &&
      singleReported.querySelector(".reported-content-aside").textContent,
    "current snapshot",
    "Reported content current snapshot aside",
  );
  const singlePanel = single.root.querySelector("section.stats-project");
  eq(singlePanel && singlePanel.getAttribute("data-project"), "example/app", "single panel data project");
  const method = single.root.querySelector('details[data-state-key="stats-method:example/app"]');
  check(method !== null, "method details exists");
  if (method) {
    eq(method.open, false, "method default collapsed");
    eq(method.querySelector("summary") && method.querySelector("summary").textContent, "How these numbers are counted", "method summary text");
    method.open = true;
    method.dispatchEvent(new Event("toggle"));
    eq(single.store.get("stats-method:example/app", false), true, "method toggle stores ui");
    const reopened = buildView(singleRaw, { locale: "en", store: single.store });
    const openMethod = reopened.root.querySelector('details[data-state-key="stats-method:example/app"]');
    check(openMethod && openMethod.open === true, "method open persists rebuild");
    const paragraphs = reopened.root.querySelectorAll(".stats-method-text");
    eq(paragraphs.length, 5, "method has five paragraphs");
    check(paragraphs[0] && paragraphs[0].textContent.includes("last 30 local calendar days"), "method first paragraph");
    check(
      paragraphs[2] && paragraphs[2].textContent === "Token usage counts linked agent requests attributed to the project, plus main-session and unlinked subagent tokens of the project's sessions, grouped by local calendar day.",
      "method token usage paragraph uses the three-part wording",
    );
    check(paragraphs[4] && paragraphs[4].textContent.includes("Reported content is the current snapshot"), "method last paragraph");
    check(reopened.signature !== single.signature, "method state affects signature");
  }

  const returnedWindowRaw = rawFixture({
    projects: ["example/app"],
    stats: [
      fullEntry("example/app", {
        outcomes: { units_landed: 1, units_completed: 1, work_items_completed: 0, tasks_completed: 0, trend: [] },
        returned: { count: 1, trend: [{ date: "2026-11-25", count: 0 }, { date: "2026-12-24", count: 1 }] },
        tokens: { sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0, trend: [{ date: "2026-12-30", sum: 0 }] },
      }),
    ],
  });
  const returnedWindow = buildView(returnedWindowRaw, { locale: "en" });
  eq(
    returnedWindow.root.querySelector(".stats-window").textContent,
    "Window: 2026-11-25 to 2026-12-24 (last 30 local calendar days)",
    "window falls back to returned trend",
  );
  const tokenWindowRaw = rawFixture({
    projects: ["example/app"],
    stats: [
      fullEntry("example/app", {
        outcomes: { units_landed: 1, units_completed: 1, work_items_completed: 0, tasks_completed: 0 },
        returned: { count: 0, trend: [] },
        tokens: {
          sum: 0,
          input: 0,
          output: 0,
          cache_read: 0,
          cache_creation: 0,
          trend: [{ date: "2026-12-03", sum: 0 }, { date: "2026-12-01", sum: 0 }],
        },
      }),
    ],
  });
  const tokenWindow = buildView(tokenWindowRaw, { locale: "en" });
  eq(
    tokenWindow.root.querySelector(".stats-window").textContent,
    "Window: 2026-12-01 to 2026-12-03 (last 30 local calendar days)",
    "window uses sorted token trend dates",
  );
  const noWindowRaw = rawFixture({
    projects: ["example/app"],
    stats: [
      fullEntry("example/app", {
        outcomes: { units_landed: 1, units_completed: 1, work_items_completed: 0, tasks_completed: 0 },
        returned: { count: 0, trend: [] },
        tokens: {
          sum: 0,
          input: 0,
          output: 0,
          cache_read: 0,
          cache_creation: 0,
          trend: [{ date: "2026-02-30", sum: 0 }],
        },
      }),
    ],
  });
  const noWindow = buildView(noWindowRaw, { locale: "en" });
  eq(noWindow.root.querySelector(".stats-window").textContent, "Last 30 local calendar days", "no window text");

  const multiRaw = rawFixture();
  const multi = buildView(multiRaw, { locale: "en" });
  check(multi.model.ctx.single === false, "multi fixture ctx.single false");
  const comparePanel = multi.root.querySelector("#stats-projects");
  check(comparePanel !== null, "multi compare panel exists");
  eq(
    comparePanel && comparePanel.querySelector(".panel-head h2") && comparePanel.querySelector(".panel-head h2").firstChild.textContent,
    "Projects",
    "compare panel title",
  );
  eq(comparePanel && comparePanel.querySelector(".count") && comparePanel.querySelector(".count").textContent, "2", "compare panel count");
  eq(
    comparePanel && comparePanel.querySelector(".panel-aside .muted") && comparePanel.querySelector(".panel-aside .muted").textContent,
    "select a project to see its details",
    "compare panel aside",
  );
  const headers = Array.from(comparePanel.querySelectorAll("thead th")).map((node) => node.textContent);
  eq(headers, ["Project", "Units finished", "Returns", "CI duration", "Token usage"], "compare columns");
  const rows = Array.from(comparePanel.querySelectorAll("tbody tr"));
  eq(rows.length, 2, "compare rows");
  eq(rows.map((row) => row.querySelector("button") && row.querySelector("button").textContent), ["example/web", "example/app"], "compare row order");
  eq(rows.map((row) => row.querySelector("button").getAttribute("aria-pressed")), ["true", "false"], "default selection first");
  const webCells = Array.from(rows[0].querySelectorAll("td"));
  eq(
    webCells.map((cell) => cell.querySelector(".compare-value").textContent),
    ["12", "3", "2m", "1,300"],
    "full project compare values",
  );
  const webSparks = webCells.map((cell) => cell.querySelector(".spark"));
  check(
    webSparks[0] && webSparks[0].getAttribute("role") === "img" && webSparks[0].getAttribute("aria-label") === "Units finished per day",
    "units finished compare sparkline",
  );
  check(
    webSparks[1] && webSparks[1].getAttribute("role") === "img" && webSparks[1].getAttribute("aria-label") === "Returns per day",
    "returns compare sparkline",
  );
  check(webSparks[2] === null, "CI duration compare cell has no sparkline");
  check(
    webSparks[3] && webSparks[3].getAttribute("role") === "img" && webSparks[3].getAttribute("aria-label") === "Tokens per day",
    "tokens compare sparkline",
  );
  const appCells = Array.from(rows[1].querySelectorAll("td"));
  eq(
    appCells.map((cell) => cell.querySelector(".compare-value").textContent),
    ["Unavailable", "Unavailable", "None", "Unavailable"],
    "missing field compare cells",
  );
  eq(appCells.map((cell) => cell.querySelector(".spark") !== null), [false, false, false, false], "missing compare cells have no sparkline");
  const multiPanel = multi.root.querySelector("section.stats-project");
  eq(multiPanel && multiPanel.getAttribute("data-project"), "example/web", "default selected project panel");
  eq(multiPanel && multiPanel.querySelector("h2.stats-title") && multiPanel.querySelector("h2.stats-title").textContent, "example/web", "project title");
  eq(
    multiPanel && multiPanel.querySelector(".stats-window") && multiPanel.querySelector(".stats-window").textContent,
    "Window: 2026-11-21 to 2026-12-20 (last 30 local calendar days)",
    "selected project window",
  );

  document.getElementById("content").appendChild(multi.root);
  const beforeSignature = multi.signature;
  const appButton = multi.root.querySelector('[data-focus-key="stats-project:example/app"]');
  check(appButton !== null, "app selection button present");
  const originalFetch = window.fetch;
  let fetchCalls = 0;
  window.fetch = function (...args) {
    fetchCalls += 1;
    return originalFetch.apply(this, args);
  };
  const originalPush = history.pushState;
  const originalReplace = history.replaceState;
  let historyCalls = 0;
  history.pushState = function (...args) {
    historyCalls += 1;
    return originalPush.apply(this, args);
  };
  history.replaceState = function (...args) {
    historyCalls += 1;
    return originalReplace.apply(this, args);
  };
  const hrefBefore = location.href;
  const storageBefore = [];
  for (let index = 0; index < localStorage.length; index += 1) {
    storageBefore.push(localStorage.key(index) + "=" + localStorage.getItem(localStorage.key(index)));
  }
  const rerendersBefore = rerenderCalls;
  try {
    if (appButton) appButton.click();
  } finally {
    window.fetch = originalFetch;
    history.pushState = originalPush;
    history.replaceState = originalReplace;
  }
  eq(multi.store.get("stats-project", ""), "example/app", "row click writes selected project");
  eq(rerenderCalls, rerendersBefore, "row click leaves the render to the kernel's ui.set");
  eq(fetchCalls, 0, "row click does not fetch");
  eq(historyCalls, 0, "row click does not write address history");
  eq(location.href, hrefBefore, "row click keeps address");
  const storageAfter = [];
  for (let index = 0; index < localStorage.length; index += 1) {
    storageAfter.push(localStorage.key(index) + "=" + localStorage.getItem(localStorage.key(index)));
  }
  eq(storageAfter, storageBefore, "row click does not write storage");
  const afterSelect = buildView(multiRaw, { locale: "en", store: multi.store });
  check(afterSelect.signature !== beforeSignature, "selection changes signature");
  const selectedRows = Array.from(afterSelect.root.querySelectorAll(".compare-table tbody tr"));
  eq(selectedRows.map((row) => row.querySelector("button").getAttribute("aria-pressed")), ["false", "true"], "selection persists rebuild");
  const selectedPanel = afterSelect.root.querySelector("section.stats-project");
  eq(selectedPanel && selectedPanel.getAttribute("data-project"), "example/app", "panel switches to selected project");
  eq(selectedPanel && selectedPanel.querySelector("h2.stats-title") && selectedPanel.querySelector("h2.stats-title").textContent, "example/app", "title switches");
  eq(
    selectedPanel && selectedPanel.querySelector(".stats-window") && selectedPanel.querySelector(".stats-window").textContent,
    "Last 30 local calendar days",
    "selected project window fallback",
  );

  const invalidStore = patch.createUiStore({ "stats-project": "ghost/project" });
  const invalid = buildView(multiRaw, { locale: "en", store: invalidStore });
  eq(
    invalid.root.querySelector("section.stats-project") && invalid.root.querySelector("section.stats-project").getAttribute("data-project"),
    "example/web",
    "invalid selection falls back to first",
  );
  eq(invalidStore.get("stats-project", ""), "ghost/project", "invalid selection value is not rewritten");

  const nowA = rawFixture({ projects: ["example/app"], stats: [fullEntry("example/app")], now: "2026-12-20T12:00:00Z" });
  const nowB = rawFixture({ projects: ["example/app"], stats: [fullEntry("example/app")], now: "2026-12-20T12:00:05Z" });
  const sigA = buildView(nowA, { locale: "en" }).signature;
  const sigB = buildView(nowB, { locale: "en" }).signature;
  eq(sigA, sigB, "signature ignores raw now");
  const changedRaw = rawFixture({
    projects: ["example/app"],
    stats: [fullEntry("example/app", { returned: { count: 4, trend: [] } })],
  });
  check(buildView(changedRaw, { locale: "en" }).signature !== sigA, "signature changes with data");
  check(buildView(nowA, { locale: "zh" }).signature !== sigA, "signature changes with locale");
`)
	})

	t.Run("WI2 key numbers", func(t *testing.T) {
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("en");
  const trendDates = (() => {
    const dates = [];
    for (let day = 21; day <= 30; day += 1) dates.push("2026-11-" + String(day).padStart(2, "0"));
    for (let day = 1; day <= 20; day += 1) dates.push("2026-12-" + String(day).padStart(2, "0"));
    return dates;
  })();
  const lastDate = trendDates[trendDates.length - 1];
  const baseEntry = (overrides) => ({
    project: "example/app",
    outcomes: {
      units_landed: 7,
      units_completed: 5,
      work_items_completed: 3,
      tasks_completed: 2,
      trend: trendDates.map((date, index) => ({
        date,
        units_landed: index === trendDates.length - 1 ? 7 : 0,
        units_completed: index === trendDates.length - 1 ? 5 : 0,
        work_items_completed: index === trendDates.length - 1 ? 3 : 0,
        tasks_completed: index === trendDates.length - 1 ? 2 : 0,
      })),
    },
    returned: {
      count: 3,
      trend: trendDates.map((date, index) => ({ date, count: index === trendDates.length - 1 ? 3 : 0 })),
    },
    ci: {
      median_seconds: 120,
      count: 4,
      trend: [{ date: lastDate, median_seconds: 120, count: 4 }],
    },
    tokens: {
      sum: 1300,
      input: 1000,
      output: 200,
      cache_read: 100,
      cache_creation: 0,
      trend: trendDates.map((date, index) => ({
        date,
        sum: index === trendDates.length - 1 ? 1300 : 0,
        input: index === trendDates.length - 1 ? 1000 : 0,
        output: index === trendDates.length - 1 ? 200 : 0,
        cache_read: index === trendDates.length - 1 ? 100 : 0,
        cache_creation: 0,
      })),
    },
    reported_content: { required: 5, missing: 1, mismatched: 0, corrected: 2 },
    phases: [],
    ...(overrides || {}),
  });
  const rawWith = (entryOverrides, rawOverrides) => ({
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    stats: [baseEntry(entryOverrides)],
    ...(rawOverrides || {}),
  });
  const makeModel = (raw) => modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
  const buildRoot = (raw, localeValue) => {
    const store = patch.createUiStore();
    const model = makeModel(raw);
    const ctx = {
      model,
      view: "stats",
      project: model.project || "",
      layout: "board",
      ui: store,
      locale: localeValue || i18n.locale(),
      lastSeen: 0,
      rerender() {},
      navigate() {},
      refreshNow() {
        return Promise.resolve(false);
      },
      ensureTrainDetail() {
        return Promise.resolve(null);
      },
    };
    const blocks = statsView.blocks(model, ctx);
    check(Array.isArray(blocks) && blocks.length === 1, "stats returns one block");
    return blocks[0].build();
  };
  const rootFor = (entryOverrides, rawOverrides) =>
    buildRoot(rawWith(entryOverrides, rawOverrides), i18n.locale());
  const kpiCards = (root) =>
    Array.from(root.querySelectorAll(".stats-key-numbers .kpi")).map((card) => {
      const label = card.querySelector(".kpi-label");
      const value = card.querySelector(".kpi-value");
      const note = card.querySelector(".kpi-note");
      const spark = card.querySelector(".spark");
      return {
        card: card.getAttribute("data-card"),
        label: label ? label.textContent : "",
        value: value ? value.textContent : "",
        note: note ? note.textContent : "",
        spark: spark ? spark.getAttribute("aria-label") : null,
      };
    });

  const fullRoot = rootFor();
  const cards = kpiCards(fullRoot);
  eq(cards.length, 6, "six key number cards");
  eq(
    cards.map((card) => card.card),
    ["units-finished", "work-items-completed", "tasks-completed", "returns", "ci-duration", "tokens"],
    "key number card data-card order",
  );
  eq(
    cards.map((card) => card.label),
    ["Units finished", "Work items completed", "Tasks completed", "Returns", "CI duration", "Token usage"],
    "key number card labels",
  );
  eq(
    cards.map((card) => card.value),
    ["12", "3", "2", "3", "2m", "1,300"],
    "key number card values",
  );
  eq(
    cards.map((card) => card.note),
    [
      "7 landed · 5 completed",
      "last 30 days",
      "last 30 days",
      "on finished units",
      "median of 4 runs",
      "1,300 tokens",
    ],
    "key number card notes",
  );
  eq(
    cards.map((card) => card.spark),
    [
      "Units finished per day",
      "Work items completed per day",
      "Tasks completed per day",
      "Returns per day",
      "CI duration per day",
      "Tokens per day",
    ],
    "key number sparkline labels",
  );

  const largeTokenCards = kpiCards(rootFor({
    tokens: {
      sum: 1234567,
      input: 1,
      output: 2,
      cache_read: 3,
      cache_creation: 4,
      trend: [{ date: lastDate, sum: 1234567, input: 1, output: 2, cache_read: 3, cache_creation: 4 }],
    },
  }));
  eq(largeTokenCards[5].value, "1.2M", "token compact value");
  eq(largeTokenCards[5].note, "1,234,567 tokens", "token exact en-US grouping");

  const missingOutcomes = kpiCards(rootFor({ outcomes: null }));
  eq(
    missingOutcomes.slice(0, 3).map((card) => card.value),
    ["Unavailable", "Unavailable", "Unavailable"],
    "missing outcomes values",
  );
  eq(
    missingOutcomes.slice(0, 3).map((card) => card.spark),
    [null, null, null],
    "missing outcomes sparklines",
  );
  eq(missingOutcomes[0].note, "", "missing outcomes units note");
  eq(
    missingOutcomes.slice(3).map((card) => card.value),
    ["3", "2m", "1,300"],
    "remaining cards stay when outcomes is missing",
  );

  const partiallyMissingOutcomes = kpiCards(rootFor({
    outcomes: {
      units_landed: 2,
      work_items_completed: 1,
      trend: [{ date: lastDate, units_landed: 2, units_completed: 0, work_items_completed: 1, tasks_completed: 0 }],
    },
  }));
  eq(partiallyMissingOutcomes[0].value, "Unavailable", "units finished missing field");
  eq(partiallyMissingOutcomes[0].note, "", "units finished missing field note");
  eq(partiallyMissingOutcomes[0].spark, null, "units finished missing field sparkline");
  eq(partiallyMissingOutcomes[1].value, "1", "work items completed stays available");
  eq(partiallyMissingOutcomes[2].value, "Unavailable", "tasks completed missing field");
  eq(partiallyMissingOutcomes[2].spark, null, "tasks completed missing field sparkline");

  const missingReturns = kpiCards(rootFor({ returned: null }));
  eq(missingReturns[3].value, "Unavailable", "missing returns value");
  eq(missingReturns[3].note, "", "missing returns note");
  eq(missingReturns[3].spark, null, "missing returns sparkline");
  const returnsWithoutCount = kpiCards(rootFor({ returned: { trend: [] } }));
  eq(returnsWithoutCount[3].value, "Unavailable", "returns missing count");
  eq(returnsWithoutCount[3].spark, null, "returns missing count sparkline");

  const missingTokens = kpiCards(rootFor({ tokens: null }));
  eq(missingTokens[5].value, "Unavailable", "missing tokens value");
  eq(missingTokens[5].note, "", "missing tokens note");
  eq(missingTokens[5].spark, null, "missing tokens sparkline");
  const tokensWithoutSum = kpiCards(rootFor({ tokens: { trend: [] } }));
  eq(tokensWithoutSum[5].value, "Unavailable", "tokens missing sum value");
  eq(tokensWithoutSum[5].note, "", "tokens missing sum note");
  eq(tokensWithoutSum[5].spark, null, "tokens missing sum sparkline");

  const missingCI = kpiCards(rootFor({ ci: null }));
  eq(missingCI[4].value, "Unavailable", "missing ci value");
  eq(missingCI[4].note, "", "missing ci note");
  eq(missingCI[4].spark, null, "missing ci sparkline");
  const noCIRecords = kpiCards(rootFor({ ci: { count: 0, median_seconds: null, trend: [] } }));
  eq(noCIRecords[4].value, "None", "ci count zero value");
  eq(noCIRecords[4].note, "No merge train checks in this window", "ci count zero note");
  eq(noCIRecords[4].spark, null, "ci count zero sparkline");
  const noCIMedian = kpiCards(rootFor({
    ci: { count: 4, median_seconds: null, trend: [{ date: lastDate, median_seconds: 120, count: 4 }] },
  }));
  eq(noCIMedian[4].value, "None", "ci missing median value");
  eq(noCIMedian[4].note, "No merge train checks in this window", "ci missing median note");
  eq(noCIMedian[4].spark, null, "ci missing median sparkline");

  const zeroCards = kpiCards(rootFor({
    outcomes: {
      units_landed: 0,
      units_completed: 0,
      work_items_completed: 0,
      tasks_completed: 0,
      trend: trendDates.map((date) => ({
        date,
        units_landed: 0,
        units_completed: 0,
        work_items_completed: 0,
        tasks_completed: 0,
      })),
    },
    returned: { count: 0, trend: trendDates.map((date) => ({ date, count: 0 })) },
    ci: { count: 0, median_seconds: null, trend: [] },
    tokens: {
      sum: 0,
      input: 0,
      output: 0,
      cache_read: 0,
      cache_creation: 0,
      trend: trendDates.map((date) => ({
        date,
        sum: 0,
        input: 0,
        output: 0,
        cache_read: 0,
        cache_creation: 0,
      })),
    },
  }));
  eq(zeroCards[0].value, "0", "zero units value");
  eq(zeroCards[0].note, "0 landed · 0 completed", "zero units note");
  eq(zeroCards[0].spark, "Units finished per day", "zero units sparkline");
  eq(zeroCards[1].value, "0", "zero work items value");
  eq(zeroCards[1].spark, "Work items completed per day", "zero work items sparkline");
  eq(zeroCards[2].value, "0", "zero tasks value");
  eq(zeroCards[2].spark, "Tasks completed per day", "zero tasks sparkline");
  eq(zeroCards[3].value, "0", "zero returns value");
  eq(zeroCards[3].note, "on finished units", "zero returns note");
  eq(zeroCards[3].spark, "Returns per day", "zero returns sparkline");
  eq(zeroCards[4].value, "None", "zero ci value");
  eq(zeroCards[4].note, "No merge train checks in this window", "zero ci note");
  eq(zeroCards[4].spark, null, "zero ci sparkline");
  eq(zeroCards[5].value, "0", "zero tokens value");
  eq(zeroCards[5].note, "0 tokens", "zero tokens note");
  eq(zeroCards[5].spark, "Tokens per day", "zero tokens sparkline");
`)
	})
	t.Run("WI3 cycle time", func(t *testing.T) {
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("en");
  const makeEntry = (phases) => ({
    project: "example/app",
    outcomes: {
      units_landed: 1,
      units_completed: 1,
      work_items_completed: 0,
      tasks_completed: 0,
      trend: [
        { date: "2026-11-21", units_landed: 0, units_completed: 0, work_items_completed: 0, tasks_completed: 0 },
        { date: "2026-12-20", units_landed: 1, units_completed: 1, work_items_completed: 0, tasks_completed: 0 },
      ],
    },
    returned: { count: 0, trend: [] },
    ci: { count: 0, median_seconds: null, trend: [] },
    tokens: { sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0, trend: [] },
    reported_content: { required: 0, missing: 0, mismatched: 0, corrected: 0 },
    phases,
  });
  const makeRaw = (phases, overrides) => ({
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    stats: [makeEntry(phases)],
    ...(overrides || {}),
  });
  const buildStats = (raw, store, localeValue) => {
    const model = modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
    const ctx = {
      model,
      view: "stats",
      project: model.project || "",
      layout: "board",
      ui: store,
      locale: localeValue || i18n.locale(),
      lastSeen: 0,
      rerender() {},
      navigate() {},
      refreshNow() { return Promise.resolve(false); },
      ensureTrainDetail() { return Promise.resolve(null); },
    };
    const block = statsView.blocks(model, ctx)[0];
    return { root: block.build(), store, signature: block.signature };
  };
  const phaseFixture = [
    { kind: "unit", name: "approved..boarded", from: "approved", from_label: "Approved", to: "boarded", to_label: "Boarded", median_seconds: 7200, count: 2, trend: [{ date: "2026-12-19", median_seconds: 3300, count: 1 }, { date: "2026-12-20", median_seconds: 7200, count: 2 }] },
    { kind: "unit", name: "approved..started", from: "approved", from_label: "Approved", to: "started", to_label: "In progress", median_seconds: 3600, count: 3, trend: [{ date: "2026-12-20", median_seconds: 3600, count: 3 }] },
    { kind: "unit", name: "approved..archived", from: "approved", from_label: "Approved", to: "archived", to_label: "Completed", median_seconds: 3600, count: 1, trend: [] },
    { kind: "unit", name: "approved..accepted", from: "approved", from_label: "Approved", to: "accepted", to_label: "Returned", median_seconds: 3600, count: 1, trend: [{ date: "2026-12-20", median_seconds: null, count: 0 }] },
    { kind: "unit", name: "", from: "boarded", from_label: "Boarded", to: "landed", to_label: "Landed", median_seconds: 900, count: 1, trend: [{ date: "2026-12-18", median_seconds: 900, count: 1 }] },
    { kind: "unit", name: "", from: "queued", from_label: "Created", to: "", to_label: "", median_seconds: 600, count: 1, trend: [] },
    { kind: "unit", name: "", from: "", from_label: "", to: "", to_label: "", median_seconds: 300, count: 1, trend: [] },
    { kind: "unit", name: "", from: "boarded", from_label: "Boarded", to: "landed", to_label: "Landed", median_seconds: 480, count: 1, trend: [] },
    { kind: "work-item", name: "created..completed", from: "created", from_label: "Created", to: "completed", to_label: "Completed", median_seconds: 7200, count: 2, trend: [{ date: "2026-12-20", median_seconds: 7200, count: 2 }] },
    { kind: "task", name: "created..completed", from: "created", from_label: "Created", to: "completed", to_label: "Completed", median_seconds: 7200, count: 1, trend: [] },
    { kind: "zeta", name: "a..b", from: "a", from_label: "", to: "b", to_label: "", median_seconds: 100, count: 1, trend: [] },
    { kind: "alpha", name: "a..b", from: "a", from_label: "", to: "b", to_label: "", median_seconds: 50, count: 1, trend: [] },
  ];
  const windowDays = [];
  for (let day = 21; day <= 30; day += 1) windowDays.push("2026-11-" + day);
  for (let day = 1; day <= 20; day += 1) windowDays.push("2026-12-" + String(day).padStart(2, "0"));
  const durationRows = (recordedRows) =>
    windowDays.map((date) => recordedRows.find((row) => row[0] === date) || [date, "None", "None", "None"]);
  const full = buildStats(makeRaw(phaseFixture), patch.createUiStore(), "en");
  const root = full.root;
  // A disclosure answers a toggle only while it is in the document.
  document.getElementById("content").replaceChildren(root);
  const groupTitles =Array.from(root.querySelectorAll(".stats-cycle-time .phase-group-title")).map((node) => node.firstChild.textContent);
  eq(groupTitles, ["Unit", "Work item", "Task", "alpha", "zeta"], "phase group order");
  const unitTitle = root.querySelector('.stats-cycle-time .phase-group[data-kind="unit"] > h3.group-title');
  check(unitTitle !== null, "phase group title is one h3.group-title");
  eq(unitTitle && unitTitle.querySelector(".count") && unitTitle.querySelector(".count").textContent, "8", "phase group count is a .count badge inside the title");
  eq(unitTitle && unitTitle.querySelector(".muted") && unitTitle.querySelector(".muted").textContent,
    "median time per transition, longest first", "phase group note sits inside the title");
  const phaseRows = Array.from(root.querySelectorAll(".stats-cycle-time details.phase-row"));
  eq(phaseRows.length, 12, "one row per phase transition");
  const stateKeys = phaseRows.map((row) => row.getAttribute("data-state-key"));
  eq(new Set(stateKeys).size, 12, "phase state keys unique");
  eq(
    stateKeys.slice(0, 8),
    [
      "stats-phase:example/app:unit:approved..boarded",
      "stats-phase:example/app:unit:approved..started",
      "stats-phase:example/app:unit:approved..accepted",
      "stats-phase:example/app:unit:approved..archived",
      "stats-phase:example/app:unit:boarded..landed",
      "stats-phase:example/app:unit:queued:5",
      "stats-phase:example/app:unit:boarded..landed:2",
      "stats-phase:example/app:unit:6",
    ],
    "unit group sort and fallback keys",
  );
  eq(
    phaseRows.slice(0, 8).map((row) => row.querySelector(".phase-name").textContent),
    [
      "Approved → Boarded",
      "Approved → In progress",
      "Approved → Returned",
      "Approved → Completed",
      "Boarded → Landed",
      "Created",
      "Boarded → Landed",
      "Unit",
    ],
    "phase full labels",
  );
  eq(
    phaseRows.slice(0, 8).map((row) => row.querySelector(".phase-median").textContent),
    ["2h", "1h", "1h", "1h", "15m", "10m", "8m", "5m"],
    "phase medians",
  );
  eq(
    phaseRows.slice(0, 8).map((row) => row.querySelector(".phase-count").textContent),
    ["2×", "3×", "1×", "1×", "1×", "1×", "1×", "1×"],
    "phase counts",
  );
  eq(
    phaseRows.map((row) => row.querySelector(".phase-name").textContent).slice(8),
    ["Created → Completed", "Created → Completed", "a → b", "a → b"],
    "phase rows across kinds",
  );
  eq(
    phaseRows.slice(0, 8).map((row) => row.querySelector(".spark").getAttribute("aria-label")),
    [
      "Daily median for Approved → Boarded",
      "Daily median for Approved → In progress",
      "Daily median for Approved → Returned",
      "Daily median for Approved → Completed",
      "Daily median for Boarded → Landed",
      "Daily median for Created",
      "Daily median for Boarded → Landed",
      "Daily median for 6",
    ],
    "phase sparkline labels",
  );
  const rowFor = (key) => root.querySelector('details.phase-row[data-state-key="' + key + '"]');
  const expectedFills = {
    "stats-phase:example/app:unit:approved..boarded": "100.0%",
    "stats-phase:example/app:unit:approved..started": "50.0%",
    "stats-phase:example/app:unit:approved..accepted": "50.0%",
    "stats-phase:example/app:unit:approved..archived": "50.0%",
    "stats-phase:example/app:unit:boarded..landed": "12.5%",
    "stats-phase:example/app:unit:queued:5": "8.3%",
    "stats-phase:example/app:unit:boarded..landed:2": "6.7%",
    "stats-phase:example/app:unit:6": "4.2%",
    "stats-phase:example/app:work-item:created..completed": "100.0%",
    "stats-phase:example/app:task:created..completed": "100.0%",
    "stats-phase:example/app:alpha:a..b": "100.0%",
    "stats-phase:example/app:zeta:a..b": "100.0%",
  };
  for (const [key, fill] of Object.entries(expectedFills)) {
    const row = rowFor(key);
    const bar = row ? row.querySelector(".phase-bar") : null;
    check(bar !== null, "phase bar exists for " + key);
    if (bar) {
      eq(bar.getAttribute("aria-hidden"), "true", "phase bar hidden from a11y for " + key);
      eq(bar.style.getPropertyValue("--fill"), fill, "phase bar fill for " + key);
    }
  }
  check(phaseRows.every((row) => row.open === false), "phase rows default collapsed");
  check(
    phaseRows.every((row) => row.querySelector(".disclosure-body").children.length === 0),
    "collapsed phase row bodies stay lazy",
  );
  eq(root.querySelectorAll(".stats-cycle-time .stat-chart").length, 0, "collapsed rows render no charts");
  eq(root.querySelector(".phase-trends-empty"), null, "valid trends suppress no-trends message");

  const firstKey = "stats-phase:example/app:unit:approved..boarded";
  const first = rowFor(firstKey);
  first.open = true;
  first.dispatchEvent(new Event("toggle"));
  eq(full.store.get(firstKey, false), true, "phase toggle writes ui");
  const chart = first.querySelector(".stat-chart");
  check(chart !== null, "expanded row builds a chart");
  if (chart) {
    const chartKey = "chart:example/app:phase:unit:approved..boarded";
    eq(chart.getAttribute("data-chart-key"), chartKey, "phase chart key");
    eq(chart.querySelector(".chart-title"), null, "phase chart omits duplicate name title");
    eq(chart.querySelector(".chart-current").textContent, "2h median · 12-20", "phase chart concise caption");
    const plot = chart.querySelector(".chart-plot");
    const plotLabel = plot.getAttribute("aria-label") || "";
    const phaseLabel = "Approved → Boarded, Median duration, 2026-11-21 to 2026-12-20. 2 days. Use the arrow keys to read values.";
    eq(plotLabel, phaseLabel, "phase plot aria label names title and unit once, in the demo's form");
    eq(chart.querySelectorAll("rect.chart-hit[data-point]").length, 2, "phase chart points");
    const table = chart.querySelector("details.trend-details");
    check(table !== null, "phase data table exists");
    if (table) {
      eq(
        table.querySelector("summary").getAttribute("aria-label"),
        "Data table: Approved → Boarded · Date range: 2026-11-21 to 2026-12-20",
        "phase table summary aria label carries no chart key",
      );
      eq(table.querySelector("caption").textContent,
        "Approved → Boarded · Date range: 2026-11-21 to 2026-12-20", "phase table caption carries range");
      eq(
        Array.from(table.querySelectorAll("thead th")).map((node) => node.textContent),
        ["Date", "Median", "Median (seconds)", "Count"],
        "phase table headers",
      );
      eq(
        Array.from(table.querySelectorAll("tbody tr")).map((tr) => Array.from(tr.querySelectorAll("td")).map((td) => td.textContent)),
        durationRows([
          ["2026-12-19", "55m", "3300", "1"],
          ["2026-12-20", "2h", "7200", "2"],
        ]),
        "phase table rows list every window day",
      );
    }
  }

  const emptyKey = "stats-phase:example/app:unit:approved..archived";
  const emptyRow = rowFor(emptyKey);
  emptyRow.open = true;
  emptyRow.dispatchEvent(new Event("toggle"));
  const emptyChart = emptyRow.querySelector(".stat-chart");
  check(emptyChart !== null, "empty-trend row still builds chart shell");
  if (emptyChart) {
    eq(emptyChart.querySelector(".chart-current").textContent, "No records", "empty phase caption reads No records as the demo");
    eq(emptyChart.querySelector(".chart-empty"), null, "empty phase lays no message over the plot");
    eq(Array.from(emptyChart.querySelectorAll(".chart-tick")).map((node) => node.textContent), ["1s"], "empty phase draws only the top tick");
    eq(emptyChart.querySelector(".chart-plot").getAttribute("aria-label"), "Approved → Completed, Median duration, 2026-11-21 to 2026-12-20. No records", "empty phase aria label");
    const emptyTable = emptyChart.querySelector("details.trend-details");
    eq(emptyTable.querySelectorAll("tbody tr").length, 0, "empty phase table has no rows");
  }
  const allNullKey = "stats-phase:example/app:unit:approved..accepted";
  const allNullRow = rowFor(allNullKey);
  allNullRow.open = true;
  allNullRow.dispatchEvent(new Event("toggle"));
  const allNullChart = allNullRow.querySelector(".stat-chart");
  eq(allNullChart.querySelector(".chart-current").textContent, "No records", "all-null phase caption");
  eq(allNullChart.querySelector(".chart-empty"), null, "all-null phase lays no message over the plot");
  eq(
    Array.from(allNullChart.querySelectorAll("tbody tr")).map((tr) => Array.from(tr.querySelectorAll("td")).map((td) => td.textContent)),
    durationRows([["2026-12-20", "None", "None", "0"]]),
    "all-null phase table keeps the explicit null day among the window days",
  );

  const isoStore = patch.createUiStore();
  const isoInitial = buildStats(makeRaw(phaseFixture), isoStore, "en");
  document.getElementById("content").replaceChildren(isoInitial.root);
  const isoFirst = isoInitial.root.querySelector('details[data-state-key="' + firstKey + '"]');
  isoFirst.open = true;
  isoFirst.dispatchEvent(new Event("toggle"));
  const isoOpen = buildStats(makeRaw(phaseFixture), isoStore, "en");
  const isoOpenRow = isoOpen.root.querySelector('details[data-state-key="' + firstKey + '"]');
  check(isoOpenRow.open === true, "open phase row persists rebuild");
  check(isoOpenRow.querySelector(".stat-chart") !== null, "open phase chart persists rebuild");
  check(isoOpen.signature !== isoInitial.signature, "phase open state changes signature");
  document.getElementById("content").replaceChildren(isoOpen.root);
  isoOpenRow.open = false;
  isoOpenRow.dispatchEvent(new Event("toggle"));
  eq(isoStore.get(firstKey, false), false, "closing phase row writes ui false");
  const isoClosed = buildStats(makeRaw(phaseFixture), isoStore, "en");
  const isoClosedRow = isoClosed.root.querySelector('details[data-state-key="' + firstKey + '"]');
  check(isoClosedRow.open === false, "closed phase row stays closed on rebuild");
  eq(isoClosedRow.querySelector(".stat-chart"), null, "closed phase row drops chart");
  eq(isoClosed.signature, isoInitial.signature, "closed phase state restores signature");

  const missingRoot = buildStats(makeRaw(undefined), patch.createUiStore(), "en").root;
  eq(missingRoot.querySelector(".stats-cycle-time .phase-none").textContent, "Unavailable", "missing phases message");
  eq(missingRoot.querySelectorAll(".stats-cycle-time .phase-row").length, 0, "missing phases has no rows");
  const emptyPhasesRoot = buildStats(makeRaw([]), patch.createUiStore(), "en").root;
  eq(emptyPhasesRoot.querySelector(".stats-cycle-time .phase-none").textContent, "No phase durations in this window.", "empty phases message");
  eq(emptyPhasesRoot.querySelectorAll(".stats-cycle-time .phase-row").length, 0, "empty phases has no rows");
  const noTrendPhases = [
    { kind: "unit", name: "created..completed", from: "created", from_label: "Created", to: "completed", to_label: "Completed", median_seconds: 60, count: 1, trend: [] },
    { kind: "task", name: "created..completed", from: "created", from_label: "Created", to: "completed", to_label: "Completed", median_seconds: 30, count: 1, trend: [{ date: "2026-12-20", median_seconds: null, count: 0 }] },
  ];
  const noTrendRoot = buildStats(makeRaw(noTrendPhases), patch.createUiStore(), "en").root;
  eq(noTrendRoot.querySelector(".phase-trends-empty"), null, "no extra line after Cycle time when no phase has a trend");
  eq(noTrendRoot.querySelector(".stats-cycle-time .phase-groups").lastElementChild.classList.contains("phase-group"), true,
    "Cycle time ends with its last group");
  eq(noTrendRoot.querySelectorAll(".phase-row").length, 2, "no-trend phases still list rows");

  const zeroPhaseKey = "stats-phase:example/app:unit:zero..done";
  const zeroPhaseStore = patch.createUiStore(new Map([[zeroPhaseKey, true]]));
  const zeroPhaseRoot = buildStats(makeRaw([
    { kind: "unit", name: "zero..done", from: "zero", from_label: "Queued", to: "done", to_label: "Done", median_seconds: 0, count: 2, trend: [{ date: "2026-12-20", median_seconds: 0, count: 2 }] },
  ]), zeroPhaseStore, "en").root;
  const zeroPhaseChart = zeroPhaseRoot.querySelector('details[data-state-key="' + zeroPhaseKey + '"] .stat-chart');
  check(zeroPhaseChart !== null, "zero-duration phase chart exists");
  if (zeroPhaseChart) {
    eq(zeroPhaseChart.querySelector(".chart-current").textContent, "0s median · 12-20", "zero-duration phase concise caption");
    eq(zeroPhaseChart.querySelector(".chart-empty"), null, "zero-duration phase keeps data baseline");
    check(zeroPhaseChart.querySelector(".chart-baseline") !== null, "zero-duration phase draws baseline");
    eq(zeroPhaseChart.querySelectorAll("rect.chart-hit[data-point]").length, 1, "zero-duration phase draws one point");
    eq(zeroPhaseChart.querySelector("rect.chart-hit[data-point]").getAttribute("data-value"), "0", "zero-duration phase point value");
    eq(
      Array.from(zeroPhaseChart.querySelectorAll("tbody tr")).map((tr) => Array.from(tr.querySelectorAll("td")).map((td) => td.textContent)),
      durationRows([["2026-12-20", "0s", "0", "2"]]),
      "zero-duration phase table rows",
    );
    eq(zeroPhaseChart.querySelector(".chart-plot").getAttribute("aria-label"), "Queued → Done, Median duration, 2026-11-21 to 2026-12-20. 1 days. Use the arrow keys to read values.",
      "zero-duration phase aria counts the zero day as data");
  }
`)
	})

	t.Run("WI3 keyboard", func(t *testing.T) {
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("en");
  const raw = {
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    stats: [{
      project: "example/app",
      outcomes: {
        units_landed: 1,
        units_completed: 1,
        work_items_completed: 0,
        tasks_completed: 0,
        trend: [{ date: "2026-12-20", units_landed: 1, units_completed: 1, work_items_completed: 0, tasks_completed: 0 }],
      },
      returned: { count: 0, trend: [] },
      ci: { count: 0, median_seconds: null, trend: [] },
      tokens: { sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0, trend: [] },
      reported_content: { required: 0, missing: 0, mismatched: 0, corrected: 0 },
      phases: [
        { kind: "unit", name: "a..b", from: "a", from_label: "Created", to: "b", to_label: "Completed", median_seconds: 120, count: 1, trend: [{ date: "2026-12-20", median_seconds: 120, count: 1 }] },
        { kind: "unit", name: "b..c", from: "b", from_label: "Completed", to: "c", to_label: "Landed", median_seconds: 60, count: 1, trend: [{ date: "2026-12-20", median_seconds: 60, count: 1 }] },
      ],
    }],
  };
  const model = modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
  const store = patch.createUiStore();
  const ctx = {
    model,
    view: "stats",
    project: model.project || "",
    layout: "board",
    ui: store,
    locale: i18n.locale(),
    lastSeen: 0,
    rerender() {},
    navigate() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  };
  const root = statsView.blocks(model, ctx)[0].build();
  document.getElementById("content").appendChild(root);
  globalThis.__statsWi3Keyboard = { root, store };
  const rows = Array.from(root.querySelectorAll("details.phase-row"));
  eq(rows.length, 2, "keyboard fixture rows");
  const firstSummary = rows[0].querySelector("summary");
  firstSummary.focus();
  check(document.activeElement === firstSummary, "first phase summary focusable");
`)
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
			t.Fatalf("pressing Enter on phase row: %v", err)
		}
		waitAppCondition(t, ctx, `(() => {
			const state = globalThis.__statsWi3Keyboard;
			if (!state) return false;
			const row = state.root.querySelector('details[data-state-key="stats-phase:example/app:unit:a..b"]');
			return Boolean(row && row.open && state.store.get("stats-phase:example/app:unit:a..b", false) === true && row.querySelector(".stat-chart"));
		})()`)
		evaluateRedesignStatsChecks(t, ctx, `
  const state = globalThis.__statsWi3Keyboard;
  const first = state.root.querySelector('details[data-state-key="stats-phase:example/app:unit:a..b"]');
  check(first.open, "Enter opens phase row");
  check(first.querySelector(".stat-chart") !== null, "Enter builds phase chart");
  eq(state.store.get("stats-phase:example/app:unit:a..b", false), true, "Enter stores phase ui state");
  const second = state.root.querySelector('details[data-state-key="stats-phase:example/app:unit:b..c"]');
  const secondSummary = second.querySelector("summary");
  secondSummary.focus();
  check(document.activeElement === secondSummary, "second phase summary focusable");
`)
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent(" ")); err != nil {
			t.Fatalf("pressing Space on phase row: %v", err)
		}
		waitAppCondition(t, ctx, `(() => {
			const state = globalThis.__statsWi3Keyboard;
			if (!state) return false;
			const row = state.root.querySelector('details[data-state-key="stats-phase:example/app:unit:b..c"]');
			return Boolean(row && row.open && state.store.get("stats-phase:example/app:unit:b..c", false) === true && row.querySelector(".stat-chart"));
		})()`)
		evaluateRedesignStatsChecks(t, ctx, `
  const state = globalThis.__statsWi3Keyboard;
  const second = state.root.querySelector('details[data-state-key="stats-phase:example/app:unit:b..c"]');
  check(second.open, "Space opens phase row");
  check(second.querySelector(".stat-chart") !== null, "Space builds phase chart");
  eq(state.store.get("stats-phase:example/app:unit:b..c", false), true, "Space stores phase ui state");
  document.getElementById("content").replaceChildren();
  delete globalThis.__statsWi3Keyboard;
`)
	})
	t.Run("WI4 flow and quality", func(t *testing.T) {
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("en");
  const baseEntry = (overrides) => ({
    project: "example/app",
    outcomes: {
      units_landed: 12345,
      units_completed: 8,
      work_items_completed: 4,
      tasks_completed: 3,
      trend: [
        { date: "2026-11-21", units_landed: 2, units_completed: 1, work_items_completed: 0, tasks_completed: 0 },
        { date: "2026-12-20", units_landed: 12345, units_completed: 8, work_items_completed: 4, tasks_completed: 3 },
      ],
    },
    returned: {
      count: 5,
      trend: [
        { date: "2026-11-21", count: 0 },
        { date: "2026-12-20", count: 5 },
      ],
    },
    ci: {
      median_seconds: 120,
      count: 4,
      trend: [
        { date: "2026-11-21", median_seconds: 900, count: 2 },
        { date: "2026-12-20", median_seconds: 120, count: 4 },
      ],
    },
    tokens: { sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0, trend: [] },
    reported_content: { required: 40, missing: 3, mismatched: 1, corrected: 5 },
    phases: [],
    ...(overrides || {}),
  });
  const makeRaw = (entryOverrides) => ({
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    stats: [baseEntry(entryOverrides)],
  });
  const buildStats = (entryOverrides, localeValue) => {
    const raw = makeRaw(entryOverrides);
    const model = modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
    const store = patch.createUiStore();
    const ctx = {
      model,
      view: "stats",
      project: model.project || "",
      layout: "board",
      ui: store,
      locale: localeValue || i18n.locale(),
      lastSeen: 0,
      rerender() {},
      navigate() {},
      refreshNow() { return Promise.resolve(false); },
      ensureTrainDetail() { return Promise.resolve(null); },
    };
    return statsView.blocks(model, ctx)[0].build();
  };
  const keyFor = (root, key) => root.querySelector('[data-chart-key="' + key + '"]');
  const tableRows = (table) => Array.from(table.querySelectorAll("tbody tr")).map((tr) =>
    Array.from(tr.querySelectorAll("td")).map((td) => td.textContent));
  const tableHeaders = (table) => Array.from(table.querySelectorAll("thead th")).map((th) => th.textContent);
  const reportedValues = (root) => Array.from(
    root.querySelectorAll(".reported-content dd.reported-content-value"),
  ).map((node) => ({ field: node.getAttribute("data-field"), text: node.textContent }));
  const reportedLabels = (root) => Array.from(
    root.querySelectorAll(".reported-content .reported-content-values dt"),
  ).map((node) => node.textContent);
  const windowDays = [];
  for (let day = 21; day <= 30; day += 1) windowDays.push("2026-11-" + day);
  for (let day = 1; day <= 20; day += 1) windowDays.push("2026-12-" + String(day).padStart(2, "0"));
  const durationRows = (recordedRows) =>
    windowDays.map((date) => recordedRows.find((row) => row[0] === date) || [date, "None", "None", "None"]);

  const fullRoot = buildStats();
  const expectedCharts = [
    { key: "chart:example/app:outcomes:units_landed", type: "outcomes", title: "Units landed", unit: "Count per day", line: "12,345 per day · 12-20", headers: ["Date", "Count"], rows: [["2026-11-21", "2"], ["2026-12-20", "12,345"]] },
    { key: "chart:example/app:outcomes:units_completed", type: "outcomes", title: "Units completed", unit: "Count per day", line: "8 per day · 12-20", headers: ["Date", "Count"], rows: [["2026-11-21", "1"], ["2026-12-20", "8"]] },
    { key: "chart:example/app:outcomes:work_items_completed", type: "outcomes", title: "Work items completed", unit: "Count per day", line: "4 per day · 12-20", headers: ["Date", "Count"], rows: [["2026-11-21", "0"], ["2026-12-20", "4"]] },
    { key: "chart:example/app:outcomes:tasks_completed", type: "outcomes", title: "Tasks completed", unit: "Count per day", line: "3 per day · 12-20", headers: ["Date", "Count"], rows: [["2026-11-21", "0"], ["2026-12-20", "3"]] },
    { key: "chart:example/app:returned", type: "returned", title: "Returns", unit: "Returns per day", line: "5 per day · 12-20", headers: ["Date", "Returns"], rows: [["2026-11-21", "0"], ["2026-12-20", "5"]] },
    { key: "chart:example/app:ci", type: "ci", title: "CI duration", unit: "Median duration", line: "2m median · 12-20", headers: ["Date", "Median", "Median (seconds)", "Runs"], rows: durationRows([["2026-11-21", "15m", "900", "2"], ["2026-12-20", "2m", "120", "4"]]) },
  ];
  const flowCharts = Array.from(fullRoot.querySelectorAll(".stats-flow-quality .stat-chart"));
  eq(
    flowCharts.map((chart) => chart.getAttribute("data-chart-key")),
    expectedCharts.map((chart) => chart.key),
    "flow chart keys and order",
  );
  for (const want of expectedCharts) {
    const chart = keyFor(fullRoot, want.key);
    check(chart !== null, "flow chart exists for " + want.key);
    if (!chart) continue;
    eq(chart.querySelector(".chart-title").textContent, want.title, "flow chart title " + want.key);
    eq(chart.querySelector(".chart-current").textContent, want.line, "flow chart concise caption " + want.key);
    const plot = chart.querySelector(".chart-plot");
    const plotLabel = plot.getAttribute("aria-label") || "";
    eq(plotLabel, want.title + ", " + want.unit + ", 2026-11-21 to 2026-12-20. 2 days. Use the arrow keys to read values.",
      "flow plot aria label names title and unit once " + want.key);
    check(chart.querySelectorAll(".chart-baseline").length > 0, "flow chart zero baseline " + want.key);
    const table = chart.querySelector("details.trend-details");
    check(table !== null, "flow table exists " + want.key);
    if (table) {
      const tableCaption = want.title + " · Date range: 2026-11-21 to 2026-12-20";
      eq(table.querySelector("caption").textContent, tableCaption, "flow table caption carries range " + want.key);
      eq(tableHeaders(table), want.headers, "flow table headers " + want.key);
      eq(tableRows(table), want.rows, "flow table rows " + want.key);
    }
  }

  const reported = fullRoot.querySelector(".column-side > .reported-content");
  check(reported !== null, "reported content exists as a column-side panel");
  check(fullRoot.querySelector(".stats-flow-quality .reported-content") === null,
    "reported content is not embedded in flow and quality");
  if (reported) {
    eq(reported.querySelector(":scope > .panel-head > h2").textContent, "Reported content", "reported content heading");
    eq(reported.querySelector(".reported-content-aside").textContent, "current snapshot", "reported content aside");
    eq(reported.querySelectorAll("dl.kpis.kpis-compact > .kpi").length, 4, "reported content four compact cards");
    eq(reportedLabels(fullRoot), ["Required", "Missing", "Mismatched", "Corrected"], "reported content labels");
    eq(
      reportedValues(fullRoot),
      [
        { field: "required", text: "40" },
        { field: "missing", text: "3" },
        { field: "mismatched", text: "1" },
        { field: "corrected", text: "5" },
      ],
      "reported content values",
    );
    eq(reported.querySelectorAll("svg, canvas, .stat-chart, .chart").length, 0, "reported content has no charts");
  }

  const missingOutcomesRoot = buildStats({ outcomes: null });
  for (const field of ["units_landed", "units_completed", "work_items_completed", "tasks_completed"]) {
    const key = "chart:example/app:outcomes:" + field;
    const chart = keyFor(missingOutcomesRoot, key);
    check(chart !== null, "missing outcomes chart exists " + field);
    if (chart) {
      eq(chart.querySelector(".chart-current").textContent, "Unavailable", "missing outcomes current " + field);
      eq(chart.querySelector(".chart-empty").textContent, "Unavailable", "missing outcomes empty " + field);
      eq(chart.querySelectorAll(".chart-bar").length, 0, "missing outcomes draws no bars " + field);
      const table = chart.querySelector("details.trend-details");
      eq(tableRows(table).length, 0, "missing outcomes table rows " + field);
    }
  }
  eq(missingOutcomesRoot.querySelectorAll(".stats-flow-quality .stat-chart").length, 6, "missing outcomes keeps unavailable shells");

  const partialOutcomesRoot = buildStats({
    outcomes: {
      units_landed: 5,
      trend: [
        { date: "2026-11-21", units_landed: 1, units_completed: 2, work_items_completed: 3, tasks_completed: 4 },
        { date: "2026-12-20", units_landed: 5, units_completed: 6, work_items_completed: 7, tasks_completed: 8 },
      ],
    },
  });
  eq(keyFor(partialOutcomesRoot, "chart:example/app:outcomes:units_landed").querySelector(".chart-current").textContent, "5 per day · 12-20", "partial outcomes available field");
  for (const field of ["units_completed", "work_items_completed", "tasks_completed"]) {
    const chart = keyFor(partialOutcomesRoot, "chart:example/app:outcomes:" + field);
    eq(chart.querySelector(".chart-current").textContent, "Unavailable", "partial outcomes missing field current " + field);
    eq(chart.querySelector(".chart-empty").textContent, "Unavailable", "partial outcomes missing field empty " + field);
  }
  const missingOutcomeTrendRoot = buildStats({
    outcomes: { units_landed: 1, units_completed: 1, work_items_completed: 1, tasks_completed: 1 },
  });
  for (const field of ["units_landed", "units_completed", "work_items_completed", "tasks_completed"]) {
    const chart = keyFor(missingOutcomeTrendRoot, "chart:example/app:outcomes:" + field);
    eq(chart.querySelector(".chart-current").textContent, "Unavailable", "missing outcome trend current " + field);
    eq(chart.querySelector(".chart-empty").textContent, "Unavailable", "missing outcome trend empty " + field);
  }
  eq(keyFor(missingOutcomesRoot, "chart:example/app:outcomes:units_landed").querySelector(".chart-plot").getAttribute("aria-label"),
    "Units landed, Count per day, 2026-11-21 to 2026-12-20. Unavailable", "unavailable chart aria label names title, unit and date range once");
  const noWindowRoot = buildStats({ outcomes: null, returned: null });
  eq(noWindowRoot.querySelector(".stats-window").textContent, "Last 30 local calendar days", "no trend of outcomes, returns or tokens leaves no window");
  eq(keyFor(noWindowRoot, "chart:example/app:outcomes:units_landed").querySelector(".chart-plot").getAttribute("aria-label"),
    "Units landed, Count per day. Unavailable", "unavailable chart aria label without a window has no date range");
  eq(keyFor(noWindowRoot, "chart:example/app:ci").querySelector(".chart-plot").getAttribute("aria-label"),
    "CI duration, Median duration. 2 days. Use the arrow keys to read values.", "chart aria label without a window has no date range");

  const emptyOutcomeTrendRoot = buildStats({
    outcomes: { units_landed: 0, units_completed: 0, work_items_completed: 0, tasks_completed: 0, trend: [] },
  });
  for (const field of ["units_landed", "units_completed", "work_items_completed", "tasks_completed"]) {
    eq(keyFor(emptyOutcomeTrendRoot, "chart:example/app:outcomes:" + field), null, "empty outcome trend draws no completion chart " + field);
  }
  eq(Array.from(emptyOutcomeTrendRoot.querySelectorAll(".stats-flow-quality .stat-chart")).map((chart) => chart.getAttribute("data-chart-key")),
    ["chart:example/app:returned", "chart:example/app:ci"], "empty outcome trend keeps the returns and CI charts");
  eq(emptyOutcomeTrendRoot.querySelector(".stats-flow-quality .empty"), null, "remaining charts need no empty message");

  const missingReturnedRoot = buildStats({ returned: null });
  const missingReturned = keyFor(missingReturnedRoot, "chart:example/app:returned");
  eq(missingReturned.querySelector(".chart-current").textContent, "Unavailable", "missing returned current");
  eq(missingReturned.querySelector(".chart-empty").textContent, "Unavailable", "missing returned empty");
  eq(tableRows(missingReturned.querySelector("details.trend-details")).length, 0, "missing returned table rows");
  const missingReturnedTrendRoot = buildStats({ returned: { count: 2 } });
  eq(keyFor(missingReturnedTrendRoot, "chart:example/app:returned").querySelector(".chart-empty").textContent, "Unavailable", "missing returned trend empty");

  const missingCIRoot = buildStats({ ci: null });
  eq(keyFor(missingCIRoot, "chart:example/app:ci"), null, "missing ci renders no ci chart");
  eq(missingCIRoot.querySelectorAll(".stats-flow-quality .stat-chart").length, 5, "missing ci keeps five column charts");
  const missingCIUnavailable = missingCIRoot.querySelector(".stats-flow-quality .flow-unavailable");
  check(missingCIUnavailable !== null && missingCIUnavailable.textContent === "Unavailable", "missing ci placeholder message");
  check(missingCIUnavailable && missingCIUnavailable.classList.contains("chart-empty"), "missing ci placeholder is chart empty text");
  const zeroCIRoot = buildStats({ ci: { count: 0, median_seconds: null, trend: [] } });
  eq(keyFor(zeroCIRoot, "chart:example/app:ci"), null, "zero ci records render no ci chart");
  eq(zeroCIRoot.querySelectorAll(".stats-flow-quality .stat-chart").length, 5, "zero ci keeps five column charts");
  const noMedianCIRoot = buildStats({ ci: { count: 4, median_seconds: null, trend: [{ date: "2026-12-20", median_seconds: 120, count: 4 }] } });
  eq(keyFor(noMedianCIRoot, "chart:example/app:ci"), null, "missing ci median renders no ci chart");
  const noTrendCIRoot = buildStats({ ci: { count: 2, median_seconds: 60, trend: [] } });
  const noTrendCI = keyFor(noTrendCIRoot, "chart:example/app:ci");
  check(noTrendCI !== null, "no-trend ci chart exists");
  if (noTrendCI) {
    eq(noTrendCI.querySelector(".chart-current").textContent, "No records", "no-trend ci caption reads No records");
    eq(noTrendCI.querySelector(".chart-empty"), null, "no-trend ci lays no message over the plot");
    eq(tableRows(noTrendCI.querySelector("details.trend-details")).length, 0, "no-trend ci table rows");
    eq(noTrendCI.querySelector(".chart-plot").getAttribute("aria-label"), "CI duration, Median duration, 2026-11-21 to 2026-12-20. No records", "no-trend ci aria");
    check(!noTrendCIRoot.querySelector(".stats-flow-quality").textContent.includes("No merge train checks in this window"),
      "No merge train checks in this window stays on the key number card");
  }
  const zeroDurationCI = buildStats({ ci: { count: 2, median_seconds: 0, trend: [{ date: "2026-12-20", median_seconds: 0, count: 2 }] } });
  const zeroCILine = keyFor(zeroDurationCI, "chart:example/app:ci");
  check(zeroCILine !== null, "zero-duration ci chart exists");
  if (zeroCILine) {
    eq(zeroCILine.querySelector(".chart-current").textContent, "0s median · 12-20", "zero-duration ci concise caption");
    eq(zeroCILine.querySelector(".chart-empty"), null, "zero-duration ci keeps data baseline");
    check(zeroCILine.querySelector(".chart-baseline") !== null, "zero-duration ci draws baseline");
    eq(zeroCILine.querySelectorAll("rect.chart-hit[data-point]").length, 1, "zero-duration ci draws one point");
    eq(zeroCILine.querySelector("rect.chart-hit[data-point]").getAttribute("data-value"), "0", "zero-duration ci point value");
    eq(tableRows(zeroCILine.querySelector("details.trend-details")), durationRows([["2026-12-20", "0s", "0", "2"]]), "zero-duration ci table rows");
    eq(zeroCILine.querySelector(".chart-plot").getAttribute("aria-label"), "CI duration, Median duration, 2026-11-21 to 2026-12-20. 1 days. Use the arrow keys to read values.",
      "zero-duration ci aria counts the zero day as data");
    check(zeroDurationCI.querySelector('.kpi[data-card="ci-duration"] .kpi-note').textContent === "median of 2 runs", "zero-duration ci KPI note stays records");
  }

  const zeroTrend = (fields) => [
    { date: "2026-11-21", ...Object.fromEntries(fields.map((field) => [field, 0])) },
    { date: "2026-12-20", ...Object.fromEntries(fields.map((field) => [field, 0])) },
  ];
  const zeroRoot = buildStats({
    outcomes: {
      units_landed: 0,
      units_completed: 0,
      work_items_completed: 0,
      tasks_completed: 0,
      trend: zeroTrend(["units_landed", "units_completed", "work_items_completed", "tasks_completed"]),
    },
    returned: { count: 0, trend: zeroTrend(["count"]) },
    ci: { count: 0, median_seconds: null, trend: [] },
    reported_content: { required: 0, missing: 0, mismatched: 0, corrected: 0 },
  });
  const zeroCases = [
    { key: "chart:example/app:outcomes:units_landed", label: "Units landed, Count per day", headers: ["Date", "Count"] },
    { key: "chart:example/app:outcomes:units_completed", label: "Units completed, Count per day", headers: ["Date", "Count"] },
    { key: "chart:example/app:outcomes:work_items_completed", label: "Work items completed, Count per day", headers: ["Date", "Count"] },
    { key: "chart:example/app:outcomes:tasks_completed", label: "Tasks completed, Count per day", headers: ["Date", "Count"] },
    { key: "chart:example/app:returned", label: "Returns, Returns per day", headers: ["Date", "Returns"] },
  ];
  for (const want of zeroCases) {
    const chart = keyFor(zeroRoot, want.key);
    check(chart !== null, "zero chart exists " + want.key);
    if (!chart) continue;
    eq(chart.querySelector(".chart-current").textContent, "0 per day · 12-20", "zero chart concise caption " + want.key);
    eq(chart.querySelector(".chart-empty"), null, "all-zero chart lays no empty-state sentence over the plot " + want.key);
    eq(chart.querySelectorAll(".chart-bar").length, 0, "all-zero chart draws no bars " + want.key);
    eq(chart.querySelectorAll("rect.chart-hit[data-point]").length, 2, "all-zero chart keeps its days readable " + want.key);
    eq(chart.querySelector(".chart-plot").getAttribute("aria-label"), want.label + ", 2026-11-21 to 2026-12-20. 2 days. Use the arrow keys to read values.",
      "all-zero chart aria label " + want.key);
    check(chart.querySelector(".chart-baseline") !== null, "zero chart baseline " + want.key);
    const table = chart.querySelector("details.trend-details");
    eq(tableHeaders(table), want.headers, "zero chart headers " + want.key);
    eq(tableRows(table), [["2026-11-21", "0"], ["2026-12-20", "0"]], "zero chart rows " + want.key);
  }
  eq(zeroRoot.querySelectorAll(".stats-flow-quality .stat-chart").length, 5, "zero fixture renders five charts");
  eq(reportedValues(zeroRoot), [
    { field: "required", text: "0" },
    { field: "missing", text: "0" },
    { field: "mismatched", text: "0" },
    { field: "corrected", text: "0" },
  ], "zero reported content values");
  eq(zeroRoot.querySelectorAll(".reported-content svg, .reported-content canvas, .reported-content .stat-chart, .reported-content .chart").length, 0, "zero reported content has no charts");

  const missingReportedRoot = buildStats({ reported_content: null });
  eq(reportedValues(missingReportedRoot), [
    { field: "required", text: "Unavailable" },
    { field: "missing", text: "Unavailable" },
    { field: "mismatched", text: "Unavailable" },
    { field: "corrected", text: "Unavailable" },
  ], "missing reported content values");
  const partialReportedRoot = buildStats({ reported_content: { required: 2, missing: 0 } });
  eq(reportedValues(partialReportedRoot), [
    { field: "required", text: "2" },
    { field: "missing", text: "0" },
    { field: "mismatched", text: "Unavailable" },
    { field: "corrected", text: "Unavailable" },
  ], "partial reported content values");
`)
	})

	t.Run("sparse daily trends sit at their calendar days", func(t *testing.T) {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
			t.Fatalf("setting Stats viewport 1400: %v", err)
		}
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("en");
  const days = [];
  for (let day = 1; day <= 30; day += 1) days.push("2026-12-" + String(day).padStart(2, "0"));
  const recorded = ["2026-12-01", "2026-12-02", "2026-12-24"];
  const raw = {
    now: "2026-12-30T12:00:00Z",
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    stats: [{
      project: "example/app",
      outcomes: {
        units_landed: 3,
        units_completed: 0,
        work_items_completed: 0,
        tasks_completed: 0,
        trend: days.map((date) => ({
          date,
          units_landed: recorded.includes(date) ? 1 : 0,
          units_completed: 0,
          work_items_completed: 0,
          tasks_completed: 0,
        })),
      },
      returned: { count: 0, trend: days.map((date) => ({ date, count: 0 })) },
      ci: {
        median_seconds: 600,
        count: 6,
        trend: [
          { date: "2026-12-01", median_seconds: 300, count: 2 },
          { date: "2026-12-02", median_seconds: 600, count: 2 },
          { date: "2026-12-24", median_seconds: 900, count: 2 },
        ],
      },
      tokens: {
        sum: 0,
        input: 0,
        output: 0,
        cache_read: 0,
        cache_creation: 0,
        trend: days.map((date) => ({ date, sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0 })),
      },
      reported_content: { required: 0, missing: 0, mismatched: 0, corrected: 0 },
      phases: [],
    }],
  };
  const model = modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-30T12:00:00Z") });
  const viewCtx = {
    model,
    view: "stats",
    project: model.project || "",
    layout: "board",
    ui: patch.createUiStore(),
    locale: "en",
    lastSeen: 0,
    rerender() {},
    navigate() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  };
  const root = statsView.blocks(model, viewCtx)[0].build();
  document.getElementById("content").replaceChildren(root);
  eq(root.querySelector(".stats-window").textContent, "Window: 2026-12-01 to 2026-12-30 (last 30 local calendar days)",
    "the sparse fixture keeps the 30-day window of the dense series");

  const chart = root.querySelector('[data-chart-key="chart:example/app:ci"]');
  const plot = chart.querySelector(".chart-plot");
  const frame = plot.querySelector("svg.chart-svg").getBoundingClientRect();
  check(frame.width > 200, "the CI plot has a measurable width: " + frame.width);
  const slot = (date) => (Number(date.slice(8)) - 0.5) / 30;
  const hits = Array.from(plot.querySelectorAll("rect.chart-hit[data-point]"));
  eq(hits.map((node) => node.getAttribute("data-date")), recorded, "one point per recorded day and none for the other days");
  const placed = hits.map((node) => {
    const box = node.getBoundingClientRect();
    return (box.left + box.width / 2 - frame.left) / frame.width;
  });
  check(placed.length === 3 && placed.every((value, index) => Math.abs(value - slot(recorded[index])) <= 0.01),
    "the points sit at days 1, 2 and 24 of the 30-day plot: got " + JSON.stringify(placed.map((value) => Number(value.toFixed(3)))) +
      ", want " + JSON.stringify(recorded.map((date) => Number(slot(date).toFixed(3)))));

  const readouts = ["2026-12-01: 5m, 2 runs", "2026-12-02: 10m, 2 runs", "2026-12-24: 15m, 2 runs"];
  recorded.forEach((date, index) => {
    plot.dispatchEvent(new PointerEvent("pointermove", {
      bubbles: true,
      clientX: frame.left + slot(date) * frame.width,
      clientY: frame.top + frame.height / 2,
    }));
    eq(Array.from(plot.querySelectorAll('[data-point][data-active="true"]')).map((node) => node.getAttribute("data-date")), [date],
      "pointing at " + date + " activates that day");
    eq(plot.querySelector(".chart-readout").textContent, readouts[index], "pointing at " + date + " reads its own date and value");
  });
  plot.dispatchEvent(new PointerEvent("pointerleave", { bubbles: true }));

  const rows = Array.from(chart.querySelectorAll("details.trend-details tbody tr"))
    .map((tr) => Array.from(tr.querySelectorAll("td")).map((td) => td.textContent));
  eq(rows.map((row) => row[0]), days, "the Data table lists every day of the window");
  eq(rows.find((row) => row[0] === "2026-12-03") || null, ["2026-12-03", "None", "None", "None"],
    "the Data table reads a day without a record as None");
  document.getElementById("content").replaceChildren();
`)
	})

	t.Run("WI5 token usage", func(t *testing.T) {
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("en");
  const tokenDates = (() => {
    const dates = [];
    for (let day = 21; day <= 30; day += 1) dates.push("2026-11-" + String(day).padStart(2, "0"));
    for (let day = 1; day <= 20; day += 1) dates.push("2026-12-" + String(day).padStart(2, "0"));
    return dates;
  })();
  const tokenRows = [
    { sum: 50000, input: 25000, output: 8000, cache_read: 12000, cache_creation: 5000 },
    { sum: 60000, input: 30000, output: 10000, cache_read: 15000, cache_creation: 5000 },
    { sum: 10000, input: 5000, output: 2000, cache_read: 3000, cache_creation: 0 },
  ];
  const fullTokenTrend = tokenDates.map((date, index) => {
    if (index < tokenDates.length - tokenRows.length) {
      return { date, sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0 };
    }
    return { date, ...tokenRows[index - (tokenDates.length - tokenRows.length)] };
  });
  const zeroTokenTrend = tokenDates.map((date) => ({
    date, sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0,
  }));
  const baseEntry = (overrides) => ({
    project: "example/app",
    outcomes: { units_landed: 0, units_completed: 0, work_items_completed: 0, tasks_completed: 0, trend: [] },
    returned: { count: 0, trend: [] },
    ci: { count: 0, median_seconds: null, trend: [] },
    tokens: {
      sum: 120000,
      input: 60000,
      output: 20000,
      cache_read: 30000,
      cache_creation: 10000,
      attribution: { attributed: 60000, main_sessions: 45000, unlinked_subagents: 15000 },
      trend: fullTokenTrend,
    },
    reported_content: { required: 0, missing: 0, mismatched: 0, corrected: 0 },
    phases: [],
    ...(overrides || {}),
  });
  const buildStats = (entryOverrides, localeValue) => {
    const raw = {
      now: "2026-12-20T12:00:00Z",
      projects: ["example/app"],
      waiting: [],
      anomalies: [],
      finished: [],
      decisions: [],
      sessions: [],
      active: { tasks: [], units: [] },
      stats: [baseEntry(entryOverrides)],
    };
    const model = modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
    const store = patch.createUiStore();
    const ctx = {
      model,
      view: "stats",
      project: model.project || "",
      layout: "board",
      ui: store,
      locale: localeValue || i18n.locale(),
      lastSeen: 0,
      rerender() {},
      navigate() {},
      refreshNow() { return Promise.resolve(false); },
      ensureTrainDetail() { return Promise.resolve(null); },
    };
    return statsView.blocks(model, ctx)[0].build();
  };
  const keyFor = (root, key) => root.querySelector('[data-chart-key="' + key + '"]');
  const headers = (table) => Array.from(table.querySelectorAll("thead th")).map((th) => th.textContent);
  const rows = (table) => Array.from(table.querySelectorAll("tbody tr")).map((tr) =>
    Array.from(tr.querySelectorAll("td")).map((td) => td.textContent));
  const classBars = (chart) => Array.from(chart.querySelectorAll(".meter-row")).map((row) => ({
    label: row.querySelector(".meter-label") ? row.querySelector(".meter-label").textContent : "",
    display: row.querySelector(".meter-value") ? row.querySelector(".meter-value").textContent : "",
    share: row.querySelector(".meter-share") ? row.querySelector(".meter-share").textContent : "",
    fill: row.querySelector(".meter-bar") ? row.querySelector(".meter-bar").style.getPropertyValue("--fill") : "",
    tooltip: row.getAttribute("data-tooltip") || "",
    value: row.getAttribute("data-value") || "",
  }));
  const attributionItems = (root) => Array.from(root.querySelectorAll(".stats-tokens dl.token-attribution > .kpi")).map((item) => {
    const value = item.querySelector(".kpi-value");
    return {
      label: item.querySelector(".kpi-label") ? item.querySelector(".kpi-label").textContent : "",
      value: value ? value.textContent : "",
      title: value ? value.getAttribute("title") : null,
      note: item.querySelector(".kpi-note") ? item.querySelector(".kpi-note").textContent : "",
    };
  });

  const fullRoot = buildStats();
  const tokenCharts = Array.from(fullRoot.querySelectorAll(".stats-tokens .stat-chart"));
  eq(tokenCharts.map((chart) => chart.getAttribute("data-chart-key")), ["chart:example/app:tokens", "chart:example/app:token-classes"], "token chart keys and order");
  const attributionRow = fullRoot.querySelector(".stats-tokens dl.kpis.kpis-compact.token-attribution");
  check(attributionRow !== null, "token attribution row exists");
  check(
    attributionRow && attributionRow.nextElementSibling && attributionRow.nextElementSibling.classList.contains("token-charts"),
    "token attribution row sits above the token charts",
  );
  check(
    attributionRow && !attributionRow.classList.contains("stat-chart") && attributionRow.querySelectorAll(".meter-row").length === 0,
    "token attribution row is not a chart or meter row",
  );
  eq(
    attributionItems(fullRoot),
    [
      { label: "Attributed", value: "60.0K", title: "60,000 tokens", note: "50.0%" },
      { label: "Main sessions", value: "45.0K", title: "45,000 tokens", note: "37.5%" },
      { label: "Unlinked subagents", value: "15.0K", title: "15,000 tokens", note: "12.5%" },
    ],
    "token attribution labels, compact values, exact titles and shares in fixed order",
  );
  const daily = keyFor(fullRoot, "chart:example/app:tokens");
  check(daily !== null, "token daily chart exists");
  if (daily) {
    eq(daily.querySelector(".chart-title").textContent, "Token usage by day", "token daily title");
    eq(daily.querySelector(".chart-current").textContent, "10.0K tokens · 12-20", "token daily concise caption");
    const plot = daily.querySelector(".chart-plot");
    const plotLabel = plot.getAttribute("aria-label") || "";
    const dailyLabel = "Token usage by day, Tokens, 2026-11-21 to 2026-12-20. 30 days. Use the arrow keys to read values.";
    eq(plotLabel, dailyLabel, "token daily aria label in the demo's form");
    check(daily.querySelector(".chart-baseline") !== null, "token daily zero baseline");
    eq(daily.querySelectorAll("rect.chart-hit[data-point]").length, 30, "token daily 30 points");
    const lastPoint = daily.querySelector('[data-point][data-date="2026-12-20"]');
    const lastTooltip = lastPoint ? lastPoint.getAttribute("data-tooltip") || "" : "";
    eq(
      lastTooltip,
      "2026-12-20: 10,000 tokens (Input 5,000, Output 2,000, Cache read 3,000, Cache creation 0)",
      "token daily point tooltip",
    );
    const table = daily.querySelector("details.trend-details");
    check(table !== null, "token daily table exists");
    if (table) {
      eq(table.querySelector("caption").textContent, "Token usage by day · Date range: 2026-11-21 to 2026-12-20", "token daily table caption carries range");
      eq(headers(table), ["Date", "Total", "Input", "Output", "Cache read", "Cache creation"], "token daily table headers");
      const dailyRows = rows(table);
      eq(dailyRows.length, 30, "token daily table 30 rows");
      eq(dailyRows[0], ["2026-11-21", "0", "0", "0", "0", "0"], "token daily first row");
      eq(dailyRows[29], ["2026-12-20", "10,000", "5,000", "2,000", "3,000", "0"], "token daily last row");
    }
  }
  const classes = keyFor(fullRoot, "chart:example/app:token-classes");
  check(classes !== null, "token classes chart exists");
  if (classes) {
    eq(classes.querySelector(".chart-title").textContent, "Token usage by class", "token classes title");
    eq(classes.querySelector(".chart-current").textContent, "120,000 tokens", "token classes caption shows the exact total");
    const plot = classes.querySelector(".chart-plot");
    const classLabel = plot.getAttribute("aria-label") || "";
    const classesLabel = "Token usage by class, Tokens, 2026-11-21 to 2026-12-20. 4 classes. Use the arrow keys to read values.";
    eq(classLabel, classesLabel, "token classes aria label names title and unit once");
    eq(
      classBars(classes),
      [
        { label: "Input", display: "60.0K", share: "50.0%", fill: "100.0%", tooltip: "Input: 60.0K (Exact: 60,000, 50.0%)", value: "60000" },
        { label: "Cache read", display: "30.0K", share: "25.0%", fill: "50.0%", tooltip: "Cache read: 30.0K (Exact: 30,000, 25.0%)", value: "30000" },
        { label: "Output", display: "20.0K", share: "16.7%", fill: "33.3%", tooltip: "Output: 20.0K (Exact: 20,000, 16.7%)", value: "20000" },
        { label: "Cache creation", display: "10.0K", share: "8.3%", fill: "16.7%", tooltip: "Cache creation: 10.0K (Exact: 10,000, 8.3%)", value: "10000" },
      ],
      "token classes ranked bars",
    );
    const table = classes.querySelector("details.trend-details");
    check(table !== null, "token classes table exists");
    if (table) {
      eq(table.querySelector("caption").textContent, "Token usage by class · Date range: 2026-11-21 to 2026-12-20", "token classes table caption carries range");
      eq(headers(table), ["Class", "Tokens", "Share"], "token classes table headers");
      eq(
        rows(table),
        [
          ["Input", "60,000", "50.0%"],
          ["Cache read", "30,000", "25.0%"],
          ["Output", "20,000", "16.7%"],
          ["Cache creation", "10,000", "8.3%"],
        ],
        "token classes table rows",
      );
    }
  }

  const tieRoot = buildStats({
    tokens: {
      sum: 20, input: 10, output: 5, cache_read: 5, cache_creation: 0, trend: [],
    },
  });
  const tieClasses = keyFor(tieRoot, "chart:example/app:token-classes");
  eq(tieClasses.querySelector(".chart-current").textContent, "20 tokens", "token tie current");
  eq(
    rows(tieClasses.querySelector("details.trend-details")),
    [
      ["Input", "10", "50.0%"],
      ["Output", "5", "25.0%"],
      ["Cache read", "5", "25.0%"],
      ["Cache creation", "0", "0.0%"],
    ],
    "token tie rows fixed order",
  );
  eq(
    classBars(tieClasses).map((bar) => bar.label),
    ["Input", "Output", "Cache read", "Cache creation"],
    "token tie bar order",
  );

  const zeroRoot = buildStats({
    tokens: {
      sum: 0,
      input: 0,
      output: 0,
      cache_read: 0,
      cache_creation: 0,
      attribution: { attributed: 0, main_sessions: 0, unlinked_subagents: 0 },
      trend: zeroTokenTrend,
    },
  });
  const zeroDaily = keyFor(zeroRoot, "chart:example/app:tokens");
  eq(zeroDaily.querySelector(".chart-current").textContent, "0 tokens · 12-20", "zero token daily concise caption");
  eq(zeroDaily.querySelector(".chart-empty"), null, "zero token daily shows only the zero line");
  eq(zeroDaily.querySelector(".chart-plot").getAttribute("aria-label"), "Token usage by day, Tokens, 2026-11-21 to 2026-12-20. 30 days. Use the arrow keys to read values.",
    "zero token daily aria label counts the zero days as data");
  check(zeroDaily.querySelector(".chart-baseline") !== null, "zero token daily baseline");
  eq(rows(zeroDaily.querySelector("details.trend-details")).length, 30, "zero token daily table rows");
  eq(rows(zeroDaily.querySelector("details.trend-details"))[29], ["2026-12-20", "0", "0", "0", "0", "0"], "zero token daily last row");
  const zeroClasses = keyFor(zeroRoot, "chart:example/app:token-classes");
  eq(zeroClasses.querySelector(".chart-current").textContent, "0 tokens", "zero token classes concise caption");
  eq(zeroClasses.querySelector(".chart-empty"), null, "zero token classes lays no empty-state sentence over the chart");
  eq(
    classBars(zeroClasses).map((bar) => [bar.label, bar.display, bar.share, bar.fill, bar.value]),
    [
      ["Input", "0", "—", "0.0%", "0"],
      ["Output", "0", "—", "0.0%", "0"],
      ["Cache read", "0", "—", "0.0%", "0"],
      ["Cache creation", "0", "—", "0.0%", "0"],
    ],
    "zero token classes draw four rows with the value 0 and the share —",
  );
  eq(
    rows(zeroClasses.querySelector("details.trend-details")),
    [
      ["Input", "0", "—"],
      ["Output", "0", "—"],
      ["Cache read", "0", "—"],
      ["Cache creation", "0", "—"],
    ],
    "zero token classes rows",
  );
  eq(
    attributionItems(zeroRoot),
    [
      { label: "Attributed", value: "0", title: "0 tokens", note: "—" },
      { label: "Main sessions", value: "0", title: "0 tokens", note: "—" },
      { label: "Unlinked subagents", value: "0", title: "0 tokens", note: "—" },
    ],
    "zero token attribution writes — for every share",
  );

  const emptyTrendRoot = buildStats({ tokens: { sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0, trend: [] } });
  const emptyTrendDaily = keyFor(emptyTrendRoot, "chart:example/app:tokens");
  eq(emptyTrendDaily.querySelector(".chart-current").textContent, "No records", "empty token trend caption reads No records");
  eq(emptyTrendDaily.querySelector(".chart-empty"), null, "empty token trend lays no message over the plot");
  eq(emptyTrendDaily.querySelector(".chart-plot").getAttribute("aria-label"), "Token usage by day, Tokens. No records", "empty token trend aria label");
  eq(rows(emptyTrendDaily.querySelector("details.trend-details")).length, 0, "empty token trend table rows");

  const missingTokensRoot = buildStats({ tokens: null });
  const missingDaily = keyFor(missingTokensRoot, "chart:example/app:tokens");
  const missingClasses = keyFor(missingTokensRoot, "chart:example/app:token-classes");
  for (const chart of [missingDaily, missingClasses]) {
    check(chart !== null, "missing tokens unavailable chart exists");
    if (chart) {
      eq(chart.querySelector(".chart-current").textContent, "Unavailable", "missing tokens current");
      eq(chart.querySelector(".chart-empty").textContent, "Unavailable", "missing tokens empty");
      eq(rows(chart.querySelector("details.trend-details")).length, 0, "missing tokens table rows");
    }
  }
  eq(headers(missingDaily.querySelector("details.trend-details")), ["Date", "Total", "Input", "Output", "Cache read", "Cache creation"], "missing tokens daily headers");
  eq(headers(missingClasses.querySelector("details.trend-details")), ["Class", "Tokens", "Share"], "missing tokens classes headers");
  eq(missingDaily.querySelectorAll("[data-point]").length, 0, "missing tokens daily no points");
  eq(missingClasses.querySelectorAll(".meter-row").length, 0, "missing tokens classes no bars");
  eq(missingTokensRoot.querySelector(".token-attribution"), null, "missing tokens has no attribution row");
  eq(missingTokensRoot.querySelector(".token-attribution-unavailable"), null, "missing tokens has no attribution unavailable note");

  const missingTrendRoot = buildStats({
    tokens: { sum: 100, input: 10, output: 20, cache_read: 30, cache_creation: 40 },
  });
  eq(keyFor(missingTrendRoot, "chart:example/app:tokens").querySelector(".chart-current").textContent, "Unavailable", "missing token trend daily unavailable");
  eq(keyFor(missingTrendRoot, "chart:example/app:token-classes").querySelector(".chart-current").textContent, "100 tokens", "class fields still render without trend");
  eq(
    missingTrendRoot.querySelector(".token-attribution-unavailable") ? missingTrendRoot.querySelector(".token-attribution-unavailable").textContent : null,
    "Unavailable",
    "missing attribution writes Unavailable",
  );
  eq(missingTrendRoot.querySelector(".token-attribution"), null, "missing attribution has no compact row");

  const partialAttributionRoot = buildStats({
    tokens: {
      sum: 120000,
      input: 60000,
      output: 20000,
      cache_read: 30000,
      cache_creation: 10000,
      attribution: { attributed: 60000, main_sessions: 45000 },
      trend: fullTokenTrend,
    },
  });
  eq(
    partialAttributionRoot.querySelector(".token-attribution-unavailable") ? partialAttributionRoot.querySelector(".token-attribution-unavailable").textContent : null,
    "Unavailable",
    "partial attribution writes Unavailable",
  );
  eq(partialAttributionRoot.querySelector(".token-attribution"), null, "partial attribution has no compact row");

  const missingFieldRoot = buildStats({
    tokens: { sum: 100, input: 10, output: 20, cache_read: 30, trend: [{ date: "2026-12-20", sum: 100, input: 10, output: 20, cache_read: 30 }] },
  });
  eq(keyFor(missingFieldRoot, "chart:example/app:tokens").querySelector(".chart-current").textContent, "100 tokens · 12-20", "daily renders with missing class field");
  const missingFieldClasses = keyFor(missingFieldRoot, "chart:example/app:token-classes");
  eq(missingFieldClasses.querySelector(".chart-current").textContent, "Unavailable", "missing class field current");
  eq(missingFieldClasses.querySelector(".chart-empty").textContent, "Unavailable", "missing class field empty");
  eq(rows(missingFieldClasses.querySelector("details.trend-details")).length, 0, "missing class field rows");

  document.getElementById("content").replaceChildren(fullRoot);
  const lastDailyPoint = keyFor(fullRoot, "chart:example/app:tokens").querySelector('[data-point][data-date="2026-12-20"]');
  lastDailyPoint.dispatchEvent(new PointerEvent("pointerover", { bubbles: true }));
  const tip = document.querySelector(".tip");
  check(tip !== null && !tip.hidden, "pointing at a day shows the token tooltip");
  eq(tip && tip.querySelector("strong") && tip.querySelector("strong").textContent, "10,000 tokens", "token tooltip leads with the exact total in bold");
  eq(
    tip ? Array.from(tip.querySelectorAll("span")).map((node) => node.textContent) : [],
    ["2026-12-20", "Input 5,000", "Output 2,000", "Cache read 3,000", "Cache creation 0"],
    "token tooltip lines give the date and the four classes",
  );
  lastDailyPoint.dispatchEvent(new PointerEvent("pointerout", { bubbles: true }));
  document.getElementById("content").replaceChildren();

  i18n.setLocale("zh");
  const bigZhRoot = buildStats({
    tokens: {
      sum: 1510000000,
      input: 1000000000,
      output: 310000000,
      cache_read: 150000000,
      cache_creation: 50000000,
      attribution: { attributed: 900000000, main_sessions: 500000000, unlinked_subagents: 110000000 },
      trend: [{ date: "2026-12-20", sum: 1510000000, input: 1000000000, output: 310000000, cache_read: 150000000, cache_creation: 50000000 }],
    },
  }, "zh");
  eq(
    bigZhRoot.querySelector('.kpi[data-card="tokens"] .kpi-value').textContent,
    "15.1 亿",
    "zh token KPI value is the compact value",
  );
  eq(
    attributionItems(bigZhRoot),
    [
      { label: "按 agent 归属", value: "9.0 亿", title: "900,000,000 个 token", note: "59.6%" },
      { label: "主会话", value: "5.0 亿", title: "500,000,000 个 token", note: "33.1%" },
      { label: "没有归属的 subagent", value: "1.1 亿", title: "110,000,000 个 token", note: "7.3%" },
    ],
    "zh token attribution labels, values, exact titles and shares",
  );
  eq(
    bigZhRoot.querySelector('.kpi[data-card="tokens"] .kpi-note').textContent,
    "1,510,000,000 个 token",
    "zh token KPI note is the exact value",
  );
  eq(keyFor(bigZhRoot, "chart:example/app:tokens").querySelector(".chart-current").textContent, "15.1 亿个 token · 12-20", "zh compact token daily caption removes extra space");
  const mediumZhRoot = buildStats({
    tokens: {
      sum: 15710000,
      input: 10000000,
      output: 3710000,
      cache_read: 1500000,
      cache_creation: 500000,
      trend: [{ date: "2026-12-20", sum: 15710000, input: 10000000, output: 3710000, cache_read: 1500000, cache_creation: 500000 }],
    },
  }, "zh");
  eq(
    mediumZhRoot.querySelector('.kpi[data-card="tokens"] .kpi-value').textContent,
    "1,571 万",
    "zh ten-thousand token KPI value is the compact value",
  );
  eq(keyFor(mediumZhRoot, "chart:example/app:tokens").querySelector(".chart-current").textContent, "1,571 万个 token · 12-20", "zh compact ten-thousand token daily caption removes extra space");
  i18n.setLocale("en");
`)
	})

	t.Run("window selection", func(t *testing.T) {
		const fixture = `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("en");
  const dateList = (first, last) => {
    const list = [];
    for (let day = first; day <= last; day += 1) list.push("2026-12-" + String(day).padStart(2, "0"));
    return list;
  };
  const windowData = (dates, k) => {
    const last = dates[dates.length - 1];
    const at = (date, value) => (date === last ? value : 0);
    return {
      phases: [{
        kind: "unit", name: "approved..boarded", from: "approved", from_label: "Approved",
        to: "boarded", to_label: "Boarded", median_seconds: 100 * k, count: k,
        trend: [{ date: last, median_seconds: 100 * k, count: k }],
      }],
      returned: { count: 2 * k, trend: dates.map((date) => ({ date, count: at(date, 2 * k) })) },
      ci: { median_seconds: 60 * k, count: k, trend: [{ date: last, median_seconds: 60 * k, count: k }] },
      tokens: {
        sum: 1000 * k, input: 600 * k, output: 200 * k, cache_read: 150 * k, cache_creation: 50 * k,
        attribution: { attributed: 600 * k, main_sessions: 300 * k, unlinked_subagents: 100 * k },
        trend: dates.map((date) => ({
          date, sum: at(date, 1000 * k), input: at(date, 600 * k), output: at(date, 200 * k),
          cache_read: at(date, 150 * k), cache_creation: at(date, 50 * k),
        })),
      },
      reported_content: { required: k, missing: 0, mismatched: 0, corrected: 0 },
      outcomes: {
        units_landed: k, units_completed: 0, work_items_completed: k, tasks_completed: k,
        trend: dates.map((date) => ({
          date, units_landed: at(date, k), units_completed: 0,
          work_items_completed: at(date, k), tasks_completed: at(date, k),
        })),
      },
    };
  };
  const statsEntry = (project, scale) => ({
    project,
    ...windowData(dateList(1, 20), 9 * scale),
    windows: {
      "1d": windowData(dateList(20, 20), 1 * scale),
      "7d": windowData(dateList(14, 20), 4 * scale),
    },
  });
  const raw = {
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app", "example/web"],
    waiting: [], anomalies: [], finished: [], decisions: [], sessions: [],
    active: { tasks: [], units: [] },
    stats: [statsEntry("example/app", 1), statsEntry("example/web", 2)],
  };
  const build = (store, localeValue) => {
    const model = modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
    const ctx = {
      model, view: "stats", project: "", layout: "board", ui: store,
      locale: localeValue || "en", lastSeen: 0,
      rerender() {}, navigate() {}, refreshNow() { return Promise.resolve(false); },
      ensureTrainDetail() { return Promise.resolve(null); },
    };
    const block = statsView.blocks(model, ctx)[0];
    return { root: block.build(), signature: block.signature };
  };
  const textOf = (root, selector) => {
    const node = root.querySelector(selector);
    return node ? node.textContent : null;
  };
  const kpi = (root, card) => textOf(root, '.kpi[data-card="' + card + '"] .kpi-value');
  const pressed = (root) => Array.from(root.querySelectorAll(".segmented [aria-pressed=true]")).map((node) => node.getAttribute("data-key"));
`
		t.Run("the default window is one day", func(t *testing.T) {
			evaluateRedesignStatsChecks(t, ctx, fixture+`
  const { root } = build(patchMod.createUiStore());
  eq(textOf(root, ".stats-window"), "Window: 2026-12-20 (today, local calendar day)", "one day window text");
  eq(kpi(root, "units-finished"), "1", "units finished from windows 1d");
  eq(kpi(root, "returns"), "2", "returns from windows 1d");
  eq(textOf(root, ".stats-method-text"), "All statistics use today, the current local calendar day, from 00:00 through the end of the day.", "one day method text");
  eq(Array.from(root.querySelectorAll(".token-attribution .kpi-value")).map((node) => node.textContent), ["600", "300", "100"], "token attribution follows windows 1d");
  eq(Array.from(root.querySelectorAll(".token-attribution .kpi-note")).map((node) => node.textContent), ["60.0%", "30.0%", "10.0%"], "token attribution shares follow windows 1d");
  eq(pressed(root), ["stats-window:1"], "one day button pressed");
  eq(root.querySelectorAll(".segmented").length, 1, "one window control on the page");
`)
		})

		t.Run("choosing seven days swaps the numbers", func(t *testing.T) {
			evaluateRedesignStatsChecks(t, ctx, fixture+`
  const store = patchMod.createUiStore();
  const first = build(store);
  const button = first.root.querySelector('.segmented [data-key="stats-window:7"]');
  check(button !== null, "seven day button exists");
  const originalFetch = window.fetch;
  let fetchCalls = 0;
  window.fetch = function (...args) {
    fetchCalls += 1;
    return originalFetch.apply(this, args);
  };
  try {
    if (button) button.click();
  } finally {
    window.fetch = originalFetch;
  }
  eq(fetchCalls, 0, "changing the window does not fetch");
  const { root, signature } = build(store);
  check(signature !== first.signature, "view signature follows the window");
  eq(pressed(root), ["stats-window:7"], "seven day button pressed");
  eq(textOf(root, ".stats-window"), "Window: 2026-12-14 to 2026-12-20 (last 7 local calendar days)", "seven day window text");
  eq(kpi(root, "units-finished"), "4", "units finished from windows 7d");
  eq(Array.from(root.querySelectorAll(".token-attribution .kpi-value")).map((node) => node.textContent), ["2,400", "1,200", "400"], "token attribution follows windows 7d");
  eq(Array.from(root.querySelectorAll(".token-attribution .kpi-note")).map((node) => node.textContent), ["60.0%", "30.0%", "10.0%"], "token attribution shares follow windows 7d");
  eq(textOf(root, 'tr[data-render-key="stats-compare:example/web"] .compare-value'), "8", "compare row of the other project from windows 7d");
  eq(textOf(root, ".stats-projects .panel-aside .muted"), "select a project to see its details", "compare note");
  check(root.querySelector(".spark") !== null, "seven days keep the trend lines");
`)
		})

		t.Run("one day draws no daily charts", func(t *testing.T) {
			evaluateRedesignStatsChecks(t, ctx, fixture+`
  const { root } = build(patchMod.createUiStore());
  eq(root.querySelectorAll(".spark").length, 0, "no trend lines");
  eq(Array.from(root.querySelectorAll(".stat-chart")).map((node) => node.getAttribute("data-chart")), ["token-classes"], "only the token class ranking");
  eq(textOf(root, ".stats-flow-quality .flow-daily-note"), "Daily charts appear for 7 or 30 days.", "flow and quality note");
  check(root.querySelectorAll(".stats-cycle-time .phase-row").length > 0, "cycle time rows stay");
  eq(root.querySelectorAll(".stats-cycle-time details").length, 0, "cycle time rows do not expand");
`)
		})

		t.Run("the choice survives re-rendering and a language switch", func(t *testing.T) {
			evaluateRedesignStatsChecks(t, ctx, fixture+`
  const store = patchMod.createUiStore();
  store.set("stats-window", 7);
  eq(pressed(build(store).root), ["stats-window:7"], "kept after a re-render");
  i18n.setLocale("zh");
  const zh = build(store, "zh").root;
  eq(pressed(zh), ["stats-window:7"], "kept after switching language");
  eq(textOf(zh, ".stats-window"), "窗口：2026-12-14 到 2026-12-20（本机最近 7 个日历日）", "zh seven day window text");
  eq(textOf(zh, ".stats-method-text"), "所有统计都取本机最近 7 个日历日，从第一天的 0 点到今天结束。", "zh seven day method text");
  i18n.setLocale("en");
`)
		})

		t.Run("Chinese text for the one day window", func(t *testing.T) {
			evaluateRedesignStatsChecks(t, ctx, fixture+`
  i18n.setLocale("zh");
  const zh = build(patchMod.createUiStore(), "zh").root;
  eq(textOf(zh, ".stats-window"), "窗口：2026-12-20（今天，本机日历日）", "zh one day window text");
  eq(textOf(zh, ".stats-method-text"), "所有统计都取今天这个本机日历日，从 0 点到今天结束。", "zh one day method text");
  eq(textOf(zh, ".stats-flow-quality .flow-daily-note"), "选 7 天或 30 天时显示按天的图表。", "zh flow and quality note");
  i18n.setLocale("en");
`)
		})
	})

	t.Run("WI6 Chinese labels and catalog", func(t *testing.T) {
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("zh");
  const dates = (() => {
    const list = [];
    for (let day = 21; day <= 30; day += 1) list.push("2026-11-" + String(day).padStart(2, "0"));
    for (let day = 1; day <= 20; day += 1) list.push("2026-12-" + String(day).padStart(2, "0"));
    return list;
  })();
  const lastTokenRows = [
    { sum: 50000, input: 25000, output: 8000, cache_read: 12000, cache_creation: 5000 },
    { sum: 60000, input: 30000, output: 10000, cache_read: 15000, cache_creation: 5000 },
    { sum: 10000, input: 5000, output: 2000, cache_read: 3000, cache_creation: 0 },
  ];
  const tokenTrend = dates.map((date, index) => {
    if (index < dates.length - lastTokenRows.length) {
      return { date, sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0 };
    }
    return { date, ...lastTokenRows[index - (dates.length - lastTokenRows.length)] };
  });
  const zeroTokenTrend = dates.map((date) => ({
    date, sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0,
  }));
  const fullPhases = [
    { kind: "unit", name: "approved..boarded", from: "approved", from_label: "Approved", to: "boarded", to_label: "Boarded", median_seconds: 7200, count: 2, trend: [{ date: "2026-12-19", median_seconds: 3300, count: 1 }, { date: "2026-12-20", median_seconds: 7200, count: 2 }] },
    { kind: "unit", name: "", from: "queued", from_label: "Created", to: "landed", to_label: "Landed", median_seconds: 600, count: 1, trend: [{ date: "2026-12-20", median_seconds: 600, count: null }] },
    { kind: "task", name: "done", from: "", from_label: "", to: "", to_label: "", median_seconds: 300, count: 1, trend: [] },
    { kind: "", name: "unknown..phase", from: "created", from_label: "Created", to: "completed", to_label: "Completed", median_seconds: 60, count: 1, trend: [] },
  ];
  const baseEntry = (project, overrides) => ({
    project,
    outcomes: {
      units_landed: 12345,
      units_completed: 8,
      work_items_completed: 4,
      tasks_completed: 3,
      trend: [
        { date: "2026-11-21", units_landed: 2, units_completed: 1, work_items_completed: 0, tasks_completed: 0 },
        { date: "2026-12-20", units_landed: 12345, units_completed: 8, work_items_completed: 4, tasks_completed: 3 },
      ],
    },
    returned: { count: 5, trend: [{ date: "2026-11-21", count: 0 }, { date: "2026-12-20", count: 5 }] },
    ci: {
      median_seconds: 120,
      count: 4,
      trend: [{ date: "2026-11-21", median_seconds: 900, count: 2 }, { date: "2026-12-20", median_seconds: 120, count: 4 }],
    },
    tokens: {
      sum: 120000, input: 60000, output: 20000, cache_read: 30000, cache_creation: 10000, trend: tokenTrend,
    },
    reported_content: { required: 40, missing: 3, mismatched: 1, corrected: 5 },
    phases: fullPhases,
    ...(overrides || {}),
  });
  const buildRoot = (raw, store, localeValue) => {
    const model = modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
    const ctx = {
      model,
      view: "stats",
      project: model.project || "",
      layout: "board",
      ui: store || patch.createUiStore(),
      locale: localeValue || i18n.locale(),
      lastSeen: 0,
      rerender() {},
      navigate() {},
      refreshNow() { return Promise.resolve(false); },
      ensureTrainDetail() { return Promise.resolve(null); },
    };
    return statsView.blocks(model, ctx)[0].build();
  };
  const rawWith = (stats, projects) => ({
    now: "2026-12-20T12:00:00Z",
    projects: projects || (stats.length ? stats.map((entry) => entry.project) : []),
    waiting: [],
    anomalies: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    stats,
  });
  const keyFor = (root, key) => root.querySelector('[data-chart-key="' + key + '"]');
  const textOf = (root, selector) => {
    const node = root.querySelector(selector);
    return node ? node.textContent : "";
  };

  const zhStore = patch.createUiStore(new Map([
    ["stats-method:example/app", true],
    ["stats-phase:example/app:unit:approved..boarded", true],
    ["stats-phase:example/app:unit:queued..landed", true],
    ["stats-phase:example/app:task:done", true],
  ]));
  const zhEntry = baseEntry("example/app");
  const zhOther = { project: "example/web", outcomes: null, returned: null, ci: null, tokens: null, reported_content: null, phases: [] };
  const zhRoot = buildRoot(rawWith([zhEntry, zhOther]), zhStore, "zh");
  eq(
    Array.from(zhRoot.querySelectorAll(".compare-pick")).map((node) => node.textContent),
    ["example/app", "example/web"],
    "zh keeps raw project names",
  );
  eq(
    Array.from(zhRoot.querySelectorAll(".compare-table thead th")).map((node) => node.textContent),
    ["项目", "结束的单元", "退回", "CI 耗时", "Token 用量"],
    "zh compare columns",
  );
  eq(textOf(zhRoot, ".stats-title"), "example/app", "zh project title stays raw");
  eq(
    Array.from(zhRoot.querySelectorAll(".stats-project .stat-group > .panel-head > h2")).map((node) => node.textContent),
    ["阶段用时", "产出与质量", "Token 用量", "自报内容"],
    "zh stats group headings",
  );
  eq(textOf(zhRoot, ".stats-head .method summary"), "这些数字怎么算", "zh method summary");
  eq(zhRoot.querySelectorAll(".stats-method-text").length, 5, "zh method paragraphs");
  check(textOf(zhRoot, ".stats-method-text").includes("本机最近 30 个日历日"), "zh method prose");
  check(
    (Array.from(zhRoot.querySelectorAll(".stats-method-text"))[2]?.textContent || "").startsWith("Token 用量由三部分组成：按 agent 归属算到项目条目的 agent 请求"),
    "zh token usage method prose uses the three-part wording",
  );
  eq(
    Array.from(zhRoot.querySelectorAll(".stats-cycle-time .phase-group-title")).map((node) => node.firstChild.textContent),
    ["单元", "任务", "未知"],
    "zh cycle time group titles",
  );
  const zhFirstPhase = keyFor(zhRoot, "chart:example/app:phase:unit:approved..boarded");
  check(zhFirstPhase !== null, "zh phase chart exists");
  if (zhFirstPhase) {
    eq(textOf(zhFirstPhase, ".chart-current"), "中位数 2 小时 · 12-20", "zh phase chart concise caption");
    const zhLabel = "已批准 → 已上车，中位数用时，2026-11-21 到 2026-12-20，共 2 天。用方向键读数。";
    eq(zhFirstPhase.querySelector(".chart-plot").getAttribute("aria-label"), zhLabel, "zh phase aria label in the demo's form");
    eq(Array.from(zhFirstPhase.querySelectorAll("thead th")).map((th) => th.textContent), ["日期", "中位数", "中位数（秒）", "次数"], "zh phase table headers");
    eq(textOf(zhFirstPhase, "details.trend-details caption"), "已批准 → 已上车 · 日期范围：2026-11-21 到 2026-12-20", "zh phase table caption carries range");
    const last = zhFirstPhase.querySelector('[data-point][data-date="2026-12-20"]');
    eq(last ? last.getAttribute("data-tooltip") : "", "2026-12-20：2 小时，2 次", "zh phase point tooltip");
  }
  const zhSecondPhase = keyFor(zhRoot, "chart:example/app:phase:unit:queued..landed");
  check(zhSecondPhase !== null, "zh fallback phase chart exists");
  if (zhSecondPhase) {
    eq(textOf(zhSecondPhase, ".chart-current"), "中位数 10 分钟 · 12-20", "zh fallback phase concise caption");
    const point = zhSecondPhase.querySelector('[data-point][data-date="2026-12-20"]');
    eq(point ? point.getAttribute("data-tooltip") : "", "2026-12-20：10 分钟", "zh phase tooltip without count");
  }
  const zhTaskPhase = keyFor(zhRoot, "chart:example/app:phase:task:done");
  check(zhTaskPhase !== null, "zh transitionless phase chart exists");
  if (zhTaskPhase) {
    eq(textOf(zhTaskPhase, ".chart-current"), "没有记录", "zh transitionless phase caption");
    eq(zhTaskPhase.querySelector(".chart-plot").getAttribute("aria-label"), "任务，中位数用时，2026-11-21 到 2026-12-20。没有记录", "zh transitionless phase aria label");
  }
  eq(textOf(zhRoot, ".stats-key-numbers .kpi[data-card=units-finished] .kpi-label"), "结束的单元", "zh first kpi label");
  eq(zhRoot.querySelector(".stats-key-numbers .kpi[data-card=units-finished] .spark").getAttribute("aria-label"), "每天结束的单元", "zh first kpi spark label");
  eq(zhRoot.querySelector(".stats-cycle-time .phase-row .spark").getAttribute("aria-label"), "已批准 → 已上车 每天的中位数", "zh phase spark label");

  const zhUnits = keyFor(zhRoot, "chart:example/app:outcomes:units_landed");
  check(zhUnits !== null, "zh outcomes chart exists");
  if (zhUnits) {
    eq(textOf(zhUnits, ".chart-title"), "落地的单元", "zh outcomes title");
    eq(textOf(zhUnits, ".chart-current"), "12,345 个/天 · 12-20", "zh outcomes caption counts units with 个");
    const aria = "落地的单元，每天的次数，2026-11-21 到 2026-12-20，共 2 天。用方向键读数。";
    eq(zhUnits.querySelector(".chart-plot").getAttribute("aria-label"), aria, "zh outcomes aria label in the demo's form");
    eq(Array.from(zhUnits.querySelectorAll("thead th")).map((th) => th.textContent), ["日期", "次数"], "zh outcomes headers");
    eq(textOf(zhUnits, "details.trend-details caption"), "落地的单元 · 日期范围：2026-11-21 到 2026-12-20", "zh outcomes table caption carries range");
  }
  eq(textOf(keyFor(zhRoot, "chart:example/app:returned"), ".chart-title"), "退回", "zh returns title");
  eq(textOf(keyFor(zhRoot, "chart:example/app:returned"), ".chart-current"), "5 次/天 · 12-20", "zh returns concise caption");
  const zhCI = keyFor(zhRoot, "chart:example/app:ci");
  check(zhCI !== null, "zh ci chart exists");
  if (zhCI) {
    eq(textOf(zhCI, ".chart-title"), "CI 耗时", "zh ci title");
    eq(textOf(zhCI, ".chart-current"), "中位数 2 分钟 · 12-20", "zh ci concise caption");
    const ciLabel = "CI 耗时，中位数用时，2026-11-21 到 2026-12-20，共 2 天。用方向键读数。";
    eq(zhCI.querySelector(".chart-plot").getAttribute("aria-label"), ciLabel, "zh ci aria label in the demo's form");
    eq(Array.from(zhCI.querySelectorAll("thead th")).map((th) => th.textContent), ["日期", "中位数", "中位数（秒）", "运行次数"], "zh ci headers");
    const last = zhCI.querySelector('[data-point][data-date="2026-12-20"]');
    eq(last ? last.getAttribute("data-tooltip") : "", "2026-12-20：2 分钟，4 次运行", "zh ci tooltip");
  }
  const zhTokens = keyFor(zhRoot, "chart:example/app:tokens");
  check(zhTokens !== null, "zh token daily exists");
  if (zhTokens) {
    eq(textOf(zhTokens, ".chart-title"), "每天的 Token 用量", "zh token daily title");
    eq(textOf(zhTokens, ".chart-current"), "1.0 万个 token · 12-20", "zh token daily concise caption");
    const dailyLabel = "每天的 Token 用量，Token，2026-11-21 到 2026-12-20，共 30 天。用方向键读数。";
    eq(zhTokens.querySelector(".chart-plot").getAttribute("aria-label"), dailyLabel, "zh token daily aria label in the demo's form");
    eq(Array.from(zhTokens.querySelectorAll("thead th")).map((th) => th.textContent), ["日期", "合计", "输入", "输出", "缓存读取", "缓存写入"], "zh token daily headers");
    eq(textOf(zhTokens, "details.trend-details caption"), "每天的 Token 用量 · 日期范围：2026-11-21 到 2026-12-20", "zh token daily table caption carries range");
    const last = zhTokens.querySelector('[data-point][data-date="2026-12-20"]');
    eq(
      last ? last.getAttribute("data-tooltip") : "",
      "2026-12-20：10,000 个 token（输入 5,000、输出 2,000、缓存读取 3,000、缓存写入 0）",
      "zh token daily tooltip",
    );
  }
  const zhClasses = keyFor(zhRoot, "chart:example/app:token-classes");
  check(zhClasses !== null, "zh token classes exists");
  if (zhClasses) {
    eq(textOf(zhClasses, ".chart-title"), "Token 用量的构成", "zh token classes title");
    eq(textOf(zhClasses, ".chart-current"), "120,000 个 token", "zh token classes caption shows the exact total");
    const classesLabel = "Token 用量的构成，Token，2026-11-21 到 2026-12-20，共 4 类。用方向键读数。";
    eq(zhClasses.querySelector(".chart-plot").getAttribute("aria-label"), classesLabel, "zh token classes aria label in the demo's form");
    eq(Array.from(zhClasses.querySelectorAll("thead th")).map((th) => th.textContent), ["类别", "Token", "占比"], "zh token classes headers");
    eq(textOf(zhClasses, "details.trend-details caption"), "Token 用量的构成 · 日期范围：2026-11-21 到 2026-12-20", "zh token classes table caption carries range");
    const bars = Array.from(zhClasses.querySelectorAll(".meter-row"));
    eq(bars.map((row) => row.querySelector(".meter-label").textContent), ["输入", "缓存读取", "输出", "缓存写入"], "zh token class bar labels");
    eq(bars[0].querySelector(".meter-share").textContent, "50.0%", "zh token class share");
    check((bars[0].querySelector(".meter-value").textContent || "").includes("万"), "zh token class compact value localized");
    check((bars[0].getAttribute("data-tooltip") || "").includes("精确值：60,000"), "zh token class tooltip localized");
  }
  eq(textOf(zhRoot, ".reported-content > .panel-head > h2"), "自报内容", "zh reported content title");
  eq(
    Array.from(zhRoot.querySelectorAll(".reported-content dt")).map((node) => node.textContent),
    ["应当写的", "漏写的", "不一致的", "更正过"],
    "zh reported content labels",
  );
  eq(
    Array.from(zhRoot.querySelectorAll(".reported-content dd.reported-content-value")).map((node) => node.textContent),
    ["40", "3", "1", "5"],
    "zh reported content values",
  );

  const emptyRootZh = buildRoot(rawWith([]), patch.createUiStore(), "zh");
  eq(textOf(emptyRootZh, ".empty"), "还没有统计。", "zh empty stats");
  const noWindowEntry = { project: "", outcomes: null, returned: null, ci: null, tokens: null, reported_content: null };
  const noWindowRoot = buildRoot(rawWith([noWindowEntry, baseEntry("example/app")]), patch.createUiStore(), "zh");
  eq(Array.from(noWindowRoot.querySelectorAll(".compare-pick")).map((node) => node.textContent), ["没有项目", "example/app"], "zh no project label");
  eq(textOf(noWindowRoot, ".stats-window"), "本机最近 30 个日历日", "zh no window text");
  eq(textOf(noWindowRoot, ".stats-cycle-time .phase-none"), "读不到", "zh missing phases");
  eq(textOf(noWindowRoot, '[data-chart-key="chart::outcomes:units_landed"] .chart-current'), "读不到", "zh missing outcomes current");
  eq(noWindowRoot.querySelector('[data-chart-key="chart::outcomes:units_landed"] .chart-range'), null, "zh no visible range line");
  eq(
    textOf(noWindowRoot, '[data-chart-key="chart::outcomes:units_landed"] details.trend-details caption'),
    "落地的单元 · 日期范围：无",
    "zh no range moves into data table caption",
  );
  eq(textOf(noWindowRoot, '[data-chart-key="chart::tokens"] .chart-current'), "读不到", "zh missing tokens");
  eq(
    Array.from(noWindowRoot.querySelectorAll(".reported-content dd.reported-content-value")).map((node) => node.textContent),
    ["读不到", "读不到", "读不到", "读不到"],
    "zh missing reported content",
  );
  const zeroRootZh = buildRoot(rawWith([baseEntry("example/app", {
    outcomes: { units_landed: 0, units_completed: 0, work_items_completed: 0, tasks_completed: 0, trend: [{ date: "2026-11-21", units_landed: 0, units_completed: 0, work_items_completed: 0, tasks_completed: 0 }, { date: "2026-12-20", units_landed: 0, units_completed: 0, work_items_completed: 0, tasks_completed: 0 }] },
    returned: { count: 0, trend: [{ date: "2026-11-21", count: 0 }, { date: "2026-12-20", count: 0 }] },
    ci: { count: 0, median_seconds: null, trend: [] },
    tokens: { sum: 0, input: 0, output: 0, cache_read: 0, cache_creation: 0, trend: zeroTokenTrend },
    reported_content: { required: 0, missing: 0, mismatched: 0, corrected: 0 },
    phases: [],
  })]), patch.createUiStore(), "zh");
  eq(textOf(zeroRootZh, ".kpi[data-card=ci-duration] .kpi-note"), "这个窗口内没有合并列车的检查", "zh zero ci note");
  eq(zeroRootZh.querySelectorAll(".stat-chart .chart-empty").length, 0, "zh all-zero charts lay no empty-state sentence over the plot");
  eq(textOf(zeroRootZh, '[data-chart-key="chart:example/app:outcomes:units_landed"] .chart-current'), "0 个/天 · 12-20", "zh zero outcomes caption");
  eq(textOf(zeroRootZh, '[data-chart-key="chart:example/app:returned"] .chart-current'), "0 次/天 · 12-20", "zh zero returns caption");
  eq(textOf(zeroRootZh, '[data-chart-key="chart:example/app:tokens"] .chart-current'), "0 个 token · 12-20", "zh zero tokens caption");
  eq(Array.from(zeroRootZh.querySelectorAll('[data-chart-key="chart:example/app:token-classes"] .meter-share')).map((node) => node.textContent),
    ["—", "—", "—", "—"], "zh zero token classes write — for every share");
  const emptyPhasesRootZh = buildRoot(rawWith([baseEntry("example/app", { phases: [] })]), patch.createUiStore(), "zh");
  eq(textOf(emptyPhasesRootZh, ".stats-cycle-time .phase-none"), "这个窗口内没有阶段用时的记录。", "zh empty phases");
  const missingClassRootZh = buildRoot(rawWith([baseEntry("example/app", {
    tokens: { sum: 100, input: 10, output: 20, cache_read: 30, trend: [{ date: "2026-12-20", sum: 100, input: 10, output: 20, cache_read: 30 }] },
  })]), patch.createUiStore(), "zh");
  eq(textOf(missingClassRootZh, '[data-chart-key="chart:example/app:token-classes"] .chart-current'), "读不到", "zh missing token class field");
  eq(Array.from(i18n.missingKeys()), [], "zh full stats catalog has no missing keys");

  i18n.setLocale("en");
`)
	})

	t.Run("no horizontal overflow at three widths", func(t *testing.T) {
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  i18n.setLocale("en");
  const dates = (() => {
    const list = [];
    for (let day = 21; day <= 30; day += 1) list.push("2026-11-" + String(day).padStart(2, "0"));
    for (let day = 1; day <= 20; day += 1) list.push("2026-12-" + String(day).padStart(2, "0"));
    return list;
  })();
  const tokenTrend = dates.map((date, index) => ({
    date,
    sum: index === dates.length - 1 ? 10000 : 0,
    input: index === dates.length - 1 ? 5000 : 0,
    output: index === dates.length - 1 ? 2000 : 0,
    cache_read: index === dates.length - 1 ? 3000 : 0,
    cache_creation: 0,
  }));
  const makeEntry = (project) => ({
    project,
    outcomes: {
      units_landed: 12345,
      units_completed: 8,
      work_items_completed: 4,
      tasks_completed: 3,
      trend: [{ date: "2026-11-21", units_landed: 2, units_completed: 1, work_items_completed: 0, tasks_completed: 0 }, { date: "2026-12-20", units_landed: 12345, units_completed: 8, work_items_completed: 4, tasks_completed: 3 }],
    },
    returned: { count: 5, trend: [{ date: "2026-11-21", count: 0 }, { date: "2026-12-20", count: 5 }] },
    ci: { median_seconds: 120, count: 4, trend: [{ date: "2026-11-21", median_seconds: 900, count: 2 }, { date: "2026-12-20", median_seconds: 120, count: 4 }] },
    tokens: { sum: 120000, input: 60000, output: 20000, cache_read: 30000, cache_creation: 10000, trend: tokenTrend },
    reported_content: { required: 40, missing: 3, mismatched: 1, corrected: 5 },
    phases: [
      { kind: "unit", name: "approved..boarded", from: "approved", from_label: "Approved", to: "boarded", to_label: "Boarded", median_seconds: 7200, count: 2, trend: [{ date: "2026-12-20", median_seconds: 7200, count: 2 }] },
      { kind: "work-item", name: "created..completed", from: "created", from_label: "Created", to: "completed", to_label: "Completed", median_seconds: 3600, count: 1, trend: [{ date: "2026-12-20", median_seconds: 3600, count: 1 }] },
    ],
  });
  const raw = {
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app", "example/very-long-project-name-without-any-break-opportunity-at-all"],
    waiting: [],
    anomalies: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    stats: [makeEntry("example/app"), makeEntry("example/very-long-project-name-without-any-break-opportunity-at-all")],
  };
  const model = modelMod.buildModel(raw, "", {}, { now: Date.parse("2026-12-20T12:00:00Z") });
  const store = patch.createUiStore(new Map([
    ["stats-phase:example/app:unit:approved..boarded", true],
  ]));
  const ctx = {
    model,
    view: "stats",
    project: model.project || "",
    layout: "board",
    ui: store,
    locale: "en",
    lastSeen: 0,
    rerender() {},
    navigate() {},
    refreshNow() { return Promise.resolve(false); },
    ensureTrainDetail() { return Promise.resolve(null); },
  };
  const root = statsView.blocks(model, ctx)[0].build();
  document.getElementById("content").replaceChildren(root);
  globalThis.__statsSmoke = { root };
  check(root.querySelectorAll(".stat-chart").length >= 8, "smoke fixture rendered charts");
  const table = root.querySelector('[data-chart-key="chart:example/app:tokens"] details.trend-details');
  table.open = true;
  check(table.open && table.querySelectorAll("tbody tr").length === 30, "smoke fixture opens the 30-day token Data table");
`)
		keyTiles := 0
		for _, width := range []int{360, 520, 1400} {
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
				t.Fatalf("setting Stats viewport %d: %v", width, err)
			}
			got := homepageEval[struct {
				InnerWidth int      `json:"innerWidth"`
				DocScroll  int      `json:"docScroll"`
				DocClient  int      `json:"docClient"`
				RootScroll int      `json:"rootScroll"`
				RootClient int      `json:"rootClient"`
				Overflow   bool     `json:"overflow"`
				Tiles      int      `json:"tiles"`
				Overlaps   []string `json:"overlaps"`
			}](t, ctx, `(() => {
				const root = globalThis.__statsSmoke.root;
				const overlaps = [];
				let tiles = 0;
				for (const tile of root.querySelectorAll(".stats-key-numbers .kpi")) {
					const value = tile.querySelector(".kpi-value");
					const spark = tile.querySelector(".spark");
					if (value === null || spark === null) continue;
					const a = value.getBoundingClientRect();
					const b = spark.getBoundingClientRect();
					if (b.width === 0 || b.height === 0) continue;
					tiles += 1;
					if (a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom) {
						overlaps.push(tile.dataset.card);
					}
				}
				return {
					tiles,
					overlaps,
					innerWidth: window.innerWidth,
					docScroll: document.documentElement.scrollWidth,
					docClient: document.documentElement.clientWidth,
					rootScroll: root.scrollWidth,
					rootClient: root.clientWidth,
					overflow: document.documentElement.scrollWidth > window.innerWidth + 1 || root.scrollWidth > root.clientWidth + 1,
				};
			})()`)
			if got.Overflow {
				t.Errorf("Stats overflows at width %d: %+v", width, got)
			}
			if len(got.Overlaps) > 0 {
				t.Errorf("Stats key number value overlaps its sparkline at width %d: %v", width, got.Overlaps)
			}
			keyTiles += got.Tiles
		}
		if keyTiles == 0 {
			t.Error("no key number tile with a visible sparkline was measured at any width")
		}
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
			t.Fatalf("restoring Stats viewport: %v", err)
		}
		evaluateRedesignStatsChecks(t, ctx, `
  document.getElementById("content").replaceChildren();
  delete globalThis.__statsSmoke;
  check(document.getElementById("content").children.length === 0, "smoke fixture cleaned");
`)
	})

	t.Run("observe answers leave the Stats view alone", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, openRedesignKernelTestPage(t), `
  let statsCalls = 0;
  const views = viewsMod.VIEWS.map((view) => view.key !== "stats" ? view : {
    ...view,
    blocks(model, ctx) {
      statsCalls += 1;
      return view.blocks(model, ctx);
    },
  });
  let broken = false;
  let entry = { project: "example/app", phases: [] };
  const h = makeHarness({ search: "?view=stats" });
  h.setResponder(baseResponder({
    dashboard: () => jsonResponse(200, baseRaw({ stats: [entry] })),
    fleet: () => jsonResponse(200, fleetBody([fleetTarget("main", 0, 0, { broken })])),
  }));
  h.create({ views }).start();
  await h.flush();
  const nowBadge = () => {
    const node = document.querySelector('#views [data-view="now"] .badge');
    return node ? node.textContent : null;
  };
  check(document.querySelector("#content .stats-view") !== null, "Stats view rendered");
  check(statsCalls >= 1, "Stats rendered from the dashboard answer");
  eq(nowBadge(), null, "no Now badge while the train runs");

  const settled = statsCalls;
  broken = true;
  await h.advance(5000);
  eq(statsCalls, settled, "observe answers do not render the Stats view");
  eq(nowBadge(), "1", "Now badge follows the observe answers");

  entry = { ...entry, windows: { "1d": { returned: { count: 1, trend: [] } } } };
  await h.advance(5000);
  eq(statsCalls, settled + 1, "a dashboard change renders the Stats view once");
  eq(document.querySelector('#content .kpi[data-card="returns"] .kpi-value')?.textContent, "1", "Stats shows the new dashboard data");
  await h.cleanup();
`)
	})

	assertRedesignClean(t, ctx)
}
