package ledger

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

func depsTestTime(minute int) time.Time {
	return time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

func depsTestEvent(id EventID, minute int, ev Event) bookEvent {
	return bookEvent{ID: id, At: depsTestTime(minute), Event: ev}
}

func depsTestDispatched(id EventID, minute int, assignee int) bookEvent {
	return bookEvent{ID: id, At: depsTestTime(minute), Event: EventDispatched, Assignee: session.SessionID(assignee)}
}

func depsTestItem(id ItemID, kind Kind, events ...bookEvent) bookItem {
	return bookItem{ID: id, Kind: kind, Events: events}
}

func depsTestBook(items ...bookItem) book {
	m := make(map[ItemID]bookItem, len(items))
	for _, item := range items {
		m[item.ID] = item
	}
	return book{Items: m}
}

func depsTestCycleItem(id ItemID, kind Kind, parent ItemID, events ...Event) bookItem {
	item := bookItem{ID: id, Kind: kind, Parent: parent}
	if len(events) == 0 {
		events = []Event{EventCreated}
	}
	for i, ev := range events {
		item.Events = append(item.Events, bookEvent{
			ID:    EventID(int64(id)*100 + int64(i)),
			At:    depsTestTime(1 + i),
			Event: ev,
		})
	}
	return item
}

func depsTestExpectPanicContaining(t *testing.T, want string, fn func()) {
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

// TestDeriveDepsRequirement024 checks dependency met status from the latest until event and later blockers,
// including unboarding for a dependency waiting for boarded.
func TestDeriveDepsRequirement024(t *testing.T) {
	waiter := depsTestItem(12, KindUnit, depsTestEvent(1, 0, EventCreated))
	base := []bookEvent{
		{ID: 11, At: depsTestTime(1), Event: EventCreated},
		{ID: 12, At: depsTestTime(2), Event: EventDispatched, Assignee: 1},
		{ID: 13, At: depsTestTime(3), Event: EventStarted},
		{ID: 14, At: depsTestTime(4), Event: EventSubmitted, Commit: "c1"},
		{ID: 15, At: depsTestTime(5), Event: EventApproved, Commit: "c1"},
	}
	then := func(extra ...bookEvent) []bookEvent {
		return append(append([]bookEvent(nil), base...), extra...)
	}
	boarded := bookEvent{ID: 16, At: depsTestTime(6), Event: EventBoarded, Branch: "seg", Commit: "c1"}
	unboarded := bookEvent{ID: 17, At: depsTestTime(7), Event: EventUnboarded, Note: "leave"}
	deletedUnboarded := unboarded
	deletedUnboarded.Deleted = true

	cases := []struct {
		name      string
		until     Event
		events    []bookEvent
		want      bool
		wantNever bool
	}{
		{"approved", EventApproved, base, true, false},
		{"approved then boarded", EventApproved, then(
			bookEvent{ID: 16, At: depsTestTime(6), Event: EventBoarded, Branch: "seg", Commit: "c1"}), true, false},
		{"approved then unboarded", EventApproved, then(
			bookEvent{ID: 16, At: depsTestTime(6), Event: EventUnboarded, Note: "leave"}), true, false},
		{"approved then landed", EventApproved, then(
			bookEvent{ID: 16, At: depsTestTime(6), Event: EventLanded, Commit: "c1"}), true, false},
		{"approved then returned", EventApproved, then(
			bookEvent{ID: 16, At: depsTestTime(6), Event: EventReturned, Note: "fix"}), false, false},
		{"approved returned then approved", EventApproved, then(
			bookEvent{ID: 16, At: depsTestTime(6), Event: EventReturned, Note: "fix"},
			bookEvent{ID: 17, At: depsTestTime(7), Event: EventApproved, Commit: "c2"}), true, false},
		{"boarded", EventBoarded, then(boarded), true, false},
		{"boarded then unboarded", EventBoarded, then(boarded, unboarded), false, false},
		{"boarded unboarded then boarded", EventBoarded, then(boarded, unboarded,
			bookEvent{ID: 18, At: depsTestTime(8), Event: EventBoarded, Branch: "seg2", Commit: "c1"}), true, false},
		{"boarded unboarded then landed", EventBoarded, then(boarded, unboarded,
			bookEvent{ID: 18, At: depsTestTime(8), Event: EventLanded, Commit: "c1"}), true, false},
		{"boarded then landed", EventBoarded, then(boarded,
			bookEvent{ID: 17, At: depsTestTime(7), Event: EventLanded, Commit: "c1"}), true, false},
		{"boarded unboarded then completed", EventBoarded, then(boarded, unboarded,
			bookEvent{ID: 18, At: depsTestTime(8), Event: EventCompleted}), false, true},
		{"boarded then deleted unboarded", EventBoarded, then(boarded, deletedUnboarded), true, false},
		{"landed without boarding", EventBoarded, then(
			bookEvent{ID: 16, At: depsTestTime(6), Event: EventLanded, Commit: "c1"}), true, false},
		{"approved boarded returned then landed", EventApproved, then(boarded,
			bookEvent{ID: 17, At: depsTestTime(7), Event: EventReturned, Note: "fix"},
			bookEvent{ID: 18, At: depsTestTime(8), Event: EventLanded, Commit: "c1"}), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testBook := depsTestBook(waiter, depsTestItem(11, KindUnit, tc.events...))
			testBook.Deps = []bookDep{{Waiter: 12, On: 11, Until: tc.until, Blocks: StepStart, Reason: "wait"}}
			got := derive(testBook, 12)
			if len(got.Deps) != 1 || got.Deps[0].Met != tc.want {
				t.Fatalf("Deps = %+v, want Met %v", got.Deps, tc.want)
			}
			if got.Deps[0].NeverMet != tc.wantNever {
				t.Fatalf("NeverMet = %v, want %v", got.Deps[0].NeverMet, tc.wantNever)
			}
		})
	}
}

// TestDeriveDepsRequirement025 checks that removing or changing dependencies re-evaluates the step.
func TestDeriveDepsRequirement025(t *testing.T) {
	t0 := depsTestTime(0)
	waiter := depsTestItem(12, KindUnit, depsTestEvent(1, 0, EventCreated))
	on11 := depsTestItem(11, KindUnit,
		depsTestEvent(2, 1, EventCreated),
		depsTestEvent(3, 2, EventStarted),
	)
	on13 := depsTestItem(13, KindUnit, depsTestEvent(4, 1, EventCreated))
	metDep := bookDep{Waiter: 12, On: 11, Until: EventStarted, Blocks: StepStart, Reason: "started"}
	unmetDep := bookDep{Waiter: 12, On: 13, Until: EventStarted, Blocks: StepStart, Reason: "started"}

	both := depsTestBook(waiter, on11, on13)
	both.Deps = []bookDep{metDep, unmetDep}
	if stepMet(both, 12, StepStart) {
		t.Fatalf("stepMet with one unmet dependency = true, want false")
	}
	got := derive(both, 12)
	if len(got.Deps) != 2 || !got.Deps[0].Met || got.Deps[1].Met {
		t.Fatalf("Deps = %+v, want one met and one unmet", got.Deps)
	}
	if got.Blocked == nil || got.Blocked.Step != StepStart || len(got.Blocked.Dependencies) != 1 ||
		got.Blocked.Dependencies[0].On != 13 || !got.Blocked.Since.Equal(t0) {
		t.Fatalf("Blocked = %+v, want only dependency on 13 since %v", got.Blocked, t0)
	}

	removed := both
	removed.Deps = []bookDep{metDep}
	if !stepMet(removed, 12, StepStart) {
		t.Fatalf("stepMet after removing unmet dependency = false, want true")
	}
	got = derive(removed, 12)
	if got.Blocked != nil || len(got.Deps) != 1 || !got.Deps[0].Met {
		t.Fatalf("after removal: Deps=%+v Blocked=%+v", got.Deps, got.Blocked)
	}

	changedDep := metDep
	changedDep.Until = EventApproved
	changed := both
	changed.Deps = []bookDep{changedDep}
	if stepMet(changed, 12, StepStart) {
		t.Fatalf("stepMet after changing dependency to unmet = true, want false")
	}
	got = derive(changed, 12)
	if got.Deps[0].Met || got.Blocked == nil || got.Blocked.Dependencies[0].Until != EventApproved {
		t.Fatalf("after change: Deps=%+v Blocked=%+v", got.Deps, got.Blocked)
	}
}

// TestDeriveDepsUntilFollowedByEvent checks every valid until event followed by blocking, neutral, or repeated events,
// where unboarded blocks only a dependency waiting for boarded.
func TestDeriveDepsUntilFollowedByEvent(t *testing.T) {
	type untilCase struct {
		name   string
		kind   Kind
		events []bookEvent
		until  Event
	}
	mkEvents := func(specs ...Event) []bookEvent {
		evs := make([]bookEvent, len(specs))
		for i, ev := range specs {
			evs[i] = bookEvent{ID: EventID(i + 1), At: depsTestTime(i + 1), Event: ev}
		}
		return evs
	}
	unitBase := func(until Event) []bookEvent {
		switch until {
		case EventStarted:
			return mkEvents(EventCreated, EventDispatched, EventStarted)
		case EventSubmitted:
			return mkEvents(EventCreated, EventDispatched, EventStarted, EventSubmitted)
		case EventApproved:
			return mkEvents(EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved)
		case EventBoarded:
			return mkEvents(EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded)
		case EventLanded:
			return mkEvents(EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded)
		case EventCompleted:
			return mkEvents(EventCreated, EventCompleted)
		}
		return nil
	}
	cases := []untilCase{
		{"unit started", KindUnit, unitBase(EventStarted), EventStarted},
		{"unit submitted", KindUnit, unitBase(EventSubmitted), EventSubmitted},
		{"unit approved", KindUnit, unitBase(EventApproved), EventApproved},
		{"unit boarded", KindUnit, unitBase(EventBoarded), EventBoarded},
		{"unit landed", KindUnit, unitBase(EventLanded), EventLanded},
		{"unit completed", KindUnit, unitBase(EventCompleted), EventCompleted},
		{"work item started", KindWorkItem, mkEvents(EventCreated, EventStarted), EventStarted},
		{"work item completed", KindWorkItem, mkEvents(EventCreated, EventStarted, EventCompleted), EventCompleted},
		{"task completed", KindTask, mkEvents(EventCreated, EventCompleted), EventCompleted},
	}
	blockingFor := func(until Event) []Event {
		events := []Event{EventReturned, EventStarted, EventWithdrawn, EventReopened}
		if until == EventBoarded {
			events = append(events, EventUnboarded)
		}
		return events
	}
	neutralFor := func(until Event) []Event {
		events := []Event{EventReplanned, EventDispatched, EventBoarded, EventLanded, EventCompleted}
		if until != EventBoarded {
			events = append(events, EventUnboarded)
		}
		return events
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blocking := blockingFor(tc.until)
			neutral := neutralFor(tc.until)
			on := depsTestItem(11, tc.kind, tc.events...)
			unitBook := func(on bookItem) book {
				b := depsTestBook(depsTestItem(12, KindUnit, depsTestEvent(100, 0, EventCreated)))
				if tc.kind == KindWorkItem {
					unit := depsTestItem(10, KindUnit, depsTestEvent(90, 0, EventCreated))
					on.Parent = 10
					b.Items[10] = unit
				}
				b.Items[11] = on
				b.Deps = []bookDep{{Waiter: 12, On: 11, Until: tc.until, Blocks: StepStart, Reason: "wait"}}
				return b
			}
			metBook := func(ev Event) book {
				events := append(append([]bookEvent(nil), tc.events...), bookEvent{
					ID: 50, At: depsTestTime(20), Event: ev,
				})
				return unitBook(depsTestItem(11, tc.kind, events...))
			}
			if !stepMet(unitBook(on), 12, StepStart) {
				t.Fatalf("base until %q not met", tc.until)
			}
			for _, ev := range blocking {
				if !ev.AppliesTo(tc.kind) {
					continue
				}
				want := ev == tc.until
				if got := stepMet(metBook(ev), 12, StepStart); got != want {
					t.Errorf("after %q, met = %v, want %v", ev, got, want)
				}
			}
			for _, ev := range neutral {
				if !ev.AppliesTo(tc.kind) {
					continue
				}
				if !stepMet(metBook(ev), 12, StepStart) {
					t.Errorf("after neutral %q, met = false, want true", ev)
				}
			}
			for _, blocker := range blocking {
				if !blocker.AppliesTo(tc.kind) || blocker == tc.until {
					continue
				}
				events := append(append([]bookEvent(nil), tc.events...),
					bookEvent{ID: 60, At: depsTestTime(20), Event: blocker},
					bookEvent{ID: 61, At: depsTestTime(21), Event: tc.until},
				)
				if !stepMet(unitBook(depsTestItem(11, tc.kind, events...)), 12, StepStart) {
					t.Errorf("after blocker %q then until %q, met = false, want true", blocker, tc.until)
				}
			}
		})
	}
}

// TestDeriveDepsNeverMet checks NeverMet for ended targets and recovery after reopening.
func TestDeriveDepsNeverMet(t *testing.T) {
	waiter := depsTestItem(12, KindUnit, depsTestEvent(1, 0, EventCreated))
	mk := func(evs ...Event) []bookEvent {
		out := make([]bookEvent, len(evs))
		for i, ev := range evs {
			out[i] = bookEvent{ID: EventID(i + 20), At: depsTestTime(i + 1), Event: ev}
		}
		return out
	}
	cases := []struct {
		name      string
		onKind    Kind
		unitEvs   []Event
		onEvs     []Event
		until     Event
		wantMet   bool
		wantNever bool
	}{
		{
			"withdrawn unit waiting for landed", KindUnit, nil,
			[]Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventWithdrawn},
			EventLanded, false, true,
		},
		{
			"completed unit without submit", KindUnit, nil,
			[]Event{EventCreated, EventCompleted},
			EventLanded, false, true,
		},
		{
			"landed unit is met", KindUnit, nil,
			[]Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded},
			EventLanded, true, false,
		},
		{
			"work item unit ended", KindWorkItem,
			[]Event{EventCreated, EventDispatched, EventStarted, EventBoarded, EventLanded},
			[]Event{EventCreated},
			EventCompleted, false, true,
		},
		{
			"work item unit reopened", KindWorkItem,
			[]Event{EventCreated, EventDispatched, EventStarted, EventBoarded, EventLanded, EventReopened},
			[]Event{EventCreated},
			EventCompleted, false, false,
		},
		{
			"waited unit reopened", KindUnit, nil,
			[]Event{EventCreated, EventWithdrawn, EventReopened},
			EventLanded, false, false,
		},
		{
			"waited work item reopened", KindWorkItem, nil,
			[]Event{EventCreated, EventCompleted, EventReopened},
			EventStarted, false, false,
		},
		{
			"ended work item unmet", KindWorkItem, nil,
			[]Event{EventCreated, EventCompleted},
			EventStarted, false, true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testBook := depsTestBook(waiter)
			on := depsTestItem(11, tc.onKind, mk(tc.onEvs...)...)
			if tc.onKind == KindWorkItem {
				unit := depsTestItem(10, KindUnit, mk(tc.unitEvs...)...)
				on.Parent = 10
				testBook.Items[10] = unit
			}
			testBook.Items[11] = on
			testBook.Deps = []bookDep{{Waiter: 12, On: 11, Until: tc.until, Blocks: StepStart, Reason: "wait"}}
			got := derive(testBook, 12)
			if len(got.Deps) != 1 {
				t.Fatalf("Deps = %+v, want one", got.Deps)
			}
			if got.Deps[0].Met != tc.wantMet || got.Deps[0].NeverMet != tc.wantNever {
				t.Fatalf("Dependency = %+v, want Met=%v NeverMet=%v", got.Deps[0], tc.wantMet, tc.wantNever)
			}
			if got.Blocked != nil && len(got.Blocked.Dependencies) == 1 {
				if got.Blocked.Dependencies[0].NeverMet != tc.wantNever {
					t.Fatalf("Blocked dependency NeverMet = %v, want %v",
						got.Blocked.Dependencies[0].NeverMet, tc.wantNever)
				}
			}
		})
	}
}

// TestDeriveDepsBlockedStatuses checks which statuses look at which step and when Blocked is nil.
func TestDeriveDepsBlockedStatuses(t *testing.T) {
	mk := func(evs ...Event) []bookEvent {
		out := make([]bookEvent, len(evs))
		for i, ev := range evs {
			out[i] = bookEvent{ID: EventID(i + 1), At: depsTestTime(i + 1), Event: ev}
		}
		return out
	}
	deps := []bookDep{
		{Waiter: 12, On: 23, Until: EventStarted, Blocks: StepStart, Reason: "met"},
		{Waiter: 12, On: 21, Until: EventStarted, Blocks: StepStart, Reason: "unmet start"},
		{Waiter: 12, On: 22, Until: EventLanded, Blocks: StepBoard, Reason: "unmet board"},
	}
	items := []bookItem{
		depsTestItem(21, KindUnit, depsTestEvent(101, 1, EventCreated)),
		depsTestItem(22, KindUnit, depsTestEvent(102, 1, EventCreated)),
		depsTestItem(23, KindUnit, depsTestEvent(103, 1, EventCreated), depsTestEvent(104, 2, EventStarted)),
	}
	unitCases := []struct {
		name     string
		events   []Event
		wantStep Step
		wantOn   []ItemID
	}{
		{"created", []Event{EventCreated}, StepStart, []ItemID{21}},
		{"dispatched", []Event{EventCreated, EventDispatched}, StepStart, []ItemID{21}},
		{"returned", []Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventReturned}, StepStart, []ItemID{21}},
		{"reopened", []Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded, EventReopened}, StepStart, []ItemID{21}},
		{"approved", []Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved}, StepBoard, []ItemID{22}},
		{"unboarded", []Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventUnboarded}, StepBoard, []ItemID{22}},
		{"started", []Event{EventCreated, EventDispatched, EventStarted}, "", nil},
		{"submitted", []Event{EventCreated, EventDispatched, EventStarted, EventSubmitted}, "", nil},
		{"boarded", []Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded}, "", nil},
		{"landed", []Event{EventCreated, EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded}, "", nil},
		{"completed", []Event{EventCreated, EventCompleted}, "", nil},
		{"withdrawn", []Event{EventCreated, EventWithdrawn}, "", nil},
	}
	for _, tc := range unitCases {
		t.Run("unit "+tc.name, func(t *testing.T) {
			b := book{Items: map[ItemID]bookItem{}, Deps: deps}
			for _, it := range items {
				b.Items[it.ID] = it
			}
			b.Items[12] = depsTestItem(12, KindUnit, mk(tc.events...)...)
			got := derive(b, 12)
			if tc.wantStep == "" {
				if got.Blocked != nil {
					t.Fatalf("Blocked = %+v, want nil", got.Blocked)
				}
				return
			}
			if got.Blocked == nil {
				t.Fatalf("Blocked = nil, want step %q", tc.wantStep)
			}
			if got.Blocked.Step != tc.wantStep {
				t.Fatalf("Step = %q, want %q", got.Blocked.Step, tc.wantStep)
			}
			var ons []ItemID
			for _, d := range got.Blocked.Dependencies {
				ons = append(ons, d.On)
			}
			if !reflect.DeepEqual(ons, tc.wantOn) {
				t.Fatalf("Dependencies On = %v, want %v", ons, tc.wantOn)
			}
		})
	}

	wantUnit := depsTestItem(30, KindUnit,
		depsTestEvent(200, 1, EventCreated),
		depsTestDispatched(201, 2, 7),
	)
	workItemCases := []struct {
		name     string
		events   []Event
		wantStep Step
	}{
		{"created", []Event{EventCreated}, StepStart},
		{"reopened", []Event{EventCreated, EventWithdrawn, EventReopened}, StepStart},
		{"started", []Event{EventCreated, EventStarted}, ""},
		{"completed", []Event{EventCreated, EventCompleted}, ""},
		{"withdrawn", []Event{EventCreated, EventWithdrawn}, ""},
	}
	for _, tc := range workItemCases {
		t.Run("work item "+tc.name, func(t *testing.T) {
			b := depsTestBook(depsTestItem(21, KindUnit, depsTestEvent(101, 1, EventCreated)),
				depsTestItem(22, KindUnit, depsTestEvent(102, 1, EventCreated)),
				depsTestItem(23, KindUnit, depsTestEvent(103, 1, EventCreated), depsTestEvent(104, 2, EventStarted)),
				wantUnit)
			b.Deps = deps
			wi := depsTestItem(12, KindWorkItem, mk(tc.events...)...)
			wi.Parent = 30
			b.Items[12] = wi
			got := derive(b, 12)
			if tc.wantStep == "" {
				if got.Blocked != nil {
					t.Fatalf("Blocked = %+v, want nil", got.Blocked)
				}
				return
			}
			if got.Blocked == nil || got.Blocked.Step != tc.wantStep {
				t.Fatalf("Blocked = %+v, want step %q", got.Blocked, tc.wantStep)
			}
			if len(got.Blocked.Dependencies) != 1 || got.Blocked.Dependencies[0].On != 21 {
				t.Fatalf("Dependencies = %+v, want only On 21", got.Blocked.Dependencies)
			}
		})
	}

	t.Run("task not blocked", func(t *testing.T) {
		b := depsTestBook(depsTestItem(21, KindUnit, depsTestEvent(101, 1, EventCreated)),
			depsTestItem(12, KindTask, depsTestEvent(1, 1, EventCreated)))
		b.Deps = []bookDep{{Waiter: 12, On: 21, Until: EventStarted, Blocks: StepStart, Reason: "wait"}}
		got := derive(b, 12)
		if got.Blocked != nil {
			t.Fatalf("Blocked = %+v, want nil for task", got.Blocked)
		}
	})
}

// TestDeriveDepsBlockedSince checks Blocked.Since from step entry and UnmetSince, including unchanged dispatch.
func TestDeriveDepsBlockedSince(t *testing.T) {
	waitedStart := depsTestItem(21, KindUnit, depsTestEvent(101, 1, EventCreated))
	waitedBoard := depsTestItem(22, KindUnit, depsTestEvent(102, 1, EventCreated))
	startDep := bookDep{Waiter: 12, On: 21, Until: EventStarted, Blocks: StepStart, Reason: "wait"}
	boardDep := bookDep{Waiter: 12, On: 22, Until: EventLanded, Blocks: StepBoard, Reason: "wait"}
	mk := func(evs ...bookEvent) bookItem {
		item := depsTestItem(12, KindUnit, evs...)
		return item
	}

	cases := []struct {
		name       string
		item       bookItem
		dep        bookDep
		unmetSince map[Step]time.Time
		want       time.Time
	}{
		{"created entry", mk(depsTestEvent(1, 1, EventCreated)), startDep, nil, depsTestTime(1)},
		{"dispatched keeps creation time", mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
		), startDep, nil, depsTestTime(1)},
		{"reopened then dispatched uses reopen", mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
			depsTestEvent(3, 3, EventWithdrawn),
			depsTestEvent(4, 4, EventReopened),
			depsTestDispatched(5, 5, 6),
		), startDep, nil, depsTestTime(4)},
		{"returned entry", mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
			depsTestEvent(3, 3, EventStarted),
			depsTestEvent(4, 4, EventSubmitted),
			depsTestEvent(5, 5, EventReturned),
		), startDep, nil, depsTestTime(5)},
		{"approved entry", mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
			depsTestEvent(3, 3, EventStarted),
			depsTestEvent(4, 4, EventSubmitted),
			depsTestEvent(5, 5, EventApproved),
		), boardDep, nil, depsTestTime(5)},
		{"unboarded entry", mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
			depsTestEvent(3, 3, EventStarted),
			depsTestEvent(4, 4, EventSubmitted),
			depsTestEvent(5, 5, EventApproved),
			depsTestEvent(6, 6, EventBoarded),
			depsTestEvent(7, 7, EventUnboarded),
		), boardDep, nil, depsTestTime(7)},
		{"later unmet since wins", mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
		), startDep, map[Step]time.Time{StepStart: depsTestTime(4)}, depsTestTime(4)},
		{"earlier unmet since ignored", mk(
			depsTestEvent(1, 3, EventCreated),
			depsTestDispatched(2, 4, 5),
		), startDep, map[Step]time.Time{StepStart: depsTestTime(1)}, depsTestTime(3)},
		{"other step unmet since ignored", mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
		), startDep, map[Step]time.Time{StepBoard: depsTestTime(9)}, depsTestTime(1)},
		{"board unmet later than approval", mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
			depsTestEvent(3, 3, EventStarted),
			depsTestEvent(4, 4, EventSubmitted),
			depsTestEvent(5, 5, EventApproved),
		), boardDep, map[Step]time.Time{StepBoard: depsTestTime(6)}, depsTestTime(6)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := depsTestBook(tc.item, waitedStart, waitedBoard)
			b.Deps = []bookDep{tc.dep}
			b.Items[tc.item.ID] = bookItem{
				ID: tc.item.ID, Kind: tc.item.Kind, Parent: tc.item.Parent,
				Events: tc.item.Events, UnmetSince: tc.unmetSince,
			}
			got := derive(b, 12)
			if got.Blocked == nil {
				t.Fatalf("Blocked = nil, want Since %v", tc.want)
			}
			if !got.Blocked.Since.Equal(tc.want) {
				t.Fatalf("Since = %v, want %v", got.Blocked.Since, tc.want)
			}
		})
	}

	t.Run("repeated dispatch retimes step but not Since", func(t *testing.T) {
		item := mk(
			depsTestEvent(1, 1, EventCreated),
			depsTestDispatched(2, 2, 5),
			depsTestDispatched(3, 5, 6),
		)
		b := depsTestBook(item, waitedStart)
		b.Deps = []bookDep{startDep}
		got := derive(b, 12)
		if !got.StepStartedAt.Equal(depsTestTime(5)) {
			t.Fatalf("StepStartedAt = %v, want %v", got.StepStartedAt, depsTestTime(5))
		}
		if got.Blocked == nil || !got.Blocked.Since.Equal(depsTestTime(1)) {
			t.Fatalf("Blocked = %+v, want Since %v", got.Blocked, depsTestTime(1))
		}
	})

	t.Run("work item unit dispatch does not reset Since", func(t *testing.T) {
		unit := depsTestItem(13, KindUnit,
			depsTestEvent(100, 0, EventCreated),
			depsTestDispatched(101, 2, 5),
			depsTestDispatched(102, 5, 6),
		)
		wi := depsTestItem(12, KindWorkItem, depsTestEvent(1, 1, EventCreated))
		wi.Parent = 13
		b := depsTestBook(unit, wi, waitedStart)
		b.Deps = []bookDep{startDep}
		got := derive(b, 12)
		if got.Blocked == nil || !got.Blocked.Since.Equal(depsTestTime(1)) {
			t.Fatalf("Blocked = %+v, want Since %v", got.Blocked, depsTestTime(1))
		}
	})
}

// TestDeriveDepsOrder checks stable ordering of Deps and Blocking.Dependencies.
func TestDeriveDepsOrder(t *testing.T) {
	deps := []bookDep{
		{Waiter: 12, On: 11, Until: EventLanded, Blocks: StepStart, Reason: "a"},
		{Waiter: 12, On: 11, Until: EventStarted, Blocks: StepStart, Reason: "b"},
		{Waiter: 12, On: 15, Until: EventCompleted, Blocks: StepStart, Reason: "c"},
		{Waiter: 12, On: 10, Until: EventBoarded, Blocks: StepBoard, Reason: "j"},
		{Waiter: 12, On: 11, Until: EventApproved, Blocks: StepStart, Reason: "d"},
		{Waiter: 12, On: 10, Until: EventStarted, Blocks: StepStart, Reason: "e"},
		{Waiter: 12, On: 11, Until: EventSubmitted, Blocks: StepStart, Reason: "f"},
		{Waiter: 12, On: 11, Until: EventBoarded, Blocks: StepStart, Reason: "g"},
		{Waiter: 12, On: 11, Until: EventCompleted, Blocks: StepStart, Reason: "h"},
		{Waiter: 12, On: 11, Until: EventLanded, Blocks: StepBoard, Reason: "i"},
	}
	original := append([]bookDep(nil), deps...)
	b := depsTestBook(
		depsTestItem(10, KindUnit, depsTestEvent(1, 1, EventCreated)),
		depsTestItem(11, KindUnit, depsTestEvent(2, 1, EventCreated)),
		depsTestItem(15, KindUnit, depsTestEvent(3, 1, EventCreated)),
		depsTestItem(12, KindUnit, depsTestEvent(4, 1, EventCreated)),
	)
	b.Deps = deps
	got := derive(b, 12)
	want := []Dependency{
		{On: 10, Until: EventStarted, Blocks: StepStart, Reason: "e"},
		{On: 11, Until: EventStarted, Blocks: StepStart, Reason: "b"},
		{On: 11, Until: EventSubmitted, Blocks: StepStart, Reason: "f"},
		{On: 11, Until: EventApproved, Blocks: StepStart, Reason: "d"},
		{On: 11, Until: EventBoarded, Blocks: StepStart, Reason: "g"},
		{On: 11, Until: EventLanded, Blocks: StepStart, Reason: "a"},
		{On: 11, Until: EventCompleted, Blocks: StepStart, Reason: "h"},
		{On: 15, Until: EventCompleted, Blocks: StepStart, Reason: "c"},
		{On: 10, Until: EventBoarded, Blocks: StepBoard, Reason: "j"},
		{On: 11, Until: EventLanded, Blocks: StepBoard, Reason: "i"},
	}
	if !reflect.DeepEqual(got.Deps, want) {
		t.Fatalf("Deps = %+v, want %+v", got.Deps, want)
	}
	if got.Blocked == nil {
		t.Fatalf("Blocked = nil, want blocked at start")
	}
	if !reflect.DeepEqual(got.Blocked.Dependencies, want[:8]) {
		t.Fatalf("Blocking.Dependencies = %+v, want %+v", got.Blocked.Dependencies, want[:8])
	}
	if !got.Blocked.Since.Equal(depsTestTime(1)) {
		t.Fatalf("Since = %v, want %v", got.Blocked.Since, depsTestTime(1))
	}
	if !reflect.DeepEqual(b.Deps, original) {
		t.Fatalf("input deps mutated")
	}
	again := derive(b, 12)
	if !reflect.DeepEqual(again, got) {
		t.Fatalf("repeated derive differs: %+v vs %+v", again, got)
	}
}

// TestDeriveDepsMissingEntries checks panic messages for missing items and units.
func TestDeriveDepsMissingEntries(t *testing.T) {
	empty := book{Items: map[ItemID]bookItem{}}
	depsTestExpectPanicContaining(t, "42", func() {
		deriveDeps(empty, 42)
	})
	depsTestExpectPanicContaining(t, "42", func() {
		stepMet(empty, 42, StepStart)
	})
	waiter := depsTestItem(5, KindUnit, depsTestEvent(1, 1, EventCreated))
	withMissingOn := depsTestBook(waiter)
	withMissingOn.Deps = []bookDep{{Waiter: 5, On: 77, Until: EventLanded, Blocks: StepBoard}}
	depsTestExpectPanicContaining(t, "77", func() {
		deriveDeps(withMissingOn, 5)
	})
	wi := depsTestItem(6, KindWorkItem, depsTestEvent(2, 1, EventCreated))
	wi.Parent = 88
	withMissingUnit := depsTestBook(waiter, wi)
	withMissingUnit.Deps = []bookDep{{Waiter: 5, On: 6, Until: EventCompleted, Blocks: StepStart}}
	depsTestExpectPanicContaining(t, "88", func() {
		deriveDeps(withMissingUnit, 5)
	})
}

// TestDeriveCycleFixedCases checks the two L0 cycle rows from the fixed test cases.
func TestDeriveCycleFixedCases(t *testing.T) {
	t.Run("work item waits for awaited landing and unit waits for approval", func(t *testing.T) {
		u12 := depsTestCycleItem(12, KindUnit, 0)
		w13 := depsTestCycleItem(13, KindWorkItem, 12)
		u14 := depsTestCycleItem(14, KindUnit, 0)
		deps := []bookDep{
			{Waiter: 13, On: 14, Until: EventLanded, Blocks: StepStart, Reason: "wait"},
			{Waiter: 14, On: 12, Until: EventApproved, Blocks: StepStart, Reason: "wait"},
		}
		b := depsTestBook(u12, w13, u14)
		got, ok := cycle(b, deps)
		if !ok {
			t.Fatalf("cycle = false, want true")
		}
		want := []ItemID{13, 14}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("cycle = %v, want %v", got, want)
		}
		b.Deps = deps
		gotAgain, okAgain := cycle(b, nil)
		if !okAgain || !reflect.DeepEqual(gotAgain, want) {
			t.Fatalf("cycle from book deps = %v, %v, want %v, true", gotAgain, okAgain, want)
		}
	})

	t.Run("unit waits for landing and unit waits for work item completion", func(t *testing.T) {
		u12 := depsTestCycleItem(12, KindUnit, 0)
		w13 := depsTestCycleItem(13, KindWorkItem, 12)
		u14 := depsTestCycleItem(14, KindUnit, 0)
		deps := []bookDep{
			{Waiter: 12, On: 14, Until: EventLanded, Blocks: StepStart, Reason: "wait"},
			{Waiter: 14, On: 13, Until: EventCompleted, Blocks: StepStart, Reason: "wait"},
		}
		b := depsTestBook(u12, w13, u14)
		b.Deps = deps
		got, ok := cycle(b, nil)
		if !ok {
			t.Fatalf("cycle = false, want true")
		}
		want := []ItemID{12, 14, 13}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("cycle = %v, want %v", got, want)
		}
	})
}

// TestDeriveCycleRules checks each connection rule that can be isolated with a cycle example.
func TestDeriveCycleRules(t *testing.T) {
	t.Run("work item start waits for its unit start", func(t *testing.T) {
		u := depsTestCycleItem(12, KindUnit, 0)
		w := depsTestCycleItem(13, KindWorkItem, 12)
		deps := []bookDep{{Waiter: 12, On: 13, Until: EventStarted, Blocks: StepStart, Reason: "wait"}}
		testBook := depsTestBook(u, w)
		got, ok := cycle(testBook, deps)
		if !ok || !reflect.DeepEqual(got, []ItemID{12, 13}) {
			t.Fatalf("cycle = %v, %v, want [12 13], true", got, ok)
		}
	})

	t.Run("dependency connects to target start", func(t *testing.T) {
		a := depsTestCycleItem(1, KindUnit, 0)
		bItem := depsTestCycleItem(2, KindUnit, 0)
		deps := []bookDep{
			{Waiter: 1, On: 2, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
			{Waiter: 2, On: 1, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		}
		testBook := depsTestBook(a, bItem)
		got, ok := cycle(testBook, deps)
		if !ok || !reflect.DeepEqual(got, []ItemID{1, 2}) {
			t.Fatalf("cycle = %v, %v, want [1 2], true", got, ok)
		}
	})

	for _, until := range []Event{EventBoarded, EventLanded} {
		t.Run("dependency connects to target board for "+string(until), func(t *testing.T) {
			s := depsTestCycleItem(21, KindUnit, 0)
			tUnit := depsTestCycleItem(22, KindUnit, 0)
			x := depsTestCycleItem(23, KindUnit, 0)
			deps := []bookDep{
				{Waiter: 21, On: 22, Until: until, Blocks: StepStart, Reason: "wait"},
				{Waiter: 22, On: 23, Until: EventStarted, Blocks: StepBoard, Reason: "wait"},
				{Waiter: 23, On: 21, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
			}
			testBook := depsTestBook(s, tUnit, x)
			got, ok := cycle(testBook, deps)
			if !ok || !reflect.DeepEqual(got, []ItemID{21, 22, 23}) {
				t.Fatalf("cycle = %v, %v, want [21 22 23], true", got, ok)
			}
		})
	}

	t.Run("task completion waits for each unit", func(t *testing.T) {
		task := depsTestCycleItem(30, KindTask, 0)
		unit := depsTestCycleItem(31, KindUnit, 30)
		deps := []bookDep{{Waiter: 31, On: 30, Until: EventCompleted, Blocks: StepStart, Reason: "wait"}}
		testBook := depsTestBook(task, unit)
		got, ok := cycle(testBook, deps)
		if !ok || !reflect.DeepEqual(got, []ItemID{31}) {
			t.Fatalf("cycle = %v, %v, want [31], true", got, ok)
		}
	})

	workItemWaits := []Event{EventSubmitted, EventApproved, EventCompleted}
	for _, until := range workItemWaits {
		t.Run("unit wait connects to its work items for "+string(until), func(t *testing.T) {
			unit := depsTestCycleItem(40, KindUnit, 0)
			wi := depsTestCycleItem(41, KindWorkItem, 40)
			deps := []bookDep{{Waiter: 41, On: 40, Until: until, Blocks: StepStart, Reason: "wait"}}
			testBook := depsTestBook(unit, wi)
			got, ok := cycle(testBook, deps)
			if !ok || !reflect.DeepEqual(got, []ItemID{41}) {
				t.Fatalf("cycle = %v, %v, want [41], true", got, ok)
			}
		})
	}

	t.Run("unit wait does not connect to work items for started", func(t *testing.T) {
		unit := depsTestCycleItem(40, KindUnit, 0)
		wi := depsTestCycleItem(41, KindWorkItem, 40)
		deps := []bookDep{{Waiter: 41, On: 40, Until: EventStarted, Blocks: StepStart, Reason: "wait"}}
		testBook := depsTestBook(unit, wi)
		if got, ok := cycle(testBook, deps); ok {
			t.Fatalf("cycle = %v, %v, want false", got, ok)
		}
	})

	t.Run("unit board connects to its work items", func(t *testing.T) {
		task := depsTestCycleItem(60, KindTask, 0)
		unit := depsTestCycleItem(61, KindUnit, 60)
		wi := depsTestCycleItem(62, KindWorkItem, 61)
		x := depsTestCycleItem(63, KindUnit, 0)
		deps := []bookDep{
			{Waiter: 63, On: 60, Until: EventCompleted, Blocks: StepStart, Reason: "wait"},
			{Waiter: 62, On: 63, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		}
		testBook := depsTestBook(task, unit, wi, x)
		got, ok := cycle(testBook, deps)
		if !ok || !reflect.DeepEqual(got, []ItemID{61, 62, 63}) {
			t.Fatalf("cycle = %v, %v, want [61 62 63], true", got, ok)
		}
	})

	t.Run("self dependency returns only itself", func(t *testing.T) {
		for _, until := range []Event{EventLanded, EventStarted} {
			unit := depsTestCycleItem(70, KindUnit, 0)
			deps := []bookDep{{Waiter: 70, On: 70, Until: until, Blocks: StepBoard, Reason: "self"}}
			testBook := depsTestBook(unit)
			got, ok := cycle(testBook, deps)
			if !ok || !reflect.DeepEqual(got, []ItemID{70}) {
				t.Fatalf("until %q: cycle = %v, %v, want [70], true", until, got, ok)
			}
		}
	})
}

// TestDeriveCycleMutualWaitNoCycle checks that waiting for approval at start and landing at board is not a cycle.
func TestDeriveCycleMutualWaitNoCycle(t *testing.T) {
	a := depsTestCycleItem(1, KindUnit, 0)
	bItem := depsTestCycleItem(2, KindUnit, 0)
	deps := []bookDep{
		{Waiter: 1, On: 2, Until: EventApproved, Blocks: StepStart, Reason: "wait"},
		{Waiter: 2, On: 1, Until: EventLanded, Blocks: StepBoard, Reason: "wait"},
	}
	testBook := depsTestBook(a, bItem)
	if got, ok := cycle(testBook, deps); ok {
		t.Fatalf("cycle = %v, true, want false", got)
	}

	deps[0].Until = EventLanded
	if got, ok := cycle(testBook, deps); !ok || !reflect.DeepEqual(got, []ItemID{1, 2}) {
		t.Fatalf("waiter for landing at start: cycle = %v, %v, want [1 2], true", got, ok)
	}
}

// TestDeriveCycleEndedItemsExcluded checks that ended items and their dependencies do not form cycles.
func TestDeriveCycleEndedItemsExcluded(t *testing.T) {
	t.Run("ended unit dependencies ignored", func(t *testing.T) {
		a := depsTestCycleItem(1, KindUnit, 0, EventCreated, EventWithdrawn)
		bItem := depsTestCycleItem(2, KindUnit, 0)
		deps := []bookDep{
			{Waiter: 1, On: 2, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
			{Waiter: 2, On: 1, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		}
		testBook := depsTestBook(a, bItem)
		if got, ok := cycle(testBook, deps); ok {
			t.Fatalf("cycle = %v, true, want false", got)
		}
	})

	t.Run("ended work item excluded from unit rules", func(t *testing.T) {
		unit := depsTestCycleItem(20, KindUnit, 0)
		wi := depsTestCycleItem(21, KindWorkItem, 20, EventCreated, EventCompleted)
		x := depsTestCycleItem(22, KindUnit, 0)
		deps := []bookDep{
			{Waiter: 22, On: 20, Until: EventApproved, Blocks: StepStart, Reason: "wait"},
			{Waiter: 21, On: 22, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
		}
		testBook := depsTestBook(unit, wi, x)
		if got, ok := cycle(testBook, deps); ok {
			t.Fatalf("cycle = %v, true, want false", got)
		}
	})

	t.Run("ended item self dependency ignored", func(t *testing.T) {
		unit := depsTestCycleItem(30, KindUnit, 0, EventCreated, EventWithdrawn)
		deps := []bookDep{{Waiter: 30, On: 30, Until: EventStarted, Blocks: StepStart, Reason: "self"}}
		testBook := depsTestBook(unit)
		if got, ok := cycle(testBook, deps); ok {
			t.Fatalf("cycle = %v, true, want false", got)
		}
	})
}

// TestDeriveCycleReopenCompletesCycle checks that an open unit waiting for its ended task forms a cycle only after the task is reopened.
func TestDeriveCycleReopenCompletesCycle(t *testing.T) {
	unit := depsTestCycleItem(3, KindUnit, 2)
	deps := []bookDep{{Waiter: 3, On: 2, Until: EventCompleted, Blocks: StepStart, Reason: "wait"}}
	endedTask := depsTestCycleItem(2, KindTask, 0, EventCreated, EventWithdrawn)
	if got, ok := cycle(depsTestBook(endedTask, unit), deps); ok {
		t.Fatalf("cycle while task ended = %v, true, want false", got)
	}
	reopenedTask := depsTestCycleItem(2, KindTask, 0, EventCreated, EventWithdrawn, EventReopened)
	got, ok := cycle(depsTestBook(reopenedTask, unit), deps)
	if !ok || !reflect.DeepEqual(got, []ItemID{3}) {
		t.Fatalf("cycle after task reopened = %v, %v, want [3], true", got, ok)
	}
}

// TestDeriveCycleProperties checks determinism, extra items, and input preservation.
func TestDeriveCycleProperties(t *testing.T) {
	u12 := depsTestCycleItem(12, KindUnit, 0)
	w13 := depsTestCycleItem(13, KindWorkItem, 12)
	u14 := depsTestCycleItem(14, KindUnit, 0)
	deps := []bookDep{
		{Waiter: 12, On: 14, Until: EventLanded, Blocks: StepStart, Reason: "wait"},
		{Waiter: 14, On: 13, Until: EventCompleted, Blocks: StepStart, Reason: "wait"},
	}
	testBook := depsTestBook(u12, w13, u14)
	testBook.Deps = append([]bookDep(nil), deps...)
	beforeItems := make(map[ItemID]bookItem, len(testBook.Items))
	for id, it := range testBook.Items {
		beforeItems[id] = it
	}
	beforeDeps := append([]bookDep(nil), testBook.Deps...)

	want := []ItemID{12, 14, 13}
	for i := 0; i < 5; i++ {
		got, ok := cycle(testBook, deps)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("iteration %d: cycle = %v, %v, want %v, true", i, got, ok, want)
		}
	}

	extra := depsTestBook(u12, w13, u14,
		depsTestCycleItem(90, KindUnit, 0),
		depsTestCycleItem(91, KindTask, 0),
	)
	extra.Deps = append([]bookDep(nil), deps...)
	got, ok := cycle(extra, deps)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("with extra items: cycle = %v, %v, want %v, true", got, ok, want)
	}
	if !reflect.DeepEqual(testBook.Deps, beforeDeps) {
		t.Fatalf("input deps mutated")
	}
	for id, wantItem := range beforeItems {
		if !reflect.DeepEqual(testBook.Items[id], wantItem) {
			t.Fatalf("input item %d mutated", id)
		}
	}
}
