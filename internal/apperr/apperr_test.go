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
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
)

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
		t.Fatalf("应答不是 JSON: %v；正文 %s", err, rec.Body.String())
	}
	return body
}

type logEntry struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Error string `json:"error"`
	Stack string `json:"stack"`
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
			t.Fatalf("日志行不是 JSON: %v；行 %q", err, line)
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

	var buf bytes.Buffer
	logger := newTestLogger(&buf)
	op := speedhttp.NewOperation[testInput, testOutput](
		"apperr.test", http.MethodGet, "/test", "test", "test",
		nil,
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: http.StatusOK, Description: "ok"}),
		speedhttp.Public(),
	)
	router := gin.New()
	router.GET("/test", op.Handle(apperr.Handler(fn)))

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req = req.WithContext(withTestLogger(req.Context(), logger, canceled))
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("handler panicked: %v", r)
			}
		}()
		router.ServeHTTP(rec, req)
	}()
	return rec, decodeLogs(t, buf.Bytes())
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

	cause := errors.New("底层原因")
	e := apperr.Wrap(apperr.NotFound, cause, "条目 %d 不在", 7)
	if e.Code != apperr.NotFound {
		t.Errorf("Code = %q, want %q", e.Code, apperr.NotFound)
	}
	if e.Detail != "条目 7 不在" {
		t.Errorf("Detail = %q, want 条目 7 不在", e.Detail)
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
	for _, want := range []string{"not-found", "条目 7 不在", "底层原因"} {
		if !strings.Contains(text, want) {
			t.Errorf("Error() = %q, 缺少 %q", text, want)
		}
	}

	plain := apperr.New(apperr.InvalidArgument, "参数 %s 不对", "name")
	if plain.Detail != "参数 name 不对" {
		t.Errorf("Detail = %q, want 参数 name 不对", plain.Detail)
	}
	if plain.Cause != nil || plain.Unwrap() != nil {
		t.Errorf("New 返回的错误带原因: Cause=%v Unwrap=%v", plain.Cause, plain.Unwrap())
	}
	if !strings.Contains(plain.Error(), "invalid-argument") || !strings.Contains(plain.Error(), "参数 name 不对") {
		t.Errorf("Error() = %q，缺少错误码或 Detail", plain.Error())
	}
}

// TestCodeOf checks extracting the code through errors.As from direct, fmt-wrapped and errors.Join-wrapped errors.
func TestCodeOf(t *testing.T) {
	t.Parallel()

	e := apperr.Wrap(apperr.NotFound, errors.New("底层原因"), "条目不存在")
	cases := []struct {
		name string
		err  error
		want apperr.Code
		ok   bool
	}{
		{"直接返回", e, apperr.NotFound, true},
		{"fmt.Errorf 包装", fmt.Errorf("查询失败: %w", e), apperr.NotFound, true},
		{"errors.Join 包装", errors.Join(errors.New("另一个"), e), apperr.NotFound, true},
		{"普通错误", errors.New("普通"), "", false},
		{"包装普通错误", fmt.Errorf("外层: %w", errors.New("普通")), "", false},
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

	cause := errors.New("秘密原因")
	e := apperr.Wrap(apperr.InvalidArgument, cause, "参数不对")
	p := apperr.Problem(e)
	if p.Type != "urn:devflow:invalid-argument" || p.Status != http.StatusBadRequest || p.Detail != "参数不对" {
		t.Errorf("Problem(e) = %+v", p)
	}
	if !errors.Is(p.Cause, cause) {
		t.Errorf("Problem.Cause = %v, want %v", p.Cause, cause)
	}

	wrapped := fmt.Errorf("外层: %w", e)
	p = apperr.Problem(wrapped)
	if p.Type != "urn:devflow:invalid-argument" || p.Status != http.StatusBadRequest || p.Detail != "参数不对" || !errors.Is(p.Cause, cause) {
		t.Errorf("Problem(wrapped) = %+v, want e 的内容", p)
	}

	ordinary := errors.New("普通错误")
	p = apperr.Problem(ordinary)
	if p.Type != "urn:devflow:internal" || p.Status != http.StatusInternalServerError || p.Detail != "服务内部出错，账没有改变" {
		t.Errorf("Problem(ordinary) = %+v", p)
	}
	if !errors.Is(p.Cause, ordinary) {
		t.Errorf("Problem(ordinary).Cause = %v, want %v", p.Cause, ordinary)
	}

	p = apperr.Problem(apperr.New(apperr.Internal, ""))
	if p.Detail != "服务内部出错，账没有改变" {
		t.Errorf("internal 空 Detail = %q, want 固定文字", p.Detail)
	}
	p = apperr.Problem(apperr.New(apperr.Internal, "自己的说明"))
	if p.Detail != "自己的说明" {
		t.Errorf("internal 自带 Detail = %q, want 自己的说明", p.Detail)
	}
	p = apperr.Problem(apperr.Wrap(apperr.Internal, cause, ""))
	if p.Detail != "服务内部出错，账没有改变" || !errors.Is(p.Cause, cause) {
		t.Errorf("internal Wrap = %+v, want 固定文字并保留原因", p)
	}
}

// TestHandlerResponses checks that a typed operation wrapped by Handler answers the three error kinds correctly and keeps causes in the log only.
func TestHandlerResponses(t *testing.T) {
	t.Parallel()

	causeDirect := errors.New("底层原因 secret")
	causeWrapped := errors.New("决策已存在 secret")
	causePlain := errors.New("数据库连接已断开 secret")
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
			returned:    apperr.Wrap(apperr.NotFound, causeDirect, "条目 %d 不存在", 42),
			wantStatus:  http.StatusNotFound,
			wantType:    "urn:devflow:not-found",
			wantDetail:  "条目 42 不存在",
			secret:      causeDirect.Error(),
			wantLevel:   "WARN",
			wantLogText: causeDirect.Error(),
		},
		{
			name:        "包装过的 Error",
			returned:    fmt.Errorf("读取条目: %w", apperr.Wrap(apperr.AlreadyResolved, causeWrapped, "待定事项 %d 已有结果", 9)),
			wantStatus:  http.StatusConflict,
			wantType:    "urn:devflow:already-resolved",
			wantDetail:  "待定事项 9 已有结果",
			secret:      causeWrapped.Error(),
			wantLevel:   "WARN",
			wantLogText: causeWrapped.Error(),
		},
		{
			name:        "普通错误",
			returned:    causePlain,
			wantStatus:  http.StatusInternalServerError,
			wantType:    "urn:devflow:internal",
			wantDetail:  "服务内部出错，账没有改变",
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
				t.Fatalf("状态码 = %d, want %d；正文 %s", rec.Code, tc.wantStatus, rec.Body.String())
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
				t.Errorf("应答正文包含了原因 %q：%s", tc.secret, rec.Body.String())
			}
			if len(entries) != 1 {
				t.Fatalf("日志有 %d 条，想要 1 条：%+v", len(entries), entries)
			}
			if entries[0].Level != tc.wantLevel {
				t.Errorf("日志级别 = %q, want %q", entries[0].Level, tc.wantLevel)
			}
			if !strings.Contains(entries[0].Error, tc.wantLogText) {
				t.Errorf("日志错误 = %q，缺少原因 %q", entries[0].Error, tc.wantLogText)
			}
		})
	}
}

// TestHandlerPassesThroughSuccess checks that Handler leaves a successful response unchanged and writes no log.
func TestHandlerPassesThroughSuccess(t *testing.T) {
	t.Parallel()

	rec, entries := serveHandlerOperation(t, nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, want 200；正文 %s", rec.Code, rec.Body.String())
	}
	if len(entries) != 0 {
		t.Errorf("成功时日志有 %d 条，想要 0 条", len(entries))
	}
}

// TestFailWritesResponseAndStopsChain checks that Fail writes the problem document and stops later handlers.
func TestFailWritesResponseAndStopsChain(t *testing.T) {
	t.Parallel()

	rec, entries, afterCalled := serveFail(t, apperr.New(apperr.NotFound, "条目 %d 不存在", 42), false)
	if afterCalled {
		t.Error("Fail 之后后续处理函数仍被调用")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("状态码 = %d, want 404；正文 %s", rec.Code, rec.Body.String())
	}
	body := decodeProblem(t, rec)
	if body.Type != "urn:devflow:not-found" || body.Status != http.StatusNotFound || body.Detail != "条目 42 不存在" {
		t.Errorf("应答 = %+v", body)
	}
	if len(entries) != 0 {
		t.Errorf("没有原因的其他错误码写日志 %d 条，想要 0 条：%+v", len(entries), entries)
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
			name:        "ctx 取消且错误为 context.Canceled",
			err:         func() error { return context.Canceled },
			canceled:    true,
			wantLog:     true,
			wantLevel:   "DEBUG",
			wantLogText: "context canceled",
		},
		{
			name:        "ctx 取消且错误包装了 context.Canceled",
			err:         func() error { return fmt.Errorf("等待应答: %w", context.Canceled) },
			canceled:    true,
			wantLog:     true,
			wantLevel:   "DEBUG",
			wantLogText: "context canceled",
		},
		{
			name:        "ctx 未取消且错误为 context.Canceled",
			err:         func() error { return context.Canceled },
			canceled:    false,
			wantLog:     true,
			wantLevel:   "ERROR",
			wantLogText: "context canceled",
		},
		{
			name: "internal 带原因",
			err: func() error {
				return apperr.Wrap(apperr.Internal, errors.New("写库失败 secret"), "保存条目失败")
			},
			wantLog:     true,
			wantLevel:   "ERROR",
			wantLogText: "写库失败 secret",
		},
		{
			name:        "internal 没有原因",
			err:         func() error { return apperr.New(apperr.Internal, "保存条目失败") },
			wantLog:     true,
			wantLevel:   "ERROR",
			wantLogText: "保存条目失败",
		},
		{
			name:        "没有用 apperr 包装的错误",
			err:         func() error { return errors.New("普通原因 secret") },
			wantLog:     true,
			wantLevel:   "ERROR",
			wantLogText: "普通原因 secret",
		},
		{
			name: "其他错误码带原因",
			err: func() error {
				return apperr.Wrap(apperr.NotFound, errors.New("行不存在 secret"), "找不到条目")
			},
			wantLog:     true,
			wantLevel:   "WARN",
			wantLogText: "行不存在 secret",
		},
		{
			name:    "其他错误码没有原因",
			err:     func() error { return apperr.New(apperr.NotFound, "找不到条目") },
			wantLog: false,
		},
		{
			name:     "ctx 取消但错误不是 context.Canceled",
			err:      func() error { return apperr.New(apperr.NotFound, "找不到条目") },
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
				t.Error("Fail 之后后续处理函数仍被调用")
			}
			checkLog(t, entries, tc.wantLog, tc.wantLevel, tc.wantLogText)
		})
	}
}

func checkLog(t *testing.T, entries []logEntry, wantLog bool, wantLevel, wantText string) {
	t.Helper()

	if !wantLog {
		if len(entries) != 0 {
			t.Errorf("日志有 %d 条，想要 0 条：%+v", len(entries), entries)
		}
		return
	}
	if len(entries) != 1 {
		t.Fatalf("日志有 %d 条，想要 1 条：%+v", len(entries), entries)
	}
	if entries[0].Level != wantLevel {
		t.Errorf("日志级别 = %q, want %q", entries[0].Level, wantLevel)
	}
	if !strings.Contains(entries[0].Error, wantText) {
		t.Errorf("日志错误 = %q，缺少 %q", entries[0].Error, wantText)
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

	coded := apperr.New(apperr.ExternalUnavailable, "读不到")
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
					t.Error("Fail 之后后续处理函数仍被调用")
				}
				return rec, entries
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, entries := tc.serve(t)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("状态码 = %d, want 502；正文 %s", rec.Code, rec.Body.String())
			}
			body := decodeProblem(t, rec)
			if body.Type != "urn:devflow:external-unavailable" {
				t.Errorf("type = %q, want urn:devflow:external-unavailable", body.Type)
			}
			if body.Status != http.StatusBadGateway {
				t.Errorf("problem status = %d, want 502", body.Status)
			}
			if body.Detail != "读不到" {
				t.Errorf("detail = %q, want 读不到", body.Detail)
			}
			if strings.Contains(rec.Body.String(), "foreign 404") {
				t.Errorf("应答正文包含了别的错误：%s", rec.Body.String())
			}
			if len(entries) != 1 {
				t.Fatalf("日志有 %d 条，想要 1 条：%+v", len(entries), entries)
			}
			if entries[0].Level != "WARN" {
				t.Errorf("日志级别 = %q, want WARN", entries[0].Level)
			}
			for _, want := range []string{"foreign 404", "读不到", "external-unavailable"} {
				if !strings.Contains(entries[0].Error, want) {
					t.Errorf("日志错误 = %q，缺少 %q", entries[0].Error, want)
				}
			}
		})
	}

	var buf bytes.Buffer
	ctx := withTestLogger(context.Background(), newTestLogger(&buf), false)
	h := apperr.Handler(func(context.Context, testInput) (testOutput, error) {
		return testOutput{}, returned
	})
	_, err := h(ctx, testInput{})
	if err != error(coded) { //nolint:errorlint // Handler must return the exact *Error pointer from the chain.
		t.Errorf("Handler 返回 %v (%T)，想要链中的 *Error %p", err, err, coded)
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
				return errors.Join(apperr.New(apperr.NotFound, "条目"), errors.New("SECRET-cause"))
			},
			wants: []string{"SECRET-cause", "not-found", "条目"},
		},
		{
			name: "fmt.Errorf",
			err: func() error {
				return fmt.Errorf("OUTER: %w", apperr.New(apperr.NotFound, "条目"))
			},
			wants: []string{"OUTER", "not-found", "条目"},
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
						t.Error("Fail 之后后续处理函数仍被调用")
					}
				}
				if rec.Code != http.StatusNotFound {
					t.Fatalf("状态码 = %d, want 404；正文 %s", rec.Code, rec.Body.String())
				}
				body := decodeProblem(t, rec)
				if body.Type != "urn:devflow:not-found" || body.Status != http.StatusNotFound || body.Detail != "条目" {
					t.Errorf("应答 = %+v", body)
				}
				if len(entries) != 1 {
					t.Fatalf("日志有 %d 条，想要 1 条：%+v", len(entries), entries)
				}
				if entries[0].Level != "WARN" {
					t.Errorf("日志级别 = %q, want WARN", entries[0].Level)
				}
				for _, want := range tc.wants {
					if !strings.Contains(entries[0].Error, want) {
						t.Errorf("日志错误 = %q，缺少 %q", entries[0].Error, want)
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
	panicErr := apperr.Wrap(apperr.Internal, cause, "保存失败")
	rec, entries := serveHandler(t, func(context.Context, testInput) (testOutput, error) {
		panicWithCodedError(panicErr)
		return testOutput{}, nil
	}, false)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("状态码 = %d, want 500；正文 %s", rec.Code, rec.Body.String())
	}
	body := decodeProblem(t, rec)
	if body.Type != "urn:devflow:internal" || body.Status != http.StatusInternalServerError {
		t.Errorf("应答 = %+v, want 500 urn:devflow:internal", body)
	}
	if strings.Contains(rec.Body.String(), cause.Error()) {
		t.Errorf("应答正文包含了原因 %q：%s", cause.Error(), rec.Body.String())
	}
	if len(entries) != 1 {
		t.Fatalf("日志有 %d 条，想要 1 条：%+v", len(entries), entries)
	}
	if entries[0].Level != "ERROR" {
		t.Errorf("日志级别 = %q, want ERROR", entries[0].Level)
	}
	if !strings.Contains(entries[0].Error, cause.Error()) {
		t.Errorf("日志错误 = %q，缺少原因 %q", entries[0].Error, cause.Error())
	}
	if !strings.Contains(entries[0].Stack, "panicWithCodedError") {
		t.Errorf("日志堆栈没有 panic 的函数：%s", entries[0].Stack)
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
				t.Errorf("Handler 为向外抛出的 panic 写了日志：%s", buf.String())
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
				t.Fatalf("状态码 = %d, want 500；正文 %s", rec.Code, rec.Body.String())
			}
			body := decodeProblem(t, rec)
			if body.Type != "urn:devflow:internal" || body.Status != http.StatusInternalServerError {
				t.Errorf("应答 = %+v, want 500 urn:devflow:internal", body)
			}
			if len(entries) != 1 || entries[0].Level != "ERROR" {
				t.Errorf("日志 = %+v, want 1 条 ERROR", entries)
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
