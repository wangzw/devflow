package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/changelog/eventsource"
	"github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

// openSubscription is one opened event subscription. Its fields stay fixed
// after registration, except closed which is set under the session state lock
// before the subscription leaves the table, written, displacedClosed and
// beforeWriteTx which are accessed under the same lock, and closeDone which
// Close closes once.
type openSubscription struct {
	id              session.SessionID
	key             string
	displaced       <-chan struct{}
	release         func()
	closed          atomic.Bool
	displacedClosed bool
	closeDone       chan struct{}
	written         map[int64]writtenEntry
	// beforeWriteTx is a package-internal test seam called after recording
	// written entries and before opening the delivery write transaction. It is
	// nil in production.
	beforeWriteTx func()
}

// sessionSubscriptionState holds the subscriptions of one session. Its mutex
// protects the subscription table and later per-subscription bookkeeping.
type sessionSubscriptionState struct {
	mu   sync.Mutex
	subs map[*openSubscription]struct{}
}

func (m *module) sessionSubscriptionState(id session.SessionID) *sessionSubscriptionState {
	m.sessionStatesMu.Lock()
	defer m.sessionStatesMu.Unlock()
	if m.sessionStates == nil {
		m.sessionStates = make(map[session.SessionID]*sessionSubscriptionState)
	}
	st, ok := m.sessionStates[id]
	if !ok {
		st = &sessionSubscriptionState{subs: make(map[*openSubscription]struct{})}
		m.sessionStates[id] = st
	}
	return st
}

func (m *module) lookupSubscriptionState(id session.SessionID) *sessionSubscriptionState {
	m.sessionStatesMu.Lock()
	defer m.sessionStatesMu.Unlock()
	return m.sessionStates[id]
}

// channelClosed reports whether ch is closed without blocking. A nil channel
// is treated as open.
func channelClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (m *module) addSubscription(st *sessionSubscriptionState, sub *openSubscription) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.subs == nil {
		st.subs = make(map[*openSubscription]struct{})
	}
	st.subs[sub] = struct{}{}
	m.onSubscriptionOpenedLocked(st, sub)
}

// removeSubscription marks sub closed, removes it from the table, discards its
// written records and signals its displaced watcher to exit. It reports
// whether the entry was still present, so a repeated Close does not release
// the takeover channel twice.
func (m *module) removeSubscription(st *sessionSubscriptionState, sub *openSubscription) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	sub.closed.Store(true)
	if _, ok := st.subs[sub]; !ok {
		return false
	}
	delete(st.subs, sub)
	sub.written = nil
	if sub.closeDone != nil {
		close(sub.closeDone)
	}
	m.onSubscriptionClosedLocked(st, sub)
	return true
}

// onSubscriptionOpenedLocked runs under the session state lock after a
// subscription is added to the table. U15 extends it for wake bookkeeping.
func (m *module) onSubscriptionOpenedLocked(st *sessionSubscriptionState, sub *openSubscription) {
}

// onSubscriptionClosedLocked runs under the session state lock after a
// subscription is removed from the table. U15 extends it for wake bookkeeping.
func (m *module) onSubscriptionClosedLocked(st *sessionSubscriptionState, sub *openSubscription) {
}

// onWrittenRecordedLocked runs under the session state lock after a written
// entry is recorded on sub. U15 extends it for expiry bookkeeping.
func (m *module) onWrittenRecordedLocked(st *sessionSubscriptionState, sub *openSubscription, number int64, writtenAt, createdAt time.Time) {
}

// onKeyChannelClosedLocked runs under the session state lock when sub's
// takeover channel closes. It records the structural state change on sub; the
// closed channel already excludes sub from counting and the written union. U15
// extends it for wake bookkeeping.
func (m *module) onKeyChannelClosedLocked(st *sessionSubscriptionState, sub *openSubscription) {
	if sub != nil {
		sub.displacedClosed = true
	}
}

// countOpenSubscriptions returns the number of subscriptions of id that are
// still in the table, not closed and whose takeover channel is still open.
func (m *module) countOpenSubscriptions(id session.SessionID) int {
	st := m.lookupSubscriptionState(id)
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	n := 0
	for sub := range st.subs {
		if sub.closed.Load() || sub.displacedClosed || channelClosed(sub.displaced) {
			continue
		}
		n++
	}
	return n
}

// openEventSubscription opens one notify.event subscription. It acquires the
// caller's takeover channel before requiring the session in a read-only
// transaction, registers the subscription in the session table, and returns
// Match and Close closures. The caller and arguments are ignored because
// notify.event has no arguments and delivers only to the session that opened
// it.
func (m *module) openEventSubscription(ctx context.Context, _ events.Caller, _ json.RawMessage) (eventsource.Subscription, error) {
	displaced, release := m.session.Displaced(ctx)
	var releaseOnce sync.Once
	releaseChannel := func() {
		releaseOnce.Do(func() {
			if release != nil {
				release()
			}
		})
	}
	if channelClosed(displaced) {
		releaseChannel()
		return eventsource.Subscription{}, errors.New("notify: session key is not current")
	}

	var caller session.Caller
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		c, requireErr := m.session.Require(ctx, tx)
		if requireErr != nil {
			return requireErr
		}
		caller = c
		return nil
	})
	if err != nil {
		releaseChannel()
		return eventsource.Subscription{}, fmt.Errorf("notify: open event subscription: %w", err)
	}

	sub := &openSubscription{
		id:        caller.Session.ID,
		key:       caller.Key,
		displaced: displaced,
		release:   release,
		closeDone: make(chan struct{}),
	}
	st := m.sessionSubscriptionState(sub.id)
	m.addSubscription(st, sub)
	m.watchSubscriptionDisplaced(st, sub)

	closeFn := func() {
		if m.removeSubscription(st, sub) {
			releaseChannel()
		}
	}
	recheck := recheckSubscriptionChannel(sub.displaced)
	written := m.writtenSubscription(st, sub)
	match := func(ctx context.Context, e changelog.Entry) (eventsource.Item, bool, error) {
		return m.matchEntry(ctx, sub.id, sub.key, sub.displaced, sub.closed.Load, e)
	}
	return eventsource.Subscription{
		Match:   match,
		Recheck: recheck,
		Written: written,
		Close:   closeFn,
	}, nil
}
