package github

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/metrics"
)

type pipeTestSample struct {
	name    string
	labels  Labels
	seconds float64
}

type pipeTestRecorder struct {
	mu      sync.Mutex
	samples []pipeTestSample
}

func (r *pipeTestRecorder) RecordHistogram(name string, labels Labels, seconds float64) {
	copied := make(Labels, len(labels))
	for k, v := range labels {
		copied[k] = v
	}
	r.mu.Lock()
	r.samples = append(r.samples, pipeTestSample{name: name, labels: copied, seconds: seconds})
	r.mu.Unlock()
}

type mapAliasRecorder struct {
	mu      sync.Mutex
	samples []pipeTestSample
}

func (r *mapAliasRecorder) RecordHistogram(name string, labels map[string]string, seconds float64) {
	copied := make(map[string]string, len(labels))
	for k, v := range labels {
		copied[k] = v
	}
	r.mu.Lock()
	r.samples = append(r.samples, pipeTestSample{name: name, labels: copied, seconds: seconds})
	r.mu.Unlock()
}

func (r *mapAliasRecorder) snapshot() []pipeTestSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]pipeTestSample, len(r.samples))
	for i, sample := range r.samples {
		labels := make(Labels, len(sample.labels))
		for k, v := range sample.labels {
			labels[k] = v
		}
		out[i] = pipeTestSample{name: sample.name, labels: labels, seconds: sample.seconds}
	}
	return out
}

var (
	_ Recorder          = (*pipeTestRecorder)(nil)
	_ metrics.Recorder  = (*pipeTestRecorder)(nil)
	_ Recorder          = (*mapAliasRecorder)(nil)
	_ metrics.Recorder  = (*mapAliasRecorder)(nil)
	_ Recorder          = metrics.Recorder(nil)
	_ metrics.Recorder  = Recorder(nil)
	_ Labels            = metrics.Labels(nil)
	_ metrics.Labels    = Labels(nil)
	_ Labels            = (map[string]string)(nil)
	_ map[string]string = Labels(nil)
	_                   = func(r metrics.Recorder) Recorder { return r }
	_                   = func(r Recorder) metrics.Recorder { return r }
	_                   = func(l metrics.Labels) Labels { return l }
	_                   = func(l Labels) metrics.Labels { return l }
	_                   = func(l map[string]string) Labels { return l }
	_                   = func(l Labels) map[string]string { return l }
)

func (r *pipeTestRecorder) snapshot() []pipeTestSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]pipeTestSample, len(r.samples))
	for i, sample := range r.samples {
		labels := make(Labels, len(sample.labels))
		for k, v := range sample.labels {
			labels[k] = v
		}
		out[i] = pipeTestSample{name: sample.name, labels: labels, seconds: sample.seconds}
	}
	return out
}

const metricsTestRequestDurationName = "devflow_github_request_duration_seconds"

func metricsTestAssertSample(t *testing.T, sample pipeTestSample, method, outcome string, seconds float64) {
	t.Helper()
	if sample.name != metricsTestRequestDurationName {
		t.Fatalf("metric name = %q, want %q", sample.name, metricsTestRequestDurationName)
	}
	if sample.labels["method"] != method {
		t.Fatalf("method label = %q, want %q", sample.labels["method"], method)
	}
	if sample.labels["outcome"] != outcome {
		t.Fatalf("outcome label = %q, want %q", sample.labels["outcome"], outcome)
	}
	if len(sample.labels) != 2 {
		t.Fatalf("labels = %v, want exactly method and outcome", sample.labels)
	}
	if math.Abs(sample.seconds-seconds) > 1e-9 {
		t.Fatalf("duration = %v, want %v", sample.seconds, seconds)
	}
}

// TestRestRecorderTypesAliasMetrics checks Labels and Recorder are aliases of
// the shared metrics types so map-string recorders satisfy Config.Recorder.
func TestRestRecorderTypesAliasMetrics(t *testing.T) {
	if got, want := reflect.TypeOf((*Recorder)(nil)).Elem(), reflect.TypeOf((*metrics.Recorder)(nil)).Elem(); got != want {
		t.Fatalf("Recorder type = %s, want alias of %s", got, want)
	}
	if got, want := reflect.TypeOf(Labels(nil)), reflect.TypeOf(map[string]string(nil)); got != want {
		t.Fatalf("Labels type = %s, want alias of %s", got, want)
	}

	clock := newPipeTestClock()
	after := newPipeTestAfter(clock)
	rec := &mapAliasRecorder{}
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		clock.Advance(125 * time.Millisecond)
		pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
	}, func(cfg *Config) {
		cfg.Now = clock.Now
		cfg.After = after.After
		cfg.Recorder = rec
	})
	var out struct{ Value string }
	if err := h.view.getJSON(context.Background(), "BranchHead", "/ok", nil, false, &out); err != nil {
		t.Fatalf("getJSON() error = %v, want nil", err)
	}
	if out.Value != "ok" {
		t.Fatalf("getJSON() value = %q, want ok", out.Value)
	}
	samples := rec.snapshot()
	if len(samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(samples))
	}
	metricsTestAssertSample(t, samples[0], "BranchHead", "ok", 0.125)
}

// TestRestNilRecorderSkipsMetricsWithoutBehaviorChange checks a nil Config
// Recorder leaves success, error classification and payload parsing unchanged.
func TestRestNilRecorderSkipsMetricsWithoutBehaviorChange(t *testing.T) {
	type result struct {
		value string
		kind  Kind
		ok    bool
		err   error
	}
	run := func(t *testing.T, rec Recorder) result {
		t.Helper()
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ok" {
				clock.Advance(50 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
				return
			}
			clock.Advance(25 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"missing"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		if rec == nil && h.view.factory.recorder != nil {
			t.Fatalf("factory recorder = %v, want nil", h.view.factory.recorder)
		}
		if rec != nil && h.view.factory.recorder == nil {
			t.Fatal("factory recorder = nil, want supplied recorder")
		}
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "BranchHead", "/ok", nil, false, &out); err != nil {
			t.Fatalf("getJSON(/ok) error = %v, want nil", err)
		}
		err := h.view.getJSON(context.Background(), "CheckRuns", "/missing", nil, false, &out)
		kind, ok := KindOf(err)
		if !ok || kind != NotFound {
			t.Fatalf("getJSON(/missing) error = %v, want not-found", err)
		}
		return result{value: out.Value, kind: kind, ok: ok, err: err}
	}

	without := run(t, nil)
	rec := &pipeTestRecorder{}
	with := run(t, rec)
	if without.value != "ok" || without.value != with.value {
		t.Errorf("success value without recorder = %q, with recorder = %q, want ok", without.value, with.value)
	}
	if without.ok != with.ok || without.kind != with.kind || errorString(without.err) != errorString(with.err) {
		t.Errorf("error result without recorder = (%v, %q, %v), with recorder = (%v, %q, %v)",
			without.ok, without.kind, without.err, with.ok, with.kind, with.err)
	}
	if samples := rec.snapshot(); len(samples) != 2 {
		t.Fatalf("with-recorder samples = %d, want 2", len(samples))
	}
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestMetricsRequestDurationAndOutcomes checks histogram method, outcome, and
// injected duration for success, error, and 304 responses.
func TestMetricsRequestDurationAndOutcomes(t *testing.T) {
	t.Run("success and error outcomes", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ok" {
				clock.Advance(250 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
				return
			}
			clock.Advance(150 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"missing"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "BranchHead", "/ok", nil, false, &out); err != nil {
			t.Fatalf("getJSON(/ok) error = %v, want nil", err)
		}
		err := h.view.getJSON(context.Background(), "CheckRuns", "/missing", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("getJSON(/missing) error = %v, want not-found", err)
		}
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "ok", 0.25)
		metricsTestAssertSample(t, samples[1], "CheckRuns", "error", 0.15)
	})

	t.Run("304 outcome is ok", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-None-Match") == `"e1"` {
				clock.Advance(50 * time.Millisecond)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			clock.Advance(100 * time.Millisecond)
			w.Header().Set("ETag", `"e1"`)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		for i := 0; i < 2; i++ {
			if err := h.view.getJSON(context.Background(), "RequiredChecks", "/repos/owner/repo/branches/main/protection", nil, true, &out); err != nil {
				t.Fatalf("getJSON() call %d error = %v, want nil", i+1, err)
			}
		}
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "RequiredChecks", "ok", 0.1)
		metricsTestAssertSample(t, samples[1], "RequiredChecks", "ok", 0.05)
	})

	t.Run("frozen injected clock records zero duration", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "BranchHead", "/ok", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "ok", 0)
	})

	t.Run("CompareCommits success records ok outcome", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			clock.Advance(50 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusOK, `{"status":"ahead","commits":[],"files":[]}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		relation, err := h.view.CompareCommits(context.Background(),
			"1111111111111111111111111111111111111111",
			"2222222222222222222222222222222222222222")
		if err != nil {
			t.Fatalf("CompareCommits() error = %v, want nil", err)
		}
		if relation != CommitAhead {
			t.Fatalf("CompareCommits() = %q, want %q", relation, CommitAhead)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "CompareCommits", "ok", 0.05)
	})
}

// TestMetricsRequiredChecksNotDeclared checks RequiredChecks source-not-declared
// fallbacks record not_declared while permission and other requests keep error.
func TestMetricsRequiredChecksNotDeclared(t *testing.T) {
	const (
		protectionPath = "/repos/owner/repo/branches/main/protection"
		rulesetPath    = "/repos/owner/repo/rules/branches/main"
		planLimited    = `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`
	)

	t.Run("branch protection 404 records not_declared and ruleset ok", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case protectionPath:
				clock.Advance(100 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Branch not protected"}`)
			case rulesetPath:
				clock.Advance(50 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusOK, `{"rules":[{"type":"creation","parameters":{}}]}`)
			default:
				pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
			}
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		got, err := h.view.RequiredChecks(context.Background(), "main")
		if err != nil {
			t.Fatalf("RequiredChecks() error = %v, want nil", err)
		}
		if !got.All || len(got.Checks) != 0 {
			t.Fatalf("RequiredChecks() = %#v, want All=true with no checks", got)
		}
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "RequiredChecks", "not_declared", 0.1)
		metricsTestAssertSample(t, samples[1], "RequiredChecks", "ok", 0.05)
		for i, sample := range samples {
			if sample.labels["outcome"] == "error" {
				t.Fatalf("sample %d outcome = error, want no error sample", i)
			}
		}
	})

	t.Run("ruleset plan-unavailable 403 records not_declared", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case protectionPath:
				clock.Advance(100 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusOK, `{"required_status_checks":{}}`)
			case rulesetPath:
				clock.Advance(50 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusForbidden, planLimited)
			default:
				pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
			}
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		got, err := h.view.RequiredChecks(context.Background(), "main")
		if err != nil {
			t.Fatalf("RequiredChecks() error = %v, want nil", err)
		}
		if !got.All || len(got.Checks) != 0 {
			t.Fatalf("RequiredChecks() = %#v, want All=true with no checks", got)
		}
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "RequiredChecks", "ok", 0.1)
		metricsTestAssertSample(t, samples[1], "RequiredChecks", "not_declared", 0.05)
	})

	t.Run("permission 403 records error", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case protectionPath:
				clock.Advance(100 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusOK, `{"required_status_checks":{}}`)
			case rulesetPath:
				clock.Advance(50 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusForbidden, `{"message":"Resource not accessible by integration"}`)
			default:
				pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
			}
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		_, err := h.view.RequiredChecks(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("RequiredChecks() error = %v, want auth", err)
		}
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "RequiredChecks", "ok", 0.1)
		metricsTestAssertSample(t, samples[1], "RequiredChecks", "error", 0.05)
	})

	t.Run("branch head 404 records error", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			clock.Advance(75 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		_, err := h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("BranchHead() error = %v, want not-found", err)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "error", 0.075)
	})
}

// The catalog-backed recorder test for RequiredChecks outcome=not_declared
// (TestMetricsRequiredChecksNotDeclaredRealRecorder in the reference client)
// is deferred to task 3's metrics adapter because this package does not yet
// ship a production Recorder implementation. The not_declared label path is
// covered with the local test Recorder in TestMetricsRequiredChecksNotDeclared.

// TestMetricsRetriesPagesAndWrite checks every retry, page, and write request is
// recorded with the public method name and its own duration.
func TestMetricsRetriesPagesAndWrite(t *testing.T) {
	t.Run("retry attempts exclude backoff wait", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				clock.Advance(100 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
				return
			}
			clock.Advance(200 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "WorkflowRuns", "/repos/owner/repo/actions/runs", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "WorkflowRuns", "error", 0.1)
		metricsTestAssertSample(t, samples[1], "WorkflowRuns", "ok", 0.2)
	})

	t.Run("pagination records each page", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				clock.Advance(150 * time.Millisecond)
				pipeTestWriteJSON(w, http.StatusOK, `page-two`)
				return
			}
			clock.Advance(100 * time.Millisecond)
			w.Header().Set("Link", `</repos/owner/repo/commits/abc/check-runs?page=2>; rel="next"`)
			pipeTestWriteJSON(w, http.StatusOK, `page-one`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		err := h.view.listJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, func([]byte) error {
			return nil
		})
		if err != nil {
			t.Fatalf("listJSON() error = %v, want nil", err)
		}
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "CheckRuns", "ok", 0.1)
		metricsTestAssertSample(t, samples[1], "CheckRuns", "ok", 0.15)
	})

	t.Run("doWrite uses public method name", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			clock.Advance(50 * time.Millisecond)
			w.WriteHeader(http.StatusNoContent)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		resp, err := h.view.doWrite(context.Background(), "CloseCheckRequest", http.MethodPatch,
			"/repos/owner/repo/pulls/7", nil, map[string]string{"state": "closed"}, true)
		if err != nil {
			t.Fatalf("doWrite() error = %v, want nil", err)
		}
		if resp.Status != http.StatusNoContent {
			t.Fatalf("doWrite() status = %d, want 204", resp.Status)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "CloseCheckRequest", "ok", 0.05)
	})
}

// TestMetricsGateWaitAndBudget checks gate waits and budget rejections are not
// counted in request durations.
func TestMetricsGateWaitAndBudget(t *testing.T) {
	t.Run("gate wait excluded", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				clock.Advance(100 * time.Millisecond)
				w.Header().Set("Retry-After", "30")
				pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"rate limited"}`)
				return
			}
			clock.Advance(100 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("first getJSON() error = %v, want rate-limited", err)
		}
		if err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out); err != nil {
			t.Fatalf("second getJSON() error = %v, want nil", err)
		}
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "error", 0.1)
		metricsTestAssertSample(t, samples[1], "BranchHead", "ok", 0.1)
	})

	t.Run("budget rejection not recorded", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			clock.Advance(50 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
			cfg.Budget = Budget{perTick: 1, limit: 1000, reserve: 10}
		})
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out); err != nil {
			t.Fatalf("first getJSON() error = %v, want nil", err)
		}
		err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("second getJSON() error = %v, want rate-limited", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "ok", 0.05)
	})
}

// TestMetricsJobLogRedirectChain checks a JobLog redirect chain records one
// sample covering the whole chain.
func TestMetricsJobLogRedirectChain(t *testing.T) {
	clock := newPipeTestClock()
	after := newPipeTestAfter(clock)
	rec := &pipeTestRecorder{}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clock.Advance(200 * time.Millisecond)
		_, _ = w.Write([]byte("0123456789"))
	}))
	t.Cleanup(target.Close)
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		clock.Advance(100 * time.Millisecond)
		http.Redirect(w, r, target.URL+"/tail", http.StatusFound)
	}, func(cfg *Config) {
		cfg.Now = clock.Now
		cfg.After = after.After
		cfg.Recorder = rec
	})
	text, err := h.view.getTail(context.Background(), "JobLog", "/repos/owner/repo/actions/jobs/1/logs", 4)
	if err != nil {
		t.Fatalf("getTail() error = %v, want nil", err)
	}
	if text != "6789" {
		t.Fatalf("getTail() text = %q, want 6789", text)
	}
	samples := rec.snapshot()
	if len(samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(samples))
	}
	metricsTestAssertSample(t, samples[0], "JobLog", "ok", 0.3)
}

// TestMetricsJobLogRedirectChainError checks a failed JobLog redirect records one error sample while observing the redirect hop.
func TestMetricsJobLogRedirectChainError(t *testing.T) {
	clock := newPipeTestClock()
	after := newPipeTestAfter(clock)
	rec := &pipeTestRecorder{}
	resetAt := time.Unix(1700003600, 0)
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		clock.Advance(100 * time.Millisecond)
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4321")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
		w.WriteHeader(http.StatusFound)
	}, func(cfg *Config) {
		cfg.Now = clock.Now
		cfg.After = after.After
		cfg.Recorder = rec
	})
	_, err := h.view.getTail(context.Background(), "JobLog", "/repos/owner/repo/actions/jobs/1/logs", 4)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
		t.Fatalf("getTail() error = %v, want github *Error with status 302", err)
	}
	if !strings.Contains(apiErr.Message, "missing Location") {
		t.Fatalf("message = %q, want missing Location", apiErr.Message)
	}
	samples := rec.snapshot()
	if len(samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(samples))
	}
	metricsTestAssertSample(t, samples[0], "JobLog", "error", 0.1)
	h.factory.admission.mu.Lock()
	remaining := h.factory.admission.remaining
	gateReset := h.factory.admission.resetAt
	h.factory.admission.mu.Unlock()
	if remaining != 4321 || !gateReset.Equal(resetAt) {
		t.Fatalf("gate remaining/resetAt = %d/%v, want 4321/%v", remaining, gateReset, resetAt)
	}
}

// TestMetricsTransportErrorAndNilRecorder checks transport failures record an
// error sample and a nil recorder skips recording.
func TestMetricsTransportErrorAndNilRecorder(t *testing.T) {
	t.Run("transport error outcome", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
				clock.Advance(40 * time.Millisecond)
				return nil, errors.New("dial failed")
			})}
		})
		var out map[string]any
		err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("getJSON() error = %v, want github-error", err)
		}
		samples := rec.snapshot()
		if len(samples) != 3 {
			t.Fatalf("samples = %d, want 3 attempts", len(samples))
		}
		for i, sample := range samples {
			if sample.name != githubRequestDurationMetric || sample.labels["method"] != "CheckRuns" || sample.labels["outcome"] != "error" {
				t.Fatalf("sample %d = %+v, want CheckRuns error metric", i, sample)
			}
			metricsTestAssertSample(t, sample, "CheckRuns", "error", 0.04)
		}
	})

	t.Run("nil recorder skips", func(t *testing.T) {
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, nil)
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "BranchHead", "/ok", nil, false, &out); err != nil {
			t.Fatalf("getJSON() with nil recorder error = %v, want nil", err)
		}
	})
}

func metricsTestAssertNoToken(t *testing.T, sample pipeTestSample, token string) {
	t.Helper()
	if strings.Contains(sample.name, token) {
		t.Fatalf("metric name %q contains token %q", sample.name, token)
	}
	if len(sample.labels) != 2 {
		t.Fatalf("labels = %v, want method and outcome only", sample.labels)
	}
	for key, value := range sample.labels {
		if strings.Contains(key, token) || strings.Contains(value, token) {
			t.Fatalf("label %q=%q contains token %q", key, value, token)
		}
	}
}

func TestMetricsRestAliasDirectAssignments(t *testing.T) {
	if githubRequestDurationMetric != metricsTestRequestDurationName {
		t.Fatalf("metric name constant = %q, want %q", githubRequestDurationMetric, metricsTestRequestDurationName)
	}
	sharedLabels := metrics.Labels{"method": "BranchHead", "outcome": "ok"}
	labels := sharedLabels
	plain := labels
	roundTrip := plain

	sharedRecorder := metrics.Recorder(&pipeTestRecorder{})
	restRecorder := sharedRecorder
	back := restRecorder

	if len(roundTrip) != 2 || roundTrip["method"] != "BranchHead" || roundTrip["outcome"] != "ok" {
		t.Errorf("labels round trip = %v, want BranchHead/ok", roundTrip)
	}
	if restRecorder != sharedRecorder || back != sharedRecorder {
		t.Error("recorder alias assignments did not preserve the same value")
	}
}

func TestMetricsNoopRecorderInjected(t *testing.T) {
	noop, reader := metrics.NewNoop()
	shared := noop
	restRecorder := shared
	clock := newPipeTestClock()
	after := newPipeTestAfter(clock)
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			clock.Advance(40 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
			return
		}
		clock.Advance(20 * time.Millisecond)
		pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"missing"}`)
	}, func(cfg *Config) {
		cfg.Now = clock.Now
		cfg.After = after.After
		cfg.Recorder = restRecorder
	})
	recorder := h.view.factory.recorder
	if recorder == nil {
		t.Fatal("factory recorder = nil, want metrics noop recorder")
	}
	recorder.RecordHistogram(metricsTestRequestDurationName, Labels{
		"method": "BranchHead", "outcome": "ok",
	}, 0.3)

	var out struct{ Value string }
	if err := h.view.getJSON(context.Background(), "BranchHead", "/ok", nil, false, &out); err != nil {
		t.Fatalf("getJSON(/ok) error = %v, want nil", err)
	}
	err := h.view.getJSON(context.Background(), "CheckRuns", "/missing", nil, false, &out)
	if kind, ok := KindOf(err); !ok || kind != NotFound {
		t.Fatalf("getJSON(/missing) error = %v, want not-found", err)
	}
	if got := reader.Histograms(); got == nil || len(got) != 0 {
		t.Fatalf("histograms = %v, want empty slice", got)
	}
}

func TestMetricsNegativeDurationClampsToZero(t *testing.T) {
	t.Run("success response after backwards clock", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			clock.Advance(-150 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "BranchHead", "/ok", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "ok", 0)
	})

	t.Run("error response after backwards clock", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			clock.Advance(-2 * time.Hour)
			pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"missing"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		err := h.view.getJSON(context.Background(), "CheckRuns", "/missing", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("getJSON() error = %v, want not-found", err)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "CheckRuns", "error", 0)
	})

	t.Run("direct timer finish keeps finite non-negative duration", func(t *testing.T) {
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.Recorder = rec
		})
		base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		requestTimer{view: h.view, method: "BranchHead", start: base.Add(time.Hour)}.finishOutcome("ok", base)
		requestTimer{view: h.view, method: "BranchHead", start: time.Time{}}.finishOutcome(
			"ok", time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC))
		samples := rec.snapshot()
		if len(samples) != 2 {
			t.Fatalf("samples = %d, want 2", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "ok", 0)
		for i, sample := range samples {
			if math.IsNaN(sample.seconds) || math.IsInf(sample.seconds, 0) || sample.seconds < 0 {
				t.Errorf("sample %d duration = %v, want finite non-negative", i, sample.seconds)
			}
		}
	})
}

func TestMetricsDoNotLeakTokenOrDuplicateSample(t *testing.T) {
	const token = "ghp_metricsSecretToken98765"

	t.Run("success with static token", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			clock.Advance(80 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Token = token
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "BranchHead", "/ok", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1 request sample", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "ok", 0.08)
		metricsTestAssertNoToken(t, samples[0], token)
	})

	t.Run("error with token source", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			clock.Advance(50 * time.Millisecond)
			pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"missing"}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Token = ""
			cfg.TokenSource = pipeTestTokenSourceFunc(func(context.Context) (string, error) {
				return token, nil
			})
			cfg.Recorder = rec
		})
		var out struct{ Value string }
		err := h.view.getJSON(context.Background(), "CheckRuns", "/missing", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("getJSON() error = %v, want not-found", err)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("samples = %d, want 1 request sample", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "CheckRuns", "error", 0.05)
		metricsTestAssertNoToken(t, samples[0], token)
	})

	t.Run("transport errors with token source", func(t *testing.T) {
		clock := newPipeTestClock()
		after := newPipeTestAfter(clock)
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.Now = clock.Now
			cfg.After = after.After
			cfg.Token = ""
			cfg.TokenSource = pipeTestTokenSourceFunc(func(context.Context) (string, error) {
				return token, nil
			})
			cfg.Recorder = rec
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
				clock.Advance(40 * time.Millisecond)
				return nil, errors.New("dial failed")
			})}
		})
		var out map[string]any
		err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("getJSON() error = %v, want github-error", err)
		}
		samples := rec.snapshot()
		if len(samples) != 3 {
			t.Fatalf("samples = %d, want 3 attempts", len(samples))
		}
		for _, sample := range samples {
			metricsTestAssertSample(t, sample, "CheckRuns", "error", 0.04)
			metricsTestAssertNoToken(t, sample, token)
		}
	})
}

// TestPolicyMetrics checks request histograms for both named policies keep the
// per-attempt sample counts, exclude backoff and gate waits, and record no
// sample for ExternalRead fast-fail calls.
func TestPolicyMetrics(t *testing.T) {
	t.Run("retry attempts recorded per policy", func(t *testing.T) {
		cases := []struct {
			name        string
			policy      Policy
			wantSamples int
			wantWaits   []time.Duration
		}{
			{name: "external read single attempt", policy: ExternalReadPolicy(), wantSamples: 1},
			{name: "train retries every attempt", policy: TrainPolicy(), wantSamples: 3, wantWaits: []time.Duration{time.Second, 2 * time.Second}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				clock := newPipeTestClock()
				after := newPipeTestAfter(clock)
				rec := &pipeTestRecorder{}
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					clock.Advance(100 * time.Millisecond)
					pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
				}, func(cfg *Config) {
					cfg.Policy = tc.policy
					cfg.Now = clock.Now
					cfg.After = after.After
					cfg.Recorder = rec
				})
				policyMatrixFixJitter(h.factory)
				var out map[string]any
				err := h.view.getJSON(context.Background(), "CheckRuns", policyMatrixChecksPath, nil, false, &out)
				if kind, ok := KindOf(err); !ok || kind != GitHub {
					t.Fatalf("getJSON() error = %v, want github-error", err)
				}
				if got := int(requests.Load()); got != tc.wantSamples {
					t.Fatalf("requests = %d, want %d", got, tc.wantSamples)
				}
				samples := rec.snapshot()
				if len(samples) != tc.wantSamples {
					t.Fatalf("samples = %d, want %d", len(samples), tc.wantSamples)
				}
				for _, sample := range samples {
					metricsTestAssertSample(t, sample, "CheckRuns", "error", 0.1)
				}
				policyMatrixAssertWaits(t, after.recorded(), tc.wantWaits)
			})
		}
	})

	t.Run("rate limit wait and fast fail sample accounting", func(t *testing.T) {
		cases := []struct {
			name       string
			policy     Policy
			retryAfter string
			advance    time.Duration
			wantWaits  []time.Duration
		}{
			{name: "external read fast fails after first sample", policy: ExternalReadPolicy(), retryAfter: "60", advance: 60 * time.Second},
			{name: "train excludes gate wait from samples", policy: TrainPolicy(), retryAfter: "30", wantWaits: []time.Duration{30 * time.Second}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				clock := newPipeTestClock()
				after := newPipeTestAfter(clock)
				rec := &pipeTestRecorder{}
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					n := requests.Add(1)
					clock.Advance(100 * time.Millisecond)
					if n == 1 {
						w.Header().Set("Retry-After", tc.retryAfter)
						pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
						return
					}
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) {
					cfg.Policy = tc.policy
					cfg.Now = clock.Now
					cfg.After = after.After
					cfg.Recorder = rec
				})
				if _, err := h.view.BranchHead(context.Background(), "main"); err == nil {
					t.Fatal("first BranchHead() error = nil, want rate-limited")
				}
				sha, err := h.view.BranchHead(context.Background(), "main")
				if tc.policy.kind == policyExternalRead {
					if kind, ok := KindOf(err); !ok || kind != RateLimited {
						t.Fatalf("paused BranchHead() error = %v, want rate-limited", err)
					}
					if requests.Load() != 1 {
						t.Fatalf("requests while paused = %d, want 1", requests.Load())
					}
					clock.Advance(tc.advance)
					sha, err = h.view.BranchHead(context.Background(), "main")
				}
				if err != nil || sha != "ok" {
					t.Fatalf("recovered BranchHead() = (%q, %v), want (ok, nil)", sha, err)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests = %d, want 2", requests.Load())
				}
				samples := rec.snapshot()
				if len(samples) != 2 {
					t.Fatalf("samples = %d, want 2", len(samples))
				}
				metricsTestAssertSample(t, samples[0], "BranchHead", "error", 0.1)
				metricsTestAssertSample(t, samples[1], "BranchHead", "ok", 0.1)
				policyMatrixAssertWaits(t, after.recorded(), tc.wantWaits)
			})
		}
	})
}
