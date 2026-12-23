package observe

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/train"
)

var finalCatalogCodes = map[apperr.Code]bool{
	apperr.InvalidArgument:        true,
	apperr.EventNotApplicable:     true,
	apperr.NoSessionKey:           true,
	apperr.NotRegistered:          true,
	apperr.TakenOver:              true,
	apperr.NameInUse:              true,
	apperr.AlreadyRegistered:      true,
	apperr.ProjectMismatch:        true,
	apperr.UnknownProject:         true,
	apperr.UnknownSession:         true,
	apperr.NotRecorded:            true,
	apperr.NotFound:               true,
	apperr.CommitNotFound:         true,
	apperr.IssueTaken:             true,
	apperr.DependencyCycle:        true,
	apperr.AlreadyResolved:        true,
	apperr.NotDismissible:         true,
	apperr.ExternalUnavailable:    true,
	apperr.Stopping:               true,
	apperr.Internal:               true,
	apperr.InvalidState:           true,
	apperr.Conflict:               true,
	apperr.GitHubError:            true,
	apperr.AuthError:              true,
	apperr.RateLimited:            true,
	apperr.BranchProtected:        true,
	apperr.ConfigError:            true,
	apperr.Code("cursor-expired"): true,
	apperr.Code("timeout"):        true,
}

func assertObserveError(t *testing.T, err *apperr.Error, wantCode apperr.Code, wantStatus int) speedhttp.Problem {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want *apperr.Error with code %q", wantCode)
	}
	if err.Code != wantCode {
		t.Errorf("code = %q, want %q (detail %q)", err.Code, wantCode, err.Detail)
	}
	if !finalCatalogCodes[err.Code] {
		t.Errorf("code %q is not in the final catalog", err.Code)
	}
	if len(err.Extensions) != 0 || len(err.Headers) != 0 {
		t.Errorf("extensions/headers = %v/%v, want none", err.Extensions, err.Headers)
	}
	problem := apperr.Problem(err)
	if problem.Status != wantStatus {
		t.Errorf("status = %d, want %d", problem.Status, wantStatus)
	}
	if !strings.HasPrefix(problem.Type, apperr.ProblemTypePrefix) {
		t.Errorf("problem type = %q, want urn:devflow prefix", problem.Type)
	}
	if wantType := apperr.ProblemTypePrefix + string(wantCode); problem.Type != wantType {
		t.Errorf("problem type = %q, want %q", problem.Type, wantType)
	}
	if got := err.StatusCode(); got != wantStatus {
		t.Errorf("StatusCode() = %d, want %d", got, wantStatus)
	}
	return problem
}

type statusErrorStub struct {
	status int
	text   string
}

func (e statusErrorStub) Error() string   { return e.text }
func (e statusErrorStub) StatusCode() int { return e.status }

type legacyProblemStub struct {
	status      int
	problemType string
	title       string
	detail      string
	errText     string
}

func (e legacyProblemStub) Error() string {
	if e.errText != "" {
		return e.errText
	}
	if e.detail != "" {
		return e.detail
	}
	return e.title
}

func (e legacyProblemStub) StatusCode() int { return e.status }

func (e legacyProblemStub) Problem() speedhttp.Problem {
	return speedhttp.Problem{
		Type:   e.problemType,
		Title:  e.title,
		Status: e.status,
		Detail: e.detail,
	}
}

type configErrorTextStub struct {
	text string
}

func (e configErrorTextStub) Error() string { return e.text }

// TestObserveAcceptNegotiation checks accepted media types, versions and
// quality values, and the apperr invalid-argument refusal for unsupported versions.
func TestObserveAcceptNegotiation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		accept    string
		wantError bool
	}{
		{name: "absent", accept: ""},
		{name: "whitespace", accept: "   "},
		{name: "vendor media type without version", accept: observeAcceptMediaType},
		{name: "version 1", accept: observeAcceptMediaType + "; version=1"},
		{name: "version 1 without spaces", accept: observeAcceptMediaType + ";version=1"},
		{name: "quoted version 1", accept: observeAcceptMediaType + `; version="1"`},
		{name: "version 1 with quality", accept: observeAcceptMediaType + "; version=1; q=0.9"},
		{name: "unsupported vendor q zero ignored", accept: observeAcceptMediaType + "; version=2; q=0"},
		{name: "unsupported vendor q zero decimal ignored", accept: observeAcceptMediaType + "; version=2; q=0.000"},
		{name: "supported vendor q zero ignored", accept: observeAcceptMediaType + "; version=1; q=0, application/json"},
		{name: "uppercase media type", accept: "APPLICATION/VND.DEVFLOW.OBSERVE+JSON; VERSION=1"},
		{name: "unrelated application json", accept: "application/json"},
		{name: "unrelated plain text", accept: "text/plain"},
		{name: "unrelated wildcard", accept: "*/*"},
		{name: "unrelated vendor with version 2", accept: "application/vnd.other+json; version=2"},
		{name: "json first then supported vendor", accept: "application/json, " + observeAcceptMediaType + "; version=1"},
		{name: "unsupported vendor then supported vendor", accept: observeAcceptMediaType + "; version=2, " + observeAcceptMediaType + "; version=1"},
		{name: "supported vendor then unsupported vendor", accept: observeAcceptMediaType + "; version=1, " + observeAcceptMediaType + "; version=2"},
		{name: "supported q zero then unsupported active", accept: observeAcceptMediaType + "; version=1; q=0, " + observeAcceptMediaType + "; version=2", wantError: true},
		{name: "version 2", accept: observeAcceptMediaType + "; version=2", wantError: true},
		{name: "version 0", accept: observeAcceptMediaType + "; version=0", wantError: true},
		{name: "version 1.0", accept: observeAcceptMediaType + "; version=1.0", wantError: true},
		{name: "non-numeric version", accept: observeAcceptMediaType + "; version=latest", wantError: true},
		{name: "malformed version parameter", accept: observeAcceptMediaType + "; version", wantError: true},
		{name: "unterminated quoted version", accept: observeAcceptMediaType + `; version="2`, wantError: true},
		{name: "unsupported vendor then unrelated wildcard", accept: observeAcceptMediaType + "; version=2, */*", wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := negotiateObserveAccept(tc.accept)
			if !tc.wantError {
				if err != nil {
					t.Fatalf("negotiateObserveAccept(%q) = %v, want nil", tc.accept, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("negotiateObserveAccept(%q) = nil, want invalid argument", tc.accept)
			}
			problem := assertObserveError(t, err, apperr.InvalidArgument, 400)
			if err.Detail != "unsupported observe API version" {
				t.Errorf("detail = %q, want unsupported observe API version", err.Detail)
			}
			if problem.Status == 406 {
				t.Error("status = 406, want 400")
			}
		})
	}
}

// TestObserveAppErrShapesAndDevflowURNPrefix checks every error helper returns
// an apperr.Error whose problem type uses the devflow URN and catalog code.
func TestObserveAppErrShapesAndDevflowURNPrefix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		err      *apperr.Error
		wantCode apperr.Code
		status   int
	}{
		{name: "invalid argument", err: errInvalidArgument("project is required"), wantCode: apperr.InvalidArgument, status: 400},
		{name: "unknown project", err: errUnknownProject("project not found"), wantCode: apperr.UnknownProject, status: 404},
		{name: "not found", err: errNotFound("target main not found"), wantCode: apperr.NotFound, status: 404},
		{name: "external unavailable", err: errExternalUnavailable("train unavailable"), wantCode: apperr.ExternalUnavailable, status: 502},
		{name: "stopping", err: errStopping("train is stopping"), wantCode: apperr.Stopping, status: 503},
		{name: "internal", err: errInternal(errors.New("Authorization: Bearer abc.def token=secret")), wantCode: apperr.Internal, status: 500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			problem := assertObserveError(t, tc.err, tc.wantCode, tc.status)
			if problem.Title == "" {
				t.Error("problem title is empty")
			}
			for _, secret := range []string{"abc.def", "token=secret"} {
				if strings.Contains(tc.err.Detail, secret) || strings.Contains(problem.Detail, secret) || strings.Contains(tc.err.Error(), secret) {
					t.Errorf("error %q or problem %+v leaked %q", tc.err.Error(), problem, secret)
				}
			}
		})
	}
}

// TestObserveErrorMappingFromStatusAndAppErr checks apperr reuse, status-code
// fallback, context cancellation, and internal error redaction.
func TestObserveErrorMappingFromStatusAndAppErr(t *testing.T) {
	t.Parallel()

	appErrCases := []struct {
		code       apperr.Code
		status     int
		detail     string
		wantDetail string
	}{
		{apperr.InvalidArgument, 400, "project must be owner/repo", ""},
		{apperr.EventNotApplicable, 400, "event does not apply", ""},
		{apperr.NoSessionKey, 401, "session key required", ""},
		{apperr.NotRegistered, 401, "identifier not registered", ""},
		{apperr.TakenOver, 409, "name taken over", ""},
		{apperr.NameInUse, 409, "name already in use", ""},
		{apperr.AlreadyRegistered, 409, "identifier already registered", ""},
		{apperr.ProjectMismatch, 409, "project mismatch", ""},
		{apperr.UnknownProject, 404, "project not found", ""},
		{apperr.UnknownSession, 404, "session not found", ""},
		{apperr.NotRecorded, 404, "issue not recorded", ""},
		{apperr.NotFound, 404, "target not found", ""},
		{apperr.CommitNotFound, 422, "commit not found", ""},
		{apperr.IssueTaken, 409, "issue already taken", ""},
		{apperr.DependencyCycle, 409, "dependency cycle", ""},
		{apperr.AlreadyResolved, 409, "pending item already resolved", ""},
		{apperr.NotDismissible, 409, "anomaly not dismissible", ""},
		{apperr.ExternalUnavailable, 502, "dependency unavailable", ""},
		{apperr.Stopping, 503, "train is stopping", ""},
		{apperr.Internal, 500, "internal failure", ""},
		{apperr.CursorExpired, 410, "cursor expired token=abc", "cursor expired token=[redacted]"},
		{apperr.InvalidState, 409, "invalid state", ""},
		{apperr.Conflict, 409, "head moved", ""},
		{apperr.GitHubError, 502, "github request failed", ""},
		{apperr.Timeout, 504, "sync timed out Authorization: Bearer abc", "sync timed out Authorization=[redacted]"},
		{apperr.AuthError, 502, "github authentication failed", ""},
		{apperr.RateLimited, 503, "github rate limited", ""},
		{apperr.BranchProtected, 409, "branch protected", ""},
		{apperr.ConfigError, 500, "configuration error", ""},
	}
	for _, tc := range appErrCases {
		t.Run("apperr/"+string(tc.code), func(t *testing.T) {
			if !finalCatalogCodes[tc.code] {
				t.Fatalf("code %q is missing from finalCatalogCodes", tc.code)
			}
			if got := apperr.Status(tc.code); got != tc.status {
				t.Errorf("catalog status = %d, want %d", got, tc.status)
			}
			wantDetail := tc.wantDetail
			if wantDetail == "" {
				wantDetail = tc.detail
			}
			in := apperr.New(tc.code, "%s", tc.detail)
			for _, err := range []error{in, fmt.Errorf("wrapped: %w", in)} {
				mapped := mapObserveError(err)
				problem := assertObserveError(t, mapped, tc.code, tc.status)
				if mapped.Detail != wantDetail {
					t.Errorf("detail = %q, want %q", mapped.Detail, wantDetail)
				}
				if problem.Detail != wantDetail {
					t.Errorf("problem detail = %q, want %q", problem.Detail, wantDetail)
				}
			}
		})
	}

	t.Run("apperr unknown code becomes internal", func(t *testing.T) {
		in := apperr.New(apperr.Code("outside-the-catalog"), "secret token=abc")
		mapped := mapObserveError(in)
		problem := assertObserveError(t, mapped, apperr.Internal, 500)
		for _, text := range []string{mapped.Detail, mapped.Error(), problem.Detail} {
			if strings.Contains(text, "outside-the-catalog") || strings.Contains(text, "token=abc") {
				t.Errorf("mapped internal output %q leaks old code or secret", text)
			}
		}
	})

	secretText := "upstream failed Authorization: Bearer abc.def token=xyz https://alice:pw@example.test/p?x=1"
	statusCases := []struct {
		status   int
		wantCode apperr.Code
	}{
		{400, apperr.InvalidArgument},
		{404, apperr.NotFound},
		{409, apperr.InvalidState},
		{410, apperr.InvalidArgument},
		{502, apperr.ExternalUnavailable},
		{503, apperr.Stopping},
		{504, apperr.ExternalUnavailable},
		{500, apperr.Internal},
		{422, apperr.Internal},
	}
	for _, tc := range statusCases {
		t.Run(fmt.Sprintf("status/%d", tc.status), func(t *testing.T) {
			mapped := mapObserveError(statusErrorStub{status: tc.status, text: secretText})
			problem := assertObserveError(t, mapped, tc.wantCode, apperr.Status(tc.wantCode))
			if tc.wantCode == apperr.Internal {
				if mapped.Detail != "" {
					t.Errorf("internal detail = %q, want empty", mapped.Detail)
				}
			} else if mapped.Detail == "" {
				t.Errorf("detail is empty, want sanitized cause")
			}
			for _, secret := range []string{"abc.def", "token=xyz", "alice", "pw@", "?x=1"} {
				if strings.Contains(mapped.Detail, secret) || strings.Contains(problem.Detail, secret) || strings.Contains(mapped.Error(), secret) {
					t.Errorf("mapped output leaked %q: detail %q problem %+v", secret, mapped.Detail, problem)
				}
			}
		})
	}

	t.Run("context canceled and deadline", func(t *testing.T) {
		cases := []error{
			context.Canceled,
			fmt.Errorf("wrapper: %w", context.Canceled),
			context.DeadlineExceeded,
			fmt.Errorf("wrapper: %w", context.DeadlineExceeded),
		}
		for _, err := range cases {
			mapped := mapObserveError(err)
			problem := assertObserveError(t, mapped, apperr.ExternalUnavailable, 502)
			if mapped.Detail == "" || problem.Detail == "" {
				t.Errorf("mapped context error detail is empty: %+v", mapped)
			}
		}
	})

	t.Run("resolve maps not found to unknown project", func(t *testing.T) {
		mapped := mapResolveError(statusErrorStub{status: 404, text: "project not found"})
		assertObserveError(t, mapped, apperr.UnknownProject, 404)
		mapped = mapResolveError(apperr.New(apperr.NotFound, "missing project"))
		assertObserveError(t, mapped, apperr.UnknownProject, 404)
		mapped = mapResolveError(statusErrorStub{status: 502, text: "downstream down"})
		assertObserveError(t, mapped, apperr.ExternalUnavailable, 502)
	})

	t.Run("read error preserves not found", func(t *testing.T) {
		mapped := mapReadError(statusErrorStub{status: 404, text: "target not found"})
		assertObserveError(t, mapped, apperr.NotFound, 404)
	})
}

// TestObserveEventsPreserveCursorExpiredAndTimeout checks the train reader keeps
// cursor-expired and timeout statuses, codes and sanitized details.
func TestObserveEventsPreserveCursorExpiredAndTimeout(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		err        *apperr.Error
		wantCode   apperr.Code
		wantStatus int
		wantDetail string
	}{
		{
			name:       "cursor expired",
			err:        apperr.New(apperr.CursorExpired, "cursor expired token=abc"),
			wantCode:   apperr.CursorExpired,
			wantStatus: 410,
			wantDetail: "cursor expired token=[redacted]",
		},
		{
			name:       "timeout",
			err:        apperr.New(apperr.Timeout, "sync timed out Authorization: Bearer abc"),
			wantCode:   apperr.Timeout,
			wantStatus: 504,
			wantDetail: "sync timed out Authorization=[redacted]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := &fakeTrainServiceOps{eventsErr: tc.err}
			reader := newTestTrainReader(&fakeManagerService{}, ops)
			_, err := reader.ReadEvents(context.Background(), "acme/app", train.EventsQuery{Target: "main"})
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr == nil {
				t.Fatalf("error = %T %v, want *apperr.Error", err, err)
			}
			assertObserveError(t, appErr, tc.wantCode, tc.wantStatus)
			if appErr.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", appErr.Detail, tc.wantDetail)
			}
		})
	}
}

// TestObserveErrorMappingLegacyCodesToFinalCatalog checks downstream legacy
// problem codes and details are mapped at the observe boundary.
func TestObserveErrorMappingLegacyCodesToFinalCatalog(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		err        error
		wantCode   apperr.Code
		wantStatus int
		wantDetail string
		forbidden  []string
	}{
		{
			name: "dependency unavailable 503",
			err: legacyProblemStub{
				status:      503,
				problemType: observeTestProblemPrefix + "dependency-unavailable",
				detail:      "upstream unavailable",
			},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: 502,
			wantDetail: "upstream unavailable",
			forbidden:  []string{"dependency-unavailable", observeTestProblemPrefix},
		},
		{
			name: "dependency unavailable 502",
			err: legacyProblemStub{
				status:      502,
				problemType: observeTestProblemPrefix + "dependency-unavailable",
				detail:      "upstream unavailable",
			},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: 502,
			wantDetail: "upstream unavailable",
		},
		{
			name: "invalid request",
			err: legacyProblemStub{
				status:      400,
				problemType: observeTestProblemPrefix + "invalid-request",
				title:       "invalid request",
				detail:      "target is not allowed",
			},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantDetail: "target is not allowed",
			forbidden:  []string{"invalid-request", observeTestProblemPrefix},
		},
		{
			name: "not found",
			err: legacyProblemStub{
				status:      404,
				problemType: observeTestProblemPrefix + "not-found",
				title:       "target not found",
				detail:      "target not found",
			},
			wantCode:   apperr.NotFound,
			wantStatus: 404,
			wantDetail: "target not found",
			forbidden:  []string{observeTestProblemPrefix},
		},
		{
			name: "stopping",
			err: legacyProblemStub{
				status:      503,
				problemType: observeTestProblemPrefix + "stopping",
				detail:      "service is stopping",
			},
			wantCode:   apperr.Stopping,
			wantStatus: 503,
			wantDetail: "service is stopping",
		},
		{
			name: "manager stopping detail",
			err: legacyProblemStub{
				status:      500,
				problemType: "",
				title:       "Internal Server Error",
				detail:      "train is stopping",
			},
			wantCode:   apperr.Stopping,
			wantStatus: 503,
			wantDetail: "train is stopping",
		},
		{
			name: "config error legacy type",
			err: legacyProblemStub{
				status:      500,
				problemType: observeTestProblemPrefix + "config-error",
				title:       "configuration error",
				detail:      "bad observe config",
			},
			wantCode:   apperr.ConfigError,
			wantStatus: 500,
			wantDetail: "bad observe config",
			forbidden:  []string{observeTestProblemPrefix},
		},
		{
			name: "config error text without methods",
			err: configErrorTextStub{
				text: "config-error: observe.page-size (0): must be positive",
			},
			wantCode:   apperr.ConfigError,
			wantStatus: 500,
			wantDetail: "config-error: observe.page-size (0): must be positive",
		},
		{
			name: "invalid state",
			err: legacyProblemStub{
				status:      409,
				problemType: observeTestProblemPrefix + "invalid-state",
				detail:      "state conflict",
			},
			wantCode:   apperr.InvalidState,
			wantStatus: 409,
			wantDetail: "state conflict",
		},
		{
			name: "conflict",
			err: legacyProblemStub{
				status:      409,
				problemType: observeTestProblemPrefix + "conflict",
				detail:      "head moved",
			},
			wantCode:   apperr.Conflict,
			wantStatus: 409,
			wantDetail: "head moved",
		},
		{
			name: "cursor expired",
			err: legacyProblemStub{
				status:      410,
				problemType: observeTestProblemPrefix + "cursor-expired",
				detail:      "cursor expired",
			},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantDetail: "cursor expired",
			forbidden:  []string{"cursor-expired", observeTestProblemPrefix},
		},
		{
			name: "timeout",
			err: legacyProblemStub{
				status:      504,
				problemType: observeTestProblemPrefix + "timeout",
				detail:      "request timed out",
			},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: 502,
			wantDetail: "request timed out",
			forbidden:  []string{"timeout", observeTestProblemPrefix},
		},
		{
			name: "legacy type hidden in error text",
			err: legacyProblemStub{
				status:      503,
				problemType: observeTestProblemPrefix + "dependency-unavailable",
				detail:      "dispatch failed token=abc",
				errText:     observeTestProblemPrefix + "dependency-unavailable token=abc",
			},
			wantCode:   apperr.ExternalUnavailable,
			wantStatus: 502,
			wantDetail: "dispatch failed token=[redacted]",
			forbidden:  []string{"dependency-unavailable", observeTestProblemPrefix, "token=abc"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mapped := mapObserveError(tc.err)
			problem := assertObserveError(t, mapped, tc.wantCode, tc.wantStatus)
			if tc.wantDetail != "" && mapped.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", mapped.Detail, tc.wantDetail)
			}
			if problem.Detail != mapped.Detail {
				t.Errorf("problem detail = %q, want %q", problem.Detail, mapped.Detail)
			}
			for _, forbidden := range tc.forbidden {
				for _, text := range []string{mapped.Detail, mapped.Error(), problem.Type, problem.Title, problem.Detail} {
					if strings.Contains(text, forbidden) {
						t.Errorf("output %q contains forbidden %q", text, forbidden)
					}
				}
			}
		})
	}

	t.Run("resolve unknown project legacy not found", func(t *testing.T) {
		mapped := mapResolveError(legacyProblemStub{
			status:      404,
			problemType: observeTestProblemPrefix + "not-found",
			title:       "project not found",
			detail:      "project acme/missing not registered",
		})
		problem := assertObserveError(t, mapped, apperr.UnknownProject, 404)
		if problem.Detail != "project acme/missing not registered" {
			t.Errorf("detail = %q", problem.Detail)
		}
	})
}

// TestObserveHeaderHelpersAndETagMatching checks success header values and
// weak ETag comparison.
func TestObserveHeaderHelpersAndETagMatching(t *testing.T) {
	t.Parallel()

	common := observeHeaderValues("", nil)
	if len(common) != 2 {
		t.Fatalf("common headers = %+v, want 2", common)
	}
	if common[0].Name != observeHeaderSchema || common[0].Value != "devflow.observe/v1" {
		t.Errorf("schema header = %+v", common[0])
	}
	if common[1].Name != observeHeaderCacheControl || common[1].Value != "no-store" {
		t.Errorf("cache-control header = %+v", common[1])
	}

	cursor := int64(42)
	all := observeHeaderValues(`W/"abc"`, &cursor)
	if len(all) != 4 {
		t.Fatalf("full headers = %+v, want 4", all)
	}
	if all[2].Name != "ETag" || all[2].Value != `W/"abc"` {
		t.Errorf("etag header = %+v", all[2])
	}
	if all[3].Name != observeHeaderCursor || all[3].Value != "42" {
		t.Errorf("cursor header = %+v", all[3])
	}
	if reply := withObserveSuccessHeaders(speedhttp.JSONReply(200, map[string]int{})); reply == nil {
		t.Error("withObserveSuccessHeaders returned nil")
	}
	if reply := withObserveCursor(speedhttp.JSONReply(200, map[string]int{}), 1); reply == nil {
		t.Error("withObserveCursor returned nil")
	}
	if reply := withObserveETag(speedhttp.JSONReply(200, map[string]int{}), `W/"x"`); reply == nil {
		t.Error("withObserveETag returned nil")
	}
	if reply := withObserveTrainHeaders(speedhttp.JSONReply(200, map[string]int{}), `W/"x"`, 1); reply == nil {
		t.Error("withObserveTrainHeaders returned nil")
	}

	etag := `"main-1842-1000"`
	weak := "W/" + etag
	cases := []struct {
		name        string
		ifNoneMatch string
		want        bool
	}{
		{name: "empty", ifNoneMatch: "", want: false},
		{name: "exact", ifNoneMatch: etag, want: true},
		{name: "weak", ifNoneMatch: weak, want: true},
		{name: "lowercase weak", ifNoneMatch: "w/" + etag, want: true},
		{name: "list", ifNoneMatch: `"other", ` + weak, want: true},
		{name: "wildcard", ifNoneMatch: "*", want: true},
		{name: "mismatch", ifNoneMatch: `"other-1-2"`, want: false},
		{name: "prefix is not equal", ifNoneMatch: `"main-1842"`, want: false},
		{name: "malformed list", ifNoneMatch: `"unterminated`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := etagMatches(tc.ifNoneMatch, etag); got != tc.want {
				t.Errorf("etagMatches(%q, %q) = %v, want %v", tc.ifNoneMatch, etag, got, tc.want)
			}
		})
	}
	for _, pair := range [][2]string{{etag, weak}, {weak, etag}, {weak, weak}} {
		if !etagMatches(pair[0], pair[1]) {
			t.Errorf("etagMatches(%q, %q) = false, want true", pair[0], pair[1])
		}
	}
	commaETag := `"a,b-1-1000"`
	if !etagMatches(commaETag, commaETag) || !etagMatches(`"first", `+commaETag, commaETag) {
		t.Error("etagMatches with comma inside quoted tag failed")
	}
}

// TestObserveTrainViewETagIgnoresOnlySegmentAge checks that the train view
// ETag is weak, ignores segment age and changes when another field changes.
func TestObserveTrainViewETagIgnoresOnlySegmentAge(t *testing.T) {
	t.Parallel()

	observedAt := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	base := TrainView{
		Schema:     trainViewSchema,
		Target:     "main",
		Cursor:     7,
		ObservedAt: observedAt,
		Head:       "head",
		NextBase:   "base",
		Phase:      "running",
		Segments: []SegmentView{{
			ID:         1,
			Position:   1,
			State:      "passed",
			Phase:      "ready",
			AcceptedAt: observedAt.Add(-time.Minute),
			AgeSeconds: 60,
			Blocker:    BlockerView{Reason: "none"},
		}},
		Resources: []ResourceView{},
	}
	etag := trainViewETag(base)
	if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) || len(etag) != len(`W/"`)+64+1 {
		t.Fatalf("trainViewETag = %q, want weak sha256 ETag", etag)
	}
	older := base
	older.Segments = []SegmentView{base.Segments[0]}
	older.Segments[0].AgeSeconds = 5
	if got := trainViewETag(older); got != etag {
		t.Errorf("trainViewETag after age change = %q, want %q", got, etag)
	}
	changed := base
	changed.Head = "other"
	if got := trainViewETag(changed); got == etag {
		t.Errorf("trainViewETag after head change = %q, want different from %q", got, etag)
	}
	changed = base
	changed.Segments = []SegmentView{base.Segments[0]}
	changed.Segments[0].Position = 2
	if got := trainViewETag(changed); got == etag {
		t.Errorf("trainViewETag after segment change = %q, want different from %q", got, etag)
	}
}

// TestObserveCauseTextRedactsCredentials checks cause sanitization.
func TestObserveCauseTextRedactsCredentials(t *testing.T) {
	t.Parallel()

	if got := causeText(nil); got != "" {
		t.Errorf("causeText(nil) = %q, want empty", got)
	}
	plain := errors.New("dial tcp 127.0.0.1:1: connection refused")
	if got := causeText(plain); got != plain.Error() {
		t.Errorf("causeText(plain) = %q, want %q", got, plain.Error())
	}
	cases := []struct {
		name      string
		text      string
		want      string
		forbidden []string
	}{
		{
			name:      "query string removed",
			text:      "dispatch https://example.test/api?cursor=9&token=abc failed",
			want:      "dispatch https://example.test/api failed",
			forbidden: []string{"?", "cursor=9", "token=abc"},
		},
		{
			name:      "url userinfo removed",
			text:      "request https://alice:secret@example.test/path?x=1 failed",
			want:      "request https://example.test/path failed",
			forbidden: []string{"alice", "secret", "x=1"},
		},
		{
			name:      "credentials redacted",
			text:      "upstream Authorization: Bearer abc.def token=xyz password=hunter2 failed",
			want:      "upstream Authorization=[redacted] token=[redacted] password=[redacted] failed",
			forbidden: []string{"abc.def", "xyz", "hunter2"},
		},
		{
			name:      "basic auth redacted",
			text:      "upstream Authorization: Basic dXNlcjpwYXNz failed",
			want:      "upstream Authorization=[redacted] failed",
			forbidden: []string{"dXNlcjpwYXNz"},
		},
		{
			name:      "whitespace collapsed",
			text:      "line1\n\tline2  \r\nline3",
			want:      "line1 line2 line3",
			forbidden: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := causeText(errors.New(tc.text))
			if got != tc.want {
				t.Errorf("causeText() = %q, want %q", got, tc.want)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(got, secret) {
					t.Errorf("causeText() = %q, still contains %q", got, secret)
				}
			}
		})
	}
}

// TestObserveParseCursorWaitSinceAndDecodeTarget checks query parsing and target decoding.
func TestObserveParseCursorWaitSinceAndDecodeTarget(t *testing.T) {
	t.Parallel()

	emptyCursor, emptyProvided, emptyErr := parseCursor("", 9)
	if emptyErr != nil || emptyProvided || emptyCursor != 9 {
		t.Errorf("parseCursor empty = (%d, %v, %v), want (9, false, nil)", emptyCursor, emptyProvided, emptyErr)
	}
	for _, raw := range []string{"0", "5", "9"} {
		want := int64(0)
		switch raw {
		case "5":
			want = 5
		case "9":
			want = 9
		}
		got, gotProvided, parseErr := parseCursor(raw, 9)
		if parseErr != nil || !gotProvided || got != want {
			t.Errorf("parseCursor(%q) = (%d, %v, %v), want (%d, true, nil)", raw, got, gotProvided, parseErr, want)
		}
	}
	for _, raw := range []string{"-1", "abc", "10", "1.5", "999999999999999999999"} {
		_, gotProvided, parseErr := parseCursor(raw, 9)
		if !gotProvided {
			t.Errorf("parseCursor(%q) provided = false, want true", raw)
		}
		requireObserveAppErr(t, parseErr, apperr.InvalidArgument)
	}

	for _, raw := range []string{"", "0"} {
		wait, waitErr := parseWait(raw)
		if waitErr != nil || wait != 0 {
			t.Errorf("parseWait(%q) = (%d, %v), want (0, nil)", raw, wait, waitErr)
		}
	}
	if wait, waitErr := parseWait("30"); waitErr != nil || wait != 30 {
		t.Errorf("parseWait(30) = (%d, %v), want (30, nil)", wait, waitErr)
	}
	if wait, waitErr := parseWait("1"); waitErr != nil || wait != 1 {
		t.Errorf("parseWait(1) = (%d, %v), want (1, nil)", wait, waitErr)
	}
	for _, raw := range []string{"-1", "31", "abc", "1.5"} {
		_, waitErr := parseWait(raw)
		requireObserveAppErr(t, waitErr, apperr.InvalidArgument)
	}

	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	window := 24 * time.Hour
	since, sinceErr := resolveSince("", now, window)
	if sinceErr != nil || !since.Equal(now.Add(-window)) {
		t.Errorf("resolveSince empty = (%v, %v), want %v", since, sinceErr, now.Add(-window))
	}
	for _, raw := range []string{
		now.Add(-time.Hour).Format(time.RFC3339Nano),
		now.Add(-reportMaxSinceAge).Format(time.RFC3339Nano),
		now.Format(time.RFC3339Nano),
		now.Add(-time.Hour).In(time.FixedZone("X", 3600)).Format(time.RFC3339Nano),
	} {
		got, resolveErr := resolveSince(raw, now, window)
		if resolveErr != nil {
			t.Errorf("resolveSince(%q) error = %v", raw, resolveErr)
			continue
		}
		want, _ := time.Parse(time.RFC3339Nano, raw)
		if !got.Equal(want) {
			t.Errorf("resolveSince(%q) = %v, want %v", raw, got, want)
		}
	}
	for _, raw := range []string{
		now.Add(-reportMaxSinceAge - time.Second).Format(time.RFC3339Nano),
		now.Add(time.Second).Format(time.RFC3339Nano),
		"not-a-time",
		"2026-03-04",
	} {
		_, resolveErr := resolveSince(raw, now, window)
		requireObserveAppErr(t, resolveErr, apperr.InvalidArgument)
	}

	if got := decodeTargetPath("feature~foo"); got != "feature/foo" {
		t.Errorf("decodeTargetPath = %q, want feature/foo", got)
	}
	if got := decodeTargetPath("main"); got != "main" {
		t.Errorf("decodeTargetPath = %q, want main", got)
	}
	if got := decodeTargetPath("a~~b"); got != "a//b" {
		t.Errorf("decodeTargetPath = %q, want a//b", got)
	}
}
