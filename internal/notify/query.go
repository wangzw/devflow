package notify

import (
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

// validateEventsInput checks the query parameters inside the query's write
// transaction, after the caller has been identified.
//
// Until speed S-68 provides optional integer query binding, woken=0 cannot be
// told apart from an omitted woken. Under ledger decision 578 woken=0 is
// therefore treated as omitted here (no confirmation and no error); only
// negative values are rejected. Once S-68 is available, woken=0 must also be
// rejected as invalid-argument.
func validateEventsInput(in notifyEventsInput) error {
	if in.After < 0 {
		return apperr.New(apperr.InvalidArgument, "after cannot be negative, got %d", in.After)
	}
	if in.Woken < 0 {
		return apperr.New(apperr.InvalidArgument, "woken must be positive, got %d", in.Woken)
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

// confirmWake performs the wake confirmation step of the query. Until wake
// tracking lands it accepts a positive woken number without changing state.
// woken=0 is treated as omitted and does not reach this call (decision 578).
func (m *module) confirmWake(_ *gorm.DB, _ session.Caller, _ int64) error {
	return nil
}

// eventsWake computes the response's wake flag and whether the session should
// report its peers address again. It is a placeholder until wake tracking
// lands and always reports false and omits report_peers_address.
func (m *module) eventsWake(_ session.Caller) (bool, bool) {
	return false, false
}
