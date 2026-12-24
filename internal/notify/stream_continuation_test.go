package notify

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type continuationLogSpy struct {
	changelog.Log

	latestCalls int
	latestErr   error
}

func (s *continuationLogSpy) Latest(tx *gorm.DB, stream string) (int64, error) {
	s.latestCalls++
	if s.latestErr != nil {
		return 0, s.latestErr
	}
	return s.Log.Latest(tx, stream)
}

type continuationStarterSpy struct {
	changelog.Starter

	startCalls   int
	startAfters  []int64
	startStreams []string
	startErr     error
}

func (s *continuationStarterSpy) StartAfter(tx *gorm.DB, stream string, after int64) error {
	s.startCalls++
	s.startAfters = append(s.startAfters, after)
	s.startStreams = append(s.startStreams, stream)
	if s.startErr != nil {
		return s.startErr
	}
	return s.Starter.StartAfter(tx, stream, after)
}

// unexpectedContinuationLog fails the test if any changelog capability is
// called. It implements every method explicitly so a nil embedded interface
// cannot panic instead of reporting the unexpected call.
type unexpectedContinuationLog struct {
	t *testing.T
}

func (s *unexpectedContinuationLog) Append(*gorm.DB, string, changelog.Record) (int64, error) {
	s.t.Fatal("changelog Append called after notifications sequence read failure")
	return 0, nil
}

func (s *unexpectedContinuationLog) Read(*gorm.DB, string, int64, int) (changelog.Page, error) {
	s.t.Fatal("changelog Read called after notifications sequence read failure")
	return changelog.Page{}, nil
}

func (s *unexpectedContinuationLog) Latest(*gorm.DB, string) (int64, error) {
	s.t.Fatal("changelog Latest called after notifications sequence read failure")
	return 0, nil
}

func (s *unexpectedContinuationLog) Changed(string) <-chan struct{} {
	s.t.Fatal("changelog Changed called after notifications sequence read failure")
	return nil
}

type unexpectedContinuationStarter struct {
	t *testing.T
}

func (s *unexpectedContinuationStarter) StartAfter(*gorm.DB, string, int64) error {
	s.t.Fatal("changelog StartAfter called after notifications sequence read failure")
	return nil
}

func newContinuationModule(assembly *notifyAssembly, log changelog.Log, starter changelog.Starter) *module {
	clk := testclock.New(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC))
	return &module{
		clock:            clk,
		retention:        time.Hour,
		db:               assembly.DB,
		external:         &fakeExternal{},
		session:          &fakeSession{},
		ledger:           &fakeLedger{},
		changelogLog:     log,
		changelogStarter: starter,
	}
}

func seedLegacyNotificationDatabase(t *testing.T, path string, count, keep int64) {
	t.Helper()
	old, closeOld := openNotifyMigrationsAt(t, path, notifyMigrationsThrough(t, "0002_notify_positions_shelved.sql"))
	insertLegacyNotifications(t, old, count, keep)
	closeOld()
}

func insertLegacyNotifications(t *testing.T, db *gorm.DB, count, keep int64) {
	t.Helper()
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	for number := int64(1); number <= count; number++ {
		execSQL(t, db, `INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at) VALUES (?, 0, 0, ?, ?, ?, ?, ?)`,
			number, "unit-landed", at, "legacy", "{}", at)
	}
	if keep < count {
		execSQL(t, db, `DELETE FROM notifications WHERE number > ?`, keep)
	}
}

func continuationSequence(t *testing.T, db *gorm.DB) (int64, bool) {
	t.Helper()
	var rows []struct {
		Seq int64 `gorm:"column:seq"`
	}
	if err := db.Raw(`SELECT seq FROM sqlite_sequence WHERE name = 'notifications'`).Scan(&rows).Error; err != nil {
		t.Fatalf("read notifications sqlite_sequence: %v", err)
	}
	if len(rows) == 0 {
		return 0, false
	}
	return rows[0].Seq, true
}

func continuationMaxNumber(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var max int64
	if err := db.Raw(`SELECT COALESCE(MAX(number), 0) FROM notifications`).Scan(&max).Error; err != nil {
		t.Fatalf("read max notification number: %v", err)
	}
	return max
}

func startContinuationStream(t *testing.T, assembly *notifyAssembly, after int64) {
	t.Helper()
	if err := dbtx.Write(t.Context(), assembly.DB, func(tx *gorm.DB) error {
		return assembly.Starter.StartAfter(tx, streamNotifications, after)
	}); err != nil {
		t.Fatalf("StartAfter(%d): %v", after, err)
	}
}

func publishContinuationNotice(t *testing.T, m *module, db *gorm.DB) int64 {
	t.Helper()
	var number int64
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		var err error
		number, err = m.Publish(tx, Notice{
			Event:      recipients.EventDependencyMet,
			Text:       "after continuation",
			Recipients: []session.SessionID{7},
		})
		return err
	})
	if err != nil {
		t.Fatalf("Publish inside dbtx.Write: %v", err)
	}
	return number
}

func continuationPage(t *testing.T, log changelog.Log, db *gorm.DB, after int64) changelog.Page {
	t.Helper()
	page, err := log.Read(db, streamNotifications, after, 10)
	if err != nil {
		t.Fatalf("Read stream after %d: %v", after, err)
	}
	return page
}

func TestContinueStreamZeroSequenceSkipsLog(t *testing.T) {
	t.Parallel()
	assembly := openNotifyDB(t, Options{Retention: time.Hour})
	if seq, ok := continuationSequence(t, assembly.DB); ok {
		t.Fatalf("notifications sqlite_sequence = %d (present), want absent", seq)
	}
	logSpy := &continuationLogSpy{Log: assembly.Log}
	starterSpy := &continuationStarterSpy{Starter: assembly.Starter}
	m := newContinuationModule(assembly, logSpy, starterSpy)

	for run := 1; run <= 2; run++ {
		if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
			t.Fatalf("Migrate %d: %v", run, err)
		}
	}
	if logSpy.latestCalls != 0 {
		t.Errorf("Latest calls with M=0 = %d, want 0", logSpy.latestCalls)
	}
	if starterSpy.startCalls != 0 {
		t.Errorf("StartAfter calls with M=0 = %d, want 0", starterSpy.startCalls)
	}
	requireStreamLatest(t, assembly.Log, assembly.DB, 0)
	if entries := streamEntries(t, assembly.Log, assembly.DB); len(entries) != 0 {
		t.Errorf("stream entries with M=0 = %+v, want none", entries)
	}
	if seq, ok := continuationSequence(t, assembly.DB); ok {
		t.Errorf("notifications sqlite_sequence after M=0 Migrate = %d (present), want absent", seq)
	}
	if got := countNotifications(t, assembly.DB); got != 0 {
		t.Errorf("notifications table rows = %d, want 0", got)
	}
}

func TestContinueStreamStartsFromSequenceAfterDeletedRows(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	seedLegacyNotificationDatabase(t, path, 10, 7)
	assembly := openNotifyDBAt(t, path, Options{Retention: time.Hour})

	if seq, ok := continuationSequence(t, assembly.DB); !ok || seq != 10 {
		t.Fatalf("notifications sqlite_sequence = %d (present %v), want 10", seq, ok)
	}
	if got := continuationMaxNumber(t, assembly.DB); got != 7 {
		t.Fatalf("max notification number = %d, want 7 after retention deletion", got)
	}

	logSpy := &continuationLogSpy{Log: assembly.Log}
	starterSpy := &continuationStarterSpy{Starter: assembly.Starter}
	m := newContinuationModule(assembly, logSpy, starterSpy)
	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if logSpy.latestCalls != 1 {
		t.Errorf("Latest calls = %d, want 1", logSpy.latestCalls)
	}
	if starterSpy.startCalls != 1 {
		t.Errorf("StartAfter calls = %d, want 1", starterSpy.startCalls)
	}
	if !slices.Equal(starterSpy.startAfters, []int64{10}) {
		t.Errorf("StartAfter positions = %v, want [10]", starterSpy.startAfters)
	}
	if !slices.Equal(starterSpy.startStreams, []string{streamNotifications}) {
		t.Errorf("StartAfter streams = %v, want [%q]", starterSpy.startStreams, streamNotifications)
	}
	requireStreamLatest(t, assembly.Log, assembly.DB, 10)
	if page := continuationPage(t, assembly.Log, assembly.DB, 10); page.Floor != 11 || len(page.Entries) != 0 || page.Next != 10 {
		t.Errorf("stream page after continuation = %+v, want empty page at floor 11 with next 10", page)
	}

	number := publishContinuationNotice(t, m, assembly.DB)
	if number != 11 {
		t.Fatalf("first Publish after continuation returned %d, want 11", number)
	}
	requireStreamLatest(t, assembly.Log, assembly.DB, 11)
	if got, ok := continuationSequence(t, assembly.DB); !ok || got != 11 {
		t.Errorf("notifications sqlite_sequence = %d (present %v), want 11", got, ok)
	}
	if got := countNotifications(t, assembly.DB); got != 8 {
		t.Errorf("notifications rows = %d, want 8 (1..7 and 11)", got)
	}
	page := continuationPage(t, assembly.Log, assembly.DB, 10)
	if len(page.Entries) != 1 || page.Entries[0].Position != 11 || page.Entries[0].Stream != streamNotifications {
		t.Errorf("stream page after Publish = %+v, want one entry at position 11", page)
	}
}

func TestContinueStreamRedoesRepeatedStarts(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	seedLegacyNotificationDatabase(t, path, 10, 7)
	assembly := openNotifyDBAt(t, path, Options{Retention: time.Hour})
	logSpy := &continuationLogSpy{Log: assembly.Log}
	starterSpy := &continuationStarterSpy{Starter: assembly.Starter}
	m := newContinuationModule(assembly, logSpy, starterSpy)

	if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for run := 1; run <= 2; run++ {
		if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
			t.Fatalf("repeated Migrate %d before append: %v", run, err)
		}
	}
	if starterSpy.startCalls != 1 {
		t.Fatalf("StartAfter calls after repeated starts = %d, want 1", starterSpy.startCalls)
	}
	requireStreamLatest(t, assembly.Log, assembly.DB, 10)
	if first := publishContinuationNotice(t, m, assembly.DB); first != 11 {
		t.Fatalf("first Publish returned %d, want 11", first)
	}

	for run := 1; run <= 2; run++ {
		if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
			t.Fatalf("repeated Migrate %d after append: %v", run, err)
		}
	}
	if starterSpy.startCalls != 1 {
		t.Errorf("StartAfter calls after repeated starts = %d, want 1", starterSpy.startCalls)
	}
	requireStreamLatest(t, assembly.Log, assembly.DB, 11)
	if second := publishContinuationNotice(t, m, assembly.DB); second != 12 {
		t.Fatalf("second Publish returned %d, want 12", second)
	}
	requireStreamLatest(t, assembly.Log, assembly.DB, 12)
	if got, ok := continuationSequence(t, assembly.DB); !ok || got != 12 {
		t.Errorf("notifications sqlite_sequence = %d (present %v), want 12", got, ok)
	}
	if got := continuationMaxNumber(t, assembly.DB); got != 12 {
		t.Errorf("max notification number = %d, want 12", got)
	}
}

func TestContinueStreamSkipsWhenLatestAtOrAboveSequence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		sequence       int64
		streamLatest   int64
		wantNextNumber int64
	}{
		{name: "latest equals sequence", sequence: 5, streamLatest: 5, wantNextNumber: 6},
		{name: "latest exceeds sequence", sequence: 5, streamLatest: 7, wantNextNumber: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			seedLegacyNotificationDatabase(t, path, tc.sequence, tc.sequence)
			assembly := openNotifyDBAt(t, path, Options{Retention: time.Hour})
			startContinuationStream(t, assembly, tc.streamLatest)

			logSpy := &continuationLogSpy{Log: assembly.Log}
			starterSpy := &continuationStarterSpy{Starter: assembly.Starter}
			m := newContinuationModule(assembly, logSpy, starterSpy)
			if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
				t.Fatalf("Migrate: %v", err)
			}
			if logSpy.latestCalls != 1 {
				t.Errorf("Latest calls = %d, want 1", logSpy.latestCalls)
			}
			if starterSpy.startCalls != 0 {
				t.Errorf("StartAfter calls = %d, want 0", starterSpy.startCalls)
			}
			requireStreamLatest(t, assembly.Log, assembly.DB, tc.streamLatest)
			if got := publishContinuationNotice(t, m, assembly.DB); got != tc.wantNextNumber {
				t.Errorf("next Publish returned %d, want %d", got, tc.wantNextNumber)
			}
			requireStreamLatest(t, assembly.Log, assembly.DB, tc.wantNextNumber)
		})
	}
}

func TestContinueStreamRejectsLatestBehindSequence(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	seedLegacyNotificationDatabase(t, path, 10, 7)
	assembly := openNotifyDBAt(t, path, Options{Retention: time.Hour})
	startContinuationStream(t, assembly, 3)
	execSQL(t, assembly.DB, `DELETE FROM notify_issue_marks WHERE project_id = 0 AND issue = 0`)

	logSpy := &continuationLogSpy{Log: assembly.Log}
	starterSpy := &continuationStarterSpy{Starter: assembly.Starter}
	m := newContinuationModule(assembly, logSpy, starterSpy)
	before := dbtest.Dump(t, assembly.DB)

	err := Module(Options{}).Migrate(t.Context(), nil, m)
	if err == nil {
		t.Fatal("Migrate with latest 3 behind sequence 10 returned nil error")
	}
	for _, value := range []string{"10", "3"} {
		if !strings.Contains(err.Error(), value) {
			t.Errorf("Migrate error = %q, want mention of %s", err, value)
		}
	}
	if logSpy.latestCalls != 1 {
		t.Errorf("Latest calls = %d, want 1", logSpy.latestCalls)
	}
	if starterSpy.startCalls != 0 {
		t.Errorf("StartAfter calls = %d, want 0", starterSpy.startCalls)
	}
	requireStreamLatest(t, assembly.Log, assembly.DB, 3)
	if page := continuationPage(t, assembly.Log, assembly.DB, 3); page.Floor != 4 || len(page.Entries) != 0 {
		t.Errorf("stream page after rejected Migrate = %+v, want empty page at floor 4", page)
	}
	if after := dbtest.Dump(t, assembly.DB); after != before {
		t.Errorf("database changed after rejected Migrate\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestContinueStreamPropagatesErrors(t *testing.T) {
	t.Parallel()
	t.Run("sequence read", func(t *testing.T) {
		db := dbtest.Open(t)
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("database handle: %v", err)
		}
		if closeErr := sqlDB.Close(); closeErr != nil {
			t.Fatalf("close database: %v", closeErr)
		}
		m := &module{
			db:               db,
			changelogLog:     &unexpectedContinuationLog{t: t},
			changelogStarter: &unexpectedContinuationStarter{t: t},
		}
		err = m.migrateStream(t.Context())
		if err == nil {
			t.Fatal("migrateStream with closed database returned nil error")
		}
		if !strings.Contains(err.Error(), "notifications sequence") {
			t.Errorf("migrateStream error = %q, want notifications sequence context", err)
		}
	})

	t.Run("latest read", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.db")
		seedLegacyNotificationDatabase(t, path, 5, 5)
		assembly := openNotifyDBAt(t, path, Options{Retention: time.Hour})
		sentinel := errors.New("latest read failed")
		logSpy := &continuationLogSpy{Log: assembly.Log, latestErr: sentinel}
		starterSpy := &continuationStarterSpy{Starter: assembly.Starter}
		m := newContinuationModule(assembly, logSpy, starterSpy)
		before := dbtest.Dump(t, assembly.DB)

		err := m.migrateStream(t.Context())
		if !errors.Is(err, sentinel) {
			t.Fatalf("migrateStream error = %v, want %v", err, sentinel)
		}
		if logSpy.latestCalls != 1 || starterSpy.startCalls != 0 {
			t.Errorf("changelog calls = latest %d start %d, want 1 and 0",
				logSpy.latestCalls, starterSpy.startCalls)
		}
		requireStreamLatest(t, assembly.Log, assembly.DB, 0)
		if after := dbtest.Dump(t, assembly.DB); after != before {
			t.Errorf("database changed after Latest error\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	t.Run("start after", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.db")
		seedLegacyNotificationDatabase(t, path, 5, 5)
		assembly := openNotifyDBAt(t, path, Options{Retention: time.Hour})
		sentinel := errors.New("start after failed")
		logSpy := &continuationLogSpy{Log: assembly.Log}
		starterSpy := &continuationStarterSpy{Starter: assembly.Starter, startErr: sentinel}
		m := newContinuationModule(assembly, logSpy, starterSpy)
		before := dbtest.Dump(t, assembly.DB)

		err := m.migrateStream(t.Context())
		if !errors.Is(err, sentinel) {
			t.Fatalf("migrateStream error = %v, want %v", err, sentinel)
		}
		if logSpy.latestCalls != 1 || starterSpy.startCalls != 1 {
			t.Errorf("changelog calls = latest %d start %d, want 1 and 1",
				logSpy.latestCalls, starterSpy.startCalls)
		}
		requireStreamLatest(t, assembly.Log, assembly.DB, 0)
		if after := dbtest.Dump(t, assembly.DB); after != before {
			t.Errorf("database changed after StartAfter error\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	t.Run("write failure rolls back and retries", func(t *testing.T) {
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{
			Name:      "notify-continuation-write-fault",
			Resources: []any{fault.Plugin()},
		}
		assembly := openNotifyDB(t, Options{Retention: time.Hour}, faultModule)
		insertLegacyNotifications(t, assembly.DB, 5, 5)
		logSpy := &continuationLogSpy{Log: assembly.Log}
		starterSpy := &continuationStarterSpy{Starter: assembly.Starter}
		m := newContinuationModule(assembly, logSpy, starterSpy)

		fault.Arm(1)
		err := m.migrateStream(t.Context())
		fault.Arm(0)
		if !errors.Is(err, dbtest.ErrInjected) {
			t.Fatalf("migrateStream error = %v, want %v", err, dbtest.ErrInjected)
		}
		requireStreamLatest(t, assembly.Log, assembly.DB, 0)

		if err := m.migrateStream(t.Context()); err != nil {
			t.Fatalf("migrateStream retry: %v", err)
		}
		requireStreamLatest(t, assembly.Log, assembly.DB, 5)
	})
}

func TestContinueStreamKeepsLatestAfterEntriesExpire(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.db")
	seedLegacyNotificationDatabase(t, path, 10, 7)

	t.Run("continue and append", func(t *testing.T) {
		assembly := openNotifyDBAt(t, path, Options{Retention: time.Hour})
		m := newContinuationModule(assembly, assembly.Log, assembly.Starter)
		if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
		if got := publishContinuationNotice(t, m, assembly.DB); got != 11 {
			t.Fatalf("Publish after continuation returned %d, want 11", got)
		}
		requireStreamLatest(t, assembly.Log, assembly.DB, 11)
		time.Sleep(25 * time.Millisecond)
	})

	t.Run("restart after entries expired", func(t *testing.T) {
		assembly := openNotifyDBAt(t, path, Options{Retention: time.Millisecond})
		logSpy := &continuationLogSpy{Log: assembly.Log}
		starterSpy := &continuationStarterSpy{Starter: assembly.Starter}
		m := newContinuationModule(assembly, logSpy, starterSpy)

		requireStreamLatest(t, assembly.Log, assembly.DB, 11)
		if page := continuationPage(t, assembly.Log, assembly.DB, 11); page.Floor != 12 || len(page.Entries) != 0 {
			t.Fatalf("stream page after retention = %+v, want empty page at floor 12", page)
		}
		if err := Module(Options{}).Migrate(t.Context(), nil, m); err != nil {
			t.Fatalf("Migrate after retention: %v", err)
		}
		if starterSpy.startCalls != 0 {
			t.Errorf("StartAfter calls after retention = %d, want 0", starterSpy.startCalls)
		}
		requireStreamLatest(t, assembly.Log, assembly.DB, 11)
		if got := publishContinuationNotice(t, m, assembly.DB); got != 12 {
			t.Errorf("next Publish after retention returned %d, want 12", got)
		}
		requireStreamLatest(t, assembly.Log, assembly.DB, 12)
		if seq, ok := continuationSequence(t, assembly.DB); !ok || seq != 12 {
			t.Errorf("notifications sqlite_sequence = %d (present %v), want 12", seq, ok)
		}
	})
}
