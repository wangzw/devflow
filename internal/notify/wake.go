package notify

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	wakeWorkerName    = "notify-wake"
	wakeSelfReadEvery = time.Minute
)

type wakeExecutor struct {
	m      *module
	db     *gorm.DB
	clk    clock.Clock
	loop   *worker.Loop
	logger *slog.Logger

	address *wakeAddressState

	mu                    sync.Mutex
	started               bool
	starting              bool
	stopped               bool
	cancel                context.CancelFunc
	startWG               sync.WaitGroup
	watcherWG             sync.WaitGroup
	timerWG               sync.WaitGroup
	scannedMax            int64
	registrationInstalled bool
	registrationPending   bool
	backfillPending       bool
	sendGateOpen          bool
	unboundPending        []string
	backfillQueue         []subscriptionBackfillRequest
	ctx                   context.Context

	deliverSignals func(ctx context.Context, signals map[session.SessionID]int64)
	signalMu       sync.Mutex
}

var _ background = (*wakeExecutor)(nil)

func newWakeExecutor(m *module) *wakeExecutor {
	clk := m.clock
	if clk == nil {
		clk = clock.Real()
	}
	e := &wakeExecutor{
		m:       m,
		db:      m.db,
		clk:     clk,
		logger:  m.logger,
		address: m.wakeAddresses(),
	}
	e.loop = worker.New(clk, worker.Options{
		Name:  wakeWorkerName,
		Every: wakeSelfReadEvery,
	}, e.run)
	e.deliverSignals = e.handleSignals
	if e.address != nil {
		e.address.setUnboundSink(e.enqueueUnbound)
	}
	return e
}

func (e *wakeExecutor) changedChannel() <-chan struct{} {
	if e == nil || e.m == nil || e.m.changelogLog == nil {
		return nil
	}
	return e.m.changelogLog.Changed(streamNotifications)
}

func (e *wakeExecutor) watchChanged(ctx context.Context, changed <-chan struct{}) {
	defer e.watcherWG.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
		if ctx.Err() != nil {
			return
		}
		changed = e.changedChannel()
		if changed == nil {
			return
		}
		e.loop.Wake()
	}
}

func (e *wakeExecutor) Start(ctx context.Context) {
	e.installRegistration()
	e.mu.Lock()
	if e.started || e.stopped {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.starting = true
	e.startWG.Add(1)
	runCtx, cancel := context.WithCancel(ctx)
	e.cancel = cancel
	e.ctx = runCtx
	if logger := log.FromContext(runCtx); logger != nil {
		e.logger = logger
	}
	e.mu.Unlock()
	defer e.startWG.Done()

	baseline, err := e.readMaxNotificationNumber(runCtx)
	if err != nil && runCtx.Err() == nil {
		e.loggerOrDefault().Error("notify: wake baseline read failed", "error", err)
	}

	e.mu.Lock()
	if e.stopped {
		e.starting = false
		e.mu.Unlock()
		return
	}
	e.scannedMax = baseline
	e.starting = false
	changed := e.changedChannel()
	e.loop.Start(runCtx)
	if changed != nil {
		e.watcherWG.Add(1)
		go e.watchChanged(runCtx, changed)
	}
	e.mu.Unlock()
}

func (e *wakeExecutor) Stop() {
	e.mu.Lock()
	e.stopped = true
	e.backfillQueue = nil
	cancel := e.cancel
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	e.startWG.Wait()
	e.watcherWG.Wait()
	e.loop.Stop()
	e.timerWG.Wait()
}

func (e *wakeExecutor) Idle() bool {
	e.mu.Lock()
	starting := e.starting
	stopped := e.stopped
	pending := e.registrationPending && !stopped
	unbound := len(e.unboundPending) > 0 && !stopped
	backfill := e.started && len(e.backfillQueue) > 0 && !stopped
	e.mu.Unlock()
	if starting || pending || unbound || backfill {
		return false
	}
	if !stopped && e.address != nil && e.address.hasActiveListing() {
		return false
	}
	if !stopped && e.m.wakeState().hasDuePending(e.clk.Now()) {
		return false
	}
	return e.loop.Idle()
}

func (e *wakeExecutor) enqueueUnbound(addresses []string) {
	if e == nil || len(addresses) == 0 {
		return
	}
	e.mu.Lock()
	if e.stopped {
		e.mu.Unlock()
		return
	}
	e.unboundPending = append(e.unboundPending, addresses...)
	e.mu.Unlock()
	e.loop.Wake()
}

func (e *wakeExecutor) reportPendingUnbound(ctx context.Context) {
	if e == nil || e.address == nil {
		return
	}
	e.mu.Lock()
	addresses := e.unboundPending
	e.unboundPending = nil
	stopped := e.stopped
	e.mu.Unlock()
	if stopped || len(addresses) == 0 || ctx.Err() != nil {
		return
	}
	e.address.reportUnbound(ctx, addresses)
}

func (e *wakeExecutor) loggerOrDefault() *slog.Logger {
	e.mu.Lock()
	logger := e.logger
	e.mu.Unlock()
	if logger == nil {
		return slog.Default()
	}
	return logger
}

func (e *wakeExecutor) readMaxNotificationNumber(ctx context.Context) (int64, error) {
	var number int64
	err := dbtx.Read(ctx, e.db, func(tx *gorm.DB) error {
		var err error
		number, err = maxNumber(tx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return number, nil
}

func (e *wakeExecutor) run(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	e.checkMissedRegistration()
	e.handleRegistration(ctx)
	if ctx.Err() != nil {
		return nil
	}
	e.reportPendingUnbound(ctx)
	if ctx.Err() != nil {
		return nil
	}
	e.processSubscriptionBackfills(ctx)
	if ctx.Err() != nil {
		return nil
	}
	signals, err := e.scan(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	if len(signals) > 0 && e.deliverSignals != nil {
		e.deliverSignals(ctx, signals)
	}
	if ctx.Err() != nil {
		return nil
	}
	e.processDuePending(ctx)
	return nil
}

func (e *wakeExecutor) scan(ctx context.Context) (map[session.SessionID]int64, error) {
	e.mu.Lock()
	after := e.scannedMax
	e.mu.Unlock()

	signals := make(map[session.SessionID]int64)
	var maximum int64
	err := dbtx.Read(ctx, e.db, func(tx *gorm.DB) error {
		var rows []struct {
			SessionID session.SessionID `gorm:"column:session_id"`
			Number    int64             `gorm:"column:number"`
		}
		if err := tx.Raw(
			`SELECT r.session_id, n.number
			FROM notifications n
			JOIN notification_recipients r ON r.number = n.number
			WHERE n.number > ?
			ORDER BY n.number ASC, r.session_id ASC`,
			after,
		).Scan(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if row.Number > maximum {
				maximum = row.Number
			}
			if row.Number > signals[row.SessionID] {
				signals[row.SessionID] = row.Number
			}
		}
		current, err := maxNumber(tx)
		if err != nil {
			return err
		}
		if current > maximum {
			maximum = current
		}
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
