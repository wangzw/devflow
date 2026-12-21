package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestAdmissionExplicitReserveOverride checks that an explicitly configured
// reserve survives quota limit updates while the default reserve continues to
// track ten percent of the limit.
func TestAdmissionExplicitReserveOverride(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{limit: 1000, reserve: 7}, clk.Now, after.After)
	if !g.reserveOverride {
		t.Fatal("reserveOverride = false, want true")
	}
	if g.reserve != 7 {
		t.Fatalf("reserve = %d, want 7", g.reserve)
	}

	h := http.Header{}
	h.Set("X-RateLimit-Limit", "3000")
	h.Set("X-RateLimit-Remaining", "3000")
	g.observe(http.StatusOK, h, clk.Now())
	if g.limit != 3000 || g.reserve != 7 || g.remaining != 3000 {
		t.Fatalf("after header update: limit=%d reserve=%d remaining=%d, want 3000, 7, 3000", g.limit, g.reserve, g.remaining)
	}
	assertApprox(t, "refillPerSecond for limit 3000", g.refillPerSecond, quotaRefillRate(3000))
	assertApprox(t, "tokens after limit increase", g.tokens, 1000)

	h2 := http.Header{}
	h2.Set("X-RateLimit-Limit", "10")
	h2.Set("X-RateLimit-Remaining", "10")
	g.observe(http.StatusOK, h2, clk.Now())
	if g.limit != 10 || g.reserve != 7 || g.remaining != 10 {
		t.Fatalf("after limit decrease: limit=%d reserve=%d remaining=%d, want 10, 7, 10", g.limit, g.reserve, g.remaining)
	}

	h3 := http.Header{}
	h3.Set("X-RateLimit-Limit", "1000")
	h3.Set("X-RateLimit-Remaining", "5")
	g.observe(http.StatusOK, h3, clk.Now())
	if g.remaining != 5 || g.tokens != 5 {
		t.Fatalf("after remaining 5: remaining=%d tokens=%v, want 5, 5", g.remaining, g.tokens)
	}
	tick := newTickCounter(64)
	if err := g.acquire(context.Background(), judgment, tick); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("judgment at override reserve error = %v, want errBudgetExhausted", err)
	}
	if err := g.acquire(context.Background(), discovery, tick); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("discovery at override reserve error = %v, want errBudgetExhausted", err)
	}
	if err := g.acquire(context.Background(), write, tick); err != nil {
		t.Fatalf("write at override reserve error = %v, want nil", err)
	}
	if g.tokens != 4 {
		t.Fatalf("tokens after write = %v, want 4", g.tokens)
	}

	defaultGate := newAdmission(Budget{limit: 3000}, clk.Now, after.After)
	if defaultGate.reserveOverride {
		t.Fatal("default reserveOverride = true, want false")
	}
	hd := http.Header{}
	hd.Set("X-RateLimit-Limit", "3500")
	hd.Set("X-RateLimit-Remaining", "3500")
	defaultGate.observe(http.StatusOK, hd, clk.Now())
	if defaultGate.reserve != 350 {
		t.Fatalf("reserve for limit 3500 = %d, want 350", defaultGate.reserve)
	}
	hd2 := http.Header{}
	hd2.Set("X-RateLimit-Limit", "1500")
	hd2.Set("X-RateLimit-Remaining", "1500")
	defaultGate.observe(http.StatusOK, hd2, clk.Now())
	if defaultGate.reserve != 200 {
		t.Fatalf("reserve for limit 1500 = %d, want 200", defaultGate.reserve)
	}
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}

// TestAdmissionQuotaStateResetAndResource checks quota header tracking for
// limit, remaining, reset time, and resource, and that the bucket is restored
// to full when the observed primary reset time passes.
func TestAdmissionQuotaStateResetAndResource(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{limit: 100}, clk.Now, after.After)

	resetAt := clk.Now().Add(10 * time.Minute)
	h := http.Header{}
	h.Set("X-RateLimit-Limit", "100")
	h.Set("X-RateLimit-Remaining", "0")
	h.Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
	h["x-ratelimit-resource"] = []string{" core "}
	g.observe(http.StatusForbidden, h, clk.Now())

	g.mu.Lock()
	if g.limit != 100 || g.remaining != 0 || g.tokens != 0 {
		g.mu.Unlock()
		t.Fatalf("after exhausted response: limit=%d remaining=%d tokens=%v, want 100, 0, 0", g.limit, g.remaining, g.tokens)
	}
	if !g.resetAt.Equal(resetAt) || !g.resetPending {
		g.mu.Unlock()
		t.Fatalf("reset state = (%v, %v), want (%v, true)", g.resetAt, g.resetPending, resetAt)
	}
	if g.resource != "core" {
		g.mu.Unlock()
		t.Fatalf("resource = %q, want core", g.resource)
	}
	if g.reserve != 200 {
		g.mu.Unlock()
		t.Fatalf("reserve = %d, want 200", g.reserve)
	}
	assertApprox(t, "refillPerSecond for limit 100", g.refillPerSecond, quotaRefillRate(100))
	g.mu.Unlock()

	clk.Advance(10*time.Minute - time.Second)
	g.mu.Lock()
	g.refreshLocked(g.now())
	if !g.resetPending {
		g.mu.Unlock()
		t.Fatal("resetPending cleared before reset time")
	}
	if g.remaining != 0 {
		g.mu.Unlock()
		t.Fatalf("remaining before reset = %d, want 0", g.remaining)
	}
	if g.tokens >= float64(g.limit) {
		g.mu.Unlock()
		t.Fatalf("tokens before reset = %v, want below limit %d", g.tokens, g.limit)
	}
	g.mu.Unlock()

	clk.Advance(time.Second)
	tick := newTickCounter(64)
	if err := g.acquire(context.Background(), write, tick); err != nil {
		t.Fatalf("write after reset error = %v, want nil", err)
	}
	g.mu.Lock()
	if g.resetPending {
		g.mu.Unlock()
		t.Fatal("resetPending still true after reset time")
	}
	if g.remaining != 100 {
		g.mu.Unlock()
		t.Fatalf("remaining after reset = %d, want 100", g.remaining)
	}
	if g.tokens != 99 {
		g.mu.Unlock()
		t.Fatalf("tokens after reset write = %v, want 99", g.tokens)
	}
	g.mu.Unlock()

	h2 := http.Header{}
	h2.Set("X-RateLimit-Limit", "100")
	h2.Set("X-RateLimit-Remaining", "50")
	g.observe(http.StatusOK, h2, clk.Now())
	if g.resource != "core" {
		t.Fatalf("resource after response without header = %q, want core", g.resource)
	}
	if g.remaining != 50 || g.tokens != 50 {
		t.Fatalf("after remaining 50: remaining=%d tokens=%v, want 50, 50", g.remaining, g.tokens)
	}

	h3 := http.Header{}
	h3.Set("X-RateLimit-Limit", "100")
	h3.Set("X-RateLimit-Remaining", "40")
	h3["x-ratelimit-resource"] = []string{" graphql "}
	g.observe(http.StatusOK, h3, clk.Now())
	if g.resource != "graphql" {
		t.Fatalf("resource after update = %q, want graphql", g.resource)
	}
	if g.remaining != 40 || g.tokens != 40 {
		t.Fatalf("after remaining 40: remaining=%d tokens=%v, want 40, 40", g.remaining, g.tokens)
	}

	h4 := http.Header{}
	h4.Set("X-RateLimit-Remaining", "30")
	h4["x-ratelimit-resource"] = []string{"   "}
	g.observe(http.StatusOK, h4, clk.Now())
	if g.resource != "graphql" {
		t.Fatalf("resource after blank header = %q, want graphql", g.resource)
	}
	if g.remaining != 30 || g.tokens != 30 {
		t.Fatalf("after remaining 30: remaining=%d tokens=%v, want 30, 30", g.remaining, g.tokens)
	}
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}

// TestAdmissionQuotaHeaderBoundaries checks invalid, negative, and oversized
// quota headers clamp or leave state unchanged.
func TestAdmissionQuotaHeaderBoundaries(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{limit: 1000}, clk.Now, after.After)

	invalid := http.Header{}
	invalid.Set("X-RateLimit-Limit", "not-a-number")
	invalid.Set("X-RateLimit-Remaining", "not-a-number")
	invalid.Set("X-RateLimit-Reset", "not-a-number")
	invalid.Set("X-RateLimit-Resource", "   ")
	g.observe(http.StatusOK, invalid, clk.Now())
	if g.limit != 1000 || g.remaining != 1000 || g.tokens != 1000 || g.reserve != 200 {
		t.Fatalf("invalid headers changed bucket: limit=%d remaining=%d tokens=%v reserve=%d",
			g.limit, g.remaining, g.tokens, g.reserve)
	}
	if !g.resetAt.IsZero() || g.resource != "" {
		t.Fatalf("invalid headers changed metadata: resetAt=%v resource=%q", g.resetAt, g.resource)
	}

	for _, raw := range []string{"-5", "0"} {
		h := http.Header{}
		h.Set("X-RateLimit-Limit", raw)
		g.observe(http.StatusOK, h, clk.Now())
		if g.limit != 1000 {
			t.Fatalf("limit after %q = %d, want 1000", raw, g.limit)
		}
	}

	h := http.Header{}
	h.Set("X-RateLimit-Limit", "2000")
	h.Set("X-RateLimit-Remaining", "2500")
	g.observe(http.StatusOK, h, clk.Now())
	if g.limit != 2000 || g.remaining != 2000 || g.reserve != 200 {
		t.Fatalf("after limit 2000 remaining 2500: limit=%d remaining=%d reserve=%d, want 2000, 2000, 200", g.limit, g.remaining, g.reserve)
	}
	assertApprox(t, "tokens after limit increase", g.tokens, 1000)
	assertApprox(t, "refillPerSecond for limit 2000", g.refillPerSecond, quotaRefillRate(2000))

	hNeg := http.Header{}
	hNeg.Set("X-RateLimit-Remaining", "-3")
	g.observe(http.StatusOK, hNeg, clk.Now())
	if g.remaining != 0 || g.tokens != 0 {
		t.Fatalf("after remaining -3: remaining=%d tokens=%v, want 0, 0", g.remaining, g.tokens)
	}

	for _, raw := range []string{"0", "-4", "not-a-number"} {
		hr := http.Header{}
		hr.Set("X-RateLimit-Reset", raw)
		g.observe(http.StatusOK, hr, clk.Now())
		if !g.resetAt.IsZero() {
			t.Fatalf("reset %q set resetAt = %v, want zero", raw, g.resetAt)
		}
	}
	hr := http.Header{}
	hr.Set("X-RateLimit-Reset", "123")
	g.observe(http.StatusOK, hr, clk.Now())
	if !g.resetAt.Equal(time.Unix(123, 0)) {
		t.Fatalf("resetAt = %v, want %v", g.resetAt, time.Unix(123, 0))
	}
	hrZero := http.Header{}
	hrZero.Set("X-RateLimit-Reset", "0")
	g.observe(http.StatusOK, hrZero, clk.Now())
	if !g.resetAt.Equal(time.Unix(123, 0)) {
		t.Fatalf("reset 0 overwrote resetAt = %v, want %v", g.resetAt, time.Unix(123, 0))
	}

	hRes := http.Header{}
	hRes.Set("X-RateLimit-Resource", " search ")
	g.observe(http.StatusOK, hRes, clk.Now())
	if g.resource != "search" {
		t.Fatalf("resource = %q, want search", g.resource)
	}

	fresh := newAdmission(Budget{}, clk.Now, after.After)
	hLow := http.Header{}
	hLow.Set("X-RateLimit-Remaining", "10")
	fresh.observe(http.StatusOK, hLow, clk.Now())
	hHigh := http.Header{}
	hHigh.Set("X-RateLimit-Remaining", "9999")
	fresh.observe(http.StatusOK, hHigh, clk.Now())
	if fresh.remaining != 5000 {
		t.Fatalf("remaining after oversized header = %d, want 5000", fresh.remaining)
	}
	assertApprox(t, "tokens do not rise from remaining header", fresh.tokens, 10)
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}

// TestAdmissionQuotaConcurrentAccess checks concurrent quota observation and
// admission preserve bucket invariants under the race detector.
func TestAdmissionQuotaConcurrentAccess(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{limit: 1000, reserve: 100}, clk.Now, after.After)

	const (
		workers = 12
		rounds  = 100
	)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func(worker int) {
			defer wg.Done()
			tick := newTickCounter(rounds * 2)
			for i := 0; i < rounds; i++ {
				remaining := (worker*rounds + i) % 1000
				h := http.Header{}
				h.Set("X-RateLimit-Limit", "1000")
				h.Set("X-RateLimit-Remaining", strconv.FormatInt(int64(remaining), 10))
				h.Set("X-RateLimit-Resource", fmt.Sprintf("r%d", worker%3))
				switch (worker + i) % 5 {
				case 0:
					g.observe(http.StatusOK, h, clk.Now())
				case 1:
					g.observe(http.StatusNotModified, h, clk.Now())
				case 2:
					_ = g.acquire(context.Background(), emergency, tick)
				case 3:
					_ = g.acquire(context.Background(), write, tick)
				case 4:
					_ = g.acquire(context.Background(), judgment, tick)
				}
			}
		}(w)
	}
	wg.Wait()

	g.mu.Lock()
	limit, reserve, remaining, resource := g.limit, g.reserve, g.remaining, g.resource
	tokens, refill := g.tokens, g.refillPerSecond
	g.mu.Unlock()
	if limit != 1000 || reserve != 100 {
		t.Fatalf("limit/reserve = %d/%d, want 1000/100", limit, reserve)
	}
	if remaining < 0 || remaining > limit {
		t.Fatalf("remaining = %d, want within [0, %d]", remaining, limit)
	}
	if tokens < 0 || tokens > float64(limit) {
		t.Fatalf("tokens = %v, want within [0, %d]", tokens, limit)
	}
	if resource != "r0" && resource != "r1" && resource != "r2" {
		t.Fatalf("resource = %q, want r0, r1, or r2", resource)
	}
	assertApprox(t, "refillPerSecond", refill, quotaRefillRate(limit))
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}
