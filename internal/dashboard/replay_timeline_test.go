package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/heapprofiler"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/vislake/speed/pkg/core/coretest"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type timelineRow struct {
	Kind     string `json:"kind"`
	Session  string `json:"session"`
	Unit     string `json:"unit"`
	Name     string `json:"name"`
	Ref      string `json:"ref"`
	Href     string `json:"href"`
	State    string `json:"state"`
	Count    string `json:"count"`
	Toggle   string `json:"toggle"`
	Expanded string `json:"expanded"`
	Dim      string `json:"dim"`
	Selected string `json:"selected"`
}

const timelineRowsScript = `
  const textOf = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
  return Array.from(document.querySelectorAll("#timeline .rp-rows .rp-row")).map((row) => {
    const label = row.querySelector(".rp-label");
    const classes = row.classList;
    const kind = classes.contains("rp-session") ? "session" : classes.contains("rp-unit") ? "unit" : classes.contains("rp-quiet") ? "quiet"
      : classes.contains("rp-group") ? "group" : classes.contains("rp-mark") ? "mark" : "empty";
    const toggle = label.querySelector("button.rp-inline-toggle, button.rp-quiet-toggle");
    const ref = label.querySelector(".ref");
    return {
      kind,
      session: row.dataset.session || "",
      unit: row.dataset.unit || "",
      name: textOf(label.querySelector(".rp-title, .rp-name, strong") || label),
      ref: textOf(ref),
      href: ref ? ref.getAttribute("href") || "" : "",
      state: textOf(label.querySelector(".rp-state, .rp-phase-now")),
      count: textOf(label.querySelector(".count, .muted")),
      toggle: kind === "quiet" ? "" : textOf(toggle),
      expanded: toggle ? toggle.getAttribute("aria-expanded") || "" : "",
      dim: row.dataset.dim || "",
      selected: row.dataset.selected || "",
    };
  });`

func timelineRows(t *testing.T, ctx context.Context) []timelineRow {
	t.Helper()
	return regionRun[[]timelineRow](t, ctx, nil, timelineRowsScript)
}

type timelineMark struct {
	Class string `json:"cls"`
	Kind  string `json:"kind"`
	X     string `json:"x"`
	W     string `json:"w"`
	Text  string `json:"text"`
}

// timelineMarks lists the marks under selector in drawing order.
func timelineMarks(t *testing.T, ctx context.Context, selector string) []timelineMark {
	t.Helper()
	return regionRun[[]timelineMark](t, ctx, map[string]any{"selector": selector}, `
		return Array.from(document.querySelectorAll(input.selector)).map((node) => ({
			cls: node.className,
			kind: node.dataset.kind || node.dataset.phase || node.dataset.event || node.dataset.marker || node.dataset.level || node.dataset.user || "",
			x: node.style.getPropertyValue("--x"),
			w: node.style.getPropertyValue("--w"),
			text: node.textContent.trim(),
		}));`)
}

// sessionsNote reads the explanation beside the sessions group title.
func sessionsNote(t *testing.T, ctx context.Context) string {
	t.Helper()
	return regionRun[string](t, ctx, nil, `return document.querySelector("#timeline .rp-rows .rp-group .rp-group-track .muted").textContent;`)
}

func rowsOfKind(rows []timelineRow, kind string) []timelineRow {
	var out []timelineRow
	for _, row := range rows {
		if row.Kind == kind {
			out = append(out, row)
		}
	}
	return out
}

func unitKeys(rows []timelineRow) []string {
	var keys []string
	for _, row := range rowsOfKind(rows, "unit") {
		keys = append(keys, row.Unit)
	}
	return keys
}

func sessionNames(rows []timelineRow) []string {
	var names []string
	for _, row := range rowsOfKind(rows, "session") {
		names = append(names, row.Session)
	}
	return names
}

// samplePct is the position of hh:mm on the sample range as the timeline
// writes it.
func samplePct(hours, minutes int) string {
	share := float64((hours-10)*60+minutes) / 480 * 100
	return fmt.Sprintf("%.4f", share)
}

// TestReplayTimelineLanes checks the rows of the sample day: sessions ranked
// by activity, the decisions and anomalies rows, unit lanes earliest first
// with their phases, ticks, end markers and work-item dots told apart by
// kind, busy levels 1 to 5, one time axis shared by the rows, the outage band
// and the axis.
func TestReplayTimelineLanes(t *testing.T) {
	t.Parallel()
	doc := replaySampleDoc()
	ctx := openReplayRegion(t, doc, replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	rows := timelineRows(t, ctx)

	var kinds []string
	for _, row := range rows {
		kinds = append(kinds, row.Kind)
	}
	wantKinds := []string{"group", "session", "session", "session", "mark", "mark", "group", "unit", "unit", "unit", "unit", "unit", "unit", "unit", "unit"}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("row kinds = %q, want %q", kinds, wantKinds)
	}
	if got := rows[0]; got.Name != "Sessions" || got.Count != "3" || got.Toggle != "" {
		t.Errorf("sessions group = %+v", got)
	}
	// Model requests and tool calls of the sample day: engineer-2 8,143,
	// engineer-1 7,937, architect-a 1,046.
	if got, want := sessionNames(rows), []string{"engineer-2", "engineer-1", "architect-a"}; !slices.Equal(got, want) {
		t.Errorf("session rows = %q, want by requests and tool calls %q", got, want)
	}
	if rows[4].Name != "Decisions and questions" || rows[4].Count != "3" || rows[5].Name != "Anomalies raised" || rows[5].Count != "4" {
		t.Errorf("mark rows = %+v / %+v", rows[4], rows[5])
	}
	if got := rows[6]; got.Name != "Units" || got.Count != "8" {
		t.Errorf("units group = %+v", got)
	}
	if got, want := unitKeys(rows), []string{"12", "13", "17", "14", "15", "18", "16", "19"}; !slices.Equal(got, want) {
		t.Errorf("unit lanes = %q, want earliest first %q", got, want)
	}
	unit15 := rows[11]
	if unit15.Ref != "#15" || unit15.Href != "https://github.com/example/app/issues/15" || unit15.Name != "Token usage by class" {
		t.Errorf("unit 15 label = %+v", unit15)
	}

	lane := timelineMarks(t, ctx, `#timeline .rp-unit[data-unit="12"] .rp-track > *`)
	var phases, others []string
	for _, mark := range lane {
		switch {
		case strings.Contains(mark.Class, "rp-phase"):
			phases = append(phases, mark.Kind)
		default:
			others = append(others, strings.TrimPrefix(mark.Class, "rp-")+":"+mark.Kind)
		}
	}
	if want := []string{"in-progress", "review", "rework", "review", "approved"}; !slices.Equal(phases, want) {
		t.Errorf("unit 12 phases = %q, want %q", phases, want)
	}
	if want := []string{"work:", "tick:boarded", "marker:landed"}; !slices.Equal(others, want) {
		t.Errorf("unit 12 marks = %q, want %q", others, want)
	}
	unit16 := timelineMarks(t, ctx, `#timeline .rp-unit[data-unit="16"] .rp-track > *`)
	if len(unit16) != 1 || unit16[0].Class != "rp-marker" || unit16[0].Kind != "withdrawn" {
		t.Errorf("unit 16 marks = %+v, want one withdrawn marker", unit16)
	}

	strip := timelineMarks(t, ctx, `#timeline .rp-session-track[data-session="engineer-1"] .rp-strip > *`)
	counts := map[string]int{}
	for _, mark := range strip {
		counts[strings.Fields(mark.Class)[0]+":"+mark.Kind]++
	}
	if counts["rp-fill:waiting"] != 2 || counts["rp-fill:unknown"] != 1 || counts["rp-fill:decision"] != 0 {
		t.Errorf("engineer-1 strip fills = %v, want two waits and the outage", counts)
	}
	busy := 0
	for key, count := range counts {
		if strings.HasPrefix(key, "rp-busy:") {
			level := strings.TrimPrefix(key, "rp-busy:")
			if level < "1" || level > "5" || len(level) != 1 {
				t.Errorf("busy level %q outside 1 to 5", level)
			}
			busy += count
		}
	}
	if busy == 0 {
		t.Error("engineer-1 has no busy segments")
	}
	bars := timelineMarks(t, ctx, `#timeline .rp-session-track[data-session="engineer-1"] .rp-bars > *`)
	if len(bars) != 2 || bars[0].Kind != "waiting" || bars[1].Kind != "waiting" {
		t.Errorf("engineer-1 wait bars = %+v", bars)
	}
	architect := timelineMarks(t, ctx, `#timeline .rp-session-track[data-session="architect-a"] .rp-bars > *`)

	decisions := timelineMarks(t, ctx, `#timeline .rp-row.rp-mark .rp-mark-track > *`)
	var diamonds, ticks []string
	var spans []timelineMark
	for _, mark := range decisions {
		switch mark.Class {
		case "rp-diamond":
			diamonds = append(diamonds, mark.Kind)
		case "rp-span":
			spans = append(spans, mark)
		case "rp-tick":
			ticks = append(ticks, mark.Kind)
		}
	}
	// The rows share one time axis: the question to the user from 12:00 to
	// 12:10 lies at the same place on architect-a's lane and on the decisions
	// row.
	if len(architect) != 1 || architect[0].Kind != "decision" || len(spans) != 1 || spans[0].Kind != "decision" ||
		architect[0].X != samplePct(12, 0) || spans[0].X != architect[0].X || spans[0].W != architect[0].W {
		t.Errorf("question on architect-a's lane %+v and on the decisions row %+v, want both from 12:00 at one place", architect, spans)
	}
	if want := []string{"false", "true"}; !slices.Equal(diamonds, want) {
		t.Errorf("decision diamonds by user = %q, want %q", diamonds, want)
	}
	if want := []string{"anomaly", "anomaly", "anomaly", "anomaly"}; !slices.Equal(ticks, want) {
		t.Errorf("anomaly ticks = %q, want %q", ticks, want)
	}

	gaps := timelineMarks(t, ctx, `#timeline .rp-overlay .rp-gapband`)
	if len(gaps) != 1 || gaps[0].Text != "service not running" {
		t.Errorf("outage bands = %+v", gaps)
	}
	axis := regionRun[map[string]any](t, ctx, nil, `
		const label = document.querySelector("#timeline .rp-axis .rp-label");
		return {
			text: label.textContent.trim(),
			title: label.getAttribute("title"),
			ticks: Array.from(document.querySelectorAll("#timeline .rp-axis-tick")).map((tick) => tick.textContent.trim()),
			hidden: document.querySelector("#timeline .rp-axis-ticks").getAttribute("aria-hidden"),
		};`)
	if axis["text"] != "Dec 17 10:00 – Dec 17 18:00" || axis["title"] != "2026-12-17 10:00:00 UTC+00:00 – 2026-12-17 18:00:00 UTC+00:00" {
		t.Errorf("axis label = %v", axis)
	}
	if fmt.Sprint(axis["ticks"]) != "[10:00 12:00 14:00 16:00 18:00]" || axis["hidden"] != "true" {
		t.Errorf("axis ticks = %v hidden %v", axis["ticks"], axis["hidden"])
	}
	regionClean(t, ctx)
}

// TestReplayTimelineLabels checks what the row labels say at the playhead:
// the phase or end marker of each unit and each session's state, from
// telemetry, waits, questions to the user and the outage.
func TestReplayTimelineLabels(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replaySampleDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	at := func(hours, minutes, seconds int) map[string]string {
		t.Helper()
		labels := regionRun[map[string]string](t, ctx, map[string]any{"time": replaySampleMs(hours, minutes, seconds)}, `
			r.view.setTime(input.time, { labels: true });
			const out = {};
			for (const row of document.querySelectorAll("#timeline .rp-session")) {
				const state = row.querySelector(".rp-state");
				out[row.dataset.session] = state.textContent + "|" + state.dataset.kind + "|" + (state.getAttribute("aria-disabled") || "");
			}
			for (const row of document.querySelectorAll("#timeline .rp-unit")) {
				const state = row.querySelector(".rp-phase-now");
				out[row.dataset.unit] = state.textContent + "|" + (state.dataset.phase || "");
			}
			return out;`)
		return labels
	}
	got := at(14, 57, 0)
	if got["15"] != "In review|review" || got["13"] != "Implementing|in-progress" || got["12"] != "Landed|landed" || got["19"] != "|" {
		t.Errorf("unit labels at 14:57 = %v", got)
	}
	if got["architect-a"] != "no telemetry|none|true" || got["engineer-1"] != "active|busy|" {
		t.Errorf("session labels at 14:57 = %v", got)
	}
	names := regionRun[[]string](t, ctx, nil, `return Array.from(document.querySelectorAll("#timeline .rp-session .rp-state")).map((node) => node.getAttribute("aria-label"));`)
	if !slices.Contains(names, "engineer-1: active") || !slices.Contains(names, "architect-a: no telemetry") {
		t.Errorf("state button names = %q, want the session in each", names)
	}
	got = at(12, 5, 0)
	if got["architect-a"] != "waiting for the user|decision|true" {
		t.Errorf("architect-a at 12:05 = %q, want waiting for the user", got["architect-a"])
	}
	got = at(16, 0, 0)
	if got["engineer-1"] != "unknown, service down|unknown|true" {
		t.Errorf("engineer-1 at 16:00 = %q, want unknown", got["engineer-1"])
	}
	got = at(11, 10, 0)
	if got["engineer-1"] != "Waiting for machine load|waiting|true" || got["15"] != "|" {
		t.Errorf("at 11:10: engineer-1 %q, unit 15 %q", got["engineer-1"], got["15"])
	}
	got = at(18, 0, 0)
	if got["15"] != "Approved|approved" || got["16"] != "Withdrawn|withdrawn" || got["19"] != "Implementing|in-progress" || got["14"] != "Landed|landed" {
		t.Errorf("unit labels at the end = %v", got)
	}
	regionClean(t, ctx)
}

// TestReplayTimelinePointer checks seeking with a real mouse: a click on the
// timeline moves the playhead there without following, a drag keeps moving
// it, a click on an active segment, also through a wait drawn over it, asks
// for its telemetry, a click elsewhere on a lane asks for nothing, and the
// labels column does not seek.
func TestReplayTimelinePointer(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replaySampleDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	pixel := regionRun[float64](t, ctx, nil, `return 480 * 60000 / document.querySelector("#timeline .rp-overlay").getBoundingClientRect().width;`)
	near := func(got any, want int64) bool {
		value, ok := got.(float64)
		return ok && math.Abs(value-float64(want)) <= pixel
	}

	x, y := regionPoint(t, ctx, "#timeline .rp-axis-track", 0.25, 10)
	regionClick(t, ctx, x, y)
	calls := regionCalls(t, ctx)
	if len(calls) != 1 || calls[0][0] != "seek" || !near(calls[0][1], replaySampleMs(12, 0, 0)) || calls[0][2] != false {
		t.Errorf("click on the axis at a quarter: %v, want one seek to 12:00 without following", calls)
	}
	if focused := regionRun[string](t, ctx, nil, `return document.activeElement.getAttribute("role") || document.activeElement.tagName;`); focused != "slider" {
		t.Errorf("focus after a click = %q, want the playhead slider", focused)
	}

	x1, y1 := regionPoint(t, ctx, "#timeline .rp-unit[data-unit=\"13\"] .rp-track", 0.5, 10)
	x2, _ := regionPoint(t, ctx, "#timeline .rp-unit[data-unit=\"13\"] .rp-track", 0.75, 10)
	steps := []chromedp.Action[chromedp.Void]{chromedp.MouseEvent(chromedp.MousePressed, x1, y1, chromedp.ButtonLeft, chromedp.ClickCount(1))}
	for i := 1; i <= 5; i++ {
		steps = append(steps, chromedp.MouseEvent(chromedp.MouseMoved, x1+(x2-x1)*float64(i)/5, y1, chromedp.ButtonLeft))
	}
	steps = append(steps, chromedp.MouseEvent(chromedp.MouseReleased, x2, y1, chromedp.ButtonLeft, chromedp.ClickCount(1)))
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("drag: %v", err)
	}
	calls = regionCalls(t, ctx)
	if len(calls) < 3 || calls[0][0] != "seek" || !near(calls[0][1], replaySampleMs(14, 0, 0)) {
		t.Fatalf("drag calls = %v, want seeks starting at 14:00", calls)
	}
	last := calls[len(calls)-1]
	if last[0] != "seek" || !near(last[1], replaySampleMs(16, 0, 0)) {
		t.Errorf("drag ends with %v, want a seek to 16:00", last)
	}
	for _, call := range calls {
		if call[0] != "seek" {
			t.Errorf("drag made %v, want only seeks", call)
		}
	}
	if now := regionRun[string](t, ctx, nil, `return document.querySelector("#timeline .rp-playhead").style.getPropertyValue("--x");`); now != fmt.Sprintf("%.4f", (last[1].(float64)-float64(replaySampleMs(10, 0, 0)))/(480*60000)*100) {
		t.Errorf("playhead at %q after the drag, want where the last seek put it", now)
	}

	share := func(hours, minutes int, seconds float64) float64 {
		return (float64((hours-10)*60+minutes) + seconds/60) / 480
	}
	x, y = regionPoint(t, ctx, `#timeline .rp-session-track[data-session="engineer-1"]`, share(14, 10, 30), 10)
	regionClick(t, ctx, x, y)
	calls = regionCalls(t, ctx)
	if len(calls) != 2 || calls[1][0] != "showTelemetry" || calls[1][1] != "engineer-1" ||
		calls[1][2] != float64(replaySampleMs(14, 10, 0)) || calls[1][3] != float64(replaySampleMs(14, 11, 0)) {
		t.Errorf("click on an active segment: %v, want a seek and the telemetry of engineer-1 14:10 to 14:11", calls)
	}
	x, y = regionPoint(t, ctx, `#timeline .rp-session-track[data-session="engineer-1"]`, share(13, 5, 30), 23)
	hit := regionRun[string](t, ctx, map[string]any{"x": x, "y": y}, `return document.elementFromPoint(input.x, input.y).className;`)
	if hit != "rp-span" {
		t.Fatalf("element under the wait bar = %q, want the wait drawn over the active segment", hit)
	}
	regionClick(t, ctx, x, y)
	calls = regionCalls(t, ctx)
	if len(calls) != 2 || calls[1][0] != "showTelemetry" || calls[1][2] != float64(replaySampleMs(13, 5, 0)) {
		t.Errorf("click through the wait bar: %v, want the telemetry of 13:05", calls)
	}
	x, y = regionPoint(t, ctx, `#timeline .rp-session-track[data-session="engineer-1"]`, share(11, 10, 0), 10)
	regionClick(t, ctx, x, y)
	if calls = regionCalls(t, ctx); len(calls) != 1 || calls[0][0] != "seek" {
		t.Errorf("click on a lane without telemetry: %v, want only a seek", calls)
	}
	label := regionRun[[]float64](t, ctx, nil, `
		const box = document.querySelector('#timeline .rp-unit[data-unit="13"] .rp-title').getBoundingClientRect();
		return [box.left + 4, box.top + box.height / 2];`)
	regionClick(t, ctx, label[0], label[1])
	if calls = regionCalls(t, ctx); len(calls) != 0 {
		t.Errorf("click on a label: %v, want nothing", calls)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineKeyboard checks the playhead slider: its role, range and
// value text, the keys that move it, step through entries and play, and the
// session state buttons that open the details at the playhead.
func TestReplayTimelineKeyboard(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replaySampleDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	regionRun[bool](t, ctx, map[string]any{"time": replaySampleMs(14, 57, 0)}, `r.view.setTime(input.time, { labels: true }); r.view.focus(); return true;`)
	slider := regionRun[map[string]string](t, ctx, nil, `
		const node = document.activeElement;
		const out = {};
		for (const name of ["role", "tabindex", "aria-label", "aria-valuemin", "aria-valuemax", "aria-valuenow", "aria-valuetext", "aria-orientation"]) out[name] = node.getAttribute(name) || "";
		out.scrollerTabindex = document.querySelector("#timeline .rp-scroll").getAttribute("tabindex") || "";
		out.scrollerRole = document.querySelector("#timeline .rp-scroll").getAttribute("role") || "";
		out.scrollerLabel = document.querySelector("#timeline .rp-scroll").getAttribute("aria-label") || "";
		return out;`)
	want := map[string]string{
		"role": "slider", "tabindex": "0", "aria-label": "Replay position", "aria-valuemin": "0", "aria-valuemax": "28800",
		"aria-valuenow": "17820", "aria-valuetext": "2026-12-17 14:57:00 UTC+00:00", "aria-orientation": "horizontal",
		"scrollerTabindex": "0", "scrollerRole": "group", "scrollerLabel": "Timeline rows",
	}
	for key, value := range want {
		if slider[key] != value {
			t.Errorf("slider %s = %q, want %q", key, slider[key], value)
		}
	}

	press := func(key string, opts ...chromedp.KeyOption) [][]any {
		t.Helper()
		regionKey(t, ctx, key, opts...)
		return regionCalls(t, ctx)
	}
	start := float64(replaySampleMs(14, 57, 0))
	if calls := press(kb.ArrowRight); len(calls) != 1 || calls[0][0] != "seek" || calls[0][1] != start+60000 || calls[0][2] != true {
		t.Errorf("ArrowRight: %v, want a seek one segment on, following", calls)
	}
	if calls := press(kb.ArrowRight, chromedp.KeyModifiers(chromedp.ModifierShift)); len(calls) != 1 || calls[0][1] != start+60000*11 {
		t.Errorf("Shift+ArrowRight: %v, want ten segments on", calls)
	}
	if calls := press(kb.ArrowLeft); len(calls) != 1 || calls[0][1] != start+60000*10 {
		t.Errorf("ArrowLeft: %v, want one segment back", calls)
	}
	if got := regionRun[string](t, ctx, nil, `return document.activeElement.getAttribute("aria-valuetext");`); got != "2026-12-17 15:07:00 UTC+00:00" {
		t.Errorf("value text after moving = %q", got)
	}
	// Up and down move the slider as right and left do, and do not scroll.
	if calls := press(kb.ArrowUp); len(calls) != 1 || calls[0][0] != "seek" || calls[0][1] != start+60000*11 || calls[0][2] != true {
		t.Errorf("ArrowUp: %v, want a seek one segment on, following", calls)
	}
	if calls := press(kb.ArrowDown, chromedp.KeyModifiers(chromedp.ModifierShift)); len(calls) != 1 || calls[0][1] != start+60000 {
		t.Errorf("Shift+ArrowDown: %v, want ten segments back", calls)
	}
	if calls := press(kb.ArrowDown); len(calls) != 1 || calls[0][1] != start {
		t.Errorf("ArrowDown: %v, want one segment back", calls)
	}
	if top := regionRun[float64](t, ctx, nil, `return document.querySelector("#timeline .rp-scroll").scrollTop;`); top != 0 {
		t.Errorf("timeline scrolled to %.0f by the slider's arrow keys, want 0", top)
	}
	if calls := press(kb.End); len(calls) != 1 || calls[0][1] != float64(replaySampleMs(18, 0, 0)) {
		t.Errorf("End: %v, want the end of the range", calls)
	}
	// At the end of the range the playhead stays inside the lanes: unzoomed,
	// the timeline neither overflows sideways nor scrolls.
	if got := regionRun[[]float64](t, ctx, nil, `
		const scroller = document.querySelector("#timeline .rp-scroll");
		return [scroller.scrollWidth - scroller.clientWidth, scroller.scrollLeft];`); got[0] != 0 || got[1] != 0 {
		t.Errorf("unzoomed timeline at the end: %.0f px of sideways overflow, scrolled %.0f px, want none", got[0], got[1])
	}
	if calls := press(kb.Home); len(calls) != 1 || calls[0][1] != float64(replaySampleMs(10, 0, 0)) {
		t.Errorf("Home: %v, want the start of the range", calls)
	}
	if calls := press(kb.PageDown); len(calls) != 1 || calls[0][0] != "step" || calls[0][1] != float64(1) {
		t.Errorf("PageDown: %v, want the next entry", calls)
	}
	if calls := press(kb.PageUp); len(calls) != 1 || calls[0][0] != "step" || calls[0][1] != float64(-1) {
		t.Errorf("PageUp: %v, want the previous entry", calls)
	}
	if calls := press(" "); len(calls) != 1 || calls[0][0] != "toggle" {
		t.Errorf("Space: %v, want play or pause", calls)
	}
	if calls := press("x"); len(calls) != 0 {
		t.Errorf("another key: %v, want nothing", calls)
	}

	regionRun[bool](t, ctx, map[string]any{"time": replaySampleMs(14, 10, 30)}, `
		r.view.setTime(input.time, { labels: true });
		document.querySelector('#timeline .rp-session[data-session="engineer-1"] .rp-state').focus();
		return true;`)
	if calls := press(kb.Enter); len(calls) != 1 || calls[0][0] != "showTelemetry" || calls[0][1] != "engineer-1" ||
		calls[0][2] != float64(replaySampleMs(14, 10, 0)) || calls[0][3] != float64(replaySampleMs(14, 11, 0)) {
		t.Errorf("Enter on an active session state: %v, want its telemetry at the playhead", calls)
	}
	regionRun[bool](t, ctx, map[string]any{"time": replaySampleMs(11, 10, 0)}, `r.view.setTime(input.time, { labels: true }); return true;`)
	if calls := press(kb.Enter); len(calls) != 0 {
		t.Errorf("Enter on a waiting session state: %v, want nothing", calls)
	}
	if got := regionRun[string](t, ctx, nil, `return document.activeElement.className;`); !strings.Contains(got, "rp-state") {
		t.Errorf("focus after the state changed = %q, want it kept on the state button", got)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineScrollerKeyboard checks that the timeline's scroll
// container takes keyboard focus on its own, before the playhead slider, and
// scrolls the rows with the down and up keys without moving the playhead.
func TestReplayTimelineScrollerKeyboard(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replaySampleDoc(), replaySampleProject, withRegionViewport(1440, 420))
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	room := regionRun[float64](t, ctx, nil, `
		const scroller = document.querySelector("#timeline .rp-scroll");
		return scroller.scrollHeight - scroller.clientHeight;`)
	if room < 40 {
		t.Fatalf("the rows overflow the timeline by %.0f px, want room to scroll", room)
	}
	regionKey(t, ctx, kb.Tab)
	if focused := regionRun[string](t, ctx, nil, `return document.activeElement.className;`); focused != "rp-scroll" {
		t.Fatalf("first Tab focuses %q, want the timeline's scroll container", focused)
	}
	regionKey(t, ctx, kb.ArrowDown)
	waitCtx, cancel := context.WithTimeout(ctx, coretest.Scale(pageWaitBase))
	defer cancel()
	if err := browser.WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Poll[bool](`document.querySelector("#timeline .rp-scroll").scrollTop > 0`, chromedp.WithPollingTimeout(0)))
	}); err != nil {
		t.Fatalf("waiting for ArrowDown to scroll the timeline: %v", err)
	}
	if calls := regionCalls(t, ctx); len(calls) != 0 {
		t.Errorf("ArrowDown on the scroll container: %v, want no action", calls)
	}
	regionKey(t, ctx, kb.Tab)
	if role := regionRun[string](t, ctx, nil, `return document.activeElement.getAttribute("role") || "";`); role != "slider" {
		t.Errorf("second Tab focuses role %q, want the playhead slider", role)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineZoom checks that zooming adds axis ticks while the
// playhead stays in view, that following brings a playhead outside the view
// back into it, and that a zoom level the timeline does not offer is ignored.
func TestReplayTimelineZoom(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replaySampleDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	type zoomState struct {
		Width   float64 `json:"width"`
		Visible bool    `json:"visible"`
		Ticks   int     `json:"ticks"`
	}
	measure := `
		const scroller = document.querySelector("#timeline .rp-scroll");
		const head = document.querySelector("#timeline .rp-playhead").getBoundingClientRect();
		const box = scroller.getBoundingClientRect();
		return {
			width: document.querySelector("#timeline .rp-canvas").scrollWidth,
			visible: head.left > box.left && head.right < box.right,
			ticks: document.querySelectorAll("#timeline .rp-axis-tick").length,
		};`
	regionRun[bool](t, ctx, map[string]any{"time": replaySampleMs(14, 57, 0)}, `r.view.setTime(input.time, { labels: true }); return true;`)
	before := regionRun[zoomState](t, ctx, nil, measure)
	after := regionRun[zoomState](t, ctx, nil, `r.view.setZoom(4);`+measure)
	if !after.Visible {
		t.Error("the playhead left the view when zooming to 4×")
	}
	if after.Ticks <= before.Ticks {
		t.Errorf("axis ticks %d at 4×, %d at 1×, want more", after.Ticks, before.Ticks)
	}
	far := regionRun[zoomState](t, ctx, map[string]any{"time": replaySampleMs(17, 59, 0)}, `
		r.view.setZoom(32);
		r.view.setTime(input.time, { follow: false, labels: true });
		`+measure)
	if far.Visible {
		t.Fatal("the playhead at 17:59 is in view at 32× without following")
	}
	followed := regionRun[zoomState](t, ctx, map[string]any{"time": replaySampleMs(17, 59, 0)}, `r.view.setTime(input.time, { follow: true, labels: false });`+measure)
	if !followed.Visible {
		t.Error("following did not bring the playhead into view")
	}
	ignored := regionRun[zoomState](t, ctx, nil, `r.view.setZoom(3);`+measure)
	if ignored.Width != followed.Width {
		t.Errorf("zoom 3 changed the width from %.1f to %.1f, want it ignored", followed.Width, ignored.Width)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineMarkersInside checks that at zoom 1 the timeline has no
// horizontal overflow and that decision marks, unit markers, ticks and work
// dots lie inside their track, also where they sit at the very start and end of
// the time range. The wait bars and the question bars that end on the range end
// reach the track end to within half a pixel, and keep a minimum width of 1px.
func TestReplayTimelineMarkersInside(t *testing.T) {
	t.Parallel()
	doc := replaySampleDoc()
	from, to := replayISO(float64(replaySampleMs(10, 0, 0))), replayISO(float64(replaySampleMs(18, 0, 0)))
	// The marks rows draw their entries in the half-open range, so the last
	// one is the millisecond before the end.
	last := replayISO(float64(replaySampleMs(18, 0, 0) - 1))
	itemByID := map[int]any{}
	for _, entry := range doc["items"].([]any) {
		item := entry.(map[string]any)
		itemByID[item["id"].(int)] = item
	}
	events := doc["events"].([]any)
	nextID := 900
	for _, when := range []string{from, to} {
		markAt := when
		if when == to {
			markAt = last
		}
		for _, step := range []struct {
			item  int
			event string
		}{{12, "landed"}, {13, "boarded"}, {41, "completed"}} {
			nextID++
			events = append(events, map[string]any{
				"id": nextID, "at": when, "occurred_at": nil, "display_at": when, "by": "engineer-1", "item": itemByID[step.item], "event": step.event,
				"commit": "", "note": "", "reason": "", "causes": []any{}, "corrected_at": nil, "backfilled": false,
			})
		}
		nextID++
		doc["decisions"] = append(doc["decisions"].([]any), map[string]any{"id": nextID, "source": "session", "question": "Q?", "options": []any{}, "choice": "A", "reason": "", "undo": "", "by": "architect-a", "at": markAt, "item": nil, "corrections": []any{}})
		doc["anomalies"] = append(doc["anomalies"].([]any), map[string]any{"id": nextID, "kind": "overdue", "item": nil, "text": "late", "recipients": []any{"architect-a"}, "raised_at": markAt, "dismissed_at": nil, "dismiss_reason": "", "dismiss_decision": nil, "cleared_at": nil})
	}
	doc["events"] = events
	// A wait bar and a question bar that start ten seconds before the end of
	// the range are narrower than the minimum width of a bar and end on the
	// range end.
	shortStart := replayISO(float64(replaySampleMs(18, 0, 0) - 10_000))
	doc["waits"] = append(doc["waits"].([]any), map[string]any{"id": 901, "item": nil, "kind": "answer", "waited_session": "architect-a", "waited_item": nil, "reason": "Short wait at the range end.", "started_at": shortStart, "started_by": "engineer-1", "start_occurred_at": nil, "ended_at": to, "ended_by": "architect-a", "ended_how": "other", "end_occurred_at": nil})
	doc["pendings"] = append(doc["pendings"].([]any), map[string]any{"id": 901, "item": itemByID[12], "kind": "decision", "question": "Short question at the range end?", "context": "", "options": []any{}, "recommendation": "", "by": "architect-a", "at": shortStart, "resolution": "Answered.", "resolved_by": "architect-a", "resolved_at": to})
	ctx := openReplayRegion(t, doc, replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	type classState struct {
		Count int `json:"count"`
		Start int `json:"start"`
		End   int `json:"end"`
		// Left and Right are the largest distances by which a mark's box
		// crosses its track on that side.
		Left  float64 `json:"left"`
		Right float64 `json:"right"`
	}
	state := regionRun[struct {
		Overflow float64               `json:"overflow"`
		Classes  map[string]classState `json:"classes"`
		// SpanGaps holds, per container, the distance from the track end to
		// the end of each span that ends on the range end.
		SpanGaps map[string][]float64 `json:"spanGaps"`
		MinWidth []string             `json:"minWidth"`
	}](t, ctx, nil, `
		r.view.setZoom(1);
		const scroller = document.querySelector("#timeline .rp-scroll");
		const classes = {};
		const spanGaps = { bars: [], marks: [] };
		const minWidth = [];
		for (const name of ["rp-diamond", "rp-marker", "rp-tick", "rp-work", "rp-span"]) {
			const entry = { count: 0, start: 0, end: 0, left: 0, right: 0 };
			for (const node of scroller.querySelectorAll("." + name)) {
				const rect = node.getBoundingClientRect();
				const track = node.closest(".rp-track").getBoundingClientRect();
				const x = parseFloat(node.style.getPropertyValue("--x"));
				entry.count += 1;
				const w = parseFloat(node.style.getPropertyValue("--w"));
				if (name === "rp-span") {
					if (Math.abs(x + w - 100) < 1e-6) {
						entry.end += 1;
						const trackBox = node.closest(".rp-track").getBoundingClientRect();
						spanGaps[node.closest(".rp-mark-track") ? "marks" : "bars"].push(trackBox.right - rect.right);
					}
					minWidth.push(getComputedStyle(node).minWidth);
				} else {
					if (x === 0) entry.start += 1;
					if (x === 100) entry.end += 1;
				}
				entry.left = Math.max(entry.left, track.left - rect.left);
				entry.right = Math.max(entry.right, rect.right - track.right);
			}
			classes[name] = entry;
		}
		return { overflow: scroller.scrollWidth - scroller.clientWidth, classes, spanGaps, minWidth };`)
	for _, container := range []string{"bars", "marks"} {
		gaps := state.SpanGaps[container]
		if len(gaps) == 0 {
			t.Errorf("no wait bar or question bar in the %s container ends on the range end, want at least one", container)
		}
		for _, gap := range gaps {
			if gap < 0 || gap > 0.5 {
				t.Errorf(".rp-span in the %s container ending on the range end stops %.2fpx before the track end, want 0 to 0.5px", container, gap)
			}
		}
	}
	for _, width := range state.MinWidth {
		if width != "1px" {
			t.Errorf(".rp-span computed min-width = %q, want 1px", width)
		}
	}
	for name, got := range state.Classes {
		if name == "rp-span" {
			if got.Count < 2 || got.End < 2 {
				t.Errorf(".rp-span count = %d and ending on the range end = %d, want the wait bar and the question bar, at least two of each", got.Count, got.End)
			}
		} else if got.Start == 0 || got.End == 0 {
			t.Errorf(".%s marks at the range start and end = %d and %d, want at least one of each", name, got.Start, got.End)
		}
		if got.Left > 0.5 || got.Right > 0.5 {
			t.Errorf(".%s crosses its track by %.2fpx on the left and %.2fpx on the right at zoom 1", name, got.Left, got.Right)
		}
	}
	if state.Overflow > 0 {
		t.Errorf("the timeline overflows horizontally by %.0fpx at zoom 1, want no scroll bar", state.Overflow)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineUnitFilter checks the unit filter by number or title and
// the filter for units in a phase at the playhead, which follows the
// playhead.
func TestReplayTimelineUnitFilter(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replaySampleDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	filter := func(text string, atPlayhead bool) []timelineRow {
		t.Helper()
		regionRun[bool](t, ctx, map[string]any{"text": text, "atPlayhead": atPlayhead}, `r.view.setUnitFilter({ text: input.text, atPlayhead: input.atPlayhead }); return true;`)
		return timelineRows(t, ctx)
	}
	rows := filter("chart", false)
	if got := unitKeys(rows); !slices.Equal(got, []string{"17", "18", "16"}) {
		t.Errorf("units matching chart = %q", got)
	}
	if group := rowsOfKind(rows, "group")[1]; group.Count != "3 of 8" {
		t.Errorf("units group while filtered = %+v", group)
	}
	if got := unitKeys(filter("  #15 ", false)); !slices.Equal(got, []string{"15"}) {
		t.Errorf("units matching #15 = %q", got)
	}
	rows = filter("nothing like this", false)
	if empty := rowsOfKind(rows, "empty"); len(empty) != 1 || empty[0].Name != "No unit matches the filter" || len(unitKeys(rows)) != 0 {
		t.Errorf("no match = %+v", empty)
	}
	regionRun[bool](t, ctx, map[string]any{"time": replaySampleMs(14, 57, 0)}, `r.view.setTime(input.time, { labels: true }); return true;`)
	if got := unitKeys(filter("", true)); !slices.Equal(got, []string{"13", "15", "18"}) {
		t.Errorf("units in a phase at 14:57 = %q", got)
	}
	regionRun[bool](t, ctx, map[string]any{"time": replaySampleMs(10, 0, 0)}, `
		document.querySelector('#timeline .rp-unit[data-unit="13"] a.ref').focus();
		r.view.setTime(input.time, { labels: true });
		return true;`)
	if got := unitKeys(timelineRows(t, ctx)); !slices.Equal(got, []string{"12", "13"}) {
		t.Errorf("units in a phase at 10:00 = %q, want the filter to follow the playhead", got)
	}
	if focused := regionRun[string](t, ctx, nil, `const node = document.activeElement; return node.matches("a.ref") ? node.closest(".rp-unit").dataset.unit : node.tagName;`); focused != "13" {
		t.Errorf("focus after the lanes followed the playhead = %q, want the issue link of unit 13", focused)
	}
	if got := unitKeys(filter("", false)); len(got) != 8 {
		t.Errorf("units without a filter = %q", got)
	}
	regionClean(t, ctx)
}

// replayCrowdedDoc is the sample day with five more sessions, a unit only
// created and dispatched, a unit only waiting in initial, and 70 units in
// progress from the start.
func replayCrowdedDoc() map[string]any {
	doc := replaySampleDoc()
	sessions := doc["sessions"].([]any)
	for i := 1; i <= 5; i++ {
		start := replayISO(float64(replaySampleMs(10, i, 0)))
		sessions = append(sessions, map[string]any{"session": fmt.Sprintf("quiet-%d", i), "days": []any{}, "buckets": []any{
			map[string]any{"start": start, "active_seconds": 1, "requests": 1, "errors": 0, "tool_calls": 0, "tool_failures": 0, "compactions": 0, "subagents": 0, "tokens": 1},
		}})
	}
	doc["sessions"] = sessions
	unit := func(id int, title string) map[string]any {
		return map[string]any{"id": id, "kind": "unit", "title": title, "issue": fmt.Sprintf("%s#%d", replaySampleProject, id), "status": "Dispatched"}
	}
	events := doc["events"].([]any)
	quiet := unit(20, "Only dispatched")
	events = append(events,
		map[string]any{"id": 900, "at": replayISO(float64(replaySampleMs(15, 0, 0))), "occurred_at": nil, "display_at": replayISO(float64(replaySampleMs(15, 0, 0))), "by": "architect-a", "item": quiet, "event": "created", "commit": "", "note": "", "reason": "Registered.", "causes": []any{}, "corrected_at": nil, "backfilled": false},
		map[string]any{"id": 901, "at": replayISO(float64(replaySampleMs(15, 5, 0))), "occurred_at": nil, "display_at": replayISO(float64(replaySampleMs(15, 5, 0))), "by": "architect-a", "item": quiet, "event": "dispatched", "commit": "", "note": "", "reason": "Dispatched.", "causes": []any{}, "corrected_at": nil, "backfilled": false},
	)
	doc["events"] = events
	initial := doc["initial"].([]any)
	initial = append(initial, map[string]any{"item": unit(21, "Waiting in the queue"), "status": "dispatched", "since": replayISO(float64(replaySampleMs(9, 0, 0))), "rework": false})
	for id := 100; id < 170; id++ {
		initial = append(initial, map[string]any{"item": unit(id, fmt.Sprintf("Long running unit %d", id)), "status": "started", "since": replayISO(float64(replaySampleMs(8, 0, 0))), "rework": false})
	}
	doc["initial"] = initial
	return doc
}

// TestReplayTimelineSessionRanking checks the order of the session lanes:
// by model requests and tool calls, most first, equal totals by session name,
// so that the longest active session with few requests and tool calls is not
// among the six listed by default.
func TestReplayTimelineSessionRanking(t *testing.T) {
	t.Parallel()
	doc := replaySampleDoc()
	bucket := func(minute, active, requests, tools int) map[string]any {
		return map[string]any{
			"start": replayISO(float64(replaySampleMs(10, minute, 0))), "active_seconds": active, "requests": requests, "errors": 0,
			"tool_calls": tools, "tool_failures": 0, "compactions": 0, "subagents": 0, "tokens": 1,
		}
	}
	session := func(name string, buckets ...map[string]any) map[string]any {
		list := make([]any, len(buckets))
		for i, b := range buckets {
			list[i] = b
		}
		return map[string]any{"session": name, "buckets": list, "days": []any{}}
	}
	longActive := make([]map[string]any, 0, 121)
	for minute := 0; minute < 120; minute++ {
		longActive = append(longActive, bucket(minute, 60, 0, 0))
	}
	longActive = append(longActive, bucket(120, 60, 1, 0))
	doc["sessions"] = []any{
		session("long-active", longActive...),
		session("tie-c", bucket(1, 5, 10, 0)),
		session("tie-b", bucket(2, 5, 6, 4)),
		session("tie-a", bucket(3, 5, 5, 5)),
		session("s-15", bucket(4, 5, 10, 5)),
		session("s-20", bucket(5, 5, 10, 10)),
		session("s-25", bucket(6, 5, 15, 10)),
		session("s-30", bucket(7, 5, 20, 10)),
	}
	ctx := openReplayRegion(t, doc, replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	if got, want := sessionNames(timelineRows(t, ctx)), []string{"s-30", "s-25", "s-20", "s-15", "tie-a", "tie-b"}; !slices.Equal(got, want) {
		t.Errorf("sessions listed by default = %q, want %q", got, want)
	}
	regionRun[bool](t, ctx, nil, `document.querySelector("#timeline .rp-inline-toggle").click(); return true;`)
	if got, want := sessionNames(timelineRows(t, ctx)), []string{"s-30", "s-25", "s-20", "s-15", "tie-a", "tie-b", "tie-c", "long-active"}; !slices.Equal(got, want) {
		t.Errorf("all sessions = %q, want %q", got, want)
	}
	regionClean(t, ctx)
}

// replayQueuedDoc is replayCrowdedDoc with 130 more units only created in
// the range, "Queued unit 1" to "Queued unit 130" with issues #300 to #429,
// so that both the unit lanes and the group without a work phase have more
// than one page.
func replayQueuedDoc() map[string]any {
	doc := replayCrowdedDoc()
	events := doc["events"].([]any)
	for n := 0; n < 130; n++ {
		id := 300 + n
		item := map[string]any{"id": id, "kind": "unit", "title": fmt.Sprintf("Queued unit %d", n+1), "issue": fmt.Sprintf("%s#%d", replaySampleProject, id), "status": "Created"}
		at := replayISO(float64(replaySampleMs(15, 10, 0) + int64(n)*1000))
		events = append(events, map[string]any{
			"id": 2000 + n, "at": at, "occurred_at": nil, "display_at": at, "by": "architect-a", "item": item, "event": "created",
			"commit": "", "note": "", "reason": "Registered.", "causes": []any{}, "corrected_at": nil, "backfilled": false,
		})
	}
	doc["events"] = events
	return doc
}

type filterGroups struct {
	Units         string   `json:"units"`
	UnitNote      string   `json:"unitNote"`
	UnitRows      int      `json:"unitRows"`
	UnitEmpty     string   `json:"unitEmpty"`
	Quiet         bool     `json:"quiet"`
	QuietCount    string   `json:"quietCount"`
	QuietExpanded string   `json:"quietExpanded"`
	QuietRows     []string `json:"quietRows"`
	QuietEmpty    string   `json:"quietEmpty"`
}

// filterGroupsScript reads the Units group and the group without a work
// phase: their counts, how many lanes each shows and their empty rows.
const filterGroupsScript = `
	const textOf = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
	const unitsGroup = Array.from(document.querySelectorAll("#timeline .rp-group:not(.rp-quiet)"))[1];
	const unitsSection = unitsGroup.parentElement;
	const quiet = document.querySelector("#timeline .rp-quiet");
	const quietSection = quiet ? quiet.parentElement : null;
	const emptyOf = (section) => section ? textOf(Array.from(section.querySelectorAll(".rp-row")).find((row) => row.classList.length === 1)?.querySelector(".rp-label")) : "";
	return {
		units: textOf(unitsGroup.querySelector(".count")),
		unitNote: textOf(unitsGroup.querySelector(".rp-group-track .muted")),
		unitRows: unitsSection.querySelectorAll(".rp-unit").length,
		unitEmpty: emptyOf(unitsSection),
		quiet: Boolean(quiet),
		quietCount: quiet ? textOf(quiet.querySelector(".count")) : "",
		quietExpanded: quiet ? quiet.querySelector(".rp-quiet-toggle").getAttribute("aria-expanded") : "",
		quietRows: quietSection ? Array.from(quietSection.querySelectorAll(".rp-unit")).map((row) => row.dataset.unit) : [],
		quietEmpty: emptyOf(quietSection),
	};`

// TestReplayTimelineFilterGroups checks how the unit filter acts on both
// groups of units: the counts beside their titles ("3 of 41" while a filter
// is set, the total otherwise), the text filter also on the group without a
// work phase, that group gone while At the playhead is on, and both lists
// back on their first page after every change of the filter while the
// group stays open or closed as it was.
func TestReplayTimelineFilterGroups(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replayQueuedDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	read := func() filterGroups {
		t.Helper()
		return regionRun[filterGroups](t, ctx, nil, filterGroupsScript)
	}
	setFilter := func(text string, atPlayhead bool) filterGroups {
		t.Helper()
		regionRun[bool](t, ctx, map[string]any{"text": text, "atPlayhead": atPlayhead}, `r.view.setUnitFilter({ text: input.text, atPlayhead: input.atPlayhead }); return true;`)
		return read()
	}
	click := func(selector string) {
		t.Helper()
		regionRun[bool](t, ctx, selector, `document.querySelector(input).click(); return true;`)
	}

	got := read()
	if got.Units != "78" || got.UnitRows != 60 || got.QuietCount != "131" || got.QuietExpanded != "false" || len(got.QuietRows) != 0 {
		t.Fatalf("without a filter = %+v, want the totals 78 and 131, 60 lanes and the group closed", got)
	}
	click("#timeline .rp-rows .pager-more")
	click("#timeline .rp-quiet-toggle")
	click("#timeline .rp-quiet ~ .pager .pager-more")
	got = read()
	if got.UnitRows != 78 || len(got.QuietRows) != 120 {
		t.Fatalf("after a page of each = %d lanes and %d in the group, want 78 and 120", got.UnitRows, len(got.QuietRows))
	}

	got = setFilter("unit", false)
	if got.Units != "70 of 78" || got.UnitRows != 60 || got.QuietCount != "130 of 131" || got.QuietExpanded != "true" || len(got.QuietRows) != 60 {
		t.Errorf("filtered by unit = %+v, want 70 of 78 and 130 of 131, each on its first page, the group still open", got)
	}
	click("#timeline .rp-quiet-toggle")
	got = setFilter("Queued", false)
	if got.Units != "0 of 78" || got.UnitEmpty != "No unit matches the filter" || got.QuietCount != "130 of 131" || got.QuietExpanded != "false" || len(got.QuietRows) != 0 {
		t.Errorf("filtered by Queued with the group closed = %+v, want 0 of 78 and 130 of 131 with the group still closed", got)
	}
	click("#timeline .rp-quiet-toggle")
	if got = read(); len(got.QuietRows) != 60 {
		t.Errorf("group opened after the filter changed = %d units, want its first page of 60", len(got.QuietRows))
	}
	got = setFilter("app#20", false)
	if got.QuietCount != "1 of 131" || !slices.Equal(got.QuietRows, []string{"20"}) || got.Units != "0 of 78" {
		t.Errorf("filtered by an issue = %+v, want only unit 20 in the group", got)
	}
	got = setFilter("nothing like this", false)
	if got.QuietCount != "0 of 131" || len(got.QuietRows) != 0 || got.QuietEmpty != "No unit matches the filter" {
		t.Errorf("filtered by text no unit has = %+v", got)
	}

	got = setFilter("", true)
	if got.Quiet || got.Units != "72 of 78" || got.UnitRows != 60 {
		t.Errorf("At the playhead at 10:00 = %+v, want the group gone and 72 of 78 lanes", got)
	}
	got = setFilter("", false)
	if got.Units != "78" || got.UnitRows != 60 || got.QuietCount != "131" || got.QuietExpanded != "true" || len(got.QuietRows) != 60 {
		t.Errorf("filter cleared = %+v, want the totals again, first pages and the group open", got)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineToggles checks the most active six sessions with the
// choice to show all, a session chosen in the log always shown and the
// others dimmed, units a page at a time, and the collapsed group of units
// without a work phase, which leaves out units only waiting in initial.
func TestReplayTimelineToggles(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replayCrowdedDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	rows := timelineRows(t, ctx)
	group := rows[0]
	if group.Count != "8" || group.Toggle != "Show all 8" || group.Expanded != "false" {
		t.Errorf("sessions group = %+v", group)
	}
	if note := sessionsNote(t, ctx); !strings.Contains(note, "busier periods stand out more") || strings.Contains(note, "darker") {
		t.Errorf("sessions note with the most active shown = %q, want a legend true in both themes", note)
	}
	shown := sessionNames(rows)
	if len(shown) != 6 || slices.Contains(shown, "quiet-5") {
		t.Errorf("sessions shown = %q, want the six most active", shown)
	}
	if units := unitKeys(rows); len(units) != 60 {
		t.Errorf("unit lanes = %d, want the first 60 of %d", len(units), 78)
	}
	quiet := rowsOfKind(rows, "quiet")
	if len(quiet) != 1 || quiet[0].Expanded != "false" || !strings.HasPrefix(quiet[0].Name, "No work phase in this range") || quiet[0].Count != "1" {
		t.Errorf("quiet group = %+v", quiet)
	}

	regionRun[bool](t, ctx, nil, `r.view.pinSession("quiet-5"); return true;`)
	rows = timelineRows(t, ctx)
	var dims []string
	for _, row := range rowsOfKind(rows, "session") {
		dims = append(dims, row.Session+"="+row.Dim)
	}
	if len(dims) != 7 || dims[6] != "quiet-5=false" || dims[0] != rowsOfKind(rows, "session")[0].Session+"=true" {
		t.Errorf("sessions with quiet-5 chosen = %q, want it added and the others dimmed", dims)
	}
	regionRun[bool](t, ctx, nil, `r.view.pinSession("engineer-2"); return true;`)
	for _, row := range rowsOfKind(timelineRows(t, ctx), "session") {
		if (row.Session == "engineer-2") == (row.Dim == "true") {
			t.Errorf("session %s dim %q with engineer-2 chosen", row.Session, row.Dim)
		}
	}
	regionRun[bool](t, ctx, nil, `r.view.pinSession(""); return true;`)
	for _, row := range rowsOfKind(timelineRows(t, ctx), "session") {
		if row.Dim != "false" {
			t.Errorf("session %s dim %q with no session chosen", row.Session, row.Dim)
		}
	}

	regionRun[bool](t, ctx, nil, `document.querySelector("#timeline .rp-inline-toggle").focus(); return true;`)
	regionKey(t, ctx, kb.Enter)
	rows = timelineRows(t, ctx)
	if len(sessionNames(rows)) != 8 || rows[0].Toggle != "Show the 6 most active" || rows[0].Expanded != "true" {
		t.Errorf("after showing all: %d sessions, group %+v", len(sessionNames(rows)), rows[0])
	}
	if focused := regionRun[string](t, ctx, nil, `return document.activeElement.className;`); !strings.Contains(focused, "rp-inline-toggle") {
		t.Errorf("focus after showing all = %q, want the toggle", focused)
	}
	if note := sessionsNote(t, ctx); !strings.Contains(note, "busier periods stand out more") || strings.Contains(note, "darker") {
		t.Errorf("sessions note with all shown = %q, want a legend true in both themes", note)
	}

	regionRun[bool](t, ctx, nil, `document.querySelector("#timeline .rp-rows .pager-more").click(); return true;`)
	rows = timelineRows(t, ctx)
	if units := unitKeys(rows); len(units) != 78 {
		t.Errorf("unit lanes after showing more = %d, want all 78", len(units))
	}
	if state := rowsOfKind(rows, "unit")[60].State; state != "Implementing" {
		t.Errorf("label of a lane shown later = %q, want its phase", state)
	}
	regionRun[bool](t, ctx, nil, `document.querySelector("#timeline .rp-quiet-toggle").click(); return true;`)
	rows = timelineRows(t, ctx)
	if quiet := rowsOfKind(rows, "quiet"); quiet[0].Expanded != "true" {
		t.Errorf("quiet group after opening = %+v", quiet)
	}
	if last := rows[len(rows)-1]; last.Kind != "unit" || last.Unit != "20" {
		t.Errorf("last row = %+v, want unit 20 under the quiet group", last)
	}
	for _, row := range rows {
		if row.Unit == "21" {
			t.Error("unit 21, only waiting in initial, is listed")
		}
	}
	// On narrow screens both toggles stay whole inside their labels, and the
	// quiet group's toggle does not run over the note beside it.
	for _, width := range []int64{820, 360} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(width, 900)); err != nil {
			t.Fatalf("set viewport %d: %v", width, err)
		}
		fit := regionRun[map[string]bool](t, ctx, nil, `
			await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
			const inside = (inner, outer) => inner.left >= outer.left - 0.5 && inner.right <= outer.right + 0.5;
			const apart = (a, b) => a.right <= b.left || b.right <= a.left || a.bottom <= b.top || b.bottom <= a.top;
			const box = (selector) => document.querySelector(selector).getBoundingClientRect();
			const toggle = document.querySelector("#timeline .rp-inline-toggle");
			const quiet = document.querySelector("#timeline .rp-quiet-toggle");
			return {
				sessions: inside(toggle.getBoundingClientRect(), toggle.closest(".rp-label").getBoundingClientRect()),
				quiet: inside(quiet.getBoundingClientRect(), quiet.closest(".rp-label").getBoundingClientRect()),
				apart: apart(quiet.getBoundingClientRect(), box("#timeline .rp-quiet .rp-group-track .muted")),
			};`)
		if !fit["sessions"] {
			t.Errorf("at %dpx the sessions toggle is cut off by its label", width)
		}
		if !fit["quiet"] || !fit["apart"] {
			t.Errorf("at %dpx the quiet group's toggle: inside its label %v, clear of the note %v", width, fit["quiet"], fit["apart"])
		}
	}
	regionClean(t, ctx)
}

// TestReplayTimelineLegendChinese checks that the sessions note reads the
// same in Chinese: the busier the period, the more it stands out.
func TestReplayTimelineLegendChinese(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replayCrowdedDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `r.i18n.setLocale("zh"); return r.mount();`)
	note := sessionsNote(t, ctx)
	regionRun[bool](t, ctx, nil, `r.i18n.setLocale("en"); return true;`)
	if !strings.Contains(note, "越忙颜色越醒目") || strings.Contains(note, "越深") {
		t.Errorf("sessions note in Chinese = %q, want the legend true in both themes", note)
	}
}

// TestReplayTimelineRecreate checks that the view state survives a
// re-creation for a language switch: all sessions, the quiet group, the
// units shown, the selected lane and the scroll position, with the labels in
// the new language and recorded titles unchanged.
func TestReplayTimelineRecreate(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replayCrowdedDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	noon := map[string]any{"time": replaySampleMs(12, 0, 0)}
	regionRun[bool](t, ctx, noon, `
		document.querySelector("#timeline .rp-inline-toggle").click();
		document.querySelector("#timeline .rp-quiet-toggle").click();
		document.querySelector("#timeline .rp-rows .pager-more").click();
		r.view.revealUnit("150");
		r.view.setZoom(4);
		r.view.setTime(input.time, { labels: true });
		const scroller = document.querySelector("#timeline .rp-scroll");
		scroller.scrollLeft = 300;
		return true;`)
	type snapshot struct {
		Rows   []timelineRow `json:"rows"`
		Left   float64       `json:"left"`
		Top    float64       `json:"top"`
		Header string        `json:"header"`
	}
	read := `
		const scroller = document.querySelector("#timeline .rp-scroll");
		return { rows: (() => {` + timelineRowsScript + `})(), left: scroller.scrollLeft, top: scroller.scrollTop, header: document.querySelector("#timeline .rp-group strong").textContent };`
	before := regionRun[snapshot](t, ctx, nil, read)
	if before.Top == 0 {
		t.Fatal("revealing unit 150 did not scroll")
	}
	after := regionRun[snapshot](t, ctx, noon, `
		r.i18n.setLocale("zh");
		r.mount({ time: input.time, zoom: 4 });
		`+read)
	regionRun[bool](t, ctx, nil, `r.i18n.setLocale("en"); return true;`)
	if after.Header != "会话" {
		t.Errorf("group title in Chinese = %q", after.Header)
	}
	if len(sessionNames(after.Rows)) != 8 || len(unitKeys(after.Rows)) != len(unitKeys(before.Rows)) || after.Rows[len(after.Rows)-1].Unit != "20" {
		t.Errorf("after re-creating: %d sessions, %d units, last row %+v", len(sessionNames(after.Rows)), len(unitKeys(after.Rows)), after.Rows[len(after.Rows)-1])
	}
	selected := ""
	for _, row := range after.Rows {
		if row.Selected == "true" {
			selected = row.Unit
		}
		if row.Unit == "15" && row.Name != "Token usage by class" {
			t.Errorf("recorded title in Chinese = %q", row.Name)
		}
	}
	if selected != "150" {
		t.Errorf("selected lane after re-creating = %q, want 150", selected)
	}
	if after.Left != before.Left || after.Top != before.Top {
		t.Errorf("scroll %v,%v after re-creating, want %v,%v", after.Left, after.Top, before.Left, before.Top)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineRevealUnit checks that revealing a unit shows its lane,
// growing the list to the page the lane is on or opening the quiet group as
// needed, marks it and scrolls it into view, and that a unit the filter
// hides is left alone.
func TestReplayTimelineRevealUnit(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replayQueuedDoc(), replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	type reveal struct {
		Units    int    `json:"units"`
		Quiet    int    `json:"quiet"`
		Selected string `json:"selected"`
		Visible  bool   `json:"visible"`
	}
	check := `
		const scroller = document.querySelector("#timeline .rp-scroll").getBoundingClientRect();
		const selected = document.querySelectorAll('#timeline .rp-row[data-selected="true"]');
		const box = selected.length === 1 ? selected[0].getBoundingClientRect() : null;
		const quiet = document.querySelector("#timeline .rp-quiet");
		return {
			units: document.querySelectorAll("#timeline .rp-unit").length,
			quiet: quiet ? quiet.parentElement.querySelectorAll(".rp-unit").length : 0,
			selected: Array.from(selected).map((row) => row.dataset.unit).join(","),
			visible: Boolean(box) && box.top >= scroller.top && box.bottom <= scroller.bottom,
		};`
	// Unit 165 is the 68th of 78 lanes: the list grows to its page of 120.
	got := regionRun[reveal](t, ctx, nil, `r.view.revealUnit("165");`+check)
	if got.Units != 78 || got.Selected != "165" || !got.Visible {
		t.Errorf("reveal unit 165 = %+v, want all 78 lanes of its page shown, its lane marked and in view", got)
	}
	got = regionRun[reveal](t, ctx, nil, `r.view.revealUnit("20");`+check)
	if got.Selected != "20" || !got.Visible {
		t.Errorf("reveal quiet unit 20 = %+v", got)
	}
	if expanded := regionRun[string](t, ctx, nil, `return document.querySelector("#timeline .rp-quiet-toggle").getAttribute("aria-expanded");`); expanded != "true" {
		t.Errorf("quiet group after revealing unit 20 = %q", expanded)
	}
	// Unit 375 is the 77th of 131 in the quiet group: it grows to 120.
	got = regionRun[reveal](t, ctx, nil, `r.view.revealUnit("375");`+check)
	if got.Quiet != 120 || got.Selected != "375" || !got.Visible {
		t.Errorf("reveal quiet unit 375 = %+v, want the group's first two pages, 120 units, shown and the lane marked", got)
	}
	// The filter hides unit 20 in its group as well as unit 13.
	got = regionRun[reveal](t, ctx, nil, `r.view.setUnitFilter({ text: "chart", atPlayhead: false }); r.view.revealUnit("13");`+check)
	if got.Selected != "" || got.Units != 3 {
		t.Errorf("reveal a filtered-out unit = %+v, want no lane marked among the 3 that match", got)
	}
	got = regionRun[reveal](t, ctx, nil, `r.view.setUnitFilter({ text: "", atPlayhead: true }); r.view.revealUnit("20");`+check)
	if got.Selected != "" || regionRun[bool](t, ctx, nil, `return Boolean(document.querySelector("#timeline .rp-quiet"));`) {
		t.Errorf("reveal a unit of the group while At the playhead is on = %+v, want the group left hidden", got)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineRetention checks a session lane on days past raw
// telemetry retention: the day's summary in place of activity, the deleted
// part of raw_since's day, their labels, the day's hover, and a click or the
// state button asking for the day's summary. The browser is in UTC, eight
// hours behind the service, and the hover still names the service's day.
func TestReplayTimelineRetention(t *testing.T) {
	t.Parallel()
	ctx := openReplayRegion(t, replayTestdata(t, "sessions-raw-days"), replaySampleProject, withRegionTimezone("UTC"))
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	fills := timelineMarks(t, ctx, `#timeline .rp-session-track[data-session="engineer-1"] .rp-strip > .rp-fill`)
	var got []string
	for _, fill := range fills {
		got = append(got, fill.Kind+":"+fill.Text)
	}
	span := 42.0
	if want := []string{"deleted:raw telemetry deleted", "day:6 model requests · 4 tool calls · 160 tokens"}; !slices.Equal(got, want) {
		t.Errorf("retention fills = %q, want %q", got, want)
	}
	state := func(iso string) string {
		t.Helper()
		return regionRun[string](t, ctx, map[string]any{"iso": iso}, `
			r.view.setTime(Date.parse(input.iso), { labels: true });
			const node = document.querySelector('#timeline .rp-session[data-session="engineer-1"] .rp-state');
			return node.textContent + "|" + node.dataset.kind + "|" + (node.getAttribute("aria-disabled") || "");`)
	}
	if got := state("2026-09-18T06:00:00+08:00"); got != "daily summary only|day|" {
		t.Errorf("state on a day past retention = %q", got)
	}
	if got := state("2026-09-19T06:00:00+08:00"); got != "raw telemetry deleted|deleted|true" {
		t.Errorf("state before raw_since = %q", got)
	}
	x, y := regionPoint(t, ctx, `#timeline .rp-session-track[data-session="engineer-1"]`, 6.0/span, 10)
	// The day's hover names the date, the model requests and tool calls with
	// how many of them failed, and the token total, as the summary panel does.
	tip := func() string {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.MouseEvent(chromedp.MouseMoved, x, y-40), chromedp.MouseEvent(chromedp.MouseMoved, x, y)); err != nil {
			t.Fatalf("hover: %v", err)
		}
		return regionRun[string](t, ctx, nil, `const tip = document.querySelector(".tip"); return tip && !tip.hidden ? Array.from(tip.children).map((node) => node.textContent).join(" | ") : "";`)
	}
	if got := tip(); got != "Sep 18 | 6 model requests, 1 failed · 4 tool calls, 1 failed · 160 tokens" {
		t.Errorf("day tip = %q", got)
	}
	regionClick(t, ctx, x, y)
	calls := regionCalls(t, ctx)
	if len(calls) != 2 || calls[1][0] != "showDay" || calls[1][1] != "engineer-1" || calls[1][2] != "2026-09-18" {
		t.Errorf("click on a day past retention: %v, want its summary", calls)
	}
	regionRun[bool](t, ctx, nil, `document.querySelector('#timeline .rp-session[data-session="engineer-1"] .rp-state').click(); return true;`)
	if calls := regionCalls(t, ctx); len(calls) != 1 || calls[0][0] != "showDay" || calls[0][2] != "2026-09-18" {
		t.Errorf("state button on a day past retention: %v", calls)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineDensity checks that the decisions and anomalies rows
// draw the density of their marks in 160 bins once a row has more than 200.
func TestReplayTimelineDensity(t *testing.T) {
	t.Parallel()
	doc := replaySampleDoc()
	decisions := []any{}
	anomalies := []any{}
	for i := 0; i < 250; i++ {
		at := replayISO(float64(replaySampleMs(10, 0, 0)) + float64(i)*90000)
		decisions = append(decisions, map[string]any{"id": i + 1, "source": "session", "question": "Q?", "options": []any{}, "choice": "A", "reason": "", "undo": "", "by": "architect-a", "at": at, "item": nil, "corrections": []any{}})
		if i < 200 {
			anomalies = append(anomalies, map[string]any{"id": i + 1, "kind": "overdue", "item": nil, "text": "late", "recipients": []any{"architect-a"}, "raised_at": at, "dismissed_at": nil, "dismiss_reason": "", "dismiss_decision": nil, "cleared_at": nil})
		}
	}
	doc["decisions"] = decisions
	doc["anomalies"] = anomalies
	ctx := openReplayRegion(t, doc, replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	counts := regionRun[map[string]int](t, ctx, nil, `
		const [decisions, anomalies] = document.querySelectorAll("#timeline .rp-row.rp-mark .rp-mark-track");
		return {
			decisionBars: decisions.querySelectorAll(".rp-density").length,
			decisionDiamonds: decisions.querySelectorAll(".rp-diamond").length,
			decisionSpans: decisions.querySelectorAll(".rp-span").length,
			anomalyTicks: anomalies.querySelectorAll(".rp-tick").length,
			anomalyBars: anomalies.querySelectorAll(".rp-density").length,
		};`)
	if counts["decisionBars"] == 0 || counts["decisionBars"] > 160 || counts["decisionDiamonds"] != 0 || counts["decisionSpans"] != 1 {
		t.Errorf("250 decisions = %v, want at most 160 density bars and the question span", counts)
	}
	if counts["anomalyTicks"] != 200 || counts["anomalyBars"] != 0 {
		t.Errorf("200 anomalies = %v, want each drawn", counts)
	}
	regionClean(t, ctx)
}

// TestReplayTimelineTooltips checks the hover tips of a phase, an active
// segment and a decision with full moments, and that redrawing the unit lanes
// keeps no tip of the lanes it removed.
func TestReplayTimelineTooltips(t *testing.T) {
	t.Parallel()
	doc := replaySampleDoc()
	// The failed model requests of a segment are the bucket's errors.
	for _, bucket := range doc["sessions"].([]any)[1].(map[string]any)["buckets"].([]any) {
		entry := bucket.(map[string]any)
		switch entry["start"] {
		case replayISO(float64(replaySampleMs(14, 10, 0))):
			entry["errors"] = 2
		case replayISO(float64(replaySampleMs(14, 20, 0))):
			// One of each count, written in the singular.
			entry["requests"], entry["errors"], entry["tool_calls"], entry["tool_failures"] = 1, 1, 1, 1
			entry["tokens"] = map[string]any{"input": 1, "output": 0, "cache_read": 0, "cache_creation": 0, "sum": 1}
		}
	}
	ctx := openReplayRegion(t, doc, replaySampleProject)
	regionRun[bool](t, ctx, nil, `return r.mount();`)
	hover := func(selector string, share, dy float64) string {
		t.Helper()
		x, y := regionPoint(t, ctx, selector, share, dy)
		if _, err := chromedp.Run(ctx, chromedp.MouseEvent(chromedp.MouseMoved, x, y)); err != nil {
			t.Fatalf("hover: %v", err)
		}
		return regionRun[string](t, ctx, nil, `const tip = document.querySelector(".tip"); return tip && !tip.hidden ? Array.from(tip.children).map((node) => node.textContent).join(" | ") : "";`)
	}
	// Tips write moments in full (ruling 40).
	if got := hover(`#timeline .rp-unit[data-unit="12"] .rp-track`, 65.0/480, 13); got != "Waiting for review · 30m | 2026-12-17 10:50:00 UTC+00:00 – 2026-12-17 11:20:00 UTC+00:00" {
		t.Errorf("phase tip = %q", got)
	}
	if got := hover(`#timeline .rp-session-track[data-session="engineer-1"]`, 250.5/480, 10); !strings.HasPrefix(got, "2026-12-17 14:10:00 UTC+00:00 – 2026-12-17 14:11:00 UTC+00:00 · active | ") ||
		!strings.Contains(got, " · 2 request errors · 3 tool failures") {
		t.Errorf("active segment tip = %q", got)
	}
	if got := hover(`#timeline .rp-session-track[data-session="engineer-1"]`, 260.5/480, 10); !strings.Contains(got, "| 1 model request · 1 tool call · ") ||
		!strings.Contains(got, " · 1 token · 1 request error · 1 tool failure") {
		t.Errorf("tip of a segment with one of each = %q, want each count in the singular", got)
	}
	if got := hover(`#timeline .rp-row.rp-mark .rp-mark-track`, 150.0/480, 13); got != "User decision · 2026-12-17 12:30:00 UTC+00:00 | Should withdrawn units count as finished?" {
		t.Errorf("decision tip = %q", got)
	}
	regionRun[bool](t, ctx, nil, `document.querySelector("#timeline .rp-canvas").dispatchEvent(new PointerEvent("pointerleave")); return true;`)
	if visible := regionRun[bool](t, ctx, nil, `const tip = document.querySelector(".tip"); return Boolean(tip && !tip.hidden);`); visible {
		t.Error("tip still shown after the pointer left")
	}

	// Redrawing the unit lanes keeps no tip of the lanes it removed.
	perDraw := regionRun[int](t, ctx, nil, `return document.querySelectorAll("#timeline .rp-unit [data-tip]").length;`)
	before := livingFunctions(t, ctx)
	regionRun[bool](t, ctx, nil, `for (let i = 0; i < 10; i++) r.view.setUnitFilter({ text: "" }); return true;`)
	if grown := livingFunctions(t, ctx) - before; perDraw == 0 || grown >= perDraw {
		t.Errorf("10 redraws of the unit lanes left %d more functions alive, a redraw makes %d tips, want fewer than one redraw's", grown, perDraw)
	}
	regionClean(t, ctx)
}

// livingFunctions returns how many functions of the page outlive a full
// garbage collection.
func livingFunctions(t *testing.T, ctx context.Context) int {
	t.Helper()
	const group = "living-functions"
	count := 0
	err := chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		if _, err := cdp.Call(ctx, target, heapprofiler.CollectGarbage, cdp.Empty{}); err != nil {
			return err
		}
		proto, err := cdp.Call(ctx, target, cdpruntime.Evaluate, cdpruntime.EvaluateParams{Expression: "Function.prototype", ObjectGroup: group})
		if err != nil {
			return err
		}
		found, err := cdp.Call(ctx, target, cdpruntime.QueryObjects, cdpruntime.QueryObjectsParams{PrototypeObjectID: proto.Result.ObjectID, ObjectGroup: group})
		if err != nil {
			return err
		}
		byValue := true
		length, err := cdp.Call(ctx, target, cdpruntime.CallFunctionOn, cdpruntime.CallFunctionOnParams{
			FunctionDeclaration: "function () { return this.length; }", ObjectID: found.Objects.ObjectID, ReturnByValue: &byValue,
		})
		if err != nil {
			return err
		}
		if err = json.Unmarshal(length.Result.Value, &count); err != nil {
			return err
		}
		_, err = cdp.Call(ctx, target, cdpruntime.ReleaseObjectGroup, cdpruntime.ReleaseObjectGroupParams{ObjectGroup: group})
		return err
	}))
	if err != nil {
		t.Fatalf("count living functions: %v", err)
	}
	return count
}
