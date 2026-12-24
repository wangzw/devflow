package dashboard

import (
	"testing"

	"github.com/chromedp/chromedp"
)

// TestRedesignKernelDashboardCache covers how a dashboard response that
// matches the committed one is handled: the unchanged short-circuit, the
// minute rebuild when only now moves, and project switches that cancel or
// fail before the previous project's identical response comes back.
func TestRedesignKernelDashboardCache(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)

	// Observe answers 404 in these two cases, so its rounds keep the view
	// signature and every build comes from a dashboard response.
	const isolatedDashboard = `
  const realParse = JSON.parse;
  let parses = 0;
  JSON.parse = function countingParse(text, reviver) {
    if (typeof text === "string" && text.includes('"waiting"')) parses += 1;
    return realParse.call(this, text, reviver);
  };
  let raw = baseRaw({
    now: "2026-12-20T12:00:05Z",
    active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
  });
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
    return jsonResponse(404, { type: "urn:devflow:not-found" });
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  const content = document.getElementById("content");
  const mutations = [];
  const observer = new MutationObserver((records) => {
    for (const record of records) mutations.push(record.type);
  });
  observer.observe(content, { subtree: true, childList: true, characterData: true, attributes: true });
  const poll = async (next) => {
    if (next) raw = next;
    await h.advance(5000);
  };
`

	t.Run("identical response skips parsing and rendering", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, isolatedDashboard+`
  eq(parses, 1, "first response parsed");
  const builds = h.counts.builds;
  check(builds >= 1, "first response rendered");
  const dashboardCalls = h.dashboardCalls().length;
  await poll();
  await poll();
  eq(h.dashboardCalls().length, dashboardCalls + 2, "polls sent dashboard requests");
  eq(parses, 1, "identical responses are not parsed again");
  eq(h.counts.builds, builds, "identical responses build nothing");
  eq(mutations.length, 0, "identical response leaves the content untouched");
  eq(document.getElementById("status").dataset.state, "ok", "identical response keeps the status ok");
  eq(document.getElementById("status-time").textContent, "0s ago", "identical response refreshes the content age");
  raw = baseRaw({
    now: "2026-12-20T12:00:05Z",
    active: { tasks: [], units: [mkUnit("example/app", 1, "In progress"), mkUnit("example/app", 2, "In progress")] },
  });
  await poll();
  eq(parses, 2, "changed body is parsed");
  eq(h.lastModel.units.length, 2, "changed body reaches the model");
  eq(h.counts.builds, builds + 1, "changed body rebuilds the view once");
  observer.disconnect();
  JSON.parse = realParse;
  await h.cleanup();
`)
	})

	t.Run("now moving within a minute keeps the view and crossing a minute rebuilds it", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, isolatedDashboard+`
  const at = (time) => baseRaw({
    now: time,
    active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
  });
  eq(h.lastModel.now, Date.parse("2026-12-20T12:00:05Z"), "first model time");
  const builds = h.counts.builds;
  await poll(at("2026-12-20T12:00:35Z"));
  await poll(at("2026-12-20T12:00:59.900Z"));
  eq(h.counts.builds, builds, "now within the same minute builds nothing");
  eq(mutations.length, 0, "now within the same minute leaves the content untouched");
  eq(h.lastModel.now, Date.parse("2026-12-20T12:00:05Z"), "model keeps the first time within the minute");
  eq(document.getElementById("status-time").textContent, "0s ago", "content age refreshes within the minute");

  await poll(at("2026-12-20T12:01:02Z"));
  eq(h.counts.builds, builds + 1, "crossing a minute rebuilds the view once");
  eq(h.lastModel.now, Date.parse("2026-12-20T12:01:02Z"), "model takes the new time after the minute");
  eq(parses, 1, "crossing a minute reuses the parsed body");
  check(document.querySelector('[data-render-key="fixture-summary"]') !== null, "content shown after the minute");

  const rebuilt = h.counts.builds;
  await poll(at("2026-12-20T12:01:40Z"));
  eq(h.counts.builds, rebuilt, "next poll in the new minute builds nothing");
  eq(h.lastModel.now, Date.parse("2026-12-20T12:01:02Z"), "model keeps the time within the new minute");
  observer.disconnect();
  JSON.parse = realParse;
  await h.cleanup();
`)
	})

	t.Run("switching back before the other project answers renders the content again", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, `
  const rawA = baseRaw({
    projects: ["example/app", "example/web"],
    active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
  });
  const rawB = baseRaw({
    projects: ["example/app", "example/web"],
    active: { tasks: [], units: [mkUnit("example/web", 2, "Dispatched")] },
  });
  let bMode = "pending";
  const h = makeHarness({ search: "?project=example%2Fapp" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) {
      if (urlProject(url) === "example/web") {
        if (bMode === "pending") return pendingResponse(call);
        if (bMode === "fail") return jsonResponse(500, {});
        return jsonResponse(200, rawB);
      }
      return jsonResponse(200, rawA);
    }
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create();
  controller.start();
  await h.flush();
  const summary = () => document.querySelector('[data-render-key="fixture-summary"]');
  const status = () => document.getElementById("status").dataset.state;
  const project = (name) => ({
    click() {
      const link = document.querySelector('#projects [data-focus-key="project:' + name + '"]');
      if (link) {
        link.click();
        return;
      }
      const select = document.querySelector("#projects select");
      check(select !== null, "project control for " + name);
      select.value = name;
      select.dispatchEvent(new Event("change", { bubbles: true }));
    },
  });
  check(summary() !== null && summary().textContent.startsWith("now|example/app|"), "project A rendered first");

  project("example/web").click();
  await h.flush();
  eq(summary(), null, "content cleared while project B loads");
  project("example/app").click();
  await h.flush();
  check(summary() !== null && summary().textContent.startsWith("now|example/app|"),
    "identical project A response renders after B was cancelled");
  eq(status(), "ok", "status after returning to A");
  await h.advance(5000);
  check(summary() !== null && summary().textContent.startsWith("now|example/app|"),
    "content stays after the next poll and observe round");

  bMode = "fail";
  project("example/web").click();
  await h.flush();
  eq(status(), "error", "project B request failed");
  eq(summary(), null, "failed project B shows no content");
  project("example/app").click();
  await h.flush();
  check(summary() !== null && summary().textContent.startsWith("now|example/app|"),
    "identical project A response renders after B failed");
  eq(status(), "ok", "status after returning to A from a failed B");

  bMode = "pending";
  project("example/web").click();
  await h.flush();
  h.popstate("?project=example%2Fapp");
  await h.flush();
  check(summary() !== null && summary().textContent.startsWith("now|example/app|"),
    "identical project A response renders after going back from a pending B");
  await h.cleanup();
`)
	})
}

// TestRedesignKernelSingleMarker checks that #content carries data-single,
// and with it the reference column width, from the first commit of every
// dashboard response, before any observe round finishes.
func TestRedesignKernelSingleMarker(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignKernelChecks(t, ctx, `
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    active: { tasks: [], units: [mkUnit("example/app", 1, "In progress")] },
  });
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
    return pendingResponse(call);
  });
  const content = document.getElementById("content");
  const marker = () => content.getAttribute("data-single");
  const refWidth = () => getComputedStyle(content).getPropertyValue("--ref-width").trim();
  eq(marker(), null, "shell starts without a marker");
  h.create().start();
  await h.flush();
  check(h.observeCalls().length > 0 && h.observeCalls().every((call) => !call.aborted),
    "observe round still pending after the first commit");
  check(document.querySelector('[data-render-key="fixture-summary"]') !== null, "first commit rendered");
  eq(marker(), "false", "all projects marked multi-project on the first commit");
  eq(refWidth(), "116px", "multi-project reference width on the first commit");

  h.popstate("?project=example%2Fapp");
  await h.flush();
  check(document.querySelector('[data-render-key="fixture-summary"]').textContent.startsWith("now|example/app|"),
    "single project committed");
  eq(marker(), "true", "single project marked on its first commit");
  eq(refWidth(), "52px", "single-project reference width on its first commit");

  h.popstate("");
  await h.flush();
  check(document.querySelector('[data-render-key="fixture-summary"]').textContent.startsWith("now||"),
    "all projects committed again");
  eq(marker(), "false", "all projects marked again on the first commit");
  eq(refWidth(), "116px", "multi-project reference width again");
  await h.cleanup();
`)
}

// TestRedesignKernelObserveRenders covers when observe answers reach the
// view: answers that belong to one refresh round render together, while a
// train detail the user asks for renders as soon as it arrives.
func TestRedesignKernelObserveRenders(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)

	const pendingObserve = `
  const raw = baseRaw({ projects: ["example/app", "example/web"] });
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
    return pendingResponse(call);
  });
  const isFleet = (project) => (call) => call.url.startsWith("/api/v1/observe/trains?") && urlProject(call.url) === project;
  const isReport = (project) => (call) => call.url.startsWith("/api/v1/observe/report?") && urlProject(call.url) === project;
  const isTrain = (project, target) => (call) => call.url.startsWith("/api/v1/observe/trains/")
    && urlProject(call.url) === project && urlTarget(call.url) === target;
  const answer = async (match, body, label) => {
    const call = h.calls.find((entry) => !entry.answered && typeof entry.resolve === "function" && match(entry));
    check(Boolean(call), "pending request for " + label);
    if (!call) return;
    call.answered = true;
    call.resolve(jsonResponse(200, body));
    await h.flush();
  };
  const targetText = (project, target) => {
    const node = document.querySelector('[data-render-key="target:' + project + ':' + target + '"]');
    return node ? node.textContent : "";
  };
  h.create().start();
  await h.flush();
`

	t.Run("answers of one round render once", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, pendingObserve+`
  const committed = h.counts.blocks;
  check(committed >= 1, "dashboard commit rendered");
  await answer(isFleet("example/app"), fleetBody([fleetTarget("main", 1, 0)]), "app fleet");
  await answer(isReport("example/app"), reportBody([]), "app report");
  await answer(isFleet("example/web"), fleetBody([fleetTarget("deploy", 2, 0)]), "web fleet");
  eq(h.counts.blocks, committed, "stream answers wait for the rest of the round");
  await answer(isReport("example/web"), reportBody([]), "web report");
  eq(h.counts.blocks, committed + 1, "streams of the round render once to show loading details");
  check(targetText("example/app", "main").includes("loading=true"), "app detail shown loading");
  check(targetText("example/web", "deploy").includes("loading=true"), "web detail shown loading");
  await answer(isTrain("example/app", "main"), trainBody("main"), "app detail");
  eq(h.counts.blocks, committed + 1, "first detail answer waits for the round");
  await answer(isTrain("example/web", "deploy"), trainBody("deploy"), "web detail");
  eq(h.counts.blocks, committed + 2, "round ends with one render");
  check(targetText("example/app", "main").includes("detail=head-main"), "app detail rendered");
  check(targetText("example/web", "deploy").includes("detail=head-deploy"), "web detail rendered");

  await h.advance(5000);
  const polled = h.counts.blocks;
  await answer(isFleet("example/app"), fleetBody([fleetTarget("main", 1, 0)]), "app fleet again");
  await answer(isReport("example/app"), reportBody([]), "app report again");
  await answer(isFleet("example/web"), fleetBody([fleetTarget("deploy", 2, 0)]), "web fleet again");
  await answer(isReport("example/web"), reportBody([]), "web report again");
  await answer(isTrain("example/app", "main"), trainBody("main"), "app detail again");
  eq(h.counts.blocks, polled, "a round with settled details renders nothing before it ends");
  await answer(isTrain("example/web", "deploy"), trainBody("deploy"), "web detail again");
  eq(h.counts.blocks, polled + 1, "a round with settled details renders once");
  await h.cleanup();
`)
	})

	t.Run("a detail the user asks for renders when it arrives", func(t *testing.T) {
		evaluateRedesignKernelChecks(t, ctx, pendingObserve+`
  await answer(isFleet("example/app"), fleetBody([fleetTarget("quiet", 0, 0), fleetTarget("main", 1, 0)]), "app fleet");
  await answer(isReport("example/app"), reportBody([]), "app report");
  const waiting = h.counts.blocks;
  check(h.calls.some((call) => !call.answered && isFleet("example/web")(call)), "web streams keep the round open");

  h.ctx.ensureTrainDetail("example/app", "quiet");
  await h.flush();
  eq(h.counts.blocks, waiting + 1, "asking for a detail renders its loading state at once");
  check(targetText("example/app", "quiet").includes("loading=true"), "asked-for detail shown loading");
  await answer(isTrain("example/app", "quiet"), trainBody("quiet"), "asked-for detail");
  eq(h.counts.blocks, waiting + 2, "asked-for detail renders when it arrives");
  check(targetText("example/app", "quiet").includes("detail=head-quiet"), "asked-for detail rendered during the round");

  await answer(isFleet("example/web"), fleetBody([fleetTarget("deploy", 1, 0)]), "web fleet");
  await answer(isReport("example/web"), reportBody([]), "web report");
  const loading = h.counts.blocks;
  check(targetText("example/app", "main").includes("loading=true"), "round detail shown loading");
  h.ctx.ensureTrainDetail("example/app", "main");
  await h.flush();
  eq(h.trainCalls().filter(isTrain("example/app", "main")).length, 1, "asking joins the round's own request");
  await answer(isTrain("example/app", "main"), trainBody("main"), "joined detail");
  eq(h.counts.blocks, loading + 1, "joined detail renders when it arrives");
  check(targetText("example/app", "main").includes("detail=head-main"), "joined detail rendered during the round");
  check(targetText("example/web", "deploy").includes("loading=true"), "other round detail still loading");
  await answer(isTrain("example/web", "deploy"), trainBody("deploy"), "round detail");
  eq(h.counts.blocks, loading + 2, "round end renders the remaining detail");
  check(targetText("example/web", "deploy").includes("detail=head-deploy"), "round detail rendered");
  await h.cleanup();
`)
	})
}

// TestRedesignKernelObserveViews checks that an observe answer renders the
// active view only when that view declares it uses observe data, while the
// view tab badges, which may count observe data, still follow every answer.
func TestRedesignKernelObserveViews(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignKernelChecks(t, ctx, `
  const calls = { now: 0, work: 0 };
  const targetCount = (model) => model.trains.reduce((sum, group) => sum + group.targets.length, 0);
  const views = [
    {
      key: "now",
      label: "Now",
      usesObserve: true,
      badge(model) {
        const count = targetCount(model);
        return count > 0 ? { text: String(count), label: count + " targets", tone: "warn" } : null;
      },
      blocks(model) {
        calls.now += 1;
        const names = model.trains.flatMap((group) => group.targets.map((target) => target.target));
        return [{
          key: "trains",
          signature: patch.stableSignature(names),
          build: () => ui.h("section", { "data-render-key": "now-view" }, "targets:" + names.join(",")),
        }];
      },
    },
    {
      key: "work",
      label: "Work",
      usesObserve: false,
      badge(model) {
        return { text: String(model.units.length), label: model.units.length + " units", tone: "" };
      },
      blocks(model) {
        calls.work += 1;
        return [{
          key: "units",
          signature: patch.stableSignature(model.units.length),
          build: () => ui.h("section", { "data-render-key": "work-view" }, "units:" + model.units.length),
        }];
      },
    },
  ];
  let targets = ["main", "docs"];
  let units = [mkUnit("example/app", 1, "In progress")];
  const h = makeHarness({ search: "?view=work" });
  h.setResponder((call) => {
    const url = call.url;
    if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, baseRaw({ active: { tasks: [], units } }));
    if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody(targets.map((name) => fleetTarget(name, 0, 0))));
    if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create({ views });
  controller.start();
  await h.flush();
  const badge = (key) => {
    const node = document.querySelector('#views [data-view="' + key + '"] .badge');
    return node ? node.textContent : null;
  };
  const shown = (key) => {
    const node = document.querySelector('#content [data-block-key="' + (key === "now" ? "trains" : "units") + '"]');
    return node ? node.textContent : null;
  };
  eq(shown("work"), "units:1", "work view rendered from the dashboard");
  eq(calls.work, 1, "observe answers do not render a view that does not use them");
  eq(calls.now, 0, "inactive view not asked for blocks");
  eq(badge("now"), "2", "Now badge follows the observe answers");
  eq(badge("work"), "1", "work badge from the dashboard");

  targets = ["main", "docs", "web"];
  await h.advance(5000);
  eq(calls.work, 1, "next round still leaves the work view alone");
  eq(badge("now"), "3", "Now badge follows the next round");

  units = [mkUnit("example/app", 1, "In progress"), mkUnit("example/app", 2, "In progress")];
  await h.advance(5000);
  eq(calls.work, 2, "a dashboard change renders the work view once");
  eq(shown("work"), "units:2", "work view shows the new dashboard data");
  eq(badge("work"), "2", "work badge follows the dashboard");

  h.popstate("");
  await h.flush();
  eq(shown("now"), "targets:main,docs,web", "Now renders the latest observe data when it becomes active");
  const nowCalls = calls.now;
  targets = ["main"];
  await h.advance(5000);
  check(calls.now > nowCalls, "observe answers render a view that uses them");
  eq(shown("now"), "targets:main", "Now shows the new observe data");
  eq(badge("now"), "1", "Now badge follows the round on Now");
  await h.cleanup();
`)
}

// TestRedesignKernelLanguageModel counts the models a language switch builds
// with a registered view: none, since the model carries message keys. The
// switch renders the view once from the model already built, with the texts of
// the new language; it sets the document language only after the page state is
// read and updates the header last. With an observe error, the only text a
// model holds, the view gets the error in the new language and every other part
// of the model unchanged. New dashboard data still builds a new model.
func TestRedesignKernelLanguageModel(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignKernelChecks(t, ctx, `
  const seen = { models: [], blocks: 0, builds: 0, badges: 0, last: null, pressedAtBuild: null, langAtBuild: null };
  const note = (model) => {
    if (!seen.models.includes(model)) seen.models.push(model);
  };
  const view = {
    key: "now",
    label: "Now",
    badge(model) {
      seen.badges += 1;
      note(model);
      return { text: String(model.units.length), label: i18n.t("Units"), tone: "" };
    },
    blocks(model, ctx) {
      seen.blocks += 1;
      seen.last = model;
      note(model);
      const titles = model.units.map((unit) => unit.item.title);
      const errors = model.trains.map((group) => group.fleetError).filter(Boolean);
      return [{
        key: "text",
        signature: patch.stableSignature({ locale: ctx.locale, titles, errors }),
        build: () => {
          seen.builds += 1;
          seen.pressedAtBuild = document.querySelector('#language [data-focus-key="language:zh"]').getAttribute("aria-pressed");
          seen.langAtBuild = document.documentElement.lang;
          return ui.h("p", { "data-render-key": "text" },
            i18n.t("Needs you") + ":" + titles.join(",") + (errors.length > 0 ? "|" + errors.join(",") : ""));
        },
      }];
    },
  };
  let units = [mkUnit("example/app", 1, "In progress")];
  let fleetFails = false;
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) return jsonResponse(200, baseRaw({ active: { tasks: [], units } }));
    if (call.url.startsWith("/api/v1/observe/trains?")) {
      return fleetFails ? jsonResponse(500, {}) : jsonResponse(200, fleetBody([fleetTarget("main", 0, 0)]));
    }
    if (call.url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  const controller = h.create({ views: [view] });
  controller.start();
  await h.flush();
  const text = () => document.querySelector('#content [data-block-key="text"]').textContent;
  eq(text(), "Needs you:Unit 1", "English text from the first model");
  const built = seen.models.length;
  check(built >= 1, "the dashboard builds a model");
  const dashboardCalls = h.dashboardCalls().length;

  for (const [locale, expected] of [["zh", "等你处理:Unit 1"], ["en", "Needs you:Unit 1"], ["zh", "等你处理:Unit 1"]]) {
    const before = { blocks: seen.blocks, builds: seen.builds };
    i18n.setLocale(locale);
    await h.flush();
    eq(seen.models.length - built, 0, "switching to " + locale + " builds no model");
    eq(seen.blocks - before.blocks, 1, "switching to " + locale + " renders the view once");
    eq(seen.builds - before.builds, 1, "switching to " + locale + " rebuilds the changed block once");
    eq(text(), expected, "switching to " + locale + " shows the new texts");
    eq(seen.pressedAtBuild, locale === "zh" ? "false" : "true",
      "switching to " + locale + " commits the view before it updates the header");
    eq(seen.langAtBuild, locale === "zh" ? "en" : "zh-CN",
      "switching to " + locale + " builds the view before it sets the document language");
    eq(document.documentElement.lang, locale === "zh" ? "zh-CN" : "en", "switching to " + locale + " sets the document language");
    eq(document.querySelector('#language [data-focus-key="language:zh"]').getAttribute("aria-pressed"),
      locale === "zh" ? "true" : "false", "switching to " + locale + " updates the header");
  }
  eq(h.dashboardCalls().length, dashboardCalls, "language switches request nothing");

  units = [...units, mkUnit("example/app", 2, "In progress")];
  await controller.refreshNow();
  await h.flush();
  check(seen.models.length > built, "new dashboard data after the switches builds a new model");
  eq(text(), "等你处理:Unit 1,Unit 2", "the new model renders in the current language");

  fleetFails = true;
  await controller.refreshNow();
  await h.flush();
  const failed = seen.last;
  eq(failed.trains[0].fleetError, "observe 请求失败（HTTP 500）", "the observe error in Chinese");
  const models = seen.models.length;
  i18n.setLocale("en");
  await h.flush();
  const switched = seen.last;
  eq(seen.models.length - models, 1, "the switch hands the view one relocalized model");
  eq(switched.trains[0].fleetError, "Observe request failed (HTTP 500)", "the observe error in English");
  check(switched.units === failed.units && switched.needs === failed.needs && switched.sessions === failed.sessions &&
    switched.attention === failed.attention && switched.trains[0].targets === failed.trains[0].targets &&
    switched.trains[0].landings === failed.trains[0].landings,
    "the switch keeps every part of the model that carries no text");
  eq(text(), "Needs you:Unit 1,Unit 2|Observe request failed (HTTP 500)", "the error is shown in English");
  await h.cleanup();
`)
}

// TestRedesignKernelPageStateModel checks that a page state change renders the
// view with the model of the last render while the dashboard data, project
// and observe state it was built from are unchanged, also across a language
// switch, and that a change to any of them builds a new model.
func TestRedesignKernelPageStateModel(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignKernelChecks(t, ctx, `
  let raw = baseRaw({ projects: ["example/app"] });
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
    if (call.url.startsWith("/api/v1/observe/trains/")) return pendingResponse(call);
    if (call.url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([fleetTarget("quiet", 0, 0)]));
    if (call.url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, { type: "urn:devflow:not-found" });
  });
  h.create().start();
  await h.flush();
  const first = h.lastModel;
  check(Boolean(first), "the first render builds a model");
  let blocks = h.counts.blocks;
  h.ctx.ui.set("fixture:filter", "user");
  eq(h.counts.blocks, blocks + 1, "a page state change renders the view");
  check(h.lastModel === first, "a page state change renders with the last model");
  eq(document.querySelector('[data-render-key="fixture-filter"]').textContent, "User", "the page state change is shown");

  h.ctx.ensureTrainDetail("example/app", "quiet");
  await h.flush();
  const loading = h.lastModel;
  check(loading !== first, "an observe change builds a new model");
  check(document.querySelector('[data-render-key="target:example/app:quiet"]').textContent.includes("loading=true"),
    "the observe change is shown");
  blocks = h.counts.blocks;
  h.ctx.ui.set("fixture:selected", "b");
  eq(h.counts.blocks, blocks + 1, "a later page state change renders the view");
  check(h.lastModel === loading, "a later page state change reuses the newer model");

  const detail = h.calls.find((call) => typeof call.resolve === "function" && call.url.startsWith("/api/v1/observe/trains/"));
  check(Boolean(detail), "the detail request is pending");
  detail.resolve(jsonResponse(200, trainBody("quiet")));
  await h.flush();
  const answered = h.lastModel;
  check(answered !== loading, "an observe answer builds a new model");

  i18n.setLocale("zh");
  await h.flush();
  const chinese = h.lastModel;
  check(chinese === answered, "a language switch renders with the last model");
  h.ctx.ui.set("fixture:details", true);
  check(h.lastModel === chinese, "a page state change after a language switch reuses its model");
  i18n.setLocale("en");
  await h.flush();

  raw = baseRaw({
    projects: ["example/app"],
    now: "2026-12-20T12:00:09Z",
    active: { tasks: [], units: [mkUnit("example/app", 3, "In progress")] },
  });
  await h.ctx.refreshNow();
  await h.flush();
  for (const call of h.calls) {
    if (typeof call.resolve === "function" && !call.answered && call !== detail) {
      call.answered = true;
      call.resolve(jsonResponse(200, trainBody("quiet")));
    }
  }
  await h.flush();
  const refreshed = h.lastModel;
  check(refreshed !== chinese && refreshed.units.length === 1, "new dashboard data builds a new model");
  h.ctx.ui.set("fixture:filter", "all");
  check(h.lastModel === refreshed, "a page state change after new data reuses its model");
  await h.cleanup();
`)
}

// TestRedesignKernelInterfaceStateModel checks with a registered view that
// expanding, paging, filtering, choosing a window, selecting and switching
// views render from the model already built, also when the view asks for a
// render after storing the change, that new dashboard data builds a new
// model, and that one change of signature renders the view once however many
// disclosures are open.
func TestRedesignKernelInterfaceStateModel(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignKernelChecks(t, ctx, `
  const groups = [0, 1, 2, 3];
  const probe = { calls: 0, builds: 0, models: [], ctx: null };
  const work = { models: [] };
  const probeView = {
    key: "now",
    label: "Now",
    badge() {
      return null;
    },
    blocks(model, ctx) {
      probe.calls += 1;
      probe.models.push(model);
      probe.ctx = ctx;
      const titles = model.units.map((unit) => unit.item.title);
      const state = {
        titles,
        filter: ctx.ui.get("probe:filter", "all"),
        window: ctx.ui.get("probe:window", "7d"),
        select: ctx.ui.get("probe:select", "none"),
        open: groups.map((group) => Boolean(ctx.ui.get("probe:group:" + group, false))),
        shown: Number(ctx.ui.get("pager:probe-list", 0)) || 0,
      };
      return [{
        key: "probe",
        signature: patch.stableSignature(state),
        build: () => {
          probe.builds += 1;
          const node = ui.h("section", { "data-render-key": "probe" });
          const choice = (name, next) => {
            const button = ui.h("button", {
              type: "button",
              "data-focus-key": "probe-" + name,
              "data-render-key": "probe-" + name,
            }, name + "=" + state[name]);
            button.addEventListener("click", () => {
              ctx.ui.set("probe:" + name, next);
              ctx.rerender();
            });
            return button;
          };
          node.appendChild(choice("filter", state.filter === "all" ? "user" : "all"));
          node.appendChild(choice("window", state.window === "7d" ? "30d" : "7d"));
          node.appendChild(choice("select", titles[0]));
          // The wrapper key follows the unit count, so new data brings new
          // disclosure nodes that are built open.
          for (const group of groups) {
            node.appendChild(ui.h("div", { "data-render-key": "probe-group:" + group + ":" + titles.length },
              ui.disclosure(ctx.ui, "probe:group:" + group, "Group " + group,
                () => ui.h("p", { "data-render-key": "probe-body:" + group }, titles.join(",")))));
          }
          node.appendChild(ui.h("div", { "data-render-key": "probe-list" },
            ui.pager(ctx.ui, "probe-list", titles,
              (title) => ui.h("span", { "data-render-key": "probe-item:" + title }, title), 1, 1)));
          return node;
        },
      }];
    },
  };
  const workView = {
    key: "work",
    label: "Work",
    badge() {
      return null;
    },
    blocks(model) {
      work.models.push(model);
      return [{
        key: "work",
        signature: patch.stableSignature(model.units.length),
        build: () => ui.h("section", { "data-render-key": "work" }, "units:" + model.units.length),
      }];
    },
  };
  const text = (selector) => {
    const node = document.querySelector(selector);
    return node ? node.textContent : null;
  };
  const frames = async (condition, label) => {
    for (let frame = 0; frame < 60 && !condition(); frame += 1) {
      await new Promise((resolve) => requestAnimationFrame(() => resolve()));
    }
    check(condition(), label);
    await h.flush();
  };
  const mark = () => ({ calls: probe.calls, builds: probe.builds, models: probe.models.length, work: work.models.length });
  const sameModel = (since, model) => probe.models.slice(since.models).every((entry) => entry === model) &&
    work.models.slice(since.work).every((entry) => entry === model);

  let units = [mkUnit("example/app", 1, "In progress"), mkUnit("example/app", 2, "In progress")];
  let answerObserve = true;
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) return jsonResponse(200, baseRaw({ active: { tasks: [], units } }));
    if (!answerObserve) return pendingResponse(call);
    if (call.url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleetBody([]));
    if (call.url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
    return jsonResponse(404, {});
  });
  h.create({ views: [probeView, workView] }).start();
  await h.flush();
  const first = probe.models[probe.models.length - 1];
  check(Boolean(first) && first.units.length === 2, "the dashboard builds the first model");
  check(first.trains.length === 1 && Boolean(first.trains[0].updatedAt), "the first observe round is in the model");
  answerObserve = false;

  for (const group of groups) {
    const since = mark();
    document.querySelector('details[data-state-key="probe:group:' + group + '"] > summary').click();
    await frames(() => probe.ctx.ui.get("probe:group:" + group, false) === true, "group " + group + " opens");
    eq(probe.calls - since.calls, 1, "expanding group " + group + " renders the view once");
    eq(probe.builds - since.builds, 1, "expanding group " + group + " builds the block once");
    check(sameModel(since, first), "expanding group " + group + " renders from the model already built");
    eq(text('[data-render-key="probe-body:' + group + '"]'), "Unit 1,Unit 2", "group " + group + " shows the model");
  }

  let since = mark();
  document.querySelector('[data-focus-key="pager:probe-list"]').click();
  await h.flush();
  eq(probe.calls - since.calls, 1, "paging renders the view once");
  check(sameModel(since, first), "paging renders from the model already built");
  eq(Array.from(document.querySelectorAll('[data-render-key^="probe-item:"]')).map((node) => node.textContent),
    ["Unit 1", "Unit 2"], "the new page shows the model");

  for (const [name, value] of [["filter", "user"], ["window", "30d"], ["select", "Unit 1"]]) {
    since = mark();
    document.querySelector('[data-focus-key="probe-' + name + '"]').click();
    await h.flush();
    eq(probe.ctx.ui.get("probe:" + name, ""), value, name + " is stored");
    check(probe.calls > since.calls, name + " renders the view");
    eq(probe.builds - since.builds, 1, name + " builds the block once");
    check(sameModel(since, first), name + " renders from the model already built");
    eq(text('[data-render-key="probe-' + name + '"]'), name + "=" + value, name + " is shown");
  }

  since = mark();
  document.querySelector('#views [data-focus-key="nav:work"]').click();
  await h.flush();
  eq(text('#content [data-block-key="work"]'), "units:2", "the tab switch shows the other view");
  document.querySelector('#views [data-focus-key="nav:now"]').click();
  await h.flush();
  eq(probe.calls - since.calls, 1, "a tab switch back renders the view once");
  check(sameModel(since, first), "a tab switch round trip renders from the model already built");
  since = mark();
  h.popstate("?view=work");
  await h.flush();
  eq(text('#content [data-block-key="work"]'), "units:2", "history shows the other view");
  h.popstate("");
  await h.flush();
  eq(probe.calls - since.calls, 1, "history back renders the view once");
  check(sameModel(since, first), "a history round trip renders from the model already built");

  let toggles = 0;
  const countToggle = () => {
    toggles += 1;
  };
  document.addEventListener("toggle", countToggle, true);
  const openBefore = new Set(document.querySelectorAll("#content details[open]"));
  eq(openBefore.size, 4, "four disclosures are open");
  units = [...units, mkUnit("example/app", 3, "In progress")];
  since = mark();
  await probe.ctx.refreshNow();
  await h.flush();
  const rebuilt = probe.models[probe.models.length - 1];
  check(rebuilt !== first && rebuilt.units.length === 3, "new dashboard data builds a new model");
  const reopened = Array.from(document.querySelectorAll("#content details[open]"));
  eq(reopened.length, 4, "the disclosures stay open");
  const fresh = reopened.filter((node) => !openBefore.has(node)).length;
  eq(fresh, 4, "the disclosures are new nodes built open");
  await frames(() => toggles >= fresh, "the new disclosures fire their toggle");
  eq(probe.calls - since.calls, 1, "one change of signature renders the view once with four disclosures open");
  eq(probe.builds - since.builds, 1, "one change of signature builds the block once with four disclosures open");
  for (const group of groups) {
    eq(text('[data-render-key="probe-body:' + group + '"]'), "Unit 1,Unit 2,Unit 3", "group " + group + " shows the new model");
  }
  document.removeEventListener("toggle", countToggle, true);

  since = mark();
  document.querySelector('[data-focus-key="probe-filter"]').click();
  await h.flush();
  check(probe.calls > since.calls, "a filter change after new data renders the view");
  check(sameModel(since, rebuilt), "a filter change after new data renders from the new model");
  await h.cleanup();
`)
}

// TestRedesignKernelHeaderOffset checks that the scroll padding which keeps
// anchors below the sticky header follows the header's height when the
// header grows or shrinks at the same width: at 360px a long reading status
// wraps on its own row and later gives way to a short one.
func TestRedesignKernelHeaderOffset(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("setting viewport: %v", err)
	}
	evaluateRedesignKernelChecks(t, ctx, redesignKernelHeaderChecksJS+`
  const frames = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const header = () => document.querySelector("header.topbar");
  const state = () => document.getElementById("status").dataset.state;
  const offset = () => parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop);
  const expected = () => Math.ceil(header().getBoundingClientRect().height) + 8;
  const project = "example/" + "very-long-project-name-".repeat(4);
  let unknown = false;
  const h = makeHarness({ search: "?project=" + encodeURIComponent(project) });
  h.setResponder((call) => {
    if (!call.url.startsWith("/api/v1/dashboard")) return jsonResponse(404, {});
    return unknown
      ? jsonResponse(404, { type: "urn:devflow:unknown-project" })
      : jsonResponse(200, baseRaw({ projects: [project] }));
  });
  const controller = h.create({ views: emptyHeaderViews });
  controller.start();
  await h.flush();
  await frames();
  eq(state(), "ok", "first read");
  eq(header().getAttribute("data-status-row"), "own", "the status has a row of its own at 360px");
  const short = header().getBoundingClientRect().height;
  eq(offset(), expected(), "the offset follows the header with a short status");

  unknown = true;
  await controller.refreshNow();
  await h.flush();
  await frames();
  eq(state(), "unknown-project", "the project is no longer registered");
  const tall = header().getBoundingClientRect().height;
  check(tall > short + 1, "the long status wraps and the header grows: " + short + " -> " + tall);
  eq(offset(), expected(), "the offset follows the header after the status wraps");

  unknown = false;
  await controller.refreshNow();
  await h.flush();
  await frames();
  eq(state(), "ok", "the project is registered again");
  check(Math.abs(header().getBoundingClientRect().height - short) <= 0.5, "the header shrinks back");
  eq(offset(), expected(), "the offset follows the header after the status unwraps");
  await h.cleanup();
`)
}

// TestRedesignKernelScrollPosition checks that a scrolled container of a view
// keeps its position when its block is rebuilt for new data, for a language
// switch and for a change of interface state, and that a container that was
// not scrolled stays at the start.
func TestRedesignKernelScrollPosition(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignKernelChecks(t, ctx, `
  let units = [mkUnit("example/app", 1, "In progress")];
  let rerender = null;
  let uiStore = null;
  const box = (key) => ui.h("div", {
    "data-scroll-key": key,
    "data-render-key": key,
    style: "width:120px;height:60px;overflow:auto",
  }, ui.h("div", { style: "width:600px;height:400px" }, key));
  const view = {
    key: "now",
    label: "Now",
    badge() {
      return null;
    },
    blocks(model, ctx) {
      rerender = ctx.rerender;
      uiStore = ctx.ui;
      const titles = model.units.map((unit) => unit.item.title);
      const wide = Boolean(ctx.ui.get("scroll:wide", false));
      return [{
        key: "scroll",
        signature: patch.stableSignature({ locale: ctx.locale, titles, wide }),
        build: () => ui.h("section", { "data-render-key": "scroll" },
          ui.h("p", null, i18n.t("Needs you") + ":" + titles.join(",") + (wide ? ":wide" : "")),
          ui.h("div", { "data-render-key": ["scroll:wrap", titles.length, ctx.locale, wide].join(":") },
            box("scroll:moved"),
            box("scroll:still"))),
      }];
    },
  };
  const h = makeHarness();
  h.setResponder((call) => {
    if (call.url.startsWith("/api/v1/dashboard")) return jsonResponse(200, baseRaw({ active: { tasks: [], units } }));
    return jsonResponse(404, {});
  });
  const controller = h.create({ views: [view] });
  controller.start();
  await h.flush();
  const moved = () => document.querySelector('[data-scroll-key="scroll:moved"]');
  const still = () => document.querySelector('[data-scroll-key="scroll:still"]');
  moved().scrollLeft = 45;
  moved().scrollTop = 30;
  eq([moved().scrollLeft, moved().scrollTop], [45, 30], "the container scrolls");
  const kept = (label, before) => {
    check(moved() !== before, label + " rebuilds the block");
    eq([moved().scrollLeft, moved().scrollTop], [45, 30], label + " keeps the scrolled position");
    eq([still().scrollLeft, still().scrollTop], [0, 0], label + " leaves the other container at the start");
  };

  let before = moved();
  units = [...units, mkUnit("example/app", 2, "In progress")];
  await controller.refreshNow();
  await h.flush();
  kept("new data", before);

  before = moved();
  i18n.setLocale("zh");
  await h.flush();
  kept("a language switch", before);
  before = moved();
  i18n.setLocale("en");
  await h.flush();
  kept("switching back", before);

  before = moved();
  uiStore.set("scroll:wide", true);
  rerender();
  await h.flush();
  kept("a change of interface state", before);
  await h.cleanup();
`)
}
