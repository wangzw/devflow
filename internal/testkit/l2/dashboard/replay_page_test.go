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

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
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
}

type replayPageMarkerView struct {
	Marker string `json:"marker"`
	At     string `json:"at"`
}

type replayPageUnitView struct {
	Item       string                 `json:"item"`
	Title      string                 `json:"title"`
	Label      string                 `json:"label"`
	LabelPhase string                 `json:"labelPhase"`
	Phases     []replayPagePhaseView  `json:"phases"`
	Markers    []replayPageMarkerView `json:"markers"`
}

type replayPageEntryFields struct {
	Time    string `json:"time"`
	Session string `json:"session"`
	Action  string `json:"action"`
	Item    string `json:"item"`
	Reason  string `json:"reason"`
	Causes  string `json:"causes"`
	Text    string `json:"text"`
}

type replayPageEntryView struct {
	Kind       string                `json:"kind"`
	ID         string                `json:"id"`
	Part       string                `json:"part"`
	At         string                `json:"at"`
	Backfilled bool                  `json:"backfilled"`
	Fields     replayPageEntryFields `json:"fields"`
}

// replayPageElementView is one mark on a session lane: "busy" for a run of
// activity with its level, "fill-<kind>" for what the activity strip shows
// where there is no activity, and "bar-<kind>" for the thin bars of waits and
// questions to the user under it.
type replayPageElementView struct {
	Kind  string `json:"kind"`
	Level string `json:"level"`
	Start string `json:"start"`
	End   string `json:"end"`
	Text  string `json:"text"`
}

type replayPageSessionView struct {
	Session  string                  `json:"session"`
	Label    string                  `json:"label"`
	Dim      string                  `json:"dim"`
	Elements []replayPageElementView `json:"elements"`
}

// replayPageGeometryJS defines, inside a function of (from, to) in
// milliseconds, the helpers that turn a lane mark's --x and --w custom
// properties, in percent of the range, back into ISO times.
const replayPageGeometryJS = `
  const iso = (share) => new Date(Math.round(from + (share / 100) * (to - from))).toISOString();
  const x = (node) => Number(node.style.getPropertyValue("--x"));
  const w = (node) => Number(node.style.getPropertyValue("--w"));
  const text = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
`

const replayPageCountsScript = `(() => {
  const value = (phase) => {
    const node = document.querySelector('#rp-counts .rp-count[data-phase="' + phase + '"] strong');
    return node ? (node.textContent || "") : "";
  };
  return { inProgress: value("in-progress"), review: value("review"), approved: value("approved") };
})()`

const replayPageUnitsScript = `((from, to) => {` + replayPageGeometryJS + `
  return Array.from(document.querySelectorAll("#timeline .rp-unit")).map((row) => {
    const label = row.querySelector(".rp-phase-now");
    return {
      item: row.dataset.unit || "",
      title: text(row.querySelector(".rp-title")),
      label: text(label),
      labelPhase: label ? label.dataset.phase || "" : "",
      phases: Array.from(row.querySelectorAll(".rp-unit-track .rp-phase")).map((node) => ({
        phase: node.dataset.phase || "", start: iso(x(node)), end: iso(x(node) + w(node)),
      })),
      markers: Array.from(row.querySelectorAll(".rp-unit-track .rp-marker")).map((node) => ({
        marker: node.dataset.marker || "", at: iso(x(node)),
      })),
    };
  });
})(%d, %d)`

const replayPageEntriesScript = `(() => {
  const text = (node) => node ? node.textContent.replace(/\s+/g, " ").trim() : "";
  return Array.from(document.querySelectorAll("#log .rp-entry")).map((article) => {
    const key = article.dataset.key || "";
    const first = key.indexOf(":");
    const second = key.indexOf(":", first + 1);
    const head = article.querySelector(".rp-entry-head");
    const time = article.querySelector(".rp-entry-time");
    const moment = /^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d UTC[+-]\d\d:\d\d)/.exec(time ? time.getAttribute("title") || "" : "");
    const reason = article.querySelector(".rp-entry-body > .rp-reason");
    const reasonLabel = reason ? reason.querySelector(":scope > .muted") : null;
    const plain = Array.from(article.querySelectorAll(".rp-entry-body > p.rp-text")).find((node) => !node.classList.contains("rp-reason"));
    const marks = head ? Array.from(head.querySelectorAll(":scope > .pill, :scope > .tag")) : [];
    return {
      kind: key.slice(0, first),
      part: key.slice(first + 1, second),
      id: key.slice(second + 1),
      at: moment ? moment[1] : "",
      backfilled: marks.some((node) => text(node) === "backfilled"),
      fields: {
        time: text(time),
        session: text(head ? head.querySelector(":scope > strong") : null),
        action: marks.length ? text(marks[0]) : "",
        item: text(article.querySelector(".rp-item")),
        reason: reason ? text(reason).slice(reasonLabel ? text(reasonLabel).length : 0).trim() : "",
        causes: text(article.querySelector(".rp-cause")),
        text: text(plain),
      },
    };
  });
})()`

const replayPageSessionsScript = `((from, to) => {` + replayPageGeometryJS + `
  return Array.from(document.querySelectorAll("#timeline .rp-session")).map((row) => ({
    session: row.dataset.session || "",
    label: text(row.querySelector(".rp-state")),
    dim: row.dataset.dim || "",
    elements: Array.from(row.querySelectorAll(".rp-strip > i, .rp-bars > i")).map((node) => ({
      kind: node.classList.contains("rp-busy") ? "busy" : (node.parentElement.classList.contains("rp-bars") ? "bar-" : "fill-") + (node.dataset.kind || ""),
      level: node.dataset.level || "",
      start: iso(x(node)),
      end: iso(x(node) + w(node)),
      text: text(node),
    })),
  }));
})(%d, %d)`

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

// replayPageBrowser opens a browser page with manual timers at 1440 by 900,
// where the replay page shows the timeline and the log side by side.
func replayPageBrowser(t *testing.T) context.Context {
	t.Helper()
	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("replay page: setting the viewport: %v", err)
	}
	return ctx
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

func replayPageUnits(t *testing.T, ctx context.Context, from, to time.Time) []replayPageUnitView {
	t.Helper()
	return pageEval[[]replayPageUnitView](t, ctx, fmt.Sprintf(replayPageUnitsScript, from.UnixMilli(), to.UnixMilli()))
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

func replayPageSessions(t *testing.T, ctx context.Context, from, to time.Time) []replayPageSessionView {
	t.Helper()
	return pageEval[[]replayPageSessionView](t, ctx, fmt.Sprintf(replayPageSessionsScript, from.UnixMilli(), to.UnixMilli()))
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

// replayPageNear reports whether the ISO time got, read back from a lane
// mark's position, is want within the rounding of a position on a range of
// span.
func replayPageNear(got string, want time.Time, span time.Duration) bool {
	parsed, err := time.Parse(time.RFC3339Nano, got)
	if err != nil {
		return false
	}
	diff := parsed.Sub(want)
	if diff < 0 {
		diff = -diff
	}
	return diff <= span/250000+time.Millisecond
}

// replayPageCurrentTime returns the playhead time the page publishes on
// main#content, as an ISO time with milliseconds.
func replayPageCurrentTime(t *testing.T, ctx context.Context) string {
	t.Helper()
	return replayPageAttr(t, ctx, "#content", "data-time")
}

// replayPagePlayState returns "playing" or "paused".
func replayPagePlayState(t *testing.T, ctx context.Context) string {
	t.Helper()
	if replayPageAttr(t, ctx, "#content", "data-playing") == "true" {
		return "playing"
	}
	return "paused"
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

// replayPageMouseClick clicks the middle of the element matching selector
// with the mouse, scrolled into view first.
func replayPageMouseClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	point := pageEval[[]float64](t, ctx, fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return [];
		node.scrollIntoView({ block: "center", inline: "nearest" });
		const box = node.getBoundingClientRect();
		return [box.left + box.width / 2, box.top + box.height / 2];
	})()`, pageJS(selector)))
	if len(point) != 2 {
		t.Fatalf("replay page: mouse click target %s not found", selector)
	}
	if _, err := chromedp.Run(ctx, chromedp.MouseClickXY(point[0], point[1])); err != nil {
		t.Fatalf("replay page: clicking %s: %v", selector, err)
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

// replayPageSetRange types the browser-local date and time of from and to
// (RFC 3339 times) into the range fields and applies them; it returns the
// values typed.
func replayPageSetRange(t *testing.T, ctx context.Context, from, to string) []string {
	t.Helper()
	typed := pageEval[[]string](t, ctx, fmt.Sprintf(`(() => {
		const local = (iso) => {
			const date = new Date(Date.parse(iso));
			const pad = (value) => String(value).padStart(2, "0");
			return date.getFullYear() + "-" + pad(date.getMonth() + 1) + "-" + pad(date.getDate()) + "T" + pad(date.getHours()) + ":" + pad(date.getMinutes());
		};
		const fromNode = document.getElementById("range-from");
		const toNode = document.getElementById("range-to");
		const apply = Array.from(document.querySelectorAll("#range button.tool")).find((node) => node.textContent.trim() === "Apply");
		if (!fromNode || !toNode || !apply) return [];
		fromNode.value = local(%s);
		toNode.value = local(%s);
		apply.click();
		return [fromNode.value, toNode.value];
	})()`, pageJS(from), pageJS(to)))
	if len(typed) != 2 {
		t.Fatalf("replay page: cannot set range %q..%q", from, to)
	}
	return typed
}

// replayPageSeek clicks the time axis at share of the range with the mouse,
// as a user moves the playhead, and returns the width of the axis in pixels.
func replayPageSeek(t *testing.T, ctx context.Context, share float64) float64 {
	t.Helper()
	point := pageEval[[]float64](t, ctx, fmt.Sprintf(`(() => {
		const overlay = document.querySelector("#timeline .rp-overlay");
		const axis = document.querySelector("#timeline .rp-axis-track");
		if (!overlay || !axis) return [];
		const box = overlay.getBoundingClientRect();
		const line = axis.getBoundingClientRect();
		return [box.left + box.width * %g, line.top + line.height / 2, box.width];
	})()`, share))
	if len(point) != 3 || point[2] <= 0 {
		t.Fatal("replay page: cannot find the time axis")
	}
	if _, err := chromedp.Run(ctx, chromedp.MouseClickXY(point[0], point[1])); err != nil {
		t.Fatalf("replay page: clicking the time axis: %v", err)
	}
	return point[2]
}

// replayPageSeekShare moves the playhead to at with the mouse and checks that
// it lands within a pixel of it.
func replayPageSeekShare(t *testing.T, ctx context.Context, from, to, at time.Time) {
	t.Helper()
	width := replayPageSeek(t, ctx, float64(at.Sub(from))/float64(to.Sub(from)))
	got := replayPageParseTime(t, "playhead after a click on the axis", replayPageCurrentTime(t, ctx))
	diff := got.Sub(at)
	if diff < 0 {
		diff = -diff
	}
	if limit := time.Duration(float64(to.Sub(from)) / width); diff > limit {
		t.Errorf("playhead after a click at %s = %s, want within a pixel (%s)", at, got, limit)
	}
}

// replayPageSliderKey presses key on the playhead slider.
func replayPageSliderKey(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	if !pageEval[bool](t, ctx, `(() => { const node = document.querySelector('#timeline [role="slider"]'); if (!node) return false; node.focus(); return true; })()`) {
		t.Fatal("replay page: no playhead slider")
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(key)); err != nil {
		t.Fatalf("replay page: pressing %q on the playhead: %v", key, err)
	}
}

// replayPageEnd moves the playhead to the end of the range with the End key
// on the playhead slider.
func replayPageEnd(t *testing.T, ctx context.Context) {
	t.Helper()
	replayPageSliderKey(t, ctx, kb.End)
}

func replayPageWait(t *testing.T, ctx context.Context, what, expr string) {
	t.Helper()
	pageWait(t, ctx, 10*time.Second, what, expr)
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

// replayPageEntryTime returns the full time of entry, which its time button
// gives to the second.
func replayPageEntryTime(t *testing.T, entry replayPageEntryView) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04:05 UTC-07:00", entry.At)
	if err != nil {
		t.Fatalf("replay page: parse the time %q of entry %s:%s:%s: %v", entry.At, entry.Kind, entry.Part, entry.ID, err)
	}
	return at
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

// replayPageHover moves the mouse over share of the range on the lane of
// session and returns the tooltip it shows.
func replayPageHover(t *testing.T, ctx context.Context, session string, share float64) string {
	t.Helper()
	point := pageEval[[]float64](t, ctx, fmt.Sprintf(`(() => {
		const track = document.querySelector('#timeline .rp-session-track[data-session=' + JSON.stringify(%s) + ']');
		const overlay = document.querySelector("#timeline .rp-overlay");
		if (!track || !overlay) return [];
		track.scrollIntoView({ block: "center", inline: "nearest" });
		const lane = track.getBoundingClientRect();
		const box = overlay.getBoundingClientRect();
		return [box.left + box.width * %g, lane.top + lane.height / 2];
	})()`, pageJS(session), share))
	if len(point) != 2 {
		t.Fatalf("replay page: no lane for session %q", session)
	}
	if _, err := chromedp.Run(ctx, chromedp.MouseEvent(chromedp.MouseMoved, point[0], point[1])); err != nil {
		t.Fatalf("replay page: moving the mouse over %s: %v", session, err)
	}
	return pageEval[string](t, ctx, `(() => { const tip = document.querySelector(".tip[role=tooltip]"); return tip && !tip.hidden ? tip.textContent.replace(/\s+/g, " ").trim() : ""; })()`)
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

const replayPageDashboardLink = `#views a[data-focus-key="nav:replay"]`

// replayPageProjects returns the header's project switch as "text href
// current" for each project link, or the one project's name.
func replayPageProjects(t *testing.T, ctx context.Context) []string {
	t.Helper()
	return pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#projects > a, #projects > span")).map((node) =>
		[node.textContent.trim(), node.getAttribute("href") || "", node.getAttribute("aria-current") || ""].join(" ").trim())`)
}

// replayPagePinClock sets the browser's clock to the service's, as the quick
// ranges count back from the browser's clock.
func replayPagePinClock(t *testing.T, ctx context.Context, now time.Time) {
	t.Helper()
	pageEval[bool](t, ctx, fmt.Sprintf(`(Date.now = () => %d, true)`, now.UnixMilli()))
}

// TestReplayPageEntryStatesAndAddress covers REQ-replay-019 and REQ-replay-020
// against the real service: the empty and unknown states with the header's
// project switch, the entry from the main page's replay link, and the 31-day
// rejection that keeps the range typed and the 31-day range the service
// accepts.
func TestReplayPageEntryStatesAndAddress(t *testing.T) {
	h := replayPageHarness(t)
	ctx := replayPageBrowser(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("replay page: setting viewport: %v", err)
	}

	pageNavigate(t, ctx, h.URL()+"/replay/")
	pageWaitStatus(t, ctx, 10*time.Second, "no-projects")
	if got := strings.TrimSpace(pageText(t, ctx, "#status")); got != "No projects registered" {
		t.Errorf("no-projects text = %q, want No projects registered", got)
	}
	if got := replayPageProjects(t, ctx); len(got) != 0 {
		t.Errorf("no-projects project switch = %q, want none", got)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" || pageEval[int](t, ctx, `document.getElementById("transport").children.length`) != 0 {
		t.Errorf("no-projects play state = %q with a playback bar, want paused without one", got)
	}

	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	pageNavigate(t, ctx, h.URL()+"/replay/")
	pageWaitStatus(t, ctx, 10*time.Second, "no-project")
	if got := strings.TrimSpace(pageText(t, ctx, "#status")); got != "Choose a project" {
		t.Errorf("no-project text = %q, want Choose a project", got)
	}
	wantLinks := []string{"example/app /replay/?project=example%2Fapp", "example/web /replay/?project=example%2Fweb"}
	if got := replayPageProjects(t, ctx); !slices.Equal(got, wantLinks) {
		t.Errorf("no-project project switch = %q, want %q", got, wantLinks)
	}
	if got := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#choose a")).map((node) => node.textContent + " " + node.getAttribute("href"))`); !slices.Equal(got, wantLinks) {
		t.Errorf("no-project choice = %q, want %q", got, wantLinks)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("no-project play state = %q, want paused", got)
	}

	pageNavigate(t, ctx, h.URL()+"/replay/?project=example%2Fmissing")
	pageWaitStatus(t, ctx, 10*time.Second, "unknown-project")
	if got := strings.TrimSpace(pageText(t, ctx, "#status")); got != "Project example/missing is not registered." {
		t.Errorf("unknown-project text = %q, want fixed text", got)
	}
	if got := replayPageProjects(t, ctx); !slices.Equal(got, wantLinks) {
		t.Errorf("unknown-project project switch = %q, want the registered projects %q", got, wantLinks)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("unknown-project play state = %q, want paused", got)
	}

	pageNavigate(t, ctx, h.URL()+"/?project=example%2Fapp")
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if got := replayPageAttr(t, ctx, replayPageDashboardLink, "href"); got != "/replay/?project=example%2Fapp" {
		t.Errorf("top replay link = %q, want /replay/?project=example%%2Fapp", got)
	}
	if got := pageEval[int](t, ctx, `document.querySelectorAll('nav#projects a[href^="/replay/"]').length`); got != 0 {
		t.Errorf("project navigation replay links = %d, want 0", got)
	}
	if got := pageEval[int](t, ctx, `Array.from(document.querySelectorAll("a")).filter((link) => (link.textContent || "").trim() === "Replay").length`); got != 1 {
		t.Errorf("page Replay links = %d, want only the single header link", got)
	}

	pageClickSelector(t, ctx, replayPageDashboardLink)
	pageWait(t, ctx, 10*time.Second, "replay page after entry click", `window.location.pathname === "/replay/" && document.getElementById("status")?.dataset.state === "ok"`)
	if got := replayPageProjects(t, ctx); !slices.Equal(got, []string{"example/app /replay/?project=example%2Fapp page", "example/web /replay/?project=example%2Fweb"}) {
		t.Errorf("project switch after entry click = %q, want example/app current", got)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("play state after entry = %q, want paused", got)
	}

	badFrom := h.Clock().Now().Add(-32 * 24 * time.Hour).UTC().Format(time.RFC3339)
	badTo := h.Clock().Now().UTC().Format(time.RFC3339)
	typed := replayPageSetRange(t, ctx, badFrom, badTo)
	pageWaitStatus(t, ctx, 10*time.Second, "invalid")
	if got := strings.TrimSpace(pageText(t, ctx, "#status")); got != "time range must not exceed 31 days" {
		t.Errorf("31-day rejection text = %q, want data detail", got)
	}
	if got := pageEval[string](t, ctx, `document.querySelector('#projects a[aria-current="page"]')?.textContent || ""`); got != dataApp {
		t.Errorf("project selection after 31-day rejection = %q, want %q", got, dataApp)
	}
	if got := []string{replayPageValue(t, ctx, "#range-from"), replayPageValue(t, ctx, "#range-to")}; !slices.Equal(got, typed) {
		t.Errorf("range inputs after 31-day rejection = %q, want the typed %q", got, typed)
	}
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("play state after 31-day rejection = %q, want paused", got)
	}
	timeBefore := replayPageCurrentTime(t, ctx)
	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("advancing page timers: %v", err)
	}
	if got := replayPageCurrentTime(t, ctx); got != timeBefore || got != "" {
		t.Errorf("current time after 31-day rejection: %q -> %q, want no playhead", timeBefore, got)
	}

	okFrom := h.Clock().Now().Add(-31 * 24 * time.Hour).UTC().Format(time.RFC3339)
	okTo := h.Clock().Now().UTC().Format(time.RFC3339)
	replayPageSetRange(t, ctx, okFrom, okTo)
	pageWaitStatus(t, ctx, 10*time.Second, "ok")
	if got := replayPagePlayState(t, ctx); got != "paused" {
		t.Errorf("play state after 31-day range = %q, want paused", got)
	}
}

// TestReplayPageCountsAndPhases covers REQ-replay-001, REQ-replay-004,
// REQ-replay-007 and REQ-replay-008 against the real replay API: the counts
// and the phases of the lanes at the start, after an approval and after a
// restart, a unit's whole sequence with its landing marker, a withdrawn unit,
// and a log entry with the reason recorded in the ledger.
func TestReplayPageCountsAndPhases(t *testing.T) {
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
	replayAdvanceTo(t, h, from.Add(50*time.Minute))
	replayRecordOne(t, architect, "approved", u4, map[string]any{"note": "approved for landing"})

	replayAdvanceTo(t, h, from.Add(60*time.Minute))
	restarted6 := replayRecordOne(t, engineer, "started", u6, nil)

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
	span := to.Sub(from)

	counts := replayPageCounts(t, ctx)
	if counts.InProgress != "3" || counts.Review != "2" || counts.Approved != "1" {
		t.Errorf("initial counts = %+v, want 3,2,1", counts)
	}
	units := replayPageUnits(t, ctx, from, to)
	early := replayPageUnitOf(t, units, u1)
	if len(early.Phases) == 0 || early.Phases[0].Phase != "in-progress" || !replayPageNear(early.Phases[0].Start, from, span) {
		t.Errorf("initial in-progress unit phases = %+v, want in-progress from %s", early.Phases, replayPageISO(from))
	}
	if early.Label != "Implementing" || early.LabelPhase != "in-progress" {
		t.Errorf("initial in-progress unit label = %q (%s), want Implementing", early.Label, early.LabelPhase)
	}
	approvedUnit := replayPageUnitOf(t, units, u6)
	if len(approvedUnit.Phases) == 0 || approvedUnit.Phases[0].Phase != "approved" || !replayPageNear(approvedUnit.Phases[0].Start, from, span) {
		t.Errorf("approved initial unit phases = %+v, want approved from the start", approvedUnit.Phases)
	}

	replayPageSeekShare(t, ctx, from, to, from.Add(55*time.Minute))
	counts = replayPageCounts(t, ctx)
	if counts.InProgress != "3" || counts.Review != "1" || counts.Approved != "2" {
		t.Errorf("counts at 14:55 = %+v, want 3,1,2 after approval", counts)
	}

	replayPageSeekShare(t, ctx, from, to, from.Add(62*time.Minute))
	if !replayPageHasEntry(replayPageEntries(t, ctx), "event", strconv.FormatInt(restarted6.EventID, 10), "") {
		t.Errorf("the restart of unit %d at 15:00 is not in the log at 15:02", u6)
	}
	counts = replayPageCounts(t, ctx)
	if counts.InProgress != "4" || counts.Review != "1" || counts.Approved != "1" {
		t.Errorf("counts at 15:02 = %+v, want 4,1,1", counts)
	}
	units = replayPageUnits(t, ctx, from, to)
	reworked := replayPageUnitOf(t, units, u6)
	foundRework := false
	for _, phase := range reworked.Phases {
		if phase.Phase == "rework" && replayPageNear(phase.Start, from.Add(60*time.Minute), span) {
			foundRework = true
		}
	}
	if !foundRework || reworked.Label != "Rework" {
		t.Errorf("unit %d at 15:02 = phases %+v label %q, want rework from 15:00", u6, reworked.Phases, reworked.Label)
	}

	replayPageSeekShare(t, ctx, from, to, from.Add(100*time.Minute))
	units = replayPageUnits(t, ctx, from, to)
	sequence := replayPageUnitOf(t, units, unit12)
	var gotPhases []string
	for _, phase := range sequence.Phases {
		gotPhases = append(gotPhases, phase.Phase)
	}
	wantPhases := []string{"in-progress", "review", "rework", "review", "approved"}
	if !slices.Equal(gotPhases, wantPhases) {
		t.Errorf("unit 12 phases = %v, want %v", gotPhases, wantPhases)
	}
	if len(sequence.Markers) != 1 || sequence.Markers[0].Marker != "landed" || !replayPageNear(sequence.Markers[0].At, from.Add(95*time.Minute), span) {
		t.Errorf("unit 12 markers = %+v, want landed at 15:35", sequence.Markers)
	}
	if sequence.Label != "Landed" {
		t.Errorf("unit 12 label after landing = %q, want Landed", sequence.Label)
	}
	withdrawn := replayPageUnitOf(t, units, unitWithdrawn)
	if len(withdrawn.Markers) != 1 || withdrawn.Markers[0].Marker != "withdrawn" || !replayPageNear(withdrawn.Markers[0].At, from.Add(70*time.Minute), span) {
		t.Errorf("withdrawn unit markers = %+v, want withdrawn at 15:10", withdrawn.Markers)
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
	if at := replayPageEntryTime(t, submittedEntry); !at.Equal(from.Add(70 * time.Minute).Truncate(time.Second)) {
		t.Errorf("submitted entry time = %s, want %s", at, from.Add(70*time.Minute))
	}
}

// TestReplayPageBusyLevelsSample covers design-testing.md fixed case 234: of
// ten full activity segments the three with three requests and tool calls are
// level 5 and the other seven level 3 against the 95th percentiles, and a
// segment with only a compaction is level 1.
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
	span := to.Sub(from)

	// Neighbouring segments of one level draw as one run.
	rows := replayPageSessions(t, ctx, from, to)
	first := replayPageSessionOf(t, rows, "engineer-1")
	busy := replayPageElementsOf(first, "busy")
	type run struct {
		level      string
		start, end time.Time
	}
	wantRuns := []run{
		{"3", from, from.Add(5 * time.Minute)},
		{"5", from.Add(5 * time.Minute), from.Add(8 * time.Minute)},
		{"3", from.Add(8 * time.Minute), to},
	}
	if len(busy) != len(wantRuns) {
		t.Fatalf("engineer-1 busy runs = %+v, want %d", busy, len(wantRuns))
	}
	for i, want := range wantRuns {
		if busy[i].Level != want.level || !replayPageNear(busy[i].Start, want.start, span) || !replayPageNear(busy[i].End, want.end, span) {
			t.Errorf("engineer-1 run %d = %+v, want level %s %s..%s", i, busy[i], want.level, replayPageISO(want.start), replayPageISO(want.end))
		}
	}
	for _, element := range first.Elements {
		if strings.HasPrefix(element.Kind, "fill-") {
			t.Errorf("engineer-1 row explains a lack of activity in a fully covered range: %+v", element)
		}
	}
	second := replayPageSessionOf(t, rows, "engineer-2")
	secondBusy := replayPageElementsOf(second, "busy")
	compaction := from.Add(30 * time.Second)
	if len(secondBusy) != 1 || secondBusy[0].Level != "1" ||
		replayPageParseTime(t, "engineer-2 start", secondBusy[0].Start).After(compaction) || !replayPageParseTime(t, "engineer-2 end", secondBusy[0].End).After(compaction) {
		t.Errorf("engineer-2 busy = %+v, want one level 1 segment over the compaction at %s", secondBusy, replayPageISO(compaction))
	}
}

// TestReplayPageWaitOverlay covers design-testing.md fixed case 239: an answer
// wait during active telemetry is drawn as one thin bar under the activity
// that overlaps the active segments in time and is not covered by them, the
// lane says the session is waiting where it was not active, and the wait's
// start and end are in the log.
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
	span := to.Sub(from)

	rows := replayPageSessions(t, ctx, from, to)
	row := replayPageSessionOf(t, rows, "engineer-1")
	bars := replayPageElementsOf(row, "bar-waiting")
	if len(bars) != 1 {
		t.Fatalf("engineer-1 wait bars = %+v, want one for wait %d", bars, waitID)
	}
	if !replayPageNear(bars[0].Start, waitStartAt, span) || !replayPageNear(bars[0].End, waitEndAt, span) {
		t.Errorf("wait bar = %s..%s, want %s..%s", bars[0].Start, bars[0].End, replayPageISO(waitStartAt), replayPageISO(waitEndAt))
	}
	busy := replayPageElementsOf(row, "busy")
	if len(busy) != 3 {
		t.Errorf("engineer-1 busy runs = %d, want 3", len(busy))
	}
	for _, element := range busy {
		start := replayPageParseTime(t, "busy start", element.Start)
		end := replayPageParseTime(t, "busy end", element.End)
		if !start.Before(waitEndAt) || !end.After(waitStartAt) {
			t.Errorf("busy run %s..%s does not overlap wait %s..%s", element.Start, element.End, replayPageISO(waitStartAt), replayPageISO(waitEndAt))
		}
	}

	replayPageSeekShare(t, ctx, from, to, from.Add(10*time.Minute))
	if label := replayPageSessionOf(t, replayPageSessions(t, ctx, from, to), "engineer-1").Label; label != "Waiting for an answer from architect-a" {
		t.Errorf("engineer-1 label in the wait = %q, want the wait", label)
	}

	replayPageEnd(t, ctx)
	entries := replayPageEntries(t, ctx)
	startEntry := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(waitID, 10), "start")
	if startEntry.Fields.Session != "engineer-1" || startEntry.Fields.Action != "Wait started" || startEntry.Fields.Text != "Waiting for an answer from architect-a" ||
		startEntry.Fields.Reason != "Which rollout order should we use?" {
		t.Errorf("wait start entry fields = %+v, want engineer-1, the answer wait on architect-a and the reason", startEntry.Fields)
	}
	if at := replayPageEntryTime(t, startEntry); !at.Equal(waitStartAt.Truncate(time.Second)) {
		t.Errorf("wait start time = %s, want %s", at, waitStartAt)
	}
	endEntry := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(waitID, 10), "end")
	if endEntry.Fields.Session != "architect-a" || endEntry.Fields.Action != "Wait ended" {
		t.Errorf("wait end entry = %+v, want architect-a ending it", endEntry.Fields)
	}
	if at := replayPageEntryTime(t, endEntry); !at.Equal(waitEndAt.Truncate(time.Second)) {
		t.Errorf("wait end time = %s, want %s", at, waitEndAt)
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
// REQ-replay-010, REQ-replay-015, REQ-replay-021 on the page: the unit already
// in progress at the start, backfilled events at their occurrence time with
// the newest entry on top, the wait bars, the question, the decision and the
// anomaly, the cause the ledger registered for an event, and whom the session
// filter attributes each entry to.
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
	replayAdvanceTo(t, h, from.Add(19*time.Minute))
	caused := replayRecordOne(t, engineer, "started", unitWait, map[string]any{
		"causes": []map[string]any{{"kind": "decision", "id": decisionID}},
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
	span := to.Sub(from)
	share := func(at time.Time) float64 { return float64(at.Sub(from)) / float64(span) }

	counts := replayPageCounts(t, ctx)
	if counts.InProgress != "1" || counts.Review != "0" || counts.Approved != "0" {
		t.Errorf("initial counts = %+v, want 1,0,0", counts)
	}
	units := replayPageUnits(t, ctx, from, to)
	early := replayPageUnitOf(t, units, unitEarly)
	if len(early.Phases) == 0 || early.Phases[0].Phase != "in-progress" || !replayPageNear(early.Phases[0].Start, from, span) {
		t.Errorf("early unit phases = %+v, want in-progress from %s", early.Phases, replayPageISO(from))
	}
	if !earlyStarted.At.Equal(t0) {
		t.Errorf("early started at = %s, want %s", earlyStarted.At, t0)
	}

	rows := replayPageSessions(t, ctx, from, to)
	row := replayPageSessionOf(t, rows, "engineer-1")
	bars := replayPageElementsOf(row, "bar-waiting")
	if len(bars) != 2 {
		t.Fatalf("engineer-1 wait bars = %+v, want the answer and the load wait", bars)
	}
	barFrom := func(start, end time.Time) bool {
		for _, bar := range bars {
			if replayPageNear(bar.Start, start, span) && replayPageNear(bar.End, end, span) {
				return true
			}
		}
		return false
	}
	if !barFrom(answerWaitStart, answerWaitEnd) {
		t.Errorf("wait bars = %+v, want the answer wait %s..%s", bars, replayPageISO(answerWaitStart), replayPageISO(answerWaitEnd))
	}
	if !barFrom(loadWaitStart, loadWaitEnd) {
		t.Errorf("wait bars = %+v, want the load wait %s..%s", bars, replayPageISO(loadWaitStart), replayPageISO(loadWaitEnd))
	}
	if tip := replayPageHover(t, ctx, "engineer-1", share(from.Add(3*time.Minute))); !strings.Contains(tip, "Waiting for an answer from architect-a") ||
		!strings.Contains(tip, "Which rollout order should we use?") {
		t.Errorf("tooltip in the answer wait = %q, want kind, waiter and reason", tip)
	}
	if tip := replayPageHover(t, ctx, "engineer-1", share(from.Add(7*time.Minute))); !strings.Contains(tip, "two end-to-end test runs use all cores") && !strings.Contains(tip, "Which rollout order should we use?") {
		t.Errorf("tooltip where both waits are open = %q, want one of them", tip)
	}

	replayPageEnd(t, ctx)
	entries := replayPageEntries(t, ctx)
	indexOfEntry := func(kind, id, part string) int {
		for index, entry := range entries {
			if entry.Kind == kind && entry.ID == id && (part == "" || entry.Part == part) {
				return index
			}
		}
		t.Fatalf("entry kind=%s id=%s part=%s not found", kind, id, part)
		return -1
	}

	backfillEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(backfilledStarted.EventID, 10), "")
	if !backfillEntry.Backfilled || backfillEntry.Fields.Session != "engineer-1" || backfillEntry.Fields.Action != "In progress" {
		t.Errorf("backfilled started entry = %+v, want backfilled engineer-1 In progress", backfillEntry)
	}
	if at := replayPageEntryTime(t, backfillEntry); !at.Equal(backfillOccurredAt.Truncate(time.Second)) {
		t.Errorf("backfilled started time = %s, want %s", at, backfillOccurredAt)
	}
	if !strings.Contains(backfillEntry.Fields.Item, "Backfill unit") {
		t.Errorf("backfilled started item = %q, want Backfill unit", backfillEntry.Fields.Item)
	}
	replannedEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(replanned.EventID, 10), "")
	if replannedEntry.Backfilled {
		t.Errorf("replanned entry is marked backfilled: %+v", replannedEntry)
	}
	// An event shows the cause the ledger registered for it, in the ledger's
	// words, and one without a cause says so.
	var ledgerCauses []replayCauseWire
	for _, event := range replayShow(t, architect, unitWait).Events {
		if event.ID == caused.EventID {
			ledgerCauses = event.Causes
		}
	}
	if len(ledgerCauses) != 1 {
		t.Fatalf("ledger.show causes for event %d = %+v, want one decision cause", caused.EventID, ledgerCauses)
	}
	if ledgerCauses[0].Kind != "decision" || ledgerCauses[0].ID != decisionID {
		t.Fatalf("ledger.show cause for event %d = %+v, want decision %d", caused.EventID, ledgerCauses[0], decisionID)
	}
	wantCause := "Cause: Decision " + strconv.FormatInt(decisionID, 10) + ": Recorded decision?"
	got := replayPageEntryOf(t, entries, "event", strconv.FormatInt(caused.EventID, 10), "").Fields.Causes
	if got != wantCause {
		t.Errorf("caused event causes = %q, want %q", got, wantCause)
	}
	if strings.Contains(got, ledgerCauses[0].Text) {
		t.Errorf("caused event causes = %q, still carries the ledger's text %q", got, ledgerCauses[0].Text)
	}
	if replannedEntry.Fields.Causes != "No registered cause" {
		t.Errorf("replanned event causes = %q, want No registered cause", replannedEntry.Fields.Causes)
	}
	submittedEntry := replayPageEntryOf(t, entries, "event", strconv.FormatInt(backfilledSubmitted.EventID, 10), "")
	if !submittedEntry.Backfilled || submittedEntry.Fields.Session != "engineer-1" ||
		submittedEntry.Fields.Action != "Submitted" ||
		submittedEntry.Fields.Reason != "all work items complete, targeted tests pass" ||
		!strings.Contains(submittedEntry.Fields.Item, "Occur unit") {
		t.Errorf("backfilled submitted entry = %+v, want backfilled Submitted with reason and item", submittedEntry)
	}
	if at := replayPageEntryTime(t, submittedEntry); !at.Equal(submittedOccurredAt.Truncate(time.Second)) {
		t.Errorf("backfilled submitted time = %s, want %s", at, submittedOccurredAt)
	}
	// The newest entry is on top.
	if indexOfEntry("event", strconv.FormatInt(backfilledSubmitted.EventID, 10), "") >=
		indexOfEntry("event", strconv.FormatInt(replanned.EventID, 10), "") ||
		indexOfEntry("event", strconv.FormatInt(replanned.EventID, 10), "") >=
			indexOfEntry("event", strconv.FormatInt(backfilledStarted.EventID, 10), "") {
		t.Errorf("backfilled event order is wrong, want the newest first")
	}

	waitStart := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(answerWaitID, 10), "start")
	if waitStart.Fields.Session != "engineer-1" || waitStart.Fields.Text != "Waiting for an answer from architect-a" ||
		waitStart.Fields.Reason != "Which rollout order should we use?" {
		t.Errorf("answer wait start fields = %+v", waitStart.Fields)
	}
	waitEnd := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(answerWaitID, 10), "end")
	if waitEnd.Fields.Session != "architect-a" {
		t.Errorf("answer wait end session = %q, want architect-a", waitEnd.Fields.Session)
	}
	loadWaitEndEntry := replayPageEntryOf(t, entries, "wait", strconv.FormatInt(loadWaitID, 10), "end")
	if loadWaitEndEntry.Fields.Session != "engineer-1" || loadWaitEndEntry.Fields.Text != "Waiting for machine load" {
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
	if at := replayPageEntryTime(t, pendingResolve); !at.Equal(pendingResolvedAt.Truncate(time.Second)) {
		t.Errorf("pending resolved time = %s, want %s", at, pendingResolvedAt)
	}
	decisionEntry := replayPageEntryOf(t, entries, "decision", strconv.FormatInt(decisionID, 10), "")
	if decisionEntry.Fields.Session != "engineer-1" || decisionEntry.Fields.Action != "Agent decision" {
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
	if at := replayPageEntryTime(t, dismissedEntry); !at.Equal(dismissedAt.Truncate(time.Second)) {
		t.Errorf("anomaly dismissed time = %s, want %s", at, dismissedAt)
	}
	if at := replayPageEntryTime(t, replayPageEntryOf(t, entries, "anomaly", strconv.FormatInt(anomalyID, 10), "raised")); !at.Equal(anomalyRaisedAt.Truncate(time.Second)) {
		t.Errorf("anomaly raised time = %s, want %s", at, anomalyRaisedAt)
	}
	if at := replayPageEntryTime(t, replayPageEntryOf(t, entries, "anomaly", strconv.FormatInt(anomalyID, 10), "cleared")); !at.Equal(clearedAt.Truncate(time.Second)) {
		t.Errorf("anomaly cleared time = %s, want %s", at, clearedAt)
	}

	if got := replayPageOptions(t, ctx, "#log .rp-select"); !slices.Equal(got, []string{"", "architect-a", "engineer-1", "engineer-2"}) {
		t.Errorf("session filter options = %v, want all four sessions", got)
	}

	replayPageSetValue(t, ctx, "#log .rp-select", "engineer-1")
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

	replayPageSetValue(t, ctx, "#log .rp-select", "architect-a")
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

	replayPageSetValue(t, ctx, "#log .rp-select", "engineer-2")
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

	replayPageClick(t, ctx, `#projects a:not([aria-current])`)
	replayPageWait(t, ctx, "switch to web project", `(() => {
		const params = new URLSearchParams(window.location.search);
		return params.get("project") === "example/web" &&
			document.querySelector('#projects a[aria-current="page"]')?.textContent === "example/web" &&
			document.getElementById("status")?.dataset.state === "ok";
	})()`)
	replayPageClick(t, ctx, `#projects a:not([aria-current])`)
	replayPageWait(t, ctx, "switch back to app project", `(() => {
		const params = new URLSearchParams(window.location.search);
		return params.get("project") === "example/app" &&
			document.querySelector('#projects a[aria-current="page"]')?.textContent === "example/app" &&
			document.getElementById("status")?.dataset.state === "ok";
	})()`)

	replayPagePinClock(t, ctx, h.Clock().Now())
	replayPageClick(t, ctx, `#range .segmented .seg:nth-child(2)`)
	replayPageWait(t, ctx, "quick range 7d", `(() => {
		const params = new URLSearchParams(window.location.search);
		const from = Date.parse(params.get("from") || "");
		const to = Date.parse(params.get("to") || "");
		return params.get("project") === "example/app" &&
			document.getElementById("status")?.dataset.state === "ok" &&
			Number.isFinite(from) && Number.isFinite(to) && to - from === 7 * 86400000;
	})()`)

	replayPageSliderKey(t, ctx, kb.Home)
	beforePlay := replayPageCurrentTime(t, ctx)
	replayPageClick(t, ctx, "#rp-play")
	replayPageWait(t, ctx, "playback playing", `document.getElementById("content")?.dataset.playing === "true"`)
	if err := browser.Advance(ctx, 10*time.Second); err != nil {
		t.Fatalf("replay page: advancing playback: %v", err)
	}
	if afterPlay := replayPageCurrentTime(t, ctx); afterPlay == beforePlay {
		t.Errorf("replay page: current time did not advance during playback: %q", afterPlay)
	}
	replayPageClick(t, ctx, "#rp-play")
	replayPageWait(t, ctx, "playback paused", `document.getElementById("content")?.dataset.playing === "false"`)

	replayPageSetValue(t, ctx, "#log .rp-select", "engineer-1")
	replayPageWait(t, ctx, "session filter", `(() => {
		const lanes = Array.from(document.querySelectorAll("#timeline .rp-session"));
		const chosen = lanes.find((lane) => lane.dataset.session === "engineer-1");
		return Boolean(chosen) && chosen.dataset.dim === "false" && lanes.filter((lane) => lane !== chosen).every((lane) => lane.dataset.dim === "true");
	})()`)

	replayPageMouseClick(t, ctx, `#timeline .rp-session[data-session="engineer-1"] .rp-strip > .rp-busy`)
	replayPageWait(t, ctx, "telemetry details", `document.querySelectorAll("#rp-log-panel-telemetry .rp-records > li").length === 2`)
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
