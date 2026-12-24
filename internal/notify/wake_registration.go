package notify

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

type wakeBackfillRow struct {
	SessionID session.SessionID `gorm:"column:session_id"`
	Number    int64             `gorm:"column:number"`
	CreatedAt time.Time         `gorm:"column:created_at"`
}

// installRegistration registers the post-registration callback before reading
// the current registration state. It runs at most once and only when peers are
// enabled. When the service is already registered, the registration success is
// queued just like a later callback.
func (e *wakeExecutor) installRegistration() {
	if e == nil || e.m == nil || e.m.peers == nil {
		return
	}
	e.mu.Lock()
	if e.registrationInstalled || e.stopped {
		e.mu.Unlock()
		return
	}
	e.registrationInstalled = true
	e.mu.Unlock()

	e.m.peers.OnRegistered(e.onRegistered)
	if e.m.peers.Registered() {
		e.onRegistered()
	}
}

// onRegistered records that a post-registration listing and backfill are
// pending, closes the send gate and wakes the executor. It never calls a peers
// method and returns immediately.
func (e *wakeExecutor) onRegistered() {
	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		return
	}
	e.registrationPending = true
	e.sendGateOpen = false
	e.mu.Unlock()
	e.loop.Wake()
}

// sendsAllowed reports whether the current registration's dedicated-topic
// listing has completed and wake sends are allowed.
func (e *wakeExecutor) sendsAllowed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sendGateOpen
}

// handleRegistration runs the serial registration path: close the send gate,
// list the dedicated topic without the minute limit, open the send gate and
// send backfill signals. Listing errors still count as complete.
func (e *wakeExecutor) handleRegistration(ctx context.Context) {
	e.mu.Lock()
	if !e.registrationPending || e.stopped {
		e.mu.Unlock()
		return
	}
	e.registrationPending = false
	e.sendGateOpen = false
	e.mu.Unlock()

	for {
		if ctx.Err() != nil {
			return
		}
		_ = e.address.listAfterRegistration(ctx)
		if ctx.Err() != nil {
			return
		}
		e.mu.Lock()
		if e.stopped {
			e.mu.Unlock()
			return
		}
		if e.registrationPending {
			e.registrationPending = false
			e.mu.Unlock()
			continue
		}
		e.sendGateOpen = true
		e.mu.Unlock()
		break
	}

	signals, err := e.backfillSignals(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.loggerOrDefault().Error("notify: wake backfill read failed", "error", err)
		}
		return
	}
	if len(signals) == 0 || ctx.Err() != nil || e.deliverSignals == nil {
		return
	}
	e.deliverSignals(ctx, signals)
}

// backfillSignals reads notify_reads.queried_at, committed notifications and
// recipients in one read-only transaction. Each session receives the maximum
// number among its notifications created at or after its queried time;
// never-queried sessions include every notification.
func (e *wakeExecutor) backfillSignals(ctx context.Context) (map[session.SessionID]int64, error) {
	signals := make(map[session.SessionID]int64)
	var maximum int64
	err := dbtx.Read(ctx, e.db, func(tx *gorm.DB) error {
		reads, err := readNotifyReads(tx)
		if err != nil {
			return err
		}
		var rows []wakeBackfillRow
		if err := tx.Raw(
			`SELECT r.session_id AS session_id, n.number AS number, n.created_at AS created_at
			FROM notifications n
			JOIN notification_recipients r ON r.number = n.number
			ORDER BY n.number ASC, r.session_id ASC`,
		).Scan(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if queriedAt, ok := reads[row.SessionID]; ok && row.CreatedAt.Before(queriedAt) {
				continue
			}
			if row.Number > signals[row.SessionID] {
				signals[row.SessionID] = row.Number
			}
		}
		current, err := maxNumber(tx)
		if err != nil {
			return err
		}
		maximum = current
		return nil
	})
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	if maximum > e.scannedMax {
		e.scannedMax = maximum
	}
	e.mu.Unlock()
	return signals, nil
}
