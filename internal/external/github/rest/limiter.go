package rest

import (
	"context"
	"errors"
	"net/http"
	"time"
)

type rateLimitDeadlineError struct {
	retryAfter time.Duration
	resetAt    time.Time
}

func (e *rateLimitDeadlineError) Error() string { return context.DeadlineExceeded.Error() }

func (e *rateLimitDeadlineError) Unwrap() error { return context.DeadlineExceeded }

type waiter struct {
	seq     uint64
	purpose requestPurpose
	tick    *tickCounter
	result  chan error
	decided bool
	err     error
	probe   bool
}

func (g *admission) acquire(ctx context.Context, p requestPurpose, tick *tickCounter) error {
	_, err := g.acquireProbe(ctx, p, tick)
	return err
}

func (g *admission) acquireProbe(ctx context.Context, p requestPurpose, tick *tickCounter) (*waiter, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.Lock()
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return nil, err
	}
	now := g.now()
	g.refreshLocked(now)
	w := &waiter{
		seq:     g.nextSeq,
		purpose: p,
		tick:    tick,
		result:  make(chan error, 1),
	}
	g.nextSeq++
	g.waiters = append(g.waiters, w)
	g.pumpLocked(now)
	if w.decided {
		err := w.err
		var probe *waiter
		if err == nil && w.probe {
			probe = w
		}
		g.mu.Unlock()
		return probe, err
	}
	g.mu.Unlock()
	if err := g.waitFor(ctx, w); err != nil {
		return nil, err
	}
	if w.probe {
		return w, nil
	}
	return nil, nil
}

func (g *admission) waitFor(ctx context.Context, w *waiter) error {
	for {
		g.mu.Lock()
		if w.decided {
			err := w.err
			if err == nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					if w.probe {
						g.releaseProbeWaiterLocked(w)
					}
					g.mu.Unlock()
					return ctxErr
				}
			}
			g.mu.Unlock()
			return err
		}
		if err := ctx.Err(); err != nil {
			g.removeWaiterLocked(w)
			w.decided = true
			waitErr := g.deadlineWaitErrorLocked(ctx, err)
			w.err = waitErr
			g.mu.Unlock()
			return waitErr
		}
		now := g.now()
		g.refreshLocked(now)
		g.pumpLocked(now)
		if w.decided {
			err := w.err
			g.mu.Unlock()
			return err
		}
		wait, hasDeadline := g.blockedDurationLocked(now)
		notify := g.notify
		g.mu.Unlock()

		var timer <-chan time.Time
		if hasDeadline {
			if wait < 0 {
				wait = 0
			}
			timer = g.after(wait)
		}
		select {
		case err := <-w.result:
			if err != nil {
				return err
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				g.mu.Lock()
				if w.probe {
					g.releaseProbeWaiterLocked(w)
				}
				g.mu.Unlock()
				return ctxErr
			}
			return nil
		case <-ctx.Done():
			err := ctx.Err()
			g.mu.Lock()
			if w.decided {
				decidedErr := w.err
				if w.probe {
					g.releaseProbeWaiterLocked(w)
				}
				g.mu.Unlock()
				if decidedErr != nil {
					return decidedErr
				}
				return err
			}
			g.removeWaiterLocked(w)
			w.decided = true
			waitErr := g.deadlineWaitErrorLocked(ctx, err)
			w.err = waitErr
			g.mu.Unlock()
			return waitErr
		case <-notify:
		case <-timer:
		}
	}
}

func (g *admission) observe(status int, header http.Header, at time.Time) {
	g.observeResponse(status, header, nil, at)
}

func (g *admission) observeResponse(status int, header http.Header, body []byte, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.refreshLocked(now)
	if at.IsZero() {
		at = now
	}

	oldResetPending := g.resetPending
	oldResetAt := g.resetAt
	oldSecondary := g.secondaryUntil
	oldBackoffAttempt := g.backoffAttempt
	oldBackoffUntil := g.backoffUntil
	oldProbe := g.probeInFlight

	remainingVal, hasRemaining := g.observeQuotaHeadersLocked(header)

	var message string
	var entries []apiErrorEntry
	var plain string
	if status == http.StatusForbidden {
		message, entries, plain = parseErrorBody(body)
	}
	secondary, secondaryWait := classifySecondaryLimit(status, header, message, entries, plain, at)
	if secondary {
		g.secondaryUntil = at.Add(secondaryWait)
		if g.secondaryUntil.Before(at) {
			g.secondaryUntil = at
		}
	}

	primaryExhausted := hasRemaining && remainingVal == 0
	if hasRemaining {
		if secondary && !primaryExhausted {
			g.resetPending = false
		} else {
			g.resetPending = primaryExhausted && !g.resetAt.IsZero() && g.resetAt.After(at)
		}
	}

	if status >= 500 {
		g.enterBackoffLocked(at)
	} else {
		g.clearBackoffLocked()
	}

	waitChanged := oldResetPending != g.resetPending ||
		(g.resetPending && !oldResetAt.Equal(g.resetAt)) ||
		!oldSecondary.Equal(g.secondaryUntil) ||
		oldBackoffAttempt != g.backoffAttempt ||
		oldProbe != g.probeInFlight ||
		(g.backoffAttempt > 0 && !oldBackoffUntil.Equal(g.backoffUntil))
	if waitChanged {
		g.broadcastLocked()
		g.pumpLocked(now)
	}
}

func (g *admission) recordTransportError() {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.refreshLocked(now)
	g.enterBackoffLocked(now)
	g.broadcastLocked()
	g.pumpLocked(now)
}

func (g *admission) recordSuccess() {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.refreshLocked(now)
	changed := g.backoffAttempt > 0 || g.probeInFlight || g.backoff != 0 || !g.backoffUntil.IsZero()
	g.clearBackoffLocked()
	if changed {
		g.broadcastLocked()
		g.pumpLocked(now)
	}
}

func (g *admission) recordAborted(probe *waiter) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.releaseProbeWaiterLocked(probe)
}

func (g *admission) releaseProbeWaiterLocked(w *waiter) {
	if !g.probeInFlight || w == nil || g.probeWaiter != w {
		return
	}
	g.releaseProbeLocked()
}

func (g *admission) releaseProbeLocked() {
	if !g.probeInFlight {
		return
	}
	now := g.now()
	g.refreshLocked(now)
	g.probeInFlight = false
	g.probeWaiter = nil
	g.broadcastLocked()
	g.pumpLocked(now)
}

func (g *admission) refreshLocked(now time.Time) {
	g.refillQuotaLocked(now)
	if !g.secondaryUntil.IsZero() && !now.Before(g.secondaryUntil) {
		g.secondaryUntil = time.Time{}
	}
}

func (g *admission) blockedDurationLocked(now time.Time) (time.Duration, bool) {
	var until time.Time
	if g.resetPending && now.Before(g.resetAt) {
		until = g.resetAt
	}
	if !g.secondaryUntil.IsZero() && now.Before(g.secondaryUntil) && g.secondaryUntil.After(until) {
		until = g.secondaryUntil
	}
	if g.backoffAttempt > 0 && now.Before(g.backoffUntil) && g.backoffUntil.After(until) {
		until = g.backoffUntil
	}
	if !until.IsZero() {
		return until.Sub(now), true
	}
	if g.probeInFlight {
		return 0, false
	}
	return 0, false
}

func (g *admission) deadlineWaitErrorLocked(ctx context.Context, err error) error {
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	var cause ServiceDeadlineCause
	if !errors.As(context.Cause(ctx), &cause) {
		return err
	}
	now := g.now()
	g.refreshLocked(now)
	primary := g.resetPending && now.Before(g.resetAt)
	secondary := !g.secondaryUntil.IsZero() && now.Before(g.secondaryUntil)
	if !primary && !secondary {
		return err
	}
	var until time.Time
	if primary {
		until = g.resetAt
	}
	if secondary && g.secondaryUntil.After(until) {
		until = g.secondaryUntil
	}
	retryAfter := until.Sub(now)
	if retryAfter < time.Second {
		retryAfter = time.Second
	}
	var resetAt time.Time
	if primary {
		resetAt = g.resetAt
	}
	return &rateLimitDeadlineError{retryAfter: retryAfter, resetAt: resetAt}
}

func (g *admission) isBlockedLocked(now time.Time) bool {
	if g.resetPending && now.Before(g.resetAt) {
		return true
	}
	if !g.secondaryUntil.IsZero() && now.Before(g.secondaryUntil) {
		return true
	}
	if g.backoffAttempt > 0 && !g.probeInFlight && now.Before(g.backoffUntil) {
		return true
	}
	return g.probeInFlight
}

func (g *admission) pumpLocked(now time.Time) {
	g.refreshLocked(now)
	for {
		if len(g.waiters) == 0 {
			return
		}
		for i := 0; i < len(g.waiters); {
			w := g.waiters[i]
			if !g.canAdmitLocked(w) && g.rejectableNowLocked(w, now) {
				g.removeWaiterAtLocked(i)
				g.decideWaiterLocked(w, errBudgetExhausted)
				continue
			}
			i++
		}
		if len(g.waiters) == 0 {
			return
		}
		if g.isBlockedLocked(now) {
			return
		}
		probe := g.backoffAttempt > 0
		w := g.selectWaiterLocked(probe)
		if w == nil {
			return
		}
		g.admitWaiterLocked(w, now, probe)
		if probe {
			return
		}
	}
}

func (g *admission) canAdmitLocked(w *waiter) bool {
	switch w.purpose {
	case emergency:
		return true
	case write:
		return g.tokens >= 1
	case discovery:
		return g.tokens >= float64(g.reserve+1)
	case judgment:
		return g.tokens >= float64(g.reserve+1) && (w.tick == nil || w.tick.allows())
	default:
		return false
	}
}

func (g *admission) rejectableNowLocked(w *waiter, now time.Time) bool {
	if g.resetPending && now.Before(g.resetAt) {
		if w.purpose == judgment && w.tick != nil && !w.tick.allows() {
			return true
		}
		return false
	}
	return true
}

func (g *admission) selectWaiterLocked(probe bool) *waiter {
	scarce := probe || g.tokens < 2
	var best *waiter
	for _, w := range g.waiters {
		if best == nil {
			best = w
			continue
		}
		if scarce {
			if w.purpose > best.purpose || (w.purpose == best.purpose && w.seq < best.seq) {
				best = w
			}
		} else if w.seq < best.seq {
			best = w
		}
	}
	return best
}

func (g *admission) admitWaiterLocked(w *waiter, now time.Time, probe bool) {
	if g.tokens >= 1 {
		g.tokens--
	}
	if w.purpose != discovery && w.tick != nil {
		w.tick.record()
	}
	if probe {
		w.probe = true
		g.probeInFlight = true
		g.probeWaiter = w
	}
	g.removeWaiterLocked(w)
	g.decideWaiterLocked(w, nil)
}

func (g *admission) decideWaiterLocked(w *waiter, err error) {
	if w.decided {
		return
	}
	w.decided = true
	w.err = err
	w.result <- err
}

func (g *admission) removeWaiterLocked(w *waiter) {
	for i, queued := range g.waiters {
		if queued == w {
			g.removeWaiterAtLocked(i)
			return
		}
	}
}

func (g *admission) removeWaiterAtLocked(i int) {
	copy(g.waiters[i:], g.waiters[i+1:])
	g.waiters[len(g.waiters)-1] = nil
	g.waiters = g.waiters[:len(g.waiters)-1]
}

func (g *admission) broadcastLocked() {
	close(g.notify)
	g.notify = make(chan struct{})
}
