package github

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type refsTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newRefsTestClock() *refsTestClock {
	return &refsTestClock{now: time.Unix(1700000000, 0)}
}

func (c *refsTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *refsTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type refsTestAfter struct {
	mu    sync.Mutex
	clock *refsTestClock
	calls []time.Duration
}

func newRefsTestAfter(clock *refsTestClock) *refsTestAfter {
	return &refsTestAfter{clock: clock}
}

func (a *refsTestAfter) After(d time.Duration) <-chan time.Time {
	a.clock.Advance(d)
	a.mu.Lock()
	a.calls = append(a.calls, d)
	a.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- a.clock.Now()
	return ch
}

type refsTestRequest struct {
	method string
	path   string
	header http.Header
	body   string
}

type refsTestRecorder struct {
	mu   sync.Mutex
	reqs []refsTestRequest
}

func (r *refsTestRecorder) capture(req *http.Request) refsTestRequest {
	body, _ := io.ReadAll(req.Body)
	seen := refsTestRequest{
		method: req.Method,
		path:   req.URL.Path,
		header: req.Header.Clone(),
		body:   string(body),
	}
	r.mu.Lock()
	r.reqs = append(r.reqs, seen)
	r.mu.Unlock()
	return seen
}

func (r *refsTestRecorder) all() []refsTestRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]refsTestRequest(nil), r.reqs...)
}

func (r *refsTestRecorder) matching(method, path string) []refsTestRequest {
	var out []refsTestRequest
	for _, req := range r.all() {
		if req.method == method && req.path == path {
			out = append(out, req)
		}
	}
	return out
}

func refsTestWriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != "" {
		_, _ = io.WriteString(w, body)
	}
}

type refsTestHarness struct {
	clock *refsTestClock
	after *refsTestAfter
	view  Client
	cache *etagCache
}

func newRefsTestHarness(t *testing.T, handler http.HandlerFunc, mutate func(*Config)) *refsTestHarness {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	clock := newRefsTestClock()
	after := newRefsTestAfter(clock)
	budget := Budget{perTick: 64, limit: 5000, reserve: 500, backoffMax: 20 * time.Second}
	cfg := Config{
		Owner:          "owner",
		Repo:           "repo",
		BaseURL:        server.URL,
		Token:          "secret-token",
		Now:            clock.Now,
		After:          after.After,
		RequestTimeout: 2 * time.Second,
		BackoffMax:     budget.backoffMax,
		Budget:         budget,
		ETagCapacity:   16,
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
	return &refsTestHarness{
		clock: clock,
		after: after,
		view:  f.View("main"),
		cache: fac.cache,
	}
}

func refsTestError(t *testing.T, err error) *Error {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want *Error")
	}
	var ghErr *Error
	if !errors.As(err, &ghErr) {
		t.Fatalf("error = %T %v, want *Error", err, err)
	}
	return ghErr
}
