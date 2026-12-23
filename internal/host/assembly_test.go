package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vislake/speed/pkg/core"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/webui"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

// TestStartConfigDocumentValues checks that the generated speed configuration
// document carries the listener and log settings and database locator.
func TestStartConfigDocumentValues(t *testing.T) {
	t.Parallel()
	c := Config{
		DataDir:      filepath.Join(t.TempDir(), "data"),
		LogLevel:     "debug",
		Address:      "127.0.0.1:41234",
		WriteTimeout: 7 * time.Second,
		Drain:        13 * time.Second,
	}
	paths := pathsOf(c.DataDir)
	document, err := speedConfigDocument(c, paths, nil)
	if err != nil {
		t.Fatalf("speedConfigDocument: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(document, &tree); err != nil {
		t.Fatalf("decode document %s: %v", document, err)
	}
	httpSection := tree["http"].(map[string]any)
	listeners := httpSection["listeners"].(map[string]any)
	main := listeners["main"].(map[string]any)
	if main["address"] != c.Address {
		t.Errorf("http.listeners.main.address = %v, want %q", main["address"], c.Address)
	}
	if main["write-timeout"] != c.WriteTimeout.String() {
		t.Errorf("http.listeners.main.write-timeout = %v, want %q", main["write-timeout"], c.WriteTimeout.String())
	}
	if main["drain-timeout"] != c.Drain.String() {
		t.Errorf("http.listeners.main.drain-timeout = %v, want %q", main["drain-timeout"], c.Drain.String())
	}

	logSection := tree["log"].(map[string]any)
	if logSection["level"] != c.LogLevel {
		t.Errorf("log.level = %v, want %q", logSection["level"], c.LogLevel)
	}
	outputs, ok := logSection["outputs"].([]any)
	if !ok || len(outputs) != 1 {
		t.Fatalf("log.outputs = %#v, want one output", logSection["outputs"])
	}
	output := outputs[0].(map[string]any)
	for key, want := range map[string]string{"to": "file", "format": "json", "path": paths.Log} {
		if output[key] != want {
			t.Errorf("log.outputs[0].%s = %v, want %q", key, output[key], want)
		}
	}
	dbSection := tree["db"].(map[string]any)
	sqliteSection := dbSection["sqlite"].(map[string]any)
	if sqliteSection["dsn"] != dbtx.DSN(paths.Database) {
		t.Errorf("db.sqlite.dsn = %v, want %q", sqliteSection["dsn"], dbtx.DSN(paths.Database))
	}
	if sqliteSection["close-wait"] != "0s" {
		t.Errorf("db.sqlite.close-wait = %v, want %q", sqliteSection["close-wait"], "0s")
	}
	if _, present := tree["webui"]; present {
		t.Errorf("document carries a webui section without a webui module: %s", document)
	}
}

// TestStartConfigDocumentWebUISection checks that the generated speed
// configuration carries webui.endpoint dashboard exactly when the module list
// contains a webui module.
func TestStartConfigDocumentWebUISection(t *testing.T) {
	t.Parallel()
	c := Config{DataDir: filepath.Join(t.TempDir(), "data")}
	paths := pathsOf(c.DataDir)
	modules := []core.Module{{Name: "external"}, {Name: webui.ModuleName}}
	document, err := speedConfigDocument(c, paths, modules)
	if err != nil {
		t.Fatalf("speedConfigDocument: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(document, &tree); err != nil {
		t.Fatalf("decode document %s: %v", document, err)
	}
	section, ok := tree["webui"].(map[string]any)
	if !ok {
		t.Fatalf("webui section = %#v, want an object; document %s", tree["webui"], document)
	}
	if section["endpoint"] != endpointDashboardName {
		t.Errorf("webui.endpoint = %v, want %q", section["endpoint"], endpointDashboardName)
	}
	if len(section) != 1 {
		t.Errorf("webui section has %d keys, want only endpoint: %#v", len(section), section)
	}
}

// TestStartErrorTypes checks the exported start error kinds, the identity of
// ErrDrainTimeout, and StartError unwrapping.
func TestStartErrorTypes(t *testing.T) {
	t.Parallel()
	if !errors.Is(fmt.Errorf("wrapped: %w", ErrDrainTimeout), speedhttp.ErrDrainTimeout) ||
		!errors.Is(fmt.Errorf("wrapped: %w", speedhttp.ErrDrainTimeout), ErrDrainTimeout) {
		t.Fatal("ErrDrainTimeout is not the same value as speed's http.ErrDrainTimeout")
	}
	kinds := map[StartErrorKind]string{
		StartLocked:           "locked",
		StartConfig:           "config",
		StartDataDir:          "data-dir",
		StartCorrupt:          "corrupt",
		StartUnknownMigration: "unknown-migration",
		StartBackup:           "backup",
		StartMigration:        "migration",
		StartPortInUse:        "port-in-use",
		StartModule:           "module",
	}
	for kind, want := range kinds {
		if string(kind) != want {
			t.Errorf("StartErrorKind %q, want %q", kind, want)
		}
	}
	cause := errors.New("cause")
	startErr := &StartError{Kind: StartModule, Detail: "startup failed", Err: cause}
	if !errors.Is(startErr, cause) {
		t.Error("StartError does not unwrap to Err")
	}
	if startErr.Error() != "startup failed" {
		t.Errorf("StartError.Error() = %q, want the explanation", startErr.Error())
	}
}

// TestStartInstanceRetainsHandles checks that a started Instance retains the
// teardown handles and callback closures.
func TestStartInstanceRetainsHandles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
	if inst.cancel == nil {
		t.Error("instance did not keep cancel")
	}
	if inst.lock == nil {
		t.Error("instance did not keep the lock")
	}
	if inst.driveDone == nil {
		t.Error("instance did not keep the Drive completion signal")
	}
	if inst.stderr == nil {
		t.Error("instance did not keep Stderr output")
	}
	if inst.registry == nil {
		t.Error("instance did not keep the registry")
	}
	if inst.dbModule.Name != sqlite.ModuleName {
		t.Errorf("database module name = %q, want %q", inst.dbModule.Name, sqlite.ModuleName)
	}
	if inst.logModule.Name != "log" {
		t.Errorf("log module name = %q, want log", inst.logModule.Name)
	}
	if inst.httpInstance == nil || inst.dbInstance == nil || inst.logInstance == nil {
		t.Errorf("instance did not keep module objects: http=%v db=%v log=%v", inst.httpInstance, inst.dbInstance, inst.logInstance)
	}
	if inst.closeDB == nil || inst.closeLog == nil {
		t.Error("instance did not keep database and log closers")
	}
	if inst.stopping || inst.killed {
		t.Error("a freshly started instance should not be stopping or killed")
	}
}

type startRegistryHTTPResponse struct {
	status int
	header http.Header
	body   []byte
}

func startRegistryDo(t *testing.T, client *http.Client, method, url string) startRegistryHTTPResponse {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s body: %v", method, url, err)
	}
	return startRegistryHTTPResponse{status: resp.StatusCode, header: resp.Header, body: body}
}

func decodeStartRegistryProblem(t *testing.T, response startRegistryHTTPResponse) map[string]any {
	t.Helper()
	if got := response.header.Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json; body %s", got, response.body)
	}
	var decoded map[string]any
	if err := json.Unmarshal(response.body, &decoded); err != nil {
		t.Fatalf("body %q is not a JSON object: %v", response.body, err)
	}
	return decoded
}

// TestStartRegistryProblemResponder checks that the assembled host registers
// the apperr responder, keeps apperr responses unchanged, writes error
// extensions and headers across statuses with custom titles, and leaves
// unmatched route and method responses to speed's defaults.
func TestStartRegistryProblemResponder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	responderCases := []struct {
		name   string
		path   string
		code   apperr.Code
		status int
		title  string
	}{
		{name: "bad request", path: "/api/test/apperr/400", code: apperr.InvalidArgument, status: http.StatusBadRequest, title: "custom bad request"},
		{name: "not found", path: "/api/test/apperr/404", code: apperr.NotFound, status: http.StatusNotFound, title: "custom not found"},
		{name: "conflict", path: "/api/test/apperr/409", code: apperr.NameInUse, status: http.StatusConflict, title: "custom conflict"},
		{name: "stopping", path: "/api/test/apperr/503", code: apperr.Stopping, status: http.StatusServiceUnavailable, title: "custom stopping"},
	}
	route := startTestRouteModule("start-problem-responder", func(api speedhttp.Endpoint) {
		api.Route(http.MethodGet, "/api/test/apperr/conflict", func(c *gin.Context) {
			apperr.Fail(c, apperr.New(apperr.NameInUse, "already exists"))
		})
		api.Route(http.MethodGet, "/api/test/apperr/internal", func(c *gin.Context) {
			apperr.Fail(c, errors.New("secret cause"))
		})
		for _, tc := range responderCases {
			tc := tc
			api.Route(http.MethodGet, tc.path, func(c *gin.Context) {
				e := &apperr.Error{
					Code:       tc.code,
					Title:      tc.title,
					Detail:     fmt.Sprintf("status %d", tc.status),
					Extensions: apperr.Extensions{"status_seen": tc.status, "type": "urn:devflow:evil"},
					Headers:    map[string]string{"Retry-After": "7", "X-Problem": "yes"},
				}
				speedhttp.Fail(c, e.Problem())
			})
		}
	})
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
		return []core.Module{route}
	}))
	client := startTestHTTPClient(t)
	base := "http://" + inst.Addr()

	t.Run("apperr response unchanged", func(t *testing.T) {
		response := startRegistryDo(t, client, http.MethodGet, base+"/api/test/apperr/conflict")
		if response.status != http.StatusConflict {
			t.Errorf("status = %d, want %d; body %s", response.status, http.StatusConflict, response.body)
		}
		want := map[string]any{
			"type":   "urn:devflow:name-in-use",
			"title":  http.StatusText(http.StatusConflict),
			"status": float64(http.StatusConflict),
			"detail": "already exists",
		}
		if got := decodeStartRegistryProblem(t, response); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
		for _, name := range []string{"Retry-After", "X-Problem"} {
			if got := response.header.Get(name); got != "" {
				t.Errorf("header %s = %q, want absent", name, got)
			}
		}
	})

	t.Run("apperr internal hides cause", func(t *testing.T) {
		response := startRegistryDo(t, client, http.MethodGet, base+"/api/test/apperr/internal")
		if response.status != http.StatusInternalServerError {
			t.Errorf("status = %d, want %d; body %s", response.status, http.StatusInternalServerError, response.body)
		}
		want := map[string]any{
			"type":   "urn:devflow:internal",
			"title":  http.StatusText(http.StatusInternalServerError),
			"status": float64(http.StatusInternalServerError),
			"detail": "Internal service error; the ledger was not changed",
		}
		if got := decodeStartRegistryProblem(t, response); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	})

	t.Run("apperr extensions, headers and custom titles", func(t *testing.T) {
		for _, tc := range responderCases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				response := startRegistryDo(t, client, http.MethodGet, base+tc.path)
				if response.status != tc.status {
					t.Errorf("status = %d, want %d; body %s", response.status, tc.status, response.body)
				}
				for name, want := range map[string]string{"Retry-After": "7", "X-Problem": "yes"} {
					if got := response.header.Get(name); got != want {
						t.Errorf("header %s = %q, want %q", name, got, want)
					}
				}
				want := map[string]any{
					"type":        apperr.ProblemType(tc.code),
					"title":       tc.title,
					"status":      float64(tc.status),
					"detail":      fmt.Sprintf("status %d", tc.status),
					"status_seen": float64(tc.status),
				}
				if got := decodeStartRegistryProblem(t, response); !reflect.DeepEqual(got, want) {
					t.Errorf("body = %v, want %v", got, want)
				}
			})
		}
	})

	t.Run("unmatched route", func(t *testing.T) {
		response := startRegistryDo(t, client, http.MethodGet, base+"/api/test/missing")
		if response.status != http.StatusNotFound {
			t.Errorf("status = %d, want %d; body %s", response.status, http.StatusNotFound, response.body)
		}
		want := map[string]any{
			"type":   "about:blank",
			"title":  http.StatusText(http.StatusNotFound),
			"status": float64(http.StatusNotFound),
		}
		if got := decodeStartRegistryProblem(t, response); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	})

	t.Run("unmatched method", func(t *testing.T) {
		response := startRegistryDo(t, client, http.MethodPost, base+"/api/test/apperr/conflict")
		if response.status != http.StatusMethodNotAllowed {
			t.Errorf("status = %d, want %d; body %s", response.status, http.StatusMethodNotAllowed, response.body)
		}
		if got := response.header.Get("Allow"); got != http.MethodGet {
			t.Errorf("Allow = %q, want %q", got, http.MethodGet)
		}
		want := map[string]any{
			"type":   "about:blank",
			"title":  http.StatusText(http.StatusMethodNotAllowed),
			"status": float64(http.StatusMethodNotAllowed),
		}
		if got := decodeStartRegistryProblem(t, response); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	})
}

type listenerAddressTestRouter struct{}

func (listenerAddressTestRouter) Endpoint(string) (speedhttp.Endpoint, error) {
	return nil, speedhttp.ErrUnknownEndpoint
}

func (listenerAddressTestRouter) Endpoints() []string { return nil }

type listenerAddressTestCapableRouter struct {
	listenerAddressTestRouter
	listenAddr func(string) (string, error)
}

func (r listenerAddressTestCapableRouter) ListenAddr(name string) (string, error) {
	return r.listenAddr(name)
}

// TestListenerAddress checks the bound-address lookup used by startup: the
// router's optional interface, the listener name it asks for, empty addresses,
// and errors that keep the underlying sentinel.
func TestListenerAddress(t *testing.T) {
	t.Parallel()
	t.Run("bound address", func(t *testing.T) {
		t.Parallel()
		var requested string
		router := listenerAddressTestCapableRouter{listenAddr: func(name string) (string, error) {
			requested = name
			return "127.0.0.1:43210", nil
		}}
		addr, err := listenerAddress(router)
		if err != nil {
			t.Fatalf("listenerAddress: %v", err)
		}
		if addr != "127.0.0.1:43210" {
			t.Errorf("listenerAddress = %q, want 127.0.0.1:43210", addr)
		}
		if requested != mainListenerName {
			t.Errorf("ListenAddr asked for listener %q, want %q", requested, mainListenerName)
		}
	})
	t.Run("missing optional interface", func(t *testing.T) {
		t.Parallel()
		if addr, err := listenerAddress(listenerAddressTestRouter{}); err == nil {
			t.Fatalf("listenerAddress returned %q without error for a router lacking ListenerAddresses", addr)
		}
	})
	t.Run("wrapped sentinel", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			sentinel error
		}{
			{name: "unknown listener", sentinel: speedhttp.ErrUnknownListener},
			{name: "not accepting", sentinel: speedhttp.ErrNotAccepting},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cause := fmt.Errorf("router lookup failed: %w", tc.sentinel)
				router := listenerAddressTestCapableRouter{listenAddr: func(string) (string, error) {
					return "", cause
				}}
				_, err := listenerAddress(router)
				if err == nil {
					t.Fatal("listenerAddress succeeded, want error")
				}
				if !errors.Is(err, tc.sentinel) {
					t.Errorf("error %v does not wrap %v", err, tc.sentinel)
				}
				if !errors.Is(err, cause) {
					t.Errorf("error %v does not preserve the router error", err)
				}
			})
		}
	})
	t.Run("empty address", func(t *testing.T) {
		t.Parallel()
		router := listenerAddressTestCapableRouter{listenAddr: func(string) (string, error) {
			return "", nil
		}}
		if addr, err := listenerAddress(router); err == nil {
			t.Fatalf("listenerAddress accepted empty address %q", addr)
		}
	})
}

func listenerAddressTestRegistry(t *testing.T, router speedhttp.Router) *core.Registry {
	t.Helper()
	reg := core.New()
	reg.Register(core.Module{
		Name:     "listener-address-test-router",
		Provides: []core.Provision{{Token: (*speedhttp.Router)(nil), Exclusive: true}},
	})
	reg.Supply(router, "listener-address-test-router")
	return reg
}

// TestCaptureRuntimeListenerAddressFailure checks that a router without
// ListenerAddresses, or one whose lookup fails, fails runtime capture before
// any address or teardown handle is recorded.
func TestCaptureRuntimeListenerAddressFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		router   speedhttp.Router
		sentinel error
	}{
		{name: "missing optional interface", router: listenerAddressTestRouter{}},
		{
			name: "unknown listener",
			router: listenerAddressTestCapableRouter{listenAddr: func(string) (string, error) {
				return "", fmt.Errorf("unknown: %w", speedhttp.ErrUnknownListener)
			}},
			sentinel: speedhttp.ErrUnknownListener,
		},
		{
			name: "not accepting",
			router: listenerAddressTestCapableRouter{listenAddr: func(string) (string, error) {
				return "", fmt.Errorf("not bound: %w", speedhttp.ErrNotAccepting)
			}},
			sentinel: speedhttp.ErrNotAccepting,
		},
		{
			name: "empty address",
			router: listenerAddressTestCapableRouter{listenAddr: func(string) (string, error) {
				return "", nil
			}},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inst := &Instance{}
			err := inst.captureRuntime(listenerAddressTestRegistry(t, tc.router))
			if err == nil {
				t.Fatal("captureRuntime succeeded, want error")
			}
			if tc.sentinel != nil && !errors.Is(err, tc.sentinel) {
				t.Errorf("captureRuntime error %v does not wrap %v", err, tc.sentinel)
			}
			if inst.Addr() != "" {
				t.Errorf("instance address = %q after failed capture, want empty", inst.Addr())
			}
			if inst.registry != nil || inst.httpInstance != nil || inst.dbInstance != nil || inst.logInstance != nil ||
				inst.killHTTP != nil || inst.closeDB != nil || inst.closeLog != nil {
				t.Error("failed capture recorded runtime handles")
			}
		})
	}
}
