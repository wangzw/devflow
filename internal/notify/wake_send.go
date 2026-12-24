package notify

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
)

const wakeCoalesceWindow = 15 * time.Second

// wakeMessage is the exact peers message that wakes a session for the
// notifications up to number. It carries no notification content or session
// name.
func wakeMessage(number int64) string {
	return fmt.Sprintf("New notifications up to %d. Call notify.events with woken=%d.", number, number)
}

type wakeSendTarget struct {
	Address string
	Number  int64
}

// handleSignals is the executor's send-stage entry point for per-session
// notification maxima. A session with no recent successful wake is attempted
// immediately; a session whose last successful wake is less than fifteen
// seconds old coalesces the signal until lastSuccess+15s, keeping the maximum
// number seen during the window.
func (e *wakeExecutor) handleSignals(ctx context.Context, signals map[session.SessionID]int64) {
	if e == nil || e.m == nil || e.m.peers == nil || len(signals) == 0 {
		return
	}
	state := e.m.wakeState()
	ids := make([]session.SessionID, 0, len(signals))
	for sid := range signals {
		ids = append(ids, sid)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	for _, sid := range ids {
		if ctx.Err() != nil {
			return
		}
		number := signals[sid]
		if number <= 0 {
			continue
		}
		_, lastAt := state.lastSuccess(sid)
		now := e.clk.Now()
		if lastAt.IsZero() || !now.Before(lastAt.Add(wakeCoalesceWindow)) {
			state.clearPendingWake(sid)
			e.attemptSend(ctx, sid)
			continue
		}

		deadline := lastAt.Add(wakeCoalesceWindow)
		pending, exists := state.pendingWake(sid)
		if !exists || !pending.Deadline.Equal(deadline) {
			coalesced := number
			if exists && pending.Number > coalesced {
				coalesced = pending.Number
			}
			state.setPendingWake(sid, coalesced, deadline)
			e.scheduleWakeTimer(ctx, deadline)
			continue
		}
		if number > pending.Number {
			state.setPendingWake(sid, number, pending.Deadline)
		}
	}
}

// processDuePending attempts the coalesced sends whose deadlines have been
// reached at the current clock time. A pending entry is ended whether or not
// the send attempt passes its pre-send checks or succeeds.
func (e *wakeExecutor) processDuePending(ctx context.Context) {
	if e == nil || e.m == nil || e.m.peers == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	sessions := e.m.wakeState().takeDuePending(e.clk.Now())
	for _, sid := range sessions {
		if ctx.Err() != nil {
			return
		}
		e.attemptSend(ctx, sid)
	}
}

// scheduleWakeTimer wakes the serial executor once at deadline using the
// injected clock. The waiting goroutine ends on Stop when ctx is canceled.
func (e *wakeExecutor) scheduleWakeTimer(ctx context.Context, deadline time.Time) {
	if e == nil || e.clk == nil || ctx == nil {
		return
	}
	e.mu.Lock()
	if e.stopped || !e.started {
		e.mu.Unlock()
		return
	}
	e.timerWG.Add(1)
	e.mu.Unlock()

	go func() {
		defer e.timerWG.Done()
		for {
			if ctx.Err() != nil {
				return
			}
			now := e.clk.Now()
			if !now.Before(deadline) {
				e.loop.Wake()
				return
			}
			waiter := e.clk.After(deadline.Sub(now))
			afterNow := e.clk.Now()
			if !afterNow.Before(deadline) {
				e.loop.Wake()
				return
			}
			// A manual clock may advance between Now and After; arming again
			// from the new time keeps the wake aligned with the deadline.
			if !afterNow.Equal(now) {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-waiter:
			}
		}
	}()
}

func (e *wakeExecutor) sendReady() bool {
	if e == nil || e.m == nil || e.m.peers == nil {
		return false
	}
	if !e.m.peers.Registered() {
		return false
	}
	return e.sendsAllowed()
}

// attemptSend performs the single send attempt for sid: pre-send checks and
// the optional restricted listing happen here, Send runs once outside any
// transaction, and its result updates address and wake state.
func (e *wakeExecutor) attemptSend(ctx context.Context, sid session.SessionID) {
	if e == nil || e.m == nil || e.m.peers == nil || ctx.Err() != nil {
		return
	}
	state := e.m.wakeState()
	state.clearPendingWake(sid)

	target, ok := e.prepareSend(ctx, sid)
	if !ok || ctx.Err() != nil {
		return
	}
	if !e.sendReady() {
		return
	}
	err := e.m.peers.Send(ctx, target.Address, wakeMessage(target.Number))
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		e.handleSendError(ctx, sid, target.Address, err)
		return
	}
	state.recordSuccess(sid, target.Number)
}

// prepareSend checks the saved address and lists the dedicated topic once per
// minute before an imminent send, then re-evaluates the send conditions in a
// fresh short read-only transaction. Listing failures do not prevent the
// current determination.
func (e *wakeExecutor) prepareSend(ctx context.Context, sid session.SessionID) (wakeSendTarget, bool) {
	saved, err := e.savedAddress(ctx, sid)
	if err != nil {
		code, coded := apperr.CodeOf(err)
		if ctx.Err() == nil && (!coded || code != apperr.UnknownSession) {
			e.loggerOrDefault().Error("notify: wake address read failed", "session", int64(sid), "error", err)
		}
		return wakeSendTarget{}, false
	}
	if saved == "" {
		return wakeSendTarget{}, false
	}
	if !e.sendReady() {
		return wakeSendTarget{}, false
	}
	e.address.listBeforeSend(ctx)
	if ctx.Err() != nil {
		return wakeSendTarget{}, false
	}
	if !e.sendReady() {
		return wakeSendTarget{}, false
	}
	return e.evaluateSend(ctx, sid)
}

func (e *wakeExecutor) savedAddress(ctx context.Context, sid session.SessionID) (string, error) {
	var saved string
	err := dbtx.Read(ctx, e.db, func(tx *gorm.DB) error {
		var err error
		saved, err = e.m.session.PeersAddress(tx, sid)
		return err
	})
	return saved, err
}

// evaluateSend reads the saved address, queried_at and candidate notifications
// in one short read-only transaction, then checks address validity from
// memory. It chooses the maximum eligible notification number greater than the
// last successful wake number; a session that has never queried has no lower
// time bound, and created_at equal to queried_at counts as new.
func (e *wakeExecutor) evaluateSend(ctx context.Context, sid session.SessionID) (wakeSendTarget, bool) {
	last := e.m.wakeState().lastSuccessNumber(sid)
	var (
		address string
		number  int64
	)
	err := dbtx.Read(ctx, e.db, func(tx *gorm.DB) error {
		var err error
		address, err = e.m.session.PeersAddress(tx, sid)
		if err != nil {
			return err
		}
		if address == "" {
			return nil
		}
		queriedAt, hasQuery, err := wakeQueriedAt(tx, sid)
		if err != nil {
			return err
		}
		number, err = wakeEligibleNumber(tx, sid, last, queriedAt, hasQuery)
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			e.loggerOrDefault().Error("notify: wake pre-send read failed", "session", int64(sid), "error", err)
		}
		return wakeSendTarget{}, false
	}
	if address == "" || !e.address.addressValid(sid, address) {
		return wakeSendTarget{}, false
	}
	if number <= last || number <= 0 {
		return wakeSendTarget{}, false
	}
	return wakeSendTarget{Address: address, Number: number}, true
}

func wakeQueriedAt(tx *gorm.DB, sid session.SessionID) (time.Time, bool, error) {
	var rows []notifyReadRow
	if err := tx.Raw(
		`SELECT session_id, queried_at FROM notify_reads WHERE session_id = ?`,
		int64(sid),
	).Scan(&rows).Error; err != nil {
		return time.Time{}, false, err
	}
	if len(rows) == 0 || rows[0].QueriedAt == nil {
		return time.Time{}, false, nil
	}
	return *rows[0].QueriedAt, true, nil
}

func wakeEligibleNumber(tx *gorm.DB, sid session.SessionID, after int64, queriedAt time.Time, hasQuery bool) (int64, error) {
	var rows []struct {
		Number    int64     `gorm:"column:number"`
		CreatedAt time.Time `gorm:"column:created_at"`
	}
	if err := tx.Raw(
		`SELECT n.number AS number, n.created_at AS created_at
		FROM notifications n
		JOIN notification_recipients r ON r.number = n.number
		WHERE r.session_id = ? AND n.number > ?
		ORDER BY n.number DESC`,
		int64(sid), after,
	).Scan(&rows).Error; err != nil {
		return 0, err
	}
	for _, row := range rows {
		if hasQuery && row.CreatedAt.Before(queriedAt) {
			continue
		}
		return row.Number, nil
	}
	return 0, nil
}

func wakeSendErrorKind(err error) string {
	switch {
	case errors.Is(err, peers.ErrNotFound):
		return "not_found"
	case errors.Is(err, peers.ErrNotVisible):
		return "not_visible"
	case errors.Is(err, peers.ErrInboxUnwritable):
		return "inbox_unwritable"
	case errors.Is(err, peers.ErrNotRegistered):
		return "not_registered"
	default:
		return "other"
	}
}

// handleSendError logs the failure category without the address or message
// text, applies the address or wake-confirmation consequence and triggers the
// rate-limited post-error topic listing. The message is never retried here.
func (e *wakeExecutor) handleSendError(ctx context.Context, sid session.SessionID, address string, err error) {
	kind := wakeSendErrorKind(err)
	e.loggerOrDefault().Error("notify: peers wake send failed", "session", int64(sid), "kind", kind)
	state := e.m.wakeState()
	if kind == "not_found" || kind == "not_visible" {
		e.address.markAddressInvalid(sid, address)
	} else {
		state.markIneffective(sid, "send")
	}
	if ctx.Err() != nil {
		return
	}
	e.address.listAfterSendError(ctx)
}
