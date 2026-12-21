package github

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestFactoryViewsShareState checks views share the ETag cache, rate-limit
// gate, and global budget.
func TestFactoryViewsShareState(t *testing.T) {
	t.Run("shared ETag cache", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			mu.Unlock()
			if r.Header.Get("If-None-Match") == `"e1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"e1"`)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"shared"}`)
		}, nil)
		other := h.factory.View("other").(*clientView)
		var first struct{ Value string }
		if err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, true, &first); err != nil {
			t.Fatalf("first view getJSON() error = %v, want nil", err)
		}
		var second struct{ Value string }
		if err := other.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, true, &second); err != nil {
			t.Fatalf("second view getJSON() error = %v, want nil", err)
		}
		if first.Value != "shared" || second.Value != "shared" {
			t.Fatalf("values = %q/%q, want shared/shared", first.Value, second.Value)
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		if len(got) != 2 || got[0] != "" || got[1] != `"e1"` {
			t.Fatalf("If-None-Match headers = %v, want [\"\", e1]", got)
		}
	})

	t.Run("shared rate-limit gate", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				w.Header().Set("Retry-After", "30")
				pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"rate limited"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, nil)
		var out struct{ Value string }
		err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("first view error = %v, want rate-limited", err)
		}
		other := h.factory.View("other").(*clientView)
		out.Value = ""
		if err := other.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out); err != nil {
			t.Fatalf("second view getJSON() error = %v, want nil", err)
		}
		if out.Value != "ok" {
			t.Fatalf("second view value = %q, want ok", out.Value)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
		foundWait := false
		for _, d := range h.after.recorded() {
			if d == 30*time.Second {
				foundWait = true
			}
		}
		if !foundWait {
			t.Fatalf("gate waits = %v, want shared 30s wait", h.after.recorded())
		}
	})

	t.Run("shared global budget", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, func(cfg *Config) {
			cfg.Budget = Budget{perTick: 10, limit: 5, reserve: 2}
		})
		for i := 0; i < 3; i++ {
			view := h.factory.View(fmt.Sprintf("target-%d", i)).(*clientView)
			var out struct{ Value string }
			if err := view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out); err != nil {
				t.Fatalf("view %d getJSON() error = %v, want nil", i, err)
			}
		}
		view := h.factory.View("target-final").(*clientView)
		var out struct{ Value string }
		err := view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("over-budget error = %v, want rate-limited", err)
		}
		if requests.Load() != 3 {
			t.Fatalf("requests = %d, want 3", requests.Load())
		}
	})
}

// TestFactoryPerViewTickReset checks each view has an independent per-tick
// counter and a new view starts from zero.
func TestFactoryPerViewTickReset(t *testing.T) {
	var requests atomic.Int32
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
	}, func(cfg *Config) {
		cfg.Budget = Budget{perTick: 2, limit: 1000, reserve: 10}
	})
	var out struct{ Value string }
	for i := 0; i < 2; i++ {
		if err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out); err != nil {
			t.Fatalf("view call %d error = %v, want nil", i+1, err)
		}
	}
	err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
	if kind, ok := KindOf(err); !ok || kind != RateLimited {
		t.Fatalf("third call error = %v, want rate-limited", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("requests after third call = %d, want 2", requests.Load())
	}
	fresh := h.factory.View("main").(*clientView)
	if freshErr := fresh.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out); freshErr != nil {
		t.Fatalf("fresh view error = %v, want nil", freshErr)
	}
	if requests.Load() != 3 {
		t.Fatalf("requests after fresh view = %d, want 3", requests.Load())
	}
	err = h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
	if kind, ok := KindOf(err); !ok || kind != RateLimited {
		t.Fatalf("exhausted view error = %v, want rate-limited", err)
	}
	if requests.Load() != 3 {
		t.Fatalf("requests after exhausted view = %d, want 3", requests.Load())
	}
}

// TestFactoryDiscoverySkipsTick checks discovery methods do not consume the
// per-view tick budget while judgment methods do.
func TestFactoryDiscoverySkipsTick(t *testing.T) {
	var requests atomic.Int32
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
	}, func(cfg *Config) {
		cfg.Budget = Budget{perTick: 1, limit: 1000, reserve: 10}
	})
	var out struct{ Value string }
	for i := 0; i < 2; i++ {
		if err := h.view.getJSON(context.Background(), "Runners", "/repos/owner/repo/actions/runners", nil, false, &out); err != nil {
			t.Fatalf("discovery call %d error = %v, want nil", i+1, err)
		}
	}
	if h.view.tick.count() != 0 {
		t.Fatalf("tick count after discovery = %d, want 0", h.view.tick.count())
	}
	if err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out); err != nil {
		t.Fatalf("judgment call error = %v, want nil", err)
	}
	if h.view.tick.count() != 1 {
		t.Fatalf("tick count after judgment = %d, want 1", h.view.tick.count())
	}
	err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out)
	if kind, ok := KindOf(err); !ok || kind != RateLimited {
		t.Fatalf("second judgment error = %v, want rate-limited", err)
	}
	if requests.Load() != 3 {
		t.Fatalf("requests = %d, want 3", requests.Load())
	}
}

// TestFactoryConcurrentViews checks concurrent calls across views share state
// safely and return consistent results.
func TestFactoryConcurrentViews(t *testing.T) {
	const workers = 8
	var requests atomic.Int32
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("If-None-Match") == `"e1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"e1"`)
		pipeTestWriteJSON(w, http.StatusOK, `{"value":"consistent"}`)
	}, nil)
	views := make([]*clientView, workers)
	for i := range views {
		views[i] = h.factory.View(fmt.Sprintf("target-%d", i)).(*clientView)
	}
	var wg sync.WaitGroup
	results := make([]string, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var out struct{ Value string }
			errs[i] = views[i].getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, true, &out)
			results[i] = out.Value
		}(i)
	}
	wg.Wait()
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Errorf("worker %d error = %v, want nil", i, errs[i])
		}
		if results[i] != "consistent" {
			t.Errorf("worker %d result = %q, want consistent", i, results[i])
		}
	}
	if requests.Load() != workers {
		t.Fatalf("requests = %d, want %d", requests.Load(), workers)
	}
}

// TestFactoryExternalReadPauseAndLow checks ExternalRead reports global
// rate-limit pauses until recovery, low quota below 20 percent until reset,
// and quota exhaustion as both pause and low quota.
func TestFactoryExternalReadPauseAndLow(t *testing.T) {
	t.Run("pause until recovery", func(t *testing.T) {
		var (
			mode     atomic.Int32
			requests atomic.Int32
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if mode.Load() == 0 {
				w.Header().Set("Retry-After", "120")
				pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		start := h.clock.Now()
		wantUntil := start.Add(2 * time.Minute)
		_, err := h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("rate-limited BranchHead error = %v, want rate-limited", err)
		}
		if until, paused := h.factory.Pause(); !paused || !until.Equal(wantUntil) {
			t.Fatalf("factory Pause() = (%v, %v), want (%v, true)", until, paused, wantUntil)
		}
		if until, paused := h.view.Pause(); !paused || !until.Equal(wantUntil) {
			t.Fatalf("view Pause() = (%v, %v), want (%v, true)", until, paused, wantUntil)
		}
		_, err = h.factory.View("other").BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("paused BranchHead error = %v, want rate-limited", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests while paused = %d, want 1", requests.Load())
		}
		h.clock.Advance(2*time.Minute - time.Second)
		if _, paused := h.factory.Pause(); !paused {
			t.Fatal("Pause() = false before recovery")
		}
		h.clock.Advance(time.Second)
		if until, paused := h.factory.Pause(); paused || !until.IsZero() {
			t.Fatalf("Pause() at recovery = (%v, %v), want (zero, false)", until, paused)
		}
		mode.Store(1)
		sha, err := h.view.BranchHead(context.Background(), "main")
		if err != nil || sha != "ok" {
			t.Fatalf("BranchHead() after recovery = (%q, %v), want (ok, nil)", sha, err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after recovery = %d, want 2", requests.Load())
		}
		if _, paused := h.factory.Pause(); paused {
			t.Fatal("Pause() = true after recovery")
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})

	t.Run("low quota until reset and exhaustion pauses", func(t *testing.T) {
		var (
			mu        sync.Mutex
			limit     int64
			remaining int64
			reset     time.Time
		)
		setQuota := func(l, r int64, at time.Time) {
			mu.Lock()
			limit, remaining, reset = l, r, at
			mu.Unlock()
		}
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			mu.Lock()
			l, rem, at := limit, remaining, reset
			mu.Unlock()
			w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%d", l))
			w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", rem))
			w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", at.Unix()))
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		start := h.clock.Now()
		resetAt := start.Add(5 * time.Minute)
		setQuota(100, 20, resetAt)
		if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
			t.Fatalf("BranchHead() at 20 percent error = %v, want nil", err)
		}
		if until, low := h.factory.Low(); low || !until.IsZero() {
			t.Fatalf("Low() at 20 percent = (%v, %v), want (zero, false)", until, low)
		}
		setQuota(100, 19, resetAt)
		if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
			t.Fatalf("BranchHead() at 19 percent error = %v, want nil", err)
		}
		if until, low := h.factory.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("factory Low() at 19 percent = (%v, %v), want (%v, true)", until, low, resetAt)
		}
		if until, low := h.view.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("view Low() at 19 percent = (%v, %v), want (%v, true)", until, low, resetAt)
		}
		h.clock.Advance(resetAt.Sub(h.clock.Now()))
		if until, low := h.factory.Low(); low || !until.IsZero() {
			t.Fatalf("Low() at reset = (%v, %v), want (zero, false)", until, low)
		}

		exhaustedReset := h.clock.Now().Add(3 * time.Minute)
		setQuota(100, 0, exhaustedReset)
		if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
			t.Fatalf("BranchHead() exhausting quota error = %v, want nil", err)
		}
		if until, paused := h.factory.Pause(); !paused || !until.Equal(exhaustedReset) {
			t.Fatalf("Pause() after exhaustion = (%v, %v), want (%v, true)", until, paused, exhaustedReset)
		}
		if until, low := h.factory.Low(); !low || !until.Equal(exhaustedReset) {
			t.Fatalf("Low() after exhaustion = (%v, %v), want (%v, true)", until, low, exhaustedReset)
		}
		before := requests.Load()
		_, err := h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("paused BranchHead error = %v, want rate-limited", err)
		}
		if requests.Load() != before {
			t.Fatalf("requests while paused = %d, want %d", requests.Load(), before)
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})
}

// TestFactoryTrainPauseAndLow checks Train reports primary and secondary block
// windows while requests wait, and tracks low quota without changing scheduling.
func TestFactoryTrainPauseAndLow(t *testing.T) {
	t.Run("secondary pause waits while blocking", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				w.Header().Set("Retry-After", "30")
				pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
		})
		start := h.clock.Now()
		wantUntil := start.Add(30 * time.Second)
		_, err := h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("rate-limited BranchHead error = %v, want rate-limited", err)
		}
		if until, paused := h.factory.Pause(); !paused || !until.Equal(wantUntil) {
			t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, wantUntil)
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits before next request = %v, want none", waits)
		}
		sha, err := h.factory.View("other").BranchHead(context.Background(), "main")
		if err != nil || sha != "ok" {
			t.Fatalf("BranchHead() after wait = (%q, %v), want (ok, nil)", sha, err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
		foundWait := false
		for _, wait := range h.after.recorded() {
			if wait == 30*time.Second {
				foundWait = true
			}
		}
		if !foundWait {
			t.Fatalf("waits = %v, want 30s", h.after.recorded())
		}
		if _, paused := h.factory.Pause(); paused {
			t.Fatal("Pause() = true after successful response")
		}
	})

	t.Run("primary exhaustion blocks until reset", func(t *testing.T) {
		var (
			mu        sync.Mutex
			remaining int64
			requests  atomic.Int32
		)
		start := time.Unix(1700000000, 0)
		resetAt := start.Add(5 * time.Minute)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			mu.Lock()
			rem := remaining
			mu.Unlock()
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", rem))
			w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", resetAt.Unix()))
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
		})
		if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
			t.Fatalf("BranchHead() exhausting quota error = %v, want nil", err)
		}
		if until, paused := h.factory.Pause(); !paused || !until.Equal(resetAt) {
			t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, resetAt)
		}
		if until, low := h.factory.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("Low() = (%v, %v), want (%v, true)", until, low, resetAt)
		}
		mu.Lock()
		remaining = 4999
		mu.Unlock()
		sha, err := h.factory.View("other").BranchHead(context.Background(), "main")
		if err != nil || sha != "ok" {
			t.Fatalf("BranchHead() after reset = (%q, %v), want (ok, nil)", sha, err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
		if _, paused := h.factory.Pause(); paused {
			t.Fatal("Pause() = true after reset")
		}
		if _, low := h.factory.Low(); low {
			t.Fatal("Low() = true after reset")
		}
	})

	t.Run("low quota tracked without changing scheduling", func(t *testing.T) {
		var (
			mu        sync.Mutex
			remaining int64
		)
		start := time.Unix(1700000000, 0)
		resetAt := start.Add(5 * time.Minute)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			rem := remaining
			mu.Unlock()
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", rem))
			w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", resetAt.Unix()))
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
		})
		mu.Lock()
		remaining = 1000
		mu.Unlock()
		if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
			t.Fatalf("BranchHead() at 20 percent error = %v, want nil", err)
		}
		if until, low := h.factory.Low(); low || !until.IsZero() {
			t.Fatalf("Low() at 20 percent = (%v, %v), want (zero, false)", until, low)
		}
		mu.Lock()
		remaining = 999
		mu.Unlock()
		if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
			t.Fatalf("BranchHead() at 19 percent error = %v, want nil", err)
		}
		if until, low := h.view.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("view Low() at 19 percent = (%v, %v), want (%v, true)", until, low, resetAt)
		}
		if _, err := h.factory.View("other").BranchHead(context.Background(), "main"); err != nil {
			t.Fatalf("BranchHead() while low error = %v, want nil", err)
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
		h.clock.Advance(5 * time.Minute)
		if until, low := h.factory.Low(); low || !until.IsZero() {
			t.Fatalf("Low() at reset = (%v, %v), want (zero, false)", until, low)
		}
	})
}
