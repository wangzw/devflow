package train

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github"
)

type runtimeErrorsTestRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type runtimeErrorsTestHandler struct {
	mu      sync.Mutex
	records []runtimeErrorsTestRecord
}

func (*runtimeErrorsTestHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *runtimeErrorsTestHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, runtimeErrorsTestRecord{level: r.Level, msg: r.Message, attrs: attrs})
	return nil
}

func (h *runtimeErrorsTestHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *runtimeErrorsTestHandler) WithGroup(string) slog.Handler { return h }

func (h *runtimeErrorsTestHandler) snapshot() []runtimeErrorsTestRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]runtimeErrorsTestRecord(nil), h.records...)
}

func runtimeErrorsTestErrorAttr(attrs map[string]any, want error) bool {
	got, ok := attrs["error"].(error)
	return ok && errors.Is(got, want)
}

func runtimeErrorsTestRequireBaseProblem(t *testing.T, p *apperr.Error) {
	t.Helper()
	if p == nil {
		t.Fatal("problem = nil")
	}
	wire := apperr.Problem(p)
	if p.Code != apperr.Internal || wire.Status != http.StatusInternalServerError ||
		wire.Title != "Internal Server Error" || p.Title != "Internal Server Error" ||
		wire.Detail != "internal server error" || wire.Type != "urn:devflow:internal" ||
		p.Extensions != nil || p.Headers != nil {
		t.Errorf("problem = %+v (problem %+v), want base internal server problem", p, wire)
	}
}

func runtimeErrorsTestRequireSubmitTimeoutProblem(t *testing.T, p *apperr.Error) {
	t.Helper()
	if p == nil {
		t.Fatal("problem = nil, want submission timeout problem")
	}
	const detail = "the submission did not finish within 60 seconds; the segment was not accepted. Repeat the same request."
	wire := apperr.Problem(p)
	if p.Code != apperr.GitHubError || wire.Status != http.StatusBadGateway || wire.Type != "urn:devflow:github-error" ||
		wire.Title != "submission timed out" || wire.Detail != detail || p.Extensions != nil || p.Headers != nil {
		t.Errorf("problem = %+v (problem %+v), want 502 submission timed out", p, wire)
	}
}

func runtimeErrorsTestExpiredCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithDeadlineCause(context.Background(), time.Now().Add(-time.Second), errSubmitTimeLimit)
	t.Cleanup(cancel)
	<-ctx.Done()
	if !errors.Is(context.Cause(ctx), errSubmitTimeLimit) {
		t.Fatalf("context cause = %v, want errSubmitTimeLimit", context.Cause(ctx))
	}
	return ctx
}

// TestProblemHelperBaseServerProblem checks the base internal server problem shape.
func TestProblemHelperBaseServerProblem(t *testing.T) {
	p := baseServerProblem()
	runtimeErrorsTestRequireBaseProblem(t, p)
	if p.Error() != "internal: internal server error" {
		t.Errorf("Error() = %q, want internal: internal server error", p.Error())
	}
}

// TestProblemHelperContextClassification checks context error detection and
// problem/log classification for context and GitHub context helpers.
func TestProblemHelperContextClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "canceled", err: context.Canceled, want: true},
		{name: "deadline", err: context.DeadlineExceeded, want: true},
		{name: "wrapped canceled", err: fmt.Errorf("wrapped: %w", context.Canceled), want: true},
		{name: "wrapped deadline", err: fmt.Errorf("wrapped: %w", context.DeadlineExceeded), want: true},
		{name: "joined", err: errors.Join(errors.New("other"), context.Canceled), want: true},
		{name: "plain error", err: errors.New("canceled"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isContextError(tc.err); got != tc.want {
				t.Errorf("isContextError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	capture := &runtimeErrorsTestHandler{}
	svc := &Service{logger: slog.New(capture)}
	if p := contextProblem(svc, context.Canceled); p == nil {
		t.Fatal("contextProblem(canceled) = nil")
	} else {
		runtimeErrorsTestRequireBaseProblem(t, p)
	}
	records := capture.snapshot()
	if len(records) != 1 || records[0].level != slog.LevelInfo ||
		records[0].msg != "train request canceled by caller" || !runtimeErrorsTestErrorAttr(records[0].attrs, context.Canceled) {
		t.Errorf("canceled logs = %+v", records)
	}
	if p := contextProblem(svc, context.DeadlineExceeded); p == nil {
		t.Fatal("contextProblem(deadline) = nil")
	} else {
		runtimeErrorsTestRequireBaseProblem(t, p)
	}
	records = capture.snapshot()
	if len(records) != 2 || records[1].level != slog.LevelError ||
		records[1].msg != "train request context ended" || !runtimeErrorsTestErrorAttr(records[1].attrs, context.DeadlineExceeded) {
		t.Errorf("deadline logs = %+v", records)
	}
	wrappedDeadline := fmt.Errorf("wrapped: %w", context.DeadlineExceeded)
	if p := contextProblem(svc, wrappedDeadline); p == nil {
		t.Fatal("contextProblem(wrapped deadline) = nil")
	} else {
		runtimeErrorsTestRequireBaseProblem(t, p)
	}
	records = capture.snapshot()
	if len(records) != 3 || records[2].level != slog.LevelError ||
		records[2].msg != "train request context ended" || !runtimeErrorsTestErrorAttr(records[2].attrs, wrappedDeadline) {
		t.Errorf("wrapped deadline logs = %+v", records)
	}
	runtimeErrorsTestRequireBaseProblem(t, contextProblem(nil, context.Canceled))
	runtimeErrorsTestRequireBaseProblem(t, contextProblem(svc, nil))
	if got := capture.snapshot(); len(got) != 3 {
		t.Errorf("contextProblem added logs for nil service/error: %+v", got)
	}

	ghCapture := &runtimeErrorsTestHandler{}
	ghSvc := &Service{logger: slog.New(ghCapture)}
	p := githubContextProblem(ghSvc, context.Canceled)
	if wire := apperr.Problem(p); p == nil || p.Code != apperr.GitHubError || wire.Status != http.StatusBadGateway ||
		wire.Type != "urn:devflow:github-error" || wire.Title != "GitHub request failed" ||
		wire.Detail != "GitHub request was canceled" || p.Extensions != nil || p.Headers != nil {
		t.Errorf("githubContextProblem(canceled) = %+v (problem %+v)", p, wire)
	}
	ghRecords := ghCapture.snapshot()
	if len(ghRecords) != 1 || ghRecords[0].level != slog.LevelInfo ||
		ghRecords[0].msg != "train request canceled by caller" || !runtimeErrorsTestErrorAttr(ghRecords[0].attrs, context.Canceled) {
		t.Errorf("github canceled logs = %+v", ghRecords)
	}
	p = githubContextProblem(ghSvc, context.DeadlineExceeded)
	if wire := apperr.Problem(p); p == nil || wire.Detail != "GitHub request timed out" || wire.Status != http.StatusBadGateway ||
		wire.Type != "urn:devflow:github-error" || wire.Title != "GitHub request failed" {
		t.Errorf("githubContextProblem(deadline) = %+v (problem %+v)", p, wire)
	}
	ghRecords = ghCapture.snapshot()
	if len(ghRecords) != 2 || ghRecords[1].level != slog.LevelError ||
		ghRecords[1].msg != "train GitHub request failed" || !runtimeErrorsTestErrorAttr(ghRecords[1].attrs, context.DeadlineExceeded) {
		t.Errorf("github deadline logs = %+v", ghRecords)
	}
	wrappedCanceled := fmt.Errorf("wrapped: %w", context.Canceled)
	p = githubContextProblem(ghSvc, wrappedCanceled)
	if p == nil || p.Detail != "GitHub request was canceled" {
		t.Errorf("githubContextProblem(wrapped canceled) = %+v", p)
	}
	ghRecords = ghCapture.snapshot()
	if len(ghRecords) != 3 || ghRecords[2].level != slog.LevelInfo ||
		!runtimeErrorsTestErrorAttr(ghRecords[2].attrs, wrappedCanceled) {
		t.Errorf("github wrapped canceled logs = %+v", ghRecords)
	}
	p = githubContextProblem(nil, context.DeadlineExceeded)
	if p == nil || p.Detail != "GitHub request timed out" {
		t.Errorf("githubContextProblem(nil, deadline) = %+v", p)
	}
	if got := ghCapture.snapshot(); len(got) != 3 {
		t.Errorf("githubContextProblem logged for nil service: %+v", got)
	}
}

// TestProblemHelperContextProblemsCarryCause checks that context problem
// helpers keep the triggering error as Cause for cancellation classification.
func TestProblemHelperContextProblemsCarryCause(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{name: "canceled", err: context.Canceled, want: context.Canceled},
		{name: "wrapped canceled", err: fmt.Errorf("wrapped: %w", context.Canceled), want: context.Canceled},
		{name: "deadline", err: context.DeadlineExceeded, want: context.DeadlineExceeded},
		{name: "joined", err: errors.Join(errors.New("other"), context.DeadlineExceeded), want: context.DeadlineExceeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for name, got := range map[string]*apperr.Error{
				"contextProblem":       contextProblem(nil, tc.err),
				"githubContextProblem": githubContextProblem(nil, tc.err),
			} {
				if got == nil {
					t.Fatalf("%s = nil", name)
				}
				if !errors.Is(got.Cause, tc.err) {
					t.Errorf("%s Cause = %v, want %v", name, got.Cause, tc.err)
				}
				if !errors.Is(got, tc.want) {
					t.Errorf("%s %v does not match %v", name, got, tc.want)
				}
			}
		})
	}
}

// TestProblemHelperSubmitTimeLimitError checks the submit time limit error
// message, deadline unwrap and service deadline marker.
func TestProblemHelperSubmitTimeLimitError(t *testing.T) {
	if errSubmitTimeLimit == nil {
		t.Fatal("errSubmitTimeLimit = nil")
	}
	if got := errSubmitTimeLimit.Error(); got != "train: submission time limit reached" {
		t.Errorf("errSubmitTimeLimit.Error() = %q", got)
	}
	if !errors.Is(errSubmitTimeLimit, context.DeadlineExceeded) {
		t.Error("errSubmitTimeLimit does not unwrap to context.DeadlineExceeded")
	}
	if errors.Is(errSubmitTimeLimit, context.Canceled) {
		t.Error("errSubmitTimeLimit unexpectedly matches context.Canceled")
	}
	var marker interface{ ServiceDeadlineCause() }
	if !errors.As(errSubmitTimeLimit, &marker) {
		t.Error("errSubmitTimeLimit does not implement ServiceDeadlineCause")
	}
}

// TestStoreProblemAndInternalProblemLogging checks store/internal problem
// helpers log errors with context and nil-safe handling.
func TestStoreProblemAndInternalProblemLogging(t *testing.T) {
	capture := &runtimeErrorsTestHandler{}
	svc := &Service{logger: slog.New(capture)}
	sentinel := errors.New("disk full")

	storeProblem := newStoreProblem(svc, "loading target", sentinel)
	runtimeErrorsTestRequireBaseProblem(t, storeProblem)
	records := capture.snapshot()
	if len(records) != 1 || records[0].level != slog.LevelError || records[0].msg != "train storage error" ||
		records[0].attrs["action"] != "loading target" || !runtimeErrorsTestErrorAttr(records[0].attrs, sentinel) {
		t.Errorf("store log = %+v", records)
	}

	internalProblem := newInternalProblem(svc, sentinel)
	runtimeErrorsTestRequireBaseProblem(t, internalProblem)
	records = capture.snapshot()
	if len(records) != 2 || records[1].level != slog.LevelError || records[1].msg != "train internal error" ||
		!runtimeErrorsTestErrorAttr(records[1].attrs, sentinel) {
		t.Errorf("internal log = %+v", records)
	}

	runtimeErrorsTestRequireBaseProblem(t, newStoreProblem(nil, "loading target", sentinel))
	runtimeErrorsTestRequireBaseProblem(t, newInternalProblem(nil, sentinel))
	runtimeErrorsTestRequireBaseProblem(t, newStoreProblem(svc, "loading target", nil))
	runtimeErrorsTestRequireBaseProblem(t, newInternalProblem(svc, nil))
	empty := &Service{}
	runtimeErrorsTestRequireBaseProblem(t, newStoreProblem(empty, "loading target", sentinel))
	runtimeErrorsTestRequireBaseProblem(t, newInternalProblem(empty, sentinel))
	if got := capture.snapshot(); len(got) != 2 {
		t.Errorf("unexpected extra logs: %+v", got)
	}
}

// TestRuntimeErrorTokenShapeRedaction checks a logged error carrying a GitHub
// token shape is matched by the registered token-shape rule and masked with
// speed log's MaskedText.
func TestRuntimeErrorTokenShapeRedaction(t *testing.T) {
	capture := &trainModuleTestRedactionCapture{}
	github.RegisterRedaction(capture)
	_, patterns := capture.snapshot()
	if len(patterns) != 1 || patterns[0] == nil {
		t.Fatalf("registered patterns = %d, want 1 token-shape matcher", len(patterns))
	}

	const secret = "github_pat_runtime_error_123"
	errWithToken := &github.Error{Kind: github.GitHub, Message: "echo " + secret}
	logs := &runtimeErrorsTestHandler{}
	svc := &Service{logger: slog.New(logs)}
	newStoreProblem(svc, "loading target", errWithToken)
	records := logs.snapshot()
	if len(records) != 1 || !runtimeErrorsTestErrorAttr(records[0].attrs, errWithToken) {
		t.Fatalf("store log = %+v, want error attribute", records)
	}
	errorText := records[0].attrs["error"].(error).Error()
	spans := patterns[0](errorText)
	if len(spans) != 1 {
		t.Fatalf("matcher spans on %q = %v, want one token-shape span", errorText, spans)
	}
	masked := errorText[:spans[0].Start] + speedlog.MaskedText + errorText[spans[0].End:]
	if strings.Contains(masked, secret) || !strings.Contains(masked, speedlog.MaskedText) {
		t.Errorf("masked error = %q, want secret hidden with %q", masked, speedlog.MaskedText)
	}
}

// TestSubmitTimeLimitDefaults checks the default and overridden submit time limits.
func TestSubmitTimeLimitDefaults(t *testing.T) {
	var nilSvc *Service
	if nilSvc.submitTimeLimit() != 60*time.Second {
		t.Errorf("nil submitTimeLimit() = %s, want 60s", nilSvc.submitTimeLimit())
	}
	if (&Service{}).submitTimeLimit() != defaultSubmitTimeout {
		t.Errorf("zero submitTimeLimit() = %s, want %s", (&Service{}).submitTimeLimit(), defaultSubmitTimeout)
	}
	custom := &Service{submitTimeout: 5 * time.Second}
	if got := custom.submitTimeLimit(); got != 5*time.Second {
		t.Errorf("custom submitTimeLimit() = %s, want 5s", got)
	}
}

// TestSubmitTimeLimitProblemClassification checks the timeout problem is
// returned only for a submit time limit cause with context or transient GitHub
// errors.
func TestSubmitTimeLimitProblemClassification(t *testing.T) {
	t.Run("context deadline error", func(t *testing.T) {
		capture := &runtimeErrorsTestHandler{}
		svc := &Service{logger: slog.New(capture)}
		perr := submitTimeLimitProblem(runtimeErrorsTestExpiredCtx(t), svc, context.DeadlineExceeded)
		runtimeErrorsTestRequireSubmitTimeoutProblem(t, perr)
		records := capture.snapshot()
		if len(records) != 1 || records[0].level != slog.LevelError ||
			records[0].msg != "train submission timed out" || !runtimeErrorsTestErrorAttr(records[0].attrs, context.DeadlineExceeded) {
			t.Errorf("timeout logs = %+v", records)
		}
	})
	t.Run("wrapped context error", func(t *testing.T) {
		capture := &runtimeErrorsTestHandler{}
		svc := &Service{logger: slog.New(capture)}
		err := fmt.Errorf("wrapped: %w", context.DeadlineExceeded)
		perr := submitTimeLimitProblem(runtimeErrorsTestExpiredCtx(t), svc, err)
		runtimeErrorsTestRequireSubmitTimeoutProblem(t, perr)
		records := capture.snapshot()
		if len(records) != 1 || !runtimeErrorsTestErrorAttr(records[0].attrs, err) {
			t.Errorf("wrapped timeout logs = %+v", records)
		}
	})
	t.Run("github kind error", func(t *testing.T) {
		capture := &runtimeErrorsTestHandler{}
		svc := &Service{logger: slog.New(capture)}
		ghErr := &github.Error{Kind: github.GitHub, Status: 0, Message: "GitHub request timed out"}
		perr := submitTimeLimitProblem(runtimeErrorsTestExpiredCtx(t), svc, ghErr)
		runtimeErrorsTestRequireSubmitTimeoutProblem(t, perr)
		records := capture.snapshot()
		if len(records) != 1 || records[0].level != slog.LevelError ||
			records[0].msg != "train submission timed out" || !runtimeErrorsTestErrorAttr(records[0].attrs, ghErr) {
			t.Errorf("github timeout logs = %+v", records)
		}
	})
	t.Run("wrapped github kind error", func(t *testing.T) {
		capture := &runtimeErrorsTestHandler{}
		svc := &Service{logger: slog.New(capture)}
		ghErr := fmt.Errorf("wrapped: %w", &github.Error{Kind: github.GitHub, Message: "timed out"})
		perr := submitTimeLimitProblem(runtimeErrorsTestExpiredCtx(t), svc, ghErr)
		runtimeErrorsTestRequireSubmitTimeoutProblem(t, perr)
		if records := capture.snapshot(); len(records) != 1 || !runtimeErrorsTestErrorAttr(records[0].attrs, ghErr) {
			t.Errorf("wrapped github timeout logs = %+v", records)
		}
	})
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "not found", err: &github.Error{Kind: github.NotFound, Status: 404, Message: "missing"}},
		{name: "auth", err: &github.Error{Kind: github.Auth, Status: 401, Message: "bad token"}},
		{name: "rate limited", err: &github.Error{Kind: github.RateLimited, Status: 429, Message: "slow"}},
		{name: "conflict", err: &github.Error{Kind: github.Conflict, Status: 409, Message: "conflict"}},
		{name: "branch protected", err: &github.Error{Kind: github.BranchProtected, Status: 409, Message: "protected"}},
		{name: "conflict problem", err: newConflictProblem("base is stale", "base must equal next_base", nil)},
		{name: "plain error", err: errors.New("unexpected")},
	} {
		t.Run("definite "+tc.name, func(t *testing.T) {
			capture := &runtimeErrorsTestHandler{}
			svc := &Service{logger: slog.New(capture)}
			if perr := submitTimeLimitProblem(runtimeErrorsTestExpiredCtx(t), svc, tc.err); perr != nil {
				t.Fatalf("submitTimeLimitProblem(%v) = %+v, want nil", tc.err, perr)
			}
			if records := capture.snapshot(); len(records) != 0 {
				t.Errorf("logs = %+v, want none", records)
			}
		})
	}
	t.Run("caller cancellation cause", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if perr := submitTimeLimitProblem(ctx, nil, context.Canceled); perr != nil {
			t.Errorf("submitTimeLimitProblem(canceled) = %+v, want nil", perr)
		}
	})
	t.Run("live context", func(t *testing.T) {
		if perr := submitTimeLimitProblem(context.Background(), nil, context.DeadlineExceeded); perr != nil {
			t.Errorf("submitTimeLimitProblem(live ctx) = %+v, want nil", perr)
		}
	})
	t.Run("nil inputs", func(t *testing.T) {
		if perr := submitTimeLimitProblem(nil, nil, nil); perr != nil { //nolint:staticcheck // Tests the nil context guard.
			t.Errorf("submitTimeLimitProblem(nil) = %+v, want nil", perr)
		}
	})
	t.Run("nil service", func(t *testing.T) {
		perr := submitTimeLimitProblem(runtimeErrorsTestExpiredCtx(t), nil, context.DeadlineExceeded)
		runtimeErrorsTestRequireSubmitTimeoutProblem(t, perr)
	})
}
