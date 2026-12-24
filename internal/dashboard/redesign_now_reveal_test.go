package dashboard

import (
	"strconv"
	"testing"

	"github.com/chromedp/chromedp"
)

// TestRedesignNowRevealedRows checks that rows revealed by a pager, a task
// row or the Later group show the current data, also while refresh is
// paused, when that data changed after their block was last built.
func TestRedesignNowRevealedRows(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const data = { taskSession: "eng-a", hiddenSession: "eng-c", laterWaits: [] };
  const dep = (id) => ({
    kind: "dependency",
    text: "waiting for " + id,
    item: { project: "example/app", id, kind: "unit", title: "Unit " + id, issue: "example/app#" + id, status: "Dispatched" },
  });
  const makeRaw = () => {
    const taskUnit = mkUnit("example/app", 101, "In progress", { session: data.taskSession, status_at: at(10) });
    const units = [];
    for (let id = 1; id <= 16; id += 1) {
      units.push(mkUnit("example/app", id, "In progress", {
        status_at: at(1000 - id * 10),
        session: id === 16 ? data.hiddenSession : "eng",
      }));
    }
    units.push(mkUnit("example/app", 400, "Dispatched", { status_at: at(600) }));
    units.push(mkUnit("example/app", 401, "Dispatched", { status_at: at(600), blocked: [dep(400)] }));
    units.push(mkUnit("example/app", 402, "Dispatched", {
      status_at: at(600),
      blocked: [dep(401)],
      waits: data.laterWaits,
    }));
    return baseRaw({
      projects: ["example/app"],
      active: {
        tasks: [{
          project: "example/app",
          item: { id: 90, kind: "task", title: "Task 90", issue: "example/app#90", status: "In progress" },
          owner: "architect", waits: [], units: [taskUnit], all_units: [taskUnit], total_units: 1, landed_units: 0,
        }],
        units,
      },
    });
  };
  const h = makeHarness({ responder: baseResponder({ dashboard: () => jsonResponse(200, makeRaw()) }) });
  const controller = h.create({ views: nowViews(h) });
  controller.start();
  await h.flush();
  eq(document.querySelectorAll("#flight .urow").length, 15, "flight shows its first page");
  eq(document.querySelector('#flight .urow[data-unit="example/app:16"]'), null, "unit 16 starts hidden");
  eq(document.querySelector('#flight .urow[data-unit="example/app:101"]'), null, "task unit starts hidden in flight");
  check(document.querySelector('#queue details.disclosure') !== null && !document.querySelector('#queue details.disclosure').open,
    "Later group starts closed");

  data.taskSession = "eng-b";
  data.hiddenSession = "eng-d";
  data.laterWaits = [{
    kind: "answer", waited_session: "architect", waited_item: null,
    reason: "which base", started_at: at(120), work_item: null,
  }];
  await controller.refreshNow();
  await h.flush();
  document.getElementById("refresh-toggle").click();
  await h.flush();
  eq(document.getElementById("status").dataset.state, "paused", "refresh paused");
  const callsWhilePaused = h.dashboardCalls().length;

  document.querySelector('#tasks .task[data-render-key="task:example/app:90"] .row-toggle').click();
  await h.flush();
  const taskRow = document.querySelector('#tasks .task-body .urow[data-unit="example/app:101"]');
  eq(taskRow ? taskRow.querySelector(".urow-session").textContent : null, "eng-b",
    "expanded task shows the current session");

  document.querySelector("#flight .pager-more").click();
  await h.flush();
  const row16 = document.querySelector('#flight .urow[data-unit="example/app:16"]');
  eq(row16 ? row16.querySelector(".urow-session").textContent : null, "eng-d",
    "row revealed by Show more shows the current session");

  const later = document.querySelector("#queue details.disclosure");
  later.open = true;
  later.dispatchEvent(new Event("toggle"));
  await h.flush();
  const laterRow = document.querySelector('#queue .urow[data-unit="example/app:402"]');
  check(laterRow !== null && laterRow.querySelector(".urow-title").textContent.includes("1 waiting"),
    "opened Later group shows the current wait");
  eq(h.dashboardCalls().length, callsWhilePaused, "revealing rows sends no dashboard request");
  await h.cleanup();
`)
}

// TestRedesignNowPagerKeyboardFocus checks that activating a Now pager's Show
// more from the keyboard moves focus to the first row it reveals, in view.
func TestRedesignNowPagerKeyboardFocus(t *testing.T) {
	ctx := openRedesignKernelTestPage(t,
		installPersistentConsoleErrorCapture(),
		redesignAddInitScript(redesignCSPCaptureSource),
	)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("emulate viewport: %v", err)
	}
	evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const units = [];
  for (let id = 1; id <= 20; id += 1) {
    units.push(mkUnit("example/app", id, "In progress", { status_at: at(2000 - id * 10) }));
  }
  const tasks = [];
  for (let id = 101; id <= 108; id += 1) {
    tasks.push({
      project: "example/app",
      item: { id, kind: "task", title: "Task " + id, issue: "example/app#" + id, status: "In progress" },
      owner: null, waits: [], units: [], all_units: [], total_units: 0, landed_units: 0,
    });
  }
  const sessions = [];
  for (let index = 1; index <= 8; index += 1) {
    sessions.push(mkSession("engineer-" + index, { last_recorded: at(60 * index) }));
  }
  const segments = [];
  for (let id = 1; id <= 8; id += 1) {
    segments.push({
      id, position: id, kind: "fix", state: "accepted", phase: "queued", tag: "t" + id,
      requested_by: "eng", accepted_at: at(60), age_seconds: 60,
      blocker: { reason: "", detail: null }, failure: null,
    });
  }
  const h = makeHarness({
    responder: baseResponder({
      raw: baseRaw({ projects: ["example/app"], sessions, active: { tasks, units } }),
      fleetBody: fleetBody([fleetTarget("main", 8, 0)]),
      train: () => jsonResponse(200, trainBody("main", segments)),
    }),
  });
  const controller = h.create({ views: nowViews(h) });
  controller.start();
  await h.flush();
  await h.flush();
  check(document.querySelector("#flight .pager-more") !== null, "flight pager present");
  check(document.querySelector("#tasks .pager-more") !== null, "tasks pager present");
  check(document.querySelector("#sessions .pager-more") !== null, "sessions pager present");
  check(document.querySelector("#trains ol.train-queue .pager-more") !== null, "queue pager present");
  globalThis.__pagerFocus = { h, controller };
`)
	focus := func(selector string) {
		t.Helper()
		ok := homepageEval[bool](t, ctx, `(() => {
  const el = document.querySelector(`+jsLiteral(selector)+`);
  if (!el) return false;
  el.scrollIntoView({ block: "end" });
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
		homepageEval[bool](t, ctx, `(async () => {
  await globalThis.__pagerFocus.h.flush();
  return true;
})()`)
	}
	expectFocus := func(rowsSelector string, index int, inner, message string) {
		t.Helper()
		got := homepageEval[string](t, ctx, `(() => {
  const rows = document.querySelectorAll(`+jsLiteral(rowsSelector)+`);
  const row = rows[`+strconv.Itoa(index)+`];
  if (!row) return "row missing, " + rows.length + " rows";
  const wanted = `+jsLiteral(inner)+` === "" ? row : row.querySelector(`+jsLiteral(inner)+`);
  const active = document.activeElement;
  if (active !== wanted) {
    return "focus on " + (active ? active.tagName + "." + active.className + "[" + (active.getAttribute("data-focus-key") || "") + "]" : "nothing");
  }
  const rect = active.getBoundingClientRect();
  if (rect.top < 0 || rect.bottom > window.innerHeight) {
    return "focused row outside the viewport: " + rect.top + ".." + rect.bottom;
  }
  return "";
})()`)
		if got != "" {
			t.Errorf("%s: %s", message, got)
		}
	}

	focus("#flight .pager-more")
	press("\r")
	expectFocus("#flight .urow", 15, ".row-toggle", "Enter on In flight Show more focuses the toggle of row 16")

	focus("#tasks .pager-more")
	press(" ")
	expectFocus("#tasks article.task", 6, ".row-toggle", "Space on Tasks Show more focuses the toggle of task 7")

	focus("#sessions .pager-more")
	press("\r")
	expectFocus("#sessions article.session", 6, "summary", "Enter on Sessions Show more focuses the summary of session 7")

	focus("#trains ol.train-queue .pager-more")
	press("\r")
	expectFocus("#trains ol.train-queue li.segment", 3, "", "Enter on the queue Show more focuses segment 4")

	revealed := homepageEval[bool](t, ctx, `(async () => {
  const h = globalThis.__pagerFocus.h;
  h.nowCtx.ui.set("pager:flight", 0);
  await h.flush();
  const control = document.querySelector("#flight .pager-more");
  if (!control) return false;
  control.focus();
  control.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
  await h.flush();
  return document.querySelectorAll("#flight .urow").length === 20;
})()`)
	if !revealed {
		t.Error("a pointer click on Show more did not reveal the rows")
	}
	homepageEval[bool](t, ctx, `(async () => {
  await globalThis.__pagerFocus.h.cleanup();
  return true;
})()`)
	assertRedesignClean(t, ctx)
}
