package notify

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func newSubscriptionWakeBackfillEnv(t *testing.T) *subscriptionWakeSendEnv {
	t.Helper()
	env := newSubscriptionWakeSendEnv(t)
	wireSubscriptionWakeBackfill(env)
	return env
}

func wireSubscriptionWakeBackfill(env *subscriptionWakeSendEnv) {
	env.mod.subscriptionWakeBackfill = env.wake.backfillSubscriptionNow
	env.mod.subscriptionWakeBackfillDeferred = env.wake.enqueueSubscriptionBackfillQuery
}

func startSubscriptionWakeBackfillEnv(t *testing.T, address string) *subscriptionWakeSendEnv {
	t.Helper()
	env := newSubscriptionWakeBackfillEnv(t)
	if address != "" {
		env.sess.setAddress(1, address)
		env.peer.SetMembers(address)
	}
	env.start(t)
	env.register(t)
	return env
}

type subscriptionWakeDeliveryRecorder struct {
	mu      sync.Mutex
	signals []map[session.SessionID]int64
}

func (r *subscriptionWakeDeliveryRecorder) record(signals map[session.SessionID]int64) {
	r.mu.Lock()
	r.signals = append(r.signals, cloneWakeSignals(signals))
	r.mu.Unlock()
}

func (r *subscriptionWakeDeliveryRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.signals)
}

func (r *subscriptionWakeDeliveryRecorder) snapshot() []map[session.SessionID]int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]map[session.SessionID]int64, len(r.signals))
	for i, signal := range r.signals {
		out[i] = cloneWakeSignals(signal)
	}
	return out
}

func recordSubscriptionWakeDeliveries(env *subscriptionWakeSendEnv) *subscriptionWakeDeliveryRecorder {
	rec := &subscriptionWakeDeliveryRecorder{}
	original := env.wake.deliverSignals
	env.wake.deliverSignals = func(ctx context.Context, signals map[session.SessionID]int64) {
		rec.record(signals)
		if original != nil {
			original(ctx, signals)
		}
	}
	return rec
}

func backfillKeyState(t *testing.T, m *module, sid session.SessionID, key string,
	ch <-chan struct{},
) (exists, invalid, retired bool, lastConfirm time.Time) {
	t.Helper()
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return false, false, false, time.Time{}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.wake == nil {
		return false, false, false, time.Time{}
	}
	ks := st.wake.byIdentity[subscriptionWakeIdentity{key: key, displaced: ch}]
	if ks == nil {
		return false, false, false, time.Time{}
	}
	return true, ks.invalid, ks.retired, ks.lastConfirm
}

func TestSubscriptionWakeBackfillClose(t *testing.T) {
	const address = "backfill-close@b"

	t.Run("counted close sends max notification after queried_at once", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		old := seedWakeNotice(t, env.db, t0.Add(-time.Minute), 1)
		n := seedWakeNotice(t, env.db, t0, 1)
		if old <= 0 || old >= n {
			t.Fatalf("seeded numbers old=%d n=%d, want increasing positive numbers", old, n)
		}
		env.setScannedMax(n)
		if err := writeQueryRead(env.db, 1, &t0); err != nil {
			t.Fatalf("write queried_at: %v", err)
		}
		rec := recordSubscriptionWakeDeliveries(env)
		sub, _, _ := env.open(t, 1, "key-1")

		sub.Close()
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Address != address || sent[0].Text != wakeMessage(n) ||
			!sent[0].SentAt.Equal(t0) {
			t.Fatalf("sent after close = %+v, want one %q to %q at %v",
				sent, wakeMessage(n), address, t0)
		}
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send calls after close = %d, want 1", got)
		}
		signals := rec.snapshot()
		if len(signals) != 1 || len(signals[0]) != 1 || signals[0][1] != n {
			t.Fatalf("delivered signals after close = %v, want one signal for session 1 number %d",
				signals, n)
		}
		if got := env.takeover.releases.Load(); got != 1 {
			t.Fatalf("released takeover channels = %d, want 1", got)
		}
		if got := subscriptionTableLen(env.mod, 1); got != 0 {
			t.Fatalf("subscription table length after close = %d, want 0", got)
		}

		sub.Close()
		env.waitIdle(t)
		if got := len(env.peer.Sent()); got != 1 {
			t.Fatalf("sends after repeated close = %d, want still 1", got)
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("backfill signals after repeated close = %d, want still 1", got)
		}
		if got := env.takeover.releases.Load(); got != 1 {
			t.Fatalf("release calls after repeated close = %d, want still 1", got)
		}
	})

	t.Run("unqueried session includes all notifications", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n)
		rec := recordSubscriptionWakeDeliveries(env)
		sub, _, _ := env.open(t, 1, "key-1")

		sub.Close()
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) {
			t.Fatalf("sent after unqueried close = %+v, want %q", sent, wakeMessage(n))
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("delivered signals after unqueried close = %d, want 1", got)
		}
	})

	t.Run("notification created before queried_at sends nothing", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		queriedAt := t0.Add(time.Minute)
		env.setScannedMax(n)
		if err := writeQueryRead(env.db, 1, &queriedAt); err != nil {
			t.Fatalf("write queried_at: %v", err)
		}
		rec := recordSubscriptionWakeDeliveries(env)
		sub, _, _ := env.open(t, 1, "key-1")

		sub.Close()
		env.waitIdle(t)
		if got := len(env.peer.Sent()); got != 0 {
			t.Fatalf("sends after close with notification before queried_at = %d, want 0", got)
		}
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send attempts after close with notification before queried_at = %d, want 0", got)
		}
		if got := rec.count(); got != 0 {
			t.Fatalf("delivered signals with notification before queried_at = %d, want 0", got)
		}
	})
}

func TestSubscriptionWakeBackfillTakeover(t *testing.T) {
	const (
		oldAddress = "backfill-old@b"
		newAddress = "backfill-new@b"
	)

	t.Run("displaced channel sends once to new address and old close or write does not repeat", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, oldAddress)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n)
		rec := recordSubscriptionWakeDeliveries(env)
		sub, tracked, ch := env.open(t, 1, "key-1")
		env.writeNotice(t, sub, n, t0)
		env.sess.setAddress(1, newAddress)
		env.peer.SetMembers(newAddress)

		close(ch)
		waitForDisplacedClosed(t, env.mod.lookupSubscriptionState(1), tracked)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Address != newAddress || sent[0].Text != wakeMessage(n) ||
			!sent[0].SentAt.Equal(t0) {
			t.Fatalf("takeover send = %+v, want %q to %q at %v",
				sent, wakeMessage(n), newAddress, t0)
		}
		if union := env.mod.sessionWritten(1, env.clk.Now()); len(union) != 0 {
			t.Fatalf("written union after takeover = %+v, want empty", union)
		}
		if signals := rec.snapshot(); len(signals) != 1 || signals[0][1] != n {
			t.Fatalf("signals after takeover = %v, want one signal for number %d", signals, n)
		}

		// A late Written and Close from the displaced subscription must not
		// re-enter the union or that generation's backfill.
		env.writeNotice(t, sub, n, t0)
		if union := env.mod.sessionWritten(1, env.clk.Now()); len(union) != 0 {
			t.Fatalf("written union after late old write = %+v, want empty", union)
		}
		st := env.mod.lookupSubscriptionState(1)
		st.mu.Lock()
		env.mod.onKeyChannelClosedLocked(st, tracked)
		st.mu.Unlock()
		env.mod.flushSubscriptionWakeEvents(st)
		sub.Close()
		env.waitIdle(t)
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send attempts after late old write, duplicate callback and close = %d, want 1", got)
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("backfill signals after late old write, duplicate callback and close = %d, want 1", got)
		}
		if got := subscriptionTableLen(env.mod, 1); got != 0 {
			t.Fatalf("subscription table length after old close = %d, want 0", got)
		}
		if got := env.takeover.releases.Load(); got != 1 {
			t.Fatalf("released takeover channels = %d, want 1", got)
		}
	})

	t.Run("new generation starts without old invalidation or lastConfirm", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, oldAddress)
		t0 := env.clk.Now()
		n61 := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n61)
		rec := recordSubscriptionWakeDeliveries(env)
		subA, trackedA, ch1 := env.open(t, 1, "key-1")
		env.writeNotice(t, subA, n61, t0)

		env.clk.Advance(time.Minute)
		confirmAt := env.clk.Now()
		if !env.mod.confirmSubscriptionPushed(1, n61, confirmAt) {
			t.Fatal("confirmSubscriptionPushed(61) = false, want true")
		}
		env.clk.Advance(time.Minute)
		env.waitIdle(t)
		t2 := env.clk.Now()
		n62 := seedWakeNotice(t, env.db, t2, 1)
		env.setScannedMax(n62)
		env.writeNotice(t, subA, n62, t2)

		env.clk.Advance(subscriptionWrittenRetention)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n62) {
			t.Fatalf("expiry send = %+v, want %q", sent, wakeMessage(n62))
		}
		_, invalid, retired, lastConfirm := backfillKeyState(t, env.mod, 1, "key-1", ch1)
		if !invalid || retired || !lastConfirm.Equal(confirmAt) {
			t.Fatalf("old key state invalid=%v retired=%v lastConfirm=%v, want true false %v",
				invalid, retired, lastConfirm, confirmAt)
		}
		beforeSignals := rec.count()

		close(ch1)
		waitForDisplacedClosed(t, env.mod.lookupSubscriptionState(1), trackedA)
		waitWakeFor(t, "channel close backfill signal", func() bool {
			return rec.count() >= beforeSignals+1
		})
		env.clk.Advance(time.Second)
		env.waitIdle(t)
		if got := rec.count(); got != beforeSignals+1 {
			t.Fatalf("signals after channel close = %d, want %d", got, beforeSignals+1)
		}

		ch2 := make(chan struct{})
		env.sess.setCaller(session.Caller{Session: session.Session{ID: 1}, Key: "key-1"})
		env.sess.setDisplacedFn(func(context.Context) (<-chan struct{}, func()) {
			return ch2, func() {}
		})
		subB, err := callOpen(t.Context(), env.mod)
		if err != nil {
			t.Fatalf("open subscription on new channel: %v", err)
		}
		defer subB.Close()
		if !env.mod.effectiveSubscription(1) {
			t.Fatal("new generation subscription is not effective")
		}
		exists, newInvalid, newRetired, newLastConfirm := backfillKeyState(t, env.mod, 1, "key-1", ch2)
		if !exists || newInvalid || newRetired || !newLastConfirm.IsZero() {
			t.Fatalf("new key state exists=%v invalid=%v retired=%v lastConfirm=%v, want true false false zero",
				exists, newInvalid, newRetired, newLastConfirm)
		}
		afterOpenSignals := rec.count()
		subA.Close()
		env.waitIdle(t)
		if got := rec.count(); got != afterOpenSignals {
			t.Fatalf("signals after old subscription close = %d, want still %d", got, afterOpenSignals)
		}
		if got := len(env.peer.Sent()); got != 1 {
			t.Fatalf("sends after opening new generation and closing old subscription = %d, want 1", got)
		}
	})

	t.Run("shared channel triggers once and later closes do not repeat", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, newAddress)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n)
		rec := recordSubscriptionWakeDeliveries(env)
		subA, trackedA, ch := env.open(t, 1, "key-1")
		env.sess.setCaller(session.Caller{Session: session.Session{ID: 1}, Key: "key-1"})
		env.sess.setDisplacedFn(func(context.Context) (<-chan struct{}, func()) {
			return ch, func() { env.takeover.releases.Add(1) }
		})
		subB, err := callOpen(t.Context(), env.mod)
		if err != nil {
			t.Fatalf("open second shared-channel subscription: %v", err)
		}
		st := env.mod.lookupSubscriptionState(1)
		st.mu.Lock()
		var trackedB *openSubscription
		for sub := range st.subs {
			if sub != trackedA && sub.displaced == ch {
				trackedB = sub
				break
			}
		}
		st.mu.Unlock()
		if trackedB == nil {
			t.Fatal("second shared-channel subscription not found")
		}

		close(ch)
		waitForDisplacedClosed(t, st, trackedA)
		waitForDisplacedClosed(t, st, trackedB)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) {
			t.Fatalf("shared channel send = %+v, want %q", sent, wakeMessage(n))
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("shared channel backfill signals = %d, want 1", got)
		}
		subA.Close()
		subB.Close()
		env.waitIdle(t)
		if got := rec.count(); got != 1 {
			t.Fatalf("backfill signals after old closes = %d, want still 1", got)
		}
		if got := len(env.peer.Sent()); got != 1 {
			t.Fatalf("sends after old closes = %d, want still 1", got)
		}
		if got := env.takeover.releases.Load(); got != 2 {
			t.Fatalf("released takeover channels = %d, want 2", got)
		}
	})
}

func TestSubscriptionWakeBackfillExpiry(t *testing.T) {
	const address = "backfill-expiry@b"

	t.Run("earliest unconfirmed write at five minutes triggers once and later writes do not repeat", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n61 := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n61)
		rec := recordSubscriptionWakeDeliveries(env)
		sub, tracked, ch := env.open(t, 1, "key-1")
		env.writeNotice(t, sub, n61, t0)

		env.clk.Advance(time.Minute)
		env.waitIdle(t)
		t1 := env.clk.Now()
		n62 := seedWakeNotice(t, env.db, t1, 1)
		env.setScannedMax(n62)
		env.writeNotice(t, sub, n62, t1)

		expiry := t0.Add(subscriptionWrittenRetention)
		env.clk.Advance(4 * time.Minute)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n62) || !sent[0].SentAt.Equal(expiry) {
			t.Fatalf("expiry send = %+v, want %q at %v", sent, wakeMessage(n62), expiry)
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("signals after first expiry = %d, want 1: %v", got, rec.snapshot())
		}
		if got := subscriptionTableLen(env.mod, 1); got != 1 {
			t.Fatalf("subscription table length after invalidation = %d, want 1", got)
		}
		union := env.mod.sessionWritten(1, env.clk.Now())
		if len(union) != 1 {
			t.Fatalf("written union at first expiry = %+v, want only %d", union, n62)
		}
		if _, ok := union[n62]; !ok {
			t.Fatalf("written union at first expiry missing %d: %+v", n62, union)
		}
		_, invalid, _, _ := backfillKeyState(t, env.mod, 1, "key-1", ch)
		if !invalid {
			t.Fatal("key state after expiry invalid=false, want true")
		}
		if env.mod.effectiveSubscription(1) {
			t.Fatal("effectiveSubscription after expiry = true, want false")
		}
		if got := len(env.mod.writtenRecords(env.mod.lookupSubscriptionState(1), tracked)); got != 1 {
			t.Fatalf("written records after first expiry = %d, want 1", got)
		}

		// The later write expires without another invalidation or signal.
		env.clk.Advance(time.Minute)
		env.waitIdle(t)
		if got := len(env.mod.writtenRecords(env.mod.lookupSubscriptionState(1), tracked)); got != 0 {
			t.Fatalf("written records after second expiry = %d, want 0", got)
		}
		if got := len(env.peer.Sent()); got != 1 {
			t.Fatalf("sends after second expiry = %d, want 1", got)
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("signals after second expiry = %d, want 1", got)
		}
		if got := strings.Count(env.logs.String(), "subscription wake invalidated"); got != 1 {
			t.Fatalf("invalidation logs = %d, want 1: %s", got, env.logs.String())
		}

		// A new write after invalidation does not reset or repeat the trigger.
		env.clk.Advance(time.Second)
		env.waitIdle(t)
		tAfter := env.clk.Now()
		n63 := seedWakeNotice(t, env.db, tAfter, 1)
		env.setScannedMax(n63)
		env.writeNotice(t, sub, n63, tAfter)
		env.clk.Advance(subscriptionWrittenRetention)
		env.waitIdle(t)
		if got := len(env.mod.writtenRecords(env.mod.lookupSubscriptionState(1), tracked)); got != 0 {
			t.Fatalf("written records after post-invalidation write expiry = %d, want 0", got)
		}
		if got := len(env.peer.Sent()); got != 1 {
			t.Fatalf("sends after post-invalidation write expiry = %d, want 1", got)
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("signals after post-invalidation write expiry = %d, want 1", got)
		}
		if got := strings.Count(env.logs.String(), "subscription wake invalidated"); got != 1 {
			t.Fatalf("invalidation logs after post-invalidation write = %d, want 1", got)
		}
	})

	t.Run("confirmed retained write restores and does not trigger again", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n61 := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n61)
		rec := recordSubscriptionWakeDeliveries(env)
		sub, _, ch := env.open(t, 1, "key-1")
		env.writeNotice(t, sub, n61, t0)

		env.clk.Advance(2 * time.Minute)
		env.waitIdle(t)
		t2 := env.clk.Now()
		n62 := seedWakeNotice(t, env.db, t2, 1)
		env.setScannedMax(n62)
		env.writeNotice(t, sub, n62, t2)

		env.clk.Advance(3 * time.Minute)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n62) {
			t.Fatalf("invalidation send = %+v, want %q", sent, wakeMessage(n62))
		}
		_, invalid, _, _ := backfillKeyState(t, env.mod, 1, "key-1", ch)
		if !invalid {
			t.Fatal("key state before late confirmation invalid=false, want true")
		}
		confirmAt := env.clk.Now()
		if !env.mod.confirmSubscriptionPushed(1, n62, confirmAt) {
			t.Fatal("confirmSubscriptionPushed(62) = false, want true")
		}
		if !env.mod.effectiveSubscription(1) {
			t.Fatal("effectiveSubscription after confirmation = false, want true")
		}
		_, invalid, _, lastConfirm := backfillKeyState(t, env.mod, 1, "key-1", ch)
		if invalid || !lastConfirm.Equal(confirmAt) {
			t.Fatalf("key state after confirmation invalid=%v lastConfirm=%v, want false %v",
				invalid, lastConfirm, confirmAt)
		}

		env.clk.Advance(2 * time.Minute)
		env.waitIdle(t)
		if !env.mod.effectiveSubscription(1) {
			t.Fatal("effectiveSubscription after confirmed write expiry = false, want true")
		}
		if got := len(env.peer.Sent()); got != 1 {
			t.Fatalf("sends after confirmed write expiry = %d, want 1", got)
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("signals after confirmed write expiry = %d, want 1: %v", got, rec.snapshot())
		}
	})

	t.Run("pushed on removed number cannot restore invalidation", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n61 := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n61)
		rec := recordSubscriptionWakeDeliveries(env)
		sub, _, ch := env.open(t, 1, "key-1")
		env.writeNotice(t, sub, n61, t0)

		env.clk.Advance(subscriptionWrittenRetention)
		env.waitSent(t, 1)
		now := env.clk.Now()
		if env.mod.confirmSubscriptionPushed(1, n61, now) {
			t.Fatal("confirmSubscriptionPushed on removed number = true, want false")
		}
		if env.mod.effectiveSubscription(1) {
			t.Fatal("effectiveSubscription after removed pushed = true, want false")
		}
		_, invalid, _, _ := backfillKeyState(t, env.mod, 1, "key-1", ch)
		if !invalid {
			t.Fatal("key state after removed pushed invalid=false, want true")
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("signals after removed pushed = %d, want 1", got)
		}
		if got := len(env.peer.Sent()); got != 1 {
			t.Fatalf("sends after removed pushed = %d, want 1", got)
		}
	})

	t.Run("cleared counted subscription stops expiry invalidation", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		queriedAt := t0.Add(time.Minute)
		env.setScannedMax(n)
		if err := writeQueryRead(env.db, 1, &queriedAt); err != nil {
			t.Fatalf("write queried_at: %v", err)
		}
		rec := recordSubscriptionWakeDeliveries(env)
		sub, _, _ := env.open(t, 1, "key-1")
		env.writeNotice(t, sub, n, t0)
		env.clk.Advance(time.Minute)
		sub.Close()
		env.waitIdle(t)
		if got := rec.count(); got != 0 {
			t.Fatalf("signals after close with old notification = %d, want 0", got)
		}
		if got := len(env.peer.Sent()); got != 0 {
			t.Fatalf("sends after close with old notification = %d, want 0", got)
		}

		env.clk.Advance(subscriptionWrittenRetention + time.Minute)
		env.waitIdle(t)
		if got := rec.count(); got != 0 {
			t.Fatalf("signals after expiry with no counted subscription = %d, want 0", got)
		}
		if got := len(env.peer.Sent()); got != 0 {
			t.Fatalf("sends after expiry with no counted subscription = %d, want 0", got)
		}
		if strings.Contains(env.logs.String(), "subscription wake invalidated") {
			t.Fatalf("unexpected invalidation log after close: %s", env.logs.String())
		}
	})
}

func TestSubscriptionWakeBackfillMergeAndRateLimit(t *testing.T) {
	const address = "backfill-coalesce@b"

	t.Run("close during pending merge joins it and sends at original deadline", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		sub, _, _ := env.open(t, 1, "key-1")
		env.trigger(t)
		deadline := t0.Add(wakeCoalesceWindow)
		env.waitPending(t, 1, n, deadline)

		env.clk.Advance(5 * time.Second)
		sub.Close()
		env.waitIdle(t)
		if got := len(env.peer.Sent()); got != 0 {
			t.Fatalf("sends before merged deadline = %d, want 0", got)
		}
		if pending, ok := env.mod.wakeState().pendingWake(1); !ok || pending.Number != n ||
			!pending.Deadline.Equal(deadline) {
			t.Fatalf("pending after close = %+v ok=%v, want number %d deadline %v",
				pending, ok, n, deadline)
		}

		env.clk.Advance(10 * time.Second)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("merged send = %+v, want %q at %v", sent, wakeMessage(n), deadline)
		}
	})

	t.Run("close with remaining effective subscription starts merge and sends after write leaves union", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n)
		subA, _, _ := env.open(t, 1, "key-1")
		env.writeNotice(t, subA, n, t0)
		subB, _, _ := env.open(t, 1, "key-1")
		defer subB.Close()

		subA.Close()
		deadline := t0.Add(wakeCoalesceWindow)
		env.waitPending(t, 1, n, deadline)
		if got := len(env.peer.Sent()); got != 0 {
			t.Fatalf("sends before deadline after close with effective subscription = %d, want 0", got)
		}
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("send after write left union = %+v, want %q at %v",
				sent, wakeMessage(n), deadline)
		}
	})

	t.Run("written record retained by another subscription suppresses", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n)
		subA, _, _ := env.open(t, 1, "key-1")
		subB, _, _ := env.open(t, 1, "key-1")
		defer subB.Close()
		env.writeNotice(t, subA, n, t0)
		env.writeNotice(t, subB, n, t0)

		subA.Close()
		deadline := t0.Add(wakeCoalesceWindow)
		env.waitPending(t, 1, n, deadline)
		env.clk.Advance(wakeCoalesceWindow)
		env.waitNoPendingIdle(t, 1)
		if got := env.peer.SendCalls(); got != 0 {
			t.Fatalf("send calls after shared written record = %d, want 0", got)
		}
		if got := env.mod.wakeState().lastSuccessNumber(1); got != 0 {
			t.Fatalf("last success number after suppression = %d, want 0", got)
		}
	})

	t.Run("two subscriptions closing outside the window send one wake", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n)
		subA, _, _ := env.open(t, 1, "key-1")
		subB, _, _ := env.open(t, 1, "key-1")

		subA.Close()
		deadline := t0.Add(wakeCoalesceWindow)
		env.waitPending(t, 1, n, deadline)
		env.clk.Advance(wakeCoalesceWindow)
		sent := env.waitSent(t, 1)
		if len(sent) != 1 || sent[0].Text != wakeMessage(n) || !sent[0].SentAt.Equal(deadline) {
			t.Fatalf("first close send = %+v, want %q at %v", sent, wakeMessage(n), deadline)
		}

		env.clk.Advance(30 * time.Second)
		subB.Close()
		env.waitIdle(t)
		if got := len(env.peer.Sent()); got != 1 {
			t.Fatalf("sends after second close = %d, want still 1", got)
		}
		if got := env.peer.SendCalls(); got != 1 {
			t.Fatalf("send attempts after second close = %d, want 1", got)
		}
	})
}

func TestSubscriptionWakeBackfillQueryTx(t *testing.T) {
	t.Run("successful query defers expiry backfill until after transaction", func(t *testing.T) {
		env := newSubscriptionWakeBackfillEnv(t)
		env.sess.setAddress(1, "tx@b")
		env.sess.putName(1, "engineer-1")
		env.peer.SetMembers("tx@b")
		t0 := env.clk.Now()
		expiry := t0.Add(subscriptionWrittenRetention)
		n := seedWakeNotice(t, env.db, expiry, 1)
		env.setScannedMax(n)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		env.writeNotice(t, sub, n, expiry)

		env.clk.Advance(subscriptionWrittenRetention)
		sqlDB, err := env.db.DB()
		if err != nil {
			t.Fatalf("db.DB: %v", err)
		}
		sqlDB.SetMaxOpenConns(1)

		type deliveredSignal struct {
			count  int
			number int64
			depth  int
		}
		var (
			mu         sync.Mutex
			deliveries []deliveredSignal
		)
		env.wake.deliverSignals = func(_ context.Context, signals map[session.SessionID]int64) {
			st := env.mod.lookupSubscriptionState(1)
			depth := -1
			if st != nil {
				st.mu.Lock()
				depth = st.queryTxDepth
				st.mu.Unlock()
			}
			mu.Lock()
			deliveries = append(deliveries, deliveredSignal{
				count:  len(signals),
				number: signals[1],
				depth:  depth,
			})
			mu.Unlock()
		}
		t.Cleanup(env.mod.Stop)

		out, err := env.mod.events(t.Context(), notifyEventsInput{Pushed: wokenPtr(n)})
		if err != nil {
			t.Fatalf("notify.events with pushed at expiry: %v", err)
		}
		if len(out.Notifications) != 1 || out.Notifications[0].Number != n {
			t.Fatalf("events notifications = %+v, want number %d", out.Notifications, n)
		}
		mu.Lock()
		gotDeliveries := append([]deliveredSignal(nil), deliveries...)
		mu.Unlock()
		if len(gotDeliveries) != 1 {
			t.Fatalf("backfill deliveries after events = %+v, want 1", gotDeliveries)
		}
		if gotDeliveries[0] != (deliveredSignal{count: 1, number: n, depth: 0}) {
			t.Fatalf("backfill delivery after events = %+v, want count 1 number %d depth 0",
				gotDeliveries[0], n)
		}
	})

	t.Run("rollback still runs deferred expiry backfill after transaction", func(t *testing.T) {
		env := newSubscriptionWakeBackfillEnv(t)
		sub, _, _ := env.open(t, 1, "key-1")
		defer sub.Close()
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		env.setScannedMax(n)
		env.writeNotice(t, sub, n, t0)
		env.clk.Advance(subscriptionWrittenRetention)
		sqlDB, err := env.db.DB()
		if err != nil {
			t.Fatalf("db.DB: %v", err)
		}
		sqlDB.SetMaxOpenConns(1)

		type callbackResult struct {
			number int64
			depth  int
			err    error
		}
		var (
			mu    sync.Mutex
			calls []callbackResult
		)
		env.mod.subscriptionWakeBackfill = func(sid session.SessionID) {
			st := env.mod.lookupSubscriptionState(sid)
			depth := -1
			if st != nil {
				st.mu.Lock()
				depth = st.queryTxDepth
				st.mu.Unlock()
			}
			number, queryErr := env.wake.subscriptionBackfillNumber(t.Context(), sid)
			mu.Lock()
			calls = append(calls, callbackResult{number: number, depth: depth, err: queryErr})
			mu.Unlock()
		}
		t.Cleanup(env.mod.Stop)

		if !env.mod.beginSubscriptionQueryTx(1) {
			t.Fatal("beginSubscriptionQueryTx = false, want true")
		}
		err = dbtx.Write(t.Context(), env.db, func(tx *gorm.DB) error {
			env.mod.confirmSubscriptionPushed(1, n, env.clk.Now().UTC())
			return errors.New("injected rollback")
		})
		if err == nil || err.Error() != "injected rollback" {
			t.Fatalf("transaction error = %v, want injected rollback", err)
		}
		if env.mod.effectiveSubscription(1) {
			t.Fatal("effectiveSubscription after rolled back invalidation = true, want false")
		}
		mu.Lock()
		beforeEnd := len(calls)
		mu.Unlock()
		if beforeEnd != 0 {
			t.Fatalf("backfill callbacks before transaction end = %d, want 0", beforeEnd)
		}

		env.mod.endSubscriptionQueryTx(1)
		mu.Lock()
		gotCalls := append([]callbackResult(nil), calls...)
		mu.Unlock()
		if len(gotCalls) != 1 {
			t.Fatalf("backfill callbacks after rollback end = %+v, want 1 call", gotCalls)
		}
		if gotCalls[0].depth != 0 || gotCalls[0].err != nil || gotCalls[0].number != n {
			t.Fatalf("rollback backfill callback = %+v, want number %d depth 0 no error",
				gotCalls[0], n)
		}
	})
}

func backfillQueueLen(e *wakeExecutor) int {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.backfillQueue)
}

func TestSubscriptionWakeBackfillRestart(t *testing.T) {
	const address = "backfill-restart@b"

	t.Run("stop clears pending triggers and restart has no memory trigger", func(t *testing.T) {
		env := newSubscriptionWakeBackfillEnv(t)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		queriedAt := t0.Add(time.Minute)
		if err := writeQueryRead(env.db, 1, &queriedAt); err != nil {
			t.Fatalf("write queried_at: %v", err)
		}
		sub, _, _ := env.open(t, 1, "key-1")
		env.writeNotice(t, sub, n, t0)
		env.clk.Advance(subscriptionWrittenRetention)
		if env.mod.effectiveSubscription(1) {
			t.Fatal("effectiveSubscription at expiry = true, want false")
		}
		if got := backfillQueueLen(env.wake); got != 1 {
			t.Fatalf("pending deferred backfill triggers before stop = %d, want 1", got)
		}
		env.mod.Stop()
		if got := backfillQueueLen(env.wake); got != 0 {
			t.Fatalf("pending backfill triggers after stop = %d, want 0", got)
		}
		sub.Close()

		restarted := newSubscriptionWakeSendEnvOn(t, env.clk, env.assembly, nil)
		wireSubscriptionWakeBackfill(restarted)
		restarted.sess.setAddress(1, address)
		restarted.peer.SetMembers(address)
		restarted.start(t)
		restarted.register(t)
		if restarted.mod.lookupSubscriptionState(1) != nil {
			t.Fatal("restarted module has subscription state for session 1")
		}
		restarted.clk.Advance(time.Hour)
		restarted.waitIdle(t)
		if got := len(restarted.peer.Sent()); got != 0 {
			t.Fatalf("sends after restart = %d, want 0", got)
		}
	})

	t.Run("restart before expiry has no old memory state or invalidation", func(t *testing.T) {
		env := startSubscriptionWakeBackfillEnv(t, address)
		t0 := env.clk.Now()
		n := seedWakeNotice(t, env.db, t0, 1)
		queriedAt := t0.Add(time.Minute)
		if err := writeQueryRead(env.db, 1, &queriedAt); err != nil {
			t.Fatalf("write queried_at: %v", err)
		}
		env.setScannedMax(n)
		sub, _, _ := env.open(t, 1, "key-1")
		env.writeNotice(t, sub, n, t0)

		env.mod.Stop()
		sub.Close()
		restarted := newSubscriptionWakeSendEnvOn(t, env.clk, env.assembly, nil)
		wireSubscriptionWakeBackfill(restarted)
		restarted.sess.setAddress(1, address)
		restarted.peer.SetMembers(address)
		restarted.start(t)
		restarted.register(t)
		if restarted.mod.lookupSubscriptionState(1) != nil {
			t.Fatal("restarted module has subscription state for session 1")
		}
		restarted.clk.Advance(subscriptionWrittenRetention + time.Minute)
		restarted.waitIdle(t)
		if got := len(restarted.peer.Sent()); got != 0 {
			t.Fatalf("sends after restart past expiry = %d, want 0", got)
		}
		if strings.Contains(restarted.logs.String(), "subscription wake invalidated") {
			t.Fatalf("restarted module logged invalidation: %s", restarted.logs.String())
		}
	})
}

func TestSubscriptionWakeBackfillNoLockHeldDB(t *testing.T) {
	const address = "backfill-lock@b"
	env := startSubscriptionWakeBackfillEnv(t, address)
	t0 := env.clk.Now()
	n := seedWakeNotice(t, env.db, t0, 1)
	env.setScannedMax(n)
	sub, _, _ := env.open(t, 1, "key-1")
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
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(wakeWaitLimit):
		t.Fatal("lock-holding transaction did not start")
	}

	closeDone := make(chan struct{})
	go func() {
		sub.Close()
		close(closeDone)
	}()
	waitWakeFor(t, "backfill query waiting for database connection", func() bool {
		return sqlDB.Stats().WaitCount >= 1
	})
	st := env.mod.lookupSubscriptionState(1)
	locked := make(chan struct{})
	go func() {
		st.mu.Lock()
		st.mu.Unlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(wakeWaitLimit):
		close(release)
		t.Fatal("session lock held while backfill query waits for the database")
	}

	close(release)
	select {
	case err := <-txDone:
		if err != nil {
			t.Fatalf("lock-holding transaction failed: %v", err)
		}
	case <-time.After(wakeWaitLimit):
		t.Fatal("lock-holding transaction deadlocked")
	}
	select {
	case <-closeDone:
	case <-time.After(wakeWaitLimit):
		t.Fatal("subscription close did not finish after database lock release")
	}
	sent := env.waitSent(t, 1)
	if len(sent) != 1 || sent[0].Address != address || sent[0].Text != wakeMessage(n) {
		t.Fatalf("send after lock release = %+v, want %q to %q", sent, wakeMessage(n), address)
	}
}

func TestSubscriptionWakeBackfillConcurrent(t *testing.T) {
	const address = "backfill-concurrent@b"
	env := startSubscriptionWakeBackfillEnv(t, address)
	t0 := env.clk.Now()
	n := seedWakeNotice(t, env.db, t0, 1)
	env.setScannedMax(n)
	subA, trackedA, ch := env.open(t, 1, "key-1")
	subB, trackedB, _ := env.open(t, 1, "key-1")
	env.writeNotice(t, subA, n, t0)
	env.writeNotice(t, subB, n, t0)

	start := make(chan struct{})
	mid := make(chan struct{})
	var wg sync.WaitGroup
	run := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn()
		}()
	}
	run(func() {
		for i := range 100 {
			env.clk.Advance(3 * time.Second)
			if i == 49 {
				close(mid)
			}
			runtime.Gosched()
		}
	})
	run(func() {
		<-mid
		close(ch)
		runtime.Gosched()
		subA.Close()
		subB.Close()
	})
	run(func() {
		for i := range 200 {
			env.mod.confirmSubscriptionPushed(1, n, t0.Add(time.Duration(i)*time.Second))
			if i%10 == 0 {
				env.mod.effectiveSubscription(1)
			}
			runtime.Gosched()
		}
	})
	run(func() {
		st := env.mod.lookupSubscriptionState(1)
		for range 100 {
			writtenAt := env.clk.Now().UTC()
			env.mod.recordWritten(st, trackedA, n, writtenAt, t0)
			env.mod.recordWritten(st, trackedB, n, writtenAt, t0)
			_ = env.mod.sessionWritten(1, env.clk.Now())
			runtime.Gosched()
		}
	})
	close(start)
	wg.Wait()

	waitWakeFor(t, "concurrent session state empty", func() bool {
		st := env.mod.lookupSubscriptionState(1)
		if st == nil {
			t.Fatalf("subscription state missing")
		}
		st.mu.Lock()
		subs := len(st.subs)
		st.mu.Unlock()
		return subs == 0
	})
	// A trigger can land in the fifteen-second coalescing window while a
	// concurrent confirmation briefly makes the subscription effective again;
	// advance the manual clock so that window is due after the operations end.
	env.clk.Advance(wakeCoalesceWindow)
	sent := env.waitSent(t, 1)
	if got := env.takeover.releases.Load(); got != 2 {
		t.Fatalf("released takeover channels = %d, want 2", got)
	}
	if got := env.mod.effectiveSubscription(1); got {
		t.Fatal("effectiveSubscription after concurrent operations = true, want false")
	}
	if union := env.mod.sessionWritten(1, env.clk.Now()); len(union) != 0 {
		t.Fatalf("written union after concurrent operations = %+v, want empty", union)
	}
	if errors := strings.Count(env.logs.String(), "subscription wake backfill read failed"); errors != 0 {
		t.Fatalf("backfill read error logs = %d, want 0: %s", errors, env.logs.String())
	}
	if len(sent) != 1 || sent[0].Text != wakeMessage(n) {
		t.Fatalf("concurrent sends = %+v, want one %q", sent, wakeMessage(n))
	}
	env.waitIdle(t)
	if got := len(env.peer.Sent()); got != 1 {
		t.Fatalf("concurrent sends after idle = %d, want 1", got)
	}
}

func TestSubscriptionWakeBackfillModuleWiring(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	peer := newFakePeers(clk)
	m, _ := newWakeModule(t, clk, peer)
	if m.wake == nil {
		t.Fatal("module wake executor is nil with peers")
	}
	if m.subscriptionWakeBackfill == nil {
		t.Fatal("module subscriptionWakeBackfill is nil with peers")
	}
	if m.subscriptionWakeBackfillDeferred == nil {
		t.Fatal("module subscriptionWakeBackfillDeferred is nil with peers")
	}
	noPeers, _ := newWakeModule(t, clk, nil)
	if noPeers.wake != nil {
		t.Fatal("module wake executor is non-nil without peers")
	}
	if noPeers.subscriptionWakeBackfill != nil {
		t.Fatal("module subscriptionWakeBackfill is non-nil without peers")
	}
	if noPeers.subscriptionWakeBackfillDeferred != nil {
		t.Fatal("module subscriptionWakeBackfillDeferred is non-nil without peers")
	}
}
