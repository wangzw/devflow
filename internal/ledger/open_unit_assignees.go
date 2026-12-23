package ledger

import (
	"fmt"
	"sort"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

func (s *service) OpenUnitAssignees(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error) {
	out := make([]session.SessionID, 0)
	var units []struct {
		ID ItemID `gorm:"column:id"`
	}
	if err := tx.Table("items").
		Select("id").
		Where("project_id = ? AND kind = ?", project, string(KindUnit)).
		Order("id ASC").
		Find(&units).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading project units: %w", err)
	}
	if len(units) == 0 {
		return out, nil
	}
	ids := make([]ItemID, len(units))
	for i, unit := range units {
		ids[i] = unit.ID
	}
	facts, err := loadStatusFacts(tx, ids)
	if err != nil {
		return nil, err
	}
	seen := make(map[session.SessionID]struct{}, len(ids))
	for _, id := range ids {
		f := facts[id]
		if deriveStatusEnded(f.status) || f.assignee == 0 {
			continue
		}
		if _, ok := seen[f.assignee]; ok {
			continue
		}
		seen[f.assignee] = struct{}{}
		out = append(out, f.assignee)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}
