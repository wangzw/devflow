package notify

import (
	"bytes"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog/eventsource"
	"github.com/vislake/speed/pkg/core"
	mcpevents "github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type subscriptionWakeSendEnv struct {
	clk      *testclock.Clock
	db       *gorm.DB
	assembly *notifyAssembly
	peer     *fakePeers
	sess     *fakeSession
	mod      *module
	wake     *wakeExecutor
	takeover *subscriptionTakeover
	logs     *bytes.Buffer
	fault    *dbtest.WriteFault
}

func newSubscriptionWakeSendEnv(t *testing.T) *subscriptionWakeSendEnv {
	t.Helper()
	return newSubscriptionWakeSendEnvWithFault(t, nil)
}

func newSubscriptionWakeSendEnvWithFault(t *testing.T, fault *dbtest.WriteFault) *subscriptionWakeSendEnv {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	var extra []core.Module
	if fault != nil {
		extra = append(extra, core.Module{
			Name:      "subscription-wake-send-fault",
			Resources: []any{fault.Plugin()},
		})
	}
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour}, extra...)
	return newSubscriptionWakeSendEnvOn(t, clk, assembly, fault)
}

func newSubscriptionWakeSendEnvOn(t *testing.T, clk *testclock.Clock,
	assembly *notifyAssembly, fault *dbtest.WriteFault,
) *subscriptionWakeSendEnv {
	t.Helper()
	peer := newFakePeers(clk)
	sess := &fakeSession{}
	takeover := &subscriptionTakeover{}
	sess.setDisplacedFn(takeover.displacedFn)
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := &module{
		clock:            clk,
		retention:        time.Hour,
		db:               assembly.DB,
		external:         &fakeExternal{},
		session:          sess,
		ledger:           &fakeLedger{},
		changelogLog:     assembly.Log,
		changelogStarter: assembly.Starter,
		peers:            peer,
		logger:           logger,
		sessionStates:    make(map[session.SessionID]*sessionSubscriptionState),
	}
	m.wake = newWakeExecutor(m)
	m.background = []background{m.wake}
	m.subscriptionWakeTimers = newSubscriptionWakeTimers(m)
	return &subscriptionWakeSendEnv{
		clk:      clk,
		db:       assembly.DB,
		assembly: assembly,
		peer:     peer,
		sess:     sess,
		mod:      m,
		wake:     m.wake,
		takeover: takeover,
		logs:     logs,
		fault:    fault,
	}
}

func (e *subscriptionWakeSendEnv) start(t *testing.T) {
	t.Helper()
	e.mod.Start(t.Context())
	t.Cleanup(e.mod.Stop)
	waitWakeFor(t, "wake executor idle after start", e.mod.Idle)
}

func (e *subscriptionWakeSendEnv) register(t *testing.T) {
	t.Helper()
	e.peer.SetRegistered(true)
	waitWakeFor(t, "registration listing completed", func() bool {
		return e.wake.sendsAllowed() && e.mod.Idle()
	})
}

func (e *subscriptionWakeSendEnv) waitIdle(t *testing.T) {
	t.Helper()
	waitWakeFor(t, "wake executor idle", e.mod.Idle)
}

func (e *subscriptionWakeSendEnv) trigger(t *testing.T) {
	t.Helper()
	triggerWakeChange(t, e.mod, e.db)
}

func (e *subscriptionWakeSendEnv) waitSent(t *testing.T, n int) []fakePeersMessage {
	t.Helper()
	var sent []fakePeersMessage
	waitWakeFor(t, fmt.Sprintf("%d successful sends", n), func() bool {
		sent = e.peer.Sent()
		return len(sent) >= n
	})
	e.waitIdle(t)
	return e.peer.Sent()
}

func (e *subscriptionWakeSendEnv) waitAttempts(t *testing.T, n int) []fakePeersMessage {
	t.Helper()
	var attempts []fakePeersMessage
	waitWakeFor(t, fmt.Sprintf("%d send attempts", n), func() bool {
		attempts = e.peer.SendAttempts()
		return len(attempts) >= n
	})
	e.waitIdle(t)
	return e.peer.SendAttempts()
}

func (e *subscriptionWakeSendEnv) waitPending(t *testing.T, sid session.SessionID,
	number int64, deadline time.Time,
) wakePending {
	t.Helper()
	var pending wakePending
	waitWakeFor(t, fmt.Sprintf("pending wake number %d at %v", number, deadline), func() bool {
		var ok bool
		pending, ok = e.mod.wakeState().pendingWake(sid)
		return ok && pending.Number == number && pending.Deadline.Equal(deadline)
	})
	return pending
}

func (e *subscriptionWakeSendEnv) waitNoPendingIdle(t *testing.T, sid session.SessionID) {
	t.Helper()
	waitWakeFor(t, "pending wake cleared and executor idle", func() bool {
		_, ok := e.mod.wakeState().pendingWake(sid)
		return !ok && e.mod.Idle()
	})
}

func (e *subscriptionWakeSendEnv) setScannedMax(number int64) {
	e.wake.mu.Lock()
	if number > e.wake.scannedMax {
		e.wake.scannedMax = number
	}
	e.wake.mu.Unlock()
}

func (e *subscriptionWakeSendEnv) open(t *testing.T, sid session.SessionID, key string) (eventsource.Subscription, *openSubscription, chan struct{}) {
	t.Helper()
	e.sess.setCaller(session.Caller{Session: session.Session{ID: sid}, Key: key})
	before := e.takeover.displaced.Load()
	sub, err := callOpen(t.Context(), e.mod)
	if err != nil {
		t.Fatalf("open subscription for session %d key %q: %v", sid, key, err)
	}
	if got := e.takeover.displaced.Load(); got != before+1 {
		t.Fatalf("Displaced calls after open = %d, want %d", got, before+1)
	}
	ch := e.takeover.channel(t, int(before))
	return sub, e.findSub(t, sid, ch), ch
}

func (e *subscriptionWakeSendEnv) findSub(t *testing.T, sid session.SessionID, ch <-chan struct{}) *openSubscription {
	t.Helper()
	st := e.mod.lookupSubscriptionState(sid)
	if st == nil {
		t.Fatalf("no subscription state for session %d", sid)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for sub := range st.subs {
		if sub.displaced == ch {
			return sub
		}
	}
	t.Fatalf("no subscription for session %d with takeover channel %p", sid, ch)
	return nil
}

func (e *subscriptionWakeSendEnv) write(t *testing.T, sub eventsource.Subscription, written ...mcpevents.Event) {
	t.Helper()
	sub.Written(t.Context(), written)
}

func (e *subscriptionWakeSendEnv) writeNotice(t *testing.T, sub eventsource.Subscription, number int64, createdAt time.Time) {
	t.Helper()
	e.write(t, sub, subscriptionEvent(number, createdAt))
}

func (e *subscriptionWakeSendEnv) restart(t *testing.T) *subscriptionWakeSendEnv {
	t.Helper()
	e.mod.Stop()
	return newSubscriptionWakeSendEnvOn(t, e.clk, e.assembly, nil)
}

func (e *subscriptionWakeSendEnv) lastSuccess(sid session.SessionID) (int64, time.Time) {
	return e.mod.wakeState().lastSuccess(sid)
}

func TestSubscriptionWakeSendCoalesce(t *testing.T) {
	t.Run("effective subscription delays first signal, merges maximum, and restarts after suppression", func(t *testing.T) {
		const address = "coalesce@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)

		start := env.clk.Now()
		n1 := seedWakeNotice(t, env.db, start, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		if pending, ok := env.mod.wakeState().pendingWake(1); ok {
			t.Fatalf("pending after opening subscription = %+v, want none", pending)
		}
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls after opening subscription = %d, want 0", got)
		}

		env.trigger(t)
		env.waitPending(t, 1, n1, start.Add(wakeCoalesceWindow))
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls within first effective window = %d, want 0", got)
		}

		env.clk.Advance(5 * time.Second)
		n2Created := env.clk.Now()
		n2 := seedWakeNotice(t, env.db, n2Created, 1)
		env.trigger(t)
		env.waitPending(t, 1, n2, start.Add(wakeCoalesceWindow))
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls after second signal in window = %d, want 0", got)
		}

		env.clk.Advance(10 * time.Second)
		sent := env.waitSent(t, 1)
		firstDeadline := start.Add(wakeCoalesceWindow)
		if len(sent) != 1 || sent[0].Address != address || sent[0].Text != wakeMessage(n2) ||
			!sent[0].SentAt.Equal(firstDeadline) {
			t.Fatalf("coalesced send = %+v, want %q to %q at %v", sent, wakeMessage(n2), address, firstDeadline)
		}
		state := env.mod.wakeState()
		if got := state.lastSuccessNumber(1); got != n2 {
			t.Fatalf("last success number = %d, want %d", got, n2)
		}
		if _, at := state.lastSuccess(1); !at.Equal(firstDeadline) {
			t.Fatalf("last success time = %v, want %v", at, firstDeadline)
		}

		// A later effective signal starts a new fifteen-second window from its
		// own time, not from the previous success time.
		env.clk.Advance(time.Second)
		n3Created := env.clk.Now()
		n3 := seedWakeNotice(t, env.db, n3Created, 1)
		signalAt := env.clk.Now()
		env.trigger(t)
		env.waitPending(t, 1, n3, signalAt.Add(wakeCoalesceWindow))
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls after subsequent signal = %d, want 1", got)
		}
		env.writeNotice(t, sub, n3, n3Created)
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls after suppressed due = %d, want 1", got)
		}
		if got := state.lastSuccessNumber(1); got != n2 {
			t.Fatalf("last success number after suppression = %d, want %d", got, n2)
		}
		if _, at := state.lastSuccess(1); !at.Equal(firstDeadline) {
			t.Fatalf("last success time after suppression = %v, want %v", at, firstDeadline)
		}

		// Suppression neither consumes quota nor prevents a fresh window.
		env.clk.Advance(time.Second)
		n4Created := env.clk.Now()
		n4 := seedWakeNotice(t, env.db, n4Created, 1)
		fresh := env.clk.Now()
		env.trigger(t)
		env.waitPending(t, 1, n4, fresh.Add(wakeCoalesceWindow))
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls before fresh window deadline = %d, want 1", got)
		}
		env.clk.Advance(wakeCoalesceWindow)
		sent = env.waitSent(t, 2)
		got := sentTo(sent, address)
		if len(got) != 2 || got[1].Text != wakeMessage(n4) || !got[1].SentAt.Equal(fresh.Add(wakeCoalesceWindow)) {
			t.Fatalf("send after fresh effective window = %+v, want %q at %v",
				got, wakeMessage(n4), fresh.Add(wakeCoalesceWindow))
		}
	})

	t.Run("startup and registration backfill signal waits full fifteen seconds", func(t *testing.T) {
		const address = "startup@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		start := env.clk.Now()
		n := seedWakeNotice(t, env.db, start, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.peer.SetRegistered(true)
		env.start(t)

		deadline := start.Add(wakeCoalesceWindow)
		env.waitPending(t, 1, n, deadline)
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls after startup backfill = %d, want 0", got)
		}
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("startup send = %+v, want %q at %v", sent, wakeMessage(n), deadline)
		}
	})

	t.Run("subscription closed before due falls back to baseline send", func(t *testing.T) {
		const address = "closed@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		start := env.clk.Now()
		n := seedWakeNotice(t, env.db, start, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		env.trigger(t)
		env.waitPending(t, 1, n, start.Add(wakeCoalesceWindow))
		sub.Close()
		if got := env.mod.wakeState().lastSuccessNumber(1); got != 0 {
			t.Fatalf("last success number after close = %d, want 0", got)
		}
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		deadline := start.Add(wakeCoalesceWindow)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("baseline send after close = %+v, want %q at %v", sent, wakeMessage(n), deadline)
		}
	})

	t.Run("failed send neither records success nor consumes quota", func(t *testing.T) {
		const address = "failsend@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		start := env.clk.Now()
		n1 := seedWakeNotice(t, env.db, start, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n1, start.Add(wakeCoalesceWindow))
		env.peer.FailSend(address, peers.ErrInboxUnwritable)
		env.clk.Advance(wakeCoalesceWindow)
		attempts := env.waitAttempts(t, 1)
		if len(attempts) != 1 || attempts[0].Err == nil {
			t.Fatalf("attempts after failed due = %+v, want one failed attempt", attempts)
		}
		if got := env.peer.Sent(); len(got) != 0 {
			t.Fatalf("successful sends after failure = %+v, want none", got)
		}
		state := env.mod.wakeState()
		if got := state.lastSuccessNumber(1); got != 0 {
			t.Fatalf("last success number after failure = %d, want 0", got)
		}
		if _, at := state.lastSuccess(1); !at.IsZero() {
			t.Fatalf("last success time after failure = %v, want zero", at)
		}

		env.clk.Advance(30 * time.Second)
		env.waitIdle(t)
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls after failed send without a new signal = %d, want 1", got)
		}
		env.peer.FailSend(address, nil)
		env.clk.Advance(time.Second)
		signalAt := env.clk.Now()
		n2 := seedWakeNotice(t, env.db, signalAt, 1)
		env.trigger(t)
		env.waitPending(t, 1, n2, signalAt.Add(wakeCoalesceWindow))
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls before recovered window deadline = %d, want 1", got)
		}
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		deadline := signalAt.Add(wakeCoalesceWindow)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n2) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("send after cleared failure = %+v, want %q at %v", sent, wakeMessage(n2), deadline)
		}
	})
}

func TestSubscriptionWakeSendSuppression(t *testing.T) {
	t.Run("written candidate suppresses at due and does not consume quota", func(t *testing.T) {
		const address = "suppress@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.writeNotice(t, sub, n, now)
		if union := env.mod.sessionWritten(1, now); len(union) != 1 {
			t.Fatalf("written union before due = %+v, want number %d", union, n)
		}
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls after suppression = %d, want 0", got)
		}
		state := env.mod.wakeState()
		if got := state.lastSuccessNumber(1); got != 0 {
			t.Fatalf("last success number after suppression = %d, want 0", got)
		}
		if _, at := state.lastSuccess(1); !at.IsZero() {
			t.Fatalf("last success time after suppression = %v, want zero", at)
		}

		env.clk.Advance(time.Second)
		signalAt := env.clk.Now()
		n2 := seedWakeNotice(t, env.db, signalAt, 1)
		env.trigger(t)
		env.waitPending(t, 1, n2, signalAt.Add(wakeCoalesceWindow))
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls on signal after suppression = %d, want 0", got)
		}
	})

	t.Run("failed written transaction still suppresses", func(t *testing.T) {
		fault := dbtest.NewWriteFault()
		env := newSubscriptionWakeSendEnvWithFault(t, fault)
		const address = "fault@b"
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		fault.Arm(1)
		env.writeNotice(t, sub, n, now)
		if !fault.Fired() {
			t.Fatal("write fault did not fire")
		}
		if got := recipientDeliveredAt(t, env.db, 1, n); got != nil {
			t.Fatalf("delivered_at after failed write = %v, want nil", got)
		}
		if union := env.mod.sessionWritten(1, env.clk.Now()); len(union) != 1 {
			t.Fatalf("written union after failed transaction = %+v, want number %d", union, n)
		}
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls after failed write suppression = %d, want 0", got)
		}
		if got := env.mod.wakeState().lastSuccessNumber(1); got != 0 {
			t.Fatalf("last success number after failed write suppression = %d, want 0", got)
		}
	})

	t.Run("delivered_at without written union does not suppress", func(t *testing.T) {
		const address = "delivered@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		setRecipientDeliveredAt(t, env.db, 1, n, now)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		if union := env.mod.sessionWritten(1, now); len(union) != 0 {
			t.Fatalf("written union before due = %+v, want empty", union)
		}
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		deadline := now.Add(wakeCoalesceWindow)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("send with delivered_at but no union = %+v, want %q at %v",
				sent, wakeMessage(n), deadline)
		}
	})

	t.Run("no effective subscription ignores written union and sends baseline", func(t *testing.T) {
		const address = "invalid@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		t0 := env.clk.Now()
		n61 := seedWakeNotice(t, env.db, t0, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n61, t0.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n61) {
			t.Fatalf("first send = %+v, want %q", sent, wakeMessage(n61))
		}

		env.clk.Advance(time.Second)
		write61At := env.clk.Now()
		env.writeNotice(t, sub, n61, t0)
		if d := t0.Add(4 * time.Minute).Sub(env.clk.Now()); d > 0 {
			env.clk.Advance(d)
		}
		n62Created := env.clk.Now()
		n62 := seedWakeNotice(t, env.db, n62Created, 1)
		env.setScannedMax(n62)
		env.writeNotice(t, sub, n62, n62Created)
		expireAt := write61At.Add(subscriptionWrittenRetention)
		if d := expireAt.Sub(env.clk.Now()); d > 0 {
			env.clk.Advance(d)
		}
		env.waitIdle(t)
		if env.mod.effectiveSubscription(1) {
			t.Fatal("effectiveSubscription after n61 expiry = true, want false")
		}
		union := env.mod.sessionWritten(1, env.clk.Now())
		if len(union) != 1 {
			t.Fatalf("written union after n61 expiry = %+v, want only n62", union)
		}
		if _, ok := union[n62]; !ok {
			t.Fatalf("written union after n61 expiry missing n62: %+v", union)
		}

		env.wake.handleSignals(t.Context(), map[session.SessionID]int64{1: n62})
		sent = env.waitSent(t, 2)
		if len(sent) != 2 || sent[1].Text != wakeMessage(n62) {
			t.Fatalf("send with invalid subscription = %+v, want second %q", sent, wakeMessage(n62))
		}
	})

	for _, tc := range []struct {
		name     string
		writeMax bool
	}{
		{name: "maximum written only", writeMax: true},
		{name: "lower written only", writeMax: false},
	} {
		t.Run("any candidate outside union sends maximum/"+tc.name, func(t *testing.T) {
			const address = "multi@b"
			env := newSubscriptionWakeSendEnv(t)
			env.sess.setAddress(1, address)
			env.peer.SetMembers(address)
			env.start(t)
			env.register(t)
			now := env.clk.Now()
			lower := seedWakeNotice(t, env.db, now, 1)
			maximum := seedWakeNotice(t, env.db, now, 1)
			if lower >= maximum {
				t.Fatalf("seeded numbers = %d, %d, want increasing", lower, maximum)
			}
			sub, _, _ := env.open(t, 1, "key-1")
			defer sub.Close()
			env.trigger(t)
			env.waitPending(t, 1, maximum, now.Add(wakeCoalesceWindow))
			if tc.writeMax {
				env.writeNotice(t, sub, maximum, now)
			} else {
				env.writeNotice(t, sub, lower, now)
			}
			env.clk.Advance(wakeCoalesceWindow)
			sent := env.waitSent(t, 1)
			deadline := now.Add(wakeCoalesceWindow)
			if len(sent) != 1 || sent[0].Text != wakeMessage(maximum) || !sent[0].SentAt.Equal(deadline) {
				t.Fatalf("send with partial union = %+v, want %q at %v",
					sent, wakeMessage(maximum), deadline)
			}
			if got := env.mod.wakeState().lastSuccessNumber(1); got != maximum {
				t.Fatalf("last success number = %d, want %d", got, maximum)
			}
		})
	}

	t.Run("written record leaves union when its subscription closes", func(t *testing.T) {
		const address = "leaveunion@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		subA, _, _ := env.open(t, 1, "key-1")
		defer subA.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.writeNotice(t, subA, n, now)
		if union := env.mod.sessionWritten(1, env.clk.Now()); len(union) != 1 {
			t.Fatalf("written union before opening B = %+v, want number %d", union, n)
		}
		subB, _, _ := env.open(t, 1, "key-1")
		defer subB.Close()
		subA.Close()
		if !env.mod.effectiveSubscription(1) {
			t.Fatal("subscription after closing A with B open = not effective, want effective")
		}
		if union := env.mod.sessionWritten(1, env.clk.Now()); len(union) != 0 {
			t.Fatalf("written union after closing A = %+v, want empty", union)
		}
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		deadline := now.Add(wakeCoalesceWindow)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("send after record left union = %+v, want %q at %v",
				sent, wakeMessage(n), deadline)
		}
	})

	t.Run("written record remains in union while another counted subscription retains it", func(t *testing.T) {
		const address = "keepunion@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		subA, _, _ := env.open(t, 1, "key-1")
		defer subA.Close()
		subB, _, _ := env.open(t, 1, "key-1")
		defer subB.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.writeNotice(t, subA, n, now)
		env.writeNotice(t, subB, n, now)
		subA.Close()
		if !env.mod.effectiveSubscription(1) {
			t.Fatal("subscription after closing A with B open = not effective, want effective")
		}
		if union := env.mod.sessionWritten(1, env.clk.Now()); len(union) != 1 {
			t.Fatalf("written union after closing A = %+v, want number %d", union, n)
		}
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls after shared write suppression = %d, want 0", got)
		}
		if got := env.mod.wakeState().lastSuccessNumber(1); got != 0 {
			t.Fatalf("last success number after shared write suppression = %d, want 0", got)
		}
	})

	t.Run("restart with empty written records does not suppress", func(t *testing.T) {
		const address = "restart@b"
		first := newSubscriptionWakeSendEnv(t)
		first.sess.setAddress(1, address)
		first.peer.SetMembers(address)
		first.start(t)
		first.register(t)
		now := first.clk.Now()
		n := seedWakeNotice(t, first.db, now, 1)
		sub, _, _ := first.open(t, 1, "key-1")
		first.writeNotice(t, sub, n, now)
		if got := recipientDeliveredAt(t, first.db, 1, n); got == nil {
			t.Fatal("delivered_at before restart = nil, want recorded by Written")
		}
		sub.Close()

		second := first.restart(t)
		second.sess.setAddress(1, address)
		second.peer.SetMembers(address)
		sub2, _, _ := second.open(t, 1, "key-1")
		defer sub2.Close()
		second.peer.SetRegistered(true)
		second.start(t)
		deadline := second.clk.Now().Add(wakeCoalesceWindow)
		second.waitPending(t, 1, n, deadline)
		if union := second.mod.sessionWritten(1, second.clk.Now()); len(union) != 0 {
			t.Fatalf("written union after restart = %+v, want empty", union)
		}
		if got := second.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls after restart startup backfill = %d, want 0", got)
		}
		second.clk.Advance(wakeCoalesceWindow)
		sent := second.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("send after restart = %+v, want %q at %v", sent, wakeMessage(n), deadline)
		}
		if got := recipientDeliveredAt(t, first.db, 1, n); got == nil {
			t.Fatal("delivered_at after restart send = nil, want retained")
		}
	})
}

func TestSubscriptionWakeSendPrecheck(t *testing.T) {
	t.Run("queried_at excludes older candidates from union check", func(t *testing.T) {
		const address = "queried-old@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		setWakeRead(t, env.db, 1, &now)
		seedWakeNotice(t, env.db, now.Add(-time.Second), 1)
		equal := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.writeNotice(t, sub, equal, now)
		env.trigger(t)
		env.waitPending(t, 1, equal, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls with older candidate excluded from union check = %d, want 0", got)
		}
	})

	t.Run("candidate at queried_at counts and sends when unwritten", func(t *testing.T) {
		const address = "queried-equal@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		setWakeRead(t, env.db, 1, &now)
		old := seedWakeNotice(t, env.db, now.Add(-time.Second), 1)
		equal := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.writeNotice(t, sub, old, now)
		env.trigger(t)
		env.waitPending(t, 1, equal, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		deadline := now.Add(wakeCoalesceWindow)
		if len(sent) != 1 || sent[0].Text != wakeMessage(equal) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("send at queried_at candidate = %+v, want %q at %v",
				sent, wakeMessage(equal), deadline)
		}
	})

	t.Run("all candidates before queried_at do not send", func(t *testing.T) {
		const address = "queried-none@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		setWakeRead(t, env.db, 1, &now)
		old := seedWakeNotice(t, env.db, now.Add(-time.Second), 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, old, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls with no candidate at or after queried_at = %d, want 0", got)
		}
		if got := env.mod.wakeState().lastSuccessNumber(1); got != 0 {
			t.Fatalf("last success number = %d, want 0", got)
		}
	})

	t.Run("last success filters older candidates before union check", func(t *testing.T) {
		const address = "lastsucc@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		n1 := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n1, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n1) {
			t.Fatalf("first send = %+v, want %q", sent, wakeMessage(n1))
		}

		env.clk.Advance(time.Second)
		n2Created := env.clk.Now()
		n2 := seedWakeNotice(t, env.db, n2Created, 1)
		env.trigger(t)
		env.waitPending(t, 1, n2, n2Created.Add(wakeCoalesceWindow))
		env.writeNotice(t, sub, n2, n2Created)
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls after last-success filtered suppression = %d, want 1", got)
		}
		state := env.mod.wakeState()
		if got := state.lastSuccessNumber(1); got != n1 {
			t.Fatalf("last success number = %d, want %d", got, n1)
		}
		if _, at := state.lastSuccess(1); !at.Equal(now.Add(wakeCoalesceWindow)) {
			t.Fatalf("last success time = %v, want %v", at, now.Add(wakeCoalesceWindow))
		}
	})

	t.Run("no candidate above last success does not send", func(t *testing.T) {
		const address = "nolast@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		env.waitSent(t, 1)

		env.clk.Advance(time.Second)
		signalAt := env.clk.Now()
		env.wake.handleSignals(t.Context(), map[session.SessionID]int64{1: n})
		env.waitPending(t, 1, n, signalAt.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls with no candidate above last success = %d, want 1", got)
		}
		if got := env.mod.wakeState().lastSuccessNumber(1); got != n {
			t.Fatalf("last success number = %d, want %d", got, n)
		}
	})

	t.Run("no saved address does not send", func(t *testing.T) {
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setSessions(session.Session{ID: 1, Name: "no-address"})
		env.peer.SetMembers()
		env.start(t)
		env.register(t)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendAttempts(); len(got) != 0 {
			t.Fatalf("send attempts without saved address = %+v, want none", got)
		}
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("Members calls without saved address = %d, want 1", got)
		}
	})

	t.Run("invalid address blocks send after restricted listing", func(t *testing.T) {
		const address = "bad@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers()
		env.start(t)
		env.register(t)
		if env.mod.wakeAddresses().addressValid(1, address) {
			t.Fatal("registration listing did not invalidate absent saved address")
		}
		env.clk.Advance(time.Minute)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendAttempts(); len(got) != 0 {
			t.Fatalf("send attempts for invalid address = %+v, want none", got)
		}
		if got := env.peer.MembersCalls(); got != 2 {
			t.Fatalf("Members calls for invalid address = %d, want 2", got)
		}
	})

	t.Run("restricted listing recovery allows send", func(t *testing.T) {
		const address = "back@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers()
		env.start(t)
		env.register(t)
		if env.mod.wakeAddresses().addressValid(1, address) {
			t.Fatal("registration listing did not invalidate absent saved address")
		}
		env.clk.Advance(time.Minute)
		env.peer.SetMembers(address)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		deadline := now.Add(wakeCoalesceWindow)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("send after address recovery = %+v, want %q at %v", sent, wakeMessage(n), deadline)
		}
		if !env.mod.wakeAddresses().addressValid(1, address) {
			t.Fatal("address remained invalid after recovery listing")
		}
		if got := env.peer.MembersCalls(); got != 2 {
			t.Fatalf("Members calls after recovery = %d, want 2", got)
		}
	})

	t.Run("unregistered does not send or list", func(t *testing.T) {
		const address = "unreg@b"
		env := newSubscriptionWakeSendEnv(t)
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
		env.start(t)
		now := env.clk.Now()
		n := seedWakeNotice(t, env.db, now, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.trigger(t)
		env.waitPending(t, 1, n, now.Add(wakeCoalesceWindow))
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendAttempts(); len(got) != 0 {
			t.Fatalf("send attempts while unregistered = %+v, want none", got)
		}
		if got := env.peer.MembersCalls(); got != 0 {
			t.Fatalf("Members calls while unregistered = %d, want 0", got)
		}
	})
}

func TestSubscriptionWakeSendConcurrent(t *testing.T) {
	const address = "race@b"
	env := newSubscriptionWakeSendEnv(t)
	env.sess.setAddress(1, address)
	env.peer.SetMembers(address)
	env.start(t)
	env.register(t)
	now := env.clk.Now()
	n1 := seedWakeNotice(t, env.db, now, 1)
	n2 := seedWakeNotice(t, env.db, now, 1)
	n3 := seedWakeNotice(t, env.db, now, 1)
	env.setScannedMax(n3)
	subA, _, chA := env.open(t, 1, "key-1")
	subB, _, chB := env.open(t, 1, "key-1")
	env.writeNotice(t, subA, n1, now)
	env.writeNotice(t, subB, n2, now)

	const rounds = 60
	ctx := t.Context()
	var (
		wg       sync.WaitGroup
		progress atomic.Int32
		errs     = make(chan error, rounds)
		start    = make(chan struct{})
	)
	run := func(fn func(i int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range rounds {
				fn(i)
			}
		}()
	}
	run(func(int) {
		env.wake.handleSignals(ctx, map[session.SessionID]int64{1: n3})
		progress.Add(1)
	})
	run(func(int) {
		env.wake.processDuePending(ctx)
		env.clk.Advance(time.Second)
		progress.Add(1)
	})
	run(func(int) {
		at := env.clk.Now().UTC()
		if err := writeQueryRead(env.db, 1, &at); err != nil {
			select {
			case errs <- err:
			default:
			}
			return
		}
		env.mod.confirmSubscriptionPushed(1, n1, at)
		env.mod.confirmSubscriptionPushed(1, n2, at)
		_ = env.mod.effectiveSubscription(1)
		_ = env.mod.subscriptionWrittenContainsAll(1, []int64{n1, n2}, at)
	})
	run(func(int) {
		subB.Written(ctx, []mcpevents.Event{subscriptionEvent(n3, now)})
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		waitProgress := func(target int32) {
			deadline := time.Now().Add(wakeWaitLimit)
			for progress.Load() < target {
				if time.Now().After(deadline) {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}
		waitProgress(5)
		close(chA)
		waitProgress(15)
		subA.Close()
		waitProgress(30)
		close(chB)
		waitProgress(45)
		subB.Close()
	}()
	close(start)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("concurrent subscription wake send deadlocked")
	}
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent query read update failed: %v", err)
	}
	env.clk.Advance(10 * time.Minute)
	env.waitIdle(t)
}

func TestSubscriptionWakeSendRaceNoLockHeldDB(t *testing.T) {
	const address = "lock@b"
	env := newSubscriptionWakeSendEnv(t)
	env.sess.setAddress(1, address)
	env.peer.SetMembers(address)
	now := env.clk.Now()
	n := seedWakeNotice(t, env.db, now, 1)
	sub, _, _ := env.open(t, 1, "key-1")
	defer sub.Close()
	if !env.mod.effectiveSubscription(1) {
		t.Fatal("subscription before race = not effective, want effective")
	}
	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	entered := make(chan struct{})
	release := make(chan struct{})
	txDone := make(chan error, 1)
	go func() {
		txDone <- dbtx.Write(t.Context(), env.db, func(tx *gorm.DB) error {
			close(entered)
			<-release
			env.mod.confirmSubscriptionPushed(1, n, now)
			_ = env.mod.effectiveSubscription(1)
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(wakeWaitLimit):
		t.Fatal("lock-holding transaction did not start")
	}

	type candidateResult struct {
		target wakeSendTarget
		ok     bool
	}
	sendDone := make(chan candidateResult, 1)
	go func() {
		target, ok := env.wake.sendCandidate(t.Context(), 1, false)
		sendDone <- candidateResult{target: target, ok: ok}
	}()
	deadline := time.Now().Add(wakeWaitLimit)
	for sqlDB.Stats().WaitCount < 1 {
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("send candidate did not wait for the database connection")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)

	select {
	case err := <-txDone:
		if err != nil {
			t.Fatalf("lock-holding transaction failed: %v", err)
		}
	case <-time.After(wakeWaitLimit):
		t.Fatal("transaction deadlocked waiting for the session lock")
	}
	select {
	case res := <-sendDone:
		if !res.ok || res.target.Address != address || res.target.Number != n {
			t.Fatalf("send candidate = %+v ok=%v, want %q number %d", res.target, res.ok, address, n)
		}
	case <-time.After(wakeWaitLimit):
		t.Fatal("send candidate deadlocked waiting for the database or session lock")
	}
}

func writeQueryRead(db *gorm.DB, sid session.SessionID, at *time.Time) error {
	var queried any
	if at != nil {
		queried = at.UTC()
	}
	return db.Exec(
		`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)
		ON CONFLICT(session_id) DO UPDATE SET queried_at = excluded.queried_at`,
		int64(sid), queried,
	).Error
}
