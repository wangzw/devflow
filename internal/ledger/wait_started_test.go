package ledger

import (
	"encoding/json"
	"fmt"
	"testing"
)

// TestWaitStartedLoadChangeFields checks that a new load wait appends one wait-started change with item, wait ID and data.
func TestWaitStartedLoadChangeFields(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "engineer-1", "Unit")
	before := hcLastSeq(t, e.f)
	started, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "tests use all cores",
	})
	if started.Duplicate {
		t.Fatal("first load wait reported duplicate")
	}

	changes := hcChanges(t, e.f, before)
	if len(changes) != 1 {
		t.Fatalf("load wait start changes = %+v, want one wait-started change", changes)
	}
	change := changes[0]
	if change.Kind != ChangeWaitStarted || change.Project != e.app || change.Item != unit ||
		change.Ref != started.Wait.ID || change.By != e.sid("engineer-1") {
		t.Errorf("load wait start change = %+v, want wait-started for item %d wait %d by engineer-1",
			change, unit, started.Wait.ID)
	}
	var data WaitStartedData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("decoding wait-started data %s: %v", change.Data, err)
	}
	if data.Kind != WaitLoad || string(change.Data) != `{"kind":"load"}` {
		t.Errorf("wait-started data = %s, want {\"kind\":\"load\"}", change.Data)
	}
}

// TestWaitStartedItemlessAnswerHasNoItem checks that a new answer wait not attached to an item appends a wait-started change with no item.
func TestWaitStartedItemlessAnswerHasNoItem(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	before := hcLastSeq(t, e.f)
	started, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": WaitAnswer, "waited_session": "architect", "reason": "answer needed",
	})
	if started.Duplicate {
		t.Fatal("first answer wait reported duplicate")
	}

	changes := hcChanges(t, e.f, before)
	if len(changes) != 1 {
		t.Fatalf("answer wait start changes = %+v, want one wait-started change", changes)
	}
	change := changes[0]
	if change.Kind != ChangeWaitStarted || change.Project != e.app || change.Item != 0 ||
		change.Ref != started.Wait.ID || change.By != e.sid("engineer-1") {
		t.Errorf("answer wait start change = %+v, want wait-started without item for wait %d",
			change, started.Wait.ID)
	}
	var data WaitStartedData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("decoding wait-started data %s: %v", change.Data, err)
	}
	if data.Kind != WaitAnswer || string(change.Data) != `{"kind":"answer"}` {
		t.Errorf("wait-started data = %s, want {\"kind\":\"answer\"}", change.Data)
	}
}

// TestWaitStartedDuplicateAddsNoChange checks that returning an existing open wait appends no change.
func TestWaitStartedDuplicateAddsNoChange(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "engineer-1", "Unit")
	args := map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "tests use all cores",
	}
	first, _ := wtStartOK(t, e, "engineer-1", args)
	before := hcLastSeq(t, e.f)
	again, _ := wtStartOK(t, e, "engineer-1", args)
	if !again.Duplicate || again.Wait.ID != first.Wait.ID {
		t.Fatalf("duplicate start_wait = %+v, want duplicate of wait %d", again, first.Wait.ID)
	}
	if changes := hcChanges(t, e.f, before); len(changes) != 0 {
		t.Fatalf("duplicate start_wait changes = %+v, want none", changes)
	}
}

// TestWaitEndAddsNoChange checks that ending a wait appends no change.
func TestWaitEndAddsNoChange(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "engineer-1", "Unit")
	started, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "tests use all cores",
	})
	before := hcLastSeq(t, e.f)
	ended, _ := wtEndOK(t, e, "engineer-1", map[string]any{"wait": started.Wait.ID})
	if ended.Duplicate || ended.Wait.ID != started.Wait.ID {
		t.Fatalf("end_wait = %+v, want fresh end of wait %d", ended, started.Wait.ID)
	}
	if changes := hcChanges(t, e.f, before); len(changes) != 0 {
		t.Fatalf("end_wait changes = %+v, want none", changes)
	}
}

// TestWaitsFilterByID checks that WaitFilter.ID returns only the wait with that ID.
func TestWaitsFilterByID(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := wtUnit(t, e, "engineer-1", "Unit")
	load, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "tests use all cores",
	})
	answer, _ := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": WaitAnswer, "waited_session": "architect", "reason": "answer needed",
	})
	if all := waitsQuery(t, e.f, WaitFilter{}); len(all) != 2 {
		t.Fatalf("all waits = %+v, want two", all)
	}
	for _, want := range []WaitID{WaitID(load.Wait.ID), WaitID(answer.Wait.ID)} {
		got := waitsQuery(t, e.f, WaitFilter{ID: want})
		if len(got) != 1 || got[0].ID != want {
			t.Errorf("waits by ID %d = %+v, want only that wait", want, got)
		}
	}
}
