package ledger

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

func (s *service) List(tx *gorm.DB, f Filter) ([]Item, error) {
	return nil, notImplemented("List")
}

func (s *service) Events(tx *gorm.DB, id ItemID) ([]EventRecord, error) {
	return nil, notImplemented("Events")
}

func (s *service) EventsSince(tx *gorm.DB, project external.ProjectID, events []Event, since time.Time) ([]EventRecord, error) {
	return nil, notImplemented("EventsSince")
}

func (s *service) Dependencies(tx *gorm.DB, id ItemID) ([]Dependency, error) {
	return nil, notImplemented("Dependencies")
}

func (s *service) StepMet(tx *gorm.DB, id ItemID, step Step) (bool, error) {
	return false, notImplemented("StepMet")
}

func (s *service) ChildrenEnded(tx *gorm.DB, id ItemID) (bool, error) {
	return false, notImplemented("ChildrenEnded")
}

func (s *service) Blocked(tx *gorm.DB, id ItemID) (*Blocking, error) {
	return nil, notImplemented("Blocked")
}

func (s *service) BlockedSpans(tx *gorm.DB, id ItemID, step Step, since time.Time) ([]Span, error) {
	return nil, notImplemented("BlockedSpans")
}

func (s *service) Owners(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error) {
	return nil, notImplemented("Owners")
}
