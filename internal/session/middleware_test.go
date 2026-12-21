package session

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestMiddlewareHeaderValues checks which raw Devflow-Session header values count as a session key.
func TestMiddlewareHeaderValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "", ""},
		{"environment placeholder", "${DEVFLOW_SESSION}", ""},
		{"empty placeholder", "${}", ""},
		{"unclosed placeholder", "${DEVFLOW_SESSION", "${DEVFLOW_SESSION"},
		{"opening only", "${", "${"},
		{"closing only", "}", "}"},
		{"trailing space", "${DEVFLOW_SESSION} ", "${DEVFLOW_SESSION} "},
		{"leading space", " ${DEVFLOW_SESSION}", " ${DEVFLOW_SESSION}"},
		{"ordinary", "AbC-123_x", "AbC-123_x"},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			if got := sessionKeyFromHeader(row.raw); got != row.want {
				t.Fatalf("sessionKeyFromHeader(%q) = %q, want %q", row.raw, got, row.want)
			}
		})
	}
}

// TestMiddlewareToolNames checks the tool name derived from each API route.
func TestMiddlewareToolNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		route string
		want  string
	}{
		{"/api/v1/session/register", "session.register"},
		{"/api/v1/ledger/show", "ledger.show"},
		{"/api/v1/testtool/echo", "testtool.echo"},
		{"/api/v2/session/register", "/api/v2/session/register"},
		{"/api/v1/session", "/api/v1/session"},
		{"/api/v1/session/register/extra", "/api/v1/session/register/extra"},
		{"/api/v1//register", "/api/v1//register"},
		{"/api/v1/session/", "/api/v1/session/"},
		{"/mcp", "/mcp"},
		{"", ""},
	}
	for _, row := range cases {
		if got := toolFromRoute(row.route); got != row.want {
			t.Errorf("toolFromRoute(%q) = %q, want %q", row.route, got, row.want)
		}
	}
}

// TestMiddlewareErrorCode checks error codes extracted from problem responses and uncoded failures.
func TestMiddlewareErrorCode(t *testing.T) {
	t.Parallel()
	problem := func(problemType string) []byte {
		return []byte(fmt.Sprintf(`{"type":%q,"title":"x","status":400}`, problemType))
	}
	cases := []struct {
		name        string
		contentType string
		body        []byte
		status      int
		want        string
	}{
		{"success", "application/json", []byte(`{"ok":true}`), 200, ""},
		{"invalid argument", "application/problem+json", problem("urn:devflow:invalid-argument"), 400, "invalid-argument"},
		{"charset", "application/problem+json; charset=utf-8", problem("urn:devflow:name-in-use"), 409, "name-in-use"},
		{"about blank", "application/problem+json", problem("about:blank"), 404, ""},
		{"about blank 500", "application/problem+json", problem("about:blank"), 500, "internal"},
		{"invalid json 500", "application/problem+json", []byte("{"), 500, "internal"},
		{"plain 500", "text/plain", []byte("boom"), 500, "internal"},
		{"plain 502", "text/plain", []byte("boom"), 502, ""},
		{"external unavailable", "application/problem+json", problem("urn:devflow:external-unavailable"), 502, "external-unavailable"},
		{"unknown code 400", "application/problem+json", problem("urn:devflow:no-such-code"), 400, ""},
		{"unknown code 500", "application/problem+json", problem("urn:devflow:no-such-code"), 500, "internal"},
		{"case insensitive media type", "Application/Problem+JSON", problem("urn:devflow:invalid-argument"), 400, "invalid-argument"},
		{"malformed parameter 400", "application/problem+json; charset", problem("urn:devflow:invalid-argument"), 400, ""},
		{"malformed parameter 500", "application/problem+json; charset", problem("urn:devflow:invalid-argument"), 500, "internal"},
		{"malformed document 400", "application/problem+json", []byte(`{"type":"urn:devflow:invalid-argument","status":"400"}`), 400, ""},
		{"malformed document 500", "application/problem+json", []byte(`{"type":"urn:devflow:invalid-argument","status":"400"}`), 500, "internal"},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			if got := errorCodeFromProblem(row.contentType, row.body, row.status); got != row.want {
				t.Fatalf("errorCodeFromProblem(%q, %q, %d) = %q, want %q",
					row.contentType, row.body, row.status, got, row.want)
			}
		})
	}
}

// TestMiddlewareProblemCapture checks that wrapping the response preserves status, headers and body.
func TestMiddlewareProblemCapture(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("success passes through without copying", func(t *testing.T) {
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		capture := &problemCapture{ResponseWriter: ctx.Writer}
		capture.Header().Set("Content-Type", "application/json")
		capture.Header().Set("X-Header", "value")
		capture.WriteHeader(http.StatusCreated)
		n, err := capture.WriteString(`{"ok":true}`)
		if err != nil || n != 11 {
			t.Fatalf("WriteString = (%d, %v), want (11, nil)", n, err)
		}
		if rec.Code != http.StatusCreated || rec.Header().Get("X-Header") != "value" || rec.Body.String() != `{"ok":true}` {
			t.Fatalf("response = %d %q %q, want 201 value body", rec.Code, rec.Header().Get("X-Header"), rec.Body.String())
		}
		if capture.problem.Len() != 0 {
			t.Fatalf("success body was copied: %q", capture.problem.String())
		}
	})

	t.Run("problem body is copied and passes through", func(t *testing.T) {
		body := `{"type":"urn:devflow:name-in-use","title":"Conflict","status":409}`
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		capture := &problemCapture{ResponseWriter: ctx.Writer}
		capture.Header().Set("Content-Type", "application/problem+json")
		capture.Header().Set("X-Header", "value")
		capture.WriteHeader(http.StatusConflict)
		if _, err := capture.Write([]byte(body)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if rec.Code != http.StatusConflict || rec.Header().Get("X-Header") != "value" || rec.Body.String() != body {
			t.Fatalf("response = %d %q %q, want 409 value body", rec.Code, rec.Header().Get("X-Header"), rec.Body.String())
		}
		if capture.problem.String() != body {
			t.Fatalf("captured problem = %q, want %q", capture.problem.String(), body)
		}
	})

	t.Run("problem write string is copied", func(t *testing.T) {
		body := `{"type":"urn:devflow:invalid-argument","status":400}`
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		capture := &problemCapture{ResponseWriter: ctx.Writer}
		capture.Header().Set("Content-Type", "application/problem+json")
		if _, err := capture.WriteString(body); err != nil {
			t.Fatalf("WriteString: %v", err)
		}
		if rec.Body.String() != body || capture.problem.String() != body {
			t.Fatalf("response %q, captured %q, want %q", rec.Body.String(), capture.problem.String(), body)
		}
	})

	t.Run("problem with charset is copied", func(t *testing.T) {
		body := `{"type":"urn:devflow:invalid-argument","status":400}`
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		capture := &problemCapture{ResponseWriter: ctx.Writer}
		capture.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
		if _, err := capture.WriteString(body); err != nil {
			t.Fatalf("WriteString: %v", err)
		}
		if rec.Body.String() != body || capture.problem.String() != body {
			t.Fatalf("response %q, captured %q, want %q", rec.Body.String(), capture.problem.String(), body)
		}
	})

	t.Run("malformed parameter is not copied", func(t *testing.T) {
		body := `{"type":"urn:devflow:invalid-argument","status":400}`
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		capture := &problemCapture{ResponseWriter: ctx.Writer}
		capture.Header().Set("Content-Type", "application/problem+json; charset")
		if _, err := capture.WriteString(body); err != nil {
			t.Fatalf("WriteString: %v", err)
		}
		if rec.Body.String() != body || capture.problem.Len() != 0 {
			t.Fatalf("response %q, captured %q, want %q with empty capture", rec.Body.String(), capture.problem.String(), body)
		}
	})
}

// TestMiddlewareNonDerived checks that non-derived requests pass the key through without logging or recording a successful call.
func TestMiddlewareNonDerived(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	insertSession(t, f.db, sessionSeed{
		name:         "alpha",
		key:          "alpha-key",
		project:      project.ID,
		registeredAt: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
	})

	logger := newCaptureLogger()
	mw := f.svc.middleware(logger.Named(ModuleName))
	if mw.Name != "session" || mw.Stage != speedhttp.StageObserve || mw.Handler == nil {
		t.Fatalf("middleware = %+v, want session at StageObserve with handler", mw)
	}

	seenKey := ""
	var requireErr error
	engine := gin.New()
	engine.Use(mw.Handler)
	engine.POST("/probe", func(c *gin.Context) {
		seenKey = callFrom(c.Request.Context()).key()
		_, requireErr = f.svc.Require(c.Request.Context(), f.db)
		c.Status(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodPost, "/probe", nil)
	req.Header.Set(sessionHeader, "alpha-key")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if seenKey != "alpha-key" {
		t.Fatalf("handler saw key %q, want alpha-key", seenKey)
	}
	if requireErr != nil {
		t.Fatalf("Require: %v", requireErr)
	}
	if records := logger.snapshot(); len(records) != 0 {
		t.Fatalf("non-derived request wrote logs: %v", records)
	}
	if gotAt, online := f.svc.lastCall("alpha-key"); !gotAt.IsZero() || online {
		t.Fatalf("non-derived request recorded last call = (%v, %v), want zero false", gotAt, online)
	}
}

type fakeEndpoint struct {
	used []speedhttp.Middleware
}

func (e *fakeEndpoint) Route(string, string, ...gin.HandlerFunc) {}

func (e *fakeEndpoint) Use(mw speedhttp.Middleware) { e.used = append(e.used, mw) }

func (e *fakeEndpoint) Accepting() bool { return true }

type fakeRouter struct {
	endpoint *fakeEndpoint
}

func (r *fakeRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	if name != "api" {
		return nil, fmt.Errorf("unknown endpoint %q", name)
	}
	return r.endpoint, nil
}

func (r *fakeRouter) Endpoints() []string { return []string{"api"} }

// TestMiddlewareInit checks that Init registers the observe-stage middleware with an optional logger.
func TestMiddlewareInit(t *testing.T) {
	t.Parallel()
	newRegistry := func(router speedhttp.Router) *core.Registry {
		reg := core.New()
		reg.Register(core.Module{
			Name:     "fake-router",
			Provides: []core.Provision{{Token: (*speedhttp.Router)(nil)}},
		})
		reg.Supply(router, "fake-router")
		return reg
	}

	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	svc := newService(nil, newFakeExternal(), clk)
	mod := Module(Options{Clock: clk})
	if mod.Init == nil {
		t.Fatal("module has no Init")
	}

	router := &fakeRouter{endpoint: &fakeEndpoint{}}
	reg := newRegistry(router)
	if err := mod.Init(context.Background(), reg, svc); err != nil {
		t.Fatalf("Init without logger provider: %v", err)
	}
	if len(router.endpoint.used) != 1 {
		t.Fatalf("registered middlewares = %d, want 1", len(router.endpoint.used))
	}
	mw := router.endpoint.used[0]
	if mw.Name != "session" || mw.Stage != speedhttp.StageObserve || mw.Handler == nil || len(mw.Provides) != 0 {
		t.Fatalf("middleware = %+v, want session StageObserve handler", mw)
	}

	logger := newCaptureLogger()
	router2 := &fakeRouter{endpoint: &fakeEndpoint{}}
	reg2 := core.New()
	reg2.Register(core.Module{
		Name:     "fake-router",
		Provides: []core.Provision{{Token: (*speedhttp.Router)(nil)}},
	})
	reg2.Register(captureLogModule(logger))
	reg2.Supply(router2, "fake-router")
	reg2.Supply(logger, "test-log")
	if err := mod.Init(context.Background(), reg2, svc); err != nil {
		t.Fatalf("Init with logger provider: %v", err)
	}
	if len(router2.endpoint.used) != 1 {
		t.Fatalf("registered middlewares with logger = %d, want 1", len(router2.endpoint.used))
	}
}

// TestMiddlewareOnlineWindow checks the 30-minute online window and the calls that do not refresh it.
func TestMiddlewareOnlineWindow(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		alphaKey := "SECRET-alpha-key-a1b2"
		betaKey := "SECRET-beta-key-c3d4"
		freshKey := "SECRET-fresh-key-e5f6"
		env.seedSession("alpha", alphaKey, "acme/app")
		env.seedSession("beta", betaKey, "other/repo")
		start := env.clock.Now()

		if at, online := env.svc.lastCall(alphaKey); !at.IsZero() || online {
			env.check(false, "fresh lastCall = (%v, %v), want zero false", at, online)
		}

		text, isError := env.callTool("testtool.require", bodyArgs(nil), alphaKey)
		env.check(!isError, "require alpha failed: %s", text)
		at, online := env.svc.lastCall(alphaKey)
		env.check(at.Equal(start) && online, "lastCall after success = (%v, %v), want (%v, true)", at, online, start)

		env.clock.Advance(29*time.Minute + 59*time.Second)
		if at, online = env.svc.lastCall(alphaKey); !at.Equal(start) || !online {
			env.check(false, "lastCall at 29m59s = (%v, %v), want (%v, true)", at, online, start)
		}
		env.clock.Advance(time.Second)
		if at, online = env.svc.lastCall(alphaKey); !at.Equal(start) || online {
			env.check(false, "lastCall at 30m = (%v, %v), want (%v, false)", at, online, start)
		}

		second := env.clock.Now()
		text, isError = env.callTool("testtool.require", bodyArgs(nil), alphaKey)
		env.check(!isError, "second require failed: %s", text)
		if at, online = env.svc.lastCall(alphaKey); !at.Equal(second) || !online {
			env.check(false, "lastCall after second success = (%v, %v), want (%v, true)", at, online, second)
		}

		env.clock.Advance(5 * time.Minute)
		text, isError = env.callTool("testtool.fail", bodyArgs(nil), alphaKey)
		env.check(isError, "fail tool isError = false: %s", text)
		if at, online = env.svc.lastCall(alphaKey); !at.Equal(second) || !online {
			env.check(false, "lastCall after failed call = (%v, %v), want (%v, true)", at, online, second)
		}

		env.clock.Advance(time.Minute)
		text, isError = env.callTool("testtool.require", bodyArgs(map[string]any{"project": 7}), alphaKey)
		env.check(isError, "rejected body isError = false: %s", text)
		if at, online = env.svc.lastCall(alphaKey); !at.Equal(second) || !online {
			env.check(false, "lastCall after rejected body = (%v, %v), want (%v, true)", at, online, second)
		}

		text, isError = env.callTool("testtool.require", bodyArgs(nil), freshKey)
		env.check(isError, "unregistered require isError = false: %s", text)
		if at, online = env.svc.lastCall(freshKey); !at.IsZero() || online {
			env.check(false, "lastCall after unregistered failure = (%v, %v), want zero false", at, online)
		}

		beforeDirect := len(env.toolCalls())
		w, err := env.post("/api/v1/testtool/require", "{}", betaKey)
		env.noErr(err, "direct request")
		env.check(w.Code == http.StatusOK, "direct request status = %d, want 200 (body %s)", w.Code, w.Body.String())
		if at, online = env.svc.lastCall(betaKey); !at.IsZero() || online {
			env.check(false, "lastCall after direct request = (%v, %v), want zero false", at, online)
		}
		env.check(len(env.toolCalls()) == beforeDirect,
			"direct request wrote %d tool call logs, want %d", len(env.toolCalls()), beforeDirect)

		restarted := newService(env.db, env.ext, env.clock)
		if at, online = restarted.lastCall(alphaKey); !at.IsZero() || online {
			env.check(false, "lastCall after restart = (%v, %v), want zero false", at, online)
		}
		if at, online = env.svc.lastCall(alphaKey); !at.Equal(second) || !online {
			env.check(false, "original service lastCall after restart = (%v, %v), want (%v, true)", at, online, second)
		}
	})
}

// TestMiddlewareOnlineCallKinds checks which derived MCP calls refresh the recorded last successful call time.
func TestMiddlewareOnlineCallKinds(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		alphaKey := "SECRET-alpha-key-51a8"
		betaKey := "SECRET-beta-key-72b9"
		oldKey := "SECRET-old-key-93ca"
		alphaID := env.seedSession("alpha", alphaKey, "acme/app")
		env.seedSession("beta", betaKey, "other/repo")
		env.project("acme/missing")

		text, isError := env.callTool("testtool.project", bodyArgs(map[string]any{"project": "acme/missing"}), betaKey)
		env.check(!isError, "project tool failed: %s", text)
		betaAt := env.clock.Now()
		if at, online := env.svc.lastCall(betaKey); !at.Equal(betaAt) || !online {
			env.check(false, "lastCall after project tool = (%v, %v), want (%v, true)", at, online, betaAt)
		}

		if _, err := env.rpc("initialize", map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "1"},
		}, betaKey); err != nil {
			env.check(false, "initialize with key: %v", err)
		}
		if _, err := env.rpc("tools/list", map[string]any{}, betaKey); err != nil {
			env.check(false, "tools/list with key: %v", err)
		}
		env.clock.Advance(2 * time.Minute)
		if at, online := env.svc.lastCall(betaKey); !at.Equal(betaAt) || !online {
			env.check(false, "initialize/tools/list changed lastCall = (%v, %v), want (%v, true)", at, online, betaAt)
		}

		w, err := env.post("/api/v1/testtool/forward", "", betaKey)
		env.noErr(err, "forward success")
		env.check(w.Code == http.StatusCreated, "forward status = %d, want 201", w.Code)
		if at, online := env.svc.lastCall(betaKey); !at.Equal(betaAt) || !online {
			env.check(false, "forward without Require changed lastCall = (%v, %v), want (%v, true)", at, online, betaAt)
		}

		text, isError = env.callTool("testtool.require", bodyArgs(nil), alphaKey)
		env.check(!isError, "require alpha failed: %s", text)
		requireAt := env.clock.Now()
		env.clock.Advance(time.Minute)
		text, isError = env.callTool("testtool.fail", bodyArgs(nil), alphaKey)
		env.check(isError, "fail isError = false: %s", text)
		if at, online := env.svc.lastCall(alphaKey); !at.Equal(requireAt) || !online {
			env.check(false, "failed tool changed lastCall = (%v, %v), want (%v, true)", at, online, requireAt)
		}

		env.clock.Advance(time.Minute)
		text, isError = env.callTool("testtool.panic", bodyArgs(nil), alphaKey)
		env.check(isError, "panic isError = false: %s", text)
		if at, online := env.svc.lastCall(alphaKey); !at.Equal(requireAt) || !online {
			env.check(false, "panic changed lastCall = (%v, %v), want (%v, true)", at, online, requireAt)
		}

		env.noErr(insertDisplacedRow(env.db, oldKey, alphaID, env.clock.Now()), "insert displaced key")
		env.clock.Advance(time.Minute)
		text, isError = env.callTool("testtool.require", bodyArgs(nil), oldKey)
		env.check(isError, "displaced require isError = false: %s", text)
		typ, status := env.problemType(text)
		env.check(typ == "urn:devflow:taken-over" && status == 409,
			"displaced require problem = (%q, %d), want taken-over 409", typ, status)
		if at, online := env.svc.lastCall(oldKey); !at.IsZero() || online {
			env.check(false, "displaced key lastCall = (%v, %v), want zero false", at, online)
		}
		if at, online := env.svc.lastCall(alphaKey); !at.Equal(requireAt) || !online {
			env.check(false, "taken-over changed lastCall = (%v, %v), want (%v, true)", at, online, requireAt)
		}

		beforeAdvance := env.clock.Now()
		text, isError = env.callTool("testtool.advance", bodyArgs(nil), alphaKey)
		env.check(!isError, "advance tool failed: %s", text)
		advanced := beforeAdvance.Add(7 * time.Minute)
		if at, online := env.svc.lastCall(alphaKey); !at.Equal(advanced) || !online {
			env.check(false, "lastCall after advance tool = (%v, %v), want (%v, true)", at, online, advanced)
		}
	})
}
