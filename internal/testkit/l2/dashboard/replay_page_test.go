package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

type replayPageCountsView struct {
	InProgress string `json:"inProgress"`
	Review     string `json:"review"`
	Approved   string `json:"approved"`
}

type replayPagePhaseView struct {
	Phase string `json:"phase"`
	Start string `json:"start"`
	End   string `json:"end"`
	Text  string `json:"text"`
}

type replayPageMarkerView struct {
	Marker string `json:"marker"`
	At     string `json:"at"`
	Text   string `json:"text"`
}

type replayPageUnitView struct {
	Item    string                 `json:"item"`
	Title   string                 `json:"title"`
	Text    string                 `json:"text"`
	Phases  []replayPagePhaseView  `json:"phases"`
	Markers []replayPageMarkerView `json:"markers"`
}

type replayPageEntryFields struct {
	Time       string `json:"time"`
	Session    string `json:"session"`
	Action     string `json:"action"`
	Item       string `json:"item"`
	Reason     string `json:"reason"`
	Causes     string `json:"causes"`
	Text       string `json:"text"`
	WaitKind   string `json:"waitKind"`
	WaitTarget string `json:"waitTarget"`
}

type replayPageEntryView struct {
	Kind       string                `json:"kind"`
	ID         string                `json:"id"`
	At         string                `json:"at"`
	Part       string                `json:"part"`
	Text       string                `json:"text"`
	Backfilled bool                  `json:"backfilled"`
	Fields     replayPageEntryFields `json:"fields"`
}

type replayPageElementView struct {
	Kind   string `json:"kind"`
	Level  string `json:"level"`
	WaitID string `json:"waitId"`
	Start  string `json:"start"`
	End    string `json:"end"`
	Day    string `json:"day"`
	Text   string `json:"text"`
}

type replayPageSessionView struct {
	Session  string                  `json:"session"`
	Elements []replayPageElementView `json:"elements"`
}

type replayPageRect struct {
	Left   float64 `json:"left"`
	Top    float64 `json:"top"`
	Right  float64 `json:"right"`
	Bottom float64 `json:"bottom"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type replayPageOverlapView struct {
	BusyStart     string         `json:"busyStart"`
	BusyEnd       string         `json:"busyEnd"`
	BusyRect      replayPageRect `json:"busyRect"`
	BusyZIndex    string         `json:"busyZIndex"`
	OverlapWidth  float64        `json:"overlapWidth"`
	OverlapHeight float64        `json:"overlapHeight"`
	HitKind       string         `json:"hitKind"`
	HitWaitID     string         `json:"hitWaitId"`
	HitTag        string         `json:"hitTag"`
}

type replayPageTrackGeometry struct {
	Track           replayPageRect          `json:"track"`
	WaitRect        replayPageRect          `json:"waitRect"`
	Position        string                  `json:"position"`
	Visibility      string                  `json:"visibility"`
	Opacity         string                  `json:"opacity"`
	Display         string                  `json:"display"`
	ZIndex          string                  `json:"zIndex"`
	PointerEvents   string                  `json:"pointerEvents"`
	BackgroundColor string                  `json:"backgroundColor"`
	BorderTopWidth  string                  `json:"borderTopWidth"`
	WaitID          string                  `json:"waitId"`
	Overlaps        []replayPageOverlapView `json:"overlaps"`
}

const replayPageTrackGeometryScript = `((session, waitId) => (async () => {
  const row = Array.from(document.querySelectorAll("#replay-sessions article.replay-session"))
    .find((node) => node.dataset.session === session);
  if (!row) throw new Error("session row not found");
  const track = row.querySelector(".session-track");
  const wait = row.querySelector('[data-kind="wait"][data-wait-id="' + waitId + '"]');
  if (!track || !wait) throw new Error("track or wait segment not found");
  track.scrollIntoView({ block: "center", inline: "nearest" });
  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))));
  const rect = (node) => {
    const r = node.getBoundingClientRect();
    return { left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height };
  };
  const waitRect = rect(wait);
  const trackRect = rect(track);
  const style = getComputedStyle(wait);
  const overlaps = Array.from(row.querySelectorAll('[data-kind="busy"]')).map((busy) => {
    const busyRect = rect(busy);
    const busyStyle = getComputedStyle(busy);
    const left = Math.max(waitRect.left, busyRect.left);
    const right = Math.min(waitRect.right, busyRect.right);
    const top = Math.max(waitRect.top, busyRect.top);
    const bottom = Math.min(waitRect.bottom, busyRect.bottom);
    let hit = null;
    if (right > left && bottom > top) {
      hit = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
    }
    return {
      busyStart: busy.dataset.start || "",
      busyEnd: busy.dataset.end || "",
      busyRect: busyRect,
      busyZIndex: busyStyle.zIndex,
      overlapWidth: Math.max(0, right - left),
      overlapHeight: Math.max(0, bottom - top),
      hitKind: hit && hit.dataset ? (hit.dataset.kind || "") : "",
      hitWaitId: hit && hit.dataset ? (hit.dataset.waitId || "") : "",
      hitTag: hit ? hit.tagName : "",
    };
  });
  return {
    track: trackRect,
    waitRect: waitRect,
    position: style.position,
    visibility: style.visibility,
    opacity: style.opacity,
    display: style.display,
    zIndex: style.zIndex,
    pointerEvents: style.pointerEvents,
    backgroundColor: style.backgroundColor,
    borderTopWidth: style.borderTopWidth,
    waitId: wait.dataset.waitId || "",
    overlaps: overlaps,
  };
})())(%s, %s)`

const replayPageCountsScript = `(() => {
  const value = (name) => {
    const node = document.querySelector('#replay-counts [data-count="' + name + '"] .count-value');
    return node ? (node.textContent || "") : "";
  };
  return { inProgress: value("in-progress"), review: value("review"), approved: value("approved") };
})()`

const replayPageUnitsScript = `Array.from(document.querySelectorAll("#replay-units article.replay-unit")).map((row) => ({
  item: row.dataset.item || "",
  title: row.querySelector(".replay-unit-title") ? row.querySelector(".replay-unit-title").textContent || "" : "",
  text: row.textContent || "",
  phases: Array.from(row.querySelectorAll("[data-phase]")).map((node) => ({
    phase: node.dataset.phase || "",
    start: node.dataset.start || "",
    end: node.dataset.end || "",
    text: node.textContent || "",
  })),
  markers: Array.from(row.querySelectorAll("[data-marker]")).map((node) => ({
    marker: node.dataset.marker || "",
    at: node.dataset.at || "",
    text: node.textContent || "",
  })),
}))`

const replayPageEntriesScript = `Array.from(document.querySelectorAll("#replay-events article.replay-entry")).map((article) => {
  const fields = {};
  for (const node of article.querySelectorAll("[data-field]")) {
    fields[node.dataset.field] = node.textContent || "";
  }
  const part = article.querySelector("[data-part]");
  return {
    kind: article.dataset.kind || "",
    id: article.dataset.id || "",
    at: article.dataset.at || "",
    part: part ? (part.dataset.part || "") : "",
    text: article.textContent || "",
    backfilled: Boolean(article.querySelector('[data-backfilled="true"]')),
    fields: {
      time: fields.time || "",
      session: fields.session || "",
      action: fields.action || "",
      item: fields.item || "",
      reason: fields.reason || "",
      causes: fields.causes || "",
      text: fields.text || "",
      waitKind: fields["wait-kind"] || "",
      waitTarget: fields["wait-target"] || "",
    },
  };
})`

const replayPageSessionsScript = `Array.from(document.querySelectorAll("#replay-sessions article.replay-session")).map((row) => ({
  session: row.dataset.session || "",
  elements: Array.from(row.querySelectorAll("[data-kind]")).map((node) => ({
    kind: node.dataset.kind || "",
    level: node.dataset.level || "",
    waitId: node.dataset.waitId || "",
    start: node.dataset.start || "",
    end: node.dataset.end || "",
    day: node.dataset.day || "",
    text: node.textContent || "",
  })),
}))`

func replayPageCopyConfig(c *host.Config) {
	c.External.PollInterval = 24 * time.Hour
	c.Reconcile.Interval = 24 * time.Hour
}

func replayPageHarness(t *testing.T, projects ...string) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(replayPageCopyConfig))
	h.Start()
	for _, project := range projects {
		h.Register(project)
	}
	h.Settle()
	return h
}

func replayPageBrowser(t *testing.T) context.Context {
	t.Helper()
	return browser.New(t, browser.WithManualTimers())
}

func replayPageURL(base, project string, from, to time.Time) string {
	params := url.Values{}
	if project != "" {
		params.Set("project", project)
	}
	if !from.IsZero() {
		params.Set("from", from.UTC().Format(time.RFC3339Nano))
	}
	if !to.IsZero() {
		params.Set("to", to.UTC().Format(time.RFC3339Nano))
	}
	target := base + "/replay/"
	if len(params) != 0 {
		target += "?" + params.Encode()
	}
	return target
}

func replayPageISO(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

func replayPageValue(t *testing.T, ctx context.Context, selector string) string {
	t.Helper()
	return pageEval[string](t, ctx, fmt.Sprintf(
		`(() => { const node = document.querySelector(%s); return node && typeof node.value === "string" ? node.value : ""; })()`,
		pageJS(selector),
	))
}

func replayPageAttr(t *testing.T, ctx context.Context, selector, name string) string {
	t.Helper()
	return pageEval[string](t, ctx, fmt.Sprintf(
		`(() => { const node = document.querySelector(%s); return node ? (node.getAttribute(%s) || "") : ""; })()`,
		pageJS(selector), pageJS(name),
	))
}

func replayPageOptions(t *testing.T, ctx context.Context, selector string) []string {
	t.Helper()
	return pageEval[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((node) => node.value)`,
		pageJS(selector+" option"),
	))
}

func replayPageCounts(t *testing.T, ctx context.Context) replayPageCountsView {
	t.Helper()
	return pageEval[replayPageCountsView](t, ctx, replayPageCountsScript)
}

func replayPageUnits(t *testing.T, ctx context.Context) []replayPageUnitView {
	t.Helper()
	return pageEval[[]replayPageUnitView](t, ctx, replayPageUnitsScript)
}

func replayPageUnitOf(t *testing.T, units []replayPageUnitView, itemID int64) replayPageUnitView {
	t.Helper()
	key := fmt.Sprintf("%d", itemID)
	for _, unit := range units {
		if unit.Item == key {
			return unit
		}
	}
	t.Fatalf("replay page: unit %d not found in rendered units", itemID)
	return replayPageUnitView{}
}

func replayPageEntries(t *testing.T, ctx context.Context) []replayPageEntryView {
	t.Helper()
	return pageEval[[]replayPageEntryView](t, ctx, replayPageEntriesScript)
}

func replayPageSessions(t *testing.T, ctx context.Context) []replayPageSessionView {
	t.Helper()
	return pageEval[[]replayPageSessionView](t, ctx, replayPageSessionsScript)
}

func replayPageSessionOf(t *testing.T, rows []replayPageSessionView, name string) replayPageSessionView {
	t.Helper()
	for _, row := range rows {
		if row.Session == name {
			return row
		}
	}
	t.Fatalf("replay page: session %q not found in rows %+v", name, rows)
	return replayPageSessionView{}
}

func replayPageElementsOf(rows replayPageSessionView, kind string) []replayPageElementView {
	out := make([]replayPageElementView, 0)
	for _, element := range rows.Elements {
		if element.Kind == kind {
			out = append(out, element)
		}
	}
	return out
}

func replayPageCurrentTime(t *testing.T, ctx context.Context) string {
	t.Helper()
	return replayPageAttr(t, ctx, "#replay-current-time", "data-time")
}

func replayPagePlayState(t *testing.T, ctx context.Context) string {
	t.Helper()
	return replayPageAttr(t, ctx, "#replay-play", "data-state")
}

func replayPageClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	ok := pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		node.click();
		return true;
	})()`, pageJS(selector)))
	if !ok {
		t.Fatalf("replay page: click target %s not found", selector)
	}
}

func replayPageSetValue(t *testing.T, ctx context.Context, selector, value string) {
	t.Helper()
	ok := pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		node.value = %s;
		node.dispatchEvent(new Event("change", { bubbles: true }));
		return true;
	})()`, pageJS(selector), pageJS(value)))
	if !ok {
		t.Fatalf("replay page: cannot set %s to %q", selector, value)
	}
}

func replayPageSetRange(t *testing.T, ctx context.Context, from, to string) {
	t.Helper()
	ok := pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const fromNode = document.getElementById("replay-from");
		const toNode = document.getElementById("replay-to");
		if (!fromNode || !toNode) return false;
		fromNode.value = %s;
		toNode.value = %s;
		fromNode.dispatchEvent(new Event("change", { bubbles: true }));
		return true;
	})()`, pageJS(from), pageJS(to)))
	if !ok {
		t.Fatalf("replay page: cannot set range %q..%q", from, to)
	}
}

func replayPageSeek(t *testing.T, ctx context.Context, offsetMs int64) {
	t.Helper()
	ok := pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const node = document.getElementById("replay-timeline");
		if (!node) return false;
		node.value = %d;
		node.dispatchEvent(new Event("input", { bubbles: true }));
		return true;
	})()`, offsetMs))
	if !ok {
		t.Fatal("replay page: cannot seek timeline")
	}
}

func replayPageWait(t *testing.T, ctx context.Context, what, expr string) {
	t.Helper()
	pageWait(t, ctx, 10*time.Second, what, expr)
}

func replayPageSearch(t *testing.T, ctx context.Context) url.Values {
	t.Helper()
	search := pageEval[string](t, ctx, `window.location.search`)
	values, err := url.ParseQuery(strings.TrimPrefix(search, "?"))
	if err != nil {
		t.Fatalf("replay page: parse search %q: %v", search, err)
	}
	return values
}

func replayPageParseTime(t *testing.T, what, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("replay page: parse %s %q: %v", what, value, err)
	}
	return parsed
}

func replayPageHasEntry(entries []replayPageEntryView, kind, id, part string) bool {
	for _, entry := range entries {
		if entry.Kind == kind && entry.ID == id && (part == "" || entry.Part == part) {
			return true
		}
	}
	return false
}

func replayPageEntryOf(t *testing.T, entries []replayPageEntryView, kind, id, part string) replayPageEntryView {
	t.Helper()
	for _, entry := range entries {
		if entry.Kind == kind && entry.ID == id && (part == "" || entry.Part == part) {
			return entry
		}
	}
	t.Fatalf("replay page: entry kind=%s id=%s part=%s not found in %+v", kind, id, part, entries)
	return replayPageEntryView{}
}

func replayPageEntryAttributedTo(entry replayPageEntryView, session string) bool {
	for _, name := range strings.Split(entry.Fields.Session, ", ") {
		if name == session {
			return true
		}
	}
	return false
}

func replayPageExportLogs(t *testing.T, s *testkit.FakeSession, records []*logsv1.LogRecord) {
	t.Helper()
	body, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: records}},
		}},
	})
	if err != nil {
		t.Fatalf("marshaling logs request: %v", err)
	}
	replayPagingExport(t, s, "logs", body)
}

func replayPageExportActiveMetrics(t *testing.T, s *testkit.FakeSession, points []*metricsv1.NumberDataPoint) {
	t.Helper()
	body, err := proto.Marshal(&collectormetrics.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricsv1.ResourceMetrics{{
			ScopeMetrics: []*metricsv1.ScopeMetrics{{
				Metrics: []*metricsv1.Metric{{
					Name: "claude_code.active_time.total",
					Data: &metricsv1.Metric_Sum{Sum: &metricsv1.Sum{DataPoints: points}},
				}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("marshaling metrics request: %v", err)
	}
	replayPagingExport(t, s, "metrics", body)
}

func replayPageActivePoint(start, at time.Time, seconds float64) *metricsv1.NumberDataPoint {
	return &metricsv1.NumberDataPoint{
		StartTimeUnixNano: uint64(start.UTC().UnixNano()),
		TimeUnixNano:      uint64(at.UTC().UnixNano()),
		Value:             &metricsv1.NumberDataPoint_AsDouble{AsDouble: seconds},
		Attributes: []*commonv1.KeyValue{
			{Key: "type", Value: replayPagingAnyString("user")},
		},
	}
}

func replayPageDrainTelemetry(t *testing.T, h *testkit.Harness, sessionID int64, wantEvents, wantPoints int64) {
	t.Helper()
	for attempt := 0; attempt < 40; attempt++ {
		h.Settle()
		h.Clock().Advance(5 * time.Second)
		h.Settle()
		var events, points int64
		if err := h.DB().Table("telemetry_events").Where("session_id = ?", sessionID).Count(&events).Error; err != nil {
			t.Fatalf("replay page: counting telemetry events: %v", err)
		}
		if err := h.DB().Table("telemetry_points").Where("session_id = ?", sessionID).Count(&points).Error; err != nil {
			t.Fatalf("replay page: counting telemetry points: %v", err)
		}
		if events >= wantEvents && points >= wantPoints {
			return
		}
	}
	t.Fatalf("replay page: telemetry session %d did not drain to %d events and %d points", sessionID, wantEvents, wantPoints)
}

func replayPageApproxEqual(left, right time.Time) bool {
	diff := left.Sub(right)
	if diff < 0 {
		diff = -diff
	}
	return diff < time.Millisecond
}

func replayPageTrackOverlaps(t *testing.T, ctx context.Context, session string, waitID int64) replayPageTrackGeometry {
	t.Helper()
	expr := fmt.Sprintf(replayPageTrackGeometryScript, pageJS(session), pageJS(strconv.FormatInt(waitID, 10)))
	return pageEval[replayPageTrackGeometry](t, ctx, expr)
}

func replayPageTableSnapshot(t *testing.T, h *testkit.Harness, table, orderBy string) string {
	t.Helper()
	rows, err := h.DB().Raw("SELECT * FROM " + table + " ORDER BY " + orderBy).Rows()
	if err != nil {
		t.Fatalf("replay page: snapshotting %s: %v", table, err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("replay page: closing %s snapshot rows: %v", table, closeErr)
		}
	}()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("replay page: snapshotting %s columns: %v", table, err)
	}
	var list []map[string]any
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if scanErr := rows.Scan(pointers...); scanErr != nil {
			t.Fatalf("replay page: scanning %s snapshot: %v", table, scanErr)
		}
		row := make(map[string]any, len(columns))
		for i, column := range columns {
			if raw, ok := values[i].([]byte); ok {
				row[column] = string(raw)
			} else {
				row[column] = values[i]
			}
		}
		list = append(list, row)
	}
	if rowErr := rows.Err(); rowErr != nil {
		t.Fatalf("replay page: reading %s snapshot: %v", table, rowErr)
	}
	raw, encodeErr := json.Marshal(list)
	if encodeErr != nil {
		t.Fatalf("replay page: encoding %s snapshot: %v", table, encodeErr)
	}
	return string(raw)
}

type replayPageReadOnlySnapshot struct {
	Ledger          string
	Anomalies       string
	TelemetryEvents string
	TelemetryPoints string
}

func replayPageReadOnlySnapshotOf(t *testing.T, h *testkit.Harness, s *testkit.FakeSession) replayPageReadOnlySnapshot {
	t.Helper()
	return replayPageReadOnlySnapshot{
		Ledger:          string(pageShowRaw(t, s)),
		Anomalies:       replayPageTableSnapshot(t, h, "anomalies", "id"),
		TelemetryEvents: replayPageTableSnapshot(t, h, "telemetry_events", "id"),
		TelemetryPoints: replayPageTableSnapshot(t, h, "telemetry_points", "id"),
	}
}

// TestReplayPageEntryStatesAndAddress covers REQ-replay-019 and REQ-replay-020:
// empty and unknown states, entry and back links, address retention over
// refresh, project and quick range selection, and the 31-day rejection.
func TestReplayPageEntryStatesAndAddress(t *testing.T) {
	h := replayPageHarness(t)
	ctx := replayPageBrowser(t)

	pageNavigate(t, ctx, h.URL()+"/replay/")
	pageWaitStatus(t, ctx, 10*time.Second, "no-projects")
	if got := strings.TrimSpace(pageText(t, ctx, "#status")); got != "No projects registered" {
		t.Errorf("no-projects text = %q, want No projects registered", got)
	}
	if got := replayPageOptions(t, ctx, "#replay-project"); !slices.Equal(got, []string{""}) {
		t.Errorf("no-projects project options = %v, want placeholder only", got)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("no-projects play state = %q, want paused", got)
	}

	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	pageNavigate(t, ctx, h.URL()+"/replay/")
	pageWaitStatus(t, ctx, 10*time.Second, "no-project")
	if got := strings.TrimSpace(pageText(t, ctx, "#status")); got != "Choose a project" {
		t.Errorf("no-project text = %q, want Choose a project", got)
	}
	if got := replayPageOptions(t, ctx, "#replay-project"); !slices.Equal(got, []string{"", dataApp, dataWeb}) {
		t.Errorf("no-project project options = %v, want placeholder and both projects", got)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("no-project play state = %q, want paused", got)
	}

	pageNavigate(t, ctx, h.URL()+"/replay/?project=example%2Fmissing")
	pageWaitStatus(t, ctx, 10*time.Second, "unknown-project")
	if got := strings.TrimSpace(pageText(t, ctx, "#status")); got != "Project example/missing is not registered" {
		t.Errorf("unknown-project text = %q, want fixed text", got)
	}
	if got := replayPageOptions(t, ctx, "#replay-project"); !slices.Equal(got, []string{"", dataApp, dataWeb}) {
		t.Errorf("unknown-project project options = %v, want registered projects", got)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("unknown-project play state = %q, want paused", got)
	}

	pageNavigate(t, ctx, h.URL()+"/?project=example%2Fapp")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if got := replayPageAttr(t, ctx, "#replay-link", "href"); got != "/replay/?project=example%2Fapp" {
		t.Errorf("top replay link = %q, want /replay/?project=example%%2Fapp", got)
	}
	wantReplayLinks := map[string]string{
		dataApp: "/replay/?project=example%2Fapp",
		dataWeb: "/replay/?project=example%2Fweb",
	}
	gotReplayLinks := pageEval[map[string]string](t, ctx, `(() => {
		const out = {};
		for (const link of document.querySelectorAll("nav#projects a.replay-link[data-project]")) {
			out[link.dataset.project] = link.getAttribute("href");
		}
		return out;
	})()`)
	if len(gotReplayLinks) != len(wantReplayLinks) {
		t.Errorf("project replay links = %v, want %v", gotReplayLinks, wantReplayLinks)
	}
	for project, wantHref := range wantReplayLinks {
		if gotReplayLinks[project] != wantHref {
			t.Errorf("project replay link for %s = %q, want %q", project, gotReplayLinks[project], wantHref)
		}
	}

	pageClickSelector(t, ctx, "#replay-link")
	pageWait(t, ctx, 10*time.Second, "replay page after entry click", `window.location.pathname === "/replay/" && document.getElementById("status")?.dataset.state === "ok"`)
	if got := replayPageValue(t, ctx, "#replay-project"); got != dataApp {
		t.Errorf("project after entry click = %q, want %q", got, dataApp)
	}
	if got := replayPageAttr(t, ctx, "#back-link", "href"); got != "/?project=example%2Fapp" {
		t.Errorf("back link = %q, want /?project=example%%2Fapp", got)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("play state after entry = %q, want paused", got)
	}

	pageClickSelector(t, ctx, "#back-link")
	pageWait(t, ctx, 10*time.Second, "dashboard after back click", `window.location.pathname === "/" && window.location.search === "?project=example%2Fapp" && document.getElementById("status")?.dataset.state === "ok"`)
	if got := pageEval[string](t, ctx, `document.querySelector('nav#projects a[href="/?project=example%2Fapp"]')?.getAttribute("aria-current") || ""`); got != "page" {
		t.Errorf("dashboard selected project aria-current = %q, want page", got)
	}

	pageClickSelector(t, ctx, "#replay-link")
	pageWait(t, ctx, 10*time.Second, "replay page again", `window.location.pathname === "/replay/" && document.getElementById("status")?.dataset.state === "ok"`)

	replayPageSetValue(t, ctx, "#replay-project", dataWeb)
	replayPageWait(t, ctx, "project change to example/web", `window.location.search.includes("project=example%2Fweb") && document.getElementById("status")?.dataset.state === "ok" && document.getElementById("replay-project")?.value === "example/web"`)
	if got := replayPageValue(t, ctx, "#replay-project"); got != dataWeb {
		t.Errorf("project after change = %q, want %q", got, dataWeb)
	}

	replayPageClick(t, ctx, `[data-range="7d"]`)
	replayPageWait(t, ctx, "quick range 7d", `(() => {
		const params = new URLSearchParams(window.location.search);
		return params.get("project") === "example/web" && Boolean(params.get("from")) && Boolean(params.get("to")) && document.getElementById("status")?.dataset.state === "ok";
	})()`)
	values := replayPageSearch(t, ctx)
	if values.Get("project") != dataWeb {
		t.Errorf("address project = %q, want %q", values.Get("project"), dataWeb)
	}
	from := replayPageParseTime(t, "address from", values.Get("from"))
	to := replayPageParseTime(t, "address to", values.Get("to"))
	if to.Sub(from) != 7*24*time.Hour {
		t.Errorf("7d range span = %s, want 7 days", to.Sub(from))
	}
	if !replayPageApproxEqual(to, h.Clock().Now()) {
		t.Errorf("7d range to = %s, want latest data now %s", to, h.Clock().Now())
	}
	if got := replayPageAttr(t, ctx, "#back-link", "href"); got != "/?project=example%2Fweb" {
		t.Errorf("back link after project change = %q, want /?project=example%%2Fweb", got)
	}
	fromInput := replayPageValue(t, ctx, "#replay-from")
	toInput := replayPageValue(t, ctx, "#replay-to")
	if !replayPageApproxEqual(replayPageParseTime(t, "from input", fromInput), from) ||
		!replayPageApproxEqual(replayPageParseTime(t, "to input", toInput), to) {
		t.Errorf("range inputs = %q, %q, want address %s, %s", fromInput, toInput, values.Get("from"), values.Get("to"))
	}

	search := pageEval[string](t, ctx, `window.location.search`)
	pageNavigate(t, ctx, h.URL()+"/replay/"+search)
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if got := replayPageValue(t, ctx, "#replay-project"); got != dataWeb {
		t.Errorf("project after refresh = %q, want %q", got, dataWeb)
	}
	if got := replayPageParseTime(t, "refreshed from input", replayPageValue(t, ctx, "#replay-from")); !replayPageApproxEqual(got, from) {
		t.Errorf("from input after refresh = %s, want %s", got, from)
	}
	if got := replayPageParseTime(t, "refreshed to input", replayPageValue(t, ctx, "#replay-to")); !replayPageApproxEqual(got, to) {
		t.Errorf("to input after refresh = %s, want %s", got, to)
	}
	if got := replayPageAttr(t, ctx, "#back-link", "href"); got != "/?project=example%2Fweb" {
		t.Errorf("back link after refresh = %q, want /?project=example%%2Fweb", got)
	}

	badFrom := h.Clock().Now().Add(-32 * 24 * time.Hour).UTC().Format(time.RFC3339)
	badTo := h.Clock().Now().UTC().Format(time.RFC3339)
	replayPageSetRange(t, ctx, badFrom, badTo)
	pageWaitStatus(t, ctx, 10*time.Second, "invalid")
	if got := strings.TrimSpace(pageText(t, ctx, "#status")); got != "time range must not exceed 31 days" {
		t.Errorf("31-day rejection text = %q, want data detail", got)
	}
	if got := replayPageValue(t, ctx, "#replay-project"); got != dataWeb {
		t.Errorf("project selection after 31-day rejection = %q, want %q", got, dataWeb)
	}
	if got := replayPageValue(t, ctx, "#replay-from"); got != badFrom {
		t.Errorf("from input after 31-day rejection = %q, want %q", got, badFrom)
	}
	if got := replayPageValue(t, ctx, "#replay-to"); got != badTo {
		t.Errorf("to input after 31-day rejection = %q, want %q", got, badTo)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("play state after 31-day rejection = %q, want paused", got)
	}
	timeBefore := replayPageCurrentTime(t, ctx)
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("advancing page timers: %v", err)
	}
	if got := replayPageCurrentTime(t, ctx); got != timeBefore {
		t.Errorf("current time changed after 31-day rejection: %q -> %q", timeBefore, got)
	}

	okFrom := h.Clock().Now().Add(-31 * 24 * time.Hour).UTC().Format(time.RFC3339)
	okTo := h.Clock().Now().UTC().Format(time.RFC3339)
	replayPageSetRange(t, ctx, okFrom, okTo)
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("play state after 31-day range = %q, want paused", got)
	}

	pageNavigate(t, ctx, h.URL()+"/replay/?project=EXAMPLE%2FAPP")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	replayPageWait(t, ctx, "mixed-case project canonicalized", `(() => {
		const params = new URLSearchParams(window.location.search);
		return document.getElementById("status")?.dataset.state === "ok" &&
			document.getElementById("replay-project")?.value === "example/app" &&
			params.get("project") === "example/app" &&
			document.getElementById("back-link")?.getAttribute("href") === "/?project=example%2Fapp";
	})()`)
	replayPageClick(t, ctx, `[data-range="7d"]`)
	replayPageWait(t, ctx, "mixed-case quick range", `(() => {
		const params = new URLSearchParams(window.location.search);
		return document.getElementById("status")?.dataset.state === "ok" &&
			params.get("project") === "example/app" &&
			Boolean(params.get("from")) && Boolean(params.get("to"));
	})()`)
	if got := replayPageValue(t, ctx, "#replay-project"); got != dataApp {
		t.Errorf("project after mixed-case quick range = %q, want canonical %q", got, dataApp)
	}
}

// TestReplayPagePlaybackJumpsAndCounts covers REQ-replay-001, REQ-replay-004,
// REQ-replay-005, REQ-replay-006, REQ-replay-007 and REQ-replay-008 through the
// real replay API and page.
func TestReplayPagePlaybackJumpsAndCounts(t *testing.T) {
	h := replayPageHarness(t, dataApp)

	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	h.Settle()

	repo := h.Repo(dataApp)
	commit := repo.Commit(repo.Path(), map[string]string{"replay-page-phase.txt": "landed\n"})
	h.Settle()

	base := h.Clock().Now()
	create := func(title string) int64 {
		return replayCreateItem(t, architect, dataApp, "replay page unit", map[string]any{"kind": "unit", "title": title})
	}
	u1 := create("Unit one")
	u2 := create("Unit two")
	u3 := create("Unit three")
	u4 := create("Unit four")
	u5 := create("Unit five")
	u6 := create("Unit six")
	u8 := create("Unit eight")
	u9 := create("Unit nine")
	unit12 := create("Unit twelve sequence")
	unitWithdrawn := create("Unit withdrawn")
	for _, id := range []int64{u1, u2, u3, u4, u5, u6, unit12, unitWithdrawn} {
		replayRecordOne(t, architect, "dispatched", id, map[string]any{"assignee": "engineer-1"})
	}
	for _, id := range []int64{u1, u2, u3} {
		replayRecordOne(t, engineer, "started", id, nil)
	}
	for _, id := range []int64{u4, u5, u6} {
		replayRecordOne(t, engineer, "started", id, nil)
		replayRecordOne(t, engineer, "submitted", id, map[string]any{"note": "ready for review"})
	}
	replayRecordOne(t, architect, "approved", u6, map[string]any{"note": "looks good"})

	from := base.Add(2 * time.Minute)
	to := from.Add(2 * time.Hour)
	replayAdvanceTo(t, h, from)

	replayAdvanceTo(t, h, from.Add(12*time.Minute))
	replayRecordOne(t, architect, "dispatched", u8, map[string]any{"assignee": "engineer-1"})

	replayAdvanceTo(t, h, from.Add(47*time.Minute))
	replayRecordOne(t, architect, "dispatched", u9, map[string]any{"assignee": "engineer-1"})

	replayAdvanceTo(t, h, from.Add(50*time.Minute))
	replayRecordOne(t, architect, "approved", u4, map[string]any{"note": "approved for landing"})

	replayAdvanceTo(t, h, from.Add(60*time.Minute))
	replayRecordOne(t, engineer, "started", u6, nil)

	replayAdvanceTo(t, h, from.Add(65*time.Minute))
	replayRecordOne(t, engineer, "started", unit12, nil)
	replayAdvanceTo(t, h, from.Add(70*time.Minute))
	replayRecordOne(t, architect, "withdrawn", unitWithdrawn, map[string]any{"note": "withdrawn for scope change"})
	submitted12 := replayRecordOne(t, engineer, "submitted", unit12, map[string]any{
		"note":   "ready for review",
		"reason": "all work items complete, targeted tests pass",
	})
	replayAdvanceTo(t, h, from.Add(75*time.Minute))
	replayRecordOne(t, architect, "returned", unit12, map[string]any{"note": "needs more tests"})
	replayAdvanceTo(t, h, from.Add(80*time.Minute))
	replayRecordOne(t, engineer, "started", unit12, nil)
	replayAdvanceTo(t, h, from.Add(85*time.Minute))
	replayRecordOne(t, engineer, "submitted", unit12, map[string]any{"note": "ready again"})
	replayAdvanceTo(t, h, from.Add(90*time.Minute))
	replayRecordOne(t, architect, "approved", unit12, map[string]any{"note": "approved"})
	replayAdvanceTo(t, h, from.Add(95*time.Minute))
	replayRecordOne(t, architect, "landed", unit12, map[string]any{"commit": commit})
	replayAdvanceTo(t, h, to)

	ctx := replayPageBrowser(t)
	pageNavigate(t, ctx, replayPageURL(h.URL(), dataApp, from, to))
	pageWaitStatus(t, ctx, 15*time.Second, "ok")

	if got := replayPageValue(t, ctx, "#replay-project"); got != dataApp {
		t.Errorf("project = %q, want %q", got, dataApp)
	}
	if got := replayPageAttr(t, ctx, "#back-link", "href"); got != "/?project=example%2Fapp" {
		t.Errorf("back link = %q, want /?project=example%%2Fapp", got)
	}
	if got := replayPageCurrentTime(t, ctx); got != replayPageISO(from) {
		t.Errorf("initial current time = %q, want %q", got, replayPageISO(from))
	}
	counts := replayPageCounts(t, ctx)
	if counts.InProgress != "3" || counts.Review != "2" || counts.Approved != "1" {
		t.Errorf("initial counts = %+v, want 3,2,1", counts)
	}
	units := replayPageUnits(t, ctx)
	early := replayPageUnitOf(t, units, u1)
	if len(early.Phases) == 0 || early.Phases[0].Phase != "in-progress" || early.Phases[0].Start != replayPageISO(from) {
		t.Errorf("initial in-progress unit phases = %+v, want in-progress from %s", early.Phases, replayPageISO(from))
	}
	approvedUnit := replayPageUnitOf(t, units, u6)
	if len(approvedUnit.Phases) == 0 || approvedUnit.Phases[0].Phase != "approved" {
		t.Errorf("approved initial unit phases = %+v, want approved", approvedUnit.Phases)
	}

	replayPageSetValue(t, ctx, "#replay-speed", "3")
	replayPageClick(t, ctx, "#replay-play")
	replayPageWait(t, ctx, "playback starts", `document.getElementById("replay-play")?.dataset.state === "playing"`)
	if err := browser.Advance(ctx, 10*time.Second); err != nil {
		t.Fatalf("advancing playback: %v", err)
	}
	at1430 := from.Add(30 * time.Minute)
	if got := replayPageCurrentTime(t, ctx); got != replayPageISO(at1430) {
		t.Errorf("current time after 10s at 3 minutes/s = %q, want %q", got, replayPageISO(at1430))
	}
	counts = replayPageCounts(t, ctx)
	if counts.InProgress != "3" || counts.Review != "2" || counts.Approved != "1" {
		t.Errorf("counts at 14:30 = %+v, want 3,2,1 before approval", counts)
	}

	replayPageClick(t, ctx, "#replay-play")
	replayPageWait(t, ctx, "playback pauses", `document.getElementById("replay-play")?.dataset.state === "paused"`)
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("advancing paused playback: %v", err)
	}
	if got := replayPageCurrentTime(t, ctx); got != replayPageISO(at1430) {
		t.Errorf("current time after pause and advance = %q, want %q", got, replayPageISO(at1430))
	}

	replayPageClick(t, ctx, "#replay-next")
	if got := replayPageCurrentTime(t, ctx); got != replayPageISO(from.Add(47*time.Minute)) {
		t.Errorf("current time after next = %q, want 14:47", got)
	}
	replayPageClick(t, ctx, "#replay-prev")
	if got := replayPageCurrentTime(t, ctx); got != replayPageISO(from.Add(12*time.Minute)) {
		t.Errorf("current time after prev = %q, want 14:12", got)
	}

	replayPageSeek(t, ctx, int64(55*time.Minute/time.Millisecond))
	counts = replayPageCounts(t, ctx)
	if counts.InProgress != "3" || counts.Review != "1" || counts.Approved != "2" {
		t.Errorf("counts at 14:55 = %+v, want 3,1,2 after approval", counts)
	}

	replayPageSeek(t, ctx, int64(60*time.Minute/time.Millisecond))
	if got := replayPageCurrentTime(t, ctx); got != replayPageISO(from.Add(60*time.Minute)) {
		t.Errorf("current time after seek 15:00 = %q, want %q", got, replayPageISO(from.Add(60*time.Minute)))
	}
	counts = replayPageCounts(t, ctx)
	if counts.InProgress != "4" || counts.Review != "1" || counts.Approved != "1" {
		t.Errorf("counts at 15:00 = %+v, want 4,1,1", counts)
	}
	units = replayPageUnits(t, ctx)
	reworked := replayPageUnitOf(t, units, u6)
	foundRework := false
	for _, phase := range reworked.Phases {
		if phase.Phase == "rework" {
			foundRework = true
		}
	}
	if !foundRework {
		t.Errorf("unit %d phases at 15:00 = %+v, want rework phase", u6, reworked.Phases)
	}

	replayPageSeek(t, ctx, int64((100*time.Minute)/time.Millisecond))
	units = replayPageUnits(t, ctx)
	sequence := replayPageUnitOf(t, units, unit12)
	var gotPhases []string
	for _, phase := range sequence.Phases {
		gotPhases = append(gotPhases, phase.Phase)
	}
	wantPhases := []string{"in-progress", "review", "rework", "review", "approved"}
	if !slices.Equal(gotPhases, wantPhases) {
		t.Errorf("unit 12 phases = %v, want %v", gotPhases, wantPhases)
	}
	if len(sequence.Markers) != 1 || sequence.Markers[0].Marker != "landed" || sequence.Markers[0].At != replayPageISO(from.Add(95*time.Minute)) {
		t.Errorf("unit 12 markers = %+v, want landed at 15:35", sequence.Markers)
	}
	withdrawn := replayPageUnitOf(t, units, unitWithdrawn)
	if len(withdrawn.Markers) != 1 || withdrawn.Markers[0].Marker != "withdrawn" {
		t.Errorf("withdrawn unit markers = %+v, want withdrawn marker", withdrawn.Markers)
	}

	entries := replayPageEntries(t, ctx)
	submittedEntry := replayPageEntryOf(t, entries, "event", fmt.Sprintf("%d", submitted12.EventID), "")
	if submittedEntry.Fields.Session != "engineer-1" || submittedEntry.Fields.Action != "Submitted" {
		t.Errorf("submitted entry fields = %+v, want engineer-1 and Submitted", submittedEntry.Fields)
	}
	if !strings.Contains(submittedEntry.Fields.Item, "Unit twelve sequence") {
		t.Errorf("submitted entry item = %q, want unit title", submittedEntry.Fields.Item)
	}
	if submittedEntry.Fields.Reason != "all work items complete, targeted tests pass" {
		t.Errorf("submitted entry reason = %q, want recorded reason", submittedEntry.Fields.Reason)
	}
	if at := replayPageParseTime(t, "submitted entry data-at", submittedEntry.At); !replayPageApproxEqual(at, from.Add(70*time.Minute)) {
		t.Errorf("submitted entry data-at = %s, want %s", at, from.Add(70*time.Minute))
	}
	if submittedEntry.Fields.Time == "" {
		t.Error("submitted entry has no formatted time")
	}

	replayPageSeek(t, ctx, int64((119*time.Minute)/time.Millisecond))
	replayPageSetValue(t, ctx, "#replay-speed", "60")
	replayPageClick(t, ctx, "#replay-play")
	replayPageWait(t, ctx, "playback starts near end", `document.getElementById("replay-play")?.dataset.state === "playing"`)
	if err := browser.Advance(ctx, time.Second); err != nil {
		t.Fatalf("advancing playback to end: %v", err)
	}
	if got := replayPageCurrentTime(t, ctx); got != replayPageISO(to) {
		t.Errorf("current time at end = %q, want %q", got, replayPageISO(to))
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("play state at end = %q, want paused", got)
	}
}

// TestReplayPageBusyLevelsSample covers design-testing.md fixed case 234:
// ten full activity spans with three-high requests and tool calls are level 5
// and the remaining seven level 3, and a zero-counter compaction span is level 1.
func TestReplayPageBusyLevelsSample(t *testing.T) {
	h := replayPageHarness(t, dataApp)
	engineer1 := h.Session(dataApp, "engineer-1")
	engineer2 := h.Session(dataApp, "engineer-2")
	h.Settle()

	base := h.Clock().Now()
	unit1 := replayCreateItem(t, engineer1, dataApp, "busy unit", map[string]any{"kind": "unit", "title": "Busy unit one"})
	unit2 := replayCreateItem(t, engineer2, dataApp, "busy unit", map[string]any{"kind": "unit", "title": "Busy unit two"})
	replayRecordOne(t, engineer1, "dispatched", unit1, map[string]any{"assignee": "engineer-1"})
	replayRecordOne(t, engineer2, "dispatched", unit2, map[string]any{"assignee": "engineer-2"})
	from := base.Add(time.Minute)
	to := from.Add(10 * time.Minute)
	replayAdvanceTo(t, h, to)

	records := make([]*logsv1.LogRecord, 0, 32)
	points := make([]*metricsv1.NumberDataPoint, 0, 10)
	sequence := int64(0)
	for i := 0; i < 10; i++ {
		start := from.Add(time.Duration(i) * time.Minute)
		count := 1
		if i >= 5 && i <= 7 {
			count = 3
		}
		for j := 0; j < count; j++ {
			sequence++
			records = append(records, replayPagingLogRecord("api_request", sequence, start.Add(10*time.Second), map[string]*commonv1.AnyValue{
				"model":         replayPagingAnyString("replay-model"),
				"input_tokens":  replayPagingAnyInt(10),
				"output_tokens": replayPagingAnyInt(5),
				"duration_ms":   replayPagingAnyInt(100),
			}))
		}
		for j := 0; j < count; j++ {
			sequence++
			records = append(records, replayPagingLogRecord("tool_result", sequence, start.Add(20*time.Second), map[string]*commonv1.AnyValue{
				"tool_name":   replayPagingAnyString("Bash"),
				"success":     replayPagingAnyBool(true),
				"duration_ms": replayPagingAnyInt(20),
			}))
		}
		points = append(points, replayPageActivePoint(start, start.Add(30*time.Second), 60))
	}
	replayPageExportLogs(t, engineer1, records)
	replayPageExportActiveMetrics(t, engineer1, points)

	replayPageExportLogs(t, engineer2, []*logsv1.LogRecord{
		replayPagingLogRecord("compaction", 1, from.Add(30*time.Second), map[string]*commonv1.AnyValue{
			"trigger": replayPagingAnyString("auto"),
		}),
	})
	sid1 := replayPagingSessionID(t, h, "engineer-1")
	sid2 := replayPagingSessionID(t, h, "engineer-2")
	replayPageDrainTelemetry(t, h, sid1, 32, 10)
	replayPageDrainTelemetry(t, h, sid2, 1, 0)

	ctx := replayPageBrowser(t)
	pageNavigate(t, ctx, replayPageURL(h.URL(), dataApp, from, to))
	pageWaitStatus(t, ctx, 15*time.Second, "ok")

	rows := replayPageSessions(t, ctx)
	first := replayPageSessionOf(t, rows, "engineer-1")
	busy := replayPageElementsOf(first, "busy")
	levels := make([]string, 0, len(busy))
	for _, element := range busy {
		levels = append(levels, element.Level)
	}
	wantLevels := []string{"3", "3", "3", "3", "3", "5", "5", "5", "3", "3"}
	if !slices.Equal(levels, wantLevels) {
		t.Errorf("engineer-1 busy levels = %v, want %v", levels, wantLevels)
	}
	if len(replayPageElementsOf(first, "no-telemetry")) != 0 || len(replayPageElementsOf(first, "unknown")) != 0 {
		t.Errorf("engineer-1 row has no-activity explanations for fully covered range: %+v", first.Elements)
	}
	second := replayPageSessionOf(t, rows, "engineer-2")
	secondBusy := replayPageElementsOf(second, "busy")
	if len(secondBusy) != 1 || secondBusy[0].Level != "1" {
		t.Errorf("engineer-2 busy = %+v, want one level 1 span", secondBusy)
	}
}

// TestReplayPageWaitOverlay covers design-testing.md fixed case 239: an open
// answer wait over active telemetry is drawn as one visible click-through span
// overlapping busy segments, and its start and end appear in the events list.
func TestReplayPageWaitOverlay(t *testing.T) {
	h := replayPageHarness(t, dataApp)
	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	h.Settle()

	unit := replayCreateItem(t, architect, dataApp, "replay wait unit", map[string]any{"kind": "unit", "title": "Wait unit"})
	replayRecordOne(t, architect, "dispatched", unit, map[string]any{"assignee": "engineer-1"})

	base := h.Clock().Now()
	waitStartTarget := base.Add(time.Minute)
	replayAdvanceTo(t, h, waitStartTarget)
	waitID, waitStartAt := replayStartWait(t, engineer, map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "answer", "waited_session": "architect-a",
		"reason": "Which rollout order should we use?",
	})
	from := waitStartAt
	waitEndTarget := waitStartAt.Add(30 * time.Minute)
	replayAdvanceTo(t, h, waitEndTarget)
	waitEndAt := replayEndWait(t, architect, waitID)
	to := waitStartAt.Add(45 * time.Minute)
	replayAdvanceTo(t, h, to)

	records := make([]*logsv1.LogRecord, 0, 8)
	points := make([]*metricsv1.NumberDataPoint, 0, 3)
	sequence := int64(0)
	addRequests := func(at time.Time, count int) {
		for i := 0; i < count; i++ {
			sequence++
			records = append(records, replayPagingLogRecord("api_request", sequence, at, map[string]*commonv1.AnyValue{
				"model":         replayPagingAnyString("replay-model"),
				"input_tokens":  replayPagingAnyInt(10),
				"output_tokens": replayPagingAnyInt(5),
				"duration_ms":   replayPagingAnyInt(100),
			}))
		}
	}
	addTools := func(at time.Time, count int) {
		for i := 0; i < count; i++ {
			sequence++
			records = append(records, replayPagingLogRecord("tool_result", sequence, at, map[string]*commonv1.AnyValue{
				"tool_name":   replayPagingAnyString("Bash"),
				"success":     replayPagingAnyBool(true),
				"duration_ms": replayPagingAnyInt(20),
			}))
		}
	}
	for index, minute := range []int{5, 15, 25} {
		start := waitStartAt.Add(time.Duration(minute) * time.Minute)
		switch index {
		case 0:
			addRequests(start.Add(10*time.Second), 2)
			addTools(start.Add(20*time.Second), 1)
		case 1:
			addRequests(start.Add(10*time.Second), 1)
			addTools(start.Add(20*time.Second), 2)
		default:
			addRequests(start.Add(10*time.Second), 1)
			addTools(start.Add(20*time.Second), 1)
		}
		points = append(points, replayPageActivePoint(start, start.Add(30*time.Second), 60))
	}
	replayPageExportLogs(t, engineer, records)
	replayPageExportActiveMetrics(t, engineer, points)
	sid := replayPagingSessionID(t, h, "engineer-1")
	replayPageDrainTelemetry(t, h, sid, 8, 3)

	ctx := replayPageBrowser(t)
	pageNavigate(t, ctx, replayPageURL(h.URL(), dataApp, from, to))
	pageWaitStatus(t, ctx, 15*time.Second, "ok")

	rows := replayPageSessions(t, ctx)
	row := replayPageSessionOf(t, rows, "engineer-1")
	waitIDText := strconv.FormatInt(waitID, 10)
	var waitElement replayPageElementView
	foundWait := false
	for _, element := range row.Elements {
		if element.Kind == "wait" && element.WaitID == waitIDText {
			waitElement = element
			foundWait = true
		}
	}
	if !foundWait {
		t.Fatalf("engineer-1 row has no wait %d: %+v", waitID, row.Elements)
	}
	if waitElement.Start != replayPageISO(waitStartAt) || waitElement.End != replayPageISO(waitEndAt) {
		t.Errorf("wait span = %s..%s, want %s..%s", waitElement.Start, waitElement.End, replayPageISO(waitStartAt), replayPageISO(waitEndAt))
	}
	if !strings.Contains(waitElement.Text, "Waiting for an answer from architect-a") ||
		!strings.Contains(waitElement.Text, "Which rollout order should we use?") {
		t.Errorf("wait span text = %q, want kind, waiting session and reason", waitElement.Text)
	}
	busy := replayPageElementsOf(row, "busy")
	if len(busy) != 3 {
		t.Errorf("engineer-1 busy spans = %d, want 3", len(busy))
	}
	for _, element := range busy {
		start := replayPageParseTime(t, "busy start", element.Start)
		end := replayPageParseTime(t, "busy end", element.End)
		if !start.Before(waitEndAt) || !end.After(waitStartAt) {
			t.Errorf("busy span %s..%s does not overlap wait %s..%s", element.Start, element.End, replayPageISO(waitStartAt), replayPageISO(waitEndAt))
		}
	}

	geometry := replayPageTrackOverlaps(t, ctx, "engineer-1", waitID)
	if geometry.WaitID != waitIDText {
		t.Errorf("geometry wait id = %q, want %q", geometry.WaitID, waitIDText)
	}
	if geometry.Position != "absolute" {
		t.Errorf("wait segment position = %q, want absolute inside the session track", geometry.Position)
	}
	if geometry.Visibility != "visible" || geometry.Display == "none" || geometry.Display == "" {
		t.Errorf("wait segment visibility=%q display=%q, want a visible box", geometry.Visibility, geometry.Display)
	}
	if opacity, err := strconv.ParseFloat(geometry.Opacity, 64); err != nil || opacity <= 0 {
		t.Errorf("wait segment opacity = %q, want a visible overlay", geometry.Opacity)
	}
	if geometry.PointerEvents != "none" {
		t.Errorf("wait segment pointer-events = %q, want none so covered busy segments stay clickable", geometry.PointerEvents)
	}
	if geometry.BackgroundColor == "" || geometry.BackgroundColor == "transparent" ||
		geometry.BackgroundColor == "rgba(0, 0, 0, 0)" {
		t.Errorf("wait segment background = %q, want a visible overlay fill", geometry.BackgroundColor)
	}
	if borderWidth, err := strconv.ParseFloat(strings.TrimSuffix(geometry.BorderTopWidth, "px"), 64); err != nil || borderWidth <= 0 {
		t.Errorf("wait segment border width = %q, want a visible overlay border", geometry.BorderTopWidth)
	}
	waitZIndex, zIndexErr := strconv.Atoi(geometry.ZIndex)
	if zIndexErr != nil {
		t.Errorf("wait segment z-index = %q, want an integer", geometry.ZIndex)
	}
	if geometry.Track.Width <= 0 || geometry.WaitRect.Width <= 0 || geometry.WaitRect.Height <= 0 {
		t.Fatalf("track/wait rectangles are empty: track=%+v wait=%+v", geometry.Track, geometry.WaitRect)
	}
	gotLeft := (geometry.WaitRect.Left - geometry.Track.Left) / geometry.Track.Width
	gotRight := (geometry.WaitRect.Right - geometry.Track.Left) / geometry.Track.Width
	wantLeft := waitStartAt.Sub(from).Seconds() / to.Sub(from).Seconds()
	wantRight := waitEndAt.Sub(from).Seconds() / to.Sub(from).Seconds()
	const tolerance = 0.02
	if diff := gotLeft - wantLeft; diff < -tolerance || diff > tolerance {
		t.Errorf("wait rect left ratio = %.4f, want %.4f (rect %+v track %+v)", gotLeft, wantLeft, geometry.WaitRect, geometry.Track)
	}
	if diff := gotRight - wantRight; diff < -tolerance || diff > tolerance {
		t.Errorf("wait rect right ratio = %.4f, want %.4f (rect %+v track %+v)", gotRight, wantRight, geometry.WaitRect, geometry.Track)
	}
	if len(geometry.Overlaps) != len(busy) {
		t.Fatalf("busy geometry entries = %d, want %d: %+v", len(geometry.Overlaps), len(busy), geometry.Overlaps)
	}
	for _, overlap := range geometry.Overlaps {
		if overlap.OverlapWidth <= 0 || overlap.OverlapHeight <= 0 {
			t.Errorf("busy span %s..%s does not overlap wait rect: width=%v height=%v", overlap.BusyStart, overlap.BusyEnd, overlap.OverlapWidth, overlap.OverlapHeight)
			continue
		}
		busyZIndex, busyErr := strconv.Atoi(overlap.BusyZIndex)
		if busyErr != nil {
			t.Errorf("busy span %s..%s z-index = %q, want an integer", overlap.BusyStart, overlap.BusyEnd, overlap.BusyZIndex)
		} else if zIndexErr == nil && waitZIndex <= busyZIndex {
			t.Errorf("wait z-index %d is not above busy %s..%s z-index %d", waitZIndex, overlap.BusyStart, overlap.BusyEnd, busyZIndex)
		}
		if overlap.HitKind != "busy" || overlap.HitWaitID != "" {
			t.Errorf("at busy %s..%s overlap point elementFromPoint = tag %q kind %q wait %q, want busy click-through under wait %s",
				overlap.BusyStart, overlap.BusyEnd, overlap.HitTag, overlap.HitKind, overlap.HitWaitID, waitIDText)
		}
	}

	duration := int64(to.Sub(from) / time.Millisecond)
	replayPageSeek(t, ctx, duration)
	entries := replayPageEntries(t, ctx)
	startEntry := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(waitID, 10), "start")
	if startEntry.Fields.Session != "engineer-1" || startEntry.Fields.WaitKind != "Waiting for an answer from architect-a" ||
		startEntry.Fields.WaitTarget != "architect-a" || startEntry.Fields.Reason != "Which rollout order should we use?" {
		t.Errorf("wait start entry fields = %+v, want engineer-1, answer wait target and reason", startEntry.Fields)
	}
	if at := replayPageParseTime(t, "wait start at", startEntry.At); !replayPageApproxEqual(at, waitStartAt) {
		t.Errorf("wait start data-at = %s, want %s", at, waitStartAt)
	}
	endEntry := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(waitID, 10), "end")
	if endEntry.Fields.Session != "architect-a" {
		t.Errorf("wait end session = %q, want architect-a", endEntry.Fields.Session)
	}
	if at := replayPageParseTime(t, "wait end at", endEntry.At); !replayPageApproxEqual(at, waitEndAt) {
		t.Errorf("wait end data-at = %s, want %s", at, waitEndAt)
	}
}

func replayPageProjectID(t *testing.T, h *testkit.Harness, name string) int64 {
	t.Helper()
	var id int64
	if err := h.DB().Raw(`SELECT id FROM projects WHERE name = ?`, name).Scan(&id).Error; err != nil || id == 0 {
		t.Fatalf("replay page: reading project id for %q: id=%d err=%v", name, id, err)
	}
	return id
}

// TestReplayPageEventsAndFilters covers design-testing.md fixed case 240 and
// REQ-replay-010, REQ-replay-015, REQ-replay-021 on the page: initial unit,
// backfilled events, wait overlay, pending, decision, anomaly and filters.
func TestReplayPageEventsAndFilters(t *testing.T) {
	h := replayPageHarness(t, dataApp)
	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	_ = h.Session(dataApp, "engineer-2")
	h.Settle()
	projectID := replayPageProjectID(t, h, dataApp)
	engineer2ID := replayPagingSessionID(t, h, "engineer-2")

	t0 := h.Clock().Now()
	unitEarly := replayCreateItem(t, architect, dataApp, "early unit", map[string]any{"kind": "unit", "title": "Early unit"})
	unitWait := replayCreateItem(t, architect, dataApp, "answer wait unit", map[string]any{"kind": "unit", "title": "Answer wait unit"})
	unitLoad := replayCreateItem(t, architect, dataApp, "load wait unit", map[string]any{"kind": "unit", "title": "Load wait unit"})
	unitBackfill := replayCreateItem(t, architect, dataApp, "backfill unit", map[string]any{"kind": "unit", "title": "Backfill unit"})
	unitOccur := replayCreateItem(t, architect, dataApp, "occur unit", map[string]any{"kind": "unit", "title": "Occur unit"})
	for _, id := range []int64{unitEarly, unitWait, unitLoad, unitBackfill, unitOccur} {
		replayRecordOne(t, architect, "dispatched", id, map[string]any{"assignee": "engineer-1"})
	}
	earlyStarted := replayRecordOne(t, engineer, "started", unitEarly, nil)

	from := t0.Add(time.Minute)
	to := from.Add(32 * time.Minute)
	replayAdvanceTo(t, h, from)

	replayAdvanceTo(t, h, from.Add(2*time.Minute))
	answerWaitID, answerWaitStart := replayStartWait(t, engineer, map[string]any{
		"item": strconv.FormatInt(unitWait, 10), "kind": "answer", "waited_session": "architect-a",
		"reason": "Which rollout order should we use?",
	})
	replayAdvanceTo(t, h, from.Add(5*time.Minute))
	loadWaitID, loadWaitStart := replayStartWait(t, engineer, map[string]any{
		"item": strconv.FormatInt(unitLoad, 10), "kind": "load",
		"reason": "two end-to-end test runs use all cores",
	})
	replayAdvanceTo(t, h, from.Add(6*time.Minute))
	replanned := replayRecordOne(t, architect, "replanned", unitBackfill, map[string]any{"note": "plan changed in replay page test"})
	replayAdvanceTo(t, h, from.Add(8*time.Minute))
	startedLoad := replayRecordOne(t, engineer, "started", unitLoad, nil)
	loadWaitEnd := startedLoad.At
	if !loadWaitEnd.Equal(from.Add(8 * time.Minute)) {
		t.Fatalf("load wait service end = %s, want +8m", loadWaitEnd)
	}
	replayAdvanceTo(t, h, from.Add(10*time.Minute))
	pendingID := dataRaise(t, architect, map[string]any{
		"item": strconv.FormatInt(unitWait, 10), "kind": "decision",
		"question": "Which rollout order?", "context": "pending context",
		"options": []string{"Wait", "Proceed"}, "recommendation": "Wait",
	})
	replayAdvanceTo(t, h, from.Add(12*time.Minute))
	answerWaitEnd := replayEndWait(t, architect, answerWaitID)
	if !answerWaitEnd.Equal(from.Add(12*time.Minute)) || !answerWaitStart.Equal(from.Add(2*time.Minute)) {
		t.Fatalf("answer wait times = %s..%s, want +2m..+12m", answerWaitStart, answerWaitEnd)
	}
	replayAdvanceTo(t, h, from.Add(15*time.Minute))
	pendingResolvedAt := dataResolve(t, engineer, pendingID, "Wait for approval")
	replayAdvanceTo(t, h, from.Add(18*time.Minute))
	decisionID := dataDecide(t, engineer, map[string]any{
		"item": strconv.FormatInt(unitWait, 10), "question": "Recorded decision?",
		"options": []string{"Alpha", "Beta"}, "choice": "Alpha",
		"reason": "Decision reason", "undo": "Undo decision",
	})
	replayAdvanceTo(t, h, from.Add(20*time.Minute))
	anomalyRaisedAt := h.Clock().Now()
	var anomalyID int64
	if err := h.DB().Raw(
		`INSERT INTO anomalies (project_id, kind, "key", since, "text", tell, basis, raised_at, raised_to)
		 VALUES (?, 'issue-unrecorded', ?, ?, ?, '["owner"]', '{"basis":"","tips":[]}', ?, ?) RETURNING id`,
		projectID, "replay-page/fixed-240", anomalyRaisedAt.UTC(), "issue is still open in replay page test",
		anomalyRaisedAt.UTC(), fmt.Sprintf("[%d]", engineer2ID),
	).Scan(&anomalyID).Error; err != nil || anomalyID == 0 {
		t.Fatalf("replay page: inserting anomaly: id=%d err=%v", anomalyID, err)
	}
	replayAdvanceTo(t, h, from.Add(25*time.Minute))
	dismissReason := "known behavior for replay page test"
	var dismissed struct {
		Dismissed []int64 `json:"dismissed"`
		Gone      []int64 `json:"gone"`
	}
	dataDoJSON(t, architect, "reconcile.dismiss", map[string]any{"ids": []int64{anomalyID}, "reason": dismissReason}, &dismissed)
	if !slices.Equal(dismissed.Dismissed, []int64{anomalyID}) || len(dismissed.Gone) != 0 {
		t.Fatalf("reconcile.dismiss = %+v, want anomaly %d dismissed", dismissed, anomalyID)
	}
	dismissedAt := h.Clock().Now()
	var dismissDecisionID int64
	if err := h.DB().Raw(`SELECT dismiss_decision FROM anomalies WHERE id = ?`, anomalyID).Scan(&dismissDecisionID).Error; err != nil || dismissDecisionID == 0 {
		t.Fatalf("replay page: reading dismiss decision: id=%d err=%v", dismissDecisionID, err)
	}
	replayAdvanceTo(t, h, from.Add(30*time.Minute))
	clearedAt := h.Clock().Now()
	if err := h.DB().Exec(`UPDATE anomalies SET cleared_at = ? WHERE id = ?`, clearedAt.UTC(), anomalyID).Error; err != nil {
		t.Fatalf("replay page: clearing anomaly: %v", err)
	}

	replayAdvanceTo(t, h, to)
	recordedAt := h.Clock().Now().Add(time.Minute)
	replayAdvanceTo(t, h, recordedAt)
	backfillOccurredAt := from.Add(4 * time.Minute)
	backfilledStarted := replayRecordOne(t, engineer, "started", unitBackfill, map[string]any{
		"before":      replanned.EventID,
		"occurred_at": backfillOccurredAt.UTC().Format(time.RFC3339),
	})
	submittedOccurredAt := from.Add(8 * time.Minute)
	backfilledSubmitted := replayRecordOne(t, engineer, "submitted", unitOccur, map[string]any{
		"note":        "ready for review",
		"reason":      "all work items complete, targeted tests pass",
		"occurred_at": submittedOccurredAt.UTC().Format(time.RFC3339),
	})

	ctx := replayPageBrowser(t)
	pageNavigate(t, ctx, replayPageURL(h.URL(), dataApp, from, to))
	pageWaitStatus(t, ctx, 15*time.Second, "ok")

	counts := replayPageCounts(t, ctx)
	if counts.InProgress != "1" || counts.Review != "0" || counts.Approved != "0" {
		t.Errorf("initial counts = %+v, want 1,0,0", counts)
	}
	units := replayPageUnits(t, ctx)
	early := replayPageUnitOf(t, units, unitEarly)
	if len(early.Phases) == 0 || early.Phases[0].Phase != "in-progress" || early.Phases[0].Start != replayPageISO(from) {
		t.Errorf("early unit phases = %+v, want in-progress from %s", early.Phases, replayPageISO(from))
	}
	if !earlyStarted.At.Equal(t0) {
		t.Errorf("early started at = %s, want %s", earlyStarted.At, t0)
	}

	rows := replayPageSessions(t, ctx)
	row := replayPageSessionOf(t, rows, "engineer-1")
	var answerWait *replayPageElementView
	var loadWait *replayPageElementView
	for index := range row.Elements {
		element := &row.Elements[index]
		if element.Kind != "wait" {
			continue
		}
		switch element.WaitID {
		case strconv.FormatInt(answerWaitID, 10):
			answerWait = element
		case strconv.FormatInt(loadWaitID, 10):
			loadWait = element
		}
	}
	if answerWait == nil {
		t.Fatalf("engineer-1 row has no answer wait: %+v", row.Elements)
	}
	if answerWait.Start != replayPageISO(answerWaitStart) || answerWait.End != replayPageISO(answerWaitEnd) {
		t.Errorf("answer wait span = %s..%s, want %s..%s", answerWait.Start, answerWait.End, replayPageISO(answerWaitStart), replayPageISO(answerWaitEnd))
	}
	if !strings.Contains(answerWait.Text, "Waiting for an answer from architect-a") ||
		!strings.Contains(answerWait.Text, "Which rollout order should we use?") {
		t.Errorf("answer wait text = %q, want kind, waiter and reason", answerWait.Text)
	}
	if loadWait == nil {
		t.Fatalf("engineer-1 row has no load wait: %+v", row.Elements)
	}
	if loadWait.Start != replayPageISO(loadWaitStart) || loadWait.End != replayPageISO(loadWaitEnd) {
		t.Errorf("load wait span = %s..%s, want %s..%s", loadWait.Start, loadWait.End, replayPageISO(loadWaitStart), replayPageISO(loadWaitEnd))
	}

	duration := int64(to.Sub(from) / time.Millisecond)
	replayPageSeek(t, ctx, duration)
	entries := replayPageEntries(t, ctx)

	backfillEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(backfilledStarted.EventID, 10), "")
	if !backfillEntry.Backfilled || backfillEntry.Fields.Session != "engineer-1" || backfillEntry.Fields.Action != "In progress" {
		t.Errorf("backfilled started entry = %+v, want backfilled engineer-1 In progress", backfillEntry)
	}
	if at := replayPageParseTime(t, "backfilled started at", backfillEntry.At); !replayPageApproxEqual(at, backfillOccurredAt) {
		t.Errorf("backfilled started data-at = %s, want %s", at, backfillOccurredAt)
	}
	if !strings.Contains(backfillEntry.Fields.Item, "Backfill unit") {
		t.Errorf("backfilled started item = %q, want Backfill unit", backfillEntry.Fields.Item)
	}
	replannedEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(replanned.EventID, 10), "")
	if replannedEntry.Backfilled {
		t.Errorf("replanned entry is marked backfilled: %+v", replannedEntry)
	}
	submittedEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(backfilledSubmitted.EventID, 10), "")
	if !submittedEntry.Backfilled || submittedEntry.Fields.Session != "engineer-1" ||
		submittedEntry.Fields.Action != "Submitted" ||
		submittedEntry.Fields.Reason != "all work items complete, targeted tests pass" ||
		!strings.Contains(submittedEntry.Fields.Item, "Occur unit") {
		t.Errorf("backfilled submitted entry = %+v, want backfilled Submitted with reason and item", submittedEntry)
	}
	if at := replayPageParseTime(t, "backfilled submitted at", submittedEntry.At); !replayPageApproxEqual(at, submittedOccurredAt) {
		t.Errorf("backfilled submitted data-at = %s, want %s", at, submittedOccurredAt)
	}
	indexOfEntry := func(kind, id, part string) int {
		for index, entry := range entries {
			if entry.Kind == kind && entry.ID == id && (part == "" || entry.Part == part) {
				return index
			}
		}
		t.Fatalf("entry kind=%s id=%s part=%s not found", kind, id, part)
		return -1
	}
	if indexOfEntry("event", strconv.FormatInt(backfilledStarted.EventID, 10), "") >=
		indexOfEntry("event", strconv.FormatInt(replanned.EventID, 10), "") ||
		indexOfEntry("event", strconv.FormatInt(replanned.EventID, 10), "") >=
			indexOfEntry("event", strconv.FormatInt(backfilledSubmitted.EventID, 10), "") {
		t.Errorf("backfilled event order is wrong")
	}

	waitStart := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(answerWaitID, 10), "start")
	if waitStart.Fields.Session != "engineer-1" || waitStart.Fields.WaitKind != "Waiting for an answer from architect-a" ||
		waitStart.Fields.WaitTarget != "architect-a" || waitStart.Fields.Reason != "Which rollout order should we use?" {
		t.Errorf("answer wait start fields = %+v", waitStart.Fields)
	}
	waitEnd := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(answerWaitID, 10), "end")
	if waitEnd.Fields.Session != "architect-a" {
		t.Errorf("answer wait end session = %q, want architect-a", waitEnd.Fields.Session)
	}
	loadWaitEndEntry := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(loadWaitID, 10), "end")
	if loadWaitEndEntry.Fields.Session != "engineer-1" || loadWaitEndEntry.Fields.WaitKind != "Waiting for machine load" {
		t.Errorf("service-ended load wait end entry = %+v, want engineer-1 and load wait", loadWaitEndEntry.Fields)
	}

	pendingRaise := replayPageEntryOf(t, entries, "pending", strconv.FormatInt(pendingID, 10), "raise")
	if pendingRaise.Fields.Session != "architect-a" || !strings.Contains(pendingRaise.Fields.Text, "Which rollout order?") {
		t.Errorf("pending raise entry = %+v", pendingRaise)
	}
	pendingResolve := replayPageEntryOf(t, entries, "pending", strconv.FormatInt(pendingID, 10), "resolve")
	if pendingResolve.Fields.Session != "engineer-1" || pendingResolve.Fields.Text != "Wait for approval" {
		t.Errorf("pending resolve entry = %+v", pendingResolve)
	}
	if at := replayPageParseTime(t, "pending resolved at", pendingResolve.At); !replayPageApproxEqual(at, pendingResolvedAt) {
		t.Errorf("pending resolved data-at = %s, want %s", at, pendingResolvedAt)
	}
	decisionEntry := replayPageEntryOf(t, entries, "decision", strconv.FormatInt(decisionID, 10), "")
	if decisionEntry.Fields.Session != "engineer-1" || decisionEntry.Fields.Action != "Decision" {
		t.Errorf("decision entry = %+v", decisionEntry)
	}
	for _, part := range []string{"raised", "dismissed", "cleared"} {
		replayPageEntryOf(t, entries, "anomaly", strconv.FormatInt(anomalyID, 10), part)
	}
	if replayPageHasEntry(entries, "decision", strconv.FormatInt(dismissDecisionID, 10), "") {
		t.Errorf("dismissal decision %d is listed separately", dismissDecisionID)
	}
	dismissedEntry := replayPageEntryOf(t, entries, "anomaly", strconv.FormatInt(anomalyID, 10), "dismissed")
	if dismissedEntry.Fields.Session != "engineer-2" || dismissedEntry.Fields.Reason != dismissReason {
		t.Errorf("anomaly dismissed entry = %+v, want engineer-2 and reason", dismissedEntry)
	}
	if at := replayPageParseTime(t, "anomaly dismissed at", dismissedEntry.At); !replayPageApproxEqual(at, dismissedAt) {
		t.Errorf("anomaly dismissed data-at = %s, want %s", at, dismissedAt)
	}
	if at := replayPageParseTime(t, "anomaly raised at", replayPageEntryOf(t, entries, "anomaly", strconv.FormatInt(anomalyID, 10), "raised").At); !replayPageApproxEqual(at, anomalyRaisedAt) {
		t.Errorf("anomaly raised data-at = %s, want %s", at, anomalyRaisedAt)
	}
	if at := replayPageParseTime(t, "anomaly cleared at", replayPageEntryOf(t, entries, "anomaly", strconv.FormatInt(anomalyID, 10), "cleared").At); !replayPageApproxEqual(at, clearedAt) {
		t.Errorf("anomaly cleared data-at = %s, want %s", at, clearedAt)
	}

	if got := replayPageOptions(t, ctx, "#replay-session-filter"); !slices.Equal(got, []string{"", "architect-a", "engineer-1", "engineer-2"}) {
		t.Errorf("session filter options = %v, want all four sessions", got)
	}

	replayPageSetValue(t, ctx, "#replay-session-filter", "engineer-1")
	engineer1Entries := replayPageEntries(t, ctx)
	for _, entry := range engineer1Entries {
		if entry.Fields.Session != "engineer-1" {
			t.Errorf("engineer-1 filter includes entry for %q: %+v", entry.Fields.Session, entry)
		}
	}
	if !replayPageHasEntry(engineer1Entries, "wait", strconv.FormatInt(answerWaitID, 10), "start") ||
		replayPageHasEntry(engineer1Entries, "wait", strconv.FormatInt(answerWaitID, 10), "end") {
		t.Error("engineer-1 filter wait attribution for other-ended wait is wrong")
	}
	if !replayPageHasEntry(engineer1Entries, "wait", strconv.FormatInt(loadWaitID, 10), "start") ||
		!replayPageHasEntry(engineer1Entries, "wait", strconv.FormatInt(loadWaitID, 10), "end") {
		t.Error("engineer-1 filter omits service-ended wait start or end")
	}
	if !replayPageHasEntry(engineer1Entries, "pending", strconv.FormatInt(pendingID, 10), "resolve") ||
		replayPageHasEntry(engineer1Entries, "pending", strconv.FormatInt(pendingID, 10), "raise") {
		t.Error("engineer-1 filter pending attribution is wrong")
	}
	if !replayPageHasEntry(engineer1Entries, "decision", strconv.FormatInt(decisionID, 10), "") {
		t.Error("engineer-1 filter omits its decision")
	}
	for _, part := range []string{"raised", "dismissed", "cleared"} {
		if replayPageHasEntry(engineer1Entries, "anomaly", strconv.FormatInt(anomalyID, 10), part) {
			t.Errorf("engineer-1 filter includes anomaly %s for engineer-2", part)
		}
	}
	if !replayPageHasEntry(engineer1Entries, "event", strconv.FormatInt(backfilledStarted.EventID, 10), "") ||
		!replayPageHasEntry(engineer1Entries, "event", strconv.FormatInt(backfilledSubmitted.EventID, 10), "") ||
		replayPageHasEntry(engineer1Entries, "event", strconv.FormatInt(replanned.EventID, 10), "") {
		t.Error("engineer-1 filter event attribution is wrong")
	}

	replayPageSetValue(t, ctx, "#replay-session-filter", "architect-a")
	architectEntries := replayPageEntries(t, ctx)
	for _, entry := range architectEntries {
		if !replayPageEntryAttributedTo(entry, "architect-a") {
			t.Errorf("architect-a filter includes entry for %q: %+v", entry.Fields.Session, entry)
		}
	}
	if replayPageHasEntry(architectEntries, "wait", strconv.FormatInt(answerWaitID, 10), "start") ||
		!replayPageHasEntry(architectEntries, "wait", strconv.FormatInt(answerWaitID, 10), "end") {
		t.Error("architect-a filter wait attribution is wrong")
	}
	if !replayPageHasEntry(architectEntries, "pending", strconv.FormatInt(pendingID, 10), "raise") ||
		replayPageHasEntry(architectEntries, "pending", strconv.FormatInt(pendingID, 10), "resolve") {
		t.Error("architect-a filter pending attribution is wrong")
	}
	if replayPageHasEntry(architectEntries, "decision", strconv.FormatInt(decisionID, 10), "") ||
		replayPageHasEntry(architectEntries, "decision", strconv.FormatInt(dismissDecisionID, 10), "") {
		t.Error("architect-a filter includes a decision it should not list")
	}
	if !replayPageHasEntry(architectEntries, "event", strconv.FormatInt(replanned.EventID, 10), "") {
		t.Error("architect-a filter omits replanned event")
	}
	for _, part := range []string{"raised", "dismissed", "cleared"} {
		if replayPageHasEntry(architectEntries, "anomaly", strconv.FormatInt(anomalyID, 10), part) {
			t.Errorf("architect-a filter includes anomaly %s for engineer-2", part)
		}
	}

	replayPageSetValue(t, ctx, "#replay-session-filter", "engineer-2")
	engineer2Entries := replayPageEntries(t, ctx)
	if len(engineer2Entries) != 3 {
		t.Fatalf("engineer-2 filter entries = %d, want 3 anomaly entries: %+v", len(engineer2Entries), engineer2Entries)
	}
	for _, part := range []string{"raised", "dismissed", "cleared"} {
		entry := replayPageEntryOf(t, engineer2Entries, "anomaly", strconv.FormatInt(anomalyID, 10), part)
		if entry.Fields.Session != "engineer-2" {
			t.Errorf("engineer-2 anomaly %s session = %q, want engineer-2", part, entry.Fields.Session)
		}
	}
	engineer2Dismissed := replayPageEntryOf(t, engineer2Entries, "anomaly", strconv.FormatInt(anomalyID, 10), "dismissed")
	if engineer2Dismissed.Fields.Reason != dismissReason {
		t.Errorf("engineer-2 dismissed anomaly reason = %q, want %q", engineer2Dismissed.Fields.Reason, dismissReason)
	}
}

// TestReplayPageRegisteredCauses checks that events with a registered ledger
// cause show that cause text and events without a cause say No registered
// cause.
func TestReplayPageRegisteredCauses(t *testing.T) {
	h := replayPageHarness(t, dataApp)
	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	h.Settle()

	t0 := h.Clock().Now()
	causedUnit := replayCreateItem(t, architect, dataApp, "caused unit", map[string]any{"kind": "unit", "title": "Caused unit"})
	plainUnit := replayCreateItem(t, architect, dataApp, "plain unit", map[string]any{"kind": "unit", "title": "Plain unit"})
	for _, id := range []int64{causedUnit, plainUnit} {
		replayRecordOne(t, architect, "dispatched", id, map[string]any{"assignee": "engineer-1"})
	}
	question := "Which replay cause should be registered?"
	decisionID := dataDecide(t, architect, map[string]any{
		"project": dataApp, "item": strconv.FormatInt(causedUnit, 10), "source": "user",
		"question": question, "choice": "Proceed",
	})
	from := t0.Add(time.Minute)
	replayAdvanceTo(t, h, from)
	startAt := from.Add(time.Minute)
	replayAdvanceTo(t, h, startAt)
	caused := replayRecordOne(t, engineer, "started", causedUnit, map[string]any{
		"causes": []map[string]any{{"kind": "decision", "id": decisionID}},
	})
	plain := replayRecordOne(t, engineer, "started", plainUnit, nil)
	to := startAt.Add(time.Minute)
	replayAdvanceTo(t, h, to)

	show := replayShow(t, architect, causedUnit)
	var ledgerCauses []replayCauseWire
	for _, event := range show.Events {
		if event.ID == caused.EventID {
			ledgerCauses = event.Causes
		}
	}
	if len(ledgerCauses) != 1 {
		t.Fatalf("ledger.show causes for event %d = %+v, want one decision cause", caused.EventID, ledgerCauses)
	}
	wantCause := ledgerCauses[0].Text
	wantText := fmt.Sprintf("Decision %d (%s): %s", decisionID, dataApp, question)
	if wantCause != wantText {
		t.Fatalf("registered cause text = %q, want %q", wantCause, wantText)
	}
	plainShow := replayShow(t, architect, plainUnit)
	for _, event := range plainShow.Events {
		if event.ID == plain.EventID && len(event.Causes) != 0 {
			t.Fatalf("ledger.show causes for plain event %d = %+v, want none", plain.EventID, event.Causes)
		}
	}

	ctx := replayPageBrowser(t)
	pageNavigate(t, ctx, replayPageURL(h.URL(), dataApp, from, to))
	pageWaitStatus(t, ctx, 15*time.Second, "ok")
	replayPageSeek(t, ctx, int64(to.Sub(from)/time.Millisecond))
	entries := replayPageEntries(t, ctx)

	causedEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(caused.EventID, 10), "")
	if causedEntry.Fields.Causes != wantCause {
		t.Errorf("caused event causes = %q, want registered ledger text %q", causedEntry.Fields.Causes, wantCause)
	}
	plainEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(plain.EventID, 10), "")
	if plainEntry.Fields.Causes != "No registered cause" {
		t.Errorf("plain event causes = %q, want No registered cause", plainEntry.Fields.Causes)
	}
}

// TestReplayPageBoardedApprovedPhase checks that a unit stays in the approved
// phase through boarded and unboarded events until landed, keeps its landed
// marker, and lists the boarded and unboarded entries.
func TestReplayPageBoardedApprovedPhase(t *testing.T) {
	h := replayPageHarness(t, dataApp)
	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	h.Settle()

	repo := h.Repo(dataApp)
	base := repo.RemoteHeads()["main"]
	if base == "" {
		t.Fatalf("replay page: project %q has no main branch", dataApp)
	}
	const branch = "replay-boarded-phase"
	wt := repo.Worktree(repo.Path(), branch)
	commit := repo.Commit(wt, map[string]string{"replay-boarded-phase.txt": "boarded\n"})

	t0 := h.Clock().Now()
	unit := replayCreateItem(t, architect, dataApp, "boarded phase unit", map[string]any{"kind": "unit", "title": "Boarded phase unit"})
	replayRecordOne(t, architect, "dispatched", unit, map[string]any{"assignee": "engineer-1"})
	replayRecordOne(t, engineer, "started", unit, map[string]any{"branch": branch})
	replayRecordOne(t, engineer, "submitted", unit, map[string]any{"commit": commit})
	replayRecordOne(t, architect, "approved", unit, map[string]any{"commit": commit})
	from := t0.Add(time.Minute)
	replayAdvanceTo(t, h, from)

	boardedAt := from.Add(2 * time.Minute)
	replayAdvanceTo(t, h, boardedAt)
	boarded := replayRecordOne(t, engineer, "boarded", unit, map[string]any{
		"branch": branch, "commit": commit, "base": base,
	})
	var stored struct {
		Branch string `gorm:"column:branch"`
		Commit string `gorm:"column:commit"`
		Base   string `gorm:"column:base"`
	}
	if err := h.DB().Raw(`SELECT branch, "commit", base FROM events WHERE id = ?`, boarded.EventID).Scan(&stored).Error; err != nil {
		t.Fatalf("replay page: reading boarded event %d: %v", boarded.EventID, err)
	}
	if stored.Branch != branch || stored.Commit != commit || stored.Base != base {
		t.Errorf("stored boarded branch/commit/base = %q/%q/%q, want %q/%q/%q", stored.Branch, stored.Commit, stored.Base, branch, commit, base)
	}

	unboardedAt := from.Add(4 * time.Minute)
	replayAdvanceTo(t, h, unboardedAt)
	unboarded := replayRecordOne(t, engineer, "unboarded", unit, map[string]any{"note": "leaving train for more work"})

	landedAt := from.Add(6 * time.Minute)
	replayAdvanceTo(t, h, landedAt)
	landed := replayRecordOne(t, architect, "landed", unit, map[string]any{"commit": commit})
	to := from.Add(8 * time.Minute)
	replayAdvanceTo(t, h, to)

	ctx := replayPageBrowser(t)
	pageNavigate(t, ctx, replayPageURL(h.URL(), dataApp, from, to))
	pageWaitStatus(t, ctx, 15*time.Second, "ok")

	checkApproved := func(label string, at time.Time) {
		t.Helper()
		replayPageSeek(t, ctx, int64(at.Sub(from)/time.Millisecond))
		unitView := replayPageUnitOf(t, replayPageUnits(t, ctx), unit)
		if len(unitView.Phases) != 1 {
			t.Fatalf("%s: unit phases = %+v, want one approved phase", label, unitView.Phases)
		}
		phase := unitView.Phases[0]
		if phase.Phase != "approved" || phase.Start != replayPageISO(from) || phase.End != replayPageISO(at) {
			t.Errorf("%s: unit phase = %+v, want approved %s..%s", label, phase, replayPageISO(from), replayPageISO(at))
		}
		if len(unitView.Markers) != 0 {
			t.Errorf("%s: unit markers = %+v, want none before landing", label, unitView.Markers)
		}
	}
	checkApproved("after boarded", boardedAt)
	checkApproved("after unboarded", unboardedAt)

	replayPageSeek(t, ctx, int64(to.Sub(from)/time.Millisecond))
	unitView := replayPageUnitOf(t, replayPageUnits(t, ctx), unit)
	if len(unitView.Phases) != 1 {
		t.Fatalf("landed unit phases = %+v, want one approved phase", unitView.Phases)
	}
	approved := unitView.Phases[0]
	if approved.Phase != "approved" || approved.Start != replayPageISO(from) || approved.End != replayPageISO(landedAt) {
		t.Errorf("landed unit approved phase = %+v, want approved %s..%s", approved, replayPageISO(from), replayPageISO(landedAt))
	}
	if len(unitView.Markers) != 1 || unitView.Markers[0].Marker != "landed" || unitView.Markers[0].At != replayPageISO(landedAt) {
		t.Errorf("landed unit markers = %+v, want landed at %s", unitView.Markers, replayPageISO(landedAt))
	}

	entries := replayPageEntries(t, ctx)
	boardedEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(boarded.EventID, 10), "")
	unboardedEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(unboarded.EventID, 10), "")
	landedEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(landed.EventID, 10), "")
	if boardedEntry.Fields.Action != "Boarded" {
		t.Errorf("boarded entry action = %q, want Boarded", boardedEntry.Fields.Action)
	}
	if unboardedEntry.Fields.Action != "Unboarded" || unboardedEntry.Fields.Reason != "leaving train for more work" {
		t.Errorf("unboarded entry = %+v, want Unboarded with note reason", unboardedEntry)
	}
	if landedEntry.Fields.Action != "Landed" {
		t.Errorf("landed entry action = %q, want Landed", landedEntry.Fields.Action)
	}
	indexOf := func(id int64) int {
		want := strconv.FormatInt(id, 10)
		for index, entry := range entries {
			if entry.Kind == "event" && entry.ID == want {
				return index
			}
		}
		t.Fatalf("entry for event %d not found", id)
		return -1
	}
	if indexOf(boarded.EventID) >= indexOf(unboarded.EventID) || indexOf(unboarded.EventID) >= indexOf(landed.EventID) {
		t.Errorf("boarded/unboarded/landed entry order is wrong")
	}
}

// TestReplayPageReadOnly checks that replay controls send only GET requests
// and leave the ledger, anomalies and telemetry tables unchanged.
func TestReplayPageReadOnly(t *testing.T) {
	h := replayPageHarness(t, dataApp, dataWeb)
	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	_ = h.Session(dataApp, "engineer-2")
	h.Settle()
	projectID := replayPageProjectID(t, h, dataApp)
	engineer2ID := replayPagingSessionID(t, h, "engineer-2")

	base := h.Clock().Now()
	unit := replayCreateItem(t, architect, dataApp, "read-only unit", map[string]any{"kind": "unit", "title": "Read-only unit"})
	replayRecordOne(t, architect, "dispatched", unit, map[string]any{"assignee": "engineer-1"})
	replayRecordOne(t, engineer, "started", unit, nil)
	raisedAt := h.Clock().Now()
	var anomalyID int64
	if err := h.DB().Raw(
		`INSERT INTO anomalies (project_id, kind, "key", since, "text", tell, basis, raised_at, raised_to)
		 VALUES (?, 'issue-unrecorded', ?, ?, ?, '["owner"]', '{"basis":"","tips":[]}', ?, ?) RETURNING id`,
		projectID, "replay-page/read-only", raisedAt.UTC(), "issue is still open in read-only test",
		raisedAt.UTC(), fmt.Sprintf("[%d]", engineer2ID),
	).Scan(&anomalyID).Error; err != nil || anomalyID == 0 {
		t.Fatalf("replay page: inserting anomaly: id=%d err=%v", anomalyID, err)
	}

	from := base.Add(time.Minute)
	to := from.Add(20 * time.Minute)
	busyStart := from.Add(2 * time.Minute)
	replayAdvanceTo(t, h, busyStart)
	replayPageExportLogs(t, engineer, []*logsv1.LogRecord{
		replayPagingLogRecord("api_request", 1, busyStart.Add(10*time.Second), map[string]*commonv1.AnyValue{
			"model": replayPagingAnyString("replay-model"), "input_tokens": replayPagingAnyInt(10),
			"output_tokens": replayPagingAnyInt(5), "duration_ms": replayPagingAnyInt(100), "success": replayPagingAnyBool(true),
		}),
		replayPagingLogRecord("tool_result", 2, busyStart.Add(20*time.Second), map[string]*commonv1.AnyValue{
			"tool_name": replayPagingAnyString("Bash"), "success": replayPagingAnyBool(true), "duration_ms": replayPagingAnyInt(20),
		}),
	})
	replayPageExportActiveMetrics(t, engineer, []*metricsv1.NumberDataPoint{
		replayPageActivePoint(busyStart, busyStart.Add(30*time.Second), 60),
	})
	sid := replayPagingSessionID(t, h, "engineer-1")
	replayPageDrainTelemetry(t, h, sid, 2, 1)
	replayAdvanceTo(t, h, to)
	h.Settle()
	before := replayPageReadOnlySnapshotOf(t, h, architect)

	ctx := replayPageBrowser(t)
	requests := pageListenRequests(t, ctx)
	pageNavigate(t, ctx, replayPageURL(h.URL(), dataApp, from, to))
	pageWaitStatus(t, ctx, 15*time.Second, "ok")

	replayPageSetValue(t, ctx, "#replay-project", dataWeb)
	replayPageWait(t, ctx, "switch to web project", `(() => {
		const params = new URLSearchParams(window.location.search);
		return params.get("project") === "example/web" &&
			document.getElementById("replay-project")?.value === "example/web" &&
			document.getElementById("status")?.dataset.state === "ok";
	})()`)
	replayPageSetValue(t, ctx, "#replay-project", dataApp)
	replayPageWait(t, ctx, "switch back to app project", `(() => {
		const params = new URLSearchParams(window.location.search);
		return params.get("project") === "example/app" &&
			document.getElementById("replay-project")?.value === "example/app" &&
			document.getElementById("status")?.dataset.state === "ok";
	})()`)

	replayPageClick(t, ctx, `[data-range="7d"]`)
	replayPageWait(t, ctx, "quick range 7d", `(() => {
		const params = new URLSearchParams(window.location.search);
		const from = Date.parse(params.get("from") || "");
		const to = Date.parse(params.get("to") || "");
		return params.get("project") === "example/app" &&
			document.getElementById("status")?.dataset.state === "ok" &&
			Number.isFinite(from) && Number.isFinite(to) && to - from === 7 * 86400000;
	})()`)

	beforePlay := replayPageCurrentTime(t, ctx)
	replayPageClick(t, ctx, "#replay-play")
	replayPageWait(t, ctx, "playback playing", `document.getElementById("replay-play")?.dataset.state === "playing"`)
	if err := browser.Advance(ctx, 10*time.Second); err != nil {
		t.Fatalf("replay page: advancing playback: %v", err)
	}
	if afterPlay := replayPageCurrentTime(t, ctx); afterPlay == beforePlay {
		t.Errorf("replay page: current time did not advance during playback: %q", afterPlay)
	}
	replayPageClick(t, ctx, "#replay-play")
	replayPageWait(t, ctx, "playback paused", `document.getElementById("replay-play")?.dataset.state === "paused"`)

	replayPageSetValue(t, ctx, "#replay-session-filter", "engineer-1")
	replayPageWait(t, ctx, "session filter", `document.querySelectorAll("#replay-sessions article.replay-session").length === 1 && document.querySelector("#replay-sessions article.replay-session")?.dataset.session === "engineer-1"`)

	replayPageClick(t, ctx, `#replay-sessions article.replay-session[data-session="engineer-1"] [data-kind="busy"]`)
	replayPageWait(t, ctx, "telemetry details", `document.querySelectorAll("#replay-details [data-record-name]").length === 2`)
	h.Settle()

	entries := requests.snapshot()
	if len(entries) == 0 {
		t.Fatal("replay page: browser recorded no requests")
	}
	sawReplay := false
	sawTelemetry := false
	for _, entry := range entries {
		if entry.Method != http.MethodGet {
			t.Errorf("replay page: request %s %s did not use GET", entry.Method, entry.URL)
		}
		parsed, err := url.Parse(entry.URL)
		if err != nil {
			t.Errorf("replay page: parsing request URL %q: %v", entry.URL, err)
			continue
		}
		switch parsed.Path {
		case "/replay/":
			sawReplay = true
		case "/api/v1/replay/telemetry":
			sawTelemetry = true
		}
	}
	if !sawTelemetry {
		t.Errorf("replay page: recorded requests missing detail load: %+v", entries)
	}
	if !sawReplay {
		t.Errorf("replay page: recorded requests missing replay page document: %+v", entries)
	}

	after := replayPageReadOnlySnapshotOf(t, h, architect)
	if before.Ledger != after.Ledger {
		t.Errorf("replay page: ledger.show changed after page interactions\nbefore: %s\nafter: %s", before.Ledger, after.Ledger)
	}
	if before.Anomalies != after.Anomalies {
		t.Errorf("replay page: anomalies changed after page interactions\nbefore: %s\nafter: %s", before.Anomalies, after.Anomalies)
	}
	if before.TelemetryEvents != after.TelemetryEvents {
		t.Errorf("replay page: telemetry_events changed after page interactions\nbefore: %s\nafter: %s", before.TelemetryEvents, after.TelemetryEvents)
	}
	if before.TelemetryPoints != after.TelemetryPoints {
		t.Errorf("replay page: telemetry_points changed after page interactions\nbefore: %s\nafter: %s", before.TelemetryPoints, after.TelemetryPoints)
	}
}
