package notify

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/config"
	cfgjson "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/mcp"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type listToolFixture struct {
	db      *gorm.DB
	clock   *testclock.Clock
	session *fakeSession
	mod     *module
}

func newListToolFixture(t *testing.T) *listToolFixture {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	handle := dbtest.Open(t, Module(Options{Clock: clk, Retention: time.Hour}))
	sess := &fakeSession{}
	return &listToolFixture{
		db:      handle,
		clock:   clk,
		session: sess,
		mod: &module{
			clock:     clk,
			retention: time.Hour,
			db:        handle,
			external:  &fakeExternal{},
			session:   sess,
			ledger:    &fakeLedger{},
		},
	}
}

func (f *listToolFixture) setCaller(id session.SessionID, name string) {
	f.session.setCaller(session.Caller{
		Session: session.Session{ID: id, Name: name},
		Key:     name,
	})
	f.session.putName(id, name)
}

type listToolSeed struct {
	Event      string
	At         time.Time
	Text       string
	Project    string
	Item       *storedItem
	ItemID     ledger.ItemID
	Anomalies  []int64
	Recipients []session.SessionID
}

func (f *listToolFixture) seed(t *testing.T, seed listToolSeed) int64 {
	t.Helper()
	event := seed.Event
	if event == "" {
		event = recipients.EventUnitLanded
	}
	at := seed.At
	if at.IsZero() {
		at = f.clock.Now()
	}
	text := seed.Text
	if text == "" {
		text = "notification body"
	}
	data, err := json.Marshal(storedData{
		Project:   seed.Project,
		Item:      seed.Item,
		Anomalies: seed.Anomalies,
	})
	if err != nil {
		t.Fatalf("marshal stored data: %v", err)
	}
	var number int64
	if err := f.db.Raw(
		`INSERT INTO notifications (project_id, item_id, event, at, text, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING number`,
		0, int64(seed.ItemID), event, at, text, string(data), f.clock.Now(),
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

func (f *listToolFixture) list(t *testing.T, after int64) notifyListOutput {
	t.Helper()
	out, err := f.mod.list(t.Context(), notifyListInput{After: after})
	if err != nil {
		t.Fatalf("notify.list(after=%d): %v", after, err)
	}
	return out
}

func listToolMarshal(t *testing.T, out notifyListOutput) []byte {
	t.Helper()
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal notify.list output: %v", err)
	}
	return body
}

func listToolNumbers(out notifyListOutput) []int64 {
	numbers := make([]int64, len(out.Notifications))
	for i, notification := range out.Notifications {
		numbers[i] = notification.Number
	}
	return numbers
}

// TestListEmptyAndNotifications checks that an empty database returns an empty
// response immediately and that saved notifications include last and more.
func TestListEmptyAndNotifications(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")

	before := f.clock.Now()
	out, err := f.mod.list(t.Context(), notifyListInput{})
	if err != nil {
		t.Fatalf("notify.list on empty database: %v", err)
	}
	if got := string(listToolMarshal(t, out)); got != `{"notifications":[]}` {
		t.Errorf("empty response = %s, want {\"notifications\":[]}", got)
	}
	if out.Last != nil || out.More != nil {
		t.Errorf("empty response last/more = %v/%v, want both absent", out.Last, out.More)
	}
	if f.session.requireCallCount() != 1 || f.session.namesCallCount() != 0 {
		t.Errorf("Require/Names calls = %d/%d, want 1/0",
			f.session.requireCallCount(), f.session.namesCallCount())
	}
	if !f.clock.Now().Equal(before) {
		t.Errorf("clock changed from %v to %v during query", before, f.clock.Now())
	}

	f.session.putName(2, "architect")
	f.seed(t, listToolSeed{Recipients: []session.SessionID{2}})
	other := f.list(t, 0)
	if got := string(listToolMarshal(t, other)); got != `{"notifications":[]}` {
		t.Errorf("response when only other sessions have notifications = %s, want empty", got)
	}

	at := time.Date(2026, 12, 16, 7, 2, 10, 0, time.UTC)
	number := f.seed(t, listToolSeed{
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
	present := f.list(t, 0)
	if got := listToolNumbers(present); !slices.Equal(got, []int64{number}) {
		t.Fatalf("notification numbers = %v, want [%d]", got, number)
	}
	if present.Last == nil || *present.Last != number {
		t.Errorf("last = %v, want %d", present.Last, number)
	}
	if present.More == nil || *present.More {
		t.Errorf("more = %v, want false", present.More)
	}
	body := listToolMarshal(t, present)
	if !bytes.Contains(body, []byte(`"more":false`)) {
		t.Errorf("response %s does not contain \"more\":false", body)
	}
	if !bytes.Contains(body, []byte(fmt.Sprintf(`"last":%d`, number))) {
		t.Errorf("response %s does not contain last %d", body, number)
	}
}

// TestListPaginationAndCursor checks pagination across the 100-item limit and
// that repeating the same after returns the same page.
func TestListPaginationAndCursor(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")
	for i := range 105 {
		f.seed(t, listToolSeed{
			Text:       fmt.Sprintf("body-%03d", i),
			Recipients: []session.SessionID{1},
		})
	}

	first := f.list(t, 0)
	if len(first.Notifications) != 100 {
		t.Fatalf("first page has %d notifications, want 100", len(first.Notifications))
	}
	if first.Last == nil || *first.Last != 100 {
		t.Fatalf("first page last = %v, want 100", first.Last)
	}
	if first.More == nil || !*first.More {
		t.Fatalf("first page more = %v, want true", first.More)
	}

	second := f.list(t, *first.Last)
	if len(second.Notifications) != 5 {
		t.Fatalf("second page has %d notifications, want 5", len(second.Notifications))
	}
	if second.Last == nil || *second.Last != 105 {
		t.Fatalf("second page last = %v, want 105", second.Last)
	}
	if second.More == nil || *second.More {
		t.Fatalf("second page more = %v, want false", second.More)
	}

	combined := make([]int64, 0, 105)
	combined = append(combined, listToolNumbers(first)...)
	combined = append(combined, listToolNumbers(second)...)
	want := make([]int64, 105)
	for i := range want {
		want[i] = int64(i + 1)
	}
	if !slices.Equal(combined, want) {
		t.Fatalf("combined numbers = %v, want %v", combined, want)
	}

	againA := f.list(t, 10)
	againB := f.list(t, 10)
	if !bytes.Equal(listToolMarshal(t, againA), listToolMarshal(t, againB)) {
		t.Errorf("repeating after=10 returned different pages")
	}

	end := f.list(t, *second.Last)
	if got := string(listToolMarshal(t, end)); got != `{"notifications":[]}` {
		t.Errorf("final empty page = %s, want {\"notifications\":[]}", got)
	}
	if end.Last != nil || end.More != nil {
		t.Errorf("final empty page last/more = %v/%v, want both absent", end.Last, end.More)
	}
}

// TestListMoreOnlyOtherSessions checks that more is false when only other
// sessions have later notifications.
func TestListMoreOnlyOtherSessions(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.putName(2, "architect")
	f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	f.seed(t, listToolSeed{Recipients: []session.SessionID{2}})
	third := f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	f.seed(t, listToolSeed{Recipients: []session.SessionID{2}})

	out := f.list(t, 0)
	if got := listToolNumbers(out); !slices.Equal(got, []int64{1, third}) {
		t.Fatalf("numbers = %v, want [1 %d]", got, third)
	}
	if out.Last == nil || *out.Last != third {
		t.Errorf("last = %v, want %d", out.Last, third)
	}
	if out.More == nil || *out.More {
		t.Errorf("more = %v, want false when later notifications belong to another session", out.More)
	}
}

// TestListAfterBoundaries checks after values equal to, above and far above
// the largest existing notification number.
func TestListAfterBoundaries(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")

	empty := f.list(t, 50)
	if got := string(listToolMarshal(t, empty)); got != `{"notifications":[]}` {
		t.Fatalf("new database after=50 response = %s, want empty", got)
	}

	first := f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	afterLarge := f.list(t, 50)
	if got := listToolNumbers(afterLarge); !slices.Equal(got, []int64{first}) {
		t.Fatalf("after=50 on max %d returned %v, want [%d]", first, got, first)
	}
	afterEqual := f.list(t, first)
	if got := string(listToolMarshal(t, afterEqual)); got != `{"notifications":[]}` {
		t.Fatalf("after=max response = %s, want empty", got)
	}
	afterZero := f.list(t, 0)
	if !bytes.Equal(listToolMarshal(t, afterLarge), listToolMarshal(t, afterZero)) {
		t.Errorf("after larger than max and after=0 returned different pages")
	}

	second := f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	afterMax := f.list(t, second)
	if got := string(listToolMarshal(t, afterMax)); got != `{"notifications":[]}` {
		t.Fatalf("after=max %d response = %s, want empty", second, got)
	}
	afterHuge := f.list(t, 1000)
	if got := listToolNumbers(afterHuge); !slices.Equal(got, []int64{first, second}) {
		t.Fatalf("after=1000 returned %v, want [%d %d]", got, first, second)
	}
}

// TestListAfterAboveSessionMaximum checks that after is compared with the
// largest notification number overall rather than the caller's own largest.
func TestListAfterAboveSessionMaximum(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.putName(2, "architect")
	f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	second := f.seed(t, listToolSeed{Recipients: []session.SessionID{2}})

	out := f.list(t, second)
	if got := string(listToolMarshal(t, out)); got != `{"notifications":[]}` {
		t.Errorf("response after=%d = %s, want {\"notifications\":[]}", second, got)
	}
	if out.Last != nil || out.More != nil {
		t.Errorf("last/more = %v/%v, want both absent", out.Last, out.More)
	}
}

// TestListQueryAfterSave checks that a notification saved after a query is
// returned by the next query.
func TestListQueryAfterSave(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")

	first := f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	got := f.list(t, 0)
	if numbers := listToolNumbers(got); !slices.Equal(numbers, []int64{first}) {
		t.Fatalf("first query numbers = %v, want [%d]", numbers, first)
	}
	second := f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	next := f.list(t, first)
	if numbers := listToolNumbers(next); !slices.Equal(numbers, []int64{second}) {
		t.Fatalf("query after save numbers = %v, want [%d]", numbers, second)
	}
}

// TestListRequireErrorsAndNegativeAfter checks that Require errors take
// precedence over argument validation and that negative after is rejected.
func TestListRequireErrorsAndNegativeAfter(t *testing.T) {
	t.Parallel()
	for _, code := range []apperr.Code{
		apperr.NoSessionKey,
		apperr.NotRegistered,
		apperr.TakenOver,
	} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			f := newListToolFixture(t)
			f.setCaller(1, "engineer-1")
			f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
			want := apperr.New(code, "failed to identify caller")
			f.session.setRequireErr(want)

			for _, after := range []int64{0, -1} {
				out, err := f.mod.list(t.Context(), notifyListInput{After: after})
				if !errors.Is(err, want) {
					t.Fatalf("error with after=%d = %v, want the Require error", after, err)
				}
				if len(out.Notifications) != 0 || out.Last != nil || out.More != nil {
					t.Errorf("response with after=%d = %+v, want no notifications, last or more", after, out)
				}
			}
			if f.session.namesCallCount() != 0 {
				t.Errorf("Names was called %d times on Require error", f.session.namesCallCount())
			}
		})
	}

	t.Run("negative after", func(t *testing.T) {
		t.Parallel()
		f := newListToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
		out, err := f.mod.list(t.Context(), notifyListInput{After: -1})
		if err == nil {
			t.Fatal("notify.list with negative after returned no error")
		}
		var problem *apperr.Error
		if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
			t.Fatalf("error = %v, want invalid-argument", err)
		}
		if !strings.Contains(problem.Detail, "after") {
			t.Errorf("detail = %q, want it to name after", problem.Detail)
		}
		if len(out.Notifications) != 0 {
			t.Errorf("response has %d notifications on negative after", len(out.Notifications))
		}
		if f.session.namesCallCount() != 0 {
			t.Errorf("Names was called %d times on negative after", f.session.namesCallCount())
		}
	})

	t.Run("names error", func(t *testing.T) {
		t.Parallel()
		f := newListToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
		want := errors.New("Names failed")
		f.session.setNamesErr(want)
		out, err := f.mod.list(t.Context(), notifyListInput{})
		if !errors.Is(err, want) {
			t.Fatalf("error = %v, want the Names error", err)
		}
		if len(out.Notifications) != 0 {
			t.Errorf("response has %d notifications on Names error", len(out.Notifications))
		}
	})
}

// TestListUsesOneReadTransaction checks that Require and Names receive the same
// read transaction handle.
func TestListUsesOneReadTransaction(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.setNames(map[session.SessionID]string{
		1: "engineer-1",
		2: "architect",
	})
	f.seed(t, listToolSeed{Recipients: []session.SessionID{2, 1}})

	out := f.list(t, 0)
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
	if f.session.requireCallCount() != 1 || f.session.namesCallCount() != 1 {
		t.Errorf("Require/Names calls = %d/%d, want 1/1",
			f.session.requireCallCount(), f.session.namesCallCount())
	}
	if got := f.session.lastNamesIDs(); !slices.Equal(got, []session.SessionID{1, 2}) {
		t.Errorf("Names ids = %v, want [1 2]", got)
	}
}

// TestListSnapshotComesFromRequireTransaction checks that a query reads the
// snapshot established inside Require's transaction rather than later commits.
func TestListSnapshotComesFromRequireTransaction(t *testing.T) {
	t.Parallel()
	for _, after := range []int64{0, 2} {
		t.Run(fmt.Sprintf("after=%d", after), func(t *testing.T) {
			t.Parallel()
			f := newListToolFixture(t)
			f.setCaller(1, "engineer-1")
			f.session.putName(2, "architect")
			first := f.seed(t, listToolSeed{
				Text:       "first",
				Recipients: []session.SessionID{1, 2},
			})
			if first != 1 {
				t.Fatalf("first notification number = %d, want 1", first)
			}
			var commitOnce sync.Once
			var second int64
			f.session.setRequireHook(func(_ context.Context, tx *gorm.DB) {
				commitOnce.Do(func() {
					var snapshot int64
					if err := tx.Raw(`SELECT COALESCE(MAX(number), 0) FROM notifications`).Scan(&snapshot).Error; err != nil {
						t.Fatalf("read snapshot through Require transaction: %v", err)
					}
					if snapshot != first {
						t.Fatalf("snapshot maximum = %d, want %d", snapshot, first)
					}
					second = commitSecondNotificationAndDeleteFirst(t, f.db, 1, first, f.clock.Now())
					if second != 2 {
						t.Fatalf("second notification number = %d, want 2", second)
					}
				})
			})

			out := f.list(t, after)
			if got := listToolNumbers(out); !slices.Equal(got, []int64{first}) {
				t.Fatalf("query after=%d numbers = %v, want [%d]", after, got, first)
			}
			if got := out.Notifications[0].Recipients; !slices.Equal(got, []string{"engineer-1", "architect"}) {
				t.Errorf("recipients = %v, want [engineer-1 architect]", got)
			}
			if out.Last == nil || *out.Last != first {
				t.Errorf("last = %v, want %d", out.Last, first)
			}
			if out.More == nil || *out.More {
				t.Errorf("more = %v, want false", out.More)
			}

			f.session.setRequireHook(nil)
			later := f.list(t, 0)
			if got := listToolNumbers(later); !slices.Equal(got, []int64{second}) {
				t.Errorf("later query numbers = %v, want [%d]", got, second)
			}
		})
	}
}

func commitSecondNotificationAndDeleteFirst(
	t *testing.T,
	handle *gorm.DB,
	recipient session.SessionID,
	first int64,
	at time.Time,
) int64 {
	t.Helper()
	ctx := t.Context()
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("read sql.DB: %v", err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatalf("open second connection: %v", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, sql.ErrConnDone) {
			t.Errorf("close second connection: %v", closeErr)
		}
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin second write transaction: %v", err)
	}
	committed := false
	defer func() {
		if !committed {
			if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
				t.Errorf("rollback second write transaction: %v", rollbackErr)
			}
		}
	}()
	result, err := tx.ExecContext(ctx,
		`INSERT INTO notifications (project_id, item_id, event, at, text, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		0, 0, recipients.EventUnitLanded, at, "second", `{}`, at)
	if err != nil {
		t.Fatalf("insert second notification: %v", err)
	}
	number, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("read second notification number: %v", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
		int64(recipient), number); err != nil {
		t.Fatalf("insert second recipient: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM notifications WHERE number = ?`, first); err != nil {
		t.Fatalf("delete first notification: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit second write transaction: %v", err)
	}
	committed = true
	return number
}

// TestListPassesRequestContextToRequire checks that the handler passes the
// request context to Require.
func TestListPassesRequestContextToRequire(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")
	type contextKey struct{}
	key := contextKey{}
	ctx := context.WithValue(t.Context(), key, "requester")
	if _, err := f.mod.list(ctx, notifyListInput{}); err != nil {
		t.Fatalf("notify.list: %v", err)
	}
	requireCtx := f.session.lastRequireContext()
	if requireCtx == nil {
		t.Fatal("Require did not receive a context")
	}
	if got := requireCtx.Value(key); got != "requester" {
		t.Errorf("Require context value = %v, want requester", got)
	}
}

// TestListUnaffectedByUncommittedWriter checks that an uncommitted write on
// another connection is not visible to a query.
func TestListUnaffectedByUncommittedWriter(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")
	committed := f.seed(t, listToolSeed{
		Text:       "committed",
		Recipients: []session.SessionID{1},
	})

	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("read sql.DB: %v", err)
	}
	conn, err := sqlDB.Conn(t.Context())
	if err != nil {
		t.Fatalf("open second connection: %v", err)
	}
	otherTx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("begin other write transaction: %v", err)
	}
	t.Cleanup(func() {
		if rollbackErr := otherTx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			t.Errorf("rollback other write transaction: %v", rollbackErr)
		}
		if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, sql.ErrConnDone) {
			t.Errorf("close second connection: %v", closeErr)
		}
	})

	at := f.clock.Now()
	result, err := otherTx.ExecContext(t.Context(),
		`INSERT INTO notifications (project_id, item_id, event, at, text, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		0, 0, recipients.EventUnitLanded, at, "uncommitted", `{}`, at)
	if err != nil {
		t.Fatalf("insert uncommitted notification: %v", err)
	}
	number, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("read uncommitted notification number: %v", err)
	}
	if _, execErr := otherTx.ExecContext(t.Context(),
		`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
		int64(1), number); execErr != nil {
		t.Fatalf("insert uncommitted recipient: %v", execErr)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := f.mod.list(ctx, notifyListInput{})
	if err != nil {
		t.Fatalf("notify.list with uncommitted writer: %v", err)
	}
	if got := listToolNumbers(out); !slices.Equal(got, []int64{committed}) {
		t.Fatalf("numbers = %v, want [%d] from committed rows only", got, committed)
	}
	if bytes.Contains(listToolMarshal(t, out), []byte("uncommitted")) {
		t.Errorf("response includes the uncommitted notification")
	}
}

// TestListConcurrentQueries checks that concurrent queries on one session
// each return their own pages.
func TestListConcurrentQueries(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")
	for range 20 {
		f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	}

	ctx := t.Context()
	errCh := make(chan error, 21)
	var wg sync.WaitGroup
	for after := range 21 {
		wg.Add(1)
		go func(after int64) {
			defer wg.Done()
			out, err := f.mod.list(ctx, notifyListInput{After: after})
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
			if got := listToolNumbers(out); !slices.Equal(got, want) {
				errCh <- fmt.Errorf("after %d: numbers = %v, want %v", after, got, want)
				return
			}
			if len(want) == 0 {
				body, marshalErr := json.Marshal(out)
				if marshalErr != nil {
					errCh <- fmt.Errorf("after %d: marshal: %w", after, marshalErr)
					return
				}
				if string(body) != `{"notifications":[]}` || out.Last != nil || out.More != nil {
					errCh <- fmt.Errorf("after %d: empty response = %s last/more %v/%v",
						after, body, out.Last, out.More)
				}
				return
			}
			if out.Last == nil || *out.Last != want[len(want)-1] {
				errCh <- fmt.Errorf("after %d: last = %v, want %d", after, out.Last, want[len(want)-1])
			}
			if out.More == nil || *out.More {
				errCh <- fmt.Errorf("after %d: more = %v, want false", after, out.More)
			}
		}(int64(after))
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

// TestListLeavesDatabaseUnchanged checks that a query leaves the database
// unchanged.
func TestListLeavesDatabaseUnchanged(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})
	f.seed(t, listToolSeed{Recipients: []session.SessionID{1}})

	before := dbtest.Dump(t, f.db)
	if out, err := f.mod.list(t.Context(), notifyListInput{}); err != nil {
		t.Fatalf("notify.list: %v", err)
	} else if len(out.Notifications) != 2 {
		t.Fatalf("notifications = %d, want 2", len(out.Notifications))
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Fatalf("database changed during notify.list\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func listToolConfigModule(t *testing.T) core.Module {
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
		Name:      "list-tool-config",
		Resources: []any{testDefaultsDocument{body: body}},
	}
}

func withListToolHTTPAssembly(
	t *testing.T,
	clk *testclock.Clock,
	handle *gorm.DB,
	sess *fakeSession,
	action func(context.Context, speedhttp.Dispatcher),
) {
	t.Helper()
	reg := core.New()
	reg.Register(config.Module())
	reg.Register(cfgjson.Module())
	reg.Register(speedhttp.Module())
	reg.Register(mcp.Module())
	reg.Register(testProviderModule("test-db", (*db.Database)(nil), &fakeDatabase{handle: handle}))
	reg.Register(testProviderModule("test-external", (*external.Service)(nil), &fakeExternal{}))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), sess))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), &fakeLedger{}))
	reg.Register(listToolConfigModule(t))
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
			"list-tool-config",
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

func listToolDispatch(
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

type listToolMCPResponse struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func listToolMCPRPC(t *testing.T, dispatcher speedhttp.Dispatcher, body map[string]any) listToolMCPResponse {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal JSON-RPC request: %v", err)
	}
	status, responseBody := listToolDispatch(t, dispatcher, http.MethodPost, "/mcp", map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"MCP-Protocol-Version": "2025-11-25",
	}, encoded)
	if status != http.StatusOK {
		t.Fatalf("POST /mcp answered %d, want 200; body %s", status, responseBody)
	}
	var decoded listToolMCPResponse
	if err := json.Unmarshal(responseBody, &decoded); err != nil {
		t.Fatalf("decode JSON-RPC answer: %v; body %s", err, responseBody)
	}
	if len(decoded.Error) > 0 && string(decoded.Error) != "null" {
		t.Fatalf("JSON-RPC answer carries error %s", decoded.Error)
	}
	return decoded
}

func listToolMCPCall(
	t *testing.T,
	dispatcher speedhttp.Dispatcher,
	id int,
	arguments map[string]any,
) (bool, string) {
	t.Helper()
	response := listToolMCPRPC(t, dispatcher, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "notify.list",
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

// TestListHTTPAndMCP checks that HTTP and MCP return the same notifications
// with and without after.
func TestListHTTPAndMCP(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(7, "engineer-1")
	f.session.putName(8, "architect")
	number := f.seed(t, listToolSeed{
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

	withListToolHTTPAssembly(t, f.clock, f.db, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
		listResponse := listToolMCPRPC(t, dispatcher, map[string]any{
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
			} `json:"tools"`
		}
		if err := json.Unmarshal(listResponse.Result, &listed); err != nil {
			t.Fatalf("decode tools/list: %v; result %s", err, listResponse.Result)
		}
		var tool *struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		}
		for i := range listed.Tools {
			if listed.Tools[i].Name == "notify.list" {
				tool = &listed.Tools[i]
				break
			}
		}
		if tool == nil {
			t.Fatalf("tools/list returned %+v, want notify.list", listed.Tools)
		}
		for _, want := range []string{"Immediately return", "after", "last", "empty list"} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("tool description %q does not mention %q", tool.Description, want)
			}
		}
		for _, malformed := range []string{"notifications.last", "query.When", "more.When"} {
			if strings.Contains(tool.Description, malformed) {
				t.Errorf("tool description %q joins sentences without a space at %q", tool.Description, malformed)
			}
		}
		properties, _ := tool.InputSchema["properties"].(map[string]any)
		afterProperty, ok := properties["after"].(map[string]any)
		if !ok {
			t.Fatalf("tool input properties = %v, want after", properties)
		}
		if afterProperty["type"] != "integer" {
			t.Errorf("after property type = %v, want integer", afterProperty["type"])
		}
		if _, ok := properties["body"]; ok {
			t.Errorf("tool input properties include body: %v", properties)
		}
		if required, _ := tool.InputSchema["required"].([]any); slices.Contains(required, any("after")) {
			t.Errorf("tool required = %v, want after optional", required)
		}

		status, httpBody := listToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/list?after=0", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /api/v1/notify/list answered %d; body %s", status, httpBody)
		}
		var output struct {
			Notifications []struct {
				Number int64 `json:"number"`
			} `json:"notifications"`
			Last *int64 `json:"last"`
			More *bool  `json:"more"`
		}
		if err := json.Unmarshal(httpBody, &output); err != nil {
			t.Fatalf("decode HTTP response %s: %v", httpBody, err)
		}
		if len(output.Notifications) != 1 || output.Notifications[0].Number != number {
			t.Errorf("HTTP notifications = %+v, want one with number %d", output.Notifications, number)
		}
		if output.Last == nil || *output.Last != number || output.More == nil || *output.More {
			t.Errorf("HTTP last/more = %v/%v, want %d/false", output.Last, output.More, number)
		}
		isError, mcpBody := listToolMCPCall(t, dispatcher, 2, map[string]any{"after": 0})
		if isError {
			t.Fatalf("MCP notify.list reported error: %s", mcpBody)
		}
		if mcpBody != string(httpBody) {
			t.Errorf("HTTP body %s differs from MCP body %s", httpBody, mcpBody)
		}

		status, omittedHTTP := listToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/list", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /api/v1/notify/list without after answered %d; body %s", status, omittedHTTP)
		}
		if !bytes.Equal(omittedHTTP, httpBody) {
			t.Errorf("HTTP body without after = %s, want same as after=0 body %s", omittedHTTP, httpBody)
		}
		if !bytes.Contains(omittedHTTP, []byte(fmt.Sprintf(`"number":%d`, number))) {
			t.Errorf("HTTP response without after %s does not contain notification %d", omittedHTTP, number)
		}
		isError, omittedMCP := listToolMCPCall(t, dispatcher, 4, map[string]any{})
		if isError {
			t.Fatalf("MCP notify.list without after reported error: %s", omittedMCP)
		}
		if omittedMCP != string(httpBody) {
			t.Errorf("MCP body without after = %s, want same as after=0 body %s", omittedMCP, httpBody)
		}

		status, emptyHTTP := listToolDispatch(t, dispatcher, http.MethodGet,
			fmt.Sprintf("/api/v1/notify/list?after=%d", number), nil, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /api/v1/notify/list?after=%d answered %d; body %s", number, status, emptyHTTP)
		}
		if got := string(emptyHTTP); got != `{"notifications":[]}` {
			t.Errorf("empty HTTP response = %s, want {\"notifications\":[]}", got)
		}
		isError, emptyMCP := listToolMCPCall(t, dispatcher, 3, map[string]any{"after": number})
		if isError {
			t.Fatalf("MCP empty notify.list reported error: %s", emptyMCP)
		}
		if emptyMCP != string(emptyHTTP) {
			t.Errorf("empty HTTP body %s differs from MCP body %s", emptyHTTP, emptyMCP)
		}
	})
}

// TestListHTTPAndMCPAfterTypeError checks that a non-integer after is rejected
// as invalid-argument before reaching the handler.
func TestListHTTPAndMCPAfterTypeError(t *testing.T) {
	t.Parallel()
	f := newListToolFixture(t)
	f.setCaller(7, "engineer-1")

	withListToolHTTPAssembly(t, f.clock, f.db, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
		status, httpBody := listToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/list?after=bad", nil, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("GET with non-integer after answered %d, want 400; body %s", status, httpBody)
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
			t.Errorf("HTTP problem = %+v, want invalid-argument 400", httpProblem)
		}
		if httpProblem.Detail != "" {
			t.Errorf("HTTP problem detail = %q, want empty", httpProblem.Detail)
		}

		isError, mcpBody := listToolMCPCall(t, dispatcher, 2, map[string]any{"after": "bad"})
		if !isError {
			t.Fatalf("MCP notify.list with non-integer after reported success: %s", mcpBody)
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
			t.Errorf("MCP problem = %+v, want invalid-argument 400", mcpProblem)
		}
		if mcpProblem.Detail != "" {
			t.Errorf("MCP problem detail = %q, want empty", mcpProblem.Detail)
		}
	})
}

// TestListHTTPHandlerErrors checks that ordinary handler errors answer as
// internal problem documents and Require's not-registered error answers 401.
func TestListHTTPHandlerErrors(t *testing.T) {
	t.Parallel()
	t.Run("internal error", func(t *testing.T) {
		t.Parallel()
		f := newListToolFixture(t)
		f.setCaller(7, "engineer-1")
		f.seed(t, listToolSeed{Recipients: []session.SessionID{7, 8}})
		withListToolHTTPAssembly(t, f.clock, f.db, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
			status, body := listToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/list?after=0", nil, nil)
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
	})
	t.Run("not registered", func(t *testing.T) {
		t.Parallel()
		f := newListToolFixture(t)
		f.setCaller(7, "engineer-1")
		f.session.setRequireErr(apperr.New(apperr.NotRegistered, "session is not registered"))
		withListToolHTTPAssembly(t, f.clock, f.db, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
			status, body := listToolDispatch(t, dispatcher, http.MethodGet, "/api/v1/notify/list", nil, nil)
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
	})
}
