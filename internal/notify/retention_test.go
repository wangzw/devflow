package notify

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var retentionBase = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

type retentionRecipientRow struct {
	Number    int64
	SessionID session.SessionID
}

func insertRetentionNotification(t *testing.T, db *gorm.DB, event string, at, createdAt time.Time, recipients ...session.SessionID) int64 {
	t.Helper()
	var number int64
	if err := db.Raw(
		"INSERT INTO notifications (event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?) RETURNING number",
		event, at, "body", "{}", createdAt,
	).Scan(&number).Error; err != nil {
		t.Fatalf("insert notification: %v", err)
	}
	for _, id := range recipients {
		if err := db.Exec(
			"INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)",
			id, number,
		).Error; err != nil {
			t.Fatalf("insert recipient %d for notification %d: %v", id, number, err)
		}
	}
	return number
}

func retentionRecipients(t *testing.T, db *gorm.DB) []retentionRecipientRow {
	t.Helper()
	var rows []retentionRecipientRow
	if err := db.Raw(
		"SELECT number, session_id FROM notification_recipients ORDER BY number, session_id",
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read recipients: %v", err)
	}
	return rows
}

func waitRetentionFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

// TestRetentionDeletesExpiredNotifications checks that deleteExpired removes notifications exactly at or past the retention period with their recipients and keeps younger rows.
func TestRetentionDeletesExpiredNotifications(t *testing.T) {
	t.Parallel()
	clk := testclock.New(retentionBase)
	db := dbtest.Open(t, Module(Options{}))
	m := &module{clock: clk, retention: 2 * time.Hour, db: db}

	at := retentionBase.Add(-time.Hour)
	n1 := insertRetentionNotification(t, db, "anomaly", at, retentionBase.Add(-2*time.Hour), 10, 20)
	n2 := insertRetentionNotification(t, db, "anomaly", at, retentionBase.Add(-2*time.Hour+time.Second), 30)
	n3 := insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase.Add(-5*time.Hour), 40, 50)
	n4 := insertRetentionNotification(t, db, "anomaly", retentionBase.Add(-100*24*time.Hour), retentionBase, 60)
	n5 := insertRetentionNotification(t, db, "anomaly", at, retentionBase.Add(-time.Hour), 70)

	if n1 != 1 {
		t.Fatalf("first notification number = %d, want 1", n1)
	}
	if n2 != n1+1 || n3 != n2+1 || n4 != n3+1 || n5 != n4+1 {
		t.Fatalf("notification numbers = %d, %d, %d, %d, %d, want consecutive", n1, n2, n3, n4, n5)
	}

	if err := m.deleteExpired(t.Context()); err != nil {
		t.Fatalf("delete expired notifications: %v", err)
	}
	if got, want := notificationNumbers(t, db), []int64{n2, n4, n5}; !slices.Equal(got, want) {
		t.Fatalf("remaining notification numbers = %v, want %v", got, want)
	}
	wantRecipients := []retentionRecipientRow{
		{Number: n2, SessionID: 30},
		{Number: n4, SessionID: 60},
		{Number: n5, SessionID: 70},
	}
	if got := retentionRecipients(t, db); !slices.Equal(got, wantRecipients) {
		t.Fatalf("remaining recipients = %+v, want %+v", got, wantRecipients)
	}

	if err := m.deleteExpired(t.Context()); err != nil {
		t.Fatalf("delete with nothing expired: %v", err)
	}
	if got, want := notificationNumbers(t, db), []int64{n2, n4, n5}; !slices.Equal(got, want) {
		t.Fatalf("notification numbers after empty run = %v, want %v", got, want)
	}
	if got := retentionRecipients(t, db); !slices.Equal(got, wantRecipients) {
		t.Fatalf("recipients after empty run = %+v, want %+v", got, wantRecipients)
	}
}

// TestRetentionNumbersContinueAfterDeletingAll checks that raw inserts keep increasing notification numbers after every expired row is deleted.
func TestRetentionNumbersContinueAfterDeletingAll(t *testing.T) {
	t.Parallel()
	clk := testclock.New(retentionBase)
	db := dbtest.Open(t, Module(Options{}))
	m := &module{clock: clk, retention: time.Hour, db: db}

	for i := 0; i < 3; i++ {
		insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase.Add(-2*time.Hour), session.SessionID(i+1))
	}
	if err := m.deleteExpired(t.Context()); err != nil {
		t.Fatalf("delete all expired notifications: %v", err)
	}
	if got := notificationNumbers(t, db); len(got) != 0 {
		t.Fatalf("notification numbers after deleting all = %v, want none", got)
	}
	if got := retentionRecipients(t, db); len(got) != 0 {
		t.Fatalf("recipients after deleting all = %+v, want none", got)
	}

	number := insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase, 9)
	if number != 4 {
		t.Fatalf("new notification number after deleting all = %d, want 4", number)
	}
	if got, want := notificationNumbers(t, db), []int64{4}; !slices.Equal(got, want) {
		t.Fatalf("notification numbers after saving again = %v, want %v", got, want)
	}
}

// TestRetentionPublishNumberContinuesAfterDeletingAll checks that Publish assigns the next higher number after deleteExpired removes every stored notification.
func TestRetentionPublishNumberContinuesAfterDeletingAll(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.svc.retention = time.Hour
	for i := 0; i < 3; i++ {
		if _, err := f.publish(t, Notice{
			Event:      recipients.EventDependencyMet,
			Text:       "body",
			Recipients: []session.SessionID{session.SessionID(i + 1)},
		}); err != nil {
			t.Fatalf("Publish %d: %v", i+1, err)
		}
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 3)
	f.clock.Advance(2 * time.Hour)
	if err := f.svc.deleteExpired(t.Context()); err != nil {
		t.Fatalf("deleteExpired: %v", err)
	}
	if got := notificationNumbers(t, f.db); len(got) != 0 {
		t.Fatalf("notification numbers after deleting all = %v, want none", got)
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 3)
	if got := len(streamEntries(t, f.assembly.Log, f.db)); got != 3 {
		t.Fatalf("stream entries after deleting all = %d, want 3", got)
	}
	number, err := f.publish(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "delete then save",
		Recipients: []session.SessionID{9},
	})
	if err != nil {
		t.Fatalf("Publish after deleting all: %v", err)
	}
	if number != 4 {
		t.Fatalf("notification number after deleting all = %d, want 4", number)
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 4)
	if entries := streamEntries(t, f.assembly.Log, f.db); len(entries) != 4 || entries[3].Position != 4 {
		t.Fatalf("stream entries after deleting all and publishing = %+v, want 4 entries ending at 4", entries)
	}
}

// TestRetentionPublishNumberContinuesAfterDeletingNewest checks that Publish keeps increasing after deleteExpired removes only the newest notifications.
func TestRetentionPublishNumberContinuesAfterDeletingNewest(t *testing.T) {
	t.Parallel()
	f := newPublishFixture(t)
	f.svc.retention = time.Hour
	for i := 0; i < 3; i++ {
		if _, err := f.publish(t, Notice{
			Event:      recipients.EventDependencyMet,
			Text:       "body",
			Recipients: []session.SessionID{session.SessionID(i + 1)},
		}); err != nil {
			t.Fatalf("Publish %d: %v", i+1, err)
		}
	}
	old := f.clock.Now().Add(-2 * time.Hour)
	if err := f.db.Exec("UPDATE notifications SET created_at = ? WHERE number > ?", old, 1).Error; err != nil {
		t.Fatalf("age newest notifications: %v", err)
	}
	if err := f.svc.deleteExpired(t.Context()); err != nil {
		t.Fatalf("deleteExpired: %v", err)
	}
	if got := notificationNumbers(t, f.db); !slices.Equal(got, []int64{1}) {
		t.Fatalf("notification numbers after deleting newest = %v, want [1]", got)
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 3)
	if got := len(streamEntries(t, f.assembly.Log, f.db)); got != 3 {
		t.Fatalf("stream entries after deleting newest = %d, want 3", got)
	}
	number, err := f.publish(t, Notice{
		Event:      recipients.EventDependencyMet,
		Text:       "delete then save",
		Recipients: []session.SessionID{9},
	})
	if err != nil {
		t.Fatalf("Publish after deleting newest: %v", err)
	}
	if number != 4 {
		t.Fatalf("notification number after deleting newest = %d, want 4", number)
	}
	requireStreamLatest(t, f.assembly.Log, f.db, 4)
	if entries := streamEntries(t, f.assembly.Log, f.db); len(entries) != 4 || entries[3].Position != 4 {
		t.Fatalf("stream entries after deleting newest and publishing = %+v, want 4 entries ending at 4", entries)
	}
}

// TestRetentionWorkerRunsAtStartAndEachHour checks that the retention loop runs immediately on start and once per hour after the clock advances.
func TestRetentionWorkerRunsAtStartAndEachHour(t *testing.T) {
	t.Parallel()
	clk := testclock.New(retentionBase)
	db := dbtest.Open(t, Module(Options{}))
	m := &module{
		clock:     clk,
		retention: 2 * time.Hour,
		db:        db,
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	expiredNow := insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase.Add(-2*time.Hour), 1)
	expiresNextHour := insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase.Add(-2*time.Hour+time.Second), 2)
	expiresInTwoHours := insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase.Add(-30*time.Minute), 3)

	loop := newRetention(m)
	if !loop.Idle() {
		t.Fatal("retention loop is not idle before Start")
	}
	m.background = []background{loop}
	t.Cleanup(m.Stop)
	m.Start(t.Context())

	waitRetentionFor(t, "initial retention run to finish", m.Idle)
	if got, want := notificationNumbers(t, db), []int64{expiresNextHour, expiresInTwoHours}; !slices.Equal(got, want) {
		t.Fatalf("notification numbers after start = %v, want %v (expired %d should be gone)", got, want, expiredNow)
	}
	if got, want := retentionRecipients(t, db), []retentionRecipientRow{
		{Number: expiresNextHour, SessionID: 2},
		{Number: expiresInTwoHours, SessionID: 3},
	}; !slices.Equal(got, want) {
		t.Fatalf("recipients after start = %+v, want %+v", got, want)
	}

	clk.Advance(30 * time.Minute)
	if !m.Idle() {
		t.Fatal("retention loop is not idle between hourly runs")
	}
	if got, want := notificationNumbers(t, db), []int64{expiresNextHour, expiresInTwoHours}; !slices.Equal(got, want) {
		t.Fatalf("notification numbers after 30 minutes = %v, want %v", got, want)
	}

	clk.Advance(30 * time.Minute)
	waitRetentionFor(t, "first hourly retention run to delete the second notification", func() bool {
		return slices.Equal(notificationNumbers(t, db), []int64{expiresInTwoHours})
	})
	waitRetentionFor(t, "retention loop idle after first hourly run", m.Idle)
	if got, want := retentionRecipients(t, db), []retentionRecipientRow{
		{Number: expiresInTwoHours, SessionID: 3},
	}; !slices.Equal(got, want) {
		t.Fatalf("recipients after first hourly run = %+v, want %+v", got, want)
	}

	clk.Advance(time.Hour)
	waitRetentionFor(t, "second hourly retention run to delete the last notification", func() bool {
		return len(notificationNumbers(t, db)) == 0
	})
	waitRetentionFor(t, "retention loop idle after second hourly run", m.Idle)
	if got := retentionRecipients(t, db); len(got) != 0 {
		t.Fatalf("recipients after second hourly run = %+v, want none", got)
	}

	m.Stop()
	if !m.Idle() {
		t.Fatal("module is not idle after Stop")
	}
}

type retentionLogBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *retentionLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *retentionLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// TestRetentionWorkerFailureWaitsForNextHour checks that a failed retention run logs the worker name and waits until the next hourly run.
func TestRetentionWorkerFailureWaitsForNextHour(t *testing.T) {
	t.Parallel()
	clk := testclock.New(retentionBase)
	logs := &retentionLogBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	var calls atomic.Int64

	loop := newRetentionLoop(clk, func(context.Context) error {
		calls.Add(1)
		return errors.New("boom")
	})
	ctx := speedlog.WithLogger(context.Background(), logger)
	loop.Start(ctx)
	t.Cleanup(loop.Stop)

	waitRetentionFor(t, "first retention run", func() bool { return calls.Load() == 1 })
	waitRetentionFor(t, "loop idle after first failed run", loop.Idle)
	if got := logs.String(); !strings.Contains(got, "name=notify-retention") {
		t.Errorf("failure log = %q, want worker name notify-retention", got)
	}

	clk.Advance(59 * time.Minute)
	if !loop.Idle() {
		t.Error("failed retention loop is not idle before the next hour")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("retention runs after 59 minutes = %d, want 1", got)
	}

	clk.Advance(time.Minute)
	waitRetentionFor(t, "second retention run at the next hour", func() bool { return calls.Load() == 2 })
	waitRetentionFor(t, "loop idle after second failed run", loop.Idle)
	if got := calls.Load(); got != 2 {
		t.Fatalf("retention runs after one hour = %d, want 2", got)
	}
}

// TestRetentionFailEachWrite checks that failing a write during deleteExpired leaves all notifications and recipients unchanged.
func TestRetentionFailEachWrite(t *testing.T) {
	t.Parallel()
	clk := testclock.New(retentionBase)
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-retention-fault",
		Resources: []any{fault.Plugin()},
	}
	db := dbtest.Open(t, Module(Options{}), faultModule)
	m := &module{clock: clk, retention: 2 * time.Hour, db: db}

	insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase.Add(-2*time.Hour), 1, 2)
	insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase.Add(-3*time.Hour), 3)
	kept := insertRetentionNotification(t, db, "anomaly", retentionBase, retentionBase.Add(-time.Hour), 4)

	dbtest.FailEachWrite(t, db, fault, func() error {
		return m.deleteExpired(t.Context())
	})

	if got, want := notificationNumbers(t, db), []int64{kept}; !slices.Equal(got, want) {
		t.Fatalf("notification numbers after FailEachWrite = %v, want %v", got, want)
	}
	if got, want := retentionRecipients(t, db), []retentionRecipientRow{
		{Number: kept, SessionID: 4},
	}; !slices.Equal(got, want) {
		t.Fatalf("recipients after FailEachWrite = %+v, want %+v", got, want)
	}
}
