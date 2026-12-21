package reconcile

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func unitDispatchRule(after ledger.Event, limit time.Duration, tell ...rules.Role) rules.Within {
	return timingTestFixed(after, ledger.KindUnit, timingTestNames(ledger.EventDispatched), limit, tell...)
}

func unitDispatchSetBlocked(f *judgeFixture, id ledger.ItemID, spans ...ledger.Span) {
	f.in.Blocked[id] = map[ledger.Step][]ledger.Span{ledger.StepStart: spans}
}

func unitDispatchFixture(t *testing.T, now time.Time, status ledger.Event) (*judgeFixture, ledger.ItemID, time.Time) {
	t.Helper()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 7, "Unit")
	if status == ledger.EventReopened {
		f.advance(5 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(5 * time.Minute)
		start := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		return f, unit, start
	}
	return f, unit, now
}

// TestJudgeUnitDispatchStartBlockedSpans checks that created and reopened units
// deduct their own historical start dependency spans from dispatch timing.
func TestJudgeUnitDispatchStartBlockedSpans(t *testing.T) {
	t.Parallel()
	now := timingTestNow()
	for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
		status := status
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()

			t.Run("open span pauses until unblock then times from unblock", func(t *testing.T) {
				t.Parallel()
				f, unit, start := unitDispatchFixture(t, now, status)
				unitDispatchSetBlocked(f, unit, ledger.Span{From: start})
				rule := unitDispatchRule(status, 30*time.Minute, rules.RoleAssignee)
				f.advance(30 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("at limit while blocked: got %+v, want none", got)
				}
				f.advance(90 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 {
					t.Fatalf("2h while blocked: got %+v, want none", got)
				}
				f.in.Blocked[unit][ledger.StepStart][0].To = f.in.Now
				f.advance(30 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("30m after unblock: got %+v, want none", got)
				}
				f.advance(time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				wantKey := fmt.Sprintf("%s/unit/dispatched/assignee/item/%d", status, unit)
				if c.Key != wantKey {
					t.Errorf("Key = %q, want %q", c.Key, wantKey)
				}
				if c.Item != unit {
					t.Errorf("Item = %d, want %d", c.Item, unit)
				}
				if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleAssignee}) {
					t.Errorf("Tell = %v, want [assignee]", c.Tell)
				}
				if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
					t.Errorf("Basis = %q, want start %v", c.Basis, start)
				}
				if !strings.Contains(c.Text, "31 minutes passed") {
					t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
				}
				if !strings.Contains(c.Text, "limit 30 minutes") {
					t.Errorf("Text = %q, want limit 30 minutes", c.Text)
				}
			})

			t.Run("closed span is deducted with exact boundary", func(t *testing.T) {
				t.Parallel()
				f, unit, start := unitDispatchFixture(t, now, status)
				unitDispatchSetBlocked(f, unit, ledger.Span{From: start, To: start.Add(20 * time.Minute)})
				rule := unitDispatchRule(status, 30*time.Minute, rules.RoleAssignee)
				f.advance(50 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("50m minus 20m block = 30m exact: got %+v", got)
				}
				f.advance(time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				wantKey := fmt.Sprintf("%s/unit/dispatched/assignee/item/%d", status, unit)
				if c.Key != wantKey {
					t.Errorf("Key = %q, want %q", c.Key, wantKey)
				}
				if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
					t.Errorf("Basis = %q, want start %v", c.Basis, start)
				}
				if !strings.Contains(c.Text, "31 minutes passed") {
					t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
				}
			})

			t.Run("multiple spans are deducted", func(t *testing.T) {
				t.Parallel()
				f, unit, start := unitDispatchFixture(t, now, status)
				unitDispatchSetBlocked(f, unit,
					ledger.Span{From: start, To: start.Add(10 * time.Minute)},
					ledger.Span{From: start.Add(20 * time.Minute), To: start.Add(30 * time.Minute)},
				)
				rule := unitDispatchRule(status, 30*time.Minute, rules.RoleAssignee)
				f.advance(50 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("50m minus 20m across two spans = 30m exact: got %+v", got)
				}
				f.advance(time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				wantKey := fmt.Sprintf("%s/unit/dispatched/assignee/item/%d", status, unit)
				if c.Key != wantKey {
					t.Errorf("Key = %q, want %q", c.Key, wantKey)
				}
				if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
					t.Errorf("Basis = %q, want start %v", c.Basis, start)
				}
				if !strings.Contains(c.Text, "31 minutes passed") {
					t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
				}
			})
		})
	}
}

// TestJudgeUnitDispatchEffectiveTime checks effective dispatch time when the
// unit start dependency is already met, met later, re-blocked, and met again.
func TestJudgeUnitDispatchEffectiveTime(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("satisfied at creation times from creation", func(t *testing.T) {
		t.Parallel()
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
			status := status
			t.Run(string(status), func(t *testing.T) {
				t.Parallel()
				f, unit, start := unitDispatchFixture(t, now, status)
				target := f.item(ledger.KindUnit, 0, 9, "Target")
				f.record(target, ledger.EventRecord{Event: ledger.EventLanded})
				f.in.Deps[unit] = []ledger.Dependency{{
					On:     target,
					Until:  ledger.EventLanded,
					Blocks: ledger.StepStart,
					Reason: "ready",
					Met:    true,
				}}
				rule := unitDispatchRule(status, 30*time.Minute, rules.RoleAssignee)
				f.advance(30 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("exactly 30m: got %+v, want none", got)
				}
				f.advance(time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				wantKey := fmt.Sprintf("%s/unit/dispatched/assignee/item/%d", status, unit)
				if c.Key != wantKey {
					t.Errorf("Key = %q, want %q", c.Key, wantKey)
				}
				if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
					t.Errorf("Basis = %q, want start %v", c.Basis, start)
				}
				if !strings.Contains(c.Text, "31 minutes passed") {
					t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
				}
			})
		}
	})

	t.Run("satisfied after creation counts from satisfaction", func(t *testing.T) {
		t.Parallel()
		f, unit, start := unitDispatchFixture(t, now, ledger.EventCreated)
		target := f.item(ledger.KindUnit, 0, 9, "Target")
		f.in.Deps[unit] = []ledger.Dependency{{
			On:     target,
			Until:  ledger.EventLanded,
			Blocks: ledger.StepStart,
			Reason: "wait for target",
			Met:    false,
		}}
		unitDispatchSetBlocked(f, unit, ledger.Span{From: start, To: start.Add(2 * time.Hour)})
		rule := unitDispatchRule(ledger.EventCreated, 30*time.Minute, rules.RoleAssignee)
		f.advance(2 * time.Hour)
		f.record(target, ledger.EventRecord{Event: ledger.EventLanded})
		f.in.Deps[unit][0].Met = true
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("at satisfaction: got %+v, want none", got)
		}
		f.advance(30 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("30m after satisfaction: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		wantKey := fmt.Sprintf("created/unit/dispatched/assignee/item/%d", unit)
		if c.Key != wantKey {
			t.Errorf("Key = %q, want %q", c.Key, wantKey)
		}
		if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want start %v", c.Basis, start)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
	})

	t.Run("re-blocked after satisfaction pauses again and resumes", func(t *testing.T) {
		t.Parallel()
		f, unit, start := unitDispatchFixture(t, now, ledger.EventCreated)
		target := f.item(ledger.KindUnit, 0, 9, "Target")
		f.in.Deps[unit] = []ledger.Dependency{{
			On:     target,
			Until:  ledger.EventApproved,
			Blocks: ledger.StepStart,
			Reason: "needs approval",
			Met:    false,
		}}
		unitDispatchSetBlocked(f, unit, ledger.Span{From: start})
		rule := unitDispatchRule(ledger.EventCreated, 30*time.Minute, rules.RoleAssignee)

		f.advance(time.Hour)
		firstMet := f.in.Now
		f.in.Blocked[unit][ledger.StepStart][0].To = firstMet
		f.record(target, ledger.EventRecord{Event: ledger.EventApproved})
		f.in.Deps[unit][0].Met = true
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("at first satisfaction: got %+v, want none", got)
		}
		f.advance(20 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("20m after satisfaction: got %+v, want none", got)
		}

		reblockedAt := f.in.Now
		f.record(target, ledger.EventRecord{Event: ledger.EventReturned})
		f.in.Deps[unit][0].Met = false
		f.in.Blocked[unit][ledger.StepStart] = append(f.in.Blocked[unit][ledger.StepStart], ledger.Span{From: reblockedAt})
		f.advance(2 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("2h while re-blocked: got %+v, want none", got)
		}

		metAgain := f.in.Now
		f.in.Blocked[unit][ledger.StepStart][1].To = metAgain
		f.record(target, ledger.EventRecord{Event: ledger.EventApproved})
		f.in.Deps[unit][0].Met = true
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("at second satisfaction: got %+v, want none", got)
		}
		f.advance(9 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("29m effective: got %+v, want none", got)
		}
		f.advance(time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("30m effective exact: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		wantKey := fmt.Sprintf("created/unit/dispatched/assignee/item/%d", unit)
		if c.Key != wantKey {
			t.Errorf("Key = %q, want %q", c.Key, wantKey)
		}
		if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want start %v", c.Basis, start)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
	})
}

// TestJudgeUnitDispatchScope checks which items and steps pause dispatch:
// units without unit start dependencies keep original timing, board blocks and
// work item start blocks do not pause dispatch, and custom rules never deduct
// non-unit items' own start spans.
func TestJudgeUnitDispatchScope(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("no unit start dependency keeps original timing", func(t *testing.T) {
		t.Parallel()
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
			status := status
			t.Run(string(status), func(t *testing.T) {
				t.Parallel()
				f, unit, start := unitDispatchFixture(t, now, status)
				rule := unitDispatchRule(status, 30*time.Minute, rules.RoleAssignee)
				f.advance(30 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("exactly 30m: got %+v, want none", got)
				}
				f.advance(time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				wantKey := fmt.Sprintf("%s/unit/dispatched/assignee/item/%d", status, unit)
				if c.Key != wantKey {
					t.Errorf("Key = %q, want %q", c.Key, wantKey)
				}
				if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
					t.Errorf("Basis = %q, want start %v", c.Basis, start)
				}
				if !strings.Contains(c.Text, "31 minutes passed") {
					t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
				}
			})
		}
	})

	t.Run("board blocks and board dependencies do not pause dispatch", func(t *testing.T) {
		t.Parallel()
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
			status := status
			t.Run(string(status), func(t *testing.T) {
				t.Parallel()
				f, unit, start := unitDispatchFixture(t, now, status)
				target := f.item(ledger.KindUnit, 0, 9, "Target")
				f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
				f.in.Deps[unit] = []ledger.Dependency{{
					On:     target,
					Until:  ledger.EventApproved,
					Blocks: ledger.StepBoard,
					Reason: "wait to board",
					Met:    false,
				}}
				f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
					ledger.StepBoard: {{From: start}},
				}
				rule := unitDispatchRule(status, 30*time.Minute, rules.RoleAssignee)
				f.advance(3 * time.Hour)
				c := timingTestSingle(t, timingTestRun(f, rule))
				wantKey := fmt.Sprintf("%s/unit/dispatched/assignee/item/%d", status, unit)
				if c.Key != wantKey {
					t.Errorf("Key = %q, want %q", c.Key, wantKey)
				}
				if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
					t.Errorf("Basis = %q, want start %v", c.Basis, start)
				}
				if !strings.Contains(c.Text, "3 hours passed") {
					t.Errorf("Text = %q, want elapsed 3 hours", c.Text)
				}
			})
		}
	})

	t.Run("work item start blocks do not pause unit dispatch", func(t *testing.T) {
		t.Parallel()
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened} {
			status := status
			t.Run(string(status), func(t *testing.T) {
				t.Parallel()
				f, unit, start := unitDispatchFixture(t, now, status)
				target := f.item(ledger.KindUnit, 0, 9, "Target")
				f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
				w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
				w2 := f.item(ledger.KindWorkItem, unit, 0, "WI2")
				for _, wi := range []ledger.ItemID{w1, w2} {
					unitDispatchSetBlocked(f, wi, ledger.Span{From: start})
					unitStartAddStartDep(f, wi, target, ledger.EventLanded)
				}
				rule := unitDispatchRule(status, 30*time.Minute, rules.RoleAssignee)
				f.advance(30 * time.Minute)
				if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
					t.Fatalf("exactly 30m: got %+v, want none", got)
				}
				f.advance(time.Minute)
				c := timingTestSingle(t, timingTestRun(f, rule))
				wantKey := fmt.Sprintf("%s/unit/dispatched/assignee/item/%d", status, unit)
				if c.Key != wantKey {
					t.Errorf("Key = %q, want %q", c.Key, wantKey)
				}
				if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
					t.Errorf("Basis = %q, want start %v", c.Basis, start)
				}
				if !strings.Contains(c.Text, "31 minutes passed") {
					t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
				}
			})
		}
	})

	t.Run("unit start span deducted once when work items are also blocked", func(t *testing.T) {
		t.Parallel()
		f, unit, start := unitDispatchFixture(t, now, ledger.EventCreated)
		target := f.item(ledger.KindUnit, 0, 9, "Target")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched})
		wi := f.item(ledger.KindWorkItem, unit, 0, "WI")
		unitDispatchSetBlocked(f, unit, ledger.Span{From: start, To: start.Add(10 * time.Minute)})
		unitDispatchSetBlocked(f, wi, ledger.Span{From: start, To: start.Add(2 * time.Hour)})
		unitStartAddStartDep(f, wi, target, ledger.EventLanded)
		rule := unitDispatchRule(ledger.EventCreated, 30*time.Minute, rules.RoleAssignee)
		f.advance(40 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("40m minus 10m unit block = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		wantKey := fmt.Sprintf("created/unit/dispatched/assignee/item/%d", unit)
		if c.Key != wantKey {
			t.Errorf("Key = %q, want %q", c.Key, wantKey)
		}
		if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want start %v", c.Basis, start)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
	})

	t.Run("custom created to dispatched rules exempt only units", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "WI")
		task := f.item(ledger.KindTask, 0, 8, "Task")
		span := ledger.Span{From: now, To: now.Add(20 * time.Minute)}
		unitDispatchSetBlocked(f, unit, span)
		unitDispatchSetBlocked(f, wi, span)
		unitDispatchSetBlocked(f, task, span)
		rule := timingTestFixed(ledger.EventCreated, "", timingTestNames(ledger.EventDispatched), 30*time.Minute, rules.RoleOwner)

		f.advance(50 * time.Minute)
		got := timingTestRun(f, rule)
		wantKeys := []string{
			fmt.Sprintf("created/-/dispatched/owner/item/%d", wi),
			fmt.Sprintf("created/-/dispatched/owner/item/%d", task),
		}
		if !reflect.DeepEqual(timingTestKeys(got), wantKeys) {
			t.Fatalf("at 50m keys = %v, want only non-unit items %v", timingTestKeys(got), wantKeys)
		}

		f.advance(time.Minute)
		got = timingTestRun(f, rule)
		wantKeys = []string{
			fmt.Sprintf("created/-/dispatched/owner/item/%d", unit),
			fmt.Sprintf("created/-/dispatched/owner/item/%d", wi),
			fmt.Sprintf("created/-/dispatched/owner/item/%d", task),
		}
		if !reflect.DeepEqual(timingTestKeys(got), wantKeys) {
			t.Errorf("at 51m keys = %v, want %v", timingTestKeys(got), wantKeys)
		}
	})
}

// TestJudgeUnitDispatchMergesAndClips covers overlap merging with pending,
// outage, and gap spans, rule start and dismissal clipping, future clipping,
// source freezing, and current lifecycle clipping after reopen.
func TestJudgeUnitDispatchMergesAndClips(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("overlaps with pending outage and gap deduct once", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		start := now
		f.in.Interval = 5 * time.Minute
		unitDispatchSetBlocked(f, unit, ledger.Span{From: start.Add(10 * time.Minute), To: start.Add(40 * time.Minute)})
		f.in.Pendings[unit] = []ledger.Span{{From: start.Add(20 * time.Minute), To: start.Add(50 * time.Minute)}}
		f.in.Outages = []external.Outage{{
			Source: external.SourceRemote,
			From:   start.Add(30 * time.Minute),
			To:     start.Add(60 * time.Minute),
		}}
		f.in.Gaps = []ledger.Span{{From: start.Add(55 * time.Minute), To: start.Add(70 * time.Minute)}}
		rule := timingTestFixed(ledger.EventCreated, ledger.KindUnit,
			timingTestNames(ledger.EventDispatched, ledger.EventLanded), 30*time.Minute, rules.RoleOwner)
		// Union is 10..75 minutes (65 minutes after extension), so 95m leaves 30m.
		f.advance(95 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("95m minus merged 65m = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		wantKey := fmt.Sprintf("created/unit/dispatched,landed/owner/item/%d", unit)
		if c.Key != wantKey {
			t.Errorf("Key = %q, want %q", c.Key, wantKey)
		}
		if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceRemote}) {
			t.Errorf("Sources = %v, want remote", c.Sources)
		}
		if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want start %v", c.Basis, start)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
		if !strings.Contains(c.Text, "limit 30 minutes") {
			t.Errorf("Text = %q, want limit 30 minutes", c.Text)
		}
	})

	t.Run("unreadable source freezes instead of deducting", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		start := now
		unitDispatchSetBlocked(f, unit, ledger.Span{From: start, To: start.Add(time.Hour)})
		rule := timingTestFixed(ledger.EventCreated, ledger.KindUnit,
			timingTestNames(ledger.EventDispatched, ledger.EventLanded), 30*time.Minute, rules.RoleOwner)
		f.advance(3 * time.Hour)
		delete(f.in.Facts.ReadAt, external.SourceRemote)
		got := timingTestRun(f, rule)
		if len(got.Found) != 0 {
			t.Fatalf("Found = %+v with unreadable remote, want none", got.Found)
		}
		wantFrozen := map[string]bool{
			fmt.Sprintf("created/unit/dispatched,landed/owner/item/%d", unit): true,
		}
		if !reflect.DeepEqual(timingTestFrozenSet(got), wantFrozen) {
			t.Errorf("Frozen = %+v, want %v", got.Frozen, wantFrozen)
		}
	})

	t.Run("spans before start and after now are clipped", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		start := now
		unitDispatchSetBlocked(f, unit, ledger.Span{From: start.Add(-10 * time.Minute), To: start.Add(20 * time.Minute)})
		rule := unitDispatchRule(ledger.EventCreated, 30*time.Minute, rules.RoleAssignee)
		f.advance(50 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("50m minus clipped 20m = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want start %v", c.Basis, start)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}

		g := newJudgeFixture(now)
		u := g.item(ledger.KindUnit, 0, 7, "Unit")
		unitDispatchSetBlocked(g, u, ledger.Span{From: start, To: start.Add(60 * time.Minute)})
		g.advance(45 * time.Minute)
		if got := timingTestRun(g, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("45m with span crossing now leaves no elapsed time: got %+v", got)
		}
		g.advance(45 * time.Minute)
		if got := timingTestRun(g, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("90m minus 60m = 30m exact: got %+v", got)
		}
		g.advance(time.Minute)
		c = timingTestSingle(t, timingTestRun(g, rule))
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
	})

	t.Run("dismissal clips earlier spans and still deducts later block", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		start := now
		unitDispatchSetBlocked(f, unit, ledger.Span{From: start.Add(10 * time.Minute), To: start.Add(60 * time.Minute)})
		rule := unitDispatchRule(ledger.EventCreated, 30*time.Minute, rules.RoleAssignee)
		key := fmt.Sprintf("created/unit/dispatched/assignee/item/%d", unit)
		f.advance(40 * time.Minute)
		dismissedAt := f.in.Now
		f.in.Dismissed[candidateKey{Kind: KindOverdue, Key: key}] = dismissedAt
		f.advance(30 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("30m after dismissal minus 20m remaining block = 10m: got %+v", got)
		}
		f.advance(20 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("50m after dismissal minus 20m block = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Key != key {
			t.Errorf("Key = %q, want %q", c.Key, key)
		}
		if c.Basis != "from:"+dismissedAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want dismissal %v", c.Basis, dismissedAt)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
	})

	t.Run("reopened lifecycle clips earlier and crossing spans", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		oldStart := now
		f.advance(30 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(10 * time.Minute)
		reopenAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {
				{From: oldStart, To: oldStart.Add(10 * time.Minute)},
				{From: reopenAt.Add(-10 * time.Minute), To: reopenAt.Add(20 * time.Minute)},
			},
		}
		rule := unitDispatchRule(ledger.EventReopened, 30*time.Minute, rules.RoleAssignee)
		f.advance(50 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("50m after reopen minus clipped 20m = 30m exact: got %+v", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		wantKey := fmt.Sprintf("reopened/unit/dispatched/assignee/item/%d", unit)
		if c.Key != wantKey {
			t.Errorf("Key = %q, want %q", c.Key, wantKey)
		}
		if c.Basis != "from:"+reopenAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want reopen %v", c.Basis, reopenAt)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
	})
}

// TestJudgeUnitDispatchPreservesExistingBehavior checks #467 work item timing
// and anomaly behavior, dependency-waiting, dependency-never-met, and invalid
// rules freezing while unit dispatch start spans are in play.
func TestJudgeUnitDispatchPreservesExistingBehavior(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("unit-start-dependency-gap and work item timeline unchanged", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		target := f.item(ledger.KindUnit, 0, 9, "Target")
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		wi := f.item(ledger.KindWorkItem, unit, 0, "WI")
		unitStartAddStartDep(f, wi, target, ledger.EventLanded)
		unitDispatchSetBlocked(f, wi, ledger.Span{From: now, To: now.Add(3 * time.Hour)})

		got := judgeUnitStartDependencyGap(f.in, newJudgeIndex(f.in))
		wantKey := fmt.Sprintf("item/%d", unit)
		if len(got) != 1 || got[0].Kind != KindUnitStartDependencyGap || got[0].Key != wantKey {
			t.Fatalf("unit-start candidates = %+v, want one %q", got, wantKey)
		}
		if !reflect.DeepEqual(got[0].Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("Tell = %v, want [owner]", got[0].Tell)
		}

		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit,
			timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(2 * time.Hour)
		unitStartTimingWantNone(t, timingTestRun(f, rule))

		unitStartAddStartDep(f, unit, target, ledger.EventLanded)
		if got := judgeUnitStartDependencyGap(f.in, newJudgeIndex(f.in)); len(got) != 0 {
			t.Fatalf("unit-start candidates with unit start dep = %+v, want none", got)
		}
	})

	t.Run("started to submitted work item timeline unchanged", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		wi := f.item(ledger.KindWorkItem, unit, 0, "WI")
		unitDispatchSetBlocked(f, wi, ledger.Span{From: now})
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		rule := timingTestFixed(ledger.EventStarted, ledger.KindUnit,
			timingTestNames(ledger.EventSubmitted), 30*time.Minute, rules.RoleAssignee)
		f.advance(3 * time.Hour)
		unitStartTimingWantNone(t, timingTestRun(f, rule))
	})

	t.Run("dependency-waiting timing unchanged", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.in.Blocking[unit] = &ledger.Blocking{Step: ledger.StepStart, Since: now}
		unitDispatchSetBlocked(f, unit, ledger.Span{From: now})
		rule := timingTestFixed(rules.DependencyWaiting, ledger.KindUnit,
			timingTestNames(rules.DependenciesMet), 24*time.Hour, rules.RoleOwner, rules.RoleAssignee)
		f.advance(24 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("exactly 24h: got %+v, want none", got)
		}
		f.advance(time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		wantKey := fmt.Sprintf("dependency-waiting/unit/dependencies-met/assignee,owner/item/%d", unit)
		if c.Key != wantKey {
			t.Errorf("Key = %q, want %q", c.Key, wantKey)
		}
		if c.Basis != "from:"+now.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want blocked since %v", c.Basis, now)
		}
		if !strings.Contains(c.Text, "24 hours 1 minute passed without all dependencies blocking start being satisfied") {
			t.Errorf("Text = %q, want dependency-waiting text", c.Text)
		}
	})

	t.Run("dependency-never-met and nil rules freeze unchanged", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		target := f.item(ledger.KindUnit, 0, 9, "Target")
		f.record(target, ledger.EventRecord{Event: ledger.EventLanded})
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.in.Deps[unit] = []ledger.Dependency{{
			On:       target,
			Until:    ledger.EventLanded,
			Blocks:   ledger.StepStart,
			Reason:   "target ended",
			NeverMet: true,
		}}
		unitDispatchSetBlocked(f, unit, ledger.Span{From: now})
		f.in.Rules = &rules.Rules{Within: []rules.Within{unitDispatchRule(ledger.EventCreated, 30*time.Minute, rules.RoleAssignee)}}
		f.advance(2 * time.Hour)
		got := judgeFlow(f.in)
		depKey := fmt.Sprintf("item/%d/%d/%s/%s", unit, target, ledger.EventLanded, ledger.StepStart)
		jfFindCandidate(t, got, KindDependencyNeverMet, depKey)
		for _, c := range got.Found {
			if c.Kind == KindOverdue {
				t.Errorf("Found overdue %+v while unit start dependency is blocked, want none", c)
			}
		}

		f.in.Rules = nil
		frozen := judgeTiming(f.in, newJudgeIndex(f.in))
		wantFrozen := []candidateKey{{Kind: KindOverdue}}
		if len(frozen.Found) != 0 || !reflect.DeepEqual(frozen.Frozen, wantFrozen) {
			t.Errorf("nil rules: Found %+v Frozen %+v, want only frozen overdue", frozen.Found, frozen.Frozen)
		}
	})
}
