package telemetry

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestRawSinceRetentionAndWatermark checks RawSince against retention period,
// stored watermark, clock advances and state read failures.
func TestRawSinceRetentionAndWatermark(t *testing.T) {
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 24 * time.Hour

	t.Run("no watermark", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		svc := service{db: handle, clk: testclock.New(now), retention: retention}
		if got := svc.RawSince(); !got.Equal(now.Add(-retention)) || got.Location() != time.UTC {
			t.Fatalf("RawSince = %v, want %v UTC", got, now.Add(-retention))
		}
	})

	t.Run("watermark later than retention", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		seedWatermarkRow(t, handle, now.Add(-12*time.Hour))
		svc := service{db: handle, clk: testclock.New(now), retention: retention}
		if got := svc.RawSince(); !got.Equal(now.Add(-12 * time.Hour)) {
			t.Fatalf("RawSince = %v, want watermark %v", got, now.Add(-12*time.Hour))
		}
	})

	t.Run("shorter retention moves later", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		seedWatermarkRow(t, handle, now.Add(-12*time.Hour))
		svc := service{db: handle, clk: testclock.New(now), retention: 6 * time.Hour}
		if got := svc.RawSince(); !got.Equal(now.Add(-6 * time.Hour)) {
			t.Fatalf("RawSince = %v, want %v", got, now.Add(-6*time.Hour))
		}
	})

	t.Run("longer retention keeps watermark", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		seedWatermarkRow(t, handle, now.Add(-12*time.Hour))
		svc := service{db: handle, clk: testclock.New(now), retention: 48 * time.Hour}
		if got := svc.RawSince(); !got.Equal(now.Add(-12 * time.Hour)) {
			t.Fatalf("RawSince = %v, want watermark %v", got, now.Add(-12*time.Hour))
		}
	})

	t.Run("non-positive retention uses default", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		svc := service{db: handle, clk: testclock.New(now)}
		if got := svc.RawSince(); !got.Equal(now.Add(-DefaultRetention)) {
			t.Fatalf("RawSince = %v, want %v", got, now.Add(-DefaultRetention))
		}
	})

	t.Run("same instance sees cleanup watermark", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		clk := testclock.New(now)
		svc := service{db: handle, clk: clk, retention: 48 * time.Hour}
		if got := svc.RawSince(); !got.Equal(now.Add(-48 * time.Hour)) {
			t.Fatalf("RawSince before cleanup = %v, want %v", got, now.Add(-48*time.Hour))
		}
		for _, tc := range []struct {
			retention time.Duration
			want      time.Time
		}{
			{retention: 24 * time.Hour, want: now.Add(-24 * time.Hour)},
			{retention: 12 * time.Hour, want: now.Add(-12 * time.Hour)},
		} {
			round, err := StartCleanupRound(now, tc.retention)
			if err != nil {
				t.Fatalf("StartCleanupRound(%s): %v", tc.retention, err)
			}
			if res, err := round.Step(context.Background(), handle, now); err != nil || !res.Done {
				t.Fatalf("cleanup step with retention %s = (%+v, %v), want Done", tc.retention, res, err)
			}
			if got := svc.RawSince(); !got.Equal(tc.want) {
				t.Fatalf("RawSince after cleanup with retention %s = %v, want cleanup watermark %v", tc.retention, got, tc.want)
			}
		}
		later := now.Add(time.Hour)
		clk.Advance(time.Hour)
		if got := svc.RawSince(); !got.Equal(now.Add(-12 * time.Hour)) {
			t.Fatalf("RawSince an hour later = %v, want watermark %v", got, now.Add(-12*time.Hour))
		}
		svc.retention = 6 * time.Hour
		if got := svc.RawSince(); !got.Equal(later.Add(-6 * time.Hour)) {
			t.Fatalf("RawSince with shorter retention = %v, want %v", got, later.Add(-6*time.Hour))
		}
	})

	t.Run("ledger-only state has no watermark", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		seedLedgerSeq(t, handle, 5)
		svc := service{db: handle, clk: testclock.New(now), retention: retention}
		if got := svc.RawSince(); !got.Equal(now.Add(-retention)) {
			t.Fatalf("RawSince = %v, want %v", got, now.Add(-retention))
		}
	})

	t.Run("state read failure falls back and logs", func(t *testing.T) {
		handle := dbtest.Open(t)
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		svc := service{db: handle, clk: testclock.New(now), retention: retention, logger: logger}
		if got := svc.RawSince(); !got.Equal(now.Add(-retention)) {
			t.Fatalf("RawSince on read failure = %v, want %v", got, now.Add(-retention))
		}
		if !strings.Contains(logs.String(), "telemetry cleanup watermark read failed") {
			t.Fatalf("RawSince log = %q, want watermark read failure", logs.String())
		}
	})
}

// TestRawSinceTx checks that RawSinceTx reads the cleanup watermark in the
// caller's transaction, applies retention and the configured clock, and
// returns read failures as errors.
func TestRawSinceTx(t *testing.T) {
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 48 * time.Hour

	t.Run("reads uncommitted watermark in caller transaction", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		svc := service{db: handle, clk: testclock.New(now), retention: retention}
		watermark := now.Add(-12 * time.Hour)
		var got time.Time
		var readErr error
		err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
			if err := tx.Exec(
				`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until) VALUES (?, ?, ?)`,
				watermark.Add(-24*time.Hour), int64(24*time.Hour/time.Second), normalizeTime(watermark),
			).Error; err != nil {
				return err
			}
			got, readErr = svc.RawSinceTx(tx)
			return readErr
		})
		if err != nil {
			t.Fatalf("RawSinceTx in caller transaction: %v", err)
		}
		if readErr != nil {
			t.Fatalf("RawSinceTx error = %v, want nil", readErr)
		}
		if !got.Equal(watermark) {
			t.Fatalf("RawSinceTx = %v, want uncommitted caller-transaction watermark %v", got, watermark)
		}
	})

	t.Run("no watermark uses configured clock and retention", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		svc := service{db: handle, clk: testclock.New(now), retention: 6 * time.Hour}
		var got time.Time
		var readErr error
		err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
			got, readErr = svc.RawSinceTx(tx)
			return readErr
		})
		if err != nil || readErr != nil {
			t.Fatalf("RawSinceTx errors = (%v, %v), want nil", err, readErr)
		}
		if !got.Equal(now.Add(-6*time.Hour)) || got.Location() != time.UTC {
			t.Fatalf("RawSinceTx = %v, want %v UTC", got, now.Add(-6*time.Hour))
		}
	})

	t.Run("read failure returns error", func(t *testing.T) {
		handle := dbtest.Open(t)
		svc := service{db: handle, clk: testclock.New(now), retention: retention}
		var readErr error
		err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
			_, readErr = svc.RawSinceTx(tx)
			return nil
		})
		if err != nil {
			t.Fatalf("read transaction: %v", err)
		}
		if readErr == nil || !strings.Contains(readErr.Error(), "cleanup watermark") {
			t.Fatalf("RawSinceTx error = %v, want cleanup watermark read error", readErr)
		}
	})
}

func seedWatermarkRow(t testing.TB, handle *gorm.DB, cleanedUntil time.Time) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until) VALUES (?, ?, ?)`,
		cleanedUntil.Add(-24*time.Hour), int64(24*time.Hour/time.Second), normalizeTime(cleanedUntil),
	).Error; err != nil {
		t.Fatalf("seed watermark row: %v", err)
	}
}

func seedLedgerSeq(t testing.TB, handle *gorm.DB, seq int64) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, ledger_seq) VALUES (?, ?, ?)`,
		time.Time{}, 0, seq,
	).Error; err != nil {
		t.Fatalf("seed ledger state: %v", err)
	}
}

func newRawSinceModuleService(t testing.TB, handle *gorm.DB, now time.Time, retention time.Duration) Service {
	t.Helper()
	reg := core.New()
	reg.Register(core.Module{Name: "test-db", Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}}})
	reg.Register(core.Module{Name: "test-session", Provides: []core.Provision{{Token: (*session.Service)(nil)}}})
	reg.Register(core.Module{Name: "test-ledger", Provides: []core.Provision{{Token: (*ledger.Service)(nil)}}})
	reg.Supply(moduleTestDatabase{handle: handle}, "test-db")
	reg.Supply(moduleTestSession{lookup: newFakeLookup()}, "test-session")
	reg.Supply(newFakeLedger(), "test-ledger")

	instance, err := Module(Options{Clock: testclock.New(now), Retention: retention}).New(context.Background(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	svc, ok := instance.(Service)
	if !ok {
		t.Fatalf("module instance %T does not implement Service", instance)
	}
	return svc
}

// TestRawSinceModuleWiring checks that module wiring passes the configured clock,
// retention and database to RawSince.
func TestRawSinceModuleWiring(t *testing.T) {
	now := normalizeTime(time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC))
	retention := 6 * time.Hour

	t.Run("configured clock and retention", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		svc := newRawSinceModuleService(t, handle, now, retention)
		if got := svc.RawSince(); !got.Equal(now.Add(-retention)) {
			t.Fatalf("module RawSince = %v, want %v from configured clock and retention", got, now.Add(-retention))
		}
	})

	t.Run("stored watermark", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		watermark := now.Add(-2 * time.Hour)
		seedWatermarkRow(t, handle, watermark)
		svc := newRawSinceModuleService(t, handle, now, retention)
		if got := svc.RawSince(); !got.Equal(watermark) {
			t.Fatalf("module RawSince = %v, want stored watermark %v", got, watermark)
		}
	})
}
