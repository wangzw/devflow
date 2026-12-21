package train

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

func TestErrorCodesArePrefixed(t *testing.T) {
	prefix := apperr.ProblemTypePrefix
	if prefix != "urn:devflow:" {
		t.Fatalf("ProblemTypePrefix = %q", prefix)
	}
	problemTypes := []string{
		apperr.Problem(newInvalidRequestProblem("bad", nil)).Type,
		apperr.Problem(newNotFoundProblem("", "missing")).Type,
		apperr.Problem(newCursorExpiredProblem(1, 2)).Type,
		apperr.Problem(newInvalidStateProblem("", "state", nil)).Type,
		apperr.Problem(newConflictProblem("", "conflict", nil)).Type,
		apperr.Problem(problemFromGitHub(&github.Error{Kind: github.GitHub}, "", "")).Type,
		apperr.Problem(problemFromGitHub(&github.Error{Kind: github.Auth}, "", "")).Type,
		apperr.Problem(problemFromGitHub(&github.Error{Kind: github.RateLimited}, "", "")).Type,
		apperr.Problem(problemFromGitHub(&github.Error{Kind: github.BranchProtected}, "", "")).Type,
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
		"invalid-argument": {apperr.Problem(newInvalidRequestProblem("bad", nil)).Type, "urn:devflow:invalid-argument"},
		"not-found":        {apperr.Problem(newNotFoundProblem("", "missing")).Type, "urn:devflow:not-found"},
		"cursor-expired":   {apperr.Problem(newCursorExpiredProblem(1, 2)).Type, "urn:devflow:cursor-expired"},
		"invalid-state":    {apperr.Problem(newInvalidStateProblem("", "state", nil)).Type, "urn:devflow:invalid-state"},
		"conflict":         {apperr.Problem(newConflictProblem("", "conflict", nil)).Type, "urn:devflow:conflict"},
		"github-error":     {apperr.Problem(newProblemError(apperr.GitHubError, "t", "d", nil, nil)).Type, "urn:devflow:github-error"},
		"timeout":          {apperr.Problem(newProblemError(apperr.Timeout, "t", "d", nil, nil)).Type, "urn:devflow:timeout"},
		"auth-error":       {apperr.Problem(problemFromGitHub(&github.Error{Kind: github.Auth}, "", "")).Type, "urn:devflow:auth-error"},
		"rate-limited":     {apperr.Problem(problemFromGitHub(&github.Error{Kind: github.RateLimited}, "", "")).Type, "urn:devflow:rate-limited"},
		"branch-protected": {apperr.Problem(problemFromGitHub(&github.Error{Kind: github.BranchProtected}, "", "")).Type, "urn:devflow:branch-protected"},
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
	if err.Code != apperr.ConfigError || err.Detail != "must use Go duration syntax" {
		t.Fatalf("config error fields = %#v", err)
	}
	key, value, reason, ok := err.ConfigParts()
	if !ok || key != "train.poll-interval" || value != "90d" || reason != "must use Go duration syntax" {
		t.Fatalf("ConfigParts() = %q, %q, %q, %v", key, value, reason, ok)
	}
	want := "config-error: train.poll-interval (90d): must use Go duration syntax"
	if got := err.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	wire := apperr.Problem(err)
	if wire.Status != http.StatusInternalServerError || wire.Type != "urn:devflow:config-error" ||
		wire.Title != "configuration error" || wire.Detail != "must use Go duration syntax" {
		t.Fatalf("Problem() = %+v", wire)
	}
	var appErr *apperr.Error
	if !errors.As(error(err), &appErr) || appErr != err {
		t.Fatal("newConfigError did not return *apperr.Error")
	}
}

func TestProblemConstructors(t *testing.T) {
	invalidRequest := newInvalidRequestProblem("bad project", apperr.Extensions{"field": "project"})
	if wire := apperr.Problem(invalidRequest); wire.Status != http.StatusBadRequest ||
		wire.Type != "urn:devflow:invalid-argument" || wire.Title != "Bad Request" ||
		wire.Detail != "bad project" {
		t.Errorf("newInvalidRequestProblem = %#v (problem %+v)", invalidRequest, wire)
	}
	if invalidRequest.Code != apperr.InvalidArgument || invalidRequest.Title != "" ||
		invalidRequest.Headers != nil || !reflect.DeepEqual(invalidRequest.Extensions, apperr.Extensions{"field": "project"}) {
		t.Errorf("newInvalidRequestProblem fields = %#v", invalidRequest)
	}

	invalidState := newInvalidStateProblem("", "not running", nil)
	if wire := apperr.Problem(invalidState); wire.Status != http.StatusConflict ||
		wire.Type != "urn:devflow:invalid-state" || wire.Title != "invalid state" ||
		wire.Detail != "not running" {
		t.Errorf("newInvalidStateProblem default title = %#v (problem %+v)", invalidState, wire)
	}
	customState := newInvalidStateProblem("custom state", "detail", nil)
	if wire := apperr.Problem(customState); wire.Title != "custom state" {
		t.Errorf("newInvalidStateProblem title = %q", wire.Title)
	}

	conflict := newConflictProblem("", "already submitted", apperr.Extensions{"segment_id": 7})
	if wire := apperr.Problem(conflict); wire.Status != http.StatusConflict ||
		wire.Type != "urn:devflow:conflict" || wire.Title != "conflict" ||
		wire.Detail != "already submitted" {
		t.Errorf("newConflictProblem = %#v (problem %+v)", conflict, wire)
	}
	if !reflect.DeepEqual(conflict.Extensions, apperr.Extensions{"segment_id": 7}) {
		t.Errorf("newConflictProblem extensions = %#v", conflict.Extensions)
	}
	customConflict := newConflictProblem("branch exists", "detail", nil)
	if wire := apperr.Problem(customConflict); wire.Title != "branch exists" {
		t.Errorf("newConflictProblem title = %q", wire.Title)
	}

	notFound := newNotFoundProblem("", "segment 5 not found")
	if wire := apperr.Problem(notFound); wire.Status != http.StatusNotFound ||
		wire.Type != "urn:devflow:not-found" || wire.Title != "Not Found" ||
		wire.Detail != "segment 5 not found" {
		t.Errorf("newNotFoundProblem = %#v (problem %+v)", notFound, wire)
	}
	if notFound.Extensions != nil || notFound.Headers != nil {
		t.Errorf("newNotFoundProblem metadata = %#v/%#v, want nil", notFound.Extensions, notFound.Headers)
	}
	customNotFound := newNotFoundProblem("segment not found", "detail")
	if wire := apperr.Problem(customNotFound); wire.Title != "segment not found" {
		t.Errorf("newNotFoundProblem title = %q", wire.Title)
	}
}

func TestLandingUnknownProblems(t *testing.T) {
	landing := landingUnknownProblem(42)
	if wire := apperr.Problem(landing); wire.Status != http.StatusConflict ||
		wire.Type != "urn:devflow:invalid-state" || wire.Title != "landing result is unknown" {
		t.Errorf("landingUnknownProblem = %#v (problem %+v)", landing, wire)
	}
	if got := landing.Extensions["landing_segment_id"]; got != int64(42) {
		t.Errorf("landing_segment_id = %#v, want int64(42)", got)
	}
	wantDetail := "the landing of segment 42 may already have been pushed and its result is not known; the segment was not cancelled. Call train.sync to have the landing checked, then repeat the request. Or call train.pause first, so that it is not pushed again; its result is then known after about 45 seconds."
	if landing.Detail != wantDetail {
		t.Errorf("landingUnknownProblem detail = %q, want %q", landing.Detail, wantDetail)
	}

	urgent := urgentLandingUnknownProblem(43)
	if wire := apperr.Problem(urgent); wire.Status != http.StatusConflict ||
		wire.Type != "urn:devflow:invalid-state" || wire.Title != "landing result is unknown" {
		t.Errorf("urgentLandingUnknownProblem = %#v (problem %+v)", urgent, wire)
	}
	if got := urgent.Extensions["landing_segment_id"]; got != int64(43) {
		t.Errorf("urgent landing_segment_id = %#v, want int64(43)", got)
	}
	wantUrgentDetail := "the landing of segment 43 may already have been pushed and its result is not known; the submission was not accepted. Call train.sync to have the landing checked, then repeat the request. To void the segment instead, call train.pause, wait about 45 seconds and call train.sync, cancel the segment, call train.resume, then submit again."
	if urgent.Detail != wantUrgentDetail {
		t.Errorf("urgentLandingUnknownProblem detail = %q, want %q", urgent.Detail, wantUrgentDetail)
	}
}

func TestCursorExpiredProblem(t *testing.T) {
	p := newCursorExpiredProblem(10, 25)
	if wire := apperr.Problem(p); wire.Status != http.StatusGone || wire.Type != "urn:devflow:cursor-expired" ||
		wire.Title != "cursor expired" || wire.Detail != "events after the requested cursor have been cleaned up" {
		t.Errorf("newCursorExpiredProblem = %#v (problem %+v)", p, wire)
	}
	if !reflect.DeepEqual(p.Extensions, apperr.Extensions{
		"oldest_supported_cursor": int64(10),
		"latest_cursor":           int64(25),
	}) {
		t.Errorf("newCursorExpiredProblem Extensions = %#v", p.Extensions)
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
		assertProblem(t, p, http.StatusBadGateway, "urn:devflow:github-error", "GitHub request failed", "upstream request failed", nil)
	})

	t.Run("auth default message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.Auth}, "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:devflow:auth-error", "GitHub authentication failed", "GitHub rejected the credentials", nil)
	})

	t.Run("auth wrapped with message", func(t *testing.T) {
		p := problemFromGitHub(fmt.Errorf("request: %w", &github.Error{Kind: github.Auth, Message: "  bad token  "}), "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:devflow:auth-error", "GitHub authentication failed", "bad token", nil)
	})

	t.Run("rate limited default message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.RateLimited}, "nf", "cf")
		assertProblem(t, p, http.StatusServiceUnavailable, "urn:devflow:rate-limited", "GitHub rate limited", "GitHub rate limit exceeded", nil)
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
				assertProblem(t, p, http.StatusServiceUnavailable, "urn:devflow:rate-limited", "GitHub rate limited", "slow down", tc.want)
			})
		}
	})

	t.Run("not found default and custom detail", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.NotFound}, "", "")
		assertProblem(t, p, http.StatusNotFound, "urn:devflow:not-found", "Not Found", "GitHub resource not found", nil)
		p = problemFromGitHub(&github.Error{Kind: github.NotFound, Message: "ignored"}, "branch missing", "")
		assertProblem(t, p, http.StatusNotFound, "urn:devflow:not-found", "Not Found", "branch missing", nil)
	})

	t.Run("conflict default and custom detail", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.Conflict}, "", "")
		assertProblem(t, p, http.StatusConflict, "urn:devflow:conflict", "conflict", "GitHub reported a conflict", nil)
		p = problemFromGitHub(&github.Error{Kind: github.Conflict, Message: "ignored"}, "", "head moved")
		assertProblem(t, p, http.StatusConflict, "urn:devflow:conflict", "conflict", "head moved", nil)
	})

	t.Run("branch protected default message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.BranchProtected}, "nf", "cf")
		assertProblem(t, p, http.StatusConflict, "urn:devflow:branch-protected", "branch protected", "target branch protection rejected the update", nil)
	})

	t.Run("branch protected message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.BranchProtected, Message: "protected"}, "nf", "cf")
		assertProblem(t, p, http.StatusConflict, "urn:devflow:branch-protected", "branch protected", "protected", nil)
	})

	t.Run("github default empty message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.GitHub}, "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:devflow:github-error", "GitHub request failed", "GitHub returned an error", nil)
	})

	t.Run("github message", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.GitHub, Message: "upstream 500"}, "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:devflow:github-error", "GitHub request failed", "upstream 500", nil)
	})

	t.Run("unknown kind falls back to github error", func(t *testing.T) {
		p := problemFromGitHub(&github.Error{Kind: github.Kind("other"), Message: "weird"}, "nf", "cf")
		assertProblem(t, p, http.StatusBadGateway, "urn:devflow:github-error", "GitHub request failed", "weird", nil)
	})
}

func assertProblem(t *testing.T, p *apperr.Error, status int, typ, title, detail string, headers map[string]string) {
	t.Helper()
	if p == nil {
		t.Fatal("problem is nil")
	}
	wire := apperr.Problem(p)
	if wire.Status != status {
		t.Errorf("Status = %d, want %d", wire.Status, status)
	}
	if wire.Type != typ {
		t.Errorf("Type = %q, want %q", wire.Type, typ)
	}
	if wire.Title != title {
		t.Errorf("Title = %q, want %q", wire.Title, title)
	}
	if wire.Detail != detail {
		t.Errorf("Detail = %q, want %q", wire.Detail, detail)
	}
	if !reflect.DeepEqual(p.Headers, headers) {
		t.Errorf("Headers = %#v, want %#v", p.Headers, headers)
	}
}
