package ledger

import (
	"reflect"
	"sort"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

type referenceStatusAtItem struct {
	dispatched    bool
	haveCreated   bool
	haveStatus    bool
	status        Event
	statusID      EventID
	since         time.Time
	sentForReview bool
}

func referenceStatusAt(t *testing.T, tx *gorm.DB, project external.ProjectID, at time.Time) []ItemState {
	t.Helper()
	var rows []eventRow
	err := tx.Table("events").
		Select("events.*").
		Joins("JOIN items ON items.id = events.item_id").
		Where("items.project_id = ? AND events.deleted_at IS NULL", project).
		Where(eventDisplayTimeExpr+" < ?", at.UTC()).
		Order(eventDisplayTimeExpr + " ASC, events.id ASC").
		Find(&rows).Error
	if err != nil {
		t.Fatalf("reference StatusAt load: %v", err)
	}
	states := make(map[ItemID]*referenceStatusAtItem)
	for _, row := range rows {
		state := states[row.ItemID]
		if state == nil {
			state = &referenceStatusAtItem{}
			states[row.ItemID] = state
		}
		changed := false
		switch row.Event {
		case EventReplanned:
		case EventDispatched:
			changed = !state.dispatched
			state.dispatched = true
		case EventCreated, EventReopened:
			changed = true
			state.dispatched = false
		default:
			changed = true
		}
		if row.Event == EventCreated {
			state.haveCreated = true
		}
		if row.Event == EventCreated || row.Event == EventReopened {
			state.sentForReview = false
		}
		if row.Event == EventSubmitted || row.Event == EventApproved {
			state.sentForReview = true
		}
		if changed {
			state.haveStatus = true
			state.status = row.Event
			state.statusID = row.ID
			state.since = eventDisplayTime(row)
		}
	}
	entries := make([]statusAtEntry, 0, len(states))
	for itemID, state := range states {
		if !state.haveCreated || !state.haveStatus || deriveStatusEnded(state.status) {
			continue
		}
		rework := state.status == EventReturned ||
			(state.status == EventStarted && state.sentForReview)
		entries = append(entries, statusAtEntry{
			state: ItemState{
				Item:   itemID,
				Status: state.status,
				Since:  state.since,
				Rework: rework,
			},
			statusID: state.statusID,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].state.Since.Equal(entries[j].state.Since) {
			return entries[i].state.Since.Before(entries[j].state.Since)
		}
		return entries[i].statusID < entries[j].statusID
	})
	out := make([]ItemState, len(entries))
	for i, entry := range entries {
		out[i] = entry.state
	}
	return out
}

// TestStatusAtMatchesReferenceOnMixedEvents compares the streaming StatusAt
// derivation with the full event scan on replanned, repeated dispatched,
// deleted, reopened, ended, occurrence-ordered and other-project events.
func TestStatusAtMatchesReferenceOnMixedEvents(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	start := e.f.clock.Now()

	addItem := func(name string) ItemID {
		id := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: name})
		return id
	}
	// item with a redundant dispatch after submission and a replanned event.
	redundant := addItem("redundant")
	e.event("architect", newEvent{Item: redundant, Event: EventCreated})
	e.event("architect", newEvent{Item: redundant, Event: EventDispatched, Assignee: e.engineer1})
	e.event("architect", newEvent{Item: redundant, Event: EventDispatched, Assignee: e.engineer1})
	e.event("engineer-1", newEvent{Item: redundant, Event: EventSubmitted})
	e.event("architect", newEvent{Item: redundant, Event: EventDispatched, Assignee: e.engineer1})
	e.event("engineer-1", newEvent{Item: redundant, Event: EventReplanned})

	// item reopened after landing, then dispatched again.
	reopened := addItem("reopened")
	e.event("architect", newEvent{Item: reopened, Event: EventCreated})
	e.event("engineer-1", newEvent{Item: reopened, Event: EventSubmitted})
	e.event("architect", newEvent{Item: reopened, Event: EventLanded, Commit: "abc"})
	e.event("architect", newEvent{Item: reopened, Event: EventReopened})
	e.event("architect", newEvent{Item: reopened, Event: EventDispatched, Assignee: e.engineer1})
	e.event("architect", newEvent{Item: reopened, Event: EventDispatched, Assignee: e.engineer1})

	// item whose dispatch was deleted and whose started event was backdated.
	deletedDispatch := addItem("deleted dispatch")
	e.event("architect", newEvent{Item: deletedDispatch, Event: EventCreated})
	removed := e.event("architect", newEvent{Item: deletedDispatch, Event: EventDispatched, Assignee: e.engineer1})
	e.deleteEvent(removed, "architect", "mistake")
	e.event("engineer-1", newEvent{
		Item: deletedDispatch, Event: EventStarted, OccurredAt: start.Add(5 * time.Minute),
	})

	// item with only a deleted creation, and a landed item.
	deletedCreated := addItem("deleted created")
	created := e.event("architect", newEvent{Item: deletedCreated, Event: EventCreated})
	e.deleteEvent(created, "architect", "mistake")
	ended := addItem("ended")
	e.event("architect", newEvent{Item: ended, Event: EventCreated})
	e.event("architect", newEvent{Item: ended, Event: EventCompleted})

	// item in another project must not leak into the app result.
	other := queryAddItem(t, e.f, itemRow{ProjectID: e.web, Kind: KindUnit, Title: "other"})
	e.event("web-architect", newEvent{Item: other, Event: EventCreated})

	// item established only after the cutoff.
	future := addItem("future")
	futureAt := start.Add(2 * time.Hour)
	e.event("architect", newEvent{Item: future, Event: EventCreated, OccurredAt: futureAt})

	at := start.Add(30 * time.Minute)
	got, err := e.f.svc.StatusAt(e.f.db, e.app, at)
	if err != nil {
		t.Fatalf("StatusAt: %v", err)
	}
	want := referenceStatusAt(t, e.f.db, e.app, at)
	if len(got) != len(want) {
		t.Fatalf("StatusAt returned %d states, reference returned %d: got %+v want %+v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("state[%d] = %+v, reference %+v", i, got[i], want[i])
		}
	}
}

// TestEventsBetweenChangesStatusForDispatchAndReplanned checks the optimized
// ChangesStatus flags for repeated dispatches, replanned events, reopening and
// deleted events against the event history.
func TestEventsBetweenChangesStatusForDispatchAndReplanned(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "flags"})
	t0 := e.f.clock.Now()
	created := e.event("architect", newEvent{Item: unit, Event: EventCreated})
	removed := e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.engineer1})
	e.deleteEvent(removed, "architect", "mistake")
	betweenAdvance(e, time.Minute)
	replanned := e.event("engineer-1", newEvent{Item: unit, Event: EventReplanned})
	betweenAdvance(e, time.Minute)
	firstDispatch := e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.engineer1})
	betweenAdvance(e, time.Minute)
	secondDispatch := e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.engineer1})
	betweenAdvance(e, time.Minute)
	reopened := e.event("architect", newEvent{Item: unit, Event: EventReopened})
	betweenAdvance(e, time.Minute)
	thirdDispatch := e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.engineer1})
	betweenAdvance(e, time.Minute)
	submitted := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted})
	betweenAdvance(e, time.Minute)
	fourthDispatch := e.event("architect", newEvent{Item: unit, Event: EventDispatched, Assignee: e.engineer1})

	records, next, err := e.f.svc.EventsBetween(e.f.db, e.app, t0, e.f.clock.Now().Add(time.Minute), nil, 100)
	if err != nil {
		t.Fatalf("EventsBetween: %v", err)
	}
	if next != nil {
		t.Fatalf("next = %+v, want nil", next)
	}
	changed := make(map[EventID]bool, len(records))
	for _, record := range records {
		changed[record.ID] = record.ChangesStatus
	}
	want := map[EventID]bool{
		created:        true,
		replanned:      false,
		firstDispatch:  true,
		secondDispatch: false,
		reopened:       true,
		thirdDispatch:  true,
		submitted:      true,
		fourthDispatch: false,
	}
	for id, wantChanged := range want {
		gotChanged, ok := changed[id]
		if !ok {
			t.Errorf("event %d missing from EventsBetween", id)
			continue
		}
		if gotChanged != wantChanged {
			t.Errorf("event %d ChangesStatus = %v, want %v", id, gotChanged, wantChanged)
		}
	}
	if _, ok := changed[removed]; ok {
		t.Errorf("deleted event %d appeared in EventsBetween", removed)
	}
}

// TestStatusAndEventsBetweenMatchesSeparateReads checks that the combined
// replay read returns the same states, event page and cursor as separate
// StatusAt and EventsBetween calls across boundaries, limits, replanned and
// dispatched events, occurrence ordering, deletions and other projects.
func TestStatusAndEventsBetweenMatchesSeparateReads(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	unitA := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "combined a"})
	unitB := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "combined b"})
	unitC := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "combined c"})
	other := queryAddItem(t, e.f, itemRow{ProjectID: e.web, Kind: KindUnit, Title: "combined other"})
	e.f.clock.Advance(2 * time.Hour)

	at := func(offset time.Duration) time.Time { return base.Add(offset) }
	ev := func(item ItemID, offset time.Duration, event Event, occurred bool, extra func(*newEvent)) EventID {
		t.Helper()
		args := newEvent{Item: item, Event: event}
		if occurred {
			args.OccurredAt = at(offset)
		}
		if extra != nil {
			extra(&args)
		}
		return e.event("architect", args)
	}

	ev(unitA, 0, EventCreated, true, nil)
	ev(unitA, 5*time.Minute, EventDispatched, true, func(n *newEvent) { n.Assignee = e.engineer1 })
	ev(unitA, 8*time.Minute, EventDispatched, true, func(n *newEvent) { n.Assignee = e.engineer1 })
	ev(unitA, 20*time.Minute, EventSubmitted, true, nil)
	ev(unitA, 25*time.Minute, EventDispatched, true, func(n *newEvent) { n.Assignee = e.engineer1 })
	ev(unitA, 30*time.Minute, EventReplanned, true, nil)
	removed := ev(unitA, 31*time.Minute, EventStarted, true, nil)
	e.deleteEvent(removed, "architect", "removed")
	ev(unitA, 32*time.Minute, EventReturned, true, nil)

	ev(unitB, time.Minute, EventCreated, true, nil)
	ev(unitB, 2*time.Minute, EventSubmitted, true, nil)
	ev(unitB, 3*time.Minute, EventLanded, true, func(n *newEvent) { n.Commit = "abc" })
	ev(unitB, 10*time.Minute, EventReopened, true, nil)
	unitBDispatch := ev(unitB, 40*time.Minute, EventDispatched, true, func(n *newEvent) { n.Assignee = e.engineer1 })

	ev(unitC, 18*time.Minute, EventCreated, true, nil)
	ev(unitC, 22*time.Minute, EventReplanned, true, nil)
	unitCStarted := ev(unitC, 40*time.Minute, EventStarted, true, nil)
	ev(other, 19*time.Minute, EventCreated, true, nil)

	cases := []struct {
		name  string
		from  time.Time
		to    time.Time
		limit int
	}{
		{name: "full window", from: at(15 * time.Minute), to: at(50 * time.Minute), limit: 100},
		{name: "limit before tie", from: at(15 * time.Minute), to: at(50 * time.Minute), limit: 2},
		{name: "tie group first page", from: at(40 * time.Minute), to: at(50 * time.Minute), limit: 1},
		{name: "before first event", from: at(-time.Minute), to: at(10 * time.Minute), limit: 100},
		{name: "empty window", from: at(50 * time.Minute), to: at(60 * time.Minute), limit: 100},
		{name: "inverted range", from: at(30 * time.Minute), to: at(20 * time.Minute), limit: 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			states, records, next, err := e.f.svc.StatusAndEventsBetween(e.f.db, e.app, tc.from, tc.to, tc.limit)
			if err != nil {
				t.Fatalf("StatusAndEventsBetween: %v", err)
			}
			wantStates, err := e.f.svc.StatusAt(e.f.db, e.app, tc.from)
			if err != nil {
				t.Fatalf("StatusAt: %v", err)
			}
			wantRecords, wantNext, err := e.f.svc.EventsBetween(e.f.db, e.app, tc.from, tc.to, nil, tc.limit)
			if err != nil {
				t.Fatalf("EventsBetween: %v", err)
			}
			if !reflect.DeepEqual(states, wantStates) {
				t.Errorf("states = %+v, want %+v", states, wantStates)
			}
			if !reflect.DeepEqual(records, wantRecords) {
				t.Errorf("records = %+v, want %+v", records, wantRecords)
			}
			if !reflect.DeepEqual(next, wantNext) {
				t.Errorf("next = %+v, want %+v", next, wantNext)
			}
		})
	}
	tieFrom, tieTo := at(40*time.Minute), at(50*time.Minute)
	states, records, next, err := e.f.svc.StatusAndEventsBetween(e.f.db, e.app, tieFrom, tieTo, 1)
	if err != nil {
		t.Fatalf("StatusAndEventsBetween tie first page: %v", err)
	}
	if len(records) != 1 || records[0].ID != unitBDispatch {
		t.Fatalf("tie first page records = %+v, want only event %d", records, unitBDispatch)
	}
	if display := betweenDisplay(records[0]); !display.Equal(tieFrom) {
		t.Errorf("tie first page display time = %v, want %v", display, tieFrom)
	}
	wantNext := &Cursor{At: tieFrom, ID: unitBDispatch}
	if next == nil || !next.At.Equal(wantNext.At) || next.ID != wantNext.ID {
		t.Fatalf("tie first page next = %+v, want %+v", next, wantNext)
	}
	wantStates := []ItemState{
		{Item: unitB, Status: EventReopened, Since: at(10 * time.Minute)},
		{Item: unitC, Status: EventCreated, Since: at(18 * time.Minute)},
		{Item: unitA, Status: EventReturned, Since: at(32 * time.Minute), Rework: true},
	}
	if !reflect.DeepEqual(states, wantStates) {
		t.Errorf("states at tie from = %+v, want %+v", states, wantStates)
	}
	rest, restNext, err := e.f.svc.EventsBetween(e.f.db, e.app, tieFrom, tieTo, next, 1)
	if err != nil {
		t.Fatalf("EventsBetween tie second page: %v", err)
	}
	if len(rest) != 1 || rest[0].ID != unitCStarted {
		t.Fatalf("tie second page records = %+v, want only event %d", rest, unitCStarted)
	}
	if display := betweenDisplay(rest[0]); !display.Equal(tieFrom) {
		t.Errorf("tie second page display time = %v, want %v", display, tieFrom)
	}
	if restNext != nil {
		t.Errorf("tie second page next = %+v, want nil", restNext)
	}
	for _, limit := range []int{0, -1} {
		limitStates, limitRecords, limitNext, err := e.f.svc.StatusAndEventsBetween(e.f.db, e.app, at(0), at(time.Hour), limit)
		loadTestCheckCode(t, err, apperr.InvalidArgument)
		if limitStates != nil || limitRecords != nil || limitNext != nil {
			t.Errorf("limit %d: states=%v records=%v next=%v, want nil results",
				limit, limitStates, limitRecords, limitNext)
		}
	}
}

// TestStatusAtAndEventsBetweenOrderBackfilledDispatchesByDisplayTime checks
// that out-of-order recorded dispatches are ordered by display time for
// ChangesStatus and final state, and that a deleted dispatch does not mask a
// following normal dispatch.
func TestStatusAtAndEventsBetweenOrderBackfilledDispatchesByDisplayTime(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	at := func(offset time.Duration) time.Time { return base.Add(offset) }

	outOfOrder := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "backfilled dispatch order"})
	e.event("architect", newEvent{Item: outOfOrder, Event: EventCreated})
	lateDispatch := e.event("architect", newEvent{
		Item: outOfOrder, Event: EventDispatched, Assignee: e.engineer1, OccurredAt: at(10 * time.Minute),
	})
	earlyDispatch := e.event("architect", newEvent{
		Item: outOfOrder, Event: EventDispatched, Assignee: e.engineer1, OccurredAt: at(5 * time.Minute),
	})

	deletedThenNormal := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "deleted then normal dispatch"})
	e.event("architect", newEvent{Item: deletedThenNormal, Event: EventCreated})
	removed := e.event("architect", newEvent{
		Item: deletedThenNormal, Event: EventDispatched, Assignee: e.engineer1, OccurredAt: at(2 * time.Minute),
	})
	e.deleteEvent(removed, "architect", "mistake")
	normalDispatch := e.event("architect", newEvent{
		Item: deletedThenNormal, Event: EventDispatched, Assignee: e.engineer1, OccurredAt: at(8 * time.Minute),
	})

	records, next, err := e.f.svc.EventsBetween(e.f.db, e.app, base, base.Add(time.Hour), nil, 100)
	if err != nil {
		t.Fatalf("EventsBetween: %v", err)
	}
	if next != nil {
		t.Fatalf("next = %+v, want nil", next)
	}
	changed := make(map[EventID]bool, len(records))
	for _, record := range records {
		changed[record.ID] = record.ChangesStatus
	}
	wantChanged := map[EventID]bool{
		earlyDispatch:  true,
		lateDispatch:   false,
		normalDispatch: true,
	}
	for id, want := range wantChanged {
		got, ok := changed[id]
		if !ok {
			t.Errorf("event %d missing from EventsBetween", id)
			continue
		}
		if got != want {
			t.Errorf("event %d ChangesStatus = %v, want %v", id, got, want)
		}
	}
	if _, ok := changed[removed]; ok {
		t.Errorf("deleted event %d appeared in EventsBetween", removed)
	}

	states, err := e.f.svc.StatusAt(e.f.db, e.app, base.Add(time.Hour))
	if err != nil {
		t.Fatalf("StatusAt: %v", err)
	}
	wantStates := []ItemState{
		{Item: outOfOrder, Status: EventDispatched, Since: at(5 * time.Minute)},
		{Item: deletedThenNormal, Status: EventDispatched, Since: at(8 * time.Minute)},
	}
	if !reflect.DeepEqual(states, wantStates) {
		t.Fatalf("states = %+v, want %+v", states, wantStates)
	}
}
