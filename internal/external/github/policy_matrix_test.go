package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const (
	policyMatrixChecksPath = "/repos/owner/repo/commits/abc/check-runs"
	policyMatrixJobLogPath = "/repos/owner/repo/actions/jobs/1/logs"
	policyMatrixPullPath   = "/repos/owner/repo/pulls/7"
	policyMatrixBranch     = "train/main/seg-1"
	policyMatrixRefPath    = "/repos/owner/repo/git/refs/heads/" + policyMatrixBranch
	policyMatrixHeadPath   = "/repos/owner/repo/git/ref/heads/" + policyMatrixBranch
)

func policyMatrixTestError(t *testing.T, err error) *Error {
	t.Helper()
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr == nil {
		t.Fatalf("error = %v (%T), want *Error", err, err)
	}
	return apiErr
}

func policyMatrixFixJitter(fac *factory) {
	fac.admission.mu.Lock()
	fac.admission.jitter = func(limit time.Duration) time.Duration { return limit }
	fac.admission.mu.Unlock()
}

func policyMatrixAssertWaits(t *testing.T, got, want []time.Duration) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("waits = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("waits = %v, want %v", got, want)
		}
	}
}

// TestPolicyMatrix covers each row of the named-policy behavior matrix through
// the shared request pipeline for both ExternalReadPolicy and TrainPolicy.
func TestPolicyMatrix(t *testing.T) {
	t.Run("retry attempts", testPolicyMatrixRetryAttempts)
	t.Run("rate limit send and wait", testPolicyMatrixRateLimit)
	t.Run("per tick budget", testPolicyMatrixTick)
	t.Run("quota reservation and priority", testPolicyMatrixReservation)
	t.Run("backoff", testPolicyMatrixBackoff)
	t.Run("low quota", testPolicyMatrixLowQuota)
	t.Run("401 block and probe", testPolicyMatrixUnauthorized)
	t.Run("request timeout and cancel", testPolicyMatrixTimeoutAndCancel)
	t.Run("find check request read", testPolicyMatrixFindCheckRequest)
	t.Run("write unknown result", testPolicyMatrixWriteUnknown)
	t.Run("read and write error classification", testPolicyMatrixErrorClassification)
	t.Run("redirects", testPolicyMatrixRedirects)
	t.Run("credential probe termination", testPolicyMatrixCredentialProbeTermination)
}

func testPolicyMatrixRetryAttempts(t *testing.T) {
	statusResponder := func(status int, body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, status, body)
		}
	}
	readOp := func(t *testing.T, h *pipeTestHarness) (int, error) {
		var out map[string]any
		err := h.view.getJSON(context.Background(), "CheckRuns", policyMatrixChecksPath, nil, false, &out)
		return 0, err
	}
	jobLogOp := func(t *testing.T, h *pipeTestHarness) (int, error) {
		_, err := h.view.getTail(context.Background(), "JobLog", policyMatrixJobLogPath, 100)
		return 0, err
	}
	writeOp := func(t *testing.T, h *pipeTestHarness) (int, error) {
		resp, err := h.view.doWrite(context.Background(), "CloseCheckRequest", http.MethodPatch,
			policyMatrixPullPath, nil, map[string]string{"state": "closed"}, true)
		return resp.Status, err
	}
	rerunOp := func(t *testing.T, h *pipeTestHarness) (int, error) {
		_, err := h.view.RerunFailedJobs(context.Background(), 1)
		return 0, err
	}
	cases := []struct {
		name              string
		policy            Policy
		respond           func(http.ResponseWriter, *http.Request)
		transportErr      bool
		run               func(*testing.T, *pipeTestHarness) (int, error)
		wantRequests      int32
		wantWaits         []time.Duration
		wantErr           bool
		wantKind          Kind
		wantStatus        int
		wantMay           bool
		wantBackoff       int
		checkBackoffState bool
	}{
		{
			name:              "external read 5xx read single attempt",
			policy:            ExternalReadPolicy(),
			respond:           statusResponder(http.StatusBadGateway, `{"message":"upstream failure"}`),
			run:               readOp,
			wantRequests:      1,
			wantErr:           true,
			wantKind:          GitHub,
			wantStatus:        http.StatusBadGateway,
			wantBackoff:       0,
			checkBackoffState: true,
		},
		{
			name:              "train 5xx read retries with backoff",
			policy:            TrainPolicy(),
			respond:           statusResponder(http.StatusBadGateway, `{"message":"upstream failure"}`),
			run:               readOp,
			wantRequests:      3,
			wantWaits:         []time.Duration{time.Second, 2 * time.Second},
			wantErr:           true,
			wantKind:          GitHub,
			wantStatus:        http.StatusBadGateway,
			wantBackoff:       3,
			checkBackoffState: true,
		},
		{
			name:              "external read transport failure single attempt",
			policy:            ExternalReadPolicy(),
			respond:           statusResponder(http.StatusOK, `{}`),
			transportErr:      true,
			run:               readOp,
			wantRequests:      1,
			wantErr:           true,
			wantKind:          GitHub,
			wantStatus:        0,
			wantBackoff:       0,
			checkBackoffState: true,
		},
		{
			name:              "train transport failure retries with backoff",
			policy:            TrainPolicy(),
			respond:           statusResponder(http.StatusOK, `{}`),
			transportErr:      true,
			run:               readOp,
			wantRequests:      3,
			wantWaits:         []time.Duration{time.Second, 2 * time.Second},
			wantErr:           true,
			wantKind:          GitHub,
			wantStatus:        0,
			wantBackoff:       3,
			checkBackoffState: true,
		},
		{
			name:              "external read job log single attempt",
			policy:            ExternalReadPolicy(),
			respond:           statusResponder(http.StatusInternalServerError, `{"message":"boom"}`),
			run:               jobLogOp,
			wantRequests:      1,
			wantErr:           true,
			wantKind:          GitHub,
			wantStatus:        http.StatusInternalServerError,
			wantBackoff:       0,
			checkBackoffState: true,
		},
		{
			name:              "train job log retries with backoff",
			policy:            TrainPolicy(),
			respond:           statusResponder(http.StatusInternalServerError, `{"message":"boom"}`),
			run:               jobLogOp,
			wantRequests:      3,
			wantWaits:         []time.Duration{time.Second, 2 * time.Second},
			wantErr:           true,
			wantKind:          GitHub,
			wantStatus:        http.StatusInternalServerError,
			wantBackoff:       3,
			checkBackoffState: true,
		},
		{
			name:         "external read rejects retryable write",
			policy:       ExternalReadPolicy(),
			respond:      statusResponder(http.StatusBadGateway, `{"message":"upstream failure"}`),
			run:          writeOp,
			wantRequests: 0,
			wantErr:      true,
			wantKind:     GitHub,
			wantStatus:   0,
		},
		{
			name:         "train retryable write retries with backoff",
			policy:       TrainPolicy(),
			respond:      statusResponder(http.StatusBadGateway, `{"message":"upstream failure"}`),
			run:          writeOp,
			wantRequests: 3,
			wantWaits:    []time.Duration{time.Second, 2 * time.Second},
			wantErr:      false,
			wantStatus:   http.StatusBadGateway,
		},
		{
			name:         "external read rejects rerun failed jobs",
			policy:       ExternalReadPolicy(),
			respond:      statusResponder(http.StatusInternalServerError, `{"message":"boom"}`),
			run:          rerunOp,
			wantRequests: 0,
			wantErr:      true,
			wantKind:     GitHub,
			wantStatus:   0,
		},
		{
			name:         "train rerun failed jobs once",
			policy:       TrainPolicy(),
			respond:      statusResponder(http.StatusInternalServerError, `{"message":"boom"}`),
			run:          rerunOp,
			wantRequests: 1,
			wantErr:      true,
			wantKind:     GitHub,
			wantStatus:   http.StatusInternalServerError,
			wantMay:      true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				tc.respond(w, r)
			}
			h := newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = tc.policy
				if tc.transportErr {
					cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
						requests.Add(1)
						return nil, errors.New("dial refused")
					})}
				}
			})
			if tc.transportErr {
				// The custom transport counts attempts itself and never reaches the handler.
				requests.Store(0)
			}
			policyMatrixFixJitter(h.factory)
			status, err := tc.run(t, h)
			if tc.wantErr {
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != tc.wantKind || apiErr.Status != tc.wantStatus || apiErr.MayHaveSucceeded != tc.wantMay {
					t.Fatalf("error = %#v, want kind %s status %d may=%v", apiErr, tc.wantKind, tc.wantStatus, tc.wantMay)
				}
			} else {
				if err != nil {
					t.Fatalf("operation error = %v, want nil", err)
				}
				if status != tc.wantStatus {
					t.Fatalf("status = %d, want %d", status, tc.wantStatus)
				}
			}
			if got := requests.Load(); got != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", got, tc.wantRequests)
			}
			policyMatrixAssertWaits(t, h.after.recorded(), tc.wantWaits)
			if tc.checkBackoffState {
				h.factory.admission.mu.Lock()
				backoffAttempt := h.factory.admission.backoffAttempt
				h.factory.admission.mu.Unlock()
				if backoffAttempt != tc.wantBackoff {
					t.Fatalf("backoffAttempt = %d, want %d", backoffAttempt, tc.wantBackoff)
				}
			}
		})
	}
}

func testPolicyMatrixRateLimit(t *testing.T) {
	start := time.Unix(1700000000, 0)
	reset := start.Add(30 * time.Second)
	primaryHeader := externalTestHeaders(5000, 0, reset)
	cases := []struct {
		name            string
		policy          Policy
		status          int
		header          http.Header
		body            string
		wantFirstStatus int
		wantFirstRetry  time.Duration
		wantFirstReset  time.Time
		wantWait        time.Duration
	}{
		{
			name:            "external read 403 primary reset fast fails",
			policy:          ExternalReadPolicy(),
			status:          http.StatusForbidden,
			header:          primaryHeader,
			body:            `{"message":"API rate limit exceeded"}`,
			wantFirstStatus: http.StatusForbidden,
			wantFirstReset:  reset,
			wantWait:        30 * time.Second,
		},
		{
			name:            "train 403 primary reset waits for reset",
			policy:          TrainPolicy(),
			status:          http.StatusForbidden,
			header:          primaryHeader,
			body:            `{"message":"API rate limit exceeded"}`,
			wantFirstStatus: http.StatusForbidden,
			wantFirstReset:  reset,
			wantWait:        30 * time.Second,
		},
		{
			name:            "external read 429 retry-after fast fails",
			policy:          ExternalReadPolicy(),
			status:          http.StatusTooManyRequests,
			header:          externalTestHeader("Retry-After", "60"),
			body:            `{"message":"secondary rate limit"}`,
			wantFirstStatus: http.StatusTooManyRequests,
			wantFirstRetry:  60 * time.Second,
			wantWait:        60 * time.Second,
		},
		{
			name:            "train 429 retry-after waits",
			policy:          TrainPolicy(),
			status:          http.StatusTooManyRequests,
			header:          externalTestHeader("Retry-After", "60"),
			body:            `{"message":"secondary rate limit"}`,
			wantFirstStatus: http.StatusTooManyRequests,
			wantFirstRetry:  60 * time.Second,
			wantWait:        60 * time.Second,
		},
		{
			name:            "external read secondary marker fast fails",
			policy:          ExternalReadPolicy(),
			status:          http.StatusForbidden,
			header:          externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "1000"),
			body:            `{"message":"You have exceeded a secondary rate limit"}`,
			wantFirstStatus: http.StatusForbidden,
			wantFirstRetry:  60 * time.Second,
			wantWait:        time.Minute,
		},
		{
			name:            "train secondary marker waits",
			policy:          TrainPolicy(),
			status:          http.StatusForbidden,
			header:          externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "1000"),
			body:            `{"message":"You have exceeded a secondary rate limit"}`,
			wantFirstStatus: http.StatusForbidden,
			wantFirstRetry:  60 * time.Second,
			wantWait:        60 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 {
					for key, values := range tc.header {
						w.Header()[key] = append([]string(nil), values...)
					}
					pipeTestWriteJSON(w, tc.status, tc.body)
					return
				}
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			}
			h := newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = tc.policy
			})
			_, err := h.view.BranchHead(context.Background(), "main")
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != RateLimited || apiErr.Status != tc.wantFirstStatus {
				t.Fatalf("first error = %#v, want rate-limited status %d", apiErr, tc.wantFirstStatus)
			}
			if apiErr.RetryAfter != tc.wantFirstRetry {
				t.Fatalf("first RetryAfter = %v, want %v", apiErr.RetryAfter, tc.wantFirstRetry)
			}
			if !apiErr.ResetAt.Equal(tc.wantFirstReset) {
				t.Fatalf("first ResetAt = %v, want %v", apiErr.ResetAt, tc.wantFirstReset)
			}
			if tc.policy.kind == policyExternalRead {
				_, err = h.view.BranchHead(context.Background(), "main")
				pausedErr := policyMatrixTestError(t, err)
				if pausedErr.Kind != RateLimited || pausedErr.Status != 0 {
					t.Fatalf("paused error = %#v, want rate-limited status 0", pausedErr)
				}
				if pausedErr.RetryAfter != tc.wantWait {
					t.Fatalf("paused RetryAfter = %v, want %v", pausedErr.RetryAfter, tc.wantWait)
				}
				if wantUntil := start.Add(tc.wantWait); !pausedErr.ResetAt.Equal(wantUntil) {
					t.Fatalf("paused ResetAt = %v, want %v", pausedErr.ResetAt, wantUntil)
				}
				if requests.Load() != 1 {
					t.Fatalf("requests while paused = %d, want 1", requests.Load())
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits while paused = %v, want none", waits)
				}
				until, paused := h.factory.Pause()
				if !paused || !until.Equal(start.Add(tc.wantWait)) {
					t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, start.Add(tc.wantWait))
				}
				h.clock.Advance(tc.wantWait)
				sha, resumeErr := h.view.BranchHead(context.Background(), "main")
				if resumeErr != nil || sha != "ok" {
					t.Fatalf("BranchHead after pause = (%q, %v), want (ok, nil)", sha, resumeErr)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests after resume = %d, want 2", requests.Load())
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits after resume = %v, want none", waits)
				}
				return
			}
			sha, waitErr := h.view.BranchHead(context.Background(), "main")
			if waitErr != nil || sha != "ok" {
				t.Fatalf("waited BranchHead = (%q, %v), want (ok, nil)", sha, waitErr)
			}
			if requests.Load() != 2 {
				t.Fatalf("requests after wait = %d, want 2", requests.Load())
			}
			policyMatrixAssertWaits(t, h.after.recorded(), []time.Duration{tc.wantWait})
			if _, paused := h.factory.Pause(); paused {
				t.Fatal("Pause() = true after successful wait, want false")
			}
		})
	}
}

func testPolicyMatrixTick(t *testing.T) {
	cases := []struct {
		name          string
		policy        Policy
		wantRequests  int32
		wantTickNil   bool
		wantTickCount int
		wantSecondRej bool
	}{
		{
			name:          "external read ignores tick budgets",
			policy:        ExternalReadPolicy(),
			wantRequests:  5,
			wantTickNil:   true,
			wantTickCount: 0,
		},
		{
			name:          "train enforces per-view tick and skips discovery",
			policy:        TrainPolicy(),
			wantRequests:  4,
			wantTickCount: 1,
			wantSecondRej: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path == "/repos/owner/repo/actions/runners" {
					pipeTestWriteJSON(w, http.StatusOK, `{"total_count":0,"runners":[]}`)
					return
				}
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			}
			h := newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = tc.policy
				cfg.Budget = Budget{perTick: 1, limit: 1000, reserve: 10}
			})
			ctx := context.Background()
			viewA := h.factory.View("a")
			if _, err := viewA.Runners(ctx, nil); err != nil {
				t.Fatalf("view A Runners() call 1 error = %v, want nil", err)
			}
			if _, err := viewA.Runners(ctx, nil); err != nil {
				t.Fatalf("view A Runners() call 2 error = %v, want nil", err)
			}
			if _, err := viewA.BranchHead(ctx, "main"); err != nil {
				t.Fatalf("view A BranchHead() first error = %v, want nil", err)
			}
			_, err := viewA.BranchHead(ctx, "main")
			if tc.wantSecondRej {
				if kind, ok := KindOf(err); !ok || kind != RateLimited {
					t.Fatalf("view A second BranchHead() error = %v, want rate-limited", err)
				}
			} else if err != nil {
				t.Fatalf("view A second BranchHead() error = %v, want nil", err)
			}
			viewB := h.factory.View("b")
			if _, err := viewB.BranchHead(ctx, "main"); err != nil {
				t.Fatalf("view B BranchHead() error = %v, want nil", err)
			}
			if got := requests.Load(); got != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", got, tc.wantRequests)
			}
			if waits := h.after.recorded(); len(waits) != 0 {
				t.Fatalf("waits = %v, want none", waits)
			}
			tick := viewA.(*clientView).tick
			if tc.wantTickNil {
				if tick != nil {
					t.Fatalf("ExternalRead view tick = %+v, want nil", tick)
				}
				return
			}
			if tick == nil {
				t.Fatal("Train view tick = nil, want counter")
			}
			if got := tick.count(); got != tc.wantTickCount {
				t.Fatalf("view A tick count = %d, want %d", got, tc.wantTickCount)
			}
		})
	}
}

func testPolicyMatrixReservation(t *testing.T) {
	start := time.Unix(1700000000, 0)
	resetAt := start.Add(time.Hour)
	cases := []struct {
		name            string
		policy          Policy
		remaining       string
		wantRequests    int32
		wantReads       int
		wantThirdReject bool
		wantEmergency   bool
		wantLow         bool
	}{
		{
			name:         "external read ignores quota reserve",
			policy:       ExternalReadPolicy(),
			remaining:    "1",
			wantRequests: 3,
			wantReads:    3,
			wantLow:      true,
		},
		{
			name:            "train enforces reserve and allows emergency",
			policy:          TrainPolicy(),
			remaining:       "3",
			wantRequests:    3,
			wantReads:       2,
			wantThirdReject: true,
			wantEmergency:   true,
			wantLow:         true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method == http.MethodPatch && r.URL.Path == "/repos/owner/repo/git/refs/heads/main" {
					pipeTestWriteJSON(w, http.StatusOK, `{"ref":"refs/heads/main","object":{"sha":"H"}}`)
					return
				}
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", tc.remaining)
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			}
			h := newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = tc.policy
				cfg.Budget = Budget{perTick: 10, limit: 5000, reserve: 2}
			})
			ctx := context.Background()
			reads := 0
			for i := 0; i < 3; i++ {
				sha, err := h.view.BranchHead(ctx, "main")
				if i < tc.wantReads {
					if err != nil || sha != "ok" {
						t.Fatalf("BranchHead() call %d = (%q, %v), want (ok, nil)", i+1, sha, err)
					}
					reads++
					continue
				}
				apiErr := policyMatrixTestError(t, err)
				if tc.wantThirdReject {
					if apiErr.Kind != RateLimited {
						t.Fatalf("BranchHead() call %d error = %#v, want rate-limited", i+1, apiErr)
					}
				} else {
					t.Fatalf("BranchHead() call %d error = %v, want nil", i+1, err)
				}
			}
			if reads != tc.wantReads {
				t.Fatalf("successful reads = %d, want %d", reads, tc.wantReads)
			}
			if tc.wantEmergency {
				if err := h.view.UpdateRef(ctx, "main", "H"); err != nil {
					t.Fatalf("UpdateRef() at reserve error = %v, want nil", err)
				}
			}
			if got := requests.Load(); got != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", got, tc.wantRequests)
			}
			if waits := h.after.recorded(); len(waits) != 0 {
				t.Fatalf("waits = %v, want none", waits)
			}
			until, low := h.factory.Low()
			if low != tc.wantLow {
				t.Fatalf("Low() = (%v, %v), want low %v", until, low, tc.wantLow)
			}
			if tc.wantLow && !until.Equal(resetAt) {
				t.Fatalf("Low() until = %v, want %v", until, resetAt)
			}
			h.factory.admission.mu.Lock()
			tokens, remaining := h.factory.admission.tokens, h.factory.admission.remaining
			waiters := len(h.factory.admission.waiters)
			h.factory.admission.mu.Unlock()
			if waiters != 0 {
				t.Fatalf("waiters = %d, want 0", waiters)
			}
			if tc.policy.kind == policyExternalRead {
				if tokens != 5000 || remaining != 5000 {
					t.Fatalf("train quota bucket changed under ExternalRead: tokens=%v remaining=%d", tokens, remaining)
				}
			}
		})
	}

	t.Run("train purpose priority admits emergency first", func(t *testing.T) {
		cases := []struct {
			name  string
			first requestPurpose
			then  requestPurpose
		}{
			{name: "write then emergency", first: write, then: emergency},
			{name: "emergency then write", first: emergency, then: write},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				clk := newFakeClock()
				after := newFakeAfter()
				g := newAdmission(Budget{limit: 1}, clk.Now, after.After)
				h := http.Header{}
				h.Set("Retry-After", "30")
				g.observe(http.StatusTooManyRequests, h, clk.Now())
				tick := newTickCounter(64)
				firstCh := make(chan error, 1)
				secondCh := make(chan error, 1)
				go func() { firstCh <- g.acquire(context.Background(), tc.first, tick) }()
				firstCall := after.next(t)
				if firstCall.d != 30*time.Second {
					t.Fatalf("first wait = %v, want 30s", firstCall.d)
				}
				go func() { secondCh <- g.acquire(context.Background(), tc.then, tick) }()
				secondCall := after.next(t)
				if secondCall.d != 30*time.Second {
					t.Fatalf("second wait = %v, want 30s", secondCall.d)
				}
				waitForWaiters(t, g, 2)
				clk.Advance(30 * time.Second)
				firstCall.fire(clk.Now())
				secondCall.fire(clk.Now())
				results := map[requestPurpose]error{
					tc.first: recvErr(t, firstCh),
					tc.then:  recvErr(t, secondCh),
				}
				if results[emergency] != nil {
					t.Fatalf("emergency acquire error = %v, want nil", results[emergency])
				}
				if !errors.Is(results[write], errBudgetExhausted) {
					t.Fatalf("write acquire error = %v, want errBudgetExhausted", results[write])
				}
			})
		}
	})
}

func testPolicyMatrixBackoff(t *testing.T) {
	start := time.Unix(1700000000, 0)
	lowReset := start.Add(5 * time.Minute)
	exhaustedReset := start.Add(45 * time.Second)
	lowHeader := externalTestHeaders(5000, 999, lowReset)
	exhaustedHeader := externalTestHeaders(5000, 0, exhaustedReset)
	cases := []struct {
		name               string
		policy             Policy
		backoffMax         time.Duration
		header             http.Header
		wantRequests       int32
		wantWaits          []time.Duration
		wantLow            bool
		wantLowUntil       time.Time
		wantPause          bool
		wantPauseUntil     time.Time
		wantBackoffPause   time.Duration
		wantBackoffAttempt int
		wantBackoff        time.Duration
	}{
		{
			name:               "external read 5xx updates low quota without backoff",
			policy:             ExternalReadPolicy(),
			header:             lowHeader,
			wantRequests:       1,
			wantLow:            true,
			wantLowUntil:       lowReset,
			wantBackoffAttempt: 0,
		},
		{
			name:               "external read 5xx exhausted quota pauses",
			policy:             ExternalReadPolicy(),
			header:             exhaustedHeader,
			wantRequests:       1,
			wantLow:            true,
			wantLowUntil:       exhaustedReset,
			wantPause:          true,
			wantPauseUntil:     exhaustedReset,
			wantBackoffAttempt: 0,
		},
		{
			name:               "train 5xx retries with backoff",
			policy:             TrainPolicy(),
			header:             lowHeader,
			wantRequests:       3,
			wantWaits:          []time.Duration{time.Second, 2 * time.Second},
			wantLow:            true,
			wantLowUntil:       lowReset,
			wantPause:          true,
			wantBackoffPause:   4 * time.Second,
			wantBackoffAttempt: 3,
			wantBackoff:        4 * time.Second,
		},
		{
			name:               "train backoff max override caps delay",
			policy:             TrainPolicy(),
			backoffMax:         3 * time.Second,
			header:             lowHeader,
			wantRequests:       3,
			wantWaits:          []time.Duration{time.Second, 2 * time.Second},
			wantLow:            true,
			wantLowUntil:       lowReset,
			wantPause:          true,
			wantBackoffPause:   3 * time.Second,
			wantBackoffAttempt: 3,
			wantBackoff:        3 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				for key, values := range tc.header {
					w.Header()[key] = append([]string(nil), values...)
				}
				pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"upstream failure"}`)
			}
			h := newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = tc.policy
				cfg.BackoffMax = tc.backoffMax
			})
			policyMatrixFixJitter(h.factory)
			_, err := h.view.BranchHead(context.Background(), "main")
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusBadGateway {
				t.Fatalf("error = %#v, want github-error status 502", apiErr)
			}
			if got := requests.Load(); got != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", got, tc.wantRequests)
			}
			policyMatrixAssertWaits(t, h.after.recorded(), tc.wantWaits)
			lowUntil, low := h.factory.Low()
			if low != tc.wantLow || (low && !lowUntil.Equal(tc.wantLowUntil)) {
				t.Fatalf("Low() = (%v, %v), want (%v, %v)", lowUntil, low, tc.wantLowUntil, tc.wantLow)
			}
			pauseUntil, paused := h.factory.Pause()
			if paused != tc.wantPause {
				t.Fatalf("Pause() = (%v, %v), want paused %v", pauseUntil, paused, tc.wantPause)
			}
			switch {
			case tc.wantPauseUntil != time.Time{}:
				if !pauseUntil.Equal(tc.wantPauseUntil) {
					t.Fatalf("Pause() until = %v, want %v", pauseUntil, tc.wantPauseUntil)
				}
			case tc.wantBackoffPause > 0:
				if !pauseUntil.Equal(h.clock.Now().Add(tc.wantBackoffPause)) {
					t.Fatalf("Pause() until = %v, want %v", pauseUntil, h.clock.Now().Add(tc.wantBackoffPause))
				}
			}
			h.factory.admission.mu.Lock()
			backoffAttempt := h.factory.admission.backoffAttempt
			backoff := h.factory.admission.backoff
			h.factory.admission.mu.Unlock()
			if backoffAttempt != tc.wantBackoffAttempt {
				t.Fatalf("backoffAttempt = %d, want %d", backoffAttempt, tc.wantBackoffAttempt)
			}
			if backoff != tc.wantBackoff {
				t.Fatalf("backoff = %v, want %v", backoff, tc.wantBackoff)
			}
		})
	}
}

func testPolicyMatrixLowQuota(t *testing.T) {
	start := time.Unix(1700000000, 0)
	resetAt := start.Add(5 * time.Minute)
	states := []struct {
		name      string
		limit     int64
		remaining int64
		wantLow   bool
	}{
		{name: "at twenty percent", limit: 100, remaining: 20, wantLow: false},
		{name: "below twenty percent", limit: 100, remaining: 19, wantLow: true},
		{name: "still low blocks nothing", limit: 100, remaining: 19, wantLow: true},
		{name: "recovered", limit: 100, remaining: 21, wantLow: false},
		{name: "default quota boundary", limit: 5000, remaining: 999, wantLow: true},
	}
	cases := []struct {
		name   string
		policy Policy
	}{
		{name: "external read", policy: ExternalReadPolicy()},
		{name: "train", policy: TrainPolicy()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu        sync.Mutex
				limit     int64 = 100
				remaining int64 = 20
			)
			var requests atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				mu.Lock()
				l, rem := limit, remaining
				mu.Unlock()
				w.Header().Set("X-RateLimit-Limit", strconv.FormatInt(l, 10))
				w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(rem, 10))
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			}
			h := newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = tc.policy
				cfg.Budget = Budget{perTick: 64, limit: 5000, reserve: 1}
			})
			for _, state := range states {
				mu.Lock()
				limit, remaining = state.limit, state.remaining
				mu.Unlock()
				sha, err := h.view.BranchHead(context.Background(), "main")
				if err != nil || sha != "ok" {
					t.Fatalf("%s BranchHead() = (%q, %v), want (ok, nil)", state.name, sha, err)
				}
				until, low := h.factory.Low()
				if low != state.wantLow {
					t.Fatalf("%s Low() = (%v, %v), want low %v", state.name, until, low, state.wantLow)
				}
				if state.wantLow && !until.Equal(resetAt) {
					t.Fatalf("%s Low() until = %v, want %v", state.name, until, resetAt)
				}
				if !state.wantLow && !until.IsZero() {
					t.Fatalf("%s Low() zero until = %v, want zero", state.name, until)
				}
			}
			if got := requests.Load(); got != int32(len(states)) {
				t.Fatalf("requests = %d, want %d", got, len(states))
			}
			if waits := h.after.recorded(); len(waits) != 0 {
				t.Fatalf("waits = %v, want none", waits)
			}
			h.clock.Advance(resetAt.Sub(h.clock.Now()))
			if until, low := h.factory.Low(); low || !until.IsZero() {
				t.Fatalf("Low() at reset = (%v, %v), want (zero, false)", until, low)
			}
		})
	}
}

func testPolicyMatrixUnauthorized(t *testing.T) {
	type authStep struct {
		advance      time.Duration
		wantErr      bool
		wantKind     Kind
		wantStatus   int
		wantRequests int32
	}
	cases := []struct {
		name      string
		policy    Policy
		responses []int
		steps     []authStep
	}{
		{
			name:      "external read blocks 401 and probes once",
			policy:    ExternalReadPolicy(),
			responses: []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusOK, http.StatusOK},
			steps: []authStep{
				{wantErr: true, wantKind: Auth, wantStatus: http.StatusUnauthorized, wantRequests: 1},
				{wantErr: true, wantKind: Auth, wantStatus: 0, wantRequests: 1},
				{advance: 9 * time.Minute, wantErr: true, wantKind: Auth, wantStatus: 0, wantRequests: 1},
				{advance: time.Minute, wantErr: true, wantKind: Auth, wantStatus: http.StatusForbidden, wantRequests: 2},
				{wantErr: true, wantKind: Auth, wantStatus: 0, wantRequests: 2},
				{advance: 10 * time.Minute, wantErr: false, wantRequests: 3},
				{wantErr: false, wantRequests: 4},
			},
		},
		{
			name:      "train returns auth without blocking",
			policy:    TrainPolicy(),
			responses: []int{http.StatusUnauthorized},
			steps: []authStep{
				{wantErr: true, wantKind: Auth, wantStatus: http.StatusUnauthorized, wantRequests: 1},
				{wantErr: true, wantKind: Auth, wantStatus: http.StatusUnauthorized, wantRequests: 2},
				{wantErr: true, wantKind: Auth, wantStatus: http.StatusUnauthorized, wantRequests: 3},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			var mu sync.Mutex
			responseIndex := 0
			handler := func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				mu.Lock()
				idx := responseIndex
				if idx >= len(tc.responses) {
					idx = len(tc.responses) - 1
				}
				status := tc.responses[idx]
				responseIndex++
				mu.Unlock()
				if status == http.StatusOK {
					pipeTestWriteJSON(w, status, `{"object":{"sha":"ok"}}`)
					return
				}
				pipeTestWriteJSON(w, status, `{"message":"Forbidden"}`)
			}
			h := newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = tc.policy
			})
			for i, step := range tc.steps {
				if step.advance > 0 {
					h.clock.Advance(step.advance)
				}
				sha, err := h.view.BranchHead(context.Background(), "main")
				if step.wantErr {
					if apiErr := policyMatrixTestError(t, err); apiErr.Kind != step.wantKind || apiErr.Status != step.wantStatus {
						t.Fatalf("step %d error = %#v, want kind %s status %d", i+1, apiErr, step.wantKind, step.wantStatus)
					}
				} else if err != nil || sha != "ok" {
					t.Fatalf("step %d BranchHead() = (%q, %v), want (ok, nil)", i+1, sha, err)
				}
				if got := requests.Load(); got != step.wantRequests {
					t.Fatalf("step %d requests = %d, want %d", i+1, got, step.wantRequests)
				}
			}
			if waits := h.after.recorded(); len(waits) != 0 {
				t.Fatalf("waits = %v, want none", waits)
			}
			h.factory.admission.mu.Lock()
			rejected := h.factory.admission.rejectedToken
			h.factory.admission.mu.Unlock()
			if rejected != "" {
				t.Fatalf("rejectedToken = %q after accepted probe, want empty", rejected)
			}
		})
	}

	t.Run("401 with quota headers does not update state or pause", func(t *testing.T) {
		policies := []struct {
			name   string
			policy Policy
		}{
			{name: "external read", policy: ExternalReadPolicy()},
			{name: "train", policy: TrainPolicy()},
		}
		for _, policyCase := range policies {
			t.Run(policyCase.name, func(t *testing.T) {
				resetAt := time.Unix(1700000000, 0).Add(time.Hour)
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					for key, values := range externalTestHeaders(100, 0, resetAt) {
						w.Header()[key] = append([]string(nil), values...)
					}
					pipeTestWriteJSON(w, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
				}, func(cfg *Config) {
					cfg.Policy = policyCase.policy
				})
				_, err := h.view.BranchHead(context.Background(), "main")
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != Auth || apiErr.Status != http.StatusUnauthorized {
					t.Fatalf("error = %#v, want auth 401", apiErr)
				}
				if until, paused := h.factory.Pause(); paused || !until.IsZero() {
					t.Fatalf("Pause() after 401 = (%v, %v), want (zero, false)", until, paused)
				}
				if until, low := h.factory.Low(); low || !until.IsZero() {
					t.Fatalf("Low() after 401 = (%v, %v), want (zero, false)", until, low)
				}
				a := h.factory.admission
				a.mu.Lock()
				limit, remaining := a.limit, a.remaining
				lowActive := a.lowActive
				resetPending, resetAtState := a.resetPending, a.resetAt
				secondaryUntil := a.secondaryUntil
				a.mu.Unlock()
				if limit != 5000 || remaining != 5000 {
					t.Fatalf("quota after 401 = limit %d remaining %d, want 5000/5000 unchanged", limit, remaining)
				}
				if lowActive || resetPending || !resetAtState.IsZero() || !secondaryUntil.IsZero() {
					t.Fatalf("401 changed admission state: low=%v resetPending=%v resetAt=%v secondary=%v",
						lowActive, resetPending, resetAtState, secondaryUntil)
				}
				if got := requests.Load(); got != 1 {
					t.Fatalf("requests = %d, want 1", got)
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
			})
		}
	})
}

func testPolicyMatrixTimeoutAndCancel(t *testing.T) {
	t.Run("cancellation and deadline mapping", func(t *testing.T) {
		type contextCase struct {
			name         string
			policy       Policy
			mode         string
			wantAttempts int32
			wantKind     Kind
			wantStatus   int
			wantNoRest   bool
		}
		cases := []contextCase{
			{name: "external read cancel preserves cause", policy: ExternalReadPolicy(), mode: "cancel-cause", wantAttempts: 1, wantNoRest: true},
			{name: "external read deadline preserves cause", policy: ExternalReadPolicy(), mode: "deadline", wantAttempts: 1, wantNoRest: true},
			{name: "external read pre-canceled sends no request", policy: ExternalReadPolicy(), mode: "precancel", wantAttempts: 0, wantNoRest: true},
			{name: "train cancel returns context canceled", policy: TrainPolicy(), mode: "cancel", wantAttempts: 1, wantNoRest: true},
			{name: "train deadline maps to github timeout", policy: TrainPolicy(), mode: "deadline", wantAttempts: 1, wantKind: GitHub, wantStatus: 0},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var attempts atomic.Int32
				started := make(chan struct{}, 1)
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) {
					cfg.Policy = tc.policy
					if tc.mode != "precancel" {
						cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
							attempts.Add(1)
							select {
							case started <- struct{}{}:
							default:
							}
							<-req.Context().Done()
							return nil, req.Context().Err()
						})}
					}
				})
				var (
					err   error
					cause error
				)
				switch tc.mode {
				case "precancel":
					ctx, cancel := context.WithCancelCause(context.Background())
					cause = errors.New("already stopped")
					cancel(cause)
					_, err = h.view.BranchHead(ctx, "main")
				case "cancel-cause":
					ctx, cancel := context.WithCancelCause(context.Background())
					cause = errors.New("custom stop")
					errCh := make(chan error, 1)
					go func() {
						_, callErr := h.view.BranchHead(ctx, "main")
						errCh <- callErr
					}()
					select {
					case <-started:
					case <-time.After(2 * time.Second):
						t.Fatal("request did not start")
					}
					cancel(cause)
					err = recvErr(t, errCh)
				case "deadline":
					ctx := newPipeTestDeadlineContext()
					errCh := make(chan error, 1)
					go func() {
						_, callErr := h.view.BranchHead(ctx, "main")
						errCh <- callErr
					}()
					select {
					case <-started:
					case <-time.After(2 * time.Second):
						t.Fatal("request did not start")
					}
					ctx.expire()
					err = recvErr(t, errCh)
					cause = context.DeadlineExceeded
				case "cancel":
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					errCh := make(chan error, 1)
					go func() {
						_, callErr := h.view.BranchHead(ctx, "main")
						errCh <- callErr
					}()
					select {
					case <-started:
					case <-time.After(2 * time.Second):
						t.Fatal("request did not start")
					}
					cancel()
					err = recvErr(t, errCh)
					cause = context.Canceled
				}
				if tc.wantNoRest {
					if err == nil {
						t.Fatal("error = nil, want caller-ended error")
					}
					var apiErr *Error
					if errors.As(err, &apiErr) {
						t.Fatalf("error = %#v, want no *Error", apiErr)
					}
					if !errors.Is(err, cause) {
						t.Fatalf("error = %v, want errors.Is %v", err, cause)
					}
					if tc.mode == "cancel" && err != context.Canceled { //nolint:errorlint // Cancellation must return the exact context error unchanged.
						t.Fatalf("error = %v, want exact context.Canceled", err)
					}
					if tc.mode == "cancel-cause" && !errors.Is(err, cause) {
						t.Fatalf("error = %v, want preserved cause %v", err, cause)
					}
				} else {
					apiErr := policyMatrixTestError(t, err)
					if apiErr.Kind != tc.wantKind || apiErr.Status != tc.wantStatus || apiErr.Message != "GitHub request timed out" {
						t.Fatalf("error = %#v, want github timeout status %d", apiErr, tc.wantStatus)
					}
				}
				if got := attempts.Load(); got != tc.wantAttempts {
					t.Fatalf("attempts = %d, want %d", got, tc.wantAttempts)
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
			})
		}
	})

	t.Run("request timeout mode", func(t *testing.T) {
		t.Run("external read uses injected clock for the total limit across redirects and body", func(t *testing.T) {
			start := time.Unix(1700000000, 0)
			clk := testclock.New(start)
			bodyStarted := make(chan struct{})
			var attempts atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				t.Error("unexpected server request")
			}, func(cfg *Config) {
				cfg.Policy = ExternalReadPolicy()
				cfg.Clock = clk
				cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
					attempts.Add(1)
					if _, ok := req.Context().Deadline(); ok {
						t.Error("ExternalRead request context has a wall-clock deadline, want injected clock")
					}
					if attempts.Load() == 1 {
						clk.Advance(15 * time.Second)
						return &http.Response{
							StatusCode: http.StatusFound,
							Header:     externalTestHeader("Location", "/moved"),
							Body:       io.NopCloser(strings.NewReader("")),
							Request:    req,
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     externalTestHeader("Content-Type", "application/json"),
						Body:       &pipeTestBlockingBody{ctx: req.Context(), started: bodyStarted},
						Request:    req,
					}, nil
				})}
			})
			errCh := make(chan error, 1)
			go func() {
				var out map[string]any
				errCh <- h.view.getJSON(context.Background(), "CheckRuns", policyMatrixChecksPath, nil, false, &out)
			}()
			select {
			case <-bodyStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("body read did not start after redirect")
			}
			clk.Advance(4 * time.Second)
			select {
			case err := <-errCh:
				t.Fatalf("error = %v after 19s, want still waiting for 20s total limit", err)
			default:
			}
			clk.Advance(time.Second)
			var err error
			select {
			case err = <-errCh:
			case <-time.After(2 * time.Second):
				t.Fatal("ExternalRead did not time out after advancing the injected clock to 20s")
			}
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusOK || apiErr.Message != "GitHub request timed out" {
				t.Fatalf("error = %#v, want github timeout with status 200 from the final response", apiErr)
			}
			if got := attempts.Load(); got != 2 {
				t.Fatalf("attempts = %d, want 2 (redirect hop plus final request)", got)
			}
			if waits := h.after.recorded(); len(waits) != 0 {
				t.Fatalf("waits = %v, want none", waits)
			}
		})

		t.Run("external read job log uses injected clock", func(t *testing.T) {
			start := time.Unix(1700000000, 0)
			clk := testclock.New(start)
			bodyStarted := make(chan struct{})
			var attempts atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				t.Error("unexpected server request")
			}, func(cfg *Config) {
				cfg.Policy = ExternalReadPolicy()
				cfg.Clock = clk
				cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
					attempts.Add(1)
					if _, ok := req.Context().Deadline(); ok {
						t.Error("ExternalRead job log request has a wall-clock deadline, want injected clock")
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       &pipeTestBlockingBody{ctx: req.Context(), started: bodyStarted},
						Request:    req,
					}, nil
				})}
			})
			type result struct {
				text string
				err  error
			}
			resCh := make(chan result, 1)
			go func() {
				text, err := h.view.getTail(context.Background(), "JobLog", policyMatrixJobLogPath, 4)
				resCh <- result{text: text, err: err}
			}()
			select {
			case <-bodyStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("job log body read did not start")
			}
			clk.Advance(19 * time.Second)
			select {
			case res := <-resCh:
				t.Fatalf("getTail() = (%q, %v) at 19s, want still waiting for 20s limit", res.text, res.err)
			default:
			}
			clk.Advance(time.Second)
			var res result
			select {
			case res = <-resCh:
			case <-time.After(2 * time.Second):
				t.Fatal("ExternalRead job log did not time out after advancing to 20s")
			}
			if res.text != "" {
				t.Fatalf("getTail() text = %q, want empty", res.text)
			}
			apiErr := policyMatrixTestError(t, res.err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusOK || apiErr.Message != "GitHub request timed out" {
				t.Fatalf("error = %#v, want github timeout status 200", apiErr)
			}
			if attempts.Load() != 1 {
				t.Fatalf("attempts = %d, want 1", attempts.Load())
			}
		})

		t.Run("train uses configured per-attempt timeout", func(t *testing.T) {
			var (
				attempts   atomic.Int32
				deadlineOK atomic.Bool
			)
			const requestTimeout = 5 * time.Second
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				pipeTestWriteJSON(w, http.StatusOK, `{}`)
			}, func(cfg *Config) {
				cfg.Policy = TrainPolicy()
				cfg.RequestTimeout = requestTimeout
				cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
					attempts.Add(1)
					if _, ok := req.Context().Deadline(); ok {
						deadlineOK.Store(true)
					}
					return nil, pipeTestTimeoutError{}
				})}
			})
			policyMatrixFixJitter(h.factory)
			var out map[string]any
			err := h.view.getJSON(context.Background(), "CheckRuns", policyMatrixChecksPath, nil, false, &out)
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != 0 || apiErr.Message != "GitHub request timed out" {
				t.Fatalf("error = %#v, want github timeout status 0", apiErr)
			}
			if got := attempts.Load(); got != 3 {
				t.Fatalf("attempts = %d, want 3", got)
			}
			policyMatrixAssertWaits(t, h.after.recorded(), []time.Duration{time.Second, 2 * time.Second})
			if !deadlineOK.Load() {
				t.Fatal("Train request context has no per-attempt deadline")
			}
		})
	})
}

func testPolicyMatrixFindCheckRequest(t *testing.T) {
	policies := []struct {
		name   string
		policy Policy
	}{
		{name: "external read", policy: ExternalReadPolicy()},
		{name: "train", policy: TrainPolicy()},
	}
	for _, policyCase := range policies {
		t.Run(policyCase.name, func(t *testing.T) {
			var gets atomic.Int32
			var writes atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					pipeTestWriteJSON(w, http.StatusMethodNotAllowed, `{"message":"unexpected write"}`)
					return
				}
				gets.Add(1)
				pipeTestWriteJSON(w, http.StatusOK, `[{
					"number": 7,
					"html_url": "https://example.test/pr/7",
					"state": "open",
					"head": {"sha": "observed-head", "ref": "head"},
					"base": {"ref": "main"}
				}]`)
			}, func(cfg *Config) {
				cfg.Policy = policyCase.policy
			})
			policyMatrixFixJitter(h.factory)
			ref, found, err := h.view.FindCheckRequest(context.Background(), "head", "main")
			if err != nil {
				t.Fatalf("FindCheckRequest() error = %v, want nil", err)
			}
			want := CheckRequestRef{Number: 7, URL: "https://example.test/pr/7", HeadSHA: "observed-head"}
			if !found || ref != want {
				t.Fatalf("FindCheckRequest() = (%#v, %v), want (%#v, true)", ref, found, want)
			}
			if got := gets.Load(); got != 1 {
				t.Fatalf("GET requests = %d, want 1", got)
			}
			if got := writes.Load(); got != 0 {
				t.Fatalf("write requests = %d, want 0", got)
			}
		})
	}
}

func testPolicyMatrixWriteUnknown(t *testing.T) {
	const (
		targetSHA   = "1111111111111111111111111111111111111111"
		oldSHA      = "2222222222222222222222222222222222222222"
		externalSHA = "3333333333333333333333333333333333333333"
	)
	updateRefOp := func(ctx context.Context) func(*testing.T, *pipeTestHarness) error {
		return func(t *testing.T, h *pipeTestHarness) error {
			return h.view.UpdateRef(ctx, policyMatrixBranch, targetSHA)
		}
	}
	rerunOp := func(ctx context.Context) func(*testing.T, *pipeTestHarness) error {
		return func(t *testing.T, h *pipeTestHarness) error {
			_, err := h.view.RerunFailedJobs(ctx, 1)
			return err
		}
	}
	cases := []struct {
		name            string
		policy          Policy
		transportErr    bool
		tokenErr        error
		handler         func(http.ResponseWriter, *http.Request)
		run             func(*testing.T, *pipeTestHarness) error
		wantKind        Kind
		wantStatus      int
		wantMay         bool
		wantHead        string
		wantRequests    int32
		wantRawCanceled bool
	}{
		{
			name:   "update ref three 502 unknown result",
			policy: TrainPolicy(),
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch && r.URL.Path == policyMatrixRefPath {
					pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"Server Error"}`)
					return
				}
				if r.Method == http.MethodGet && r.URL.Path == policyMatrixHeadPath {
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"`+oldSHA+`"}}`)
					return
				}
				pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
			},
			run:          updateRefOp(context.Background()),
			wantKind:     GitHub,
			wantStatus:   http.StatusBadGateway,
			wantMay:      true,
			wantRequests: 4,
		},
		{
			name:   "update ref 502 applied then 422 external head conflict",
			policy: TrainPolicy(),
			handler: func() func(http.ResponseWriter, *http.Request) {
				var mu sync.Mutex
				head := oldSHA
				patches := 0
				return func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == http.MethodPatch && r.URL.Path == policyMatrixRefPath:
						mu.Lock()
						patches++
						attempt := patches
						if attempt == 1 {
							head = targetSHA
						} else {
							head = externalSHA
						}
						mu.Unlock()
						if attempt == 1 {
							pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"Server Error"}`)
							return
						}
						pipeTestWriteJSON(w, http.StatusUnprocessableEntity, `{"message":"Update is not a fast forward"}`)
					case r.Method == http.MethodGet && r.URL.Path == policyMatrixHeadPath:
						mu.Lock()
						current := head
						mu.Unlock()
						pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"`+current+`"}}`)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
					}
				}
			}(),
			run:          updateRefOp(context.Background()),
			wantKind:     Conflict,
			wantStatus:   http.StatusUnprocessableEntity,
			wantMay:      true,
			wantHead:     externalSHA,
			wantRequests: 3,
		},
		{
			name:   "update ref 422 complete non fast forward is not unknown",
			policy: TrainPolicy(),
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch && r.URL.Path == policyMatrixRefPath {
					pipeTestWriteJSON(w, http.StatusUnprocessableEntity, `{"message":"Update is not a fast forward"}`)
					return
				}
				if r.Method == http.MethodGet && r.URL.Path == policyMatrixHeadPath {
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"`+externalSHA+`"}}`)
					return
				}
				pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
			},
			run:          updateRefOp(context.Background()),
			wantKind:     Conflict,
			wantStatus:   http.StatusUnprocessableEntity,
			wantMay:      false,
			wantHead:     externalSHA,
			wantRequests: 2,
		},
		{
			name:   "update ref context cancel is returned unchanged",
			policy: TrainPolicy(),
			handler: func(w http.ResponseWriter, r *http.Request) {
				pipeTestWriteJSON(w, http.StatusOK, `{}`)
			},
			run: func(t *testing.T, h *pipeTestHarness) error {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return h.view.UpdateRef(ctx, policyMatrixBranch, targetSHA)
			},
			wantRawCanceled: true,
			wantRequests:    0,
		},
		{
			name:         "update ref token failure before send is not unknown",
			policy:       TrainPolicy(),
			tokenErr:     errors.New("token unavailable"),
			handler:      func(w http.ResponseWriter, r *http.Request) { pipeTestWriteJSON(w, http.StatusOK, `{}`) },
			run:          updateRefOp(context.Background()),
			wantKind:     Auth,
			wantStatus:   0,
			wantMay:      false,
			wantRequests: 0,
		},
		{
			name:   "rerun failed jobs 500 is unknown without resend",
			policy: TrainPolicy(),
			handler: func(w http.ResponseWriter, r *http.Request) {
				pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
			},
			run:          rerunOp(context.Background()),
			wantKind:     GitHub,
			wantStatus:   http.StatusInternalServerError,
			wantMay:      true,
			wantRequests: 1,
		},
		{
			name:         "rerun failed jobs transport error is unknown without resend",
			policy:       TrainPolicy(),
			transportErr: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				pipeTestWriteJSON(w, http.StatusOK, `{}`)
			},
			run:          rerunOp(context.Background()),
			wantKind:     GitHub,
			wantStatus:   0,
			wantMay:      true,
			wantRequests: 1,
		},
		{
			name:   "rerun failed jobs 422 is not unknown",
			policy: TrainPolicy(),
			handler: func(w http.ResponseWriter, r *http.Request) {
				pipeTestWriteJSON(w, http.StatusUnprocessableEntity, `{"message":"Validation Failed"}`)
			},
			run:          rerunOp(context.Background()),
			wantKind:     GitHub,
			wantStatus:   http.StatusUnprocessableEntity,
			wantMay:      false,
			wantRequests: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				tc.handler(w, r)
			}, func(cfg *Config) {
				cfg.Policy = tc.policy
				if tc.tokenErr != nil {
					cfg.Token = ""
					cfg.TokenSource = pipeTestTokenSourceFunc(func(context.Context) (string, error) {
						return "", tc.tokenErr
					})
				}
				if tc.transportErr {
					cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
						requests.Add(1)
						return nil, errors.New("connection reset")
					})}
				}
			})
			if tc.transportErr {
				requests.Store(0)
			}
			policyMatrixFixJitter(h.factory)
			err := tc.run(t, h)
			if tc.wantRawCanceled {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("error = %v, want context.Canceled", err)
				}
				var apiErr *Error
				if errors.As(err, &apiErr) {
					t.Fatalf("error = %#v, want no *Error", apiErr)
				}
			} else {
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != tc.wantKind || apiErr.Status != tc.wantStatus || apiErr.MayHaveSucceeded != tc.wantMay {
					t.Fatalf("error = %#v, want kind %s status %d may=%v", apiErr, tc.wantKind, tc.wantStatus, tc.wantMay)
				}
				if apiErr.CurrentHead != tc.wantHead {
					t.Fatalf("CurrentHead = %q, want %q", apiErr.CurrentHead, tc.wantHead)
				}
			}
			if got := requests.Load(); got != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", got, tc.wantRequests)
			}
		})
	}

	t.Run("external read policy rejects writes without changing admission state", func(t *testing.T) {
		policy := ExternalReadPolicy()
		if policy.writesEnabled || policy.writeUnknownResult || policy.rerunFailedJobsAttempts != 0 || policy.updateRefAttempts != 0 {
			t.Fatalf("ExternalReadPolicy write settings = %+v, want writes disabled", policy)
		}
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
		}, func(cfg *Config) {
			cfg.Policy = policy
		})
		policyMatrixFixJitter(h.factory)
		type admissionSnapshot struct {
			limit, reserve, remaining    int64
			tokens                       float64
			resetPending                 bool
			secondaryUntil, backoffUntil time.Time
			backoffAttempt               int
			probeInFlight                bool
			lowActive                    bool
			rejectedToken                string
		}
		snapshot := func() admissionSnapshot {
			a := h.factory.admission
			a.mu.Lock()
			defer a.mu.Unlock()
			return admissionSnapshot{
				limit: a.limit, reserve: a.reserve, remaining: a.remaining,
				tokens: a.tokens, resetPending: a.resetPending,
				secondaryUntil: a.secondaryUntil, backoffUntil: a.backoffUntil,
				backoffAttempt: a.backoffAttempt, probeInFlight: a.probeInFlight,
				lowActive: a.lowActive, rejectedToken: a.rejectedToken,
			}
		}
		before := snapshot()
		ctx := context.Background()
		ops := []struct {
			name string
			run  func() error
		}{
			{"doWrite", func() error {
				_, err := h.view.doWrite(ctx, "CloseCheckRequest", http.MethodPatch,
					policyMatrixPullPath, nil, map[string]string{"state": "closed"}, true)
				return err
			}},
			{"EnsureCheckRequest", func() error {
				_, err := h.view.EnsureCheckRequest(ctx, CheckRequest{Title: "t", HeadBranch: "head", BaseBranch: "main", HeadSHA: "sha"})
				return err
			}},
			{"CloseCheckRequest", func() error { return h.view.CloseCheckRequest(ctx, 7) }},
			{"DeleteBranch", func() error { return h.view.DeleteBranch(ctx, "train/main/seg-1") }},
			{"UpdateRef", func() error { return h.view.UpdateRef(ctx, "train/main/seg-1", "sha") }},
			{"RerunFailedJobs", func() error { _, err := h.view.RerunFailedJobs(ctx, 1); return err }},
			{"CancelRun", func() error { return h.view.CancelRun(ctx, 1) }},
		}
		for _, op := range ops {
			t.Run(op.name, func(t *testing.T) {
				apiErr := policyMatrixTestError(t, op.run())
				if apiErr.Kind != GitHub || apiErr.Status != 0 || apiErr.Message != "write operations are disabled by policy" {
					t.Fatalf("error = %#v, want disabled write error", apiErr)
				}
			})
		}
		if got := requests.Load(); got != 0 {
			t.Fatalf("requests = %d, want 0", got)
		}
		if waits := h.after.recorded(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
		if after := snapshot(); after != before {
			t.Fatalf("admission state changed by rejected writes:\nbefore=%+v\nafter=%+v", before, after)
		}
	})

	t.Run("writesEnabled policy select permits writes", func(t *testing.T) {
		policy := ExternalReadPolicy()
		policy.writesEnabled = true
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
		}, func(cfg *Config) {
			cfg.Policy = policy
		})
		resp, err := h.view.doWrite(context.Background(), "CloseCheckRequest", http.MethodPatch,
			policyMatrixPullPath, nil, map[string]string{"state": "closed"}, true)
		if err != nil {
			t.Fatalf("doWrite() with writesEnabled error = %v, want nil", err)
		}
		if resp.Status != http.StatusOK {
			t.Fatalf("doWrite() status = %d, want 200", resp.Status)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})
}

func testPolicyMatrixErrorClassification(t *testing.T) {
	start := time.Unix(1700000000, 0)
	reset := start.Add(30 * time.Second)
	protectedBody := `{"message":"Validation Failed","errors":[{"resource":"ProtectedBranch","code":"protected"}]}`
	readCases := []struct {
		name           string
		status         int
		header         http.Header
		body           string
		wantKind       Kind
		wantStatus     int
		wantRetryAfter time.Duration
		wantResetAt    time.Time
		wantTrainReqs  int32
	}{
		{name: "401 unauthorized", status: http.StatusUnauthorized, body: `{"message":"Bad credentials"}`, wantKind: Auth, wantStatus: http.StatusUnauthorized, wantTrainReqs: 1},
		{name: "403 primary rate limit", status: http.StatusForbidden, header: externalTestHeaders(5000, 0, reset), body: `{"message":"API rate limit exceeded"}`, wantKind: RateLimited, wantStatus: http.StatusForbidden, wantResetAt: reset, wantTrainReqs: 1},
		{name: "403 secondary retry after", status: http.StatusForbidden, header: externalTestHeader("Retry-After", "45"), body: `{"message":"Forbidden"}`, wantKind: RateLimited, wantStatus: http.StatusForbidden, wantRetryAfter: 45 * time.Second, wantTrainReqs: 1},
		{name: "403 secondary marker", status: http.StatusForbidden, header: externalTestHeader("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "100"), body: `{"message":"You have exceeded a secondary rate limit"}`, wantKind: RateLimited, wantStatus: http.StatusForbidden, wantRetryAfter: 60 * time.Second, wantTrainReqs: 1},
		{name: "403 protected branch", status: http.StatusForbidden, body: `{"message":"Cannot update protected ref"}`, wantKind: BranchProtected, wantStatus: http.StatusForbidden, wantTrainReqs: 1},
		{name: "403 auth", status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`, wantKind: Auth, wantStatus: http.StatusForbidden, wantTrainReqs: 1},
		{name: "404 not found", status: http.StatusNotFound, body: `{"message":"Not Found"}`, wantKind: NotFound, wantStatus: http.StatusNotFound, wantTrainReqs: 1},
		{name: "410 gone", status: http.StatusGone, body: `{"message":"Gone"}`, wantKind: NotFound, wantStatus: http.StatusGone, wantTrainReqs: 1},
		{name: "409 conflict", status: http.StatusConflict, body: `{"message":"Conflict"}`, wantKind: Conflict, wantStatus: http.StatusConflict, wantTrainReqs: 1},
		{name: "422 protected branch", status: http.StatusUnprocessableEntity, body: protectedBody, wantKind: BranchProtected, wantStatus: http.StatusUnprocessableEntity, wantTrainReqs: 1},
		{name: "422 non fast forward", status: http.StatusUnprocessableEntity, body: `{"message":"Update is not a fast forward"}`, wantKind: Conflict, wantStatus: http.StatusUnprocessableEntity, wantTrainReqs: 1},
		{name: "422 other", status: http.StatusUnprocessableEntity, body: `{"message":"Validation Failed"}`, wantKind: GitHub, wantStatus: http.StatusUnprocessableEntity, wantTrainReqs: 1},
		{name: "429 rate limited", status: http.StatusTooManyRequests, header: externalTestHeader("Retry-After", "30"), body: `{"message":"slow down"}`, wantKind: RateLimited, wantStatus: http.StatusTooManyRequests, wantRetryAfter: 30 * time.Second, wantTrainReqs: 1},
		{name: "302 cross-origin redirect rejected", status: http.StatusFound, header: externalTestHeader("Location", "http://elsewhere.example/redirected"), body: ``, wantKind: GitHub, wantStatus: http.StatusFound, wantTrainReqs: 1},
		{name: "400 bad request", status: http.StatusBadRequest, body: `{"message":"bad input"}`, wantKind: GitHub, wantStatus: http.StatusBadRequest, wantTrainReqs: 1},
		{name: "500 server error", status: http.StatusInternalServerError, body: `{"message":"boom"}`, wantKind: GitHub, wantStatus: http.StatusInternalServerError, wantTrainReqs: 3},
		{name: "503 unavailable", status: http.StatusServiceUnavailable, body: `{"message":"later"}`, wantKind: GitHub, wantStatus: http.StatusServiceUnavailable, wantTrainReqs: 3},
		{name: "200 invalid json decode", status: http.StatusOK, body: `not-json`, wantKind: GitHub, wantStatus: http.StatusOK, wantTrainReqs: 1},
	}
	policies := []struct {
		name   string
		policy Policy
	}{
		{name: "external read", policy: ExternalReadPolicy()},
		{name: "train", policy: TrainPolicy()},
	}
	for _, policyCase := range policies {
		for _, tc := range readCases {
			t.Run(policyCase.name+" read "+tc.name, func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					for key, values := range tc.header {
						w.Header()[key] = append([]string(nil), values...)
					}
					pipeTestWriteJSON(w, tc.status, tc.body)
				}, func(cfg *Config) {
					cfg.Policy = policyCase.policy
				})
				policyMatrixFixJitter(h.factory)
				var out map[string]any
				err := h.view.getJSON(context.Background(), "CheckRuns", policyMatrixChecksPath, nil, false, &out)
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != tc.wantKind || apiErr.Status != tc.wantStatus || apiErr.MayHaveSucceeded {
					t.Fatalf("error = %#v, want kind %s status %d may=false", apiErr, tc.wantKind, tc.wantStatus)
				}
				if apiErr.RetryAfter != tc.wantRetryAfter {
					t.Fatalf("RetryAfter = %v, want %v", apiErr.RetryAfter, tc.wantRetryAfter)
				}
				if !apiErr.ResetAt.Equal(tc.wantResetAt) {
					t.Fatalf("ResetAt = %v, want %v", apiErr.ResetAt, tc.wantResetAt)
				}
				wantRequests := int32(1)
				if policyCase.policy.kind == policyTrain {
					wantRequests = tc.wantTrainReqs
				}
				if got := requests.Load(); got != wantRequests {
					t.Fatalf("requests = %d, want %d", got, wantRequests)
				}
			})
		}
	}

	writeCases := []struct {
		name           string
		status         int
		header         http.Header
		body           string
		wantKind       Kind
		wantStatus     int
		wantRetryAfter time.Duration
		wantMay        bool
	}{
		{name: "201 accepted", status: http.StatusCreated, header: externalTestHeader("Content-Type", "application/json"), body: `{"ok":true}`, wantKind: "", wantStatus: http.StatusCreated},
		{name: "401 unauthorized", status: http.StatusUnauthorized, body: `{"message":"Bad credentials"}`, wantKind: Auth, wantStatus: http.StatusUnauthorized},
		{name: "403 rate limit", status: http.StatusForbidden, header: externalTestHeader("Retry-After", "7"), body: `{"message":"API rate limit exceeded"}`, wantKind: RateLimited, wantStatus: http.StatusForbidden, wantRetryAfter: 7 * time.Second},
		{name: "403 protected", status: http.StatusForbidden, body: `{"message":"Forbidden","errors":[{"resource":"ProtectedBranch","code":"protected"}]}`, wantKind: BranchProtected, wantStatus: http.StatusForbidden},
		{name: "404 not found", status: http.StatusNotFound, body: `{"message":"Not Found"}`, wantKind: NotFound, wantStatus: http.StatusNotFound},
		{name: "409 conflict", status: http.StatusConflict, body: `{"message":"Conflict"}`, wantKind: Conflict, wantStatus: http.StatusConflict},
		{name: "422 protected", status: http.StatusUnprocessableEntity, body: protectedBody, wantKind: BranchProtected, wantStatus: http.StatusUnprocessableEntity},
		{name: "422 non fast forward", status: http.StatusUnprocessableEntity, body: `{"message":"Update is not a fast forward"}`, wantKind: Conflict, wantStatus: http.StatusUnprocessableEntity},
		{name: "422 other", status: http.StatusUnprocessableEntity, body: `{"message":"Validation Failed"}`, wantKind: GitHub, wantStatus: http.StatusUnprocessableEntity},
		{name: "429 rate limited", status: http.StatusTooManyRequests, header: externalTestHeader("Retry-After", "7"), body: `{"message":"API rate limit exceeded"}`, wantKind: RateLimited, wantStatus: http.StatusTooManyRequests, wantRetryAfter: 7 * time.Second},
		{name: "302 unfollowed redirect", status: http.StatusFound, header: externalTestHeader("Location", "/elsewhere"), body: ``, wantKind: GitHub, wantStatus: http.StatusFound},
		{name: "500 unknown result", status: http.StatusInternalServerError, body: `{"message":"Server Error"}`, wantKind: GitHub, wantStatus: http.StatusInternalServerError, wantMay: true},
	}
	for _, tc := range writeCases {
		t.Run("train write "+tc.name, func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				for key, values := range tc.header {
					w.Header()[key] = append([]string(nil), values...)
				}
				pipeTestWriteJSON(w, tc.status, tc.body)
			}, func(cfg *Config) {
				cfg.Policy = TrainPolicy()
			})
			policyMatrixFixJitter(h.factory)
			_, err := h.view.RerunFailedJobs(context.Background(), 1)
			if tc.wantKind == "" {
				if err != nil {
					t.Fatalf("RerunFailedJobs() error = %v, want nil", err)
				}
			} else {
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != tc.wantKind || apiErr.Status != tc.wantStatus || apiErr.MayHaveSucceeded != tc.wantMay {
					t.Fatalf("error = %#v, want kind %s status %d may=%v", apiErr, tc.wantKind, tc.wantStatus, tc.wantMay)
				}
				if apiErr.RetryAfter != tc.wantRetryAfter {
					t.Fatalf("RetryAfter = %v, want %v", apiErr.RetryAfter, tc.wantRetryAfter)
				}
			}
			if requests.Load() != 1 {
				t.Fatalf("requests = %d, want 1", requests.Load())
			}
		})
	}
}

func TestPolicyExternalReadLegacyCoverage(t *testing.T) {
	start := time.Unix(1700000000, 0)
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "429 retry-after pause and recovery",
			run: func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					if requests.Add(1) == 1 {
						w.Header().Set("Retry-After", "120")
						pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
						return
					}
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) { cfg.Policy = ExternalReadPolicy() })
				_, err := h.view.BranchHead(context.Background(), "main")
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != RateLimited || apiErr.Status != http.StatusTooManyRequests || apiErr.RetryAfter != 2*time.Minute {
					t.Fatalf("first error = %#v, want 429 rate-limited 2m", apiErr)
				}
				until, paused := h.factory.Pause()
				if !paused || !until.Equal(start.Add(2*time.Minute)) {
					t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, start.Add(2*time.Minute))
				}
				_, err = h.view.BranchHead(context.Background(), "main")
				if kind, ok := KindOf(err); !ok || kind != RateLimited {
					t.Fatalf("paused error = %v, want rate-limited", err)
				}
				if requests.Load() != 1 {
					t.Fatalf("requests while paused = %d, want 1", requests.Load())
				}
				h.clock.Advance(2 * time.Minute)
				sha, resumeErr := h.view.BranchHead(context.Background(), "main")
				if resumeErr != nil || sha != "ok" {
					t.Fatalf("BranchHead after pause = (%q, %v), want (ok, nil)", sha, resumeErr)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests = %d, want 2", requests.Load())
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
			},
		},
		{
			name: "403 reset pause and successful exhaustion",
			run: func(t *testing.T) {
				reset := start.Add(5 * time.Minute)
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					if requests.Add(1) == 1 {
						for key, values := range externalTestHeaders(5000, 0, reset) {
							w.Header()[key] = append([]string(nil), values...)
						}
						pipeTestWriteJSON(w, http.StatusForbidden, `{"message":"API rate limit exceeded"}`)
						return
					}
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) { cfg.Policy = ExternalReadPolicy() })
				_, err := h.view.BranchHead(context.Background(), "main")
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != RateLimited || !apiErr.ResetAt.Equal(reset) {
					t.Fatalf("first error = %#v, want rate-limited reset %v", apiErr, reset)
				}
				until, paused := h.factory.Pause()
				if !paused || !until.Equal(reset) {
					t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, reset)
				}
				_, err = h.view.BranchHead(context.Background(), "main")
				if kind, ok := KindOf(err); !ok || kind != RateLimited {
					t.Fatalf("paused error = %v, want rate-limited", err)
				}
				h.clock.Advance(5 * time.Minute)
				sha, err := h.view.BranchHead(context.Background(), "main")
				if err != nil || sha != "ok" {
					t.Fatalf("BranchHead after reset = (%q, %v), want (ok, nil)", sha, err)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests = %d, want 2", requests.Load())
				}
			},
		},
		{
			name: "untimed rate limit wait doubles",
			run: func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
				}, func(cfg *Config) { cfg.Policy = ExternalReadPolicy() })
				_, err := h.view.BranchHead(context.Background(), "main")
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != RateLimited || apiErr.RetryAfter != time.Minute {
					t.Fatalf("first error = %#v, want rate-limited 1m", apiErr)
				}
				h.clock.Advance(time.Minute)
				_, err = h.view.BranchHead(context.Background(), "main")
				apiErr = policyMatrixTestError(t, err)
				if apiErr.Kind != RateLimited || apiErr.RetryAfter != 2*time.Minute {
					t.Fatalf("second error = %#v, want rate-limited 2m", apiErr)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests = %d, want 2", requests.Load())
				}
			},
		},
		{
			name: "single pause capped at sixty five minutes",
			run: func(t *testing.T) {
				var requests atomic.Int32
				farReset := start.Add(30 * 24 * time.Hour)
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					for key, values := range externalTestHeaders(5000, 0, farReset) {
						w.Header()[key] = append([]string(nil), values...)
					}
					pipeTestWriteJSON(w, http.StatusForbidden, `{"message":"API rate limit exceeded"}`)
				}, func(cfg *Config) { cfg.Policy = ExternalReadPolicy() })
				_, err := h.view.BranchHead(context.Background(), "main")
				apiErr := policyMatrixTestError(t, err)
				wantUntil := start.Add(65 * time.Minute)
				if apiErr.Kind != RateLimited || !apiErr.ResetAt.Equal(wantUntil) {
					t.Fatalf("error = %#v, want capped pause until %v", apiErr, wantUntil)
				}
				until, paused := h.factory.Pause()
				if !paused || !until.Equal(wantUntil) {
					t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, wantUntil)
				}
				if requests.Load() != 1 {
					t.Fatalf("requests = %d, want 1", requests.Load())
				}
			},
		},
		{
			name: "clock rollback releases probe",
			run: func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					if requests.Add(1) == 1 {
						w.Header().Set("Retry-After", "600")
						pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
						return
					}
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) { cfg.Policy = ExternalReadPolicy() })
				_, err := h.view.BranchHead(context.Background(), "main")
				if kind, ok := KindOf(err); !ok || kind != RateLimited {
					t.Fatalf("first error = %v, want rate-limited", err)
				}
				if _, paused := h.factory.Pause(); !paused {
					t.Fatal("Pause() = false after rate limit, want true")
				}
				h.clock.Advance(-30 * time.Minute)
				if until, paused := h.factory.Pause(); paused || !until.IsZero() {
					t.Fatalf("Pause() after rollback = (%v, %v), want (zero, false)", until, paused)
				}
				sha, err := h.view.BranchHead(context.Background(), "main")
				if err != nil || sha != "ok" {
					t.Fatalf("BranchHead after rollback = (%q, %v), want (ok, nil)", sha, err)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests = %d, want 2", requests.Load())
				}
			},
		},
		{
			name: "low quota threshold lifecycle and rollback",
			run: func(t *testing.T) {
				reset := start.Add(time.Hour)
				var (
					mu        sync.Mutex
					remaining int64 = 20
				)
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					mu.Lock()
					rem := remaining
					mu.Unlock()
					for key, values := range externalTestHeaders(100, rem, reset) {
						w.Header()[key] = append([]string(nil), values...)
					}
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) { cfg.Policy = ExternalReadPolicy() })
				if sha, err := h.view.BranchHead(context.Background(), "main"); err != nil || sha != "ok" {
					t.Fatalf("BranchHead() at 20 percent = (%q, %v), want (ok, nil)", sha, err)
				}
				if until, low := h.factory.Low(); low || !until.IsZero() {
					t.Fatalf("Low() at 20 percent = (%v, %v), want (zero, false)", until, low)
				}
				mu.Lock()
				remaining = 19
				mu.Unlock()
				if sha, err := h.view.BranchHead(context.Background(), "main"); err != nil || sha != "ok" {
					t.Fatalf("BranchHead() at 19 percent = (%q, %v), want (ok, nil)", sha, err)
				}
				if until, low := h.factory.Low(); !low || !until.Equal(reset) {
					t.Fatalf("Low() at 19 percent = (%v, %v), want (%v, true)", until, low, reset)
				}
				h.clock.Advance(-30 * time.Minute)
				if until, low := h.factory.Low(); low || !until.IsZero() {
					t.Fatalf("Low() after rollback = (%v, %v), want (zero, false)", until, low)
				}
				h.clock.Advance(30 * time.Minute)
				if _, low := h.factory.Low(); !low {
					t.Fatal("Low() = false before reset, want true")
				}
				h.clock.Advance(30 * time.Minute)
				if _, low := h.factory.Low(); !low {
					t.Fatal("Low() = false thirty minutes before reset, want true")
				}
				h.clock.Advance(30 * time.Minute)
				if until, low := h.factory.Low(); low || !until.IsZero() {
					t.Fatalf("Low() at reset = (%v, %v), want (zero, false)", until, low)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests = %d, want 2", requests.Load())
				}
			},
		},
		{
			name: "401 block probe non-accepted and accepted",
			run: func(t *testing.T) {
				responses := []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusOK, http.StatusOK}
				var (
					requests atomic.Int32
					mu       sync.Mutex
					idx      int
				)
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					mu.Lock()
					status := responses[idx]
					if idx+1 < len(responses) {
						idx++
					}
					mu.Unlock()
					if status == http.StatusOK {
						pipeTestWriteJSON(w, status, `{"object":{"sha":"ok"}}`)
						return
					}
					pipeTestWriteJSON(w, status, `{"message":"Bad credentials"}`)
				}, func(cfg *Config) { cfg.Policy = ExternalReadPolicy() })
				_, err := h.view.BranchHead(context.Background(), "main")
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != Auth || apiErr.Status != http.StatusUnauthorized {
					t.Fatalf("first 401 error = %#v, want auth 401", apiErr)
				}
				_, err = h.view.BranchHead(context.Background(), "main")
				if kind, ok := KindOf(err); !ok || kind != Auth {
					t.Fatalf("blocked error = %v, want auth", err)
				}
				if requests.Load() != 1 {
					t.Fatalf("requests while blocked = %d, want 1", requests.Load())
				}
				h.clock.Advance(10 * time.Minute)
				_, err = h.view.BranchHead(context.Background(), "main")
				apiErr = policyMatrixTestError(t, err)
				if apiErr.Kind != Auth || apiErr.Status != http.StatusForbidden {
					t.Fatalf("rejected probe error = %#v, want auth 403", apiErr)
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
				if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
					t.Fatalf("post-probe BranchHead() error = %v, want nil", err)
				}
				if requests.Load() != 4 {
					t.Fatalf("requests after cleared block = %d, want 4", requests.Load())
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

type policyMatrixGateAfter struct {
	mu        sync.Mutex
	durations []time.Duration
	gate      chan time.Time
	notified  chan struct{}
	closed    bool
}

func newPolicyMatrixGateAfter() *policyMatrixGateAfter {
	return &policyMatrixGateAfter{gate: make(chan time.Time), notified: make(chan struct{}, 1)}
}

func (a *policyMatrixGateAfter) After(d time.Duration) <-chan time.Time {
	a.mu.Lock()
	a.durations = append(a.durations, d)
	a.mu.Unlock()
	select {
	case a.notified <- struct{}{}:
	default:
	}
	return a.gate
}

func (a *policyMatrixGateAfter) release() {
	a.mu.Lock()
	if !a.closed {
		a.closed = true
		close(a.gate)
	}
	a.mu.Unlock()
}

func (a *policyMatrixGateAfter) recorded() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]time.Duration(nil), a.durations...)
}

func (a *policyMatrixGateAfter) waitForCount(t *testing.T, what string, n int) {
	t.Helper()
	for {
		a.mu.Lock()
		got := len(a.durations)
		a.mu.Unlock()
		if got == n {
			return
		}
		if got > n {
			t.Fatalf("%s = %d, want %d", what, got, n)
		}
		select {
		case <-a.notified:
		case <-time.After(2 * time.Second):
			a.mu.Lock()
			last := len(a.durations)
			a.mu.Unlock()
			t.Fatalf("timed out waiting for %s = %d, last %d", what, n, last)
		}
	}
}

func TestPolicyConcurrencyExternalReadFastFail(t *testing.T) {
	var requests atomic.Int32
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "60")
			pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
			return
		}
		pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
	}, func(cfg *Config) {
		cfg.Policy = ExternalReadPolicy()
	})
	if _, err := h.view.BranchHead(context.Background(), "main"); err == nil {
		t.Fatal("first BranchHead() error = nil, want rate-limited")
	}
	const workers = 16
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		view := h.factory.View("target-" + strconv.Itoa(i))
		go func() {
			defer wg.Done()
			<-start
			_, err := view.BranchHead(context.Background(), "main")
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		apiErr := policyMatrixTestError(t, err)
		if apiErr.Kind != RateLimited || apiErr.Status != 0 {
			t.Fatalf("concurrent fast-fail error = %#v, want rate-limited status 0", apiErr)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if waits := h.after.recorded(); len(waits) != 0 {
		t.Fatalf("waits = %v, want none", waits)
	}
	h.factory.admission.mu.Lock()
	waiters := len(h.factory.admission.waiters)
	h.factory.admission.mu.Unlock()
	if waiters != 0 {
		t.Fatalf("waiters = %d, want 0", waiters)
	}
	if until, paused := h.factory.Pause(); !paused || !until.Equal(h.clock.Now().Add(time.Minute)) {
		t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, h.clock.Now().Add(time.Minute))
	}
}

func TestPolicyConcurrencyTrainWait(t *testing.T) {
	gate := newPolicyMatrixGateAfter()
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
		cfg.After = gate.After
	})
	if _, err := h.view.BranchHead(context.Background(), "main"); err == nil {
		t.Fatal("first BranchHead() error = nil, want rate-limited")
	}
	const workers = 12
	type outcome struct {
		sha string
		err error
	}
	outcomes := make(chan outcome, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			sha, err := h.view.BranchHead(context.Background(), "main")
			outcomes <- outcome{sha: sha, err: err}
		}()
	}
	close(start)
	waitForWaiters(t, h.factory.admission, workers)
	gate.waitForCount(t, "wait timers", workers)
	h.clock.Advance(30 * time.Second)
	gate.release()
	wg.Wait()
	close(outcomes)
	for result := range outcomes {
		if result.err != nil || result.sha != "ok" {
			t.Fatalf("waited BranchHead() = (%q, %v), want (ok, nil)", result.sha, result.err)
		}
	}
	if got := requests.Load(); got != workers+1 {
		t.Fatalf("requests = %d, want %d", got, workers+1)
	}
	durations := gate.recorded()
	if len(durations) != workers {
		t.Fatalf("After calls = %d, want %d", len(durations), workers)
	}
	for i, d := range durations {
		if d != 30*time.Second {
			t.Fatalf("wait %d = %v, want 30s", i, d)
		}
	}
	h.factory.admission.mu.Lock()
	waiters := len(h.factory.admission.waiters)
	h.factory.admission.mu.Unlock()
	if waiters != 0 {
		t.Fatalf("waiters = %d, want 0", waiters)
	}
}

func TestPolicyConcurrencyTrainProbe(t *testing.T) {
	gate := newPolicyMatrixGateAfter()
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var (
		requests  atomic.Int32
		startOnce sync.Once
	)
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			startOnce.Do(func() { close(probeStarted) })
			<-releaseProbe
		}
		pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
	}, func(cfg *Config) {
		cfg.Policy = TrainPolicy()
		cfg.After = gate.After
	})
	policyMatrixFixJitter(h.factory)
	h.factory.admission.observeResponse(http.StatusBadGateway, nil, nil, h.clock.Now())

	const workers = 8
	type outcome struct {
		sha string
		err error
	}
	outcomes := make(chan outcome, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			sha, err := h.view.BranchHead(context.Background(), "main")
			outcomes <- outcome{sha: sha, err: err}
		}()
	}
	close(start)
	waitForWaiters(t, h.factory.admission, workers)
	gate.waitForCount(t, "wait timers", workers)
	h.clock.Advance(time.Second)
	gate.release()
	select {
	case <-probeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("probe request did not start")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests while probe in flight = %d, want 1", got)
	}
	h.factory.admission.mu.Lock()
	probeInFlight := h.factory.admission.probeInFlight
	waitersWhileProbing := len(h.factory.admission.waiters)
	h.factory.admission.mu.Unlock()
	if !probeInFlight {
		t.Fatal("probeInFlight = false, want true while probe request is active")
	}
	if waitersWhileProbing != workers-1 {
		t.Fatalf("waiters while probe in flight = %d, want %d", waitersWhileProbing, workers-1)
	}
	close(releaseProbe)
	wg.Wait()
	close(outcomes)
	for result := range outcomes {
		if result.err != nil || result.sha != "ok" {
			t.Fatalf("BranchHead() = (%q, %v), want (ok, nil)", result.sha, result.err)
		}
	}
	if got := requests.Load(); got != workers {
		t.Fatalf("requests = %d, want %d", got, workers)
	}
	durations := gate.recorded()
	if len(durations) != workers {
		t.Fatalf("After calls = %d, want %d", len(durations), workers)
	}
	for i, d := range durations {
		if d != time.Second {
			t.Fatalf("wait %d = %v, want 1s", i, d)
		}
	}
	h.factory.admission.mu.Lock()
	waiters := len(h.factory.admission.waiters)
	probeInFlight = h.factory.admission.probeInFlight
	backoffAttempt := h.factory.admission.backoffAttempt
	h.factory.admission.mu.Unlock()
	if waiters != 0 || probeInFlight || backoffAttempt != 0 {
		t.Fatalf("admission after probe: waiters=%d probe=%v backoffAttempt=%d, want cleared", waiters, probeInFlight, backoffAttempt)
	}
}

func TestPolicyPipelineProbeUnauthorizedClearsBackoff(t *testing.T) {
	operations := []struct {
		name        string
		successBody string
		run         func(context.Context, *pipeTestHarness) error
	}{
		{
			name:        "read BranchHead",
			successBody: `{"object":{"sha":"ok"}}`,
			run: func(ctx context.Context, h *pipeTestHarness) error {
				sha, err := h.view.BranchHead(ctx, "main")
				if err != nil {
					return err
				}
				if sha != "ok" {
					return fmt.Errorf("BranchHead() sha = %q, want ok", sha)
				}
				return nil
			},
		},
		{
			name:        "doWrite CloseCheckRequest",
			successBody: `{}`,
			run: func(ctx context.Context, h *pipeTestHarness) error {
				return h.view.CloseCheckRequest(ctx, 7)
			},
		},
		{
			name:        "direct write UpdateRef",
			successBody: `{}`,
			run: func(ctx context.Context, h *pipeTestHarness) error {
				return h.view.UpdateRef(ctx, policyMatrixBranch, "abc123")
			},
		},
	}
	for _, op := range operations {
		t.Run(op.name, func(t *testing.T) {
			var (
				requests     atomic.Int32
				probeStarted = make(chan struct{})
				releaseProbe = make(chan struct{})
				h            *pipeTestHarness
			)
			handler := func(w http.ResponseWriter, r *http.Request) {
				switch requests.Add(1) {
				case 1:
					pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"upstream failure"}`)
				case 2:
					close(probeStarted)
					<-releaseProbe
					w.Header().Set("X-RateLimit-Limit", "60")
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(h.clock.Now().Add(time.Hour).Unix(), 10))
					w.Header().Set("Retry-After", "120")
					pipeTestWriteJSON(w, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
				default:
					pipeTestWriteJSON(w, http.StatusOK, op.successBody)
				}
			}
			h = newPipeTestHarness(t, handler, func(cfg *Config) {
				cfg.Policy = TrainPolicy()
			})
			policyMatrixFixJitter(h.factory)

			authCh := make(chan error, 1)
			go func() {
				authCh <- op.run(context.Background(), h)
			}()
			select {
			case <-probeStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("probe request did not start")
			}
			queuedCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			queuedCh := make(chan error, 1)
			go func() {
				queuedCh <- op.run(queuedCtx, h)
			}()
			waitForWaiters(t, h.factory.admission, 1)
			before := snapshotAdmissionState(h.factory.admission)
			close(releaseProbe)

			authErr := recvErr(t, authCh)
			if kind, ok := KindOf(authErr); !ok || kind != Auth {
				t.Errorf("probe 401 error = %v, want auth", authErr)
			}
			queuedErr := recvErr(t, queuedCh)
			if queuedErr != nil {
				t.Errorf("queued %s after probe 401 error = %v, want nil", op.name, queuedErr)
			}
			h.factory.admission.mu.Lock()
			attempt := h.factory.admission.backoffAttempt
			backoff := h.factory.admission.backoff
			until := h.factory.admission.backoffUntil
			probeInFlight := h.factory.admission.probeInFlight
			probeWaiter := h.factory.admission.probeWaiter
			waiters := len(h.factory.admission.waiters)
			rejectedToken := h.factory.admission.rejectedToken
			h.factory.admission.mu.Unlock()
			if attempt != 0 || backoff != 0 || !until.IsZero() || probeInFlight || probeWaiter != nil {
				t.Errorf("after probe 401: attempt=%d backoff=%v until=%v probeInFlight=%v probeWaiter=%v, want cleared",
					attempt, backoff, until, probeInFlight, probeWaiter)
			}
			if waiters != 0 {
				t.Errorf("waiters after probe 401 = %d, want 0", waiters)
			}
			if rejectedToken != "" {
				t.Errorf("rejectedToken = %q, want empty for Train", rejectedToken)
			}
			after := snapshotAdmissionState(h.factory.admission)
			want := before
			if queuedErr == nil {
				want.tokens--
			}
			if !reflect.DeepEqual(after, want) {
				t.Errorf("401 changed quota/low-quota/pause state:\nwant=%+v\ngot=%+v", want, after)
			}
		})
	}
}

func testPolicyMatrixRedirects(t *testing.T) {
	const (
		headPath = "/repos/owner/repo/git/ref/heads/main"
		moved    = "/repos/owner/repo/moved/head"
	)
	policies := []struct {
		name   string
		policy Policy
	}{
		{name: "external read", policy: ExternalReadPolicy()},
		{name: "train", policy: TrainPolicy()},
	}
	for _, pc := range policies {
		t.Run(pc.name, func(t *testing.T) {
			for _, status := range []int{
				http.StatusMovedPermanently,
				http.StatusFound,
				http.StatusTemporaryRedirect,
				http.StatusPermanentRedirect,
			} {
				status := status
				t.Run("read follows same-origin "+strconv.Itoa(status), func(t *testing.T) {
					var (
						mu    sync.Mutex
						seen  []pipeTestSeen
						count atomic.Int32
					)
					h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
						count.Add(1)
						seen = append(seen, pipeTestCapture(r))
						switch r.URL.Path {
						case headPath:
							w.Header().Set("Location", moved)
							w.WriteHeader(status)
						case moved:
							pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"redirected"}}`)
						default:
							pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
						}
					}, func(cfg *Config) {
						cfg.Policy = pc.policy
					})
					sha, err := h.view.BranchHead(context.Background(), "main")
					if err != nil || sha != "redirected" {
						t.Fatalf("BranchHead() = (%q, %v), want (redirected, nil)", sha, err)
					}
					if got := count.Load(); got != 2 {
						t.Fatalf("requests = %d, want 2", got)
					}
					mu.Lock()
					requests := append([]pipeTestSeen(nil), seen...)
					mu.Unlock()
					for i, req := range requests {
						if req.method != http.MethodGet {
							t.Fatalf("request %d method = %s, want GET", i, req.method)
						}
						if got := req.header.Get("Authorization"); got != "Bearer secret-token" {
							t.Fatalf("request %d Authorization = %q, want bearer token", i, got)
						}
						if got := req.header.Get("X-GitHub-Api-Version"); got != DefaultAPIVersion {
							t.Fatalf("request %d X-GitHub-Api-Version = %q, want %s", i, got, DefaultAPIVersion)
						}
					}
					if waits := h.after.recorded(); len(waits) != 0 {
						t.Fatalf("waits = %v, want none", waits)
					}
				})
			}

			t.Run("read observes quota headers on each redirect hop", func(t *testing.T) {
				resetAt := time.Unix(1700000000, 0).Add(time.Hour)
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					switch r.URL.Path {
					case headPath:
						w.Header().Set("X-RateLimit-Limit", "100")
						w.Header().Set("X-RateLimit-Remaining", "19")
						w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
						w.Header().Set("Location", moved)
						w.WriteHeader(http.StatusFound)
					case moved:
						pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
					default:
						pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
					}
				}, func(cfg *Config) {
					cfg.Policy = pc.policy
				})
				sha, err := h.view.BranchHead(context.Background(), "main")
				if err != nil || sha != "ok" {
					t.Fatalf("BranchHead() = (%q, %v), want (ok, nil)", sha, err)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests = %d, want 2", requests.Load())
				}
				until, low := h.factory.Low()
				if !low || !until.Equal(resetAt) {
					t.Fatalf("Low() after redirect hop = (%v, %v), want (%v, true)", until, low, resetAt)
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
			})

			t.Run("read hop quota exhaustion stops chain", func(t *testing.T) {
				for _, status := range []int{
					http.StatusMovedPermanently,
					http.StatusFound,
					http.StatusTemporaryRedirect,
					http.StatusPermanentRedirect,
				} {
					status := status
					t.Run(strconv.Itoa(status), func(t *testing.T) {
						resetAt := time.Unix(1700000000, 0).Add(time.Hour)
						var originRequests, targetRequests atomic.Int32
						h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
							switch r.URL.Path {
							case headPath:
								originRequests.Add(1)
								w.Header().Set("X-RateLimit-Limit", "5000")
								w.Header().Set("X-RateLimit-Remaining", "0")
								w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
								w.Header().Set("Location", moved)
								w.WriteHeader(status)
							case moved:
								targetRequests.Add(1)
								pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"redirected"}}`)
							default:
								pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
							}
						}, func(cfg *Config) {
							cfg.Policy = pc.policy
						})
						_, err := h.view.BranchHead(context.Background(), "main")
						apiErr := policyMatrixTestError(t, err)
						if apiErr.Kind != RateLimited || apiErr.Status != status {
							t.Fatalf("error = %#v, want rate-limited status %d", apiErr, status)
						}
						wantRetry := resetAt.Sub(h.clock.Now())
						if apiErr.RetryAfter != wantRetry || !apiErr.ResetAt.Equal(resetAt) {
							t.Fatalf("RetryAfter/ResetAt = %v/%v, want %v/%v", apiErr.RetryAfter, apiErr.ResetAt, wantRetry, resetAt)
						}
						if originRequests.Load() != 1 || targetRequests.Load() != 0 {
							t.Fatalf("requests origin=%d target=%d, want 1 and 0", originRequests.Load(), targetRequests.Load())
						}
						if waits := h.after.recorded(); len(waits) != 0 {
							t.Fatalf("waits = %v, want none", waits)
						}
						until, paused := h.factory.Pause()
						if !paused || !until.Equal(resetAt) {
							t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, resetAt)
						}
					})
				}
			})

			t.Run("read rejects cross-origin redirect", func(t *testing.T) {
				var targetRequests atomic.Int32
				target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					targetRequests.Add(1)
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"target"}}`)
				}))
				defer target.Close()
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.Header().Set("Location", target.URL+"/moved")
					w.WriteHeader(http.StatusFound)
				}, func(cfg *Config) {
					cfg.Policy = pc.policy
				})
				_, err := h.view.BranchHead(context.Background(), "main")
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
					t.Fatalf("error = %#v, want github-error status 302", apiErr)
				}
				for _, want := range []string{"redirected to another host", "not following"} {
					if !strings.Contains(apiErr.Message, want) {
						t.Fatalf("message %q does not contain %q", apiErr.Message, want)
					}
				}
				if requests.Load() != 1 || targetRequests.Load() != 0 {
					t.Fatalf("requests origin=%d target=%d, want 1 and 0", requests.Load(), targetRequests.Load())
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
			})

			t.Run("read enforces ten redirect limit", func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.Header().Set("Location", "/loop")
					w.WriteHeader(http.StatusFound)
				}, func(cfg *Config) {
					cfg.Policy = pc.policy
				})
				_, err := h.view.BranchHead(context.Background(), "main")
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
					t.Fatalf("error = %#v, want github-error status 302", apiErr)
				}
				if !strings.Contains(apiErr.Message, "exceeded 10 redirects") {
					t.Fatalf("message = %q, want exceeded 10 redirects", apiErr.Message)
				}
				if got := requests.Load(); got != 11 {
					t.Fatalf("requests = %d, want 11 (10 followed hops plus rejected hop)", got)
				}
			})

			t.Run("job log follows same-origin 302", func(t *testing.T) {
				var (
					requests atomic.Int32
					seen     []pipeTestSeen
					mu       sync.Mutex
				)
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					mu.Lock()
					seen = append(seen, pipeTestCapture(r))
					mu.Unlock()
					switch r.URL.Path {
					case policyMatrixJobLogPath:
						w.Header().Set("Location", "/logs/final")
						w.WriteHeader(http.StatusFound)
					case "/logs/final":
						_, _ = io.WriteString(w, "logtail")
					default:
						pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
					}
				}, func(cfg *Config) {
					cfg.Policy = pc.policy
				})
				text, err := h.view.getTail(context.Background(), "JobLog", policyMatrixJobLogPath, 4)
				if err != nil || text != "tail" {
					t.Fatalf("getTail() = (%q, %v), want (tail, nil)", text, err)
				}
				if requests.Load() != 2 {
					t.Fatalf("requests = %d, want 2", requests.Load())
				}
				mu.Lock()
				got := append([]pipeTestSeen(nil), seen...)
				mu.Unlock()
				for i, req := range got {
					if auth := req.header.Get("Authorization"); auth != "Bearer secret-token" {
						t.Fatalf("job log request %d Authorization = %q, want bearer token", i, auth)
					}
					if api := req.header.Get("X-GitHub-Api-Version"); api != DefaultAPIVersion {
						t.Fatalf("job log request %d X-GitHub-Api-Version = %q, want %s", i, api, DefaultAPIVersion)
					}
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
			})

			t.Run("job log hop quota exhaustion stops chain", func(t *testing.T) {
				resetAt := time.Unix(1700000000, 0).Add(time.Hour)
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.URL.Path != policyMatrixJobLogPath {
						t.Errorf("unexpected followed redirect path %s", r.URL.Path)
						_, _ = io.WriteString(w, "followed")
						return
					}
					w.Header().Set("X-RateLimit-Limit", "5000")
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
					w.Header().Set("Location", "/logs/final")
					w.WriteHeader(http.StatusFound)
				}, func(cfg *Config) {
					cfg.Policy = pc.policy
				})
				text, err := h.view.getTail(context.Background(), "JobLog", policyMatrixJobLogPath, 4)
				if text != "" {
					t.Fatalf("getTail() text = %q, want empty", text)
				}
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != RateLimited || apiErr.Status != http.StatusFound {
					t.Fatalf("error = %#v, want rate-limited status 302", apiErr)
				}
				wantRetry := resetAt.Sub(h.clock.Now())
				if apiErr.RetryAfter != wantRetry || !apiErr.ResetAt.Equal(resetAt) {
					t.Fatalf("RetryAfter/ResetAt = %v/%v, want %v/%v", apiErr.RetryAfter, apiErr.ResetAt, wantRetry, resetAt)
				}
				if requests.Load() != 1 {
					t.Fatalf("requests = %d, want 1", requests.Load())
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
				until, paused := h.factory.Pause()
				if !paused || !until.Equal(resetAt) {
					t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, resetAt)
				}
			})

			t.Run("job log follows cross-origin 302 stripping auth", func(t *testing.T) {
				var (
					targetRequests atomic.Int32
					targetAuth     string
					targetAPI      string
					mu             sync.Mutex
				)
				target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					targetRequests.Add(1)
					mu.Lock()
					targetAuth = r.Header.Get("Authorization")
					targetAPI = r.Header.Get("X-GitHub-Api-Version")
					mu.Unlock()
					_, _ = io.WriteString(w, "logtail")
				}))
				defer target.Close()
				var (
					requests   atomic.Int32
					originAuth string
					originAPI  string
				)
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					originAuth = r.Header.Get("Authorization")
					originAPI = r.Header.Get("X-GitHub-Api-Version")
					w.Header().Set("Location", target.URL+"/final-log")
					w.WriteHeader(http.StatusFound)
				}, func(cfg *Config) {
					cfg.Policy = pc.policy
				})
				text, err := h.view.getTail(context.Background(), "JobLog", policyMatrixJobLogPath, 4)
				if err != nil || text != "tail" {
					t.Fatalf("getTail() = (%q, %v), want (tail, nil)", text, err)
				}
				if requests.Load() != 1 || targetRequests.Load() != 1 {
					t.Fatalf("requests origin=%d target=%d, want 1 and 1", requests.Load(), targetRequests.Load())
				}
				if originAuth != "Bearer secret-token" || originAPI != DefaultAPIVersion {
					t.Fatalf("origin headers = (%q, %q), want bearer token and API version", originAuth, originAPI)
				}
				mu.Lock()
				gotAuth, gotAPI := targetAuth, targetAPI
				mu.Unlock()
				if gotAuth != "" || gotAPI != "" {
					t.Fatalf("target headers = (%q, %q), want stripped Authorization and API version", gotAuth, gotAPI)
				}
			})

			t.Run("job log does not follow non-302 redirect", func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.Header().Set("Location", "/elsewhere")
					w.WriteHeader(http.StatusMovedPermanently)
				}, func(cfg *Config) {
					cfg.Policy = pc.policy
				})
				text, err := h.view.getTail(context.Background(), "JobLog", policyMatrixJobLogPath, 4)
				if text != "" {
					t.Fatalf("getTail() text = %q, want empty", text)
				}
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != GitHub || apiErr.Status != http.StatusMovedPermanently {
					t.Fatalf("error = %#v, want github-error status 301", apiErr)
				}
				if got := requests.Load(); got != 1 {
					t.Fatalf("requests = %d, want 1", got)
				}
			})
		})
	}
}

func policyMatrixJSONResponse(req *http.Request, status int, body string) *http.Response {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func testPolicyMatrixCredentialProbeTermination(t *testing.T) {
	t.Run("read redirect error on probe retains block", func(t *testing.T) {
		var targetRequests atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetRequests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"target"}}`)
		}))
		defer target.Close()
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			switch requests.Add(1) {
			case 1:
				pipeTestWriteJSON(w, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
			case 2:
				w.Header().Set("Location", target.URL+"/redirected")
				w.WriteHeader(http.StatusFound)
			default:
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			}
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		ctx := context.Background()
		_, err := h.view.BranchHead(ctx, "main")
		if apiErr := policyMatrixTestError(t, err); apiErr.Kind != Auth || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("first 401 error = %#v, want auth 401", apiErr)
		}
		h.clock.Advance(10 * time.Minute)
		_, err = h.view.BranchHead(ctx, "main")
		if apiErr := policyMatrixTestError(t, err); apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
			t.Fatalf("redirect probe error = %#v, want github-error 302", apiErr)
		}
		if requests.Load() != 2 || targetRequests.Load() != 0 {
			t.Fatalf("requests origin=%d target=%d, want 2 and 0", requests.Load(), targetRequests.Load())
		}
		_, err = h.view.BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("blocked after redirect probe error = %v, want auth", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after blocked probe = %d, want 2", requests.Load())
		}
		h.clock.Advance(10 * time.Minute)
		sha, err := h.view.BranchHead(ctx, "main")
		if err != nil || sha != "ok" {
			t.Fatalf("next probe BranchHead() = (%q, %v), want (ok, nil)", sha, err)
		}
		if requests.Load() != 3 {
			t.Fatalf("requests after next probe = %d, want 3", requests.Load())
		}
	})

	t.Run("read body error on probe retains block", func(t *testing.T) {
		var attempts atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			t.Error("unexpected server request")
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				switch attempts.Add(1) {
				case 1:
					return policyMatrixJSONResponse(req, http.StatusUnauthorized, `{"message":"Bad credentials"}`), nil
				case 2:
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Status:     http.StatusText(http.StatusInternalServerError),
						Header:     externalTestHeader("Content-Type", "application/json"),
						Body:       &pipeTestTruncatedBody{data: []byte(`{"message":"boom`)},
						Request:    req,
					}, nil
				default:
					return policyMatrixJSONResponse(req, http.StatusOK, `{"object":{"sha":"ok"}}`), nil
				}
			})}
		})
		ctx := context.Background()
		_, err := h.view.BranchHead(ctx, "main")
		if apiErr := policyMatrixTestError(t, err); apiErr.Kind != Auth || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("first 401 error = %#v, want auth 401", apiErr)
		}
		h.clock.Advance(10 * time.Minute)
		_, err = h.view.BranchHead(ctx, "main")
		apiErr := policyMatrixTestError(t, err)
		if apiErr.Kind != GitHub || apiErr.Status != http.StatusInternalServerError {
			t.Fatalf("body error probe = %#v, want github-error 500", apiErr)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		_, err = h.view.BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("blocked after body error probe = %v, want auth", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts after blocked probe = %d, want 2", attempts.Load())
		}
		h.clock.Advance(10 * time.Minute)
		sha, err := h.view.BranchHead(ctx, "main")
		if err != nil || sha != "ok" {
			t.Fatalf("next probe BranchHead() = (%q, %v), want (ok, nil)", sha, err)
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts after next probe = %d, want 3", attempts.Load())
		}
	})

	t.Run("job log redirect error on probe retains block", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			switch requests.Add(1) {
			case 1:
				pipeTestWriteJSON(w, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
			case 2:
				w.WriteHeader(http.StatusFound)
			default:
				_, _ = io.WriteString(w, "logtail")
			}
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		ctx := context.Background()
		_, err := h.view.getTail(ctx, "JobLog", policyMatrixJobLogPath, 4)
		if apiErr := policyMatrixTestError(t, err); apiErr.Kind != Auth || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("first 401 error = %#v, want auth 401", apiErr)
		}
		h.clock.Advance(10 * time.Minute)
		_, err = h.view.getTail(ctx, "JobLog", policyMatrixJobLogPath, 4)
		apiErr := policyMatrixTestError(t, err)
		if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
			t.Fatalf("job log redirect probe error = %#v, want github-error 302", apiErr)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2", requests.Load())
		}
		_, err = h.view.getTail(ctx, "JobLog", policyMatrixJobLogPath, 4)
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("blocked job log after redirect probe = %v, want auth", err)
		}
		if requests.Load() != 2 {
			t.Fatalf("requests after blocked job log probe = %d, want 2", requests.Load())
		}
		h.clock.Advance(10 * time.Minute)
		text, err := h.view.getTail(ctx, "JobLog", policyMatrixJobLogPath, 4)
		if err != nil || text != "tail" {
			t.Fatalf("next job log probe = (%q, %v), want (tail, nil)", text, err)
		}
		if requests.Load() != 3 {
			t.Fatalf("requests after next job log probe = %d, want 3", requests.Load())
		}
	})

	t.Run("job log body error on probe retains block", func(t *testing.T) {
		var attempts atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			t.Error("unexpected server request")
		}, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
			cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				switch attempts.Add(1) {
				case 1:
					return policyMatrixJSONResponse(req, http.StatusUnauthorized, `{"message":"Bad credentials"}`), nil
				case 2:
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Status:     http.StatusText(http.StatusInternalServerError),
						Header:     externalTestHeader("Content-Type", "application/json"),
						Body:       &pipeTestTruncatedBody{data: []byte(`{"message":"boom`)},
						Request:    req,
					}, nil
				default:
					return &http.Response{
						StatusCode: http.StatusOK,
						Status:     http.StatusText(http.StatusOK),
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader("logtail")),
						Request:    req,
					}, nil
				}
			})}
		})
		ctx := context.Background()
		_, err := h.view.getTail(ctx, "JobLog", policyMatrixJobLogPath, 4)
		if apiErr := policyMatrixTestError(t, err); apiErr.Kind != Auth || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("first 401 error = %#v, want auth 401", apiErr)
		}
		h.clock.Advance(10 * time.Minute)
		_, err = h.view.getTail(ctx, "JobLog", policyMatrixJobLogPath, 4)
		apiErr := policyMatrixTestError(t, err)
		if apiErr.Kind != GitHub || apiErr.Status != http.StatusInternalServerError {
			t.Fatalf("job log body probe error = %#v, want github-error 500", apiErr)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		_, err = h.view.getTail(ctx, "JobLog", policyMatrixJobLogPath, 4)
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("blocked job log after body probe = %v, want auth", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts after blocked job log probe = %d, want 2", attempts.Load())
		}
		h.clock.Advance(10 * time.Minute)
		text, err := h.view.getTail(ctx, "JobLog", policyMatrixJobLogPath, 4)
		if err != nil || text != "tail" {
			t.Fatalf("next job log body probe = (%q, %v), want (tail, nil)", text, err)
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts after next job log probe = %d, want 3", attempts.Load())
		}
	})
}

// TestPolicyFieldSelection proves that policy fields select runtime behavior
// rather than acting as documentation-only defaults.
func TestPolicyFieldSelection(t *testing.T) {
	t.Run("waitOnRateLimit", func(t *testing.T) {
		for _, base := range []struct {
			name   string
			policy Policy
		}{
			{name: "external read", policy: ExternalReadPolicy()},
			{name: "train", policy: TrainPolicy()},
		} {
			for _, tc := range []struct {
				name     string
				wait     bool
				wantSend int32
				wantWait []time.Duration
			}{
				{name: "wait", wait: true, wantSend: 2, wantWait: []time.Duration{30 * time.Second}},
				{name: "fast fail", wait: false, wantSend: 1},
			} {
				t.Run(base.name+"/"+tc.name, func(t *testing.T) {
					var requests atomic.Int32
					h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
						if requests.Add(1) == 1 {
							w.Header().Set("Retry-After", "30")
							pipeTestWriteJSON(w, http.StatusTooManyRequests, `{"message":"secondary rate limit"}`)
							return
						}
						pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
					}, func(cfg *Config) {
						p := base.policy
						p.waitOnRateLimit = tc.wait
						cfg.Policy = p
					})
					_, err := h.view.BranchHead(context.Background(), "main")
					if kind, ok := KindOf(err); !ok || kind != RateLimited {
						t.Fatalf("first BranchHead() error = %v, want rate-limited", err)
					}
					sha, err := h.view.BranchHead(context.Background(), "main")
					if tc.wait {
						if err != nil || sha != "ok" {
							t.Fatalf("waited BranchHead() = (%q, %v), want (ok, nil)", sha, err)
						}
						if _, paused := h.factory.Pause(); paused {
							t.Fatal("Pause() = true after successful wait, want false")
						}
					} else {
						apiErr := policyMatrixTestError(t, err)
						if apiErr.Kind != RateLimited || apiErr.Status != 0 || apiErr.RetryAfter != 30*time.Second {
							t.Fatalf("fast-fail error = %#v, want rate-limited status 0 retry 30s", apiErr)
						}
					}
					if got := requests.Load(); got != tc.wantSend {
						t.Fatalf("requests = %d, want %d", got, tc.wantSend)
					}
					policyMatrixAssertWaits(t, h.after.recorded(), tc.wantWait)
				})
			}
		}
	})

	t.Run("maxAttempts and retry selectors drive both policies", func(t *testing.T) {
		bases := []struct {
			name   string
			policy Policy
		}{
			{name: "external read", policy: ExternalReadPolicy()},
			{name: "train", policy: TrainPolicy()},
		}
		for _, base := range bases {
			t.Run(base.name+"/server retries", func(t *testing.T) {
				for _, tc := range []struct {
					name      string
					attempts  int
					retry     bool
					wantSends int32
				}{
					{name: "retry server error", attempts: 3, retry: true, wantSends: 3},
					{name: "server retry disabled", attempts: 3, retry: false, wantSends: 1},
					{name: "maxAttempts one", attempts: 1, retry: true, wantSends: 1},
				} {
					t.Run(tc.name, func(t *testing.T) {
						var requests atomic.Int32
						h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
							requests.Add(1)
							pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"upstream failure"}`)
						}, func(cfg *Config) {
							p := base.policy
							p.maxAttempts = tc.attempts
							p.retryServerError = tc.retry
							p.backoffEnabled = false
							cfg.Policy = p
						})
						_, err := h.view.BranchHead(context.Background(), "main")
						apiErr := policyMatrixTestError(t, err)
						if apiErr.Kind != GitHub || apiErr.Status != http.StatusBadGateway {
							t.Fatalf("error = %#v, want github-error 502", apiErr)
						}
						if got := requests.Load(); got != tc.wantSends {
							t.Fatalf("requests = %d, want %d", got, tc.wantSends)
						}
						if waits := h.after.recorded(); len(waits) != 0 {
							t.Fatalf("waits = %v, want none", waits)
						}
					})
				}
			})
			t.Run(base.name+"/transport retries", func(t *testing.T) {
				for _, tc := range []struct {
					name      string
					attempts  int
					retry     bool
					wantSends int32
				}{
					{name: "retry transport error", attempts: 3, retry: true, wantSends: 3},
					{name: "transport retry disabled", attempts: 3, retry: false, wantSends: 1},
					{name: "maxAttempts one", attempts: 1, retry: true, wantSends: 1},
				} {
					t.Run(tc.name, func(t *testing.T) {
						var attempts atomic.Int32
						h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
							t.Error("unexpected HTTP request")
						}, func(cfg *Config) {
							p := base.policy
							p.maxAttempts = tc.attempts
							p.retryTransportError = tc.retry
							p.backoffEnabled = false
							cfg.Policy = p
							cfg.HTTPClient = &http.Client{Transport: pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
								attempts.Add(1)
								return nil, errors.New("network down")
							})}
						})
						_, err := h.view.BranchHead(context.Background(), "main")
						apiErr := policyMatrixTestError(t, err)
						if apiErr.Kind != GitHub || apiErr.Status != 0 {
							t.Fatalf("error = %#v, want github-error status 0", apiErr)
						}
						if got := attempts.Load(); got != tc.wantSends {
							t.Fatalf("attempts = %d, want %d", got, tc.wantSends)
						}
						if waits := h.after.recorded(); len(waits) != 0 {
							t.Fatalf("waits = %v, want none", waits)
						}
					})
				}
			})
		}
	})

	t.Run("tail retry selectors drive both policies", func(t *testing.T) {
		for _, base := range []struct {
			name   string
			policy Policy
		}{
			{name: "external read", policy: ExternalReadPolicy()},
			{name: "train", policy: TrainPolicy()},
		} {
			t.Run(base.name, func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
				}, func(cfg *Config) {
					p := base.policy
					p.maxAttempts = 3
					p.retryServerError = true
					p.backoffEnabled = false
					cfg.Policy = p
				})
				text, err := h.view.getTail(context.Background(), "JobLog", policyMatrixJobLogPath, 4)
				if text != "" {
					t.Fatalf("getTail() text = %q, want empty", text)
				}
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != GitHub || apiErr.Status != http.StatusInternalServerError {
					t.Fatalf("error = %#v, want github-error 500", apiErr)
				}
				if got := requests.Load(); got != 3 {
					t.Fatalf("requests = %d, want 3", got)
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
			})
		}
	})

	t.Run("external read quota tick priority and backoff selectors", func(t *testing.T) {
		t.Run("quota selectors", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			}, func(cfg *Config) {
				p := ExternalReadPolicy()
				p.quotaEnabled = true
				p.quotaLimit = 5
				p.quotaReserve = 1
				p.quotaRefillPerSecond = quotaRefillRate(5)
				cfg.Policy = p
			})
			for i := 0; i < 4; i++ {
				if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
					t.Fatalf("BranchHead() call %d error = %v, want nil", i+1, err)
				}
			}
			_, err := h.view.BranchHead(context.Background(), "main")
			if kind, ok := KindOf(err); !ok || kind != RateLimited {
				t.Fatalf("at-reserve BranchHead() error = %v, want rate-limited", err)
			}
			if requests.Load() != 4 {
				t.Fatalf("requests = %d, want 4", requests.Load())
			}
		})

		t.Run("tick selectors", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			}, func(cfg *Config) {
				p := ExternalReadPolicy()
				p.tickEnabled = true
				p.perTick = 1
				cfg.Policy = p
			})
			view := h.factory.View("a").(*clientView)
			if view.tick == nil || view.tick.perTick != 1 {
				t.Fatalf("view tick = %#v, want perTick 1", view.tick)
			}
			if _, err := view.BranchHead(context.Background(), "main"); err != nil {
				t.Fatalf("first BranchHead() error = %v, want nil", err)
			}
			_, err := view.BranchHead(context.Background(), "main")
			if kind, ok := KindOf(err); !ok || kind != RateLimited {
				t.Fatalf("second BranchHead() error = %v, want rate-limited", err)
			}
			if requests.Load() != 1 {
				t.Fatalf("requests = %d, want 1", requests.Load())
			}
		})

		t.Run("priorityEnabled", func(t *testing.T) {
			for _, enabled := range []bool{true, false} {
				p := ExternalReadPolicy()
				p.quotaEnabled = true
				p.priorityEnabled = enabled
				clk := newFakeClock()
				g := newAdmissionPolicy(p, clk.Now, newFakeAfter().After)
				g.mu.Lock()
				g.tokens = 1
				low := &waiter{seq: 0, purpose: discovery}
				high := &waiter{seq: 1, purpose: judgment}
				g.waiters = []*waiter{low, high}
				got := g.selectWaiterLocked(false)
				g.mu.Unlock()
				if enabled && got != high {
					t.Fatalf("priorityEnabled=true selected purpose %v, want judgment", got.purpose)
				}
				if !enabled && got != low {
					t.Fatalf("priorityEnabled=false selected purpose %v, want FIFO discovery", got.purpose)
				}
			}
		})

		t.Run("backoff selectors", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"upstream failure"}`)
			}, func(cfg *Config) {
				p := ExternalReadPolicy()
				p.maxAttempts = 3
				p.retryServerError = true
				p.waitOnRateLimit = true
				p.backoffEnabled = true
				p.backoffJitter = false
				p.backoffBase = 3 * time.Second
				p.backoffMax = 4 * time.Second
				cfg.Policy = p
			})
			_, err := h.view.BranchHead(context.Background(), "main")
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusBadGateway {
				t.Fatalf("error = %#v, want github-error 502", apiErr)
			}
			if requests.Load() != 3 {
				t.Fatalf("requests = %d, want 3", requests.Load())
			}
			policyMatrixAssertWaits(t, h.after.recorded(), []time.Duration{3 * time.Second, 4 * time.Second})
			h.factory.admission.mu.Lock()
			backoffAttempt := h.factory.admission.backoffAttempt
			backoff := h.factory.admission.backoff
			h.factory.admission.mu.Unlock()
			if backoffAttempt != 3 || backoff != 4*time.Second {
				t.Fatalf("backoffAttempt/backoff = %d/%v, want 3/4s", backoffAttempt, backoff)
			}
		})
	})

	t.Run("serviceDeadlineRateLimited", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			rateLimited bool
		}{
			{name: "maps service deadline to rate limited", rateLimited: true},
			{name: "keeps caller deadline when disabled", rateLimited: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := TrainPolicy()
				p.serviceDeadlineRateLimited = tc.rateLimited
				clk := newFakeClock()
				never := make(chan time.Time)
				g := newAdmissionPolicy(p, clk.Now, func(time.Duration) <-chan time.Time { return never })
				g.observe(http.StatusTooManyRequests, externalTestHeader("Retry-After", "30"), clk.Now())
				ctx := newManualDeadlineContext()
				errCh := make(chan error, 1)
				go func() {
					errCh <- g.acquire(ctx, judgment, newTickCounter(64))
				}()
				waitForWaiters(t, g, 1)
				ctx.expire(serviceDeadlineCause{})
				var err error
				select {
				case err = <-errCh:
				case <-time.After(2 * time.Second):
					t.Fatal("acquire did not return after deadline")
				}
				var rateErr *rateLimitDeadlineError
				if tc.rateLimited {
					if !errors.As(err, &rateErr) {
						t.Fatalf("acquire error = %v, want rateLimitDeadlineError", err)
					}
				} else {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("acquire error = %v, want deadline exceeded", err)
					}
					if errors.As(err, &rateErr) {
						t.Fatalf("acquire error = %v, want raw service deadline", err)
					}
				}
			})
		}
	})

	t.Run("tick selectors", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			tick       bool
			perTick    int
			wantSecond bool
			wantTick   bool
		}{
			{name: "perTick from policy", tick: true, perTick: 1, wantSecond: true, wantTick: true},
			{name: "tickEnabled false disables ticks", tick: false, perTick: 1, wantSecond: false, wantTick: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) {
					p := TrainPolicy()
					p.tickEnabled = tc.tick
					p.perTick = tc.perTick
					cfg.Policy = p
				})
				view := h.factory.View("a").(*clientView)
				if (view.tick != nil) != tc.wantTick {
					t.Fatalf("view tick present = %v, want %v", view.tick != nil, tc.wantTick)
				}
				if _, err := view.BranchHead(context.Background(), "main"); err != nil {
					t.Fatalf("first BranchHead() error = %v, want nil", err)
				}
				_, err := view.BranchHead(context.Background(), "main")
				if tc.wantSecond {
					if kind, ok := KindOf(err); !ok || kind != RateLimited {
						t.Fatalf("second BranchHead() error = %v, want rate-limited", err)
					}
					if requests.Load() != 1 {
						t.Fatalf("requests = %d, want 1", requests.Load())
					}
				} else if err != nil {
					t.Fatalf("second BranchHead() error = %v, want nil", err)
				}
				if tc.wantTick {
					if got := view.tick.count(); got != 1 {
						t.Fatalf("tick count = %d, want 1", got)
					}
				}
				if waits := h.after.recorded(); len(waits) != 0 {
					t.Fatalf("waits = %v, want none", waits)
				}
			})
		}
	})

	t.Run("quota selectors", func(t *testing.T) {
		t.Run("limit reserve and refill from policy", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
			}, func(cfg *Config) {
				p := TrainPolicy()
				p.quotaLimit = 5
				p.quotaReserve = 1
				p.quotaRefillPerSecond = quotaRefillRate(5)
				cfg.Policy = p
			})
			a := h.factory.admission
			a.mu.Lock()
			limit, reserve, tokens, refill := a.limit, a.reserve, a.tokens, a.refillPerSecond
			a.mu.Unlock()
			if limit != 5 || reserve != 1 || tokens != 5 {
				t.Fatalf("admission quota = limit %d reserve %d tokens %v, want 5/1/5", limit, reserve, tokens)
			}
			assertApprox(t, "refillPerSecond", refill, quotaRefillRate(5))
			for i := 0; i < 4; i++ {
				if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
					t.Fatalf("BranchHead() call %d error = %v, want nil", i+1, err)
				}
			}
			_, err := h.view.BranchHead(context.Background(), "main")
			if kind, ok := KindOf(err); !ok || kind != RateLimited {
				t.Fatalf("at-reserve BranchHead() error = %v, want rate-limited", err)
			}
			if requests.Load() != 4 {
				t.Fatalf("requests = %d, want 4", requests.Load())
			}
		})

		t.Run("quotaEnabled bypasses token bucket", func(t *testing.T) {
			for _, enabled := range []bool{true, false} {
				p := TrainPolicy()
				p.quotaEnabled = enabled
				clk := newFakeClock()
				g := newAdmissionPolicy(p, clk.Now, newFakeAfter().After)
				g.tokens = 0
				err := g.acquire(context.Background(), write, nil)
				if enabled {
					if !errors.Is(err, errBudgetExhausted) {
						t.Fatalf("quotaEnabled=true acquire error = %v, want errBudgetExhausted", err)
					}
				} else if err != nil {
					t.Fatalf("quotaEnabled=false acquire error = %v, want nil", err)
				}
			}
		})
	})

	t.Run("priorityEnabled", func(t *testing.T) {
		for _, enabled := range []bool{true, false} {
			p := TrainPolicy()
			p.priorityEnabled = enabled
			clk := newFakeClock()
			g := newAdmissionPolicy(p, clk.Now, newFakeAfter().After)
			g.mu.Lock()
			g.tokens = 1
			low := &waiter{seq: 0, purpose: discovery}
			high := &waiter{seq: 1, purpose: judgment}
			g.waiters = []*waiter{low, high}
			got := g.selectWaiterLocked(false)
			g.mu.Unlock()
			if enabled && got != high {
				t.Fatalf("priorityEnabled=true selected purpose %v, want judgment", got.purpose)
			}
			if !enabled && got != low {
				t.Fatalf("priorityEnabled=false selected purpose %v, want FIFO discovery", got.purpose)
			}
		}
	})

	t.Run("backoff selectors", func(t *testing.T) {
		cases := []struct {
			name      string
			mutate    func(*Policy)
			wantWait  []time.Duration
			wantBack  int
			wantDelay time.Duration
		}{
			{
				name:     "backoffEnabled false skips waits",
				mutate:   func(p *Policy) { p.backoffEnabled = false },
				wantWait: nil,
				wantBack: 0,
			},
			{
				name: "jitter off uses backoffBase and backoffMax",
				mutate: func(p *Policy) {
					p.backoffJitter = false
					p.backoffBase = 3 * time.Second
					p.backoffMax = 4 * time.Second
				},
				wantWait:  []time.Duration{3 * time.Second, 4 * time.Second},
				wantBack:  3,
				wantDelay: 4 * time.Second,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"upstream failure"}`)
				}, func(cfg *Config) {
					p := TrainPolicy()
					tc.mutate(&p)
					cfg.Policy = p
				})
				var out map[string]any
				err := h.view.getJSON(context.Background(), "CheckRuns", policyMatrixChecksPath, nil, false, &out)
				apiErr := policyMatrixTestError(t, err)
				if apiErr.Kind != GitHub || apiErr.Status != http.StatusBadGateway {
					t.Fatalf("error = %#v, want github-error 502", apiErr)
				}
				if requests.Load() != 3 {
					t.Fatalf("requests = %d, want 3", requests.Load())
				}
				policyMatrixAssertWaits(t, h.after.recorded(), tc.wantWait)
				h.factory.admission.mu.Lock()
				backoffAttempt := h.factory.admission.backoffAttempt
				backoff := h.factory.admission.backoff
				h.factory.admission.mu.Unlock()
				if backoffAttempt != tc.wantBack {
					t.Fatalf("backoffAttempt = %d, want %d", backoffAttempt, tc.wantBack)
				}
				if backoff != tc.wantDelay {
					t.Fatalf("backoff = %v, want %v", backoff, tc.wantDelay)
				}
			})
		}

		t.Run("probeOnBackoff selects single probe admission", func(t *testing.T) {
			for _, probe := range []bool{true, false} {
				p := TrainPolicy()
				p.backoffJitter = false
				p.probeOnBackoff = probe
				started := make(chan struct{})
				release := make(chan struct{})
				var startOnce sync.Once
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					startOnce.Do(func() { close(started) })
					<-release
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) {
					cfg.Policy = p
				})
				h.factory.admission.observeResponse(http.StatusBadGateway, nil, nil, h.clock.Now())
				h.clock.Advance(time.Second)
				errCh := make(chan error, 1)
				go func() {
					_, err := h.view.BranchHead(context.Background(), "main")
					errCh <- err
				}()
				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("request did not start")
				}
				h.factory.admission.mu.Lock()
				inFlight := h.factory.admission.probeInFlight
				h.factory.admission.mu.Unlock()
				if inFlight != probe {
					t.Fatalf("probeInFlight = %v for probeOnBackoff=%v, want %v", inFlight, probe, probe)
				}
				close(release)
				if err := recvErr(t, errCh); err != nil {
					t.Fatalf("BranchHead() error = %v, want nil", err)
				}
			}
		})
	})

	t.Run("low quota selectors", func(t *testing.T) {
		resetAt := time.Unix(1700000000, 0).Add(time.Hour)
		cases := []struct {
			name      string
			mutate    func(*Policy)
			remaining int64
			wantLow   bool
		}{
			{name: "threshold from policy", mutate: func(p *Policy) { p.lowQuotaThresholdPercent = 50 }, remaining: 40, wantLow: true},
			{name: "lowQuotaEnabled false", mutate: func(p *Policy) { p.lowQuotaEnabled = false }, remaining: 19, wantLow: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-RateLimit-Limit", "100")
					w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(tc.remaining, 10))
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
				}, func(cfg *Config) {
					p := ExternalReadPolicy()
					tc.mutate(&p)
					cfg.Policy = p
				})
				if _, err := h.view.BranchHead(context.Background(), "main"); err != nil {
					t.Fatalf("BranchHead() error = %v, want nil", err)
				}
				until, low := h.factory.Low()
				if low != tc.wantLow {
					t.Fatalf("Low() = (%v, %v), want low %v", until, low, tc.wantLow)
				}
				if tc.wantLow && !until.Equal(resetAt) {
					t.Fatalf("Low() until = %v, want %v", until, resetAt)
				}
			})
		}
	})

	t.Run("unauthorized selectors", func(t *testing.T) {
		const token = "rejected-token"
		t.Run("block disabled", func(t *testing.T) {
			p := ExternalReadPolicy()
			p.unauthorizedBlock = false
			clk := newFakeClock()
			g := newAdmissionPolicy(p, clk.Now, newFakeAfter().After)
			g.observeCredentialStatus(token, http.StatusUnauthorized, 0)
			if probe, blocked := g.credentialProbe(token); probe != 0 || blocked {
				t.Fatalf("credentialProbe() = (%d, %v), want unblocked", probe, blocked)
			}
		})
		t.Run("window from policy", func(t *testing.T) {
			p := ExternalReadPolicy()
			p.unauthorizedBlockWindow = 2 * time.Minute
			clk := newFakeClock()
			g := newAdmissionPolicy(p, clk.Now, newFakeAfter().After)
			g.observeCredentialStatus(token, http.StatusUnauthorized, 0)
			clk.Advance(119 * time.Second)
			if _, blocked := g.credentialProbe(token); !blocked {
				t.Fatal("credentialProbe() unblocked before 2m window")
			}
			clk.Advance(time.Second)
			if probe, blocked := g.credentialProbe(token); probe == 0 || blocked {
				t.Fatalf("credentialProbe() at 2m = (%d, %v), want probe", probe, blocked)
			}
		})
		t.Run("probe disabled", func(t *testing.T) {
			p := ExternalReadPolicy()
			p.unauthorizedProbe = false
			clk := newFakeClock()
			g := newAdmissionPolicy(p, clk.Now, newFakeAfter().After)
			g.observeCredentialStatus(token, http.StatusUnauthorized, 0)
			clk.Advance(10 * time.Minute)
			if probe, blocked := g.credentialProbe(token); probe != 0 || !blocked {
				t.Fatalf("credentialProbe() after window = (%d, %v), want still blocked", probe, blocked)
			}
		})
	})

	t.Run("external rate limit wait selectors", func(t *testing.T) {
		t.Run("min and max wait", func(t *testing.T) {
			p := ExternalReadPolicy()
			p.rateLimitMinWait = 5 * time.Second
			p.rateLimitMaxWait = 10 * time.Second
			p.rateLimitPauseCap = time.Hour
			clk := newFakeClock()
			g := newAdmissionPolicy(p, clk.Now, newFakeAfter().After)
			for i, wait := range []time.Duration{5 * time.Second, 10 * time.Second, 10 * time.Second} {
				turn, err := g.beginExternal()
				if err != nil {
					t.Fatalf("round %d beginExternal: %v", i, err)
				}
				rl := g.observeExternalResponse(turn, http.StatusTooManyRequests, nil, "")
				if rl == nil {
					t.Fatalf("round %d observeExternalResponse returned nil", i)
				}
				want := clk.Now().Add(wait)
				if !rl.until.Equal(want) {
					t.Fatalf("round %d until = %v, want %v", i, rl.until, want)
				}
				clk.Advance(wait)
			}
		})
		t.Run("pause cap", func(t *testing.T) {
			p := ExternalReadPolicy()
			p.rateLimitPauseCap = 10 * time.Minute
			clk := newFakeClock()
			g := newAdmissionPolicy(p, clk.Now, newFakeAfter().After)
			turn, err := g.beginExternal()
			if err != nil {
				t.Fatalf("beginExternal: %v", err)
			}
			rl := g.observeExternalResponse(turn, http.StatusTooManyRequests, externalTestHeader("Retry-After", "3600"), "")
			if rl == nil {
				t.Fatal("observeExternalResponse returned nil")
			}
			want := clk.Now().Add(10 * time.Minute)
			if !rl.until.Equal(want) {
				t.Fatalf("until = %v, want paused cap %v", rl.until, want)
			}
		})
	})

	t.Run("deadlineToGitHubTimeout", func(t *testing.T) {
		var attempts atomic.Int32
		started := make(chan struct{}, 1)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"ok"}}`)
		}, func(cfg *Config) {
			p := TrainPolicy()
			p.deadlineToGitHubTimeout = false
			cfg.Policy = p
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
			t.Fatalf("error = %v, want raw deadline exceeded", err)
		}
		var apiErr *Error
		if errors.As(err, &apiErr) {
			t.Fatalf("error = %#v, want no *Error when deadlineToGitHubTimeout is false", apiErr)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
	})

	t.Run("writeRedirect", func(t *testing.T) {
		for _, follow := range []bool{false, true} {
			name := "none rejects redirect"
			if follow {
				name = "same-origin follows redirect"
			}
			t.Run(name, func(t *testing.T) {
				var requests atomic.Int32
				h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.URL.Path == policyMatrixPullPath {
						w.Header().Set("Location", "/moved-pull")
						w.WriteHeader(http.StatusFound)
						return
					}
					if r.Method != http.MethodPatch {
						t.Errorf("redirected write method = %s, want PATCH", r.Method)
					}
					pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
				}, func(cfg *Config) {
					p := TrainPolicy()
					if follow {
						p.writeRedirect = policyRedirectSameOrigin
					}
					cfg.Policy = p
				})
				resp, err := h.view.doWrite(context.Background(), "CloseCheckRequest", http.MethodPatch,
					policyMatrixPullPath, nil, map[string]string{"state": "closed"}, true)
				if follow {
					if err != nil || resp.Status != http.StatusOK {
						t.Fatalf("doWrite() = (%d, %v), want (200, nil)", resp.Status, err)
					}
					if requests.Load() != 2 {
						t.Fatalf("requests = %d, want 2", requests.Load())
					}
				} else {
					apiErr := policyMatrixTestError(t, err)
					if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
						t.Fatalf("doWrite() error = %#v, want github-error 302", apiErr)
					}
					if requests.Load() != 1 {
						t.Fatalf("requests = %d, want 1", requests.Load())
					}
					_ = resp
				}
			})
		}
	})

	t.Run("writeUnknownResult", func(t *testing.T) {
		var requests atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
		}, func(cfg *Config) {
			p := TrainPolicy()
			p.writeUnknownResult = false
			cfg.Policy = p
		})
		_, err := h.view.RerunFailedJobs(context.Background(), 1)
		apiErr := policyMatrixTestError(t, err)
		if apiErr.Kind != GitHub || apiErr.Status != http.StatusInternalServerError || apiErr.MayHaveSucceeded {
			t.Fatalf("error = %#v, want github-error 500 with MayHaveSucceeded false", apiErr)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})

	t.Run("attempt count selectors", func(t *testing.T) {
		const (
			targetSHA = "1111111111111111111111111111111111111111"
			oldSHA    = "2222222222222222222222222222222222222222"
		)
		t.Run("updateRefAttempts", func(t *testing.T) {
			var patches, requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch {
				case r.Method == http.MethodPatch && r.URL.Path == policyMatrixRefPath:
					patches.Add(1)
					pipeTestWriteJSON(w, http.StatusBadGateway, `{"message":"Server Error"}`)
				case r.Method == http.MethodGet && r.URL.Path == policyMatrixHeadPath:
					pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"`+oldSHA+`"}}`)
				default:
					pipeTestWriteJSON(w, http.StatusNotFound, `{"message":"Not Found"}`)
				}
			}, func(cfg *Config) {
				p := TrainPolicy()
				p.updateRefAttempts = 1
				cfg.Policy = p
			})
			err := h.view.UpdateRef(context.Background(), policyMatrixBranch, targetSHA)
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusBadGateway || !apiErr.MayHaveSucceeded {
				t.Fatalf("error = %#v, want github-error 502 may=true", apiErr)
			}
			if patches.Load() != 1 || requests.Load() != 2 {
				t.Fatalf("patch requests=%d total=%d, want 1 and 2", patches.Load(), requests.Load())
			}
		})

		t.Run("rerunFailedJobsAttempts", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				pipeTestWriteJSON(w, http.StatusInternalServerError, `{"message":"boom"}`)
			}, func(cfg *Config) {
				p := TrainPolicy()
				p.backoffJitter = false
				p.rerunFailedJobsAttempts = 2
				cfg.Policy = p
			})
			_, err := h.view.RerunFailedJobs(context.Background(), 1)
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusInternalServerError || !apiErr.MayHaveSucceeded {
				t.Fatalf("error = %#v, want github-error 500 may=true", apiErr)
			}
			if requests.Load() != 2 {
				t.Fatalf("requests = %d, want 2", requests.Load())
			}
			policyMatrixAssertWaits(t, h.after.recorded(), []time.Duration{time.Second})
		})
	})

	t.Run("redirect selectors", func(t *testing.T) {
		t.Run("readRedirect none", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Location", "/moved")
				w.WriteHeader(http.StatusFound)
			}, func(cfg *Config) {
				p := TrainPolicy()
				p.readRedirect = policyRedirectNone
				cfg.Policy = p
			})
			_, err := h.view.BranchHead(context.Background(), "main")
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound || requests.Load() != 1 {
				t.Fatalf("error = %#v requests=%d, want github-error 302 with 1 request", apiErr, requests.Load())
			}
		})

		t.Run("maxRedirects", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Location", "/loop")
				w.WriteHeader(http.StatusFound)
			}, func(cfg *Config) {
				p := TrainPolicy()
				p.maxRedirects = 1
				cfg.Policy = p
			})
			_, err := h.view.BranchHead(context.Background(), "main")
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
				t.Fatalf("error = %#v, want github-error 302", apiErr)
			}
			if !strings.Contains(apiErr.Message, "exceeded 1 redirects") {
				t.Fatalf("message = %q, want exceeded 1 redirects", apiErr.Message)
			}
			if requests.Load() != 2 {
				t.Fatalf("requests = %d, want 2", requests.Load())
			}
		})

		t.Run("jobLogRedirect none", func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Location", "/logs/final")
				w.WriteHeader(http.StatusFound)
			}, func(cfg *Config) {
				p := ExternalReadPolicy()
				p.jobLogRedirect = policyRedirectNone
				cfg.Policy = p
			})
			_, err := h.view.getTail(context.Background(), "JobLog", policyMatrixJobLogPath, 4)
			apiErr := policyMatrixTestError(t, err)
			if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound || requests.Load() != 1 {
				t.Fatalf("error = %#v requests=%d, want github-error 302 with 1 request", apiErr, requests.Load())
			}
		})
	})
}
