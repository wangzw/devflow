package notify

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type wakeRegistrationEnv struct {
	clk     *testclock.Clock
	db      *gorm.DB
	peer    *fakePeers
	sess    *fakeSession
	mod     *module
	wake    *wakeExecutor
	signals chan map[session.SessionID]int64
	logs    *bytes.Buffer

	orderMu sync.Mutex
	order   []string
}

func newWakeRegistrationEnv(t *testing.T, logger *slog.Logger) *wakeRegistrationEnv {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	db := assembly.DB
	peer := newFakePeers(clk)
	sess := &fakeSession{}
	logs := &bytes.Buffer{}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	m := &module{
		clock:            clk,
		retention:        time.Hour,
		db:               db,
		external:         &fakeExternal{},
		session:          sess,
		ledger:           &fakeLedger{},
		changelogLog:     assembly.Log,
		changelogStarter: assembly.Starter,
		peers:            peer,
		logger:           logger,
	}
	m.wake = newWakeExecutor(m)
	m.background = []background{m.wake}
	env := &wakeRegistrationEnv{
		clk:     clk,
		db:      db,
		peer:    peer,
		sess:    sess,
		mod:     m,
		wake:    m.wake,
		signals: make(chan map[session.SessionID]int64, 64),
		logs:    logs,
	}
	m.wake.deliverSignals = func(ctx context.Context, signals map[session.SessionID]int64) {
		env.record("deliver")
		select {
		case env.signals <- cloneWakeSignals(signals):
		case <-ctx.Done():
		}
	}
	return env
}

func (e *wakeRegistrationEnv) start(t *testing.T) {
	t.Helper()
	e.mod.Start(t.Context())
	t.Cleanup(e.mod.Stop)
}

func (e *wakeRegistrationEnv) record(event string) {
	e.orderMu.Lock()
	e.order = append(e.order, event)
	e.orderMu.Unlock()
}

func (e *wakeRegistrationEnv) orderSnapshot() []string {
	e.orderMu.Lock()
	defer e.orderMu.Unlock()
	return append([]string(nil), e.order...)
}

func (e *wakeRegistrationEnv) waitIdle(t *testing.T, what string) {
	t.Helper()
	waitWakeFor(t, what, e.mod.Idle)
}

func (e *wakeRegistrationEnv) trigger(t testing.TB) {
	t.Helper()
	triggerWakeChange(t, e.mod, e.db)
}

func setWakeRead(t *testing.T, db *gorm.DB, sid session.SessionID, at *time.Time) {
	t.Helper()
	var queried any
	if at != nil {
		queried = at.UTC()
	}
	if err := db.Exec(
		`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)
		ON CONFLICT(session_id) DO UPDATE SET queried_at = excluded.queried_at`,
		int64(sid), queried,
	).Error; err != nil {
		t.Fatalf("write notify_reads: %v", err)
	}
}

func requireWakeOrder(t *testing.T, calls []string, before, after string) {
	t.Helper()
	beforeIndex, afterIndex := -1, -1
	for i, call := range calls {
		if call == before && beforeIndex < 0 {
			beforeIndex = i
		}
		if call == after && afterIndex < 0 {
			afterIndex = i
		}
	}
	if beforeIndex < 0 || afterIndex < 0 || beforeIndex >= afterIndex {
		t.Fatalf("calls %v do not show %q before %q", calls, before, after)
	}
}

// TestWakeStartupRegistered checks a service already registered at Start lists
// the dedicated topic once, opens the send gate and backfills existing
// notifications before scanning resumes.
func TestWakeStartupRegistered(t *testing.T) {
	env := newWakeRegistrationEnv(t, nil)
	env.peer.SetRegistered(true)
	at := env.clk.Now()
	seedWakeNotice(t, env.db, at, 1)
	second := seedWakeNotice(t, env.db, at, 1, 2)
	third := seedWakeNotice(t, env.db, at, 2)

	env.start(t)
	env.waitIdle(t, "startup registration handling")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{
		1: second,
		2: third,
	})
	requireNoWakeSignals(t, env.signals)
	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls = %d, want 1", got)
	}
	if got := env.peer.SendCalls(); got != 0 {
		t.Fatalf("Send calls = %d, want 0", got)
	}
	if got := len(env.peer.Listed()); got != 1 {
		t.Fatalf("listed %d times, want 1", got)
	}
	if !env.wake.sendsAllowed() {
		t.Fatal("send gate is closed after successful registration listing")
	}
	env.wake.mu.Lock()
	scanned := env.wake.scannedMax
	env.wake.mu.Unlock()
	if scanned != third {
		t.Fatalf("scanned max = %d, want %d", scanned, third)
	}
	calls := env.peer.Calls()
	requireWakeOrder(t, calls, "on-registered", "registered")
	requireWakeOrder(t, calls, "registered", "members")
	if env.peer.CallbackCalls() != 0 {
		t.Fatalf("callback calls = %d, want 0 for pre-registered service", env.peer.CallbackCalls())
	}
}

// TestWakeStartupUnregisteredCallback checks an unregistered service at Start
// does nothing until registration succeeds, and the registered callback only
// queues work and wakes the executor without calling peers methods.
func TestWakeStartupUnregisteredCallback(t *testing.T) {
	env := newWakeRegistrationEnv(t, nil)
	at := env.clk.Now()
	seedWakeNotice(t, env.db, at, 1)

	env.start(t)
	env.waitIdle(t, "unregistered startup")
	if env.peer.MembersCalls() != 0 || env.peer.SendCalls() != 0 {
		t.Fatalf("peers called Members %d, Send %d before registration, want 0",
			env.peer.MembersCalls(), env.peer.SendCalls())
	}
	requireNoWakeSignals(t, env.signals)
	if env.wake.sendsAllowed() {
		t.Fatal("send gate is open before registration")
	}
	if env.peer.RegisteredCalls() != 2 {
		t.Fatalf("Registered calls = %d, want 2 at Start (registration check and executor recheck)", env.peer.RegisteredCalls())
	}
	if env.peer.OnRegisteredCount() != 1 {
		t.Fatalf("registered callbacks = %d, want 1", env.peer.OnRegisteredCount())
	}
	requireWakeOrder(t, env.peer.Calls(), "on-registered", "registered")

	newest := seedWakeNotice(t, env.db, at, 1)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseListing := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseListing)
	var enteredOnce sync.Once
	env.sess.setPeersAddressesHook(func(*gorm.DB) {
		enteredOnce.Do(func() {
			close(entered)
			<-release
		})
	})
	env.peer.SetRegistered(true)
	select {
	case <-entered:
	case <-time.After(wakeWaitLimit):
		t.Fatal("timed out waiting for post-registration listing")
	}
	if env.peer.CallbackCalls() != 1 {
		t.Fatalf("callback calls = %d, want 1", env.peer.CallbackCalls())
	}
	if env.peer.RegisteredCalls() != 2 {
		t.Fatalf("Registered calls after callback = %d, want 2 (callback must not call peers)", env.peer.RegisteredCalls())
	}
	if env.peer.OnRegisteredCount() != 1 || env.peer.MembersCalls() != 0 {
		t.Fatalf("callback called peers methods: callbacks=%d members=%d",
			env.peer.OnRegisteredCount(), env.peer.MembersCalls())
	}
	releaseListing()

	env.waitIdle(t, "registration listing and backfill")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: newest})
	requireNoWakeSignals(t, env.signals)
	if env.peer.MembersCalls() != 1 {
		t.Fatalf("Members calls = %d, want 1", env.peer.MembersCalls())
	}
	if !env.wake.sendsAllowed() {
		t.Fatal("send gate is closed after registration listing")
	}
	requireWakeOrder(t, env.peer.Calls(), "callback", "members")
}

// TestWakeRegistrationListingGateBackfillCoverage checks the send gate stays
// closed and Idle is false while the post-registration listing blocks, and a
// signal committed during the gate is covered once by the backfill.
func TestWakeRegistrationListingGateBackfillCoverage(t *testing.T) {
	env := newWakeRegistrationEnv(t, nil)
	env.peer.SetRegistered(true)
	at := env.clk.Now()
	first := seedWakeNotice(t, env.db, at, 1)

	entered := make(chan struct{})
	release := make(chan struct{})
	env.peer.setMembersHook(func() {
		env.record("members")
		close(entered)
		<-release
	})

	env.start(t)
	select {
	case <-entered:
	case <-time.After(wakeWaitLimit):
		t.Fatal("timed out waiting for post-registration listing")
	}
	if env.wake.sendsAllowed() {
		t.Fatal("send gate is open during post-registration listing")
	}
	if env.mod.Idle() {
		t.Fatal("module Idle is true during registration handling")
	}
	requireNoWakeSignals(t, env.signals)

	second := seedWakeNotice(t, env.db, at, 1)
	if second <= first {
		t.Fatalf("second notification %d is not newer than first %d", second, first)
	}
	env.trigger(t)
	select {
	case signals := <-env.signals:
		t.Fatalf("signals %v delivered before listing completed", signals)
	default:
	}
	close(release)

	env.waitIdle(t, "registration handling after listing")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: second})
	requireNoWakeSignals(t, env.signals)
	if !env.wake.sendsAllowed() {
		t.Fatal("send gate is closed after listing completed")
	}
	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls = %d, want 1", got)
	}
	order := env.orderSnapshot()
	if len(order) == 0 || order[0] != "members" {
		t.Fatalf("order = %v, want members before backfill delivery", order)
	}
	requireWakeOrder(t, order, "members", "deliver")
	env.wake.mu.Lock()
	scanned := env.wake.scannedMax
	env.wake.mu.Unlock()
	if scanned != second {
		t.Fatalf("scanned max = %d, want %d", scanned, second)
	}
}

// TestWakeRegistrationListingError checks a failed post-registration listing
// logs the error, still counts as complete, opens the send gate and backfills.
func TestWakeRegistrationListingError(t *testing.T) {
	env := newWakeRegistrationEnv(t, nil)
	env.peer.SetRegistered(true)
	env.sess.setAddress(1, "hidden@example")
	number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
	env.peer.SetMembersErr(errors.New("listing failed"))
	env.peer.SetMembers("hidden@example")

	env.start(t)
	env.waitIdle(t, "registration handling after listing error")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: number})
	requireNoWakeSignals(t, env.signals)
	if !env.wake.sendsAllowed() {
		t.Fatal("send gate is closed after a failed post-registration listing")
	}
	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls = %d, want 1", got)
	}
	if !strings.Contains(env.logs.String(), "notify: peers topic listing failed") {
		t.Fatalf("logs missing listing failure: %s", env.logs.String())
	}
	requireLogsHide(t, env.logs, "hidden@example")
}

// TestWakeRegistrationBackfillFilters checks backfill uses queried_at per
// session, counts equal timestamps as new, includes every notification for
// never-queried sessions and writes no read state or notifications.
func TestWakeRegistrationBackfillFilters(t *testing.T) {
	env := newWakeRegistrationEnv(t, nil)
	base := env.clk.Now()
	old := base.Add(-2 * time.Hour)
	queryAt := base.Add(-time.Hour)
	recent := base.Add(-30 * time.Minute)
	newest := base.Add(-time.Minute)

	equalAndOld := seedWakeNotice(t, env.db, old, 1)
	equal := seedWakeNotice(t, env.db, queryAt, 1)
	if equal <= equalAndOld {
		t.Fatalf("equal notification %d not newer than old %d", equal, equalAndOld)
	}
	seedWakeNotice(t, env.db, old, 2)
	seedWakeNotice(t, env.db, old, 3)
	neverNew := seedWakeNotice(t, env.db, recent, 3)
	seedWakeNotice(t, env.db, old, 4)
	afterNew := seedWakeNotice(t, env.db, newest, 4)
	nullRead := seedWakeNotice(t, env.db, recent, 5)

	setWakeRead(t, env.db, 1, &queryAt)
	setWakeRead(t, env.db, 2, &queryAt)
	setWakeRead(t, env.db, 4, &queryAt)
	setWakeRead(t, env.db, 5, nil)

	beforeNumber := notificationNumbers(t, env.db)
	readRows := func() int {
		var count int
		if err := env.db.Raw(`SELECT count(*) FROM notify_reads`).Scan(&count).Error; err != nil {
			t.Fatalf("count notify_reads: %v", err)
		}
		return count
	}
	beforeReads := readRows()

	env.peer.SetRegistered(true)
	env.start(t)
	env.waitIdle(t, "backfill filters")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{
		1: equal,
		3: neverNew,
		4: afterNew,
		5: nullRead,
	})
	requireNoWakeSignals(t, env.signals)
	if got := notificationNumbers(t, env.db); len(got) != len(beforeNumber) {
		t.Fatalf("notifications changed during backfill: %v -> %v", beforeNumber, got)
	}
	if got := readRows(); got != beforeReads {
		t.Fatalf("notify_reads rows changed during backfill: %d -> %d", beforeReads, got)
	}
	for _, sid := range []session.SessionID{1, 2, 4} {
		at, ok := eventsQueriedAt(t, env.db, sid)
		if !ok || !at.Equal(queryAt) {
			t.Errorf("session %d queried_at = %v (present %t), want %v", sid, at, ok, queryAt)
		}
	}
}

// TestWakeRegistrationReconnectRepeats checks every successful registration,
// including after a disconnect and reconnect, lists the topic again and
// backfills again.
func TestWakeRegistrationReconnectRepeats(t *testing.T) {
	env := newWakeRegistrationEnv(t, nil)
	env.peer.SetRegistered(true)
	at := env.clk.Now()
	first := seedWakeNotice(t, env.db, at, 1)

	env.start(t)
	env.waitIdle(t, "initial registration")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: first})
	requireNoWakeSignals(t, env.signals)

	second := seedWakeNotice(t, env.db, at, 1)
	env.peer.SetRegistered(false)
	env.peer.SetRegistered(true)
	env.waitIdle(t, "reconnected registration")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: second})
	requireNoWakeSignals(t, env.signals)
	if got := env.peer.MembersCalls(); got != 2 {
		t.Fatalf("Members calls = %d, want 2 after reconnect", got)
	}
	if env.peer.CallbackCalls() != 1 {
		t.Fatalf("callback calls = %d, want 1 after reconnect", env.peer.CallbackCalls())
	}
	if !env.wake.sendsAllowed() {
		t.Fatal("send gate is closed after reconnect listing")
	}
}

// TestWakeRegistrationStartupRace checks a callback racing with Start's
// Registered read coalesces pending registration work and does not deliver the
// same backfill signal twice.
func TestWakeRegistrationStartupRace(t *testing.T) {
	env := newWakeRegistrationEnv(t, nil)
	number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
	var once sync.Once
	env.peer.setRegisteredHook(func() {
		once.Do(func() {
			env.peer.SetRegistered(true)
		})
	})

	env.start(t)
	env.waitIdle(t, "startup race registration")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: number})
	requireNoWakeSignals(t, env.signals)
	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls = %d, want 1 for coalesced startup race", got)
	}
	if env.peer.CallbackCalls() != 1 {
		t.Fatalf("callback calls = %d, want 1", env.peer.CallbackCalls())
	}
	if env.peer.RegisteredCalls() != 1 {
		t.Fatalf("Registered calls = %d, want 1", env.peer.RegisteredCalls())
	}
	requireWakeOrder(t, env.peer.Calls(), "on-registered", "registered")
}

// TestWakeRegistrationMissedCallbackPhase checks a registration whose callback
// snapshot excluded the installed callback is recovered by the executor or
// self-read, listing the topic and backfilling existing notifications.
func TestWakeRegistrationMissedCallbackPhase(t *testing.T) {
	t.Run("startup install during callback phase", func(t *testing.T) {
		env := newWakeRegistrationEnv(t, nil)
		number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releasePhase := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releasePhase)
		env.peer.OnRegistered(func() {
			close(entered)
			<-release
		})
		done := make(chan struct{})
		go func() {
			env.peer.SetRegistered(true)
			close(done)
		}()
		select {
		case <-entered:
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for callback phase")
		}
		env.wake.installRegistration()
		if env.wake.sendsAllowed() {
			t.Fatal("send gate is open before registration handling")
		}
		releasePhase()
		select {
		case <-done:
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for registration callback phase to finish")
		}

		env.start(t)
		env.waitIdle(t, "startup missed registration recovery")
		requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: number})
		requireNoWakeSignals(t, env.signals)
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("Members calls = %d, want 1", got)
		}
		if !env.wake.sendsAllowed() {
			t.Fatal("send gate is closed after recovered registration listing")
		}
		if got := env.peer.CallbackCalls(); got != 1 {
			t.Fatalf("callback calls = %d, want 1 for the pre-existing callback only", got)
		}
	})

	t.Run("self-read recovers missed registration", func(t *testing.T) {
		env := newWakeRegistrationEnv(t, nil)
		number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.start(t)
		env.waitIdle(t, "unregistered startup")
		requireNoWakeSignals(t, env.signals)

		env.peer.forceRegistered(true)
		env.clk.Advance(time.Minute)
		env.waitIdle(t, "self-read missed registration recovery")
		requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: number})
		requireNoWakeSignals(t, env.signals)
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("Members calls = %d, want 1", got)
		}
		if !env.wake.sendsAllowed() {
			t.Fatal("send gate is closed after self-read registration listing")
		}
	})
}

// TestWakeRegistrationBackfillRetryOnReadError checks a transient backfill
// read error keeps the backfill pending and retries without repeating the
// registration listing.
func TestWakeRegistrationBackfillRetryOnReadError(t *testing.T) {
	env := newWakeRegistrationEnv(t, nil)
	env.peer.SetRegistered(true)
	number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
	if err := env.db.Exec(`ALTER TABLE notify_reads RENAME TO notify_reads_backfill_off`).Error; err != nil {
		t.Fatalf("hide notify_reads: %v", err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		if err := env.db.Exec(`ALTER TABLE notify_reads_backfill_off RENAME TO notify_reads`).Error; err != nil {
			t.Fatalf("restore notify_reads: %v", err)
		}
		restored = true
	}
	t.Cleanup(restore)

	env.start(t)
	waitWakeFor(t, "backfill read failure", func() bool {
		return env.mod.Idle() && strings.Contains(env.logs.String(), "notify: wake backfill read failed")
	})
	requireNoWakeSignals(t, env.signals)
	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls after failed backfill = %d, want 1", got)
	}

	restore()
	env.trigger(t)
	env.waitIdle(t, "backfill retry")
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: number})
	requireNoWakeSignals(t, env.signals)
	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls after backfill retry = %d, want 1", got)
	}
}

// TestWakeRegistrationStop checks Stop cancels a blocked post-registration
// listing and that a callback arriving after Stop does not list or backfill.
func TestWakeRegistrationStop(t *testing.T) {
	t.Run("stop cancels blocked listing", func(t *testing.T) {
		env := newWakeRegistrationEnv(t, nil)
		env.peer.SetRegistered(true)
		entered := make(chan struct{})
		env.peer.setMembersHookContext(func(ctx context.Context) {
			close(entered)
			<-ctx.Done()
		})

		env.start(t)
		select {
		case <-entered:
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for blocked listing")
		}
		stopped := make(chan struct{})
		go func() {
			env.mod.Stop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(wakeWaitLimit):
			t.Fatal("Stop did not cancel and wait for the blocked listing")
		}
		if !env.mod.Idle() {
			t.Fatal("module Idle is false after Stop")
		}
		requireNoWakeSignals(t, env.signals)
	})

	t.Run("callback after stop does nothing", func(t *testing.T) {
		env := newWakeRegistrationEnv(t, nil)
		seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.start(t)
		env.waitIdle(t, "unregistered start before stop")
		env.mod.Stop()
		env.peer.SetRegistered(true)
		if env.peer.CallbackCalls() != 1 {
			t.Fatalf("callback calls = %d, want 1", env.peer.CallbackCalls())
		}
		if env.peer.MembersCalls() != 0 || env.peer.SendCalls() != 0 {
			t.Fatalf("peers called Members %d, Send %d after Stop", env.peer.MembersCalls(), env.peer.SendCalls())
		}
		waitWakeFor(t, "module remains idle after callback following Stop", env.mod.Idle)
		requireNoWakeSignals(t, env.signals)
	})
}
