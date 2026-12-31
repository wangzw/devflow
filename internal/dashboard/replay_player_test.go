package dashboard

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

type playerView struct {
	Clock     string   `json:"clock"`
	ClockFull string   `json:"clockFull"`
	Counts    string   `json:"counts"`
	Units     []string `json:"units"`
	Sessions  []string `json:"sessions"`
	Zoom      string   `json:"zoom"`
	Filter    string   `json:"filter"`
	Width     float64  `json:"width"`
	Visible   bool     `json:"visible"`
	Unit15    string   `json:"unit15"`
	Title17   string   `json:"title17"`
	Architect string   `json:"architect"`
	Playing   string   `json:"playing"`
}

const playerViewScript = `(() => {
  const textOf = (node) => node ? node.textContent.trim() : "";
  const scroller = document.querySelector("#timeline .rp-scroll");
  const head = document.querySelector("#timeline .rp-playhead");
  const box = scroller ? scroller.getBoundingClientRect() : null;
  const line = head ? head.getBoundingClientRect() : null;
  return {
    clock: textOf(document.getElementById("rp-clock")),
    clockFull: document.getElementById("rp-clock") ? document.getElementById("rp-clock").getAttribute("title") || "" : "",
    counts: Array.from(document.querySelectorAll("#rp-counts strong")).map((node) => node.textContent).join(","),
    units: Array.from(document.querySelectorAll("#timeline .rp-unit")).map((row) => row.dataset.unit),
    sessions: Array.from(document.querySelectorAll("#timeline .rp-session")).map((row) => row.dataset.session),
    zoom: textOf(document.querySelector("#transport .rp-zoom-level")),
    filter: document.getElementById("rp-unit-filter") ? document.getElementById("rp-unit-filter").value : "",
    width: document.querySelector("#timeline .rp-canvas") ? document.querySelector("#timeline .rp-canvas").scrollWidth : 0,
    visible: Boolean(box && line && line.left > box.left && line.right < box.right),
    unit15: textOf(document.querySelector('#timeline .rp-unit[data-unit="15"] .rp-phase-now')),
    title17: textOf(document.querySelector('#timeline .rp-unit[data-unit="17"] .rp-title')),
    architect: textOf(document.querySelector('#timeline .rp-session[data-session="architect-a"] .rp-state')),
    playing: document.getElementById("content").dataset.playing,
  };
})()`

func playerState(t *testing.T, p *replayPage) playerView {
	t.Helper()
	return replayEval[playerView](t, p.ctx, playerViewScript)
}

func playerViewport(t *testing.T, p *replayPage, width, height int64) {
	t.Helper()
	if _, err := chromedp.Run(p.ctx, chromedp.EmulateViewport(width, height)); err != nil {
		t.Fatalf("set viewport %dx%d: %v", width, height, err)
	}
}

// playerSeek clicks the time axis at hh:mm of the sample day.
func playerSeek(t *testing.T, p *replayPage, hours, minutes int) {
	t.Helper()
	share := float64((hours-10)*60+minutes) / 480
	point := replayEval[[]float64](t, p.ctx, fmt.Sprintf(`(() => {
		const overlay = document.querySelector("#timeline .rp-overlay").getBoundingClientRect();
		const axis = document.querySelector("#timeline .rp-axis-track").getBoundingClientRect();
		return [overlay.left + overlay.width * %g, axis.top + 20];
	})()`, share))
	if _, err := chromedp.Run(p.ctx, chromedp.MouseClickXY(point[0], point[1])); err != nil {
		t.Fatalf("click the axis: %v", err)
	}
}

func openPlayer(t *testing.T, doc map[string]any, opts ...replayPageOption) *replayPage {
	t.Helper()
	p := openReplayPage(t, "/replay/?project="+url.QueryEscape(replaySampleProject), opts...)
	playerViewport(t, p, 1440, 900)
	replayAnswerOne(t, p, doc)
	return p
}

// TestReplayPlayerSample checks the player on the sample day: the start with
// the initial counts and the full moment in the clock's tooltip, the previous
// and next entries (a backfilled event at its occurrence time), and seeking
// with the mouse to a moment whose counts and labels follow.
func TestReplayPlayerSample(t *testing.T) {
	t.Parallel()
	p := openPlayer(t, replaySampleDoc())
	view := playerState(t, p)
	if view.Clock != "2026-12-17 10:00:00" || view.Counts != "2,0,0" || len(view.Units) != 8 || len(view.Sessions) != 3 {
		t.Fatalf("start = %+v, want 10:00:00, counts 2,0,0, 8 lanes and 3 sessions", view)
	}
	if view.ClockFull != "2026-12-17 10:00:00 UTC+00:00" {
		t.Errorf("clock tip = %q, want the full moment (ruling 40)", view.ClockFull)
	}
	p.click(t, "#rp-next")
	if got := playerState(t, p).Clock; got != "2026-12-17 10:05:00" {
		t.Errorf("next entry = %q, want 10:05:00", got)
	}
	p.click(t, "#rp-next")
	p.click(t, "#rp-prev")
	if got := playerState(t, p).Clock; got != "2026-12-17 10:05:00" {
		t.Errorf("next then previous = %q, want 10:05:00", got)
	}

	playerSeek(t, p, 14, 57)
	view = playerState(t, p)
	if view.Counts != "2,1,0" || view.Unit15 != "In review" || view.Architect != "no telemetry" || !strings.HasPrefix(view.Clock, "2026-12-17 14:5") {
		t.Errorf("at 14:57 = %+v, want counts 2,1,0, unit 15 in review, architect-a without telemetry", view)
	}
	if focused := replayEval[string](t, p.ctx, `document.activeElement.getAttribute("role") || ""`); focused != "slider" {
		t.Errorf("focus after seeking = %q, want the playhead", focused)
	}
	playerSeek(t, p, 14, 33)
	p.click(t, "#rp-next")
	if got := playerState(t, p).Clock; got != "2026-12-17 14:40:00" {
		t.Errorf("next entry after 14:33 = %q, want the backfilled submission at 14:40:00", got)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayPlayerLanguageKeepsView checks that a language switch keeps the
// moment, the zoom, the unit filter, recorded titles and the timeline
// scrolled where it was, also with the playhead out of view.
func TestReplayPlayerLanguageKeepsView(t *testing.T) {
	t.Parallel()
	p := openPlayer(t, replaySampleDoc())
	replayEval[bool](t, p.ctx, `(document.getElementById("rp-unit-filter").focus(), true)`)
	if _, err := chromedp.Run(p.ctx, chromedp.KeyEvent("chart")); err != nil {
		t.Fatalf("type a filter: %v", err)
	}
	for i := 0; i < 3; i++ {
		p.click(t, `#transport button[aria-label="Zoom in"]`)
	}
	replayEval[bool](t, p.ctx, `(document.querySelector('#timeline [role="slider"]').focus(), true)`)
	p.key(t, kb.End)
	replayEval[bool](t, p.ctx, `(document.querySelector("#timeline .rp-scroll").scrollLeft = 0, true)`)
	before := playerState(t, p)
	if before.Visible || before.Zoom == "1×" || !slices.Equal(before.Units, []string{"17", "18", "16"}) {
		t.Fatalf("before switching = %+v, want the playhead out of view, zoomed in and the lanes matching chart", before)
	}
	scroll := `(() => { const node = document.querySelector("#timeline .rp-scroll"); return [Math.round(node.scrollLeft), Math.round(node.scrollTop)]; })()`
	position := replayEval[[]int](t, p.ctx, scroll)
	p.click(t, `#language button[lang="zh-CN"]`)
	switched := playerState(t, p)
	if switched.Clock != before.Clock || switched.Zoom != before.Zoom || switched.Width != before.Width || switched.Filter != "chart" || !slices.Equal(switched.Units, before.Units) {
		t.Errorf("after switching to Chinese: %+v, want the moment, zoom and filter of %+v", switched, before)
	}
	if switched.Title17 != "Statistics trend chart" {
		t.Errorf("recorded title in Chinese = %q", switched.Title17)
	}
	if lang := replayEval[string](t, p.ctx, `document.documentElement.lang`); lang != "zh-CN" {
		t.Errorf("lang = %q", lang)
	}
	if after := replayEval[[]int](t, p.ctx, scroll); !slices.Equal(after, position) {
		t.Errorf("scroll after switching to Chinese = %v, want %v", after, position)
	}
	p.click(t, `#language button[lang="en"]`)
	if after := replayEval[[]int](t, p.ctx, scroll); !slices.Equal(after, position) {
		t.Errorf("scroll after switching back = %v, want %v", after, position)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

type axisLabel struct {
	Text  string  `json:"text"`
	Left  float64 `json:"left"`
	Right float64 `json:"right"`
}

const axisLabelsScript = `(() => {
  const track = document.querySelector("#timeline .rp-axis-track").getBoundingClientRect();
  const labels = Array.from(document.querySelectorAll("#timeline .rp-axis-tick"), (node) => {
    const box = node.getBoundingClientRect();
    return { text: node.textContent, left: box.left, right: box.right };
  }).filter((label) => label.right > label.left);
  return { track: { text: "", left: track.left, right: track.right }, labels };
})()`

const sidewaysOverflowScript = `document.documentElement.scrollWidth - window.innerWidth`

// TestReplayPlayerWidths checks that the player on the sample day has no
// sideways overflow at 1440, 820 and 360 pixels, and that at 1440 pixels,
// wider than 1080, the page is as high as the viewport. At 360 pixels in
// Chinese it also checks that a refused first read and a refused re-read do
// not widen the page, and that over the 31 days of the stress data the date
// labels of the axis neither overlap one another nor run past the axis.
func TestReplayPlayerWidths(t *testing.T) {
	t.Parallel()
	p := openPlayer(t, replaySampleDoc())
	playerSeek(t, p, 14, 57)
	if height := replayEval[[]float64](t, p.ctx, `[document.documentElement.scrollHeight, window.innerHeight]`); height[0] != height[1] {
		t.Errorf("page height with a few entries at 1440px = %.0f, want the viewport's %.0f", height[0], height[1])
	}
	for _, width := range []int64{1440, 820, 360} {
		playerViewport(t, p, width, 900)
		if overflow := replayEval[float64](t, p.ctx, sidewaysOverflowScript); overflow > 0 {
			t.Errorf("at %dpx: %.0fpx sideways overflow", width, overflow)
		}
	}
	p.assertClean(t)

	refusal := map[string]any{"type": "urn:devflow:internal", "detail": "Internal service error; the ledger was not changed"}
	narrow := openReplayPage(t, "/replay/?project="+url.QueryEscape(replayStressProject), withReplayLocale("zh"))
	playerViewport(t, narrow, 360, 900)
	narrow.api.Expect(t, "/api/v1/replay").JSON(t, http.StatusInternalServerError, refusal)
	narrow.waitState(t, "error")
	if overflow := replayEval[float64](t, narrow.ctx, sidewaysOverflowScript); overflow > 0 {
		t.Errorf("at 360px after a refused first read: %.0fpx sideways overflow", overflow)
	}
	narrow.click(t, "#reload")
	replayAnswerOne(t, narrow, replayStressDoc())
	axis := replayEval[struct {
		Track  axisLabel   `json:"track"`
		Labels []axisLabel `json:"labels"`
	}](t, narrow.ctx, axisLabelsScript)
	if len(axis.Labels) == 0 {
		t.Errorf("at 360px over 31 days: no date label on the axis")
	}
	slices.SortFunc(axis.Labels, func(a, b axisLabel) int { return cmp.Compare(a.Left, b.Left) })
	for i := 1; i < len(axis.Labels); i++ {
		if prev, next := axis.Labels[i-1], axis.Labels[i]; prev.Right > next.Left+0.5 {
			t.Errorf("at 360px over 31 days: axis labels %q and %q overlap by %.0fpx", prev.Text, next.Text, prev.Right-next.Left)
		}
	}
	for _, label := range axis.Labels {
		if label.Left < axis.Track.Left-0.5 || label.Right > axis.Track.Right+0.5 {
			t.Errorf("at 360px over 31 days: axis label %q spans %.0f to %.0f, outside the axis from %.0f to %.0f", label.Text, label.Left, label.Right, axis.Track.Left, axis.Track.Right)
		}
	}
	narrow.click(t, "#reload")
	narrow.api.Expect(t, "/api/v1/replay").JSON(t, http.StatusInternalServerError, refusal)
	narrow.waitState(t, "stale")
	if overflow := replayEval[float64](t, narrow.ctx, sidewaysOverflowScript); overflow > 0 {
		t.Errorf("at 360px after a refused re-read: %.0fpx sideways overflow", overflow)
	}
	narrow.api.Quiet(t)
	narrow.assertClean(t)
}

// transportBoxScript reads the playback bar: the width left for its children,
// the column gap, the bar's height and the vertical extent and width of every
// child.
const transportBoxScript = `(() => {
  const bar = document.getElementById("transport");
  const style = getComputedStyle(bar);
  return {
    content: bar.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight),
    gap: parseFloat(style.columnGap),
    height: bar.getBoundingClientRect().height,
    children: Array.from(bar.children).map((node) => {
      const box = node.getBoundingClientRect();
      return {top: box.top, bottom: box.bottom, width: box.width};
    }),
  };
})()`

// filterPlaceholderScript sets the unit filter's value to its placeholder for
// a moment and reads how wide the text is against the box, once the fonts are
// loaded.
const filterPlaceholderScript = `(async () => {
  await document.fonts.ready;
  const filter = document.getElementById("rp-unit-filter");
  const value = filter.value;
  filter.value = filter.placeholder;
  const sizes = {scroll: filter.scrollWidth, client: filter.clientWidth};
  filter.value = value;
  return sizes;
})()`

// TestReplayPlayerTransportOneRow checks that at 1600 pixels, where the
// content is 1552 pixels wide, every control of the playback bar, the zoom
// group included, sits on one row in English and in Chinese, with at least
// 16 pixels to spare, and that the unit filter still shows its whole
// placeholder.
func TestReplayPlayerTransportOneRow(t *testing.T) {
	t.Parallel()
	en := openPlayer(t, replaySampleDoc())
	playerViewport(t, en, 1600, 900)
	zh := openReplayPage(t, "/replay/?project="+url.QueryEscape(replaySampleProject), withReplayLocale("zh"))
	playerViewport(t, zh, 1600, 900)
	replayAnswerOne(t, zh, replaySampleDoc())
	for _, page := range []struct {
		name string
		p    *replayPage
	}{{"English", en}, {"Chinese", zh}} {
		bar := replayEval[struct {
			Content  float64 `json:"content"`
			Gap      float64 `json:"gap"`
			Height   float64 `json:"height"`
			Children []struct {
				Top    float64 `json:"top"`
				Bottom float64 `json:"bottom"`
				Width  float64 `json:"width"`
			} `json:"children"`
		}](t, page.p.ctx, transportBoxScript)
		if len(bar.Children) != 6 {
			t.Fatalf("%s: playback bar has %d controls, want 6", page.name, len(bar.Children))
		}
		used := bar.Gap * float64(len(bar.Children)-1)
		for _, child := range bar.Children {
			used += child.Width
		}
		margin := bar.Content - used
		t.Logf("%s at 1600px: content %.1fpx, controls and gaps %.1fpx, margin %.1fpx, bar height %.1fpx", page.name, bar.Content, used, margin, bar.Height)
		wrapped := false
		for i, lower := range bar.Children {
			for j, upper := range bar.Children {
				if !wrapped && lower.Top >= upper.Bottom {
					wrapped = true
					t.Errorf("%s: control %d of 6 wrapped to a second row, below control %d (the last is the zoom group; margin %.1fpx)", page.name, i+1, j+1, margin)
				}
			}
		}
		if bar.Height > 60 {
			t.Errorf("%s: playback bar is %.0fpx high, want one row of at most 60px", page.name, bar.Height)
		}
		if margin < 16 {
			t.Errorf("%s: controls leave %.1fpx of the %.0fpx content width, want at least 16px", page.name, margin, bar.Content)
		}
		filter := replayEval[struct {
			Scroll float64 `json:"scroll"`
			Client float64 `json:"client"`
		}](t, page.p.ctx, filterPlaceholderScript)
		if filter.Scroll > filter.Client {
			t.Errorf("%s: unit filter placeholder is cut off: scrollWidth %.0fpx is wider than clientWidth %.0fpx", page.name, filter.Scroll, filter.Client)
		}
		page.p.assertClean(t)
	}
}

// replayParseHook counts, in window.__parses, how often Date.parse reads each
// timestamp, the parser every time of the response goes through.
const replayParseHook = `(() => {
  const parse = Date.parse;
  const counts = new Map();
  window.__parses = counts;
  Date.parse = function (value) {
    if (typeof value === "string" && value.length >= 20 && value.charCodeAt(4) === 45 && value.charCodeAt(10) === 84) {
      counts.set(value, (counts.get(value) || 0) + 1);
    }
    return parse.call(Date, value);
  };
  return true;
})()`

// replayRenderProbe counts renders in window.__renders: passes is how many
// times the page added or removed rows (timeline rows, log entries and
// telemetry records) in one go, timeline and log how many such changes each
// region took, and discarded how many rows it built and removed again since
// the count was reset, which a second render of the same rows does.
const replayRenderProbe = `(() => {
  const rows = ".rp-row, .rp-entry, .rp-records > li";
  const holds = (node) => node.nodeType === 1 && (node.matches(rows) || node.querySelector(rows) !== null);
  const probe = { passes: 0, timeline: 0, log: 0, discarded: 0, added: new WeakSet() };
  window.__renders = probe;
  new MutationObserver((records) => {
    let counted = false;
    for (const record of records) {
      const removed = Array.from(record.removedNodes).filter(holds);
      const added = Array.from(record.addedNodes).filter(holds);
      if (removed.length === 0 && added.length === 0) continue;
      counted = true;
      for (const node of removed) {
        if (probe.added.has(node)) probe.discarded += 1;
      }
      for (const node of added) probe.added.add(node);
      if (record.target.closest("#timeline")) probe.timeline += 1;
      if (record.target.closest("#log")) probe.log += 1;
    }
    if (counted) probe.passes += 1;
  }).observe(document.getElementById("content"), { childList: true, subtree: true });
  return true;
})()`

type replayRenders struct {
	Passes    int `json:"passes"`
	Timeline  int `json:"timeline"`
	Log       int `json:"log"`
	Discarded int `json:"discarded"`
}

const replaySettle = `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`

// replayRendersOf runs do and returns the renders it caused once the page
// has drawn two frames.
func replayRendersOf(t *testing.T, p *replayPage, do func()) replayRenders {
	t.Helper()
	replayEval[bool](t, p.ctx, `(Object.assign(window.__renders, { passes: 0, timeline: 0, log: 0, discarded: 0, added: new WeakSet() }), true)`)
	do()
	replayEval[bool](t, p.ctx, replaySettle)
	return replayEval[replayRenders](t, p.ctx, `(({ passes, timeline, log, discarded }) => ({ passes, timeline, log, discarded }))(window.__renders)`)
}

// replayStamps counts each timestamp string in value, a decoded JSON value.
func replayStamps(value any, counts map[string]int) {
	switch v := value.(type) {
	case map[string]any:
		for _, entry := range v {
			replayStamps(entry, counts)
		}
	case []any:
		for _, entry := range v {
			replayStamps(entry, counts)
		}
	case []map[string]any:
		for _, entry := range v {
			replayStamps(entry, counts)
		}
	case string:
		if len(v) >= 20 && v[4] == '-' && v[10] == 'T' {
			counts[v]++
		}
	}
}

// replayEventStamps returns the times of the events of doc.
func replayEventStamps(doc map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, raw := range doc["events"].([]any) {
		event := raw.(map[string]any)
		for _, key := range []string{"at", "occurred_at", "display_at"} {
			if value, ok := event[key].(string); ok && value != "" {
				out[value] = true
			}
		}
	}
	for _, key := range []string{"from", "to", "now", "raw_since"} {
		if value, ok := doc[key].(string); ok {
			delete(out, value)
		}
	}
	return out
}

// replayEventParses returns how often the page parsed the event times so far.
func replayEventParses(t *testing.T, p *replayPage, events map[string]bool) (map[string]int, int) {
	t.Helper()
	all := replayEval[map[string]int](t, p.ctx, `Object.fromEntries(window.__parses)`)
	parses := map[string]int{}
	total := 0
	for stamp, n := range all {
		if events[stamp] {
			parses[stamp] = n
			total += n
		}
	}
	return parses, total
}

const replayStressCountsScript = `(() => {
  const unitsGroup = Array.from(document.querySelectorAll("#timeline .rp-group:not(.rp-quiet)"))[1];
  const quiet = document.querySelector("#timeline .rp-quiet");
  return {
    units: unitsGroup ? unitsGroup.parentElement.querySelectorAll(".rp-unit").length : 0,
    quiet: quiet ? quiet.parentElement.querySelectorAll(".rp-unit").length : -1,
    sessions: document.querySelectorAll("#timeline .rp-session").length,
    density: Math.max(0, ...Array.from(document.querySelectorAll("#timeline .rp-mark-track"), (track) => track.querySelectorAll(".rp-density").length)),
    marks: document.querySelectorAll("#timeline .rp-mark-track .rp-tick, #timeline .rp-mark-track .rp-diamond").length,
    entries: document.querySelectorAll("#log .rp-entry").length,
    earlier: document.querySelector("#log .rp-earlier") && !document.querySelector("#log .rp-earlier").hidden ? 1 : 0,
    height: document.documentElement.scrollHeight,
  };
})()`

// replayKeepEntries remembers the log's entry nodes; replayEntriesReplaced
// counts the entries still listed whose node has been replaced since.
const (
	replayKeepEntries     = `(window.__kept = new Map(Array.from(document.querySelectorAll("#log .rp-entry"), (node) => [node.dataset.key, node])), true)`
	replayEntriesReplaced = `Array.from(document.querySelectorAll("#log .rp-entry")).filter((node) => window.__kept.has(node.dataset.key) && window.__kept.get(node.dataset.key) !== node).length`
	replayPlayheadState   = `[document.querySelector("#timeline .rp-playhead").style.getPropertyValue("--x"), Array.from(document.querySelectorAll("#timeline .rp-state, #timeline .rp-phase-now"), (node) => node.textContent).join("|")]`
)

// TestReplayPlayerStress checks the player on stress data the size the
// requirements name (31 days, 30 sessions, 600 units worked on, about 14,000
// events) with deterministic measures only; the time it takes is measured by
// make perf. At most the first page of rows is drawn, marks as density, the
// page keeps its height, each event time is parsed once, an expand, a page,
// a change of filter or of language renders once, and dragging the
// playhead, zooming and playing redraw no row: they move the playhead and
// rewrite the texts at the heads of the rows.
func TestReplayPlayerStress(t *testing.T) {
	t.Parallel()
	doc := replayStressDoc()
	stamps := map[string]int{}
	replayStamps(doc, stamps)
	events := replayEventStamps(doc)
	p := openReplayPage(t, "/replay/?project="+url.QueryEscape(replayStressProject))
	playerViewport(t, p, 1440, 900)
	req := p.api.Expect(t, "/api/v1/replay")
	replayEval[bool](t, p.ctx, replayParseHook)
	req.JSON(t, http.StatusOK, doc)
	p.waitState(t, "ok")
	replayEval[bool](t, p.ctx, replaySettle)

	parses, loaded := replayEventParses(t, p, events)
	if loaded == 0 {
		t.Fatal("no event time was parsed through Date.parse")
	}
	for stamp, n := range parses {
		if n > stamps[stamp] {
			t.Errorf("event time %s parsed %d times, it occurs %d times in the response", stamp, n, stamps[stamp])
		}
	}

	type stressCounts struct {
		Units    int `json:"units"`
		Quiet    int `json:"quiet"`
		Sessions int `json:"sessions"`
		Density  int `json:"density"`
		Marks    int `json:"marks"`
		Entries  int `json:"entries"`
		Earlier  int `json:"earlier"`
		Height   int `json:"height"`
	}
	counts := func() stressCounts {
		t.Helper()
		return replayEval[stressCounts](t, p.ctx, replayStressCountsScript)
	}
	if got := counts(); got.Units != 60 || got.Quiet != 0 || got.Sessions != 6 || got.Density == 0 || got.Density > 160 || got.Marks != 0 || got.Entries != 0 || got.Height != 900 {
		t.Errorf("stress layout = %+v, want 60 lanes, the group closed, 6 sessions, at most 160 density bars and no single marks, no entry yet and a 900px page", got)
	}

	replayEval[bool](t, p.ctx, replayRenderProbe)
	moved := func(what string, do func()) {
		t.Helper()
		before := replayEval[[]string](t, p.ctx, replayPlayheadState)
		replayEval[bool](t, p.ctx, replayKeepEntries)
		got := replayRendersOf(t, p, do)
		after := replayEval[[]string](t, p.ctx, replayPlayheadState)
		if got.Timeline != 0 {
			t.Errorf("%s redrew timeline rows %d times, want none", what, got.Timeline)
		}
		if replaced := replayEval[int](t, p.ctx, replayEntriesReplaced); replaced != 0 {
			t.Errorf("%s replaced %d log entries that stayed listed, want none", what, replaced)
		}
		if after[0] == before[0] || after[1] == before[1] {
			t.Errorf("%s: playhead %q -> %q, labels changed %v, want both to follow the playhead", what, before[0], after[0], after[1] != before[1])
		}
	}
	axis := replayEval[[]float64](t, p.ctx, `(() => {
		const overlay = document.querySelector("#timeline .rp-overlay").getBoundingClientRect();
		const axis = document.querySelector("#timeline .rp-axis-track").getBoundingClientRect();
		return [overlay.left, overlay.width, axis.top + 20];
	})()`)
	moved("dragging the playhead", func() {
		steps := []chromedp.Action[chromedp.Void]{chromedp.MouseEvent(chromedp.MousePressed, axis[0]+axis[1]*0.1, axis[2], chromedp.ButtonLeft, chromedp.ClickCount(1))}
		for i := 1; i <= 20; i++ {
			steps = append(steps, chromedp.MouseEvent(chromedp.MouseMoved, axis[0]+axis[1]*(0.1+0.04*float64(i)), axis[2], chromedp.ButtonLeft))
		}
		steps = append(steps, chromedp.MouseEvent(chromedp.MouseReleased, axis[0]+axis[1]*0.9, axis[2], chromedp.ButtonLeft, chromedp.ClickCount(1)))
		if err := chromedp.Do(p.ctx, steps...); err != nil {
			t.Fatalf("drag the playhead: %v", err)
		}
	})
	if got := replayRendersOf(t, p, func() {
		for i := 0; i < 3; i++ {
			p.click(t, `#transport button[aria-label="Zoom in"]`)
		}
		for i := 0; i < 3; i++ {
			p.click(t, `#transport button[aria-label="Zoom out"]`)
		}
	}); got.Timeline != 0 {
		t.Errorf("zooming redrew timeline rows %d times, want none", got.Timeline)
	}
	p.key(t, kb.Home)
	p.click(t, "#transport .segmented .seg:last-child")
	moved("playing", func() {
		p.click(t, "#rp-play")
		replayEval[bool](t, p.ctx, `(async () => {
			const timers = globalThis[Symbol.for("devflow.testkit.browser.timers")];
			for (let i = 0; i < 400; i++) {
				await timers.advance(16);
			}
			return true;
		})()`)
		p.click(t, "#rp-play")
	})

	once := func(what string, do func()) {
		t.Helper()
		if got := replayRendersOf(t, p, do); got.Passes != 1 || got.Discarded != 0 {
			t.Errorf("%s rendered %d times (timeline %d, log %d changes) and threw away %d rows it built, want one render", what, got.Passes, got.Timeline, got.Log, got.Discarded)
		}
	}
	once("showing all sessions", func() { p.click(t, "#timeline .rp-inline-toggle") })
	once("a page of unit lanes", func() { p.click(t, "#timeline .rp-rows .pager-more") })
	once("opening the group without a work phase", func() { p.click(t, "#timeline .rp-quiet-toggle") })
	once("a page of that group", func() { p.click(t, "#timeline .rp-quiet ~ .pager .pager-more") })
	if got := counts(); got.Sessions != 30 || got.Units != 120 || got.Quiet != 120 {
		t.Errorf("after showing more = %+v, want 30 sessions, 120 lanes and 120 in the group", got)
	}
	replayEval[bool](t, p.ctx, `(document.getElementById("rp-unit-filter").focus(), true)`)
	once("typing in the unit filter", func() { p.key(t, "9") })
	if got := counts(); got.Units > 60 || got.Quiet > 60 || got.Quiet < 0 {
		t.Errorf("after a change of filter = %+v, want both lists back on their first page and the group still open", got)
	}
	once("turning At the playhead on", func() { p.click(t, "#rp-at-playhead") })
	if got := counts(); got.Quiet != -1 {
		t.Errorf("group with At the playhead on = %d units, want the group gone", got.Quiet)
	}
	once("turning At the playhead off", func() { p.click(t, "#rp-at-playhead") })
	replayEval[bool](t, p.ctx, `(document.getElementById("rp-unit-filter").focus(), true)`)
	once("clearing the unit filter", func() { p.key(t, kb.Backspace) })

	replayEval[bool](t, p.ctx, `(document.querySelector('#timeline [role="slider"]').focus(), true)`)
	p.key(t, kb.End)
	if got := counts(); got.Entries != 120 || got.Earlier != 1 {
		t.Errorf("log at the end = %+v, want 120 entries and earlier ones on request", got)
	}
	once("showing earlier entries", func() { p.click(t, "#log .rp-earlier") })
	if got := counts(); got.Entries != 240 {
		t.Errorf("log after showing earlier entries = %+v, want 240 entries", got)
	}
	once("a kind switch of the log", func() { p.click(t, `#log .rp-chip[data-kind="anomaly"]`) })
	once("switching to Chinese", func() { p.click(t, `#language button[lang="zh-CN"]`) })
	once("switching back to English", func() { p.click(t, `#language button[lang="en"]`) })
	if got := counts(); got.Sessions != 30 || got.Units != 60 || got.Quiet != 60 {
		t.Errorf("after the language switches = %+v, want the view kept", got)
	}

	if _, total := replayEventParses(t, p, events); total != loaded {
		t.Errorf("event times parsed %d times after loading and %d after using the page, want no parse after loading", loaded, total)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayPlayerFilterPlaceholderNarrow checks that at 1080 pixels, the
// widest viewport of the narrow-window rule, the unit filter shows its whole
// placeholder in English and in Chinese. The placeholder is measured as the
// value of the field, because a value puts the clear button where an empty
// field reserves room for it.
func TestReplayPlayerFilterPlaceholderNarrow(t *testing.T) {
	t.Parallel()
	const width = 1080
	const measure = `(async () => {
  await document.fonts.ready;
  const input = document.getElementById("rp-unit-filter");
  input.value = input.placeholder;
  const result = { placeholder: input.placeholder, scroll: input.scrollWidth, client: input.clientWidth };
  input.value = "";
  return result;
})()`
	for _, language := range []struct {
		name string
		opts []replayPageOption
	}{
		{"en", nil},
		{"zh", []replayPageOption{withReplayLocale("zh")}},
	} {
		p := openPlayer(t, replaySampleDoc(), language.opts...)
		playerViewport(t, p, width, 900)
		got := replayEval[struct {
			Placeholder string `json:"placeholder"`
			Scroll      int    `json:"scroll"`
			Client      int    `json:"client"`
		}](t, p.ctx, measure)
		if got.Scroll > got.Client {
			t.Errorf("language %s at %dpx: placeholder %q needs %dpx but the filter shows %dpx (scrollWidth > clientWidth)", language.name, width, got.Placeholder, got.Scroll, got.Client)
		}
		p.assertClean(t)
	}
}
