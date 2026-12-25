package ledger

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

type modelRules struct {
	replannedChangesStatus       bool
	repeatDispatchChangesStatus  bool
	dropDepPostUntilReset        bool
	dropLandedMeetsBoarded       bool
	swapDependencyChanges        bool
	anyDependencyMet             bool
	keepEndedDependencyChanges   bool
	keepCreatedDependencyChanges bool
	dropChildUnitRequirement     bool
	dropChildBeforeRequirement   bool
	dropChildEndedRequirement    bool
	dropAllChildChanges          bool
}

func modelDefaultRules() modelRules {
	return modelRules{}
}

type modelEndedResult struct {
	StartMet      bool
	BoardMet      bool
	ChildrenEnded bool
}

func modelDerive(b book, id ItemID) derived {
	return modelDeriveWithRules(b, id, modelDefaultRules())
}

func modelLiveEvents(events []bookEvent) []bookEvent {
	live := make([]bookEvent, 0, len(events))
	for _, e := range events {
		if !e.Deleted {
			live = append(live, e)
		}
	}
	return live
}

func modelDeriveWithRules(b book, id ItemID, rules modelRules) derived {
	item, ok := b.Items[id]
	if !ok {
		panic(fmt.Sprintf("ledger: model derive: missing item %d", id))
	}
	live := modelLiveEvents(item.Events)
	status, statusAt, statusPos := modelLastStatus(live, rules)
	d := derived{
		Status:        status,
		StatusAt:      statusAt,
		StepStartedAt: statusAt,
		Ended:         modelEndedEvent(status),
		Dispatched:    modelDispatched(live),
		Assignee:      modelAssignee(live),
		Branch:        modelBranch(live),
	}
	if d.Ended {
		d.EndedAt = statusAt
	}
	switch item.Kind {
	case KindTask:
		d.Dispatched = false
		d.Assignee = 0
		d.StepStartedAt = statusAt
		d.ChildrenEnded = modelChildrenEnded(b, id, rules)
	case KindWorkItem:
		unit, ok := b.Items[item.Parent]
		if !ok {
			panic(fmt.Sprintf("ledger: model derive: missing unit %d for work item %d", item.Parent, item.ID))
		}
		unitLive := modelLiveEvents(unit.Events)
		d.Dispatched = modelDispatched(unitLive)
		d.Assignee = modelAssignee(unitLive)
		for i := len(unitLive) - 1; i >= 0; i-- {
			e := unitLive[i]
			if e.Event != EventDispatched || modelEventChangesStatus(unitLive, i, rules) {
				continue
			}
			if e.At.After(d.StepStartedAt) {
				d.StepStartedAt = e.At
			}
			break
		}
	case KindUnit:
		for i := len(live) - 1; i > statusPos; i-- {
			e := live[i]
			if e.Event != EventDispatched || modelEventChangesStatus(live, i, rules) {
				continue
			}
			if e.At.After(d.StepStartedAt) {
				d.StepStartedAt = e.At
			}
			break
		}
	}
	d.Deps, d.Blocked = modelDepsWithRules(b, item, status, live, rules)
	return d
}

func modelLastStatus(live []bookEvent, rules modelRules) (Event, time.Time, int) {
	for i := len(live) - 1; i >= 0; i-- {
		if modelEventChangesStatus(live, i, rules) {
			return live[i].Event, live[i].At, i
		}
	}
	return "", time.Time{}, -1
}

func modelStatusChanges(events []bookEvent, rules modelRules) []bool {
	changes := make([]bool, len(events))
	for i := range events {
		changes[i] = modelEventChangesStatus(events, i, rules)
	}
	return changes
}

func modelEventChangesStatus(events []bookEvent, idx int, rules modelRules) bool {
	e := events[idx]
	if e.Deleted {
		return false
	}
	if e.Event == EventReplanned {
		return rules.replannedChangesStatus
	}
	if e.Event != EventDispatched {
		return true
	}
	if rules.repeatDispatchChangesStatus {
		return true
	}
	for j := idx - 1; j >= 0; j-- {
		if events[j].Deleted {
			continue
		}
		if events[j].Event == EventCreated || events[j].Event == EventReopened {
			return true
		}
		if events[j].Event == EventDispatched {
			return false
		}
	}
	return true
}

func modelEndedEvent(e Event) bool {
	switch e {
	case EventLanded, EventCompleted, EventWithdrawn:
		return true
	default:
		return false
	}
}

func modelDispatched(live []bookEvent) bool {
	for i := len(live) - 1; i >= 0; i-- {
		switch live[i].Event {
		case EventDispatched:
			return true
		case EventCreated, EventReopened:
			return false
		}
	}
	return false
}

func modelAssignee(live []bookEvent) session.SessionID {
	for i := len(live) - 1; i >= 0; i-- {
		if live[i].Event == EventDispatched {
			return live[i].Assignee
		}
	}
	return 0
}

func modelBranch(live []bookEvent) string {
	for i := len(live) - 1; i >= 0; i-- {
		if live[i].Event == EventStarted && live[i].Branch != "" {
			return live[i].Branch
		}
	}
	return ""
}

func modelChildrenEnded(b book, taskID ItemID, rules modelRules) bool {
	total, ended := 0, 0
	for _, other := range b.Items {
		if other.Kind != KindUnit || other.Parent != taskID {
			continue
		}
		total++
		if modelItemEnded(other, rules) {
			ended++
		}
	}
	return ended == total
}

func modelItemEnded(item bookItem, rules modelRules) bool {
	live := modelLiveEvents(item.Events)
	status, _, _ := modelLastStatus(live, rules)
	return modelEndedEvent(status)
}

func modelDepsWithRules(b book, item bookItem, status Event, live []bookEvent, rules modelRules) ([]Dependency, *Blocking) {
	var deps []Dependency
	for _, dep := range b.Deps {
		if dep.Waiter != item.ID {
			continue
		}
		on, ok := b.Items[dep.On]
		if !ok {
			panic(fmt.Sprintf("ledger: model derive: item %d depends on missing item %d", item.ID, dep.On))
		}
		if on.Kind == KindWorkItem {
			if _, ok := b.Items[on.Parent]; !ok {
				panic(fmt.Sprintf("ledger: model derive: missing unit %d for work item %d", on.Parent, on.ID))
			}
		}
		met := modelDepMet(b, dep, rules)
		deps = append(deps, Dependency{
			On:       dep.On,
			Until:    dep.Until,
			Blocks:   dep.Blocks,
			Reason:   dep.Reason,
			Met:      met,
			NeverMet: !met && modelDepNeverMet(b, dep, rules),
		})
	}
	sort.SliceStable(deps, func(i, j int) bool {
		return modelDependencyBefore(deps[i], deps[j])
	})
	step, blocked := modelBlockedStep(item.Kind, status)
	if !blocked {
		return deps, nil
	}
	var unmet []Dependency
	anyMet := false
	for _, dep := range deps {
		if dep.Blocks != step {
			continue
		}
		if dep.Met {
			anyMet = true
		} else {
			unmet = append(unmet, dep)
		}
	}
	if len(unmet) == 0 || (rules.anyDependencyMet && anyMet) {
		return deps, nil
	}
	since := modelStepEntry(item.Kind, live, rules)
	if recorded, ok := item.UnmetSince[step]; ok && recorded.After(since) {
		since = recorded
	}
	return deps, &Blocking{Step: step, Dependencies: unmet, Since: since}
}

func modelDepMet(b book, dep bookDep, rules modelRules) bool {
	on, ok := b.Items[dep.On]
	if !ok {
		panic(fmt.Sprintf("ledger: model derive: item %d depends on missing item %d", dep.Waiter, dep.On))
	}
	return modelDepMetInEvents(modelLiveEvents(on.Events), dep.Until, rules)
}

func modelDepMetWithRules(b book, dep bookDep, rules modelRules) bool {
	return modelDepMet(b, dep, rules)
}

func modelDepMetInEvents(live []bookEvent, until Event, rules modelRules) bool {
	seenUntil := false
	met := false
	for _, e := range live {
		if modelDepAwaits(until, e.Event, rules) {
			seenUntil = true
			met = true
			continue
		}
		if rules.dropDepPostUntilReset || !seenUntil {
			continue
		}
		if modelDepResets(until, e.Event) {
			met = false
		}
	}
	if rules.dropDepPostUntilReset {
		return seenUntil
	}
	return seenUntil && met
}

func modelDepAwaits(until, ev Event, rules modelRules) bool {
	if ev == until {
		return true
	}
	return until == EventBoarded && ev == EventLanded && !rules.dropLandedMeetsBoarded
}

func modelDepResets(until, ev Event) bool {
	switch ev {
	case EventReturned, EventStarted, EventWithdrawn, EventReopened:
		return true
	case EventUnboarded:
		return until == EventBoarded
	default:
		return false
	}
}

func modelDepNeverMet(b book, dep bookDep, rules modelRules) bool {
	targets := []bookItem{b.Items[dep.On]}
	on := targets[0]
	if on.Kind == KindWorkItem {
		unit, ok := b.Items[on.Parent]
		if !ok {
			panic(fmt.Sprintf("ledger: model derive: missing unit %d for work item %d", on.Parent, on.ID))
		}
		targets = append(targets, unit)
	}
	for _, target := range targets {
		if modelItemEnded(target, rules) {
			return true
		}
	}
	return false
}

func modelDependencyBefore(a, b Dependency) bool {
	if a.Blocks != b.Blocks {
		return modelStepOrder(a.Blocks) < modelStepOrder(b.Blocks)
	}
	if a.On != b.On {
		return a.On < b.On
	}
	if ra, rb := modelUntilOrder(a.Until), modelUntilOrder(b.Until); ra != rb {
		return ra < rb
	}
	return a.Until < b.Until
}

func modelStepOrder(s Step) int {
	switch s {
	case StepStart:
		return 0
	case StepBoard:
		return 1
	default:
		return 2
	}
}

var modelUntilRanks = map[Event]int{
	EventCreated:    0,
	EventDispatched: 1,
	EventReplanned:  2,
	EventStarted:    3,
	EventSubmitted:  4,
	EventReturned:   5,
	EventApproved:   6,
	EventBoarded:    7,
	EventUnboarded:  8,
	EventLanded:     9,
	EventCompleted:  10,
	EventWithdrawn:  11,
	EventReopened:   12,
}

func modelUntilOrder(e Event) int {
	if rank, ok := modelUntilRanks[e]; ok {
		return rank
	}
	return len(modelUntilRanks)
}

var (
	modelStartStatuses = map[Event]bool{
		EventCreated: true, EventDispatched: true, EventReturned: true, EventReopened: true,
	}
	modelBoardStatuses = map[Event]bool{
		EventApproved: true, EventUnboarded: true,
	}
)

func modelBlockedStep(kind Kind, status Event) (Step, bool) {
	if kind == KindTask {
		return "", false
	}
	if modelStartStatuses[status] {
		return StepStart, true
	}
	if kind == KindUnit && modelBoardStatuses[status] {
		return StepBoard, true
	}
	return "", false
}

func modelStepEntry(kind Kind, live []bookEvent, rules modelRules) time.Time {
	changes := modelStatusChanges(live, rules)
	var entry time.Time
	var previousStep Step
	previousBlocked := false
	for i, e := range live {
		if !changes[i] {
			continue
		}
		step, blocked := modelBlockedStep(kind, e.Event)
		keepEntry := e.Event == EventDispatched && blocked && previousBlocked && previousStep == step
		if !keepEntry {
			entry = e.At
		}
		previousStep, previousBlocked = step, blocked
	}
	return entry
}

func modelStepMet(b book, id ItemID, step Step) bool {
	return modelStepMetWithRules(b, id, step, modelDefaultRules())
}

func modelStepMetWithRules(b book, id ItemID, step Step, rules modelRules) bool {
	if _, ok := b.Items[id]; !ok {
		panic(fmt.Sprintf("ledger: model derive: missing item %d", id))
	}
	total, met := 0, 0
	for _, dep := range b.Deps {
		if dep.Waiter != id || dep.Blocks != step {
			continue
		}
		total++
		if modelDepMet(b, dep, rules) {
			met++
		}
	}
	if total == 0 {
		return true
	}
	if rules.anyDependencyMet {
		return met > 0
	}
	return met == total
}

func modelDiff(before, after book, changed map[ItemID]cause) []Change {
	return modelDiffWithRules(before, after, changed, modelDefaultRules())
}

func modelDiffWithRules(before, after book, changed map[ItemID]cause, rules modelRules) []Change {
	return modelDiffWithRecorded(before, after, changed, rules, nil)
}

func modelDiffWithRecorded(before, after book, changed map[ItemID]cause, rules modelRules, recorded map[ItemID]modelEndedResult) []Change {
	affected := modelAffected(before, after, changed)
	var depChanges, childChanges []Change
	for _, id := range affected {
		afterItem, ok := after.Items[id]
		if !ok {
			continue
		}
		causeEntry, hasCause := changed[id]
		created := hasCause && causeEntry.Event == EventCreated
		beforeItem, hadBefore := before.Items[id]
		if created && !rules.keepCreatedDependencyChanges {
			continue
		}
		if !hadBefore && !created {
			continue
		}
		afterD := modelDeriveWithRules(after, id, rules)
		var beforeD derived
		if hadBefore {
			beforeD = modelDeriveWithRules(before, id, rules)
		}
		reopened := hasCause && causeEntry.Event == EventReopened && !causeEntry.Deleted
		restored := hadBefore && beforeD.Ended && !afterD.Ended && !reopened
		var restoredResults modelEndedResult
		hasRestored := restored && recorded != nil
		if hasRestored {
			restoredResults, hasRestored = recorded[id]
		}
		if !afterD.Ended || rules.keepEndedDependencyChanges {
			for _, step := range []Step{StepStart, StepBoard} {
				beforeMet := true
				if hadBefore {
					beforeMet = modelStepMetWithRules(before, id, step, rules)
				}
				usedRestored := false
				if hasRestored {
					if step == StepStart {
						beforeMet = restoredResults.StartMet
					} else {
						beforeMet = restoredResults.BoardMet
					}
					usedRestored = true
				}
				afterMet := modelStepMetWithRules(after, id, step, rules)
				if beforeMet == afterMet {
					continue
				}
				causeID := id
				if !usedRestored && hadBefore && modelDepSetSame(before, after, id, step) {
					causeID = modelTransitionCause(before, after, id, step, rules)
				}
				kind := ChangeDependencyMet
				if !afterMet {
					kind = ChangeDependencyUnmet
				}
				if rules.swapDependencyChanges {
					if kind == ChangeDependencyMet {
						kind = ChangeDependencyUnmet
					} else {
						kind = ChangeDependencyMet
					}
				}
				c := changed[causeID]
				data, _ := json.Marshal(DependencyData{
					Step:          step,
					CausedByItem:  causeID,
					CausedByEvent: c.Event,
					Deleted:       c.Deleted,
				})
				depChanges = append(depChanges, Change{
					Project: afterItem.Project,
					Item:    id,
					Kind:    kind,
					Data:    data,
				})
			}
		}
		if beforeItem.Kind == KindTask && afterItem.Kind == KindTask && !rules.dropAllChildChanges {
			beforeChildrenEnded := beforeD.ChildrenEnded
			if hasRestored {
				beforeChildrenEnded = restoredResults.ChildrenEnded
			}
			child := !beforeChildrenEnded && afterD.ChildrenEnded
			if rules.dropChildBeforeRequirement {
				child = afterD.ChildrenEnded
			}
			if afterD.Ended && !rules.dropChildEndedRequirement {
				child = false
			}
			if !modelTaskHasUnit(after, id) && !rules.dropChildUnitRequirement {
				child = false
			}
			if child {
				childChanges = append(childChanges, Change{
					Project: afterItem.Project,
					Item:    id,
					Kind:    ChangeChildrenEnded,
				})
			}
		}
	}
	if len(depChanges) == 0 {
		return childChanges
	}
	return append(depChanges, childChanges...)
}

func modelAffected(before, after book, changed map[ItemID]cause) []ItemID {
	set := make(map[ItemID]bool)
	for id := range changed {
		if _, ok := after.Items[id]; !ok {
			continue
		}
		set[id] = true
		if item, ok := before.Items[id]; ok && item.Parent != 0 {
			set[item.Parent] = true
		}
		if item, ok := after.Items[id]; ok && item.Parent != 0 {
			set[item.Parent] = true
		}
	}
	for _, dep := range before.Deps {
		if _, ok := changed[dep.On]; ok {
			set[dep.Waiter] = true
		}
	}
	for _, dep := range after.Deps {
		if _, ok := changed[dep.On]; ok {
			set[dep.Waiter] = true
		}
	}
	ids := make([]ItemID, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

type modelDepRef struct {
	on    ItemID
	until Event
}

func modelDepRefsFor(b book, id ItemID, step Step) []modelDepRef {
	refs := make([]modelDepRef, 0)
	for _, dep := range b.Deps {
		if dep.Waiter == id && dep.Blocks == step {
			refs = append(refs, modelDepRef{on: dep.On, until: dep.Until})
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].on != refs[j].on {
			return refs[i].on < refs[j].on
		}
		return refs[i].until < refs[j].until
	})
	return refs
}

func modelDepSetSame(before, after book, id ItemID, step Step) bool {
	left := modelDepRefsFor(before, id, step)
	right := modelDepRefsFor(after, id, step)
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func modelTransitionCause(before, after book, id ItemID, step Step, rules modelRules) ItemID {
	causeID := id
	found := false
	for _, dep := range before.Deps {
		if dep.Waiter != id || dep.Blocks != step {
			continue
		}
		match, ok := modelFindDep(after, id, step, dep.On, dep.Until)
		if !ok {
			continue
		}
		if modelDepMet(before, dep, rules) == modelDepMet(after, match, rules) {
			continue
		}
		if !found || dep.On < causeID {
			causeID = dep.On
			found = true
		}
	}
	return causeID
}

func modelFindDep(b book, waiter ItemID, step Step, on ItemID, until Event) (bookDep, bool) {
	for _, dep := range b.Deps {
		if dep.Waiter == waiter && dep.Blocks == step && dep.On == on && dep.Until == until {
			return dep, true
		}
	}
	return bookDep{}, false
}

func modelTaskHasUnit(b book, taskID ItemID) bool {
	for _, item := range b.Items {
		if item.Kind == KindUnit && item.Parent == taskID {
			return true
		}
	}
	return false
}
