package ledger

import (
	"fmt"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

type segmentBoardedRow struct {
	ItemID ItemID `gorm:"column:item_id"`
	Commit string `gorm:"column:commit"`
}

func (s *service) UnitsOfSegment(tx *gorm.DB, project external.ProjectID, branch, commit string) ([]ItemID, error) {
	out := make([]ItemID, 0)
	if commit == "" {
		return out, nil
	}
	var rows []segmentBoardedRow
	if err := tx.Table("events").
		Select(`events.item_id, events."commit"`).
		Joins("JOIN items ON items.id = events.item_id").
		Where("items.project_id = ?", project).
		Where("events.deleted_at IS NULL").
		Where("events.event = ?", string(EventBoarded)).
		Where("events.branch = ?", branch).
		Order("events.item_id ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading units of segment: %w", err)
	}
	seen := make(map[ItemID]struct{}, len(rows))
	for _, row := range rows {
		if !SameCommit(row.Commit, commit) {
			continue
		}
		if _, ok := seen[row.ItemID]; ok {
			continue
		}
		seen[row.ItemID] = struct{}{}
		out = append(out, row.ItemID)
	}
	return out, nil
}
