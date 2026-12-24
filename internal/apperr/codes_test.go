package apperr_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
)

type codeRow struct {
	code        apperr.Code
	status      int
	problemType string
	title       string
}

var errorCodeTable = []codeRow{
	{apperr.InvalidArgument, 400, "urn:devflow:invalid-argument", "Bad Request"},
	{apperr.EventNotApplicable, 400, "urn:devflow:event-not-applicable", "Bad Request"},
	{apperr.NoSessionKey, 401, "urn:devflow:no-session-key", "Unauthorized"},
	{apperr.NotRegistered, 401, "urn:devflow:not-registered", "Unauthorized"},
	{apperr.TakenOver, 410, "urn:devflow:taken-over", "Gone"},
	{apperr.NameInUse, 409, "urn:devflow:name-in-use", "Conflict"},
	{apperr.AlreadyRegistered, 409, "urn:devflow:already-registered", "Conflict"},
	{apperr.ProjectMismatch, 409, "urn:devflow:project-mismatch", "Conflict"},
	{apperr.UnknownProject, 404, "urn:devflow:unknown-project", "Not Found"},
	{apperr.UnknownSession, 404, "urn:devflow:unknown-session", "Not Found"},
	{apperr.NotRecorded, 404, "urn:devflow:not-recorded", "Not Found"},
	{apperr.NotFound, 404, "urn:devflow:not-found", "Not Found"},
	{apperr.CommitNotFound, 422, "urn:devflow:commit-not-found", "Unprocessable Entity"},
	{apperr.IssueTaken, 409, "urn:devflow:issue-taken", "Conflict"},
	{apperr.DependencyCycle, 409, "urn:devflow:dependency-cycle", "Conflict"},
	{apperr.AlreadyResolved, 409, "urn:devflow:already-resolved", "Conflict"},
	{apperr.NotDismissible, 409, "urn:devflow:not-dismissible", "Conflict"},
	{apperr.ExternalUnavailable, 502, "urn:devflow:external-unavailable", "Bad Gateway"},
	{apperr.Stopping, 503, "urn:devflow:stopping", "Service Unavailable"},
	{apperr.Internal, 500, "urn:devflow:internal", "Internal Server Error"},
	{apperr.CursorExpired, 410, "urn:devflow:cursor-expired", "cursor expired"},
	{apperr.InvalidState, 409, "urn:devflow:invalid-state", "invalid state"},
	{apperr.Conflict, 409, "urn:devflow:conflict", "conflict"},
	{apperr.GitHubError, 502, "urn:devflow:github-error", "GitHub request failed"},
	{apperr.Timeout, 504, "urn:devflow:timeout", "timeout"},
	{apperr.AuthError, 502, "urn:devflow:auth-error", "GitHub authentication failed"},
	{apperr.RateLimited, 503, "urn:devflow:rate-limited", "GitHub rate limited"},
	{apperr.BranchProtected, 409, "urn:devflow:branch-protected", "branch protected"},
	{apperr.ConfigError, 500, "urn:devflow:config-error", "configuration error"},
}

// TestErrorCodeTable checks that each of the table's 29 codes has the expected status, problem type and default title.
func TestErrorCodeTable(t *testing.T) {
	t.Parallel()

	if len(errorCodeTable) != 29 {
		t.Fatalf("error code table has %d entries, want 29", len(errorCodeTable))
	}
	for _, row := range errorCodeTable {
		row := row
		t.Run(string(row.code), func(t *testing.T) {
			t.Parallel()

			e := apperr.New(row.code, "description %s", row.code)
			if got := apperr.Status(row.code); got != row.status {
				t.Errorf("Status(%q) = %d, want %d", row.code, got, row.status)
			}
			if got := e.StatusCode(); got != row.status {
				t.Errorf("StatusCode() = %d, want %d", got, row.status)
			}
			wantDetail := "description " + string(row.code)
			p := apperr.Problem(e)
			if p.Type != row.problemType {
				t.Errorf("Problem.Type = %q, want %q", p.Type, row.problemType)
			}
			if p.Status != row.status {
				t.Errorf("Problem.Status = %d, want %d", p.Status, row.status)
			}
			if p.Detail != wantDetail {
				t.Errorf("Problem.Detail = %q, want %q", p.Detail, wantDetail)
			}
			if p.Title != row.title {
				t.Errorf("Problem.Title = %q, want %q", p.Title, row.title)
			}
			if p.Cause != nil {
				t.Errorf("Problem.Cause = %v, want nil", p.Cause)
			}
			if got := e.Problem(); got.Type != p.Type || got.Status != p.Status || got.Title != p.Title || got.Detail != p.Detail || !errors.Is(got.Cause, p.Cause) {
				t.Errorf("e.Problem() = %+v, want %+v", got, p)
			}
		})
	}
}

// TestStatusUnknownCode checks that codes outside the table have status 500 and are answered as internal.
func TestStatusUnknownCode(t *testing.T) {
	t.Parallel()

	for _, code := range []apperr.Code{"", "not-in-the-table"} {
		if got := apperr.Status(code); got != http.StatusInternalServerError {
			t.Errorf("Status(%q) = %d, want 500", code, got)
		}
		e := apperr.New(code, "description")
		if got := e.StatusCode(); got != http.StatusInternalServerError {
			t.Errorf("StatusCode() = %d, want 500", got)
		}
		p := apperr.Problem(e)
		if p.Type != "urn:devflow:internal" || p.Status != http.StatusInternalServerError || p.Detail != "description" {
			t.Errorf("Problem(%q) = %+v, want 500 urn:devflow:internal", code, p)
		}
		if got := e.Problem(); got.Type != p.Type || got.Status != p.Status || got.Detail != p.Detail {
			t.Errorf("e.Problem() = %+v, want %+v", got, p)
		}
	}

	meta := &apperr.Error{
		Code:       "not-in-the-table",
		Detail:     "",
		Extensions: apperr.Extensions{"next_base": "abc"},
		Headers:    map[string]string{"Retry-After": "2"},
	}
	mp := apperr.Problem(meta)
	if mp.Type != "urn:devflow:internal" || mp.Status != http.StatusInternalServerError || mp.Title != "Internal Server Error" ||
		mp.Detail != "Internal service error; the ledger was not changed" {
		t.Errorf("Problem(unknown with metadata) = %+v, want 500 urn:devflow:internal with fixed detail", mp)
	}
	if mp.Cause != meta { //nolint:errorlint // Problem() uses e as the metadata carrier when extensions or headers exist.
		t.Errorf("Problem(unknown with metadata).Cause = %v, want the *apperr.Error itself", mp.Cause)
	}
}

// TestUnknownCodeLogsAndAnswersInternal checks that Handler and Fail log an error with an unknown code at Error and answer 500 urn:devflow:internal.
func TestUnknownCodeLogsAndAnswersInternal(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		code   apperr.Code
		detail string
	}{
		{name: "empty", code: apperr.Code(""), detail: "missing code"},
		{name: "unknown", code: apperr.Code("not-in-the-table"), detail: "code outside the table"},
	}
	for _, tc := range cases {
		for _, target := range []string{"Handler", "Fail"} {
			t.Run(tc.name+"/"+target, func(t *testing.T) {
				returned := apperr.New(tc.code, "%s", tc.detail)
				var rec *httptest.ResponseRecorder
				var entries []logEntry
				if target == "Handler" {
					rec, entries = serveHandlerOperation(t, returned, false)
				} else {
					var afterCalled bool
					rec, entries, afterCalled = serveFail(t, returned, false)
					if afterCalled {
						t.Error("later handler still ran after Fail")
					}
				}
				if rec.Code != http.StatusInternalServerError {
					t.Fatalf("status code = %d, want 500; body %s", rec.Code, rec.Body.String())
				}
				body := decodeProblem(t, rec)
				if body.Type != "urn:devflow:internal" || body.Status != http.StatusInternalServerError || body.Detail != tc.detail {
					t.Errorf("response = %+v, want 500 urn:devflow:internal detail %q", body, tc.detail)
				}
				if len(entries) != 1 {
					t.Fatalf("got %d log entries, want 1: %+v", len(entries), entries)
				}
				if entries[0].Level != "ERROR" {
					t.Errorf("log level = %q, want ERROR", entries[0].Level)
				}
				if !strings.Contains(entries[0].Error, tc.detail) {
					t.Errorf("log error = %q, missing %q", entries[0].Error, tc.detail)
				}
				if tc.code != "" && !strings.Contains(entries[0].Error, string(tc.code)) {
					t.Errorf("log error = %q, missing error code %q", entries[0].Error, tc.code)
				}
			})
		}
	}
}

// TestResponsesCoverEveryStatus checks that Responses keeps its nine legacy status entries and declares urn:devflow:invalid-argument for 400.
func TestResponsesCoverEveryStatus(t *testing.T) {
	t.Parallel()

	responses := apperr.Responses()
	wantEntries := []struct {
		status      int
		description string
		problemType string
	}{
		{http.StatusBadRequest, "Invalid request parameters or format", "urn:devflow:invalid-argument"},
		{http.StatusUnauthorized, "Missing session identifier or unregistered identifier", ""},
		{http.StatusNotFound, "The requested object does not exist", ""},
		{http.StatusConflict, "The request conflicts with the current state", ""},
		{http.StatusGone, "The identifier was taken over by another session, or the cursor has expired", ""},
		{http.StatusUnprocessableEntity, "Commit does not exist", ""},
		{http.StatusInternalServerError, "Internal service error", ""},
		{http.StatusBadGateway, "External system unavailable", ""},
		{http.StatusServiceUnavailable, "The service is stopping", ""},
	}
	if len(responses) != len(wantEntries) {
		t.Fatalf("Responses has %d entries, want %d", len(responses), len(wantEntries))
	}
	for i, want := range wantEntries {
		got := responses[i]
		if got.Status != want.status {
			t.Errorf("Responses[%d].Status = %d, want %d", i, got.Status, want.status)
		}
		if got.Description != want.description {
			t.Errorf("Responses[%d].Description = %q, want %q", i, got.Description, want.description)
		}
		if got.ProblemType != want.problemType {
			t.Errorf("Responses[%d].ProblemType = %q, want %q", i, got.ProblemType, want.problemType)
		}
	}
	count := make(map[int]int, len(responses))
	var badRequest speedhttp.Response
	for _, response := range responses {
		count[response.Status]++
		if response.Status == http.StatusBadRequest {
			badRequest = response
		}
	}
	wantStatuses := map[int]bool{
		http.StatusBadRequest:          true,
		http.StatusUnauthorized:        true,
		http.StatusNotFound:            true,
		http.StatusConflict:            true,
		http.StatusGone:                true,
		http.StatusUnprocessableEntity: true,
		http.StatusInternalServerError: true,
		http.StatusBadGateway:          true,
		http.StatusServiceUnavailable:  true,
	}
	for _, row := range errorCodeTable {
		if wantStatuses[row.status] {
			continue
		}
		if _, known := count[row.status]; known {
			t.Errorf("Responses declares legacy-excluded status %d from code %q", row.status, row.code)
		}
	}
	for status := range wantStatuses {
		if count[status] != 1 {
			t.Errorf("Responses has %d entries for status %d, want 1", count[status], status)
		}
	}
	for status, n := range count {
		if !wantStatuses[status] {
			t.Errorf("Responses has status %d outside the legacy set (%d entries)", status, n)
		}
		if n != 1 {
			t.Errorf("Responses repeats status %d %d times, want 1", status, n)
		}
	}
	if badRequest.Status == 0 {
		t.Fatal("Responses has no 400 response")
	}
	if badRequest.ProblemType != "urn:devflow:invalid-argument" {
		t.Errorf("400 response ProblemType = %q, want urn:devflow:invalid-argument", badRequest.ProblemType)
	}
}

type jsonInput struct {
	Name string `json:"name"`
}

// TestSpeedRejectsInvalidJSON checks that a request speed itself rejects for invalid JSON carries the invalid-argument code.
func TestSpeedRejectsInvalidJSON(t *testing.T) {
	t.Parallel()

	op := speedhttp.NewOperation[jsonInput, testOutput](
		"apperr.json", http.MethodPost, "/test", "test", "test",
		&speedhttp.RequestBody{MediaType: "application/json", Required: true},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: http.StatusOK, Description: "ok"}),
		speedhttp.Public(),
	)
	called := false
	router := gin.New()
	router.POST("/test", op.Handle(apperr.Handler(func(context.Context, jsonInput) (testOutput, error) {
		called = true
		return testOutput{OK: true}, nil
	})))

	req := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader("{"))
	req.Header.Set("Content-Type", "application/json")
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	req = req.WithContext(log.WithLogger(req.Context(), logger))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if called {
		t.Fatal("handler was called for an invalid request body")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	body := decodeProblem(t, rec)
	if body.Type != "urn:devflow:invalid-argument" {
		t.Errorf("type = %q, want urn:devflow:invalid-argument", body.Type)
	}
	if body.Status != http.StatusBadRequest {
		t.Errorf("problem status = %d, want 400", body.Status)
	}
}

// TestFromType checks extracting the code from a problem type and that unknown prefixes or codes return false.
func TestFromType(t *testing.T) {
	t.Parallel()

	for _, row := range errorCodeTable {
		row := row
		t.Run("known/"+string(row.code), func(t *testing.T) {
			t.Parallel()

			code, ok := apperr.FromType(row.problemType)
			if !ok || code != row.code {
				t.Errorf("FromType(%q) = (%q, %v), want (%q, true)", row.problemType, code, ok, row.code)
			}
		})
	}
	cases := []string{
		"",
		"not-found",
		"urn:devflow:",
		"urn:devflow:no-such-code",
		"urn:devflow:NotFound",
		"urn:devflow:not-found/extra",
		"urn:speed:not-found",
		"urn:devflow:not-found:extra",
	}
	for _, input := range cases {
		input := input
		t.Run("unknown/"+input, func(t *testing.T) {
			t.Parallel()

			code, ok := apperr.FromType(input)
			if ok || code != "" {
				t.Errorf("FromType(%q) = (%q, %v), want (\"\", false)", input, code, ok)
			}
		})
	}
}

// TestInNamespace checks that InNamespace accepts only the urn:devflow: prefix regardless of the code part.
func TestInNamespace(t *testing.T) {
	t.Parallel()

	for _, input := range []string{
		"urn:devflow:not-found",
		"urn:devflow:",
		"urn:devflow:no-such-code",
	} {
		if !apperr.InNamespace(input) {
			t.Errorf("InNamespace(%q) = false, want true", input)
		}
	}
	for _, input := range []string{
		"",
		"not-found",
		"urn:other:not-found",
		"urn:speed:not-found",
		"urn:devflow",
	} {
		if apperr.InNamespace(input) {
			t.Errorf("InNamespace(%q) = true, want false", input)
		}
	}
}

// TestProblemTitleAndMetadataFields checks explicit titles and extension/header metadata without an *apperr.Error cause.
func TestProblemTitleAndMetadataFields(t *testing.T) {
	t.Parallel()

	cause := errors.New("secret cause")
	ext := apperr.Extensions{"next_base": "abc", "latest_cursor": 42}
	headers := map[string]string{"Retry-After": "5"}
	e := &apperr.Error{
		Code:       apperr.Conflict,
		Detail:     "head moved",
		Cause:      cause,
		Title:      "custom conflict",
		Extensions: ext,
		Headers:    headers,
	}
	p := apperr.Problem(e)
	if p.Type != "urn:devflow:conflict" || p.Status != http.StatusConflict || p.Title != "custom conflict" ||
		p.Detail != "head moved" {
		t.Errorf("Problem(e) = %+v, want conflict with custom title and detail", p)
	}
	if p.Cause != e { //nolint:errorlint // Problem() uses e as the metadata carrier when extensions or headers exist.
		t.Errorf("Problem(e).Cause = %v, want the *apperr.Error itself", p.Cause)
	}
	if !errors.Is(p.Cause, cause) {
		t.Errorf("errors.Is(Problem(e).Cause, cause) = false, want true")
	}
	if got := apperr.ExtensionsOf(p); !reflect.DeepEqual(got, ext) {
		t.Errorf("ExtensionsOf() = %v, want %v", got, ext)
	}
	if got := apperr.Headers(p); !reflect.DeepEqual(got, headers) {
		t.Errorf("Headers() = %v, want %v", got, headers)
	}

	wrapped := fmt.Errorf("outer: %w", e)
	pwrapped := apperr.Problem(wrapped)
	if pwrapped.Title != "custom conflict" || !reflect.DeepEqual(apperr.ExtensionsOf(pwrapped), ext) ||
		!reflect.DeepEqual(apperr.Headers(pwrapped), headers) {
		t.Errorf("Problem(wrapped) = %+v extensions=%v headers=%v, want metadata of e",
			pwrapped, apperr.ExtensionsOf(pwrapped), apperr.Headers(pwrapped))
	}
	if !errors.Is(pwrapped.Cause, cause) {
		t.Errorf("errors.Is(Problem(wrapped).Cause, cause) = false, want true")
	}

	titleOnly := &apperr.Error{Code: apperr.InvalidState, Title: "target is not paused", Detail: "target is not paused"}
	ptitle := apperr.Problem(titleOnly)
	if ptitle.Title != "target is not paused" || ptitle.Type != "urn:devflow:invalid-state" || ptitle.Cause != nil {
		t.Errorf("Problem(titleOnly) = %+v, want custom title with nil Cause", ptitle)
	}
	if got := apperr.Problem(apperr.New(apperr.Conflict, "state changed")); got.Title != "conflict" {
		t.Errorf("Problem(conflict).Title = %q, want conflict", got.Title)
	}
}

// TestResponderRendersAppErrorMetadata checks the HTTP responder writes title, extensions and headers of an *apperr.Error directly.
func TestResponderRendersAppErrorMetadata(t *testing.T) {
	t.Parallel()

	e := &apperr.Error{
		Code:       apperr.RateLimited,
		Detail:     "slow down",
		Title:      "rate limit occurrence",
		Extensions: apperr.Extensions{"latest_cursor": 7, "allowed_targets": []string{"main"}},
		Headers:    map[string]string{"Retry-After": "3"},
	}
	recorder := httptest.NewRecorder()
	apperr.Responder{}.RespondError(recorder, httptest.NewRequest(http.MethodGet, "/test", nil), apperr.Problem(e))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", got)
	}
	if got := recorder.Header().Get("Retry-After"); got != "3" {
		t.Errorf("Retry-After = %q, want 3", got)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body %s", err, recorder.Body.String())
	}
	want := map[string]any{
		"type":            "urn:devflow:rate-limited",
		"title":           "rate limit occurrence",
		"status":          float64(http.StatusServiceUnavailable),
		"detail":          "slow down",
		"latest_cursor":   float64(7),
		"allowed_targets": []any{"main"},
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %v, want %v", body, want)
	}
}
