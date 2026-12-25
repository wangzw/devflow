package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type pageFixture struct {
	db       *gorm.DB
	clock    *testclock.Clock
	session  *fakeSession
	ledger   *fakeLedger
	external *fakeExternal
	svc      *module
}

func newPageFixture(t *testing.T) *pageFixture {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	handle := assembly.DB
	sess := &fakeSession{}
	sess.setNames(nil)
	led := &fakeLedger{}
	ext := &fakeExternal{}
	svc := &module{
		clock:            clk,
		retention:        time.Hour,
		db:               handle,
		external:         ext,
		session:          sess,
		ledger:           led,
		changelogLog:     assembly.Log,
		changelogStarter: assembly.Starter,
	}
	return &pageFixture{
		db:       handle,
		clock:    clk,
		session:  sess,
		ledger:   led,
		external: ext,
		svc:      svc,
	}
}

type pageInsert struct {
	Number     int64
	ProjectID  external.ProjectID
	ItemID     ledger.ItemID
	Event      string
	At         time.Time
	Text       string
	Data       storedData
	CreatedAt  time.Time
	Recipients []session.SessionID
}

func insertPageRow(tx *gorm.DB, in pageInsert, now time.Time) (int64, error) {
	raw, marshalErr := json.Marshal(in.Data)
	if marshalErr != nil {
		return 0, marshalErr
	}
	at := in.At
	if at.IsZero() {
		at = now
	}
	createdAt := in.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	var number int64
	if in.Number != 0 {
		if err := tx.Raw(
			`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING number`,
			in.Number, int64(in.ProjectID), int64(in.ItemID), in.Event, at, in.Text, string(raw), createdAt,
		).Scan(&number).Error; err != nil {
			return 0, err
		}
	} else {
		var insertErr error
		number, insertErr = insertStoredNotice(tx, storedNotice{
			ProjectID: in.ProjectID,
			ItemID:    in.ItemID,
			Event:     in.Event,
			At:        at,
			Text:      in.Text,
			Data:      string(raw),
			CreatedAt: createdAt,
		})
		if insertErr != nil {
			return 0, insertErr
		}
	}
	if err := insertNotificationRecipients(tx, number, in.Recipients); err != nil {
		return 0, err
	}
	return number, nil
}

func (f *pageFixture) insertAll(t *testing.T, ins []pageInsert) []int64 {
	t.Helper()
	numbers := make([]int64, len(ins))
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		for i, in := range ins {
			number, err := insertPageRow(tx, in, f.clock.Now())
			if err != nil {
				return err
			}
			numbers[i] = number
		}
		return nil
	})
	if err != nil {
		t.Fatalf("insert notifications: %v", err)
	}
	return numbers
}

func (f *pageFixture) insert(t *testing.T, in pageInsert) int64 {
	t.Helper()
	return f.insertAll(t, []pageInsert{in})[0]
}

func (f *pageFixture) publish(t *testing.T, n Notice) int64 {
	t.Helper()
	return f.publishMeta(t, n, storedMetadata{})
}

func (f *pageFixture) publishMeta(t *testing.T, n Notice, meta storedMetadata) int64 {
	t.Helper()
	var number int64
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var publishErr error
		number, publishErr = f.svc.publishWithMetadata(tx, n, meta)
		return publishErr
	})
	if err != nil {
		t.Fatalf("publish notification: %v", err)
	}
	if number == 0 {
		t.Fatal("publish notification returned number 0")
	}
	return number
}

func (f *pageFixture) insertRaw(t *testing.T, event, text, data string, recipients ...session.SessionID) int64 {
	t.Helper()
	now := f.clock.Now()
	internalIDs := make([]int64, len(recipients))
	for i, id := range recipients {
		internalIDs[i] = int64(id)
	}
	slices.Sort(internalIDs)
	recordData, err := json.Marshal(struct {
		Recipients []int64 `json:"recipients"`
	}{Recipients: internalIDs})
	if err != nil {
		t.Fatalf("encode raw notification stream data: %v", err)
	}
	var number int64
	err = dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var appendErr error
		number, appendErr = f.svc.changelogLog.Append(tx, streamNotifications, changelog.Record{
			Kind: event,
			Data: recordData,
		})
		if appendErr != nil {
			return appendErr
		}
		if insertErr := insertStoredNoticeWithNumber(tx, storedNotice{
			Number:    number,
			Event:     event,
			At:        now,
			Text:      text,
			Data:      data,
			CreatedAt: now,
		}); insertErr != nil {
			return insertErr
		}
		return insertNotificationRecipients(tx, number, recipients)
	})
	if err != nil {
		t.Fatalf("insert raw notification: %v", err)
	}
	return number
}

func (f *pageFixture) readTx(t *testing.T, id session.SessionID, after int64) (page, *gorm.DB, error) {
	t.Helper()
	var got page
	var readTx *gorm.DB
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		readTx = tx
		var readErr error
		got, readErr = f.svc.readPage(tx, id, after)
		return readErr
	})
	return got, readTx, err
}

func (f *pageFixture) read(t *testing.T, id session.SessionID, after int64) (page, error) {
	t.Helper()
	got, _, err := f.readTx(t, id, after)
	return got, err
}

func pageNumbers(p page) []int64 {
	numbers := make([]int64, len(p.Notifications))
	for i, notification := range p.Notifications {
		numbers[i] = notification.Number
	}
	return numbers
}

// TestPageReturnsOnlyOwnNotifications checks that a page contains only
// notifications sent to the queried session, in number order, with recipients
// ordered by session id.
func TestPageReturnsOnlyOwnNotifications(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{3: "alice", 5: "bob", 7: "engineer-1"})
	f.insertAll(t, []pageInsert{
		{Event: recipients.EventDependencyMet, Text: "for seven", Recipients: []session.SessionID{7}},
		{Event: recipients.EventDependencyMet, Text: "for several", Recipients: []session.SessionID{5, 3, 7}},
		{Event: recipients.EventDependencyMet, Text: "for five", Recipients: []session.SessionID{5}},
		{Event: recipients.EventDependencyMet, Text: "for seven again", Recipients: []session.SessionID{7}},
	})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if want := []int64{1, 2, 4}; !slices.Equal(pageNumbers(got), want) {
		t.Errorf("numbers = %v, want %v", pageNumbers(got), want)
	}
	if got.Last != 4 {
		t.Errorf("Last = %d, want 4", got.Last)
	}
	if got.More {
		t.Error("More = true, want false")
	}
	if want := []string{"alice", "bob", "engineer-1"}; !slices.Equal(got.Notifications[1].Recipients, want) {
		t.Errorf("recipients = %v, want %v", got.Notifications[1].Recipients, want)
	}
	if calls := f.session.namesCallCount(); calls != 1 {
		t.Errorf("Names calls = %d, want 1", calls)
	}

	empty, err := f.read(t, 8, 0)
	if err != nil {
		t.Fatalf("readPage for session without notifications: %v", err)
	}
	if empty.Notifications == nil {
		t.Error("Notifications = nil, want an empty slice")
	}
	if len(empty.Notifications) != 0 {
		t.Errorf("notifications for other session = %v, want none", pageNumbers(empty))
	}
	if empty.Last != 0 {
		t.Errorf("Last = %d, want 0", empty.Last)
	}
	if empty.More {
		t.Error("More = true, want false")
	}
	if calls := f.session.namesCallCount(); calls != 1 {
		t.Errorf("Names calls after empty page = %d, want still 1", calls)
	}
}

// TestPageAfterBoundary checks that only notifications with number greater
// than after are returned.
func TestPageAfterBoundary(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1", 8: "other"})
	f.insertAll(t, []pageInsert{
		{Event: recipients.EventDependencyMet, Text: "one", Recipients: []session.SessionID{7}},
		{Event: recipients.EventDependencyMet, Text: "two", Recipients: []session.SessionID{7}},
		{Event: recipients.EventDependencyMet, Text: "three", Recipients: []session.SessionID{7}},
		{Event: recipients.EventDependencyMet, Text: "other", Recipients: []session.SessionID{8}},
	})
	cases := []struct {
		after int64
		want  []int64
	}{
		{after: 0, want: []int64{1, 2, 3}},
		{after: 1, want: []int64{2, 3}},
		{after: 2, want: []int64{3}},
		{after: 3, want: []int64{}},
		{after: 4, want: []int64{}},
		{after: 100, want: []int64{}},
	}
	for _, tc := range cases {
		got, err := f.read(t, 7, tc.after)
		if err != nil {
			t.Fatalf("readPage after %d: %v", tc.after, err)
		}
		if !slices.Equal(pageNumbers(got), tc.want) {
			t.Errorf("after %d: numbers = %v, want %v", tc.after, pageNumbers(got), tc.want)
		}
		wantLast := int64(0)
		if len(tc.want) > 0 {
			wantLast = tc.want[len(tc.want)-1]
		}
		if got.Last != wantLast {
			t.Errorf("after %d: Last = %d, want %d", tc.after, got.Last, wantLast)
		}
		if got.More {
			t.Errorf("after %d: More = true, want false", tc.after)
		}
	}
}

// TestPageLimit100 checks that a page stops at 100 notifications and that the
// 101st is returned on the next page.
func TestPageLimit100(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	ins := make([]pageInsert, 101)
	for i := range ins {
		ins[i] = pageInsert{
			Event:      recipients.EventUnitLanded,
			Text:       fmt.Sprintf("notification %d", i+1),
			Recipients: []session.SessionID{7},
		}
	}
	f.insertAll(t, ins)

	first, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage first page: %v", err)
	}
	if len(first.Notifications) != 100 {
		t.Fatalf("first page has %d notifications, want 100", len(first.Notifications))
	}
	for i, notification := range first.Notifications {
		if notification.Number != int64(i+1) {
			t.Fatalf("first page notification %d has number %d, want %d", i, notification.Number, i+1)
		}
	}
	if first.Last != 100 {
		t.Errorf("first page Last = %d, want 100", first.Last)
	}
	if !first.More {
		t.Error("first page More = false, want true")
	}

	second, err := f.read(t, 7, first.Last)
	if err != nil {
		t.Fatalf("readPage second page: %v", err)
	}
	if want := []int64{101}; !slices.Equal(pageNumbers(second), want) {
		t.Errorf("second page numbers = %v, want %v", pageNumbers(second), want)
	}
	if second.Last != 101 {
		t.Errorf("second page Last = %d, want 101", second.Last)
	}
	if second.More {
		t.Error("second page More = true, want false")
	}

	lastTwo, err := f.read(t, 7, 99)
	if err != nil {
		t.Fatalf("readPage after 99: %v", err)
	}
	if want := []int64{100, 101}; !slices.Equal(pageNumbers(lastTwo), want) {
		t.Errorf("after 99: numbers = %v, want %v", pageNumbers(lastTwo), want)
	}
	if lastTwo.Last != 101 || lastTwo.More {
		t.Errorf("after 99: Last = %d, More = %v, want 101, false", lastTwo.Last, lastTwo.More)
	}
}

// TestPageTextLimitExact checks that bodies summing to exactly 32 KiB are all
// returned and the next byte stops the page.
func TestPageTextLimitExact(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	first := strings.Repeat("a", 16000)
	second := strings.Repeat("b", 16768)
	if len(first)+len(second) != maxPageTextBytes {
		t.Fatalf("test bodies sum to %d bytes, want %d", len(first)+len(second), maxPageTextBytes)
	}
	f.insertAll(t, []pageInsert{
		{Event: recipients.EventUnitLanded, Text: first, Recipients: []session.SessionID{7}},
		{Event: recipients.EventUnitLanded, Text: second, Recipients: []session.SessionID{7}},
		{Event: recipients.EventUnitLanded, Text: "c", Recipients: []session.SessionID{7}},
	})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if want := []int64{1, 2}; !slices.Equal(pageNumbers(got), want) {
		t.Errorf("numbers = %v, want %v", pageNumbers(got), want)
	}
	if got.Last != 2 || !got.More {
		t.Errorf("Last = %d, More = %v, want 2, true", got.Last, got.More)
	}
}

// TestPageTextLimitOver checks that a body that would push the total over
// 32 KiB is left for the next page.
func TestPageTextLimitOver(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	f.insertAll(t, []pageInsert{
		{Event: recipients.EventUnitLanded, Text: strings.Repeat("a", 20000), Recipients: []session.SessionID{7}},
		{Event: recipients.EventUnitLanded, Text: strings.Repeat("b", 13000), Recipients: []session.SessionID{7}},
		{Event: recipients.EventUnitLanded, Text: strings.Repeat("c", 100), Recipients: []session.SessionID{7}},
	})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if want := []int64{1}; !slices.Equal(pageNumbers(got), want) {
		t.Errorf("numbers = %v, want %v", pageNumbers(got), want)
	}
	if got.Last != 1 || !got.More {
		t.Errorf("Last = %d, More = %v, want 1, true", got.Last, got.More)
	}

	next, err := f.read(t, 7, got.Last)
	if err != nil {
		t.Fatalf("readPage next: %v", err)
	}
	if want := []int64{2, 3}; !slices.Equal(pageNumbers(next), want) {
		t.Errorf("next numbers = %v, want %v", pageNumbers(next), want)
	}
	if next.Last != 3 || next.More {
		t.Errorf("next Last = %d, More = %v, want 3, false", next.Last, next.More)
	}
}

// TestPageTextLimitCountsUTF8Bytes checks that the 32 KiB limit counts UTF-8
// bytes rather than characters.
func TestPageTextLimitCountsUTF8Bytes(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	body := strings.Repeat("\u20ac", 6000)
	if len(body) != 18000 {
		t.Fatalf("body has %d bytes, want 18000", len(body))
	}
	f.insertAll(t, []pageInsert{
		{Event: recipients.EventUnitLanded, Text: body, Recipients: []session.SessionID{7}},
		{Event: recipients.EventUnitLanded, Text: body, Recipients: []session.SessionID{7}},
	})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if want := []int64{1}; !slices.Equal(pageNumbers(got), want) {
		t.Errorf("numbers = %v, want %v", pageNumbers(got), want)
	}
	if got.Last != 1 || !got.More {
		t.Errorf("Last = %d, More = %v, want 1, true", got.Last, got.More)
	}
}

// TestPageFirstNotificationAlwaysReturned checks that the first notification
// is returned even when it alone exceeds 32 KiB.
func TestPageFirstNotificationAlwaysReturned(t *testing.T) {
	t.Parallel()
	t.Run("with next notification", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		f.insertAll(t, []pageInsert{
			{Event: recipients.EventUnitLanded, Text: strings.Repeat("a", 40*1024), Recipients: []session.SessionID{7}},
			{Event: recipients.EventUnitLanded, Text: "b", Recipients: []session.SessionID{7}},
		})
		got, err := f.read(t, 7, 0)
		if err != nil {
			t.Fatalf("readPage: %v", err)
		}
		if want := []int64{1}; !slices.Equal(pageNumbers(got), want) {
			t.Errorf("numbers = %v, want %v", pageNumbers(got), want)
		}
		if got.Last != 1 || !got.More {
			t.Errorf("Last = %d, More = %v, want 1, true", got.Last, got.More)
		}
	})

	t.Run("alone", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		f.insert(t, pageInsert{Event: recipients.EventUnitLanded, Text: strings.Repeat("a", 40*1024), Recipients: []session.SessionID{7}})
		got, err := f.read(t, 7, 0)
		if err != nil {
			t.Fatalf("readPage: %v", err)
		}
		if want := []int64{1}; !slices.Equal(pageNumbers(got), want) {
			t.Errorf("numbers = %v, want %v", pageNumbers(got), want)
		}
		if got.Last != 1 || got.More {
			t.Errorf("Last = %d, More = %v, want 1, false", got.Last, got.More)
		}
	})
}

// TestPageMoreIgnoresOtherSessions checks that More is false when later
// notifications are sent only to other sessions.
func TestPageMoreIgnoresOtherSessions(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1", 8: "other"})
	f.insertAll(t, []pageInsert{
		{Event: recipients.EventUnitLanded, Text: "one", Recipients: []session.SessionID{7}},
		{Event: recipients.EventUnitLanded, Text: "two", Recipients: []session.SessionID{7}},
		{Event: recipients.EventUnitLanded, Text: "three", Recipients: []session.SessionID{8}},
		{Event: recipients.EventUnitLanded, Text: "four", Recipients: []session.SessionID{8}},
	})
	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if want := []int64{1, 2}; !slices.Equal(pageNumbers(got), want) {
		t.Errorf("numbers = %v, want %v", pageNumbers(got), want)
	}
	if got.Last != 2 || got.More {
		t.Errorf("Last = %d, More = %v, want 2, false", got.Last, got.More)
	}
}

// TestPageSnapshotAndRename checks that page content comes from saved data,
// that item.id comes from the item_id column, that recipients use current
// names, and that expired but retained notifications are still returned.
func TestPageSnapshotAndRename(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.external.putProject(external.Project{ID: 3, Name: "example/app"})
	f.ledger.putItem(ledger.Item{
		ID:      12,
		Project: 3,
		Kind:    ledger.KindUnit,
		Title:   "Use default on truncation",
		Issue:   41,
		Status:  ledger.EventLanded,
	})
	f.session.setNames(map[session.SessionID]string{7: "engineer-1", 8: "architect-a"})
	at := time.Date(2026, 12, 16, 7, 2, 10, 0, time.UTC)
	text := "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d"
	number := f.publish(t, Notice{
		Project:    3,
		Item:       12,
		Event:      recipients.EventUnitLanded,
		Text:       text,
		Recipients: []session.SessionID{8, 7},
		At:         at,
	})

	f.external.putProject(external.Project{ID: 3, Name: "renamed/app"})
	f.external.setGetErr(errors.New("readPage must not read external"))
	f.ledger.putItem(ledger.Item{
		ID:      12,
		Project: 3,
		Kind:    ledger.KindUnit,
		Title:   "New title",
		Issue:   99,
		Status:  ledger.EventCompleted,
	})
	f.ledger.setGetErr(errors.New("readPage must not read ledger"))
	f.session.putName(7, "engineer-new")
	f.session.putName(8, "architect-new")
	f.clock.Advance(2 * time.Hour)

	before := dbtest.Dump(t, f.db)
	got, tx, err := f.readTx(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("readPage changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if len(got.Notifications) != 1 {
		t.Fatalf("got %d notifications, want 1", len(got.Notifications))
	}
	n := got.Notifications[0]
	if n.Number != number {
		t.Errorf("Number = %d, want %d", n.Number, number)
	}
	if !n.At.Equal(at) {
		t.Errorf("At = %v, want the same instant as %v", n.At, at)
	}
	if n.At.Location() != time.Local {
		t.Errorf("At location = %v, want time.Local", n.At.Location())
	}
	if n.Project == nil || *n.Project != "example/app" {
		t.Errorf("Project = %v, want saved example/app", n.Project)
	}
	if n.Event != recipients.EventUnitLanded {
		t.Errorf("Event = %q, want %q", n.Event, recipients.EventUnitLanded)
	}
	if n.Item == nil {
		t.Fatal("Item = nil, want saved item")
	}
	if n.Item.ID != 12 {
		t.Errorf("Item.ID = %d, want 12", n.Item.ID)
	}
	if n.Item.Kind != string(ledger.KindUnit) {
		t.Errorf("Item.Kind = %q, want %q", n.Item.Kind, ledger.KindUnit)
	}
	if n.Item.Title != "Use default on truncation" {
		t.Errorf("Item.Title = %q, want saved title", n.Item.Title)
	}
	if n.Item.Issue == nil || *n.Item.Issue != "example/app#41" {
		t.Errorf("Item.Issue = %v, want example/app#41", n.Item.Issue)
	}
	if n.Item.Status != "Landed" {
		t.Errorf("Item.Status = %q, want Landed", n.Item.Status)
	}
	if n.Text != text {
		t.Errorf("Text = %q, want %q", n.Text, text)
	}
	if want := []string{"engineer-new", "architect-new"}; !slices.Equal(n.Recipients, want) {
		t.Errorf("Recipients = %v, want %v", n.Recipients, want)
	}
	if n.Anomalies != nil {
		t.Errorf("Anomalies = %v, want nil", n.Anomalies)
	}
	if calls := f.session.namesCallCount(); calls != 1 {
		t.Errorf("Names calls = %d, want 1", calls)
	}
	if ids := f.session.lastNamesIDs(); !slices.Equal(ids, []session.SessionID{7, 8}) {
		t.Errorf("Names ids = %v, want [7 8]", ids)
	}
	if handle := f.session.lastNamesHandle(); handle != tx {
		t.Error("Names was not called with the read transaction")
	}
}

// TestPageNullableFieldsAndAnomalies checks project, item and issue being null
// and the anomalies key appearing only on anomaly notifications.
func TestPageNullableFieldsAndAnomalies(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	f.insertAll(t, []pageInsert{
		{Event: recipients.EventDependencyMet, Text: "no project or item", Data: storedData{}, Recipients: []session.SessionID{7}},
		{
			ProjectID: 5,
			ItemID:    21,
			Event:     recipients.EventUnitEnded,
			Text:      "item without issue",
			Data: storedData{
				Project: "example/app",
				Item: &storedItem{
					Kind:   ledger.KindUnit,
					Title:  "unit without issue",
					Status: "Completed",
				},
			},
			Recipients: []session.SessionID{7},
		},
		{
			Event:      recipients.EventAnomaly,
			Text:       "anomaly",
			Data:       storedData{Anomalies: []int64{4, 9}},
			Recipients: []session.SessionID{7},
		},
		{
			Event:      recipients.EventDependencyMet,
			Text:       "non-anomaly event with anomalies must not include that key",
			Data:       storedData{Anomalies: []int64{7}},
			Recipients: []session.SessionID{7},
		},
	})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if len(got.Notifications) != 4 {
		t.Fatalf("got %d notifications, want 4", len(got.Notifications))
	}
	if got.Notifications[0].Project != nil || got.Notifications[0].Item != nil {
		t.Errorf("notification 1 project = %v, item = %v, want both nil", got.Notifications[0].Project, got.Notifications[0].Item)
	}
	if got.Notifications[0].Anomalies != nil {
		t.Errorf("notification 1 Anomalies = %v, want nil", got.Notifications[0].Anomalies)
	}
	second := got.Notifications[1]
	if second.Project == nil || *second.Project != "example/app" {
		t.Errorf("notification 2 Project = %v, want example/app", second.Project)
	}
	if second.Item == nil {
		t.Fatal("notification 2 Item = nil")
	}
	if second.Item.ID != 21 {
		t.Errorf("notification 2 Item.ID = %d, want 21", second.Item.ID)
	}
	if second.Item.Issue != nil {
		t.Errorf("notification 2 Item.Issue = %v, want nil", second.Item.Issue)
	}
	if second.Anomalies != nil {
		t.Errorf("notification 2 Anomalies = %v, want nil", second.Anomalies)
	}
	if want := []int64{4, 9}; !slices.Equal(got.Notifications[2].Anomalies, want) {
		t.Errorf("notification 3 Anomalies = %v, want %v", got.Notifications[2].Anomalies, want)
	}
	if got.Notifications[3].Anomalies != nil {
		t.Errorf("notification 4 Anomalies = %v, want nil", got.Notifications[3].Anomalies)
	}
}

// TestPageJSONMatchesDesignExample checks the JSON keys, order and values of a
// notification against the example in design-notify.md.
func TestPageJSONMatchesDesignExample(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	at := time.Date(2026, 12, 16, 15, 2, 10, 0, time.FixedZone("UTC+8", 8*3600))
	f.insert(t, pageInsert{
		Number:    61,
		ProjectID: 3,
		ItemID:    12,
		Event:     recipients.EventUnitLanded,
		At:        at,
		Text:      "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
		Data: storedData{
			Project: "example/app",
			Item: &storedItem{
				Kind:   ledger.KindUnit,
				Title:  "Use default on truncation",
				Issue:  "example/app#41",
				Status: "Landed",
			},
		},
		Recipients: []session.SessionID{7},
	})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if len(got.Notifications) != 1 {
		t.Fatalf("got %d notifications, want 1", len(got.Notifications))
	}
	if got.Last != 61 || got.More {
		t.Errorf("Last = %d, More = %v, want 61, false", got.Last, got.More)
	}
	raw, err := json.Marshal(got.Notifications[0])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	atLocal := clock.Local(at).Format(time.RFC3339Nano)
	want := `{"number":61,"at":"` + atLocal + `","project":"example/app","event":"unit-landed","item":{"id":12,"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"},"text":"Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d","recipients":["engineer-1"]}`
	if string(raw) != want {
		t.Errorf("notification JSON:\n got: %s\nwant: %s", raw, want)
	}
}

// TestPageJSONNullableAndAnomalyKeys checks the exact JSON for a notification
// without project or item and for an anomaly notification.
func TestPageJSONNullableAndAnomalyKeys(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	f.insertAll(t, []pageInsert{
		{
			Number:     1,
			Event:      recipients.EventDependencyMet,
			At:         at,
			Text:       "no project",
			Data:       storedData{},
			Recipients: []session.SessionID{7},
		},
		{
			Number:     2,
			Event:      recipients.EventAnomaly,
			At:         at,
			Text:       "anomaly",
			Data:       storedData{Anomalies: []int64{4, 9}},
			Recipients: []session.SessionID{7},
		},
		{
			Number:     3,
			Event:      recipients.EventDependencyMet,
			At:         at,
			Text:       "not anomaly",
			Data:       storedData{Anomalies: []int64{7}},
			Recipients: []session.SessionID{7},
		},
	})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	atLocal := clock.Local(at).Format(time.RFC3339Nano)
	wants := []string{
		`{"number":1,"at":"` + atLocal + `","project":null,"event":"dependency-met","item":null,"text":"no project","recipients":["engineer-1"]}`,
		`{"number":2,"at":"` + atLocal + `","project":null,"event":"anomaly","item":null,"text":"anomaly","recipients":["engineer-1"],"anomalies":[4,9]}`,
		`{"number":3,"at":"` + atLocal + `","project":null,"event":"dependency-met","item":null,"text":"not anomaly","recipients":["engineer-1"]}`,
	}
	if len(got.Notifications) != len(wants) {
		t.Fatalf("got %d notifications, want %d", len(got.Notifications), len(wants))
	}
	for i, want := range wants {
		raw, err := json.Marshal(got.Notifications[i])
		if err != nil {
			t.Fatalf("json.Marshal notification %d: %v", i+1, err)
		}
		if string(raw) != want {
			t.Errorf("notification %d JSON:\n got: %s\nwant: %s", i+1, raw, want)
		}
	}
}

// TestPageNamesOnceAndErrors checks that Names is called once per page with
// all recipient ids, that no notifications means no call, and that missing
// names or Names failures are errors.
func TestPageNamesOnceAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("once with sorted ids", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		f.session.setNames(map[session.SessionID]string{3: "alice", 7: "engineer-1", 9: "zoe"})
		f.insertAll(t, []pageInsert{
			{Event: recipients.EventUnitLanded, Text: "one", Recipients: []session.SessionID{9, 3, 7}},
			{Event: recipients.EventUnitLanded, Text: "two", Recipients: []session.SessionID{7, 3}},
		})
		got, tx, err := f.readTx(t, 7, 0)
		if err != nil {
			t.Fatalf("readPage: %v", err)
		}
		if want := []string{"alice", "engineer-1", "zoe"}; !slices.Equal(got.Notifications[0].Recipients, want) {
			t.Errorf("first recipients = %v, want %v", got.Notifications[0].Recipients, want)
		}
		if want := []string{"alice", "engineer-1"}; !slices.Equal(got.Notifications[1].Recipients, want) {
			t.Errorf("second recipients = %v, want %v", got.Notifications[1].Recipients, want)
		}
		if calls := f.session.namesCallCount(); calls != 1 {
			t.Errorf("Names calls = %d, want 1", calls)
		}
		if want := []session.SessionID{3, 7, 9}; !slices.Equal(f.session.lastNamesIDs(), want) {
			t.Errorf("Names ids = %v, want %v", f.session.lastNamesIDs(), want)
		}
		if f.session.lastNamesHandle() != tx {
			t.Error("Names was not called with the read transaction")
		}
	})

	t.Run("no notifications", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		got, err := f.read(t, 7, 0)
		if err != nil {
			t.Fatalf("readPage: %v", err)
		}
		if len(got.Notifications) != 0 {
			t.Errorf("got %d notifications, want 0", len(got.Notifications))
		}
		if calls := f.session.namesCallCount(); calls != 0 {
			t.Errorf("Names calls = %d, want 0", calls)
		}
	})

	t.Run("missing name is internal", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		f.insert(t, pageInsert{Event: recipients.EventUnitLanded, Text: "one", Recipients: []session.SessionID{7, 8}})
		_, err := f.read(t, 7, 0)
		if err == nil {
			t.Fatal("readPage succeeded with a missing recipient name, want error")
		}
		if problem := apperr.Problem(err); problem.Type != "urn:devflow:internal" {
			t.Errorf("problem type = %q, want urn:devflow:internal", problem.Type)
		}
	})

	t.Run("Names error", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		sentinel := errors.New("names failed")
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		f.session.setNamesErr(sentinel)
		f.insert(t, pageInsert{Event: recipients.EventUnitLanded, Text: "one", Recipients: []session.SessionID{7}})
		_, err := f.read(t, 7, 0)
		if !errors.Is(err, sentinel) {
			t.Errorf("readPage error = %v, want %v", err, sentinel)
		}
	})
}

// TestPageInvalidStoredData checks that unreadable saved data is reported as
// an internal error.
func TestPageInvalidStoredData(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	now := f.clock.Now()
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		number, err := insertStoredNotice(tx, storedNotice{
			Event:     recipients.EventUnitLanded,
			At:        now,
			Text:      "bad data",
			Data:      "{",
			CreatedAt: now,
		})
		if err != nil {
			return err
		}
		return insertNotificationRecipients(tx, number, []session.SessionID{7})
	})
	if err != nil {
		t.Fatalf("insert notification: %v", err)
	}
	_, err = f.read(t, 7, 0)
	if err == nil {
		t.Fatal("readPage succeeded with invalid stored data, want error")
	}
	if problem := apperr.Problem(err); problem.Type != "urn:devflow:internal" {
		t.Errorf("problem type = %q, want urn:devflow:internal", problem.Type)
	}
}

// TestPageSeededLegacyJSONBytes checks that old stored JSON without metadata
// projects to byte-identical notification JSON and is never rewritten.
func TestPageSeededLegacyJSONBytes(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	const legacy = `{"project":"example/app","anomalies":[4,9]}`
	f.insertRaw(t, recipients.EventAnomaly, "legacy body", legacy, 7)

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if len(got.Notifications) != 1 {
		t.Fatalf("got %d notifications, want 1", len(got.Notifications))
	}
	n := got.Notifications[0]
	if n.ClosedAnomalies != nil || n.Train != nil || n.Delayed {
		t.Errorf("new fields = (%v, %v, %v), want nil, nil, false", n.ClosedAnomalies, n.Train, n.Delayed)
	}
	raw, err := json.Marshal(n)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	atLocal := clock.Local(f.clock.Now()).Format(time.RFC3339Nano)
	want := `{"number":1,"at":"` + atLocal + `","project":"example/app","event":"anomaly","item":null,"text":"legacy body","recipients":["engineer-1"],"anomalies":[4,9]}`
	if string(raw) != want {
		t.Errorf("notification JSON:\n got: %s\nwant: %s", raw, want)
	}
	var row struct {
		Text string `gorm:"column:text"`
		Data string `gorm:"column:data"`
	}
	if err := f.db.Raw(`SELECT text, data FROM notifications WHERE number = 1`).Scan(&row).Error; err != nil {
		t.Fatalf("read stored notification: %v", err)
	}
	if row.Text != "legacy body" || row.Data != legacy {
		t.Errorf("stored row = (%q, %q), want unchanged (%q, %q)", row.Text, row.Data, "legacy body", legacy)
	}
}

// TestTrainFieldProjection checks that stored train metadata projects to the
// train object with target and event_id and only omits segment_id when zero.
func TestTrainFieldProjection(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	notice := func(text string) Notice {
		return Notice{Event: recipients.EventUnitLanded, Text: text, Recipients: []session.SessionID{7}}
	}
	f.publishMeta(t, notice("target"), storedMetadata{Train: &storedTrainMetadata{Target: "main", EventID: 12}})
	f.publishMeta(t, notice("segment"), storedMetadata{Train: &storedTrainMetadata{Target: "main", EventID: 12, SegmentID: 34}})
	f.publishMeta(t, notice("zero"), storedMetadata{})
	f.publishMeta(t, notice("plain"), storedMetadata{})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if len(got.Notifications) != 4 {
		t.Fatalf("got %d notifications, want 4", len(got.Notifications))
	}
	target := got.Notifications[0].Train
	if target == nil || target.Target != "main" || target.EventID != 12 || target.SegmentID != 0 {
		t.Errorf("target train = %+v, want main/12/0", target)
	}
	segment := got.Notifications[1].Train
	if segment == nil || segment.Target != "main" || segment.EventID != 12 || segment.SegmentID != 34 {
		t.Errorf("segment train = %+v, want main/12/34", segment)
	}
	if got.Notifications[2].Train != nil || got.Notifications[3].Train != nil {
		t.Errorf("notifications without metadata have train = %+v, %+v, want nil", got.Notifications[2].Train, got.Notifications[3].Train)
	}

	targetJSON, err := json.Marshal(got.Notifications[0])
	if err != nil {
		t.Fatalf("marshal target: %v", err)
	}
	if !bytes.Contains(targetJSON, []byte(`"train":{"target":"main","event_id":12}`)) {
		t.Errorf("target JSON = %s, want train without segment_id", targetJSON)
	}
	if bytes.Contains(targetJSON, []byte("segment_id")) {
		t.Errorf("target JSON = %s, must omit segment_id", targetJSON)
	}
	segmentJSON, err := json.Marshal(got.Notifications[1])
	if err != nil {
		t.Fatalf("marshal segment: %v", err)
	}
	if !bytes.Contains(segmentJSON, []byte(`"train":{"target":"main","event_id":12,"segment_id":34}`)) {
		t.Errorf("segment JSON = %s, want train with segment_id", segmentJSON)
	}
	for _, i := range []int{2, 3} {
		raw, marshalErr := json.Marshal(got.Notifications[i])
		if marshalErr != nil {
			t.Fatalf("marshal notification %d: %v", i+1, marshalErr)
		}
		if bytes.Contains(raw, []byte(`"train"`)) {
			t.Errorf("notification %d JSON = %s, must omit train", i+1, raw)
		}
	}
}

// TestDelayedFieldProjection checks that delayed appears only when stored data
// contains delayed:true.
func TestDelayedFieldProjection(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	notice := func(text string) Notice {
		return Notice{Event: recipients.EventUnitLanded, Text: text, Recipients: []session.SessionID{7}}
	}
	f.publishMeta(t, notice("delayed"), storedMetadata{Delayed: true})
	f.publishMeta(t, notice("plain"), storedMetadata{})
	f.publishMeta(t, notice("train delayed"), storedMetadata{
		Train:   &storedTrainMetadata{Target: "main", EventID: 12},
		Delayed: true,
	})
	f.insertRaw(t, recipients.EventUnitLanded, "legacy", `{"project":"example/app"}`, 7)

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if len(got.Notifications) != 4 {
		t.Fatalf("got %d notifications, want 4", len(got.Notifications))
	}
	if !got.Notifications[0].Delayed {
		t.Error("delayed notification Delayed = false, want true")
	}
	if got.Notifications[1].Delayed || got.Notifications[3].Delayed {
		t.Errorf("non-delayed flags = (%v, %v), want false", got.Notifications[1].Delayed, got.Notifications[3].Delayed)
	}
	if !got.Notifications[2].Delayed {
		t.Error("train delayed notification Delayed = false, want true")
	}
	delayedJSON, err := json.Marshal(got.Notifications[0])
	if err != nil {
		t.Fatalf("marshal delayed: %v", err)
	}
	if !bytes.HasSuffix(delayedJSON, []byte(`,"delayed":true}`)) {
		t.Errorf("delayed JSON = %s, want trailing delayed:true", delayedJSON)
	}
	combinedJSON, err := json.Marshal(got.Notifications[2])
	if err != nil {
		t.Fatalf("marshal combined: %v", err)
	}
	if !bytes.HasSuffix(combinedJSON, []byte(`,"train":{"target":"main","event_id":12},"delayed":true}`)) {
		t.Errorf("combined JSON = %s, want train then delayed", combinedJSON)
	}
	for _, i := range []int{1, 3} {
		raw, marshalErr := json.Marshal(got.Notifications[i])
		if marshalErr != nil {
			t.Fatalf("marshal notification %d: %v", i+1, marshalErr)
		}
		if bytes.Contains(raw, []byte(`"delayed"`)) {
			t.Errorf("notification %d JSON = %s, must omit delayed", i+1, raw)
		}
	}
	var stored []struct {
		Text string `gorm:"column:text"`
		Data string `gorm:"column:data"`
	}
	if err := f.db.Raw(`SELECT text, data FROM notifications ORDER BY number`).Scan(&stored).Error; err != nil {
		t.Fatalf("read stored rows: %v", err)
	}
	if stored[0].Text != "delayed" || stored[0].Data != `{"delayed":true}` {
		t.Errorf("delayed stored row = (%q, %q), want unchanged body and data", stored[0].Text, stored[0].Data)
	}
	if stored[2].Data != `{"train":{"target":"main","event_id":12},"delayed":true}` {
		t.Errorf("combined stored data = %q", stored[2].Data)
	}
}

// TestHandOverFieldProjection checks that handed_over appears only when stored
// data contains it, with the original recipient resolved to its current name
// in the same Names call as the recipients.
func TestHandOverFieldProjection(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{3: "architect-a", 7: "architect-b"})
	f.publishMeta(t, Notice{Event: recipients.EventUnitLanded, Text: "handed", Recipients: []session.SessionID{7}},
		storedMetadata{Delayed: true, HandedOver: &storedHandedOver{Session: 3, Number: 5}})
	f.publishMeta(t, Notice{Event: recipients.EventUnitLanded, Text: "plain", Recipients: []session.SessionID{7}}, storedMetadata{})

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if len(got.Notifications) != 2 {
		t.Fatalf("got %d notifications, want 2", len(got.Notifications))
	}
	if handedOver := got.Notifications[0].HandedOver; handedOver == nil || handedOver.From != "architect-a" || handedOver.Number != 5 {
		t.Errorf("handed_over = %+v, want architect-a/5", handedOver)
	}
	if got.Notifications[1].HandedOver != nil {
		t.Errorf("plain notification handed_over = %+v, want nil", got.Notifications[1].HandedOver)
	}
	if calls := f.session.namesCallCount(); calls != 1 {
		t.Errorf("Names calls = %d, want 1", calls)
	}
	if want := []session.SessionID{3, 7}; !slices.Equal(f.session.lastNamesIDs(), want) {
		t.Errorf("Names ids = %v, want %v", f.session.lastNamesIDs(), want)
	}
	handedJSON, err := json.Marshal(got.Notifications[0])
	if err != nil {
		t.Fatalf("marshal handed-over notification: %v", err)
	}
	if !bytes.HasSuffix(handedJSON, []byte(`,"delayed":true,"handed_over":{"from":"architect-a","number":5}}`)) {
		t.Errorf("handed-over JSON = %s, want trailing delayed then handed_over", handedJSON)
	}
	plainJSON, err := json.Marshal(got.Notifications[1])
	if err != nil {
		t.Fatalf("marshal plain notification: %v", err)
	}
	if bytes.Contains(plainJSON, []byte(`"handed_over"`)) {
		t.Errorf("plain JSON = %s, must omit handed_over", plainJSON)
	}
	var stored string
	if err := f.db.Raw(`SELECT data FROM notifications WHERE number = 1`).Scan(&stored).Error; err != nil {
		t.Fatalf("read stored data: %v", err)
	}
	if want := `{"delayed":true,"handed_over":{"session":3,"number":5}}`; stored != want {
		t.Errorf("stored data = %s, want %s", stored, want)
	}

	f.session.setNames(map[session.SessionID]string{7: "architect-b"})
	if _, err := f.read(t, 7, 0); err == nil {
		t.Error("readPage succeeded without a name for the original recipient, want error")
	} else if problem := apperr.Problem(err); problem.Type != "urn:devflow:internal" {
		t.Errorf("problem type = %q, want urn:devflow:internal", problem.Type)
	}
}
