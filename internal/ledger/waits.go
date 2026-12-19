package ledger

import (
	"fmt"

	"gorm.io/gorm"
)

// Waits returns the waits matching f ordered by ID.
func (s *service) Waits(tx *gorm.DB, f WaitFilter) ([]Wait, error) {
	empty, err := validateTimeRange(f.From, f.To)
	if err != nil {
		return nil, err
	}
	if empty {
		return []Wait{}, nil
	}
	rows, err := loadWaitRows(tx, f, s.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	out := make([]Wait, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.wait())
	}
	return out, nil
}

// InProgress reports whether any unit or work item across all projects is
// currently in progress and has not ended. A work item whose unit has ended
// does not count.
func (s *service) InProgress(tx *gorm.DB) (bool, error) {
	var rows []itemRow
	err := tx.Select("id, kind, parent").
		Where("kind IN ?", []string{string(KindUnit), string(KindWorkItem)}).
		Find(&rows).Error
	if err != nil {
		return false, fmt.Errorf("ledger: loading items for progress check: %w", err)
	}
	if len(rows) == 0 {
		return false, nil
	}
	ids := make([]ItemID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	facts, err := loadStatusFacts(tx, ids)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		f := facts[row.ID]
		if f.status != EventStarted || deriveStatusEnded(f.status) {
			continue
		}
		if row.Kind == KindWorkItem && row.Parent != nil {
			if parent, ok := facts[*row.Parent]; ok && deriveStatusEnded(parent.status) {
				continue
			}
		}
		return true, nil
	}
	return false, nil
}

// findOpenWait returns the open wait matching w's identity and whether one
// exists. Reason and occurrence times do not take part in the match.
func findOpenWait(tx *gorm.DB, w Wait) (Wait, bool, error) {
	row, found, err := loadOpenWait(tx, w)
	if err != nil || !found {
		return Wait{}, false, err
	}
	return row.wait(), true, nil
}

// createWait returns the open wait matching w's identity when one exists, or
// inserts w as an open wait and returns the stored row. The boolean reports
// whether an existing wait was returned. Callers must run it in a write
// transaction so the check and insert are serialized.
func createWait(tx *gorm.DB, w Wait) (Wait, bool, error) {
	existing, found, err := findOpenWait(tx, w)
	if err != nil {
		return Wait{}, false, err
	}
	if found {
		return existing, true, nil
	}
	row := waitRowFromWait(w)
	if err := tx.Create(&row).Error; err != nil {
		return Wait{}, false, fmt.Errorf("ledger: creating wait: %w", err)
	}
	return row.wait(), false, nil
}
