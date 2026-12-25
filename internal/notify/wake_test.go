package notify

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/core/coretest"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	wakeWaitLimit    = 5 * time.Second
	wakePollInterval = time.Millisecond
)

type wakeTestEnv struct {
	clk     *testclock.Clock
	db      *gorm.DB
	peer    *fakePeers
	mod     *module
	wake    *wakeExecutor
	signals chan map[session.SessionID]int64
}

func newWakeTestEnv(t *testing.T) *wakeTestEnv {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	db := assembly.DB
	peer := newFakePeers(clk)
	m := &module{
		clock:            clk,
		retention:        time.Hour,
		db:               db,
		external:         &fakeExternal{},
		session:          &fakeSession{},
		ledger:           &fakeLedger{},
		changelogLog:     assembly.Log,
		changelogStarter: assembly.Starter,
		peers:            peer,
		logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	m.wake = newWakeExecutor(m)
	m.background = []background{m.wake}
	env := &wakeTestEnv{
		clk:     clk,
		db:      db,
		peer:    peer,
		mod:     m,
		wake:    m.wake,
		signals: make(chan map[session.SessionID]int64, 64),
	}
	m.wake.deliverSignals = func(ctx context.Context, signals map[session.SessionID]int64) {
		select {
		case env.signals <- cloneWakeSignals(signals):
		case <-ctx.Done():
		}
	}
	return env
}

func (e *wakeTestEnv) start(t *testing.T) {
	t.Helper()
	e.mod.Start(t.Context())
	t.Cleanup(e.mod.Stop)
	waitWakeFor(t, "wake executor idle after start", e.mod.Idle)
}

func (e *wakeTestEnv) scannedMax() int64 {
	e.wake.mu.Lock()
	defer e.wake.mu.Unlock()
	return e.wake.scannedMax
}

func (e *wakeTestEnv) trigger(t testing.TB) {
	t.Helper()
	triggerWakeChange(t, e.mod, e.db)
}

func newWakeModule(t *testing.T, clk *testclock.Clock, peerService peers.Service) (*module, *gorm.DB) {
	t.Helper()
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	db := assembly.DB
	reg := core.New()
	database := &fakeDatabase{handle: db}
	ext := &fakeExternal{}
	sess := &fakeSession{}
	led := &fakeLedger{}
	reg.Register(testProviderModule("test-db", (*speeddb.Database)(nil), database))
	reg.Register(testProviderModule("test-external", (*external.Service)(nil), ext))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), sess))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), led))
	registerChangelogProviders(reg, assembly)
	reg.Supply(database, "test-db")
	reg.Supply(ext, "test-external")
	reg.Supply(sess, "test-session")
	reg.Supply(led, "test-ledger")
	if peerService != nil {
		reg.Register(core.Module{
			Name:     "test-peers",
			Provides: []core.Provision{{Token: (*peers.Service)(nil)}},
		})
		reg.Supply(peerService, "test-peers")
	}
	instance, err := Module(Options{Clock: clk, Retention: time.Hour}).New(context.Background(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil {
		t.Fatalf("Module.New returned %T, want *module", instance)
	}
	return m, db
}

func seedWakeNotice(t *testing.T, db *gorm.DB, at time.Time, to ...session.SessionID) int64 {
	t.Helper()
	var number int64
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		return insertWakeNoticeTx(tx, at, to, &number)
	})
	if err != nil {
		t.Fatalf("seed notification: %v", err)
	}
	return number
}

func insertWakeNoticeTx(tx *gorm.DB, at time.Time, to []session.SessionID, number *int64) error {
	n, err := insertStoredNotice(tx, storedNotice{
		Event:     recipients.EventUnitLanded,
		At:        at,
		Text:      "wake test",
		Data:      "{}",
		CreatedAt: at,
	})
	if err != nil {
		return err
	}
	if err := insertNotificationRecipients(tx, n, to); err != nil {
		return err
	}
	*number = n
	return nil
}

func appendWakeRecord(t testing.TB, logCap changelog.Log, db *gorm.DB, rec changelog.Record) {
	t.Helper()
	if logCap == nil {
		t.Fatal("wake change trigger requires a real changelog log")
	}
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		_, err := logCap.Append(tx, streamNotifications, rec)
		return err
	})
	if err != nil {
		t.Fatalf("append wake change log: %v", err)
	}
}

func triggerWakeChange(t testing.TB, m *module, db *gorm.DB) {
	t.Helper()
	if m == nil || m.changelogLog == nil {
		t.Fatal("wake change trigger requires a real changelog log")
	}
	appendWakeRecord(t, m.changelogLog, db, changelog.Record{
		Kind: recipients.EventUnitLanded,
	})
}

func waitWakeScanned(t *testing.T, wake *wakeExecutor, mod *module, number int64) {
	t.Helper()
	waitWakeFor(t, "wake executor scanned committed notification", func() bool {
		wake.mu.Lock()
		scanned := wake.scannedMax
		wake.mu.Unlock()
		return scanned >= number && mod.Idle()
	})
}

func waitWakeFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(coretest.Scale(wakeWaitLimit))
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(wakePollInterval)
	}
}

type countingClock struct {
	clock.Clock

	mu         sync.Mutex
	afterCalls int
}

func (c *countingClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.afterCalls++
	c.mu.Unlock()
	return c.Clock.After(d)
}

func (c *countingClock) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.afterCalls
}

// TestWakeTimerWaitsOnceAndRearmsBoundedly checks the coalescing timer waits
// on a real clock without spinning and wakes once after a manual clock advance.
func TestWakeTimerWaitsOnceAndRearmsBoundedly(t *testing.T) {
	t.Run("real clock", func(t *testing.T) {
		clk := &countingClock{Clock: clock.Real()}
		ran := make(chan time.Time, 8)
		loop := worker.New(clock.Real(), worker.Options{Every: time.Hour}, func(context.Context) error {
			ran <- clk.Now()
			return nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		loop.Start(ctx)
		defer loop.Stop()

		select {
		case <-ran:
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for initial loop run")
		}
		e := &wakeExecutor{clk: clk, loop: loop, started: true}
		deadline := clk.Now().Add(30 * time.Millisecond)
		e.scheduleWakeTimer(ctx, deadline)
		select {
		case at := <-ran:
			if at.Before(deadline) {
				t.Fatalf("timer woke at %v before deadline %v", at, deadline)
			}
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for coalescing timer wake")
		}
		e.timerWG.Wait()
		if got := clk.calls(); got < 1 || got > wakeMaxRearms+1 {
			t.Fatalf("scheduled timer After calls = %d, want between 1 and %d", got, wakeMaxRearms+1)
		}
	})

	t.Run("advancing manual clock", func(t *testing.T) {
		manual := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
		clk := &countingClock{Clock: manual}
		ran := make(chan time.Time, 8)
		loop := worker.New(clk, worker.Options{Every: time.Hour}, func(context.Context) error {
			ran <- clk.Now()
			return nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		loop.Start(ctx)
		defer loop.Stop()

		select {
		case <-ran:
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for initial loop run")
		}
		e := &wakeExecutor{clk: clk, loop: loop, started: true}
		deadline := clk.Now().Add(15 * time.Second)
		e.scheduleWakeTimer(ctx, deadline)
		waitWakeFor(t, "coalescing timer registered", func() bool {
			return manual.WaitersAt(deadline) == 1
		})
		manual.Advance(15 * time.Second)
		select {
		case at := <-ran:
			if !at.Equal(deadline) {
				t.Fatalf("timer woke at %v, want %v", at, deadline)
			}
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for manual clock timer wake")
		}
		e.timerWG.Wait()
		if got := manual.WaitersAt(deadline); got != 0 {
			t.Fatalf("expired coalescing waiters = %d, want 0", got)
		}
	})
}

func nextWakeSignals(t *testing.T, ch <-chan map[session.SessionID]int64) map[session.SessionID]int64 {
	t.Helper()
	select {
	case signals := <-ch:
		return signals
	case <-time.After(wakeWaitLimit):
		t.Fatal("timed out waiting for wake signals")
		return nil
	}
}

func requireNoWakeSignals(t *testing.T, ch <-chan map[session.SessionID]int64) {
	t.Helper()
	select {
	case signals := <-ch:
		t.Fatalf("unexpected wake signals %v", signals)
	default:
	}
}

func requireWakeSignals(t *testing.T, got, want map[session.SessionID]int64) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("wake signals = %v, want %v", got, want)
	}
}

// TestWakeExecutorScansPerRecipientMax checks a committed change scans only
// committed notifications and hands the maximum number per recipient to the
// send stage, advancing the scanned maximum.
func TestWakeExecutorScansPerRecipientMax(t *testing.T) {
	env := newWakeTestEnv(t)
	env.start(t)
	at := env.clk.Now()
	seedWakeNotice(t, env.db, at, 10)
	seedWakeNotice(t, env.db, at, 10, 20)
	seedWakeNotice(t, env.db, at, 20)
	last := seedWakeNotice(t, env.db, at, 30)

	env.trigger(t)
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{
		10: 2, 20: 3, 30: last,
	})
	waitWakeFor(t, "executor idle after scan", env.mod.Idle)
	if got := env.scannedMax(); got != last {
		t.Fatalf("scanned max = %d, want %d", got, last)
	}
	requireNoWakeSignals(t, env.signals)

	newest := seedWakeNotice(t, env.db, at, 10)
	env.trigger(t)
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{10: newest})
	waitWakeFor(t, "executor idle after second scan", env.mod.Idle)
	requireNoWakeSignals(t, env.signals)
	if got := env.scannedMax(); got != newest {
		t.Fatalf("scanned max after second scan = %d, want %d", got, newest)
	}
}

// TestWakeExecutorScanCommittedOnly checks an uncommitted notification is not
// scanned until its transaction commits.
func TestWakeExecutorScanCommittedOnly(t *testing.T) {
	env := newWakeTestEnv(t)
	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(4)

	inserted := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseTx := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseTx)
	txDone := make(chan error, 1)
	var seeded int64
	go func() {
		txDone <- dbtx.Write(context.Background(), env.db, func(tx *gorm.DB) error {
			if err := insertWakeNoticeTx(tx, env.clk.Now(), []session.SessionID{9}, &seeded); err != nil {
				return err
			}
			close(inserted)
			<-release
			return nil
		})
	}()
	select {
	case <-inserted:
	case <-time.After(wakeWaitLimit):
		t.Fatal("timed out waiting for uncommitted insert")
	}

	type scanResult struct {
		signals map[session.SessionID]int64
		err     error
	}
	scan := func() scanResult {
		done := make(chan scanResult, 1)
		go func() {
			signals, scanErr := env.wake.scan(t.Context())
			done <- scanResult{signals: signals, err: scanErr}
		}()
		select {
		case result := <-done:
			return result
		case <-time.After(wakeWaitLimit):
			t.Fatal("scan blocked while a write transaction was open")
			return scanResult{}
		}
	}

	result := scan()
	if result.err != nil {
		t.Fatalf("scan uncommitted: %v", result.err)
	}
	if len(result.signals) != 0 {
		t.Fatalf("uncommitted scan signals = %v, want none", result.signals)
	}
	if got := env.scannedMax(); got != 0 {
		t.Fatalf("scanned max after uncommitted scan = %d, want 0", got)
	}
	releaseTx()
	select {
	case err := <-txDone:
		if err != nil {
			t.Fatalf("commit transaction: %v", err)
		}
	case <-time.After(wakeWaitLimit):
		t.Fatal("timed out waiting for commit")
	}

	result = scan()
	if result.err != nil {
		t.Fatalf("scan committed: %v", result.err)
	}
	requireWakeSignals(t, result.signals, map[session.SessionID]int64{9: seeded})
	if got := env.scannedMax(); got != seeded {
		t.Fatalf("scanned max after committed scan = %d, want %d", got, seeded)
	}
}

// TestWakeExecutorSignalsDuringRun checks a committed change during an active
// run is queued without loss.
func TestWakeExecutorSignalsDuringRun(t *testing.T) {
	env := newWakeTestEnv(t)
	first := make(chan map[session.SessionID]int64, 1)
	second := make(chan map[session.SessionID]int64, 1)
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	env.wake.deliverSignals = func(ctx context.Context, signals map[session.SessionID]int64) {
		if calls.Add(1) == 1 {
			first <- cloneWakeSignals(signals)
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return
		}
		second <- cloneWakeSignals(signals)
	}
	env.start(t)

	firstNumber := seedWakeNotice(t, env.db, env.clk.Now(), 1)
	env.trigger(t)
	select {
	case <-entered:
	case <-time.After(wakeWaitLimit):
		t.Fatal("timed out waiting for first delivery")
	}
	if env.mod.Idle() {
		t.Fatal("module Idle is true while delivering wake signals")
	}

	secondNumber := seedWakeNotice(t, env.db, env.clk.Now(), 1)
	env.trigger(t)
	if env.mod.Idle() {
		t.Fatal("module Idle is true with queued wake signals")
	}

	requireWakeSignals(t, <-first, map[session.SessionID]int64{1: firstNumber})
	close(release)
	requireWakeSignals(t, <-second, map[session.SessionID]int64{1: secondNumber})
	waitWakeFor(t, "executor idle after queued run", env.mod.Idle)
	requireNoWakeSignals(t, env.signals)
	requireNoWakeSignals(t, second)
	if got := env.scannedMax(); got != secondNumber {
		t.Fatalf("scanned max = %d, want %d", got, secondNumber)
	}
}

// TestWakeExecutorChangedBeforeStartAndAfterStop checks a committed change
// before Start has no effect, Start uses the existing maximum as baseline, and
// a committed change after Stop is a no-op.
func TestWakeExecutorChangedBeforeStartAndAfterStop(t *testing.T) {
	env := newWakeTestEnv(t)
	at := env.clk.Now()
	existing := seedWakeNotice(t, env.db, at, 1)
	env.trigger(t)
	requireNoWakeSignals(t, env.signals)

	env.start(t)
	requireNoWakeSignals(t, env.signals)
	if got := env.scannedMax(); got != existing {
		t.Fatalf("baseline scanned max = %d, want %d", got, existing)
	}
	newer := seedWakeNotice(t, env.db, at, 1)
	env.trigger(t)
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{1: newer})
	waitWakeFor(t, "executor idle after baseline scan", env.mod.Idle)

	env.mod.Stop()
	if !env.mod.Idle() {
		t.Fatal("module Idle is false after Stop")
	}
	seedWakeNotice(t, env.db, at, 1)
	env.trigger(t)
	time.Sleep(3 * notifyTestPollInterval)
	requireNoWakeSignals(t, env.signals)
	if !env.mod.Idle() {
		t.Fatal("module Idle is false after committed change following Stop")
	}
}

// TestWakeExecutorLifecycle checks Start is idempotent, Stop waits for an
// active run and cancels it, and repeated or unstarted Stop is safe.
func TestWakeExecutorLifecycle(t *testing.T) {
	t.Run("start idempotent and repeated stop", func(t *testing.T) {
		env := newWakeTestEnv(t)
		env.mod.Start(t.Context())
		env.mod.Start(t.Context())
		t.Cleanup(env.mod.Stop)
		waitWakeFor(t, "executor idle after repeated start", env.mod.Idle)
		env.mod.Stop()
		env.mod.Stop()
		if !env.mod.Idle() {
			t.Fatal("module Idle is false after repeated Stop")
		}
	})

	t.Run("stop before start then start no-op", func(t *testing.T) {
		env := newWakeTestEnv(t)
		env.mod.Stop()
		if !env.mod.Idle() {
			t.Fatal("module Idle is false after Stop before Start")
		}
		seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		env.mod.Start(t.Context())
		if !env.mod.Idle() {
			t.Fatal("module Idle is false after Start following Stop")
		}
		requireNoWakeSignals(t, env.signals)
	})

	t.Run("stop waits for active run and cancels it", func(t *testing.T) {
		env := newWakeTestEnv(t)
		entered := make(chan struct{})
		finished := make(chan struct{})
		env.wake.deliverSignals = func(ctx context.Context, _ map[session.SessionID]int64) {
			close(entered)
			<-ctx.Done()
			close(finished)
		}
		env.start(t)
		seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		select {
		case <-entered:
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for active delivery")
		}
		if env.mod.Idle() {
			t.Fatal("module Idle is true during an active run")
		}
		stopped := make(chan struct{})
		go func() {
			env.mod.Stop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(wakeWaitLimit):
			t.Fatal("Stop did not wait for and cancel the active run")
		}
		select {
		case <-finished:
		default:
			t.Fatal("Stop returned before the active run finished")
		}
		if !env.mod.Idle() {
			t.Fatal("module Idle is false after Stop")
		}
	})
}

// TestWakeSelfRead checks the minute self-read uses the startup baseline,
// catches notifications whose change signal was missed, and does not resignal
// already scanned notifications.
func TestWakeSelfRead(t *testing.T) {
	env := newWakeTestEnv(t)
	at := env.clk.Now()
	existing := seedWakeNotice(t, env.db, at, 1)
	env.start(t)
	requireNoWakeSignals(t, env.signals)
	if got := env.scannedMax(); got != existing {
		t.Fatalf("baseline scanned max = %d, want %d", got, existing)
	}

	env.clk.Advance(time.Minute)
	waitWakeFor(t, "self-read idle after first minute", env.mod.Idle)
	requireNoWakeSignals(t, env.signals)

	missed := seedWakeNotice(t, env.db, env.clk.Now(), 2)
	env.clk.Advance(time.Minute)
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{2: missed})
	waitWakeFor(t, "self-read idle after missed notification", env.mod.Idle)
	if got := env.scannedMax(); got != missed {
		t.Fatalf("scanned max after self-read = %d, want %d", got, missed)
	}

	env.clk.Advance(time.Minute)
	waitWakeFor(t, "self-read idle after no new notifications", env.mod.Idle)
	requireNoWakeSignals(t, env.signals)
}

// TestWakeModulePeersDisabledLifecycle checks peers disabled leaves the
// background order unchanged, never starts a wake executor, and committed
// changes do not wake anything.
func TestWakeModulePeersDisabledLifecycle(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	m, db := newWakeModule(t, clk, nil)
	if m.peers != nil || m.wake != nil {
		t.Fatalf("peers=%#v wake=%#v, want both nil", m.peers, m.wake)
	}
	if len(m.background) != 2 {
		t.Fatalf("background has %d items, want retention and processor", len(m.background))
	}
	if _, ok := m.background[0].(*worker.Loop); !ok {
		t.Fatalf("background[0] = %T, want retention loop", m.background[0])
	}
	if _, ok := m.background[1].(*processor); !ok {
		t.Fatalf("background[1] = %T, want processor", m.background[1])
	}

	m.Start(t.Context())
	t.Cleanup(m.Stop)
	waitWakeFor(t, "module idle after start with peers disabled", m.Idle)
	triggerWakeChange(t, m, db)
	waitWakeFor(t, "module idle after committed change with peers disabled", m.Idle)
	m.Stop()
	if !m.Idle() {
		t.Fatal("module Idle is false after Stop")
	}
	m.Stop()
	if !m.Idle() {
		t.Fatal("module Idle is false after repeated Stop")
	}
}

// TestWakeModulePeersEnabledLifecycle checks the resolved optional peers
// service enables the wake executor in the expected background position and
// Start/Stop manage it without touching peers for listing or sending.
func TestWakeModulePeersEnabledLifecycle(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	peer := newFakePeers(clk)
	m, db := newWakeModule(t, clk, peer)
	if m.peers != peer {
		t.Fatalf("module.peers = %#v, want the injected fake", m.peers)
	}
	if m.wake == nil {
		t.Fatal("module.wake is nil with peers enabled")
	}
	if len(m.background) != 3 {
		t.Fatalf("background has %d items, want retention, processor and wake", len(m.background))
	}
	if _, ok := m.background[0].(*worker.Loop); !ok {
		t.Fatalf("background[0] = %T, want retention loop", m.background[0])
	}
	if _, ok := m.background[1].(*processor); !ok {
		t.Fatalf("background[1] = %T, want processor", m.background[1])
	}
	wake, ok := m.background[2].(*wakeExecutor)
	if !ok || wake != m.wake {
		t.Fatalf("background[2] = %T, want the module wake executor", m.background[2])
	}

	m.Start(t.Context())
	t.Cleanup(m.Stop)
	waitWakeFor(t, "module idle after start with peers enabled", m.Idle)
	if peer.MembersCalls() != 0 || peer.SendCalls() != 0 {
		t.Fatalf("peers called Members %d, Send %d times after start, want 0", peer.MembersCalls(), peer.SendCalls())
	}

	number := seedWakeNotice(t, db, clk.Now(), session.SessionID(1))
	triggerWakeChange(t, m, db)
	waitWakeFor(t, "wake executor scanned committed notification", func() bool {
		wake.mu.Lock()
		scanned := wake.scannedMax
		wake.mu.Unlock()
		return scanned == number && m.Idle()
	})
	if peer.MembersCalls() != 0 || peer.SendCalls() != 0 {
		t.Fatalf("peers called Members %d, Send %d times, want 0", peer.MembersCalls(), peer.SendCalls())
	}

	m.Stop()
	if !m.Idle() {
		t.Fatal("module Idle is false after Stop")
	}
	m.Stop()
	if !m.Idle() {
		t.Fatal("module Idle is false after repeated Stop")
	}
}
