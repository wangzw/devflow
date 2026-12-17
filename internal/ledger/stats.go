package ledger

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

func (s *service) Metrics(tx *gorm.DB, f Filter) ([]Metric, error) {
	return nil, notImplemented("Metrics")
}

func (s *service) Usual(tx *gorm.DB, project external.ProjectID, kind Kind, from Event, to []Event) (time.Duration, int, error) {
	return 0, 0, notImplemented("Usual")
}

func (s *service) UsualCI(tx *gorm.DB, project external.ProjectID) (time.Duration, int, error) {
	return 0, 0, notImplemented("UsualCI")
}

func (s *service) RegisteredBranches(tx *gorm.DB, project external.ProjectID) ([]RegisteredBranch, error) {
	return nil, notImplemented("RegisteredBranches")
}

func (s *service) LastRecorded(tx *gorm.DB, id session.SessionID) (time.Time, error) {
	return time.Time{}, notImplemented("LastRecorded")
}
