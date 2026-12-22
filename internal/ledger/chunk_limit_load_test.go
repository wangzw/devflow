package ledger

import (
	"fmt"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
)

func chunkTestSeedItems(t *testing.T, f *fixture, project external.ProjectID, kind Kind, count int) []itemRow {
	t.Helper()
	rows := make([]itemRow, count)
	for i := range rows {
		rows[i] = itemRow{
			ProjectID: project,
			Kind:      kind,
			Title:     fmt.Sprintf("chunk-%s-%d", kind, i),
		}
	}
	if err := f.db.CreateInBatches(&rows, 500).Error; err != nil {
		t.Fatalf("creating %d %s items: %v", count, kind, err)
	}
	var saved []itemRow
	if err := f.db.Where("project_id = ? AND kind = ?", project, kind).Order("id ASC").Find(&saved).Error; err != nil {
		t.Fatalf("reading %d %s items: %v", count, kind, err)
	}
	if len(saved) != count {
		t.Fatalf("created %d %s items, found %d", count, kind, len(saved))
	}
	return saved
}

func chunkTestSeedCreatedEvents(t *testing.T, f *fixture, items []itemRow, at time.Time) {
	t.Helper()
	rows := make([]eventRow, len(items))
	for i := range items {
		rows[i] = eventRow{ItemID: items[i].ID, Position: 1, At: at, Event: EventCreated}
	}
	if err := f.db.CreateInBatches(&rows, 500).Error; err != nil {
		t.Fatalf("creating events for %d items: %v", len(items), err)
	}
}

// TestChunkLoadOverVariableLimit checks the core item and event reads across
// item, event and ID lists larger than SQLite's bound-variable limit.
func TestChunkLoadOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.sessions.add("architect", project)
	const count = 33000
	items := chunkTestSeedItems(t, f, project, KindUnit, count)
	at := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	chunkTestSeedCreatedEvents(t, f, items, at)
	ids := make([]ItemID, count)
	for i := range items {
		ids[i] = items[i].ID
	}

	listed, err := f.svc.List(f.db, Filter{Project: project, Kinds: []Kind{KindUnit}})
	if err != nil {
		t.Fatalf("List over variable limit: %v", err)
	}
	if len(listed) != count {
		t.Fatalf("List items = %d, want %d", len(listed), count)
	}
	for _, i := range []int{0, 9999, 10000, 10001, count - 1} {
		item := listed[i]
		if item.ID != ids[i] || item.Status != EventCreated || !item.StatusAt.Equal(at) {
			t.Fatalf("listed[%d] = %+v, want id %d created at %v", i, item, ids[i], at)
		}
	}

	eventsMany, err := f.svc.EventsMany(f.db, ids)
	if err != nil {
		t.Fatalf("EventsMany over variable limit: %v", err)
	}
	if len(eventsMany) != count {
		t.Fatalf("EventsMany entries = %d, want %d", len(eventsMany), count)
	}
	for _, i := range []int{0, 9999, 10000, 10001, count - 1} {
		records := eventsMany[ids[i]]
		if len(records) != 1 || records[0].Item != ids[i] || records[0].Event != EventCreated {
			t.Fatalf("EventsMany[%d] = %+v, want one created event", ids[i], records)
		}
	}

	snapshotItems, snapshotEvents, err := f.svc.ContentSnapshot(f.db, project, 0)
	if err != nil {
		t.Fatalf("ContentSnapshot over variable limit: %v", err)
	}
	if len(snapshotItems) != count || len(snapshotEvents) != count {
		t.Fatalf("ContentSnapshot = %d items, %d events; want %d each",
			len(snapshotItems), len(snapshotEvents), count)
	}
	for _, i := range []int{0, 9999, 10000, 10001, count - 1} {
		if snapshotItems[i].ID != ids[i] || snapshotItems[i].Status != EventCreated {
			t.Fatalf("snapshotItems[%d] = %+v, want item %d created", i, snapshotItems[i], ids[i])
		}
		if len(snapshotEvents[ids[i]]) != 1 {
			t.Fatalf("snapshot events of item %d = %d, want 1", ids[i], len(snapshotEvents[ids[i]]))
		}
	}

	since, err := f.svc.EventsSince(f.db, project, []Event{EventCreated}, time.Time{})
	if err != nil {
		t.Fatalf("EventsSince over variable limit: %v", err)
	}
	if len(since) != count {
		t.Fatalf("EventsSince records = %d, want %d", len(since), count)
	}
	if since[0].Item != ids[0] || since[len(since)-1].Item != ids[count-1] ||
		!since[0].ChangesStatus || !since[len(since)-1].ChangesStatus {
		t.Fatalf("EventsSince boundaries = first %+v last %+v", since[0], since[len(since)-1])
	}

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

	closureRows, _, err := loadBlockingClosure(f.db, ids)
	if err != nil {
		t.Fatalf("loadBlockingClosure over variable limit: %v", err)
	}
	if len(closureRows) != count {
		t.Fatalf("loadBlockingClosure rows = %d, want %d", len(closureRows), count)
	}

	kinds, err := loadEventKinds(f.db, ids)
	if err != nil {
		t.Fatalf("loadEventKinds over variable limit: %v", err)
	}
	if len(kinds) != count {
		t.Fatalf("loadEventKinds entries = %d, want %d", len(kinds), count)
	}
	if got := kinds[ids[10000]]; len(got) != 1 || got[0].Event != EventCreated {
		t.Fatalf("loadEventKinds boundary = %+v, want one created event", got)
	}

	unmet, err := loadUnmetSince(f.db, ids)
	if err != nil {
		t.Fatalf("loadUnmetSince over variable limit: %v", err)
	}
	if len(unmet) != 0 {
		t.Fatalf("loadUnmetSince = %d entries, want 0", len(unmet))
	}

	if createErr := f.db.Create(&defectOriginRow{ItemID: ids[0], Unknown: "old", At: at}).Error; createErr != nil {
		t.Fatalf("creating defect origin: %v", createErr)
	}
	if createErr := f.db.Create(&defectOriginRow{ItemID: ids[count-1], At: at}).Error; createErr != nil {
		t.Fatalf("creating defect origin: %v", createErr)
	}
	if createErr := f.db.Create(&defectOriginUnitRow{ItemID: ids[count-1], OriginItemID: ids[0]}).Error; createErr != nil {
		t.Fatalf("creating defect origin unit: %v", createErr)
	}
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

	firstItem, lastItem := ids[0], ids[count-1]
	if createErr := f.db.Create(&metricRow{
		ProjectID: project, ItemID: &lastItem, Name: "reported", Value: 2, At: at,
	}).Error; createErr != nil {
		t.Fatalf("creating metric: %v", createErr)
	}
	if createErr := f.db.Create(&metricRow{
		ProjectID: project, ItemID: &firstItem, Name: "reported", Value: 1, At: at,
	}).Error; createErr != nil {
		t.Fatalf("creating metric: %v", createErr)
	}
	metrics, err := f.svc.Metrics(f.db, Filter{Project: project, Items: ids})
	if err != nil {
		t.Fatalf("Metrics over variable limit: %v", err)
	}
	if len(metrics) != 2 || metrics[0].Item != lastItem || metrics[1].Item != firstItem {
		t.Fatalf("Metrics = %+v, want last item then first item by insertion order", metrics)
	}

	parentFirst, parentLast := ids[0], ids[count-1]
	workFirst := itemRow{ProjectID: project, Kind: KindWorkItem, Parent: &parentFirst, Title: "work first"}
	workLast := itemRow{ProjectID: project, Kind: KindWorkItem, Parent: &parentLast, Title: "work last"}
	if createErr := f.db.Create(&workFirst).Error; createErr != nil {
		t.Fatalf("creating work item: %v", createErr)
	}
	if createErr := f.db.Create(&workLast).Error; createErr != nil {
		t.Fatalf("creating work item: %v", createErr)
	}
	counts, err := f.svc.WorkItemCounts(f.db, ids)
	if err != nil {
		t.Fatalf("WorkItemCounts over variable limit: %v", err)
	}
	if len(counts) != 2 || counts[parentFirst] != 1 || counts[parentLast] != 1 {
		t.Fatalf("WorkItemCounts = %v, want one each for first and last parent", counts)
	}
}

// TestChunkLoadBoundaryOrdering checks results and per-item ordering across
// the 10000/10001 chunk boundary.
func TestChunkLoadBoundaryOrdering(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	const count = 10001
	items := chunkTestSeedItems(t, f, project, KindUnit, count)
	at := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	events := make([]eventRow, 0, count+2)
	for i := range items {
		event := EventCreated
		events = append(events, eventRow{ItemID: items[i].ID, Position: 1, At: at, Event: event})
	}
	events = append(events,
		eventRow{ItemID: items[9999].ID, Position: 2, At: at.Add(time.Minute), Event: EventStarted},
		eventRow{ItemID: items[10000].ID, Position: 2, At: at.Add(time.Minute), Event: EventSubmitted},
	)
	if err := f.db.CreateInBatches(&events, 500).Error; err != nil {
		t.Fatalf("creating boundary events: %v", err)
	}
	ids := make([]ItemID, count)
	for i := range items {
		ids[i] = items[i].ID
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
	if listed[9999].Status != EventStarted || listed[10000].Status != EventSubmitted {
		t.Fatalf("boundary statuses = %q, %q; want started, submitted",
			listed[9999].Status, listed[10000].Status)
	}

	got, err := f.svc.EventsMany(f.db, ids)
	if err != nil {
		t.Fatalf("EventsMany at chunk boundary: %v", err)
	}
	if records := got[items[9999].ID]; len(records) != 2 ||
		records[0].Position != 1 || records[1].Event != EventStarted {
		t.Fatalf("events before boundary = %+v, want created then started", records)
	}
	if records := got[items[10000].ID]; len(records) != 2 ||
		records[0].Position != 1 || records[1].Event != EventSubmitted {
		t.Fatalf("events after boundary = %+v, want created then submitted", records)
	}
}

// TestChunkBetweenDisplayStatusOverVariableLimit checks the display-status
// query for dispatched events chunks item histories.
func TestChunkBetweenDisplayStatusOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.sessions.add("engineer", project)
	item := chunkTestSeedItems(t, f, project, KindUnit, 1)[0]
	created := f.event(t, "", newEvent{Item: item.ID, Event: EventCreated})
	dispatched := f.event(t, "", newEvent{Item: item.ID, Event: EventDispatched})
	_ = created

	selected := make([]eventRow, 33000)
	selected[0] = eventRow{ID: dispatched, ItemID: item.ID, Event: EventDispatched}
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
