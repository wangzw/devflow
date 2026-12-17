package apperr_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
}

var errorCodeTable = []codeRow{
	{apperr.InvalidArgument, 400, "urn:devflow:invalid-argument"},
	{apperr.EventNotApplicable, 400, "urn:devflow:event-not-applicable"},
	{apperr.NoSessionKey, 401, "urn:devflow:no-session-key"},
	{apperr.NotRegistered, 401, "urn:devflow:not-registered"},
	{apperr.TakenOver, 409, "urn:devflow:taken-over"},
	{apperr.NameInUse, 409, "urn:devflow:name-in-use"},
	{apperr.AlreadyRegistered, 409, "urn:devflow:already-registered"},
	{apperr.ProjectMismatch, 409, "urn:devflow:project-mismatch"},
	{apperr.UnknownProject, 404, "urn:devflow:unknown-project"},
	{apperr.UnknownSession, 404, "urn:devflow:unknown-session"},
	{apperr.NotRecorded, 404, "urn:devflow:not-recorded"},
	{apperr.NotFound, 404, "urn:devflow:not-found"},
	{apperr.CommitNotFound, 422, "urn:devflow:commit-not-found"},
	{apperr.IssueTaken, 409, "urn:devflow:issue-taken"},
	{apperr.DependencyCycle, 409, "urn:devflow:dependency-cycle"},
	{apperr.AlreadyResolved, 409, "urn:devflow:already-resolved"},
	{apperr.NotDismissible, 409, "urn:devflow:not-dismissible"},
	{apperr.ExternalUnavailable, 502, "urn:devflow:external-unavailable"},
	{apperr.Stopping, 503, "urn:devflow:stopping"},
	{apperr.Internal, 500, "urn:devflow:internal"},
}

// TestErrorCodeTable checks that each of the table's 20 codes has the expected status and problem type.
func TestErrorCodeTable(t *testing.T) {
	t.Parallel()

	if len(errorCodeTable) != 20 {
		t.Fatalf("error code table has %d entries, want 20", len(errorCodeTable))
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
			if p.Cause != nil {
				t.Errorf("Problem.Cause = %v, want nil", p.Cause)
			}
			if got := e.Problem(); got.Type != p.Type || got.Status != p.Status || got.Detail != p.Detail || !errors.Is(got.Cause, p.Cause) {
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

// TestResponsesCoverEveryStatus checks that Responses has one failure response for each status code in the error code table.
func TestResponsesCoverEveryStatus(t *testing.T) {
	t.Parallel()

	responses := apperr.Responses()
	count := make(map[int]int, len(responses))
	var badRequest speedhttp.Response
	for _, response := range responses {
		count[response.Status]++
		if response.Status == http.StatusBadRequest {
			badRequest = response
		}
	}
	wantStatuses := make(map[int]bool)
	for _, row := range errorCodeTable {
		wantStatuses[row.status] = true
	}
	for status := range wantStatuses {
		if count[status] != 1 {
			t.Errorf("Responses has %d entries for status %d, want 1", count[status], status)
		}
	}
	for status, n := range count {
		if !wantStatuses[status] {
			t.Errorf("Responses has status %d outside the table (%d entries)", status, n)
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
