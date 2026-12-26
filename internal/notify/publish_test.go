package notify

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type publishFixture struct {
	db       *gorm.DB
	clock    *testclock.Clock
	ledger   *fakeLedger
	external *fakeExternal
	session  *fakeSession
	svc      *module
	assembly *notifyAssembly
}

func newPublishFixture(t *testing.T, extra ...core.Module) *publishFixture {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour}, extra...)
	handle := assembly.DB
	led := &fakeLedger{}
	ext := &fakeExternal{}
	sess := &fakeSession{}
	f := &publishFixture{db: handle, clock: clk, ledger: led, external: ext, session: sess, assembly: assembly}
	f.svc = &module{
		clock:            clk,
		db:               handle,
		ledger:           led,
		external:         ext,
		session:          sess,
		changelogLog:     assembly.Log,
		changelogStarter: assembly.Starter,
	}
	return f
}

func (f *publishFixture) publish(t *testing.T, notice Notice) (int64, error) {
	t.Helper()
	number, _, err := f.publishTx(t, notice)
	return number, err
}

func (f *publishFixture) publishTx(t *testing.T, notice Notice) (int64, *gorm.DB, error) {
	t.Helper()
	var number int64
	var tx *gorm.DB
	err := dbtx.Write(t.Context(), f.db, func(handle *gorm.DB) error {
		tx = handle
		var publishErr error
		number, publishErr = f.svc.Publish(handle, notice)
		return publishErr
	})
	return number, tx, err
}

func (f *publishFixture) publishAnyway(t *testing.T, notice Notice) (int64, error) {
	t.Helper()
	var number int64
	var publishErr error
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		number, publishErr = f.svc.Publish(tx, notice)
		return nil
	}); err != nil {
		t.Fatalf("commit transaction: %v", err)
	}
	return number, publishErr
}

type storedNoticeRow struct {
	Number    int64     `gorm:"column:number"`
	ProjectID int64     `gorm:"column:project_id"`
	ItemID    int64     `gorm:"column:item_id"`
	Event     string    `gorm:"column:event"`
	At        time.Time `gorm:"column:at"`
	Text      string    `gorm:"column:text"`
	Data      string    `gorm:"column:data"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func (f *publishFixture) noticeRow(t *testing.T, number int64) storedNoticeRow {
	t.Helper()
	var row storedNoticeRow
	if err := f.db.Raw(
		"SELECT number, project_id, item_id, event, at, text, data, created_at FROM notifications WHERE number = ?",
		number,
	).Scan(&row).Error; err != nil {
		t.Fatalf("read notification %d: %v", number, err)
	}
	return row
}

func (f *publishFixture) recipientIDs(t *testing.T, number int64) []session.SessionID {
	t.Helper()
	var rows []struct {
		SessionID int64 `gorm:"column:session_id"`
	}
	if err := f.db.Raw(
		"SELECT session_id FROM notification_recipients WHERE number = ? ORDER BY session_id",
		number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read recipients of notification %d: %v", number, err)
	}
	out := make([]session.SessionID, len(rows))
	for i, row := range rows {
		out[i] = session.SessionID(row.SessionID)
	}
	return out
}

// TestPublishRecipients checks recipient cleanup, empty lists, increasing numbers
// and separate recipient lists.
func TestPublishRecipients(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	before := dbtest.Dump(t, f.db)

	for _, ids := range [][]session.SessionID{nil, {0, 0}} {
		number, err := f.publish(t, Notice{
			Event:      recipients.EventDependencyMet,
			Text:       "no recipients",
			Recipients: ids,
		})
		if err != nil {
			t.Fatalf("Publish with empty recipients: %v", err)
		}
		if number != 0 {
			t.Errorf("Publish with empty recipients returned %d, want 0", number)
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("Publish with empty recipients changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	}

	first, err := f.publish(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "first",
		Recipients: []session.SessionID{0, 7, 7, 3, 0, 7},
	})
	if err != nil {
		t.Fatalf("Publish first notice: %v", err)
	}
	if first != 1 {
		t.Fatalf("first notification number = %d, want 1", first)
	}
	if got, want := f.recipientIDs(t, first), []session.SessionID{3, 7}; !slices.Equal(got, want) {
		t.Errorf("first recipients = %v, want %v", got, want)
	}

	second, err := f.publish(t, Notice{
		Event:      recipients.EventUnitLanded,
		Text:       "second",
		Recipients: []session.SessionID{8, 8},
	})
	if err != nil {
		t.Fatalf("Publish second notice: %v", err)
	}
	if second != 2 {
		t.Fatalf("second notification number = %d, want 2", second)
	}
	if got, want := f.recipientIDs(t, first), []session.SessionID{3, 7}; !slices.Equal(got, want) {
		t.Errorf("first recipients after second publish = %v, want %v", got, want)
	}
	if got, want := f.recipientIDs(t, second), []session.SessionID{8}; !slices.Equal(got, want) {
		t.Errorf("second recipients = %v, want %v", got, want)
	}
}

// TestPublishRedirectsRetiredRecipients checks that recipients whose records were retired are
// replaced by the sessions now responsible for their work before the notification is stored.
func TestPublishRedirectsRetiredRecipients(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		current    map[session.SessionID]session.SessionID
		recipients []session.SessionID
		want       []session.SessionID
		data       string
	}{
		{
			name:       "handed over",
			current:    map[session.SessionID]session.SessionID{7: 9},
			recipients: []session.SessionID{7, 3},
			want:       []session.SessionID{3, 9},
			data:       `{"recipients":[3,9]}`,
		},
		{
			name:       "handed over to another recipient",
			current:    map[session.SessionID]session.SessionID{7: 9},
			recipients: []session.SessionID{9, 7},
			want:       []session.SessionID{9},
			data:       `{"recipients":[9]}`,
		},
		{
			name:       "handed over twice",
			current:    map[session.SessionID]session.SessionID{7: 11, 9: 11},
			recipients: []session.SessionID{7, 9, 3},
			want:       []session.SessionID{3, 11},
			data:       `{"recipients":[3,11]}`,
		},
		{
			name:       "retired without a hand-over",
			current:    map[session.SessionID]session.SessionID{7: 0},
			recipients: []session.SessionID{7, 3},
			want:       []session.SessionID{3},
			data:       `{"recipients":[3]}`,
		},
		{
			name:       "none retired",
			recipients: []session.SessionID{0, 7, 7, 3},
			want:       []session.SessionID{3, 7},
			data:       `{"recipients":[3,7]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPublishFixture(t)
			for id, current := range tc.current {
				f.session.setCurrent(id, current)
			}
			number, tx, err := f.publishTx(t, Notice{
				Event:      recipients.EventDependencyMet,
				Text:       tc.name,
				Recipients: tc.recipients,
			})
			if err != nil {
				t.Fatalf("Publish: %v", err)
			}
			if number != 1 {
				t.Fatalf("Publish returned %d, want 1", number)
			}
			if got := f.session.lastCurrentOfHandle(); got != tx {
				t.Errorf("CurrentOf ran on handle %p, want the publishing transaction %p", got, tx)
			}
			if got := f.recipientIDs(t, number); !slices.Equal(got, tc.want) {
				t.Errorf("stored recipients = %v, want %v", got, tc.want)
			}
			entries := streamEntries(t, f.assembly.Log, f.db)
			if len(entries) != 1 || string(entries[0].Data) != tc.data {
				t.Errorf("stream entries = %+v, want one entry with data %s", entries, tc.data)
			}
		})
	}
}

// TestPublishOnlyRetiredRecipients checks that a notice whose recipients were all retired without a
// hand-over is not stored.
func TestPublishOnlyRetiredRecipients(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.session.setCurrent(7, 0)
	f.session.setCurrent(9, 0)
	before := dbtest.Dump(t, f.db)
	number, err := f.publish(t, Notice{
		Event:      recipients.EventPendingResolved,
		Text:       "retired recipients",
		Recipients: []session.SessionID{7, 9},
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if number != 0 {
		t.Errorf("Publish returned %d, want 0", number)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("Publish to retired recipients changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if entries := streamEntries(t, f.assembly.Log, f.db); len(entries) != 0 {
		t.Errorf("stream entries = %+v, want none", entries)
	}
}

// TestPublishCurrentOfError checks that an error from looking up the responsible sessions is
// returned without saving anything.
func TestPublishCurrentOfError(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	sentinel := errors.New("current of failed")
	f.session.setCurrentErr(sentinel)
	before := dbtest.Dump(t, f.db)
	number, err := f.publishAnyway(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "x",
		Recipients: []session.SessionID{7},
	})
	if !errors.Is(err, sentinel) {
		t.Errorf("Publish error = %v, want %v", err, sentinel)
	}
	if number != 0 {
		t.Errorf("number = %d, want 0", number)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("failed CurrentOf changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestPublishSnapshot checks stored item and project details and that later
// changes to the item or project do not alter an already stored notification.
func TestPublishSnapshot(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	f.ledger.putItem(ledger.Item{
		ID:      12,
		Project: 2,
		Kind:    ledger.KindUnit,
		Title:   "Use default on truncation",
		Issue:   41,
		Status:  ledger.EventLanded,
	})
	at := time.Date(2026, 12, 16, 15, 2, 10, 0, time.FixedZone("CST", 8*3600))
	number, tx, err := f.publishTx(t, Notice{
		Project:    2,
		Item:       12,
		Event:      recipients.EventUnitLanded,
		Text:       "Unit 12 landed",
		Recipients: []session.SessionID{7, 8},
		At:         at,
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got := f.ledger.lastGetHandle(); got == nil || got.Statement == nil || tx == nil || tx.Statement == nil || got.Statement.ConnPool != tx.Statement.ConnPool {
		t.Error("ledger.Get did not receive the caller's transaction")
	}
	if got := f.external.lastGetHandle(); got == nil || got.Statement == nil || tx == nil || tx.Statement == nil || got.Statement.ConnPool != tx.Statement.ConnPool {
		t.Error("external.Get did not receive the caller's transaction")
	}
	row := f.noticeRow(t, number)
	if row.Number != 1 || row.ProjectID != 2 || row.ItemID != 12 || row.Event != recipients.EventUnitLanded {
		t.Errorf("stored row = %+v", row)
	}
	if row.Text != "Unit 12 landed" {
		t.Errorf("stored text = %q", row.Text)
	}
	wantData := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"}}`
	if row.Data != wantData {
		t.Errorf("stored data = %s, want %s", row.Data, wantData)
	}
	if !row.At.Equal(at.UTC()) {
		t.Errorf("stored at = %v, want %v", row.At, at.UTC())
	}
	if !row.CreatedAt.Equal(f.clock.Now()) {
		t.Errorf("stored created_at = %v, want %v", row.CreatedAt, f.clock.Now())
	}

	f.external.putProject(external.Project{ID: 2, Name: "example/renamed"})
	f.ledger.putItem(ledger.Item{
		ID:      12,
		Project: 2,
		Kind:    ledger.KindUnit,
		Title:   "New title",
		Issue:   41,
		Status:  ledger.EventWithdrawn,
	})
	if again := f.noticeRow(t, number); again.Data != wantData {
		t.Errorf("stored data after item and project changes = %s, want %s", again.Data, wantData)
	}

	second, err := f.publish(t, Notice{
		Project:    2,
		Item:       12,
		Event:      recipients.EventUnitEnded,
		Text:       "Unit 12 withdrawn",
		Recipients: []session.SessionID{8},
	})
	if err != nil {
		t.Fatalf("Publish second notice: %v", err)
	}
	row2 := f.noticeRow(t, second)
	wantData2 := `{"project":"example/renamed","item":{"kind":"unit","title":"New title","issue":"example/renamed#41","status":"Withdrawn"}}`
	if row2.Data != wantData2 {
		t.Errorf("second stored data = %s, want %s", row2.Data, wantData2)
	}
}

// TestPublishNoProjectOrItem checks notices that carry no item or no project.
func TestPublishNoProjectOrItem(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	number, err := f.publish(t, Notice{
		Event:      recipients.EventAnomaly,
		Text:       "anomaly found",
		Data:       json.RawMessage(`{"anomalies":[7,9]}`),
		Recipients: []session.SessionID{5},
	})
	if err != nil {
		t.Fatalf("Publish anomaly: %v", err)
	}
	row := f.noticeRow(t, number)
	if row.ProjectID != 0 || row.ItemID != 0 {
		t.Errorf("project_id, item_id = %d, %d, want 0, 0", row.ProjectID, row.ItemID)
	}
	if want := `{"anomalies":[7,9]}`; row.Data != want {
		t.Errorf("anomaly data = %s, want %s", row.Data, want)
	}

	f.external.putProject(external.Project{ID: 4, Name: "example/app"})
	second, err := f.publish(t, Notice{
		Project:    4,
		Event:      recipients.EventDependencyMet,
		Text:       "project only",
		Recipients: []session.SessionID{5},
	})
	if err != nil {
		t.Fatalf("Publish project without item: %v", err)
	}
	row2 := f.noticeRow(t, second)
	if row2.ProjectID != 4 || row2.ItemID != 0 {
		t.Errorf("project_id, item_id = %d, %d, want 4, 0", row2.ProjectID, row2.ItemID)
	}
	if want := `{"project":"example/app"}`; row2.Data != want {
		t.Errorf("project data = %s, want %s", row2.Data, want)
	}
}

// TestPublishTimes checks zero At, UTC storage and the separate created_at time.
func TestPublishTimes(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	start := f.clock.Now()
	first, err := f.publish(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "zero time",
		Recipients: []session.SessionID{1},
	})
	if err != nil {
		t.Fatalf("Publish first: %v", err)
	}
	row := f.noticeRow(t, first)
	if !row.At.Equal(start) {
		t.Errorf("stored at = %v, want %v", row.At, start)
	}
	if !row.CreatedAt.Equal(start) {
		t.Errorf("stored created_at = %v, want %v", row.CreatedAt, start)
	}

	f.clock.Advance(3 * time.Hour)
	at := time.Date(2026, 12, 1, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	second, err := f.publish(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "specified time",
		Recipients: []session.SessionID{1},
		At:         at,
	})
	if err != nil {
		t.Fatalf("Publish second: %v", err)
	}
	row2 := f.noticeRow(t, second)
	if !row2.At.Equal(at.UTC()) {
		t.Errorf("stored at = %v, want %v", row2.At, at.UTC())
	}
	if !row2.CreatedAt.Equal(start.Add(3 * time.Hour)) {
		t.Errorf("stored created_at = %v, want %v", row2.CreatedAt, start.Add(3*time.Hour))
	}
	var raw struct {
		AtText string `gorm:"column:at_text"`
	}
	if err := f.db.Raw("SELECT CAST(at AS TEXT) AS at_text FROM notifications WHERE number = ?", second).Scan(&raw).Error; err != nil {
		t.Fatalf("read stored at text: %v", err)
	}
	if !strings.HasPrefix(raw.AtText, "2026-12-01 00:30:00") || !strings.HasSuffix(raw.AtText, "+00:00") {
		t.Errorf("stored at text = %q, want UTC wall time with offset +00:00", raw.AtText)
	}
}

// TestPublishAcceptsEveryEvent checks that Publish accepts each event in package
// recipients and assigns an increasing number.
func TestPublishAcceptsEveryEvent(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	events := []string{
		recipients.EventDependencyMet,
		recipients.EventDependencyUnmet,
		recipients.EventUnitLanded,
		recipients.EventTaskUnitsEnded,
		recipients.EventUnitEnded,
		recipients.EventIssueComment,
		recipients.EventIssueCommentsBefore,
		recipients.EventPendingResolved,
		recipients.EventTargetCIFailed,
		recipients.EventTargetCIRecovered,
		recipients.EventWaitLoadStarted,
		recipients.EventSubmitWindowGranted,
		recipients.EventAnomaly,
	}
	for i, event := range events {
		t.Run(event, func(t *testing.T) {
			notice := Notice{
				Event:      event,
				Text:       "event " + event,
				Recipients: []session.SessionID{7},
			}
			if event == recipients.EventAnomaly {
				notice.Data = json.RawMessage(`{"anomalies":[1]}`)
			}
			number, err := f.publish(t, notice)
			if err != nil {
				t.Fatalf("Publish(%s): %v", event, err)
			}
			if number != int64(i+1) {
				t.Errorf("Publish(%s) returned number %d, want %d", event, number, i+1)
			}
		})
	}
}

// TestPublishProgrammingErrors checks that programming errors are plain errors
// and leave the database unchanged, even when the caller commits the transaction.
func TestPublishProgrammingErrors(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	f.ledger.putItem(ledger.Item{ID: 12, Project: 2, Kind: ledger.KindUnit, Title: "unit", Status: ledger.EventLanded})
	before := dbtest.Dump(t, f.db)
	cases := []struct {
		name   string
		notice Notice
	}{
		{
			name:   "unknown event",
			notice: Notice{Event: "unknown", Text: "x", Recipients: []session.SessionID{7}},
		},
		{
			name:   "unknown event with empty recipients",
			notice: Notice{Event: "", Text: "x"},
		},
		{
			name:   "item project mismatch",
			notice: Notice{Project: 3, Item: 12, Event: recipients.EventUnitLanded, Text: "x", Recipients: []session.SessionID{7}},
		},
		{
			name:   "item project mismatch with empty recipients",
			notice: Notice{Project: 0, Item: 12, Event: recipients.EventUnitLanded, Text: "x"},
		},
		{
			name:   "anomaly without data",
			notice: Notice{Event: recipients.EventAnomaly, Text: "x", Recipients: []session.SessionID{7}},
		},
		{
			name:   "anomaly malformed json",
			notice: Notice{Event: recipients.EventAnomaly, Text: "x", Data: json.RawMessage(`{`), Recipients: []session.SessionID{7}},
		},
		{
			name:   "anomaly empty list",
			notice: Notice{Event: recipients.EventAnomaly, Text: "x", Data: json.RawMessage(`{"anomalies":[]}`), Recipients: []session.SessionID{7}},
		},
		{
			name:   "anomaly unknown field",
			notice: Notice{Event: recipients.EventAnomaly, Text: "x", Data: json.RawMessage(`{"anomalies":[1],"extra":true}`), Recipients: []session.SessionID{7}},
		},
		{
			name:   "anomaly non-positive id",
			notice: Notice{Event: recipients.EventAnomaly, Text: "x", Data: json.RawMessage(`{"anomalies":[0]}`), Recipients: []session.SessionID{7}},
		},
		{
			name:   "anomaly with empty recipients",
			notice: Notice{Event: recipients.EventAnomaly, Text: "x", Data: json.RawMessage(`{"anomalies":[]}`)},
		},
		{
			name:   "other event with data",
			notice: Notice{Event: recipients.EventDependencyMet, Text: "x", Data: json.RawMessage(`{"anomalies":[1]}`), Recipients: []session.SessionID{7}},
		},
		{
			name:   "other event with data and empty recipients",
			notice: Notice{Event: recipients.EventDependencyMet, Text: "x", Data: json.RawMessage(`1`)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			number, err := f.publishAnyway(t, tc.notice)
			if err == nil {
				t.Fatal("Publish succeeded, want an error")
			}
			if number != 0 {
				t.Errorf("Publish returned number %d, want 0", number)
			}
			if _, ok := apperr.CodeOf(err); ok {
				t.Errorf("error %v is an apperr, want a plain error", err)
			}
			if after := dbtest.Dump(t, f.db); after != before {
				t.Errorf("Publish changed the database on error:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}

	number, err := f.publish(t, Notice{
		Project:    2,
		Item:       12,
		Event:      recipients.EventUnitLanded,
		Text:       "valid",
		Recipients: []session.SessionID{7},
	})
	if err != nil {
		t.Fatalf("Publish valid notice after errors: %v", err)
	}
	if number != 1 {
		t.Errorf("valid notification number = %d, want 1", number)
	}
}

// TestPublishLookupErrors checks that lower-layer lookup errors are returned
// without saving anything.
func TestPublishLookupErrors(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	sentinel := errors.New("lookup failed")
	before := dbtest.Dump(t, f.db)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	f.ledger.setGetErr(sentinel)
	number, err := f.publishAnyway(t, Notice{
		Project:    2,
		Item:       12,
		Event:      recipients.EventUnitLanded,
		Text:       "x",
		Recipients: []session.SessionID{7},
	})
	if !errors.Is(err, sentinel) {
		t.Errorf("item lookup error = %v, want %v", err, sentinel)
	}
	if number != 0 {
		t.Errorf("number = %d, want 0", number)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("failed item lookup changed the database")
	}

	f.ledger.setGetErr(nil)
	f.ledger.putItem(ledger.Item{ID: 12, Project: 2, Kind: ledger.KindUnit, Title: "unit", Status: ledger.EventLanded})
	f.external.setGetErr(sentinel)
	number, err = f.publishAnyway(t, Notice{
		Project:    2,
		Item:       12,
		Event:      recipients.EventUnitLanded,
		Text:       "x",
		Recipients: []session.SessionID{7},
	})
	if !errors.Is(err, sentinel) {
		t.Errorf("project lookup error = %v, want %v", err, sentinel)
	}
	if number != 0 {
		t.Errorf("number = %d, want 0", number)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("failed project lookup changed the database")
	}
}

// TestPublishRollback checks that Publish leaves nothing when the caller rolls
// the transaction back.
func TestPublishRollback(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	before := dbtest.Dump(t, f.db)
	rollback := errors.New("caller rolled back")
	var number int64
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var publishErr error
		number, publishErr = f.svc.Publish(tx, Notice{
			Project:    2,
			Event:      recipients.EventDependencyMet,
			Text:       "rollback",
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
		t.Errorf("Publish returned %d inside the transaction, want 1", number)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("rollback left data behind:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	next, err := f.publish(t, Notice{
		Project:    2,
		Event:      recipients.EventDependencyMet,
		Text:       "retry",
		Recipients: []session.SessionID{7},
	})
	if err != nil {
		t.Fatalf("Publish after rollback: %v", err)
	}
	if next != 1 {
		t.Errorf("notification number after rollback = %d, want 1", next)
	}
}

// TestPublishTruncatesText checks that Publish stores the truncated form of a
// long body.
func TestPublishTruncatesText(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	lines := make([]string, 9)
	for i := range lines {
		lines[i] = strings.Repeat("a", 1000)
	}
	text := strings.Join(lines, "\n")
	number, err := f.publish(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       text,
		Recipients: []session.SessionID{5},
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	row := f.noticeRow(t, number)
	if row.Text != truncateText(text) {
		t.Errorf("stored text differs from truncateText")
	}
	if len(row.Text) > maxTextBytes {
		t.Errorf("stored text is %d bytes, want at most %d", len(row.Text), maxTextBytes)
	}
	if !strings.HasSuffix(row.Text, "1 more line omitted") {
		t.Errorf("stored text does not end with the omission line: %q", row.Text[max(0, len(row.Text)-40):])
	}
}

// TestPublishFaultInjection checks that failing any write of a notification
// rolls back the whole save and a retry succeeds.
func TestPublishFaultInjection(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	plugin := core.Module{
		Name:      "publish-write-fault",
		Resources: []any{fault.Plugin()},
	}
	f := newPublishFixture(t, plugin)
	notice := Notice{
		Event:      recipients.EventAnomaly,
		Text:       "found three anomalies",
		Data:       json.RawMessage(`{"anomalies":[1,2,3]}`),
		Recipients: []session.SessionID{4, 5, 6},
	}
	dbtest.FailEachWrite(t, f.db, fault, func() error {
		return dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			_, err := f.svc.Publish(tx, notice)
			return err
		})
	})
	if got := notificationNumbers(t, f.db); !slices.Equal(got, []int64{1}) {
		t.Errorf("notification numbers after retry = %v, want [1]", got)
	}
	if got, want := f.recipientIDs(t, 1), []session.SessionID{4, 5, 6}; !slices.Equal(got, want) {
		t.Errorf("recipients after retry = %v, want %v", got, want)
	}
}

// TestPublishWithMetadata checks delayed metadata is stored only through the
// internal helper while public Publish keeps the existing JSON bytes.
func TestPublishWithMetadata(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	f.ledger.putItem(ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit, Title: "Use default on truncation",
		Issue: 41, Status: ledger.EventLanded,
	})
	notice := Notice{
		Project:    2,
		Item:       12,
		Event:      recipients.EventUnitLanded,
		Text:       "delayed notice",
		Recipients: []session.SessionID{7},
	}
	var delayedNumber int64
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		delayedNumber, err = f.svc.publishWithMetadata(tx, notice, storedMetadata{Delayed: true})
		return err
	}); err != nil {
		t.Fatalf("publishWithMetadata: %v", err)
	}
	wantDelayed := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"},"delayed":true}`
	if row := f.noticeRow(t, delayedNumber); row.Data != wantDelayed {
		t.Errorf("delayed stored data = %s, want %s", row.Data, wantDelayed)
	}

	normalNumber, err := f.publish(t, notice)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	wantNormal := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"}}`
	if row := f.noticeRow(t, normalNumber); row.Data != wantNormal {
		t.Errorf("public Publish stored data = %s, want %s", row.Data, wantNormal)
	}
}

// TestIssueCommentsBeforePublish checks the new summary event is accepted with
// empty data, rejects non-empty data like other non-anomaly events, and saves
// nothing when it has no recipients.
func TestIssueCommentsBeforePublish(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	f.ledger.putItem(ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit, Title: "Use default on truncation",
		Issue: 41, Status: ledger.EventLanded,
	})
	at := time.Date(2026, 12, 17, 13, 30, 0, 0, time.UTC)
	number, err := f.publish(t, Notice{
		Project:    2,
		Item:       12,
		Event:      recipients.EventIssueCommentsBefore,
		Text:       "Unit 12 (example/app#41 Use default on truncation) has earlier issue comments\n2 comments, latest at 2026-12-16T14:20:00+08:00",
		Recipients: []session.SessionID{7},
		At:         at,
	})
	if err != nil {
		t.Fatalf("Publish(issue-comments-before): %v", err)
	}
	if number != 1 {
		t.Fatalf("Publish returned number %d, want 1", number)
	}
	row := f.noticeRow(t, number)
	if row.Event != recipients.EventIssueCommentsBefore {
		t.Errorf("event = %q, want %q", row.Event, recipients.EventIssueCommentsBefore)
	}
	wantData := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"}}`
	if row.Data != wantData {
		t.Errorf("stored data = %s, want %s", row.Data, wantData)
	}
	if !row.At.Equal(at) {
		t.Errorf("stored at = %v, want %v", row.At, at)
	}

	empty, err := f.publish(t, Notice{
		Project: 2, Item: 12, Event: recipients.EventIssueCommentsBefore,
		Text: "no recipients", At: at,
	})
	if err != nil {
		t.Fatalf("Publish without recipients: %v", err)
	}
	if empty != 0 {
		t.Errorf("Publish without recipients returned number %d, want 0", empty)
	}

	before := dbtest.Dump(t, f.db)
	bad, err := f.publishAnyway(t, Notice{
		Project: 2, Item: 12, Event: recipients.EventIssueCommentsBefore,
		Text: "with data", Data: json.RawMessage(`{"delayed":true}`),
		Recipients: []session.SessionID{7},
	})
	if err == nil {
		t.Fatal("Publish(issue-comments-before) with data succeeded, want error")
	}
	if bad != 0 {
		t.Errorf("rejected Publish returned number %d, want 0", bad)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("rejected summary changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestPublishAcceptsTrainNotifications checks the eleven train event names are
// accepted by public Publish without writing train metadata and unknown events
// are still rejected.
func TestPublishAcceptsTrainNotifications(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	events := []string{
		recipients.EventSegmentFailed,
		recipients.EventSegmentVoided,
		recipients.EventSegmentBlocked,
		recipients.EventTargetBreakageOpened,
		recipients.EventTargetBreakageClosed,
		recipients.EventTargetPaused,
		recipients.EventTargetResumed,
		recipients.EventTargetChangedExternally,
		recipients.EventTargetMissing,
		recipients.EventTargetCapacityAvailable,
		recipients.EventSubmitWindowGranted,
	}
	for i, event := range events {
		if !validNotificationEvent(event) {
			t.Errorf("validNotificationEvent(%q) = false, want true", event)
		}
		number, err := f.publish(t, Notice{
			Project:    2,
			Event:      event,
			Text:       "event " + event,
			Recipients: []session.SessionID{7},
		})
		if err != nil {
			t.Fatalf("Publish(%s): %v", event, err)
		}
		if number != int64(i+1) {
			t.Errorf("Publish(%s) returned number %d, want %d", event, number, i+1)
		}
		row := f.noticeRow(t, number)
		if row.Event != event {
			t.Errorf("stored event = %q, want %q", row.Event, event)
		}
		if want := `{"project":"example/app"}`; row.Data != want {
			t.Errorf("public Publish data = %s, want %s without train metadata", row.Data, want)
		}
	}

	if validNotificationEvent("segment_unknown") {
		t.Error("validNotificationEvent(segment_unknown) = true, want false")
	}
	before := dbtest.Dump(t, f.db)
	number, err := f.publishAnyway(t, Notice{
		Event:      "segment_unknown",
		Text:       "unknown",
		Recipients: []session.SessionID{7},
	})
	if err == nil {
		t.Fatal("Publish(segment_unknown) succeeded, want an error")
	}
	if number != 0 {
		t.Errorf("Publish(segment_unknown) returned number %d, want 0", number)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("unknown event changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestPublishTrainRejectsDataMetadata checks public Publish still rejects Data
// on train events, including attempts to pass train or delayed metadata.
func TestPublishTrainRejectsDataMetadata(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.external.putProject(external.Project{ID: 2, Name: "example/app"})
	events := []string{
		recipients.EventSegmentFailed,
		recipients.EventSegmentVoided,
		recipients.EventSegmentBlocked,
		recipients.EventTargetBreakageOpened,
		recipients.EventTargetBreakageClosed,
		recipients.EventTargetPaused,
		recipients.EventTargetResumed,
		recipients.EventTargetChangedExternally,
		recipients.EventTargetMissing,
		recipients.EventTargetCapacityAvailable,
	}
	payloads := []json.RawMessage{
		json.RawMessage(`{"train":{"target":"main","event_id":1}}`),
		json.RawMessage(`{"delayed":true}`),
	}
	before := dbtest.Dump(t, f.db)
	for _, event := range events {
		for _, data := range payloads {
			number, err := f.publishAnyway(t, Notice{
				Project:    2,
				Event:      event,
				Text:       "with data",
				Data:       data,
				Recipients: []session.SessionID{7},
			})
			if err == nil {
				t.Errorf("Publish(%s) with data %s succeeded, want an error", event, data)
			}
			if number != 0 {
				t.Errorf("Publish(%s) with data returned number %d, want 0", event, number)
			}
			if _, ok := apperr.CodeOf(err); ok {
				t.Errorf("Publish(%s) error %v is an apperr, want a plain error", event, err)
			}
		}
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("rejected train data changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestPublishMetadataValidation checks malformed internal metadata is rejected
// before any notification is saved.
func TestPublishMetadataValidation(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	notice := Notice{Event: recipients.EventDependencyMet, Text: "x", Recipients: []session.SessionID{7}}
	cases := []struct {
		name string
		meta storedMetadata
	}{
		{name: "train without target", meta: storedMetadata{Train: &storedTrainMetadata{EventID: 1}}},
		{name: "train without event id", meta: storedMetadata{Train: &storedTrainMetadata{Target: "main"}}},
		{name: "train with negative segment", meta: storedMetadata{Train: &storedTrainMetadata{Target: "main", EventID: 1, SegmentID: -1}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := dbtest.Dump(t, f.db)
			err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
				_, err := f.svc.publishWithMetadata(tx, notice, tc.meta)
				return err
			})
			if err == nil {
				t.Fatal("publishWithMetadata returned nil error")
			}
			if after := dbtest.Dump(t, f.db); after != before {
				t.Errorf("rejected metadata changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}
