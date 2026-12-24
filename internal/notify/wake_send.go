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

const (
	wakeCoalesceWindow = 15 * time.Second
	// Ignoring small movements stops a real-clock read from re-arming forever.
	wakeRearmMovement = time.Millisecond
	wakeMaxRearms     = 3
)

func wakeMessage(number int64) string {
	return fmt.Sprintf("New notifications up to %d. Call notify.events with woken=%d.", number, number)
}

type wakeSendTarget struct {
	Address string
	Number  int64
}

func (e *wakeExecutor) handleSignals(ctx context.Context, signals map[session.SessionID]int64) {
	if e == nil || e.m == nil || e.m.peers == nil || len(signals) == 0 {
		return
	}
	e.signalMu.Lock()
	defer e.signalMu.Unlock()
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
		now := e.clk.Now()
		if pending, exists := state.pendingWake(sid); exists && now.Before(pending.Deadline) {
			if number > pending.Number {
				state.setPendingWake(sid, number, pending.Deadline)
			}
			continue
		}
		if e.m.effectiveSubscription(sid) {
			// Every effective signal waits in a fifteen-second coalescing
			// window, including the first signal and triggers such as startup,
			// registration, written, end, and invalidation signals.
			pending, exists := state.pendingWake(sid)
			if !exists {
				deadline := now.Add(wakeCoalesceWindow)
				state.setPendingWake(sid, number, deadline)
				e.scheduleWakeTimer(ctx, deadline)
				continue
			}
			if number > pending.Number {
				state.setPendingWake(sid, number, pending.Deadline)
			}
			continue
		}
		_, lastAt := state.lastSuccess(sid)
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

func (e *wakeExecutor) processDuePending(ctx context.Context) {
	if e == nil || e.m == nil || e.m.peers == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	e.signalMu.Lock()
	defer e.signalMu.Unlock()
	sessions := e.m.wakeState().takeDuePending(e.clk.Now())
	for _, sid := range sessions {
		if ctx.Err() != nil {
			return
		}
		e.attemptSend(ctx, sid)
	}
}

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
		rearms := 0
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
			if wakeAbsDuration(afterNow.Sub(now)) >= wakeRearmMovement && rearms < wakeMaxRearms {
				rearms++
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

func wakeAbsDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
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

func (e *wakeExecutor) prepareSend(ctx context.Context, sid session.SessionID) (wakeSendTarget, bool) {
	if _, ok := e.sendCandidate(ctx, sid, false); !ok || ctx.Err() != nil {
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

func (e *wakeExecutor) evaluateSend(ctx context.Context, sid session.SessionID) (wakeSendTarget, bool) {
	return e.sendCandidate(ctx, sid, true)
}

func (e *wakeExecutor) sendCandidate(ctx context.Context, sid session.SessionID, requireValid bool) (wakeSendTarget, bool) {
	last := e.m.wakeState().lastSuccessNumber(sid)
	var (
		address string
		numbers []int64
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
		numbers, err = wakeEligibleNumbers(tx, sid, last, queriedAt, hasQuery)
		return err
	})
	if err != nil {
		code, coded := apperr.CodeOf(err)
		if ctx.Err() == nil && (!coded || code != apperr.UnknownSession) {
			e.loggerOrDefault().Error("notify: wake pre-send read failed", "session", int64(sid), "error", err)
		}
		return wakeSendTarget{}, false
	}
	if address == "" || len(numbers) == 0 {
		return wakeSendTarget{}, false
	}
	number := wakeMaxNumber(numbers)
	if number <= last || number <= 0 {
		return wakeSendTarget{}, false
	}
	// Suppressed sends never update the last success record or consume the
	// fifteen-second quota. The written union is checked in memory after the
	// read transaction and only for an effective subscription; delivered_at is
	// not used.
	if e.m.subscriptionSuppressesWake(sid, numbers, e.clk.Now()) {
		return wakeSendTarget{}, false
	}
	if requireValid && !e.address.addressValid(sid, address) {
		return wakeSendTarget{}, false
	}
	return wakeSendTarget{Address: address, Number: number}, true
}

func wakeMaxNumber(numbers []int64) int64 {
	var max int64
	for _, number := range numbers {
		if number > max {
			max = number
		}
	}
	return max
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

func wakeEligibleNumbers(tx *gorm.DB, sid session.SessionID, after int64, queriedAt time.Time, hasQuery bool) ([]int64, error) {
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
		return nil, err
	}
	numbers := make([]int64, 0, len(rows))
	for _, row := range rows {
		if hasQuery && row.CreatedAt.Before(queriedAt) {
			continue
		}
		numbers = append(numbers, row.Number)
	}
	return numbers, nil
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
