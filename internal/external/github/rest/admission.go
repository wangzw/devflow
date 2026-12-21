package rest

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// admission is the single concurrency-safe admission state machine shared by
// every request path of a GitHub client. It owns the quota token bucket,
// response-derived rate-limit windows, backoff and probe state, and queued
// waiters.
//
// Lock boundaries: mu guards every field of admission. Methods ending in
// Locked must be called with mu held and never acquire mu themselves. The
// per-view tickCounter is a leaf lock: it may be locked while mu is held, but
// code holding a tickCounter lock must not acquire mu.
type admission struct {
	mu sync.Mutex

	now   func() time.Time
	after func(time.Duration) <-chan time.Time

	perTick int

	// Quota token bucket. tokens is the local allowance; remaining mirrors the
	// last observed server allowance; resetAt is the last observed
	// x-ratelimit-reset time; resource is the last non-empty
	// x-ratelimit-resource value.
	baseLimit           int64
	baseReserve         int64
	baseRefillPerSecond float64
	limit               int64
	reserve             int64
	reserveOverride     bool
	tokens              float64
	remaining           int64
	refillPerSecond     float64
	lastRefill          time.Time
	resetAt             time.Time
	resetPending        bool
	resource            string

	secondaryUntil time.Time

	backoffMax     time.Duration
	backoffAttempt int
	backoff        time.Duration
	backoffUntil   time.Time
	probeInFlight  bool
	probeWaiter    *waiter
	jitter         func(time.Duration) time.Duration

	waiters []*waiter
	nextSeq uint64
	notify  chan struct{}
}

// gate is the current request pipeline's name for the admission state
// machine. It aliases admission so existing call sites share the same state
// and lock while named admission policies are introduced.
type gate = admission

// newAdmission constructs an admission state machine with resolved quota,
// tick, and backoff settings. The zero Budget selects the Train defaults.
func newAdmission(b Budget, now func() time.Time, after func(time.Duration) <-chan time.Time) *admission {
	if now == nil {
		now = time.Now
	}
	if after == nil {
		after = time.After
	}
	perTick, limit, reserve, refillPerSecond, backoffMax := resolveBudget(b)
	return &admission{
		now:                 now,
		after:               after,
		perTick:             perTick,
		baseLimit:           limit,
		baseReserve:         reserve,
		baseRefillPerSecond: refillPerSecond,
		limit:               limit,
		reserve:             reserve,
		reserveOverride:     b.reserve > 0,
		tokens:              float64(limit),
		remaining:           limit,
		refillPerSecond:     refillPerSecond,
		lastRefill:          now(),
		backoffMax:          backoffMax,
		jitter:              fullJitter,
		notify:              make(chan struct{}),
	}
}

// newGate preserves the constructor name used by the current request pipeline.
func newGate(b Budget, now func() time.Time, after func(time.Duration) <-chan time.Time) *gate {
	return newAdmission(b, now, after)
}

// resetCredentialState clears quota, pause, low-quota, backoff and probe state
// observed for the previous credential, restores the configured budget, and
// wakes waiters blocked on the cleared windows.
func (g *admission) resetCredentialState() {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.limit = g.baseLimit
	g.reserve = g.baseReserve
	g.refillPerSecond = g.baseRefillPerSecond
	g.tokens = float64(g.limit)
	g.remaining = g.limit
	g.lastRefill = now
	g.resetAt = time.Time{}
	g.resetPending = false
	g.resource = ""
	g.secondaryUntil = time.Time{}
	g.clearBackoffLocked()
	g.broadcastLocked()
	g.pumpLocked(now)
}

// observeQuotaHeadersLocked applies quota response headers to the bucket. The
// caller must hold mu. It returns the observed remaining count when present
// so the rate-limit window logic can decide whether the primary quota is
// exhausted.
func (g *admission) observeQuotaHeadersLocked(header http.Header) (remaining int64, hasRemaining bool) {
	limitVal, hasLimit := intHeader(header, "x-ratelimit-limit")
	remainingVal, hasRemaining := intHeader(header, "x-ratelimit-remaining")
	resetVal, hasReset := intHeader(header, "x-ratelimit-reset")

	if hasLimit && limitVal > 0 {
		g.setLimitLocked(limitVal)
	}
	if hasRemaining {
		if remainingVal < 0 {
			remainingVal = 0
		}
		if remainingVal > g.limit {
			remainingVal = g.limit
		}
		g.remaining = remainingVal
		if float64(remainingVal) < g.tokens {
			g.tokens = float64(remainingVal)
		}
	}
	if hasReset && resetVal > 0 {
		g.resetAt = time.Unix(resetVal, 0)
	}
	if v, ok := limiterHeaderValue(header, "x-ratelimit-resource"); ok && strings.TrimSpace(v) != "" {
		g.resource = strings.TrimSpace(v)
	}
	return remainingVal, hasRemaining
}

// setLimitLocked updates the quota limit and its derived refill rate and
// default reserve. An explicitly configured reserve is preserved. The caller
// must hold g.mu.
func (g *admission) setLimitLocked(limit int64) {
	g.limit = limit
	g.refillPerSecond = quotaRefillRate(limit)
	if !g.reserveOverride {
		g.reserve = defaultReserve(limit)
	}
	if g.tokens > float64(limit) {
		g.tokens = float64(limit)
	}
	if g.remaining > limit {
		g.remaining = limit
	}
}

// refillQuotaLocked adds tokens for elapsed time and restores the bucket to
// full once a pending primary quota reset time has passed. The caller must
// hold g.mu.
func (g *admission) refillQuotaLocked(now time.Time) {
	if g.lastRefill.IsZero() {
		g.lastRefill = now
	} else if now.After(g.lastRefill) {
		elapsed := now.Sub(g.lastRefill).Seconds()
		g.tokens += elapsed * g.refillPerSecond
		if g.tokens > float64(g.limit) {
			g.tokens = float64(g.limit)
		}
		g.lastRefill = now
	}
	if g.resetPending && !now.Before(g.resetAt) {
		g.restoreQuotaLocked()
	}
}

// restoreQuotaLocked returns the bucket to full at the observed quota reset
// and clears the pending reset state. The caller must hold mu.
func (g *admission) restoreQuotaLocked() {
	g.resetPending = false
	g.remaining = g.limit
	g.tokens = float64(g.limit)
}

func limiterHeaderValue(h http.Header, key string) (string, bool) {
	if h == nil {
		return "", false
	}
	if vals, ok := h[http.CanonicalHeaderKey(key)]; ok {
		if len(vals) == 0 {
			return "", true
		}
		return vals[0], true
	}
	for k, vals := range h {
		if strings.EqualFold(k, key) {
			if len(vals) == 0 {
				return "", true
			}
			return vals[0], true
		}
	}
	return "", false
}

func intHeader(h http.Header, key string) (int64, bool) {
	v, ok := limiterHeaderValue(h, key)
	if !ok {
		return 0, false
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
