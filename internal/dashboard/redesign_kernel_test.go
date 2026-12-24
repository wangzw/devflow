package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

func jsonQuoteSlice(values []string) string {
	encoded, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

type redesignKernelCheckResult struct {
	Failures []string `json:"failures"`
	Checks   int      `json:"checks"`
}

// openRedesignKernelTestPage serves the embedded shell without boot.js so the
// kernel tests can drive a controller with fixture views directly.
func openRedesignKernelTestPage(t *testing.T, actions ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	index := strings.Replace(
		readSharedWebFile(t, "redesign/index.html"),
		`<script src="./boot.js" defer></script>`,
		"",
		1,
	)
	if strings.Contains(index, "boot.js") {
		t.Fatal("failed to strip boot.js from the redesign shell for the kernel test")
	}
	files := http.FileServerFS(WebFS())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redesign/harness" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, index)
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	ctx := browser.New(t, browser.WithManualTimers())
	setHomepageBrowserTimezone(t, ctx, "UTC")
	if len(actions) > 0 {
		if err := chromedp.Do(ctx, actions...); err != nil {
			t.Fatalf("failed to install kernel page script: %v", err)
		}
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/redesign/harness")); err != nil {
		t.Fatalf("failed to open kernel harness page: %v", err)
	}
	return ctx
}

// openRedesignTrainsFailureTestPage serves the embedded shell while failing the
// first /trains.js request, then serves it normally for the refresh retry.
func openRedesignTrainsFailureTestPage(t *testing.T) (context.Context, *atomic.Int32) {
	t.Helper()
	index := strings.Replace(
		readSharedWebFile(t, "redesign/index.html"),
		`<script src="./boot.js" defer></script>`,
		"",
		1,
	)
	var attempts atomic.Int32
	files := http.FileServerFS(WebFS())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/trains.js" && attempts.Add(1) == 1 {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/redesign/harness" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, index)
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	ctx := browser.New(t, browser.WithManualTimers())
	setHomepageBrowserTimezone(t, ctx, "UTC")
	if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/redesign/harness")); err != nil {
		t.Fatalf("failed to open trains failure harness page: %v", err)
	}
	return ctx, &attempts
}

const redesignKernelHarnessPrefix = `(async () => {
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
  const kernel = await import("/redesign/kernel.js");
  const viewsMod = await import("/redesign/views.js");
  const patch = await import("/redesign/patch.js");
  const ui = await import("/shared/ui.js");
  const timerState = globalThis[Symbol.for("devflow.testkit.browser.timers")];
  const initialBodyHTML = globalThis.__devflowKernelInitialHTML !== undefined
    ? globalThis.__devflowKernelInitialHTML
    : (globalThis.__devflowKernelInitialHTML = document.body.innerHTML);
  const initialTitle = globalThis.__devflowKernelInitialTitle !== undefined
    ? globalThis.__devflowKernelInitialTitle
    : (globalThis.__devflowKernelInitialTitle = document.title);
  const jsonResponse = (status, body) => ({
    status,
    ok: status >= 200 && status < 300,
    json: async () => body,
    text: async () => (typeof body === "string" ? body : JSON.stringify(body)),
  });
  const badJSONResponse = (status) => ({
    status,
    ok: status === 200,
    json: async () => { throw new Error("invalid json"); },
    text: async () => "",
  });
  const pendingResponse = (call) => new Promise((resolve, reject) => {
    call.resolve = resolve;
    call.reject = reject;
    call.onAbort = () => reject(Object.assign(new Error("aborted"), { name: "AbortError" }));
  });
  const baseRaw = (overrides) => ({
    now: "2026-12-20T12:00:00Z",
    projects: ["example/app"],
    waiting: [],
    anomalies: [],
    stats: [],
    finished: [],
    decisions: [],
    sessions: [],
    active: { tasks: [], units: [] },
    ...(overrides || {}),
  });
  const mkUnit = (project, id, status, extra) => ({
    project,
    item: { id, kind: "unit", title: "Unit " + id, issue: project + "#" + id, status },
    session: "engineer",
    session_role: "assignee",
    status_at: "2026-12-20T11:00:00Z",
    usual_seconds: null,
    usual_count: 0,
    blocked: [],
    waits: [],
    ...(extra || {}),
  });
  const mkWaiting = (project, id, raisedAt) => ({
    project,
    id,
    kind: "decision",
    question: "Question " + id,
    context: "",
    options: [],
    recommendation: "",
    raised_by: "engineer",
    raised_at: raisedAt || "2026-12-20T10:00:00Z",
    item: null,
  });
  const mkSession = (name, extra) => ({
    name,
    owner_units: [],
    assignee_units: [],
    waits: [],
    last_recorded: null,
    registered_at: "2026-12-20T09:00:00Z",
    last_received: null,
    no_telemetry_received: false,
    ...(extra || {}),
  });
  const fleetBody = (targets) => ({ schema: "devflow.observe.fleet/v1", targets });
  const fleetTarget = (target, open, failed, extra) => ({
    target,
    source: "test",
    phase: "running",
    cursor: 1,
    head: "head-" + target,
    next_base: "base-" + target,
    open_segments: open,
    failed_segments: failed,
    broken: false,
    paused: false,
    observed_at: "2026-12-20T11:59:00Z",
    ...(extra || {}),
  });
  const reportBody = (targets, errors) => ({
    schema: "devflow.observe.report/v1",
    from: "2026-12-19T12:00:00Z",
    to: "2026-12-20T12:00:00Z",
    targets: targets || [],
    total: {},
    errors: errors || [],
  });
  const reportTarget = (target, landed) => ({
    target,
    landed: landed || [],
    voided: [],
    breakages: [],
    retries: 0,
    urgent_inserts: 0,
  });
  const landing = (segmentId, tag) => ({
    segment_id: segmentId,
    tag: tag || "v1",
    base: "b",
    head: "h",
    landed_at: "2026-12-20T11:30:00Z",
    duration_seconds: 60,
  });
  const trainBody = (target, segments) => ({
    schema: "devflow.observe.train/v1",
    target,
    cursor: 2,
    observed_at: "2026-12-20T11:59:30Z",
    head: "head-" + target,
    next_base: "base-" + target,
    phase: "running",
    segments: segments || [{ id: 1, tag: "v1", position: 1 }],
    breakage: null,
    paused: null,
    resources: [],
  });
  const urlProject = (url) => {
    const index = url.indexOf("?");
    if (index < 0) return "";
    return new URLSearchParams(url.slice(index)).get("project") || "";
  };
  const urlTarget = (url) => {
    const match = /^\/api\/v1\/observe\/trains\/([^?]+)/.exec(url);
    return match ? decodeURIComponent(match[1].replace(/~/g, "/")) : "";
  };
  const baseResponder = (extra) => {
    const opts = extra || {};
    return (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        return typeof opts.dashboard === "function" ? opts.dashboard(call) : jsonResponse(200, opts.raw || baseRaw());
      }
      if (url.startsWith("/api/v1/observe/trains/")) {
        return typeof opts.train === "function" ? opts.train(call) : jsonResponse(200, trainBody(urlTarget(url)));
      }
      if (url.startsWith("/api/v1/observe/trains?")) {
        return typeof opts.fleet === "function" ? opts.fleet(call) : jsonResponse(200, opts.fleetBody || fleetBody([]));
      }
      if (url.startsWith("/api/v1/observe/report?")) {
        return typeof opts.report === "function" ? opts.report(call) : jsonResponse(200, opts.reportBody || reportBody([]));
      }
      return jsonResponse(404, { type: "urn:devflow:not-found" });
    };
  };
  const viewLabel = (key) => {
    if (key === "now") return i18n.t("Now");
    if (key === "work") return i18n.t("Work");
    if (key === "audit") return i18n.t("Audit");
    return i18n.t("Stats");
  };
  const fixtureSignatureData = (h, key, model, ctx) => ({
    view: key,
    label: viewLabel(key),
    project: ctx.project,
    layout: ctx.layout,
    locale: ctx.locale,
    lastSeen: ctx.lastSeen,
    now: model.now,
    needs: model.needs.length,
    units: model.units.length,
    filter: ctx.ui.get("fixture:filter", "all"),
    selected: ctx.ui.get("fixture:selected", "a"),
    open: Boolean(ctx.ui.get("fixture:details", false)),
    shown: Number(ctx.ui.get("pager:fixture-list", 0)) || 0,
    sessions: model.sessions.map((session) => ({
      name: session.name,
      queried: session.lastQueried === undefined ? "missing" : session.lastQueried === null ? "null" : session.lastQueried,
      wake: session.wake === undefined ? "missing" : session.wake,
    })),
    shelvedAvailable: model.shelvedAvailable,
    shelved: model.shelved.map((change) => ({
      source: change.source,
      sequence: change.sequence,
      failures: change.failures,
      lastError: change.lastError,
      lastFailedAt: change.lastFailedAt,
    })),
    trains: model.trains.map((group) => ({
      project: group.project,
      stale: group.stale,
      unavailable: group.unavailable,
      updatedAt: group.updatedAt,
      fleetError: group.fleetError,
      reportError: group.reportError,
      targets: group.targets.map((target) => ({
        target: target.target,
        status: i18n.t(target.status.label),
        tone: target.status.tone,
        busy: target.busy,
        loading: target.loading,
        detailError: target.detailError,
        detail: target.detail
          ? {
              head: target.detail.head,
              next_base: target.detail.next_base,
              phase: target.detail.phase,
              segments: target.detail.segments.length,
            }
          : null,
      })),
      landings: group.landings.map((entry, index) => ({
        index,
        target: entry.target,
        segment_id: entry.segment_id,
        tag: entry.tag,
      })),
    })),
  });
  const buildFixtureView = (h, key, model, ctx) => {
    const label = viewLabel(key);
    const node = ui.h("section", { class: "fixture-view", "data-render-key": "fixture-view" });
    node.appendChild(ui.h("h2", null, label));
    node.appendChild(ui.h("p", { "data-render-key": "fixture-summary" },
      key + "|" + ctx.project + "|" + ctx.layout + "|" + ctx.locale +
      "|lastSeen=" + ctx.lastSeen + "|needs=" + model.needs.length +
      "|units=" + model.units.length + "|" + i18n.t("Needs you")));
    const filter = ctx.ui.get("fixture:filter", "all");
    const filterButton = ui.h("button", {
      type: "button",
      "data-focus-key": "fixture-filter",
      "data-render-key": "fixture-filter",
    }, filter === "all" ? i18n.t("All") : i18n.t("User"));
    filterButton.addEventListener("click", () => {
      ctx.ui.set("fixture:filter", ctx.ui.get("fixture:filter", "all") === "all" ? "user" : "all");
      ctx.rerender();
    });
    node.appendChild(filterButton);
    const selected = ctx.ui.get("fixture:selected", "a");
    const selectedButton = ui.h("button", {
      type: "button",
      "data-focus-key": "fixture-selected",
      "data-render-key": "fixture-selected",
      "data-selected": selected,
      "aria-pressed": selected === "b" ? "true" : "false",
    }, selected === "b" ? i18n.t("User") : i18n.t("All"));
    selectedButton.addEventListener("click", () => {
      ctx.ui.set("fixture:selected", ctx.ui.get("fixture:selected", "a") === "a" ? "b" : "a");
      ctx.rerender();
    });
    node.appendChild(selectedButton);
    node.appendChild(ui.h("button", {
      type: "button",
      "data-focus-key": "fixture-focus",
      "data-render-key": "fixture-focus",
    }, i18n.t("Refresh")));
    node.appendChild(ui.disclosure(ctx.ui, "fixture:details", i18n.t("Data table"), () => ui.h("p", null, i18n.t("No records"))));
    node.appendChild(ui.pager(ctx.ui, "fixture-list", ["a", "b", "c"], (item) => ui.h("span", { "data-render-key": "fixture-item:" + item }, item), 1, 1));
    for (const session of model.sessions) {
      const row = ui.h("div", { "data-render-key": "session:" + session.name }, "session:" + session.name);
      if (session.lastQueried !== undefined) {
        const text = session.lastQueried === null
          ? i18n.t("Never")
          : i18n.t("queried") + ":" + Math.max(0, Math.round((model.now - session.lastQueried) / 1000));
        row.appendChild(ui.h("span", { "data-render-key": "session-queried:" + session.name }, text));
      }
      if (session.wake !== undefined) {
        row.appendChild(ui.h("span", { "data-render-key": "session-wake:" + session.name }, i18n.t("wake {state}", { state: session.wake })));
      }
      node.appendChild(row);
    }
    if (model.shelvedAvailable && model.shelved.length > 0) {
      const change = model.shelved[0];
      node.appendChild(ui.h("div", { "data-render-key": "shelved" }, i18n.t(
        "{source} · sequence {sequence} · {failures} failures · {error} · last failed {time}",
        {
          source: change.source,
          sequence: change.sequence,
          failures: change.failures,
          error: change.lastError,
          time: change.lastFailedAt,
        },
      )));
    }
    for (const group of model.trains) {
      const box = ui.h("div", { "data-render-key": "trains:" + group.project });
      box.appendChild(ui.h("span", { "data-render-key": "trains-project:" + group.project }, "trains:" + group.project));
      if (group.unavailable) {
        box.appendChild(ui.h("span", { "data-render-key": "trains-unavailable:" + group.project }, i18n.t("Trains data unavailable.")));
      }
      if (group.stale) {
        const staleText = group.updatedAt
          ? i18n.t("Stale data, last updated {time}", { time: ui.absTime(group.updatedAt) })
          : i18n.t("Stale data");
        box.appendChild(ui.h("span", { "data-render-key": "trains-stale:" + group.project }, staleText));
      }
      if (group.fleetError) {
        box.appendChild(ui.h("span", { "data-render-key": "fleet-error:" + group.project }, i18n.t("Train status unavailable: {error}", { error: group.fleetError })));
      }
      if (group.reportError) {
        box.appendChild(ui.h("span", { "data-render-key": "report-error:" + group.project }, i18n.t("Recent landings unavailable: {error}", { error: group.reportError })));
      }
      for (const target of group.targets) {
        const detailText = target.detail
          ? [target.detail.head, target.detail.next_base, target.detail.phase, target.detail.segments.length].join("/")
          : "";
        box.appendChild(ui.h("span", {
          "data-render-key": "target:" + group.project + ":" + target.target,
        }, "target:" + target.target + "|" + i18n.t(target.status.label) +
          "|busy=" + target.busy + "|loading=" + target.loading +
          "|err=" + (target.detailError ? i18n.t("Train details unavailable: {error}", { error: target.detailError }) : "") +
          "|detail=" + detailText));
      }
      for (let index = 0; index < group.landings.length; index += 1) {
        const entry = group.landings[index];
        box.appendChild(ui.h("span", {
          "data-render-key": "landing:" + group.project + ":" + entry.target + ":" + index,
        }, "landing:" + entry.target + ":" + entry.segment_id));
      }
      node.appendChild(box);
    }
    return node;
  };
  const fixtureBlocks = (h, key, model, ctx) => {
    h.counts.blocks += 1;
    if (h.throwBlocks) throw new Error("blocks failed");
    h.ctx = ctx;
    h.lastModel = model;
    const blocks = [{
      key: "view",
      signature: patch.stableSignature(fixtureSignatureData(h, key, model, ctx)),
      build: () => {
        h.counts.builds += 1;
        if (h.throwBuild) throw new Error("build failed");
        return buildFixtureView(h, key, model, ctx);
      },
    }];
    if (key === "work") {
      blocks.push({
        key: "anchor",
        signature: patch.stableSignature({
          view: key,
          layout: ctx.layout,
          label: viewLabel(key),
          locale: ctx.locale,
          project: ctx.project,
        }),
        build: () => {
          const id = ctx.layout === "plan" ? "plan" : "board";
          return ui.h("section", { id, "data-render-key": "anchor" }, ui.h("h2", null, viewLabel(key) + " " + id));
        },
      });
    }
    return blocks;
  };
  const makeFixtureViews = (h) => ["now", "work", "audit", "stats"].map((key) => ({
    key,
    label: key === "now" ? "Now" : key === "work" ? "Work" : key === "audit" ? "Audit" : "Stats",
    badge(model) {
      h.counts.badge += 1;
      if (key === "work") {
        return { text: String(model.units.length), label: i18n.t("Units"), tone: h.workTone };
      }
      return null;
    },
    blocks(model, ctx) {
      return fixtureBlocks(h, key, model, ctx);
    },
  }));
  const makeHarness = (options) => {
    const opts = options || {};
    const h = {
      fakeNow: typeof opts.now === "number" ? opts.now : 1765000000000,
      calls: [],
      counts: { blocks: 0, builds: 0, badge: 0 },
      controllers: [],
      activeTimers: new Map(),
      throwBlocks: false,
      throwBuild: false,
      workTone: opts.workTone === undefined ? "warn" : opts.workTone,
      responder: typeof opts.responder === "function" ? opts.responder : null,
      flags: { failStorageGet: false, failStorageSet: false },
    };
    h.now = () => h.fakeNow;
    const store = new Map(Object.entries(opts.storageData || {}));
    h.storageData = store;
    h.storage = {
      getItem(key) {
        if (h.flags.failStorageGet) throw new Error("get failed");
        return store.has(key) ? store.get(key) : null;
      },
      setItem(key, value) {
        if (h.flags.failStorageSet) throw new Error("set failed");
        store.set(key, String(value));
      },
    };
    h.location = {
      search: opts.search || "",
      pathname: "/redesign/",
      href: "http://local/redesign/" + (opts.search || ""),
    };
    h.history = {
      calls: [],
      pushState(_state, _title, url) {
        h.history.calls.push(url);
        try {
          const resolved = new URL(String(url), "http://local/redesign/");
          h.location.pathname = resolved.pathname;
          h.location.search = resolved.search;
          h.location.href = resolved.href;
        } catch (_) {
          // Tests using a fake absolute URL can inspect calls directly.
        }
      },
    };
    h.timers = {
      setInterval(fn, ms) {
        const id = window.setInterval(fn, ms);
        h.activeTimers.set(id, "interval");
        return id;
      },
      clearInterval(id) {
        h.activeTimers.delete(id);
        window.clearInterval(id);
      },
      setTimeout(fn, ms) {
        const id = window.setTimeout(fn, ms);
        h.activeTimers.set(id, "timeout");
        return id;
      },
      clearTimeout(id) {
        h.activeTimers.delete(id);
        window.clearTimeout(id);
      },
    };
    h.fetchImpl = (input, init) => {
      const call = {
        url: String(input),
        method: init && init.method ? init.method : "GET",
        cache: init ? init.cache : undefined,
        accept: init && init.headers ? (init.headers.Accept || init.headers.accept) : undefined,
        headerKeys: init && init.headers ? Object.keys(init.headers) : [],
        signal: init ? init.signal : null,
        init: init || {},
        aborted: Boolean(init && init.signal && init.signal.aborted),
      };
      if (call.signal && typeof call.signal.addEventListener === "function") {
        call.signal.addEventListener("abort", () => {
          call.aborted = true;
          if (typeof call.onAbort === "function") call.onAbort();
        });
      }
      h.calls.push(call);
      if (typeof h.responder !== "function") {
        return Promise.reject(new Error("no responder"));
      }
      return Promise.resolve().then(() => h.responder(call, h));
    };
    h.setResponder = (fn) => { h.responder = fn; };
    h.dashboardCalls = () => h.calls.filter((call) => call.url === "/api/v1/dashboard" || call.url.startsWith("/api/v1/dashboard?"));
    h.observeCalls = () => h.calls.filter((call) => call.url.startsWith("/api/v1/observe/"));
    h.fleetCalls = () => h.calls.filter((call) => call.url.startsWith("/api/v1/observe/trains?"));
    h.reportCalls = () => h.calls.filter((call) => call.url.startsWith("/api/v1/observe/report?"));
    h.trainCalls = () => h.calls.filter((call) => call.url.startsWith("/api/v1/observe/trains/"));
    h.flush = async () => {
      for (let i = 0; i < 120; i += 1) await Promise.resolve();
    };
    h.advance = async (ms) => {
      h.fakeNow += ms;
      if (timerState && typeof timerState.advance === "function") {
        await timerState.advance(ms);
      }
      await h.flush();
    };
    h.setSearch = (search) => {
      h.location.search = search;
      h.location.href = "http://local/redesign/" + search;
    };
    h.popstate = (search) => {
      if (typeof search === "string") h.setSearch(search);
      window.dispatchEvent(new Event("popstate"));
    };
    h.resetShell = () => {
      document.body.innerHTML = initialBodyHTML;
      document.title = initialTitle;
    };
    h.views = makeFixtureViews(h);
    h.create = (overrides) => {
      const extra = overrides || {};
      const controller = kernel.createController({
        doc: document,
        win: window,
        fetchImpl: h.fetchImpl,
        now: h.now,
        timers: h.timers,
        storage: h.storage,
        history: h.history,
        location: h.location,
        views: extra.views || h.views,
        ...extra,
      });
      h.controller = controller;
      h.controllers.push(controller);
      return controller;
    };
    h.cleanup = async () => {
      for (const controller of h.controllers.splice(0)) {
        try {
          controller.stop();
        } catch (_) {
          // Keep cleaning other controllers.
        }
      }
      await h.flush();
    };
    h.resetShell();
    if (!opts.keepLocale) {
      i18n.setLocale(opts.locale || "en");
    }
    return h;
  };
`

func evaluateRedesignKernelChecksRaw(t *testing.T, ctx context.Context, body string) {
	t.Helper()
	const suffix = `
  return { failures: failures, checks: checks };
})()`
	got := homepageEval[redesignKernelCheckResult](t, ctx, redesignKernelHarnessPrefix+body+suffix)
	if len(got.Failures) != 0 {
		t.Errorf("kernel checks failed (%d of %d):\n%s", len(got.Failures), got.Checks, strings.Join(got.Failures, "\n"))
	}
	if got.Checks == 0 {
		t.Error("kernel test evaluated zero checks")
	}
}

func evaluateRedesignKernelChecks(t *testing.T, ctx context.Context, body string) {
	t.Helper()
	const preload = `
  await (await import("/redesign/trains-loader.js")).loadTrains();
`
	evaluateRedesignKernelChecksRaw(t, ctx, preload+body)
}

func TestRedesignKernel(t *testing.T) {
	t.Run("source boundaries", func(t *testing.T) {
		kernelSource := readSharedWebFile(t, "redesign/kernel.js")
		viewsSource := readSharedWebFile(t, "redesign/views.js")
		appSource := readSharedWebFile(t, "redesign/app.js")

		for _, want := range []string{
			"export function createController",
			`from "/shared/i18n.js"`,
			`from "./trains-loader.js"`,
			"requestObserveFleet", "requestObserveReport", "requestObserveTrain",
			"normalizeFleetView", "normalizeReportView", "normalizeTrainView",
			"createRenderer", "createUiStore", "stableSignature",
		} {
			if !strings.Contains(kernelSource, want) {
				t.Errorf("redesign/kernel.js missing %q", want)
			}
		}
		for _, want := range []string{
			`from "./model.js"`, `from "./patch.js"`, `from "./views.js"`,
			"devflow.dashboard.last-seen", "applyDocumentLanguage", "onLocale", "setLocale",
			"observeInFlight", "ensureTrainDetail", "popstate",
		} {
			if !strings.Contains(kernelSource, want) {
				t.Errorf("redesign/kernel.js missing %q", want)
			}
		}
		for _, forbidden := range []string{
			"/api/v1/observe", "innerHTML", "outerHTML", "insertAdjacentHTML",
			"XMLHttpRequest", "sample.js", "stress.js", "server.py",
			"devflow.prototype", "prototype-config", "data-theme",
		} {
			if strings.Contains(kernelSource, forbidden) {
				t.Errorf("redesign/kernel.js contains forbidden marker %q", forbidden)
			}
		}
		for _, forbidden := range []string{"fetch(", "localStorage", "sessionStorage", "setInterval", "setTimeout", "document.", "window."} {
			if strings.Contains(viewsSource, forbidden) {
				t.Errorf("redesign/views.js contains forbidden marker %q", forbidden)
			}
		}
		for _, want := range []string{
			"/shared/i18n.js", "applyDocumentLanguage", "./kernel.js", "createController", ".start()",
		} {
			if !strings.Contains(appSource, want) {
				t.Errorf("redesign/app.js missing %q", want)
			}
		}
		if strings.Contains(appSource, "Minimal entry") {
			t.Error("redesign/app.js still contains the placeholder comment")
		}
	})

	ctx := openRedesignKernelTestPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("setting kernel test viewport: %v", err)
	}

	t.Run("initial load and observe requests", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress"), mkUnit("example/web", 2, "Queued")] },
      }),
      fleetBody: fleetBody([fleetTarget("release/v1", 1, 0), fleetTarget("main", 0, 0)]),
      reportBody: reportBody([reportTarget("release/v1", [landing(42)])]),
    }),
  });
  h.create().start();
  await h.flush();

  const dashboards = h.dashboardCalls();
  eq(dashboards.length, 1, "initial dashboard request count");
  eq(dashboards[0].url, "/api/v1/dashboard", "initial dashboard URL");
  eq(dashboards[0].method, "GET", "dashboard method");
  eq(dashboards[0].cache, "no-store", "dashboard cache");
  check(typeof dashboards[0].accept === "string" && dashboards[0].accept !== "", "dashboard Accept header");
  check(Boolean(dashboards[0].signal), "dashboard abort signal");

  const observe = h.observeCalls();
  eq(observe.length, 3, "observe call count");
  eq(h.fleetCalls().length, 1, "fleet call count");
  eq(h.reportCalls().length, 1, "report call count");
  eq(h.trainCalls().length, 1, "busy target detail call count");
  for (const call of observe) {
    eq(call.method, "GET", "observe method " + call.url);
    eq(call.cache, "no-store", "observe cache " + call.url);
    eq(call.accept, "application/vnd.devflow.observe+json; version=1", "observe Accept " + call.url);
    eq(call.headerKeys, ["Accept"], "observe header keys " + call.url);
    check(Boolean(call.signal), "observe abort signal " + call.url);
  }
  eq(urlProject(h.fleetCalls()[0].url), "example/app", "fleet project");
  eq(urlProject(h.reportCalls()[0].url), "example/app", "report project");
  eq(urlTarget(h.trainCalls()[0].url), "release/v1", "busy target requested");

  const ctx = h.ctx;
  check(Boolean(ctx), "fixture received ctx");
  eq(ctx.view, "now", "ctx view");
  eq(ctx.project, "", "ctx project");
  eq(ctx.layout, "board", "ctx layout");
  eq(ctx.locale, "en", "ctx locale");
  eq(ctx.lastSeen, 0, "ctx lastSeen default");
  eq(ctx.model.projects, ["example/app"], "model projects");
  const group = ctx.model.trains[0];
  eq(group.project, "example/app", "train group project");
  eq(group.targets.length, 2, "train target count");
  const busyTarget = group.targets.find((target) => target.target === "release/v1");
  const idleTarget = group.targets.find((target) => target.target === "main");
  check(Boolean(busyTarget) && busyTarget.busy && busyTarget.detail !== null, "busy target has detail");
  eq(busyTarget.detail.head, "head-release/v1", "detail head normalized");
  eq(busyTarget.detail.segments.length, 1, "detail segments normalized");
  eq(busyTarget.loading, false, "busy target not loading");
  check(Boolean(idleTarget) && !idleTarget.busy && idleTarget.detail === null, "idle target detail not fetched");
  eq(group.landings.length, 1, "recent landing count");
  eq(group.landings[0].segment_id, 42, "recent landing segment");
  eq(document.getElementById("status").dataset.state, "ok", "status ok");
  eq(document.getElementById("status").textContent, "Updated", "status text");
  eq(document.title, "devflow Dashboard", "title without needs");
  const summary = document.querySelector('[data-render-key="fixture-summary"]');
  check(Boolean(summary) && summary.textContent.includes("target") === false, "fixture summary rendered");
  check((document.querySelector('[data-render-key="trains:example/app"]') || {}).textContent.includes("landing:release/v1:42"), "fixture shows landing");

  const beforeEnsure = h.trainCalls().length;
  const first = ctx.ensureTrainDetail("example/app", "main");
  const second = ctx.ensureTrainDetail("example/app", "main");
  check(first === second, "concurrent ensureTrainDetail reuses one promise");
  const results = await Promise.all([first, second]);
  await h.flush();
  eq(h.trainCalls().length, beforeEnsure + 1, "ensureTrainDetail requests once");
  check(Boolean(results[0]) && results[0].head === "head-main", "ensureTrainDetail returns detail");
  const updatedGroup = h.ctx.model.trains[0];
  const mainTarget = updatedGroup.targets.find((target) => target.target === "main");
  check(Boolean(mainTarget) && mainTarget.detail !== null && mainTarget.detail.head === "head-main", "ensure detail stored in model");
  await h.ctx.ensureTrainDetail("example/app", "main");
  await h.flush();
  eq(h.trainCalls().length, beforeEnsure + 1, "cached detail is not requested again");
  await h.cleanup();
`)
	})

	t.Run("refresh pause manual and timeout", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let version = 0;
  let mode = "ok";
  let pendingCall = null;
  const h = makeHarness();
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      if (mode === "pending") {
        pendingCall = call;
        return pendingResponse(call);
      }
      if (mode === "fail") return jsonResponse(500, {});
      version += 1;
      const units = [];
      for (let i = 0; i < version; i += 1) {
        units.push(mkUnit("example/app", version * 10 + i, "In progress"));
      }
      return jsonResponse(200, baseRaw({
        active: { tasks: [], units },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(h.dashboardCalls().length, 1, "initial auto load");
  eq(document.getElementById("status").dataset.state, "ok", "initial ok");

  await h.advance(5000);
  eq(h.dashboardCalls().length, 2, "auto refresh at five seconds");
  eq(h.fleetCalls().length, 2, "observe triggered per successful dashboard");
  eq(h.reportCalls().length, 2, "report triggered per successful dashboard");

  const toggle = document.getElementById("refresh-toggle");
  const refreshNow = document.getElementById("refresh-now");
  toggle.click();
  await h.flush();
  eq(toggle.getAttribute("aria-pressed"), "true", "paused pressed state");
  eq(toggle.textContent, "Resume", "paused toggle text");
  eq(toggle.getAttribute("aria-label"), "Resume refresh", "paused toggle accessible name");
  eq(document.getElementById("status").dataset.state, "paused", "paused status state");
  eq(document.getElementById("status").textContent, "Paused", "paused status text");
  await h.advance(5000);
  eq(h.dashboardCalls().length, 2, "paused skips auto refresh");

  refreshNow.click();
  await h.flush();
  eq(h.dashboardCalls().length, 3, "manual refresh while paused sends once");
  eq(toggle.getAttribute("aria-pressed"), "true", "manual refresh does not change pause");
  eq(document.getElementById("status").dataset.state, "paused", "paused remains after manual refresh");
  eq(h.fleetCalls().length, 3, "manual refresh triggers observe");

  toggle.click();
  await h.flush();
  eq(toggle.getAttribute("aria-pressed"), "false", "resumed pressed state");
  eq(toggle.textContent, "Pause", "resumed toggle text");
  eq(toggle.getAttribute("aria-label"), "Pause refresh", "resumed toggle accessible name");
  eq(document.getElementById("status").dataset.state, "ok", "resumed status state");
  await h.flush();
  eq(h.dashboardCalls().length, 3, "resume does not request immediately");
  await h.advance(4000);
  eq(h.dashboardCalls().length, 3, "resume waits for next cycle (4s)");
  await h.advance(1000);
  eq(h.dashboardCalls().length, 4, "next five second cycle refreshes");

  mode = "pending";
  refreshNow.click();
  await h.flush();
  eq(h.dashboardCalls().length, 5, "manual refresh starts one request");
  check(Boolean(pendingCall) && !pendingCall.aborted, "manual request is in flight");
  const pendingFirst = pendingCall;
  refreshNow.click();
  refreshNow.click();
  await h.flush();
  eq(h.dashboardCalls().length, 5, "manual refresh while running does not stack");
  pendingFirst.resolve(jsonResponse(200, baseRaw({
    active: { tasks: [], units: [mkUnit("example/app", 99, "In progress")] },
  })));
  await h.flush();
  eq(document.getElementById("status").dataset.state, "ok", "in-flight manual refresh completes");
  check(document.getElementById("status").textContent === "Updated", "in-flight manual refresh status text");
  eq(h.dashboardCalls().length, 5, "no duplicate after resolve");

  mode = "pending";
  refreshNow.click();
  await h.flush();
  const timeoutCall = pendingCall;
  eq(h.dashboardCalls().length, 6, "timeout request started");
  const oldNode = document.querySelector('[data-block-key="view"]');
  const oldSummary = document.querySelector('[data-render-key="fixture-summary"]').textContent;
  await h.advance(10000);
  check(timeoutCall.aborted, "ten second timeout aborts request");
  eq(document.getElementById("status").dataset.state, "stale", "timeout enters stale");
  eq(document.getElementById("status").textContent, "The service did not answer in 10 seconds", "timeout stale text");
  eq(document.getElementById("status").getAttribute("title"), "The service did not answer in 10 seconds",
    "timeout tooltip");
  check(document.getElementById("status-time").textContent.startsWith("content from "), "timeout shows the content age");
  check(document.querySelector('[data-block-key="view"]') === oldNode, "timeout keeps old node");
  eq(document.querySelector('[data-render-key="fixture-summary"]').textContent, oldSummary, "timeout keeps old content");
  i18n.setLocale("zh");
  await h.flush();
  eq(document.getElementById("status").textContent, "服务 10 秒内没有应答", "Chinese timeout text");
  i18n.setLocale("en");
  await h.flush();

  mode = "fail";
  await controller.refreshNow();
  await h.flush();
  eq(document.getElementById("status").textContent, "Cannot reach the service",
    "a failed read after a timeout says the service cannot be reached");

  mode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(document.getElementById("status").dataset.state, "ok", "success after timeout recovers");
  eq(document.getElementById("status").textContent, "Updated", "recover status text");
  eq(h.dashboardCalls().length, 8, "manual recovery sends one request");
  await h.cleanup();
`)
	})

	t.Run("pause keeps in-flight dashboard and cadence", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let pendingAuto = null;
  const h = makeHarness();
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      if (pendingAuto === null && h.dashboardCalls().length === 2) {
        pendingAuto = call;
        return pendingResponse(call);
      }
      return jsonResponse(200, baseRaw({
        active: { tasks: [], units: [mkUnit("example/app", h.dashboardCalls().length, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(h.dashboardCalls().length, 1, "initial load sent once");
  eq(document.getElementById("status").dataset.state, "ok", "initial ok");

  await h.advance(2000);
  eq(h.dashboardCalls().length, 1, "no request before first interval");
  await h.advance(3000);
  eq(h.dashboardCalls().length, 2, "auto request starts at five seconds");
  check(Boolean(pendingAuto) && !pendingAuto.aborted, "auto request pending");
  const inFlight = pendingAuto;

  const toggle = document.getElementById("refresh-toggle");
  toggle.click();
  await h.flush();
  eq(toggle.getAttribute("aria-pressed"), "true", "paused while request in flight");
  eq(document.getElementById("status").dataset.state, "paused", "paused state while in flight");
  check(!inFlight.aborted && !inFlight.signal.aborted, "pause does not abort in-flight dashboard request");
  eq(h.dashboardCalls().length, 2, "pause does not start another request");

  inFlight.resolve(jsonResponse(200, baseRaw({
    active: { tasks: [], units: [mkUnit("example/app", 77, "In progress")] },
  })));
  await h.flush();
  eq(h.dashboardCalls().length, 2, "resolving in-flight request sends no duplicate");
  eq(document.getElementById("status").dataset.state, "paused", "in-flight result keeps paused state");
  eq(document.getElementById("status").textContent, "Paused", "in-flight result keeps paused text");
  check(document.querySelector('[data-render-key="fixture-summary"]').textContent.includes("units=1"), "in-flight result commits content");

  await h.advance(2000);
  eq(h.dashboardCalls().length, 2, "no auto request between intervals");
  await h.advance(3000);
  eq(h.dashboardCalls().length, 2, "paused tick does not refresh");
  await h.advance(2000);
  eq(h.dashboardCalls().length, 2, "still paused past the next interval");

  toggle.click();
  await h.flush();
  eq(toggle.getAttribute("aria-pressed"), "false", "resumed");
  eq(document.getElementById("status").dataset.state, "ok", "resumed status ok");
  eq(h.dashboardCalls().length, 2, "resume does not request immediately");
  await h.advance(2000);
  eq(h.dashboardCalls().length, 2, "resume keeps interval cadence before next tick");
  await h.advance(1000);
  eq(h.dashboardCalls().length, 3, "next tick follows original five second cadence");
  await h.cleanup();
`)
	})

	t.Run("stale states preserve content", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let mode = "ok";
  let version = 0;
  const h = makeHarness();
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      if (mode === "http500") return jsonResponse(500, {});
      if (mode === "network") return Promise.reject(new Error("offline"));
      if (mode === "404other") return jsonResponse(404, { type: "urn:devflow:not-found" });
      if (mode === "badjson") return badJSONResponse(200);
      if (mode === "badshape") return jsonResponse(200, { projects: [] });
      if (mode === "badactive") {
        return jsonResponse(200, baseRaw({ active: { units: [] } }));
      }
      version += 1;
      const units = [];
      for (let i = 0; i < version; i += 1) {
        units.push(mkUnit("example/app", version * 10 + i, "In progress"));
      }
      return jsonResponse(200, baseRaw({
        active: { tasks: [], units },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(document.getElementById("status").dataset.state, "ok", "initial ok");
  const oldNode = document.querySelector('[data-block-key="view"]');
  const oldSummary = document.querySelector('[data-render-key="fixture-summary"]').textContent;
  check(oldSummary.includes("units=1"), "initial summary units");
  const oldTitle = document.getElementById("status-time").getAttribute("title");
  check(typeof oldTitle === "string" && oldTitle.length > 0, "initial status time title");
  const oldObserve = h.observeCalls().length;

  const failWith = async (nextMode, label) => {
    mode = nextMode;
    controller.refreshNow();
    await h.flush();
    eq(document.getElementById("status").dataset.state, "stale", label + " state stale");
    eq(document.getElementById("status").textContent, "Cannot reach the service", label + " stale text");
    check(document.querySelector('[data-block-key="view"]') === oldNode, label + " keeps node");
    eq(document.querySelector('[data-render-key="fixture-summary"]').textContent, oldSummary, label + " keeps content");
    eq(h.observeCalls().length, oldObserve, label + " does not trigger observe");
    eq(document.getElementById("status-time").getAttribute("title"), oldTitle, label + " keeps content time");
    check(document.getElementById("status-time").textContent.startsWith("content from "), label + " shows content age");
  };
  await failWith("http500", "500");
  await failWith("network", "network");
  await failWith("404other", "404 other problem");
  await failWith("badjson", "parse failure");
  await failWith("badshape", "missing arrays");
  await failWith("badactive", "missing active tasks");

  mode = "ok";
  h.throwBuild = true;
  controller.refreshNow();
  await h.flush();
  eq(document.getElementById("status").dataset.state, "stale", "render failure stale");
  eq(document.getElementById("status").textContent, "Cannot display data", "render failure text");
  check(document.querySelector('[data-block-key="view"]') === oldNode, "render failure keeps node");
  eq(document.querySelector('[data-render-key="fixture-summary"]').textContent, oldSummary, "render failure keeps content");
  eq(h.observeCalls().length, oldObserve, "render failure does not trigger observe");

  h.throwBuild = false;
  const oldFakeNow = h.fakeNow;
  h.fakeNow += 2000;
  controller.refreshNow();
  await h.flush();
  eq(document.getElementById("status").dataset.state, "ok", "recovery ok");
  eq(document.getElementById("status").textContent, "Updated", "recovery text");
  const newNode = document.querySelector('[data-block-key="view"]');
  check(Boolean(newNode), "recovery commits content");
  const newSummary = document.querySelector('[data-render-key="fixture-summary"]').textContent;
  check(newSummary.includes("units=3"), "recovery updates model");
  const newTitle = document.getElementById("status-time").getAttribute("title");
  check(newTitle !== oldTitle, "recovery updates content time");
  check(document.getElementById("status-time").textContent.endsWith(" ago"), "recovery shows updated age");
  check(h.fakeNow > oldFakeNow, "fake clock advanced");
  await h.cleanup();
`)
	})

	t.Run("first load failure and first render failure", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let mode = "fail";
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      if (mode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, baseRaw({ active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] } }));
    }
    if (call.url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(call.url)));
    if (call.url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (call.url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  let controller = h.create();
  controller.start();
  await h.flush();
  eq(document.getElementById("status").dataset.state, "error", "first failure has nothing to show");
  eq(document.getElementById("status").textContent, "Cannot reach the service", "first failure stale text");
  eq(document.getElementById("content").children.length, 0, "first failure has empty content");
  eq(document.getElementById("status-time").textContent, "", "first failure has no content age");
  eq(document.getElementById("status-time").getAttribute("title"), null, "first failure has no content title");
  eq(h.observeCalls().length, 0, "first failure does not request observe");

  mode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(document.getElementById("status").dataset.state, "ok", "first recovery ok");
  eq(h.observeCalls().length, 2, "first recovery triggers observe");
  await h.cleanup();

  const h2 = makeHarness();
  h2.throwBuild = true;
  h2.setResponder(baseResponder({ raw: baseRaw({ active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] } }) }));
  controller = h2.create();
  controller.start();
  await h2.flush();
  eq(document.getElementById("status").dataset.state, "error", "first render failure has nothing to show");
  eq(document.getElementById("status").textContent, "Cannot display data", "first render failure text");
  eq(document.getElementById("content").children.length, 0, "first render failure has empty content");
  h2.throwBuild = false;
  controller.refreshNow();
  await h2.flush();
  eq(document.getElementById("status").dataset.state, "ok", "render recovery ok");
  check(document.querySelector('[data-block-key="view"]') !== null, "render recovery shows view");
  await h2.cleanup();

  const h3 = makeHarness();
  let firstCall = null;
  h3.setResponder((call) => {
    if (!call.url.startsWith("/api/v1/dashboard")) return jsonResponse(404, {});
    firstCall = call;
    return pendingResponse(call);
  });
  h3.create().start();
  await h3.flush();
  eq(document.getElementById("status").dataset.state, "loading", "first request pending");
  await h3.advance(10000);
  check(Boolean(firstCall) && firstCall.aborted, "the first request times out");
  eq(document.getElementById("status").dataset.state, "error", "a first request that times out has nothing to show");
  eq(document.getElementById("status").textContent, "The service did not answer in 10 seconds", "first timeout text");
  eq(document.getElementById("content").children.length, 0, "first timeout has empty content");
  eq(document.getElementById("status-time").textContent, "", "first timeout has no content age");
  await h3.cleanup();
`)
	})

	t.Run("unknown project and no projects", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const knownRaw = baseRaw({
    projects: ["example/app", "ghost/app"],
    active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
  });
  const h = makeHarness({ search: "?project=ghost%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      if (url.includes("ghost")) return jsonResponse(404, { type: "urn:devflow:unknown-project", detail: "ghost/app" });
      return jsonResponse(200, knownRaw);
    }
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(h.dashboardCalls().length, 1, "unknown dashboard requests");
  eq(h.dashboardCalls()[0].url, "/api/v1/dashboard?project=ghost%2Fapp", "unknown dashboard URL");
  eq(document.getElementById("status").dataset.state, "unknown-project", "unknown state");
  eq(document.getElementById("status").textContent, "Project ghost/app is not registered.", "unknown text");
  eq(document.querySelector('[data-block-key="notice"]').textContent, "Project ghost/app is not registered.", "unknown notice");
  check(document.querySelector('[data-block-key="view"]') === null, "unknown hides views");
  eq(h.observeCalls().length, 0, "unknown does not request observe");
  eq(document.title, "devflow Dashboard", "unknown title");
  eq(document.getElementById("status-time").textContent, "", "unknown has no content age");
  check(document.querySelector('#projects [data-focus-key="project:all"]') !== null, "unknown shows All projects link");

  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  eq(document.documentElement.lang, "zh-CN", "unknown zh html lang");
  eq(document.getElementById("status").textContent, "项目 ghost/app 没有登记。", "unknown zh text");
  eq(document.querySelector('[data-block-key="notice"]').textContent, "项目 ghost/app 没有登记。", "unknown zh notice");
  eq(document.querySelector('#language [data-focus-key="language:zh"]').getAttribute("aria-pressed"), "true", "unknown zh pressed");
  eq(h.dashboardCalls().length, 1, "language switch does not refetch unknown");
  eq(h.observeCalls().length, 0, "language switch does not observe unknown");
  eq(Array.from(i18n.missingKeys()).length, 0, "unknown zh has no missing keys");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();

  h.popstate("?project=example%2Fapp");
  await h.flush();
  eq(h.dashboardCalls().length, 2, "popstate fallback reloads dashboard");
  eq(h.dashboardCalls()[1].url, "/api/v1/dashboard?project=example%2Fapp", "popstate project URL");
  eq(document.getElementById("status").dataset.state, "ok", "known project recovers");
  check(document.querySelector('[data-block-key="view"]') !== null, "known project shows view");
  check(document.querySelector('[data-block-key="notice"]') === null, "known project removes notice");
  check(h.fleetCalls().length >= 1, "known project observes fleet");
  check(h.reportCalls().length >= 1, "known project observes report");

  const observeBeforeGhost = h.observeCalls().length;
  document.querySelector('#projects [data-focus-key="project:ghost/app"]').click();
  await h.flush();
  eq(h.dashboardCalls().length, 3, "project switch to unknown loads dashboard");
  eq(h.dashboardCalls()[2].url, "/api/v1/dashboard?project=ghost%2Fapp", "unknown project URL");
  eq(document.getElementById("status").dataset.state, "unknown-project", "switch to unknown state");
  eq(document.querySelector('[data-block-key="notice"]').textContent, "Project ghost/app is not registered.", "switch unknown notice");
  check(document.querySelector('[data-block-key="view"]') === null, "switch unknown hides previous view");
  eq(h.observeCalls().length, observeBeforeGhost, "switch unknown does not observe");
  await h.cleanup();

  const h2 = makeHarness({ responder: baseResponder({ raw: baseRaw({ projects: [] }) }) });
  const controller2 = h2.create();
  controller2.start();
  await h2.flush();
  eq(document.getElementById("status").dataset.state, "no-projects", "no projects state");
  eq(document.getElementById("status").textContent, "No projects registered", "no projects text");
  eq(document.querySelector('[data-block-key="notice"]').textContent, "No projects registered", "no projects notice");
  eq(h2.observeCalls().length, 0, "no projects does not request observe");
  eq(h2.dashboardCalls().length, 1, "no projects dashboard requests");
  eq(document.querySelector("#projects .project-only").textContent, "No projects registered", "no projects project label");
  eq(document.title, "devflow Dashboard", "no projects title");
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h2.flush();
  eq(document.getElementById("status").textContent, "没有登记过项目", "no projects zh text");
  eq(document.querySelector('[data-block-key="notice"]').textContent, "没有登记过项目", "no projects zh notice");
  eq(document.querySelector("#projects .project-only").textContent, "没有登记过项目", "no projects zh project label");
  eq(h2.dashboardCalls().length, 1, "no projects language switch does not refetch");
  eq(h2.observeCalls().length, 0, "no projects language switch does not observe");
  eq(Array.from(i18n.missingKeys()).length, 0, "no projects zh has no missing keys");
  await h2.cleanup();

  const h3 = makeHarness({ search: "?project=ghost%2Fapp" });
  h3.setResponder(baseResponder({ dashboard: () => jsonResponse(404, { type: "urn:devflow:not-found" }) }));
  const controller3 = h3.create();
  controller3.start();
  await h3.flush();
  eq(document.getElementById("status").dataset.state, "error", "404 without problem type is a failed read");
  eq(document.getElementById("status").textContent, "Cannot reach the service", "404 other text");
  eq(h3.observeCalls().length, 0, "404 other does not observe");
  await h3.cleanup();
`)
	})

	t.Run("leaving views cancels in-flight observe", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const exerciseTransition = async (mode) => {
    const pending = { fleet: [], report: [], train: [] };
    let dashboardMode = "ok";
    const deferred = (list, call) => {
      let resolve;
      const promise = new Promise((done) => { resolve = done; });
      list.push({ call: call, resolve: resolve });
      return promise;
    };
    const h = makeHarness();
    h.setResponder((call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) {
        if (dashboardMode === "unknown") return jsonResponse(404, { type: "urn:devflow:unknown-project" });
        if (dashboardMode === "none") return jsonResponse(200, baseRaw({ projects: [] }));
        return jsonResponse(200, baseRaw({
          projects: ["example/app"],
          active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
        }));
      }
      if (url.startsWith("/api/v1/observe/trains?")) return deferred(pending.fleet, call);
      if (url.startsWith("/api/v1/observe/report?")) return deferred(pending.report, call);
      if (url.startsWith("/api/v1/observe/trains/")) return deferred(pending.train, call);
      return jsonResponse(404, {});
    });
    const controller = h.create();
    controller.start();
    await h.flush();
    eq(h.dashboardCalls().length, 1, mode + ": initial dashboard");
    eq(pending.fleet.length, 1, mode + ": fleet request started");
    eq(pending.report.length, 1, mode + ": report request started");
    const detailWork = h.ctx.ensureTrainDetail("example/app", "release/v1");
    check(detailWork instanceof Promise, mode + ": ensureTrainDetail returns a promise");
    await h.flush();
    eq(pending.train.length, 1, mode + ": detail request started");

    dashboardMode = mode;
    await h.advance(5000);
    await h.flush();
    const expectedState = mode === "unknown" ? "unknown-project" : "no-projects";
    eq(document.getElementById("status").dataset.state, expectedState, mode + ": transition state");
    check(document.querySelector('[data-block-key="view"]') === null, mode + ": transition hides view");
    check(pending.fleet[0].call.aborted, mode + ": fleet aborted on transition");
    check(pending.report[0].call.aborted, mode + ": report aborted on transition");
    check(pending.train[0].call.aborted, mode + ": detail aborted on transition");
    const observeCount = h.observeCalls().length;
    const dashboardCount = h.dashboardCalls().length;
    const buildsAfterTransition = h.counts.builds;

    pending.fleet[0].resolve(jsonResponse(200, fleetBody([fleetTarget("late/v1", 1, 0)])));
    pending.report[0].resolve(jsonResponse(200, reportBody([reportTarget("late/v1", [landing(42)])])));
    pending.train[0].resolve(jsonResponse(200, trainBody("release/v1")));
    await h.flush();
    eq(await detailWork, null, mode + ": late detail resolves null after transition");
    eq(pending.train.length, 1, mode + ": late fleet result starts no detail after transition");
    eq(document.getElementById("status").dataset.state, expectedState, mode + ": late results keep transition state");
    eq(h.counts.builds, buildsAfterTransition, mode + ": late results do not render");
    eq(h.observeCalls().length, observeCount, mode + ": late results send no observe requests");
    eq(h.dashboardCalls().length, dashboardCount, mode + ": transition sends no unexpected dashboard request");

    const afterTransitionDetail = h.ctx.ensureTrainDetail("example/app", "release/v1");
    await h.flush();
    eq(pending.train.length, 1, mode + ": ensureTrainDetail after transition sends no detail request");
    eq(await Promise.race([afterTransitionDetail, Promise.resolve("pending")]), null,
      mode + ": ensureTrainDetail after transition returns null");
    eq(h.observeCalls().length, observeCount, mode + ": ensureTrainDetail after transition sends no observe calls");

    dashboardMode = "ok";
    controller.refreshNow();
    await h.flush();
    eq(document.getElementById("status").dataset.state, "ok", mode + ": recovery status");
    check(document.querySelector('[data-block-key="view"]') !== null, mode + ": recovery shows view");
    eq(pending.fleet.length, 2, mode + ": recovery starts a new fleet round");
    eq(pending.report.length, 2, mode + ": recovery starts a new report round");
    eq(pending.train.length, 1, mode + ": recovery waits for observe before starting detail");
    check(h.lastModel && h.lastModel.trains.every((group) =>
      group.targets.length === 0 && group.landings.length === 0),
      mode + ": recovery dashboard starts without late observe cache");
    let recoveryText = document.getElementById("content").textContent || "";
    check(!recoveryText.includes("late/v1") && !recoveryText.includes("landing:release/v1:42"),
      mode + ": late observe target and landing stay out of the recovery cache");
    pending.fleet[1].resolve(jsonResponse(200, fleetBody([fleetTarget("release/v1", 1, 0)])));
    await h.flush();
    eq(pending.train.length, 1, mode + ": fleet alone does not start detail before report resolves");
    check(h.lastModel && h.lastModel.trains.every((group) => group.targets.length === 0),
      mode + ": fleet alone stays out of the observe cache until report resolves");
    recoveryText = document.getElementById("content").textContent || "";
    check(!recoveryText.includes("target:release/v1") && !recoveryText.includes("late/v1"),
      mode + ": partial fleet result does not render before report resolves");
    pending.report[1].resolve(jsonResponse(200, reportBody([reportTarget("release/v1", [landing(77)])])));
    await h.flush();
    eq(pending.train.length, 2, mode + ": report completion starts the new detail round");
    check(h.lastModel && h.lastModel.trains[0] && h.lastModel.trains[0].targets[0] &&
      h.lastModel.trains[0].targets[0].detail === null,
      mode + ": recovery model keeps no late detail in observe cache");
    recoveryText = document.getElementById("content").textContent || "";
    check(recoveryText.includes("target:release/v1"), mode + ": recovery renders fleet before detail");
    check(recoveryText.includes("landing:release/v1:77"), mode + ": recovery renders the new report landing");
    check(!recoveryText.includes("landing:release/v1:42") && !recoveryText.includes("late/v1"),
      mode + ": recovery keeps late landing 42 and target out of content");
    check(!recoveryText.includes("detail=head-release/v1"),
      mode + ": recovery does not render late detail before it resolves");
    pending.train[1].resolve(jsonResponse(200, trainBody("release/v1")));
    await h.flush();
    const recoveredText = document.getElementById("content").textContent || "";
    check(recoveredText.includes("landing:release/v1:77"), mode + ": recovery report renders landings");
    check(recoveredText.includes("detail=head-release/v1"), mode + ": recovery detail renders on completion");
    check(h.lastModel && h.lastModel.trains[0] && h.lastModel.trains[0].targets[0] &&
      h.lastModel.trains[0].targets[0].detail &&
      h.lastModel.trains[0].targets[0].detail.head === "head-release/v1",
      mode + ": recovery model includes the new detail");
    await h.cleanup();
  };
  await exerciseTransition("unknown");
  await exerciseTransition("none");
`)
	})

	t.Run("observe failures stay local", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let fleetMode = "ok";
  let reportMode = "ok";
  let trainMode = "ok";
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
      if (trainMode === "pending") return pendingResponse(call);
      if (trainMode === "unavailable") return jsonResponse(404, {});
      if (trainMode === "http500") return jsonResponse(500, {});
      if (trainMode === "schema") return jsonResponse(200, { schema: "bad" });
      return jsonResponse(200, trainBody(urlTarget(url)));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      if (fleetMode === "pending") return pendingResponse(call);
      if (fleetMode === "schema") return jsonResponse(200, { schema: "bad" });
      if (fleetMode === "unavailable") return jsonResponse(404, {});
      return jsonResponse(200, fleetBody([fleetTarget("release/v1", 1, 0), fleetTarget("main", 0, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      if (reportMode === "pending") return pendingResponse(call);
      if (reportMode === "http500") return jsonResponse(500, {});
      if (reportMode === "schema") return jsonResponse(200, { schema: "bad" });
      if (reportMode === "unavailable") return jsonResponse(404, {});
      return jsonResponse(200, reportBody([reportTarget("release/v1", [landing(reportMode === "new" ? 43 : 42)])]));
    }
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  const statusState = () => document.getElementById("status").dataset.state;
  const statusText = () => document.getElementById("status").textContent;
  const timeTitle = () => document.getElementById("status-time").getAttribute("title");
  const contentText = () => document.getElementById("content").textContent;

  eq(statusState(), "ok", "initial ok");
  eq(statusText(), "Updated", "initial updated");
  check(contentText().includes("landing:release/v1:42"), "initial landing rendered");
  check(h.ctx.model.trains[0].stale === false, "initial trains not stale");

  fleetMode = "pending";
  reportMode = "new";
  controller.refreshNow();
  await h.flush();
  const afterDashTitle = timeTitle();
  const afterDashTime = h.fakeNow;
  const pendingFleet = h.fleetCalls().slice(-1)[0];
  check(Boolean(pendingFleet && typeof pendingFleet.resolve === "function"), "fleet request pending");
  h.fakeNow += 3000;
  pendingFleet.resolve(jsonResponse(500, {}));
  await h.flush();
  eq(statusState(), "ok", "fleet failure keeps header ok");
  eq(statusText(), "Updated", "fleet failure keeps header text");
  eq(timeTitle(), afterDashTitle, "fleet failure keeps content time title");
  check(afterDashTime <= h.fakeNow, "clock moved between dashboard and observe failure");
  check(contentText().includes("landing:release/v1:43"), "report update survives fleet failure");
  check(contentText().includes("target:release/v1"), "old fleet target survives fleet failure");
  check(contentText().includes("Train status unavailable: Observe request failed (HTTP 500)"), "fleet error rendered");
  check(contentText().includes("Stale data, last updated"), "stale label rendered");
  check(h.ctx.model.trains[0].stale === true, "model marked stale");
  eq(h.ctx.model.trains[0].targets.length, 2, "old fleet targets kept");
  check(h.ctx.model.trains[0].targets.find((target) => target.target === "release/v1").detail !== null, "old detail kept");

  const dashboardBeforeLang = h.dashboardCalls().length;
  const observeBeforeLang = h.observeCalls().length;
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  eq(statusState(), "ok", "observe failure zh header ok");
  eq(statusText(), "已更新", "observe failure zh header text");
  eq(timeTitle(), afterDashTitle, "observe failure zh content time unchanged");
  check(contentText().includes("数据已过期，最近更新于"), "stale label localized");
  check(contentText().includes("读不到合并列车的状态：observe 请求失败（HTTP 500）"), "fleet error localized");
  eq(h.dashboardCalls().length, dashboardBeforeLang, "language switch does not refetch dashboard");
  eq(h.observeCalls().length, observeBeforeLang, "language switch does not refetch observe");
  eq(Array.from(i18n.missingKeys()).length, 0, "observe zh has no missing keys");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();

  fleetMode = "ok";
  reportMode = "unavailable";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "report 404 keeps header ok");
  check(contentText().includes("landing:release/v1:43"), "old landing kept on report 404");
  check(contentText().includes("Recent landings unavailable: Trains data unavailable."), "report 404 error");
  check(contentText().includes("target:main"), "fleet refresh visible beside report failure");
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  check(contentText().includes("读不到最近的落地：读不到合并列车的数据。"), "report 404 error localized");
  eq(Array.from(i18n.missingKeys()).length, 0, "report 404 zh has no missing keys");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();

  fleetMode = "ok";
  reportMode = "http500";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "report 500 keeps header ok");
  check(contentText().includes("landing:release/v1:43"), "old landing kept on report 500");
  check(contentText().includes("Recent landings unavailable: Observe request failed (HTTP 500)"), "report 500 error");
  check(h.ctx.model.trains[0].stale === true, "report 500 marks stale");

  reportMode = "ok";
  fleetMode = "schema";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "schema mismatch keeps header ok");
  check(contentText().includes("Train status unavailable: Unexpected observe response"), "schema mismatch error");
  check(contentText().includes("target:release/v1"), "old fleet kept on schema mismatch");
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  check(contentText().includes("observe 响应不符合预期"), "schema mismatch error localized");
  eq(Array.from(i18n.missingKeys()).length, 0, "schema zh has no missing keys");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();

  fleetMode = "ok";
  reportMode = "schema";
  controller.refreshNow();
  await h.flush();
  check(contentText().includes("Recent landings unavailable: Unexpected observe response"), "report schema mismatch error");
  check(contentText().includes("landing:release/v1:42"), "old landing kept on report schema mismatch");

  fleetMode = "ok";
  reportMode = "ok";
  controller.refreshNow();
  await h.flush();
  check(!contentText().includes("Stale data"), "recovery clears stale");
  check(!contentText().includes("unavailable"), "recovery clears errors");
  eq(h.ctx.model.trains[0].stale, false, "recovery clears model stale");
  check(contentText().includes("landing:release/v1:42"), "recovery refreshes report");
  eq(statusState(), "ok", "recovery keeps header ok");

  fleetMode = "unavailable";
  reportMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "fleet 404 keeps header ok");
  check(contentText().includes("target:release/v1"), "old fleet targets kept on fleet 404");
  check(contentText().includes("Train status unavailable: Trains data unavailable."), "fleet 404 unavailable error");
  check(contentText().includes("landing:release/v1:42"), "report survives fleet 404");
  check(h.ctx.model.trains[0].stale === true, "fleet 404 with old content is stale");
  check(h.ctx.model.trains[0].unavailable === false, "single fleet 404 is not total unavailable");

  fleetMode = "unavailable";
  reportMode = "unavailable";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "both 404 keeps header ok");
  check(h.ctx.model.trains[0].unavailable === true, "both 404 with old content unavailable");
  check(h.ctx.model.trains[0].stale === true, "both 404 with old content stale");
  check(contentText().includes("target:release/v1"), "old fleet targets kept on both 404");
  check(contentText().includes("landing:release/v1:42"), "old landing kept on both 404");
  check(contentText().includes("Trains data unavailable."), "both 404 with old content shows unavailable");
  check(contentText().includes("Stale data, last updated"), "both 404 with old content keeps stale label");

  fleetMode = "ok";
  reportMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(h.ctx.model.trains[0].unavailable, false, "unavailable clears after recovery");
  eq(h.ctx.model.trains[0].stale, false, "stale clears after both 404 recovery");
  check(contentText().includes("landing:release/v1:42"), "recovery after both 404 keeps landing");

  document.getElementById("refresh-toggle").click();
  await h.flush();
  eq(statusState(), "paused", "paused before report timeout");
  reportMode = "pending";
  controller.refreshNow();
  await h.flush();
  const timeoutReport = h.reportCalls().slice(-1)[0];
  check(Boolean(timeoutReport && typeof timeoutReport.resolve === "function"), "report request pending");
  await h.advance(10000);
  check(timeoutReport.aborted, "report timeout aborts request");
  check(contentText().includes("landing:release/v1:42"), "report timeout keeps old landing");
  check(contentText().includes("Recent landings unavailable: Request timed out"), "report timeout error");
  eq(statusState(), "paused", "report timeout does not change paused state");
  eq(contentText().includes("Train status unavailable"), false, "report timeout keeps fleet success");
  document.getElementById("refresh-toggle").click();
  await h.flush();
  reportMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "recovered after report timeout");
  check(!contentText().includes("Request timed out"), "report timeout error cleared");
  eq(h.ctx.model.trains[0].stale, false, "report timeout stale cleared");

  document.getElementById("refresh-toggle").click();
  await h.flush();
  eq(statusState(), "paused", "paused before observe timeout");
  fleetMode = "pending";
  controller.refreshNow();
  await h.flush();
  const pausedTitle = timeTitle();
  const timeoutFleet = h.fleetCalls().slice(-1)[0];
  await h.advance(10000);
  check(timeoutFleet.aborted, "observe timeout aborts fleet request");
  check(contentText().includes("Train status unavailable: Request timed out"), "observe timeout message");
  eq(statusState(), "paused", "observe timeout does not change header state");
  eq(statusText(), "Paused", "observe timeout does not change header text");
  eq(timeTitle(), pausedTitle, "observe timeout does not change content time");
  check(h.ctx.model.trains[0].targets.length === 2, "observe timeout keeps old fleet");
  document.getElementById("refresh-toggle").click();
  await h.flush();
  fleetMode = "ok";
  reportMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "resumed after observe timeout");
  check(!contentText().includes("Request timed out"), "timeout error cleared on recovery");

  trainMode = "http500";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "detail failure keeps header ok");
  check(contentText().includes("Train details unavailable: Observe request failed (HTTP 500)"), "detail failure error");
  const releaseTarget = h.ctx.model.trains[0].targets.find((target) => target.target === "release/v1");
  check(Boolean(releaseTarget) && releaseTarget.detail !== null && releaseTarget.detail.head === "head-release/v1", "old detail kept on failure");
  check(contentText().includes("head-release/v1"), "old detail rendered on failure");
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  check(contentText().includes("读不到合并列车的明细：observe 请求失败（HTTP 500）"), "detail error localized");
  eq(Array.from(i18n.missingKeys()).length, 0, "detail zh has no missing keys");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();
  trainMode = "ok";
  controller.refreshNow();
  await h.flush();
  check(!contentText().includes("Train details unavailable"), "detail error cleared on recovery");
  check(!contentText().includes("Stale data"), "detail recovery clears stale");

  trainMode = "unavailable";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "detail 404 keeps header ok");
  check(contentText().includes("Train details unavailable: Trains data unavailable."), "detail 404 error");
  const releaseAfter404 = h.ctx.model.trains[0].targets.find((target) => target.target === "release/v1");
  check(Boolean(releaseAfter404) && releaseAfter404.detail !== null && releaseAfter404.detail.head === "head-release/v1", "old detail kept on 404");
  check(h.ctx.model.trains[0].stale === true, "detail 404 marks stale");
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  check(contentText().includes("读不到合并列车的明细：读不到合并列车的数据。"), "detail 404 localized");
  eq(Array.from(i18n.missingKeys()).length, 0, "detail 404 zh has no missing keys");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();

  trainMode = "schema";
  controller.refreshNow();
  await h.flush();
  eq(statusState(), "ok", "detail schema keeps header ok");
  check(contentText().includes("Train details unavailable: Unexpected observe response"), "detail schema error");
  const releaseAfterSchema = h.ctx.model.trains[0].targets.find((target) => target.target === "release/v1");
  check(Boolean(releaseAfterSchema) && releaseAfterSchema.detail !== null && releaseAfterSchema.detail.head === "head-release/v1", "old detail kept on schema mismatch");

  trainMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(h.ctx.model.trains[0].stale, false, "detail recovery clears stale after 404 and schema");

  document.getElementById("refresh-toggle").click();
  await h.flush();
  trainMode = "pending";
  controller.refreshNow();
  await h.flush();
  const pendingDetail = h.trainCalls().slice(-1)[0];
  check(Boolean(pendingDetail && typeof pendingDetail.resolve === "function"), "detail request pending");
  await h.advance(10000);
  check(pendingDetail.aborted, "detail timeout aborts request");
  check(contentText().includes("Train details unavailable: Request timed out"), "detail timeout error");
  const releaseAfterTimeout = h.ctx.model.trains[0].targets.find((target) => target.target === "release/v1");
  check(Boolean(releaseAfterTimeout) && releaseAfterTimeout.detail !== null && releaseAfterTimeout.detail.head === "head-release/v1", "old detail kept on timeout");
  eq(statusState(), "paused", "detail timeout does not change paused state");
  document.getElementById("refresh-toggle").click();
  await h.flush();
  trainMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(contentText().includes("Train details unavailable"), false, "detail error cleared after timeout recovery");
  eq(h.ctx.model.trains[0].stale, false, "detail timeout stale cleared on recovery");
  await h.cleanup();

  const h2 = makeHarness();
  h2.setResponder(baseResponder({
    dashboard: () => jsonResponse(200, baseRaw({ projects: ["example/app"] })),
    fleet: () => jsonResponse(404, {}),
    report: () => jsonResponse(404, {}),
  }));
  const controller2 = h2.create();
  controller2.start();
  await h2.flush();
  const group2 = h2.ctx.model.trains[0];
  eq(group2.unavailable, true, "both 404 unavailable");
  eq(group2.stale, false, "both 404 without old content not stale");
  eq(group2.fleetError, "", "both 404 no fleet error");
  eq(group2.reportError, "", "both 404 no report error");
  eq(h2.trainCalls().length, 0, "both 404 does not request details");
  const text2 = document.getElementById("content").textContent;
  check(text2.includes("Trains data unavailable."), "both 404 shows unavailable");
  check(!text2.includes("HTTP 404") && !text2.includes("urn:devflow"), "both 404 hides internal text");
  eq(document.getElementById("status").dataset.state, "ok", "both 404 keeps header ok");
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h2.flush();
  check(document.getElementById("content").textContent.includes("读不到合并列车的数据。"), "unavailable localized");
  eq(h2.fleetCalls().length, 1, "unavailable language switch does not refetch");
  eq(Array.from(i18n.missingKeys()).length, 0, "unavailable zh has no missing keys");
  await h2.cleanup();

  let fleetPaused = true;
  const h3 = makeHarness();
  h3.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    if (url.startsWith("/api/v1/observe/trains?")) {
      if (fleetPaused) return pendingResponse(call);
      return jsonResponse(200, fleetBody([fleetTarget("release/v1", 1, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller3 = h3.create();
  controller3.start();
  await h3.flush();
  eq(h3.fleetCalls().length, 1, "pending observe round fleet call");
  eq(h3.reportCalls().length, 1, "pending observe round report call");
  controller3.refreshNow();
  await h3.flush();
  eq(h3.dashboardCalls().length, 2, "dashboard refresh during observe round");
  eq(h3.fleetCalls().length, 1, "in-flight observe round is not duplicated");
  eq(h3.reportCalls().length, 1, "in-flight report is not duplicated");
  const pendingRoundFleet = h3.fleetCalls()[0];
  fleetPaused = false;
  pendingRoundFleet.resolve(jsonResponse(200, fleetBody([fleetTarget("release/v1", 1, 0)])));
  await h3.flush();
  eq(h3.trainCalls().length, 1, "round completes busy detail after fleet");
  controller3.refreshNow();
  await h3.flush();
  eq(h3.fleetCalls().length, 2, "next round starts after previous finishes");
  eq(h3.reportCalls().length, 2, "next report starts after previous finishes");
  await h3.cleanup();
`)
	})

	t.Run("observe detail errors clear for targets that stop being busy", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let fleetMode = "busy";
  let trainMode = "fail";
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      if (trainMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, trainBody(urlTarget(url)));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      if (fleetMode === "busy") {
        return jsonResponse(200, fleetBody([fleetTarget("release/v1", 1, 0), fleetTarget("main", 0, 0)]));
      }
      if (fleetMode === "idle") {
        return jsonResponse(200, fleetBody([fleetTarget("release/v1", 0, 0), fleetTarget("main", 0, 0)]));
      }
      return jsonResponse(200, fleetBody([fleetTarget("main", 0, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  const contentText = () => document.getElementById("content").textContent;
  const targetOf = (name) => h.ctx.model.trains[0].targets.find((target) => target.target === name);

  eq(h.trainCalls().length, 1, "busy target detail requested");
  eq(urlTarget(h.trainCalls()[0].url), "release/v1", "busy target name");
  eq(targetOf("release/v1").detailError, "Observe request failed (HTTP 500)", "busy target detail error recorded");
  eq(h.ctx.model.trains[0].stale, true, "detail error marks group stale");
  check(contentText().includes("Train details unavailable: Observe request failed (HTTP 500)"), "detail error rendered");

  fleetMode = "idle";
  trainMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(h.trainCalls().length, 1, "idle target does not request detail");
  eq(targetOf("release/v1").detailError, "", "detail error cleared when target is no longer busy");
  eq(h.ctx.model.trains[0].stale, false, "stale clears with detail error");
  check(!contentText().includes("Train details unavailable"), "detail error removed from view");
  check(!contentText().includes("Stale data"), "stale label removed from view");

  trainMode = "fail";
  await h.ctx.ensureTrainDetail("example/app", "main");
  await h.flush();
  eq(h.trainCalls().length, 2, "on-demand idle target detail requested once");
  eq(urlTarget(h.trainCalls()[1].url), "main", "on-demand target name");
  eq(targetOf("main").detailError, "Observe request failed (HTTP 500)", "on-demand detail error recorded");
  eq(h.ctx.model.trains[0].stale, true, "on-demand detail error marks stale");

  trainMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(targetOf("main").detailError, "", "idle target detail error cleared by next fleet");
  eq(h.ctx.model.trains[0].stale, false, "stale clears after idle target error");

  fleetMode = "busy";
  trainMode = "fail";
  controller.refreshNow();
  await h.flush();
  eq(targetOf("release/v1").detailError, "Observe request failed (HTTP 500)", "busy target error recorded again");

  fleetMode = "missing";
  trainMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(h.ctx.model.trains[0].targets.map((target) => target.target), ["main"], "disappeared target removed from fleet");
  eq(h.ctx.model.trains[0].stale, false, "stale clears when target disappears");
  check(!contentText().includes("Stale data"), "stale label removed after target disappears");
  check(!contentText().includes("Train details unavailable"), "detail error removed after target disappears");
  await h.cleanup();
`)
	})

	t.Run("detail errors remain while retry is pending", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let fleetBusy = true;
  let trainMode = "ok";
  let heldMain = null;
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      if (trainMode === "hold") {
        const p = pendingResponse(call);
        heldMain = { call, p };
        return p;
      }
      if (trainMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, trainBody(urlTarget(url)));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return jsonResponse(200, fleetBody([
        fleetTarget("main", fleetBusy ? 1 : 0, 0),
      ]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const captureViews = (harness) => viewsMod.VIEWS.map((view) => ({
    key: view.key,
    label: view.label,
    badge(model) { return view.badge(model); },
    blocks(model, ctx) {
      harness.ctx = ctx;
      return view.blocks(model, ctx);
    },
  }));
  const controller = h.create({ views: captureViews(h) });
  controller.start();
  await h.flush();
  const targetOf = (name) => h.ctx.model.trains[0].targets.find((target) => target.target === name);
  const details = document.querySelector('[data-key="train:example/app:main"] details');
  details.open = true;
  details.dispatchEvent(new Event("toggle"));
  await h.flush();
  check(targetOf("main").detail !== null && targetOf("main").detail.head === "head-main", "initial detail loaded");

  fleetBusy = false;
  trainMode = "fail";
  controller.refreshNow();
  await h.flush();
  check(targetOf("main").detailError.includes("Observe request failed"), "expanded idle target error recorded");
  eq(h.ctx.model.trains[0].stale, true, "detail error marks stale");
  eq(targetOf("main").detail.head, "head-main", "error keeps old detail");

  trainMode = "hold";
  controller.refreshNow();
  await h.flush();
  check(Boolean(heldMain), "retry detail request pending");
  check(targetOf("main").loading === true, "retry pending marks loading");
  check(targetOf("main").detailError.includes("Observe request failed"), "retry pending keeps existing error");
  eq(h.ctx.model.trains[0].stale, true, "retry pending keeps stale");
  check(document.getElementById("content").textContent.includes("Train details unavailable"),
    "retry pending keeps error visible");
  check(document.getElementById("content").textContent.includes("Stale data"),
    "retry pending keeps stale visible");
  heldMain.call.resolve(jsonResponse(500, {}));
  heldMain = null;
  await h.flush();
  check(targetOf("main").detailError.includes("Observe request failed"), "failed retry keeps error");
  eq(h.ctx.model.trains[0].stale, true, "failed retry keeps stale");
  eq(targetOf("main").detail.head, "head-main", "failed retry keeps old detail");

  controller.refreshNow();
  await h.flush();
  check(Boolean(heldMain), "second retry pending");
  check(targetOf("main").detailError.includes("Observe request failed"), "second retry pending keeps error");
  heldMain.call.resolve(jsonResponse(200, trainBody("main")));
  heldMain = null;
  await h.flush();
  eq(targetOf("main").detailError, "", "successful retry clears error");
  eq(h.ctx.model.trains[0].stale, false, "successful retry clears stale");
  eq(targetOf("main").loading, false, "successful retry clears loading");
  eq(targetOf("main").detail.head, "head-main", "successful retry keeps detail");
  await h.cleanup();
`)
	})

	t.Run("retry error stays for collapsed target with existing detail", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let fleetBusy = true;
  let trainMode = "ok";
  let heldMain = null;
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      if (trainMode === "hold") {
        const pending = pendingResponse(call);
        heldMain = { call, pending };
        return pending;
      }
      if (trainMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, trainBody(urlTarget(url)));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return jsonResponse(200, fleetBody([fleetTarget("main", fleetBusy ? 1 : 0, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const captureViews = (harness) => viewsMod.VIEWS.map((view) => ({
    key: view.key,
    label: view.label,
    badge(model) { return view.badge(model); },
    blocks(model, ctx) {
      harness.ctx = ctx;
      return view.blocks(model, ctx);
    },
  }));
  const controller = h.create({ views: captureViews(h) });
  controller.start();
  await h.flush();
  const targetOf = (name) => h.ctx.model.trains[0].targets.find((target) => target.target === name);
  const details = () => document.querySelector('[data-key="train:example/app:main"] details');
  check(targetOf("main").detail !== null && targetOf("main").detail.head === "head-main", "initial detail loaded");
  eq(details().open, false, "target starts collapsed");

  fleetBusy = false;
  trainMode = "fail";
  controller.refreshNow();
  await h.flush();
  check(targetOf("main").detailError.includes("Observe request failed"), "collapsed detail error recorded");
  eq(details().open, false, "target stays collapsed after error");

  trainMode = "hold";
  controller.refreshNow();
  await h.flush();
  check(Boolean(heldMain), "retry request pending");
  check(targetOf("main").detailError.includes("Observe request failed"), "retry pending preserves collapsed detail error");
  eq(h.ctx.model.trains[0].stale, true, "retry pending preserves collapsed detail stale");
  eq(details().open, false, "collapsed target remains closed");
  heldMain.call.resolve(jsonResponse(200, trainBody("main")));
  heldMain = null;
  await h.flush();
  eq(targetOf("main").detailError, "", "successful retry clears collapsed detail error");
  eq(h.ctx.model.trains[0].stale, false, "successful retry clears collapsed detail stale");
  await h.cleanup();
`)
	})

	t.Run("retry error stays for expanded target without detail", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let fleetBusy = true;
  let trainMode = "fail";
  let heldMain = null;
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      if (trainMode === "hold") {
        const pending = pendingResponse(call);
        heldMain = { call, pending };
        return pending;
      }
      if (trainMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, trainBody(urlTarget(url)));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return jsonResponse(200, fleetBody([fleetTarget("main", fleetBusy ? 1 : 0, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const captureViews = (harness) => viewsMod.VIEWS.map((view) => ({
    key: view.key,
    label: view.label,
    badge(model) { return view.badge(model); },
    blocks(model, ctx) {
      harness.ctx = ctx;
      return view.blocks(model, ctx);
    },
  }));
  const controller = h.create({ views: captureViews(h) });
  controller.start();
  await h.flush();
  const targetOf = (name) => h.ctx.model.trains[0].targets.find((target) => target.target === name);
  check(targetOf("main").detail === null, "initial detail request failed without detail");
  check(targetOf("main").detailError.includes("Observe request failed"), "initial error recorded");
  const details = document.querySelector('[data-key="train:example/app:main"] details');
  details.open = true;
  details.dispatchEvent(new Event("toggle"));
  await h.flush();
  eq(details.open, true, "target expanded without detail");
  check(targetOf("main").detail === null, "expanded target still has no detail");
  check(targetOf("main").detailError.includes("Observe request failed"), "expanded target keeps error");

  fleetBusy = false;
  trainMode = "hold";
  controller.refreshNow();
  await h.flush();
  check(Boolean(heldMain), "expanded target retry pending");
  check(targetOf("main").loading === true, "expanded retry pending loading");
  check(targetOf("main").detail === null, "expanded target still lacks detail while pending");
  check(targetOf("main").detailError.includes("Observe request failed"), "expanded retry pending preserves error");
  eq(h.ctx.model.trains[0].stale, true, "expanded retry pending preserves stale");
  heldMain.call.resolve(jsonResponse(200, trainBody("main")));
  heldMain = null;
  await h.flush();
  eq(targetOf("main").detailError, "", "expanded successful retry clears error");
  eq(h.ctx.model.trains[0].stale, false, "expanded successful retry clears stale");
  check(targetOf("main").detail !== null && targetOf("main").detail.head === "head-main",
    "expanded retry loads detail");
  await h.cleanup();
`)
	})

	t.Run("fleet failure still refreshes retained expanded detail", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let fleetMode = "ok";
  let fleetBusy = true;
  let trainHead = "head-main-v1";
  let trainFail = false;
  const requested = [];
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      const name = urlTarget(url);
      requested.push(name);
      if (trainFail) return jsonResponse(500, {});
      return jsonResponse(200, { ...trainBody(name), head: trainHead });
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      if (fleetMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, fleetBody([
        fleetTarget("main", fleetBusy ? 1 : 0, 0),
      ]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const captureViews = (harness) => viewsMod.VIEWS.map((view) => ({
    key: view.key,
    label: view.label,
    badge(model) { return view.badge(model); },
    blocks(model, ctx) {
      harness.ctx = ctx;
      return view.blocks(model, ctx);
    },
  }));
  const controller = h.create({ views: captureViews(h) });
  controller.start();
  await h.flush();
  const targetOf = (name) => h.ctx.model.trains[0].targets.find((target) => target.target === name);
  eq(targetOf("main").detail.head, "head-main-v1", "initial detail loaded");
  const details = document.querySelector('[data-key="train:example/app:main"] details');
  details.open = true;
  details.dispatchEvent(new Event("toggle"));
  await h.flush();

  fleetBusy = false;
  trainHead = "head-main-v2";
  controller.refreshNow();
  await h.flush();
  eq(targetOf("main").detail.head, "head-main-v2", "expanded idle detail refreshed");
  check(details.isConnected && details.open, "expanded detail stays open");

  fleetMode = "fail";
  trainHead = "head-main-v3";
  controller.refreshNow();
  await h.flush();
  eq(h.ctx.model.trains[0].fleetError, "Observe request failed (HTTP 500)", "fleet failure recorded");
  eq(targetOf("main").detail.head, "head-main-v3", "fleet failure still refreshes retained expanded detail");
  eq(h.ctx.model.trains[0].stale, true, "fleet failure marks stale");
  check(document.getElementById("content").textContent.includes("Train status unavailable"),
    "fleet failure note rendered with detail");
  check(document.getElementById("content").textContent.includes("head-main-v3"),
    "refreshed detail rendered after fleet failure");
  eq(requested.slice(-2), ["main", "main"], "fleet failure requested retained detail");

  trainFail = true;
  controller.refreshNow();
  await h.flush();
  check(targetOf("main").detailError.includes("Observe request failed"), "detail failure recorded under fleet failure");
  eq(targetOf("main").detail.head, "head-main-v3", "detail failure keeps old detail");
  eq(h.ctx.model.trains[0].fleetError, "Observe request failed (HTTP 500)", "fleet error kept independently");
  eq(h.ctx.model.trains[0].stale, true, "independent failures stay stale");
  await h.cleanup();
`)
	})

	t.Run("observe project switch cancels old round and refreshes new project", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let appFleetMode = "hold";
  const appFleetCalls = [];
  const appReportCalls = [];
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      const selected = urlProject(url);
      return jsonResponse(200, baseRaw({
        projects: ["example/app", "example/web"],
        active: {
          tasks: [],
          units: [mkUnit(selected || "example/app", selected === "example/web" ? 2 : 1, "In progress")],
        },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      const project = urlProject(url);
      if (project === "example/app") {
        appFleetCalls.push(call);
        if (appFleetMode === "hold") {
          return new Promise((resolve) => { call.resolve = resolve; });
        }
        return pendingResponse(call);
      }
      return jsonResponse(200, fleetBody([fleetTarget("web-target", 1, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) {
      const project = urlProject(url);
      if (project === "example/app") {
        appReportCalls.push(call);
        return pendingResponse(call);
      }
      return jsonResponse(200, reportBody([reportTarget("web-target", [landing(7)])]));
    }
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  const contentText = () => document.getElementById("content").textContent;
  eq(appFleetCalls.length, 1, "old project fleet call pending");
  eq(appReportCalls.length, 1, "old project report call pending");
  check(!appFleetCalls[0].aborted && !appReportCalls[0].aborted, "old observe round pending before switch");

  h.popstate("?project=example%2Fweb");
  await h.flush();
  check(appFleetCalls[0].aborted, "project switch aborts old fleet request");
  check(appReportCalls[0].aborted, "project switch aborts old report request");
  const webFleet = h.fleetCalls().filter((call) => urlProject(call.url) === "example/web");
  const webReport = h.reportCalls().filter((call) => urlProject(call.url) === "example/web");
  eq(webFleet.length, 1, "new project fleet requested despite old round");
  eq(webReport.length, 1, "new project report requested despite old round");
  eq(h.ctx.project, "example/web", "new project selected");
  check(contentText().includes("landing:web-target:7"), "new project landing rendered");
  check(contentText().includes("target:web-target"), "new project target rendered");
  eq(h.ctx.model.trains[0].project, "example/web", "model shows new project");

  appFleetCalls[0].resolve(jsonResponse(200, fleetBody([fleetTarget("stale-old-target", 0, 0)])));
  await h.flush();
  check(!contentText().includes("stale-old-target"), "old project result does not render while new project is selected");
  eq(h.ctx.model.trains[0].project, "example/web", "old result does not replace new project model");

  appFleetMode = "pending";
  h.popstate("?project=example%2Fapp");
  await h.flush();
  eq(appFleetCalls.length, 2, "returning to old project starts a new observe round");
  check(!contentText().includes("stale-old-target"), "discarded old fleet result stays out of cached old project");
  eq(h.ctx.model.trains[0].project, "example/app", "old project selected again");
  await h.cleanup();

  let trainHold = true;
  let heldTrainCall = null;
  const h2 = makeHarness({ search: "?project=example%2Fapp" });
  h2.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      const selected = urlProject(url);
      return jsonResponse(200, baseRaw({
        projects: ["example/app", "example/web"],
        active: {
          tasks: [],
          units: [mkUnit(selected || "example/app", selected === "example/web" ? 2 : 1, "In progress")],
        },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      if (urlProject(url) === "example/app") {
        return jsonResponse(200, fleetBody([fleetTarget("release/v1", 1, 0)]));
      }
      return jsonResponse(200, fleetBody([]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    if (url.startsWith("/api/v1/observe/trains/")) {
      if (trainHold) {
        heldTrainCall = call;
        return new Promise((resolve) => { call.resolve = resolve; });
      }
      return pendingResponse(call);
    }
    return jsonResponse(404, {});
  });
  const controller2 = h2.create();
  controller2.start();
  await h2.flush();
  check(Boolean(heldTrainCall) && !heldTrainCall.aborted, "old detail request pending before switch");
  const contentText2 = () => document.getElementById("content").textContent;

  h2.popstate("?project=example%2Fweb");
  await h2.flush();
  check(heldTrainCall.aborted, "project switch aborts old detail request");
  check(!contentText2().includes("head-release/v1"), "old detail not shown for new project");

  heldTrainCall.resolve(jsonResponse(200, trainBody("release/v1")));
  await h2.flush();
  check(!contentText2().includes("head-release/v1"), "old detail result discarded after switch");

  trainHold = false;
  h2.popstate("?project=example%2Fapp");
  await h2.flush();
  check(!contentText2().includes("head-release/v1"), "discarded old detail stays out of cached old project");
  check(Boolean(h2.trainCalls().slice(-1)[0]) && !h2.trainCalls().slice(-1)[0].signal.aborted, "new project detail request starts");
  await h2.cleanup();
`)
	})

	t.Run("status live region clock title and last seen", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let dashMode = "ok";
  let waitingCount = 2;
  const h = makeHarness({ storageData: { "devflow.dashboard.last-seen": "123456789" } });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      if (dashMode === "500") return jsonResponse(500, {});
      const waiting = [];
      for (let i = 1; i <= waitingCount; i += 1) {
        waiting.push(mkWaiting("example/app", i, "2026-12-20T0" + i + ":00:00Z"));
      }
      return jsonResponse(200, baseRaw({
        waiting,
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  const status = document.getElementById("status");
  const statusTime = document.getElementById("status-time");
  const toggle = document.getElementById("refresh-toggle");
  const refreshNow = document.getElementById("refresh-now");

  eq(status.dataset.state, "ok", "status ok");
  eq(status.textContent, "Updated", "status updated text");
  eq(statusTime.textContent, "0s ago", "status time at zero");
  const contentTitle = ui.absTime(h.now());
  eq(statusTime.getAttribute("title"), contentTitle, "status time full title");
  eq(document.title, "(2) devflow Dashboard", "title needs prefix");
  check(document.querySelector('[data-render-key="fixture-summary"]').textContent.includes("lastSeen=123456789"), "fixture sees lastSeen");
  eq(h.ctx.lastSeen, 123456789, "ctx lastSeen read from storage");

  const records = [];
  const observer = new MutationObserver((batch) => {
    for (const record of batch) records.push(record);
  });
  observer.observe(status, { subtree: true, childList: true, characterData: true, attributes: true });
  const blocksBefore = h.counts.blocks;
  const buildsBefore = h.counts.builds;
  const summaryNode = document.querySelector('[data-render-key="fixture-summary"]');
  await h.advance(1000);
  const late = observer.takeRecords();
  await h.flush();
  observer.disconnect();
  eq(records.length + late.length, 0, "clock tick does not mutate live region");
  eq(status.textContent, "Updated", "clock tick keeps status text");
  eq(statusTime.textContent, "1s ago", "clock tick updates status age");
  eq(h.counts.blocks, blocksBefore, "clock tick skips view signatures");
  eq(h.counts.builds, buildsBefore, "clock tick does not rebuild blocks");
  check(document.querySelector('[data-render-key="fixture-summary"]') === summaryNode, "clock tick keeps view node");

  toggle.click();
  await h.flush();
  eq(status.dataset.state, "paused", "paused state");
  eq(status.textContent, "Paused", "paused text");
  eq(toggle.getAttribute("aria-pressed"), "true", "paused aria-pressed");
  eq(toggle.textContent, "Resume", "paused toggle text");
  eq(toggle.getAttribute("aria-label"), "Resume refresh", "paused toggle accessible name");

  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  eq(document.documentElement.lang, "zh-CN", "zh html lang");
  eq(localStorage.getItem("devflow.dashboard.locale"), "zh", "zh locale persisted");
  eq(status.dataset.state, "paused", "zh paused state");
  eq(status.textContent, "已暂停", "zh paused text");
  eq(toggle.textContent, "继续", "zh resume text");
  eq(toggle.getAttribute("aria-label"), "继续刷新", "zh resume accessible name");
  eq(toggle.getAttribute("aria-pressed"), "true", "zh resume pressed");
  eq(refreshNow.textContent, "刷新", "zh refresh now text");
  eq(refreshNow.getAttribute("aria-label"), "立即刷新", "zh refresh now accessible name");
  eq(document.querySelector(".skip-link").textContent, "跳到主内容", "zh skip link");
  eq(document.querySelector("#projects").getAttribute("aria-label"), "项目", "zh projects label");
  eq(document.querySelector("#views").getAttribute("aria-label"), "视图", "zh views label");
  eq(document.querySelector(".refresh-controls").getAttribute("aria-label"), "刷新控件", "zh refresh controls label");
  eq(document.querySelector("#language").getAttribute("aria-label"), "语言", "zh language label");
  check(statusTime.textContent.includes("秒前"), "zh status age");
  eq(statusTime.getAttribute("title"), contentTitle, "zh status full title");
  eq(Array.from(i18n.missingKeys()).length, 0, "zh header has no missing keys");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();
  eq(document.documentElement.lang, "en", "en html lang");
  eq(localStorage.getItem("devflow.dashboard.locale"), "en", "en locale persisted");
  eq(status.textContent, "Paused", "en paused text restored");
  eq(toggle.textContent, "Resume", "en resume text restored");
  eq(toggle.getAttribute("aria-label"), "Resume refresh", "en resume accessible name restored");
  toggle.click();
  await h.flush();
  eq(status.dataset.state, "ok", "resumed state");
  eq(status.textContent, "Updated", "resumed text");
  eq(toggle.getAttribute("aria-pressed"), "false", "resumed aria-pressed");
  eq(toggle.textContent, "Pause", "resumed toggle text");
  eq(toggle.getAttribute("aria-label"), "Pause refresh", "resumed toggle accessible name");

  const fetchCountBeforeFailure = h.dashboardCalls().length;
  dashMode = "500";
  controller.refreshNow();
  await h.flush();
  eq(status.dataset.state, "stale", "stale state");
  eq(status.textContent, "Cannot reach the service", "stale text");
  check(statusTime.textContent.startsWith("content from "), "stale age text");
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  eq(status.textContent, "连不上服务", "stale zh text");
  check(statusTime.textContent.startsWith("内容是"), "stale zh age text");
  eq(h.dashboardCalls().length, fetchCountBeforeFailure + 1, "language switch after stale does not fetch");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();

  dashMode = "ok";
  h.throwBuild = true;
  controller.refreshNow();
  await h.flush();
  eq(status.dataset.state, "stale", "render stale state");
  eq(status.textContent, "Cannot display data", "render stale text");
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  eq(status.textContent, "无法显示数据", "render stale zh text");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();
  h.throwBuild = false;
  controller.refreshNow();
  await h.flush();
  eq(status.dataset.state, "ok", "render recovery state");

  waitingCount = 0;
  controller.refreshNow();
  await h.flush();
  eq(document.title, "devflow Dashboard", "title without needs");
  waitingCount = 1;
  controller.refreshNow();
  await h.flush();
  eq(document.title, "(1) devflow Dashboard", "title with one need");

  h.fakeNow = 1765000777000;
  let visibility = "visible";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
  visibility = "hidden";
  document.dispatchEvent(new Event("visibilitychange"));
  eq(h.storageData.get("devflow.dashboard.last-seen"), String(h.fakeNow), "hidden writes last seen");
  visibility = "visible";
  h.fakeNow = 1765000888000;
  window.dispatchEvent(new Event("pagehide"));
  eq(h.storageData.get("devflow.dashboard.last-seen"), String(h.fakeNow), "pagehide writes last seen");
  delete document.visibilityState;
  eq(h.ctx.lastSeen, 123456789, "ctx lastSeen stays the loaded visit");
  await h.cleanup();

  const h2 = makeHarness({ storageData: { "devflow.dashboard.last-seen": "not-a-number" } });
  h2.setResponder(baseResponder({}));
  let controller2 = h2.create();
  controller2.start();
  await h2.flush();
  eq(h2.ctx.lastSeen, 0, "malformed last seen ignored");
  check(document.querySelector('[data-render-key="fixture-summary"]').textContent.includes("lastSeen=0"), "malformed last seen shown as zero");
  await h2.cleanup();

  const h3 = makeHarness({ storageData: { "devflow.dashboard.last-seen": "Infinity" } });
  h3.setResponder(baseResponder({}));
  controller2 = h3.create();
  controller2.start();
  await h3.flush();
  eq(h3.ctx.lastSeen, 0, "non-finite last seen ignored");
  await h3.cleanup();

  const h4 = makeHarness();
  h4.setResponder(baseResponder({}));
  h4.flags.failStorageGet = true;
  controller2 = h4.create();
  controller2.start();
  await h4.flush();
  eq(document.getElementById("status").dataset.state, "ok", "storage get failure still loads");
  eq(h4.ctx.lastSeen, 0, "storage get failure yields zero");
  await h4.cleanup();

  const h5 = makeHarness();
  h5.setResponder(baseResponder({}));
  h5.flags.failStorageSet = true;
  controller2 = h5.create();
  controller2.start();
  await h5.flush();
  window.dispatchEvent(new Event("pagehide"));
  eq(document.getElementById("status").dataset.state, "ok", "storage set failure keeps page working");
  check(!h5.storageData.has("devflow.dashboard.last-seen"), "storage set failure leaves storage untouched");
  await h5.cleanup();
`)
	})

	t.Run("initial status, status priority and unknown notice cleanup", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let pendingDash = null;
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      pendingDash = call;
      return pendingResponse(call);
    }
    return jsonResponse(404, {});
  });
  const status = document.getElementById("status");
  const statusTime = document.getElementById("status-time");
  const records = [];
  const observer = new MutationObserver((batch) => {
    for (const record of batch) records.push(record);
  });
  observer.observe(status, { subtree: true, childList: true, characterData: true, attributes: true });
  observer.observe(statusTime, { subtree: true, childList: true, characterData: true, attributes: true });
  const controller = h.create();
  controller.start();
  await h.flush();
  const late = observer.takeRecords();
  observer.disconnect();
  eq(records.length + late.length, 0, "initial loading does not mutate status or status time");
  eq(status.getAttribute("data-state"), "loading", "initial loading state preserved");
  eq(status.textContent, "Loading...", "initial loading text preserved");
  eq(statusTime.textContent, "", "initial status time stays empty");
  eq(statusTime.getAttribute("title"), null, "initial status time title stays absent");
  check(Boolean(pendingDash), "initial dashboard request pending");
  await h.cleanup();

  let unknownMode = "unknown";
  const h2 = makeHarness({ search: "?project=ghost%2Fapp" });
  h2.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      if (unknownMode === "unknown") return jsonResponse(404, { type: "urn:devflow:unknown-project" });
      return jsonResponse(500, {});
    }
    return jsonResponse(404, {});
  });
  const controller2 = h2.create();
  controller2.start();
  await h2.flush();
  eq(document.getElementById("status").dataset.state, "unknown-project", "unknown project status");
  unknownMode = "fail";
  controller2.refreshNow();
  await h2.flush();
  eq(document.getElementById("status").dataset.state, "error", "network failure overrides unknown project status");
  eq(document.getElementById("status").textContent, "Cannot reach the service", "unknown project network failure text");
  eq(document.querySelector('[data-block-key="notice"]').textContent, "Project ghost/app is not registered.", "failed refresh keeps previous unknown notice");
  unknownMode = "unknown";
  controller2.refreshNow();
  await h2.flush();
  eq(document.getElementById("status").dataset.state, "unknown-project", "unknown project status recovers");
  eq(document.getElementById("status").textContent, "Project ghost/app is not registered.", "unknown project text recovers");
  await h2.cleanup();

  let emptyMode = "empty";
  const h3 = makeHarness();
  h3.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      if (emptyMode === "empty") return jsonResponse(200, baseRaw({ projects: [] }));
      return jsonResponse(500, {});
    }
    return jsonResponse(404, {});
  });
  const controller3 = h3.create();
  controller3.start();
  await h3.flush();
  eq(document.getElementById("status").dataset.state, "no-projects", "no projects status");
  emptyMode = "fail";
  controller3.refreshNow();
  await h3.flush();
  eq(document.getElementById("status").dataset.state, "stale", "network failure overrides no-projects status");
  eq(document.getElementById("status").textContent, "Cannot reach the service", "no-projects network failure text");
  emptyMode = "empty";
  controller3.refreshNow();
  await h3.flush();
  eq(document.getElementById("status").dataset.state, "no-projects", "no projects status recovers");
  eq(document.getElementById("status").textContent, "No projects registered", "no projects text recovers");
  await h3.cleanup();

  const h4 = makeHarness({ search: "?project=ghost%2Fapp" });
  let appPending = null;
  h4.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      if (urlProject(call.url) === "ghost/app") {
        return jsonResponse(404, { type: "urn:devflow:unknown-project" });
      }
      appPending = call;
      return pendingResponse(call);
    }
    return jsonResponse(404, {});
  });
  const controller4 = h4.create();
  controller4.start();
  await h4.flush();
  eq(document.querySelector('[data-block-key="notice"]').textContent, "Project ghost/app is not registered.", "unknown notice shown before leaving");
  h4.popstate("?project=example%2Fapp");
  await h4.flush();
  check(Boolean(appPending), "leaving unknown project requests new dashboard");
  eq(document.querySelector('[data-block-key="notice"]'), null, "leaving unknown project removes old notice");
  eq(document.getElementById("content").children.length, 0, "leaving unknown project clears old content");
  eq(document.getElementById("status").dataset.state, "loading", "leaving unknown project shows loading");
  appPending.resolve(jsonResponse(500, {}));
  await h4.flush();
  eq(document.querySelector('[data-block-key="notice"]'), null, "failed new project keeps old notice gone");
  eq(document.getElementById("content").children.length, 0, "failed new project shows no old content");
  eq(document.getElementById("status").dataset.state, "error", "failed new project has nothing to show");
  eq(document.getElementById("status").textContent, "Cannot reach the service", "failed new project stale text");
  eq(document.getElementById("status-time").textContent, "", "failed new project has no content age");
  await h4.cleanup();
`)
	})

	t.Run("project switch isolates raw model and header", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const rawA = baseRaw({
    projects: ["example/app", "example/web"],
    waiting: [mkWaiting("example/app", 1)],
    active: {
      tasks: [],
      units: [
        mkUnit("example/app", 1, "In progress"),
        mkUnit("example/app", 2, "In progress"),
      ],
    },
  });
  const rawB = baseRaw({
    projects: ["example/app", "example/web"],
    active: { tasks: [], units: [mkUnit("example/web", 3, "Queued")] },
  });
  let aMode = "ok";
  let bMode = "pending";
  let pendingB = null;
  const h = makeHarness({ search: "?project=example%2Fapp&view=work" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      const project = urlProject(url);
      if (project === "example/web") {
        if (bMode === "pending") {
          pendingB = call;
          return pendingResponse(call);
        }
        return jsonResponse(200, rawB);
      }
      if (aMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, rawA);
    }
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  const summary = () => document.querySelector('[data-render-key="fixture-summary"]');
  const workBadge = () => document.querySelector('#views [data-focus-key="nav:work"] .badge');
  eq(summary().textContent.startsWith("work|example/app|board|"), true, "initial project view rendered");
  eq(workBadge().textContent, "2", "initial project badge count");
  eq(document.title, "(1) devflow Dashboard", "initial project title count");

  document.querySelector('#projects [data-focus-key="project:example/web"]').click();
  await h.flush();
  check(Boolean(pendingB), "new project dashboard request pending");
  eq(h.history.calls.slice(-1)[0], "./?project=example%2Fweb&view=work", "switch writes new project URL");
  eq(summary(), null, "old project view removed before new response");
  eq(document.getElementById("content").children.length, 0, "old project content cleared while loading");
  eq(workBadge(), null, "old project badge cleared while loading");
  eq(document.title, "devflow Dashboard", "old project title count cleared while loading");
  eq(document.getElementById("status").dataset.state, "loading", "switch shows loading while pending");
  eq(document.getElementById("status-time").textContent, "", "switch has no old content age");
  eq(document.querySelector('#projects [data-focus-key="project:example/web"]').getAttribute("aria-current"), "page", "new project marked current while pending");
  eq(document.querySelector('#projects [data-focus-key="project:example/app"]').getAttribute("aria-current"), null, "old project no longer current");

  pendingB.resolve(jsonResponse(200, rawB));
  await h.flush();
  check(summary().textContent.startsWith("work|example/web|"), "new project view rendered after response");
  eq(workBadge().textContent, "1", "new project badge count");
  eq(document.title, "devflow Dashboard", "new project title without needs");

  aMode = "fail";
  const beforeFailSwitch = h.dashboardCalls().length;
  document.querySelector('#projects [data-focus-key="project:example/app"]').click();
  await h.flush();
  eq(h.dashboardCalls().length, beforeFailSwitch + 1, "failed switch sends one dashboard request");
  eq(h.dashboardCalls().slice(-1)[0].url, "/api/v1/dashboard?project=example%2Fapp", "failed project fetch URL");
  eq(h.history.calls.slice(-1)[0], "./?project=example%2Fapp&view=work", "failed switch still writes URL");
  eq(document.getElementById("status").dataset.state, "error", "failed project switch has nothing to show");
  eq(document.getElementById("status").textContent, "Cannot reach the service", "failed project switch stale text");
  eq(summary(), null, "failed project switch removes previous project view");
  eq(document.getElementById("content").children.length, 0, "failed project switch keeps content empty");
  eq(workBadge(), null, "failed project switch clears previous badge");
  eq(document.title, "devflow Dashboard", "failed project switch clears previous title count");
  eq(document.getElementById("status-time").textContent, "", "failed project switch has no previous content age");
  await h.cleanup();
`)
	})

	t.Run("url navigation anchors and badges", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    active: {
      tasks: [],
      units: [mkUnit("example/app", 1, "In progress"), mkUnit("example/web", 2, "Queued")],
    },
  });
  const h = makeHarness({ search: "?project=example%2Fapp&view=work&layout=plan" });
  h.setResponder(baseResponder({
    dashboard: () => jsonResponse(200, raw),
    fleet: (call) => jsonResponse(200, fleetBody([])),
    report: (call) => jsonResponse(200, reportBody([])),
  }));
  const controller = h.create();
  controller.start();
  await h.flush();
  const summary = () => document.querySelector('[data-render-key="fixture-summary"]').textContent;
  const workBadge = () => document.querySelector('#views [data-focus-key="nav:work"] .badge');

  eq(h.dashboardCalls()[0].url, "/api/v1/dashboard?project=example%2Fapp", "initial project query");
  eq(h.ctx.project, "example/app", "initial ctx project");
  eq(h.ctx.view, "work", "initial ctx view");
  eq(h.ctx.layout, "plan", "initial ctx layout");
  eq(document.querySelector('#views [data-focus-key="nav:work"]').getAttribute("aria-current"), "page", "initial work current");
  eq(document.querySelector('#projects [data-focus-key="project:example/app"]').getAttribute("aria-current"), "page", "initial project current");
  eq(document.querySelector('#views [data-focus-key="nav:replay"]').getAttribute("href"), "/replay/?project=example%2Fapp", "replay project href");
  eq(document.querySelectorAll("#views > a").length, 5, "five header tabs");
  check(document.getElementById("replay-link") === null, "no legacy replay link");
  check(summary().startsWith("work|example/app|plan|"), "fixture work plan summary");
  check(document.getElementById("plan") !== null, "plan anchor rendered");
  eq(h.fleetCalls().length, 1, "initial observe selected project fleet");
  eq(h.reportCalls().length, 1, "initial observe selected project report");
  eq(urlProject(h.fleetCalls()[0].url), "example/app", "initial fleet project");
  eq(urlProject(h.reportCalls()[0].url), "example/app", "initial report project");
  check(Boolean(workBadge()), "work badge rendered");
  eq(workBadge().textContent, "1", "work badge filtered unit count");
  eq(workBadge().getAttribute("aria-label"), "Units", "work badge label");
  eq(workBadge().getAttribute("data-tone"), "warn", "work badge tone");
  eq(document.querySelector('#views [data-focus-key="nav:now"] .badge'), null, "now badge null");

  const dashboardBeforeView = h.dashboardCalls().length;
  document.querySelector('#views [data-focus-key="nav:audit"]').click();
  await h.flush();
  eq(h.ctx.view, "audit", "view click updates ctx view");
  eq(h.ctx.layout, "plan", "view click preserves layout");
  eq(h.history.calls.slice(-1)[0], "./?project=example%2Fapp&view=audit", "view switch writes url");
  eq(h.dashboardCalls().length, dashboardBeforeView, "view switch does not fetch");
  eq(document.querySelector('#views [data-focus-key="nav:audit"]').getAttribute("aria-current"), "page", "audit current");
  eq(document.querySelector('#views [data-focus-key="nav:work"]').getAttribute("aria-current"), null, "work no longer current");
  check(summary().startsWith("audit|example/app|plan|"), "audit summary shown");
  check(document.getElementById("plan") === null, "work anchors removed on view switch");

  const scrolled = [];
  const originalScroll = Element.prototype.scrollIntoView;
  Element.prototype.scrollIntoView = function (...args) {
    scrolled.push(this.id);
    return originalScroll.apply(this, args);
  };
  h.ctx.navigate("work", "board");
  await h.flush();
  eq(h.ctx.view, "work", "board navigate view");
  eq(h.ctx.layout, "board", "board navigate layout");
  eq(h.history.calls.slice(-1)[0], "./?project=example%2Fapp&view=work", "board URL omits layout");
  check(document.getElementById("board") !== null, "board anchor rendered");
  eq(document.getElementById("board").getAttribute("tabindex"), "-1", "anchor tabindex");
  eq(document.getElementById("board").getAttribute("data-focus-key"), "section:board", "board anchor focus key");
  eq(document.activeElement.id, "board", "board anchor focused");
  check(scrolled.includes("board"), "board anchor scrolled");

  h.ctx.navigate("work", "plan");
  await h.flush();
  eq(h.ctx.layout, "plan", "plan navigate layout");
  eq(h.history.calls.slice(-1)[0], "./?project=example%2Fapp&view=work&layout=plan", "plan URL includes layout");
  check(document.getElementById("plan") !== null, "plan anchor rendered");
  eq(document.getElementById("plan").getAttribute("data-focus-key"), "section:plan", "plan anchor focus key");
  eq(document.activeElement.id, "plan", "plan anchor focused");
  check(scrolled.includes("plan"), "plan anchor scrolled");

  h.ctx.navigate("now");
  await h.flush();
  eq(h.ctx.view, "now", "now navigate view");
  eq(h.ctx.layout, "plan", "now navigate preserves layout");
  eq(h.history.calls.slice(-1)[0], "./?project=example%2Fapp", "now URL omits view and layout");
  eq(document.querySelector('#views [data-focus-key="nav:now"]').getAttribute("aria-current"), "page", "now current");
  check(summary().startsWith("now|example/app|plan|"), "now summary keeps layout");

  h.ctx.navigate("audit", "missing-anchor");
  await h.flush();
  eq(document.activeElement.id, "content", "missing anchor focuses content");
  eq(h.history.calls.slice(-1)[0], "./?project=example%2Fapp&view=audit", "missing anchor view wrote url");

  const fleetBeforeSwitch = h.fleetCalls().length;
  const reportBeforeSwitch = h.reportCalls().length;
  document.querySelector('#projects [data-focus-key="project:example/web"]').click();
  await h.flush();
  eq(h.dashboardCalls().slice(-1)[0].url, "/api/v1/dashboard?project=example%2Fweb", "project switch fetch query");
  eq(h.history.calls.slice(-1)[0], "./?project=example%2Fweb&view=audit", "project switch preserves view in url");
  eq(h.ctx.project, "example/web", "project switch ctx project");
  eq(h.ctx.view, "audit", "project switch keeps view");
  eq(document.querySelector('#projects [data-focus-key="project:example/web"]').getAttribute("aria-current"), "page", "switched project current");
  check(summary().startsWith("audit|example/web|"), "switched project summary");
  eq(h.fleetCalls().length, fleetBeforeSwitch + 1, "project switch observe fleet");
  eq(urlProject(h.fleetCalls().slice(-1)[0].url), "example/web", "project switch fleet project");
  eq(h.reportCalls().length, reportBeforeSwitch + 1, "project switch observe report");
  eq(urlProject(h.reportCalls().slice(-1)[0].url), "example/web", "project switch report project");

  const fleetBeforeAll = h.fleetCalls().length;
  const reportBeforeAll = h.reportCalls().length;
  document.querySelector('#projects [data-focus-key="project:all"]').click();
  await h.flush();
  eq(h.dashboardCalls().slice(-1)[0].url, "/api/v1/dashboard", "all projects fetch URL");
  eq(h.history.calls.slice(-1)[0], "./?view=audit", "all projects URL");
  eq(h.ctx.project, "", "all projects ctx project");
  eq(h.fleetCalls().length, fleetBeforeAll + 2, "all projects observes both");
  eq(h.reportCalls().length, reportBeforeAll + 2, "all projects reports both");
  eq(urlProject(h.fleetCalls()[fleetBeforeAll].url), "example/app", "all projects first fleet");
  eq(urlProject(h.fleetCalls()[fleetBeforeAll + 1].url), "example/web", "all projects second fleet");
  eq(workBadge().textContent, "2", "all projects badge count");
  eq(document.querySelector('#views [data-focus-key="nav:replay"]').getAttribute("href"), "/replay/", "replay plain href");

  const dashBeforeBack = h.dashboardCalls().length;
  h.popstate("?project=example%2Fweb&view=audit");
  await h.flush();
  eq(h.dashboardCalls().length, dashBeforeBack + 1, "popstate project reloads");
  eq(h.dashboardCalls().slice(-1)[0].url, "/api/v1/dashboard?project=example%2Fweb", "popstate fetch URL");
  eq(h.ctx.project, "example/web", "popstate restores project");
  eq(h.ctx.view, "audit", "popstate restores view");
  eq(document.querySelector('#projects [data-focus-key="project:example/web"]').getAttribute("aria-current"), "page", "popstate project marker");
  eq(document.querySelector('#views [data-focus-key="nav:audit"]').getAttribute("aria-current"), "page", "popstate view marker");
  check(summary().startsWith("audit|example/web|"), "popstate summary");

  const dashBeforeViewPop = h.dashboardCalls().length;
  h.popstate("?project=example%2Fweb&view=stats");
  await h.flush();
  eq(h.dashboardCalls().length, dashBeforeViewPop, "popstate view change does not fetch");
  eq(h.ctx.view, "stats", "popstate view change updates view");
  eq(document.querySelector('#views [data-focus-key="nav:stats"]').getAttribute("aria-current"), "page", "popstate view marker stats");
  check(summary().startsWith("stats|example/web|"), "popstate view summary");

  h.popstate("?project=example%2Fweb&view=work&layout=plan");
  await h.flush();
  eq(h.dashboardCalls().length, dashBeforeViewPop, "popstate layout change does not fetch");
  eq(h.ctx.view, "work", "popstate work view");
  eq(h.ctx.layout, "plan", "popstate work plan layout");
  check(document.getElementById("plan") !== null, "popstate plan anchor");
  Element.prototype.scrollIntoView = originalScroll;
  await h.cleanup();

  const h2 = makeHarness({ search: "?view=bogus&layout=weird&project=" });
  h2.setResponder(baseResponder({}));
  const controller2 = h2.create();
  controller2.start();
  await h2.flush();
  eq(h2.ctx.project, "", "invalid empty project parsed");
  eq(h2.ctx.view, "now", "invalid view falls back to now");
  eq(h2.ctx.layout, "board", "invalid layout falls back to board");
  eq(h2.history.calls.length, 0, "initial parse does not push history");
  h2.ctx.navigate("work", "plan");
  await h2.flush();
  eq(h2.history.calls.slice(-1)[0], "./?view=work&layout=plan", "work plan URL");
  h2.ctx.navigate("audit");
  await h2.flush();
  eq(h2.history.calls.slice(-1)[0], "./?view=audit", "non-work URL omits layout");
  eq(h2.ctx.layout, "plan", "non-work view preserves layout");
  await h2.cleanup();
`)
	})

	t.Run("mixed-case project selection canonicalizes against registered projects", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const rawApp = baseRaw({
    projects: ["Example/App", "Example/Web"],
    active: { tasks: [], units: [mkUnit("Example/App", 1, "In progress")] },
  });
  const rawWeb = baseRaw({
    projects: ["Example/App", "Example/Web"],
    active: { tasks: [], units: [mkUnit("Example/Web", 2, "Queued")] },
  });
  let webMode = "ok";
  let pendingWeb = null;
  const h = makeHarness({ search: "?project=%20example%2Fapp%20&view=work" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      const project = urlProject(url);
      if (project.toLowerCase() === "ghost/app") {
        return jsonResponse(404, { type: "urn:devflow:unknown-project", detail: project });
      }
      if (project.toLowerCase() === "example/web") {
        if (webMode === "pending") {
          pendingWeb = call;
          return pendingResponse(call);
        }
        return jsonResponse(200, rawWeb);
      }
      return jsonResponse(200, rawApp);
    }
    if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(h.dashboardCalls().length, 1, "initial mixed-case dashboard request count");
  eq(h.dashboardCalls()[0].url, "/api/v1/dashboard?project=example%2Fapp", "initial project URL is trimmed before registry is known");
  eq(h.ctx.project, "Example/App", "ctx project uses canonical registered name");
  eq(h.ctx.model.project, "Example/App", "model project uses canonical registered name");
  eq(document.querySelector('#projects [data-focus-key="project:Example/App"]').getAttribute("aria-current"), "page", "canonical project link current");
  eq(document.querySelector('#projects [data-focus-key="project:Example/Web"]').getAttribute("aria-current"), null, "other project link not current");
  eq(document.querySelector('#projects [data-focus-key="project:all"]').getAttribute("aria-current"), null, "all projects link not current");
  eq(document.querySelector('#views [data-focus-key="nav:replay"]').getAttribute("href"), "/replay/?project=Example%2FApp", "replay href uses canonical project");
  eq(urlProject(h.fleetCalls()[0].url), "Example/App", "observe fleet uses canonical project");
  eq(urlProject(h.reportCalls()[0].url), "Example/App", "observe report uses canonical project");
  eq(document.querySelector('[data-render-key="fixture-summary"]').textContent.split("|")[1], "Example/App", "fixture ctx project canonical");

  h.ctx.navigate("audit");
  await h.flush();
  eq(h.history.calls.slice(-1)[0], "./?project=Example%2FApp&view=audit", "URL written with canonical project");

  const link = document.querySelector('#projects [data-focus-key="project:Example/App"]');
  link.setAttribute("data-project", " example/app ");
  const dashBeforeSame = h.dashboardCalls().length;
  const historyBeforeSame = h.history.calls.length;
  link.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
  await h.flush();
  eq(h.dashboardCalls().length, dashBeforeSame, "mixed-case click on current project does not refetch");
  eq(h.history.calls.length, historyBeforeSame, "mixed-case click on current project does not push history");

  webMode = "pending";
  h.popstate("?project=%20EXAMPLE%2FWEB%20&view=audit");
  await h.flush();
  check(Boolean(pendingWeb), "web project dashboard request pending");
  eq(pendingWeb.url, "/api/v1/dashboard?project=Example%2FWeb", "popstate requests canonical project");
  eq(document.getElementById("status").dataset.state, "loading", "popstate shows loading while pending");
  eq(document.querySelector('#projects [data-focus-key="project:Example/Web"]').getAttribute("aria-current"), "page", "canonical new project current while loading");
  eq(document.querySelector('#projects [data-focus-key="project:Example/App"]').getAttribute("aria-current"), null, "old project not current while loading");
  eq(document.querySelector('#views [data-focus-key="nav:audit"]').getAttribute("aria-current"), "page", "view stays current while loading");
  pendingWeb.resolve(jsonResponse(200, rawWeb));
  await h.flush();
  eq(h.ctx.project, "Example/Web", "resolved popstate project canonical");
  eq(document.getElementById("status").dataset.state, "ok", "resolved popstate status ok");
  eq(document.querySelector('#projects [data-focus-key="project:Example/Web"]').getAttribute("aria-current"), "page", "resolved canonical project current");

  webMode = "ok";
  h.popstate("?project=%20GHOST%2FApp%20");
  await h.flush();
  eq(h.dashboardCalls().slice(-1)[0].url, "/api/v1/dashboard?project=GHOST%2FApp", "unknown project preserves case and trims whitespace");
  eq(document.getElementById("status").dataset.state, "unknown-project", "unknown project state");
  eq(document.getElementById("status").textContent, "Project GHOST/App is not registered.", "unknown project text preserves value");
  eq(document.querySelector('[data-block-key="notice"]').textContent, "Project GHOST/App is not registered.", "unknown notice preserves value");
  h.ctx.navigate("stats");
  await h.flush();
  eq(h.history.calls.slice(-1)[0], "./?project=GHOST%2FApp&view=stats", "unknown project URL keeps original value");
  await h.cleanup();
`)
	})

	t.Run("project navigation dropdown and single project", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const five = ["p1", "p2", "p3", "p4", "p5"];
  const h = makeHarness({ search: "?view=stats" });
  h.setResponder(baseResponder({
    raw: baseRaw({
      projects: five,
      active: { tasks: [], units: [mkUnit("p3", 1, "In progress")] },
    }),
  }));
  const controller = h.create();
  controller.start();
  await h.flush();
  const projectsNav = document.getElementById("projects");
  const select = projectsNav.querySelector("select.project-select");
  check(Boolean(select), "more than four projects uses select");
  eq(projectsNav.querySelectorAll("a").length, 0, "select replaces project links");
  eq(select.getAttribute("data-focus-key"), "project-select", "project select focus key");
  eq(select.getAttribute("aria-label"), "Project", "project select aria label");
  eq(Array.from(select.options).map((option) => option.value), ["", "p1", "p2", "p3", "p4", "p5"], "project option values");
  eq(select.options[0].textContent, "All projects (5)", "all projects option text counts the projects");
  check(select.options[0].selected, "all projects selected");
  eq(document.querySelector('#views [data-focus-key="nav:stats"]').getAttribute("aria-current"), "page", "view kept with select");
  eq(document.querySelector('#views [data-focus-key="nav:replay"]').getAttribute("href"), "/replay/", "replay href without project");

  const beforeSwitch = h.dashboardCalls().length;
  select.value = "p3";
  select.dispatchEvent(new Event("change", { bubbles: true }));
  await h.flush();
  eq(h.ctx.project, "p3", "select switches project");
  eq(h.history.calls.slice(-1)[0], "./?project=p3&view=stats", "select preserves view in URL");
  eq(h.dashboardCalls().length, beforeSwitch + 1, "select reloads dashboard");
  eq(h.dashboardCalls().slice(-1)[0].url, "/api/v1/dashboard?project=p3", "select fetch URL");
  eq(urlProject(h.fleetCalls().slice(-1)[0].url), "p3", "select observes selected fleet");
  eq(urlProject(h.reportCalls().slice(-1)[0].url), "p3", "select observes selected report");
  const selectAfter = projectsNav.querySelector("select.project-select");
  check(Boolean(selectAfter), "select remains after switch");
  eq(selectAfter.value, "p3", "select keeps selection");
  eq(document.querySelector('#views [data-focus-key="nav:stats"]').getAttribute("aria-current"), "page", "select keeps view");
  eq(document.querySelector('#views [data-focus-key="nav:replay"]').getAttribute("href"), "/replay/?project=p3", "replay href with project");

  const beforeLang = h.dashboardCalls().length;
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  eq(projectsNav.querySelector("select").options[0].textContent, "全部项目（5 个）", "zh all projects option");
  eq(projectsNav.querySelector("select").value, "p3", "zh keeps select value");
  eq(document.querySelector('#views [data-focus-key="nav:stats"]').textContent, "统计", "zh keeps view tab");
  eq(h.dashboardCalls().length, beforeLang, "select language switch does not fetch");
  eq(Array.from(i18n.missingKeys()).length, 0, "select zh has no missing keys");
  await h.cleanup();

  const h2 = makeHarness({ search: "?view=work" });
  h2.setResponder(baseResponder({
    raw: baseRaw({
      projects: ["p1", "p2", "p3"],
      active: { tasks: [], units: [mkUnit("p1", 1, "Queued")] },
    }),
  }));
  const controller2 = h2.create();
  controller2.start();
  await h2.flush();
  const nav2 = document.getElementById("projects");
  eq(nav2.querySelector("select"), null, "four or fewer projects use links");
  eq(nav2.querySelectorAll("a").length, 4, "project link count");
  eq(Array.from(nav2.querySelectorAll("a")).map((link) => link.getAttribute("data-focus-key")),
    ["project:all", "project:p1", "project:p2", "project:p3"], "project link focus keys");
  eq(nav2.querySelector('[data-focus-key="project:all"]').getAttribute("href"), "./?view=work", "all link preserves view");
  eq(nav2.querySelector('[data-focus-key="project:p1"]').getAttribute("href"), "./?project=p1&view=work", "project link preserves view");
  eq(nav2.querySelector('[data-focus-key="project:all"]').getAttribute("aria-current"), "page", "all link current");
  nav2.querySelector('[data-focus-key="project:p2"]').click();
  await h2.flush();
  eq(h2.ctx.project, "p2", "project link switches project");
  eq(h2.ctx.view, "work", "project link keeps view");
  eq(h2.history.calls.slice(-1)[0], "./?project=p2&view=work", "project link URL");
  eq(nav2.querySelector('[data-focus-key="project:p2"]').getAttribute("aria-current"), "page", "project link current");
  eq(nav2.querySelector('[data-focus-key="project:all"]').getAttribute("aria-current"), null, "all link not current");
  h2.ctx.navigate("now");
  await h2.flush();
  eq(nav2.querySelector('[data-focus-key="project:p1"]').getAttribute("href"), "./?project=p1", "project link omits default view");
  await h2.cleanup();

  const h3 = makeHarness();
  h3.setResponder(baseResponder({
    raw: baseRaw({ projects: ["only/app"] }),
  }));
  const controller3 = h3.create();
  controller3.start();
  await h3.flush();
  const nav3 = document.getElementById("projects");
  const single = nav3.querySelector(".project-only");
  check(Boolean(single), "single project uses project-only label");
  eq(single.textContent, "only/app", "single project label text");
  eq(single.getAttribute("title"), "only/app", "single project label title");
  eq(nav3.querySelectorAll("a").length, 0, "single project label has no links");
  eq(nav3.querySelector("select"), null, "single project label has no select");
  eq(h3.history.calls.length, 0, "initial single project does not push");
  h3.popstate("?project=only%2Fapp");
  await h3.flush();
  eq(h3.ctx.project, "only/app", "popstate selects single project");
  eq(nav3.querySelectorAll("a").length, 2, "selected single project shows links");
  eq(nav3.querySelector('[data-focus-key="project:only/app"]').getAttribute("aria-current"), "page", "selected single project current");
  eq(nav3.querySelector('[data-focus-key="project:all"]').getAttribute("aria-current"), null, "selected single project all not current");
  eq(document.querySelector('#views [data-focus-key="nav:replay"]').getAttribute("href"), "/replay/?project=only%2Fapp", "single project replay href");
  await h3.cleanup();
`)
	})

	t.Run("language switching preserves view state", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let units = 1;
  const h = makeHarness({ search: "?project=example%2Fapp&view=work" });
  h.setResponder(baseResponder({
    dashboard: () => jsonResponse(200, baseRaw({
      active: {
        tasks: [],
        units: Array.from({ length: units }, (_, index) => mkUnit("example/app", index + 1, "In progress")),
      },
    })),
    fleet: () => jsonResponse(200, fleetBody([])),
    report: () => jsonResponse(200, reportBody([])),
  }));
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(document.querySelector('#views [data-focus-key="nav:work"] .badge').textContent, "1", "badge starts at one");
  eq(document.querySelector('#views [data-focus-key="nav:work"] .badge').getAttribute("aria-label"), "Units", "badge label starts in en");
  const filterNode = document.querySelector('[data-focus-key="fixture-filter"]');
  eq(filterNode.textContent, "All", "filter starts at all");
  filterNode.focus();
  filterNode.click();
  await h.flush();
  const refocused = document.querySelector('[data-focus-key="fixture-filter"]');
  eq(refocused.textContent, "User", "filter toggled to user");
  check(document.activeElement === refocused, "focus follows filter rebuild");
  const selectedNode = document.querySelector('[data-focus-key="fixture-selected"]');
  eq(selectedNode.getAttribute("data-selected"), "a", "selected starts at a");
  eq(selectedNode.getAttribute("aria-pressed"), "false", "selected starts unpressed");
  selectedNode.focus();
  selectedNode.click();
  await h.flush();
  const selectedAfter = document.querySelector('[data-focus-key="fixture-selected"]');
  eq(selectedAfter.getAttribute("data-selected"), "b", "selected toggled to b");
  eq(selectedAfter.getAttribute("aria-pressed"), "true", "selected toggled pressed");
  eq(selectedAfter.textContent, "User", "selected toggled label");
  check(document.activeElement === selectedAfter, "focus follows selection rebuild");
  eq(h.ctx.ui.get("fixture:selected", ""), "b", "selection stored in ui");
  const details = document.querySelector('details[data-state-key="fixture:details"]');
  eq(details.open, false, "details start closed");
  details.open = true;
  details.dispatchEvent(new Event("toggle"));
  eq(h.ctx.ui.get("fixture:details", false), true, "details stored open");
  const pager = document.querySelector('#content [data-focus-key="pager:fixture-list"]');
  check(pager !== null, "pager control exists");
  pager.click();
  eq(document.querySelectorAll('[data-render-key^="fixture-item:"]').length, 2, "pager shows second item");
  eq(h.ctx.ui.get("pager:fixture-list", 0), 2, "pager stored shown count");
  const focusNode = document.querySelector('[data-focus-key="fixture-focus"]');
  focusNode.focus();
  eq(document.activeElement, focusNode, "fixture focus ready");
  const dashBefore = h.dashboardCalls().length;
  const observeBefore = h.observeCalls().length;
  const titleBefore = document.title;

  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  eq(h.ctx.locale, "zh", "zh ctx locale");
  eq(localStorage.getItem("devflow.dashboard.locale"), "zh", "zh stored");
  eq(document.documentElement.lang, "zh-CN", "zh html lang");
  eq(document.querySelector('#language [data-focus-key="language:zh"]').getAttribute("aria-pressed"), "true", "zh pressed");
  eq(document.querySelector('#language [data-focus-key="language:en"]').getAttribute("aria-pressed"), "false", "en unpressed while zh");
  eq(document.querySelector('#status').textContent, "已更新", "zh status text");
  eq(document.querySelector('#status').dataset.state, "ok", "zh status state");
  check(document.querySelector('#status-time').textContent.includes("秒前"), "zh status age");
  eq(document.querySelector('#refresh-toggle').textContent, "暂停", "zh toggle text");
  eq(document.querySelector('#refresh-toggle').getAttribute("aria-label"), "暂停刷新", "zh toggle accessible name");
  eq(document.querySelector('#refresh-now').textContent, "刷新", "zh refresh now");
  eq(document.querySelector('#refresh-now').getAttribute("aria-label"), "立即刷新", "zh refresh now accessible name");
  eq(document.querySelector('.skip-link').textContent, "跳到主内容", "zh skip link");
  eq(document.querySelector('#projects').getAttribute("aria-label"), "项目", "zh projects label");
  eq(document.querySelector('#views').getAttribute("aria-label"), "视图", "zh views label");
  eq(document.querySelector('.refresh-controls').getAttribute("aria-label"), "刷新控件", "zh refresh controls label");
  eq(document.querySelector('#language').getAttribute("aria-label"), "语言", "zh language label");
  eq(document.querySelector('#views [data-focus-key="nav:work"]').textContent, "工作1", "zh work tab with badge");
  eq(document.querySelector('#views [data-focus-key="nav:work"] .badge').getAttribute("aria-label"), "单元", "zh badge label");
  eq(document.querySelector('#views [data-focus-key="nav:work"] .badge').getAttribute("data-tone"), "warn", "badge tone survives");
  eq(document.querySelector('#views [data-focus-key="nav:replay"]').textContent, "回放", "zh replay label");
  eq(document.title, titleBefore, "title preserved across language switch");
  const zhSummary = document.querySelector('[data-render-key="fixture-summary"]');
  check(zhSummary.textContent.startsWith("work|example/app|board|zh|"), "zh summary reflects ctx locale");
  check(zhSummary.textContent.includes("等你处理"), "zh summary translated");
  eq(document.querySelector('[data-focus-key="fixture-filter"]').textContent, "用户", "zh filter preserved");
  eq(document.querySelector('[data-focus-key="fixture-selected"]').getAttribute("data-selected"), "b", "zh selection preserved");
  eq(document.querySelector('[data-focus-key="fixture-selected"]').textContent, "用户", "zh selection label");
  eq(document.querySelector('[data-focus-key="fixture-selected"]').getAttribute("aria-pressed"), "true", "zh selection pressed");
  eq(document.querySelector('details[data-state-key="fixture:details"]').open, true, "zh details stays open");
  eq(document.querySelectorAll('[data-render-key^="fixture-item:"]').length, 2, "zh pager keeps shown count");
  eq(document.querySelector('#content [data-focus-key="pager:fixture-list"]').textContent, "再显示 1 项还有 1 项没有显示", "zh pager label");
  eq(document.activeElement.getAttribute("data-focus-key"), "fixture-focus", "zh preserves focus");
  eq(h.ctx.ui.get("fixture:filter", ""), "user", "zh ui filter remains");
  eq(h.ctx.ui.get("fixture:selected", ""), "b", "zh ui selection remains");
  eq(h.ctx.ui.get("fixture:details", false), true, "zh ui details remains");
  eq(h.ctx.ui.get("pager:fixture-list", 0), 2, "zh ui pager remains");
  eq(h.dashboardCalls().length, dashBefore, "zh language switch does not fetch dashboard");
  eq(h.observeCalls().length, observeBefore, "zh language switch does not fetch observe");
  eq(Array.from(i18n.missingKeys()).length, 0, "zh fixture switch has no missing keys");

  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();
  eq(h.ctx.locale, "en", "en ctx locale");
  eq(localStorage.getItem("devflow.dashboard.locale"), "en", "en stored");
  eq(document.documentElement.lang, "en", "en html lang");
  eq(document.querySelector('#language [data-focus-key="language:en"]').getAttribute("aria-pressed"), "true", "en pressed");
  eq(document.querySelector('#language [data-focus-key="language:zh"]').getAttribute("aria-pressed"), "false", "zh unpressed while en");
  eq(document.querySelector('#status').textContent, "Updated", "en status text");
  eq(document.querySelector('#views [data-focus-key="nav:work"]').textContent, "Work1", "en work tab with badge");
  const enSummary = document.querySelector('[data-render-key="fixture-summary"]');
  check(enSummary.textContent.startsWith("work|example/app|board|en|"), "en summary reflects ctx locale");
  check(enSummary.textContent.includes("Needs you"), "en summary text restored");
  eq(document.querySelector('[data-focus-key="fixture-filter"]').textContent, "User", "en filter preserved");
  eq(document.querySelector('[data-focus-key="fixture-selected"]').getAttribute("data-selected"), "b", "en selection preserved");
  eq(document.querySelector('[data-focus-key="fixture-selected"]').textContent, "User", "en selection label");
  eq(document.querySelector('details[data-state-key="fixture:details"]').open, true, "en details stays open");
  eq(document.querySelectorAll('[data-render-key^="fixture-item:"]').length, 2, "en pager keeps shown count");
  eq(document.querySelector('#content [data-focus-key="pager:fixture-list"]').textContent, "Show 1 more1 not shown", "en pager label restored");
  eq(document.activeElement.getAttribute("data-focus-key"), "fixture-focus", "en preserves focus");
  eq(h.dashboardCalls().length, dashBefore, "en language switch does not fetch dashboard");
  eq(h.observeCalls().length, observeBefore, "en language switch does not fetch observe");

  units = 2;
  controller.refreshNow();
  await h.flush();
  eq(document.querySelector('#views [data-focus-key="nav:work"] .badge').textContent, "2", "refresh updates badge count");
  eq(document.querySelector('[data-focus-key="fixture-filter"]').textContent, "User", "refresh preserves filter");
  eq(document.querySelector('[data-focus-key="fixture-selected"]').getAttribute("data-selected"), "b", "refresh preserves selection");
  eq(document.querySelector('details[data-state-key="fixture:details"]').open, true, "refresh preserves open details");
  eq(document.querySelectorAll('[data-render-key^="fixture-item:"]').length, 2, "refresh preserves pager count");
  eq(document.querySelector('#content [data-focus-key="pager:fixture-list"]').textContent, "Show 1 more1 not shown", "refresh preserves pager control");
  eq(document.activeElement.getAttribute("data-focus-key"), "fixture-focus", "refresh preserves focus");
  check(document.querySelector('[data-render-key="fixture-summary"]').textContent.includes("units=2"), "refresh updates model data");
  eq(h.ctx.ui.get("fixture:filter", ""), "user", "refresh keeps ui filter");
  eq(h.ctx.ui.get("fixture:selected", ""), "b", "refresh keeps ui selection");
  eq(h.ctx.ui.get("pager:fixture-list", 0), 2, "refresh keeps ui pager");

  h.ctx.navigate("now");
  await h.flush();
  check(document.querySelector('[data-render-key="fixture-summary"]').textContent.startsWith("now|example/app|board|en|"), "switched to now fixture");
  eq(document.querySelector('[data-focus-key="fixture-filter"]').textContent, "User", "view switch carries filter");
  eq(document.querySelector('[data-focus-key="fixture-selected"]').getAttribute("data-selected"), "b", "view switch carries selection");
  eq(document.querySelector('details[data-state-key="fixture:details"]').open, true, "view switch carries open details");
  eq(document.querySelectorAll('[data-render-key^="fixture-item:"]').length, 2, "view switch carries pager count");
  h.ctx.navigate("work");
  await h.flush();
  eq(document.querySelector('#views [data-focus-key="nav:work"]').getAttribute("aria-current"), "page", "work view restored");
  eq(document.querySelector('[data-focus-key="fixture-filter"]').textContent, "User", "returning view restores filter");
  eq(document.querySelector('[data-focus-key="fixture-selected"]').getAttribute("data-selected"), "b", "returning view restores selection");
  eq(document.querySelector('details[data-state-key="fixture:details"]').open, true, "returning view restores open details");
  eq(document.querySelectorAll('[data-render-key^="fixture-item:"]').length, 2, "returning view restores pager count");
  eq(h.ctx.ui.get("fixture:details", false), true, "returning view keeps ui details");

  const enButton = document.querySelector('#language [data-focus-key="language:en"]');
  enButton.focus();
  enButton.click();
  await h.flush();
  check(document.activeElement === enButton, "focused en button stays focused");
  const zhButton = document.querySelector('#language [data-focus-key="language:zh"]');
  zhButton.focus();
  zhButton.click();
  await h.flush();
  check(document.activeElement === zhButton, "focused zh button stays focused");
  eq(document.documentElement.lang, "zh-CN", "zh button focus switch lang");
  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();
  await h.cleanup();
`)
	})

	t.Run("initial locale follows storage and browser language", func(t *testing.T) {
		storedCtx := openRedesignKernelTestPage(t, redesignAddInitScript(`
  try { window.localStorage.setItem("devflow.dashboard.locale", "zh"); } catch (_) {}
  try { Object.defineProperty(window.navigator, "language", { configurable: true, get: () => "en-US" }); } catch (_) {}
`))
		evaluateRedesignKernelChecks(t, storedCtx, `
  const h = makeHarness({ keepLocale: true });
  h.setResponder(baseResponder({}));
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(i18n.locale(), "zh", "stored zh wins over en browser");
  eq(h.ctx.locale, "zh", "stored zh passed to ctx");
  eq(document.documentElement.lang, "zh-CN", "stored zh html lang");
  eq(localStorage.getItem("devflow.dashboard.locale"), "zh", "stored zh left in storage");
  eq(document.getElementById("status").textContent, "已更新", "stored zh status");
  eq(document.querySelector('#views [data-focus-key="nav:now"]').textContent, "当前", "stored zh nav label");
  eq(document.querySelector('#language [data-focus-key="language:zh"]').getAttribute("aria-pressed"), "true", "stored zh button pressed");
  eq(Array.from(i18n.missingKeys()).length, 0, "stored zh has no missing keys");
  await h.cleanup();
`)

		browserCtx := openRedesignKernelTestPage(t, redesignAddInitScript(`
  try { window.localStorage.removeItem("devflow.dashboard.locale"); } catch (_) {}
  try { Object.defineProperty(window.navigator, "language", { configurable: true, get: () => "zh-CN" }); } catch (_) {}
`))
		evaluateRedesignKernelChecks(t, browserCtx, `
  const h = makeHarness({ keepLocale: true });
  h.setResponder(baseResponder({}));
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(i18n.locale(), "zh", "browser zh selected without storage");
  eq(h.ctx.locale, "zh", "browser zh passed to ctx");
  eq(document.documentElement.lang, "zh-CN", "browser zh html lang");
  eq(localStorage.getItem("devflow.dashboard.locale"), null, "browser default does not write storage");
  eq(document.getElementById("status").textContent, "已更新", "browser zh status");
  eq(document.querySelector('#refresh-now').textContent, "刷新", "browser zh refresh now");
  eq(document.querySelector('#refresh-now').getAttribute("aria-label"), "立即刷新", "browser zh refresh now accessible name");
  eq(Array.from(i18n.missingKeys()).length, 0, "browser zh has no missing keys");
  await h.cleanup();
`)

		storedEnCtx := openRedesignKernelTestPage(t, redesignAddInitScript(`
  try { window.localStorage.setItem("devflow.dashboard.locale", "en"); } catch (_) {}
  try { Object.defineProperty(window.navigator, "language", { configurable: true, get: () => "zh-CN" }); } catch (_) {}
`))
		evaluateRedesignKernelChecks(t, storedEnCtx, `
  const h = makeHarness({ keepLocale: true });
  h.setResponder(baseResponder({}));
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(i18n.locale(), "en", "stored en wins over zh browser");
  eq(h.ctx.locale, "en", "stored en passed to ctx");
  eq(document.documentElement.lang, "en", "stored en html lang");
  eq(localStorage.getItem("devflow.dashboard.locale"), "en", "stored en left in storage");
  eq(document.getElementById("status").textContent, "Updated", "stored en status");
  eq(document.querySelector('#views [data-focus-key="nav:now"]').textContent, "Now", "stored en nav label");
  await h.cleanup();
`)
	})

	t.Run("optional fields render when present and omit when missing", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const queriedAt = "2026-12-20T11:59:30Z";
  const presentRaw = baseRaw({
    shelved_changes: [{
      source: "notify",
      sequence: 7,
      failures: 3,
      last_error: "boom",
      last_failed_at: "2026-12-20T11:30:00Z",
    }],
    sessions: [
      mkSession("active", { last_queried_at: queriedAt, wake: "peers" }),
      mkSession("never", { last_queried_at: null, wake: "none" }),
      mkSession("invalid", { last_queried_at: "not-a-time", wake: "bogus" }),
      mkSession("missing", {}),
    ],
  });
  const h = makeHarness({ search: "?project=example%2Fapp&view=work" });
  h.setResponder(baseResponder({ raw: presentRaw }));
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(document.querySelector('#status').dataset.state, "ok", "optional present load ok");
  eq(h.lastModel.shelvedAvailable, true, "present shelved available");
  eq(h.lastModel.shelved.length, 1, "present shelved count");
  eq(h.lastModel.shelved[0].source, "notify", "shelved source");
  eq(h.lastModel.shelved[0].sequence, 7, "shelved sequence");
  eq(h.lastModel.shelved[0].failures, 3, "shelved failures");
  eq(h.lastModel.shelved[0].lastError, "boom", "shelved error");
  eq(h.lastModel.shelved[0].lastFailedAt, "2026-12-20T11:30:00Z", "shelved last failed");
  const byName = (name) => h.lastModel.sessions.find((session) => session.name === name);
  eq(byName("active").lastQueried, Date.parse(queriedAt), "valid last queried parsed");
  eq(byName("active").wake, "peers", "valid wake kept");
  eq(byName("never").lastQueried, null, "null last queried kept");
  eq(byName("never").wake, "none", "none wake kept");
  eq(byName("invalid").lastQueried, undefined, "invalid last queried dropped");
  eq(byName("invalid").wake, undefined, "invalid wake dropped");
  eq(byName("missing").lastQueried, undefined, "missing last queried stays undefined");
  eq(byName("missing").wake, undefined, "missing wake stays undefined");

  eq(
    document.querySelector('[data-render-key="shelved"]').textContent,
    "notify · sequence 7 · 3 failures · boom · last failed 2026-12-20T11:30:00Z",
    "en shelved row rendered",
  );
  const seconds = Math.max(0, Math.round((h.lastModel.now - Date.parse(queriedAt)) / 1000));
  eq(document.querySelector('[data-render-key="session-queried:active"]').textContent, "queried:" + seconds, "en queried age rendered");
  eq(document.querySelector('[data-render-key="session-wake:active"]').textContent, "wake peers", "en wake rendered");
  eq(document.querySelector('[data-render-key="session-queried:never"]').textContent, "Never", "en never queried rendered");
  eq(document.querySelector('[data-render-key="session-wake:never"]').textContent, "wake none", "en none wake rendered");
  eq(document.querySelector('[data-render-key="session-queried:invalid"]'), null, "en invalid queried omitted");
  eq(document.querySelector('[data-render-key="session-wake:invalid"]'), null, "en invalid wake omitted");
  eq(document.querySelector('[data-render-key="session-queried:missing"]'), null, "en missing queried omitted");
  eq(document.querySelector('[data-render-key="session-wake:missing"]'), null, "en missing wake omitted");

  const callsBeforeZh = h.dashboardCalls().length + h.observeCalls().length;
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  await h.flush();
  eq(
    document.querySelector('[data-render-key="shelved"]').textContent,
    "notify · 序号 7 · 失败 3 次 · boom · 最近一次失败 2026-12-20T11:30:00Z",
    "zh shelved row rendered",
  );
  eq(document.querySelector('[data-render-key="session-queried:active"]').textContent, "查询通知:" + seconds, "zh queried age rendered");
  eq(document.querySelector('[data-render-key="session-wake:active"]').textContent, "唤醒 peers", "zh wake rendered");
  eq(document.querySelector('[data-render-key="session-queried:never"]').textContent, "从未", "zh never queried rendered");
  eq(document.querySelector('[data-render-key="session-queried:invalid"]'), null, "zh invalid queried omitted");
  eq(document.querySelector('[data-render-key="session-wake:invalid"]'), null, "zh invalid wake omitted");
  eq(Array.from(i18n.missingKeys()).length, 0, "optional fields zh has no missing keys");
  eq(h.dashboardCalls().length + h.observeCalls().length, callsBeforeZh, "optional fields language switch does not fetch");

  h.setResponder(baseResponder({ raw: baseRaw({ sessions: [mkSession("plain")] }) }));
  controller.refreshNow();
  await h.flush();
  eq(document.querySelector('#status').dataset.state, "ok", "missing optional fields load ok");
  eq(h.lastModel.shelvedAvailable, false, "missing shelved unavailable");
  eq(h.lastModel.shelved.length, 0, "missing shelved empty");
  eq(h.lastModel.sessions[0].lastQueried, undefined, "missing last queried undefined");
  eq(h.lastModel.sessions[0].wake, undefined, "missing wake undefined");
  eq(document.querySelector('[data-render-key="shelved"]'), null, "missing shelved omitted in en");
  eq(document.querySelector('[data-render-key="session-queried:plain"]'), null, "missing queried omitted in en");
  eq(document.querySelector('[data-render-key="session-wake:plain"]'), null, "missing wake omitted in en");
  eq(Array.from(i18n.missingKeys()).length, 0, "missing optional fields zh has no missing keys");

  document.querySelector('#language [data-focus-key="language:en"]').click();
  await h.flush();
  h.setResponder(baseResponder({ raw: baseRaw({ shelved_changes: [], sessions: [] }) }));
  controller.refreshNow();
  await h.flush();
  eq(document.querySelector('#status').dataset.state, "ok", "empty optional fields load ok");
  eq(h.lastModel.shelvedAvailable, true, "empty shelved array available");
  eq(h.lastModel.shelved.length, 0, "empty shelved array empty");
  eq(h.lastModel.sessions.length, 0, "empty sessions omitted");
  eq(document.querySelector('[data-render-key="shelved"]'), null, "empty shelved array renders nothing");
  await h.cleanup();
`)
	})

	t.Run("stop clears timers aborts requests and removes listeners", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      return pendingResponse(call);
    }
    return jsonResponse(404, { type: "urn:devflow:not-found" });
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(h.dashboardCalls().length, 1, "pending dashboard started");
  const pending = h.dashboardCalls()[0];
  eq(pending.aborted, false, "dashboard request not aborted before stop");
  check(h.activeTimers.size >= 3, "timers registered while running");
  eq(document.getElementById("status").dataset.state, "loading", "loading before stop");
  eq(document.getElementById("refresh-toggle").textContent, "Pause", "toggle before stop");
  eq(document.getElementById("refresh-toggle").getAttribute("aria-label"), "Pause refresh", "toggle accessible name before stop");

  controller.stop();
  controller.stop();
  await h.flush();
  eq(pending.aborted, true, "stop aborts dashboard request");
  eq(pending.signal.aborted, true, "stop aborts dashboard signal");
  eq(h.activeTimers.size, 0, "stop clears injected timers");
  eq(timerState.timers.size, 0, "stop leaves no browser timers");

  const storageBefore = new Map(h.storageData);
  const callsBefore = h.calls.length;
  const historyBefore = h.history.calls.length;
  const statusBefore = document.getElementById("status").textContent;
  const toggleBefore = document.getElementById("refresh-toggle").textContent;
  const langBefore = document.documentElement.lang;

  document.getElementById("refresh-now").click();
  document.getElementById("refresh-toggle").click();
  document.querySelector('#language [data-focus-key="language:zh"]').click();
  const workLink = document.querySelector('#views [data-focus-key="nav:work"]');
  workLink.setAttribute("href", "#stopped-work");
  workLink.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
  const allLink = document.querySelector('#projects [data-focus-key="project:all"]');
  allLink.setAttribute("href", "#stopped-project");
  allLink.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
  h.popstate("?project=example%2Fweb&view=audit");
  h.fakeNow = 1765000999000;
  window.dispatchEvent(new Event("pagehide"));
  let visibility = "hidden";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
  document.dispatchEvent(new Event("visibilitychange"));
  try {
    delete document.visibilityState;
  } catch (_) {}
  await h.flush();
  eq(h.calls.length, callsBefore, "stopped controller sends no requests");
  eq(h.history.calls.length, historyBefore, "stopped controller pushes no history");
  eq(document.getElementById("status").textContent, statusBefore, "stopped controller keeps status");
  eq(document.getElementById("refresh-toggle").textContent, toggleBefore, "stopped controller keeps toggle");
  eq(document.documentElement.lang, langBefore, "stopped controller ignores language clicks");
  eq(h.storageData.get("devflow.dashboard.locale"), storageBefore.get("devflow.dashboard.locale"), "stopped controller keeps locale storage");
  eq(h.storageData.has("devflow.dashboard.last-seen"), false, "stopped controller writes no last seen");
  eq(document.querySelector('#views [data-focus-key="nav:now"]').getAttribute("aria-current"), "page", "stopped controller keeps current view");
  await h.cleanup();

  const h2 = makeHarness();
  h2.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw());
    }
    if (call.url.startsWith("/api/v1/observe/trains")) {
      return call.url.startsWith("/api/v1/observe/trains/")
        ? jsonResponse(200, trainBody(urlTarget(call.url)))
        : pendingResponse(call);
    }
    if (call.url.startsWith("/api/v1/observe/report")) {
      return pendingResponse(call);
    }
    return jsonResponse(404, { type: "urn:devflow:not-found" });
  });
  const controller2 = h2.create();
  controller2.start();
  await h2.flush();
  eq(h2.fleetCalls().length, 1, "observe fleet pending");
  eq(h2.reportCalls().length, 1, "observe report pending");
  const fleetCall = h2.fleetCalls()[0];
  const reportCall = h2.reportCalls()[0];
  eq(fleetCall.aborted, false, "fleet not aborted before stop");
  eq(reportCall.aborted, false, "report not aborted before stop");
  controller2.stop();
  await h2.flush();
  eq(fleetCall.aborted, true, "stop aborts observe fleet request");
  eq(reportCall.aborted, true, "stop aborts observe report request");
  eq(h2.activeTimers.size, 0, "observe stop clears injected timers");
  eq(timerState.timers.size, 0, "observe stop leaves no browser timers");
  const h2CallsBefore = h2.calls.length;
  document.getElementById("refresh-now").click();
  h2.popstate("?project=example%2Fapp&view=work");
  await h2.flush();
  eq(h2.calls.length, h2CallsBefore, "stopped observe controller sends no requests");
  await h2.cleanup();
`)
	})

	t.Run("stop unsubscribes locale and DOM listeners", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let probeCalls = 0;
  const removeProbe = i18n.onLocale(() => { probeCalls += 1; });
  check(typeof removeProbe === "function", "onLocale returns unsubscribe function");
  removeProbe();
  i18n.setLocale("zh");
  i18n.setLocale("en");
  eq(probeCalls, 0, "unsubscribed locale listener is not called");

  const kernelIds = new Set(["projects", "views", "language", "refresh-toggle", "refresh-now"]);
  const watchedTarget = (target) => target === document || target === window
    || (target && typeof target.id === "string" && kernelIds.has(target.id));
  const domAdded = [];
  const domRemoved = [];
  const originalAdd = EventTarget.prototype.addEventListener;
  const originalRemove = EventTarget.prototype.removeEventListener;
  EventTarget.prototype.addEventListener = function (type, listener, options) {
    if (watchedTarget(this)) domAdded.push({ target: this, type, listener });
    return originalAdd.call(this, type, listener, options);
  };
  EventTarget.prototype.removeEventListener = function (type, listener, options) {
    if (watchedTarget(this)) domRemoved.push({ target: this, type, listener });
    return originalRemove.call(this, type, listener, options);
  };
  const setAdded = [];
  const setDeleted = [];
  const originalSetAdd = Set.prototype.add;
  const originalSetDelete = Set.prototype.delete;
  Set.prototype.add = function (value) {
    if (typeof value === "function") setAdded.push({ set: this, fn: value });
    return originalSetAdd.call(this, value);
  };
  Set.prototype.delete = function (value) {
    if (typeof value === "function") setDeleted.push({ set: this, fn: value });
    return originalSetDelete.call(this, value);
  };
  try {
    const h = makeHarness();
    h.setResponder(baseResponder({ raw: baseRaw() }));
    const controller = h.create();
    controller.start();
    await h.flush();
    eq(domAdded.length, 10, "controller registers document, window and header listeners");
    const localeAdds = setAdded.filter((entry) => !domAdded.some((item) => item.listener === entry.fn));
    check(localeAdds.length >= 1, "controller registers locale listener");
    controller.stop();
    await h.flush();
    for (const entry of domAdded) {
      check(
        domRemoved.some((removed) =>
          removed.target === entry.target && removed.type === entry.type && removed.listener === entry.listener),
        "stop removes DOM listener " + entry.type,
      );
    }
    for (const entry of localeAdds) {
      check(
        setDeleted.some((deleted) => deleted.set === entry.set && deleted.fn === entry.fn),
        "stop releases locale subscription",
      );
    }
    controller.stop();
    eq(probeCalls, 0, "stopped controller leaves probe listener untouched");
    await h.cleanup();
  } finally {
    EventTarget.prototype.addEventListener = originalAdd;
    EventTarget.prototype.removeEventListener = originalRemove;
    Set.prototype.add = originalSetAdd;
    Set.prototype.delete = originalSetDelete;
  }
`)
	})

	t.Run("navigate keepUrl preserves address and ordinary calls still write", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder(baseResponder({}));
  h.create().start();
  await h.flush();
  const beforeHref = h.location.href;
  const beforeSearch = h.location.search;
  const beforeCalls = h.history.calls.length;
  const beforeRequests = h.calls.length;
  h.ctx.navigate("audit", "anomalies", { keepUrl: true });
  eq(h.ctx.view, "audit", "keepUrl switches view");
  eq(document.querySelector('[data-view="audit"]').getAttribute("aria-current"), "page", "keepUrl header active");
  eq(h.location.href, beforeHref, "keepUrl leaves href");
  eq(h.location.search, beforeSearch, "keepUrl leaves query");
  eq(h.history.calls.length, beforeCalls, "keepUrl does not push history");
  eq(h.calls.length, beforeRequests, "keepUrl sends no request");
  h.ctx.navigate("work", "plan");
  eq(h.ctx.view, "work", "ordinary navigation view");
  eq(h.ctx.layout, "plan", "ordinary navigation layout");
  eq(h.history.calls.length, beforeCalls + 1, "ordinary navigation writes URL");
  check(h.location.search.includes("view=work"), "ordinary navigation URL view");
  check(h.location.search.includes("layout=plan"), "ordinary navigation URL layout");
  h.ctx.navigate("now", "needs", { keepUrl: false });
  eq(h.history.calls.length, beforeCalls + 2, "keepUrl false still writes URL");
  await h.cleanup();
`)
	})

	t.Run("observe refresh reloads expanded and existing detail targets", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let holdMain = false;
  let failMain = false;
  let pendingMain = null;
  const requested = [];
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      const name = urlTarget(url);
      requested.push(name);
      if (name === "main" && holdMain) {
        const p = pendingResponse(call);
        pendingMain = { call, p };
        return p;
      }
      if (name === "main" && failMain) return jsonResponse(500, {});
      return jsonResponse(200, trainBody(name));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      return jsonResponse(200, fleetBody([
        fleetTarget("release/v1", 1, 0),
        fleetTarget("main", 0, 0),
        fleetTarget("idle2", 0, 0),
      ]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const captureViews = (harness) => viewsMod.VIEWS.map((view) => ({
    key: view.key,
    label: view.label,
    badge(model) { return view.badge(model); },
    blocks(model, ctx) {
      harness.ctx = ctx;
      return view.blocks(model, ctx);
    },
  }));
  const controller = h.create({ views: captureViews(h) });
  controller.start();
  await h.flush();
  const targetOf = (name) => h.ctx.model.trains[0].targets.find((target) => target.target === name);
  eq(requested.slice(), ["release/v1"], "initial busy detail only");
  check(targetOf("release/v1").detail !== null, "busy target detail loaded");
  check(targetOf("main").detail === null, "idle target detail not loaded");

  controller.refreshNow();
  await h.flush();
  eq(requested.slice(), ["release/v1", "release/v1"], "unexpanded idle target still not requested");
  check(targetOf("idle2").detail === null, "unexpanded idle target has no detail");

  const mainTargetNode = () => document.querySelector('[data-key="train:example/app:main"]');
  const setMainOpen = (open) => {
    const details = mainTargetNode().querySelector("details");
    details.open = open;
    details.dispatchEvent(new Event("toggle"));
  };
  setMainOpen(true);
  await h.flush();
  eq(requested.slice(), ["release/v1", "release/v1", "main"], "expanding non-busy target requests detail");
  check(targetOf("main").detail !== null && targetOf("main").detail.head === "head-main", "expanded non-busy detail loaded");
  check(mainTargetNode().querySelector("details").open, "expanded non-busy target stays open");
  eq(requested.includes("idle2"), false, "other idle target not requested");

  const spacer = document.createElement("div");
  spacer.style.height = "1600px";
  document.body.appendChild(spacer);
  window.scrollTo(0, 300);
  const scrollBefore = window.scrollY;
  check(scrollBefore > 0, "page scrolled before detail refresh");
  controller.refreshNow();
  await h.flush();
  eq(requested.slice(), ["release/v1", "release/v1", "main", "release/v1", "main"], "expanded target re-requested on refresh");
  check(Math.abs(window.scrollY - scrollBefore) <= 1, "detail refresh preserves scroll position");
  spacer.remove();

  setMainOpen(false);
  await h.flush();
  controller.refreshNow();
  await h.flush();
  eq(requested.slice(), ["release/v1", "release/v1", "main", "release/v1", "main", "release/v1", "main"], "existing detail re-requested after collapse");
  eq(h.ctx.model.trains[0].targets.find((target) => target.target === "main").detail.head, "head-main", "collapsed detail stays available");

  setMainOpen(true);
  await h.flush();
  const beforeHold = requested.length;
  holdMain = true;
  controller.refreshNow();
  await h.flush();
  check(Boolean(pendingMain), "held main detail request pending");
  eq(requested.slice(beforeHold), ["release/v1", "main"], "held refresh requests busy and open targets");
  const inflightCount = requested.length;
  const sameFirst = h.ctx.ensureTrainDetail("example/app", "main");
  const sameSecond = h.ctx.ensureTrainDetail("example/app", "main");
  check(sameFirst === sameSecond, "in-flight main detail merges callers");
  eq(requested.length, inflightCount, "in-flight main detail not requested twice");
  pendingMain.call.resolve(jsonResponse(200, trainBody("main")));
  await h.flush();
  holdMain = false;
  check(targetOf("main").detail !== null && targetOf("main").detail.head === "head-main", "held main detail resolves");

  const previousHead = targetOf("main").detail.head;
  failMain = true;
  controller.refreshNow();
  await h.flush();
  check(targetOf("main").detail !== null && targetOf("main").detail.head === previousHead, "failed refresh keeps old detail");
  check(targetOf("main").detailError !== "", "failed refresh records detail error");
  check(targetOf("main").detailError.includes("Observe request failed"), "failed refresh error text");
  eq(h.ctx.model.trains[0].stale, true, "failed detail refresh marks stale");
  const mainNode = mainTargetNode();
  check(Boolean(mainNode), "failed refresh keeps main node");
  check(Boolean(mainNode && mainNode.querySelector("details") && mainNode.querySelector("details").open), "failed refresh keeps main open");
  check(Boolean(mainNode && mainNode.querySelector(".train-detail")), "failed refresh keeps detail body");
  check(Boolean(mainNode) && mainNode.textContent.includes(previousHead), "failed refresh keeps old detail in view");
  failMain = false;
  controller.refreshNow();
  await h.flush();
  check(targetOf("main").detailError === "", "successful refresh clears detail error");
  eq(h.ctx.model.trains[0].stale, false, "successful refresh clears stale");
  await h.cleanup();
`)
	})

	t.Run("trains module load failure keeps the shell usable and retries on refresh", func(t *testing.T) {
		failureCtx, attempts := openRedesignTrainsFailureTestPage(t)
		if !homepageEval[bool](t, failureCtx, redesignKernelHarnessPrefix+`
  const nowMod = await import("/redesign/views/now.js");
  const nowViews = (harness) => [{
    key: nowMod.nowView.key,
    label: nowMod.nowView.label,
    badge(model) { return nowMod.nowView.badge(model); },
    blocks(model, ctx) {
      harness.nowCtx = ctx;
      return nowMod.nowView.blocks(model, ctx);
    },
  }, ...harness.views.filter((view) => view.key !== "now")];
  const raw = baseRaw({
    projects: ["example/app"],
    active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
  });
  const h = makeHarness({
    search: "?project=example%2Fapp",
    responder: baseResponder({
      raw,
      fleetBody: fleetBody([fleetTarget("main", 0, 0)]),
      reportBody: reportBody([]),
    }),
  });
  const controller = h.create({ views: nowViews(h) });
  globalThis.__devflowTrainsFailure = { h, controller };
  controller.start();
  return true;
})()`) {
			t.Fatal("failed to start trains failure harness")
		}
		waitFor := func(label, condition string) {
			t.Helper()
			waitCtx, cancel := context.WithTimeout(failureCtx, 10*time.Second)
			defer cancel()
			err := browser.WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
				ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](condition))
				if err != nil {
					return false, err
				}
				return ok, nil
			})
			if err != nil {
				t.Fatalf("waiting for %s: %v", label, err)
			}
		}

		waitFor("trains unavailable fallback", `(() => {
  const state = globalThis.__devflowTrainsFailure;
  if (!state) return false;
  const status = document.getElementById("status");
  const panel = document.getElementById("trains");
  const flight = document.getElementById("flight");
  return Boolean(status && status.dataset.state === "ok" &&
    panel && panel.querySelectorAll(".empty").length === 1 &&
    panel.querySelector(".empty").textContent === "Trains data unavailable." &&
    panel.textContent.includes("Trains data unavailable.") &&
    flight && flight.textContent.includes("Unit 1") &&
    state.h.dashboardCalls().length === 1 &&
    state.h.observeCalls().length === 0);
})()`)
		if got := attempts.Load(); got != 1 {
			t.Errorf("trains.js requests after initial failure = %d, want 1", got)
		}

		evaluateRedesignKernelChecksRaw(t, failureCtx, `
  const state = globalThis.__devflowTrainsFailure;
  const h = state.h;
  check(document.getElementById("status").dataset.state === "ok", "status stays ok on module failure");
  const flight = document.getElementById("flight");
  check(Boolean(flight) && flight.textContent.includes("Unit 1"), "other Now blocks usable on module failure");
  const trains = document.getElementById("trains");
  eq(trains.querySelectorAll(".empty").length, 1, "single unavailable fallback");
  eq(trains.querySelector(".empty").textContent, "Trains data unavailable.",
    "trains module failure shows unavailable fallback");
  check(!trains.textContent.includes("Train status unavailable") &&
    !trains.textContent.includes("Recent landings unavailable") &&
    !trains.textContent.includes("HTTP"), "module failure hides internal markers");
  eq(h.dashboardCalls().length, 1, "initial dashboard count");
  eq(h.observeCalls().length, 0, "module failure makes zero observe calls");
  eq(h.fleetCalls().length, 0, "module failure makes zero fleet calls");
  eq(h.reportCalls().length, 0, "module failure makes zero report calls");
  eq(h.trainCalls().length, 0, "module failure makes zero detail calls");
  state.controller.refreshNow();
`)

		waitFor("trains retry recovery", `(() => {
  const state = globalThis.__devflowTrainsFailure;
  if (!state) return false;
  const panel = document.getElementById("trains");
  const flight = document.getElementById("flight");
  return Boolean(panel && panel.textContent.includes("main") &&
    panel.textContent.includes("Running") &&
    !panel.textContent.includes("Trains data unavailable.") &&
    panel.querySelectorAll("article.train").length === 1 &&
    panel.querySelector(".train-head .muted").textContent === "0 open, 0 failed" &&
    flight && flight.textContent.includes("Unit 1") &&
    state.h.dashboardCalls().length === 2 &&
    state.h.observeCalls().length === 2);
})()`)

		evaluateRedesignKernelChecksRaw(t, failureCtx, `
  const state = globalThis.__devflowTrainsFailure;
  const h = state.h;
  const recovered = document.getElementById("trains");
  check(recovered.textContent.includes("main") && recovered.textContent.includes("Running"),
    "trains data appears after retry");
  eq(recovered.querySelectorAll("article.train").length, 1, "recovered target count");
  eq(recovered.querySelector(".train-head .muted").textContent, "0 open, 0 failed",
    "recovered target queue");
  check(!recovered.textContent.includes("Trains data unavailable."), "unavailable fallback clears after retry");
  check(!recovered.textContent.includes("HTTP") &&
    !recovered.textContent.includes("urn:devflow") &&
    !recovered.textContent.includes("Request failed"), "recovered train panel hides internal text");
  check(document.getElementById("flight").textContent.includes("Unit 1"),
    "other blocks remain usable after retry");
  eq(h.dashboardCalls().length, 2, "retry dashboard call count");
  eq(h.fleetCalls().length, 1, "retry fleet call count");
  eq(h.reportCalls().length, 1, "retry report call count");
  eq(h.observeCalls().length, 2, "retry observe call count");
  eq(h.trainCalls().length, 0, "retry detail call count");
  await h.cleanup();
`)
		if got := attempts.Load(); got != 2 {
			t.Errorf("trains.js requests = %d, want first failure and one refresh retry", got)
		}
	})
	t.Run("fleet failure refreshes collapsed target with existing detail", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let fleetMode = "ok";
  let fleetBusy = true;
  let trainHead = "head-main-v1";
  const requested = [];
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      const name = urlTarget(url);
      requested.push(name);
      return jsonResponse(200, { ...trainBody(name), head: trainHead });
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      if (fleetMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, fleetBody([fleetTarget("main", fleetBusy ? 1 : 0, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const captureViews = (harness) => viewsMod.VIEWS.map((view) => ({
    key: view.key,
    label: view.label,
    badge(model) { return view.badge(model); },
    blocks(model, ctx) {
      harness.ctx = ctx;
      return view.blocks(model, ctx);
    },
  }));
  const controller = h.create({ views: captureViews(h) });
  controller.start();
  await h.flush();
  const targetOf = (name) => h.ctx.model.trains[0].targets.find((target) => target.target === name);
  const details = () => document.querySelector('[data-key="train:example/app:main"] details');
  eq(targetOf("main").detail.head, "head-main-v1", "initial detail loaded");
  eq(details().open, false, "target starts collapsed");

  fleetBusy = false;
  trainHead = "head-main-v2";
  controller.refreshNow();
  await h.flush();
  eq(targetOf("main").detail.head, "head-main-v2", "idle collapsed detail refreshed");
  eq(details().open, false, "target remains collapsed");

  fleetMode = "fail";
  trainHead = "head-main-v3";
  controller.refreshNow();
  await h.flush();
  eq(h.ctx.model.trains[0].fleetError, "Observe request failed (HTTP 500)", "fleet failure recorded");
  eq(requested.slice(), ["main", "main", "main"], "collapsed existing detail requested on fleet failure");
  eq(targetOf("main").detail.head, "head-main-v3", "collapsed existing detail updated during fleet failure");
  eq(details().open, false, "collapsed target stays closed after fleet failure");
  eq(h.ctx.model.trains[0].stale, true, "fleet failure keeps stale");
  await h.cleanup();
`)
	})

	t.Run("fleet failure refreshes expanded target without detail", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  let fleetMode = "ok";
  let fleetBusy = true;
  let trainMode = "fail";
  const requested = [];
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(200, baseRaw({
        projects: ["example/app"],
        active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
      }));
    }
    if (url.startsWith("/api/v1/observe/trains/")) {
      const name = urlTarget(url);
      requested.push(name);
      if (trainMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, trainBody(name));
    }
    if (url.startsWith("/api/v1/observe/trains?")) {
      if (fleetMode === "fail") return jsonResponse(500, {});
      return jsonResponse(200, fleetBody([fleetTarget("main", fleetBusy ? 1 : 0, 0)]));
    }
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const captureViews = (harness) => viewsMod.VIEWS.map((view) => ({
    key: view.key,
    label: view.label,
    badge(model) { return view.badge(model); },
    blocks(model, ctx) {
      harness.ctx = ctx;
      return view.blocks(model, ctx);
    },
  }));
  const controller = h.create({ views: captureViews(h) });
  controller.start();
  await h.flush();
  const targetOf = (name) => h.ctx.model.trains[0].targets.find((target) => target.target === name);
  const details = document.querySelector('[data-key="train:example/app:main"] details');
  details.open = true;
  details.dispatchEvent(new Event("toggle"));
  await h.flush();
  eq(details.open, true, "target expanded without detail");
  check(targetOf("main").detail === null, "target detail still missing");

  fleetBusy = false;
  controller.refreshNow();
  await h.flush();
  eq(targetOf("main").open_segments, 0, "retained fleet target is idle");
  check(targetOf("main").detail === null, "idle expanded target detail failed again");
  const beforeFleetFailure = requested.length;
  fleetMode = "fail";
  trainMode = "ok";
  controller.refreshNow();
  await h.flush();
  eq(h.ctx.model.trains[0].fleetError, "Observe request failed (HTTP 500)", "fleet failure recorded");
  eq(requested.length, beforeFleetFailure + 1, "expanded missing detail requested on fleet failure");
  check(targetOf("main").detail !== null && targetOf("main").detail.head === "head-main",
    "expanded missing detail loaded during fleet failure");
  eq(details.open, true, "expanded target stays open after fleet failure");
  eq(h.ctx.model.trains[0].stale, true, "fleet failure keeps stale");
  await h.cleanup();
`)
	})

	t.Run("view registry lists the four views in order", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const nowMod = await import("/redesign/views/now.js");
  const registered = [["now", "Now"], ["work", "Work"], ["audit", "Audit"], ["stats", "Stats"]];
  check(Array.isArray(viewsMod.VIEWS), "VIEWS is an array");
  const list = Array.from(viewsMod.VIEWS);
  eq(list.map((view) => view.key), registered.map(([key]) => key), "view registry keys");
  eq(list.map((view) => view.label), registered.map(([, label]) => label), "view registry labels");
  check(list[0] === nowMod.nowView, "the Now entry is the one now.js exports");
  eq(Object.keys(nowMod.nowView), ["key", "label", "usesObserve", "badge", "blocks"], "Now entry fields");
  eq(nowMod.nowView.usesObserve, true, "Now declares that it reads observe data");
  eq("placeholder" in nowMod.nowView, false, "Now carries no placeholder marker");
  eq(list[0].badge({ units: [], needs: [] }), null, "badge returns null for now");
  eq(list[0].blocks({}, {}).map((block) => block.key), [
    "banner", "needs", "flow", "flight", "tasks", "queue",
    "sessions", "trains", "anomalies", "activity",
  ], "now blocks");
  for (const view of list) {
    eq(typeof view.badge, "function", "badge is function for " + view.key);
    eq(typeof view.blocks, "function", "blocks is function for " + view.key);
    check(!("placeholder" in view) || view.placeholder === true,
      "placeholder is a marker for " + view.key);
    if (view.placeholder === true) {
      eq(view.badge({ units: [], needs: [] }), null, "placeholder badge is empty for " + view.key);
      eq(view.blocks({}, {}), [], "placeholder renders nothing for " + view.key);
    }
  }
`)
	})
}

// RedesignHeaderInvariants is what headerInvariants() returns.
type RedesignHeaderInvariants struct {
	Height           float64  `json:"height"`
	HeightLimit      float64  `json:"heightLimit"`
	RowHeight        float64  `json:"rowHeight"`
	Rows             int      `json:"rows"`
	Overlaps         []string `json:"overlaps"`
	LabelGaps        []string `json:"labelGaps"`
	MinSizeIssues    []string `json:"minSizeIssues"`
	MixedRows        []string `json:"mixedRows"`
	ToolsOutside     []string `json:"toolsOutside"`
	PaddingIssue     string   `json:"paddingIssue"`
	BrandFont        string   `json:"brandFont"`
	DocumentOverflow bool     `json:"documentOverflow"`
	HeaderOverflow   bool     `json:"headerOverflow"`
}

// Problems lists every header invariant the measurement breaks.
func (h RedesignHeaderInvariants) Problems() []string {
	var out []string
	if h.DocumentOverflow || h.HeaderOverflow {
		out = append(out, fmt.Sprintf("overflow: document %t header %t", h.DocumentOverflow, h.HeaderOverflow))
	}
	if h.Height > h.HeightLimit+0.5 {
		out = append(out, fmt.Sprintf("height %.1f exceeds %d rows of %.1f", h.Height, h.Rows, h.RowHeight))
	}
	for _, group := range []struct {
		name   string
		values []string
	}{
		{"controls overlap in a row", h.Overlaps},
		{"view labels closer than one space", h.LabelGaps},
		{"controls below their minimum size", h.MinSizeIssues},
		{"status and tools wrap apart", h.MixedRows},
		{"status and tools outside their group", h.ToolsOutside},
	} {
		if len(group.values) != 0 {
			out = append(out, fmt.Sprintf("%s: %v", group.name, group.values))
		}
	}
	if h.PaddingIssue != "" {
		out = append(out, "paddings "+h.PaddingIssue)
	}
	if h.BrandFont != "16px" {
		out = append(out, "brand font "+h.BrandFont+", want 16px")
	}
	return out
}

// RedesignHeaderInvariantsJS defines headerInvariants(), which measures the
// rendered header: its rows, controls overlapping inside a row, view labels
// closer than one space of their font, controls smaller than their minimum
// size, the reading status and tools wrapping apart from their group, the
// paddings of each breakpoint and the height the rows allow. It is exported
// for the external integration tests.
const RedesignHeaderInvariantsJS = `
  const headerInvariants = () => {
    const header = document.querySelector("header.topbar");
    const headerStyle = getComputedStyle(header);
    const px = (value) => parseFloat(value) || 0;
    const shown = (element) => {
      const style = getComputedStyle(element);
      const rect = element.getBoundingClientRect();
      return style.display !== "none" && style.visibility !== "hidden" && rect.width > 0 && rect.height > 0;
    };
    const keyOf = (element) => element.getAttribute("data-focus-key") || element.id ||
      String(element.className || element.tagName);
    const leftControls = Array.from(header.querySelectorAll(
      ".brand, #projects a, #projects select, #projects .project-only, #views a"
    )).filter(shown);
    const toolControls = Array.from(header.querySelectorAll(
      "#refresh-toggle, #refresh-now, #language button"
    )).filter(shown);
    const controls = leftControls.concat(toolControls);
    const statusLine = header.querySelector(".status-line");
    const toolItems = toolControls.concat(statusLine && shown(statusLine) ? [statusLine] : []);
    const items = leftControls.map((element) => ({ element, group: "left" }))
      .concat(toolItems.map((element) => ({ element, group: "tools" })))
      .map((item) => ({ ...item, key: keyOf(item.element), rect: item.element.getBoundingClientRect() }))
      .sort((a, b) => a.rect.top - b.rect.top || a.rect.left - b.rect.left);
    // An item starts a new row unless it overlaps the current row vertically.
    const rows = [];
    for (const item of items) {
      const row = rows[rows.length - 1];
      if (row && item.rect.top < row.bottom - 0.75) {
        row.items.push(item);
        row.bottom = Math.max(row.bottom, item.rect.bottom);
      } else {
        rows.push({ bottom: item.rect.bottom, items: [item] });
      }
    }
    const overlaps = [];
    for (const row of rows) {
      const ordered = row.items.slice().sort((a, b) => a.rect.left - b.rect.left);
      for (let i = 1; i < ordered.length; i += 1) {
        if (ordered[i - 1].rect.right > ordered[i].rect.left + 0.75) {
          overlaps.push(ordered[i - 1].key + " -> " + ordered[i].key + " " +
            ordered[i - 1].rect.right + ">" + ordered[i].rect.left);
        }
      }
    }
    const canvas = document.createElement("canvas");
    const context = canvas.getContext("2d");
    const contentRect = (element) => {
      const range = document.createRange();
      range.selectNodeContents(element);
      return range.getBoundingClientRect();
    };
    const labels = Array.from(header.querySelectorAll("#views a")).filter(shown);
    const labelGaps = [];
    for (let i = 1; i < labels.length; i += 1) {
      const previous = contentRect(labels[i - 1]);
      const current = contentRect(labels[i]);
      if (!(previous.top < current.bottom - 0.75 && current.top < previous.bottom - 0.75)) {
        continue;
      }
      const font = getComputedStyle(labels[i]);
      context.font = font.fontWeight + " " + font.fontSize + " " + font.fontFamily;
      const space = context.measureText(" ").width;
      const gap = current.left - previous.right;
      if (gap < space) {
        labelGaps.push(keyOf(labels[i - 1]) + " -> " + keyOf(labels[i]) + " " +
          gap.toFixed(1) + "<" + space.toFixed(1));
      }
    }
    // A control is at least a 24x32 target and its own minimum size, the
    // project select keeps 160px, and no label inside a control is clipped.
    const minSizeIssues = [];
    for (const element of controls.filter((control) => !control.matches(".project-only"))) {
      const style = getComputedStyle(element);
      const rect = element.getBoundingClientRect();
      const minWidth = Math.max(24, px(style.minWidth), element.matches("select") ? 160 : 0);
      const minHeight = Math.max(32, px(style.minHeight));
      if (rect.width < minWidth - 0.5 || rect.height < minHeight - 0.5) {
        minSizeIssues.push(keyOf(element) + " " + rect.width.toFixed(1) + "x" + rect.height.toFixed(1) +
          "<" + minWidth + "x" + minHeight);
      }
      if (!element.matches("select") && element.scrollWidth > element.clientWidth + 1) {
        minSizeIssues.push(keyOf(element) + " clipped " + element.scrollWidth + ">" + element.clientWidth);
      }
    }
    for (const label of Array.from(header.querySelectorAll(".tool-label"))) {
      const style = getComputedStyle(label);
      const rect = label.getBoundingClientRect();
      if (rect.width <= 1 || rect.height <= 1 || (style.clipPath && style.clipPath !== "none") ||
        (style.clip && style.clip !== "auto")) {
        minSizeIssues.push("hidden label " + keyOf(label.closest("button")));
      }
    }
    // The reading status, the refresh buttons and the language switch wrap as
    // one group: a header of several rows has no row that mixes them with the
    // brand, the projects or the views, and they stay inside their group.
    const mixedRows = rows.length < 2 ? [] : rows
      .filter((row) => row.items.some((item) => item.group === "left") &&
        row.items.some((item) => item.group === "tools"))
      .map((row) => row.items.map((item) => item.key).join(" "));
    const toolsRect = header.querySelector(".topbar-tools").getBoundingClientRect();
    const toolsOutside = toolItems.filter((element) => {
      const rect = element.getBoundingClientRect();
      return rect.left < toolsRect.left - 0.75 || rect.right > toolsRect.right + 0.75 ||
        rect.top < toolsRect.top - 0.75 || rect.bottom > toolsRect.bottom + 0.75;
    }).map(keyOf);
    // The paddings are the demo's: 0 24px above 900px and 4px 12px below.
    const padding = [headerStyle.paddingTop, headerStyle.paddingRight, headerStyle.paddingBottom,
      headerStyle.paddingLeft].map(px);
    const wantPadding = window.innerWidth > 900 ? [0, 24, 0, 24] : [4, 12, 4, 12];
    const paddingIssue = padding.every((value, index) => value === wantPadding[index])
      ? "" : padding.join(" ") + " want " + wantPadding.join(" ");
    // One row is as tall as the header's minimum height, or as its frame and
    // the tallest line of a part of the header when that is more; a part that
    // wraps counts one line, its frame and its tallest child.
    const frame = (element) => {
      const style = getComputedStyle(element);
      return px(style.paddingTop) + px(style.paddingBottom) + px(style.borderTopWidth) + px(style.borderBottomWidth);
    };
    const lineHeight = (element) => {
      const children = Array.from(element.children).filter(shown);
      if (children.length === 0) {
        return element.getBoundingClientRect().height;
      }
      return frame(element) + Math.max(...children.map((child) => child.getBoundingClientRect().height));
    };
    const parts = Array.from(header.children).filter(shown);
    const rowHeight = Math.max(px(headerStyle.minHeight),
      frame(header) + Math.max(0, ...parts.map(lineHeight)));
    const brand = header.querySelector(".brand");
    return {
      height: header.getBoundingClientRect().height,
      heightLimit: rows.length * rowHeight,
      rowHeight,
      rows: rows.length,
      overlaps,
      labelGaps,
      minSizeIssues,
      mixedRows,
      toolsOutside,
      paddingIssue,
      brandFont: brand ? getComputedStyle(brand).fontSize : "",
      documentOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
      headerOverflow: header.scrollWidth > header.clientWidth + 1,
    };
  };
`

const redesignKernelHeaderChecksJS = RedesignHeaderInvariantsJS + `
  const visibleHeaderControls = () => Array.from(document.querySelectorAll(
    "#projects a, #projects select, #views a, #refresh-toggle, #refresh-now, #language button, .brand"
  )).filter((element) => {
    const style = getComputedStyle(element);
    const rect = element.getBoundingClientRect();
    return style.display !== "none" && style.visibility !== "hidden" && rect.width > 0 && rect.height > 0;
  });
  const checkHeaderLayout = (prefix) => {
    const layout = headerInvariants();
    check(!layout.documentOverflow,
      prefix + " document overflow " + document.documentElement.scrollWidth + ">" + window.innerWidth);
    check(!layout.headerOverflow, prefix + " header overflow");
    check(layout.overlaps.length === 0, prefix + " controls overlap in a row: " + layout.overlaps.join(", "));
    check(layout.labelGaps.length === 0, prefix + " view labels closer than one space: " + layout.labelGaps.join(", "));
    check(layout.height <= layout.heightLimit + 0.5,
      prefix + " header height " + layout.height + " exceeds " + layout.heightLimit + " for " + layout.rows + " rows");
    check(layout.minSizeIssues.length === 0, prefix + " controls below their minimum size: " + layout.minSizeIssues.join(", "));
    check(layout.mixedRows.length === 0, prefix + " status and tools wrap apart: " + layout.mixedRows.join(" | "));
    check(layout.toolsOutside.length === 0, prefix + " status and tools outside their group: " + layout.toolsOutside.join(", "));
    eq(layout.paddingIssue, "", prefix + " header paddings");
    eq(layout.brandFont, "16px", prefix + " brand font size");
    for (const element of visibleHeaderControls()) {
      const rect = element.getBoundingClientRect();
      const key = element.getAttribute("data-focus-key") || element.className || element.tagName;
      check(rect.left >= 3.5 && rect.right <= window.innerWidth - 3.5
        && rect.top >= -0.5 && rect.bottom <= window.innerHeight - 3.5,
        prefix + " control rect " + key + " " + JSON.stringify([rect.left, rect.top, rect.right, rect.bottom]));
    }
    for (const element of Array.from(document.querySelectorAll(
      "header .brand, #projects .nav-link, #projects .project-only, #projects select, #views .nav-link, .badge, #status, #status-time, .tool, .seg"
    ))) {
      const style = getComputedStyle(element);
      const rect = element.getBoundingClientRect();
      if (style.display === "none" || (rect.width === 0 && rect.height === 0)) {
        continue;
      }
      const size = parseFloat(style.fontSize);
      check(Number.isFinite(size) && size >= 12,
        prefix + " readable font " + (element.id || element.className) + " " + style.fontSize);
    }
  };
  // The room left at the end of the header row that holds the element.
  const headerRowRoom = (element) => {
    const header = document.querySelector("header.topbar");
    const style = getComputedStyle(header);
    const end = header.getBoundingClientRect().right - (parseFloat(style.paddingRight) || 0) -
      (parseFloat(style.borderRightWidth) || 0);
    const rect = element.getBoundingClientRect();
    let edge = rect.right;
    for (const child of Array.from(header.children)) {
      const other = child.getBoundingClientRect();
      if (other.width > 0 && other.top < rect.bottom - 0.75 && rect.top < other.bottom - 0.75) {
        edge = Math.max(edge, other.right);
      }
    }
    return end - edge;
  };
  // The select shows a label in full unless its row has no room left; it
  // then keeps at least 160px and shortens the label with an ellipsis.
  const selectShowsText = (select, textWidth, allowance) =>
    select.clientWidth - allowance >= textWidth ||
    (headerRowRoom(select) < 1 && select.getBoundingClientRect().width >= 159.5);
  const selectTextMetrics = (select) => {
    const style = getComputedStyle(select);
    const canvas = document.createElement("canvas");
    const context = canvas.getContext("2d");
    context.font = style.fontSize + " " + style.fontFamily;
    const labels = Array.from(select.options).map((option) => option.textContent);
    const maxWidth = Math.max(...labels.map((label) => context.measureText(label).width));
    const appearance = style.appearance || style.webkitAppearance || "";
    let allowance = 28;
    if (appearance === "none") {
      const paddingLeft = parseFloat(style.paddingLeft) || 0;
      const paddingRight = parseFloat(style.paddingRight) || 0;
      const borderRight = parseFloat(style.borderRightWidth) || 0;
      const arrow = select.parentElement ? getComputedStyle(select.parentElement, "::after") : null;
      const arrowShown = Boolean(arrow && arrow.content !== "none" && arrow.content !== "normal" &&
        arrow.display !== "none");
      const arrowWidth = arrowShown
        ? (parseFloat(arrow.width) || 0) + (parseFloat(arrow.borderLeftWidth) || 0) +
          (parseFloat(arrow.borderRightWidth) || 0)
        : 0;
      const arrowRight = arrowShown ? parseFloat(arrow.right) || 0 : 0;
      const arrowOverhang = Math.max(0, arrowWidth + arrowRight - (borderRight + paddingRight));
      allowance = paddingLeft + paddingRight + arrowOverhang;
    }
    return { maxWidth, allowance, textWidth: context.measureText(labels[0]).width };
  };
  const emptyHeaderViews = ["now", "work", "audit", "stats"].map((key) => ({
    key,
    label: key === "now" ? "Now" : key === "work" ? "Work" : key === "audit" ? "Audit" : "Stats",
    badge() { return null; },
    blocks() { return []; },
  }));
`

// redesignProjectLinkSlack is the room the project-link tests leave above the
// exact fit: the kernel keeps a safety gap of less than this before it shows
// links, so a width that much above the fit must show them.
const redesignProjectLinkSlack = 16

// redesignNarrowProjectWidth is the widest viewport at which the header always
// uses the project select.
const redesignNarrowProjectWidth = 760

// redesignProjectLinkRoomJS resizes the page held in window.__navState and
// returns the room the header row would have left after the project links,
// measured with hidden link probes inside #projects; a negative room means the
// links cannot fit.
const redesignProjectLinkRoomJS = `(async () => {
  const i18n = await import("/shared/i18n.js");
  const state = window.__navState;
  window.dispatchEvent(new Event("resize"));
  await state.h.flush();
  const header = document.querySelector("header.topbar");
  const nav = document.getElementById("projects");
  const headerStyle = getComputedStyle(header);
  // The tools count the status dot, its gap and the status reserve in place
  // of the status line, since the length of the status does not decide the
  // header's rows.
  const statusReserve = ["--status-reserve", "--status-dot-size", "--status-dot-gap"]
    .reduce((sum, name) => sum + (parseFloat(headerStyle.getPropertyValue(name)) || 0), 0);
  const toolsWidth = (tools) => {
    const style = getComputedStyle(tools);
    const shown = Array.from(tools.children).filter((child) => getComputedStyle(child).display !== "none");
    return shown.reduce((sum, child) => sum + (child.classList.contains("status-line")
      ? statusReserve
      : child.getBoundingClientRect().width), 0) +
      (parseFloat(style.columnGap) || 0) * Math.max(0, shown.length - 1) +
      (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0);
  };
  let used = 0;
  let visible = 0;
  for (const child of Array.from(header.children)) {
    if (getComputedStyle(child).display === "none") continue;
    visible += 1;
    if (child === nav) continue;
    used += child.classList.contains("topbar-tools") ? toolsWidth(child) : child.getBoundingClientRect().width;
  }
  const content = header.clientWidth - (parseFloat(headerStyle.paddingLeft) || 0) -
    (parseFloat(headerStyle.paddingRight) || 0);
  const labels = [{ text: i18n.t("All projects"), current: state.selected === "" }]
    .concat(state.projects.map((project) => ({ text: project, current: state.selected === project })));
  let needed = (parseFloat(getComputedStyle(nav).columnGap) || 0) * (labels.length - 1);
  for (const label of labels) {
    const probe = document.createElement("span");
    probe.className = "nav-link nav-link-probe";
    probe.textContent = label.text;
    if (label.current) probe.setAttribute("aria-current", "page");
    nav.appendChild(probe);
    needed += probe.getBoundingClientRect().width;
    probe.remove();
  }
  const control = nav.querySelector("select.project-select") ? "select" : nav.querySelector("a") ? "links" : "label";
  return { room: content - used - (parseFloat(headerStyle.columnGap) || 0) * (visible - 1) - needed, control };
})()`

type redesignLinkRoom struct {
	Room    float64 `json:"room"`
	Control string  `json:"control"`
}

func redesignMeasureLinkRoom(t *testing.T, ctx context.Context, width int) redesignLinkRoom {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
		t.Fatalf("setting viewport %d: %v", width, err)
	}
	return homepageEval[redesignLinkRoom](t, ctx, redesignProjectLinkRoomJS)
}

// redesignProjectLinkThreshold finds, on the page held in window.__navState,
// the narrowest width at which the project links fit the header row, and
// returns the width one pixel below it, where they cannot fit, and the width
// redesignProjectLinkSlack above it. A breakpoint between the two widths
// changes the room by more than the width does, so the search moves to the
// side that broke and measures again.
func redesignProjectLinkThreshold(t *testing.T, ctx context.Context) (below, above int) {
	t.Helper()
	width := 2400
	for attempt := 0; attempt < 8; attempt++ {
		fit := int(math.Ceil(float64(width) - redesignMeasureLinkRoom(t, ctx, width).Room))
		if fit-1 <= redesignNarrowProjectWidth {
			fit = redesignNarrowProjectWidth + 1
		}
		belowRoom := redesignMeasureLinkRoom(t, ctx, fit-1).Room
		aboveRoom := redesignMeasureLinkRoom(t, ctx, fit+redesignProjectLinkSlack).Room
		switch {
		case belowRoom >= 0 && fit-1 > redesignNarrowProjectWidth:
			width = fit - 1
		case aboveRoom < redesignProjectLinkSlack-0.01:
			width = fit + redesignProjectLinkSlack
		default:
			return fit - 1, fit + redesignProjectLinkSlack
		}
	}
	t.Fatal("no width pair found around the project link threshold")
	return 0, 0
}

// redesignWantProjectControl is the header's project control rule: links when
// at most four projects are registered and the links fit the header row,
// otherwise a select. It returns "" for a room inside the kernel's safety gap.
func redesignWantProjectControl(count, width int, room float64) string {
	switch {
	case count > 4 || width <= redesignNarrowProjectWidth || room < 0:
		return "select"
	case room >= redesignProjectLinkSlack-0.01:
		return "links"
	}
	return ""
}

// TestRedesignKernelProjectNavLayout checks the project control on both sides
// of the measured width at which the project links fit, for two to five long
// project names.
func TestRedesignKernelProjectNavLayout(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	longNames := []string{
		"example/alpha-service",
		"example/beta-service",
		"example/gamma-service",
		"example/delta-service",
		"example/epsilon-service",
	}
	for _, count := range []int{2, 3, 4, 5} {
		projects := longNames[:count]
		evaluateRedesignKernelChecks(t, ctx, fmt.Sprintf(`
  const projects = %s;
  const h = makeHarness();
  h.setResponder(baseResponder({ raw: baseRaw({ projects }) }));
  const controller = h.create();
  controller.start();
  await h.flush();
  window.__navState = { h, controller, projects, selected: "" };
  check(true, "navigation state ready");
`, jsonQuoteSlice(projects)))
		below, above := redesignProjectLinkThreshold(t, ctx)
		// The links side runs first: the select side switches the project.
		widths := []int{above, below}
		if count > 4 {
			widths = []int{above}
		}
		for _, width := range widths {
			room := redesignMeasureLinkRoom(t, ctx, width)
			want := redesignWantProjectControl(count, width, room.Room)
			if want == "" {
				t.Fatalf("count %d width %d room %.1f is inside the safety gap", count, width, room.Room)
			}
			evaluateRedesignKernelChecks(t, ctx, fmt.Sprintf(redesignKernelHeaderChecksJS+`
  const state = window.__navState;
  const projects = state.projects;
  const prefix = "count %d width %d room %.1f";
  const projectsNav = document.getElementById("projects");
  const select = projectsNav.querySelector("select.project-select");
  if (%q === "select") {
    check(Boolean(select), prefix + " shows the select");
    eq(projectsNav.querySelectorAll("a").length, 0, prefix + " select replaces all project links");
    if (select) {
      const allLabel = "All projects (" + projects.length + ")";
      const labels = [allLabel, ...projects];
      eq(Array.from(select.options).map((option) => option.textContent), labels, prefix + " option labels stay complete");
      eq(Array.from(select.options).map((option) => option.value), ["", ...projects], prefix + " option values stay complete");
      eq(Array.from(select.options).map((option) => option.getAttribute("title") || ""), labels,
        prefix + " option titles stay complete");
      eq(select.getAttribute("aria-label"), "Project", prefix + " select aria label");
      eq(select.title, allLabel, prefix + " select title starts at all projects");
      eq(select.scrollWidth <= select.clientWidth + 1, true, prefix + " select has no horizontal overflow");
      const metrics = selectTextMetrics(select);
      check(selectShowsText(select, metrics.maxWidth, metrics.allowance),
        prefix + " select shows full option labels: client " + select.clientWidth + " allowance " + metrics.allowance
          + " text " + metrics.maxWidth);
      checkHeaderLayout(prefix);
      select.value = projects[0];
      select.dispatchEvent(new Event("change", { bubbles: true }));
      await state.h.flush();
      const selected = projectsNav.querySelector("select.project-select");
      check(Boolean(selected), prefix + " select remains after switching project");
      eq(selected && selected.value, projects[0], prefix + " select keeps selected project");
      eq(selected && selected.title, projects[0], prefix + " select title carries full selected project");
    }
  } else {
    eq(select, null, prefix + " shows links");
    const links = Array.from(projectsNav.querySelectorAll("a"));
    eq(links.length, projects.length + 1, prefix + " links list all projects");
    eq(links.map((link) => link.textContent), ["All projects", ...projects], prefix + " link labels stay complete");
    for (const link of links) {
      check(link.scrollWidth <= link.clientWidth + 1,
        prefix + " link label has no overflow: " + link.textContent + " " + link.scrollWidth + ">" + link.clientWidth);
    }
    const projectsRect = projectsNav.getBoundingClientRect();
    const viewsRect = document.getElementById("views").getBoundingClientRect();
    check(projectsRect.right <= viewsRect.left + 0.75, prefix + " links do not overlap views");
    check(projectsNav.scrollWidth <= projectsNav.clientWidth + 1,
      prefix + " links fit inside project nav: " + projectsNav.scrollWidth + ">" + projectsNav.clientWidth);
    eq(headerInvariants().rows, 1, prefix + " links keep the header on one row");
    checkHeaderLayout(prefix);
  }
`, count, width, room.Room, want))
		}
		evaluateRedesignKernelChecks(t, ctx, `
  await window.__navState.h.cleanup();
  delete window.__navState;
  check(true, "navigation state cleaned up");
`)
	}
}

func TestRedesignKernelHeaderSiblingBudget(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("setting viewport: %v", err)
	}
	evaluateRedesignKernelChecks(t, ctx, redesignKernelHeaderChecksJS+`
  const projects = ["example/alpha-service", "example/beta-service"];
  const makeViews = (wide) => ["now", "work", "audit", "stats"].map((key) => ({
    key,
    label: key === "now" ? "Now" : key === "work" ? "Work" : key === "audit" ? "Audit" : "Stats",
    badge() {
      return wide && key === "work" ? { text: "12345678901234567890", label: "Units" } : null;
    },
    blocks() { return []; },
  }));
  const run = async (wide) => {
    const h = makeHarness();
    h.setResponder(baseResponder({ raw: baseRaw({ projects }) }));
    const controller = h.create({ views: makeViews(wide) });
    controller.start();
    await h.flush();
    const projectsNav = document.getElementById("projects");
    const select = projectsNav.querySelector("select.project-select");
    const links = projectsNav.querySelectorAll("a");
    checkHeaderLayout(wide ? "wide badge" : "normal badge");
    const result = { select: Boolean(select), links: links.length };
    await h.cleanup();
    return result;
  };
  const normal = await run(false);
  const widened = await run(true);
  eq(normal.select, false, "two long projects use links with normal siblings");
  eq(normal.links, 3, "normal sibling layout lists all project links");
  eq(widened.select, true, "widening a sibling badge flips the same project list to a select");
  eq(widened.links, 0, "widened sibling layout replaces project links with a select");
`)
}

func TestRedesignKernelNarrowProjectLabels(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	longProjects := []string{
		"example/alpha-service",
		"example/beta-service",
		"example/gamma-service",
		"example/delta-service",
	}
	for _, width := range []int{360, 400, 520, 760} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		body := fmt.Sprintf(redesignKernelHeaderChecksJS+`
  const width = %d;
  const longProjects = %s;
  const zhButton = () => document.querySelector('#language [data-focus-key="language:zh"]');
  const selectTextWidth = (select, text) => {
    const style = getComputedStyle(select);
    const canvas = document.createElement("canvas");
    const context = canvas.getContext("2d");
    context.font = style.fontSize + " " + style.fontFamily;
    return context.measureText(text).width;
  };
  const verifySelect = (nav, projects, label, lang) => {
    const select = nav.querySelector("select.project-select");
    check(Boolean(select), label + " " + lang + " uses select");
    if (!select) return null;
    const allLabel = lang === "zh" ? "全部项目（" + projects.length + " 个）" : "All projects (" + projects.length + ")";
    const aria = lang === "zh" ? "项目" : "Project";
    const labels = [allLabel, ...projects];
    eq(Array.from(select.options).map((option) => option.textContent), labels,
      label + " " + lang + " option labels stay complete");
    eq(Array.from(select.options).map((option) => option.value), ["", ...projects],
      label + " " + lang + " option values stay complete");
    eq(Array.from(select.options).map((option) => option.getAttribute("title") || ""), labels,
      label + " " + lang + " option titles stay complete");
    eq(select.getAttribute("aria-label"), aria, label + " " + lang + " select aria label");
    eq(select.title, allLabel, label + " " + lang + " select default title");
    eq(select.scrollWidth <= select.clientWidth + 1, true, label + " " + lang + " select has no overflow");
    const metrics = selectTextMetrics(select);
    check(selectShowsText(select, metrics.maxWidth, metrics.allowance),
      label + " " + lang + " select shows its longest option: client " + select.clientWidth
        + " allowance " + metrics.allowance + " text " + metrics.maxWidth);
    checkHeaderLayout(label + " " + lang);
    return select;
  };
  const checkSelectCase = async (label, projects) => {
    const h = makeHarness();
    h.setResponder(baseResponder({ raw: baseRaw({ projects }) }));
    const controller = h.create({ views: emptyHeaderViews });
    controller.start();
    await h.flush();
    const nav = document.getElementById("projects");
    let select = verifySelect(nav, projects, label, "en");
    if (select) select.focus();
    zhButton().click();
    await h.flush();
    select = verifySelect(nav, projects, label, "zh");
    if (select) {
      check(document.activeElement === select, label + " zh switch keeps focus on the project select");
      eq(document.activeElement.getAttribute("data-focus-key"), "project-select",
        label + " zh focused select keeps its focus key");
      eq(select.value, "", label + " zh select keeps the all-projects value");
      select.value = projects[0];
      select.dispatchEvent(new Event("change", { bubbles: true }));
      await h.flush();
      const selected = nav.querySelector("select.project-select");
      check(Boolean(selected), label + " zh selected select remains");
      if (selected) {
        eq(selected.value, projects[0], label + " zh select keeps the selected value");
        eq(selected.title, projects[0], label + " zh selected title carries the full project");
        eq(selected.getAttribute("aria-label"), "项目", label + " zh selected aria label");
        eq(Array.from(selected.options).map((option) => option.textContent), ["全部项目（" + projects.length + " 个）", ...projects],
          label + " zh selected options stay complete");
        const selectedOption = Array.from(selected.options).find((option) => option.value === projects[0]);
        eq(selectedOption && selectedOption.textContent, projects[0], label + " zh selected option text");
        eq(selectedOption && selectedOption.getAttribute("title"), projects[0], label + " zh selected option title");
        const metrics = selectTextMetrics(selected);
        const selectedWidth = selectTextWidth(selected, projects[0]);
        const readable = selectShowsText(selected, selectedWidth, metrics.allowance);
        check(readable, label + " zh selected option visible: client " + selected.clientWidth
          + " allowance " + metrics.allowance + " text " + selectedWidth);
        checkHeaderLayout(label + " zh selected");
      }
    }
    await h.cleanup();
  };
  for (const count of [2, 3, 4]) {
    await checkSelectCase("select-" + count, longProjects.slice(0, count));
  }

  const single = makeHarness();
  single.setResponder(baseResponder({ raw: baseRaw({ projects: [longProjects[0]] }) }));
  const singleController = single.create({ views: emptyHeaderViews });
  singleController.start();
  await single.flush();
  const verifySingle = (lang) => {
    const singleNav = document.getElementById("projects");
    const singleLabel = singleNav.querySelector(".project-only");
    check(Boolean(singleLabel), "single project uses project-only at " + width + " " + lang);
    eq(singleNav.querySelector("select"), null, "single project has no select " + lang);
    eq(singleNav.querySelectorAll("a").length, 0, "single project has no links " + lang);
    if (!singleLabel) return;
    eq(singleLabel.textContent, longProjects[0], "single project label text " + lang);
    eq(singleLabel.getAttribute("title"), longProjects[0], "single project full title " + lang);
    eq(getComputedStyle(singleLabel).whiteSpace, "normal", "single project label can wrap " + lang);
    check(singleLabel.scrollWidth <= singleLabel.clientWidth + 1,
      "single project label has no horizontal overflow " + lang + ": "
        + singleLabel.scrollWidth + ">" + singleLabel.clientWidth);
    const labelRect = singleLabel.getBoundingClientRect();
    const headerRect = document.querySelector("header.topbar").getBoundingClientRect();
    check(labelRect.height <= 32, "single project label stays within one control row " + lang + ": " + labelRect.height);
    check(labelRect.left >= headerRect.left - 0.75 && labelRect.right <= headerRect.right + 0.75 &&
      labelRect.top >= headerRect.top - 0.75 && labelRect.bottom <= headerRect.bottom + 0.75,
      "single project label stays inside the header " + lang);
    checkHeaderLayout("single project " + width + " " + lang);
  };
  verifySingle("en");
  const singleWork = document.querySelector('#views [data-focus-key="nav:work"]');
  if (singleWork) singleWork.focus();
  zhButton().click();
  await single.flush();
  verifySingle("zh");
  eq(document.activeElement.getAttribute("data-focus-key"), "nav:work",
    "single project zh switch keeps header focus");
  await single.cleanup();

  const none = makeHarness();
  none.setResponder(baseResponder({ raw: baseRaw({ projects: [] }) }));
  const noneController = none.create({ views: emptyHeaderViews });
  noneController.start();
  await none.flush();
  const verifyNone = (lang) => {
    const noneLabel = document.querySelector("#projects .project-only");
    check(Boolean(noneLabel), "no projects uses project-only at " + width + " " + lang);
    if (!noneLabel) return;
    const want = lang === "zh" ? "没有登记过项目" : "No projects registered";
    eq(noneLabel.textContent, want, "no projects label text " + lang);
    eq(noneLabel.getAttribute("title"), want, "no projects label carries full title " + lang);
    check(noneLabel.scrollWidth <= noneLabel.clientWidth + 1,
      "no projects label has no horizontal overflow " + lang + ": "
        + noneLabel.scrollWidth + ">" + noneLabel.clientWidth);
    checkHeaderLayout("no projects " + width + " " + lang);
  };
  verifyNone("en");
  const noneWork = document.querySelector('#views [data-focus-key="nav:work"]');
  if (noneWork) noneWork.focus();
  zhButton().click();
  await none.flush();
  verifyNone("zh");
  eq(document.activeElement.getAttribute("data-focus-key"), "nav:work",
    "no projects zh switch keeps header focus");
  await none.cleanup();
`, width, jsonQuoteSlice(longProjects))
		evaluateRedesignKernelChecks(t, ctx, body)
	}
}

func TestRedesignKernelHeaderWidthScan(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	longNames := []string{
		"example/alpha-service",
		"example/beta-service",
		"example/gamma-service",
		"example/delta-service",
	}
	for _, width := range []int{521, 540, 560, 600, 650, 700, 760, 761} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		body := fmt.Sprintf(redesignKernelHeaderChecksJS+`
  const width = %d;
  const longNames = %s;
  const checkScan = async (label, projects, search, kind) => {
    const h = makeHarness({ search: search || "" });
    h.setResponder(baseResponder({ raw: baseRaw({ projects }) }));
    const controller = h.create({ views: emptyHeaderViews });
    controller.start();
    await h.flush();
    const prefix = "width " + width + " " + label;
    const header = document.querySelector("header.topbar");
    const headerRect = header.getBoundingClientRect();
    check(document.documentElement.scrollWidth <= window.innerWidth + 1,
      prefix + " document overflow " + document.documentElement.scrollWidth + ">" + window.innerWidth);
    check(header.scrollWidth <= header.clientWidth + 1,
      prefix + " header overflow " + header.scrollWidth + ">" + header.clientWidth);
    for (const element of Array.from(header.querySelectorAll("*"))) {
      const style = getComputedStyle(element);
      const rect = element.getBoundingClientRect();
      if (style.display === "none" || (rect.width === 0 && rect.height === 0)) continue;
      const key = element.id || element.className || element.tagName;
      check(rect.left >= headerRect.left - 0.75 && rect.right <= headerRect.right + 0.75 &&
        rect.top >= headerRect.top - 0.75 && rect.bottom <= headerRect.bottom + 0.75,
        prefix + " visible child inside header " + key + " "
          + JSON.stringify([rect.left, rect.right, rect.top, rect.bottom]));
      check(rect.left >= -0.5 && rect.right <= window.innerWidth + 0.5 &&
        rect.top >= -0.5 && rect.bottom <= window.innerHeight + 0.5,
        prefix + " visible child inside viewport " + key);
    }
    const projectsNav = document.getElementById("projects");
    const select = projectsNav.querySelector("select.project-select");
    const only = projectsNav.querySelector(".project-only");
    if (kind === "select") {
      check(Boolean(select), prefix + " expected select");
      if (select) {
        eq(Array.from(select.options).map((option) => option.textContent),
          ["All projects (" + projects.length + ")", ...projects], prefix + " option labels");
        eq(select.getAttribute("aria-label"), "Project", prefix + " select aria label");
        const selectedParam = search ? (new URLSearchParams(search).get("project") || "") : "";
        eq(select.title, selectedParam || "All projects (" + projects.length + ")", prefix + " select title");
        eq(select.scrollWidth <= select.clientWidth + 1, true, prefix + " select overflow");
        const metrics = selectTextMetrics(select);
        check(selectShowsText(select, metrics.maxWidth, metrics.allowance),
          prefix + " select readable: client " + select.clientWidth + " allowance " + metrics.allowance
            + " text " + metrics.maxWidth);
      }
    } else if (kind === "single") {
      check(Boolean(only), prefix + " expected project-only");
      if (only) {
        eq(only.textContent, longNames[0], prefix + " single project text");
        eq(only.getAttribute("title"), longNames[0], prefix + " single project title");
        check(only.scrollWidth <= only.clientWidth + 1,
          prefix + " project-only overflow " + only.scrollWidth + ">" + only.clientWidth);
      }
    } else {
      check(Boolean(only), prefix + " expected no-projects label");
      if (only) {
        eq(only.textContent, "No projects registered", prefix + " no projects text");
        eq(only.getAttribute("title"), "No projects registered", prefix + " no projects title");
        check(only.scrollWidth <= only.clientWidth + 1,
          prefix + " no projects label overflow " + only.scrollWidth + ">" + only.clientWidth);
      }
    }
    if (only) {
      const rect = only.getBoundingClientRect();
      check(rect.height <= (width <= 760 ? 32 : 44), prefix + " project-only height " + rect.height);
      check(rect.top >= headerRect.top - 0.75 && rect.bottom <= headerRect.bottom + 0.75,
        prefix + " project-only inside header");
    }
    const status = document.getElementById("status");
    const statusRect = status.getBoundingClientRect();
    let statusClip = "";
    let ancestor = status.parentElement;
    const clipping = ["hidden", "auto", "scroll", "clip"];
    while (ancestor && ancestor !== document.documentElement) {
      const style = getComputedStyle(ancestor);
      if (clipping.includes(style.overflowX) || clipping.includes(style.overflowY) ||
        (style.clipPath && style.clipPath !== "none")) {
        statusClip = style.className || ancestor.tagName;
        break;
      }
      ancestor = ancestor.parentElement;
    }
    check(statusRect.width > 0 && statusRect.height > 0 && statusClip === "",
      prefix + " status visible " + statusRect.width + "x" + statusRect.height + " clip " + statusClip);
    check(statusRect.left >= -0.5 && statusRect.right <= window.innerWidth + 0.5 &&
      statusRect.top >= -0.5 && statusRect.bottom <= window.innerHeight + 0.5,
      prefix + " status inside viewport");
    checkHeaderLayout(prefix);
    await h.cleanup();
  };
  await checkScan("none", [], "", "none");
  await checkScan("single-unselected", [longNames[0]], "", "single");
  await checkScan("single-selected", [longNames[0]], "?project=" + encodeURIComponent(longNames[0]), "select");
  for (const count of [2, 3, 4]) {
    await checkScan("select-" + count, longNames.slice(0, count), "", "select");
  }
`, width, jsonQuoteSlice(longNames))
		evaluateRedesignKernelChecks(t, ctx, body)
	}
}

func TestRedesignKernelHeaderResize(t *testing.T) {
	t.Parallel()
	t.Run("height only resize keeps header nodes", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
			t.Fatalf("setting viewport: %v", err)
		}
		evaluateRedesignKernelChecks(t, ctx, `
  const h = makeHarness();
  h.setResponder(baseResponder({ raw: baseRaw({ projects: ["example/app", "example/web"] }) }));
  const controller = h.create();
  controller.start();
  await h.flush();
  const projectLink = document.querySelector('#projects [data-focus-key="project:example/app"]');
  const viewLink = document.querySelector('#views [data-focus-key="nav:work"]');
  const toolLabel = document.querySelector("#refresh-toggle .tool-label");
  check(Boolean(projectLink), "baseline project link");
  check(Boolean(viewLink), "baseline view link");
  check(Boolean(toolLabel), "baseline tool label");
  window.__resizeState = { h, controller, projectLink, viewLink, toolLabel };
`)
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 700)); err != nil {
			t.Fatalf("setting height viewport: %v", err)
		}
		evaluateRedesignKernelChecks(t, ctx, `
  const state = window.__resizeState;
  window.dispatchEvent(new Event("resize"));
  await Promise.resolve();
  check(document.querySelector('#projects [data-focus-key="project:example/app"]') === state.projectLink,
    "height-only resize keeps project link node");
  check(document.querySelector('#views [data-focus-key="nav:work"]') === state.viewLink,
    "height-only resize keeps view link node");
  check(document.querySelector("#refresh-toggle .tool-label") === state.toolLabel,
    "height-only resize keeps tool label node");
  await state.h.cleanup();
  delete window.__resizeState;
`)
	})

	t.Run("focus migrates across the narrow threshold", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
			t.Fatalf("setting viewport: %v", err)
		}
		evaluateRedesignKernelChecks(t, ctx, `
  const h = makeHarness({ search: "?project=p2" });
  h.setResponder(baseResponder({ raw: baseRaw({ projects: ["p1", "p2", "p3", "p4"] }) }));
  const controller = h.create();
  controller.start();
  await h.flush();
  const link = document.querySelector('#projects [data-focus-key="project:p2"]');
  check(Boolean(link), "wide narrow-threshold baseline link exists");
  link.focus();
  eq(document.activeElement, link, "project link focused before resize");
  window.__resizeState = { h, controller, link };
`)
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(500, 900)); err != nil {
			t.Fatalf("setting narrow viewport: %v", err)
		}
		evaluateRedesignKernelChecks(t, ctx, `
  window.dispatchEvent(new Event("resize"));
  await Promise.resolve();
  const select = document.querySelector("#projects select.project-select");
  check(Boolean(select), "narrow threshold switches links to select");
  eq(select.value, "p2", "narrow threshold select keeps selected project");
  eq(document.activeElement, select, "narrow threshold moves focus to select");
  eq(document.activeElement.getAttribute("data-focus-key"), "project-select", "narrow threshold select focus key");
`)
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
			t.Fatalf("restoring wide viewport: %v", err)
		}
		evaluateRedesignKernelChecks(t, ctx, `
  window.dispatchEvent(new Event("resize"));
  await Promise.resolve();
  eq(document.querySelector("#projects select"), null, "wide threshold restores project links");
  const link = document.querySelector('#projects [data-focus-key="project:p2"]');
  check(Boolean(link), "wide threshold restores selected project link");
  eq(document.activeElement, link, "wide threshold moves focus back to selected project link");
  await window.__resizeState.h.cleanup();
  delete window.__resizeState;
`)
	})

	t.Run("focus migrates across the budget threshold", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignKernelChecks(t, ctx, `
  const projects = ["example/alpha-01", "example/beta-01"];
  const h = makeHarness({ search: "?project=example%2Fbeta-01" });
  h.setResponder(baseResponder({ raw: baseRaw({ projects }) }));
  const controller = h.create();
  controller.start();
  await h.flush();
  window.__navState = { h, controller, projects, selected: "example/beta-01" };
  check(true, "budget threshold state ready");
`)
		below, above := redesignProjectLinkThreshold(t, ctx)
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(above), 900)); err != nil {
			t.Fatalf("setting links viewport %d: %v", above, err)
		}
		evaluateRedesignKernelChecks(t, ctx, `
  window.dispatchEvent(new Event("resize"));
  await Promise.resolve();
  const link = document.querySelector('#projects [data-focus-key="project:example/beta-01"]');
  check(Boolean(link), "budget threshold baseline link exists");
  eq(Boolean(document.querySelector("#projects select")), false, "budget threshold starts with links");
  link.focus();
  eq(document.activeElement, link, "budget threshold link focused");
`)
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(below), 900)); err != nil {
			t.Fatalf("setting select viewport %d: %v", below, err)
		}
		evaluateRedesignKernelChecks(t, ctx, `
  window.dispatchEvent(new Event("resize"));
  await Promise.resolve();
  const select = document.querySelector("#projects select.project-select");
  check(Boolean(select), "budget threshold switches links to select");
  eq(select && select.value, "example/beta-01", "budget threshold select keeps selected project");
  eq(document.activeElement, select, "budget threshold moves focus to select");
`)
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(above), 900)); err != nil {
			t.Fatalf("restoring links viewport %d: %v", above, err)
		}
		evaluateRedesignKernelChecks(t, ctx, `
  window.dispatchEvent(new Event("resize"));
  await Promise.resolve();
  eq(document.querySelector("#projects select"), null, "budget threshold restores links");
  const link = document.querySelector('#projects [data-focus-key="project:example/beta-01"]');
  check(Boolean(link), "budget threshold restores selected project link");
  eq(document.activeElement, link, "budget threshold moves focus back to link");
  await window.__navState.h.cleanup();
  delete window.__navState;
`)
	})

	t.Run("narrow select resized across the link threshold keeps a fitting control", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignKernelChecks(t, ctx, redesignKernelHeaderChecksJS+`
  const projects = ["example/auth1", "example/users"];
  const h = makeHarness();
  h.setResponder(baseResponder({ raw: baseRaw({ projects }) }));
  const controller = h.create({ views: emptyHeaderViews });
  controller.start();
  await h.flush();
  window.__navState = { h, controller, projects, selected: "" };
  check(true, "narrow resize state ready");
`)
		below, above := redesignProjectLinkThreshold(t, ctx)
		widths := []int{redesignNarrowProjectWidth}
		if below > redesignNarrowProjectWidth {
			widths = append(widths, below)
		}
		widths = append(widths, above)
		for _, width := range widths {
			room := redesignMeasureLinkRoom(t, ctx, width)
			want := redesignWantProjectControl(2, width, room.Room)
			if want == "" {
				t.Fatalf("width %d room %.1f is inside the safety gap", width, room.Room)
			}
			evaluateRedesignKernelChecks(t, ctx, fmt.Sprintf(redesignKernelHeaderChecksJS+`
  const state = window.__navState;
  const prefix = "width %d room %.1f";
  const want = %q;
  const control = () => {
    const nav = document.getElementById("projects");
    if (nav.querySelector("select.project-select")) return "select";
    if (nav.querySelectorAll("a").length > 0) return "links";
    return "label";
  };
  eq(control(), want, prefix + " project control after resize");
  const projectsNav = document.getElementById("projects");
  check(projectsNav.scrollWidth <= projectsNav.clientWidth + 1,
    prefix + " project control fits its nav: " + projectsNav.scrollWidth + ">" + projectsNav.clientWidth);
  checkHeaderLayout(prefix);
  for (let i = 0; i < 3; i += 1) {
    state.controller.refreshNow();
    await state.h.flush();
    eq(control(), want, prefix + " refresh " + i + " keeps the project control");
    checkHeaderLayout(prefix + " refresh " + i);
  }
`, width, room.Room, want))
		}
		evaluateRedesignKernelChecks(t, ctx, `
  await window.__navState.h.cleanup();
  delete window.__navState;
  check(true, "narrow resize state cleaned up");
`)
	})

	t.Run("repeated renders stay stable across project link budget", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		cases := []struct {
			width      int
			projects   []string
			wantSelect bool
		}{
			{761, []string{"app", "web"}, true},
			{820, []string{"service", "gateway"}, true},
		}
		for _, tc := range cases {
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(tc.width), 900)); err != nil {
				t.Fatalf("setting viewport %d: %v", tc.width, err)
			}
			body := fmt.Sprintf(redesignKernelHeaderChecksJS+`
  const width = %d;
  const h = makeHarness();
  h.setResponder(baseResponder({ raw: baseRaw({ projects: %s }) }));
  const controller = h.create({ views: emptyHeaderViews });
  controller.start();
  await h.flush();
  const control = () => {
    const nav = document.getElementById("projects");
    if (nav.querySelector("select.project-select")) return "select";
    if (nav.querySelectorAll("a").length > 0) return "links";
    return "label";
  };
  const want = %t ? "select" : "links";
  eq(control(), want, "width " + width + " initial project control");
  checkHeaderLayout("width " + width + " initial");
  for (let i = 0; i < 4; i += 1) {
    controller.refreshNow();
    await h.flush();
    eq(control(), want, "width " + width + " refresh " + i + " keeps the same project control");
    checkHeaderLayout("width " + width + " refresh " + i);
  }
  const nav = document.getElementById("projects");
  check(nav.scrollWidth <= nav.clientWidth + 1,
    "width " + width + " project nav has no overflow: " + nav.scrollWidth + ">" + nav.clientWidth);
  await h.cleanup();
`, tc.width, jsonQuoteSlice(tc.projects), tc.wantSelect)
			evaluateRedesignKernelChecks(t, ctx, body)
		}
	})
}

// TestRedesignKernelStatusRows checks that the length of the reading status
// never changes the header's rows: a failed read and the next good one keep the
// rows and the height at every width above 900px. Beside the views the status
// ends in an ellipsis where it does not fit, never wider than about 40
// characters, with its full wording in the tooltip and the live region; on a
// row of its own, as at 900px and below, it shows the whole text and may wrap.
func TestRedesignKernelStatusRows(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	const long = "The page did not load completely; it will reload automatically"
	// cut says whether the failed read's status must end in an ellipsis: "cut",
	// "whole", or "" where the room is too close to the text to say.
	for _, tc := range []struct {
		width int
		cut   string
	}{
		{360, "whole"}, {760, "whole"}, {900, "whole"}, {960, "whole"}, {1100, "cut"}, {1200, ""}, {1440, "whole"},
	} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(tc.width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", tc.width, err)
		}
		evaluateRedesignKernelChecks(t, ctx, redesignKernelHeaderChecksJS+fmt.Sprintf(`
  const width = %d;
  const expectCut = %q;
  const long = %q;
  let failing = false;
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      return failing ? jsonResponse(503, { type: "urn:devflow:stopping" }) : jsonResponse(200, baseRaw());
    }
    return jsonResponse(404, {});
  });
  h.create({ views: emptyHeaderViews }).start();
  await h.flush();
  const header = document.querySelector("header.topbar");
  const status = document.getElementById("status");
  const label = status.querySelector(".status-text");
  const dot = status.querySelector(".dot");
  const tools = header.querySelector(".topbar-tools");
  const views = document.getElementById("views");
  const read = (what) => {
    checkHeaderLayout(width + " " + what);
    const style = getComputedStyle(label);
    const toolsRect = tools.getBoundingClientRect();
    const viewsRect = views.getBoundingClientRect();
    const dotRect = dot.getBoundingClientRect();
    const labelRect = label.getBoundingClientRect();
    const statusRect = status.getBoundingClientRect();
    return {
      rows: headerInvariants().rows,
      height: header.getBoundingClientRect().height,
      beside: toolsRect.top < viewsRect.bottom - 0.75,
      cut: label.scrollWidth > label.clientWidth + 1,
      fits: label.scrollWidth <= label.clientWidth + 1 && label.scrollHeight <= label.clientHeight + 1 &&
        status.scrollWidth <= status.clientWidth + 1,
      ellipsis: style.textOverflow === "ellipsis" && style.whiteSpace === "nowrap",
      dotWhole: dotRect.width >= 7.5 && dotRect.left >= statusRect.left - 0.5 &&
        dotRect.right <= labelRect.left + 0.5,
      text: status.textContent,
      title: status.getAttribute("title"),
      width: labelRect.width,
    };
  };
  const good = read("good read");
  eq(good.text, "Updated", width + " good read status");
  eq(good.title, "Updated", width + " good read tooltip");
  check(good.fits, width + " short status shown whole");

  failing = true;
  await h.advance(5000);
  const failed = read("failed read");
  eq(failed.text, "Cannot reach the service", width + " failed read status in the live region");
  eq(failed.title, "Cannot reach the service", width + " failed read tooltip");
  if (width > 900) {
    eq(failed.rows, good.rows, width + " a failed read keeps the rows");
    check(Math.abs(failed.height - good.height) <= 0.5,
      width + " a failed read keeps the height " + failed.height + " vs " + good.height);
  }
  check(failed.dotWhole, width + " the dot before a failed read stays whole");
  if (failed.beside) {
    check(!failed.cut || failed.ellipsis, width + " a cut status beside the views ends in an ellipsis");
  } else {
    check(failed.fits, width + " a status on a row of its own shows the whole text");
  }
  if (expectCut !== "") {
    eq(failed.cut ? "cut" : "whole", expectCut, width + " failed read status");
  }

  failing = false;
  await h.advance(5000);
  const recovered = read("next good read");
  eq(recovered.text, "Updated", width + " next good read status");
  if (width > 900) {
    eq(recovered.rows, good.rows, width + " the next good read keeps the rows");
    check(Math.abs(recovered.height - good.height) <= 0.5, width + " the next good read keeps the height");
  }

  // The longest status the page shows, the hint of an incomplete page.
  label.textContent = long;
  const hint = read("incomplete hint");
  if (width > 900) {
    eq(hint.rows, good.rows, width + " the longest status keeps the rows");
    check(Math.abs(hint.height - good.height) <= 0.5, width + " the longest status keeps the height");
  }
  check(hint.dotWhole, width + " the dot before the longest status stays whole");
  if (hint.beside) {
    check(hint.cut && hint.ellipsis, width + " the longest status beside the views ends in an ellipsis");
    const canvas = document.createElement("canvas").getContext("2d");
    const style = getComputedStyle(label);
    canvas.font = style.fontWeight + " " + style.fontSize + " " + style.fontFamily;
    check(hint.width <= 40 * canvas.measureText("0").width + 1,
      width + " the status text is at most 40 characters wide: " + hint.width);
  } else {
    check(hint.fits, width + " the longest status on a row of its own is readable in full");
  }
  check(width <= 900 ? !hint.beside : true, width + " the status group has a row of its own at 900px and below");
  await h.cleanup();
`, tc.width, tc.cut, long))
	}
}

// TestRedesignKernelStatusDot checks the dot before the reading status in the
// light and the dark theme: green for a good read, grey while loading, paused
// or without projects, amber for a failed read while earlier content stays,
// red for a failed read with nothing to show or an unknown project; it has no
// text for a screen reader, and beside the views a long status is cut while
// the dot stays whole and counts in the status reserve. The capsule around a
// failed status takes the border, ground and text colour of the dot's tone.
func TestRedesignKernelStatusDot(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"light", "dark"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			ctx := openRedesignKernelTestPage(t)
			emulateColorScheme(t, ctx, scheme)
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
				t.Fatalf("setting viewport: %v", err)
			}
			evaluateRedesignKernelChecks(t, ctx, redesignKernelHeaderChecksJS+fmt.Sprintf(`
  const scheme = %q;
  eq(window.matchMedia("(prefers-color-scheme: dark)").matches, scheme === "dark", scheme + " theme applies");
  const tokenColor = (token) => {
    const probe = document.createElement("i");
    probe.style.backgroundColor = "var(" + token + ")";
    document.body.appendChild(probe);
    const color = getComputedStyle(probe).backgroundColor;
    probe.remove();
    return color;
  };
  const colours = {
    good: tokenColor("--good"), grey: tokenColor("--stage-queued"), amber: tokenColor("--warn"), red: tokenColor("--critical"),
  };
  eq(new Set(Object.values(colours)).size, 4, scheme + " the four dot colours differ " + JSON.stringify(colours));
  const capsules = {};
  for (const tone of ["warn", "critical"]) {
    capsules[tone] = {
      line: tokenColor("--" + tone + "-line"), wash: tokenColor("--" + tone + "-wash"), ink: tokenColor("--" + tone + "-ink"),
    };
  }
  check(capsules.warn.line !== capsules.critical.line && capsules.warn.wash !== capsules.critical.wash &&
    capsules.warn.ink !== capsules.critical.ink, scheme + " the amber and red capsule tokens differ " + JSON.stringify(capsules));
  const state = () => document.getElementById("status").getAttribute("data-state");
  const readCapsule = (label, tone) => {
    const status = document.getElementById("status");
    const text = status.querySelector(":scope > .status-text");
    const style = getComputedStyle(status);
    const want = capsules[tone];
    eq([style.borderTopColor, style.borderRightColor, style.borderBottomColor, style.borderLeftColor],
      [want.line, want.line, want.line, want.line], scheme + " " + label + ": capsule border --" + tone + "-line");
    eq(style.backgroundColor, want.wash, scheme + " " + label + ": capsule ground --" + tone + "-wash");
    eq(style.color, want.ink, scheme + " " + label + ": capsule text colour --" + tone + "-ink");
    if (text) eq(getComputedStyle(text).color, want.ink, scheme + " " + label + ": status text colour --" + tone + "-ink");
  };
  const readDot = (label, want) => {
    const status = document.getElementById("status");
    const dot = status.querySelector(":scope > .dot");
    const text = status.querySelector(":scope > .status-text");
    check(Boolean(dot) && Boolean(text), scheme + " " + label + ": the status holds a dot and its text");
    if (!dot || !text) return null;
    check(status.firstElementChild === dot, scheme + " " + label + ": the dot comes before the text");
    eq(dot.getAttribute("aria-hidden"), "true", scheme + " " + label + ": the dot is hidden from screen readers");
    eq(dot.textContent, "", scheme + " " + label + ": the dot has no text");
    eq(status.textContent, text.textContent, scheme + " " + label + ": the live region holds only the status text");
    eq(getComputedStyle(dot).backgroundColor, colours[want], scheme + " " + label + ": dot colour " + want);
    const dotRect = dot.getBoundingClientRect();
    const textRect = text.getBoundingClientRect();
    const statusRect = status.getBoundingClientRect();
    eq([dotRect.width, dotRect.height], [8, 8], scheme + " " + label + ": dot size");
    const gap = textRect.left - dotRect.right;
    check(Math.abs(gap - 6) <= 0.5, scheme + " " + label + ": 6px between the dot and the text, got " + gap);
    check(dotRect.left >= statusRect.left - 0.5 && dotRect.right <= statusRect.right + 0.5 &&
      dotRect.top >= statusRect.top - 0.5 && dotRect.bottom <= statusRect.bottom + 0.5,
      scheme + " " + label + ": the dot is whole inside the status");
    return { text, dotRect, textRect, gap };
  };

  let failing = false;
  const pending = [];
  const h = makeHarness();
  h.setResponder((call) => {
    if (!call.url.startsWith("/api/v1/dashboard")) return jsonResponse(404, {});
    if (pending.length === 0) {
      pending.push(call);
      return pendingResponse(call);
    }
    return failing ? jsonResponse(503, { type: "urn:devflow:stopping" }) : jsonResponse(200, baseRaw());
  });
  h.create({ views: emptyHeaderViews }).start();
  await h.flush();
  eq(state(), "loading", scheme + " first read pending");
  readDot("loading", "grey");
  pending[0].resolve(jsonResponse(200, baseRaw()));
  await h.flush();
  eq(state(), "ok", scheme + " good read");
  readDot("good read", "good");
  document.getElementById("refresh-toggle").click();
  await h.flush();
  eq(state(), "paused", scheme + " paused");
  readDot("paused", "grey");
  document.getElementById("refresh-toggle").click();
  await h.flush();
  failing = true;
  await h.advance(5000);
  eq(state(), "stale", scheme + " failed read with earlier content");
  readDot("failed read with earlier content", "amber");
  readCapsule("failed read with earlier content", "warn");
  failing = false;
  await h.advance(5000);
  eq(state(), "ok", scheme + " next good read");
  readDot("next good read", "good");
  await h.cleanup();

  const none = makeHarness({
    responder: (call) => call.url.startsWith("/api/v1/dashboard")
      ? jsonResponse(200, baseRaw({ projects: [] }))
      : jsonResponse(404, {}),
  });
  none.create({ views: emptyHeaderViews }).start();
  await none.flush();
  eq(state(), "no-projects", scheme + " no projects");
  readDot("no projects", "grey");
  await none.cleanup();

  const empty = makeHarness({
    responder: (call) => call.url.startsWith("/api/v1/dashboard")
      ? jsonResponse(503, { type: "urn:devflow:stopping" })
      : jsonResponse(404, {}),
  });
  empty.create({ views: emptyHeaderViews }).start();
  await empty.flush();
  eq(state(), "error", scheme + " failed first read");
  eq(document.getElementById("content").children.length, 0, scheme + " a failed first read shows no content");
  readDot("failed first read", "red");
  readCapsule("failed first read", "critical");
  await empty.cleanup();

  const longProject = "example/" + "very-long-unknown-project-name-".repeat(4);
  const unknown = makeHarness({ search: "?project=" + encodeURIComponent(longProject) });
  unknown.setResponder((call) => call.url.startsWith("/api/v1/dashboard")
    ? jsonResponse(404, { type: "urn:devflow:unknown-project", detail: longProject })
    : jsonResponse(404, {}));
  unknown.create({ views: emptyHeaderViews }).start();
  await unknown.flush();
  eq(state(), "unknown-project", scheme + " unknown project");
  const header = document.querySelector("header.topbar");
  eq(header.getAttribute("data-status-row"), "shared", scheme + " the status stands beside the views at 1440px");
  checkHeaderLayout(scheme + " long unknown project");
  const cut = readDot("long status beside the views", "red");
  readCapsule("unknown project", "critical");
  if (cut) {
    const style = getComputedStyle(cut.text);
    check(cut.text.scrollWidth > cut.text.clientWidth + 1 && style.textOverflow === "ellipsis" &&
      style.whiteSpace === "nowrap", scheme + " the long status text ends in an ellipsis");
    eq(document.getElementById("status").getAttribute("title"), "Project " + longProject + " is not registered.",
      scheme + " the tooltip keeps the whole status");
    check(cut.dotRect.right <= cut.textRect.left + 0.5, scheme + " the dot stays outside the cut text");
    const minWidth = parseFloat(getComputedStyle(header.querySelector(".status-line")).minWidth);
    check(Math.abs(minWidth - (120 + cut.dotRect.width + cut.gap)) <= 0.5,
      scheme + " the status reserve counts 120px, the dot and its gap: " + minWidth);
  }
  await unknown.cleanup();
`, scheme))
		})
	}
}

func TestRedesignKernelLongUnknownProjectHeader(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("setting viewport: %v", err)
	}
	evaluateRedesignKernelChecks(t, ctx, `
  const longProject = "example/" + "very-long-unknown-project-name-".repeat(12);
  const h = makeHarness({ search: "?project=" + encodeURIComponent(longProject) });
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) {
      return jsonResponse(404, { type: "urn:devflow:unknown-project", detail: longProject });
    }
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  eq(document.getElementById("status").dataset.state, "unknown-project", "long unknown state");
  const statusText = document.getElementById("status").textContent || "";
  check(statusText.includes(longProject), "long unknown status shows project name");
  const header = document.querySelector("header.topbar");
  check(document.documentElement.scrollWidth <= window.innerWidth + 1,
    "long unknown project does not overflow document: " + document.documentElement.scrollWidth);
  check(header.scrollWidth <= header.clientWidth + 1,
    "long unknown project does not overflow header: " + header.scrollWidth + ">" + header.clientWidth);
  const status = document.getElementById("status");
  const statusRect = status.getBoundingClientRect();
  check(statusRect.right <= window.innerWidth - 4, "long unknown status stays inside viewport");
  await h.cleanup();
`)
}
