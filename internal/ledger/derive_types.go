package ledger

import (
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type bookEvent struct {
	ID                         EventID
	At                         time.Time
	By                         session.SessionID
	Event                      Event
	Commit, Base, Branch, Note string
	Assignee                   session.SessionID
	Backfilled, Deleted        bool
}

type bookItem struct {
	ID, Parent ItemID
	Project    external.ProjectID
	Kind       Kind
	Owner      session.SessionID
	Events     []bookEvent
	UnmetSince map[Step]time.Time

	EndedStartMet      *bool
	EndedBoardMet      *bool
	EndedChildrenEnded *bool
}

type bookDep struct {
	Waiter, On ItemID
	Until      Event
	Blocks     Step
	Reason     string
}

type book struct {
	Items map[ItemID]bookItem
	Deps  []bookDep
}

type derived struct {
	Status                  Event
	StatusAt, StepStartedAt time.Time
	Ended                   bool
	EndedAt                 time.Time
	Dispatched              bool
	Assignee                session.SessionID
	Branch                  string
	Deps                    []Dependency
	Blocked                 *Blocking
	ChildrenEnded           bool
}

type cause struct {
	Event   Event
	Deleted bool
}
