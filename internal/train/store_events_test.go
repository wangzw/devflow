package train

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

// TestEventsStoreAppendSchemaAndCursor checks event append schema_version injection, cursor updates and validation.
func TestEventsStoreAppendSchemaAndCursor(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")

	empty, cursor, err := st.appendEvents(db, storeTestRepoA, "main", nil)
	if err != nil {
		t.Fatalf("appendEvents(empty): %v", err)
	}
	if empty == nil || len(empty) != 0 || cursor != 0 {
		t.Fatalf("appendEvents(empty) = %#v cursor=%d, want non-nil empty and 0", empty, cursor)
	}

	at := time.Date(2026, 12, 14, 17, 42, 10, 123456789, time.FixedZone("UTC+8", 8*3600))
	type acceptedPayload struct {
		SegmentID int64  `json:"segment_id"`
		Kind      string `json:"kind"`
		Branch    string `json:"branch"`
		Head      string `json:"head"`
	}
	events, cursor, err := st.appendEvents(db, storeTestRepoA, "main", []EventDraft{
		{Type: "segment_accepted", At: at, Payload: acceptedPayload{SegmentID: 17, Kind: "segment", Branch: "train/main/17", Head: "abc"}},
		{Type: "target_paused", At: at.Add(time.Minute), Payload: map[string]any{"reason": "maintenance", "requested_by": "ops"}},
	})
	if err != nil {
		t.Fatalf("appendEvents: %v", err)
	}
	if len(events) != 2 || cursor != 2 {
		t.Fatalf("appendEvents returned %d events cursor=%d, want 2 and 2", len(events), cursor)
	}
	if ids := storeTestEventIDs(t, events); !reflect.DeepEqual(ids, []int64{1, 2}) {
		t.Errorf("event ids = %v, want [1 2]", ids)
	}
	target, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey: %v", err)
	}
	if target.LastCursor != 2 {
		t.Errorf("target last_cursor = %d, want 2", target.LastCursor)
	}

	var stored []eventRow
	if err = db.Order("id ASC").Find(&stored).Error; err != nil {
		t.Fatalf("reading stored events: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored events = %d, want 2", len(stored))
	}
	if stored[0].Repo != storeTestRepoA || stored[1].Repo != storeTestRepoA {
		t.Errorf("stored event repos = %q/%q, want %q", stored[0].Repo, stored[1].Repo, storeTestRepoA)
	}
	var payload map[string]any
	if err = json.Unmarshal([]byte(stored[0].Payload), &payload); err != nil {
		t.Fatalf("decoding stored payload: %v", err)
	}
	var firstPayloadKeys []string
	for key := range payload {
		firstPayloadKeys = append(firstPayloadKeys, key)
	}
	slices.Sort(firstPayloadKeys)
	if want := []string{"branch", "head", "kind", "schema_version", "segment_id"}; !reflect.DeepEqual(firstPayloadKeys, want) {
		t.Errorf("stored payload keys = %v, want %v", firstPayloadKeys, want)
	}
	if payload["schema_version"] != float64(1) || payload["segment_id"] != float64(17) || payload["branch"] != "train/main/17" {
		t.Errorf("stored payload = %v", payload)
	}
	if stored[0].At.Location() != time.UTC || !stored[0].At.Equal(at) {
		t.Errorf("stored at = %v, want %v in UTC", stored[0].At, at)
	}

	firstFields := storeTestEventJSON(t, events[0])
	if firstFields["id"] != float64(1) || firstFields["type"] != "segment_accepted" || firstFields["target"] != "main" {
		t.Errorf("first event fields = %v", firstFields)
	}
	if firstFields["schema_version"] != float64(1) || firstFields["segment_id"] != float64(17) || firstFields["kind"] != "segment" || firstFields["branch"] != "train/main/17" || firstFields["head"] != "abc" {
		t.Errorf("first event payload fields = %v", firstFields)
	}
	if _, nested := firstFields["payload"]; nested {
		t.Errorf("event payload is nested instead of flat: %v", firstFields)
	}
	atText, _ := firstFields["at"].(string)
	parsedAt, err := time.Parse(time.RFC3339Nano, atText)
	if err != nil {
		t.Fatalf("event at %q is not RFC3339: %v", atText, err)
	}
	if !parsedAt.Equal(at) {
		t.Errorf("event at = %v, want %v", parsedAt, at)
	}
	secondFields := storeTestEventJSON(t, events[1])
	if secondFields["type"] != "target_paused" || secondFields["target"] != "main" || secondFields["reason"] != "maintenance" || secondFields["requested_by"] != "ops" || secondFields["schema_version"] != float64(1) {
		t.Errorf("second event fields = %v", secondFields)
	}

	override, overrideCursor, err := st.appendEvents(db, storeTestRepoA, "main", []EventDraft{{
		Type: "segment_voided", At: at.Add(2 * time.Minute), Payload: map[string]any{"schema_version": 2, "reason": "cancelled"},
	}})
	if err != nil {
		t.Fatalf("appendEvents schema override: %v", err)
	}
	if overrideCursor != 3 {
		t.Errorf("cursor after schema override = %d, want 3", overrideCursor)
	}
	if fields := storeTestEventJSON(t, override[0]); fields["schema_version"] != float64(1) || fields["reason"] != "cancelled" {
		t.Errorf("schema_version override event = %v", fields)
	}

	noPayload, noPayloadCursor, err := st.appendEvents(db, storeTestRepoA, "main", []EventDraft{{
		Type: "target_changed_externally", At: at.Add(3 * time.Minute), Payload: nil,
	}})
	if err != nil {
		t.Fatalf("appendEvents nil payload: %v", err)
	}
	if noPayloadCursor != 4 {
		t.Errorf("cursor after nil payload = %d, want 4", noPayloadCursor)
	}
	if fields := storeTestEventJSON(t, noPayload[0]); fields["schema_version"] != float64(1) || fields["target"] != "main" {
		t.Errorf("nil payload event = %v", fields)
	}

	if _, _, err = st.appendEvents(db, storeTestRepoA, "main", []EventDraft{{
		Type: "bad", At: at, Payload: []string{"not-an-object"},
	}}); err == nil {
		t.Error("appending an array payload succeeded, want an error")
	}
	if _, _, err = st.appendEvents(db, storeTestRepoA, "main", []EventDraft{{
		Type: "", At: at, Payload: map[string]any{"tag": "x"},
	}}); err == nil {
		t.Error("appending an event without a type succeeded, want an error")
	}
	afterFailures, cursorAfterFailures, err := st.appendEvents(db, storeTestRepoA, "main", []EventDraft{})
	if err != nil {
		t.Fatalf("appendEvents(empty) after failures: %v", err)
	}
	if len(afterFailures) != 0 || cursorAfterFailures != 4 {
		t.Errorf("empty append after failures = %d events cursor=%d, want 0 and 4", len(afterFailures), cursorAfterFailures)
	}
	all, err := st.eventsAfter(db, storeTestRepoA, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter: %v", err)
	}
	if ids := storeTestEventIDs(t, all); !reflect.DeepEqual(ids, []int64{1, 2, 3, 4}) {
		t.Errorf("eventsAfter ids = %v, want [1 2 3 4]", ids)
	}
}

// TestEventsStoreRetentionBoundsAndAfter checks eventBounds and eventsAfter after retention deletions.
func TestEventsStoreRetentionBoundsAndAfter(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "empty")

	makeDrafts := func(start int, count int) []EventDraft {
		drafts := make([]EventDraft, 0, count)
		for i := 0; i < count; i++ {
			drafts = append(drafts, EventDraft{
				Type:    "segment_accepted",
				At:      storeTestBaseTime.Add(time.Duration(start+i) * time.Second),
				Payload: map[string]any{"tag": "x"},
			})
		}
		return drafts
	}
	mainEvents, mainCursor := storeTestAppend(t, db, st, storeTestRepoA, "main", makeDrafts(0, 5)...)
	integEvents, integCursor := storeTestAppend(t, db, st, storeTestRepoA, "integ", makeDrafts(10, 2)...)
	if mainCursor != 5 || integCursor != 7 {
		t.Fatalf("cursors = %d/%d, want 5/7", mainCursor, integCursor)
	}
	if ids := storeTestEventIDs(t, mainEvents); !reflect.DeepEqual(ids, []int64{1, 2, 3, 4, 5}) {
		t.Errorf("main event ids = %v, want [1 2 3 4 5]", ids)
	}
	if ids := storeTestEventIDs(t, integEvents); !reflect.DeepEqual(ids, []int64{6, 7}) {
		t.Errorf("integ event ids = %v, want [6 7]", ids)
	}

	gotIDs := func(after, until int64, limit int) []int64 {
		t.Helper()
		events, err := st.eventsAfter(db, storeTestRepoA, "main", after, until, limit)
		if err != nil {
			t.Fatalf("eventsAfter(%d,%d,%d): %v", after, until, limit, err)
		}
		if events == nil {
			t.Fatalf("eventsAfter(%d,%d,%d) returned a nil slice", after, until, limit)
		}
		return storeTestEventIDs(t, events)
	}
	cases := []struct {
		name         string
		after, until int64
		limit        int
		want         []int64
	}{
		{"all", 0, 0, 0, []int64{1, 2, 3, 4, 5}},
		{"after and inclusive until", 2, 4, 10, []int64{3, 4}},
		{"until equal after", 2, 2, 10, []int64{}},
		{"limit", 1, 0, 2, []int64{2, 3}},
		{"after last", 5, 0, 10, []int64{}},
		{"until beyond latest", 0, 100, 0, []int64{1, 2, 3, 4, 5}},
		{"until inside", 0, 3, 0, []int64{1, 2, 3}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := gotIDs(tc.after, tc.until, tc.limit)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("eventsAfter(%d,%d,%d) ids = %v, want %v", tc.after, tc.until, tc.limit, got, tc.want)
			}
		})
	}
	integAfter, err := st.eventsAfter(db, storeTestRepoA, "integ", 5, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter integ: %v", err)
	}
	if ids := storeTestEventIDs(t, integAfter); !reflect.DeepEqual(ids, []int64{6, 7}) {
		t.Errorf("integ eventsAfter(5) ids = %v, want [6 7]", ids)
	}
	integAfter6, err := st.eventsAfter(db, storeTestRepoA, "integ", 6, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter integ after 6: %v", err)
	}
	if ids := storeTestEventIDs(t, integAfter6); !reflect.DeepEqual(ids, []int64{7}) {
		t.Errorf("integ eventsAfter(6) ids = %v, want [7]", ids)
	}

	oldestMain, latestMain, err := st.eventBounds(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("eventBounds main: %v", err)
	}
	if oldestMain != 0 || latestMain != 5 {
		t.Errorf("main bounds = %d/%d, want 0/5", oldestMain, latestMain)
	}
	oldestInteg, latestInteg, err := st.eventBounds(db, storeTestRepoA, "integ")
	if err != nil {
		t.Fatalf("eventBounds integ: %v", err)
	}
	if oldestInteg != 0 || latestInteg != 7 {
		t.Errorf("integ bounds = %d/%d, want 0/7", oldestInteg, latestInteg)
	}
	oldestEmpty, latestEmpty, err := st.eventBounds(db, storeTestRepoA, "empty")
	if err != nil {
		t.Fatalf("eventBounds empty: %v", err)
	}
	if oldestEmpty != 0 || latestEmpty != 0 {
		t.Errorf("empty target bounds = %d/%d, want 0/0", oldestEmpty, latestEmpty)
	}

	if err = st.deleteEventsThrough(db, storeTestRepoA, "main", 3); err != nil {
		t.Fatalf("deleting early main events: %v", err)
	}
	oldestMain, latestMain, err = st.eventBounds(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("eventBounds main after delete: %v", err)
	}
	if oldestMain != 3 || latestMain != 5 {
		t.Errorf("main bounds after cleanup = %d/%d, want 3/5", oldestMain, latestMain)
	}
	if got := gotIDs(oldestMain, 0, 0); !reflect.DeepEqual(got, []int64{4, 5}) {
		t.Errorf("eventsAfter(oldest_supported=%d) ids = %v, want [4 5]", oldestMain, got)
	}
	if got := gotIDs(oldestMain-1, 0, 0); !reflect.DeepEqual(got, []int64{4, 5}) {
		t.Errorf("eventsAfter(below oldest=%d) ids = %v, want retained [4 5]", oldestMain-1, got)
	}
	oldestInteg, latestInteg, err = st.eventBounds(db, storeTestRepoA, "integ")
	if err != nil {
		t.Fatalf("eventBounds integ after main cleanup: %v", err)
	}
	if oldestInteg != 0 || latestInteg != 7 {
		t.Errorf("integ bounds after main cleanup = %d/%d, want 0/7", oldestInteg, latestInteg)
	}

	if err = st.deleteEventsForTarget(db, storeTestRepoA, "main"); err != nil {
		t.Fatalf("deleting all main events: %v", err)
	}
	oldestMain, latestMain, err = st.eventBounds(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("eventBounds main with no events: %v", err)
	}
	if oldestMain != 5 || latestMain != 5 {
		t.Errorf("main bounds with no retained events = %d/%d, want 5/5", oldestMain, latestMain)
	}
	if got := gotIDs(5, 0, 10); len(got) != 0 {
		t.Errorf("eventsAfter(latest) with no events = %v, want empty", got)
	}
	if got := gotIDs(0, 0, 10); len(got) != 0 {
		t.Errorf("eventsAfter(0) with no events = %v, want empty", got)
	}

	oldestMissing, latestMissing, err := st.eventBounds(db, storeTestRepoA, "missing")
	if err != nil {
		t.Fatalf("eventBounds missing target: %v", err)
	}
	if oldestMissing != 0 || latestMissing != 0 {
		t.Errorf("missing target bounds = %d/%d, want 0/0", oldestMissing, latestMissing)
	}
}

// TestEventsStoreOversizedAndRollback checks oversized events are rejected and append failures roll back.
func TestEventsStoreOversizedAndRollback(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	fixedAt := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

	eventType := "segment_accepted"
	probe := map[string]json.RawMessage{
		"at":             rawJSONValue(fixedAt),
		"base":           json.RawMessage(`""`),
		"branch":         json.RawMessage(`""`),
		"head":           json.RawMessage(`""`),
		"id":             json.RawMessage("1"),
		"kind":           json.RawMessage(`""`),
		"requested_by":   json.RawMessage(`""`),
		"schema_version": json.RawMessage("1"),
		"segment_id":     json.RawMessage("0"),
		"tag":            json.RawMessage(`""`),
		"target":         json.RawMessage(`"main"`),
		"type":           rawJSONValue(eventType),
	}
	probeBytes, err := json.Marshal(probe)
	if err != nil {
		t.Fatalf("encoding probe event: %v", err)
	}
	fitting := storeMaxEventBytes - len(probeBytes)
	if fitting <= 0 {
		t.Fatalf("event overhead %d already exceeds the limit %d", len(probeBytes), storeMaxEventBytes)
	}
	exactPayload := map[string]any{"tag": strings.Repeat("a", fitting)}
	exactEvents, exactCursor, err := st.appendEvents(db, storeTestRepoA, "main", []EventDraft{{
		Type: eventType, At: fixedAt, Payload: exactPayload,
	}})
	if err != nil {
		t.Fatalf("appending an event of exactly %d bytes failed: %v", storeMaxEventBytes, err)
	}
	if exactCursor != 1 || len(exactEvents) != 1 {
		t.Fatalf("exact event append returned %d events cursor=%d, want 1 and 1", len(exactEvents), exactCursor)
	}
	encodedExact, err := json.Marshal(exactEvents[0])
	if err != nil {
		t.Fatalf("encoding exact event: %v", err)
	}
	if len(encodedExact) != storeMaxEventBytes {
		t.Fatalf("encoded exact event length = %d, want %d", len(encodedExact), storeMaxEventBytes)
	}

	overPayload := map[string]any{"tag": strings.Repeat("a", fitting+1)}
	if _, _, err = st.appendEvents(db, storeTestRepoA, "main", []EventDraft{{
		Type: eventType, At: fixedAt, Payload: overPayload,
	}}); err == nil {
		t.Fatal("appending an event over the 256 KiB limit succeeded, want an error")
	}
	var eventCount int64
	if err = db.Raw("SELECT COUNT(*) FROM train_events").Row().Scan(&eventCount); err != nil {
		t.Fatalf("counting events after oversize refusal: %v", err)
	}
	if eventCount != 1 {
		t.Errorf("events after oversize refusal = %d, want 1", eventCount)
	}
	target, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey after oversize refusal: %v", err)
	}
	if target.LastCursor != 1 {
		t.Errorf("last_cursor after oversize refusal = %d, want 1", target.LastCursor)
	}

	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	if _, _, err = st.appendEvents(db, storeTestRepoA, "integ", []EventDraft{
		{Type: "segment_accepted", At: fixedAt, Payload: map[string]any{"tag": "ok"}},
		{Type: eventType, At: fixedAt, Payload: map[string]any{"tag": strings.Repeat("b", storeMaxEventBytes)}},
	}); err == nil {
		t.Fatal("appending a batch with an oversized event succeeded, want an error")
	}
	var integEvents int64
	if err = db.Raw("SELECT COUNT(*) FROM train_events WHERE repo = ? AND target = ?", storeTestRepoA, "integ").
		Row().Scan(&integEvents); err != nil {
		t.Fatalf("counting integ events: %v", err)
	}
	if integEvents != 0 {
		t.Errorf("rolled-back batch left %d events, want 0", integEvents)
	}
	integTarget, _, err := st.targetByKey(db, storeTestRepoA, "integ")
	if err != nil {
		t.Fatalf("targetByKey integ: %v", err)
	}
	if integTarget.LastCursor != 0 {
		t.Errorf("integ last_cursor = %d after rolled-back batch, want 0", integTarget.LastCursor)
	}
	smallEvents, smallCursor := storeTestAppend(t, db, st, storeTestRepoA, "integ", EventDraft{
		Type: "small", At: fixedAt, Payload: map[string]any{"tag": "ok"},
	})
	if len(smallEvents) != 1 || smallCursor == 0 {
		t.Errorf("append after rolled-back batch returned %d events cursor=%d", len(smallEvents), smallCursor)
	}
}

// TestEventsStoreCursorMonotonicAfterDelete checks that deleting events keeps new ids and the target cursor monotonic.
func TestEventsStoreCursorMonotonicAfterDelete(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	events, cursor := storeTestAppend(t, db, st, storeTestRepoA, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime, Payload: map[string]any{"tag": "one"}},
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(time.Second), Payload: map[string]any{"tag": "two"}},
	)
	if len(events) != 2 || cursor != 2 {
		t.Fatalf("initial append = %d events cursor=%d, want 2/2", len(events), cursor)
	}
	if err := st.deleteEventsForTarget(db, storeTestRepoA, "main"); err != nil {
		t.Fatalf("deleting events: %v", err)
	}
	target, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey after delete: %v", err)
	}
	if target.LastCursor != 2 {
		t.Errorf("last_cursor after deleting events = %d, want 2", target.LastCursor)
	}
	oldest, latest, err := st.eventBounds(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("eventBounds after delete: %v", err)
	}
	if oldest != 2 || latest != 2 {
		t.Errorf("bounds after deleting all events = %d/%d, want 2/2", oldest, latest)
	}
	nextEvents, nextCursor := storeTestAppend(t, db, st, storeTestRepoA, "main", EventDraft{
		Type: "segment_accepted", At: storeTestBaseTime.Add(2 * time.Second), Payload: map[string]any{"tag": "three"},
	})
	if nextCursor <= 2 {
		t.Errorf("new event id = %d after deleting events, want > 2", nextCursor)
	}
	if ids := storeTestEventIDs(t, nextEvents); len(ids) != 1 || ids[0] != nextCursor {
		t.Errorf("new event ids = %v cursor=%d", ids, nextCursor)
	}
	if nextCursor != 3 {
		t.Errorf("new event id = %d, want 3 from AUTOINCREMENT sequence", nextCursor)
	}

	stale := target
	stale.LastCursor = 1
	stale.Paused = true
	if err = st.updateTarget(db, stale); err != nil {
		t.Fatalf("updateTarget stale cursor: %v", err)
	}
	updated, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey after stale update: %v", err)
	}
	if updated.LastCursor != nextCursor || !updated.Paused {
		t.Errorf("target after stale update = %+v, want last_cursor %d and paused", updated, nextCursor)
	}
	_, finalCursor := storeTestAppend(t, db, st, storeTestRepoA, "main", EventDraft{
		Type: "segment_accepted", At: storeTestBaseTime.Add(3 * time.Second), Payload: map[string]any{"tag": "four"},
	})
	if finalCursor != 4 {
		t.Errorf("final event id = %d, want 4", finalCursor)
	}
}

// TestEventsStoreProjectIsolation checks global event ids with per-project targets, cursors and cleanup.
func TestEventsStoreProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	eventsA, cursorA := storeTestAppend(t, db, st, storeTestRepoA, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime, Payload: map[string]any{"tag": "a1"}},
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(time.Second), Payload: map[string]any{"tag": "a2"}},
	)
	if cursorA != 2 {
		t.Fatalf("project A cursor = %d, want 2", cursorA)
	}
	if ids := storeTestEventIDs(t, eventsA); !reflect.DeepEqual(ids, []int64{1, 2}) {
		t.Errorf("project A event ids = %v, want [1 2]", ids)
	}
	eventsB, cursorB := storeTestAppend(t, db, st, storeTestRepoB, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(2 * time.Second), Payload: map[string]any{"tag": "b1"}},
	)
	if cursorB != 3 {
		t.Fatalf("project B cursor = %d, want 3", cursorB)
	}
	if ids := storeTestEventIDs(t, eventsB); !reflect.DeepEqual(ids, []int64{3}) {
		t.Errorf("project B event ids = %v, want [3]", ids)
	}

	for repo, wantCursor := range map[string]int64{storeTestRepoA: 2, storeTestRepoB: 3} {
		target, ok, err := st.targetByKey(db, repo, "main")
		if err != nil || !ok {
			t.Fatalf("targetByKey %s: ok=%v err=%v", repo, ok, err)
		}
		if target.LastCursor != wantCursor {
			t.Errorf("target %s last_cursor = %d, want %d", repo, target.LastCursor, wantCursor)
		}
	}

	afterA, err := st.eventsAfter(db, storeTestRepoA, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter A: %v", err)
	}
	if ids := storeTestEventIDs(t, afterA); !reflect.DeepEqual(ids, []int64{1, 2}) {
		t.Errorf("eventsAfter A = %v, want [1 2]", ids)
	}
	afterB, err := st.eventsAfter(db, storeTestRepoB, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter B: %v", err)
	}
	if ids := storeTestEventIDs(t, afterB); !reflect.DeepEqual(ids, []int64{3}) {
		t.Errorf("eventsAfter B = %v, want [3]", ids)
	}
	afterAMissing, err := st.eventsAfter(db, storeTestRepoA, "missing", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter A missing: %v", err)
	}
	if ids := storeTestEventIDs(t, afterAMissing); len(ids) != 0 {
		t.Errorf("eventsAfter A missing = %v, want empty", ids)
	}

	oldestA, latestA, err := st.eventBounds(db, storeTestRepoA, "main")
	if err != nil || oldestA != 0 || latestA != 2 {
		t.Fatalf("bounds A = %d/%d err=%v, want 0/2", oldestA, latestA, err)
	}
	oldestB, latestB, err := st.eventBounds(db, storeTestRepoB, "main")
	if err != nil || oldestB != 0 || latestB != 3 {
		t.Fatalf("bounds B = %d/%d err=%v, want 0/3", oldestB, latestB, err)
	}

	if err = st.deleteEventsThrough(db, storeTestRepoA, "main", 2); err != nil {
		t.Fatalf("deleteEventsThrough A: %v", err)
	}
	var remaining int64
	if err = db.Raw("SELECT COUNT(*) FROM train_events").Row().Scan(&remaining); err != nil {
		t.Fatalf("counting remaining events: %v", err)
	}
	if remaining != 1 {
		t.Errorf("remaining events after deleting project A = %d, want 1", remaining)
	}
	oldestA, latestA, err = st.eventBounds(db, storeTestRepoA, "main")
	if err != nil || oldestA != 2 || latestA != 2 {
		t.Fatalf("bounds A after cleanup = %d/%d err=%v, want 2/2", oldestA, latestA, err)
	}
	oldestB, latestB, err = st.eventBounds(db, storeTestRepoB, "main")
	if err != nil || oldestB != 0 || latestB != 3 {
		t.Fatalf("bounds B after A cleanup = %d/%d err=%v, want 0/3", oldestB, latestB, err)
	}
	afterB, err = st.eventsAfter(db, storeTestRepoB, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter B after A cleanup: %v", err)
	}
	if ids := storeTestEventIDs(t, afterB); !reflect.DeepEqual(ids, []int64{3}) {
		t.Errorf("eventsAfter B after A cleanup = %v, want [3]", ids)
	}

	if err = st.deleteEventsThrough(db, storeTestRepoA, "main", 4); err != nil {
		t.Fatalf("deleteEventsThrough A below new events: %v", err)
	}
	oldestA, latestA, err = st.eventBounds(db, storeTestRepoA, "main")
	if err != nil || oldestA != 2 || latestA != 2 {
		t.Errorf("bounds A after no-match delete = %d/%d err=%v, want 2/2", oldestA, latestA, err)
	}

	_, cursorB = storeTestAppend(t, db, st, storeTestRepoB, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(3 * time.Second), Payload: map[string]any{"tag": "b2"}},
	)
	if cursorB != 4 {
		t.Errorf("project B cursor after new append = %d, want 4", cursorB)
	}
	_, cursorA = storeTestAppend(t, db, st, storeTestRepoA, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(4 * time.Second), Payload: map[string]any{"tag": "a3"}},
	)
	if cursorA != 5 {
		t.Errorf("project A cursor after new append = %d, want 5", cursorA)
	}
	oldestA, latestA, err = st.eventBounds(db, storeTestRepoA, "main")
	if err != nil || oldestA != 2 || latestA != 5 {
		t.Errorf("bounds A after new append = %d/%d err=%v, want 2/5", oldestA, latestA, err)
	}
	afterA, err = st.eventsAfter(db, storeTestRepoA, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter A after new append: %v", err)
	}
	if ids := storeTestEventIDs(t, afterA); !reflect.DeepEqual(ids, []int64{5}) {
		t.Errorf("eventsAfter A after new append = %v, want [5]", ids)
	}

	if _, _, err = st.appendEvents(db, storeTestRepoA, "missing", []EventDraft{{Type: "target_paused", At: storeTestBaseTime}}); err == nil {
		t.Error("appending to a missing target succeeded, want an error")
	}
	emptyMissing, emptyCursor, err := st.appendEvents(db, storeTestRepoA, "missing", nil)
	if err != nil || emptyMissing == nil || len(emptyMissing) != 0 || emptyCursor != 0 {
		t.Errorf("appendEvents(empty, missing) = %#v cursor=%d err=%v, want non-nil empty and 0", emptyMissing, emptyCursor, err)
	}
	emptyExisting, existingCursor, err := st.appendEvents(db, storeTestRepoB, "main", nil)
	if err != nil || emptyExisting == nil || len(emptyExisting) != 0 || existingCursor != 4 {
		t.Errorf("appendEvents(empty, existing) = %#v cursor=%d err=%v, want non-nil empty and 4", emptyExisting, existingCursor, err)
	}

	if err = db.Transaction(func(tx *gorm.DB) error {
		return recordCleanedEvents(tx, "", "main", 1)
	}); err == nil {
		t.Error("recordCleanedEvents with empty repo succeeded, want an error")
	}
}

// TestEventsStoreWindowSessionColumn checks window events fill window_session_id from the window row and leave segment columns empty.
func TestEventsStoreWindowSessionColumn(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")

	segment := storeTestSegmentRow(storeTestRepoA, "main", "train/main/101")
	segmentSession := int64(55)
	segment.SessionID = &segmentSession
	if err := st.insertSegment(db, &segment); err != nil {
		t.Fatalf("insert segment: %v", err)
	}

	at := storeTestBaseTime.Add(time.Minute)
	expires := at.Add(5 * time.Minute)
	window := submitWindowRow{
		Repo:        storeTestRepoA,
		Target:      "main",
		SessionID:   64,
		Tag:         "batch",
		RequestedBy: "engineer-1",
		Segments:    2,
		State:       string(submitWindowHeld),
		ClaimedAt:   at,
		GrantedAt:   &at,
		ExpiresAt:   &expires,
	}
	if err := db.Create(&window).Error; err != nil {
		t.Fatalf("creating submit window row: %v", err)
	}

	events, _, err := st.appendEvents(db, storeTestRepoA, "main", []EventDraft{
		{Type: eventTypeSubmitWindowClaimed, At: at, Payload: SubmitWindowClaimedPayload{
			Target: "main", SchemaVersion: 1, WindowID: window.ID, Tag: "batch", RequestedBy: "engineer-1", Position: 1,
		}},
		{Type: eventTypeSubmitWindowGranted, At: at.Add(time.Second), Payload: SubmitWindowGrantedPayload{
			Target: "main", SchemaVersion: 1, WindowID: window.ID, Tag: "batch", RequestedBy: "engineer-1",
			NextBase: "base-window", ExpiresAt: expires, Queued: true,
		}},
		{Type: eventTypeSubmitWindowEnded, At: at.Add(2 * time.Second), Payload: SubmitWindowEndedPayload{
			Target: "main", SchemaVersion: 1, WindowID: window.ID, Tag: "batch", RequestedBy: "engineer-1",
			EndReason: "submitted", Segments: 2, Submitted: 2, SubmittedSegmentID: &segment.ID,
		}},
		{Type: eventTypeTargetPaused, At: at.Add(3 * time.Second), Payload: map[string]any{"reason": "maintenance", "requested_by": "ops"}},
		{Type: eventTypeSubmitWindowClaimed, At: at.Add(4 * time.Second), Payload: SubmitWindowClaimedPayload{
			Target: "main", SchemaVersion: 1, WindowID: window.ID + 100, Tag: "batch", RequestedBy: "engineer-1", Position: 2,
		}},
	})
	if err != nil {
		t.Fatalf("appendEvents: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("appendEvents returned %d events, want 5", len(events))
	}

	var rows []eventRow
	if err := db.Table("train_events").Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("reading stored events: %v", err)
	}
	if len(rows) != 5 {
		t.Fatalf("stored events = %d, want 5", len(rows))
	}
	for i := 0; i < 3; i++ {
		row := rows[i]
		if row.WindowSessionID == nil || *row.WindowSessionID != window.SessionID {
			t.Errorf("window event %d window_session_id = %v, want %d", i, row.WindowSessionID, window.SessionID)
		}
		if row.SegmentBranch != "" || row.SegmentHead != "" || row.SegmentSessionID != nil {
			t.Errorf("window event %d segment columns = %q/%q/%v, want empty", i, row.SegmentBranch, row.SegmentHead, row.SegmentSessionID)
		}
	}
	if rows[3].WindowSessionID != nil {
		t.Errorf("non-window event window_session_id = %d, want NULL", *rows[3].WindowSessionID)
	}
	if rows[4].WindowSessionID != nil {
		t.Errorf("event with missing window window_session_id = %d, want NULL", *rows[4].WindowSessionID)
	}
}

// TestStoreConcurrentAppends checks concurrent event appends preserve every event and cursor order.
func TestStoreConcurrentAppends(t *testing.T) {
	db := newWALStoreTestDB(t)
	st := newStore(db)
	storeTestRequireMultiConnectionPool(t, db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")

	type writer struct {
		target string
		label  string
	}
	writers := []writer{
		{target: "main", label: "main-a"},
		{target: "main", label: "main-b"},
		{target: "integ", label: "integ-a"},
		{target: "integ", label: "integ-b"},
	}
	const perWriter = 5
	errs := make(chan error, len(writers)*perWriter)
	var wg sync.WaitGroup
	for _, w := range writers {
		wg.Add(1)
		go func(w writer) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				_, _, err := st.appendEvents(db, storeTestRepoA, w.target, []EventDraft{{
					Type:    "segment_accepted",
					At:      storeTestBaseTime.Add(time.Duration(i) * time.Second),
					Payload: map[string]any{"tag": fmt.Sprintf("%s-%d", w.label, i)},
				}})
				if err != nil {
					errs <- fmt.Errorf("append %s/%d: %w", w.label, i, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent appendEvents: %v", err)
	}

	wantCounts := map[string]int{"main": 2 * perWriter, "integ": 2 * perWriter}
	seenIDs := make(map[int64]string)
	for _, target := range []string{"main", "integ"} {
		events, err := st.eventsAfter(db, storeTestRepoA, target, 0, 0, 0)
		if err != nil {
			t.Fatalf("eventsAfter %s: %v", target, err)
		}
		if len(events) != wantCounts[target] {
			t.Errorf("events for %s = %d, want %d", target, len(events), wantCounts[target])
		}
		ids := storeTestEventIDs(t, events)
		for i, id := range ids {
			if i > 0 && id <= ids[i-1] {
				t.Errorf("events for %s are not ordered by ascending id: %v", target, ids)
			}
			if other, duplicate := seenIDs[id]; duplicate {
				t.Errorf("event id %d appears for both %s and %s", id, other, target)
			}
			seenIDs[id] = target
		}
		row, ok, err := st.targetByKey(db, storeTestRepoA, target)
		if err != nil || !ok {
			t.Fatalf("targetByKey %s: ok=%v err=%v", target, ok, err)
		}
		if len(ids) == 0 || row.LastCursor != ids[len(ids)-1] {
			t.Errorf("target %s last_cursor = %d, want last event id %d", target, row.LastCursor, ids[len(ids)-1])
		}
	}
}
