package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

// replayRegionSetup lays out a blank page of the embedded files like the
// replay page (bars, timeline panel and side panel) with the replay
// stylesheets, and imports the timeline, model and i18n modules into
// window.__region.
const replayRegionSetup = `(async () => {
  for (const href of ["/shared/tokens.css", "/shared/base.css", "/shared/components.css", "/replay/replay.css", "/replay/timeline.css"]) {
    const link = document.createElement("link");
    link.rel = "stylesheet";
    link.href = href;
    const loaded = new Promise((resolve, reject) => {
      link.addEventListener("load", resolve);
      link.addEventListener("error", () => reject(new Error("cannot load " + href)));
    });
    document.head.appendChild(link);
    await loaded;
  }
  const timeline = await import("/replay/timeline.js");
  const model = await import("/replay/model.js");
  const i18n = await import("/shared/i18n.js");
  document.body.className = "rp";
  const bar = (id, extra) => {
    const node = document.createElement("div");
    node.id = id;
    node.className = "rp-bar " + extra;
    return node;
  };
  const main = document.createElement("main");
  main.id = "content";
  const stage = document.createElement("div");
  stage.className = "rp-main";
  const section = document.createElement("section");
  section.id = "timeline";
  section.className = "panel rp-timeline";
  stage.appendChild(section);
  const side = document.createElement("aside");
  side.className = "panel rp-side";
  main.append(stage, side);
  document.body.append(bar("range", "rp-range"), bar("transport", "rp-transport"), main);
  window.__region = { timeline, model, i18n, calls: [], ui: new Map() };
  return true;
})()`

// replayRegionMount builds the model of input.doc and defines r.mount(options),
// which creates the timeline with recording actions: seek moves the playhead
// as the page does, setZoom and setUnitFilter pass to the timeline, the other
// actions are only recorded in r.calls.
const replayRegionMount = `
  const m = r.model.buildReplay(input.doc);
  r.data = m;
  const record = (...call) => r.calls.push(call);
  const clampTime = (time) => Math.min(Math.max(time, m.from), m.to);
  r.actions = {
    selectRange: (range) => record("selectRange", range),
    reload: () => record("reload"),
    play: () => record("play"),
    pause: () => record("pause"),
    toggle: () => record("toggle"),
    step: (direction) => record("step", direction),
    seek: (time, options) => {
      const follow = Boolean(options && options.follow);
      record("seek", time, follow);
      if (r.view) r.view.setTime(clampTime(time), { follow, labels: true });
    },
    setSpeed: (speed) => record("setSpeed", speed),
    setZoom: (zoom) => {
      record("setZoom", zoom);
      if (r.view) r.view.setZoom(zoom);
    },
    setUnitFilter: (filter) => {
      record("setUnitFilter", filter);
      if (r.view) r.view.setUnitFilter(filter);
    },
    pinSession: (name) => record("pinSession", name),
    revealUnit: (key) => record("revealUnit", key),
    showTelemetry: (session, start, end) => record("showTelemetry", session, start, end),
    showDay: (session, day) => record("showDay", session, day.day),
  };
  r.mount = (options) => {
    if (r.view) r.view.destroy();
    const settings = Object.assign({
      ui: r.ui, ctx: { single: true, project: input.project }, actions: r.actions,
      time: m.from, zoom: 1, unitFilter: { text: "", atPlayhead: false }, pinned: "",
    }, options || {});
    r.view = r.timeline.createTimeline(document.getElementById("timeline"), m, settings);
    r.view.setTime(settings.time, { follow: true, labels: true });
    return true;
  };
  return true;`

type replayRegionOptions struct {
	timezone string
	width    int64
	height   int64
}

// replayRegionOption configures openReplayRegion.
type replayRegionOption func(*replayRegionOptions)

func withRegionTimezone(zone string) replayRegionOption {
	return func(o *replayRegionOptions) { o.timezone = zone }
}

func withRegionViewport(width, height int64) replayRegionOption {
	return func(o *replayRegionOptions) { o.width, o.height = width, height }
}

// openReplayRegion opens the region page for doc (a GET /api/v1/replay
// response) in a 1440 by 900 viewport in UTC by default, with manual timers.
func openReplayRegion(t *testing.T, doc map[string]any, project string, opts ...replayRegionOption) context.Context {
	t.Helper()
	options := replayRegionOptions{timezone: "UTC", width: 1440, height: 900}
	for _, opt := range opts {
		opt(&options)
	}
	base := replayServe(t, nil)
	ctx := browser.New(t, browser.WithManualTimers())
	zone := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: options.timezone})
		return err
	})
	if err := chromedp.Do(ctx, zone, replayInitScript(replayWatchSource)); err != nil {
		t.Fatalf("prepare region page: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(options.width, options.height)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("open blank page: %v", err)
	}
	if !replayEval[bool](t, ctx, replayRegionSetup) {
		t.Fatal("set up the region page")
	}
	if doc != nil && !regionRun[bool](t, ctx, map[string]any{"doc": doc, "project": project}, replayRegionMount) {
		t.Fatal("build the region model")
	}
	return ctx
}

// regionRun evaluates body as an async function with r (window.__region) and
// input (value encoded as JSON) in scope.
func regionRun[T any](t *testing.T, ctx context.Context, input any, body string) T {
	t.Helper()
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("encode input: %v", err)
	}
	return replayEval[T](t, ctx, fmt.Sprintf(`(async () => {
		const r = window.__region;
		const input = %s;
		%s
	})()`, encoded, body))
}

// regionCalls returns the recorded action calls and clears the record.
func regionCalls(t *testing.T, ctx context.Context) [][]any {
	t.Helper()
	return regionRun[[][]any](t, ctx, nil, `const calls = r.calls; r.calls = []; return calls;`)
}

// regionPoint returns the viewport point at share of the range on the
// element matching selector, dy pixels below its top.
func regionPoint(t *testing.T, ctx context.Context, selector string, share, dy float64) (float64, float64) {
	t.Helper()
	point := regionRun[[]float64](t, ctx, map[string]any{"selector": selector, "share": share, "dy": dy}, `
		const overlay = document.querySelector("#timeline .rp-overlay").getBoundingClientRect();
		const box = document.querySelector(input.selector).getBoundingClientRect();
		return [overlay.left + overlay.width * input.share, box.top + input.dy];`)
	return point[0], point[1]
}

func regionClick(t *testing.T, ctx context.Context, x, y float64) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.MouseClickXY(x, y)); err != nil {
		t.Fatalf("click at %.1f,%.1f: %v", x, y, err)
	}
}

func regionKey(t *testing.T, ctx context.Context, key string, opts ...chromedp.KeyOption) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(key, opts...)); err != nil {
		t.Fatalf("press %q: %v", key, err)
	}
}

// regionClean checks that the region page logged no error or warning and
// violated no Content Security Policy directive.
func regionClean(t *testing.T, ctx context.Context) {
	t.Helper()
	watch := replayEval[replayWatch](t, ctx, `window.__replayWatch || { problems: [], violations: [], fetches: [] }`)
	if len(watch.Problems) != 0 {
		t.Errorf("console problems = %q, want none", watch.Problems)
	}
	if len(watch.Violations) != 0 {
		t.Errorf("CSP violations = %q, want none", watch.Violations)
	}
	if len(watch.Fetches) != 0 {
		t.Errorf("fetches = %+v, want none", watch.Fetches)
	}
}
