package telemetry

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

func initializeWatermark(t testing.TB, handle *gorm.DB) bool {
	t.Helper()
	var wrote bool
	err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
		var initErr error
		wrote, initErr = initializeCleanupWatermark(tx)
		return initErr
	})
	if err != nil {
		t.Fatalf("initializeCleanupWatermark: %v", err)
	}
	return wrote
}

func requireWatermark(t testing.TB, handle *gorm.DB, want time.Time) {
	t.Helper()
	got, ok, err := loadCleanedUntil(handle)
	if err != nil {
		t.Fatalf("loadCleanedUntil: %v", err)
	}
	if !ok || !got.Equal(want) {
		t.Fatalf("cleaned_until = (%v, %v), want %v", got, ok, want)
	}
}

func requireNoWatermark(t testing.TB, handle *gorm.DB) {
	t.Helper()
	got, ok, err := loadCleanedUntil(handle)
	if err != nil {
		t.Fatalf("loadCleanedUntil: %v", err)
	}
	if ok {
		t.Fatalf("cleaned_until = %v, want unset", got)
	}
}

// TestWatermarkInitializationCandidates checks the initial cleanup watermark
// candidate across both raw tables, empty-table fallbacks, cleanup history and
// no candidates.
func TestWatermarkInitializationCandidates(t *testing.T) {
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 24 * time.Hour

	t.Run("both tables and cleanup state", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		runID := insertRunRow(t, handle, 1, now)
		insertCleanupEvent(t, handle, runID, 1, 1, now.Add(-100*time.Hour))
		insertCleanupEvent(t, handle, runID, 1, 2, now.Add(-10*time.Hour))
		insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "old", now.Add(-40*time.Hour))
		insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "new", now.Add(-5*time.Hour))
		seedCleanupState(t, handle, now.Add(-48*time.Hour), retention)

		if !initializeWatermark(t, handle) {
			t.Fatal("initializeCleanupWatermark reported no write")
		}
		requireWatermark(t, handle, now.Add(-40*time.Hour))
	})

	t.Run("cleanup state candidate is latest", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		runID := insertRunRow(t, handle, 1, now)
		insertCleanupEvent(t, handle, runID, 1, 1, now.Add(-120*time.Hour))
		insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "old", now.Add(-90*time.Hour))
		seedCleanupState(t, handle, now.Add(-10*time.Hour), retention)

		initializeWatermark(t, handle)
		requireWatermark(t, handle, now.Add(-34*time.Hour))
	})

	t.Run("events empty uses newest point", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		runID := insertRunRow(t, handle, 1, now)
		insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "old", now.Add(-80*time.Hour))
		insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "new", now.Add(-10*time.Hour))

		initializeWatermark(t, handle)
		requireWatermark(t, handle, now.Add(-10*time.Hour))
	})

	t.Run("points empty uses newest event", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		runID := insertRunRow(t, handle, 1, now)
		insertCleanupEvent(t, handle, runID, 1, 1, now.Add(-70*time.Hour))
		insertCleanupEvent(t, handle, runID, 1, 2, now.Add(-5*time.Hour))

		initializeWatermark(t, handle)
		requireWatermark(t, handle, now.Add(-5*time.Hour))
	})

	t.Run("both tables empty with cleanup history", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		seedCleanupState(t, handle, now.Add(-5*time.Hour), retention)

		initializeWatermark(t, handle)
		requireWatermark(t, handle, now.Add(-29*time.Hour))
	})

	t.Run("both tables empty without cleanup history", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		if initializeWatermark(t, handle) {
			t.Fatal("initializeCleanupWatermark wrote without candidates")
		}
		requireNoWatermark(t, handle)
	})

	t.Run("ledger-only state has no cleanup candidate", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		if err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
			return saveLedgerSeq(tx, 8)
		}); err != nil {
			t.Fatalf("saveLedgerSeq: %v", err)
		}
		if initializeWatermark(t, handle) {
			t.Fatal("initializeCleanupWatermark wrote from ledger-only state")
		}
		requireNoWatermark(t, handle)
	})

	t.Run("interrupted legacy cleanup uses latest table frontier", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		runID := insertRunRow(t, handle, 1, now)
		cutoff := now.Add(-retention)
		insertCleanupEvent(t, handle, runID, 1, 1, cutoff)
		insertCleanupEvent(t, handle, runID, 1, 2, cutoff.Add(time.Hour))
		insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "lag-old", cutoff.Add(-10*24*time.Hour))
		insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "lag-new", cutoff.Add(-2*24*time.Hour))

		initializeWatermark(t, handle)
		requireWatermark(t, handle, cutoff)
	})
}

// TestWatermarkInitializationPreservesExisting checks that initialization leaves
// an existing watermark and the other state columns unchanged.
func TestWatermarkInitializationPreservesExisting(t *testing.T) {
	handle := openTelemetryTestDB(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	existing := now.Add(-30 * time.Hour)
	if err := handle.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until, ledger_seq) VALUES (?, ?, ?, ?)`,
		now.Add(-48*time.Hour), int64(DefaultRetention/time.Second), existing, 42,
	).Error; err != nil {
		t.Fatalf("seed state: %v", err)
	}
	runID := insertRunRow(t, handle, 1, now)
	insertCleanupEvent(t, handle, runID, 1, 1, now.Add(-time.Hour))

	if initializeWatermark(t, handle) {
		t.Fatal("initializeCleanupWatermark overwrote an existing watermark")
	}
	requireWatermark(t, handle, existing)
	row, found := readStateRow(t, handle)
	if !found || row.LedgerSeq == nil || *row.LedgerSeq != 42 || row.LastRetention != int64(DefaultRetention/time.Second) {
		t.Fatalf("state after initialization = %+v (found %v), want other columns preserved", row, found)
	}
}

// TestWatermarkCleanupWritesBeforeDelete checks that a cleanup round writes the
// watermark before deleting expired raw rows.
func TestWatermarkCleanupWritesBeforeDelete(t *testing.T) {
	handle := openTelemetryTestDB(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 24 * time.Hour
	cutoff := now.Add(-retention)
	old := cutoff.Add(-time.Hour)
	runID := insertRunRow(t, handle, 1, old)
	insertCleanupEvent(t, handle, runID, 1, 1, old)
	insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "h1", old)
	for _, statement := range []string{
		`CREATE TRIGGER test_event_watermark_guard BEFORE DELETE ON telemetry_events
		 WHEN (SELECT cleaned_until FROM telemetry_state LIMIT 1) IS NULL
		 BEGIN SELECT RAISE(ABORT, 'event deleted before watermark'); END`,
		`CREATE TRIGGER test_point_watermark_guard BEFORE DELETE ON telemetry_points
		 WHEN (SELECT cleaned_until FROM telemetry_state LIMIT 1) IS NULL
		 BEGIN SELECT RAISE(ABORT, 'point deleted before watermark'); END`,
	} {
		if err := handle.Exec(statement).Error; err != nil {
			t.Fatalf("create watermark guard trigger: %v", err)
		}
	}

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	results, _ := driveCleanup(t, handle, round, now)
	if len(results) == 0 {
		t.Fatal("cleanup did not run")
	}
	requireWatermark(t, handle, cutoff)
}

// TestWatermarkRoundWritesOncePerRound checks that a multi-batch cleanup round
// writes the watermark only in its first batch.
func TestWatermarkRoundWritesOncePerRound(t *testing.T) {
	handle := openTelemetryTestDB(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 24 * time.Hour
	cutoff := now.Add(-retention)
	if err := handle.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until) VALUES (?, ?, ?)`,
		now.Add(-48*time.Hour), int64(retention/time.Second), cutoff.Add(-24*time.Hour),
	).Error; err != nil {
		t.Fatalf("seed state: %v", err)
	}
	runID := insertRunRow(t, handle, 1, cutoff.Add(-time.Hour))
	for i := 0; i < CleanupBatchSize+205; i++ {
		insertCleanupEvent(t, handle, runID, 1, int64(i+1), cutoff.Add(-time.Hour))
	}
	for _, statement := range []string{
		`CREATE TABLE test_watermark_log (seq INTEGER PRIMARY KEY AUTOINCREMENT, op TEXT)`,
		`CREATE TRIGGER test_watermark_log_insert AFTER INSERT ON telemetry_state
		 WHEN NEW.cleaned_until IS NOT NULL
		 BEGIN INSERT INTO test_watermark_log (op) VALUES ('watermark'); END`,
		`CREATE TRIGGER test_watermark_log_update AFTER UPDATE OF cleaned_until ON telemetry_state
		 BEGIN INSERT INTO test_watermark_log (op) VALUES ('watermark'); END`,
	} {
		if err := handle.Exec(statement).Error; err != nil {
			t.Fatalf("create watermark log trigger: %v", err)
		}
	}

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	results, _ := driveCleanup(t, handle, round, now)
	if len(results) < 3 {
		t.Fatalf("cleanup steps = %d, want multiple batches", len(results))
	}
	var writes int64
	if err := handle.Raw(`SELECT COUNT(*) FROM test_watermark_log`).Scan(&writes).Error; err != nil {
		t.Fatalf("count watermark writes: %v", err)
	}
	if writes != 1 {
		t.Fatalf("watermark writes = %d, want 1 across all batches", writes)
	}
	requireWatermark(t, handle, cutoff)
}

// TestWatermarkEmptyRoundWritesAndMonotonic checks that cleanup writes the
// watermark even with no rows, keeps a later watermark, and moves it only
// forward when retention changes.
func TestWatermarkEmptyRoundWritesAndMonotonic(t *testing.T) {
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 24 * time.Hour

	t.Run("empty table writes watermark", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		round, err := StartCleanupRound(now, retention)
		if err != nil {
			t.Fatalf("StartCleanupRound: %v", err)
		}
		res, err := round.Step(context.Background(), handle, now)
		if err != nil || !res.Done {
			t.Fatalf("empty cleanup step = (%+v, %v), want Done", res, err)
		}
		requireWatermark(t, handle, now.Add(-retention))
	})

	t.Run("existing later watermark is kept", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		later := now.Add(-time.Hour)
		if err := handle.Exec(
			`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until) VALUES (?, ?, ?)`,
			now.Add(-48*time.Hour), int64(retention/time.Second), later,
		).Error; err != nil {
			t.Fatalf("seed state: %v", err)
		}
		round, err := StartCleanupRound(now, retention)
		if err != nil {
			t.Fatalf("StartCleanupRound: %v", err)
		}
		if _, err := round.Step(context.Background(), handle, now); err != nil {
			t.Fatalf("cleanup step: %v", err)
		}
		requireWatermark(t, handle, later)
	})

	t.Run("retention changes move only forward", func(t *testing.T) {
		handle := openTelemetryTestDB(t)
		if err := handle.Exec(
			`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until) VALUES (?, ?, ?)`,
			now.Add(-48*time.Hour), int64(retention/time.Second), now.Add(-24*time.Hour),
		).Error; err != nil {
			t.Fatalf("seed state: %v", err)
		}
		longer, err := StartCleanupRound(now, 48*time.Hour)
		if err != nil {
			t.Fatalf("StartCleanupRound(longer): %v", err)
		}
		if _, stepErr := longer.Step(context.Background(), handle, now); stepErr != nil {
			t.Fatalf("longer retention step: %v", stepErr)
		}
		requireWatermark(t, handle, now.Add(-24*time.Hour))

		shorter, err := StartCleanupRound(now, 12*time.Hour)
		if err != nil {
			t.Fatalf("StartCleanupRound(shorter): %v", err)
		}
		if _, stepErr := shorter.Step(context.Background(), handle, now); stepErr != nil {
			t.Fatalf("shorter retention step: %v", stepErr)
		}
		requireWatermark(t, handle, now.Add(-12*time.Hour))
	})
}

// TestWatermarkFirstBatchFailureRollsBack checks that a failed first cleanup
// batch leaves the watermark unset and expired rows undeleted.
func TestWatermarkFirstBatchFailureRollsBack(t *testing.T) {
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 24 * time.Hour
	cutoff := now.Add(-retention)
	old := cutoff.Add(-time.Hour)

	for _, tc := range []struct {
		name   string
		failAt int
	}{
		{name: "watermark write fails", failAt: 1},
		{name: "delete fails after watermark write", failAt: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle, fault := openTelemetryTestDBWithFault(t)
			runID := insertRunRow(t, handle, 1, old)
			insertCleanupEvent(t, handle, runID, 1, 1, old)
			insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "h1", old)
			round, err := StartCleanupRound(now, retention)
			if err != nil {
				t.Fatalf("StartCleanupRound: %v", err)
			}
			fault.Arm(tc.failAt)
			if _, err := round.Step(context.Background(), handle, now); err == nil {
				t.Fatalf("cleanup step succeeded with fault armed at write %d", tc.failAt)
			}
			if !fault.Fired() {
				t.Fatalf("fault at write %d did not fire", tc.failAt)
			}
			requireNoWatermark(t, handle)
			if got := rowCount(t, handle, "telemetry_events"); got != 1 {
				t.Fatalf("events after failed first batch = %d, want 1", got)
			}
			if got := rowCount(t, handle, "telemetry_points"); got != 1 {
				t.Fatalf("points after failed first batch = %d, want 1", got)
			}

			fault.Arm(0)
			if _, err := round.Step(context.Background(), handle, now); err != nil {
				t.Fatalf("retry cleanup step: %v", err)
			}
			requireWatermark(t, handle, cutoff)
		})
	}
}
