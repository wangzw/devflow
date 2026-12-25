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
		target := f.item(ledger.KindUnit, 0, 13, "Withdrawn unit")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(target, ledger.EventRecord{Event: ledger.EventStarted})
		targetLast := f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
		waiter := f.item(ledger.KindUnit, 0, 14, "Waiting unit")
		waiterLast := jfLastEventID(f.in, waiter)
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventLanded,
			Blocks:   ledger.StepStart,
			Reason:   "wait for landing",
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
		wantText := fmt.Sprintf("Unit %d (example/app#14 Waiting unit) waits for Unit %d (example/app#13 Withdrawn unit) to become Landed: the dependency target was withdrawn", waiter, target)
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
		target := f.item(ledger.KindUnit, 0, 13, "Directly completed unit")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		targetLast := f.record(target, ledger.EventRecord{Event: ledger.EventCompleted})
		waiter := f.item(ledger.KindUnit, 0, 14, "Waiting unit")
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
		wantText := fmt.Sprintf("Unit %d (example/app#14 Waiting unit) waits for Unit %d (example/app#13 Directly completed unit) to become Landed: the dependency target ended without reaching Landed; status is Completed", waiter, target)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("required event recorded then undone", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 13, "Returned unit")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(target, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(target, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventApproved, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventBoarded, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventReturned, Note: "rework"})
		targetLast := f.record(target, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		waiter := f.item(ledger.KindUnit, 0, 14, "Waiting unit")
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
		wantText := fmt.Sprintf("Unit %d (example/app#14 Waiting unit) waits for Unit %d (example/app#13 Returned unit) to become Approved: the dependency target reached Approved, then was undone by return; status is Landed", waiter, target)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("boarded target unboarded then completed", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 13, "Unboarded unit")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(target, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(target, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventApproved, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventBoarded, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "segment canceled"})
		f.record(target, ledger.EventRecord{Event: ledger.EventCompleted})
		waiter := f.item(ledger.KindUnit, 0, 14, "Waiting unit")
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventBoarded,
			Blocks:   ledger.StepBoard,
			Met:      false,
			NeverMet: true,
		}}

		j := judgeFlow(f.in)
		key := fmt.Sprintf("item/%d/%d/boarded/board", waiter, target)
		c := jfFindCandidate(t, j, KindDependencyNeverMet, key)
		wantText := fmt.Sprintf("Unit %d (example/app#14 Waiting unit) waits for Unit %d (example/app#13 Unboarded unit) to become Boarded: the dependency target reached Boarded, then was undone by unboarding; status is Completed", waiter, target)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("boarded target landed without boarding then reopened", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 13, "Reopened unit")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(target, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(target, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventApproved, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		f.record(target, ledger.EventRecord{Event: ledger.EventReopened, Note: "merged by mistake"})
		f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "abandoned"})
		waiter := f.item(ledger.KindUnit, 0, 14, "Waiting unit")
		f.in.Deps[waiter] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventBoarded,
			Blocks:   ledger.StepBoard,
			Met:      false,
			NeverMet: true,
		}}

		j := judgeFlow(f.in)
		key := fmt.Sprintf("item/%d/%d/boarded/board", waiter, target)
		c := jfFindCandidate(t, j, KindDependencyNeverMet, key)
		wantText := fmt.Sprintf("Unit %d (example/app#14 Waiting unit) waits for Unit %d (example/app#13 Reopened unit) to become Boarded: the dependency target reached Landed, then was undone by reopen; status is Withdrawn", waiter, target)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("work item required event recorded then undone", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		unit3 := f.item(ledger.KindUnit, 0, 3, "Unit")
		workItem4 := f.item(ledger.KindWorkItem, unit3, 0, "Work item title")
		f.record(unit3, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(workItem4, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(workItem4, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(workItem4, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(unit3, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		waiter := f.item(ledger.KindUnit, 0, 5, "Waiting unit")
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
		wantText := fmt.Sprintf("Unit %d (example/app#5 Waiting unit) waits for Work item %d (Work item title) to become Completed: the work item reached Completed, then was undone by restart; its Unit %d (example/app#3 Unit) has ended with status Landed",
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
		unit12 := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit12, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(unit12, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(unit12, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		f.record(unit12, ledger.EventRecord{Event: ledger.EventApproved, Commit: "1111111"})
		unitLast := f.record(unit12, ledger.EventRecord{Event: ledger.EventLanded, Commit: "1111111"})
		workItem13 := f.item(ledger.KindWorkItem, unit12, 0, "Work item title")
		unit14 := f.item(ledger.KindUnit, 0, 46, "Waiting on work item")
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
		wantText := fmt.Sprintf("Unit %d (example/app#46 Waiting on work item) waits for Work item %d (Work item title) to become Completed: the work item never recorded Completed and its Unit %d (example/app#45 Implement config validation) has ended with status Landed",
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
			Title:   "Other unit",
			Status:  ledger.EventLanded,
			Ended:   true,
		}
		f.in.Others[100] = ledger.Item{
			ID:      100,
			Project: 2,
			Parent:  90,
			Kind:    ledger.KindWorkItem,
			Issue:   7,
			Title:   "Other work item",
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
		waiter := f.item(ledger.KindUnit, 0, 14, "Waiter")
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
		wantText := fmt.Sprintf("Unit %d (example/app#14 Waiter) waits for Work item 100 (other/repo#7 Other work item) to become Completed: the work item never recorded Completed and its Unit 90 (other/repo#6 Other unit) has ended with status Landed", waiter)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("ended waiters are skipped", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 10, "Other item")
		f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
		waiter := f.item(ledger.KindUnit, 0, 11, "Ended waiter")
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
		unit := f2.item(ledger.KindUnit, 0, 10, "Owning unit")
		f2.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f2.record(unit, ledger.EventRecord{Event: ledger.EventLanded})
		workItem := f2.item(ledger.KindWorkItem, unit, 0, "Unfinished work item")
		target2 := f2.item(ledger.KindUnit, 0, 11, "Other item")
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

// TestJudgeFlowRulesNil checks that a missing rules file freezes the twelve rule
// kinds while dependency-never-met is still judged.
func TestJudgeFlowRulesNil(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	target := f.item(ledger.KindUnit, 0, 12, "Withdrawn unit")
	f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
	waiter := f.item(ledger.KindUnit, 0, 13, "Waiting unit")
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
		{Kind: KindApprovalContentChanged},
		{Kind: KindCommitMismatch},
		{Kind: KindConditionUnmet},
		{Kind: KindContentIncorrect},
		{Kind: KindLongDependencyChain},
		{Kind: KindOverLimit},
		{Kind: KindOverdue},
		{Kind: KindParallelismImbalance},
		{Kind: KindPreviousMismatch},
		{Kind: KindSharedIdlePrerequisite},
		{Kind: KindSizeDrift},
		{Kind: KindTaskCloseoutGate},
		{Kind: KindWaitOverdue},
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

	uOverdue := f.item(ledger.KindUnit, 0, 1, "Overdue unit")
	f.record(uOverdue, ledger.EventRecord{Event: ledger.EventDispatched})
	uPrev := f.item(ledger.KindUnit, 0, 2, "Order unit")
	uPrevApproved := f.record(uPrev, ledger.EventRecord{Event: ledger.EventApproved})
	uCommit := f.item(ledger.KindUnit, 0, 3, "Commit unit")
	f.record(uCommit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: commit1})
	uCommitApproved := f.record(uCommit, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit2})
	uCond := f.item(ledger.KindUnit, 0, 4, "Condition unit")
	target := f.item(ledger.KindUnit, 0, 5, "Dependency target")
	f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
	f.record(uCond, ledger.EventRecord{Event: ledger.EventDispatched})
	uCondStarted := f.record(uCond, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
	w1 := f.item(ledger.KindUnit, 0, 6, "Waiting one")
	w2 := f.item(ledger.KindUnit, 0, 7, "Waiting two")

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
