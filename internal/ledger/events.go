package ledger

import "strings"

// Label returns the English display name of the event. An unknown event is
// returned unchanged.
func (e Event) Label() string {
	switch e {
	case EventCreated:
		return "Created"
	case EventDispatched:
		return "Dispatched"
	case EventReplanned:
		return "Replanned"
	case EventStarted:
		return "In progress"
	case EventSubmitted:
		return "Submitted"
	case EventReturned:
		return "Returned"
	case EventApproved:
		return "Approved"
	case EventBoarded:
		return "Boarded"
	case EventUnboarded:
		return "Unboarded"
	case EventLanded:
		return "Landed"
	case EventCompleted:
		return "Completed"
	case EventWithdrawn:
		return "Withdrawn"
	case EventReopened:
		return "Reopened"
	default:
		return string(e)
	}
}

// AppliesTo reports whether the event can be recorded on an item of kind k.
// Unknown events and kinds return false.
func (e Event) AppliesTo(k Kind) bool {
	switch k {
	case KindTask, KindUnit, KindWorkItem:
	default:
		return false
	}
	switch e {
	case EventCreated, EventCompleted, EventWithdrawn, EventReopened:
		return true
	case EventDispatched, EventReplanned, EventSubmitted, EventReturned,
		EventApproved, EventBoarded, EventUnboarded, EventLanded:
		return k == KindUnit
	case EventStarted:
		return k == KindUnit || k == KindWorkItem
	default:
		return false
	}
}

// Label returns the English display name of the kind. An unknown kind is
// returned unchanged.
func (k Kind) Label() string {
	switch k {
	case KindTask:
		return "Task"
	case KindUnit:
		return "Unit"
	case KindWorkItem:
		return "Work item"
	default:
		return string(k)
	}
}

// Cause names an event, decision, pending item, or wait that caused an event.
type Cause struct {
	Kind     string // event, decision, pending, or wait.
	ID       int64  // ID of the event, decision, pending item, or wait selected by Kind.
	Text     string // display text matching ledger.show's causes; filled only by EventsBetween.
	Deleted  bool   // whether the causing event has been deleted; filled only by EventsBetween.
	Item     ItemID // item of the causing event when Kind is event, otherwise 0; filled only by EventsBetween.
	Event    Event  // name of the causing event when Kind is event, otherwise empty; filled only by EventsBetween.
	Question string // question of the decision or pending item when Kind is decision or pending, otherwise empty; filled only by EventsBetween.
	WaitKind string // kind of the wait when Kind is wait, otherwise empty; filled only by EventsBetween.
	Reason   string // reason of the wait when Kind is wait, otherwise empty; filled only by EventsBetween.
}

// SameCommit reports whether a and b name the same commit, allowing one to be
// an abbreviation of the other. It returns false when either is empty.
func SameCommit(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
