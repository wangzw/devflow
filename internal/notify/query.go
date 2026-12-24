package notify

import (
	"context"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

// validateEventsInput checks the query parameters inside the query's write
// transaction, after the caller has been identified. after is optional, but
// when present it must not be negative; woken and pushed are optional, but
// when present they must be positive.
func validateEventsInput(in notifyEventsInput) error {
	if in.After != nil && *in.After < 0 {
		return apperr.New(apperr.InvalidArgument, "after cannot be negative, got %d", *in.After)
	}
	if in.Woken != nil && *in.Woken <= 0 {
		return apperr.New(apperr.InvalidArgument, "woken must be positive, got %d", *in.Woken)
	}
	if in.Pushed != nil && *in.Pushed <= 0 {
		return apperr.New(apperr.InvalidArgument, "pushed must be positive, got %d", *in.Pushed)
	}
	return nil
}

type queryPlan struct {
	readAfter int64
	before    *int64
	acked     int64
	offered   int64
	reset     bool
}

// planQueryRead reads the caller's read positions and decides where this query
// starts. An omitted after starts after acked. An after no greater than offered
// is adopted and advances acked to at least after. A greater after is not
// adopted: the query starts after acked and returns reset, reading only below
// after when a retained notification exists between acked and after.
func planQueryRead(tx *gorm.DB, id session.SessionID, after *int64) (queryPlan, error) {
	row, ok, err := readNotifyRead(tx, id)
	if err != nil {
		return queryPlan{}, err
	}
	var acked, offered int64
	if ok {
		acked = row.Acked
		offered = row.Offered
	}
	plan := queryPlan{readAfter: acked, acked: acked, offered: offered}
	if after == nil {
		return plan, nil
	}
	if *after <= offered {
		plan.readAfter = *after
		plan.acked = max(acked, *after)
		return plan, nil
	}
	plan.reset = true
	exists, err := hasNotificationBetween(tx, id, acked, *after)
	if err != nil {
		return queryPlan{}, err
	}
	if exists {
		before := *after
		plan.before = &before
	}
	return plan, nil
}

// updateQueriedAt records the caller's read positions and most recent query
// time. acked and offered never decrease, and offered advances to last only
// when notifications were returned. When the page has more notifications, the
// time is the last returned notification's created_at; otherwise it is the
// current time. A stored later or equal value is kept, and a session's first
// query inserts its row. A NULL stored value counts as no prior value and is
// replaced.
func (m *module) updateQueriedAt(tx *gorm.DB, id session.SessionID, plan queryPlan, result page) error {
	offered := plan.offered
	if len(result.Notifications) > 0 && result.Last > offered {
		offered = result.Last
	}
	at := m.clock.Now().UTC()
	if result.More && !result.LastCreatedAt.IsZero() {
		at = result.LastCreatedAt.UTC()
	}
	return tx.Exec(
		`INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			acked = MAX(notify_reads.acked, excluded.acked),
			offered = MAX(notify_reads.offered, excluded.offered),
			queried_at = CASE
				WHEN notify_reads.queried_at IS NULL OR excluded.queried_at > notify_reads.queried_at
				THEN excluded.queried_at
				ELSE notify_reads.queried_at
			END`,
		int64(id), plan.acked, offered, at,
	).Error
}

func (m *module) checkQueryWake(sid session.SessionID, woken int64) bool {
	return m.matchWakeNumber(sid, woken)
}

func (m *module) queryWakeCheck(tx *gorm.DB, sid session.SessionID) (wakeQueryCheck, error) {
	if m.peers == nil {
		return wakeQueryCheck{}, nil
	}
	return m.wakeAddresses().checkQuery(tx, sid)
}

func (m *module) afterQueryWake(ctx context.Context, sid session.SessionID, woken *int64, wokenMatched bool, check wakeQueryCheck) (bool, bool) {
	if woken != nil && wokenMatched {
		m.confirmWakeNumber(sid, *woken)
	}
	if check.List {
		_ = m.wakeAddresses().recoverAfterQuery(ctx, check)
	}
	wake := m.wakeActive(sid, check.SavedAddress)
	if m.peers == nil {
		return wake, false
	}
	report := m.wakeAddresses().reportPeersAddress(sid, check.SavedAddress)
	return wake, report
}
