package notify

import (
	"context"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

// validateEventsInput checks the query parameters inside the query's write
// transaction, after the caller has been identified. woken is optional, but
// when present it must be positive.
func validateEventsInput(in notifyEventsInput) error {
	if in.After < 0 {
		return apperr.New(apperr.InvalidArgument, "after cannot be negative, got %d", in.After)
	}
	if in.Woken != nil && *in.Woken <= 0 {
		return apperr.New(apperr.InvalidArgument, "woken must be positive, got %d", *in.Woken)
	}
	return nil
}

// updateQueriedAt records the caller's most recent query time. When the page
// has more notifications, the time is the last returned notification's
// created_at; otherwise it is the current time. A stored later or equal value
// is kept, and a session's first query inserts its row. A NULL stored value
// counts as no prior value and is replaced.
func (m *module) updateQueriedAt(tx *gorm.DB, id session.SessionID, result page) error {
	at := m.clock.Now().UTC()
	if result.More && !result.LastCreatedAt.IsZero() {
		at = result.LastCreatedAt.UTC()
	}
	return tx.Exec(
		`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)
		ON CONFLICT(session_id) DO UPDATE SET queried_at = excluded.queried_at
		WHERE notify_reads.queried_at IS NULL OR excluded.queried_at > notify_reads.queried_at`,
		int64(id), at,
	).Error
}

// checkQueryWake reports whether woken matches a successful wake sent to sid
// within the confirmation window at the time of the query. It only reads state;
// the caller applies the confirmation after the query commits.
func (m *module) checkQueryWake(sid session.SessionID, woken int64) bool {
	return m.matchWakeNumber(sid, woken)
}

// queryWakeCheck reads the caller's saved peers address in the query
// transaction and compares it with the session's invalid-address state. It
// never calls Members or Send. Peers disabled needs no address read.
func (m *module) queryWakeCheck(tx *gorm.DB, sid session.SessionID) (wakeQueryCheck, error) {
	if m.peers == nil {
		return wakeQueryCheck{}, nil
	}
	return m.wakeAddresses().checkQuery(tx, sid)
}

// afterQueryWake applies post-commit wake behavior for a committed query: it
// confirms a matched woken, runs the single restricted recovery listing with
// the request context when needed, and computes wake and report_peers_address
// from the latest state. Peers disabled reports false and omits the report.
func (m *module) afterQueryWake(ctx context.Context, sid session.SessionID, woken *int64, wokenMatched bool, check wakeQueryCheck) (bool, bool) {
	if m.peers == nil {
		return false, false
	}
	if woken != nil && wokenMatched {
		m.confirmWakeNumber(sid, *woken)
	}
	if check.List {
		_ = m.wakeAddresses().recoverAfterQuery(ctx, check)
	}
	wake := m.wakeActive(sid, check.SavedAddress)
	report := m.wakeAddresses().reportPeersAddress(sid, check.SavedAddress)
	return wake, report
}
