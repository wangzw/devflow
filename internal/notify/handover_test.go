package notify

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	handoverFrom  session.SessionID = 7
	handoverTo    session.SessionID = 8
	handoverOther session.SessionID = 9
)

type handoverFixture struct {
	*eventsToolFixture
	ledger *fakeLedger
}

func newHandoverFixture(t *testing.T) *handoverFixture {
	t.Helper()
	f := newEventsToolFixture(t)
	f.mod.external.(*fakeExternal).putProject(external.Project{ID: 2, Name: "example/app"})
	led := f.mod.ledger.(*fakeLedger)
	led.putItem(ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit, Title: "Hand over the work",
		Issue: 41, Status: ledger.EventDispatched,
	})
	f.session.setNames(map[session.SessionID]string{
		handoverFrom:  "architect-a",
		handoverTo:    "architect-b",
		handoverOther: "engineer-1",
	})
	return &handoverFixture{eventsToolFixture: f, ledger: led}
}

func (f *handoverFixture) publish(t *testing.T, n Notice, meta storedMetadata) int64 {
	t.Helper()
	var number int64
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		number, err = f.mod.publishWithMetadata(tx, n, meta)
		return err
	}); err != nil {
		t.Fatalf("publish notification: %v", err)
	}
	return number
}

func (f *handoverFixture) setRead(t *testing.T, id session.SessionID, acked, offered int64) {
	t.Helper()
	if err := f.db.Exec(
		`INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)`,
		int64(id), acked, offered, f.clock.Now(),
	).Error; err != nil {
		t.Fatalf("insert read position of session %d: %v", id, err)
	}
}

func (f *handoverFixture) handOverTx(tx *gorm.DB, to session.SessionID) (session.HandoverResult, error) {
	return f.mod.HandOver(tx,
		session.Session{ID: handoverFrom, Name: "architect-a"},
		session.Session{ID: to},
		session.Session{ID: handoverOther, Name: "engineer-1"},
		f.clock.Now())
}

func (f *handoverFixture) handOver(t *testing.T, to session.SessionID) session.HandoverResult {
	t.Helper()
	var result session.HandoverResult
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		result, err = f.handOverTx(tx, to)
		return err
	}); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	return result
}

func (f *handoverFixture) page(t *testing.T, id session.SessionID) page {
	t.Helper()
	var got page
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		got, err = f.mod.readPage(tx, id, 0)
		return err
	}); err != nil {
		t.Fatalf("readPage(%d): %v", id, err)
	}
	return got
}

func handoverReadRows(t *testing.T, db *gorm.DB) []notifyReadRow {
	t.Helper()
	var rows []notifyReadRow
	if err := db.Raw(`SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id`).Scan(&rows).Error; err != nil {
		t.Fatalf("read notify_reads: %v", err)
	}
	return rows
}

func handoverWantData(t *testing.T, original string, number int64) string {
	t.Helper()
	var data storedData
	if err := json.Unmarshal([]byte(original), &data); err != nil {
		t.Fatalf("decode stored data %s: %v", original, err)
	}
	data.HandedOver = &storedHandedOver{Session: handoverFrom, Number: number}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode stored data: %v", err)
	}
	return string(raw)
}

// TestHandOverRepublishesUnreadNotifications checks that the notifications
// sent to the retired session above its acknowledged position are copied, in
// order and with their original content, as new notifications for the
// receiving session only, leaving read positions and existing notifications
// unchanged.
func TestHandOverRepublishesUnreadNotifications(t *testing.T) {
	t.Parallel()
	f := newHandoverFixture(t)
	base := f.clock.Now().Add(-30 * time.Minute)
	for i := range 8 {
		n := Notice{
			Event: recipients.EventUnitLanded,
			Text:  "notification " + string(rune('1'+i)),
			At:    base.Add(time.Duration(i) * time.Minute),
		}
		switch {
		case i < 2:
			n.Recipients = []session.SessionID{handoverOther}
		case i == 6:
			n.Recipients = []session.SessionID{handoverFrom, handoverOther}
		default:
			n.Recipients = []session.SessionID{handoverFrom}
		}
		if i%2 == 1 {
			n.Project, n.Item, n.Event = 2, 12, recipients.EventDependencyMet
		}
		if got := f.publish(t, n, storedMetadata{}); got != int64(i+1) {
			t.Fatalf("published notification %d has number %d", i+1, got)
		}
	}
	f.setRead(t, handoverFrom, 5, 6)
	f.setRead(t, handoverTo, 1, 2)
	f.ledger.putItem(ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit, Title: "Renamed later",
		Issue: 41, Status: ledger.EventLanded,
	})
	f.clock.Advance(time.Minute)
	rowsBefore := eventsNotificationRows(t, f.db)
	recipientsBefore := eventsRecipientRows(t, f.db)
	readsBefore := handoverReadRows(t, f.db)

	result := f.handOver(t, handoverTo)

	if !reflect.DeepEqual(result, session.HandoverResult{Notifications: 3}) {
		t.Errorf("HandOver result = %+v, want only Notifications 3", result)
	}
	rowsAfter := eventsNotificationRows(t, f.db)
	if len(rowsAfter) != len(rowsBefore)+3 {
		t.Fatalf("notifications after hand-over = %d, want %d", len(rowsAfter), len(rowsBefore)+3)
	}
	if !reflect.DeepEqual(rowsAfter[:len(rowsBefore)], rowsBefore) {
		t.Errorf("existing notifications changed:\nbefore %+v\nafter  %+v", rowsBefore, rowsAfter[:len(rowsBefore)])
	}
	for i, original := range rowsBefore[5:] {
		got := rowsAfter[len(rowsBefore)+i]
		if got.Number != int64(9+i) {
			t.Errorf("republished copy of %d has number %d, want %d", original.Number, got.Number, 9+i)
		}
		if got.ProjectID != original.ProjectID || got.ItemID != original.ItemID ||
			got.Event != original.Event || !got.At.Equal(original.At) || got.Text != original.Text {
			t.Errorf("republished copy of %d = %+v, want the content of %+v", original.Number, got, original)
		}
		if want := handoverWantData(t, original.Data, original.Number); got.Data != want {
			t.Errorf("republished copy of %d data = %s, want %s", original.Number, got.Data, want)
		}
		if !got.CreatedAt.Equal(f.clock.Now()) {
			t.Errorf("republished copy of %d created_at = %v, want %v", original.Number, got.CreatedAt, f.clock.Now())
		}
	}
	wantRecipients := append(slices.Clone(recipientsBefore),
		eventsRecipientRow{SessionID: int64(handoverTo), Number: 9},
		eventsRecipientRow{SessionID: int64(handoverTo), Number: 10},
		eventsRecipientRow{SessionID: int64(handoverTo), Number: 11},
	)
	slices.SortFunc(wantRecipients, func(a, b eventsRecipientRow) int {
		if a.SessionID != b.SessionID {
			return int(a.SessionID - b.SessionID)
		}
		return int(a.Number - b.Number)
	})
	if got := eventsRecipientRows(t, f.db); !reflect.DeepEqual(got, wantRecipients) {
		t.Errorf("recipients = %+v, want %+v", got, wantRecipients)
	}
	if got := handoverReadRows(t, f.db); !reflect.DeepEqual(got, readsBefore) {
		t.Errorf("read positions = %+v, want unchanged %+v", got, readsBefore)
	}

	got := f.page(t, handoverTo)
	if numbers := pageNumbers(got); !slices.Equal(numbers, []int64{9, 10, 11}) {
		t.Fatalf("receiving session reads %v, want [9 10 11]", numbers)
	}
	for i, notification := range got.Notifications {
		wantNumber := int64(6 + i)
		if notification.HandedOver == nil || notification.HandedOver.From != "architect-a" || notification.HandedOver.Number != wantNumber {
			t.Errorf("notification %d handed_over = %+v, want architect-a/%d", notification.Number, notification.HandedOver, wantNumber)
		}
		if !slices.Equal(notification.Recipients, []string{"architect-b"}) {
			t.Errorf("notification %d recipients = %v, want [architect-b]", notification.Number, notification.Recipients)
		}
	}
	item := got.Notifications[0].Item
	if item == nil || item.ID != 12 || item.Title != "Hand over the work" || item.Status != "Dispatched" {
		t.Errorf("republished item = %+v, want the original snapshot of item 12", item)
	}
	if project := got.Notifications[0].Project; project == nil || *project != "example/app" {
		t.Errorf("republished project = %v, want example/app", project)
	}
}

// TestHandOverSkipsNotificationsTheReceiverHas checks that a notification
// whose recipients already include the receiving session is not republished.
func TestHandOverSkipsNotificationsTheReceiverHas(t *testing.T) {
	t.Parallel()
	f := newHandoverFixture(t)
	f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "shared", Recipients: []session.SessionID{handoverFrom, handoverTo}}, storedMetadata{})
	f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "own", Recipients: []session.SessionID{handoverFrom}}, storedMetadata{})

	result := f.handOver(t, handoverTo)

	if result.Notifications != 1 {
		t.Errorf("Notifications = %d, want 1", result.Notifications)
	}
	got := f.page(t, handoverTo)
	if numbers := pageNumbers(got); !slices.Equal(numbers, []int64{1, 3}) {
		t.Fatalf("receiving session reads %v, want [1 3]", numbers)
	}
	if got.Notifications[0].HandedOver != nil {
		t.Errorf("shared notification has handed_over %+v, want none", got.Notifications[0].HandedOver)
	}
	if handedOver := got.Notifications[1].HandedOver; handedOver == nil || handedOver.Number != 2 || got.Notifications[1].Text != "own" {
		t.Errorf("republished notification = %+v, want a copy of 2", got.Notifications[1])
	}
}

// TestHandOverWithoutReadPosition checks that every retained notification of a
// session that never queried is republished.
func TestHandOverWithoutReadPosition(t *testing.T) {
	t.Parallel()
	f := newHandoverFixture(t)
	for _, text := range []string{"first", "second", "third"} {
		f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: text, Recipients: []session.SessionID{handoverFrom}}, storedMetadata{})
		f.clock.Advance(10 * time.Minute)
	}

	result := f.handOver(t, handoverTo)

	if result.Notifications != 3 {
		t.Errorf("Notifications = %d, want 3", result.Notifications)
	}
	got := f.page(t, handoverTo)
	var texts []string
	for _, notification := range got.Notifications {
		texts = append(texts, notification.Text)
	}
	if !slices.Equal(texts, []string{"first", "second", "third"}) {
		t.Errorf("republished texts = %v, want [first second third]", texts)
	}
}

// TestHandOverCopiesAnomaliesTrainAndDelayed checks that a republished
// notification keeps its anomalies, train metadata and delayed marker.
func TestHandOverCopiesAnomaliesTrainAndDelayed(t *testing.T) {
	t.Parallel()
	f := newHandoverFixture(t)
	states := &fakeAnomalyStates{}
	states.setClosed(5)
	f.mod.SetAnomalyStates(states)
	train := &storedTrainMetadata{Target: "main", EventID: 12, SegmentID: 34}
	f.publish(t, Notice{
		Event: recipients.EventAnomaly, Text: "anomaly", Data: json.RawMessage(`{"anomalies":[4,5]}`),
		Recipients: []session.SessionID{handoverFrom},
	}, storedMetadata{})
	f.publish(t, Notice{Event: recipients.EventSegmentFailed, Text: "train", Recipients: []session.SessionID{handoverFrom}}, storedMetadata{Train: train})
	f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "delayed", Recipients: []session.SessionID{handoverFrom}}, storedMetadata{Delayed: true})

	if result := f.handOver(t, handoverTo); result.Notifications != 3 {
		t.Fatalf("Notifications = %d, want 3", result.Notifications)
	}

	got := f.page(t, handoverTo)
	if len(got.Notifications) != 3 {
		t.Fatalf("receiving session reads %d notifications, want 3", len(got.Notifications))
	}
	anomaly, trainNotice, delayed := got.Notifications[0], got.Notifications[1], got.Notifications[2]
	if !slices.Equal(anomaly.Anomalies, []int64{4, 5}) || !slices.Equal(anomaly.ClosedAnomalies, []int64{5}) {
		t.Errorf("anomalies = %v closed %v, want [4 5] closed [5]", anomaly.Anomalies, anomaly.ClosedAnomalies)
	}
	if want := (&notifyTrainMetadata{Target: "main", EventID: 12, SegmentID: 34}); !reflect.DeepEqual(trainNotice.Train, want) {
		t.Errorf("train = %+v, want %+v", trainNotice.Train, want)
	}
	if !delayed.Delayed {
		t.Error("delayed = false, want true")
	}
	for i, notification := range got.Notifications {
		if notification.HandedOver == nil || notification.HandedOver.Number != int64(i+1) {
			t.Errorf("notification %d handed_over = %+v, want number %d", notification.Number, notification.HandedOver, i+1)
		}
	}
}

// TestHandOverReceiverQueriesWithLast checks that the receiving session gets
// the republished notifications when it queries with the last number of its
// previous response, without a reset.
func TestHandOverReceiverQueriesWithLast(t *testing.T) {
	t.Parallel()
	f := newHandoverFixture(t)
	f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "own", Recipients: []session.SessionID{handoverTo}}, storedMetadata{})
	f.setCaller(handoverTo, "architect-b")
	first := f.query(t, notifyEventsInput{})
	if first.Last == nil || *first.Last != 1 {
		t.Fatalf("first query last = %v, want 1", first.Last)
	}
	f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "a", Recipients: []session.SessionID{handoverFrom}}, storedMetadata{})
	f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "b", Recipients: []session.SessionID{handoverFrom}}, storedMetadata{})

	f.handOver(t, handoverTo)
	out := f.events(t, *first.Last)

	if out.Reset {
		t.Error("reset = true, want false")
	}
	if numbers := eventsToolNumbers(out); !slices.Equal(numbers, []int64{4, 5}) {
		t.Fatalf("notifications = %v, want [4 5]", numbers)
	}
	for i, notification := range out.Notifications {
		if notification.HandedOver == nil || notification.HandedOver.From != "architect-a" || notification.HandedOver.Number != int64(2+i) {
			t.Errorf("notification %d handed_over = %+v, want architect-a/%d", notification.Number, notification.HandedOver, 2+i)
		}
	}
}

// TestHandOverRetireOnlyCountsUnread checks that retiring without a receiving
// session writes nothing and counts the notifications above the acknowledged
// position.
func TestHandOverRetireOnlyCountsUnread(t *testing.T) {
	t.Parallel()
	f := newHandoverFixture(t)
	for range 4 {
		f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "own", Recipients: []session.SessionID{handoverFrom}}, storedMetadata{})
	}
	f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "other", Recipients: []session.SessionID{handoverOther}}, storedMetadata{})
	f.setRead(t, handoverFrom, 2, 3)
	before := dbtest.Dump(t, f.db)

	result := f.handOver(t, 0)

	if !reflect.DeepEqual(result, session.HandoverResult{Unread: 2}) {
		t.Errorf("HandOver result = %+v, want only Unread 2", result)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("retiring wrote data:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestHandOverRollback checks that rolling back the caller's transaction
// leaves no change log record, notification or recipient behind.
func TestHandOverRollback(t *testing.T) {
	t.Parallel()
	f := newHandoverFixture(t)
	f.publish(t, Notice{Event: recipients.EventUnitLanded, Text: "own", Recipients: []session.SessionID{handoverFrom}}, storedMetadata{})
	before := dbtest.Dump(t, f.db)
	rollback := errors.New("caller rolled back")

	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		result, err := f.handOverTx(tx, handoverTo)
		if err != nil {
			return err
		}
		if result.Notifications != 1 {
			t.Errorf("Notifications = %d, want 1", result.Notifications)
		}
		return rollback
	})

	if !errors.Is(err, rollback) {
		t.Fatalf("transaction error = %v, want %v", err, rollback)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("rollback left data behind:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
