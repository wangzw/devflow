package reconcile

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const positionNameLimits = "limits"

func readLimitsBaseline(tx *gorm.DB) (ledger.EventID, bool, error) {
	return readPositionBaseline(tx, positionNameLimits)
}

func writeLimitsBaseline(tx *gorm.DB, baseline ledger.EventID) error {
	return writePositionBaseline(tx, positionNameLimits, baseline)
}

func (s *service) limitsBaseline(tx *gorm.DB, project external.ProjectID, events []ledger.EventRecord, r *rules.Rules) (ledger.EventID, error) {
	return s.baselineFor(tx, project, events, positionNameLimits, r != nil && r.Limits != nil)
}

// recordEmptyLimitsBaseline writes the first limits baseline as zero when a
// scheduled round has no registered projects, so later events are still checked.
func (s *service) recordEmptyLimitsBaseline(ctx context.Context, now time.Time, r *rules.Rules) error {
	return s.recordEmptyBaseline(ctx, now, positionNameLimits, r != nil && r.Limits != nil)
}
