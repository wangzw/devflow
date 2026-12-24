package notify

import (
	"bytes"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type wakeStateEnv struct {
	clk   *testclock.Clock
	peer  *fakePeers
	mod   *module
	state *wakeState
	logs  *bytes.Buffer
}

func newWakeStateEnv(t *testing.T) *wakeStateEnv {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	peer := newFakePeers(clk)
	peer.SetRegistered(true)
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := &module{
		clock:  clk,
		peers:  peer,
		logger: logger,
	}
	return &wakeStateEnv{
		clk:   clk,
		peer:  peer,
		mod:   m,
		state: m.wakeState(),
		logs:  logs,
	}
}

func (e *wakeStateEnv) status(sid session.SessionID, address string) Wake {
	return e.mod.wakeStatus(sid, address)
}

func (e *wakeStateEnv) ineffectiveLogs() int {
	return strings.Count(e.logs.String(), "peers wake ineffective")
}

// TestWakeConfirmMatchesAnyRecentNumber checks woken confirms any successful
// wake number within five minutes and clears ineffective state and timing.
func TestWakeConfirmMatchesAnyRecentNumber(t *testing.T) {
	t.Parallel()

	t.Run("latest number restores and clears tracking", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		env.state.recordSuccess(1, 62)
		if env.state.markIneffective(1, "send") != true {
			t.Fatal("markIneffective returned false on first transition")
		}
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status before confirm = %q, want %q", got, WakeIneffective)
		}
		if !env.state.confirmWake(1, 62) {
			t.Fatal("confirmWake(62) = false, want true")
		}
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after confirm = %q, want %q", got, WakePeers)
		}
		if env.state.confirmWake(1, 62) {
			t.Fatal("confirmWake(62) matched again after tracking was cleared")
		}
		env.clk.Advance(10 * time.Minute)
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after confirmation timeout = %q, want %q", got, WakePeers)
		}
	})

	t.Run("older number within its window restores", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 7)
		env.clk.Advance(time.Minute)
		env.state.recordSuccess(1, 8)
		env.state.markIneffective(1, "send")
		env.clk.Advance(4 * time.Minute)
		if !env.state.confirmWake(1, 7) {
			t.Fatal("confirmWake(7) = false, want true at the five-minute boundary")
		}
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after old number confirm = %q, want %q", got, WakePeers)
		}
	})

	t.Run("both sequential numbers confirm independently", func(t *testing.T) {
		for _, woken := range []int64{61, 62} {
			env := newWakeStateEnv(t)
			env.state.recordSuccess(1, 61)
			env.clk.Advance(time.Minute)
			env.state.recordSuccess(1, 62)
			env.state.markIneffective(1, "send")
			env.clk.Advance(3 * time.Minute)
			if !env.state.confirmWake(1, woken) {
				t.Errorf("confirmWake(%d) = false, want true", woken)
			}
			if got := env.status(1, "addr-1"); got != WakePeers {
				t.Errorf("woken %d status = %q, want %q", woken, got, WakePeers)
			}
		}
	})

	t.Run("missing mismatch and expired confirmations are ignored", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		env.state.markIneffective(1, "send")
		if env.state.confirmWake(1, 99) {
			t.Fatal("confirmWake(99) = true, want false")
		}
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after mismatched confirm = %q, want %q", got, WakeIneffective)
		}
		env.clk.Advance(5*time.Minute + time.Nanosecond)
		if env.state.confirmWake(1, 61) {
			t.Fatal("confirmWake(61) = true after five minutes")
		}
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after expired confirm = %q, want %q", got, WakeIneffective)
		}
	})

	t.Run("five minute boundary accepts confirmation", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		env.clk.Advance(5 * time.Minute)
		if !env.state.confirmWake(1, 61) {
			t.Fatal("confirmWake at exactly five minutes = false, want true")
		}
	})
}

// TestWakeIneffective checks timeout and send-error transitions, reset on
// successful sends, logging once per transition, and confirmation recovery.
func TestWakeIneffective(t *testing.T) {
	t.Parallel()

	t.Run("timeout is evaluated on read and logs once", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status before timeout = %q, want %q", got, WakePeers)
		}
		env.clk.Advance(5 * time.Minute)
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status at five minutes = %q, want %q", got, WakePeers)
		}
		if got := env.ineffectiveLogs(); got != 0 {
			t.Fatalf("ineffective logs at five minutes = %d, want 0", got)
		}
		env.clk.Advance(time.Nanosecond)
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after five minutes = %q, want %q", got, WakeIneffective)
		}
		if got := env.ineffectiveLogs(); got != 1 {
			t.Fatalf("ineffective logs after timeout = %d, want 1", got)
		}
		for range 3 {
			if got := env.status(1, "addr-1"); got != WakeIneffective {
				t.Fatalf("repeated status = %q, want %q", got, WakeIneffective)
			}
		}
		if got := env.ineffectiveLogs(); got != 1 {
			t.Fatalf("ineffective logs after repeated reads = %d, want 1", got)
		}
	})

	t.Run("success after timeout keeps ineffective until confirm", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		env.clk.Advance(6 * time.Minute)
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after timeout = %q, want %q", got, WakeIneffective)
		}
		env.state.recordSuccess(1, 62)
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after new success = %q, want %q", got, WakeIneffective)
		}
		if env.state.confirmWake(1, 61) {
			t.Fatal("expired number 61 confirmed after new success")
		}
		if !env.state.confirmWake(1, 62) {
			t.Fatal("confirmWake(62) = false, want true")
		}
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after recovery = %q, want %q", got, WakePeers)
		}
		env.clk.Advance(10 * time.Minute)
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after confirmed idle window = %q, want %q", got, WakePeers)
		}
		env.state.recordSuccess(1, 63)
		env.clk.Advance(5*time.Minute + time.Nanosecond)
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after second timeout = %q, want %q", got, WakeIneffective)
		}
		if got := env.ineffectiveLogs(); got != 2 {
			t.Fatalf("ineffective logs after second episode = %d, want 2", got)
		}
	})

	t.Run("expired timeout materializes on new success without read", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		env.clk.Advance(6 * time.Minute)
		env.state.recordSuccess(1, 62)
		if !wakeIneffectiveState(env.state, 1) {
			t.Fatal("new success after expired timeout did not materialize ineffective state")
		}
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after new success = %q, want %q", got, WakeIneffective)
		}
		if got := env.ineffectiveLogs(); got != 1 {
			t.Fatalf("ineffective logs = %d, want 1", got)
		}
		if env.state.confirmWake(1, 61) {
			t.Fatal("expired number 61 confirmed after new success")
		}
		if !env.state.confirmWake(1, 62) {
			t.Fatal("confirmWake(62) = false, want true within five minutes")
		}
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after confirmation = %q, want %q", got, WakePeers)
		}
	})

	t.Run("expiry materializes while address is invalid", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		env.mod.wakeAddresses().markAddressInvalid(1, "old-addr")
		env.clk.Advance(6 * time.Minute)
		if got := env.status(1, "old-addr"); got != WakeNone {
			t.Fatalf("invalid address status = %q, want %q", got, WakeNone)
		}
		if got := env.ineffectiveLogs(); got != 1 {
			t.Fatalf("ineffective logs = %d, want 1", got)
		}
		if got := env.status(1, "new-addr"); got != WakeIneffective {
			t.Fatalf("status after address change = %q, want %q", got, WakeIneffective)
		}
	})

	t.Run("send error marks ineffective immediately once", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		if !env.state.markIneffective(1, "send") {
			t.Fatal("markIneffective first call = false, want true")
		}
		if env.state.markIneffective(1, "send") {
			t.Fatal("markIneffective second call = true, want false")
		}
		if got := env.ineffectiveLogs(); got != 1 {
			t.Fatalf("ineffective logs after send error = %d, want 1", got)
		}
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after send error = %q, want %q", got, WakeIneffective)
		}
		env.clk.Advance(time.Minute)
		env.state.recordSuccess(1, 62)
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after success while ineffective = %q, want %q", got, WakeIneffective)
		}
		if !env.state.confirmWake(1, 61) {
			t.Fatal("confirmWake(61) = false, want true within its window")
		}
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after confirmation = %q, want %q", got, WakePeers)
		}
	})

	t.Run("error before any successful send", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.markIneffective(1, "send")
		if env.state.confirmWake(1, 61) {
			t.Fatal("confirmWake with no successful send = true")
		}
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status = %q, want %q", got, WakeIneffective)
		}
		env.state.recordSuccess(1, 62)
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after first success = %q, want %q", got, WakeIneffective)
		}
		if !env.state.confirmWake(1, 62) {
			t.Fatal("confirmWake(62) = false, want true")
		}
		if got := env.status(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after confirm = %q, want %q", got, WakePeers)
		}
	})

	t.Run("mismatch after expiry logs timeout once", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		env.clk.Advance(6 * time.Minute)
		if env.state.confirmWake(1, 61) {
			t.Fatal("expired confirmWake(61) = true")
		}
		if env.state.confirmWake(1, 61) {
			t.Fatal("second expired confirmWake(61) = true")
		}
		if got := env.ineffectiveLogs(); got != 1 {
			t.Fatalf("ineffective logs = %d, want 1", got)
		}
	})
}

// TestWakeStatus checks the unified three-value wake state, read-time expiry,
// pending state, restart reset and concurrent access.
func TestWakeStatus(t *testing.T) {
	t.Parallel()

	t.Run("peers disabled always none", func(t *testing.T) {
		clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
		m := &module{clock: clk, peers: nil}
		if got := m.wakeStatus(1, "addr-1"); got != WakeNone {
			t.Fatalf("disabled wakeStatus = %q, want %q", got, WakeNone)
		}
		if m.wakeActive(1, "addr-1") {
			t.Fatal("disabled wakeActive = true, want false")
		}
		if m.confirmWakeNumber(1, 61) {
			t.Fatal("disabled confirmWakeNumber = true, want false")
		}
		if m.matchWakeNumber(1, 61) {
			t.Fatal("disabled matchWakeNumber = true, want false")
		}
	})

	t.Run("peers disabled effective subscription wakes", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		sub, _ := h.openOnChannel(t, 1, "key-1", ch)
		defer sub.Close()
		if got := h.mod.wakeStatus(1, "addr-1"); got != WakeSubscription {
			t.Fatalf("disabled wakeStatus with subscription = %q, want %q", got, WakeSubscription)
		}
		if !h.mod.wakeActive(1, "addr-1") {
			t.Fatal("disabled wakeActive with subscription = false, want true")
		}
	})

	t.Run("subscription wins over expired peers", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		peer := newFakePeers(h.clock)
		peer.SetRegistered(true)
		h.mod.peers = peer
		ch := make(chan struct{})
		sub, _ := h.openOnChannel(t, 1, "key-1", ch)
		defer sub.Close()
		h.mod.wakeState().recordSuccess(1, 61)
		h.clock.Advance(5*time.Minute + time.Nanosecond)
		if got := h.mod.wakeStatus(1, "addr-1"); got != WakeSubscription {
			t.Fatalf("wakeStatus = %q, want %q", got, WakeSubscription)
		}
		if !wakeIneffectiveState(h.mod.wakeState(), 1) {
			t.Fatal("peers state was not expired while returning subscription")
		}
	})

	t.Run("three value matrix", func(t *testing.T) {
		env := newWakeStateEnv(t)
		sid := session.SessionID(1)
		if got := env.status(sid, ""); got != WakeNone {
			t.Errorf("no address status = %q, want %q", got, WakeNone)
		}
		env.mod.wakeAddresses().markAddressInvalid(sid, "addr-1")
		if got := env.status(sid, "addr-1"); got != WakeNone {
			t.Errorf("invalid address status = %q, want %q", got, WakeNone)
		}
		if env.mod.wakeActive(sid, "addr-1") {
			t.Error("invalid address wakeActive = true")
		}
		requireLogsHide(t, env.logs, "addr-1")
		if got := env.status(sid, "addr-2"); got != WakePeers {
			t.Errorf("new address status = %q, want %q", got, WakePeers)
		}
		if !env.mod.wakeActive(sid, "addr-2") {
			t.Error("valid registered wakeActive = false, want true")
		}
		env.peer.SetRegistered(false)
		if got := env.status(sid, "addr-2"); got != WakeIneffective {
			t.Errorf("unregistered status = %q, want %q", got, WakeIneffective)
		}
		if env.mod.wakeActive(sid, "addr-2") {
			t.Error("unregistered wakeActive = true, want false")
		}
		env.peer.SetRegistered(true)
		if got := env.status(sid, "addr-2"); got != WakePeers {
			t.Errorf("reregistered status = %q, want %q", got, WakePeers)
		}
		env.state.markIneffective(sid, "send")
		if got := env.status(sid, "addr-2"); got != WakeIneffective {
			t.Errorf("ineffective status = %q, want %q", got, WakeIneffective)
		}
		if env.mod.wakeActive(sid, "addr-2") {
			t.Error("ineffective wakeActive = true, want false")
		}
	})

	t.Run("read time expiry transitions without a new send", func(t *testing.T) {
		env := newWakeStateEnv(t)
		env.state.recordSuccess(1, 61)
		env.clk.Advance(5*time.Minute + time.Nanosecond)
		if got := env.status(1, "addr-1"); got != WakeIneffective {
			t.Fatalf("status after read-time timeout = %q, want %q", got, WakeIneffective)
		}
		if env.mod.wakeActive(1, "addr-1") {
			t.Fatal("wakeActive after read-time timeout = true")
		}
		if got := env.ineffectiveLogs(); got != 1 {
			t.Fatalf("ineffective logs = %d, want 1", got)
		}
	})

	t.Run("pending state and restart reset", func(t *testing.T) {
		env := newWakeStateEnv(t)
		deadline := env.clk.Now().Add(15 * time.Second)
		env.state.setPendingWake(1, 61, deadline)
		got, ok := env.state.pendingWake(1)
		if !ok || got.Number != 61 || !got.Deadline.Equal(deadline) {
			t.Fatalf("pendingWake = %+v/%v, want 61 at %v", got, ok, deadline)
		}
		env.state.clearPendingWake(1)
		if _, ok := env.state.pendingWake(1); ok {
			t.Fatal("pendingWake still present after clear")
		}
		env.state.setPendingWake(1, 62, deadline)
		env.state.recordSuccess(1, 61)
		env.state.markIneffective(1, "send")
		env.mod.wakeAddresses().markAddressInvalid(1, "addr-1")

		restarted := &module{
			clock:  env.clk,
			peers:  env.peer,
			logger: env.mod.logger,
		}
		if _, ok := restarted.wakeState().pendingWake(1); ok {
			t.Fatal("pending state survived restart")
		}
		if restarted.confirmWakeNumber(1, 61) {
			t.Fatal("confirmation matched after restart")
		}
		if got := restarted.wakeStatus(1, "addr-1"); got != WakePeers {
			t.Fatalf("status after restart = %q, want %q", got, WakePeers)
		}
	})

	t.Run("concurrent state access", func(t *testing.T) {
		env := newWakeStateEnv(t)
		var wg sync.WaitGroup
		for worker := range 8 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				sid := session.SessionID(worker%2 + 1)
				for i := range 200 {
					env.state.recordSuccess(sid, int64(i+1))
					env.state.matchWoken(sid, int64(i+1))
					env.state.confirmWake(sid, int64(i))
					env.state.markIneffective(sid, "send")
					env.state.lastSuccessNumber(sid)
					env.state.setPendingWake(sid, int64(i+1), env.clk.Now())
					env.state.pendingWake(sid)
					env.state.clearPendingWake(sid)
					env.status(sid, "addr-1")
				}
			}(worker)
		}
		wg.Wait()
	})
}

func wakeIneffectiveState(state *wakeState, sid session.SessionID) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	entry, ok := state.sessions[sid]
	return ok && entry.ineffective
}

// TestWakeStateIsPerModuleAndReleasable checks wake state belongs to each
// module instance, starts fresh after rebuild, and is collectable with it.
func TestWakeStateIsPerModuleAndReleasable(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	newStateModule := func() *module {
		return &module{clock: clk, logger: slog.Default()}
	}
	first := newStateModule()
	firstState := first.wakeState()
	firstState.recordSuccess(1, 61)
	firstState.markIneffective(1, "send")

	second := newStateModule()
	secondState := second.wakeState()
	if secondState == firstState {
		t.Fatal("two modules share one wake state")
	}
	if got := secondState.lastSuccessNumber(1); got != 0 {
		t.Fatalf("second module last success = %d, want 0", got)
	}
	if secondState.confirmWake(1, 61) {
		t.Fatal("second module confirmed first module's wake")
	}

	weakFirst := weak.Make(first)
	first = nil
	firstState = nil
	for range 20 {
		runtime.GC()
		runtime.Gosched()
		if weakFirst.Value() == nil {
			return
		}
	}
	t.Fatal("stopped module retained by wake state")
}

// TestWakeStateResetsAfterStopAndRebuild checks a rebuilt module gets fresh
// wake state after the previous module stopped.
func TestWakeStateResetsAfterStopAndRebuild(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	peer := newFakePeers(clk)
	first, _ := newWakeModule(t, clk, peer)
	first.wakeState().recordSuccess(1, 61)
	first.wakeState().markIneffective(1, "send")
	first.Start(t.Context())
	first.Stop()

	rebuilt, _ := newWakeModule(t, clk, peer)
	if rebuilt.wakeState() == first.wakeState() {
		t.Fatal("rebuilt module reused stopped module wake state")
	}
	if got := rebuilt.wakeState().lastSuccessNumber(1); got != 0 {
		t.Fatalf("rebuilt module last success = %d, want 0", got)
	}
	if rebuilt.wakeState().confirmWake(1, 61) {
		t.Fatal("rebuilt module confirmed old wake")
	}
}

func newWakeReadStateFixture(t *testing.T) (*readStateFixture, *testclock.Clock, *fakePeers, *bytes.Buffer) {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	handle := dbtest.Open(t, Module(Options{Clock: clk})).WithContext(t.Context())
	deleteNotifyReadMarker(t, handle)
	peer := newFakePeers(clk)
	peer.SetRegistered(true)
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sess := &fakeSession{}
	mod := &module{
		clock:   clk,
		db:      handle,
		session: sess,
		peers:   peer,
		logger:  logger,
	}
	return &readStateFixture{db: handle, session: sess, mod: mod}, clk, peer, logs
}

// TestReadStatesWakeUsesUnifiedStatusWithoutListOrSend checks ReadStates
// reports the unified wake value from session rows, addresses, registration
// and memory state without listing topics, sending wakes or caching results.
func TestReadStatesWakeUsesUnifiedStatusWithoutListOrSend(t *testing.T) {
	t.Parallel()
	f, clk, peer, logs := newWakeReadStateFixture(t)
	f.session.setSessions(
		session.Session{ID: 1, Name: "one", PeersAddress: "addr-1"},
		session.Session{ID: 2, Name: "two", PeersAddress: "addr-2"},
		session.Session{ID: 3, Name: "three"},
		session.Session{ID: 4, Name: "four", PeersAddress: "addr-4"},
	)
	queried := time.Date(2026, 12, 17, 11, 30, 0, 0, time.UTC)
	insertNotifyRead(t, f.db, 1, queried)
	f.mod.wakeAddresses().markAddressInvalid(4, "addr-4")

	states, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	bySession := readStatesBySession(t, states)
	want := map[session.SessionID]Wake{
		1: WakePeers,
		2: WakePeers,
		3: WakeNone,
		4: WakeNone,
	}
	for sid, wantWake := range want {
		if got := bySession[sid].Wake; got != wantWake {
			t.Errorf("session %d Wake = %q, want %q", sid, got, wantWake)
		}
	}
	if got := bySession[1].LastQueriedAt; got == nil || !got.Equal(queried) {
		t.Errorf("session 1 LastQueriedAt = %v, want %v", got, queried)
	}

	peer.SetRegistered(false)
	states, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates unregistered: %v", err)
	}
	bySession = readStatesBySession(t, states)
	if got := bySession[1].Wake; got != WakeIneffective {
		t.Errorf("session 1 unregistered Wake = %q, want %q", got, WakeIneffective)
	}
	if got := bySession[2].Wake; got != WakeIneffective {
		t.Errorf("session 2 unregistered Wake = %q, want %q", got, WakeIneffective)
	}
	if got := bySession[3].Wake; got != WakeNone {
		t.Errorf("session 3 unregistered Wake = %q, want %q", got, WakeNone)
	}
	if got := bySession[4].Wake; got != WakeNone {
		t.Errorf("session 4 invalid address Wake = %q, want %q", got, WakeNone)
	}

	peer.SetRegistered(true)
	f.mod.wakeState().recordSuccess(1, 61)
	clk.Advance(5*time.Minute + time.Nanosecond)
	states, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after timeout: %v", err)
	}
	bySession = readStatesBySession(t, states)
	if got := bySession[1].Wake; got != WakeIneffective {
		t.Errorf("session 1 expired Wake = %q, want %q", got, WakeIneffective)
	}
	if got := bySession[2].Wake; got != WakePeers {
		t.Errorf("session 2 Wake after timeout = %q, want %q", got, WakePeers)
	}
	if f.mod.confirmWakeNumber(1, 61) {
		t.Fatal("confirmWakeNumber(61) = true after its five-minute window")
	}
	f.mod.wakeState().recordSuccess(1, 62)
	if !f.mod.confirmWakeNumber(1, 62) {
		t.Fatal("confirmWakeNumber(62) = false, want true within five minutes")
	}
	states, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after confirm: %v", err)
	}
	bySession = readStatesBySession(t, states)
	if got := bySession[1].Wake; got != WakePeers {
		t.Errorf("session 1 recovered Wake = %q, want %q", got, WakePeers)
	}

	f.session.setAddress(1, "new-addr-1")
	f.mod.wakeAddresses().markAddressInvalid(1, "old-addr-1")
	states, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after address change: %v", err)
	}
	bySession = readStatesBySession(t, states)
	if got := bySession[1].Wake; got != WakePeers {
		t.Errorf("session 1 new address Wake = %q, want %q", got, WakePeers)
	}

	if f.session.allCallCount() != 5 {
		t.Errorf("session.All calls = %d, want 5", f.session.allCallCount())
	}
	if f.session.lastAllHandle() != f.db {
		t.Error("session.All did not receive the caller transaction")
	}
	if peer.MembersCalls() != 0 {
		t.Errorf("ReadStates listed topic %d times, want 0", peer.MembersCalls())
	}
	if peer.SendCalls() != 0 {
		t.Errorf("ReadStates sent %d messages, want 0", peer.SendCalls())
	}
	requireLogsHide(t, logs, "addr-1", "addr-2", "addr-4", "new-addr-1")
	var count int64
	if err := f.db.Raw(`SELECT COUNT(*) FROM notify_reads`).Scan(&count).Error; err != nil {
		t.Fatalf("count notify_reads: %v", err)
	}
	if count != 1 {
		t.Errorf("notify_reads rows after ReadStates = %d, want 1", count)
	}
}

// TestReadStatesWakePeersDisabled checks peers disabled reports none for every
// session even when addresses are saved.
func TestReadStatesWakePeersDisabled(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.mod.clock = testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	f.session.setSessions(
		session.Session{ID: 1, Name: "one", PeersAddress: "addr-1"},
		session.Session{ID: 2, Name: "two"},
	)
	insertNotifyRead(t, f.db, 1, time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC))

	states, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	bySession := readStatesBySession(t, states)
	for _, sid := range []session.SessionID{1, 2} {
		if got := bySession[sid].Wake; got != WakeNone {
			t.Errorf("session %d Wake with peers disabled = %q, want %q", sid, got, WakeNone)
		}
	}
}

// TestReadStatesWakeExpiryEvaluatedAtReadWithoutNewSend checks the five-minute
// timeout is applied when ReadStates computes the state.
func TestReadStatesWakeExpiryEvaluatedAtReadWithoutNewSend(t *testing.T) {
	t.Parallel()
	f, clk, peer, logs := newWakeReadStateFixture(t)
	f.session.setSessions(session.Session{ID: 1, Name: "one", PeersAddress: "addr-1"})
	f.mod.wakeState().recordSuccess(1, 61)

	states, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates before timeout: %v", err)
	}
	if got := readStatesBySession(t, states)[1].Wake; got != WakePeers {
		t.Fatalf("Wake before timeout = %q, want %q", got, WakePeers)
	}
	clk.Advance(5*time.Minute + time.Nanosecond)
	states, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after timeout: %v", err)
	}
	if got := readStatesBySession(t, states)[1].Wake; got != WakeIneffective {
		t.Fatalf("Wake after timeout = %q, want %q", got, WakeIneffective)
	}
	if n := strings.Count(logs.String(), "peers wake ineffective"); n != 1 {
		t.Fatalf("ineffective logs = %d, want 1", n)
	}
	if peer.MembersCalls() != 0 || peer.SendCalls() != 0 {
		t.Fatalf("ReadStates made peers calls: members=%d send=%d", peer.MembersCalls(), peer.SendCalls())
	}
}
