package telemetry

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type batchObservation struct {
	batch    Batch
	result   WriteResult
	err      error
	fenceErr error
}

type recordingStore struct {
	inner      batchStoreFunc
	before     func(Batch)
	holdCommit func()
	db         *gorm.DB
	mu         sync.Mutex
	history    []batchObservation
	obsCh      chan batchObservation
	delivered  chan struct{}
	inFlight   sync.WaitGroup
	stopOnce   sync.Once
	stopping   chan struct{}
}

func (s *recordingStore) store(tx *gorm.DB, batch Batch, cached map[string]RunID) (WriteResult, error) {
	if s.before != nil {
		s.before(batch)
	}
	result, err := s.inner(tx, batch, cached)
	obs := batchObservation{batch: batch, result: result, err: err}
	s.mu.Lock()
	s.history = append(s.history, obs)
	previous := s.delivered
	delivered := make(chan struct{})
	s.delivered = delivered
	s.mu.Unlock()
	s.inFlight.Add(1)
	go func() {
		defer s.inFlight.Done()
		s.deliverAfterTransaction(obs, previous, delivered)
	}()
	if s.holdCommit != nil {
		s.holdCommit()
	}
	return result, err
}

// deliverAfterTransaction publishes obs only after the writer's write
// transaction ends. A probe BEGIN IMMEDIATE on another connection waits for
// the transaction's SQLite write lock to be released by commit or rollback.
func (s *recordingStore) deliverAfterTransaction(obs batchObservation, previous, delivered chan struct{}) {
	defer close(delivered)
	if err := s.waitWriteTransactionEnd(); err != nil {
		obs.fenceErr = err
	}
	if previous != nil {
		<-previous
	}
	select {
	case s.obsCh <- obs:
	case <-s.stopping:
	}
}

// waitDeliveries stops publishing observations and waits, boundedly, for the
// in-flight probes and deliveries to exit before the database and temporary
// directory are cleaned up.
func (s *recordingStore) waitDeliveries(timeout time.Duration) bool {
	s.stopOnce.Do(func() { close(s.stopping) })
	done := make(chan struct{})
	go func() {
		s.inFlight.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func (s *recordingStore) waitWriteTransactionEnd() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return fmt.Errorf("recordingStore: getting database pool: %w", err)
	}
	ctx := context.Background()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("recordingStore: getting probe connection: %w", err)
	}
	defer func() { _ = conn.Close() }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("recordingStore: waiting for write transaction to end: %w", err)
	}
	if err := tx.Rollback(); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return fmt.Errorf("recordingStore: releasing probe transaction: %w", err)
	}
	return nil
}

func (s *recordingStore) next(t *testing.T) batchObservation {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case obs := <-s.obsCh:
		if obs.fenceErr != nil {
			t.Fatalf("waiting for write transaction to end: %v", obs.fenceErr)
		}
		return obs
	case <-timer.C:
		t.Fatal("timed out waiting for a writer batch")
		return batchObservation{}
	}
}

func (s *recordingStore) hasPending() bool {
	select {
	case obs := <-s.obsCh:
		s.obsCh <- obs
		return true
	default:
		return false
	}
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type writerEnv struct {
	t         *testing.T
	clk       *testclock.Clock
	lookup    *fakeLookup
	r         *receiver
	w         *writer
	db        *gorm.DB
	store     *recordingStore
	ledger    *fakeLedger
	logBuffer *safeBuffer
	waitCh    chan time.Duration
	stopped   bool
}

func newWriterEnv(t *testing.T, start time.Time, retention time.Duration) *writerEnv {
	t.Helper()
	return newWriterEnvWithDB(t, start, retention, openTelemetryTestDB(t), true)
}

func newWriterEnvWithDB(t *testing.T, start time.Time, retention time.Duration, handle *gorm.DB, seedCleanup bool) *writerEnv {
	t.Helper()
	return newWriterEnvWithDBAndLedger(t, start, retention, handle, seedCleanup, newFakeLedger())
}

func newWriterEnvWithDBAndLedger(t *testing.T, start time.Time, retention time.Duration, handle *gorm.DB, seedCleanup bool, led *fakeLedger) *writerEnv {
	t.Helper()
	clk := testclock.New(start)
	lookup := newFakeLookup()
	logBuffer := &safeBuffer{}
	logger := slog.New(slog.NewTextHandler(logBuffer, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r := newReceiver(handle, lookup, clk, logger)
	w := newWriter(r, retention, led)
	store := &recordingStore{
		inner:    StoreBatch,
		db:       handle,
		obsCh:    make(chan batchObservation, 100),
		stopping: make(chan struct{}),
	}
	w.store = store.store
	if seedCleanup {
		if err := handle.Exec(
			`INSERT INTO telemetry_state (last_cleanup_at, last_retention) VALUES (?, ?)`,
			start.UTC(), int64(retention/time.Second),
		).Error; err != nil {
			t.Fatalf("seed cleanup state: %v", err)
		}
	}
	env := &writerEnv{
		t:         t,
		clk:       clk,
		lookup:    lookup,
		r:         r,
		w:         w,
		db:        handle,
		store:     store,
		ledger:    led,
		logBuffer: logBuffer,
		waitCh:    make(chan time.Duration, 100),
	}
	w.onWait = func(d time.Duration) {
		env.waitCh <- d
	}
	t.Cleanup(func() {
		if !env.stopped {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = env.w.Stop(ctx)
		}
		if !store.waitDeliveries(5 * time.Second) {
			t.Error("timed out waiting for recordingStore deliveries before cleanup")
		}
	})
	return env
}

func (e *writerEnv) start() {
	e.t.Helper()
	e.w.Start(context.Background())
}

func (e *writerEnv) waitForTimer(want time.Duration) {
	e.t.Helper()
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case got := <-e.waitCh:
			if got == want {
				return
			}
		case <-timer.C:
			e.t.Fatalf("timed out waiting for writer timer %s", want)
		}
	}
}

func (e *writerEnv) sendLogs(key string, count int, startSequence int64, at time.Time) partialInfo {
	e.t.Helper()
	body := userPromptLogs(e.t, key, count, startSequence, at)
	recorder := postOTLP(e.t, e.r, otelLogsPath, signalLogs, body, nil)
	return decodeLogsPartial(e.t, recorder)
}

func (e *writerEnv) sendRegisteredLogs(key string, id session.SessionID, count int, startSequence int64, at time.Time) partialInfo {
	e.t.Helper()
	e.lookup.set(key, id)
	return e.sendLogs(key, count, startSequence, at)
}

func (e *writerEnv) stop() {
	e.t.Helper()
	if e.stopped {
		return
	}
	e.stopped = true
	done := make(chan error, 1)
	go func() { done <- e.w.Stop(context.Background()) }()
	realDeadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-done:
			if err != nil {
				e.t.Fatalf("writer Stop: %v", err)
			}
			return
		default:
		}
		if e.clk.Waiters() > 0 {
			e.clk.Advance(batchGap)
		} else {
			time.Sleep(time.Millisecond)
		}
		if time.Now().After(realDeadline) {
			e.t.Fatal("writer did not stop within 5s real time")
		}
	}
}

func waitForCondition(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func dropsByReason(t *testing.T, handle *gorm.DB) map[string]int64 {
	t.Helper()
	out := make(map[string]int64)
	for _, row := range readDrops(t, handle) {
		out[row.Reason] += row.Records
	}
	return out
}

func TestWriterStagingAttributionAndStoreBatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)

	if info := env.sendLogs("key-stage", 1, 1, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("logs response = %+v", info)
	}
	metricsBody := metricsRequestBytes(t, resourceMetrics(resourceWithAttrs(map[string]*commonv1.AnyValue{
		"devflow.session": anyString("key-stage"),
	}), gaugeMetric("claude_code.commit.count", numberDataPoint(at, at, 1, nil))))
	recorder := postOTLP(t, env.r, otelMetricsPath, signalMetrics, metricsBody, nil)
	if info := decodeMetricsPartial(t, recorder); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("metrics response = %+v", info)
	}
	queue, staging, _ := stateCounts(env.r)
	if queue != 0 || staging != 2 {
		t.Fatalf("queue/staging before registration = %d/%d, want 0/2", queue, staging)
	}

	env.lookup.set("key-stage", 42)
	env.clk.Advance(writerInterval)
	obs := env.store.next(t)
	if obs.err != nil {
		t.Fatalf("write batch error: %v", obs.err)
	}
	if len(obs.batch.Events) != 1 || len(obs.batch.Points) != 1 {
		t.Fatalf("batch events/points = %d/%d, want 1/1", len(obs.batch.Events), len(obs.batch.Points))
	}
	env.waitForTimer(batchGap) // gap timer armed after the transaction returned, so commit completed

	runs := readRuns(t, env.db)
	if len(runs) != 1 || runs[0].SessionID != 42 {
		t.Fatalf("runs = %+v, want one run for session 42", runs)
	}
	if !runs[0].FirstReceivedAt.Equal(base) || !runs[0].LastReceivedAt.Equal(base) {
		t.Errorf("run received times = %v/%v, want original arrival %v", runs[0].FirstReceivedAt, runs[0].LastReceivedAt, base)
	}
	events := readEvents(t, env.db)
	if len(events) != 1 || events[0].Name != "user_prompt" || events[0].Sequence != 1 {
		t.Fatalf("events = %+v", events)
	}
	if !events[0].At.Equal(at) || !events[0].ReceivedAt.Equal(base) {
		t.Errorf("event at/received_at = %v/%v, want %v/%v", events[0].At, events[0].ReceivedAt, at, base)
	}
	if !strings.Contains(events[0].Attrs, `"prompt_length":10`) || strings.Contains(events[0].Attrs, "prompt\"") {
		t.Errorf("event attrs = %s", events[0].Attrs)
	}
	if points := readPoints(t, env.db); len(points) != 1 || points[0].Metric != "claude_code.commit.count" {
		t.Fatalf("points = %+v", points)
	}
	daily := readDaily(t, env.db)
	if len(daily) != 1 || daily[0].Prompts != 1 || daily[0].PromptLength != 10 || daily[0].Commits != 1 {
		t.Fatalf("daily = %+v, want 1 prompt of length 10 and 1 commit", daily)
	}
	telemetrySessions := readSessions(t, env.db)
	if len(telemetrySessions) != 1 || telemetrySessions[0].SessionID != 42 || !telemetrySessions[0].LastReceivedAt.Equal(base) {
		t.Fatalf("telemetry_sessions = %+v", telemetrySessions)
	}
	queue, staging, _ = stateCounts(env.r)
	if queue != 0 || staging != 0 {
		t.Fatalf("queue/staging after write = %d/%d", queue, staging)
	}
	env.stop()
}

func TestWriterExpiresUnregisteredStaging(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)
	if info := env.sendLogs("ghost", 2, 1, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("response = %+v", info)
	}
	env.clk.Advance(writerInterval)
	env.waitForTimer(writerInterval) // writer rechecked staging at +5s and re-armed the 5s timer
	_, staging, drops := stateCounts(env.r)
	if staging != 2 {
		t.Fatalf("staging after 5s = %d, want 2", staging)
	}
	if len(drops) != 0 {
		t.Fatalf("drops before expiry = %+v", drops)
	}
	if env.store.hasPending() {
		t.Fatal("writer wrote a batch before staging expired")
	}

	env.clk.Advance(stagingTTL)
	obs := env.store.next(t)
	if obs.err != nil {
		t.Fatalf("drop batch error: %v", obs.err)
	}
	if len(obs.batch.Events) != 0 || len(obs.batch.Points) != 0 {
		t.Fatalf("expired staging wrote %d events, %d points", len(obs.batch.Events), len(obs.batch.Points))
	}
	env.waitForTimer(batchGap)
	if got := dropsByReason(t, env.db)[dropUnregistered]; got != 2 {
		t.Fatalf("unregistered drops = %d, want 2", got)
	}
	if len(readRuns(t, env.db)) != 0 || len(readEvents(t, env.db)) != 0 {
		t.Fatal("expired staging created telemetry rows")
	}
	env.stop()
}

func TestWriterBatchSizeAndGap(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)
	env.sendRegisteredLogs("key-batch", 11, 450, 1, at)

	first := env.store.next(t)
	if len(first.batch.Events) != batchMaxRecords {
		t.Fatalf("first batch size = %d, want %d", len(first.batch.Events), batchMaxRecords)
	}
	env.waitForTimer(batchGap)
	if env.store.hasPending() {
		t.Fatal("second batch started before the 100ms gap")
	}
	env.clk.Advance(batchGap - time.Millisecond)
	if env.store.hasPending() {
		t.Fatal("second batch started before 100ms elapsed")
	}
	env.clk.Advance(time.Millisecond)
	second := env.store.next(t)
	if len(second.batch.Events) != batchMaxRecords {
		t.Fatalf("second batch size = %d, want %d", len(second.batch.Events), batchMaxRecords)
	}
	env.waitForTimer(batchGap)
	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval) // 5s timer for the remaining 50 records
	if env.store.hasPending() {
		t.Fatal("third batch started before the 5s wake")
	}
	env.clk.Advance(writerInterval)
	third := env.store.next(t)
	if len(third.batch.Events) != 50 {
		t.Fatalf("third batch size = %d, want 50", len(third.batch.Events))
	}
	env.waitForTimer(batchGap)
	if events := readEvents(t, env.db); len(events) != 450 {
		t.Fatalf("stored events = %d, want 450", len(events))
	}
	runs := readRuns(t, env.db)
	if len(runs) != 1 || runs[0].SessionID != 11 {
		t.Fatalf("runs across batches = %+v, want one run for session 11", runs)
	}
	env.stop()
}

func TestAdjustBatchLimitSlowHalvingAndRecovery(t *testing.T) {
	t.Parallel()
	w := &writer{batchLimit: batchMaxRecords}
	w.adjustBatchLimit(batchSlowThreshold)
	if w.batchLimit != batchMaxRecords || w.fastRounds != 1 {
		t.Fatalf("exactly 50ms: limit %d fast %d, want 200/1", w.batchLimit, w.fastRounds)
	}
	w.adjustBatchLimit(batchSlowThreshold + time.Millisecond)
	if w.batchLimit != 100 || w.fastRounds != 0 {
		t.Fatalf("slow first: limit %d fast %d, want 100/0", w.batchLimit, w.fastRounds)
	}
	for _, want := range []int{50, 25, 20, 20} {
		w.adjustBatchLimit(batchSlowThreshold + time.Millisecond)
		if w.batchLimit != want {
			t.Fatalf("slow limit = %d, want %d", w.batchLimit, want)
		}
	}
	for _, want := range []int{20, 20, 40, 40, 40, 80, 80, 80, 160, 160, 160, 200, 200, 200} {
		w.adjustBatchLimit(0)
		if w.batchLimit != want {
			t.Fatalf("recovery limit = %d, want %d", w.batchLimit, want)
		}
	}
}

func TestWriterSlowBatchHalvesNextBatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	slow := false
	env.store.before = func(batch Batch) {
		if !slow && len(batch.Events) > 0 {
			slow = true
			env.clk.Advance(batchSlowThreshold + 10*time.Millisecond)
		}
	}
	at := base.Add(-time.Minute)
	env.sendRegisteredLogs("key-slow", 12, 450, 1, at)
	first := env.store.next(t)
	if len(first.batch.Events) != batchMaxRecords {
		t.Fatalf("first batch size = %d, want %d", len(first.batch.Events), batchMaxRecords)
	}
	env.waitForTimer(batchGap)
	env.clk.Advance(batchGap)
	second := env.store.next(t)
	if len(second.batch.Events) != 100 {
		t.Fatalf("second batch after slow tx = %d, want 100", len(second.batch.Events))
	}
	env.waitForTimer(batchGap)
	env.stop()
}

func TestWriterConcurrentRequestsCreateOneRun(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	env.lookup.set("shared", 77)
	at := base.Add(-time.Minute)

	const requests = 20
	bodies := make([][]byte, requests)
	for i := range bodies {
		bodies[i] = userPromptLogs(t, "shared", 1, int64(i+1), at)
	}
	results := make([]*httptest.ResponseRecorder, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, otelLogsPath, bytes.NewReader(bodies[index]))
			req.Header.Set("Content-Type", otelContentType)
			results[index] = serveWithBareContext(env.r, req, signalLogs)
		}(i)
	}
	wg.Wait()
	for i, recorder := range results {
		if recorder.Code != http.StatusOK {
			t.Fatalf("request %d status = %d; body %s", i, recorder.Code, recorder.Body.String())
		}
	}
	queue, staging, _ := stateCounts(env.r)
	if queue != requests || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want %d/0", queue, staging, requests)
	}
	env.clk.Advance(writerInterval)
	obs := env.store.next(t)
	if obs.err != nil {
		t.Fatalf("write error: %v", obs.err)
	}
	env.waitForTimer(batchGap)
	runs := readRuns(t, env.db)
	if len(runs) != 1 || runs[0].SessionID != 77 {
		t.Fatalf("runs = %+v, want one run for session 77", runs)
	}
	if events := readEvents(t, env.db); len(events) != requests {
		t.Fatalf("stored events = %d, want %d", len(events), requests)
	}
	daily := readDaily(t, env.db)
	if len(daily) != 1 || daily[0].Prompts != requests {
		t.Fatalf("daily = %+v, want %d prompts", daily, requests)
	}
	env.stop()
}

func TestWriterWriteFailureCreatesNoRunAndRetriesCleanly(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	handle, fault := openTelemetryTestDBWithFault(t)
	env := newWriterEnvWithDB(t, base, DefaultRetention, handle, true)
	env.start()
	env.waitForTimer(writerInterval)
	env.lookup.set("kept-key", 55)
	at := base.Add(-time.Minute)
	env.sendLogs("kept-key", 1, 1, at)

	fault.Arm(1)
	env.clk.Advance(writerInterval)
	failed := env.store.next(t)
	if failed.err == nil {
		t.Fatal("first batch succeeded while the first write statement was faulted")
	}
	env.waitForTimer(batchGap)
	if !fault.Fired() {
		t.Fatal("write fault did not fire")
	}
	if runs := readRuns(t, env.db); len(runs) != 0 {
		t.Fatalf("failed batch left runs: %+v", runs)
	}
	if events := readEvents(t, env.db); len(events) != 0 {
		t.Fatalf("failed batch left events: %+v", events)
	}

	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval)
	env.sendLogs("kept-key", 1, 2, at)
	env.clk.Advance(writerInterval)
	succeeded := env.store.next(t)
	if succeeded.err != nil {
		t.Fatalf("second batch failed: %v", succeeded.err)
	}
	env.waitForTimer(batchGap)
	runs := readRuns(t, env.db)
	if len(runs) != 1 || runs[0].SessionID != 55 {
		t.Fatalf("runs after retry = %+v, want one run for session 55", runs)
	}
	events := readEvents(t, env.db)
	if len(events) != 1 || events[0].Sequence != 2 {
		t.Fatalf("events after retry = %+v, want only sequence 2", events)
	}
	if got := dropsByReason(t, env.db)[dropWriteFailed]; got != 1 {
		t.Fatalf("write-failed drops = %d, want 1", got)
	}
	env.stop()
	logs := env.logBuffer.String()
	if !strings.Contains(logs, "telemetry batch write failed") || !strings.Contains(logs, dropWriteFailed) {
		t.Errorf("writer log missing failure details: %s", logs)
	}
	if strings.Contains(logs, "kept-key") || strings.Contains(logs, "prompt_length") {
		t.Errorf("writer log leaks session key or content: %s", logs)
	}
}

func TestWriterPersistsRequestDropsAndNotKept(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	env.lookup.set("drop-key", 44)
	at := base.Add(-time.Minute)
	body := logsRequestBytes(t,
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("drop-key"),
		}), testLogRecord("user_prompt", 1, at, nil), testLogRecord("safety_event", 2, at, nil)),
		resourceLogs(resourceWithAttrs(nil), testLogRecord("user_prompt", 3, at, nil)),
	)
	recorder := postOTLP(t, env.r, otelLogsPath, signalLogs, body, nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 1 || !strings.Contains(info.message, dropNoSessionKey) {
		t.Fatalf("response = %+v, want one no-session-key rejection", info)
	}
	if strings.Contains(info.message, dropNotKept) {
		t.Errorf("partial success message names not-kept: %q", info.message)
	}
	queue, staging, pending := stateCounts(env.r)
	if queue != 1 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 1/0", queue, staging)
	}
	if pending[dropNoSessionKey] != 1 || pending[dropNotKept] != 1 {
		t.Fatalf("pending drops = %+v, want no-session-key 1 and not-kept 1", pending)
	}

	env.clk.Advance(writerInterval)
	obs := env.store.next(t)
	if obs.err != nil || len(obs.batch.Events) != 1 {
		t.Fatalf("batch = %+v, err %v", obs.batch, obs.err)
	}
	env.waitForTimer(batchGap)
	drops := dropsByReason(t, env.db)
	if drops[dropNoSessionKey] != 1 || drops[dropNotKept] != 1 {
		t.Fatalf("stored drops = %+v, want no-session-key 1 and not-kept 1", drops)
	}
	if events := readEvents(t, env.db); len(events) != 1 {
		t.Fatalf("stored events = %d, want 1", len(events))
	}
	env.stop()
}

func TestWriterPersistsInvalidSequenceDrops(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	env.lookup.set("invalid-key", 42)
	at := base.Add(-time.Minute)

	body := logsRequestBytes(t,
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("invalid-key"),
		}),
			logRecordWithoutSequence("user_prompt", at),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"event.sequence": anyString("bad")}),
		),
	)
	recorder := postOTLP(t, env.r, otelLogsPath, signalLogs, body, nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 2 {
		t.Fatalf("response = %+v, want 200 rejected 2", info)
	}
	if !strings.Contains(info.message, dropInvalidSequence+"=2") {
		t.Errorf("message = %q, want %s=2", info.message, dropInvalidSequence)
	}
	queue, staging, pending := stateCounts(env.r)
	if queue != 0 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 0/0", queue, staging)
	}
	if pending[dropInvalidSequence] != 2 || len(pending) != 1 {
		t.Fatalf("pending drops = %+v, want invalid-sequence 2 only", pending)
	}

	env.clk.Advance(writerInterval)
	obs := env.store.next(t)
	if obs.err != nil || len(obs.batch.Events) != 0 {
		t.Fatalf("batch = %+v, err %v", obs.batch, obs.err)
	}
	if len(obs.batch.Drops) != 1 || obs.batch.Drops[0].Reason != dropInvalidSequence || obs.batch.Drops[0].Records != 2 {
		t.Fatalf("batch drops = %+v, want invalid-sequence 2", obs.batch.Drops)
	}
	env.waitForTimer(batchGap)
	drops := dropsByReason(t, env.db)
	if drops[dropInvalidSequence] != 2 || len(drops) != 1 {
		t.Fatalf("stored drops = %+v, want invalid-sequence 2 only", drops)
	}
	if events := readEvents(t, env.db); len(events) != 0 {
		t.Fatalf("stored events = %d, want 0", len(events))
	}
	if runs := readRuns(t, env.db); len(runs) != 0 {
		t.Fatalf("stored runs = %d, want 0", len(runs))
	}
	if daily := readDaily(t, env.db); len(daily) != 0 {
		t.Fatalf("stored daily rows = %d, want 0", len(daily))
	}

	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval)
	valid := logsRequestBytes(t,
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("invalid-key"),
		}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"prompt_length": anyInt(5)}),
			testLogRecord("user_prompt", 0, at, map[string]*commonv1.AnyValue{"prompt_length": anyInt(99)}),
		),
	)
	recorder = postOTLP(t, env.r, otelLogsPath, signalLogs, valid, nil)
	info = decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 0 || info.message != "" {
		t.Fatalf("valid response = %+v, want 200 without partial success", info)
	}
	queue, staging, pending = stateCounts(env.r)
	if queue != 2 || staging != 0 || len(pending) != 0 {
		t.Fatalf("queue/staging/drops = %d/%d/%+v, want 2/0/none", queue, staging, pending)
	}
	env.clk.Advance(writerInterval)
	obs = env.store.next(t)
	if obs.err != nil || len(obs.batch.Events) != 2 || obs.result.InsertedEvents != 1 {
		t.Fatalf("valid batch = %+v, result %+v, err %v; want 2 events, 1 inserted", obs.batch, obs.result, obs.err)
	}
	env.waitForTimer(batchGap)
	drops = dropsByReason(t, env.db)
	if drops[dropInvalidSequence] != 2 || len(drops) != 1 {
		t.Fatalf("stored drops after valid batch = %+v, want invalid-sequence 2 only", drops)
	}
	events := readEvents(t, env.db)
	if len(events) != 1 || events[0].Sequence != 0 {
		t.Fatalf("stored events = %+v, want one event with sequence 0", events)
	}
	env.stop()
}

func TestWriterStopDrainsQueuedRecords(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	env.sendRegisteredLogs("key-stop", 21, 10, 1, base.Add(-time.Minute))

	done := make(chan error, 1)
	go func() { done <- env.w.Stop(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop waited for a clock advance instead of draining the queue")
	}
	env.stopped = true
	if events := readEvents(t, env.db); len(events) != 10 {
		t.Fatalf("drained events = %d, want 10", len(events))
	}
	if runs := readRuns(t, env.db); len(runs) != 1 {
		t.Fatalf("drains runs = %+v, want 1", runs)
	}
	if drops := dropsByReason(t, env.db); len(drops) != 0 {
		t.Fatalf("unexpected drops after clean drain: %+v", drops)
	}
}

func stopWriterNow(t *testing.T, env *writerEnv) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- env.w.Stop(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return without advancing the clock")
	}
	env.stopped = true
}

func requireStoppedWithoutTelemetry(t *testing.T, env *writerEnv, wantStopped int64) {
	t.Helper()
	if events := readEvents(t, env.db); len(events) != 0 {
		t.Fatalf("stopped drain wrote events: %+v", events)
	}
	if runs := readRuns(t, env.db); len(runs) != 0 {
		t.Fatalf("stopped drain wrote runs: %+v", runs)
	}
	if daily := readDaily(t, env.db); len(daily) != 0 {
		t.Fatalf("stopped drain wrote daily rows: %+v", daily)
	}
	if rows := readLinkTokenRows(t, env.db); len(rows) != 0 {
		t.Fatalf("stopped drain wrote link token rows: %+v", rows)
	}
	if rows := readDailySplitRows(t, env.db); len(rows) != 0 {
		t.Fatalf("stopped drain wrote daily split rows: %+v", rows)
	}
	drops := dropsByReason(t, env.db)
	if len(drops) != 1 || drops[dropStopped] != wantStopped {
		t.Fatalf("drops after blocked drain = %+v, want stopped %d only", drops, wantStopped)
	}
	queue, staging, _ := stateCounts(env.r)
	if queue != 0 || staging != 0 {
		t.Fatalf("queue/staging after stop = %d/%d, want 0/0", queue, staging)
	}
}

// TestWriterStopDrainHonorsAttributionGate checks that stop drops queued requests as stopped instead of writing a drain batch while initial attribution sync is incomplete or ledger changes are blocked.
func TestWriterStopDrainHonorsAttributionGate(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := base.Add(-time.Minute)

	t.Run("first sync still in flight during stop", func(t *testing.T) {
		env := newWriterEnv(t, base, DefaultRetention)
		env.ledger.setLinks([]ledger.AgentLink{{ID: 7, Kind: ledger.LinkWorkflow, Ref: "wf_live"}})
		entered := make(chan struct{})
		release := make(chan struct{})
		env.ledger.blockNextAgentLinks(entered, release, errors.New("links unavailable"))
		env.enqueueAPIRequest("key-sync-in-flight", 1, 1, at,
			attributionRequestAttrs("ok", "", "", "wf_live", Tokens{Input: 10}))
		env.start()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("initial AgentLinks sync did not start")
		}
		stopDone := make(chan error, 1)
		go func() { stopDone <- env.w.Stop(context.Background()) }()
		waitForCondition(t, "writer stop deadline", func() bool {
			return !env.w.deadline().IsZero()
		})
		close(release)
		select {
		case err := <-stopDone:
			if err != nil {
				t.Fatalf("Stop: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Stop did not return after initial sync failed")
		}
		env.stopped = true
		if env.w.ledgerSynced {
			t.Fatal("initial sync unexpectedly succeeded")
		}
		requireStoppedWithoutTelemetry(t, env, 1)
	})

	t.Run("first sync failure then stop", func(t *testing.T) {
		env := newWriterEnv(t, base, DefaultRetention)
		env.ledger.setLinks([]ledger.AgentLink{{ID: 7, Kind: ledger.LinkWorkflow, Ref: "wf_live"}})
		env.ledger.failNextAgentLinks(errors.New("links unavailable"))
		env.enqueueAPIRequest("key-sync-failed", 1, 1, at,
			attributionRequestAttrs("ok", "", "", "wf_live", Tokens{Input: 10}))
		env.start()
		env.waitForTimer(writerInterval)
		if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry ledger links read failed") {
			t.Fatalf("logs missing initial sync warning: %s", logs)
		}
		stopWriterNow(t, env)
		if env.w.ledgerSynced {
			t.Fatal("initial sync unexpectedly succeeded")
		}
		requireStoppedWithoutTelemetry(t, env, 1)
	})

	t.Run("ledger changes blocked then stop", func(t *testing.T) {
		env := newWriterEnv(t, base, DefaultRetention)
		env.ledger.setLinks([]ledger.AgentLink{{ID: 7, Kind: ledger.LinkWorkflow, Ref: "wf_live"}})
		env.ledger.setChanges([]ledger.Change{
			{Seq: 1, Kind: ledger.ChangeAgentLinked, Ref: 7, Data: json.RawMessage("{")},
		})
		env.start()
		env.waitForTimer(writerInterval)
		if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry ledger changes invalid") {
			t.Fatalf("logs missing invalid change warning: %s", logs)
		}
		env.enqueueAPIRequest("key-ledger-blocked", 1, 1, at,
			attributionRequestAttrs("ok", "", "", "wf_live", Tokens{Input: 10}))
		stopWriterNow(t, env)
		if !env.w.ledgerBlocked {
			t.Fatal("malformed ledger change did not block the round")
		}
		requireStoppedWithoutTelemetry(t, env, 1)
	})
}

func TestWriterStopTimeoutCountsStopped(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	env.lookup.set("stop-key", 31)
	at := base.Add(-time.Minute)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	env.store.before = func(batch Batch) {
		if len(batch.Events) > 0 {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
	}
	env.sendLogs("stop-key", 450, 1, at)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not enter the first batch")
	}
	if info := env.sendLogs("stop-ghost", 5, 1, at); info.status != http.StatusOK {
		t.Fatalf("staged request status = %d", info.status)
	}

	stopDone := make(chan error, 1)
	go func() { stopDone <- env.w.Stop(context.Background()) }()
	waitForCondition(t, "writer stop deadline", func() bool {
		return !env.w.deadline().IsZero()
	})
	// Cancel the drain context as the stop timer does at the drain cutoff,
	// without advancing the logical clock into the final-write reserve: the
	// final drop write runs against the wall clock and must keep its full
	// stop budget.
	env.w.drainCancel()
	close(release)
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after the first batch was released")
	}
	env.stopped = true

	if events := readEvents(t, env.db); len(events) != 200 {
		t.Fatalf("written events = %d, want the first 200-record batch", len(events))
	}
	runs := readRuns(t, env.db)
	if len(runs) != 1 || runs[0].SessionID != 31 {
		t.Fatalf("runs = %+v, want one run for session 31", runs)
	}
	drops := dropsByReason(t, env.db)
	if drops[dropStopped] != 255 {
		t.Fatalf("stopped drops = %d, want 255 (250 queued + 5 staged); all %+v", drops[dropStopped], drops)
	}
	if drops[dropWriteFailed] != 0 {
		t.Fatalf("write-failed drops = %d, want 0", drops[dropWriteFailed])
	}
	queue, staging, _ := stateCounts(env.r)
	if queue != 0 || staging != 0 {
		t.Fatalf("state after stop = queue %d staging %d, want 0/0", queue, staging)
	}
	logs := env.logBuffer.String()
	if !strings.Contains(logs, dropStopped) || strings.Contains(logs, "stop-key") || strings.Contains(logs, "stop-ghost") {
		t.Errorf("stop log = %s", logs)
	}
}

func TestWriterCleanupRunsBetweenBatches(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnvWithDB(t, base, 24*time.Hour, openTelemetryTestDB(t), false)
	oldAt := base.Add(-48 * time.Hour)
	oldBatch := Batch{
		Events: []BatchEvent{makeBatchEvent(t, "old-key", 1, oldAt, "api_request", 1, oldAt, nil)},
		Points: []BatchPoint{makeBatchPoint(t, "old-key", 1, oldAt, "claude_code.commit.count", oldAt, oldAt, 1, nil)},
	}
	mustStoreBatch(t, env.db, oldBatch, nil)
	oldDaily := readDaily(t, env.db)
	if len(oldDaily) != 1 {
		t.Fatalf("old daily rows = %d, want 1", len(oldDaily))
	}

	env.lookup.set("new-key", 2)
	env.sendLogs("new-key", 1, 1, base.Add(-time.Minute))
	env.start()
	first := env.store.next(t)
	if first.err != nil || len(first.batch.Events) != 1 {
		t.Fatalf("first batch = %+v, err %v", first.batch, first.err)
	}
	env.waitForTimer(batchGap)
	if len(readEvents(t, env.db)) != 2 || len(readPoints(t, env.db)) != 1 || len(readRuns(t, env.db)) != 2 {
		t.Fatalf("before cleanup: events %d points %d runs %d, want 2/1/2",
			len(readEvents(t, env.db)), len(readPoints(t, env.db)), len(readRuns(t, env.db)))
	}

	env.clk.Advance(batchGap) // telemetry batch gap ends; cleanup is due and starts
	for step := 0; step < 20; step++ {
		env.waitForTimer(batchGap)
		if readCleanupState(t, env.db).Found {
			break
		}
		env.clk.Advance(batchGap)
	}
	if state := readCleanupState(t, env.db); !state.Found {
		t.Fatalf("cleanup state after loop = %+v, want found", state)
	}
	events := readEvents(t, env.db)
	if len(events) != 1 || events[0].SessionID != 2 {
		t.Fatalf("events after cleanup = %+v, want only the new event", events)
	}
	if points := readPoints(t, env.db); len(points) != 0 {
		t.Fatalf("points after cleanup = %+v, want none", points)
	}
	runs := readRuns(t, env.db)
	if len(runs) != 1 || runs[0].SessionID != 2 {
		t.Fatalf("runs after cleanup = %+v, want only session 2", runs)
	}
	daily := readDaily(t, env.db)
	if len(daily) != len(oldDaily)+1 {
		t.Fatalf("daily rows after cleanup = %d, want %d", len(daily), len(oldDaily)+1)
	}
	foundOld := false
	for _, row := range daily {
		if row.SessionID == 1 && row.APIRequests == oldDaily[0].APIRequests && row.Commits == oldDaily[0].Commits {
			foundOld = true
		}
	}
	if !foundOld {
		t.Fatalf("old daily summary was lost or changed: %+v", daily)
	}
	state, err := LoadCleanupState(env.db)
	if err != nil || !state.Found || state.Retention != 24*time.Hour {
		t.Fatalf("cleanup state = %+v, err %v", state, err)
	}
	env.stop()
}

// TestWriterInitializesWatermarkBeforeCleanupAndBatches checks that the writer
// initializes the cleanup watermark before storing telemetry batches or running
// cleanup.
func TestWriterInitializesWatermarkBeforeCleanupAndBatches(t *testing.T) {
	t.Parallel()
	base := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	handle := openTelemetryTestDB(t)
	existingAt := base.Add(-10 * time.Hour)
	mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{makeBatchEvent(t, "existing", 1, existingAt, "user_prompt", 1, existingAt, nil)},
	}, nil)
	if err := handle.Exec(
		`CREATE TRIGGER test_watermark_before_batch BEFORE INSERT ON telemetry_runs
		 WHEN (SELECT cleaned_until FROM telemetry_state LIMIT 1) IS NULL
		 BEGIN SELECT RAISE(ABORT, 'batch ran before watermark initialization'); END`,
	).Error; err != nil {
		t.Fatalf("create batch guard trigger: %v", err)
	}

	env := newWriterEnvWithDB(t, base, 24*time.Hour, handle, false)
	env.lookup.set("new-key", 2)
	env.sendLogs("new-key", 1, 1, base)
	env.start()
	first := env.store.next(t)
	if first.err != nil || len(first.batch.Events) != 1 {
		t.Fatalf("first batch = %+v, err %v", first.batch, first.err)
	}
	requireWatermark(t, handle, existingAt)

	realDeadline := time.Now().Add(5 * time.Second)
	for !readCleanupState(t, handle).Found {
		if time.Now().After(realDeadline) {
			t.Fatal("cleanup did not finish after initialization")
		}
		select {
		case wait := <-env.waitCh:
			env.clk.Advance(wait)
		case <-time.After(20 * time.Millisecond):
		}
	}
	requireWatermark(t, handle, existingAt)
	env.stop()
}

// TestWriterWatermarkInitializationFailureDoesNotBlockWrites checks that a failed
// cleanup watermark initialization still stores telemetry batches while the
// watermark stays unset.
func TestWriterWatermarkInitializationFailureDoesNotBlockWrites(t *testing.T) {
	t.Parallel()
	base := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	handle, fault := openTelemetryTestDBWithFault(t)
	env := newWriterEnvWithDB(t, base, 24*time.Hour, handle, true)
	env.lookup.set("init-fail-key", 3)
	env.sendLogs("init-fail-key", 1, 1, base.Add(-time.Minute))

	fault.Arm(1)
	env.start()
	obs := env.store.next(t)
	if obs.err != nil {
		t.Fatalf("telemetry batch after failed watermark initialization: %v", obs.err)
	}
	if !fault.Fired() {
		t.Fatal("write fault did not fire on watermark initialization")
	}
	if events := readEvents(t, handle); len(events) != 1 {
		t.Fatalf("stored events = %d, want 1", len(events))
	}
	if _, ok, err := loadCleanedUntil(handle); err != nil || ok {
		t.Fatalf("cleaned_until = (%v, %v), want unset after failed initialization", ok, err)
	}
	if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry cleanup watermark initialization failed") {
		t.Fatalf("writer logs missing initialization failure: %s", logs)
	}
	env.stop()
}

// TestWriterBatchObservationWaitsForCommit checks that a batch observation is
// delivered only after its write transaction commits.
func TestWriterBatchObservationWaitsForCommit(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)
	env.sendRegisteredLogs("key-commit", 42, 1, 1, at)

	commitHeld := make(chan struct{})
	releaseCommit := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCommit) }) }
	defer release()
	env.store.holdCommit = func() {
		close(commitHeld)
		<-releaseCommit
	}
	env.clk.Advance(writerInterval)
	select {
	case <-commitHeld:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not finish the batch write")
	}
	if env.store.hasPending() {
		t.Fatal("batch observation delivered before the write transaction committed")
	}
	release()
	obs := env.store.next(t)
	if obs.err != nil {
		t.Fatalf("write batch error: %v", obs.err)
	}
	if events := readEvents(t, env.db); len(events) != 1 {
		t.Fatalf("stored events = %d, want 1", len(events))
	}
	env.stop()
}

// TestWriterWatermarkInitializationRetryUsesUpgradeCandidate checks that a retry
// after a failed cleanup watermark initialization still uses the candidate
// captured from the upgrade-time tables before new batches were written.
func TestWriterWatermarkInitializationRetryUsesUpgradeCandidate(t *testing.T) {
	t.Parallel()
	base := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))

	t.Run("existing raw rows", func(t *testing.T) {
		handle, fault := openTelemetryTestDBWithFault(t)
		first := base.Add(-10 * time.Hour)
		newest := base.Add(-time.Hour)
		mustStoreBatch(t, handle, Batch{
			Events: []BatchEvent{
				makeBatchEvent(t, "existing", 1, first, "user_prompt", 1, first, nil),
				makeBatchEvent(t, "existing", 1, newest, "user_prompt", 2, newest, nil),
			},
		}, nil)
		env := newWriterEnvWithDB(t, base, 24*time.Hour, handle, false)
		env.lookup.set("new-key", 2)
		env.sendLogs("new-key", 1, 1, base)

		fault.Arm(1)
		if !env.w.runRound(false) {
			t.Fatal("runRound after failed watermark initialization wrote no batch")
		}
		obs := env.store.next(t)
		if obs.err != nil || len(obs.batch.Events) != 1 {
			t.Fatalf("batch after failed watermark initialization = (%+v, %v), want one event", obs.batch, obs.err)
		}
		if !fault.Fired() {
			t.Fatal("write fault did not fire on watermark initialization")
		}
		if events := readEvents(t, handle); len(events) != 3 {
			t.Fatalf("stored events = %d, want 3", len(events))
		}
		if _, ok, err := loadCleanedUntil(handle); err != nil || ok {
			t.Fatalf("cleaned_until = (%v, %v), want unset after failed initialization", ok, err)
		}

		env.w.ensureWatermarkInitialized(base.Add(cleanupStateReadWait))
		requireWatermark(t, handle, newest)
	})

	t.Run("empty tables with cleanup history", func(t *testing.T) {
		handle, fault := openTelemetryTestDBWithFault(t)
		lastCleanup := base.Add(-time.Hour)
		if err := writeCleanupState(handle, stateRow{
			LastCleanupAt: lastCleanup,
			LastRetention: int64(48 * time.Hour / time.Second),
		}); err != nil {
			t.Fatalf("seed cleanup state: %v", err)
		}
		env := newWriterEnvWithDB(t, base, 48*time.Hour, handle, false)
		env.lookup.set("new-key", 2)
		env.sendLogs("new-key", 1, 1, base)

		fault.Arm(1)
		if !env.w.runRound(false) {
			t.Fatal("runRound after failed watermark initialization wrote no batch")
		}
		obs := env.store.next(t)
		if obs.err != nil || len(obs.batch.Events) != 1 {
			t.Fatalf("batch after failed watermark initialization = (%+v, %v), want one event", obs.batch, obs.err)
		}
		if !fault.Fired() {
			t.Fatal("write fault did not fire on watermark initialization")
		}
		if _, ok, err := loadCleanedUntil(handle); err != nil || ok {
			t.Fatalf("cleaned_until = (%v, %v), want unset after failed initialization", ok, err)
		}

		env.w.ensureWatermarkInitialized(base.Add(cleanupStateReadWait))
		requireWatermark(t, handle, lastCleanup.Add(-48*time.Hour))
	})
}

func openWatermarkReadFailureEnv(t *testing.T, base time.Time) (*writerEnv, *atomic.Bool, *atomic.Int64, <-chan struct{}) {
	t.Helper()
	handle := openTelemetryTestDB(t)
	var failReads atomic.Bool
	failReads.Store(true)
	if err := handle.Callback().Query().Before("gorm:query").Register(
		"telemetry_test:fail_watermark_state_read",
		func(tx *gorm.DB) {
			if !failReads.Load() || tx.Statement == nil || tx.Statement.Table != "telemetry_state" {
				return
			}
			_ = tx.AddError(errors.New("injected telemetry state read failure"))
		},
	); err != nil {
		t.Fatalf("register telemetry state read failure: %v", err)
	}
	env := newWriterEnvWithDB(t, base, 24*time.Hour, handle, true)
	var rounds atomic.Int64
	extraRound := make(chan struct{}, 1)
	env.w.onRound = func(drain bool) {
		if !drain && rounds.Add(1) > 1 {
			select {
			case extraRound <- struct{}{}:
			default:
			}
		}
	}
	return env, &failReads, &rounds, extraRound
}

// TestWriterWatermarkInitFailureWaitsForRetry checks that without a captured
// watermark candidate a failed initialization does not re-enter runRound before
// the retry deadline, writes no batch before the retry succeeds, and stops
// promptly while waiting.
func TestWriterWatermarkInitFailureWaitsForRetry(t *testing.T) {
	t.Parallel()
	base := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))

	t.Run("waits until retry deadline", func(t *testing.T) {
		env, failReads, rounds, extraRound := openWatermarkReadFailureEnv(t, base)
		wakeIgnored := make(chan struct{}, 1)
		env.w.onWakeIgnored = func() { wakeIgnored <- struct{}{} }
		env.lookup.set("retry-key", 2)
		env.sendLogs("retry-key", 1, 1, base.Add(-time.Minute))
		env.start()
		waitTimer := time.NewTimer(5 * time.Second)
		defer waitTimer.Stop()
		select {
		case got := <-env.waitCh:
			if got != writerInterval {
				t.Fatalf("writer wait after failed initialization = %s, want %s", got, writerInterval)
			}
		case <-extraRound:
			t.Fatalf("runRound calls before retry deadline = %d, want 1", rounds.Load())
		case <-waitTimer.C:
			t.Fatal("writer did not wait after failed watermark initialization")
		}
		if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry cleanup watermark initialization failed") {
			t.Fatalf("writer logs missing initialization failure: %s", logs)
		}
		if got := rounds.Load(); got != 1 {
			t.Fatalf("runRound calls before retry deadline = %d, want 1", got)
		}
		if env.store.hasPending() {
			t.Fatal("writer stored a batch before watermark initialization succeeded")
		}
		if events := readEvents(t, env.db); len(events) != 0 {
			t.Fatalf("stored events before watermark initialization succeeded = %d, want 0", len(events))
		}
		env.lookup.set("wake-key", 4)
		env.sendLogs("wake-key", batchMaxRecords-1, 1, base.Add(-time.Minute))
		wakeTimer := time.NewTimer(2 * time.Second)
		defer wakeTimer.Stop()
		select {
		case <-wakeIgnored:
		case <-env.waitCh:
			t.Fatalf("runRound calls after queue wake before retry deadline = %d, want 1", rounds.Load())
		case <-extraRound:
			t.Fatalf("runRound calls after queue wake before retry deadline = %d, want 1", rounds.Load())
		case <-wakeTimer.C:
			t.Fatal("writer did not ignore queue wake before retry deadline")
		}
		if got := rounds.Load(); got != 1 {
			t.Fatalf("runRound calls after queue wake before retry deadline = %d, want 1", got)
		}
		if events := readEvents(t, env.db); len(events) != 0 {
			t.Fatalf("stored events after queue wake before initialization succeeded = %d, want 0", len(events))
		}

		failReads.Store(false)
		env.clk.Advance(cleanupStateReadWait)
		obs := env.store.next(t)
		if obs.err != nil || len(obs.batch.Events) != batchMaxRecords {
			t.Fatalf("batch after watermark initialization retry = (%+v, %v), want %d events", obs.batch, obs.err, batchMaxRecords)
		}
		requireWatermark(t, env.db, base.Add(-24*time.Hour))
		env.stop()
	})

	t.Run("stop wakes writer before retry deadline", func(t *testing.T) {
		env, _, rounds, extraRound := openWatermarkReadFailureEnv(t, base)
		env.start()
		waitTimer := time.NewTimer(5 * time.Second)
		defer waitTimer.Stop()
		select {
		case got := <-env.waitCh:
			if got != writerInterval {
				t.Fatalf("writer wait after failed initialization = %s, want %s", got, writerInterval)
			}
		case <-extraRound:
			t.Fatalf("runRound calls before retry deadline = %d, want 1", rounds.Load())
		case <-waitTimer.C:
			t.Fatal("writer did not wait after failed watermark initialization")
		}
		if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry cleanup watermark initialization failed") {
			t.Fatalf("writer logs missing initialization failure: %s", logs)
		}
		if got := rounds.Load(); got != 1 {
			t.Fatalf("runRound calls before retry deadline = %d, want 1", got)
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := env.w.Stop(stopCtx); err != nil {
			t.Fatalf("Stop while writer waited for watermark initialization retry: %v", err)
		}
		if got := rounds.Load(); got != 1 {
			t.Fatalf("runRound calls after stop = %d, want 1", got)
		}
		env.stop()
	})
}

func TestWriterDoesNotCacheRunsFromFailedTransaction(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	env.lookup.set("key-fail", 55)
	at := base.Add(-time.Minute)
	realStore := env.store.inner
	env.store.inner = func(tx *gorm.DB, batch Batch, cached map[string]RunID) (WriteResult, error) {
		if len(batch.Events) > 0 && batch.Events[0].Sequence == 1 {
			return WriteResult{NewRuns: map[string]RunID{"key-fail": 999}}, errors.New("injected write failure for key-fail")
		}
		return realStore(tx, batch, cached)
	}
	env.sendLogs("key-fail", 1, 1, at)
	env.clk.Advance(writerInterval)
	failed := env.store.next(t)
	if failed.err == nil || failed.result.NewRuns["key-fail"] != 999 {
		t.Fatalf("first batch = %+v, want injected failure with run 999", failed)
	}
	env.waitForTimer(batchGap)
	if runs := readRuns(t, env.db); len(runs) != 0 {
		t.Fatalf("failed transaction left runs: %+v", runs)
	}
	if cached := env.w.runCache.snapshot(); len(cached) != 0 {
		t.Fatalf("failed transaction populated run cache: %+v", cached)
	}
	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval)
	env.sendLogs("key-fail", 1, 2, at)
	env.clk.Advance(writerInterval)
	succeeded := env.store.next(t)
	if succeeded.err != nil {
		t.Fatalf("second batch failed: %v", succeeded.err)
	}
	env.waitForTimer(batchGap)
	runs := readRuns(t, env.db)
	if len(runs) != 1 || runs[0].SessionID != 55 || runs[0].ID == 999 {
		t.Fatalf("runs after retry = %+v, want one run for session 55 with a real id", runs)
	}
	cached := env.w.runCache.snapshot()
	if cached["key-fail"] != runs[0].ID {
		t.Fatalf("run cache = %+v, want key-fail -> %d", cached, runs[0].ID)
	}
	env.stop()
	logs := env.logBuffer.String()
	if strings.Contains(logs, "key-fail") || !strings.Contains(logs, "[session]") {
		t.Errorf("write failure log = %s, want session key redacted", logs)
	}
}

func TestWriterExpiresStagingWhenLookupFails(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)
	if info := env.sendLogs("ghost", 2, 1, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("response = %+v", info)
	}
	env.lookup.setError(errors.New("lookup for ghost failed"))
	env.clk.Advance(writerInterval)
	env.waitForTimer(writerInterval)
	_, staging, drops := stateCounts(env.r)
	if staging != 2 || len(drops) != 0 {
		t.Fatalf("after failed recheck staging = %d, drops = %+v; want 2/0", staging, drops)
	}
	env.clk.Advance(stagingTTL)
	obs := env.store.next(t)
	if obs.err != nil {
		t.Fatalf("drop batch error: %v", obs.err)
	}
	if len(obs.batch.Events) != 0 || len(obs.batch.Points) != 0 {
		t.Fatalf("expired staging wrote %d events, %d points", len(obs.batch.Events), len(obs.batch.Points))
	}
	env.waitForTimer(batchGap)
	if got := dropsByReason(t, env.db)[dropUnregistered]; got != 2 {
		t.Fatalf("unregistered drops = %d, want 2", got)
	}
	_, staging, _ = stateCounts(env.r)
	if staging != 0 {
		t.Fatalf("staging = %d after expiry, want 0", staging)
	}
	logs := env.logBuffer.String()
	if !strings.Contains(logs, "telemetry staging lookup failed") || !strings.Contains(logs, "[session]") {
		t.Errorf("log missing redacted staging lookup failure: %s", logs)
	}
	if strings.Contains(logs, "ghost") {
		t.Errorf("log contains staging session key: %s", logs)
	}
	env.stop()
}

func TestWriterCleanupRunsWhileBatchesKeepArriving(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnvWithDB(t, base, 24*time.Hour, openTelemetryTestDB(t), false)
	oldAt := base.Add(-48 * time.Hour)
	oldBatch := Batch{
		Events: []BatchEvent{makeBatchEvent(t, "old-key", 1, oldAt, "api_request", 1, oldAt, nil)},
	}
	mustStoreBatch(t, env.db, oldBatch, nil)

	const feedLimit = 20
	var feeds atomic.Int32
	var finished atomic.Bool
	env.store.before = func(batch Batch) {
		if finished.Load() || len(batch.Events) == 0 {
			return
		}
		if count := feeds.Add(1); count <= feedLimit {
			env.r.mu.Lock()
			env.r.state.enqueueLocked(eventQueuedRecord("new-key", 2, env.clk.Now(), Event{
				Name: "user_prompt", Sequence: int64(count), At: base.Add(-time.Minute), Attrs: "{}",
			}))
			env.r.mu.Unlock()
		}
	}
	env.sendRegisteredLogs("new-key", 2, 1, 1, base.Add(-time.Minute))
	env.start()

	realDeadline := time.Now().Add(5 * time.Second)
	for !readCleanupState(t, env.db).Found {
		if time.Now().After(realDeadline) {
			t.Fatal("cleanup did not run while telemetry batches kept arriving")
		}
		select {
		case <-env.waitCh:
			env.clk.Advance(batchGap)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if got := feeds.Load(); got >= feedLimit {
		t.Fatalf("cleanup ran only after %d fed batches, want it interleaved before %d", got, feedLimit)
	}
	finished.Store(true)
	for _, event := range readEvents(t, env.db) {
		if event.SessionID == 1 {
			t.Fatalf("old event survived cleanup: %+v", event)
		}
	}
	state, err := LoadCleanupState(env.db)
	if err != nil || !state.Found || state.Retention != 24*time.Hour {
		t.Fatalf("cleanup state = %+v, err %v", state, err)
	}
	env.stop()
}

// TestWriterFailedBatchRestoresRequestDropsAndRecovers checks that a failed
// batch restores request-time drops and that repeated drops-only failures
// recover without losing counts.
func TestWriterFailedBatchRestoresRequestDropsAndRecovers(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	handle, fault := openTelemetryTestDBWithFault(t)
	env := newWriterEnvWithDB(t, base, DefaultRetention, handle, true)
	env.start()
	env.waitForTimer(writerInterval)
	env.lookup.set("drop-recover", 66)
	at := base.Add(-time.Minute)
	body := logsRequestBytes(t,
		resourceLogs(resourceWithAttrs(map[string]*commonv1.AnyValue{
			"devflow.session": anyString("drop-recover"),
		}), testLogRecord("user_prompt", 1, at, nil), testLogRecord("safety_event", 2, at, nil)),
		resourceLogs(resourceWithAttrs(nil), testLogRecord("user_prompt", 3, at, nil)),
	)
	recorder := postOTLP(t, env.r, otelLogsPath, signalLogs, body, nil)
	info := decodeLogsPartial(t, recorder)
	if info.status != http.StatusOK || info.rejected != 1 || !strings.Contains(info.message, dropNoSessionKey) {
		t.Fatalf("response = %+v, want one no-session-key rejection", info)
	}
	queue, staging, pending := stateCounts(env.r)
	if queue != 1 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 1/0", queue, staging)
	}
	if pending[dropNoSessionKey] != 1 || pending[dropNotKept] != 1 {
		t.Fatalf("pending drops = %+v, want no-session-key 1 and not-kept 1", pending)
	}

	fault.Arm(1)
	env.clk.Advance(writerInterval)
	failed := env.store.next(t)
	if failed.err == nil || !fault.Fired() {
		t.Fatalf("first batch = %+v, want injected failure", failed)
	}
	env.waitForTimer(batchGap)
	if drops := dropsByReason(t, env.db); len(drops) != 0 {
		t.Fatalf("failed batch persisted drops: %+v", drops)
	}
	env.r.mu.Lock()
	restored := make(map[string]int)
	for _, entry := range env.r.state.drops.entries {
		restored[entry.reason] += entry.count
	}
	env.r.mu.Unlock()
	if restored[dropNoSessionKey] != 1 || restored[dropNotKept] != 1 || restored[dropWriteFailed] != 1 {
		t.Fatalf("restored drops = %+v, want no-session-key 1, not-kept 1 and write-failed 1", restored)
	}

	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval)
	fault.Arm(1)
	env.clk.Advance(writerInterval)
	retryFailed := env.store.next(t)
	if retryFailed.err == nil || !fault.Fired() {
		t.Fatalf("drops-only batch = %+v, want injected failure", retryFailed)
	}
	if len(retryFailed.batch.Events) != 0 || len(retryFailed.batch.Points) != 0 {
		t.Fatalf("drops-only retry carried events/points: %d/%d", len(retryFailed.batch.Events), len(retryFailed.batch.Points))
	}
	env.waitForTimer(batchGap)
	if drops := dropsByReason(t, env.db); len(drops) != 0 {
		t.Fatalf("failed drops-only batch persisted drops: %+v", drops)
	}
	env.r.mu.Lock()
	restored = make(map[string]int)
	for _, entry := range env.r.state.drops.entries {
		restored[entry.reason] += entry.count
	}
	env.r.mu.Unlock()
	if restored[dropNoSessionKey] != 1 || restored[dropNotKept] != 1 || restored[dropWriteFailed] != 1 {
		t.Fatalf("restored drops after drops-only failure = %+v", restored)
	}

	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval)
	env.clk.Advance(writerInterval)
	succeeded := env.store.next(t)
	if succeeded.err != nil {
		t.Fatalf("drops-only recovery batch failed: %v", succeeded.err)
	}
	env.waitForTimer(batchGap)
	drops := dropsByReason(t, env.db)
	wantDrops := map[string]int64{dropNoSessionKey: 1, dropNotKept: 1, dropWriteFailed: 1}
	if len(drops) != len(wantDrops) {
		t.Fatalf("stored drops = %+v, want %+v", drops, wantDrops)
	}
	for reason, want := range wantDrops {
		if drops[reason] != want {
			t.Errorf("stored drop %s = %d, want %d", reason, drops[reason], want)
		}
	}
	env.stop()
}

// TestWriterCleanupReschedulesAfterRoundTimeout checks that a cleanup round
// reaching its time limit sets NextRoundAt and resumes at that time.
func TestWriterCleanupReschedulesAfterRoundTimeout(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnvWithDB(t, base, 24*time.Hour, openTelemetryTestDB(t), false)
	oldAt := base.Add(-48 * time.Hour)
	res := env.db.Exec(
		`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?)`,
		1, normalizeTime(oldAt), normalizeTime(oldAt),
	)
	if res.Error != nil {
		t.Fatalf("insert run: %v", res.Error)
	}
	var runID RunID
	if err := env.db.Raw(`SELECT last_insert_rowid()`).Scan(&runID).Error; err != nil {
		t.Fatalf("read run id: %v", err)
	}
	if err := env.db.Transaction(func(tx *gorm.DB) error {
		for i := 0; i < CleanupBatchSize+500; i++ {
			res := tx.Exec(
				`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				int64(runID), 1, "user_prompt", int64(i), normalizeTime(oldAt), normalizeTime(oldAt), `{"prompt_length":1}`,
			)
			if res.Error != nil {
				return res.Error
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("insert expired events: %v", err)
	}

	env.w.ensureWatermarkInitialized(base)
	env.w.ensureCleanupLoaded(base)
	if !env.w.cleanupLoaded || !env.w.nextCleanupAt.Equal(base) {
		t.Fatalf("cleanup loaded = %v, next = %v; want loaded with next %v", env.w.cleanupLoaded, env.w.nextCleanupAt, base)
	}
	if !env.w.runCleanupStep() || env.w.cleanupRound == nil {
		t.Fatal("first cleanup step did not start a round")
	}
	if got := len(readEvents(t, env.db)); got != 500 {
		t.Fatalf("events after first cleanup batch = %d, want 500", got)
	}

	env.clk.Advance(CleanupRoundLimit)
	if !env.w.runCleanupStep() {
		t.Fatal("cleanup step at deadline reported no work")
	}
	wantNext := base.Add(CleanupRoundLimit + CleanupRetryDelay)
	if env.w.cleanupRound != nil {
		t.Fatal("timed-out cleanup round was not cleared")
	}
	if !env.w.nextCleanupAt.Equal(wantNext) {
		t.Fatalf("next cleanup = %v, want %v", env.w.nextCleanupAt, wantNext)
	}
	if got := len(readEvents(t, env.db)); got != 500 {
		t.Fatalf("events after timed-out round = %d, want 500", got)
	}

	env.clk.Advance(time.Minute)
	if env.w.runCleanupStep() {
		t.Fatal("cleanup ran before the rescheduled time")
	}
	if env.w.cleanupRound != nil {
		t.Fatal("cleanup started a round before the rescheduled time")
	}
	if got := len(readEvents(t, env.db)); got != 500 {
		t.Fatalf("events before rescheduled cleanup = %d, want 500", got)
	}

	env.clk.Advance(CleanupRetryDelay - time.Minute)
	if !env.w.runCleanupStep() {
		t.Fatal("cleanup did not restart at the rescheduled time")
	}
	for i := 0; i < 10 && env.w.cleanupRound != nil; i++ {
		env.clk.Advance(CleanupBatchInterval)
		if !env.w.runCleanupStep() {
			t.Fatalf("cleanup continuation %d reported no work", i)
		}
	}
	if env.w.cleanupRound != nil {
		t.Fatal("rescheduled cleanup did not finish")
	}
	if got := len(readEvents(t, env.db)); got != 0 {
		t.Fatalf("events after rescheduled cleanup = %d, want 0", got)
	}
	if runs := readRuns(t, env.db); len(runs) != 0 {
		t.Fatalf("runs after rescheduled cleanup = %+v, want none", runs)
	}
	state, err := LoadCleanupState(env.db)
	if err != nil || !state.Found || state.Retention != 24*time.Hour {
		t.Fatalf("cleanup state = %+v, err %v", state, err)
	}
}

// TestWriterStopPersistsInterruptedBatchAndTailDrops checks that a batch
// interrupted by the stop budget and the remaining queue and staging are all
// counted as stopped and stored in the final drop write.
func TestWriterStopPersistsInterruptedBatchAndTailDrops(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	env.lookup.set("stop-late", 32)
	at := base.Add(-time.Minute)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	env.store.before = func(batch Batch) {
		if len(batch.Events) > 0 {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
	}
	env.sendLogs("stop-late", 450, 1, at)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not enter the first batch")
	}
	if info := env.sendLogs("stop-late-ghost", 5, 1, at); info.status != http.StatusOK {
		t.Fatalf("staged request status = %d", info.status)
	}

	stopDone := make(chan error, 1)
	go func() { stopDone <- env.w.Stop(context.Background()) }()
	waitForCondition(t, "writer stop deadline", func() bool {
		return !env.w.deadline().IsZero()
	})
	// Cancel the write and drain contexts as the real stop timer does, without
	// advancing the logical clock into the final-write reserve: the final
	// drop write runs against the wall clock and must keep its full stop
	// budget instead of only the 500ms reserve.
	env.w.stopWriteCancel()
	env.w.drainCancel()
	close(release)
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after the first batch was released")
	}
	env.stopped = true
	if events := readEvents(t, env.db); len(events) != 0 {
		t.Fatalf("interrupted batch stored events: %+v", events)
	}
	if runs := readRuns(t, env.db); len(runs) != 0 {
		t.Fatalf("interrupted batch stored runs: %+v", runs)
	}
	drops := dropsByReason(t, env.db)
	if drops[dropStopped] != 455 {
		t.Fatalf("stopped drops = %d, want 455; all %+v", drops[dropStopped], drops)
	}
	if drops[dropWriteFailed] != 0 {
		t.Fatalf("write-failed drops = %d, want 0", drops[dropWriteFailed])
	}
	queue, staging, _ := stateCounts(env.r)
	if queue != 0 || staging != 0 {
		t.Fatalf("state after stop = queue %d staging %d, want 0/0", queue, staging)
	}
	logs := env.logBuffer.String()
	for _, want := range []string{"telemetry stopped with undrained records", "telemetry batch write interrupted during stop", dropStopped} {
		if !strings.Contains(logs, want) {
			t.Errorf("stop log missing %q: %s", want, logs)
		}
	}
	if strings.Contains(logs, "stop-late") {
		t.Errorf("stop log contains session key: %s", logs)
	}
}

// TestWriterIdleTracksBackgroundWork checks that Idle follows running batch
// work, waiting periods and stop.
func TestWriterIdleTracksBackgroundWork(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	if !env.w.Idle() {
		t.Fatal("writer is not idle before Start")
	}
	env.start()
	env.waitForTimer(writerInterval)
	if !env.w.Idle() {
		t.Fatal("writer is not idle while waiting for its next round")
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var idleDuringBatch atomic.Bool
	idleDuringBatch.Store(true)
	env.store.before = func(batch Batch) {
		if len(batch.Events) > 0 {
			once.Do(func() {
				close(entered)
				<-release
			})
			idleDuringBatch.Store(env.w.Idle())
		}
	}
	at := base.Add(-time.Minute)
	env.sendRegisteredLogs("key-idle", 24, batchMaxRecords, 1, at)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not start the queued batch")
	}
	if env.w.Idle() {
		t.Fatal("writer reported idle while a batch was running")
	}
	close(release)
	obs := env.store.next(t)
	if obs.err != nil {
		t.Fatalf("batch error: %v", obs.err)
	}
	if idleDuringBatch.Load() {
		t.Fatal("writer reported idle while a batch was running")
	}
	env.waitForTimer(batchGap)
	if !env.w.Idle() {
		t.Fatal("writer is not idle while waiting for the batch gap")
	}
	env.stop()
	if !env.w.Idle() {
		t.Fatal("writer is not idle after Stop")
	}
}

// TestWriterRevalidatesReboundSessionKey checks that telemetry queued under a
// cached session mapping is attributed to the session the key belongs to when
// it is written, and that the handler cache learns the new mapping.
func TestWriterRevalidatesReboundSessionKey(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)

	env.lookup.set("rebind-key", 1)
	if info := env.sendLogs("rebind-key", 1, 1, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("first export response = %+v", info)
	}
	if calls := env.lookup.callCount("rebind-key"); calls != 1 {
		t.Fatalf("lookup calls after first export = %d, want 1", calls)
	}

	env.lookup.set("rebind-key", 2)
	if info := env.sendLogs("rebind-key", 1, 2, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("second export response = %+v", info)
	}
	if calls := env.lookup.callCount("rebind-key"); calls != 1 {
		t.Fatalf("lookup calls after cached second export = %d, want 1", calls)
	}
	queue, staging, _ := stateCounts(env.r)
	if queue != 2 || staging != 0 {
		t.Fatalf("queue/staging = %d/%d, want 2/0", queue, staging)
	}

	env.clk.Advance(writerInterval)
	obs := env.store.next(t)
	if obs.err != nil {
		t.Fatalf("write batch error: %v", obs.err)
	}
	for i, event := range obs.batch.Events {
		if event.SessionID != 2 {
			t.Errorf("batch event %d session = %d, want 2", i, event.SessionID)
		}
	}
	env.waitForTimer(batchGap)
	events := readEvents(t, env.db)
	if len(events) != 2 {
		t.Fatalf("stored events = %+v, want 2", events)
	}
	for i, event := range events {
		if event.SessionID != 2 {
			t.Errorf("stored event %d session = %d, want 2", i, event.SessionID)
		}
	}
	runs := readRuns(t, env.db)
	if len(runs) != 1 || runs[0].SessionID != 2 {
		t.Fatalf("runs = %+v, want one run for session 2", runs)
	}

	callsAfterWrite := env.lookup.callCount("rebind-key")
	if info := env.sendLogs("rebind-key", 1, 3, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("third export response = %+v", info)
	}
	if calls := env.lookup.callCount("rebind-key"); calls != callsAfterWrite {
		t.Fatalf("lookup calls after cache refresh = %d, want %d", calls, callsAfterWrite)
	}
	env.r.mu.Lock()
	last := env.r.state.queue[len(env.r.state.queue)-1]
	env.r.mu.Unlock()
	if last.sessionID != 2 {
		t.Fatalf("queued session after cache refresh = %d, want 2", last.sessionID)
	}
	env.stop()
}

type gatedClock struct {
	*testclock.Clock
	mu      sync.Mutex
	blockAt int
	calls   int
	entered chan struct{}
	release chan struct{}
}

func newGatedClock(base *testclock.Clock) *gatedClock {
	return &gatedClock{Clock: base}
}

func (c *gatedClock) blockAfterCall(n int) {
	c.mu.Lock()
	c.calls = 0
	c.blockAt = n
	c.entered = make(chan struct{})
	c.release = make(chan struct{})
	c.mu.Unlock()
}

func (c *gatedClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.calls++
	call := c.calls
	blockAt := c.blockAt
	entered := c.entered
	release := c.release
	c.mu.Unlock()
	if blockAt > 0 && call == blockAt {
		close(entered)
		<-release
	}
	return c.Clock.After(d)
}

func holdWriteLock(t *testing.T, db *gorm.DB) func() {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	ctx := context.Background()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatalf("acquire lock connection: %v", err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("begin write lock: %v", err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = tx.Rollback()
			_ = conn.Close()
		})
	}
}

// TestWriterStopAbortsDrainWriteWaitingForLock checks that a write waiting for
// the SQLite write lock during stop ends within the stop budget.
func TestWriterStopAbortsDrainWriteWaitingForLock(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	releaseLock := holdWriteLock(t, env.db)
	defer releaseLock()
	env.lookup.set("lock-stop", 71)
	at := base.Add(-time.Minute)
	env.sendLogs("lock-stop", 5, 1, at)

	stopDone := make(chan error, 1)
	go func() { stopDone <- env.w.Stop(context.Background()) }()
	waitForCondition(t, "writer stop deadline", func() bool {
		return !env.w.deadline().IsZero()
	})
	waitForCondition(t, "drain to take queued records", func() bool {
		queue, _, _ := stateCounts(env.r)
		return queue == 0
	})
	env.clk.Advance(stopDrainLimit - stopFinalWriteBudget)
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		env.stopped = true
		t.Fatal("Stop waited for the SQLite busy timeout instead of the stop budget")
	}
	env.stopped = true
}

// TestWriterStopPersistsStoppedCountsAfterWriteLockRelease checks that a drain
// write canceled by the stop budget records stopped drops, and the final write
// stores them once the write lock is free.
func TestWriterStopPersistsStoppedCountsAfterWriteLockRelease(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	releaseLock := holdWriteLock(t, env.db)
	env.lookup.set("lock-stopped", 72)
	at := base.Add(-time.Minute)
	env.sendLogs("lock-stopped", 5, 1, at)

	stopDone := make(chan error, 1)
	go func() { stopDone <- env.w.Stop(context.Background()) }()
	waitForCondition(t, "writer stop deadline", func() bool {
		return !env.w.deadline().IsZero()
	})
	waitForCondition(t, "drain to take queued records", func() bool {
		queue, _, _ := stateCounts(env.r)
		return queue == 0
	})
	// Cancel the drain write as the stop timer does, without advancing the
	// logical clock into the final-write reserve, and wait for the canceled
	// write to record its stopped drops before releasing the lock.
	env.w.drainCancel()
	waitForCondition(t, "drain write cancellation", func() bool {
		return strings.Contains(env.logBuffer.String(), "telemetry batch write interrupted during stop")
	})
	releaseLock()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not finish after the write lock was released")
	}
	env.stopped = true
	if events := readEvents(t, env.db); len(events) != 0 {
		t.Fatalf("stored events = %+v, want none", events)
	}
	if got := dropsByReason(t, env.db)[dropStopped]; got != 5 {
		t.Fatalf("stopped drops = %d, want 5; all %+v", got, dropsByReason(t, env.db))
	}
}

// TestWriterStopBoundedByWallClockWithWriteLock checks that stopping while a
// queued write waits for a real SQLite write lock still finishes within the
// five-second budget and stores the interrupted records as stopped.
func TestWriterStopBoundedByWallClockWithWriteLock(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	releaseLock := holdWriteLock(t, env.db)
	defer releaseLock()
	env.lookup.set("wall-clock-lock-stop", 73)
	at := base.Add(-time.Minute)
	env.sendLogs("wall-clock-lock-stop", 5, 1, at)

	stopDone := make(chan error, 1)
	stopStart := time.Now()
	go func() { stopDone <- env.w.Stop(context.Background()) }()
	select {
	case <-env.w.drainCtx.Done():
	case err := <-stopDone:
		t.Fatalf("Stop finished while the write lock was still held: %v", err)
	case <-time.After(6 * time.Second):
		t.Fatal("stop budget did not cancel the drain write")
	}
	releaseLock()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not finish after the write lock was released")
	}
	elapsed := time.Since(stopStart)
	env.stopped = true
	if elapsed >= stopDrainLimit {
		t.Fatalf("Stop took %s, want less than %s", elapsed, stopDrainLimit)
	}
	if events := readEvents(t, env.db); len(events) != 0 {
		t.Fatalf("stored events = %+v, want none", events)
	}
	if got := dropsByReason(t, env.db)[dropStopped]; got != 5 {
		t.Fatalf("stopped drops = %d, want 5; all %+v", got, dropsByReason(t, env.db))
	}
}

// TestWriterStopSetsStoppingAndDeadlineTogether checks that marking the
// receiver as stopping without a writer stop request does not drop staged
// records without their stopped count.
func TestWriterStopSetsStoppingAndDeadlineTogether(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)
	if info := env.sendLogs("ghost-stop", 3, 1, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("staging response = %+v", info)
	}
	env.r.markStopping()
	env.clk.Advance(writerInterval)
	select {
	case got := <-env.waitCh:
		if got != writerInterval {
			t.Fatalf("writer timer after stopping mark = %s, want %s", got, writerInterval)
		}
	case <-env.w.done:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not re-arm or stop after the stopping mark")
	}
	if err := env.w.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	env.stopped = true
	if got := dropsByReason(t, env.db)[dropStopped]; got != 3 {
		t.Fatalf("stopped drops = %d, want 3; all %+v", got, dropsByReason(t, env.db))
	}
}

// TestWriterStopPersistsStoppedCountsWhenLockOutlastsReservedBudget checks that
// the final stopped-drop write uses the remaining stop budget rather than a
// fixed cap, so a write lock held for longer than the drain reservation still
// lets the count persist.
func TestWriterStopPersistsStoppedCountsWhenLockOutlastsReservedBudget(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)
	if info := env.sendLogs("ghost-lock-budget", 4, 1, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("staging response = %+v", info)
	}
	if queue, staging, _ := stateCounts(env.r); queue != 0 || staging != 4 {
		t.Fatalf("queue/staging = %d/%d, want 0/4", queue, staging)
	}
	releaseLock := holdWriteLock(t, env.db)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(releaseLock) }
	defer release()

	stopDone := make(chan error, 1)
	go func() { stopDone <- env.w.Stop(context.Background()) }()
	waitForCondition(t, "writer stop deadline", func() bool {
		return !env.w.deadline().IsZero()
	})
	const lockHold = 800 * time.Millisecond
	timer := time.AfterFunc(lockHold, release)
	defer timer.Stop()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not persist the stopped count after the write lock was released")
	}
	env.stopped = true
	if got := dropsByReason(t, env.db)[dropStopped]; got != 4 {
		t.Fatalf("stopped drops = %d, want 4; all %+v", got, dropsByReason(t, env.db))
	}
	if logs := env.logBuffer.String(); strings.Contains(logs, "skipped after deadline") {
		t.Fatalf("final drop write was skipped after the reserved budget: %s", logs)
	}
}

// TestWriterStopSkipsFinalDropWriteAfterLogicalDeadline checks that
// finishStopped compares the logical stop deadline and does not attempt a write
// once the clock has advanced past it.
func TestWriterStopSkipsFinalDropWriteAfterLogicalDeadline(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	at := base.Add(-time.Minute)
	if info := env.sendLogs("ghost-logical-deadline", 2, 1, at); info.status != http.StatusOK || info.rejected != 0 {
		t.Fatalf("staging response = %+v", info)
	}
	var attempts atomic.Int32
	env.store.before = func(Batch) { attempts.Add(1) }
	env.w.requestStop()
	env.clk.Advance(stopDrainLimit + time.Second)
	env.w.finishStopped()
	env.w.releaseStopResources()
	env.stopped = true
	if got := attempts.Load(); got != 0 {
		t.Fatalf("finishStopped attempted %d writes after the logical stop deadline", got)
	}
	if got := dropsByReason(t, env.db)[dropStopped]; got != 0 {
		t.Fatalf("stored stopped drops = %d, want 0", got)
	}
	if logs := env.logBuffer.String(); !strings.Contains(logs, "skipped after deadline") {
		t.Fatalf("log missing skipped-after-deadline message: %s", logs)
	}
}

// TestWriterIdleFalseWhenQueueReachesThresholdWithoutObservedWake checks the
// window where a request has enqueued enough records to wake the writer but the
// wake signal has not been observed yet: Idle must still report false.
func TestWriterIdleFalseWhenQueueReachesThresholdWithoutObservedWake(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.start()
	env.waitForTimer(writerInterval)
	at := base.Add(-time.Minute)
	event := mustWhitelistEvent(t, LogRecord{Name: "user_prompt", Sequence: 1, At: at})
	env.r.mu.Lock()
	for i := 0; i < batchMaxRecords; i++ {
		record := eventQueuedRecord("key-idle-window", 1, at, event)
		if !env.r.state.enqueueLocked(record) {
			env.r.mu.Unlock()
			t.Fatalf("enqueue %d failed", i)
		}
	}
	threshold := env.r.state.queueThresholdReachedLocked()
	env.r.mu.Unlock()
	if !threshold {
		t.Fatal("queue did not reach the wake threshold")
	}
	if env.w.Idle() {
		t.Fatal("writer reported idle while the queue had reached the wake threshold")
	}
	env.stop()
}

// TestReceiveSignalsWakeWhileHoldingReceiverLock checks that accept keeps the
// receiver lock until the wake call completes, so another goroutine cannot see
// an enqueued threshold without the wake recorded.
func TestReceiveSignalsWakeWhileHoldingReceiverLock(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	at := base.Add(-time.Minute)
	event := mustWhitelistEvent(t, LogRecord{Name: "user_prompt", Sequence: 1, At: at})
	kept := make([]keptRecord, batchMaxRecords)
	for i := range kept {
		kept[i] = keptRecord{key: "key-wake-lock", kind: recordEvent, event: event}
	}
	env.r.mu.Lock()
	env.r.state.sessions.put("key-wake-lock", 9)
	env.r.mu.Unlock()

	env.w.stateMu.Lock()
	stateReleased := false
	releaseState := func() {
		if !stateReleased {
			stateReleased = true
			env.w.stateMu.Unlock()
		}
	}
	defer releaseState()
	acceptDone := make(chan error, 1)
	go func() {
		acceptDone <- env.r.accept(context.Background(), kept, at, map[string]int{})
	}()

	held := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if env.r.mu.TryLock() {
			env.r.mu.Unlock()
			time.Sleep(2 * time.Millisecond)
			continue
		}
		held = true
		break
	}
	if !held {
		t.Fatal("accept did not hold the receiver lock while signaling the wake")
	}
	time.Sleep(20 * time.Millisecond)
	if env.r.mu.TryLock() {
		env.r.mu.Unlock()
		releaseState()
		<-acceptDone
		t.Fatal("accept released the receiver lock before signaling the wake")
	}
	releaseState()
	select {
	case err := <-acceptDone:
		if err != nil {
			t.Fatalf("accept: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("accept did not complete after the wake lock was released")
	}
	env.stopped = true
}

// TestWriterIdleStaysBusyAcrossRoundToGap checks that Idle is false while the
// writer moves from a finished round into the batch gap wait.
func TestWriterIdleStaysBusyAcrossRoundToGap(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	gated := newGatedClock(env.clk)
	env.r.clk = gated
	env.w.clk = gated
	env.start()
	env.waitForTimer(writerInterval)
	gated.blockAfterCall(1)
	released := false
	release := func() {
		if !released {
			released = true
			close(gated.release)
		}
	}
	defer release()
	env.sendRegisteredLogs("key-idle-window", 99, batchMaxRecords, 1, base.Add(-time.Minute))
	select {
	case <-gated.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("writer did not enter the batch gap wait")
	}
	if env.w.Idle() {
		t.Fatal("writer reported idle while transitioning from a round to the batch gap")
	}
	release()
	env.waitForTimer(batchGap)
	if !env.w.Idle() {
		t.Fatal("writer is not idle while waiting for the batch gap")
	}
	env.stop()
}

// TestWriterIdleNotIdleWithPendingWake checks that Idle stays false after a
// wake signal has been consumed and before the writer marks the round running.
func TestWriterIdleNotIdleWithPendingWake(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	clk := testclock.New(base)
	w := &writer{
		clk:          clk,
		wakeCh:       make(chan struct{}, 1),
		started:      true,
		ledgerSynced: true,
		waitUntil:    base.Add(time.Second),
	}
	w.wake()
	<-w.wakeCh
	if w.Idle() {
		t.Fatal("writer reported idle after consuming a wake signal")
	}
	w.wakeRunning()
	if w.Idle() {
		t.Fatal("writer reported idle while marked running")
	}
	w.setWaiting(base.Add(time.Second), false)
	if !w.Idle() {
		t.Fatal("writer is not idle after entering its wait")
	}
	w.wake()
	<-w.wakeCh
	w.wake()
	w.wakeRunning()
	w.setWaiting(base.Add(time.Second), false)
	if w.Idle() {
		t.Fatal("writer reported idle while a second wake signal was still buffered")
	}
}

func TestWriterModuleRoutesAndNames(t *testing.T) {
	t.Parallel()
	mod := Module(Options{})
	if mod.Name != ModuleName {
		t.Fatalf("module name = %q, want %q", mod.Name, ModuleName)
	}
	if len(mod.Provides) != 2 || mod.Init == nil || mod.Start == nil || mod.Stop == nil {
		t.Fatalf("module declaration incomplete: %+v", mod)
	}
	handle := dbtest.Open(t, Module(Options{Retention: time.Hour}))
	for _, table := range []string{"telemetry_state", "telemetry_runs", "telemetry_drops"} {
		if !handle.Migrator().HasTable(table) {
			t.Errorf("module migrations did not create %s", table)
		}
	}
}
