package reconcile

import (
	"fmt"
	"slices"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func judgeSameChange(in judgeInput, x *judgeIndex) judgement {
	if in.Rules == nil {
		return judgement{Frozen: []candidateKey{{Kind: KindApprovalContentChanged}}}
	}
	if !judgeSameChangeRulesPresent(in.Rules.Previous) {
		return judgement{}
	}

	var j judgement
	for _, it := range in.Items {
		if it.Ended && !in.Recheck[it.ID] {
			continue
		}
		evs := in.Events[it.ID]
		for i := range evs {
			boarded := evs[i]
			r, ok := judgeSameChangeRule(in.Rules.Previous, boarded.Event, it.Kind)
			if !ok {
				continue
			}
			anchor, ok := judgeSameChangeAnchor(evs, boarded, r.SameChange)
			if !ok {
				continue
			}
			key := candidateKey{
				Kind: KindApprovalContentChanged,
				Key:  fmt.Sprintf("event/%d", boarded.ID),
			}
			boardedChange, boardedOK := in.Changes[boarded.ID]
			anchorChange, anchorOK := in.Changes[anchor.ID]
			if !boardedOK || boardedChange.State == "" || !anchorOK || anchorChange.State == "" {
				j.Frozen = append(j.Frozen, key)
				continue
			}
			if boardedChange.State == ledger.ChangeNoCommits || anchorChange.State == ledger.ChangeNoCommits {
				continue
			}
			if boardedChange.State != ledger.ChangeReady || anchorChange.State != ledger.ChangeReady {
				j.Frozen = append(j.Frozen, key)
				continue
			}
			if boardedChange.Version != anchorChange.Version ||
				boardedChange.Rules != anchorChange.Rules ||
				boardedChange.ObjectFormat != anchorChange.ObjectFormat {
				j.Frozen = append(j.Frozen, key)
				continue
			}
			if boardedChange.Digest == anchorChange.Digest && boardedChange.Files == anchorChange.Files {
				continue
			}
			j.Found = append(j.Found, candidate{
				candidateKey: key,
				Project:      in.Project.ID,
				Item:         it.ID,
				Tell:         append([]rules.Role(nil), r.Tell...),
				Text:         judgeSameChangeText(x, it.ID, boarded, anchor, boardedChange, anchorChange),
			})
		}
	}
	sortJudgement(&j)
	return j
}

func judgeSameChangeRulesPresent(rs []rules.Previous) bool {
	for _, r := range rs {
		if r.SameChange != "" {
			return true
		}
	}
	return false
}

func judgeSameChangeRule(rs []rules.Previous, event ledger.Event, kind ledger.Kind) (rules.Previous, bool) {
	idx, ok := judgeOrderMatchRule(rs, event, kind)
	if !ok || rs[idx].SameChange == "" {
		return rules.Previous{}, false
	}
	return rs[idx], true
}

func judgeSameChangeAnchor(events []ledger.EventRecord, boarded ledger.EventRecord, anchorEvent ledger.Event) (ledger.EventRecord, bool) {
	startID, hasStart := judgeSameChangeLifecycleStart(events, boarded.ID)
	var anchor ledger.EventRecord
	found := false
	for _, e := range events {
		if e.ID >= boarded.ID || e.Event != anchorEvent {
			continue
		}
		if hasStart && e.ID <= startID {
			continue
		}
		if !found || e.ID > anchor.ID {
			anchor = e
			found = true
		}
	}
	return anchor, found
}

func judgeSameChangeLifecycleStart(events []ledger.EventRecord, boarded ledger.EventID) (ledger.EventID, bool) {
	var start ledger.EventID
	found := false
	for _, e := range events {
		if e.ID >= boarded || (e.Event != ledger.EventCreated && e.Event != ledger.EventReopened) {
			continue
		}
		if !found || e.ID > start {
			start = e.ID
			found = true
		}
	}
	return start, found
}

func judgeSameChangeNeededEvents(in judgeInput) []ledger.EventID {
	if in.Rules == nil || !judgeSameChangeRulesPresent(in.Rules.Previous) {
		return nil
	}
	seen := make(map[ledger.EventID]bool)
	var ids []ledger.EventID
	add := func(id ledger.EventID) {
		if id == 0 || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, it := range in.Items {
		if it.Ended && !in.Recheck[it.ID] {
			continue
		}
		evs := in.Events[it.ID]
		for _, boarded := range evs {
			r, ok := judgeSameChangeRule(in.Rules.Previous, boarded.Event, it.Kind)
			if !ok {
				continue
			}
			anchor, ok := judgeSameChangeAnchor(evs, boarded, r.SameChange)
			if !ok {
				continue
			}
			add(boarded.ID)
			add(anchor.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

func judgeSameChangeText(x *judgeIndex, item ledger.ItemID, boarded, anchor ledger.EventRecord, boardedChange, anchorChange ledger.Change) string {
	desc := x.describe(item)
	if desc == "" {
		desc = fmt.Sprintf("unit %d", item)
	}
	return fmt.Sprintf("%s: boarded event %d commit %s base %s digest %s (%d files) differs from %s event %d commit %s base %s digest %s (%d files)",
		desc,
		boarded.ID, boardedChange.Tip, boardedChange.Base, boardedChange.Digest, boardedChange.Files,
		judgeEventMoment(anchor.Event), anchor.ID, anchorChange.Tip, anchorChange.Base, anchorChange.Digest, anchorChange.Files)
}
