package session

import (
	"context"
	"encoding/json"
	"fmt"
	nethttp "net/http"
	"os"
	"path/filepath"
	"strconv"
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
	"github.com/vislake/speed/pkg/mcp"
	"github.com/vislake/speed/pkg/mcp/events"
	"github.com/vislake/speed/pkg/mcp/eventsclient"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const (
	guardReplayModuleName  = "test-guard-events"
	guardReplayEventName   = "test.notice"
	guardReplayOperationID = "test.guard.state"
	guardReplayPath        = "/guard/state"
	guardReplayRoutePath   = "/api/v1/guard/state"
)

type guardRequestRecord struct {
	method      string
	path        string
	wrapped     bool
	key         string
	guardEvent  string
	guardMarked bool
}

type guardHandlerRecord struct {
	operation   string
	session     string
	err         string
	guardEvent  string
	guardMarked bool
}

type guardProbe struct {
	mu       sync.Mutex
	requests []guardRequestRecord
	handlers []guardHandlerRecord
	arrived  chan struct{}
}

func newGuardProbe() *guardProbe {
	return &guardProbe{arrived: make(chan struct{}, 8)}
}

func (p *guardProbe) noteRequest(record guardRequestRecord) {
	p.mu.Lock()
	p.requests = append(p.requests, record)
	p.mu.Unlock()
}

func (p *guardProbe) noteHandler(record guardHandlerRecord) {
	p.mu.Lock()
	p.handlers = append(p.handlers, record)
	p.mu.Unlock()
	p.arrived <- struct{}{}
}

func (p *guardProbe) snapshot() ([]guardRequestRecord, []guardHandlerRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]guardRequestRecord(nil), p.requests...),
		append([]guardHandlerRecord(nil), p.handlers...)
}

func (p *guardProbe) wait(t *testing.T, want int) ([]guardRequestRecord, []guardHandlerRecord) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		requests, handlers := p.snapshot()
		if len(requests) >= want && len(handlers) >= want {
			return requests, handlers
		}
		select {
		case <-p.arrived:
		case <-timeout.C:
			t.Fatalf("guard handler calls = %d (requests %d), want %d", len(handlers), len(requests), want)
			return nil, nil
		}
	}
}

type guardEventSource struct {
	opened chan *guardTestStream
}

func newGuardEventSource() *guardEventSource {
	return &guardEventSource{opened: make(chan *guardTestStream, 1)}
}

func (s *guardEventSource) Open(context.Context, events.Caller, json.RawMessage) (events.Stream, error) {
	stream := newGuardTestStream()
	s.opened <- stream
	return stream, nil
}

type guardTestStream struct {
	mu             sync.Mutex
	recheck        chan struct{}
	recheckPending bool
	changed        chan struct{}
	closed         chan struct{}
	closeOnce      sync.Once
}

func newGuardTestStream() *guardTestStream {
	return &guardTestStream{
		changed: make(chan struct{}),
		closed:  make(chan struct{}),
	}
}

func (s *guardTestStream) Latest(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "0", nil
}

func (s *guardTestStream) Read(ctx context.Context, _ string, _ time.Time) (events.Page, error) {
	if err := ctx.Err(); err != nil {
		return events.Page{}, err
	}
	return events.Page{Cursor: "0"}, nil
}

func (s *guardTestStream) Changed() <-chan struct{} {
	return s.changed
}

func (s *guardTestStream) Recheck() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recheckPending {
		s.recheckPending = false
		channel := make(chan struct{})
		close(channel)
		return channel
	}
	if s.recheck == nil {
		s.recheck = make(chan struct{})
	}
	return s.recheck
}

func (s *guardTestStream) triggerRecheck() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recheck == nil {
		s.recheckPending = true
		return
	}
	close(s.recheck)
	s.recheck = nil
}

func (s *guardTestStream) Close() {
	s.closeOnce.Do(func() {
		close(s.closed)
	})
}

type guardReplayOutput struct {
	Session string `json:"session" required:"true" description:"Current session name"`
}

type guardReplayRuntime struct {
	db  *gorm.DB
	svc Service
}

type guardReplayModule struct {
	probe  *guardProbe
	source *guardEventSource
	op     speedhttp.Operation[struct{}, guardReplayOutput]
	spec   speedhttp.Spec
}

func newGuardReplayModule(t *testing.T, probe *guardProbe, source *guardEventSource) *guardReplayModule {
	t.Helper()
	op := speedhttp.NewOperation[struct{}, guardReplayOutput](
		guardReplayOperationID,
		"GET",
		guardReplayPath,
		"Check the session guard",
		"Read-only session guard used by the guard replay test.",
		nil,
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      200,
			Description: "The session may subscribe",
			Body:        &speedhttp.Body{MediaType: "application/json"},
		}),
		speedhttp.Public(),
	)
	doc, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{op})
	if err != nil {
		t.Fatalf("generate guard spec: %v", err)
	}
	return &guardReplayModule{
		probe:  probe,
		source: source,
		op:     op,
		spec: speedhttp.Spec{
			Endpoint: "api",
			Prefix:   "api",
			Version:  "v1",
			Document: doc,
		},
	}
}

func (m *guardReplayModule) module() core.Module {
	typ := events.Type{
		Name:        guardReplayEventName,
		Title:       "Test notice",
		Description: "A test notice guarded by the session guard operation.",
		Servers:     []string{"devflow"},
		Arguments:   json.RawMessage(`{"type":"object"}`),
		Payload:     json.RawMessage(`{"type":"object","properties":{"n":{"type":"number"}}}`),
		Guard:       guardReplayOperationID,
	}
	return core.Module{
		Name: guardReplayModuleName,
		Requires: []core.Requirement{
			{Token: (*db.Database)(nil)},
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*Service)(nil)},
			{Token: (*events.Registry)(nil)},
		},
		Resources: []any{
			typ,
			speedhttp.Operations{m.op},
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
			return &guardReplayRuntime{db: database.DB(), svc: svc}, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			rt, ok := instance.(*guardReplayRuntime)
			if !ok || rt == nil {
				return nil
			}
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			endpoint, err := router.Endpoint("api")
			if err != nil {
				return err
			}
			handler := m.op.Handle(apperr.Handler(func(ctx context.Context, _ struct{}) (guardReplayOutput, error) {
				var out guardReplayOutput
				readErr := dbtx.Read(ctx, rt.db, func(tx *gorm.DB) error {
					caller, requireErr := rt.svc.Require(ctx, tx)
					if requireErr != nil {
						return requireErr
					}
					out.Session = caller.Session.Name
					return nil
				})
				guardEvent, guardMarked := mcp.GuardCheckOf(ctx)
				operation, _ := speedhttp.OperationOf(ctx)
				errText := ""
				if readErr != nil {
					errText = readErr.Error()
				}
				m.probe.noteHandler(guardHandlerRecord{
					operation:   operation,
					session:     out.Session,
					err:         errText,
					guardEvent:  guardEvent,
					guardMarked: guardMarked,
				})
				return out, readErr
			}))
			endpoint.Route(
				m.op.Method,
				m.spec.ResolvePath(m.op.Path),
				func(c *gin.Context) {
					guardEvent, guardMarked := mcp.GuardCheckOf(c.Request.Context())
					_, wrapped := c.Writer.(*problemCapture)
					m.probe.noteRequest(guardRequestRecord{
						method:      c.Request.Method,
						path:        c.Request.URL.Path,
						wrapped:     wrapped,
						key:         callFrom(c.Request.Context()).key(),
						guardEvent:  guardEvent,
						guardMarked: guardMarked,
					})
					c.Next()
				},
				handler,
			)
			registry, err := core.Resolve[events.Registry](reg)
			if err != nil {
				return err
			}
			return registry.Register(guardReplayEventName, m.source)
		},
	}
}

type guardReplayEnv struct {
	*assemblyEnv
	address string
	probe   *guardProbe
	source  *guardEventSource
}

func runGuardReplayAssembly(t *testing.T, fn func(env *guardReplayEnv)) {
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
	probe := newGuardProbe()
	source := newGuardEventSource()
	guardModule := newGuardReplayModule(t, probe, source)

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
		guardModule.module(),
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
			guardReplayModuleName,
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
			router, resolveErr := core.Resolve[speedhttp.Router](r)
			if resolveErr != nil {
				return resolveErr
			}
			addresses, ok := router.(speedhttp.ListenerAddresses)
			if !ok {
				return fmt.Errorf("http router %T does not report listener addresses", router)
			}
			address, resolveErr := addresses.ListenAddr("main")
			if resolveErr != nil {
				return resolveErr
			}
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
			env := &guardReplayEnv{
				assemblyEnv: &assemblyEnv{
					t:           t,
					logs:        logs,
					disp:        disp,
					ext:         ext,
					clock:       clk,
					svc:         svc,
					db:          database.DB(),
					waitStarted: waitStarted,
					projects:    make(map[string]external.Project),
				},
				address: address,
				probe:   probe,
				source:  source,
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

func TestMiddlewareGuardReplayNotCounted(t *testing.T) {
	runGuardReplayAssembly(t, func(env *guardReplayEnv) {
		alphaKey := "SECRET-alpha-key-guard4f1"
		env.seedSession("alpha", alphaKey, "acme/app")

		client := &eventsclient.Client{
			URL: "http://" + env.address + "/mcp",
			Header: nethttp.Header{
				sessionHeader: {alphaKey},
			},
		}
		sub, err := client.Stream(t.Context(), eventsclient.StreamRequest{
			Name: guardReplayEventName,
		})
		env.noErr(err, "open guard subscription")
		if sub != nil {
			defer func() { _ = sub.Close() }()
		}
		if sub == nil {
			env.check(false, "stream returned nil subscription")
		}

		stream := func() *guardTestStream {
			select {
			case opened := <-env.source.opened:
				return opened
			case <-time.After(5 * time.Second):
				env.check(false, "event source did not open a stream")
				return nil
			}
		}()

		requests, handlers := env.probe.wait(t, 1)
		env.check(len(requests) == 1, "guard requests after open = %d, want 1", len(requests))
		env.check(len(handlers) == 1, "guard handlers after open = %d, want 1", len(handlers))
		env.checkRequest(requests[0], alphaKey)
		env.checkHandler(handlers[0], "alpha")
		env.check(len(env.toolCalls()) == 0, "guard replay on open wrote %d tool call logs, want 0", len(env.toolCalls()))
		if at, online := env.svc.lastCall(alphaKey); !at.IsZero() || online {
			env.check(false, "guard replay on open recorded lastCall = (%v, %v), want zero false", at, online)
		}

		stream.triggerRecheck()
		requests, handlers = env.probe.wait(t, 2)
		env.check(len(requests) == 2, "guard requests after recheck = %d, want 2", len(requests))
		env.check(len(handlers) == 2, "guard handlers after recheck = %d, want 2", len(handlers))
		env.checkRequest(requests[1], alphaKey)
		env.checkHandler(handlers[1], "alpha")
		env.check(len(env.toolCalls()) == 0, "guard replay on recheck wrote %d tool call logs, want 0", len(env.toolCalls()))
		if at, online := env.svc.lastCall(alphaKey); !at.IsZero() || online {
			env.check(false, "guard replay on recheck recorded lastCall = (%v, %v), want zero false", at, online)
		}

		text, isError := env.callTool("testtool.require", bodyArgs(nil), alphaKey)
		env.check(!isError, "require alpha failed: %s", text)
		env.check(env.decodeToolOut(text).Session == "alpha", "require session = %q, want alpha", env.decodeToolOut(text).Session)
		records := env.toolCalls()
		env.check(len(records) == 1, "tool call logs after ordinary call = %d, want 1", len(records))
		env.checkToolLog(records[0], "alpha", "acme/app", "testtool.require", "200", "", false)
		if at, online := env.svc.lastCall(alphaKey); !at.Equal(env.clock.Now()) || !online {
			env.check(false, "lastCall after ordinary call = (%v, %v), want (%v, true)", at, online, env.clock.Now())
		}

		_ = sub.Close()
		select {
		case <-stream.closed:
		case <-time.After(5 * time.Second):
			env.check(false, "event source stream was not closed after the subscription closed")
		}
	})
}

func (e *guardReplayEnv) checkRequest(record guardRequestRecord, key string) {
	e.t.Helper()
	e.check(record.method == "GET", "guard method = %q, want GET", record.method)
	e.check(record.path == guardReplayRoutePath, "guard path = %q, want %q", record.path, guardReplayRoutePath)
	e.check(!record.wrapped, "guard response writer was wrapped")
	e.check(record.key == key, "guard call key = %q, want %q", record.key, key)
	e.check(record.guardMarked && record.guardEvent == guardReplayEventName,
		"guard mark = (%q, %v), want (%q, true)", record.guardEvent, record.guardMarked, guardReplayEventName)
}

func (e *guardReplayEnv) checkHandler(record guardHandlerRecord, session string) {
	e.t.Helper()
	e.check(record.operation == guardReplayOperationID, "guard operation = %q, want %q", record.operation, guardReplayOperationID)
	e.check(record.session == session, "guard session = %q, want %q", record.session, session)
	e.check(record.err == "", "guard handler error = %q, want none", record.err)
	e.check(record.guardMarked && record.guardEvent == guardReplayEventName,
		"guard handler mark = (%q, %v), want (%q, true)", record.guardEvent, record.guardMarked, guardReplayEventName)
}
