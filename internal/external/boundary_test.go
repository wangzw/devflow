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
	"github.com/wangzw/devflow/internal/external/github"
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
		wantRestKind    github.Kind
		wantRestStatus  int
		wantRetryAfter  time.Duration
		wantResetAt     time.Time
		wantCause       error
		wantDetailCount string
	}{
		{
			name:           "auth login expired 401",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.Auth, Status: http.StatusUnauthorized, Message: "Bad credentials"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub login problem: GitHub login expired, reading /repos/o/r returned HTTP 401: Bad credentials",
			wantRestErr:    true,
			wantRestKind:   github.Auth,
			wantRestStatus: http.StatusUnauthorized,
		},
		{
			name:           "auth permission denied 403",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.Auth, Status: http.StatusForbidden, Message: "Resource not accessible"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub login problem: permission denied, reading /repos/o/r returned HTTP 403: Resource not accessible",
			wantRestErr:    true,
			wantRestKind:   github.Auth,
			wantRestStatus: http.StatusForbidden,
		},
		{
			name: "auth login blocked",
			ctx:  context.Background(),
			err: &github.Error{
				Kind:    github.Auth,
				Message: "GitHub login has expired; no more requests will be sent before reading /repos/o/r, log in again",
			},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub login problem: GitHub login has expired; no more requests will be sent before reading /repos/o/r, log in again",
			wantRestErr:  true,
			wantRestKind: github.Auth,
		},
		{
			name: "auth credential acquisition failure",
			ctx:  context.Background(),
			err: &github.Error{
				Kind:    github.Auth,
				Message: "GitHub login problem: cannot get GitHub login credentials: gh auth token failed: [masked]",
			},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub login problem: cannot get GitHub login credentials: gh auth token failed: [masked]",
			wantRestErr:  true,
			wantRestKind: github.Auth,
		},
		{
			name:           "not found 404",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.NotFound, Status: http.StatusNotFound, Message: "Not Found"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "the requested content does not exist on GitHub: reading /repos/o/r returned HTTP 404: Not Found",
			wantRestErr:    true,
			wantRestKind:   github.NotFound,
			wantRestStatus: http.StatusNotFound,
		},
		{
			name:           "not found 410",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.NotFound, Status: http.StatusGone, Message: "Gone"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "the requested content does not exist on GitHub: reading /repos/o/r returned HTTP 410: Gone",
			wantRestErr:    true,
			wantRestKind:   github.NotFound,
			wantRestStatus: http.StatusGone,
		},
		{
			name:           "legacy status 404 with github kind",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.GitHub, Status: http.StatusNotFound, Message: "Not Found"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "the requested content does not exist on GitHub: reading /repos/o/r returned HTTP 404: Not Found",
			wantRestErr:    true,
			wantRestKind:   github.GitHub,
			wantRestStatus: http.StatusNotFound,
		},
		{
			name:           "conflict 409 compatibility",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.Conflict, Status: http.StatusConflict, Message: "Conflict"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "the requested content does not exist on GitHub: reading /repos/o/r returned HTTP 409: Conflict",
			wantRestErr:    true,
			wantRestKind:   github.Conflict,
			wantRestStatus: http.StatusConflict,
		},
		{
			name:           "legacy status 409 with github kind",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.GitHub, Status: http.StatusConflict, Message: "Conflict"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "the requested content does not exist on GitHub: reading /repos/o/r returned HTTP 409: Conflict",
			wantRestErr:    true,
			wantRestKind:   github.GitHub,
			wantRestStatus: http.StatusConflict,
		},
		{
			name:           "conflict 422",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.Conflict, Status: http.StatusUnprocessableEntity, Message: "Validation Failed"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 422: Validation Failed",
			wantRestErr:    true,
			wantRestKind:   github.Conflict,
			wantRestStatus: http.StatusUnprocessableEntity,
		},
		{
			name:           "branch protected",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.BranchProtected, Status: http.StatusUnprocessableEntity, Message: "Required status check failed"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 422: Required status check failed",
			wantRestErr:    true,
			wantRestKind:   github.BranchProtected,
			wantRestStatus: http.StatusUnprocessableEntity,
		},
		{
			name: "rate limited with reset time",
			ctx:  context.Background(),
			err: &github.Error{
				Kind:    github.RateLimited,
				Status:  http.StatusTooManyRequests,
				Message: "API rate limit exceeded",
				ResetAt: resetAt,
			},
			now:            now,
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "reading /repos/o/r failed: GitHub rate limited (HTTP 429): API rate limit exceeded, expected to recover at " + clock.Local(resetAt).Format(time.RFC3339),
			wantRestErr:    true,
			wantRestKind:   github.RateLimited,
			wantRestStatus: http.StatusTooManyRequests,
			wantResetAt:    resetAt,
		},
		{
			name: "rate limited with retry after",
			ctx:  context.Background(),
			err: &github.Error{
				Kind:       github.RateLimited,
				Message:    "GitHub rate limit exceeded",
				RetryAfter: 45 * time.Second,
			},
			now:            now,
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "reading /repos/o/r failed: GitHub rate limited: GitHub rate limit exceeded, expected to recover at " + clock.Local(retryAt).Format(time.RFC3339),
			wantRestErr:    true,
			wantRestKind:   github.RateLimited,
			wantRetryAfter: 45 * time.Second,
		},
		{
			name: "rate limited with retry after and reset time",
			ctx:  context.Background(),
			err: &github.Error{
				Kind:       github.RateLimited,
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
			wantRestKind:   github.RateLimited,
			wantRestStatus: http.StatusTooManyRequests,
			wantRetryAfter: 50 * time.Minute,
			wantResetAt:    resetAt,
		},
		{
			name:           "github server error",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.GitHub, Status: http.StatusBadGateway, Message: "Bad Gateway"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 502: Bad Gateway",
			wantRestErr:    true,
			wantRestKind:   github.GitHub,
			wantRestStatus: http.StatusBadGateway,
		},
		{
			name:         "github timeout",
			ctx:          context.Background(),
			err:          &github.Error{Kind: github.GitHub, Message: "GitHub request timed out"},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub is temporarily unavailable: reading /repos/o/r timed out (20s)",
			wantRestErr:  true,
			wantRestKind: github.GitHub,
		},
		{
			name:           "github body too large",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.GitHub, Status: http.StatusOK, Message: bodyLimitMessage},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: response body for /repos/o/r is too large (limit 67108864 bytes)",
			wantRestErr:    true,
			wantRestKind:   github.GitHub,
			wantRestStatus: http.StatusOK,
		},
		{
			name:            "github redirect",
			ctx:             context.Background(),
			err:             &github.Error{Kind: github.GitHub, Status: http.StatusFound, Message: redirectMessage},
			path:            rawPath,
			wantCode:        apperr.ExternalUnavailable,
			wantDetail:      "GitHub is temporarily unavailable: " + redirectMessage,
			wantDetailCount: "reading ",
			wantRestErr:     true,
			wantRestKind:    github.GitHub,
			wantRestStatus:  http.StatusFound,
		},
		{
			name:         "github transport failure",
			ctx:          context.Background(),
			err:          &github.Error{Kind: github.GitHub, Message: "dial tcp 127.0.0.1:1: connect: connection refused"},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub is temporarily unavailable: reading /repos/o/r failed: dial tcp 127.0.0.1:1: connect: connection refused",
			wantRestErr:  true,
			wantRestKind: github.GitHub,
		},
		{
			name: "github transport failure with query",
			ctx:  context.Background(),
			err: &github.Error{
				Kind:    github.GitHub,
				Message: `Get "http://127.0.0.1/repos/o/r?access_token=raw-secret": dial tcp 127.0.0.1:1: connect: connection refused`,
			},
			path:         rawPath,
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   `GitHub is temporarily unavailable: reading /repos/o/r failed: Get "http://127.0.0.1/repos/o/r": dial tcp 127.0.0.1:1: connect: connection refused`,
			wantRestErr:  true,
			wantRestKind: github.GitHub,
		},
		{
			name:           "github decode failure",
			ctx:            context.Background(),
			err:            &github.Error{Kind: github.GitHub, Status: http.StatusOK, Message: "decode response: invalid character 'x'"},
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 200: decode response: invalid character 'x'",
			wantRestErr:    true,
			wantRestKind:   github.GitHub,
			wantRestStatus: http.StatusOK,
		},
		{
			name:           "wrapped rest error",
			ctx:            context.Background(),
			err:            fmt.Errorf("outer wrapper: %w", &github.Error{Kind: github.GitHub, Status: http.StatusServiceUnavailable, Message: "unavailable"}),
			path:           rawPath,
			wantCode:       apperr.ExternalUnavailable,
			wantDetail:     "GitHub is temporarily unavailable: reading /repos/o/r returned HTTP 503: unavailable",
			wantRestErr:    true,
			wantRestKind:   github.GitHub,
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
			name:          "caller ended read prefix",
			ctx:           context.Background(),
			err:           fmt.Errorf("caller ended while reading %s: %w", path, customCause),
			path:          rawPath,
			wantUnchanged: true,
			wantNoAppErr:  true,
			wantCause:     customCause,
		},
		{
			name:          "caller ended credential prefix",
			ctx:           context.Background(),
			err:           fmt.Errorf("%s: %w", githubCallerEndedCredentialPrefix, customCause),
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
		{
			name:          "context deadline exceeded",
			ctx:           context.Background(),
			err:           fmt.Errorf("wrapped: %w", context.DeadlineExceeded),
			path:          rawPath,
			wantUnchanged: true,
			wantNoAppErr:  true,
			wantCause:     context.DeadlineExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := githubBoundaryError(tc.ctx, tc.err, tc.path, tc.now)
			checkText := func(err error) {
				t.Helper()
				if err == nil {
					t.Fatal("error = nil")
				}
				if strings.Contains(err.Error(), "raw-secret") {
					t.Errorf("error %q contains query secret", err)
				}
				if strings.Contains(err.Error(), "urn:merge-train") {
					t.Errorf("error %q contains a legacy URN", err)
				}
			}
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
				if fmt.Sprintf("%T", got) == "*apperr.Error" && tc.wantNoAppErr {
					t.Fatalf("unchanged error %T = %v, want no apperr.Error", got, got)
				}
				checkText(got)
			} else {
				code, ok := apperr.CodeOf(got)
				if !ok || code != tc.wantCode {
					t.Fatalf("code = %q, %v; want %q (error %v)", code, ok, tc.wantCode, got)
				}
				var appErr *apperr.Error
				if !errors.As(got, &appErr) || appErr == nil {
					t.Fatalf("error %T = %v, want *apperr.Error", got, got)
				}
				if gotType := fmt.Sprintf("%T", got); gotType != "*apperr.Error" {
					t.Errorf("error type = %s, want direct *apperr.Error", gotType)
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
				if !strings.HasPrefix(problem.Type, apperr.ProblemTypePrefix) || strings.Contains(problem.Type, "urn:merge-train") {
					t.Errorf("problem type = %q does not use the devflow URN namespace", problem.Type)
				}
				if problem.Status != apperr.Status(tc.wantCode) {
					t.Errorf("problem status = %d, want %d", problem.Status, apperr.Status(tc.wantCode))
				}
				if strings.Contains(problem.Detail, "raw-secret") {
					t.Errorf("problem detail %q contains query secret", problem.Detail)
				}
				var restErr *github.Error
				if tc.wantRestErr {
					if !errors.As(got, &restErr) || restErr == nil {
						t.Fatalf("error %v does not preserve *github.Error cause", got)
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
					t.Errorf("error %v unexpectedly preserves *github.Error %+v", got, restErr)
				}
				checkText(got)
			}

			wantReadReason := got.Error()
			var mappedAppErr *apperr.Error
			if errors.As(got, &mappedAppErr) && mappedAppErr != nil && mappedAppErr.Detail != "" {
				wantReadReason = mappedAppErr.Detail
			}
			readResult := readFailed("issue", got)
			var readErr *readError
			if !errors.As(readResult, &readErr) || readErr == nil {
				t.Fatalf("readFailed error = %T, want *readError", readResult)
			}
			if readErr.What != "issue" || readErr.Reason != wantReadReason {
				t.Errorf("readFailed = what %q reason %q, want issue %q", readErr.What, readErr.Reason, wantReadReason)
			}
			if gotRead := readResult.Error(); gotRead != "cannot read issue: "+wantReadReason {
				t.Errorf("readFailed error = %q, want %q", gotRead, "cannot read issue: "+wantReadReason)
			}
			if !errors.Is(readResult, got) {
				t.Errorf("readFailed result does not unwrap to original error %v", got)
			}
			if tc.wantCause != nil && !errors.Is(readResult, tc.wantCause) {
				t.Errorf("readFailed result does not preserve cause %v", tc.wantCause)
			}
			if code, ok := apperr.CodeOf(got); ok {
				if gotCode, gotOK := apperr.CodeOf(readResult); !gotOK || gotCode != code {
					t.Errorf("readFailed code = %q, %v; want %q", gotCode, gotOK, code)
				}
			} else if code, ok := apperr.CodeOf(readResult); ok {
				t.Errorf("readFailed code = %q, want none (original had none)", code)
			}
			if kind, ok := github.KindOf(got); ok {
				if gotKind, gotOK := github.KindOf(readResult); !gotOK || gotKind != kind {
					t.Errorf("readFailed rest kind = %q, %v; want %q", gotKind, gotOK, kind)
				}
			} else if kind, ok := github.KindOf(readResult); ok {
				t.Errorf("readFailed rest kind = %q, want none", kind)
			}
			checkText(readResult)
		})
	}
}

func TestBoundaryCredentialErrorMapping(t *testing.T) {
	t.Parallel()

	if got := githubCredentialBoundaryError(context.Background(), nil); got != nil {
		t.Fatalf("githubCredentialBoundaryError(nil) = %v, want nil", got)
	}
	cause := errors.New("caller canceled token")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	cases := []struct {
		name          string
		ctx           context.Context
		err           error
		wantUnchanged bool
		wantNoAppErr  bool
		wantCause     error
		wantDetail    string
		wantText      string
		wantRestAuth  bool
	}{
		{
			name:          "caller ended credential prefix",
			ctx:           context.Background(),
			err:           fmt.Errorf("%s: %w", githubCallerEndedCredentialPrefix, cause),
			wantUnchanged: true,
			wantNoAppErr:  true,
			wantCause:     cause,
		},
		{
			name:         "canceled while acquiring",
			ctx:          ctx,
			err:          errors.New("other failure"),
			wantNoAppErr: true,
			wantCause:    cause,
			wantText:     githubCallerEndedCredentialPrefix + ": " + cause.Error(),
		},
		{
			name:         "auth failure redacts query",
			ctx:          context.Background(),
			err:          &github.Error{Kind: github.Auth, Message: "GitHub login problem: gh failed reading /login?access_token=raw-secret"},
			wantDetail:   "GitHub login problem: gh failed reading /login",
			wantRestAuth: true,
		},
		{
			name:       "generic failure report",
			ctx:        context.Background(),
			err:        errors.New("gh failed at /login?access_token=raw-secret"),
			wantDetail: "GitHub login problem: GitHub token unavailable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := githubCredentialBoundaryError(tc.ctx, tc.err)
			if got == nil {
				t.Fatal("githubCredentialBoundaryError returned nil")
			}
			if tc.wantUnchanged {
				if !errors.Is(got, tc.err) {
					t.Fatalf("error = %v, want unchanged %v", got, tc.err)
				}
				if fmt.Sprintf("%T", got) == "*apperr.Error" {
					t.Fatalf("unchanged error %T = %v, want no apperr.Error", got, got)
				}
			}
			if tc.wantNoAppErr {
				if code, ok := apperr.CodeOf(got); ok {
					t.Errorf("error %v has apperr code %q, want none", got, code)
				}
			} else {
				code, ok := apperr.CodeOf(got)
				if !ok || code != apperr.AuthError {
					t.Fatalf("code = %q, %v; want auth-error (error %v)", code, ok, got)
				}
				var appErr *apperr.Error
				if !errors.As(got, &appErr) || appErr == nil {
					t.Fatalf("error %T = %v, want *apperr.Error", got, got)
				}
				if gotType := fmt.Sprintf("%T", got); gotType != "*apperr.Error" {
					t.Errorf("error type = %s, want direct *apperr.Error", gotType)
				}
				if appErr.Detail != tc.wantDetail {
					t.Errorf("detail = %q, want %q", appErr.Detail, tc.wantDetail)
				}
				problem := apperr.Problem(got)
				if want := apperr.ProblemTypePrefix + string(apperr.AuthError); problem.Type != want {
					t.Errorf("problem type = %q, want %q", problem.Type, want)
				}
				if problem.Status != apperr.Status(apperr.AuthError) {
					t.Errorf("problem status = %d, want %d", problem.Status, apperr.Status(apperr.AuthError))
				}
				if strings.Contains(problem.Detail, "raw-secret") {
					t.Errorf("problem detail %q contains query secret", problem.Detail)
				}
				if kind, ok := github.KindOf(got); ok != tc.wantRestAuth || (tc.wantRestAuth && kind != github.Auth) {
					t.Errorf("rest kind = %q, %v; want auth %v", kind, ok, tc.wantRestAuth)
				}
			}
			if tc.wantCause != nil && !errors.Is(got, tc.wantCause) {
				t.Errorf("error %v does not preserve cause %v", got, tc.wantCause)
			}
			if tc.wantText != "" && got.Error() != tc.wantText {
				t.Errorf("error = %q, want %q", got.Error(), tc.wantText)
			}
			if strings.Contains(got.Error(), "raw-secret") {
				t.Errorf("error %q contains query secret", got)
			}
			if strings.Contains(got.Error(), "urn:merge-train") {
				t.Errorf("error %q contains a legacy URN", got)
			}
		})
	}
}

func TestBoundaryAuthenticateErrorMapping(t *testing.T) {
	t.Parallel()

	if got := githubAuthenticateError(context.Background(), nil); got != nil {
		t.Fatalf("githubAuthenticateError(nil) = %v, want nil", got)
	}
	cause := errors.New("caller canceled authenticate")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	alreadyMapped := apperr.New(apperr.InvalidArgument, "already mapped")
	cases := []struct {
		name          string
		ctx           context.Context
		err           error
		wantUnchanged bool
		wantCause     error
		wantCode      apperr.Code
		wantDetail    string
		wantRestAuth  bool
	}{
		{
			name:          "caller ended",
			ctx:           ctx,
			err:           fmt.Errorf("caller ended before GitHub login credentials were obtained: %w", cause),
			wantUnchanged: true,
			wantCause:     cause,
			wantCode:      "",
		},
		{
			name:          "already mapped apperr",
			ctx:           context.Background(),
			err:           alreadyMapped,
			wantUnchanged: true,
			wantCode:      apperr.InvalidArgument,
		},
		{
			name:         "auth failure redacts query",
			ctx:          context.Background(),
			err:          &github.Error{Kind: github.Auth, Status: http.StatusUnauthorized, Message: "Bad credentials at /login?access_token=raw-secret"},
			wantCode:     apperr.ExternalUnavailable,
			wantDetail:   "GitHub login problem: Bad credentials at /login",
			wantRestAuth: true,
		},
		{
			name:       "plain failure",
			ctx:        context.Background(),
			err:        errors.New("boom"),
			wantCode:   apperr.ExternalUnavailable,
			wantDetail: "boom",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := githubAuthenticateError(tc.ctx, tc.err)
			if got == nil {
				t.Fatal("githubAuthenticateError returned nil")
			}
			if tc.wantUnchanged {
				if !errors.Is(got, tc.err) {
					t.Fatalf("error = %v, want unchanged %v", got, tc.err)
				}
				if tc.wantCode == "" {
					if code, ok := apperr.CodeOf(got); ok {
						t.Errorf("error %v has apperr code %q, want none", got, code)
					}
				} else if code, ok := apperr.CodeOf(got); !ok || code != tc.wantCode {
					t.Errorf("code = %q, %v; want %q", code, ok, tc.wantCode)
				}
			} else {
				code, ok := apperr.CodeOf(got)
				if !ok || code != tc.wantCode {
					t.Fatalf("code = %q, %v; want %q (error %v)", code, ok, tc.wantCode, got)
				}
				var appErr *apperr.Error
				if !errors.As(got, &appErr) || appErr == nil {
					t.Fatalf("error %T = %v, want *apperr.Error", got, got)
				}
				if gotType := fmt.Sprintf("%T", got); gotType != "*apperr.Error" {
					t.Errorf("error type = %s, want direct *apperr.Error", gotType)
				}
				if appErr.Detail != tc.wantDetail {
					t.Errorf("detail = %q, want %q", appErr.Detail, tc.wantDetail)
				}
				problem := apperr.Problem(got)
				if want := apperr.ProblemTypePrefix + string(tc.wantCode); problem.Type != want {
					t.Errorf("problem type = %q, want %q", problem.Type, want)
				}
				if problem.Status != apperr.Status(tc.wantCode) {
					t.Errorf("problem status = %d, want %d", problem.Status, apperr.Status(tc.wantCode))
				}
				if kind, ok := github.KindOf(got); ok != tc.wantRestAuth || (tc.wantRestAuth && kind != github.Auth) {
					t.Errorf("rest kind = %q, %v; want auth %v", kind, ok, tc.wantRestAuth)
				}
			}
			if tc.wantCause != nil && !errors.Is(got, tc.wantCause) {
				t.Errorf("error %v does not preserve cause %v", got, tc.wantCause)
			}
			if strings.Contains(got.Error(), "raw-secret") {
				t.Errorf("error %q contains query secret", got)
			}
			if strings.Contains(got.Error(), "urn:merge-train") {
				t.Errorf("error %q contains a legacy URN", got)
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
			err:  &github.Error{Kind: github.NotFound, Status: http.StatusNotFound, Message: "Not Found"},
			want: true,
		},
		{
			name: "conflict 409",
			err:  &github.Error{Kind: github.Conflict, Status: http.StatusConflict, Message: "Conflict"},
			want: true,
		},
		{
			name: "conflict 422",
			err:  &github.Error{Kind: github.Conflict, Status: http.StatusUnprocessableEntity, Message: "Validation Failed"},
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
		&github.Error{Kind: github.GitHub, Status: http.StatusBadGateway, Message: "Bad Gateway"},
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
	if kind, ok := github.KindOf(err); !ok || kind != github.GitHub {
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
