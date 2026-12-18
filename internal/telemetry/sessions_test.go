package telemetry

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func insertTelemetrySession(t testing.TB, handle *gorm.DB, id session.SessionID, at time.Time) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_sessions (session_id, last_received_at) VALUES (?, ?)`,
		int64(id), normalizeTime(at),
	).Error; err != nil {
		t.Fatalf("insert telemetry session: %v", err)
	}
}

// TestLastReceivedEmptyInput checks that empty input returns an empty map without querying telemetry tables.
func TestLastReceivedEmptyInput(t *testing.T) {
	t.Parallel()
	empty := dbtest.Open(t)
	svc := newService()
	var got map[session.SessionID]time.Time
	err := dbtx.Read(context.Background(), empty, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = svc.LastReceived(tx, nil)
		return queryErr
	})
	if err != nil {
		t.Fatalf("LastReceived with nil input: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("LastReceived with nil input = %v, want empty map", got)
	}
	err = dbtx.Read(context.Background(), empty, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = svc.LastReceived(tx, []session.SessionID{})
		return queryErr
	})
	if err != nil {
		t.Fatalf("LastReceived with empty input: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("LastReceived with empty input = %v, want empty map", got)
	}
}

// TestLastReceivedReadsOnlyTelemetrySessions checks that results come only from telemetry_sessions for multiple sessions and ignore raw telemetry.
func TestLastReceivedReadsOnlyTelemetrySessions(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	first := base.Add(5 * time.Second)
	second := base.Add(10 * time.Minute)
	runTime := base.Add(time.Hour)
	eventTime := base.Add(2 * time.Hour)

	insertTelemetrySession(t, handle, 1, first)
	insertTelemetrySession(t, handle, 2, second)
	runID := insertRunRow(t, handle, 1, runTime)
	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(runID), int64(1), "user_prompt", 1, eventTime, eventTime, `{"prompt_length":1}`,
	).Error; err != nil {
		t.Fatalf("insert event: %v", err)
	}
	insertRunRow(t, handle, 3, runTime)

	svc := newService()
	var got map[session.SessionID]time.Time
	err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = svc.LastReceived(tx, []session.SessionID{1, 2, 3, 1, 0})
		return queryErr
	})
	if err != nil {
		t.Fatalf("LastReceived: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("LastReceived = %v, want sessions 1 and 2 only", got)
	}
	if at, ok := got[1]; !ok || !at.Equal(first) || at.Location() != time.UTC {
		t.Fatalf("LastReceived[1] = %v, want %v UTC", at, first)
	}
	if at, ok := got[2]; !ok || !at.Equal(second) || at.Location() != time.UTC {
		t.Fatalf("LastReceived[2] = %v, want %v UTC", at, second)
	}
	if _, ok := got[3]; ok {
		t.Fatalf("LastReceived included session 3 with raw telemetry but no session row")
	}
}

// TestLastReceivedQueryFailure checks that a query failure returns an error.
func TestLastReceivedQueryFailure(t *testing.T) {
	t.Parallel()
	empty := dbtest.Open(t)
	svc := newService()
	var got map[session.SessionID]time.Time
	err := dbtx.Read(context.Background(), empty, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = svc.LastReceived(tx, []session.SessionID{1})
		return queryErr
	})
	if err == nil {
		t.Fatal("LastReceived on a database without telemetry_sessions succeeded, want error")
	}
	if got != nil {
		t.Fatalf("LastReceived on query failure = %v, want nil", got)
	}
}
