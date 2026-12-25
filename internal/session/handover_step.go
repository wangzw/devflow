package session

import (
	"slices"
	"time"

	"gorm.io/gorm"
)

// HandoverStep is one module's part of handing a session's work over or
// retiring the session. HandOver runs in the session write transaction tx and
// must not commit it; from is the record being retired as read before the
// retirement, so its RetiredAt is zero while its row in tx is already retired;
// to is the receiving session, by is the caller carrying out the user's answer,
// and at is the time of the retirement. A zero to.ID means retire only: the
// step changes nothing and returns an invalid-state error naming what from
// still holds when it has unfinished work the step would move.
type HandoverStep interface {
	HandOver(tx *gorm.DB, from, to, by Session, at time.Time) (HandoverResult, error)
}

// HandoverResult is what one HandoverStep did; each step fills only its own
// counts.
type HandoverResult struct {
	Owned         int // items whose owner moved to the receiving session.
	Assigned      int // units whose assignee moved to the receiving session.
	Waits         int // open waits moved to or onto the receiving session.
	WaitsEnded    int // open waits the service ended instead of moving.
	Pending       int // open pending items raised by from, left under from; hand-over only.
	Notifications int // unread notifications republished to the receiving session.
	Ended         int // finished items still held by from; retire only.
	Unread        int // unread notifications of from; retire only.
	// AfterCommit, when non-nil, is called once after the transaction commits.
	AfterCommit func()
}

// SetHandoverSteps replaces the steps run by a hand-over or retirement with
// steps, kept in the given order. It is safe for concurrent use.
func (s *service) SetHandoverSteps(steps ...HandoverStep) {
	s.handoverMu.Lock()
	s.handoverSteps = slices.Clone(steps)
	s.handoverMu.Unlock()
}

func (s *service) handoverStepList() []HandoverStep {
	s.handoverMu.RLock()
	defer s.handoverMu.RUnlock()
	return s.handoverSteps
}
