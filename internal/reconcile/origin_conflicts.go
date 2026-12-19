package reconcile

import (
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
)

// OriginConflicts returns the raised origin-conflict anomalies of items that
// have not cleared, indexed by item, including dismissed ones. Duplicate and
// zero item IDs are ignored; items without such an anomaly are absent.
func (s *service) OriginConflicts(tx *gorm.DB, items []ledger.ItemID) (map[ledger.ItemID]OriginConflict, error) {
	out := make(map[ledger.ItemID]OriginConflict)
	seen := make(map[ledger.ItemID]struct{}, len(items))
	ids := make([]int64, 0, len(items))
	for _, item := range items {
		if item == 0 {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		ids = append(ids, int64(item))
	}
	if len(ids) == 0 {
		return out, nil
	}

	var rows []anomalyRow
	if err := tx.Where("kind = ? AND raised_at IS NOT NULL AND cleared_at IS NULL AND item_id IN ?", KindOriginConflict, ids).
		Order("id").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		item := row.itemID()
		if item == 0 {
			continue
		}
		conflict := OriginConflict{Anomaly: row.ID}
		if row.DismissedAt != nil {
			conflict.DismissedAt = *row.DismissedAt
			if row.DismissReason != nil {
				conflict.Reason = *row.DismissReason
			}
			if row.DismissedBasis != nil {
				stored, err := decodeBasis(*row.DismissedBasis)
				if err != nil {
					return nil, err
				}
				conflict.DismissedBasis = stored.Basis
			}
		}
		out[item] = conflict
	}
	return out, nil
}
