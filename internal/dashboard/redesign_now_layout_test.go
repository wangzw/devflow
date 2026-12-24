package dashboard

import (
	"testing"

	"github.com/chromedp/chromedp"
)

// TestRedesignNowColumns checks that on wide screens the left and right Now
// columns each stack their panels from the top, independently of the other
// column's panel heights, and that narrow screens put the left column first.
func TestRedesignNowColumns(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	for _, width := range []int{1440, 1100, 820, 360} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("emulate viewport %d: %v", width, err)
		}
		evaluateRedesignNowKernelChecks(t, ctx, `
  const viewport = window.innerWidth;
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const units = [];
  for (let id = 1; id <= 15; id += 1) {
    units.push(mkUnit("example/app", id, "In progress", { status_at: at(1000 - id * 10) }));
  }
  units.push(mkUnit("example/app", 40, "Dispatched", { status_at: at(600) }));
  const task = mkUnit("example/app", 50, "In progress", { status_at: at(300) });
  const raw = baseRaw({
    projects: ["example/app"],
    sessions: [mkSession("engineer", { last_recorded: at(60) })],
    active: {
      tasks: [{
        project: "example/app",
        item: { id: 60, kind: "task", title: "Task 60", issue: "example/app#60", status: "In progress" },
        owner: "architect", waits: [], units: [task], all_units: [task], total_units: 1, landed_units: 0,
      }],
      units,
    },
  });
  const h = makeHarness({ responder: baseResponder({ raw }) });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const box = (key) => document.querySelector('#content [data-block-key="' + key + '"]').getBoundingClientRect();
  const left = ["flight", "tasks", "queue"];
  const right = ["sessions", "trains", "anomalies", "activity"];
  const groupKeys = (name) => Array.from(document.querySelectorAll('#content > .block-group[data-block-group="' + name + '"] > [data-block-key]'))
    .map((node) => node.getAttribute("data-block-key"));
  eq(groupKeys("main"), left, "left column panels at " + viewport);
  eq(groupKeys("side"), right, "right column panels at " + viewport);
  const flow = box("flow");
  const stacked = (keys, label) => {
    for (let index = 1; index < keys.length; index += 1) {
      const gap = box(keys[index]).top - box(keys[index - 1]).bottom;
      check(gap >= 0 && gap <= 16, label + ": " + keys[index] + " follows " + keys[index - 1] + " at " + viewport + ", gap " + gap);
    }
  };
  if (viewport > 1080) {
    const mainGroup = document.querySelector('#content > .block-group[data-block-group="main"]').getBoundingClientRect();
    const sideGroup = document.querySelector('#content > .block-group[data-block-group="side"]').getBoundingClientRect();
    check(mainGroup.right <= sideGroup.left, "left column sits left of the right column at " + viewport);
    check(Math.abs(mainGroup.top - sideGroup.top) <= 0.5, "both columns start on one line at " + viewport);
    check(mainGroup.top >= flow.bottom, "columns start below the flow strip at " + viewport);
    check(Math.abs(box("flight").top - mainGroup.top) <= 0.5, "In flight starts the left column at " + viewport);
    check(Math.abs(box("sessions").top - sideGroup.top) <= 0.5, "Sessions starts the right column at " + viewport);
    stacked(left, "left column");
    stacked(right, "right column");
    check(box("flight").height > box("sessions").height + 100, "fixture makes In flight much taller than Sessions at " + viewport);
    check(box("trains").top < box("tasks").top,
      "right column does not wait for the taller left panel at " + viewport + ": " + box("trains").top + " vs " + box("tasks").top);
    const contentBottom = document.getElementById("content").getBoundingClientRect().bottom;
    const padding = parseFloat(getComputedStyle(document.getElementById("content")).paddingBottom) || 0;
    check(Math.abs(contentBottom - padding - Math.max(mainGroup.bottom, sideGroup.bottom)) <= 1,
      "page ends with the longer column at " + viewport);
  } else {
    const order = ["flow", ...left, ...right];
    stacked(order, "single column");
    const lefts = order.map((key) => Math.round(box(key).left));
    eq(new Set(lefts).size, 1, "single column shares one left edge at " + viewport);
  }
  await h.cleanup();
`)
	}
}
