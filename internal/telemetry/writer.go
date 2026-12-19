package telemetry

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

const (
	writerInterval       = 5 * time.Second
	batchMinRecords      = 20
	batchSlowThreshold   = 50 * time.Millisecond
	batchFastRounds      = 3
	batchGap             = 100 * time.Millisecond
	stopDrainLimit       = 5 * time.Second
	stopFinalWriteBudget = 500 * time.Millisecond
	stopWriteMargin      = 250 * time.Millisecond
	cleanupStateReadWait = 5 * time.Second
)

type batchStoreFunc func(tx *gorm.DB, batch Batch, cached map[string]RunID) (WriteResult, error)

type writer struct {
	receiver      *receiver
	db            *gorm.DB
	clk           clock.Clock
	logger        *slog.Logger
	retention     time.Duration
	store         batchStoreFunc
	runCache      *lruCache[RunID]
	onWait        func(time.Duration)
	onRound       func(bool)
	onWakeIgnored func()

	wakeCh chan struct{}
	stopCh chan struct{}
	done   chan struct{}

	stateMu     sync.Mutex
	startCalled bool
	started     bool
	stopped     bool
	exited      bool
	running     bool
	wakePending bool
	waitUntil   time.Time
	waitingGap  bool

	stopOnce         sync.Once
	stopMu           sync.Mutex
	stopRequested    bool
	stopDeadline     time.Time
	stopRealDeadline time.Time
	drainTimer       <-chan time.Time
	stopTimer        <-chan time.Time
	stopRealTimer    *time.Timer
	stopWriteCtx     context.Context
	stopWriteCancel  context.CancelFunc
	drainCtx         context.Context
	drainCancel      context.CancelFunc

	batchLimit int
	fastRounds int

	cleanupTurn   bool
	cleanupLoaded bool
	cleanupState  CleanupState
	nextCleanupAt time.Time
	cleanupRound  *CleanupRound
	cleanupWait   time.Time

	watermarkInitDone  bool
	watermarkInitWait  time.Time
	watermarkCandidate cleanupWatermarkCandidate

	ledger             ledger.Service
	links              linkTable
	ledgerSeq          int64
	ledgerRetryAt      time.Time
	pendingLedger      *ledgerRecompute
	ledgerBlocked      bool
	ledgerSynced       bool
	ledgerPending      bool
	ledgerCheckPending bool
}

func newWriter(r *receiver, retention time.Duration, led ledger.Service) *writer {
	if retention <= 0 {
		retention = DefaultRetention
	}
	stopWriteCtx, stopWriteCancel := context.WithCancel(context.Background())
	drainCtx, drainCancel := context.WithCancel(context.Background())
	w := &writer{
		receiver:        r,
		db:              r.db,
		clk:             r.clk,
		logger:          r.logger,
		retention:       retention,
		store:           StoreBatch,
		runCache:        newLRUCache[RunID](runCacheMax),
		ledger:          led,
		links:           make(linkTable),
		wakeCh:          make(chan struct{}, 1),
		stopCh:          make(chan struct{}),
		done:            make(chan struct{}),
		batchLimit:      batchMaxRecords,
		stopWriteCtx:    stopWriteCtx,
		stopWriteCancel: stopWriteCancel,
		drainCtx:        drainCtx,
		drainCancel:     drainCancel,
	}
	r.attachWriter(w)
	return w
}

func (w *writer) setLedgerSynced(synced bool) {
	w.stateMu.Lock()
	w.ledgerSynced = synced
	w.stateMu.Unlock()
}

func (w *writer) setLedgerPending(pending bool) {
	w.stateMu.Lock()
	w.ledgerPending = pending
	w.stateMu.Unlock()
}

func (w *writer) setLedgerCheckPending(pending bool) {
	w.stateMu.Lock()
	w.ledgerCheckPending = pending
	w.stateMu.Unlock()
}

// Start begins the writer loop. It does not wait for the first round.
func (w *writer) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	w.stateMu.Lock()
	if w.startCalled {
		w.stateMu.Unlock()
		panic("telemetry: writer Start called more than once")
	}
	w.startCalled = true
	if w.stopped {
		w.exited = true
		close(w.done)
		w.stateMu.Unlock()
		w.releaseStopResources()
		return
	}
	w.started = true
	w.stateMu.Unlock()

	go w.loop()
	go w.watchStopDeadline()
	go func() {
		select {
		case <-ctx.Done():
			w.requestStop()
		case <-w.done:
		}
	}()
}

func (w *writer) watchStopDeadline() {
	select {
	case <-w.stopCh:
	case <-w.done:
		return
	}
	w.stopMu.Lock()
	drainTimer := w.drainTimer
	stopTimer := w.stopTimer
	w.stopMu.Unlock()
	if drainTimer != nil {
		select {
		case <-drainTimer:
			w.drainCancel()
		case <-w.done:
			return
		}
	}
	if stopTimer != nil {
		select {
		case <-stopTimer:
			w.stopWriteCancel()
		case <-w.done:
		}
	}
}

// Stop asks the writer to drain queued telemetry for at most five seconds and
// waits until the loop returns or ctx ends.
func (w *writer) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	w.stateMu.Lock()
	started := w.started
	w.stateMu.Unlock()
	w.requestStop()
	if !started {
		w.releaseStopResources()
		return nil
	}
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *writer) requestStop() {
	w.stopOnce.Do(func() {
		nowReal := time.Now()
		w.stopMu.Lock()
		w.stopRequested = true
		w.stopDeadline = w.clk.Now().Add(stopDrainLimit)
		w.stopRealDeadline = nowReal.Add(stopDrainLimit - stopWriteMargin)
		w.drainTimer = w.clk.After(stopDrainLimit - stopFinalWriteBudget)
		w.stopTimer = w.clk.After(stopDrainLimit)
		realDrainBudget := stopDrainLimit - stopFinalWriteBudget - stopWriteMargin
		if realDrainBudget < 0 {
			realDrainBudget = 0
		}
		w.stopRealTimer = time.AfterFunc(realDrainBudget, func() {
			w.stopWriteCancel()
			w.drainCancel()
		})
		w.receiver.markStopping()
		w.stateMu.Lock()
		w.stopped = true
		w.stateMu.Unlock()
		w.stopMu.Unlock()
		close(w.stopCh)
		w.wake()
	})
}

func (w *writer) releaseStopResources() {
	w.stopMu.Lock()
	timer := w.stopRealTimer
	w.stopRealTimer = nil
	w.stopMu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	w.stopWriteCancel()
	w.drainCancel()
}

func (w *writer) stopping() bool {
	w.stopMu.Lock()
	defer w.stopMu.Unlock()
	return w.stopRequested
}

func (w *writer) deadline() time.Time {
	w.stopMu.Lock()
	defer w.stopMu.Unlock()
	return w.stopDeadline
}

func (w *writer) drainDeadline() time.Time {
	return w.deadline().Add(-stopFinalWriteBudget)
}

// finalWriteBudget returns the time left for the final drop-count write: the
// smaller of the real and logical stop deadlines, without the drain reservation.
func (w *writer) finalWriteBudget() time.Duration {
	nowReal := time.Now()
	w.stopMu.Lock()
	realDeadline := w.stopRealDeadline
	logicalDeadline := w.stopDeadline
	w.stopMu.Unlock()
	var budget time.Duration
	set := false
	if !realDeadline.IsZero() {
		budget = realDeadline.Sub(nowReal)
		set = true
	}
	if !logicalDeadline.IsZero() {
		remaining := logicalDeadline.Sub(w.clk.Now())
		if !set || remaining < budget {
			budget = remaining
		}
	}
	if !set {
		return 0
	}
	return budget
}

func (w *writer) setRunning(running bool) {
	w.stateMu.Lock()
	w.running = running
	w.stateMu.Unlock()
}

func (w *writer) setWaiting(until time.Time, gap bool) {
	w.stateMu.Lock()
	w.running = false
	w.waitUntil = until
	w.waitingGap = gap
	w.stateMu.Unlock()
}

// Idle reports whether the writer has no work that can run immediately.
func (w *writer) Idle() bool {
	if w.receiver != nil {
		w.receiver.mu.Lock()
		defer w.receiver.mu.Unlock()
	}
	w.stateMu.Lock()
	started, stopped, exited, running := w.started, w.stopped, w.exited, w.running
	ledgerSynced, ledgerPending, ledgerCheckPending := w.ledgerSynced, w.ledgerPending, w.ledgerCheckPending
	wakePending := w.wakePending
	channelPending := len(w.wakeCh) > 0
	waitUntil, waitingGap := w.waitUntil, w.waitingGap
	w.stateMu.Unlock()
	if !started || exited {
		return true
	}
	if running || stopped {
		return false
	}
	if !ledgerSynced || ledgerPending || ledgerCheckPending {
		return false
	}
	if waitUntil.IsZero() || !waitUntil.After(w.clk.Now()) {
		return false
	}
	if waitingGap {
		return true
	}
	if wakePending || channelPending {
		return false
	}
	if w.receiver != nil && w.receiver.state.queueThresholdReachedLocked() {
		return false
	}
	return true
}

func (w *writer) wake() {
	w.stateMu.Lock()
	w.wakePending = true
	w.stateMu.Unlock()
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (w *writer) wakeRunning() {
	w.stateMu.Lock()
	w.running = true
	w.wakePending = false
	w.stateMu.Unlock()
}

func (w *writer) loop() {
	defer func() {
		w.stateMu.Lock()
		w.exited = true
		w.stateMu.Unlock()
		close(w.done)
		w.releaseStopResources()
	}()
	for {
		if w.stopping() {
			w.drain()
			return
		}
		w.setRunning(true)
		wrote := w.runRound(false)
		if w.stopping() {
			w.drain()
			return
		}
		if wrote && !w.waitGap() {
			w.drain()
			return
		}
		if w.stopping() {
			w.drain()
			return
		}
		if w.hasImmediateWork() {
			continue
		}
		if !w.waitForWork() {
			w.drain()
			return
		}
	}
}

func (w *writer) noteWait(d time.Duration) {
	if w.onWait != nil {
		w.onWait(d)
	}
}

func (w *writer) waitGap() bool {
	now := w.clk.Now()
	timer := w.clk.After(batchGap)
	w.setWaiting(now.Add(batchGap), true)
	w.noteWait(batchGap)
	select {
	case <-w.stopCh:
		return false
	case <-timer:
		w.setRunning(true)
		return true
	}
}

func (w *writer) waitForWork() bool {
	now := w.clk.Now()
	wait := writerInterval
	if w.watermarkInitWaiting(now) {
		if remaining := w.watermarkInitWait.Sub(now); remaining < wait {
			wait = remaining
		}
	}
	timer := w.clk.After(wait)
	w.setWaiting(now.Add(wait), false)
	w.noteWait(wait)
	ignoredWake := false
	for {
		if ignoredWake {
			ignoredWake = false
			if w.onWakeIgnored != nil {
				w.onWakeIgnored()
			}
		}
		select {
		case <-w.stopCh:
			return false
		case <-w.wakeCh:
			if w.stopping() {
				return false
			}
			if w.watermarkInitWaiting(w.clk.Now()) {
				w.stateMu.Lock()
				w.wakePending = false
				w.stateMu.Unlock()
				ignoredWake = true
				continue
			}
			w.wakeRunning()
			return true
		case <-timer:
			w.setRunning(true)
			return true
		}
	}
}

func (w *writer) watermarkInitWaiting(now time.Time) bool {
	return !w.watermarkInitDone && !w.watermarkCandidate.known && !w.watermarkInitWait.IsZero() && now.Before(w.watermarkInitWait)
}

func (w *writer) cleanupDue(now time.Time) bool {
	if !w.watermarkInitDone {
		return false
	}
	return w.cleanupRound != nil || (w.cleanupLoaded && !now.Before(w.nextCleanupAt))
}

func (w *writer) hasImmediateWork() bool {
	now := w.clk.Now()
	if !w.watermarkInitDone && !w.watermarkCandidate.known {
		return !w.watermarkInitWaiting(now)
	}
	w.stateMu.Lock()
	synced, pending, checkPending := w.ledgerSynced, w.ledgerPending, w.ledgerCheckPending
	w.stateMu.Unlock()
	retryDue := w.ledgerRetryAt.IsZero() || !now.Before(w.ledgerRetryAt)
	if !synced || pending || (checkPending && w.ledgerBlocked) {
		return retryDue
	}
	if checkPending && retryDue {
		return true
	}
	if w.cleanupDue(now) {
		return true
	}
	w.receiver.mu.Lock()
	defer w.receiver.mu.Unlock()
	return w.receiver.state.queueThresholdReachedLocked()
}

func (w *writer) attributionReady() bool {
	return w.ledgerSynced && !w.ledgerBlocked && w.pendingLedger == nil
}

func (w *writer) runRound(drain bool) bool {
	if w.onRound != nil {
		w.onRound(drain)
	}
	if !drain {
		if !w.ensureWatermarkInitialized(w.clk.Now()) {
			return false
		}
		w.ensureCleanupLoaded(w.clk.Now())
		w.recheckStaging()
		wrote, proceed := w.syncLedgerChanges(w.stopWriteCtx)
		if wrote {
			return true
		}
		if !proceed {
			return false
		}
		// Run at most one cleanup batch between telemetry batches so a steady
		// stream of records cannot starve cleanup.
		if w.cleanupDue(w.clk.Now()) && w.cleanupTurn {
			w.cleanupTurn = false
			return w.runCleanupStep()
		}
	} else if !w.attributionReady() {
		return false
	}
	records, drops := w.takeWork()
	if len(records) > 0 || len(drops) > 0 {
		w.writeWork(w.stopWriteCtx, records, drops)
		if !drain {
			w.cleanupTurn = true
		}
		return true
	}
	if !drain {
		w.cleanupTurn = false
		return w.runCleanupStep()
	}
	return false
}

func (w *writer) recheckStaging() {
	w.receiver.mu.Lock()
	keys := w.receiver.state.stagingKeysLocked()
	w.receiver.mu.Unlock()
	if len(keys) == 0 {
		return
	}
	found := make(map[string]session.SessionID, len(keys))
	err := dbtx.Read(w.stopWriteCtx, w.db, func(tx *gorm.DB) error {
		for _, key := range keys {
			id, ok, lookupErr := w.receiver.sessions.ByKey(tx, key)
			if lookupErr != nil {
				return lookupErr
			}
			if ok && id != 0 {
				found[key] = id
			}
		}
		return nil
	})
	now := w.clk.Now()
	w.receiver.mu.Lock()
	if err != nil {
		w.receiver.state.pruneStagingLocked(now)
		w.receiver.mu.Unlock()
		w.logger.Warn("telemetry staging lookup failed", "error", redactSessionKeys(err.Error(), keys))
		return
	}
	w.receiver.state.resolveStagedLocked(now, found)
	w.receiver.mu.Unlock()
}

func (w *writer) takeWork() ([]queuedRecord, []DropCount) {
	w.receiver.mu.Lock()
	defer w.receiver.mu.Unlock()
	records := w.receiver.state.takeBatchLocked(w.batchLimit, batchMaxBytes)
	drops := w.receiver.state.drops.take()
	return records, drops
}

func (w *writer) writeWork(ctx context.Context, records []queuedRecord, drops []DropCount) {
	cached := w.runCache.snapshot()
	start := w.clk.Now()
	var (
		batch    Batch
		updates  map[string]session.SessionID
		missing  []string
		lookupOK bool
		result   WriteResult
	)
	err := dbtx.WriteWithLockWait(ctx, w.db, 0, func(tx *gorm.DB) error {
		var prepErr error
		batch, updates, missing, prepErr = w.prepareBatch(tx, records, drops)
		if prepErr != nil {
			return prepErr
		}
		batch.Links = w.links
		lookupOK = true
		var storeErr error
		result, storeErr = w.store(tx, batch, cached)
		return storeErr
	})
	elapsed := w.clk.Now().Sub(start)
	w.adjustBatchLimit(elapsed)
	if lookupOK {
		w.applySessionUpdates(updates, missing)
	}
	if err != nil {
		if !lookupOK {
			batch = batchFromRecords(records, drops)
		}
		if ctx.Err() != nil && w.stopping() {
			w.recordStoppedFailure(batch, elapsed, err)
		} else {
			w.recordFailure(batch, elapsed, err)
		}
		return
	}
	for _, key := range batchKeys(batch) {
		_, _ = w.runCache.get(key)
	}
	for key, id := range result.NewRuns {
		if id != 0 {
			w.runCache.put(key, id)
		}
	}
	w.logger.Info("telemetry batch written",
		"events", len(batch.Events),
		"points", len(batch.Points),
		"drops", dropSummary(batch.Drops),
		"duration", elapsed,
	)
}

func (w *writer) prepareBatch(tx *gorm.DB, records []queuedRecord, drops []DropCount) (Batch, map[string]session.SessionID, []string, error) {
	keys := make([]string, 0)
	seen := make(map[string]struct{}, len(records))
	for _, record := range records {
		if _, ok := seen[record.key]; ok {
			continue
		}
		seen[record.key] = struct{}{}
		keys = append(keys, record.key)
	}
	if len(keys) == 0 {
		return batchFromRecords(records, drops), nil, nil, nil
	}
	current := make(map[string]session.SessionID, len(keys))
	updates := make(map[string]session.SessionID, len(keys))
	missingSet := make(map[string]struct{})
	var missing []string
	for _, key := range keys {
		id, ok, err := w.receiver.sessions.ByKey(tx, key)
		if err != nil {
			return Batch{}, nil, nil, err
		}
		if !ok || id == 0 {
			missingSet[key] = struct{}{}
			missing = append(missing, key)
			continue
		}
		current[key] = id
		updates[key] = id
	}
	if len(missing) == 0 {
		for i := range records {
			records[i].sessionID = current[records[i].key]
		}
		return batchFromRecords(records, drops), updates, nil, nil
	}
	kept := make([]queuedRecord, 0, len(records))
	missingRecords := 0
	for _, record := range records {
		if _, gone := missingSet[record.key]; gone {
			missingRecords++
			continue
		}
		record.sessionID = current[record.key]
		kept = append(kept, record)
	}
	if missingRecords > 0 {
		updatedDrops := append([]DropCount(nil), drops...)
		updatedDrops = append(updatedDrops, DropCount{At: w.clk.Now(), Reason: dropUnregistered, Records: missingRecords})
		drops = updatedDrops
	}
	return batchFromRecords(kept, drops), updates, missing, nil
}

func (w *writer) applySessionUpdates(updates map[string]session.SessionID, missing []string) {
	if len(updates) == 0 && len(missing) == 0 {
		return
	}
	r := w.receiver
	r.mu.Lock()
	for key, id := range updates {
		r.state.sessions.put(key, id)
	}
	for _, key := range missing {
		r.state.sessions.remove(key)
	}
	r.mu.Unlock()
}

func (w *writer) recordFailure(batch Batch, elapsed time.Duration, err error) {
	failed := len(batch.Events) + len(batch.Points)
	summary := dropSummary(batch.Drops)
	if failed > 0 {
		summary[dropWriteFailed] += failed
	}
	safeErr := redactSessionKeys(err.Error(), batchKeys(batch))
	w.logger.Warn("telemetry batch write failed",
		"events", len(batch.Events),
		"points", len(batch.Points),
		"drops", summary,
		"duration", elapsed,
		"error", safeErr,
	)
	now := w.clk.Now()
	w.receiver.mu.Lock()
	w.receiver.state.drops.restore(batch.Drops)
	if failed > 0 {
		w.receiver.state.drops.add(now, dropWriteFailed, failed)
	}
	w.receiver.mu.Unlock()
}

func (w *writer) recordStoppedFailure(batch Batch, elapsed time.Duration, err error) {
	failed := len(batch.Events) + len(batch.Points)
	summary := dropSummary(batch.Drops)
	if failed > 0 {
		summary[dropStopped] += failed
	}
	w.logger.Warn("telemetry batch write interrupted during stop",
		"events", len(batch.Events),
		"points", len(batch.Points),
		"drops", summary,
		"duration", elapsed,
		"error", redactSessionKeys(err.Error(), batchKeys(batch)),
	)
	now := w.clk.Now()
	w.receiver.mu.Lock()
	w.receiver.state.drops.restore(batch.Drops)
	if failed > 0 {
		w.receiver.state.drops.add(now, dropStopped, failed)
	}
	w.receiver.mu.Unlock()
}

func (w *writer) adjustBatchLimit(elapsed time.Duration) {
	if elapsed > batchSlowThreshold {
		w.batchLimit /= 2
		if w.batchLimit < batchMinRecords {
			w.batchLimit = batchMinRecords
		}
		w.fastRounds = 0
		return
	}
	w.fastRounds++
	if w.fastRounds < batchFastRounds {
		return
	}
	w.fastRounds = 0
	if w.batchLimit < batchMaxRecords {
		w.batchLimit *= 2
		if w.batchLimit > batchMaxRecords {
			w.batchLimit = batchMaxRecords
		}
	}
}

func batchKeys(batch Batch) []string {
	keys := make([]string, 0, len(batch.Events)+len(batch.Points))
	seen := make(map[string]struct{}, len(batch.Events)+len(batch.Points))
	add := func(key string) {
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	for _, event := range batch.Events {
		add(event.Key)
	}
	for _, point := range batch.Points {
		add(point.Key)
	}
	return keys
}

func dropSummary(drops []DropCount) map[string]int {
	summary := make(map[string]int)
	for _, drop := range drops {
		summary[drop.Reason] += drop.Records
	}
	return summary
}

// ensureWatermarkInitialized initializes cleaned_until before the first batch.
// It reports whether the round may write telemetry: once the upgrade-time
// candidate is captured, retries reuse it and writes may continue.
func (w *writer) ensureWatermarkInitialized(now time.Time) bool {
	if w.watermarkInitDone {
		return true
	}
	if !w.watermarkInitWait.IsZero() && now.Before(w.watermarkInitWait) {
		return w.watermarkCandidate.known
	}
	err := dbtx.WriteWithLockWait(w.stopWriteCtx, w.db, 0, func(tx *gorm.DB) error {
		candidate, _, initErr := initializeCleanupWatermarkCandidate(tx, w.watermarkCandidate)
		w.watermarkCandidate = candidate
		return initErr
	})
	if err != nil {
		w.logger.Warn("telemetry cleanup watermark initialization failed", "error", err)
		w.watermarkInitWait = now.Add(cleanupStateReadWait)
		return w.watermarkCandidate.known
	}
	w.watermarkInitDone = true
	return true
}

func (w *writer) ensureCleanupLoaded(now time.Time) {
	if w.cleanupLoaded {
		return
	}
	if !w.cleanupWait.IsZero() && now.Before(w.cleanupWait) {
		return
	}
	var state CleanupState
	err := dbtx.Read(w.stopWriteCtx, w.db, func(tx *gorm.DB) error {
		var loadErr error
		state, loadErr = LoadCleanupState(tx)
		return loadErr
	})
	if err != nil {
		w.logger.Warn("telemetry cleanup state read failed", "error", err)
		w.cleanupWait = now.Add(cleanupStateReadWait)
		return
	}
	w.cleanupState = state
	w.cleanupLoaded = true
	w.nextCleanupAt = NextCleanupAt(state, w.retention, now)
}

func (w *writer) runCleanupStep() bool {
	if !w.watermarkInitDone || !w.cleanupLoaded {
		return false
	}
	now := w.clk.Now()
	if now.Before(w.nextCleanupAt) {
		return false
	}
	if w.cleanupRound == nil {
		round, err := StartCleanupRound(now, w.retention)
		if err != nil {
			w.logger.Error("telemetry cleanup cannot start", "error", err)
			w.nextCleanupAt = now.Add(CleanupRetryDelay)
			return false
		}
		w.cleanupRound = round
	}
	result, err := w.cleanupRound.Step(w.stopWriteCtx, w.db, now)
	if err != nil {
		w.logger.Warn("telemetry cleanup step failed", "error", err)
		w.cleanupRound = nil
		w.nextCleanupAt = now.Add(CleanupRetryDelay)
		return true
	}
	if result.Done {
		w.cleanupState = CleanupState{
			LastCleanupAt: normalizeTime(now),
			Retention:     w.retention,
			Found:         true,
		}
		w.cleanupRound = nil
		w.nextCleanupAt = NextCleanupAt(w.cleanupState, w.retention, now)
		w.logger.Info("telemetry cleanup completed",
			"deleted_events", result.DeletedEvents,
			"deleted_points", result.DeletedPoints,
			"deleted_runs", result.DeletedRuns,
		)
		return true
	}
	if !result.NextRoundAt.IsZero() {
		w.nextCleanupAt = result.NextRoundAt
		w.cleanupRound = nil
		return true
	}
	return true
}

func (w *writer) drain() {
	w.setRunning(true)
	defer w.setRunning(false)
	deadline := w.drainDeadline()
	for {
		now := w.clk.Now()
		if !now.Before(deadline) || w.drainCtx.Err() != nil {
			break
		}
		if !w.attributionReady() || !w.hasQueuedRecords() {
			break
		}
		records, drops := w.takeWork()
		if len(records) == 0 && len(drops) == 0 {
			break
		}
		w.writeWork(w.drainCtx, records, drops)
		if !w.hasQueuedRecords() {
			break
		}
		remaining := deadline.Sub(w.clk.Now())
		if remaining <= 0 {
			break
		}
		wait := batchGap
		if remaining < wait {
			wait = remaining
		}
		timer := w.clk.After(wait)
		select {
		case <-w.drainCtx.Done():
		case <-timer:
		}
	}
	w.finishStopped()
}

func (w *writer) hasQueuedRecords() bool {
	w.receiver.mu.Lock()
	defer w.receiver.mu.Unlock()
	return len(w.receiver.state.queue) > 0
}

func (w *writer) finishStopped() {
	now := w.clk.Now()
	w.receiver.mu.Lock()
	remaining := w.receiver.state.dropAllLocked(now)
	drops := w.receiver.state.drops.take()
	w.receiver.mu.Unlock()
	if remaining > 0 {
		w.logger.Warn("telemetry stopped with undrained records", "records", remaining, "reason", dropStopped)
	}
	if len(drops) == 0 {
		return
	}
	summary := dropSummary(drops)
	budget := w.finalWriteBudget()
	if budget <= 0 {
		w.logger.Warn("telemetry stop drop count skipped after deadline", "drops", summary)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	batch := Batch{Drops: drops}
	cached := w.runCache.snapshot()
	start := w.clk.Now()
	err := dbtx.WriteWithLockWait(ctx, w.db, 0, func(tx *gorm.DB) error {
		_, storeErr := w.store(tx, batch, cached)
		return storeErr
	})
	elapsed := w.clk.Now().Sub(start)
	if err != nil {
		safeErr := redactSessionKeys(err.Error(), nil)
		if ctx.Err() != nil {
			w.logger.Warn("telemetry stop drop count skipped after deadline",
				"drops", summary, "duration", elapsed, "error", safeErr)
		} else {
			w.logger.Warn("telemetry stop drop count write failed",
				"drops", summary, "duration", elapsed, "error", safeErr)
		}
		return
	}
	w.logger.Info("telemetry batch written",
		"events", 0,
		"points", 0,
		"drops", summary,
		"duration", elapsed,
	)
}
