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

func telemetryCreateUnitInProject(t *testing.T, s *testkit.FakeSession, project, title string) int64 {
	t.Helper()
	var out dataCreateOutput
	dataDoJSON(t, s, "ledger.create", map[string]any{
		"project": project,
		"items":   []map[string]any{{"kind": "unit", "title": title}},
	}, &out)
	if len(out.Items) != 1 || out.Items[0].ID == 0 {
		t.Fatalf("ledger.create in %s returned items %+v, want one unit with an ID", project, out.Items)
	}
	return out.Items[0].ID
}

func telemetryUnitIDs(t *testing.T, what string, units []dataProjectItem, project string) []int64 {
	t.Helper()
	ids := make([]int64, 0, len(units))
	for _, unit := range units {
		if unit.Project != project {
			t.Errorf("%s unit %d project = %q, want %q", what, unit.Item.ID, unit.Project, project)
		}
		ids = append(ids, unit.Item.ID)
	}
	return ids
}

// TestDataTelemetryStaleBeforeReRegistration checks that telemetry received
// before re-registering a name does not clear the missing-telemetry marker ten
// minutes after the new registration, while telemetry received afterwards does.
func TestDataTelemetryStaleBeforeReRegistration(t *testing.T) {
	h := telemetryHarness(t)
	start := h.Clock().Now()

	stale := h.Session(dataApp, "engineer-stale")
	h.Settle()

	telemetryAdvanceTo(t, h, start.Add(time.Second))
	oldReceivedAt := h.Clock().Now()
	telemetrySend(t, stale, oldReceivedAt.Add(-time.Second), 1)
	telemetryFlush(t, h)

	telemetryAdvanceTo(t, h, start.Add(7*time.Second))
	reRegisteredAt := h.Clock().Now()
	stale.Exit()
	staleAgain := h.Session(dataApp, "engineer-stale")
	h.Settle()

	telemetryAdvanceTo(t, h, reRegisteredAt.Add(10*time.Minute-time.Second))
	before := dataGetDashboard(t, h.URL(), dataApp)
	entry := dataFindSession(t, before.Sessions, "engineer-stale")
	if entry.NoTelemetryReceived {
		t.Error("engineer-stale is marked missing telemetry before ten minutes after re-registering")
	}
	dataRequireTime(t, "engineer-stale re-registered_at", entry.RegisteredAt, reRegisteredAt)
	if entry.LastReceived == nil {
		t.Fatal("engineer-stale last_received before grace = nil, want old received time")
	}
	dataRequireTime(t, "engineer-stale last_received before grace", *entry.LastReceived, oldReceivedAt)

	telemetryAdvanceTo(t, h, reRegisteredAt.Add(10*time.Minute))
	atGrace := dataGetDashboard(t, h.URL(), dataApp)
	entry = dataFindSession(t, atGrace.Sessions, "engineer-stale")
	if !entry.NoTelemetryReceived {
		t.Error("engineer-stale is not marked missing telemetry at ten minutes despite only telemetry sent before re-registering")
	}
	dataRequireTime(t, "engineer-stale registered_at at grace", entry.RegisteredAt, reRegisteredAt)
	if entry.LastReceived == nil {
		t.Fatal("engineer-stale last_received at grace = nil, want old received time")
	}
	dataRequireTime(t, "engineer-stale last_received at grace", *entry.LastReceived, oldReceivedAt)
	if len(atGrace.Anomalies) != 0 {
		t.Errorf("anomalies at grace = %+v, want none", atGrace.Anomalies)
	}

	telemetryAdvanceTo(t, h, reRegisteredAt.Add(10*time.Minute+time.Second))
	freshReceivedAt := h.Clock().Now()
	telemetrySend(t, staleAgain, freshReceivedAt.Add(-time.Second), 2)
	telemetryFlush(t, h)
	after := dataGetDashboard(t, h.URL(), dataApp)
	entry = dataFindSession(t, after.Sessions, "engineer-stale")
	if entry.NoTelemetryReceived {
		t.Error("engineer-stale remains marked missing telemetry after exporting telemetry after re-registering")
	}
	dataRequireTime(t, "engineer-stale registered_at after fresh telemetry", entry.RegisteredAt, reRegisteredAt)
	if entry.LastReceived == nil {
		t.Fatal("engineer-stale last_received after fresh telemetry = nil, want fresh received time")
	}
	dataRequireTime(t, "engineer-stale last_received after fresh telemetry", *entry.LastReceived, freshReceivedAt)
}

// TestDataTelemetryRenameAndCrossProject checks that renaming keeps the
// registration time and marker rules, and that sessions responsible for units
// in more than one project keep the same marker and only the viewed project's
// units in each project view.
func TestDataTelemetryRenameAndCrossProject(t *testing.T) {
	t.Run("rename", func(t *testing.T) {
		h := telemetryHarness(t)
		start := h.Clock().Now()

		on := h.Session(dataApp, "engineer-rename-on")
		off := h.Session(dataApp, "engineer-rename-off")
		h.Settle()

		telemetryAdvanceTo(t, h, start.Add(time.Second))
		firstReceivedAt := h.Clock().Now()
		telemetrySend(t, on, firstReceivedAt.Add(-time.Second), 1)
		telemetryFlush(t, h)

		telemetryAdvanceTo(t, h, start.Add(7*time.Second))
		dataDoJSON(t, on, "session.rename", map[string]any{"to": "engineer-renamed-on"}, nil)
		dataDoJSON(t, off, "session.rename", map[string]any{"to": "engineer-renamed-off"}, nil)
		h.Settle()

		telemetryAdvanceTo(t, h, start.Add(10*time.Minute))
		atGrace := dataGetDashboard(t, h.URL(), dataApp)
		if names := dataSessionNames(atGrace.Sessions); !reflect.DeepEqual(names, []string{"engineer-renamed-off", "engineer-renamed-on"}) {
			t.Fatalf("renamed session names = %v, want only the new names", names)
		}
		onEntry := dataFindSession(t, atGrace.Sessions, "engineer-renamed-on")
		if onEntry.NoTelemetryReceived {
			t.Error("engineer-renamed-on is marked missing telemetry despite telemetry after registration")
		}
		dataRequireTime(t, "engineer-renamed-on registered_at", onEntry.RegisteredAt, start)
		if onEntry.LastReceived == nil {
			t.Fatal("engineer-renamed-on last_received = nil, want received time")
		}
		dataRequireTime(t, "engineer-renamed-on last_received", *onEntry.LastReceived, firstReceivedAt)
		offEntry := dataFindSession(t, atGrace.Sessions, "engineer-renamed-off")
		if !offEntry.NoTelemetryReceived {
			t.Error("engineer-renamed-off is not marked missing telemetry at ten minutes")
		}
		dataRequireTime(t, "engineer-renamed-off registered_at", offEntry.RegisteredAt, start)
		if offEntry.LastReceived != nil {
			t.Errorf("engineer-renamed-off last_received = %s, want null", *offEntry.LastReceived)
		}

		telemetryAdvanceTo(t, h, start.Add(10*time.Minute+time.Second))
		secondReceivedAt := h.Clock().Now()
		telemetrySend(t, off, secondReceivedAt.Add(-time.Second), 2)
		telemetryFlush(t, h)
		after := dataGetDashboard(t, h.URL(), dataApp)
		onEntry = dataFindSession(t, after.Sessions, "engineer-renamed-on")
		if onEntry.NoTelemetryReceived {
			t.Error("engineer-renamed-on became marked after engineer-renamed-off exported telemetry")
		}
		dataRequireTime(t, "engineer-renamed-on registered_at after export", onEntry.RegisteredAt, start)
		if onEntry.LastReceived == nil {
			t.Fatal("engineer-renamed-on last_received after export = nil, want first received time")
		}
		dataRequireTime(t, "engineer-renamed-on last_received after export", *onEntry.LastReceived, firstReceivedAt)
		offEntry = dataFindSession(t, after.Sessions, "engineer-renamed-off")
		if offEntry.NoTelemetryReceived {
			t.Error("engineer-renamed-off remains marked missing telemetry after exporting under its new name")
		}
		dataRequireTime(t, "engineer-renamed-off registered_at after export", offEntry.RegisteredAt, start)
		if offEntry.LastReceived == nil {
			t.Fatal("engineer-renamed-off last_received after export = nil, want second received time")
		}
		dataRequireTime(t, "engineer-renamed-off last_received after export", *offEntry.LastReceived, secondReceivedAt)
	})

	t.Run("cross-project responsible items", func(t *testing.T) {
		h := telemetryHarness(t)
		start := h.Clock().Now()

		crossOff := h.Session(dataApp, "engineer-cross-off")
		crossOn := h.Session(dataApp, "engineer-cross-on")
		h.Settle()

		telemetryAdvanceTo(t, h, start.Add(time.Second))
		appOffUnit := telemetryCreateUnitInProject(t, crossOff, dataApp, "app unit owned by app session")
		appAssignedUnit := telemetryCreateUnitInProject(t, crossOff, dataApp, "app unit assigned to app session")
		dataRecord(t, crossOff, "dispatched", []int64{appAssignedUnit}, map[string]any{"assignee": "engineer-cross-on"})
		offUnit := telemetryCreateUnitInProject(t, crossOff, dataWeb, "web unit owned by app session")
		assignedUnit := telemetryCreateUnitInProject(t, crossOff, dataWeb, "web unit assigned to app session")
		dataRecord(t, crossOff, "dispatched", []int64{assignedUnit}, map[string]any{"assignee": "engineer-cross-on"})
		h.Settle()

		telemetryAdvanceTo(t, h, start.Add(2*time.Second))
		receivedAt := h.Clock().Now()
		telemetrySend(t, crossOn, receivedAt.Add(-time.Second), 1)
		telemetryFlush(t, h)

		telemetryAdvanceTo(t, h, start.Add(10*time.Minute))
		web := dataGetDashboard(t, h.URL(), dataWeb)
		if names := dataSessionNames(web.Sessions); !reflect.DeepEqual(names, []string{"engineer-cross-off", "engineer-cross-on"}) {
			t.Fatalf("web filtered session names = %v, want the two app-registered sessions responsible for web units", names)
		}
		offWeb := dataFindSession(t, web.Sessions, "engineer-cross-off")
		if !offWeb.NoTelemetryReceived {
			t.Error("engineer-cross-off is not marked missing telemetry in the web view")
		}
		dataRequireTime(t, "engineer-cross-off registered_at in web view", offWeb.RegisteredAt, start)
		if offWeb.LastReceived != nil {
			t.Errorf("engineer-cross-off last_received in web view = %s, want null", *offWeb.LastReceived)
		}
		if got := telemetryUnitIDs(t, "engineer-cross-off web owner", offWeb.OwnerUnits, dataWeb); !reflect.DeepEqual(got, []int64{offUnit, assignedUnit}) {
			t.Fatalf("engineer-cross-off web owner units = %v, want [%d %d]", got, offUnit, assignedUnit)
		}
		if len(offWeb.AssigneeUnits) != 0 {
			t.Errorf("engineer-cross-off web assignee units = %+v, want none", offWeb.AssigneeUnits)
		}
		onWeb := dataFindSession(t, web.Sessions, "engineer-cross-on")
		if onWeb.NoTelemetryReceived {
			t.Error("engineer-cross-on is marked missing telemetry despite telemetry after registration")
		}
		dataRequireTime(t, "engineer-cross-on registered_at in web view", onWeb.RegisteredAt, start)
		if onWeb.LastReceived == nil {
			t.Fatal("engineer-cross-on last_received in web view = nil, want received time")
		}
		dataRequireTime(t, "engineer-cross-on last_received in web view", *onWeb.LastReceived, receivedAt)
		if len(onWeb.OwnerUnits) != 0 {
			t.Errorf("engineer-cross-on web owner units = %+v, want none", onWeb.OwnerUnits)
		}
		if got := telemetryUnitIDs(t, "engineer-cross-on web assignee", onWeb.AssigneeUnits, dataWeb); !reflect.DeepEqual(got, []int64{assignedUnit}) {
			t.Fatalf("engineer-cross-on web assignee units = %v, want [%d]", got, assignedUnit)
		}

		app := dataGetDashboard(t, h.URL(), dataApp)
		if names := dataSessionNames(app.Sessions); !reflect.DeepEqual(names, []string{"engineer-cross-off", "engineer-cross-on"}) {
			t.Fatalf("app filtered session names = %v, want the two app-registered sessions", names)
		}
		offApp := dataFindSession(t, app.Sessions, "engineer-cross-off")
		if !offApp.NoTelemetryReceived {
			t.Error("engineer-cross-off is not marked missing telemetry in the app view")
		}
		dataRequireTime(t, "engineer-cross-off registered_at in app view", offApp.RegisteredAt, start)
		if offApp.LastReceived != nil {
			t.Errorf("engineer-cross-off last_received in app view = %s, want null", *offApp.LastReceived)
		}
		if got := telemetryUnitIDs(t, "engineer-cross-off app owner", offApp.OwnerUnits, dataApp); !reflect.DeepEqual(got, []int64{appOffUnit, appAssignedUnit}) {
			t.Fatalf("engineer-cross-off app owner units = %v, want [%d %d]", got, appOffUnit, appAssignedUnit)
		}
		if len(offApp.AssigneeUnits) != 0 {
			t.Errorf("engineer-cross-off app assignee units = %+v, want none", offApp.AssigneeUnits)
		}
		onApp := dataFindSession(t, app.Sessions, "engineer-cross-on")
		if onApp.NoTelemetryReceived {
			t.Error("engineer-cross-on is marked missing telemetry in the app view")
		}
		dataRequireTime(t, "engineer-cross-on registered_at in app view", onApp.RegisteredAt, start)
		if onApp.LastReceived == nil {
			t.Fatal("engineer-cross-on last_received in app view = nil, want received time")
		}
		dataRequireTime(t, "engineer-cross-on last_received in app view", *onApp.LastReceived, receivedAt)
		if len(onApp.OwnerUnits) != 0 {
			t.Errorf("engineer-cross-on app owner units = %+v, want none", onApp.OwnerUnits)
		}
		if got := telemetryUnitIDs(t, "engineer-cross-on app assignee", onApp.AssigneeUnits, dataApp); !reflect.DeepEqual(got, []int64{appAssignedUnit}) {
			t.Fatalf("engineer-cross-on app assignee units = %v, want [%d]", got, appAssignedUnit)
		}
	})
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
	pageSetBrowserTimezone(t, ctx, pageBrowserTimezone)
	pageNavigate(t, ctx, h.URL()+"/?project="+url.QueryEscape(dataApp))
	pageWaitStatus(t, ctx, 10*time.Second, "ok")

	offSelector := `#sessions article.item.session[data-name="engineer-page-off"]`
	onSelector := `#sessions article.item.session[data-name="engineer-page-on"]`
	healthyDetails := `#sessions details[data-key="sessions-healthy"]`
	pageWait(t, ctx, 10*time.Second, "flagged session and healthy grouping", `(() => {
		const flagged = document.querySelector('#sessions .sessions-flagged article.session-card[data-name="engineer-page-off"]');
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const healthy = document.querySelector('#sessions .sessions-healthy-grid article.session-card[data-name="engineer-page-on"]');
		return Boolean(flagged && flagged.checkVisibility() && details && !details.open &&
			healthy && !healthy.checkVisibility() &&
			document.querySelector('#overview [data-overview-key="sessions-flagged"] .overview-count')?.textContent === '1');
	})()`)
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s).getAttribute("data-session-health") || ""`, pageJS(offSelector))); got != "flagged" {
		t.Errorf("engineer-page-off session health = %q, want flagged", got)
	}
	if got := strings.TrimSpace(pageText(t, ctx, healthyDetails+" > summary")); got != "Healthy sessions (1)" {
		t.Errorf("healthy sessions summary = %q, want Healthy sessions (1)", got)
	}
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s).dataset.focusKey || ""`, pageJS(healthyDetails+" > summary"))); got != "sessions-healthy" {
		t.Errorf("healthy sessions summary focus key = %q, want sessions-healthy", got)
	}
	pageWaitTextContains(t, ctx, 10*time.Second, "missing telemetry marker", offSelector, "No telemetry received")
	if got := strings.TrimSpace(pageText(t, ctx, offSelector+" .no-telemetry")); got != "No telemetry received" {
		t.Errorf("no telemetry marker = %q, want %q", got, "No telemetry received")
	}
	if !pageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		const marker = document.querySelector(%s);
		return Boolean(marker && marker.checkVisibility());
	})()`, pageJS(offSelector+" .no-telemetry"))) {
		t.Error("flagged session No telemetry received marker should be visible")
	}
	offText := pageText(t, ctx, offSelector)
	for _, want := range []string{
		"owner of 0", "assignee of 0", "Waiting", "Last recorded", "Never", "Name registered",
	} {
		if !strings.Contains(offText, want) {
			t.Errorf("engineer-page-off session should contain %q: %q", want, offText)
		}
	}
	if n := pageEval[int](t, ctx, fmt.Sprintf(`document.querySelectorAll(%s).length`, pageJS(onSelector+" .no-telemetry"))); n != 0 {
		t.Errorf("engineer-page-on has %d no-telemetry markers, want 0", n)
	}
	if !pageEval[bool](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		if (!details || !summary) return false;
		summary.click();
		return details.open;
	})()`) {
		t.Fatal("healthy sessions details did not expand")
	}
	pageWait(t, ctx, 10*time.Second, "healthy session visible after expansion", `(() => {
		const healthy = document.querySelector('#sessions .sessions-healthy-grid article.session-card[data-name="engineer-page-on"]');
		const flagged = document.querySelector('#sessions article[data-name="engineer-page-off"]');
		return Boolean(healthy && healthy.checkVisibility() && flagged && flagged.checkVisibility() &&
			document.querySelector('#sessions article[data-name="engineer-page-off"] .no-telemetry')?.checkVisibility());
	})()`)
	if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s).getAttribute("data-session-health") || ""`, pageJS(onSelector))); got != "healthy" {
		t.Errorf("engineer-page-on session health = %q, want healthy", got)
	}
	onText := pageText(t, ctx, onSelector)
	onRecorded := pageLocalTime(t, start, pageBrowserTimezone)
	for _, want := range []string{"owner of 1", "assignee of 1", "Last recorded", onRecorded} {
		if !strings.Contains(onText, want) {
			t.Errorf("engineer-page-on session should contain %q: %q", want, onText)
		}
	}
	pageWaitTextContains(t, ctx, 10*time.Second, "telemetry unit", fmt.Sprintf(`#units article.unit-card[data-id="%d"]`, unit), "page telemetry unit")
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#anomalies article.anomaly").length`); n != 0 {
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
	pageWait(t, ctx, 10*time.Second, "recovered healthy sessions grouping", `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		const names = Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card'))
			.map((card) => card.dataset.name || "");
		const off = document.querySelector('#sessions article[data-name="engineer-page-off"]');
		const note = document.querySelector('#sessions .sessions-healthy-note');
		return Boolean(!document.querySelector('#sessions .sessions-flagged') &&
			details && details.open && summary && summary.textContent === 'Healthy sessions (2)' &&
			names.join('|') === 'engineer-page-off|engineer-page-on' &&
			off && off.checkVisibility() && note && note.checkVisibility() &&
			note.textContent === 'No sessions need attention.' &&
			document.querySelector('#overview [data-overview-key="sessions-flagged"] .overview-count')?.textContent === '0');
	})()`)
	if n := pageEval[int](t, ctx, `document.querySelectorAll("#anomalies article.anomaly").length`); n != 0 {
		t.Errorf("anomalies after recovery = %d, want none", n)
	}
}
