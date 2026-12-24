package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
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
		{name: "notify", omit: "test-notify"},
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

	routeHandler := func(method, path string) gin.HandlerFunc {
		t.Helper()
		for _, route := range api.routes {
			if route.method == method && route.path == path {
				if len(route.handlers) != 1 {
					t.Fatalf("route %s %s handlers = %d, want 1", method, path, len(route.handlers))
				}
				return route.handlers[0]
			}
		}
		t.Fatalf("route %s %s not registered", method, path)
		return nil
	}

	replayRec := replayGetWithHandler(t, replayPath, routeHandler(http.MethodGet, replayPath))
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("GET %s = %d, want 400; body %s", replayPath, replayRec.Code, replayRec.Body.String())
	}
	if got := replayRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", replayPath, got)
	}
	if got := replayRec.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("GET %s Content-Type = %q, want application/problem+json", replayPath, got)
	}
	var replayProblemBody struct {
		Type     string   `json:"type"`
		Detail   string   `json:"detail"`
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(replayRec.Body.Bytes(), &replayProblemBody); err != nil {
		t.Fatalf("decode replay problem %q: %v", replayRec.Body.String(), err)
	}
	if replayProblemBody.Type != "urn:devflow:invalid-argument" {
		t.Errorf("replay problem type = %q, want %q", replayProblemBody.Type, "urn:devflow:invalid-argument")
	}
	if replayProblemBody.Detail != "project is required" {
		t.Errorf("replay problem detail = %q, want %q", replayProblemBody.Detail, "project is required")
	}
	if len(replayProblemBody.Projects) != 2 || replayProblemBody.Projects[0] != "example/app" || replayProblemBody.Projects[1] != "owner/other" {
		t.Errorf("replay problem projects = %v, want [example/app owner/other]", replayProblemBody.Projects)
	}

	detailsRec := replayGetWithHandler(t, replayTelemetryPath, routeHandler(http.MethodGet, replayTelemetryPath))
	if detailsRec.Code != http.StatusBadRequest {
		t.Fatalf("GET %s = %d, want 400; body %s", replayTelemetryPath, detailsRec.Code, detailsRec.Body.String())
	}
	if got := detailsRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", replayTelemetryPath, got)
	}
	if got := detailsRec.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("GET %s Content-Type = %q, want application/problem+json", replayTelemetryPath, got)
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
