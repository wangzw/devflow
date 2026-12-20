package reconcile

import (
	"fmt"
	"sort"
	"strings"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func judgeOrder(in judgeInput, x *judgeIndex) judgement {
	if in.Rules == nil {
		return judgement{Frozen: []candidateKey{
			{Kind: KindPreviousMismatch},
			{Kind: KindCommitMismatch},
			{Kind: KindConditionUnmet},
			{Kind: KindApprovalContentChanged},
		}}
	}

	var found []candidate
	for _, it := range in.Items {
		if it.Ended && !in.Recheck[it.ID] {
			continue
		}
		evs := in.Events[it.ID]
		if len(evs) == 0 {
			continue
		}
		targets := judgeOrderConditionTargets(evs, in.Rules.Previous)
		var prev *ledger.EventRecord
		for i := range evs {
			e := &evs[i]
			if !e.ChangesStatus {
				continue
			}
			if e.Event != ledger.EventCreated {
				if ri, ok := judgeOrderMatchRule(in.Rules.Previous, e.Event, it.Kind); ok {
					found = append(found, judgeOrderEventCandidates(in, x, it, e, prev, in.Rules.Previous[ri], targets[ri])...)
				}
			}
			prev = e
		}
	}
	return judgement{Found: found}
}

type judgeOrderConditionTarget struct {
	event ledger.EventRecord
	ok    bool
}

func judgeOrderConditionTargets(evs []ledger.EventRecord, rs []rules.Previous) []judgeOrderConditionTarget {
	targets := make([]judgeOrderConditionTarget, len(rs))
	for i, r := range rs {
		if r.Require == "" {
			continue
		}
		targets[i].event, targets[i].ok = judgeOrderLatestConditionEvent(evs, r)
	}
	return targets
}

func judgeOrderLatestConditionEvent(evs []ledger.EventRecord, r rules.Previous) (ledger.EventRecord, bool) {
	switch r.Require {
	case rules.DependenciesMet, rules.BoardDependenciesMet, rules.ChildrenEnded:
	default:
		return ledger.EventRecord{}, false
	}
	for i := len(evs) - 1; i >= 0; i-- {
		e := evs[i]
		switch r.Require {
		case rules.DependenciesMet:
			if e.Event == r.Event {
				return e, true
			}
		case rules.BoardDependenciesMet:
			if e.Event == ledger.EventUnboarded {
				return ledger.EventRecord{}, false
			}
			if e.Event == r.Event {
				return e, true
			}
		case rules.ChildrenEnded:
			if e.Event == ledger.EventReopened {
				return ledger.EventRecord{}, false
			}
			if e.Event == r.Event {
				return e, true
			}
		}
	}
	return ledger.EventRecord{}, false
}

func judgeOrderEventCondition(e ledger.EventRecord, require string) *bool {
	switch require {
	case rules.DependenciesMet:
		return e.StartMet
	case rules.BoardDependenciesMet:
		return e.BoardMet
	case rules.ChildrenEnded:
		return e.ChildrenEnded
	default:
		return nil
	}
}

func judgeOrderMatchRule(rs []rules.Previous, event ledger.Event, kind ledger.Kind) (int, bool) {
	for i, r := range rs {
		if r.Event != event {
			continue
		}
		if r.Kind != "" && r.Kind != kind {
			continue
		}
		if event.AppliesTo(kind) {
			return i, true
		}
	}
	return 0, false
}

func judgeOrderEventCandidates(in judgeInput, x *judgeIndex, it ledger.Item, e, prev *ledger.EventRecord, r rules.Previous, target judgeOrderConditionTarget) []candidate {
	var found []candidate
	newCandidate := func(kind Kind, text string) candidate {
		return candidate{
			candidateKey: candidateKey{Kind: kind, Key: fmt.Sprintf("event/%d", e.ID)},
			Project:      in.Project.ID,
			Item:         it.ID,
			Tell:         append([]rules.Role(nil), r.Tell...),
			Text:         text,
		}
	}
	desc := x.describe(it.ID)

	prevAllowed := false
	if len(r.Previous) > 0 && prev != nil {
		for _, pe := range r.Previous {
			if pe == prev.Event {
				prevAllowed = true
				break
			}
		}
		if !prevAllowed {
			allowed := make([]string, len(r.Previous))
			for i, pe := range r.Previous {
				allowed[i] = judgeEventMoment(pe)
			}
			text := fmt.Sprintf("%s: this event is %s, the previous event is %s, and the rule allows the previous event to be %s",
				desc, judgeEventMoment(e.Event), judgeEventMoment(prev.Event), strings.Join(allowed, ", "))
			found = append(found, newCandidate(KindPreviousMismatch, text))
		}
	}

	if r.SameCommit && prevAllowed && prev != nil {
		if !judgeOrderSameCommit(e.Commit, prev.Commit) {
			found = append(found, newCandidate(KindCommitMismatch, judgeOrderCommitMismatchText(desc, *e, *prev)))
		}
	}

	if r.Require != "" && target.ok && target.event.ID == e.ID {
		if cond := judgeOrderEventCondition(target.event, r.Require); cond != nil && !*cond {
			if text, ok := judgeOrderConditionUnmetText(in, x, it, *e, r.Require); ok {
				found = append(found, newCandidate(KindConditionUnmet, text))
			}
		}
	}
	return found
}

func judgeOrderSameCommit(a, b string) bool {
	if a == "" && b == "" {
		return true
	}
	return ledger.SameCommit(a, b)
}

func judgeOrderShortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

func judgeOrderCommitMismatchText(desc string, e, prev ledger.EventRecord) string {
	switch {
	case e.Commit == "":
		return fmt.Sprintf("%s: different commit; this event is %s with no commit, the previous event is %s with commit %s",
			desc, judgeEventMoment(e.Event), judgeEventMoment(prev.Event), judgeOrderShortCommit(prev.Commit))
	case prev.Commit == "":
		return fmt.Sprintf("%s: different commit; this event is %s with commit %s, the previous event is %s with no commit",
			desc, judgeEventMoment(e.Event), judgeOrderShortCommit(e.Commit), judgeEventMoment(prev.Event))
	default:
		return fmt.Sprintf("%s: different commit; this event is %s with commit %s, the previous event is %s with commit %s",
			desc, judgeEventMoment(e.Event), judgeOrderShortCommit(e.Commit), judgeEventMoment(prev.Event), judgeOrderShortCommit(prev.Commit))
	}
}

func judgeOrderConditionUnmetText(in judgeInput, x *judgeIndex, it ledger.Item, e ledger.EventRecord, require string) (string, bool) {
	desc := x.describe(it.ID)
	switch require {
	case rules.DependenciesMet, rules.BoardDependenciesMet:
		step := ledger.StepStart
		phrase := "dependencies blocking start are not all satisfied"
		if require == rules.BoardDependenciesMet {
			step = ledger.StepBoard
			phrase = "dependencies blocking boarding are not all satisfied"
		}
		unmet := judgeOrderUnmetDependencies(in.Deps[it.ID], step)
		if len(unmet) == 0 {
			return "", false
		}
		parts := make([]string, len(unmet))
		for i, d := range unmet {
			parts[i] = fmt.Sprintf("%s: %s", x.describe(d.On), judgeEventMoment(d.Until))
		}
		return fmt.Sprintf("%s: at %s the condition %s is not met; %s: %s",
			desc, judgeEventMoment(e.Event), require, phrase, strings.Join(parts, ", ")), true
	case rules.ChildrenEnded:
		var unfinished []string
		for _, c := range x.children(it.ID) {
			if !x.ended(c.ID) {
				unfinished = append(unfinished, x.describe(c.ID))
			}
		}
		if len(unfinished) == 0 {
			return "", false
		}
		return fmt.Sprintf("%s: at %s the condition %s is not met; not all units of the task have ended: %s",
			desc, judgeEventMoment(e.Event), require, strings.Join(unfinished, ", ")), true
	default:
		return "", false
	}
}

func judgeOrderUnmetDependencies(deps []ledger.Dependency, step ledger.Step) []ledger.Dependency {
	var out []ledger.Dependency
	for _, d := range deps {
		if d.Blocks == step && !d.Met {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].On != out[j].On {
			return out[i].On < out[j].On
		}
		if out[i].Until != out[j].Until {
			return out[i].Until < out[j].Until
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}
