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
