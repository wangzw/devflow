package reconcile

import (
	"fmt"
	"sort"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func judgeFlow(in judgeInput) judgement {
	x := newJudgeIndex(in)

	var found []candidate
	found = append(found, flowDependencyNeverMet(in, x)...)
	found = append(found, judgeUnitStartDependencyGap(in, x)...)
	found = append(found, judgeUnitOpenWorkItems(in, x)...)

	timing := judgeTiming(in, x)
	found = append(found, timing.Found...)

	order := judgeOrder(in, x)
	found = append(found, order.Found...)

	content := judgeContent(in)
	found = append(found, content.Found...)

	change := judgeSameChange(in, x)
	found = append(found, change.Found...)

	waits := judgeWaits(in, x)
	found = append(found, waits.Found...)

	limits := judgeLimits(in, x)
	found = append(found, limits.Found...)

	advisories := judgeAdvisories(in, x)
	found = append(found, advisories.Found...)

	var frozen []candidateKey
	frozen = append(frozen, timing.Frozen...)
	frozen = append(frozen, order.Frozen...)
	frozen = append(frozen, content.Frozen...)
	frozen = append(frozen, waits.Frozen...)
	frozen = append(frozen, limits.Frozen...)
	frozen = append(frozen, change.Frozen...)
	frozen = append(frozen, advisories.Frozen...)

	flowSortCandidates(found)
	frozen = flowSortKeys(frozen)
	return judgement{Found: found, Frozen: frozen}
}

func flowDependencyNeverMet(in judgeInput, x *judgeIndex) []candidate {
	var out []candidate
	for _, it := range in.Items {
		if x.ended(it.ID) {
			continue
		}
		for _, d := range in.Deps[it.ID] {
			if !d.NeverMet {
				continue
			}
			out = append(out, candidate{
				candidateKey: candidateKey{
					Kind: KindDependencyNeverMet,
					Key:  flowDependencyKey(it.ID, d),
				},
				Project: in.Project.ID,
				Item:    it.ID,
				Tell:    []rules.Role{rules.RoleOwner},
				Basis:   flowDependencyBasis(x, it.ID, d),
				Text:    flowDependencyText(x, it, d),
			})
		}
	}
	return out
}

func flowDependencyKey(waiter ledger.ItemID, d ledger.Dependency) string {
	return fmt.Sprintf("item/%d/%d/%s/%s", waiter, d.On, d.Until, d.Blocks)
}

func flowDependencyBasis(x *judgeIndex, waiter ledger.ItemID, d ledger.Dependency) string {
	basis := fmt.Sprintf("waiter:%d;on:%d", x.lastEvent(waiter), x.lastEvent(d.On))
	if on, ok := x.item(d.On); ok && on.Kind == ledger.KindWorkItem {
		basis += fmt.Sprintf(";unit:%d", x.lastEvent(on.Parent))
	}
	return basis
}

func flowDependencyText(x *judgeIndex, waiter ledger.Item, d ledger.Dependency) string {
	waiterDesc := x.describe(waiter.ID)
	onDesc := x.describe(d.On)
	if onDesc == "" {
		onDesc = fmt.Sprintf("item %d", d.On)
	}
	return fmt.Sprintf("%s waits for %s to become %s: %s",
		waiterDesc, onDesc, judgeEventMoment(d.Until), flowDependencyReason(x, d))
}

func flowDependencyReason(x *judgeIndex, d ledger.Dependency) string {
	on, ok := x.item(d.On)
	if !ok {
		return fmt.Sprintf("the dependency target has ended without reaching %s", judgeEventMoment(d.Until))
	}
	until, undo, undone := flowDependencyUndo(x, d.On, d.Until)
	if on.Kind == ledger.KindWorkItem && !on.Ended && x.ended(on.ID) {
		if undone {
			return flowWorkItemUndoText(x, on, until, undo)
		}
		unit, unitOK := x.item(on.Parent)
		if !unitOK {
			return fmt.Sprintf("the work item never recorded %s and its unit has ended", judgeEventMoment(d.Until))
		}
		unitDesc := x.describe(unit.ID)
		if unit.Status != "" {
			return fmt.Sprintf("the work item never recorded %s and its %s has ended with status %s",
				judgeEventMoment(d.Until), unitDesc, unit.Status.Label())
		}
		return fmt.Sprintf("the work item never recorded %s and its %s has ended", judgeEventMoment(d.Until), unitDesc)
	}
	if on.Ended {
		if undone {
			if on.Status != "" {
				return fmt.Sprintf("the dependency target reached %s, then was undone by %s; status is %s",
					judgeEventMoment(until.Event), flowUndoLabel(undo.Event), on.Status.Label())
			}
			return fmt.Sprintf("the dependency target reached %s, then was undone by %s",
				judgeEventMoment(until.Event), flowUndoLabel(undo.Event))
		}
		if on.Status == ledger.EventWithdrawn {
			return "the dependency target was withdrawn"
		}
		if on.Status != "" {
			return fmt.Sprintf("the dependency target ended without reaching %s; status is %s", judgeEventMoment(d.Until), on.Status.Label())
		}
		return fmt.Sprintf("the dependency target ended without reaching %s", judgeEventMoment(d.Until))
	}
	if undone {
		return fmt.Sprintf("the dependency target reached %s, then was undone by %s",
			judgeEventMoment(until.Event), flowUndoLabel(undo.Event))
	}
	return fmt.Sprintf("the dependency target has ended without reaching %s", judgeEventMoment(d.Until))
}

func flowWorkItemUndoText(x *judgeIndex, on ledger.Item, until, undo ledger.EventRecord) string {
	reason := fmt.Sprintf("the work item reached %s, then was undone by %s",
		judgeEventMoment(until.Event), flowUndoLabel(undo.Event))
	unit, unitOK := x.item(on.Parent)
	if !unitOK {
		return reason + ", and its unit has ended"
	}
	unitDesc := x.describe(unit.ID)
	if unit.Status != "" {
		return fmt.Sprintf("%s; its %s has ended with status %s", reason, unitDesc, unit.Status.Label())
	}
	return fmt.Sprintf("%s; its %s has ended", reason, unitDesc)
}

func flowDependencyUndo(x *judgeIndex, on ledger.ItemID, until ledger.Event) (ledger.EventRecord, ledger.EventRecord, bool) {
	evs := x.in.Events[on]
	untilIdx := -1
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Event == until || (until == ledger.EventBoarded && evs[i].Event == ledger.EventLanded) {
			untilIdx = i
			break
		}
	}
	if untilIdx < 0 {
		return ledger.EventRecord{}, ledger.EventRecord{}, false
	}
	for _, e := range evs[untilIdx+1:] {
		switch e.Event {
		case ledger.EventReturned, ledger.EventStarted, ledger.EventWithdrawn, ledger.EventReopened:
			return evs[untilIdx], e, true
		case ledger.EventUnboarded:
			if until == ledger.EventBoarded {
				return evs[untilIdx], e, true
			}
		}
	}
	return ledger.EventRecord{}, ledger.EventRecord{}, false
}

func flowUndoLabel(e ledger.Event) string {
	switch e {
	case ledger.EventReturned:
		return "return"
	case ledger.EventStarted:
		return "restart"
	case ledger.EventWithdrawn:
		return "withdrawal"
	case ledger.EventReopened:
		return "reopen"
	case ledger.EventUnboarded:
		return "unboarding"
	default:
		return judgeEventMoment(e)
	}
}

func flowSortCandidates(cs []candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].Kind != cs[j].Kind {
			return cs[i].Kind < cs[j].Kind
		}
		return cs[i].Key < cs[j].Key
	})
}

func flowSortKeys(ks []candidateKey) []candidateKey {
	sort.SliceStable(ks, func(i, j int) bool {
		if ks[i].Kind != ks[j].Kind {
			return ks[i].Kind < ks[j].Kind
		}
		return ks[i].Key < ks[j].Key
	})
	if len(ks) < 2 {
		return ks
	}
	out := ks[:1]
	for _, k := range ks[1:] {
		if k != out[len(out)-1] {
			out = append(out, k)
		}
	}
	return out
}
