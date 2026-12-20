package train

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/problem"
)

func TestErrorCodesArePrefixed(t *testing.T) {
	prefix := problem.ProblemTypePrefix
	if prefix != "urn:merge-train:" {
		t.Fatalf("ProblemTypePrefix = %q", prefix)
	}
	problemTypes := []string{
		newInvalidRequestProblem("bad", nil).Type,
		newNotFoundProblem("", "missing").Type,
		newCursorExpiredProblem(1, 2).Type,
		newInvalidStateProblem("", "state", nil).Type,
		newConflictProblem("", "conflict", nil).Type,
		problemFromGitHub(&github.Error{Kind: github.GitHub}, "", "").Type,
		problemFromGitHub(&github.Error{Kind: github.Auth}, "", "").Type,
		problemFromGitHub(&github.Error{Kind: github.RateLimited}, "", "").Type,
		problemFromGitHub(&github.Error{Kind: github.BranchProtected}, "", "").Type,
	}
	for _, typ := range problemTypes {
		if !strings.HasPrefix(typ, prefix) {
			t.Errorf("problem type %q lacks prefix %q", typ, prefix)
		}
	}
	codes := map[string]struct {
		got  string
		want string
	}{
		"invalid-request":  {newInvalidRequestProblem("bad", nil).Type, "urn:merge-train:invalid-request"},
		"not-found":        {newNotFoundProblem("", "missing").Type, "urn:merge-train:not-found"},
		"cursor-expired":   {newCursorExpiredProblem(1, 2).Type, "urn:merge-train:cursor-expired"},
		"invalid-state":    {newInvalidStateProblem("", "state", nil).Type, "urn:merge-train:invalid-state"},
		"conflict":         {newConflictProblem("", "conflict", nil).Type, "urn:merge-train:conflict"},
		"github-error":     {newProblemError(502, errorCodeGitHubError, "t", "d", nil, nil).Type, "urn:merge-train:github-error"},
		"timeout":          {newProblemError(504, errorCodeTimeout, "t", "d", nil, nil).Type, "urn:merge-train:timeout"},
		"auth-error":       {problemFromGitHub(&github.Error{Kind: github.Auth}, "", "").Type, "urn:merge-train:auth-error"},
		"rate-limited":     {problemFromGitHub(&github.Error{Kind: github.RateLimited}, "", "").Type, "urn:merge-train:rate-limited"},
		"branch-protected": {problemFromGitHub(&github.Error{Kind: github.BranchProtected}, "", "").Type, "urn:merge-train:branch-protected"},
	}
	for code, tc := range codes {
		want := prefix + code
		if tc.got != want || tc.want != want {
			t.Errorf("code %q: got %q, want %q (declared %q)", code, tc.got, want, tc.want)
		}
	}
}

func TestConfigErrorString(t *testing.T) {
	err := newConfigError("train.poll-interval", "90d", "must use Go duration syntax")
	if err.Key != "train.poll-interval" || err.Value != "90d" || err.Detail != "must use Go duration syntax" {
		t.Fatalf("config error fields = %#v", err)
	}
	want := "config-error: train.poll-interval (90d): must use Go duration syntax"
	if got := err.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	var configErr *problem.ConfigError
	if !errors.As(error(err), &configErr) || configErr != err {
		t.Fatal("newConfigError did not return *problem.ConfigError")
	}
}

func TestProblemConstructors(t *testing.T) {
	invalidRequest := newInvalidRequestProblem("bad project", problem.Extensions{"field": "project"})
	if invalidRequest.Status != http.StatusBadRequest || invalidRequest.Type != "urn:merge-train:invalid-request" ||
		invalidRequest.Title != "invalid request" || invalidRequest.Detail != "bad project" ||
		invalidRequest.Headers != nil || !reflect.DeepEqual(invalidRequest.Ext, problem.Extensions{"field": "project"}) {
		t.Errorf("newInvalidRequestProblem = %#v", invalidRequest)
	}

	invalidState := newInvalidStateProblem("", "not running", nil)
	if invalidState.Status != http.StatusConflict || invalidState.Type != "urn:merge-train:invalid-state" ||
		invalidState.Title != "invalid state" || invalidState.Detail != "not running" {
		t.Errorf("newInvalidStateProblem default title = %#v", invalidState)
	}
	customState := newInvalidStateProblem("custom state", "detail", nil)
	if customState.Title != "custom state" {
		t.Errorf("newInvalidStateProblem title = %q", customState.Title)
	}

	conflict := newConflictProblem("", "already submitted", problem.Extensions{"segment_id": 7})
	if conflict.Status != http.StatusConflict || conflict.Type != "urn:merge-train:conflict" ||
		conflict.Title != "conflict" || conflict.Detail != "already submitted" ||
		!reflect.DeepEqual(conflict.Ext, problem.Extensions{"segment_id": 7}) {
		t.Errorf("newConflictProblem = %#v", conflict)
	}
	customConflict := newConflictProblem("branch exists", "detail", nil)
	if customConflict.Title != "branch exists" {
		t.Errorf("newConflictProblem title = %q", customConflict.Title)
	}

	notFound := newNotFoundProblem("", "segment 5 not found")
	if notFound.Status != http.StatusNotFound || notFound.Type != "urn:merge-train:not-found" ||
		notFound.Title != "resource not found" || notFound.Detail != "segment 5 not found" ||
		notFound.Ext != nil || notFound.Headers != nil {
		t.Errorf("newNotFoundProblem = %#v", notFound)
	}
	customNotFound := newNotFoundProblem("segment not found", "detail")
	if customNotFound.Title != "segment not found" {
		t.Errorf("newNotFoundProblem title = %q", customNotFound.Title)
	}
}

func TestLandingUnknownProblems(t *testing.T) {
	landing := landingUnknownProblem(42)
	if landing.Status != http.StatusConflict || landing.Type != "urn:merge-train:invalid-state" ||
		landing.Title != "landing result is unknown" {
		t.Errorf("landingUnknownProblem = %#v", landing)
	}
	if got := landing.Ext["landing_segment_id"]; got != int64(42) {
		t.Errorf("landing_segment_id = %#v, want int64(42)", got)
	}
	wantDetail := "the landing of segment 42 may already have been pushed and its result is not known; the segment was not cancelled. Call train.sync to have the landing checked, then repeat the request. Or call train.pause first, so that it is not pushed again; its result is then known after about 45 seconds."
	if landing.Detail != wantDetail {
		t.Errorf("landingUnknownProblem detail = %q, want %q", landing.Detail, wantDetail)
	}

	urgent := urgentLandingUnknownProblem(43)
	if urgent.Status != http.StatusConflict || urgent.Type != "urn:merge-train:invalid-state" ||
		urgent.Title != "landing result is unknown" {
		t.Errorf("urgentLandingUnknownProblem = %#v", urgent)
	}
	if got := urgent.Ext["landing_segment_id"]; got != int64(43) {
		t.Errorf("urgent landing_segment_id = %#v, want int64(43)", got)
	}
	wantUrgentDetail := "the landing of segment 43 may already have been pushed and its result is not known; the submission was not accepted. Call train.sync to have the landing checked, then repeat the request. To void the segment instead, call train.pause, wait about 45 seconds and call train.sync, cancel the segment, call train.resume, then submit again."
	if urgent.Detail != wantUrgentDetail {
		t.Errorf("urgentLandingUnknownProblem detail = %q, want %q", urgent.Detail, wantUrgentDetail)
	}
}

func TestCursorExpiredProblem(t *testing.T) {
	p := newCursorExpiredProblem(10, 25)
	if p.Status != http.StatusGone || p.Type != "urn:merge-train:cursor-expired" ||
		p.Title != "cursor expired" || p.Detail != "events after the requested cursor have been cleaned up" {
		t.Errorf("newCursorExpiredProblem = %#v", p)
	}
	if !reflect.DeepEqual(p.Ext, problem.Extensions{
		"oldest_supported_cursor": int64(10),
		"latest_cursor":           int64(25),
	}) {
		t.Errorf("newCursorExpiredProblem Ext = %#v", p.Ext)
	}
	if p.Headers != nil {
		t.Errorf("newCursorExpiredProblem Headers = %#v, want nil", p.Headers)
	}
}

func TestProblemFromGitHub(t *testing.T) {
	if p := problemFromGitHub(nil, "nf", "cf"); p != nil {
		t.Fatalf("problemFromGitHub(nil) = %#v, want nil", p)
	}

	t.Run("non-rest error", func(t *testing.T) {
		p := problemFromGitHub(errors.New("boom"), "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:merge-train:github-error", "GitHub request failed", "upstream request failed", nil)
	})

	t.Run("auth default message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.Auth}, "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:merge-train:auth-error", "GitHub authentication failed", "GitHub rejected the credentials", nil)
	})

	t.Run("auth wrapped with message", func(t *testing.T) {
		p := problemFromGitHub(fmt.Errorf("request: %w", &github.Error{Kind: github.Auth, Message: "  bad token  "}), "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:merge-train:auth-error", "GitHub authentication failed", "bad token", nil)
	})

	t.Run("rate limited default message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.RateLimited}, "nf", "cf")
		assertProblem(t, p, http.StatusServiceUnavailable, "urn:merge-train:rate-limited", "GitHub rate limited", "GitHub rate limit exceeded", nil)
	})

	t.Run("rate limited retry after rounding", func(t *testing.T) {
		cases := []struct {
			name string
			wait time.Duration
			want map[string]string
		}{
			{"sub-second rounds up", time.Millisecond, map[string]string{"Retry-After": "1"}},
			{"exact second", 85 * time.Second, map[string]string{"Retry-After": "85"}},
			{"fraction rounds up", 85*time.Second + time.Millisecond, map[string]string{"Retry-After": "86"}},
			{"zero has no header", 0, nil},
			{"negative has no header", -time.Second, nil},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p := problemFromGitHub(&github.Error{Kind: github.RateLimited, Message: "slow down", RetryAfter: tc.wait}, "nf", "cf")
				assertProblem(t, p, http.StatusServiceUnavailable, "urn:merge-train:rate-limited", "GitHub rate limited", "slow down", tc.want)
			})
		}
	})

	t.Run("not found default and custom detail", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.NotFound}, "", "")
		assertProblem(t, p, http.StatusNotFound, "urn:merge-train:not-found", "not found", "GitHub resource not found", nil)
		p = problemFromGitHub(&github.Error{Kind: github.NotFound, Message: "ignored"}, "branch missing", "")
		assertProblem(t, p, http.StatusNotFound, "urn:merge-train:not-found", "not found", "branch missing", nil)
	})

	t.Run("conflict default and custom detail", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.Conflict}, "", "")
		assertProblem(t, p, http.StatusConflict, "urn:merge-train:conflict", "conflict", "GitHub reported a conflict", nil)
		p = problemFromGitHub(&github.Error{Kind: github.Conflict, Message: "ignored"}, "", "head moved")
		assertProblem(t, p, http.StatusConflict, "urn:merge-train:conflict", "conflict", "head moved", nil)
	})

	t.Run("branch protected default message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.BranchProtected}, "nf", "cf")
		assertProblem(t, p, http.StatusConflict, "urn:merge-train:branch-protected", "branch protected", "target branch protection rejected the update", nil)
	})

	t.Run("branch protected message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.BranchProtected, Message: "protected"}, "nf", "cf")
		assertProblem(t, p, http.StatusConflict, "urn:merge-train:branch-protected", "branch protected", "protected", nil)
	})

	t.Run("github default empty message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.GitHub}, "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:merge-train:github-error", "GitHub request failed", "GitHub returned an error", nil)
	})

	t.Run("github message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.GitHub, Message: "upstream 500"}, "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:merge-train:github-error", "GitHub request failed", "upstream 500", nil)
	})

	t.Run("unknown kind falls back to github error", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.Kind("other"), Message: "weird"}, "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:merge-train:github-error", "GitHub request failed", "weird", nil)
	})
}

func assertProblem(t *testing.T, p *problem.Error, status int, typ, title, detail string, headers map[string]string) {
	t.Helper()
	if p == nil {
		t.Fatal("problem is nil")
	}
	if p.Status != status {
		t.Errorf("Status = %d, want %d", p.Status, status)
	}
	if p.Type != typ {
		t.Errorf("Type = %q, want %q", p.Type, typ)
	}
	if p.Title != title {
		t.Errorf("Title = %q, want %q", p.Title, title)
	}
	if p.Detail != detail {
		t.Errorf("Detail = %q, want %q", p.Detail, detail)
	}
	if !reflect.DeepEqual(p.Headers, headers) {
		t.Errorf("Headers = %#v, want %#v", p.Headers, headers)
	}
}
