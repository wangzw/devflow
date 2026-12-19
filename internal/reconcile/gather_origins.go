package reconcile

import (
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
)

func (s *service) gatherOrigins(tx *gorm.DB, in *judgeInput) error {
	originsFrom, err := s.ledger.OriginsFrom(tx)
	if err != nil {
		return err
	}
	in.OriginsFrom = originsFrom
	units := originCandidateUnits(in.Items, in.Facts, originsFrom)
	if len(units) == 0 {
		return nil
	}
	ids := make([]ledger.ItemID, len(units))
	for i, unit := range units {
		ids[i] = unit.ID
	}
	origins, err := s.ledger.Origins(tx, ids)
	if err != nil {
		return err
	}
	traces, err := s.ledger.Traces(tx, ids)
	if err != nil {
		return err
	}
	in.Origins = origins
	in.Traces = traces
	return nil
}
