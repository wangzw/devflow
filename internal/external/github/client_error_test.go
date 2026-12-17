package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func clientTestWaitFakeRequests(t *testing.T, s *fakegithub.Server, want int) []fakegithub.Request {
	t.Helper()
	clientTestWait(t, fmt.Sprintf("%d fake requests", want), func() bool {
		return len(s.Requests()) >= want
	})
	return s.Requests()
}

// TestClientAuthenticateFailure checks that Client.Authenticate wraps ErrAuth with the GitHub login problem when gh fails.
func TestClientAuthenticateFailure(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-gh")
	t.Parallel()

	clk := testclock.New(clientTestStart())
	ctx, logs := credentialsContext()
	c, err := New(Options{API: "http://127.0.0.1:1", GH: missing, Clock: clk})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	err = c.Authenticate(ctx)
	if err == nil {
		t.Fatal("Authenticate succeeded, want ErrAuth")
	}
	if !errors.Is(err, ErrAuth) {
		t.Errorf("error %v does not wrap ErrAuth", err)
	}
	for _, want := range []string{"GitHub login problem", "cannot get GitHub login credentials", "cannot run"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientFaultAuth checks that the fakegithub auth fault returns ErrAuth with a login message and a warning log.
func TestClientFaultAuth(t *testing.T) {
	t.Parallel()

	const path = "/repos/acme/repo"
	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
	s.Fail(fakegithub.Fault{Kind: "auth"})
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), Clock: clk}, clientTestToken)

	_, err := c.Get(ctx, path, nil)
	if err == nil {
		t.Fatal("Get succeeded, want ErrAuth")
	}
	if !errors.Is(err, ErrAuth) {
		t.Errorf("error %v does not wrap ErrAuth", err)
	}
	for _, want := range []string{"GitHub login problem", "login expired", path, "HTTP 401", "Bad credentials"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) {
		t.Errorf("error %v also matches another classification", err)
	}
	credentialsAssertNoSecrets(t, err.Error(), clientTestToken)

	reqs := s.Requests()
	if len(reqs) != 1 || reqs[0].Status != http.StatusUnauthorized || !reqs[0].Modelled {
		t.Errorf("requests = %+v, want one modelled 401", reqs)
	}
	records := clientTestLogRecords(t, logs)
	warns := clientTestLevelRecords(records, "WARN")
	if len(warns) != 1 {
		t.Fatalf("WARN records = %v, want 1", warns)
	}
	clientTestAssertReadLog(t, warns[0], clientTestHost(t, s.URL()), path)
	if got, ok := warns[0]["status"].(float64); !ok || int(got) != http.StatusUnauthorized {
		t.Errorf("log status = %v, want 401", warns[0]["status"])
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientFaultRateLimit checks that retry-after, reset-time and no-hint rate-limit faults each return *RateLimited with the expected Until and logs.
func TestClientFaultRateLimit(t *testing.T) {
	t.Parallel()

	const path = "/repos/acme/repo"
	cases := []struct {
		name        string
		setup       func(s *fakegithub.Server, start time.Time)
		wantUntil   time.Duration
		wantStatus  int
		wantMessage string
	}{
		{
			name: "retry-after",
			setup: func(s *fakegithub.Server, start time.Time) {
				s.Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: 90 * time.Second})
			},
			wantUntil:   90 * time.Second,
			wantStatus:  http.StatusTooManyRequests,
			wantMessage: "secondary rate limit",
		},
		{
			name: "reset time",
			setup: func(s *fakegithub.Server, start time.Time) {
				s.SetQuota(5000, 100, start.Add(10*time.Minute))
				s.Fail(fakegithub.Fault{Kind: "rate-limit"})
			},
			wantUntil:   10 * time.Minute,
			wantStatus:  http.StatusForbidden,
			wantMessage: "API rate limit exceeded",
		},
		{
			name: "no hint",
			setup: func(s *fakegithub.Server, start time.Time) {
				s.SetQuota(123, 45, start.Add(2*time.Hour))
				s.Fail(fakegithub.Fault{Kind: "rate-limit", NoHint: true})
			},
			wantUntil:   time.Minute,
			wantStatus:  http.StatusForbidden,
			wantMessage: "secondary rate limit",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			start := clientTestStart()
			clk := testclock.New(start)
			s := fakegithub.New(t, clk.Now)
			s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
			tc.setup(s, start)
			ctx, logs := credentialsContext()
			c := clientTestNew(t, Options{API: s.URL(), Clock: clk}, clientTestToken)

			_, err := c.Get(ctx, path, nil)
			if err == nil {
				t.Fatal("Get succeeded, want *RateLimited")
			}
			var rl *RateLimited
			if !errors.As(err, &rl) {
				t.Fatalf("error %v does not carry *RateLimited", err)
			}
			wantUntil := start.Add(tc.wantUntil)
			if !rl.Until.Equal(wantUntil) {
				t.Errorf("Until = %v, want %v", rl.Until, wantUntil)
			}
			for _, want := range []string{
				path,
				"rate limit",
				fmt.Sprintf("HTTP %d", tc.wantStatus),
				tc.wantMessage,
				clock.Local(wantUntil).Format(time.RFC3339),
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if errors.Is(err, ErrAuth) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnavailable) {
				t.Errorf("error %v also matches another classification", err)
			}
			credentialsAssertNoSecrets(t, err.Error(), clientTestToken)

			if until, paused := c.Pause(); !paused || !until.Equal(wantUntil) {
				t.Errorf("Pause() = (%v, %v), want (%v, true)", until, paused, wantUntil)
			}
			reqs := s.Requests()
			if len(reqs) != 1 || reqs[0].Status != tc.wantStatus || !reqs[0].Modelled || reqs[0].Path != path {
				t.Errorf("requests = %+v, want one modelled %d to %s", reqs, tc.wantStatus, path)
			}

			records := clientTestLogRecords(t, logs)
			pauseWarns := clientTestPauseWarn(records)
			wantLocal := clock.Local(wantUntil).Format(time.RFC3339)
			if len(pauseWarns) != 1 || pauseWarns[0]["until"] != wantLocal {
				t.Errorf("pause warns = %v, want one at %s", pauseWarns, wantLocal)
			}
			failure := clientTestFindReadLog(t, records, "WARN", path, tc.wantStatus)
			clientTestAssertReadLog(t, failure, clientTestHost(t, s.URL()), path)
			credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
		})
	}
}

// TestClientFaultServerError checks that a 502 fault returns ErrUnavailable with the status and message.
func TestClientFaultServerError(t *testing.T) {
	t.Parallel()

	const path = "/repos/acme/repo"
	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
	s.Fail(fakegithub.Fault{Kind: "server-error"})
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), Clock: clk}, clientTestToken)

	_, err := c.Get(ctx, path, nil)
	if err == nil {
		t.Fatal("Get succeeded, want ErrUnavailable")
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("error %v does not wrap ErrUnavailable", err)
	}
	for _, want := range []string{path, "HTTP 502", "Bad Gateway"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if errors.Is(err, ErrAuth) || errors.Is(err, ErrNotFound) {
		t.Errorf("error %v also matches another classification", err)
	}
	credentialsAssertNoSecrets(t, err.Error(), clientTestToken)

	reqs := s.Requests()
	if len(reqs) != 1 || reqs[0].Status != http.StatusBadGateway || !reqs[0].Modelled {
		t.Errorf("requests = %+v, want one modelled 502", reqs)
	}
	records := clientTestLogRecords(t, logs)
	failure := clientTestFindReadLog(t, records, "WARN", path, http.StatusBadGateway)
	clientTestAssertReadLog(t, failure, clientTestHost(t, s.URL()), path)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientTimeoutFault checks that a hanging request times out after 20 seconds on the manual clock and returns ErrUnavailable with a timeout message.
func TestClientTimeoutFault(t *testing.T) {
	t.Parallel()

	const path = "/repos/acme/repo"
	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
	s.Fail(fakegithub.Fault{Kind: "timeout", Times: 1})
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), Clock: clk}, clientTestToken)

	result := make(chan error, 1)
	go func() {
		_, err := c.Get(ctx, path, nil)
		result <- err
	}()

	reqs := clientTestWaitFakeRequests(t, s, 1)
	if reqs[0].Status != 0 || !reqs[0].Modelled || reqs[0].Path != path {
		t.Fatalf("in-flight request = %+v, want modelled status 0 to %s", reqs[0], path)
	}
	select {
	case err := <-result:
		t.Fatalf("Get returned before the clock advanced: %v", err)
	default:
	}

	clk.Advance(20 * time.Second)
	var err error
	select {
	case err = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("Get did not return after advancing 20 seconds")
	}
	if err == nil {
		t.Fatal("Get succeeded, want ErrUnavailable")
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("error %v does not wrap ErrUnavailable", err)
	}
	for _, want := range []string{path, "timed out", (20 * time.Second).String()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if errors.Is(err, ErrAuth) || errors.Is(err, ErrNotFound) {
		t.Errorf("error %v also matches another classification", err)
	}
	credentialsAssertNoSecrets(t, err.Error(), clientTestToken)

	if got := s.Requests(); len(got) != 1 || got[0].Status != 0 {
		t.Errorf("requests = %+v, want one recorded timeout", got)
	}
	records := clientTestLogRecords(t, logs)
	failure := clientTestFindReadLog(t, records, "WARN", path, 0)
	clientTestAssertReadLog(t, failure, clientTestHost(t, s.URL()), path)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)

	page, err := c.Get(ctx, path, nil)
	if err != nil {
		t.Fatalf("Get after timeout fault: %v", err)
	}
	if len(page.Body) == 0 {
		t.Error("Get after timeout fault returned empty body")
	}
	if got := s.Requests(); len(got) != 2 || got[1].Status != http.StatusOK {
		t.Errorf("requests after timeout = %+v, want second status 200", got)
	}
}

// TestClientStatusClasses checks which sentinel error each HTTP status produces and that the text names the path, status and GitHub message.
func TestClientStatusClasses(t *testing.T) {
	t.Parallel()

	const path = "/repos/acme/repo"
	cases := []struct {
		name     string
		status   int
		message  string
		sentinel error
		extra    []string
	}{
		{
			name:     "unauthorized",
			status:   http.StatusUnauthorized,
			message:  "Bad credentials",
			sentinel: ErrAuth,
			extra:    []string{"GitHub login problem", "login expired", "401", "Bad credentials"},
		},
		{
			name:     "forbidden without permission",
			status:   http.StatusForbidden,
			message:  "Resource not accessible by integration",
			sentinel: ErrAuth,
			extra:    []string{"permission denied", "403", "Resource not accessible by integration"},
		},
		{
			name:     "not found",
			status:   http.StatusNotFound,
			message:  "Not Found",
			sentinel: ErrNotFound,
			extra:    []string{"404", "Not Found"},
		},
		{
			name:     "gone",
			status:   http.StatusGone,
			message:  "Gone",
			sentinel: ErrNotFound,
			extra:    []string{"410", "Gone"},
		},
		{
			name:     "conflict",
			status:   http.StatusConflict,
			message:  "Git Repository is empty.",
			sentinel: ErrNotFound,
			extra:    []string{"409", "Git Repository is empty."},
		},
		{
			name:     "internal server error",
			status:   http.StatusInternalServerError,
			message:  "Internal Server Error",
			sentinel: ErrUnavailable,
			extra:    []string{"500", "Internal Server Error"},
		},
		{
			name:     "service unavailable",
			status:   http.StatusServiceUnavailable,
			message:  "Service Unavailable",
			sentinel: ErrUnavailable,
			extra:    []string{"503", "Service Unavailable"},
		},
		{
			name:     "unexpected redirect",
			status:   http.StatusSeeOther,
			message:  "See Other",
			sentinel: ErrUnavailable,
			extra:    []string{"303", "See Other"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"message":%q}`, tc.message)
			}))
			defer srv.Close()

			clk := testclock.New(clientTestStart())
			ctx, logs := credentialsContext()
			c := clientTestNew(t, Options{API: srv.URL, Clock: clk}, clientTestToken)

			_, err := c.Get(ctx, path, nil)
			if err == nil {
				t.Fatal("Get succeeded, want error")
			}
			if !errors.Is(err, tc.sentinel) {
				t.Errorf("error %v does not wrap %v", err, tc.sentinel)
			}
			for _, other := range []error{ErrAuth, ErrNotFound, ErrUnavailable} {
				if !errors.Is(other, tc.sentinel) && errors.Is(err, other) {
					t.Errorf("error %v also wraps %v", err, other)
				}
			}
			for _, want := range append([]string{path, fmt.Sprintf("HTTP %d", tc.status)}, tc.extra...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			credentialsAssertNoSecrets(t, err.Error(), clientTestToken)

			if got := hits.Load(); got != 1 {
				t.Errorf("server hits = %d, want 1", got)
			}
			records := clientTestLogRecords(t, logs)
			failure := clientTestFindReadLog(t, records, "WARN", path, tc.status)
			clientTestAssertReadLog(t, failure, clientTestHost(t, srv.URL), path)
			credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
		})
	}
}

// TestClientTransportAndBodyFailures checks that connection failures and incomplete response bodies return ErrUnavailable without leaking the query or credential.
func TestClientTransportAndBodyFailures(t *testing.T) {
	t.Parallel()

	t.Run("connection failure", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32
		rt := clientTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, &url.Error{Op: req.Method, URL: req.URL.String(), Err: errors.New("dial tcp: connection refused")}
		})
		clk := testclock.New(clientTestStart())
		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: "http://127.0.0.1:1", HTTP: &http.Client{Transport: rt}, Clock: clk}, clientTestToken)

		_, err := c.Get(ctx, "/repos/acme/repo", url.Values{"secret": {"query-secret"}})
		if err == nil {
			t.Fatal("Get succeeded, want ErrUnavailable")
		}
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("error %v does not wrap ErrUnavailable", err)
		}
		for _, want := range []string{"/repos/acme/repo", "connection refused"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "query-secret") {
			t.Errorf("error %q contains the query parameter", err)
		}
		credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
		if got := calls.Load(); got != 1 {
			t.Errorf("transport calls = %d, want 1", got)
		}
		records := clientTestLogRecords(t, logs)
		failure := clientTestFindReadLog(t, records, "WARN", "/repos/acme/repo", 0)
		clientTestAssertReadLog(t, failure, "127.0.0.1:1", "/repos/acme/repo")
		credentialsAssertNoSecrets(t, logs.String(), clientTestToken, "query-secret")
	})

	t.Run("incomplete body", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32
		rt := clientTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       &clientTestErrorBody{data: []byte("partial")},
				Request:    req,
			}, nil
		})
		clk := testclock.New(clientTestStart())
		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: "http://127.0.0.1:1", HTTP: &http.Client{Transport: rt}, Clock: clk}, clientTestToken)

		_, err := c.Get(ctx, "/repos/acme/repo", url.Values{"secret": {"body-secret"}})
		if err == nil {
			t.Fatal("Get succeeded, want ErrUnavailable")
		}
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("error %v does not wrap ErrUnavailable", err)
		}
		for _, want := range []string{"/repos/acme/repo", "response body", "HTTP 200"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "body-secret") {
			t.Errorf("error %q contains the query parameter", err)
		}
		credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
		if got := calls.Load(); got != 1 {
			t.Errorf("transport calls = %d, want 1", got)
		}
		records := clientTestLogRecords(t, logs)
		failure := clientTestFindReadLog(t, records, "WARN", "/repos/acme/repo", http.StatusOK)
		clientTestAssertReadLog(t, failure, "127.0.0.1:1", "/repos/acme/repo")
		credentialsAssertNoSecrets(t, logs.String(), clientTestToken, "body-secret")
	})
}

// TestClientTimeoutDuringBody checks that a response body that stalls after the headers times out only at the 20 second total limit.
func TestClientTimeoutDuringBody(t *testing.T) {
	t.Parallel()

	const path = "/slow"
	started := make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	rt := clientTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		header := make(http.Header)
		header.Set("Content-Type", "application/json")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     header,
			Body:       &clientTestBlockingBody{ctx: req.Context(), started: started, once: &once},
			Request:    req,
		}, nil
	})

	clk := testclock.New(clientTestStart())
	ctxLog, logs := credentialsContext()
	ctx, cancel := context.WithCancel(ctxLog)
	t.Cleanup(cancel)
	c := clientTestNew(t, Options{
		API:   "http://127.0.0.1:1",
		HTTP:  &http.Client{Transport: rt},
		Clock: clk,
	}, clientTestToken)

	result := make(chan error, 1)
	go func() {
		_, err := c.Get(ctx, path, nil)
		result <- err
	}()
	clientTestWaitSignal(t, started, "body read to start")
	select {
	case err := <-result:
		t.Fatalf("Get returned before timeout: %v", err)
	default:
	}
	clk.Advance(19 * time.Second)
	select {
	case err := <-result:
		t.Fatalf("Get returned at 19 seconds: %v", err)
	default:
	}
	clk.Advance(time.Second)
	err := credentialsWaitResult(t, result, "Get after body timeout")
	if err == nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Get error = %v, want ErrUnavailable", err)
	}
	for _, want := range []string{path, "timed out", (20 * time.Second).String()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("transport calls = %d, want 1", got)
	}
	credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
	records := clientTestLogRecords(t, logs)
	failure := clientTestFindReadLog(t, records, "WARN", path, http.StatusOK)
	clientTestAssertReadLog(t, failure, "127.0.0.1:1", path)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

type clientTestBlockingBody struct {
	ctx     context.Context
	started chan struct{}
	once    *sync.Once
}

func (b *clientTestBlockingBody) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *clientTestBlockingBody) Close() error { return nil }

// TestClientCancelDuringBody checks that caller cancellation while reading a rate-limited body returns the cause while still updating the quota pause.
func TestClientCancelDuringBody(t *testing.T) {
	t.Parallel()

	const path = "/slow"
	start := clientTestStart()
	clk := testclock.New(start)
	started := make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	rt := clientTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		header := make(http.Header)
		header.Set("Retry-After", "600")
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     header,
			Body:       &clientTestBlockingBody{ctx: req.Context(), started: started, once: &once},
			Request:    req,
		}, nil
	})

	ctxLog, logs := credentialsContext()
	ctx, cancel := context.WithCancelCause(ctxLog)
	t.Cleanup(func() { cancel(errors.New("test cleanup")) })
	c := clientTestNew(t, Options{
		API:   "http://127.0.0.1:1",
		HTTP:  &http.Client{Transport: rt},
		Clock: clk,
	}, clientTestToken)

	result := make(chan error, 1)
	go func() {
		_, err := c.Get(ctx, path, nil)
		result <- err
	}()
	clientTestWaitSignal(t, started, "body read to start")
	cause := errors.New("caller stopped reading")
	cancel(cause)

	err := credentialsWaitResult(t, result, "Get after body cancellation")
	if !errors.Is(err, cause) {
		t.Fatalf("Get error = %v, want cause %v", err, cause)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Errorf("Get error = %v, must not wrap ErrUnavailable", err)
	}
	var rl *RateLimited
	if errors.As(err, &rl) {
		t.Errorf("Get error = %v, must return caller cause instead of *RateLimited", err)
	}
	wantUntil := start.Add(600 * time.Second)
	if until, paused := c.Pause(); !paused || !until.Equal(wantUntil) {
		t.Errorf("Pause after canceled body = (%v, %v), want (%v, true)", until, paused, wantUntil)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("transport calls = %d, want 1", got)
	}
	credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
	records := clientTestLogRecords(t, logs)
	failure := clientTestFindReadLog(t, records, "WARN", path, http.StatusTooManyRequests)
	clientTestAssertReadLog(t, failure, "127.0.0.1:1", path)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientTimeoutAcrossRedirect checks that redirects share the 20 second request limit: 15 seconds before the redirect plus 5 seconds in the next hop times out.
func TestClientTimeoutAcrossRedirect(t *testing.T) {
	t.Parallel()

	firstArrived := make(chan struct{}, 1)
	secondArrived := make(chan struct{}, 1)
	release := make(chan struct{})
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/first":
			firstArrived <- struct{}{}
			select {
			case <-release:
			case <-stop:
				return
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Location", "/second")
			w.WriteHeader(http.StatusFound)
		case "/second":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"partial":`)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			secondArrived <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-stop:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		close(stop)
		srv.Close()
	})

	clk := testclock.New(clientTestStart())
	ctxLog, logs := credentialsContext()
	ctx, cancel := context.WithCancel(ctxLog)
	t.Cleanup(cancel)
	c := clientTestNew(t, Options{API: srv.URL, Clock: clk}, clientTestToken)

	result := make(chan error, 1)
	go func() {
		_, err := c.Get(ctx, "/first", nil)
		result <- err
	}()
	clientTestWaitSignal(t, firstArrived, "first redirect hop")
	clk.Advance(15 * time.Second)
	select {
	case err := <-result:
		t.Fatalf("Get returned before redirect: %v", err)
	default:
	}
	close(release)
	clientTestWaitSignal(t, secondArrived, "second redirect hop")
	clk.Advance(4 * time.Second)
	select {
	case err := <-result:
		t.Fatalf("Get returned at 19 seconds: %v", err)
	default:
	}
	clk.Advance(time.Second)
	err := credentialsWaitResult(t, result, "Get after redirect timeout")
	if err == nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Get error = %v, want ErrUnavailable", err)
	}
	for _, want := range []string{"/first", "timed out", (20 * time.Second).String()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientLimitsResponseSizeAndErrorMessage checks body size limits, truncated error messages and quota updates when a rate-limited body is cut off.
func TestClientLimitsResponseSizeAndErrorMessage(t *testing.T) {
	t.Parallel()

	t.Run("long unicode message truncated", func(t *testing.T) {
		t.Parallel()

		message := strings.Repeat("é", 1000)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"`+message+`"}`)
		}))
		defer srv.Close()

		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: srv.URL, Clock: testclock.New(clientTestStart())}, clientTestToken)
		_, err := c.Get(ctx, "/repos/acme/repo", nil)
		if err == nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Get error = %v, want ErrUnavailable", err)
		}
		if !utf8.ValidString(err.Error()) {
			t.Error("error text is not valid UTF-8")
		}
		if !strings.Contains(err.Error(), "…") {
			t.Errorf("error %q lacks a truncation mark", err)
		}
		if got := utf8.RuneCountInString(err.Error()); got > maxErrorRunes+300 {
			t.Errorf("error length = %d runes, want bounded near %d", got, maxErrorRunes)
		}
		credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
	})

	t.Run("credential redacted before truncation", func(t *testing.T) {
		t.Parallel()

		message := strings.Repeat("a", maxErrorRunes-10) + clientTestToken + strings.Repeat("b", 200)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"`+message+`"}`)
		}))
		defer srv.Close()

		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: srv.URL, Clock: testclock.New(clientTestStart())}, clientTestToken)
		_, err := c.Get(ctx, "/repos/acme/repo", nil)
		if err == nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Get error = %v, want ErrUnavailable", err)
		}
		credentialsAssertNoSecrets(t, err.Error(), clientTestToken, clientTestToken[:8])
		credentialsAssertNoSecrets(t, logs.String(), clientTestToken, clientTestToken[:8])
		if !strings.Contains(err.Error(), "[masked]") {
			t.Errorf("error %q does not contain the redaction placeholder", err)
		}
		if got := utf8.RuneCountInString(err.Error()); got > maxErrorRunes+300 {
			t.Errorf("error length = %d runes, want bounded near %d", got, maxErrorRunes)
		}
	})

	t.Run("response body too large", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, strings.Repeat("x", 32))
		}))
		defer srv.Close()

		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: srv.URL, Clock: testclock.New(clientTestStart())}, clientTestToken)
		c.bodySize = 16
		_, err := c.Get(ctx, "/big", nil)
		if err == nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Get error = %v, want ErrUnavailable", err)
		}
		for _, want := range []string{"/big", "too large"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "xxxxxxxx") {
			t.Errorf("error %q contains response body", err)
		}
		credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
	})

	t.Run("rate limited truncated body updates pause", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32
		rt := clientTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			header := make(http.Header)
			header.Set("Retry-After", "600")
			return &http.Response{
				StatusCode:    http.StatusTooManyRequests,
				Header:        header,
				Body:          &clientTestErrorBody{data: []byte(`{"message":"secondary rate limit`)},
				ContentLength: 100,
				Request:       req,
			}, nil
		})
		start := clientTestStart()
		clk := testclock.New(start)
		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{
			API:   "http://127.0.0.1:1",
			HTTP:  &http.Client{Transport: rt},
			Clock: clk,
		}, clientTestToken)

		_, err := c.Get(ctx, "/repos/acme/repo", nil)
		var rl *RateLimited
		if !errors.As(err, &rl) {
			t.Fatalf("Get error = %v, want *RateLimited", err)
		}
		wantUntil := start.Add(600 * time.Second)
		if !rl.Until.Equal(wantUntil) {
			t.Errorf("Until = %v, want %v", rl.Until, wantUntil)
		}
		if until, paused := c.Pause(); !paused || !until.Equal(wantUntil) {
			t.Errorf("Pause = (%v, %v), want (%v, true)", until, paused, wantUntil)
		}
		_, err = c.Get(ctx, "/repos/acme/repo", nil)
		if !errors.As(err, &rl) {
			t.Fatalf("second Get error = %v, want *RateLimited", err)
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("transport calls = %d, want 1", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
	})
}
