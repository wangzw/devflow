package apperr_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
)

// TestMain puts gin in test mode before any test builds an engine.
func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

type testInput struct{}

type testOutput struct {
	OK bool `json:"ok"`
}

type problemBody struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) problemBody {
	t.Helper()

	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", ct)
	}
	var body problemBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v; body %s", err, rec.Body.String())
	}
	return body
}

type logEntry struct {
	Level     string `json:"level"`
	Msg       string `json:"msg"`
	Error     string `json:"error"`
	Stack     string `json:"stack"`
	Operation string `json:"operation"`
	Status    int    `json:"status"`
}

func decodeLogs(t *testing.T, data []byte) []logEntry {
	t.Helper()

	var entries []logEntry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var entry logEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line is not JSON: %v; line %q", err, line)
		}
		entries = append(entries, entry)
	}
	return entries
}

func newTestLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func withTestLogger(ctx context.Context, logger *slog.Logger, canceled bool) context.Context {
	ctx = log.WithLogger(ctx, logger)
	if canceled {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	return ctx
}

func serveHandlerOperation(t *testing.T, returned error, canceled bool) (*httptest.ResponseRecorder, []logEntry) {
	t.Helper()

	return serveHandler(t, func(context.Context, testInput) (testOutput, error) {
		return testOutput{}, returned
	}, canceled)
}

func serveHandler(t *testing.T, fn func(context.Context, testInput) (testOutput, error), canceled bool) (*httptest.ResponseRecorder, []logEntry) {
	t.Helper()

	op := speedhttp.NewOperation[testInput, testOutput](
		"apperr.test", http.MethodGet, "/test", "test", "test",
		nil,
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: http.StatusOK, Description: "ok"}),
		speedhttp.Public(),
	)
	dispatcher, capture := startGradedAssembly(t, func(endpoint speedhttp.Endpoint) {
		endpoint.Route(http.MethodGet, "/test", op.Handle(apperr.Handler(fn)))
	})

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	if canceled {
		req = req.WithContext(canceledContext())
	}
	rec := httptest.NewRecorder()
	if err := dispatcher.Dispatch(t.Context(), "test", rec, req); err != nil {
		t.Fatalf("dispatching the request: %v", err)
	}
	return rec, failureRecords(t, capture)
}

const ginModeChildEnv = "DEVFLOW_GIN_MODE_CHILD"

// TestGinMode checks that a test running alone, with GIN_MODE unset, builds a gin engine without gin's debug-mode warning.
func TestGinMode(t *testing.T) {
	if os.Getenv(ginModeChildEnv) == "1" {
		serveFail(t, apperr.New(apperr.NotFound, "item does not exist"), false)
		return
	}
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "GIN_MODE=") || strings.HasPrefix(entry, ginModeChildEnv+"=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, ginModeChildEnv+"=1")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("child test timed out:\n%s", out)
	}
	if err != nil {
		t.Fatalf("child test failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("child test did not run %s:\n%s", t.Name(), out)
	}
	if strings.Contains(string(out), "[GIN-debug]") {
		t.Fatalf("gin printed a debug-mode warning:\n%s", out)
	}
}

func serveFail(t *testing.T, returned error, canceled bool) (*httptest.ResponseRecorder, []logEntry, bool) {
	t.Helper()

	var buf bytes.Buffer
	logger := newTestLogger(&buf)
	afterCalled := false
	router := gin.New()
	router.GET("/fail",
		func(c *gin.Context) {
			apperr.Fail(c, returned)
		},
		func(c *gin.Context) {
			afterCalled = true
			c.Status(http.StatusOK)
		},
	)

	req := httptest.NewRequest(http.MethodGet, "/fail", nil)
	req = req.WithContext(withTestLogger(req.Context(), logger, canceled))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec, decodeLogs(t, buf.Bytes()), afterCalled
}

// TestErrorAndWrap checks New, Wrap, Error, Unwrap and the cause chain.
func TestErrorAndWrap(t *testing.T) {
	t.Parallel()

	cause := errors.New("underlying cause")
	e := apperr.Wrap(apperr.NotFound, cause, "item %d is not present", 7)
	if e.Code != apperr.NotFound {
		t.Errorf("Code = %q, want %q", e.Code, apperr.NotFound)
	}
	if e.Detail != "item 7 is not present" {
		t.Errorf("Detail = %q, want item 7 is not present", e.Detail)
	}
	if !errors.Is(e.Cause, cause) {
		t.Errorf("Cause = %v, want %v", e.Cause, cause)
	}
	if !errors.Is(e.Unwrap(), cause) {
		t.Errorf("Unwrap() = %v, want %v", e.Unwrap(), cause)
	}
	if !errors.Is(e, cause) {
		t.Error("errors.Is(e, cause) = false, want true")
	}
	text := e.Error()
	for _, want := range []string{"not-found", "item 7 is not present", "underlying cause"} {
		if !strings.Contains(text, want) {
			t.Errorf("Error() = %q, missing %q", text, want)
		}
	}

	plain := apperr.New(apperr.InvalidArgument, "parameter %s is invalid", "name")
	if plain.Detail != "parameter name is invalid" {
		t.Errorf("Detail = %q, want parameter name is invalid", plain.Detail)
	}
	if plain.Cause != nil || plain.Unwrap() != nil {
		t.Errorf("error returned by New has a cause: Cause=%v Unwrap=%v", plain.Cause, plain.Unwrap())
	}
	if !strings.Contains(plain.Error(), "invalid-argument") || !strings.Contains(plain.Error(), "parameter name is invalid") {
		t.Errorf("Error() = %q, missing error code or Detail", plain.Error())
	}
}

// TestCodeOf checks extracting the code through errors.As from direct, fmt-wrapped and errors.Join-wrapped errors.
func TestCodeOf(t *testing.T) {
	t.Parallel()

	e := apperr.Wrap(apperr.NotFound, errors.New("underlying cause"), "item does not exist")
	cases := []struct {
		name string
		err  error
		want apperr.Code
		ok   bool
	}{
		{"direct", e, apperr.NotFound, true},
		{"wrapped with fmt.Errorf", fmt.Errorf("query failed: %w", e), apperr.NotFound, true},
		{"wrapped with errors.Join", errors.Join(errors.New("another"), e), apperr.NotFound, true},
		{"ordinary error", errors.New("ordinary"), "", false},
		{"wrapped ordinary error", fmt.Errorf("outer: %w", errors.New("ordinary")), "", false},
		{"nil", nil, "", false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			code, ok := apperr.CodeOf(tc.err)
			if ok != tc.ok || code != tc.want {
				t.Errorf("CodeOf(%v) = (%q, %v), want (%q, %v)", tc.err, code, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestProblemDocument checks the problem document's Type, Status, Detail and Cause.
func TestProblemDocument(t *testing.T) {
	t.Parallel()

	cause := errors.New("secret cause")
	e := apperr.Wrap(apperr.InvalidArgument, cause, "invalid parameter")
	p := apperr.Problem(e)
	if p.Type != "urn:devflow:invalid-argument" || p.Status != http.StatusBadRequest || p.Detail != "invalid parameter" {
		t.Errorf("Problem(e) = %+v", p)
	}
	if !errors.Is(p.Cause, cause) {
		t.Errorf("Problem.Cause = %v, want %v", p.Cause, cause)
	}

	wrapped := fmt.Errorf("outer: %w", e)
	p = apperr.Problem(wrapped)
	if p.Type != "urn:devflow:invalid-argument" || p.Status != http.StatusBadRequest || p.Detail != "invalid parameter" || !errors.Is(p.Cause, cause) {
		t.Errorf("Problem(wrapped) = %+v, want the contents of e", p)
	}

	ordinary := errors.New("ordinary error")
	p = apperr.Problem(ordinary)
	if p.Type != "urn:devflow:internal" || p.Status != http.StatusInternalServerError || p.Detail != "Internal service error; the ledger was not changed" {
		t.Errorf("Problem(ordinary) = %+v", p)
	}
	if !errors.Is(p.Cause, ordinary) {
		t.Errorf("Problem(ordinary).Cause = %v, want %v", p.Cause, ordinary)
	}

	p = apperr.Problem(apperr.New(apperr.Internal, ""))
	if p.Detail != "Internal service error; the ledger was not changed" {
		t.Errorf("internal empty Detail = %q, want the fixed text", p.Detail)
	}
	p = apperr.Problem(apperr.New(apperr.Internal, "custom detail"))
	if p.Detail != "custom detail" {
		t.Errorf("internal own Detail = %q, want custom detail", p.Detail)
	}
	p = apperr.Problem(apperr.Wrap(apperr.Internal, cause, ""))
	if p.Detail != "Internal service error; the ledger was not changed" || !errors.Is(p.Cause, cause) {
		t.Errorf("internal Wrap = %+v, want the fixed text with the cause preserved", p)
	}
}

// TestHandlerResponses checks that a typed operation wrapped by Handler answers the three error kinds correctly and keeps causes in the log only.
func TestHandlerResponses(t *testing.T) {
	t.Parallel()

	causeDirect := errors.New("underlying cause secret")
	causeWrapped := errors.New("decision already exists secret")
	causeTakenOver := errors.New("name claimed by another session secret")
	causePlain := errors.New("database connection lost secret")
	cases := []struct {
		name        string
		returned    error
		wantStatus  int
		wantType    string
		wantDetail  string
		secret      string
		wantLevel   string
		wantLogText string
	}{
		{
			name:        "Error",
			returned:    apperr.Wrap(apperr.NotFound, causeDirect, "item %d does not exist", 42),
			wantStatus:  http.StatusNotFound,
			wantType:    "urn:devflow:not-found",
			wantDetail:  "item 42 does not exist",
			secret:      causeDirect.Error(),
			wantLevel:   "WARN",
			wantLogText: causeDirect.Error(),
		},
		{
			name:        "wrapped Error",
			returned:    fmt.Errorf("read item: %w", apperr.Wrap(apperr.AlreadyResolved, causeWrapped, "pending item %d already has a result", 9)),
			wantStatus:  http.StatusConflict,
			wantType:    "urn:devflow:already-resolved",
			wantDetail:  "pending item 9 already has a result",
			secret:      causeWrapped.Error(),
			wantLevel:   "WARN",
			wantLogText: causeWrapped.Error(),
		},
		{
			name:        "TakenOver",
			returned:    apperr.Wrap(apperr.TakenOver, causeTakenOver, "name was registered by another session"),
			wantStatus:  http.StatusGone,
			wantType:    "urn:devflow:taken-over",
			wantDetail:  "name was registered by another session",
			secret:      causeTakenOver.Error(),
			wantLevel:   "WARN",
			wantLogText: causeTakenOver.Error(),
		},
		{
			name:        "ordinary error",
			returned:    causePlain,
			wantStatus:  http.StatusInternalServerError,
			wantType:    "urn:devflow:internal",
			wantDetail:  "Internal service error; the ledger was not changed",
			secret:      causePlain.Error(),
			wantLevel:   "ERROR",
			wantLogText: causePlain.Error(),
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec, entries := serveHandlerOperation(t, tc.returned, false)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status code = %d, want %d; body %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			body := decodeProblem(t, rec)
			if body.Type != tc.wantType {
				t.Errorf("type = %q, want %q", body.Type, tc.wantType)
			}
			if body.Status != tc.wantStatus {
				t.Errorf("problem status = %d, want %d", body.Status, tc.wantStatus)
			}
			if body.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", body.Detail, tc.wantDetail)
			}
			if strings.Contains(rec.Body.String(), tc.secret) {
				t.Errorf("response body includes the cause %q: %s", tc.secret, rec.Body.String())
			}
			if len(entries) != 1 {
				t.Fatalf("got %d log entries, want 1: %+v", len(entries), entries)
			}
			if entries[0].Level != tc.wantLevel {
				t.Errorf("log level = %q, want %q", entries[0].Level, tc.wantLevel)
			}
			if !strings.Contains(entries[0].Error, tc.wantLogText) {
				t.Errorf("log error = %q, missing cause %q", entries[0].Error, tc.wantLogText)
			}
		})
	}
}

// TestHandlerPassesThroughSuccess checks that Handler leaves a successful response unchanged and writes no log.
func TestHandlerPassesThroughSuccess(t *testing.T) {
	t.Parallel()

	rec, entries := serveHandlerOperation(t, nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if len(entries) != 0 {
		t.Errorf("got %d log entries on success, want 0", len(entries))
	}
}

// TestFailWritesResponseAndStopsChain checks that Fail writes the problem document and stops later handlers.
func TestFailWritesResponseAndStopsChain(t *testing.T) {
	t.Parallel()

	rec, entries, afterCalled := serveFail(t, apperr.New(apperr.NotFound, "item %d does not exist", 42), false)
	if afterCalled {
		t.Error("later handler still ran after Fail")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status code = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
	body := decodeProblem(t, rec)
	if body.Type != "urn:devflow:not-found" || body.Status != http.StatusNotFound || body.Detail != "item 42 does not exist" {
		t.Errorf("response = %+v", body)
	}
	if len(entries) != 0 {
		t.Errorf("other error codes without a cause wrote %d log entries, want 0: %+v", len(entries), entries)
	}
}

// TestLoggingRules checks the log level and write count of Handler and Fail for each error kind.
func TestLoggingRules(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		err         func() error
		canceled    bool
		wantLog     bool
		wantLevel   string
		wantLogText string
	}{
		{
			name:        "ctx canceled and error is context.Canceled",
			err:         func() error { return context.Canceled },
			canceled:    true,
			wantLog:     true,
			wantLevel:   "DEBUG",
			wantLogText: "context canceled",
		},
		{
			name:        "ctx canceled and error wraps context.Canceled",
			err:         func() error { return fmt.Errorf("waiting for response: %w", context.Canceled) },
			canceled:    true,
			wantLog:     true,
			wantLevel:   "DEBUG",
			wantLogText: "context canceled",
		},
		{
			name:        "ctx not canceled and error is context.Canceled",
			err:         func() error { return context.Canceled },
			canceled:    false,
			wantLog:     true,
			wantLevel:   "ERROR",
			wantLogText: "context canceled",
		},
		{
			name: "internal with cause",
			err: func() error {
				return apperr.Wrap(apperr.Internal, errors.New("write failed secret"), "save item failed")
			},
			wantLog:     true,
			wantLevel:   "ERROR",
			wantLogText: "write failed secret",
		},
		{
			name:        "internal without cause",
			err:         func() error { return apperr.New(apperr.Internal, "save item failed") },
			wantLog:     true,
			wantLevel:   "ERROR",
			wantLogText: "save item failed",
		},
		{
			name:        "error not wrapped with apperr",
			err:         func() error { return errors.New("ordinary cause secret") },
			wantLog:     true,
			wantLevel:   "ERROR",
			wantLogText: "ordinary cause secret",
		},
		{
			name: "other error code with cause",
			err: func() error {
				return apperr.Wrap(apperr.NotFound, errors.New("row does not exist secret"), "item not found")
			},
			wantLog:     true,
			wantLevel:   "WARN",
			wantLogText: "row does not exist secret",
		},
		{
			name:    "other error code without cause",
			err:     func() error { return apperr.New(apperr.NotFound, "item not found") },
			wantLog: false,
		},
		{
			name:     "ctx canceled but error is not context.Canceled",
			err:      func() error { return apperr.New(apperr.NotFound, "item not found") },
			canceled: true,
			wantLog:  false,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name+"/Handler", func(t *testing.T) {
			t.Parallel()

			_, entries := serveHandlerOperation(t, tc.err(), tc.canceled)
			checkLog(t, entries, tc.wantLog, tc.wantLevel, tc.wantLogText)
		})
		t.Run(tc.name+"/Fail", func(t *testing.T) {
			t.Parallel()

			_, entries, afterCalled := serveFail(t, tc.err(), tc.canceled)
			if afterCalled {
				t.Error("later handler still ran after Fail")
			}
			checkLog(t, entries, tc.wantLog, tc.wantLevel, tc.wantLogText)
		})
	}
}

func checkLog(t *testing.T, entries []logEntry, wantLog bool, wantLevel, wantText string) {
	t.Helper()

	if !wantLog {
		if len(entries) != 0 {
			t.Errorf("got %d log entries, want 0: %+v", len(entries), entries)
		}
		return
	}
	if len(entries) != 1 {
		t.Fatalf("got %d log entries, want 1: %+v", len(entries), entries)
	}
	if entries[0].Level != wantLevel {
		t.Errorf("log level = %q, want %q", entries[0].Level, wantLevel)
	}
	if !strings.Contains(entries[0].Error, wantText) {
		t.Errorf("log error = %q, missing %q", entries[0].Error, wantText)
	}
}

type foreignStatusError struct {
	status  int
	message string
}

func (e foreignStatusError) Error() string { return e.message }

func (e foreignStatusError) StatusCode() int { return e.status }

// TestCodedErrorWithForeignStatus checks that a foreign error with StatusCode in front of a coded error does not replace its code in Handler or Fail.
func TestCodedErrorWithForeignStatus(t *testing.T) {
	t.Parallel()

	coded := apperr.New(apperr.ExternalUnavailable, "unavailable")
	returned := errors.Join(foreignStatusError{status: http.StatusNotFound, message: "foreign 404"}, coded)
	cases := []struct {
		name  string
		serve func(*testing.T) (*httptest.ResponseRecorder, []logEntry)
	}{
		{
			name: "Handler",
			serve: func(t *testing.T) (*httptest.ResponseRecorder, []logEntry) {
				return serveHandlerOperation(t, returned, false)
			},
		},
		{
			name: "Fail",
			serve: func(t *testing.T) (*httptest.ResponseRecorder, []logEntry) {
				rec, entries, afterCalled := serveFail(t, returned, false)
				if afterCalled {
					t.Error("later handler still ran after Fail")
				}
				return rec, entries
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, entries := tc.serve(t)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status code = %d, want 502; body %s", rec.Code, rec.Body.String())
			}
			body := decodeProblem(t, rec)
			if body.Type != "urn:devflow:external-unavailable" {
				t.Errorf("type = %q, want urn:devflow:external-unavailable", body.Type)
			}
			if body.Status != http.StatusBadGateway {
				t.Errorf("problem status = %d, want 502", body.Status)
			}
			if body.Detail != "unavailable" {
				t.Errorf("detail = %q, want unavailable", body.Detail)
			}
			if strings.Contains(rec.Body.String(), "foreign 404") {
				t.Errorf("response body includes another error: %s", rec.Body.String())
			}
			if len(entries) != 1 {
				t.Fatalf("got %d log entries, want 1: %+v", len(entries), entries)
			}
			if entries[0].Level != "WARN" {
				t.Errorf("log level = %q, want WARN", entries[0].Level)
			}
			for _, want := range []string{"foreign 404", "unavailable", "external-unavailable"} {
				if !strings.Contains(entries[0].Error, want) {
					t.Errorf("log error = %q, missing %q", entries[0].Error, want)
				}
			}
		})
	}

	ctx := context.Background()
	h := apperr.Handler(func(context.Context, testInput) (testOutput, error) {
		return testOutput{}, returned
	})
	_, err := h(ctx, testInput{})
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Errorf("CodeOf(Handler result) = (%q, %v), want (%q, true)", code, ok, apperr.ExternalUnavailable)
	}
	if err.Error() != returned.Error() {
		t.Errorf("Handler result Error() = %q, want the full outer text %q", err.Error(), returned.Error())
	}
	var failure interface{ StatusCode() int }
	if !errors.As(err, &failure) || failure.StatusCode() != http.StatusBadGateway {
		t.Errorf("Handler result StatusCode() = %v, want 502", failure)
	}
	if p := apperr.Problem(err); p.Type != "urn:devflow:external-unavailable" || p.Status != http.StatusBadGateway {
		t.Errorf("Problem(Handler result) = %+v, want external-unavailable 502", p)
	}

	direct := apperr.New(apperr.NotFound, "item")
	hDirect := apperr.Handler(func(context.Context, testInput) (testOutput, error) {
		return testOutput{}, direct
	})
	_, directErr := hDirect(ctx, testInput{})
	if directErr != error(direct) { //nolint:errorlint // Handler must return a direct *Error unchanged.
		t.Errorf("Handler returned %v (%T), want the original *Error %p", directErr, directErr, direct)
	}

	directCause := apperr.Wrap(apperr.NotFound, errors.New("item cause"), "item")
	hDirectCause := apperr.Handler(func(context.Context, testInput) (testOutput, error) {
		return testOutput{}, directCause
	})
	_, directCauseErr := hDirectCause(ctx, testInput{})
	if directCauseErr != error(directCause) { //nolint:errorlint // Handler must return a direct *Error unchanged regardless of Cause.
		t.Errorf("Handler returned %v (%T), want the original *Error %p", directCauseErr, directCauseErr, directCause)
	}
}

// TestCodedErrorWithJoinedOrWrappedText checks that a coded error carrying another error or wrapping text is logged at Warn with the full text by Handler and Fail.
func TestCodedErrorWithJoinedOrWrappedText(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		err   func() error
		wants []string
	}{
		{
			name: "errors.Join",
			err: func() error {
				return errors.Join(apperr.New(apperr.NotFound, "item"), errors.New("SECRET-cause"))
			},
			wants: []string{"SECRET-cause", "not-found", "item"},
		},
		{
			name: "fmt.Errorf",
			err: func() error {
				return fmt.Errorf("OUTER: %w", apperr.New(apperr.NotFound, "item"))
			},
			wants: []string{"OUTER", "not-found", "item"},
		},
	}
	for _, tc := range cases {
		for _, target := range []string{"Handler", "Fail"} {
			t.Run(tc.name+"/"+target, func(t *testing.T) {
				var rec *httptest.ResponseRecorder
				var entries []logEntry
				if target == "Handler" {
					rec, entries = serveHandlerOperation(t, tc.err(), false)
				} else {
					var afterCalled bool
					rec, entries, afterCalled = serveFail(t, tc.err(), false)
					if afterCalled {
						t.Error("later handler still ran after Fail")
					}
				}
				if rec.Code != http.StatusNotFound {
					t.Fatalf("status code = %d, want 404; body %s", rec.Code, rec.Body.String())
				}
				body := decodeProblem(t, rec)
				if body.Type != "urn:devflow:not-found" || body.Status != http.StatusNotFound || body.Detail != "item" {
					t.Errorf("response = %+v", body)
				}
				if len(entries) != 1 {
					t.Fatalf("got %d log entries, want 1: %+v", len(entries), entries)
				}
				if entries[0].Level != "WARN" {
					t.Errorf("log level = %q, want WARN", entries[0].Level)
				}
				for _, want := range tc.wants {
					if !strings.Contains(entries[0].Error, want) {
						t.Errorf("log error = %q, missing %q", entries[0].Error, want)
					}
				}
			})
		}
	}
}

func panicWithCodedError(err error) {
	panic(err)
}

// TestPanicWithCodedErrorLogsOnceAndAnswersInternal checks that a panic carrying an *Error logs its cause and stack once and answers 500 internal.
func TestPanicWithCodedErrorLogsOnceAndAnswersInternal(t *testing.T) {
	t.Parallel()

	cause := errors.New("panic cause secret")
	panicErr := apperr.Wrap(apperr.Internal, cause, "save failed")
	rec, entries := serveHandler(t, func(context.Context, testInput) (testOutput, error) {
		panicWithCodedError(panicErr)
		return testOutput{}, nil
	}, false)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status code = %d, want 500; body %s", rec.Code, rec.Body.String())
	}
	body := decodeProblem(t, rec)
	if body.Type != "urn:devflow:internal" || body.Status != http.StatusInternalServerError {
		t.Errorf("response = %+v, want 500 urn:devflow:internal", body)
	}
	if strings.Contains(rec.Body.String(), cause.Error()) {
		t.Errorf("response body includes the cause %q: %s", cause.Error(), rec.Body.String())
	}
	if len(entries) != 1 {
		t.Fatalf("got %d log entries, want 1: %+v", len(entries), entries)
	}
	if entries[0].Level != "ERROR" {
		t.Errorf("log level = %q, want ERROR", entries[0].Level)
	}
	if !strings.Contains(entries[0].Error, cause.Error()) {
		t.Errorf("log error = %q, missing cause %q", entries[0].Error, cause.Error())
	}
	if !strings.Contains(entries[0].Stack, "panicWithCodedError") {
		t.Errorf("log stack does not contain the panicking function: %s", entries[0].Stack)
	}
}

// TestPanicOtherValuesReachRecovery checks that Handler propagates panics whose value is not an *Error unchanged and without logging.
func TestPanicOtherValuesReachRecovery(t *testing.T) {
	t.Parallel()

	plain := errors.New("plain panic")
	cases := []struct {
		name    string
		value   any
		panicFn func()
	}{
		{name: "string", value: "boom", panicFn: func() { panic("boom") }},
		{name: "plain error", value: plain, panicFn: func() { panic(plain) }},
		{name: "http.ErrAbortHandler", value: http.ErrAbortHandler, panicFn: func() { panic(http.ErrAbortHandler) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			ctx := log.WithLogger(context.Background(), newTestLogger(&buf))
			h := apperr.Handler(func(context.Context, testInput) (testOutput, error) {
				tc.panicFn()
				return testOutput{}, nil
			})
			var recovered any
			func() {
				defer func() {
					recovered = recover()
				}()
				_, _ = h(ctx, testInput{})
			}()
			if recovered != tc.value {
				t.Errorf("recovered = %#v, want %#v", recovered, tc.value)
			}
			if buf.Len() != 0 {
				t.Errorf("Handler logged for a propagated panic: %s", buf.String())
			}
		})
	}
}

func typedNilError() error {
	var e *apperr.Error
	return e
}

// TestHandlerTypedNilError checks that a nil *Error returned as error gets 500 internal without panicking with a live or canceled context.
func TestHandlerTypedNilError(t *testing.T) {
	t.Parallel()

	for _, canceled := range []bool{false, true} {
		name := "live context"
		if canceled {
			name = "canceled context"
		}
		t.Run(name, func(t *testing.T) {
			rec, entries := serveHandlerOperation(t, typedNilError(), canceled)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status code = %d, want 500; body %s", rec.Code, rec.Body.String())
			}
			body := decodeProblem(t, rec)
			if body.Type != "urn:devflow:internal" || body.Status != http.StatusInternalServerError {
				t.Errorf("response = %+v, want 500 urn:devflow:internal", body)
			}
			if len(entries) != 1 || entries[0].Level != "ERROR" {
				t.Errorf("logs = %+v, want 1 ERROR entry", entries)
			}
		})
	}
}

func catchPanic(t *testing.T, name string, fn func()) {
	t.Helper()

	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s panicked: %v", name, r)
		}
	}()
	fn()
}

// TestNilErrorMethodsDoNotPanic checks that a nil *Error can be formatted, unwrapped, given a status code and converted to a problem without panicking.
func TestNilErrorMethodsDoNotPanic(t *testing.T) {
	t.Parallel()

	var e *apperr.Error
	catchPanic(t, "Unwrap", func() {
		if got := e.Unwrap(); got != nil {
			t.Errorf("Unwrap() = %v, want nil", got)
		}
	})
	catchPanic(t, "StatusCode", func() {
		if got := e.StatusCode(); got != http.StatusInternalServerError {
			t.Errorf("StatusCode() = %d, want 500", got)
		}
	})
	catchPanic(t, "Error", func() { _ = e.Error() })
	catchPanic(t, "Problem", func() {
		if got := e.Problem(); got.Type != "urn:devflow:internal" || got.Status != http.StatusInternalServerError {
			t.Errorf("Problem() = %+v, want 500 urn:devflow:internal", got)
		}
	})
}
