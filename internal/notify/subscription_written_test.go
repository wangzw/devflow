package notify

import (
	"strconv"
	"strings"
	"testing"
	"time"

	mcpevents "github.com/vislake/speed/pkg/mcp/events"

	"github.com/wangzw/devflow/internal/external"
)

func TestSubscriptionWrittenRecordAndUnion(t *testing.T) {
	t.Parallel()
	m := &module{}
	st := m.sessionSubscriptionState(7)
	chA := make(chan struct{})
	chB := make(chan struct{})
	subA := &openSubscription{
		id:        7,
		key:       "key-7",
		displaced: chA,
		release:   func() {},
		closeDone: make(chan struct{}),
	}
	subB := &openSubscription{
		id:        7,
		key:       "key-7",
		displaced: chB,
		release:   func() {},
		closeDone: make(chan struct{}),
	}
	m.addSubscription(st, subA)
	m.addSubscription(st, subB)

	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	createdA := base.Add(-time.Minute)
	createdALater := base.Add(-30 * time.Second)
	createdAStale := base.Add(-45 * time.Second)
	m.recordWritten(st, subA, 1, base, createdA)
	m.recordWritten(st, subA, 1, base.Add(2*time.Minute), createdALater)
	m.recordWritten(st, subA, 1, base.Add(time.Minute), createdAStale)
	createdTwo := base.Add(-2 * time.Minute)
	m.recordWritten(st, subA, 2, base.Add(2*time.Minute), createdTwo)
	createdB := base.Add(-15 * time.Second)
	m.recordWritten(st, subB, 1, base.Add(3*time.Minute), createdB)
	createdThree := base.Add(-3 * time.Minute)
	m.recordWritten(st, subB, 3, base.Add(time.Minute), createdThree)

	recordsA := m.writtenRecords(st, subA)
	if len(recordsA) != 2 {
		t.Fatalf("subscription A written records = %d, want 2", len(recordsA))
	}
	if got, want := recordsA[1], (writtenEntry{WrittenAt: base.Add(2 * time.Minute), CreatedAt: createdALater}); !got.WrittenAt.Equal(want.WrittenAt) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("subscription A number 1 = %+v, want %+v", got, want)
	}
	recordsB := m.writtenRecords(st, subB)
	if len(recordsB) != 2 {
		t.Fatalf("subscription B written records = %d, want 2", len(recordsB))
	}
	if got, want := recordsB[1], (writtenEntry{WrittenAt: base.Add(3 * time.Minute), CreatedAt: createdB}); !got.WrittenAt.Equal(want.WrittenAt) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("subscription B number 1 = %+v, want %+v", got, want)
	}

	union := m.sessionWritten(7, base.Add(3*time.Minute))
	if len(union) != 3 {
		t.Fatalf("session written union = %+v, want 3 entries", union)
	}
	if got, want := union[1], (writtenEntry{WrittenAt: base.Add(3 * time.Minute), CreatedAt: createdB}); !got.WrittenAt.Equal(want.WrittenAt) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("union number 1 = %+v, want later subscription B entry %+v", got, want)
	}
	if got, want := union[2], (writtenEntry{WrittenAt: base.Add(2 * time.Minute), CreatedAt: createdTwo}); !got.WrittenAt.Equal(want.WrittenAt) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("union number 2 = %+v, want %+v", got, want)
	}
	if got, want := union[3], (writtenEntry{WrittenAt: base.Add(time.Minute), CreatedAt: createdThree}); !got.WrittenAt.Equal(want.WrittenAt) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("union number 3 = %+v, want %+v", got, want)
	}

	close(chB)
	if got := m.countOpenSubscriptions(7); got != 1 {
		t.Errorf("open subscription count with displaced B = %d, want 1", got)
	}
	recordsB = m.writtenRecords(st, subB)
	if len(recordsB) != 2 {
		t.Errorf("displaced subscription B still keeps its records, got %+v", recordsB)
	}
	union = m.sessionWritten(7, base.Add(3*time.Minute))
	if len(union) != 2 {
		t.Fatalf("union after B displaced = %+v, want 2 entries", union)
	}
	if got, want := union[1], (writtenEntry{WrittenAt: base.Add(2 * time.Minute), CreatedAt: createdALater}); !got.WrittenAt.Equal(want.WrittenAt) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("union number 1 after B displaced = %+v, want A entry %+v", got, want)
	}
	if _, ok := union[3]; ok {
		t.Errorf("union after B displaced contains number 3 from displaced subscription")
	}

	if !m.removeSubscription(st, subA) {
		t.Fatal("removeSubscription(A) = false, want true")
	}
	if records := m.writtenRecords(st, subA); len(records) != 0 {
		t.Errorf("closed subscription A written records = %+v, want empty", records)
	}
	if union := m.sessionWritten(7, base.Add(3*time.Minute)); len(union) != 0 {
		t.Errorf("union after closing A = %+v, want empty", union)
	}
	if got := subscriptionStateCount(st); got != 1 {
		t.Errorf("table length after closing A = %d, want 1", got)
	}
	if !m.removeSubscription(st, subB) {
		t.Fatal("removeSubscription(B) = false, want true")
	}
	if got := subscriptionStateCount(st); got != 0 {
		t.Errorf("table length after closing B = %d, want 0", got)
	}
}

func subscriptionStateCount(st *sessionSubscriptionState) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.subs)
}

func TestSubscriptionWrittenRetention(t *testing.T) {
	t.Parallel()
	m := &module{}
	st := m.sessionSubscriptionState(7)
	sub := &openSubscription{
		id:        7,
		key:       "key-7",
		displaced: make(chan struct{}),
		release:   func() {},
		closeDone: make(chan struct{}),
	}
	m.addSubscription(st, sub)

	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	m.recordWritten(st, sub, 1, base, base.Add(-time.Minute))
	m.recordWritten(st, sub, 2, base.Add(time.Minute), base.Add(-2*time.Minute))
	m.recordWritten(st, sub, 3, base.Add(-10*time.Minute), base.Add(-11*time.Minute))

	unionAtBoundary := m.sessionWritten(7, base.Add(subscriptionWrittenRetention))
	if len(unionAtBoundary) != 2 {
		t.Fatalf("union at exactly 5m = %+v, want 2 entries", unionAtBoundary)
	}
	if _, ok := unionAtBoundary[1]; !ok {
		t.Errorf("union at exactly 5m excludes number 1, want included")
	}
	if _, ok := unionAtBoundary[2]; !ok {
		t.Errorf("union at exactly 5m excludes number 2, want included")
	}
	if _, ok := unionAtBoundary[3]; ok {
		t.Errorf("union at exactly 5m includes expired number 3")
	}

	unionAfterBoundary := m.sessionWritten(7, base.Add(subscriptionWrittenRetention+time.Nanosecond))
	if len(unionAfterBoundary) != 1 {
		t.Fatalf("union past 5m = %+v, want 1 entry", unionAfterBoundary)
	}
	if _, ok := unionAfterBoundary[2]; !ok {
		t.Errorf("union past 5m excludes number 2, want included")
	}
	if _, ok := unionAfterBoundary[1]; ok {
		t.Errorf("union past 5m includes number 1 past retention")
	}

	records := m.writtenRecords(st, sub)
	if len(records) != 3 {
		t.Errorf("written records before prune = %d, want 3; union reads must not delete entries", len(records))
	}

	st.mu.Lock()
	removed := pruneExpiredWritten(sub, base.Add(subscriptionWrittenRetention))
	remaining := writtenRecordsLocked(sub)
	st.mu.Unlock()
	if removed != 2 {
		t.Errorf("pruneExpiredWritten removed %d, want 2", removed)
	}
	if len(remaining) != 1 {
		t.Fatalf("written records after prune = %+v, want only number 2", remaining)
	}
	if got, want := remaining[2], (writtenEntry{WrittenAt: base.Add(time.Minute), CreatedAt: base.Add(-2 * time.Minute)}); !got.WrittenAt.Equal(want.WrittenAt) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("remaining number 2 = %+v, want %+v", got, want)
	}
	if union := m.sessionWritten(7, base.Add(subscriptionWrittenRetention)); len(union) != 1 {
		t.Errorf("union after prune = %+v, want only number 2", union)
	}
}

func TestSubscriptionWrittenEventIDParsing(t *testing.T) {
	t.Parallel()
	const validID = "61-1797400930123456789"
	number, createdAt, err := parseWrittenEvent(mcpevents.Event{ID: validID, Cursor: "61"})
	if err != nil {
		t.Fatalf("parseWrittenEvent(valid): %v", err)
	}
	if number != 61 {
		t.Errorf("parsed number = %d, want 61", number)
	}
	want := time.Unix(0, 1797400930123456789).UTC()
	if !createdAt.Equal(want) {
		t.Errorf("parsed createdAt = %v, want %v", createdAt, want)
	}
	if createdAt.Location() != time.UTC {
		t.Errorf("parsed createdAt location = %v, want UTC", createdAt.Location())
	}
	if number, createdAt, err = parseWrittenEventIdentity("1-0", "1"); err != nil || number != 1 || !createdAt.Equal(time.Unix(0, 0).UTC()) {
		t.Errorf("parseWrittenEventIdentity(1-0, 1) = (%d, %v, %v), want (1, epoch, nil)", number, createdAt, err)
	}

	for _, tc := range []struct {
		name   string
		id     string
		cursor string
	}{
		{name: "empty id", id: "", cursor: "61"},
		{name: "no timestamp", id: "61", cursor: "61"},
		{name: "non-decimal id number", id: "61x-123", cursor: "61"},
		{name: "zero id number", id: "0-123", cursor: "0"},
		{name: "negative id number", id: "-61-123", cursor: "61"},
		{name: "empty id timestamp", id: "61-", cursor: "61"},
		{name: "non-decimal id timestamp", id: "61-notanumber", cursor: "61"},
		{name: "overflow id timestamp", id: "61-999999999999999999999999", cursor: "61"},
		{name: "empty cursor", id: "61-123", cursor: ""},
		{name: "non-decimal cursor", id: "61-123", cursor: "6a"},
		{name: "zero cursor", id: "61-123", cursor: "0"},
		{name: "mismatched cursor", id: "61-123", cursor: "62"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotNumber, gotCreatedAt, parseErr := parseWrittenEventIdentity(tc.id, tc.cursor)
			if parseErr == nil {
				t.Fatalf("parseWrittenEventIdentity(%q, %q) = (%d, %v, nil), want error", tc.id, tc.cursor, gotNumber, gotCreatedAt)
			}
			if gotNumber != 0 || !gotCreatedAt.IsZero() {
				t.Errorf("failed parse returned (%d, %v), want zero values", gotNumber, gotCreatedAt)
			}
		})
	}

	h := newSubscriptionHarness(t, nil)
	h.external.putProject(external.Project{ID: 42, Name: "acme/current"})
	base := h.clock.Now().UTC()
	created := base.Add(-10 * time.Second)
	validNumber := h.seedNotification(t, 42, created, 7)
	sub, tracked := h.open(t, 7, "key-7")
	defer sub.Close()

	invalidID := mcpevents.Event{ID: "not-an-id", Cursor: "1"}
	mismatchCursor := strconv.FormatInt(validNumber+1, 10)
	invalidCursor := mcpevents.Event{ID: eventID(validNumber, created), Cursor: mismatchCursor}
	valid := subscriptionEvent(validNumber, created)
	sub.Written(t.Context(), []mcpevents.Event{invalidID, invalidCursor, valid})

	records := h.mod.writtenRecords(h.state(t, 7), tracked)
	if len(records) != 1 {
		t.Fatalf("written records after mixed page = %+v, want only valid event", records)
	}
	if entry, ok := records[validNumber]; !ok || !entry.WrittenAt.Equal(base) || !entry.CreatedAt.Equal(created.UTC()) {
		t.Errorf("valid event record = %+v, want WrittenAt %v CreatedAt %v", entry, base, created.UTC())
	}
	if got := recipientDeliveredAt(t, h.db, 7, validNumber); got == nil || !got.Equal(base) {
		t.Errorf("delivered_at = %v, want %v", got, base)
	}
	calls := h.recorder.snapshot()
	if len(calls) != 1 {
		t.Fatalf("recorded metric calls = %d, want 1", len(calls))
	}
	if calls[0].labels["channel"] != deliveryChannelSubscription || calls[0].labels["project"] != "acme/current" {
		t.Errorf("metric labels = %v, want subscription/channel and acme/current/project", calls[0].labels)
	}
	if want := base.Sub(created).Seconds(); calls[0].seconds != want {
		t.Errorf("metric seconds = %v, want %v", calls[0].seconds, want)
	}
	logs := h.logs.String()
	for _, want := range []string{
		"level=WARN",
		"skip invalid subscription written event",
		"event_id=not-an-id",
		"cursor=1",
		"event_id=" + eventID(validNumber, created),
		"cursor=" + mismatchCursor,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs = %q, want %q", logs, want)
		}
	}
}
