package ledger

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/wangzw/devflow/internal/external"
)

func diff(before, after book, changed map[ItemID]cause, affected []ItemID) []Change {
	ids := make([]ItemID, 0, len(affected))
	seen := make(map[ItemID]bool, len(affected))
	for _, id := range affected {
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	var depChanges, childChanges []Change
	for _, id := range ids {
		afterItem, ok := after.Items[id]
		if !ok {
			panic(fmt.Sprintf("ledger: derive: missing item %d", id))
		}
		causeEntry, hasCause := changed[id]
		created := causeEntry.Event == EventCreated
		beforeItem, hadBefore := before.Items[id]
		if !hadBefore && !created {
			panic(fmt.Sprintf("ledger: derive: missing item %d", id))
		}
		afterD := derive(after, id)
		var beforeD derived
		if hadBefore {
			beforeD = derive(before, id)
		}
		if created {
			continue
		}
		reopened := hasCause && causeEntry.Event == EventReopened && !causeEntry.Deleted
		restored := hadBefore && beforeD.Ended && !afterD.Ended && !reopened
		if !afterD.Ended {
			for _, step := range []Step{StepStart, StepBoard} {
				if restored {
					if beforeMet, ok := endedStepMet(beforeItem, step); ok {
						afterMet := stepMet(after, id, step)
						if beforeMet == afterMet {
							continue
						}
						depChanges = append(depChanges, restoredDependencyChange(
							afterItem.Project, id, step, afterMet, changed[id]))
						continue
					}
				}
				if c, ok := diffStep(before, after, changed, id, step, afterItem.Project); ok {
					depChanges = append(depChanges, c)
				}
			}
		}
		beforeChildrenEnded := beforeD.ChildrenEnded
		if restored {
			if ended, ok := endedChildrenEnded(beforeItem); ok {
				beforeChildrenEnded = ended
			}
		}
		if beforeItem.Kind == KindTask && afterItem.Kind == KindTask &&
			!afterD.Ended && !beforeChildrenEnded && afterD.ChildrenEnded &&
			taskUnitCount(after, id) > 0 {
			childChanges = append(childChanges, Change{
				Project: afterItem.Project,
				Item:    id,
				Kind:    ChangeChildrenEnded,
			})
		}
	}
	if len(depChanges) == 0 {
		return childChanges
	}
	return append(depChanges, childChanges...)
}

func endedStepMet(item bookItem, step Step) (bool, bool) {
	switch step {
	case StepStart:
		if item.EndedStartMet != nil {
			return *item.EndedStartMet, true
		}
	case StepBoard:
		if item.EndedBoardMet != nil {
			return *item.EndedBoardMet, true
		}
	}
	return false, false
}

func endedChildrenEnded(item bookItem) (bool, bool) {
	if item.EndedChildrenEnded != nil {
		return *item.EndedChildrenEnded, true
	}
	return false, false
}

func restoredDependencyChange(project external.ProjectID, id ItemID, step Step, met bool, cause cause) Change {
	kind := ChangeDependencyMet
	if !met {
		kind = ChangeDependencyUnmet
	}
	data, err := json.Marshal(DependencyData{
		Step:          step,
		CausedByItem:  id,
		CausedByEvent: cause.Event,
		Deleted:       cause.Deleted,
	})
	if err != nil {
		panic(err)
	}
	return Change{
		Project: project,
		Item:    id,
		Kind:    kind,
		Data:    data,
	}
}

type diffDepKey struct {
	on    ItemID
	until Event
}

func diffStep(before, after book, changed map[ItemID]cause, id ItemID, step Step, project external.ProjectID) (Change, bool) {
	beforeMet := stepMet(before, id, step)
	afterMet := stepMet(after, id, step)
	if beforeMet == afterMet {
		return Change{}, false
	}

	beforeMap := make(map[diffDepKey]bookDep)
	for _, dep := range before.Deps {
		if dep.Waiter == id && dep.Blocks == step {
			beforeMap[diffDepKey{on: dep.On, until: dep.Until}] = dep
		}
	}
	afterMap := make(map[diffDepKey]bookDep)
	for _, dep := range after.Deps {
		if dep.Waiter == id && dep.Blocks == step {
			afterMap[diffDepKey{on: dep.On, until: dep.Until}] = dep
		}
	}

	causeID := id
	setChanged := len(beforeMap) != len(afterMap)
	if !setChanged {
		for key := range beforeMap {
			if _, ok := afterMap[key]; !ok {
				setChanged = true
				break
			}
		}
	}
	if !setChanged {
		var minOn ItemID
		found := false
		for key, beforeDep := range beforeMap {
			afterDep := afterMap[key]
			if depMet(before, beforeDep) == depMet(after, afterDep) {
				continue
			}
			if !found || key.on < minOn {
				minOn = key.on
				found = true
			}
		}
		if found {
			causeID = minOn
		}
	}

	c := changed[causeID]
	data, err := json.Marshal(DependencyData{
		Step:          step,
		CausedByItem:  causeID,
		CausedByEvent: c.Event,
		Deleted:       c.Deleted,
	})
	if err != nil {
		panic(err)
	}
	kind := ChangeDependencyUnmet
	if afterMet {
		kind = ChangeDependencyMet
	}
	return Change{
		Project: project,
		Item:    id,
		Kind:    kind,
		Data:    data,
	}, true
}

func taskUnitCount(b book, taskID ItemID) int {
	n := 0
	for _, item := range b.Items {
		if item.Kind == KindUnit && item.Parent == taskID {
			n++
		}
	}
	return n
}

func blockedSpans(changes []Change, met bool, since time.Time) []Span {
	var spans []Span
	cursor := since
	for _, c := range changes {
		// A met change unblocked the step, so it was blocked before the change.
		var blockedBefore bool
		switch c.Kind {
		case ChangeDependencyMet:
			blockedBefore = true
		case ChangeDependencyUnmet:
			blockedBefore = false
		default:
			continue
		}
		if !c.At.After(cursor) {
			continue
		}
		if blockedBefore {
			spans = append(spans, Span{From: cursor, To: c.At})
		}
		cursor = c.At
	}
	if !met {
		spans = append(spans, Span{From: cursor})
	}
	return spans
}

func duration(prev, this bookEvent) (name string, d time.Duration, ok bool) {
	name = string(prev.Event) + ".." + string(this.Event)
	if prev.Deleted || this.Deleted || prev.Backfilled || this.Backfilled {
		return name, 0, false
	}
	if this.At.Before(prev.At) {
		return name, 0, true
	}
	return name, this.At.Sub(prev.At), true
}

func median(ds []time.Duration) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), ds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	a, b := sorted[n/2-1], sorted[n/2]
	// Half each side separately so large durations cannot overflow in the sum.
	return a/2 + b/2 + (a%2+b%2)/2
}
