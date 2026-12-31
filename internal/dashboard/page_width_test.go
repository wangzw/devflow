package dashboard

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// pageWidthProbe measures the page in the browser. near records a failure when
// a measured edge is more than a pixel away from where the width cap puts it.
const pageWidthProbe = `
  const rect = (selector, root) => {
    const node = (root || document).querySelector(selector);
    return node ? node.getBoundingClientRect() : null;
  };
  const near = (box, side, want, what) => {
    if (!box) {
      fails.push(what + ": not found");
    } else if (!(Math.abs(box[side] - want) <= 1)) {
      fails.push(what + ": " + side + " is " + box[side] + ", want " + want);
    }
  };
`

// TestPageWidthCap checks that the content of both pages sits within the
// shared maximum width, centred, while the header and the replay bars keep
// spanning the window, and that the cap is wide enough for a Work Board with
// its Other column.
func TestPageWidthCap(t *testing.T) {
	t.Parallel()

	t.Run("main page", func(t *testing.T) {
		t.Parallel()
		ctx := openRedesignKernelTestPage(t)
		for _, tc := range []struct {
			width, edge int64
		}{
			{2400, 424},
			{1600, 24},
		} {
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(tc.width, 900)); err != nil {
				t.Fatalf("setting the viewport to %dpx: %v", tc.width, err)
			}
			evaluateRedesignWorkChecks(t, ctx, redesignWorkMountHelpers+pageWidthProbe+fmt.Sprintf(`
  i18n.setLocale("en");
  const width = %d;
  const edge = %d;
  const fails = [];
  const raw = fixtureRaw();
  raw.active.units.push(mkUnit("example/web", 45, "Paused"));
  const content = document.getElementById("content");
  content.replaceChildren();
  mountWork(raw, { root: content });

  near(rect("header.topbar"), "left", 0, "header left at " + width);
  near(rect("header.topbar"), "right", width, "header right at " + width);
  near(rect(".brand"), "left", edge, "brand at " + width);
  near(rect(".topbar-tools"), "right", width - edge, "header tools at " + width);
  near(rect("#work"), "left", edge, "Work panel at " + width);
  near(rect("#work"), "right", width - edge, "Work panel at " + width);
  eq(fails, [], "edges at " + width);
  if (width === 1600) {
    eq(content.querySelectorAll("#work .board-column").length, 6, "board has the Other column");
    const board = content.querySelector("#work .board");
    check(board.scrollWidth <= board.clientWidth + 1,
      "board needs no scrolling inside itself (" + board.scrollWidth + " > " + board.clientWidth + ")");
    check(document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1,
      "no page horizontal overflow (" + document.documentElement.scrollWidth + " > " + document.documentElement.clientWidth + ")");
  }
`, tc.width, tc.edge))
		}
	})

	t.Run("replay page", func(t *testing.T) {
		t.Parallel()
		p := openPlayer(t, replaySampleDoc())
		playerViewport(t, p, 2400, 900)
		fails := replayEval[[]string](t, p.ctx, `(() => {
  const fails = [];`+pageWidthProbe+`
  near(rect("header.topbar"), "left", 0, "header left");
  near(rect("header.topbar"), "right", 2400, "header right");
  near(rect(".brand"), "left", 424, "brand");
  near(rect(".topbar-tools"), "right", 1976, "header tools");
  for (const id of ["range", "transport"]) {
    const bar = document.getElementById(id);
    near(bar.getBoundingClientRect(), "left", 0, id + " bar left");
    near(bar.getBoundingClientRect(), "right", 2400, id + " bar right");
    const boxes = Array.from(bar.children, (child) => child.getBoundingClientRect());
    near(boxes.length ? { left: Math.min(...boxes.map((b) => b.left)) } : null, "left", 424, id + " controls, leftmost");
    const rightmost = boxes.length ? Math.max(...boxes.map((b) => b.right)) : null;
    if (id === "transport") {
      near(rightmost === null ? null : { right: rightmost }, "right", 1976, id + " controls, rightmost");
    } else if (rightmost === null || rightmost > 1976 + 1) {
      fails.push(id + " controls, rightmost: right is " + rightmost + ", want at most 1976");
    }
  }
  near(rect(".rp-timeline"), "left", 424, "timeline");
  near(rect(".rp-side"), "right", 1976, "side panel");
  return fails;
})()`)
		if len(fails) != 0 {
			t.Errorf("replay page edges at 2400px:\n%s", strings.Join(fails, "\n"))
		}
		p.assertClean(t)
	})
}
