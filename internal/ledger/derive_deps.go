package ledger

import (
	"fmt"
	"sort"
	"time"
)

func deriveDeps(b book, id ItemID) ([]Dependency, *Blocking) {
	item, ok := b.Items[id]
	if !ok {
		panic(fmt.Sprintf("ledger: derive: missing item %d", id))
	}
	var deps []Dependency
	for _, dep := range b.Deps {
		if dep.Waiter != id {
			continue
		}
		on, ok := b.Items[dep.On]
		if !ok {
			panic(fmt.Sprintf("ledger: derive: item %d depends on missing item %d", id, dep.On))
		}
		if on.Kind == KindWorkItem {
			if _, ok := b.Items[on.Parent]; !ok {
				panic(fmt.Sprintf("ledger: derive: missing unit %d for work item %d", on.Parent, on.ID))
			}
		}
		met := depMet(b, dep)
		deps = append(deps, Dependency{
			On:       dep.On,
			Until:    dep.Until,
			Blocks:   dep.Blocks,
			Reason:   dep.Reason,
			Met:      met,
			NeverMet: !met && depNeverMet(b, dep),
		})
	}
	sort.SliceStable(deps, func(i, j int) bool {
		return depSortLess(deps[i], deps[j])
	})

	var blocking *Blocking
	if step, ok := depBlockedStep(item.Kind, deriveStatusScanItem(item).status); ok {
		var unmet []Dependency
		for _, dep := range deps {
			if dep.Blocks == step && !dep.Met {
				unmet = append(unmet, dep)
			}
		}
		if len(unmet) > 0 {
			since := depStepEntryAt(item)
			if t, ok := item.UnmetSince[step]; ok && t.After(since) {
				since = t
			}
			blocking = &Blocking{
				Step:         step,
				Dependencies: unmet,
				Since:        since,
			}
		}
	}
	return deps, blocking
}

func stepMet(b book, id ItemID, step Step) bool {
	if _, ok := b.Items[id]; !ok {
		panic(fmt.Sprintf("ledger: derive: missing item %d", id))
	}
	for _, dep := range b.Deps {
		if dep.Waiter != id || dep.Blocks != step {
			continue
		}
		if !depMet(b, dep) {
			return false
		}
	}
	return true
}

func depMet(b book, dep bookDep) bool {
	on, ok := b.Items[dep.On]
	if !ok {
		panic(fmt.Sprintf("ledger: derive: item %d depends on missing item %d", dep.Waiter, dep.On))
	}
	return depMetEvents(on.Events, dep.Until)
}

func depMetEvents(events []bookEvent, until Event) bool {
	found := -1
	for i, e := range events {
		if e.Deleted {
			continue
		}
		if e.Event == until || (until == EventBoarded && e.Event == EventLanded) {
			found = i
		}
	}
	if found < 0 {
		return false
	}
	for i := found + 1; i < len(events); i++ {
		e := events[i]
		if e.Deleted {
			continue
		}
		switch e.Event {
		case EventReturned, EventStarted, EventWithdrawn, EventReopened:
			return false
		case EventUnboarded:
			if until == EventBoarded {
				return false
			}
		}
	}
	return true
}

func depNeverMet(b book, dep bookDep) bool {
	on, ok := b.Items[dep.On]
	if !ok {
		panic(fmt.Sprintf("ledger: derive: item %d depends on missing item %d", dep.Waiter, dep.On))
	}
	if depItemEnded(on) {
		return true
	}
	if on.Kind == KindWorkItem {
		unit, ok := b.Items[on.Parent]
		if !ok {
			panic(fmt.Sprintf("ledger: derive: missing unit %d for work item %d", on.Parent, on.ID))
		}
		return depItemEnded(unit)
	}
	return false
}

func depItemEnded(item bookItem) bool {
	return deriveStatusEnded(deriveStatusScanItem(item).status)
}

func depSortLess(a, b Dependency) bool {
	if ra, rb := depStepRank(a.Blocks), depStepRank(b.Blocks); ra != rb {
		return ra < rb
	}
	if a.On != b.On {
		return a.On < b.On
	}
	if ra, rb := depEventRank(a.Until), depEventRank(b.Until); ra != rb {
		return ra < rb
	}
	return a.Until < b.Until
}

func depStepRank(s Step) int {
	switch s {
	case StepStart:
		return 0
	case StepBoard:
		return 1
	default:
		return 2
	}
}

func depEventRank(e Event) int {
	switch e {
	case EventCreated:
		return 0
	case EventDispatched:
		return 1
	case EventReplanned:
		return 2
	case EventStarted:
		return 3
	case EventSubmitted:
		return 4
	case EventReturned:
		return 5
	case EventApproved:
		return 6
	case EventBoarded:
		return 7
	case EventUnboarded:
		return 8
	case EventLanded:
		return 9
	case EventCompleted:
		return 10
	case EventWithdrawn:
		return 11
	case EventReopened:
		return 12
	default:
		return 13
	}
}

func depBlockedStep(kind Kind, status Event) (Step, bool) {
	if kind == KindTask {
		return "", false
	}
	switch status {
	case EventCreated, EventDispatched, EventReturned, EventReopened:
		return StepStart, true
	case EventApproved, EventUnboarded:
		if kind == KindUnit {
			return StepBoard, true
		}
	}
	return "", false
}

func depStepEntryAt(item bookItem) time.Time {
	changes := statusEvents(item.Events)
	for i := len(item.Events) - 1; i >= 0; i-- {
		if changes[i] {
			return depStepEntryAtEvent(item.Kind, item.Events, changes, i)
		}
	}
	return time.Time{}
}

func depStepEntryAtEvent(kind Kind, events []bookEvent, changes []bool, idx int) time.Time {
	step, ok := depBlockedStep(kind, events[idx].Event)
	if !ok {
		return events[idx].At
	}
	if events[idx].Event == EventDispatched {
		prev := -1
		for i := idx - 1; i >= 0; i-- {
			if changes[i] {
				prev = i
				break
			}
		}
		if prev >= 0 {
			prevStep, prevOK := depBlockedStep(kind, events[prev].Event)
			if prevOK && prevStep == step {
				return depStepEntryAtEvent(kind, events, changes, prev)
			}
		}
	}
	return events[idx].At
}

type cycleNode struct {
	id   ItemID
	step Step
}

func cycle(b book, add []bookDep) ([]ItemID, bool) {
	ended := make(map[ItemID]bool, len(b.Items))
	for id, item := range b.Items {
		ended[id] = depItemEnded(item)
	}

	adj := make(map[cycleNode]map[cycleNode]struct{})
	addEdge := func(from, to cycleNode) {
		if ended[from.id] || ended[to.id] {
			return
		}
		if _, ok := b.Items[from.id]; !ok {
			return
		}
		if _, ok := b.Items[to.id]; !ok {
			return
		}
		tos := adj[from]
		if tos == nil {
			tos = make(map[cycleNode]struct{})
			adj[from] = tos
		}
		tos[to] = struct{}{}
	}

	for id := range b.Items {
		if ended[id] {
			continue
		}
		addEdge(cycleNode{id: id, step: StepBoard}, cycleNode{id: id, step: StepStart})
	}

	taskUnits := make(map[ItemID][]ItemID)
	unitWorkItems := make(map[ItemID][]ItemID)
	for id, item := range b.Items {
		if ended[id] {
			continue
		}
		switch item.Kind {
		case KindUnit:
			if parent, ok := b.Items[item.Parent]; ok && parent.Kind == KindTask {
				taskUnits[item.Parent] = append(taskUnits[item.Parent], id)
			}
		case KindWorkItem:
			unit, ok := b.Items[item.Parent]
			if !ok {
				panic(fmt.Sprintf("ledger: cycle: missing unit %d for work item %d", item.Parent, id))
			}
			if ended[unit.ID] {
				continue
			}
			unitWorkItems[item.Parent] = append(unitWorkItems[item.Parent], id)
			addEdge(cycleNode{id: id, step: StepStart}, cycleNode{id: item.Parent, step: StepStart})
		}
	}

	for id, item := range b.Items {
		if ended[id] || item.Kind != KindUnit {
			continue
		}
		for _, wid := range unitWorkItems[id] {
			addEdge(cycleNode{id: id, step: StepBoard}, cycleNode{id: wid, step: StepStart})
		}
	}

	processDeps := func(deps []bookDep, allowMissingWaiter bool) {
		for _, dep := range deps {
			if _, ok := b.Items[dep.Waiter]; !ok {
				if allowMissingWaiter {
					continue
				}
				panic(fmt.Sprintf("ledger: cycle: missing item %d", dep.Waiter))
			}
			if ended[dep.Waiter] {
				continue
			}
			on, ok := b.Items[dep.On]
			if !ok {
				panic(fmt.Sprintf("ledger: cycle: item %d depends on missing item %d", dep.Waiter, dep.On))
			}
			from := cycleNode{id: dep.Waiter, step: cycleDepStep(dep.Blocks)}
			if dep.Waiter == dep.On {
				addEdge(from, from)
				continue
			}
			if ended[on.ID] {
				continue
			}
			addEdge(from, cycleNode{id: on.ID, step: StepStart})
			if dep.Until == EventBoarded || dep.Until == EventLanded {
				addEdge(from, cycleNode{id: on.ID, step: StepBoard})
			}
			if on.Kind == KindTask && dep.Until == EventCompleted {
				for _, uid := range taskUnits[on.ID] {
					addEdge(from, cycleNode{id: uid, step: StepStart})
					addEdge(from, cycleNode{id: uid, step: StepBoard})
				}
			}
			if on.Kind == KindUnit && cycleWaitsOnWorkItems(dep.Until) {
				for _, wid := range unitWorkItems[on.ID] {
					addEdge(from, cycleNode{id: wid, step: StepStart})
				}
			}
		}
	}
	processDeps(b.Deps, true)
	processDeps(add, false)

	nodes := make([]cycleNode, 0)
	seenNode := make(map[cycleNode]struct{})
	for from, tos := range adj {
		if _, ok := seenNode[from]; !ok {
			seenNode[from] = struct{}{}
			nodes = append(nodes, from)
		}
		for to := range tos {
			if _, ok := seenNode[to]; !ok {
				seenNode[to] = struct{}{}
				nodes = append(nodes, to)
			}
		}
	}
	sort.Slice(nodes, func(i, j int) bool {
		return cycleLess(nodes[i], nodes[j])
	})
	lists := make(map[cycleNode][]cycleNode, len(adj))
	for from, tos := range adj {
		list := make([]cycleNode, 0, len(tos))
		for to := range tos {
			list = append(list, to)
		}
		sort.Slice(list, func(i, j int) bool {
			return cycleLess(list[i], list[j])
		})
		lists[from] = list
	}

	state := make(map[cycleNode]int, len(nodes))
	pos := make(map[cycleNode]int, len(nodes))
	stack := make([]cycleNode, 0, len(nodes))
	var ring []cycleNode
	var dfs func(cycleNode) bool
	dfs = func(n cycleNode) bool {
		state[n] = 1
		pos[n] = len(stack)
		stack = append(stack, n)
		for _, next := range lists[n] {
			switch state[next] {
			case 0:
				if dfs(next) {
					return true
				}
			case 1:
				ring = append([]cycleNode(nil), stack[pos[next]:]...)
				return true
			}
		}
		stack = stack[:len(stack)-1]
		delete(pos, n)
		state[n] = 2
		return false
	}
	for _, n := range nodes {
		if state[n] == 0 && dfs(n) {
			break
		}
	}
	if len(ring) == 0 {
		return nil, false
	}
	return cycleItemRing(ring), true
}

func cycleDepStep(s Step) Step {
	if s == StepBoard {
		return StepBoard
	}
	return StepStart
}

func cycleWaitsOnWorkItems(until Event) bool {
	switch until {
	case EventSubmitted, EventApproved, EventBoarded, EventLanded, EventCompleted:
		return true
	default:
		return false
	}
}

func cycleLess(a, b cycleNode) bool {
	if a.id != b.id {
		return a.id < b.id
	}
	return cycleStepRank(a.step) < cycleStepRank(b.step)
}

func cycleStepRank(s Step) int {
	if s == StepBoard {
		return 1
	}
	return 0
}

func cycleItemRing(ring []cycleNode) []ItemID {
	minIdx := 0
	for i := 1; i < len(ring); i++ {
		if ring[i].id < ring[minIdx].id {
			minIdx = i
		}
	}
	items := make([]ItemID, len(ring))
	for k := range ring {
		items[k] = ring[(minIdx+k)%len(ring)].id
	}
	return items
}
