package worker_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

var _ worker.Idler = (*worker.Loop)(nil)

var testOrigin = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type capturedRecord struct {
	level   slog.Level
	message string
	attrs   map[string]slog.Value
}

type captureHandler struct {
	mu      sync.Mutex
	records []capturedRecord
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	rec := capturedRecord{level: r.Level, message: r.Message, attrs: map[string]slog.Value{}}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, rec)
	h.mu.Unlock()
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureHandler) snapshot() []capturedRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedRecord, len(h.records))
	copy(out, h.records)
	return out
}

func loggedContext() (context.Context, *captureHandler, context.CancelFunc) {
	h := &captureHandler{}
	ctx := log.WithLogger(context.Background(), slog.New(h))
	ctx, cancel := context.WithCancel(ctx)
	return ctx, h, cancel
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func waitIdle(t *testing.T, l *worker.Loop) {
	t.Helper()
	waitFor(t, "loop to be idle", l.Idle)
}

type outcome struct {
	err        error
	panicValue any
}

type sequenceRun struct {
	mu       sync.Mutex
	outcomes []outcome
	calls    atomic.Int64
	started  chan int64
}

func newSequenceRun(outcomes ...outcome) *sequenceRun {
	return &sequenceRun{outcomes: outcomes, started: make(chan int64, 64)}
}

func (s *sequenceRun) run(context.Context) error {
	n := s.calls.Add(1)
	s.started <- n
	s.mu.Lock()
	var out outcome
	if int(n) <= len(s.outcomes) {
		out = s.outcomes[n-1]
	}
	s.mu.Unlock()
	if out.panicValue != nil {
		panic(out.panicValue)
	}
	return out.err
}

type blockingRun struct {
	calls     atomic.Int64
	active    atomic.Int64
	maxActive atomic.Int64
	started   chan int64
	release   chan error
}

func newBlockingRun() *blockingRun {
	return &blockingRun{started: make(chan int64, 64), release: make(chan error)}
}

func (b *blockingRun) run(ctx context.Context) error {
	n := b.calls.Add(1)
	cur := b.active.Add(1)
	for {
		seen := b.maxActive.Load()
		if cur <= seen || b.maxActive.CompareAndSwap(seen, cur) {
			break
		}
	}
	defer b.active.Add(-1)
	b.started <- n
	select {
	case err := <-b.release:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func waitRuns(t *testing.T, l *worker.Loop, calls *atomic.Int64, want int64) {
	t.Helper()
	waitFor(t, fmt.Sprintf("run count to reach %d", want), func() bool {
		return calls.Load() >= want
	})
	waitIdle(t, l)
}

func panicInTest(v any) {
	panic(v)
}

func expectPanic(t *testing.T, what string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s did not panic", what)
		}
	}()
	fn()
}

type controlledClock struct {
	base        *testclock.Clock
	mu          sync.Mutex
	channels    []chan time.Time
	durations   []time.Duration
	afterCalled chan struct{}
}

func newControlledClock(base *testclock.Clock) *controlledClock {
	return &controlledClock{base: base, afterCalled: make(chan struct{}, 64)}
}

func (c *controlledClock) Now() time.Time { return c.base.Now() }

func (c *controlledClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	c.channels = append(c.channels, ch)
	c.durations = append(c.durations, d)
	c.mu.Unlock()
	select {
	case c.afterCalled <- struct{}{}:
	default:
	}
	return ch
}

func (c *controlledClock) last() (chan time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.channels)
	if n == 0 {
		return nil, 0
	}
	return c.channels[n-1], c.durations[n-1]
}

func (c *controlledClock) waitAfter(t *testing.T) (chan time.Time, time.Duration) {
	t.Helper()
	select {
	case <-c.afterCalled:
	default:
		t.Fatal("After was not called before the clock became idle")
	}
	return c.last()
}

type fakeClock struct {
	mu          sync.Mutex
	now         time.Time
	channels    []chan time.Time
	durations   []time.Duration
	afterCalled chan struct{}
}

func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{now: now, afterCalled: make(chan struct{}, 64)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) setNow(now time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	c.channels = append(c.channels, ch)
	c.durations = append(c.durations, d)
	c.mu.Unlock()
	select {
	case c.afterCalled <- struct{}{}:
	default:
	}
	return ch
}

func (c *fakeClock) last() (chan time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.channels)
	if n == 0 {
		return nil, 0
	}
	return c.channels[n-1], c.durations[n-1]
}

func (c *fakeClock) waitDurations() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.durations...)
}

type advanceOnFirstAfterClock struct {
	base      *testclock.Clock
	advanceBy time.Duration
	once      sync.Once
}

func (c *advanceOnFirstAfterClock) Now() time.Time { return c.base.Now() }

func (c *advanceOnFirstAfterClock) After(d time.Duration) <-chan time.Time {
	c.once.Do(func() { c.base.Advance(c.advanceBy) })
	return c.base.After(d)
}

type stepAfterClock struct {
	base  *fakeClock
	steps map[int]time.Duration
	mu    sync.Mutex
	calls int
}

func (c *stepAfterClock) Now() time.Time { return c.base.Now() }

func (c *stepAfterClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.calls++
	delta := c.steps[c.calls]
	c.mu.Unlock()
	if delta != 0 {
		c.base.setNow(c.base.Now().Add(delta))
	}
	return c.base.After(d)
}

type countingClock struct {
	base  clock.Clock
	after atomic.Int64
}

func (c *countingClock) Now() time.Time { return c.base.Now() }

func (c *countingClock) After(d time.Duration) <-chan time.Time {
	c.after.Add(1)
	return c.base.After(d)
}

func attrText(rec capturedRecord, key string) string {
	v, ok := rec.attrs[key]
	if !ok {
		return ""
	}
	return fmt.Sprint(v.Any())
}

func expectDurations(t *testing.T, what string, got, want []time.Duration) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
}

// TestStartRunsImmediately checks Start returns while the first run is active, Idle stays false until it ends, and Wake before Start has no effect.
func TestStartRunsImmediately(t *testing.T) {
	ctx, h, cancel := loggedContext()
	defer cancel()
	clk := testclock.New(testOrigin)
	br := newBlockingRun()
	l := worker.New(clk, worker.Options{Name: "immediate"}, br.run)

	if !l.Idle() {
		t.Fatal("Idle before Start = false, want true")
	}
	l.Wake()
	if !l.Idle() {
		t.Fatal("Idle after Wake before Start = false, want true")
	}

	l.Start(ctx)
	defer l.Stop()
	if l.Idle() {
		t.Fatal("Idle immediately after Start = true, want false")
	}
	if got := <-br.started; got != 1 {
		t.Fatalf("first run number = %d, want 1", got)
	}
	if l.Idle() {
		t.Fatal("Idle while first run is active = true, want false")
	}
	br.release <- nil
	waitIdle(t, l)
	if got := br.calls.Load(); got != 1 {
		t.Fatalf("run count after first run = %d, want 1", got)
	}
	if got := len(h.snapshot()); got != 0 {
		t.Fatalf("successful run wrote %d log records, want 0", got)
	}
}

// TestIntervalFromRunStart checks the interval is measured from the run start and a future deadline counts as idle.
func TestIntervalFromRunStart(t *testing.T) {
	clk := testclock.New(testOrigin)
	br := newBlockingRun()
	l := worker.New(clk, worker.Options{Name: "interval", Every: 10 * time.Second}, br.run)
	l.Start(context.Background())
	defer l.Stop()

	if got := <-br.started; got != 1 {
		t.Fatalf("first run number = %d, want 1", got)
	}
	clk.Advance(6 * time.Second)
	br.release <- nil
	waitIdle(t, l)
	if !l.Idle() {
		t.Fatal("Idle while waiting for a future interval deadline = false, want true")
	}

	clk.Advance(3 * time.Second)
	if !l.Idle() {
		t.Fatal("Idle before the interval deadline = false, want true")
	}
	if got := br.calls.Load(); got != 1 {
		t.Fatalf("run count before deadline = %d, want 1", got)
	}

	clk.Advance(time.Second)
	if l.Idle() {
		t.Fatal("Idle at the interval deadline before handling = true, want false")
	}
	if got := <-br.started; got != 2 {
		t.Fatalf("second run number = %d, want 2", got)
	}
	if l.Idle() {
		t.Fatal("Idle during second run = true, want false")
	}
	br.release <- nil
	waitIdle(t, l)
	if got := br.calls.Load(); got != 2 {
		t.Fatalf("run count after second run = %d, want 2", got)
	}
}

// TestRunLongerThanIntervalRunsOnceMore checks a run that outlasts its interval triggers one immediate run without catching up missed intervals.
func TestRunLongerThanIntervalRunsOnceMore(t *testing.T) {
	clk := testclock.New(testOrigin)
	br := newBlockingRun()
	l := worker.New(clk, worker.Options{Name: "overrun", Every: 10 * time.Second}, br.run)
	l.Start(context.Background())
	defer l.Stop()

	if got := <-br.started; got != 1 {
		t.Fatalf("first run number = %d, want 1", got)
	}
	clk.Advance(15 * time.Second)
	br.release <- nil

	if got := <-br.started; got != 2 {
		t.Fatalf("second run number = %d, want 2", got)
	}
	if l.Idle() {
		t.Fatal("Idle during immediate follow-up run = true, want false")
	}
	br.release <- nil
	waitIdle(t, l)
	if got := br.calls.Load(); got != 2 {
		t.Fatalf("run count after overrun = %d, want 2", got)
	}

	clk.Advance(9 * time.Second)
	if got := br.calls.Load(); got != 2 {
		t.Fatalf("missed intervals caused extra run: count = %d, want 2", got)
	}
	if !l.Idle() {
		t.Fatal("Idle before next interval = false, want true")
	}
	clk.Advance(time.Second)
	if got := <-br.started; got != 3 {
		t.Fatalf("third run number = %d, want 3", got)
	}
	br.release <- nil
	waitIdle(t, l)
}

// TestWakeImmediatelyAfterStartRunsAgain checks a wake arriving right after Start produces one run beyond the initial run.
func TestWakeImmediatelyAfterStartRunsAgain(t *testing.T) {
	clk := testclock.New(testOrigin)
	var calls atomic.Int64
	run := func(context.Context) error {
		calls.Add(1)
		return nil
	}
	l := worker.New(clk, worker.Options{Name: "early-wake"}, run)
	l.Start(context.Background())
	defer l.Stop()
	l.Wake()
	waitRuns(t, l, &calls, 2)
	if got := calls.Load(); got != 2 {
		t.Fatalf("run count after early wake = %d, want 2", got)
	}
}

// TestWakesDuringRunCoalesceToOneMore checks multiple wakes during a run produce only one additional run.
func TestWakesDuringRunCoalesceToOneMore(t *testing.T) {
	clk := testclock.New(testOrigin)
	br := newBlockingRun()
	l := worker.New(clk, worker.Options{Name: "coalesce"}, br.run)
	l.Start(context.Background())
	defer l.Stop()

	if got := <-br.started; got != 1 {
		t.Fatalf("first run number = %d, want 1", got)
	}
	for i := 0; i < 5; i++ {
		l.Wake()
		if l.Idle() {
			t.Fatalf("Idle while run active and wake pending = true, want false")
		}
	}
	br.release <- nil
	if got := <-br.started; got != 2 {
		t.Fatalf("second run number = %d, want 2", got)
	}
	br.release <- nil
	waitIdle(t, l)
	if got := br.calls.Load(); got != 2 {
		t.Fatalf("run count after coalesced wakes = %d, want 2", got)
	}
	runtime.Gosched()
	if got := br.calls.Load(); got != 2 {
		t.Fatalf("extra run after coalesced wakes: count = %d, want 2", got)
	}
}

// TestOnlyOneRunAtATime checks wake and timer triggers never overlap two runs.
func TestOnlyOneRunAtATime(t *testing.T) {
	clk := testclock.New(testOrigin)
	br := newBlockingRun()
	l := worker.New(clk, worker.Options{Name: "serial", Every: 5 * time.Second}, br.run)
	l.Start(context.Background())
	defer l.Stop()

	if got := <-br.started; got != 1 {
		t.Fatalf("first run number = %d, want 1", got)
	}
	for i := 0; i < 8; i++ {
		l.Wake()
		clk.Advance(time.Second)
	}
	if got := br.maxActive.Load(); got != 1 {
		t.Fatalf("max concurrent runs during first run = %d, want 1", got)
	}
	br.release <- nil
	if got := <-br.started; got < 2 {
		t.Fatalf("second run number = %d, want at least 2", got)
	}
	br.release <- nil
	waitIdle(t, l)
	if got := br.maxActive.Load(); got != 1 {
		t.Fatalf("max concurrent runs = %d, want 1", got)
	}
}

// TestWakeResetsInterval checks a wake-triggered run restarts the interval from its own start.
func TestWakeResetsInterval(t *testing.T) {
	clk := testclock.New(testOrigin)
	seq := newSequenceRun()
	l := worker.New(clk, worker.Options{Name: "wake-interval", Every: 10 * time.Second}, seq.run)
	l.Start(context.Background())
	defer l.Stop()

	waitIdle(t, l)
	if got := seq.calls.Load(); got != 1 {
		t.Fatalf("initial run count = %d, want 1", got)
	}

	clk.Advance(6 * time.Second)
	l.Wake()
	waitRuns(t, l, &seq.calls, 2)
	if got := seq.calls.Load(); got != 2 {
		t.Fatalf("run count after wake = %d, want 2", got)
	}

	clk.Advance(9 * time.Second)
	if got := seq.calls.Load(); got != 2 {
		t.Fatalf("run happened before the wake-triggered interval expired: count = %d, want 2", got)
	}
	if !l.Idle() {
		t.Fatal("Idle before wake-triggered interval deadline = false, want true")
	}
	clk.Advance(time.Second)
	waitRuns(t, l, &seq.calls, 3)
	if got := seq.calls.Load(); got != 3 {
		t.Fatalf("run count after wake-triggered interval = %d, want 3", got)
	}
}

// TestAdvanceHoursTriggersOneExtraRun checks advancing the clock past several intervals causes only one extra run.
func TestAdvanceHoursTriggersOneExtraRun(t *testing.T) {
	clk := testclock.New(testOrigin)
	seq := newSequenceRun()
	l := worker.New(clk, worker.Options{Name: "hours", Every: time.Hour}, seq.run)
	l.Start(context.Background())
	defer l.Stop()

	waitRuns(t, l, &seq.calls, 1)
	clk.Advance(3 * time.Hour)
	waitRuns(t, l, &seq.calls, 2)
	if got := seq.calls.Load(); got != 2 {
		t.Fatalf("run count after advancing three hours = %d, want 2", got)
	}
	clk.Advance(time.Hour)
	waitRuns(t, l, &seq.calls, 3)
	if got := seq.calls.Load(); got != 3 {
		t.Fatalf("run count after next interval = %d, want 3", got)
	}
}

// TestBackoffDoublesCapsAndResets checks retry delays double from Min to Max and restart from Min after success.
func TestBackoffDoublesCapsAndResets(t *testing.T) {
	clk := testclock.New(testOrigin)
	seq := newSequenceRun(
		outcome{err: errors.New("fail 1")},
		outcome{err: errors.New("fail 2")},
		outcome{err: errors.New("fail 3")},
		outcome{err: errors.New("fail 4")},
		outcome{},
		outcome{err: errors.New("fail 5")},
		outcome{},
	)
	l := worker.New(clk, worker.Options{
		Name: "backoff", MinBackoff: time.Second, MaxBackoff: 4 * time.Second,
	}, seq.run)
	l.Start(context.Background())
	defer l.Stop()

	waitRuns(t, l, &seq.calls, 1)
	if got := seq.calls.Load(); got != 1 {
		t.Fatalf("run count after first failure = %d, want 1", got)
	}
	if !l.Idle() {
		t.Fatal("Idle while waiting for a future retry = false, want true")
	}
	clk.Advance(999 * time.Millisecond)
	if got := seq.calls.Load(); got != 1 {
		t.Fatalf("retry ran before one second: count = %d, want 1", got)
	}
	if !l.Idle() {
		t.Fatal("Idle before first retry deadline = false, want true")
	}
	clk.Advance(time.Millisecond)
	waitRuns(t, l, &seq.calls, 2)

	clk.Advance(2 * time.Second)
	waitRuns(t, l, &seq.calls, 3)
	if got := seq.calls.Load(); got != 3 {
		t.Fatalf("run count after second retry = %d, want 3", got)
	}

	clk.Advance(3 * time.Second)
	if got := seq.calls.Load(); got != 3 {
		t.Fatalf("capped retry ran early: count = %d, want 3", got)
	}
	if !l.Idle() {
		t.Fatal("Idle before capped retry deadline = false, want true")
	}
	clk.Advance(time.Second)
	waitRuns(t, l, &seq.calls, 4)

	clk.Advance(3 * time.Second)
	if got := seq.calls.Load(); got != 4 {
		t.Fatalf("retry after reaching cap ran early: count = %d, want 4", got)
	}
	clk.Advance(time.Second)
	waitRuns(t, l, &seq.calls, 5)

	if !l.Idle() {
		t.Fatal("Idle after successful run = false, want true")
	}
	l.Wake()
	waitRuns(t, l, &seq.calls, 6)
	clk.Advance(999 * time.Millisecond)
	if got := seq.calls.Load(); got != 6 {
		t.Fatalf("retry after success ran before MinBackoff: count = %d, want 6", got)
	}
	clk.Advance(time.Millisecond)
	waitRuns(t, l, &seq.calls, 7)
	if got := seq.calls.Load(); got != 7 {
		t.Fatalf("run count after reset backoff retry = %d, want 7", got)
	}
}

// TestZeroBackoffWaitsForNextTrigger checks a zero backoff schedules no retry and waits for a wake or the interval.
func TestZeroBackoffWaitsForNextTrigger(t *testing.T) {
	t.Run("wake", func(t *testing.T) {
		clk := testclock.New(testOrigin)
		seq := newSequenceRun(outcome{err: errors.New("fail")}, outcome{})
		l := worker.New(clk, worker.Options{Name: "no-retry"}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitRuns(t, l, &seq.calls, 1)
		clk.Advance(time.Hour)
		if got := seq.calls.Load(); got != 1 {
			t.Fatalf("run count after advancing with zero backoff = %d, want 1", got)
		}
		if !l.Idle() {
			t.Fatal("Idle after failed run with zero backoff = false, want true")
		}
		l.Wake()
		waitRuns(t, l, &seq.calls, 2)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run count after wake = %d, want 2", got)
		}
	})

	t.Run("interval", func(t *testing.T) {
		clk := testclock.New(testOrigin)
		seq := newSequenceRun(outcome{err: errors.New("fail")}, outcome{})
		l := worker.New(clk, worker.Options{Name: "no-backoff-interval", Every: 10 * time.Second}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitRuns(t, l, &seq.calls, 1)
		clk.Advance(9 * time.Second)
		if got := seq.calls.Load(); got != 1 {
			t.Fatalf("run count before interval = %d, want 1", got)
		}
		if !l.Idle() {
			t.Fatal("Idle before interval = false, want true")
		}
		clk.Advance(time.Second)
		waitRuns(t, l, &seq.calls, 2)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run count at interval = %d, want 2", got)
		}
	})
}

// TestClockBackwardWaitAtMostEvery checks a backward clock step does not delay a run past the first full-length timer's deadline.
func TestClockBackwardWaitAtMostEvery(t *testing.T) {
	clk := newFakeClock(testOrigin)
	seq := newSequenceRun()
	l := worker.New(clk, worker.Options{Name: "backward", Every: 10 * time.Second}, seq.run)
	l.Start(context.Background())
	defer l.Stop()

	waitIdle(t, l)
	<-clk.afterCalled
	firstCh, firstWait := clk.last()
	if firstWait != 10*time.Second {
		t.Fatalf("first wait = %v, want 10s", firstWait)
	}

	clk.setNow(testOrigin.Add(-100 * time.Second))
	firstCh <- clk.Now()

	waitRuns(t, l, &seq.calls, 2)
	if got := seq.calls.Load(); got != 2 {
		t.Fatalf("run count after backward clock jump = %d, want 2", got)
	}
}

// TestPanicRecoveredLogsValueAndStack checks a panicking run is treated as a failure, logs the value and stack, and the loop keeps working.
func TestPanicRecoveredLogsValueAndStack(t *testing.T) {
	ctx, h, cancel := loggedContext()
	defer cancel()
	clk := testclock.New(testOrigin)
	var calls atomic.Int64
	run := func(context.Context) error {
		if calls.Add(1) == 1 {
			panicInTest("boom-value")
		}
		return nil
	}
	l := worker.New(clk, worker.Options{
		Name: "panicker", MinBackoff: time.Second, MaxBackoff: 4 * time.Second,
	}, run)
	l.Start(ctx)
	defer l.Stop()

	waitRuns(t, l, &calls, 1)
	records := h.snapshot()
	if len(records) != 1 {
		t.Fatalf("log records after panic = %d, want 1", len(records))
	}
	rec := records[0]
	if rec.level != slog.LevelError {
		t.Fatalf("panic log level = %v, want Error", rec.level)
	}
	if got := attrText(rec, "name"); got != "panicker" {
		t.Fatalf("panic log name = %q, want panicker", got)
	}
	if got := attrText(rec, "failures"); got != "1" {
		t.Fatalf("panic log failure count = %q, want 1", got)
	}
	if got := attrText(rec, "panic"); !strings.Contains(got, "boom-value") {
		t.Fatalf("panic log panic value = %q, want it to contain boom-value", got)
	}
	if got := attrText(rec, "stack"); !strings.Contains(got, "goroutine") || !strings.Contains(got, "panicInTest") {
		t.Fatalf("panic log stack = %q, want a goroutine stack naming panicInTest", got)
	}

	clk.Advance(time.Second)
	waitRuns(t, l, &calls, 2)
	l.Wake()
	waitRuns(t, l, &calls, 3)
	if got := calls.Load(); got != 3 {
		t.Fatalf("run count after recovery = %d, want 3", got)
	}
	if got := len(h.snapshot()); got != 1 {
		t.Fatalf("log records after recovery = %d, want 1", got)
	}
}

// TestFailureLogsNameAndConsecutiveFailures checks each failure logs Name and the consecutive failure count, resetting after success.
func TestFailureLogsNameAndConsecutiveFailures(t *testing.T) {
	ctx, h, cancel := loggedContext()
	defer cancel()
	clk := testclock.New(testOrigin)
	seq := newSequenceRun(
		outcome{err: errors.New("first failure")},
		outcome{err: errors.New("second failure")},
		outcome{},
		outcome{err: errors.New("third failure")},
	)
	l := worker.New(clk, worker.Options{
		Name: "observer", MinBackoff: time.Second, MaxBackoff: 2 * time.Second,
	}, seq.run)
	l.Start(ctx)
	defer l.Stop()

	waitRuns(t, l, &seq.calls, 1)
	records := h.snapshot()
	if len(records) != 1 {
		t.Fatalf("log records after first failure = %d, want 1", len(records))
	}
	if got := attrText(records[0], "name"); got != "observer" {
		t.Fatalf("first failure name = %q, want observer", got)
	}
	if got := attrText(records[0], "failures"); got != "1" {
		t.Fatalf("first failure count = %q, want 1", got)
	}
	if got := attrText(records[0], "error"); !strings.Contains(got, "first failure") {
		t.Fatalf("first failure error = %q, want first failure", got)
	}

	clk.Advance(time.Second)
	waitRuns(t, l, &seq.calls, 2)
	records = h.snapshot()
	if len(records) != 2 {
		t.Fatalf("log records after second failure = %d, want 2", len(records))
	}
	if got := attrText(records[1], "failures"); got != "2" {
		t.Fatalf("second failure count = %q, want 2", got)
	}
	if got := attrText(records[1], "name"); got != "observer" {
		t.Fatalf("second failure name = %q, want observer", got)
	}

	clk.Advance(2 * time.Second)
	waitRuns(t, l, &seq.calls, 3)
	if got := len(h.snapshot()); got != 2 {
		t.Fatalf("successful run wrote a log record: records = %d, want 2", got)
	}

	l.Wake()
	waitRuns(t, l, &seq.calls, 4)
	records = h.snapshot()
	if len(records) != 3 {
		t.Fatalf("log records after failure following success = %d, want 3", len(records))
	}
	if got := attrText(records[2], "failures"); got != "1" {
		t.Fatalf("failure count after success = %q, want 1", got)
	}
}

// TestStopCancelsAndWaits checks Stop cancels the run context, waits for the run, is repeatable, and does not log cancellation.
func TestStopCancelsAndWaits(t *testing.T) {
	ctx, h, cancel := loggedContext()
	defer cancel()
	clk := testclock.New(testOrigin)
	var calls atomic.Int64
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseRun := func() { releaseOnce.Do(func() { close(release) }) }
	var runFinished atomic.Bool
	run := func(runCtx context.Context) error {
		calls.Add(1)
		close(started)
		<-runCtx.Done()
		close(canceled)
		<-release
		runFinished.Store(true)
		return runCtx.Err()
	}
	l := worker.New(clk, worker.Options{Name: "stopper"}, run)

	l.Start(ctx)
	defer func() {
		releaseRun()
		l.Stop()
	}()
	<-started

	stopped := make(chan bool, 1)
	go func() {
		l.Stop()
		stopped <- runFinished.Load()
	}()
	<-canceled
	select {
	case finished := <-stopped:
		t.Fatalf("Stop returned before run returned (run finished=%v)", finished)
	case <-time.After(50 * time.Millisecond):
	}
	releaseRun()
	if finished := <-stopped; !finished {
		t.Fatal("Stop returned before run returned")
	}

	if !l.Idle() {
		t.Fatal("Idle after Stop = false, want true")
	}
	l.Stop()
	l.Wake()
	runtime.Gosched()
	if got := calls.Load(); got != 1 {
		t.Fatalf("run count after Stop and Wake = %d, want 1", got)
	}
	if got := len(h.snapshot()); got != 0 {
		t.Fatalf("cancellation wrote %d log records, want 0", got)
	}
}

// TestStopBeforeStart checks Stop may precede Start, and later Start and Wake have no effect.
func TestStopBeforeStart(t *testing.T) {
	var calls atomic.Int64
	l := worker.New(testclock.New(testOrigin), worker.Options{Name: "stopped-first"},
		func(context.Context) error {
			calls.Add(1)
			return nil
		})
	l.Stop()
	if !l.Idle() {
		t.Fatal("Idle after Stop before Start = false, want true")
	}
	l.Wake()
	l.Start(context.Background())
	l.Wake()
	runtime.Gosched()
	if !l.Idle() {
		t.Fatal("Idle after Start following Stop = false, want true")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("run count after Start following Stop = %d, want 0", got)
	}
	l.Stop()
	expectPanic(t, "second Start after Stop", func() { l.Start(context.Background()) })
}

// TestStartTwicePanics checks a second Start call panics.
func TestStartTwicePanics(t *testing.T) {
	clk := testclock.New(testOrigin)
	seq := newSequenceRun()
	l := worker.New(clk, worker.Options{Name: "twice"}, seq.run)
	l.Start(context.Background())
	defer l.Stop()
	waitIdle(t, l)
	expectPanic(t, "second Start", func() { l.Start(context.Background()) })
	if got := seq.calls.Load(); got != 1 {
		t.Fatalf("run count after repeated Start panic = %d, want 1", got)
	}
}

// TestStartContextEndCancelsRun checks ending Start's context cancels the run without waiting, and Idle becomes true once the run returns.
func TestStartContextEndCancelsRun(t *testing.T) {
	ctx, h, cancel := loggedContext()
	defer cancel()
	clk := testclock.New(testOrigin)
	var calls atomic.Int64
	started := make(chan struct{})
	runCanceled := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseRun := func() { releaseOnce.Do(func() { close(release) }) }
	run := func(runCtx context.Context) error {
		calls.Add(1)
		close(started)
		<-runCtx.Done()
		close(runCanceled)
		<-release
		return runCtx.Err()
	}
	l := worker.New(clk, worker.Options{Name: "ctx-end"}, run)
	l.Start(ctx)
	defer func() {
		releaseRun()
		l.Stop()
	}()
	<-started

	cancel()
	<-runCanceled
	if l.Idle() {
		t.Fatal("Idle while run is still active after context end = true, want false")
	}
	releaseRun()
	waitIdle(t, l)
	if got := len(h.snapshot()); got != 0 {
		t.Fatalf("context cancellation wrote %d log records, want 0", got)
	}
	l.Stop()
	if got := calls.Load(); got != 1 {
		t.Fatalf("run count = %d, want 1", got)
	}
	if !l.Idle() {
		t.Fatal("Idle after context end and run return = false, want true")
	}
}

// TestIdleAtTimerDeadlineBeforeHandling checks Idle is false when the clock reaches the timer deadline before the timer channel fires.
func TestIdleAtTimerDeadlineBeforeHandling(t *testing.T) {
	base := testclock.New(testOrigin)
	clk := newControlledClock(base)
	seq := newSequenceRun()
	l := worker.New(clk, worker.Options{Name: "idle-timer", Every: 10 * time.Second}, seq.run)
	l.Start(context.Background())
	defer l.Stop()

	waitIdle(t, l)
	ch, wait := clk.waitAfter(t)
	if wait != 10*time.Second {
		t.Fatalf("After wait = %v, want 10s", wait)
	}
	if !l.Idle() {
		t.Fatal("Idle while timer deadline is in the future = false, want true")
	}

	base.Advance(10 * time.Second)
	if l.Idle() {
		t.Fatal("Idle at timer deadline before timer channel fired = true, want false")
	}
	ch <- base.Now()
	waitRuns(t, l, &seq.calls, 2)
	if got := seq.calls.Load(); got != 2 {
		t.Fatalf("run count after timer fired = %d, want 2", got)
	}
	if !l.Idle() {
		t.Fatal("Idle after timer handling = false, want true")
	}
}

// TestIdleAtRetryDeadlineBeforeHandling checks Idle is false at a retry deadline before the timer channel fires and true after handling.
func TestIdleAtRetryDeadlineBeforeHandling(t *testing.T) {
	base := testclock.New(testOrigin)
	clk := newControlledClock(base)
	seq := newSequenceRun(
		outcome{err: errors.New("first")},
		outcome{err: errors.New("second")},
		outcome{},
	)
	l := worker.New(clk, worker.Options{
		Name: "idle-retry", MinBackoff: 2 * time.Second, MaxBackoff: 8 * time.Second,
	}, seq.run)
	l.Start(context.Background())
	defer l.Stop()

	waitRuns(t, l, &seq.calls, 1)
	if !l.Idle() {
		t.Fatal("Idle while retry deadline is in the future = false, want true")
	}
	ch, wait := clk.waitAfter(t)
	if wait != 2*time.Second {
		t.Fatalf("first retry wait = %v, want 2s", wait)
	}

	base.Advance(2 * time.Second)
	if l.Idle() {
		t.Fatal("Idle at retry deadline before timer channel fired = true, want false")
	}
	ch <- base.Now()
	waitRuns(t, l, &seq.calls, 2)
	if got := seq.calls.Load(); got != 2 {
		t.Fatalf("run count after first retry = %d, want 2", got)
	}
	if !l.Idle() {
		t.Fatal("Idle while second retry deadline is in the future = false, want true")
	}

	ch, wait = clk.waitAfter(t)
	if wait != 4*time.Second {
		t.Fatalf("second retry wait = %v, want 4s", wait)
	}
	base.Advance(4 * time.Second)
	if l.Idle() {
		t.Fatal("Idle at second retry deadline before timer channel fired = true, want false")
	}
	ch <- base.Now()
	waitRuns(t, l, &seq.calls, 3)
	if got := seq.calls.Load(); got != 3 {
		t.Fatalf("run count after second retry = %d, want 3", got)
	}
	if !l.Idle() {
		t.Fatal("Idle after retry handling = false, want true")
	}
}

// TestAdvanceWhileAfterRegistersRunsWithoutWaiting checks a clock advance past the deadline between the loop's Now and After calls triggers a run without another Advance.
func TestAdvanceWhileAfterRegistersRunsWithoutWaiting(t *testing.T) {
	base := testclock.New(testOrigin)
	clk := &advanceOnFirstAfterClock{base: base, advanceBy: 10 * time.Second}
	seq := newSequenceRun()
	l := worker.New(clk, worker.Options{Name: "advance-after", Every: 10 * time.Second}, seq.run)
	l.Start(context.Background())
	defer l.Stop()

	waitRuns(t, l, &seq.calls, 2)
	if got := seq.calls.Load(); got != 2 {
		t.Fatalf("run count = %d, want 2", got)
	}
	if got, want := base.Now(), testOrigin.Add(10*time.Second); !got.Equal(want) {
		t.Fatalf("clock now = %v, want %v", got, want)
	}
}

// TestStepBackAndAdvanceDuringAfterClampAndRearm checks backward steps clamp interval and retry waits and partial advances rearm the remainder, with Idle false at the clamped deadline.
func TestStepBackAndAdvanceDuringAfterClampAndRearm(t *testing.T) {
	t.Run("interval", func(t *testing.T) {
		base := newFakeClock(testOrigin)
		clk := &stepAfterClock{base: base, steps: map[int]time.Duration{
			1: -time.Hour,
			2: 5 * time.Second,
		}}
		seq := newSequenceRun()
		l := worker.New(clk, worker.Options{Name: "step-interval", Every: 10 * time.Second}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitIdle(t, l)
		expectDurations(t, "After waits", base.waitDurations(),
			[]time.Duration{10 * time.Second, 10 * time.Second, 5 * time.Second})

		base.setNow(testOrigin.Add(-time.Hour + 10*time.Second))
		if l.Idle() {
			t.Fatal("Idle at clamped wait deadline before handling = true, want false")
		}
		ch, _ := base.last()
		ch <- base.Now()
		waitRuns(t, l, &seq.calls, 2)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run count after clamped wait = %d, want 2", got)
		}
	})

	for _, tc := range []struct {
		name  string
		every time.Duration
	}{
		{name: "retry-zero-every", every: 0},
		{name: "retry-large-every", every: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newFakeClock(testOrigin)
			clk := &stepAfterClock{base: base, steps: map[int]time.Duration{
				1: -time.Hour,
				2: 5 * time.Second,
			}}
			seq := newSequenceRun(outcome{err: errors.New("fail")}, outcome{})
			l := worker.New(clk, worker.Options{
				Name: "step-retry", Every: tc.every,
				MinBackoff: 10 * time.Second, MaxBackoff: 20 * time.Second,
			}, seq.run)
			l.Start(context.Background())
			defer l.Stop()

			waitIdle(t, l)
			expectDurations(t, "After waits", base.waitDurations(),
				[]time.Duration{10 * time.Second, 10 * time.Second, 5 * time.Second})

			base.setNow(testOrigin.Add(-time.Hour + 10*time.Second))
			if l.Idle() {
				t.Fatal("Idle at clamped retry deadline before handling = true, want false")
			}
			ch, _ := base.last()
			ch <- base.Now()
			waitRuns(t, l, &seq.calls, 2)
			if got := seq.calls.Load(); got != 2 {
				t.Fatalf("run count after clamped retry = %d, want 2", got)
			}
		})
	}
}

// TestRearmIsBounded checks re-registration ignores sub-millisecond movement and stops after a small fixed number of After calls.
func TestRearmIsBounded(t *testing.T) {
	t.Run("cap", func(t *testing.T) {
		base := newFakeClock(testOrigin)
		steps := map[int]time.Duration{}
		for i := 1; i <= 10; i++ {
			steps[i] = time.Second
		}
		clk := &stepAfterClock{base: base, steps: steps}
		seq := newSequenceRun()
		l := worker.New(clk, worker.Options{Name: "bounded", Every: 10 * time.Second}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitIdle(t, l)
		waits := base.waitDurations()
		if len(waits) < 2 || len(waits) > 4 {
			t.Fatalf("After calls before parking = %d, want between 2 and 4: %v", len(waits), waits)
		}
		want := make([]time.Duration, len(waits))
		for i := range waits {
			want[i] = time.Duration(10-i) * time.Second
		}
		expectDurations(t, "After waits", waits, want)
		if !l.Idle() {
			t.Fatal("Idle after bounded rearm before deadline = false, want true")
		}
	})

	t.Run("below-threshold", func(t *testing.T) {
		base := newFakeClock(testOrigin)
		clk := &stepAfterClock{base: base, steps: map[int]time.Duration{
			1: 500 * time.Microsecond,
		}}
		seq := newSequenceRun()
		l := worker.New(clk, worker.Options{Name: "below-threshold", Every: 10 * time.Second}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitIdle(t, l)
		expectDurations(t, "After waits", base.waitDurations(), []time.Duration{10 * time.Second})
	})
}

// TestRealClockParksAfterBoundedAfterCalls checks a real clock re-arms only a small bounded number of times before parking.
func TestRealClockParksAfterBoundedAfterCalls(t *testing.T) {
	clk := &countingClock{base: clock.Real()}
	var calls atomic.Int64
	run := func(context.Context) error {
		calls.Add(1)
		return nil
	}
	l := worker.New(clk, worker.Options{Name: "real-clock", Every: time.Minute}, run)
	l.Start(context.Background())
	defer l.Stop()

	waitRuns(t, l, &calls, 1)
	if got := clk.after.Load(); got < 1 || got > 4 {
		t.Fatalf("After calls on real clock = %d, want between 1 and 4", got)
	}
}

// TestIdleAfterWakeBeforeHandling checks that whenever Idle is true right after Wake returns, a run has already happened.
func TestIdleAfterWakeBeforeHandling(t *testing.T) {
	clk := testclock.New(testOrigin)
	var calls atomic.Int64
	run := func(context.Context) error {
		calls.Add(1)
		return nil
	}
	l := worker.New(clk, worker.Options{Name: "idle-wake"}, run)
	l.Start(context.Background())
	defer l.Stop()
	waitIdle(t, l)

	for i := 0; i < 200; i++ {
		before := calls.Load()
		l.Wake()
		if l.Idle() && calls.Load() == before {
			t.Fatalf("iteration %d: Idle true after Wake while run count is still %d", i, before)
		}
		waitIdle(t, l)
	}
}

// TestAdvanceDuringAfterRearmsRemainingWait checks a partial clock advance during After re-registers the remaining interval or retry wait.
func TestAdvanceDuringAfterRearmsRemainingWait(t *testing.T) {
	t.Run("interval", func(t *testing.T) {
		base := testclock.New(testOrigin)
		clk := &advanceOnFirstAfterClock{base: base, advanceBy: 5 * time.Second}
		seq := newSequenceRun()
		l := worker.New(clk, worker.Options{Name: "advance-interval", Every: 10 * time.Second}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitRuns(t, l, &seq.calls, 1)
		if got := base.Now(); !got.Equal(testOrigin.Add(5 * time.Second)) {
			t.Fatalf("clock now after first After = %v, want %v", got, testOrigin.Add(5*time.Second))
		}
		base.Advance(5 * time.Second)
		waitRuns(t, l, &seq.calls, 2)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run count after partial advance = %d, want 2", got)
		}
		if got := base.Now(); !got.Equal(testOrigin.Add(10 * time.Second)) {
			t.Fatalf("clock now at second run = %v, want %v", got, testOrigin.Add(10*time.Second))
		}
	})

	t.Run("retry", func(t *testing.T) {
		base := testclock.New(testOrigin)
		clk := &advanceOnFirstAfterClock{base: base, advanceBy: 5 * time.Second}
		seq := newSequenceRun(outcome{err: errors.New("fail")}, outcome{})
		l := worker.New(clk, worker.Options{
			Name: "advance-retry", MinBackoff: 10 * time.Second, MaxBackoff: 20 * time.Second,
		}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitRuns(t, l, &seq.calls, 1)
		if got := base.Now(); !got.Equal(testOrigin.Add(5 * time.Second)) {
			t.Fatalf("clock now after first After = %v, want %v", got, testOrigin.Add(5*time.Second))
		}
		base.Advance(5 * time.Second)
		waitRuns(t, l, &seq.calls, 2)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run count after partial retry advance = %d, want 2", got)
		}
		if got := base.Now(); !got.Equal(testOrigin.Add(10 * time.Second)) {
			t.Fatalf("clock now at retry run = %v, want %v", got, testOrigin.Add(10*time.Second))
		}
	})
}

// TestClockBackwardRetryWaitAtMostBackoff checks a backward clock step during a retry wait does not delay the retry past the computed back-off.
func TestClockBackwardRetryWaitAtMostBackoff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		every time.Duration
	}{
		{name: "zero-every", every: 0},
		{name: "large-every", every: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeClock(testOrigin)
			seq := newSequenceRun(outcome{err: errors.New("fail")}, outcome{})
			l := worker.New(clk, worker.Options{
				Name: "backward-retry", Every: tc.every,
				MinBackoff: 10 * time.Second, MaxBackoff: 20 * time.Second,
			}, seq.run)
			l.Start(context.Background())
			defer l.Stop()

			waitIdle(t, l)
			<-clk.afterCalled
			firstCh, firstWait := clk.last()
			if firstWait != 10*time.Second {
				t.Fatalf("first retry wait = %v, want 10s", firstWait)
			}
			clk.setNow(testOrigin.Add(-time.Hour))
			firstCh <- clk.Now()

			waitRuns(t, l, &seq.calls, 2)
			if got := seq.calls.Load(); got != 2 {
				t.Fatalf("run count after backward step during retry = %d, want 2", got)
			}
		})
	}
}

// TestCombinedIntervalAndRetry checks the earliest of interval, retry and wake triggers a run, wakes cancel a pending retry, and failures keep doubling.
func TestCombinedIntervalAndRetry(t *testing.T) {
	t.Run("retry-before-interval", func(t *testing.T) {
		clk := testclock.New(testOrigin)
		seq := newSequenceRun(
			outcome{err: errors.New("fail")},
			outcome{},
			outcome{},
		)
		l := worker.New(clk, worker.Options{
			Name: "retry-first", Every: 10 * time.Second,
			MinBackoff: 2 * time.Second, MaxBackoff: 8 * time.Second,
		}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitRuns(t, l, &seq.calls, 1)
		if !l.Idle() {
			t.Fatal("Idle while retry before interval is pending = false, want true")
		}
		clk.Advance(time.Second)
		if got := seq.calls.Load(); got != 1 {
			t.Fatalf("run before retry deadline: count = %d, want 1", got)
		}
		clk.Advance(time.Second)
		waitRuns(t, l, &seq.calls, 2)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run count after retry before interval = %d, want 2", got)
		}
		clk.Advance(9 * time.Second)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run before restarted interval: count = %d, want 2", got)
		}
		if !l.Idle() {
			t.Fatal("Idle before restarted interval = false, want true")
		}
		clk.Advance(time.Second)
		waitRuns(t, l, &seq.calls, 3)
		if got := seq.calls.Load(); got != 3 {
			t.Fatalf("run count at restarted interval = %d, want 3", got)
		}
	})

	t.Run("interval-before-retry", func(t *testing.T) {
		clk := testclock.New(testOrigin)
		seq := newSequenceRun(
			outcome{err: errors.New("fail")},
			outcome{},
			outcome{},
		)
		l := worker.New(clk, worker.Options{
			Name: "interval-first", Every: 5 * time.Second,
			MinBackoff: 8 * time.Second, MaxBackoff: 16 * time.Second,
		}, seq.run)
		l.Start(context.Background())
		defer l.Stop()

		waitRuns(t, l, &seq.calls, 1)
		clk.Advance(4 * time.Second)
		if got := seq.calls.Load(); got != 1 {
			t.Fatalf("run before interval: count = %d, want 1", got)
		}
		if !l.Idle() {
			t.Fatal("Idle before interval = false, want true")
		}
		clk.Advance(time.Second)
		waitRuns(t, l, &seq.calls, 2)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run count after interval before retry = %d, want 2", got)
		}
		clk.Advance(2 * time.Second)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run before restarted interval = %d, want 2", got)
		}
		if !l.Idle() {
			t.Fatal("Idle before cancelled retry and restarted interval = false, want true")
		}
		clk.Advance(time.Second)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run at cancelled retry deadline: count = %d, want 2", got)
		}
		clk.Advance(2 * time.Second)
		waitRuns(t, l, &seq.calls, 3)
		if got := seq.calls.Load(); got != 3 {
			t.Fatalf("run count at restarted interval = %d, want 3", got)
		}
	})

	t.Run("wake-during-retry", func(t *testing.T) {
		ctx, h, cancel := loggedContext()
		defer cancel()
		clk := testclock.New(testOrigin)
		seq := newSequenceRun(
			outcome{err: errors.New("fail1")},
			outcome{err: errors.New("fail2")},
			outcome{err: errors.New("fail3")},
			outcome{},
		)
		l := worker.New(clk, worker.Options{
			Name: "wake-retry", Every: 30 * time.Second,
			MinBackoff: 2 * time.Second, MaxBackoff: 8 * time.Second,
		}, seq.run)
		l.Start(ctx)
		defer l.Stop()

		waitRuns(t, l, &seq.calls, 1)
		records := h.snapshot()
		if len(records) != 1 {
			t.Fatalf("log records after first failure = %d, want 1", len(records))
		}
		if got := attrText(records[0], "error"); !strings.Contains(got, "fail1") {
			t.Fatalf("first failure error = %q, want fail1", got)
		}
		if got := attrText(records[0], "failures"); got != "1" {
			t.Fatalf("first failure count = %q, want 1", got)
		}

		l.Wake()
		waitRuns(t, l, &seq.calls, 2)
		records = h.snapshot()
		if len(records) != 2 {
			t.Fatalf("log records after wake-triggered failure = %d, want 2", len(records))
		}
		if got := attrText(records[1], "error"); !strings.Contains(got, "fail2") {
			t.Fatalf("second failure error = %q, want fail2", got)
		}
		if got := attrText(records[1], "failures"); got != "2" {
			t.Fatalf("second failure count = %q, want 2", got)
		}

		clk.Advance(time.Second)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run before doubled retry deadline: count = %d, want 2", got)
		}
		clk.Advance(time.Second)
		if got := seq.calls.Load(); got != 2 {
			t.Fatalf("run at cancelled retry deadline: count = %d, want 2", got)
		}
		if !l.Idle() {
			t.Fatal("Idle before doubled retry deadline = false, want true")
		}
		clk.Advance(2 * time.Second)
		waitRuns(t, l, &seq.calls, 3)
		records = h.snapshot()
		if len(records) != 3 {
			t.Fatalf("log records after third failure = %d, want 3", len(records))
		}
		if got := attrText(records[2], "failures"); got != "3" {
			t.Fatalf("third failure count = %q, want 3", got)
		}
		if got := attrText(records[2], "error"); !strings.Contains(got, "fail3") {
			t.Fatalf("third failure error = %q, want fail3", got)
		}

		clk.Advance(7 * time.Second)
		if got := seq.calls.Load(); got != 3 {
			t.Fatalf("run before capped retry deadline: count = %d, want 3", got)
		}
		if !l.Idle() {
			t.Fatal("Idle before capped retry deadline = false, want true")
		}
		clk.Advance(time.Second)
		waitRuns(t, l, &seq.calls, 4)
		if got := seq.calls.Load(); got != 4 {
			t.Fatalf("run count after capped retry = %d, want 4", got)
		}
		if got := len(h.snapshot()); got != 3 {
			t.Fatalf("successful run wrote log records: records = %d, want 3", got)
		}
	})
}

// TestInnerDeadlineExceededIsFailureAndRetried checks an inner DeadlineExceeded on a live context logs one failure and retries after MinBackoff.
func TestInnerDeadlineExceededIsFailureAndRetried(t *testing.T) {
	ctx, h, cancel := loggedContext()
	defer cancel()
	clk := testclock.New(testOrigin)
	seq := newSequenceRun(outcome{err: context.DeadlineExceeded}, outcome{})
	l := worker.New(clk, worker.Options{
		Name: "inner-timeout", MinBackoff: time.Second, MaxBackoff: 2 * time.Second,
	}, seq.run)
	l.Start(ctx)
	defer l.Stop()

	waitRuns(t, l, &seq.calls, 1)
	records := h.snapshot()
	if len(records) != 1 {
		t.Fatalf("log records after inner timeout = %d, want 1", len(records))
	}
	rec := records[0]
	if rec.level != slog.LevelError {
		t.Fatalf("inner timeout log level = %v, want Error", rec.level)
	}
	if got := attrText(rec, "name"); got != "inner-timeout" {
		t.Fatalf("inner timeout log name = %q, want inner-timeout", got)
	}
	if got := attrText(rec, "failures"); got != "1" {
		t.Fatalf("inner timeout failure count = %q, want 1", got)
	}
	if got := attrText(rec, "error"); !strings.Contains(got, "deadline exceeded") {
		t.Fatalf("inner timeout error = %q, want deadline exceeded", got)
	}
	if !l.Idle() {
		t.Fatal("Idle while inner timeout retry is pending = false, want true")
	}
	clk.Advance(time.Second)
	waitRuns(t, l, &seq.calls, 2)
	if got := seq.calls.Load(); got != 2 {
		t.Fatalf("run count after inner timeout retry = %d, want 2", got)
	}
	if got := len(h.snapshot()); got != 1 {
		t.Fatalf("successful retry wrote log records: records = %d, want 1", got)
	}
}

// TestUnrelatedErrorAfterCancellationIsLoggedWithoutRetry checks an error not caused by cancellation is logged once and not retried after the context ends.
func TestUnrelatedErrorAfterCancellationIsLoggedWithoutRetry(t *testing.T) {
	ctx, h, cancel := loggedContext()
	defer cancel()
	clk := testclock.New(testOrigin)
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	run := func(runCtx context.Context) error {
		calls.Add(1)
		close(started)
		<-runCtx.Done()
		<-release
		return errors.New("unrelated failure")
	}
	l := worker.New(clk, worker.Options{
		Name: "unrelated-cancel", Every: 10 * time.Second,
		MinBackoff: time.Second, MaxBackoff: 2 * time.Second,
	}, run)
	l.Start(ctx)
	defer l.Stop()

	<-started
	cancel()
	close(release)
	waitIdle(t, l)

	records := h.snapshot()
	if len(records) != 1 {
		t.Fatalf("log records after unrelated failure during cancellation = %d, want 1", len(records))
	}
	rec := records[0]
	if rec.level != slog.LevelError {
		t.Fatalf("unrelated failure log level = %v, want Error", rec.level)
	}
	if got := attrText(rec, "error"); !strings.Contains(got, "unrelated failure") {
		t.Fatalf("unrelated failure error = %q, want unrelated failure", got)
	}
	clk.Advance(time.Hour)
	runtime.Gosched()
	if got := calls.Load(); got != 1 {
		t.Fatalf("run count after cancelled loop = %d, want 1", got)
	}
}

// TestStartContextCustomCauseCancellationIsNotFailure checks an error matching the run context's custom cause is treated as cancellation, not logged and not retried.
func TestStartContextCustomCauseCancellationIsNotFailure(t *testing.T) {
	h := &captureHandler{}
	base := log.WithLogger(context.Background(), slog.New(h))
	ctx, cancel := context.WithCancelCause(base)
	defer cancel(context.Canceled)
	clk := testclock.New(testOrigin)
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	run := func(runCtx context.Context) error {
		calls.Add(1)
		close(started)
		<-runCtx.Done()
		<-release
		return fmt.Errorf("git: %w", context.Cause(runCtx))
	}
	l := worker.New(clk, worker.Options{
		Name: "custom-cause", MinBackoff: time.Second, MaxBackoff: 2 * time.Second,
	}, run)
	l.Start(ctx)
	defer l.Stop()

	<-started
	cancel(errors.New("shutdown"))
	close(release)
	waitIdle(t, l)

	if got := len(h.snapshot()); got != 0 {
		t.Fatalf("custom-cause cancellation wrote %d log records, want 0", got)
	}
	clk.Advance(time.Hour)
	runtime.Gosched()
	if got := calls.Load(); got != 1 {
		t.Fatalf("run count after custom-cause cancellation = %d, want 1", got)
	}
}
