package ledger

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

const randomStepsPerRun = 84

var randomSeeds = []int64{1, 2, 3, 4, 5, 6, 7, 8}

var randomRequiredActions = []string{
	"create", "add-dep", "remove-dep", "record",
	"backfill", "delete", "reparent", "out-of-order", "batch",
}

type deriveOps struct {
	derive       func(book, ItemID) derived
	stepMet      func(book, ItemID, Step) bool
	diff         func(before, after book, changed map[ItemID]cause, affected []ItemID) []Change
	statusEvents func([]bookEvent) []bool
}

func realDeriveOps() deriveOps {
	return deriveOps{
		derive:       derive,
		stepMet:      stepMet,
		diff:         diff,
		statusEvents: statusEvents,
	}
}

func modelOps(rules modelRules) deriveOps {
	return deriveOps{
		derive: func(b book, id ItemID) derived {
			return modelDeriveWithRules(b, id, rules)
		},
		stepMet: func(b book, id ItemID, step Step) bool {
			return modelStepMetWithRules(b, id, step, rules)
		},
		diff: func(before, after book, changed map[ItemID]cause, _ []ItemID) []Change {
			return modelDiffWithRules(before, after, changed, rules)
		},
		statusEvents: func(events []bookEvent) []bool {
			return modelStatusChanges(events, rules)
		},
	}
}

type randomChangeKey struct {
	item ItemID
	kind string
	step Step
}

func checkDerivedStep(subject deriveOps, before, after book, changed map[ItemID]cause) ([]Change, error) {
	ids := randomSortedItemIDs(after)
	for _, id := range ids {
		item := after.Items[id]
		gotStatus := subject.statusEvents(item.Events)
		wantStatus := modelStatusChanges(item.Events, modelDefaultRules())
		if !reflect.DeepEqual(gotStatus, wantStatus) {
			return nil, fmt.Errorf("statusEvents item %d: got %v, want %v", id, gotStatus, wantStatus)
		}
		got := subject.derive(after, id)
		want := modelDerive(after, id)
		if !reflect.DeepEqual(got, want) {
			return nil, fmt.Errorf("derive item %d: got %+v, want %+v", id, got, want)
		}
	}
	for _, id := range ids {
		for _, step := range []Step{StepStart, StepBoard} {
			got := subject.stepMet(after, id, step)
			want := modelStepMet(after, id, step)
			if got != want {
				return nil, fmt.Errorf("stepMet item %d step %s: got %v, want %v", id, step, got, want)
			}
		}
	}
	affected := modelAffected(before, after, changed)
	gotChanges := subject.diff(before, after, changed, affected)
	wantChanges := modelDiff(before, after, changed)
	if !reflect.DeepEqual(gotChanges, wantChanges) {
		return gotChanges, fmt.Errorf("diff: got %s, want %s", formatRandomChanges(gotChanges), formatRandomChanges(wantChanges))
	}
	if err := checkChangeInvariants(before, after, changed, gotChanges); err != nil {
		return gotChanges, err
	}
	return gotChanges, nil
}

func checkChangeInvariants(before, after book, changed map[ItemID]cause, changes []Change) error {
	expectedDep, expectedChild := expectedChangeKeys(before, after, changed)
	gotDep, gotChild, err := actualChangeKeys(changes)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(gotDep, expectedDep) {
		return fmt.Errorf("dependency changes: got %s, want %s", formatRandomChangeKeys(gotDep), formatRandomChangeKeys(expectedDep))
	}
	if !reflect.DeepEqual(gotChild, expectedChild) {
		return fmt.Errorf("children-ended changes: got %v, want %v", gotChild, expectedChild)
	}
	return nil
}

func expectedChangeKeys(before, after book, changed map[ItemID]cause) ([]randomChangeKey, []ItemID) {
	var depKeys []randomChangeKey
	var childKeys []ItemID
	for _, id := range modelAffected(before, after, changed) {
		afterItem, ok := after.Items[id]
		if !ok {
			continue
		}
		if c, ok := changed[id]; ok && c.Event == EventCreated {
			continue
		}
		beforeItem, hadBefore := before.Items[id]
		if !hadBefore {
			continue
		}
		afterD := modelDerive(after, id)
		beforeD := modelDerive(before, id)
		if !afterD.Ended {
			for _, step := range []Step{StepStart, StepBoard} {
				beforeMet := modelStepMet(before, id, step)
				afterMet := modelStepMet(after, id, step)
				if beforeMet == afterMet {
					continue
				}
				kind := ChangeDependencyUnmet
				if afterMet {
					kind = ChangeDependencyMet
				}
				depKeys = append(depKeys, randomChangeKey{item: id, kind: kind, step: step})
			}
		}
		if beforeItem.Kind == KindTask && afterItem.Kind == KindTask {
			if !afterD.Ended && modelTaskHasUnit(after, id) && !beforeD.ChildrenEnded && afterD.ChildrenEnded {
				childKeys = append(childKeys, id)
			}
		}
	}
	return depKeys, childKeys
}

func actualChangeKeys(changes []Change) ([]randomChangeKey, []ItemID, error) {
	var depKeys []randomChangeKey
	var childKeys []ItemID
	for _, c := range changes {
		switch c.Kind {
		case ChangeDependencyMet, ChangeDependencyUnmet:
			var data DependencyData
			if err := json.Unmarshal(c.Data, &data); err != nil {
				return nil, nil, fmt.Errorf("change item %d data %q: %w", c.Item, string(c.Data), err)
			}
			depKeys = append(depKeys, randomChangeKey{item: c.Item, kind: c.Kind, step: data.Step})
		case ChangeChildrenEnded:
			childKeys = append(childKeys, c.Item)
		default:
			return nil, nil, fmt.Errorf("unexpected change kind %q on item %d", c.Kind, c.Item)
		}
	}
	return depKeys, childKeys, nil
}

func formatRandomChanges(changes []Change) string {
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		data := string(c.Data)
		if data == "" {
			data = "-"
		}
		parts = append(parts, fmt.Sprintf("{project=%d item=%d kind=%s data=%s}", c.Project, c.Item, c.Kind, data))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func formatRandomChangeKeys(keys []randomChangeKey) string {
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("{item=%d kind=%s step=%s}", k.item, k.kind, k.step))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

const (
	randomOutcomeChildrenEnded = "children-ended"
	randomOutcomeMultiDepFlip  = "multi-dep-flip"
)

func randomUntilOutcomeKey(kind Kind, until Event) string {
	return "until-met:" + string(kind) + ":" + string(until)
}

func randomRequiredOutcomes() []string {
	keys := []string{
		randomOutcomeChildrenEnded,
		ChangeDependencyMet + ":" + string(StepStart),
		ChangeDependencyUnmet + ":" + string(StepStart),
		ChangeDependencyMet + ":" + string(StepBoard),
		ChangeDependencyUnmet + ":" + string(StepBoard),
		randomOutcomeMultiDepFlip,
	}
	for _, spec := range []struct {
		kind   Kind
		untils []Event
	}{
		{KindTask, []Event{EventCompleted}},
		{KindUnit, []Event{EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded, EventCompleted}},
		{KindWorkItem, []Event{EventStarted, EventCompleted}},
	} {
		for _, until := range spec.untils {
			keys = append(keys, randomUntilOutcomeKey(spec.kind, until))
		}
	}
	return keys
}

func randomMatchDep(deps []Dependency, want Dependency) (Dependency, bool) {
	for _, dep := range deps {
		if dep.Blocks == want.Blocks && dep.On == want.On && dep.Until == want.Until {
			return dep, true
		}
	}
	return Dependency{}, false
}

func randomRecordOutcomes(out map[string]int, subject deriveOps, before, after book, changed map[ItemID]cause, changes []Change) {
	for _, c := range changes {
		switch c.Kind {
		case ChangeChildrenEnded:
			out[randomOutcomeChildrenEnded]++
		case ChangeDependencyMet, ChangeDependencyUnmet:
			var data DependencyData
			if err := json.Unmarshal(c.Data, &data); err == nil {
				out[c.Kind+":"+string(data.Step)]++
			}
		}
	}
	affected := modelAffected(before, after, changed)
	beforeDerived := make(map[ItemID]derived, len(affected))
	afterDerived := make(map[ItemID]derived, len(affected))
	for _, id := range affected {
		if _, ok := before.Items[id]; ok {
			beforeDerived[id] = subject.derive(before, id)
		}
		if _, ok := after.Items[id]; ok {
			afterDerived[id] = subject.derive(after, id)
		}
	}
	multiFlip := false
	for _, id := range affected {
		beforeD, okBefore := beforeDerived[id]
		afterD, okAfter := afterDerived[id]
		if !okBefore || !okAfter {
			continue
		}
		for _, step := range []Step{StepStart, StepBoard} {
			if !modelDepSetSame(before, after, id, step) {
				continue
			}
			flipped := make(map[ItemID]bool)
			for _, beforeDep := range beforeD.Deps {
				if beforeDep.Blocks != step {
					continue
				}
				afterDep, ok := randomMatchDep(afterD.Deps, beforeDep)
				if !ok || afterDep.Met == beforeDep.Met {
					continue
				}
				flipped[beforeDep.On] = true
			}
			if len(flipped) < 2 {
				continue
			}
			for _, c := range changes {
				if c.Item != id || (c.Kind != ChangeDependencyMet && c.Kind != ChangeDependencyUnmet) {
					continue
				}
				var data DependencyData
				if json.Unmarshal(c.Data, &data) == nil && data.Step == step {
					multiFlip = true
				}
			}
		}
	}
	if multiFlip {
		out[randomOutcomeMultiDepFlip]++
	}
	for _, id := range affected {
		afterD, ok := afterDerived[id]
		if !ok {
			continue
		}
		for _, dep := range afterD.Deps {
			if !dep.Met {
				continue
			}
			target, ok := after.Items[dep.On]
			if !ok {
				continue
			}
			out[randomUntilOutcomeKey(target.Kind, dep.Until)]++
		}
	}
}

type randomStepKind int

const (
	randomStepCreate randomStepKind = iota
	randomStepAddDep
	randomStepRemoveDep
	randomStepRecord
	randomStepBackfill
	randomStepDelete
	randomStepReparent
	randomStepOutOfOrder
	randomStepBatch
)

var randomActionDeck = []randomStepKind{
	randomStepCreate, randomStepCreate,
	randomStepAddDep, randomStepAddDep,
	randomStepRemoveDep,
	randomStepRecord, randomStepRecord,
	randomStepBackfill,
	randomStepDelete,
	randomStepReparent,
	randomStepOutOfOrder,
	randomStepBatch,
}

func randomStepKindName(k randomStepKind) string {
	switch k {
	case randomStepCreate:
		return "create"
	case randomStepAddDep:
		return "add-dep"
	case randomStepRemoveDep:
		return "remove-dep"
	case randomStepRecord:
		return "record"
	case randomStepBackfill:
		return "backfill"
	case randomStepDelete:
		return "delete"
	case randomStepReparent:
		return "reparent"
	case randomStepOutOfOrder:
		return "out-of-order"
	case randomStepBatch:
		return "batch"
	default:
		return "unknown"
	}
}

type randomGen struct {
	rng        *rand.Rand
	nextItem   ItemID
	nextEvent  EventID
	base       time.Time
	decks      map[Kind][]Event
	actionDeck []randomStepKind
}

func newRandomGen(seed int64) *randomGen {
	return &randomGen{
		rng:       rand.New(rand.NewSource(seed)),
		nextItem:  1,
		nextEvent: 1,
		base:      time.Date(2027, 3, 4, 5, 6, 0, 0, time.UTC),
		decks:     make(map[Kind][]Event),
	}
}

func (g *randomGen) nextActionKind() randomStepKind {
	if len(g.actionDeck) == 0 {
		g.actionDeck = append([]randomStepKind(nil), randomActionDeck...)
		g.rng.Shuffle(len(g.actionDeck), func(i, j int) {
			g.actionDeck[i], g.actionDeck[j] = g.actionDeck[j], g.actionDeck[i]
		})
	}
	kind := g.actionDeck[0]
	g.actionDeck = g.actionDeck[1:]
	return kind
}

func (g *randomGen) randomAt() time.Time {
	return g.base.Add(time.Duration(g.rng.Intn(1001)-500) * time.Minute)
}

func (g *randomGen) newEvent(ev Event, backfilled bool) bookEvent {
	e := bookEvent{
		ID:         g.nextEvent,
		At:         g.randomAt(),
		By:         session.SessionID(1 + g.rng.Intn(3)),
		Event:      ev,
		Backfilled: backfilled,
	}
	g.nextEvent++
	switch ev {
	case EventDispatched:
		e.Assignee = session.SessionID(1 + g.rng.Intn(3))
	case EventStarted:
		if g.rng.Intn(4) != 0 {
			e.Branch = fmt.Sprintf("branch-%d", g.rng.Intn(4))
		}
	case EventSubmitted, EventReturned, EventApproved, EventBoarded, EventUnboarded, EventLanded:
		if g.rng.Intn(2) == 0 {
			e.Commit = fmt.Sprintf("%07x", g.rng.Intn(1<<24))
		}
		if g.rng.Intn(3) == 0 {
			e.Note = "note"
		}
	default:
		if g.rng.Intn(3) == 0 {
			e.Note = "note"
		}
	}
	return e
}

func randomApplicableEvents(kind Kind) []Event {
	switch kind {
	case KindTask:
		return []Event{EventCompleted, EventWithdrawn, EventReopened}
	case KindUnit:
		return []Event{
			EventDispatched, EventReplanned, EventStarted, EventSubmitted,
			EventReturned, EventApproved, EventBoarded, EventUnboarded,
			EventLanded, EventCompleted, EventWithdrawn, EventReopened,
			EventDispatched, EventDispatched,
		}
	case KindWorkItem:
		return []Event{EventStarted, EventCompleted, EventWithdrawn, EventReopened}
	default:
		return nil
	}
}

func (g *randomGen) popEvent(kind Kind) Event {
	deck := g.decks[kind]
	if len(deck) == 0 {
		deck = append([]Event(nil), randomApplicableEvents(kind)...)
		g.rng.Shuffle(len(deck), func(i, j int) {
			deck[i], deck[j] = deck[j], deck[i]
		})
	}
	ev := deck[len(deck)-1]
	g.decks[kind] = deck[:len(deck)-1]
	return ev
}

func (g *randomGen) pickItemForEvent(b book) ItemID {
	ids := randomSortedItemIDs(b)
	var units, workItems, tasks []ItemID
	for _, id := range ids {
		switch b.Items[id].Kind {
		case KindUnit:
			units = append(units, id)
		case KindWorkItem:
			workItems = append(workItems, id)
		case KindTask:
			tasks = append(tasks, id)
		}
	}
	switch r := g.rng.Intn(10); {
	case r < 6 && len(units) > 0:
		return units[g.rng.Intn(len(units))]
	case r < 8 && len(workItems) > 0:
		return workItems[g.rng.Intn(len(workItems))]
	case r < 9 && len(tasks) > 0:
		return tasks[g.rng.Intn(len(tasks))]
	default:
		return ids[g.rng.Intn(len(ids))]
	}
}

func randomSortedItemIDs(b book) []ItemID {
	ids := make([]ItemID, 0, len(b.Items))
	for id := range b.Items {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func randomIDsOfKind(b book, kind Kind) []ItemID {
	var ids []ItemID
	for _, id := range randomSortedItemIDs(b) {
		if b.Items[id].Kind == kind {
			ids = append(ids, id)
		}
	}
	return ids
}

func randomCloneBook(b book) book {
	out := book{
		Items: make(map[ItemID]bookItem, len(b.Items)),
		Deps:  append([]bookDep(nil), b.Deps...),
	}
	for id, item := range b.Items {
		clone := item
		clone.Events = append([]bookEvent(nil), item.Events...)
		if item.UnmetSince != nil {
			clone.UnmetSince = make(map[Step]time.Time, len(item.UnmetSince))
			for step, at := range item.UnmetSince {
				clone.UnmetSince[step] = at
			}
		}
		out.Items[id] = clone
	}
	return out
}

func (g *randomGen) applyStep(before book, stepIndex int) (book, map[ItemID]cause, string, randomStepKind) {
	after := randomCloneBook(before)
	requested := g.nextActionKind()
	var changed map[ItemID]cause
	var desc string
	var ok bool
	switch requested {
	case randomStepCreate:
		after, changed, desc, ok = g.applyCreate(before, after)
	case randomStepAddDep:
		after, changed, desc, ok = g.applyAddDep(before, after)
	case randomStepRemoveDep:
		after, changed, desc, ok = g.applyRemoveDep(before, after)
	case randomStepRecord:
		after, changed, desc, ok = g.applyRecord(before, after)
	case randomStepBackfill:
		after, changed, desc, ok = g.applyBackfill(before, after)
	case randomStepDelete:
		after, changed, desc, ok = g.applyDelete(before, after)
	case randomStepReparent:
		after, changed, desc, ok = g.applyReparent(before, after)
	case randomStepOutOfOrder:
		after, changed, desc, ok = g.applyOutOfOrder(before, after)
	case randomStepBatch:
		after, changed, desc, ok = g.applyBatch(before, after)
	}
	if !ok {
		after = randomCloneBook(before)
		after, changed, desc, ok = g.applyCreate(before, after)
		requested = randomStepCreate
	}
	if !ok {
		panic(fmt.Sprintf("no random action applied at step %d", stepIndex))
	}
	return after, changed, desc, requested
}

func (g *randomGen) applyCreate(before, after book) (book, map[ItemID]cause, string, bool) {
	existing := randomSortedItemIDs(after)
	var kind Kind
	if len(existing) == 0 {
		kind = KindTask
	} else {
		units := randomIDsOfKind(after, KindUnit)
		tasks := randomIDsOfKind(after, KindTask)
		if len(units) == 0 {
			if len(tasks) > 0 && g.rng.Intn(5) == 0 {
				kind = KindTask
			} else {
				kind = KindUnit
			}
		} else {
			switch r := g.rng.Intn(10); {
			case r < 3:
				kind = KindTask
			case r < 7:
				kind = KindUnit
			default:
				kind = KindWorkItem
			}
		}
	}
	var parent ItemID
	switch kind {
	case KindUnit:
		tasks := randomIDsOfKind(after, KindTask)
		if len(tasks) > 0 && g.rng.Intn(5) != 0 {
			parent = tasks[g.rng.Intn(len(tasks))]
		}
	case KindWorkItem:
		units := randomIDsOfKind(after, KindUnit)
		if len(units) == 0 {
			kind = KindUnit
			tasks := randomIDsOfKind(after, KindTask)
			if len(tasks) > 0 && g.rng.Intn(5) != 0 {
				parent = tasks[g.rng.Intn(len(tasks))]
			}
		} else {
			parent = units[g.rng.Intn(len(units))]
		}
	}
	id := g.nextItem
	g.nextItem++
	item := bookItem{
		ID:      id,
		Parent:  parent,
		Project: external.ProjectID(1 + g.rng.Intn(2)),
		Kind:    kind,
		Owner:   session.SessionID(1 + g.rng.Intn(3)),
	}
	item.Events = []bookEvent{g.newEvent(EventCreated, false)}
	after.Items[id] = item
	added := 0
	if kind != KindTask && len(before.Items) > 0 && g.rng.Intn(10) < 8 {
		want := 1 + g.rng.Intn(2)
		for i := 0; i < want; i++ {
			dep, ok := g.randomNewDep(after, id, before)
			if !ok {
				break
			}
			after.Deps = append(after.Deps, dep)
			added++
		}
	}
	changed := map[ItemID]cause{id: {Event: EventCreated}}
	desc := fmt.Sprintf("create kind=%s id=%d parent=%d deps=%d", kind, id, parent, added)
	return after, changed, desc, true
}

func (g *randomGen) randomValidUntil(kind Kind) Event {
	var choices []Event
	switch kind {
	case KindTask:
		choices = []Event{EventCompleted}
	case KindUnit:
		choices = []Event{
			EventStarted, EventSubmitted, EventApproved,
			EventBoarded, EventLanded, EventCompleted,
		}
	case KindWorkItem:
		choices = []Event{EventStarted, EventCompleted}
	}
	return choices[g.rng.Intn(len(choices))]
}

func randomHasDep(deps []bookDep, waiter, on ItemID, until Event, blocks Step) bool {
	for _, dep := range deps {
		if dep.Waiter == waiter && dep.On == on && dep.Until == until && dep.Blocks == blocks {
			return true
		}
	}
	return false
}

func (g *randomGen) randomNewDep(after book, waiter ItemID, targetBook book) (bookDep, bool) {
	targets := randomSortedItemIDs(targetBook)
	if len(targets) == 0 {
		return bookDep{}, false
	}
	waiterKind := after.Items[waiter].Kind
	for tries := 0; tries < 30; tries++ {
		on := targets[g.rng.Intn(len(targets))]
		if on == waiter {
			continue
		}
		until := g.randomValidUntil(after.Items[on].Kind)
		blocks := StepStart
		if waiterKind == KindUnit && g.rng.Intn(2) == 0 {
			blocks = StepBoard
		}
		if randomHasDep(after.Deps, waiter, on, until, blocks) {
			continue
		}
		return bookDep{Waiter: waiter, On: on, Until: until, Blocks: blocks, Reason: "dep"}, true
	}
	return bookDep{}, false
}

func (g *randomGen) applyAddDep(before, after book) (book, map[ItemID]cause, string, bool) {
	var waiters, endedWaiters []ItemID
	for _, id := range randomSortedItemIDs(after) {
		kind := after.Items[id].Kind
		if kind != KindUnit && kind != KindWorkItem {
			continue
		}
		waiters = append(waiters, id)
		if modelDerive(after, id).Ended {
			endedWaiters = append(endedWaiters, id)
		}
	}
	targets := randomSortedItemIDs(after)
	if len(waiters) == 0 || len(targets) < 1 {
		return after, nil, "", false
	}
	var waiter ItemID
	blocks := StepStart
	steerUnmet := false
	var steerFrom bookDep
	if len(endedWaiters) > 0 && g.rng.Intn(3) == 0 {
		waiter = endedWaiters[g.rng.Intn(len(endedWaiters))]
		if after.Items[waiter].Kind == KindUnit && g.rng.Intn(2) == 0 {
			blocks = StepBoard
		}
	} else {
		var unmet []bookDep
		for _, dep := range after.Deps {
			if dep.Waiter == 0 {
				continue
			}
			if _, ok := after.Items[dep.Waiter]; !ok {
				continue
			}
			if modelDerive(after, dep.Waiter).Ended {
				continue
			}
			if modelDepMetWithRules(after, dep, modelDefaultRules()) {
				continue
			}
			unmet = append(unmet, dep)
		}
		switch {
		case len(unmet) > 0 && g.rng.Intn(2) == 0:
			steerFrom = unmet[g.rng.Intn(len(unmet))]
			waiter = steerFrom.Waiter
			blocks = steerFrom.Blocks
			steerUnmet = true
		case len(after.Deps) > 0 && g.rng.Intn(10) < 7:
			existing := after.Deps[g.rng.Intn(len(after.Deps))]
			waiter = existing.Waiter
			blocks = existing.Blocks
		default:
			waiter = waiters[g.rng.Intn(len(waiters))]
			if after.Items[waiter].Kind == KindUnit && g.rng.Intn(2) == 0 {
				blocks = StepBoard
			}
		}
	}
	if _, ok := after.Items[waiter]; !ok {
		return after, nil, "", false
	}
	var fallback *bookDep
	for tries := 0; tries < 60; tries++ {
		on := targets[g.rng.Intn(len(targets))]
		if on == waiter {
			continue
		}
		if steerUnmet && on == steerFrom.On {
			continue
		}
		until := g.randomValidUntil(after.Items[on].Kind)
		if randomHasDep(after.Deps, waiter, on, until, blocks) {
			continue
		}
		dep := bookDep{Waiter: waiter, On: on, Until: until, Blocks: blocks, Reason: "dep"}
		if modelDerive(after, waiter).Ended && modelDepMetWithRules(after, dep, modelDefaultRules()) {
			continue
		}
		if steerUnmet && modelDepMetWithRules(after, dep, modelDefaultRules()) {
			if fallback == nil {
				d := dep
				fallback = &d
			}
			continue
		}
		after.Deps = append(after.Deps, dep)
		changed := map[ItemID]cause{waiter: {}}
		desc := fmt.Sprintf("add-dep waiter=%d on=%d until=%s blocks=%s", waiter, on, until, blocks)
		return after, changed, desc, true
	}
	if steerUnmet && fallback != nil {
		dep := *fallback
		after.Deps = append(after.Deps, dep)
		changed := map[ItemID]cause{waiter: {}}
		desc := fmt.Sprintf("add-dep waiter=%d on=%d until=%s blocks=%s", waiter, dep.On, dep.Until, blocks)
		return after, changed, desc, true
	}
	return after, nil, "", false
}

func (g *randomGen) applyRemoveDep(before, after book) (book, map[ItemID]cause, string, bool) {
	if len(after.Deps) == 0 {
		return after, nil, "", false
	}
	idx := g.rng.Intn(len(after.Deps))
	dep := after.Deps[idx]
	after.Deps = append(after.Deps[:idx], after.Deps[idx+1:]...)
	changed := map[ItemID]cause{dep.Waiter: {}}
	desc := fmt.Sprintf("remove-dep waiter=%d on=%d until=%s blocks=%s", dep.Waiter, dep.On, dep.Until, dep.Blocks)
	return after, changed, desc, true
}

func (g *randomGen) applyRecord(before, after book) (book, map[ItemID]cause, string, bool) {
	if len(after.Items) == 0 {
		return after, nil, "", false
	}
	id := g.pickItemForEvent(after)
	item := after.Items[id]
	derivedNow := modelDerive(after, id)
	var ev Event
	switch {
	case item.Kind == KindUnit && derivedNow.Dispatched && g.rng.Intn(2) == 0:
		ev = EventDispatched
	case item.Kind == KindUnit && derivedNow.Status == EventCreated && g.rng.Intn(3) == 0:
		ev = EventDispatched
	default:
		ev = g.popEvent(item.Kind)
	}
	item.Events = append(item.Events, g.newEvent(ev, false))
	after.Items[id] = item
	changed := map[ItemID]cause{id: {Event: ev}}
	desc := fmt.Sprintf("record item=%d event=%s pos=%d", id, ev, len(item.Events)-1)
	return after, changed, desc, true
}

func (g *randomGen) applyOutOfOrder(before, after book) (book, map[ItemID]cause, string, bool) {
	if len(after.Items) == 0 {
		return after, nil, "", false
	}
	id := g.pickItemForEvent(after)
	item := after.Items[id]
	status := modelDerive(after, id).Status
	choices := randomIllegalEvents(item.Kind, status)
	if len(choices) == 0 {
		return after, nil, "", false
	}
	ev := choices[g.rng.Intn(len(choices))]
	item.Events = append(item.Events, g.newEvent(ev, false))
	after.Items[id] = item
	changed := map[ItemID]cause{id: {Event: ev}}
	desc := fmt.Sprintf("out-of-order item=%d status=%s event=%s", id, status, ev)
	return after, changed, desc, true
}

func randomIllegalEvents(kind Kind, status Event) []Event {
	legal := randomLegalSuccessors(kind, status)
	seen := make(map[Event]bool)
	var choices []Event
	for _, ev := range randomApplicableEvents(kind) {
		if ev == EventCreated || legal[ev] || seen[ev] {
			continue
		}
		seen[ev] = true
		choices = append(choices, ev)
	}
	return choices
}

func randomLegalSuccessors(kind Kind, status Event) map[Event]bool {
	legal := make(map[Event]bool)
	add := func(events ...Event) {
		for _, ev := range events {
			legal[ev] = true
		}
	}
	switch kind {
	case KindTask:
		switch status {
		case EventCreated, EventReopened:
			add(EventCompleted, EventWithdrawn)
		case EventCompleted, EventWithdrawn:
			add(EventReopened)
		default:
			add(EventCompleted, EventWithdrawn)
		}
	case KindWorkItem:
		switch status {
		case EventCreated, EventReopened:
			add(EventStarted, EventCompleted, EventWithdrawn)
		case EventStarted:
			add(EventCompleted, EventWithdrawn)
		case EventCompleted, EventWithdrawn:
			add(EventReopened)
		default:
			add(EventStarted, EventCompleted, EventWithdrawn)
		}
	case KindUnit:
		switch status {
		case EventCreated:
			add(EventDispatched, EventWithdrawn)
		case EventDispatched:
			add(EventStarted, EventReplanned, EventWithdrawn)
		case EventReplanned:
			add(EventDispatched, EventStarted, EventWithdrawn)
		case EventStarted:
			add(EventSubmitted, EventReplanned, EventWithdrawn, EventReturned)
		case EventSubmitted:
			add(EventReturned, EventApproved, EventStarted, EventReplanned, EventWithdrawn)
		case EventReturned:
			add(EventStarted, EventReplanned, EventWithdrawn, EventDispatched)
		case EventApproved:
			add(EventReturned, EventBoarded, EventCompleted, EventStarted, EventReplanned, EventWithdrawn)
		case EventBoarded:
			add(EventLanded, EventUnboarded, EventWithdrawn, EventReturned)
		case EventUnboarded:
			add(EventStarted, EventBoarded, EventReplanned, EventWithdrawn)
		case EventLanded, EventCompleted, EventWithdrawn:
			add(EventReopened)
		case EventReopened:
			add(EventDispatched, EventStarted, EventWithdrawn, EventReplanned)
		default:
			add(EventDispatched, EventStarted, EventWithdrawn)
		}
	}
	return legal
}

func (g *randomGen) applyBackfill(before, after book) (book, map[ItemID]cause, string, bool) {
	var candidates []ItemID
	for _, id := range randomSortedItemIDs(after) {
		if len(after.Items[id].Events) >= 2 {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return after, nil, "", false
	}
	id := candidates[g.rng.Intn(len(candidates))]
	item := after.Items[id]
	idx := 1 + g.rng.Intn(len(item.Events)-1)
	ev := g.popEvent(item.Kind)
	e := g.newEvent(ev, true)
	events := make([]bookEvent, 0, len(item.Events)+1)
	events = append(events, item.Events[:idx]...)
	events = append(events, e)
	events = append(events, item.Events[idx:]...)
	item.Events = events
	after.Items[id] = item
	changed := map[ItemID]cause{id: {Event: ev}}
	desc := fmt.Sprintf("backfill item=%d beforePos=%d event=%s", id, idx, ev)
	return after, changed, desc, true
}

type randomEventRef struct {
	item ItemID
	idx  int
}

func (g *randomGen) applyDelete(before, after book) (book, map[ItemID]cause, string, bool) {
	var candidates []randomEventRef
	for _, id := range randomSortedItemIDs(after) {
		item := after.Items[id]
		for i, e := range item.Events {
			if e.Deleted || e.Event == EventCreated {
				continue
			}
			candidates = append(candidates, randomEventRef{item: id, idx: i})
		}
	}
	if len(candidates) == 0 {
		return after, nil, "", false
	}
	ref := candidates[g.rng.Intn(len(candidates))]
	item := after.Items[ref.item]
	ev := item.Events[ref.idx].Event
	item.Events[ref.idx].Deleted = true
	after.Items[ref.item] = item
	changed := map[ItemID]cause{ref.item: {Event: ev, Deleted: true}}
	desc := fmt.Sprintf("delete item=%d pos=%d event=%s", ref.item, ref.idx, ev)
	return after, changed, desc, true
}

type randomReparentMove struct {
	item      ItemID
	newParent ItemID
}

func (g *randomGen) applyReparent(before, after book) (book, map[ItemID]cause, string, bool) {
	ids := randomSortedItemIDs(after)
	var tasks, units []ItemID
	for _, id := range ids {
		switch after.Items[id].Kind {
		case KindTask:
			tasks = append(tasks, id)
		case KindUnit:
			units = append(units, id)
		}
	}
	var moves, soleMoves []randomReparentMove
	for _, uid := range units {
		item := after.Items[uid]
		var candidates []ItemID
		if item.Parent != 0 {
			candidates = append(candidates, 0)
		}
		for _, tid := range tasks {
			if tid != item.Parent {
				candidates = append(candidates, tid)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		move := randomReparentMove{item: uid, newParent: candidates[g.rng.Intn(len(candidates))]}
		moves = append(moves, move)
		if item.Parent != 0 && g.taskHasSoleUnfinishedUnit(after, item.Parent, uid) {
			soleMoves = append(soleMoves, move)
		}
	}
	for _, id := range ids {
		item := after.Items[id]
		if item.Kind != KindWorkItem {
			continue
		}
		var candidates []ItemID
		for _, uid := range units {
			if uid != item.Parent {
				candidates = append(candidates, uid)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		moves = append(moves, randomReparentMove{item: id, newParent: candidates[g.rng.Intn(len(candidates))]})
	}
	if len(moves) == 0 {
		return after, nil, "", false
	}
	var move randomReparentMove
	if len(soleMoves) > 0 && g.rng.Intn(2) == 0 {
		move = soleMoves[g.rng.Intn(len(soleMoves))]
	} else {
		move = moves[g.rng.Intn(len(moves))]
	}
	item := after.Items[move.item]
	old := item.Parent
	item.Parent = move.newParent
	after.Items[move.item] = item
	changed := map[ItemID]cause{move.item: {}}
	desc := fmt.Sprintf("reparent item=%d from=%d to=%d", move.item, old, move.newParent)
	return after, changed, desc, true
}

func (g *randomGen) taskHasSoleUnfinishedUnit(b book, taskID, unitID ItemID) bool {
	if b.Items[taskID].Kind != KindTask {
		return false
	}
	count := 0
	for _, id := range randomSortedItemIDs(b) {
		item := b.Items[id]
		if item.Kind != KindUnit || item.Parent != taskID {
			continue
		}
		count++
		if id == unitID && modelDerive(b, id).Ended {
			return false
		}
	}
	return count == 1
}

func (g *randomGen) applyMultiDepFlip(after book) (book, map[ItemID]cause, string, bool) {
	for _, waiterID := range randomSortedItemIDs(after) {
		if after.Items[waiterID].Kind == KindTask || modelDerive(after, waiterID).Ended {
			continue
		}
		for _, step := range []Step{StepStart, StepBoard} {
			var stepDeps []bookDep
			for _, dep := range after.Deps {
				if dep.Waiter == waiterID && dep.Blocks == step {
					stepDeps = append(stepDeps, dep)
				}
			}
			if len(stepDeps) < 2 {
				continue
			}
			seenOn := make(map[ItemID]bool, len(stepDeps))
			allUnmetUnique := true
			for _, dep := range stepDeps {
				if seenOn[dep.On] || modelDepMetWithRules(after, dep, modelDefaultRules()) {
					allUnmetUnique = false
					break
				}
				seenOn[dep.On] = true
			}
			if !allUnmetUnique {
				continue
			}
			changed := make(map[ItemID]cause, len(stepDeps))
			parts := make([]string, 0, len(stepDeps))
			for _, dep := range stepDeps {
				target := after.Items[dep.On]
				target.Events = append(target.Events, g.newEvent(dep.Until, false))
				after.Items[dep.On] = target
				changed[dep.On] = cause{Event: dep.Until}
				parts = append(parts, fmt.Sprintf("%d/%s", dep.On, dep.Until))
			}
			desc := fmt.Sprintf("batch-flip waiter=%d step=%s %s", waiterID, step, strings.Join(parts, " "))
			return after, changed, desc, true
		}
	}
	return after, nil, "", false
}

func (g *randomGen) applyBatch(before, after book) (book, map[ItemID]cause, string, bool) {
	ids := randomSortedItemIDs(after)
	if len(ids) == 0 {
		return after, nil, "", false
	}
	type endPair struct {
		task ItemID
		unit ItemID
	}
	var pairs []endPair
	for _, id := range ids {
		if after.Items[id].Kind != KindTask || modelDerive(after, id).Ended {
			continue
		}
		var units, unfinished []ItemID
		for _, uid := range ids {
			u := after.Items[uid]
			if u.Kind != KindUnit || u.Parent != id {
				continue
			}
			units = append(units, uid)
			if !modelDerive(after, uid).Ended {
				unfinished = append(unfinished, uid)
			}
		}
		if len(units) > 0 && len(unfinished) == 1 {
			pairs = append(pairs, endPair{task: id, unit: unfinished[0]})
		}
	}
	if g.rng.Intn(10) < 6 {
		if flipped, changed, desc, ok := g.applyMultiDepFlip(after); ok {
			return flipped, changed, desc, true
		}
	}
	changed := make(map[ItemID]cause)
	if len(pairs) > 0 && g.rng.Intn(10) < 9 {
		pair := pairs[g.rng.Intn(len(pairs))]
		unitEvents := []Event{EventLanded, EventCompleted, EventWithdrawn}
		if g.rng.Intn(2) == 0 {
			unitEv := unitEvents[g.rng.Intn(len(unitEvents))]
			unitItem := after.Items[pair.unit]
			unitItem.Events = append(unitItem.Events, g.newEvent(unitEv, false))
			after.Items[pair.unit] = unitItem
			changed[pair.unit] = cause{Event: unitEv}
			desc := fmt.Sprintf("batch-end-unit task=%d unit=%d/%s", pair.task, pair.unit, unitEv)
			return after, changed, desc, true
		}
		taskEv := EventCompleted
		if g.rng.Intn(2) == 0 {
			taskEv = EventWithdrawn
		}
		taskItem := after.Items[pair.task]
		taskItem.Events = append(taskItem.Events, g.newEvent(taskEv, false))
		after.Items[pair.task] = taskItem
		unitEv := unitEvents[g.rng.Intn(len(unitEvents))]
		unitItem := after.Items[pair.unit]
		unitItem.Events = append(unitItem.Events, g.newEvent(unitEv, false))
		after.Items[pair.unit] = unitItem
		changed[pair.task] = cause{Event: taskEv}
		changed[pair.unit] = cause{Event: unitEv}
		desc := fmt.Sprintf("batch-end task=%d/%s unit=%d/%s", pair.task, taskEv, pair.unit, unitEv)
		return after, changed, desc, true
	}
	if len(ids) == 1 {
		id := ids[0]
		item := after.Items[id]
		ev := g.popEvent(item.Kind)
		item.Events = append(item.Events, g.newEvent(ev, false))
		after.Items[id] = item
		changed[id] = cause{Event: ev}
		return after, changed, fmt.Sprintf("batch item=%d/%s", id, ev), true
	}
	firstIdx := g.rng.Intn(len(ids))
	secondIdx := (firstIdx + 1 + g.rng.Intn(len(ids)-1)) % len(ids)
	first, second := ids[firstIdx], ids[secondIdx]
	var parts []string
	for _, id := range []ItemID{first, second} {
		item := after.Items[id]
		ev := g.popEvent(item.Kind)
		item.Events = append(item.Events, g.newEvent(ev, false))
		after.Items[id] = item
		changed[id] = cause{Event: ev}
		parts = append(parts, fmt.Sprintf("%d/%s", id, ev))
	}
	return after, changed, "batch " + strings.Join(parts, " "), true
}

func randomUpdateUnmetSince(after book, changes []Change, stepAt time.Time) book {
	for _, c := range changes {
		if c.Kind != ChangeDependencyUnmet {
			continue
		}
		var data DependencyData
		if err := json.Unmarshal(c.Data, &data); err != nil {
			continue
		}
		item, ok := after.Items[c.Item]
		if !ok {
			continue
		}
		if item.UnmetSince == nil {
			item.UnmetSince = make(map[Step]time.Time)
		}
		item.UnmetSince[data.Step] = stepAt
		after.Items[c.Item] = item
	}
	return after
}

type randomRunResult struct {
	counts   map[string]int
	outcomes map[string]int
	failStep int
	failDesc string
	failErr  error
}

func runRandomDerive(seed int64, steps int, subject deriveOps) randomRunResult {
	gen := newRandomGen(seed)
	current := book{Items: make(map[ItemID]bookItem)}
	result := randomRunResult{counts: make(map[string]int), outcomes: make(map[string]int)}
	for i := 0; i < steps; i++ {
		before := randomCloneBook(current)
		after, changed, desc, actual := gen.applyStep(before, i)
		stepAt := gen.base.Add(time.Duration(i+1) * time.Minute)
		after = randomUpdateUnmetSince(after, modelDiff(before, after, changed), stepAt)
		changes, err := checkDerivedStep(subject, before, after, changed)
		if err != nil {
			result.failStep = i
			result.failDesc = desc
			result.failErr = err
			return result
		}
		randomRecordOutcomes(result.outcomes, subject, before, after, changed, changes)
		result.counts[randomStepKindName(actual)]++
		current = after
	}
	return result
}

// TestDeriveRandomCombination compares derived results and changes with the naive model over random steps.
func TestDeriveRandomCombination(t *testing.T) {
	t.Parallel()
	outcomes := make(map[string]int)
	for _, seed := range randomSeeds {
		result := runRandomDerive(seed, randomStepsPerRun, realDeriveOps())
		if result.failErr != nil {
			t.Fatalf("seed=%d step=%d action=%s: %v", seed, result.failStep, result.failDesc, result.failErr)
		}
		for _, name := range randomRequiredActions {
			if result.counts[name] == 0 {
				t.Fatalf("seed=%d steps=%d: action %s never ran; counts=%v", seed, randomStepsPerRun, name, result.counts)
			}
		}
		for key, count := range result.outcomes {
			outcomes[key] += count
		}
	}
	for _, key := range randomRequiredOutcomes() {
		if outcomes[key] == 0 {
			t.Fatalf("required outcome %q never occurred with seeds=%v steps=%d; outcomes=%v",
				key, randomSeeds, randomStepsPerRun, outcomes)
		}
	}
}

// TestDeriveRandomControls checks that each rule-removed model variant is reported by the random check.
func TestDeriveRandomControls(t *testing.T) {
	t.Parallel()
	type control struct {
		name   string
		mutate func(*modelRules)
	}
	controls := []control{
		{"replanned changes status", func(r *modelRules) { r.replannedChangesStatus = true }},
		{"repeated dispatched changes status", func(r *modelRules) { r.repeatDispatchChangesStatus = true }},
		{"dependency post-until reset dropped", func(r *modelRules) { r.dropDepPostUntilReset = true }},
		{"landed does not meet boarded dependency", func(r *modelRules) { r.dropLandedMeetsBoarded = true }},
		{"dependency change direction swapped", func(r *modelRules) { r.swapDependencyChanges = true }},
		{"any dependency satisfies step", func(r *modelRules) { r.anyDependencyMet = true }},
		{"ended items keep dependency changes", func(r *modelRules) { r.keepEndedDependencyChanges = true }},
		{"created items keep dependency changes", func(r *modelRules) { r.keepCreatedDependencyChanges = true }},
		{"children-ended ignores unit count", func(r *modelRules) { r.dropChildUnitRequirement = true }},
		{"children-ended ignores before state", func(r *modelRules) { r.dropChildBeforeRequirement = true }},
		{"children-ended ignores ended task", func(r *modelRules) { r.dropChildEndedRequirement = true }},
		{"diff drops children-ended", func(r *modelRules) { r.dropAllChildChanges = true }},
	}
	for _, ctrl := range controls {
		rules := modelDefaultRules()
		ctrl.mutate(&rules)
		detected := false
		for _, seed := range randomSeeds {
			result := runRandomDerive(seed, randomStepsPerRun, modelOps(rules))
			if result.failErr != nil {
				detected = true
				break
			}
		}
		if !detected {
			t.Errorf("control %q: check did not report an error with seeds=%v steps=%d", ctrl.name, randomSeeds, randomStepsPerRun)
		}
	}
	t.Run("change invariants", func(t *testing.T) {
		before, after, changed, changes := randomInvariantFixture()
		if err := checkChangeInvariants(before, after, changed, changes); err != nil {
			t.Fatalf("valid changes rejected: %v", err)
		}
		var depChange, childChange Change
		for _, c := range changes {
			switch c.Kind {
			case ChangeChildrenEnded:
				childChange = c
			case ChangeDependencyMet, ChangeDependencyUnmet:
				depChange = c
			}
		}
		if depChange.Item == 0 || childChange.Item == 0 {
			t.Fatalf("fixture changes = %s, want one dependency and one children-ended change", formatRandomChanges(changes))
		}
		cases := []struct {
			name    string
			changes []Change
		}{
			{"missing dependency change", []Change{childChange}},
			{"extra dependency change", append(append([]Change(nil), changes...), depChange)},
			{"missing children-ended", []Change{depChange}},
			{"extra children-ended", append(append([]Change(nil), changes...), childChange)},
		}
		for _, tc := range cases {
			if err := checkChangeInvariants(before, after, changed, tc.changes); err == nil {
				t.Errorf("%s: invariant check returned nil, want error", tc.name)
			}
		}
	})
}

func randomInvariantFixture() (book, book, map[ItemID]cause, []Change) {
	base := time.Date(2027, 3, 4, 5, 6, 0, 0, time.UTC)
	makeItem := func(id ItemID, kind Kind, parent ItemID, events ...bookEvent) bookItem {
		return bookItem{ID: id, Parent: parent, Project: external.ProjectID(1), Kind: kind, Events: events}
	}
	taskBefore := makeItem(1, KindTask, 0, bookEvent{ID: 1, At: base, Event: EventCreated})
	unitBefore := makeItem(2, KindUnit, 1, bookEvent{ID: 2, At: base, Event: EventCreated})
	waiter := makeItem(3, KindUnit, 0, bookEvent{ID: 3, At: base, Event: EventCreated})
	targetBefore := makeItem(4, KindUnit, 0, bookEvent{ID: 4, At: base, Event: EventCreated})
	dep := bookDep{Waiter: 3, On: 4, Until: EventApproved, Blocks: StepStart, Reason: "wait"}
	before := book{
		Items: map[ItemID]bookItem{1: taskBefore, 2: unitBefore, 3: waiter, 4: targetBefore},
		Deps:  []bookDep{dep},
	}
	unitAfter := unitBefore
	unitAfter.Events = append(append([]bookEvent(nil), unitBefore.Events...), bookEvent{ID: 21, At: base.Add(time.Minute), Event: EventCompleted})
	targetAfter := targetBefore
	targetAfter.Events = append(append([]bookEvent(nil), targetBefore.Events...), bookEvent{ID: 41, At: base.Add(time.Minute), Event: EventApproved})
	after := book{
		Items: map[ItemID]bookItem{1: taskBefore, 2: unitAfter, 3: waiter, 4: targetAfter},
		Deps:  []bookDep{dep},
	}
	changed := map[ItemID]cause{2: {Event: EventCompleted}, 4: {Event: EventApproved}}
	changes := diff(before, after, changed, modelAffected(before, after, changed))
	return before, after, changed, changes
}
