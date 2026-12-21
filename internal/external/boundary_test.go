package external

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func TestBoundaryErrorMapping(t *testing.T) {
	t.Parallel()

	if got := githubBoundaryError(context.Background(), nil, "/repos/o/r", time.Time{}); got != nil {
		t.Fatalf("githubBoundaryError(nil) = %v, want nil", got)
	}

	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	resetAt := now.Add(50 * time.Minute)
	retryAt := now.Add(45 * time.Second)
	rawPath := "/repos/o/r?access_token=raw-secret#fragment"
	path := "/repos/o/r"

	ctx, cancel := context.WithCancelCause(context.Background())
	customCause := errors.New("custom caller stop")
	cancel(customCause)
	callerEnded := fmt.Errorf("caller ended while reading %s: %w", path, customCause)
	contextCanceled := fmt.Errorf("wrapped: %w", context.Canceled)
	alreadyMapped := apperr.New(apperr.InvalidArgument, "already mapped")

	redirectMessage := "reading /repos/o/r returned HTTP 302, redirected to another host evil.example; not following"
	bodyLimitMessage := "GitHub response body for /repos/o/r is too large (limit 67108864 bytes)"

	cases := []struct {
		name            string
		ctx             context.Context
		err             error
		now             time.Time
		path            string
		wantUnchanged   bool
		wantNoAppErr    bool
		wantCode        apperr.Code
		wantDetail      string
		wantRestErr     bool
		wantRestKind    rest.Kind
		wantRestStatus  int
		wantRetryAfter  time.Duration
		wantResetAt     time.Time
		wantCause       error
		wantDetailCount string
	}{
		{
			name:           "auth login expired 401",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.Auth, Status: http.StatusUnauthorized, Message: "Bad credentials"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub login problem: GitHub login expired, reading /repos/o/r returned HTTP 401: Bad credentials",
			wantRestErr:    true,
			wantRestKind:   rest.Auth,
			wantRestStatus: http.StatusUnauthorized,
		},
		{
			name:           "auth permission denied 403",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.Auth, Status: http.StatusForbidden, Message: "Resource not accessible"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub login problem: permission denied, reading /repos/o/r returned HTTP 403: Resource not accessible",
			wantRestErr:    true,
			wantRestKind:   rest.Auth,
			wantRestStatus: http.StatusForbidden,
		},
		{
			name: "auth login blocked",
			ctx:  context.Background(),
			err: &rest.Error{
				Kind:    rest.Auth,
				Message: "GitHub login has expired; no more requests will be sent before reading /repos/o/r, log in again",
			},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub login problem: GitHub login has expired; no more requests will be sent before reading /repos/o/r, log in again",
			wantRestErr:  true,
			wantRestKind: rest.Auth,
		},
		{
			name: "auth credential acquisition failure",
			ctx:  context.Background(),
			err: &rest.Error{
				Kind:    rest.Auth,
				Message: "GitHub login problem: cannot get GitHub login credentials: gh auth token failed: [masked]",
			},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub login problem: cannot get GitHub login credentials: gh auth token failed: [masked]",
			wantRestErr:  true,
			wantRestKind: rest.Auth,
		},
		{
			name:           "not found 404",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.NotFound, Status: http.StatusNotFound, Message: "Not Found"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "the requested content does not exist on GitHub: reading /repos/o/r returned HTTP 404: Not Found",
			wantRestErr:    true,
			wantRestKind:   rest.NotFound,
			wantRestStatus: http.StatusNotFound,
		},
		{
			name:           "not found 410",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.NotFound, Status: http.StatusGone, Message: "Gone"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "the requested content does not exist on GitHub: reading /repos/o/r returned HTTP 410: Gone",
			wantRestErr:    true,
			wantRestKind:   rest.NotFound,
			wantRestStatus: http.StatusGone,
		},
		{
			name:           "conflict 409 compatibility",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.Conflict, Status: http.StatusConflict, Message: "Conflict"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "the requested content does not exist on GitHub: reading /repos/o/r returned HTTP 409: Conflict",
			wantRestErr:    true,
			wantRestKind:   rest.Conflict,
			wantRestStatus: http.StatusConflict,
		},
		{
			name:           "conflict 422",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.Conflict, Status: http.StatusUnprocessableEntity, Message: "Validation Failed"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 422: Validation Failed",
			wantRestErr:    true,
			wantRestKind:   rest.Conflict,
			wantRestStatus: http.StatusUnprocessableEntity,
		},
		{
			name:           "branch protected",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.BranchProtected, Status: http.StatusUnprocessableEntity, Message: "Required status check failed"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 422: Required status check failed",
			wantRestErr:    true,
			wantRestKind:   rest.BranchProtected,
			wantRestStatus: http.StatusUnprocessableEntity,
		},
		{
			name: "rate limited with reset time",
			ctx:  context.Background(),
			err: &rest.Error{
				Kind:    rest.RateLimited,
				Status:  http.StatusTooManyRequests,
				Message: "API rate limit exceeded",
				ResetAt: resetAt,
			},
			now:            now,
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "reading /repos/o/r failed: GitHub rate limited (HTTP 429): API rate limit exceeded, expected to recover at " + clock.Local(resetAt).Format(time.RFC3339),
			wantRestErr:    true,
			wantRestKind:   rest.RateLimited,
			wantRestStatus: http.StatusTooManyRequests,
			wantResetAt:    resetAt,
		},
		{
			name: "rate limited with retry after",
			ctx:  context.Background(),
			err: &rest.Error{
				Kind:       rest.RateLimited,
				Message:    "GitHub rate limit exceeded",
				RetryAfter: 45 * time.Second,
			},
			now:            now,
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "reading /repos/o/r failed: GitHub rate limited: GitHub rate limit exceeded, expected to recover at " + clock.Local(retryAt).Format(time.RFC3339),
			wantRestErr:    true,
			wantRestKind:   rest.RateLimited,
			wantRetryAfter: 45 * time.Second,
		},
		{
			name: "rate limited with retry after and reset time",
			ctx:  context.Background(),
			err: &rest.Error{
				Kind:       rest.RateLimited,
				Status:     http.StatusTooManyRequests,
				Message:    "API rate limit exceeded",
				RetryAfter: 50 * time.Minute,
				ResetAt:    resetAt,
			},
			now:            now,
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "reading /repos/o/r failed: GitHub rate limited (HTTP 429): API rate limit exceeded, expected to recover at " + clock.Local(resetAt).Format(time.RFC3339),
			wantRestErr:    true,
			wantRestKind:   rest.RateLimited,
			wantRestStatus: http.StatusTooManyRequests,
			wantRetryAfter: 50 * time.Minute,
			wantResetAt:    resetAt,
		},
		{
			name:           "github server error",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.GitHub, Status: http.StatusBadGateway, Message: "Bad Gateway"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 502: Bad Gateway",
			wantRestErr:    true,
			wantRestKind:   rest.GitHub,
			wantRestStatus: http.StatusBadGateway,
		},
		{
			name:         "github timeout",
			ctx:          context.Background(),
			err:          &rest.Error{Kind: rest.GitHub, Message: "GitHub request timed out"},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub is temporarily unavailable: reading /repos/o/r timed out (20s)",
			wantRestErr:  true,
			wantRestKind: rest.GitHub,
		},
		{
			name:           "github body too large",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.GitHub, Status: http.StatusOK, Message: bodyLimitMessage},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: response body for /repos/o/r is too large (limit 67108864 bytes)",
			wantRestErr:    true,
			wantRestKind:   rest.GitHub,
			wantRestStatus: http.StatusOK,
		},
		{
			name:            "github redirect",
			ctx:             context.Background(),
			err:             &rest.Error{Kind: rest.GitHub, Status: http.StatusFound, Message: redirectMessage},
			path:            rawPath,
			wantCode:        apperr.ExternalUnavailable,
			wantDetail:      "GitHub is temporarily unavailable: " + redirectMessage,
			wantDetailCount: "reading ",
			wantRestErr:     true,
			wantRestKind:    rest.GitHub,
			wantRestStatus:  http.StatusFound,
		},
		{
			name:         "github transport failure",
			ctx:          context.Background(),
			err:          &rest.Error{Kind: rest.GitHub, Message: "dial tcp 127.0.0.1:1: connect: connection refused"},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub is temporarily unavailable: reading /repos/o/r failed: dial tcp 127.0.0.1:1: connect: connection refused",
			wantRestErr:  true,
			wantRestKind: rest.GitHub,
		},
		{
			name: "github transport failure with query",
			ctx:  context.Background(),
			err: &rest.Error{
				Kind:    rest.GitHub,
				Message: `Get "http://127.0.0.1/repos/o/r?access_token=raw-secret": dial tcp 127.0.0.1:1: connect: connection refused`,
			},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   `GitHub is temporarily unavailable: reading /repos/o/r failed: Get "http://127.0.0.1/repos/o/r": dial tcp 127.0.0.1:1: connect: connection refused`,
			wantRestErr:  true,
			wantRestKind: rest.GitHub,
		},
		{
			name:           "github decode failure",
			ctx:            context.Background(),
			err:            &rest.Error{Kind: rest.GitHub, Status: http.StatusOK, Message: "decode response: invalid character 'x'"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 200: decode response: invalid character 'x'",
			wantRestErr:    true,
			wantRestKind:   rest.GitHub,
			wantRestStatus: http.StatusOK,
		},
		{
			name:           "wrapped rest error",
			ctx:            context.Background(),
			err:            fmt.Errorf("outer wrapper: %w", &rest.Error{Kind: rest.GitHub, Status: http.StatusServiceUnavailable, Message: "unavailable"}),
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 503: unavailable",
			wantRestErr:    true,
			wantRestKind:   rest.GitHub,
			wantRestStatus: http.StatusServiceUnavailable,
		},
		{
			name:         "unknown error",
			ctx:          context.Background(),
			err:          errors.New("plain failure"),
			path:         rawPath,
			wantCode:     apperr.Internal,
			wantDetail:   "reading /repos/o/r failed: plain failure",
			wantRestErr:  false,
			wantRestKind: "",
		},
		{
			name:          "already mapped apperr",
			ctx:           context.Background(),
			err:           alreadyMapped,
			path:          rawPath,
			wantUnchanged: true,
			wantCode:      apperr.InvalidArgument,
		},
		{
			name:          "caller ended custom cause",
			ctx:           ctx,
			err:           callerEnded,
			path:          rawPath,
			wantUnchanged: true,
			wantNoAppErr:  true,
			wantCause:     customCause,
		},
		{
			name:          "context canceled",
			ctx:           context.Background(),
			err:           contextCanceled,
			path:          rawPath,
			wantUnchanged: true,
			wantNoAppErr:  true,
			wantCause:     context.Canceled,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := githubBoundaryError(tc.ctx, tc.err, tc.path, tc.now)
			if tc.wantUnchanged {
				if !errors.Is(got, tc.err) {
					t.Fatalf("error = %v, want unchanged %v", got, tc.err)
				}
				if tc.wantNoAppErr {
					if code, ok := apperr.CodeOf(got); ok {
						t.Fatalf("unchanged error has apperr code %q, want none", code)
					}
				} else if code, ok := apperr.CodeOf(got); !ok || code != tc.wantCode {
					t.Fatalf("code = %q, %v; want %q", code, ok, tc.wantCode)
				}
				if tc.wantCause != nil && !errors.Is(got, tc.wantCause) {
					t.Fatalf("error %v does not preserve cause %v", got, tc.wantCause)
				}
				return
			}

			code, ok := apperr.CodeOf(got)
			if !ok || code != tc.wantCode {
				t.Fatalf("code = %q, %v; want %q (error %v)", code, ok, tc.wantCode, got)
			}
			var appErr *apperr.Error
			if !errors.As(got, &appErr) || appErr == nil {
				t.Fatalf("error %T = %v, want *apperr.Error", got, got)
			}
			if appErr.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", appErr.Detail, tc.wantDetail)
			}
			if strings.Contains(appErr.Detail, "raw-secret") {
				t.Errorf("detail %q contains query secret", appErr.Detail)
			}
			if tc.wantDetailCount != "" && strings.Count(appErr.Detail, tc.wantDetailCount) != 1 {
				t.Errorf("detail %q has %q %d times, want once", appErr.Detail, tc.wantDetailCount, strings.Count(appErr.Detail, tc.wantDetailCount))
			}
			problem := apperr.Problem(got)
			if want := apperr.ProblemTypePrefix + string(tc.wantCode); problem.Type != want {
				t.Errorf("problem type = %q, want %q", problem.Type, want)
			}
			if strings.Contains(problem.Type, "urn:merge-train") {
				t.Errorf("problem type = %q uses a legacy URN", problem.Type)
			}
			var restErr *rest.Error
			if tc.wantRestErr {
				if !errors.As(got, &restErr) || restErr == nil {
					t.Fatalf("error %v does not preserve *rest.Error cause", got)
				}
				if restErr.Kind != tc.wantRestKind || restErr.Status != tc.wantRestStatus {
					t.Errorf("rest error = kind %q status %d, want kind %q status %d", restErr.Kind, restErr.Status, tc.wantRestKind, tc.wantRestStatus)
				}
				if tc.wantRetryAfter != 0 && restErr.RetryAfter != tc.wantRetryAfter {
					t.Errorf("RetryAfter = %s, want %s", restErr.RetryAfter, tc.wantRetryAfter)
				}
				if !tc.wantResetAt.IsZero() && !restErr.ResetAt.Equal(tc.wantResetAt) {
					t.Errorf("ResetAt = %v, want %v", restErr.ResetAt, tc.wantResetAt)
				}
			} else if errors.As(got, &restErr) {
				t.Errorf("error %v unexpectedly preserves *rest.Error %+v", got, restErr)
			}
			if strings.Contains(got.Error(), "raw-secret") {
				t.Errorf("error %q contains query secret", got)
			}
		})
	}
}

func TestBoundaryReadMissingUsesMappedError(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "not found",
			err:  &rest.Error{Kind: rest.NotFound, Status: http.StatusNotFound, Message: "Not Found"},
			want: true,
		},
		{
			name: "conflict 409",
			err:  &rest.Error{Kind: rest.Conflict, Status: http.StatusConflict, Message: "Conflict"},
			want: true,
		},
		{
			name: "conflict 422",
			err:  &rest.Error{Kind: rest.Conflict, Status: http.StatusUnprocessableEntity, Message: "Validation Failed"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mapped := githubBoundaryError(context.Background(), tc.err, "/repos/o/r", now)
			if got := githubReadMissing(mapped); got != tc.want {
				t.Errorf("githubReadMissing(%v) = %v, want %v", mapped, got, tc.want)
			}
		})
	}
}

func TestBoundaryReadFailedKeepsMappedDetail(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	mapped := githubBoundaryError(
		context.Background(),
		&rest.Error{Kind: rest.GitHub, Status: http.StatusBadGateway, Message: "Bad Gateway"},
		"/repos/o/r?token=raw-secret",
		now,
	)
	err := readFailed("issue", mapped)
	if err == nil {
		t.Fatal("readFailed returned nil")
	}
	const wantReason = "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 502: Bad Gateway"
	if got, want := err.Error(), "cannot read issue: "+wantReason; got != want {
		t.Errorf("readFailed error = %q, want %q", got, want)
	}
	var readErr *readError
	if !errors.As(err, &readErr) || readErr == nil {
		t.Fatalf("error %T = %v, want *readError", err, err)
	}
	if readErr.Reason != wantReason {
		t.Errorf("readError Reason = %q, want %q", readErr.Reason, wantReason)
	}
	if strings.Contains(readErr.Reason, "external-unavailable") || strings.Contains(readErr.Reason, "github github-error") {
		t.Errorf("readError Reason = %q leaks internal error formatting", readErr.Reason)
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Errorf("code = %q, %v; want external-unavailable", code, ok)
	}
	if kind, ok := rest.KindOf(err); !ok || kind != rest.GitHub {
		t.Errorf("rest kind = %q, %v; want github-error", kind, ok)
	}
}

func TestBoundaryReadUsesModuleClockAndRecoveryTime(t *testing.T) {
	f := newFixture(t)
	f.GitHub.SetRepo("example/app", fakegithub.Repo{})
	f.GitHub.Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: 2 * time.Minute, Times: 1})

	_, err := readGitHubPage(t.Context(), f.M, "/repos/example/app", nil)
	if err == nil {
		t.Fatal("rate-limited read succeeded, want error")
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Fatalf("code = %q, %v; want external-unavailable (error %v)", code, ok, err)
	}
	until, paused := f.M.gh.Pause()
	if !paused || !until.Equal(fixtureStart.Add(2*time.Minute)) {
		t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, fixtureStart.Add(2*time.Minute))
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("error %T = %v, want *apperr.Error", err, err)
	}
	wantRecovery := clock.Local(until).Format(time.RFC3339)
	if !strings.Contains(appErr.Detail, "rate limit") || !strings.Contains(appErr.Detail, "expected to recover at "+wantRecovery) {
		t.Errorf("detail = %q, want rate limit and recovery %s", appErr.Detail, wantRecovery)
	}
	if !strings.Contains(appErr.Detail, "/repos/example/app") {
		t.Errorf("detail = %q, want request path", appErr.Detail)
	}
}
