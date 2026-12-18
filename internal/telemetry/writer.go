package telemetry

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

const (
	writerInterval       = 5 * time.Second
	batchMinRecords      = 20
	batchSlowThreshold   = 50 * time.Millisecond
	batchFastRounds      = 3
	batchGap             = 100 * time.Millisecond
	stopDrainLimit       = 5 * time.Second
	cleanupStateReadWait = 5 * time.Second
)

type batchStoreFunc func(tx *gorm.DB, batch Batch, cached map[string]RunID) (WriteResult, error)

type writer struct {
	receiver  *receiver
	db        *gorm.DB
	clk       clock.Clock
	logger    *slog.Logger
	retention time.Duration
	store     batchStoreFunc
	runCache  *lruCache[RunID]
	onWait    func(time.Duration)

	wakeCh chan struct{}
	stopCh chan struct{}
	done   chan struct{}

	stateMu     sync.Mutex
	startCalled bool
	started     bool
	stopped     bool
	exited      bool

	stopOnce     sync.Once
	stopMu       sync.Mutex
	stopDeadline time.Time

	batchLimit int
	fastRounds int

	cleanupTurn   bool
	cleanupLoaded bool
	cleanupState  CleanupState
	nextCleanupAt time.Time
	cleanupRound  *CleanupRound
	cleanupWait   time.Time
}

func newWriter(r *receiver, retention time.Duration) *writer {
	if retention <= 0 {
		retention = DefaultRetention
	}
	w := &writer{
		receiver:   r,
		db:         r.db,
		clk:        r.clk,
		logger:     r.logger,
		retention:  retention,
		store:      StoreBatch,
		runCache:   newLRUCache[RunID](runCacheMax),
		wakeCh:     make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
		done:       make(chan struct{}),
		batchLimit: batchMaxRecords,
	}
	r.attachWriter(w)
	return w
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
		return
	}
	w.started = true
	w.stateMu.Unlock()

	go w.loop()
	go func() {
		select {
		case <-ctx.Done():
			w.requestStop()
		case <-w.done:
		}
	}()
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
		w.stopMu.Lock()
		w.stopDeadline = w.clk.Now().Add(stopDrainLimit)
		w.stopMu.Unlock()
		w.stateMu.Lock()
		w.stopped = true
		w.stateMu.Unlock()
		w.receiver.markStopping()
		close(w.stopCh)
		w.wake()
	})
}

func (w *writer) stopping() bool {
	return w.receiver.stopping.Load()
}

func (w *writer) deadline() time.Time {
	w.stopMu.Lock()
	defer w.stopMu.Unlock()
	return w.stopDeadline
}

func (w *writer) wake() {
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (w *writer) loop() {
	defer func() {
		w.stateMu.Lock()
		w.exited = true
		w.stateMu.Unlock()
		close(w.done)
	}()
	for {
		if w.stopping() {
			w.drain()
			return
		}
		wrote := w.runRound(false)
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
	timer := w.clk.After(batchGap)
	w.noteWait(batchGap)
	select {
	case <-w.stopCh:
		return false
	case <-timer:
		return true
	}
}

func (w *writer) waitForWork() bool {
	timer := w.clk.After(writerInterval)
	w.noteWait(writerInterval)
	select {
	case <-w.stopCh:
		return false
	case <-w.wakeCh:
		return true
	case <-timer:
		return true
	}
}

func (w *writer) cleanupDue(now time.Time) bool {
	return w.cleanupRound != nil || (w.cleanupLoaded && !now.Before(w.nextCleanupAt))
}

func (w *writer) hasImmediateWork() bool {
	if w.cleanupDue(w.clk.Now()) {
		return true
	}
	w.receiver.mu.Lock()
	defer w.receiver.mu.Unlock()
	return w.receiver.state.queueThresholdReachedLocked()
}

func (w *writer) runRound(drain bool) bool {
	if !drain {
		w.ensureCleanupLoaded(w.clk.Now())
		w.recheckStaging()
		// Run at most one cleanup batch between telemetry batches so a steady
		// stream of records cannot starve cleanup.
		if w.cleanupDue(w.clk.Now()) && w.cleanupTurn {
			w.cleanupTurn = false
			return w.runCleanupStep()
		}
	}
	records, drops := w.takeWork()
	if len(records) > 0 || len(drops) > 0 {
		w.writeWork(records, drops)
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
	err := dbtx.Read(context.Background(), w.db, func(tx *gorm.DB) error {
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
		w.logger.Warn("telemetry staging lookup failed", "error", err)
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

func (w *writer) writeWork(records []queuedRecord, drops []DropCount) {
	batch := batchFromRecords(records, drops)
	cached := w.runCache.snapshot()
	start := w.clk.Now()
	var result WriteResult
	err := dbtx.Write(context.Background(), w.db, func(tx *gorm.DB) error {
		var storeErr error
		result, storeErr = w.store(tx, batch, cached)
		return storeErr
	})
	elapsed := w.clk.Now().Sub(start)
	w.adjustBatchLimit(elapsed)
	if err != nil {
		w.recordFailure(batch, elapsed, err)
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

func (w *writer) recordFailure(batch Batch, elapsed time.Duration, err error) {
	failed := len(batch.Events) + len(batch.Points)
	summary := dropSummary(batch.Drops)
	if failed > 0 {
		summary[dropWriteFailed] += failed
	}
	safeErr := err.Error()
	for _, key := range batchKeys(batch) {
		if key != "" {
			safeErr = strings.ReplaceAll(safeErr, key, "[session]")
		}
	}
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

func (w *writer) ensureCleanupLoaded(now time.Time) {
	if w.cleanupLoaded {
		return
	}
	if !w.cleanupWait.IsZero() && now.Before(w.cleanupWait) {
		return
	}
	var state CleanupState
	err := dbtx.Read(context.Background(), w.db, func(tx *gorm.DB) error {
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
	if !w.cleanupLoaded {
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
	result, err := w.cleanupRound.Step(context.Background(), w.db, now)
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
	for {
		now := w.clk.Now()
		if !now.Before(w.deadline()) {
			break
		}
		if !w.hasQueuedRecords() {
			break
		}
		records, drops := w.takeWork()
		if len(records) == 0 && len(drops) == 0 {
			break
		}
		w.writeWork(records, drops)
		if !w.hasQueuedRecords() {
			break
		}
		remaining := w.deadline().Sub(w.clk.Now())
		if remaining <= 0 {
			break
		}
		wait := batchGap
		if remaining < wait {
			wait = remaining
		}
		<-w.clk.After(wait)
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
	batch := Batch{Drops: drops}
	cached := w.runCache.snapshot()
	start := w.clk.Now()
	err := dbtx.Write(context.Background(), w.db, func(tx *gorm.DB) error {
		_, storeErr := w.store(tx, batch, cached)
		return storeErr
	})
	elapsed := w.clk.Now().Sub(start)
	if err != nil {
		w.logger.Warn("telemetry stop drop count write failed",
			"drops", dropSummary(drops), "duration", elapsed, "error", err)
		return
	}
	w.logger.Info("telemetry batch written",
		"events", 0,
		"points", 0,
		"drops", dropSummary(drops),
		"duration", elapsed,
	)
}
