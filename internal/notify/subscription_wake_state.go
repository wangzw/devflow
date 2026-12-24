package notify

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/session"
)

// subscriptionWakeIdentity identifies one subscription generation within a
// session. A key keeps its meaning across reconnects that do not displace it;
// the takeover channel separates generations.
type subscriptionWakeIdentity struct {
	key       string
	displaced <-chan struct{}
}

// subscriptionWakeKeyState is the subscription wake bookkeeping of one
// session key generation. Its fields are guarded by the session state mutex.
type subscriptionWakeKeyState struct {
	key             string
	latestChannel   <-chan struct{}
	invalid         bool
	lastConfirm     time.Time
	retired         bool
	seq             int64
	handledChannels map[<-chan struct{}]struct{}
}

type subscriptionWakeEventKind uint8

const (
	subscriptionWakeEventBackfill subscriptionWakeEventKind = iota + 1
	subscriptionWakeEventInvalidated
	subscriptionWakeEventOverdue
)

type subscriptionWakeEvent struct {
	kind    subscriptionWakeEventKind
	session session.SessionID
	number  int64
}

// sessionSubscriptionWake holds the wake state of one session, guarded by
// sessionSubscriptionState.mu along with the subscription table.
type sessionSubscriptionWake struct {
	byKey      map[string]*subscriptionWakeKeyState
	byIdentity map[subscriptionWakeIdentity]*subscriptionWakeKeyState
	nextSeq    int64
	events     []subscriptionWakeEvent
}

func ensureSubscriptionWakeLocked(st *sessionSubscriptionState) *sessionSubscriptionWake {
	if st.wake == nil {
		st.wake = &sessionSubscriptionWake{
			byKey:      make(map[string]*subscriptionWakeKeyState),
			byIdentity: make(map[subscriptionWakeIdentity]*subscriptionWakeKeyState),
		}
	}
	return st.wake
}

func subscriptionWakeIdentityOf(sub *openSubscription) subscriptionWakeIdentity {
	return subscriptionWakeIdentity{key: sub.key, displaced: sub.displaced}
}

// subscriptionWakeCountingLocked reports whether sub is still counted: it is
// in the session table, not closed, and its takeover channel is open.
func subscriptionWakeCountingLocked(st *sessionSubscriptionState, sub *openSubscription) bool {
	if st == nil || sub == nil {
		return false
	}
	if _, ok := st.subs[sub]; !ok {
		return false
	}
	if sub.closed.Load() || sub.displacedClosed {
		return false
	}
	return !channelClosed(sub.displaced)
}

func (m *module) subscriptionWakeCountForKeyStateLocked(st *sessionSubscriptionState,
	w *sessionSubscriptionWake, ks *subscriptionWakeKeyState,
) int {
	n := 0
	for sub := range st.subs {
		if !subscriptionWakeCountingLocked(st, sub) {
			continue
		}
		if w.byIdentity[subscriptionWakeIdentityOf(sub)] == ks {
			n++
		}
	}
	return n
}

func (w *sessionSubscriptionWake) addEvent(ev subscriptionWakeEvent) {
	w.events = append(w.events, ev)
}

func (m *module) addSubscriptionWakeBackfillLocked(st *sessionSubscriptionState, number int64) {
	w := ensureSubscriptionWakeLocked(st)
	w.addEvent(subscriptionWakeEvent{
		kind:    subscriptionWakeEventBackfill,
		session: st.id,
		number:  number,
	})
}

// flushSubscriptionWakeEvents runs the side effects collected under the
// session state lock, outside the lock. Log records are written and backfill
// callbacks run without holding any subscription state lock.
func (m *module) flushSubscriptionWakeEvents(st *sessionSubscriptionState) {
	m.flushSubscriptionWakeEventsWithBackfill(st, false)
}

// flushSubscriptionWakeEventsDeferred is used by read and send paths that must
// not run a backfill database query synchronously: their backfill triggers are
// queued to the wake executor instead.
func (m *module) flushSubscriptionWakeEventsDeferred(st *sessionSubscriptionState) {
	m.flushSubscriptionWakeEventsWithBackfill(st, true)
}

func (m *module) flushSubscriptionWakeEventsWithBackfill(st *sessionSubscriptionState, deferred bool) {
	if m == nil || st == nil {
		return
	}
	for {
		st.mu.Lock()
		if st.wake == nil || len(st.wake.events) == 0 {
			st.mu.Unlock()
			return
		}
		events := st.wake.events
		st.wake.events = nil
		st.mu.Unlock()
		for _, ev := range events {
			switch ev.kind {
			case subscriptionWakeEventBackfill:
				m.dispatchSubscriptionWakeBackfill(st, ev.session, deferred)
			case subscriptionWakeEventInvalidated:
				m.matchLogger().Warn("notify: subscription wake invalidated",
					"session", int64(ev.session), "number", ev.number)
			case subscriptionWakeEventOverdue:
				m.matchLogger().Warn("notify: subscription written entry expired on record",
					"session", int64(ev.session), "number", ev.number)
			}
		}
	}
}

func (m *module) onSubscriptionOpenedLocked(st *sessionSubscriptionState, sub *openSubscription) {
	if st == nil || sub == nil || sub.closed.Load() || channelClosed(sub.displaced) {
		return
	}
	w := ensureSubscriptionWakeLocked(st)
	ident := subscriptionWakeIdentityOf(sub)
	ks := w.byIdentity[ident]
	if ks == nil {
		prev := w.byKey[sub.key]
		if prev != nil && !prev.retired && !channelClosed(prev.latestChannel) {
			ks = prev
			ks.latestChannel = sub.displaced
		} else {
			ks = &subscriptionWakeKeyState{
				key:             sub.key,
				latestChannel:   sub.displaced,
				handledChannels: make(map[<-chan struct{}]struct{}),
			}
			w.byKey[sub.key] = ks
		}
		w.byIdentity[ident] = ks
	}
	if ks.retired {
		ks = &subscriptionWakeKeyState{
			key:             sub.key,
			latestChannel:   sub.displaced,
			handledChannels: make(map[<-chan struct{}]struct{}),
		}
		w.byIdentity[ident] = ks
		w.byKey[sub.key] = ks
	}
	w.nextSeq++
	ks.seq = w.nextSeq
	if m.subscriptionWakeCountForKeyStateLocked(st, w, ks) <= 1 {
		// The count went from zero to one (or this is a fresh state): clear an
		// invalid subscription but keep lastConfirm for the same key.
		ks.invalid = false
	}
}

func (m *module) onSubscriptionClosedLocked(st *sessionSubscriptionState, sub *openSubscription) {
	if st == nil || sub == nil {
		return
	}
	w := ensureSubscriptionWakeLocked(st)
	ident := subscriptionWakeIdentityOf(sub)
	ks := w.byIdentity[ident]
	if channelClosed(sub.displaced) || sub.displacedClosed {
		if ks == nil {
			ks = &subscriptionWakeKeyState{
				key:             sub.key,
				latestChannel:   sub.displaced,
				handledChannels: make(map[<-chan struct{}]struct{}),
			}
			w.byIdentity[ident] = ks
			if w.byKey[sub.key] == nil {
				w.byKey[sub.key] = ks
			}
		}
		m.handleSubscriptionChannelClosedLocked(st, w, ks, sub.displaced)
		m.cleanupRetiredSubscriptionWakeLocked(st, w, ident, ks)
		m.signalSubscriptionWakeTimers()
		return
	}
	if ks == nil {
		ks = w.byKey[sub.key]
		if ks == nil || ks.retired {
			ks = &subscriptionWakeKeyState{
				key:             sub.key,
				latestChannel:   sub.displaced,
				handledChannels: make(map[<-chan struct{}]struct{}),
			}
			w.byKey[sub.key] = ks
		}
		w.byIdentity[ident] = ks
	}
	// Every subscription that was counted before Close triggers one backfill
	// signal, regardless of whether the counted subscriptions fall to zero.
	m.addSubscriptionWakeBackfillLocked(st, 0)
	if m.subscriptionWakeCountForKeyStateLocked(st, w, ks) == 0 {
		// No counted subscriptions remain under this key: clear invalidity but
		// keep lastConfirm until the key itself is displaced.
		ks.invalid = false
	}
	m.signalSubscriptionWakeTimers()
}

func (m *module) onKeyChannelClosedLocked(st *sessionSubscriptionState, sub *openSubscription) {
	if sub != nil {
		sub.displacedClosed = true
	}
	if st == nil || sub == nil {
		return
	}
	w := ensureSubscriptionWakeLocked(st)
	ident := subscriptionWakeIdentityOf(sub)
	ks := w.byIdentity[ident]
	if ks == nil {
		ks = &subscriptionWakeKeyState{
			key:             sub.key,
			latestChannel:   sub.displaced,
			handledChannels: make(map[<-chan struct{}]struct{}),
		}
		w.byIdentity[ident] = ks
		if w.byKey[sub.key] == nil {
			w.byKey[sub.key] = ks
		}
	}
	m.handleSubscriptionChannelClosedLocked(st, w, ks, sub.displaced)
	m.signalSubscriptionWakeTimers()
}

func (m *module) handleSubscriptionChannelClosedLocked(st *sessionSubscriptionState,
	w *sessionSubscriptionWake, ks *subscriptionWakeKeyState, ch <-chan struct{},
) {
	if ks.handledChannels == nil {
		ks.handledChannels = make(map[<-chan struct{}]struct{})
	}
	if _, done := ks.handledChannels[ch]; done {
		return
	}
	ks.handledChannels[ch] = struct{}{}
	if ks.latestChannel == ch || (ks.latestChannel != nil && channelClosed(ks.latestChannel)) {
		// The key's current channel closed: discard the old key's invalidity
		// and lastConfirm once, regardless of whether old subscriptions Close.
		ks.retired = true
		ks.invalid = false
		ks.lastConfirm = time.Time{}
		if w.byKey[ks.key] == ks {
			delete(w.byKey, ks.key)
		}
	}
	m.addSubscriptionWakeBackfillLocked(st, 0)
}

func (m *module) cleanupRetiredSubscriptionWakeLocked(st *sessionSubscriptionState,
	w *sessionSubscriptionWake, ident subscriptionWakeIdentity, ks *subscriptionWakeKeyState,
) {
	if ks == nil || !ks.retired {
		return
	}
	for sub := range st.subs {
		if subscriptionWakeIdentityOf(sub) == ident {
			return
		}
	}
	delete(w.byIdentity, ident)
}

func subscriptionWakeUnconfirmed(entry writtenEntry, lastConfirm time.Time) bool {
	if lastConfirm.IsZero() {
		return true
	}
	return entry.WrittenAt.After(lastConfirm) && !entry.CreatedAt.Before(lastConfirm)
}

func (m *module) onWrittenRecordedLocked(st *sessionSubscriptionState, sub *openSubscription,
	number int64, writtenAt, createdAt time.Time,
) {
	if st == nil || sub == nil || sub.closed.Load() {
		return
	}
	if channelClosed(sub.displaced) || sub.displacedClosed {
		return
	}
	if !subscriptionWakeCountingLocked(st, sub) {
		return
	}
	if m == nil || m.clock == nil {
		return
	}
	now := m.clock.Now().UTC()
	if !writtenAt.Add(subscriptionWrittenRetention).After(now) {
		w := ensureSubscriptionWakeLocked(st)
		w.addEvent(subscriptionWakeEvent{
			kind:    subscriptionWakeEventOverdue,
			session: st.id,
			number:  number,
		})
		m.processSubscriptionExpiriesLocked(st, now)
	}
	m.signalSubscriptionWakeTimers()
}

// processSubscriptionExpiriesLocked checks every due unconfirmed written
// record of st at now, marks the current key state invalid once if needed, and
// removes entries at or past writtenAt+5m after the check. The caller holds
// st.mu. It reports whether any due entry was processed.
func (m *module) processSubscriptionExpiriesLocked(st *sessionSubscriptionState, now time.Time) bool {
	if st == nil || st.wake == nil {
		return false
	}
	w := st.wake
	now = now.UTC()
	processed := false

	unions := make(map[*subscriptionWakeKeyState]map[int64]writtenEntry)
	for sub := range st.subs {
		if !subscriptionWakeCountingLocked(st, sub) {
			continue
		}
		ks := w.byIdentity[subscriptionWakeIdentityOf(sub)]
		if ks == nil || ks.retired {
			continue
		}
		union := unions[ks]
		if union == nil {
			union = make(map[int64]writtenEntry)
			unions[ks] = union
		}
		for number, entry := range sub.written {
			existing, ok := union[number]
			if !ok || entry.WrittenAt.After(existing.WrittenAt) ||
				(entry.WrittenAt.Equal(existing.WrittenAt) && entry.CreatedAt.After(existing.CreatedAt)) {
				union[number] = entry
			}
		}
	}

	for ks, union := range unions {
		numbers := make([]int64, 0, len(union))
		for number := range union {
			numbers = append(numbers, number)
		}
		slices.Sort(numbers)
		for _, number := range numbers {
			entry := union[number]
			if now.Before(entry.WrittenAt.Add(subscriptionWrittenRetention)) {
				continue
			}
			processed = true
			if ks.invalid || !subscriptionWakeUnconfirmed(entry, ks.lastConfirm) {
				continue
			}
			ks.invalid = true
			w.addEvent(subscriptionWakeEvent{
				kind:    subscriptionWakeEventInvalidated,
				session: st.id,
				number:  number,
			})
			w.addEvent(subscriptionWakeEvent{
				kind:    subscriptionWakeEventBackfill,
				session: st.id,
				number:  number,
			})
		}
	}

	for sub := range st.subs {
		if !subscriptionWakeCountingLocked(st, sub) || len(sub.written) == 0 {
			continue
		}
		for number, entry := range sub.written {
			if now.Before(entry.WrittenAt.Add(subscriptionWrittenRetention)) {
				continue
			}
			delete(sub.written, number)
			processed = true
		}
	}
	return processed
}

func subscriptionWakeDueLocked(st *sessionSubscriptionState, now time.Time) bool {
	if st == nil {
		return false
	}
	for sub := range st.subs {
		if !subscriptionWakeCountingLocked(st, sub) {
			continue
		}
		for _, entry := range sub.written {
			if !now.Before(entry.WrittenAt.Add(subscriptionWrittenRetention)) {
				return true
			}
		}
	}
	return false
}

func subscriptionWakeNextDeadlineLocked(st *sessionSubscriptionState) (time.Time, bool) {
	if st == nil {
		return time.Time{}, false
	}
	var next time.Time
	found := false
	for sub := range st.subs {
		if !subscriptionWakeCountingLocked(st, sub) {
			continue
		}
		for _, entry := range sub.written {
			deadline := entry.WrittenAt.Add(subscriptionWrittenRetention)
			if !found || deadline.Before(next) {
				next = deadline
				found = true
			}
		}
	}
	return next, found
}

func (m *module) snapshotSubscriptionStates() []*sessionSubscriptionState {
	m.sessionStatesMu.Lock()
	defer m.sessionStatesMu.Unlock()
	out := make([]*sessionSubscriptionState, 0, len(m.sessionStates))
	for _, st := range m.sessionStates {
		out = append(out, st)
	}
	return out
}

func (m *module) processAllSubscriptionExpiries(now time.Time) {
	if m == nil {
		return
	}
	for _, st := range m.snapshotSubscriptionStates() {
		st.mu.Lock()
		m.processSubscriptionExpiriesLocked(st, now)
		st.mu.Unlock()
		m.flushSubscriptionWakeEvents(st)
	}
}

func (m *module) subscriptionWakeNow() (time.Time, bool) {
	if m == nil || m.clock == nil {
		return time.Time{}, false
	}
	return m.clock.Now().UTC(), true
}

func (m *module) hasDueSubscriptionExpiries(now time.Time) bool {
	if m == nil {
		return false
	}
	for _, st := range m.snapshotSubscriptionStates() {
		st.mu.Lock()
		due := subscriptionWakeDueLocked(st, now)
		st.mu.Unlock()
		if due {
			return true
		}
	}
	return false
}

func (m *module) nextSubscriptionExpiry() (time.Time, bool) {
	if m == nil {
		return time.Time{}, false
	}
	var next time.Time
	found := false
	for _, st := range m.snapshotSubscriptionStates() {
		st.mu.Lock()
		deadline, ok := subscriptionWakeNextDeadlineLocked(st)
		st.mu.Unlock()
		if ok && (!found || deadline.Before(next)) {
			next = deadline
			found = true
		}
	}
	return next, found
}

// expireSubscriptionWrites checks and removes due written records of sid at
// now. Side effects run outside the session state lock.
func (m *module) expireSubscriptionWrites(sid session.SessionID, now time.Time) {
	if m == nil {
		return
	}
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return
	}
	st.mu.Lock()
	m.processSubscriptionExpiriesLocked(st, now)
	st.mu.Unlock()
	m.flushSubscriptionWakeEvents(st)
}

func subscriptionWakeEffectiveLocked(st *sessionSubscriptionState) bool {
	if st == nil || st.wake == nil {
		return false
	}
	w := st.wake
	for sub := range st.subs {
		if !subscriptionWakeCountingLocked(st, sub) {
			continue
		}
		ks := w.byIdentity[subscriptionWakeIdentityOf(sub)]
		if ks == nil || ks.retired {
			continue
		}
		if !ks.invalid {
			return true
		}
	}
	return false
}

// effectiveSubscription reports whether sid currently has an effective
// subscription: at least one counted subscription under the current key and
// that key is not invalidated.
func (m *module) effectiveSubscription(sid session.SessionID) bool {
	if m == nil {
		return false
	}
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return false
	}
	now, ok := m.subscriptionWakeNow()
	st.mu.Lock()
	if ok {
		m.processSubscriptionExpiriesLocked(st, now)
	}
	effective := subscriptionWakeEffectiveLocked(st)
	st.mu.Unlock()
	m.flushSubscriptionWakeEventsDeferred(st)
	return effective
}

// confirmSubscriptionPushed checks pushed against the session's counted
// written union at queryTime and, on a match, clears invalidity and advances
// lastConfirm without moving it backwards. Due entries are checked and removed
// before matching, so a pushed at exactly writtenAt+5m does not confirm it.
func (m *module) confirmSubscriptionPushed(sid session.SessionID, number int64, queryTime time.Time) bool {
	if m == nil {
		return false
	}
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return false
	}
	queryTime = queryTime.UTC()
	st.mu.Lock()
	m.processSubscriptionExpiriesLocked(st, queryTime)
	matched := m.confirmSubscriptionPushedLocked(st, number, queryTime)
	st.mu.Unlock()
	m.flushSubscriptionWakeEvents(st)
	return matched
}

func (m *module) confirmSubscriptionPushedLocked(st *sessionSubscriptionState,
	number int64, queryTime time.Time,
) bool {
	if st == nil || st.wake == nil {
		return false
	}
	w := st.wake
	union := sessionWrittenLocked(st, queryTime)
	if _, ok := union[number]; !ok {
		return false
	}
	var current *subscriptionWakeKeyState
	for sub := range st.subs {
		if !subscriptionWakeCountingLocked(st, sub) {
			continue
		}
		ks := w.byIdentity[subscriptionWakeIdentityOf(sub)]
		if ks == nil || ks.retired {
			continue
		}
		if current == nil || ks.seq > current.seq {
			current = ks
		}
	}
	if current == nil {
		return false
	}
	current.invalid = false
	if queryTime.After(current.lastConfirm) {
		current.lastConfirm = queryTime
	}
	return true
}

func sessionWrittenContainsAllLocked(st *sessionSubscriptionState, numbers []int64, now time.Time) bool {
	union := sessionWrittenLocked(st, now)
	for _, number := range numbers {
		if _, ok := union[number]; !ok {
			return false
		}
	}
	return true
}

// subscriptionWrittenContainsAll reports whether every number is in the
// session's counted written union at now.
func (m *module) subscriptionWrittenContainsAll(sid session.SessionID, numbers []int64, now time.Time) bool {
	if m == nil {
		return len(numbers) == 0
	}
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return len(numbers) == 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return sessionWrittenContainsAllLocked(st, numbers, now)
}

func (m *module) signalSubscriptionWakeTimers() {
	if m == nil || m.subscriptionWakeTimers == nil {
		return
	}
	m.subscriptionWakeTimers.wake()
}

// subscriptionWakeTimers is the notify-clock background item that processes
// due subscription written records. It runs whenever notify runs, including
// when peers is disabled.
type subscriptionWakeTimers struct {
	m      *module
	clk    clock.Clock
	mu     sync.Mutex
	wakeCh chan struct{}

	started bool
	stopped bool
	active  bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

var _ background = (*subscriptionWakeTimers)(nil)

func newSubscriptionWakeTimers(m *module) *subscriptionWakeTimers {
	clk := m.clock
	if clk == nil {
		clk = clock.Real()
	}
	return &subscriptionWakeTimers{
		m:      m,
		clk:    clk,
		wakeCh: make(chan struct{}, 1),
	}
}

func (t *subscriptionWakeTimers) Start(ctx context.Context) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.started || t.stopped {
		t.mu.Unlock()
		return
	}
	t.started = true
	t.active = true
	runCtx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	t.wg.Add(1)
	t.mu.Unlock()
	go t.run(runCtx)
}

func (t *subscriptionWakeTimers) Stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	t.wg.Wait()
	t.mu.Lock()
	t.active = false
	t.mu.Unlock()
}

func (t *subscriptionWakeTimers) Idle() bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	active, started, stopped := t.active, t.started, t.stopped
	t.mu.Unlock()
	if active {
		return false
	}
	if !started || stopped {
		return true
	}
	return !t.m.hasDueSubscriptionExpiries(t.clk.Now())
}

func (t *subscriptionWakeTimers) wake() {
	if t == nil || t.wakeCh == nil {
		return
	}
	select {
	case t.wakeCh <- struct{}{}:
	default:
	}
}

func (t *subscriptionWakeTimers) setActive(active bool) {
	t.mu.Lock()
	t.active = active
	t.mu.Unlock()
}

func (t *subscriptionWakeTimers) run(ctx context.Context) {
	defer t.wg.Done()
	defer t.setActive(false)
	var (
		waiter       <-chan time.Time
		waitDeadline time.Time
	)
	for {
		if ctx.Err() != nil {
			return
		}
		now := t.clk.Now()
		t.m.processAllSubscriptionExpiries(now)
		deadline, ok := t.m.nextSubscriptionExpiry()
		if ok && !t.clk.Now().Before(deadline) {
			continue
		}
		if !ok {
			waiter = nil
			waitDeadline = time.Time{}
			t.setActive(false)
			select {
			case <-ctx.Done():
				return
			case <-t.wakeCh:
			}
			if ctx.Err() != nil {
				return
			}
			t.setActive(true)
			continue
		}
		if waiter == nil || !deadline.Equal(waitDeadline) {
			waiter = t.clk.After(deadline.Sub(t.clk.Now()))
			waitDeadline = deadline
		}
		t.setActive(false)
		select {
		case <-ctx.Done():
			return
		case <-t.wakeCh:
			t.setActive(true)
		case <-waiter:
			waiter = nil
			waitDeadline = time.Time{}
			t.setActive(true)
		}
	}
}
