package ledger

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func wtSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal("subscriber channel has no signal")
	}
}

func wtNoSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("subscriber channel unexpectedly signaled")
	default:
	}
}

// TestChangesRoundTrip checks Changes returns stored changes with sequence, scope, and data.
func TestChangesRoundTrip(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	architect := e.session("architect-a")
	engineer := e.session("engineer-1")
	item := e.item(KindUnit, 0, "unit")
	at := e.f.clock.Now()

	created := e.event("architect-a", newEvent{Item: item, Event: EventCreated})
	dispatched := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer})
	if err := e.f.svc.write(t.Context(), at, func(w *writer) error {
		return w.note(Change{Project: e.project, Kind: "pending-raised", Ref: 42})
	}); err != nil {
		t.Fatalf("writing pending-raised change: %v", err)
	}
	if err := e.f.svc.write(t.Context(), at, func(w *writer) error {
		return w.note(Change{Project: e.project, Item: item, Kind: ChangeChildrenEnded})
	}); err != nil {
		t.Fatalf("writing children-ended change: %v", err)
	}

	changes := e.changes(0, 0)
	if len(changes) != 4 {
		t.Fatalf("change count = %d, want 4", len(changes))
	}
	for i, c := range changes {
		if c.Seq != int64(i+1) {
			t.Fatalf("change %d seq = %d, want %d", i, c.Seq, i+1)
		}
		if !c.At.Equal(at) {
			t.Fatalf("change %d at = %v, want %v", i, c.At, at)
		}
	}

	first := changes[0]
	if first.Kind != ChangeEvent || first.Project != e.project || first.Item != item ||
		first.Ref != int64(created) || first.By != architect {
		t.Fatalf("first change = %+v, want event for item %d ref %d by %d", first, item, created, architect)
	}
	var firstData EventData
	if err := json.Unmarshal(first.Data, &firstData); err != nil {
		t.Fatalf("decoding first change data: %v", err)
	}
	if firstData.Event != EventCreated || firstData.Backfilled {
		t.Fatalf("first change data = %+v, want created and not backfilled", firstData)
	}

	second := changes[1]
	if second.Kind != ChangeEvent || second.Item != item || second.Ref != int64(dispatched) || second.By != 0 {
		t.Fatalf("second change = %+v, want event for item %d ref %d by service", second, item, dispatched)
	}
	var secondData EventData
	if err := json.Unmarshal(second.Data, &secondData); err != nil {
		t.Fatalf("decoding second change data: %v", err)
	}
	if secondData.Event != EventDispatched || secondData.Backfilled {
		t.Fatalf("second change data = %+v, want dispatched and not backfilled", secondData)
	}

	third := changes[2]
	if third.Kind != "pending-raised" || third.Project != e.project || third.Item != 0 || third.Ref != 42 || third.By != 0 || len(third.Data) != 0 {
		t.Fatalf("third change = %+v, want pending-raised for ref 42 with no item and data", third)
	}

	fourth := changes[3]
	if fourth.Kind != ChangeChildrenEnded || fourth.Project != e.project || fourth.Item != item || fourth.Ref != 0 || fourth.By != 0 || len(fourth.Data) != 0 {
		t.Fatalf("fourth change = %+v, want children-ended for item %d with no ref and data", fourth, item)
	}

	limited := e.changes(0, 2)
	if len(limited) != 2 || limited[0].Seq != 1 || limited[1].Seq != 2 {
		t.Fatalf("changes after 0 with limit 2 = %+v, want seq 1 and 2", limited)
	}
	rest := e.changes(2, 0)
	if len(rest) != 2 || rest[0].Seq != 3 || rest[1].Seq != 4 {
		t.Fatalf("changes after 2 with limit 0 = %+v, want seq 3 and 4", rest)
	}
	negativeLimit := e.changes(2, -1)
	if len(negativeLimit) != 2 || negativeLimit[0].Seq != 3 || negativeLimit[1].Seq != 4 {
		t.Fatalf("changes after 2 with negative limit = %+v, want seq 3 and 4", negativeLimit)
	}
	largeLimit := e.changes(0, 100)
	if len(largeLimit) != 4 {
		t.Fatalf("changes with large limit = %d, want 4", len(largeLimit))
	}
	if none := e.changes(100, 0); len(none) != 0 {
		t.Fatalf("changes after the end = %+v, want none", none)
	}
	if seq := e.lastSeq(); seq != 4 {
		t.Fatalf("last sequence = %d, want 4", seq)
	}
}

// TestChangesLastSeqEmpty checks an empty ledger has last sequence zero and no changes.
func TestChangesLastSeqEmpty(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	if seq := e.lastSeq(); seq != 0 {
		t.Fatalf("last sequence on empty ledger = %d, want 0", seq)
	}
	if changes := e.changes(0, 0); len(changes) != 0 {
		t.Fatalf("changes on empty ledger = %+v, want none", changes)
	}
}

// TestChangesSubscribe checks subscribers receive one signal per commit without blocking writes.
func TestChangesSubscribe(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	item := e.item(KindUnit, 0, "unit")
	ch1 := e.f.svc.Subscribe()
	ch2 := e.f.svc.Subscribe()
	if ch1 == ch2 {
		t.Fatal("Subscribe returned the same channel twice")
	}
	if cap(ch1) != 1 || cap(ch2) != 1 {
		t.Fatalf("subscriber capacities = %d and %d, want 1", cap(ch1), cap(ch2))
	}
	wtNoSignal(t, ch1)
	wtNoSignal(t, ch2)

	writeEvent := func(event Event, note string) {
		t.Helper()
		err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
			_, err := w.addEvent(newEvent{Item: item, Event: event, Note: note})
			return err
		})
		if err != nil {
			t.Fatalf("write event %s: %v", event, err)
		}
	}

	writeEvent(EventCreated, "")
	wtSignal(t, ch1)
	wtSignal(t, ch2)

	done := make(chan error, 1)
	go func() {
		done <- e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
			_, err := w.addEvent(newEvent{Item: item, Event: EventReplanned, Note: "full channels"})
			return err
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write with full subscriber channels: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("write blocked while subscribers were not reading")
	}
	wtSignal(t, ch1)
	wtSignal(t, ch2)

	writeEvent(EventApproved, "")
	wtSignal(t, ch1)
	wtSignal(t, ch2)

	ch3 := e.f.svc.Subscribe()
	if ch3 == ch1 || ch3 == ch2 {
		t.Fatal("Subscribe reused an existing channel")
	}
	wtNoSignal(t, ch3)
	writeEvent(EventCompleted, "")
	wtSignal(t, ch1)
	wtSignal(t, ch2)
	wtSignal(t, ch3)

	if err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		return w.touch(item)
	}); err != nil {
		t.Fatalf("write without changes: %v", err)
	}
	wtNoSignal(t, ch1)
	wtNoSignal(t, ch2)
	wtNoSignal(t, ch3)

	boom := errors.New("boom")
	err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		if _, err := w.addEvent(newEvent{Item: item, Event: EventReturned, Note: "undo"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("failing write error = %v, want %v", err, boom)
	}
	wtNoSignal(t, ch1)
	wtNoSignal(t, ch2)
	wtNoSignal(t, ch3)
}
