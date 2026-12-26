package dashboard

import (
	"testing"

	"github.com/chromedp/chromedp"
)

// TestRedesignNowLayout renders the Now view on one fixture with long names
// and titles at three widths and checks that nothing overflows horizontally,
// that the panels sit in their columns and that the main column comes first.
func TestRedesignNowLayout(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t,
		installPersistentConsoleErrorCapture(),
		redesignAddInitScript(redesignCSPCaptureSource),
	)
	for _, width := range []int{360, 820, 1440} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("emulate viewport %d: %v", width, err)
		}
		evaluateRedesignNowKernelChecks(t, ctx, `
  const viewport = window.innerWidth;
  const longText = "Long" + "x".repeat(170);
  const longRepo = "acme/data-pipeline-with-a-very-long-repository-name";
  const taskUnit = mkUnit(longRepo, 2583, "In progress", { status_at: "2026-12-20T11:55:00Z" });
  const raw = baseRaw({
    projects: ["example/app", longRepo],
    waiting: [
      { ...mkWaiting("example/app", 1, "2026-12-20T11:00:00Z"), question: longText },
      mkWaiting("example/app", 2, "2026-12-20T11:05:00Z"),
      mkWaiting("example/app", 3, "2026-12-20T11:10:00Z"),
    ],
    anomalies: [
      { project: "example/app", id: "a1", kind: "overdue",
        since: "2026-12-20T11:30:00Z", recipients: [] },
    ],
    active: {
      tasks: [{
        project: longRepo,
        item: { id: 2580, kind: "task", title: longText, issue: longRepo + "#2580", status: "In progress" },
        owner: "architect", waits: [], units: [taskUnit], all_units: [taskUnit],
        total_units: 1, landed_units: 0,
      }],
      units: [
        mkUnit("example/app", 1, "In progress", {
          status_at: "2026-12-20T11:55:00Z",
          usual_seconds: 60,
          usual_count: 6,
          item: { id: 1, kind: "unit", title: longText, issue: "example/app#1", status: "In progress" },
        }),
        mkUnit(longRepo, 2581, "In progress", { status_at: "2026-12-20T11:50:00Z" }),
        mkUnit(longRepo, 2582, "Dispatched", { status_at: "2026-12-20T11:50:00Z" }),
      ],
    },
    sessions: [
      mkSession("session-" + "s".repeat(48), {
        last_recorded: "2026-12-20T11:59:30Z",
        last_received: "2026-12-20T11:59:00Z",
      }),
    ],
    finished: [
      { project: "example/app",
        item: { id: 4, kind: "unit", title: "Landed item", issue: "example/app#4", status: "Landed" },
        ended_at: "2026-12-20T11:55:00Z", session: "engineer" },
    ],
  });
  const h = makeHarness({
    responder: baseResponder({
      raw,
      fleetBody: fleetBody([fleetTarget("main", 0, 0)]),
      reportBody: reportBody([reportTarget("main", [landing(5)])]),
    }),
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  document.querySelector("#tasks .task .row-toggle").click();
  await h.flush();

  const content = document.getElementById("content");
  check(document.documentElement.scrollWidth <= viewport + 1,
    "document scroll width fits viewport " + viewport);
  check(document.body.scrollWidth <= viewport + 1,
    "body scroll width fits viewport " + viewport);
  for (const node of Array.from(content.querySelectorAll("[data-block-key]"))) {
    const rect = node.getBoundingClientRect();
    check(rect.left >= -1 && rect.right <= viewport + 1,
      node.getAttribute("data-block-key") + " fits viewport at " + viewport);
  }
  const numberOf = (row) => {
    const anchor = row.querySelector(".urow-ref .ref");
    return anchor && Array.from(anchor.childNodes).find((node) => node.nodeType === 3 && /^#\d{4}$/.test(node.nodeValue));
  };
  const crossRows = Array.from(content.querySelectorAll(".urow")).filter((row) =>
    row.querySelector(".urow-title") && row.querySelector(".urow-ref .ref-repo") &&
    row.querySelector(".urow-ref .ref-repo").textContent === longRepo.split("/")[1] && numberOf(row));
  check(crossRows.length > 0, "rows with a long repository and a four-digit number at " + viewport);
  for (const row of crossRows) {
    const number = numberOf(row);
    const range = document.createRange();
    range.selectNodeContents(number);
    const numberBox = range.getBoundingClientRect();
    const titleBox = row.querySelector(".urow-title").getBoundingClientRect();
    check(numberBox.right <= titleBox.left || numberBox.left >= titleBox.right ||
      numberBox.bottom <= titleBox.top || numberBox.top >= titleBox.bottom,
      "issue number does not overlap the title of " + row.getAttribute("data-unit") + " at " + viewport);
  }
  const flow = content.querySelector(":scope > .flow");
  const flowBox = flow.getBoundingClientRect();
  const stationBoxes = Array.from(flow.querySelectorAll(".flow-cell")).map((cell) =>
    Array.from(cell.querySelectorAll(".flow-label, .flow-count, .flow-note")).map((node) => node.getBoundingClientRect()));
  stationBoxes.forEach((boxes, index) => {
    for (const box of boxes) {
      check(box.top >= flowBox.top - 0.5 && box.bottom <= flowBox.bottom + 0.5,
        "flow station " + index + " text stays inside the flow block at " + viewport);
    }
    for (const later of stationBoxes.slice(index + 1)) {
      check(boxes.every((a) => later.every((b) => a.right <= b.left + 0.5 || b.right <= a.left + 0.5 ||
        a.bottom <= b.top + 0.5 || b.bottom <= a.top + 0.5)),
        "flow station " + index + " text does not overlap a later station at " + viewport);
    }
  });
  const groupKeys = (name) => Array.from(content.querySelectorAll(':scope > .block-group[data-block-group="' + name + '"] > [data-block-key]'))
    .map((node) => node.getAttribute("data-block-key"));
  eq(Array.from(content.querySelectorAll(":scope > .block-group")).map((node) => node.getAttribute("data-block-group")),
    ["main", "side"], "main column comes before the side column at " + viewport);
  eq(groupKeys("main"), ["flight", "tasks", "queue"], "main column panels at " + viewport);
  eq(groupKeys("side"), ["trains", "anomalies", "activity", "sessions"], "side column panels at " + viewport);
  await h.cleanup();
`)
	}
	assertRedesignClean(t, ctx)
}
