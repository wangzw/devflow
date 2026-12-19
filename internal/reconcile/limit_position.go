package reconcile

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const positionNameLimits = "limits"

func readLimitsBaseline(tx *gorm.DB) (ledger.EventID, bool, error) {
	var rows []positionRow
	if err := tx.Where("name = ? AND project_id = ?", positionNameLimits, 0).Limit(1).Find(&rows).Error; err != nil {
		return 0, false, err
	}
	if len(rows) == 0 {
		return 0, false, nil
	}
	return ledger.EventID(rows[0].Seq), true, nil
}

func writeLimitsBaseline(tx *gorm.DB, baseline ledger.EventID) error {
	row := positionRow{Name: positionNameLimits, ProjectID: 0, Seq: int64(baseline)}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}, {Name: "project_id"}},
		DoNothing: true,
	}).Create(&row).Error
}

func (s *service) limitsBaseline(tx *gorm.DB, project external.ProjectID, events []ledger.EventRecord, r *rules.Rules) (ledger.EventID, error) {
	if r == nil || r.Limits == nil {
		return 0, nil
	}
	baseline, ok, err := readLimitsBaseline(tx)
	if err != nil {
		return 0, err
	}
	if ok {
		return baseline, nil
	}
	return s.maxRegisteredEventID(tx, project, events)
}

// recordEmptyLimitsBaseline writes the first limits baseline as zero when a
// scheduled round has no registered projects, so later events are still checked.
func (s *service) recordEmptyLimitsBaseline(ctx context.Context, now time.Time, r *rules.Rules) error {
	if r == nil || r.Limits == nil {
		return nil
	}
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	return dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
		rolledBack, err := checkRolledBack(tx, now)
		if err != nil || rolledBack {
			return err
		}
		return writeLimitsBaseline(tx, 0)
	})
}
