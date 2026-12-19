package ledger

import (
	"fmt"

	"gorm.io/gorm"
)

func createLandedTrace(w *writer, item itemRow, eventID EventID, event newEvent) error {
	originsFrom, err := w.s.OriginsFrom(w.tx)
	if err != nil {
		return err
	}
	if !traceEligible(item, originsFrom) {
		return nil
	}
	commits, found, err := landedTraceFixCommits(w, eventID, event)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	return insertOriginTrace(w.tx, eventID, item.ID, commits)
}

func landedTraceFixCommits(w *writer, eventID EventID, event newEvent) ([]string, bool, error) {
	if w.by == 0 {
		boarded, ok := eventBoardedCause(event.Causes)
		if !ok {
			return nil, false, nil
		}
		commits, err := loadSegmentCommits(w.tx, boarded)
		return commits, true, err
	}
	if event.Base != "" {
		commits, err := loadSegmentCommits(w.tx, eventID)
		return commits, true, err
	}
	if event.Commit == "" {
		return nil, true, nil
	}
	return []string{event.Commit}, true, nil
}

func eventBoardedCause(causes []Cause) (EventID, bool) {
	for _, cause := range causes {
		if cause.Kind == causeKindEvent && cause.ID > 0 {
			return EventID(cause.ID), true
		}
	}
	return 0, false
}

func backfillLandedTraceFixes(tx *gorm.DB, event segmentBackfillRow, commits []string) (bool, error) {
	switch {
	case event.Event == EventLanded && event.Base != "":
		return addOriginTraceFixes(tx, event.ID, commits)
	case event.Event == EventBoarded:
		landings, err := serviceLandingsCausedBy(tx, event.ID)
		if err != nil {
			return false, err
		}
		wrote := false
		for _, id := range landings {
			added, addErr := addOriginTraceFixes(tx, id, commits)
			if addErr != nil {
				return false, addErr
			}
			if added {
				wrote = true
			}
		}
		return wrote, nil
	default:
		return false, nil
	}
}

type serviceLandingCauseRow struct {
	ID EventID `gorm:"column:id"`
}

func serviceLandingsCausedBy(tx *gorm.DB, boarded EventID) ([]EventID, error) {
	var rows []serviceLandingCauseRow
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
