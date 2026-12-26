package dashboard

import "testing"

type redesignTruncateResult struct {
	Truncated string `json:"truncated"`
	Short     string `json:"short"`
	LimitOne  string `json:"limitOne"`
	LimitZero string `json:"limitZero"`
	NonString string `json:"nonString"`
	RawNow    string `json:"rawNow"`
}

// TestRedesignNowLimits verifies the Now pagination bounds, caps and unit
// detail truncation against a large fixture with a controlled controller.
func TestRedesignNowLimits(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const projects = [
    "example/p0", "example/p1", "example/p2",
    "example/p3", "example/p4", "example/p5",
  ];
  const active = [];
  for (let id = 1; id <= 40; id += 1) {
    active.push(mkUnit("example/p0", id, "In progress", {
      status_at: "2026-12-20T11:55:00Z",
      usual_seconds: 60,
      usual_count: 6,
    }));
  }
  const dependency = (id, projectName) => ({
    kind: "dependency",
    item: {
      id,
      project: projectName || "example/p0",
      kind: "unit",
      title: "Dependency " + id,
      issue: (projectName || "example/p0") + "#" + id,
      status: "In progress",
    },
    text: "waiting for " + id,
  });
  for (let id = 3001; id <= 3010; id += 1) {
    active.push(mkUnit("example/p0", id, "Dispatched", { status_at: "2026-12-20T11:50:00Z" }));
  }
  for (let id = 1001; id <= 1010; id += 1) {
    active.push(mkUnit("example/p0", id, "Dispatched", {
      status_at: "2026-12-20T11:50:00Z",
      blocked: [dependency(1)],
    }));
  }
  for (let id = 2001; id <= 2025; id += 1) {
    active.push(mkUnit("example/p0", id, "Dispatched", {
      status_at: "2026-12-20T11:50:00Z",
      blocked: [dependency(1001)],
    }));
  }
  const tasks = [];
  for (let index = 1; index <= 16; index += 1) {
    const id = 500 + index;
    tasks.push({
      project: "example/p0",
      owner: "owner" + index,
      item: { id, kind: "task", title: "Task " + index, issue: "example/p0#" + id, status: "In progress" },
      total_units: 0,
      landed_units: 0,
      units: [],
      all_units: [],
      waits: [],
    });
  }
  const waiting = [];
  for (let id = 1; id <= 23; id += 1) {
    waiting.push(mkWaiting("example/p0", id, "2026-12-20T10:" + String(id).padStart(2, "0") + ":00Z"));
  }
  const sessions = [];
  for (let index = 1; index <= 14; index += 1) {
    sessions.push(mkSession("session-" + String(index).padStart(2, "0"), {
      last_recorded: "2026-12-20T11:50:00Z",
      last_received: "2026-12-20T11:51:00Z",
    }));
  }
  for (let index = 1; index <= 3; index += 1) {
    sessions.push(mkSession("offline-" + String(index).padStart(2, "0"), {
      offline_since: "2026-12-20T11:00:00Z",
      last_call_at: "2026-12-20T10:55:00Z",
    }));
  }
  const anomalies = [];
  for (let index = 1; index <= 8; index += 1) {
    anomalies.push({
      project: "example/p0",
      id: "a" + index,
      kind: "overdue",
      since: "2026-12-20T11:30:00Z",
      recipients: ["recipient-" + index],
    });
  }
  const finished = [];
  for (let index = 1; index <= 14; index += 1) {
    const id = 4000 + index;
    finished.push({
      project: "example/p0",
      item: {
        id,
        kind: "unit",
        title: "Finished " + index,
        issue: "example/p0#" + id,
        status: "Landed",
      },
      ended_at: "2026-12-20T11:" + String(40 - index).padStart(2, "0") + ":00Z",
      session: "engineer",
    });
  }
  const raw = baseRaw({
    projects,
    waiting,
    sessions,
    anomalies,
    finished,
    active: { tasks, units: active },
  });
  const segments = [];
  for (let index = 1; index <= 20; index += 1) {
    segments.push({
      id: index,
      tag: "v" + index,
      position: index,
      state: index <= 2 ? "failed" : "accepted",
      phase: index <= 2 ? "failed" : "queued",
      requested_by: "engineer",
      requested_at: "2026-12-20T11:00:00Z",
      failure: index <= 2 ? "failed-" + index : null,
    });
  }
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
      if (url.startsWith("/api/v1/observe/trains/")) {
        const name = urlTarget(url);
        return jsonResponse(200, name === "busy" ? trainBody("busy", segments) : trainBody(name));
      }
      if (url.startsWith("/api/v1/observe/trains?")) {
        const project = urlProject(url);
        return jsonResponse(200, fleetBody(
          project === "example/p0"
            ? [fleetTarget("busy", 18, 2)]
            : [fleetTarget("main", 0, 0)],
        ));
      }
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const needsPanel = document.getElementById("needs");
  eq(needsPanel.querySelectorAll("article.need").length, 3, "needs full rows");
  eq(needsPanel.querySelectorAll("details.disclosure").length, 10, "needs initial folded rows");
  needsPanel.querySelector(".pager-more").click();
  eq(needsPanel.querySelectorAll("details.disclosure").length, 20, "needs next folded page");
  eq(needsPanel.querySelector(".pager-more"), null, "needs pager finished");

  const flightPanel = document.getElementById("flight");
  eq(flightPanel.querySelectorAll(".urow").length, 15, "flight initial rows");
  flightPanel.querySelector(".pager-more").click();
  eq(flightPanel.querySelectorAll(".urow").length, 40, "flight next page to total");
  eq(flightPanel.querySelector(".pager-more"), null, "flight pager finished");

  const tasksPanel = document.getElementById("tasks");
  eq(tasksPanel.querySelectorAll(".task").length, 6, "tasks initial rows");
  tasksPanel.querySelector(".pager-more").click();
  eq(tasksPanel.querySelectorAll(".task").length, 16, "tasks next page");
  tasksPanel.querySelector(".pager-more").click();
  eq(tasksPanel.querySelectorAll(".task").length, 17, "tasks root row final page");
  eq(tasksPanel.querySelector(".pager-more"), null, "tasks pager finished");

  const queuePanel = document.getElementById("queue");
  const readyPager = queuePanel.querySelector('[data-render-key="pager:queue:ready"]');
  const nextPager = queuePanel.querySelector('[data-render-key="pager:queue:next"]');
  eq(readyPager.querySelectorAll(".urow").length, 8, "ready initial rows");
  eq(nextPager.querySelectorAll(".urow").length, 8, "next initial rows");
  readyPager.querySelector(".pager-more").click();
  nextPager.querySelector(".pager-more").click();
  eq(readyPager.querySelectorAll(".urow").length, 10, "ready next page");
  eq(nextPager.querySelectorAll(".urow").length, 10, "next next page");
  const firstNext = nextPager.querySelector('.urow[data-unit="example/p0:1001"]');
  check(Boolean(firstNext), "next row with dependent chain exists");
  firstNext.querySelector(".row-toggle").click();
  eq(firstNext.querySelectorAll(".urow-detail .ref-list .dep").length, 24, "unblocks capped at 24");
  check(firstNext.querySelector(".urow-detail").textContent.includes("and 1 more"), "unblocks remainder label");
  const laterDetails = queuePanel.querySelector('details[data-state-key="queue:later"]');
  eq(laterDetails.open, false, "Later starts closed");
  laterDetails.open = true;
  laterDetails.dispatchEvent(new Event("toggle"));
  const laterLive = queuePanel.querySelector('details[data-state-key="queue:later"]');
  const laterPager = laterLive.querySelector('[data-render-key="pager:queue:later"]');
  eq(laterPager.querySelectorAll(".urow").length, 20, "Later initial rows after open");
  laterPager.querySelector(".pager-more").click();
  eq(laterLive.querySelectorAll(".urow").length, 25, "Later final page");
  eq(laterLive.querySelector(".pager-more"), null, "Later pager finished");

  const sessionsPanel = document.getElementById("sessions");
  eq(sessionsPanel.querySelectorAll('.session[data-key^="session:offline-"]').length, 0,
    "offline cards not drawn by default");
  eq(sessionsPanel.querySelectorAll(".session").length, 6, "sessions initial cards");
  sessionsPanel.querySelector(".pager-more").click();
  eq(sessionsPanel.querySelectorAll(".session").length, 14, "sessions final page");
  eq(sessionsPanel.querySelector(".pager-more"), null, "sessions pager finished");

  const trainsPanel = document.getElementById("trains");
  eq(trainsPanel.querySelectorAll(".train-group").length, 3, "trains initial groups");
  const trainsPager = trainsPanel.querySelector(":scope > .pager > .pager-more");
  check(Boolean(trainsPager), "trains group pager exists");
  trainsPager.click();
  eq(trainsPanel.querySelectorAll(".train-group").length, 6, "trains final groups");
  eq(trainsPanel.querySelector(":scope > .pager > .pager-more"), null, "trains pager finished");
  const busyQueue = trainsPanel.querySelector('.train[data-target="busy"] .train-queue');
  check(Boolean(busyQueue), "busy queue present");
  eq(busyQueue.querySelectorAll("li.segment").length, 3, "multi-project queue head and failures");
  eq(busyQueue.querySelectorAll("li.segment .tag[data-tone=\"critical\"]").length, 2, "failed segments first");
  const segmentPager = busyQueue.querySelector('[data-render-key="pager:segments:example/p0:busy"]');
  segmentPager.querySelector(".pager-more").click();
  eq(busyQueue.querySelectorAll("li.segment").length, 13, "segment queue next page");
  segmentPager.querySelector(".pager-more").click();
  eq(busyQueue.querySelectorAll("li.segment").length, 20, "segment queue final page");
  eq(segmentPager.querySelector(".pager-more"), null, "segment queue pager finished");

  const anomalyPanel = document.getElementById("anomalies-now");
  eq(anomalyPanel.querySelectorAll(".anomaly-groups > li").length, 6, "anomaly groups capped");
  check(anomalyPanel.querySelector(".more-line").textContent.includes("2 more groups"), "anomaly more count");
  eq(document.querySelectorAll("#activity .activities > li.activity").length, 12, "activity capped at 12");
  await h.cleanup();
`)
}

// TestRedesignLimits verifies the shared text truncation limit.
func TestRedesignLimits(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModulePage(t, "UTC")
	got := homepageEval[redesignTruncateResult](t, ctx, `(async () => {
		const ui = await import("/shared/ui.js");
		return {
			truncated: ui.truncate("abcdef", 4),
			short: ui.truncate("abc", 4),
			limitOne: ui.truncate("abcdef", 1),
			limitZero: ui.truncate("abcdef", 0),
			nonString: ui.truncate(42, 4),
			rawNow: ui.truncate("Now", 10),
		};
	})()`)
	if got.Truncated != "abc…" || got.Short != "abc" || got.LimitOne != "…" ||
		got.LimitZero != "" || got.NonString != "" || got.RawNow != "Now" {
		t.Errorf("truncate = %q/%q/%q/%q/%q/%q",
			got.Truncated, got.Short, got.LimitOne, got.LimitZero, got.NonString, got.RawNow)
	}
}
