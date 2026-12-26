package ledger

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

func chunkTestInsertItems(tx *gorm.DB, start ItemID, count int, project external.ProjectID, kind Kind) error {
	return chunkInsertSeries(tx, "items", "id, project_id, kind, title",
		"? + i, ?, ?, 'chunk-' || ? || '-' || i", count,
		int64(start), int64(project), string(kind), string(kind))
}

// TestChunkLoadOverVariableLimit checks the core item and event reads across
// item, event and ID lists larger than the bound-variable limit.
func TestChunkLoadOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := chunkFixture(t)
	project := f.external.addProject("example/app")
	denseProject := f.external.addProject("example/dense")
	const count = chunkCount
	const denseItemStart = ItemID(count + 1)
	const denseEventStart = int64(100000)
	at := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	ids := make([]ItemID, count)
	denseIDs := make([]ItemID, count)
	boundaries := []int{0, sqlIDChunkSize - 1, sqlIDChunkSize, sqlIDChunkSize + 1, count - 1}
	for i := range ids {
		ids[i] = ItemID(i + 1)
		denseIDs[i] = denseItemStart + ItemID(i)
	}
	firstItem, lastItem := ids[0], ids[count-1]
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := chunkTestInsertItems(tx, 1, count, project, KindUnit); err != nil {
			return err
		}
		if err := chunkTestInsertItems(tx, denseItemStart, count, denseProject, KindUnit); err != nil {
			return err
		}
		if err := chunkInsertRows(tx, "events", "id, item_id, position, at, event", 5, len(boundaries), func(i int) []any {
			return []any{int64(i + 1), int64(ids[boundaries[i]]), 1, at, string(EventCreated)}
		}); err != nil {
			return err
		}
		if err := chunkInsertSeries(tx, "events", "id, item_id, position, at, event",
			"? + i, ? + i, 1, ?, ?", count,
			denseEventStart, int64(denseItemStart), at, string(EventCreated)); err != nil {
			return err
		}
		if err := chunkInsertRows(tx, "defect_origins", "item_id, unknown, at", 3, 2, func(i int) []any {
			if i == 0 {
				return []any{int64(firstItem), "old", at}
			}
			return []any{int64(lastItem), "", at}
		}); err != nil {
			return err
		}
		if err := chunkInsertRows(tx, "defect_origin_units", "item_id, origin_item_id", 2, 1, func(int) []any {
			return []any{int64(lastItem), int64(firstItem)}
		}); err != nil {
			return err
		}
		if err := chunkInsertRows(tx, "metrics", "project_id, item_id, name, value, at", 5, 2, func(i int) []any {
			if i == 0 {
				return []any{int64(project), int64(lastItem), "reported", 2.0, at}
			}
			return []any{int64(project), int64(firstItem), "reported", 1.0, at}
		}); err != nil {
			return err
		}
		return chunkInsertRows(tx, "items", "id, project_id, kind, parent, title", 5, 2, func(i int) []any {
			if i == 0 {
				return []any{int64(1000001), int64(project), string(KindWorkItem), int64(firstItem), "work first"}
			}
			return []any{int64(1000002), int64(project), string(KindWorkItem), int64(lastItem), "work last"}
		})
	}); err != nil {
		t.Fatalf("seeding chunk load data: %v", err)
	}

	t.Run("List", func(t *testing.T) {
		t.Parallel()
		listed, err := f.svc.List(f.db, Filter{Project: project, Kinds: []Kind{KindUnit}})
		if err != nil {
			t.Fatalf("List over variable limit: %v", err)
		}
		if len(listed) != count {
			t.Fatalf("List items = %d, want %d", len(listed), count)
		}
		for _, i := range boundaries {
			item := listed[i]
			if item.ID != ids[i] || item.Status != EventCreated || !item.StatusAt.Equal(at) {
				t.Fatalf("listed[%d] = %+v, want id %d created at %v", i, item, ids[i], at)
			}
		}
	})

	t.Run("EventsMany", func(t *testing.T) {
		t.Parallel()
		eventsMany, err := f.svc.EventsMany(f.db, ids)
		if err != nil {
			t.Fatalf("EventsMany over variable limit: %v", err)
		}
		if len(eventsMany) != count {
			t.Fatalf("EventsMany entries = %d, want %d", len(eventsMany), count)
		}
		for _, i := range boundaries {
			records := eventsMany[ids[i]]
			if len(records) != 1 || records[0].Item != ids[i] || records[0].Event != EventCreated {
				t.Fatalf("EventsMany[%d] = %+v, want one created event", ids[i], records)
			}
		}
	})

	t.Run("EventTimes", func(t *testing.T) {
		t.Parallel()
		eventIDs := make([]EventID, count)
		for i := range eventIDs {
			eventIDs[i] = EventID(denseEventStart + int64(i))
		}
		times, err := loadEventTimes(f.db, eventIDs)
		if err != nil {
			t.Fatalf("loadEventTimes over variable limit: %v", err)
		}
		if len(times) != count {
			t.Fatalf("loadEventTimes entries = %d, want %d", len(times), count)
		}
		for _, i := range boundaries {
			if got := times[eventIDs[i]]; !got.Equal(at) {
				t.Fatalf("loadEventTimes[%d] = %v, want %v", eventIDs[i], got, at)
			}
		}
	})

	t.Run("ContentSnapshot", func(t *testing.T) {
		t.Parallel()
		snapshotItems, snapshotEvents, err := f.svc.ContentSnapshot(f.db, denseProject, 0)
		if err != nil {
			t.Fatalf("ContentSnapshot over variable limit: %v", err)
		}
		if len(snapshotItems) != count || len(snapshotEvents) != count {
			t.Fatalf("ContentSnapshot = %d items, %d events; want %d each",
				len(snapshotItems), len(snapshotEvents), count)
		}
		for _, i := range boundaries {
			if snapshotItems[i].ID != denseIDs[i] || snapshotItems[i].Status != EventCreated {
				t.Fatalf("snapshotItems[%d] = %+v, want item %d created", i, snapshotItems[i], denseIDs[i])
			}
			if len(snapshotEvents[denseIDs[i]]) != 1 {
				t.Fatalf("snapshot events of item %d = %d, want 1", denseIDs[i], len(snapshotEvents[denseIDs[i]]))
			}
		}
	})

	t.Run("EventsSince", func(t *testing.T) {
		t.Parallel()
		since, err := f.svc.EventsSince(f.db, denseProject, []Event{EventCreated}, time.Time{})
		if err != nil {
			t.Fatalf("EventsSince over variable limit: %v", err)
		}
		if len(since) != count {
			t.Fatalf("EventsSince records = %d, want %d", len(since), count)
		}
		if since[0].Item != denseIDs[0] || since[len(since)-1].Item != denseIDs[count-1] ||
			!since[0].ChangesStatus || !since[len(since)-1].ChangesStatus {
			t.Fatalf("EventsSince boundaries = first %+v last %+v", since[0], since[len(since)-1])
		}
	})

	t.Run("LoadState", func(t *testing.T) {
		t.Parallel()
		state, err := f.svc.loadState(f.db, ids)
		if err != nil {
			t.Fatalf("loadState over variable limit: %v", err)
		}
		if len(state.rows) != count || len(state.book.Items) != count {
			t.Fatalf("loadState rows=%d book items=%d, want %d", len(state.rows), len(state.book.Items), count)
		}
		if events := state.book.Items[ids[count-1]].Events; len(events) != 1 || events[0].Event != EventCreated {
			t.Fatalf("loadState events of last item = %+v, want one created event", events)
		}
	})

	t.Run("BlockingClosure", func(t *testing.T) {
		t.Parallel()
		closureRows, _, err := loadBlockingClosure(f.db, ids)
		if err != nil {
			t.Fatalf("loadBlockingClosure over variable limit: %v", err)
		}
		if len(closureRows) != count {
			t.Fatalf("loadBlockingClosure rows = %d, want %d", len(closureRows), count)
		}
	})

	t.Run("EventKinds", func(t *testing.T) {
		t.Parallel()
		kinds, err := loadEventKinds(f.db, ids)
		if err != nil {
			t.Fatalf("loadEventKinds over variable limit: %v", err)
		}
		if len(kinds) != len(boundaries) {
			t.Fatalf("loadEventKinds entries = %d, want %d", len(kinds), len(boundaries))
		}
		for _, i := range boundaries {
			got := kinds[ids[i]]
			if len(got) != 1 || got[0].Event != EventCreated {
				t.Fatalf("loadEventKinds[%d] = %+v, want one created event", ids[i], got)
			}
		}
	})

	t.Run("UnmetSince", func(t *testing.T) {
		t.Parallel()
		unmet, err := loadUnmetSince(f.db, ids)
		if err != nil {
			t.Fatalf("loadUnmetSince over variable limit: %v", err)
		}
		if len(unmet) != 0 {
			t.Fatalf("loadUnmetSince = %d entries, want 0", len(unmet))
		}
	})

	t.Run("Origins", func(t *testing.T) {
		t.Parallel()
		origins, err := f.svc.Origins(f.db, ids)
		if err != nil {
			t.Fatalf("Origins over variable limit: %v", err)
		}
		if got := origins[ids[0]]; got.Unknown != "old" || len(got.Items) != 0 {
			t.Fatalf("Origins first = %+v, want old unknown", got)
		}
		if got := origins[ids[count-1]]; got.Unknown != "" || len(got.Items) != 1 || got.Items[0] != ids[0] {
			t.Fatalf("Origins last = %+v, want item %d", got, ids[0])
		}
	})

	t.Run("Metrics", func(t *testing.T) {
		t.Parallel()
		metrics, err := f.svc.Metrics(f.db, Filter{Project: project, Items: ids})
		if err != nil {
			t.Fatalf("Metrics over variable limit: %v", err)
		}
		if len(metrics) != 2 || metrics[0].Item != lastItem || metrics[1].Item != firstItem {
			t.Fatalf("Metrics = %+v, want last item then first item by insertion order", metrics)
		}
	})

	t.Run("WorkItemCounts", func(t *testing.T) {
		t.Parallel()
		counts, err := f.svc.WorkItemCounts(f.db, ids)
		if err != nil {
			t.Fatalf("WorkItemCounts over variable limit: %v", err)
		}
		if len(counts) != 2 || counts[firstItem] != 1 || counts[lastItem] != 1 {
			t.Fatalf("WorkItemCounts = %v, want one each for first and last parent", counts)
		}
	})
}

// TestChunkLoadBoundaryOrdering checks results and per-item ordering across
// the chunk boundary.
func TestChunkLoadBoundaryOrdering(t *testing.T) {
	t.Parallel()
	f := chunkFixture(t)
	project := f.external.addProject("example/app")
	count := sqlIDChunkSize + 1
	at := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	ids := make([]ItemID, count)
	for i := range ids {
		ids[i] = ItemID(i + 1)
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := chunkTestInsertItems(tx, 1, count, project, KindUnit); err != nil {
			return err
		}
		if err := chunkInsertSeries(tx, "events", "id, item_id, position, at, event",
			"? + i, ? + i, 1, ?, ?", count,
			int64(1), int64(1), at, string(EventCreated)); err != nil {
			return err
		}
		extras := []eventRow{
			{ID: EventID(count + 1), ItemID: ids[sqlIDChunkSize-1], Position: 2, At: at.Add(time.Minute), Event: EventStarted},
			{ID: EventID(count + 2), ItemID: ids[sqlIDChunkSize], Position: 2, At: at.Add(time.Minute), Event: EventSubmitted},
		}
		return chunkInsertRows(tx, "events", "id, item_id, position, at, event", 5, len(extras), func(i int) []any {
			row := extras[i]
			return []any{int64(row.ID), int64(row.ItemID), row.Position, row.At, string(row.Event)}
		})
	}); err != nil {
		t.Fatalf("seeding boundary data: %v", err)
	}

	listed, err := f.svc.List(f.db, Filter{Project: project})
	if err != nil {
		t.Fatalf("List at chunk boundary: %v", err)
	}
	if len(listed) != count {
		t.Fatalf("List items = %d, want %d", len(listed), count)
	}
	for i, item := range listed {
		if item.ID != ids[i] {
			t.Fatalf("listed[%d].ID = %d, want %d", i, item.ID, ids[i])
		}
	}
	if listed[sqlIDChunkSize-1].Status != EventStarted || listed[sqlIDChunkSize].Status != EventSubmitted {
		t.Fatalf("boundary statuses = %q, %q; want started, submitted",
			listed[sqlIDChunkSize-1].Status, listed[sqlIDChunkSize].Status)
	}

	got, err := f.svc.EventsMany(f.db, ids)
	if err != nil {
		t.Fatalf("EventsMany at chunk boundary: %v", err)
	}
	if records := got[ids[sqlIDChunkSize-1]]; len(records) != 2 ||
		records[0].Position != 1 || records[1].Event != EventStarted {
		t.Fatalf("events before boundary = %+v, want created then started", records)
	}
	if records := got[ids[sqlIDChunkSize]]; len(records) != 2 ||
		records[0].Position != 1 || records[1].Event != EventSubmitted {
		t.Fatalf("events after boundary = %+v, want created then submitted", records)
	}
}

// TestChunkBetweenDisplayStatusOverVariableLimit checks the display-status
// query for dispatched events chunks item histories.
func TestChunkBetweenDisplayStatusOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := chunkFixture(t)
	project := f.external.addProject("example/app")
	f.sessions.add("engineer", project)
	item := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "between item"})
	created := f.event(t, "", newEvent{Item: item, Event: EventCreated})
	dispatched := f.event(t, "", newEvent{Item: item, Event: EventDispatched})
	_ = created

	selected := make([]eventRow, chunkCount)
	selected[0] = eventRow{ID: dispatched, ItemID: item, Event: EventDispatched}
	for i := 1; i < len(selected); i++ {
		selected[i] = eventRow{ID: EventID(1_000_000 + i), ItemID: ItemID(500_000 + i), Event: EventDispatched}
	}
	status, err := loadDisplayEventStatus(f.db, selected)
	if err != nil {
		t.Fatalf("loadDisplayEventStatus over variable limit: %v", err)
	}
	if len(status) != len(selected) {
		t.Fatalf("status entries = %d, want %d", len(status), len(selected))
	}
	if !status[dispatched] {
		t.Fatalf("dispatched event %d status = false, want true", dispatched)
	}
	if status[selected[1].ID] {
		t.Fatalf("unbacked dispatched event %d status = true, want false", selected[1].ID)
	}
}
