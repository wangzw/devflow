package reconcile

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

// unitStartTimelineInterval is a left-closed, right-open interval of a unit's
// current lifecycle with whether all active work items were blocked from
// starting and the unit's status during the interval.
type unitStartTimelineInterval struct {
	From       time.Time
	To         time.Time
	Blocked    bool
	UnitStatus ledger.Event
}

type unitStartSpan struct {
	from time.Time
	to   time.Time
}

type unitStartTimelineWork struct {
	events   []ledger.EventRecord
	changed  []bool
	startIdx int
	spans    []unitStartSpan
}

func judgeUnitStartDependencyGap(in judgeInput, x *judgeIndex) []candidate {
	var out []candidate
	for _, it := range in.Items {
		if it.Kind != ledger.KindUnit || x.ended(it.ID) {
			continue
		}
		unitEvents := in.Events[it.ID]
		_, unitStart, ok := unitStartLifecycleIndex(unitEvents)
		if !ok {
			continue
		}
		if !unitStartAnomalyStatus(in, x, it, unitStart) {
			continue
		}
		if unitStartHasUnmetStartDep(in.Deps[it.ID]) {
			continue
		}
		active := unitStartActiveWorkItems(in, x, it.ID, unitStart)
		if len(active) == 0 {
			continue
		}
		if !unitStartAllBlocked(in, active) {
			continue
		}
		out = append(out, unitStartGapCandidate(in, x, it, active))
	}
	return out
}

func unitStartAnomalyStatus(in judgeInput, x *judgeIndex, unit ledger.Item, unitStart ledger.EventRecord) bool {
	switch unit.Status {
	case ledger.EventDispatched, ledger.EventReturned:
		return true
	case ledger.EventStarted:
		return !unitStartChildWorkItemStarted(in, x, unit.ID, unitStart)
	default:
		return false
	}
}

func unitStartChildWorkItemStarted(in judgeInput, x *judgeIndex, unitID ledger.ItemID, unitStart ledger.EventRecord) bool {
	for _, child := range x.children(unitID) {
		if child.Kind != ledger.KindWorkItem {
			continue
		}
		evs := in.Events[child.ID]
		_, wiStart, ok := unitStartLifecycleIndex(evs)
		if !ok || unitStartEventBefore(wiStart, unitStart) {
			continue
		}
		for i := 0; i < len(evs); i++ {
			if evs[i].Event != ledger.EventStarted {
				continue
			}
			if !unitStartEventBefore(evs[i], unitStart) {
				return true
			}
		}
	}
	return false
}

func unitStartActiveWorkItems(in judgeInput, x *judgeIndex, unitID ledger.ItemID, unitStart ledger.EventRecord) []ledger.Item {
	var out []ledger.Item
	for _, child := range x.children(unitID) {
		if child.Kind != ledger.KindWorkItem {
			continue
		}
		evs := in.Events[child.ID]
		_, wiStart, ok := unitStartLifecycleIndex(evs)
		if !ok || unitStartEventBefore(wiStart, unitStart) {
			continue
		}
		if child.Status == ledger.EventWithdrawn || x.ended(child.ID) {
			continue
		}
		out = append(out, child)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func unitStartHasUnmetStartDep(deps []ledger.Dependency) bool {
	for _, d := range deps {
		if d.Blocks == ledger.StepStart && !d.Met {
			return true
		}
	}
	return false
}

func unitStartAllBlocked(in judgeInput, active []ledger.Item) bool {
	for _, wi := range active {
		if wi.Status != ledger.EventCreated && wi.Status != ledger.EventReopened {
			return false
		}
		if !unitStartHasUnmetStartDep(in.Deps[wi.ID]) {
			return false
		}
	}
	return len(active) > 0
}

func unitStartUnmetStartDeps(deps []ledger.Dependency) []ledger.Dependency {
	var out []ledger.Dependency
	for _, d := range deps {
		if d.Blocks == ledger.StepStart && !d.Met {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].On != out[j].On {
			return out[i].On < out[j].On
		}
		return out[i].Until < out[j].Until
	})
	return out
}

func unitStartGapCandidate(in judgeInput, x *judgeIndex, unit ledger.Item, active []ledger.Item) candidate {
	parts := []string{fmt.Sprintf("u:%d", x.lastEvent(unit.ID))}
	ids := make([]string, 0, len(active))
	for _, wi := range active {
		parts = append(parts, fmt.Sprintf("w:%d:%d", wi.ID, x.lastEvent(wi.ID)))
		ids = append(ids, fmt.Sprintf("%d", wi.ID))
	}
	for _, wi := range active {
		for _, d := range unitStartUnmetStartDeps(in.Deps[wi.ID]) {
			part := fmt.Sprintf("dep:%d:%d:%s:%d", wi.ID, d.On, d.Until, x.lastEvent(d.On))
			if on, ok := x.item(d.On); ok && on.Kind == ledger.KindWorkItem {
				part += fmt.Sprintf(":unit:%d", x.lastEvent(on.Parent))
			}
			parts = append(parts, part)
		}
	}
	desc := x.describe(unit.ID)
	if desc == "" {
		desc = fmt.Sprintf("Unit %d", unit.ID)
	}
	text := fmt.Sprintf("%s: no unmet start dependency; all %d active work items have unmet start dependencies (%s)",
		desc, len(active), strings.Join(ids, ", "))
	return candidate{
		candidateKey: candidateKey{
			Kind: KindUnitStartDependencyGap,
			Key:  fmt.Sprintf("item/%d", unit.ID),
		},
		Project: in.Project.ID,
		Item:    unit.ID,
		Tell:    []rules.Role{rules.RoleOwner},
		Basis:   strings.Join(parts, ";"),
		Text:    text,
	}
}

// unitStartTimeline partitions a unit's current lifecycle into left-closed,
// right-open intervals that report P(t) and the unit's status.
func unitStartTimeline(in judgeInput, unitID ledger.ItemID) []unitStartTimelineInterval {
	unit, ok := unitStartItem(in, unitID)
	if !ok || unit.Kind != ledger.KindUnit {
		return nil
	}
	now := in.Now
	unitEvents := in.Events[unitID]
	unitStartIdx, unitStart, ok := unitStartLifecycleIndex(unitEvents)
	if !ok || unitStart.At.After(now) {
		return nil
	}
	unitChanged := unitStartStatusChanges(unitEvents)

	works := unitStartTimelineWorks(in, unitID, unitStart, now)
	times := []time.Time{unitStart.At, now}
	for i := unitStartIdx; i < len(unitEvents); i++ {
		if !unitChanged[i] {
			continue
		}
		at := unitEvents[i].At
		if at.Before(unitStart.At) || at.After(now) {
			continue
		}
		times = append(times, at)
	}
	for _, w := range works {
		for i := w.startIdx; i < len(w.events); i++ {
			if !w.changed[i] {
				continue
			}
			at := w.events[i].At
			if at.Before(unitStart.At) || at.After(now) {
				continue
			}
			times = append(times, at)
		}
		for _, sp := range w.spans {
			times = append(times, sp.from, sp.to)
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	unique := times[:0]
	for _, at := range times {
		if len(unique) > 0 && unique[len(unique)-1].Equal(at) {
			continue
		}
		unique = append(unique, at)
	}
	if len(unique) < 2 {
		return nil
	}
	out := make([]unitStartTimelineInterval, 0, len(unique)-1)
	for i := 0; i+1 < len(unique); i++ {
		from, to := unique[i], unique[i+1]
		if !from.Before(to) {
			continue
		}
		out = append(out, unitStartTimelineInterval{
			From:       from,
			To:         to,
			Blocked:    unitStartBlockedAt(works, from),
			UnitStatus: unitStartStatusAt(unitEvents, unitStartIdx, unitChanged, from),
		})
	}
	return out
}

func unitStartItem(in judgeInput, id ledger.ItemID) (ledger.Item, bool) {
	for _, it := range in.Items {
		if it.ID == id {
			return it, true
		}
	}
	return ledger.Item{}, false
}

func unitStartTimelineWorks(in judgeInput, unitID ledger.ItemID, unitStart ledger.EventRecord, now time.Time) []unitStartTimelineWork {
	var out []unitStartTimelineWork
	for _, child := range in.Items {
		if child.Parent != unitID || child.Kind != ledger.KindWorkItem {
			continue
		}
		evs := in.Events[child.ID]
		wiStartIdx, wiStart, ok := unitStartLifecycleIndex(evs)
		if !ok || unitStartEventBefore(wiStart, unitStart) {
			continue
		}
		changed := unitStartStatusChanges(evs)
		end := now
		for i := len(evs) - 1; i >= wiStartIdx; i-- {
			if !changed[i] || !unitStartEnded(evs[i].Event) {
				continue
			}
			end = evs[i].At
			if end.After(now) {
				end = now
			}
			break
		}
		var spans []unitStartSpan
		for _, s := range in.Blocked[child.ID][ledger.StepStart] {
			from := s.From
			if from.Before(wiStart.At) {
				from = wiStart.At
			}
			to := s.To
			if to.IsZero() || to.After(end) {
				to = end
			}
			if to.After(now) {
				to = now
			}
			if to.After(from) {
				spans = append(spans, unitStartSpan{from: from, to: to})
			}
		}
		out = append(out, unitStartTimelineWork{
			events:   evs,
			changed:  changed,
			startIdx: wiStartIdx,
			spans:    spans,
		})
	}
	return out
}

func unitStartBlockedAt(works []unitStartTimelineWork, at time.Time) bool {
	active := 0
	for _, w := range works {
		status := unitStartWorkStatusAt(w, at)
		if status == "" || unitStartEnded(status) {
			continue
		}
		active++
		if status != ledger.EventCreated && status != ledger.EventReopened {
			return false
		}
		if !unitStartSpanCovers(w.spans, at) {
			return false
		}
	}
	return active > 0
}

func unitStartWorkStatusAt(w unitStartTimelineWork, at time.Time) ledger.Event {
	var status ledger.Event
	for i := w.startIdx; i < len(w.events); i++ {
		if w.events[i].At.After(at) {
			continue
		}
		if w.changed[i] {
			status = w.events[i].Event
		}
	}
	return status
}

func unitStartSpanCovers(spans []unitStartSpan, at time.Time) bool {
	for _, sp := range spans {
		if !at.Before(sp.from) && at.Before(sp.to) {
			return true
		}
	}
	return false
}

func unitStartStatusAt(evs []ledger.EventRecord, startIdx int, changed []bool, at time.Time) ledger.Event {
	var status ledger.Event
	for i := startIdx; i < len(evs); i++ {
		if evs[i].At.After(at) {
			continue
		}
		if changed[i] {
			status = evs[i].Event
		}
	}
	return status
}

func unitStartLifecycleIndex(evs []ledger.EventRecord) (int, ledger.EventRecord, bool) {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Event == ledger.EventCreated || evs[i].Event == ledger.EventReopened {
			return i, evs[i], true
		}
	}
	return -1, ledger.EventRecord{}, false
}

func unitStartEventBefore(a, b ledger.EventRecord) bool {
	if !a.At.Equal(b.At) {
		return a.At.Before(b.At)
	}
	return a.ID < b.ID
}

func unitStartStatusChanges(evs []ledger.EventRecord) []bool {
	changed := make([]bool, len(evs))
	dispatched := false
	for i, e := range evs {
		switch e.Event {
		case ledger.EventReplanned:
			changed[i] = false
		case ledger.EventDispatched:
			changed[i] = !dispatched
		default:
			changed[i] = true
		}
		switch e.Event {
		case ledger.EventCreated, ledger.EventReopened:
			dispatched = false
		case ledger.EventDispatched:
			dispatched = true
		}
	}
	return changed
}

func unitStartEnded(e ledger.Event) bool {
	switch e {
	case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
		return true
	default:
		return false
	}
}
