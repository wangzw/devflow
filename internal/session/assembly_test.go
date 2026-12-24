package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/config"
	yamlformat "github.com/vislake/speed/pkg/config/format/yaml"
	filesource "github.com/vislake/speed/pkg/config/source/file"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
	speedlog "github.com/vislake/speed/pkg/log"
	"github.com/vislake/speed/pkg/mcp"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type captureRecord struct {
	Module  string
	Level   slog.Level
	Message string
	Attrs   map[string]string
}

type captureLogger struct {
	mu      sync.Mutex
	records []captureRecord
}

type captureRedaction struct{}

func (captureRedaction) AddKeys(...string)                   {}
func (captureRedaction) AddPattern(string, speedlog.Matcher) {}

var _ speedlog.Logger = (*captureLogger)(nil)

func newCaptureLogger() *captureLogger { return &captureLogger{} }

func (l *captureLogger) Named(name string) *slog.Logger {
	return slog.New(&captureHandler{logger: l, module: name})
}

func (l *captureLogger) Redaction() speedlog.Redaction { return captureRedaction{} }

func (l *captureLogger) reset() {
	l.mu.Lock()
	l.records = nil
	l.mu.Unlock()
}

func (l *captureLogger) snapshot() []captureRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]captureRecord, len(l.records))
	for i, record := range l.records {
		attrs := make(map[string]string, len(record.Attrs))
		for key, value := range record.Attrs {
			attrs[key] = value
		}
		record.Attrs = attrs
		out[i] = record
	}
	return out
}

type captureHandler struct {
	logger *captureLogger
	module string
	groups []string
	attrs  []slog.Attr
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]string)
	var add func(string, slog.Value)
	add = func(key string, value slog.Value) {
		value = value.Resolve()
		if value.Kind() == slog.KindGroup {
			for _, member := range value.Group() {
				memberKey := key + "." + member.Key
				add(strings.TrimPrefix(memberKey, "."), member.Value)
			}
			return
		}
		attrs[key] = attrText(value)
	}
	for _, a := range h.attrs {
		key := a.Key
		if len(h.groups) > 0 {
			key = strings.Join(h.groups, ".") + "." + key
		}
		add(key, a.Value)
	}
	r.Attrs(func(a slog.Attr) bool {
		key := a.Key
		if len(h.groups) > 0 {
			key = strings.Join(h.groups, ".") + "." + key
		}
		add(key, a.Value)
		return true
	})
	h.logger.mu.Lock()
	h.logger.records = append(h.logger.records, captureRecord{
		Module:  h.module,
		Level:   r.Level,
		Message: r.Message,
		Attrs:   attrs,
	})
	h.logger.mu.Unlock()
	return nil
}

func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *h
	next.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &next
}

func (h *captureHandler) WithGroup(name string) slog.Handler {
	next := *h
	next.groups = append(append([]string(nil), h.groups...), name)
	return &next
}

func attrText(value slog.Value) string {
	switch value.Kind() {
	case slog.KindString:
		return value.String()
	case slog.KindInt64:
		return strconv.FormatInt(value.Int64(), 10)
	case slog.KindBool:
		return strconv.FormatBool(value.Bool())
	default:
		return fmt.Sprint(value.Any())
	}
}

func captureLogModule(logger *captureLogger) core.Module {
	return core.Module{
		Name:     "test-log",
		Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
		New: func(context.Context, *core.Registry) (any, error) {
			return logger, nil
		},
	}
}

func testExternalModule(ext *fakeExternal) core.Module {
	return core.Module{
		Name:     "test-external",
		Provides: []core.Provision{{Token: (*external.Service)(nil)}},
		New: func(context.Context, *core.Registry) (any, error) {
			return ext, nil
		},
	}
}

type testToolIn struct {
	Project string `json:"project" description:"Project full name"`
}

type testToolOut struct {
	Session string `json:"session" required:"true" description:"Session name"`
	Project string `json:"project" required:"true" description:"Project full name"`
}

var testToolIDs = []struct {
	id   string
	path string
}{
	{"testtool.require", "/testtool/require"},
	{"testtool.project", "/testtool/project"},
	{"testtool.fail", "/testtool/fail"},
	{"testtool.plain", "/testtool/plain"},
	{"testtool.panic", "/testtool/panic"},
	{"testtool.wait", "/testtool/wait"},
	{"testtool.advance", "/testtool/advance"},
}

type testToolModule struct {
	ops         []speedhttp.Operation[testToolIn, testToolOut]
	spec        speedhttp.Spec
	waitStarted chan struct{}
	clock       *testclock.Clock
}

type testTools struct {
	svc         Service
	db          *gorm.DB
	waitStarted chan struct{}
	clock       *testclock.Clock
}

func newTestToolModule(t *testing.T, waitStarted chan struct{}, clk *testclock.Clock) *testToolModule {
	t.Helper()
	ops := make([]speedhttp.Operation[testToolIn, testToolOut], 0, len(testToolIDs))
	for _, id := range testToolIDs {
		ops = append(ops, speedhttp.NewOperation[testToolIn, testToolOut](
			id.id, "POST", id.path, "test tool", "test tool",
			&speedhttp.RequestBody{MediaType: "application/json", Required: true, Description: "Request body"},
			speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: 200, Description: "Success"}),
			speedhttp.Public(), speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
		))
	}
	declared := make([]speedhttp.Declared, len(ops))
	for i, op := range ops {
		declared[i] = op
	}
	doc, err := openapigen.Generate("devflow", "v1", speedhttp.Operations(declared))
	if err != nil {
		t.Fatalf("generate test tool spec: %v", err)
	}
	return &testToolModule{
		ops:         ops,
		spec:        speedhttp.Spec{Endpoint: "api", Prefix: "api", Version: "v1", Document: doc},
		waitStarted: waitStarted,
		clock:       clk,
	}
}

func (m *testToolModule) module() core.Module {
	declared := make([]speedhttp.Declared, len(m.ops))
	for i, op := range m.ops {
		declared[i] = op
	}
	return core.Module{
		Name: "testtool",
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*Service)(nil)},
		},
		Resources: []any{
			speedhttp.Operations(declared),
			m.spec,
		},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[db.Database](reg)
			if err != nil {
				return nil, err
			}
			svc, err := core.Resolve[Service](reg)
			if err != nil {
				return nil, err
			}
			return &testTools{svc: svc, db: database.DB(), waitStarted: m.waitStarted, clock: m.clock}, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			tools, ok := instance.(*testTools)
			if !ok || tools == nil {
				return nil
			}
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
			if err != nil {
				return err
			}
			endpoint, err := router.Endpoint("api")
			if err != nil {
				return err
			}
			handlers := map[string]func(context.Context, testToolIn) (testToolOut, error){
				"testtool.require": func(ctx context.Context, _ testToolIn) (testToolOut, error) {
					var out testToolOut
					err := dbtx.Read(ctx, tools.db, func(tx *gorm.DB) error {
						caller, err := tools.svc.Require(ctx, tx)
						if err != nil {
							return err
						}
						out.Session = caller.Session.Name
						return nil
					})
					return out, err
				},
				"testtool.project": func(ctx context.Context, in testToolIn) (testToolOut, error) {
					var out testToolOut
					err := dbtx.Read(ctx, tools.db, func(tx *gorm.DB) error {
						caller, err := tools.svc.Require(ctx, tx)
						if err != nil {
							return err
						}
						out.Session = caller.Session.Name
						project, err := tools.svc.ProjectOf(ctx, tx, in.Project)
						if err != nil {
							return err
						}
						out.Project = project.Name
						return nil
					})
					return out, err
				},
				"testtool.fail": func(ctx context.Context, _ testToolIn) (testToolOut, error) {
					var out testToolOut
					err := dbtx.Read(ctx, tools.db, func(tx *gorm.DB) error {
						caller, err := tools.svc.Require(ctx, tx)
						if err != nil {
							return err
						}
						out.Session = caller.Session.Name
						return apperr.New(apperr.UnknownProject, "project is not registered")
					})
					return out, err
				},
				"testtool.plain": func(ctx context.Context, _ testToolIn) (testToolOut, error) {
					var out testToolOut
					err := dbtx.Read(ctx, tools.db, func(tx *gorm.DB) error {
						caller, err := tools.svc.Require(ctx, tx)
						if err != nil {
							return err
						}
						out.Session = caller.Session.Name
						return nil
					})
					if err != nil {
						return out, err
					}
					return out, errors.New("plain failure")
				},
				"testtool.panic": func(ctx context.Context, _ testToolIn) (testToolOut, error) {
					var out testToolOut
					err := dbtx.Read(ctx, tools.db, func(tx *gorm.DB) error {
						caller, err := tools.svc.Require(ctx, tx)
						if err != nil {
							return err
						}
						out.Session = caller.Session.Name
						return nil
					})
					if err != nil {
						return out, err
					}
					panic("testtool panic")
				},
				"testtool.wait": func(ctx context.Context, _ testToolIn) (testToolOut, error) {
					var out testToolOut
					err := dbtx.Read(ctx, tools.db, func(tx *gorm.DB) error {
						caller, err := tools.svc.Require(ctx, tx)
						if err != nil {
							return err
						}
						out.Session = caller.Session.Name
						return nil
					})
					if err != nil {
						return out, err
					}
					select {
					case tools.waitStarted <- struct{}{}:
					default:
					}
					<-ctx.Done()
					return out, ctx.Err()
				},
				"testtool.advance": func(ctx context.Context, _ testToolIn) (testToolOut, error) {
					var out testToolOut
					err := dbtx.Read(ctx, tools.db, func(tx *gorm.DB) error {
						caller, err := tools.svc.Require(ctx, tx)
						if err != nil {
							return err
						}
						out.Session = caller.Session.Name
						return nil
					})
					if err != nil {
						return out, err
					}
					tools.clock.Advance(7 * time.Minute)
					return out, nil
				},
			}
			for _, op := range m.ops {
				endpoint.Route("POST", "/api/v1"+op.Path, op.Handle(apperr.Handler(handlers[op.ID])))
			}
			emptyID := speedhttp.NewOperation[struct{}, testToolOut](
				"", "POST", "/testtool/empty-id", "empty ID test tool", "empty ID test tool",
				nil, speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: 200, Description: "Success"}),
				speedhttp.Public(),
			)
			endpoint.Route("POST", "/api/v1/testtool/empty-id", emptyID.Handle(func(ctx context.Context, _ struct{}) (testToolOut, error) {
				var out testToolOut
				err := dbtx.Read(ctx, tools.db, func(tx *gorm.DB) error {
					caller, err := tools.svc.Require(ctx, tx)
					if err != nil {
						return err
					}
					out.Session = caller.Session.Name
					return nil
				})
				return out, err
			}))
			endpoint.Route("POST", "/api/v1/testtool/echo", func(c *gin.Context) {
				c.Header("X-Echo", "preserved")
				if c.GetHeader("X-Echo-Mode") == "problem" {
					c.Data(409, "application/problem+json",
						[]byte(`{"type":"urn:devflow:name-in-use","title":"Conflict","status":409,"detail":"name is already in use"}`))
					return
				}
				c.JSON(201, map[string]string{"hello": "world"})
			})
			endpoint.Route("POST", "/api/v1/testtool/require-plain", func(c *gin.Context) {
				var out testToolOut
				err := dbtx.Read(c.Request.Context(), tools.db, func(tx *gorm.DB) error {
					caller, err := tools.svc.Require(c.Request.Context(), tx)
					if err != nil {
						return err
					}
					out.Session = caller.Session.Name
					return nil
				})
				if err != nil {
					c.String(500, "%v", err)
					return
				}
				c.JSON(200, out)
			})
			forward := func(target string) gin.HandlerFunc {
				return func(c *gin.Context) {
					req := httptest.NewRequest("POST", target, nil)
					if key := c.GetHeader(sessionHeader); key != "" {
						req.Header.Set(sessionHeader, key)
					}
					if mode := c.GetHeader("X-Echo-Mode"); mode != "" {
						req.Header.Set("X-Echo-Mode", mode)
					}
					w := httptest.NewRecorder()
					if err := dispatcher.Dispatch(c.Request.Context(), "api", w, req); err != nil {
						c.String(500, "%v", err)
						return
					}
					for name, values := range w.Header() {
						for _, value := range values {
							c.Writer.Header().Add(name, value)
						}
					}
					c.Writer.WriteHeader(w.Code)
					_, _ = c.Writer.Write(w.Body.Bytes())
				}
			}
			endpoint.Route("POST", "/api/v1/testtool/forward", forward("/api/v1/testtool/echo"))
			endpoint.Route("POST", "/api/v1/testtool/forward-plain-require", forward("/api/v1/testtool/require-plain"))
			endpoint.Route("POST", "/api/v1/testtool/forward-empty-id", forward("/api/v1/testtool/empty-id"))
			return nil
		},
	}
}

type assemblyEnv struct {
	t           *testing.T
	logs        *captureLogger
	disp        speedhttp.Dispatcher
	ext         *fakeExternal
	clock       *testclock.Clock
	svc         *service
	db          *gorm.DB
	waitStarted chan struct{}
	projects    map[string]external.Project
}

type abortAction struct{}

func (e *assemblyEnv) check(cond bool, format string, args ...any) {
	e.t.Helper()
	if !cond {
		e.t.Errorf(format, args...)
		panic(abortAction{})
	}
}

func (e *assemblyEnv) noErr(err error, what string) {
	e.t.Helper()
	e.check(err == nil, "%s: %v", what, err)
}

func (e *assemblyEnv) project(name string) external.Project {
	if project, ok := e.projects[name]; ok {
		return project
	}
	project := e.ext.addProject(name)
	e.projects[name] = project
	return project
}

func (e *assemblyEnv) seedSession(name, key, projectName string) SessionID {
	e.t.Helper()
	var projectID external.ProjectID
	if projectName != "" {
		projectID = e.project(projectName).ID
	}
	e.noErr(insertSessionRow(e.t, e.db, sessionSeed{
		name:         name,
		key:          key,
		project:      projectID,
		registeredAt: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
	}), "insert session "+name)
	var id SessionID
	e.noErr(e.db.Raw(`SELECT id FROM sessions WHERE "key" = ?`, key).Scan(&id).Error, "read session id "+name)
	return id
}

const testConfig = `http:
  listeners:
    main: {address: "127.0.0.1:0"}
  endpoints:
    api: {listener: main, prefixes: [/api, /mcp]}
mcp:
  servers:
    devflow: {endpoint: api, path: /mcp}
db:
  sqlite:
    dsn: %s
`

func runAssembly(t *testing.T, fn func(env *assemblyEnv)) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	dsn := dbtx.DSN(filepath.Join(dir, "state.db"))
	body := fmt.Sprintf(testConfig, strconv.Quote(dsn))
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	logs := newCaptureLogger()
	ext := newFakeExternal()
	waitStarted := make(chan struct{}, 1)
	tools := newTestToolModule(t, waitStarted, clk)

	reg := core.New()
	for _, m := range []core.Module{
		config.Module(),
		yamlformat.Module(),
		filesource.Module(),
		sqlite.Module(),
		speedhttp.Module(),
		mcp.Module(),
		captureLogModule(logs),
		testExternalModule(ext),
		Module(Options{Clock: clk}),
		tools.module(),
	} {
		reg.Register(m)
	}
	rd, err := config.Load(t.Context(), reg, []string{"--config", "file://" + cfgPath})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	reg.Supply(rd, config.ModuleName)

	aborted := false
	err = reg.Drive(t.Context(), core.Drive{
		Depth: core.StageServe,
		Participants: []string{
			"test-log",
			"test-external",
			sqlite.ModuleName,
			speedhttp.ModuleName,
			mcp.ModuleName,
			ModuleName,
			"testtool",
		},
		Action: func(_ context.Context, r *core.Registry) (retErr error) {
			defer func() {
				if rec := recover(); rec != nil {
					if _, ok := rec.(abortAction); ok {
						aborted = true
						retErr = nil
						return
					}
					panic(rec)
				}
			}()
			disp, resolveErr := core.Resolve[speedhttp.Dispatcher](r)
			if resolveErr != nil {
				return resolveErr
			}
			database, resolveErr := core.Resolve[db.Database](r)
			if resolveErr != nil {
				return resolveErr
			}
			svcIface, resolveErr := core.Resolve[Service](r)
			if resolveErr != nil {
				return resolveErr
			}
			svc, ok := svcIface.(*service)
			if !ok || svc == nil {
				return fmt.Errorf("session service has type %T, want *service", svcIface)
			}
			env := &assemblyEnv{
				t:           t,
				logs:        logs,
				disp:        disp,
				ext:         ext,
				clock:       clk,
				svc:         svc,
				db:          database.DB(),
				waitStarted: waitStarted,
				projects:    make(map[string]external.Project),
			}
			fn(env)
			return nil
		},
	})
	if aborted || t.Failed() {
		return
	}
	if err != nil {
		t.Fatalf("drive assembly: %v", err)
	}
}

func (e *assemblyEnv) sendPath(ctx context.Context, path, body, key string) (*httptest.ResponseRecorder, error) {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if key != "" {
		req.Header.Set("Devflow-Session", key)
	}
	w := httptest.NewRecorder()
	err := e.disp.Dispatch(context.Background(), "api", w, req)
	return w, err
}

func (e *assemblyEnv) post(path, body, key string) (*httptest.ResponseRecorder, error) {
	return e.sendPath(context.Background(), path, body, key)
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (e *assemblyEnv) rpcWithContext(ctx context.Context, method string, params any, key string) (json.RawMessage, error) {
	message, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}
	w, err := e.sendPath(ctx, "/mcp", string(message), key)
	if err != nil {
		return nil, err
	}
	if w.Code != nethttp.StatusOK {
		return nil, fmt.Errorf("mcp status %d: %s", w.Code, w.Body.String())
	}
	var response rpcResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		return nil, fmt.Errorf("decode mcp response: %w (body %.300q)", err, w.Body.String())
	}
	if response.Error != nil {
		return nil, fmt.Errorf("mcp error %d: %s", response.Error.Code, response.Error.Message)
	}
	return response.Result, nil
}

func (e *assemblyEnv) rpc(method string, params any, key string) (json.RawMessage, error) {
	return e.rpcWithContext(context.Background(), method, params, key)
}

func bodyArgs(fields map[string]any) map[string]any {
	if fields == nil {
		fields = map[string]any{}
	}
	return map[string]any{"body": fields}
}

func (e *assemblyEnv) callToolRaw(name string, args any, key string) (string, bool, error) {
	return e.callToolRawWithContext(context.Background(), name, args, key)
}

func (e *assemblyEnv) callToolRawWithContext(ctx context.Context, name string, args any, key string) (string, bool, error) {
	raw, err := e.rpcWithContext(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, key)
	if err != nil {
		return "", false, err
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", false, fmt.Errorf("decode tool result: %w (raw %.300s)", err, raw)
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	return text, result.IsError, nil
}

func (e *assemblyEnv) callTool(name string, args map[string]any, key string) (string, bool) {
	e.t.Helper()
	text, isError, err := e.callToolRaw(name, args, key)
	e.noErr(err, "call "+name)
	return text, isError
}

func (e *assemblyEnv) toolCalls() []captureRecord {
	var out []captureRecord
	for _, record := range e.logs.snapshot() {
		if record.Module == ModuleName && record.Message == "tool call" {
			out = append(out, record)
		}
	}
	return out
}

func (e *assemblyEnv) lastToolCall() captureRecord {
	e.t.Helper()
	records := e.toolCalls()
	e.check(len(records) > 0, "no tool call log record")
	return records[len(records)-1]
}

func (e *assemblyEnv) checkToolLog(record captureRecord, session, project, tool, status, code string, canceled bool) {
	e.t.Helper()
	e.check(record.Level == slog.LevelInfo, "tool call log level = %s, want INFO", record.Level)
	want := map[string]string{
		"session": session,
		"project": project,
		"tool":    tool,
		"status":  status,
		"code":    code,
	}
	if canceled {
		want["canceled"] = "true"
	}
	e.check(len(record.Attrs) == len(want), "log attrs = %v, want keys %v", record.Attrs, keysOf(want))
	for key, value := range want {
		e.check(record.Attrs[key] == value, "log attr %q = %q, want %q (attrs %v)", key, record.Attrs[key], value, record.Attrs)
	}
}

func (e *assemblyEnv) checkToolLogAfter(before int, session, project, tool, status, code string, canceled bool) {
	e.t.Helper()
	records := e.toolCalls()
	e.check(len(records) == before+1, "tool call logs = %d, want %d", len(records), before+1)
	e.checkToolLog(records[len(records)-1], session, project, tool, status, code, canceled)
}

func (e *assemblyEnv) callCanceledTool(name, key string) {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan struct{}, 1)
	go func() {
		_, _, _ = e.callToolRawWithContext(ctx, name, bodyArgs(nil), key)
		result <- struct{}{}
	}()
	select {
	case <-e.waitStarted:
	case <-time.After(10 * time.Second):
		e.check(false, "wait tool did not start")
	}
	cancel()
	select {
	case <-result:
	case <-time.After(10 * time.Second):
		e.check(false, "canceled wait tool did not return")
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	return out
}

func (e *assemblyEnv) problemType(text string) (string, int) {
	e.t.Helper()
	var doc struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		e.check(false, "problem body %q is not JSON: %v", text, err)
	}
	return doc.Type, doc.Status
}

type problemDocument struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func (e *assemblyEnv) problem(text string) problemDocument {
	e.t.Helper()
	var doc problemDocument
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		e.check(false, "problem body %q is not JSON: %v", text, err)
	}
	return doc
}

func (e *assemblyEnv) requireProblem(text string, isError bool, wantType string, wantStatus int) problemDocument {
	e.t.Helper()
	e.check(isError, "tool call isError = false, want true: %s", text)
	doc := e.problem(text)
	e.check(doc.Type == wantType && doc.Status == wantStatus,
		"problem = (%q, %d), want (%q, %d) (detail %q)", doc.Type, doc.Status, wantType, wantStatus, doc.Detail)
	return doc
}

func (e *assemblyEnv) checkContains(text string, parts ...string) {
	e.t.Helper()
	for _, part := range parts {
		e.check(strings.Contains(text, part), "%q does not contain %q", text, part)
	}
}

type sessionToolOut struct {
	Name       string  `json:"name"`
	Project    *string `json:"project"`
	Directory  *string `json:"directory"`
	PeersTopic *string `json:"peers_topic"`
}

func (e *assemblyEnv) decodeSessionOut(text string) (sessionToolOut, map[string]json.RawMessage) {
	e.t.Helper()
	var out sessionToolOut
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		e.check(false, "session output %q is not JSON: %v", text, err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		e.check(false, "session output %q is not a JSON object: %v", text, err)
	}
	return out, raw
}

func (e *assemblyEnv) checkNullField(raw map[string]json.RawMessage, field string) {
	e.t.Helper()
	value, ok := raw[field]
	e.check(ok, "response is missing field %q: %v", field, raw)
	e.check(string(value) == "null", "response field %q = %s, want null", field, value)
}

func (e *assemblyEnv) checkAbsentField(raw map[string]json.RawMessage, field string) {
	e.t.Helper()
	_, ok := raw[field]
	e.check(!ok, "response has unexpected field %q: %v", field, raw)
}

func (e *assemblyEnv) setLocate(clone, project string) {
	e.ext.mu.Lock()
	e.ext.locateClone = clone
	e.ext.locateName = project
	e.ext.locateErr = nil
	e.ext.locateFn = nil
	e.ext.mu.Unlock()
}

func (e *assemblyEnv) locateCalls() []fakeLocateCall {
	e.ext.mu.Lock()
	defer e.ext.mu.Unlock()
	return append([]fakeLocateCall(nil), e.ext.locates...)
}

func (e *assemblyEnv) addCloneCalls() []fakeAddCloneCall {
	e.ext.mu.Lock()
	defer e.ext.mu.Unlock()
	return append([]fakeAddCloneCall(nil), e.ext.addClones...)
}

func localTime(at time.Time) string {
	return clock.Local(at).Format(time.RFC3339)
}

func (e *assemblyEnv) requireNameInUse(text string, isError bool, name string, at time.Time) problemDocument {
	e.t.Helper()
	doc := e.requireProblem(text, isError, "urn:devflow:name-in-use", 409)
	e.checkContains(doc.Detail, name, "takeover", localTime(at))
	return doc
}

func (e *assemblyEnv) dump() string {
	e.t.Helper()
	return dbtest.Dump(e.t, e.db)
}

func (e *assemblyEnv) decodeToolOut(text string) testToolOut {
	e.t.Helper()
	var out testToolOut
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		e.check(false, "tool output %q is not JSON: %v", text, err)
	}
	return out
}

// TestAssemblyInitializeAndToolsListWithoutKey checks that initialize and tools/list need no session key while tools require one.
func TestAssemblyInitializeAndToolsListWithoutKey(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		if _, err := env.rpc("initialize", map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "1"},
		}, ""); err != nil {
			env.check(false, "initialize without key: %v", err)
		}
		listRaw, err := env.rpc("tools/list", map[string]any{}, "")
		env.noErr(err, "tools/list without key")
		var list struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		env.noErr(json.Unmarshal(listRaw, &list), "decode tools/list")
		names := make(map[string]bool, len(list.Tools))
		for _, tool := range list.Tools {
			names[tool.Name] = true
		}
		for _, id := range testToolIDs {
			env.check(names[id.id], "tools/list is missing %q (got %v)", id.id, names)
		}
		env.check(len(env.toolCalls()) == 0, "initialize and tools/list wrote %d tool call logs, want 0", len(env.toolCalls()))

		text, isError := env.callTool("testtool.require", bodyArgs(nil), "")
		env.check(isError, "require without key isError = false, want true")
		typ, status := env.problemType(text)
		env.check(typ == "urn:devflow:no-session-key" && status == 401,
			"require without key problem = (%q, %d), want no-session-key 401", typ, status)
		records := env.toolCalls()
		env.check(len(records) == 1, "tool call logs = %d, want 1", len(records))
		env.checkToolLog(records[0], "not registered", "", "testtool.require", "401", "no-session-key", false)
	})
}

// TestAssemblySessionIdentity checks that two session identifiers resolve to their own sessions through the real assembly.
func TestAssemblySessionIdentity(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		env.seedSession("alpha", "SECRET-alpha-key-91fa", "acme/app")
		env.seedSession("beta", "SECRET-beta-key-4bd2", "other/repo")

		for _, row := range []struct {
			key     string
			session string
			project string
		}{
			{"SECRET-alpha-key-91fa", "alpha", "acme/app"},
			{"SECRET-beta-key-4bd2", "beta", "other/repo"},
			{"SECRET-alpha-key-91fa", "alpha", "acme/app"},
		} {
			text, isError := env.callTool("testtool.require", bodyArgs(nil), row.key)
			env.check(!isError, "require %s isError = true: %s", row.key, text)
			out := env.decodeToolOut(text)
			env.check(out.Session == row.session, "require %s session = %q, want %q", row.key, out.Session, row.session)
			env.checkToolLog(env.lastToolCall(), row.session, row.project, "testtool.require", "200", "", false)
		}
		env.check(len(env.toolCalls()) == 3, "tool call logs = %d, want 3", len(env.toolCalls()))
	})
}

// TestAssemblyLogFields checks every logged tool call attribute for success, failure, panic, rejected bodies and cancellation.
func TestAssemblyLogFields(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		alphaKey := "SECRET-alpha-key-2c77"
		noProjectKey := "SECRET-noproj-key-8e11"
		env.seedSession("alpha", alphaKey, "acme/app")
		env.seedSession("noproj", noProjectKey, "")
		env.project("other/repo")

		before := len(env.toolCalls())
		text, isError := env.callTool("testtool.project", bodyArgs(map[string]any{"project": "other/repo"}), alphaKey)
		env.check(!isError, "project explicit isError = true: %s", text)
		out := env.decodeToolOut(text)
		env.check(out.Session == "alpha" && out.Project == "other/repo",
			"project explicit output = %+v, want alpha other/repo", out)
		env.checkToolLogAfter(before, "alpha", "other/repo", "testtool.project", "200", "", false)

		before = len(env.toolCalls())
		text, isError = env.callTool("testtool.require", bodyArgs(nil), noProjectKey)
		env.check(!isError, "require without default project isError = true: %s", text)
		env.checkToolLogAfter(before, "noproj", "", "testtool.require", "200", "", false)

		before = len(env.toolCalls())
		text, isError = env.callTool("testtool.project", bodyArgs(nil), noProjectKey)
		env.check(isError, "project for session without default project isError = false")
		typ, status := env.problemType(text)
		env.check(typ == "urn:devflow:invalid-argument" && status == 400,
			"project without default problem = (%q, %d), want invalid-argument 400", typ, status)
		env.checkToolLogAfter(before, "noproj", "", "testtool.project", "400", "invalid-argument", false)

		before = len(env.toolCalls())
		text, isError = env.callTool("testtool.fail", bodyArgs(nil), alphaKey)
		env.check(isError, "fail tool isError = false")
		typ, status = env.problemType(text)
		env.check(typ == "urn:devflow:unknown-project" && status == 404,
			"fail tool problem = (%q, %d), want unknown-project 404", typ, status)
		env.checkToolLogAfter(before, "alpha", "acme/app", "testtool.fail", "404", "unknown-project", false)

		before = len(env.toolCalls())
		text, isError = env.callTool("testtool.plain", bodyArgs(nil), alphaKey)
		env.check(isError, "plain tool isError = false")
		typ, status = env.problemType(text)
		env.check(typ == "urn:devflow:internal" && status == 500,
			"plain tool problem = (%q, %d), want internal 500", typ, status)
		env.checkToolLogAfter(before, "alpha", "acme/app", "testtool.plain", "500", "internal", false)

		before = len(env.toolCalls())
		text, isError = env.callTool("testtool.panic", bodyArgs(nil), alphaKey)
		env.check(isError, "panic tool isError = false")
		typ, status = env.problemType(text)
		env.check(typ == "about:blank" && status == 500,
			"panic tool problem = (%q, %d), want about:blank 500", typ, status)
		env.checkToolLogAfter(before, "alpha", "acme/app", "testtool.panic", "500", "internal", false)

		before = len(env.toolCalls())
		text, isError = env.callTool("testtool.require", bodyArgs(map[string]any{"project": 7}), alphaKey)
		env.check(isError, "rejected body isError = false")
		typ, status = env.problemType(text)
		env.check(typ == "urn:devflow:invalid-argument" && status == 400,
			"rejected body problem = (%q, %d), want invalid-argument 400", typ, status)
		env.checkToolLogAfter(before, "not registered", "", "testtool.require", "400", "invalid-argument", false)

		before = len(env.toolCalls())
		env.callCanceledTool("testtool.wait", alphaKey)
		env.checkToolLogAfter(before, "alpha", "acme/app", "testtool.wait", "500", "internal", true)
	})
}

// TestAssemblyResponsePreservation checks that wrapping derived responses preserves status, headers and body and writes no tool call log without a non-empty operation ID.
func TestAssemblyResponsePreservation(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		env.seedSession("alpha", "SECRET-alpha-key-6a09", "acme/app")

		w, err := env.post("/api/v1/testtool/forward", "", "SECRET-alpha-key-6a09")
		env.noErr(err, "forward success")
		env.check(w.Code == 201, "forward success status = %d, want 201", w.Code)
		env.check(w.Header().Get("X-Echo") == "preserved", "forward success X-Echo = %q, want preserved", w.Header().Get("X-Echo"))
		env.check(w.Body.String() == `{"hello":"world"}`, "forward success body = %q", w.Body.String())
		env.check(len(env.toolCalls()) == 0, "tool call logs after forward = %d, want 0", len(env.toolCalls()))
		if at, online := env.svc.lastCall("SECRET-alpha-key-6a09"); !at.IsZero() || online {
			env.check(false, "forward without Require recorded lastCall = (%v, %v), want zero false", at, online)
		}

		req := httptest.NewRequest("POST", "/api/v1/testtool/forward", nil)
		req.Header.Set("Devflow-Session", "SECRET-alpha-key-6a09")
		req.Header.Set("X-Echo-Mode", "problem")
		w2 := httptest.NewRecorder()
		env.noErr(env.disp.Dispatch(context.Background(), "api", w2, req), "forward problem")
		env.check(w2.Code == 409, "forward problem status = %d, want 409", w2.Code)
		env.check(w2.Header().Get("X-Echo") == "preserved", "forward problem X-Echo = %q, want preserved", w2.Header().Get("X-Echo"))
		env.check(w2.Body.String() == `{"type":"urn:devflow:name-in-use","title":"Conflict","status":409,"detail":"name is already in use"}`,
			"forward problem body = %q", w2.Body.String())
		env.check(len(env.toolCalls()) == 0, "tool call logs after forward problem = %d, want 0", len(env.toolCalls()))
		if at, online := env.svc.lastCall("SECRET-alpha-key-6a09"); !at.IsZero() || online {
			env.check(false, "forward problem recorded lastCall = (%v, %v), want zero false", at, online)
		}
	})
}

// TestAssemblyNoOperationIDToolCalls checks that derived requests on a plain route or an empty-ID operation write no tool call log and record no successful call.
func TestAssemblyNoOperationIDToolCalls(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		alphaKey := "SECRET-alpha-key-8b41"
		env.seedSession("alpha", alphaKey, "acme/app")

		w, err := env.post("/api/v1/testtool/forward-plain-require", "", alphaKey)
		env.noErr(err, "forward plain require")
		env.check(w.Code == 200, "forward plain require status = %d, want 200", w.Code)
		env.check(env.decodeToolOut(w.Body.String()).Session == "alpha", "forward plain require session = %q, want alpha", w.Body.String())
		env.check(len(env.toolCalls()) == 0, "plain derived request wrote %d tool call logs, want 0", len(env.toolCalls()))
		if at, online := env.svc.lastCall(alphaKey); !at.IsZero() || online {
			env.check(false, "plain derived request recorded lastCall = (%v, %v), want zero false", at, online)
		}

		w, err = env.post("/api/v1/testtool/forward-empty-id", "", alphaKey)
		env.noErr(err, "forward empty ID operation")
		env.check(w.Code == 200, "forward empty ID operation status = %d, want 200", w.Code)
		env.check(env.decodeToolOut(w.Body.String()).Session == "alpha", "forward empty ID operation session = %q, want alpha", w.Body.String())
		env.check(len(env.toolCalls()) == 0, "empty operation ID derived request wrote %d tool call logs, want 0", len(env.toolCalls()))
		if at, online := env.svc.lastCall(alphaKey); !at.IsZero() || online {
			env.check(false, "empty operation ID derived request recorded lastCall = (%v, %v), want zero false", at, online)
		}
	})
}

// TestAssemblyLogsNeverContainIdentifier checks that no log record includes a registered, missing or displaced session key.
func TestAssemblyLogsNeverContainIdentifier(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		registeredKey := "SECRET-IDENTIFIER-7f3a-9c21"
		missingKey := "SECRET-IDENTIFIER-fresh-55de"
		displacedKey := "SECRET-IDENTIFIER-old-66ef"
		alphaID := env.seedSession("alpha", registeredKey, "acme/app")
		env.noErr(insertDisplacedRow(env.db, displacedKey, alphaID, env.clock.Now()), "insert displaced key")

		env.callTool("testtool.require", bodyArgs(nil), registeredKey)
		text, isError := env.callTool("testtool.plain", bodyArgs(nil), registeredKey)
		env.check(isError, "plain tool isError = false: %s", text)
		text, isError = env.callTool("testtool.fail", bodyArgs(nil), registeredKey)
		env.check(isError, "fail tool isError = false: %s", text)
		text, isError = env.callTool("testtool.require", bodyArgs(map[string]any{"project": 7}), registeredKey)
		env.check(isError, "rejected body isError = false: %s", text)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), missingKey)
		env.check(isError, "missing-key tool isError = false: %s", text)
		text, isError = env.callTool("testtool.panic", bodyArgs(nil), registeredKey)
		env.check(isError, "panic tool isError = false: %s", text)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), displacedKey)
		env.check(isError, "displaced-key tool isError = false: %s", text)
		env.callCanceledTool("testtool.wait", registeredKey)

		for _, record := range env.logs.snapshot() {
			rendered := fmt.Sprintf("%s %s %s %v", record.Module, record.Level, record.Message, record.Attrs)
			for _, key := range []string{registeredKey, missingKey, displacedKey} {
				env.check(!strings.Contains(rendered, key), "log contains identifier %q: %s", key, rendered)
			}
		}
	})
}

// TestAssemblyUnregisteredCallHasNoErrorLog checks that an unregistered call logs no error-level record.
func TestAssemblyUnregisteredCallHasNoErrorLog(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		env.seedSession("alpha", "SECRET-alpha-key-13c4", "acme/app")
		env.logs.reset()

		text, isError := env.callTool("testtool.require", bodyArgs(nil), "SECRET-missing-key-8f6b")
		env.check(isError, "unregistered require isError = false")
		typ, status := env.problemType(text)
		env.check(typ == "urn:devflow:not-registered" && status == 401,
			"unregistered require problem = (%q, %d), want not-registered 401", typ, status)

		for _, record := range env.logs.snapshot() {
			env.check(record.Level < slog.LevelError,
				"unregistered call logged %s record from %q: %q %v", record.Level, record.Module, record.Message, record.Attrs)
		}
		records := env.toolCalls()
		env.check(len(records) == 1, "tool call logs = %d, want 1", len(records))
		env.checkToolLog(records[0], "not registered", "", "testtool.require", "401", "not-registered", false)
	})
}

// TestAssemblyPlaceholderHeader checks that an unset environment placeholder header is treated as missing.
func TestAssemblyPlaceholderHeader(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		text, isError := env.callTool("testtool.require", bodyArgs(nil), "${DEVFLOW_SESSION}")
		env.check(isError, "placeholder require isError = false: %s", text)
		typ, status := env.problemType(text)
		env.check(typ == "urn:devflow:no-session-key" && status == 401,
			"placeholder require problem = (%q, %d), want no-session-key 401", typ, status)
		records := env.toolCalls()
		env.check(len(records) == 1, "tool call logs = %d, want 1", len(records))
		env.checkToolLog(records[0], "not registered", "", "testtool.require", "401", "no-session-key", false)
	})
}

func schemaRequires(schema map[string]any, name string) bool {
	values, ok := schema["required"].([]any)
	if !ok {
		return false
	}
	for _, value := range values {
		if text, ok := value.(string); ok && text == name {
			return true
		}
	}
	return false
}

// TestAssemblySessionToolsList checks that both session tools appear in the MCP
// tool list with their parameters in the body object.
func TestAssemblySessionToolsList(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		listRaw, err := env.rpc("tools/list", map[string]any{}, "")
		env.noErr(err, "tools/list")
		var list struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		}
		env.noErr(json.Unmarshal(listRaw, &list), "decode tools/list")
		byName := make(map[string]map[string]any, len(list.Tools))
		for _, tool := range list.Tools {
			byName[tool.Name] = tool.InputSchema
		}
		cases := []struct {
			tool     string
			fields   []string
			required []string
		}{
			{"session.register", []string{"name", "directory", "project", "takeover", "peers_address"}, []string{"name"}},
			{"session.rename", []string{"to", "from", "directory", "project", "takeover", "peers_address"}, []string{"to"}},
		}
		for _, tc := range cases {
			schema, ok := byName[tc.tool]
			env.check(ok, "tools/list is missing %q", tc.tool)
			props, ok := schema["properties"].(map[string]any)
			env.check(ok, "%s input schema has no properties: %v", tc.tool, schema)
			env.check(len(props) == 1, "%s top-level properties = %v, want only body", tc.tool, props)
			env.check(schemaRequires(schema, "body"), "%s top-level required = %v, want body", tc.tool, schema["required"])
			body, ok := props["body"].(map[string]any)
			env.check(ok, "%s has no body property: %v", tc.tool, props)
			bodyProps, ok := body["properties"].(map[string]any)
			env.check(ok, "%s body schema has no properties: %v", tc.tool, body)
			for _, field := range tc.fields {
				_, present := bodyProps[field]
				env.check(present, "%s body is missing field %q: %v", tc.tool, field, bodyProps)
			}
			for _, field := range tc.required {
				env.check(schemaRequires(body, field), "%s body required = %v, want %q", tc.tool, body["required"], field)
			}
		}
	})
}

// TestAssemblySessionToolsRegistration checks registration, takeover, renamed
// calls, subdirectory registration and registration without a project through MCP.
func TestAssemblySessionToolsRegistration(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		key1 := "key-engineer-1-start"
		key2 := "key-engineer-1-resume"

		text, isError := env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1"}), key1)
		env.check(!isError, "register engineer-1 failed: %s", text)
		out, raw := env.decodeSessionOut(text)
		env.check(out.Name == "engineer-1", "registered name = %q, want engineer-1", out.Name)
		env.checkNullField(raw, "project")
		env.checkNullField(raw, "directory")
		env.checkAbsentField(raw, "peers_topic")

		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		env.check(!isError, "require after register failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-1", "require session = %q, want engineer-1", env.decodeToolOut(text).Session)

		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1", "takeover": true}), key2)
		env.check(!isError, "takeover register failed: %s", text)
		out, raw = env.decodeSessionOut(text)
		env.check(out.Name == "engineer-1", "takeover name = %q, want engineer-1", out.Name)
		env.checkNullField(raw, "project")
		env.checkNullField(raw, "directory")

		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		doc := env.requireProblem(text, isError, "urn:devflow:taken-over", 410)
		env.checkContains(doc.Detail, "engineer-1")
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key2)
		env.check(!isError, "require after takeover failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-1", "takeover session = %q, want engineer-1", env.decodeToolOut(text).Session)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "engineer-9"}), key2)
		env.check(!isError, "rename failed: %s", text)
		out, raw = env.decodeSessionOut(text)
		env.check(out.Name == "engineer-9", "renamed name = %q, want engineer-9", out.Name)
		env.checkNullField(raw, "project")
		env.checkNullField(raw, "directory")
		env.checkAbsentField(raw, "peers_topic")
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key2)
		env.check(!isError, "require after rename failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-9", "session after rename = %q, want engineer-9", env.decodeToolOut(text).Session)

		project := env.project("Acme/App")
		env.setLocate("/clones/app", "acme/app")
		key3 := "key-engineer-2"
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{
			"name": "engineer-2", "directory": "/repos/app/sub", "project": "ACME/APP",
		}), key3)
		env.check(!isError, "subdirectory register failed: %s", text)
		out, _ = env.decodeSessionOut(text)
		env.check(out.Name == "engineer-2", "subdirectory name = %q, want engineer-2", out.Name)
		env.check(out.Project != nil && *out.Project == "Acme/App", "subdirectory project = %v, want Acme/App", out.Project)
		env.check(out.Directory != nil && *out.Directory == "/repos/app/sub", "subdirectory directory = %v, want /repos/app/sub", out.Directory)
		clones := env.addCloneCalls()
		env.check(len(clones) == 1 && clones[0].ID == project.ID && clones[0].Clone == "/clones/app",
			"AddClone calls = %+v, want project %d clone /clones/app", clones, project.ID)

		text, isError = env.callTool("testtool.project", bodyArgs(nil), key3)
		env.check(!isError, "project tool failed: %s", text)
		toolOut := env.decodeToolOut(text)
		env.check(toolOut.Session == "engineer-2" && toolOut.Project == "Acme/App",
			"project tool output = %+v, want engineer-2 Acme/App", toolOut)

		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "solo"}), "key-solo")
		env.check(!isError, "register without project failed: %s", text)
		out, raw = env.decodeSessionOut(text)
		env.check(out.Name == "solo", "no-project name = %q, want solo", out.Name)
		env.checkNullField(raw, "project")
		env.checkNullField(raw, "directory")
	})
}

// TestAssemblySessionToolsPeersTopic checks peers_topic in MCP responses when
// a topic source is attached, and omission when it returns an empty topic.
func TestAssemblySessionToolsPeersTopic(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		const topic = "devflow-0123456789abcdef"
		src := newFakeTopicSource(topic)
		env.svc.topicSource = src

		text, isError := env.callTool("session.register", bodyArgs(map[string]any{
			"name": "engineer-1", "peers_address": "peer address",
		}), "key-peer-1")
		env.check(!isError, "register engineer-1 failed: %s", text)
		out, raw := env.decodeSessionOut(text)
		env.check(out.PeersTopic != nil && *out.PeersTopic == topic,
			"register peers_topic = %v, want %q", out.PeersTopic, topic)
		if _, ok := raw["peers_topic"]; !ok {
			env.check(false, "register response is missing peers_topic: %v", raw)
		}
		env.check(src.callCount() == 1, "Topic calls after register = %d, want 1", src.callCount())

		src.setTopic("")
		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "engineer-9"}), "key-peer-1")
		env.check(!isError, "rename failed: %s", text)
		out, raw = env.decodeSessionOut(text)
		env.check(out.PeersTopic == nil, "rename peers_topic = %v, want omitted", out.PeersTopic)
		env.checkAbsentField(raw, "peers_topic")
		env.check(src.callCount() == 2, "Topic calls after rename = %d, want 2", src.callCount())
	})
}

// TestAssemblySessionOnlineRules checks name-in-use timing, the 30-minute
// boundary, takeover and registration after the online window through MCP.
func TestAssemblySessionOnlineRules(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		start := env.clock.Now()
		key1 := "key-online-1"
		key2 := "key-online-2"

		text, isError := env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1"}), key1)
		env.check(!isError, "register engineer-1 failed: %s", text)

		env.clock.Advance(10 * time.Minute)
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1"}), key2)
		env.requireNameInUse(text, isError, "engineer-1", start)

		env.clock.Advance(10 * time.Minute)
		refreshedAt := env.clock.Now()
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		env.check(!isError, "refresh call failed: %s", text)

		env.clock.Advance(20 * time.Minute)
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1"}), key2)
		detail := env.requireNameInUse(text, isError, "engineer-1", refreshedAt)
		env.check(!strings.Contains(detail.Detail, localTime(start)),
			"name-in-use detail uses the registration time %q instead of the refreshed call time: %q", localTime(start), detail.Detail)

		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1", "takeover": true}), key2)
		env.check(!isError, "takeover register failed: %s", text)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		env.requireProblem(text, isError, "urn:devflow:taken-over", 410)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key2)
		env.check(!isError, "require after takeover failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-1", "takeover session = %q, want engineer-1", env.decodeToolOut(text).Session)

		key3 := "key-online-3"
		key4 := "key-online-4"
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-2"}), key3)
		env.check(!isError, "register engineer-2 failed: %s", text)
		env.clock.Advance(30 * time.Minute)
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-2"}), key4)
		env.check(!isError, "register after 30 minutes without takeover failed: %s", text)
		out, _ := env.decodeSessionOut(text)
		env.check(out.Name == "engineer-2", "reclaimed name = %q, want engineer-2", out.Name)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key3)
		env.requireProblem(text, isError, "urn:devflow:taken-over", 410)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key4)
		env.check(!isError, "require after offline reclaim failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-2", "reclaimed session = %q, want engineer-2", env.decodeToolOut(text).Session)
	})
}

// TestAssemblySessionRenameFromOnlineRules checks the same online rules for
// session.rename carrying from.
func TestAssemblySessionRenameFromOnlineRules(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		start := env.clock.Now()
		key1 := "key-rename-1"
		key2 := "key-rename-2"

		text, isError := env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1"}), key1)
		env.check(!isError, "register engineer-1 failed: %s", text)

		env.clock.Advance(10 * time.Minute)
		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "engineer-9", "from": "engineer-1"}), key2)
		env.requireNameInUse(text, isError, "engineer-1", start)

		env.clock.Advance(10 * time.Minute)
		refreshedAt := env.clock.Now()
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		env.check(!isError, "refresh call failed: %s", text)

		env.clock.Advance(20 * time.Minute)
		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "engineer-9", "from": "engineer-1"}), key2)
		detail := env.requireNameInUse(text, isError, "engineer-1", refreshedAt)
		env.check(!strings.Contains(detail.Detail, localTime(start)),
			"rename name-in-use detail uses the registration time %q instead of the refreshed call time: %q", localTime(start), detail.Detail)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "engineer-9", "from": "engineer-1", "takeover": true}), key2)
		env.check(!isError, "rename takeover failed: %s", text)
		out, _ := env.decodeSessionOut(text)
		env.check(out.Name == "engineer-9", "renamed name = %q, want engineer-9", out.Name)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		env.requireProblem(text, isError, "urn:devflow:taken-over", 410)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key2)
		env.check(!isError, "require after rename takeover failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-9", "session after rename takeover = %q, want engineer-9", env.decodeToolOut(text).Session)

		key3 := "key-rename-3"
		key4 := "key-rename-4"
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-old"}), key3)
		env.check(!isError, "register engineer-old failed: %s", text)
		env.clock.Advance(30 * time.Minute)
		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "engineer-new", "from": "engineer-old"}), key4)
		env.check(!isError, "rename after 30 minutes without takeover failed: %s", text)
		out, _ = env.decodeSessionOut(text)
		env.check(out.Name == "engineer-new", "reclaimed rename name = %q, want engineer-new", out.Name)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key3)
		env.requireProblem(text, isError, "urn:devflow:taken-over", 410)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key4)
		env.check(!isError, "require after offline rename reclaim failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-new", "reclaimed renamed session = %q, want engineer-new", env.decodeToolOut(text).Session)
	})
}

// TestAssemblySessionTakeoverFalse checks that explicit takeover false through
// MCP rejects an online name for both tools and still allows rename without from.
func TestAssemblySessionTakeoverFalse(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		start := env.clock.Now()
		key1 := "key-false-1"
		key2 := "key-false-2"

		text, isError := env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1"}), key1)
		env.check(!isError, "register engineer-1 failed: %s", text)

		env.clock.Advance(10 * time.Minute)
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{
			"name": "engineer-1", "takeover": false,
		}), key2)
		env.requireNameInUse(text, isError, "engineer-1", start)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{
			"to": "engineer-9", "from": "engineer-1", "takeover": false,
		}), key2)
		env.requireNameInUse(text, isError, "engineer-1", start)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{
			"to": "engineer-9", "takeover": false,
		}), key1)
		env.check(!isError, "rename without from with takeover false failed: %s", text)
		out, _ := env.decodeSessionOut(text)
		env.check(out.Name == "engineer-9", "renamed name = %q, want engineer-9", out.Name)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		env.check(!isError, "require after rename failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-9", "session after rename = %q, want engineer-9", env.decodeToolOut(text).Session)
	})
}

// TestAssemblySessionTakenOverDetail checks the taken-over detail through a
// test tool and rename without from, including the displacer's new name and recovery.
func TestAssemblySessionTakenOverDetail(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		key1 := "key-taken-1"
		key2 := "key-taken-2"

		text, isError := env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1"}), key1)
		env.check(!isError, "register engineer-1 failed: %s", text)
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "engineer-1", "takeover": true}), key2)
		env.check(!isError, "takeover register failed: %s", text)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "whatever"}), key1)
		doc := env.requireProblem(text, isError, "urn:devflow:taken-over", 410)
		env.checkContains(doc.Detail, "engineer-1", "shut it down first without renaming it", "explicitly take over", "takeover true",
			"register again", "session.rename using from and takeover", "with from set to this name")

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "engineer-9"}), key2)
		env.check(!isError, "displacer rename failed: %s", text)

		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		doc = env.requireProblem(text, isError, "urn:devflow:taken-over", 410)
		env.checkContains(doc.Detail, "engineer-9", "shut it down first without renaming it", "explicitly take over", "takeover true",
			"register again", "session.rename using from and takeover", "with from set to this name")
		env.check(!strings.Contains(doc.Detail, "engineer-1"),
			"taken-over detail still has the displaced name engineer-1: %q", doc.Detail)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{
			"to": "engineer-1", "from": "engineer-9", "takeover": true,
		}), key1)
		env.check(!isError, "recovery rename failed: %s", text)
		out, _ := env.decodeSessionOut(text)
		env.check(out.Name == "engineer-1", "recovered name = %q, want engineer-1", out.Name)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key1)
		env.check(!isError, "require after recovery failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "engineer-1", "recovered session = %q, want engineer-1", env.decodeToolOut(text).Session)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), key2)
		env.checkContains(env.requireProblem(text, isError, "urn:devflow:taken-over", 410).Detail, "engineer-1")
	})
}

// TestAssemblySessionToolLogs checks the tool call log for successful and failed
// session tools, including the renamed name and the unregistered label.
func TestAssemblySessionToolLogs(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		env.project("acme/app")
		env.setLocate("/clones/app", "acme/app")
		peersAddress := "SECRET-PEERS-ADDRESS-4c1d"
		key1 := "key-log-1"
		text, isError := env.callTool("session.register", bodyArgs(map[string]any{
			"name": "engineer-1", "directory": "/repos/app", "project": "acme/app", "peers_address": peersAddress,
		}), key1)
		env.check(!isError, "register with project failed: %s", text)
		_, raw := env.decodeSessionOut(text)
		env.checkAbsentField(raw, "peers_topic")
		env.checkToolLog(env.lastToolCall(), "engineer-1", "acme/app", "session.register", "200", "", false)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "engineer-9"}), key1)
		env.check(!isError, "rename failed: %s", text)
		env.checkToolLog(env.lastToolCall(), "engineer-9", "acme/app", "session.rename", "200", "", false)

		key2 := "key-log-2"
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "solo"}), key2)
		env.check(!isError, "register solo failed: %s", text)
		env.checkToolLog(env.lastToolCall(), "solo", "", "session.register", "200", "", false)

		text, isError = env.callTool("session.register", bodyArgs(nil), key2)
		doc := env.requireProblem(text, isError, "urn:devflow:invalid-argument", 400)
		env.checkContains(doc.Detail, "name")
		env.checkToolLog(env.lastToolCall(), "not registered", "", "session.register", "400", "invalid-argument", false)

		text, isError = env.callTool("session.rename", bodyArgs(nil), key2)
		doc = env.requireProblem(text, isError, "urn:devflow:invalid-argument", 400)
		env.checkContains(doc.Detail, "to cannot be empty")
		env.checkToolLog(env.lastToolCall(), "not registered", "", "session.rename", "400", "invalid-argument", false)

		key3 := "key-log-3"
		text, isError = env.callTool("session.register", bodyArgs(map[string]any{"name": "solo"}), key3)
		env.requireProblem(text, isError, "urn:devflow:name-in-use", 409)
		env.checkToolLog(env.lastToolCall(), "not registered", "", "session.register", "409", "name-in-use", false)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{"to": "x", "from": "missing"}), key3)
		env.requireProblem(text, isError, "urn:devflow:unknown-session", 404)
		env.checkToolLog(env.lastToolCall(), "not registered", "", "session.rename", "404", "unknown-session", false)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{
			"to": "engineer-9", "peers_address": "SECRET-PEERS-BAD\nADDRESS",
		}), key1)
		doc = env.requireProblem(text, isError, "urn:devflow:invalid-argument", 400)
		env.checkContains(doc.Detail, "peers_address")
		env.check(!strings.Contains(doc.Detail, "SECRET-PEERS-BAD"), "problem detail echoes peers_address: %q", doc.Detail)
		env.checkToolLog(env.lastToolCall(), "not registered", "", "session.rename", "400", "invalid-argument", false)

		for _, record := range env.logs.snapshot() {
			rendered := fmt.Sprintf("%s %s %s %v", record.Module, record.Level, record.Message, record.Attrs)
			for _, secret := range []string{peersAddress, "SECRET-PEERS-BAD"} {
				env.check(!strings.Contains(rendered, secret), "log contains peers address %q: %s", secret, rendered)
			}
		}
	})
}

// TestAssemblySessionBadTakeoverType checks that a non-boolean takeover is
// refused with 400 by the request binding before the handler or Locate runs.
func TestAssemblySessionBadTakeoverType(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		env.project("acme/app")
		env.setLocate("/clones/app", "acme/app")
		before := env.dump()

		text, isError := env.callTool("session.register", bodyArgs(map[string]any{
			"name": "engineer-1", "directory": "/repos/app", "project": "acme/app", "takeover": "yes",
		}), "key-bad-1")
		env.requireProblem(text, isError, "urn:devflow:invalid-argument", 400)

		text, isError = env.callTool("session.rename", bodyArgs(map[string]any{
			"to": "new", "from": "old", "directory": "/repos/app", "project": "acme/app", "takeover": "yes",
		}), "key-bad-2")
		env.requireProblem(text, isError, "urn:devflow:invalid-argument", 400)

		env.check(len(env.locateCalls()) == 0, "Locate calls = %d, want 0 for rejected bodies", len(env.locateCalls()))
		env.check(env.dump() == before, "database changed after rejected takeover bodies")
	})
}
