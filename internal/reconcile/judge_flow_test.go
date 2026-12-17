package reconcile

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func jfFindCandidate(t *testing.T, j judgement, kind Kind, key string) candidate {
	t.Helper()
	var matches []candidate
	for _, c := range j.Found {
		if c.Kind == kind && c.Key == key {
			matches = append(matches, c)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("Found = %+v, want one %s %q", j.Found, kind, key)
	}
	return matches[0]
}

func jfWantNone(t *testing.T, j judgement) {
	t.Helper()
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("judgement = %+v, want no candidates and no frozen kinds", j)
	}
}

func jfLastEventID(in judgeInput, item ledger.ItemID) ledger.EventID {
	evs := in.Events[item]
	if len(evs) == 0 {
		return 0
	}
	return evs[len(evs)-1].ID
}

// TestJudgeFlowDependencyNeverMet checks dependency-never-met candidates, their
// text, basis, cross-project names, backfill removal, and ended waiters.
func TestJudgeFlowDependencyNeverMet(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("counterpart withdrawn", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 13, "撤回的单元")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(target, ledger.EventRecord{Event: ledger.EventStarted})
		targetLast := f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
		waiter := f.item(ledger.KindUnit, 0, 14, "等待的单元")
		waiterLast := jfLastEventID(f.in, waiter)
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventLanded,
			Blocks:   ledger.StepStart,
			Reason:   "等落地",
			Met:      false,
			NeverMet: true,
		}}

		j := judgeFlow(f.in)
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		key := fmt.Sprintf("item/%d/%d/landed/start", waiter, target)
		c := jfFindCandidate(t, j, KindDependencyNeverMet, key)
		if c.Project != f.in.Project.ID || c.Item != waiter {
			t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, waiter)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("Tell = %+v, want owner", c.Tell)
		}
		wantBasis := fmt.Sprintf("waiter:%d;on:%d", waiterLast, targetLast)
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		wantText := fmt.Sprintf("单元 %d（example/app#14 等待的单元）等待单元 %d（example/app#13 撤回的单元）变为已落地：对方已撤回", waiter, target)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
		if c.Tips != nil || c.Sources != nil || c.Grace {
			t.Errorf("candidate fields = %+v, want no tips or sources and no grace", c)
		}
	})

	t.Run("ended without required event", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 13, "直接完成的单元")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		targetLast := f.record(target, ledger.EventRecord{Event: ledger.EventCompleted})
		waiter := f.item(ledger.KindUnit, 0, 14, "等待的单元")
		waiterLast := jfLastEventID(f.in, waiter)
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventLanded,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}

		j := judgeFlow(f.in)
		key := fmt.Sprintf("item/%d/%d/landed/start", waiter, target)
		c := jfFindCandidate(t, j, KindDependencyNeverMet, key)
		wantBasis := fmt.Sprintf("waiter:%d;on:%d", waiterLast, targetLast)
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		wantText := fmt.Sprintf("单元 %d（example/app#14 等待的单元）等待单元 %d（example/app#13 直接完成的单元）变为已落地：对方没有经过已落地就结束了，状态是已完成", waiter, target)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("required event recorded then undone", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 13, "退回的单元")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(target, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(target, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventApproved, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventBoarded, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventReturned, Note: "返工"})
		targetLast := f.record(target, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		waiter := f.item(ledger.KindUnit, 0, 14, "等待的单元")
		waiterLast := jfLastEventID(f.in, waiter)
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventApproved,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}

		j := judgeFlow(f.in)
		key := fmt.Sprintf("item/%d/%d/approved/start", waiter, target)
		c := jfFindCandidate(t, j, KindDependencyNeverMet, key)
		if c.Basis != fmt.Sprintf("waiter:%d;on:%d", waiterLast, targetLast) {
			t.Errorf("Basis = %q, want waiter %d and target %d", c.Basis, waiterLast, targetLast)
		}
		wantText := fmt.Sprintf("单元 %d（example/app#14 等待的单元）等待单元 %d（example/app#13 退回的单元）变为已批准：对方已批准过，后来被退回取消了，状态是已落地", waiter, target)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("work item required event recorded then undone", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		unit3 := f.item(ledger.KindUnit, 0, 3, "单元")
		workItem4 := f.item(ledger.KindWorkItem, unit3, 0, "工作项标题")
		f.record(unit3, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(workItem4, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(workItem4, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(workItem4, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(unit3, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		waiter := f.item(ledger.KindUnit, 0, 5, "等待的单元")
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       workItem4,
			Until:    ledger.EventCompleted,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}

		j := judgeFlow(f.in)
		key := fmt.Sprintf("item/%d/%d/completed/start", waiter, workItem4)
		c := jfFindCandidate(t, j, KindDependencyNeverMet, key)
		wantText := fmt.Sprintf("单元 %d（example/app#5 等待的单元）等待工作项 %d（工作项标题）变为已完成：工作项已完成过，后来被再次开工取消了，所属单元 %d（example/app#3 单元）已经结束，状态是已落地",
			waiter, workItem4, unit3)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("work item unrecorded while unit landed", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		f.nextItem = 11
		unit12 := f.item(ledger.KindUnit, 0, 45, "实现配置校验")
		f.record(unit12, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(unit12, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(unit12, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		f.record(unit12, ledger.EventRecord{Event: ledger.EventApproved, Commit: "1111111"})
		unitLast := f.record(unit12, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		workItem13 := f.item(ledger.KindWorkItem, unit12, 0, "工作项标题")
		unit14 := f.item(ledger.KindUnit, 0, 46, "等工作项")
		workItemLast := jfLastEventID(f.in, workItem13)
		waiterLast := jfLastEventID(f.in, unit14)
		f.in.Deps[unit14] = []ledger.Dependency{{
			On:       workItem13,
			Until:    ledger.EventCompleted,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}

		j := judgeFlow(f.in)
		key := fmt.Sprintf("item/%d/%d/completed/start", unit14, workItem13)
		c := jfFindCandidate(t, j, KindDependencyNeverMet, key)
		wantBasis := fmt.Sprintf("waiter:%d;on:%d;unit:%d", waiterLast, workItemLast, unitLast)
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		wantText := fmt.Sprintf("单元 %d（example/app#46 等工作项）等待工作项 %d（工作项标题）变为已完成：工作项没有登记已完成，所属单元 %d（example/app#45 实现配置校验）已经结束，状态是已落地",
			unit14, workItem13, unit12)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("Tell = %+v, want owner", c.Tell)
		}

		f.record(workItem13, ledger.EventRecord{Event: ledger.EventCompleted})
		f.in.Deps[unit14][0].Met = true
		f.in.Deps[unit14][0].NeverMet = false
		jfWantNone(t, judgeFlow(f.in))
	})

	t.Run("cross-project work item", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		f.in.Names[2] = "other/repo"
		f.in.Others[90] = ledger.Item{
			ID:      90,
			Project: 2,
			Kind:    ledger.KindUnit,
			Issue:   6,
			Title:   "对方单元",
			Status:  ledger.EventLanded,
			Ended:   true,
		}
		f.in.Others[100] = ledger.Item{
			ID:      100,
			Project: 2,
			Parent:  90,
			Kind:    ledger.KindWorkItem,
			Issue:   7,
			Title:   "对方工作项",
			Status:  ledger.EventCreated,
		}
		f.in.Events[100] = []ledger.EventRecord{{
			ID:    1001,
			Item:  100,
			Event: ledger.EventCreated,
		}}
		f.in.Events[90] = []ledger.EventRecord{
			{ID: 1002, Item: 90, Event: ledger.EventCreated},
			{ID: 1003, Item: 90, Event: ledger.EventLanded},
		}
		waiter := f.item(ledger.KindUnit, 0, 14, "等待方")
		waiterLast := jfLastEventID(f.in, waiter)
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       100,
			Until:    ledger.EventCompleted,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}

		j := judgeFlow(f.in)
		key := fmt.Sprintf("item/%d/100/completed/start", waiter)
		c := jfFindCandidate(t, j, KindDependencyNeverMet, key)
		if c.Project != f.in.Project.ID || c.Item != waiter {
			t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, waiter)
		}
		wantBasis := fmt.Sprintf("waiter:%d;on:1001;unit:1003", waiterLast)
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		wantText := fmt.Sprintf("单元 %d（example/app#14 等待方）等待工作项 100（other/repo#7 对方工作项）变为已完成：工作项没有登记已完成，所属单元 90（other/repo#6 对方单元）已经结束，状态是已落地", waiter)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("ended waiters are skipped", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 10, "对方")
		f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
		waiter := f.item(ledger.KindUnit, 0, 11, "已结束的等待方")
		f.record(waiter, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventLanded,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}
		jfWantNone(t, judgeFlow(f.in))

		f2 := newJudgeFixture(now)
		f2.in.Rules = &rules.Rules{}
		unit := f2.item(ledger.KindUnit, 0, 10, "所属单元")
		f2.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f2.record(unit, ledger.EventRecord{Event: ledger.EventLanded})
		workItem := f2.item(ledger.KindWorkItem, unit, 0, "未完成工作项")
		target2 := f2.item(ledger.KindUnit, 0, 11, "对方")
		f2.record(target2, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f2.in.Deps[workItem] = []ledger.Dependency{{
			On:       target2,
			Until:    ledger.EventCompleted,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}
		jfWantNone(t, judgeFlow(f2.in))
	})
}

// TestJudgeFlowRulesNil checks that a missing rules file freezes the four rule
// kinds while dependency-never-met is still judged.
func TestJudgeFlowRulesNil(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	target := f.item(ledger.KindUnit, 0, 12, "撤回的单元")
	f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
	waiter := f.item(ledger.KindUnit, 0, 13, "等待的单元")
	f.in.Deps[waiter] = []ledger.Dependency{{
		On:       target,
		Until:    ledger.EventLanded,
		Blocks:   ledger.StepStart,
		Met:      false,
		NeverMet: true,
	}}

	f.in.Rules = nil
	j := judgeFlow(f.in)
	key := fmt.Sprintf("item/%d/%d/landed/start", waiter, target)
	jfFindCandidate(t, j, KindDependencyNeverMet, key)
	wantFrozen := []candidateKey{
		{Kind: KindCommitMismatch},
		{Kind: KindConditionUnmet},
		{Kind: KindOverdue},
		{Kind: KindPreviousMismatch},
	}
	if !reflect.DeepEqual(j.Frozen, wantFrozen) {
		t.Fatalf("Frozen = %+v, want %+v", j.Frozen, wantFrozen)
	}

	f.in.Rules = &rules.Rules{}
	j = judgeFlow(f.in)
	jfFindCandidate(t, j, KindDependencyNeverMet, key)
	if len(j.Frozen) != 0 {
		t.Fatalf("Frozen = %+v, want none for an empty rule set", j.Frozen)
	}
}

// TestJudgeFlowMergeSort checks that all five kinds are merged and Found is
// sorted by kind and key.
func TestJudgeFlowMergeSort(t *testing.T) {
	t.Parallel()
	base := judgeSharedNow()
	f := newJudgeFixture(base)
	const (
		commit1 = "1111111111111111111111111111111111111111"
		commit2 = "2222222222222222222222222222222222222222"
	)

	uOverdue := f.item(ledger.KindUnit, 0, 1, "超时单元")
	f.record(uOverdue, ledger.EventRecord{Event: ledger.EventDispatched})
	uPrev := f.item(ledger.KindUnit, 0, 2, "次序单元")
	uPrevApproved := f.record(uPrev, ledger.EventRecord{Event: ledger.EventApproved})
	uCommit := f.item(ledger.KindUnit, 0, 3, "提交单元")
	f.record(uCommit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: commit1})
	uCommitApproved := f.record(uCommit, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit2})
	uCond := f.item(ledger.KindUnit, 0, 4, "条件单元")
	target := f.item(ledger.KindUnit, 0, 5, "依赖对象")
	f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
	f.record(uCond, ledger.EventRecord{Event: ledger.EventDispatched})
	uCondStarted := f.record(uCond, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
	w1 := f.item(ledger.KindUnit, 0, 6, "等待一")
	w2 := f.item(ledger.KindUnit, 0, 7, "等待二")

	f.in.Deps[uCond] = []ledger.Dependency{{
		On:     target,
		Until:  ledger.EventLanded,
		Blocks: ledger.StepStart,
		Met:    false,
	}}
	f.in.Deps[w2] = []ledger.Dependency{{
		On:       target,
		Until:    ledger.EventLanded,
		Blocks:   ledger.StepStart,
		Met:      false,
		NeverMet: true,
	}}
	f.in.Deps[w1] = []ledger.Dependency{{
		On:       target,
		Until:    ledger.EventLanded,
		Blocks:   ledger.StepStart,
		Met:      false,
		NeverMet: true,
	}}
	f.in.Rules = &rules.Rules{
		Within: []rules.Within{{
			After:  string(ledger.EventDispatched),
			Kind:   ledger.KindUnit,
			Expect: []string{string(ledger.EventStarted)},
			Limit:  rules.Limit{Fixed: time.Hour},
			Tell:   []rules.Role{rules.RoleOwner},
		}},
		Previous: []rules.Previous{
			{
				Event:      ledger.EventApproved,
				Kind:       ledger.KindUnit,
				Previous:   []ledger.Event{ledger.EventSubmitted},
				SameCommit: true,
				Tell:       []rules.Role{rules.RoleOwner},
			},
			{
				Event:    ledger.EventStarted,
				Kind:     ledger.KindUnit,
				Previous: []ledger.Event{ledger.EventDispatched},
				Require:  rules.DependenciesMet,
				Tell:     []rules.Role{rules.RoleOwner},
			},
		},
	}
	slices.Reverse(f.in.Items)
	f.advance(2 * time.Hour)

	j := judgeFlow(f.in)
	if len(j.Frozen) != 0 {
		t.Fatalf("Frozen = %+v, want none", j.Frozen)
	}
	want := []candidateKey{
		{Kind: KindCommitMismatch, Key: fmt.Sprintf("event/%d", uCommitApproved)},
		{Kind: KindConditionUnmet, Key: fmt.Sprintf("event/%d", uCondStarted)},
		{Kind: KindDependencyNeverMet, Key: fmt.Sprintf("item/%d/%d/landed/start", w1, target)},
		{Kind: KindDependencyNeverMet, Key: fmt.Sprintf("item/%d/%d/landed/start", w2, target)},
		{Kind: KindOverdue, Key: fmt.Sprintf("dispatched/unit/started/owner/item/%d", uOverdue)},
		{Kind: KindPreviousMismatch, Key: fmt.Sprintf("event/%d", uPrevApproved)},
	}
	got := make([]candidateKey, len(j.Found))
	for i, c := range j.Found {
		got[i] = c.candidateKey
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Found keys = %+v, want %+v", got, want)
	}
}
