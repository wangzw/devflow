package notify

import (
	"time"

	"github.com/wangzw/devflow/internal/session"
)

// subscriptionSuppressesWake reports whether sid has an effective subscription
// at now and every candidate number is in the session's counted written record
// union. Both checks use the existing session subscription state lock; no
// database work happens while holding it.
func (m *module) subscriptionSuppressesWake(sid session.SessionID, numbers []int64, now time.Time) bool {
	if m == nil || len(numbers) == 0 {
		return false
	}
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return false
	}
	now = now.UTC()
	st.mu.Lock()
	m.processSubscriptionExpiriesLocked(st, now)
	effective := subscriptionWakeEffectiveLocked(st)
	suppressed := effective && sessionWrittenContainsAllLocked(st, numbers, now)
	st.mu.Unlock()
	m.flushSubscriptionWakeEventsDeferred(st)
	return suppressed
}
