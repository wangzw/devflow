package ledger

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

func handleDeletedBoarded(w *writer, boarded eventRow) error {
	landings, err := landingEventsCausedByBoarded(w.tx, boarded.ID)
	if err != nil {
		return err
	}
	if len(landings) == 0 {
		return nil
	}
	commits, err := loadSegmentCommits(w.tx, boarded.ID)
	if err != nil {
		return err
	}
	for _, landing := range landings {
		pending, checkErr := pendingTraceWithoutFixes(w.tx, landing)
		if checkErr != nil {
			return checkErr
		}
		if !pending {
			continue
		}
		if len(commits) > 0 {
			if _, addErr := addOriginTraceFixes(w.tx, landing, commits); addErr != nil {
				return addErr
			}
			continue
		}
		if markErr := markOriginTraceBoardingDeleted(w.tx, landing, w.at.UTC()); markErr != nil {
			return markErr
		}
	}
	return nil
}

type boardedLandingRow struct {
	ID EventID `gorm:"column:id"`
}

func landingEventsCausedByBoarded(tx *gorm.DB, boarded EventID) ([]EventID, error) {
	var rows []boardedLandingRow
	if err := tx.Table("events AS e").
		Select("e.id AS id").
		Joins("JOIN event_causes AS ec ON ec.event_id = e.id").
		Where(`e.event = ? AND e.deleted_at IS NULL AND e."by" IS NULL`, EventLanded).
		Where("ec.kind = ? AND ec.ref = ?", causeKindEvent, int64(boarded)).
		Order("e.id ASC").
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: finding service landings caused by event %d: %w", boarded, err)
	}
	out := make([]EventID, len(rows))
	for i, row := range rows {
		out[i] = row.ID
	}
	return out, nil
}

func pendingTraceWithoutFixes(tx *gorm.DB, eventID EventID) (bool, error) {
	var traces []originTraceRow
	if err := tx.Where("event_id = ?", eventID).Limit(1).Find(&traces).Error; err != nil {
		return false, fmt.Errorf("ledger: loading origin trace for event %d: %w", eventID, err)
	}
	if len(traces) == 0 || traces[0].State != TracePending {
		return false, nil
	}
	var fixes int64
	if err := tx.Model(&originTraceFixRow{}).Where("event_id = ?", eventID).Count(&fixes).Error; err != nil {
		return false, fmt.Errorf("ledger: counting origin trace fixes for event %d: %w", eventID, err)
	}
	return fixes == 0, nil
}

func markOriginTraceBoardingDeleted(tx *gorm.DB, eventID EventID, at time.Time) error {
	if err := tx.Model(&originTraceRow{}).
		Where("event_id = ? AND state = ?", eventID, TracePending).
		Updates(map[string]any{
			"state":     TraceUnavailable,
			"detail":    traceDetailBoardingDeleted,
			"traced_at": at.UTC(),
		}).Error; err != nil {
		return fmt.Errorf("ledger: marking origin trace for event %d unavailable: %w", eventID, err)
	}
	return nil
}

func readOriginsFrom(tx *gorm.DB) (ItemID, error) {
	var rows []positionRow
	if err := tx.Where("name = ?", originsFromPosition).Limit(1).Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("ledger: loading origins-from position: %w", err)
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return ItemID(rows[0].Seq), nil
}

func rebuildCorrectedLandedTrace(tx *gorm.DB, item itemRow, row eventRow, vals eventCorrectionValues, prep *correctionPrep) error {
	originsFrom, err := readOriginsFrom(tx)
	if err != nil {
		return err
	}
	var commits []string
	switch {
	case vals.base == "":
		if row.Commit != "" {
			commits = []string{row.Commit}
		}
	case prep != nil && prep.segmentKnown:
		commits = prep.segmentCommits
	}
	return rebuildOriginTrace(tx, item, row.ID, originsFrom, commits)
}
