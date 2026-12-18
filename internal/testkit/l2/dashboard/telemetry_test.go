package dashboard

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

func telemetryHarness(t *testing.T) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()
	h.Clock().Advance(100 * time.Millisecond)
	h.Settle()
	return h
}

func telemetryAnyString(value string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: value}}
}

func telemetryAnyInt(value int64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: value}}
}

func telemetrySend(t *testing.T, s *testkit.FakeSession, at time.Time, sequence int64) {
	t.Helper()
	record := &logsv1.LogRecord{
		EventName:    "user_prompt",
		TimeUnixNano: uint64(at.UTC().UnixNano()),
		Attributes: []*commonv1.KeyValue{
			{Key: "event.name", Value: telemetryAnyString("user_prompt")},
			{Key: "event.sequence", Value: telemetryAnyInt(sequence)},
			{Key: "event.timestamp", Value: telemetryAnyString(at.UTC().Format(time.RFC3339Nano))},
			{Key: "prompt_length", Value: telemetryAnyInt(10)},
		},
	}
	body, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: []*logsv1.LogRecord{record}}},
		}},
	})
	if err != nil {
		t.Fatalf("marshaling telemetry request: %v", err)
	}
	result := s.Export("logs", body, false)
	if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("telemetry export = %+v, want 200 without partial success", result)
	}
}

func telemetryFlush(t *testing.T, h *testkit.Harness) {
	t.Helper()
	h.Settle()
	h.Clock().Advance(5 * time.Second)
	h.Settle()
	h.Clock().Advance(100 * time.Millisecond)
	h.Settle()
}

func telemetryAdvanceTo(t *testing.T, h *testkit.Harness, target time.Time) {
	t.Helper()
	h.Settle()
	now := h.Clock().Now()
	if now.After(target) {
		t.Fatalf("clock %s is already after %s", now, target)
	}
	if !now.Equal(target) {
		h.Clock().Advance(target.Sub(now))
		h.Settle()
	}
}

// TestDataTelemetryMarker covers REQ-dashboard-022 over the data API: the
// ten-minute boundary, sessions that never exported telemetry, sessions with
// telemetry switched off and no units, recovery after re-registering, and
// telemetry sent by a displaced process after takeover.
func TestDataTelemetryMarker(t *testing.T) {
	h := telemetryHarness(t)
	start := h.Clock().Now()

	engineer1 := h.Session(dataApp, "engineer-1")
	engineer2 := h.Session(dataApp, "engineer-2")
	engineerOld := h.Session(dataApp, "engineer-old")
	_ = h.Session(dataWeb, "engineer-web")
	h.Settle()

	unit := dataCreateItem(t, engineer1, map[string]any{"kind": "unit", "title": "telemetry marker unit"})
	dataRecord(t, engineer1, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
	dataRecord(t, engineer1, "started", []int64{unit}, nil)
	h.Settle()

	telemetryAdvanceTo(t, h, start.Add(time.Second))
	firstReceivedAt := h.Clock().Now()
	telemetrySend(t, engineer1, firstReceivedAt.Add(-time.Second), 1)
	telemetryFlush(t, h)

	telemetryAdvanceTo(t, h, start.Add(10*time.Minute-time.Second))
	before := dataGetDashboard(t, h.URL(), dataApp)
	dataRequireTime(t, "before grace now", before.Now, start.Add(10*time.Minute-time.Second))
	eng1 := dataFindSession(t, before.Sessions, "engineer-1")
	if eng1.NoTelemetryReceived {
		t.Error("engineer-1 is marked missing telemetry despite received records")
	}
	if eng1.LastReceived == nil {
		t.Fatal("engineer-1 last_received = nil, want received time")
	}
	dataRequireTime(t, "engineer-1 last_received", *eng1.LastReceived, firstReceivedAt)
	if len(eng1.AssigneeUnits) != 1 || eng1.AssigneeUnits[0].Item.ID != unit {
		t.Errorf("engineer-1 assignee_units = %+v, want unit %d", eng1.AssigneeUnits, unit)
	}
	eng2 := dataFindSession(t, before.Sessions, "engineer-2")
	if eng2.NoTelemetryReceived {
		t.Error("engineer-2 is marked missing telemetry before ten minutes")
	}
	if eng2.LastReceived != nil {
		t.Errorf("engineer-2 last_received = %s, want null", *eng2.LastReceived)
	}
	if len(eng2.OwnerUnits) != 0 || len(eng2.AssigneeUnits) != 0 || len(eng2.Waits) != 0 || eng2.LastRecorded != nil {
		t.Errorf("engineer-2 fields = %+v, want no units, waits or recorded events", eng2)
	}
	if len(before.Anomalies) != 0 {
		t.Errorf("anomalies before grace = %+v, want none", before.Anomalies)
	}

	telemetryAdvanceTo(t, h, start.Add(10*time.Minute))
	atGrace := dataGetDashboard(t, h.URL(), dataApp)
	dataRequireTime(t, "at grace now", atGrace.Now, start.Add(10*time.Minute))
	if got := dataSessionNames(atGrace.Sessions); !reflect.DeepEqual(got, []string{"engineer-1", "engineer-2", "engineer-old"}) {
		t.Fatalf("filtered sessions = %v, want app sessions registered in %s", got, dataApp)
	}
	eng2 = dataFindSession(t, atGrace.Sessions, "engineer-2")
	if !eng2.NoTelemetryReceived {
		t.Error("engineer-2 is not marked missing telemetry at ten minutes")
	}
	dataRequireTime(t, "engineer-2 registered_at", eng2.RegisteredAt, start)
	if len(eng2.OwnerUnits) != 0 || len(eng2.AssigneeUnits) != 0 || len(eng2.Waits) != 0 || eng2.LastRecorded != nil {
		t.Errorf("engineer-2 fields at grace = %+v, want unchanged", eng2)
	}
	old := dataFindSession(t, atGrace.Sessions, "engineer-old")
	if !old.NoTelemetryReceived {
		t.Error("engineer-old is not marked missing telemetry at ten minutes")
	}
	if dataFindSession(t, atGrace.Sessions, "engineer-1").NoTelemetryReceived {
		t.Error("engineer-1 became marked at ten minutes despite received records")
	}
	if len(atGrace.Anomalies) != 0 {
		t.Errorf("anomalies at grace = %+v, want none", atGrace.Anomalies)
	}
	allAtGrace := dataGetDashboard(t, h.URL(), "")
	web := dataFindSession(t, allAtGrace.Sessions, "engineer-web")
	if !web.NoTelemetryReceived {
		t.Error("web session is not marked missing telemetry at ten minutes")
	}
	if len(allAtGrace.Anomalies) != 0 {
		t.Errorf("all-project anomalies at grace = %+v, want none", allAtGrace.Anomalies)
	}

	engineer2.Exit()
	recoveryAt := h.Clock().Now()
	engineer2b := h.Session(dataApp, "engineer-2")
	h.Settle()
	telemetryAdvanceTo(t, h, recoveryAt.Add(time.Second))
	recoveryReceivedAt := h.Clock().Now()
	telemetrySend(t, engineer2b, recoveryReceivedAt.Add(-time.Second), 2)
	telemetryFlush(t, h)
	afterRecovery := dataGetDashboard(t, h.URL(), dataApp)
	eng2 = dataFindSession(t, afterRecovery.Sessions, "engineer-2")
	if eng2.NoTelemetryReceived {
		t.Error("engineer-2 is marked missing telemetry after re-registering and exporting")
	}
	dataRequireTime(t, "engineer-2 recovery registered_at", eng2.RegisteredAt, recoveryAt)
	if eng2.LastReceived == nil {
		t.Fatal("engineer-2 last_received after recovery = nil, want received time")
	}
	dataRequireTime(t, "engineer-2 recovery last_received", *eng2.LastReceived, recoveryReceivedAt)
	telemetryAdvanceTo(t, h, recoveryAt.Add(10*time.Minute+time.Second))
	afterGrace := dataGetDashboard(t, h.URL(), dataApp)
	if dataFindSession(t, afterGrace.Sessions, "engineer-2").NoTelemetryReceived {
		t.Error("engineer-2 marker returned after grace despite telemetry after recovery")
	}

	oldTakeoverAt := h.Clock().Now()
	_ = h.Session(dataApp, "engineer-old")
	h.Settle()
	telemetryAdvanceTo(t, h, oldTakeoverAt.Add(time.Second))
	oldReceivedAt := h.Clock().Now()
	telemetrySend(t, engineerOld, oldReceivedAt.Add(-time.Second), 3)
	telemetryFlush(t, h)
	afterTakeover := dataGetDashboard(t, h.URL(), dataApp)
	old = dataFindSession(t, afterTakeover.Sessions, "engineer-old")
	if old.NoTelemetryReceived {
		t.Error("engineer-old is marked missing telemetry after displaced process exported")
	}
	dataRequireTime(t, "engineer-old takeover registered_at", old.RegisteredAt, oldTakeoverAt)
	if old.LastReceived == nil {
		t.Fatal("engineer-old last_received after takeover = nil, want displaced process time")
	}
	dataRequireTime(t, "engineer-old displaced last_received", *old.LastReceived, oldReceivedAt)
	telemetryAdvanceTo(t, h, oldTakeoverAt.Add(10*time.Minute+time.Second))
	afterOldGrace := dataGetDashboard(t, h.URL(), dataApp)
	if dataFindSession(t, afterOldGrace.Sessions, "engineer-old").NoTelemetryReceived {
		t.Error("engineer-old marker returned after grace despite displaced process telemetry")
	}
	if len(afterOldGrace.Anomalies) != 0 {
		t.Errorf("anomalies after telemetry = %+v, want none", afterOldGrace.Anomalies)
	}
}

// TestPageTelemetryMarker covers REQ-dashboard-022 in the browser: a session
// with telemetry switched off shows the marker after ten minutes without an
// anomaly, and the marker disappears after it re-registers and exports.
func TestPageTelemetryMarker(t *testing.T) {
	h := telemetryHarness(t)
	start := h.Clock().Now()

	engineer1 := h.Session(dataApp, "engineer-page-on")
	engineer2 := h.Session(dataApp, "engineer-page-off")
	h.Settle()
	unit := pageCreateUnit(t, engineer1, "page telemetry unit")
	pageRecordEvents(t, engineer1, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-page-on"})
	pageRecordEvents(t, engineer1, "started", []int64{unit}, nil)
	h.Settle()

	telemetryAdvanceTo(t, h, start.Add(time.Second))
	firstReceivedAt := h.Clock().Now()
	telemetrySend(t, engineer1, firstReceivedAt.Add(-time.Second), 1)
	telemetryFlush(t, h)
	telemetryAdvanceTo(t, h, start.Add(10*time.Minute))

	ctx := browser.New(t, browser.WithManualTimers())
	pageNavigate(t, ctx, h.URL()+"/?project="+url.QueryEscape(dataApp))
	pageWaitStatus(t, ctx, 10*time.Second, "ok")

	offSelector := `#sessions article.item.session[data-name="engineer-page-off"]`
	onSelector := `#sessions article.item.session[data-name="engineer-page-on"]`
	pageWaitTextContains(t, ctx, 10*time.Second, "missing telemetry marker", offSelector, "No telemetry received")
	if got := strings.TrimSpace(pageText(t, ctx, offSelector+" .no-telemetry")); got != "No telemetry received" {
		t.Errorf("no telemetry marker = %q, want %q", got, "No telemetry received")
	}
	offText := pageText(t, ctx, offSelector)
	for _, want := range []string{
		"Units as owner (0)", "Units as assignee (0)", "Waiting", "Last recorded", "Never", "Name registered",
	} {
		if !strings.Contains(offText, want) {
			t.Errorf("engineer-page-off session should contain %q: %q", want, offText)
		}
	}
	if n := pageEval[int](t, ctx, fmt.Sprintf(`document.querySelectorAll(%s).length`, pageJS(onSelector+" .no-telemetry"))); n != 0 {
		t.Errorf("engineer-page-on has %d no-telemetry markers, want 0", n)
	}
	onText := pageText(t, ctx, onSelector)
	onRecorded := start.In(time.Local).Format("2006-01-02 15:04:05")
	for _, want := range []string{"Units as owner (1)", "Units as assignee (1)", "page telemetry unit", "Last recorded", onRecorded} {
		if !strings.Contains(onText, want) {
			t.Errorf("engineer-page-on session should contain %q: %q", want, onText)
		}
	}
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#anomalies .anomaly").length`); n != 0 {
		t.Errorf("anomalies = %d, want none for missing telemetry", n)
	}

	engineer2.Exit()
	recoveryAt := h.Clock().Now()
	engineer2b := h.Session(dataApp, "engineer-page-off")
	h.Settle()
	telemetryAdvanceTo(t, h, recoveryAt.Add(time.Second))
	recoveryReceivedAt := h.Clock().Now()
	telemetrySend(t, engineer2b, recoveryReceivedAt.Add(-time.Second), 2)
	telemetryFlush(t, h)
	telemetryAdvanceTo(t, h, recoveryAt.Add(10*time.Minute+time.Second))

	if err := browser.Advance(ctx, 5*time.Second); err != nil {
		t.Fatalf("advancing page timers: %v", err)
	}
	pageWait(t, ctx, 10*time.Second, "missing telemetry marker removed",
		fmt.Sprintf(`document.querySelectorAll(%s).length === 0`, pageJS(offSelector+" .no-telemetry")))
	pageWaitTextContains(t, ctx, 10*time.Second, "restored session remains", offSelector, "engineer-page-off")
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#anomalies .anomaly").length`); n != 0 {
		t.Errorf("anomalies after recovery = %d, want none", n)
	}
}
