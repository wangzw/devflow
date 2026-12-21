package reconcile

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func unitStartTimingSetBlocked(f *judgeFixture, id ledger.ItemID, spans ...ledger.Span) {
	f.in.Blocked[id] = map[ledger.Step][]ledger.Span{ledger.StepStart: spans}
}

func unitStartTimingDispatchRule() rules.Within {
	return timingTestFixed(ledger.EventDispatched, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
}

func unitStartTimingStartedRule() rules.Within {
	return timingTestFixed(ledger.EventStarted, ledger.KindUnit, timingTestNames(ledger.EventSubmitted), 30*time.Minute, rules.RoleAssignee)
}

func unitStartTimingWantNone(t *testing.T, j judgement) {
	t.Helper()
	if len(j.Found) != 0 || len(j.Frozen) != 0 {
		t.Fatalf("judgement = %+v, want no candidates or frozen kinds", j)
	}
}

func unitStartTimingWantOverdue(t *testing.T, j judgement, key string) candidate {
	t.Helper()
	c := timingTestSingle(t, j)
	if c.Kind != KindOverdue || c.Key != key {
		t.Fatalf("candidate = %+v, want overdue %q", c, key)
	}
	return c
}

// TestJudgeUnitStartTimingDispatchedBlocked covers effective start blocking
// for dispatched units: open and closed all-blocked spans, dependency recovery,
// the actual #351 unblocked shape, partial blocks, empty active sets, and chains.
func TestJudgeUnitStartTimingDispatchedBlocked(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("open all-blocked span suppresses overdue", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(3 * time.Hour)
		unitStartTimingWantNone(t, timingTestRun(f, unitStartTimingDispatchRule()))
	})

	t.Run("closed all-blocked span deducted and timer resumes at unblock", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		f.advance(time.Minute)
		dispatchAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		unblockAt := dispatchAt.Add(2 * time.Hour)
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now, To: unblockAt})
		rule := unitStartTimingDispatchRule()
		f.advance(2*time.Hour + 30*time.Minute)
		unitStartTimingWantNone(t, timingTestRun(f, rule))
		f.advance(time.Minute)
		c := unitStartTimingWantOverdue(t, timingTestRun(f, rule), fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unit))
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
	})

	t.Run("actual 351 unblocked work item times normally", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 351, "Complete unit")
		var wis []ledger.ItemID
		for i := 0; i < 6; i++ {
			wis = append(wis, f.item(ledger.KindWorkItem, unit, 0, fmt.Sprintf("WI%d", i+1)))
		}
		for _, wi := range wis[:5] {
			unitStartTimingSetBlocked(f, wi, ledger.Span{From: now})
		}
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, unitStartTimingDispatchRule()),
			fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unit))
	})

	t.Run("partial blocked or non-overlapping spans time normally", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		f.item(ledger.KindWorkItem, unit, 0, "WI2")
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, unitStartTimingDispatchRule()),
			fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unit))

		g := newJudgeFixture(now)
		unitG := g.item(ledger.KindUnit, 0, 7, "Unit")
		w1G := g.item(ledger.KindWorkItem, unitG, 0, "WI1")
		w2G := g.item(ledger.KindWorkItem, unitG, 0, "WI2")
		g.advance(time.Minute)
		dispatchAt := g.in.Now
		g.record(unitG, ledger.EventRecord{Event: ledger.EventDispatched})
		unitStartTimingSetBlocked(g, w1G, ledger.Span{From: dispatchAt, To: dispatchAt.Add(10 * time.Minute)})
		unitStartTimingSetBlocked(g, w2G, ledger.Span{From: dispatchAt.Add(20 * time.Minute), To: dispatchAt.Add(30 * time.Minute)})
		g.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(g, unitStartTimingDispatchRule()),
			fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unitG))
	})

	t.Run("no work items or all ended work items time normally", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, unitStartTimingDispatchRule()),
			fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unit))

		g := newJudgeFixture(now)
		unitG := g.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := g.item(ledger.KindWorkItem, unitG, 0, "WI1")
		w2 := g.item(ledger.KindWorkItem, unitG, 0, "WI2")
		unitStartTimingSetBlocked(g, w1, ledger.Span{From: now})
		unitStartTimingSetBlocked(g, w2, ledger.Span{From: now})
		g.advance(time.Minute)
		g.record(w1, ledger.EventRecord{Event: ledger.EventWithdrawn})
		g.record(w2, ledger.EventRecord{Event: ledger.EventCompleted})
		g.advance(time.Minute)
		g.record(unitG, ledger.EventRecord{Event: ledger.EventDispatched})
		g.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(g, unitStartTimingDispatchRule()),
			fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unitG))
	})

	t.Run("chained work item start dependencies block together", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		w2 := f.item(ledger.KindWorkItem, unit, 0, "WI2")
		w3 := f.item(ledger.KindWorkItem, unit, 0, "WI3")
		for _, wi := range []ledger.ItemID{w1, w2, w3} {
			unitStartTimingSetBlocked(f, wi, ledger.Span{From: now})
		}
		unitStartAddStartDep(f, w2, w1, ledger.EventCompleted)
		unitStartAddStartDep(f, w3, w2, ledger.EventCompleted)
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(3 * time.Hour)
		unitStartTimingWantNone(t, timingTestRun(f, unitStartTimingDispatchRule()))
	})
}

// TestJudgeUnitStartTimingHistoryPreserved covers retained historical blocked
// intervals across withdrawals and Replanned, and no retroactive expansion when
// an originally unblocked work item is withdrawn.
func TestJudgeUnitStartTimingHistoryPreserved(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("withdrawn blocked item and Replanned keep prior interval", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
		f.advance(time.Minute)
		dispatchAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(10 * time.Minute)
		f.record(w1, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(5 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned})
		rule := unitStartTimingDispatchRule()
		f.advance(16 * time.Minute)
		unitStartTimingWantNone(t, timingTestRun(f, rule))
		f.advance(10 * time.Minute)
		c := unitStartTimingWantOverdue(t, timingTestRun(f, rule), fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unit))
		if c.Basis != "from:"+dispatchAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want dispatch %v", c.Basis, dispatchAt)
		}
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
	})

	t.Run("withdrawing unblocked item does not pause earlier time retroactively", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		blocked := f.item(ledger.KindWorkItem, unit, 0, "Blocked")
		free := f.item(ledger.KindWorkItem, unit, 0, "Free")
		unitStartTimingSetBlocked(f, blocked, ledger.Span{From: now})
		_ = free
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		rule := unitStartTimingDispatchRule()
		f.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, rule), fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unit))
		f.record(free, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.advance(10 * time.Minute)
		c := unitStartTimingWantOverdue(t, timingTestRun(f, rule), fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unit))
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes (no reset from withdrawal)", c.Text)
		}
	})

	t.Run("withdrawing unblocked item pauses only after withdrawal", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		blocked := f.item(ledger.KindWorkItem, unit, 0, "Blocked")
		free := f.item(ledger.KindWorkItem, unit, 0, "Free")
		unitStartTimingSetBlocked(f, blocked, ledger.Span{From: now})
		_ = free
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(10 * time.Minute)
		f.record(free, ledger.EventRecord{Event: ledger.EventWithdrawn})
		rule := unitStartTimingDispatchRule()
		f.advance(30 * time.Minute)
		unitStartTimingWantNone(t, timingTestRun(f, rule))
	})
}

// TestJudgeUnitStartTimingStarted covers started -> submitted timing: zero
// started work items, prior progress and completion, active in-progress or
// startable items, empty active sets, and starting then ending work items.
func TestJudgeUnitStartTimingStarted(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("started with zero started work items pauses", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(5 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(3 * time.Hour)
		unitStartTimingWantNone(t, timingTestRun(f, unitStartTimingStartedRule()))
	})

	for _, endEvent := range []ledger.Event{ledger.EventCompleted, ledger.EventWithdrawn} {
		t.Run(fmt.Sprintf("started after work item %s pauses only from that time", endEvent), func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			unit := f.item(ledger.KindUnit, 0, 7, "Unit")
			w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
			w2 := f.item(ledger.KindWorkItem, unit, 0, "WI2")
			unitStartTimingSetBlocked(f, w2, ledger.Span{From: now})
			f.advance(time.Minute)
			f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
			f.advance(time.Minute)
			f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
			f.advance(5 * time.Minute)
			f.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
			f.advance(5 * time.Minute)
			f.record(w1, ledger.EventRecord{Event: endEvent})
			rule := unitStartTimingStartedRule()
			f.advance(30 * time.Minute)
			unitStartTimingWantNone(t, timingTestRun(f, rule))
		})
	}

	for _, endEvent := range []ledger.Event{ledger.EventCompleted, ledger.EventWithdrawn} {
		t.Run(fmt.Sprintf("started prior unblocked time is not retroactively paused by %s", endEvent), func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			unit := f.item(ledger.KindUnit, 0, 7, "Unit")
			w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
			w2 := f.item(ledger.KindWorkItem, unit, 0, "WI2")
			unitStartTimingSetBlocked(f, w2, ledger.Span{From: now})
			f.advance(time.Minute)
			f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
			f.advance(time.Minute)
			f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
			f.advance(time.Minute)
			f.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
			f.advance(31 * time.Minute)
			f.record(w1, ledger.EventRecord{Event: endEvent})
			c := unitStartTimingWantOverdue(t, timingTestRun(f, unitStartTimingStartedRule()),
				fmt.Sprintf("started/unit/submitted/assignee/item/%d", unit))
			if !strings.Contains(c.Text, "32 minutes passed") {
				t.Errorf("Text = %q, want elapsed 32 minutes before remaining item blocked", c.Text)
			}
		})
	}

	t.Run("in-progress startable or no active items time normally", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
		f.advance(time.Minute)
		f.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, unitStartTimingStartedRule()),
			fmt.Sprintf("started/unit/submitted/assignee/item/%d", unit))

		g := newJudgeFixture(now)
		unitG := g.item(ledger.KindUnit, 0, 7, "Unit")
		w1G := g.item(ledger.KindWorkItem, unitG, 0, "WI1")
		g.item(ledger.KindWorkItem, unitG, 0, "WI2")
		unitStartTimingSetBlocked(g, w1G, ledger.Span{From: now})
		g.advance(time.Minute)
		g.record(unitG, ledger.EventRecord{Event: ledger.EventStarted})
		g.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(g, unitStartTimingStartedRule()),
			fmt.Sprintf("started/unit/submitted/assignee/item/%d", unitG))

		h := newJudgeFixture(now)
		unitH := h.item(ledger.KindUnit, 0, 7, "Unit")
		w1H := h.item(ledger.KindWorkItem, unitH, 0, "WI1")
		unitStartTimingSetBlocked(h, w1H, ledger.Span{From: now})
		h.advance(time.Minute)
		h.record(w1H, ledger.EventRecord{Event: ledger.EventWithdrawn})
		h.record(unitH, ledger.EventRecord{Event: ledger.EventStarted})
		h.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(h, unitStartTimingStartedRule()),
			fmt.Sprintf("started/unit/submitted/assignee/item/%d", unitH))
	})

	t.Run("work item starts and resumes timing", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(5 * time.Minute)
		f.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, unitStartTimingDispatchRule()),
			fmt.Sprintf("dispatched/unit/started/assignee/item/%d", unit))
	})

	for _, endEvent := range []ledger.Event{ledger.EventCompleted, ledger.EventWithdrawn} {
		t.Run(fmt.Sprintf("work item starts then %s pauses remaining blocked items", endEvent), func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			unit := f.item(ledger.KindUnit, 0, 7, "Unit")
			w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
			w2 := f.item(ledger.KindWorkItem, unit, 0, "WI2")
			unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
			unitStartTimingSetBlocked(f, w2, ledger.Span{From: now})
			f.advance(time.Minute)
			f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
			f.advance(5 * time.Minute)
			f.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
			f.advance(5 * time.Minute)
			f.record(w1, ledger.EventRecord{Event: endEvent})
			rule := unitStartTimingDispatchRule()
			f.advance(30 * time.Minute)
			unitStartTimingWantNone(t, timingTestRun(f, rule))
		})
	}
}

// TestJudgeUnitStartTimingReturnedAndOverlap covers returned -> started
// history and merging with unit dependency, pending, and outage spans.
func TestJudgeUnitStartTimingReturnedAndOverlap(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("returned to started uses historical timeline", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		returnedAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned})
		unblockAt := returnedAt.Add(2 * time.Hour)
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now, To: unblockAt})
		rule := timingTestFixed(ledger.EventReturned, ledger.KindUnit, timingTestNames(ledger.EventStarted), 30*time.Minute, rules.RoleAssignee)
		f.advance(2 * time.Hour)
		unitStartTimingWantNone(t, timingTestRun(f, rule))
		f.advance(30 * time.Minute)
		unitStartTimingWantNone(t, timingTestRun(f, rule))
		f.advance(time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, rule),
			fmt.Sprintf("returned/unit/started/assignee/item/%d", unit))
	})

	t.Run("overlap with unit dependency pending and outage deducts once", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		f.advance(time.Minute)
		dispatchAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Interval = 5 * time.Minute
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now, To: dispatchAt.Add(20 * time.Minute)})
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {{From: dispatchAt, To: dispatchAt.Add(20 * time.Minute)}},
		}
		f.in.Pendings[unit] = []ledger.Span{{From: dispatchAt.Add(10 * time.Minute), To: dispatchAt.Add(30 * time.Minute)}}
		f.in.Outages = []external.Outage{{
			Source: external.SourceRemote,
			From:   dispatchAt.Add(25 * time.Minute),
			To:     dispatchAt.Add(40 * time.Minute),
		}}
		rule := timingTestFixed(ledger.EventDispatched, ledger.KindUnit,
			timingTestNames(ledger.EventStarted, ledger.EventLanded), 30*time.Minute, rules.RoleOwner)
		f.advance(75 * time.Minute)
		unitStartTimingWantNone(t, timingTestRun(f, rule))
		f.advance(time.Minute)
		c := unitStartTimingWantOverdue(t, timingTestRun(f, rule),
			fmt.Sprintf("dispatched/unit/landed,started/owner/item/%d", unit))
		if !strings.Contains(c.Text, "31 minutes passed") {
			t.Errorf("Text = %q, want elapsed 31 minutes", c.Text)
		}
		if len(c.Sources) != 1 || c.Sources[0] != external.SourceRemote {
			t.Errorf("Sources = %v, want [remote]", c.Sources)
		}
	})
}

// TestJudgeUnitStartTimingUnaffected covers timing transitions that work-item
// start blocks must not pause and nil rules freezing overdue.
func TestJudgeUnitStartTimingUnaffected(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	t.Run("created and reopened dispatch ignore work item blocks", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
		rule := timingTestFixed(ledger.EventCreated, ledger.KindUnit, timingTestNames(ledger.EventDispatched), 30*time.Minute, rules.RoleAssignee)
		f.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, rule), fmt.Sprintf("created/unit/dispatched/assignee/item/%d", unit))

		g := newJudgeFixture(now)
		unitG := g.item(ledger.KindUnit, 0, 7, "Unit")
		g.advance(time.Minute)
		g.record(unitG, ledger.EventRecord{Event: ledger.EventWithdrawn})
		g.advance(time.Minute)
		reopenAt := g.in.Now
		g.record(unitG, ledger.EventRecord{Event: ledger.EventReopened})
		w1G := g.item(ledger.KindWorkItem, unitG, 0, "WI1")
		unitStartTimingSetBlocked(g, w1G, ledger.Span{From: reopenAt})
		reopenRule := timingTestFixed(ledger.EventReopened, ledger.KindUnit, timingTestNames(ledger.EventDispatched), 30*time.Minute, rules.RoleAssignee)
		g.advance(31 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(g, reopenRule), fmt.Sprintf("reopened/unit/dispatched/assignee/item/%d", unitG))
	})

	t.Run("approved and unboarded boarding ignore work item blocks", func(t *testing.T) {
		t.Parallel()
		for _, status := range []ledger.Event{ledger.EventApproved, ledger.EventUnboarded} {
			t.Run(string(status), func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(now)
				unit := f.item(ledger.KindUnit, 0, 7, "Unit")
				w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
				unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
				f.record(unit, ledger.EventRecord{Event: status})
				rule := timingTestFixed(status, ledger.KindUnit, timingTestNames(ledger.EventBoarded), 30*time.Minute, rules.RoleAssignee)
				f.advance(31 * time.Minute)
				unitStartTimingWantOverdue(t, timingTestRun(f, rule),
					fmt.Sprintf("%s/unit/boarded/assignee/item/%d", status, unit))
			})
		}
	})

	t.Run("nil rules freezes overdue with blocked work items", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		w1 := f.item(ledger.KindWorkItem, unit, 0, "WI1")
		unitStartTimingSetBlocked(f, w1, ledger.Span{From: now})
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(3 * time.Hour)
		f.in.Rules = nil
		j := judgeTiming(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 || len(j.Frozen) != 1 || j.Frozen[0] != (candidateKey{Kind: KindOverdue}) {
			t.Fatalf("judgement = %+v, want only frozen overdue", j)
		}
	})
}

// TestJudgeUnitStartTimingSynthetic351 compares the actual #351 unblocked WI6
// shape with the synthetic variant where WI6 records a start dependency on WI5.
func TestJudgeUnitStartTimingSynthetic351(t *testing.T) {
	t.Parallel()
	now := timingTestNow()

	build := func(t *testing.T, synthetic bool) (*judgeFixture, ledger.ItemID, time.Time) {
		t.Helper()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		target := f.item(ledger.KindUnit, 0, 349, "Prerequisite")
		unit := f.item(ledger.KindUnit, 0, 351, "Complete unit")
		var wis []ledger.ItemID
		for i := 0; i < 6; i++ {
			wis = append(wis, f.item(ledger.KindWorkItem, unit, 0, fmt.Sprintf("WI%d", i+1)))
		}
		for i := 2; i < 5; i++ {
			unitStartTimingSetBlocked(f, wis[i], ledger.Span{From: now})
			unitStartAddStartDep(f, wis[i], target, ledger.EventLanded)
		}
		if synthetic {
			unitStartTimingSetBlocked(f, wis[5], ledger.Span{From: now})
			unitStartAddStartDep(f, wis[5], wis[4], ledger.EventCompleted)
		}
		f.advance(time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.advance(time.Minute)
		startedAt := f.in.Now
		f.record(unit, ledger.EventRecord{Event: ledger.EventStarted})
		f.record(wis[0], ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(10 * time.Minute)
		f.record(wis[0], ledger.EventRecord{Event: ledger.EventCompleted})
		f.record(wis[1], ledger.EventRecord{Event: ledger.EventStarted})
		f.advance(10 * time.Minute)
		f.record(wis[1], ledger.EventRecord{Event: ledger.EventCompleted})
		return f, unit, startedAt
	}

	t.Run("unblocked WI6 times normally and reports no anomaly", func(t *testing.T) {
		t.Parallel()
		f, unit, _ := build(t, false)
		if got := judgeUnitStartDependencyGap(f.in, newJudgeIndex(f.in)); len(got) != 0 {
			t.Fatalf("unit-start-gap candidates = %+v, want none", got)
		}
		f.advance(11 * time.Minute)
		unitStartTimingWantOverdue(t, timingTestRun(f, unitStartTimingStartedRule()),
			fmt.Sprintf("started/unit/submitted/assignee/item/%d", unit))
	})

	t.Run("synthetic WI6 start dependency pauses only after prior items end", func(t *testing.T) {
		t.Parallel()
		f, unit, _ := build(t, true)
		if got := judgeUnitStartDependencyGap(f.in, newJudgeIndex(f.in)); len(got) != 0 {
			t.Fatalf("unit-start-gap candidates = %+v, want none after work item start", got)
		}
		f.advance(3 * time.Hour)
		unitStartTimingWantNone(t, timingTestRun(f, unitStartTimingStartedRule()))
		c := unitStartTimingWantOverdue(t,
			timingTestRun(f, timingTestFixed(ledger.EventStarted, ledger.KindUnit, timingTestNames(ledger.EventSubmitted), 19*time.Minute, rules.RoleAssignee)),
			fmt.Sprintf("started/unit/submitted/assignee/item/%d", unit))
		if !strings.Contains(c.Text, "20 minutes passed") {
			t.Errorf("Text = %q, want elapsed 20 minutes from before remaining items blocked", c.Text)
		}
	})
}
