package reconcile

import (
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const (
	jfRandomIterations = 40
	jfRandomSeedBase   = int64(490049)
)

type jfModelEval struct {
	rule    rules.Within
	ruleIdx int
	itemID  ledger.ItemID
	item    ledger.Item
	hasItem bool
	start   time.Time
	sources []external.Source
}

func jfModelKey(r rules.Within, itemID ledger.ItemID) string {
	kind := string(r.Kind)
	if kind == "" {
		kind = "-"
	}
	expect := append([]string(nil), r.Expect...)
	sort.Strings(expect)
	tell := make([]string, len(r.Tell))
	for i, role := range r.Tell {
		tell[i] = string(role)
	}
	sort.Strings(tell)
	base := strings.Join([]string{r.After, kind, strings.Join(expect, ","), strings.Join(tell, ",")}, "/")
	if itemID == 0 {
		return base + "/project"
	}
	return fmt.Sprintf("%s/item/%d", base, itemID)
}

func jfModelEventName(name string) bool {
	switch ledger.Event(name) {
	case ledger.EventCreated, ledger.EventDispatched, ledger.EventReplanned,
		ledger.EventStarted, ledger.EventSubmitted, ledger.EventReturned,
		ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded,
		ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn,
		ledger.EventReopened:
		return true
	default:
		return false
	}
}

func jfModelContains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func jfModelSources(r rules.Within) []external.Source {
	needGitHub := strings.HasPrefix(r.After, "target-ci-")
	needRemote := false
	for _, e := range r.Expect {
		if strings.HasPrefix(e, "target-ci-") {
			needGitHub = true
		}
		if e == string(ledger.EventLanded) {
			needRemote = true
		}
	}
	var out []external.Source
	if needGitHub {
		out = append(out, external.SourceGitHub)
	}
	if needRemote {
		out = append(out, external.SourceRemote)
	}
	return out
}

func jfModelSourceIn(list []external.Source, source external.Source) bool {
	for _, s := range list {
		if s == source {
			return true
		}
	}
	return false
}

func jfModelProjectActive(in judgeInput, r rules.Within) bool {
	switch r.After {
	case rules.TargetCIStarted:
		return in.Facts.CI != nil && in.Facts.CI.FinishedAt.IsZero() && !in.Facts.CI.StartedAt.IsZero()
	case rules.TargetCIFailed:
		return in.Facts.CIFailure != nil && !in.Facts.CIFailingSince.IsZero()
	default:
		return false
	}
}

func jfModelProjectStart(in judgeInput, r rules.Within) time.Time {
	switch r.After {
	case rules.TargetCIStarted:
		if in.Facts.CI != nil {
			return in.Facts.CI.StartedAt
		}
	case rules.TargetCIFailed:
		return in.Facts.CIFailingSince
	}
	return time.Time{}
}

func jfModelItemActive(in judgeInput, x *judgeIndex, r rules.Within, it ledger.Item) bool {
	if r.Kind != "" && r.Kind != it.Kind {
		return false
	}
	switch r.After {
	case rules.DependencyWaiting:
		if it.Kind != ledger.KindUnit && it.Kind != ledger.KindWorkItem {
			return false
		}
		b := in.Blocking[it.ID]
		if b == nil {
			return false
		}
		switch b.Step {
		case ledger.StepStart:
			return jfModelContains(r.Expect, rules.DependenciesMet)
		case ledger.StepBoard:
			return jfModelContains(r.Expect, rules.BoardDependenciesMet)
		default:
			return false
		}
	case rules.ChildrenEnded:
		if it.Kind != ledger.KindTask {
			return false
		}
		_, ok := x.unitsEndedAt(it.ID)
		return ok
	default:
		if !jfModelEventName(r.After) {
			return false
		}
		ev := ledger.Event(r.After)
		return ev.AppliesTo(it.Kind) && it.Status == ev
	}
}

func jfModelItemStart(in judgeInput, x *judgeIndex, r rules.Within, it ledger.Item) (time.Time, bool) {
	switch r.After {
	case rules.DependencyWaiting:
		b := in.Blocking[it.ID]
		if b == nil {
			return time.Time{}, false
		}
		return b.Since, true
	case rules.ChildrenEnded:
		return x.unitsEndedAt(it.ID)
	default:
		return it.StepStartedAt, true
	}
}

func jfModelEvals(in judgeInput, x *judgeIndex) []jfModelEval {
	var out []jfModelEval
	if in.Rules == nil {
		return out
	}
	for ri, r := range in.Rules.Within {
		if r.After == rules.TargetCIStarted || r.After == rules.TargetCIFailed {
			if jfModelProjectActive(in, r) {
				out = append(out, jfModelEval{
					rule:    r,
					ruleIdx: ri,
					start:   jfModelProjectStart(in, r),
					sources: jfModelSources(r),
				})
			}
			continue
		}
		for i := range in.Items {
			it := in.Items[i]
			if x.ended(it.ID) {
				continue
			}
			if !jfModelItemActive(in, x, r, it) {
				continue
			}
			start, ok := jfModelItemStart(in, x, r, it)
			if !ok {
				continue
			}
			out = append(out, jfModelEval{
				rule:    r,
				ruleIdx: ri,
				itemID:  it.ID,
				item:    it,
				hasItem: true,
				start:   start,
				sources: jfModelSources(r),
			})
		}
	}
	return out
}

func jfModelLimit(in judgeInput, r rules.Within, kind ledger.Kind) time.Duration {
	if r.Limit.Times == 0 {
		return r.Limit.Fixed
	}
	var u usual
	if r.After == rules.TargetCIStarted || r.After == rules.TargetCIFailed {
		u = in.UsualCI
	} else {
		u = in.Usual[usualKey{Kind: kind, From: ledger.Event(r.After), To: strings.Join(r.Expect, ",")}]
	}
	if u.Count < 5 {
		return r.Limit.AtLeast
	}
	limit := time.Duration(float64(u.Median) * r.Limit.Times)
	if limit < r.Limit.AtLeast {
		return r.Limit.AtLeast
	}
	return limit
}

func jfModelBlockedStep(status ledger.Event) (ledger.Step, bool) {
	switch status {
	case ledger.EventCreated, ledger.EventDispatched, ledger.EventReturned, ledger.EventReopened:
		return ledger.StepStart, true
	case ledger.EventApproved, ledger.EventUnboarded:
		return ledger.StepBoard, true
	default:
		return "", false
	}
}

type jfModelSpan struct {
	from time.Time
	to   time.Time
}

func jfModelElapsed(in judgeInput, ev jfModelEval) time.Duration {
	start := ev.start
	key := candidateKey{Kind: KindOverdue, Key: jfModelKey(ev.rule, ev.itemID)}
	if d, ok := in.Dismissed[key]; ok && d.After(start) {
		start = d
	}
	if !start.Before(in.Now) {
		return 0
	}
	var spans []jfModelSpan
	addSpan := func(from, to time.Time, extend bool) {
		end := to
		if end.IsZero() {
			end = in.Now
		} else if extend {
			end = end.Add(in.Interval)
		}
		spans = append(spans, jfModelSpan{from: from, to: end})
	}
	if ev.hasItem {
		for _, s := range in.Pendings[ev.item.ID] {
			addSpan(s.From, s.To, false)
		}
		if ev.item.Kind == ledger.KindWorkItem && ev.item.Parent != 0 {
			for _, s := range in.Pendings[ev.item.Parent] {
				addSpan(s.From, s.To, false)
			}
		}
		if jfModelEventName(ev.rule.After) {
			if step, ok := jfModelBlockedStep(ev.item.Status); ok {
				for _, s := range in.Blocked[ev.item.ID][step] {
					addSpan(s.From, s.To, false)
				}
			}
		}
	}
	if len(ev.sources) > 0 {
		for _, o := range in.Outages {
			if jfModelSourceIn(ev.sources, o.Source) {
				addSpan(o.From, o.To, true)
			}
		}
	}
	for _, g := range in.Gaps {
		addSpan(g.From, g.To, true)
	}
	var counted time.Duration
	for t := start; t.Before(in.Now); t = t.Add(time.Minute) {
		covered := false
		for _, s := range spans {
			if !t.Before(s.from) && t.Before(s.to) {
				covered = true
				break
			}
		}
		if !covered {
			counted += time.Minute
		}
	}
	return counted
}

func jfModelTimingKeys(in judgeInput, x *judgeIndex) []candidateKey {
	var out []candidateKey
	for _, ev := range jfModelEvals(in, x) {
		kind := ledger.Kind("")
		if ev.hasItem {
			kind = ev.item.Kind
		}
		if jfModelElapsed(in, ev) > jfModelLimit(in, ev.rule, kind) {
			out = append(out, candidateKey{Kind: KindOverdue, Key: jfModelKey(ev.rule, ev.itemID)})
		}
	}
	return out
}

func jfModelFlowKeys(in judgeInput, x *judgeIndex) []candidateKey {
	var out []candidateKey
	for _, it := range in.Items {
		if x.ended(it.ID) {
			continue
		}
		for _, d := range in.Deps[it.ID] {
			if !d.NeverMet {
				continue
			}
			out = append(out, candidateKey{
				Kind: KindDependencyNeverMet,
				Key:  fmt.Sprintf("item/%d/%d/%s/%s", it.ID, d.On, d.Until, d.Blocks),
			})
		}
	}
	return out
}

func jfModelUnitOpenWorkItemsKeys(in judgeInput, x *judgeIndex) []candidateKey {
	var out []candidateKey
	for _, it := range in.Items {
		if it.Kind != ledger.KindUnit {
			continue
		}
		switch it.Status {
		case ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded,
			ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
		default:
			continue
		}
		for _, child := range x.children(it.ID) {
			if child.Kind != ledger.KindWorkItem {
				continue
			}
			if child.Status == ledger.EventCompleted || child.Status == ledger.EventWithdrawn {
				continue
			}
			out = append(out, candidateKey{
				Kind: KindUnitWorkItemsOpen,
				Key:  fmt.Sprintf("item/%d", it.ID),
			})
			break
		}
	}
	return out
}

func jfModelOrderKeys(in judgeInput, x *judgeIndex) []candidateKey {
	if in.Rules == nil {
		return nil
	}
	var out []candidateKey
	for _, it := range in.Items {
		if it.Ended && !in.Recheck[it.ID] {
			continue
		}
		evs := in.Events[it.ID]
		if len(evs) == 0 {
			continue
		}
		var prev *ledger.EventRecord
		for i := range evs {
			e := &evs[i]
			if !e.ChangesStatus {
				continue
			}
			if e.Event != ledger.EventCreated {
				for _, r := range in.Rules.Previous {
					if r.Event != e.Event {
						continue
					}
					if r.Kind != "" && r.Kind != it.Kind {
						continue
					}
					if !e.Event.AppliesTo(it.Kind) {
						continue
					}
					prevAllowed := false
					if len(r.Previous) > 0 && prev != nil {
						for _, pe := range r.Previous {
							if pe == prev.Event {
								prevAllowed = true
								break
							}
						}
						if !prevAllowed {
							out = append(out, candidateKey{Kind: KindPreviousMismatch, Key: fmt.Sprintf("event/%d", e.ID)})
						}
					}
					if r.SameCommit && prevAllowed && prev != nil && !jfModelSameCommit(e.Commit, prev.Commit) {
						out = append(out, candidateKey{Kind: KindCommitMismatch, Key: fmt.Sprintf("event/%d", e.ID)})
					}
					if r.Require != "" {
						if target, ok := jfModelLatestConditionEvent(evs, r); ok && target.ID == e.ID {
							cond := jfModelEventCondition(*e, r.Require)
							if cond != nil && !*cond && jfModelHasUnmetCondition(in, x, it, r.Require) {
								out = append(out, candidateKey{Kind: KindConditionUnmet, Key: fmt.Sprintf("event/%d", e.ID)})
							}
						}
					}
					break
				}
			}
			prev = e
		}
	}
	return out
}

func jfModelSameCommit(a, b string) bool {
	if a == "" && b == "" {
		return true
	}
	return ledger.SameCommit(a, b)
}

func jfModelLatestConditionEvent(evs []ledger.EventRecord, r rules.Previous) (ledger.EventRecord, bool) {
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

func jfModelEventCondition(e ledger.EventRecord, require string) *bool {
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

func jfModelHasUnmetCondition(in judgeInput, x *judgeIndex, it ledger.Item, require string) bool {
	switch require {
	case rules.DependenciesMet, rules.BoardDependenciesMet:
		step := ledger.StepStart
		if require == rules.BoardDependenciesMet {
			step = ledger.StepBoard
		}
		for _, d := range in.Deps[it.ID] {
			if d.Blocks == step && !d.Met {
				return true
			}
		}
		return false
	case rules.ChildrenEnded:
		for _, c := range x.children(it.ID) {
			if !x.ended(c.ID) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func jfModelKeys(in judgeInput) []candidateKey {
	x := newJudgeIndex(in)
	out := jfModelTimingKeys(in, x)
	out = append(out, jfModelFlowKeys(in, x)...)
	out = append(out, jfModelUnitOpenWorkItemsKeys(in, x)...)
	out = append(out, jfModelOrderKeys(in, x)...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func jfCandidateKeys(cs []candidate) []candidateKey {
	out := make([]candidateKey, len(cs))
	for i, c := range cs {
		out[i] = c.candidateKey
	}
	return out
}

func jfCheckModelMatch(got judgement, want []candidateKey) error {
	if len(got.Frozen) != 0 {
		return fmt.Errorf("Frozen=%+v, want none", got.Frozen)
	}
	keys := jfCandidateKeys(got.Found)
	if len(keys) != len(want) {
		return fmt.Errorf("Found keys=%+v, want model %+v", keys, want)
	}
	for i := range keys {
		if keys[i] != want[i] {
			return fmt.Errorf("Found keys=%+v, want model %+v", keys, want)
		}
	}
	return nil
}

func jfCheckBase(in judgeInput, judge func(judgeInput) judgement) error {
	want := jfModelKeys(in)
	got := judge(in)
	if err := jfCheckModelMatch(got, want); err != nil {
		return fmt.Errorf("base judgement mismatch: %w", err)
	}
	return nil
}

func jfCheckSingle(got judgement, target candidateKey, baseCount int) error {
	if len(got.Found) != baseCount+1 {
		return fmt.Errorf("Found=%+v, want %d base candidates plus [%+v]", got.Found, baseCount, target)
	}
	found := false
	for _, c := range got.Found {
		if c.Kind == target.Kind && c.Key == target.Key {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("Found=%+v, want candidate %s %q", got.Found, target.Kind, target.Key)
	}
	return nil
}

func jfDropKind(kind Kind) func(judgeInput) judgement {
	return func(in judgeInput) judgement {
		j := judgeFlow(in)
		out := judgement{}
		for _, c := range j.Found {
			if c.Kind != kind {
				out.Found = append(out.Found, c)
			}
		}
		for _, k := range j.Frozen {
			if k.Kind != kind {
				out.Frozen = append(out.Frozen, k)
			}
		}
		return out
	}
}

func jfCloneInput(in judgeInput) judgeInput {
	out := in
	out.Facts = in.Facts
	out.Facts.ReadAt = make(map[external.Source]time.Time, len(in.Facts.ReadAt))
	for k, v := range in.Facts.ReadAt {
		out.Facts.ReadAt[k] = v
	}
	if in.Facts.CI != nil {
		ci := *in.Facts.CI
		ci.Failed = append([]string(nil), in.Facts.CI.Failed...)
		out.Facts.CI = &ci
	}
	if in.Facts.CIFailure != nil {
		cf := *in.Facts.CIFailure
		cf.Failed = append([]string(nil), in.Facts.CIFailure.Failed...)
		out.Facts.CIFailure = &cf
	}
	out.Target = append([]external.TargetCommit(nil), in.Target...)
	out.Outages = append([]external.Outage(nil), in.Outages...)
	out.Gaps = append([]ledger.Span(nil), in.Gaps...)
	out.Items = append([]ledger.Item(nil), in.Items...)
	out.Others = make(map[ledger.ItemID]ledger.Item, len(in.Others))
	for k, v := range in.Others {
		out.Others[k] = v
	}
	out.Names = make(map[external.ProjectID]string, len(in.Names))
	for k, v := range in.Names {
		out.Names[k] = v
	}
	out.Events = make(map[ledger.ItemID][]ledger.EventRecord, len(in.Events))
	for id, evs := range in.Events {
		cp := make([]ledger.EventRecord, len(evs))
		copy(cp, evs)
		for i := range cp {
			if cp[i].StartMet != nil {
				v := *cp[i].StartMet
				cp[i].StartMet = &v
			}
			if cp[i].BoardMet != nil {
				v := *cp[i].BoardMet
				cp[i].BoardMet = &v
			}
			if cp[i].ChildrenEnded != nil {
				v := *cp[i].ChildrenEnded
				cp[i].ChildrenEnded = &v
			}
		}
		out.Events[id] = cp
	}
	out.Deps = make(map[ledger.ItemID][]ledger.Dependency, len(in.Deps))
	for id, ds := range in.Deps {
		out.Deps[id] = append([]ledger.Dependency(nil), ds...)
	}
	out.Branches = append([]ledger.RegisteredBranch(nil), in.Branches...)
	out.Pendings = make(map[ledger.ItemID][]ledger.Span, len(in.Pendings))
	for id, ss := range in.Pendings {
		out.Pendings[id] = append([]ledger.Span(nil), ss...)
	}
	out.Blocking = make(map[ledger.ItemID]*ledger.Blocking, len(in.Blocking))
	for id, b := range in.Blocking {
		if b == nil {
			out.Blocking[id] = nil
			continue
		}
		cp := *b
		cp.Dependencies = append([]ledger.Dependency(nil), b.Dependencies...)
		out.Blocking[id] = &cp
	}
	out.Blocked = make(map[ledger.ItemID]map[ledger.Step][]ledger.Span, len(in.Blocked))
	for id, m := range in.Blocked {
		nm := make(map[ledger.Step][]ledger.Span, len(m))
		for s, ss := range m {
			nm[s] = append([]ledger.Span(nil), ss...)
		}
		out.Blocked[id] = nm
	}
	out.Usual = make(map[usualKey]usual, len(in.Usual))
	for k, v := range in.Usual {
		out.Usual[k] = v
	}
	out.Reach = make(map[reachKey]bool, len(in.Reach))
	for k, v := range in.Reach {
		out.Reach[k] = v
	}
	out.Dismissed = make(map[candidateKey]time.Time, len(in.Dismissed))
	for k, v := range in.Dismissed {
		out.Dismissed[k] = v
	}
	out.Recheck = make(map[ledger.ItemID]bool, len(in.Recheck))
	for k, v := range in.Recheck {
		out.Recheck[k] = v
	}
	out.Changes = make(map[ledger.EventID]ledger.Change, len(in.Changes))
	for k, v := range in.Changes {
		out.Changes[k] = v
	}
	if in.Rules != nil {
		rs := *in.Rules
		rs.Within = append([]rules.Within(nil), in.Rules.Within...)
		for i := range rs.Within {
			rs.Within[i].Expect = append([]string(nil), rs.Within[i].Expect...)
			rs.Within[i].Tell = append([]rules.Role(nil), rs.Within[i].Tell...)
		}
		rs.Previous = append([]rules.Previous(nil), in.Rules.Previous...)
		for i := range rs.Previous {
			rs.Previous[i].Previous = append([]ledger.Event(nil), rs.Previous[i].Previous...)
			rs.Previous[i].Tell = append([]rules.Role(nil), rs.Previous[i].Tell...)
		}
		rs.IssueState = append([]rules.IssueState(nil), in.Rules.IssueState...)
		out.Rules = &rs
	}
	return out
}

type jfInjection struct {
	kind   Kind
	target candidateKey
	apply  func(*judgeInput)
	fix    func(*judgeInput)
}

type jfOldEnded struct {
	id  ledger.ItemID
	old time.Time
}

type jfOldEventAt struct {
	itemID  ledger.ItemID
	eventID ledger.EventID
	old     time.Time
}

type jfOverdueChange struct {
	kind        string
	itemID      ledger.ItemID
	oldTime     time.Time
	children    []jfOldEnded
	taskEvents  []jfOldEventAt
	dismissKey  candidateKey
	dismissHad  bool
	dismissTime time.Time
}

func jfItemIndex(in judgeInput, id ledger.ItemID) int {
	for i := range in.Items {
		if in.Items[i].ID == id {
			return i
		}
	}
	return -1
}

func jfItemPtr(in *judgeInput, id ledger.ItemID) *ledger.Item {
	idx := jfItemIndex(*in, id)
	if idx < 0 {
		return nil
	}
	return &in.Items[idx]
}

func jfNextIDs(in judgeInput) (ledger.ItemID, ledger.EventID) {
	var maxItem ledger.ItemID
	for _, it := range in.Items {
		if it.ID > maxItem {
			maxItem = it.ID
		}
	}
	for id := range in.Others {
		if id > maxItem {
			maxItem = id
		}
	}
	var maxEvent ledger.EventID
	for _, evs := range in.Events {
		for _, e := range evs {
			if e.ID > maxEvent {
				maxEvent = e.ID
			}
		}
	}
	return maxItem + 1, maxEvent + 1
}

func jfManualAddItem(in *judgeInput, nextItem *ledger.ItemID, nextEvent *ledger.EventID, kind ledger.Kind, parent ledger.ItemID, title string) ledger.ItemID {
	id := *nextItem
	*nextItem++
	in.Items = append(in.Items, ledger.Item{
		ID:      id,
		Parent:  parent,
		Project: in.Project.ID,
		Kind:    kind,
		Title:   title,
	})
	jfManualEvent(in, nextEvent, id, ledger.EventRecord{Event: ledger.EventCreated})
	return id
}

func jfManualEvent(in *judgeInput, nextEvent *ledger.EventID, id ledger.ItemID, e ledger.EventRecord) ledger.EventID {
	e.ID = *nextEvent
	*nextEvent++
	e.Item = id
	if e.At.IsZero() {
		e.At = in.Now
	}
	e.ChangesStatus = e.Event != ledger.EventReplanned
	in.Events[id] = append(in.Events[id], e)
	if it := jfItemPtr(in, id); it != nil {
		if e.ChangesStatus {
			it.Status = e.Event
			it.StatusAt = e.At
			it.StepStartedAt = e.At
			switch e.Event {
			case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
				it.Ended = true
				it.EndedAt = e.At
			default:
				it.Ended = false
				it.EndedAt = time.Time{}
			}
		}
		if e.Event == ledger.EventDispatched {
			it.Dispatched = true
			it.Assignee = e.Assignee
		}
		if e.Event == ledger.EventStarted && e.Branch != "" {
			it.Branch = e.Branch
		}
	}
	return e.ID
}

func jfMakeInjection(base judgeInput, kind Kind, rng *rand.Rand) (*jfInjection, error) {
	switch kind {
	case KindOverdue:
		evals := jfModelEvals(base, newJudgeIndex(base))
		if len(evals) == 0 {
			return nil, fmt.Errorf("no active timing rule to violate")
		}
		ev := evals[rng.Intn(len(evals))]
		inj := &jfInjection{
			kind:   kind,
			target: candidateKey{Kind: KindOverdue, Key: jfModelKey(ev.rule, ev.itemID)},
		}
		var ch jfOverdueChange
		inj.apply = func(in *judgeInput) {
			key := inj.target
			if d, ok := in.Dismissed[key]; ok {
				ch.dismissHad = true
				ch.dismissTime = d
				delete(in.Dismissed, key)
			}
			ch.dismissKey = key
			limitKind := ledger.Kind("")
			if ev.hasItem {
				limitKind = ev.item.Kind
			}
			limit := jfModelLimit(*in, ev.rule, limitKind)
			newStart := in.Now.Add(-(limit + 12*time.Hour)).Truncate(time.Minute)
			switch ev.rule.After {
			case rules.TargetCIStarted:
				ch.kind = "ci-started"
				ch.oldTime = in.Facts.CI.StartedAt
				in.Facts.CI.StartedAt = newStart
			case rules.TargetCIFailed:
				ch.kind = "ci-failed"
				ch.oldTime = in.Facts.CIFailingSince
				in.Facts.CIFailingSince = newStart
			case rules.DependencyWaiting:
				ch.kind = "blocking"
				ch.itemID = ev.itemID
				b := in.Blocking[ev.itemID]
				ch.oldTime = b.Since
				b.Since = newStart
			case rules.ChildrenEnded:
				ch.kind = "children"
				ch.itemID = ev.itemID
				x := newJudgeIndex(*in)
				for _, c := range x.children(ev.itemID) {
					ch.children = append(ch.children, jfOldEnded{id: c.ID, old: c.EndedAt})
					if idx := jfItemIndex(*in, c.ID); idx >= 0 {
						in.Items[idx].EndedAt = newStart
					}
				}
				for _, e := range in.Events[ev.itemID] {
					if e.Event == ledger.EventReopened {
						ch.taskEvents = append(ch.taskEvents, jfOldEventAt{itemID: ev.itemID, eventID: e.ID, old: e.At})
					}
				}
				for i := range in.Events[ev.itemID] {
					for _, te := range ch.taskEvents {
						if in.Events[ev.itemID][i].ID == te.eventID {
							in.Events[ev.itemID][i].At = newStart
						}
					}
				}
			default:
				ch.kind = "item"
				ch.itemID = ev.itemID
				idx := jfItemIndex(*in, ev.itemID)
				ch.oldTime = in.Items[idx].StepStartedAt
				in.Items[idx].StepStartedAt = newStart
			}
		}
		inj.fix = func(in *judgeInput) {
			switch ch.kind {
			case "ci-started":
				in.Facts.CI.StartedAt = ch.oldTime
			case "ci-failed":
				in.Facts.CIFailingSince = ch.oldTime
			case "blocking":
				in.Blocking[ch.itemID].Since = ch.oldTime
			case "children":
				for _, c := range ch.children {
					if idx := jfItemIndex(*in, c.id); idx >= 0 {
						in.Items[idx].EndedAt = c.old
					}
				}
				for _, te := range ch.taskEvents {
					for i := range in.Events[te.itemID] {
						if in.Events[te.itemID][i].ID == te.eventID {
							in.Events[te.itemID][i].At = te.old
						}
					}
				}
			case "item":
				if idx := jfItemIndex(*in, ch.itemID); idx >= 0 {
					in.Items[idx].StepStartedAt = ch.oldTime
				}
			}
			if ch.dismissHad {
				in.Dismissed[ch.dismissKey] = ch.dismissTime
			}
		}
		return inj, nil

	case KindPreviousMismatch:
		inj := &jfInjection{kind: kind}
		var itemID ledger.ItemID
		var saved ledger.Item
		var submittedEvent ledger.EventID
		inj.apply = func(in *judgeInput) {
			nextItem, nextEvent := jfNextIDs(*in)
			itemID = jfManualAddItem(in, &nextItem, &nextEvent, ledger.KindUnit, 0, "Injected order unit")
			saved = *jfItemPtr(in, itemID)
			submittedEvent = jfManualEvent(in, &nextEvent, itemID, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
			inj.target = candidateKey{Kind: KindPreviousMismatch, Key: fmt.Sprintf("event/%d", submittedEvent)}
		}
		inj.fix = func(in *judgeInput) {
			evs := in.Events[itemID]
			for i := range evs {
				if evs[i].ID == submittedEvent {
					evs = append(evs[:i], evs[i+1:]...)
					break
				}
			}
			in.Events[itemID] = evs
			if idx := jfItemIndex(*in, itemID); idx >= 0 {
				in.Items[idx] = saved
			}
		}
		return inj, nil

	case KindCommitMismatch:
		inj := &jfInjection{kind: kind}
		var itemID ledger.ItemID
		var approvedEvent ledger.EventID
		const commit1 = "1111111111111111111111111111111111111111"
		const commit2 = "2222222222222222222222222222222222222222"
		inj.apply = func(in *judgeInput) {
			nextItem, nextEvent := jfNextIDs(*in)
			itemID = jfManualAddItem(in, &nextItem, &nextEvent, ledger.KindUnit, 0, "Injected commit unit")
			jfManualEvent(in, &nextEvent, itemID, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
			jfManualEvent(in, &nextEvent, itemID, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(true)})
			jfManualEvent(in, &nextEvent, itemID, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: commit1})
			approvedEvent = jfManualEvent(in, &nextEvent, itemID, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit2})
			inj.target = candidateKey{Kind: KindCommitMismatch, Key: fmt.Sprintf("event/%d", approvedEvent)}
		}
		inj.fix = func(in *judgeInput) {
			for i := range in.Events[itemID] {
				if in.Events[itemID][i].ID == approvedEvent {
					in.Events[itemID][i].Commit = commit1
					break
				}
			}
		}
		return inj, nil

	case KindConditionUnmet:
		inj := &jfInjection{kind: kind}
		var waiterID, targetID ledger.ItemID
		var startedEvent ledger.EventID
		inj.apply = func(in *judgeInput) {
			nextItem, nextEvent := jfNextIDs(*in)
			targetID = jfManualAddItem(in, &nextItem, &nextEvent, ledger.KindUnit, 0, "Injected dependency unit")
			waiterID = jfManualAddItem(in, &nextItem, &nextEvent, ledger.KindUnit, 0, "Injected condition unit")
			jfManualEvent(in, &nextEvent, waiterID, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
			startedEvent = jfManualEvent(in, &nextEvent, waiterID, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
			in.Deps[waiterID] = append(in.Deps[waiterID], ledger.Dependency{
				On:     targetID,
				Until:  ledger.EventLanded,
				Blocks: ledger.StepStart,
				Reason: "injected dependency",
				Met:    false,
			})
			inj.target = candidateKey{Kind: KindConditionUnmet, Key: fmt.Sprintf("event/%d", startedEvent)}
		}
		inj.fix = func(in *judgeInput) {
			for i := range in.Deps[waiterID] {
				if in.Deps[waiterID][i].On == targetID && in.Deps[waiterID][i].Until == ledger.EventLanded {
					in.Deps[waiterID][i].Met = true
				}
			}
		}
		return inj, nil

	case KindDependencyNeverMet:
		inj := &jfInjection{kind: kind}
		var waiterID, targetID ledger.ItemID
		inj.apply = func(in *judgeInput) {
			nextItem, nextEvent := jfNextIDs(*in)
			targetID = jfManualAddItem(in, &nextItem, &nextEvent, ledger.KindUnit, 0, "Injected withdrawn unit")
			jfManualEvent(in, &nextEvent, targetID, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "injected"})
			waiterID = jfManualAddItem(in, &nextItem, &nextEvent, ledger.KindUnit, 0, "Injected waiting unit")
			in.Deps[waiterID] = append(in.Deps[waiterID], ledger.Dependency{
				On:       targetID,
				Until:    ledger.EventLanded,
				Blocks:   ledger.StepStart,
				Reason:   "injected dependency",
				Met:      false,
				NeverMet: true,
			})
			inj.target = candidateKey{
				Kind: KindDependencyNeverMet,
				Key:  fmt.Sprintf("item/%d/%d/landed/start", waiterID, targetID),
			}
		}
		inj.fix = func(in *judgeInput) {
			for i := range in.Deps[waiterID] {
				if in.Deps[waiterID][i].On == targetID && in.Deps[waiterID][i].Until == ledger.EventLanded {
					in.Deps[waiterID][i].NeverMet = false
				}
			}
		}
		return inj, nil
	}
	return nil, fmt.Errorf("unsupported injection kind %q", kind)
}

type jfUnitTpl int

const (
	jfUnitDispatched jfUnitTpl = iota
	jfUnitDispatchedStarted
	jfUnitSubmitted
	jfUnitReturned
	jfUnitApproved
	jfUnitUnboarded
	jfUnitRework
	jfUnitUnboard
	jfUnitLanded
	jfUnitCompleted
	jfUnitWithdrawn
	jfUnitReopened
	jfUnitReworkUnboard
)

func jfUnitTemplateEvents(tpl jfUnitTpl) []ledger.Event {
	switch tpl {
	case jfUnitDispatched:
		return []ledger.Event{ledger.EventDispatched}
	case jfUnitDispatchedStarted:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted}
	case jfUnitSubmitted:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted}
	case jfUnitReturned:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventReturned}
	case jfUnitApproved:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved}
	case jfUnitUnboarded:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded}
	case jfUnitRework:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventReturned, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved}
	case jfUnitUnboard:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded}
	case jfUnitLanded:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventLanded}
	case jfUnitCompleted:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventCompleted}
	case jfUnitWithdrawn:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventWithdrawn}
	case jfUnitReopened:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventLanded, ledger.EventReopened, ledger.EventDispatched, ledger.EventStarted}
	case jfUnitReworkUnboard:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventReturned, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded, ledger.EventBoarded}
	default:
		return nil
	}
}

func jfUnitTemplateEnded(tpl jfUnitTpl) bool {
	switch tpl {
	case jfUnitLanded, jfUnitCompleted, jfUnitWithdrawn:
		return true
	default:
		return false
	}
}

type jfWorkItemTpl int

const (
	jfWorkStartedOnly jfWorkItemTpl = iota
	jfWorkCompleted
	jfWorkReopened
	jfWorkWithdrawn
	jfWorkReworked
)

func jfWorkItemTemplateEvents(tpl jfWorkItemTpl) []ledger.Event {
	switch tpl {
	case jfWorkStartedOnly:
		return []ledger.Event{ledger.EventStarted}
	case jfWorkCompleted:
		return []ledger.Event{ledger.EventStarted, ledger.EventCompleted}
	case jfWorkReopened:
		return []ledger.Event{ledger.EventStarted, ledger.EventCompleted, ledger.EventReopened, ledger.EventStarted}
	case jfWorkWithdrawn:
		return []ledger.Event{ledger.EventStarted, ledger.EventWithdrawn}
	case jfWorkReworked:
		return []ledger.Event{ledger.EventStarted, ledger.EventCompleted, ledger.EventReopened, ledger.EventStarted, ledger.EventCompleted}
	default:
		return nil
	}
}

type jfTaskTpl int

const (
	jfTaskOpen jfTaskTpl = iota
	jfTaskCompleted
	jfTaskCompletedReopened
	jfTaskWithdrawn
)

func jfTaskTemplateEvents(tpl jfTaskTpl) []ledger.Event {
	switch tpl {
	case jfTaskOpen:
		return nil
	case jfTaskCompleted:
		return []ledger.Event{ledger.EventCompleted}
	case jfTaskCompletedReopened:
		return []ledger.Event{ledger.EventCompleted, ledger.EventReopened}
	case jfTaskWithdrawn:
		return []ledger.Event{ledger.EventWithdrawn}
	default:
		return nil
	}
}

func jfRandomHex(rng *rand.Rand, n int) string {
	const digits = "0123456789abcdef"
	b := make([]byte, n)
	for i := range b {
		b[i] = digits[rng.Intn(len(digits))]
	}
	return string(b)
}

func jfPickTell(rng *rand.Rand) []rules.Role {
	choices := [][]rules.Role{
		{rules.RoleOwner},
		{rules.RoleAssignee},
		{rules.RoleOwner, rules.RoleAssignee},
	}
	return append([]rules.Role(nil), choices[rng.Intn(len(choices))]...)
}

func jfStepPick(rng *rand.Rand) ledger.Step {
	if rng.Intn(2) == 0 {
		return ledger.StepBoard
	}
	return ledger.StepStart
}

func jfUntilFor(kind ledger.Kind, rng *rand.Rand) ledger.Event {
	var choices []ledger.Event
	switch kind {
	case ledger.KindTask:
		choices = []ledger.Event{ledger.EventCompleted}
	case ledger.KindWorkItem:
		choices = []ledger.Event{ledger.EventStarted, ledger.EventCompleted}
	default:
		choices = []ledger.Event{ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventLanded, ledger.EventCompleted}
	}
	return choices[rng.Intn(len(choices))]
}

func jfUnitTemplatePick(rng *rand.Rand) jfUnitTpl {
	return jfUnitTpl(rng.Intn(int(jfUnitReworkUnboard) + 1))
}

func jfRandomWorld(rng *rand.Rand) judgeInput {
	titles := []string{"Clean up config", "Implement validation", "Add tests", "Adjust interfaces", "Fix parsing", "Sync docs"}
	nextTitle := func() string { return titles[rng.Intn(len(titles))] }
	nextIssue := func() int {
		if rng.Intn(5) == 0 {
			return 0
		}
		return 1 + rng.Intn(120)
	}
	t0 := time.Date(2026, time.Month(1+rng.Intn(12)), 1+rng.Intn(28), rng.Intn(24), rng.Intn(60), 0, 0, time.UTC)
	f := newJudgeFixture(t0)

	taskCount := 1 + rng.Intn(2)
	taskIDs := make([]ledger.ItemID, 0, taskCount)
	for i := 0; i < taskCount; i++ {
		taskIDs = append(taskIDs, f.item(ledger.KindTask, 0, nextIssue(), nextTitle()))
	}
	endedTemplates := []jfUnitTpl{jfUnitLanded, jfUnitCompleted, jfUnitWithdrawn}
	activeTemplates := []jfUnitTpl{
		jfUnitDispatched, jfUnitDispatchedStarted, jfUnitSubmitted, jfUnitReturned,
		jfUnitApproved, jfUnitUnboarded, jfUnitRework, jfUnitUnboard,
		jfUnitReopened, jfUnitReworkUnboard,
	}
	unitTemplate := map[ledger.ItemID]jfUnitTpl{}
	taskUnits := map[ledger.ItemID][]ledger.ItemID{}
	unitIDs := []ledger.ItemID{}
	createUnit := func(parent ledger.ItemID, tpl jfUnitTpl) ledger.ItemID {
		id := f.item(ledger.KindUnit, parent, nextIssue(), nextTitle())
		unitTemplate[id] = tpl
		unitIDs = append(unitIDs, id)
		if parent != 0 {
			taskUnits[parent] = append(taskUnits[parent], id)
		}
		return id
	}
	for i := 0; i < 1+rng.Intn(2); i++ {
		createUnit(taskIDs[0], endedTemplates[rng.Intn(len(endedTemplates))])
	}
	for _, tid := range taskIDs[1:] {
		for i := 0; i < rng.Intn(3); i++ {
			createUnit(tid, jfUnitTemplatePick(rng))
		}
	}
	standalone := 1 + rng.Intn(3)
	for i := 0; i < standalone; i++ {
		tpl := activeTemplates[rng.Intn(len(activeTemplates))]
		if i > 0 && rng.Intn(3) == 0 {
			tpl = endedTemplates[rng.Intn(len(endedTemplates))]
		}
		createUnit(0, tpl)
	}
	workItemUnit := map[ledger.ItemID]ledger.ItemID{}
	for _, uid := range unitIDs {
		for i := 0; i < rng.Intn(2); i++ {
			id := f.item(ledger.KindWorkItem, uid, 0, nextTitle())
			workItemUnit[id] = uid
		}
	}
	if len(workItemUnit) == 0 {
		uid := unitIDs[rng.Intn(len(unitIDs))]
		id := f.item(ledger.KindWorkItem, uid, 0, nextTitle())
		workItemUnit[id] = uid
	}

	lastTime := t0
	advanceAt := func(at *time.Time) time.Time {
		*at = at.Add(time.Duration(1+rng.Intn(8)) * time.Minute)
		if at.After(lastTime) {
			lastTime = *at
		}
		return *at
	}

	for _, uid := range unitIDs {
		tpl := unitTemplate[uid]
		at := t0
		emit := func(e ledger.EventRecord) ledger.EventID {
			e.At = advanceAt(&at)
			return f.record(uid, e)
		}
		lastCommit := ""
		for _, ev := range jfUnitTemplateEvents(tpl) {
			if rng.Intn(6) == 0 {
				emit(ledger.EventRecord{Event: ledger.EventReplanned, Note: "plan changed"})
			}
			switch ev {
			case ledger.EventDispatched:
				emit(ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
				if rng.Intn(3) == 0 {
					emit(ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7, Note: "dispatch again"})
				}
			case ledger.EventStarted:
				rec := ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/" + jfRandomHex(rng, 8)}
				if rng.Intn(6) == 0 {
					rec.Backfilled = true
				} else {
					rec.StartMet = joBool(rng.Intn(2) == 0)
				}
				emit(rec)
			case ledger.EventSubmitted:
				commit := ""
				if rng.Intn(5) != 0 {
					commit = jfRandomHex(rng, 40)
				}
				lastCommit = commit
				rec := ledger.EventRecord{Event: ledger.EventSubmitted, Commit: commit}
				if rng.Intn(6) == 0 {
					rec.Backfilled = true
				}
				emit(rec)
			case ledger.EventApproved:
				commit := lastCommit
				if commit != "" && rng.Intn(2) == 0 {
					commit = commit[:7]
				}
				rec := ledger.EventRecord{Event: ledger.EventApproved, Commit: commit}
				if rng.Intn(6) == 0 {
					rec.Backfilled = true
				}
				emit(rec)
			case ledger.EventBoarded:
				rec := ledger.EventRecord{Event: ledger.EventBoarded, Commit: jfRandomHex(rng, 40)}
				if rng.Intn(6) == 0 {
					rec.Backfilled = true
				} else {
					rec.BoardMet = joBool(rng.Intn(2) == 0)
				}
				emit(rec)
			case ledger.EventReturned:
				emit(ledger.EventRecord{Event: ledger.EventReturned, Note: "rework"})
			case ledger.EventUnboarded:
				emit(ledger.EventRecord{Event: ledger.EventUnboarded, Note: "unboard"})
			case ledger.EventLanded:
				emit(ledger.EventRecord{Event: ledger.EventLanded, Commit: jfRandomHex(rng, 40)})
			case ledger.EventCompleted:
				emit(ledger.EventRecord{Event: ledger.EventCompleted, Note: "complete"})
			case ledger.EventWithdrawn:
				emit(ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "withdraw"})
			case ledger.EventReopened:
				emit(ledger.EventRecord{Event: ledger.EventReopened, Note: "continue"})
			default:
				emit(ledger.EventRecord{Event: ev})
			}
		}
	}

	allUnitsEnded := func(task ledger.ItemID) bool {
		units := taskUnits[task]
		if len(units) == 0 {
			return true
		}
		for _, uid := range units {
			if !jfUnitTemplateEnded(unitTemplate[uid]) {
				return false
			}
		}
		return true
	}
	taskTemplate := map[ledger.ItemID]jfTaskTpl{}
	taskTemplate[taskIDs[0]] = jfTaskOpen
	for _, tid := range taskIDs[1:] {
		var options []jfTaskTpl
		if allUnitsEnded(tid) {
			options = []jfTaskTpl{jfTaskOpen, jfTaskCompleted, jfTaskCompletedReopened, jfTaskWithdrawn}
		} else {
			options = []jfTaskTpl{jfTaskOpen, jfTaskCompletedReopened, jfTaskWithdrawn}
		}
		taskTemplate[tid] = options[rng.Intn(len(options))]
	}
	for _, tid := range taskIDs {
		at := t0
		emit := func(e ledger.EventRecord) ledger.EventID {
			e.At = advanceAt(&at)
			return f.record(tid, e)
		}
		for _, ev := range jfTaskTemplateEvents(taskTemplate[tid]) {
			rec := ledger.EventRecord{Event: ev}
			if ev == ledger.EventCompleted {
				if rng.Intn(6) == 0 {
					rec.Backfilled = true
				} else {
					rec.ChildrenEnded = joBool(allUnitsEnded(tid))
				}
			}
			emit(rec)
		}
	}
	for wid := range workItemUnit {
		tpl := jfWorkItemTpl(rng.Intn(int(jfWorkReworked) + 1))
		at := t0
		emit := func(e ledger.EventRecord) ledger.EventID {
			e.At = advanceAt(&at)
			return f.record(wid, e)
		}
		for _, ev := range jfWorkItemTemplateEvents(tpl) {
			rec := ledger.EventRecord{Event: ev}
			if rng.Intn(6) == 0 {
				rec.Backfilled = true
			}
			emit(rec)
		}
	}

	now := lastTime.Add(time.Duration(5+rng.Intn(120)) * time.Minute).Truncate(time.Minute)
	f.in.Now = now
	for s := range f.in.Facts.ReadAt {
		f.in.Facts.ReadAt[s] = now
	}
	f.in.Interval = time.Duration(1+rng.Intn(8)) * time.Minute

	spanWindow := int(now.Sub(t0)/time.Minute) + 120
	if spanWindow < 10 {
		spanWindow = 10
	}
	makeSpan := func() ledger.Span {
		offset := -60 + rng.Intn(spanWindow+1)
		from := t0.Add(time.Duration(offset) * time.Minute)
		to := from.Add(time.Duration(5+rng.Intn(60)) * time.Minute)
		if rng.Intn(6) == 0 {
			to = time.Time{}
		}
		return ledger.Span{From: from, To: to}
	}

	x := newJudgeIndex(f.in)
	var nonEnded []ledger.Item
	for _, it := range f.in.Items {
		if !x.ended(it.ID) {
			nonEnded = append(nonEnded, it)
		}
	}
	if len(nonEnded) == 0 {
		nonEnded = append(nonEnded, f.in.Items...)
	}
	for i := 0; i < 1+rng.Intn(3); i++ {
		it := nonEnded[rng.Intn(len(nonEnded))]
		f.in.Pendings[it.ID] = append(f.in.Pendings[it.ID], makeSpan())
	}
	var blockedCandidates []ledger.Item
	for _, it := range nonEnded {
		if _, ok := jfModelBlockedStep(it.Status); ok {
			blockedCandidates = append(blockedCandidates, it)
		}
	}
	for i := 0; i < 1+rng.Intn(3); i++ {
		var it ledger.Item
		if len(blockedCandidates) > 0 && i == 0 {
			it = blockedCandidates[rng.Intn(len(blockedCandidates))]
		} else {
			it = nonEnded[rng.Intn(len(nonEnded))]
		}
		step, ok := jfModelBlockedStep(it.Status)
		if !ok {
			step = jfStepPick(rng)
		}
		if rng.Intn(2) == 0 {
			step = jfStepPick(rng)
		}
		if f.in.Blocked[it.ID] == nil {
			f.in.Blocked[it.ID] = map[ledger.Step][]ledger.Span{}
		}
		f.in.Blocked[it.ID][step] = append(f.in.Blocked[it.ID][step], makeSpan())
	}
	for _, source := range []external.Source{external.SourceGitHub, external.SourceRemote} {
		dur := time.Duration(5+rng.Intn(30)) * time.Minute
		extra := time.Duration(5+rng.Intn(60)) * time.Minute
		start := now.Add(-(dur + extra))
		f.in.Outages = append(f.in.Outages, external.Outage{Source: source, From: start, To: start.Add(dur)})
	}
	if rng.Intn(2) == 0 {
		start := now.Add(time.Duration(1+rng.Intn(60)) * time.Minute)
		var to time.Time
		if rng.Intn(2) == 0 {
			to = start.Add(time.Duration(5+rng.Intn(30)) * time.Minute)
		}
		f.in.Outages = append(f.in.Outages, external.Outage{Source: external.SourceClone, From: start, To: to})
	}
	totalMinutes := int(now.Sub(t0) / time.Minute)
	if totalMinutes < 1 {
		totalMinutes = 1
	}
	for i := 0; i < 1+rng.Intn(3); i++ {
		switch rng.Intn(3) {
		case 0:
			dur := time.Duration(5+rng.Intn(40)) * time.Minute
			extra := time.Duration(5+rng.Intn(60)) * time.Minute
			end := now.Add(-extra)
			f.in.Gaps = append(f.in.Gaps, ledger.Span{From: end.Add(-dur), To: end})
		case 1:
			age := 1 + rng.Intn(totalMinutes+1)
			f.in.Gaps = append(f.in.Gaps, ledger.Span{From: now.Add(-time.Duration(age) * time.Minute)})
		default:
			start := now.Add(time.Duration(1+rng.Intn(60)) * time.Minute)
			var to time.Time
			if rng.Intn(2) == 0 {
				to = start.Add(time.Duration(5+rng.Intn(30)) * time.Minute)
			}
			f.in.Gaps = append(f.in.Gaps, ledger.Span{From: start, To: to})
		}
	}

	if rng.Intn(2) == 0 {
		startedAt := now.Add(-time.Duration(1+rng.Intn(180)) * time.Minute)
		f.in.Facts.CI = &external.CIRound{Commit: jfRandomHex(rng, 40), StartedAt: startedAt}
	} else {
		failingSince := now.Add(-time.Duration(1+rng.Intn(180)) * time.Minute)
		round := &external.CIRound{
			Commit:     jfRandomHex(rng, 40),
			StartedAt:  failingSince.Add(-5 * time.Minute),
			FinishedAt: failingSince,
			Failed:     []string{"test"},
		}
		f.in.Facts.CI = round
		f.in.Facts.CIFailure = round
		f.in.Facts.CIFailingSince = failingSince
	}

	var waiters []ledger.ItemID
	allIDs := make([]ledger.ItemID, 0, len(f.in.Items))
	for _, it := range f.in.Items {
		allIDs = append(allIDs, it.ID)
		if it.Kind == ledger.KindUnit || it.Kind == ledger.KindWorkItem {
			waiters = append(waiters, it.ID)
		}
	}
	for i := 0; i < rng.Intn(4); i++ {
		if len(waiters) == 0 {
			break
		}
		waiter := waiters[rng.Intn(len(waiters))]
		target := allIDs[rng.Intn(len(allIDs))]
		if target == waiter {
			continue
		}
		tk, ok := x.item(target)
		if !ok {
			continue
		}
		f.in.Deps[waiter] = append(f.in.Deps[waiter], ledger.Dependency{
			On:     target,
			Until:  jfUntilFor(tk.Kind, rng),
			Blocks: jfStepPick(rng),
			Reason: "dependency",
			Met:    true,
		})
	}

	x = newJudgeIndex(f.in)
	var blockingUnits []ledger.ItemID
	for _, it := range f.in.Items {
		if it.Kind == ledger.KindUnit && !x.ended(it.ID) {
			blockingUnits = append(blockingUnits, it.ID)
		}
	}
	raiseConditions := func(id ledger.ItemID) {
		for i := range f.in.Events[id] {
			e := &f.in.Events[id][i]
			if e.Event == ledger.EventStarted && e.StartMet != nil && !*e.StartMet {
				e.StartMet = joBool(true)
			}
			if e.Event == ledger.EventBoarded && e.BoardMet != nil && !*e.BoardMet {
				e.BoardMet = joBool(true)
			}
		}
	}
	if len(blockingUnits) > 0 {
		for i := 0; i < 1+rng.Intn(3); i++ {
			id := blockingUnits[rng.Intn(len(blockingUnits))]
			step := jfStepPick(rng)
			since := t0.Add(time.Duration(rng.Intn(totalMinutes+1)) * time.Minute)
			var deps []ledger.Dependency
			if rng.Intn(2) == 0 {
				target := allIDs[rng.Intn(len(allIDs))]
				if target != id {
					tk, ok := x.item(target)
					if ok {
						d := ledger.Dependency{
							On:     target,
							Until:  jfUntilFor(tk.Kind, rng),
							Blocks: step,
							Reason: "blocks",
							Met:    false,
						}
						deps = append(deps, d)
						f.in.Deps[id] = append(f.in.Deps[id], d)
						raiseConditions(id)
					}
				}
			}
			f.in.Blocking[id] = &ledger.Blocking{Step: step, Dependencies: deps, Since: since}
		}
	}

	var endedItems []ledger.ItemID
	for _, it := range f.in.Items {
		if it.Ended {
			endedItems = append(endedItems, it.ID)
		}
	}
	for _, id := range endedItems {
		if rng.Intn(2) == 0 {
			f.in.Recheck[id] = true
		}
	}
	if len(endedItems) > 0 && len(f.in.Recheck) == 0 {
		f.in.Recheck[endedItems[rng.Intn(len(endedItems))]] = true
	}

	within := []rules.Within{
		{After: string(ledger.EventCreated), Kind: ledger.KindUnit, Expect: []string{string(ledger.EventDispatched)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventReopened), Kind: ledger.KindUnit, Expect: []string{string(ledger.EventDispatched)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventDispatched), Expect: []string{string(ledger.EventStarted)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventStarted), Kind: ledger.KindUnit, Expect: []string{string(ledger.EventSubmitted)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventStarted), Kind: ledger.KindWorkItem, Expect: []string{string(ledger.EventCompleted)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventSubmitted), Expect: []string{string(ledger.EventApproved), string(ledger.EventReturned)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventReturned), Expect: []string{string(ledger.EventStarted)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventApproved), Expect: []string{string(ledger.EventBoarded), string(ledger.EventCompleted)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventBoarded), Expect: []string{string(ledger.EventLanded), string(ledger.EventUnboarded)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: string(ledger.EventUnboarded), Expect: []string{string(ledger.EventStarted), string(ledger.EventBoarded)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: rules.DependencyWaiting, Kind: ledger.KindUnit, Expect: []string{rules.DependenciesMet, rules.BoardDependenciesMet}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: rules.ChildrenEnded, Kind: ledger.KindTask, Expect: []string{string(ledger.EventCompleted)}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: rules.TargetCIStarted, Expect: []string{rules.TargetCIFinished}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
		{After: rules.TargetCIFailed, Expect: []string{rules.TargetCIRecovered}, Limit: rules.Limit{Fixed: time.Hour}, Tell: jfPickTell(rng)},
	}
	rng.Shuffle(len(within), func(i, j int) { within[i], within[j] = within[j], within[i] })
	previous := []rules.Previous{
		{Event: ledger.EventStarted, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventDispatched, ledger.EventReturned, ledger.EventUnboarded, ledger.EventSubmitted, ledger.EventApproved}, Require: rules.DependenciesMet, Tell: jfPickTell(rng)},
		{Event: ledger.EventSubmitted, Previous: []ledger.Event{ledger.EventStarted}, Tell: jfPickTell(rng)},
		{Event: ledger.EventApproved, Previous: []ledger.Event{ledger.EventSubmitted}, SameCommit: true, Tell: jfPickTell(rng)},
		{Event: ledger.EventReturned, Previous: []ledger.Event{ledger.EventSubmitted, ledger.EventApproved, ledger.EventUnboarded}, Tell: jfPickTell(rng)},
		{Event: ledger.EventBoarded, Previous: []ledger.Event{ledger.EventApproved, ledger.EventUnboarded}, Require: rules.BoardDependenciesMet, Tell: jfPickTell(rng)},
		{Event: ledger.EventLanded, Previous: []ledger.Event{ledger.EventBoarded}, Tell: jfPickTell(rng)},
		{Event: ledger.EventCompleted, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventApproved}, Tell: jfPickTell(rng)},
		{Event: ledger.EventCompleted, Kind: ledger.KindTask, Require: rules.ChildrenEnded, Tell: jfPickTell(rng)},
	}
	rng.Shuffle(len(previous), func(i, j int) { previous[i], previous[j] = previous[j], previous[i] })
	f.in.Rules = &rules.Rules{Within: within, Previous: previous}
	evals := jfModelEvals(f.in, newJudgeIndex(f.in))

	if len(evals) > 0 {
		order := rng.Perm(len(evals))
		count := 1 + rng.Intn(3)
		if count > len(order) {
			count = len(order)
		}
		for i := 0; i < count; i++ {
			ev := evals[order[i]]
			key := candidateKey{Kind: KindOverdue, Key: jfModelKey(ev.rule, ev.itemID)}
			var d time.Time
			if !ev.start.IsZero() && now.After(ev.start) {
				total := int(now.Sub(ev.start) / time.Minute)
				if total < 0 {
					total = 0
				}
				if rng.Intn(3) == 0 {
					d = ev.start.Add(-time.Duration(1+rng.Intn(30)) * time.Minute)
				} else {
					d = ev.start.Add(time.Duration(rng.Intn(total+1)) * time.Minute)
				}
			} else {
				d = t0.Add(time.Duration(rng.Intn(totalMinutes+1)) * time.Minute)
			}
			f.in.Dismissed[key] = d
		}
	}

	var eligible []int
	seenRule := map[int]bool{}
	for _, ev := range evals {
		if seenRule[ev.ruleIdx] {
			continue
		}
		r := within[ev.ruleIdx]
		if r.Kind != "" || r.After == rules.TargetCIStarted || r.After == rules.TargetCIFailed {
			seenRule[ev.ruleIdx] = true
			eligible = append(eligible, ev.ruleIdx)
		}
	}
	sort.Ints(eligible)
	multiplierIdx := -1
	if len(eligible) > 0 {
		multiplierIdx = eligible[rng.Intn(len(eligible))]
	} else {
		for i, r := range within {
			if r.Kind != "" || r.After == rules.TargetCIStarted || r.After == rules.TargetCIFailed {
				multiplierIdx = i
				break
			}
		}
	}
	if multiplierIdx >= 0 {
		within[multiplierIdx].Limit = rules.Limit{Times: 3}
	}

	for ri := range within {
		hasEval := false
		maxElapsed := time.Duration(0)
		for _, ev := range evals {
			if ev.ruleIdx != ri {
				continue
			}
			hasEval = true
			if el := jfModelElapsed(f.in, ev); el > maxElapsed {
				maxElapsed = el
			}
		}
		r := within[ri]
		if r.Limit.Times == 0 {
			var fixed time.Duration
			if !hasEval {
				fixed = time.Duration(30+rng.Intn(300)) * time.Minute
			} else {
				margin := time.Duration(0)
				if rng.Intn(2) == 0 {
					margin = time.Duration(1+rng.Intn(45)) * time.Minute
				}
				fixed = maxElapsed + margin
			}
			r.Limit = rules.Limit{Fixed: fixed}
			within[ri] = r
			continue
		}
		margin := time.Duration(0)
		if rng.Intn(2) == 0 {
			margin = time.Duration(1+rng.Intn(45)) * time.Minute
		}
		target := maxElapsed + margin
		if !hasEval {
			target = time.Duration(60+rng.Intn(180)) * time.Minute
		}
		targetMinutes := int64(0)
		if target > 0 {
			targetMinutes = int64((target + time.Minute - 1) / time.Minute)
		}
		project := r.After == rules.TargetCIStarted || r.After == rules.TargetCIFailed
		if rng.Intn(2) == 0 {
			medianMinutes := (targetMinutes + 2) / 3
			u := usual{Median: time.Duration(medianMinutes) * time.Minute, Count: 5 + rng.Intn(3)}
			var atLeast time.Duration
			if targetMinutes > 0 && rng.Intn(2) == 0 {
				atLeast = time.Duration(rng.Int63n(targetMinutes+1)) * time.Minute
			}
			if project {
				f.in.UsualCI = u
			} else {
				f.in.Usual[usualKey{Kind: r.Kind, From: ledger.Event(r.After), To: strings.Join(r.Expect, ",")}] = u
			}
			r.Limit = rules.Limit{Times: 3, AtLeast: atLeast}
		} else {
			u := usual{Median: time.Duration(1+rng.Intn(60)) * time.Minute, Count: rng.Intn(5)}
			if project {
				f.in.UsualCI = u
			} else {
				f.in.Usual[usualKey{Kind: r.Kind, From: ledger.Event(r.After), To: strings.Join(r.Expect, ",")}] = u
			}
			r.Limit = rules.Limit{Times: 3, AtLeast: time.Duration(targetMinutes) * time.Minute}
		}
		within[ri] = r
	}
	return f.in
}

func jfCheckCorrection(base judgeInput, kind Kind, companionKind Kind, rng *rand.Rand) error {
	targetInj, err := jfMakeInjection(base, kind, rng)
	if err != nil {
		return fmt.Errorf("make target injection %s: %w", kind, err)
	}
	companionInj, err := jfMakeInjection(base, companionKind, rng)
	if err != nil {
		return fmt.Errorf("make companion injection %s: %w", companionKind, err)
	}
	multi := jfCloneInput(base)
	targetInj.apply(&multi)
	companionInj.apply(&multi)
	before := judgeFlow(multi)
	modelBefore := jfModelKeys(multi)
	if err := jfCheckModelMatch(before, modelBefore); err != nil {
		return fmt.Errorf("before model mismatch: %w", err)
	}
	targetIdx := -1
	for i, c := range before.Found {
		if c.Kind == targetInj.target.Kind && c.Key == targetInj.target.Key {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return fmt.Errorf("target candidate %+v missing before correction: Found=%+v", targetInj.target, before.Found)
	}
	baseCount := len(jfModelKeys(base))
	if len(before.Found) < baseCount+2 {
		return fmt.Errorf("input before correction has only %d candidate, want base %d plus another anomaly besides %+v", len(before.Found), baseCount, targetInj.target)
	}
	corrected := jfCloneInput(multi)
	targetInj.fix(&corrected)
	after := judgeFlow(corrected)
	if len(after.Frozen) != 0 {
		return fmt.Errorf("after Frozen=%+v, want none", after.Frozen)
	}
	want := make([]candidate, 0, len(before.Found)-1)
	want = append(want, before.Found[:targetIdx]...)
	want = append(want, before.Found[targetIdx+1:]...)
	if !reflect.DeepEqual(after.Found, want) {
		return fmt.Errorf("after correction Found=%+v, want before minus target %+v", after.Found, want)
	}
	return nil
}

// TestJudgeFlowRandomCombinations checks randomly generated ledgers and rules
// against an independent minute-counting model, single violations of each kind,
// corrections in the presence of another anomaly, and controls dropping one kind.
func TestJudgeFlowRandomCombinations(t *testing.T) {
	t.Parallel()
	kinds := []Kind{
		KindDependencyNeverMet,
		KindOverdue,
		KindPreviousMismatch,
		KindCommitMismatch,
		KindConditionUnmet,
	}
	for i := 0; i < jfRandomIterations; i++ {
		seed := jfRandomSeedBase + int64(i)
		rng := rand.New(rand.NewSource(seed))
		base := jfRandomWorld(rng)
		for _, it := range base.Items {
			if it.Kind == ledger.KindTask && len(base.Deps[it.ID]) != 0 {
				t.Fatalf("seed %d: task %d has dependencies %+v", seed, it.ID, base.Deps[it.ID])
			}
		}
		if err := jfCheckBase(base, judgeFlow); err != nil {
			t.Fatalf("seed %d base: %v\ninput=%+v", seed, err, base)
		}
		for ki, kind := range kinds {
			injectRng := rand.New(rand.NewSource(seed*100 + int64(ki+1)))
			inj, err := jfMakeInjection(base, kind, injectRng)
			if err != nil {
				t.Fatalf("seed %d kind %s: make injection: %v", seed, kind, err)
			}
			single := jfCloneInput(base)
			inj.apply(&single)
			got := judgeFlow(single)
			if err := jfCheckModelMatch(got, jfModelKeys(single)); err != nil {
				t.Fatalf("seed %d kind %s single model mismatch: %v\ninput=%+v", seed, kind, err, single)
			}
			baseCount := len(jfModelKeys(base))
			if err := jfCheckSingle(got, inj.target, baseCount); err != nil {
				t.Fatalf("seed %d kind %s single violation: %v\ninput=%+v", seed, kind, err, single)
			}
			if err := jfCheckSingle(jfDropKind(kind)(single), inj.target, baseCount); err == nil {
				t.Fatalf("seed %d kind %s: control dropping kind passed, want failure\ninput=%+v", seed, kind, single)
			}
			companion := kinds[(ki+1+injectRng.Intn(len(kinds)-1))%len(kinds)]
			if companion == kind {
				companion = kinds[(ki+1)%len(kinds)]
			}
			corrRng := rand.New(rand.NewSource(seed*100 + int64(ki+11)))
			if err := jfCheckCorrection(base, kind, companion, corrRng); err != nil {
				t.Fatalf("seed %d kind %s companion %s correction: %v\ninput=%+v", seed, kind, companion, err, base)
			}
		}
	}
}
