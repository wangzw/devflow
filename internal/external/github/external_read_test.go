package github

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func externalTestHeaders(limit, remaining int64, reset time.Time) http.Header {
	h := make(http.Header)
	h.Set("X-RateLimit-Limit", strconv.FormatInt(limit, 10))
	h.Set("X-RateLimit-Remaining", strconv.FormatInt(remaining, 10))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	return h
}

func externalTestHeader(kv ...string) http.Header {
	h := make(http.Header)
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func externalTestBegin(t *testing.T, g *admission) int {
	t.Helper()
	turn, err := g.beginExternal()
	if err != nil {
		t.Fatalf("beginExternal: %v", err)
	}
	return turn
}

func newExternalTestGate() (*admission, *fakeClock) {
	clk := newFakeClock()
	after := newFakeAfter()
	return newAdmissionPolicy(ExternalReadPolicy(), clk.Now, after.After), clk
}

func TestQuotaRetryAfter(t *testing.T) {
	t.Parallel()

	start := newFakeClock().Now()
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
			header: externalTestHeader(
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
			header: externalTestHeader(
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
			header: externalTestHeader("Retry-After", start.UTC().Add(90*time.Second).Format(http.TimeFormat)),
			want:   90 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g, clk := newExternalTestGate()
			turn := externalTestBegin(t, g)
			rl := g.observeExternalResponse(turn, tc.status, tc.header, "rate limit")
			if rl == nil {
				t.Fatal("observeExternalResponse returned nil, want rate limit")
			}
			want := start.Add(tc.want)
			if !rl.until.Equal(want) {
				t.Fatalf("rate limit until = %v, want %v", rl.until, want)
			}
			until, paused := g.externalPause()
			if !paused || !until.Equal(want) {
				t.Fatalf("externalPause() = (%v, %v), want (%v, true)", until, paused, want)
			}
			if clk.Now() != start {
				t.Fatalf("clock moved to %v, want %v", clk.Now(), start)
			}
		})
	}
}

func TestQuotaResetTime(t *testing.T) {
	t.Parallel()

	start := newFakeClock().Now()
	reset := start.Add(5 * time.Minute)
	resetHeader := externalTestHeaders(5000, 0, reset)
	positiveRemaining := externalTestHeaders(5000, 100, reset)
	cases := []struct {
		name   string
		status int
		header http.Header
		msg    string
		want   time.Time
	}{
		{"403 remaining zero", http.StatusForbidden, resetHeader, "API rate limit exceeded", reset},
		{"429 remaining zero", http.StatusTooManyRequests, resetHeader, "", reset},
		{"403 remaining zero without reset", http.StatusForbidden, externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "0"), "API rate limit exceeded", start.Add(time.Minute)},
		{"429 with remaining ignores reset", http.StatusTooManyRequests, positiveRemaining, "", start.Add(time.Minute)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g, _ := newExternalTestGate()
			turn := externalTestBegin(t, g)
			rl := g.observeExternalResponse(turn, tc.status, tc.header, tc.msg)
			if rl == nil {
				t.Fatal("observeExternalResponse returned nil, want rate limit")
			}
			if !rl.until.Equal(tc.want) {
				t.Fatalf("rate limit until = %v, want %v", rl.until, tc.want)
			}
		})
	}
}

func TestQuotaNoTimeHintDoubles(t *testing.T) {
	t.Parallel()

	g, clk := newExternalTestGate()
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
		turn, err := g.beginExternal()
		if err != nil {
			t.Fatalf("round %d beginExternal: %v", i, err)
		}
		rl := g.observeExternalResponse(turn, http.StatusForbidden, nil, msg)
		if rl == nil {
			t.Fatalf("round %d: observeExternalResponse returned nil", i)
		}
		want := clk.Now().Add(wait)
		if !rl.until.Equal(want) {
			t.Fatalf("round %d until = %v, want %v", i, rl.until, want)
		}
		if until, paused := g.externalPause(); !paused || !until.Equal(want) {
			t.Fatalf("round %d externalPause() = (%v, %v), want (%v, true)", i, until, paused, want)
		}
		clk.Advance(wait - time.Second)
		if _, paused := g.externalPause(); !paused {
			t.Fatalf("round %d pause ended before %v", i, want)
		}
		if _, err := g.beginExternal(); err == nil {
			t.Fatalf("round %d beginExternal succeeded while paused", i)
		}
		clk.Advance(time.Second)
		if _, paused := g.externalPause(); paused {
			t.Fatalf("round %d still paused at %v", i, want)
		}
	}

	turn := externalTestBegin(t, g)
	if rl := g.observeExternalResponse(turn, http.StatusOK, nil, ""); rl != nil {
		t.Fatalf("successful response returned %v", rl)
	}
	turn = externalTestBegin(t, g)
	rl := g.observeExternalResponse(turn, http.StatusForbidden, nil, msg)
	want := clk.Now().Add(time.Minute)
	if rl == nil || !rl.until.Equal(want) {
		t.Fatalf("after success until = %v, want %v", rl, want)
	}

	clk.Advance(time.Minute)
	turn = externalTestBegin(t, g)
	rl = g.observeExternalResponse(turn, http.StatusForbidden, nil, msg)
	want = clk.Now().Add(2 * time.Minute)
	if rl == nil || !rl.until.Equal(want) {
		t.Fatalf("second limit after success until = %v, want %v", rl, want)
	}
}

func TestQuotaConcurrentRateLimits(t *testing.T) {
	t.Parallel()

	t.Run("untimed", func(t *testing.T) {
		t.Parallel()

		g, clk := newExternalTestGate()
		start := clk.Now()
		first, err := g.beginExternal()
		if err != nil {
			t.Fatalf("first beginExternal: %v", err)
		}
		second, err := g.beginExternal()
		if err != nil {
			t.Fatalf("second beginExternal: %v", err)
		}
		if first != second {
			t.Fatalf("turns = %d and %d, want equal", first, second)
		}
		rl := g.observeExternalResponse(first, http.StatusForbidden, nil, "rate limit")
		if rl == nil || !rl.until.Equal(start.Add(time.Minute)) {
			t.Fatalf("first end = %v, want until %v", rl, start.Add(time.Minute))
		}

		clk.Advance(30 * time.Second)
		rl = g.observeExternalResponse(second, http.StatusForbidden, nil, "rate limit")
		want := start.Add(90 * time.Second)
		if rl == nil || !rl.until.Equal(want) {
			t.Fatalf("second end = %v, want until %v", rl, want)
		}
		if until, paused := g.externalPause(); !paused || !until.Equal(want) {
			t.Fatalf("externalPause() = (%v, %v), want (%v, true)", until, paused, want)
		}

		clk.Advance(60 * time.Second)
		if _, paused := g.externalPause(); paused {
			t.Fatal("still paused at second until")
		}
		next := externalTestBegin(t, g)
		rl = g.observeExternalResponse(next, http.StatusForbidden, nil, "rate limit")
		want = clk.Now().Add(2 * time.Minute)
		if rl == nil || !rl.until.Equal(want) {
			t.Fatalf("next end = %v, want until %v", rl, want)
		}
	})

	t.Run("explicit latest", func(t *testing.T) {
		t.Parallel()

		g, clk := newExternalTestGate()
		start := clk.Now()
		first := externalTestBegin(t, g)
		second := externalTestBegin(t, g)
		third := externalTestBegin(t, g)

		rl := g.observeExternalResponse(first, http.StatusTooManyRequests, externalTestHeader("Retry-After", "60"), "")
		if rl == nil || !rl.until.Equal(start.Add(time.Minute)) {
			t.Fatalf("first end = %v, want until %v", rl, start.Add(time.Minute))
		}
		clk.Advance(10 * time.Second)
		rl = g.observeExternalResponse(second, http.StatusTooManyRequests, externalTestHeader("Retry-After", "180"), "")
		want := start.Add(190 * time.Second)
		if rl == nil || !rl.until.Equal(want) {
			t.Fatalf("second end = %v, want until %v", rl, want)
		}
		clk.Advance(10 * time.Second)
		rl = g.observeExternalResponse(third, http.StatusTooManyRequests, externalTestHeader("Retry-After", "30"), "")
		if rl == nil || !rl.until.Equal(want) {
			t.Fatalf("third end = %v, want until %v", rl, want)
		}
		if until, paused := g.externalPause(); !paused || !until.Equal(want) {
			t.Fatalf("externalPause() = (%v, %v), want (%v, true)", until, paused, want)
		}
	})
}

func TestQuotaLateSuccessKeepsPause(t *testing.T) {
	t.Parallel()

	g, clk := newExternalTestGate()
	start := clk.Now()
	limited := externalTestBegin(t, g)
	late := externalTestBegin(t, g)

	rl := g.observeExternalResponse(limited, http.StatusForbidden, nil, "rate limit")
	if rl == nil || !rl.until.Equal(start.Add(time.Minute)) {
		t.Fatalf("limited end = %v, want until %v", rl, start.Add(time.Minute))
	}
	clk.Advance(10 * time.Second)
	if lateRL := g.observeExternalResponse(late, http.StatusOK, nil, ""); lateRL != nil {
		t.Fatalf("late success returned %v", lateRL)
	}
	want := start.Add(time.Minute)
	if until, paused := g.externalPause(); !paused || !until.Equal(want) {
		t.Fatalf("externalPause() = (%v, %v), want (%v, true)", until, paused, want)
	}

	clk.Advance(50 * time.Second)
	if _, paused := g.externalPause(); paused {
		t.Fatal("still paused at until")
	}
	next := externalTestBegin(t, g)
	rl = g.observeExternalResponse(next, http.StatusForbidden, nil, "rate limit")
	want = clk.Now().Add(2 * time.Minute)
	if rl == nil || !rl.until.Equal(want) {
		t.Fatalf("next end = %v, want until %v", rl, want)
	}
}

func TestQuotaSuccessAfterPauseResetsBackoff(t *testing.T) {
	t.Parallel()

	for _, successStatus := range []int{http.StatusOK, http.StatusNotModified} {
		successStatus := successStatus
		t.Run(strconv.Itoa(successStatus), func(t *testing.T) {
			t.Parallel()

			g, clk := newExternalTestGate()
			first := externalTestBegin(t, g)
			if rl := g.observeExternalResponse(first, http.StatusForbidden, nil, "rate limit"); rl == nil {
				t.Fatal("first limit returned nil")
			}

			clk.Advance(time.Minute)
			succeeded := externalTestBegin(t, g)
			pending := externalTestBegin(t, g)
			if rl := g.observeExternalResponse(succeeded, successStatus, nil, ""); rl != nil {
				t.Fatalf("success returned %v", rl)
			}
			rl := g.observeExternalResponse(pending, http.StatusForbidden, nil, "rate limit")
			want := clk.Now().Add(time.Minute)
			if rl == nil || !rl.until.Equal(want) {
				t.Fatalf("limit after success = %v, want until %v", rl, want)
			}

			clk.Advance(time.Minute)
			next := externalTestBegin(t, g)
			rl = g.observeExternalResponse(next, http.StatusForbidden, nil, "rate limit")
			want = clk.Now().Add(2 * time.Minute)
			if rl == nil || !rl.until.Equal(want) {
				t.Fatalf("next limit = %v, want until %v", rl, want)
			}
		})
	}
}

func TestQuotaSuccessfulExhaustion(t *testing.T) {
	t.Parallel()

	start := newFakeClock().Now()
	for _, status := range []int{http.StatusOK, http.StatusNotModified} {
		status := status
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			g, _ := newExternalTestGate()
			reset := start.Add(5 * time.Minute)
			turn := externalTestBegin(t, g)
			if rl := g.observeExternalResponse(turn, status, externalTestHeaders(5000, 0, reset), ""); rl != nil {
				t.Fatalf("successful response returned %v", rl)
			}
			if until, paused := g.externalPause(); !paused || !until.Equal(reset) {
				t.Fatalf("externalPause() = (%v, %v), want (%v, true)", until, paused, reset)
			}
			if _, err := g.beginExternal(); err == nil {
				t.Fatal("beginExternal succeeded after quota was exhausted")
			}
		})
	}
}

func TestQuotaPastHint(t *testing.T) {
	t.Parallel()

	start := newFakeClock().Now()
	pastDate := start.UTC().Add(-10 * time.Second).Format(http.TimeFormat)
	pastReset := start.Add(-30 * time.Second)
	cases := []struct {
		name   string
		status int
		header http.Header
		msg    string
	}{
		{"retry-after zero", http.StatusTooManyRequests, externalTestHeader("Retry-After", "0"), ""},
		{"retry-after negative", http.StatusTooManyRequests, externalTestHeader("Retry-After", "-5"), ""},
		{"retry-after past date", http.StatusTooManyRequests, externalTestHeader("Retry-After", pastDate), ""},
		{"reset in past", http.StatusForbidden, externalTestHeaders(5000, 0, pastReset), "API rate limit exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g, _ := newExternalTestGate()
			turn := externalTestBegin(t, g)
			rl := g.observeExternalResponse(turn, tc.status, tc.header, tc.msg)
			want := start.Add(time.Minute)
			if rl == nil || !rl.until.Equal(want) {
				t.Fatalf("observeExternalResponse = %v, want until %v", rl, want)
			}
		})
	}

	t.Run("continues backoff", func(t *testing.T) {
		t.Parallel()

		g, clk := newExternalTestGate()
		turn := externalTestBegin(t, g)
		rl := g.observeExternalResponse(turn, http.StatusTooManyRequests, externalTestHeader("Retry-After", "0"), "")
		if rl == nil || !rl.until.Equal(start.Add(time.Minute)) {
			t.Fatalf("first end = %v, want until %v", rl, start.Add(time.Minute))
		}
		clk.Advance(time.Minute)
		turn = externalTestBegin(t, g)
		rl = g.observeExternalResponse(turn, http.StatusTooManyRequests, externalTestHeader("Retry-After", pastDate), "")
		want := clk.Now().Add(2 * time.Minute)
		if rl == nil || !rl.until.Equal(want) {
			t.Fatalf("second end = %v, want until %v", rl, want)
		}
	})
}

func TestQuotaLowThreshold(t *testing.T) {
	t.Parallel()

	start := newFakeClock().Now()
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

			g, _ := newExternalTestGate()
			turn := externalTestBegin(t, g)
			if rl := g.observeExternalResponse(turn, http.StatusOK, externalTestHeaders(tc.limit, tc.remaining, reset), ""); rl != nil {
				t.Fatalf("observeExternalResponse returned %v", rl)
			}
			until, low := g.externalLow()
			if low != tc.want {
				t.Fatalf("externalLow() = (%v, %v), want low %v", until, low, tc.want)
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

func TestQuotaLowLifecycle(t *testing.T) {
	t.Parallel()

	g, clk := newExternalTestGate()
	start := clk.Now()
	firstReset := start.Add(time.Hour)
	secondReset := start.Add(2 * time.Hour)
	send := func(header http.Header) {
		t.Helper()
		turn := externalTestBegin(t, g)
		if rl := g.observeExternalResponse(turn, http.StatusOK, header, ""); rl != nil {
			t.Fatalf("observeExternalResponse returned %v", rl)
		}
	}

	send(externalTestHeaders(100, 19, firstReset))
	if until, low := g.externalLow(); !low || !until.Equal(firstReset) {
		t.Fatalf("initial externalLow() = (%v, %v), want (%v, true)", until, low, firstReset)
	}

	send(nil)
	if until, low := g.externalLow(); !low || !until.Equal(firstReset) {
		t.Fatalf("externalLow() after no headers = (%v, %v), want (%v, true)", until, low, firstReset)
	}

	send(externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "10"))
	if until, low := g.externalLow(); !low || !until.Equal(firstReset) {
		t.Fatalf("externalLow() after partial headers = (%v, %v), want (%v, true)", until, low, firstReset)
	}

	send(externalTestHeaders(100, 20, firstReset))
	if until, low := g.externalLow(); low || !until.IsZero() {
		t.Fatalf("externalLow() at 20 percent = (%v, %v), want (zero, false)", until, low)
	}

	send(externalTestHeaders(100, 19, secondReset))
	clk.Advance(time.Hour)
	if until, low := g.externalLow(); !low || !until.Equal(secondReset) {
		t.Fatalf("externalLow() after first reset = (%v, %v), want (%v, true)", until, low, secondReset)
	}
	clk.Advance(59 * time.Minute)
	if _, low := g.externalLow(); !low {
		t.Fatal("externalLow() false before reset")
	}
	clk.Advance(time.Minute)
	if until, low := g.externalLow(); low || !until.IsZero() {
		t.Fatalf("externalLow() at reset = (%v, %v), want (zero, false)", until, low)
	}
	clk.Advance(time.Second)
	if _, low := g.externalLow(); low {
		t.Fatal("externalLow() true after reset")
	}
}

func TestQuotaLowClockRollback(t *testing.T) {
	t.Parallel()

	g, clk := newExternalTestGate()
	start := clk.Now()
	reset := start.Add(time.Hour)
	turn := externalTestBegin(t, g)
	if rl := g.observeExternalResponse(turn, http.StatusOK, externalTestHeaders(100, 19, reset), ""); rl != nil {
		t.Fatalf("observeExternalResponse returned %v", rl)
	}
	if until, low := g.externalLow(); !low || !until.Equal(reset) {
		t.Fatalf("externalLow() = (%v, %v), want (%v, true)", until, low, reset)
	}
	clk.Advance(-30 * time.Minute)
	if until, low := g.externalLow(); low || !until.IsZero() {
		t.Fatalf("externalLow() after clock rollback = (%v, %v), want (zero, false)", until, low)
	}
}

func TestQuotaClassification(t *testing.T) {
	t.Parallel()

	start := newFakeClock().Now()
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
			externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "100", "X-RateLimit-Reset", resetValue),
			"", true, start.Add(time.Minute),
		},
		{
			"429 remaining zero uses reset", http.StatusTooManyRequests,
			externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", resetValue),
			"", true, reset,
		},
		{
			"403 remaining zero uses reset", http.StatusForbidden,
			externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", resetValue),
			"", true, reset,
		},
		{"403 retry-after", http.StatusForbidden, externalTestHeader("Retry-After", "45"), "forbidden", true, start.Add(45 * time.Second)},
		{"403 retry-after zero", http.StatusForbidden, externalTestHeader("Retry-After", "0"), "", true, start.Add(time.Minute)},
		{
			"403 message rate limit", http.StatusForbidden,
			externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "100", "X-RateLimit-Reset", resetValue),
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

			g, _ := newExternalTestGate()
			turn := externalTestBegin(t, g)
			rl := g.observeExternalResponse(turn, tc.status, tc.header, tc.message)
			if (rl != nil) != tc.want {
				t.Fatalf("observeExternalResponse = %v, want rate limited %v", rl, tc.want)
			}
			until, paused := g.externalPause()
			if paused != tc.want {
				t.Fatalf("externalPause() = (%v, %v), want paused %v", until, paused, tc.want)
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

func TestQuotaUnauthorizedIgnoresHeaders(t *testing.T) {
	t.Parallel()

	g, clk := newExternalTestGate()
	start := clk.Now()
	firstReset := start.Add(time.Hour)
	secondReset := start.Add(2 * time.Hour)
	send := func(status int, header http.Header, msg string) *externalRateLimit {
		t.Helper()
		turn := externalTestBegin(t, g)
		return g.observeExternalResponse(turn, status, header, msg)
	}

	if rl := send(http.StatusOK, externalTestHeaders(100, 50, firstReset), ""); rl != nil {
		t.Fatalf("initial response returned %v", rl)
	}
	if rl := send(http.StatusUnauthorized, externalTestHeaders(100, 0, secondReset), "Bad credentials"); rl != nil {
		t.Fatalf("401 returned %v", rl)
	}
	if until, paused := g.externalPause(); paused || !until.IsZero() {
		t.Fatalf("pause after 401 = (%v, %v), want not paused", until, paused)
	}
	if until, low := g.externalLow(); low || !until.IsZero() {
		t.Fatalf("low after 401 = (%v, %v), want false", until, low)
	}
	if rl := send(http.StatusUnauthorized, externalTestHeader("Retry-After", "600"), "Bad credentials"); rl != nil {
		t.Fatalf("401 retry-after returned %v", rl)
	}
	if _, paused := g.externalPause(); paused {
		t.Fatal("401 retry-after started a pause")
	}

	if rl := send(http.StatusOK, externalTestHeaders(100, 19, firstReset), ""); rl != nil {
		t.Fatalf("low response returned %v", rl)
	}
	if until, low := g.externalLow(); !low || !until.Equal(firstReset) {
		t.Fatalf("low before 401 = (%v, %v), want (%v, true)", until, low, firstReset)
	}
	if rl := send(http.StatusUnauthorized, externalTestHeaders(100, 5000, secondReset), "Bad credentials"); rl != nil {
		t.Fatalf("401 with quota returned %v", rl)
	}
	if until, low := g.externalLow(); !low || !until.Equal(firstReset) {
		t.Fatalf("low after 401 = (%v, %v), want (%v, true)", until, low, firstReset)
	}

	limitedTurn := externalTestBegin(t, g)
	rl := g.observeExternalResponse(limitedTurn, http.StatusForbidden, nil, "rate limit")
	if rl == nil {
		t.Fatal("rate limit returned nil")
	}
	wantPause := start.Add(time.Minute)
	if rl = g.observeExternalResponse(limitedTurn, http.StatusUnauthorized, externalTestHeaders(100, 0, secondReset), "Bad credentials"); rl != nil {
		t.Fatalf("401 during pause returned %v", rl)
	}
	if until, paused := g.externalPause(); !paused || !until.Equal(wantPause) {
		t.Fatalf("pause after 401 = (%v, %v), want (%v, true)", until, paused, wantPause)
	}
}

func TestQuotaPauseCapAndClockRollback(t *testing.T) {
	t.Parallel()

	t.Run("cap", func(t *testing.T) {
		t.Parallel()

		g, clk := newExternalTestGate()
		start := clk.Now()
		turn := externalTestBegin(t, g)
		farReset := start.Add(30 * 24 * time.Hour)
		rl := g.observeExternalResponse(turn, http.StatusForbidden, externalTestHeaders(5000, 0, farReset), "API rate limit exceeded")
		want := start.Add(65 * time.Minute)
		if rl == nil || !rl.until.Equal(want) {
			t.Fatalf("observeExternalResponse = %v, want until %v", rl, want)
		}
		if until, paused := g.externalPause(); !paused || !until.Equal(want) {
			t.Fatalf("externalPause() = (%v, %v), want (%v, true)", until, paused, want)
		}

		clk.Advance(65*time.Minute - time.Second)
		if _, paused := g.externalPause(); !paused {
			t.Fatal("pause ended before 65 minutes")
		}
		if _, err := g.beginExternal(); err == nil {
			t.Fatal("beginExternal succeeded before 65 minutes")
		}
		clk.Advance(time.Second)
		if until, paused := g.externalPause(); paused || !until.IsZero() {
			t.Fatalf("pause at 65 minutes = (%v, %v), want not paused", until, paused)
		}
		probe := externalTestBegin(t, g)
		if probe != turn+1 {
			t.Fatalf("probe turn = %d, want %d", probe, turn+1)
		}
		if rl := g.observeExternalResponse(probe, http.StatusOK, nil, ""); rl != nil {
			t.Fatalf("probe success returned %v", rl)
		}
	})

	t.Run("clock rollback", func(t *testing.T) {
		t.Parallel()

		g, clk := newExternalTestGate()
		start := clk.Now()
		turn := externalTestBegin(t, g)
		rl := g.observeExternalResponse(turn, http.StatusTooManyRequests, externalTestHeader("Retry-After", "600"), "secondary rate limit")
		want := start.Add(10 * time.Minute)
		if rl == nil || !rl.until.Equal(want) {
			t.Fatalf("observeExternalResponse = %v, want until %v", rl, want)
		}

		clk.Advance(-30 * time.Minute)
		if until, paused := g.externalPause(); paused || !until.IsZero() {
			t.Fatalf("pause after clock rollback = (%v, %v), want not paused", until, paused)
		}
		probe, err := g.beginExternal()
		if err != nil {
			t.Fatalf("beginExternal after clock rollback: %v", err)
		}
		if rl := g.observeExternalResponse(probe, http.StatusOK, nil, ""); rl != nil {
			t.Fatalf("probe success returned %v", rl)
		}
		clk.Advance(35 * time.Minute)
		if until, paused := g.externalPause(); paused || !until.IsZero() {
			t.Fatalf("pause after probe success = (%v, %v), want not paused", until, paused)
		}
	})
}

func TestQuotaPauseError(t *testing.T) {
	t.Parallel()

	g, clk := newExternalTestGate()
	start := clk.Now()
	turn := externalTestBegin(t, g)
	const message = "You have exceeded a secondary rate limit."
	rl := g.observeExternalResponse(turn, http.StatusTooManyRequests, externalTestHeader("Retry-After", "120"), message)
	if rl == nil {
		t.Fatal("observeExternalResponse returned nil, want rate limit")
	}
	want := start.Add(2 * time.Minute)
	if !rl.until.Equal(want) {
		t.Fatalf("rate limit until = %v, want %v", rl.until, want)
	}
	wantTime := want.In(time.Local).Format(time.RFC3339)
	if text := rl.Error(); !strings.Contains(text, "rate limit") || !strings.Contains(text, wantTime) ||
		!strings.Contains(text, "429") || !strings.Contains(text, message) {
		t.Fatalf("Error() = %q, want English rate limit text with 429, %s and %s", text, message, wantTime)
	}

	clk.Advance(90 * time.Second)
	until, paused := g.externalPause()
	if !paused || !until.Equal(want) {
		t.Fatalf("externalPause() = (%v, %v), want (%v, true)", until, paused, want)
	}
	_, err := g.beginExternal()
	if err == nil {
		t.Fatal("beginExternal succeeded while paused")
	}
	var got *externalRateLimit
	if !errors.As(err, &got) {
		t.Fatalf("beginExternal error = %T %v, want *externalRateLimit", err, err)
	}
	if !got.until.Equal(want) {
		t.Fatalf("beginExternal rate limit until = %v, want %v", got.until, want)
	}
	if text := err.Error(); !strings.Contains(text, "rate limit") || !strings.Contains(text, wantTime) {
		t.Fatalf("beginExternal error = %q, want English rate limit text with %s", text, wantTime)
	}

	clk.Advance(30 * time.Second)
	if until, paused := g.externalPause(); paused || !until.IsZero() {
		t.Fatalf("externalPause() at until = (%v, %v), want (zero, false)", until, paused)
	}
	next, err := g.beginExternal()
	if err != nil {
		t.Fatalf("beginExternal after pause: %v", err)
	}
	if next != turn+1 {
		t.Fatalf("turn after pause = %d, want %d", next, turn+1)
	}
}

func TestQuotaConcurrentAccess(t *testing.T) {
	t.Parallel()

	g, _ := newExternalTestGate()
	const goroutines = 8
	const rounds = 20
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < rounds; j++ {
				if turn, err := g.beginExternal(); err == nil {
					g.observeExternalResponse(turn, http.StatusTooManyRequests, nil, "rate limit")
				}
				g.externalPause()
				g.externalLow()
			}
		}()
	}
	wg.Wait()
	if _, paused := g.externalPause(); !paused {
		t.Fatal("externalPause() = false after concurrent rate limits")
	}
}

func TestExternalReadUnauthorizedBlocksAndCredentialReset(t *testing.T) {
	t.Parallel()

	g, clk := newExternalTestGate()
	start := clk.Now()
	reset := start.Add(time.Hour)
	turn := externalTestBegin(t, g)
	if rl := g.observeExternalResponse(turn, http.StatusUnauthorized, externalTestHeaders(60, 0, reset), "Bad credentials"); rl != nil {
		t.Fatalf("401 response returned %v", rl)
	}
	if until, paused := g.externalPause(); paused || !until.IsZero() {
		t.Fatalf("externalPause() after 401 = (%v, %v), want not paused", until, paused)
	}
	if until, low := g.externalLow(); low || !until.IsZero() {
		t.Fatalf("externalLow() after 401 = (%v, %v), want false", until, low)
	}

	g.observeCredentialStatus("old-token", http.StatusUnauthorized, 0)
	if probe, blocked := g.credentialProbe("old-token"); probe != 0 || !blocked {
		t.Fatalf("credentialProbe(old-token) = (%d, %v), want (0, true)", probe, blocked)
	}
	if probe, blocked := g.credentialProbe("other-token"); probe != 0 || blocked {
		t.Fatalf("credentialProbe(other-token) = (%d, %v), want (0, false)", probe, blocked)
	}
	if probe, blocked := g.credentialProbe("old-token"); probe != 0 || !blocked {
		t.Fatalf("same-token credentialProbe = (%d, %v), want (0, true)", probe, blocked)
	}

	limited := g.observeExternalResponse(turn, http.StatusForbidden, externalTestHeaders(100, 19, reset), "API rate limit exceeded")
	if limited == nil {
		t.Fatal("limited response returned nil")
	}
	if _, paused := g.externalPause(); !paused {
		t.Fatal("externalPause() = false, want paused")
	}
	if _, low := g.externalLow(); !low {
		t.Fatal("externalLow() = false, want low")
	}

	g.resetCredentialState()
	if until, paused := g.externalPause(); paused || !until.IsZero() {
		t.Fatalf("externalPause() after credential reset = (%v, %v), want not paused", until, paused)
	}
	if until, low := g.externalLow(); low || !until.IsZero() {
		t.Fatalf("externalLow() after credential reset = (%v, %v), want false", until, low)
	}
	if probe, blocked := g.credentialProbe("old-token"); probe != 0 || blocked {
		t.Fatalf("credentialProbe(old-token) after reset = (%d, %v), want (0, false)", probe, blocked)
	}
	if probe, blocked := g.credentialProbe("new-token"); probe != 0 || blocked {
		t.Fatalf("credentialProbe(new-token) = (%d, %v), want (0, false)", probe, blocked)
	}
}

func TestExternalReadUnauthorizedProbeAfterTenMinutes(t *testing.T) {
	t.Parallel()

	g, clk := newExternalTestGate()
	const token = "rejected-token"
	g.observeCredentialStatus(token, http.StatusUnauthorized, 0)

	if probe, blocked := g.credentialProbe(token); probe != 0 || !blocked {
		t.Fatalf("initial credentialProbe = (%d, %v), want (0, true)", probe, blocked)
	}
	clk.Advance(9 * time.Minute)
	if probe, blocked := g.credentialProbe(token); probe != 0 || !blocked {
		t.Fatalf("credentialProbe at 9 minutes = (%d, %v), want (0, true)", probe, blocked)
	}
	clk.Advance(59 * time.Second)
	if probe, blocked := g.credentialProbe(token); probe != 0 || !blocked {
		t.Fatalf("credentialProbe at 9m59s = (%d, %v), want (0, true)", probe, blocked)
	}
	clk.Advance(time.Second)
	probe, blocked := g.credentialProbe(token)
	if probe == 0 || blocked {
		t.Fatalf("credentialProbe at 10 minutes = (%d, %v), want probe", probe, blocked)
	}
	g.observeCredentialStatus(token, http.StatusUnauthorized, probe)
	if next, isBlocked := g.credentialProbe(token); next != 0 || !isBlocked {
		t.Fatalf("credentialProbe after rejected probe = (%d, %v), want (0, true)", next, isBlocked)
	}

	clk.Advance(10 * time.Minute)
	probe, blocked = g.credentialProbe(token)
	if probe == 0 || blocked {
		t.Fatalf("second credentialProbe = (%d, %v), want probe", probe, blocked)
	}
	g.observeCredentialStatus(token, http.StatusOK, probe)
	if next, isBlocked := g.credentialProbe(token); next != 0 || isBlocked {
		t.Fatalf("credentialProbe after accepted probe = (%d, %v), want (0, false)", next, isBlocked)
	}
}

func TestExternalReadUnauthorizedConcurrentProbeSendsOne(t *testing.T) {
	t.Parallel()

	const (
		workers = 20
		token   = "rejected-token"
	)
	g, clk := newExternalTestGate()
	g.observeCredentialStatus(token, http.StatusUnauthorized, 0)
	clk.Advance(10 * time.Minute)

	type result struct {
		probe   uint64
		blocked bool
	}
	results := make(chan result, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			probe, blocked := g.credentialProbe(token)
			results <- result{probe: probe, blocked: blocked}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	var probes, blocked int
	var probeID uint64
	for r := range results {
		if r.blocked {
			if r.probe != 0 {
				t.Fatalf("blocked result carried probe %d", r.probe)
			}
			blocked++
			continue
		}
		if r.probe == 0 {
			t.Fatalf("unblocked result carried zero probe")
		}
		probes++
		probeID = r.probe
	}
	if probes != 1 || blocked != workers-1 {
		t.Fatalf("probes=%d blocked=%d, want 1 and %d", probes, blocked, workers-1)
	}
	g.observeCredentialStatus(token, http.StatusUnauthorized, probeID)
	if next, isBlocked := g.credentialProbe(token); next != 0 || !isBlocked {
		t.Fatalf("credentialProbe after probe = (%d, %v), want (0, true)", next, isBlocked)
	}
}

func TestExternalReadUnauthorizedProbeReleasedWithoutResponse(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"caller cancel", "request timeout"} {
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			const token = "rejected-token"
			g, clk := newExternalTestGate()
			g.observeCredentialStatus(token, http.StatusUnauthorized, 0)
			clk.Advance(10 * time.Minute)

			first, blocked := g.credentialProbe(token)
			if first == 0 || blocked {
				t.Fatalf("first credentialProbe = (%d, %v), want probe", first, blocked)
			}
			g.releaseCredentialProbe(first)

			second, blocked := g.credentialProbe(token)
			if second == 0 || blocked || second == first {
				t.Fatalf("second credentialProbe = (%d, %v), want new probe", second, blocked)
			}
			g.releaseCredentialProbe(first)
			if next, isBlocked := g.credentialProbe(token); next != 0 || !isBlocked {
				t.Fatalf("credentialProbe after stale release = (%d, %v), want (0, true)", next, isBlocked)
			}
			g.releaseCredentialProbe(second)
			third, blocked := g.credentialProbe(token)
			if third == 0 || blocked {
				t.Fatalf("third credentialProbe = (%d, %v), want probe", third, blocked)
			}
			g.observeCredentialStatus(token, http.StatusOK, third)
			if next, isBlocked := g.credentialProbe(token); next != 0 || isBlocked {
				t.Fatalf("credentialProbe after accepted probe = (%d, %v), want (0, false)", next, isBlocked)
			}
		})
	}
}

func TestExternalReadUnauthorizedProbeNonAcceptedStatusKeepsBlock(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		status  int
		message string
	}{
		{name: "forbidden", status: http.StatusForbidden, message: "Maximum number of login attempts exceeded"},
		{name: "server error", status: http.StatusBadGateway, message: "Bad Gateway"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const token = "rejected-token"
			g, clk := newExternalTestGate()
			g.observeCredentialStatus(token, http.StatusUnauthorized, 0)
			clk.Advance(10 * time.Minute)

			probe, blocked := g.credentialProbe(token)
			if probe == 0 || blocked {
				t.Fatalf("credentialProbe = (%d, %v), want probe", probe, blocked)
			}
			turn := externalTestBegin(t, g)
			if rl := g.observeExternalResponse(turn, tc.status, nil, tc.message); rl != nil {
				t.Fatalf("probe response returned %v", rl)
			}
			if _, paused := g.externalPause(); paused {
				t.Fatal("probe response started a pause")
			}
			g.observeCredentialStatus(token, tc.status, probe)

			if next, isBlocked := g.credentialProbe(token); next != 0 || !isBlocked {
				t.Fatalf("credentialProbe after non-accepted probe = (%d, %v), want (0, true)", next, isBlocked)
			}
			clk.Advance(10*time.Minute - time.Second)
			if next, isBlocked := g.credentialProbe(token); next != 0 || !isBlocked {
				t.Fatalf("credentialProbe before new window ends = (%d, %v), want (0, true)", next, isBlocked)
			}
			clk.Advance(time.Second)
			next, isBlocked := g.credentialProbe(token)
			if next == 0 || isBlocked {
				t.Fatalf("credentialProbe after new window = (%d, %v), want probe", next, isBlocked)
			}
			g.observeCredentialStatus(token, http.StatusOK, next)
		})
	}
}

func TestExternalReadUnauthorizedProbeAcceptedStatusClearsBlock(t *testing.T) {
	t.Parallel()

	for _, status := range []int{
		http.StatusOK,
		http.StatusNotModified,
		http.StatusNotFound,
		http.StatusGone,
		http.StatusConflict,
	} {
		status := status
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			const token = "rejected-token"
			g, clk := newExternalTestGate()
			g.observeCredentialStatus(token, http.StatusUnauthorized, 0)
			clk.Advance(10 * time.Minute)

			probe, blocked := g.credentialProbe(token)
			if probe == 0 || blocked {
				t.Fatalf("credentialProbe = (%d, %v), want probe", probe, blocked)
			}
			turn := externalTestBegin(t, g)
			if rl := g.observeExternalResponse(turn, status, nil, ""); rl != nil {
				t.Fatalf("probe response returned %v", rl)
			}
			g.observeCredentialStatus(token, status, probe)
			if next, isBlocked := g.credentialProbe(token); next != 0 || isBlocked {
				t.Fatalf("credentialProbe after accepted status = (%d, %v), want (0, false)", next, isBlocked)
			}
			if next, isBlocked := g.credentialProbe(token); next != 0 || isBlocked {
				t.Fatalf("second credentialProbe after accepted status = (%d, %v), want (0, false)", next, isBlocked)
			}
		})
	}
}

func TestExternalReadUnauthorizedClockRollbackProbes(t *testing.T) {
	t.Parallel()

	const token = "rejected-token"
	g, clk := newExternalTestGate()
	g.observeCredentialStatus(token, http.StatusUnauthorized, 0)
	clk.Advance(-8 * time.Hour)

	probe, blocked := g.credentialProbe(token)
	if probe == 0 || blocked {
		t.Fatalf("credentialProbe after clock rollback = (%d, %v), want probe", probe, blocked)
	}
	turn := externalTestBegin(t, g)
	if rl := g.observeExternalResponse(turn, http.StatusOK, nil, ""); rl != nil {
		t.Fatalf("probe response returned %v", rl)
	}
	g.observeCredentialStatus(token, http.StatusOK, probe)
	if next, isBlocked := g.credentialProbe(token); next != 0 || isBlocked {
		t.Fatalf("credentialProbe after accepted probe = (%d, %v), want (0, false)", next, isBlocked)
	}
}
