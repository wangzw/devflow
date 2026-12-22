package github

import (
	"context"
	"errors"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func assertApprox(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

// TestBudgetZeroValueDefaults checks the zero Budget defaults, reserve
// derivation, and tick counter defaults.
func TestBudgetZeroValueDefaults(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{}, clk.Now, after.After)

	if g.perTick != 64 {
		t.Fatalf("perTick = %d, want 64", g.perTick)
	}
	if g.limit != 5000 {
		t.Fatalf("limit = %d, want 5000", g.limit)
	}
	if g.reserve != 500 {
		t.Fatalf("reserve = %d, want 500", g.reserve)
	}
	if g.tokens != 5000 {
		t.Fatalf("tokens = %v, want 5000", g.tokens)
	}
	if g.remaining != 5000 {
		t.Fatalf("remaining = %d, want 5000", g.remaining)
	}
	assertApprox(t, "refillPerSecond", g.refillPerSecond, 0.8*5000/3600.0)
	if g.backoffMax != 20*time.Second {
		t.Fatalf("backoffMax = %v, want 20s", g.backoffMax)
	}

	small := newAdmission(Budget{limit: 1500}, clk.Now, after.After)
	if small.reserve != 200 {
		t.Fatalf("reserve for limit 1500 = %d, want 200", small.reserve)
	}
	large := newAdmission(Budget{limit: 3000}, clk.Now, after.After)
	if large.reserve != 300 {
		t.Fatalf("reserve for limit 3000 = %d, want 300", large.reserve)
	}
	override := newAdmission(Budget{limit: 1000, reserve: 7}, clk.Now, after.After)
	if override.reserve != 7 {
		t.Fatalf("overridden reserve = %d, want 7", override.reserve)
	}

	tc := newTickCounter(0)
	if tc.perTick != 64 || tc.count() != 0 {
		t.Fatalf("newTickCounter(0) perTick=%d count=%d, want 64, 0", tc.perTick, tc.count())
	}
	tc5 := newTickCounter(5)
	if tc5.perTick != 5 || tc5.count() != 0 {
		t.Fatalf("newTickCounter(5) perTick=%d count=%d, want 5, 0", tc5.perTick, tc5.count())
	}
	if after.count() != 0 {
		t.Fatalf("After called %d times during construction, want 0", after.count())
	}
}

// TestBudgetPerTickCountsRetriesAndPaginationAndResets checks that each admitted
// request consumes the per-tick count, rejections do not, and a new tickCounter
// starts from zero.
func TestBudgetPerTickCountsRetriesAndPaginationAndResets(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{}, clk.Now, after.After)
	tc := newTickCounter(64)

	for i := 0; i < 64; i++ {
		if err := g.acquire(context.Background(), judgment, tc); err != nil {
			t.Fatalf("acquire %d error = %v, want nil", i+1, err)
		}
	}
	if tc.count() != 64 {
		t.Fatalf("tick count = %d, want 64", tc.count())
	}
	if err := g.acquire(context.Background(), judgment, tc); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("65th acquire error = %v, want errBudgetExhausted", err)
	}
	if tc.count() != 64 {
		t.Fatalf("tick count after rejection = %d, want 64", tc.count())
	}
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}

	if err := g.acquire(context.Background(), discovery, tc); err != nil {
		t.Fatalf("discovery with exhausted tick error = %v, want nil", err)
	}
	if tc.count() != 64 {
		t.Fatalf("tick count after discovery = %d, want 64", tc.count())
	}
	if err := g.acquire(context.Background(), emergency, tc); err != nil {
		t.Fatalf("emergency with exhausted tick error = %v, want nil", err)
	}
	if err := g.acquire(context.Background(), write, tc); err != nil {
		t.Fatalf("write with exhausted tick error = %v, want nil", err)
	}

	next := newTickCounter(64)
	if next.count() != 0 {
		t.Fatalf("new tick counter count = %d, want 0", next.count())
	}
	if err := g.acquire(context.Background(), judgment, next); err != nil {
		t.Fatalf("acquire on new tick error = %v, want nil", err)
	}
	if next.count() != 1 {
		t.Fatalf("new tick counter count = %d, want 1", next.count())
	}
	if err := g.acquire(context.Background(), judgment, tc); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("old exhausted tick error = %v, want errBudgetExhausted", err)
	}
}

// TestBudgetDiscoveryDoesNotConsumeTick checks that discovery requests neither
// consume nor are blocked by the per-tick budget.
func TestBudgetDiscoveryDoesNotConsumeTick(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{}, clk.Now, after.After)
	tc := newTickCounter(1)

	if err := g.acquire(context.Background(), discovery, tc); err != nil {
		t.Fatalf("discovery error = %v, want nil", err)
	}
	if tc.count() != 0 {
		t.Fatalf("tick count after discovery = %d, want 0", tc.count())
	}
	if err := g.acquire(context.Background(), judgment, tc); err != nil {
		t.Fatalf("judgment error = %v, want nil", err)
	}
	if tc.count() != 1 {
		t.Fatalf("tick count after judgment = %d, want 1", tc.count())
	}
	if err := g.acquire(context.Background(), judgment, tc); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("second judgment error = %v, want errBudgetExhausted", err)
	}
	if err := g.acquire(context.Background(), discovery, tc); err != nil {
		t.Fatalf("discovery with full tick error = %v, want nil", err)
	}
	if tc.count() != 1 {
		t.Fatalf("tick count after second discovery = %d, want 1", tc.count())
	}

	fresh := newTickCounter(1)
	if fresh.count() != 0 {
		t.Fatalf("fresh tick count = %d, want 0", fresh.count())
	}
	if err := g.acquire(context.Background(), judgment, fresh); err != nil {
		t.Fatalf("judgment on fresh tick error = %v, want nil", err)
	}
	if fresh.count() != 1 {
		t.Fatalf("fresh tick count = %d, want 1", fresh.count())
	}
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}

// TestBudgetTokenBucketRefillAndQuotaUpdate checks token refill at 80% of quota
// per hour and capacity, refill, and reserve changes when quota updates.
func TestBudgetTokenBucketRefillAndQuotaUpdate(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{limit: 10}, clk.Now, after.After)
	tick := newTickCounter(100)

	for i := 0; i < 10; i++ {
		if err := g.acquire(context.Background(), write, tick); err != nil {
			t.Fatalf("write %d error = %v, want nil", i+1, err)
		}
	}
	if g.tokens != 0 {
		t.Fatalf("tokens after draining = %v, want 0", g.tokens)
	}
	if err := g.acquire(context.Background(), write, tick); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("write with empty bucket error = %v, want errBudgetExhausted", err)
	}

	clk.Advance(time.Hour)
	g.observe(http.StatusOK, nil, clk.Now())
	assertApprox(t, "tokens after one hour refill", g.tokens, 8)
	if err := g.acquire(context.Background(), write, tick); err != nil {
		t.Fatalf("write after refill error = %v, want nil", err)
	}
	assertApprox(t, "tokens after refilled write", g.tokens, 7)

	hUp := http.Header{}
	hUp.Set("X-RateLimit-Limit", "1000")
	hUp.Set("X-RateLimit-Remaining", "1000")
	g.observe(http.StatusNotModified, hUp, clk.Now())
	if g.limit != 1000 || g.reserve != 200 || g.remaining != 1000 {
		t.Fatalf("after limit 1000: limit=%d reserve=%d remaining=%d", g.limit, g.reserve, g.remaining)
	}
	assertApprox(t, "refillPerSecond for limit 1000", g.refillPerSecond, 0.8*1000/3600.0)
	assertApprox(t, "tokens after limit increase", g.tokens, 7)

	clk.Advance(time.Hour)
	g.observe(http.StatusOK, nil, clk.Now())
	assertApprox(t, "tokens after hour at rate 800/h", g.tokens, 807)

	hBig := http.Header{}
	hBig.Set("X-RateLimit-Limit", "3000")
	hBig.Set("X-RateLimit-Remaining", "3000")
	g.observe(http.StatusNotModified, hBig, clk.Now())
	if g.limit != 3000 || g.reserve != 300 || g.remaining != 3000 {
		t.Fatalf("after limit 3000: limit=%d reserve=%d remaining=%d", g.limit, g.reserve, g.remaining)
	}
	assertApprox(t, "refillPerSecond for limit 3000", g.refillPerSecond, 0.8*3000/3600.0)
	assertApprox(t, "tokens after limit 3000", g.tokens, 807)

	clk.Advance(time.Hour)
	g.observe(http.StatusOK, nil, clk.Now())
	assertApprox(t, "tokens capped at limit 3000", g.tokens, 3000)

	hDown := http.Header{}
	hDown.Set("X-RateLimit-Limit", "100")
	hDown.Set("X-RateLimit-Remaining", "100")
	g.observe(http.StatusNotModified, hDown, clk.Now())
	if g.limit != 100 || g.reserve != 200 || g.remaining != 100 {
		t.Fatalf("after limit 100: limit=%d reserve=%d remaining=%d", g.limit, g.reserve, g.remaining)
	}
	assertApprox(t, "tokens after limit decrease", g.tokens, 100)
	assertApprox(t, "refillPerSecond for limit 100", g.refillPerSecond, 0.8*100/3600.0)
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}

// TestPurposeForMethodTiers checks every public method maps to its configured request purpose tier.
func TestPurposeForMethodTiers(t *testing.T) {
	cases := map[string]requestPurpose{
		"UpdateRef":          emergency,
		"DeleteBranch":       emergency,
		"CancelRun":          emergency,
		"CloseCheckRequest":  emergency,
		"EnsureCheckRequest": write,
		"RerunFailedJobs":    write,
		"BranchHead":         judgment,
		"JobLog":             judgment,
		"CheckRuns":          judgment,
		"CommitStatuses":     judgment,
		"WorkflowRuns":       judgment,
		"WorkflowRun":        judgment,
		"RunJobs":            judgment,
		"RequiredChecks":     judgment,
		"Runners":            discovery,
		"InProgressJobs":     discovery,
		"WorkflowRunAttempt": discovery,
		"CompareCommits":     judgment,
		"FindCheckRequest":   judgment,
	}
	for method, want := range cases {
		if got := purposeForMethod(method); got != want {
			t.Errorf("purposeForMethod(%q) = %d, want %d", method, got, want)
		}
	}
	if got := purposeForMethod("Unknown"); got != judgment {
		t.Fatalf("purposeForMethod(Unknown) = %d, want judgment", got)
	}
}

// TestBudgetPerTickThroughHTTPRetriesAndPagination checks retries and pages each consume the actual per-tick budget.
func TestBudgetPerTickThroughHTTPRetriesAndPagination(t *testing.T) {
	t.Run("retry consumes two ticks", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"retry"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"abc"}}`)
		}, func(cfg *Config) {
			cfg.Budget = Budget{perTick: 2, limit: 5000, reserve: 10}
		})
		sha, err := h.view.BranchHead(context.Background(), "main")
		if err != nil || sha != "abc" {
			t.Fatalf("BranchHead() = (%q, %v), want (abc, nil)", sha, err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
		if got := h.view.tick.count(); got != 2 {
			t.Fatalf("tick count = %d, want 2", got)
		}
		_, err = h.view.BranchHead(context.Background(), "other")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("second BranchHead error = %v, want rate-limited", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after budget rejection = %d, want 2", requests.Load())
		}
	})

	t.Run("retry rejected when tick exhausted", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"retry"}`)
		}, func(cfg *Config) {
			cfg.Budget = Budget{perTick: 1, limit: 5000, reserve: 10}
		})
		_, err := h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("BranchHead error = %v, want rate-limited retry rejection", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
		if got := h.view.tick.count(); got != 1 {
			t.Fatalf("tick count = %d, want 1", got)
		}
	})

	t.Run("pagination consumes one tick per page", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if r.URL.Query().Get("page") == "2" {
				pipeTestWriteJSON(w, http.StatusOK, `[]`)
				return
			}
			w.Header().Set("Link", `</repos/owner/repo/commits/abc/status?page=2>; rel="next"`)
			pipeTestWriteJSON(w, http.StatusOK, `[]`)
		}, func(cfg *Config) {
			cfg.Budget = Budget{perTick: 2, limit: 5000, reserve: 10}
		})
		if _, err := h.view.CommitStatuses(context.Background(), "abc", nil); err != nil {
			t.Fatalf("CommitStatuses() error = %v, want nil", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2 pages", requests.Load())
		}
		if got := h.view.tick.count(); got != 2 {
			t.Fatalf("tick count = %d, want 2", got)
		}
		_, err := h.view.WorkflowRun(context.Background(), 1)
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("WorkflowRun error = %v, want rate-limited", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after pagination budget rejection = %d, want 2", requests.Load())
		}
	})
}

// TestPublicMethodReserveBoundaries checks public reads reject at the reserve while writes proceed, and discovery skips ticks.
func TestPublicMethodReserveBoundaries(t *testing.T) {
	t.Run("reserve rejects judgment and discovery but allows emergency and write", func(t *testing.T) {
		var (
			mu       sync.Mutex
			requests []string
		)
		record := func(r *http.Request) {
			mu.Lock()
			requests = append(requests, r.Method+" "+r.URL.Path)
			mu.Unlock()
		}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			record(r)
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/actions/runners":
				pipeTestWriteJSON(w, http.StatusOK, `{"total_count":0,"runners":[]}`)
			case r.Method == http.MethodPatch:
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost:
				w.WriteHeader(http.StatusAccepted)
			default:
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"unexpected"}}`)
			}
		}, func(cfg *Config) {
			cfg.Budget = Budget{perTick: 64, limit: 5000, reserve: 500}
		})
		headers := http.Header{}
		headers.Set("X-RateLimit-Limit", "5000")
		headers.Set("X-RateLimit-Remaining", "500")
		h.factory.admission.observe(http.StatusOK, headers, h.clock.Now())

		if _, err := h.view.BranchHead(context.Background(), "main"); func() bool {
			kind, ok := KindOf(err)
			return !ok || kind != RateLimited
		}() {
			t.Fatalf("BranchHead at reserve error = %v, want rate-limited", err)
		}
		if _, err := h.view.Runners(context.Background(), nil); func() bool {
			kind, ok := KindOf(err)
			return !ok || kind != RateLimited
		}() {
			t.Fatalf("Runners at reserve error = %v, want rate-limited", err)
		}
		if _, err := h.view.WorkflowRunAttempt(context.Background(), 4242, 1); func() bool {
			kind, ok := KindOf(err)
			return !ok || kind != RateLimited
		}() {
			t.Fatalf("WorkflowRunAttempt at reserve error = %v, want rate-limited", err)
		}
		mu.Lock()
		count := len(requests)
		mu.Unlock()
		if count != 0 {
			t.Fatalf("requests after optional rejections = %d, want 0", count)
		}
		if err := h.view.UpdateRef(context.Background(), "main", "abc"); err != nil {
			t.Fatalf("UpdateRef at reserve error = %v, want nil", err)
		}
		if _, err := h.view.RerunFailedJobs(context.Background(), 1); err != nil {
			t.Fatalf("RerunFailedJobs at reserve error = %v, want nil", err)
		}
		mu.Lock()
		got := append([]string(nil), requests...)
		mu.Unlock()
		want := []string{
			"PATCH /repos/owner/repo/git/refs/heads/main",
			"POST /repos/owner/repo/actions/runs/1/rerun-failed-jobs",
		}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("requests = %v, want %v", got, want)
		}
		if got := h.view.tick.count(); got != 2 {
			t.Fatalf("tick count = %d, want 2", got)
		}
	})

	t.Run("tick exhaustion rejects judgment but discovery skips counting", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if r.URL.Path == "/repos/owner/repo/actions/runners" {
				pipeTestWriteJSON(w, http.StatusOK, `{"total_count":0,"runners":[]}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"abc"}}`)
		}, func(cfg *Config) {
			cfg.Budget = Budget{perTick: 1, limit: 5000, reserve: 500}
		})
		if sha, err := h.view.BranchHead(context.Background(), "main"); err != nil || sha != "abc" {
			t.Fatalf("BranchHead() = (%q, %v), want (abc, nil)", sha, err)
		}
		if _, err := h.view.BranchHead(context.Background(), "other"); func() bool {
			kind, ok := KindOf(err)
			return !ok || kind != RateLimited
		}() {
			t.Fatalf("second BranchHead error = %v, want rate-limited", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests before discovery = %d, want 1", requests.Load())
		}
		status, err := h.view.Runners(context.Background(), nil)
		if err != nil || status.Total != 0 {
			t.Fatalf("Runners() = (%+v, %v), want empty status and nil", status, err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after discovery = %d, want 2", requests.Load())
		}
		if got := h.view.tick.count(); got != 1 {
			t.Fatalf("tick count after discovery = %d, want 1", got)
		}
	})
}

// TestBudgetConcurrentAcquireRespectsTickLimit checks that concurrent acquires
// under one tick counter admit at most perTick requests.
func TestBudgetConcurrentAcquireRespectsTickLimit(t *testing.T) {
	const (
		goroutines = 16
		perTick    = 4
	)
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{}, clk.Now, after.After)
	tick := newTickCounter(perTick)

	results := make(chan error, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			results <- g.acquire(context.Background(), judgment, tick)
		}()
	}
	wg.Wait()
	close(results)

	var okCount, exhaustedCount int
	for err := range results {
		switch {
		case err == nil:
			okCount++
		case errors.Is(err, errBudgetExhausted):
			exhaustedCount++
		default:
			t.Fatalf("unexpected acquire error: %v", err)
		}
	}
	if okCount != perTick || exhaustedCount != goroutines-perTick {
		t.Fatalf("ok=%d exhausted=%d, want ok=%d exhausted=%d", okCount, exhaustedCount, perTick, goroutines-perTick)
	}
	if tick.count() != perTick {
		t.Fatalf("tick count = %d, want %d", tick.count(), perTick)
	}
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}

// TestBudgetNilTickDisablesTickLimit checks that a nil tick counter imposes no
// per-tick limit while quota reserve and token rules still apply.
func TestBudgetNilTickDisablesTickLimit(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{limit: 1000, reserve: 10}, clk.Now, after.After)

	for i := 0; i < 100; i++ {
		if err := g.acquire(context.Background(), judgment, nil); err != nil {
			t.Fatalf("judgment %d with nil tick error = %v, want nil", i+1, err)
		}
	}
	if g.tokens != 900 {
		t.Fatalf("tokens after 100 judgments = %v, want 900", g.tokens)
	}
	if err := g.acquire(context.Background(), discovery, nil); err != nil {
		t.Fatalf("discovery with nil tick error = %v, want nil", err)
	}
	if g.tokens != 899 {
		t.Fatalf("tokens after discovery = %v, want 899", g.tokens)
	}
	if err := g.acquire(context.Background(), write, nil); err != nil {
		t.Fatalf("write with nil tick error = %v, want nil", err)
	}
	if g.tokens != 898 {
		t.Fatalf("tokens after write = %v, want 898", g.tokens)
	}
	if err := g.acquire(context.Background(), emergency, nil); err != nil {
		t.Fatalf("emergency with nil tick error = %v, want nil", err)
	}
	if g.tokens != 897 {
		t.Fatalf("tokens after emergency = %v, want 897", g.tokens)
	}

	reserved := newAdmission(Budget{limit: 1000, reserve: 10}, clk.Now, after.After)
	h := http.Header{}
	h.Set("X-RateLimit-Limit", "1000")
	h.Set("X-RateLimit-Remaining", "10")
	reserved.observe(http.StatusOK, h, clk.Now())
	if err := reserved.acquire(context.Background(), judgment, nil); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("judgment at reserve with nil tick error = %v, want errBudgetExhausted", err)
	}
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}

// TestAdmissionWaiterPrioritySelection checks scarce and probe selection order
// across every purpose tier and FIFO order otherwise.
func TestAdmissionWaiterPrioritySelection(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{}, clk.Now, after.After)

	discoveryWaiter := &waiter{seq: 0, purpose: discovery}
	judgmentWaiter := &waiter{seq: 1, purpose: judgment}
	writeWaiter := &waiter{seq: 2, purpose: write}
	emergencyWaiter := &waiter{seq: 3, purpose: emergency}
	remaining := []*waiter{judgmentWaiter, discoveryWaiter, emergencyWaiter, writeWaiter}
	order := []*waiter{emergencyWaiter, writeWaiter, judgmentWaiter, discoveryWaiter}

	for _, probe := range []bool{false, true} {
		queued := append([]*waiter(nil), remaining...)
		for _, want := range order {
			g.waiters = queued
			if probe {
				g.tokens = 5000
			} else {
				g.tokens = 1
			}
			if got := g.selectWaiterLocked(probe); got != want {
				t.Fatalf("probe=%v selectWaiter = %+v, want %+v", probe, got, want)
			}
			next := queued[:0]
			for _, w := range queued {
				if w != want {
					next = append(next, w)
				}
			}
			queued = next
		}
	}

	g.waiters = remaining
	g.tokens = 5000
	if got := g.selectWaiterLocked(false); got != discoveryWaiter {
		t.Fatalf("non-scarce selectWaiter = %+v, want earliest FIFO waiter", got)
	}

	g.waiters = []*waiter{
		{seq: 5, purpose: write},
		{seq: 4, purpose: write},
	}
	g.tokens = 1
	if got := g.selectWaiterLocked(false); got != g.waiters[1] {
		t.Fatalf("same-priority scarce selectWaiter = %+v, want lower sequence waiter", got)
	}
	if after.count() != 0 {
		t.Fatalf("After called %d times, want 0", after.count())
	}
}

// TestAdmissionProbeSelectsHighestPriorityWaiter checks that a pending backoff
// probe admits the highest-priority queued waiter and leaves the rest queued
// until the probe succeeds.
func TestAdmissionProbeSelectsHighestPriorityWaiter(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{limit: 5000, reserve: 500}, clk.Now, after.After)
	g.mu.Lock()
	g.jitter = func(limit time.Duration) time.Duration { return limit }
	g.mu.Unlock()
	g.recordTransportError()

	type pendingAcquire struct {
		label   string
		purpose requestPurpose
		tick    *tickCounter
		ch      chan error
	}
	items := []pendingAcquire{
		{label: "discovery", purpose: discovery, tick: newTickCounter(64), ch: make(chan error, 1)},
		{label: "judgment", purpose: judgment, tick: newTickCounter(64), ch: make(chan error, 1)},
		{label: "write", purpose: write, tick: newTickCounter(64), ch: make(chan error, 1)},
		{label: "emergency", purpose: emergency, tick: newTickCounter(64), ch: make(chan error, 1)},
	}
	for i := range items {
		go func(item pendingAcquire) {
			item.ch <- g.acquire(context.Background(), item.purpose, item.tick)
		}(items[i])
	}
	calls := make([]*fakeAfterCall, len(items))
	for i := range calls {
		calls[i] = after.next(t)
		if calls[i].d != time.Second {
			t.Fatalf("waiter %d After duration = %v, want 1s", i, calls[i].d)
		}
	}
	waitForWaiters(t, g, len(items))
	clk.Advance(time.Second)
	for _, call := range calls {
		call.fire(clk.Now())
	}

	if err := recvErr(t, items[3].ch); err != nil {
		t.Fatalf("emergency probe acquire error = %v, want nil", err)
	}
	for i := 0; i < 3; i++ {
		select {
		case err := <-items[i].ch:
			t.Fatalf("%s acquire returned while probe in flight: %v", items[i].label, err)
		default:
		}
	}
	g.mu.Lock()
	probe := g.probeInFlight
	remaining := len(g.waiters)
	g.mu.Unlock()
	if !probe || remaining != 3 {
		t.Fatalf("after probe admission: probeInFlight=%v waiters=%d, want true, 3", probe, remaining)
	}

	g.recordSuccess()
	for i := 0; i < 3; i++ {
		if err := recvErr(t, items[i].ch); err != nil {
			t.Fatalf("%s acquire after probe success error = %v, want nil", items[i].label, err)
		}
	}
	if got := items[0].tick.count(); got != 0 {
		t.Fatalf("discovery tick count = %d, want 0", got)
	}
	for _, item := range items[1:] {
		if got := item.tick.count(); got != 1 {
			t.Fatalf("%s tick count = %d, want 1", item.label, got)
		}
	}
	if after.count() != len(items) {
		t.Fatalf("After called %d times, want %d", after.count(), len(items))
	}
}

type admissionStateSnapshot struct {
	limit                 int64
	remaining             int64
	tokens                float64
	resetAt               time.Time
	resetPending          bool
	resource              string
	lowActive             bool
	lowSince              time.Time
	lowUntil              time.Time
	secondaryUntil        time.Time
	pauseEpoch            int
	pauseStart            time.Time
	pauseUntil            time.Time
	pauseNextWait         time.Duration
	pauseTurnWaits        map[int]time.Duration
	rejectedToken         string
	rejectedAt            time.Time
	activeCredentialProbe uint64
}

func snapshotAdmissionState(g *admission) admissionStateSnapshot {
	g.mu.Lock()
	defer g.mu.Unlock()
	return snapshotAdmissionStateLocked(g)
}

func snapshotAdmissionStateLocked(g *admission) admissionStateSnapshot {
	turnWaits := make(map[int]time.Duration, len(g.pauseTurnWaits))
	for turn, wait := range g.pauseTurnWaits {
		turnWaits[turn] = wait
	}
	return admissionStateSnapshot{
		limit:                 g.limit,
		remaining:             g.remaining,
		tokens:                g.tokens,
		resetAt:               g.resetAt,
		resetPending:          g.resetPending,
		resource:              g.resource,
		lowActive:             g.lowActive,
		lowSince:              g.lowSince,
		lowUntil:              g.lowUntil,
		secondaryUntil:        g.secondaryUntil,
		pauseEpoch:            g.pauseEpoch,
		pauseStart:            g.pauseStart,
		pauseUntil:            g.pauseUntil,
		pauseNextWait:         g.pauseNextWait,
		pauseTurnWaits:        turnWaits,
		rejectedToken:         g.rejectedToken,
		rejectedAt:            g.rejectedAt,
		activeCredentialProbe: g.activeCredentialProbe,
	}
}

func TestAdmissionProbeUnauthorizedClearsBackoff(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{}, clk.Now, after.After)
	g.mu.Lock()
	g.jitter = func(limit time.Duration) time.Duration { return limit }
	g.mu.Unlock()
	g.recordTransportError()

	type probeResult struct {
		probe *waiter
		err   error
	}
	probeCh := make(chan probeResult, 1)
	go func() {
		probe, err := g.acquireProbe(context.Background(), emergency, newTickCounter(64))
		probeCh <- probeResult{probe: probe, err: err}
	}()
	call := after.next(t)
	if call.d != time.Second {
		t.Fatalf("probe wait = %v, want 1s", call.d)
	}
	clk.Advance(time.Second)
	call.fire(clk.Now())
	var active probeResult
	select {
	case active = <-probeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("probe acquire did not return")
	}
	if active.err != nil || active.probe == nil {
		t.Fatalf("probe acquire = (%v, %v), want probe", active.probe, active.err)
	}

	queuedCh := make(chan error, 1)
	go func() {
		queuedCh <- g.acquire(context.Background(), emergency, newTickCounter(64))
	}()
	waitForWaiters(t, g, 1)
	before := snapshotAdmissionState(g)

	header := http.Header{}
	header.Set("X-RateLimit-Limit", "60")
	header.Set("X-RateLimit-Remaining", "0")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(clk.Now().Add(time.Hour).Unix(), 10))
	header.Set("Retry-After", "120")
	if rl := g.observeRequestResponse(0, http.StatusUnauthorized, header, []byte(`{"message":"Bad credentials"}`), clk.Now(), false, active.probe); rl != nil {
		t.Fatalf("401 rate limit = %v, want nil", rl)
	}
	g.mu.Lock()
	attempt := g.backoffAttempt
	backoff := g.backoff
	until := g.backoffUntil
	probeInFlight := g.probeInFlight
	probeWaiter := g.probeWaiter
	waiters := len(g.waiters)
	g.mu.Unlock()
	if attempt != 0 || backoff != 0 || !until.IsZero() || probeInFlight || probeWaiter != nil {
		t.Fatalf("after probe 401: attempt=%d backoff=%v until=%v probeInFlight=%v probeWaiter=%v, want cleared",
			attempt, backoff, until, probeInFlight, probeWaiter)
	}
	if waiters != 0 {
		t.Fatalf("waiters after probe 401 = %d, want 0", waiters)
	}
	if err := recvErr(t, queuedCh); err != nil {
		t.Fatalf("queued acquire error = %v, want nil", err)
	}
	after401 := snapshotAdmissionState(g)
	want := before
	want.tokens--
	if !reflect.DeepEqual(after401, want) {
		t.Fatalf("401 changed admission state:\nwant=%+v\ngot=%+v", want, after401)
	}
	if after401.rejectedToken != "" {
		t.Fatalf("rejectedToken = %q, want empty", after401.rejectedToken)
	}
}

func TestAdmissionProbeUnauthorizedIdentity(t *testing.T) {
	clk := newFakeClock()
	after := newFakeAfter()
	g := newAdmission(Budget{}, clk.Now, after.After)
	g.mu.Lock()
	g.jitter = func(limit time.Duration) time.Duration { return limit }
	g.mu.Unlock()
	g.recordTransportError()

	admit := func(wantWait time.Duration) *waiter {
		t.Helper()
		ch := make(chan *waiter, 1)
		go func() {
			probe, err := g.acquireProbe(context.Background(), emergency, newTickCounter(64))
			if err != nil {
				t.Errorf("acquireProbe error = %v", err)
				ch <- nil
				return
			}
			ch <- probe
		}()
		call := after.next(t)
		if call.d != wantWait {
			t.Fatalf("probe wait = %v, want %v", call.d, wantWait)
		}
		clk.Advance(wantWait)
		call.fire(clk.Now())
		select {
		case probe := <-ch:
			if probe == nil {
				t.Fatal("probe = nil")
			}
			return probe
		case <-time.After(2 * time.Second):
			t.Fatal("probe acquire did not return")
			return nil
		}
	}
	assertActive := func(name string, wantAttempt int, wantWaiter *waiter) {
		t.Helper()
		g.mu.Lock()
		attempt := g.backoffAttempt
		probeInFlight := g.probeInFlight
		probeWaiter := g.probeWaiter
		backoff := g.backoff
		until := g.backoffUntil
		g.mu.Unlock()
		if attempt != wantAttempt || !probeInFlight || probeWaiter != wantWaiter || backoff <= 0 || until.IsZero() {
			t.Fatalf("%s: attempt=%d probeInFlight=%v probeWaiter=%v backoff=%v until=%v, want attempt=%d probe %v",
				name, attempt, probeInFlight, probeWaiter, backoff, until, wantAttempt, wantWaiter)
		}
	}

	header := http.Header{}
	header.Set("X-RateLimit-Remaining", "0")
	header.Set("Retry-After", "120")

	first := admit(time.Second)
	if rl := g.observeRequestResponse(0, http.StatusUnauthorized, header, nil, clk.Now(), false, nil); rl != nil {
		t.Fatalf("non-probe 401 rate limit = %v, want nil", rl)
	}
	assertActive("non-probe 401 during probe", 1, first)

	g.recordTransportError()
	second := admit(2 * time.Second)
	assertActive("second probe", 2, second)

	if rl := g.observeRequestResponse(0, http.StatusUnauthorized, header, nil, clk.Now(), false, first); rl != nil {
		t.Fatalf("stale probe 401 rate limit = %v, want nil", rl)
	}
	assertActive("stale probe 401", 2, second)
	g.observeResponseProbe(http.StatusUnauthorized, header, nil, clk.Now(), nil)
	assertActive("non-probe write 401", 2, second)

	g.observeResponseProbe(http.StatusUnauthorized, header, nil, clk.Now(), second)
	g.mu.Lock()
	attempt := g.backoffAttempt
	backoff := g.backoff
	until := g.backoffUntil
	probeInFlight := g.probeInFlight
	probeWaiter := g.probeWaiter
	g.mu.Unlock()
	if attempt != 0 || backoff != 0 || !until.IsZero() || probeInFlight || probeWaiter != nil {
		t.Fatalf("after matching probe 401: attempt=%d backoff=%v until=%v probeInFlight=%v probeWaiter=%v, want cleared",
			attempt, backoff, until, probeInFlight, probeWaiter)
	}
}
