package ledger

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

func statusTestTime(minute int) time.Time {
	return time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

func statusTestItem(id ItemID, kind Kind, events ...bookEvent) bookItem {
	return bookItem{ID: id, Kind: kind, Events: events}
}

func statusTestBook(items ...bookItem) book {
	m := make(map[ItemID]bookItem, len(items))
	for _, item := range items {
		m[item.ID] = item
	}
	return book{Items: m}
}

func statusTestCheckStatus(t *testing.T, got derived, want Event, wantAt time.Time) {
	t.Helper()
	if got.Status != want {
		t.Errorf("Status = %q, want %q", got.Status, want)
	}
	if !got.StatusAt.Equal(wantAt) {
		t.Errorf("StatusAt = %v, want %v", got.StatusAt, wantAt)
	}
}

func statusTestExpectPanicContaining(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("no panic, want panic containing %q", want)
		}
		if text := fmt.Sprint(r); !strings.Contains(text, want) {
			t.Fatalf("panic = %q, want containing %q", text, want)
		}
	}()
	fn()
}

// TestDeriveStatusWalkthrough checks every row of the ledger walkthrough table.
func TestDeriveStatusWalkthrough(t *testing.T) {
	t1, t2, t3, t4 := statusTestTime(1), statusTestTime(2), statusTestTime(3), statusTestTime(4)
	t5, t6, t7, t8 := statusTestTime(5), statusTestTime(6), statusTestTime(7), statusTestTime(8)
	t9, t10, t11 := statusTestTime(9), statusTestTime(10), statusTestTime(11)
	eng1, eng2 := session.SessionID(11), session.SessionID(12)

	unit11 := bookItem{
		ID:   11,
		Kind: KindUnit,
		Events: []bookEvent{
			{ID: 101, At: t1, Event: EventCreated},
			{ID: 102, At: t2, Event: EventDispatched, Assignee: eng1},
			{ID: 103, At: t3, Event: EventStarted, Branch: "feat/11"},
			{ID: 104, At: t5, Event: EventApproved},
			{ID: 105, At: t6, Event: EventBoarded, Branch: "segment/11", Commit: "B1"},
		},
	}
	baseEvents := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t2, Event: EventDispatched, Assignee: eng1},
		{ID: 3, At: t3, Event: EventStarted, Branch: "feat/12"},
		{ID: 4, At: t4, Event: EventSubmitted, Commit: "C1"},
		{ID: 5, At: t5, Event: EventReturned, Note: "fix"},
		{ID: 6, At: t6, Event: EventStarted, Branch: "feat/12"},
		{ID: 7, At: t7, Event: EventApproved, Commit: "C2"},
	}
	deps := []bookDep{{Waiter: 12, On: 11, Until: EventLanded, Blocks: StepBoard, Reason: "wait"}}
	bookFor := func(events []bookEvent) book {
		unit12 := statusTestItem(12, KindUnit, events...)
		b := statusTestBook(unit11, unit12)
		b.Deps = deps
		return b
	}

	got := derive(bookFor(baseEvents), 12)
	statusTestCheckStatus(t, got, EventApproved, t7)
	if got.Ended || !got.EndedAt.IsZero() {
		t.Errorf("Ended = %v, EndedAt = %v, want not ended", got.Ended, got.EndedAt)
	}
	if !got.Dispatched || got.Assignee != eng1 {
		t.Errorf("Dispatched = %v, Assignee = %d, want true, %d", got.Dispatched, got.Assignee, eng1)
	}
	if got.Branch != "feat/12" {
		t.Errorf("Branch = %q, want %q", got.Branch, "feat/12")
	}
	if !got.StepStartedAt.Equal(t7) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t7)
	}

	backfilled := append([]bookEvent(nil), baseEvents[:6]...)
	backfilled = append(backfilled,
		bookEvent{ID: 8, At: t8, Event: EventSubmitted, Commit: "C2", Backfilled: true},
		baseEvents[6],
	)
	got = derive(bookFor(backfilled), 12)
	statusTestCheckStatus(t, got, EventApproved, t7)
	if !got.StepStartedAt.Equal(t7) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t7)
	}
	flags := statusEvents(backfilled)
	if len(flags) != len(backfilled) || !flags[6] || !flags[7] {
		t.Errorf("statusEvents = %v, want backfilled and approval to change status", flags)
	}

	reassigned := append(append([]bookEvent(nil), backfilled...),
		bookEvent{ID: 9, At: t9, Event: EventDispatched, Assignee: eng2},
	)
	got = derive(bookFor(reassigned), 12)
	statusTestCheckStatus(t, got, EventApproved, t7)
	if !got.Dispatched || got.Assignee != eng2 {
		t.Errorf("Dispatched = %v, Assignee = %d, want true, %d", got.Dispatched, got.Assignee, eng2)
	}
	if !got.StepStartedAt.Equal(t9) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t9)
	}

	unit11Landed := unit11
	unit11Landed.Events = append(append([]bookEvent(nil), unit11.Events...),
		bookEvent{ID: 106, At: t10, Event: EventLanded, Commit: "B1"},
	)
	b4 := statusTestBook(unit11Landed, statusTestItem(12, KindUnit, reassigned...))
	b4.Deps = deps
	got = derive(b4, 12)
	statusTestCheckStatus(t, got, EventApproved, t7)
	if !got.StepStartedAt.Equal(t9) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t9)
	}

	boarded := append(append([]bookEvent(nil), reassigned...),
		bookEvent{ID: 10, At: t10, Event: EventBoarded, Branch: "segment/S1", Commit: "S1"},
	)
	b5 := statusTestBook(unit11Landed, statusTestItem(12, KindUnit, boarded...))
	b5.Deps = deps
	got = derive(b5, 12)
	statusTestCheckStatus(t, got, EventBoarded, t10)
	if got.Branch != "feat/12" {
		t.Errorf("Branch = %q, want %q after boarding", got.Branch, "feat/12")
	}
	if !got.StepStartedAt.Equal(t10) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t10)
	}

	again := derive(b5, 12)
	if !reflect.DeepEqual(again, got) {
		t.Errorf("retried derive = %+v, want %+v", again, got)
	}

	landed := append(append([]bookEvent(nil), boarded...),
		bookEvent{ID: 11, At: t11, Event: EventLanded, Commit: "S1"},
	)
	b7 := statusTestBook(unit11Landed, statusTestItem(12, KindUnit, landed...))
	b7.Deps = deps
	got = derive(b7, 12)
	statusTestCheckStatus(t, got, EventLanded, t11)
	if !got.Ended || !got.EndedAt.Equal(t11) {
		t.Errorf("Ended = %v, EndedAt = %v, want true, %v", got.Ended, got.EndedAt, t11)
	}
	if !got.StepStartedAt.Equal(t11) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t11)
	}
	if got.Assignee != eng2 || !got.Dispatched {
		t.Errorf("Assignee = %d, Dispatched = %v, want %d, true", got.Assignee, got.Dispatched, eng2)
	}
}

// TestDeriveStatusRequirement018 checks that dispatch, start, and submission statuses are returned in sequence.
func TestDeriveStatusRequirement018(t *testing.T) {
	t1, t2, t3, t4 := statusTestTime(1), statusTestTime(2), statusTestTime(3), statusTestTime(4)
	created := bookEvent{ID: 1, At: t1, Event: EventCreated}
	dispatched := bookEvent{ID: 2, At: t2, Event: EventDispatched, Assignee: 9}
	started := bookEvent{ID: 3, At: t3, Event: EventStarted}
	submitted := bookEvent{ID: 4, At: t4, Event: EventSubmitted, Commit: "c1"}

	cases := []struct {
		name   string
		events []bookEvent
		want   Event
		at     time.Time
		label  string
	}{
		{"dispatched", []bookEvent{created, dispatched}, EventDispatched, t2, "Dispatched"},
		{"started", []bookEvent{created, dispatched, started}, EventStarted, t3, "In progress"},
		{"submitted", []bookEvent{created, dispatched, started, submitted}, EventSubmitted, t4, "Submitted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := derive(statusTestBook(statusTestItem(1, KindUnit, tc.events...)), 1)
			statusTestCheckStatus(t, got, tc.want, tc.at)
			if label := got.Status.Label(); label != tc.label {
				t.Errorf("Status.Label() = %q, want %q", label, tc.label)
			}
		})
	}
}

// TestDeriveStatusRequirement019 checks that replanning and repeated dispatch do not change status.
func TestDeriveStatusRequirement019(t *testing.T) {
	t1, t2, t3, t4, t5, t6, t7 := statusTestTime(1), statusTestTime(2), statusTestTime(3),
		statusTestTime(4), statusTestTime(5), statusTestTime(6), statusTestTime(7)
	eng1, eng2 := session.SessionID(21), session.SessionID(22)
	events := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t2, Event: EventDispatched, Assignee: eng1},
		{ID: 3, At: t3, Event: EventStarted},
		{ID: 4, At: t4, Event: EventApproved},
		{ID: 5, At: t5, Event: EventBoarded, Branch: "seg", Commit: "a1"},
	}
	got := derive(statusTestBook(statusTestItem(1, KindUnit, events...)), 1)
	statusTestCheckStatus(t, got, EventBoarded, t5)

	replanned := append(append([]bookEvent(nil), events...),
		bookEvent{ID: 6, At: t6, Event: EventReplanned, Note: "plan"},
	)
	got = derive(statusTestBook(statusTestItem(1, KindUnit, replanned...)), 1)
	statusTestCheckStatus(t, got, EventBoarded, t5)
	if got.Status.Label() != "Boarded" {
		t.Errorf("Status.Label() = %q, want %q", got.Status.Label(), "Boarded")
	}

	redispatch := append(append([]bookEvent(nil), replanned...),
		bookEvent{ID: 7, At: t7, Event: EventDispatched, Assignee: eng2},
	)
	got = derive(statusTestBook(statusTestItem(1, KindUnit, redispatch...)), 1)
	statusTestCheckStatus(t, got, EventBoarded, t5)
	if got.Status.Label() != "Boarded" {
		t.Errorf("Status.Label() = %q, want %q", got.Status.Label(), "Boarded")
	}
	if got.Assignee != eng2 {
		t.Errorf("Assignee = %d, want %d", got.Assignee, eng2)
	}
	if !got.StepStartedAt.Equal(t7) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t7)
	}
}

// TestDeriveStatusRequirement020 checks that returned work and restarted work have different statuses.
func TestDeriveStatusRequirement020(t *testing.T) {
	t1, t2, t3, t4, t5, t6 := statusTestTime(1), statusTestTime(2), statusTestTime(3),
		statusTestTime(4), statusTestTime(5), statusTestTime(6)
	events := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t2, Event: EventDispatched, Assignee: 4},
		{ID: 3, At: t3, Event: EventStarted},
		{ID: 4, At: t4, Event: EventSubmitted, Commit: "c1"},
		{ID: 5, At: t5, Event: EventReturned, Note: "redo"},
	}
	got := derive(statusTestBook(statusTestItem(1, KindUnit, events...)), 1)
	statusTestCheckStatus(t, got, EventReturned, t5)
	if got.Status.Label() != "Returned" {
		t.Errorf("Status.Label() = %q, want %q", got.Status.Label(), "Returned")
	}

	restarted := append(append([]bookEvent(nil), events...),
		bookEvent{ID: 6, At: t6, Event: EventStarted},
	)
	got = derive(statusTestBook(statusTestItem(1, KindUnit, restarted...)), 1)
	statusTestCheckStatus(t, got, EventStarted, t6)
	if got.Status.Label() != "In progress" {
		t.Errorf("Status.Label() = %q, want %q", got.Status.Label(), "In progress")
	}
}

// TestDeriveStatusRequirement021 checks that landed, completed, and withdrawn items are ended until reopened.
func TestDeriveStatusRequirement021(t *testing.T) {
	t1, t2, t3, t4, t5 := statusTestTime(1), statusTestTime(2), statusTestTime(3), statusTestTime(4), statusTestTime(5)
	cases := []struct {
		name   string
		kind   Kind
		events []bookEvent
	}{
		{
			"landed",
			KindUnit,
			[]bookEvent{
				{ID: 1, At: t1, Event: EventCreated},
				{ID: 2, At: t2, Event: EventDispatched, Assignee: 1},
				{ID: 3, At: t3, Event: EventStarted},
				{ID: 4, At: t4, Event: EventApproved},
				{ID: 5, At: t5, Event: EventLanded, Commit: "abc"},
			},
		},
		{
			"completed",
			KindWorkItem,
			[]bookEvent{
				{ID: 1, At: t1, Event: EventCreated},
				{ID: 2, At: t3, Event: EventStarted},
				{ID: 3, At: t5, Event: EventCompleted},
			},
		},
		{
			"withdrawn",
			KindTask,
			[]bookEvent{
				{ID: 1, At: t1, Event: EventCreated},
				{ID: 2, At: t5, Event: EventWithdrawn, Note: "drop"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := statusTestItem(10, tc.kind, tc.events...)
			b := statusTestBook(item)
			if tc.kind == KindWorkItem {
				unit := statusTestItem(9, KindUnit, bookEvent{ID: 90, At: t1, Event: EventCreated})
				item.Parent = 9
				b = statusTestBook(unit, item)
			}
			got := derive(b, 10)
			if !got.Ended || !got.EndedAt.Equal(t5) {
				t.Errorf("Ended = %v, EndedAt = %v, want true, %v", got.Ended, got.EndedAt, t5)
			}
			if !got.EndedAt.Equal(got.StatusAt) {
				t.Errorf("EndedAt = %v, want StatusAt %v", got.EndedAt, got.StatusAt)
			}
		})
	}

	unit := statusTestItem(10, KindUnit,
		bookEvent{ID: 1, At: t1, Event: EventCreated},
		bookEvent{ID: 2, At: t2, Event: EventDispatched, Assignee: 2},
		bookEvent{ID: 3, At: t5, Event: EventWithdrawn, Note: "drop"},
		bookEvent{ID: 4, At: statusTestTime(6), Event: EventReopened, Note: "back"},
	)
	got := derive(statusTestBook(unit), 10)
	if got.Ended || !got.EndedAt.IsZero() {
		t.Errorf("Ended = %v, EndedAt = %v, want not ended after reopen", got.Ended, got.EndedAt)
	}
	statusTestCheckStatus(t, got, EventReopened, statusTestTime(6))
}

// TestDeriveStatusRequirement026 checks that the branch comes from the latest started event that named one.
func TestDeriveStatusRequirement026(t *testing.T) {
	t1, t2, t3, t4, t5, t6, t7 := statusTestTime(1), statusTestTime(2), statusTestTime(3),
		statusTestTime(4), statusTestTime(5), statusTestTime(6), statusTestTime(7)
	events := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t2, Event: EventDispatched, Assignee: 3},
		{ID: 3, At: t3, Event: EventStarted, Branch: "feat/one"},
		{ID: 4, At: t4, Event: EventSubmitted, Commit: "c1"},
		{ID: 5, At: t5, Event: EventReturned, Note: "rework"},
		{ID: 6, At: t6, Event: EventStarted, Branch: "feat/two"},
	}
	got := derive(statusTestBook(statusTestItem(1, KindUnit, events...)), 1)
	if got.Branch != "feat/two" {
		t.Errorf("Branch = %q, want %q", got.Branch, "feat/two")
	}
	boarded := append(append([]bookEvent(nil), events...),
		bookEvent{ID: 7, At: t7, Event: EventBoarded, Branch: "segment/sha", Commit: "s1"},
	)
	got = derive(statusTestBook(statusTestItem(1, KindUnit, boarded...)), 1)
	if got.Branch != "feat/two" {
		t.Errorf("Branch = %q after boarding, want %q", got.Branch, "feat/two")
	}
	unnamedStart := append(append([]bookEvent(nil), boarded...),
		bookEvent{ID: 8, At: statusTestTime(8), Event: EventStarted},
	)
	got = derive(statusTestBook(statusTestItem(1, KindUnit, unnamedStart...)), 1)
	if got.Branch != "feat/two" {
		t.Errorf("Branch = %q after start without branch, want %q", got.Branch, "feat/two")
	}
}

// TestDeriveStatusBackfill checks backfilled events before and after the latest status-changing event.
func TestDeriveStatusBackfill(t *testing.T) {
	t1, t2, t3, t4, t5, t6, t7, t8 := statusTestTime(1), statusTestTime(2), statusTestTime(3),
		statusTestTime(4), statusTestTime(5), statusTestTime(6), statusTestTime(7), statusTestTime(8)

	t.Run("before latest status-changing event", func(t *testing.T) {
		events := []bookEvent{
			{ID: 1, At: t1, Event: EventCreated},
			{ID: 2, At: t2, Event: EventDispatched, Assignee: 1},
			{ID: 3, At: t3, Event: EventStarted, Branch: "feat/a"},
			{ID: 4, At: t8, Event: EventSubmitted, Backfilled: true},
			{ID: 5, At: t5, Event: EventApproved},
		}
		got := derive(statusTestBook(statusTestItem(1, KindUnit, events...)), 1)
		statusTestCheckStatus(t, got, EventApproved, t5)
		if got.Ended || !got.EndedAt.IsZero() {
			t.Errorf("Ended = %v, EndedAt = %v, want not ended", got.Ended, got.EndedAt)
		}
		if !got.StepStartedAt.Equal(t5) {
			t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t5)
		}
	})

	t.Run("after latest status-changing event", func(t *testing.T) {
		events := []bookEvent{
			{ID: 1, At: t1, Event: EventCreated},
			{ID: 2, At: t2, Event: EventDispatched, Assignee: 1},
			{ID: 3, At: t3, Event: EventStarted},
			{ID: 4, At: t4, Event: EventApproved},
			{ID: 5, At: t8, Event: EventSubmitted, Backfilled: true},
			{ID: 6, At: t6, Event: EventReplanned, Note: "plan"},
			{ID: 7, At: t7, Event: EventDispatched, Assignee: 2},
		}
		got := derive(statusTestBook(statusTestItem(1, KindUnit, events...)), 1)
		statusTestCheckStatus(t, got, EventSubmitted, t8)
		if got.Ended || !got.EndedAt.IsZero() {
			t.Errorf("Ended = %v, EndedAt = %v, want not ended", got.Ended, got.EndedAt)
		}
		if got.Assignee != 2 {
			t.Errorf("Assignee = %d, want 2", got.Assignee)
		}
		if !got.StepStartedAt.Equal(t8) {
			t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t8)
		}
	})
}

// TestDeriveStatusDeletedDispatch checks that a deleted dispatch is ignored and the next dispatch becomes the first.
func TestDeriveStatusDeletedDispatch(t *testing.T) {
	t1, t2, t3 := statusTestTime(1), statusTestTime(2), statusTestTime(3)
	eng1, eng2 := session.SessionID(31), session.SessionID(32)

	both := statusTestBook(statusTestItem(1, KindUnit,
		bookEvent{ID: 1, At: t1, Event: EventCreated},
		bookEvent{ID: 2, At: t2, Event: EventDispatched, Assignee: eng1},
		bookEvent{ID: 3, At: t3, Event: EventDispatched, Assignee: eng2},
	))
	got := derive(both, 1)
	statusTestCheckStatus(t, got, EventDispatched, t2)
	if got.Assignee != eng2 || !got.Dispatched || !got.StepStartedAt.Equal(t3) {
		t.Errorf("before delete: Assignee=%d Dispatched=%v StepStartedAt=%v", got.Assignee, got.Dispatched, got.StepStartedAt)
	}
	if flags := statusEvents(both.Items[1].Events); !reflect.DeepEqual(flags, []bool{true, true, false}) {
		t.Errorf("statusEvents before delete = %v, want [true true false]", flags)
	}

	firstDeleted := statusTestBook(statusTestItem(1, KindUnit,
		bookEvent{ID: 1, At: t1, Event: EventCreated},
		bookEvent{ID: 2, At: t2, Event: EventDispatched, Assignee: eng1, Deleted: true},
		bookEvent{ID: 3, At: t3, Event: EventDispatched, Assignee: eng2},
	))
	got = derive(firstDeleted, 1)
	statusTestCheckStatus(t, got, EventDispatched, t3)
	if got.Assignee != eng2 || !got.Dispatched || !got.StepStartedAt.Equal(t3) {
		t.Errorf("after deleting first: Assignee=%d Dispatched=%v StepStartedAt=%v", got.Assignee, got.Dispatched, got.StepStartedAt)
	}
	if flags := statusEvents(firstDeleted.Items[1].Events); !reflect.DeepEqual(flags, []bool{true, false, true}) {
		t.Errorf("statusEvents after deleting first = %v, want [true false true]", flags)
	}

	lastDeleted := statusTestBook(statusTestItem(1, KindUnit,
		bookEvent{ID: 1, At: t1, Event: EventCreated},
		bookEvent{ID: 2, At: t2, Event: EventDispatched, Assignee: eng1},
		bookEvent{ID: 3, At: t3, Event: EventDispatched, Assignee: eng2, Deleted: true},
	))
	got = derive(lastDeleted, 1)
	statusTestCheckStatus(t, got, EventDispatched, t2)
	if got.Assignee != eng1 || !got.Dispatched || !got.StepStartedAt.Equal(t2) {
		t.Errorf("after deleting last: Assignee=%d Dispatched=%v StepStartedAt=%v", got.Assignee, got.Dispatched, got.StepStartedAt)
	}
}

// TestDeriveStatusDispatchAfterReopen checks that the first dispatch after reopening changes status.
func TestDeriveStatusDispatchAfterReopen(t *testing.T) {
	t1, t2, t3, t4, t5, t6, t7 := statusTestTime(1), statusTestTime(2), statusTestTime(3),
		statusTestTime(4), statusTestTime(5), statusTestTime(6), statusTestTime(7)
	eng1, eng2, eng3 := session.SessionID(41), session.SessionID(42), session.SessionID(43)
	prefix := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t2, Event: EventDispatched, Assignee: eng1},
		{ID: 3, At: t3, Event: EventStarted},
		{ID: 4, At: t4, Event: EventLanded, Commit: "a1"},
		{ID: 5, At: t5, Event: EventReopened, Note: "again"},
	}
	reopened := derive(statusTestBook(statusTestItem(1, KindUnit, prefix...)), 1)
	statusTestCheckStatus(t, reopened, EventReopened, t5)
	if reopened.Ended || !reopened.EndedAt.IsZero() {
		t.Errorf("Ended = %v, EndedAt = %v, want not ended", reopened.Ended, reopened.EndedAt)
	}
	if reopened.Dispatched || reopened.Assignee != eng1 {
		t.Errorf("Dispatched = %v, Assignee = %d, want false, %d", reopened.Dispatched, reopened.Assignee, eng1)
	}

	redispatched := append(append([]bookEvent(nil), prefix...),
		bookEvent{ID: 6, At: t6, Event: EventDispatched, Assignee: eng2},
	)
	got := derive(statusTestBook(statusTestItem(1, KindUnit, redispatched...)), 1)
	statusTestCheckStatus(t, got, EventDispatched, t6)
	if !got.Dispatched || got.Assignee != eng2 {
		t.Errorf("after reopen dispatch: Dispatched = %v, Assignee = %d", got.Dispatched, got.Assignee)
	}
	if flags := statusEvents(redispatched); !reflect.DeepEqual(flags, []bool{true, true, true, true, true, true}) {
		t.Errorf("statusEvents = %v, want every event to change status", flags)
	}

	again := append(append([]bookEvent(nil), redispatched...),
		bookEvent{ID: 7, At: t7, Event: EventDispatched, Assignee: eng3},
	)
	got = derive(statusTestBook(statusTestItem(1, KindUnit, again...)), 1)
	statusTestCheckStatus(t, got, EventDispatched, t6)
	if !got.StepStartedAt.Equal(t7) || got.Assignee != eng3 {
		t.Errorf("StepStartedAt = %v, Assignee = %d, want %v, %d", got.StepStartedAt, got.Assignee, t7, eng3)
	}
	if flags := statusEvents(again); !reflect.DeepEqual(flags, []bool{true, true, true, true, true, true, false}) {
		t.Errorf("statusEvents = %v, want final dispatch not to change status", flags)
	}
}

// TestDeriveStatusDispatchAfterEnd checks that a dispatch without reopening leaves an ended item ended.
func TestDeriveStatusDispatchAfterEnd(t *testing.T) {
	t1, t2, t3, t4, t5 := statusTestTime(1), statusTestTime(2), statusTestTime(3), statusTestTime(4), statusTestTime(5)
	eng1, eng2 := session.SessionID(51), session.SessionID(52)
	events := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t2, Event: EventDispatched, Assignee: eng1},
		{ID: 3, At: t3, Event: EventStarted},
		{ID: 4, At: t4, Event: EventLanded, Commit: "a1"},
		{ID: 5, At: t5, Event: EventDispatched, Assignee: eng2},
	}
	got := derive(statusTestBook(statusTestItem(1, KindUnit, events...)), 1)
	statusTestCheckStatus(t, got, EventLanded, t4)
	if !got.Ended || !got.EndedAt.Equal(t4) {
		t.Errorf("Ended = %v, EndedAt = %v, want true, %v", got.Ended, got.EndedAt, t4)
	}
	if got.Assignee != eng2 || !got.Dispatched {
		t.Errorf("Assignee = %d, Dispatched = %v, want %d, true", got.Assignee, got.Dispatched, eng2)
	}
	if !got.StepStartedAt.Equal(t5) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t5)
	}
	if flags := statusEvents(events); !reflect.DeepEqual(flags, []bool{true, true, true, true, false}) {
		t.Errorf("statusEvents = %v, want [true true true true false]", flags)
	}
}

// TestDeriveStatusWorkItemRetiming checks that a work item uses its unit's repeated dispatches to restart step timing.
func TestDeriveStatusWorkItemRetiming(t *testing.T) {
	t0, t1, t2, t3, t4, t5 := statusTestTime(0), statusTestTime(1), statusTestTime(2),
		statusTestTime(3), statusTestTime(4), statusTestTime(5)
	eng1, eng2 := session.SessionID(61), session.SessionID(62)
	unit := statusTestItem(10, KindUnit,
		bookEvent{ID: 101, At: t0, Event: EventCreated},
		bookEvent{ID: 102, At: t3, Event: EventDispatched, Assignee: eng1},
	)
	workItem := statusTestItem(20, KindWorkItem,
		bookEvent{ID: 201, At: t1, Event: EventCreated},
		bookEvent{ID: 202, At: t2, Event: EventStarted, Branch: "wi/branch"},
	)
	workItem.Parent = 10
	b := statusTestBook(unit, workItem)
	got := derive(b, 20)
	statusTestCheckStatus(t, got, EventStarted, t2)
	if !got.Dispatched || got.Assignee != eng1 {
		t.Errorf("Dispatched = %v, Assignee = %d, want true, %d", got.Dispatched, got.Assignee, eng1)
	}
	if !got.StepStartedAt.Equal(t2) {
		t.Errorf("StepStartedAt = %v, want %v: first unit dispatch must not retime work item", got.StepStartedAt, t2)
	}
	if got.Branch != "wi/branch" {
		t.Errorf("Branch = %q, want %q", got.Branch, "wi/branch")
	}

	unit.Events = append(unit.Events,
		bookEvent{ID: 103, At: t4, Event: EventDispatched, Assignee: eng2},
	)
	b = statusTestBook(unit, workItem)
	got = derive(b, 20)
	statusTestCheckStatus(t, got, EventStarted, t2)
	if got.Assignee != eng2 || !got.Dispatched {
		t.Errorf("after unit reassignment: Assignee = %d, Dispatched = %v", got.Assignee, got.Dispatched)
	}
	if !got.StepStartedAt.Equal(t4) {
		t.Errorf("StepStartedAt = %v, want %v after unit reassignment", got.StepStartedAt, t4)
	}

	lateWorkItem := statusTestItem(21, KindWorkItem,
		bookEvent{ID: 211, At: t1, Event: EventCreated},
		bookEvent{ID: 212, At: t5, Event: EventStarted},
	)
	lateWorkItem.Parent = 10
	b = statusTestBook(unit, workItem, lateWorkItem)
	got = derive(b, 21)
	statusTestCheckStatus(t, got, EventStarted, t5)
	if !got.StepStartedAt.Equal(t5) {
		t.Errorf("StepStartedAt = %v, want %v when unit redispatch is earlier", got.StepStartedAt, t5)
	}
}

// TestDeriveStatusWorkItemBackfilledRedispatch checks that a backfilled, superseded re-dispatch does not retime work items.
func TestDeriveStatusWorkItemBackfilledRedispatch(t *testing.T) {
	t0, t10, t20 := statusTestTime(0), statusTestTime(10), statusTestTime(20)
	t25, t30, t50, t100 := statusTestTime(25), statusTestTime(30), statusTestTime(50), statusTestTime(100)
	eng1, eng2, eng3 := session.SessionID(62), session.SessionID(63), session.SessionID(64)
	unit := statusTestItem(10, KindUnit,
		bookEvent{ID: 101, At: t0, Event: EventCreated},
		bookEvent{ID: 102, At: t10, Event: EventDispatched, Assignee: eng1},
		bookEvent{ID: 103, At: t20, Event: EventStarted},
		bookEvent{ID: 104, At: t100, Event: EventDispatched, Assignee: eng3, Backfilled: true},
		bookEvent{ID: 105, At: t30, Event: EventDispatched, Assignee: eng2},
	)
	early := statusTestItem(11, KindWorkItem,
		bookEvent{ID: 201, At: statusTestTime(5), Event: EventCreated},
		bookEvent{ID: 202, At: t25, Event: EventStarted},
	)
	early.Parent = 10
	late := statusTestItem(12, KindWorkItem,
		bookEvent{ID: 211, At: statusTestTime(5), Event: EventCreated},
		bookEvent{ID: 212, At: t50, Event: EventStarted},
	)
	late.Parent = 10
	b := statusTestBook(unit, early, late)

	cases := []struct {
		name string
		id   ItemID
		want time.Time
	}{
		{"unit", 10, t30},
		{"work item started before re-dispatch", 11, t30},
		{"work item started after re-dispatch", 12, t50},
	}
	for _, tc := range cases {
		got := derive(b, tc.id)
		if !got.StepStartedAt.Equal(tc.want) {
			t.Errorf("%s StepStartedAt = %v, want %v", tc.name, got.StepStartedAt, tc.want)
		}
		if model := modelDerive(b, tc.id); !model.StepStartedAt.Equal(tc.want) {
			t.Errorf("%s model StepStartedAt = %v, want %v", tc.name, model.StepStartedAt, tc.want)
		}
	}
	if got := derive(b, 11); got.Assignee != eng2 {
		t.Errorf("work item Assignee = %d, want %d", got.Assignee, eng2)
	}
}

// TestDeriveStatusChildrenEnded checks ChildrenEnded for all units ended, no units, and withdrawn units.
func TestDeriveStatusChildrenEnded(t *testing.T) {
	t1, t2, t3, t4, t5, t6 := statusTestTime(1), statusTestTime(2), statusTestTime(3),
		statusTestTime(4), statusTestTime(5), statusTestTime(6)
	task := statusTestItem(1, KindTask, bookEvent{ID: 100, At: t1, Event: EventCreated})

	t.Run("no units", func(t *testing.T) {
		got := derive(statusTestBook(task), 1)
		if !got.ChildrenEnded {
			t.Errorf("ChildrenEnded = false, want true for task without units")
		}
	})

	unitA := statusTestItem(2, KindUnit,
		bookEvent{ID: 200, At: t2, Event: EventCreated},
		bookEvent{ID: 201, At: t3, Event: EventDispatched, Assignee: 7},
		bookEvent{ID: 202, At: t4, Event: EventLanded, Commit: "a1"},
	)
	unitA.Parent = 1
	unitB := statusTestItem(3, KindUnit,
		bookEvent{ID: 300, At: t2, Event: EventCreated},
		bookEvent{ID: 301, At: t5, Event: EventCompleted},
	)
	unitB.Parent = 1

	t.Run("all units ended", func(t *testing.T) {
		got := derive(statusTestBook(task, unitA, unitB), 1)
		if !got.ChildrenEnded {
			t.Errorf("ChildrenEnded = false, want true")
		}
	})

	t.Run("unit withdrawn", func(t *testing.T) {
		withdrawn := statusTestItem(3, KindUnit,
			bookEvent{ID: 300, At: t2, Event: EventCreated},
			bookEvent{ID: 301, At: t5, Event: EventWithdrawn, Note: "drop"},
		)
		withdrawn.Parent = 1
		got := derive(statusTestBook(task, unitA, withdrawn), 1)
		if !got.ChildrenEnded {
			t.Errorf("ChildrenEnded = false, want true when one unit is withdrawn")
		}
	})

	t.Run("one unit still active", func(t *testing.T) {
		active := statusTestItem(3, KindUnit,
			bookEvent{ID: 300, At: t2, Event: EventCreated},
		)
		active.Parent = 1
		got := derive(statusTestBook(task, unitA, active), 1)
		if got.ChildrenEnded {
			t.Errorf("ChildrenEnded = true, want false with an active unit")
		}
	})

	t.Run("unit reopened", func(t *testing.T) {
		reopened := statusTestItem(3, KindUnit,
			bookEvent{ID: 300, At: t2, Event: EventCreated},
			bookEvent{ID: 301, At: t5, Event: EventCompleted},
			bookEvent{ID: 302, At: t6, Event: EventReopened, Note: "again"},
		)
		reopened.Parent = 1
		got := derive(statusTestBook(task, unitA, reopened), 1)
		if got.ChildrenEnded {
			t.Errorf("ChildrenEnded = true, want false after unit reopen")
		}
	})
}

// TestDeriveStatusDeletedEvents checks that deleted events do not affect status, assignment, branch, or endings.
func TestDeriveStatusDeletedEvents(t *testing.T) {
	t1, t2, t3, t4, t5, t6, t7, t8, t9, t10, t11 := statusTestTime(1), statusTestTime(2),
		statusTestTime(3), statusTestTime(4), statusTestTime(5), statusTestTime(6),
		statusTestTime(7), statusTestTime(8), statusTestTime(9), statusTestTime(10), statusTestTime(11)
	eng1 := session.SessionID(71)
	events := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t2, Event: EventDispatched, Assignee: eng1},
		{ID: 3, At: t3, Event: EventStarted, Branch: "feat/keep"},
		{ID: 4, At: t4, Event: EventSubmitted, Commit: "c1"},
		{ID: 5, At: t5, Event: EventReturned, Note: "deleted", Deleted: true},
		{ID: 6, At: t6, Event: EventStarted, Branch: "feat/deleted", Deleted: true},
		{ID: 7, At: t7, Event: EventApproved},
		{ID: 8, At: t8, Event: EventStarted, Branch: "feat/ignored", Deleted: true},
		{ID: 9, At: t9, Event: EventWithdrawn, Note: "deleted", Deleted: true},
		{ID: 10, At: t10, Event: EventReopened, Note: "deleted", Deleted: true},
		{ID: 11, At: t11, Event: EventReplanned, Note: "deleted", Deleted: true},
	}
	got := derive(statusTestBook(statusTestItem(1, KindUnit, events...)), 1)
	statusTestCheckStatus(t, got, EventApproved, t7)
	if got.Ended || !got.EndedAt.IsZero() {
		t.Errorf("Ended = %v, EndedAt = %v, want not ended", got.Ended, got.EndedAt)
	}
	if got.Assignee != eng1 || !got.Dispatched || got.Branch != "feat/keep" {
		t.Errorf("Assignee=%d Dispatched=%v Branch=%q", got.Assignee, got.Dispatched, got.Branch)
	}
	if !got.StepStartedAt.Equal(t7) {
		t.Errorf("StepStartedAt = %v, want %v", got.StepStartedAt, t7)
	}
	wantFlags := []bool{true, true, true, true, false, false, true, false, false, false, false}
	if flags := statusEvents(events); !reflect.DeepEqual(flags, wantFlags) {
		t.Errorf("statusEvents = %v, want %v", flags, wantFlags)
	}

	reopenedDeleted := []bookEvent{
		{ID: 21, At: t1, Event: EventCreated},
		{ID: 22, At: t2, Event: EventDispatched, Assignee: eng1},
		{ID: 23, At: t3, Event: EventReopened, Deleted: true},
		{ID: 24, At: t4, Event: EventDispatched, Assignee: 72},
	}
	got = derive(statusTestBook(statusTestItem(2, KindUnit, reopenedDeleted...)), 2)
	statusTestCheckStatus(t, got, EventDispatched, t2)
	if got.Assignee != 72 {
		t.Errorf("Assignee = %d, want 72", got.Assignee)
	}
	if flags := statusEvents(reopenedDeleted); !reflect.DeepEqual(flags, []bool{true, true, false, false}) {
		t.Errorf("statusEvents = %v, want [true true false false]", flags)
	}

	landedDeleted := []bookEvent{
		{ID: 31, At: t1, Event: EventCreated},
		{ID: 32, At: t2, Event: EventDispatched, Assignee: eng1},
		{ID: 33, At: t3, Event: EventStarted},
		{ID: 34, At: t4, Event: EventApproved},
		{ID: 35, At: t5, Event: EventBoarded, Branch: "seg", Commit: "a1"},
		{ID: 36, At: t6, Event: EventLanded, Commit: "a1", Deleted: true},
	}
	got = derive(statusTestBook(statusTestItem(3, KindUnit, landedDeleted...)), 3)
	statusTestCheckStatus(t, got, EventBoarded, t5)
	if got.Ended || !got.EndedAt.IsZero() {
		t.Errorf("Ended = %v, EndedAt = %v, want not ended when landed is deleted", got.Ended, got.EndedAt)
	}
}

// TestDeriveStatusTaskNoAssignee checks that a task never gets an assignee or dispatched flag from its units.
func TestDeriveStatusTaskNoAssignee(t *testing.T) {
	t1, t2, t3 := statusTestTime(1), statusTestTime(2), statusTestTime(3)
	task := statusTestItem(1, KindTask, bookEvent{ID: 1, At: t1, Event: EventCreated})
	unit := statusTestItem(2, KindUnit,
		bookEvent{ID: 2, At: t2, Event: EventCreated},
		bookEvent{ID: 3, At: t3, Event: EventDispatched, Assignee: 81},
	)
	unit.Parent = 1
	got := derive(statusTestBook(task, unit), 1)
	if got.Assignee != 0 {
		t.Errorf("task Assignee = %d, want 0", got.Assignee)
	}
	if got.Dispatched {
		t.Errorf("task Dispatched = true, want false")
	}
}

// TestDeriveStatusStatusEventsAndChangesStatus checks statusEvents and changesStatus for repeated dispatches and deletions.
func TestDeriveStatusStatusEventsAndChangesStatus(t *testing.T) {
	t1 := statusTestTime(1)
	events := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t1, Event: EventReplanned},
		{ID: 3, At: t1, Event: EventDispatched, Assignee: 1},
		{ID: 4, At: t1, Event: EventDispatched, Assignee: 2},
		{ID: 5, At: t1, Event: EventSubmitted},
		{ID: 6, At: t1, Event: EventSubmitted, Deleted: true},
		{ID: 7, At: t1, Event: EventReturned},
		{ID: 8, At: t1, Event: EventReopened},
		{ID: 9, At: t1, Event: EventDispatched, Assignee: 1},
		{ID: 10, At: t1, Event: EventDispatched, Assignee: 2},
	}
	want := []bool{true, false, true, false, true, false, true, true, true, false}
	got := statusEvents(events)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("statusEvents = %v, want %v", got, want)
	}

	var before derived
	for i, e := range events {
		if change := changesStatus(e, before); change != want[i] {
			t.Errorf("changesStatus(event %d) = %v, want %v", i, change, want[i])
		}
		if e.Deleted {
			continue
		}
		switch e.Event {
		case EventCreated, EventReopened:
			before.Dispatched = false
		case EventDispatched:
			before.Dispatched = true
		}
	}
	if changesStatus(bookEvent{Event: EventStarted, Deleted: true}, derived{}) {
		t.Errorf("changesStatus for deleted started = true, want false")
	}
	if changesStatus(bookEvent{Event: EventReplanned}, derived{Dispatched: true}) {
		t.Errorf("changesStatus for replanned = true, want false")
	}
	if !changesStatus(bookEvent{Event: EventDispatched}, derived{Dispatched: false}) {
		t.Errorf("changesStatus for first dispatch = false, want true")
	}
	if changesStatus(bookEvent{Event: EventDispatched}, derived{Dispatched: true}) {
		t.Errorf("changesStatus for repeated dispatch = true, want false")
	}
}

// TestDeriveStatusIncludesDependencies checks that derive fills Deps and Blocked for an item with an unmet dependency.
func TestDeriveStatusIncludesDependencies(t *testing.T) {
	t1 := statusTestTime(1)
	unit := statusTestItem(1, KindUnit, bookEvent{ID: 1, At: t1, Event: EventCreated})
	target := statusTestItem(2, KindUnit, bookEvent{ID: 2, At: t1, Event: EventCreated})
	b := statusTestBook(unit, target)
	b.Deps = []bookDep{{Waiter: 1, On: 2, Until: EventLanded, Blocks: StepStart, Reason: "wait"}}
	got := derive(b, 1)
	if len(got.Deps) != 1 || got.Deps[0].On != 2 || got.Deps[0].Met || got.Deps[0].NeverMet {
		t.Errorf("Deps = %+v, want one unmet dependency on 2", got.Deps)
	}
	if got.Blocked == nil || got.Blocked.Step != StepStart || len(got.Blocked.Dependencies) != 1 ||
		got.Blocked.Dependencies[0].On != 2 || !got.Blocked.Since.Equal(t1) {
		t.Errorf("Blocked = %+v, want start blocked by 2 since %v", got.Blocked, t1)
	}
	statusTestCheckStatus(t, got, EventCreated, t1)
}

// TestDeriveStatusMissingEntries checks that derive panics and names the missing item, unit, or dependency.
func TestDeriveStatusMissingEntries(t *testing.T) {
	missingItem := book{Items: map[ItemID]bookItem{}}
	statusTestExpectPanicContaining(t, "42", func() {
		derive(missingItem, 42)
	})

	workItem := statusTestItem(5, KindWorkItem)
	workItem.Parent = 9
	statusTestExpectPanicContaining(t, "9", func() {
		derive(statusTestBook(workItem), 5)
	})

	waiterBook := statusTestBook(statusTestItem(5, KindUnit))
	waiterBook.Deps = []bookDep{{Waiter: 5, On: 77, Until: EventLanded, Blocks: StepBoard}}
	statusTestExpectPanicContaining(t, "77", func() {
		derive(waiterBook, 5)
	})

	waitedWorkItem := statusTestItem(6, KindWorkItem)
	waitedWorkItem.Parent = 88
	bookWithWaited := statusTestBook(statusTestItem(5, KindUnit), waitedWorkItem)
	bookWithWaited.Deps = []bookDep{{Waiter: 5, On: 6, Until: EventCompleted, Blocks: StepStart}}
	statusTestExpectPanicContaining(t, "88", func() {
		derive(bookWithWaited, 5)
	})
}

// TestDeriveStatusDoesNotMutateInput checks that status derivation leaves its input book unchanged.
func TestDeriveStatusDoesNotMutateInput(t *testing.T) {
	t1, t2 := statusTestTime(1), statusTestTime(2)
	events := []bookEvent{
		{ID: 1, At: t1, Event: EventCreated},
		{ID: 2, At: t2, Event: EventDispatched, Assignee: 3},
	}
	item := statusTestItem(1, KindUnit, events...)
	item.UnmetSince = map[Step]time.Time{StepBoard: t2}
	b := statusTestBook(item)
	beforeEvents := append([]bookEvent(nil), events...)
	_ = derive(b, 1)
	_ = statusEvents(events)
	_ = changesStatus(events[1], derived{})
	if !reflect.DeepEqual(b.Items[1].Events, beforeEvents) {
		t.Errorf("events mutated: got %+v, want %+v", b.Items[1].Events, beforeEvents)
	}
	if !reflect.DeepEqual(b.Items[1].UnmetSince, map[Step]time.Time{StepBoard: t2}) {
		t.Errorf("UnmetSince mutated: got %v", b.Items[1].UnmetSince)
	}
}
