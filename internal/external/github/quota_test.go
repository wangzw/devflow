package github

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func quotaTestStart() time.Time {
	return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
}

func quotaTestHeaders(limit, remaining int64, reset time.Time) http.Header {
	h := make(http.Header)
	h.Set("x-ratelimit-limit", strconv.FormatInt(limit, 10))
	h.Set("x-ratelimit-remaining", strconv.FormatInt(remaining, 10))
	h.Set("x-ratelimit-reset", strconv.FormatInt(reset.Unix(), 10))
	return h
}

func quotaTestHeader(kv ...string) http.Header {
	h := make(http.Header)
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func quotaTestBegin(t *testing.T, q *quota) int {
	t.Helper()
	turn, err := q.begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	return turn
}

// TestQuotaRetryAfter checks that retry-after sets the pause end and takes priority over the reset time.
func TestQuotaRetryAfter(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	reset := start.Add(10 * time.Minute)
	cases := []struct {
		name   string
		status int
		header http.Header
		want   time.Duration
	}{
		{
			name:   "429 seconds over reset",
			status: http.StatusTooManyRequests,
			header: quotaTestHeader(
				"Retry-After", "120",
				"X-RateLimit-Limit", "5000",
				"X-RateLimit-Remaining", "0",
				"X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10),
			),
			want: 2 * time.Minute,
		},
		{
			name:   "403 seconds with remaining quota",
			status: http.StatusForbidden,
			header: quotaTestHeader(
				"Retry-After", "45",
				"X-RateLimit-Limit", "5000",
				"X-RateLimit-Remaining", "100",
				"X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10),
			),
			want: 45 * time.Second,
		},
		{
			name:   "429 http date",
			status: http.StatusTooManyRequests,
			header: quotaTestHeader("Retry-After", start.Add(90*time.Second).Format(http.TimeFormat)),
			want:   90 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clk := testclock.New(start)
			q := newQuota(clk)
			turn := quotaTestBegin(t, q)
			rl := q.end(turn, tc.status, tc.header, "rate limit")
			if rl == nil {
				t.Fatal("end returned nil, want *RateLimited")
			}
			want := start.Add(tc.want)
			if !rl.Until.Equal(want) {
				t.Fatalf("RateLimited.Until = %v, want %v", rl.Until, want)
			}
			until, paused := q.pause()
			if !paused || !until.Equal(want) {
				t.Fatalf("pause() = (%v, %v), want (%v, true)", until, paused, want)
			}
		})
	}
}

// TestQuotaResetTime checks when the quota reset time and the default backoff set the pause end.
func TestQuotaResetTime(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	reset := start.Add(5 * time.Minute)
	resetHeader := quotaTestHeaders(5000, 0, reset)
	positiveRemaining := quotaTestHeaders(5000, 100, reset)
	cases := []struct {
		name   string
		status int
		header http.Header
		msg    string
		want   time.Time
	}{
		{"403 remaining zero", http.StatusForbidden, resetHeader, "API rate limit exceeded", reset},
		{"429 remaining zero", http.StatusTooManyRequests, resetHeader, "", reset},
		{"403 remaining zero without reset", http.StatusForbidden, quotaTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "0"), "API rate limit exceeded", start.Add(time.Minute)},
		{"429 with remaining ignores reset", http.StatusTooManyRequests, positiveRemaining, "", start.Add(time.Minute)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clk := testclock.New(start)
			q := newQuota(clk)
			turn := quotaTestBegin(t, q)
			rl := q.end(turn, tc.status, tc.header, tc.msg)
			if rl == nil {
				t.Fatal("end returned nil, want *RateLimited")
			}
			if !rl.Until.Equal(tc.want) {
				t.Fatalf("RateLimited.Until = %v, want %v", rl.Until, tc.want)
			}
		})
	}
}

// TestQuotaNoTimeHintDoubles checks the capped 1, 2, 4 minute backoff progression and its reset on success.
func TestQuotaNoTimeHintDoubles(t *testing.T) {
	t.Parallel()

	clk := testclock.New(quotaTestStart())
	q := newQuota(clk)
	const msg = "You have exceeded a secondary rate limit."
	waits := []time.Duration{
		time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		16 * time.Minute,
		32 * time.Minute,
		time.Hour,
		time.Hour,
	}
	for i, wait := range waits {
		turn, err := q.begin()
		if err != nil {
			t.Fatalf("round %d begin: %v", i, err)
		}
		rl := q.end(turn, http.StatusForbidden, nil, msg)
		if rl == nil {
			t.Fatalf("round %d: end returned nil", i)
		}
		want := clk.Now().Add(wait)
		if !rl.Until.Equal(want) {
			t.Fatalf("round %d Until = %v, want %v", i, rl.Until, want)
		}
		if until, paused := q.pause(); !paused || !until.Equal(want) {
			t.Fatalf("round %d pause() = (%v, %v), want (%v, true)", i, until, paused, want)
		}
		clk.Advance(wait - time.Second)
		if _, paused := q.pause(); !paused {
			t.Fatalf("round %d pause ended before %v", i, want)
		}
		if _, err := q.begin(); err == nil {
			t.Fatalf("round %d begin succeeded while paused", i)
		}
		clk.Advance(time.Second)
		if _, paused := q.pause(); paused {
			t.Fatalf("round %d still paused at %v", i, want)
		}
	}

	turn := quotaTestBegin(t, q)
	if rl := q.end(turn, http.StatusOK, nil, ""); rl != nil {
		t.Fatalf("successful response returned %v", rl)
	}
	turn = quotaTestBegin(t, q)
	rl := q.end(turn, http.StatusForbidden, nil, msg)
	want := clk.Now().Add(time.Minute)
	if rl == nil || !rl.Until.Equal(want) {
		t.Fatalf("after success Until = %v, want %v", rl, want)
	}

	clk.Advance(time.Minute)
	turn = quotaTestBegin(t, q)
	rl = q.end(turn, http.StatusForbidden, nil, msg)
	want = clk.Now().Add(2 * time.Minute)
	if rl == nil || !rl.Until.Equal(want) {
		t.Fatalf("second limit after success Until = %v, want %v", rl, want)
	}
}

// TestQuotaConcurrentRateLimits checks that simultaneous limited requests share one backoff step and the latest until.
func TestQuotaConcurrentRateLimits(t *testing.T) {
	t.Parallel()

	t.Run("untimed", func(t *testing.T) {
		t.Parallel()

		start := quotaTestStart()
		clk := testclock.New(start)
		q := newQuota(clk)
		first, err := q.begin()
		if err != nil {
			t.Fatalf("first begin: %v", err)
		}
		second, err := q.begin()
		if err != nil {
			t.Fatalf("second begin: %v", err)
		}
		if first != second {
			t.Fatalf("turns = %d and %d, want equal", first, second)
		}
		rl := q.end(first, http.StatusForbidden, nil, "rate limit")
		if rl == nil || !rl.Until.Equal(start.Add(time.Minute)) {
			t.Fatalf("first end = %v, want until %v", rl, start.Add(time.Minute))
		}

		clk.Advance(30 * time.Second)
		rl = q.end(second, http.StatusForbidden, nil, "rate limit")
		want := start.Add(90 * time.Second)
		if rl == nil || !rl.Until.Equal(want) {
			t.Fatalf("second end = %v, want until %v", rl, want)
		}
		if until, paused := q.pause(); !paused || !until.Equal(want) {
			t.Fatalf("pause() = (%v, %v), want (%v, true)", until, paused, want)
		}

		clk.Advance(60 * time.Second)
		if _, paused := q.pause(); paused {
			t.Fatal("still paused at second until")
		}
		next, err := q.begin()
		if err != nil {
			t.Fatalf("next begin: %v", err)
		}
		rl = q.end(next, http.StatusForbidden, nil, "rate limit")
		want = clk.Now().Add(2 * time.Minute)
		if rl == nil || !rl.Until.Equal(want) {
			t.Fatalf("next end = %v, want until %v", rl, want)
		}
	})

	t.Run("explicit latest", func(t *testing.T) {
		t.Parallel()

		start := quotaTestStart()
		clk := testclock.New(start)
		q := newQuota(clk)
		first := quotaTestBegin(t, q)
		second := quotaTestBegin(t, q)
		third := quotaTestBegin(t, q)

		rl := q.end(first, http.StatusTooManyRequests, quotaTestHeader("Retry-After", "60"), "")
		if rl == nil || !rl.Until.Equal(start.Add(time.Minute)) {
			t.Fatalf("first end = %v, want until %v", rl, start.Add(time.Minute))
		}
		clk.Advance(10 * time.Second)
		rl = q.end(second, http.StatusTooManyRequests, quotaTestHeader("Retry-After", "180"), "")
		want := start.Add(190 * time.Second)
		if rl == nil || !rl.Until.Equal(want) {
			t.Fatalf("second end = %v, want until %v", rl, want)
		}
		clk.Advance(10 * time.Second)
		rl = q.end(third, http.StatusTooManyRequests, quotaTestHeader("Retry-After", "30"), "")
		if rl == nil || !rl.Until.Equal(want) {
			t.Fatalf("third end = %v, want until %v", rl, want)
		}
		if until, paused := q.pause(); !paused || !until.Equal(want) {
			t.Fatalf("pause() = (%v, %v), want (%v, true)", until, paused, want)
		}
	})
}

// TestQuotaLateSuccessKeepsPause checks that a success from a request issued before the pause neither clears it nor resets backoff.
func TestQuotaLateSuccessKeepsPause(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	clk := testclock.New(start)
	q := newQuota(clk)
	limited := quotaTestBegin(t, q)
	late := quotaTestBegin(t, q)

	rl := q.end(limited, http.StatusForbidden, nil, "rate limit")
	if rl == nil || !rl.Until.Equal(start.Add(time.Minute)) {
		t.Fatalf("limited end = %v, want until %v", rl, start.Add(time.Minute))
	}
	clk.Advance(10 * time.Second)
	if lateRL := q.end(late, http.StatusOK, nil, ""); lateRL != nil {
		t.Fatalf("late success returned %v", lateRL)
	}
	want := start.Add(time.Minute)
	if until, paused := q.pause(); !paused || !until.Equal(want) {
		t.Fatalf("pause() = (%v, %v), want (%v, true)", until, paused, want)
	}

	clk.Advance(50 * time.Second)
	if _, paused := q.pause(); paused {
		t.Fatal("still paused at until")
	}
	next := quotaTestBegin(t, q)
	rl = q.end(next, http.StatusForbidden, nil, "rate limit")
	want = clk.Now().Add(2 * time.Minute)
	if rl == nil || !rl.Until.Equal(want) {
		t.Fatalf("next end = %v, want until %v", rl, want)
	}
}

// TestQuotaSuccessAfterPauseResetsBackoff checks that a success from a request issued after the pause restores the one-minute wait.
func TestQuotaSuccessAfterPauseResetsBackoff(t *testing.T) {
	t.Parallel()

	for _, successStatus := range []int{http.StatusOK, http.StatusNotModified} {
		successStatus := successStatus
		t.Run(strconv.Itoa(successStatus), func(t *testing.T) {
			t.Parallel()

			start := quotaTestStart()
			clk := testclock.New(start)
			q := newQuota(clk)
			first := quotaTestBegin(t, q)
			if rl := q.end(first, http.StatusForbidden, nil, "rate limit"); rl == nil {
				t.Fatal("first limit returned nil")
			}

			clk.Advance(time.Minute)
			succeeded := quotaTestBegin(t, q)
			pending := quotaTestBegin(t, q)
			if rl := q.end(succeeded, successStatus, nil, ""); rl != nil {
				t.Fatalf("success returned %v", rl)
			}
			rl := q.end(pending, http.StatusForbidden, nil, "rate limit")
			want := clk.Now().Add(time.Minute)
			if rl == nil || !rl.Until.Equal(want) {
				t.Fatalf("limit after success = %v, want until %v", rl, want)
			}

			clk.Advance(time.Minute)
			next := quotaTestBegin(t, q)
			rl = q.end(next, http.StatusForbidden, nil, "rate limit")
			want = clk.Now().Add(2 * time.Minute)
			if rl == nil || !rl.Until.Equal(want) {
				t.Fatalf("next limit = %v, want until %v", rl, want)
			}
		})
	}
}

// TestQuotaSuccessfulExhaustion checks that a successful response with zero remaining pauses future requests but is not an error.
func TestQuotaSuccessfulExhaustion(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	for _, status := range []int{http.StatusOK, http.StatusNotModified} {
		status := status
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			clk := testclock.New(start)
			q := newQuota(clk)
			reset := start.Add(5 * time.Minute)
			turn := quotaTestBegin(t, q)
			if rl := q.end(turn, status, quotaTestHeaders(5000, 0, reset), ""); rl != nil {
				t.Fatalf("successful response returned %v", rl)
			}
			if until, paused := q.pause(); !paused || !until.Equal(reset) {
				t.Fatalf("pause() = (%v, %v), want (%v, true)", until, paused, reset)
			}
			if _, err := q.begin(); err == nil {
				t.Fatal("begin succeeded after quota was exhausted")
			}
		})
	}
}

// TestQuotaPastHint checks that a hint no later than now is treated as absent and follows the backoff progression.
func TestQuotaPastHint(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	pastDate := start.Add(-10 * time.Second).Format(http.TimeFormat)
	pastReset := start.Add(-30 * time.Second)
	cases := []struct {
		name   string
		status int
		header http.Header
		msg    string
	}{
		{"retry-after zero", http.StatusTooManyRequests, quotaTestHeader("Retry-After", "0"), ""},
		{"retry-after negative", http.StatusTooManyRequests, quotaTestHeader("Retry-After", "-5"), ""},
		{"retry-after past date", http.StatusTooManyRequests, quotaTestHeader("Retry-After", pastDate), ""},
		{"reset in past", http.StatusForbidden, quotaTestHeaders(5000, 0, pastReset), "API rate limit exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clk := testclock.New(start)
			q := newQuota(clk)
			turn := quotaTestBegin(t, q)
			rl := q.end(turn, tc.status, tc.header, tc.msg)
			want := start.Add(time.Minute)
			if rl == nil || !rl.Until.Equal(want) {
				t.Fatalf("end = %v, want until %v", rl, want)
			}
		})
	}

	t.Run("continues backoff", func(t *testing.T) {
		t.Parallel()

		clk := testclock.New(start)
		q := newQuota(clk)
		turn := quotaTestBegin(t, q)
		rl := q.end(turn, http.StatusTooManyRequests, quotaTestHeader("Retry-After", "0"), "")
		if rl == nil || !rl.Until.Equal(start.Add(time.Minute)) {
			t.Fatalf("first end = %v, want until %v", rl, start.Add(time.Minute))
		}
		clk.Advance(time.Minute)
		turn = quotaTestBegin(t, q)
		rl = q.end(turn, http.StatusTooManyRequests, quotaTestHeader("Retry-After", pastDate), "")
		want := clk.Now().Add(2 * time.Minute)
		if rl == nil || !rl.Until.Equal(want) {
			t.Fatalf("second end = %v, want until %v", rl, want)
		}
	})
}

// TestQuotaLowThreshold checks the exact 20 percent boundary for Low.
func TestQuotaLowThreshold(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	reset := start.Add(time.Hour)
	cases := []struct {
		limit     int64
		remaining int64
		want      bool
	}{
		{100, 20, false},
		{100, 19, true},
		{5000, 1000, false},
		{5000, 999, true},
		{10, 2, false},
		{10, 1, true},
		{101, 20, true},
		{3, 0, true},
	}
	for _, tc := range cases {
		t.Run(strconv.FormatInt(tc.limit, 10)+"/"+strconv.FormatInt(tc.remaining, 10), func(t *testing.T) {
			t.Parallel()

			clk := testclock.New(start)
			q := newQuota(clk)
			turn := quotaTestBegin(t, q)
			if rl := q.end(turn, http.StatusOK, quotaTestHeaders(tc.limit, tc.remaining, reset), ""); rl != nil {
				t.Fatalf("end returned %v", rl)
			}
			until, low := q.low()
			if low != tc.want {
				t.Fatalf("low() = (%v, %v), want low %v", until, low, tc.want)
			}
			if tc.want && !until.Equal(reset) {
				t.Fatalf("low until = %v, want %v", until, reset)
			}
			if !tc.want && !until.IsZero() {
				t.Fatalf("low false until = %v, want zero", until)
			}
		})
	}
}

// TestQuotaLowLifecycle checks that Low follows the latest quota headers and expires at the reset time.
func TestQuotaLowLifecycle(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	clk := testclock.New(start)
	q := newQuota(clk)
	firstReset := start.Add(time.Hour)
	secondReset := start.Add(2 * time.Hour)
	send := func(header http.Header) {
		t.Helper()
		turn := quotaTestBegin(t, q)
		if rl := q.end(turn, http.StatusOK, header, ""); rl != nil {
			t.Fatalf("end returned %v", rl)
		}
	}

	send(quotaTestHeaders(100, 19, firstReset))
	if until, low := q.low(); !low || !until.Equal(firstReset) {
		t.Fatalf("initial low() = (%v, %v), want (%v, true)", until, low, firstReset)
	}

	send(nil)
	if until, low := q.low(); !low || !until.Equal(firstReset) {
		t.Fatalf("low() after no headers = (%v, %v), want (%v, true)", until, low, firstReset)
	}

	send(quotaTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "10"))
	if until, low := q.low(); !low || !until.Equal(firstReset) {
		t.Fatalf("low() after partial headers = (%v, %v), want (%v, true)", until, low, firstReset)
	}

	send(quotaTestHeaders(100, 20, firstReset))
	if until, low := q.low(); low || !until.IsZero() {
		t.Fatalf("low() at 20 percent = (%v, %v), want (zero, false)", until, low)
	}

	send(quotaTestHeaders(100, 19, secondReset))
	clk.Advance(time.Hour)
	if until, low := q.low(); !low || !until.Equal(secondReset) {
		t.Fatalf("low() after first reset = (%v, %v), want (%v, true)", until, low, secondReset)
	}
	clk.Advance(59 * time.Minute)
	if _, low := q.low(); !low {
		t.Fatal("low() false before reset")
	}
	clk.Advance(time.Minute)
	if until, low := q.low(); low || !until.IsZero() {
		t.Fatalf("low() at reset = (%v, %v), want (zero, false)", until, low)
	}
	clk.Advance(time.Second)
	if _, low := q.low(); low {
		t.Fatal("low() true after reset")
	}
}

// TestQuotaClassification checks which responses count as rate limited and how their headers set until.
func TestQuotaClassification(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	reset := start.Add(10 * time.Minute)
	resetValue := strconv.FormatInt(reset.Unix(), 10)
	cases := []struct {
		name    string
		status  int
		header  http.Header
		message string
		want    bool
		until   time.Time
	}{
		{"429 without headers", http.StatusTooManyRequests, nil, "", true, start.Add(time.Minute)},
		{
			"429 ignores reset with remaining quota", http.StatusTooManyRequests,
			quotaTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "100", "X-RateLimit-Reset", resetValue),
			"", true, start.Add(time.Minute),
		},
		{
			"429 remaining zero uses reset", http.StatusTooManyRequests,
			quotaTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", resetValue),
			"", true, reset,
		},
		{
			"403 remaining zero uses reset", http.StatusForbidden,
			quotaTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", resetValue),
			"", true, reset,
		},
		{"403 retry-after", http.StatusForbidden, quotaTestHeader("Retry-After", "45"), "forbidden", true, start.Add(45 * time.Second)},
		{"403 retry-after zero", http.StatusForbidden, quotaTestHeader("Retry-After", "0"), "", true, start.Add(time.Minute)},
		{
			"403 message rate limit", http.StatusForbidden,
			quotaTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "100", "X-RateLimit-Reset", resetValue),
			"You have exceeded a Secondary Rate Limit.", true, start.Add(time.Minute),
		},
		{"403 other forbidden", http.StatusForbidden, nil, "Resource not accessible by integration", false, time.Time{}},
		{"401 unauthorized", http.StatusUnauthorized, nil, "Bad credentials", false, time.Time{}},
		{"404 not found", http.StatusNotFound, nil, "Not Found", false, time.Time{}},
		{"200 ok", http.StatusOK, nil, "", false, time.Time{}},
		{"304 unchanged", http.StatusNotModified, nil, "", false, time.Time{}},
		{"502 unavailable", http.StatusBadGateway, nil, "Bad Gateway", false, time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clk := testclock.New(start)
			q := newQuota(clk)
			turn := quotaTestBegin(t, q)
			rl := q.end(turn, tc.status, tc.header, tc.message)
			if (rl != nil) != tc.want {
				t.Fatalf("end = %v, want rate limited %v", rl, tc.want)
			}
			until, paused := q.pause()
			if paused != tc.want {
				t.Fatalf("pause() = (%v, %v), want paused %v", until, paused, tc.want)
			}
			if tc.want && !until.Equal(tc.until) {
				t.Fatalf("pause until = %v, want %v", until, tc.until)
			}
			if !tc.want && !until.IsZero() {
				t.Fatalf("pause until = %v, want zero", until)
			}
		})
	}
}

// TestQuotaUnauthorizedIgnoresHeaders checks that a 401 never changes pause or Low, whatever rate-limit headers it carries.
func TestQuotaUnauthorizedIgnoresHeaders(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	clk := testclock.New(start)
	q := newQuota(clk)
	firstReset := start.Add(time.Hour)
	secondReset := start.Add(2 * time.Hour)
	send := func(status int, header http.Header, msg string) *RateLimited {
		t.Helper()
		turn := quotaTestBegin(t, q)
		return q.end(turn, status, header, msg)
	}

	if rl := send(http.StatusOK, quotaTestHeaders(100, 50, firstReset), ""); rl != nil {
		t.Fatalf("initial response returned %v", rl)
	}
	if rl := send(http.StatusUnauthorized, quotaTestHeaders(100, 0, secondReset), "Bad credentials"); rl != nil {
		t.Fatalf("401 returned %v", rl)
	}
	if until, paused := q.pause(); paused || !until.IsZero() {
		t.Fatalf("pause after 401 = (%v, %v), want not paused", until, paused)
	}
	if until, low := q.low(); low || !until.IsZero() {
		t.Fatalf("low after 401 = (%v, %v), want false", until, low)
	}
	if rl := send(http.StatusUnauthorized, quotaTestHeader("Retry-After", "600"), "Bad credentials"); rl != nil {
		t.Fatalf("401 retry-after returned %v", rl)
	}
	if _, paused := q.pause(); paused {
		t.Fatal("401 retry-after started a pause")
	}

	if rl := send(http.StatusOK, quotaTestHeaders(100, 19, firstReset), ""); rl != nil {
		t.Fatalf("low response returned %v", rl)
	}
	if until, low := q.low(); !low || !until.Equal(firstReset) {
		t.Fatalf("low before 401 = (%v, %v), want (%v, true)", until, low, firstReset)
	}
	if rl := send(http.StatusUnauthorized, quotaTestHeaders(100, 5000, secondReset), "Bad credentials"); rl != nil {
		t.Fatalf("401 with quota returned %v", rl)
	}
	if until, low := q.low(); !low || !until.Equal(firstReset) {
		t.Fatalf("low after 401 = (%v, %v), want (%v, true)", until, low, firstReset)
	}

	limitedTurn := quotaTestBegin(t, q)
	rl := q.end(limitedTurn, http.StatusForbidden, nil, "rate limit")
	if rl == nil {
		t.Fatal("rate limit returned nil")
	}
	wantPause := start.Add(time.Minute)
	if rl := q.end(limitedTurn, http.StatusUnauthorized, quotaTestHeaders(100, 0, secondReset), "Bad credentials"); rl != nil {
		t.Fatalf("401 during pause returned %v", rl)
	}
	if until, paused := q.pause(); !paused || !until.Equal(wantPause) {
		t.Fatalf("pause after 401 = (%v, %v), want (%v, true)", until, paused, wantPause)
	}
}

// TestQuotaPauseCapAndClockRollback checks that a pause is capped at 65 minutes and that a backward clock releases it for a probe request.
func TestQuotaPauseCapAndClockRollback(t *testing.T) {
	t.Parallel()

	t.Run("cap", func(t *testing.T) {
		t.Parallel()

		start := quotaTestStart()
		clk := testclock.New(start)
		q := newQuota(clk)
		turn := quotaTestBegin(t, q)
		farReset := start.Add(30 * 24 * time.Hour)
		rl := q.end(turn, http.StatusForbidden, quotaTestHeaders(5000, 0, farReset), "API rate limit exceeded")
		want := start.Add(65 * time.Minute)
		if rl == nil || !rl.Until.Equal(want) {
			t.Fatalf("end = %v, want Until %v", rl, want)
		}
		if until, paused := q.pause(); !paused || !until.Equal(want) {
			t.Fatalf("pause() = (%v, %v), want (%v, true)", until, paused, want)
		}

		clk.Advance(65*time.Minute - time.Second)
		if _, paused := q.pause(); !paused {
			t.Fatal("pause ended before 65 minutes")
		}
		if _, err := q.begin(); err == nil {
			t.Fatal("begin succeeded before 65 minutes")
		}
		clk.Advance(time.Second)
		if until, paused := q.pause(); paused || !until.IsZero() {
			t.Fatalf("pause at 65 minutes = (%v, %v), want not paused", until, paused)
		}
		probe := quotaTestBegin(t, q)
		if rl := q.end(probe, http.StatusOK, nil, ""); rl != nil {
			t.Fatalf("probe success returned %v", rl)
		}
	})

	t.Run("clock rollback", func(t *testing.T) {
		t.Parallel()

		start := quotaTestStart()
		base := testclock.New(start)
		clk := &quotaTestOffsetClock{base: base}
		q := newQuota(clk)
		turn := quotaTestBegin(t, q)
		rl := q.end(turn, http.StatusTooManyRequests, quotaTestHeader("Retry-After", "600"), "secondary rate limit")
		want := start.Add(10 * time.Minute)
		if rl == nil || !rl.Until.Equal(want) {
			t.Fatalf("end = %v, want Until %v", rl, want)
		}

		clk.add(-30 * time.Minute)
		if until, paused := q.pause(); paused || !until.IsZero() {
			t.Fatalf("pause after clock rollback = (%v, %v), want not paused", until, paused)
		}
		probe, err := q.begin()
		if err != nil {
			t.Fatalf("begin after clock rollback: %v", err)
		}
		if rl := q.end(probe, http.StatusOK, nil, ""); rl != nil {
			t.Fatalf("probe success returned %v", rl)
		}
		clk.add(35 * time.Minute)
		if until, paused := q.pause(); paused || !until.IsZero() {
			t.Fatalf("pause after probe success = (%v, %v), want not paused", until, paused)
		}
	})
}

type quotaTestOffsetClock struct {
	base   *testclock.Clock
	mu     sync.Mutex
	offset time.Duration
}

func (c *quotaTestOffsetClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base.Now().Add(c.offset)
}

func (c *quotaTestOffsetClock) After(d time.Duration) <-chan time.Time {
	return c.base.After(d)
}

func (c *quotaTestOffsetClock) add(d time.Duration) {
	c.mu.Lock()
	c.offset += d
	c.mu.Unlock()
}

// TestQuotaPauseError checks the RateLimited error from begin and its local recovery time text.
func TestQuotaPauseError(t *testing.T) {
	t.Parallel()

	start := quotaTestStart()
	clk := testclock.New(start)
	q := newQuota(clk)
	turn := quotaTestBegin(t, q)
	const message = "You have exceeded a secondary rate limit."
	rl := q.end(turn, http.StatusTooManyRequests, quotaTestHeader("Retry-After", "120"), message)
	if rl == nil {
		t.Fatal("end returned nil, want *RateLimited")
	}
	want := start.Add(2 * time.Minute)
	if !rl.Until.Equal(want) {
		t.Fatalf("RateLimited.Until = %v, want %v", rl.Until, want)
	}
	wantTime := clock.Local(want).Format(time.RFC3339)
	if text := rl.Error(); !strings.Contains(text, "rate limit") || !strings.Contains(text, wantTime) ||
		!strings.Contains(text, "429") || !strings.Contains(text, message) {
		t.Fatalf("Error() = %q, want English rate limit text with 429, %s and %s", text, message, wantTime)
	}

	clk.Advance(90 * time.Second)
	until, paused := q.pause()
	if !paused || !until.Equal(want) {
		t.Fatalf("pause() = (%v, %v), want (%v, true)", until, paused, want)
	}
	_, err := q.begin()
	if err == nil {
		t.Fatal("begin succeeded while paused")
	}
	var got *RateLimited
	if !errors.As(err, &got) {
		t.Fatalf("begin error = %T %v, want *RateLimited", err, err)
	}
	if !got.Until.Equal(want) {
		t.Fatalf("begin RateLimited.Until = %v, want %v", got.Until, want)
	}
	if text := err.Error(); !strings.Contains(text, "rate limit") || !strings.Contains(text, wantTime) {
		t.Fatalf("begin error = %q, want English rate limit text with %s", text, wantTime)
	}

	clk.Advance(30 * time.Second)
	if until, paused := q.pause(); paused || !until.IsZero() {
		t.Fatalf("pause() at until = (%v, %v), want (zero, false)", until, paused)
	}
	next, err := q.begin()
	if err != nil {
		t.Fatalf("begin after pause: %v", err)
	}
	if next != turn+1 {
		t.Fatalf("turn after pause = %d, want %d", next, turn+1)
	}
}

// TestQuotaConcurrentAccess checks that begin, end, pause and low are safe for concurrent use.
func TestQuotaConcurrentAccess(t *testing.T) {
	t.Parallel()

	clk := testclock.New(quotaTestStart())
	q := newQuota(clk)
	const goroutines = 8
	const rounds = 20
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < rounds; j++ {
				if turn, err := q.begin(); err == nil {
					q.end(turn, http.StatusTooManyRequests, nil, "rate limit")
				}
				q.pause()
				q.low()
			}
		}()
	}
	wg.Wait()
	if _, paused := q.pause(); !paused {
		t.Fatal("pause() = false after concurrent rate limits")
	}
}
