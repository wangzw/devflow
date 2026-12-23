package external

import (
	"time"

	"gorm.io/gorm"
)

const (
	ciSinceKey       = "ci.since"
	ciBaselineKey    = "ci.baseline"
	ciWindowKey      = "ci.window"
	ciRecheckKey     = "ci.recheck"
	ciRecheckPending = "pending"
	ciBaselineSpan   = 35 * 24 * time.Hour
)

// writeCIBaseline resets the CI baseline keys on the project's github position
// row while preserving its other columns and position keys.
func writeCIBaseline(tx *gorm.DB, id ProjectID, at time.Time) error {
	row, err := loadPositionRow(tx, id, string(SourceGitHub))
	if err != nil {
		return err
	}
	positions, err := decodePositions(row.positions)
	if err != nil {
		return err
	}
	positions[ciBaselineKey] = timeText(at)
	positions[ciSinceKey] = timeText(at.Add(-ciBaselineSpan))
	positions[ciRecheckKey] = ciRecheckPending
	delete(positions, ciWindowKey)
	encoded, err := encodePositions(positions)
	if err != nil {
		return err
	}
	row.positions = encoded
	return savePositionRow(tx, id, string(SourceGitHub), row)
}
