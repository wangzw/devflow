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

func judgeRefs(in judgeInput, x *judgeIndex) judgement {
	var j judgement
	s := newRefState(in, x)
	if !x.readable(external.SourceGitHub) || !x.readable(external.SourceRemote) || !x.readable(external.SourceClone) {
		j.Frozen = append(j.Frozen,
			candidateKey{Kind: KindRefUnrecorded},
			candidateKey{Kind: KindRefLeftBehind},
		)
	} else {
		j.Found = append(j.Found, judgeRefsUnrecorded(s)...)
		j.Found = append(j.Found, judgeRefsLeftBehind(s)...)
	}
	if !x.readable(external.SourceRemote) || !x.readable(external.SourceClone) {
		j.Frozen = append(j.Frozen, candidateKey{Kind: KindBranchMissing})
	} else {
		j.Found = append(j.Found, judgeRefsMissingBranches(s)...)
	}
	sortJudgement(&j)
	return j
}

type refState struct {
	in              judgeInput
	x               *judgeIndex
	branches        map[string]external.Branch
	worktrees       map[string][]external.Worktree
	pullRequests    map[string][]external.PullRequest
	registered      map[string]bool
	registeredUnits map[string]map[ledger.ItemID]bool
	unitBranches    map[ledger.ItemID][]string
}

func newRefState(in judgeInput, x *judgeIndex) *refState {
	s := &refState{
		in:              in,
		x:               x,
		branches:        make(map[string]external.Branch),
		worktrees:       make(map[string][]external.Worktree),
		pullRequests:    make(map[string][]external.PullRequest),
		registered:      make(map[string]bool),
		registeredUnits: make(map[string]map[ledger.ItemID]bool),
		unitBranches:    make(map[ledger.ItemID][]string),
	}
	for _, b := range in.Facts.Branches {
		if cur, ok := s.branches[b.Name]; ok {
			cur.Places = append(append([]external.Place{}, cur.Places...), b.Places...)
			s.branches[b.Name] = cur
			continue
		}
		s.branches[b.Name] = b
	}
	for _, wt := range in.Facts.Worktrees {
		if wt.Branch != "" {
			s.worktrees[wt.Branch] = append(s.worktrees[wt.Branch], wt)
		}
	}
	for _, pr := range in.Facts.PullRequests {
		if refLocalPRBranch(pr.Branch) {
			s.pullRequests[pr.Branch] = append(s.pullRequests[pr.Branch], pr)
		}
	}
	byUnit := make(map[ledger.ItemID]map[string]bool)
	for _, rb := range in.Branches {
		if rb.Branch == "" {
			continue
		}
		s.registered[rb.Branch] = true
		unit, ok := refOwnerUnit(x, rb.Item)
		if !ok {
			continue
		}
		units := s.registeredUnits[rb.Branch]
		if units == nil {
			units = make(map[ledger.ItemID]bool)
			s.registeredUnits[rb.Branch] = units
		}
		units[unit] = true
		if rb.Branch != in.Project.Target {
			branches := byUnit[unit]
			if branches == nil {
				branches = make(map[string]bool)
				byUnit[unit] = branches
			}
			branches[rb.Branch] = true
		}
	}
	for unit, set := range byUnit {
		names := make([]string, 0, len(set))
		for name := range set {
			names = append(names, name)
		}
		sort.Strings(names)
		s.unitBranches[unit] = names
	}
	return s
}

func refOwnerUnit(x *judgeIndex, id ledger.ItemID) (ledger.ItemID, bool) {
	it, ok := x.item(id)
	if !ok {
		return 0, false
	}
	if it.Kind == ledger.KindUnit {
		return it.ID, true
	}
	if it.Kind == ledger.KindWorkItem && it.Parent != 0 {
		if parent, ok := x.item(it.Parent); ok && parent.Kind == ledger.KindUnit {
			return parent.ID, true
		}
	}
	return 0, false
}

func refLocalPRBranch(branch string) bool {
	return branch != "" && !strings.Contains(branch, ":")
}

func judgeRefsUnrecorded(s *refState) []candidate {
	target := s.in.Project.Target
	names := make(map[string]bool)
	for name := range s.branches {
		if name != target {
			names[name] = true
		}
	}
	for name := range s.worktrees {
		if name != target {
			names[name] = true
		}
	}
	for name := range s.pullRequests {
		if name != target {
			names[name] = true
		}
	}
	sortedNames := make([]string, 0, len(names))
	for name := range names {
		sortedNames = append(sortedNames, name)
	}
	sort.Strings(sortedNames)

	var out []candidate
	for _, name := range sortedNames {
		if s.registered[name] {
			continue
		}
		branch, hasBranch := s.branches[name]
		wts := s.worktrees[name]
		prs := s.pullRequests[name]
		out = append(out, candidate{
			candidateKey: candidateKey{Kind: KindRefUnrecorded, Key: "branch/" + name},
			Project:      s.in.Project.ID,
			Tell:         []rules.Role{rules.RoleOwner},
			Basis:        refAppearedPart(s.appearedAt(name, wts, prs)),
			Text:         refUnrecordedBranchText(name, hasBranch, branch.Places, wts, prs),
			Sources:      refAllSources(),
			Grace:        true,
		})
	}

	detached := make(map[string]time.Time)
	for _, wt := range s.in.Facts.Worktrees {
		if wt.Branch != "" {
			continue
		}
		detached[wt.Path] = earliestAppeared(detached[wt.Path], wt.AppearedAt)
	}
	detachedPaths := make([]string, 0, len(detached))
	for path := range detached {
		detachedPaths = append(detachedPaths, path)
	}
	sort.Strings(detachedPaths)
	for _, path := range detachedPaths {
		out = append(out, candidate{
			candidateKey: candidateKey{Kind: KindRefUnrecorded, Key: "worktree/" + path},
			Project:      s.in.Project.ID,
			Tell:         []rules.Role{rules.RoleOwner},
			Basis:        refAppearedPart(detached[path]),
			Text:         fmt.Sprintf("worktree %s 没有检出分支", path),
			Sources:      refAllSources(),
			Grace:        true,
		})
	}

	var standalone []external.PullRequest
	for _, pr := range s.in.Facts.PullRequests {
		if !refLocalPRBranch(pr.Branch) {
			standalone = append(standalone, pr)
		}
	}
	sort.Slice(standalone, func(i, k int) bool { return standalone[i].Number < standalone[k].Number })
	for _, pr := range standalone {
		out = append(out, candidate{
			candidateKey: candidateKey{Kind: KindRefUnrecorded, Key: fmt.Sprintf("pr/%d", pr.Number)},
			Project:      s.in.Project.ID,
			Tell:         []rules.Role{rules.RoleOwner},
			Basis:        refAppearedPart(pr.AppearedAt),
			Text:         refStandalonePRText(pr),
			Sources:      refAllSources(),
			Grace:        true,
		})
	}
	return out
}

func judgeRefsLeftBehind(s *refState) []candidate {
	var units []ledger.ItemID
	for _, it := range s.in.Items {
		if it.Kind == ledger.KindUnit && s.x.ended(it.ID) {
			units = append(units, it.ID)
		}
	}
	sort.Slice(units, func(i, k int) bool { return units[i] < units[k] })

	var out []candidate
	for _, unit := range units {
		for _, name := range s.unitBranches[unit] {
			if s.registeredOnOtherOpenUnit(name, unit) {
				continue
			}
			branch, hasBranch := s.branches[name]
			wts := s.worktrees[name]
			prs := s.pullRequests[name]
			if !hasBranch && len(wts) == 0 && len(prs) == 0 {
				continue
			}
			out = append(out, candidate{
				candidateKey: candidateKey{
					Kind: KindRefLeftBehind,
					Key:  fmt.Sprintf("item/%d/branch/%s", unit, name),
				},
				Project: s.in.Project.ID,
				Item:    unit,
				Tell:    []rules.Role{rules.RoleAssignee},
				Basis:   refEventPart(s.x.lastEvent(unit)) + ";" + refAppearedPart(s.appearedAt(name, wts, prs)),
				Text:    refLeftBehindText(s.x.describe(unit), name, hasBranch, branch.Places, wts, prs),
				Sources: refAllSources(),
				Grace:   true,
			})
		}
	}
	return out
}

func (s *refState) registeredOnOtherOpenUnit(branch string, unit ledger.ItemID) bool {
	for other := range s.registeredUnits[branch] {
		if other != unit && !s.x.ended(other) {
			return true
		}
	}
	return false
}

func judgeRefsMissingBranches(s *refState) []candidate {
	items := append([]ledger.Item(nil), s.in.Items...)
	sort.Slice(items, func(i, k int) bool { return items[i].ID < items[k].ID })

	var out []candidate
	for _, it := range items {
		if s.x.ended(it.ID) {
			continue
		}
		events := s.in.Events[it.ID]
		startIdx := -1
		for i := range events {
			if events[i].Event == ledger.EventStarted && events[i].Branch != "" {
				startIdx = i
			}
		}
		if startIdx < 0 {
			continue
		}
		start := events[startIdx]
		if refEndedAfter(events, startIdx) {
			continue
		}
		if it.Kind == ledger.KindWorkItem && it.Parent != 0 {
			if unit, ok := s.x.item(it.Parent); ok && unit.Kind == ledger.KindUnit {
				if refUnitEndedAfter(s.in.Events[unit.ID], refEventBoundary(events, startIdx)) {
					continue
				}
			}
		}
		if _, ok := s.branches[start.Branch]; ok {
			continue
		}
		out = append(out, candidate{
			candidateKey: candidateKey{Kind: KindBranchMissing, Key: fmt.Sprintf("item/%d", it.ID)},
			Project:      s.in.Project.ID,
			Item:         it.ID,
			Tell:         []rules.Role{rules.RoleAssignee},
			Basis:        refEventPart(s.x.lastEvent(it.ID)),
			Text:         fmt.Sprintf("%s，分支 %s 不在远端和克隆里", s.x.describe(it.ID), start.Branch),
			Sources:      []external.Source{external.SourceRemote, external.SourceClone},
			Grace:        true,
		})
	}
	return out
}

func refIsEnding(event ledger.Event) bool {
	switch event {
	case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
		return true
	}
	return false
}

func refEndedAfter(events []ledger.EventRecord, startIdx int) bool {
	for _, e := range events[startIdx+1:] {
		if refIsEnding(e.Event) {
			return true
		}
	}
	return false
}

func refEventBoundary(events []ledger.EventRecord, idx int) ledger.EventID {
	boundary := events[idx].ID
	for _, e := range events[idx+1:] {
		if e.ID < boundary {
			boundary = e.ID
		}
	}
	return boundary
}

func refUnitEndedAfter(events []ledger.EventRecord, startBoundary ledger.EventID) bool {
	for i, e := range events {
		if refIsEnding(e.Event) && refEventBoundary(events, i) > startBoundary {
			return true
		}
	}
	return false
}

func (s *refState) appearedAt(name string, wts []external.Worktree, prs []external.PullRequest) time.Time {
	if b, ok := s.branches[name]; ok {
		return b.AppearedAt
	}
	var earliest time.Time
	consider := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	for _, wt := range wts {
		consider(wt.AppearedAt)
	}
	for _, pr := range prs {
		consider(pr.AppearedAt)
	}
	return earliest
}

func refAllSources() []external.Source {
	return []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone}
}

func refAppearedPart(t time.Time) string {
	return "appeared:" + judgeBasisTime(t)
}

func refEventPart(id ledger.EventID) string {
	return fmt.Sprintf("event:%d", id)
}

func earliestAppeared(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case b.Before(a):
		return b
	default:
		return a
	}
}

func refUnrecordedBranchText(name string, hasBranch bool, places []external.Place, wts []external.Worktree, prs []external.PullRequest) string {
	parts := make([]string, 0, 3)
	location := refWhereText(places)
	switch {
	case hasBranch && location != "":
		parts = append(parts, "分支 "+name+" 在"+location)
	case hasBranch:
		parts = append(parts, "分支 "+name)
	default:
		parts = append(parts, "分支 "+name+" 不在远端和克隆里")
	}
	if paths := refWorktreePaths(wts); len(paths) > 0 {
		parts = append(parts, "worktree "+strings.Join(paths, "、"))
	}
	if numbers := refPRNumbers(prs); len(numbers) > 0 {
		parts = append(parts, "PR "+strings.Join(numbers, "、"))
	}
	return strings.Join(parts, "；")
}

func refLeftBehindText(desc, name string, hasBranch bool, places []external.Place, wts []external.Worktree, prs []external.PullRequest) string {
	parts := make([]string, 0, 3)
	if hasBranch {
		location := refWhereText(places)
		if location != "" {
			parts = append(parts, "分支 "+name+" 还在"+location)
		} else {
			parts = append(parts, "分支 "+name+" 还在")
		}
	} else {
		parts = append(parts, "分支 "+name+" 不在远端和克隆里")
	}
	if paths := refWorktreePaths(wts); len(paths) > 0 {
		parts = append(parts, "worktree "+strings.Join(paths, "、"))
	}
	if numbers := refPRNumbers(prs); len(numbers) > 0 {
		parts = append(parts, "PR "+strings.Join(numbers, "、"))
	}
	return desc + "，" + strings.Join(parts, "；")
}

func refWhereText(places []external.Place) string {
	remote := false
	seen := make(map[string]bool)
	var clones []string
	for _, p := range places {
		if p.Remote {
			remote = true
			continue
		}
		if p.Clone != "" && !seen[p.Clone] {
			seen[p.Clone] = true
			clones = append(clones, p.Clone)
		}
	}
	sort.Strings(clones)
	switch {
	case remote && len(clones) > 0:
		return "远端、克隆 " + strings.Join(clones, "、")
	case remote:
		return "远端"
	case len(clones) > 0:
		return "克隆 " + strings.Join(clones, "、")
	default:
		return ""
	}
}

func refWorktreePaths(wts []external.Worktree) []string {
	seen := make(map[string]bool)
	var paths []string
	for _, wt := range wts {
		if wt.Path != "" && !seen[wt.Path] {
			seen[wt.Path] = true
			paths = append(paths, wt.Path)
		}
	}
	sort.Strings(paths)
	return paths
}

func refPRNumbers(prs []external.PullRequest) []string {
	seen := make(map[int]bool)
	var numbers []int
	for _, pr := range prs {
		if !seen[pr.Number] {
			seen[pr.Number] = true
			numbers = append(numbers, pr.Number)
		}
	}
	sort.Ints(numbers)
	out := make([]string, len(numbers))
	for i, n := range numbers {
		out[i] = fmt.Sprintf("#%d", n)
	}
	return out
}

func refStandalonePRText(pr external.PullRequest) string {
	if pr.Branch == "" {
		return fmt.Sprintf("PR #%d 没有分支", pr.Number)
	}
	return fmt.Sprintf("PR #%d 的分支 %s 不在本仓库里", pr.Number, pr.Branch)
}
