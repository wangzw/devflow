package telemetry

import (
	"fmt"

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
