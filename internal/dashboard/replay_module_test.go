package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestReplayModuleMissingProviders checks New fails without a lower provider
// and Init fails without the router.
func TestReplayModuleMissingProviders(t *testing.T) {
	t.Parallel()

	desc := Module(Options{Clock: testclock.New(dataNow)})
	cases := []struct {
		name string
		omit string
	}{
		{name: "database", omit: "test-db"},
		{name: "external", omit: "test-external"},
		{name: "session", omit: "test-session"},
		{name: "ledger", omit: "test-ledger"},
		{name: "reconcile", omit: "test-reconcile"},
		{name: "telemetry", omit: "test-telemetry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newScopeFixture(t)
			router, _ := moduleTestRouter()
			reg := moduleTestRegistry(t, f, router, tc.omit)
			if _, err := desc.New(t.Context(), reg); !errors.Is(err, core.ErrMissingProvider) {
				t.Errorf("New without %s = %v, want ErrMissingProvider", tc.name, err)
			}
		})
	}

	t.Run("router", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		router, _ := moduleTestRouter()
		reg := moduleTestRegistry(t, f, router, "test-router")
		instance, err := desc.New(t.Context(), reg)
		if err != nil {
			t.Fatalf("New without router = %v, want success", err)
		}
		if err := desc.Init(t.Context(), reg, instance); !errors.Is(err, core.ErrMissingProvider) {
			t.Errorf("Init without router = %v, want ErrMissingProvider", err)
		}
	})
}

// TestReplayModuleRouteDispatch checks the api routes dispatch to the replay
// and telemetry handlers.
func TestReplayModuleRouteDispatch(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)
	api := &moduleFakeEndpoint{}
	other := &moduleFakeEndpoint{}
	router := &moduleFakeRouter{endpoints: map[string]*moduleFakeEndpoint{
		"api":   api,
		"other": other,
	}}
	reg := moduleTestRegistry(t, f, router)
	desc := Module(Options{Clock: testclock.New(dataNow)})
	instance, err := desc.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := desc.Init(t.Context(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if len(other.routes) != 0 {
		t.Errorf("other endpoint routes = %d, want 0", len(other.routes))
	}
	if len(api.uses) != 0 {
		t.Errorf("api endpoint middleware = %d, want 0", len(api.uses))
	}

	engine := gin.New()
	for _, route := range api.routes {
		engine.Handle(route.method, route.path, route.handlers...)
	}

	replayRec := httptest.NewRecorder()
	engine.ServeHTTP(replayRec, httptest.NewRequest(http.MethodGet, replayPath, nil))
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("GET %s = %d, want 400; body %s", replayPath, replayRec.Code, replayRec.Body.String())
	}
	if got := replayRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", replayPath, got)
	}
	var replayProblem struct {
		Detail   string   `json:"detail"`
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(replayRec.Body.Bytes(), &replayProblem); err != nil {
		t.Fatalf("decode replay problem %q: %v", replayRec.Body.String(), err)
	}
	if replayProblem.Detail != "project is required" {
		t.Errorf("replay problem detail = %q, want %q", replayProblem.Detail, "project is required")
	}
	if len(replayProblem.Projects) != 2 || replayProblem.Projects[0] != "example/app" || replayProblem.Projects[1] != "owner/other" {
		t.Errorf("replay problem projects = %v, want [example/app owner/other]", replayProblem.Projects)
	}

	detailsRec := httptest.NewRecorder()
	engine.ServeHTTP(detailsRec, httptest.NewRequest(http.MethodGet, replayTelemetryPath, nil))
	if detailsRec.Code != http.StatusBadRequest {
		t.Fatalf("GET %s = %d, want 400; body %s", replayTelemetryPath, detailsRec.Code, detailsRec.Body.String())
	}
	if got := detailsRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", replayTelemetryPath, got)
	}
	var detailsProblem struct {
		Detail   string   `json:"detail"`
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(detailsRec.Body.Bytes(), &detailsProblem); err != nil {
		t.Fatalf("decode telemetry problem %q: %v", detailsRec.Body.String(), err)
	}
	if detailsProblem.Detail != "session is required" {
		t.Errorf("telemetry problem detail = %q, want %q", detailsProblem.Detail, "session is required")
	}
	if detailsProblem.Projects != nil {
		t.Errorf("telemetry problem projects = %v, want absent", detailsProblem.Projects)
	}
}
