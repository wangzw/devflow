package reconcile

import (
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/notify"
)

var (
	_ notify.AnomalyStates = (*service)(nil)
	_ notify.AnomalyStates = (Service)(nil)
)

func (s *service) Closed(tx *gorm.DB, ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return []int64{}, nil
	}
	unique := make([]int64, 0, len(ids))
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	var closed []int64
	if err := tx.Model(&anomalyRow{}).
		Where("id IN ? AND (cleared_at IS NOT NULL OR dismissed_at IS NOT NULL)", unique).
		Order("id").
		Pluck("id", &closed).Error; err != nil {
		return nil, err
	}
	if closed == nil {
		closed = []int64{}
	}
	return closed, nil
}
