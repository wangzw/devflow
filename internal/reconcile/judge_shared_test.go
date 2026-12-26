package reconcile

import (
	"fmt"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

func judgeSharedNow() time.Time {
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
}

func judgeSharedItem(t *testing.T, x *judgeIndex, id ledger.ItemID) ledger.Item {
	t.Helper()
	it, ok := x.item(id)
	if !ok {
		t.Fatalf("item(%d) not found", id)
	}
	return it
}

// TestJudgeSharedItem checks lookups in Items and Others and that Items wins.
func TestJudgeSharedItem(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	task := f.item(ledger.KindTask, 0, 44, "task")
	f.in.Others[100] = ledger.Item{ID: 100, Project: 2, Kind: ledger.KindUnit, Issue: 7, Title: "other"}
	f.in.Others[task] = ledger.Item{ID: task, Project: 2, Kind: ledger.KindUnit, Title: "shadow"}
	x := newJudgeIndex(f.in)

	got := judgeSharedItem(t, x, task)
	if got.Kind != ledger.KindTask || got.Title != "task" || got.Project != f.in.Project.ID {
		t.Errorf("item(%d) = %+v, want own task", task, got)
	}
	got = judgeSharedItem(t, x, 100)
	if got.Title != "other" || got.Project != 2 {
		t.Errorf("item(100) = %+v, want other project's item", got)
	}
	if _, ok := x.item(999); ok {
		t.Errorf("item(999) found, want none")
	}
}

// TestJudgeSharedChildren checks children order, hierarchy lookup, and empty results.
func TestJudgeSharedChildren(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	task := f.item(ledger.KindTask, 0, 44, "task")
	u1 := f.item(ledger.KindUnit, task, 45, "u1")
	wi := f.item(ledger.KindWorkItem, u1, 0, "wi")
	u2 := f.item(ledger.KindUnit, task, 46, "u2")

	x := newJudgeIndex(f.in)
	assertIDs := func(name string, got []ledger.Item, want ...ledger.ItemID) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %d children, want %d", name, len(got), len(want))
		}
		for i := range want {
			if got[i].ID != want[i] {
				t.Errorf("%s[%d] = %d, want %d", name, i, got[i].ID, want[i])
			}
		}
	}
	assertIDs("children(task)", x.children(task), u1, u2)
	assertIDs("children(u1)", x.children(u1), wi)
	assertIDs("children(wi)", x.children(wi))
	assertIDs("children(999)", x.children(999))

	manual := newJudgeIndex(judgeInput{
		Items: []ledger.Item{
			{ID: 5, Parent: 1},
			{ID: 2, Parent: 1},
			{ID: 3, Parent: 1},
		},
		Others: map[ledger.ItemID]ledger.Item{
			9: {ID: 9, Parent: 1, Project: 2},
			2: {ID: 2, Parent: 1, Project: 2},
		},
	})
	assertIDs("unsorted", manual.children(1), 2, 3, 5, 9)
}

// TestJudgeSharedEnded checks ended and work items treated as ended through their unit.
func TestJudgeSharedEnded(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	task := f.item(ledger.KindTask, 0, 44, "task")
	unit := f.item(ledger.KindUnit, task, 45, "unit")
	wi := f.item(ledger.KindWorkItem, unit, 0, "work item")

	build := func() *judgeIndex { return newJudgeIndex(f.in) }
	if build().ended(unit) {
		t.Errorf("unit is ended before ending")
	}
	if build().ended(wi) {
		t.Errorf("work item is ended while its unit is active")
	}

	f.advance(time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	f.record(wi, ledger.EventRecord{Event: ledger.EventStarted})
	if build().ended(wi) {
		t.Errorf("work item is ended after started")
	}

	f.advance(time.Minute)
	f.record(wi, ledger.EventRecord{Event: ledger.EventCompleted})
	if !build().ended(wi) {
		t.Errorf("work item not ended after completed")
	}
	wi2 := f.item(ledger.KindWorkItem, unit, 0, "work item 2")
	if build().ended(wi2) {
		t.Errorf("second work item is ended before its unit ends")
	}

	f.advance(time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: "aaaaaaa"})
	if !build().ended(unit) {
		t.Errorf("unit not ended after landed")
	}
	if !build().ended(wi2) {
		t.Errorf("work item not treated as ended after its unit landed")
	}

	f.advance(time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
	if build().ended(unit) {
		t.Errorf("unit still ended after reopened")
	}
	if !build().ended(wi2) {
		t.Errorf("work item not treated as ended after unit reopened without a new status event")
	}

	f.advance(time.Minute)
	f.record(wi2, ledger.EventRecord{Event: ledger.EventStarted})
	if build().ended(wi2) {
		t.Errorf("work item still treated as ended after a new status-changing event")
	}

	f.advance(time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
	if !build().ended(wi2) {
		t.Errorf("work item not treated as ended after unit completed again")
	}

	if build().ended(999) {
		t.Errorf("missing item is ended")
	}
	manual := newJudgeIndex(judgeInput{
		Items: []ledger.Item{
			{ID: 10, Kind: ledger.KindWorkItem, Parent: 99},
			{ID: 11, Kind: ledger.KindTask},
		},
	})
	if manual.ended(10) {
		t.Errorf("work item with missing unit is ended")
	}
	if manual.ended(11) {
		t.Errorf("task with no parent is ended")
	}
}

// TestJudgeSharedEndedBackfill checks restarts in ledger order when reopened events are backfilled.
func TestJudgeSharedEndedBackfill(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		unit []ledger.EventRecord
		work []ledger.EventRecord
		want bool
	}{
		{
			name: "later backfilled reopened before the latest reopened",
			unit: []ledger.EventRecord{
				{ID: 1, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 3, Event: ledger.EventLanded, ChangesStatus: true},
				{ID: 8, Event: ledger.EventReopened, ChangesStatus: true},
				{ID: 4, Event: ledger.EventStarted, ChangesStatus: true},
				{ID: 5, Event: ledger.EventLanded, ChangesStatus: true},
				{ID: 6, Event: ledger.EventReopened, ChangesStatus: true},
			},
			work: []ledger.EventRecord{
				{ID: 2, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 7, Event: ledger.EventStarted, ChangesStatus: true},
			},
			want: false,
		},
		{
			name: "backfilled work item event before its last status event",
			unit: []ledger.EventRecord{
				{ID: 1, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 5, Event: ledger.EventLanded, ChangesStatus: true},
				{ID: 6, Event: ledger.EventReopened, ChangesStatus: true},
			},
			work: []ledger.EventRecord{
				{ID: 2, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 7, Event: ledger.EventStarted, ChangesStatus: true},
				{ID: 3, Event: ledger.EventCompleted, ChangesStatus: true},
				{ID: 4, Event: ledger.EventReopened, ChangesStatus: true},
			},
			want: true,
		},
		{
			name: "reopened backfilled before a later restart event",
			unit: []ledger.EventRecord{
				{ID: 1, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 2, Event: ledger.EventLanded, ChangesStatus: true},
				{ID: 6, Event: ledger.EventReopened, ChangesStatus: true},
				{ID: 3, Event: ledger.EventStarted, ChangesStatus: true},
			},
			work: []ledger.EventRecord{
				{ID: 4, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 5, Event: ledger.EventStarted, ChangesStatus: true},
			},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newJudgeIndex(judgeInput{
				Items: []ledger.Item{
					{ID: 10, Kind: ledger.KindUnit},
					{ID: 11, Kind: ledger.KindWorkItem, Parent: 10},
				},
				Events: map[ledger.ItemID][]ledger.EventRecord{
					10: tc.unit,
					11: tc.work,
				},
			})
			if got := x.ended(11); got != tc.want {
				t.Errorf("ended(11) = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestJudgeSharedEndedOthers checks that ended resolves items and units from Others.
func TestJudgeSharedEndedOthers(t *testing.T) {
	t.Parallel()
	x := newJudgeIndex(judgeInput{
		Items: []ledger.Item{{ID: 1, Kind: ledger.KindTask}},
		Others: map[ledger.ItemID]ledger.Item{
			20: {ID: 20, Project: 2, Kind: ledger.KindUnit, Ended: true},
			21: {ID: 21, Project: 2, Kind: ledger.KindWorkItem, Parent: 20},
			22: {ID: 22, Project: 2, Kind: ledger.KindUnit},
			23: {ID: 23, Project: 2, Kind: ledger.KindWorkItem, Parent: 22},
			24: {ID: 24, Project: 2, Kind: ledger.KindWorkItem, Ended: true},
		},
		Events: map[ledger.ItemID][]ledger.EventRecord{
			22: {
				{ID: 30, Event: ledger.EventCreated, ChangesStatus: true},
				{ID: 31, Event: ledger.EventLanded, ChangesStatus: true},
				{ID: 34, Event: ledger.EventReopened, ChangesStatus: true},
			},
			23: {{ID: 32, Event: ledger.EventCreated, ChangesStatus: true}},
			24: {{ID: 33, Event: ledger.EventCreated, ChangesStatus: true}},
		},
	})
	for _, id := range []ledger.ItemID{20, 21, 22, 23, 24} {
		want := id != 22
		if got := x.ended(id); got != want {
			t.Errorf("ended(%d) = %v, want %v", id, got, want)
		}
	}
}

// TestJudgeSharedLastEvent checks the last event in ledger order, including non-status-changing events.
func TestJudgeSharedLastEvent(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	created := f.in.Events[unit][0].ID
	replan := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Note: "plan"})
	if judgeSharedRecorded(t, f, unit, replan).ChangesStatus {
		t.Errorf("replanned marked as changing status")
	}
	x := newJudgeIndex(f.in)
	if got := x.lastEvent(unit); got != replan {
		t.Errorf("lastEvent(unit) = %d, want %d", got, replan)
	}
	if created != 1 {
		t.Errorf("created event ID = %d, want 1", created)
	}
	if got := x.lastEvent(999); got != 0 {
		t.Errorf("lastEvent(999) = %d, want 0", got)
	}

	manual := newJudgeIndex(judgeInput{
		Items: []ledger.Item{{ID: 5}},
		Events: map[ledger.ItemID][]ledger.EventRecord{
			5: {
				{ID: 10, At: judgeSharedNow().Add(time.Hour)},
				{ID: 3, At: judgeSharedNow()},
			},
		},
	})
	if got := manual.lastEvent(5); got != 3 {
		t.Errorf("lastEvent(5) = %d, want 3 from ledger order", got)
	}
	manualEmpty := newJudgeIndex(judgeInput{Items: []ledger.Item{{ID: 6}}})
	if got := manualEmpty.lastEvent(6); got != 0 {
		t.Errorf("lastEvent(6) = %d, want 0", got)
	}
}

// TestJudgeSharedUnitsEndedAt checks the children-ended start time and when it is unavailable.
func TestJudgeSharedUnitsEndedAt(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	f := newJudgeFixture(now)
	task := f.item(ledger.KindTask, 0, 44, "task")
	if _, ok := newJudgeIndex(f.in).unitsEndedAt(task); ok {
		t.Errorf("task with no units has unitsEndedAt")
	}
	u1 := f.item(ledger.KindUnit, task, 45, "u1")
	u2 := f.item(ledger.KindUnit, task, 46, "u2")
	if _, ok := newJudgeIndex(f.in).unitsEndedAt(task); ok {
		t.Errorf("task with unfinished units has unitsEndedAt")
	}

	f.advance(time.Minute)
	f.record(u1, ledger.EventRecord{Event: ledger.EventStarted})
	f.record(u2, ledger.EventRecord{Event: ledger.EventStarted})
	f.advance(2 * time.Minute)
	u1End := f.in.Now
	f.record(u1, ledger.EventRecord{Event: ledger.EventCompleted})
	if _, ok := newJudgeIndex(f.in).unitsEndedAt(task); ok {
		t.Errorf("task with one unfinished unit has unitsEndedAt")
	}
	f.advance(2 * time.Minute)
	u2End := f.in.Now
	f.record(u2, ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "stop"})
	got, ok := newJudgeIndex(f.in).unitsEndedAt(task)
	if !ok || !got.Equal(u2End) {
		t.Errorf("unitsEndedAt(task) = %v, %v, want %v, true", got, ok, u2End)
	}
	if !u2End.After(u1End) {
		t.Fatalf("test setup: u2 end %v not after u1 end %v", u2End, u1End)
	}

	f.advance(time.Minute)
	taskEnd := f.in.Now
	f.record(task, ledger.EventRecord{Event: ledger.EventCompleted})
	got, ok = newJudgeIndex(f.in).unitsEndedAt(task)
	if !ok || !got.Equal(u2End) {
		t.Errorf("ended task unitsEndedAt(task) = %v, %v, want %v, true", got, ok, u2End)
	}
	f.advance(time.Minute)
	reopenedAt := f.in.Now
	f.record(task, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
	got, ok = newJudgeIndex(f.in).unitsEndedAt(task)
	if !ok || !got.Equal(reopenedAt) {
		t.Errorf("reopened task unitsEndedAt(task) = %v, %v, want %v, true", got, ok, reopenedAt)
	}
	if !reopenedAt.After(taskEnd) {
		t.Fatalf("test setup: reopen %v not after end %v", reopenedAt, taskEnd)
	}

	f.advance(time.Minute)
	f.record(u1, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
	if _, hasEnd := newJudgeIndex(f.in).unitsEndedAt(task); hasEnd {
		t.Errorf("task with a reopened unit has unitsEndedAt")
	}

	g := newJudgeFixture(now)
	task2 := g.item(ledger.KindTask, 0, 50, "task2")
	w1 := g.item(ledger.KindUnit, task2, 51, "w1")
	w2 := g.item(ledger.KindUnit, task2, 52, "w2")
	g.advance(time.Minute)
	g.record(w1, ledger.EventRecord{Event: ledger.EventStarted})
	g.record(w2, ledger.EventRecord{Event: ledger.EventStarted})
	g.advance(time.Minute)
	g.record(task2, ledger.EventRecord{Event: ledger.EventReopened, Note: "early"})
	g.advance(time.Minute)
	g.record(w1, ledger.EventRecord{Event: ledger.EventCompleted})
	g.advance(time.Minute)
	lastEnd := g.in.Now
	g.record(w2, ledger.EventRecord{Event: ledger.EventCompleted})
	got, ok = newJudgeIndex(g.in).unitsEndedAt(task2)
	if !ok || !got.Equal(lastEnd) {
		t.Errorf("early reopen unitsEndedAt(task2) = %v, %v, want %v, true", got, ok, lastEnd)
	}
}

// TestJudgeSharedUnitsEndedAtLastChild checks that the latest unit end is used, not the last child's.
func TestJudgeSharedUnitsEndedAtLastChild(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	task := f.item(ledger.KindTask, 0, 50, "task")
	first := f.item(ledger.KindUnit, task, 51, "first")
	second := f.item(ledger.KindUnit, task, 52, "second")
	f.advance(time.Minute)
	f.record(first, ledger.EventRecord{Event: ledger.EventStarted})
	f.record(second, ledger.EventRecord{Event: ledger.EventStarted})
	f.advance(time.Minute)
	f.record(second, ledger.EventRecord{Event: ledger.EventCompleted})
	f.advance(time.Minute)
	want := f.in.Now
	f.record(first, ledger.EventRecord{Event: ledger.EventCompleted})
	got, ok := newJudgeIndex(f.in).unitsEndedAt(task)
	if !ok || !got.Equal(want) {
		t.Errorf("unitsEndedAt(task) = %v, %v, want %v, true", got, ok, want)
	}
}

// TestJudgeSharedReadable checks the three unreadable-source rules and the recovery boundary.
func TestJudgeSharedReadable(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	f := newJudgeFixture(now)
	x := newJudgeIndex(f.in)
	for _, s := range []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone} {
		if !x.readable(s) {
			t.Errorf("readable(%s) = false with fresh fixture", s)
		}
	}

	f.in.Outages = []external.Outage{{Source: external.SourceGitHub, From: now.Add(-time.Minute)}}
	x = newJudgeIndex(f.in)
	if x.readable(external.SourceGitHub) {
		t.Errorf("readable(github) = true during an ongoing outage")
	}
	if !x.readable(external.SourceRemote) || !x.readable(external.SourceClone) {
		t.Errorf("outage of github affects other sources")
	}
	f.in.Outages = []external.Outage{{Source: external.SourceGitHub, From: now.Add(-time.Minute), To: now.Add(-time.Second)}}
	if !newJudgeIndex(f.in).readable(external.SourceGitHub) {
		t.Errorf("readable(github) = false after outage recovery")
	}

	f.in.Outages = nil
	f.in.Facts.ReadAt[external.SourceRemote] = time.Time{}
	x = newJudgeIndex(f.in)
	if x.readable(external.SourceRemote) {
		t.Errorf("readable(remote) = true when never read")
	}
	delete(f.in.Facts.ReadAt, external.SourceClone)
	x = newJudgeIndex(f.in)
	if x.readable(external.SourceClone) {
		t.Errorf("readable(clone) = true when ReadAt is missing")
	}
	if !x.readable(external.SourceGitHub) {
		t.Errorf("readable(github) affected by other source missing")
	}

	g := newJudgeFixture(now)
	recovered := now.Add(-3 * time.Minute)
	g.in.Gaps = []ledger.Span{{From: now.Add(-10 * time.Minute), To: recovered}}
	g.in.Facts.ReadAt[external.SourceClone] = recovered
	if !newJudgeIndex(g.in).readable(external.SourceClone) {
		t.Errorf("readable(clone) = false when ReadAt equals recovery time")
	}
	g.in.Facts.ReadAt[external.SourceClone] = recovered.Add(-time.Nanosecond)
	if newJudgeIndex(g.in).readable(external.SourceClone) {
		t.Errorf("readable(clone) = true when ReadAt is earlier than recovery time")
	}
	if !newJudgeIndex(g.in).readable(external.SourceGitHub) {
		t.Errorf("readable(github) false for another source's stale read")
	}

	h := newJudgeFixture(now)
	latestEnd := now.Add(-time.Minute)
	h.in.Gaps = []ledger.Span{
		{From: now.Add(-4 * time.Minute), To: latestEnd},
		{From: now.Add(-20 * time.Minute), To: now.Add(-5 * time.Minute)},
	}
	h.in.Facts.ReadAt[external.SourceRemote] = latestEnd.Add(-time.Second)
	if newJudgeIndex(h.in).readable(external.SourceRemote) {
		t.Errorf("readable(remote) = true before the latest gap end")
	}
	h.in.Facts.ReadAt[external.SourceRemote] = latestEnd
	if !newJudgeIndex(h.in).readable(external.SourceRemote) {
		t.Errorf("readable(remote) = false at the latest gap end")
	}

	future := newJudgeFixture(now)
	future.in.Gaps = []ledger.Span{{From: now.Add(time.Minute), To: now.Add(2 * time.Minute)}}
	if !newJudgeIndex(future.in).readable(external.SourceGitHub) {
		t.Errorf("future gap made source unreadable now")
	}
	starting := newJudgeFixture(now)
	starting.in.Gaps = []ledger.Span{{From: now, To: now.Add(8 * time.Hour)}}
	starting.in.Facts.ReadAt[external.SourceGitHub] = now.Add(-30 * time.Second)
	if !newJudgeIndex(starting.in).readable(external.SourceGitHub) {
		t.Errorf("readable(github) = false for a gap starting at now")
	}
	spanningGap := newJudgeFixture(now)
	spanningGap.in.Gaps = []ledger.Span{{From: now.Add(-time.Minute), To: now.Add(time.Minute)}}
	if !newJudgeIndex(spanningGap.in).readable(external.SourceGitHub) {
		t.Errorf("readable(github) = false during a gap extending past now")
	}
	startingOutages := newJudgeFixture(now)
	startingOutages.in.Outages = []external.Outage{
		{Source: external.SourceGitHub, From: now},
		{Source: external.SourceRemote, From: now.Add(time.Minute)},
	}
	x = newJudgeIndex(startingOutages.in)
	if !x.readable(external.SourceGitHub) || !x.readable(external.SourceRemote) {
		t.Errorf("outage starting at or after now made source unreadable")
	}
	spanningOutage := newJudgeFixture(now)
	spanningOutage.in.Outages = []external.Outage{
		{Source: external.SourceGitHub, From: now.Add(-time.Minute), To: now.Add(time.Minute)},
	}
	if newJudgeIndex(spanningOutage.in).readable(external.SourceGitHub) {
		t.Errorf("readable(github) = true during an outage extending past now")
	}
	ongoing := newJudgeFixture(now)
	ongoing.in.Gaps = []ledger.Span{{From: now.Add(-time.Minute)}}
	ongoing.in.Facts.ReadAt[external.SourceGitHub] = now
	if !newJudgeIndex(ongoing.in).readable(external.SourceGitHub) {
		t.Errorf("readable(github) = false when ReadAt equals clamped ongoing gap end")
	}
	ongoing.in.Facts.ReadAt[external.SourceGitHub] = now.Add(-time.Second)
	if newJudgeIndex(ongoing.in).readable(external.SourceGitHub) {
		t.Errorf("readable(github) = true during an ongoing gap")
	}
}

// TestJudgeSharedDescribe checks item descriptions for own and other projects with and without issues.
func TestJudgeSharedDescribe(t *testing.T) {
	t.Parallel()
	f := newJudgeFixture(judgeSharedNow())
	task := f.item(ledger.KindTask, 0, 44, "Task title")
	unit := f.item(ledger.KindUnit, task, 45, "Validate new config item")
	noIssue := f.item(ledger.KindUnit, task, 0, "Unit without issue")
	f.in.Others[100] = ledger.Item{ID: 100, Project: 2, Kind: ledger.KindUnit, Issue: 7, Title: "External unit"}
	f.in.Others[101] = ledger.Item{ID: 101, Project: 2, Kind: ledger.KindTask, Title: "External task"}
	f.in.Others[13] = ledger.Item{ID: 13, Project: 3, Kind: ledger.KindWorkItem, Title: "Clean up interfaces"}
	f.in.Others[102] = ledger.Item{ID: 102, Project: 4, Kind: ledger.KindUnit, Issue: 3, Title: "Nameless project unit"}
	f.in.Others[103] = ledger.Item{ID: 103, Project: 2, Kind: ledger.KindUnit, Issue: 8}
	f.in.Names[2] = "other/repo"
	f.in.Names[3] = "example/lib"
	x := newJudgeIndex(f.in)

	cases := []struct {
		id   ledger.ItemID
		want string
	}{
		{task, "Task example/app#44 (Task title)"},
		{unit, "Unit example/app#45 (Validate new config item)"},
		{noIssue, fmt.Sprintf("Unit %d (Unit without issue)", noIssue)},
		{100, "Unit other/repo#7 (External unit)"},
		{102, "Unit #3 (Nameless project unit)"},
		{103, "Unit other/repo#8"},
		{101, "Task 101 (other/repo External task)"},
		{13, "Work item 13 (example/lib Clean up interfaces)"},
		{999, ""},
	}
	for _, tc := range cases {
		if got := x.describe(tc.id); got != tc.want {
			t.Errorf("describe(%d) = %q, want %q", tc.id, got, tc.want)
		}
	}
}

// TestJudgeSharedFixture checks fixture fields through a create-to-reopen walk with an assignee change and replan.
func TestJudgeSharedFixture(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	if !f.in.Now.Equal(now) {
		t.Errorf("Now = %v, want %v", f.in.Now, now)
	}
	if f.in.Project.Name != "example/app" || f.in.Project.Target != "main" {
		t.Errorf("Project = %+v, want example/app target main", f.in.Project)
	}
	if f.in.Rules != nil {
		t.Errorf("Rules = %+v, want nil", f.in.Rules)
	}
	for _, s := range []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone} {
		if got := f.in.Facts.ReadAt[s]; !got.Equal(now) {
			t.Errorf("ReadAt[%s] = %v, want %v", s, got, now)
		}
	}

	task := f.item(ledger.KindTask, 0, 44, "Validate new config item")
	if task != 1 {
		t.Errorf("first item ID = %d, want 1", task)
	}
	ti := judgeSharedItem(t, newJudgeIndex(f.in), task)
	if ti.Kind != ledger.KindTask || ti.Parent != 0 || ti.Project != f.in.Project.ID ||
		ti.Issue != 44 || ti.Title != "Validate new config item" {
		t.Errorf("task item = %+v", ti)
	}
	if ti.Status != ledger.EventCreated || !ti.StatusAt.Equal(now) || !ti.StepStartedAt.Equal(now) ||
		ti.Ended || !ti.EndedAt.IsZero() || ti.Dispatched || ti.Branch != "" {
		t.Errorf("task fields after create = %+v", ti)
	}
	evs := f.in.Events[task]
	if len(evs) != 1 || evs[0].ID != 1 || evs[0].Item != task || !evs[0].At.Equal(now) ||
		evs[0].Event != ledger.EventCreated || !evs[0].ChangesStatus {
		t.Errorf("task events after create = %+v", evs)
	}

	f.advance(5 * time.Minute)
	for _, s := range []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone} {
		if got := f.in.Facts.ReadAt[s]; !got.Equal(f.in.Now) {
			t.Errorf("ReadAt[%s] after advance = %v, want %v", s, got, f.in.Now)
		}
	}
	unit := f.item(ledger.KindUnit, task, 45, "Implement config validation")
	if unit != 2 {
		t.Errorf("second item ID = %d, want 2", unit)
	}

	f.advance(time.Minute)
	tDispatch1 := f.in.Now
	eDispatch1 := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 101})
	if eDispatch1 != 3 {
		t.Errorf("first dispatch event ID = %d, want 3", eDispatch1)
	}
	ui := judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventDispatched || !ui.StatusAt.Equal(tDispatch1) ||
		!ui.StepStartedAt.Equal(tDispatch1) || !ui.Dispatched || ui.Assignee != 101 ||
		ui.Ended || !ui.EndedAt.IsZero() || ui.Branch != "" {
		t.Errorf("unit fields after dispatch = %+v", ui)
	}
	if ev := judgeSharedRecorded(t, f, unit, eDispatch1); !ev.ChangesStatus || ev.Item != unit {
		t.Errorf("dispatch event = %+v, want status-changing on unit", ev)
	}

	f.advance(2 * time.Minute)
	tStart1 := f.in.Now
	eStart1 := f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventStarted || !ui.StatusAt.Equal(tStart1) || !ui.StepStartedAt.Equal(tStart1) ||
		ui.Branch != "feature/x" || !ui.Dispatched {
		t.Errorf("unit fields after started = %+v", ui)
	}
	if len(f.in.Branches) != 1 {
		t.Fatalf("Branches = %+v, want 1 entry", f.in.Branches)
	}
	wantBranch := ledger.RegisteredBranch{Item: unit, Event: eStart1, Branch: "feature/x", Use: ledger.UseWork}
	if f.in.Branches[0] != wantBranch {
		t.Errorf("Branches[0] = %+v, want %+v", f.in.Branches[0], wantBranch)
	}

	f.advance(3 * time.Minute)
	tReplan := f.in.Now
	eReplan := f.record(unit, ledger.EventRecord{Event: ledger.EventReplanned, Note: "plan change"})
	if ev := judgeSharedRecorded(t, f, unit, eReplan); ev.ChangesStatus || !ev.At.Equal(tReplan) {
		t.Errorf("replanned event = %+v, want non-status-changing at %v", ev, tReplan)
	}
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventStarted || !ui.StatusAt.Equal(tStart1) || !ui.StepStartedAt.Equal(tStart1) ||
		ui.Branch != "feature/x" {
		t.Errorf("unit fields after replanned = %+v", ui)
	}
	if got := newJudgeIndex(f.in).lastEvent(unit); got != eReplan {
		t.Errorf("lastEvent(unit) after replanned = %d, want %d", got, eReplan)
	}

	f.advance(time.Minute)
	tDispatch2 := f.in.Now
	eDispatch2 := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 102})
	if ev := judgeSharedRecorded(t, f, unit, eDispatch2); ev.ChangesStatus {
		t.Errorf("second dispatch marked status-changing")
	}
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventStarted || !ui.StatusAt.Equal(tStart1) || !ui.StepStartedAt.Equal(tDispatch2) ||
		!ui.Dispatched || ui.Assignee != 102 {
		t.Errorf("unit fields after assignee change = %+v", ui)
	}

	f.advance(2 * time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "1111111111111111111111111111111111111111"})
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventSubmitted || !ui.StatusAt.Equal(f.in.Now) || !ui.StepStartedAt.Equal(f.in.Now) ||
		!ui.Dispatched {
		t.Errorf("unit fields after submitted = %+v", ui)
	}

	f.advance(2 * time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventReturned, Note: "fix"})
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventReturned || !ui.StatusAt.Equal(f.in.Now) || !ui.StepStartedAt.Equal(f.in.Now) {
		t.Errorf("unit fields after returned = %+v", ui)
	}

	f.advance(time.Minute)
	eStart2 := f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/y"})
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventStarted || !ui.StatusAt.Equal(f.in.Now) || !ui.StepStartedAt.Equal(f.in.Now) ||
		ui.Branch != "feature/y" {
		t.Errorf("unit fields after second started = %+v", ui)
	}
	if len(f.in.Branches) != 2 {
		t.Fatalf("Branches = %+v, want 2 entries", f.in.Branches)
	}
	wantSecond := ledger.RegisteredBranch{Item: unit, Event: eStart2, Branch: "feature/y", Use: ledger.UseWork}
	if f.in.Branches[1] != wantSecond {
		t.Errorf("Branches[1] = %+v, want %+v", f.in.Branches[1], wantSecond)
	}

	f.advance(time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, Commit: "1111111111111111111111111111111111111111"})
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventApproved || !ui.StatusAt.Equal(f.in.Now) || !ui.StepStartedAt.Equal(f.in.Now) {
		t.Errorf("unit fields after approved = %+v", ui)
	}

	f.advance(time.Minute)
	eBoard := f.record(unit, ledger.EventRecord{
		Event:  ledger.EventBoarded,
		Branch: "feature/y",
		Commit: "2222222222222222222222222222222222222222",
		Base:   "1111111111111111111111111111111111111111",
	})
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventBoarded || !ui.StatusAt.Equal(f.in.Now) || !ui.StepStartedAt.Equal(f.in.Now) ||
		ui.Branch != "feature/y" {
		t.Errorf("unit fields after boarded = %+v", ui)
	}
	if len(f.in.Branches) != 3 {
		t.Fatalf("Branches = %+v, want 3 entries", f.in.Branches)
	}
	wantSegment := ledger.RegisteredBranch{Item: unit, Event: eBoard, Branch: "feature/y", Use: ledger.UseSegment}
	if f.in.Branches[2] != wantSegment {
		t.Errorf("Branches[2] = %+v, want %+v", f.in.Branches[2], wantSegment)
	}

	f.advance(time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventLanded, Commit: "2222222222222222222222222222222222222222"})
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventLanded || !ui.StatusAt.Equal(f.in.Now) || !ui.StepStartedAt.Equal(f.in.Now) ||
		!ui.Ended || !ui.EndedAt.Equal(ui.StatusAt) || !ui.Dispatched || ui.Branch != "feature/y" {
		t.Errorf("unit fields after landed = %+v", ui)
	}

	f.advance(time.Minute)
	tReopen := f.in.Now
	f.record(unit, ledger.EventRecord{Event: ledger.EventReopened, Note: "rework"})
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventReopened || !ui.StatusAt.Equal(tReopen) || !ui.StepStartedAt.Equal(tReopen) ||
		ui.Ended || !ui.EndedAt.IsZero() || ui.Dispatched || ui.Branch != "feature/y" || ui.Assignee != 102 {
		t.Errorf("unit fields after reopened = %+v", ui)
	}
	if len(f.in.Branches) != 3 {
		t.Errorf("Branches after reopened = %+v, want unchanged 3 entries", f.in.Branches)
	}

	unitEvents := f.in.Events[unit]
	if len(unitEvents) != 12 {
		t.Fatalf("unit events = %d, want 12", len(unitEvents))
	}
	for i, ev := range unitEvents {
		if ev.Item != unit {
			t.Errorf("unit event %d Item = %d, want %d", i, ev.Item, unit)
		}
		if i > 0 && ev.ID != unitEvents[i-1].ID+1 {
			t.Errorf("unit event %d ID = %d, previous %d", i, ev.ID, unitEvents[i-1].ID)
		}
		if ev.At.IsZero() {
			t.Errorf("unit event %d has zero At", i)
		}
	}
	last := newJudgeIndex(f.in).lastEvent(unit)
	if last != unitEvents[len(unitEvents)-1].ID {
		t.Errorf("lastEvent(unit) = %d, want %d", last, unitEvents[len(unitEvents)-1].ID)
	}
}

// TestJudgeSharedFixtureWorkItem checks that a work item follows its unit's dispatch and end fields.
func TestJudgeSharedFixtureWorkItem(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	task := f.item(ledger.KindTask, 0, 44, "task")
	unit := f.item(ledger.KindUnit, task, 45, "unit")
	wi := f.item(ledger.KindWorkItem, unit, 0, "wi")

	wiItem := judgeSharedItem(t, newJudgeIndex(f.in), wi)
	if wiItem.Dispatched || wiItem.Assignee != 0 || !wiItem.StepStartedAt.Equal(now) {
		t.Errorf("work item initial fields = %+v", wiItem)
	}

	f.advance(time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 101})
	wiItem = judgeSharedItem(t, newJudgeIndex(f.in), wi)
	if !wiItem.Dispatched || wiItem.Assignee != 101 || !wiItem.StepStartedAt.Equal(now) {
		t.Errorf("work item after first unit dispatch = %+v", wiItem)
	}

	f.advance(time.Minute)
	tSecond := f.in.Now
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 102})
	wiItem = judgeSharedItem(t, newJudgeIndex(f.in), wi)
	if !wiItem.Dispatched || wiItem.Assignee != 102 || !wiItem.StepStartedAt.Equal(tSecond) {
		t.Errorf("work item after unit assignee change = %+v", wiItem)
	}

	f.advance(time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
	wiItem = judgeSharedItem(t, newJudgeIndex(f.in), wi)
	if wiItem.Dispatched || wiItem.Assignee != 102 {
		t.Errorf("work item after unit reopened = %+v", wiItem)
	}
}

// TestJudgeSharedFixtureRecompute checks that a backfill recomputes status flags, items and work items.
func TestJudgeSharedFixtureRecompute(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	task := f.item(ledger.KindTask, 0, 44, "task")
	unit := f.item(ledger.KindUnit, task, 45, "unit")
	wi := f.item(ledger.KindWorkItem, unit, 0, "wi")

	f.advance(time.Minute)
	tDispatch1 := f.in.Now
	eDispatch1 := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 101})
	f.advance(time.Minute)
	tStarted := f.in.Now
	f.record(unit, ledger.EventRecord{Event: ledger.EventStarted, Branch: "feature/x"})
	f.advance(time.Minute)
	tCompleted := f.in.Now
	f.record(unit, ledger.EventRecord{Event: ledger.EventCompleted})
	f.advance(time.Minute)
	eDispatch2 := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 102})

	ui := judgeSharedItem(t, newJudgeIndex(f.in), unit)
	wiItem := judgeSharedItem(t, newJudgeIndex(f.in), wi)
	if ui.StepStartedAt.Equal(tStarted) || ui.Assignee != 102 || wiItem.StepStartedAt.Equal(tStarted) || wiItem.Assignee != 102 {
		t.Fatalf("test setup: before backfill unit=%+v work=%+v", ui, wiItem)
	}

	moveBefore := func(evs []ledger.EventRecord, id, before ledger.EventID) []ledger.EventRecord {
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

	f.in.Events[unit] = moveBefore(f.in.Events[unit], eDispatch2, eDispatch1)
	f.recompute()
	if ev := judgeSharedRecorded(t, f, unit, eDispatch2); !ev.ChangesStatus {
		t.Errorf("backfilled dispatch = %+v, want status-changing", ev)
	}
	if ev := judgeSharedRecorded(t, f, unit, eDispatch1); ev.ChangesStatus {
		t.Errorf("later dispatch = %+v, want non-status-changing", ev)
	}
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventCompleted || !ui.StatusAt.Equal(tCompleted) || !ui.Ended || !ui.EndedAt.Equal(tCompleted) ||
		!ui.StepStartedAt.Equal(tCompleted) || !ui.Dispatched || ui.Assignee != 101 || ui.Branch != "feature/x" {
		t.Errorf("unit fields after dispatch backfill = %+v", ui)
	}
	wiItem = judgeSharedItem(t, newJudgeIndex(f.in), wi)
	if wiItem.Status != ledger.EventCreated || !wiItem.StatusAt.Equal(now) || wiItem.Ended ||
		!wiItem.Dispatched || wiItem.Assignee != 101 || !wiItem.StepStartedAt.Equal(tDispatch1) {
		t.Errorf("work item fields after dispatch backfill = %+v", wiItem)
	}

	f.advance(time.Minute)
	tReopened := f.in.Now
	eReopen := f.record(unit, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
	f.in.Events[unit] = moveBefore(f.in.Events[unit], eReopen, 6)
	f.recompute()
	ui = judgeSharedItem(t, newJudgeIndex(f.in), unit)
	if ui.Status != ledger.EventCompleted || !ui.StatusAt.Equal(tCompleted) || !ui.Ended || !ui.EndedAt.Equal(tCompleted) ||
		!ui.StepStartedAt.Equal(tCompleted) || ui.Dispatched || ui.Assignee != 101 || ui.Branch != "feature/x" {
		t.Errorf("unit fields after reopened backfill = %+v", ui)
	}
	wiItem = judgeSharedItem(t, newJudgeIndex(f.in), wi)
	if wiItem.Dispatched || wiItem.Assignee != 101 || !wiItem.StepStartedAt.Equal(tDispatch1) {
		t.Errorf("work item fields after reopened backfill = %+v", wiItem)
	}
	if tReopened.Equal(tCompleted) {
		t.Fatalf("test setup: reopen %v equals completion %v", tReopened, tCompleted)
	}
}

// TestJudgeSharedFixtureAllocation checks given IDs and times are kept and automatic IDs skip them.
func TestJudgeSharedFixtureAllocation(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 45, "unit")
	givenAt := now.Add(-time.Hour)
	id := f.record(unit, ledger.EventRecord{ID: 50, At: givenAt, Event: ledger.EventStarted})
	if id != 50 {
		t.Errorf("explicit event ID = %d, want 50", id)
	}
	ev := judgeSharedRecorded(t, f, unit, 50)
	if !ev.At.Equal(givenAt) {
		t.Errorf("explicit At = %v, want %v", ev.At, givenAt)
	}
	next := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: "abc"})
	if next != 51 {
		t.Errorf("next automatic event ID = %d, want 51", next)
	}
}

func judgeSharedRecorded(t *testing.T, f *judgeFixture, id ledger.ItemID, eventID ledger.EventID) ledger.EventRecord {
	t.Helper()
	for _, e := range f.in.Events[id] {
		if e.ID == eventID {
			return e
		}
	}
	t.Fatalf("event %d not found on item %d", eventID, id)
	return ledger.EventRecord{}
}
