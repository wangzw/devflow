package ledger

import (
	"fmt"
	"sort"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

// DecisionCorrections returns the corrections of the given project decisions
// keyed by decision ID, ordered by correction time and correction ID. A
// requested decision with no corrections has an empty slice, and IDs absent
// from the map have no corrections. Malformed before content and correction
// session names that cannot be resolved return an error. It joins the caller's
// transaction and never commits.
func (s *service) DecisionCorrections(
	tx *gorm.DB,
	project external.ProjectID,
	ids []DecisionID,
) (map[DecisionID][]DecisionCorrection, error) {
	out := make(map[DecisionID][]DecisionCorrection)
	if len(ids) == 0 {
		return out, nil
	}
	unique := loadUniqueDecisionIDs(ids)
	if err := forEachIDChunk(unique, func(chunk []DecisionID) error {
		values := make([]int64, len(chunk))
		for i, id := range chunk {
			values[i] = int64(id)
		}
		var matched []decisionRow
		if err := tx.Model(&decisionRow{}).Select("id").
			Where("project_id = ? AND id IN ?", project, values).
			Find(&matched).Error; err != nil {
			return fmt.Errorf("ledger: loading decisions: %w", err)
		}
		for _, row := range matched {
			out[row.ID] = []DecisionCorrection{}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var rows []correctionRow
	if err := forEachIDChunk(unique, func(chunk []DecisionID) error {
		values := make([]int64, len(chunk))
		for i, id := range chunk {
			values[i] = int64(id)
		}
		var chunkRows []correctionRow
		if err := tx.Where("project_id = ? AND decision_id IN ?", project, values).
			Order("id ASC").Find(&chunkRows).Error; err != nil {
			return fmt.Errorf("ledger: loading decision corrections: %w", err)
		}
		rows = append(rows, chunkRows...)
		return nil
	}); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return out, nil
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		at, bt := a.At.UTC(), b.At.UTC()
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		return a.ID < b.ID
	})
	sessionSet := make(map[session.SessionID]bool)
	for _, row := range rows {
		if row.DecisionID == nil {
			continue
		}
		if row.By != nil && *row.By != 0 {
			sessionSet[*row.By] = true
		}
	}
	names := make(map[session.SessionID]string)
	if len(sessionSet) > 0 {
		var err error
		names, err = s.showSessionNames(tx, sessionSet)
		if err != nil {
			return nil, err
		}
	}
	for _, row := range rows {
		if row.DecisionID == nil {
			continue
		}
		shown, err := showCorrection(row, names)
		if err != nil {
			return nil, err
		}
		id := *row.DecisionID
		out[id] = append(out[id], DecisionCorrection(shown))
	}
	return out, nil
}

func loadUniqueDecisionIDs(ids []DecisionID) []DecisionID {
	seen := make(map[DecisionID]bool, len(ids))
	out := make([]DecisionID, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
