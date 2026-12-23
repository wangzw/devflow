package apperr_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

type graderTestLogger struct {
	logger *slog.Logger
}

func (l graderTestLogger) Named(name string) *slog.Logger { return l.logger.With("module", name) }
func (l graderTestLogger) Redaction() speedlog.Redaction  { return graderTestRedaction{} }

type graderTestRedaction struct{}

func (graderTestRedaction) AddKeys(...string)                   {}
func (graderTestRedaction) AddPattern(string, speedlog.Matcher) {}

var _ speedlog.Logger = graderTestLogger{}

// startGradedAssembly assembles a real speed endpoint with the apperr module, capturing the records written through the request logger.
func startGradedAssembly(t *testing.T, register func(speedhttp.Endpoint)) (speedhttp.Dispatcher, *lockedBuffer) {
	t.Helper()
	document, err := json.Marshal(map[string]any{
		"http": map[string]any{
			"listeners": map[string]any{
				"main": map[string]any{"address": "127.0.0.1:0"},
			},
			"endpoints": map[string]any{
				"test": map[string]any{"listener": "main", "prefixes": []string{"/"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshaling the speed config: %v", err)
	}

	capture := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(capture, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ready := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(core.Module{
		Name:     "apperr-test-logger",
		Provides: []core.Provision{{Token: (*speedlog.Logger)(nil), Exclusive: true}},
		New: func(context.Context, *core.Registry) (any, error) {
			return graderTestLogger{logger: logger}, nil
		},
	})
	reg.Register(speedhttp.Module())
	reg.Register(apperr.Module())
	reg.Register(core.Module{
		Name:      "apperr-grader-test-config",
		Resources: []any{responderConfigSource{document: document}},
	})
	reg.Register(core.Module{
		Name:     "apperr-grader-test-route",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, resolveErr := core.Resolve[speedhttp.Router](reg)
			if resolveErr != nil {
				return resolveErr
			}
			endpoint, endpointErr := router.Endpoint("test")
			if endpointErr != nil {
				return endpointErr
			}
			register(endpoint)
			return nil
		},
		Serve: func(context.Context, *core.Registry, any) error {
			close(ready)
			return nil
		},
	})

	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", "responder:config"})
	if err != nil {
		t.Fatalf("loading the speed config: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-ready:
	case runErr := <-result:
		cancel()
		t.Fatalf("the assembly stopped before serving: %v", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the assembly did not reach Serve within 5s")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case runErr := <-result:
			if runErr != nil {
				t.Errorf("the assembly stopped with an error: %v", runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("the assembly did not stop within 5s")
		}
	})

	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		t.Fatalf("resolving the dispatcher: %v", err)
	}
	capture.Reset()
	return dispatcher, capture
}

func dispatchGraded(t *testing.T, dispatcher speedhttp.Dispatcher, ctx context.Context, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	recorder := httptest.NewRecorder()
	if err := dispatcher.Dispatch(t.Context(), "test", recorder, req); err != nil {
		t.Fatalf("dispatching %s %s: %v", method, path, err)
	}
	return recorder
}

func failureRecords(t *testing.T, capture *lockedBuffer) []logEntry {
	t.Helper()
	var out []logEntry
	for _, entry := range decodeLogs(t, capture.Bytes()) {
		if entry.Msg == "an HTTP request was served" {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func deadlineContext() context.Context {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	_ = cancel
	return ctx
}

func handlerResult(ctx context.Context, fn func(context.Context, testInput) (testOutput, error)) error {
	_, err := apperr.Handler(fn)(ctx, testInput{})
	return err
}

// TestFailureGraderRules checks the ordered grading rules of Responder.GradeFailure.
func TestFailureGraderRules(t *testing.T) {
	t.Parallel()

	grader := apperr.Responder{}
	discard := slog.New(slog.NewJSONHandler(io.Discard, nil))
	loggedPanic := handlerResult(speedlog.WithLogger(context.Background(), discard), func(context.Context, testInput) (testOutput, error) {
		panic(apperr.Wrap(apperr.Internal, errors.New("panic cause"), "save failed"))
	})
	wrappedKnown := func() error {
		h := apperr.Handler(func(context.Context, testInput) (testOutput, error) {
			return testOutput{}, fmt.Errorf("read item: %w", apperr.New(apperr.NotFound, "item"))
		})
		_, err := h(context.Background(), testInput{})
		return err
	}()

	cases := []struct {
		name   string
		ctx    context.Context
		f      speedhttp.ReturnedFailure
		level  slog.Level
		record bool
	}{
		{
			name:   "already logged panic marker",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: loggedPanic},
			level:  0,
			record: false,
		},
		{
			name:   "caller canceled plain",
			ctx:    canceledContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: context.Canceled},
			level:  slog.LevelDebug,
			record: true,
		},
		{
			name:   "caller canceled wrapped",
			ctx:    canceledContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: fmt.Errorf("waiting: %w", context.Canceled)},
			level:  slog.LevelDebug,
			record: true,
		},
		{
			name:   "caller canceled apperr internal",
			ctx:    canceledContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: apperr.Wrap(apperr.Internal, context.Canceled, "request canceled")},
			level:  slog.LevelDebug,
			record: true,
		},
		{
			name:   "deadline internal is error",
			ctx:    deadlineContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: apperr.Wrap(apperr.Internal, context.DeadlineExceeded, "timed out")},
			level:  slog.LevelError,
			record: true,
		},
		{
			name:   "deadline internal wrapping canceled is error",
			ctx:    deadlineContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: apperr.Wrap(apperr.Internal, context.Canceled, "canceled")},
			level:  slog.LevelError,
			record: true,
		},
		{
			name:   "canceled internal wrapping deadline is error",
			ctx:    canceledContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: apperr.Wrap(apperr.Internal, context.DeadlineExceeded, "timed out")},
			level:  slog.LevelError,
			record: true,
		},
		{
			name:   "deadline known with cause is warn",
			ctx:    deadlineContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 502, Declared: true, Err: apperr.Wrap(apperr.GitHubError, context.DeadlineExceeded, "timed out")},
			level:  slog.LevelWarn,
			record: true,
		},
		{
			name:   "deadline known without cause stays silent",
			ctx:    deadlineContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 404, Declared: true, Err: apperr.New(apperr.NotFound, "item")},
			level:  0,
			record: false,
		},
		{
			name:   "internal with cause",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: apperr.Wrap(apperr.Internal, errors.New("write failed"), "save failed")},
			level:  slog.LevelError,
			record: true,
		},
		{
			name:   "internal without cause",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: apperr.New(apperr.Internal, "save failed")},
			level:  slog.LevelError,
			record: true,
		},
		{
			name:   "unknown code",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: apperr.New(apperr.Code("unknown-code"), "detail")},
			level:  slog.LevelError,
			record: true,
		},
		{
			name:   "known non-internal direct without cause",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 404, Declared: true, Err: apperr.New(apperr.NotFound, "item")},
			level:  0,
			record: false,
		},
		{
			name:   "known non-internal with cause",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 404, Declared: true, Err: apperr.Wrap(apperr.NotFound, errors.New("row missing"), "item")},
			level:  slog.LevelWarn,
			record: true,
		},
		{
			name:   "known non-internal wrapped",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 404, Declared: true, Err: fmt.Errorf("OUTER: %w", apperr.New(apperr.NotFound, "item"))},
			level:  slog.LevelWarn,
			record: true,
		},
		{
			name:   "known non-internal joined",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 404, Declared: true, Err: errors.Join(apperr.New(apperr.NotFound, "item"), errors.New("other"))},
			level:  slog.LevelWarn,
			record: true,
		},
		{
			name:   "known non-internal handler wrapper",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 404, Declared: true, Err: wrappedKnown},
			level:  slog.LevelWarn,
			record: true,
		},
		{
			name:   "non apperr undeclared delegates error",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: false, Err: errors.New("plain")},
			level:  slog.LevelError,
			record: true,
		},
		{
			name:   "non apperr declared 500 delegates warn",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: errors.New("plain")},
			level:  slog.LevelWarn,
			record: true,
		},
		{
			name:   "non apperr draining delegates debug",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 503, Declared: true, Err: fmt.Errorf("draining: %w", speedhttp.ErrDraining)},
			level:  slog.LevelDebug,
			record: true,
		},
		{
			name:   "non apperr declared 404 delegates silent",
			ctx:    context.Background(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 404, Declared: true, Err: errors.New("missing")},
			level:  0,
			record: false,
		},
		{
			name:   "non apperr canceled after request end delegates debug",
			ctx:    canceledContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: fmt.Errorf("wrapped: %w", context.Canceled)},
			level:  slog.LevelDebug,
			record: true,
		},
		{
			name:   "non apperr deadline after request end delegates debug",
			ctx:    deadlineContext(),
			f:      speedhttp.ReturnedFailure{Operation: "test.op", Status: 500, Declared: true, Err: fmt.Errorf("wrapped: %w", context.DeadlineExceeded)},
			level:  slog.LevelDebug,
			record: true,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			level, record := grader.GradeFailure(tc.ctx, tc.f)
			if level != tc.level || record != tc.record {
				t.Errorf("GradeFailure() = (%v, %v), want (%v, %v)", level, record, tc.level, tc.record)
			}
		})
	}
}

// TestHandlerWrappedErrorKeepsOuterTextAndStatus checks that Handler's internal wrapper keeps the full outer error text, the cause chain and the devflow status.
func TestHandlerWrappedErrorKeepsOuterTextAndStatus(t *testing.T) {
	t.Parallel()

	inner := apperr.New(apperr.AlreadyResolved, "pending item 9 already has a result")
	returned := fmt.Errorf("read item: %w", inner)
	err := handlerResult(context.Background(), func(context.Context, testInput) (testOutput, error) {
		return testOutput{}, returned
	})
	if got, want := err.Error(), "read item: already-resolved: pending item 9 already has a result"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.AlreadyResolved {
		t.Errorf("CodeOf() = (%q, %v), want (%q, true)", code, ok, apperr.AlreadyResolved)
	}
	var found *apperr.Error
	if !errors.As(err, &found) || found != inner {
		t.Errorf("errors.As() = %v, want the inner *apperr.Error %p", found, inner)
	}
	var failure interface{ StatusCode() int }
	if !errors.As(err, &failure) || failure.StatusCode() != http.StatusConflict {
		t.Errorf("StatusCode() = %v, want 409", failure)
	}
	if p := apperr.Problem(err); p.Type != "urn:devflow:already-resolved" || p.Status != http.StatusConflict || p.Detail != "pending item 9 already has a result" {
		t.Errorf("Problem() = %+v, want the devflow problem", p)
	}
	if err == error(inner) { //nolint:errorlint // The wrapper must not collapse to the inner *Error.
		t.Error("Handler returned the inner *Error instead of the outer wrapper")
	}

	direct := apperr.New(apperr.NotFound, "item")
	directErr := handlerResult(context.Background(), func(context.Context, testInput) (testOutput, error) {
		return testOutput{}, direct
	})
	if directErr != error(direct) { //nolint:errorlint // Direct *Error pointer identity must be preserved.
		t.Errorf("Handler returned %v (%T), want the original *Error %p", directErr, directErr, direct)
	}

	directCause := apperr.Wrap(apperr.NotFound, errors.New("item cause"), "item")
	directCauseErr := handlerResult(context.Background(), func(context.Context, testInput) (testOutput, error) {
		return testOutput{}, directCause
	})
	if directCauseErr != error(directCause) { //nolint:errorlint // Direct *Error pointer identity must be preserved regardless of Cause.
		t.Errorf("Handler returned %v (%T), want the original *Error %p", directCauseErr, directCauseErr, directCause)
	}
}

// TestGradedEndpointRecordsEachReturnedFailureOnce checks through a real speed assembly that each returned failure writes exactly one record with operation, status and error attributes, and that Handler adds no duplicate record.
func TestGradedEndpointRecordsEachReturnedFailureOnce(t *testing.T) {
	dispatcher, capture := startGradedAssembly(t, func(endpoint speedhttp.Endpoint) {
		operation := func(id, method, path string, handler func(context.Context, testInput) (testOutput, error)) {
			op := speedhttp.NewOperation[testInput, testOutput](
				id, method, path, "test", "test",
				nil,
				speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: http.StatusOK, Description: "ok"}),
				speedhttp.Public(),
			)
			endpoint.Route(method, path, op.Handle(apperr.Handler(handler)))
		}
		operation("grader.not-found", http.MethodGet, "/not-found", func(context.Context, testInput) (testOutput, error) {
			return testOutput{}, apperr.New(apperr.NotFound, "item")
		})
		operation("grader.wrapped", http.MethodGet, "/wrapped", func(context.Context, testInput) (testOutput, error) {
			return testOutput{}, fmt.Errorf("read item: %w", apperr.New(apperr.AlreadyResolved, "pending item"))
		})
		operation("grader.internal", http.MethodGet, "/internal", func(context.Context, testInput) (testOutput, error) {
			return testOutput{}, errors.New("plain failure")
		})
		operation("grader.canceled", http.MethodGet, "/canceled", func(ctx context.Context, _ testInput) (testOutput, error) {
			return testOutput{}, context.Canceled
		})
		operation("grader.panic", http.MethodGet, "/panic", func(context.Context, testInput) (testOutput, error) {
			panic(apperr.Wrap(apperr.Internal, errors.New("panic cause secret"), "save failed"))
		})
	})

	t.Run("direct known without cause writes only the access record", func(t *testing.T) {
		capture.Reset()
		rec := dispatchGraded(t, dispatcher, nil, http.MethodGet, "/not-found")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body.String())
		}
		if entries := failureRecords(t, capture); len(entries) != 0 {
			t.Errorf("records = %+v, want none", entries)
		}
	})

	t.Run("wrapped known writes one warn with full outer text", func(t *testing.T) {
		capture.Reset()
		rec := dispatchGraded(t, dispatcher, nil, http.MethodGet, "/wrapped")
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
		}
		entries := failureRecords(t, capture)
		if len(entries) != 1 {
			t.Fatalf("records = %+v, want exactly one", entries)
		}
		entry := entries[0]
		if entry.Level != "WARN" || entry.Msg != "an operation's handler failed with a declared status below 500" {
			t.Errorf("record = %+v, want one WARN returned-failure record", entry)
		}
		if entry.Operation != "grader.wrapped" || entry.Status != http.StatusConflict {
			t.Errorf("record attributes operation=%q status=%d, want grader.wrapped 409", entry.Operation, entry.Status)
		}
		if !strings.Contains(entry.Error, "read item: already-resolved: pending item") {
			t.Errorf("record error = %q, want the full outer error text", entry.Error)
		}
		if entry.Msg == "request handling failed" {
			t.Errorf("Handler wrote a duplicate record: %+v", entry)
		}
	})

	t.Run("ordinary error writes one error without duplicate", func(t *testing.T) {
		capture.Reset()
		rec := dispatchGraded(t, dispatcher, nil, http.MethodGet, "/internal")
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
		}
		entries := failureRecords(t, capture)
		if len(entries) != 1 {
			t.Fatalf("records = %+v, want exactly one", entries)
		}
		entry := entries[0]
		if entry.Level != "ERROR" || entry.Msg != "an operation's handler failed with a declared server error" {
			t.Errorf("record = %+v, want one ERROR returned-failure record", entry)
		}
		if entry.Operation != "grader.internal" || entry.Status != http.StatusInternalServerError {
			t.Errorf("record attributes operation=%q status=%d, want grader.internal 500", entry.Operation, entry.Status)
		}
		if !strings.Contains(entry.Error, "plain failure") {
			t.Errorf("record error = %q, want plain failure", entry.Error)
		}
	})

	t.Run("canceled writes one debug", func(t *testing.T) {
		capture.Reset()
		rec := dispatchGraded(t, dispatcher, canceledContext(), http.MethodGet, "/canceled")
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
		}
		entries := failureRecords(t, capture)
		if len(entries) != 1 {
			t.Fatalf("records = %+v, want exactly one", entries)
		}
		entry := entries[0]
		if entry.Level != "DEBUG" || entry.Msg != "an operation's handler returned after its request context ended" {
			t.Errorf("record = %+v, want one DEBUG returned-failure record", entry)
		}
		if entry.Operation != "grader.canceled" || entry.Status != http.StatusInternalServerError {
			t.Errorf("record attributes operation=%q status=%d, want grader.canceled 500", entry.Operation, entry.Status)
		}
		if !strings.Contains(entry.Error, "context canceled") {
			t.Errorf("record error = %q, want context canceled", entry.Error)
		}
	})

	t.Run("coded panic writes only the panic record", func(t *testing.T) {
		capture.Reset()
		rec := dispatchGraded(t, dispatcher, nil, http.MethodGet, "/panic")
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
		}
		entries := failureRecords(t, capture)
		if len(entries) != 1 {
			t.Fatalf("records = %+v, want exactly one panic record", entries)
		}
		entry := entries[0]
		if entry.Level != "ERROR" || entry.Msg != "request handler panicked" {
			t.Errorf("record = %+v, want one ERROR request handler panicked", entry)
		}
		if !strings.Contains(entry.Error, "panic cause secret") || !strings.Contains(entry.Stack, "TestGradedEndpoint") {
			t.Errorf("panic record error=%q stack=%q, want cause and stack", entry.Error, entry.Stack)
		}
		if entry.Operation != "" {
			t.Errorf("panic record carries operation %q, want no returned-failure record", entry.Operation)
		}
	})
}
