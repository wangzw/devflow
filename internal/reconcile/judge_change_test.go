package reconcile

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const (
	scDigestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	scDigestB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	scBaseA   = "1111111111111111111111111111111111111111"
	scTipA    = "2222222222222222222222222222222222222222"
	scBaseB   = "3333333333333333333333333333333333333333"
	scTipB    = "4444444444444444444444444444444444444444"
)

func scReadyChange(digest string, files int) ledger.Change {
	return ledger.Change{
		State:        ledger.ChangeReady,
		Base:         scBaseA,
		Tip:          scTipA,
		Version:      1,
		Rules:        "strict-tree-delta-v1",
		ObjectFormat: "sha1",
		Digest:       digest,
		Files:        files,
	}
}

func scRules(tell ...rules.Role) *rules.Rules {
	return &rules.Rules{Previous: []rules.Previous{{
		Event:      ledger.EventBoarded,
		Kind:       ledger.KindUnit,
		Previous:   []ledger.Event{ledger.EventApproved, ledger.EventUnboarded},
		SameChange: ledger.EventApproved,
		Tell:       tell,
	}}}
}

func scSetup(t *testing.T) (*judgeFixture, ledger.ItemID, ledger.EventID, ledger.EventID) {
	t.Helper()
	f := newJudgeFixture(judgeSharedNow())
	unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
	at := judgeSharedNow()
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, At: at.Add(time.Minute)})
	f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: scTipA, Base: scBaseA, At: at.Add(2 * time.Minute)})
	approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: scTipA, Base: scBaseA, At: at.Add(3 * time.Minute)})
	boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Commit: scTipA, Base: scBaseA, At: at.Add(4 * time.Minute)})
	f.in.Rules = scRules(rules.RoleOwner, rules.RoleAssignee)
	return f, unit, approved, boarded
}

func scShippedUnit(t *testing.T) (*judgeFixture, ledger.ItemID) {
	t.Helper()
	f := newJudgeFixture(judgeSharedNow())
	f.in.Rules = loadRulesFile(t)
	unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
	return f, unit
}

func scShippedSetup(t *testing.T) (*judgeFixture, ledger.ItemID, ledger.EventID, ledger.EventID) {
	t.Helper()
	f, unit := scShippedUnit(t)
	submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: scTipA, Base: scBaseA})
	if f.in.Sizes == nil {
		f.in.Sizes = map[ledger.EventID]ledger.Size{}
	}
	f.in.Sizes[submitted] = ledger.Size{State: ledger.SizeReady}
	approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: scTipA, Base: scBaseA})
	boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-45", Commit: scTipB, Base: scBaseB})
	return f, unit, approved, boarded
}

func scHasCandidate(j judgement, kind Kind) bool {
	for _, c := range j.Found {
		if c.Kind == kind {
			return true
		}
	}
	return false
}

func scHasFrozen(j judgement, kind Kind) bool {
	for _, k := range j.Frozen {
		if k.Kind == kind {
			return true
		}
	}
	return false
}

func scKey(event ledger.EventID) string {
	return fmt.Sprintf("event/%d", event)
}

func scPut(f *judgeFixture, event ledger.EventID, change ledger.Change) {
	if f.in.Changes == nil {
		f.in.Changes = make(map[ledger.EventID]ledger.Change)
	}
	f.in.Changes[event] = change
}

func scRemoveEvent(f *judgeFixture, item ledger.ItemID, id ledger.EventID) {
	evs := f.in.Events[item]
	out := make([]ledger.EventRecord, 0, len(evs))
	for _, e := range evs {
		if e.ID != id {
			out = append(out, e)
		}
	}
	f.in.Events[item] = out
}

// TestJudgeSameChangeContent checks equal and changed ready identities, candidate fields and facts-only text.
func TestJudgeSameChangeContent(t *testing.T) {
	t.Parallel()

	t.Run("equal content has no anomaly", func(t *testing.T) {
		t.Parallel()
		f, _, approved, boarded := scSetup(t)
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, boarded, scReadyChange(scDigestA, 3))
		joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
	})

	t.Run("base and tip differences alone do not trigger", func(t *testing.T) {
		t.Parallel()
		f, _, approved, boarded := scSetup(t)
		anchor := scReadyChange(scDigestA, 3)
		anchor.Base, anchor.Tip = scBaseB, scTipB
		scPut(f, approved, anchor)
		scPut(f, boarded, scReadyChange(scDigestA, 3))
		joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
	})

	for _, tc := range []struct {
		name   string
		anchor ledger.Change
		change ledger.Change
	}{
		{"digest differs", scReadyChange(scDigestA, 3), scReadyChange(scDigestB, 3)},
		{"files differs", scReadyChange(scDigestA, 3), scReadyChange(scDigestA, 4)},
		{"digest and files differ", scReadyChange(scDigestA, 3), scReadyChange(scDigestB, 4)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, unit, approved, boarded := scSetup(t)
			scPut(f, approved, tc.anchor)
			scPut(f, boarded, tc.change)
			j := judgeSameChange(f.in, newJudgeIndex(f.in))
			if len(j.Frozen) != 0 {
				t.Fatalf("Frozen = %+v, want none", j.Frozen)
			}
			c := jfFindCandidate(t, j, KindApprovalContentChanged, scKey(boarded))
			if c.Project != f.in.Project.ID || c.Item != unit {
				t.Errorf("project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, unit)
			}
			if !slices.Equal(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
				t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
			}
			if c.Basis != "" || len(c.Tips) != 0 || len(c.Sources) != 0 || c.Grace {
				t.Errorf("candidate fields = %+v, want empty basis, tips and sources and no grace", c)
			}
			want := fmt.Sprintf("Unit 1 (example/app#45 Implement config validation): boarded event %d commit %s base %s digest %s (%d files) differs from Approved event %d commit %s base %s digest %s (%d files)",
				boarded, tc.change.Tip, tc.change.Base, tc.change.Digest, tc.change.Files,
				approved, tc.anchor.Tip, tc.anchor.Base, tc.anchor.Digest, tc.anchor.Files)
			if c.Text != want {
				t.Errorf("Text = %q, want %q", c.Text, want)
			}
			for _, fact := range []string{fmt.Sprint(boarded), fmt.Sprint(approved), tc.change.Tip, tc.change.Base, tc.change.Digest, tc.anchor.Tip, tc.anchor.Base, tc.anchor.Digest} {
				if !strings.Contains(c.Text, fact) {
					t.Errorf("Text %q lacks fact %q", c.Text, fact)
				}
			}
		})
	}
}

// TestJudgeSameChangeFreeze checks frozen states and metadata mismatches, missing identity rows and no-commits.
func TestJudgeSameChangeFreeze(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mutate func(f *judgeFixture, approved, boarded ledger.EventID)
	}{
		{"boarded pending", func(f *judgeFixture, _, boarded ledger.EventID) {
			scPut(f, boarded, ledger.Change{State: ledger.ChangePending})
		}},
		{"anchor pending", func(f *judgeFixture, approved, _ ledger.EventID) {
			scPut(f, approved, ledger.Change{State: ledger.ChangePending})
		}},
		{"boarded unavailable", func(f *judgeFixture, _, boarded ledger.EventID) {
			scPut(f, boarded, ledger.Change{State: ledger.ChangeUnavailable})
		}},
		{"anchor unavailable", func(f *judgeFixture, approved, _ ledger.EventID) {
			scPut(f, approved, ledger.Change{State: ledger.ChangeUnavailable})
		}},
		{"boarded missing row", func(f *judgeFixture, _, boarded ledger.EventID) {
			delete(f.in.Changes, boarded)
		}},
		{"anchor missing row", func(f *judgeFixture, approved, _ ledger.EventID) {
			delete(f.in.Changes, approved)
		}},
		{"boarded empty state", func(f *judgeFixture, _, boarded ledger.EventID) {
			f.in.Changes[boarded] = ledger.Change{}
		}},
		{"version differs", func(f *judgeFixture, _, boarded ledger.EventID) {
			c := scReadyChange(scDigestA, 3)
			c.Version = 2
			scPut(f, boarded, c)
		}},
		{"rules differ", func(f *judgeFixture, _, boarded ledger.EventID) {
			c := scReadyChange(scDigestA, 3)
			c.Rules = "other-rules"
			scPut(f, boarded, c)
		}},
		{"object format differs", func(f *judgeFixture, _, boarded ledger.EventID) {
			c := scReadyChange(scDigestA, 3)
			c.ObjectFormat = "sha256"
			scPut(f, boarded, c)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _, approved, boarded := scSetup(t)
			scPut(f, approved, scReadyChange(scDigestA, 3))
			scPut(f, boarded, scReadyChange(scDigestB, 4))
			tc.mutate(f, approved, boarded)
			j := judgeSameChange(f.in, newJudgeIndex(f.in))
			if len(j.Found) != 0 {
				t.Fatalf("Found = %+v, want none", j.Found)
			}
			want := []candidateKey{{Kind: KindApprovalContentChanged, Key: scKey(boarded)}}
			if !slices.Equal(j.Frozen, want) {
				t.Errorf("Frozen = %+v, want %+v", j.Frozen, want)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		anchor ledger.Change
		change ledger.Change
	}{
		{"boarded no commits", scReadyChange(scDigestA, 3), ledger.Change{State: ledger.ChangeNoCommits}},
		{"anchor no commits", ledger.Change{State: ledger.ChangeNoCommits}, scReadyChange(scDigestA, 3)},
		{"both no commits", ledger.Change{State: ledger.ChangeNoCommits}, ledger.Change{State: ledger.ChangeNoCommits}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _, approved, boarded := scSetup(t)
			scPut(f, approved, tc.anchor)
			scPut(f, boarded, tc.change)
			joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
		})
	}
}

// TestJudgeSameChangeAnchorSelection checks lifecycle start, latest anchor by event ID, multiple boarded events and missing anchors.
func TestJudgeSameChangeAnchorSelection(t *testing.T) {
	t.Parallel()

	t.Run("no anchor has no candidate or freeze", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Rules = scRules(rules.RoleOwner)
		scPut(f, boarded, ledger.Change{State: ledger.ChangePending})
		joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
	})

	t.Run("anchor before latest reopened is ignored", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Rules = scRules(rules.RoleOwner)
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, boarded, scReadyChange(scDigestB, 4))
		joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
	})

	t.Run("deleted anchor is ignored", func(t *testing.T) {
		t.Parallel()
		f, unit, approved, boarded := scSetup(t)
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, boarded, scReadyChange(scDigestB, 4))
		scRemoveEvent(f, unit, approved)
		joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
	})

	t.Run("latest anchor by event ID is selected", func(t *testing.T) {
		t.Parallel()
		now := judgeSharedNow()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now})
		first := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, At: now})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now})
		second := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, At: now})
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, At: now})
		f.in.Rules = scRules(rules.RoleOwner)
		scPut(f, first, scReadyChange(scDigestA, 3))
		scPut(f, second, scReadyChange(scDigestB, 4))
		scPut(f, boarded, scReadyChange(scDigestA, 3))
		j := judgeSameChange(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindApprovalContentChanged, scKey(boarded))
		if !strings.Contains(c.Text, fmt.Sprintf("Approved event %d", second)) {
			t.Errorf("Text = %q, want anchor event %d", c.Text, second)
		}
		if strings.Contains(c.Text, fmt.Sprintf("Approved event %d", first)) {
			t.Errorf("Text = %q, must not use earlier anchor event %d", c.Text, first)
		}
	})

	t.Run("multiple boarded events have distinct keys", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		first := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		second := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Rules = scRules(rules.RoleOwner)
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, first, scReadyChange(scDigestB, 4))
		scPut(f, second, scReadyChange(scDigestB, 4))
		j := judgeSameChange(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 2 || len(j.Frozen) != 0 {
			t.Fatalf("judgement = %+v, want two candidates", j)
		}
		jfFindCandidate(t, j, KindApprovalContentChanged, scKey(first))
		jfFindCandidate(t, j, KindApprovalContentChanged, scKey(second))
	})

	t.Run("unboarded then boarded still uses latest approval", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		first := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		second := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Rules = scRules(rules.RoleOwner)
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, first, scReadyChange(scDigestA, 3))
		scPut(f, second, scReadyChange(scDigestB, 4))
		j := judgeSameChange(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 || len(j.Frozen) != 0 {
			t.Fatalf("judgement = %+v, want one candidate for the latest approval", j)
		}
		jfFindCandidate(t, j, KindApprovalContentChanged, scKey(second))
	})

	t.Run("reopened excludes anchor before reopening", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		oldApproved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		newApproved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Rules = scRules(rules.RoleOwner)
		scPut(f, oldApproved, scReadyChange(scDigestB, 4))
		scPut(f, newApproved, scReadyChange(scDigestA, 3))
		scPut(f, boarded, scReadyChange(scDigestA, 3))
		joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
	})

	t.Run("no lifecycle start treats item as existing from beginning", func(t *testing.T) {
		t.Parallel()
		f, unit, _, boarded := scSetup(t)
		created := f.in.Events[unit][0].ID
		scRemoveEvent(f, unit, created)
		approved := f.in.Events[unit][2].ID
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, boarded, scReadyChange(scDigestB, 4))
		j := judgeSameChange(f.in, newJudgeIndex(f.in))
		jfFindCandidate(t, j, KindApprovalContentChanged, scKey(boarded))
	})
}

// TestJudgeSameChangeGenericRules checks arbitrary anchor events, missing rules and no same-change rules.
func TestJudgeSameChangeGenericRules(t *testing.T) {
	t.Parallel()

	t.Run("other anchor event kind works", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Rules = &rules.Rules{Previous: []rules.Previous{{
			Event:      ledger.EventBoarded,
			Kind:       ledger.KindUnit,
			Previous:   []ledger.Event{ledger.EventSubmitted, ledger.EventApproved},
			SameChange: ledger.EventSubmitted,
			Tell:       []rules.Role{rules.RoleOwner},
		}}}
		scPut(f, submitted, scReadyChange(scDigestA, 3))
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, boarded, scReadyChange(scDigestB, 4))
		j := judgeSameChange(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindApprovalContentChanged, scKey(boarded))
		if !strings.Contains(c.Text, fmt.Sprintf("Submitted event %d", submitted)) {
			t.Errorf("Text = %q, want submitted anchor event %d", c.Text, submitted)
		}
	})

	t.Run("rules present without same-change produce nothing", func(t *testing.T) {
		t.Parallel()
		f, _, approved, boarded := scSetup(t)
		f.in.Rules = &rules.Rules{Previous: []rules.Previous{{
			Event:    ledger.EventBoarded,
			Kind:     ledger.KindUnit,
			Previous: []ledger.Event{ledger.EventApproved, ledger.EventUnboarded},
			Tell:     []rules.Role{rules.RoleOwner},
		}}}
		scPut(f, approved, ledger.Change{State: ledger.ChangePending})
		scPut(f, boarded, ledger.Change{State: ledger.ChangePending})
		joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
	})

	t.Run("nil rules freeze kind", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		f.in.Rules = nil
		j := judgeSameChange(f.in, newJudgeIndex(f.in))
		want := []candidateKey{{Kind: KindApprovalContentChanged}}
		if len(j.Found) != 0 || !slices.Equal(j.Frozen, want) {
			t.Errorf("judgement = %+v, want Frozen %+v", j, want)
		}
		order := judgeOrder(f.in, newJudgeIndex(f.in))
		if !slices.Contains(order.Frozen, candidateKey{Kind: KindApprovalContentChanged}) {
			t.Errorf("judgeOrder Frozen = %+v, want approval-content-changed", order.Frozen)
		}
	})

	t.Run("rule kind mismatch ignores event", func(t *testing.T) {
		t.Parallel()
		f, _, approved, boarded := scSetup(t)
		f.in.Rules = &rules.Rules{Previous: []rules.Previous{{
			Event:      ledger.EventBoarded,
			Kind:       ledger.KindTask,
			Previous:   []ledger.Event{ledger.EventApproved, ledger.EventUnboarded},
			SameChange: ledger.EventApproved,
			Tell:       []rules.Role{rules.RoleOwner},
		}}}
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, boarded, scReadyChange(scDigestB, 4))
		joWantNoFound(t, judgeSameChange(f.in, newJudgeIndex(f.in)))
	})
}

// TestJudgeSameChangeFlowIndependence checks same-change candidates and freezes merge with previous checks without changing commits-after-submit.
func TestJudgeSameChangeFlowIndependence(t *testing.T) {
	t.Parallel()

	t.Run("previous mismatch and content change are independent", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Rules = &rules.Rules{Previous: []rules.Previous{{
			Event:      ledger.EventBoarded,
			Kind:       ledger.KindUnit,
			Previous:   []ledger.Event{ledger.EventSubmitted, ledger.EventApproved},
			SameChange: ledger.EventApproved,
			Tell:       []rules.Role{rules.RoleOwner},
		}}}
		scPut(f, approved, scReadyChange(scDigestA, 3))
		scPut(f, boarded, scReadyChange(scDigestB, 4))
		j := judgeFlow(f.in)
		jfFindCandidate(t, j, KindPreviousMismatch, scKey(boarded))
		jfFindCandidate(t, j, KindApprovalContentChanged, scKey(boarded))
	})

	t.Run("previous mismatch and frozen content change are independent", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Rules = &rules.Rules{Previous: []rules.Previous{{
			Event:      ledger.EventBoarded,
			Kind:       ledger.KindUnit,
			Previous:   []ledger.Event{ledger.EventSubmitted, ledger.EventApproved},
			SameChange: ledger.EventApproved,
			Tell:       []rules.Role{rules.RoleOwner},
		}}}
		scPut(f, approved, ledger.Change{State: ledger.ChangePending})
		scPut(f, boarded, ledger.Change{State: ledger.ChangeReady})
		j := judgeFlow(f.in)
		jfFindCandidate(t, j, KindPreviousMismatch, scKey(boarded))
		if !slices.Contains(j.Frozen, candidateKey{Kind: KindApprovalContentChanged, Key: scKey(boarded)}) {
			t.Errorf("Frozen = %+v, want approval-content-changed %s", j.Frozen, scKey(boarded))
		}
		if c, ok := func() (candidate, bool) {
			for _, candidate := range j.Found {
				if candidate.Kind == KindApprovalContentChanged {
					return candidate, true
				}
			}
			return candidate{}, false
		}(); ok {
			t.Errorf("unexpected content candidate while frozen: %+v", c)
		}
	})

	t.Run("commits-after-submit still triggers with same-change rules", func(t *testing.T) {
		t.Parallel()
		now := jctNow()
		f := newJudgeFixture(now)
		f.in.Facts.TargetHead = jctTarget
		at := now.Add(time.Minute)
		unit := jctMakeUnit(f, "feature/x", 44, "Validate new config item", at)
		subAt := now.Add(2 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1, At: subAt})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC1, At: subAt.Add(time.Minute)})
		jctSetBranch(f, "feature/x", jctRemote(jctC2, subAt.Add(2*time.Minute)))
		f.in.Rules = scRules(rules.RoleOwner, rules.RoleAssignee)
		jctReachAll(t, f, func(from, commit string) bool { return false })
		j := jctJudge(f)
		jctRequireNoFrozen(t, j)
		if c, ok := jctFind(j, KindCommitsAfterSubmit, "item/1"); !ok {
			t.Fatalf("Found = %+v, want commits-after-submit", j.Found)
		} else if !slices.Equal(c.Tips, []string{jctC2}) {
			t.Errorf("Tips = %v, want [%s]", c.Tips, jctC2)
		}
	})

	t.Run("same-commit regression unchanged", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(judgeSharedNow())
		unit := f.item(ledger.KindUnit, 0, 45, "Implement config validation")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: jctC1})
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: jctC2})
		f.in.Rules = &rules.Rules{Previous: []rules.Previous{{
			Event:      ledger.EventApproved,
			Kind:       ledger.KindUnit,
			Previous:   []ledger.Event{ledger.EventSubmitted},
			SameCommit: true,
			Tell:       []rules.Role{rules.RoleOwner},
		}}}
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		jfFindCandidate(t, j, KindCommitMismatch, scKey(approved))
	})
}

// TestShippedRulesApprovalContentChanged checks that the shipped rules allow a rebuilt merge segment to differ from the approved change, while custom same-change rules still report it, and existing conditions stay unchanged.
func TestShippedRulesApprovalContentChanged(t *testing.T) {
	t.Parallel()

	t.Run("changed merge segment content has no anomaly", func(t *testing.T) {
		t.Parallel()
		f, _, approved, boarded := scShippedSetup(t)
		scPut(f, approved, scReadyChange(scDigestA, 3))
		segment := scReadyChange(scDigestB, 4)
		segment.Base, segment.Tip = scBaseB, scTipB
		scPut(f, boarded, segment)
		j := judgeFlow(f.in)
		if scHasCandidate(j, KindApprovalContentChanged) || scHasFrozen(j, KindApprovalContentChanged) {
			t.Fatalf("judgement = %+v, want no approval-content-changed", j)
		}
		if len(j.Found) != 0 || len(j.Frozen) != 0 {
			t.Fatalf("judgement = %+v, want none", j)
		}
	})

	t.Run("custom same-change still reports anomaly", func(t *testing.T) {
		t.Parallel()
		f, unit, approved, boarded := scShippedSetup(t)
		r := loadRulesFile(t)
		idx := mustFindPrevious(t, r, ledger.EventBoarded, []ledger.Kind{ledger.KindUnit})
		r.Previous[idx].SameChange = ledger.EventApproved
		f.in.Rules = r
		scPut(f, approved, scReadyChange(scDigestA, 3))
		segment := scReadyChange(scDigestB, 4)
		segment.Base, segment.Tip = scBaseB, scTipB
		scPut(f, boarded, segment)
		j := judgeFlow(f.in)
		c := jfFindCandidate(t, j, KindApprovalContentChanged, scKey(boarded))
		if c.Item != unit {
			t.Errorf("Item = %d, want %d", c.Item, unit)
		}
		if !slices.Equal(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		if len(j.Frozen) != 0 {
			t.Errorf("Frozen = %+v, want none", j.Frozen)
		}
	})

	t.Run("approved still requires the submitted commit", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			commit       string
			wantMismatch bool
		}{
			{"different commits", scTipB, true},
			{"same commit", scTipA, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, unit := scShippedUnit(t)
				f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: scTipA, Base: scBaseA})
				approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: tc.commit, Base: scBaseA})
				j := judgeOrder(f.in, newJudgeIndex(f.in))
				if tc.wantMismatch {
					joFindCandidate(t, j, KindCommitMismatch, scKey(approved))
					return
				}
				if scHasCandidate(j, KindCommitMismatch) {
					t.Fatalf("Found = %+v, want no commit-mismatch", j.Found)
				}
			})
		}
	})

	t.Run("completed unit still requires approved", func(t *testing.T) {
		t.Parallel()
		f, unit := scShippedUnit(t)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: scTipA, Base: scBaseA})
		completed := f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
		f.in.Recheck[unit] = true
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		joFindCandidate(t, j, KindPreviousMismatch, scKey(completed))
	})

	t.Run("landed still requires boarded", func(t *testing.T) {
		t.Parallel()
		f, unit := scShippedUnit(t)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: scTipA, Base: scBaseA})
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: scTipA, Base: scBaseA})
		landed := f.record(unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: scTipB})
		f.in.Recheck[unit] = true
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		joFindCandidate(t, j, KindPreviousMismatch, scKey(landed))
	})

	t.Run("reboard after unboarded stays allowed", func(t *testing.T) {
		t.Parallel()
		f, unit, _, _ := scShippedSetup(t)
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		boarded := f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded, Branch: "merge/unit-45", Commit: scTipB, Base: scBaseB})
		j := judgeOrder(f.in, newJudgeIndex(f.in))
		for _, c := range j.Found {
			if c.Kind == KindPreviousMismatch && c.Key == scKey(boarded) {
				t.Fatalf("unexpected previous-mismatch for reboard: %+v", c)
			}
		}
	})
}

// TestSameChangeGatherIdentities checks gather reads boarded and anchor identities in one batch call and propagates errors.
func TestSameChangeGatherIdentities(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	db, led, ext, svc := newGatherService(t, now)
	ext.putProject(project)
	led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "Unit ten", Status: ledger.EventBoarded})
	led.putEvents(10,
		ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, At: now.Add(-4 * time.Minute)},
		ledger.EventRecord{ID: 4, Item: 10, Event: ledger.EventApproved, At: now.Add(-2 * time.Minute)},
		ledger.EventRecord{ID: 5, Item: 10, Event: ledger.EventBoarded, At: now.Add(-time.Minute)},
	)
	led.putEventChange(4, scReadyChange(scDigestA, 3))
	led.putEventChange(5, scReadyChange(scDigestB, 4))
	r := scRules(rules.RoleOwner)

	in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r})
	calls := gatherCallsByMethod(led.calls, "ChangeOfMany")
	if len(calls) != 1 {
		t.Fatalf("ChangeOfMany calls = %+v, want one", calls)
	}
	if !slices.Equal(calls[0].EventIDs, []ledger.EventID{4, 5}) {
		t.Errorf("ChangeOfMany event IDs = %v, want [4 5]", calls[0].EventIDs)
	}
	if in.Changes[4].Digest != scDigestA || in.Changes[5].Digest != scDigestB {
		t.Errorf("Changes = %+v, want both identities", in.Changes)
	}
	gatherAssertSameTx(t, tx, led, ext)

	before := len(gatherCallsByMethod(led.calls, "ChangeOfMany"))
	noSameChange := &rules.Rules{Previous: []rules.Previous{{
		Event:    ledger.EventBoarded,
		Kind:     ledger.KindUnit,
		Previous: []ledger.Event{ledger.EventApproved},
	}}}
	_, _, _ = gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: noSameChange})
	if got := len(gatherCallsByMethod(led.calls, "ChangeOfMany")); got != before {
		t.Errorf("ChangeOfMany called without same-change rule: before %d after %d", before, got)
	}

	sentinel := errors.New("identity read failed")
	led.failOn("ChangeOfMany", sentinel)
	if _, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r}); !errors.Is(err, sentinel) {
		t.Errorf("gather error = %v, want sentinel", err)
	}
}

// TestApprovalContentChangedEndedUnitScheduledRecheck checks that an ended unit's
// raised approval-content-changed anomaly keeps it rechecked across scheduled checks.
func TestApprovalContentChangedEndedUnitScheduledRecheck(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Issue: 45, Title: "Implement config validation",
		Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-5 * time.Minute), Owner: 101,
	})
	f.led.putEvents(10,
		ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-20 * time.Minute)},
		ledger.EventRecord{ID: 2, Item: 10, Event: ledger.EventDispatched, ChangesStatus: true, At: now.Add(-18 * time.Minute)},
		ledger.EventRecord{ID: 3, Item: 10, Event: ledger.EventStarted, ChangesStatus: true, At: now.Add(-15 * time.Minute)},
		ledger.EventRecord{ID: 4, Item: 10, Event: ledger.EventSubmitted, Commit: scTipA, Base: scBaseA, ChangesStatus: true, At: now.Add(-10 * time.Minute)},
		ledger.EventRecord{ID: 5, Item: 10, Event: ledger.EventApproved, Commit: scTipA, Base: scBaseA, ChangesStatus: true, At: now.Add(-8 * time.Minute)},
		ledger.EventRecord{ID: 6, Item: 10, Event: ledger.EventBoarded, Commit: scTipA, Base: scBaseA, ChangesStatus: true, At: now.Add(-6 * time.Minute)},
		ledger.EventRecord{ID: 7, Item: 10, Event: ledger.EventLanded, ChangesStatus: true, At: now.Add(-5 * time.Minute)},
	)
	f.led.putEventChange(5, scReadyChange(scDigestA, 3))
	f.led.putEventChange(6, scReadyChange(scDigestB, 4))
	f.led.putChanges(ledger.Change{Seq: 1, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	req := checkRequest{Project: 1, Now: now, Rules: scRules(rules.RoleOwner, rules.RoleAssignee)}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("first check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies after first check = %d, want 1: %+v", len(rows), rows)
	}
	first := rows[0]
	if first.Kind != KindApprovalContentChanged || first.Key != "event/6" || first.itemID() != 10 {
		t.Fatalf("anomaly = %+v, want approval-content-changed for event/6 of item 10", first)
	}
	if first.RaisedAt == nil || !first.RaisedAt.Equal(now) || first.NotifiedAt == nil || !first.NotifiedAt.Equal(now) {
		t.Fatalf("anomaly raised_at=%v notified_at=%v, want both %v", first.RaisedAt, first.NotifiedAt, now)
	}

	req.Now = now.Add(time.Minute)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("second check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies after second check = %d, want 1: %+v", len(rows), rows)
	}
	after := rows[0]
	if after.ID != first.ID || after.Kind != KindApprovalContentChanged || after.Key != "event/6" || after.itemID() != 10 {
		t.Fatalf("anomaly after second check = %+v, want same row %d", after, first.ID)
	}
	if after.ClearedAt != nil {
		t.Errorf("anomaly cleared at %v, want kept without clear", after.ClearedAt)
	}
	if after.RaisedAt == nil || !after.RaisedAt.Equal(now) {
		t.Errorf("anomaly raised_at = %v, want original %v (no re-raise)", after.RaisedAt, now)
	}
	if after.NotifiedAt == nil || !after.NotifiedAt.Equal(now) {
		t.Errorf("anomaly notified_at = %v, want original %v", after.NotifiedAt, now)
	}
}

// TestApprovalContentChangedListLifecycle checks disappearance, persistence, dismissal suppression and per-event keys.
func TestApprovalContentChangedListLifecycle(t *testing.T) {
	t.Parallel()

	now := listBase.Add(10 * time.Minute)
	grace := 10 * time.Minute
	tell := []rules.Role{rules.RoleOwner, rules.RoleAssignee}
	cand := listTestCand(KindApprovalContentChanged, "event/5", 1, "content differs", "", false, tell, nil)

	actions, err := compareList(listInput{Now: now, Grace: grace, Project: 1, Result: judgement{Found: []candidate{cand}}})
	if err != nil {
		t.Fatalf("compareList new: %v", err)
	}
	if len(actions) != 1 || actions[0].Action != listCreateRaise {
		t.Fatalf("new actions = %s, want one create raise", listTestSignatures(actions))
	}

	raisedAt := now.Add(-time.Minute)
	row := listTestRow(t, KindApprovalContentChanged, "event/5", now.Add(-2*time.Minute))
	row.ID = 1
	row.RaisedAt = &raisedAt
	row.Text = cand.Text
	row.Tell = listTestTell(t, tell...)
	row.ProjectID = 1
	row.ItemID = itemIDPointer(1)

	actions, err = compareList(listInput{Now: now, Grace: grace, Project: 1, Rows: []anomalyRow{row}, Result: judgement{Found: []candidate{cand}}})
	if err != nil {
		t.Fatalf("compareList persistent: %v", err)
	}
	if len(actions) != 1 || actions[0].Action != listUpdate || actions[0].Row.ID != 1 {
		t.Fatalf("persistent actions = %s, want update row 1 without duplicate", listTestSignatures(actions))
	}

	actions, err = compareList(listInput{Now: now, Grace: grace, Project: 1, Rows: []anomalyRow{row}})
	if err != nil {
		t.Fatalf("compareList recovered: %v", err)
	}
	if len(actions) != 1 || actions[0].Action != listClear || actions[0].Row.ID != 1 {
		t.Fatalf("recovered actions = %s, want clear row 1", listTestSignatures(actions))
	}

	dismissedAt := now.Add(-time.Minute)
	dismissed := row
	dismissed.DismissedAt = &dismissedAt
	dismissed.DismissedBasis = listTestStringPtr(listTestBasis(t, ""))
	actions, err = compareList(listInput{Now: now, Grace: grace, Project: 1, Rows: []anomalyRow{dismissed}, Result: judgement{Found: []candidate{cand}}})
	if err != nil {
		t.Fatalf("compareList dismissed present: %v", err)
	}
	if len(actions) != 1 || actions[0].Action != listKeep || actions[0].Row.ID != 1 {
		t.Fatalf("dismissed present actions = %s, want keep row 1 without re-raise", listTestSignatures(actions))
	}
	actions, err = compareList(listInput{Now: now, Grace: grace, Project: 1, Rows: []anomalyRow{dismissed}})
	if err != nil {
		t.Fatalf("compareList dismissed gone: %v", err)
	}
	if len(actions) != 1 || actions[0].Action != listKeep || actions[0].Row.ID != 1 {
		t.Fatalf("dismissed gone actions = %s, want keep dismissed row", listTestSignatures(actions))
	}
	changed := cand
	changed.Text = "content differs differently"
	actions, err = compareList(listInput{Now: now, Grace: grace, Project: 1, Rows: []anomalyRow{dismissed}, Result: judgement{Found: []candidate{changed}}})
	if err != nil {
		t.Fatalf("compareList dismissed changed: %v", err)
	}
	if len(actions) != 1 || actions[0].Action != listKeep || actions[0].Row.ID != 1 {
		t.Fatalf("dismissed changed actions = %s, want keep dismissed row", listTestSignatures(actions))
	}

	second := listTestCand(KindApprovalContentChanged, "event/7", 1, "content differs", "", false, tell, nil)
	actions, err = compareList(listInput{Now: now, Grace: grace, Project: 1, Result: judgement{Found: []candidate{cand, second}}})
	if err != nil {
		t.Fatalf("compareList two boarded: %v", err)
	}
	if len(actions) != 2 || actions[0].Action != listCreateRaise || actions[1].Action != listCreateRaise {
		t.Fatalf("two boarded actions = %s, want two create raises", listTestSignatures(actions))
	}
	keys := []string{actions[0].Candidate.Key, actions[1].Candidate.Key}
	if !slices.Equal(keys, []string{"event/5", "event/7"}) {
		t.Errorf("two boarded keys = %v, want event/5 and event/7", keys)
	}

	frozen := []candidateKey{{Kind: KindApprovalContentChanged, Key: "event/5"}}
	actions, err = compareList(listInput{
		Now: now, Grace: grace, Project: 1,
		Rows:   []anomalyRow{row},
		Result: judgement{Found: []candidate{cand}, Frozen: frozen},
	})
	if err != nil {
		t.Fatalf("compareList frozen existing: %v", err)
	}
	if len(actions) != 1 || actions[0].Action != listKeep || actions[0].Row.ID != 1 {
		t.Fatalf("frozen existing actions = %s, want keep row 1 without clearing", listTestSignatures(actions))
	}
	actions, err = compareList(listInput{
		Now: now, Grace: grace, Project: 1,
		Result: judgement{Found: []candidate{cand}, Frozen: frozen},
	})
	if err != nil {
		t.Fatalf("compareList frozen new: %v", err)
	}
	if len(actions) != 0 {
		t.Fatalf("frozen new actions = %s, want none", listTestSignatures(actions))
	}
}
