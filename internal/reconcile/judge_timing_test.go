package reconcile

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func timingTestNow() time.Time {
	return time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
}

func timingTestName(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case ledger.Event:
		return string(x)
	default:
		panic("timingTestName: unsupported name type")
	}
}

func timingTestNames(vals ...any) []string {
	out := make([]string, len(vals))
	for i, v := range vals {
		out[i] = timingTestName(v)
	}
	return out
}

func timingTestFixed(after any, kind ledger.Kind, expect []string, limit time.Duration, tell ...rules.Role) rules.Within {
	return rules.Within{
		After:  timingTestName(after),
		Kind:   kind,
		Expect: expect,
		Limit:  rules.Limit{Fixed: limit},
		Tell:   tell,
	}
}

func timingTestTimes(after any, kind ledger.Kind, expect []string, times float64, atLeast time.Duration, tell ...rules.Role) rules.Within {
	return rules.Within{
		After:  timingTestName(after),
		Kind:   kind,
		Expect: expect,
		Limit:  rules.Limit{Times: times, AtLeast: atLeast},
		Tell:   tell,
	}
}

func timingTestRun(f *judgeFixture, rs ...rules.Within) judgement {
	f.in.Rules = &rules.Rules{Within: rs}
	return judgeTiming(f.in, newJudgeIndex(f.in))
}

func timingTestSingle(t *testing.T, j judgement) candidate {
	t.Helper()
	if len(j.Found) != 1 {
		t.Fatalf("Found has %d candidates, want 1: %+v (Frozen %+v)", len(j.Found), j.Found, j.Frozen)
	}
	return j.Found[0]
}

func timingTestKeys(j judgement) []string {
	keys := make([]string, len(j.Found))
	for i, c := range j.Found {
		keys[i] = c.Key
	}
	return keys
}

func timingTestFrozenSet(j judgement) map[string]bool {
	set := make(map[string]bool, len(j.Frozen))
	for _, k := range j.Frozen {
		set[k.Key] = true
	}
	return set
}

// TestJudgeTimingRulesNilFreezesOverdue checks that a nil rules pointer freezes
// the whole overdue kind, while an empty rule set does not.
func TestJudgeTimingRulesNilFreezesOverdue(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(timingTestNow())
	unit := f.item(ledger.KindUnit, 0, 7, "unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	f.advance(2 * time.Hour)

	f.in.Rules = nil
	got := judgeTiming(f.in, newJudgeIndex(f.in))
	if len(got.Found) != 0 {
		t.Fatalf("Found = %+v with nil rules, want none", got.Found)
	}
	wantFrozen := []candidateKey{{Kind: KindOverdue}}
	if !reflect.DeepEqual(got.Frozen, wantFrozen) {
		t.Errorf("Frozen = %+v, want %+v", got.Frozen, wantFrozen)
	}

	f.in.Rules = &rules.Rules{}
	got = judgeTiming(f.in, newJudgeIndex(f.in))
	if len(got.Found) != 0 || len(got.Frozen) != 0 {
		t.Errorf("empty rules: Found %+v Frozen %+v, want both empty", got.Found, got.Frozen)
	}
}

// TestJudgeTimingEventAfterBoundaries checks the event row of the start table
// just below, at, and above the limit, and that a status change stops timing.
func TestJudgeTimingEventAfterBoundaries(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 7, "Validate new config item")
	f.advance(5 * time.Minute)
	dispatchAt := f.in.Now
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	rule := timingTestFixed(ledger.EventDispatched, "", timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleOwner, rules.RoleAssignee)
	key := "dispatched/-/started/assignee,owner/item/1"

	f.advance(29 * time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
		t.Fatalf("29m: got %+v", got)
	}
	f.advance(time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
		t.Fatalf("exactly 30m: got %+v", got)
	}
	f.advance(time.Minute)
	got := timingTestRun(f, rule)
	c := timingTestSingle(t, got)
	check := candidate{
		candidateKey: candidateKey{Kind: KindOverdue, Key: key},
		Project:      f.in.Project.ID,
		Item:         unit,
		Tell:         []rules.Role{rules.RoleOwner, rules.RoleAssignee},
		Basis:        "from:" + dispatchAt.UTC().Format(time.RFC3339Nano),
		Text:         "Unit example/app#7 (Validate new config item): 31 minutes passed since Dispatched without reaching start; limit 30 minutes",
		Sources:      nil,
		Grace:        false,
	}
	if !reflect.DeepEqual(c, check) {
		t.Errorf("candidate = %+v\nwant %+v", c, check)
	}

	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
	f.advance(2 * time.Hour)
	if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
		t.Errorf("after started: got %+v, want none", got)
	}
}

// TestJudgeTimingDependencyWaitingBoundaries covers the dependency-waiting row
// for each expect form and the matching blocked step.
func TestJudgeTimingDependencyWaitingBoundaries(t *testing.T) {
	t.Parallel()
	type runningCase struct {
		name      string
		step      ledger.Step
		expect    []string
		wantFound bool
		wantText  string
		wantKey   string
	}
	cases := []runningCase{
		{
			name:      "start only at start step",
			step:      ledger.StepStart,
			expect:    []string{rules.DependenciesMet},
			wantFound: true,
			wantKey:   "dependency-waiting/unit/dependencies-met/assignee,owner/item/2",
			wantText:  "Unit example/app#10 (Waiting unit) is waiting for Unit example/app#9 (Dependency unit) to become Landed; 24 hours 1 minute passed without all dependencies blocking start being satisfied; limit 24 hours",
		},
		{
			name:      "start only at board step",
			step:      ledger.StepBoard,
			expect:    []string{rules.DependenciesMet},
			wantFound: false,
		},
		{
			name:      "board only at board step",
			step:      ledger.StepBoard,
			expect:    []string{rules.BoardDependenciesMet},
			wantFound: true,
			wantKey:   "dependency-waiting/unit/board-dependencies-met/assignee,owner/item/2",
			wantText:  "Unit example/app#10 (Waiting unit) is waiting for Unit example/app#9 (Dependency unit) to become Landed; 24 hours 1 minute passed without all dependencies blocking boarding being satisfied; limit 24 hours",
		},
		{
			name:      "board only at start step",
			step:      ledger.StepStart,
			expect:    []string{rules.BoardDependenciesMet},
			wantFound: false,
		},
		{
			name:      "both at start step",
			step:      ledger.StepStart,
			expect:    []string{rules.DependenciesMet, rules.BoardDependenciesMet},
			wantFound: true,
			wantKey:   "dependency-waiting/unit/board-dependencies-met,dependencies-met/assignee,owner/item/2",
			wantText:  "Unit example/app#10 (Waiting unit) is waiting for Unit example/app#9 (Dependency unit) to become Landed; 24 hours 1 minute passed without all dependencies blocking start being satisfied; limit 24 hours",
		},
		{
			name:      "both at board step",
			step:      ledger.StepBoard,
			expect:    []string{rules.DependenciesMet, rules.BoardDependenciesMet},
			wantFound: true,
			wantKey:   "dependency-waiting/unit/board-dependencies-met,dependencies-met/assignee,owner/item/2",
			wantText:  "Unit example/app#10 (Waiting unit) is waiting for Unit example/app#9 (Dependency unit) to become Landed; 24 hours 1 minute passed without all dependencies blocking boarding being satisfied; limit 24 hours",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(timingTestNow())
			dep := f.item(ledger.KindUnit, 0, 9, "Dependency unit")
			unit := f.item(ledger.KindUnit, 0, 10, "Waiting unit")
			f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
			blockedAt := f.in.Now
			f.in.Blocking[unit] = &ledger.Blocking{
				Step: tc.step,
				Dependencies: []ledger.Dependency{{
					On:     dep,
					Until:  ledger.EventLanded,
					Blocks: tc.step,
					Reason: "needs landed",
					Met:    false,
				}},
				Since: blockedAt,
			}
			rule := timingTestFixed(rules.DependencyWaiting, ledger.KindUnit, tc.expect, 24*time.Hour, rules.RoleOwner, rules.RoleAssignee)
			if !tc.wantFound {
				f.advance(30 * time.Hour)
				got := timingTestRun(f, rule)
				if len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Errorf("mismatched step: got %+v, want none", got)
				}
				return
			}
			f.advance(23*time.Hour + 59*time.Minute)
			if got := timingTestRun(f, rule); len(got.Found) != 0 {
				t.Fatalf("23h59m: got %+v, want none", got)
			}
			f.advance(time.Minute)
			if got := timingTestRun(f, rule); len(got.Found) != 0 {
				t.Fatalf("exactly 24h: got %+v, want none", got)
			}
			f.advance(time.Minute)
			c := timingTestSingle(t, timingTestRun(f, rule))
			if c.Key != tc.wantKey {
				t.Errorf("Key = %q, want %q", c.Key, tc.wantKey)
			}
			if c.Text != tc.wantText {
				t.Errorf("Text = %q\nwant %q", c.Text, tc.wantText)
			}
			if c.Basis != "from:"+blockedAt.UTC().Format(time.RFC3339Nano) {
				t.Errorf("Basis = %q, want start %v", c.Basis, blockedAt)
			}
			if len(c.Sources) != 0 || c.Grace {
				t.Errorf("Sources = %v Grace = %v, want none and false", c.Sources, c.Grace)
			}
			if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
				t.Errorf("Tell = %v, want rule order", c.Tell)
			}
		})
	}
}

// TestJudgeTimingChildrenEndedBoundaries checks the children-ended start row:
// boundaries, restarting after all units ended, and inactive cases.
func TestJudgeTimingChildrenEndedBoundaries(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	f := newJudgeFixture(now)
	task := f.item(ledger.KindTask, 0, 1, "Task 1")
	u1 := f.item(ledger.KindUnit, task, 2, "u1")
	u2 := f.item(ledger.KindUnit, task, 3, "u2")
	f.advance(5 * time.Minute)
	f.record(u1, ledger.EventRecord{Event: ledger.EventCompleted})
	f.advance(5 * time.Minute)
	endedAt := f.in.Now
	f.record(u2, ledger.EventRecord{Event: ledger.EventWithdrawn})
	rule := timingTestFixed(rules.ChildrenEnded, ledger.KindTask, timingTestNames(ledger.EventCompleted), time.Hour, rules.RoleOwner)

	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("just ended: got %+v, want none", got)
	}
	f.advance(59 * time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("59m: got %+v, want none", got)
	}
	f.advance(time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("exactly 1h: got %+v, want none", got)
	}
	f.advance(time.Minute)
	c := timingTestSingle(t, timingTestRun(f, rule))
	if c.Key != "children-ended/task/completed/owner/item/1" {
		t.Errorf("Key = %q", c.Key)
	}
	if c.Basis != "from:"+endedAt.UTC().Format(time.RFC3339Nano) {
		t.Errorf("Basis = %q, want %v", c.Basis, endedAt)
	}
	wantText := "Task example/app#1 (Task 1): 1 hour 1 minute passed since all units ended without reaching Completed; limit 1 hour"
	if c.Text != wantText {
		t.Errorf("Text = %q\nwant %q", c.Text, wantText)
	}

	f.advance(4 * time.Hour)
	reopenedAt := f.in.Now
	f.record(task, ledger.EventRecord{Event: ledger.EventReopened})
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("after task reopened: got %+v, want none", got)
	}
	f.advance(61 * time.Minute)
	c = timingTestSingle(t, timingTestRun(f, rule))
	if c.Basis != "from:"+reopenedAt.UTC().Format(time.RFC3339Nano) {
		t.Errorf("Basis after reopen = %q, want %v", c.Basis, reopenedAt)
	}

	noUnits := newJudgeFixture(now)
	noUnitsTask := noUnits.item(ledger.KindTask, 0, 4, "No units")
	noUnits.advance(5 * time.Hour)
	if got := timingTestRun(noUnits, rule); len(got.Found) != 0 {
		t.Errorf("task with no units: got %+v, want none (task %d)", got, noUnitsTask)
	}

	unfinished := newJudgeFixture(now)
	ut := unfinished.item(ledger.KindTask, 0, 5, "Unfinished")
	unfinished.item(ledger.KindUnit, ut, 6, "u")
	unfinished.advance(5 * time.Hour)
	if got := timingTestRun(unfinished, rule); len(got.Found) != 0 {
		t.Errorf("task with an unfinished unit: got %+v, want none", got)
	}
}

// TestJudgeTimingTargetCIBoundaries checks target-ci-started and target-ci-failed
// start, stop, boundaries, and project candidates.
func TestJudgeTimingTargetCIBoundaries(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("started", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Facts.CI = &external.CIRound{Commit: "abcdef1234567", StartedAt: now}
		rule := timingTestFixed(rules.TargetCIStarted, "", timingTestNames(rules.TargetCIFinished), 30*time.Minute, rules.RoleOwner)
		f.advance(29 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("29m: got %+v", got)
		}
		f.advance(time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("exactly 30m: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Key != "target-ci-started/-/target-ci-finished/owner/project" {
			t.Errorf("Key = %q", c.Key)
		}
		if c.Item != 0 || c.Project != f.in.Project.ID {
			t.Errorf("Item = %d Project = %d, want 0 and project", c.Item, c.Project)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("Tell = %v", c.Tell)
		}
		if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceGitHub}) {
			t.Errorf("Sources = %v, want github", c.Sources)
		}
		if c.Basis != "from:"+now.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q", c.Basis)
		}
		wantText := "project example/app: 31 minutes passed since the latest CI run on the target branch started without the latest CI run on the target branch finishing; limit 30 minutes"
		if c.Text != wantText {
			t.Errorf("Text = %q\nwant %q", c.Text, wantText)
		}

		f.in.Facts.CI.FinishedAt = f.in.Now
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Errorf("finished round: got %+v, want none", got)
		}
	})

	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		round := &external.CIRound{Commit: "abcdef1234567", StartedAt: now, FinishedAt: now.Add(5 * time.Minute), Failed: []string{"test"}}
		f.in.Facts.CI = round
		f.in.Facts.CIFailure = round
		f.in.Facts.CIFailingSince = now.Add(5 * time.Minute)
		rule := timingTestFixed(rules.TargetCIFailed, "", timingTestNames(rules.TargetCIRecovered), 2*time.Hour, rules.RoleOwner)
		f.advance(2*time.Hour + 4*time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("1h59m after failing: got %+v", got)
		}
		f.advance(time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("exactly 2h after failing: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Key != "target-ci-failed/-/target-ci-recovered/owner/project" {
			t.Errorf("Key = %q", c.Key)
		}
		wantText := "project example/app: 2 hours 1 minute passed since CI on the target branch failed without CI on the target branch recovering; limit 2 hours"
		if c.Text != wantText {
			t.Errorf("Text = %q\nwant %q", c.Text, wantText)
		}
		if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceGitHub}) {
			t.Errorf("Sources = %v, want github", c.Sources)
		}

		f.in.Facts.CIFailure = nil
		f.in.Facts.CIFailingSince = time.Time{}
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Errorf("recovered: got %+v, want none", got)
		}
	})
}

// TestJudgeTimingTargetCIUntimedPeriods checks that github outages and service
// gaps are subtracted from target-ci-started and target-ci-failed rules while a
// remote outage is not.
func TestJudgeTimingTargetCIUntimedPeriods(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	const (
		ciCommit   = "abcdef1234567"
		startedKey = "target-ci-started/-/target-ci-finished/owner/project"
		failedKey  = "target-ci-failed/-/target-ci-recovered/owner/project"
	)
	cases := []struct {
		name    string
		failed  bool
		limit   time.Duration
		key     string
		outages []external.Outage
		gaps    []ledger.Span
	}{
		{
			name:    "started subtracts github outage",
			limit:   30 * time.Minute,
			key:     startedKey,
			outages: []external.Outage{{Source: external.SourceGitHub, From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)}},
		},
		{
			name:  "started subtracts gap",
			limit: 30 * time.Minute,
			key:   startedKey,
			gaps:  []ledger.Span{{From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)}},
		},
		{
			name:    "failed subtracts github outage",
			failed:  true,
			limit:   2 * time.Hour,
			key:     failedKey,
			outages: []external.Outage{{Source: external.SourceGitHub, From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)}},
		},
		{
			name:   "failed subtracts gap",
			failed: true,
			limit:  2 * time.Hour,
			key:    failedKey,
			gaps:   []ledger.Span{{From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			var rule rules.Within
			if tc.failed {
				round := &external.CIRound{Commit: ciCommit, StartedAt: now.Add(-10 * time.Minute), FinishedAt: now, Failed: []string{"test"}}
				f.in.Facts.CI = round
				f.in.Facts.CIFailure = round
				f.in.Facts.CIFailingSince = now
				rule = timingTestFixed(rules.TargetCIFailed, "", timingTestNames(rules.TargetCIRecovered), tc.limit, rules.RoleOwner)
			} else {
				f.in.Facts.CI = &external.CIRound{Commit: ciCommit, StartedAt: now}
				rule = timingTestFixed(rules.TargetCIStarted, "", timingTestNames(rules.TargetCIFinished), tc.limit, rules.RoleOwner)
			}
			f.in.Interval = 5 * time.Minute
			f.in.Outages = append([]external.Outage(nil), tc.outages...)
			f.in.Gaps = append([]ledger.Span(nil), tc.gaps...)
			f.advance(tc.limit + 15*time.Minute)
			if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
				t.Fatalf("at limit+15m: got %+v, want none", got)
			}
			f.advance(time.Minute)
			c := timingTestSingle(t, timingTestRun(f, rule))
			if c.Key != tc.key {
				t.Errorf("Key = %q, want %q", c.Key, tc.key)
			}
			if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceGitHub}) {
				t.Errorf("Sources = %v, want github", c.Sources)
			}
		})
	}

	t.Run("remote outage is not subtracted", func(t *testing.T) {
		t.Parallel()
		for _, failed := range []bool{false, true} {
			name := "started"
			limit := 30 * time.Minute
			key := startedKey
			if failed {
				name = "failed"
				limit = 2 * time.Hour
				key = failedKey
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(now)
				var rule rules.Within
				if failed {
					round := &external.CIRound{Commit: ciCommit, StartedAt: now.Add(-10 * time.Minute), FinishedAt: now, Failed: []string{"test"}}
					f.in.Facts.CI = round
					f.in.Facts.CIFailure = round
					f.in.Facts.CIFailingSince = now
					rule = timingTestFixed(rules.TargetCIFailed, "", timingTestNames(rules.TargetCIRecovered), limit, rules.RoleOwner)
				} else {
					f.in.Facts.CI = &external.CIRound{Commit: ciCommit, StartedAt: now}
					rule = timingTestFixed(rules.TargetCIStarted, "", timingTestNames(rules.TargetCIFinished), limit, rules.RoleOwner)
				}
				f.in.Interval = 5 * time.Minute
				f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)}}
				f.advance(limit)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("at limit: got %+v, want none", got)
				}
				f.advance(time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				if c.Key != key {
					t.Errorf("Key = %q, want %q", c.Key, key)
				}
			})
		}
	})
}

// TestJudgeTimingLimitMultiples checks usual-time multiples, the five-record
// threshold, the at-least floor, missing usual entries, and UsualCI.
func TestJudgeTimingLimitMultiples(t *testing.T) {
	t.Parallel()
	type eventCase struct {
		name      string
		median    time.Duration
		count     int
		hasUsual  bool
		atJustNo  time.Duration
		atExact   time.Duration
		atOverdue time.Duration
		wantText  string
	}
	cases := []eventCase{
		{
			name:      "45m five records gives 2h15m",
			median:    45 * time.Minute,
			count:     5,
			hasUsual:  true,
			atJustNo:  2*time.Hour + 14*time.Minute,
			atExact:   2*time.Hour + 15*time.Minute,
			atOverdue: 2*time.Hour + 16*time.Minute,
			wantText:  "limit 2 hours 15 minutes",
		},
		{
			name:      "45m four records gives 1h floor",
			median:    45 * time.Minute,
			count:     4,
			hasUsual:  true,
			atJustNo:  59 * time.Minute,
			atExact:   time.Hour,
			atOverdue: time.Hour + time.Minute,
			wantText:  "limit 1 hour",
		},
		{
			name:      "10m five records gives 1h floor",
			median:    10 * time.Minute,
			count:     5,
			hasUsual:  true,
			atJustNo:  59 * time.Minute,
			atExact:   time.Hour,
			atOverdue: time.Hour + time.Minute,
			wantText:  "limit 1 hour",
		},
		{
			name:      "10m four records gives 1h floor",
			median:    10 * time.Minute,
			count:     4,
			hasUsual:  true,
			atJustNo:  59 * time.Minute,
			atExact:   time.Hour,
			atOverdue: time.Hour + time.Minute,
			wantText:  "limit 1 hour",
		},
		{
			name:      "missing usual entry uses floor",
			hasUsual:  false,
			atJustNo:  59 * time.Minute,
			atExact:   time.Hour,
			atOverdue: time.Hour + time.Minute,
			wantText:  "limit 1 hour",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(timingTestNow())
			unit := f.item(ledger.KindUnit, 0, 7, "Unit")
			f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
			if tc.hasUsual {
				f.in.Usual[usualKey{Kind: ledger.KindUnit, From: ledger.EventDispatched, To: timingTestName(ledger.EventStarted)}] = usual{Median: tc.median, Count: tc.count}
			}
			rule := timingTestTimes(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 3, time.Hour, rules.RoleAssignee)
			f.advance(tc.atJustNo)
			if got := timingTestRun(f, rule); len(got.Found) != 0 {
				t.Fatalf("%v: got %+v, want none", tc.atJustNo, got)
			}
			f.advance(tc.atExact - tc.atJustNo)
			if got := timingTestRun(f, rule); len(got.Found) != 0 {
				t.Fatalf("exactly %v: got %+v, want none", tc.atExact, got)
			}
			f.advance(tc.atOverdue - tc.atExact)
			c := timingTestSingle(t, timingTestRun(f, rule))
			if !strings.Contains(c.Text, tc.wantText) {
				t.Errorf("Text = %q, want substring %q", c.Text, tc.wantText)
			}
		})
	}

	t.Run("target ci uses UsualCI", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(timingTestNow())
		f.in.Facts.CI = &external.CIRound{Commit: "abcdef1234567", StartedAt: f.in.Now}
		f.in.UsualCI = usual{Median: 45 * time.Minute, Count: 5}
		f.in.Usual[usualKey{Kind: ledger.KindUnit, From: ledger.EventDispatched, To: "target-ci-finished"}] = usual{Median: 10 * time.Minute, Count: 5}
		rule := timingTestTimes(rules.TargetCIStarted, "", timingTestNames(rules.TargetCIFinished), 3, 30*time.Minute, rules.RoleOwner)
		f.advance(2*time.Hour + 15*time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("exactly 2h15m: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if !strings.Contains(c.Text, "limit 2 hours 15 minutes") {
			t.Errorf("Text = %q, want 2h15m limit", c.Text)
		}

		f.in.UsualCI = usual{Median: 45 * time.Minute, Count: 4}
		f.in.Facts.CI.StartedAt = f.in.Now
		f.advance(30 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("floor exactly 30m: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c = timingTestSingle(t, timingTestRun(f, rule))
		if !strings.Contains(c.Text, "limit 30 minutes") {
			t.Errorf("Text = %q, want 30m floor", c.Text)
		}

		f.in.UsualCI = usual{Median: 10 * time.Minute, Count: 5}
		f.in.Facts.CI.StartedAt = f.in.Now
		f.advance(30 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("3x10m equals 30m floor: got %+v, want none at exact 30m", got)
		}
		f.advance(time.Minute)
		c = timingTestSingle(t, timingTestRun(f, rule))
		if !strings.Contains(c.Text, "limit 30 minutes") {
			t.Errorf("Text = %q, want 30m limit", c.Text)
		}
	})
}

// TestJudgeTimingKindApplicability checks that an empty kind applies to every
// kind the after event applies to, with each item's own usual duration.
func TestJudgeTimingKindApplicability(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 1, "Unit")
	wi := f.item(ledger.KindWorkItem, unit, 0, "Work item")
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
	f.record(wi, ledger.EventRecord{Event: ledger.EventStarted})
	f.in.Usual[usualKey{Kind: ledger.KindUnit, From: ledger.EventStarted, To: timingTestName(ledger.EventSubmitted)}] = usual{Median: 45 * time.Minute, Count: 5}
	f.in.Usual[usualKey{Kind: ledger.KindWorkItem, From: ledger.EventStarted, To: timingTestName(ledger.EventSubmitted)}] = usual{Median: 10 * time.Minute, Count: 5}
	rule := timingTestTimes(ledger.EventStarted, "", timingTestNames(ledger.EventSubmitted), 3, 2*time.Hour, rules.RoleAssignee)

	f.advance(2*time.Hour + 15*time.Minute)
	got := timingTestRun(f, rule)
	if !reflect.DeepEqual(timingTestKeys(got), []string{"started/-/submitted/assignee/item/2"}) {
		t.Fatalf("at 2h15m keys = %v, want only work item", timingTestKeys(got))
	}
	f.advance(time.Minute)
	got = timingTestRun(f, rule)
	want := []string{"started/-/submitted/assignee/item/1", "started/-/submitted/assignee/item/2"}
	if !reflect.DeepEqual(timingTestKeys(got), want) {
		t.Errorf("at 2h16m keys = %v, want %v", timingTestKeys(got), want)
	}

	g := newJudgeFixture(now)
	gUnit := g.item(ledger.KindUnit, 0, 1, "Unit")
	gWI := g.item(ledger.KindWorkItem, gUnit, 0, "Work item")
	g.record(gUnit, ledger.EventRecord{Event: ledger.EventStarted})
	g.record(gWI, ledger.EventRecord{Event: ledger.EventStarted})
	unitRule := timingTestFixed(ledger.EventStarted, ledger.KindUnit, timingTestNames(ledger.EventSubmitted), 2*time.Hour, rules.RoleAssignee)
	g.advance(2*time.Hour + time.Minute)
	got = timingTestRun(g, unitRule)
	if !reflect.DeepEqual(timingTestKeys(got), []string{"started/unit/submitted/assignee/item/1"}) {
		t.Errorf("explicit unit kind keys = %v", timingTestKeys(got))
	}
}

// TestJudgeTimingUsualOrderAndTell checks that usualKey.To keeps rule order
// while Key sorts expect and tell, and that Tell keeps rule order.
func TestJudgeTimingUsualOrderAndTell(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(timingTestNow())
	unit := f.item(ledger.KindUnit, 0, 7, "Unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
	f.in.Usual[usualKey{
		Kind: ledger.KindUnit,
		From: ledger.EventSubmitted,
		To:   "returned,approved",
	}] = usual{Median: 45 * time.Minute, Count: 5}
	rule := timingTestTimes(ledger.EventSubmitted, ledger.KindUnit, timingTestNames(ledger.EventReturned, ledger.EventApproved), 3, time.Hour, rules.RoleOwner, rules.RoleAssignee)

	f.advance(time.Hour + 10*time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("1h10m: got %+v, want none because rule-order usual key gives 2h15m", got)
	}
	f.advance(time.Hour + 6*time.Minute)
	c := timingTestSingle(t, timingTestRun(f, rule))
	if c.Key != "submitted/unit/approved,returned/assignee,owner/item/1" {
		t.Errorf("Key = %q", c.Key)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
		t.Errorf("Tell = %v, want rule order [owner assignee]", c.Tell)
	}
	wantText := "Unit example/app#7 (Unit): 2 hours 16 minutes passed since Submitted without reaching Returned or Approved; limit 2 hours 15 minutes"
	if c.Text != wantText {
		t.Errorf("Text = %q\nwant %q", c.Text, wantText)
	}
}

// TestJudgeTimingUntimedPending checks pending spans alone, for a work item
// combined with its unit, before start, ongoing, crossing now, and for derived rules.
func TestJudgeTimingUntimedPending(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("single span boundaries", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Pendings[unit] = []ledger.Span{{From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(40 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("40m minus 10m pending = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("before start ignored", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Pendings[unit] = []ledger.Span{{From: now.Add(-10 * time.Minute), To: now.Add(-5 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("ongoing and resolved", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Pendings[unit] = []ledger.Span{{From: now.Add(10 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("ongoing pending at 3h: got %+v, want none", got)
		}
		f.in.Pendings[unit][0].To = now.Add(20 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if !strings.Contains(c.Text, "2 hours 50 minutes passed") {
			t.Errorf("resolved pending text = %q, want elapsed 2h50m", c.Text)
		}
	})

	t.Run("crossing now", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Pendings[unit] = []ledger.Span{{From: now.Add(20 * time.Minute), To: now.Add(60 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(45 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("crossing now at 45m: got %+v, want none", got)
		}
		f.advance(26 * time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("work item merges unit pendings", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 1, "Unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "Work item")
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted})
		f.in.Pendings[wi] = []ledger.Span{{From: now.Add(10 * time.Minute), To: now.Add(30 * time.Minute)}}
		f.in.Pendings[unit] = []ledger.Span{{From: now.Add(20 * time.Minute), To: now.Add(40 * time.Minute)}}
		rule := timingTestFixed(ledger.EventStarted, ledger.KindWorkItem, timingTestNames(ledger.EventCompleted), time.Hour, rules.RoleAssignee)
		f.advance(time.Hour + 30*time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("merged 30m pending at 1h30m: got %+v, want none", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("dependency waiting and children ended deduct pending", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Blocking[unit] = &ledger.Blocking{Step: ledger.StepStart, Since: now}
		f.in.Pendings[unit] = []ledger.Span{{From: now.Add(2 * time.Hour), To: now.Add(4 * time.Hour)}}
		rule := timingTestFixed(rules.DependencyWaiting, ledger.KindUnit, timingTestNames(rules.DependenciesMet), 24*time.Hour, rules.RoleOwner)
		f.advance(26 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("dep waiting with 2h pending at 26h: got %+v, want none", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))

		g := newJudgeFixture(now)
		task := g.item(ledger.KindTask, 0, 8, "Task")
		u := g.item(ledger.KindUnit, task, 9, "u")
		g.advance(time.Minute)
		g.record(u, ledger.EventRecord{Event: ledger.EventCompleted})
		g.in.Pendings[task] = []ledger.Span{{From: g.in.Now.Add(20 * time.Minute), To: g.in.Now.Add(40 * time.Minute)}}
		cRule := timingTestFixed(rules.ChildrenEnded, ledger.KindTask, timingTestNames(ledger.EventCompleted), time.Hour, rules.RoleOwner)
		endedAt := g.in.Now
		g.advance(time.Hour + 20*time.Minute)
		if got := timingTestRun(g, cRule); len(got.Found) != 0 {
			t.Fatalf("children ended with 20m pending at 1h20m: got %+v, want none", got)
		}
		if endedAt.IsZero() {
			t.Fatal("test setup: zero endedAt")
		}
		g.advance(time.Minute)
		timingTestSingle(t, timingTestRun(g, cRule))
	})
}

// TestJudgeTimingUntimedBlocked checks blocked spans for every current status
// in the design table, including created and reopened dispatch deducting unit
// start blocks, board blocks ignored there, and the submitted status ignoring
// board blocks.
func TestJudgeTimingUntimedBlocked(t *testing.T) {
	t.Parallel()
	type blockedCase struct {
		name       string
		status     ledger.Event
		expect     string
		wantKey    string
		startSpan  ledger.Span
		boardSpan  ledger.Span
		notBlocked bool
	}
	now := timingTestNow()
	minus10 := now.Add(10 * time.Minute)
	minus20 := now.Add(20 * time.Minute)
	startWin := ledger.Span{From: minus10, To: minus20}
	boardWin := ledger.Span{From: now.Add(time.Minute), To: now.Add(50 * time.Minute)}
	longWin := ledger.Span{From: now.Add(time.Minute), To: now.Add(50 * time.Minute)}
	approvedStart := ledger.Span{From: minus10, To: now.Add(40 * time.Minute)}
	cases := []blockedCase{
		{"created deducts start block", ledger.EventCreated, timingTestName(ledger.EventDispatched), "created/unit/dispatched/assignee/item/1", startWin, boardWin, false},
		{"dispatched uses start", ledger.EventDispatched, timingTestName(ledger.EventStarted), "dispatched/unit/started/assignee/item/1", startWin, boardWin, false},
		{"returned uses start", ledger.EventReturned, timingTestName(ledger.EventStarted), "returned/unit/started/assignee/item/1", startWin, boardWin, false},
		{"reopened deducts start block", ledger.EventReopened, timingTestName(ledger.EventDispatched), "reopened/unit/dispatched/assignee/item/1", startWin, boardWin, false},
		{"approved uses board", ledger.EventApproved, timingTestName(ledger.EventBoarded), "approved/unit/boarded/assignee/item/1", approvedStart, startWin, false},
		{"unboarded uses board", ledger.EventUnboarded, timingTestName(ledger.EventStarted), "unboarded/unit/started/assignee/item/1", approvedStart, startWin, false},
		{"started ignores", ledger.EventStarted, timingTestName(ledger.EventSubmitted), "started/unit/submitted/assignee/item/1", longWin, longWin, true},
		{"submitted ignores", ledger.EventSubmitted, timingTestName(ledger.EventApproved), "submitted/unit/approved/assignee/item/1", longWin, longWin, true},
		{"boarded ignores", ledger.EventBoarded, timingTestName(ledger.EventLanded), "boarded/unit/landed/assignee/item/1", longWin, longWin, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			unit := f.item(ledger.KindUnit, 0, 7, "Unit")
			if tc.status != ledger.EventCreated {
				f.record(unit, ledger.EventRecord{Event: tc.status})
			}
			f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
				ledger.StepStart: {tc.startSpan},
				ledger.StepBoard: {tc.boardSpan},
			}
			rule := timingTestFixed(string(tc.status), ledger.KindUnit, timingTestNames(tc.expect), 30*time.Minute, rules.RoleAssignee)
			if tc.notBlocked {
				f.advance(31 * time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				if c.Key != tc.wantKey {
					t.Errorf("Key = %q, want %q", c.Key, tc.wantKey)
				}
				return
			}
			f.advance(40 * time.Minute)
			if got := timingTestRun(f, rule); len(got.Found) != 0 {
				t.Fatalf("40m minus 10m blocked = 30m exact: got %+v", got)
			}
			f.advance(time.Minute)
			c := timingTestSingle(t, timingTestRun(f, rule))
			if c.Key != tc.wantKey {
				t.Errorf("Key = %q, want %q", c.Key, tc.wantKey)
			}
		})
	}

	t.Run("ongoing before start and crossing now", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)

		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: now.Add(-10 * time.Minute), To: now.Add(-5 * time.Minute)}}}
		f.advance(31 * time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))

		f2 := newJudgeFixture(now)
		u2 := f2.item(ledger.KindUnit, 0, 7, "Unit")
		f2.record(u2, ledger.EventRecord{Event: ledger.EventDispatched})
		f2.in.Blocked[u2] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: now.Add(10 * time.Minute)}}}
		f2.advance(3 * time.Hour)
		if got := timingTestRun(f2, rule); len(got.Found) != 0 {
			t.Fatalf("ongoing blocked: got %+v, want none", got)
		}

		f3 := newJudgeFixture(now)
		u3 := f3.item(ledger.KindUnit, 0, 7, "Unit")
		f3.record(u3, ledger.EventRecord{Event: ledger.EventDispatched})
		f3.in.Blocked[u3] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: now.Add(20 * time.Minute), To: now.Add(60 * time.Minute)}}}
		f3.advance(45 * time.Minute)
		if got := timingTestRun(f3, rule); len(got.Found) != 0 {
			t.Fatalf("blocked crossing now: got %+v, want none", got)
		}
		f3.advance(30 * time.Minute)
		timingTestSingle(t, timingTestRun(f3, rule))
	})
}

// TestJudgeTimingDispatchBlockedSteps checks that created and reopened dispatch
// timers deduct unit start blocks while board blocks stay ignored, pending
// spans still merge, and later statuses keep their start and board protections.
func TestJudgeTimingDispatchBlockedSteps(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	setup := func(t *testing.T, status ledger.Event) (*judgeFixture, ledger.ItemID, time.Time) {
		t.Helper()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		if status == ledger.EventReopened {
			f.advance(5 * time.Minute)
			f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
			f.advance(5 * time.Minute)
			f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		}
		return f, unit, f.in.Now
	}

	t.Run("start span deducted at effective limit", func(t *testing.T) {
		t.Parallel()
		limits := []struct {
			name      string
			times     float64
			median    time.Duration
			count     int
			wantLimit time.Duration
			role      rules.Role
		}{
			{name: "fixed 30m", wantLimit: 30 * time.Minute, role: rules.RoleAssignee},
			{name: "3x at least 30m floor", times: 3, wantLimit: 30 * time.Minute, role: rules.RoleOwner},
			{name: "3x usual 20m gives 60m", times: 3, median: 20 * time.Minute, count: 5, wantLimit: time.Hour, role: rules.RoleOwner},
		}
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
			for _, closed := range []bool{false, true} {
				spanKind := "open"
				if closed {
					spanKind = "closed"
				}
				for _, lc := range limits {
					t.Run(string(status)+"/"+spanKind+"/"+lc.name, func(t *testing.T) {
						t.Parallel()
						f, unit, start := setup(t, status)
						span := ledger.Span{From: start}
						if closed {
							span.To = start.Add(20 * time.Minute)
						}
						f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{ledger.StepStart: {span}}
						var rule rules.Within
						if lc.times == 0 {
							rule = timingTestFixed(status, ledger.KindUnit, timingTestNames(ledger.EventDispatched), lc.wantLimit, lc.role)
						} else {
							if lc.count > 0 {
								f.in.Usual[usualKey{Kind: ledger.KindUnit, From: status, To: timingTestName(ledger.EventDispatched)}] = usual{Median: lc.median, Count: lc.count}
							}
							rule = timingTestTimes(status, ledger.KindUnit, timingTestNames(ledger.EventDispatched), lc.times, 30*time.Minute, lc.role)
						}
						if closed {
							f.advance(lc.wantLimit + 20*time.Minute)
						} else {
							f.advance(3 * time.Hour)
							f.in.Blocked[unit][ledger.StepStart][0].To = f.in.Now
							f.advance(lc.wantLimit)
						}
						if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
							t.Fatalf("at effective limit %v: got %+v, want none", lc.wantLimit, got)
						}
						f.advance(time.Minute)
						c := timingTestSingle(t, timingTestRun(f, rule))
						wantKey := string(status) + "/unit/dispatched/" + string(lc.role) + "/item/1"
						if c.Key != wantKey {
							t.Errorf("Key = %q, want %q", c.Key, wantKey)
						}
						if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
							t.Errorf("Basis = %q, want start %v", c.Basis, start)
						}
						if want := timingFormatDuration(lc.wantLimit+time.Minute) + " passed"; !strings.Contains(c.Text, want) {
							t.Errorf("Text = %q, want substring %q", c.Text, want)
						}
						if want := "limit " + timingFormatDuration(lc.wantLimit); !strings.Contains(c.Text, want) {
							t.Errorf("Text = %q, want substring %q", c.Text, want)
						}
					})
				}
			}
		}
	})

	t.Run("pending span still subtracted", func(t *testing.T) {
		t.Parallel()
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
			t.Run(string(status), func(t *testing.T) {
				t.Parallel()
				f, unit, start := setup(t, status)
				f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: start, To: start.Add(5 * time.Minute)}}}
				f.in.Pendings[unit] = []ledger.Span{{From: start.Add(10 * time.Minute), To: start.Add(20 * time.Minute)}}
				rule := timingTestFixed(status, ledger.KindUnit, timingTestNames(ledger.EventDispatched), 30*time.Minute, rules.RoleAssignee)
				f.advance(45 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("45m minus 5m block minus 10m pending = 30m exact: got %+v", got)
				}
				f.advance(time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
					t.Errorf("Basis = %q, want start %v", c.Basis, start)
				}
				if !strings.Contains(c.Text, "31 minutes passed") {
					t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
				}
			})
		}
	})

	t.Run("board span ignored", func(t *testing.T) {
		t.Parallel()
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
			for _, closed := range []bool{false, true} {
				spanKind := "open"
				if closed {
					spanKind = "closed"
				}
				t.Run(string(status)+"/"+spanKind, func(t *testing.T) {
					t.Parallel()
					f, unit, start := setup(t, status)
					span := ledger.Span{From: start}
					if closed {
						span.To = start.Add(20 * time.Minute)
					}
					f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{ledger.StepBoard: {span}}
					rule := timingTestFixed(status, ledger.KindUnit, timingTestNames(ledger.EventDispatched), 30*time.Minute, rules.RoleAssignee)
					f.advance(30 * time.Minute)
					if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
						t.Fatalf("exactly 30m: got %+v, want none", got)
					}
					f.advance(time.Minute)
					c := timingTestSingle(t, timingTestRun(f, rule))
					wantKey := string(status) + "/unit/dispatched/assignee/item/1"
					if c.Key != wantKey {
						t.Errorf("Key = %q, want %q", c.Key, wantKey)
					}
					if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
						t.Errorf("Basis = %q, want start %v", c.Basis, start)
					}
				})
			}
		}
	})

	t.Run("dispatched keeps start block", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.advance(time.Minute)
		dispatchAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: dispatchAt}}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("open start block at 3h: got %+v, want none", got)
		}
		f.in.Blocked[unit][ledger.StepStart][0].To = f.in.Now
		f.advance(30 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("30m after block = exact limit: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Key != "dispatched/unit/started/assignee/item/1" {
			t.Errorf("Key = %q", c.Key)
		}
		if c.Basis != "from:"+dispatchAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want dispatch %v", c.Basis, dispatchAt)
		}
	})

	t.Run("returned keeps start block", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		returnedAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{ledger.StepStart: {{From: returnedAt}}}
		rule := timingTestFixed(ledger.EventReturned, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(2 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("open start block at 2h: got %+v, want none", got)
		}
		f.in.Blocked[unit][ledger.StepStart][0].To = f.in.Now
		f.advance(30 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("30m after block = exact limit: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Key != "returned/unit/started/assignee/item/1" {
			t.Errorf("Key = %q", c.Key)
		}
		if c.Basis != "from:"+returnedAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want return %v", c.Basis, returnedAt)
		}
	})

	t.Run("approved keeps board block", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		approvedAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{ledger.StepBoard: {{From: approvedAt}}}
		rule := timingTestFixed(ledger.EventApproved, ledger.KindUnit, timingTestNames(ledger.EventBoarded), 30*time.Minute, rules.RoleAssignee)
		f.advance(2 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("open board block at 2h: got %+v, want none", got)
		}
		f.in.Blocked[unit][ledger.StepBoard][0].To = f.in.Now
		f.advance(30 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("30m after block = exact limit: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Key != "approved/unit/boarded/assignee/item/1" {
			t.Errorf("Key = %q", c.Key)
		}
		if c.Basis != "from:"+approvedAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want approval %v", c.Basis, approvedAt)
		}
	})

	t.Run("unboarded keeps board block", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		unboardedAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {{From: unboardedAt}},
			ledger.StepBoard: {{From: unboardedAt}},
		}
		rule := timingTestFixed(ledger.EventUnboarded, ledger.KindUnit, timingTestNames(ledger.EventStarted, ledger.EventBoarded), 30*time.Minute, rules.RoleAssignee)
		f.advance(2 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("open board block at 2h: got %+v, want none", got)
		}
		f.in.Blocked[unit][ledger.StepBoard][0].To = f.in.Now
		f.advance(30 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("30m after board block = exact limit: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Key != "unboarded/unit/boarded,started/assignee/item/1" {
			t.Errorf("Key = %q", c.Key)
		}
		if c.Basis != "from:"+unboardedAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want unboard %v", c.Basis, unboardedAt)
		}
	})
}

// TestJudgeTimingUntimedOverlapAllFour checks that all four untimed periods are
// clipped and merged once, including the interval added after outages and gaps.
func TestJudgeTimingUntimedOverlapAllFour(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 7, "Unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
	f.in.Interval = 5 * time.Minute
	f.in.Pendings[unit] = []ledger.Span{{From: now.Add(10 * time.Minute), To: now.Add(40 * time.Minute)}}
	f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
		ledger.StepBoard: {{From: now.Add(30 * time.Minute), To: now.Add(50 * time.Minute)}},
	}
	f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: now.Add(45 * time.Minute), To: now.Add(55 * time.Minute)}}
	f.in.Gaps = []ledger.Span{{From: now.Add(55 * time.Minute), To: now.Add(65 * time.Minute)}}
	rule := timingTestFixed(ledger.EventApproved, ledger.KindUnit, timingTestNames(ledger.EventLanded), 2*time.Hour, rules.RoleOwner)

	f.advance(3 * time.Hour)
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("merged untimed 60m at 3h leaves 2h exact: got %+v", got)
	}
	f.advance(time.Minute)
	c := timingTestSingle(t, timingTestRun(f, rule))
	if c.Key != "approved/unit/landed/owner/item/1" {
		t.Errorf("Key = %q", c.Key)
	}
	if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceRemote}) {
		t.Errorf("Sources = %v, want remote", c.Sources)
	}
}

func timingTestWait(f *judgeFixture, id ledger.WaitID, item ledger.ItemID, kind string, from, to time.Time) {
	f.in.ItemWaits[item] = append(f.in.ItemWaits[item], ledger.Wait{
		ID: id, Project: f.in.Project.ID, Item: item, Kind: kind, StartedAt: from, StartedBy: 3, EndedAt: to,
	})
}

// TestJudgeTimingUntimedWaits checks which waits on an item pause its event
// rules, how their spans are clipped and merged, and the resulting text.
func TestJudgeTimingUntimedWaits(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("kinds and rules", func(t *testing.T) {
		t.Parallel()
		type kindCase struct {
			status  ledger.Event
			expect  []string
			kind    string
			deducts bool
		}
		var cases []kindCase
		for _, kind := range []string{ledger.WaitLoad, ledger.WaitConflict, ledger.WaitExternal, ledger.WaitAnswer} {
			cases = append(cases,
				kindCase{ledger.EventDispatched, timingTestNames(ledger.EventStarted), kind, true},
				kindCase{ledger.EventCreated, timingTestNames(ledger.EventDispatched), kind, kind == ledger.WaitAnswer},
			)
		}
		cases = append(cases,
			kindCase{ledger.EventReturned, timingTestNames(ledger.EventStarted), ledger.WaitExternal, true},
			kindCase{ledger.EventUnboarded, timingTestNames(ledger.EventStarted, ledger.EventBoarded), ledger.WaitExternal, true},
			kindCase{ledger.EventSubmitted, timingTestNames(ledger.EventApproved, ledger.EventReturned), ledger.WaitAnswer, true},
			kindCase{ledger.EventSubmitted, timingTestNames(ledger.EventApproved, ledger.EventReturned), ledger.WaitExternal, false},
		)
		for _, tc := range cases {
			t.Run(string(tc.status)+" "+tc.kind, func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(now)
				unit := f.item(ledger.KindUnit, 0, 7, "Unit")
				if tc.status != ledger.EventCreated {
					f.record(unit, ledger.EventRecord{Event: tc.status})
				}
				timingTestWait(f, 1, unit, tc.kind, now.Add(10*time.Minute), now.Add(20*time.Minute))
				rule := timingTestFixed(tc.status, ledger.KindUnit, tc.expect, 30*time.Minute, rules.RoleAssignee)
				f.advance(40 * time.Minute)
				got := timingTestRun(f, rule)
				if !tc.deducts {
					c := timingTestSingle(t, got)
					if !strings.Contains(c.Text, "40 minutes passed") {
						t.Errorf("Text = %q, want 40 minutes without deduction", c.Text)
					}
					return
				}
				if len(got.Found) != 0 {
					t.Fatalf("40m minus 10m wait = 30m exact: got %+v", got)
				}
				f.advance(time.Minute)
				timingTestSingle(t, timingTestRun(f, rule))
			})
		}
	})

	t.Run("open wait counts to now", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		timingTestWait(f, 1, unit, ledger.WaitExternal, now.Add(10*time.Minute), time.Time{})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("open wait at 3h: got %+v, want none", got)
		}
		f.in.ItemWaits[unit][0].EndedAt = now.Add(20 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if !strings.Contains(c.Text, "2 hours 50 minutes passed") {
			t.Errorf("ended wait text = %q, want elapsed 2h50m", c.Text)
		}
	})

	t.Run("clipped at the start", func(t *testing.T) {
		t.Parallel()
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)

		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		timingTestWait(f, 1, unit, ledger.WaitExternal, now.Add(-10*time.Minute), now.Add(5*time.Minute))
		f.advance(35 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("35m minus 5m after start = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))

		g := newJudgeFixture(now)
		u := g.item(ledger.KindUnit, 0, 7, "Unit")
		g.record(u, ledger.EventRecord{Event: ledger.EventDispatched})
		timingTestWait(g, 1, u, ledger.WaitExternal, now.Add(-20*time.Minute), now.Add(-10*time.Minute))
		g.advance(31 * time.Minute)
		timingTestSingle(t, timingTestRun(g, rule))
	})

	t.Run("overlap counted once", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		timingTestWait(f, 1, unit, ledger.WaitLoad, now.Add(10*time.Minute), now.Add(30*time.Minute))
		f.in.Pendings[unit] = []ledger.Span{{From: now.Add(20 * time.Minute), To: now.Add(40 * time.Minute)}}
		f.in.Gaps = []ledger.Span{{From: now.Add(25 * time.Minute), To: now.Add(35 * time.Minute)}}
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {{From: now.Add(35 * time.Minute), To: now.Add(45 * time.Minute)}},
		}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(65 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("merged untimed 35m at 65m leaves 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("work item wait does not pause its unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "Work item")
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		timingTestWait(f, 1, wi, ledger.WaitAnswer, now.Add(10*time.Minute), now.Add(20*time.Minute))
		rule := timingTestFixed(ledger.EventStarted, ledger.KindUnit, timingTestNames(ledger.EventSubmitted), 30*time.Minute, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Item != unit {
			t.Errorf("Item = %d, want unit %d", c.Item, unit)
		}
	})

	t.Run("unit wait does not pause its work item", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "Work item")
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted})
		timingTestWait(f, 1, unit, ledger.WaitAnswer, now.Add(10*time.Minute), now.Add(20*time.Minute))
		rule := timingTestFixed(ledger.EventStarted, ledger.KindWorkItem, timingTestNames(ledger.EventCompleted), 30*time.Minute, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Item != wi {
			t.Errorf("Item = %d, want work item %d", c.Item, wi)
		}
	})

	t.Run("item-less and other items' waits", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		other := f.item(ledger.KindUnit, 0, 8, "Other")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.ItemWaits[0] = []ledger.Wait{{ID: 1, Project: f.in.Project.ID, Kind: ledger.WaitAnswer, StartedAt: now.Add(10 * time.Minute), StartedBy: 3}}
		timingTestWait(f, 2, other, ledger.WaitAnswer, now.Add(10*time.Minute), time.Time{})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Item != unit {
			t.Errorf("Item = %d, want unit %d", c.Item, unit)
		}
	})

	t.Run("derived and project rules", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Blocking[unit] = &ledger.Blocking{Step: ledger.StepStart, Since: now}
		timingTestWait(f, 1, unit, ledger.WaitAnswer, now.Add(10*time.Minute), now.Add(20*time.Minute))
		depRule := timingTestFixed(rules.DependencyWaiting, ledger.KindUnit, timingTestNames(rules.DependenciesMet), 30*time.Minute, rules.RoleOwner)
		f.advance(31 * time.Minute)
		timingTestSingle(t, timingTestRun(f, depRule))

		g := newJudgeFixture(now)
		task := g.item(ledger.KindTask, 0, 8, "Task")
		u := g.item(ledger.KindUnit, task, 9, "u")
		g.advance(time.Minute)
		g.record(u, ledger.EventRecord{Event: ledger.EventCompleted})
		endedAt := g.in.Now
		timingTestWait(g, 1, task, ledger.WaitAnswer, endedAt.Add(10*time.Minute), endedAt.Add(20*time.Minute))
		childrenRule := timingTestFixed(rules.ChildrenEnded, ledger.KindTask, timingTestNames(ledger.EventCompleted), time.Hour, rules.RoleOwner)
		g.advance(time.Hour + time.Minute)
		timingTestSingle(t, timingTestRun(g, childrenRule))

		h := newJudgeFixture(now)
		hu := h.item(ledger.KindUnit, 0, 7, "Unit")
		h.record(hu, ledger.EventRecord{Event: ledger.EventDispatched})
		h.in.Facts.CI = &external.CIRound{Commit: "abcdef1234567", StartedAt: now}
		timingTestWait(h, 1, hu, ledger.WaitAnswer, now.Add(10*time.Minute), now.Add(20*time.Minute))
		ciRule := timingTestFixed(rules.TargetCIStarted, "", timingTestNames(rules.TargetCIFinished), 30*time.Minute, rules.RoleOwner)
		h.advance(31 * time.Minute)
		timingTestSingle(t, timingTestRun(h, ciRule))
	})

	t.Run("dismissal restarts from the dismissal", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))

		dismissedAt := f.in.Now
		f.in.Dismissed[candidateKey{Kind: KindOverdue, Key: timingKey(rule, unit)}] = dismissedAt
		timingTestWait(f, 1, unit, ledger.WaitAnswer, now.Add(20*time.Minute), dismissedAt.Add(20*time.Minute))
		f.in.Now = dismissedAt.Add(50 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("50m after dismissal minus 20m wait = 30m exact: got %+v", got)
		}
		f.in.Now = dismissedAt.Add(51 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Basis != "from:"+dismissedAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want dismissal %v", c.Basis, dismissedAt)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want 31 minutes counted after the dismissal", c.Text)
		}
	})

	t.Run("recorded times only", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.ItemWaits[unit] = []ledger.Wait{{
			ID: 1, Project: f.in.Project.ID, Item: unit, Kind: ledger.WaitExternal, StartedBy: 3,
			StartedAt: now.Add(10 * time.Minute), StartOccurredAt: now,
			EndedAt: now.Add(20 * time.Minute), EndOccurredAt: now.Add(30 * time.Minute),
		}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(40 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("40m minus 10m recorded wait = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("text shows the deducted elapsed time", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Validate new config item")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		timingTestWait(f, 1, unit, ledger.WaitExternal, now.Add(10*time.Minute), now.Add(20*time.Minute))
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleOwner, rules.RoleAssignee)
		f.in.Now = now.Add(52*time.Minute + 45*time.Second)
		c := timingTestSingle(t, timingTestRun(f, rule))
		want := "Unit example/app#7 (Validate new config item): 42 minutes passed since Dispatched without reaching start; limit 30 minutes"
		if c.Text != want {
			t.Errorf("Text = %q\nwant %q", c.Text, want)
		}
	})
}

// TestJudgeTimingOutageExtension checks source-specific outages, interval
// extension, outages before start, and freezing while the source is unreadable.
func TestJudgeTimingOutageExtension(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("relevant source extended by interval", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Interval = 5 * time.Minute
		f.in.Outages = []external.Outage{
			{Source: external.SourceRemote, From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)},
			{Source: external.SourceGitHub, From: now.Add(15 * time.Minute), To: now.Add(45 * time.Minute)},
			{Source: external.SourceClone, From: now.Add(5 * time.Minute), To: now.Add(50 * time.Minute)},
		}
		rule := timingTestFixed(ledger.EventBoarded, ledger.KindUnit, timingTestNames(ledger.EventLanded, ledger.EventUnboarded), time.Hour, rules.RoleOwner)
		f.advance(time.Hour + 15*time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("1h15m minus 15m = 1h exact: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceRemote}) {
			t.Errorf("Sources = %v, want remote", c.Sources)
		}
	})

	t.Run("outage before start ignored", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Interval = 5 * time.Minute
		f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: now.Add(-30 * time.Minute), To: now.Add(-10 * time.Minute)}}
		rule := timingTestFixed(ledger.EventBoarded, ledger.KindUnit, timingTestNames(ledger.EventLanded), time.Hour, rules.RoleOwner)
		f.advance(time.Hour + time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("ongoing outage freezes", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: now.Add(5 * time.Minute)}}
		rule := timingTestFixed(ledger.EventBoarded, ledger.KindUnit, timingTestNames(ledger.EventLanded), time.Hour, rules.RoleOwner)
		f.advance(2 * time.Hour)
		got := timingTestRun(f, rule)
		if len(got.Found) != 0 {
			t.Fatalf("Found = %+v with ongoing remote outage, want none", got.Found)
		}
		want := map[string]bool{"boarded/unit/landed/owner/item/1": true}
		if !reflect.DeepEqual(timingTestFrozenSet(got), want) {
			t.Errorf("Frozen = %+v, want %v", got.Frozen, want)
		}
	})

	t.Run("ends before start with interval reaching past start", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = 5 * time.Minute
		f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: now.Add(-10 * time.Minute), To: now.Add(-2 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventLanded), 30*time.Minute, rules.RoleOwner)
		f.advance(33 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("33m minus 3m = 30m exact: got %+v, want none", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})
}

// TestJudgeTimingGapExtension checks gap clipping, interval extension, gaps
// before start, future gaps, and gaps crossing now.
func TestJudgeTimingGapExtension(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("extended and future gap ignored", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = 5 * time.Minute
		f.in.Gaps = []ledger.Span{
			{From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)},
			{From: now.Add(50 * time.Minute), To: now.Add(70 * time.Minute)},
		}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(45 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("45m minus 15m extended gap = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("before start ignored", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = 5 * time.Minute
		f.in.Gaps = []ledger.Span{{From: now.Add(-30 * time.Minute), To: now.Add(-10 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("ongoing gap", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = 5 * time.Minute
		f.in.Gaps = []ledger.Span{{From: now.Add(10 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("ongoing gap at 3h: got %+v, want none", got)
		}
		f.in.Gaps[0].To = now.Add(20 * time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("crossing now", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = 5 * time.Minute
		f.in.Gaps = []ledger.Span{{From: now.Add(20 * time.Minute), To: now.Add(60 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(45 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("gap crossing now at 45m: got %+v, want none", got)
		}
		f.advance(46 * time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("ends before start with interval reaching past start", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = 5 * time.Minute
		f.in.Gaps = []ledger.Span{{From: now.Add(-10 * time.Minute), To: now.Add(-2 * time.Minute)}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(33 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("33m minus 3m = 30m exact: got %+v, want none", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})
}

// TestJudgeTimingSourceFreeze checks that only matching, source-dependent keys
// freeze when a source is unavailable, and that left or ended states do not.
func TestJudgeTimingSourceFreeze(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("only matching source dependent key freezes", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		u1 := f.item(ledger.KindUnit, 0, 1, "Waiting to board")
		f.record(u1, ledger.EventRecord{Event: ledger.EventBoarded})
		u2 := f.item(ledger.KindUnit, 0, 2, "Unboarded")
		f.record(u2, ledger.EventRecord{Event: ledger.EventBoarded})
		f.record(u2, ledger.EventRecord{Event: ledger.EventUnboarded})
		u3 := f.item(ledger.KindUnit, 0, 3, "Withdrawn")
		f.record(u3, ledger.EventRecord{Event: ledger.EventBoarded})
		f.record(u3, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(31 * time.Minute)
		delete(f.in.Facts.ReadAt, external.SourceRemote)

		remoteRule := timingTestFixed(ledger.EventBoarded, ledger.KindUnit, timingTestNames(ledger.EventLanded, ledger.EventUnboarded), time.Hour, rules.RoleOwner, rules.RoleAssignee)
		localRule := timingTestFixed(ledger.EventBoarded, ledger.KindUnit, timingTestNames(ledger.EventUnboarded), 30*time.Minute, rules.RoleAssignee)
		got := timingTestRun(f, remoteRule, localRule)
		if !reflect.DeepEqual(timingTestKeys(got), []string{"boarded/unit/unboarded/assignee/item/1"}) {
			t.Errorf("Found keys = %v, want only local rule for item 1", timingTestKeys(got))
		}
		wantFrozen := map[string]bool{"boarded/unit/landed,unboarded/assignee,owner/item/1": true}
		if !reflect.DeepEqual(timingTestFrozenSet(got), wantFrozen) {
			t.Errorf("Frozen = %+v, want %v", got.Frozen, wantFrozen)
		}
	})

	t.Run("rule without source dependency still fires", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(31 * time.Minute)
		delete(f.in.Facts.ReadAt, external.SourceGitHub)
		f.in.Outages = []external.Outage{{Source: external.SourceGitHub, From: now}}
		rule := timingTestFixed(ledger.EventStarted, ledger.KindUnit, timingTestNames(ledger.EventSubmitted), 30*time.Minute, rules.RoleAssignee)
		got := timingTestRun(f, rule)
		timingTestSingle(t, got)
		if len(got.Frozen) != 0 {
			t.Errorf("Frozen = %+v, want none", got.Frozen)
		}
	})

	t.Run("target ci active freezes but inactive does not", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Facts.CI = &external.CIRound{Commit: "abcdef1234567", StartedAt: now}
		startedRule := timingTestFixed(rules.TargetCIStarted, "", timingTestNames(rules.TargetCIFinished), 30*time.Minute, rules.RoleOwner)
		failedRule := timingTestFixed(rules.TargetCIFailed, "", timingTestNames(rules.TargetCIRecovered), time.Hour, rules.RoleOwner)
		f.advance(31 * time.Minute)
		delete(f.in.Facts.ReadAt, external.SourceGitHub)
		got := timingTestRun(f, startedRule, failedRule)
		if len(got.Found) != 0 {
			t.Fatalf("Found = %+v, want none", got.Found)
		}
		wantFrozen := map[string]bool{"target-ci-started/-/target-ci-finished/owner/project": true}
		if !reflect.DeepEqual(timingTestFrozenSet(got), wantFrozen) {
			t.Errorf("Frozen = %+v, want %v", got.Frozen, wantFrozen)
		}

		f.in.Facts.CI.FinishedAt = now.Add(5 * time.Minute)
		got = timingTestRun(f, startedRule)
		if len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Errorf("finished CI: got %+v, want none", got)
		}

		round := &external.CIRound{Commit: "abcdef1234567", StartedAt: now, FinishedAt: now.Add(5 * time.Minute)}
		f.in.Facts.CIFailure = round
		f.in.Facts.CIFailingSince = now.Add(5 * time.Minute)
		got = timingTestRun(f, failedRule)
		wantFrozen = map[string]bool{"target-ci-failed/-/target-ci-recovered/owner/project": true}
		if len(got.Found) != 0 || !reflect.DeepEqual(timingTestFrozenSet(got), wantFrozen) {
			t.Errorf("active failed CI: Found %+v Frozen %+v, want frozen %v", got.Found, got.Frozen, wantFrozen)
		}

		f.in.Facts.CIFailure = nil
		f.in.Facts.CIFailingSince = time.Time{}
		got = timingTestRun(f, failedRule)
		if len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Errorf("recovered CI: got %+v, want none", got)
		}
	})
}

// TestJudgeTimingEngineerChange checks that a re-dispatch restarts the current
// step and that a sleep gap is excluded and extended by one interval.
func TestJudgeTimingEngineerChange(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("re-dispatch restarts step", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 10})
		f.advance(20 * time.Minute)
		redispatchAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 11})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(29 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("29m after re-dispatch: got %+v", got)
		}
		f.advance(time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("exactly 30m after re-dispatch: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Basis != "from:"+redispatchAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want re-dispatch %v", c.Basis, redispatchAt)
		}
	})

	t.Run("eight hour sleep", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = time.Minute
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)

		f.advance(10 * time.Minute)
		sleepStart := f.in.Now
		wake := sleepStart.Add(8 * time.Hour)
		f.in.Gaps = []ledger.Span{{From: sleepStart, To: wake}}
		f.advance(8 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("at wake after 10m awake: got %+v", got)
		}
		f.advance(20 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("wake+20m: elapsed 29m after interval extension, got %+v", got)
		}
		f.advance(time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("wake+21m: elapsed 30m exact, got %+v", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})
}

// TestJudgeTimingWithdrawnUnit checks REQ-reconcile-025 for a withdrawn unit,
// its unfinished work item, a restart without new work-item events, and resume.
func TestJudgeTimingWithdrawnUnit(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("work item under withdrawn and restarted unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		task := f.item(ledger.KindTask, 0, 1, "Task")
		unit := f.item(ledger.KindUnit, task, 2, "Unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "Work item")
		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted})
		rule := timingTestFixed(ledger.EventStarted, ledger.KindWorkItem, timingTestNames(ledger.EventCompleted), 2*time.Hour, rules.RoleAssignee)
		f.advance(2*time.Hour + time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Item != wi {
			t.Fatalf("Item = %d, want %d", c.Item, wi)
		}

		withdrawAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("after unit withdrawn: got %+v, want none", got)
		}

		f.advance(time.Hour)
		reopenAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		if !withdrawAt.Before(reopenAt) {
			t.Fatal("test setup: reopen not after withdraw")
		}
		f.advance(5 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("unit restarted without new work-item event: got %+v, want none", got)
		}

		f.record(wi, ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(2*time.Hour + time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})

	t.Run("unit itself", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 2, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleOwner)
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("withdrawn unit: got %+v, want none", got)
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("reopened unit without dispatch: got %+v, want none", got)
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(31 * time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})
}

// TestJudgeTimingDismissalRestarts checks dismissal restart timing, Basis
// changes, and that an earlier dismissal does not move the start.
func TestJudgeTimingDismissalRestarts(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 7, "Unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleOwner, rules.RoleAssignee)
	key := "dispatched/unit/started/assignee,owner/item/1"

	f.advance(31 * time.Minute)
	before := timingTestSingle(t, timingTestRun(f, rule))
	if before.Basis != "from:"+now.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("before Basis = %q", before.Basis)
	}
	dismissedAt := f.in.Now
	f.in.Dismissed[candidateKey{Kind: KindOverdue, Key: key}] = dismissedAt

	f.in.Now = dismissedAt.Add(25 * time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("25m after dismissal: got %+v, want none", got)
	}
	f.in.Now = dismissedAt.Add(30 * time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("exactly 30m after dismissal: got %+v, want none", got)
	}
	f.in.Now = dismissedAt.Add(31 * time.Minute)
	after := timingTestSingle(t, timingTestRun(f, rule))
	if after.Basis != "from:"+dismissedAt.UTC().Format(time.RFC3339Nano) {
		t.Errorf("after Basis = %q, want dismissal %v", after.Basis, dismissedAt)
	}
	if after.Basis == before.Basis {
		t.Errorf("Basis did not change after dismissal")
	}

	g := newJudgeFixture(now)
	u := g.item(ledger.KindUnit, 0, 8, "Unit")
	g.advance(10 * time.Minute)
	start := g.in.Now
	g.record(u, ledger.EventRecord{Event: ledger.EventDispatched})
	g.in.Dismissed[candidateKey{Kind: KindOverdue, Key: "dispatched/unit/started/assignee,owner/item/1"}] = now.Add(5 * time.Minute)
	g.advance(31 * time.Minute)
	c := timingTestSingle(t, timingTestRun(g, rule))
	if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
		t.Errorf("dismissal before start changed Basis to %q, want %v", c.Basis, start)
	}
}

// TestJudgeTimingTwoRulesSameState checks doubled rules for another recipient,
// dismissal independence, and Key stability when the limit changes.
func TestJudgeTimingTwoRulesSameState(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 7, "Unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	shortRule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
	longRule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), time.Hour, rules.RoleOwner)
	shortKey := "dispatched/unit/started/assignee/item/1"
	longKey := "dispatched/unit/started/owner/item/1"

	f.advance(31 * time.Minute)
	got := timingTestRun(f, shortRule, longRule)
	if !reflect.DeepEqual(timingTestKeys(got), []string{shortKey}) {
		t.Fatalf("31m keys = %v, want only short rule", timingTestKeys(got))
	}
	if !reflect.DeepEqual(got.Found[0].Tell, []rules.Role{rules.RoleAssignee}) {
		t.Errorf("short Tell = %v", got.Found[0].Tell)
	}

	f.advance(30 * time.Minute)
	got = timingTestRun(f, shortRule, longRule)
	if !reflect.DeepEqual(timingTestKeys(got), []string{shortKey, longKey}) {
		t.Fatalf("61m keys = %v, want both rules", timingTestKeys(got))
	}
	if !reflect.DeepEqual(got.Found[1].Tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("long Tell = %v", got.Found[1].Tell)
	}

	dismissedAt := f.in.Now
	f.in.Dismissed[candidateKey{Kind: KindOverdue, Key: shortKey}] = dismissedAt
	got = timingTestRun(f, shortRule, longRule)
	if !reflect.DeepEqual(timingTestKeys(got), []string{longKey}) {
		t.Fatalf("after dismissing short: keys = %v, want only long", timingTestKeys(got))
	}
	if got.Found[0].Basis != "from:"+now.UTC().Format(time.RFC3339Nano) {
		t.Errorf("long Basis changed to %q", got.Found[0].Basis)
	}

	f.in.Now = dismissedAt.Add(31 * time.Minute)
	got = timingTestRun(f, shortRule, longRule)
	if !reflect.DeepEqual(timingTestKeys(got), []string{shortKey, longKey}) {
		t.Fatalf("after short restarts: keys = %v, want both", timingTestKeys(got))
	}

	f.in.Now = dismissedAt.Add(46 * time.Minute)
	changedLimit := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 45*time.Minute, rules.RoleAssignee)
	c := timingTestSingle(t, timingTestRun(f, changedLimit))
	if c.Key != shortKey {
		t.Errorf("Key with changed limit = %q, want %q", c.Key, shortKey)
	}
}

// TestJudgeTimingKeyAndBasisFormat checks exact Key composition and UTC basis.
func TestJudgeTimingKeyAndBasisFormat(t *testing.T) {
	t.Parallel()

	t.Run("key ordering and suffix", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(timingTestNow())
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
		rule := timingTestFixed(ledger.EventBoarded, "", timingTestNames(ledger.EventUnboarded, ledger.EventLanded), 30*time.Minute, rules.RoleOwner, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		wantKey := "boarded/-/landed,unboarded/assignee,owner/item/1"
		if c.Key != wantKey {
			t.Errorf("Key = %q, want %q", c.Key, wantKey)
		}
	})

	t.Run("basis is UTC RFC3339 with fractional seconds", func(t *testing.T) {
		t.Parallel()
		loc := time.FixedZone("CST", 8*60*60)
		start := time.Date(2026, 3, 4, 18, 0, 0, 123456000, loc)
		f := newJudgeFixture(start)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, At: start})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleOwner)
		f.advance(31 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		wantBasis := "from:2026-03-04T10:00:00.123456Z"
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
	})
}

// TestJudgeTimingTextAndDurations checks English text facts, event labels,
// duration truncation to minutes, and absence of session names or next steps.
func TestJudgeTimingTextAndDurations(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("event duration and limit formatting", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Validate new config item")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleOwner, rules.RoleAssignee)
		f.in.Now = now.Add(42*time.Minute + 45*time.Second)
		c := timingTestSingle(t, timingTestRun(f, rule))
		want := "Unit example/app#7 (Validate new config item): 42 minutes passed since Dispatched without reaching start; limit 30 minutes"
		if c.Text != want {
			t.Errorf("Text = %q\nwant %q", c.Text, want)
		}
		if strings.Contains(c.Text, "owner") || strings.Contains(c.Text, "assignee") {
			t.Errorf("Text contains roles: %q", c.Text)
		}
	})

	t.Run("multi hour duration", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 2*time.Hour, rules.RoleOwner)
		f.in.Now = now.Add(2*time.Hour + 15*time.Minute + 59*time.Second)
		c := timingTestSingle(t, timingTestRun(f, rule))
		want := "Unit example/app#7 (Unit): 2 hours 15 minutes passed since Dispatched without reaching start; limit 2 hours"
		if c.Text != want {
			t.Errorf("Text = %q\nwant %q", c.Text, want)
		}
	})

	t.Run("multiple expect labels", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		rule := timingTestFixed(ledger.EventReturned, ledger.KindUnit, timingTestNames(ledger.EventSubmitted, ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		want := "Unit example/app#7 (Unit): 31 minutes passed since Returned without reaching Submitted or start; limit 30 minutes"
		if c.Text != want {
			t.Errorf("Text = %q\nwant %q", c.Text, want)
		}
		if c.Key != "returned/unit/started,submitted/assignee/item/1" {
			t.Errorf("Key = %q", c.Key)
		}
	})
}

// TestJudgeTimingTestingFixedCases covers the two design-testing fixed cases
// whose judging part belongs to this unit.
func TestJudgeTimingTestingFixedCases(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("target CI failure with another workflow waiting for deployment approval", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		round := &external.CIRound{
			Commit:     "abcdef1234567890",
			StartedAt:  now,
			FinishedAt: now.Add(5 * time.Minute),
			Failed:     []string{"test", "build"},
		}
		f.in.Facts.CI = round
		f.in.Facts.CIFailure = round
		f.in.Facts.CIFailingSince = now.Add(5 * time.Minute)
		startedRule := timingTestFixed(rules.TargetCIStarted, "", timingTestNames(rules.TargetCIFinished), 30*time.Minute, rules.RoleOwner)
		failedRule := timingTestFixed(rules.TargetCIFailed, "", timingTestNames(rules.TargetCIRecovered), 2*time.Hour, rules.RoleOwner)

		f.advance(36 * time.Minute)
		got := timingTestRun(f, startedRule, failedRule)
		if len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("finished round at 31m after start: got %+v, want no overdue", got)
		}

		f.advance(2*time.Hour + 10*time.Minute)
		c := timingTestSingle(t, timingTestRun(f, startedRule, failedRule))
		if c.Key != "target-ci-failed/-/target-ci-recovered/owner/project" {
			t.Errorf("Key = %q", c.Key)
		}
		if c.Basis != "from:"+now.Add(5*time.Minute).UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q", c.Basis)
		}
	})

	t.Run("gaps later than now and next check subtracts them", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = time.Minute
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)

		f.advance(10 * time.Minute)
		firstCheck := f.in.Now
		f.in.Gaps = []ledger.Span{{From: now.Add(20 * time.Minute), To: now.Add(8*time.Hour + 20*time.Minute)}}
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("first check at %v with later gap: got %+v, want no overdue", firstCheck, got)
		}

		f.advance(8*time.Hour + 20*time.Minute) // wake at 8h20m, then 10m
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("next check wake+10m: got %+v, want none (elapsed 29m with 1m interval)", got)
		}
		f.advance(time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("next check wake+11m: elapsed 30m exact, got %+v", got)
		}
		f.advance(time.Minute)
		timingTestSingle(t, timingTestRun(f, rule))
	})
}

// TestJudgeTimingTargetUnavailableEmptyInputs checks nil and empty target
// interval inputs leave the existing mixed untimed timing result and text
// unchanged.
func TestJudgeTimingTargetUnavailableEmptyInputs(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	run := func(spans []unavailableSpan) candidate {
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		f.in.Interval = 5 * time.Minute
		f.in.Pendings[unit] = []ledger.Span{{From: now.Add(10 * time.Minute), To: now.Add(20 * time.Minute)}}
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepBoard: {{From: now.Add(15 * time.Minute), To: now.Add(25 * time.Minute)}},
		}
		f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: now.Add(20 * time.Minute), To: now.Add(30 * time.Minute)}}
		f.in.Gaps = []ledger.Span{{From: now.Add(30 * time.Minute), To: now.Add(40 * time.Minute)}}
		f.in.TargetUnavailable = spans
		rule := timingTestFixed(ledger.EventApproved, ledger.KindUnit, timingTestNames(ledger.EventLanded), 2*time.Hour, rules.RoleOwner)
		f.advance(3 * time.Hour)
		return timingTestSingle(t, timingTestRun(f, rule))
	}
	baseline := run(nil)
	if strings.Contains(baseline.Text, timingTargetUnavailableSuffix) {
		t.Fatalf("baseline Text = %q, want no target suffix", baseline.Text)
	}
	for _, spans := range [][]unavailableSpan{nil, {}} {
		if got := run(spans); !reflect.DeepEqual(got, baseline) {
			t.Errorf("spans %v: candidate = %+v, want baseline %+v", spans, got, baseline)
		}
	}
}
