package ledger

import (
	"reflect"
	"testing"
	"time"
)

// TestQueryEventsSinceExplicitKindsAfterDeletes checks explicit-kind EventsSince
// derives status changes from the full undeleted history after dispatched,
// reopened and withdrawn events are deleted, matching the all-kinds scan.
func TestQueryEventsSinceExplicitKindsAfterDeletes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.sessions.add("arch", project)

	firstDispatchDeleted := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "first dispatch deleted"})
	createdA := f.event(t, "arch", newEvent{Item: firstDispatchDeleted, Event: EventCreated})
	dispatchedA1 := f.event(t, "arch", newEvent{Item: firstDispatchDeleted, Event: EventDispatched})
	queryAdvance(f, time.Minute)
	dispatchedA2 := f.event(t, "arch", newEvent{Item: firstDispatchDeleted, Event: EventDispatched})
	queryAdvance(f, time.Minute)

	reopenedDeleted := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "reopened deleted"})
	createdB := f.event(t, "arch", newEvent{Item: reopenedDeleted, Event: EventCreated})
	dispatchedB1 := f.event(t, "arch", newEvent{Item: reopenedDeleted, Event: EventDispatched})
	startedB := f.event(t, "arch", newEvent{Item: reopenedDeleted, Event: EventStarted})
	withdrawnB := f.event(t, "arch", newEvent{Item: reopenedDeleted, Event: EventWithdrawn})
	reopenedB := f.event(t, "arch", newEvent{Item: reopenedDeleted, Event: EventReopened})
	queryAdvance(f, time.Minute)
	dispatchedB2 := f.event(t, "arch", newEvent{Item: reopenedDeleted, Event: EventDispatched})
	queryAdvance(f, time.Minute)

	latestDispatchDeleted := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "latest dispatch deleted"})
	createdC := f.event(t, "arch", newEvent{Item: latestDispatchDeleted, Event: EventCreated})
	dispatchedC1 := f.event(t, "arch", newEvent{Item: latestDispatchDeleted, Event: EventDispatched})
	dispatchedC2 := f.event(t, "arch", newEvent{Item: latestDispatchDeleted, Event: EventDispatched})
	queryAdvance(f, time.Minute)

	withdrawnDeleted := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "withdrawn deleted"})
	createdD := f.event(t, "arch", newEvent{Item: withdrawnDeleted, Event: EventCreated})
	withdrawnD := f.event(t, "arch", newEvent{Item: withdrawnDeleted, Event: EventWithdrawn})
	queryAdvance(f, time.Minute)

	for _, id := range []EventID{dispatchedA1, reopenedB, dispatchedC2, withdrawnD} {
		res := f.call(t, "arch", "delete", map[string]any{
			"event": int64(id), "reason": "recorded by mistake",
		})
		if res.Status != 200 {
			t.Fatalf("delete event %d: status %d body %s", id, res.Status, res.Body)
		}
	}

	all := func() []EventRecord {
		t.Helper()
		records, err := f.svc.EventsSince(f.db, project, nil, time.Time{})
		if err != nil {
			t.Fatalf("EventsSince all kinds: %v", err)
		}
		return records
	}
	reference := func(kinds []Event) []EventRecord {
		t.Helper()
		want := make([]EventRecord, 0)
		for _, record := range all() {
			if len(kinds) == 0 {
				want = append(want, record)
				continue
			}
			for _, kind := range kinds {
				if record.Event == kind {
					want = append(want, record)
					break
				}
			}
		}
		return want
	}
	check := func(name string, kinds []Event) []EventRecord {
		t.Helper()
		got, err := f.svc.EventsSince(f.db, project, kinds, time.Time{})
		if err != nil {
			t.Fatalf("%s: EventsSince(%v): %v", name, kinds, err)
		}
		want := reference(kinds)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: EventsSince(%v) = %+v, want full-history filtering %+v", name, kinds, got, want)
		}
		return got
	}

	for _, tc := range []struct {
		name  string
		kinds []Event
	}{
		{"dispatched", []Event{EventDispatched}},
		{"reopened", []Event{EventReopened}},
		{"withdrawn", []Event{EventWithdrawn}},
		{"dispatched and reopened", []Event{EventDispatched, EventReopened}},
		{"common kinds", []Event{EventCreated, EventDispatched, EventStarted, EventWithdrawn, EventReopened}},
	} {
		check(tc.name, tc.kinds)
	}

	flags := make(map[EventID]bool)
	for _, record := range all() {
		flags[record.ID] = record.ChangesStatus
	}
	for _, id := range []EventID{dispatchedA1, reopenedB, dispatchedC2, withdrawnD} {
		if _, ok := flags[id]; ok {
			t.Errorf("deleted event %d appears in full-history EventsSince", id)
		}
	}
	wantFlags := map[EventID]bool{
		createdA: true, dispatchedA2: true,
		createdB: true, dispatchedB1: true, startedB: true, withdrawnB: true, dispatchedB2: false,
		createdC: true, dispatchedC1: true,
		createdD: true,
	}
	for id, want := range wantFlags {
		got, ok := flags[id]
		if !ok || got != want {
			t.Errorf("event %d ChangesStatus = (%v, %v), want (%v, true)", id, got, ok, want)
		}
	}

	dispatchedOnly := check("dispatched flags", []Event{EventDispatched})
	wantDispatched := []struct {
		id      EventID
		changes bool
	}{
		{dispatchedA2, true},
		{dispatchedB1, true},
		{dispatchedB2, false},
		{dispatchedC1, true},
	}
	if len(dispatchedOnly) != len(wantDispatched) {
		t.Fatalf("dispatched-only records = %+v, want %d", dispatchedOnly, len(wantDispatched))
	}
	for i, want := range wantDispatched {
		if dispatchedOnly[i].ID != want.id || dispatchedOnly[i].ChangesStatus != want.changes {
			t.Errorf("dispatched-only record[%d] = (id %d, changes %v), want (id %d, changes %v)",
				i, dispatchedOnly[i].ID, dispatchedOnly[i].ChangesStatus, want.id, want.changes)
		}
	}
	if reopenedOnly := check("reopened empty", []Event{EventReopened}); len(reopenedOnly) != 0 {
		t.Errorf("reopened-only after deleting reopened events = %+v, want none", reopenedOnly)
	}
	if withdrawnOnly := check("withdrawn empty", []Event{EventWithdrawn}); len(withdrawnOnly) != 1 ||
		withdrawnOnly[0].ID != withdrawnB || !withdrawnOnly[0].ChangesStatus {
		t.Errorf("withdrawn-only = %+v, want only event %d with ChangesStatus", withdrawnOnly, withdrawnB)
	}
}
