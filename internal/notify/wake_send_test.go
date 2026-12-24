package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type wakeSendEnv struct {
	clk  *testclock.Clock
	db   *gorm.DB
	peer *fakePeers
	sess *fakeSession
	mod  *module
	wake *wakeExecutor
	logs *bytes.Buffer
}

func newWakeSendEnv(t *testing.T) *wakeSendEnv {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	db := assembly.DB
	peer := newFakePeers(clk)
	sess := &fakeSession{}
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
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
	return &wakeSendEnv{
		clk:  clk,
		db:   db,
		peer: peer,
		sess: sess,
		mod:  m,
		wake: m.wake,
		logs: logs,
	}
}

func newWakeSendEnvWithAddresses(t *testing.T, addresses map[session.SessionID]string) *wakeSendEnv {
	t.Helper()
	env := newWakeSendEnv(t)
	members := make([]string, 0, len(addresses))
	for sid, address := range addresses {
		env.sess.setAddress(sid, address)
		members = append(members, address)
	}
	env.peer.SetMembers(members...)
	env.start(t)
	env.register(t)
	return env
}

func (e *wakeSendEnv) start(t *testing.T) {
	t.Helper()
	e.mod.Start(t.Context())
	t.Cleanup(e.mod.Stop)
	waitWakeFor(t, "wake executor idle after start", e.mod.Idle)
}

func (e *wakeSendEnv) register(t *testing.T) {
	t.Helper()
	e.peer.SetRegistered(true)
	waitWakeFor(t, "registration listing completed", func() bool {
		return e.wake.sendsAllowed() && e.mod.Idle()
	})
}

func (e *wakeSendEnv) waitIdle(t *testing.T) {
	t.Helper()
	waitWakeFor(t, "wake executor idle", e.mod.Idle)
}

func (e *wakeSendEnv) trigger(t testing.TB) {
	t.Helper()
	triggerWakeChange(t, e.mod, e.db)
}

func (e *wakeSendEnv) waitScanned(t *testing.T, number int64) {
	t.Helper()
	waitWakeScanned(t, e.wake, e.mod, number)
}

func (e *wakeSendEnv) waitSent(t *testing.T, n int) []fakePeersMessage {
	t.Helper()
	var sent []fakePeersMessage
	waitWakeFor(t, fmt.Sprintf("%d successful sends", n), func() bool {
		sent = e.peer.Sent()
		return len(sent) >= n
	})
	e.waitIdle(t)
	return e.peer.Sent()
}

func (e *wakeSendEnv) waitAttempts(t *testing.T, n int) []fakePeersMessage {
	t.Helper()
	var attempts []fakePeersMessage
	waitWakeFor(t, fmt.Sprintf("%d send attempts", n), func() bool {
		attempts = e.peer.SendAttempts()
		return len(attempts) >= n
	})
	e.waitIdle(t)
	return e.peer.SendAttempts()
}

func sentTo(messages []fakePeersMessage, address string) []fakePeersMessage {
	var out []fakePeersMessage
	for _, message := range messages {
		if message.Address == address {
			out = append(out, message)
		}
	}
	return out
}

func wakePendingFor(t *testing.T, env *wakeSendEnv, sid session.SessionID) (wakePending, bool) {
	t.Helper()
	return env.mod.wakeState().pendingWake(sid)
}

func wakeIneffectiveFor(t *testing.T, env *wakeSendEnv, sid session.SessionID) bool {
	t.Helper()
	state := env.mod.wakeState()
	state.mu.Lock()
	defer state.mu.Unlock()
	if entry, ok := state.sessions[sid]; ok {
		return entry.ineffective
	}
	return false
}

// TestWakeMessageExactTextAndMaximum checks the exact wake message, that the
// maximum eligible number is chosen instead of the signal's carried number,
// that created_at equal to queried_at counts as new, and that never-queried
// sessions have no lower time bound.
func TestWakeMessageExactTextAndMaximum(t *testing.T) {
	t.Run("exact text with maximum eligible number", func(t *testing.T) {
		const address = "agent@broker#1"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		now := env.clk.Now()
		queryAt := now.Add(-30 * time.Second)
		setWakeRead(t, env.db, 1, &queryAt)

		equal := seedWakeNotice(t, env.db, queryAt, 1)
		newLow := seedWakeNotice(t, env.db, queryAt.Add(10*time.Second), 1)
		oldHigh := seedWakeNotice(t, env.db, queryAt.Add(-time.Second), 1)
		if oldHigh <= newLow || newLow <= equal {
			t.Fatalf("seeded numbers equal=%d newLow=%d oldHigh=%d, want increasing", equal, newLow, oldHigh)
		}

		env.trigger(t)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 {
			t.Fatalf("sent messages = %+v, want 1", sent)
		}
		got := sent[0]
		wantText := fmt.Sprintf("New notifications up to %d. Call notify.events with woken=%d.", newLow, newLow)
		if got.Address != address {
			t.Errorf("sent address = %q, want %q", got.Address, address)
		}
		if got.Text != wantText {
			t.Errorf("sent text = %q, want %q", got.Text, wantText)
		}
		if !got.SentAt.Equal(now) {
			t.Errorf("sent at = %v, want %v", got.SentAt, now)
		}
		if strings.Contains(got.Text, "wake test") || strings.Contains(got.Text, "one") {
			t.Errorf("wake message leaked notification content or session name: %q", got.Text)
		}
	})

	t.Run("created at equal queried at counts as new", func(t *testing.T) {
		const address = "agent@broker#2"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		now := env.clk.Now()
		queryAt := now.Add(-time.Minute)
		setWakeRead(t, env.db, 1, &queryAt)
		seedWakeNotice(t, env.db, queryAt.Add(-time.Second), 1)
		equal := seedWakeNotice(t, env.db, queryAt, 1)

		env.trigger(t)
		sent := env.waitSent(t, 1)
		wantText := fmt.Sprintf("New notifications up to %d. Call notify.events with woken=%d.", equal, equal)
		if len(sent) != 1 || sent[0].Text != wantText {
			t.Fatalf("sent = %+v, want text %q", sent, wantText)
		}
	})

	t.Run("never queried has no lower time bound", func(t *testing.T) {
		const address = "agent@broker#3"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		old := seedWakeNotice(t, env.db, env.clk.Now().Add(-2*time.Hour), 1)

		env.trigger(t)
		sent := env.waitSent(t, 1)
		wantText := fmt.Sprintf("New notifications up to %d. Call notify.events with woken=%d.", old, old)
		if len(sent) != 1 || sent[0].Text != wantText {
			t.Fatalf("sent = %+v, want text %q", sent, wantText)
		}
	})
}

// TestWakeCoalesce checks per-session fifteen-second coalescing: first send
// immediately, later signals coalesce and send at lastSuccess+15s with the
// maximum number, different sessions do not coalesce, failures do not occupy
// the window, and Stop cancels coalescing timers.
func TestWakeCoalesce(t *testing.T) {
	t.Run("first immediate then coalesced maximum at fifteen seconds", func(t *testing.T) {
		const addr1 = "a1@b"
		const addr2 = "a2@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: addr1, 2: addr2})
		now := env.clk.Now()
		first := seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		if sent := env.waitSent(t, 1); len(sent) != 1 {
			t.Fatalf("first send count = %d, want 1", len(sent))
		}
		if got := env.peer.Sent()[0]; got.Text != wakeMessage(first) || !got.SentAt.Equal(now) {
			t.Fatalf("first send = %+v, want %q at %v", got, wakeMessage(first), now)
		}

		second := seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		waitWakeFor(t, "coalesced pending signal", func() bool {
			pending, ok := wakePendingFor(t, env, 1)
			return ok && pending.Number == second && pending.Deadline.Equal(now.Add(15*time.Second))
		})
		if env.peer.SendCalls() != 1 {
			t.Fatalf("send calls within 15s = %d, want 1", env.peer.SendCalls())
		}
		waitWakeFor(t, "idle with only a future coalesce deadline", env.mod.Idle)

		third := seedWakeNotice(t, env.db, now, 1)
		other := seedWakeNotice(t, env.db, now, 2)
		env.trigger(t)
		sent := env.waitSent(t, 2)
		if got := sentTo(sent, addr2); len(got) != 1 || got[0].Text != wakeMessage(other) || !got[0].SentAt.Equal(now) {
			t.Fatalf("session 2 immediate send = %+v, want %q at %v", got, wakeMessage(other), now)
		}
		if got := sentTo(sent, addr1); len(got) != 1 {
			t.Fatalf("session 1 sends before deadline = %+v, want only the first", got)
		}
		waitWakeFor(t, "coalesced pending keeps maximum number", func() bool {
			pending, ok := wakePendingFor(t, env, 1)
			return ok && pending.Number == third && pending.Deadline.Equal(now.Add(15*time.Second))
		})

		env.clk.Advance(14 * time.Second)
		env.clk.Advance(time.Second)
		sent = env.waitSent(t, 3)
		got1 := sentTo(sent, addr1)
		if len(got1) != 2 {
			t.Fatalf("session 1 sends = %+v, want 2", got1)
		}
		if got1[1].Text != wakeMessage(third) {
			t.Errorf("coalesced text = %q, want %q", got1[1].Text, wakeMessage(third))
		}
		if !got1[1].SentAt.Equal(now.Add(15 * time.Second)) {
			t.Errorf("coalesced sent at = %v, want %v", got1[1].SentAt, now.Add(15*time.Second))
		}
		if pending, ok := wakePendingFor(t, env, 1); ok {
			t.Fatalf("pending remains after coalesced send: %+v", pending)
		}

		// A new success starts a new fifteen-second window.
		env.clk.Advance(time.Second)
		fourth := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		waitWakeFor(t, "pending after second success", func() bool {
			pending, ok := wakePendingFor(t, env, 1)
			return ok && pending.Number == fourth && pending.Deadline.Equal(now.Add(30*time.Second))
		})
		if env.peer.SendCalls() != 3 {
			t.Fatalf("send calls after new window signal = %d, want 3", env.peer.SendCalls())
		}
		env.clk.Advance(14 * time.Second)
		sent = env.waitSent(t, 4)
		got1 = sentTo(sent, addr1)
		if len(got1) != 3 || !got1[2].SentAt.Equal(now.Add(30*time.Second)) {
			t.Fatalf("second coalesced send = %+v, want %q at %v", got1, wakeMessage(fourth), now.Add(30*time.Second))
		}
	})

	t.Run("failure does not occupy window or update last success", func(t *testing.T) {
		const address = "fail@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		now := env.clk.Now()
		first := seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		env.waitSent(t, 1)

		env.clk.Advance(20 * time.Second)
		second := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.peer.FailSend(address, peers.ErrInboxUnwritable)
		env.trigger(t)
		attempts := env.waitAttempts(t, 2)
		if len(attempts) != 2 || attempts[1].Err == nil {
			t.Fatalf("attempts after failure = %+v, want second failed attempt", attempts)
		}
		if got := env.peer.Sent(); len(got) != 1 {
			t.Fatalf("successful sends after failure = %+v, want 1", got)
		}
		state := env.mod.wakeState()
		if got := state.lastSuccessNumber(1); got != first {
			t.Fatalf("last success number after failure = %d, want %d", got, first)
		}
		if _, at := state.lastSuccess(1); !at.Equal(now) {
			t.Fatalf("last success time after failure = %v, want %v", at, now)
		}

		env.peer.FailSend(address, nil)
		third := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		sent := env.waitSent(t, 2)
		if got := sentTo(sent, address); len(got) != 2 {
			t.Fatalf("sends after cleared failure = %+v, want 2", got)
		}
		if got := sentTo(sent, address)[1]; got.Text != wakeMessage(third) || !got.SentAt.Equal(now.Add(20*time.Second)) {
			t.Fatalf("send after failure = %+v, want %q at %v", got, wakeMessage(third), now.Add(20*time.Second))
		}
		_ = second
	})

	t.Run("failed coalesced send is not retried", func(t *testing.T) {
		const address = "retry@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		now := env.clk.Now()
		first := seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		env.waitSent(t, 1)

		env.clk.Advance(5 * time.Second)
		seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		waitWakeFor(t, "coalesced pending before failure", func() bool {
			_, ok := wakePendingFor(t, env, 1)
			return ok
		})
		env.peer.FailSend(address, errors.New("send failed"))
		env.clk.Advance(10 * time.Second)
		attempts := env.waitAttempts(t, 2)
		if len(attempts) != 2 || attempts[1].Err == nil {
			t.Fatalf("attempts = %+v, want second failed coalesced attempt", attempts)
		}
		if _, ok := wakePendingFor(t, env, 1); ok {
			t.Fatal("pending remains after failed coalesced send")
		}
		env.clk.Advance(time.Minute)
		env.waitIdle(t)
		if got := env.peer.SendCalls(); got != 2 {
			t.Fatalf("send calls after failed coalesced send = %d, want 2 (no retry)", got)
		}
		if got := env.mod.wakeState().lastSuccessNumber(1); got != first {
			t.Fatalf("last success number = %d, want %d", got, first)
		}
	})

	t.Run("coalesced send is skipped when the session queried after the notification", func(t *testing.T) {
		const address = "queried-coalesce@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		now := env.clk.Now()
		seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		env.waitSent(t, 1)

		env.clk.Advance(5 * time.Second)
		seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		waitWakeFor(t, "pending before query", func() bool {
			_, ok := wakePendingFor(t, env, 1)
			return ok
		})
		queriedAt := now.Add(10 * time.Second)
		setWakeRead(t, env.db, 1, &queriedAt)
		env.clk.Advance(10 * time.Second)
		waitWakeFor(t, "coalesced pending ended after queried_at filter", func() bool {
			pending, ok := wakePendingFor(t, env, 1)
			return !ok || pending.Number == 0
		})
		env.waitIdle(t)
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls after coalesced deadline with later query = %d, want 1", got)
		}
	})

	t.Run("stop cancels coalescing timer", func(t *testing.T) {
		const address = "stop@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		now := env.clk.Now()
		seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		env.waitSent(t, 1)

		env.clk.Advance(5 * time.Second)
		seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		waitWakeFor(t, "coalesced pending before stop", func() bool {
			_, ok := wakePendingFor(t, env, 1)
			return ok
		})
		if got := env.mod.wakeState().lastSuccessNumber(1); got == 0 {
			t.Fatal("setup did not record a successful wake")
		}
		env.mod.Stop()
		if !env.mod.Idle() {
			t.Fatal("module Idle is false after Stop")
		}
		env.clk.Advance(15 * time.Second)
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls after Stop and clock advance = %d, want 1", got)
		}
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("Members calls after Stop = %d, want 1 (registration listing only)", got)
		}
	})
}

// TestWakePrecheck checks every pre-send condition: registration and the
// post-registration send gate, saved address validity, notification number
// above the last success, queried_at filtering, restricted listings,
// re-evaluation after listing, listing failure handling, and Send running
// once outside the database transaction on a snapshot.
func TestWakePrecheck(t *testing.T) {
	t.Run("unregistered does not send or list", func(t *testing.T) {
		env := newWakeSendEnv(t)
		env.sess.setAddress(1, "a1@b")
		env.peer.SetMembers("a1@b")
		env.start(t)
		number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		env.waitScanned(t, number)
		if got := env.peer.SendAttempts(); len(got) != 0 {
			t.Fatalf("send attempts while unregistered = %+v, want none", got)
		}
		if got := env.peer.MembersCalls(); got != 0 {
			t.Fatalf("Members calls while unregistered = %d, want 0", got)
		}
	})

	t.Run("post-registration listing gate blocks sends", func(t *testing.T) {
		const address = "gate@b"
		env := newWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)

		entered := make(chan struct{})
		release := make(chan struct{})
		env.peer.setMembersHook(func() {
			close(entered)
			<-release
		})
		first := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.peer.SetRegistered(true)
		select {
		case <-entered:
		case <-time.After(wakeWaitLimit):
			t.Fatal("timed out waiting for post-registration listing")
		}
		if env.wake.sendsAllowed() {
			t.Fatal("send gate is open during post-registration listing")
		}
		env.wake.handleSignals(t.Context(), map[session.SessionID]int64{1: first})
		if got := env.peer.SendAttempts(); len(got) != 0 {
			t.Fatalf("send attempts during closed gate = %+v, want none", got)
		}
		second := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		close(release)
		env.waitIdle(t)
		sent := env.waitSent(t, 1)
		wantText := wakeMessage(second)
		if len(sent) != 1 || sent[0].Text != wantText {
			t.Fatalf("sent after gate opened = %+v, want %q", sent, wantText)
		}
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("Members calls = %d, want 1", got)
		}
	})

	t.Run("no saved address skips send and listing", func(t *testing.T) {
		env := newWakeSendEnv(t)
		env.sess.setSessions(session.Session{ID: 1, Name: "no-address"})
		env.peer.SetMembers()
		env.start(t)
		env.register(t)
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("registration Members calls = %d, want 1", got)
		}
		number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		env.waitScanned(t, number)
		if got := env.peer.SendAttempts(); len(got) != 0 {
			t.Fatalf("send attempts without address = %+v, want none", got)
		}
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("Members calls after signal without address = %d, want 1", got)
		}
	})

	t.Run("invalid address signal triggers restricted listing and stays blocked", func(t *testing.T) {
		const address = "bad@b"
		env := newWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers()
		env.start(t)
		env.register(t)
		if env.mod.wakeAddresses().addressValid(1, address) {
			t.Fatal("post-registration listing did not invalidate absent saved address")
		}
		env.clk.Advance(time.Minute)
		seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		waitWakeFor(t, "restricted listing triggered by invalid-address signal", func() bool {
			return env.peer.MembersCalls() == 2 && env.mod.Idle()
		})
		if got := env.peer.SendAttempts(); len(got) != 0 {
			t.Fatalf("send attempts for invalid address = %+v, want none", got)
		}
		if env.mod.wakeAddresses().addressValid(1, address) {
			t.Fatal("address became valid after listing without it")
		}
		if got := env.peer.Listed(); len(got) != 2 || !got[1].Equal(env.clk.Now()) {
			t.Fatalf("listed times = %v, want registration then restricted at %v", got, env.clk.Now())
		}
	})

	t.Run("restricted listing can restore address then send", func(t *testing.T) {
		const address = "back@b"
		env := newWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers()
		env.start(t)
		env.register(t)
		if env.mod.wakeAddresses().addressValid(1, address) {
			t.Fatal("setup did not invalidate address")
		}
		env.clk.Advance(time.Minute)
		env.peer.SetMembers(address)
		number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(number) || !sent[0].SentAt.Equal(env.clk.Now()) {
			t.Fatalf("sent after listing recovery = %+v, want %q", sent, wakeMessage(number))
		}
		if !env.mod.wakeAddresses().addressValid(1, address) {
			t.Fatal("address remained invalid after listing contained it")
		}
		if got := env.peer.MembersCalls(); got != 2 {
			t.Fatalf("Members calls = %d, want 2 (registration and restricted)", got)
		}
	})

	t.Run("listing failure does not block current determination", func(t *testing.T) {
		const address = "fail-list@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		env.clk.Advance(time.Minute)
		env.peer.SetMembersErr(errors.New("listing failed"))
		number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(number) {
			t.Fatalf("sent = %+v, want %q despite listing failure", sent, wakeMessage(number))
		}
		if got := env.peer.MembersCalls(); got != 2 {
			t.Fatalf("Members calls = %d, want 2", got)
		}
		if !strings.Contains(env.logs.String(), "notify: peers topic listing failed") {
			t.Fatalf("logs missing listing failure: %s", env.logs.String())
		}
		requireLogsHide(t, env.logs, address)
	})

	t.Run("shared minute listing limit across sessions", func(t *testing.T) {
		const addr1 = "one@b"
		const addr2 = "two@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: addr1, 2: addr2})
		env.clk.Advance(time.Minute)
		n1 := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		n2 := seedWakeNotice(t, env.db, env.clk.Now(), 2)
		env.trigger(t)
		sent := env.waitSent(t, 2)
		if got := sentTo(sent, addr1); len(got) != 1 || got[0].Text != wakeMessage(n1) {
			t.Fatalf("session 1 sends = %+v, want %q", got, wakeMessage(n1))
		}
		if got := sentTo(sent, addr2); len(got) != 1 || got[0].Text != wakeMessage(n2) {
			t.Fatalf("session 2 sends = %+v, want %q", got, wakeMessage(n2))
		}
		if got := env.peer.MembersCalls(); got != 2 {
			t.Fatalf("Members calls = %d, want 2 (registration plus one restricted listing)", got)
		}
	})

	t.Run("no number above last success does not send", func(t *testing.T) {
		const address = "dup@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		env.waitSent(t, 1)
		if got := env.mod.wakeState().lastSuccessNumber(1); got != number {
			t.Fatalf("last success number = %d, want %d", got, number)
		}
		env.clk.Advance(20 * time.Second)
		advanced := false
		env.peer.setMembersHook(func() {
			if !advanced {
				advanced = true
				env.clk.Advance(time.Minute)
			}
		})
		env.peer.SetRegistered(false)
		env.peer.SetRegistered(true)
		waitWakeFor(t, "reconnect registration listing", func() bool {
			return env.peer.MembersCalls() == 2 && env.mod.Idle()
		})
		if got := env.peer.SendAttempts(); len(got) != 1 {
			t.Fatalf("send attempts after reconnect backfill = %+v, want 1", got)
		}
		if got := env.peer.MembersCalls(); got != 2 {
			t.Fatalf("Members calls after reconnect backfill with no eligible number = %d, want 2", got)
		}
	})

	t.Run("all notifications before queried at do not send", func(t *testing.T) {
		const address = "queried@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		env.clk.Advance(time.Minute)
		env.waitIdle(t)
		now := env.clk.Now()
		queryAt := now
		setWakeRead(t, env.db, 1, &queryAt)
		number := seedWakeNotice(t, env.db, queryAt.Add(-time.Second), 1)
		env.trigger(t)
		env.waitScanned(t, number)
		if got := env.peer.SendAttempts(); len(got) != 0 {
			t.Fatalf("send attempts with all notifications before queried_at = %+v, want none", got)
		}
		if pending, ok := wakePendingFor(t, env, 1); ok {
			t.Fatalf("pending remains after unmet precheck: %+v", pending)
		}
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("Members calls after filtered signal = %d, want 1 (registration listing only)", got)
		}
	})

	t.Run("send runs once outside transaction on snapshot", func(t *testing.T) {
		const address = "snap@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		sqlDB, err := env.db.DB()
		if err != nil {
			t.Fatalf("db.DB: %v", err)
		}
		sqlDB.SetMaxOpenConns(1)

		number := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		var hookErr error
		var hookCalls int
		env.peer.setSendHook(func() {
			hookCalls++
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			var one int
			if err := env.db.WithContext(ctx).Raw("SELECT 1").Scan(&one).Error; err != nil {
				hookErr = err
			}
			env.sess.setAddress(1, "changed@b")
		})
		env.trigger(t)
		sent := env.waitSent(t, 1)
		if hookErr != nil {
			t.Fatalf("Send ran inside a database transaction: %v", hookErr)
		}
		if hookCalls != 1 {
			t.Fatalf("Send calls = %d, want 1", hookCalls)
		}
		if len(sent) != 1 || sent[0].Address != address || sent[0].Text != wakeMessage(number) {
			t.Fatalf("sent snapshot = %+v, want %q to %q", sent, wakeMessage(number), address)
		}
	})
}

// TestWakeSendOutcome checks successful state updates, cancellation-safe
// confirmation timing, error classification, address versus wake failure
// state, rate-limited post-error listing, and log hygiene.
func TestWakeSendOutcome(t *testing.T) {
	t.Run("success updates confirmation state and fifteen-second anchor", func(t *testing.T) {
		const address = "ok@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		now := env.clk.Now()
		first := seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		env.waitSent(t, 1)

		state := env.mod.wakeState()
		if got := state.lastSuccessNumber(1); got != first {
			t.Fatalf("last success number = %d, want %d", got, first)
		}
		if _, at := state.lastSuccess(1); !at.Equal(now) {
			t.Fatalf("last success time = %v, want %v", at, now)
		}
		if got := env.mod.wakeStatus(1, address); got != WakePeers {
			t.Fatalf("wake status after success = %q, want %q", got, WakePeers)
		}
		if !env.mod.confirmWakeNumber(1, first) {
			t.Fatal("confirmWakeNumber for just-sent number = false")
		}
		if _, at := state.lastSuccess(1); !at.Equal(now) {
			t.Fatalf("confirmation reset fifteen-second anchor to %v, want %v", at, now)
		}
		next := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		waitWakeFor(t, "pending after confirmation within window", func() bool {
			pending, ok := wakePendingFor(t, env, 1)
			return ok && pending.Number == next && pending.Deadline.Equal(now.Add(15*time.Second))
		})
		if env.peer.SendCalls() != 1 {
			t.Fatalf("send calls after signal within window = %d, want 1", env.peer.SendCalls())
		}
	})

	addressErrors := []struct {
		name string
		err  error
		kind string
	}{
		{"not found", peers.ErrNotFound, "not_found"},
		{"not visible wrapped", fmt.Errorf("send: %w", peers.ErrNotVisible), "not_visible"},
	}
	for _, tc := range addressErrors {
		t.Run("address error "+tc.name, func(t *testing.T) {
			const address = "gone@b"
			env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
			now := env.clk.Now()
			env.peer.setSendHook(func() {
				env.peer.SetMembers()
				env.clk.Advance(time.Minute)
			})
			env.peer.FailSend(address, tc.err)
			number := seedWakeNotice(t, env.db, now, 1)
			env.trigger(t)
			attempts := env.waitAttempts(t, 1)
			if len(attempts) != 1 || attempts[0].Err == nil {
				t.Fatalf("attempts = %+v, want one failed attempt", attempts)
			}
			if got := env.peer.Sent(); len(got) != 0 {
				t.Fatalf("successful sends after error = %+v, want none", got)
			}
			if env.mod.wakeAddresses().addressValid(1, address) || !env.mod.wakeAddresses().addressInvalid(1, address) {
				t.Fatal("address-invalidating error did not mark address invalid")
			}
			if !env.mod.wakeAddresses().reportPeersAddress(1, address) {
				t.Fatal("invalid address with registered service did not request re-report")
			}
			if wakeIneffectiveFor(t, env, 1) {
				t.Fatal("address-invalidating error marked wake ineffective")
			}
			if got := env.peer.MembersCalls(); got != 2 {
				t.Fatalf("Members calls = %d, want 2 (registration and post-error listing)", got)
			}
			logs := env.logs.String()
			if !strings.Contains(logs, "session=1") || !strings.Contains(logs, "kind="+tc.kind) {
				t.Fatalf("logs missing session or kind %q: %s", tc.kind, logs)
			}
			if strings.Contains(logs, "peers wake ineffective") {
				t.Fatalf("logs contain wake ineffective on address error: %s", logs)
			}
			requireLogsHide(t, env.logs, address, wakeMessage(number), "wake test")
		})
	}

	nonAddressErrors := []struct {
		name string
		err  error
		kind string
	}{
		{"inbox unwritable", peers.ErrInboxUnwritable, "inbox_unwritable"},
		{"not registered", peers.ErrNotRegistered, "not_registered"},
		{"other", errors.New("sdk exploded"), "other"},
	}
	for _, tc := range nonAddressErrors {
		t.Run("non-address error "+tc.name, func(t *testing.T) {
			const address = "wakefail@b"
			env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
			now := env.clk.Now()
			env.peer.setSendHook(func() {
				env.clk.Advance(time.Minute)
			})
			env.peer.FailSend(address, tc.err)
			number := seedWakeNotice(t, env.db, now, 1)
			env.trigger(t)
			attempts := env.waitAttempts(t, 1)
			if len(attempts) != 1 || attempts[0].Err == nil {
				t.Fatalf("attempts = %+v, want one failed attempt", attempts)
			}
			if got := env.peer.Sent(); len(got) != 0 {
				t.Fatalf("successful sends after error = %+v, want none", got)
			}
			if env.mod.wakeAddresses().addressInvalid(1, address) || !env.mod.wakeAddresses().addressValid(1, address) {
				t.Fatal("non-address error changed address validity")
			}
			if !wakeIneffectiveFor(t, env, 1) {
				t.Fatal("non-address error did not mark wake ineffective")
			}
			if got := env.mod.wakeStatus(1, address); got != WakeIneffective {
				t.Fatalf("wake status = %q, want %q", got, WakeIneffective)
			}
			if got := env.peer.MembersCalls(); got != 2 {
				t.Fatalf("Members calls = %d, want 2 (registration and post-error listing)", got)
			}
			logs := env.logs.String()
			if !strings.Contains(logs, "session=1") || !strings.Contains(logs, "kind="+tc.kind) {
				t.Fatalf("logs missing session or kind %q: %s", tc.kind, logs)
			}
			if got := strings.Count(logs, "peers wake ineffective"); got != 1 {
				t.Fatalf("ineffective logs = %d, want 1: %s", got, logs)
			}
			requireLogsHide(t, env.logs, address, wakeMessage(number), "wake test")
		})
	}

	t.Run("error is not retried and later success needs woken", func(t *testing.T) {
		const address = "later@b"
		env := newWakeSendEnvWithAddresses(t, map[session.SessionID]string{1: address})
		now := env.clk.Now()
		env.peer.setSendHook(func() {
			env.clk.Advance(time.Minute)
		})
		env.peer.FailSend(address, peers.ErrInboxUnwritable)
		seedWakeNotice(t, env.db, now, 1)
		env.trigger(t)
		env.waitAttempts(t, 1)
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls after failed send = %d, want 1", got)
		}
		env.peer.setSendHook(nil)
		env.peer.FailSend(address, nil)
		env.waitIdle(t)

		second := seedWakeNotice(t, env.db, env.clk.Now(), 1)
		env.trigger(t)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(second) {
			t.Fatalf("sent after later notification = %+v, want %q", sent, wakeMessage(second))
		}
		if got := env.mod.wakeState().lastSuccessNumber(1); got != second {
			t.Fatalf("last success number = %d, want %d", got, second)
		}
		if !wakeIneffectiveFor(t, env, 1) {
			t.Fatal("successful send automatically cleared ineffective state")
		}
		if got := env.mod.wakeStatus(1, address); got != WakeIneffective {
			t.Fatalf("wake status before woken = %q, want %q", got, WakeIneffective)
		}
		if got := strings.Count(env.logs.String(), "peers wake ineffective"); got != 1 {
			t.Fatalf("ineffective logs before woken = %d, want 1", got)
		}
		if !env.mod.confirmWakeNumber(1, second) {
			t.Fatal("confirmWakeNumber for later success = false")
		}
		if got := env.mod.wakeStatus(1, address); got != WakePeers {
			t.Fatalf("wake status after woken = %q, want %q", got, WakePeers)
		}
	})
}
