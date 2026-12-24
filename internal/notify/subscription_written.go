package notify

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/vislake/speed/pkg/mcp/events"

	"github.com/wangzw/devflow/internal/session"
)

// subscriptionWrittenRetention is how long a written record stays in the
// session union. Entries at or past this age are removed only by an explicit
// prune after the expiry check.
const subscriptionWrittenRetention = 5 * time.Minute

// writtenEntry records when a notification was written to a subscription and
// when the notification was created.
type writtenEntry struct {
	WrittenAt time.Time
	CreatedAt time.Time
}

// parseWrittenEvent parses the notification number and creation time from an
// event's ID and cursor.
func parseWrittenEvent(e events.Event) (int64, time.Time, error) {
	return parseWrittenEventIdentity(e.ID, e.Cursor)
}

// parseWrittenEventIdentity parses a notification event ID of the form
// <number>-<createdAtUnixNano> and checks it against the decimal cursor.
func parseWrittenEventIdentity(id, cursor string) (int64, time.Time, error) {
	numberPart, nanoPart, ok := strings.Cut(id, "-")
	if !ok {
		return 0, time.Time{}, fmt.Errorf("notify: written event id %q has no timestamp", id)
	}
	idNumber, err := parsePositiveDecimal(numberPart)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("notify: written event id %q number: %w", id, err)
	}
	cursorNumber, err := parsePositiveDecimal(cursor)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("notify: written event cursor %q: %w", cursor, err)
	}
	if idNumber != cursorNumber {
		return 0, time.Time{}, fmt.Errorf(
			"notify: written event id %q number %d does not match cursor %q",
			id, idNumber, cursor,
		)
	}
	nanos, err := strconv.ParseInt(nanoPart, 10, 64)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("notify: written event id %q timestamp %q: %w", id, nanoPart, err)
	}
	return idNumber, time.Unix(0, nanos).UTC(), nil
}

func parsePositiveDecimal(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("%q is not a decimal integer", s)
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, fmt.Errorf("%d is not positive", n)
	}
	return n, nil
}

// recordWritten records one written report on an open subscription and runs
// the U15 extension point under the session state lock.
func (m *module) recordWritten(st *sessionSubscriptionState, sub *openSubscription,
	number int64, writtenAt, createdAt time.Time,
) {
	st.mu.Lock()
	m.recordWrittenLocked(st, sub, number, writtenAt, createdAt)
	st.mu.Unlock()
	m.flushSubscriptionWakeEvents(st)
}

// recordWrittenLocked records one written report and calls
// onWrittenRecordedLocked. The caller holds st.mu.
func (m *module) recordWrittenLocked(st *sessionSubscriptionState, sub *openSubscription,
	number int64, writtenAt, createdAt time.Time,
) {
	if sub == nil || sub.closed.Load() {
		return
	}
	entry := writtenEntry{WrittenAt: writtenAt, CreatedAt: createdAt}
	if existing, ok := sub.written[number]; ok && !writtenAt.After(existing.WrittenAt) {
		entry = existing
	} else {
		if sub.written == nil {
			sub.written = make(map[int64]writtenEntry)
		}
		sub.written[number] = entry
	}
	m.onWrittenRecordedLocked(st, sub, number, entry.WrittenAt, entry.CreatedAt)
}

// pruneExpiredWritten removes entries at or past the retention window from
// sub and returns how many were removed. The caller holds st.mu.
func pruneExpiredWritten(sub *openSubscription, now time.Time) int {
	if sub == nil || len(sub.written) == 0 {
		return 0
	}
	removed := 0
	for number, entry := range sub.written {
		if now.Sub(entry.WrittenAt) >= subscriptionWrittenRetention {
			delete(sub.written, number)
			removed++
		}
	}
	return removed
}

// writtenRecordsLocked returns a copy of the written records stored on sub.
// The caller holds st.mu.
func writtenRecordsLocked(sub *openSubscription) map[int64]writtenEntry {
	out := make(map[int64]writtenEntry)
	if sub == nil {
		return out
	}
	for number, entry := range sub.written {
		out[number] = entry
	}
	return out
}

// writtenRecords returns a copy of the written records stored on sub.
func (m *module) writtenRecords(st *sessionSubscriptionState, sub *openSubscription) map[int64]writtenEntry {
	st.mu.Lock()
	defer st.mu.Unlock()
	return writtenRecordsLocked(sub)
}

// sessionWrittenLocked returns the union of written records across the
// subscriptions of st that are still in the table, not closed, and whose
// takeover channel is open. Entries older than the retention window are
// excluded without deleting them from their subscription.
func sessionWrittenLocked(st *sessionSubscriptionState, now time.Time) map[int64]writtenEntry {
	out := make(map[int64]writtenEntry)
	if st == nil {
		return out
	}
	for sub := range st.subs {
		if sub.closed.Load() || channelClosed(sub.displaced) {
			continue
		}
		for number, entry := range sub.written {
			if now.Sub(entry.WrittenAt) > subscriptionWrittenRetention {
				continue
			}
			existing, ok := out[number]
			if !ok || entry.WrittenAt.After(existing.WrittenAt) ||
				(entry.WrittenAt.Equal(existing.WrittenAt) && entry.CreatedAt.After(existing.CreatedAt)) {
				out[number] = entry
			}
		}
	}
	return out
}

// sessionWritten returns the written record union for a session at now.
func (m *module) sessionWritten(id session.SessionID, now time.Time) map[int64]writtenEntry {
	st := m.lookupSubscriptionState(id)
	if st == nil {
		return make(map[int64]writtenEntry)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return sessionWrittenLocked(st, now)
}
