package reconcile

import (
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func jwFind(t *testing.T, j judgement, kind Kind, key string) candidate {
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

func jwHas(t *testing.T, j judgement, kind Kind, key string) bool {
	t.Helper()
	for _, c := range j.Found {
		if c.Kind == kind && c.Key == key {
			return true
		}
	}
	return false
}

func jwOverdueRules(kind string, limit time.Duration) *rules.Rules {
	return &rules.Rules{Waits: []rules.Wait{{Kind: kind, Limit: limit}}}
}

// TestJudgeWaitsConflictEnded checks conflict waits whose waited item ended,
// including a work item whose unit ended, and text, basis and recipients.
func TestJudgeWaitsConflictEnded(t *testing.T) {
	t.Parallel()

	now := judgeSharedNow()

	t.Run("waited unit ended", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		f.in.Rules = &rules.Rules{}
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		target := f.item(ledger.KindUnit, 0, 41, "Landing work")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched, At: now.Add(-3 * time.Hour)})
		f.record(target, ledger.EventRecord{Event: ledger.EventLanded, At: now.Add(-time.Hour)})
		f.in.Waits = []ledger.Wait{{
			ID: 9, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitConflict,
			WaitedItem: target, Reason: "conflict", StartedAt: now.Add(-30 * time.Minute), StartedBy: 3,
		}}

		j := judgeFlow(f.in)
		c := jwFind(t, j, KindWaitConflictEnded, "wait/9")
		if c.Project != f.in.Project.ID || c.Item != waitItem {
			t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, waitItem)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		if c.Basis != "" || c.Grace || c.Tips != nil || c.Sources != nil {
			t.Errorf("candidate fields = %+v, want empty basis, no grace, tips or sources", c)
		}
		want := "Wait 9 (Unit example/app#44, Export to CSV): waiting because of a conflict with Unit example/app#41 (Landing work), which has Landed"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("waited work item unit ended", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		f.in.Rules = &rules.Rules{}
		waitItem := f.item(ledger.KindUnit, 0, 45, "Import from CSV")
		unit := f.item(ledger.KindUnit, 0, 41, "Landing work")
		f.record(unit, ledger.EventRecord{Event: ledger.EventLanded, At: now.Add(-time.Hour)})
		work := f.item(ledger.KindWorkItem, unit, 60, "Work item")
		f.in.Waits = []ledger.Wait{{
			ID: 10, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitConflict,
			WaitedItem: work, StartedAt: now.Add(-30 * time.Minute), StartedBy: 3,
		}}

		j := judgeFlow(f.in)
		c := jwFind(t, j, KindWaitConflictEnded, "wait/10")
		want := "Wait 10 (Unit example/app#45, Import from CSV): waiting because of a conflict with Work item example/app#60 (Work item), whose Unit example/app#41 (Landing work) has Landed"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("waited item still open", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		f.in.Rules = &rules.Rules{}
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		target := f.item(ledger.KindUnit, 0, 41, "Landing work")
		f.record(target, ledger.EventRecord{Event: ledger.EventDispatched, At: now.Add(-time.Hour)})
		f.in.Waits = []ledger.Wait{{
			ID: 11, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitConflict,
			WaitedItem: target, StartedAt: now.Add(-30 * time.Minute), StartedBy: 3,
		}}

		if j := judgeFlow(f.in); jwHas(t, j, KindWaitConflictEnded, "wait/11") {
			t.Errorf("Found = %+v, want no wait-conflict-ended for an open waited item", j.Found)
		}
	})
}

// TestJudgeWaitsLoadIdle checks load waits when no work is in progress, grace,
// labels and independence from the rules file.
func TestJudgeWaitsLoadIdle(t *testing.T) {
	t.Parallel()

	now := judgeSharedNow()

	t.Run("idle with grace and no rules", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		f.in.Rules = nil
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		f.in.Waits = []ledger.Wait{{
			ID: 12, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
			StartedAt: now.Add(-time.Hour), StartedBy: 3,
		}}
		f.in.InProgress = false

		j := judgeFlow(f.in)
		c := jwFind(t, j, KindWaitLoadIdle, "wait/12")
		if c.Project != f.in.Project.ID || c.Item != waitItem {
			t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, waitItem)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		if !c.Grace || c.Basis != "" || c.Sources != nil {
			t.Errorf("candidate fields = %+v, want grace, empty basis and no sources", c)
		}
		want := "Wait 12 (Unit example/app#44, Export to CSV): waiting for local load while no unit or work item is in progress"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
		if !slices.Contains(j.Frozen, candidateKey{Kind: KindWaitOverdue}) {
			t.Errorf("Frozen = %+v, want wait-overdue", j.Frozen)
		}
	})

	t.Run("work in progress", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		f.in.Waits = []ledger.Wait{{
			ID: 13, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
			StartedAt: now.Add(-time.Hour), StartedBy: 3,
		}}
		f.in.InProgress = true

		j := judgeFlow(f.in)
		if jwHas(t, j, KindWaitLoadIdle, "wait/13") {
			t.Errorf("Found = %+v, want no wait-load-idle while work is in progress", j.Found)
		}
	})

	t.Run("work in progress with idle machine", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		f.in.Rules = &rules.Rules{Waits: []rules.Wait{{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 0.5, IdleMemory: 0.25}}}
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		f.in.Waits = []ledger.Wait{{
			ID: 12, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
			StartedAt: now.Add(-time.Hour), StartedBy: 3,
		}}
		f.in.InProgress = true
		f.in.HostLoad = hostLoadReading{State: hostLoadRead, Sample: hostload.Sample{Load1: 3.20, CPUs: 128, MemAvailableRatio: 0.91}}

		j := judgeFlow(f.in)
		c := jwFind(t, j, KindWaitLoadIdle, "wait/12")
		if c.Project != f.in.Project.ID || c.Item != waitItem || !c.Grace || c.Basis != "" || c.Sources != nil {
			t.Errorf("candidate = %+v, want project/item, grace, empty basis and no sources", c)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		want := "Wait 12 (Unit example/app#44, Export to CSV): waiting for local load while the machine is idle: 1-minute load 3.20 on 128 CPUs, 91% of memory available"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
		if slices.Contains(j.Frozen, c.candidateKey) {
			t.Errorf("Frozen = %+v, want no freeze for the sampled wait", j.Frozen)
		}

		f.in.InProgress = false
		original := jwFind(t, judgeFlow(f.in), KindWaitLoadIdle, "wait/12")
		if original.candidateKey != c.candidateKey {
			t.Errorf("candidate keys differ: %+v and %+v, want one key for both conditions", original.candidateKey, c.candidateKey)
		}
	})

	t.Run("work in progress with one threshold not met", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			sample hostload.Sample
		}{
			{"load at threshold", hostload.Sample{Load1: 64, CPUs: 128, MemAvailableRatio: 0.91}},
			{"memory below threshold", hostload.Sample{Load1: 3.20, CPUs: 128, MemAvailableRatio: 0.24}},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newJudgeFixture(now)
				f.in.Rules = &rules.Rules{Waits: []rules.Wait{{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 0.5, IdleMemory: 0.25}}}
				waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
				f.in.Waits = []ledger.Wait{{
					ID: 14, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
					StartedAt: now.Add(-time.Hour), StartedBy: 3,
				}}
				f.in.InProgress = true
				f.in.HostLoad = hostLoadReading{State: hostLoadRead, Sample: tc.sample}

				if j := judgeFlow(f.in); jwHas(t, j, KindWaitLoadIdle, "wait/14") {
					t.Errorf("Found = %+v, want no wait-load-idle with sample %+v", j.Found, tc.sample)
				}
			})
		}
	})

	t.Run("rules without thresholds use the original condition", func(t *testing.T) {
		t.Parallel()
		t.Run("work in progress and load rule without thresholds", func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			f.in.Rules = &rules.Rules{Waits: []rules.Wait{{Kind: ledger.WaitLoad, Limit: 6 * time.Hour}}}
			waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
			f.in.Waits = []ledger.Wait{{
				ID: 15, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
				StartedAt: now.Add(-time.Hour), StartedBy: 3,
			}}
			f.in.InProgress = true
			f.in.HostLoad = hostLoadReading{State: hostLoadRead, Sample: hostload.Sample{Load1: 3.20, CPUs: 128, MemAvailableRatio: 0.91}}

			if j := judgeFlow(f.in); jwHas(t, j, KindWaitLoadIdle, "wait/15") {
				t.Errorf("Found = %+v, want no wait-load-idle without thresholds while work is in progress", j.Found)
			}
		})

		t.Run("idle machine with thresholds keeps original text", func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			f.nextItem = 14
			f.in.Rules = &rules.Rules{Waits: []rules.Wait{{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 0.5, IdleMemory: 0.25}}}
			waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
			f.in.Waits = []ledger.Wait{{
				ID: 12, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
				StartedAt: now.Add(-time.Hour), StartedBy: 3,
			}}
			f.in.InProgress = false
			f.in.HostLoad = hostLoadReading{State: hostLoadRead, Sample: hostload.Sample{Load1: 3.20, CPUs: 128, MemAvailableRatio: 0.91}}

			c := jwFind(t, judgeFlow(f.in), KindWaitLoadIdle, "wait/12")
			want := "Wait 12 (Unit example/app#44, Export to CSV): waiting for local load while no unit or work item is in progress"
			if c.Text != want {
				t.Errorf("Text = %q, want %q", c.Text, want)
			}
		})

		t.Run("work in progress without a sample", func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			f.in.Rules = &rules.Rules{Waits: []rules.Wait{{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 0.5, IdleMemory: 0.25}}}
			waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
			f.in.Waits = []ledger.Wait{{
				ID: 16, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
				StartedAt: now.Add(-time.Hour), StartedBy: 3,
			}}
			f.in.InProgress = true

			j := judgeFlow(f.in)
			if jwHas(t, j, KindWaitLoadIdle, "wait/16") {
				t.Errorf("Found = %+v, want no wait-load-idle without a sample", j.Found)
			}
			if slices.Contains(j.Frozen, candidateKey{Kind: KindWaitLoadIdle, Key: "wait/16"}) {
				t.Errorf("Frozen = %+v, want no freeze without a sample", j.Frozen)
			}
		})
	})

	t.Run("read error freezes the wait key", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{Waits: []rules.Wait{{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 0.5, IdleMemory: 0.25}}}
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		f.in.Waits = []ledger.Wait{{
			ID: 17, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
			StartedAt: now.Add(-time.Hour), StartedBy: 3,
		}}
		f.in.InProgress = true
		f.in.HostLoad = hostLoadReading{State: hostLoadFailed}

		j := judgeFlow(f.in)
		if jwHas(t, j, KindWaitLoadIdle, "wait/17") {
			t.Errorf("Found = %+v, want no wait-load-idle after a read error", j.Found)
		}
		key := candidateKey{Kind: KindWaitLoadIdle, Key: "wait/17"}
		if !slices.Contains(j.Frozen, key) {
			t.Errorf("Frozen = %+v, want %+v", j.Frozen, key)
		}
	})
}

// TestJudgeWaitsOverdue checks wait overdue timing from started_at, gaps,
// dismissal restarts, missing limits, item-less answer waits and text.
func TestJudgeWaitsOverdue(t *testing.T) {
	t.Parallel()

	now := judgeSharedNow()

	t.Run("answer on item ignores start occurred at", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		started := now.Add(-2*time.Hour - 5*time.Minute)
		f.in.Rules = jwOverdueRules(ledger.WaitAnswer, 2*time.Hour)
		f.in.Waits = []ledger.Wait{{
			ID: 8, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitAnswer,
			WaitedSession: 4, StartedAt: started, StartedBy: 3, StartOccurredAt: now.Add(-10 * time.Minute),
		}}

		j := judgeFlow(f.in)
		c := jwFind(t, j, KindWaitOverdue, "wait/8")
		if c.Project != f.in.Project.ID || c.Item != waitItem || c.Grace || c.Sources != nil {
			t.Errorf("candidate = %+v, want item %d without grace or sources", c, waitItem)
		}
		if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
			t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
		}
		if want := "from:" + started.UTC().Format(time.RFC3339Nano); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		want := "Wait 8 (Unit example/app#44, Export to CSV): waiting for an answer for 2 hours 5 minutes; limit 2 hours"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("start occurred at is ignored", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		f.in.Rules = jwOverdueRules(ledger.WaitAnswer, 2*time.Hour)
		f.in.Waits = []ledger.Wait{{
			ID: 14, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitAnswer,
			WaitedSession: 4, StartedAt: now.Add(-time.Hour), StartedBy: 3, StartOccurredAt: now.Add(-10 * time.Hour),
		}}

		if j := judgeFlow(f.in); jwHas(t, j, KindWaitOverdue, "wait/14") {
			t.Errorf("Found = %+v, want no wait-overdue when only start_occurred_at is old", j.Found)
		}
	})

	t.Run("exact limit is not overdue", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		f.in.Rules = jwOverdueRules(ledger.WaitAnswer, 2*time.Hour)
		f.in.Waits = []ledger.Wait{{
			ID: 15, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitAnswer,
			WaitedSession: 4, StartedAt: now.Add(-2 * time.Hour), StartedBy: 3,
		}}

		if j := judgeFlow(f.in); jwHas(t, j, KindWaitOverdue, "wait/15") {
			t.Errorf("Found = %+v, want no wait-overdue at exactly the limit", j.Found)
		}
	})

	t.Run("missing limit for kind", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		f.in.Rules = jwOverdueRules(ledger.WaitAnswer, 2*time.Hour)
		f.in.InProgress = true
		f.in.Waits = []ledger.Wait{{
			ID: 16, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad,
			StartedAt: now.Add(-10 * time.Hour), StartedBy: 3,
		}}

		if j := judgeFlow(f.in); jwHas(t, j, KindWaitOverdue, "wait/16") {
			t.Errorf("Found = %+v, want no wait-overdue without a limit for load", j.Found)
		}
	})

	t.Run("item-less answer", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = jwOverdueRules(ledger.WaitAnswer, 2*time.Hour)
		f.in.Waits = []ledger.Wait{{
			ID: 17, Project: f.in.Project.ID, Kind: ledger.WaitAnswer,
			WaitedSession: 4, StartedAt: now.Add(-2*time.Hour - time.Minute), StartedBy: 3,
		}}

		j := judgeFlow(f.in)
		c := jwFind(t, j, KindWaitOverdue, "wait/17")
		if c.Item != 0 || c.Tell != nil {
			t.Errorf("candidate item/tell = %d/%+v, want project-only with no roles", c.Item, c.Tell)
		}
		want := "Wait 17: waiting for an answer for 2 hours 1 minute; limit 2 hours"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("dismissal restarts the limit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		started := now.Add(-3 * time.Hour)
		dismissed := now.Add(-time.Hour)
		f.in.Rules = jwOverdueRules(ledger.WaitAnswer, 2*time.Hour)
		f.in.Waits = []ledger.Wait{{
			ID: 18, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitAnswer,
			WaitedSession: 4, StartedAt: started, StartedBy: 3,
		}}
		f.in.Dismissed = map[candidateKey]time.Time{
			{Kind: KindWaitOverdue, Key: "wait/18"}: dismissed,
		}

		if j := judgeFlow(f.in); jwHas(t, j, KindWaitOverdue, "wait/18") {
			t.Errorf("Found = %+v, want no wait-overdue one hour after dismissal", j.Found)
		}
		f.advance(time.Hour + time.Minute)
		j := judgeFlow(f.in)
		c := jwFind(t, j, KindWaitOverdue, "wait/18")
		if want := "from:" + dismissed.UTC().Format(time.RFC3339Nano); c.Basis != want {
			t.Errorf("Basis = %q, want %q", c.Basis, want)
		}
		if want := "Wait 18 (Unit example/app#44, Export to CSV): waiting for an answer for 2 hours 1 minute; limit 2 hours"; c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("service gaps", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.nextItem = 14
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		started := now.Add(-4 * time.Hour)
		f.in.Rules = jwOverdueRules(ledger.WaitExternal, 2*time.Hour)
		f.in.Interval = 10 * time.Minute
		f.in.Gaps = []ledger.Span{{From: now.Add(-3 * time.Hour), To: now.Add(-150 * time.Minute)}}
		f.in.Waits = []ledger.Wait{{
			ID: 19, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitExternal,
			StartedAt: started, StartedBy: 3,
		}}

		j := judgeFlow(f.in)
		c := jwFind(t, j, KindWaitOverdue, "wait/19")
		want := "Wait 19 (Unit example/app#44, Export to CSV): waiting for an external condition for 3 hours 20 minutes; limit 2 hours"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})
}

// TestJudgeWaitsRulesNilFrozen checks a missing rules file freezes wait-overdue
// while conflict-ended and load-idle are still judged.
func TestJudgeWaitsRulesNilFrozen(t *testing.T) {
	t.Parallel()

	now := judgeSharedNow()
	f := newJudgeFixture(now)
	f.in.Rules = nil
	waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
	ended := f.item(ledger.KindUnit, 0, 41, "Landing work")
	f.record(ended, ledger.EventRecord{Event: ledger.EventLanded, At: now.Add(-time.Hour)})
	f.in.Waits = []ledger.Wait{
		{ID: 20, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitAnswer, WaitedSession: 4, StartedAt: now.Add(-5 * time.Hour), StartedBy: 3},
		{ID: 21, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitLoad, StartedAt: now.Add(-5 * time.Hour), StartedBy: 3},
		{ID: 22, Project: f.in.Project.ID, Item: waitItem, Kind: ledger.WaitConflict, WaitedItem: ended, StartedAt: now.Add(-5 * time.Hour), StartedBy: 3},
	}
	f.in.InProgress = false

	j := judgeFlow(f.in)
	jwFind(t, j, KindWaitLoadIdle, "wait/21")
	jwFind(t, j, KindWaitConflictEnded, "wait/22")
	if jwHas(t, j, KindWaitOverdue, "wait/20") {
		t.Errorf("Found = %+v, want no wait-overdue without valid rules", j.Found)
	}
	if !slices.Contains(j.Frozen, candidateKey{Kind: KindWaitOverdue}) {
		t.Errorf("Frozen = %+v, want wait-overdue", j.Frozen)
	}
}

// TestJudgeWaitsShippedRules checks the wait limits in the shipped rules file
// drive wait-overdue for all four kinds.
func TestJudgeWaitsShippedRules(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(rulesFilePath)
	if err != nil {
		t.Fatalf("read shipped rules: %v", err)
	}
	parsed, err := rules.Parse(raw)
	if err != nil {
		t.Fatalf("parse shipped rules: %v", err)
	}
	limits := make(map[string]time.Duration, len(parsed.Waits))
	for _, wait := range parsed.Waits {
		limits[wait.Kind] = wait.Limit
	}
	if len(limits) != 4 {
		t.Fatalf("shipped wait limits = %v, want four kinds", limits)
	}
	for _, wait := range parsed.Waits {
		if wait.Kind != ledger.WaitLoad {
			continue
		}
		if wait.IdleLoad != 0.5 || wait.IdleMemory != 0.25 {
			t.Errorf("shipped load thresholds = (%g, %g), want (0.5, 0.25)", wait.IdleLoad, wait.IdleMemory)
		}
	}

	now := judgeSharedNow()
	for kind, limit := range map[string]time.Duration{
		ledger.WaitAnswer:   2 * time.Hour,
		ledger.WaitLoad:     30 * time.Minute,
		ledger.WaitConflict: 24 * time.Hour,
		ledger.WaitExternal: 168 * time.Hour,
	} {
		if got := limits[kind]; got != limit {
			t.Errorf("shipped %s limit = %s, want %s", kind, got, limit)
			continue
		}
		f := newJudgeFixture(now)
		f.nextItem = 14
		f.in.Rules = parsed
		f.in.InProgress = true
		waitItem := f.item(ledger.KindUnit, 0, 44, "Export to CSV")
		target := f.item(ledger.KindUnit, 0, 41, "Landing work")
		f.in.Waits = []ledger.Wait{{
			ID: 30, Project: f.in.Project.ID, Item: waitItem, Kind: kind, WaitedItem: target,
			WaitedSession: 4, StartedAt: now.Add(-limit - time.Minute), StartedBy: 3,
		}}
		if j := judgeFlow(f.in); !jwHas(t, j, KindWaitOverdue, "wait/30") {
			t.Errorf("kind %s: Found = %+v, want wait-overdue one minute past %s", kind, j.Found, limit)
		}
		f.in.Waits[0].StartedAt = now.Add(-limit)
		if j := judgeFlow(f.in); jwHas(t, j, KindWaitOverdue, "wait/30") {
			t.Errorf("kind %s: Found = %+v, want no wait-overdue at %s", kind, j.Found, limit)
		}
	}
}
