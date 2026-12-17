package github

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

const (
	quotaMinWait  = time.Minute
	quotaMaxWait  = time.Hour
	quotaMaxPause = 65 * time.Minute
)

// RateLimited reports that GitHub rate limited a request and no request may be
// sent until Until.
type RateLimited struct {
	// Until is when requests may resume.
	Until time.Time

	status  int
	message string
}

// Error describes the rate limit and the expected recovery time in local time.
func (e *RateLimited) Error() string {
	local := clock.Local(e.Until).Format(time.RFC3339)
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

type quota struct {
	clk clock.Clock

	mu         sync.Mutex
	epoch      int
	pauseStart time.Time
	pauseUntil time.Time
	nextWait   time.Duration
	// The wait is stored per turn so concurrent responses from one batch do not
	// advance the backoff more than once.
	turnWaits map[int]time.Duration

	lowActive bool
	lowUntil  time.Time
}

func newQuota(clk clock.Clock) *quota {
	return &quota{clk: clk, turnWaits: make(map[int]time.Duration)}
}

func (q *quota) begin() (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	now := q.clk.Now()
	if until, paused := q.activePauseLocked(now); paused {
		return 0, &RateLimited{Until: until}
	}
	if q.pauseUntil.After(now) {
		q.clearPauseLocked()
		q.epoch++
	}
	return q.epoch, nil
}

func (q *quota) end(turn, status int, header http.Header, message string) *RateLimited {
	if status == http.StatusUnauthorized {
		return nil
	}

	retryAfter, hasRetryAfter := quotaHeader(header, "Retry-After")
	remaining, hasRemaining := quotaHeaderInt(header, "X-RateLimit-Remaining")
	limit, hasLimit := quotaHeaderInt(header, "X-RateLimit-Limit")
	resetSec, hasReset := quotaHeaderInt(header, "X-RateLimit-Reset")

	q.mu.Lock()
	defer q.mu.Unlock()

	now := q.clk.Now()
	if hasRemaining && hasLimit && hasReset && limit > 0 {
		q.lowUntil = time.Unix(resetSec, 0).UTC()
		q.lowActive = quotaBelowThreshold(remaining, limit)
	}

	limited := status == http.StatusTooManyRequests ||
		(status == http.StatusForbidden &&
			((hasRemaining && remaining == 0) || hasRetryAfter || quotaMessageRateLimit(message)))

	// A success from a request sent before the latest pause must not reset the backoff.
	if quotaSuccess(status) && turn == q.epoch {
		q.nextWait = 0
		q.clearPauseLocked()
	}
	if !limited && (!hasRemaining || remaining != 0) {
		return nil
	}

	explicit, hasExplicit := quotaExplicitUntil(retryAfter, hasRetryAfter, remaining, hasRemaining, resetSec, hasReset, now)
	until := q.applyPause(turn, explicit, hasExplicit, now)
	if limited {
		return &RateLimited{Until: until, status: status, message: message}
	}
	return nil
}

func (q *quota) pause() (time.Time, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.activePauseLocked(q.clk.Now())
}

func (q *quota) reset() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.epoch++
	q.clearPauseLocked()
	q.nextWait = 0
	q.turnWaits = make(map[int]time.Duration)
	q.lowActive = false
	q.lowUntil = time.Time{}
}

func (q *quota) activePauseLocked(now time.Time) (time.Time, bool) {
	if !q.pauseUntil.After(now) || now.Before(q.pauseStart) {
		return time.Time{}, false
	}
	return q.pauseUntil, true
}

func (q *quota) clearPauseLocked() {
	q.pauseStart = time.Time{}
	q.pauseUntil = time.Time{}
}

func (q *quota) low() (time.Time, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.lowActive && q.lowUntil.After(q.clk.Now()) {
		return q.lowUntil, true
	}
	return time.Time{}, false
}

func (q *quota) applyPause(turn int, explicit time.Time, hasExplicit bool, now time.Time) time.Time {
	if hasExplicit {
		return q.startPause(explicit, now)
	}

	wait, ok := q.turnWaits[turn]
	if !ok {
		wait = q.nextWait
		if wait <= 0 {
			wait = quotaMinWait
		}
		q.turnWaits[turn] = wait
		q.nextWait = wait * 2
		if q.nextWait > quotaMaxWait {
			q.nextWait = quotaMaxWait
		}
	}
	return q.startPause(now.Add(wait).UTC(), now)
}

func (q *quota) startPause(until, now time.Time) time.Time {
	if q.pauseUntil.After(now) && !now.Before(q.pauseStart) {
		limit := q.pauseStart.Add(quotaMaxPause)
		if until.After(limit) {
			until = limit
		}
		if until.After(q.pauseUntil) {
			q.pauseUntil = until
		}
		return q.pauseUntil
	}
	q.epoch++
	q.pauseStart = now
	limit := now.Add(quotaMaxPause)
	if until.After(limit) {
		until = limit
	}
	q.pauseUntil = until
	return q.pauseUntil
}

func quotaExplicitUntil(retryAfter string, hasRetryAfter bool, remaining int64, hasRemaining bool, resetSec int64, hasReset bool, now time.Time) (time.Time, bool) {
	if hasRetryAfter {
		if until, ok := quotaParseRetryAfter(retryAfter, now); ok {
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

func quotaParseRetryAfter(value string, now time.Time) (time.Time, bool) {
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

func quotaHeader(header http.Header, name string) (string, bool) {
	if header == nil {
		return "", false
	}
	if values, ok := header[http.CanonicalHeaderKey(name)]; ok && len(values) > 0 {
		return values[0], true
	}
	for key, values := range header {
		if strings.EqualFold(key, name) && len(values) > 0 {
			return values[0], true
		}
	}
	return "", false
}

func quotaHeaderInt(header http.Header, name string) (int64, bool) {
	value, ok := quotaHeader(header, name)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func quotaMessageRateLimit(message string) bool {
	return strings.Contains(strings.ToLower(message), "rate limit")
}

func quotaSuccess(status int) bool {
	return status == http.StatusNotModified || (status >= http.StatusOK && status < http.StatusMultipleChoices)
}

func quotaBelowThreshold(remaining, limit int64) bool {
	if limit <= 0 {
		return false
	}
	if remaining < 0 {
		return true
	}
	quotient, remainder := limit/5, limit%5
	return remaining < quotient || (remainder > 0 && remaining == quotient)
}
