package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

func TestContentSnapshotCandidatesAndEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p1 := f.external.addProject("one/app")
	p2 := f.external.addProject("two/app")
	f.sessions.add("architect-a", p1)
	f.sessions.add("architect-b", p2)

	create := func(project external.ProjectID, kind Kind, parent *ItemID, title string) ItemID {
		t.Helper()
		row := itemRow{ProjectID: project, Kind: kind, Parent: parent, Title: title}
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating item %q: %v", title, err)
		}
		return row.ID
	}
	record := func(as string, e newEvent) EventID {
		t.Helper()
		return f.event(t, as, e)
	}

	itemA := create(p1, KindUnit, nil, "A")
	record("architect-a", newEvent{Item: itemA, Event: EventCreated})
	record("architect-a", newEvent{Item: itemA, Event: EventStarted})
	record("architect-a", newEvent{Item: itemA, Event: EventSubmitted})

	itemB := create(p1, KindWorkItem, &itemA, "B")
	record("architect-a", newEvent{Item: itemB, Event: EventCreated})
	afterBStarted := record("architect-a", newEvent{Item: itemB, Event: EventStarted})

	itemC := create(p2, KindUnit, nil, "C")
	record("architect-b", newEvent{Item: itemC, Event: EventCreated})
	record("architect-b", newEvent{Item: itemC, Event: EventSubmitted})

	itemD := create(p1, KindTask, nil, "D")
	record("architect-a", newEvent{Item: itemD, Event: EventCreated})
	itemE := create(p1, KindUnit, nil, "E")
	createdE := record("architect-a", newEvent{Item: itemE, Event: EventCreated})

	deleted := record("architect-a", newEvent{Item: itemB, Event: EventCompleted})
	res := f.call(t, "architect-a", "delete", map[string]any{
		"event": int64(deleted), "reason": "recorded by mistake",
	})
	if res.Status != 200 {
		t.Fatalf("delete event %d: status %d body %s", deleted, res.Status, res.Body)
	}

	snapshot := func(after EventID) ([]Item, map[ItemID][]EventRecord) {
		t.Helper()
		items, events, err := f.svc.ContentSnapshot(f.db, p1, after)
		if err != nil {
			t.Fatalf("ContentSnapshot(after %d): %v", after, err)
		}
		return items, events
	}

	beforeReopen, _ := snapshot(afterBStarted)
	if got := queryItemIDs(beforeReopen); !reflect.DeepEqual(got, []ItemID{itemD, itemE}) {
		t.Fatalf("candidates with only a deleted later event = %v, want %v", got, []ItemID{itemD, itemE})
	}

	record("architect-a", newEvent{Item: itemB, Event: EventReopened})
	completedD := record("architect-a", newEvent{Item: itemD, Event: EventCompleted})
	occurred := time.Date(2026, 1, 2, 2, 30, 0, 0, time.UTC)
	submittedE := record("architect-a", newEvent{
		Item: itemE, Event: EventSubmitted, Note: "for review",
		Reason: "done", OccurredAt: occurred,
		Causes: []Cause{{Kind: "event", ID: int64(createdE)}},
	})

	items, events := snapshot(afterBStarted)
	if got := queryItemIDs(items); !reflect.DeepEqual(got, []ItemID{itemB, itemD, itemE}) {
		t.Fatalf("candidates = %v, want %v", got, []ItemID{itemB, itemD, itemE})
	}

	wantItems := map[ItemID]Item{}
	listed, err := f.svc.List(f.db, Filter{Project: p1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, item := range listed {
		wantItems[item.ID] = item
	}
	for _, item := range items {
		want := wantItems[item.ID]
		if item.Project != want.Project || item.Kind != want.Kind || item.Parent != want.Parent ||
			item.Title != want.Title || item.Issue != want.Issue ||
			item.Status != want.Status || !item.StatusAt.Equal(want.StatusAt) ||
			item.Ended != want.Ended || !item.EndedAt.Equal(want.EndedAt) {
			t.Errorf("snapshot item %d = %+v, want fields of %+v", item.ID, item, want)
		}
	}

	for _, itemID := range []ItemID{itemB, itemD, itemE} {
		wantEvents, err := f.svc.Events(f.db, itemID)
		if err != nil {
			t.Fatalf("Events(%d): %v", itemID, err)
		}
		if !reflect.DeepEqual(events[itemID], wantEvents) {
			t.Errorf("snapshot events of item %d = %+v, want %+v", itemID, events[itemID], wantEvents)
		}
	}
	if len(events[itemB]) != 3 || events[itemB][0].Event != EventCreated ||
		events[itemB][1].Event != EventStarted || events[itemB][2].Event != EventReopened {
		t.Errorf("events of item %d = %+v, want created, started and reopened without the deleted event", itemB, events[itemB])
	}
	if got := events[itemE][len(events[itemE])-1]; got.ID != submittedE || got.Reason != "done" ||
		!got.OccurredAt.Equal(occurred) || len(got.Causes) != 1 ||
		got.Causes[0].Kind != "event" || got.Causes[0].ID != int64(createdE) {
		t.Errorf("submitted event of item %d = %+v, want reason, occurrence and cause", itemE, got)
	}
	maxID := submittedE
	if completedD > maxID {
		maxID = completedD
	}
	emptyItems, emptyEvents := snapshot(maxID)
	if len(emptyItems) != 0 || len(emptyEvents) != 0 {
		t.Errorf("snapshot after largest event = %v items, %v event lists; want empty", len(emptyItems), len(emptyEvents))
	}
}

func TestWorkItemCounts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	p2 := f.external.addProject("other/app")
	f.sessions.add("architect-a", project)

	create := func(proj external.ProjectID, kind Kind, parent *ItemID, title string) ItemID {
		t.Helper()
		row := itemRow{ProjectID: proj, Kind: kind, Parent: parent, Title: title}
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating item %q: %v", title, err)
		}
		return row.ID
	}
	unitA := create(project, KindUnit, nil, "unit A")
	unitB := create(project, KindUnit, nil, "unit B")
	unitOther := create(p2, KindUnit, nil, "unit other")
	create(project, KindUnit, &unitA, "unit child")

	started := create(project, KindWorkItem, &unitA, "started")
	f.event(t, "architect-a", newEvent{Item: started, Event: EventCreated})
	f.event(t, "architect-a", newEvent{Item: started, Event: EventStarted})

	withdrawn := create(project, KindWorkItem, &unitA, "withdrawn")
	f.event(t, "architect-a", newEvent{Item: withdrawn, Event: EventCreated})
	f.event(t, "architect-a", newEvent{Item: withdrawn, Event: EventCompleted})
	f.event(t, "architect-a", newEvent{Item: withdrawn, Event: EventWithdrawn})

	reopened := create(project, KindWorkItem, &unitA, "reopened")
	f.event(t, "architect-a", newEvent{Item: reopened, Event: EventCreated})
	f.event(t, "architect-a", newEvent{Item: reopened, Event: EventWithdrawn})
	f.event(t, "architect-a", newEvent{Item: reopened, Event: EventReopened})

	reinstated := create(project, KindWorkItem, &unitA, "withdrawal deleted")
	f.event(t, "architect-a", newEvent{Item: reinstated, Event: EventCreated})
	deletedWithdrawal := f.event(t, "architect-a", newEvent{Item: reinstated, Event: EventWithdrawn})
	res := f.call(t, "architect-a", "delete", map[string]any{
		"event": int64(deletedWithdrawal), "reason": "withdrawal recorded by mistake",
	})
	if res.Status != 200 {
		t.Fatalf("delete withdrawn event %d: status %d body %s", deletedWithdrawal, res.Status, res.Body)
	}

	other := create(p2, KindWorkItem, &unitOther, "other work item")
	f.event(t, "architect-a", newEvent{Item: other, Event: EventCreated})

	got, err := f.svc.WorkItemCounts(f.db, []ItemID{unitA, unitB, unitA, 999999})
	if err != nil {
		t.Fatalf("WorkItemCounts: %v", err)
	}
	if got[unitA] != 3 {
		t.Errorf("WorkItemCounts[%d] = %d, want 3 (started, reopened and deleted withdrawal)", unitA, got[unitA])
	}
	if count, ok := got[unitB]; ok {
		t.Errorf("WorkItemCounts[%d] = %d, want no entry for a unit without work items", unitB, count)
	}
	if _, ok := got[999999]; ok {
		t.Errorf("WorkItemCounts returned an entry for an unknown parent: %v", got)
	}
	if len(got) != 1 {
		t.Errorf("WorkItemCounts = %v, want only parent %d", got, unitA)
	}

	empty, err := f.svc.WorkItemCounts(f.db, nil)
	if err != nil {
		t.Fatalf("WorkItemCounts(empty): %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("WorkItemCounts(empty) = %v, want empty map", empty)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.svc.WorkItemCounts(f.db.WithContext(ctx), []ItemID{unitA}); err == nil {
		t.Error("WorkItemCounts with canceled context returned nil error")
	}
}

func sizePtr(v int) *int { return &v }

func boolPointer(v bool) *bool { return &v }

func TestSizeOfManyMatchesSizeOf(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")

	setSize := func(event EventID, row sizeRow) {
		t.Helper()
		row.EventID = event
		if err := e.f.db.Where("event_id = ?", event).Delete(&sizeRow{}).Error; err != nil {
			t.Fatalf("clearing size row for event %d: %v", event, err)
		}
		if err := e.f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating size row for event %d: %v", event, err)
		}
	}

	ready := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1c1c1c1"})
	setSize(ready, sizeRow{
		State: SizeReady, Base: "b0b0b0b0", BaseDerived: boolPointer(true), Commits: sizePtr(2),
		CodeFiles: sizePtr(1), CodeAdded: sizePtr(5), CodeDeleted: sizePtr(2),
		TestFiles: sizePtr(2), TestAdded: sizePtr(8), TestDeleted: sizePtr(1),
	})
	landed := e.event("architect-a", newEvent{Item: unit, Event: EventLanded, Commit: "d1d1d1d1"})
	pending := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "e1e1e1e1"})
	noCommits := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted})
	unavailable := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted})
	setSize(noCommits, sizeRow{State: SizeNoCommits})
	setSize(unavailable, sizeRow{State: SizeUnavailable})

	emptyState := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "a2a2a2a2"})
	setSize(emptyState, sizeRow{})

	approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
	setSize(approved, sizeRow{State: SizeReady, Base: "ffff"})
	returned := e.event("architect-a", newEvent{Item: unit, Event: EventReturned})
	setSize(returned, sizeRow{State: SizeReady, Base: "eeee"})
	deleted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "f1f1f1f1"})
	e.delete("architect-a", deleted, "recorded by mistake")

	input := []EventID{ready, landed, pending, noCommits, unavailable, emptyState, approved, returned, deleted, 999999, ready, pending}
	got, err := e.f.svc.SizeOfMany(e.f.db, input)
	if err != nil {
		t.Fatalf("SizeOfMany: %v", err)
	}
	want := make(map[EventID]Size)
	for _, id := range input {
		if _, ok := want[id]; ok {
			continue
		}
		if size := e.f.svc.SizeOf(e.f.db, id); size.State != "" {
			want[id] = size
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SizeOfMany = %+v, want %+v", got, want)
	}
	for _, tc := range []struct {
		id    EventID
		state SizeState
	}{
		{ready, SizeReady},
		{landed, SizePending},
		{pending, SizePending},
		{noCommits, SizeNoCommits},
		{unavailable, SizeUnavailable},
	} {
		if got[tc.id].State != tc.state {
			t.Errorf("SizeOfMany[%d].State = %q, want %q", tc.id, got[tc.id].State, tc.state)
		}
	}
	for _, id := range []EventID{emptyState, approved, returned, deleted, 999999} {
		if size, ok := got[id]; ok {
			t.Errorf("SizeOfMany[%d] = %+v, want no entry", id, size)
		}
	}
	if got, err := e.f.svc.SizeOfMany(e.f.db, nil); err != nil || len(got) != 0 {
		t.Errorf("SizeOfMany(nil) = (%+v, %v), want empty without error", got, err)
	}
}

func TestSizeOfManyQueryFailureLogsError(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1c1c1c1"})

	var logBuf bytes.Buffer
	e.f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if got, err := e.f.svc.SizeOfMany(e.f.db, []EventID{submitted}); err != nil || len(got) != 1 || got[submitted].State != SizePending {
		t.Fatalf("SizeOfMany before failure = (%+v, %v), want pending size", got, err)
	}
	if logBuf.Len() != 0 {
		t.Errorf("successful SizeOfMany wrote logs: %q", logBuf.String())
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := e.f.svc.SizeOfMany(e.f.db.WithContext(ctx), []EventID{submitted}); !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Errorf("SizeOfMany with canceled context = (%+v, %v), want empty and context canceled", got, err)
	}
	if logBuf.Len() != 0 {
		t.Errorf("canceled SizeOfMany wrote logs: %q", logBuf.String())
	}

	const callbackName = "ledger-test-fail-size-many-read"
	if err := e.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "event_sizes" {
			tx.AddError(errors.New("sizes read injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering sizes read failure: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing sizes read failure: %v", err)
		}
	})
	if got, err := e.f.svc.SizeOfMany(e.f.db, []EventID{submitted}); err == nil || len(got) != 0 {
		t.Errorf("SizeOfMany with failed query = (%+v, %v), want error without entries", got, err)
	}
	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("failed SizeOfMany log lines = %q, want one ERROR record", logBuf.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("decoding SizeOfMany log %q: %v", lines[0], err)
	}
	if record["level"] != "ERROR" {
		t.Errorf("SizeOfMany log level = %v, want ERROR", record["level"])
	}
	if record["msg"] != "ledger: loading change sizes failed" {
		t.Errorf("SizeOfMany log msg = %v", record["msg"])
	}
	if got, ok := record["events"].(float64); !ok || got != 1 {
		t.Errorf("SizeOfMany log events = %v, want 1", record["events"])
	}
	if text, _ := record["error"].(string); !strings.Contains(text, "sizes read injected failure") {
		t.Errorf("SizeOfMany log error = %v, want sizes read injected failure", text)
	}
}

func TestSizeOfManyKindQueryFailureLogsError(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1c1c1c1"})

	var logBuf bytes.Buffer
	e.f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sizeQueried, eventsQueried := false, false
	const callbackName = "ledger-test-fail-size-many-kinds"
	if err := e.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		switch tx.Statement.Table {
		case "event_sizes":
			sizeQueried = true
		case "events":
			eventsQueried = true
			tx.AddError(errors.New("events read injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering events read failure: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing events read failure: %v", err)
		}
	})

	if got, err := e.f.svc.SizeOfMany(e.f.db, []EventID{submitted}); err == nil || len(got) != 0 {
		t.Errorf("SizeOfMany with failed kinds query = (%+v, %v), want error without entries", got, err)
	}
	if !sizeQueried || !eventsQueried {
		t.Fatalf("queries run: event_sizes=%t events=%t, want both", sizeQueried, eventsQueried)
	}
	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("failed SizeOfMany log lines = %q, want one ERROR record", logBuf.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("decoding SizeOfMany log %q: %v", lines[0], err)
	}
	if record["level"] != "ERROR" || record["msg"] != "ledger: loading change sizes failed" {
		t.Errorf("SizeOfMany log = %v, want ERROR loading change sizes failed", record)
	}
	if got, ok := record["events"].(float64); !ok || got != 1 {
		t.Errorf("SizeOfMany log events = %v, want 1", record["events"])
	}
	if text, _ := record["error"].(string); !strings.Contains(text, "events read injected failure") {
		t.Errorf("SizeOfMany log error = %v, want events read injected failure", text)
	}
}

// TestSizeOfManyCrossesChunkBoundary checks SizeOfMany handles more than
// eventExtrasChunkSize IDs and returns rows on both sides of that boundary and
// the sizeQueryChunkSize batch boundary at the same offset.
func TestSizeOfManyCrossesChunkBoundary(t *testing.T) {
	t.Parallel()
	if eventExtrasChunkSize%sizeQueryChunkSize != 0 {
		t.Fatalf("eventExtrasChunkSize %d is not a multiple of sizeQueryChunkSize %d",
			eventExtrasChunkSize, sizeQueryChunkSize)
	}
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := itemRow{ProjectID: project, Kind: KindUnit, Title: "many events"}
	sizeMust(t, f.db.Create(&item).Error, "creating item")

	first := f.event(t, "", newEvent{Item: item.ID, Event: EventSubmitted, Commit: "c1c1c1c1"})
	second := f.event(t, "", newEvent{Item: item.ID, Event: EventSubmitted, Commit: "c2c2c2c2"})
	approved := f.event(t, "", newEvent{Item: item.ID, Event: EventApproved})
	for _, id := range []EventID{first, second, approved} {
		sizeMust(t, f.db.Exec(
			"INSERT INTO event_sizes (event_id, state) VALUES (?, ?) "+
				"ON CONFLICT(event_id) DO UPDATE SET state = excluded.state",
			int64(id), string(SizeReady),
		).Error, "setting ready size")
	}

	ids := make([]EventID, eventExtrasChunkSize+2)
	for i := 0; i < eventExtrasChunkSize-1; i++ {
		ids[i] = EventID(1_000_000 + i)
	}
	ids[eventExtrasChunkSize-1] = first
	ids[eventExtrasChunkSize] = second
	ids[eventExtrasChunkSize+1] = approved
	got, err := f.svc.SizeOfMany(f.db, ids)
	if err != nil {
		t.Fatalf("SizeOfMany: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("SizeOfMany entries = %d, want 2", len(got))
	}
	for _, id := range []EventID{first, second} {
		if size, ok := got[id]; !ok || size.State != SizeReady {
			t.Errorf("SizeOfMany[%d] = (%+v, %v), want ready size", id, size, ok)
		}
	}
	if size, ok := got[approved]; ok {
		t.Errorf("SizeOfMany[%d] = %+v, want no entry for an approved event after the boundary", approved, size)
	}
}
