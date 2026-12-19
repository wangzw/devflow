package replayreads

import (
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

// TestStatusAtFixedCase covers design-testing.md fixed case 224.
func TestStatusAtFixedCase(t *testing.T) {
	h := startLedgerHarness(t)
	const project = "replayreads/status"
	h.Register(project)
	architect := h.Session(project, "architect-status")
	engineer := h.Session(project, "engineer-status")
	h.Settle()
	pid := projectID(t, h, project)

	createdAt := h.Clock().Now()
	unit := createUnit(t, architect, project, "StatusAt display-time unit")

	advanceTo(t, h, createdAt.Add(10*time.Minute))
	dispatchedAt := h.Clock().Now()
	dispatchedID := recordEvent(t, architect, unit, ledger.EventDispatched, map[string]any{
		"assignee": "engineer-status",
	})

	advanceTo(t, h, createdAt.Add(20*time.Minute))
	startedRecordedAt := h.Clock().Now()
	startedOccurredAt := createdAt.Add(30 * time.Second)
	startedID := recordEvent(t, engineer, unit, ledger.EventStarted, map[string]any{
		"branch":      "feature/status-order",
		"occurred_at": startedOccurredAt.Format(time.RFC3339),
	})

	after := createdAt.Add(30 * time.Minute)
	advanceTo(t, h, after)
	h.Settle()

	ledgerEvents := mustItemEvents(t, h, unit)
	if len(ledgerEvents) != 3 ||
		ledgerEvents[0].Event != ledger.EventCreated ||
		ledgerEvents[1].Event != ledger.EventDispatched ||
		ledgerEvents[2].Event != ledger.EventStarted ||
		ledgerEvents[0].Position != 1 || ledgerEvents[1].Position != 2 || ledgerEvents[2].Position != 3 {
		t.Fatalf("ledger events by position for item %d = %s; want created position 1, dispatched position 2, started position 3",
			unit, formatEventRecords(ledgerEvents))
	}
	createdID := ledgerEvents[0].ID

	item := mustItem(t, h, unit)
	if item.Status != ledger.EventStarted || !item.StatusAt.Equal(startedRecordedAt) {
		t.Errorf("current ledger state = %s; want item %d (status %s / %s, status_at %s)",
			formatItem(item), unit, ledger.EventStarted, ledger.EventStarted.Label(), formatTime(startedRecordedAt))
	}

	records, next := mustEventsBetween(t, h, pid, createdAt, after, nil, 10)
	wantIDs := []ledger.EventID{createdID, startedID, dispatchedID}
	if !slices.Equal(eventIDs(records), wantIDs) || next != nil {
		t.Fatalf("EventsBetween(%s, %s) = %s, next=%+v; want events %d (created display %s), %d (started display %s), %d (dispatched display %s) and nil cursor",
			formatTime(createdAt), formatTime(after), formatEventRecords(records), next,
			createdID, formatTime(createdAt), startedID, formatTime(startedOccurredAt), dispatchedID, formatTime(dispatchedAt))
	}
	wantEvents := []struct {
		id      ledger.EventID
		event   ledger.Event
		display time.Time
	}{
		{createdID, ledger.EventCreated, createdAt},
		{startedID, ledger.EventStarted, startedOccurredAt},
		{dispatchedID, ledger.EventDispatched, dispatchedAt},
	}
	for i, want := range wantEvents {
		got := records[i]
		if got.ID != want.id || got.Event != want.event || !eventDisplayTime(got).Equal(want.display) {
			t.Errorf("EventsBetween event %d = %s; want event %d (item %d, event %s, display %s)",
				i, formatEventRecords(records[i:i+1]), want.id, unit, want.event, formatTime(want.display))
		}
	}

	var lastStatusChange ledger.EventRecord
	for _, record := range records {
		if record.ChangesStatus {
			lastStatusChange = record
		}
	}
	if lastStatusChange.ID != dispatchedID {
		t.Fatalf("last status-changing event in EventsBetween = %s; want event %d (%s)",
			formatEventRecords([]ledger.EventRecord{lastStatusChange}), dispatchedID, ledger.EventDispatched)
	}

	states := mustStatusAt(t, h, pid, after)
	wantState := ledger.ItemState{Item: unit, Status: ledger.EventDispatched, Since: dispatchedAt}
	if len(states) != 1 || states[0].Item != wantState.Item || states[0].Status != wantState.Status ||
		!states[0].Since.Equal(wantState.Since) || states[0].Rework {
		t.Fatalf("StatusAt(%s) = %s; want [%s]",
			formatTime(after), formatItemStates(states),
			formatItemStates([]ledger.ItemState{wantState}))
	}
	if states[0].Status != lastStatusChange.Event || !states[0].Since.Equal(eventDisplayTime(lastStatusChange)) {
		t.Errorf("StatusAt(%s) = %s is inconsistent with EventsBetween last status change %s",
			formatTime(after), formatItemStates(states), formatEventRecords([]ledger.EventRecord{lastStatusChange}))
	}

	if item.Status == lastStatusChange.Event {
		t.Fatalf("ledger current state %s unexpectedly matches display-order status %s; fixture must distinguish ledger order from display order",
			formatItem(item), formatEventRecords([]ledger.EventRecord{lastStatusChange}))
	}
}
