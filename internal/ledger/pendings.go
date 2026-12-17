package ledger

import (
	"time"

	"gorm.io/gorm"
)

func raiseTool() tool   { return tool{} }
func resolveTool() tool { return tool{} }

func (s *service) Pendings(tx *gorm.DB, f Filter) ([]Pending, error) {
	return nil, notImplemented("Pendings")
}

func (s *service) PendingSpans(tx *gorm.DB, id ItemID, since time.Time) ([]Span, error) {
	return nil, notImplemented("PendingSpans")
}
