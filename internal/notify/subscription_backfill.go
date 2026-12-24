package notify

import (
	"context"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

type subscriptionBackfillRequest struct {
	session session.SessionID
	number  int64
	query   bool
}

// subscriptionBackfillNumber returns the highest notification number sent to
// sid whose created_at is at or after its queried_at, or the highest number
// sent to an unqueried session. It reads only notifications,
// notification_recipients and notify_reads.
func (e *wakeExecutor) subscriptionBackfillNumber(ctx context.Context, sid session.SessionID) (int64, error) {
	var number int64
	err := dbtx.Read(ctx, e.db, func(tx *gorm.DB) error {
		queriedAt, hasQuery, err := wakeQueriedAt(tx, sid)
		if err != nil {
			return err
		}
		numbers, err := wakeEligibleNumbers(tx, sid, 0, queriedAt, hasQuery)
		if err != nil {
			return err
		}
		number = wakeMaxNumber(numbers)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return number, nil
}

func (e *wakeExecutor) enqueueSubscriptionBackfillQuery(sid session.SessionID) {
	e.enqueueSubscriptionBackfillRequest(subscriptionBackfillRequest{session: sid, query: true})
}

func (e *wakeExecutor) enqueueSubscriptionBackfillRequest(req subscriptionBackfillRequest) {
	if e == nil {
		return
	}
	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		return
	}
	e.backfillQueue = append(e.backfillQueue, req)
	e.mu.Unlock()
	if e.loop != nil {
		e.loop.Wake()
	}
}

func (e *wakeExecutor) takeSubscriptionBackfills() []subscriptionBackfillRequest {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.backfillQueue) == 0 {
		return nil
	}
	queue := e.backfillQueue
	e.backfillQueue = nil
	return queue
}

func (e *wakeExecutor) processSubscriptionBackfills(ctx context.Context) {
	if e == nil || e.m == nil || ctx == nil || ctx.Err() != nil {
		return
	}
	for _, req := range e.takeSubscriptionBackfills() {
		if ctx.Err() != nil {
			return
		}
		number := req.number
		if req.query {
			var err error
			number, err = e.subscriptionBackfillNumber(ctx, req.session)
			if err != nil {
				if ctx.Err() == nil {
					e.loggerOrDefault().Error("notify: subscription wake backfill read failed",
						"session", int64(req.session), "error", err)
				}
				continue
			}
		}
		if number <= 0 || e.deliverSignals == nil {
			continue
		}
		e.deliverSignals(ctx, map[session.SessionID]int64{req.session: number})
	}
}

// backfillSubscriptionNow queries the backfill number immediately after a
// trigger releases the session state lock and hands a non-zero result to the
// wake executor's signal handler.
func (e *wakeExecutor) backfillSubscriptionNow(sid session.SessionID) {
	if e == nil || e.m == nil {
		return
	}
	e.mu.Lock()
	stopped := e.stopped
	ctx := e.ctx
	e.mu.Unlock()
	if stopped {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	number, err := e.subscriptionBackfillNumber(ctx, sid)
	if err != nil {
		if ctx.Err() == nil {
			e.loggerOrDefault().Error("notify: subscription wake backfill read failed",
				"session", int64(sid), "error", err)
		}
		return
	}
	if number <= 0 || ctx.Err() != nil || e.deliverSignals == nil {
		return
	}
	e.mu.Lock()
	stopped = e.stopped
	e.mu.Unlock()
	if stopped {
		return
	}
	e.deliverSignals(ctx, map[session.SessionID]int64{sid: number})
}

// dispatchSubscriptionWakeBackfill runs a backfill trigger outside the
// session state lock. While the session is inside a notify.events write
// transaction, the trigger waits in the session state and runs after the
// transaction ends, whether it commits or rolls back.
func (m *module) dispatchSubscriptionWakeBackfill(st *sessionSubscriptionState, sid session.SessionID, deferred bool) {
	if m == nil || st == nil {
		return
	}
	st.mu.Lock()
	if st.queryTxDepth > 0 {
		st.pendingBackfills++
		st.mu.Unlock()
		return
	}
	callback := m.subscriptionWakeBackfill
	if deferred && m.subscriptionWakeBackfillDeferred != nil {
		callback = m.subscriptionWakeBackfillDeferred
	}
	st.mu.Unlock()
	if callback != nil {
		callback(sid)
	}
}

func (m *module) beginSubscriptionQueryTx(sid session.SessionID) bool {
	if m == nil {
		return false
	}
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return false
	}
	st.mu.Lock()
	st.queryTxDepth++
	st.mu.Unlock()
	return true
}

func (m *module) endSubscriptionQueryTx(sid session.SessionID) {
	if m == nil {
		return
	}
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return
	}
	st.mu.Lock()
	if st.queryTxDepth > 0 {
		st.queryTxDepth--
	}
	var pending int
	if st.queryTxDepth == 0 {
		pending = st.pendingBackfills
		st.pendingBackfills = 0
	}
	callback := m.subscriptionWakeBackfill
	st.mu.Unlock()
	if callback == nil {
		return
	}
	for range pending {
		callback(sid)
	}
}
