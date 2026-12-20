package reconcile

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func joBool(v bool) *bool { return &v }

func joRules(rs ...rules.Previous) *rules.Rules {
	return &rules.Rules{Previous: rs}
}

func joEventKey(id ledger.EventID) string {
	return fmt.Sprintf("event/%d", id)
}

func joEvent(t *testing.T, f *judgeFixture, item ledger.ItemID, id ledger.EventID) ledger.EventRecord {
	t.Helper()
	for _, e := range f.in.Events[item] {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("event %d not found on item %d", id, item)
	return ledger.EventRecord{}
}

func joFindCandidate(t *testing.T, j judgement, kind Kind, key string) candidate {
	t.Helper()
	for _, c := range j.Found {
		if c.Kind == kind && c.Key == key {
			return c
		}
	}
	t.Fatalf("candidate %s %q not found in %+v", kind, key, j.Found)
	return candidate{}
}

func joWantNoFound(t *testing.T, j judgement) {
	t.Helper()
	if len(j.Found) != 0 {
		t.Fatalf("Found = %+v, want none", j.Found)
	}
	if len(j.Frozen) != 0 {
		t.Fatalf("Frozen = %+v, want none", j.Frozen)
	}
}

func joMoveBefore(evs []ledger.EventRecord, id, before ledger.EventID) []ledger.EventRecord {
	var moved ledger.EventRecord
	rest := make([]ledger.EventRecord, 0, len(evs))
	for _, e := range evs {
		if e.ID == id {
			moved = e
			continue
		}
		rest = append(rest, e)
	}
	out := make([]ledger.EventRecord, 0, len(evs))
	for _, e := range rest {
		if e.ID == before {
			out = append(out, moved)
		}
		out = append(out, e)
	}
	return out
}

// TestJudgeOrderPreviousMismatch checks disallowed and allowed previous events and that a mismatch suppresses commit mismatch.
func TestJudgeOrderPreviousMismatch(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	tell := []rules.Role{rules.RoleOwner, rules.RoleAssignee}

	t.Run("mismatch", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.in.Rules = joRules(rules.Previous{
			Event:    ledger.EventApproved,
			Kind:     ledger.KindUnit,
			Previous: []ledger.Event{ledger.EventSubmitted},
			Tell:     tell,
		})
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 || len(j.Frozen) != 0 {
			t.Fatalf("judgement = %+v, want one candidate", j)
		}
		c := j.Found[0]
		if c.Kind != KindPreviousMismatch || c.Key != joEventKey(approved) {
			t.Errorf("candidate = %s %q, want previous-mismatch %q", c.Kind, c.Key, joEventKey(approved))
		}
		if c.Project != f.in.Project.ID || c.Item != unit {
			t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, unit)
		}
		if !slices.Equal(c.Tell, tell) {
			t.Errorf("Tell = %+v, want %+v", c.Tell, tell)
		}
		if c.Basis != "" || c.Tips != nil || c.Sources != nil || c.Grace {
			t.Errorf("candidate fields = %+v, want empty basis, tips and sources, no grace", c)
		}
		wantText := "Unit 1 (example/app#45 Implement config validation): this event is Approved, the previous event is Created, and the rule allows the previous event to be Submitted"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("mismatch names started as a moment", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		started := f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(true)})
		f.in.Rules = joRules(rules.Previous{
			Event:    ledger.EventStarted,
			Kind:     ledger.KindUnit,
			Previous: []ledger.Event{ledger.EventDispatched},
			Tell:     tell,
		})
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		c := joFindCandidate(t, j, KindPreviousMismatch, joEventKey(started))
		wantText := "Unit 1 (example/app#45 Implement config validation): this event is start, the previous event is Created, and the rule allows the previous event to be Dispatched"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("allowed", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "1111111"})
		f.in.Rules = joRules(rules.Previous{
			Event:      ledger.EventApproved,
			Kind:       ledger.KindUnit,
			Previous:   []ledger.Event{ledger.EventSubmitted},
			SameCommit: true,
			Tell:       tell,
		})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("mismatch suppresses commit mismatch", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "3333333333333333333333333333333333333333"})
		f.in.Rules = joRules(rules.Previous{
			Event:      ledger.EventApproved,
			Kind:       ledger.KindUnit,
			Previous:   []ledger.Event{ledger.EventSubmitted},
			SameCommit: true,
			Tell:       tell,
		})
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want only previous-mismatch", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindPreviousMismatch || c.Key != joEventKey(approved) {
			t.Errorf("candidate = %s %q, want previous-mismatch %q", c.Kind, c.Key, joEventKey(approved))
		}
	})
}

// TestJudgeOrderCommitMismatch checks same-commit differences, abbreviations and missing commits.
func TestJudgeOrderCommitMismatch(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	const (
		full2 = "2222222222222222222222222222222222222222"
		full3 = "3333333333333333333333333333333333333333"
	)
	tell := []rules.Role{rules.RoleOwner, rules.RoleAssignee}
	desc := "Unit 1 (example/app#45 Implement config validation)"
	cases := []struct {
		name      string
		submitted string
		approved  string
		want      bool
		text      string
	}{
		{
			name:      "two different commits",
			submitted: full2,
			approved:  full3,
			want:      true,
			text:      desc + ": different commit; this event is Approved with commit 3333333, the previous event is Submitted with commit 2222222",
		},
		{
			name:      "approved abbreviates submitted",
			submitted: full2,
			approved:  "2222222",
		},
		{
			name:      "submitted abbreviates approved",
			submitted: "2222222",
			approved:  full2,
		},
		{
			name:      "same full commit",
			submitted: full2,
			approved:  full2,
		},
		{
			name:      "only approved records a commit",
			submitted: "",
			approved:  "3333333",
			want:      true,
			text:      desc + ": different commit; this event is Approved with commit 3333333, the previous event is Submitted with no commit",
		},
		{
			name:      "only submitted records a commit",
			submitted: "2222222",
			approved:  "",
			want:      true,
			text:      desc + ": different commit; this event is Approved with no commit, the previous event is Submitted with commit 2222222",
		},
		{
			name:      "neither records a commit",
			submitted: "",
			approved:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newJudgeFixture(now)
			unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
			f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: tc.submitted})
			approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: tc.approved})
			f.in.Rules = joRules(rules.Previous{
				Event:      ledger.EventApproved,
				Kind:       ledger.KindUnit,
				Previous:   []ledger.Event{ledger.EventSubmitted},
				SameCommit: true,
				Tell:       tell,
			})
			j := judgeOrder(f.in, newJudgeIndex(f.in))
			if !tc.want {
				joWantNoFound(t, j)
				return
			}
			if len(j.Found) != 1 {
				t.Fatalf("Found = %+v, want one commit-mismatch", j.Found)
			}
			c := j.Found[0]
			if c.Kind != KindCommitMismatch || c.Key != joEventKey(approved) {
				t.Errorf("candidate = %s %q, want commit-mismatch %q", c.Kind, c.Key, joEventKey(approved))
			}
			if !slices.Equal(c.Tell, tell) || c.Basis != "" || c.Grace || c.Sources != nil || c.Tips != nil {
				t.Errorf("candidate fields = %+v", c)
			}
			if c.Text != tc.text {
				t.Errorf("Text = %q, want %q", c.Text, tc.text)
			}
		})
	}

	t.Run("difference without same-commit rule", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: full2})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: full3})
		f.in.Rules = joRules(rules.Previous{
			Event:    ledger.EventApproved,
			Kind:     ledger.KindUnit,
			Previous: []ledger.Event{ledger.EventSubmitted},
			Tell:     tell,
		})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("same commit with empty commits", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.in.Rules = joRules(rules.Previous{
			Event:      ledger.EventApproved,
			Kind:       ledger.KindUnit,
			Previous:   []ledger.Event{ledger.EventSubmitted},
			SameCommit: true,
			Tell:       tell,
		})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})
}

// TestJudgeOrderSkipsNonStatusChanging checks that replanned and repeated dispatch events are skipped.
func TestJudgeOrderSkipsNonStatusChanging(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	const commit = "1111111111111111111111111111111111111111"
	rule := rules.Previous{
		Event:      ledger.EventApproved,
		Kind:       ledger.KindUnit,
		Previous:   []ledger.Event{ledger.EventSubmitted},
		SameCommit: true,
		Tell:       []rules.Role{rules.RoleOwner, rules.RoleAssignee},
	}

	t.Run("replanned", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: commit})
		replan := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Note: "adjust plan"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit})
		if joEvent(t, f, unit, replan).ChangesStatus {
			t.Fatalf("setup: replanned changes status")
		}
		f.in.Rules = joRules(rule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("replanned before any status event", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Note: "adjust plan"})
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit})
		f.in.Rules = joRules(rules.Previous{
			Event:    ledger.EventApproved,
			Kind:     ledger.KindUnit,
			Previous: []ledger.Event{ledger.EventSubmitted},
			Tell:     rule.Tell,
		})
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one previous-mismatch", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindPreviousMismatch || c.Key != joEventKey(approved) {
			t.Errorf("candidate = %s %q, want previous-mismatch %q", c.Kind, c.Key, joEventKey(approved))
		}
		if !strings.Contains(c.Text, "the previous event is Created") {
			t.Errorf("Text = %q, want previous event Created", c.Text)
		}
	})

	t.Run("dispatched again", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: commit})
		again := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit})
		if joEvent(t, f, unit, again).ChangesStatus {
			t.Fatalf("setup: repeated dispatch changes status")
		}
		f.in.Rules = joRules(rule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})
}

// TestJudgeOrderBackfillFixesOrder checks that inserting the missing status event in ledger order removes the mismatch.
func TestJudgeOrderBackfillFixesOrder(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
	approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
	f.in.Rules = joRules(rules.Previous{
		Event:    ledger.EventApproved,
		Kind:     ledger.KindUnit,
		Previous: []ledger.Event{ledger.EventSubmitted},
		Tell:     []rules.Role{rules.RoleOwner, rules.RoleAssignee},
	})
	if j := judgeOrder(f.in, newJudgeIndex(f.in)); len(j.Found) != 1 {
		t.Fatalf("before backfill Found = %+v, want previous-mismatch", j.Found)
	}

	submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
	evs := f.in.Events[unit]
	if len(evs) != 3 {
		t.Fatalf("events = %+v, want 3", evs)
	}
	f.in.Events[unit] = joMoveBefore(evs, submitted, approved)
	f.recompute()
	joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
}

// TestJudgeOrderStartCondition checks dependencies-met at start and its current state from Deps.
func TestJudgeOrderStartCondition(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	tell := []rules.Role{rules.RoleOwner, rules.RoleAssignee}
	rule := rules.Previous{
		Event:    ledger.EventStarted,
		Kind:     ledger.KindUnit,
		Previous: []ledger.Event{},
		Require:  rules.DependenciesMet,
		Tell:     tell,
	}

	t.Run("unmet then met and step filtering", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		dep := f.item(ledger.KindUnit, 0, 46, "Provide config")
		started := f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
		f.in.Rules = joRules(rule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))

		f.in.Deps[unit] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false}}
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one condition-unmet", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindConditionUnmet || c.Key != joEventKey(started) {
			t.Errorf("candidate = %s %q, want condition-unmet %q", c.Kind, c.Key, joEventKey(started))
		}
		if c.Item != unit || !slices.Equal(c.Tell, tell) || c.Basis != "" || c.Grace || c.Sources != nil {
			t.Errorf("candidate fields = %+v", c)
		}
		wantText := "Unit 1 (example/app#45 Implement config validation): at start the condition dependencies-met is not met; dependencies blocking start are not all satisfied: Unit 2 (example/app#46 Provide config): Landed"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}

		f.in.Deps[unit][0].Met = true
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))

		f.in.Deps[unit] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepBoard, Met: false}}
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("held when recorded even if unmet now", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		dep := f.item(ledger.KindUnit, 0, 46, "Provide config")
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(true)})
		f.in.Deps[unit] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false}}
		f.in.Rules = joRules(rule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("lists unmet dependencies in order and omits met ones", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		dep1 := f.item(ledger.KindUnit, 0, 46, "Dependency one")
		dep2 := f.item(ledger.KindUnit, 0, 47, "Dependency two")
		started := f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
		f.in.Rules = joRules(rule)
		f.in.Deps[unit] = []ledger.Dependency{
			{On: dep2, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false},
			{On: dep1, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: true},
			{On: dep1, Until: ledger.EventApproved, Blocks: ledger.StepStart, Met: false},
		}
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one condition-unmet", j.Found)
		}
		c := joFindCandidate(t, j, KindConditionUnmet, joEventKey(started))
		wantText := "Unit 1 (example/app#45 Implement config validation): at start the condition dependencies-met is not met; dependencies blocking start are not all satisfied: Unit 2 (example/app#46 Dependency one): Approved, Unit 3 (example/app#47 Dependency two): Landed"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("dependency in another project", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		started := f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
		f.in.Others[100] = ledger.Item{ID: 100, Project: 2, Kind: ledger.KindUnit, Issue: 7, Title: "External unit"}
		f.in.Names[2] = "example/lib"
		f.in.Deps[unit] = []ledger.Dependency{{On: 100, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false}}
		f.in.Rules = joRules(rule)
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		c := joFindCandidate(t, j, KindConditionUnmet, joEventKey(started))
		if !strings.Contains(c.Text, "Unit 100 (example/lib#7 External unit): Landed") {
			t.Errorf("Text = %q, want other project item", c.Text)
		}
	})
}

// TestJudgeOrderBoardCondition checks board-dependencies-met and its correction by unboarding.
func TestJudgeOrderBoardCondition(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	tell := []rules.Role{rules.RoleOwner, rules.RoleAssignee}
	rule := rules.Previous{
		Event:   ledger.EventBoarded,
		Kind:    ledger.KindUnit,
		Require: rules.BoardDependenciesMet,
		Tell:    tell,
	}

	t.Run("unmet then unboarded and boarded again", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		dep := f.item(ledger.KindUnit, 0, 46, "Provide config")
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, BoardMet: joBool(false), Commit: "aaaaaaaa"})
		f.in.Deps[unit] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepBoard, Met: false}}
		f.in.Rules = joRules(rule)

		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one condition-unmet", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindConditionUnmet || c.Key != joEventKey(boarded) {
			t.Errorf("candidate = %s %q, want condition-unmet %q", c.Kind, c.Key, joEventKey(boarded))
		}
		wantText := "Unit 1 (example/app#45 Implement config validation): at Boarded the condition board-dependencies-met is not met; dependencies blocking boarding are not all satisfied: Unit 2 (example/app#46 Provide config): Landed"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}

		f.in.Deps[unit] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false}}
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))

		f.in.Deps[unit] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepBoard, Met: false}}
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "wait for dependencies"})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))

		boardedAgain := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, BoardMet: joBool(false), Commit: "bbbbbbbb"})
		j = judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("after boarding again Found = %+v, want one condition-unmet", j.Found)
		}
		c = j.Found[0]
		if c.Kind != KindConditionUnmet || c.Key != joEventKey(boardedAgain) {
			t.Errorf("candidate = %s %q, want condition-unmet %q", c.Kind, c.Key, joEventKey(boardedAgain))
		}

		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "unboard again"})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("held when recorded and currently met", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, BoardMet: joBool(true)})
		f.in.Rules = joRules(rule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))

		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, BoardMet: joBool(false)})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})
}

// TestJudgeOrderChildrenCondition checks children-ended at task completion and its corrections.
func TestJudgeOrderChildrenCondition(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	tell := []rules.Role{rules.RoleOwner, rules.RoleAssignee}
	rule := rules.Previous{
		Event:   ledger.EventCompleted,
		Kind:    ledger.KindTask,
		Require: rules.ChildrenEnded,
		Tell:    tell,
	}

	t.Run("unfinished units then all ended", func(t *testing.T) {
		f := newJudgeFixture(now)
		task := f.item(ledger.KindTask, 0, 44, "Task title")
		u1 := f.item(ledger.KindUnit, task, 45, "Implement one")
		u2 := f.item(ledger.KindUnit, task, 46, "Implement two")
		completed := f.record(task, ledger.EventRecord{Event: ledger.EventCompleted, ChildrenEnded: joBool(false)})
		f.in.Recheck[task] = true
		f.in.Rules = joRules(rule)

		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one condition-unmet", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindConditionUnmet || c.Key != joEventKey(completed) || c.Item != task {
			t.Errorf("candidate = %+v, want condition-unmet on task event %d", c, completed)
		}
		if !slices.Equal(c.Tell, tell) {
			t.Errorf("Tell = %+v, want %+v", c.Tell, tell)
		}
		wantText := "Task 1 (example/app#44 Task title): at Completed the condition children-ended is not met; not all units of the task have ended: Unit 2 (example/app#45 Implement one), Unit 3 (example/app#46 Implement two)"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}

		f.record(u1, ledger.EventRecord{Event: ledger.EventCompleted})
		j = judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("after one unit ended Found = %+v, want one condition-unmet", j.Found)
		}
		wantText = "Task 1 (example/app#44 Task title): at Completed the condition children-ended is not met; not all units of the task have ended: Unit 3 (example/app#46 Implement two)"
		if got := j.Found[0].Text; got != wantText {
			t.Errorf("Text = %q, want %q", got, wantText)
		}

		f.record(u2, ledger.EventRecord{Event: ledger.EventCompleted})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("reopened task is corrected", func(t *testing.T) {
		f := newJudgeFixture(now)
		task := f.item(ledger.KindTask, 0, 44, "Task title")
		f.item(ledger.KindUnit, task, 45, "Implement one")
		f.record(task, ledger.EventRecord{Event: ledger.EventCompleted, ChildrenEnded: joBool(false)})
		f.record(task, ledger.EventRecord{Event: ledger.EventReopened, Note: "continue"})
		f.in.Rules = joRules(rule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))

		again := f.record(task, ledger.EventRecord{Event: ledger.EventCompleted, ChildrenEnded: joBool(false)})
		f.in.Recheck[task] = true
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 || j.Found[0].Key != joEventKey(again) {
			t.Fatalf("Found = %+v, want condition-unmet on event %d", j.Found, again)
		}

		f.record(task, ledger.EventRecord{Event: ledger.EventReopened, Note: "continue again"})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("task without units is satisfied", func(t *testing.T) {
		f := newJudgeFixture(now)
		task := f.item(ledger.KindTask, 0, 44, "Task title")
		f.record(task, ledger.EventRecord{Event: ledger.EventCompleted, ChildrenEnded: joBool(false)})
		f.in.Recheck[task] = true
		f.in.Rules = joRules(rule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("backfilled completion has no recorded condition", func(t *testing.T) {
		f := newJudgeFixture(now)
		task := f.item(ledger.KindTask, 0, 44, "Task title")
		f.item(ledger.KindUnit, task, 45, "Implement one")
		f.record(task, ledger.EventRecord{Event: ledger.EventCompleted, ChildrenEnded: joBool(false)})
		f.record(task, ledger.EventRecord{Event: ledger.EventReopened, Note: "continue"})
		f.record(task, ledger.EventRecord{Event: ledger.EventCompleted, Backfilled: true})
		f.in.Recheck[task] = true
		f.in.Rules = joRules(rule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})
}

// TestJudgeOrderConditionOnlyLatest checks that condition checks use only the latest relevant event.
func TestJudgeOrderConditionOnlyLatest(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	depRule := rules.Previous{
		Event:   ledger.EventStarted,
		Kind:    ledger.KindUnit,
		Require: rules.DependenciesMet,
		Tell:    []rules.Role{rules.RoleOwner},
	}
	boardRule := rules.Previous{
		Event:   ledger.EventBoarded,
		Kind:    ledger.KindUnit,
		Require: rules.BoardDependenciesMet,
		Tell:    []rules.Role{rules.RoleOwner},
	}

	setup := func() (*judgeFixture, ledger.ItemID, ledger.ItemID) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		dep := f.item(ledger.KindUnit, 0, 46, "Provide config")
		f.in.Deps[unit] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false}}
		return f, unit, dep
	}

	t.Run("latest start holds", func(t *testing.T) {
		f, unit, _ := setup()
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(true)})
		f.in.Rules = joRules(depRule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("latest backfilled start does not look back", func(t *testing.T) {
		f, unit, _ := setup()
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Backfilled: true})
		f.in.Rules = joRules(depRule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("latest failed start", func(t *testing.T) {
		f, unit, _ := setup()
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(true)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		started := f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
		f.in.Rules = joRules(depRule)
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one condition-unmet", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindConditionUnmet || c.Key != joEventKey(started) {
			t.Errorf("candidate = %s %q, want condition-unmet %q", c.Kind, c.Key, joEventKey(started))
		}
	})

	t.Run("held when recorded even if unmet now", func(t *testing.T) {
		f, unit, _ := setup()
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(true)})
		f.in.Rules = joRules(depRule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("backfilled boarded after unboarding", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		dep := f.item(ledger.KindUnit, 0, 46, "Provide config")
		f.in.Deps[unit] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepBoard, Met: false}}
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, BoardMet: joBool(false)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Backfilled: true})
		f.in.Rules = joRules(boardRule)
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})
}

// TestJudgeOrderScope checks ended items, Recheck and work items whose unit ended.
func TestJudgeOrderScope(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("ended item only with Recheck", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.in.Rules = joRules(rules.Previous{
			Event:    ledger.EventApproved,
			Kind:     ledger.KindUnit,
			Previous: []ledger.Event{ledger.EventSubmitted},
			Tell:     []rules.Role{rules.RoleOwner},
		})
		f.record(unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: "aaaaaaaa"})
		it, ok := newJudgeIndex(f.in).item(unit)
		if !ok || !it.Ended {
			t.Fatalf("setup: unit not ended: %+v, %v", it, ok)
		}
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))

		f.in.Recheck[unit] = true
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("with Recheck Found = %+v, want one candidate", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindPreviousMismatch || c.Key != joEventKey(approved) || c.Item != unit {
			t.Errorf("candidate = %+v, want previous-mismatch on event %d", c, approved)
		}
	})

	t.Run("work item uses its own Ended", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "Work item title")
		dep := f.item(ledger.KindUnit, 0, 46, "Dependency")
		f.record(unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: "aaaaaaaa"})
		started := f.record(wi, ledger.EventRecord{Event: ledger.EventStarted, StartMet: joBool(false)})
		f.in.Deps[wi] = []ledger.Dependency{{On: dep, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: false}}
		f.in.Rules = joRules(rules.Previous{
			Event:   ledger.EventStarted,
			Kind:    ledger.KindWorkItem,
			Require: rules.DependenciesMet,
			Tell:    []rules.Role{rules.RoleOwner},
		})
		x := newJudgeIndex(f.in)
		if !x.ended(wi) {
			t.Fatalf("setup: work item not treated as ended through its unit")
		}
		it, ok := x.item(wi)
		if !ok || it.Ended {
			t.Fatalf("setup: work item own Ended = %+v, %v, want false", it, ok)
		}
		j := judgeOrder(f.in, x)
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one condition-unmet", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindConditionUnmet || c.Key != joEventKey(started) || c.Item != wi {
			t.Errorf("candidate = %+v, want condition-unmet on work item event %d", c, started)
		}
		wantText := "Work item 2 (Work item title): at start the condition dependencies-met is not met; dependencies blocking start are not all satisfied: Unit 3 (example/app#46 Dependency): Landed"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})
}

// TestJudgeOrderFixedCase checks the withdrawn and returned units whose segments both landed.
func TestJudgeOrderFixedCase(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	const commit = "1111111111111111111111111111111111111111"
	tell := []rules.Role{rules.RoleOwner, rules.RoleAssignee}
	f.in.Rules = joRules(
		rules.Previous{Event: ledger.EventStarted, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventDispatched, ledger.EventReturned, ledger.EventUnboarded, ledger.EventSubmitted, ledger.EventApproved}, Require: rules.DependenciesMet, Tell: tell},
		rules.Previous{Event: ledger.EventSubmitted, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventStarted}, Tell: tell},
		rules.Previous{Event: ledger.EventApproved, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventSubmitted}, SameCommit: true, Tell: tell},
		rules.Previous{Event: ledger.EventBoarded, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventApproved, ledger.EventUnboarded}, Require: rules.BoardDependenciesMet, Tell: tell},
		rules.Previous{Event: ledger.EventReturned, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventSubmitted, ledger.EventApproved, ledger.EventUnboarded}, Tell: tell},
		rules.Previous{Event: ledger.EventLanded, Kind: ledger.KindUnit, Previous: []ledger.Event{ledger.EventBoarded}, Tell: tell},
	)

	withdrawn := f.item(ledger.KindUnit, 0, 45, "Withdrawn unit")
	f.record(withdrawn, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(withdrawn, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/a"})
	f.record(withdrawn, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: commit})
	f.record(withdrawn, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit})
	f.record(withdrawn, ledger.EventRecord{Event: ledger.EventBoarded, Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	f.record(withdrawn, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "not doing it"})
	withdrawnLanded := f.record(withdrawn, ledger.EventRecord{Event: ledger.EventLanded, Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})

	returned := f.item(ledger.KindUnit, 0, 46, "Returned unit")
	f.record(returned, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(returned, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/b"})
	f.record(returned, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: commit})
	f.record(returned, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit})
	f.record(returned, ledger.EventRecord{Event: ledger.EventBoarded, Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
	returnedReturned := f.record(returned, ledger.EventRecord{Event: ledger.EventReturned, Note: "rework"})
	returnedLanded := f.record(returned, ledger.EventRecord{Event: ledger.EventLanded, Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})

	f.in.Recheck[withdrawn] = true
	f.in.Recheck[returned] = true
	j := judgeOrder(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 3 || len(j.Frozen) != 0 {
		t.Fatalf("judgement = %+v, want 3 previous-mismatch candidates", j)
	}
	wantKeys := []string{joEventKey(withdrawnLanded), joEventKey(returnedReturned), joEventKey(returnedLanded)}
	for _, c := range j.Found {
		if c.Kind != KindPreviousMismatch {
			t.Errorf("candidate kind = %s, want previous-mismatch", c.Kind)
		}
		idx := slices.Index(wantKeys, c.Key)
		if idx < 0 {
			t.Errorf("unexpected candidate key %q", c.Key)
			continue
		}
		wantKeys = append(wantKeys[:idx], wantKeys[idx+1:]...)
	}
	if len(wantKeys) != 0 {
		t.Errorf("missing candidate keys %v", wantKeys)
	}

	descA := "Unit 1 (example/app#45 Withdrawn unit)"
	c := joFindCandidate(t, j, KindPreviousMismatch, joEventKey(withdrawnLanded))
	if c.Item != withdrawn {
		t.Errorf("withdrawn landed item = %d, want %d", c.Item, withdrawn)
	}
	if !slices.Equal(c.Tell, tell) {
		t.Errorf("withdrawn unit Tell = %+v, want %+v", c.Tell, tell)
	}
	for _, want := range []string{descA, "Landed", "Withdrawn", "Boarded"} {
		if !strings.Contains(c.Text, want) {
			t.Errorf("withdrawn unit text %q does not contain %q", c.Text, want)
		}
	}

	descB := "Unit 2 (example/app#46 Returned unit)"
	c = joFindCandidate(t, j, KindPreviousMismatch, joEventKey(returnedReturned))
	if c.Item != returned {
		t.Errorf("returned item = %d, want %d", c.Item, returned)
	}
	for _, want := range []string{descB, "Returned", "Boarded", "Submitted", "Approved", "Unboarded"} {
		if !strings.Contains(c.Text, want) {
			t.Errorf("returned event text %q does not contain %q", c.Text, want)
		}
	}
	c = joFindCandidate(t, j, KindPreviousMismatch, joEventKey(returnedLanded))
	if c.Item != returned {
		t.Errorf("returned landed item = %d, want %d", c.Item, returned)
	}
	for _, want := range []string{descB, "Landed", "Returned", "Boarded"} {
		if !strings.Contains(c.Text, want) {
			t.Errorf("landed event text %q does not contain %q", c.Text, want)
		}
	}
}

// TestJudgeOrderRulesNilFreezes checks that a missing rules file freezes the three kinds.
func TestJudgeOrderRulesNilFreezes(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	task := f.item(ledger.KindTask, 0, 44, "Task title")
	f.record(task, ledger.EventRecord{Event: ledger.EventCompleted})
	f.in.Recheck[task] = true
	f.in.Rules = nil
	j := judgeOrder(f.in, newJudgeIndex(f.in))
	if len(j.Found) != 0 {
		t.Fatalf("Found = %+v, want none", j.Found)
	}
	wantFrozen := []candidateKey{
		{Kind: KindPreviousMismatch},
		{Kind: KindCommitMismatch},
		{Kind: KindConditionUnmet},
		{Kind: KindApprovalContentChanged},
	}
	if !slices.Equal(j.Frozen, wantFrozen) {
		t.Fatalf("Frozen = %+v, want %+v", j.Frozen, wantFrozen)
	}

	f.in.Rules = &rules.Rules{}
	joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
}

// TestJudgeOrderRuleKind checks explicit and omitted kinds against applicable events.
func TestJudgeOrderRuleKind(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	tell := []rules.Role{rules.RoleOwner}

	t.Run("explicit unit kind ignores task", func(t *testing.T) {
		f := newJudgeFixture(now)
		task := f.item(ledger.KindTask, 0, 44, "Task title")
		f.record(task, ledger.EventRecord{Event: ledger.EventCompleted})
		f.in.Recheck[task] = true
		f.in.Rules = joRules(rules.Previous{
			Event:    ledger.EventCompleted,
			Kind:     ledger.KindUnit,
			Previous: []ledger.Event{ledger.EventStarted},
			Tell:     tell,
		})
		joWantNoFound(t, judgeOrder(f.in, newJudgeIndex(f.in)))
	})

	t.Run("explicit unit kind applies to unit", func(t *testing.T) {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		completed := f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
		f.in.Recheck[unit] = true
		f.in.Rules = joRules(rules.Previous{
			Event:    ledger.EventCompleted,
			Kind:     ledger.KindUnit,
			Previous: []ledger.Event{ledger.EventStarted},
			Tell:     tell,
		})
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one previous-mismatch", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindPreviousMismatch || c.Key != joEventKey(completed) {
			t.Errorf("candidate = %s %q, want previous-mismatch %q", c.Kind, c.Key, joEventKey(completed))
		}
	})

	t.Run("omitted kind applies to applicable task event", func(t *testing.T) {
		f := newJudgeFixture(now)
		task := f.item(ledger.KindTask, 0, 44, "Task title")
		completed := f.record(task, ledger.EventRecord{Event: ledger.EventCompleted})
		f.in.Recheck[task] = true
		f.in.Rules = joRules(rules.Previous{
			Event:    ledger.EventCompleted,
			Previous: []ledger.Event{ledger.EventStarted},
			Tell:     tell,
		})
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 {
			t.Fatalf("Found = %+v, want one previous-mismatch", j.Found)
		}
		c := j.Found[0]
		if c.Kind != KindPreviousMismatch || c.Key != joEventKey(completed) {
			t.Errorf("candidate = %s %q, want previous-mismatch %q", c.Kind, c.Key, joEventKey(completed))
		}
	})
}
