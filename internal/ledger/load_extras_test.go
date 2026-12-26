package ledger

import (
	"reflect"
	"testing"
)

// TestLoadEventExtrasOverVariableLimit checks event causes and metrics load for
// more event IDs than the bound-variable limit allows in one IN list,
// preserving order and the empty non-nil defaults for every requested event.
func TestLoadEventExtrasOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := chunkFixture(t)
	project := f.external.addProject("example/app")
	item := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unit"})
	at := f.clock.Now()

	const idCount = chunkCount
	ids := make([]EventID, idCount)
	for i := range ids {
		ids[i] = EventID(i + 1)
	}
	middle := EventID(sqlIDChunkSize + sqlIDChunkSize/2)
	marked := []EventID{1, middle, idCount}
	for _, id := range marked {
		event := eventRow{ID: id, ItemID: item, Position: int(id), At: at, Event: EventSubmitted}
		if err := f.db.Create(&event).Error; err != nil {
			t.Fatalf("creating event %d: %v", id, err)
		}
	}
	for _, row := range []eventCauseRow{
		{EventID: 1, Position: 1, Kind: "decision", Ref: 3},
		{EventID: 1, Position: 2, Kind: "event", Ref: 2},
		{EventID: middle, Position: 1, Kind: "pending", Ref: 7},
		{EventID: idCount, Position: 1, Kind: "pending", Ref: 9},
	} {
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating cause row %+v: %v", row, err)
		}
	}
	itemValue, eventValue := item, EventID(1)
	metricValue := middle
	for _, row := range []metricRow{
		{ProjectID: project, ItemID: &itemValue, EventID: &eventValue, Name: "tokens", Value: 12, At: at},
		{ProjectID: project, ItemID: &itemValue, EventID: &metricValue, Name: "returned-items", Value: 2, At: at},
	} {
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating metric row %+v: %v", row, err)
		}
	}

	causes, metrics, err := loadEventExtras(f.db, ids)
	if err != nil {
		t.Fatalf("loadEventExtras over variable limit: %v", err)
	}
	if len(causes) != len(ids) || len(metrics) != len(ids) {
		t.Fatalf("loadEventExtras sizes = causes %d metrics %d, want %d", len(causes), len(metrics), len(ids))
	}
	wantCauses := map[EventID][]Cause{
		1:       {{Kind: "decision", ID: 3}, {Kind: "event", ID: 2}},
		middle:  {{Kind: "pending", ID: 7}},
		idCount: {{Kind: "pending", ID: 9}},
	}
	wantMetrics := map[EventID]map[string]float64{
		1:      {"tokens": 12},
		middle: {"returned-items": 2},
	}
	for _, id := range ids {
		wantCause := wantCauses[id]
		if wantCause == nil {
			wantCause = []Cause{}
		}
		if got := causes[id]; !reflect.DeepEqual(got, wantCause) {
			t.Fatalf("causes[%d] = %#v, want %#v", id, got, wantCause)
		}
		wantMetric := wantMetrics[id]
		if wantMetric == nil {
			wantMetric = map[string]float64{}
		}
		if got := metrics[id]; !reflect.DeepEqual(got, wantMetric) {
			t.Fatalf("metrics[%d] = %#v, want %#v", id, got, wantMetric)
		}
	}
}

// TestLoadEventExtrasEmpty verifies empty input returns non-nil empty maps
// without querying.
func TestLoadEventExtrasEmpty(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	causes, metrics, err := loadEventExtras(f.db, nil)
	if err != nil {
		t.Fatalf("loadEventExtras(nil): %v", err)
	}
	if causes == nil || metrics == nil || len(causes) != 0 || len(metrics) != 0 {
		t.Fatalf("loadEventExtras(nil) = %#v, %#v; want non-nil empty maps", causes, metrics)
	}
}
