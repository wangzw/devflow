package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/config"
	cfgjson "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/core/coretest"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/mcp"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type eventsToolFixture struct {
	db       *gorm.DB
	clock    *testclock.Clock
	session  *fakeSession
	mod      *module
	peer     *fakePeers
	logs     *bytes.Buffer
	assembly *notifyAssembly
}

func newEventsToolFixture(t *testing.T) *eventsToolFixture {
	t.Helper()
	return newEventsToolFixtureWithBusyTimeout(t, 0)
}

func newEventsToolFixtureWithBusyTimeout(t *testing.T, busyTimeout time.Duration) *eventsToolFixture {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	assembly := openNotifyDBWithBusyTimeout(t, Options{Clock: clk, Retention: time.Hour}, busyTimeout)
	handle := assembly.DB
	deleteNotifyReadMarker(t, handle)
	sess := &fakeSession{}
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return &eventsToolFixture{
		db:       handle,
		clock:    clk,
		session:  sess,
		logs:     logs,
		assembly: assembly,
		mod: &module{
			clock:            clk,
			retention:        time.Hour,
			db:               handle,
			external:         &fakeExternal{},
			session:          sess,
			ledger:           &fakeLedger{},
			changelogLog:     assembly.Log,
			changelogStarter: assembly.Starter,
			logger:           logger,
		},
	}
}

func (f *eventsToolFixture) setCaller(id session.SessionID, name string) {
	f.session.setCaller(session.Caller{
		Session: session.Session{ID: id, Name: name},
		Key:     name,
	})
	f.session.putName(id, name)
}

func (f *eventsToolFixture) setCallerWithAddress(id session.SessionID, name, address string) {
	f.setCaller(id, name)
	f.session.setAddress(id, address)
}

// usePeers attaches an in-package fake peers service to the fixture's module.
func (f *eventsToolFixture) usePeers(registered bool) *fakePeers {
	peer := newFakePeers(f.clock)
	if registered {
		peer.SetRegistered(true)
	}
	f.peer = peer
	f.mod.peers = peer
	return peer
}

func (f *eventsToolFixture) invalidateAddress(id session.SessionID, address string) {
	f.mod.wakeAddresses().markAddressInvalid(id, address)
}

type eventsToolSeed struct {
	Event      string
	At         time.Time
	CreatedAt  time.Time
	Text       string
	Project    string
	Item       *storedItem
	ItemID     ledger.ItemID
	Anomalies  []int64
	Train      *storedTrainMetadata
	Delayed    bool
	Recipients []session.SessionID
}

func (f *eventsToolFixture) seed(t *testing.T, seed eventsToolSeed) int64 {
	t.Helper()
	event := seed.Event
	if event == "" {
		event = recipients.EventUnitLanded
	}
	at := seed.At
	if at.IsZero() {
		at = f.clock.Now()
	}
	createdAt := seed.CreatedAt
	if createdAt.IsZero() {
		createdAt = f.clock.Now()
	}
	text := seed.Text
	if text == "" {
		text = "notification body"
	}
	data, err := json.Marshal(storedData{
		Project:   seed.Project,
		Item:      seed.Item,
		Anomalies: seed.Anomalies,
		Train:     seed.Train,
		Delayed:   seed.Delayed,
	})
	if err != nil {
		t.Fatalf("marshal stored data: %v", err)
	}
	var number int64
	if err := f.db.Raw(
		`INSERT INTO notifications (project_id, item_id, event, at, text, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING number`,
		0, int64(seed.ItemID), event, at, text, string(data), createdAt,
	).Scan(&number).Error; err != nil {
		t.Fatalf("insert notification: %v", err)
	}
	for _, id := range seed.Recipients {
		if err := f.db.Exec(
			`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
			int64(id), number,
		).Error; err != nil {
			t.Fatalf("insert recipient %d for notification %d: %v", id, number, err)
		}
	}
	return number
}

func (f *eventsToolFixture) events(t *testing.T, after int64) notifyEventsOutput {
	t.Helper()
	out, err := f.mod.events(t.Context(), notifyEventsInput{After: afterPtr(after)})
	if err != nil {
		t.Fatalf("notify.events(after=%d): %v", after, err)
	}
	return out
}

func (f *eventsToolFixture) query(t *testing.T, in notifyEventsInput) notifyEventsOutput {
	t.Helper()
	out, err := f.mod.events(t.Context(), in)
	if err != nil {
		t.Fatalf("notify.events(%+v): %v", in, err)
	}
	return out
}

func eventsToolMarshal(t *testing.T, out notifyEventsOutput) []byte {
	t.Helper()
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal notify.events output: %v", err)
	}
	return body
}

func wokenPtr(value int64) *int64 { return &value }

func afterPtr(value int64) *int64 { return &value }

func eventsToolNumbers(out notifyEventsOutput) []int64 {
	numbers := make([]int64, len(out.Notifications))
	for i, notification := range out.Notifications {
		numbers[i] = notification.Number
	}
	return numbers
}

func eventsQueriedAt(t *testing.T, db *gorm.DB, id session.SessionID) (time.Time, bool) {
	t.Helper()
	reads, err := readNotifyReads(db)
	if err != nil {
		t.Fatalf("read notify_reads: %v", err)
	}
	at, ok := reads[id]
	return at, ok
}

func eventsReadCount(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Raw(`SELECT COUNT(*) FROM notify_reads`).Scan(&count).Error; err != nil {
		t.Fatalf("count notify_reads: %v", err)
	}
	return count
}

type eventsNotificationRow struct {
	Number    int64     `gorm:"column:number"`
	ProjectID int64     `gorm:"column:project_id"`
	ItemID    int64     `gorm:"column:item_id"`
	Event     string    `gorm:"column:event"`
	At        time.Time `gorm:"column:at"`
	Text      string    `gorm:"column:text"`
	Data      string    `gorm:"column:data"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

type eventsRecipientRow struct {
	SessionID int64 `gorm:"column:session_id"`
	Number    int64 `gorm:"column:number"`
}

func eventsNotificationRows(t *testing.T, db *gorm.DB) []eventsNotificationRow {
	t.Helper()
	var rows []eventsNotificationRow
	if err := db.Raw(
		`SELECT number, project_id, item_id, event, at, text, data, created_at
		FROM notifications ORDER BY number ASC`,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	return rows
}

func eventsRecipientRows(t *testing.T, db *gorm.DB) []eventsRecipientRow {
	t.Helper()
	var rows []eventsRecipientRow
	if err := db.Raw(
		`SELECT session_id, number FROM notification_recipients ORDER BY session_id ASC, number ASC`,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read notification_recipients: %v", err)
	}
	return rows
}

// TestEventsEmptyAndNotifications checks that an empty database returns the
// exact empty response, that the query creates the caller's notify_reads row,
// and that saved notifications include last and wake without more when no
// further notifications remain.
func TestEventsEmptyAndNotifications(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")

	before := f.clock.Now()
	out, err := f.mod.events(t.Context(), notifyEventsInput{})
	if err != nil {
		t.Fatalf("notify.events on empty database: %v", err)
	}
	if got := string(eventsToolMarshal(t, out)); got != `{"notifications":[],"wake":false}` {
		t.Errorf("empty response = %s, want {\"notifications\":[],\"wake\":false}", got)
	}
	if out.Last != nil || out.More != nil || out.Wake || out.ReportPeersAddress {
		t.Errorf("empty response fields = last %v more %v wake %v report_peers_address %v, want absent/false",
			out.Last, out.More, out.Wake, out.ReportPeersAddress)
	}
	if f.session.requireCallCount() != 1 || f.session.namesCallCount() != 0 {
		t.Errorf("Require/Names calls = %d/%d, want 1/0",
			f.session.requireCallCount(), f.session.namesCallCount())
	}
	queriedAt, ok := eventsQueriedAt(t, f.db, 1)
	if !ok || !queriedAt.Equal(before) {
		t.Errorf("queried_at after empty query = %v (present %t), want %v", queriedAt, ok, before)
	}

	f.session.putName(2, "architect")
	f.seed(t, eventsToolSeed{Recipients: []session.SessionID{2}})
	other := f.events(t, 0)
	if got := string(eventsToolMarshal(t, other)); got != `{"notifications":[],"wake":false}` {
		t.Errorf("response when only other sessions have notifications = %s, want empty", got)
	}

	at := time.Date(2026, 12, 16, 7, 2, 10, 0, time.UTC)
	number := f.seed(t, eventsToolSeed{
		At:      at,
		Project: "example/app",
		ItemID:  12,
		Item: &storedItem{
			Kind:   ledger.KindUnit,
			Title:  "Use default on truncation",
			Issue:  "example/app#41",
			Status: "Landed",
		},
		Text:       "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
		Recipients: []session.SessionID{1},
	})
	present := f.events(t, 0)
	if got := eventsToolNumbers(present); !slices.Equal(got, []int64{number}) {
		t.Fatalf("notification numbers = %v, want [%d]", got, number)
	}
	if present.Last == nil || *present.Last != number {
		t.Errorf("last = %v, want %d", present.Last, number)
	}
	if present.More != nil {
		t.Errorf("more = %v, want absent when no further notifications remain", present.More)
	}
	if present.Wake || present.ReportPeersAddress {
		t.Errorf("wake/report_peers_address = %v/%v, want false/false", present.Wake, present.ReportPeersAddress)
	}
	body := eventsToolMarshal(t, present)
	if bytes.Contains(body, []byte(`"more"`)) {
		t.Errorf("response %s contains more, want omitted", body)
	}
	if bytes.Contains(body, []byte(`"report_peers_address"`)) {
		t.Errorf("response %s contains report_peers_address, want omitted", body)
	}
	if !bytes.Contains(body, []byte(`"wake":false`)) {
		t.Errorf("response %s does not contain \"wake\":false", body)
	}
	if !bytes.Contains(body, []byte(fmt.Sprintf(`"last":%d`, number))) {
		t.Errorf("response %s does not contain last %d", body, number)
	}
}

// TestEventsPaginationAndCursor checks pagination across the 100-item limit,
// the omission of more on the last page, and that repeating the same after
// returns the same page.
func TestEventsPaginationAndCursor(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	for i := range 105 {
		f.seed(t, eventsToolSeed{
			Text:       fmt.Sprintf("body-%03d", i),
			Recipients: []session.SessionID{1},
		})
	}

	first := f.events(t, 0)
	if len(first.Notifications) != 100 {
		t.Fatalf("first page has %d notifications, want 100", len(first.Notifications))
	}
	if first.Last == nil || *first.Last != 100 {
		t.Fatalf("first page last = %v, want 100", first.Last)
	}
	if first.More == nil || !*first.More {
		t.Fatalf("first page more = %v, want true", first.More)
	}
	if !bytes.Contains(eventsToolMarshal(t, first), []byte(`"more":true`)) {
		t.Errorf("first page response does not contain \"more\":true")
	}

	second := f.events(t, *first.Last)
	if len(second.Notifications) != 5 {
		t.Fatalf("second page has %d notifications, want 5", len(second.Notifications))
	}
	if second.Last == nil || *second.Last != 105 {
		t.Fatalf("second page last = %v, want 105", second.Last)
	}
	if second.More != nil {
		t.Fatalf("second page more = %v, want absent", second.More)
	}
	if body := eventsToolMarshal(t, second); bytes.Contains(body, []byte(`"more"`)) {
		t.Errorf("second page response %s contains more, want omitted", body)
	}

	combined := make([]int64, 0, 105)
	combined = append(combined, eventsToolNumbers(first)...)
	combined = append(combined, eventsToolNumbers(second)...)
	want := make([]int64, 105)
	for i := range want {
		want[i] = int64(i + 1)
	}
	if !slices.Equal(combined, want) {
		t.Fatalf("combined numbers = %v, want %v", combined, want)
	}

	againA := f.events(t, 10)
	againB := f.events(t, 10)
	if !bytes.Equal(eventsToolMarshal(t, againA), eventsToolMarshal(t, againB)) {
		t.Errorf("repeating after=10 returned different pages")
	}

	end := f.events(t, *second.Last)
	if got := string(eventsToolMarshal(t, end)); got != `{"notifications":[],"wake":false}` {
		t.Errorf("final empty page = %s, want {\"notifications\":[],\"wake\":false}", got)
	}
	if end.Last != nil || end.More != nil {
		t.Errorf("final empty page last/more = %v/%v, want both absent", end.Last, end.More)
	}
}

// TestEventsMoreOnlyOtherSessions checks that more is omitted when only other
// sessions have later notifications.
func TestEventsMoreOnlyOtherSessions(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.putName(2, "architect")
	f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	f.seed(t, eventsToolSeed{Recipients: []session.SessionID{2}})
	third := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	f.seed(t, eventsToolSeed{Recipients: []session.SessionID{2}})

	out := f.events(t, 0)
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{1, third}) {
		t.Fatalf("numbers = %v, want [1 %d]", got, third)
	}
	if out.Last == nil || *out.Last != third {
		t.Errorf("last = %v, want %d", out.Last, third)
	}
	if out.More != nil {
		t.Errorf("more = %v, want absent when later notifications belong to another session", out.More)
	}
	if body := eventsToolMarshal(t, out); bytes.Contains(body, []byte(`"more"`)) {
		t.Errorf("response %s contains more, want omitted", body)
	}
}

// TestEventsAfterBoundaries checks after values equal to, above and far above
// the caller's offered position against adoption and reset semantics.
func TestEventsAfterBoundaries(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")

	empty := f.events(t, 50)
	if got := string(eventsToolMarshal(t, empty)); got != `{"notifications":[],"reset":true,"wake":false}` {
		t.Fatalf("new database after=50 response = %s, want empty with reset", got)
	}
	if empty.Last != nil || empty.More != nil || !empty.Reset {
		t.Errorf("empty reset fields = last %v more %v reset %v, want absent/absent/true",
			empty.Last, empty.More, empty.Reset)
	}

	first := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	afterLarge := f.events(t, 50)
	if got := eventsToolNumbers(afterLarge); !slices.Equal(got, []int64{first}) {
		t.Fatalf("after=50 with notification %d returned %v, want [%d]", first, got, first)
	}
	if !afterLarge.Reset || afterLarge.Last == nil || *afterLarge.Last != first {
		t.Errorf("after=50 reset/last = %v/%v, want true/%d", afterLarge.Reset, afterLarge.Last, first)
	}
	if afterLarge.More != nil {
		t.Errorf("after=50 more = %v, want absent", afterLarge.More)
	}
	afterZero := f.events(t, 0)
	if got := eventsToolNumbers(afterZero); !slices.Equal(got, []int64{first}) {
		t.Errorf("after=0 returned %v, want [%d]", got, first)
	}
	if afterZero.Reset || afterZero.Last == nil || *afterZero.Last != first {
		t.Errorf("after=0 reset/last = %v/%v, want false/%d", afterZero.Reset, afterZero.Last, first)
	}
	if bytes.Contains(eventsToolMarshal(t, afterZero), []byte(`"reset"`)) {
		t.Error("after=0 response contains reset, want omitted")
	}
	afterOmitted := f.query(t, notifyEventsInput{})
	if !bytes.Equal(eventsToolMarshal(t, afterZero), eventsToolMarshal(t, afterOmitted)) {
		t.Errorf("after=0 and omitted after returned different pages")
	}

	second := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	afterMax := f.events(t, second)
	if got := eventsToolNumbers(afterMax); !slices.Equal(got, []int64{first}) {
		t.Fatalf("after=offered+1 %d returned %v, want [%d]", second, got, first)
	}
	if !afterMax.Reset || afterMax.Last == nil || *afterMax.Last != first {
		t.Errorf("after=offered+1 reset/last = %v/%v, want true/%d", afterMax.Reset, afterMax.Last, first)
	}
	if afterMax.More == nil || !*afterMax.More {
		t.Errorf("after=offered+1 more = %v, want true for notification %d", afterMax.More, second)
	}
	if got := string(eventsToolMarshal(t, afterMax)); !strings.Contains(got, `"reset":true`) {
		t.Errorf("after=offered+1 response %s missing reset:true", got)
	}
	afterHuge := f.events(t, 1000)
	if got := eventsToolNumbers(afterHuge); !slices.Equal(got, []int64{first, second}) {
		t.Fatalf("after=1000 returned %v, want [%d %d]", got, first, second)
	}
	if !afterHuge.Reset || afterHuge.Last == nil || *afterHuge.Last != second || afterHuge.More != nil {
		t.Errorf("after=1000 reset/last/more = %v/%v/%v, want true/%d/absent",
			afterHuge.Reset, afterHuge.Last, afterHuge.More, second)
	}
	afterEqual := f.events(t, second)
	if got := string(eventsToolMarshal(t, afterEqual)); got != `{"notifications":[],"wake":false}` {
		t.Fatalf("after=offered response = %s, want exact empty", got)
	}
}

// TestEventsAfterAboveSessionMaximum checks that after is compared with the
// caller's offered position rather than the largest notification number overall.
func TestEventsAfterAboveSessionMaximum(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.putName(2, "architect")
	first := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	second := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{2}})

	out := f.events(t, second)
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{first}) {
		t.Errorf("response after=%d numbers = %v, want [%d]", second, got, first)
	}
	if !out.Reset || out.Last == nil || *out.Last != first || out.More != nil {
		t.Errorf("reset/last/more = %v/%v/%v, want true/%d/absent", out.Reset, out.Last, out.More, first)
	}
}

// TestEventsQueryAfterSave checks that a notification saved after a query is
// returned by the next query.
func TestEventsQueryAfterSave(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")

	first := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	got := f.events(t, 0)
	if numbers := eventsToolNumbers(got); !slices.Equal(numbers, []int64{first}) {
		t.Fatalf("first query numbers = %v, want [%d]", numbers, first)
	}
	second := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	next := f.events(t, first)
	if numbers := eventsToolNumbers(next); !slices.Equal(numbers, []int64{second}) {
		t.Fatalf("query after save numbers = %v, want [%d]", numbers, second)
	}
}

// TestEventsRequireErrorsAndInvalidArguments checks that Require errors take
// precedence over parameter validation, that negative after and non-positive
// woken and pushed return invalid-argument with details naming the parameter,
// validation runs in after, woken, pushed order, and that failures leave no
// notify_reads row.
func TestEventsRequireErrorsAndInvalidArguments(t *testing.T) {
	t.Parallel()
	for _, code := range []apperr.Code{
		apperr.NoSessionKey,
		apperr.NotRegistered,
		apperr.TakenOver,
	} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			f := newEventsToolFixture(t)
			f.setCaller(1, "engineer-1")
			f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
			want := apperr.New(code, "failed to identify caller")
			f.session.setRequireErr(want)

			for _, in := range []notifyEventsInput{
				{},
				{After: afterPtr(-1)},
				{Woken: wokenPtr(-1)},
				{Woken: wokenPtr(0)},
				{Pushed: wokenPtr(-1)},
				{Pushed: wokenPtr(0)},
				{After: afterPtr(0), Woken: wokenPtr(1), Pushed: wokenPtr(1)},
			} {
				out, err := f.mod.events(t.Context(), in)
				if !errors.Is(err, want) {
					t.Fatalf("error with input %+v = %v, want the Require error", in, err)
				}
				if out.Notifications != nil || out.Last != nil || out.More != nil || out.Wake || out.ReportPeersAddress {
					t.Errorf("response with input %+v = %+v, want zero output", in, out)
				}
			}
			if f.session.namesCallCount() != 0 {
				t.Errorf("Names was called %d times on Require error", f.session.namesCallCount())
			}
			if count := eventsReadCount(t, f.db); count != 0 {
				t.Errorf("notify_reads rows after Require error = %d, want 0", count)
			}
		})
	}

	t.Run("negative after", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
		out, err := f.mod.events(t.Context(), notifyEventsInput{After: afterPtr(-1)})
		if err == nil {
			t.Fatal("notify.events with negative after returned no error")
		}
		var problem *apperr.Error
		if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
			t.Fatalf("error = %v, want invalid-argument", err)
		}
		if !strings.Contains(problem.Detail, "after") {
			t.Errorf("detail = %q, want it to name after", problem.Detail)
		}
		if out.Notifications != nil {
			t.Errorf("response has %d notifications on negative after", len(out.Notifications))
		}
		if f.session.namesCallCount() != 0 {
			t.Errorf("Names was called %d times on negative after", f.session.namesCallCount())
		}
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after negative after = %d, want 0", count)
		}
	})

	t.Run("negative woken", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
		out, err := f.mod.events(t.Context(), notifyEventsInput{Woken: wokenPtr(-1)})
		if err == nil {
			t.Fatal("notify.events with negative woken returned no error")
		}
		var problem *apperr.Error
		if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
			t.Fatalf("error = %v, want invalid-argument", err)
		}
		if !strings.Contains(problem.Detail, "woken") {
			t.Errorf("detail = %q, want it to name woken", problem.Detail)
		}
		if out.Notifications != nil {
			t.Errorf("response has %d notifications on negative woken", len(out.Notifications))
		}
		if f.session.namesCallCount() != 0 {
			t.Errorf("Names was called %d times on negative woken", f.session.namesCallCount())
		}
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after negative woken = %d, want 0", count)
		}
	})

	t.Run("negative pushed", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
		for _, pushed := range []int64{0, -1} {
			out, err := f.mod.events(t.Context(), notifyEventsInput{Pushed: wokenPtr(pushed)})
			if err == nil {
				t.Fatalf("notify.events with pushed=%d returned no error", pushed)
			}
			var problem *apperr.Error
			if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
				t.Fatalf("error with pushed=%d = %v, want invalid-argument", pushed, err)
			}
			if !strings.Contains(problem.Detail, "pushed") {
				t.Errorf("detail = %q, want it to name pushed", problem.Detail)
			}
			if out.Notifications != nil {
				t.Errorf("response has %d notifications on invalid pushed", len(out.Notifications))
			}
		}
		if f.session.namesCallCount() != 0 {
			t.Errorf("Names was called %d times on invalid pushed", f.session.namesCallCount())
		}
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after invalid pushed = %d, want 0", count)
		}
	})

	t.Run("both invalid reports after first", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		for _, tc := range []struct {
			in   notifyEventsInput
			want string
		}{
			{in: notifyEventsInput{After: afterPtr(-1), Woken: wokenPtr(-1), Pushed: wokenPtr(-1)}, want: "after"},
			{in: notifyEventsInput{Woken: wokenPtr(-1), Pushed: wokenPtr(-1)}, want: "woken"},
		} {
			_, err := f.mod.events(t.Context(), tc.in)
			var problem *apperr.Error
			if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
				t.Fatalf("error for %+v = %v, want invalid-argument", tc.in, err)
			}
			if !strings.Contains(problem.Detail, tc.want) {
				t.Errorf("detail for %+v = %q, want it to name %s first", tc.in, problem.Detail, tc.want)
			}
		}
	})

	t.Run("names error", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
		want := errors.New("Names failed")
		f.session.setNamesErr(want)
		out, err := f.mod.events(t.Context(), notifyEventsInput{})
		if !errors.Is(err, want) {
			t.Fatalf("error = %v, want the Names error", err)
		}
		if out.Notifications != nil {
			t.Errorf("response has %d notifications on Names error", len(out.Notifications))
		}
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after Names error = %d, want 0", count)
		}
	})
}

// TestEventsUsesOneWriteTransaction checks that Require and Names receive the
// same write transaction handle.
func TestEventsUsesOneWriteTransaction(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.setNames(map[session.SessionID]string{
		1: "engineer-1",
		2: "architect",
	})
	f.seed(t, eventsToolSeed{Recipients: []session.SessionID{2, 1}})

	out := f.events(t, 0)
	if len(out.Notifications) != 1 {
		t.Fatalf("notifications = %d, want 1", len(out.Notifications))
	}
	requireHandle := f.session.lastRequireHandle()
	namesHandle := f.session.lastNamesHandle()
	if requireHandle == nil || namesHandle == nil {
		t.Fatalf("Require/Names handles = %p/%p, want both set", requireHandle, namesHandle)
	}
	if requireHandle != namesHandle {
		t.Errorf("Require and Names used different handles %p and %p", requireHandle, namesHandle)
	}
	if _, ok := requireHandle.Statement.ConnPool.(gorm.TxCommitter); !ok {
		t.Errorf("Require handle connection %T is not a transaction", requireHandle.Statement.ConnPool)
	}
	writeTx, ok := requireHandle.Statement.ConnPool.(interface{ IsWriteTransaction() bool })
	if !ok || !writeTx.IsWriteTransaction() {
		t.Errorf("Require handle connection %T is not a write transaction", requireHandle.Statement.ConnPool)
	}
	if f.session.requireCallCount() != 1 || f.session.namesCallCount() != 1 {
		t.Errorf("Require/Names calls = %d/%d, want 1/1",
			f.session.requireCallCount(), f.session.namesCallCount())
	}
	if got := f.session.lastNamesIDs(); !slices.Equal(got, []session.SessionID{1, 2}) {
		t.Errorf("Names ids = %v, want [1 2]", got)
	}
	if _, ok := eventsQueriedAt(t, f.db, 1); !ok {
		t.Error("notify_reads row for the caller was not created")
	}
}

// TestEventsReadsRowsInsertedInRequireTransaction checks that the read
// position baseline and readPage see rows inserted through the write
// transaction returned by Require instead of a separate connection.
func TestEventsReadsRowsInsertedInRequireTransaction(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	committed := f.seed(t, eventsToolSeed{Text: "committed", Recipients: []session.SessionID{1}})
	const (
		after  = int64(5)
		target = int64(10)
	)
	if committed >= after {
		t.Fatalf("committed notification number = %d, want below %d", committed, after)
	}

	var hookErr error
	f.session.setRequireHook(func(_ context.Context, tx *gorm.DB) {
		if hookErr != nil {
			return
		}
		_, hookErr = insertPageRow(tx, pageInsert{
			Number:     target,
			Event:      recipients.EventUnitLanded,
			Text:       "inserted in require",
			Recipients: []session.SessionID{1},
		}, f.clock.Now())
		if hookErr != nil {
			return
		}
		hookErr = tx.Exec(
			`INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, 0, ?, NULL)`,
			int64(1), after,
		).Error
	})

	out := f.events(t, after)
	if hookErr != nil {
		t.Fatalf("insert notification in Require hook: %v", hookErr)
	}
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{target}) {
		t.Fatalf("numbers = %v, want [%d] only; committed number %d must not be returned", got, target, committed)
	}
	if out.Last == nil || *out.Last != target {
		t.Errorf("last = %v, want %d", out.Last, target)
	}
	if out.Reset {
		t.Error("after below offered was not adopted")
	}
	if out.Notifications[0].Text != "inserted in require" {
		t.Errorf("text = %q, want inserted in require", out.Notifications[0].Text)
	}
	if got := out.Notifications[0].Recipients; !slices.Equal(got, []string{"engineer-1"}) {
		t.Errorf("recipients = %v, want [engineer-1]", got)
	}
}

// TestEventsWoken checks that positive woken values do not change the
// notification set and that woken combines with after.
func TestEventsWoken(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	first := f.seed(t, eventsToolSeed{Text: "one", Recipients: []session.SessionID{1}})
	second := f.seed(t, eventsToolSeed{Text: "two", Recipients: []session.SessionID{1}})
	third := f.seed(t, eventsToolSeed{Text: "three", Recipients: []session.SessionID{1}})
	seedNotifyRead(t, f.db, 1, 0, third, nil)

	baseline := eventsToolMarshal(t, f.query(t, notifyEventsInput{After: afterPtr(1)}))
	withPositive := f.query(t, notifyEventsInput{After: afterPtr(1), Woken: wokenPtr(7)})
	if got := eventsToolNumbers(withPositive); !slices.Equal(got, []int64{second, third}) {
		t.Fatalf("After=1 Woken=7 numbers = %v, want [%d %d]", got, second, third)
	}
	if !bytes.Equal(eventsToolMarshal(t, withPositive), baseline) {
		t.Errorf("positive woken changed the response body")
	}
	if withPositive.Last == nil || *withPositive.Last != third || withPositive.More != nil {
		t.Errorf("last/more = %v/%v, want %d/absent", withPositive.Last, withPositive.More, third)
	}

	allBaseline := eventsToolMarshal(t, f.query(t, notifyEventsInput{}))
	allWithWoken := eventsToolMarshal(t, f.query(t, notifyEventsInput{Woken: wokenPtr(1)}))
	if !bytes.Equal(allWithWoken, allBaseline) {
		t.Errorf("woken without after changed the response body")
	}

	emptyWithWoken := f.query(t, notifyEventsInput{After: afterPtr(third), Woken: wokenPtr(9)})
	if got := string(eventsToolMarshal(t, emptyWithWoken)); got != `{"notifications":[],"wake":false}` {
		t.Errorf("empty response with woken = %s, want exact empty", got)
	}

	combined := f.query(t, notifyEventsInput{After: afterPtr(first), Woken: wokenPtr(99)})
	if got := eventsToolNumbers(combined); !slices.Equal(got, []int64{second, third}) {
		t.Errorf("After=%d Woken=99 numbers = %v, want [%d %d]", first, got, second, third)
	}
	if count := eventsReadCount(t, f.db); count != 1 {
		t.Errorf("notify_reads rows = %d, want only the caller's row", count)
	}
}

// TestEventsRejectsNonPositiveWoken checks that an explicit woken whose value
// is not positive is invalid-argument while an omitted woken remains valid.
func TestEventsRejectsNonPositiveWoken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		woken int64
	}{
		{name: "zero", woken: 0},
		{name: "negative", woken: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newEventsToolFixture(t)
			f.setCaller(1, "engineer-1")
			f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})

			out, err := f.mod.events(t.Context(), notifyEventsInput{Woken: wokenPtr(tc.woken)})
			if err == nil {
				t.Fatalf("notify.events with woken=%d returned no error", tc.woken)
			}
			var problem *apperr.Error
			if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
				t.Fatalf("error = %v, want invalid-argument", err)
			}
			if !strings.Contains(problem.Detail, "woken") {
				t.Errorf("detail = %q, want it to name woken", problem.Detail)
			}
			if out.Notifications != nil {
				t.Errorf("response has %d notifications on invalid woken", len(out.Notifications))
			}
			if f.session.namesCallCount() != 0 {
				t.Errorf("Names was called %d times on invalid woken", f.session.namesCallCount())
			}
			if count := eventsReadCount(t, f.db); count != 0 {
				t.Errorf("notify_reads rows after invalid woken = %d, want 0", count)
			}
			if _, err := f.mod.events(t.Context(), notifyEventsInput{}); err != nil {
				t.Errorf("notify.events with omitted woken failed: %v", err)
			}
		})
	}
}

// TestEventsQueriedAtRules checks first-query row creation, current time when
// more is false or no notifications return, last returned created_at when more
// is true, and monotonically nondecreasing queried_at.
func TestEventsQueriedAtRules(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	t.Run("empty and non-paged queries use current time", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")

		f.events(t, 0)
		at, ok := eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(start) {
			t.Fatalf("first query queried_at = %v (present %t), want %v", at, ok, start)
		}

		f.seed(t, eventsToolSeed{
			CreatedAt:  start.Add(-time.Hour),
			Recipients: []session.SessionID{1},
		})
		f.clock.Advance(2 * time.Hour)
		out := f.events(t, 0)
		if out.More != nil {
			t.Fatalf("more = %v, want absent", out.More)
		}
		at, ok = eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(start.Add(2*time.Hour)) {
			t.Errorf("more=false queried_at = %v, want current time %v", at, start.Add(2*time.Hour))
		}

		f.clock.Advance(time.Hour)
		end := f.events(t, 1)
		if len(end.Notifications) != 0 {
			t.Fatalf("empty page has %d notifications", len(end.Notifications))
		}
		at, ok = eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(start.Add(3*time.Hour)) {
			t.Errorf("no notifications queried_at = %v, want current time %v", at, start.Add(3*time.Hour))
		}
	})

	t.Run("existing null row is written on first query", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		insertNotifyReadNull(t, f.db, 1)
		f.seed(t, eventsToolSeed{
			CreatedAt:  start.Add(-time.Hour),
			Recipients: []session.SessionID{1},
		})
		f.clock.Advance(2 * time.Hour)

		f.events(t, 0)
		at, ok := eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(start.Add(2*time.Hour)) {
			t.Errorf("queried_at over existing null row = %v (present %t), want current time %v", at, ok, start.Add(2*time.Hour))
		}
	})

	t.Run("existing null row with more uses last returned created_at", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		insertNotifyReadNull(t, f.db, 1)
		for i := range 105 {
			f.seed(t, eventsToolSeed{
				CreatedAt:  start.Add(time.Duration(i) * time.Minute),
				Text:       fmt.Sprintf("body-%03d", i),
				Recipients: []session.SessionID{1},
			})
		}
		f.clock.Advance(10 * time.Hour)

		first := f.events(t, 0)
		if first.More == nil || !*first.More {
			t.Fatalf("first page more = %v, want true", first.More)
		}
		wantFirst := start.Add(99 * time.Minute)
		at, ok := eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(wantFirst) {
			t.Errorf("queried_at over existing null row with more = %v (present %t), want last returned created_at %v", at, ok, wantFirst)
		}
	})

	t.Run("more uses last returned created_at", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		for i := range 105 {
			f.seed(t, eventsToolSeed{
				CreatedAt:  start.Add(time.Duration(i) * time.Minute),
				Text:       fmt.Sprintf("body-%03d", i),
				Recipients: []session.SessionID{1},
			})
		}
		f.clock.Advance(10 * time.Hour)

		first := f.events(t, 0)
		if first.More == nil || !*first.More {
			t.Fatalf("first page more = %v, want true", first.More)
		}
		if first.Last == nil || *first.Last != 100 {
			t.Fatalf("first page last = %v, want 100", first.Last)
		}
		wantFirst := start.Add(99 * time.Minute)
		at, ok := eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(wantFirst) {
			t.Errorf("more=true queried_at = %v, want last returned created_at %v", at, wantFirst)
		}

		f.clock.Advance(time.Hour)
		second := f.events(t, *first.Last)
		if second.More != nil {
			t.Fatalf("second page more = %v, want absent", second.More)
		}
		at, ok = eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(start.Add(11*time.Hour)) {
			t.Errorf("second page queried_at = %v, want current time %v", at, start.Add(11*time.Hour))
		}
	})

	t.Run("queried_at never decreases", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		future := start.Add(5 * time.Hour)
		insertNotifyRead(t, f.db, 1, future)
		f.seed(t, eventsToolSeed{
			CreatedAt:  start.Add(10 * time.Minute),
			Recipients: []session.SessionID{1},
		})
		f.clock.Advance(time.Hour)

		f.events(t, 0)
		at, ok := eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(future) {
			t.Errorf("queried_at after earlier current time = %v, want stored future %v", at, future)
		}

		f.clock.Reset(future)
		f.events(t, 0)
		at, ok = eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(future) {
			t.Errorf("queried_at after equal time = %v, want unchanged %v", at, future)
		}

		for i := range 101 {
			f.seed(t, eventsToolSeed{
				CreatedAt:  start.Add(time.Duration(i) * time.Minute),
				Text:       fmt.Sprintf("paged-%03d", i),
				Recipients: []session.SessionID{1},
			})
		}
		f.clock.Reset(start.Add(2 * time.Hour))
		page := f.events(t, 0)
		if page.More == nil || !*page.More {
			t.Fatalf("paged more = %v, want true", page.More)
		}
		at, ok = eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(future) {
			t.Errorf("queried_at after paged last created_at earlier than stored = %v, want unchanged %v", at, future)
		}

		if page.Last == nil || *page.Last != 100 {
			t.Fatalf("paged last = %v, want 100", page.Last)
		}
		f.clock.Reset(future.Add(time.Minute))
		f.events(t, *page.Last)
		at, ok = eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(future.Add(time.Minute)) {
			t.Errorf("queried_at after later current time = %v, want %v", at, future.Add(time.Minute))
		}
	})
}

// TestEventsQueriedAtRollsBackOnError checks that a Names error writes nothing
// and that a failed notify_reads update leaves the stored row unchanged.
func TestEventsQueriedAtRollsBackOnError(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	t.Run("names error leaves existing row unchanged", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
		insertNotifyRead(t, f.db, 1, start)
		f.clock.Advance(time.Hour)
		want := errors.New("Names failed")
		f.session.setNamesErr(want)

		if _, err := f.mod.events(t.Context(), notifyEventsInput{}); !errors.Is(err, want) {
			t.Fatalf("error = %v, want the Names error", err)
		}
		at, ok := eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(start) {
			t.Errorf("queried_at after Names error = %v (present %t), want unchanged %v", at, ok, start)
		}
	})

	t.Run("notify_reads update failure rolls back", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
		insertNotifyRead(t, f.db, 1, start)
		f.clock.Advance(time.Hour)
		if err := f.db.Exec(
			`CREATE TRIGGER fail_notify_reads BEFORE UPDATE ON notify_reads
			BEGIN SELECT RAISE(ABORT, 'notify_reads update refused'); END`,
		).Error; err != nil {
			t.Fatalf("create notify_reads trigger: %v", err)
		}
		beforeNotifications := eventsNotificationRows(t, f.db)
		beforeRecipients := eventsRecipientRows(t, f.db)

		if _, err := f.mod.events(t.Context(), notifyEventsInput{}); err == nil {
			t.Fatal("notify.events succeeded despite a failing notify_reads update")
		}
		at, ok := eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(start) {
			t.Errorf("queried_at after update failure = %v (present %t), want unchanged %v", at, ok, start)
		}
		if got := eventsNotificationRows(t, f.db); !reflect.DeepEqual(got, beforeNotifications) {
			t.Errorf("notifications changed during failed query")
		}
		if got := eventsRecipientRows(t, f.db); !reflect.DeepEqual(got, beforeRecipients) {
			t.Errorf("notification_recipients changed during failed query")
		}
	})
}

// TestEventsOnlyWritesCallerReadRow checks that a query writes only the
// caller's notify_reads row and leaves notifications, recipients and other
// sessions' read rows unchanged.
func TestEventsOnlyWritesCallerReadRow(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.putName(2, "architect")
	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	otherAt := start.Add(-time.Hour)
	insertNotifyRead(t, f.db, 2, otherAt)
	f.seed(t, eventsToolSeed{Text: "mine", Recipients: []session.SessionID{1}})
	f.seed(t, eventsToolSeed{Text: "theirs", Recipients: []session.SessionID{2}})

	beforeNotifications := eventsNotificationRows(t, f.db)
	beforeRecipients := eventsRecipientRows(t, f.db)
	beforeReads, err := readNotifyReads(f.db)
	if err != nil {
		t.Fatalf("read notify_reads: %v", err)
	}
	if len(beforeReads) != 1 {
		t.Fatalf("initial notify_reads rows = %d, want 1", len(beforeReads))
	}

	out := f.events(t, 0)
	if got := eventsToolNumbers(out); len(got) != 1 {
		t.Fatalf("numbers = %v, want one notification", got)
	}
	if got := eventsNotificationRows(t, f.db); !reflect.DeepEqual(got, beforeNotifications) {
		t.Errorf("notifications changed during query:\nbefore %+v\nafter %+v", beforeNotifications, got)
	}
	if got := eventsRecipientRows(t, f.db); !reflect.DeepEqual(got, beforeRecipients) {
		t.Errorf("notification_recipients changed during query:\nbefore %+v\nafter %+v", beforeRecipients, got)
	}
	afterReads, err := readNotifyReads(f.db)
	if err != nil {
		t.Fatalf("read notify_reads: %v", err)
	}
	if len(afterReads) != 2 {
		t.Errorf("notify_reads rows = %d, want 2 (other session plus caller)", len(afterReads))
	}
	if got := afterReads[2]; !got.Equal(otherAt) {
		t.Errorf("other session queried_at = %v, want unchanged %v", got, otherAt)
	}
	if _, ok := afterReads[1]; !ok {
		t.Errorf("caller notify_reads row was not created")
	}
}

// TestEventsQueriedAtSurvivesDeletionAndRetention checks that notify_reads is
// not removed when notifications are deleted or cleaned up by retention.
func TestEventsQueriedAtSurvivesDeletionAndRetention(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	f.events(t, 0)
	queriedAt, ok := eventsQueriedAt(t, f.db, 1)
	if !ok {
		t.Fatal("caller notify_reads row was not created")
	}

	f.clock.Advance(2 * time.Hour)
	if err := f.mod.deleteExpired(t.Context()); err != nil {
		t.Fatalf("delete expired notifications: %v", err)
	}
	var notifications int64
	if err := f.db.Raw(`SELECT COUNT(*) FROM notifications`).Scan(&notifications).Error; err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	if notifications != 0 {
		t.Fatalf("notifications after retention = %d, want 0", notifications)
	}
	if got, ok := eventsQueriedAt(t, f.db, 1); !ok || !got.Equal(queriedAt) {
		t.Errorf("queried_at after retention = %v (present %t), want %v", got, ok, queriedAt)
	}
}

// TestEventsPassesRequestContextToRequire checks that the handler passes the
// request context to Require.
func TestEventsPassesRequestContextToRequire(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	type contextKey struct{}
	key := contextKey{}
	ctx := context.WithValue(t.Context(), key, "requester")
	if _, err := f.mod.events(ctx, notifyEventsInput{}); err != nil {
		t.Fatalf("notify.events: %v", err)
	}
	requireCtx := f.session.lastRequireContext()
	if requireCtx == nil {
		t.Fatal("Require did not receive a context")
	}
	if got := requireCtx.Value(key); got != "requester" {
		t.Errorf("Require context value = %v, want requester", got)
	}
}

// TestEventsConcurrentQueries checks that concurrent queries on one session
// each return their own pages and leave a notify_reads row.
func TestEventsConcurrentQueries(t *testing.T) {
	t.Parallel()
	// The 21 queries take the write lock one at a time, so under host load the
	// last one can wait longer than the production five seconds.
	f := newEventsToolFixtureWithBusyTimeout(t, coretest.Scale(10*time.Second))
	f.setCaller(1, "engineer-1")
	for range 20 {
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	}
	seedNotifyRead(t, f.db, 1, 0, 20, nil)

	ctx := t.Context()
	errCh := make(chan error, 21)
	var wg sync.WaitGroup
	for after := range 21 {
		wg.Add(1)
		go func(after int64) {
			defer wg.Done()
			out, err := f.mod.events(ctx, notifyEventsInput{After: afterPtr(after)})
			if err != nil {
				errCh <- fmt.Errorf("after %d: %w", after, err)
				return
			}
			want := make([]int64, 0, 20)
			for number := int64(1); number <= 20; number++ {
				if number > after {
					want = append(want, number)
				}
			}
			if got := eventsToolNumbers(out); !slices.Equal(got, want) {
				errCh <- fmt.Errorf("after %d: numbers = %v, want %v", after, got, want)
				return
			}
			if out.Wake || out.ReportPeersAddress {
				errCh <- fmt.Errorf("after %d: wake/report_peers_address = %v/%v, want false/false",
					after, out.Wake, out.ReportPeersAddress)
				return
			}
			if len(want) == 0 {
				body, marshalErr := json.Marshal(out)
				if marshalErr != nil {
					errCh <- fmt.Errorf("after %d: marshal: %w", after, marshalErr)
					return
				}
				if string(body) != `{"notifications":[],"wake":false}` || out.Last != nil || out.More != nil {
					errCh <- fmt.Errorf("after %d: empty response = %s last/more %v/%v",
						after, body, out.Last, out.More)
				}
				return
			}
			if out.Last == nil || *out.Last != want[len(want)-1] {
				errCh <- fmt.Errorf("after %d: last = %v, want %d", after, out.Last, want[len(want)-1])
			}
			if out.More != nil {
				errCh <- fmt.Errorf("after %d: more = %v, want absent", after, out.More)
			}
		}(int64(after))
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if _, ok := eventsQueriedAt(t, f.db, 1); !ok {
		t.Error("caller notify_reads row was not created after concurrent queries")
	}
}

func eventsToolConfigModule(t *testing.T) core.Module {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"http": map[string]any{
			"listeners": map[string]any{
				"main": map[string]any{
					"address":       "127.0.0.1:0",
					"write-timeout": "0s",
					"drain-timeout": "5s",
				},
			},
			"endpoints": map[string]any{
				"api": map[string]any{
					"listener": "main",
					"prefixes": []string{"/api", "/mcp"},
				},
			},
		},
		"mcp": map[string]any{
			"servers": map[string]any{
				"devflow": map[string]any{
					"endpoint": "api",
					"path":     "/mcp",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal HTTP/MCP config: %v", err)
	}
	return core.Module{
		Name:      "events-tool-config",
		Resources: []any{testDefaultsDocument{body: body}},
	}
}

func withEventsToolHTTPAssembly(
	t *testing.T,
	clk *testclock.Clock,
	assembly *notifyAssembly,
	sess *fakeSession,
	action func(context.Context, speedhttp.Dispatcher),
) {
	t.Helper()
	handle := assembly.DB
	reg := core.New()
	reg.Register(config.Module())
	reg.Register(cfgjson.Module())
	reg.Register(speedhttp.Module())
	reg.Register(mcp.Module())
	reg.Register(testProviderModule("test-db", (*db.Database)(nil), &fakeDatabase{handle: handle}))
	reg.Register(testProviderModule("test-external", (*external.Service)(nil), &fakeExternal{}))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), sess))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), &fakeLedger{}))
	registerChangelogProviders(reg, assembly)
	reg.Register(eventsToolConfigModule(t))
	reg.Register(Module(Options{Clock: clk, Retention: time.Hour}))

	reader, err := config.Load(t.Context(), reg, nil)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg.Supply(reader, config.ModuleName)

	err = reg.Drive(t.Context(), core.Drive{
		Depth: core.StageServe,
		Participants: []string{
			ModuleName, speedhttp.ModuleName, mcp.ModuleName,
			"test-db", "test-external", "test-session", "test-ledger",
			"test-changelog",
			"events-tool-config",
		},
		Action: func(ctx context.Context, reg *core.Registry) error {
			dispatcher, resolveErr := core.Resolve[speedhttp.Dispatcher](reg)
			if resolveErr != nil {
				return resolveErr
			}
			action(ctx, dispatcher)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
}

func eventsToolDispatch(
	t *testing.T,
	dispatcher speedhttp.Dispatcher,
	method, path string,
	headers map[string]string,
	body []byte,
) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request := httptest.NewRequest(method, path, reader)
	request.Host = "localhost"
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	if err := dispatcher.Dispatch(t.Context(), "api", recorder, request); err != nil {
		t.Fatalf("dispatching %s %s: %v", method, path, err)
	}
	return recorder.Code, recorder.Body.Bytes()
}

type eventsToolMCPResponse struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func eventsToolMCPRPC(t *testing.T, dispatcher speedhttp.Dispatcher, body map[string]any) eventsToolMCPResponse {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal JSON-RPC request: %v", err)
	}
	status, responseBody := eventsToolDispatch(t, dispatcher, http.MethodPost, "/mcp", map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"MCP-Protocol-Version": "2025-11-25",
	}, encoded)
	if status != http.StatusOK {
		t.Fatalf("POST /mcp answered %d, want 200; body %s", status, responseBody)
	}
	var decoded eventsToolMCPResponse
	if err := json.Unmarshal(responseBody, &decoded); err != nil {
		t.Fatalf("decode JSON-RPC answer: %v; body %s", err, responseBody)
	}
	if len(decoded.Error) > 0 && string(decoded.Error) != "null" {
		t.Fatalf("JSON-RPC answer carries error %s", decoded.Error)
	}
	return decoded
}

func eventsToolMCPCall(
	t *testing.T,
	dispatcher speedhttp.Dispatcher,
	id int,
	arguments map[string]any,
) (bool, string) {
	t.Helper()
	response := eventsToolMCPRPC(t, dispatcher, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "notify.events",
			"arguments": arguments,
		},
	})
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatalf("decode tools/call result: %v; result %s", err, response.Result)
	}
	if len(result.Content) != 1 || result.Content[0].Type != "text" {
		t.Fatalf("tools/call content = %+v, want one text item", result.Content)
	}
	return result.IsError, result.Content[0].Text
}

// TestEventsHTTPAndMCP checks the renamed tool and route, that old paths and
// tool names are absent, and that HTTP and MCP return the same notifications.
func TestEventsHTTPAndMCP(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(7, "engineer-1")
	f.session.putName(8, "architect")
	number := f.seed(t, eventsToolSeed{
		Project: "example/app",
		ItemID:  12,
		Item: &storedItem{
			Kind:   ledger.KindUnit,
			Title:  "Use default on truncation",
			Issue:  "example/app#41",
			Status: "Landed",
		},
		Text:       "Unit 12 (example/app#41 Use default on truncation) landed",
		Recipients: []session.SessionID{7, 8},
	})

	withEventsToolHTTPAssembly(t, f.clock, f.assembly, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
		listResponse := eventsToolMCPRPC(t, dispatcher, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/list",
			"params":  map[string]any{},
		})
		var listed struct {
			Tools []struct {
				Name        string         `json:"name"`
				Description string         `json:"description"`
				InputSchema map[string]any `json:"inputSchema"`
				Annotations map[string]any `json:"annotations"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(listResponse.Result, &listed); err != nil {
			t.Fatalf("decode tools/list: %v; result %s", err, listResponse.Result)
		}
		var tool *struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
			Annotations map[string]any `json:"annotations"`
		}
		for i := range listed.Tools {
			if listed.Tools[i].Name == "notify.list" {
				t.Errorf("tools/list still lists notify.list: %+v", listed.Tools[i])
			}
			if listed.Tools[i].Name == "notify.events" {
				tool = &listed.Tools[i]
			}
		}
		if tool == nil {
			t.Fatalf("tools/list returned %+v, want notify.events", listed.Tools)
		}
		for _, want := range []string{"Immediately return", "after", "offered", "acknowledged position", "reset", "woken", "pushed", "independent", "wake", "report_peers_address", "empty list"} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("tool description %q does not mention %q", tool.Description, want)
			}
		}
		if strings.Contains(tool.Description, "notify.list") {
			t.Errorf("tool description still mentions notify.list: %q", tool.Description)
		}
		for _, stale := range []string{"highest existing number", "all notifications within the retention period", "greater than the highest"} {
			if strings.Contains(tool.Description, stale) {
				t.Errorf("tool description still contains stale max-based rule %q: %q", stale, tool.Description)
			}
		}
		for _, malformed := range []string{"notifications.last", "query.When", "more.When", "returned.When"} {
			if strings.Contains(tool.Description, malformed) {
				t.Errorf("tool description %q joins sentences without a space at %q", tool.Description, malformed)
			}
		}
		properties, _ := tool.InputSchema["properties"].(map[string]any)
		for _, name := range []string{"after", "woken", "pushed"} {
			property, ok := properties[name].(map[string]any)
			if !ok {
				t.Fatalf("tool input properties = %v, want %q", properties, name)
			}
			if property["type"] != "integer" {
				t.Errorf("%s property type = %v, want integer", name, property["type"])
			}
			if required, _ := tool.InputSchema["required"].([]any); slices.Contains(required, any(name)) {
				t.Errorf("tool required = %v, want %s optional", required, name)
			}
		}
		if _, ok := properties["body"]; ok {
			t.Errorf("tool input properties include body: %v", properties)
		}
		afterProperty, _ := properties["after"].(map[string]any)
		const wantAfterDescription = "Notification number from the last query response. Adopted when no greater than the session's offered position; otherwise reading starts after the acknowledged position and reset is true, and when a retained notification for this session exists between the acknowledged position and after only notifications numbered below after are returned. When omitted, reading starts after the acknowledged position"
		if got, _ := afterProperty["description"].(string); got != wantAfterDescription {
			t.Errorf("after property description = %v, want %q", afterProperty["description"], wantAfterDescription)
		} else {
			for _, stale := range []string{"highest existing number", "all notifications within the retention period", "greater than the highest"} {
				if strings.Contains(got, stale) {
					t.Errorf("after description still contains stale max-based rule %q: %q", stale, got)
				}
			}
		}
		wokenProperty, _ := properties["woken"].(map[string]any)
		const wantWokenDescription = "Notification number from a wake message; confirms wake delivery without changing the notifications returned. Must be positive"
		if got := wokenProperty["description"]; got != wantWokenDescription {
			t.Errorf("woken property description = %v, want %q", got, wantWokenDescription)
		}
		pushedProperty, _ := properties["pushed"].(map[string]any)
		const wantPushedDescription = "Notification number from a subscription write; confirms the subscription without changing the notifications returned. Must be positive"
		if got := pushedProperty["description"]; got != wantPushedDescription {
			t.Errorf("pushed property description = %v, want %q", got, wantPushedDescription)
		}
		for _, hint := range []string{"readOnlyHint", "idempotentHint"} {
			value, ok := tool.Annotations[hint].(bool)
			if !ok || value {
				t.Errorf("tool %s = %v, want false", hint, tool.Annotations[hint])
			}
		}

		status, httpBody := eventsToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/events?after=0", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /api/v1/notify/events answered %d; body %s", status, httpBody)
		}
		var output struct {
			Notifications []struct {
				Number int64 `json:"number"`
			} `json:"notifications"`
			Last               *int64 `json:"last"`
			More               *bool  `json:"more"`
			Reset              *bool  `json:"reset"`
			Wake               *bool  `json:"wake"`
			ReportPeersAddress *bool  `json:"report_peers_address"`
		}
		if err := json.Unmarshal(httpBody, &output); err != nil {
			t.Fatalf("decode HTTP response %s: %v", httpBody, err)
		}
		if len(output.Notifications) != 1 || output.Notifications[0].Number != number {
			t.Errorf("HTTP notifications = %+v, want one with number %d", output.Notifications, number)
		}
		if output.Last == nil || *output.Last != number || output.More != nil {
			t.Errorf("HTTP last/more = %v/%v, want %d/absent", output.Last, output.More, number)
		}
		if output.Wake == nil || *output.Wake {
			t.Errorf("HTTP wake = %v, want false present", output.Wake)
		}
		if output.ReportPeersAddress != nil {
			t.Errorf("HTTP report_peers_address = %v, want omitted", *output.ReportPeersAddress)
		}
		if output.Reset != nil {
			t.Errorf("HTTP reset = %v, want omitted when after was adopted", *output.Reset)
		}
		if bytes.Contains(httpBody, []byte(`"reset"`)) {
			t.Errorf("HTTP response %s includes reset, want omitted", httpBody)
		}
		if bytes.Contains(httpBody, []byte(`"more"`)) {
			t.Errorf("HTTP response %s includes more, want omitted", httpBody)
		}
		if bytes.Contains(httpBody, []byte(`"report_peers_address"`)) {
			t.Errorf("HTTP response %s includes report_peers_address, want omitted", httpBody)
		}

		isError, mcpBody := eventsToolMCPCall(t, dispatcher, 2, map[string]any{"after": 0})
		if isError {
			t.Fatalf("MCP notify.events reported error: %s", mcpBody)
		}
		if mcpBody != string(httpBody) {
			t.Errorf("HTTP body %s differs from MCP body %s", httpBody, mcpBody)
		}

		status, omittedHTTP := eventsToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/events", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /api/v1/notify/events without after answered %d; body %s", status, omittedHTTP)
		}
		if !bytes.Equal(omittedHTTP, httpBody) {
			t.Errorf("HTTP body without after = %s, want same as after=0 body %s", omittedHTTP, httpBody)
		}
		isError, omittedMCP := eventsToolMCPCall(t, dispatcher, 4, map[string]any{})
		if isError {
			t.Fatalf("MCP notify.events without after reported error: %s", omittedMCP)
		}
		if omittedMCP != string(httpBody) {
			t.Errorf("MCP body without after = %s, want same as after=0 body %s", omittedMCP, httpBody)
		}

		status, wokenHTTP := eventsToolDispatch(t, dispatcher, http.MethodGet,
			"/api/v1/notify/events?after=0&woken=7", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET with woken answered %d; body %s", status, wokenHTTP)
		}
		if !bytes.Equal(wokenHTTP, httpBody) {
			t.Errorf("HTTP body with positive woken = %s, want same as %s", wokenHTTP, httpBody)
		}
		isError, wokenMCP := eventsToolMCPCall(t, dispatcher, 5, map[string]any{"after": 0, "woken": 7})
		if isError {
			t.Fatalf("MCP notify.events with positive woken reported error: %s", wokenMCP)
		}
		if wokenMCP != string(httpBody) {
			t.Errorf("MCP body with positive woken = %s, want same as %s", wokenMCP, httpBody)
		}

		status, pushedHTTP := eventsToolDispatch(t, dispatcher, http.MethodGet,
			"/api/v1/notify/events?after=0&pushed=7", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET with pushed answered %d; body %s", status, pushedHTTP)
		}
		if !bytes.Equal(pushedHTTP, httpBody) {
			t.Errorf("HTTP body with positive pushed = %s, want same as %s", pushedHTTP, httpBody)
		}
		isError, pushedMCP := eventsToolMCPCall(t, dispatcher, 9, map[string]any{"after": 0, "pushed": 7})
		if isError {
			t.Fatalf("MCP notify.events with positive pushed reported error: %s", pushedMCP)
		}
		if pushedMCP != string(httpBody) {
			t.Errorf("MCP body with positive pushed = %s, want same as %s", pushedMCP, httpBody)
		}

		status, zeroHTTP := eventsToolDispatch(t, dispatcher, http.MethodGet,
			"/api/v1/notify/events?after=0&woken=0", nil, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("GET with woken=0 answered %d; body %s", status, zeroHTTP)
		}
		var zeroProblem struct {
			Type   string `json:"type"`
			Status int    `json:"status"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(zeroHTTP, &zeroProblem); err != nil {
			t.Fatalf("decode HTTP woken=0 problem %s: %v", zeroHTTP, err)
		}
		if zeroProblem.Type != "urn:devflow:invalid-argument" || zeroProblem.Status != http.StatusBadRequest {
			t.Errorf("GET woken=0 problem = %+v, want invalid-argument 400", zeroProblem)
		}
		if !strings.Contains(zeroProblem.Detail, "woken") {
			t.Errorf("GET woken=0 detail = %q, want it to name woken", zeroProblem.Detail)
		}
		isError, zeroMCP := eventsToolMCPCall(t, dispatcher, 6, map[string]any{"after": 0, "woken": 0})
		if !isError {
			t.Fatalf("MCP notify.events with woken=0 reported success: %s", zeroMCP)
		}
		var zeroMCPProblem struct {
			Type   string `json:"type"`
			Status int    `json:"status"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal([]byte(zeroMCP), &zeroMCPProblem); err != nil {
			t.Fatalf("decode MCP woken=0 problem %q: %v", zeroMCP, err)
		}
		if zeroMCPProblem.Type != "urn:devflow:invalid-argument" || zeroMCPProblem.Status != http.StatusBadRequest {
			t.Errorf("MCP woken=0 problem = %+v, want invalid-argument 400", zeroMCPProblem)
		}
		if !strings.Contains(zeroMCPProblem.Detail, "woken") {
			t.Errorf("MCP woken=0 detail = %q, want it to name woken", zeroMCPProblem.Detail)
		}

		for _, pushed := range []int{0, -1} {
			path := fmt.Sprintf("/api/v1/notify/events?after=0&pushed=%d", pushed)
			invalidStatus, invalidHTTP := eventsToolDispatch(t, dispatcher, http.MethodGet, path, nil, nil)
			if invalidStatus != http.StatusBadRequest {
				t.Fatalf("GET with pushed=%d answered %d; body %s", pushed, invalidStatus, invalidHTTP)
			}
			var pushedProblem struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(invalidHTTP, &pushedProblem); err != nil {
				t.Fatalf("decode HTTP pushed=%d problem %s: %v", pushed, invalidHTTP, err)
			}
			if pushedProblem.Type != "urn:devflow:invalid-argument" || pushedProblem.Status != http.StatusBadRequest {
				t.Errorf("GET pushed=%d problem = %+v, want invalid-argument 400", pushed, pushedProblem)
			}
			if !strings.Contains(pushedProblem.Detail, "pushed") {
				t.Errorf("GET pushed=%d detail = %q, want it to name pushed", pushed, pushedProblem.Detail)
			}
			invalidIsError, invalidMCP := eventsToolMCPCall(t, dispatcher, 11+pushed, map[string]any{"after": 0, "pushed": pushed})
			if !invalidIsError {
				t.Fatalf("MCP notify.events with pushed=%d reported success: %s", pushed, invalidMCP)
			}
			var pushedMCPProblem struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal([]byte(invalidMCP), &pushedMCPProblem); err != nil {
				t.Fatalf("decode MCP pushed=%d problem %q: %v", pushed, invalidMCP, err)
			}
			if pushedMCPProblem.Type != "urn:devflow:invalid-argument" || pushedMCPProblem.Status != http.StatusBadRequest {
				t.Errorf("MCP pushed=%d problem = %+v, want invalid-argument 400", pushed, pushedMCPProblem)
			}
			if !strings.Contains(pushedMCPProblem.Detail, "pushed") {
				t.Errorf("MCP pushed=%d detail = %q, want it to name pushed", pushed, pushedMCPProblem.Detail)
			}
		}

		status, emptyHTTP := eventsToolDispatch(t, dispatcher, http.MethodGet,
			fmt.Sprintf("/api/v1/notify/events?after=%d", number), nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /api/v1/notify/events?after=%d answered %d; body %s", number, status, emptyHTTP)
		}
		if got := string(emptyHTTP); got != `{"notifications":[],"wake":false}` {
			t.Errorf("empty HTTP response = %s, want {\"notifications\":[],\"wake\":false}", got)
		}
		isError, emptyMCP := eventsToolMCPCall(t, dispatcher, 3, map[string]any{"after": number})
		if isError {
			t.Fatalf("MCP empty notify.events reported error: %s", emptyMCP)
		}
		if emptyMCP != string(emptyHTTP) {
			t.Errorf("empty HTTP body %s differs from MCP body %s", emptyHTTP, emptyMCP)
		}

		status, resetHTTP := eventsToolDispatch(t, dispatcher, http.MethodGet,
			fmt.Sprintf("/api/v1/notify/events?after=%d", number+1), nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /api/v1/notify/events?after=%d answered %d; body %s", number+1, status, resetHTTP)
		}
		if got := string(resetHTTP); got != `{"notifications":[],"reset":true,"wake":false}` {
			t.Errorf("reset HTTP response = %s, want {\"notifications\":[],\"reset\":true,\"wake\":false}", got)
		}
		isError, resetMCP := eventsToolMCPCall(t, dispatcher, 8, map[string]any{"after": number + 1})
		if isError {
			t.Fatalf("MCP reset notify.events reported error: %s", resetMCP)
		}
		if resetMCP != string(resetHTTP) {
			t.Errorf("reset HTTP body %s differs from MCP body %s", resetHTTP, resetMCP)
		}

		if removedStatus, oldBody := eventsToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/list", nil, nil); removedStatus != http.StatusNotFound {
			t.Errorf("GET removed /api/v1/notify/list answered %d, want 404; body %s", removedStatus, oldBody)
		}
		encoded, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      7,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "notify.list",
				"arguments": map[string]any{},
			},
		})
		if err != nil {
			t.Fatalf("marshal removed tool request: %v", err)
		}
		status, removedToolBody := eventsToolDispatch(t, dispatcher, http.MethodPost, "/mcp", map[string]string{
			"Content-Type":         "application/json",
			"Accept":               "application/json, text/event-stream",
			"MCP-Protocol-Version": "2025-11-25",
		}, encoded)
		if status != http.StatusOK {
			t.Fatalf("POST /mcp for removed tool answered %d, want 200; body %s", status, removedToolBody)
		}
		var rawResponse map[string]json.RawMessage
		if err := json.Unmarshal(removedToolBody, &rawResponse); err != nil {
			t.Fatalf("decode removed tool JSON-RPC answer: %v; body %s", err, removedToolBody)
		}
		removedRefused := len(rawResponse["error"]) > 0 && string(rawResponse["error"]) != "null"
		if !removedRefused {
			var result struct {
				IsError bool `json:"isError"`
			}
			if err := json.Unmarshal(rawResponse["result"], &result); err != nil || !result.IsError {
				t.Errorf("calling removed notify.list was not refused: %s", removedToolBody)
			}
		}
	})
}

// TestEventsHTTPAndMCPTypeErrors checks that non-integer after, woken and
// pushed are rejected as invalid-argument before reaching the handler, and
// that the handler rejects invalid values with a detail naming the parameter.
func TestEventsHTTPAndMCPTypeErrors(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(7, "engineer-1")

	withEventsToolHTTPAssembly(t, f.clock, f.assembly, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
		for _, path := range []string{
			"/api/v1/notify/events?after=bad",
			"/api/v1/notify/events?woken=bad",
			"/api/v1/notify/events?pushed=bad",
		} {
			status, httpBody := eventsToolDispatch(t, dispatcher, http.MethodGet, path, nil, nil)
			if status != http.StatusBadRequest {
				t.Fatalf("GET %s answered %d, want 400; body %s", path, status, httpBody)
			}
			var httpProblem struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(httpBody, &httpProblem); err != nil {
				t.Fatalf("decode HTTP problem %s: %v", httpBody, err)
			}
			if httpProblem.Type != "urn:devflow:invalid-argument" || httpProblem.Status != http.StatusBadRequest {
				t.Errorf("GET %s problem = %+v, want invalid-argument 400", path, httpProblem)
			}
			if httpProblem.Detail != "" {
				t.Errorf("GET %s problem detail = %q, want empty", path, httpProblem.Detail)
			}
			if bytes.Contains(httpBody, []byte(`"reset"`)) {
				t.Errorf("GET %s error body %s includes reset, want omitted", path, httpBody)
			}
		}

		for _, arguments := range []map[string]any{
			{"after": "bad"},
			{"woken": "bad"},
			{"pushed": "bad"},
		} {
			isError, mcpBody := eventsToolMCPCall(t, dispatcher, 2, arguments)
			if !isError {
				t.Fatalf("MCP notify.events with arguments %v reported success: %s", arguments, mcpBody)
			}
			var mcpProblem struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal([]byte(mcpBody), &mcpProblem); err != nil {
				t.Fatalf("decode MCP problem %q: %v", mcpBody, err)
			}
			if mcpProblem.Type != "urn:devflow:invalid-argument" || mcpProblem.Status != http.StatusBadRequest {
				t.Errorf("MCP problem with %v = %+v, want invalid-argument 400", arguments, mcpProblem)
			}
			if mcpProblem.Detail != "" {
				t.Errorf("MCP problem detail with %v = %q, want empty", arguments, mcpProblem.Detail)
			}
			if strings.Contains(mcpBody, `"reset"`) {
				t.Errorf("MCP problem with %v = %s includes reset, want omitted", arguments, mcpBody)
			}
		}

		for _, tc := range []struct {
			path     string
			wantWord string
		}{
			{path: "/api/v1/notify/events?after=-1", wantWord: "after"},
			{path: "/api/v1/notify/events?woken=-1", wantWord: "woken"},
			{path: "/api/v1/notify/events?woken=0", wantWord: "woken"},
			{path: "/api/v1/notify/events?pushed=-1", wantWord: "pushed"},
			{path: "/api/v1/notify/events?pushed=0", wantWord: "pushed"},
		} {
			status, httpBody := eventsToolDispatch(t, dispatcher, http.MethodGet, tc.path, nil, nil)
			if status != http.StatusBadRequest {
				t.Fatalf("GET %s answered %d, want 400; body %s", tc.path, status, httpBody)
			}
			var problem struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(httpBody, &problem); err != nil {
				t.Fatalf("decode problem %s: %v", httpBody, err)
			}
			if problem.Type != "urn:devflow:invalid-argument" || problem.Status != http.StatusBadRequest {
				t.Errorf("GET %s problem = %+v, want invalid-argument 400", tc.path, problem)
			}
			if !strings.Contains(problem.Detail, tc.wantWord) {
				t.Errorf("GET %s detail = %q, want it to name %s", tc.path, problem.Detail, tc.wantWord)
			}
		}

		for _, tc := range []struct {
			key  string
			word string
		}{
			{key: "woken", word: "woken"},
			{key: "pushed", word: "pushed"},
		} {
			for _, value := range []int{0, -1} {
				isError, invalidMCP := eventsToolMCPCall(t, dispatcher, 3, map[string]any{tc.key: value})
				if !isError {
					t.Fatalf("MCP notify.events with %s=%d reported success: %s", tc.key, value, invalidMCP)
				}
				var invalidProblem struct {
					Type   string `json:"type"`
					Status int    `json:"status"`
					Detail string `json:"detail"`
				}
				if err := json.Unmarshal([]byte(invalidMCP), &invalidProblem); err != nil {
					t.Fatalf("decode MCP problem %q: %v", invalidMCP, err)
				}
				if invalidProblem.Type != "urn:devflow:invalid-argument" || invalidProblem.Status != http.StatusBadRequest {
					t.Errorf("MCP invalid %s=%d problem = %+v, want invalid-argument 400", tc.key, value, invalidProblem)
				}
				if !strings.Contains(invalidProblem.Detail, tc.word) {
					t.Errorf("MCP invalid %s=%d detail = %q, want it to name %s", tc.key, value, invalidProblem.Detail, tc.word)
				}
			}
		}
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after invalid arguments = %d, want 0", count)
		}

		for _, tc := range []struct {
			after    int64
			wantBody string
		}{
			{after: 0, wantBody: `{"notifications":[],"wake":false}`},
			{after: 1, wantBody: `{"notifications":[],"reset":true,"wake":false}`},
		} {
			status, httpBody := eventsToolDispatch(t, dispatcher, http.MethodGet,
				fmt.Sprintf("/api/v1/notify/events?after=%d", tc.after), nil, nil)
			if status != http.StatusOK {
				t.Fatalf("GET after=%d answered %d, want 200; body %s", tc.after, status, httpBody)
			}
			if got := string(httpBody); got != tc.wantBody {
				t.Errorf("HTTP after=%d body = %s, want %s", tc.after, got, tc.wantBody)
			}
			isError, mcpBody := eventsToolMCPCall(t, dispatcher, 4, map[string]any{"after": tc.after})
			if isError {
				t.Fatalf("MCP notify.events after=%d reported error: %s", tc.after, mcpBody)
			}
			if mcpBody != string(httpBody) {
				t.Errorf("HTTP after=%d body %s differs from MCP body %s", tc.after, httpBody, mcpBody)
			}
		}
	})
}

// TestEventsHTTPHandlerErrors checks that ordinary handler errors answer as
// internal problem documents and Require's not-registered error answers 401,
// with no notify_reads row written.
func TestEventsHTTPHandlerErrors(t *testing.T) {
	t.Parallel()
	t.Run("internal error", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(7, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{7, 8}})
		withEventsToolHTTPAssembly(t, f.clock, f.assembly, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
			status, body := eventsToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/events?after=0", nil, nil)
			if status != http.StatusInternalServerError {
				t.Fatalf("GET with missing recipient name answered %d, want 500; body %s", status, body)
			}
			var problem struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(body, &problem); err != nil {
				t.Fatalf("decode problem %s: %v", body, err)
			}
			if problem.Type != "urn:devflow:internal" || problem.Status != http.StatusInternalServerError {
				t.Errorf("problem = %+v, want urn:devflow:internal 500", problem)
			}
			if problem.Detail == "" {
				t.Errorf("problem detail is empty; body %s", body)
			}
		})
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after internal error = %d, want 0", count)
		}
	})
	t.Run("not registered", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(7, "engineer-1")
		f.session.setRequireErr(apperr.New(apperr.NotRegistered, "session is not registered"))
		withEventsToolHTTPAssembly(t, f.clock, f.assembly, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
			status, body := eventsToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/events", nil, nil)
			if status != http.StatusUnauthorized {
				t.Fatalf("GET with not-registered session answered %d, want 401; body %s", status, body)
			}
			var problem struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(body, &problem); err != nil {
				t.Fatalf("decode problem %s: %v", body, err)
			}
			if problem.Type != "urn:devflow:not-registered" || problem.Status != http.StatusUnauthorized {
				t.Errorf("problem = %+v, want urn:devflow:not-registered 401", problem)
			}
		})
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after not-registered error = %d, want 0", count)
		}
	})
}

// TestEventsWokenConfirm checks that a woken matching a wake sent within the
// last five minutes restores the wake state only after a committed query,
// while missing, mismatched, expired and zero woken values leave state alone.
func TestEventsWokenConfirm(t *testing.T) {
	t.Parallel()

	t.Run("matching latest number restores wake after commit", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		peer := f.usePeers(true)
		first := f.seed(t, eventsToolSeed{Text: "one", Recipients: []session.SessionID{1}})
		second := f.seed(t, eventsToolSeed{Text: "two", Recipients: []session.SessionID{1}})
		state := f.mod.wakeState()
		state.recordSuccess(1, 61)
		state.recordSuccess(1, 62)
		state.markIneffective(1, "send")
		if got := f.mod.wakeStatus(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status before confirm = %q, want %q", got, WakeIneffective)
		}

		confirmed := f.query(t, notifyEventsInput{Woken: wokenPtr(62)})
		if !confirmed.Wake || confirmed.ReportPeersAddress {
			t.Fatalf("wake/report after woken=62 = %v/%v, want true/false", confirmed.Wake, confirmed.ReportPeersAddress)
		}
		if got := eventsToolNumbers(confirmed); !slices.Equal(got, []int64{first, second}) {
			t.Errorf("woken changed notification numbers to %v, want [%d %d]", got, first, second)
		}
		body := eventsToolMarshal(t, confirmed)
		if !bytes.Contains(body, []byte(`"wake":true`)) || bytes.Contains(body, []byte(`"report_peers_address"`)) {
			t.Errorf("confirmed response = %s, want wake true and no report_peers_address", body)
		}
		if peer.MembersCalls() != 0 || peer.SendCalls() != 0 {
			t.Errorf("confirmation listed/sent %d/%d times, want 0/0", peer.MembersCalls(), peer.SendCalls())
		}
		if got := f.session.peersAddressCallCount(); got != 1 {
			t.Errorf("PeersAddress calls = %d, want 1 in the query transaction", got)
		}
		if handle := f.session.lastPeersAddressHandle(); handle == nil || handle != f.session.lastRequireHandle() {
			t.Errorf("PeersAddress handle %p, want Require transaction %p", handle, f.session.lastRequireHandle())
		}
		if _, ok := eventsQueriedAt(t, f.db, 1); !ok {
			t.Error("notify_reads row for caller was not written")
		}
	})

	t.Run("matching earlier number in window restores", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		f.usePeers(true)
		state := f.mod.wakeState()
		state.recordSuccess(1, 61)
		state.recordSuccess(1, 62)
		state.markIneffective(1, "send")

		out := f.query(t, notifyEventsInput{Woken: wokenPtr(61)})
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report after woken=61 = %v/%v, want true/false", out.Wake, out.ReportPeersAddress)
		}
	})

	t.Run("omitted and mismatched woken do not restore", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		f.usePeers(true)
		state := f.mod.wakeState()
		state.recordSuccess(1, 61)
		state.markIneffective(1, "send")

		for _, in := range []notifyEventsInput{
			{},
			{Woken: wokenPtr(99)},
		} {
			out := f.query(t, in)
			if out.Wake || out.ReportPeersAddress {
				t.Errorf("query %+v wake/report = %v/%v, want false/false", in, out.Wake, out.ReportPeersAddress)
			}
		}
		if got := f.mod.wakeStatus(1, "addr-1"); got != WakeIneffective {
			t.Errorf("status after unrelated queries = %q, want %q", got, WakeIneffective)
		}
		if !f.mod.matchWakeNumber(1, 61) {
			t.Error("unrelated queries cleared the pending confirmation window")
		}
	})

	t.Run("expired woken does not restore", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		f.usePeers(true)
		f.mod.wakeState().recordSuccess(1, 61)
		f.clock.Advance(6 * time.Minute)

		out := f.query(t, notifyEventsInput{Woken: wokenPtr(61)})
		if out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report after expired woken = %v/%v, want false/false", out.Wake, out.ReportPeersAddress)
		}
		if got := f.mod.wakeStatus(1, "addr-1"); got != WakeIneffective {
			t.Errorf("status after expired woken = %q, want %q", got, WakeIneffective)
		}
	})

	t.Run("zero woken follows N1 validation and does not restore", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		f.usePeers(true)
		state := f.mod.wakeState()
		state.recordSuccess(1, 61)
		state.markIneffective(1, "send")

		out, err := f.mod.events(t.Context(), notifyEventsInput{Woken: wokenPtr(0)})
		if err == nil {
			t.Fatal("notify.events with woken=0 returned no error")
		}
		var problem *apperr.Error
		if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
			t.Fatalf("error = %v, want invalid-argument", err)
		}
		if out.Wake || out.ReportPeersAddress || out.Notifications != nil {
			t.Errorf("zero woken output = %+v, want zero", out)
		}
		if got := f.mod.wakeStatus(1, "addr-1"); got != WakeIneffective {
			t.Errorf("status after woken=0 = %q, want %q", got, WakeIneffective)
		}
	})

	t.Run("rolled back query does not confirm", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		peer := f.usePeers(true)
		state := f.mod.wakeState()
		state.recordSuccess(1, 61)
		state.markIneffective(1, "send")
		sentinel := errors.New("address read failed")
		f.session.setPeersAddressErr(sentinel)

		if _, err := f.mod.events(t.Context(), notifyEventsInput{Woken: wokenPtr(61)}); !errors.Is(err, sentinel) {
			t.Fatalf("error = %v, want %v", err, sentinel)
		}
		if got := f.mod.wakeStatus(1, "addr-1"); got != WakeIneffective {
			t.Errorf("status after rollback = %q, want %q", got, WakeIneffective)
		}
		if !f.mod.matchWakeNumber(1, 61) {
			t.Error("rolled back query cleared the confirmation window")
		}
		if peer.MembersCalls() != 0 || peer.SendCalls() != 0 {
			t.Errorf("rolled back query listed/sent %d/%d times, want 0/0", peer.MembersCalls(), peer.SendCalls())
		}
	})
}

// TestEventsAddressRecovery checks the query-side address checks: changed
// addresses clear old invalid state, a matching invalid address triggers one
// restricted post-commit listing with the request context, and absent,
// failing, already-listed or unregistered cases keep the invalid state.
func TestEventsAddressRecovery(t *testing.T) {
	t.Parallel()

	t.Run("post-commit listing recovers address", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "a1")
		peer := f.usePeers(true)
		peer.SetMembers("a1")
		f.invalidateAddress(1, "a1")
		type queryKey struct{}
		ctx := context.WithValue(t.Context(), queryKey{}, "request-marker")

		out, err := f.mod.events(ctx, notifyEventsInput{})
		if err != nil {
			t.Fatalf("notify.events: %v", err)
		}
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report after recovery = %v/%v, want true/false", out.Wake, out.ReportPeersAddress)
		}
		if f.mod.wakeAddresses().addressInvalid(1, "a1") {
			t.Error("address is still invalid after appearing in the listing")
		}
		if peer.MembersCalls() != 1 || peer.SendCalls() != 0 {
			t.Fatalf("Members/Send calls = %d/%d, want 1/0", peer.MembersCalls(), peer.SendCalls())
		}
		contexts := peer.MembersContexts()
		if len(contexts) != 1 || contexts[0].Value(queryKey{}) != "request-marker" {
			t.Errorf("Members contexts = %v, want one with the request context", contexts)
		}
		if listed := peer.Listed(); len(listed) != 1 || !listed[0].Equal(f.clock.Now()) {
			t.Errorf("listed times = %v, want one at %v", listed, f.clock.Now())
		}
		if got := f.session.peersAddressCallCount(); got != 1 {
			t.Errorf("PeersAddress calls = %d, want 1", got)
		}
		if handle := f.session.lastPeersAddressHandle(); handle == nil || handle != f.session.lastRequireHandle() {
			t.Errorf("PeersAddress handle %p, want Require write transaction %p", handle, f.session.lastRequireHandle())
		}
		if got := f.session.peersAddressesCallCount(); got == 0 {
			t.Error("PeersAddresses was not called by the post-commit listing")
		}
		if handle := f.session.lastPeersAddressesHandle(); handle == nil || handle == f.session.lastRequireHandle() {
			t.Errorf("listing PeersAddresses handle %p must be a transaction outside the query write transaction %p",
				handle, f.session.lastRequireHandle())
		}
	})

	t.Run("absent address stays invalid and reports", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "a1")
		peer := f.usePeers(true)
		peer.SetMembers()
		f.invalidateAddress(1, "a1")

		out := f.query(t, notifyEventsInput{})
		if out.Wake || !out.ReportPeersAddress {
			t.Fatalf("wake/report = %v/%v, want false/true", out.Wake, out.ReportPeersAddress)
		}
		if body := string(eventsToolMarshal(t, out)); body != `{"notifications":[],"wake":false,"report_peers_address":true}` {
			t.Errorf("response = %s, want exact empty with report_peers_address", body)
		}
		if peer.MembersCalls() != 1 || peer.SendCalls() != 0 {
			t.Errorf("Members/Send calls = %d/%d, want 1/0", peer.MembersCalls(), peer.SendCalls())
		}
		if !f.mod.wakeAddresses().addressInvalid(1, "a1") {
			t.Error("address was cleared although it was absent from the listing")
		}
	})

	t.Run("listing error keeps invalid and hides address in logs", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "secret-address-1")
		peer := f.usePeers(true)
		peer.SetMembersErr(errors.New("members unavailable"))
		f.invalidateAddress(1, "secret-address-1")
		number := f.seed(t, eventsToolSeed{Text: "body", Recipients: []session.SessionID{1}})
		before := eventsNotificationRows(t, f.db)

		out := f.query(t, notifyEventsInput{})
		if out.Wake || !out.ReportPeersAddress {
			t.Fatalf("wake/report = %v/%v, want false/true", out.Wake, out.ReportPeersAddress)
		}
		if got := eventsToolNumbers(out); !slices.Equal(got, []int64{number}) {
			t.Errorf("page numbers = %v, want [%d]", got, number)
		}
		if body := eventsToolMarshal(t, out); !bytes.Contains(body, []byte(`"report_peers_address":true`)) {
			t.Errorf("response = %s, want report_peers_address true", body)
		}
		if peer.MembersCalls() != 1 {
			t.Errorf("Members calls = %d, want 1", peer.MembersCalls())
		}
		if !strings.Contains(f.logs.String(), "peers topic listing failed") {
			t.Errorf("logs do not record the listing failure: %s", f.logs.String())
		}
		requireLogsHide(t, f.logs, "secret-address-1")
		if !f.mod.wakeAddresses().addressInvalid(1, "secret-address-1") {
			t.Error("address was cleared after a failed listing")
		}
		if after := eventsNotificationRows(t, f.db); !reflect.DeepEqual(after, before) {
			t.Errorf("notifications changed during failed recovery listing")
		}
	})

	t.Run("listing at most once per minute", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "a1")
		peer := f.usePeers(true)
		peer.SetMembers()
		f.invalidateAddress(1, "a1")

		first := f.query(t, notifyEventsInput{})
		if first.Wake || !first.ReportPeersAddress {
			t.Fatalf("first wake/report = %v/%v, want false/true", first.Wake, first.ReportPeersAddress)
		}
		if peer.MembersCalls() != 1 {
			t.Fatalf("Members calls after first query = %d, want 1", peer.MembersCalls())
		}

		peer.SetMembers("a1")
		second := f.query(t, notifyEventsInput{})
		if second.Wake || !second.ReportPeersAddress {
			t.Fatalf("second wake/report within minute = %v/%v, want false/true", second.Wake, second.ReportPeersAddress)
		}
		if peer.MembersCalls() != 1 {
			t.Errorf("Members calls within minute = %d, want 1", peer.MembersCalls())
		}

		f.clock.Advance(time.Minute)
		third := f.query(t, notifyEventsInput{})
		if !third.Wake || third.ReportPeersAddress {
			t.Fatalf("third wake/report after minute = %v/%v, want true/false", third.Wake, third.ReportPeersAddress)
		}
		if peer.MembersCalls() != 2 {
			t.Errorf("Members calls after minute = %d, want 2", peer.MembersCalls())
		}
	})

	t.Run("changed address clears old session invalid state", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "old-address")
		peer := f.usePeers(true)
		f.invalidateAddress(1, "old-address")
		f.session.setAddress(1, "new-address")

		out := f.query(t, notifyEventsInput{})
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report after address change = %v/%v, want true/false", out.Wake, out.ReportPeersAddress)
		}
		if peer.MembersCalls() != 0 {
			t.Errorf("Members calls after address change = %d, want 0", peer.MembersCalls())
		}
		if !f.mod.wakeAddresses().addressInvalid(1, "old-address") {
			t.Error("old address-level invalid state was cleared")
		}
		if _, ok := f.mod.wakeAddresses().sessionInvalid[1]; ok {
			t.Error("old session invalid record was not cleared")
		}
		if f.mod.wakeAddresses().addressInvalid(1, "new-address") {
			t.Error("new address must not inherit invalid state")
		}
	})

	t.Run("unregistered does not list or report", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "a1")
		peer := f.usePeers(false)
		f.invalidateAddress(1, "a1")

		out := f.query(t, notifyEventsInput{})
		if out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report unregistered = %v/%v, want false/false", out.Wake, out.ReportPeersAddress)
		}
		if body := string(eventsToolMarshal(t, out)); body != `{"notifications":[],"wake":false}` {
			t.Errorf("response = %s, want exact empty without report_peers_address", body)
		}
		if peer.MembersCalls() != 0 || peer.SendCalls() != 0 {
			t.Errorf("Members/Send calls = %d/%d, want 0/0", peer.MembersCalls(), peer.SendCalls())
		}
		if !f.mod.wakeAddresses().addressInvalid(1, "a1") {
			t.Error("invalid state changed while unregistered")
		}
	})

	t.Run("no saved address", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.session.setAddress(1, "")
		peer := f.usePeers(true)

		out := f.query(t, notifyEventsInput{})
		if out.Wake || out.ReportPeersAddress || peer.MembersCalls() != 0 {
			t.Fatalf("wake/report/list = %v/%v/%d, want false/false/0",
				out.Wake, out.ReportPeersAddress, peer.MembersCalls())
		}
	})
}

func attachWakeExecutor(t *testing.T, f *eventsToolFixture) {
	t.Helper()
	f.mod.wake = newWakeExecutor(f.mod)
	f.mod.background = []background{f.mod.wake}
	f.mod.Start(t.Context())
	t.Cleanup(f.mod.Stop)
	waitWakeFor(t, "wake executor idle after start", f.mod.Idle)
}

// TestEventsQueryRecoveryBackgroundDelivery checks a query-triggered listing
// returns without waiting for unbound re-report delivery, which runs on the
// executor with its context, and Idle stays false while the listing blocks.
func TestEventsQueryRecoveryBackgroundDelivery(t *testing.T) {
	t.Parallel()

	t.Run("blocked unbound send does not block query", func(t *testing.T) {
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "bound@b")
		peer := f.usePeers(true)
		peer.SetMembers("bound@b")
		attachWakeExecutor(t, f)

		f.session.setAddress(1, "a1")
		f.invalidateAddress(1, "a1")
		peer.SetMembers("a1", "free-secret@b")
		f.clock.Advance(time.Minute)
		waitWakeFor(t, "wake executor idle after minute", f.mod.Idle)

		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseSend := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseSend)
		peer.setSendHook(func() {
			close(entered)
			<-release
		})
		type requestKey struct{}
		reqCtx, cancelReq := context.WithCancel(context.WithValue(t.Context(), requestKey{}, "query-request"))
		defer cancelReq()

		type result struct {
			out notifyEventsOutput
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := f.mod.events(reqCtx, notifyEventsInput{})
			done <- result{out: out, err: err}
		}()
		var got result
		select {
		case got = <-done:
		case <-time.After(wakeWaitLimit):
			t.Fatal("notify.events waited for the unbound re-report send")
		}
		if got.err != nil {
			t.Fatalf("notify.events: %v", got.err)
		}
		if !got.out.Wake || got.out.ReportPeersAddress {
			t.Fatalf("wake/report after recovery = %v/%v, want true/false",
				got.out.Wake, got.out.ReportPeersAddress)
		}
		select {
		case <-entered:
		case <-time.After(wakeWaitLimit):
			t.Fatal("background re-report send did not start")
		}
		if f.mod.Idle() {
			t.Fatal("module Idle is true during blocked re-report send")
		}
		cancelReq()
		releaseSend()
		waitWakeFor(t, "background re-report sent", func() bool {
			return len(peer.Sent()) == 1
		})
		waitWakeFor(t, "idle after re-report", f.mod.Idle)
		sent := peer.Sent()
		if len(sent) != 1 || sent[0].Address != "free-secret@b" || sent[0].Text != wakeRereportMessage {
			t.Fatalf("sent messages = %+v, want one re-report to free-secret@b", sent)
		}
		contexts := peer.SendContexts()
		if len(contexts) != 1 || contexts[0].Value(requestKey{}) != nil {
			t.Fatalf("Send contexts = %v, want background context without request value", contexts)
		}
	})

	t.Run("unbound handoff stays inside active listing", func(t *testing.T) {
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "a1")
		peer := f.usePeers(true)
		peer.SetMembers("a1", "free@b")
		f.invalidateAddress(1, "a1")
		f.mod.wake = newWakeExecutor(f.mod)
		f.mod.background = []background{f.mod.wake}
		t.Cleanup(f.mod.Stop)

		var (
			handoffCalled bool
			handoffActive bool
			handoffIdle   bool
		)
		f.mod.wakeAddresses().setUnboundSink(func(addresses []string) {
			handoffCalled = true
			handoffActive = f.mod.wakeAddresses().hasActiveListing()
			handoffIdle = f.mod.Idle()
			f.mod.wake.enqueueUnbound(addresses)
		})
		out := f.query(t, notifyEventsInput{})
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report after recovery = %v/%v, want true/false",
				out.Wake, out.ReportPeersAddress)
		}
		if !handoffCalled || !handoffActive {
			t.Fatalf("unbound handoff called=%v activeListing=%v, want both true", handoffCalled, handoffActive)
		}
		if handoffIdle {
			t.Fatal("module Idle is true during unbound handoff")
		}
		if f.mod.Idle() {
			t.Fatal("module Idle is true with unbound re-report pending handoff")
		}
	})

	t.Run("blocked query listing marks module busy", func(t *testing.T) {
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "a1")
		peer := f.usePeers(true)
		peer.SetMembers()
		attachWakeExecutor(t, f)
		if f.mod.wakeAddresses().addressValid(1, "a1") {
			t.Fatal("registration listing did not invalidate absent address")
		}
		f.clock.Advance(time.Minute)
		waitWakeFor(t, "wake executor idle after minute", f.mod.Idle)

		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseListing := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseListing)
		peer.setMembersHook(func() {
			close(entered)
			<-release
		})
		peer.SetMembers("a1")
		done := make(chan error, 1)
		go func() {
			_, err := f.mod.events(t.Context(), notifyEventsInput{})
			done <- err
		}()
		select {
		case <-entered:
		case <-time.After(wakeWaitLimit):
			t.Fatal("query recovery listing did not start")
		}
		select {
		case err := <-done:
			t.Fatalf("notify.events returned while listing blocked: %v", err)
		default:
		}
		if f.mod.Idle() {
			t.Fatal("module Idle is true during query-triggered listing")
		}
		releaseListing()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("notify.events: %v", err)
			}
		case <-time.After(wakeWaitLimit):
			t.Fatal("notify.events did not finish after listing release")
		}
		waitWakeFor(t, "idle after query listing", f.mod.Idle)
		if !f.mod.wakeAddresses().addressValid(1, "a1") {
			t.Fatal("address remained invalid after listing contained it")
		}
	})
}

// TestEventsWakeAndReport checks the wake and report_peers_address flags across
// registered, unregistered, ineffective, empty and peers-disabled states, and
// that a query neither triggers wake sends nor never reads the saved address
// when peers are disabled.
func TestEventsWakeAndReport(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		registered  bool
		ineffective bool
		wantWake    bool
	}{
		{name: "registered valid active", registered: true, wantWake: true},
		{name: "unregistered valid", registered: false, wantWake: false},
		{name: "registered ineffective", registered: true, ineffective: true, wantWake: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newEventsToolFixture(t)
			f.setCallerWithAddress(1, "engineer-1", "addr-1")
			peer := f.usePeers(tc.registered)
			if tc.ineffective {
				state := f.mod.wakeState()
				state.recordSuccess(1, 61)
				state.markIneffective(1, "send")
			}

			out := f.query(t, notifyEventsInput{})
			if out.Wake != tc.wantWake || out.ReportPeersAddress {
				t.Fatalf("wake/report = %v/%v, want %v/false", out.Wake, out.ReportPeersAddress, tc.wantWake)
			}
			body := eventsToolMarshal(t, out)
			if tc.wantWake != bytes.Contains(body, []byte(`"wake":true`)) {
				t.Errorf("response %s wake does not match %v", body, tc.wantWake)
			}
			if bytes.Contains(body, []byte(`"report_peers_address"`)) {
				t.Errorf("response %s includes report_peers_address", body)
			}
			if peer.MembersCalls() != 0 || peer.SendCalls() != 0 {
				t.Errorf("Members/Send calls = %d/%d, want 0/0", peer.MembersCalls(), peer.SendCalls())
			}
			if peer.SendCalls() != 0 && len(peer.Sent()) != 0 {
				t.Errorf("query sent %d peers messages", len(peer.Sent()))
			}
		})
	}

	t.Run("empty response exact with peers enabled", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "")
		f.usePeers(true)

		out := f.query(t, notifyEventsInput{})
		if got := string(eventsToolMarshal(t, out)); got != `{"notifications":[],"wake":false}` {
			t.Errorf("empty response = %s, want exact empty", got)
		}
	})

	t.Run("peers disabled does not read address or report", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")

		out := f.query(t, notifyEventsInput{})
		if got := string(eventsToolMarshal(t, out)); got != `{"notifications":[],"wake":false}` {
			t.Errorf("peers-disabled response = %s, want exact empty", got)
		}
		if got := f.session.peersAddressCallCount(); got != 0 {
			t.Errorf("PeersAddress calls with peers disabled = %d, want 0", got)
		}
	})

	t.Run("query does not send wakes", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		peer := f.usePeers(true)
		number := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})

		out := f.query(t, notifyEventsInput{})
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report = %v/%v, want true/false", out.Wake, out.ReportPeersAddress)
		}
		if got := eventsToolNumbers(out); !slices.Equal(got, []int64{number}) {
			t.Errorf("numbers = %v, want [%d]", got, number)
		}
		if peer.SendCalls() != 0 || peer.MembersCalls() != 0 {
			t.Errorf("Members/Send calls = %d/%d, want 0/0", peer.MembersCalls(), peer.SendCalls())
		}
	})
}

// TestEventsClosedAnomaliesWithWake checks that closed_anomalies batching and
// train/delayed projections coexist with woken confirmation and address
// recovery in one query without changing stored rows or notification bodies.
func TestEventsClosedAnomaliesWithWake(t *testing.T) {
	t.Parallel()

	t.Run("coexists with woken and address recovery", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "a1")
		peer := f.usePeers(true)
		peer.SetMembers("a1")
		f.invalidateAddress(1, "a1")
		state := f.mod.wakeState()
		state.recordSuccess(1, 61)
		state.markIneffective(1, "send")
		fake := &fakeAnomalyStates{closed: []int64{9}}
		f.mod.SetAnomalyStates(fake)
		anomaly := f.seed(t, eventsToolSeed{
			Event:      recipients.EventAnomaly,
			Text:       "anomaly body",
			Anomalies:  []int64{4, 9},
			Recipients: []session.SessionID{1},
		})
		train := f.seed(t, eventsToolSeed{
			Text:       "train body",
			Train:      &storedTrainMetadata{Target: "main", EventID: 12, SegmentID: 34},
			Delayed:    true,
			Recipients: []session.SessionID{1},
		})
		before := eventsNotificationRows(t, f.db)
		type queryKey struct{}
		ctx := context.WithValue(t.Context(), queryKey{}, "req")

		out, err := f.mod.events(ctx, notifyEventsInput{After: afterPtr(0), Woken: wokenPtr(61)})
		if err != nil {
			t.Fatalf("notify.events: %v", err)
		}
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report = %v/%v, want true/false", out.Wake, out.ReportPeersAddress)
		}
		if got := eventsToolNumbers(out); !slices.Equal(got, []int64{anomaly, train}) {
			t.Fatalf("numbers = %v, want [%d %d]", got, anomaly, train)
		}
		gotAnomaly := out.Notifications[0]
		if !slices.Equal(gotAnomaly.ClosedAnomalies, []int64{9}) {
			t.Errorf("ClosedAnomalies = %v, want [9]", gotAnomaly.ClosedAnomalies)
		}
		if !slices.Equal(gotAnomaly.Anomalies, []int64{4, 9}) || gotAnomaly.Text != "anomaly body" {
			t.Errorf("anomaly notification = %+v, want anomalies [4 9] and unchanged text", gotAnomaly)
		}
		gotTrain := out.Notifications[1]
		if gotTrain.Train == nil || gotTrain.Train.Target != "main" || gotTrain.Train.EventID != 12 ||
			gotTrain.Train.SegmentID != 34 || !gotTrain.Delayed || gotTrain.ClosedAnomalies != nil {
			t.Errorf("train notification = %+v, want train main/12/34 delayed and no closed_anomalies", gotTrain)
		}
		calls, lastTx, lastIDs := fake.snapshot()
		if calls != 1 || lastTx != f.session.lastRequireHandle() || !slices.Equal(lastIDs, []int64{4, 9}) {
			t.Errorf("Closed call = (calls=%d, tx=%p, ids=%v), want (1, %p, [4 9])",
				calls, lastTx, lastIDs, f.session.lastRequireHandle())
		}
		if peer.MembersCalls() != 1 || peer.SendCalls() != 0 {
			t.Errorf("Members/Send calls = %d/%d, want 1/0", peer.MembersCalls(), peer.SendCalls())
		}
		contexts := peer.MembersContexts()
		if len(contexts) != 1 || contexts[0].Value(queryKey{}) != "req" {
			t.Errorf("Members contexts = %v, want one with request context", contexts)
		}
		if after := eventsNotificationRows(t, f.db); !reflect.DeepEqual(after, before) {
			t.Errorf("query changed stored notifications")
		}
	})

	t.Run("unset omits closed_anomalies while wake works", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "a1")
		peer := f.usePeers(true)
		peer.SetMembers("a1")
		f.invalidateAddress(1, "a1")
		state := f.mod.wakeState()
		state.recordSuccess(1, 61)
		state.markIneffective(1, "send")
		f.seed(t, eventsToolSeed{
			Event:      recipients.EventAnomaly,
			Text:       "anomaly body",
			Anomalies:  []int64{4, 9},
			Recipients: []session.SessionID{1},
		})

		out := f.query(t, notifyEventsInput{Woken: wokenPtr(61)})
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report = %v/%v, want true/false", out.Wake, out.ReportPeersAddress)
		}
		if len(out.Notifications) != 1 || out.Notifications[0].ClosedAnomalies != nil {
			t.Fatalf("notifications = %+v, want no closed_anomalies without an implementation", out.Notifications)
		}
		raw, err := json.Marshal(out.Notifications[0])
		if err != nil {
			t.Fatalf("marshal notification: %v", err)
		}
		if bytes.Contains(raw, []byte("closed_anomalies")) {
			t.Errorf("notification JSON = %s, must omit closed_anomalies", raw)
		}
		if peer.MembersCalls() != 1 {
			t.Errorf("Members calls = %d, want 1", peer.MembersCalls())
		}
	})

	t.Run("listing error still returns committed page", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "hidden-address")
		peer := f.usePeers(true)
		peer.SetMembersErr(errors.New("members unavailable"))
		f.invalidateAddress(1, "hidden-address")
		fake := &fakeAnomalyStates{closed: []int64{9}}
		f.mod.SetAnomalyStates(fake)
		number := f.seed(t, eventsToolSeed{
			Event:      recipients.EventAnomaly,
			Text:       "anomaly body",
			Anomalies:  []int64{4, 9},
			Recipients: []session.SessionID{1},
		})
		before := eventsNotificationRows(t, f.db)

		out, err := f.mod.events(t.Context(), notifyEventsInput{})
		if err != nil {
			t.Fatalf("notify.events with failed listing: %v", err)
		}
		if got := eventsToolNumbers(out); !slices.Equal(got, []int64{number}) {
			t.Fatalf("numbers = %v, want [%d]", got, number)
		}
		if out.Wake || !out.ReportPeersAddress {
			t.Fatalf("wake/report = %v/%v, want false/true", out.Wake, out.ReportPeersAddress)
		}
		if !slices.Equal(out.Notifications[0].ClosedAnomalies, []int64{9}) {
			t.Errorf("ClosedAnomalies = %v, want [9]", out.Notifications[0].ClosedAnomalies)
		}
		calls, _, _ := fake.snapshot()
		if calls != 1 {
			t.Errorf("Closed calls = %d, want 1", calls)
		}
		requireLogsHide(t, f.logs, "hidden-address")
		if !strings.Contains(f.logs.String(), "peers topic listing failed") {
			t.Errorf("logs do not record the listing failure: %s", f.logs.String())
		}
		if after := eventsNotificationRows(t, f.db); !reflect.DeepEqual(after, before) {
			t.Errorf("query changed stored notifications")
		}
		if _, ok := eventsQueriedAt(t, f.db, 1); !ok {
			t.Error("notify_reads row was not written")
		}
	})
}
