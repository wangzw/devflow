package reconcile

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

var (
	advParallelDefault = rules.Advisory{
		Check:     rules.AdvisoryParallelism,
		MinReady:  4,
		MaxActive: 1,
		MinAge:    time.Hour,
	}
	advSharedDefault = rules.Advisory{
		Check:      rules.AdvisorySharedPrerequisite,
		MinWaiters: 3,
		MinAge:     30 * time.Minute,
	}
	advCloseoutDefault = rules.Advisory{
		Check:      rules.AdvisoryTaskCloseout,
		MinWaiters: 2,
		MinAge:     time.Hour,
	}
)

func advisoryRules(advisories ...rules.Advisory) *rules.Rules {
	return &rules.Rules{Advisories: advisories}
}

func advAddItemAt(f *judgeFixture, kind ledger.Kind, parent ledger.ItemID, issue int, title string, status ledger.Event, at time.Time) ledger.ItemID {
	id := f.item(kind, parent, issue, title)
	evs := f.in.Events[id]
	evs[0].At = at
	f.in.Events[id] = evs
	f.refreshItem(id)
	if status != "" && status != ledger.EventCreated {
		f.record(id, ledger.EventRecord{Event: status, At: at})
	}
	return id
}

func advSetBlocking(f *judgeFixture, unit ledger.ItemID, since time.Time, deps ...ledger.Dependency) {
	copied := append([]ledger.Dependency(nil), deps...)
	f.in.Deps[unit] = copied
	step := ledger.StepStart
	if len(copied) > 0 {
		step = copied[0].Blocks
	}
	f.in.Blocking[unit] = &ledger.Blocking{
		Step:         step,
		Dependencies: append([]ledger.Dependency(nil), copied...),
		Since:        since,
	}
}

func advAddOtherItem(f *judgeFixture, id ledger.ItemID, project external.ProjectID, projectName string, kind ledger.Kind, parent ledger.ItemID, title string, status ledger.Event, ended bool, endedAt, at time.Time) ledger.EventID {
	f.in.Names[project] = projectName
	f.nextEvent++
	eventID := f.nextEvent
	f.in.Others[id] = ledger.Item{
		ID:            id,
		Parent:        parent,
		Project:       project,
		Kind:          kind,
		Title:         title,
		Status:        status,
		StatusAt:      at,
		StepStartedAt: at,
		Ended:         ended,
		EndedAt:       endedAt,
	}
	f.in.Events[id] = []ledger.EventRecord{{
		ID:            eventID,
		Item:          id,
		At:            at,
		Event:         status,
		ChangesStatus: true,
	}}
	return eventID
}

func advJudge(f *judgeFixture) judgement {
	return judgeAdvisories(f.in, newJudgeIndex(f.in))
}

func advCountKind(j judgement, kind Kind) int {
	count := 0
	for _, cand := range j.Found {
		if cand.Kind == kind {
			count++
		}
	}
	return count
}

func advCandidateByKey(t *testing.T, j judgement, kind Kind, key string) candidate {
	t.Helper()
	return jfFindCandidate(t, j, kind, key)
}

func advTestCandidate(kind Kind, key, basis string) candidate {
	return candidate{
		candidateKey: candidateKey{Kind: kind, Key: key},
		Project:      1,
		Tell:         []rules.Role{rules.RoleOwner},
		Basis:        basis,
		Text:         "advisory text",
	}
}

func advDismissedRow(t *testing.T, kind Kind, key, basis string, now time.Time) anomalyRow {
	t.Helper()
	dismissed := now.Add(-time.Hour)
	encoded := listTestBasis(t, basis)
	return anomalyRow{
		ProjectID:      1,
		Kind:           kind,
		Key:            key,
		Since:          now.Add(-2 * time.Hour),
		Text:           "old text",
		Tell:           listTestTell(t, rules.RoleOwner),
		Basis:          listTestBasis(t, basis),
		RaisedAt:       &dismissed,
		NotifiedAt:     &dismissed,
		DismissedAt:    &dismissed,
		DismissedBasis: &encoded,
	}
}

func TestJudgeAdvisoryParallelism(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("established fields basis stability and changes", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = advisoryRules(advParallelDefault)
		var ready []ledger.ItemID
		for i := 0; i < 4; i++ {
			id := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Ready %d", i+1), ledger.EventCreated, now.Add(-2*time.Hour))
			ready = append(ready, id)
		}
		inFlight := advAddItemAt(f, ledger.KindUnit, 0, 0, "Active unit", ledger.EventStarted, now.Add(-time.Hour))
		for i := range f.in.Items {
			f.in.Items[i].Owner = 101
			f.in.Items[i].Assignee = 102
		}
		j := advJudge(f)
		if j.Frozen != nil {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		cand := advCandidateByKey(t, j, KindParallelismImbalance, "project")
		if cand.Project != 1 || cand.Item != 0 || !reflect.DeepEqual(cand.Tell, []rules.Role{rules.RoleOwner}) ||
			len(cand.Sources) != 0 || cand.Grace || !cand.GraceFrom.IsZero() {
			t.Errorf("candidate fields = %+v, want project-wide owner advisory without sources or grace", cand)
		}
		for _, id := range ready {
			if !strings.Contains(cand.Basis, fmt.Sprintf("ready:%d:", id)) {
				t.Errorf("Basis = %q, want ready unit %d", cand.Basis, id)
			}
		}
		if !strings.Contains(cand.Basis, fmt.Sprintf("inflight:%d:", inFlight)) {
			t.Errorf("Basis = %q, want in-flight unit %d", cand.Basis, inFlight)
		}
		for _, want := range []string{"example/app", "4 ready units", "min-ready 4", "1 hour", "1 units in flight", "max-active 1", "Ready 1", "Ready 4", "Active unit"} {
			if !strings.Contains(cand.Text, want) {
				t.Errorf("Text = %q, want %q", cand.Text, want)
			}
		}
		if strings.Contains(cand.Text, "should") || strings.Contains(cand.Text, "owner 101") {
			t.Errorf("Text = %q, want facts only", cand.Text)
		}

		f.in.Now = now.Add(20 * time.Minute)
		later := advCandidateByKey(t, advJudge(f), KindParallelismImbalance, "project")
		if later.Basis != cand.Basis || later.Text != cand.Text {
			t.Errorf("candidate changed with time alone: basis %q -> %q, text %q -> %q", cand.Basis, later.Basis, cand.Text, later.Text)
		}

		added := advAddItemAt(f, ledger.KindUnit, 0, 0, "Ready 5", ledger.EventCreated, now.Add(-2*time.Hour))
		withAdded := advCandidateByKey(t, advJudge(f), KindParallelismImbalance, "project")
		if withAdded.Basis == cand.Basis || !strings.Contains(withAdded.Basis, fmt.Sprintf("ready:%d:", added)) {
			t.Errorf("Basis after adding ready unit = %q, want change with %d", withAdded.Basis, added)
		}

		f.in.Now = now
		f.record(ready[0], ledger.EventRecord{Event: ledger.EventReplanned, At: now})
		withEvent := advCandidateByKey(t, advJudge(f), KindParallelismImbalance, "project")
		if withEvent.Basis == withAdded.Basis {
			t.Errorf("Basis after ready unit event = %q, want change", withEvent.Basis)
		}
	})

	t.Run("threshold boundaries", func(t *testing.T) {
		t.Parallel()
		newReady := func(t *testing.T, count int, at time.Time) *judgeFixture {
			t.Helper()
			f := newJudgeFixture(now)
			f.in.Rules = advisoryRules(rules.Advisory{
				Check: rules.AdvisoryParallelism, MinReady: 4, MaxActive: 1, MinAge: time.Hour,
			})
			for i := 0; i < count; i++ {
				advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Ready %d", i+1), ledger.EventCreated, at)
			}
			return f
		}
		if got := advCountKind(advJudge(newReady(t, 3, now.Add(-time.Hour))), KindParallelismImbalance); got != 0 {
			t.Errorf("3 ready units produced %d candidates, want 0", got)
		}
		if got := advCountKind(advJudge(newReady(t, 4, now.Add(-time.Hour))), KindParallelismImbalance); got != 1 {
			t.Errorf("4 ready units at exactly min-age produced %d candidates, want 1", got)
		}
		boundary := newReady(t, 4, now.Add(-time.Hour))
		for i := range boundary.in.Items {
			if boundary.in.Items[i].Title == "Ready 4" {
				boundary.in.Items[i].StepStartedAt = now.Add(-time.Hour + time.Second)
			}
		}
		if got := advCountKind(advJudge(boundary), KindParallelismImbalance); got != 0 {
			t.Errorf("one ready unit just under min-age produced %d candidates, want 0", got)
		}

		maxActive := newReady(t, 4, now.Add(-2*time.Hour))
		advAddItemAt(maxActive, ledger.KindUnit, 0, 0, "Active one", ledger.EventStarted, now.Add(-time.Hour))
		if got := advCountKind(advJudge(maxActive), KindParallelismImbalance); got != 1 {
			t.Errorf("in flight equal to max-active produced %d candidates, want 1", got)
		}
		advAddItemAt(maxActive, ledger.KindUnit, 0, 0, "Active two", ledger.EventStarted, now.Add(-time.Hour))
		if got := advCountKind(advJudge(maxActive), KindParallelismImbalance); got != 0 {
			t.Errorf("in flight above max-active produced %d candidates, want 0", got)
		}
		maxActive.in.Rules.Advisories[0].MaxActive = 2
		if got := advCountKind(advJudge(maxActive), KindParallelismImbalance); got != 1 {
			t.Errorf("in flight equal to raised max-active produced %d candidates, want 1", got)
		}

		zeroActive := newReady(t, 4, now.Add(-2*time.Hour))
		zeroActive.in.Rules.Advisories[0].MaxActive = 0
		if got := advCountKind(advJudge(zeroActive), KindParallelismImbalance); got != 1 {
			t.Errorf("no in-flight units with max-active 0 produced %d candidates, want 1", got)
		}
		advAddItemAt(zeroActive, ledger.KindUnit, 0, 0, "Active", ledger.EventStarted, now.Add(-time.Hour))
		if got := advCountKind(advJudge(zeroActive), KindParallelismImbalance); got != 0 {
			t.Errorf("one in-flight unit with max-active 0 produced %d candidates, want 0", got)
		}
	})

	t.Run("waiting and in-flight status classification", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = advisoryRules(rules.Advisory{
			Check: rules.AdvisoryParallelism, MinReady: 4, MaxActive: 0, MinAge: time.Hour,
		})
		at := now.Add(-2 * time.Hour)
		var waiting []ledger.ItemID
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened, ledger.EventDispatched, ledger.EventReturned} {
			waiting = append(waiting, advAddItemAt(f, ledger.KindUnit, 0, 0, string(status), status, at))
		}
		advAddItemAt(f, ledger.KindUnit, 0, 0, "Ended", ledger.EventLanded, at)
		cand := advCandidateByKey(t, advJudge(f), KindParallelismImbalance, "project")
		for _, id := range waiting {
			if !strings.Contains(cand.Basis, fmt.Sprintf("ready:%d:", id)) {
				t.Errorf("Basis = %q, want waiting unit %d ready", cand.Basis, id)
			}
		}
		if strings.Contains(cand.Text, "Ended") {
			t.Errorf("Text = %q, want ended unit excluded", cand.Text)
		}

		for _, status := range []ledger.Event{
			ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved,
			ledger.EventBoarded, ledger.EventUnboarded,
		} {
			status := status
			t.Run("in-flight status "+string(status), func(t *testing.T) {
				t.Parallel()
				g := newJudgeFixture(now)
				g.in.Rules = advisoryRules(rules.Advisory{
					Check: rules.AdvisoryParallelism, MinReady: 1, MaxActive: 0, MinAge: time.Hour,
				})
				advAddItemAt(g, ledger.KindUnit, 0, 0, "Ready", ledger.EventCreated, at)
				active := advAddItemAt(g, ledger.KindUnit, 0, 0, "Active", status, at)
				if got := advCountKind(advJudge(g), KindParallelismImbalance); got != 0 {
					t.Errorf("status %s with max-active 0 produced %d candidates, want 0", status, got)
				}
				g.in.Rules.Advisories[0].MaxActive = 1
				c := advCandidateByKey(t, advJudge(g), KindParallelismImbalance, "project")
				if !strings.Contains(c.Basis, fmt.Sprintf("inflight:%d:", active)) {
					t.Errorf("Basis = %q, want in-flight unit %d", c.Basis, active)
				}
			})
		}
	})

	t.Run("unmet start dependencies and active work items", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = advisoryRules(rules.Advisory{
			Check: rules.AdvisoryParallelism, MinReady: 4, MaxActive: 0, MinAge: time.Hour,
		})
		at := now.Add(-2 * time.Hour)
		var ready []ledger.ItemID
		for i := 0; i < 4; i++ {
			ready = append(ready, advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Ready %d", i+1), ledger.EventCreated, at))
		}
		target := advAddItemAt(f, ledger.KindTask, 0, 0, "Target", ledger.EventCreated, at)
		blocked := advAddItemAt(f, ledger.KindUnit, 0, 0, "Blocked", ledger.EventDispatched, at)
		advSetBlocking(f, blocked, at, ledger.Dependency{On: target, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
		j := advJudge(f)
		cand := advCandidateByKey(t, j, KindParallelismImbalance, "project")
		if strings.Contains(cand.Basis, fmt.Sprintf("inflight:%d:", blocked)) ||
			strings.Contains(cand.Basis, fmt.Sprintf("ready:%d:", blocked)) ||
			strings.Contains(cand.Text, "Blocked") {
			t.Errorf("dep-blocked unit included: basis %q text %q", cand.Basis, cand.Text)
		}
		boardBlocked := advAddItemAt(f, ledger.KindUnit, 0, 0, "BoardBlocked", ledger.EventCreated, at)
		f.in.Deps[boardBlocked] = []ledger.Dependency{{On: target, Until: ledger.EventCompleted, Blocks: ledger.StepBoard}}
		cand = advCandidateByKey(t, advJudge(f), KindParallelismImbalance, "project")
		if !strings.Contains(cand.Basis, fmt.Sprintf("ready:%d:", boardBlocked)) || !strings.Contains(cand.Basis, fmt.Sprintf("ready:%d:", ready[0])) {
			t.Errorf("Basis = %q, want board-blocked and original ready units", cand.Basis)
		}
		blockedWithWork := advAddItemAt(f, ledger.KindUnit, 0, 0, "BlockedWithWork", ledger.EventCreated, at)
		advAddItemAt(f, ledger.KindWorkItem, blockedWithWork, 0, "Started work", ledger.EventStarted, now.Add(-time.Hour))
		f.in.Deps[blockedWithWork] = []ledger.Dependency{{On: target, Until: ledger.EventCompleted, Blocks: ledger.StepStart}}
		cand = advCandidateByKey(t, advJudge(f), KindParallelismImbalance, "project")
		if strings.Contains(cand.Basis, fmt.Sprintf("inflight:%d:", blockedWithWork)) ||
			strings.Contains(cand.Basis, fmt.Sprintf("ready:%d:", blockedWithWork)) {
			t.Errorf("dep-blocked unit with started child included: basis %q", cand.Basis)
		}

		withChild := newJudgeFixture(now)
		withChild.in.Rules = advisoryRules(rules.Advisory{
			Check: rules.AdvisoryParallelism, MinReady: 1, MaxActive: 1, MinAge: time.Hour,
		})
		normal := advAddItemAt(withChild, ledger.KindUnit, 0, 0, "Normal ready", ledger.EventCreated, at)
		parent := advAddItemAt(withChild, ledger.KindUnit, 0, 0, "Created with work", ledger.EventCreated, at)
		advAddItemAt(withChild, ledger.KindWorkItem, parent, 0, "Started work", ledger.EventStarted, now.Add(-time.Hour))
		c := advCandidateByKey(t, advJudge(withChild), KindParallelismImbalance, "project")
		if !strings.Contains(c.Basis, fmt.Sprintf("ready:%d:", normal)) || !strings.Contains(c.Basis, fmt.Sprintf("inflight:%d:", parent)) {
			t.Errorf("Basis = %q, want %d ready and parent %d in flight", c.Basis, normal, parent)
		}
		withChild.in.Rules.Advisories[0].MaxActive = 0
		if got := advCountKind(advJudge(withChild), KindParallelismImbalance); got != 0 {
			t.Errorf("unit whose child is started with max-active 0 produced %d candidates, want 0", got)
		}
	})

	t.Run("ready time uses step start and ended start blocks", func(t *testing.T) {
		t.Parallel()
		base := func(t *testing.T) *judgeFixture {
			t.Helper()
			f := newJudgeFixture(now)
			f.in.Rules = advisoryRules(rules.Advisory{
				Check: rules.AdvisoryParallelism, MinReady: 4, MaxActive: 0, MinAge: time.Hour,
			})
			for i := 0; i < 4; i++ {
				advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Ready %d", i+1), ledger.EventCreated, now.Add(-3*time.Hour))
			}
			return f
		}
		f := base(t)
		unit := f.in.Items[0].ID
		f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {
				{From: now.Add(-3 * time.Hour), To: now.Add(-2 * time.Hour)},
				{From: now.Add(-90 * time.Minute), To: now.Add(-30 * time.Minute)},
			},
		}
		if got := advCountKind(advJudge(f), KindParallelismImbalance); got != 0 {
			t.Errorf("ready time computed without latest ended blocked span produced %d candidates, want 0", got)
		}
		g := base(t)
		unit = g.in.Items[0].ID
		g.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {
				{From: now.Add(-3 * time.Hour), To: now.Add(-2 * time.Hour)},
				{From: now.Add(-2 * time.Hour), To: now.Add(-time.Hour)},
			},
		}
		if got := advCountKind(advJudge(g), KindParallelismImbalance); got != 1 {
			t.Errorf("ready time from ended blocked span at exact min-age produced %d candidates, want 1", got)
		}
		h := base(t)
		unit = h.in.Items[0].ID
		h.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
			ledger.StepStart: {{From: now.Add(-30 * time.Minute)}},
		}
		if got := advCountKind(advJudge(h), KindParallelismImbalance); got != 1 {
			t.Errorf("ongoing blocked span without To changed ready time: got %d candidates, want 1", got)
		}
		redispatch := base(t)
		unit = redispatch.in.Items[0].ID
		redispatch.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, At: now.Add(-30 * time.Minute)})
		redispatch.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, At: now.Add(-20 * time.Minute)})
		if got := advCountKind(advJudge(redispatch), KindParallelismImbalance); got != 0 {
			t.Errorf("re-dispatched unit with recent StepStartedAt produced %d candidates, want 0", got)
		}
	})
}

func TestJudgeAdvisorySharedPrerequisite(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	old := now.Add(-2 * time.Hour)

	newSharedFixture := func(advisory rules.Advisory) (*judgeFixture, ledger.ItemID, []ledger.ItemID) {
		f := newJudgeFixture(now)
		f.in.Rules = advisoryRules(advisory)
		target := advAddItemAt(f, ledger.KindUnit, 0, 0, "Prerequisite", ledger.EventCreated, old)
		var waiters []ledger.ItemID
		for i := 0; i < advisory.MinWaiters; i++ {
			u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
			advSetBlocking(f, u, old, ledger.Dependency{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart})
			waiters = append(waiters, u)
		}
		return f, target, waiters
	}

	t.Run("established fields basis stability and changes", func(t *testing.T) {
		t.Parallel()
		f, target, waiters := newSharedFixture(advSharedDefault)
		cand := advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))
		if cand.Project != 1 || cand.Item != 0 || !reflect.DeepEqual(cand.Tell, []rules.Role{rules.RoleOwner}) ||
			len(cand.Sources) != 0 || cand.Grace || !cand.GraceFrom.IsZero() {
			t.Errorf("candidate fields = %+v, want project-wide owner advisory without sources or grace", cand)
		}
		if !strings.Contains(cand.Basis, fmt.Sprintf("prerequisite:%d:", target)) {
			t.Errorf("Basis = %q, want prerequisite %d", cand.Basis, target)
		}
		for _, waiter := range waiters {
			if !strings.Contains(cand.Basis, fmt.Sprintf("waiter:%d:", waiter)) ||
				!strings.Contains(cand.Basis, fmt.Sprintf("dep:%d:%d:landed:start", waiter, target)) {
				t.Errorf("Basis = %q, want waiter %d and dependency tuple", cand.Basis, waiter)
			}
		}
		for _, want := range []string{
			"example/app", fmt.Sprintf("Unit %d (Prerequisite)", target), "status Created",
			"3 units wait on it", "min-waiters 3", "30 minutes", "Waiter 1", "Waiter 3",
			"until landed", "blocks start",
		} {
			if !strings.Contains(cand.Text, want) {
				t.Errorf("Text = %q, want %q", cand.Text, want)
			}
		}
		if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 1 {
			t.Fatalf("candidates = %d, want 1", got)
		}

		f.in.Now = now.Add(10 * time.Minute)
		later := advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))
		if later.Basis != cand.Basis || later.Text != cand.Text {
			t.Errorf("candidate changed with time alone: basis %q -> %q", cand.Basis, later.Basis)
		}

		f.in.Now = now
		f.record(waiters[0], ledger.EventRecord{Event: ledger.EventReplanned, At: now})
		withEvent := advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))
		if withEvent.Basis == cand.Basis {
			t.Errorf("Basis after waiter event = %q, want change", withEvent.Basis)
		}

		child := advAddItemAt(f, ledger.KindWorkItem, target, 0, "Child work", ledger.EventCreated, old)
		withChild := advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))
		if !strings.Contains(withChild.Basis, fmt.Sprintf("child:%d:", child)) {
			t.Errorf("Basis = %q, want loaded child %d", withChild.Basis, child)
		}

		advSetBlocking(f, waiters[0], old, ledger.Dependency{On: target, Until: ledger.EventStarted, Blocks: ledger.StepStart})
		withDep := advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))
		if withDep.Basis == withChild.Basis || !strings.Contains(withDep.Basis, fmt.Sprintf("dep:%d:%d:started:start", waiters[0], target)) ||
			!strings.Contains(withDep.Text, "until started") {
			t.Errorf("dependency change not reflected: basis %q text %q", withDep.Basis, withDep.Text)
		}
	})

	t.Run("thresholds and distinct waiters", func(t *testing.T) {
		t.Parallel()
		f, target, _ := newSharedFixture(advSharedDefault)
		// Remove one waiter from the blocking set so only two remain.
		removed := f.in.Items[len(f.in.Items)-1].ID
		for i := range f.in.Items {
			if f.in.Items[i].ID == removed {
				// Keep the item but mark it ended so it is not a waiter.
				f.record(removed, ledger.EventRecord{Event: ledger.EventWithdrawn, At: old})
			}
		}
		if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
			t.Errorf("2 waiters produced %d candidates, want 0", got)
		}
		third := advAddItemAt(f, ledger.KindUnit, 0, 0, "Waiter 3", ledger.EventCreated, old)
		advSetBlocking(f, third, old, ledger.Dependency{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart})
		if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 1 {
			t.Errorf("3 waiters produced %d candidates, want 1", got)
		}

		dup, dupTarget, _ := newSharedFixture(rules.Advisory{
			Check: rules.AdvisorySharedPrerequisite, MinWaiters: 3, MinAge: 30 * time.Minute,
		})
		// Reduce to two distinct waiters, one with two dependencies on the target.
		removed = dup.in.Items[len(dup.in.Items)-1].ID
		dup.record(removed, ledger.EventRecord{Event: ledger.EventWithdrawn, At: old})
		first := dup.in.Items[1].ID
		advSetBlocking(dup, first, old,
			ledger.Dependency{On: dupTarget, Until: ledger.EventLanded, Blocks: ledger.StepStart},
			ledger.Dependency{On: dupTarget, Until: ledger.EventStarted, Blocks: ledger.StepStart},
		)
		if got := advCountKind(advJudge(dup), KindSharedIdlePrerequisite); got != 0 {
			t.Errorf("2 distinct waiters with duplicate target dependency produced %d candidates, want 0", got)
		}
	})

	t.Run("min-age for prerequisite and waiter blocking", func(t *testing.T) {
		t.Parallel()
		t.Run("prerequisite idle age boundary", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name      string
				eventAt   time.Time
				wantCount int
			}{
				{name: "exact", eventAt: now.Add(-30 * time.Minute), wantCount: 1},
				{name: "under", eventAt: now.Add(-30*time.Minute + time.Second), wantCount: 0},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					f := newJudgeFixture(now)
					f.in.Rules = advisoryRules(advSharedDefault)
					target := advAddItemAt(f, ledger.KindUnit, 0, 0, "Prerequisite", ledger.EventCreated, tc.eventAt)
					for i := 0; i < 3; i++ {
						u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
						advSetBlocking(f, u, old, ledger.Dependency{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart})
					}
					if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != tc.wantCount {
						t.Errorf("candidates = %d, want %d", got, tc.wantCount)
					}
				})
			}
		})

		t.Run("waiter blocking age boundary", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name      string
				since     time.Time
				wantCount int
			}{
				{name: "exact", since: now.Add(-30 * time.Minute), wantCount: 1},
				{name: "under", since: now.Add(-30*time.Minute + time.Second), wantCount: 0},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					f, target, waiters := newSharedFixture(advSharedDefault)
					advSetBlocking(f, waiters[0], tc.since, ledger.Dependency{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart})
					if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != tc.wantCount {
						t.Errorf("candidates = %d, want %d", got, tc.wantCount)
					}
				})
			}
		})
	})

	t.Run("dependency membership and exclusions", func(t *testing.T) {
		t.Parallel()
		f, target, waiters := newSharedFixture(advSharedDefault)

		// Met dependencies do not count.
		f.in.Deps[waiters[0]] = []ledger.Dependency{{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: true}}
		f.in.Blocking[waiters[0]].Dependencies = []ledger.Dependency{{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: true}}
		if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
			t.Errorf("met dependency produced %d candidates, want 0", got)
		}

		// NeverMet dependencies do not count.
		f, target, waiters = newSharedFixture(advSharedDefault)
		f.in.Deps[waiters[0]] = []ledger.Dependency{{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart, NeverMet: true}}
		f.in.Blocking[waiters[0]].Dependencies = []ledger.Dependency{{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart, NeverMet: true}}
		if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
			t.Errorf("never-met dependency produced %d candidates, want 0", got)
		}

		// A dependency only in Deps is not currently blocking.
		f, _, waiters = newSharedFixture(advSharedDefault)
		f.in.Blocking[waiters[0]] = nil
		if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
			t.Errorf("unblocked waiter dependency produced %d candidates, want 0", got)
		}

		// A dependency only in Blocking is not one of the unit's deps.
		f, _, waiters = newSharedFixture(advSharedDefault)
		f.in.Deps[waiters[0]] = []ledger.Dependency{}
		if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
			t.Errorf("blocking dependency absent from deps produced %d candidates, want 0", got)
		}

		// Work item dependencies are not counted.
		f, target, waiters = newSharedFixture(advSharedDefault)
		for _, waiter := range waiters {
			f.in.Blocking[waiter] = nil
			f.in.Deps[waiter] = nil
			wi := advAddItemAt(f, ledger.KindWorkItem, waiter, 0, "Work", ledger.EventCreated, old)
			advSetBlocking(f, wi, old, ledger.Dependency{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart})
		}
		if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
			t.Errorf("work item dependencies produced %d candidates, want 0", got)
		}

		// Board-blocked units count.
		f, target, waiters = newSharedFixture(advSharedDefault)
		for _, waiter := range waiters {
			advSetBlocking(f, waiter, old, ledger.Dependency{On: target, Until: ledger.EventApproved, Blocks: ledger.StepBoard})
		}
		cand := advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))
		if !strings.Contains(cand.Basis, fmt.Sprintf("dep:%d:%d:approved:board", waiters[0], target)) ||
			!strings.Contains(cand.Text, "blocks board") {
			t.Errorf("board blocking not reflected: basis %q text %q", cand.Basis, cand.Text)
		}
	})

	t.Run("prerequisite kinds and states", func(t *testing.T) {
		t.Parallel()
		build := func(t *testing.T, targetKind ledger.Kind, targetStatus ledger.Event) (*judgeFixture, ledger.ItemID, []ledger.ItemID) {
			t.Helper()
			f := newJudgeFixture(now)
			f.in.Rules = advisoryRules(advSharedDefault)
			target := advAddItemAt(f, targetKind, 0, 0, "Prerequisite", targetStatus, old)
			var waiters []ledger.ItemID
			for i := 0; i < 3; i++ {
				u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
				advSetBlocking(f, u, old, ledger.Dependency{On: target, Until: ledger.EventLanded, Blocks: ledger.StepStart})
				waiters = append(waiters, u)
			}
			return f, target, waiters
		}
		for _, status := range []ledger.Event{ledger.EventCreated, ledger.EventReopened, ledger.EventDispatched} {
			status := status
			t.Run("idle unit status "+string(status), func(t *testing.T) {
				t.Parallel()
				f, target, _ := build(t, ledger.KindUnit, status)
				advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))
			})
		}
		for _, status := range []ledger.Event{
			ledger.EventStarted, ledger.EventReturned, ledger.EventSubmitted,
			ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded,
		} {
			status := status
			t.Run("active unit status "+string(status), func(t *testing.T) {
				t.Parallel()
				f, _, _ := build(t, ledger.KindUnit, status)
				if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
					t.Errorf("unit status %s produced %d candidates, want 0", status, got)
				}
			})
		}
		t.Run("unit with started child work item is active", func(t *testing.T) {
			t.Parallel()
			f, target, _ := build(t, ledger.KindUnit, ledger.EventCreated)
			advAddItemAt(f, ledger.KindWorkItem, target, 0, "Started work", ledger.EventStarted, now.Add(-time.Hour))
			if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
				t.Errorf("unit with started child produced %d candidates, want 0", got)
			}
		})
		t.Run("unit with ended started child remains idle", func(t *testing.T) {
			t.Parallel()
			f, target, _ := build(t, ledger.KindUnit, ledger.EventCreated)
			child := advAddItemAt(f, ledger.KindWorkItem, target, 0, "Ended work", ledger.EventStarted, old)
			for i := range f.in.Items {
				if f.in.Items[i].ID == child {
					f.in.Items[i].Ended = true
					f.in.Items[i].EndedAt = old
				}
			}
			advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))
		})

		t.Run("work item target", func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			f.in.Rules = advisoryRules(advSharedDefault)
			unit := advAddItemAt(f, ledger.KindUnit, 0, 0, "Parent unit", ledger.EventCreated, old)
			target := advAddItemAt(f, ledger.KindWorkItem, unit, 0, "Prerequisite work", ledger.EventCreated, old)
			for i := 0; i < 3; i++ {
				u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
				advSetBlocking(f, u, old, ledger.Dependency{On: target, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			}
			advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", target))

			g := newJudgeFixture(now)
			g.in.Rules = advisoryRules(advSharedDefault)
			unit = advAddItemAt(g, ledger.KindUnit, 0, 0, "Parent unit", ledger.EventCreated, old)
			target = advAddItemAt(g, ledger.KindWorkItem, unit, 0, "Prerequisite work", ledger.EventStarted, now.Add(-time.Minute))
			for i := 0; i < 3; i++ {
				u := advAddItemAt(g, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
				advSetBlocking(g, u, old, ledger.Dependency{On: target, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			}
			if got := advCountKind(advJudge(g), KindSharedIdlePrerequisite); got != 0 {
				t.Errorf("started work item target produced %d candidates, want 0", got)
			}

			h := newJudgeFixture(now)
			h.in.Rules = advisoryRules(advSharedDefault)
			unit = advAddItemAt(h, ledger.KindUnit, 0, 0, "Parent unit", ledger.EventStarted, now.Add(-time.Minute))
			target = advAddItemAt(h, ledger.KindWorkItem, unit, 0, "Prerequisite work", ledger.EventCreated, old)
			for i := 0; i < 3; i++ {
				u := advAddItemAt(h, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
				advSetBlocking(h, u, old, ledger.Dependency{On: target, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			}
			if got := advCountKind(advJudge(h), KindSharedIdlePrerequisite); got != 0 {
				t.Errorf("work item target with active parent unit produced %d candidates, want 0", got)
			}

			k := newJudgeFixture(now)
			k.in.Rules = advisoryRules(advSharedDefault)
			unit = advAddItemAt(k, ledger.KindUnit, 0, 0, "Parent unit", ledger.EventCreated, old)
			target = advAddItemAt(k, ledger.KindWorkItem, unit, 0, "Prerequisite work", ledger.EventCreated, old)
			advAddItemAt(k, ledger.KindWorkItem, unit, 0, "Sibling work", ledger.EventStarted, now.Add(-time.Minute))
			for i := 0; i < 3; i++ {
				u := advAddItemAt(k, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
				advSetBlocking(k, u, old, ledger.Dependency{On: target, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			}
			if got := advCountKind(advJudge(k), KindSharedIdlePrerequisite); got != 0 {
				t.Errorf("work item target with started sibling produced %d candidates, want 0", got)
			}
		})

		t.Run("task target states", func(t *testing.T) {
			t.Parallel()
			buildTask := func(t *testing.T) (*judgeFixture, ledger.ItemID, []ledger.ItemID) {
				t.Helper()
				f := newJudgeFixture(now)
				f.in.Rules = advisoryRules(advSharedDefault)
				task := advAddItemAt(f, ledger.KindTask, 0, 0, "Prerequisite task", ledger.EventCreated, old)
				var waiters []ledger.ItemID
				for i := 0; i < 3; i++ {
					u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
					advSetBlocking(f, u, old, ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
					waiters = append(waiters, u)
				}
				return f, task, waiters
			}
			t.Run("task without units is idle", func(t *testing.T) {
				t.Parallel()
				f, task, _ := buildTask(t)
				advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", task))
			})
			t.Run("task with waiting unit is idle", func(t *testing.T) {
				t.Parallel()
				f, task, _ := buildTask(t)
				advAddItemAt(f, ledger.KindUnit, task, 0, "Waiting child", ledger.EventCreated, old)
				advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", task))
			})
			t.Run("task with started unit is active", func(t *testing.T) {
				t.Parallel()
				f, task, _ := buildTask(t)
				advAddItemAt(f, ledger.KindUnit, task, 0, "Started child", ledger.EventStarted, now.Add(-time.Minute))
				if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
					t.Errorf("task with started unit produced %d candidates, want 0", got)
				}
			})
			t.Run("task with unit that has started work is active", func(t *testing.T) {
				t.Parallel()
				f, task, _ := buildTask(t)
				child := advAddItemAt(f, ledger.KindUnit, task, 0, "Created child", ledger.EventCreated, old)
				advAddItemAt(f, ledger.KindWorkItem, child, 0, "Started work", ledger.EventStarted, now.Add(-time.Minute))
				if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
					t.Errorf("task with active work produced %d candidates, want 0", got)
				}
			})
			for _, status := range []ledger.Event{ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn} {
				status := status
				t.Run("task with all units ended "+string(status)+" is excluded", func(t *testing.T) {
					t.Parallel()
					f, _, _ := buildTask(t)
					task := f.in.Items[0].ID
					advAddItemAt(f, ledger.KindUnit, task, 0, "Ended child", status, now.Add(-90*time.Minute))
					if got := advCountKind(advJudge(f), KindSharedIdlePrerequisite); got != 0 {
						t.Errorf("all-ended task produced %d shared candidates, want 0", got)
					}
				})
			}
			t.Run("task with one ended and one waiting unit is idle", func(t *testing.T) {
				t.Parallel()
				f, task, _ := buildTask(t)
				advAddItemAt(f, ledger.KindUnit, task, 0, "Ended child", ledger.EventLanded, now.Add(-90*time.Minute))
				advAddItemAt(f, ledger.KindUnit, task, 0, "Waiting child", ledger.EventCreated, old)
				advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", task))
			})
		})
	})

	t.Run("cross project prerequisite", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = advisoryRules(advSharedDefault)
		taskID := ledger.ItemID(50)
		advAddOtherItem(f, taskID, 2, "example/lib", ledger.KindTask, 0, "Other task", ledger.EventCreated, false, time.Time{}, old)
		advAddOtherItem(f, 51, 2, "example/lib", ledger.KindUnit, taskID, "Other unit", ledger.EventCreated, false, time.Time{}, old)
		var waiters []ledger.ItemID
		for i := 0; i < 3; i++ {
			u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
			advSetBlocking(f, u, old, ledger.Dependency{On: taskID, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			waiters = append(waiters, u)
		}
		cand := advCandidateByKey(t, advJudge(f), KindSharedIdlePrerequisite, fmt.Sprintf("prerequisite/%d", taskID))
		if cand.Project != 1 || cand.Item != 0 {
			t.Errorf("cross-project candidate belongs to %d item %d, want local project 1", cand.Project, cand.Item)
		}
		if !strings.Contains(cand.Text, "example/lib") || !strings.Contains(cand.Text, "Other task") ||
			!strings.Contains(cand.Basis, "child:51:") {
			t.Errorf("cross-project candidate missing other project details: text %q basis %q", cand.Text, cand.Basis)
		}
		if len(waiters) != 3 {
			t.Fatalf("waiters = %d, want 3", len(waiters))
		}
	})
}

func TestJudgeAdvisoryTaskCloseout(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	old := now.Add(-2 * time.Hour)

	newCloseoutFixture := func() (*judgeFixture, ledger.ItemID, []ledger.ItemID) {
		f := newJudgeFixture(now)
		f.in.Rules = advisoryRules(advCloseoutDefault)
		task := advAddItemAt(f, ledger.KindTask, 0, 0, "Finishing task", ledger.EventCreated, old)
		advAddItemAt(f, ledger.KindUnit, task, 0, "Landed unit", ledger.EventLanded, now.Add(-2*time.Hour))
		advAddItemAt(f, ledger.KindUnit, task, 0, "Completed unit", ledger.EventCompleted, now.Add(-90*time.Minute))
		var waiters []ledger.ItemID
		for i := 0; i < 2; i++ {
			u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
			advSetBlocking(f, u, old, ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			waiters = append(waiters, u)
		}
		return f, task, waiters
	}

	t.Run("established fields basis stability and changes", func(t *testing.T) {
		t.Parallel()
		f, task, waiters := newCloseoutFixture()
		cand := advCandidateByKey(t, advJudge(f), KindTaskCloseoutGate, fmt.Sprintf("task/%d", task))
		if cand.Project != 1 || cand.Item != 0 || !reflect.DeepEqual(cand.Tell, []rules.Role{rules.RoleOwner}) ||
			len(cand.Sources) != 0 || cand.Grace || !cand.GraceFrom.IsZero() {
			t.Errorf("candidate fields = %+v, want project-wide owner advisory without sources or grace", cand)
		}
		if !strings.Contains(cand.Basis, fmt.Sprintf("task:%d:", task)) ||
			!strings.Contains(cand.Basis, fmt.Sprintf("unit:%d:", f.in.Items[1].ID)) ||
			!strings.Contains(cand.Basis, fmt.Sprintf("unit:%d:", f.in.Items[2].ID)) {
			t.Errorf("Basis = %q, want task and direct units", cand.Basis)
		}
		for _, waiter := range waiters {
			if !strings.Contains(cand.Basis, fmt.Sprintf("waiter:%d:", waiter)) ||
				!strings.Contains(cand.Basis, fmt.Sprintf("dep:%d:%d:completed:start", waiter, task)) {
				t.Errorf("Basis = %q, want waiter %d and dependency tuple", cand.Basis, waiter)
			}
		}
		for _, want := range []string{
			"example/app", fmt.Sprintf("Task %d (Finishing task)", task),
			"all 2 direct units have ended", "including 2 landed or completed",
			"2 units wait on it", "min-waiters 2", "1 hour", "Waiter 1", "Waiter 2", "until completed", "blocks start",
		} {
			if !strings.Contains(cand.Text, want) {
				t.Errorf("Text = %q, want %q", cand.Text, want)
			}
		}

		f.in.Now = now.Add(10 * time.Minute)
		later := advCandidateByKey(t, advJudge(f), KindTaskCloseoutGate, fmt.Sprintf("task/%d", task))
		if later.Basis != cand.Basis || later.Text != cand.Text {
			t.Errorf("candidate changed with time alone: basis %q -> %q", cand.Basis, later.Basis)
		}

		f.in.Now = now
		f.record(waiters[0], ledger.EventRecord{Event: ledger.EventReplanned, At: now})
		withEvent := advCandidateByKey(t, advJudge(f), KindTaskCloseoutGate, fmt.Sprintf("task/%d", task))
		if withEvent.Basis == cand.Basis {
			t.Errorf("Basis after waiter event = %q, want change", withEvent.Basis)
		}
	})

	t.Run("thresholds min-age and task restart", func(t *testing.T) {
		t.Parallel()
		build := func(t *testing.T, goodEnd time.Time, waiters int) *judgeFixture {
			t.Helper()
			f := newJudgeFixture(now)
			f.in.Rules = advisoryRules(advCloseoutDefault)
			task := advAddItemAt(f, ledger.KindTask, 0, 0, "Task", ledger.EventCreated, old)
			advAddItemAt(f, ledger.KindUnit, task, 0, "Ended unit", ledger.EventLanded, goodEnd)
			for i := 0; i < waiters; i++ {
				u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
				advSetBlocking(f, u, old, ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			}
			return f
		}
		if got := advCountKind(advJudge(build(t, now.Add(-time.Hour), 1)), KindTaskCloseoutGate); got != 0 {
			t.Errorf("1 waiter produced %d candidates, want 0", got)
		}
		if got := advCountKind(advJudge(build(t, now.Add(-time.Hour), 2)), KindTaskCloseoutGate); got != 1 {
			t.Errorf("2 waiters at exact min-age produced %d candidates, want 1", got)
		}
		if got := advCountKind(advJudge(build(t, now.Add(-time.Hour+time.Second), 2)), KindTaskCloseoutGate); got != 0 {
			t.Errorf("task ended just under min-age produced %d candidates, want 0", got)
		}
		restart := build(t, now.Add(-2*time.Hour), 2)
		task := restart.in.Items[0].ID
		restart.record(task, ledger.EventRecord{Event: ledger.EventReopened, At: now.Add(-30 * time.Minute)})
		if got := advCountKind(advJudge(restart), KindTaskCloseoutGate); got != 0 {
			t.Errorf("recently reopened task produced %d candidates, want 0", got)
		}
		oldRestart := build(t, now.Add(-2*time.Hour), 2)
		task = oldRestart.in.Items[0].ID
		oldRestart.record(task, ledger.EventRecord{Event: ledger.EventReopened, At: now.Add(-3 * time.Hour)})
		if got := advCountKind(advJudge(oldRestart), KindTaskCloseoutGate); got != 1 {
			t.Errorf("task reopened before units ended produced %d candidates, want 1", got)
		}

		dup := build(t, now.Add(-2*time.Hour), 1)
		task = dup.in.Items[0].ID
		waiter := dup.in.Items[2].ID
		advSetBlocking(dup, waiter, old,
			ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
			ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepBoard},
		)
		if got := advCountKind(advJudge(dup), KindTaskCloseoutGate); got != 0 {
			t.Errorf("duplicate dependency on one waiter produced %d candidates, want 0", got)
		}
	})

	t.Run("task children conditions", func(t *testing.T) {
		t.Parallel()
		build := func(t *testing.T) (*judgeFixture, ledger.ItemID, []ledger.ItemID) {
			t.Helper()
			f := newJudgeFixture(now)
			f.in.Rules = advisoryRules(advCloseoutDefault)
			task := advAddItemAt(f, ledger.KindTask, 0, 0, "Task", ledger.EventCreated, old)
			var waiters []ledger.ItemID
			for i := 0; i < 2; i++ {
				u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
				advSetBlocking(f, u, old, ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
				waiters = append(waiters, u)
			}
			return f, task, waiters
		}
		t.Run("no units", func(t *testing.T) {
			t.Parallel()
			f, _, _ := build(t)
			if got := advCountKind(advJudge(f), KindTaskCloseoutGate); got != 0 {
				t.Errorf("task with no units produced %d candidates, want 0", got)
			}
		})
		t.Run("one unit unfinished", func(t *testing.T) {
			t.Parallel()
			f, task, _ := build(t)
			advAddItemAt(f, ledger.KindUnit, task, 0, "Ended", ledger.EventLanded, now.Add(-2*time.Hour))
			advAddItemAt(f, ledger.KindUnit, task, 0, "Unfinished", ledger.EventCreated, old)
			if got := advCountKind(advJudge(f), KindTaskCloseoutGate); got != 0 {
				t.Errorf("task with unfinished unit produced %d candidates, want 0", got)
			}
		})
		t.Run("only withdrawn units", func(t *testing.T) {
			t.Parallel()
			f, task, _ := build(t)
			advAddItemAt(f, ledger.KindUnit, task, 0, "Withdrawn", ledger.EventWithdrawn, now.Add(-2*time.Hour))
			if got := advCountKind(advJudge(f), KindTaskCloseoutGate); got != 0 {
				t.Errorf("task with only withdrawn units produced %d candidates, want 0", got)
			}
		})
		t.Run("landed and withdrawn units", func(t *testing.T) {
			t.Parallel()
			f, task, _ := build(t)
			advAddItemAt(f, ledger.KindUnit, task, 0, "Withdrawn", ledger.EventWithdrawn, now.Add(-2*time.Hour))
			advAddItemAt(f, ledger.KindUnit, task, 0, "Landed", ledger.EventLanded, now.Add(-2*time.Hour))
			cand := advCandidateByKey(t, advJudge(f), KindTaskCloseoutGate, fmt.Sprintf("task/%d", task))
			if !strings.Contains(cand.Text, "including 1 landed or completed") {
				t.Errorf("Text = %q, want settled unit count", cand.Text)
			}
		})
		t.Run("ended task", func(t *testing.T) {
			t.Parallel()
			f, task, _ := build(t)
			advAddItemAt(f, ledger.KindUnit, task, 0, "Landed", ledger.EventLanded, now.Add(-2*time.Hour))
			f.record(task, ledger.EventRecord{Event: ledger.EventCompleted, At: now.Add(-time.Hour)})
			if got := advCountKind(advJudge(f), KindTaskCloseoutGate); got != 0 {
				t.Errorf("ended task produced %d candidates, want 0", got)
			}
		})
	})

	t.Run("waiter dependency conditions", func(t *testing.T) {
		t.Parallel()
		build := func(t *testing.T) (*judgeFixture, ledger.ItemID, []ledger.ItemID) {
			t.Helper()
			f := newJudgeFixture(now)
			f.in.Rules = advisoryRules(advCloseoutDefault)
			task := advAddItemAt(f, ledger.KindTask, 0, 0, "Task", ledger.EventCreated, old)
			advAddItemAt(f, ledger.KindUnit, task, 0, "Landed", ledger.EventLanded, now.Add(-2*time.Hour))
			var waiters []ledger.ItemID
			for i := 0; i < 2; i++ {
				u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
				advSetBlocking(f, u, old, ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
				waiters = append(waiters, u)
			}
			return f, task, waiters
		}
		t.Run("extra dependency excludes waiter", func(t *testing.T) {
			t.Parallel()
			f, task, waiters := build(t)
			other := advAddItemAt(f, ledger.KindTask, 0, 0, "Other task", ledger.EventCreated, old)
			advSetBlocking(f, waiters[0], old,
				ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
				ledger.Dependency{On: other, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
			)
			if got := advCountKind(advJudge(f), KindTaskCloseoutGate); got != 0 {
				t.Errorf("waiter with extra non-closeout dependency produced %d candidates, want 0", got)
			}
		})
		t.Run("non-completed until excludes waiter", func(t *testing.T) {
			t.Parallel()
			f, task, waiters := build(t)
			advSetBlocking(f, waiters[0], old, ledger.Dependency{On: task, Until: ledger.EventLanded, Blocks: ledger.StepStart})
			if got := advCountKind(advJudge(f), KindTaskCloseoutGate); got != 0 {
				t.Errorf("waiter with landed dependency produced %d candidates, want 0", got)
			}
		})
		t.Run("board blocking counts", func(t *testing.T) {
			t.Parallel()
			f, task, _ := build(t)
			for _, item := range f.in.Items {
				if item.Kind == ledger.KindUnit && item.Parent == 0 {
					advSetBlocking(f, item.ID, old, ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepBoard})
				}
			}
			cand := advCandidateByKey(t, advJudge(f), KindTaskCloseoutGate, fmt.Sprintf("task/%d", task))
			if !strings.Contains(cand.Basis, fmt.Sprintf("dep:%d:%d:completed:board", f.in.Items[2].ID, task)) ||
				!strings.Contains(cand.Text, "blocks board") {
				t.Errorf("board closeout gate = basis %q text %q", cand.Basis, cand.Text)
			}
		})
		t.Run("work item waiters do not count", func(t *testing.T) {
			t.Parallel()
			f, task, waiters := build(t)
			for _, waiter := range waiters {
				f.in.Blocking[waiter] = nil
				f.in.Deps[waiter] = nil
				wi := advAddItemAt(f, ledger.KindWorkItem, waiter, 0, "Work", ledger.EventCreated, old)
				advSetBlocking(f, wi, old, ledger.Dependency{On: task, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			}
			if got := advCountKind(advJudge(f), KindTaskCloseoutGate); got != 0 {
				t.Errorf("work item waiters produced %d candidates, want 0", got)
			}
		})
		t.Run("ended waiter does not count", func(t *testing.T) {
			t.Parallel()
			f, _, waiters := build(t)
			f.record(waiters[0], ledger.EventRecord{Event: ledger.EventWithdrawn, At: old})
			if got := advCountKind(advJudge(f), KindTaskCloseoutGate); got != 0 {
				t.Errorf("ended waiter produced %d candidates, want 0", got)
			}
		})
		t.Run("waiter blocked by two closeout tasks counts for each", func(t *testing.T) {
			t.Parallel()
			f, taskA, waiters := build(t)
			taskB := advAddItemAt(f, ledger.KindTask, 0, 0, "Task B", ledger.EventCreated, old)
			advAddItemAt(f, ledger.KindUnit, taskB, 0, "Landed B", ledger.EventLanded, now.Add(-2*time.Hour))
			advSetBlocking(f, waiters[0], old,
				ledger.Dependency{On: taskA, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
				ledger.Dependency{On: taskB, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
			)
			j := advJudge(f)
			advCandidateByKey(t, j, KindTaskCloseoutGate, fmt.Sprintf("task/%d", taskA))
			if got := advCountKind(j, KindTaskCloseoutGate); got != 1 {
				t.Errorf("candidates = %d, want only task A with two waiters", got)
			}
			// A third waiter for task B makes task B qualify as well.
			u := advAddItemAt(f, ledger.KindUnit, 0, 0, "Waiter B", ledger.EventCreated, old)
			advSetBlocking(f, u, old, ledger.Dependency{On: taskB, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
			j = advJudge(f)
			advCandidateByKey(t, j, KindTaskCloseoutGate, fmt.Sprintf("task/%d", taskA))
			advCandidateByKey(t, j, KindTaskCloseoutGate, fmt.Sprintf("task/%d", taskB))
		})
	})

	t.Run("cross project task", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = advisoryRules(advCloseoutDefault)
		taskID := ledger.ItemID(60)
		advAddOtherItem(f, taskID, 2, "example/lib", ledger.KindTask, 0, "Other task", ledger.EventCreated, false, time.Time{}, old)
		advAddOtherItem(f, 61, 2, "example/lib", ledger.KindUnit, taskID, "Landed other", ledger.EventLanded, true, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
		advAddOtherItem(f, 62, 2, "example/lib", ledger.KindUnit, taskID, "Completed other", ledger.EventCompleted, true, now.Add(-90*time.Minute), now.Add(-90*time.Minute))
		for i := 0; i < 2; i++ {
			u := advAddItemAt(f, ledger.KindUnit, 0, 0, fmt.Sprintf("Waiter %d", i+1), ledger.EventCreated, old)
			advSetBlocking(f, u, old, ledger.Dependency{On: taskID, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
		}
		cand := advCandidateByKey(t, advJudge(f), KindTaskCloseoutGate, fmt.Sprintf("task/%d", taskID))
		if cand.Project != 1 || cand.Item != 0 {
			t.Errorf("cross-project candidate belongs to %d item %d, want local project 1", cand.Project, cand.Item)
		}
		for _, want := range []string{"example/app", "example/lib", "Other task", "unit:61:", "unit:62:"} {
			if !strings.Contains(cand.Text, want) && !strings.Contains(cand.Basis, want) {
				t.Errorf("cross-project details missing %q: text %q basis %q", want, cand.Text, cand.Basis)
			}
		}
	})
}

func TestJudgeAdvisoryRulesFreezeAndMissing(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	advAddItemAt(f, ledger.KindUnit, 0, 0, "Ready", ledger.EventCreated, now.Add(-2*time.Hour))

	f.in.Rules = nil
	j := advJudge(f)
	wantFrozen := []candidateKey{
		{Kind: KindParallelismImbalance},
		{Kind: KindSharedIdlePrerequisite},
		{Kind: KindTaskCloseoutGate},
	}
	if !reflect.DeepEqual(j.Frozen, wantFrozen) {
		t.Fatalf("Frozen = %+v, want %+v", j.Frozen, wantFrozen)
	}
	if len(j.Found) != 0 {
		t.Fatalf("Found = %+v, want none with invalid rules", j.Found)
	}

	flow := judgeFlow(f.in)
	for _, key := range wantFrozen {
		if !slices.Contains(flow.Frozen, key) {
			t.Errorf("judgeFlow Frozen = %+v, want %+v", flow.Frozen, key)
		}
	}

	for _, rulesValue := range []*rules.Rules{{}, advisoryRules(), advisoryRules(advSharedDefault)} {
		j = judgeAdvisories(func() judgeInput { in := f.in; in.Rules = rulesValue; return in }(), newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Errorf("valid rules %+v froze %+v, want no frozen kinds", rulesValue.Advisories, j.Frozen)
		}
		if got := advCountKind(j, KindParallelismImbalance); got != 0 {
			t.Errorf("valid rules %+v produced %d parallelism candidates, want 0", rulesValue.Advisories, got)
		}
	}

	f.in.Rules = advisoryRules(rules.Advisory{
		Check: rules.AdvisoryParallelism, MinReady: 1, MaxActive: 1, MinAge: time.Hour,
	})
	j = advJudge(f)
	if len(j.Frozen) != 0 {
		t.Errorf("parallelism-only rules froze %+v, want none", j.Frozen)
	}
	advCandidateByKey(t, j, KindParallelismImbalance, "project")
	if got := advCountKind(j, KindSharedIdlePrerequisite) + advCountKind(j, KindTaskCloseoutGate); got != 0 {
		t.Errorf("unconfigured advisory kinds produced %d candidates, want 0", got)
	}
}

func TestJudgeAdvisoryListLifecycle(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	kinds := []Kind{KindParallelismImbalance, KindSharedIdlePrerequisite, KindTaskCloseoutGate}
	for _, kind := range kinds {
		kind := kind
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			key := "project"
			if kind == KindSharedIdlePrerequisite {
				key = "prerequisite/7"
			}
			if kind == KindTaskCloseoutGate {
				key = "task/7"
			}

			t.Run("dismissed same basis stays", func(t *testing.T) {
				t.Parallel()
				row := advDismissedRow(t, kind, key, "basis-old", now)
				actions, err := compareList(listInput{
					Now: now, Project: 1, Rows: []anomalyRow{row},
					Result: judgement{Found: []candidate{advTestCandidate(kind, key, "basis-old")}},
				})
				if err != nil {
					t.Fatalf("compareList: %v", err)
				}
				if len(actions) != 1 || actions[0].Action != listKeep {
					t.Fatalf("actions = %+v, want keep", actions)
				}
			})

			t.Run("dismissed changed basis is raised again", func(t *testing.T) {
				t.Parallel()
				row := advDismissedRow(t, kind, key, "basis-old", now)
				actions, err := compareList(listInput{
					Now: now, Project: 1, Rows: []anomalyRow{row},
					Result: judgement{Found: []candidate{advTestCandidate(kind, key, "basis-new")}},
				})
				if err != nil {
					t.Fatalf("compareList: %v", err)
				}
				if len(actions) != 2 || actions[0].Action != listClear || actions[1].Action != listCreateRaise {
					t.Fatalf("actions = %+v, want clear then create and raise", actions)
				}
			})

			t.Run("dismissed clears when condition is gone", func(t *testing.T) {
				t.Parallel()
				row := advDismissedRow(t, kind, key, "basis-old", now)
				actions, err := compareList(listInput{Now: now, Project: 1, Rows: []anomalyRow{row}})
				if err != nil {
					t.Fatalf("compareList: %v", err)
				}
				if len(actions) != 1 || actions[0].Action != listClear {
					t.Fatalf("actions = %+v, want clear", actions)
				}
			})

			t.Run("raised clears when condition is gone", func(t *testing.T) {
				t.Parallel()
				raised := now.Add(-time.Hour)
				row := anomalyRow{
					ProjectID: 1, Kind: kind, Key: key, Since: now.Add(-2 * time.Hour),
					Text: "old", Tell: listTestTell(t, rules.RoleOwner),
					Basis: listTestBasis(t, "basis-old"), RaisedAt: &raised,
				}
				actions, err := compareList(listInput{Now: now, Project: 1, Rows: []anomalyRow{row}})
				if err != nil {
					t.Fatalf("compareList: %v", err)
				}
				if len(actions) != 1 || actions[0].Action != listClear {
					t.Fatalf("actions = %+v, want clear", actions)
				}
			})

			t.Run("frozen kind keeps row and raises nothing", func(t *testing.T) {
				t.Parallel()
				raised := now.Add(-time.Hour)
				row := anomalyRow{
					ProjectID: 1, Kind: kind, Key: key, Since: now.Add(-2 * time.Hour),
					Text: "old", Tell: listTestTell(t, rules.RoleOwner),
					Basis: listTestBasis(t, "basis-old"), RaisedAt: &raised,
				}
				actions, err := compareList(listInput{
					Now: now, Project: 1, Rows: []anomalyRow{row},
					Result: judgement{Frozen: []candidateKey{{Kind: kind}}},
				})
				if err != nil {
					t.Fatalf("compareList: %v", err)
				}
				if len(actions) != 1 || actions[0].Action != listKeep {
					t.Fatalf("actions = %+v, want keep while frozen", actions)
				}
			})
		})
	}

	t.Run("immediate scope skips project advisory candidates and rows", func(t *testing.T) {
		t.Parallel()
		cand := advTestCandidate(KindParallelismImbalance, "project", "basis")
		actions, err := compareList(listInput{
			Now: now, Project: 1, Scope: map[ledger.ItemID]bool{10: true},
			Result: judgement{Found: []candidate{cand}},
		})
		if err != nil {
			t.Fatalf("compareList candidate: %v", err)
		}
		if len(actions) != 0 {
			t.Fatalf("actions = %+v, want none for immediate scope", actions)
		}

		raised := now.Add(-time.Hour)
		row := anomalyRow{
			ProjectID: 1, Kind: KindParallelismImbalance, Key: "project", Since: now.Add(-2 * time.Hour),
			Text: "old", Tell: listTestTell(t, rules.RoleOwner),
			Basis: listTestBasis(t, "basis"), RaisedAt: &raised,
		}
		actions, err = compareList(listInput{
			Now: now, Project: 1, Rows: []anomalyRow{row},
			Scope:  map[ledger.ItemID]bool{10: true},
			Result: judgement{},
		})
		if err != nil {
			t.Fatalf("compareList row: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listKeep {
			t.Fatalf("actions = %+v, want keep outside immediate scope", actions)
		}
	})
}

func TestJudgeAdvisoryCheckReadOnly(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	f := newCheckFixture(t, now, Options{})
	f.addProject(1, "example/app")
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putOwners(1, 101)
	old := now.Add(-2 * time.Hour)
	var eventID ledger.EventID
	addUnit := func(id ledger.ItemID, status ledger.Event, at time.Time) {
		eventID++
		it := ledger.Item{
			ID:            id,
			Project:       1,
			Kind:          ledger.KindUnit,
			Title:         fmt.Sprintf("unit %d", id),
			Owner:         101,
			Status:        status,
			StatusAt:      at,
			StepStartedAt: at,
		}
		f.led.putItem(it)
		f.led.putEvents(id, ledger.EventRecord{
			ID: eventID, Item: id, Event: ledger.EventCreated, ChangesStatus: true, At: at,
		})
		if status != ledger.EventCreated {
			eventID++
			f.led.putEvents(id, append(f.led.events[id], ledger.EventRecord{
				ID: eventID, Item: id, Event: status, ChangesStatus: true, At: at,
			})...)
		}
	}
	for i := ledger.ItemID(10); i < 14; i++ {
		addUnit(i, ledger.EventCreated, old)
	}
	addUnit(14, ledger.EventStarted, now.Add(-time.Hour))

	copyItems := make(map[ledger.ItemID]ledger.Item, len(f.led.items))
	for id, it := range f.led.items {
		copyItems[id] = it
	}
	copyEvents := make(map[ledger.ItemID][]ledger.EventRecord, len(f.led.events))
	for id, evs := range f.led.events {
		copyEvents[id] = slices.Clone(evs)
	}
	var copyDeps map[ledger.ItemID][]ledger.Dependency
	if f.led.deps != nil {
		copyDeps = make(map[ledger.ItemID][]ledger.Dependency, len(f.led.deps))
		for id, deps := range f.led.deps {
			copyDeps[id] = slices.Clone(deps)
		}
	}

	req := checkRequest{Project: 1, Now: now, Rules: advisoryRules(advParallelDefault)}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	var found *anomalyRow
	for i := range rows {
		if rows[i].Kind == KindParallelismImbalance && rows[i].Key == "project" {
			found = &rows[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("anomalies = %+v, want parallelism-imbalance project anomaly", rows)
	}
	if found.ItemID != nil || found.RaisedAt == nil || !found.RaisedAt.Equal(now) {
		t.Errorf("advisory row = %+v, want project anomaly raised at %v", found, now)
	}
	if f.led.decisionCalls != 0 {
		t.Errorf("decision calls = %d, want 0", f.led.decisionCalls)
	}
	if !reflect.DeepEqual(f.led.items, copyItems) {
		t.Errorf("ledger items changed during check")
	}
	if !reflect.DeepEqual(f.led.events, copyEvents) {
		t.Errorf("ledger events changed during check")
	}
	if !reflect.DeepEqual(f.led.deps, copyDeps) {
		t.Errorf("ledger deps changed during check")
	}
}
