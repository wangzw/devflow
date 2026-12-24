package notify

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/vislake/speed/pkg/changelog"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func notificationsSequence(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var seq int64
	if err := db.Raw(`SELECT seq FROM sqlite_sequence WHERE name = 'notifications'`).Scan(&seq).Error; err != nil {
		t.Fatalf("read notifications sqlite_sequence: %v", err)
	}
	return seq
}

func TestPublishAppendsStream(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	number, err := f.publish(t, Notice{
		Project:    2,
		Event:      recipients.EventDependencyMet,
		Text:       "body",
		Recipients: []session.SessionID{7, 3, 7, 0},
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if number != 1 {
		t.Fatalf("Publish returned %d, want 1", number)
	}
	requireStreamLatest(t, f.assembly.Log, f.db, number)
	entries := streamEntries(t, f.assembly.Log, f.db)
	if len(entries) != 1 {
		t.Fatalf("stream entries = %+v, want 1", entries)
	}
	entry := entries[0]
	if entry.Stream != streamNotifications || entry.Position != number || entry.Kind != recipients.EventDependencyMet ||
		entry.Key != "" || entry.Tenant != "" {
		t.Errorf("stream entry = %+v, want stream %q position %d kind %q with empty key and tenant",
			entry, streamNotifications, number, recipients.EventDependencyMet)
	}
	if got, want := string(entry.Data), `{"recipients":[3,7]}`; got != want {
		t.Errorf("stream entry data = %s, want %s", got, want)
	}
	row := f.noticeRow(t, number)
	if row.Number != number || row.Event != recipients.EventDependencyMet || row.Text != "body" || row.Data != `{"project":"example/app"}` {
		t.Errorf("notification row = %+v", row)
	}
	if got := notificationsSequence(t, f.db); got != number {
		t.Errorf("notifications sqlite_sequence = %d, want %d", got, number)
	}

	before := dbtest.Dump(t, f.db)
	empty, err := f.publish(t, Notice{Project: 2, Event: recipients.EventDependencyMet, Text: "empty"})
	if err != nil || empty != 0 {
		t.Fatalf("Publish with empty recipients = (%d, %v), want (0, nil)", empty, err)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("Publish with empty recipients changed the database")
	}
	requireStreamLatest(t, f.assembly.Log, f.db, number)

	bad, err := f.publishAnyway(t, Notice{Event: "unknown", Text: "bad", Recipients: []session.SessionID{7}})
	if err == nil || bad != 0 {
		t.Fatalf("Publish with unknown event = (%d, %v), want (0, error)", bad, err)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("Publish with unknown event changed the database")
	}
	requireStreamLatest(t, f.assembly.Log, f.db, number)

	sentinel := errors.New("item lookup failed")
	f.ledger.setGetErr(sentinel)
	bad, err = f.publishAnyway(t, Notice{Project: 2, Item: 12, Event: recipients.EventUnitLanded, Text: "lookup", Recipients: []session.SessionID{7}})
	if !errors.Is(err, sentinel) || bad != 0 {
		t.Fatalf("Publish with lookup error = (%d, %v), want (0, %v)", bad, err, sentinel)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("Publish with lookup error changed the database")
	}
	requireStreamLatest(t, f.assembly.Log, f.db, number)
	if got := len(streamEntries(t, f.assembly.Log, f.db)); got != 1 {
		t.Errorf("stream entries after rejected publishes = %d, want 1", got)
	}
}

func TestPublishExplicitNumber(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return f.assembly.Starter.StartAfter(tx, streamNotifications, 5)
	}); err != nil {
		t.Fatalf("StartAfter: %v", err)
	}
	number, err := f.publish(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "after continuation",
		Recipients: []session.SessionID{9},
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if number != 6 {
		t.Fatalf("Publish returned %d, want 6", number)
	}
	row := f.noticeRow(t, number)
	if row.Number != 6 || row.Text != "after continuation" {
		t.Errorf("notification row = %+v, want explicit number 6", row)
	}
	if got := f.recipientIDs(t, 6); !slices.Equal(got, []session.SessionID{9}) {
		t.Errorf("recipients = %v, want [9]", got)
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 6)
	page, err := f.assembly.Log.Read(f.db, streamNotifications, 5, 10)
	if err != nil {
		t.Fatalf("Read after continuation: %v", err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Position != 6 {
		t.Errorf("stream entries after continuation = %+v, want one at 6", page.Entries)
	}
	if got := notificationsSequence(t, f.db); got != 6 {
		t.Errorf("notifications sqlite_sequence = %d, want 6", got)
	}
}

func TestPublishRollbackRemoves(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	rollback := errors.New("caller rolled back")
	var number int64
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var publishErr error
		number, publishErr = f.svc.Publish(tx, Notice{
			Event:      recipients.EventDependencyMet,
			Text:       "rolled back",
			Recipients: []session.SessionID{7, 8},
		})
		if publishErr != nil {
			return publishErr
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("transaction error = %v, want %v", err, rollback)
	}
	if number != 1 {
		t.Fatalf("Publish inside transaction returned %d, want 1", number)
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 0)
	if entries := streamEntries(t, f.assembly.Log, f.db); len(entries) != 0 {
		t.Fatalf("stream entries after rollback = %+v, want none", entries)
	}
	if got := notificationNumbers(t, f.db); len(got) != 0 {
		t.Fatalf("notification numbers after rollback = %v, want none", got)
	}
	next, err := f.publish(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "retry",
		Recipients: []session.SessionID{7},
	})
	if err != nil {
		t.Fatalf("Publish after rollback: %v", err)
	}
	if next != 1 {
		t.Fatalf("Publish after rollback returned %d, want 1", next)
	}
	if got := notificationNumbers(t, f.db); !slices.Equal(got, []int64{1}) {
		t.Fatalf("notification numbers after retry = %v, want [1]", got)
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 1)
	if entries := streamEntries(t, f.assembly.Log, f.db); len(entries) != 1 || entries[0].Position != 1 {
		t.Fatalf("stream entries after retry = %+v, want one at 1", entries)
	}
}

func TestPublishDelayedThen(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	notice := Notice{
		Event:      recipients.EventUnitLanded,
		Text:       "delayed",
		Recipients: []session.SessionID{7, 7, 3},
	}
	var delayed, normal int64
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		delayed, err = f.svc.publishWithMetadata(tx, notice, storedMetadata{Delayed: true})
		if err != nil {
			return err
		}
		normal, err = f.svc.Publish(tx, notice)
		return err
	}); err != nil {
		t.Fatalf("publish delayed then normal: %v", err)
	}
	if delayed != 1 || normal != 2 {
		t.Fatalf("numbers = %d, %d, want 1, 2", delayed, normal)
	}
	entries := streamEntries(t, f.assembly.Log, f.db)
	if len(entries) != 2 {
		t.Fatalf("stream entries = %+v, want 2", entries)
	}
	for i, entry := range entries {
		if entry.Position != int64(i+1) || entry.Kind != recipients.EventUnitLanded || string(entry.Data) != `{"recipients":[3,7]}` {
			t.Errorf("stream entry %d = %+v", i, entry)
		}
	}
	if !storedNotificationData(t, f.noticeRow(t, delayed).Data).Delayed {
		t.Errorf("delayed notification data = %s, want delayed true", f.noticeRow(t, delayed).Data)
	}
	if storedNotificationData(t, f.noticeRow(t, normal).Data).Delayed {
		t.Errorf("normal notification data = %s, want no delayed flag", f.noticeRow(t, normal).Data)
	}
	if got := notificationsSequence(t, f.db); got != 2 {
		t.Errorf("notifications sqlite_sequence = %d, want 2", got)
	}
}

func TestPublishDBOrder(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	events := []string{
		recipients.EventDependencyMet,
		recipients.EventUnitLanded,
		recipients.EventAnomaly,
		recipients.EventTargetPaused,
	}
	for i, event := range events {
		notice := Notice{
			Event:      event,
			Text:       event,
			Recipients: []session.SessionID{session.SessionID(i + 1)},
		}
		if event == recipients.EventAnomaly {
			notice.Data = []byte(`{"anomalies":[1]}`)
		}
		number, err := f.publish(t, notice)
		if err != nil {
			t.Fatalf("Publish(%s): %v", event, err)
		}
		if number != int64(i+1) {
			t.Fatalf("Publish(%s) returned %d, want %d", event, number, i+1)
		}
	}
	entries := streamEntries(t, f.assembly.Log, f.db)
	if len(entries) != len(events) {
		t.Fatalf("stream entries = %d, want %d", len(entries), len(events))
	}
	if got := notificationNumbers(t, f.db); !slices.Equal(got, []int64{1, 2, 3, 4}) {
		t.Fatalf("notification numbers = %v, want [1 2 3 4]", got)
	}
	for i, entry := range entries {
		row := f.noticeRow(t, int64(i+1))
		if entry.Position != row.Number || entry.Kind != row.Event {
			t.Errorf("stream entry %d = position %d kind %q, want row number %d event %q",
				i, entry.Position, entry.Kind, row.Number, row.Event)
		}
		recipientsData, err := changelogRecordRecipients(entry.Data)
		if err != nil {
			t.Fatalf("decode stream entry %d data: %v", i, err)
		}
		if !slices.Equal(recipientsData, []int64{int64(i + 1)}) {
			t.Errorf("stream entry %d recipients = %v, want [%d]", i, recipientsData, i+1)
		}
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 4)
	if got := notificationsSequence(t, f.db); got != 4 {
		t.Errorf("notifications sqlite_sequence = %d, want 4", got)
	}
}

func changelogRecordRecipients(raw []byte) ([]int64, error) {
	var payload struct {
		Recipients []int64 `json:"recipients"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.Recipients, nil
}

func TestPublishNoTransaction(t *testing.T) {
	t.Parallel()
	notice := Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "outside write transaction",
		Recipients: []session.SessionID{7},
	}
	assertRejected := func(t *testing.T, f *publishFixture, before string, number int64, err error) {
		t.Helper()
		if !errors.Is(err, changelog.ErrNoTransaction) {
			t.Fatalf("Publish error = %v, want %v", err, changelog.ErrNoTransaction)
		}
		if number != 0 {
			t.Fatalf("Publish returned %d, want 0", number)
		}
		requireStreamLatest(t, f.assembly.Log, f.db, 0)
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("Publish changed the database\nbefore:\n%s\nafter:\n%s", before, after)
		}
	}

	t.Run("ordinary handle", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		before := dbtest.Dump(t, f.db)
		number, err := f.svc.Publish(f.db, notice)
		assertRejected(t, f, before, number, err)
	})

	t.Run("read-only transaction", func(t *testing.T) {
		t.Parallel()
		f := newPublishFixture(t)
		before := dbtest.Dump(t, f.db)
		var number int64
		var publishErr error
		err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			number, publishErr = f.svc.Publish(tx, notice)
			return nil
		})
		if err != nil {
			t.Fatalf("read-only transaction: %v", err)
		}
		assertRejected(t, f, before, number, publishErr)
	})
}
