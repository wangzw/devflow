//go:build perf

package dashboard

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const (
	replayPaintLimitMs = 1000
	replayTaskLimitMs  = 200
)

// replayPerfHooks records when the page first shows a loaded replay and when
// that frame was painted, and every long task, in window.__perf.
const replayPerfHooks = `(() => {
  const perf = { ok: 0, painted: 0, longtasks: [] };
  window.__perf = perf;
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries()) perf.longtasks.push(Math.round(entry.duration));
  }).observe({ type: "longtask" });
  const status = document.getElementById("status");
  new MutationObserver(() => {
    if (status.dataset.state !== "ok" || perf.ok) return;
    perf.ok = performance.now();
    requestAnimationFrame(() => {
      const channel = new MessageChannel();
      channel.port1.onmessage = () => { perf.painted = performance.now(); };
      channel.port2.postMessage(0);
    });
  }).observe(status, { attributes: true, attributeFilter: ["data-state"] });
  return true;
})()`

// replayLastResponse gives when the last response of the replay data
// interface arrived, in the page's performance clock.
const replayLastResponse = `Math.max(...performance.getEntriesByType("resource")
  .filter((entry) => new URL(entry.name).pathname === "/api/v1/replay")
  .map((entry) => entry.responseEnd))`

// TestReplayPerf measures the replay page on the stress data against
// REQ-replay-032 and REQ-replay-033: painted within a second of the arrival
// of the read's last response, the timeline and the side panel on the page
// and the read status showing the replay loaded, and afterwards no task on
// the main thread over 200 ms while dragging the playhead, zooming in and
// out, playing for 10 seconds at the top speed, showing more rows and moving
// through the log.
func TestReplayPerf(t *testing.T) {
	p := openReplayPage(t, "/replay/?project="+url.QueryEscape(replayStressProject))
	playerViewport(t, p, 1440, 900)
	replayEval[bool](t, p.ctx, replayPerfHooks)
	req := p.api.Expect(t, "/api/v1/replay")
	req.JSON(t, http.StatusOK, replayStressDoc())
	p.waitState(t, "ok")
	p.waitFor(t, "the first paint", `window.__perf.painted > 0`)
	timing := replayEval[map[string]float64](t, p.ctx, `({
		data: `+replayLastResponse+`,
		painted: window.__perf.painted,
		drawn: document.querySelectorAll("#timeline .rp-row").length > 0 && document.querySelectorAll("#log [role=tab]").length > 0 ? 1 : 0,
	})`)
	if timing["drawn"] != 1 {
		t.Fatal("the timeline and the side panel are not on the page with the replay loaded")
	}
	if took := timing["painted"] - timing["data"]; took > replayPaintLimitMs {
		t.Errorf("last response to painted took %.0f ms, want at most %d", took, replayPaintLimitMs)
	} else {
		t.Logf("last response to painted: %.0f ms", took)
	}

	replayPerfSmooth(t, p, "default view")
	speeds := replayEval[[]string](t, p.ctx, `Array.from(document.querySelectorAll("#transport .segmented .seg"), (node) => node.textContent)`)
	if len(speeds) == 0 || speeds[len(speeds)-1] != "60m/s" {
		t.Fatalf("speeds = %q, want 60m/s last", speeds)
	}
	p.click(t, "#transport .segmented .seg:last-child")
	replayEval[bool](t, p.ctx, replaySettle)
	replayEval[bool](t, p.ctx, `(window.__perf.longtasks = [], true)`)
	playhead := `Date.parse(document.getElementById("content").dataset.time)`
	start := replayEval[float64](t, p.ctx, playhead)
	p.click(t, "#rp-play")
	ticks := replayEval[[]float64](t, p.ctx, `(async () => {
		const timers = globalThis[Symbol.for("devflow.testkit.browser.timers")];
		const durations = [];
		for (let i = 0; i < 625; i++) {
			const begin = performance.now();
			await timers.advance(16);
			document.documentElement.getBoundingClientRect();
			durations.push(performance.now() - begin);
			await new Promise((resolve) => requestAnimationFrame(resolve));
		}
		return durations;
	})()`)
	if slowest := slices.Max(ticks); slowest > replayTaskLimitMs {
		t.Errorf("slowest playback tick = %.0f ms, want at most %d", slowest, replayTaskLimitMs)
	} else {
		t.Logf("slowest playback tick: %.0f ms", slowest)
	}
	if played := replayEval[float64](t, p.ctx, playhead) - start; played != 10*3600*1000 {
		t.Errorf("10 s of playing moved the playhead %.0f ms, want the 10 hours of the top speed", played)
	}
	p.click(t, "#rp-play")
	replayPerfLongest(t, p, "playing")

	p.click(t, "#timeline .rp-rows .pager-more")
	p.click(t, "#timeline .rp-inline-toggle")
	p.click(t, "#timeline .rp-quiet-toggle")
	replayPerfLongest(t, p, "showing more rows")
	replayPerfSmooth(t, p, "everything shown")

	replayEval[bool](t, p.ctx, `(document.querySelector('#timeline [role="slider"]').focus(), true)`)
	p.key(t, kb.End)
	replayPerfLongest(t, p, "jumping to the end")
	p.click(t, `#log .rp-chip[data-kind="anomaly"]`)
	replayEval[bool](t, p.ctx, `(() => { const select = document.querySelector("#log .rp-select"); select.value = "architect-a"; select.dispatchEvent(new Event("change", { bubbles: true })); return true; })()`)
	p.click(t, "#log .rp-earlier")
	replayPerfLongest(t, p, "filtering the log and showing earlier entries")
	p.api.Quiet(t)
	p.assertClean(t)
}

// replayPerfLongest fails t on any long task over the limit since the last
// call, once the page has drawn two frames, and clears the record.
func replayPerfLongest(t *testing.T, p *replayPage, what string) {
	t.Helper()
	replayEval[bool](t, p.ctx, replaySettle)
	tasks := replayEval[[]int](t, p.ctx, `window.__perf.longtasks`)
	if slices.Max(append(tasks, 0)) > replayTaskLimitMs {
		t.Errorf("%s: long tasks %v ms, want none over %d", what, tasks, replayTaskLimitMs)
	} else {
		t.Logf("%s: long tasks %v ms", what, tasks)
	}
	replayEval[bool](t, p.ctx, `(window.__perf.longtasks = [], true)`)
}

// replayPerfSmooth drags the playhead across the axis, zooms in three times
// and out again, and checks the long tasks of each; the tasks before, which
// include drawing the replay, are left to the measure of painting.
func replayPerfSmooth(t *testing.T, p *replayPage, what string) {
	t.Helper()
	replayEval[bool](t, p.ctx, replaySettle)
	replayEval[bool](t, p.ctx, `(window.__perf.longtasks = [], true)`)
	start := replayEval[[]float64](t, p.ctx, `(() => {
		const overlay = document.querySelector("#timeline .rp-overlay").getBoundingClientRect();
		const axis = document.querySelector("#timeline .rp-axis-track").getBoundingClientRect();
		return [overlay.left, overlay.width, axis.top + 20];
	})()`)
	steps := []chromedp.Action[chromedp.Void]{chromedp.MouseEvent(chromedp.MousePressed, start[0]+start[1]*0.1, start[2], chromedp.ButtonLeft, chromedp.ClickCount(1))}
	for i := 1; i <= 20; i++ {
		steps = append(steps, chromedp.MouseEvent(chromedp.MouseMoved, start[0]+start[1]*(0.1+0.04*float64(i)), start[2], chromedp.ButtonLeft))
	}
	steps = append(steps, chromedp.MouseEvent(chromedp.MouseReleased, start[0]+start[1]*0.9, start[2], chromedp.ButtonLeft, chromedp.ClickCount(1)))
	if err := chromedp.Do(p.ctx, steps...); err != nil {
		t.Fatalf("drag the playhead: %v", err)
	}
	replayPerfLongest(t, p, what+", dragging")
	for i := 0; i < 3; i++ {
		p.click(t, `#transport button[aria-label="Zoom in"]`)
		replayEval[bool](t, p.ctx, replaySettle)
	}
	for i := 0; i < 3; i++ {
		p.click(t, `#transport button[aria-label="Zoom out"]`)
		replayEval[bool](t, p.ctx, replaySettle)
	}
	replayPerfLongest(t, p, what+", zooming")
}
