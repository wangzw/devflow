package github

import (
	"math/rand/v2"
	"time"
)

func fullJitter(limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(limit) + 1)) //nolint:gosec // Retry jitter only spreads request timing and is not security-sensitive.
}

func (g *admission) backoffCapLocked() time.Duration {
	d := g.backoffBase
	for i := 0; i < g.backoffAttempt; i++ {
		if d >= g.backoffMax {
			return g.backoffMax
		}
		if d > g.backoffMax/2 {
			return g.backoffMax
		}
		d *= 2
	}
	if d > g.backoffMax {
		return g.backoffMax
	}
	return d
}

func (g *admission) enterBackoffLocked(at time.Time) {
	if !g.backoffEnabled {
		return
	}
	if at.IsZero() {
		at = g.now()
	}
	capDelay := g.backoffCapLocked()
	delay := g.jitter(capDelay)
	if delay < 0 {
		delay = 0
	}
	if delay > capDelay {
		delay = capDelay
	}
	if delay > g.backoffMax {
		delay = g.backoffMax
	}
	g.backoff = delay
	g.backoffUntil = at.Add(delay)
	g.backoffAttempt++
	g.probeInFlight = false
	g.probeWaiter = nil
}

func (g *admission) clearBackoffLocked() {
	g.backoffAttempt = 0
	g.backoff = 0
	g.backoffUntil = time.Time{}
	g.probeInFlight = false
	g.probeWaiter = nil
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
