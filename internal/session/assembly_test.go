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
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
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
	Project string `json:"project" description:"项目全名"`
}

type testToolOut struct {
	Session string `json:"session" required:"true" description:"会话名"`
	Project string `json:"project" required:"true" description:"项目全名"`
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
			id.id, "POST", id.path, "测试工具", "测试工具",
			&speedhttp.RequestBody{MediaType: "application/json", Required: true, Description: "参数"},
			speedhttp.Failures(apperr.Responses(), speedhttp.Response{Status: 200, Description: "成功"}),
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
						return apperr.New(apperr.UnknownProject, "项目没有登记")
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
			endpoint.Route("POST", "/api/v1/testtool/echo", func(c *gin.Context) {
				c.Header("X-Echo", "preserved")
				if c.GetHeader("X-Echo-Mode") == "problem" {
					c.Data(409, "application/problem+json",
						[]byte(`{"type":"urn:devflow:name-in-use","title":"Conflict","status":409,"detail":"名字已被占用"}`))
					return
				}
				c.JSON(201, map[string]string{"hello": "world"})
			})
			endpoint.Route("POST", "/api/v1/testtool/forward", func(c *gin.Context) {
				req := httptest.NewRequest("POST", "/api/v1/testtool/echo", nil)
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
			})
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
		env.checkToolLog(records[0], "没有登记", "", "testtool.require", "401", "no-session-key", false)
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
		env.checkToolLogAfter(before, "没有登记", "", "testtool.require", "400", "invalid-argument", false)

		before = len(env.toolCalls())
		env.callCanceledTool("testtool.wait", alphaKey)
		env.checkToolLogAfter(before, "alpha", "acme/app", "testtool.wait", "500", "internal", true)
	})
}

// TestAssemblyResponsePreservation checks that wrapping derived responses preserves status, headers and body.
func TestAssemblyResponsePreservation(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		env.seedSession("alpha", "SECRET-alpha-key-6a09", "acme/app")

		w, err := env.post("/api/v1/testtool/forward", "", "SECRET-alpha-key-6a09")
		env.noErr(err, "forward success")
		env.check(w.Code == 201, "forward success status = %d, want 201", w.Code)
		env.check(w.Header().Get("X-Echo") == "preserved", "forward success X-Echo = %q, want preserved", w.Header().Get("X-Echo"))
		env.check(w.Body.String() == `{"hello":"world"}`, "forward success body = %q", w.Body.String())
		records := env.toolCalls()
		env.check(len(records) == 1, "tool call logs after forward = %d, want 1", len(records))
		env.checkToolLog(records[0], "没有登记", "", "testtool.echo", "201", "", false)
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
		env.check(w2.Body.String() == `{"type":"urn:devflow:name-in-use","title":"Conflict","status":409,"detail":"名字已被占用"}`,
			"forward problem body = %q", w2.Body.String())
		records = env.toolCalls()
		env.check(len(records) == 2, "tool call logs after forward problem = %d, want 2", len(records))
		env.checkToolLog(records[1], "没有登记", "", "testtool.echo", "409", "name-in-use", false)
		if at, online := env.svc.lastCall("SECRET-alpha-key-6a09"); !at.IsZero() || online {
			env.check(false, "forward problem recorded lastCall = (%v, %v), want zero false", at, online)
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
		env.checkToolLog(records[0], "没有登记", "", "testtool.require", "401", "not-registered", false)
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
		env.checkToolLog(records[0], "没有登记", "", "testtool.require", "401", "no-session-key", false)
	})
}
