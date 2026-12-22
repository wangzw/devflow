package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	externalMinWait      = time.Minute
	externalMaxWait      = time.Hour
	externalMaxPause     = 65 * time.Minute
	externalRejectWindow = 10 * time.Minute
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

	// Policy-selected behavior knobs consumed by the state machine.
	waitOnRateLimit            bool
	serviceDeadlineRateLimited bool
	quotaEnabled               bool
	priorityEnabled            bool
	backoffEnabled             bool
	backoffBase                time.Duration
	probeOnBackoff             bool
	lowQuotaEnabled            bool
	lowQuotaThresholdPercent   int
	unauthorizedBlock          bool
	unauthorizedBlockWindow    time.Duration
	unauthorizedProbe          bool
	rateLimitMinWait           time.Duration
	rateLimitMaxWait           time.Duration
	rateLimitPauseCap          time.Duration
	externalRateLimit          bool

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

	// Pause and low-quota state. ExternalRead uses the pause fields; both
	// policies track low quota. It is kept separate from the Train bucket and
	// rate-limit windows so both policies share one lock and credential reset.
	pauseEpoch     int
	pauseStart     time.Time
	pauseUntil     time.Time
	pauseNextWait  time.Duration
	pauseTurnWaits map[int]time.Duration
	lowActive      bool
	lowSince       time.Time
	lowUntil       time.Time

	// ExternalRead rejected-credential state.
	rejectedToken         string
	rejectedAt            time.Time
	credentialProbeSeq    uint64
	activeCredentialProbe uint64

	waiters []*waiter
	nextSeq uint64
	notify  chan struct{}
}

// newAdmission constructs an admission state machine with resolved quota,
// tick, and backoff settings. The zero Budget selects the Train defaults.
func newAdmission(b Budget, now func() time.Time, after func(time.Duration) <-chan time.Time) *admission {
	return newAdmissionPolicy(resolvePolicy(Config{Budget: b}), now, after)
}

// newAdmissionPolicy constructs an admission state machine whose quota, tick,
// backoff, low-quota, credential-rejection, and external rate-limit settings
// are selected by policy.
func newAdmissionPolicy(policy Policy, now func() time.Time, after func(time.Duration) <-chan time.Time) *admission {
	if policy.kind == policyUnset {
		policy = TrainPolicy()
	}
	if now == nil {
		now = time.Now
	}
	if after == nil {
		after = time.After
	}
	perTick := policy.perTick
	if perTick <= 0 {
		perTick = defaultPerTick
	}
	limit := policy.quotaLimit
	if limit <= 0 {
		limit = defaultQuotaLimit
	}
	reserve := policy.quotaReserve
	if reserve <= 0 {
		reserve = defaultReserve(limit)
	}
	refillPerSecond := policy.quotaRefillPerSecond
	if refillPerSecond <= 0 {
		refillPerSecond = quotaRefillRate(limit)
	}
	backoffMax := policy.backoffMax
	if backoffMax <= 0 {
		backoffMax = defaultBackoffMax
	}
	backoffBase := policy.backoffBase
	if backoffBase <= 0 {
		backoffBase = time.Second
	}
	jitter := fullJitter
	if !policy.backoffJitter {
		jitter = func(limit time.Duration) time.Duration { return limit }
	}
	return &admission{
		now:                        now,
		after:                      after,
		perTick:                    perTick,
		waitOnRateLimit:            policy.waitOnRateLimit,
		serviceDeadlineRateLimited: policy.serviceDeadlineRateLimited,
		quotaEnabled:               policy.quotaEnabled,
		priorityEnabled:            policy.priorityEnabled,
		backoffEnabled:             policy.backoffEnabled,
		backoffBase:                backoffBase,
		probeOnBackoff:             policy.probeOnBackoff,
		lowQuotaEnabled:            policy.lowQuotaEnabled,
		lowQuotaThresholdPercent:   policy.lowQuotaThresholdPercent,
		unauthorizedBlock:          policy.unauthorizedBlock,
		unauthorizedBlockWindow:    policy.unauthorizedBlockWindow,
		unauthorizedProbe:          policy.unauthorizedProbe,
		rateLimitMinWait:           policy.rateLimitMinWait,
		rateLimitMaxWait:           policy.rateLimitMaxWait,
		rateLimitPauseCap:          policy.rateLimitPauseCap,
		externalRateLimit:          policy.rateLimitMinWait > 0 || policy.rateLimitMaxWait > 0 || policy.rateLimitPauseCap > 0,
		baseLimit:                  limit,
		baseReserve:                reserve,
		baseRefillPerSecond:        refillPerSecond,
		limit:                      limit,
		reserve:                    reserve,
		reserveOverride:            policy.quotaReserveOverride,
		tokens:                     float64(limit),
		remaining:                  limit,
		refillPerSecond:            refillPerSecond,
		lastRefill:                 now(),
		backoffMax:                 backoffMax,
		jitter:                     jitter,
		pauseTurnWaits:             make(map[int]time.Duration),
		notify:                     make(chan struct{}),
	}
}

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
	if !g.waitOnRateLimit && g.isBlockedLocked(now) {
		g.removeWaiterLocked(w)
		w.decided = true
		until, ok := g.periodUntilLocked(now)
		err := &rateLimitDeadlineError{}
		if ok {
			err.retryAfter = until.Sub(now)
			if err.retryAfter < time.Second {
				err.retryAfter = time.Second
			}
			if g.externalRateLimit {
				if externalUntil, paused := g.externalPauseLocked(now); paused {
					err.resetAt = externalUntil
				}
			} else if g.resetPending && now.Before(g.resetAt) {
				err.resetAt = g.resetAt
			}
		} else {
			err.retryAfter = time.Second
		}
		g.mu.Unlock()
		return nil, err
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
		probe := g.probeOnBackoff && g.backoffAttempt > 0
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
	quotaAllows := func(need int64) bool {
		return !g.quotaEnabled || g.tokens >= float64(need)
	}
	switch w.purpose {
	case emergency:
		return true
	case write:
		return quotaAllows(1)
	case discovery:
		return quotaAllows(g.reserve + 1)
	case judgment:
		return quotaAllows(g.reserve+1) && (w.tick == nil || w.tick.allows())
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
	scarce := probe || (g.quotaEnabled && g.tokens < 2)
	var best *waiter
	for _, w := range g.waiters {
		if best == nil {
			best = w
			continue
		}
		if scarce && g.priorityEnabled {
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
	if g.quotaEnabled && g.tokens >= 1 {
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

// observeQuotaHeadersLocked applies quota response headers to the bucket. The
// caller must hold mu. It returns the observed remaining count when present
// so the rate-limit window logic can decide whether the primary quota is
// exhausted.
func (g *admission) observeQuotaHeadersLocked(header http.Header) (remaining int64, hasRemaining bool) {
	if !g.quotaEnabled {
		return 0, false
	}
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
	g.observeResponseProbe(status, header, body, at, nil)
}

func (g *admission) observeResponseProbe(status int, header http.Header, body []byte, at time.Time, probe *waiter) {
	if status == http.StatusUnauthorized {
		g.clearProbeBackoff(probe)
		return
	}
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
	g.observeLowQuotaLocked(now, header)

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

// observeRequestResponse applies one pipeline response through the selected
// quota, low-quota, backoff, and rate-limit behavior. It returns the rate-limit
// window when the response is classified as limited.
func (g *admission) observeRequestResponse(turn, status int, header http.Header, body []byte, at time.Time, partial bool, probe *waiter) *externalRateLimit {
	if status == 0 {
		return nil
	}
	if status == http.StatusUnauthorized {
		g.clearProbeBackoff(probe)
		return nil
	}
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
	oldPauseEpoch := g.pauseEpoch
	oldPauseStart := g.pauseStart
	oldPauseUntil := g.pauseUntil

	remainingVal, hasRemaining := g.observeQuotaHeadersLocked(header)
	g.observeLowQuotaLocked(now, header)

	var rl *externalRateLimit
	if g.externalRateLimit {
		message := parseAPIMessage(body)
		rl = g.observeExternalResponseLocked(turn, status, header, message, now)
	} else {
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
		_, hasRetryAfter := limiterHeaderValue(header, "Retry-After")
		limited := status == http.StatusTooManyRequests ||
			(status == http.StatusForbidden &&
				(primaryExhausted || hasRetryAfter || externalMessageRateLimit(message)))
		if limited {
			if until, ok := g.periodUntilLocked(now); ok && until.After(now) {
				rl = &externalRateLimit{until: until, status: status, message: message}
			}
		}
	}

	if status >= 500 {
		g.enterBackoffLocked(at)
	} else if !partial {
		g.clearBackoffLocked()
	}

	waitChanged := oldResetPending != g.resetPending ||
		(g.resetPending && !oldResetAt.Equal(g.resetAt)) ||
		!oldSecondary.Equal(g.secondaryUntil) ||
		oldBackoffAttempt != g.backoffAttempt ||
		oldProbe != g.probeInFlight ||
		(g.backoffAttempt > 0 && !oldBackoffUntil.Equal(g.backoffUntil)) ||
		oldPauseEpoch != g.pauseEpoch ||
		!oldPauseStart.Equal(g.pauseStart) ||
		!oldPauseUntil.Equal(g.pauseUntil)
	if waitChanged {
		g.broadcastLocked()
		g.pumpLocked(now)
	}
	return rl
}

// clearProbeBackoff clears backoff and probe state when the active backoff
// probe is the one that received HTTP 401. Other requests' 401 responses leave
// the active probe and backoff untouched.
func (g *admission) clearProbeBackoff(probe *waiter) {
	if probe == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.probeInFlight || g.probeWaiter != probe {
		return
	}
	now := g.now()
	g.refreshLocked(now)
	g.clearBackoffLocked()
	g.broadcastLocked()
	g.pumpLocked(now)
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

func (g *admission) refreshLocked(now time.Time) {
	g.refillQuotaLocked(now)
	if !g.secondaryUntil.IsZero() && !now.Before(g.secondaryUntil) {
		g.secondaryUntil = time.Time{}
	}
}

func (g *admission) periodUntilLocked(now time.Time) (time.Time, bool) {
	var until time.Time
	if g.externalRateLimit {
		if externalUntil, paused := g.externalPauseLocked(now); paused {
			until = externalUntil
		}
	} else {
		if g.resetPending && now.Before(g.resetAt) {
			until = g.resetAt
		}
		if !g.secondaryUntil.IsZero() && now.Before(g.secondaryUntil) && g.secondaryUntil.After(until) {
			until = g.secondaryUntil
		}
	}
	if g.backoffAttempt > 0 && now.Before(g.backoffUntil) && g.backoffUntil.After(until) {
		until = g.backoffUntil
	}
	if !until.IsZero() {
		return until, true
	}
	return time.Time{}, false
}

func (g *admission) blockedDurationLocked(now time.Time) (time.Duration, bool) {
	until, ok := g.periodUntilLocked(now)
	if !ok {
		return 0, false
	}
	return until.Sub(now), true
}

func (g *admission) pause() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.refreshLocked(now)
	return g.periodUntilLocked(now)
}

func (g *admission) deadlineWaitErrorLocked(ctx context.Context, err error) error {
	if !g.serviceDeadlineRateLimited {
		return err
	}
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
	if g.externalRateLimit {
		if _, paused := g.externalPauseLocked(now); paused {
			return true
		}
	} else {
		if g.resetPending && now.Before(g.resetAt) {
			return true
		}
		if !g.secondaryUntil.IsZero() && now.Before(g.secondaryUntil) {
			return true
		}
	}
	if g.backoffAttempt > 0 && !g.probeInFlight && now.Before(g.backoffUntil) {
		return true
	}
	return g.probeInFlight
}

// resetCredentialState clears quota, pause, low-quota, rejected-credential,
// backoff, and probe state kept for the previous credential, restores the
// configured budget, and wakes waiters blocked on the cleared windows.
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
	g.resetExternalLocked()
	g.broadcastLocked()
	g.pumpLocked(now)
}

func (g *admission) resetExternalLocked() {
	g.pauseEpoch++
	g.clearExternalPauseLocked()
	g.pauseNextWait = 0
	g.pauseTurnWaits = make(map[int]time.Duration)
	g.lowActive = false
	g.lowSince = time.Time{}
	g.lowUntil = time.Time{}
	g.rejectedToken = ""
	g.rejectedAt = time.Time{}
	g.activeCredentialProbe = 0
}

type externalRateLimit struct {
	until   time.Time
	status  int
	message string
}

func (e *externalRateLimit) Error() string {
	local := e.until.In(time.Local).Format(time.RFC3339)
	switch {
	case e.status != 0 && e.message != "":
		return fmt.Sprintf("GitHub rate limited (HTTP %d): %s, expected to recover at %s", e.status, e.message, local)
	case e.message != "":
		return fmt.Sprintf("GitHub rate limited: %s, expected to recover at %s", e.message, local)
	case e.status != 0:
		return fmt.Sprintf("GitHub rate limited (HTTP %d), expected to recover at %s", e.status, local)
	default:
		return fmt.Sprintf("GitHub rate limited, expected to recover at %s", local)
	}
}

// beginExternal returns the ExternalRead pause epoch or fails fast while a
// pause is active. An expired pause or a clock moved before its start clears
// the pause and advances the epoch so the next request can probe.
func (g *admission) beginExternal() (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if until, paused := g.externalPauseLocked(now); paused {
		return 0, &externalRateLimit{until: until}
	}
	if g.pauseUntil.After(now) {
		g.clearExternalPauseLocked()
		g.pauseEpoch++
	}
	return g.pauseEpoch, nil
}

// observeExternalResponse applies an ExternalRead response to pause and
// low-quota state and returns the rate-limit window when the response is
// classified as limited. A 401 leaves pause and low-quota state unchanged.
func (g *admission) observeExternalResponse(turn, status int, header http.Header, message string) *externalRateLimit {
	if status == http.StatusUnauthorized {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.observeLowQuotaLocked(now, header)
	return g.observeExternalResponseLocked(turn, status, header, message, now)
}

func (g *admission) observeExternalResponseLocked(turn, status int, header http.Header, message string, now time.Time) *externalRateLimit {
	retryAfter, hasRetryAfter := limiterHeaderValue(header, "Retry-After")
	remaining, hasRemaining := intHeader(header, "X-RateLimit-Remaining")
	resetSec, hasReset := intHeader(header, "X-RateLimit-Reset")
	limited := status == http.StatusTooManyRequests ||
		(status == http.StatusForbidden &&
			((hasRemaining && remaining == 0) || hasRetryAfter || externalMessageRateLimit(message)))
	if externalSuccess(status) && turn == g.pauseEpoch {
		g.pauseNextWait = 0
		g.clearExternalPauseLocked()
	}
	if !limited && (!hasRemaining || remaining != 0) {
		return nil
	}
	explicit, hasExplicit := externalExplicitUntil(retryAfter, hasRetryAfter, remaining, hasRemaining, resetSec, hasReset, now)
	until := g.applyExternalPauseLocked(turn, explicit, hasExplicit, now)
	if limited {
		return &externalRateLimit{until: until, status: status, message: message}
	}
	return nil
}

func (g *admission) externalPause() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.externalPauseLocked(g.now())
}

func (g *admission) externalPauseLocked(now time.Time) (time.Time, bool) {
	if !g.pauseUntil.After(now) || now.Before(g.pauseStart) {
		return time.Time{}, false
	}
	return g.pauseUntil, true
}

func (g *admission) clearExternalPauseLocked() {
	g.pauseStart = time.Time{}
	g.pauseUntil = time.Time{}
}

func (g *admission) applyExternalPauseLocked(turn int, explicit time.Time, hasExplicit bool, now time.Time) time.Time {
	if hasExplicit {
		return g.startExternalPauseLocked(explicit, now)
	}
	wait, ok := g.pauseTurnWaits[turn]
	if !ok {
		wait = g.pauseNextWait
		if wait <= 0 {
			wait = g.rateLimitMinWait
		}
		if g.pauseTurnWaits == nil {
			g.pauseTurnWaits = make(map[int]time.Duration)
		}
		g.pauseTurnWaits[turn] = wait
		g.pauseNextWait = wait * 2
		if g.pauseNextWait > g.rateLimitMaxWait {
			g.pauseNextWait = g.rateLimitMaxWait
		}
	}
	return g.startExternalPauseLocked(now.Add(wait).UTC(), now)
}

func (g *admission) startExternalPauseLocked(until, now time.Time) time.Time {
	if g.pauseUntil.After(now) && !now.Before(g.pauseStart) {
		limit := g.pauseStart.Add(g.rateLimitPauseCap)
		if until.After(limit) {
			until = limit
		}
		if until.After(g.pauseUntil) {
			g.pauseUntil = until
		}
		return g.pauseUntil
	}
	g.pauseEpoch++
	g.pauseStart = now
	limit := now.Add(g.rateLimitPauseCap)
	if until.After(limit) {
		until = limit
	}
	g.pauseUntil = until
	return g.pauseUntil
}

func (g *admission) observeLowQuotaLocked(now time.Time, header http.Header) {
	if !g.lowQuotaEnabled {
		return
	}
	remaining, hasRemaining := intHeader(header, "X-RateLimit-Remaining")
	limit, hasLimit := intHeader(header, "X-RateLimit-Limit")
	resetSec, hasReset := intHeader(header, "X-RateLimit-Reset")
	if !hasRemaining || !hasLimit || !hasReset || limit <= 0 {
		return
	}
	resetAt := time.Unix(resetSec, 0).UTC()
	below := externalBelowThreshold(remaining, limit, g.lowQuotaThresholdPercent)
	if below {
		if !g.lowActive || !g.lowUntil.Equal(resetAt) {
			g.lowSince = now
		}
	} else {
		g.lowSince = time.Time{}
	}
	g.lowUntil = resetAt
	g.lowActive = below
}

func (g *admission) externalLow() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if g.lowActive && g.lowUntil.After(now) && !now.Before(g.lowSince) {
		return g.lowUntil, true
	}
	return time.Time{}, false
}

func (g *admission) credentialProbe(token string) (uint64, bool) {
	if token == "" || !g.unauthorizedBlock {
		return 0, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rejectedToken == "" || g.rejectedToken != token {
		return 0, false
	}
	now := g.now()
	if now.Before(g.rejectedAt) || !now.Before(g.rejectedAt.Add(g.unauthorizedBlockWindow)) {
		if !g.unauthorizedProbe {
			return 0, true
		}
		if g.activeCredentialProbe == 0 {
			g.credentialProbeSeq++
			g.activeCredentialProbe = g.credentialProbeSeq
			return g.activeCredentialProbe, false
		}
	}
	return 0, true
}

func (g *admission) releaseCredentialProbe(probe uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.activeCredentialProbe == probe {
		g.activeCredentialProbe = 0
	}
}

func (g *admission) markCredentialRejected(token string) {
	if !g.unauthorizedBlock || token == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rejectedToken = token
	g.rejectedAt = g.now()
	g.activeCredentialProbe = 0
}

func (g *admission) clearCredentialRejected(token string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rejectedToken == token {
		g.rejectedToken = ""
		g.rejectedAt = time.Time{}
		g.activeCredentialProbe = 0
	}
}

func (g *admission) observeCredentialStatus(token string, status int, probe uint64) {
	if externalCredentialAccepted(status) {
		g.clearCredentialRejected(token)
		return
	}
	if status == http.StatusUnauthorized || probe != 0 {
		g.markCredentialRejected(token)
	}
}

func externalSuccess(status int) bool {
	return status == http.StatusNotModified || (status >= http.StatusOK && status < http.StatusMultipleChoices)
}

func externalCredentialAccepted(status int) bool {
	switch status {
	case http.StatusOK, http.StatusNotModified, http.StatusNotFound, http.StatusGone, http.StatusConflict:
		return true
	default:
		return false
	}
}

func externalMessageRateLimit(message string) bool {
	return strings.Contains(strings.ToLower(message), "rate limit")
}

func externalExplicitUntil(retryAfter string, hasRetryAfter bool, remaining int64, hasRemaining bool, resetSec int64, hasReset bool, now time.Time) (time.Time, bool) {
	if hasRetryAfter {
		if until, ok := externalRetryAfterUntil(retryAfter, now); ok {
			return until, true
		}
	}
	if hasRemaining && remaining == 0 && hasReset {
		until := time.Unix(resetSec, 0).UTC()
		if until.After(now) {
			return until, true
		}
	}
	return time.Time{}, false
}

func externalRetryAfterUntil(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		const maxDelay = time.Duration(1<<63 - 1)
		if seconds <= 0 || seconds > int64(maxDelay/time.Second) {
			return time.Time{}, false
		}
		return now.Add(time.Duration(seconds) * time.Second).UTC(), true
	}
	if until, err := http.ParseTime(value); err == nil {
		until = until.UTC()
		if until.After(now) {
			return until, true
		}
	}
	return time.Time{}, false
}

func externalBelowThreshold(remaining, limit int64, percent int) bool {
	if limit <= 0 || percent <= 0 {
		return false
	}
	if remaining < 0 {
		return true
	}
	return remaining*100 < limit*int64(percent)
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
