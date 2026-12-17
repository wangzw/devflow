package ledger

import (
	"fmt"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

type deriveStatusScan struct {
	status      Event
	statusAt    time.Time
	statusIndex int
	changes     []bool
	dispatched  bool
	assignee    session.SessionID
	branch      string
}

func derive(b book, id ItemID) derived {
	d := deriveStatusOwn(b, id)
	d.Deps, d.Blocked = deriveDeps(b, id)
	return d
}

func deriveStatusOwn(b book, id ItemID) derived {
	item, ok := b.Items[id]
	if !ok {
		panic(fmt.Sprintf("ledger: derive: missing item %d", id))
	}
	checkDeriveStatusBook(b, item)
	scan := deriveStatusScanItem(item)
	d := derived{
		Status:        scan.status,
		StatusAt:      scan.statusAt,
		StepStartedAt: scan.statusAt,
		Ended:         deriveStatusEnded(scan.status),
		Dispatched:    scan.dispatched,
		Assignee:      scan.assignee,
		Branch:        scan.branch,
	}
	if d.Ended {
		d.EndedAt = d.StatusAt
	}
	switch item.Kind {
	case KindTask:
		d.Dispatched = false
		d.Assignee = 0
		d.StepStartedAt = d.StatusAt
		d.ChildrenEnded = deriveStatusTaskChildrenEnded(b, id)
	case KindWorkItem:
		unit := b.Items[item.Parent]
		unitScan := deriveStatusScanItem(unit)
		d.Dispatched = unitScan.dispatched
		d.Assignee = unitScan.assignee
		lastReDispatch := -1
		for i, e := range unit.Events {
			if e.Deleted || e.Event != EventDispatched || unitScan.changes[i] {
				continue
			}
			lastReDispatch = i
		}
		if lastReDispatch >= 0 {
			if at := unit.Events[lastReDispatch].At; at.After(d.StepStartedAt) {
				d.StepStartedAt = at
			}
		}
	case KindUnit:
		lastReDispatch := -1
		for i := scan.statusIndex + 1; i < len(item.Events); i++ {
			e := item.Events[i]
			if e.Deleted || e.Event != EventDispatched || scan.changes[i] {
				continue
			}
			lastReDispatch = i
		}
		if lastReDispatch >= 0 {
			if at := item.Events[lastReDispatch].At; at.After(d.StepStartedAt) {
				d.StepStartedAt = at
			}
		}
	}
	return d
}

func checkDeriveStatusBook(b book, item bookItem) {
	if item.Kind == KindWorkItem {
		if _, ok := b.Items[item.Parent]; !ok {
			panic(fmt.Sprintf("ledger: derive: missing unit %d for work item %d", item.Parent, item.ID))
		}
	}
}

func deriveStatusScanItem(item bookItem) deriveStatusScan {
	scan := deriveStatusScan{
		statusIndex: -1,
		changes:     statusEvents(item.Events),
	}
	dispatchedSinceStart := false
	for i, e := range item.Events {
		if e.Deleted {
			continue
		}
		switch e.Event {
		case EventCreated, EventReopened:
			dispatchedSinceStart = false
		case EventDispatched:
			dispatchedSinceStart = true
			scan.assignee = e.Assignee
		}
		if e.Event == EventStarted && e.Branch != "" {
			scan.branch = e.Branch
		}
		if scan.changes[i] {
			scan.status = e.Event
			scan.statusAt = e.At
			scan.statusIndex = i
		}
	}
	scan.dispatched = dispatchedSinceStart
	return scan
}

func deriveStatusEnded(e Event) bool {
	switch e {
	case EventLanded, EventCompleted, EventWithdrawn:
		return true
	default:
		return false
	}
}

func deriveStatusTaskChildrenEnded(b book, taskID ItemID) bool {
	for _, item := range b.Items {
		if item.Kind != KindUnit || item.Parent != taskID {
			continue
		}
		if !deriveStatusEnded(deriveStatusScanItem(item).status) {
			return false
		}
	}
	return true
}

func statusEvents(events []bookEvent) []bool {
	changed := make([]bool, len(events))
	var before derived
	for i, e := range events {
		changed[i] = changesStatus(e, before)
		if e.Deleted {
			continue
		}
		switch e.Event {
		case EventCreated, EventReopened:
			before.Dispatched = false
		case EventDispatched:
			before.Dispatched = true
		}
	}
	return changed
}

func changesStatus(e bookEvent, before derived) bool {
	if e.Deleted {
		return false
	}
	switch e.Event {
	case EventReplanned:
		return false
	case EventDispatched:
		return !before.Dispatched
	default:
		return true
	}
}
