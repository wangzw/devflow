// Package worker provides the shared execution loop for background work.
package worker

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
)

const (
	// Ignoring small movements stops an ordinary real-clock read from re-arming forever.
	rearmMovement = time.Millisecond
	maxRearms     = 3
)

// Options configures a Loop.
type Options struct {
	// Name identifies the loop in log records.
	Name string
	// Every is the interval from the start of each run; zero means runs only on Wake.
	Every time.Duration
	// MinBackoff and MaxBackoff are the retry intervals after run returns an error,
	// doubling from Min to Max; zero in either means no automatic retry and waiting for the next trigger.
	MinBackoff, MaxBackoff time.Duration
}

// Idler is implemented by module instances with background work; host aggregates it to decide whether the service is idle.
type Idler interface {
	// Idle reports whether no background work can run immediately.
	Idle() bool
}

// Loop runs run serially in the background.
// Wake, Stop and Idle may be called concurrently; Start may be called only once.
type Loop struct {
	clk  clock.Clock
	opts Options
	run  func(context.Context) error

	mu          sync.Mutex
	logger      *slog.Logger
	ctx         context.Context
	cancel      context.CancelFunc
	wakeCh      chan struct{}
	done        chan struct{}
	started     bool
	startCalled bool
	stopped     bool
	exited      bool

	active      bool
	wakePending bool
	timerAt     time.Time
	retryAt     time.Time
	retryDelay  time.Duration
	failures    int
	forceRun    bool
}

// New creates a Loop with the given clock and options; it is not running when New returns.
// After the context passed to Start has ended, a returned error matching context.Canceled,
// context.DeadlineExceeded or context.Cause of that context is treated as cancellation:
// it is not logged and not retried. Any other returned error is logged and counts as a failure.
func New(clk clock.Clock, o Options, run func(ctx context.Context) error) *Loop {
	return &Loop{
		clk:    clk,
		opts:   o,
		run:    run,
		wakeCh: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
}

// Start runs run immediately once, then on a wake, the interval deadline or a retry; at most one run executes at a time.
// Start does not wait for run to return. Ending the ctx passed to Start cancels run like Stop without waiting; modules must still call Stop.
// The logger comes from speed's log.FromContext(ctx); the ctx speed passes to a module's Start has no logger, so callers must install one with log.WithLogger or records go to standard output.
// Calling Start again panics; Start after Stop has no effect.
func (l *Loop) Start(ctx context.Context) {
	l.mu.Lock()
	if l.startCalled {
		l.mu.Unlock()
		panic("worker: Start called more than once")
	}
	l.startCalled = true
	if l.stopped {
		l.mu.Unlock()
		return
	}
	l.started = true
	l.active = true
	l.logger = log.FromContext(ctx)
	l.ctx, l.cancel = context.WithCancel(ctx)
	l.mu.Unlock()

	go l.loop()
}

// Wake requests a run as soon as possible without blocking; wakes during a run coalesce into one following run.
// Calls before Start, after Stop or after ctx has ended have no effect.
func (l *Loop) Wake() {
	l.mu.Lock()
	if !l.started || l.stopped || l.exited || l.ctx == nil || l.ctx.Err() != nil {
		l.mu.Unlock()
		return
	}
	if l.wakePending {
		l.mu.Unlock()
		return
	}
	l.wakePending = true
	select {
	case l.wakeCh <- struct{}{}:
	default:
	}
	l.mu.Unlock()
}

// Stop cancels run's ctx and waits for run to return.
// It may be called repeatedly or before Start; later Start and Wake have no effect. run must not call Stop.
func (l *Loop) Stop() {
	l.mu.Lock()
	if !l.startCalled {
		l.stopped = true
		l.mu.Unlock()
		return
	}
	l.stopped = true
	cancel := l.cancel
	started := l.started
	l.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if started {
		<-l.done
	}
}

// Idle reports no active run, no pending wake, and the next interval or retry deadline later than clk.Now().
// Future interval and retry deadlines count as idle; a reached deadline that has not started a run counts as busy, and the period before Start's first run finishes is busy.
// It returns true before Start, after Stop, and after ctx has ended and run has returned.
func (l *Loop) Idle() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.active {
		return false
	}
	if !l.started || l.stopped || l.exited {
		return true
	}
	if l.wakePending || l.forceRun {
		return false
	}
	now := l.clk.Now()
	if !l.timerAt.IsZero() && !l.timerAt.After(now) {
		return false
	}
	if !l.retryAt.IsZero() && !l.retryAt.After(now) {
		return false
	}
	return true
}

func (l *Loop) loop() {
	defer l.shutdown()

	l.mu.Lock()
	l.prepareRunLocked(l.clk.Now())
	l.mu.Unlock()
	l.runAndRecord()

	for {
		rearms := 0
		for {
			l.mu.Lock()
			if l.stopped || l.ctx.Err() != nil {
				l.mu.Unlock()
				return
			}
			now := l.clk.Now()
			if l.wakePending || l.forceRun || due(l.timerAt, now) || due(l.retryAt, now) {
				l.forceRun = false
				l.beginRunLocked(now)
				l.mu.Unlock()
				l.runAndRecord()
				break
			}

			next := earliest(l.timerAt, l.retryAt)
			if next.IsZero() {
				l.active = false
				l.mu.Unlock()

				select {
				case <-l.ctx.Done():
				case <-l.wakeCh:
				}
				break
			}

			wait := next.Sub(now)
			if limit := l.waitLimitLocked(next); limit > 0 && wait > limit {
				wait = limit
				l.setRunDeadlineLocked(next, now.Add(wait))
			}
			l.mu.Unlock()

			timerCh := l.clk.After(wait)

			l.mu.Lock()
			if l.stopped || l.ctx.Err() != nil {
				l.mu.Unlock()
				return
			}
			afterNow := l.clk.Now()
			if l.wakePending || l.forceRun || due(l.timerAt, afterNow) || due(l.retryAt, afterNow) {
				l.mu.Unlock()
				continue
			}
			if absDuration(afterNow.Sub(now)) >= rearmMovement && rearms < maxRearms {
				rearms++
				l.mu.Unlock()
				continue
			}
			l.active = false
			l.mu.Unlock()

			fired := false
			select {
			case <-l.ctx.Done():
			case <-l.wakeCh:
			case <-timerCh:
				fired = true
			}
			if fired {
				l.mu.Lock()
				if !l.stopped && !l.exited {
					l.forceRun = true
				}
				l.mu.Unlock()
			}
			break
		}
	}
}

func (l *Loop) beginRunLocked(now time.Time) {
	l.wakePending = false
	for {
		select {
		case <-l.wakeCh:
		default:
			goto drained
		}
	}
drained:
	l.prepareRunLocked(now)
}

func (l *Loop) prepareRunLocked(now time.Time) {
	l.active = true
	l.clearRetryLocked()
	l.timerAt = time.Time{}
	if l.opts.Every > 0 {
		l.timerAt = now.Add(l.opts.Every)
	}
}

func (l *Loop) runAndRecord() {
	ctx := l.ctx
	panicked, panicValue, stack, err := l.invoke(ctx)

	l.mu.Lock()
	logger := l.logger
	name := l.opts.Name
	canceled := ctx.Err() != nil
	cause := context.Cause(ctx)
	var logKind int
	var failures int
	cancellation := err != nil && canceled &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
			(cause != nil && errors.Is(err, cause)))
	switch {
	case panicked:
		l.failures++
		failures = l.failures
		if !canceled && !l.stopped {
			l.retryAt = l.retryAtLocked()
		} else {
			l.clearRetryLocked()
		}
		logKind = 2
	case err == nil:
		l.failures = 0
		l.clearRetryLocked()
	case cancellation:
		l.clearRetryLocked()
	default:
		l.failures++
		failures = l.failures
		if !canceled && !l.stopped {
			l.retryAt = l.retryAtLocked()
		} else {
			l.clearRetryLocked()
		}
		logKind = 1
	}
	l.mu.Unlock()

	switch logKind {
	case 1:
		logger.Error("worker: run failed", "name", name, "failures", failures, "error", err)
	case 2:
		logger.Error("worker: run panicked", "name", name, "failures", failures,
			"panic", panicValue, "stack", string(stack))
	}
}

func (l *Loop) invoke(ctx context.Context) (panicked bool, panicValue any, stack []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			panicValue = r
			stack = debug.Stack()
		}
	}()
	err = l.run(ctx)
	return
}

func (l *Loop) retryAtLocked() time.Time {
	delay := l.backoff(l.failures)
	if delay <= 0 {
		l.retryDelay = 0
		return time.Time{}
	}
	l.retryDelay = delay
	return l.clk.Now().Add(delay)
}

func (l *Loop) clearRetryLocked() {
	l.retryAt = time.Time{}
	l.retryDelay = 0
}

func (l *Loop) backoff(failures int) time.Duration {
	minimum, maximum := l.opts.MinBackoff, l.opts.MaxBackoff
	if minimum <= 0 || maximum <= 0 {
		return 0
	}
	delay := minimum
	if delay > maximum {
		return maximum
	}
	for i := 1; i < failures; i++ {
		if delay > maximum/2 {
			return maximum
		}
		delay *= 2
	}
	return delay
}

func (l *Loop) waitLimitLocked(next time.Time) time.Duration {
	var limit time.Duration
	if !l.timerAt.IsZero() && next.Equal(l.timerAt) && l.opts.Every > 0 {
		limit = l.opts.Every
	}
	if !l.retryAt.IsZero() && next.Equal(l.retryAt) && l.retryDelay > 0 {
		if limit == 0 || l.retryDelay < limit {
			limit = l.retryDelay
		}
	}
	return limit
}

func (l *Loop) setRunDeadlineLocked(next, deadline time.Time) {
	if !l.timerAt.IsZero() && next.Equal(l.timerAt) {
		l.timerAt = deadline
	}
	if !l.retryAt.IsZero() && next.Equal(l.retryAt) {
		l.retryAt = deadline
	}
}

func (l *Loop) shutdown() {
	l.mu.Lock()
	l.active = false
	l.exited = true
	cancel := l.cancel
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	close(l.done)
}

func due(at, now time.Time) bool {
	return !at.IsZero() && !at.After(now)
}

func earliest(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case a.Before(b):
		return a
	default:
		return b
	}
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
