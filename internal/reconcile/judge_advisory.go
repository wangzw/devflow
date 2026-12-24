package reconcile

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type advisoryWaiter struct {
	unit ledger.Item
	deps []ledger.Dependency
}

func judgeAdvisories(in judgeInput, x *judgeIndex) judgement {
	if in.Rules == nil {
		return judgement{Frozen: []candidateKey{
			{Kind: KindParallelismImbalance},
			{Kind: KindSharedIdlePrerequisite},
			{Kind: KindTaskCloseoutGate},
			{Kind: KindLongDependencyChain},
			{Kind: KindSizeDrift},
		}}
	}
	var found []candidate
	var frozen []candidateKey
	for _, advisory := range in.Rules.Advisories {
		switch advisory.Check {
		case rules.AdvisoryParallelism:
			if cand, ok := parallelismImbalanceCandidate(in, x, advisory); ok {
				found = append(found, cand)
			}
		case rules.AdvisorySharedPrerequisite:
			found = append(found, sharedIdlePrerequisiteCandidates(in, x, advisory)...)
		case rules.AdvisoryTaskCloseout:
			found = append(found, taskCloseoutGateCandidates(in, x, advisory)...)
		case rules.AdvisoryDependencyChain:
			if cand, ok := dependencyChainCandidate(in, x, advisory); ok {
				found = append(found, cand)
			}
		case rules.AdvisorySizeDrift:
			result := judgeSizeDrift(in, x, advisory)
			found = append(found, result.Found...)
			frozen = append(frozen, result.Frozen...)
		}
	}
	flowSortCandidates(found)
	frozen = flowSortKeys(frozen)
	return judgement{Found: found, Frozen: frozen}
}

func advisoryMinAgeMet(now, since time.Time, minAge time.Duration) bool {
	if since.IsZero() || since.After(now) {
		return false
	}
	return now.Sub(since) >= minAge
}

func parallelismImbalanceCandidate(in judgeInput, x *judgeIndex, advisory rules.Advisory) (candidate, bool) {
	var ready, inFlight []ledger.Item
	for _, it := range in.Items {
		if it.Project != in.Project.ID || it.Kind != ledger.KindUnit || x.ended(it.ID) {
			continue
		}
		waitingStatus := advisoryUnitWaitingStatus(it.Status)
		hasStartedWork := advisoryUnitHasStartedWorkItem(x, it.ID)
		if waitingStatus && unitStartHasUnmetStartDep(in.Deps[it.ID]) {
			continue
		}
		if !waitingStatus || hasStartedWork {
			inFlight = append(inFlight, it)
			continue
		}
		if advisoryMinAgeMet(in.Now, advisoryUnitReadySince(in, it), advisory.MinAge) {
			ready = append(ready, it)
		}
	}
	if len(ready) < advisory.MinReady || len(inFlight) > advisory.MaxActive {
		return candidate{}, false
	}
	sort.Slice(ready, func(i, j int) bool { return ready[i].ID < ready[j].ID })
	sort.Slice(inFlight, func(i, j int) bool { return inFlight[i].ID < inFlight[j].ID })
	return candidate{
		candidateKey: candidateKey{
			Kind: KindParallelismImbalance,
			Key:  "project",
		},
		Project: in.Project.ID,
		Tell:    []rules.Role{rules.RoleOwner},
		Basis:   parallelismImbalanceBasis(x, ready, inFlight),
		Text:    parallelismImbalanceText(in, x, advisory, ready, inFlight),
	}, true
}

func advisoryUnitWaitingStatus(status ledger.Event) bool {
	switch status {
	case ledger.EventCreated, ledger.EventReopened, ledger.EventDispatched, ledger.EventReturned:
		return true
	default:
		return false
	}
}

func advisoryUnitHasStartedWorkItem(x *judgeIndex, unitID ledger.ItemID) bool {
	for _, child := range x.children(unitID) {
		if child.Kind != ledger.KindWorkItem {
			continue
		}
		if child.Status == ledger.EventStarted && !x.ended(child.ID) {
			return true
		}
	}
	return false
}

func advisoryUnitReadySince(in judgeInput, unit ledger.Item) time.Time {
	since := unit.StepStartedAt
	for _, span := range in.Blocked[unit.ID][ledger.StepStart] {
		if span.To.IsZero() {
			continue
		}
		if span.To.After(since) {
			since = span.To
		}
	}
	return since
}

func parallelismImbalanceBasis(x *judgeIndex, ready, inFlight []ledger.Item) string {
	type entry struct {
		id   ledger.ItemID
		text string
	}
	entries := make([]entry, 0, len(ready)+len(inFlight))
	for _, it := range ready {
		entries = append(entries, entry{id: it.ID, text: fmt.Sprintf("ready:%d:%d", it.ID, x.lastEvent(it.ID))})
	}
	for _, it := range inFlight {
		entries = append(entries, entry{id: it.ID, text: fmt.Sprintf("inflight:%d:%d", it.ID, x.lastEvent(it.ID))})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].id < entries[j].id })
	parts := make([]string, len(entries))
	for i, e := range entries {
		parts[i] = e.text
	}
	return strings.Join(parts, ";")
}

func parallelismImbalanceText(in judgeInput, x *judgeIndex, advisory rules.Advisory, ready, inFlight []ledger.Item) string {
	text := fmt.Sprintf("%s: %d ready units (min-ready %d, min-age %s), %d units in flight (max-active %d): %s",
		in.Project.Name, len(ready), advisory.MinReady, advisoryFormatDuration(advisory.MinAge),
		len(inFlight), advisory.MaxActive, advisoryDescribeList(x, ready))
	if len(inFlight) > 0 {
		text += "; in flight: " + advisoryDescribeList(x, inFlight)
	}
	return text
}

func advisoryBlockingDeps(in judgeInput, unitID ledger.ItemID, excludeNeverMet bool) []ledger.Dependency {
	blocking := in.Blocking[unitID]
	if blocking == nil || len(blocking.Dependencies) == 0 {
		return nil
	}
	unitDeps, hasUnitDeps := in.Deps[unitID]
	out := make([]ledger.Dependency, 0, len(blocking.Dependencies))
	for _, blocked := range blocking.Dependencies {
		dep := blocked
		if hasUnitDeps {
			found := false
			for _, d := range unitDeps {
				if d.On == blocked.On && d.Until == blocked.Until && d.Blocks == blocked.Blocks {
					dep = d
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if blocked.Met || dep.Met {
			continue
		}
		if excludeNeverMet && (blocked.NeverMet || dep.NeverMet) {
			continue
		}
		out = append(out, dep)
	}
	return advisorySortDeps(out)
}

func advisorySortDeps(deps []ledger.Dependency) []ledger.Dependency {
	out := append([]ledger.Dependency(nil), deps...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].On != out[j].On {
			return out[i].On < out[j].On
		}
		if out[i].Until != out[j].Until {
			return out[i].Until < out[j].Until
		}
		return out[i].Blocks < out[j].Blocks
	})
	return out
}

func sharedIdlePrerequisiteCandidates(in judgeInput, x *judgeIndex, advisory rules.Advisory) []candidate {
	groups := make(map[ledger.ItemID]map[ledger.ItemID]*advisoryWaiter)
	for _, unit := range in.Items {
		if unit.Project != in.Project.ID || unit.Kind != ledger.KindUnit || x.ended(unit.ID) {
			continue
		}
		blocking := in.Blocking[unit.ID]
		if blocking == nil || len(blocking.Dependencies) == 0 {
			continue
		}
		if !advisoryMinAgeMet(in.Now, blocking.Since, advisory.MinAge) {
			continue
		}
		deps := advisoryBlockingDeps(in, unit.ID, true)
		if len(deps) == 0 {
			continue
		}
		for _, dep := range deps {
			if dep.On == 0 || x.ended(dep.On) {
				continue
			}
			target, ok := x.item(dep.On)
			if !ok || !advisoryPrerequisiteIdle(x, target) {
				continue
			}
			idleSince, ok := advisoryPrerequisiteIdleSince(in, x, target.ID)
			if !ok || !advisoryMinAgeMet(in.Now, idleSince, advisory.MinAge) {
				continue
			}
			byUnit := groups[target.ID]
			if byUnit == nil {
				byUnit = make(map[ledger.ItemID]*advisoryWaiter)
				groups[target.ID] = byUnit
			}
			if _, exists := byUnit[unit.ID]; !exists {
				byUnit[unit.ID] = &advisoryWaiter{unit: unit, deps: deps}
			}
		}
	}
	targetIDs := make([]ledger.ItemID, 0, len(groups))
	for id := range groups {
		targetIDs = append(targetIDs, id)
	}
	sort.Slice(targetIDs, func(i, j int) bool { return targetIDs[i] < targetIDs[j] })
	var out []candidate
	for _, targetID := range targetIDs {
		waiters := advisorySortedWaiters(groups[targetID])
		if len(waiters) < advisory.MinWaiters {
			continue
		}
		target, _ := x.item(targetID)
		out = append(out, candidate{
			candidateKey: candidateKey{
				Kind: KindSharedIdlePrerequisite,
				Key:  fmt.Sprintf("prerequisite/%d", targetID),
			},
			Project: in.Project.ID,
			Tell:    []rules.Role{rules.RoleOwner},
			Basis:   advisorySharedPrerequisiteBasis(x, targetID, waiters),
			Text:    advisorySharedPrerequisiteText(in, x, advisory, target, waiters),
		})
	}
	return out
}

func advisorySortedWaiters(byUnit map[ledger.ItemID]*advisoryWaiter) []advisoryWaiter {
	waiters := make([]advisoryWaiter, 0, len(byUnit))
	for _, waiter := range byUnit {
		waiters = append(waiters, *waiter)
	}
	sort.Slice(waiters, func(i, j int) bool { return waiters[i].unit.ID < waiters[j].unit.ID })
	return waiters
}

func advisoryPrerequisiteIdle(x *judgeIndex, target ledger.Item) bool {
	switch target.Kind {
	case ledger.KindUnit:
		return !advisoryUnitHasWork(x, target)
	case ledger.KindWorkItem:
		if target.Status == ledger.EventStarted {
			return false
		}
		if target.Parent != 0 {
			if unit, ok := x.item(target.Parent); ok && unit.Kind == ledger.KindUnit && advisoryUnitHasWork(x, unit) {
				return false
			}
		}
		return true
	case ledger.KindTask:
		units := advisoryDirectChildUnits(x, target.ID)
		if len(units) == 0 {
			return true
		}
		allEnded := true
		for _, unit := range units {
			if x.ended(unit.ID) {
				continue
			}
			allEnded = false
			if advisoryUnitHasWork(x, unit) {
				return false
			}
		}
		return !allEnded
	default:
		return false
	}
}

func advisoryUnitHasWork(x *judgeIndex, unit ledger.Item) bool {
	if x.ended(unit.ID) {
		return false
	}
	switch unit.Status {
	case ledger.EventCreated, ledger.EventReopened, ledger.EventDispatched:
	default:
		return true
	}
	return advisoryUnitHasStartedWorkItem(x, unit.ID)
}

func advisoryDirectChildUnits(x *judgeIndex, taskID ledger.ItemID) []ledger.Item {
	var units []ledger.Item
	for _, child := range x.children(taskID) {
		if child.Kind == ledger.KindUnit {
			units = append(units, child)
		}
	}
	return units
}

func advisoryLoadedDescendants(x *judgeIndex, root ledger.ItemID) []ledger.Item {
	seen := map[ledger.ItemID]bool{root: true}
	stack := []ledger.ItemID{root}
	var out []ledger.Item
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, child := range x.children(id) {
			if seen[child.ID] {
				continue
			}
			seen[child.ID] = true
			out = append(out, child)
			stack = append(stack, child.ID)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func advisoryPrerequisiteIdleSince(in judgeInput, x *judgeIndex, targetID ledger.ItemID) (time.Time, bool) {
	ids := []ledger.ItemID{targetID}
	for _, child := range advisoryLoadedDescendants(x, targetID) {
		ids = append(ids, child.ID)
	}
	var latest time.Time
	found := false
	for _, id := range ids {
		for _, event := range in.Events[id] {
			if event.At.IsZero() {
				continue
			}
			if !found || event.At.After(latest) {
				latest = event.At
				found = true
			}
		}
	}
	return latest, found
}

func advisorySharedPrerequisiteBasis(x *judgeIndex, targetID ledger.ItemID, waiters []advisoryWaiter) string {
	parts := []string{fmt.Sprintf("prerequisite:%d:%d", targetID, x.lastEvent(targetID))}
	for _, child := range advisoryLoadedDescendants(x, targetID) {
		parts = append(parts, fmt.Sprintf("child:%d:%d", child.ID, x.lastEvent(child.ID)))
	}
	for _, waiter := range waiters {
		parts = append(parts, fmt.Sprintf("waiter:%d:%d", waiter.unit.ID, x.lastEvent(waiter.unit.ID)))
	}
	parts = append(parts, advisoryDepBasisParts(waiters)...)
	return strings.Join(parts, ";")
}

func advisoryDepBasisParts(waiters []advisoryWaiter) []string {
	type depPart struct {
		unit ledger.ItemID
		dep  ledger.Dependency
	}
	var all []depPart
	for _, waiter := range waiters {
		for _, dep := range waiter.deps {
			all = append(all, depPart{unit: waiter.unit.ID, dep: dep})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].unit != all[j].unit {
			return all[i].unit < all[j].unit
		}
		if all[i].dep.On != all[j].dep.On {
			return all[i].dep.On < all[j].dep.On
		}
		if all[i].dep.Until != all[j].dep.Until {
			return all[i].dep.Until < all[j].dep.Until
		}
		return all[i].dep.Blocks < all[j].dep.Blocks
	})
	parts := make([]string, len(all))
	for i, item := range all {
		parts[i] = fmt.Sprintf("dep:%d:%d:%s:%s", item.unit, item.dep.On, item.dep.Until, item.dep.Blocks)
	}
	return parts
}

func advisorySharedPrerequisiteText(in judgeInput, x *judgeIndex, advisory rules.Advisory, target ledger.Item, waiters []advisoryWaiter) string {
	desc := advisoryDescribe(x, target.ID)
	state := "has no work in progress"
	if target.Status != "" {
		state += fmt.Sprintf(", status %s", target.Status.Label())
	}
	parts := make([]string, 0, len(waiters))
	for _, waiter := range waiters {
		var depParts []string
		for _, dep := range waiter.deps {
			if dep.On != target.ID {
				continue
			}
			depParts = append(depParts, fmt.Sprintf("until %s, blocks %s", dep.Until, dep.Blocks))
		}
		waiterDesc := advisoryDescribe(x, waiter.unit.ID)
		if len(depParts) == 0 {
			parts = append(parts, waiterDesc)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", waiterDesc, strings.Join(depParts, ", ")))
	}
	return fmt.Sprintf("%s: %s %s; %d units wait on it (min-waiters %d, min-age %s): %s",
		in.Project.Name, desc, state, len(waiters), advisory.MinWaiters,
		advisoryFormatDuration(advisory.MinAge), strings.Join(parts, ", "))
}

type advisoryTaskState struct {
	task    ledger.Item
	units   []ledger.Item
	settled int
	endedAt time.Time
}

func advisoryTaskAllUnitsEnded(x *judgeIndex, taskID ledger.ItemID) (advisoryTaskState, bool) {
	task, ok := x.item(taskID)
	if !ok || task.Kind != ledger.KindTask || x.ended(taskID) {
		return advisoryTaskState{}, false
	}
	units := advisoryDirectChildUnits(x, taskID)
	if len(units) == 0 {
		return advisoryTaskState{}, false
	}
	settled := 0
	for _, unit := range units {
		if !x.ended(unit.ID) {
			return advisoryTaskState{}, false
		}
		if unit.Status == ledger.EventLanded || unit.Status == ledger.EventCompleted {
			settled++
		}
	}
	endedAt, ok := x.unitsEndedAt(taskID)
	if !ok {
		return advisoryTaskState{}, false
	}
	return advisoryTaskState{task: task, units: units, settled: settled, endedAt: endedAt}, true
}

func advisoryTaskCloseoutState(in judgeInput, x *judgeIndex, taskID ledger.ItemID, advisory rules.Advisory) (advisoryTaskState, bool) {
	state, ok := advisoryTaskAllUnitsEnded(x, taskID)
	if !ok || state.settled == 0 {
		return advisoryTaskState{}, false
	}
	if !advisoryMinAgeMet(in.Now, state.endedAt, advisory.MinAge) {
		return advisoryTaskState{}, false
	}
	return state, true
}

func taskCloseoutGateCandidates(in judgeInput, x *judgeIndex, advisory rules.Advisory) []candidate {
	groups := make(map[ledger.ItemID]map[ledger.ItemID]*advisoryWaiter)
	for _, unit := range in.Items {
		if unit.Project != in.Project.ID || unit.Kind != ledger.KindUnit || x.ended(unit.ID) {
			continue
		}
		blocking := in.Blocking[unit.ID]
		if blocking == nil || len(blocking.Dependencies) == 0 {
			continue
		}
		deps := advisoryBlockingDeps(in, unit.ID, false)
		if len(deps) == 0 {
			continue
		}
		targets := make([]ledger.ItemID, 0, len(deps))
		seenTarget := make(map[ledger.ItemID]bool, len(deps))
		qualifying := true
		for _, dep := range deps {
			if dep.On == 0 || dep.Until != ledger.EventCompleted {
				qualifying = false
				break
			}
			if _, ok := advisoryTaskAllUnitsEnded(x, dep.On); !ok {
				qualifying = false
				break
			}
			if !seenTarget[dep.On] {
				seenTarget[dep.On] = true
				targets = append(targets, dep.On)
			}
		}
		if !qualifying || len(targets) == 0 {
			continue
		}
		for _, taskID := range targets {
			byUnit := groups[taskID]
			if byUnit == nil {
				byUnit = make(map[ledger.ItemID]*advisoryWaiter)
				groups[taskID] = byUnit
			}
			if _, exists := byUnit[unit.ID]; !exists {
				byUnit[unit.ID] = &advisoryWaiter{unit: unit, deps: deps}
			}
		}
	}
	taskIDs := make([]ledger.ItemID, 0, len(groups))
	for id := range groups {
		taskIDs = append(taskIDs, id)
	}
	sort.Slice(taskIDs, func(i, j int) bool { return taskIDs[i] < taskIDs[j] })
	var out []candidate
	for _, taskID := range taskIDs {
		waiters := advisorySortedWaiters(groups[taskID])
		if len(waiters) < advisory.MinWaiters {
			continue
		}
		state, ok := advisoryTaskCloseoutState(in, x, taskID, advisory)
		if !ok {
			continue
		}
		out = append(out, candidate{
			candidateKey: candidateKey{
				Kind: KindTaskCloseoutGate,
				Key:  fmt.Sprintf("task/%d", taskID),
			},
			Project: in.Project.ID,
			Tell:    []rules.Role{rules.RoleOwner},
			Basis:   advisoryTaskCloseoutBasis(x, taskID, state.units, waiters),
			Text:    advisoryTaskCloseoutText(in, x, advisory, state, waiters),
		})
	}
	return out
}

func advisoryTaskCloseoutBasis(x *judgeIndex, taskID ledger.ItemID, units []ledger.Item, waiters []advisoryWaiter) string {
	parts := []string{fmt.Sprintf("task:%d:%d", taskID, x.lastEvent(taskID))}
	for _, unit := range units {
		parts = append(parts, fmt.Sprintf("unit:%d:%d", unit.ID, x.lastEvent(unit.ID)))
	}
	for _, waiter := range waiters {
		parts = append(parts, fmt.Sprintf("waiter:%d:%d", waiter.unit.ID, x.lastEvent(waiter.unit.ID)))
	}
	parts = append(parts, advisoryDepBasisParts(waiters)...)
	return strings.Join(parts, ";")
}

func advisoryTaskCloseoutText(in judgeInput, x *judgeIndex, advisory rules.Advisory, state advisoryTaskState, waiters []advisoryWaiter) string {
	parts := make([]string, 0, len(waiters))
	for _, waiter := range waiters {
		desc := advisoryDescribe(x, waiter.unit.ID)
		var blocks []string
		for _, dep := range waiter.deps {
			blocks = append(blocks, string(dep.Blocks))
		}
		if len(blocks) == 0 {
			parts = append(parts, desc)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (until completed, blocks %s)", desc, strings.Join(blocks, ", ")))
	}
	return fmt.Sprintf("%s: %s: all %d direct units have ended, including %d landed or completed; %d units wait on it (min-waiters %d, min-age %s): %s",
		in.Project.Name, advisoryDescribe(x, state.task.ID), len(state.units), state.settled,
		len(waiters), advisory.MinWaiters, advisoryFormatDuration(advisory.MinAge), strings.Join(parts, ", "))
}

func advisoryDescribe(x *judgeIndex, id ledger.ItemID) string {
	desc := x.describe(id)
	if desc == "" {
		return fmt.Sprintf("item %d", id)
	}
	return desc
}

func advisoryDescribeList(x *judgeIndex, items []ledger.Item) string {
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = advisoryDescribe(x, item.ID)
	}
	return strings.Join(parts, ", ")
}

func advisoryFormatDuration(d time.Duration) string {
	if d%time.Minute == 0 {
		return timingFormatDuration(d)
	}
	return d.String()
}

type dependencyChainDep struct {
	waiter ledger.ItemID
	on     ledger.ItemID
	until  ledger.Event
}

type dependencyChainPath struct {
	weight int
	units  []ledger.ItemID
}

func dependencyChainCandidate(in judgeInput, x *judgeIndex, advisory rules.Advisory) (candidate, bool) {
	nodes := make(map[ledger.ItemID]ledger.Item)
	for _, it := range in.Items {
		if it.Project != in.Project.ID || it.Kind != ledger.KindUnit || x.ended(it.ID) {
			continue
		}
		nodes[it.ID] = it
	}
	if len(nodes) == 0 {
		return candidate{}, false
	}
	ids := make([]ledger.ItemID, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	adjSets := make(map[ledger.ItemID]map[ledger.ItemID]bool, len(ids))
	for _, id := range ids {
		for _, dep := range in.Deps[id] {
			if dep.Met || dep.Blocks != ledger.StepStart || dep.On == 0 {
				continue
			}
			if _, ok := nodes[dep.On]; !ok {
				continue
			}
			set := adjSets[id]
			if set == nil {
				set = make(map[ledger.ItemID]bool)
				adjSets[id] = set
			}
			set[dep.On] = true
		}
	}
	adj := make(map[ledger.ItemID][]ledger.ItemID, len(ids))
	for _, id := range ids {
		if len(adjSets[id]) == 0 {
			continue
		}
		targets := make([]ledger.ItemID, 0, len(adjSets[id]))
		for on := range adjSets[id] {
			targets = append(targets, on)
		}
		sort.Slice(targets, func(i, j int) bool { return targets[i] < targets[j] })
		adj[id] = targets
	}

	comps, compOf := dependencyChainSCC(ids, adj)
	compAdj, indegree := dependencyChainCondensation(comps, ids, adj, compOf)
	dp := make([]dependencyChainPath, len(comps))
	for index, members := range comps {
		dp[index] = dependencyChainPath{weight: len(members), units: append([]ledger.ItemID(nil), members...)}
	}
	queue := make([]int, 0, len(comps))
	for index, degree := range indegree {
		if degree == 0 {
			queue = append(queue, index)
		}
	}
	for len(queue) > 0 {
		from := queue[0]
		queue = queue[1:]
		for _, to := range compAdj[from] {
			candidateWeight := dp[from].weight + len(comps[to])
			candidateUnits := dependencyChainMergeIDs(dp[from].units, comps[to])
			if candidateWeight > dp[to].weight ||
				(candidateWeight == dp[to].weight && dependencyChainIDsLess(candidateUnits, dp[to].units)) {
				dp[to] = dependencyChainPath{weight: candidateWeight, units: candidateUnits}
			}
			indegree[to]--
			if indegree[to] == 0 {
				queue = append(queue, to)
			}
		}
	}
	var best dependencyChainPath
	for _, path := range dp {
		if path.weight > best.weight ||
			(path.weight == best.weight && best.weight > 0 && dependencyChainIDsLess(path.units, best.units)) {
			best = path
		}
	}
	if best.weight <= advisory.MaxUnits {
		return candidate{}, false
	}

	chainUnits := make(map[ledger.ItemID]bool, len(best.units))
	for _, id := range best.units {
		chainUnits[id] = true
	}
	deps := dependencyChainQualifyingDeps(in, best.units, chainUnits)
	return candidate{
		candidateKey: candidateKey{
			Kind: KindLongDependencyChain,
			Key:  "project",
		},
		Project: in.Project.ID,
		Tell:    []rules.Role{rules.RoleOwner},
		Basis:   dependencyChainBasis(x, best.units, deps),
		Text:    dependencyChainText(in, x, advisory, best.units, deps),
	}, true
}

func dependencyChainSCC(ids []ledger.ItemID, adj map[ledger.ItemID][]ledger.ItemID) ([][]ledger.ItemID, map[ledger.ItemID]int) {
	reverse := make(map[ledger.ItemID][]ledger.ItemID, len(ids))
	for _, id := range ids {
		for _, on := range adj[id] {
			reverse[on] = append(reverse[on], id)
		}
	}
	for id := range reverse {
		prevs := reverse[id]
		sort.Slice(prevs, func(i, j int) bool { return prevs[i] < prevs[j] })
	}

	type dfsFrame struct {
		id   ledger.ItemID
		next int
	}
	visited := make(map[ledger.ItemID]bool, len(ids))
	order := make([]ledger.ItemID, 0, len(ids))
	for _, start := range ids {
		if visited[start] {
			continue
		}
		visited[start] = true
		stack := []dfsFrame{{id: start}}
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			targets := adj[top.id]
			if top.next < len(targets) {
				neighbor := targets[top.next]
				top.next++
				if !visited[neighbor] {
					visited[neighbor] = true
					stack = append(stack, dfsFrame{id: neighbor})
				}
				continue
			}
			order = append(order, top.id)
			stack = stack[:len(stack)-1]
		}
	}

	compOf := make(map[ledger.ItemID]int, len(ids))
	comps := make([][]ledger.ItemID, 0)
	for index := len(order) - 1; index >= 0; index-- {
		start := order[index]
		if _, seen := compOf[start]; seen {
			continue
		}
		compID := len(comps)
		compOf[start] = compID
		stack := []ledger.ItemID{start}
		members := make([]ledger.ItemID, 0, 1)
		for len(stack) > 0 {
			id := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			members = append(members, id)
			for _, prev := range reverse[id] {
				if _, seen := compOf[prev]; seen {
					continue
				}
				compOf[prev] = compID
				stack = append(stack, prev)
			}
		}
		sort.Slice(members, func(i, j int) bool { return members[i] < members[j] })
		comps = append(comps, members)
	}
	sort.Slice(comps, func(i, j int) bool { return comps[i][0] < comps[j][0] })
	for compID, members := range comps {
		for _, id := range members {
			compOf[id] = compID
		}
	}
	return comps, compOf
}

func dependencyChainCondensation(comps [][]ledger.ItemID, ids []ledger.ItemID, adj map[ledger.ItemID][]ledger.ItemID, compOf map[ledger.ItemID]int) ([][]int, []int) {
	edgeSets := make([]map[int]bool, len(comps))
	for _, id := range ids {
		from := compOf[id]
		for _, on := range adj[id] {
			to := compOf[on]
			if from == to {
				continue
			}
			if edgeSets[from] == nil {
				edgeSets[from] = make(map[int]bool)
			}
			edgeSets[from][to] = true
		}
	}
	compAdj := make([][]int, len(comps))
	indegree := make([]int, len(comps))
	for from, set := range edgeSets {
		if len(set) == 0 {
			continue
		}
		targets := make([]int, 0, len(set))
		for to := range set {
			targets = append(targets, to)
		}
		sort.Ints(targets)
		compAdj[from] = targets
		for _, to := range targets {
			indegree[to]++
		}
	}
	return compAdj, indegree
}

func dependencyChainMergeIDs(left, right []ledger.ItemID) []ledger.ItemID {
	out := make([]ledger.ItemID, 0, len(left)+len(right))
	i, j := 0, 0
	for i < len(left) && j < len(right) {
		switch {
		case left[i] < right[j]:
			out = append(out, left[i])
			i++
		case right[j] < left[i]:
			out = append(out, right[j])
			j++
		default:
			out = append(out, left[i])
			i++
			j++
		}
	}
	out = append(out, left[i:]...)
	out = append(out, right[j:]...)
	return out
}

func dependencyChainIDsLess(left, right []ledger.ItemID) bool {
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	for i := 0; i < limit; i++ {
		if left[i] != right[i] {
			return left[i] < right[i]
		}
	}
	return len(left) < len(right)
}

func dependencyChainQualifyingDeps(in judgeInput, chainIDs []ledger.ItemID, chainUnits map[ledger.ItemID]bool) []dependencyChainDep {
	seen := make(map[dependencyChainDep]bool)
	deps := make([]dependencyChainDep, 0)
	for _, waiter := range chainIDs {
		for _, dep := range in.Deps[waiter] {
			if dep.Met || dep.Blocks != ledger.StepStart || dep.On == 0 || !chainUnits[dep.On] {
				continue
			}
			item := dependencyChainDep{waiter: waiter, on: dep.On, until: dep.Until}
			if seen[item] {
				continue
			}
			seen[item] = true
			deps = append(deps, item)
		}
	}
	sort.Slice(deps, func(i, j int) bool {
		if deps[i].waiter != deps[j].waiter {
			return deps[i].waiter < deps[j].waiter
		}
		if deps[i].on != deps[j].on {
			return deps[i].on < deps[j].on
		}
		return deps[i].until < deps[j].until
	})
	return deps
}

func dependencyChainBasis(x *judgeIndex, chainIDs []ledger.ItemID, deps []dependencyChainDep) string {
	parts := make([]string, 0, len(chainIDs)+len(deps))
	for _, id := range chainIDs {
		parts = append(parts, fmt.Sprintf("unit:%d:%d", id, x.lastEvent(id)))
	}
	for _, dep := range deps {
		parts = append(parts, fmt.Sprintf("dep:%d:%d:%s:start", dep.waiter, dep.on, dep.until))
	}
	return strings.Join(parts, ";")
}

func dependencyChainText(in judgeInput, x *judgeIndex, advisory rules.Advisory, chainIDs []ledger.ItemID, deps []dependencyChainDep) string {
	descriptions := make([]string, len(chainIDs))
	for i, id := range chainIDs {
		descriptions[i] = advisoryDescribe(x, id)
	}
	text := fmt.Sprintf("%s: longest start-dependency chain has %d units (max-units %d): %s",
		in.Project.Name, len(chainIDs), advisory.MaxUnits, strings.Join(descriptions, ", "))
	if len(deps) == 0 {
		return text
	}
	relations := make([]string, len(deps))
	for i, dep := range deps {
		relations[i] = fmt.Sprintf("%s waits for %s (until %s, blocks start)",
			advisoryDescribe(x, dep.waiter), advisoryDescribe(x, dep.on), dep.until)
	}
	return text + "; waiting relations: " + strings.Join(relations, ", ")
}
