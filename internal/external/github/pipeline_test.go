package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pipeTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newPipeTestClock() *pipeTestClock {
	return &pipeTestClock{now: time.Unix(1700000000, 0)}
}

func (c *pipeTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *pipeTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type pipeTestAfter struct {
	mu    sync.Mutex
	clock *pipeTestClock
	calls []time.Duration
}

func newPipeTestAfter(clock *pipeTestClock) *pipeTestAfter {
	return &pipeTestAfter{clock: clock}
}

func (a *pipeTestAfter) After(d time.Duration) <-chan time.Time {
	a.clock.Advance(d)
	a.mu.Lock()
	a.calls = append(a.calls, d)
	a.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- a.clock.Now()
	return ch
}

func (a *pipeTestAfter) recorded() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]time.Duration(nil), a.calls...)
}

type pipeTestTokenSourceFunc func(context.Context) (string, error)

func (f pipeTestTokenSourceFunc) Token(ctx context.Context) (string, error) {
	return f(ctx)
}

type pipeTestRoundTripper func(*http.Request) (*http.Response, error)

func (f pipeTestRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type pipeTestTimeoutError struct{}

func (pipeTestTimeoutError) Error() string   { return "i/o timeout" }
func (pipeTestTimeoutError) Timeout() bool   { return true }
func (pipeTestTimeoutError) Temporary() bool { return true }

type pipeTestTruncatedBody struct {
	data []byte
}

func (b *pipeTestTruncatedBody) Read(p []byte) (int, error) {
	if len(b.data) > 0 {
		n := copy(p, b.data)
		b.data = b.data[n:]
		return n, nil
	}
	return 0, io.ErrUnexpectedEOF
}

func (b *pipeTestTruncatedBody) Close() error { return nil }

type pipeTestTimeoutBody struct{}

func (pipeTestTimeoutBody) Read([]byte) (int, error) { return 0, pipeTestTimeoutError{} }
func (pipeTestTimeoutBody) Close() error             { return nil }

type pipeTestBlockingBody struct {
	ctx     context.Context
	started chan struct{}
	once    sync.Once
}

func (b *pipeTestBlockingBody) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *pipeTestBlockingBody) Close() error { return nil }

type pipeTestDeadlineContext struct {
	mu   sync.Mutex
	done chan struct{}
	err  error
}

func newPipeTestDeadlineContext() *pipeTestDeadlineContext {
	return &pipeTestDeadlineContext{done: make(chan struct{})}
}

func (c *pipeTestDeadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *pipeTestDeadlineContext) Done() <-chan struct{}       { return c.done }

func (c *pipeTestDeadlineContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *pipeTestDeadlineContext) Value(any) any { return nil }

func (c *pipeTestDeadlineContext) expire() {
	c.mu.Lock()
	if c.err == nil {
		c.err = context.DeadlineExceeded
		close(c.done)
	}
	c.mu.Unlock()
}

type pipeTestChunkReader struct {
	chunks [][]byte
}

func (r *pipeTestChunkReader) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, io.EOF
	}
	chunk := r.chunks[0]
	n := copy(p, chunk)
	if n == len(chunk) {
		r.chunks = r.chunks[1:]
	} else {
		r.chunks[0] = chunk[n:]
	}
	return n, nil
}

type pipeTestHarness struct {
	clock   *pipeTestClock
	after   *pipeTestAfter
	factory *factory
	view    *clientView
	server  *httptest.Server
}

func newPipeTestHarness(t *testing.T, handler http.HandlerFunc, mutate func(*Config)) *pipeTestHarness {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	clock := newPipeTestClock()
	after := newPipeTestAfter(clock)
	cfg := Config{
		Owner:   "owner",
		Repo:    "repo",
		BaseURL: server.URL,
		Token:   "secret-token",
		Now:     clock.Now,
		After:   after.After,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	f, err := New(cfg)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	fac, ok := f.(*factory)
	if !ok {
		t.Fatalf("New() returned %T, want *factory", f)
	}
	view, ok := fac.View("main").(*clientView)
	if !ok {
		t.Fatalf("View() returned %T, want *clientView", fac.View("main"))
	}
	return &pipeTestHarness{clock: clock, after: after, factory: fac, view: view, server: server}
}

type pipeTestSeen struct {
	method string
	path   string
	query  string
	header http.Header
	body   string
}

func pipeTestCapture(r *http.Request) pipeTestSeen {
	body, _ := io.ReadAll(r.Body)
	return pipeTestSeen{
		method: r.Method,
		path:   r.URL.Path,
		query:  r.URL.RawQuery,
		header: r.Header.Clone(),
		body:   string(body),
	}
}

func pipeTestWriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// TestPipelineHeadersAndTokenRotation checks the fixed request headers and that
// every request reads the current token from the source.
func TestPipelineHeadersAndTokenRotation(t *testing.T) {
	var (
		mu     sync.Mutex
		seen   []pipeTestSeen
		tokens = []string{"token-one", "token-two"}
		index  atomic.Int32
	)
	handler := func(w http.ResponseWriter, r *http.Request) {
		captured := pipeTestCapture(r)
		mu.Lock()
		seen = append(seen, captured)
		mu.Unlock()
		pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
	}
	h := newPipeTestHarness(t, handler, func(cfg *Config) {
		cfg.Token = ""
		cfg.TokenSource = pipeTestTokenSourceFunc(func(context.Context) (string, error) {
			i := int(index.Add(1)) - 1
			if i >= len(tokens) {
				i = len(tokens) - 1
			}
			return tokens[i], nil
		})
	})
	for i := 0; i < 2; i++ {
		var out map[string]bool
		if err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out); err != nil {
			t.Fatalf("getJSON() call %d error = %v, want nil", i+1, err)
		}
	}
	mu.Lock()
	got := append([]pipeTestSeen(nil), seen...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("requests = %d, want 2", len(got))
	}
	wantAuth := []string{"Bearer token-one", "Bearer token-two"}
	for i, req := range got {
		if req.header.Get("Accept") != "application/vnd.github+json" {
			t.Errorf("request %d Accept = %q, want application/vnd.github+json", i+1, req.header.Get("Accept"))
		}
		if req.header.Get("Authorization") != wantAuth[i] {
			t.Errorf("request %d Authorization = %q, want %q", i+1, req.header.Get("Authorization"), wantAuth[i])
		}
		if req.header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Errorf("request %d X-GitHub-Api-Version = %q, want 2022-11-28", i+1, req.header.Get("X-GitHub-Api-Version"))
		}
		if req.header.Get("User-Agent") != "devflow" {
			t.Errorf("request %d User-Agent = %q, want devflow", i+1, req.header.Get("User-Agent"))
		}
	}
}

// TestPipelineTokenFailure checks token source errors and empty tokens fail as
// auth without sending requests or leaking the source error.
func TestPipelineTokenFailure(t *testing.T) {
	cases := []struct {
		name   string
		source TokenSource
	}{
		{
			name: "source error",
			source: pipeTestTokenSourceFunc(func(context.Context) (string, error) {
				return "", errors.New("upstream-secret-token failure")
			}),
		},
		{
			name: "empty token",
			source: pipeTestTokenSourceFunc(func(context.Context) (string, error) {
				return "", nil
			}),
		},
		{
			name: "blank token",
			source: pipeTestTokenSourceFunc(func(context.Context) (string, error) {
				return "   ", nil
			}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusOK, `{}`)
			}, func(cfg *Config) {
				cfg.Token = ""
				cfg.TokenSource = tc.source
			})
			var out map[string]any
			err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, true, &out)
			if err == nil {
				t.Fatal("getJSON() error = nil, want auth error")
			}
			kind, ok := KindOf(err)
			if !ok || kind != Auth {
				t.Fatalf("KindOf(%v) = (%q, %v), want auth", err, kind, ok)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error %T does not contain *Error", err)
			}
			if apiErr.Status != 0 {
				t.Fatalf("auth error Status = %d, want 0", apiErr.Status)
			}
			if strings.Contains(err.Error(), "upstream-secret-token") || strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("auth error leaks source detail: %q", err.Error())
			}
			if requests.Load() != 0 {
				t.Fatalf("requests = %d, want 0", requests.Load())
			}
			if h.view.tick.count() != 0 {
				t.Fatalf("tick count = %d, want 0", h.view.tick.count())
			}
		})
	}

	t.Run("write unattempted auth failure is not unknown", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.Token = ""
			cfg.TokenSource = pipeTestTokenSourceFunc(func(context.Context) (string, error) {
				return "", errors.New("refresh failed for upstream-secret-token")
			})
		})
		err := h.view.UpdateRef(context.Background(), "main", strings.Repeat("1", 40))
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != Auth || apiErr.Status != 0 {
			t.Fatalf("UpdateRef() error = %#v, want auth status 0", err)
		}
		if apiErr.MayHaveSucceeded {
			t.Fatal("UpdateRef() MayHaveSucceeded = true, want false on unattempted attempt")
		}
		if strings.Contains(err.Error(), "upstream-secret-token") {
			t.Fatalf("error %q leaks source detail", err.Error())
		}
		if requests.Load() != 0 {
			t.Fatalf("requests = %d, want 0", requests.Load())
		}
	})

	t.Run("source caller-ended error stays caller-ended", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.Token = ""
			cfg.TokenSource = pipeTestTokenSourceFunc(func(context.Context) (string, error) {
				return "", fmt.Errorf("caller ended before GitHub login credentials were obtained: %w", context.Canceled)
			})
		})
		_, err := h.view.BranchHead(context.Background(), "main")
		if err == nil {
			t.Fatal("BranchHead() error = nil, want caller-ended error")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want errors.Is context.Canceled", err)
		}
		var apiErr *Error
		if errors.As(err, &apiErr) {
			t.Fatalf("error = %#v, want no *Error", apiErr)
		}
		if kind, ok := KindOf(err); ok {
			t.Fatalf("KindOf(%v) = (%q, %v), want no rest error kind", err, kind, ok)
		}
		if requests.Load() != 0 {
			t.Fatalf("requests = %d, want 0", requests.Load())
		}
	})
}

// TestPipelineErrorRedaction checks tokens never appear in classified errors or
// cache keys.
func TestPipelineErrorRedaction(t *testing.T) {
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		pipeTestWriteJSON(w, http.StatusUnauthorized, `{"message":"bad credentials secret-token"}`)
	}, nil)
	var out map[string]any
	err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, true, &out)
	if err == nil {
		t.Fatal("getJSON() error = nil, want auth error")
	}
	kind, ok := KindOf(err)
	if !ok || kind != Auth {
		t.Fatalf("KindOf(%v) = (%q, %v), want auth", err, kind, ok)
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error %q contains raw token", err.Error())
	}
	if !strings.Contains(err.Error(), "[masked]") {
		t.Fatalf("error %q does not contain [masked] placeholder", err.Error())
	}

	h2 := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"e1"`)
		pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
	}, nil)
	var decoded struct{ Value string }
	if err := h2.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, true, &decoded); err != nil {
		t.Fatalf("getJSON() error = %v, want nil", err)
	}
	h2.factory.cache.mu.Lock()
	defer h2.factory.cache.mu.Unlock()
	if len(h2.factory.cache.items) != 1 {
		t.Fatalf("cache entries = %d, want 1", len(h2.factory.cache.items))
	}
	for key := range h2.factory.cache.items {
		if strings.Contains(key, "secret-token") {
			t.Fatalf("cache key %q contains raw token", key)
		}
	}
}

// TestPipelineRequestTimeout checks a transport timeout is retried three times and ends as github-error without a status.
func TestPipelineRequestTimeout(t *testing.T) {
	var (
		attempts     atomic.Int32
		deadlineOK   atomic.Bool
		deadlineSeen atomic.Int64
	)
	const requestTimeout = 5 * time.Second
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		pipeTestWriteJSON(w, http.StatusInternalServerError, `{}`)
	}, func(cfg *Config) {
		cfg.RequestTimeout = requestTimeout
		cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
			attempts.Add(1)
			if deadline, ok := req.Context().Deadline(); ok {
				deadlineOK.Store(true)
				deadlineSeen.Store(int64(time.Until(deadline)))
			}
			return nil, pipeTestTimeoutError{}
		})}
	})
	var out map[string]any
	err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out)
	if err == nil {
		t.Fatal("getJSON() error = nil, want timeout error")
	}
	kind, ok := KindOf(err)
	if !ok || kind != GitHub {
		t.Fatalf("KindOf(%v) = (%q, %v), want github-error", err, kind, ok)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %T does not contain *Error", err)
	}
	if apiErr.Status != 0 {
		t.Fatalf("timeout Status = %d, want 0", apiErr.Status)
	}
	if attempts.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", attempts.Load())
	}
	if !deadlineOK.Load() {
		t.Fatal("request context had no deadline")
	}
	if remaining := time.Duration(deadlineSeen.Load()); remaining <= 0 || remaining > requestTimeout {
		t.Fatalf("request deadline remaining = %v, want within (0, %v]", remaining, requestTimeout)
	}
}

// TestPipelineBodyReadFailurePreservesStatus checks truncated error responses keep their status classification and gate update.
func TestPipelineBodyReadFailurePreservesStatus(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		wantKind  Kind
		wantRetry time.Duration
		body      string
		headers   func(http.Header)
	}{
		{
			name:      "truncated 429",
			status:    http.StatusTooManyRequests,
			wantKind:  RateLimited,
			wantRetry: 30 * time.Second,
			body:      `{"message":"rate limit secret-token`,
			headers: func(h http.Header) {
				h.Set("Retry-After", "30")
				h.Set("X-RateLimit-Limit", "5000")
				h.Set("X-RateLimit-Remaining", "4000")
				h.Set("X-RateLimit-Reset", strconv.FormatInt(time.Unix(1700003600, 0).Unix(), 10))
			},
		},
		{
			name:     "truncated 401",
			status:   http.StatusUnauthorized,
			wantKind: Auth,
			body:     `{"message":"bad credentials secret-token`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			headers := http.Header{}
			headers.Set("Content-Type", "application/json")
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				pipeTestWriteJSON(w, http.StatusOK, `{}`)
			}, func(cfg *Config) {
				cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
					attempts.Add(1)
					if tc.headers != nil {
						tc.headers(headers)
					}
					return &http.Response{
						StatusCode: tc.status,
						Status:     http.StatusText(tc.status),
						Header:     headers.Clone(),
						Body:       &pipeTestTruncatedBody{data: []byte(tc.body)},
						Request:    req,
					}, nil
				})}
			})
			var out map[string]any
			err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
			if err == nil {
				t.Fatal("getJSON() error = nil, want classified error")
			}
			if kind, ok := KindOf(err); !ok || kind != tc.wantKind {
				t.Fatalf("error = %v, want kind %s", err, tc.wantKind)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Status != tc.status {
				t.Fatalf("error status = %v, want %d", err, tc.status)
			}
			if strings.Contains(err.Error(), "secret-token") || strings.Contains(apiErr.Message, "secret-token") {
				t.Fatalf("error %q leaked token", err.Error())
			}
			if attempts.Load() != 1 {
				t.Fatalf("attempts = %d, want 1", attempts.Load())
			}
			h.factory.admission.mu.Lock()
			secondaryUntil := h.factory.admission.secondaryUntil
			resetPending := h.factory.admission.resetPending
			backoffAttempt := h.factory.admission.backoffAttempt
			h.factory.admission.mu.Unlock()
			if resetPending {
				t.Fatal("gate marked reset pending from truncated non-exhausted response")
			}
			if backoffAttempt != 0 {
				t.Fatalf("gate backoffAttempt = %d, want 0", backoffAttempt)
			}
			if tc.wantRetry > 0 {
				want := h.clock.Now().Add(tc.wantRetry)
				if !secondaryUntil.Equal(want) {
					t.Fatalf("gate secondaryUntil = %v, want %v", secondaryUntil, want)
				}
				if apiErr.RetryAfter != tc.wantRetry {
					t.Fatalf("RetryAfter = %v, want %v", apiErr.RetryAfter, tc.wantRetry)
				}
				if apiErr.ResetAt.IsZero() {
					t.Fatal("ResetAt = zero, want reset header")
				}
			} else if !secondaryUntil.IsZero() {
				t.Fatalf("gate secondaryUntil = %v, want zero", secondaryUntil)
			}
		})
	}
}

// TestPipelineBodyReadFailureRetries checks response body read failures retry three times with backoff and preserve their status.
func TestPipelineBodyReadFailureRetries(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   func() io.ReadCloser
	}{
		{
			name:   "truncated 200",
			status: http.StatusOK,
			body: func() io.ReadCloser {
				return &pipeTestTruncatedBody{data: []byte(`{"value":"ok"`)}
			},
		},
		{
			name:   "timed out 200",
			status: http.StatusOK,
			body: func() io.ReadCloser {
				return pipeTestTimeoutBody{}
			},
		},
		{
			name:   "truncated 500",
			status: http.StatusInternalServerError,
			body: func() io.ReadCloser {
				return &pipeTestTruncatedBody{data: []byte(`{"message":"boom"`)}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				pipeTestWriteJSON(w, http.StatusOK, `{}`)
			}, func(cfg *Config) {
				cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
					attempts.Add(1)
					header := make(http.Header)
					header.Set("Content-Type", "application/json")
					return &http.Response{
						StatusCode: tc.status,
						Status:     http.StatusText(tc.status),
						Header:     header,
						Body:       tc.body(),
						Request:    req,
					}, nil
				})}
			})
			h.factory.admission.mu.Lock()
			h.factory.admission.jitter = func(limit time.Duration) time.Duration { return limit }
			h.factory.admission.mu.Unlock()
			var out map[string]any
			err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
			if err == nil {
				t.Fatal("getJSON() error = nil, want github-error")
			}
			if kind, ok := KindOf(err); !ok || kind != GitHub {
				t.Fatalf("getJSON() error = %v, want github-error", err)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Status != tc.status {
				t.Fatalf("getJSON() error = %v, want *Error with status %d", err, tc.status)
			}
			if attempts.Load() != maxRequestAttempts {
				t.Fatalf("attempts = %d, want %d", attempts.Load(), maxRequestAttempts)
			}
			h.factory.admission.mu.Lock()
			backoffAttempt := h.factory.admission.backoffAttempt
			probe := h.factory.admission.probeInFlight
			h.factory.admission.mu.Unlock()
			if backoffAttempt != maxRequestAttempts {
				t.Fatalf("gate backoffAttempt = %d, want %d", backoffAttempt, maxRequestAttempts)
			}
			if probe {
				t.Fatal("failed body read left probeInFlight true")
			}
			wantWaits := []time.Duration{time.Second, 2 * time.Second}
			calls := h.after.recorded()
			if len(calls) != len(wantWaits) {
				t.Fatalf("After calls = %v, want %v", calls, wantWaits)
			}
			for i, want := range wantWaits {
				if calls[i] != want {
					t.Fatalf("After calls = %v, want %v", calls, wantWaits)
				}
			}
		})
	}
}

// TestPipelineWriteAndTailBodyReadFailureRetries checks write and tail body read failures retry with backoff.
func TestPipelineWriteAndTailBodyReadFailureRetries(t *testing.T) {
	t.Run("doWrite retried", func(t *testing.T) {
		var attempts atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				attempts.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Header:     make(http.Header),
					Body:       &pipeTestTruncatedBody{data: []byte(`{"ok"`)},
					Request:    req,
				}, nil
			})}
		})
		h.factory.admission.mu.Lock()
		h.factory.admission.jitter = func(limit time.Duration) time.Duration { return limit }
		h.factory.admission.mu.Unlock()
		_, err := h.view.doWrite(context.Background(), "CancelRun", http.MethodPost,
			"/repos/owner/repo/actions/runs/1/cancel", nil, nil, true)
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("doWrite() error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusOK {
			t.Fatalf("doWrite() error = %v, want *Error with status 200", err)
		}
		if attempts.Load() != maxRequestAttempts {
			t.Fatalf("attempts = %d, want %d", attempts.Load(), maxRequestAttempts)
		}
		h.factory.admission.mu.Lock()
		backoffAttempt := h.factory.admission.backoffAttempt
		h.factory.admission.mu.Unlock()
		if backoffAttempt != maxRequestAttempts {
			t.Fatalf("gate backoffAttempt = %d, want %d", backoffAttempt, maxRequestAttempts)
		}
	})

	t.Run("getTail retried", func(t *testing.T) {
		var attempts atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				attempts.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Header:     make(http.Header),
					Body:       &pipeTestTruncatedBody{data: []byte("logtail")},
					Request:    req,
				}, nil
			})}
		})
		h.factory.admission.mu.Lock()
		h.factory.admission.jitter = func(limit time.Duration) time.Duration { return limit }
		h.factory.admission.mu.Unlock()
		text, err := h.view.getTail(context.Background(), "JobLog", "/repos/owner/repo/actions/jobs/1/logs", 100)
		if text != "" {
			t.Fatalf("getTail() text = %q, want empty", text)
		}
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("getTail() error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusOK {
			t.Fatalf("getTail() error = %v, want *Error with status 200", err)
		}
		if attempts.Load() != maxRequestAttempts {
			t.Fatalf("attempts = %d, want %d", attempts.Load(), maxRequestAttempts)
		}
		h.factory.admission.mu.Lock()
		backoffAttempt := h.factory.admission.backoffAttempt
		h.factory.admission.mu.Unlock()
		if backoffAttempt != maxRequestAttempts {
			t.Fatalf("gate backoffAttempt = %d, want %d", backoffAttempt, maxRequestAttempts)
		}
	})
}

// TestPipelineCallerDeadlineDuringRequest checks caller deadlines map to github-error instead of raw context errors.
func TestPipelineCallerDeadlineDuringRequest(t *testing.T) {
	t.Run("5xx headers then blocked body", func(t *testing.T) {
		var attempts atomic.Int32
		bodyStarted := make(chan struct{})
		ctx := newPipeTestDeadlineContext()
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				attempts.Add(1)
				header := make(http.Header)
				header.Set("Content-Type", "application/json")
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Status:     "500 Internal Server Error",
					Header:     header,
					Body:       &pipeTestBlockingBody{ctx: req.Context(), started: bodyStarted},
					Request:    req,
				}, nil
			})}
		})
		var out map[string]any
		errCh := make(chan error, 1)
		go func() {
			errCh <- h.view.getJSON(ctx, "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		}()
		select {
		case <-bodyStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("body read did not start")
		}
		ctx.expire()
		err := recvErr(t, errCh)
		if err == nil {
			t.Fatal("getJSON() error = nil, want github-error")
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("getJSON() error = %v, want *Error rather than raw context deadline", err)
		}
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("getJSON() error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError {
			t.Fatalf("getJSON() error = %v, want *Error with status 500", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
	})

	t.Run("caller deadline before response headers", func(t *testing.T) {
		var attempts atomic.Int32
		started := make(chan struct{}, 1)
		ctx := newPipeTestDeadlineContext()
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{}`)
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				attempts.Add(1)
				select {
				case started <- struct{}{}:
				default:
				}
				<-req.Context().Done()
				return nil, req.Context().Err()
			})}
		})
		var out map[string]any
		errCh := make(chan error, 1)
		go func() {
			errCh <- h.view.getJSON(ctx, "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("request did not start")
		}
		ctx.expire()
		err := recvErr(t, errCh)
		if err == nil {
			t.Fatal("getJSON() error = nil, want github-error")
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("getJSON() error = %v, want *Error rather than raw context deadline", err)
		}
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("getJSON() error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != 0 {
			t.Fatalf("getJSON() error = %v, want *Error with status 0", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
	})
}

// TestPipelineGateWaitContextCancel checks cancelling while waiting on the
// rate-limit gate returns ctx.Err and sends no request.
func TestPipelineGateWaitContextCancel(t *testing.T) {
	var requests atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if requests.Load() == 1 {
			w.Header().Set("Retry-After", "60")
			pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"rate limited"}`)
			return
		}
		pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
	}
	blocked := make(chan time.Time)
	afterCalled := make(chan time.Duration, 1)
	h := newPipeTestHarness(t, handler, func(cfg *Config) {
		cfg.After = func(d time.Duration) <-chan time.Time {
			afterCalled <- d
			return blocked
		}
	})
	var out map[string]any
	err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out)
	if kind, ok := KindOf(err); !ok || kind != RateLimited {
		t.Fatalf("first call error = %v, want rate-limited", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- h.view.getJSON(ctx, "BranchHead", "/repos/owner/repo/commits/abc", nil, false, &out)
	}()
	select {
	case d := <-afterCalled:
		if d != 60*time.Second {
			t.Fatalf("After duration = %v, want 60s", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("gate did not wait for retry-after window")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting call error = %v, want context.Canceled", err)
		}
		if err != ctx.Err() { //nolint:errorlint // Cancellation must return the exact context error unchanged.
			t.Fatalf("waiting call error = %v, want ctx.Err() %v", err, ctx.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting call did not return after cancel")
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}

// TestPipelineRetriesAndErrorPolicy checks 5xx retries, success after 5xx, and
// no retry for 4xx, decode failures, and transport errors.
func TestPipelineRetriesAndErrorPolicy(t *testing.T) {
	t.Run("5xx then success within three attempts", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) <= 2 {
				pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"try again"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"value":"ok"}`)
		}, nil)
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		if out.Value != "ok" {
			t.Fatalf("decoded value = %q, want ok", out.Value)
		}
		if requests.Load() != 3 {
			t.Fatalf("requests = %d, want 3", requests.Load())
		}
	})

	t.Run("three 5xx attempts exhausted", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"upstream failure"}`)
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadGateway {
			t.Fatalf("error status = %v, want 502", err)
		}
		if requests.Load() != 3 {
			t.Fatalf("requests = %d, want 3", requests.Load())
		}
	})

	t.Run("4xx not retried", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"not found"}`)
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("error = %v, want not-found", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})

	t.Run("decode failure not retried", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `not-json`)
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "WorkflowRun", "/repos/owner/repo/actions/runs/1", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusOK {
			t.Fatalf("decode error status = %v, want 200", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})

	t.Run("network error three attempts", func(t *testing.T) {
		var attempts atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
				attempts.Add(1)
				return nil, errors.New("dial refused")
			})}
		})
		var out map[string]any
		err := h.view.getJSON(context.Background(), "RequiredChecks", "/repos/owner/repo/branches/main/protection", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != 0 {
			t.Fatalf("network error = %v, want status 0", err)
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts = %d, want 3", attempts.Load())
		}
	})
}

// TestPipelineRateLimitResponses checks rate-limited responses are sent once
// and carry reset and retry-after fields.
func TestPipelineRateLimitResponses(t *testing.T) {
	t.Run("429 carries retry-after and reset", func(t *testing.T) {
		resetAt := time.Unix(1700000100, 0)
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("Retry-After", "30")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		kind, ok := KindOf(err)
		if !ok || kind != RateLimited {
			t.Fatalf("error = %v, want rate-limited", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("error %T does not contain *Error", err)
		}
		if apiErr.Status != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", apiErr.Status)
		}
		if apiErr.RetryAfter != 30*time.Second {
			t.Fatalf("RetryAfter = %v, want 30s", apiErr.RetryAfter)
		}
		if !apiErr.ResetAt.Equal(resetAt) {
			t.Fatalf("ResetAt = %v, want %v", apiErr.ResetAt, resetAt)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})

	t.Run("403 primary limit carries reset", func(t *testing.T) {
		resetAt := time.Unix(1700000123, 0)
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			pipeTestWriteJSON(w, http.StatusForbidden, `{"message":"API rate limit exceeded"}`)
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("error = %v, want rate-limited", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("error %T does not contain *Error", err)
		}
		if apiErr.Status != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", apiErr.Status)
		}
		if !apiErr.ResetAt.Equal(resetAt) {
			t.Fatalf("ResetAt = %v, want %v", apiErr.ResetAt, resetAt)
		}
		if apiErr.RetryAfter != 0 {
			t.Fatalf("RetryAfter = %v, want 0", apiErr.RetryAfter)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})

	t.Run("403 secondary marker records gate window", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit"}`)
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("error = %v, want rate-limited", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.RetryAfter != 60*time.Second {
			t.Fatalf("RetryAfter = %v, want 60s", err)
		}
		h.factory.admission.mu.Lock()
		secondaryUntil := h.factory.admission.secondaryUntil
		h.factory.admission.mu.Unlock()
		if want := h.clock.Now().Add(60 * time.Second); !secondaryUntil.Equal(want) {
			t.Fatalf("gate secondaryUntil = %v, want %v", secondaryUntil, want)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})
}

// TestPipelineConditionalCache checks conditional GET caching, 304 reuse, ETag
// updates and deletes, and status-based retention.
func TestPipelineConditionalCache(t *testing.T) {
	const path = "/repos/owner/repo/commits/abc/check-runs"

	t.Run("304 reuses cached body, link, and quota headers", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  atomic.Int32
		)
		link := `</repos/owner/repo/commits/abc/check-runs?per_page=100&page=2>; rel="next"`
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			mu.Unlock()
			if count.Add(1) == 1 {
				w.Header().Set("ETag", `"e1"`)
				w.Header().Set("Link", link)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"one"}`)
				return
			}
			w.Header().Set("X-RateLimit-Remaining", "4999")
			w.WriteHeader(http.StatusNotModified)
		}, nil)
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
			t.Fatalf("first getJSON() error = %v, want nil", err)
		}
		out.Value = ""
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
			t.Fatalf("second getJSON() error = %v, want nil", err)
		}
		if out.Value != "one" {
			t.Fatalf("304 decoded value = %q, want cached one", out.Value)
		}
		mu.Lock()
		gotIfNone := append([]string(nil), ifNone...)
		mu.Unlock()
		if len(gotIfNone) != 2 || gotIfNone[0] != "" || gotIfNone[1] != `"e1"` {
			t.Fatalf("If-None-Match headers = %v, want [\"\", e1]", gotIfNone)
		}
		entry, ok := h.factory.cache.get(cacheKey("secret-token", http.MethodGet, path, nil))
		if !ok || entry.Link != link || entry.ETag != `"e1"` {
			t.Fatalf("cached entry after 304 = %+v, %v; want link and etag preserved", entry, ok)
		}
		h.factory.admission.mu.Lock()
		remaining := h.factory.admission.remaining
		h.factory.admission.mu.Unlock()
		if remaining != 4999 {
			t.Fatalf("gate remaining after 304 = %d, want 4999", remaining)
		}
		if count.Load() != 2 {
			t.Fatalf("requests = %d, want 2", count.Load())
		}
	})

	t.Run("200 updates etag", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  atomic.Int32
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			mu.Unlock()
			switch count.Add(1) {
			case 1:
				w.Header().Set("ETag", `"e1"`)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"one"}`)
			case 2:
				w.Header().Set("ETag", `"e2"`)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"two"}`)
			default:
				w.WriteHeader(http.StatusNotModified)
			}
		}, nil)
		var out struct{ Value string }
		for i, want := range []string{"one", "two", "two"} {
			out.Value = ""
			if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
				t.Fatalf("getJSON() call %d error = %v, want nil", i+1, err)
			}
			if out.Value != want {
				t.Fatalf("getJSON() call %d value = %q, want %q", i+1, out.Value, want)
			}
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		want := []string{"", `"e1"`, `"e2"`}
		if len(got) != len(want) {
			t.Fatalf("If-None-Match headers = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("If-None-Match headers = %v, want %v", got, want)
			}
		}
	})

	t.Run("200 without etag deletes old entry", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  atomic.Int32
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			mu.Unlock()
			switch count.Add(1) {
			case 1:
				w.Header().Set("ETag", `"e1"`)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"one"}`)
			case 2:
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"two"}`)
			default:
				w.Header().Set("ETag", `"e3"`)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"three"}`)
			}
		}, nil)
		var out struct{ Value string }
		for i, want := range []string{"one", "two", "three"} {
			if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
				t.Fatalf("getJSON() call %d error = %v, want nil", i+1, err)
			}
			if out.Value != want {
				t.Fatalf("getJSON() call %d value = %q, want %q", i+1, out.Value, want)
			}
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		if len(got) != 3 || got[0] != "" || got[1] != `"e1"` || got[2] != "" {
			t.Fatalf("If-None-Match headers = %v, want [\"\", e1, \"\"]", got)
		}
	})

	t.Run("404 deletes entry", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  atomic.Int32
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			mu.Unlock()
			switch count.Add(1) {
			case 1:
				w.Header().Set("ETag", `"e1"`)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"one"}`)
			case 2:
				pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"gone"}`)
			default:
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"fresh"}`)
			}
		}, nil)
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
			t.Fatalf("first getJSON() error = %v, want nil", err)
		}
		err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out)
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("second getJSON() error = %v, want not-found", err)
		}
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
			t.Fatalf("third getJSON() error = %v, want nil", err)
		}
		if out.Value != "fresh" {
			t.Fatalf("third value = %q, want fresh", out.Value)
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		if len(got) != 3 || got[0] != "" || got[1] != `"e1"` || got[2] != "" {
			t.Fatalf("If-None-Match headers = %v, want [\"\", e1, \"\"]", got)
		}
	})

	t.Run("500 retains entry", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  atomic.Int32
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			mu.Unlock()
			switch n := count.Add(1); {
			case n == 1:
				w.Header().Set("ETag", `"e1"`)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"one"}`)
			case n <= 4:
				pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
			default:
				w.WriteHeader(http.StatusNotModified)
			}
		}, nil)
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
			t.Fatalf("first getJSON() error = %v, want nil", err)
		}
		err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out)
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("second getJSON() error = %v, want github-error", err)
		}
		out.Value = ""
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
			t.Fatalf("third getJSON() error = %v, want nil", err)
		}
		if out.Value != "one" {
			t.Fatalf("third value = %q, want cached one", out.Value)
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		if len(got) != 5 {
			t.Fatalf("requests = %d, want 5", len(got))
		}
		for i := 1; i < len(got); i++ {
			if got[i] != `"e1"` {
				t.Fatalf("If-None-Match headers = %v, want e1 retained", got)
			}
		}
	})

	t.Run("other 4xx and 5xx retain entry", func(t *testing.T) {
		cases := []struct {
			name     string
			status   int
			wantKind Kind
			attempts int
		}{
			{name: "403 auth", status: http.StatusForbidden, wantKind: Auth, attempts: 1},
			{name: "409 conflict", status: http.StatusConflict, wantKind: Conflict, attempts: 1},
			{name: "422 unprocessable", status: http.StatusUnprocessableEntity, wantKind: GitHub, attempts: 1},
			{name: "500 server error", status: http.StatusInternalServerError, wantKind: GitHub, attempts: 3},
			{name: "502 bad gateway", status: http.StatusBadGateway, wantKind: GitHub, attempts: 3},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var (
					mu     sync.Mutex
					ifNone []string
					count  atomic.Int32
				)
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					ifNone = append(ifNone, r.Header.Get("If-None-Match"))
					mu.Unlock()
					n := int(count.Add(1))
					switch {
					case n == 1:
						w.Header().Set("ETag", `"e1"`)
						pipeTestWriteJSON(w, http.StatusOK, `{"value":"one"}`)
					case n <= 1+tc.attempts:
						pipeTestWriteJSON(w, tc.status, `{"message":"error"}`)
					default:
						w.WriteHeader(http.StatusNotModified)
					}
				}, nil)
				var out struct{ Value string }
				if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
					t.Fatalf("first getJSON() error = %v, want nil", err)
				}
				err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out)
				if kind, ok := KindOf(err); !ok || kind != tc.wantKind {
					t.Fatalf("error getJSON() = %v, want kind %s", err, tc.wantKind)
				}
				out.Value = ""
				if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
					t.Fatalf("cached getJSON() error = %v, want nil", err)
				}
				if out.Value != "one" {
					t.Fatalf("cached value = %q, want one", out.Value)
				}
				mu.Lock()
				got := append([]string(nil), ifNone...)
				mu.Unlock()
				wantRequests := 1 + tc.attempts + 1
				if len(got) != wantRequests {
					t.Fatalf("requests = %d (%v), want %d", len(got), got, wantRequests)
				}
				for i, v := range got {
					if i == 0 {
						if v != "" {
							t.Fatalf("first If-None-Match = %q, want empty", v)
						}
						continue
					}
					if v != `"e1"` {
						t.Fatalf("request %d If-None-Match = %q, want e1", i+1, v)
					}
				}
				entry, ok := h.factory.cache.get(cacheKey("secret-token", http.MethodGet, path, nil))
				if !ok || entry.ETag != `"e1"` || string(entry.Body) != `{"value":"one"}` {
					t.Fatalf("cached entry after error = %+v, %v; want preserved entry", entry, ok)
				}
			})
		}
	})

	t.Run("conditional false skips cache", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  atomic.Int32
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			mu.Unlock()
			switch count.Add(1) {
			case 1:
				w.Header().Set("ETag", `"e1"`)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"one"}`)
			case 2:
				w.Header().Set("ETag", `"e2"`)
				pipeTestWriteJSON(w, http.StatusOK, `{"value":"two"}`)
			default:
				w.WriteHeader(http.StatusNotModified)
			}
		}, nil)
		var out struct{ Value string }
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
			t.Fatalf("first getJSON() error = %v, want nil", err)
		}
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, false, &out); err != nil {
			t.Fatalf("unconditional getJSON() error = %v, want nil", err)
		}
		if out.Value != "two" {
			t.Fatalf("unconditional value = %q, want two", out.Value)
		}
		out.Value = ""
		if err := h.view.getJSON(context.Background(), "CheckRuns", path, nil, true, &out); err != nil {
			t.Fatalf("third getJSON() error = %v, want nil", err)
		}
		if out.Value != "one" {
			t.Fatalf("third value = %q, want cached one", out.Value)
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		if len(got) != 3 || got[0] != "" || got[1] != "" || got[2] != `"e1"` {
			t.Fatalf("If-None-Match headers = %v, want [\"\", \"\", e1]", got)
		}
	})
}

// TestPipelineDoWrite checks JSON write requests carry the correct headers and
// bodies and apply the retry and raw-response contract.
func TestPipelineDoWrite(t *testing.T) {
	t.Run("json body and headers", func(t *testing.T) {
		var (
			mu   sync.Mutex
			seen []pipeTestSeen
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			captured := pipeTestCapture(r)
			mu.Lock()
			seen = append(seen, captured)
			n := len(seen)
			mu.Unlock()
			if n == 1 {
				pipeTestWriteJSON(w, http.StatusCreated, `{"number":7}`)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}, nil)
		resp, err := h.view.doWrite(context.Background(), "CloseCheckRequest", http.MethodPatch,
			"/repos/owner/repo/pulls/7", nil, map[string]string{"state": "closed"}, true)
		if err != nil {
			t.Fatalf("doWrite() PATCH error = %v, want nil", err)
		}
		if resp.Status != http.StatusCreated {
			t.Fatalf("PATCH status = %d, want 201", resp.Status)
		}
		resp, err = h.view.doWrite(context.Background(), "DeleteBranch", http.MethodDelete,
			"/repos/owner/repo/git/refs/heads/train/main/x", nil, nil, true)
		if err != nil {
			t.Fatalf("doWrite() DELETE error = %v, want nil", err)
		}
		if resp.Status != http.StatusNoContent {
			t.Fatalf("DELETE status = %d, want 204", resp.Status)
		}
		mu.Lock()
		got := append([]pipeTestSeen(nil), seen...)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("requests = %d, want 2", len(got))
		}
		first := got[0]
		if first.method != http.MethodPatch || first.path != "/repos/owner/repo/pulls/7" {
			t.Fatalf("first request = %s %s, want PATCH /repos/owner/repo/pulls/7", first.method, first.path)
		}
		if first.header.Get("Content-Type") != "application/json" {
			t.Fatalf("first Content-Type = %q, want application/json", first.header.Get("Content-Type"))
		}
		if first.header.Get("Authorization") != "Bearer secret-token" {
			t.Fatalf("first Authorization = %q, want bearer token", first.header.Get("Authorization"))
		}
		if first.header.Get("Accept") != "application/vnd.github+json" ||
			first.header.Get("X-GitHub-Api-Version") != "2022-11-28" ||
			first.header.Get("User-Agent") != "devflow" {
			t.Fatalf("first headers missing fixed values: %+v", first.header)
		}
		var decoded map[string]string
		if err := json.Unmarshal([]byte(first.body), &decoded); err != nil {
			t.Fatalf("first body %q is not JSON: %v", first.body, err)
		}
		if decoded["state"] != "closed" {
			t.Fatalf("first body = %v, want state closed", decoded)
		}
		second := got[1]
		if second.method != http.MethodDelete || second.header.Get("Content-Type") != "" || second.body != "" {
			t.Fatalf("second request = %s Content-Type=%q body=%q, want DELETE without body", second.method, second.header.Get("Content-Type"), second.body)
		}
	})

	t.Run("raw status passthrough and retry policy", func(t *testing.T) {
		t.Run("422 returned once", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusUnprocessableEntity, `{"message":"unprocessable"}`)
			}, nil)
			resp, err := h.view.doWrite(context.Background(), "UpdateRef", http.MethodPatch,
				"/repos/owner/repo/git/refs/heads/main", nil, map[string]any{"sha": "abc", "force": false}, true)
			if err != nil {
				t.Fatalf("doWrite() error = %v, want nil", err)
			}
			if resp.Status != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422", resp.Status)
			}
			if requests.Load() != 1 {
				t.Fatalf("requests = %d, want 1", requests.Load())
			}
		})

		t.Run("500 retried when retry is true", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 {
					pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
					return
				}
				pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
			}, nil)
			resp, err := h.view.doWrite(context.Background(), "CancelRun", http.MethodPost,
				"/repos/owner/repo/actions/runs/1/cancel", nil, nil, true)
			if err != nil {
				t.Fatalf("doWrite() error = %v, want nil", err)
			}
			if resp.Status != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.Status)
			}
			if requests.Load() != 2 {
				t.Fatalf("requests = %d, want 2", requests.Load())
			}
		})

		t.Run("500 returned raw after three attempts", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
			}, nil)
			resp, err := h.view.doWrite(context.Background(), "CancelRun", http.MethodPost,
				"/repos/owner/repo/actions/runs/1/cancel", nil, nil, true)
			if err != nil {
				t.Fatalf("doWrite() error = %v, want nil", err)
			}
			if resp.Status != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500", resp.Status)
			}
			if requests.Load() != 3 {
				t.Fatalf("requests = %d, want 3", requests.Load())
			}
		})

		t.Run("retry false sends once", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
			}, nil)
			resp, err := h.view.doWrite(context.Background(), "RerunFailedJobs", http.MethodPost,
				"/repos/owner/repo/actions/runs/1/rerun-failed-jobs", nil, nil, false)
			if err != nil {
				t.Fatalf("doWrite() error = %v, want nil", err)
			}
			if resp.Status != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500", resp.Status)
			}
			if requests.Load() != 1 {
				t.Fatalf("requests = %d, want 1", requests.Load())
			}
		})
	})

	t.Run("transport failure returns status zero github error", func(t *testing.T) {
		var attempts atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
				attempts.Add(1)
				return nil, errors.New("connection reset")
			})}
		})
		_, err := h.view.doWrite(context.Background(), "RerunFailedJobs", http.MethodPost,
			"/repos/owner/repo/actions/runs/1/rerun-failed-jobs", nil, nil, false)
		kind, ok := KindOf(err)
		if !ok || kind != GitHub {
			t.Fatalf("error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != 0 {
			t.Fatalf("error = %v, want Status 0", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
	})
}

// TestPipelineReadTailMultiChunk checks readTail across multiple chunks and exact byte boundaries.
func TestPipelineReadTailMultiChunk(t *testing.T) {
	chunkSizes := []int{5, 32768, 32768, 17, 4096}
	total := 0
	for _, size := range chunkSizes {
		total += size
	}
	bodyBytes := make([]byte, total)
	for i := range bodyBytes {
		bodyBytes[i] = byte('A' + i%26)
	}
	body := string(bodyBytes)
	chunksFor := func() [][]byte {
		chunks := make([][]byte, 0, len(chunkSizes))
		offset := 0
		for _, size := range chunkSizes {
			chunks = append(chunks, []byte(body[offset:offset+size]))
			offset += size
		}
		return chunks
	}
	cases := []struct {
		name     string
		maxBytes int64
	}{
		{name: "one byte", maxBytes: 1},
		{name: "first chunk", maxBytes: 5},
		{name: "below chunk", maxBytes: 32767},
		{name: "exact chunk", maxBytes: 32768},
		{name: "chunk plus one", maxBytes: 32769},
		{name: "almost two chunks", maxBytes: 65535},
		{name: "exact two chunks", maxBytes: 65536},
		{name: "two chunks plus one", maxBytes: 65537},
		{name: "exact body", maxBytes: int64(total)},
		{name: "larger than body", maxBytes: int64(total + 50)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readTail(&pipeTestChunkReader{chunks: chunksFor()}, tc.maxBytes)
			if err != nil {
				t.Fatalf("readTail() error = %v, want nil", err)
			}
			want := body
			if tc.maxBytes < int64(len(body)) {
				want = body[len(body)-int(tc.maxBytes):]
			}
			if got != want {
				t.Fatalf("readTail(%d) length = %d, want %d and matching tail", tc.maxBytes, len(got), len(want))
			}
		})
	}
}

// TestPipelineGetTail checks JobLog redirect handling, credential stripping
// across origins, tail truncation, and not-found mapping.
func TestPipelineGetTail(t *testing.T) {
	t.Run("cross origin strips credentials", func(t *testing.T) {
		var (
			targetMu sync.Mutex
			target   http.Header
		)
		targetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetMu.Lock()
			target = r.Header.Clone()
			targetMu.Unlock()
			_, _ = io.WriteString(w, "0123456789")
		}))
		t.Cleanup(targetServer.Close)
		var (
			initialMu sync.Mutex
			initial   http.Header
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			initialMu.Lock()
			initial = r.Header.Clone()
			initialMu.Unlock()
			http.Redirect(w, r, targetServer.URL+"/tail", http.StatusFound)
		}, nil)
		text, err := h.view.getTail(context.Background(), "JobLog", "/repos/owner/repo/actions/jobs/1/logs", 5)
		if err != nil {
			t.Fatalf("getTail() error = %v, want nil", err)
		}
		if text != "56789" {
			t.Fatalf("getTail() text = %q, want trailing 5 bytes", text)
		}
		initialMu.Lock()
		initialHeader := initial.Clone()
		initialMu.Unlock()
		targetMu.Lock()
		targetHeader := target.Clone()
		targetMu.Unlock()
		if initialHeader.Get("Authorization") != "Bearer secret-token" {
			t.Fatalf("initial Authorization = %q, want bearer token", initialHeader.Get("Authorization"))
		}
		if initialHeader.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Fatalf("initial X-GitHub-Api-Version = %q, want 2022-11-28", initialHeader.Get("X-GitHub-Api-Version"))
		}
		if targetHeader.Get("Authorization") != "" {
			t.Fatalf("cross-origin Authorization = %q, want empty", targetHeader.Get("Authorization"))
		}
		if targetHeader.Get("X-GitHub-Api-Version") != "" {
			t.Fatalf("cross-origin X-GitHub-Api-Version = %q, want empty", targetHeader.Get("X-GitHub-Api-Version"))
		}
		if targetHeader.Get("Accept") != "application/vnd.github+json" || targetHeader.Get("User-Agent") != "devflow" {
			t.Fatalf("cross-origin fixed headers = %+v, want Accept and User-Agent", targetHeader)
		}
	})

	t.Run("same origin forwards credentials", func(t *testing.T) {
		var (
			mu        sync.Mutex
			serverURL string
			auths     []string
			versions  []string
		)
		handler := func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			versions = append(versions, r.Header.Get("X-GitHub-Api-Version"))
			base := serverURL
			mu.Unlock()
			if r.URL.Path == "/logs" {
				http.Redirect(w, r, base+"/tail", http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, "same-origin-body")
		}
		h := newPipeTestHarness(t, handler, nil)
		mu.Lock()
		serverURL = h.server.URL
		mu.Unlock()
		text, err := h.view.getTail(context.Background(), "JobLog", "/logs", 4)
		if err != nil {
			t.Fatalf("getTail() error = %v, want nil", err)
		}
		if text != "body" {
			t.Fatalf("getTail() text = %q, want body", text)
		}
		mu.Lock()
		gotAuths := append([]string(nil), auths...)
		gotVersions := append([]string(nil), versions...)
		mu.Unlock()
		if len(gotAuths) != 2 {
			t.Fatalf("requests = %d, want 2", len(gotAuths))
		}
		for i := range gotAuths {
			if gotAuths[i] != "Bearer secret-token" {
				t.Errorf("request %d Authorization = %q, want bearer token", i+1, gotAuths[i])
			}
			if gotVersions[i] != "2022-11-28" {
				t.Errorf("request %d X-GitHub-Api-Version = %q, want 2022-11-28", i+1, gotVersions[i])
			}
		}
	})

	t.Run("maxBytes tail boundaries", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = io.WriteString(w, "abcdefghij")
		}, nil)
		for _, maxBytes := range []int64{0, -3} {
			text, err := h.view.getTail(context.Background(), "JobLog", "/logs", maxBytes)
			if err != nil || text != "" {
				t.Fatalf("getTail(%d) = (%q, %v), want (empty, nil)", maxBytes, text, err)
			}
		}
		if requests.Load() != 0 {
			t.Fatalf("requests with non-positive maxBytes = %d, want 0", requests.Load())
		}
		cases := []struct {
			maxBytes int64
			want     string
		}{
			{20, "abcdefghij"},
			{10, "abcdefghij"},
			{4, "ghij"},
			{1, "j"},
		}
		for _, tc := range cases {
			text, err := h.view.getTail(context.Background(), "JobLog", "/logs", tc.maxBytes)
			if err != nil || text != tc.want {
				t.Fatalf("getTail(%d) = (%q, %v), want (%q, nil)", tc.maxBytes, text, err, tc.want)
			}
		}
		if requests.Load() != int32(len(cases)) {
			t.Fatalf("requests = %d, want %d", requests.Load(), len(cases))
		}
	})

	t.Run("404 and 410 are not-found", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if strings.HasSuffix(r.URL.Path, "/missing") {
				pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusGone, `{"message":"Gone"}`)
		}, nil)
		_, err := h.view.getTail(context.Background(), "JobLog", "/missing", 10)
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("404 error = %v, want not-found", err)
		}
		_, err = h.view.getTail(context.Background(), "JobLog", "/gone", 10)
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("410 error = %v, want not-found", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
	})

	t.Run("redirect limit", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			http.Redirect(w, r, "/loop", http.StatusFound)
		}, nil)
		_, err := h.view.getTail(context.Background(), "JobLog", "/loop", 10)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
			t.Fatalf("redirect loop error = %v, want github *Error with status 302", err)
		}
		for _, want := range []string{"/loop", "HTTP 302", "exceeded 10 redirects"} {
			if !strings.Contains(apiErr.Message, want) {
				t.Errorf("message %q does not contain %q", apiErr.Message, want)
			}
		}
		if requests.Load() != 11 {
			t.Fatalf("requests = %d, want 11", requests.Load())
		}
	})

	t.Run("allows ten redirects", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			index, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			if index < MaxRedirects {
				w.Header().Set("Location", "/hop/"+strconv.Itoa(index+1))
				w.WriteHeader(http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, "0123456789")
		}, nil)
		text, err := h.view.getTail(context.Background(), "JobLog", "/hop/0", 4)
		if err != nil {
			t.Fatalf("getTail() error = %v, want nil", err)
		}
		if text != "6789" {
			t.Fatalf("getTail() text = %q, want 6789", text)
		}
		if requests.Load() != MaxRedirects+1 {
			t.Fatalf("requests = %d, want %d", requests.Load(), MaxRedirects+1)
		}
	})

	t.Run("redirect response body over limit", func(t *testing.T) {
		body := &readRedirectStreamBody{remaining: MaxResponseBodyBytes + 1}
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			return redirectTestResponse(req, http.StatusFound, "/final", body), nil
		}}
		var serverHits atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			serverHits.Add(1)
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: transport}
		})
		_, err := h.view.getTail(context.Background(), "JobLog", "/start", 16)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
			t.Fatalf("getTail() error = %v, want github *Error with status 302", err)
		}
		for _, want := range []string{"/start", "too large", "limit " + strconv.FormatInt(MaxResponseBodyBytes, 10) + " bytes"} {
			if !strings.Contains(apiErr.Message, want) {
				t.Errorf("message %q does not contain %q", apiErr.Message, want)
			}
		}
		if !body.closed || body.reads != MaxResponseBodyBytes+1 {
			t.Fatalf("body closed/reads = %v/%d, want true/%d", body.closed, body.reads, MaxResponseBodyBytes+1)
		}
		if transport.calls() != 1 || serverHits.Load() != 0 {
			t.Fatalf("transport/server calls = %d/%d, want 1/0", transport.calls(), serverHits.Load())
		}
	})

	t.Run("quota exhausted on redirect hop stops chain", func(t *testing.T) {
		resetAt := time.Unix(1700003600, 0)
		var originHits, targetHits atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/start" {
				originHits.Add(1)
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				w.Header().Set("Location", "/tail")
				w.WriteHeader(http.StatusFound)
				return
			}
			targetHits.Add(1)
			_, _ = io.WriteString(w, "log")
		}, nil)
		_, err := h.view.getTail(context.Background(), "JobLog", "/start", 16)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != RateLimited || apiErr.Status != http.StatusFound {
			t.Fatalf("getTail() error = %v, want rate-limited *Error with status 302", err)
		}
		if !apiErr.ResetAt.Equal(resetAt) || apiErr.RetryAfter != time.Hour {
			t.Fatalf("RetryAfter/ResetAt = %v/%v, want 1h/%v", apiErr.RetryAfter, apiErr.ResetAt, resetAt)
		}
		if originHits.Load() != 1 || targetHits.Load() != 0 {
			t.Fatalf("origin/target hits = %d/%d, want 1/0", originHits.Load(), targetHits.Load())
		}
	})
}

// TestRedirectWriteDoWrite checks write requests never follow redirects, bound
// response bodies, observe redirect quota headers and record one error sample.
func TestRedirectWriteDoWrite(t *testing.T) {
	const (
		method = "CloseCheckRequest"
		path   = "/repos/owner/repo/pulls/7"
	)
	statuses := []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	}
	for _, sameOrigin := range []bool{true, false} {
		mode := "cross-origin"
		if sameOrigin {
			mode = "same-origin"
		}
		for _, status := range statuses {
			t.Run(mode+"/"+http.StatusText(status), func(t *testing.T) {
				var targetHits atomic.Int32
				target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					targetHits.Add(1)
					pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
				}))
				t.Cleanup(target.Close)

				rec := &pipeTestRecorder{}
				var originHits atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					originHits.Add(1)
					location := "/next"
					if !sameOrigin {
						location = target.URL + "/next"
					}
					w.Header().Set("Location", location)
					w.Header().Set("X-RateLimit-Limit", "5000")
					w.Header().Set("X-RateLimit-Remaining", "4321")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"message":"redirect not followed"}`)
				}, func(cfg *Config) {
					cfg.HTTPClient = &http.Client{}
					cfg.Recorder = rec
				})

				_, err := h.view.doWrite(context.Background(), method, http.MethodPatch,
					path, nil, map[string]string{"state": "closed"}, true)
				if err == nil {
					t.Fatal("doWrite() error = nil, want redirect error")
				}
				var apiErr *Error
				if !errors.As(err, &apiErr) {
					t.Fatalf("error = %T (%v), want *Error", err, err)
				}
				if apiErr.Kind != GitHub || apiErr.Status != status {
					t.Fatalf("error = %+v, want github-error status %d", apiErr, status)
				}
				if !strings.Contains(apiErr.Message, "redirect not followed") {
					t.Errorf("message = %q, want redirect not followed", apiErr.Message)
				}
				if apiErr.MayHaveSucceeded {
					t.Error("MayHaveSucceeded = true, want false")
				}
				if originHits.Load() != 1 {
					t.Fatalf("origin hits = %d, want 1", originHits.Load())
				}
				if targetHits.Load() != 0 {
					t.Fatalf("target hits = %d, want 0", targetHits.Load())
				}
				samples := rec.snapshot()
				if len(samples) != 1 {
					t.Fatalf("metric samples = %d, want 1", len(samples))
				}
				metricsTestAssertSample(t, samples[0], method, "error", 0)
				h.factory.admission.mu.Lock()
				remaining := h.factory.admission.remaining
				h.factory.admission.mu.Unlock()
				if remaining != 4321 {
					t.Fatalf("gate remaining = %d, want 4321 from redirect response", remaining)
				}
			})
		}
	}

	t.Run("response body limit", func(t *testing.T) {
		for _, status := range []int{http.StatusOK, http.StatusFound} {
			t.Run(http.StatusText(status), func(t *testing.T) {
				body := &readRedirectStreamBody{remaining: MaxResponseBodyBytes + 1}
				transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
					return redirectTestResponse(req, status, "/next", body), nil
				}}
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					t.Error("unexpected server request")
				}, func(cfg *Config) {
					cfg.HTTPClient = &http.Client{Transport: transport}
				})
				_, err := h.view.doWrite(context.Background(), method, http.MethodPatch,
					path, nil, map[string]string{"state": "closed"}, false)
				if err == nil {
					t.Fatal("doWrite() error = nil, want body limit error")
				}
				var apiErr *Error
				if !errors.As(err, &apiErr) {
					t.Fatalf("error = %T (%v), want *Error", err, err)
				}
				if apiErr.Kind != GitHub || apiErr.Status != status {
					t.Fatalf("error = %+v, want github-error status %d", apiErr, status)
				}
				for _, want := range []string{path, "too large", "limit " + strconv.FormatInt(MaxResponseBodyBytes, 10) + " bytes"} {
					if !strings.Contains(apiErr.Message, want) {
						t.Errorf("message %q does not contain %q", apiErr.Message, want)
					}
				}
				if !body.closed || body.reads != MaxResponseBodyBytes+1 {
					t.Fatalf("body closed/reads = %v/%d, want true/%d", body.closed, body.reads, MaxResponseBodyBytes+1)
				}
				if transport.calls() != 1 {
					t.Fatalf("transport calls = %d, want 1", transport.calls())
				}
			})
		}
	})

	t.Run("invalid and missing locations", func(t *testing.T) {
		cases := []struct {
			name     string
			location string
			set      bool
			want     string
		}{
			{name: "missing", set: false},
			{name: "malformed", location: "://bad", set: true, want: "redirect URL is invalid"},
			{name: "userinfo", location: "http://secret-token:pass@example.invalid/next", set: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var hits atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					w.Header().Set("X-RateLimit-Limit", "5000")
					w.Header().Set("X-RateLimit-Remaining", "4321")
					if tc.set {
						w.Header().Set("Location", tc.location)
					}
					w.WriteHeader(http.StatusFound)
					_, _ = io.WriteString(w, `{"message":"redirect not followed"}`)
				}, func(cfg *Config) {
					cfg.HTTPClient = &http.Client{}
				})
				_, err := h.view.doWrite(context.Background(), method, http.MethodPatch,
					path, nil, map[string]string{"state": "closed"}, true)
				if err == nil {
					t.Fatal("doWrite() error = nil, want redirect error")
				}
				var apiErr *Error
				if !errors.As(err, &apiErr) {
					t.Fatalf("error = %T (%v), want *Error", err, err)
				}
				if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
					t.Fatalf("error = %+v, want github-error status 302", apiErr)
				}
				if tc.want != "" && !strings.Contains(apiErr.Message, tc.want) {
					t.Errorf("message = %q, want %q", apiErr.Message, tc.want)
				}
				if strings.Contains(err.Error(), "secret-token") {
					t.Fatalf("error %q leaked token", err.Error())
				}
				if hits.Load() != 1 {
					t.Fatalf("origin hits = %d, want 1", hits.Load())
				}
				h.factory.admission.mu.Lock()
				remaining := h.factory.admission.remaining
				h.factory.admission.mu.Unlock()
				if remaining != 4321 {
					t.Fatalf("gate remaining = %d, want 4321 from invalid Location hop", remaining)
				}
			})
		}
	})

	t.Run("cancellation during response body read", func(t *testing.T) {
		bodyStarted := make(chan struct{})
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "200 OK",
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       &pipeTestBlockingBody{ctx: req.Context(), started: bodyStarted},
				Request:    req,
			}, nil
		}}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			t.Error("unexpected server request")
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: transport}
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() {
			_, err := h.view.doWrite(ctx, method, http.MethodPatch,
				path, nil, map[string]string{"state": "closed"}, false)
			errCh <- err
		}()
		select {
		case <-bodyStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("body read did not start")
		}
		cancel()
		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("doWrite() error = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("doWrite did not return after cancel")
		}
		if transport.calls() != 1 {
			t.Fatalf("transport calls = %d, want 1", transport.calls())
		}
	})
}

func TestPolicyPipelineRetryBackoffMatrix(t *testing.T) {
	cases := []struct {
		name             string
		policy           Policy
		failure          string
		wantAttempts     int
		wantWaits        []time.Duration
		wantBackoffCount int
		wantStatus       int
	}{
		{
			name:         "external read 5xx single request",
			policy:       ExternalReadPolicy(),
			failure:      "5xx",
			wantAttempts: 1,
			wantStatus:   http.StatusBadGateway,
		},
		{
			name:             "train 5xx retries with backoff",
			policy:           TrainPolicy(),
			failure:          "5xx",
			wantAttempts:     3,
			wantWaits:        []time.Duration{time.Second, 2 * time.Second},
			wantBackoffCount: 3,
			wantStatus:       http.StatusBadGateway,
		},
		{
			name:         "external read transport failure single request",
			policy:       ExternalReadPolicy(),
			failure:      "transport",
			wantAttempts: 1,
			wantStatus:   0,
		},
		{
			name:             "train transport failure retries with backoff",
			policy:           TrainPolicy(),
			failure:          "transport",
			wantAttempts:     3,
			wantWaits:        []time.Duration{time.Second, 2 * time.Second},
			wantBackoffCount: 3,
			wantStatus:       0,
		},
		{
			name:         "external read timeout single request",
			policy:       ExternalReadPolicy(),
			failure:      "timeout",
			wantAttempts: 1,
			wantStatus:   0,
		},
		{
			name:             "train timeout retries with backoff",
			policy:           TrainPolicy(),
			failure:          "timeout",
			wantAttempts:     3,
			wantWaits:        []time.Duration{time.Second, 2 * time.Second},
			wantBackoffCount: 3,
			wantStatus:       0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"upstream failure"}`)
			}
			h := newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = tc.policy
				switch tc.failure {
				case "transport":
					cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
						attempts.Add(1)
						return nil, errors.New("dial refused")
					})}
				case "timeout":
					cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
						attempts.Add(1)
						return nil, pipeTestTimeoutError{}
					})}
				}
			})
			h.factory.admission.mu.Lock()
			h.factory.admission.jitter = func(limit time.Duration) time.Duration { return limit }
			h.factory.admission.mu.Unlock()

			var out map[string]any
			err := h.view.getJSON(context.Background(), "CheckRuns", "/repos/owner/repo/commits/abc/check-runs", nil, false, &out)
			if kind, ok := KindOf(err); !ok || kind != GitHub {
				t.Fatalf("error = %v, want github-error", err)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Status != tc.wantStatus {
				t.Fatalf("error = %v, want *Error with status %d", err, tc.wantStatus)
			}
			if got := int(attempts.Load()); got != tc.wantAttempts {
				t.Fatalf("attempts = %d, want %d", got, tc.wantAttempts)
			}
			waits := h.after.recorded()
			if len(waits) != len(tc.wantWaits) {
				t.Fatalf("waits = %v, want %v", waits, tc.wantWaits)
			}
			for i, want := range tc.wantWaits {
				if waits[i] != want {
					t.Fatalf("waits = %v, want %v", waits, tc.wantWaits)
				}
			}
			h.factory.admission.mu.Lock()
			backoffAttempt := h.factory.admission.backoffAttempt
			h.factory.admission.mu.Unlock()
			if backoffAttempt != tc.wantBackoffCount {
				t.Fatalf("backoffAttempt = %d, want %d", backoffAttempt, tc.wantBackoffCount)
			}
		})
	}
}

func TestPolicyPipelineRateLimitWaitAndFastFail(t *testing.T) {
	t.Run("external read paused fast fails without request or wait", func(t *testing.T) {
		var (
			requests atomic.Int32
			h        *pipeTestHarness
		)
		resetAt := time.Unix(1700000000, 0).Add(30 * time.Second)
		handler := func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				pipeTestWriteJSON(w, http.StatusForbidden, `{"message":"API rate limit exceeded"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}
		h = newPipeTestHarness(t, handler, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		_, err := h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("first BranchHead error = %v, want rate-limited", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests after rate limit = %d, want 1", requests.Load())
		}
		_, err = h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("paused BranchHead error = %v, want rate-limited", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("paused error %T does not contain *Error", err)
		}
		if apiErr.Status != 0 {
			t.Fatalf("paused error Status = %d, want 0", apiErr.Status)
		}
		if apiErr.RetryAfter != 30*time.Second {
			t.Fatalf("paused error RetryAfter = %v, want 30s", apiErr.RetryAfter)
		}
		if !apiErr.ResetAt.Equal(resetAt) {
			t.Fatalf("paused error ResetAt = %v, want %v", apiErr.ResetAt, resetAt)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests while paused = %d, want 1", requests.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
		if _, paused := h.factory.admission.externalPause(); !paused {
			t.Fatal("external pause = false, want true")
		}

		h.clock.Advance(30 * time.Second)
		sha, err := h.view.BranchHead(context.Background(), "main")
		if err != nil || sha != "ok" {
			t.Fatalf("BranchHead after pause = (%q, %v), want (ok, nil)", sha, err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after resume = %d, want 2", requests.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits after resume = %v, want none", waits)
		}
	})

	t.Run("train waits for rate limit reset", func(t *testing.T) {
		var (
			requests atomic.Int32
			h        *pipeTestHarness
		)
		resetAt := time.Unix(1700000000, 0).Add(30 * time.Second)
		handler := func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				pipeTestWriteJSON(w, http.StatusForbidden, `{"message":"API rate limit exceeded"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}
		h = newPipeTestHarness(t, handler, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
		})
		_, err := h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("first BranchHead error = %v, want rate-limited", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests after rate limit = %d, want 1", requests.Load())
		}
		sha, err := h.view.BranchHead(context.Background(), "main")
		if err != nil || sha != "ok" {
			t.Fatalf("waited BranchHead = (%q, %v), want (ok, nil)", sha, err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after wait = %d, want 2", requests.Load())
		}
		waits := h.after.recorded()
		if len(waits) != 1 || waits[0] != 30*time.Second {
			t.Fatalf("waits = %v, want [30s]", waits)
		}
	})
}

func TestPolicyPipelineBudgetTickAndReserve(t *testing.T) {
	t.Run("external read ignores tick budget and quota reserve", func(t *testing.T) {
		var requests atomic.Int32
		var h *pipeTestHarness
		resetAt := time.Unix(1700000000, 0).Add(time.Hour)
		handler := func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "1")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}
		h = newPipeTestHarness(t, handler, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
			cfg.Budget = Budget{perTick: 1, limit: 2, reserve: 1}
		})
		for i := 0; i < 66; i++ {
			sha, err := h.view.BranchHead(context.Background(), "branch-"+strconv.Itoa(i))
			if err != nil || sha != "ok" {
				t.Fatalf("BranchHead call %d = (%q, %v), want (ok, nil)", i+1, sha, err)
			}
		}
		if requests.Load() != 66 {
			t.Fatalf("requests = %d, want 66", requests.Load())
		}
		if h.view.tick != nil {
			t.Fatalf("external read view tick = %+v, want nil", h.view.tick)
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
		until, low := h.factory.admission.externalLow()
		if !low || !until.Equal(resetAt) {
			t.Fatalf("externalLow() = (%v, %v), want (%v, true)", until, low, resetAt)
		}
	})

	t.Run("train enforces per-tick budget", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
			cfg.Budget = Budget{perTick: 2, limit: 5000, reserve: 10}
		})
		for _, branch := range []string{"a", "b"} {
			if _, err := h.view.BranchHead(context.Background(), branch); err != nil {
				t.Fatalf("BranchHead(%q) error = %v, want nil", branch, err)
			}
		}
		_, err := h.view.BranchHead(context.Background(), "c")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("over-tick BranchHead error = %v, want rate-limited", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
		if got := h.view.tick.count(); got != 2 {
			t.Fatalf("tick count = %d, want 2", got)
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})

	t.Run("train rejects optional reads at reserve", func(t *testing.T) {
		var requests atomic.Int32
		var h *pipeTestHarness
		resetAt := time.Unix(1700000000, 0).Add(time.Hour)
		handler := func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "3")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}
		h = newPipeTestHarness(t, handler, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
			cfg.Budget = Budget{perTick: 10, limit: 5000, reserve: 2}
		})
		for _, branch := range []string{"a", "b"} {
			if _, err := h.view.BranchHead(context.Background(), branch); err != nil {
				t.Fatalf("BranchHead(%q) error = %v, want nil", branch, err)
			}
		}
		_, err := h.view.BranchHead(context.Background(), "c")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("at-reserve BranchHead error = %v, want rate-limited", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})
}

func TestPolicyPipelineAuthBlockAndProbe(t *testing.T) {
	t.Run("external read blocks 401 and probes once after ten minutes", func(t *testing.T) {
		var (
			requests atomic.Int32
			h        *pipeTestHarness
		)
		handler := func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) <= 2 {
				pipeTestWriteJSON(w, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}
		h = newPipeTestHarness(t, handler, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		_, err := h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("first 401 error = %v, want auth", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("first 401 error = %v, want status 401", err)
		}
		if _, paused := h.factory.admission.externalPause(); paused {
			t.Fatal("401 started an external pause")
		}
		if _, low := h.factory.admission.externalLow(); low {
			t.Fatal("401 started external low quota")
		}
		if requests.Load() != 1 {
			t.Fatalf("requests after first 401 = %d, want 1", requests.Load())
		}

		_, err = h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("blocked BranchHead error = %v, want auth", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests while blocked = %d, want 1", requests.Load())
		}

		h.clock.Advance(9 * time.Minute)
		_, err = h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("blocked before probe error = %v, want auth", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests before ten minutes = %d, want 1", requests.Load())
		}

		h.clock.Advance(time.Minute)
		_, err = h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("rejected probe error = %v, want auth", err)
		}
		var probeErr *Error
		if !errors.As(err, &probeErr) || probeErr.Status != http.StatusUnauthorized {
			t.Fatalf("rejected probe error = %v, want status 401", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after rejected probe = %d, want 2", requests.Load())
		}
		_, err = h.view.BranchHead(context.Background(), "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("blocked after rejected probe error = %v, want auth", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after rejected probe block = %d, want 2", requests.Load())
		}

		h.clock.Advance(10 * time.Minute)
		sha, err := h.view.BranchHead(context.Background(), "main")
		if err != nil || sha != "ok" {
			t.Fatalf("accepted probe BranchHead = (%q, %v), want (ok, nil)", sha, err)
		}
		if requests.Load() != 3 {
			t.Fatalf("requests after accepted probe = %d, want 3", requests.Load())
		}
		sha, err = h.view.BranchHead(context.Background(), "main")
		if err != nil || sha != "ok" {
			t.Fatalf("post-probe BranchHead = (%q, %v), want (ok, nil)", sha, err)
		}
		if requests.Load() != 4 {
			t.Fatalf("requests after probe cleared block = %d, want 4", requests.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})

	t.Run("train 401 returns auth without blocking", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
		}, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
		})
		for i := 0; i < 2; i++ {
			_, err := h.view.BranchHead(context.Background(), "main")
			if kind, ok := KindOf(err); !ok || kind != Auth {
				t.Fatalf("BranchHead call %d error = %v, want auth", i+1, err)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
				t.Fatalf("BranchHead call %d error = %v, want status 401", i+1, err)
			}
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
		h.factory.admission.mu.Lock()
		rejectedToken := h.factory.admission.rejectedToken
		h.factory.admission.mu.Unlock()
		if rejectedToken != "" {
			t.Fatalf("rejectedToken = %q, want empty for Train", rejectedToken)
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})
}

func TestPolicyPipelineCallerContextMapping(t *testing.T) {
	newBlockingTransport := func(attempts *atomic.Int32, started chan<- struct{}) *http.Client {
		return &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
			attempts.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		})}
	}

	t.Run("external read cancel preserves cause", func(t *testing.T) {
		var attempts atomic.Int32
		started := make(chan struct{}, 1)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
			cfg.HTTPClient = newBlockingTransport(&attempts, started)
		})
		ctx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("custom stop")
		errCh := make(chan error, 1)
		go func() {
			_, err := h.view.BranchHead(ctx, "main")
			errCh <- err
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("request did not start")
		}
		cancel(cause)
		err := recvErr(t, errCh)
		if !errors.Is(err, cause) {
			t.Fatalf("error = %v, want cause %v", err, cause)
		}
		var apiErr *Error
		if errors.As(err, &apiErr) {
			t.Fatalf("error = %#v, want no *Error", apiErr)
		}
		if kind, ok := KindOf(err); ok {
			t.Fatalf("KindOf(%v) = (%q, true), want no rest error kind", err, kind)
		}
		if !strings.Contains(err.Error(), "caller ended") {
			t.Fatalf("error = %q, want caller ended message", err.Error())
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})

	t.Run("external read deadline preserves caller cause", func(t *testing.T) {
		var attempts atomic.Int32
		started := make(chan struct{}, 1)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
			cfg.HTTPClient = newBlockingTransport(&attempts, started)
		})
		ctx := newPipeTestDeadlineContext()
		errCh := make(chan error, 1)
		go func() {
			_, err := h.view.BranchHead(ctx, "main")
			errCh <- err
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("request did not start")
		}
		ctx.expire()
		err := recvErr(t, errCh)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want deadline exceeded cause", err)
		}
		var apiErr *Error
		if errors.As(err, &apiErr) {
			t.Fatalf("error = %#v, want no *Error", apiErr)
		}
		if kind, ok := KindOf(err); ok {
			t.Fatalf("KindOf(%v) = (%q, true), want no rest error kind", err, kind)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})

	t.Run("external read pre-canceled context sends no request", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		ctx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("already stopped")
		cancel(cause)
		_, err := h.view.BranchHead(ctx, "main")
		if !errors.Is(err, cause) {
			t.Fatalf("error = %v, want cause %v", err, cause)
		}
		var apiErr *Error
		if errors.As(err, &apiErr) {
			t.Fatalf("error = %#v, want no *Error", apiErr)
		}
		if requests.Load() != 0 {
			t.Fatalf("requests = %d, want 0", requests.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})

	t.Run("train cancel returns context canceled", func(t *testing.T) {
		var attempts atomic.Int32
		started := make(chan struct{}, 1)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
			cfg.HTTPClient = newBlockingTransport(&attempts, started)
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() {
			_, err := h.view.BranchHead(ctx, "main")
			errCh <- err
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("request did not start")
		}
		cancel()
		err := recvErr(t, errCh)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled unchanged", err)
		}
		var apiErr *Error
		if errors.As(err, &apiErr) {
			t.Fatalf("error = %#v, want no *Error", apiErr)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})

	t.Run("train deadline maps to github timeout", func(t *testing.T) {
		var attempts atomic.Int32
		started := make(chan struct{}, 1)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			cfg.Policy = TrainPolicy()
			cfg.HTTPClient = newBlockingTransport(&attempts, started)
		})
		ctx := newPipeTestDeadlineContext()
		errCh := make(chan error, 1)
		go func() {
			_, err := h.view.BranchHead(ctx, "main")
			errCh <- err
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("request did not start")
		}
		ctx.expire()
		err := recvErr(t, errCh)
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want *Error rather than raw deadline", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != 0 || apiErr.Message != "GitHub request timed out" {
			t.Fatalf("error = %#v, want GitHub timeout", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})
}

func TestPolicyPipelineObservesConditionalResponses(t *testing.T) {
	var (
		requests atomic.Int32
		h        *pipeTestHarness
	)
	resetAt := time.Unix(1700000000, 0).Add(time.Hour)
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "100")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
		if requests.Add(1) == 1 {
			w.Header().Set("ETag", `"e1"`)
			w.Header().Set("X-RateLimit-Remaining", "50")
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "19")
		w.WriteHeader(http.StatusNotModified)
	}
	h = newPipeTestHarness(t, handler, func(cfg *Config) {
		cfg.Policy = ExternalReadPolicy()
	})
	for i := 0; i < 2; i++ {
		sha, err := h.view.BranchHead(context.Background(), "main")
		if err != nil || sha != "ok" {
			t.Fatalf("BranchHead call %d = (%q, %v), want (ok, nil)", i+1, sha, err)
		}
	}
	if requests.Load() != 2 {
		t.Fatalf("requests = %d, want 2", requests.Load())
	}
	until, low := h.factory.admission.externalLow()
	if !low || !until.Equal(resetAt) {
		t.Fatalf("externalLow() = (%v, %v), want (%v, true)", until, low, resetAt)
	}
	if waits := h.after.recorded(); len(waits) != 0 {
		t.Fatalf("waits = %v, want none", waits)
	}
}

func TestPolicyPipelineJobLogAttempts(t *testing.T) {
	t.Run("external read 500 sends once without wait", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		_, err := h.view.getTail(context.Background(), "JobLog", "/repos/owner/repo/actions/jobs/1/logs", 100)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusInternalServerError {
			t.Fatalf("getTail() error = %#v, want github-error with status 500", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})

	t.Run("external read returns tail", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = io.WriteString(w, "logtail")
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		text, err := h.view.getTail(context.Background(), "JobLog", "/repos/owner/repo/actions/jobs/1/logs", 4)
		if err != nil || text != "tail" {
			t.Fatalf("getTail() = (%q, %v), want (tail, nil)", text, err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})
}
