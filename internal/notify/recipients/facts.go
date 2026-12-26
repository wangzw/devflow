package recipients

import (
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

// Facts is the state looked up while processing one change. The caller reads
// it in the same transaction as the change.
//
// Item is required for event, dependency-met, dependency-unmet, children-ended
// and wait-started changes, and for a pending-resolved change whose
// Pending.Item is non-zero; it may be nil for an issue-comment change or a
// pending-resolved change without an item. Wait is required for a wait-started
// change, Pending is required for a pending-resolved change, Cause is required
// when a dependency change has CausedByEvent, and Event may be nil when the
// event has been deleted.
type Facts struct {
	Item          *ledger.Item        // item the change belongs to; nil when none.
	Event         *ledger.EventRecord // event the change refers to; nil when deleted.
	Latest        bool                // whether Event is the item's latest status-changing event in order.
	Cause         *ledger.Item        // caused_by_item of a dependency change.
	CauseProject  external.Project    // project Cause belongs to; may differ from Project.
	Summary       string              // summary for task-units-ended, from ledger.Summary.
	Pending       *ledger.Pending     // pending item involved in the change; nil when none.
	Wait          *ledger.Wait        // wait record involved in the change; nil when none.
	WaitStartedBy string              // name of the session that started the wait.
	Owners        []session.SessionID // owners of all items in the project, for target branch events.
	OpenAssignees []session.SessionID // assignees of open units in the project, for target branch events.
	Unit          *ledger.Item        // unit a target branch commit belongs to; nil when none.
	Units         []ledger.Item       // units found for a merge segment, in UnitsOfSegment ID order.
	Project       external.Project    // project the change belongs to.
}

// Result is one notification produced from a change.
type Result struct {
	Event      string              // notification event name; never empty.
	Recipients []session.SessionID // sessions to notify; ascending, without duplicates or zero.
	Text       string              // notification body.
}
