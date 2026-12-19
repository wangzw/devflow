package telemetry

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

type watermarkBoundRow struct {
	At time.Time `gorm:"column:at"`
}

func tableAtBounds(tx *gorm.DB, table string) (time.Time, time.Time, bool, error) {
	oldestRows := make([]watermarkBoundRow, 0, 1)
	if err := tx.Table(table).Select("at").Order("at ASC").Limit(1).Find(&oldestRows).Error; err != nil {
		return time.Time{}, time.Time{}, false, fmt.Errorf("telemetry: reading %s oldest row: %w", table, err)
	}
	if len(oldestRows) == 0 {
		return time.Time{}, time.Time{}, false, nil
	}
	newestRows := make([]watermarkBoundRow, 0, 1)
	if err := tx.Table(table).Select("at").Order("at DESC").Limit(1).Find(&newestRows).Error; err != nil {
		return time.Time{}, time.Time{}, false, fmt.Errorf("telemetry: reading %s newest row: %w", table, err)
	}
	return normalizeTime(oldestRows[0].At), normalizeTime(newestRows[0].At), true, nil
}

func initialCleanupWatermark(tx *gorm.DB) (time.Time, bool, error) {
	eventOldest, eventNewest, hasEvents, err := tableAtBounds(tx, "telemetry_events")
	if err != nil {
		return time.Time{}, false, err
	}
	pointOldest, pointNewest, hasPoints, err := tableAtBounds(tx, "telemetry_points")
	if err != nil {
		return time.Time{}, false, err
	}
	var (
		candidate time.Time
		have      bool
	)
	take := func(at time.Time) {
		if !have || at.After(candidate) {
			candidate = at
			have = true
		}
	}
	if hasEvents {
		if hasPoints {
			take(eventOldest)
		} else {
			// An emptied table was cleaned to an unknown point; the other
			// table's newest row keeps the watermark past what it may have lost.
			take(eventNewest)
		}
	}
	if hasPoints {
		if hasEvents {
			take(pointOldest)
		} else {
			take(pointNewest)
		}
	}
	row, found, err := loadState(tx)
	if err != nil {
		return time.Time{}, false, err
	}
	if found && !row.LastCleanupAt.IsZero() && row.LastRetention > 0 {
		take(normalizeTime(row.LastCleanupAt).Add(-time.Duration(row.LastRetention) * time.Second))
	}
	return candidate, have, nil
}

type cleanupWatermarkCandidate struct {
	at    time.Time
	known bool
}

// initializeCleanupWatermark sets cleaned_until once while the column is NULL.
func initializeCleanupWatermark(tx *gorm.DB) (bool, error) {
	_, wrote, err := initializeCleanupWatermarkCandidate(tx, cleanupWatermarkCandidate{})
	return wrote, err
}

// initializeCleanupWatermarkCandidate writes cleaned_until once while the column
// is NULL, reusing an already captured candidate so retries keep the table state
// from before new batches. It returns the candidate used even when the write fails.
func initializeCleanupWatermarkCandidate(tx *gorm.DB, candidate cleanupWatermarkCandidate) (cleanupWatermarkCandidate, bool, error) {
	row, found, err := loadState(tx)
	if err != nil {
		return candidate, false, err
	}
	if found && row.CleanedUntil != nil {
		return candidate, false, nil
	}
	if !candidate.known {
		at, ok, err := initialCleanupWatermark(tx)
		if err != nil || !ok {
			return candidate, false, err
		}
		candidate = cleanupWatermarkCandidate{at: at, known: true}
	}
	if err := writeCleanupWatermark(tx, candidate.at); err != nil {
		return candidate, false, err
	}
	return candidate, true, nil
}

// advanceCleanupWatermark moves cleaned_until forward to cutoff and never back.
func advanceCleanupWatermark(tx *gorm.DB, cutoff time.Time) error {
	cutoff = normalizeTime(cutoff)
	current, ok, err := loadCleanedUntil(tx)
	if err != nil {
		return err
	}
	if ok && !cutoff.After(current) {
		return nil
	}
	return writeCleanupWatermark(tx, cutoff)
}

func writeCleanupWatermark(tx *gorm.DB, at time.Time) error {
	if err := tx.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until) VALUES (?, ?, ?)
		 ON CONFLICT DO UPDATE SET cleaned_until = excluded.cleaned_until`,
		time.Time{}, 0, normalizeTime(at),
	).Error; err != nil {
		return fmt.Errorf("telemetry: saving cleanup watermark: %w", err)
	}
	return nil
}

func effectiveRawSince(base, watermark time.Time, found bool) time.Time {
	if found && watermark.After(base) {
		return watermark
	}
	return base
}

func (s service) rawSinceWithin(tx *gorm.DB) (time.Time, error) {
	base := s.now().Add(-s.retentionPeriod())
	watermark, found, err := loadCleanedUntil(tx)
	if err != nil {
		return time.Time{}, fmt.Errorf("telemetry: reading cleanup watermark: %w", err)
	}
	return effectiveRawSince(base, watermark, found), nil
}
