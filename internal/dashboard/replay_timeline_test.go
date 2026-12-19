package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type replayTimelineRowPhase struct {
	Phase string `json:"phase"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
}

type replayTimelineRowMarker struct {
	Marker string `json:"marker"`
	At     int64  `json:"at"`
}

type replayTimelineRowInspect struct {
	ID       int64                     `json:"id"`
	Title    string                    `json:"title"`
	ItemKind string                    `json:"itemKind"`
	Phases   []replayTimelineRowPhase  `json:"phases"`
	Markers  []replayTimelineRowMarker `json:"markers"`
}

type replayTimelineCountsView struct {
	InProgress int `json:"inProgress"`
	Review     int `json:"review"`
	Approved   int `json:"approved"`
}

type replayTimelineCurrentView struct {
	Time string `json:"time"`
	Text string `json:"text"`
}

type replayTimelinePhaseView struct {
	Phase string `json:"phase"`
	Start string `json:"start"`
	End   string `json:"end"`
	Text  string `json:"text"`
}

type replayTimelineMarkerView struct {
	Marker string `json:"marker"`
	At     string `json:"at"`
	Text   string `json:"text"`
}

type replayTimelineUnitView struct {
	Item    string                     `json:"item"`
	Title   string                     `json:"title"`
	Text    string                     `json:"text"`
	Phases  []replayTimelinePhaseView  `json:"phases"`
	Markers []replayTimelineMarkerView `json:"markers"`
}

type replayTimelineRenderView struct {
	Counts  replayTimelineCountsView  `json:"counts"`
	Current replayTimelineCurrentView `json:"current"`
	Units   []replayTimelineUnitView  `json:"units"`
}

type replayTimelinePlaybackSnapshot struct {
	TimeMs       int64 `json:"timeMs"`
	Playing      bool  `json:"playing"`
	SpeedMinutes int   `json:"speedMinutes"`
}

type replayTimelinePlaybackInspect struct {
	TimeMs       int64                            `json:"timeMs"`
	Playing      bool                             `json:"playing"`
	SpeedMinutes int                              `json:"speedMinutes"`
	Changes      []replayTimelinePlaybackSnapshot `json:"changes"`
}

type replayTimelineStep struct {
	Step   string `json:"step"`
	TimeMs int64  `json:"timeMs"`
}

type replayTimelineCountCase struct {
	At   string
	Want replayTimelineCountsView
}

const replayTimelineHarnessScript = `(() => {
  const modelFromWire = (sample) => ({
    now: new Date(sample.now),
    from: new Date(sample.from),
    to: new Date(sample.to),
    rawSince: new Date(sample.raw_since),
    bucketSeconds: sample.bucket_seconds,
    projects: Array.isArray(sample.projects) ? sample.projects : [],
    items: new Map((sample.items || []).map((item) => [item.id, item])),
    initial: sample.initial || [],
    events: sample.events || [],
    waits: sample.waits || [],
    pendings: sample.pendings || [],
    decisions: sample.decisions || [],
    anomalies: sample.anomalies || [],
    gaps: sample.gaps || [],
    sessions: sample.sessions || [],
    drops: sample.drops || [],
  });
  const rowsOf = (model) => window.__replayTimeline.buildUnitRows(model).map((row) => ({
    id: row.id,
    title: row.title,
    itemKind: row.item && row.item.kind ? row.item.kind : "",
    phases: row.phases.map((phase) => ({
      phase: phase.phase,
      start: phase.start.getTime(),
      end: phase.end.getTime(),
    })),
    markers: row.markers.map((marker) => ({
      marker: marker.marker,
      at: marker.at.getTime(),
    })),
  }));
  const countsOf = (model, timeMs) => window.__replayTimeline.countsAt(model, timeMs);
  window.__replayTimelineTest = { modelFromWire, rowsOf, countsOf };
  return true;
})()`

func openReplayTimelinePage(t *testing.T) context.Context {
	t.Helper()
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.GET("/*path", func(c *gin.Context) {
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/replay/")); err != nil {
		t.Fatalf("failed to open replay page: %v", err)
	}
	exports := evalValue[[]string](t, ctx, `(async () => {
		window.__replayTimeline = await import("/replay/timeline.js");
		return Object.keys(window.__replayTimeline).sort();
	})()`)
	wantExports := []string{"buildUnitRows", "countsAt", "createPlayback", "renderTimeline"}
	if !slices.Equal(exports, wantExports) {
		t.Fatalf("timeline.js exports = %v, want %v", exports, wantExports)
	}
	if !evalValue[bool](t, ctx, replayTimelineHarnessScript) {
		t.Fatal("failed to install replay timeline test harness")
	}
	return ctx
}

func replayTimelineSample(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "replay", name+".json"))
	if err != nil {
		t.Fatalf("read sample %s: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse sample %s: %v", name, err)
	}
	return doc
}

func replayTimelineMillis(t *testing.T, value string) int64 {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse time %q: %v", value, err)
	}
	return parsed.UnixMilli()
}

func replayTimelineISO(t *testing.T, value string) string {
	t.Helper()
	return time.UnixMilli(replayTimelineMillis(t, value)).UTC().Format("2006-01-02T15:04:05.000Z")
}

func replayTimelineWithModel(t *testing.T, sample map[string]any, body string) string {
	t.Helper()
	encoded, err := json.Marshal(sample)
	if err != nil {
		t.Fatalf("encode sample: %v", err)
	}
	return fmt.Sprintf(
		`((model) => { %s })(window.__replayTimelineTest.modelFromWire(%s))`,
		body, string(encoded),
	)
}

func replayTimelineRows(t *testing.T, ctx context.Context, sample map[string]any) []replayTimelineRowInspect {
	t.Helper()
	expr := replayTimelineWithModel(t, sample, `return window.__replayTimelineTest.rowsOf(model);`)
	return evalValue[[]replayTimelineRowInspect](t, ctx, expr)
}

func replayTimelineCountsAt(t *testing.T, ctx context.Context, sample map[string]any, timeMs int64) replayTimelineCountsView {
	t.Helper()
	expr := replayTimelineWithModel(t, sample, fmt.Sprintf(
		`return window.__replayTimelineTest.countsOf(model, %d);`, timeMs,
	))
	return evalValue[replayTimelineCountsView](t, ctx, expr)
}

func replayTimelineRenderAt(t *testing.T, ctx context.Context, sample map[string]any, rootExpr, at string) replayTimelineRenderView {
	t.Helper()
	timeMs := replayTimelineMillis(t, at)
	body := fmt.Sprintf(`window.__replayTimeline.renderTimeline(%s, model, %d);
	return {
		counts: {
			inProgress: Number(document.querySelector('#replay-counts [data-count="in-progress"] .count-value').textContent),
			review: Number(document.querySelector('#replay-counts [data-count="review"] .count-value').textContent),
			approved: Number(document.querySelector('#replay-counts [data-count="approved"] .count-value').textContent),
		},
		current: {
			time: document.getElementById("replay-current-time").dataset.time,
			text: document.getElementById("replay-current-time").textContent,
		},
		units: Array.from(document.querySelectorAll("#replay-units article.replay-unit")).map((article) => ({
			item: article.dataset.item,
			title: article.querySelector(".replay-unit-title") ? article.querySelector(".replay-unit-title").textContent : "",
			text: article.textContent,
			phases: Array.from(article.querySelectorAll("[data-phase]")).map((node) => ({
				phase: node.dataset.phase,
				start: node.dataset.start,
				end: node.dataset.end,
				text: node.textContent,
			})),
			markers: Array.from(article.querySelectorAll("[data-marker]")).map((node) => ({
				marker: node.dataset.marker,
				at: node.dataset.at,
				text: node.textContent,
			})),
		})),
	};`, rootExpr, timeMs)
	return evalValue[replayTimelineRenderView](t, ctx, replayTimelineWithModel(t, sample, body))
}

func replayTimelineNewPlayback(t *testing.T, ctx context.Context, sample map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(sample)
	if err != nil {
		t.Fatalf("encode sample: %v", err)
	}
	expr := fmt.Sprintf(`(() => {
		const model = window.__replayTimelineTest.modelFromWire(%s);
		window.__replayPlayback = { changes: [] };
		window.__replayPlayback.controller = window.__replayTimeline.createPlayback(model, {
			onChange: (snapshot) => { window.__replayPlayback.changes.push(snapshot); },
		});
		return true;
	})()`, string(encoded))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatal("failed to create playback controller")
	}
}

func replayTimelinePlaybackCall(t *testing.T, ctx context.Context, statements string) {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { const pb = window.__replayPlayback.controller; %s return true; })()`,
		statements,
	)
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("playback call failed: %s", statements)
	}
}

func replayTimelinePlaybackState(t *testing.T, ctx context.Context) replayTimelinePlaybackInspect {
	t.Helper()
	return evalValue[replayTimelinePlaybackInspect](t, ctx, `(() => {
		const pb = window.__replayPlayback.controller;
		return {
			timeMs: pb.timeMs,
			playing: pb.playing,
			speedMinutes: pb.speedMinutes,
			changes: window.__replayPlayback.changes.map((change) => ({
				timeMs: change.timeMs,
				playing: change.playing,
				speedMinutes: change.speedMinutes,
			})),
		};
	})()`)
}

func replayTimelineExpectRows(t *testing.T, got, want []replayTimelineRowInspect) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("buildUnitRows returned %d rows, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func replayTimelineCheckCounts(t *testing.T, ctx context.Context, sample map[string]any, cases []replayTimelineCountCase) {
	t.Helper()
	for _, tc := range cases {
		got := replayTimelineCountsAt(t, ctx, sample, replayTimelineMillis(t, tc.At))
		if got != tc.Want {
			t.Errorf("countsAt(%s) = %+v, want %+v", tc.At, got, tc.Want)
		}
	}
}

func replayTimelineExpectPlayback(t *testing.T, ctx context.Context, label string, want replayTimelinePlaybackSnapshot, wantChanges int) {
	t.Helper()
	state := replayTimelinePlaybackState(t, ctx)
	if state.TimeMs != want.TimeMs || state.Playing != want.Playing || state.SpeedMinutes != want.SpeedMinutes {
		t.Errorf("%s: state = %+v, want timeMs %d playing %t speed %d", label, state, want.TimeMs, want.Playing, want.SpeedMinutes)
	}
	if len(state.Changes) != wantChanges {
		t.Fatalf("%s: onChange count = %d, want %d: %+v", label, len(state.Changes), wantChanges, state.Changes)
	}
	if last := state.Changes[wantChanges-1]; last != want {
		t.Errorf("%s: last onChange = %+v, want %+v", label, last, want)
	}
}

func replayTimelineWantRowPhase(t *testing.T, phase, start, end string) replayTimelineRowPhase {
	t.Helper()
	return replayTimelineRowPhase{
		Phase: phase,
		Start: replayTimelineMillis(t, start),
		End:   replayTimelineMillis(t, end),
	}
}

func replayTimelineWantRowMarker(t *testing.T, marker, at string) replayTimelineRowMarker {
	t.Helper()
	return replayTimelineRowMarker{
		Marker: marker,
		At:     replayTimelineMillis(t, at),
	}
}

func replayTimelineWantPhase(t *testing.T, phase, start, end, label string) replayTimelinePhaseView {
	t.Helper()
	return replayTimelinePhaseView{
		Phase: phase,
		Start: replayTimelineISO(t, start),
		End:   replayTimelineISO(t, end),
		Text:  label,
	}
}

func replayTimelineWantMarker(t *testing.T, marker, at, label string) replayTimelineMarkerView {
	t.Helper()
	return replayTimelineMarkerView{
		Marker: marker,
		At:     replayTimelineISO(t, at),
		Text:   label,
	}
}

func replayTimelineUnit(t *testing.T, view replayTimelineRenderView, item string) replayTimelineUnitView {
	t.Helper()
	for _, unit := range view.Units {
		if unit.Item == item {
			return unit
		}
	}
	t.Fatalf("rendered units have no item %s: %+v", item, view.Units)
	return replayTimelineUnitView{}
}

func replayTimelineExpectCurrent(t *testing.T, view replayTimelineRenderView, at string) {
	t.Helper()
	ms := replayTimelineMillis(t, at)
	wantTime := time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
	if view.Current.Time != wantTime {
		t.Errorf("current data-time = %q, want %q", view.Current.Time, wantTime)
	}
	wantText := time.UnixMilli(ms).In(time.Local).Format("2006-01-02 15:04:05")
	if view.Current.Text != wantText {
		t.Errorf("current time text = %q, want %q", view.Current.Text, wantText)
	}
}

// TestReplayTimelineUnitRows checks phase sequences, initial in-progress rows,
// rework without returns, removed statuses and landed and withdrawn markers.
func TestReplayTimelineUnitRows(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-units")
	rows := replayTimelineRows(t, ctx, sample)

	wantRows := []replayTimelineRowInspect{
		{
			ID:       12,
			Title:    "Unit 12",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:05:00+08:00", "2026-12-17T10:30:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:30:00+08:00", "2026-12-17T11:00:00+08:00"),
				replayTimelineWantRowPhase(t, "rework", "2026-12-17T11:00:00+08:00", "2026-12-17T12:00:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T12:00:00+08:00", "2026-12-17T13:00:00+08:00"),
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T13:00:00+08:00", "2026-12-17T14:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{
				replayTimelineWantRowMarker(t, "landed", "2026-12-17T14:00:00+08:00"),
			},
		},
		{
			ID:       13,
			Title:    "Unit 13",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       14,
			Title:    "Unit 14",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:40:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:40:00+08:00", "2026-12-17T11:20:00+08:00"),
				replayTimelineWantRowPhase(t, "rework", "2026-12-17T11:20:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       15,
			Title:    "Unit 15",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:20:00+08:00", "2026-12-17T10:50:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:50:00+08:00", "2026-12-17T11:10:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{
				replayTimelineWantRowMarker(t, "withdrawn", "2026-12-17T11:10:00+08:00"),
			},
		},
		{
			ID:       16,
			Title:    "Unit 16",
			ItemKind: "unit",
			Phases:   []replayTimelineRowPhase{},
			Markers:  []replayTimelineRowMarker{},
		},
		{
			ID:       17,
			Title:    "Unit 17",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:00:00+08:00", "2026-12-17T10:20:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:20:00+08:00", "2026-12-17T10:40:00+08:00"),
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T11:10:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{
				replayTimelineWantRowMarker(t, "landed", "2026-12-17T10:40:00+08:00"),
			},
		},
	}
	if len(rows) != len(wantRows) {
		t.Fatalf("buildUnitRows returned %d rows, want %d: %+v", len(rows), len(wantRows), rows)
	}
	for i, want := range wantRows {
		if !reflect.DeepEqual(rows[i], want) {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want)
		}
	}
}

// TestReplayTimelineRedispatch checks that dispatched changes state only once
// per created or reopened segment, so a second dispatch neither closes the
// current phase nor drops the unit from counts, including when from starts
// after the first dispatch.
func TestReplayTimelineRedispatch(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-redispatch")

	rows := replayTimelineRows(t, ctx, sample)
	wantRows := []replayTimelineRowInspect{
		{
			ID:       18,
			Title:    "Unit 18",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       19,
			Title:    "Unit 19",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:20:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:20:00+08:00", "2026-12-17T11:00:00+08:00"),
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T11:00:00+08:00", "2026-12-17T12:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{
				replayTimelineWantRowMarker(t, "landed", "2026-12-17T12:00:00+08:00"),
			},
		},
	}
	replayTimelineExpectRows(t, rows, wantRows)

	replayTimelineCheckCounts(t, ctx, sample, []replayTimelineCountCase{
		{At: "2026-12-17T10:10:00+08:00", Want: replayTimelineCountsView{InProgress: 2}},
		{At: "2026-12-17T10:20:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Review: 1}},
		{At: "2026-12-17T10:30:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Review: 1}},
		{At: "2026-12-17T10:40:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Review: 1}},
		{At: "2026-12-17T11:00:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Approved: 1}},
		{At: "2026-12-17T11:15:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Approved: 1}},
		{At: "2026-12-17T11:30:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Approved: 1}},
		{At: "2026-12-17T12:00:00+08:00", Want: replayTimelineCountsView{InProgress: 1}},
	})

	t.Run("from starts at a re-dispatch", func(t *testing.T) {
		from := "2026-12-17T10:30:00+08:00"
		fromMs := replayTimelineMillis(t, from)
		windowed := replayTimelineSample(t, "timeline-redispatch")
		windowed["from"] = from
		windowed["initial"] = []any{
			map[string]any{
				"item":   map[string]any{"id": 18, "kind": "unit", "title": "Unit 18", "issue": nil, "status": "started"},
				"status": "started",
				"since":  "2026-12-17T10:10:00+08:00",
				"rework": false,
			},
			map[string]any{
				"item":   map[string]any{"id": 19, "kind": "unit", "title": "Unit 19", "issue": nil, "status": "submitted"},
				"status": "submitted",
				"since":  "2026-12-17T10:20:00+08:00",
				"rework": false,
			},
		}
		rawEvents, ok := windowed["events"].([]any)
		if !ok {
			t.Fatalf("timeline-redispatch events = %T, want array", windowed["events"])
		}
		kept := make([]any, 0, len(rawEvents))
		for _, raw := range rawEvents {
			event, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("timeline-redispatch event = %T, want object", raw)
			}
			shown, ok := event["display_at"].(string)
			if !ok {
				t.Fatalf("timeline-redispatch event %v has no display_at", event["id"])
			}
			if replayTimelineMillis(t, shown) >= fromMs {
				kept = append(kept, event)
			}
		}
		windowed["events"] = kept

		windowedRows := replayTimelineRows(t, ctx, windowed)
		wantWindowed := []replayTimelineRowInspect{
			{
				ID:       18,
				Title:    "Unit 18",
				ItemKind: "unit",
				Phases: []replayTimelineRowPhase{
					replayTimelineWantRowPhase(t, "in-progress", from, "2026-12-17T18:00:00+08:00"),
				},
				Markers: []replayTimelineRowMarker{},
			},
			{
				ID:       19,
				Title:    "Unit 19",
				ItemKind: "unit",
				Phases: []replayTimelineRowPhase{
					replayTimelineWantRowPhase(t, "review", from, "2026-12-17T11:00:00+08:00"),
					replayTimelineWantRowPhase(t, "approved", "2026-12-17T11:00:00+08:00", "2026-12-17T12:00:00+08:00"),
				},
				Markers: []replayTimelineRowMarker{
					replayTimelineWantRowMarker(t, "landed", "2026-12-17T12:00:00+08:00"),
				},
			},
		}
		replayTimelineExpectRows(t, windowedRows, wantWindowed)

		replayTimelineCheckCounts(t, ctx, windowed, []replayTimelineCountCase{
			{At: "2026-12-17T10:40:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Review: 1}},
			{At: "2026-12-17T11:15:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Approved: 1}},
			{At: "2026-12-17T11:30:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Approved: 1}},
			{At: "2026-12-17T12:00:00+08:00", Want: replayTimelineCountsView{InProgress: 1}},
		})
	})
}

// TestReplayTimelineRework checks initial rework, submitted, approved and
// returned phases, approved-to-started and unboarded-to-started rework, and
// that returned, boarded and unboarded do not mark later starts as rework.
func TestReplayTimelineRework(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-rework")

	rows := replayTimelineRows(t, ctx, sample)
	wantRows := []replayTimelineRowInspect{
		{
			ID:       20,
			Title:    "Unit 20",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "rework", "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       21,
			Title:    "Unit 21",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       22,
			Title:    "Unit 22",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       23,
			Title:    "Unit 23",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "rework", "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       24,
			Title:    "Unit 24",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       25,
			Title:    "Unit 25",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:20:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:20:00+08:00", "2026-12-17T11:00:00+08:00"),
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T11:00:00+08:00", "2026-12-17T12:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{
				replayTimelineWantRowMarker(t, "landed", "2026-12-17T12:00:00+08:00"),
			},
		},
		{
			ID:       26,
			Title:    "Unit 26",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:30:00+08:00"),
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T10:30:00+08:00", "2026-12-17T10:40:00+08:00"),
				replayTimelineWantRowPhase(t, "rework", "2026-12-17T10:40:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       27,
			Title:    "Unit 27",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:20:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:20:00+08:00", "2026-12-17T10:30:00+08:00"),
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T10:30:00+08:00", "2026-12-17T10:50:00+08:00"),
				replayTimelineWantRowPhase(t, "rework", "2026-12-17T10:50:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       28,
			Title:    "Unit 28",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "rework", "2026-12-17T10:10:00+08:00", "2026-12-17T10:20:00+08:00"),
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:20:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       29,
			Title:    "Unit 29",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T10:10:00+08:00", "2026-12-17T10:20:00+08:00"),
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:20:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       31,
			Title:    "Unit 31",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
		{
			ID:       32,
			Title:    "Unit 32",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
	}
	replayTimelineExpectRows(t, rows, wantRows)

	replayTimelineCheckCounts(t, ctx, sample, []replayTimelineCountCase{
		{At: "2026-12-17T10:00:00+08:00", Want: replayTimelineCountsView{InProgress: 1, Review: 1, Approved: 3}},
		{At: "2026-12-17T10:10:00+08:00", Want: replayTimelineCountsView{InProgress: 5, Review: 1, Approved: 4}},
		{At: "2026-12-17T10:20:00+08:00", Want: replayTimelineCountsView{InProgress: 5, Review: 3, Approved: 3}},
		{At: "2026-12-17T10:30:00+08:00", Want: replayTimelineCountsView{InProgress: 4, Review: 2, Approved: 5}},
		{At: "2026-12-17T10:40:00+08:00", Want: replayTimelineCountsView{InProgress: 6, Review: 2, Approved: 4}},
		{At: "2026-12-17T10:50:00+08:00", Want: replayTimelineCountsView{InProgress: 7, Review: 2, Approved: 3}},
		{At: "2026-12-17T11:00:00+08:00", Want: replayTimelineCountsView{InProgress: 7, Review: 1, Approved: 4}},
		{At: "2026-12-17T11:15:00+08:00", Want: replayTimelineCountsView{InProgress: 7, Review: 1, Approved: 4}},
		{At: "2026-12-17T11:30:00+08:00", Want: replayTimelineCountsView{InProgress: 7, Review: 1, Approved: 4}},
		{At: "2026-12-17T12:00:00+08:00", Want: replayTimelineCountsView{InProgress: 7, Review: 1, Approved: 3}},
	})
}

// TestReplayTimelineBackfillTimes checks that backfilled events use their
// earlier display time for phases, counts and playback jumps.
func TestReplayTimelineBackfillTimes(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-backfill")

	rows := replayTimelineRows(t, ctx, sample)
	wantRows := []replayTimelineRowInspect{
		{
			ID:       30,
			Title:    "Unit 30",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:30:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:30:00+08:00", "2026-12-17T11:00:00+08:00"),
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T11:00:00+08:00", "2026-12-17T18:00:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{},
		},
	}
	replayTimelineExpectRows(t, rows, wantRows)

	replayTimelineCheckCounts(t, ctx, sample, []replayTimelineCountCase{
		{At: "2026-12-17T10:20:00+08:00", Want: replayTimelineCountsView{InProgress: 1}},
		{At: "2026-12-17T10:30:00+08:00", Want: replayTimelineCountsView{Review: 1}},
		{At: "2026-12-17T10:40:00+08:00", Want: replayTimelineCountsView{Review: 1}},
		{At: "2026-12-17T11:00:00+08:00", Want: replayTimelineCountsView{Approved: 1}},
		{At: "2026-12-17T12:05:00+08:00", Want: replayTimelineCountsView{Approved: 1}},
	})

	encoded, err := json.Marshal(sample)
	if err != nil {
		t.Fatalf("encode sample: %v", err)
	}
	steps := evalValue[[]replayTimelineStep](t, ctx, fmt.Sprintf(`(() => {
		const model = window.__replayTimelineTest.modelFromWire(%s);
		const pb = window.__replayTimeline.createPlayback(model, {});
		const out = [];
		const jump = (step, move) => { move(); out.push({ step, timeMs: pb.timeMs }); };
		jump("next from 10:00", () => pb.next());
		jump("next from 10:05", () => pb.next());
		jump("next from 10:10", () => pb.next());
		jump("next from 10:30", () => pb.next());
		jump("prev from 11:00", () => pb.prev());
		jump("prev from 10:30", () => pb.prev());
		return out;
	})()`, string(encoded)))
	want := []replayTimelineStep{
		{"next from 10:00", replayTimelineMillis(t, "2026-12-17T10:05:00+08:00")},
		{"next from 10:05", replayTimelineMillis(t, "2026-12-17T10:10:00+08:00")},
		{"next from 10:10", replayTimelineMillis(t, "2026-12-17T10:30:00+08:00")},
		{"next from 10:30", replayTimelineMillis(t, "2026-12-17T11:00:00+08:00")},
		{"prev from 11:00", replayTimelineMillis(t, "2026-12-17T10:30:00+08:00")},
		{"prev from 10:30", replayTimelineMillis(t, "2026-12-17T10:10:00+08:00")},
	}
	if !reflect.DeepEqual(steps, want) {
		t.Errorf("prev/next steps = %+v, want %+v", steps, want)
	}
}

// TestReplayTimelineCompletedMarker checks an approved piece marked completed
// in rows and rendering, with no phase after completion.
func TestReplayTimelineCompletedMarker(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-completed")

	rows := replayTimelineRows(t, ctx, sample)
	wantRows := []replayTimelineRowInspect{
		{
			ID:       40,
			Title:    "Unit 40",
			ItemKind: "unit",
			Phases: []replayTimelineRowPhase{
				replayTimelineWantRowPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:30:00+08:00"),
				replayTimelineWantRowPhase(t, "review", "2026-12-17T10:30:00+08:00", "2026-12-17T10:50:00+08:00"),
				replayTimelineWantRowPhase(t, "approved", "2026-12-17T10:50:00+08:00", "2026-12-17T11:30:00+08:00"),
			},
			Markers: []replayTimelineRowMarker{
				replayTimelineWantRowMarker(t, "completed", "2026-12-17T11:30:00+08:00"),
			},
		},
	}
	replayTimelineExpectRows(t, rows, wantRows)

	view := replayTimelineRenderAt(t, ctx, sample, "document", "2026-12-17T12:00:00+08:00")
	if view.Counts != (replayTimelineCountsView{}) {
		t.Errorf("12:00 counts = %+v, want zero", view.Counts)
	}
	unit := replayTimelineUnit(t, view, "40")
	wantPhases := []replayTimelinePhaseView{
		replayTimelineWantPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:30:00+08:00", "In progress"),
		replayTimelineWantPhase(t, "review", "2026-12-17T10:30:00+08:00", "2026-12-17T10:50:00+08:00", "Waiting for review"),
		replayTimelineWantPhase(t, "approved", "2026-12-17T10:50:00+08:00", "2026-12-17T11:30:00+08:00", "Approved, waiting to land"),
	}
	if !reflect.DeepEqual(unit.Phases, wantPhases) {
		t.Errorf("12:00 unit 40 phases = %+v, want %+v", unit.Phases, wantPhases)
	}
	wantMarkers := []replayTimelineMarkerView{
		replayTimelineWantMarker(t, "completed", "2026-12-17T11:30:00+08:00", "Completed"),
	}
	if !reflect.DeepEqual(unit.Markers, wantMarkers) {
		t.Errorf("12:00 unit 40 markers = %+v, want %+v", unit.Markers, wantMarkers)
	}
}

// TestReplayCountsAt checks opening counts, the approved and restarted rework
// transitions, and that Returned statuses are not counted anywhere.
func TestReplayCountsAt(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)

	t.Run("counts sequence", func(t *testing.T) {
		sample := replayTimelineSample(t, "timeline-counts")
		cases := []struct {
			at   string
			want replayTimelineCountsView
		}{
			{"2026-12-17T14:00:00+08:00", replayTimelineCountsView{InProgress: 3, Review: 2, Approved: 1}},
			{"2026-12-17T14:29:59+08:00", replayTimelineCountsView{InProgress: 3, Review: 2, Approved: 1}},
			{"2026-12-17T14:30:00+08:00", replayTimelineCountsView{InProgress: 3, Review: 1, Approved: 2}},
			{"2026-12-17T14:59:59+08:00", replayTimelineCountsView{InProgress: 3, Review: 1, Approved: 2}},
			{"2026-12-17T15:00:00+08:00", replayTimelineCountsView{InProgress: 4, Review: 1, Approved: 1}},
			{"2026-12-17T17:59:00+08:00", replayTimelineCountsView{InProgress: 4, Review: 1, Approved: 1}},
		}
		for _, tc := range cases {
			got := replayTimelineCountsAt(t, ctx, sample, replayTimelineMillis(t, tc.at))
			if got != tc.want {
				t.Errorf("countsAt(%s) = %+v, want %+v", tc.at, got, tc.want)
			}
		}
	})

	t.Run("returned and rework statuses", func(t *testing.T) {
		sample := replayTimelineSample(t, "timeline-units")
		cases := []struct {
			at   string
			want replayTimelineCountsView
		}{
			{"2026-12-17T10:00:00+08:00", replayTimelineCountsView{InProgress: 2}},
			{"2026-12-17T11:05:00+08:00", replayTimelineCountsView{InProgress: 1, Review: 2}},
			{"2026-12-17T11:12:00+08:00", replayTimelineCountsView{InProgress: 2, Review: 1}},
			{"2026-12-17T11:20:00+08:00", replayTimelineCountsView{InProgress: 4}},
			{"2026-12-17T13:30:00+08:00", replayTimelineCountsView{InProgress: 3, Approved: 1}},
		}
		for _, tc := range cases {
			got := replayTimelineCountsAt(t, ctx, sample, replayTimelineMillis(t, tc.at))
			if got != tc.want {
				t.Errorf("countsAt(%s) = %+v, want %+v", tc.at, got, tc.want)
			}
		}
	})
}

// TestReplayPlaybackSpeedSeekPauseAndStop checks each playback speed, pause,
// seeking, and stopping at the end of the model range.
func TestReplayPlaybackSpeedSeekPauseAndStop(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-playback")
	fromMs := replayTimelineMillis(t, "2026-12-17T10:00:00+08:00")
	toMs := replayTimelineMillis(t, "2026-12-17T18:00:00+08:00")

	for _, speed := range []int{1, 3, 10, 60} {
		replayTimelineNewPlayback(t, ctx, sample)
		replayTimelinePlaybackCall(t, ctx, fmt.Sprintf(`pb.setSpeed(%d); pb.play();`, speed))
		if err := browser.Advance(ctx, time.Second); err != nil {
			t.Fatalf("advance one second at speed %d: %v", speed, err)
		}
		state := replayTimelinePlaybackState(t, ctx)
		want := fromMs + int64(speed)*int64(time.Minute/time.Millisecond)
		if state.TimeMs != want {
			t.Errorf("speed %d after 1s: timeMs = %d, want %d", speed, state.TimeMs, want)
		}
		if !state.Playing || state.SpeedMinutes != speed {
			t.Errorf("speed %d state = %+v, want playing at that speed", speed, state)
		}
		replayTimelinePlaybackCall(t, ctx, `pb.pause();`)
	}

	replayTimelineNewPlayback(t, ctx, sample)
	initial := replayTimelinePlaybackState(t, ctx)
	if initial.TimeMs != fromMs || initial.Playing || initial.SpeedMinutes != 1 || len(initial.Changes) != 0 {
		t.Errorf("initial playback state = %+v, want from, paused, speed 1 and no changes", initial)
	}
	replayTimelinePlaybackCall(t, ctx, `pb.setSpeed("3"); pb.play();`)
	if err := browser.Advance(ctx, 10*time.Second); err != nil {
		t.Fatalf("advance 10 seconds: %v", err)
	}
	state := replayTimelinePlaybackState(t, ctx)
	wantAfter10 := fromMs + int64(30*time.Minute/time.Millisecond)
	if state.TimeMs != wantAfter10 || !state.Playing {
		t.Errorf("after 10s at 3m/s: state = %+v, want timeMs %d and playing", state, wantAfter10)
	}
	if len(state.Changes) == 0 {
		t.Fatal("playback onChange was not called")
	}
	last := state.Changes[len(state.Changes)-1]
	if last.TimeMs != wantAfter10 || !last.Playing || last.SpeedMinutes != 3 {
		t.Errorf("last onChange = %+v, want timeMs %d playing speed 3", last, wantAfter10)
	}

	replayTimelinePlaybackCall(t, ctx, `pb.pause();`)
	if err := browser.Advance(ctx, 10*time.Second); err != nil {
		t.Fatalf("advance while paused: %v", err)
	}
	paused := replayTimelinePlaybackState(t, ctx)
	if paused.TimeMs != wantAfter10 || paused.Playing {
		t.Errorf("after pause and advance: state = %+v, want timeMs %d paused", paused, wantAfter10)
	}

	wantSeek := replayTimelineMillis(t, "2026-12-17T15:00:00+08:00")
	replayTimelinePlaybackCall(t, ctx, fmt.Sprintf(`pb.seek(%d);`, wantSeek))
	seeked := replayTimelinePlaybackState(t, ctx)
	if seeked.TimeMs != wantSeek || seeked.Playing {
		t.Errorf("after seek: state = %+v, want timeMs %d paused", seeked, wantSeek)
	}

	seventeen := replayTimelineMillis(t, "2026-12-17T17:00:00+08:00")
	replayTimelinePlaybackCall(t, ctx, fmt.Sprintf(`pb.seek(%d); pb.setSpeed(60); pb.play();`, seventeen))
	if err := browser.Advance(ctx, time.Second); err != nil {
		t.Fatalf("advance to exact end: %v", err)
	}
	ended := replayTimelinePlaybackState(t, ctx)
	if ended.TimeMs != toMs || ended.Playing {
		t.Errorf("at exact to: state = %+v, want timeMs %d paused", ended, toMs)
	}
	changesAtEnd := len(ended.Changes)
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("advance after stop: %v", err)
	}
	afterStop := replayTimelinePlaybackState(t, ctx)
	if afterStop.TimeMs != toMs || afterStop.Playing || len(afterStop.Changes) != changesAtEnd {
		t.Errorf("after advancing past stop: state = %+v, want unchanged time %d, paused and %d changes", afterStop, toMs, changesAtEnd)
	}

	thirty := replayTimelineMillis(t, "2026-12-17T17:30:00+08:00")
	replayTimelinePlaybackCall(t, ctx, fmt.Sprintf(`pb.seek(%d); pb.play();`, thirty))
	if err := browser.Advance(ctx, time.Second); err != nil {
		t.Fatalf("advance past end: %v", err)
	}
	clamped := replayTimelinePlaybackState(t, ctx)
	if clamped.TimeMs != toMs || clamped.Playing {
		t.Errorf("overshoot: state = %+v, want clamped to %d and paused", clamped, toMs)
	}
}

// TestReplayPlaybackPrevNextEvents checks jumping to the nearest event strictly
// before or after the current time and the range boundaries.
func TestReplayPlaybackPrevNextEvents(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-playback")
	encoded, err := json.Marshal(sample)
	if err != nil {
		t.Fatalf("encode sample: %v", err)
	}
	steps := evalValue[[]replayTimelineStep](t, ctx, fmt.Sprintf(`(() => {
		const model = window.__replayTimelineTest.modelFromWire(%s);
		const pb = window.__replayTimeline.createPlayback(model, {});
		const at = (value) => new Date(value).getTime();
		const out = [];
		const record = (step) => { out.push({ step, timeMs: pb.timeMs }); };
		pb.seek(at("2026-12-17T14:30:00+08:00"));
		record("seek 14:30");
		pb.next();
		record("next from 14:30");
		pb.prev();
		record("prev from 14:47");
		pb.seek(at("2026-12-17T14:47:00+08:00"));
		pb.prev();
		record("prev from exact 14:47");
		pb.seek(at("2026-12-17T14:12:00+08:00"));
		pb.prev();
		record("prev from exact 14:12");
		pb.seek(at("2026-12-17T14:12:00+08:00"));
		pb.next();
		record("next from exact 14:12");
		pb.seek(at("2026-12-17T10:00:00+08:00"));
		pb.prev();
		record("prev from start");
		pb.next();
		record("next from start");
		pb.seek(at("2026-12-17T18:00:00+08:00"));
		pb.prev();
		record("prev from to");
		pb.seek(at("2026-12-17T18:00:00+08:00"));
		pb.next();
		record("next from to");
		return out;
	})()`, string(encoded)))
	want := []replayTimelineStep{
		{"seek 14:30", replayTimelineMillis(t, "2026-12-17T14:30:00+08:00")},
		{"next from 14:30", replayTimelineMillis(t, "2026-12-17T14:47:00+08:00")},
		{"prev from 14:47", replayTimelineMillis(t, "2026-12-17T14:12:00+08:00")},
		{"prev from exact 14:47", replayTimelineMillis(t, "2026-12-17T14:12:00+08:00")},
		{"prev from exact 14:12", replayTimelineMillis(t, "2026-12-17T13:00:00+08:00")},
		{"next from exact 14:12", replayTimelineMillis(t, "2026-12-17T14:47:00+08:00")},
		{"prev from start", replayTimelineMillis(t, "2026-12-17T10:00:00+08:00")},
		{"next from start", replayTimelineMillis(t, "2026-12-17T10:05:00+08:00")},
		{"prev from to", replayTimelineMillis(t, "2026-12-17T17:50:00+08:00")},
		{"next from to", replayTimelineMillis(t, "2026-12-17T18:00:00+08:00")},
	}
	if !reflect.DeepEqual(steps, want) {
		t.Errorf("prev/next steps = %+v, want %+v", steps, want)
	}
}

// TestReplayPlaybackOnChange checks that play, setSpeed, pause, seek, prev and
// next each notify onChange once with the controller's new state, and that
// advancing while paused notifies nothing.
func TestReplayPlaybackOnChange(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-playback")
	fromMs := replayTimelineMillis(t, "2026-12-17T10:00:00+08:00")

	replayTimelineNewPlayback(t, ctx, sample)
	initial := replayTimelinePlaybackState(t, ctx)
	if initial.TimeMs != fromMs || initial.Playing || initial.SpeedMinutes != 1 || len(initial.Changes) != 0 {
		t.Fatalf("initial playback state = %+v, want from, paused, speed 1 and no changes", initial)
	}

	replayTimelinePlaybackCall(t, ctx, `pb.setSpeed(3);`)
	replayTimelineExpectPlayback(t, ctx, "setSpeed", replayTimelinePlaybackSnapshot{
		TimeMs: fromMs, Playing: false, SpeedMinutes: 3,
	}, 1)

	replayTimelinePlaybackCall(t, ctx, `pb.play();`)
	replayTimelineExpectPlayback(t, ctx, "play", replayTimelinePlaybackSnapshot{
		TimeMs: fromMs, Playing: true, SpeedMinutes: 3,
	}, 2)

	if err := browser.Advance(ctx, time.Second); err != nil {
		t.Fatalf("advance one second: %v", err)
	}
	afterTick := replayTimelineMillis(t, "2026-12-17T10:03:00+08:00")
	replayTimelineExpectPlayback(t, ctx, "tick", replayTimelinePlaybackSnapshot{
		TimeMs: afterTick, Playing: true, SpeedMinutes: 3,
	}, 3)

	replayTimelinePlaybackCall(t, ctx, `pb.pause();`)
	replayTimelineExpectPlayback(t, ctx, "pause", replayTimelinePlaybackSnapshot{
		TimeMs: afterTick, Playing: false, SpeedMinutes: 3,
	}, 4)

	if err := browser.Advance(ctx, 2*time.Second); err != nil {
		t.Fatalf("advance while paused: %v", err)
	}
	replayTimelineExpectPlayback(t, ctx, "advance while paused", replayTimelinePlaybackSnapshot{
		TimeMs: afterTick, Playing: false, SpeedMinutes: 3,
	}, 4)

	seekMs := replayTimelineMillis(t, "2026-12-17T14:30:00+08:00")
	replayTimelinePlaybackCall(t, ctx, fmt.Sprintf(`pb.seek(%d);`, seekMs))
	replayTimelineExpectPlayback(t, ctx, "seek", replayTimelinePlaybackSnapshot{
		TimeMs: seekMs, Playing: false, SpeedMinutes: 3,
	}, 5)

	replayTimelinePlaybackCall(t, ctx, `pb.next();`)
	nextMs := replayTimelineMillis(t, "2026-12-17T14:47:00+08:00")
	replayTimelineExpectPlayback(t, ctx, "next", replayTimelinePlaybackSnapshot{
		TimeMs: nextMs, Playing: false, SpeedMinutes: 3,
	}, 6)

	replayTimelinePlaybackCall(t, ctx, `pb.prev();`)
	prevMs := replayTimelineMillis(t, "2026-12-17T14:12:00+08:00")
	replayTimelineExpectPlayback(t, ctx, "prev", replayTimelinePlaybackSnapshot{
		TimeMs: prevMs, Playing: false, SpeedMinutes: 3,
	}, 7)
}

// TestReplayPlaybackDestroy checks that destroying a playing controller stops
// the timer, reports playing false once and leaves the time and change count
// fixed afterwards.
func TestReplayPlaybackDestroy(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-playback")
	fromMs := replayTimelineMillis(t, "2026-12-17T10:00:00+08:00")

	replayTimelineNewPlayback(t, ctx, sample)
	replayTimelinePlaybackCall(t, ctx, `pb.play();`)
	if err := browser.Advance(ctx, time.Second); err != nil {
		t.Fatalf("advance one second: %v", err)
	}
	afterOne := fromMs + int64(time.Minute/time.Millisecond)
	replayTimelineExpectPlayback(t, ctx, "after one second", replayTimelinePlaybackSnapshot{
		TimeMs: afterOne, Playing: true, SpeedMinutes: 1,
	}, 2)

	replayTimelinePlaybackCall(t, ctx, `pb.destroy();`)
	replayTimelineExpectPlayback(t, ctx, "after destroy", replayTimelinePlaybackSnapshot{
		TimeMs: afterOne, Playing: false, SpeedMinutes: 1,
	}, 3)

	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("advance after destroy: %v", err)
	}
	replayTimelineExpectPlayback(t, ctx, "after advancing destroyed", replayTimelinePlaybackSnapshot{
		TimeMs: afterOne, Playing: false, SpeedMinutes: 1,
	}, 3)
}

// TestReplayTimelineRender checks rendered counts, unit phases, markers and the
// current time at the opening, middle and final playback positions.
func TestReplayTimelineRender(t *testing.T) {
	t.Parallel()
	ctx := openReplayTimelinePage(t)
	sample := replayTimelineSample(t, "timeline-units")

	opening := replayTimelineRenderAt(t, ctx, sample, "document", "2026-12-17T10:00:00+08:00")
	if opening.Counts != (replayTimelineCountsView{InProgress: 2}) {
		t.Errorf("opening counts = %+v, want 2 in progress", opening.Counts)
	}
	replayTimelineExpectCurrent(t, opening, "2026-12-17T10:00:00+08:00")
	openingItems := make([]string, 0, len(opening.Units))
	for _, unit := range opening.Units {
		openingItems = append(openingItems, unit.Item)
	}
	if want := []string{"12", "13", "14", "15", "16", "17"}; !slices.Equal(openingItems, want) {
		t.Errorf("rendered unit order = %v, want %v", openingItems, want)
	}
	opening13 := replayTimelineUnit(t, opening, "13")
	wantOpening13 := []replayTimelinePhaseView{
		replayTimelineWantPhase(t, "in-progress", "2026-12-17T10:00:00+08:00", "2026-12-17T10:00:00+08:00", "In progress"),
	}
	if !reflect.DeepEqual(opening13.Phases, wantOpening13) {
		t.Errorf("opening unit 13 phases = %+v, want %+v", opening13.Phases, wantOpening13)
	}
	opening12 := replayTimelineUnit(t, opening, "12")
	if len(opening12.Phases) != 0 || len(opening12.Markers) != 0 {
		t.Errorf("opening unit 12 = %+v, want no phases or markers yet", opening12)
	}

	mid := replayTimelineRenderAt(t, ctx, sample, "document", "2026-12-17T13:30:00+08:00")
	if mid.Counts != (replayTimelineCountsView{InProgress: 3, Approved: 1}) {
		t.Errorf("13:30 counts = %+v, want 3 in progress and 1 approved", mid.Counts)
	}
	replayTimelineExpectCurrent(t, mid, "2026-12-17T13:30:00+08:00")

	mid12 := replayTimelineUnit(t, mid, "12")
	wantMid12 := []replayTimelinePhaseView{
		replayTimelineWantPhase(t, "in-progress", "2026-12-17T10:05:00+08:00", "2026-12-17T10:30:00+08:00", "In progress"),
		replayTimelineWantPhase(t, "review", "2026-12-17T10:30:00+08:00", "2026-12-17T11:00:00+08:00", "Waiting for review"),
		replayTimelineWantPhase(t, "rework", "2026-12-17T11:00:00+08:00", "2026-12-17T12:00:00+08:00", "Rework"),
		replayTimelineWantPhase(t, "review", "2026-12-17T12:00:00+08:00", "2026-12-17T13:00:00+08:00", "Waiting for review"),
		replayTimelineWantPhase(t, "approved", "2026-12-17T13:00:00+08:00", "2026-12-17T13:30:00+08:00", "Approved, waiting to land"),
	}
	if !reflect.DeepEqual(mid12.Phases, wantMid12) {
		t.Errorf("13:30 unit 12 phases = %+v, want %+v", mid12.Phases, wantMid12)
	}
	if len(mid12.Markers) != 0 {
		t.Errorf("13:30 unit 12 markers = %+v, want none before landing", mid12.Markers)
	}
	if mid12.Title != "Unit 12" {
		t.Errorf("unit 12 title = %q, want Unit 12", mid12.Title)
	}

	mid14 := replayTimelineUnit(t, mid, "14")
	wantMid14 := []replayTimelinePhaseView{
		replayTimelineWantPhase(t, "in-progress", "2026-12-17T10:10:00+08:00", "2026-12-17T10:40:00+08:00", "In progress"),
		replayTimelineWantPhase(t, "review", "2026-12-17T10:40:00+08:00", "2026-12-17T11:20:00+08:00", "Waiting for review"),
		replayTimelineWantPhase(t, "rework", "2026-12-17T11:20:00+08:00", "2026-12-17T13:30:00+08:00", "Rework"),
	}
	if !reflect.DeepEqual(mid14.Phases, wantMid14) {
		t.Errorf("13:30 unit 14 phases = %+v, want %+v", mid14.Phases, wantMid14)
	}

	mid15 := replayTimelineUnit(t, mid, "15")
	wantMid15Markers := []replayTimelineMarkerView{
		replayTimelineWantMarker(t, "withdrawn", "2026-12-17T11:10:00+08:00", "Withdrawn"),
	}
	if !reflect.DeepEqual(mid15.Markers, wantMid15Markers) {
		t.Errorf("13:30 unit 15 markers = %+v, want %+v", mid15.Markers, wantMid15Markers)
	}

	mid16 := replayTimelineUnit(t, mid, "16")
	if len(mid16.Phases) != 0 || len(mid16.Markers) != 0 {
		t.Errorf("13:30 unit 16 = %+v, want no phases or markers", mid16)
	}

	mid17 := replayTimelineUnit(t, mid, "17")
	wantMid17 := []replayTimelinePhaseView{
		replayTimelineWantPhase(t, "in-progress", "2026-12-17T10:00:00+08:00", "2026-12-17T10:20:00+08:00", "In progress"),
		replayTimelineWantPhase(t, "review", "2026-12-17T10:20:00+08:00", "2026-12-17T10:40:00+08:00", "Waiting for review"),
		replayTimelineWantPhase(t, "in-progress", "2026-12-17T11:10:00+08:00", "2026-12-17T13:30:00+08:00", "In progress"),
	}
	if !reflect.DeepEqual(mid17.Phases, wantMid17) {
		t.Errorf("13:30 unit 17 phases = %+v, want %+v", mid17.Phases, wantMid17)
	}
	wantMid17Marker := []replayTimelineMarkerView{
		replayTimelineWantMarker(t, "landed", "2026-12-17T10:40:00+08:00", "Landed"),
	}
	if !reflect.DeepEqual(mid17.Markers, wantMid17Marker) {
		t.Errorf("13:30 unit 17 markers = %+v, want %+v", mid17.Markers, wantMid17Marker)
	}

	final := replayTimelineRenderAt(t, ctx, sample, `document.getElementById("replay-playback")`, "2026-12-17T15:00:00+08:00")
	if final.Counts != (replayTimelineCountsView{InProgress: 3}) {
		t.Errorf("15:00 counts = %+v, want 3 in progress", final.Counts)
	}
	replayTimelineExpectCurrent(t, final, "2026-12-17T15:00:00+08:00")
	final12 := replayTimelineUnit(t, final, "12")
	wantFinal12 := []replayTimelinePhaseView{
		replayTimelineWantPhase(t, "in-progress", "2026-12-17T10:05:00+08:00", "2026-12-17T10:30:00+08:00", "In progress"),
		replayTimelineWantPhase(t, "review", "2026-12-17T10:30:00+08:00", "2026-12-17T11:00:00+08:00", "Waiting for review"),
		replayTimelineWantPhase(t, "rework", "2026-12-17T11:00:00+08:00", "2026-12-17T12:00:00+08:00", "Rework"),
		replayTimelineWantPhase(t, "review", "2026-12-17T12:00:00+08:00", "2026-12-17T13:00:00+08:00", "Waiting for review"),
		replayTimelineWantPhase(t, "approved", "2026-12-17T13:00:00+08:00", "2026-12-17T14:00:00+08:00", "Approved, waiting to land"),
	}
	if !reflect.DeepEqual(final12.Phases, wantFinal12) {
		t.Errorf("15:00 unit 12 phases = %+v, want %+v", final12.Phases, wantFinal12)
	}
	wantFinal12Markers := []replayTimelineMarkerView{
		replayTimelineWantMarker(t, "landed", "2026-12-17T14:00:00+08:00", "Landed"),
	}
	if !reflect.DeepEqual(final12.Markers, wantFinal12Markers) {
		t.Errorf("15:00 unit 12 markers = %+v, want %+v", final12.Markers, wantFinal12Markers)
	}
	final13 := replayTimelineUnit(t, final, "13")
	wantFinal13 := []replayTimelinePhaseView{
		replayTimelineWantPhase(t, "in-progress", "2026-12-17T10:00:00+08:00", "2026-12-17T15:00:00+08:00", "In progress"),
	}
	if !reflect.DeepEqual(final13.Phases, wantFinal13) {
		t.Errorf("15:00 unit 13 phases = %+v, want %+v", final13.Phases, wantFinal13)
	}
	final14 := replayTimelineUnit(t, final, "14")
	if final14.Phases[len(final14.Phases)-1].End != replayTimelineISO(t, "2026-12-17T15:00:00+08:00") {
		t.Errorf("15:00 unit 14 last phase = %+v, want end 15:00", final14.Phases[len(final14.Phases)-1])
	}
	final17 := replayTimelineUnit(t, final, "17")
	if final17.Phases[len(final17.Phases)-1].End != replayTimelineISO(t, "2026-12-17T15:00:00+08:00") {
		t.Errorf("15:00 unit 17 last phase = %+v, want end 15:00", final17.Phases[len(final17.Phases)-1])
	}
}
