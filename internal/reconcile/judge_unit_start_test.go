package reconcile

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func unitStartFindCandidate(t *testing.T, j judgement, unit ledger.ItemID) candidate {
	t.Helper()
	return jfFindCandidate(t, j, KindUnitStartDependencyGap, fmt.Sprintf("item/%d", unit))
}

func unitStartHasCandidate(j judgement, unit ledger.ItemID) bool {
	key := fmt.Sprintf("item/%d", unit)
	for _, c := range j.Found {
		if c.Kind == KindUnitStartDependencyGap && c.Key == key {
			return true
		}
	}
	return false
}

func unitStartWantNoCandidate(t *testing.T, j judgement, unit ledger.ItemID) {
	t.Helper()
	if unitStartHasCandidate(j, unit) {
		t.Fatalf("Found = %+v, want no unit-start-dependency-gap for unit %d", j.Found, unit)
	}
}

func unitStartAddStartDep(f *judgeFixture, waiter, on ledger.ItemID, until ledger.Event) {
	f.in.Deps[waiter] = append(f.in.Deps[waiter], ledger.Dependency{
		On:     on,
		Until:  until,
		Blocks: ledger.StepStart,
		Reason: "wait for start",
		Met:    false,
	})
}

func unitStartBlockedFixture(now time.Time) (*judgeFixture, ledger.ItemID, ledger.ItemID, ledger.ItemID) {
	f := newJudgeFixture(now)
	f.in.Rules = &rules.Rules{}
	target := f.item(ledger.KindUnit, 0, 349, "Prerequisite")
	unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	wi := f.item(ledger.KindWorkItem, unit, 0, "Blocked work item")
	unitStartAddStartDep(f, wi, target, ledger.EventLanded)
	return f, target, unit, wi
}

// TestJudgeUnitStartDependencyGapActual351Shape checks that the real #351
// shape, where work item 58 has no recorded start dependency, is not reported.
func TestJudgeUnitStartDependencyGapActual351Shape(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	f.in.Rules = &rules.Rules{}
	f.nextItem = 10
	target := f.item(ledger.KindUnit, 0, 349, "Prerequisite")
	f.nextItem = 21
	unit := f.item(ledger.KindUnit, 0, 351, "Complete unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	f.nextItem = 52
	var wis []ledger.ItemID
	for i := 0; i < 6; i++ {
		wis = append(wis, f.item(ledger.KindWorkItem, unit, 0, fmt.Sprintf("WI%d", i+1)))
	}
	for _, wi := range wis[:5] {
		unitStartAddStartDep(f, wi, target, ledger.EventLanded)
	}
	if len(f.in.Deps[wis[5]]) != 0 {
		t.Fatalf("WI6 dependencies = %+v, want none", f.in.Deps[wis[5]])
	}
	j := judgeFlow(f.in)
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("judgement = %+v, want no candidates and no frozen kinds", j)
	}
}

// TestJudgeUnitStartDependencyGapFullBlockedVariant checks the synthetic
// all-blocked #351 variant and the exact candidate fields.
func TestJudgeUnitStartDependencyGapFullBlockedVariant(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	f.in.Rules = &rules.Rules{}
	f.nextItem = 10
	target := f.item(ledger.KindUnit, 0, 349, "Prerequisite")
	f.nextItem = 21
	unit := f.item(ledger.KindUnit, 0, 351, "Complete unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	f.nextItem = 52
	var wis []ledger.ItemID
	for i := 0; i < 6; i++ {
		wis = append(wis, f.item(ledger.KindWorkItem, unit, 0, fmt.Sprintf("WI%d", i+1)))
	}
	for _, wi := range wis[:5] {
		unitStartAddStartDep(f, wi, target, ledger.EventLanded)
	}
	// Chain the last work item behind WI5, so every active item has its own
	// direct unmet start dependency.
	unitStartAddStartDep(f, wis[5], wis[4], ledger.EventCompleted)

	unitLast := jfLastEventID(f.in, unit)
	targetLast := jfLastEventID(f.in, target)
	wantBasis := []string{fmt.Sprintf("u:%d", unitLast)}
	var workLast []ledger.EventID
	for _, wi := range wis {
		last := jfLastEventID(f.in, wi)
		workLast = append(workLast, last)
		wantBasis = append(wantBasis, fmt.Sprintf("w:%d:%d", wi, last))
	}
	for i := 0; i < 5; i++ {
		wantBasis = append(wantBasis, fmt.Sprintf("dep:%d:%d:landed:%d", wis[i], target, targetLast))
	}
	wantBasis = append(wantBasis, fmt.Sprintf("dep:%d:%d:completed:%d:unit:%d", wis[5], wis[4], workLast[4], unitLast))

	j := judgeFlow(f.in)
	if len(j.Frozen) != 0 {
		t.Fatalf("Frozen = %+v, want none", j.Frozen)
	}
	if len(j.Found) != 1 {
		t.Fatalf("Found = %+v, want one candidate", j.Found)
	}
	c := unitStartFindCandidate(t, j, unit)
	if c.Project != f.in.Project.ID || c.Item != unit {
		t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, unit)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("Tell = %+v, want only owner", c.Tell)
	}
	if c.Grace || c.Tips != nil || c.Sources != nil {
		t.Errorf("candidate fields = %+v, want no grace, tips or sources", c)
	}
	want := strings.Join(wantBasis, ";")
	if c.Basis != want {
		t.Errorf("Basis = %q, want %q", c.Basis, want)
	}
	wantText := fmt.Sprintf("Unit %d (example/app#351 Complete unit): no unmet start dependency; all 6 active work items have unmet start dependencies (%s)",
		unit, "53, 54, 55, 56, 57, 58")
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}
}

// TestJudgeUnitStartDependencyGapStatuses checks which unit statuses are
// eligible and the Started zero-work-item-started rule.
func TestJudgeUnitStartDependencyGapStatuses(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	cases := []struct {
		name            string
		events          []ledger.Event
		workItemStarted ledger.Event
		want            bool
	}{
		{name: "Created", want: false},
		{name: "Reopened", events: []ledger.Event{ledger.EventReopened}, want: false},
		{name: "Dispatched", events: []ledger.Event{ledger.EventDispatched}, want: true},
		{name: "Returned", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventReturned}, want: true},
		{name: "Submitted", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted}, want: false},
		{name: "Approved", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved}, want: false},
		{name: "Boarded", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded}, want: false},
		{name: "Withdrawn", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventWithdrawn}, want: false},
		{name: "Landed", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventLanded}, want: false},
		{name: "Completed", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventCompleted}, want: false},
		{name: "Started zero work item started", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted}, want: true},
		{name: "Started work item completed", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted}, workItemStarted: ledger.EventCompleted, want: false},
		{name: "Started work item withdrawn", events: []ledger.Event{ledger.EventDispatched, ledger.EventStarted}, workItemStarted: ledger.EventWithdrawn, want: false},
		{name: "Replanned after dispatched", events: []ledger.Event{ledger.EventDispatched, ledger.EventReplanned}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			f.in.Rules = &rules.Rules{}
			target := f.item(ledger.KindUnit, 0, 349, "Prerequisite")
			unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
			first := f.item(ledger.KindWorkItem, unit, 0, "Blocked one")
			unitStartAddStartDep(f, first, target, ledger.EventLanded)
			if tc.workItemStarted != "" {
				f.record(first, ledger.EventRecord{Event: ledger.EventStarted})
				f.record(first, ledger.EventRecord{Event: tc.workItemStarted})
			}
			// Keep another blocked active work item so Started has something
			// left to report if the zero-started rule is wrong.
			second := f.item(ledger.KindWorkItem, unit, 0, "Blocked two")
			unitStartAddStartDep(f, second, target, ledger.EventLanded)
			for _, ev := range tc.events {
				f.record(unit, ledger.EventRecord{Event: ev})
			}
			j := judgeFlow(f.in)
			if tc.want {
				unitStartFindCandidate(t, j, unit)
			} else {
				unitStartWantNoCandidate(t, j, unit)
			}
		})
	}
}

// TestJudgeUnitStartDependencyGapActiveWorkItems checks active set filtering,
// withdrawal and completion boundaries, and legacy lifecycle exclusion.
func TestJudgeUnitStartDependencyGapActiveWorkItems(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("no work items", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		unit := f.item(ledger.KindUnit, 0, 400, "Empty unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		unitStartWantNoCandidate(t, judgeFlow(f.in), unit)
	})

	t.Run("all withdrawn", func(t *testing.T) {
		t.Parallel()
		f, target, unit, w1 := unitStartBlockedFixture(now)
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked two")
		unitStartAddStartDep(f, w2, target, ledger.EventLanded)
		f.record(w1, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.record(w2, ledger.EventRecord{Event: ledger.EventWithdrawn})
		unitStartWantNoCandidate(t, judgeFlow(f.in), unit)
	})

	t.Run("all completed", func(t *testing.T) {
		t.Parallel()
		f, target, unit, w1 := unitStartBlockedFixture(now)
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked two")
		unitStartAddStartDep(f, w2, target, ledger.EventLanded)
		f.record(w1, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(w2, ledger.EventRecord{Event: ledger.EventCompleted})
		unitStartWantNoCandidate(t, judgeFlow(f.in), unit)
	})

	t.Run("partial unblocked item", func(t *testing.T) {
		t.Parallel()
		f, _, unit, _ := unitStartBlockedFixture(now)
		f.item(ledger.KindWorkItem, unit, 0, "Startable work item")
		unitStartWantNoCandidate(t, judgeFlow(f.in), unit)
	})

	t.Run("partial withdrawn item", func(t *testing.T) {
		t.Parallel()
		f, _, unit, w1 := unitStartBlockedFixture(now)
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Unblocked work item")
		f.record(w2, ledger.EventRecord{Event: ledger.EventWithdrawn})
		j := judgeFlow(f.in)
		c := unitStartFindCandidate(t, j, unit)
		wantText := fmt.Sprintf("Unit %d (example/app#400 Blocked unit): no unmet start dependency; all 1 active work items have unmet start dependencies (%d)", unit, w1)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
		if !strings.Contains(c.Basis, fmt.Sprintf("w:%d:", w1)) || strings.Contains(c.Basis, fmt.Sprintf("w:%d:", w2)) {
			t.Errorf("Basis = %q, want only active work item %d", c.Basis, w1)
		}
	})

	t.Run("partial completed item", func(t *testing.T) {
		t.Parallel()
		f, target, unit, w1 := unitStartBlockedFixture(now)
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Blocked two")
		unitStartAddStartDep(f, w2, target, ledger.EventLanded)
		f.record(w2, ledger.EventRecord{Event: ledger.EventCompleted})
		j := judgeFlow(f.in)
		c := unitStartFindCandidate(t, j, unit)
		if !strings.Contains(c.Text, fmt.Sprintf("(%d)", w1)) || strings.Contains(c.Text, fmt.Sprintf("%d)", w2)) {
			t.Errorf("Text = %q, want only active work item %d", c.Text, w1)
		}
	})

	t.Run("in-progress active item", func(t *testing.T) {
		t.Parallel()
		f, target, unit, w1 := unitStartBlockedFixture(now)
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Started work item")
		unitStartAddStartDep(f, w2, target, ledger.EventLanded)
		f.record(w2, ledger.EventRecord{Event: ledger.EventStarted})
		if w1 == w2 {
			t.Fatal("fixture work items collided")
		}
		unitStartWantNoCandidate(t, judgeFlow(f.in), unit)
	})

	t.Run("old unit lifecycle work items ignored", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 349, "Prerequisite")
		unit := f.item(ledger.KindUnit, 0, 400, "Reopened unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		old := f.item(ledger.KindWorkItem, unit, 0, "Old work item")
		unitStartAddStartDep(f, old, target, ledger.EventLanded)
		f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		unitStartWantNoCandidate(t, judgeFlow(f.in), unit)

		fresh := f.item(ledger.KindWorkItem, unit, 0, "Fresh work item")
		unitStartAddStartDep(f, fresh, target, ledger.EventLanded)
		j := judgeFlow(f.in)
		c := unitStartFindCandidate(t, j, unit)
		wantText := fmt.Sprintf("Unit %d (example/app#400 Reopened unit): no unmet start dependency; all 1 active work items have unmet start dependencies (%d)", unit, fresh)
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
		if strings.Contains(c.Basis, fmt.Sprintf("w:%d:", old)) {
			t.Errorf("Basis = %q, want no old work item %d", c.Basis, old)
		}
	})

	t.Run("old lifecycle started item does not count for Started", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 349, "Prerequisite")
		unit := f.item(ledger.KindUnit, 0, 400, "Reopened unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		old := f.item(ledger.KindWorkItem, unit, 0, "Old work item")
		f.record(old, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(old, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		fresh := f.item(ledger.KindWorkItem, unit, 0, "Fresh blocked item")
		unitStartAddStartDep(f, fresh, target, ledger.EventLanded)
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		unitStartFindCandidate(t, judgeFlow(f.in), unit)
	})
}

// TestJudgeUnitStartDependencyGapUnitDependencies checks unit-level start and
// board dependencies and NeverMet coexistence.
func TestJudgeUnitStartDependencyGapUnitDependencies(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("unmet start dependency suppresses anomaly", func(t *testing.T) {
		t.Parallel()
		f, target, unit, _ := unitStartBlockedFixture(now)
		unitStartAddStartDep(f, unit, target, ledger.EventLanded)
		j := judgeFlow(f.in)
		unitStartWantNoCandidate(t, j, unit)
	})

	t.Run("board dependency only does not suppress", func(t *testing.T) {
		t.Parallel()
		f, target, unit, _ := unitStartBlockedFixture(now)
		f.in.Deps[unit] = []ledger.Dependency{{
			On:     target,
			Until:  ledger.EventLanded,
			Blocks: ledger.StepBoard,
			Met:    false,
		}}
		unitStartFindCandidate(t, judgeFlow(f.in), unit)
	})

	t.Run("met start dependency does not suppress", func(t *testing.T) {
		t.Parallel()
		f, target, unit, _ := unitStartBlockedFixture(now)
		f.in.Deps[unit] = []ledger.Dependency{{
			On:     target,
			Until:  ledger.EventLanded,
			Blocks: ledger.StepStart,
			Met:    true,
		}}
		unitStartFindCandidate(t, judgeFlow(f.in), unit)
	})

	t.Run("NeverMet unit dependency suppresses anomaly", func(t *testing.T) {
		t.Parallel()
		f, target, unit, _ := unitStartBlockedFixture(now)
		f.in.Deps[unit] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventLanded,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}
		j := judgeFlow(f.in)
		unitStartWantNoCandidate(t, j, unit)
		foundNeverMet := false
		for _, c := range j.Found {
			if c.Kind == KindDependencyNeverMet && c.Item == unit {
				foundNeverMet = true
			}
		}
		if !foundNeverMet {
			t.Errorf("Found = %+v, want dependency-never-met for unit %d", j.Found, unit)
		}
	})

	t.Run("NeverMet work item dependency coexists", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 349, "Withdrawn prerequisite")
		f.record(target, ledger.EventRecord{Event: ledger.EventWithdrawn})
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		wi := f.item(ledger.KindWorkItem, unit, 0, "Wait forever")
		f.in.Deps[wi] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventLanded,
			Blocks:   ledger.StepStart,
			Met:      false,
			NeverMet: true,
		}}
		j := judgeFlow(f.in)
		unitStartFindCandidate(t, j, unit)
		neverKey := fmt.Sprintf("item/%d/%d/landed/start", wi, target)
		jfFindCandidate(t, j, KindDependencyNeverMet, neverKey)
	})
}

// TestJudgeUnitStartDependencyGapBasisAndDismissal checks Replanned basis
// changes, reason-only stability, and dismissal re-raise behavior.
func TestJudgeUnitStartDependencyGapBasisAndDismissal(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f, _, unit, wi := unitStartBlockedFixture(now)
	f.in.Deps[wi][0].Reason = "first reason"

	j := judgeFlow(f.in)
	c1 := unitStartFindCandidate(t, j, unit)

	f.in.Deps[wi][0].Reason = "only the reason text changed"
	cSame := unitStartFindCandidate(t, judgeFlow(f.in), unit)
	if cSame.Basis != c1.Basis {
		t.Errorf("Basis after reason change = %q, want %q", cSame.Basis, c1.Basis)
	}
	if cSame.Text != c1.Text {
		t.Errorf("Text after reason change = %q, want %q", cSame.Text, c1.Text)
	}

	replanned := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned})
	c2 := unitStartFindCandidate(t, judgeFlow(f.in), unit)
	if c2.Key != c1.Key {
		t.Errorf("Key after Replanned = %q, want %q", c2.Key, c1.Key)
	}
	if c2.Basis == c1.Basis {
		t.Errorf("Basis after Replanned = %q, want changed", c2.Basis)
	}
	if !strings.HasPrefix(c2.Basis, fmt.Sprintf("u:%d;", replanned)) {
		t.Errorf("Basis = %q, want unit latest event %d", c2.Basis, replanned)
	}

	dismissed := now.Add(-time.Minute)
	raised := now.Add(-time.Hour)
	dismissedBasis, err := encodeBasis(c1.Basis, nil)
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	row := anomalyRow{
		ID:             1,
		ProjectID:      f.in.Project.ID,
		Kind:           c1.Kind,
		Key:            c1.Key,
		Since:          raised,
		Text:           c1.Text,
		RaisedAt:       &raised,
		DismissedAt:    &dismissed,
		DismissedBasis: &dismissedBasis,
	}
	keep, err := compareList(listInput{
		Now:    now,
		Rows:   []anomalyRow{row},
		Result: judgement{Found: []candidate{c1}},
	})
	if err != nil {
		t.Fatalf("compareList same basis: %v", err)
	}
	if len(keep) != 1 || keep[0].Action != listKeep {
		t.Errorf("actions for same basis = %+v, want keep", keep)
	}
	reRaise, err := compareList(listInput{
		Now:    now,
		Rows:   []anomalyRow{row},
		Result: judgement{Found: []candidate{c2}},
	})
	if err != nil {
		t.Fatalf("compareList changed basis: %v", err)
	}
	if len(reRaise) != 2 || reRaise[0].Action != listClear || reRaise[1].Action != listCreateRaise {
		t.Errorf("actions for changed basis = %+v, want clear then create raise", reRaise)
	}
}

// TestJudgeUnitStartDependencyGapRulesNil checks that a missing rules file
// does not freeze the anomaly kind.
func TestJudgeUnitStartDependencyGapRulesNil(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f, _, unit, _ := unitStartBlockedFixture(now)
	f.in.Rules = nil
	j := judgeFlow(f.in)
	unitStartFindCandidate(t, j, unit)
	for _, k := range j.Frozen {
		if k.Kind == KindUnitStartDependencyGap {
			t.Fatalf("Frozen = %+v, want no unit-start-dependency-gap", j.Frozen)
		}
	}
	f.in.Rules = &rules.Rules{}
	j = judgeFlow(f.in)
	unitStartFindCandidate(t, j, unit)
	if len(j.Frozen) != 0 {
		t.Fatalf("Frozen = %+v, want none for an empty rule set", j.Frozen)
	}
}

func unitStartBlockedRanges(intervals []unitStartTimelineInterval, statuses ...ledger.Event) []unitStartSpan {
	allowed := make(map[ledger.Event]bool, len(statuses))
	for _, s := range statuses {
		allowed[s] = true
	}
	var out []unitStartSpan
	for _, iv := range intervals {
		if !iv.Blocked {
			continue
		}
		if len(allowed) > 0 && !allowed[iv.UnitStatus] {
			continue
		}
		if len(out) > 0 && !out[len(out)-1].to.Before(iv.From) {
			if iv.To.After(out[len(out)-1].to) {
				out[len(out)-1].to = iv.To
			}
			continue
		}
		out = append(out, unitStartSpan{from: iv.From, to: iv.To})
	}
	return out
}

func unitStartWantRanges(t *testing.T, got, want []unitStartSpan) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("blocked ranges = %+v, want %+v", got, want)
	}
}

func unitStartIntervalAt(t *testing.T, intervals []unitStartTimelineInterval, at time.Time) unitStartTimelineInterval {
	t.Helper()
	for _, iv := range intervals {
		if !at.Before(iv.From) && at.Before(iv.To) {
			return iv
		}
	}
	t.Fatalf("no interval contains %v in %+v", at, intervals)
	return unitStartTimelineInterval{}
}

func unitStartCheckIntervals(t *testing.T, intervals []unitStartTimelineInterval) {
	t.Helper()
	for i, iv := range intervals {
		if !iv.From.Before(iv.To) {
			t.Fatalf("interval %d is not positive length: %+v", i, iv)
		}
		if i > 0 && iv.From.Before(intervals[i-1].To) {
			t.Fatalf("interval %d overlaps previous: %+v", i, intervals)
		}
	}
}

// TestUnitStartTimelineHistory covers the historical P(t) timeline helper.
func TestUnitStartTimelineHistory(t *testing.T) {
	t.Parallel()

	t.Run("actual 351 unblocked work item keeps P false", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 351, "Complete unit")
		blocked := f.item(ledger.KindWorkItem, unit, 0, "Blocked WI")
		f.item(ledger.KindWorkItem, unit, 0, "WI6")
		f.in.Blocked[blocked] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {{From: t0}},
		}
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(3 * time.Minute)
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals), nil)
		iv := unitStartIntervalAt(t, intervals, t1.Add(time.Minute))
		if iv.UnitStatus != ledger.EventDispatched || iv.Blocked {
			t.Errorf("interval at %v = %+v, want Dispatched and P false", t1.Add(time.Minute), iv)
		}
	})

	t.Run("full blocked variant starts at dispatch", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Two")
		f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.in.Blocked[w2] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(3 * time.Minute)
		t4 := f.in.Now
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t1, to: t4}})
		if iv := unitStartIntervalAt(t, intervals, t0.Add(30*time.Second)); iv.UnitStatus != ledger.EventCreated || !iv.Blocked {
			t.Errorf("pre-dispatch interval = %+v, want Created and P true", iv)
		}
	})

	t.Run("withdrawn blocked work item retains earlier interval", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
		f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		t2 := f.in.Now
		f.record(w1, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(2 * time.Minute)
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t1, to: t2}})
		if iv := unitStartIntervalAt(t, intervals, t2.Add(time.Minute)); iv.Blocked {
			t.Errorf("interval after withdrawal = %+v, want P false", iv)
		}
	})

	t.Run("withdrawing one blocked item keeps continuous interval", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
		w2 := f.item(ledger.KindWorkItem, unit, 0, "Two")
		f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.in.Blocked[w2] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		f.record(w1, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(2 * time.Minute)
		t4 := f.in.Now
		intervals := unitStartTimeline(f.in, unit)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t1, to: t4}})
	})

	t.Run("withdrawing unblocked item does not expand retroactively", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		blocked := f.item(ledger.KindWorkItem, unit, 0, "Blocked")
		startable := f.item(ledger.KindWorkItem, unit, 0, "Startable")
		f.in.Blocked[blocked] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		_ = startable
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		t2 := f.in.Now
		f.record(startable, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(2 * time.Minute)
		t4 := f.in.Now
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t2, to: t4}})
		if iv := unitStartIntervalAt(t, intervals, t1.Add(30*time.Second)); iv.Blocked {
			t.Errorf("interval before withdrawal = %+v, want P false", iv)
		}
	})

	t.Run("Replanned does not reset interval", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
		f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		t2 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned})
		f.advance(2 * time.Minute)
		t4 := f.in.Now
		intervals := unitStartTimeline(f.in, unit)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t1, to: t4}})
		if iv := unitStartIntervalAt(t, intervals, t2.Add(time.Minute)); iv.UnitStatus != ledger.EventDispatched || !iv.Blocked {
			t.Errorf("interval after Replanned = %+v, want Dispatched and P true", iv)
		}
	})

	t.Run("started in-progress item breaks P", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
		f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		t2 := f.in.Now
		f.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(2 * time.Minute)
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t1, to: t2}})
		if iv := unitStartIntervalAt(t, intervals, t2.Add(time.Minute)); iv.Blocked {
			t.Errorf("interval while item started = %+v, want P false", iv)
		}
	})

	for _, endEvent := range []ledger.Event{ledger.EventCompleted, ledger.EventWithdrawn} {
		t.Run(fmt.Sprintf("started then %s re-enables blocked remaining items", endEvent), func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(judgeSharedNow())
			t0 := f.in.Now
			unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
			w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
			w2 := f.item(ledger.KindWorkItem, unit, 0, "Two")
			f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
			f.in.Blocked[w2] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
			f.advance(time.Minute)
			t1 := f.in.Now
			f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
			f.advance(time.Minute)
			t2 := f.in.Now
			f.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
			f.advance(time.Minute)
			t3 := f.in.Now
			f.record(w1, ledger.EventRecord{Event: endEvent})
			f.advance(2 * time.Minute)
			t5 := f.in.Now
			intervals := unitStartTimeline(f.in, unit)
			unitStartCheckIntervals(t, intervals)
			unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
				[]unitStartSpan{{from: t1, to: t2}, {from: t3, to: t5}})
		})
	}

	t.Run("closed blocked span retained", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		t2 := f.in.Now
		f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {{From: t0, To: t2}},
		}
		f.advance(2 * time.Minute)
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t1, to: t2}})
		if iv := unitStartIntervalAt(t, intervals, t2.Add(time.Minute)); iv.Blocked {
			t.Errorf("interval after closed span = %+v, want P false", iv)
		}
	})

	t.Run("same-time events produce no zero-length intervals", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
		f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		t2 := f.in.Now
		f.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(w1, ledger.EventRecord{Event: ledger.EventCompleted})
		f.advance(2 * time.Minute)
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t1, to: t2}})
		if iv := unitStartIntervalAt(t, intervals, t2.Add(time.Minute)); iv.Blocked {
			t.Errorf("interval after same-time start/complete = %+v, want P false", iv)
		}
	})

	t.Run("unit status changes across intervals", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Blocked unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "One")
		f.in.Blocked[w1] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.advance(time.Minute)
		t1 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		t2 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(2 * time.Minute)
		t4 := f.in.Now
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		if iv := unitStartIntervalAt(t, intervals, t1.Add(30*time.Second)); iv.UnitStatus != ledger.EventDispatched || !iv.Blocked {
			t.Errorf("dispatched interval = %+v, want Dispatched and P true", iv)
		}
		if iv := unitStartIntervalAt(t, intervals, t2.Add(time.Minute)); iv.UnitStatus != ledger.EventStarted || !iv.Blocked {
			t.Errorf("started interval = %+v, want Started and P true", iv)
		}
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventStarted),
			[]unitStartSpan{{from: t2, to: t4}})
	})

	t.Run("unit reopening resets timeline lifecycle", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		t0 := f.in.Now
		unit := f.item(ledger.KindUnit, 0, 400, "Reopened unit")
		old := f.item(ledger.KindWorkItem, unit, 0, "Old")
		f.in.Blocked[old] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t0}}}
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.advance(time.Minute)
		t3 := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		fresh := f.item(ledger.KindWorkItem, unit, 0, "Fresh")
		f.in.Blocked[fresh] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: t3}}}
		f.advance(2 * time.Minute)
		t5 := f.in.Now
		intervals := unitStartTimeline(f.in, unit)
		unitStartCheckIntervals(t, intervals)
		if len(intervals) == 0 || !intervals[0].From.Equal(t3) {
			t.Fatalf("timeline = %+v, want start at reopen %v", intervals, t3)
		}
		unitStartWantRanges(t, unitStartBlockedRanges(intervals, ledger.EventDispatched, ledger.EventReturned),
			[]unitStartSpan{{from: t3, to: t5}})
		if iv := unitStartIntervalAt(t, intervals, t3.Add(30*time.Second)); !iv.Blocked {
			t.Errorf("interval after reopen = %+v, want P true", iv)
		}
	})
}
