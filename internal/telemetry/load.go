package telemetry

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

// loadRunsByID returns the telemetry_runs rows with the given IDs.
func loadRunsByID(tx *gorm.DB, ids []RunID) (map[RunID]runRow, error) {
	raw := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		raw = append(raw, int64(id))
	}
	out := make(map[RunID]runRow, len(raw))
	if len(raw) == 0 {
		return out, nil
	}
	rows := make([]runRow, 0, len(raw))
	if err := tx.Table("telemetry_runs").Where("id IN ?", raw).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading runs: %w", err)
	}
	for _, row := range rows {
		row.FirstReceivedAt = row.FirstReceivedAt.UTC()
		row.LastReceivedAt = row.LastReceivedAt.UTC()
		out[row.ID] = row
	}
	return out, nil
}

// loadState returns the cleanup state row when one exists.
func loadState(tx *gorm.DB) (stateRow, bool, error) {
	rows := make([]stateRow, 0, 1)
	if err := tx.Table("telemetry_state").Limit(1).Find(&rows).Error; err != nil {
		return stateRow{}, false, fmt.Errorf("telemetry: loading cleanup state: %w", err)
	}
	if len(rows) == 0 {
		return stateRow{}, false, nil
	}
	row := rows[0]
	row.LastCleanupAt = row.LastCleanupAt.UTC()
	return row, true, nil
}

// loadCleanedUntil returns the stored cleanup watermark when one exists.
func loadCleanedUntil(tx *gorm.DB) (time.Time, bool, error) {
	row, found, err := loadState(tx)
	if err != nil {
		return time.Time{}, false, err
	}
	if !found || row.CleanedUntil == nil {
		return time.Time{}, false, nil
	}
	return normalizeTime(*row.CleanedUntil), true, nil
}

// loadLedgerSeq returns the saved ledger change sequence, or zero when none is stored.
func loadLedgerSeq(tx *gorm.DB) (int64, error) {
	row, found, err := loadState(tx)
	if err != nil {
		return 0, err
	}
	if !found || row.LedgerSeq == nil {
		return 0, nil
	}
	return *row.LedgerSeq, nil
}

// saveLedgerSeq stores the last processed ledger change sequence without changing other state columns.
func saveLedgerSeq(tx *gorm.DB, seq int64) error {
	if err := tx.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, ledger_seq) VALUES (?, ?, ?)
		 ON CONFLICT DO UPDATE SET ledger_seq = excluded.ledger_seq`,
		time.Time{}, 0, seq,
	).Error; err != nil {
		return fmt.Errorf("telemetry: saving ledger sequence: %w", err)
	}
	return nil
}
