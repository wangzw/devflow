package reconcile

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type commitSubmitState struct {
	commit    string
	at        time.Time
	checkTime bool
	label     string
}

type commitSubmitCheck struct {
	unit       ledger.Item
	base       string
	label      string
	targetHead string
	places     []external.Place
}

type commitLandedCheck struct {
	unit   ledger.Item
	commit string
}

func judgeCommits(in judgeInput, x *judgeIndex) judgement {
	var j judgement
	remoteReadable := x.readable(external.SourceRemote)
	cloneReadable := x.readable(external.SourceClone)

	if !remoteReadable || !cloneReadable {
		j.Frozen = append(j.Frozen, candidateKey{Kind: KindCommitsAfterSubmit})
	} else {
		for _, c := range commitSubmitChecks(in) {
			frozen, cand, found := judgeSubmitCheck(in, x, c)
			switch {
			case frozen:
				j.Frozen = append(j.Frozen, candidateKey{
					Kind: KindCommitsAfterSubmit,
					Key:  fmt.Sprintf("item/%d", c.unit.ID),
				})
			case found:
				j.Found = append(j.Found, cand)
			}
		}
	}

	if !remoteReadable {
		j.Frozen = append(j.Frozen,
			candidateKey{Kind: KindLandedCommitMissing},
			candidateKey{Kind: KindTargetCommitUnrecorded},
		)
	} else {
		for _, c := range commitLandedChecks(in) {
			frozen, cand, found := judgeLandedCheck(in, x, c)
			switch {
			case frozen:
				j.Frozen = append(j.Frozen, candidateKey{
					Kind: KindLandedCommitMissing,
					Key:  fmt.Sprintf("item/%d", c.unit.ID),
				})
			case found:
				j.Found = append(j.Found, cand)
			}
		}
		j.Found = append(j.Found, judgeTargetCommits(in)...)
	}

	sortJudgement(&j)
	return j
}

func judgeSubmitCheck(in judgeInput, x *judgeIndex, c commitSubmitCheck) (bool, candidate, bool) {
	var newPlaces []external.Place
	for _, p := range c.places {
		baseReach, ok := in.Reach[reachKey{From: c.base, Commit: p.Commit}]
		if !ok {
			return true, candidate{}, false
		}
		if c.targetHead == "" {
			if !baseReach {
				return true, candidate{}, false
			}
			continue
		}
		targetReach, ok := in.Reach[reachKey{From: c.targetHead, Commit: p.Commit}]
		if !ok {
			return true, candidate{}, false
		}
		if !baseReach && !targetReach {
			newPlaces = append(newPlaces, p)
		}
	}
	if len(newPlaces) == 0 {
		return false, candidate{}, false
	}

	sort.Slice(newPlaces, func(i, j int) bool {
		li, lj := commitPlaceLabel(newPlaces[i]), commitPlaceLabel(newPlaces[j])
		if li != lj {
			return li < lj
		}
		return newPlaces[i].Commit < newPlaces[j].Commit
	})

	tipSet := make(map[string]struct{}, len(newPlaces))
	for _, p := range newPlaces {
		tipSet[p.Commit] = struct{}{}
	}
	tips := make([]string, 0, len(tipSet))
	for tip := range tipSet {
		tips = append(tips, tip)
	}
	sort.Strings(tips)

	parts := make([]string, 0, len(newPlaces))
	for _, p := range newPlaces {
		parts = append(parts, commitPlaceLabel(p)+" "+commitShort(p.Commit))
	}
	text := fmt.Sprintf("%s: new commits after the %s commit %s: %s",
		x.describe(c.unit.ID), c.label, commitShort(c.base), strings.Join(parts, ", "))

	cand := candidate{
		candidateKey: candidateKey{
			Kind: KindCommitsAfterSubmit,
			Key:  fmt.Sprintf("item/%d", c.unit.ID),
		},
		Project: in.Project.ID,
		Item:    c.unit.ID,
		Tell:    []rules.Role{rules.RoleOwner, rules.RoleAssignee},
		Basis:   fmt.Sprintf("event:%d", x.lastEvent(c.unit.ID)),
		Tips:    tips,
		Text:    text,
		Sources: []external.Source{external.SourceRemote, external.SourceClone},
		Grace:   true,
	}
	return false, cand, true
}

func judgeLandedCheck(in judgeInput, x *judgeIndex, c commitLandedCheck) (bool, candidate, bool) {
	targetHead := in.Facts.TargetHead
	if targetHead == "" {
		return true, candidate{}, false
	}
	reachable, ok := in.Reach[reachKey{From: targetHead, Commit: c.commit}]
	if !ok {
		return true, candidate{}, false
	}
	if reachable {
		return false, candidate{}, false
	}
	text := fmt.Sprintf("%s: recorded commit %s is not on the target branch", x.describe(c.unit.ID), commitShort(c.commit))
	cand := candidate{
		candidateKey: candidateKey{
			Kind: KindLandedCommitMissing,
			Key:  fmt.Sprintf("item/%d", c.unit.ID),
		},
		Project: in.Project.ID,
		Item:    c.unit.ID,
		Tell:    []rules.Role{rules.RoleOwner, rules.RoleAssignee},
		Basis:   fmt.Sprintf("event:%d", x.lastEvent(c.unit.ID)),
		Text:    text,
		Sources: []external.Source{external.SourceRemote},
		Grace:   true,
	}
	return false, cand, true
}

func judgeTargetCommits(in judgeInput) []candidate {
	var out []candidate
	seen := make(map[string]struct{}, len(in.Target))
	for _, tc := range in.Target {
		if tc.Commit == "" {
			continue
		}
		if _, ok := seen[tc.Commit]; ok {
			continue
		}
		seen[tc.Commit] = struct{}{}
		if unit, ok := in.UnitOf[tc.Commit]; ok && unit != 0 {
			continue
		}
		text := fmt.Sprintf("commit %s on the target branch (%s, %s) does not belong to any registered segment",
			commitShort(tc.Commit), tc.Subject, tc.Author)
		out = append(out, candidate{
			candidateKey: candidateKey{
				Kind: KindTargetCommitUnrecorded,
				Key:  "commit/" + tc.Commit,
			},
			Project: in.Project.ID,
			Tell:    []rules.Role{rules.RoleOwner},
			Text:    text,
			Sources: []external.Source{external.SourceRemote},
			Grace:   true,
		})
	}
	return out
}

func commitSubmitChecks(in judgeInput) []commitSubmitCheck {
	var out []commitSubmitCheck
	targetHead := in.Facts.TargetHead
	for _, it := range in.Items {
		if it.Kind != ledger.KindUnit || it.Branch == "" {
			continue
		}
		st, ok := commitSubmitStateOf(in.Events[it.ID], it.Status)
		if !ok {
			continue
		}
		var places []external.Place
		for _, b := range in.Facts.Branches {
			if b.Name != it.Branch {
				continue
			}
			for _, p := range b.Places {
				if p.Commit == "" {
					continue
				}
				if ledger.SameCommit(p.Commit, st.commit) {
					continue
				}
				if st.checkTime && !p.ChangedAt.After(st.at) {
					continue
				}
				places = append(places, p)
			}
		}
		if len(places) == 0 {
			continue
		}
		out = append(out, commitSubmitCheck{
			unit:       it,
			base:       st.commit,
			label:      st.label,
			targetHead: targetHead,
			places:     places,
		})
	}
	return out
}

func commitSubmitStateOf(events []ledger.EventRecord, status ledger.Event) (commitSubmitState, bool) {
	anchor := -1
	for i, e := range events {
		if e.Event == ledger.EventCreated || e.Event == ledger.EventReopened {
			anchor = i
		}
	}
	subIdx, appIdx := -1, -1
	for i := anchor + 1; i < len(events); i++ {
		switch events[i].Event {
		case ledger.EventSubmitted:
			subIdx = i
		case ledger.EventApproved:
			appIdx = i
		}
	}
	var sub, app *ledger.EventRecord
	if subIdx >= 0 {
		sub = &events[subIdx]
	}
	if appIdx >= 0 {
		app = &events[appIdx]
	}

	switch status {
	case ledger.EventSubmitted:
		if sub == nil || sub.Commit == "" {
			return commitSubmitState{}, false
		}
		return commitSubmitState{
			commit:    sub.Commit,
			at:        sub.At,
			checkTime: !sub.Backfilled,
			label:     "submitted",
		}, true
	case ledger.EventApproved:
		base := ""
		label := "submitted"
		if app != nil && app.Commit != "" {
			base = app.Commit
			label = "approved"
		} else if sub != nil {
			base = sub.Commit
		}
		if base == "" {
			return commitSubmitState{}, false
		}
		if sub != nil {
			return commitSubmitState{
				commit:    base,
				at:        sub.At,
				checkTime: !sub.Backfilled,
				label:     label,
			}, true
		}
		if app != nil {
			return commitSubmitState{
				commit:    base,
				at:        app.At,
				checkTime: !app.Backfilled,
				label:     label,
			}, true
		}
		return commitSubmitState{}, false
	default:
		return commitSubmitState{}, false
	}
}

func commitLandedChecks(in judgeInput) []commitLandedCheck {
	var out []commitLandedCheck
	for _, it := range in.Items {
		if it.Kind != ledger.KindUnit || it.Status != ledger.EventLanded {
			continue
		}
		events := in.Events[it.ID]
		commit := ""
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].Event == ledger.EventLanded {
				commit = events[i].Commit
				break
			}
		}
		if commit == "" {
			continue
		}
		out = append(out, commitLandedCheck{unit: it, commit: commit})
	}
	return out
}

func neededReach(in judgeInput) []reachQuery {
	x := newJudgeIndex(in)
	commitsByFrom := make(map[string]map[string]struct{})
	add := func(from, commit string) {
		if from == "" || commit == "" {
			return
		}
		set := commitsByFrom[from]
		if set == nil {
			set = make(map[string]struct{})
			commitsByFrom[from] = set
		}
		set[commit] = struct{}{}
	}

	remoteReadable := x.readable(external.SourceRemote)
	cloneReadable := x.readable(external.SourceClone)
	if remoteReadable && cloneReadable {
		for _, c := range commitSubmitChecks(in) {
			for _, p := range c.places {
				add(c.base, p.Commit)
				if c.targetHead != "" {
					add(c.targetHead, p.Commit)
				}
			}
		}
	}
	if remoteReadable {
		targetHead := in.Facts.TargetHead
		for _, c := range commitLandedChecks(in) {
			add(targetHead, c.commit)
		}
	}
	if len(commitsByFrom) == 0 {
		return nil
	}

	froms := make([]string, 0, len(commitsByFrom))
	for from := range commitsByFrom {
		froms = append(froms, from)
	}
	sort.Strings(froms)
	out := make([]reachQuery, 0, len(froms))
	for _, from := range froms {
		commits := make([]string, 0, len(commitsByFrom[from]))
		for commit := range commitsByFrom[from] {
			commits = append(commits, commit)
		}
		sort.Strings(commits)
		out = append(out, reachQuery{From: from, Commits: commits})
	}
	return out
}

func commitPlaceLabel(p external.Place) string {
	if p.Remote {
		return "remote"
	}
	if p.Clone != "" {
		return "clone " + p.Clone
	}
	return "unknown location"
}

func commitShort(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}
