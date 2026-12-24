package notify

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog/eventsource"

	"github.com/wangzw/devflow/internal/session"
)

type subscriptionWakeBackfillRecorder struct {
	mu   sync.Mutex
	sids []session.SessionID
}

func (r *subscriptionWakeBackfillRecorder) record(sid session.SessionID) {
	r.mu.Lock()
	r.sids = append(r.sids, sid)
	r.mu.Unlock()
}

func (r *subscriptionWakeBackfillRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sids)
}

type subscriptionWakeHarness struct {
	*subscriptionHarness
	triggers *subscriptionWakeBackfillRecorder
	releases atomic.Int32
}

func newSubscriptionWakeHarness(t *testing.T, startTimers bool) *subscriptionWakeHarness {
	t.Helper()
	base := newSubscriptionHarness(t, nil)
	rec := &subscriptionWakeBackfillRecorder{}
	base.mod.subscriptionWakeBackfill = rec.record
	h := &subscriptionWakeHarness{subscriptionHarness: base, triggers: rec}
	if startTimers {
		base.mod.subscriptionWakeTimers = newSubscriptionWakeTimers(base.mod)
		base.mod.Start(t.Context())
		t.Cleanup(base.mod.Stop)
		waitWakeFor(t, "subscription wake timers idle after start", base.mod.Idle)
	}
	return h
}

func (h *subscriptionWakeHarness) openOnChannel(t *testing.T, sid session.SessionID, key string,
	ch chan struct{}, exclude ...*openSubscription,
) (eventsource.Subscription, *openSubscription) {
	t.Helper()
	h.session.setCaller(session.Caller{
		Session: session.Session{ID: sid},
		Key:     key,
	})
	h.session.setDisplacedFn(func(context.Context) (<-chan struct{}, func()) {
		return ch, func() { h.releases.Add(1) }
	})
	sub, err := callOpen(t.Context(), h.mod)
	if err != nil {
		t.Fatalf("open subscription for session %d key %q: %v", sid, key, err)
	}
	tracked := h.findSub(t, sid, ch, exclude...)
	return sub, tracked
}

func (h *subscriptionWakeHarness) findSub(t *testing.T, sid session.SessionID, ch <-chan struct{},
	exclude ...*openSubscription,
) *openSubscription {
	t.Helper()
	st := h.state(t, sid)
	st.mu.Lock()
	defer st.mu.Unlock()
	for sub := range st.subs {
		if sub.displaced != ch {
			continue
		}
		skip := false
		for _, other := range exclude {
			if sub == other {
				skip = true
				break
			}
		}
		if !skip {
			return sub
		}
	}
	t.Fatalf("no subscription for session %d with takeover channel %p", sid, ch)
	return nil
}

func (h *subscriptionWakeHarness) advanceAndSettle(t *testing.T, d time.Duration) {
	t.Helper()
	h.clock.Advance(d)
	waitWakeFor(t, "subscription wake timers idle after advance", h.mod.Idle)
}

func (h *subscriptionWakeHarness) keySnapshot(t *testing.T, sid session.SessionID, key string,
	ch <-chan struct{},
) (exists, invalid, retired bool, lastConfirm time.Time) {
	t.Helper()
	st := h.state(t, sid)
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

func (h *subscriptionWakeHarness) writtenCount(t *testing.T, tracked *openSubscription) int {
	t.Helper()
	return len(h.mod.writtenRecords(h.state(t, tracked.id), tracked))
}

func TestSubscriptionWakeStateEffective(t *testing.T) {
	t.Parallel()

	t.Run("counting subscription is effective without peers", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		if h.mod.peers != nil {
			t.Fatal("harness peers is non-nil, want peers disabled")
		}
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription before open = true, want false")
		}
		ch := make(chan struct{})
		sub, _ := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription with counted subscription = false, want true")
		}
		if got := h.mod.countOpenSubscriptions(7); got != 1 {
			t.Fatalf("countOpenSubscriptions = %d, want 1", got)
		}
	})

	t.Run("closed channel leaves only uncounted entries", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription before takeover = false, want true")
		}
		close(ch)
		waitForDisplacedClosed(t, h.state(t, 7), tracked)
		if got := h.mod.countOpenSubscriptions(7); got != 0 {
			t.Fatalf("countOpenSubscriptions after channel close = %d, want 0", got)
		}
		if got := subscriptionTableLen(h.mod, 7); got != 1 {
			t.Fatalf("table length after channel close = %d, want 1 before Close", got)
		}
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription with only displaced entry = true, want false")
		}
	})

	t.Run("invalidated subscription is not effective", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base.Add(-subscriptionWrittenRetention), base)
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after immediate expiry = true, want false")
		}
		exists, invalid, _, _ := h.keySnapshot(t, 7, "key-7", ch)
		if !exists || !invalid {
			t.Fatalf("key state exists=%v invalid=%v, want exists and invalid", exists, invalid)
		}
	})
}

func TestSubscriptionWakeStateTracksWrittenUnionAndAllCandidate(t *testing.T) {
	t.Parallel()
	h := newSubscriptionWakeHarness(t, false)
	ch := make(chan struct{})
	subA, trackedA := h.openOnChannel(t, 7, "key-7", ch)
	defer subA.Close()
	subB, trackedB := h.openOnChannel(t, 7, "key-7", ch, trackedA)
	defer subB.Close()
	st := h.state(t, 7)
	base := h.clock.Now().UTC()
	h.mod.recordWritten(st, trackedA, 61, base, base.Add(-time.Minute))
	h.mod.recordWritten(st, trackedB, 62, base, base.Add(-time.Minute))
	now := base.Add(time.Minute)
	if !h.mod.subscriptionWrittenContainsAll(7, []int64{61, 62}, now) {
		t.Fatal("subscriptionWrittenContainsAll(61,62) = false, want true")
	}
	if h.mod.subscriptionWrittenContainsAll(7, []int64{61, 63}, now) {
		t.Fatal("subscriptionWrittenContainsAll(61,63) = true, want false")
	}
	if !h.mod.subscriptionWrittenContainsAll(7, nil, now) {
		t.Fatal("subscriptionWrittenContainsAll(empty) = false, want true")
	}
	if h.mod.subscriptionWrittenContainsAll(99, []int64{61}, now) {
		t.Fatal("subscriptionWrittenContainsAll for unknown session = true, want false")
	}
}

func TestSubscriptionWakeStateGenerationIsolation(t *testing.T) {
	t.Parallel()

	t.Run("different key starts fresh and old late close has no effect", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch1 := make(chan struct{})
		subA, trackedA := h.openOnChannel(t, 7, "key-7", ch1)
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), trackedA, 61, base, base.Add(-time.Minute))
		if !h.mod.confirmSubscriptionPushed(7, 61, base.Add(time.Minute)) {
			t.Fatal("confirmSubscriptionPushed(61) = false, want true")
		}
		exists, invalid, retired, lastConfirm := h.keySnapshot(t, 7, "key-7", ch1)
		if !exists || invalid || retired || !lastConfirm.Equal(base.Add(time.Minute)) {
			t.Fatalf("key-7 state = exists %v invalid %v retired %v lastConfirm %v",
				exists, invalid, retired, lastConfirm)
		}

		close(ch1)
		waitForDisplacedClosed(t, h.state(t, 7), trackedA)
		waitWakeFor(t, "channel close backfill trigger", func() bool {
			return h.triggers.count() == 1
		})
		exists, invalid, retired, lastConfirm = h.keySnapshot(t, 7, "key-7", ch1)
		if !exists || invalid || !retired || !lastConfirm.IsZero() {
			t.Fatalf("retired key-7 state = exists %v invalid %v retired %v lastConfirm %v",
				exists, invalid, retired, lastConfirm)
		}

		ch2 := make(chan struct{})
		subB, trackedB := h.openOnChannel(t, 7, "key-8", ch2)
		defer subB.Close()
		exists, invalid, retired, lastConfirm = h.keySnapshot(t, 7, "key-8", ch2)
		if !exists || invalid || retired || !lastConfirm.IsZero() {
			t.Fatalf("key-8 state = exists %v invalid %v retired %v lastConfirm %v, want fresh",
				exists, invalid, retired, lastConfirm)
		}
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription with fresh key-8 = false, want true")
		}

		late := base.Add(2 * time.Minute)
		h.mod.recordWritten(h.state(t, 7), trackedA, 63, late, late)
		union := h.mod.sessionWritten(7, late)
		if _, ok := union[61]; ok {
			t.Fatalf("union includes old key-7 number 61: %+v", union)
		}
		if _, ok := union[63]; ok {
			t.Fatalf("union includes displaced late number 63: %+v", union)
		}
		h.mod.recordWritten(h.state(t, 7), trackedB, 62, late, base)
		union = h.mod.sessionWritten(7, late)
		if len(union) != 1 {
			t.Fatalf("union with key-8 write = %+v, want only 62", union)
		}
		if _, ok := union[62]; !ok {
			t.Errorf("union missing key-8 number 62: %+v", union)
		}

		if !h.mod.confirmSubscriptionPushed(7, 62, base.Add(3*time.Minute)) {
			t.Fatal("confirmSubscriptionPushed(62) on key-8 = false, want true")
		}
		_, _, _, lastConfirm = h.keySnapshot(t, 7, "key-8", ch2)
		if !lastConfirm.Equal(base.Add(3 * time.Minute)) {
			t.Fatalf("key-8 lastConfirm = %v, want %v", lastConfirm, base.Add(3*time.Minute))
		}
		subA.Close()
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("old displaced sub Close backfill triggers = %d, want still 1", got)
		}
		if got := h.releases.Load(); got != 1 {
			t.Fatalf("old sub release calls = %d, want 1", got)
		}
		_, invalid, retired, lastConfirm = h.keySnapshot(t, 7, "key-8", ch2)
		if invalid || retired || !lastConfirm.Equal(base.Add(3*time.Minute)) {
			t.Fatalf("key-8 state after old Close = invalid %v retired %v lastConfirm %v",
				invalid, retired, lastConfirm)
		}
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after old Close = false, want true")
		}
	})

	t.Run("same key new channel after channel close is fresh", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch1 := make(chan struct{})
		subA, trackedA := h.openOnChannel(t, 7, "key-7", ch1)
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), trackedA, 61, base, base.Add(-time.Minute))
		if !h.mod.confirmSubscriptionPushed(7, 61, base.Add(time.Minute)) {
			t.Fatal("confirmSubscriptionPushed(61) = false, want true")
		}
		close(ch1)
		waitForDisplacedClosed(t, h.state(t, 7), trackedA)

		ch2 := make(chan struct{})
		subB, trackedB := h.openOnChannel(t, 7, "key-7", ch2)
		defer subB.Close()
		defer subA.Close()
		exists, invalid, retired, lastConfirm := h.keySnapshot(t, 7, "key-7", ch2)
		if !exists || invalid || retired || !lastConfirm.IsZero() {
			t.Fatalf("same key new channel state = exists %v invalid %v retired %v lastConfirm %v, want fresh",
				exists, invalid, retired, lastConfirm)
		}
		if trackedB == trackedA {
			t.Fatal("new channel subscription reused old subscription entry")
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("backfill triggers after new open = %d, want 1", got)
		}
	})
}

func TestSubscriptionWakeConfirmMatching(t *testing.T) {
	t.Parallel()

	t.Run("match updates lastConfirm and clears invalidation", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		st := h.state(t, 7)
		base := h.clock.Now().UTC()
		// Record an already-due write to invalidate the key, then a fresh one.
		h.mod.recordWritten(st, tracked, 50, base.Add(-subscriptionWrittenRetention), base.Add(-subscriptionWrittenRetention))
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after invalidating write = true, want false")
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("invalidation backfill triggers = %d, want 1", got)
		}
		h.mod.recordWritten(st, tracked, 61, base, base.Add(-time.Minute))

		if h.mod.confirmSubscriptionPushed(7, 99, base.Add(time.Minute)) {
			t.Fatal("mismatched pushed confirmed = true, want false")
		}
		_, invalid, _, lastConfirm := h.keySnapshot(t, 7, "key-7", ch)
		if !invalid || !lastConfirm.IsZero() {
			t.Fatalf("after mismatch invalid=%v lastConfirm=%v, want invalid and zero", invalid, lastConfirm)
		}

		queryAt := base.Add(2 * time.Minute)
		if !h.mod.confirmSubscriptionPushed(7, 61, queryAt) {
			t.Fatal("matching pushed confirmed = false, want true")
		}
		_, invalid, _, lastConfirm = h.keySnapshot(t, 7, "key-7", ch)
		if invalid {
			t.Fatal("invalid after matching pushed = true, want false")
		}
		if !lastConfirm.Equal(queryAt) {
			t.Fatalf("lastConfirm = %v, want query time %v", lastConfirm, queryAt)
		}
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after confirmation = false, want true")
		}
		if _, ok := h.mod.sessionWritten(7, queryAt)[61]; !ok {
			t.Fatal("confirmed written entry removed before five minutes")
		}
	})

	t.Run("query time before lastConfirm does not regress but clears invalidation", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		st := h.state(t, 7)
		base := h.clock.Now().UTC()
		h.mod.recordWritten(st, tracked, 61, base, base.Add(-time.Minute))
		first := base.Add(2 * time.Minute)
		if !h.mod.confirmSubscriptionPushed(7, 61, first) {
			t.Fatal("first confirmSubscriptionPushed = false, want true")
		}
		st.mu.Lock()
		st.wake.byIdentity[subscriptionWakeIdentity{key: "key-7", displaced: ch}].invalid = true
		st.mu.Unlock()
		_, invalid, _, lastConfirm := h.keySnapshot(t, 7, "key-7", ch)
		if !invalid || !lastConfirm.Equal(first) {
			t.Fatalf("before second confirm invalid=%v lastConfirm=%v, want invalid and %v",
				invalid, lastConfirm, first)
		}
		earlier := base.Add(time.Minute)
		if !h.mod.confirmSubscriptionPushed(7, 61, earlier) {
			t.Fatal("confirmSubscriptionPushed with earlier query time = false, want true")
		}
		_, invalid, _, lastConfirm = h.keySnapshot(t, 7, "key-7", ch)
		if invalid {
			t.Fatal("invalid after earlier matching query = true, want false")
		}
		if !lastConfirm.Equal(first) {
			t.Fatalf("lastConfirm regressed to %v, want %v", lastConfirm, first)
		}
	})
}

func TestSubscriptionWakeConfirmBoundary(t *testing.T) {
	t.Parallel()

	t.Run("just before five minutes confirms", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		before := base.Add(subscriptionWrittenRetention - time.Nanosecond)
		if !h.mod.confirmSubscriptionPushed(7, 61, before) {
			t.Fatal("pushed just before five minutes = false, want true")
		}
	})

	t.Run("exactly five minutes expires before match", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		deadline := base.Add(subscriptionWrittenRetention)
		if _, ok := h.mod.sessionWritten(7, deadline)[61]; !ok {
			t.Fatal("written entry missing at exactly five minutes before expiry check")
		}
		if h.mod.confirmSubscriptionPushed(7, 61, deadline) {
			t.Fatal("pushed at exactly five minutes confirmed = true, want false")
		}
		if _, ok := h.mod.sessionWritten(7, deadline)[61]; ok {
			t.Fatal("expired written entry retained after boundary check")
		}
		if h.writtenCount(t, tracked) != 0 {
			t.Fatalf("written records after boundary check = %d, want 0", h.writtenCount(t, tracked))
		}
		_, invalid, _, _ := h.keySnapshot(t, 7, "key-7", ch)
		if !invalid {
			t.Fatal("invalid after boundary expiry = false, want true")
		}
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after boundary expiry = true, want false")
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("backfill triggers after boundary expiry = %d, want 1", got)
		}
	})

	t.Run("after five minutes cannot restore", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		h.advanceAndSettle(t, subscriptionWrittenRetention+time.Second)
		if h.mod.confirmSubscriptionPushed(7, 61, h.clock.Now().UTC()) {
			t.Fatal("pushed after five minutes confirmed = true, want false")
		}
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after late pushed = true, want false")
		}
	})
}

func TestSubscriptionWakeConfirmOldWriteAfterConfirm(t *testing.T) {
	t.Parallel()
	h := newSubscriptionWakeHarness(t, true)
	ch := make(chan struct{})
	subA, trackedA := h.openOnChannel(t, 7, "key-7", ch)
	base := h.clock.Now().UTC()
	h.mod.recordWritten(h.state(t, 7), trackedA, 61, base, base)
	h.advanceAndSettle(t, time.Minute)
	if !h.mod.confirmSubscriptionPushed(7, 61, h.clock.Now().UTC()) {
		t.Fatal("confirmSubscriptionPushed(61) = false, want true")
	}
	subA.Close()

	h.advanceAndSettle(t, time.Minute)
	ch2 := make(chan struct{})
	subB, trackedB := h.openOnChannel(t, 7, "key-7", ch2)
	defer subB.Close()
	lastConfirm := base.Add(time.Minute)
	exists, invalid, retired, gotConfirm := h.keySnapshot(t, 7, "key-7", ch2)
	if !exists || invalid || retired || !gotConfirm.Equal(lastConfirm) {
		t.Fatalf("reopened state = exists %v invalid %v retired %v lastConfirm %v, want lastConfirm %v",
			exists, invalid, retired, gotConfirm, lastConfirm)
	}
	// Rewrite the already-confirmed notification from an earlier cursor. Its
	// createdAt is before lastConfirm, so it is not an unconfirmed write.
	now := h.clock.Now().UTC()
	h.mod.recordWritten(h.state(t, 7), trackedB, 61, now, base)
	h.advanceAndSettle(t, subscriptionWrittenRetention+time.Second)
	if h.mod.effectiveSubscription(7) {
		if h.writtenCount(t, trackedB) != 0 {
			t.Fatalf("rewritten entry retained past five minutes: %d", h.writtenCount(t, trackedB))
		}
	} else {
		t.Fatal("effectiveSubscription after rewriting confirmed notification = false, want true")
	}
	if got := h.triggers.count(); got != 1 {
		t.Fatalf("backfill triggers = %d, want only the Close trigger", got)
	}
	if strings.Contains(h.logs.String(), "subscription wake invalidated") {
		t.Fatalf("logs contain invalidation for confirmed rewritten notification: %q", h.logs.String())
	}
}

func TestSubscriptionWakeExpiryPerEntryBoundaries(t *testing.T) {
	t.Parallel()

	t.Run("first write expires at five minutes not last write", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		h.advanceAndSettle(t, 4*time.Minute)
		h.mod.recordWritten(h.state(t, 7), tracked, 62, h.clock.Now().UTC(), h.clock.Now().UTC())
		h.advanceAndSettle(t, time.Minute)
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription at five minutes = true, want false")
		}
		union := h.mod.sessionWritten(7, h.clock.Now().UTC())
		if len(union) != 1 {
			t.Fatalf("union at five minutes = %+v, want only 62", union)
		}
		if _, ok := union[62]; !ok {
			t.Errorf("union at five minutes missing 62: %+v", union)
		}
		if _, ok := union[61]; ok {
			t.Errorf("union at five minutes retains expired 61: %+v", union)
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("backfill triggers after invalidation = %d, want 1", got)
		}
		// The remaining 62 expires later without a second invalidation.
		h.advanceAndSettle(t, 4*time.Minute)
		if h.writtenCount(t, tracked) != 0 {
			t.Fatalf("written records after 62 expiry = %d, want 0", h.writtenCount(t, tracked))
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("backfill triggers after second expiry = %d, want still 1", got)
		}
		if got := strings.Count(h.logs.String(), "subscription wake invalidated"); got != 1 {
			t.Fatalf("invalidation log lines = %d, want 1", got)
		}
	})

	t.Run("confirm one before expiry allows the second to invalidate", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		h.advanceAndSettle(t, 3*time.Minute)
		at3 := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 62, at3, at3)
		h.advanceAndSettle(t, time.Minute)
		if !h.mod.confirmSubscriptionPushed(7, 61, h.clock.Now().UTC()) {
			t.Fatal("confirmSubscriptionPushed(61) at four minutes = false, want true")
		}
		h.advanceAndSettle(t, 2*time.Minute) // now at 6 minutes
		at6 := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 63, at6, at6)
		h.advanceAndSettle(t, 2*time.Minute) // now at 8 minutes
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription at eight minutes = false, want true")
		}
		h.advanceAndSettle(t, 3*time.Minute) // now at 11 minutes
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription at eleven minutes = true, want false")
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("backfill triggers after 11-minute invalidation = %d, want 1", got)
		}
	})
}

func TestSubscriptionWakeExpiryImmediateOverdue(t *testing.T) {
	t.Parallel()
	h := newSubscriptionWakeHarness(t, false)
	ch := make(chan struct{})
	sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
	defer sub.Close()
	base := h.clock.Now().UTC()
	writtenAt := base.Add(-subscriptionWrittenRetention)
	h.mod.recordWritten(h.state(t, 7), tracked, 61, writtenAt, writtenAt)
	if h.mod.effectiveSubscription(7) {
		t.Fatal("effectiveSubscription after immediate overdue write = true, want false")
	}
	if got := h.writtenCount(t, tracked); got != 0 {
		t.Fatalf("written records after immediate overdue check = %d, want 0", got)
	}
	if got := h.triggers.count(); got != 1 {
		t.Fatalf("backfill triggers after immediate overdue check = %d, want 1", got)
	}
	logs := h.logs.String()
	for _, want := range []string{"subscription written entry expired on record", "subscription wake invalidated"} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs = %q, want %q", logs, want)
		}
	}

	h2 := newSubscriptionWakeHarness(t, false)
	ch2 := make(chan struct{})
	sub2, tracked2 := h2.openOnChannel(t, 7, "key-7", ch2)
	defer sub2.Close()
	overdue := h2.clock.Now().UTC().Add(-subscriptionWrittenRetention - time.Minute)
	h2.mod.recordWritten(h2.state(t, 7), tracked2, 62, overdue, overdue)
	if h2.writtenCount(t, tracked2) != 0 {
		t.Fatalf("past-overdue written records = %d, want 0", h2.writtenCount(t, tracked2))
	}
	if h2.mod.effectiveSubscription(7) {
		t.Fatal("effectiveSubscription after past-overdue write = true, want false")
	}
}

func TestSubscriptionWakeExpiryIdleAndTimer(t *testing.T) {
	t.Parallel()

	t.Run("manual clock timer expires and Idle reflects pending work", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		deadline := base.Add(subscriptionWrittenRetention)
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		waitWakeFor(t, "subscription expiry waiter registered", func() bool {
			return h.clock.WaitersAt(deadline) >= 1
		})
		if !h.mod.Idle() {
			t.Fatal("module Idle with only a future expiry = false, want true")
		}
		h.clock.Advance(subscriptionWrittenRetention - time.Nanosecond)
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription just before five minutes = false, want true")
		}
		h.advanceAndSettle(t, time.Nanosecond)
		waitWakeFor(t, "invalidation after manual clock advance", func() bool {
			return h.triggers.count() == 1
		})
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription at five minutes = true, want false")
		}
		if got := h.clock.WaitersAt(deadline); got != 0 {
			t.Fatalf("expired waiters at deadline = %d, want 0", got)
		}
		if !h.mod.Idle() {
			t.Fatal("module Idle after expiry processing = false, want true")
		}
	})

	t.Run("Idle is false while a due check is pending", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		timers := &subscriptionWakeTimers{
			m:       h.mod,
			clk:     h.clock,
			started: true,
			wakeCh:  make(chan struct{}, 1),
		}
		h.mod.subscriptionWakeTimers = timers
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		if !timers.Idle() {
			t.Fatal("timer Idle with future deadline = false, want true")
		}
		h.clock.Advance(subscriptionWrittenRetention)
		if timers.Idle() {
			t.Fatal("timer Idle with due check pending = true, want false")
		}
		h.mod.processAllSubscriptionExpiries(h.clock.Now().UTC())
		if !timers.Idle() {
			t.Fatal("timer Idle after due check processed = false, want true")
		}
	})

	t.Run("stop leaves no active timer effect", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		base := h.clock.Now().UTC()
		deadline := base.Add(subscriptionWrittenRetention)
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		waitWakeFor(t, "subscription expiry waiter before stop", func() bool {
			return h.clock.WaitersAt(deadline) >= 1
		})
		h.mod.Stop()
		if !h.mod.Idle() {
			t.Fatal("module Idle after Stop = false, want true")
		}
		h.clock.Advance(subscriptionWrittenRetention + time.Minute)
		if got := h.triggers.count(); got != 0 {
			t.Fatalf("backfill triggers after Stop and advance = %d, want 0", got)
		}
		if got := h.writtenCount(t, tracked); got != 1 {
			t.Fatalf("written records after Stop and advance = %d, want 1", got)
		}
		if got := h.clock.Waiters(); got != 0 {
			t.Fatalf("clock waiters after advancing past stopped timer = %d, want 0", got)
		}
	})
}

func TestSubscriptionWakeLifecycleReconnect(t *testing.T) {
	t.Parallel()

	t.Run("reconnect without count zero keeps invalidation and lastConfirm", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		ch := make(chan struct{})
		subA, trackedA := h.openOnChannel(t, 7, "key-7", ch)
		defer subA.Close()
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), trackedA, 61, base, base)
		h.advanceAndSettle(t, time.Minute)
		if !h.mod.confirmSubscriptionPushed(7, 61, h.clock.Now().UTC()) {
			t.Fatal("confirmSubscriptionPushed(61) = false, want true")
		}
		lastConfirm := h.clock.Now().UTC()
		h.advanceAndSettle(t, 4*time.Minute)
		at5 := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), trackedA, 62, at5, at5)
		h.advanceAndSettle(t, 5*time.Minute) // 62 expires at 10 minutes
		_, invalid, _, gotConfirm := h.keySnapshot(t, 7, "key-7", ch)
		if !invalid || !gotConfirm.Equal(lastConfirm) {
			t.Fatalf("before reconnect invalid=%v lastConfirm=%v, want invalid and %v",
				invalid, gotConfirm, lastConfirm)
		}
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription before reconnect = true, want false")
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("invalidation backfill triggers = %d, want 1", got)
		}

		subB, trackedB := h.openOnChannel(t, 7, "key-7", ch, trackedA)
		defer subB.Close()
		if got := h.mod.countOpenSubscriptions(7); got != 2 {
			t.Fatalf("countOpenSubscriptions with reconnect = %d, want 2", got)
		}
		_, invalid, _, gotConfirm = h.keySnapshot(t, 7, "key-7", ch)
		if !invalid || !gotConfirm.Equal(lastConfirm) {
			t.Fatalf("after reconnect invalid=%v lastConfirm=%v, want invalid and %v",
				invalid, gotConfirm, lastConfirm)
		}
		if h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after reconnect = true, want false")
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("backfill triggers after reconnect = %d, want still 1", got)
		}

		now := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), trackedB, 63, now, now)
		if !h.mod.confirmSubscriptionPushed(7, 63, now) {
			t.Fatal("confirmSubscriptionPushed(63) after reconnect = false, want true")
		}
		_, invalid, _, gotConfirm = h.keySnapshot(t, 7, "key-7", ch)
		if invalid || !gotConfirm.Equal(now) {
			t.Fatalf("after recovered confirm invalid=%v lastConfirm=%v, want false and %v",
				invalid, gotConfirm, now)
		}
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after recovered confirm = false, want true")
		}
	})

	t.Run("open B then close A removes 61 and stops its timer", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, true)
		ch := make(chan struct{})
		subA, trackedA := h.openOnChannel(t, 7, "key-7", ch)
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), trackedA, 61, base, base)
		subB, _ := h.openOnChannel(t, 7, "key-7", ch, trackedA)
		defer subB.Close()
		waitWakeFor(t, "subscription expiry waiter registered", func() bool {
			return h.clock.WaitersAt(base.Add(subscriptionWrittenRetention)) >= 1
		})
		if got := h.clock.WaitersAt(base.Add(subscriptionWrittenRetention)); got < 1 {
			t.Fatalf("expiry waiter before closing A = %d, want at least 1", got)
		}
		subA.Close()
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("backfill triggers after closing A = %d, want 1", got)
		}
		if union := h.mod.sessionWritten(7, base.Add(time.Minute)); len(union) != 0 {
			t.Fatalf("union after closing A = %+v, want empty", union)
		}
		if h.mod.confirmSubscriptionPushed(7, 61, base.Add(time.Minute)) {
			t.Fatal("pushed=61 matched after A closed = true, want false")
		}
		h.advanceAndSettle(t, subscriptionWrittenRetention+time.Second)
		if !h.mod.effectiveSubscription(7) {
			t.Fatal("effectiveSubscription after 61 left union = false, want true")
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("backfill triggers after 61 expiry passed = %d, want still 1", got)
		}
		if strings.Contains(h.logs.String(), "subscription wake invalidated") {
			t.Fatalf("invalidation logged after 61 left union: %q", h.logs.String())
		}
	})
}

func TestSubscriptionWakeLifecycleCountZeroReopen(t *testing.T) {
	t.Parallel()
	h := newSubscriptionWakeHarness(t, true)
	ch1 := make(chan struct{})
	subA, trackedA := h.openOnChannel(t, 7, "key-7", ch1)
	base := h.clock.Now().UTC()
	h.mod.recordWritten(h.state(t, 7), trackedA, 61, base, base)
	h.advanceAndSettle(t, time.Minute)
	if !h.mod.confirmSubscriptionPushed(7, 61, h.clock.Now().UTC()) {
		t.Fatal("confirmSubscriptionPushed(61) = false, want true")
	}
	lastConfirm := h.clock.Now().UTC()
	h.advanceAndSettle(t, 4*time.Minute)
	at5 := h.clock.Now().UTC()
	h.mod.recordWritten(h.state(t, 7), trackedA, 62, at5, at5)
	h.advanceAndSettle(t, 5*time.Minute) // 62 expires at 10 minutes
	_, invalid, _, _ := h.keySnapshot(t, 7, "key-7", ch1)
	if !invalid {
		t.Fatal("invalid before count-zero Close = false, want true")
	}
	subA.Close()
	exists, invalid, retired, gotConfirm := h.keySnapshot(t, 7, "key-7", ch1)
	if !exists || invalid || retired || !gotConfirm.Equal(lastConfirm) {
		t.Fatalf("after count-zero Close state = exists %v invalid %v retired %v lastConfirm %v",
			exists, invalid, retired, gotConfirm)
	}
	if h.mod.effectiveSubscription(7) {
		t.Fatal("effectiveSubscription with count zero = true, want false")
	}

	ch2 := make(chan struct{})
	subB, trackedB := h.openOnChannel(t, 7, "key-7", ch2)
	defer subB.Close()
	_, invalid, _, gotConfirm = h.keySnapshot(t, 7, "key-7", ch2)
	if invalid || !gotConfirm.Equal(lastConfirm) {
		t.Fatalf("after reopen invalid=%v lastConfirm=%v, want false and %v",
			invalid, gotConfirm, lastConfirm)
	}
	if !h.mod.effectiveSubscription(7) {
		t.Fatal("effectiveSubscription after reopen = false, want true")
	}
	beforeTriggers := h.triggers.count()
	now := h.clock.Now().UTC()
	// Rewriting the confirmed old notification is not an unconfirmed write.
	h.mod.recordWritten(h.state(t, 7), trackedB, 61, now, base)
	h.advanceAndSettle(t, subscriptionWrittenRetention+time.Second)
	if !h.mod.effectiveSubscription(7) {
		t.Fatal("effectiveSubscription after rewriting confirmed notification = false, want true")
	}
	if got := h.triggers.count(); got != beforeTriggers {
		t.Fatalf("backfill triggers after confirmed rewrite expiry = %d, want %d", got, beforeTriggers)
	}
	if h.writtenCount(t, trackedB) != 0 {
		t.Fatalf("rewritten entry retained past five minutes: %d", h.writtenCount(t, trackedB))
	}
}

func TestSubscriptionWakeLifecycleChannelClose(t *testing.T) {
	t.Parallel()

	t.Run("old Close after channel close removes and releases without second effect", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
		base := h.clock.Now().UTC()
		h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
		if !h.mod.confirmSubscriptionPushed(7, 61, base.Add(time.Minute)) {
			t.Fatal("confirmSubscriptionPushed(61) = false, want true")
		}
		close(ch)
		waitForDisplacedClosed(t, h.state(t, 7), tracked)
		waitWakeFor(t, "channel close backfill trigger", func() bool {
			return h.triggers.count() == 1
		})
		if got := h.mod.sessionWritten(7, base.Add(time.Minute)); len(got) != 0 {
			t.Fatalf("union after channel close = %+v, want empty", got)
		}
		exists, invalid, retired, lastConfirm := h.keySnapshot(t, 7, "key-7", ch)
		if !exists || invalid || !retired || !lastConfirm.IsZero() {
			t.Fatalf("retired state = exists %v invalid %v retired %v lastConfirm %v",
				exists, invalid, retired, lastConfirm)
		}
		sub.Close()
		if got := h.releases.Load(); got != 1 {
			t.Fatalf("release calls after old Close = %d, want 1", got)
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("triggers after old Close = %d, want still 1", got)
		}
		if got := subscriptionTableLen(h.mod, 7); got != 0 {
			t.Fatalf("table length after old Close = %d, want 0", got)
		}
		for range 3 {
			sub.Close()
		}
		if got := h.releases.Load(); got != 1 {
			t.Fatalf("release calls after repeated old Close = %d, want 1", got)
		}
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("triggers after repeated old Close = %d, want still 1", got)
		}
	})

	t.Run("shared channel close triggers once for multiple subscriptions", func(t *testing.T) {
		h := newSubscriptionWakeHarness(t, false)
		ch := make(chan struct{})
		subA, trackedA := h.openOnChannel(t, 7, "key-7", ch)
		subB, trackedB := h.openOnChannel(t, 7, "key-7", ch, trackedA)
		base := h.clock.Now().UTC()
		st := h.state(t, 7)
		h.mod.recordWritten(st, trackedA, 61, base, base)
		h.mod.recordWritten(st, trackedB, 62, base, base)
		close(ch)
		waitForDisplacedClosed(t, st, trackedA)
		waitForDisplacedClosed(t, st, trackedB)
		waitWakeFor(t, "shared channel close backfill trigger", func() bool {
			return h.triggers.count() == 1
		})
		if got := h.mod.sessionWritten(7, base.Add(time.Minute)); len(got) != 0 {
			t.Fatalf("union after shared channel close = %+v, want empty", got)
		}
		subA.Close()
		subB.Close()
		if got := h.triggers.count(); got != 1 {
			t.Fatalf("triggers after both old Close calls = %d, want still 1", got)
		}
		if got := h.releases.Load(); got != 2 {
			t.Fatalf("release calls = %d, want 2", got)
		}
	})

	t.Run("Close racing channel close triggers once and cleans up", func(t *testing.T) {
		for range 20 {
			h := newSubscriptionWakeHarness(t, false)
			ch := make(chan struct{})
			sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
			base := h.clock.Now().UTC()
			h.mod.recordWritten(h.state(t, 7), tracked, 61, base, base)
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				close(ch)
			}()
			go func() {
				defer wg.Done()
				<-start
				sub.Close()
			}()
			close(start)
			wg.Wait()
			waitWakeFor(t, "displaced cleanup after racing close", func() bool {
				return subscriptionTableLen(h.mod, 7) == 0 && h.triggers.count() == 1
			})
			if got := h.releases.Load(); got != 1 {
				t.Fatalf("racing Close/channel close releases = %d, want 1", got)
			}
			exists, invalid, _, lastConfirm := h.keySnapshot(t, 7, "key-7", ch)
			if exists && (invalid || !lastConfirm.IsZero()) {
				t.Fatalf("racing state exists=%v invalid=%v lastConfirm=%v, want cleared state",
					exists, invalid, lastConfirm)
			}
		}
	})
}

func TestSubscriptionWakeLifecycleBackfillTriggers(t *testing.T) {
	t.Parallel()
	h := newSubscriptionWakeHarness(t, false)
	ch := make(chan struct{})
	subA, trackedA := h.openOnChannel(t, 7, "key-7", ch)
	subB, trackedB := h.openOnChannel(t, 7, "key-7", ch, trackedA)
	base := h.clock.Now().UTC()
	st := h.state(t, 7)
	h.mod.recordWritten(st, trackedA, 61, base, base)
	h.mod.recordWritten(st, trackedB, 62, base, base)
	subA.Close()
	if got := h.triggers.count(); got != 1 {
		t.Fatalf("first counted Close triggers = %d, want 1", got)
	}
	if !h.mod.effectiveSubscription(7) {
		t.Fatal("effectiveSubscription with one remaining subscription = false, want true")
	}
	if !h.mod.subscriptionWrittenContainsAll(7, []int64{62}, base.Add(time.Minute)) {
		t.Fatal("remaining subscription written record missing after first Close")
	}
	if h.mod.subscriptionWrittenContainsAll(7, []int64{61}, base.Add(time.Minute)) {
		t.Fatal("closed subscription written record still in union")
	}
	subB.Close()
	if got := h.triggers.count(); got != 2 {
		t.Fatalf("second counted Close triggers = %d, want 2", got)
	}
	if h.mod.effectiveSubscription(7) {
		t.Fatal("effectiveSubscription with no subscriptions = true, want false")
	}
}

func TestSubscriptionWakeStateConcurrent(t *testing.T) {
	t.Parallel()
	h := newSubscriptionWakeHarness(t, true)
	ch := make(chan struct{})
	subA, trackedA := h.openOnChannel(t, 7, "key-7", ch)
	subB, trackedB := h.openOnChannel(t, 7, "key-7", ch, trackedA)
	st := h.state(t, 7)
	base := h.clock.Now().UTC()
	h.mod.recordWritten(st, trackedA, 1, base, base)

	var wg sync.WaitGroup
	start := make(chan struct{})
	closeAfter := make(chan struct{})
	var closeOnce sync.Once
	run := func(fn func(i int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 200 {
				fn(i)
			}
		}()
	}
	run(func(i int) {
		h.mod.recordWritten(st, trackedA, int64(2+i%50), base.Add(time.Duration(i%30)*time.Second), base)
		if i == 100 {
			closeOnce.Do(func() { close(closeAfter) })
		}
	})
	run(func(i int) {
		h.mod.recordWritten(st, trackedB, int64(2+i%50), base.Add(time.Duration(i%30)*time.Second), base)
	})
	run(func(i int) {
		h.mod.confirmSubscriptionPushed(7, int64(2+i%50), base.Add(time.Duration(i)*time.Second))
	})
	run(func(int) {
		_ = h.mod.effectiveSubscription(7)
	})
	run(func(int) {
		_ = h.mod.sessionWritten(7, base.Add(time.Minute))
		_ = h.mod.subscriptionWrittenContainsAll(7, []int64{2, 3}, base.Add(time.Minute))
	})
	run(func(int) {
		h.clock.Advance(time.Second)
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-closeAfter
		close(ch)
		subA.Close()
		subB.Close()
	}()
	close(start)
	wg.Wait()
	waitWakeFor(t, "state empty after concurrent operations", func() bool {
		return subscriptionTableLen(h.mod, 7) == 0
	})
	h.clock.Advance(10 * time.Minute)
	waitWakeFor(t, "module idle after concurrent operations", h.mod.Idle)
	if got := h.releases.Load(); got != 2 {
		t.Fatalf("release calls = %d, want 2", got)
	}
	if got := h.triggers.count(); got < 1 || got > 2 {
		t.Fatalf("backfill triggers = %d, want 1 or 2", got)
	}
	if h.mod.effectiveSubscription(7) {
		t.Fatal("effectiveSubscription after concurrent close = true, want false")
	}
	if union := h.mod.sessionWritten(7, h.clock.Now().UTC()); len(union) != 0 {
		t.Fatalf("union after concurrent close = %+v, want empty", union)
	}
	h.mod.Stop()
	if !h.mod.Idle() {
		t.Fatal("module Idle after Stop = false, want true")
	}
}
