package ledger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	weCommit = "0123456789abcdef0123456789abcdef01234567"
	weBase   = "fedcba9876543210fedcba9876543210fedcba98"
)

func weRecord(t *testing.T, e *showEnv, as string, args map[string]any) ledgerRecordOutput {
	t.Helper()
	res := e.f.call(t, as, "ledger.record", args)
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.record as %s: status = %d, code = %q, body = %s", as, res.Status, res.Code, res.Body)
	}
	var out ledgerRecordOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding ledger.record response %s: %v", res.Body, err)
	}
	return out
}

func weDelete(t *testing.T, e *showEnv, as string, eventID EventID, reason string) {
	t.Helper()
	res := e.f.call(t, as, "ledger.delete", map[string]any{
		"event":  int64(eventID),
		"reason": reason,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.delete as %s: status = %d, code = %q, body = %s", as, res.Status, res.Code, res.Body)
	}
}

func weStartWait(t *testing.T, e *showEnv, as string, args map[string]any) Wait {
	t.Helper()
	out, _ := wtStartOK(t, e, as, args)
	return wtWaitByID(t, e, out.Wait.ID)
}

func weWait(t *testing.T, e *showEnv, id WaitID) Wait {
	t.Helper()
	return wtWaitByID(t, e, int64(id))
}

func weStartAllWaitKinds(t *testing.T, e *showEnv, as string, item, other ItemID) map[string]int64 {
	t.Helper()
	out := make(map[string]int64, 4)
	for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
		args := map[string]any{
			"item":   fmt.Sprint(item),
			"kind":   kind,
			"reason": "waiting for " + kind,
		}
		switch kind {
		case WaitAnswer:
			args["waited_session"] = "architect"
		case WaitConflict:
			args["waited_item"] = fmt.Sprint(other)
		}
		started, _ := wtStartOK(t, e, as, args)
		out[kind] = started.Wait.ID
	}
	return out
}

func weAssertServiceEnded(t *testing.T, label string, wait Wait, at time.Time) {
	t.Helper()
	if !wait.EndedAt.Equal(at) {
		t.Errorf("%s ended_at = %v, want %v", label, wait.EndedAt, at)
	}
	if wait.EndedBy != 0 {
		t.Errorf("%s ended_by = %d, want zero for service", label, wait.EndedBy)
	}
	if wait.EndedHow != "service" {
		t.Errorf("%s ended_how = %q, want service", label, wait.EndedHow)
	}
	if !wait.EndOccurredAt.IsZero() {
		t.Errorf("%s end_occurred_at = %v, want zero", label, wait.EndOccurredAt)
	}
}

func weAssertOpen(t *testing.T, label string, wait Wait) {
	t.Helper()
	if !wait.EndedAt.IsZero() || wait.EndedBy != 0 || wait.EndedHow != "" || !wait.EndOccurredAt.IsZero() {
		t.Errorf("%s = %+v, want open wait", label, wait)
	}
}

func weFindEvent(t *testing.T, label string, shown ledgerShowOutput, id int64) ledgerEvent {
	t.Helper()
	for _, event := range shown.Events {
		if event.ID == id {
			return event
		}
	}
	t.Fatalf("%s has no event %d", label, id)
	return ledgerEvent{}
}

func weFindWait(t *testing.T, label string, shown ledgerShowOutput, id int64) ledgerWait {
	t.Helper()
	for _, wait := range shown.Waits {
		if wait.ID == id {
			return wait
		}
	}
	t.Fatalf("%s has no wait %d", label, id)
	return ledgerWait{}
}

func weAssertServiceEndedShow(t *testing.T, label string, wait ledgerWait, at time.Time) {
	t.Helper()
	if wait.EndedAt == nil || !wait.EndedAt.Equal(at) {
		t.Errorf("%s ended_at = %v, want %v", label, wait.EndedAt, at)
	}
	if wait.EndedBy != nil {
		t.Errorf("%s ended_by = %q, want null for service", label, *wait.EndedBy)
	}
	if wait.EndedHow == nil || *wait.EndedHow != "service" {
		t.Errorf("%s ended_how = %v, want service", label, wait.EndedHow)
	}
	if wait.EndOccurredAt != nil {
		t.Errorf("%s end_occurred_at = %v, want null", label, wait.EndOccurredAt)
	}
}

// TestWaitEventsStartedAndBoardedEndStartWaits checks REQ-ledger-074: started
// and boarded end load, conflict and external waits on the item but keep
// answer waits open, at the recording time with the service as ender.
func TestWaitEventsStartedAndBoardedEndStartWaits(t *testing.T) {
	t.Parallel()

	t.Run("started", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
		ids := weStartAllWaitKinds(t, e, "engineer-1", unit, other)
		otherIDs := weStartAllWaitKinds(t, e, "engineer-1", other, unit)

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		before := hcLastSeq(t, e.f)
		rec := weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "started",
			"causes": []map[string]any{
				{"kind": "wait", "id": ids[WaitLoad]},
			},
		})
		eventID := rec.Records[0].EventID

		for _, kind := range []string{WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "started wait "+kind, wtWaitByID(t, e, ids[kind]), at)
		}
		weAssertOpen(t, "started answer wait", wtWaitByID(t, e, ids[WaitAnswer]))
		for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
			weAssertOpen(t, "started other item wait "+kind, wtWaitByID(t, e, otherIDs[kind]))
		}

		changes := hcChanges(t, e.f, before)
		if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref != eventID {
			t.Fatalf("started changes = %+v, want one event change %d", changes, eventID)
		}

		shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
		started := weFindEvent(t, "unit show", shown, eventID)
		if len(started.Causes) != 1 ||
			started.Causes[0].Kind != causeKindWait ||
			started.Causes[0].ID != ids[WaitLoad] ||
			started.Causes[0].Text != fmt.Sprintf("Wait %d: load, waiting for load", ids[WaitLoad]) {
			t.Errorf("started causes = %+v, want wait %d text with kind and reason", started.Causes, ids[WaitLoad])
		}
		shownLoad := weFindWait(t, "unit show", shown, ids[WaitLoad])
		weAssertServiceEndedShow(t, "shown service wait", shownLoad, at)
	})

	t.Run("backfilled started", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
		dispatchedID := e.event("engineer-1", newEvent{Item: unit, Event: EventDispatched})
		ids := weStartAllWaitKinds(t, e, "engineer-1", unit, other)

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		before := hcLastSeq(t, e.f)
		rec := weRecord(t, e, "engineer-1", map[string]any{
			"items":  []string{fmt.Sprint(unit)},
			"event":  "started",
			"before": int64(dispatchedID),
		})
		eventID := rec.Records[0].EventID

		for _, kind := range []string{WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "backfilled started wait "+kind, wtWaitByID(t, e, ids[kind]), at)
		}
		weAssertOpen(t, "backfilled started answer wait", wtWaitByID(t, e, ids[WaitAnswer]))
		shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
		started := weFindEvent(t, "unit show", shown, eventID)
		if !started.Backfilled {
			t.Errorf("recorded started event = %+v, want backfilled", started)
		}
		changes := hcChanges(t, e.f, before)
		if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref != eventID {
			t.Fatalf("backfilled started changes = %+v, want one event change %d", changes, eventID)
		}
	})

	t.Run("boarded", func(t *testing.T) {
		e := newShowEnv(t)
		unit := wtUnit(t, e, "engineer-1", "Boarded unit",
			EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventUnboarded)
		other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
		ids := weStartAllWaitKinds(t, e, "engineer-1", unit, other)
		otherIDs := weStartAllWaitKinds(t, e, "engineer-1", other, unit)

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		before := hcLastSeq(t, e.f)
		rec := weRecord(t, e, "engineer-1", map[string]any{
			"items":  []string{fmt.Sprint(unit)},
			"event":  "boarded",
			"branch": "feature/waits",
			"commit": "1234567",
			"base":   "abcdef0",
		})
		eventID := rec.Records[0].EventID

		for _, kind := range []string{WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "boarded wait "+kind, wtWaitByID(t, e, ids[kind]), at)
		}
		weAssertOpen(t, "boarded answer wait", wtWaitByID(t, e, ids[WaitAnswer]))
		for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
			weAssertOpen(t, "boarded other item wait "+kind, wtWaitByID(t, e, otherIDs[kind]))
		}

		changes := hcChanges(t, e.f, before)
		if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref != eventID {
			t.Fatalf("boarded changes = %+v, want one event change %d", changes, eventID)
		}
	})
}

// TestWaitEventsEndedItemsCloseWaits checks REQ-ledger-075: an ended item
// closes all its open waits, and an ended unit also closes all waits on its
// unfinished work items. Session landed and withdrawal follow the same rule.
func TestWaitEventsEndedItemsCloseWaits(t *testing.T) {
	t.Parallel()

	t.Run("session landed closes unit and work item waits", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
		work := wtWorkItem(t, e, "engineer-1", "Work", unit)
		otherWork := wtWorkItem(t, e, "engineer-1", "Other work", other)
		unitIDs := weStartAllWaitKinds(t, e, "engineer-1", unit, other)
		workIDs := weStartAllWaitKinds(t, e, "engineer-1", work, other)
		otherUnitIDs := weStartAllWaitKinds(t, e, "engineer-1", other, work)
		otherWorkIDs := weStartAllWaitKinds(t, e, "engineer-1", otherWork, other)

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		before := hcLastSeq(t, e.f)
		rec := weRecord(t, e, "engineer-1", map[string]any{
			"items":  []string{fmt.Sprint(unit)},
			"event":  "landed",
			"commit": "1234567",
		})
		eventID := rec.Records[0].EventID

		for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "landed unit wait "+kind, wtWaitByID(t, e, unitIDs[kind]), at)
			weAssertServiceEnded(t, "landed work item wait "+kind, wtWaitByID(t, e, workIDs[kind]), at)
			weAssertOpen(t, "landed other unit wait "+kind, wtWaitByID(t, e, otherUnitIDs[kind]))
			weAssertOpen(t, "landed other work item wait "+kind, wtWaitByID(t, e, otherWorkIDs[kind]))
		}
		changes := hcChanges(t, e.f, before)
		if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref != eventID {
			t.Fatalf("landed changes = %+v, want one event change %d", changes, eventID)
		}
	})

	t.Run("withdrawn closes unfinished work item waits", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
		work := wtWorkItem(t, e, "engineer-1", "Work", unit)
		otherWork := wtWorkItem(t, e, "engineer-1", "Other work", other)
		unitIDs := weStartAllWaitKinds(t, e, "engineer-1", unit, other)
		workIDs := weStartAllWaitKinds(t, e, "engineer-1", work, other)
		otherUnitIDs := weStartAllWaitKinds(t, e, "engineer-1", other, work)
		otherWorkIDs := weStartAllWaitKinds(t, e, "engineer-1", otherWork, other)

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		before := hcLastSeq(t, e.f)
		rec := weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "withdrawn",
			"note":  "cancelled",
		})
		eventID := rec.Records[0].EventID

		for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "withdrawn unit wait "+kind, wtWaitByID(t, e, unitIDs[kind]), at)
			weAssertServiceEnded(t, "withdrawn work item wait "+kind, wtWaitByID(t, e, workIDs[kind]), at)
			weAssertOpen(t, "withdrawn other unit wait "+kind, wtWaitByID(t, e, otherUnitIDs[kind]))
			weAssertOpen(t, "withdrawn other work item wait "+kind, wtWaitByID(t, e, otherWorkIDs[kind]))
		}
		changes := hcChanges(t, e.f, before)
		if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref != eventID {
			t.Fatalf("withdrawn changes = %+v, want one event change %d", changes, eventID)
		}
	})

	t.Run("work item and task ended close only their own waits", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		workA := wtWorkItem(t, e, "engineer-1", "Work A", unit)
		workB := wtWorkItem(t, e, "engineer-1", "Work B", unit)
		task := e.create("engineer-1", "", map[string]any{"kind": "task", "title": "Task"})[0]

		unitAnswer := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitAnswer, "waited_session": "architect", "reason": "unit answer",
		})
		workAAnswer := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(workA), "kind": WaitAnswer, "waited_session": "architect", "reason": "work A answer",
		})
		workBAnswer := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(workB), "kind": WaitAnswer, "waited_session": "architect", "reason": "work B answer",
		})
		taskAnswer := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(task), "kind": WaitAnswer, "waited_session": "architect", "reason": "task answer",
		})

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(workA)},
			"event": "completed",
		})
		weAssertServiceEnded(t, "completed work item answer", weWait(t, e, workAAnswer.ID), at)
		weAssertOpen(t, "sibling work item answer", weWait(t, e, workBAnswer.ID))
		weAssertOpen(t, "unit answer", weWait(t, e, unitAnswer.ID))
		weAssertOpen(t, "task answer", weWait(t, e, taskAnswer.ID))

		e.f.clock.Advance(time.Minute)
		at = e.f.clock.Now()
		weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(task)},
			"event": "completed",
		})
		weAssertServiceEnded(t, "completed task answer", weWait(t, e, taskAnswer.ID), at)
		weAssertOpen(t, "sibling work item answer after task end", weWait(t, e, workBAnswer.ID))
		weAssertOpen(t, "unit answer after task end", weWait(t, e, unitAnswer.ID))
	})
}

// TestWaitEventsDeleteDoesNotReopenAndEndsAfterDelete checks REQ-ledger-075
// and REQ-ledger-076: deleting an event that ended a wait keeps the wait
// closed, reopening an item does not reopen ended waits, and deleting an event
// that leaves an item or unit ended closes the waits that still apply.
func TestWaitEventsDeleteDoesNotReopenAndEndsAfterDelete(t *testing.T) {
	t.Parallel()

	t.Run("deleting started keeps ended wait closed", func(t *testing.T) {
		e := newShowEnv(t)
		unit := wtUnit(t, e, "engineer-1", "Dispatched unit", EventDispatched)
		other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
		ids := weStartAllWaitKinds(t, e, "engineer-1", unit, other)

		e.f.clock.Advance(time.Minute)
		startedAt := e.f.clock.Now()
		rec := weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "started",
		})
		startedID := rec.Records[0].EventID
		for _, kind := range []string{WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "started wait "+kind, wtWaitByID(t, e, ids[kind]), startedAt)
		}
		weAssertOpen(t, "started answer wait", wtWaitByID(t, e, ids[WaitAnswer]))

		e.f.clock.Advance(time.Minute)
		before := hcLastSeq(t, e.f)
		weDelete(t, e, "engineer-1", EventID(startedID), "recorded by mistake")

		for _, kind := range []string{WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "deleted started wait "+kind, wtWaitByID(t, e, ids[kind]), startedAt)
		}
		weAssertOpen(t, "deleted started answer wait", wtWaitByID(t, e, ids[WaitAnswer]))
		shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
		if shown.Item.Status != "Dispatched" {
			t.Fatalf("status after deleting started = %q, want Dispatched", shown.Item.Status)
		}
		changes := hcChanges(t, e.f, before)
		if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != startedID {
			t.Fatalf("delete started changes = %+v, want one event-deleted change %d", changes, startedID)
		}
	})

	t.Run("deleting reopened ends unit and unfinished work item waits", func(t *testing.T) {
		e := newShowEnv(t)
		unit := wtUnit(t, e, "engineer-1", "Reopened unit",
			EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded)
		recReopen := weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "reopened",
			"note":  "continue work",
		})
		reopenID := recReopen.Records[0].EventID

		other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
		work := wtWorkItem(t, e, "engineer-1", "Work", unit)
		otherWork := wtWorkItem(t, e, "engineer-1", "Other work", other)
		unitIDs := weStartAllWaitKinds(t, e, "engineer-1", unit, other)
		workIDs := weStartAllWaitKinds(t, e, "engineer-1", work, other)
		otherUnitIDs := weStartAllWaitKinds(t, e, "engineer-1", other, work)
		otherWorkIDs := weStartAllWaitKinds(t, e, "engineer-1", otherWork, other)

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		before := hcLastSeq(t, e.f)
		weDelete(t, e, "engineer-1", EventID(reopenID), "still landed")

		for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "delete reopened unit wait "+kind, wtWaitByID(t, e, unitIDs[kind]), at)
			weAssertServiceEnded(t, "delete reopened work item wait "+kind, wtWaitByID(t, e, workIDs[kind]), at)
			weAssertOpen(t, "delete reopened other unit wait "+kind, wtWaitByID(t, e, otherUnitIDs[kind]))
			weAssertOpen(t, "delete reopened other work item wait "+kind, wtWaitByID(t, e, otherWorkIDs[kind]))
		}
		shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
		if shown.Item.Status != "Landed" {
			t.Fatalf("status after deleting reopened = %q, want Landed", shown.Item.Status)
		}
		changes := hcChanges(t, e.f, before)
		if len(changes) != 1 || changes[0].Kind != ChangeEventDeleted || changes[0].Ref != reopenID {
			t.Fatalf("delete reopened changes = %+v, want one event-deleted change %d", changes, reopenID)
		}
	})

	t.Run("deleting reopened work item ends its wait", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		work := wtWorkItem(t, e, "engineer-1", "Work", unit, EventCompleted)
		recReopen := weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(work)},
			"event": "reopened",
			"note":  "more work",
		})
		reopenID := recReopen.Records[0].EventID
		answer := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(work), "kind": WaitAnswer, "waited_session": "architect", "reason": "work answer",
		})

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		weDelete(t, e, "engineer-1", EventID(reopenID), "was done")
		weAssertServiceEnded(t, "delete reopened work item answer", weWait(t, e, answer.ID), at)
		shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(work)})
		if shown.Item.Status != "Completed" {
			t.Fatalf("work item status after deleting reopened = %q, want Completed", shown.Item.Status)
		}
	})

	t.Run("reopen does not reopen ended waits", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
		ids := weStartAllWaitKinds(t, e, "engineer-1", unit, other)

		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "completed",
		})
		for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "completed unit wait "+kind, wtWaitByID(t, e, ids[kind]), at)
		}

		e.f.clock.Advance(time.Minute)
		weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "reopened",
			"note":  "continue",
		})
		for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
			weAssertServiceEnded(t, "reopened unit wait "+kind, wtWaitByID(t, e, ids[kind]), at)
		}
		again, _ := wtStartOK(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "waiting again",
		})
		if again.Wait.ID == ids[WaitLoad] {
			t.Fatalf("wait after reopen reused ended wait %d, want a new wait", again.Wait.ID)
		}
		weAssertOpen(t, "new wait after reopen", wtWaitByID(t, e, again.Wait.ID))
	})
}

// TestWaitEventsServiceLandingClosesWaits checks that a landing recorded by
// the service ends waits on the unit and its unfinished work items just like
// a session landing, without adding changes beyond the event.
func TestWaitEventsServiceLandingClosesWaits(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	work := wtWorkItem(t, e, "engineer-1", "Work", unit)
	other := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Other"})[0]
	boardedID := e.event("engineer-1", newEvent{
		Item:   unit,
		Event:  EventBoarded,
		Commit: weCommit,
		Base:   weBase,
		Branch: "segment/waits",
	})
	unitAnswer := weStartWait(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitAnswer, "waited_session": "architect", "reason": "unit answer",
	})
	workIDs := weStartAllWaitKinds(t, e, "engineer-1", work, other)

	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()
	before := hcLastSeq(t, e.f)
	err := e.f.svc.landing.registerLanded(t.Context(), landingCandidate{
		item:    unit,
		project: e.app,
		boarded: boardedID,
		commit:  weCommit,
	}, weCommit)
	if err != nil {
		t.Fatalf("registering service landing: %v", err)
	}

	weAssertServiceEnded(t, "service landing unit answer", weWait(t, e, unitAnswer.ID), at)
	for _, kind := range []string{WaitAnswer, WaitLoad, WaitConflict, WaitExternal} {
		weAssertServiceEnded(t, "service landing work item wait "+kind, wtWaitByID(t, e, workIDs[kind]), at)
	}
	shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
	if shown.Item.Status != "Landed" {
		t.Fatalf("unit status after service landing = %q, want Landed", shown.Item.Status)
	}
	var landed *ledgerEvent
	for i := range shown.Events {
		if shown.Events[i].Event == EventLanded {
			landed = &shown.Events[i]
			break
		}
	}
	if landed == nil || landed.By != "service" || !landed.At.Equal(at) {
		t.Fatalf("landed event = %+v, want service landing at %v", landed, at)
	}
	changes := hcChanges(t, e.f, before)
	if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref != landed.ID {
		t.Fatalf("service landing changes = %+v, want one event change %d", changes, landed.ID)
	}
}

// TestWaitEventsItemlessAnswerOnlyEndedBySession checks that an answer wait
// not attached to an item survives item events and item endings and ends only
// when a session ends it. It also checks answer survives start while load ends.
func TestWaitEventsItemlessAnswerOnlyEndedBySession(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	unitAnswer := weStartWait(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitAnswer, "waited_session": "architect", "reason": "unit answer",
	})
	unitLoad := weStartWait(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "unit load",
	})
	itemless := weStartWait(t, e, "engineer-1", map[string]any{
		"kind": WaitAnswer, "waited_session": "architect", "reason": "itemless answer",
	})

	e.f.clock.Advance(time.Minute)
	startAt := e.f.clock.Now()
	startedRec := weRecord(t, e, "engineer-1", map[string]any{
		"items": []string{fmt.Sprint(unit)},
		"event": "started",
	})
	startedID := startedRec.Records[0].EventID
	weAssertServiceEnded(t, "started unit load", weWait(t, e, unitLoad.ID), startAt)
	weAssertOpen(t, "started unit answer", weWait(t, e, unitAnswer.ID))
	weAssertOpen(t, "started itemless answer", weWait(t, e, itemless.ID))

	e.f.clock.Advance(time.Minute)
	endAt := e.f.clock.Now()
	weRecord(t, e, "engineer-1", map[string]any{
		"items": []string{fmt.Sprint(unit)},
		"event": "completed",
	})
	weAssertServiceEnded(t, "completed unit answer", weWait(t, e, unitAnswer.ID), endAt)
	weAssertServiceEnded(t, "completed must not rewrite ended unit load", weWait(t, e, unitLoad.ID), startAt)
	weAssertOpen(t, "completed itemless answer", weWait(t, e, itemless.ID))

	e.f.clock.Advance(time.Minute)
	deleteAt := e.f.clock.Now()
	weDelete(t, e, "engineer-1", EventID(startedID), "recorded by mistake")
	if got := weWait(t, e, unitLoad.ID); !got.EndedAt.Equal(startAt) || got.EndedBy != 0 ||
		got.EndedHow != "service" || !got.EndOccurredAt.IsZero() {
		t.Errorf("deleted started load wait = %+v, want service end at %v unchanged", got, startAt)
	}
	if got := weWait(t, e, unitAnswer.ID); !got.EndedAt.Equal(endAt) || got.EndedBy != 0 ||
		got.EndedHow != "service" || !got.EndOccurredAt.IsZero() {
		t.Errorf("deleted started answer wait = %+v, want service end at %v unchanged, not %v", got, endAt, deleteAt)
	}
	weAssertOpen(t, "deleted started itemless answer", weWait(t, e, itemless.ID))

	e.f.clock.Advance(time.Minute)
	endedAt := e.f.clock.Now()
	ended, _ := wtEndOK(t, e, "architect", map[string]any{"wait": itemless.ID})
	if ended.Duplicate || ended.Wait.EndedBy == nil || *ended.Wait.EndedBy != "architect" ||
		ended.Wait.EndedHow == nil || *ended.Wait.EndedHow != "other" {
		t.Fatalf("ended itemless answer = %+v, want other by architect", ended.Wait)
	}
	got := weWait(t, e, itemless.ID)
	if !got.EndedAt.Equal(endedAt) || got.EndedBy != e.sid("architect") || got.EndedHow != "other" {
		t.Errorf("itemless answer after session end = %+v, want end at %v by architect", got, endedAt)
	}
}

// TestWaitCauseRecordCorrectAndShow checks REQ-ledger-077 and REQ-ledger-078:
// record and correct accept wait causes, reject missing and too-late waits,
// recompute cause text, and leave changes to the event only.
func TestWaitCauseRecordCorrectAndShow(t *testing.T) {
	t.Parallel()

	t.Run("record accepts wait cause and shows text", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		wait := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "waiting for free cores",
		})
		e.f.clock.Advance(time.Minute)
		rec := weRecord(t, e, "engineer-1", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "started",
			"causes": []map[string]any{
				{"kind": "wait", "id": wait.ID},
			},
		})
		shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
		started := weFindEvent(t, "unit show", shown, rec.Records[0].EventID)
		wantText := fmt.Sprintf("Wait %d: load, waiting for free cores", wait.ID)
		if len(started.Causes) != 1 || started.Causes[0].Kind != causeKindWait ||
			started.Causes[0].ID != int64(wait.ID) || started.Causes[0].Text != wantText ||
			started.Causes[0].Deleted {
			t.Errorf("started causes = %+v, want wait cause %d with text %q", started.Causes, wait.ID, wantText)
		}
	})

	t.Run("record rejects missing wait cause", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		e.f.clock.Advance(time.Minute)
		before := hcLastSeq(t, e.f)
		wtFail(t, e, "engineer-1", "ledger.record", map[string]any{
			"items": []string{fmt.Sprint(unit)},
			"event": "replanned",
			"note":  "adjust plan",
			"causes": []map[string]any{
				{"kind": "wait", "id": 999999},
			},
		}, apperr.NotFound, "cause", "wait", "999999", "does not exist")
		if changes := hcChanges(t, e.f, before); len(changes) != 0 {
			t.Fatalf("failed record left changes: %+v", changes)
		}
	})

	t.Run("create accepts wait cause and shows text", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Existing unit"})[0]
		wait := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "waiting before create",
		})
		e.f.clock.Advance(time.Minute)
		res := e.f.call(t, "engineer-1", "ledger.create", map[string]any{
			"reason": "created after waiting",
			"causes": []map[string]any{
				{"kind": "wait", "id": wait.ID},
			},
			"items": []map[string]any{
				{"kind": "unit", "title": "Created after wait"},
			},
		})
		if res.Status != http.StatusOK {
			t.Fatalf("ledger.create status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
		}
		var out ledgerCreateOutput
		if err := json.Unmarshal(res.Body, &out); err != nil {
			t.Fatalf("decoding ledger.create response %s: %v", res.Body, err)
		}
		if len(out.Items) != 1 {
			t.Fatalf("ledger.create returned %d items, want 1", len(out.Items))
		}
		shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(out.Items[0].ID)})
		if len(shown.Events) != 1 {
			t.Fatalf("created item events = %+v, want 1 created event", shown.Events)
		}
		created := shown.Events[0]
		wantText := fmt.Sprintf("Wait %d: load, waiting before create", wait.ID)
		if created.Event != EventCreated || len(created.Causes) != 1 ||
			created.Causes[0].Kind != causeKindWait ||
			created.Causes[0].ID != int64(wait.ID) ||
			created.Causes[0].Text != wantText || created.Causes[0].Deleted {
			t.Errorf("created event = %+v, want wait cause %d with text %q", created, wait.ID, wantText)
		}
	})

	t.Run("create rejects invalid wait causes", func(t *testing.T) {
		e := newShowEnv(t)
		wtFail(t, e, "engineer-1", "ledger.create", map[string]any{
			"items": []map[string]any{
				{"kind": "unit", "title": "Missing wait item"},
			},
			"causes": []map[string]any{
				{"kind": "wait", "id": 999999},
			},
		}, apperr.NotFound, "cause", "wait", "999999", "does not exist")
		wtFail(t, e, "engineer-1", "ledger.create", map[string]any{
			"items": []map[string]any{
				{"kind": "unit", "title": "Bad kind item"},
			},
			"causes": []map[string]any{
				{"kind": "waits", "id": 1},
			},
		}, apperr.InvalidArgument, "cause", "kind must be event, decision, pending or wait", "waits")

		future := e.f.clock.Now().Add(time.Hour)
		futureWait, duplicate := waitsCreate(t, e.f, Wait{
			Project: e.app, Kind: WaitLoad, Reason: "future wait",
			StartedAt: future, StartedBy: e.sid("engineer-1"),
		})
		if duplicate {
			t.Fatal("creating future wait reported duplicate")
		}
		wtFail(t, e, "engineer-1", "ledger.create", map[string]any{
			"items": []map[string]any{
				{"kind": "unit", "title": "Late wait item"},
			},
			"causes": []map[string]any{
				{"kind": "wait", "id": futureWait.ID},
			},
		}, apperr.InvalidArgument, "cause", "wait", fmt.Sprint(futureWait.ID), "later")
		if shown := e.callOK("engineer-1", nil); len(shown.Items) != 0 {
			t.Fatalf("failed creates left items: %+v", shown.Items)
		}
	})

	t.Run("correct wait causes and validates time", func(t *testing.T) {
		e := newShowEnv(t)
		unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
		earlyLoad := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "early load",
		})
		e.f.clock.Advance(time.Minute)
		earlyExternal := weStartWait(t, e, "engineer-1", map[string]any{
			"item": fmt.Sprint(unit), "kind": WaitExternal, "reason": "early external",
		})
		e.f.clock.Advance(4 * time.Minute)
		dispatchedAt := e.f.clock.Now()
		rec := weRecord(t, e, "engineer-1", map[string]any{
			"items":    []string{fmt.Sprint(unit)},
			"event":    "dispatched",
			"assignee": "engineer-1",
		})
		dispatchedID := rec.Records[0].EventID

		e.f.clock.Advance(5 * time.Minute)
		lateWait, _ := wtStartOK(t, e, "engineer-1", map[string]any{
			"item":           fmt.Sprint(unit),
			"kind":           WaitAnswer,
			"waited_session": "architect",
			"reason":         "late answer",
			"occurred_at":    dispatchedAt.Format(time.RFC3339),
		})

		before := hcLastSeq(t, e.f)
		out := e.correct("engineer-1", map[string]any{
			"event": dispatchedID,
			"why":   "caused by load wait",
			"causes": []map[string]any{
				{"kind": "wait", "id": earlyLoad.ID},
			},
		})
		wantLoadText := fmt.Sprintf("Wait %d: load, early load", earlyLoad.ID)
		if out.Event == nil || len(out.Event.Causes) != 1 || out.Event.Causes[0].Kind != causeKindWait ||
			out.Event.Causes[0].ID != int64(earlyLoad.ID) || out.Event.Causes[0].Text != wantLoadText {
			t.Fatalf("corrected causes = %+v, want wait %d text %q", out.Event, earlyLoad.ID, wantLoadText)
		}
		changes := hcChanges(t, e.f, before)
		if len(changes) != 1 || changes[0].Kind != ChangeEventCorrected || changes[0].Ref != dispatchedID {
			t.Fatalf("correct wait cause changes = %+v, want one event-corrected change %d", changes, dispatchedID)
		}
		weAssertOpen(t, "load wait after correction", weWait(t, e, earlyLoad.ID))

		out = e.correct("engineer-1", map[string]any{
			"event": dispatchedID,
			"why":   "caused by external wait instead",
			"causes": []map[string]any{
				{"kind": "wait", "id": earlyExternal.ID},
			},
		})
		wantExternalText := fmt.Sprintf("Wait %d: external, early external", earlyExternal.ID)
		if out.Event == nil || len(out.Event.Causes) != 1 || out.Event.Causes[0].Text != wantExternalText {
			t.Fatalf("recomputed causes = %+v, want text %q", out.Event, wantExternalText)
		}

		beforeFail := hcLastSeq(t, e.f)
		wtFail(t, e, "engineer-1", "ledger.correct", map[string]any{
			"event": dispatchedID,
			"why":   "late wait",
			"causes": []map[string]any{
				{"kind": "wait", "id": lateWait.Wait.ID},
			},
		}, apperr.InvalidArgument, "cause", "wait", fmt.Sprint(lateWait.Wait.ID), "later")
		wtFail(t, e, "engineer-1", "ledger.correct", map[string]any{
			"event": dispatchedID,
			"why":   "missing wait",
			"causes": []map[string]any{
				{"kind": "wait", "id": 999999},
			},
		}, apperr.NotFound, "cause", "wait", "999999", "does not exist")
		if changes := hcChanges(t, e.f, beforeFail); len(changes) != 0 {
			t.Fatalf("failed corrections left changes: %+v", changes)
		}

		shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
		dispatched := weFindEvent(t, "unit show", shown, dispatchedID)
		if len(dispatched.Causes) != 1 || dispatched.Causes[0].Kind != causeKindWait ||
			dispatched.Causes[0].ID != int64(earlyExternal.ID) || dispatched.Causes[0].Text != wantExternalText {
			t.Errorf("shown causes after failed corrections = %+v, want wait %d text %q",
				dispatched.Causes, earlyExternal.ID, wantExternalText)
		}
	})
}
