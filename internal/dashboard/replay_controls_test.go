package dashboard

import (
	"context"
	"slices"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// replayControlsMount defines r.render(overrides), which draws the bars for
// a view snapshot of the region model with overrides applied, creating the
// controls on first use.
const replayControlsMount = `
  r.render = (overrides) => {
    if (!r.controls) {
      r.controls = r.timeline.createControls(
        { range: document.getElementById("range"), transport: document.getElementById("transport") },
        { actions: r.actions },
      );
    }
    const base = {
      project: "example/app", from: "", to: "", model: r.data, status: "ok", loading: false,
      time: r.data ? r.data.from : NaN, playing: false, speed: 3, zoom: 1,
      unitFilter: { text: "", atPlayhead: false }, pinned: "", now: r.data ? r.data.now : Date.now(),
    };
    r.lastView = Object.freeze(Object.assign(base, overrides || {}));
    r.controls.render(r.lastView);
    return true;
  };
  return true;`

type rangeBar struct {
	Presets []string `json:"presets"`
	Group   string   `json:"group"`
	Labels  []string `json:"labels"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	FromMax string   `json:"fromMax"`
	ToMax   string   `json:"toMax"`
	Apply   string   `json:"apply"`
	Note    string   `json:"note"`
}

const rangeBarScript = `
  const range = document.getElementById("range");
  const from = range.querySelector("#range-from");
  const to = range.querySelector("#range-to");
  return {
    presets: Array.from(range.querySelectorAll(".segmented .seg")).map((node) => node.textContent + "|" + node.getAttribute("aria-pressed")),
    group: range.querySelector(".segmented").getAttribute("aria-label"),
    labels: Array.from(range.querySelectorAll("label.rp-field")).map((node) => node.textContent.trim() + "|" + node.getAttribute("for")),
    from: from.value, to: to.value, fromMax: from.max, toMax: to.max,
    apply: range.querySelector("button.tool").textContent.trim(),
    note: range.querySelector(".rp-range-note").textContent,
  };`

func openReplayControls(t *testing.T, doc map[string]any, opts ...replayRegionOption) context.Context {
	t.Helper()
	ctx := openReplayRegion(t, doc, replaySampleProject, opts...)
	if !regionRun[bool](t, ctx, nil, replayControlsMount) {
		t.Fatal("install the controls harness")
	}
	return ctx
}

// TestReplayControlsRangeBar checks the time range bar: the quick ranges
// computed from the browser's clock, the date and time fields in the local
// zone, applying a range with only the end changed, edits kept across
// renders, and the address's range kept when no replay could be read.
func TestReplayControlsRangeBar(t *testing.T) {
	t.Parallel()
	ctx := openReplayControls(t, replaySampleDoc(), withRegionTimezone("Asia/Shanghai"))
	regionRun[bool](t, ctx, nil, `Date.now = () => Date.parse("2026-12-18T04:00:00Z"); return r.render();`)
	bar := regionRun[rangeBar](t, ctx, nil, rangeBarScript)
	if want := []string{"Last day|false", "Last 7 days|false", "Last 31 days|false"}; !slices.Equal(bar.Presets, want) || bar.Group != "Quick ranges" {
		t.Errorf("quick ranges = %q (%q), want %q", bar.Presets, bar.Group, want)
	}
	if want := []string{"From|range-from", "To|range-to"}; !slices.Equal(bar.Labels, want) {
		t.Errorf("field labels = %q, want %q", bar.Labels, want)
	}
	if bar.From != "2026-12-17T18:00" || bar.To != "2026-12-18T02:00" || bar.FromMax != "2026-12-18T12:00" || bar.ToMax != "2026-12-18T12:01" {
		t.Errorf("fields = %+v, want the range in local time", bar)
	}
	if bar.Apply != "Apply" || bar.Note != "8h, times in your local zone, at most 31 days" {
		t.Errorf("apply %q note %q", bar.Apply, bar.Note)
	}

	regionRun[bool](t, ctx, nil, `Date.now = () => Date.parse("2026-12-19T04:00:00.250Z"); document.querySelectorAll("#range .segmented .seg")[1].click(); return true;`)
	calls := regionCalls(t, ctx)
	want := map[string]any{"from": "2026-12-12T04:00:00.250Z", "to": "2026-12-19T04:00:00.250Z"}
	if len(calls) != 1 || calls[0][0] != "selectRange" || !jsonEqual(calls[0][1], want) {
		t.Errorf("Last 7 days: %v, want %v", calls, want)
	}

	regionRun[bool](t, ctx, nil, `
		const to = document.getElementById("range-to");
		to.focus();
		to.value = "2026-12-18T03:30";
		to.dispatchEvent(new Event("input", { bubbles: true }));
		r.render({ zoom: 2 });
		return true;`)
	bar = regionRun[rangeBar](t, ctx, nil, rangeBarScript)
	if bar.To != "2026-12-18T03:30" || bar.From != "2026-12-17T18:00" {
		t.Errorf("fields after a render = %q..%q, want the edit kept", bar.From, bar.To)
	}
	if focused := regionRun[string](t, ctx, nil, `return document.activeElement.id;`); focused != "range-to" {
		t.Errorf("focus after a render = %q, want range-to", focused)
	}
	regionRun[bool](t, ctx, nil, `document.querySelector("#range button.tool").click(); return true;`)
	calls = regionCalls(t, ctx)
	want = map[string]any{"from": "2026-12-17T10:00:00.000Z", "to": "2026-12-17T19:30:00.000Z"}
	if len(calls) != 1 || !jsonEqual(calls[0][1], want) {
		t.Errorf("Apply with only the end changed: %v, want %v", calls, want)
	}
	regionRun[bool](t, ctx, nil, `document.getElementById("range-from").value = ""; document.querySelector("#range button.tool").click(); return true;`)
	if calls := regionCalls(t, ctx); len(calls) != 0 {
		t.Errorf("Apply with an empty field: %v, want nothing", calls)
	}

	regionRun[bool](t, ctx, nil, `
		const day = 86400000;
		const now = Date.parse("2026-12-19T04:00:00Z");
		return r.render({ model: { from: now - 7 * day - 30000, to: now - 30000, now, traces: [] }, now });`)
	bar = regionRun[rangeBar](t, ctx, nil, rangeBarScript)
	if !slices.Equal(bar.Presets, []string{"Last day|false", "Last 7 days|true", "Last 31 days|false"}) || bar.Note != "7d, times in your local zone, at most 31 days" {
		t.Errorf("a replay of the last seven days: %q, %q", bar.Presets, bar.Note)
	}

	regionRun[bool](t, ctx, nil, `return r.render({ model: null, status: "invalid", time: NaN, from: "2026-11-01T00:00:00Z", to: "2026-12-17T00:00:00Z", now: Date.now() });`)
	bar = regionRun[rangeBar](t, ctx, nil, rangeBarScript)
	if bar.From != "2026-11-01T08:00" || bar.To != "2026-12-17T08:00" || bar.Note != "46d, times in your local zone, at most 31 days" {
		t.Errorf("fields without a replay = %+v, want the address's range", bar)
	}
	regionClean(t, ctx)
}

type transportBar struct {
	Buttons  []string `json:"buttons"`
	Group    string   `json:"group"`
	PlayIcon string   `json:"playIcon"`
	Speeds   []string `json:"speeds"`
	Clock    string   `json:"clock"`
	Counts   []string `json:"counts"`
	Filter   string   `json:"filter"`
	Holder   string   `json:"holder"`
	Chip     string   `json:"chip"`
	Zoom     []string `json:"zoom"`
	Groups   []string `json:"groups"`
}

const transportBarScript = `
  const bar = document.getElementById("transport");
  const textOf = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
  const chip = bar.querySelector("#rp-at-playhead");
  return {
    buttons: ["#rp-prev", "#rp-play", "#rp-next"].map((id) => { const node = bar.querySelector(id); return textOf(node) + "|" + node.getAttribute("title") + "|" + (node.getAttribute("aria-pressed") || ""); }),
    group: bar.querySelector(".tool-group").getAttribute("aria-label"),
    playIcon: bar.querySelector("#rp-play svg").getAttribute("class"),
    speeds: Array.from(bar.querySelectorAll(".segmented .seg")).map((node) => textOf(node) + "|" + node.getAttribute("aria-pressed") + "|" + node.getAttribute("title")),
    clock: textOf(bar.querySelector("#rp-clock")),
    counts: Array.from(bar.querySelectorAll("#rp-counts .rp-count")).map((node) => node.dataset.phase + "|" + textOf(node)),
    filter: bar.querySelector("#rp-unit-filter").value,
    holder: bar.querySelector("#rp-unit-filter").placeholder + "|" + bar.querySelector("#rp-unit-filter").getAttribute("aria-label"),
    chip: textOf(chip) + "|" + chip.getAttribute("aria-pressed") + "|" + chip.getAttribute("title"),
    zoom: Array.from(bar.querySelectorAll(".rp-zoom > *")).map((node) => textOf(node) + "|" + (node.getAttribute("aria-label") || "") + "|" + (node.getAttribute("aria-disabled") || "")),
    groups: Array.from(bar.querySelectorAll("[role=group]")).map((node) => node.getAttribute("aria-label")),
  };`

// TestReplayControlsTransport checks the playback bar: previous, play and
// next, the speeds, the clock and the three counts, the unit filter and the
// playhead filter, and zoom, each wired to its action.
func TestReplayControlsTransport(t *testing.T) {
	t.Parallel()
	ctx := openReplayControls(t, replaySampleDoc())
	regionRun[bool](t, ctx, nil, `return r.render();`)
	bar := regionRun[transportBar](t, ctx, nil, transportBarScript)
	wantButtons := []string{"Previous|Previous entry (Page Up)|", "Play|Play or pause (Space)|", "Next|Next entry (Page Down)|"}
	if !slices.Equal(bar.Buttons, wantButtons) || bar.PlayIcon != "icon icon-play" {
		t.Errorf("playback buttons = %q (%q), want %q", bar.Buttons, bar.PlayIcon, wantButtons)
	}
	wantSpeeds := []string{
		"1m/s|false|1 minute of replay per second", "3m/s|true|3 minutes of replay per second",
		"10m/s|false|10 minutes of replay per second", "60m/s|false|60 minutes of replay per second",
	}
	if !slices.Equal(bar.Speeds, wantSpeeds) {
		t.Errorf("speeds = %q, want %q", bar.Speeds, wantSpeeds)
	}
	if bar.Clock != "2026-12-17 10:00:00" {
		t.Errorf("clock = %q", bar.Clock)
	}
	wantCounts := []string{"in-progress|In progress 2", "review|Waiting for review 0", "approved|Approved, waiting to land 0"}
	if !slices.Equal(bar.Counts, wantCounts) {
		t.Errorf("counts = %q, want %q", bar.Counts, wantCounts)
	}
	if bar.Filter != "" || bar.Holder != "Filter units by number or title|Filter units by number or title" ||
		bar.Chip != "At the playhead|false|Only units in progress, in review or approved at the playhead" {
		t.Errorf("unit tools: %q %q %q", bar.Filter, bar.Holder, bar.Chip)
	}
	if want := []string{"−|Zoom out|true", "1×||", "+|Zoom in|"}; !slices.Equal(bar.Zoom, want) {
		t.Errorf("zoom = %q, want %q", bar.Zoom, want)
	}
	if want := []string{"Playback", "Replay speed", "Zoom"}; !slices.Equal(bar.Groups, want) {
		t.Errorf("groups = %q, want %q", bar.Groups, want)
	}

	clicks := []struct {
		selector string
		want     []any
	}{
		{"#rp-prev", []any{"step", float64(-1)}},
		{"#rp-play", []any{"toggle"}},
		{"#rp-next", []any{"step", float64(1)}},
		{"#transport .segmented .seg:nth-child(3)", []any{"setSpeed", float64(10)}},
		{"#rp-at-playhead", []any{"setUnitFilter", map[string]any{"atPlayhead": true}}},
		{"#transport .rp-zoom .tool:last-child", []any{"setZoom", float64(2)}},
		{"#transport .rp-zoom .tool:first-child", nil},
	}
	for _, click := range clicks {
		regionRun[bool](t, ctx, map[string]any{"selector": click.selector}, `document.querySelector(input.selector).click(); return true;`)
		calls := regionCalls(t, ctx)
		if click.want == nil {
			if len(calls) != 0 {
				t.Errorf("%s: %v, want nothing at the smallest zoom", click.selector, calls)
			}
			continue
		}
		if len(calls) != 1 || !jsonEqual(calls[0], click.want) {
			t.Errorf("%s: %v, want %v", click.selector, calls, click.want)
		}
	}

	regionRun[bool](t, ctx, nil, `return r.render({ playing: true, speed: 60, zoom: 32, unitFilter: { text: "chart", atPlayhead: true } });`)
	bar = regionRun[transportBar](t, ctx, nil, transportBarScript)
	if bar.Buttons[1] != "Pause|Play or pause (Space)|" || bar.PlayIcon != "icon icon-pause" || bar.Speeds[3] != "60m/s|true|60 minutes of replay per second" {
		t.Errorf("while playing: %q %q %q", bar.Buttons[1], bar.PlayIcon, bar.Speeds[3])
	}
	if bar.Filter != "chart" || bar.Chip != "At the playhead|true|Only units in progress, in review or approved at the playhead" {
		t.Errorf("filters: %q %q", bar.Filter, bar.Chip)
	}
	if want := []string{"−|Zoom out|", "32×||", "+|Zoom in|true"}; !slices.Equal(bar.Zoom, want) {
		t.Errorf("zoom at 32× = %q, want %q", bar.Zoom, want)
	}
	regionRun[bool](t, ctx, nil, `document.querySelector("#transport .rp-zoom .tool:last-child").click(); return true;`)
	if calls := regionCalls(t, ctx); len(calls) != 0 {
		t.Errorf("zoom in at 32×: %v, want nothing", calls)
	}

	bar = regionRun[transportBar](t, ctx, map[string]any{"time": replaySampleMs(14, 57, 0)}, `r.controls.setTime(input.time);`+transportBarScript)
	if bar.Clock != "2026-12-17 14:57:00" || !slices.Equal(bar.Counts, []string{"in-progress|In progress 2", "review|Waiting for review 1", "approved|Approved, waiting to land 0"}) {
		t.Errorf("at 14:57: clock %q counts %q", bar.Clock, bar.Counts)
	}
	regionRun[bool](t, ctx, nil, `return r.render({ model: null, time: NaN });`)
	if children := regionRun[int](t, ctx, nil, `return document.getElementById("transport").children.length;`); children != 0 {
		t.Errorf("playback bar without a replay has %d children", children)
	}
	if bar := regionRun[transportBar](t, ctx, nil, `r.render({ time: r.data.from });`+transportBarScript); bar.Clock != "2026-12-17 10:00:00" || len(bar.Counts) != 3 {
		t.Errorf("playback bar back with a replay: %+v", bar)
	}
	regionClean(t, ctx)
}

// TestReplayControlsFilterTyping checks that typing in the unit filter
// reports each change and that the renders that follow keep focus and the
// caret where they are.
func TestReplayControlsFilterTyping(t *testing.T) {
	t.Parallel()
	ctx := openReplayControls(t, replaySampleDoc())
	regionRun[bool](t, ctx, nil, `
		r.actions.setUnitFilter = (filter) => {
			r.calls.push(["setUnitFilter", filter]);
			r.render({ unitFilter: Object.assign({}, r.lastView.unitFilter, filter) });
		};
		r.render();
		document.getElementById("rp-unit-filter").focus();
		return true;`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("char")); err != nil {
		t.Fatalf("type: %v", err)
	}
	calls := regionCalls(t, ctx)
	var texts []string
	for _, call := range calls {
		texts = append(texts, call[1].(map[string]any)["text"].(string))
	}
	if !slices.Equal(texts, []string{"c", "ch", "cha", "char"}) {
		t.Errorf("filter changes = %q", texts)
	}
	regionKey(t, ctx, kb.ArrowLeft)
	regionKey(t, ctx, kb.ArrowLeft)
	caret := regionRun[map[string]any](t, ctx, nil, `
		r.render({ speed: 10, unitFilter: r.lastView.unitFilter });
		const field = document.getElementById("rp-unit-filter");
		return { focused: document.activeElement === field, start: field.selectionStart, end: field.selectionEnd, value: field.value };`)
	if caret["focused"] != true || caret["start"] != float64(2) || caret["end"] != float64(2) || caret["value"] != "char" {
		t.Errorf("after a render: %v, want focus and the caret at 2 kept", caret)
	}
	regionClean(t, ctx)
}
