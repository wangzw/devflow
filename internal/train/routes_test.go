package train

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
)

type routesTestRoute struct {
	method   string
	path     string
	handlers []gin.HandlerFunc
}

type routesTestEndpoint struct {
	routes []routesTestRoute
}

func (e *routesTestEndpoint) Route(method, path string, handlers ...gin.HandlerFunc) {
	e.routes = append(e.routes, routesTestRoute{
		method:   method,
		path:     path,
		handlers: append([]gin.HandlerFunc(nil), handlers...),
	})
}

func (*routesTestEndpoint) Use(speedhttp.Middleware) {}

func (*routesTestEndpoint) Accepting() bool { return true }

func (e *routesTestEndpoint) handler(method, path string) gin.HandlerFunc {
	for _, route := range e.routes {
		if route.method == method && route.path == path && len(route.handlers) > 0 {
			return route.handlers[len(route.handlers)-1]
		}
	}
	return nil
}

// TestTrainRoutesRegisterAllOperations checks every train operation is
// registered on the train spec path with its declared method and no legacy
// merge-train or MCP route appears.
func TestTrainRoutesRegisterAllOperations(t *testing.T) {
	if trainSpec.Endpoint != "api" || trainSpec.Prefix != "api" || trainSpec.Version != "v1" {
		t.Fatalf("trainSpec = endpoint %q prefix %q version %q, want api/api/v1",
			trainSpec.Endpoint, trainSpec.Prefix, trainSpec.Version)
	}
	endpoint := &routesTestEndpoint{}
	registerRoutes(endpoint, trainSpec, nil)
	if len(endpoint.routes) != len(trainOperations) {
		t.Fatalf("registered %d routes, want %d", len(endpoint.routes), len(trainOperations))
	}

	expected := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/trains/targets/:target/status"},
		{http.MethodPost, "/api/v1/trains/submit"},
		{http.MethodPost, "/api/v1/trains/segments/:id/cancel"},
		{http.MethodPost, "/api/v1/trains/segments/:id/retry"},
		{http.MethodPost, "/api/v1/trains/segments/:id/accept"},
		{http.MethodGet, "/api/v1/trains/segments/:id"},
		{http.MethodGet, "/api/v1/trains/:target/events"},
		{http.MethodGet, "/api/v1/trains/:target/watch"},
		{http.MethodGet, "/api/v1/trains/targets/:target/report"},
		{http.MethodPost, "/api/v1/trains/targets/:target/sync"},
		{http.MethodPost, "/api/v1/trains/targets/:target/pause"},
		{http.MethodPost, "/api/v1/trains/targets/:target/resume"},
		{http.MethodGet, "/api/v1/trains/config"},
	}
	if len(expected) != len(trainOperations) {
		t.Fatalf("expected route count %d, want %d", len(expected), len(trainOperations))
	}

	legacyTargetRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/trains/:target/status"},
		{http.MethodGet, "/api/v1/trains/:target/report"},
		{http.MethodPost, "/api/v1/trains/:target/sync"},
		{http.MethodPost, "/api/v1/trains/:target/pause"},
		{http.MethodPost, "/api/v1/trains/:target/resume"},
	}

	root := trainSpec.APIRoot()
	seen := make(map[string]int, len(endpoint.routes))
	for _, route := range endpoint.routes {
		key := route.method + " " + route.path
		seen[key]++
		if len(route.handlers) == 0 || route.handlers[len(route.handlers)-1] == nil {
			t.Errorf("%s has no handler", key)
		}
		if !strings.HasPrefix(route.path, root+"/") {
			t.Errorf("%s path %q is outside API root %q", route.method, route.path, root)
		}
		if strings.Contains(route.path, "/mcp/train") {
			t.Errorf("legacy merge-train route registered: %s", key)
		}
		for _, legacy := range legacyTargetRoutes {
			if route.method == legacy.method && route.path == legacy.path {
				t.Errorf("legacy target route registered: %s", key)
			}
		}
		if seen[key] > 1 {
			t.Errorf("route %s registered %d times", key, seen[key])
		}
	}
	for _, want := range expected {
		key := want.method + " " + want.path
		if seen[key] != 1 {
			t.Errorf("route %s registered %d times, want 1", key, seen[key])
		}
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		key := descriptor.Method + " " + trainSpec.ResolvePath(descriptor.Path)
		if seen[key] != 1 {
			t.Errorf("operation %s route %s registered %d times, want 1", descriptor.ID, key, seen[key])
		}
	}
}

func routesTestOpenAPIToGinPath(path string) string {
	var out strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] != '{' {
			out.WriteByte(path[i])
			continue
		}
		out.WriteByte(':')
		i++
		for i < len(path) && path[i] != '}' {
			out.WriteByte(path[i])
			i++
		}
	}
	return out.String()
}

// TestTrainRoutesMatchGeneratedSpec checks every registered route matches the
// generated OpenAPI operation by path, method and operation id.
func TestTrainRoutesMatchGeneratedSpec(t *testing.T) {
	raw, err := generateOpenAPIDocument()
	if err != nil {
		t.Fatalf("generating the OpenAPI fragment: %v", err)
	}
	var document struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding generated OpenAPI fragment: %v", err)
	}

	endpoint := &routesTestEndpoint{}
	registerRoutes(endpoint, trainSpec, nil)
	actual := make(map[string]bool, len(endpoint.routes))
	for _, route := range endpoint.routes {
		key := route.method + " " + route.path
		if actual[key] {
			t.Errorf("duplicate registered route %s", key)
		}
		actual[key] = true
	}
	if len(actual) != len(trainOperations) {
		t.Fatalf("registered %d unique routes, want %d", len(actual), len(trainOperations))
	}

	type generatedOperation struct {
		method string
		path   string
	}
	byID := make(map[string]generatedOperation, len(trainOperations))
	generated := make(map[string]string, len(trainOperations))
	for path, item := range document.Paths {
		for method, operation := range item {
			upper := strings.ToUpper(method)
			if operation.OperationID == "" {
				t.Errorf("%s %s has no operationId", upper, path)
				continue
			}
			if _, duplicate := byID[operation.OperationID]; duplicate {
				t.Errorf("operationId %q appears more than once", operation.OperationID)
			}
			byID[operation.OperationID] = generatedOperation{method: upper, path: path}
			generated[upper+" "+path] = operation.OperationID
		}
	}
	if len(byID) != len(trainOperations) {
		t.Fatalf("generated spec has %d operations, want %d", len(byID), len(trainOperations))
	}
	if len(generated) != len(actual) {
		t.Fatalf("generated spec has %d routes, registered %d", len(generated), len(actual))
	}

	for key, id := range generated {
		method, relPath, _ := strings.Cut(key, " ")
		fullPath := trainSpec.ResolvePath(routesTestOpenAPIToGinPath(relPath))
		if !actual[method+" "+fullPath] {
			t.Errorf("generated operation %s (%s %s) is not registered at %s %s", id, method, relPath, method, fullPath)
		}
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		got, ok := byID[descriptor.ID]
		if !ok {
			t.Errorf("operation %s is missing from the generated spec", descriptor.ID)
			continue
		}
		if got.method != descriptor.Method || got.path != openAPIPath(descriptor.Path) {
			t.Errorf("%s generated at %s %s, want %s %s", descriptor.ID, got.method, got.path, descriptor.Method, openAPIPath(descriptor.Path))
		}
		if !actual[descriptor.Method+" "+trainSpec.ResolvePath(descriptor.Path)] {
			t.Errorf("%s is not registered at %s %s", descriptor.ID, descriptor.Method, trainSpec.ResolvePath(descriptor.Path))
		}
	}
	root := trainSpec.APIRoot()
	for key := range actual {
		method, fullPath, _ := strings.Cut(key, " ")
		relPath := strings.TrimPrefix(fullPath, root)
		if _, ok := generated[method+" "+openAPIPath(relPath)]; !ok {
			t.Errorf("registered route %s has no generated operation at %s", key, openAPIPath(relPath))
		}
	}
}

// TestTrainHandlerWatchUsesManager checks the registered watch route installs
// the Manager-backed watch handler and resolves projects through the manager.
func TestTrainHandlerWatchUsesManager(t *testing.T) {
	watchHandler := func(t *testing.T, env *watchTestEnv) gin.HandlerFunc {
		t.Helper()
		endpoint := &routesTestEndpoint{}
		registerRoutes(endpoint, trainSpec, env.manager)
		handler := endpoint.handler(trainWatchOperation.Method, trainSpec.ResolvePath(trainWatchOperation.Path))
		if handler == nil {
			t.Fatal("watch route is not registered")
		}
		return handler
	}

	t.Run("unknown project returns manager problem", func(t *testing.T) {
		env := newWatchTestManager(t, nil, nil)
		handler := watchHandler(t, env)
		ctx, cancel := watchTestContext(t)
		defer cancel()
		srv := newWatchTestServer(t, handler)
		resp := srv.openProject(t, ctx, "main", "acme/unknown")
		doc := assertWatchProblem(t, resp, http.StatusNotFound, "urn:devflow:not-found")
		if doc["title"] != "project not found" {
			t.Errorf("problem title = %v, want project not found", doc["title"])
		}
		srv.waitDone(t)
	})

	t.Run("invalid project returns manager problem", func(t *testing.T) {
		env := newWatchTestManager(t, nil, nil)
		handler := watchHandler(t, env)
		ctx, cancel := watchTestContext(t)
		defer cancel()
		srv := newWatchTestServer(t, handler)
		resp := srv.openProject(t, ctx, "main", "invalid")
		assertWatchProblem(t, resp, http.StatusBadRequest, "urn:devflow:invalid-argument")
		srv.waitDone(t)
	})

	t.Run("session default project streams ready frame", func(t *testing.T) {
		env, _ := newWatchTestEnv(t, nil)
		handler := watchHandler(t, env)
		ctx, cancel := watchTestContext(t)
		srv := newWatchTestServer(t, handler)
		resp := srv.open(t, ctx, "main")
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("watch status = %d, want 200", resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
			t.Errorf("Content-Type = %q, want text/event-stream", got)
		}
		frame := readWatchMessageFrame(t, bufio.NewReader(resp.Body))
		ready := decodeWatchReady(t, frame)
		if ready.Target != "main" {
			t.Errorf("ready target = %q, want main", ready.Target)
		}
		cancel()
		srv.waitDone(t)
	})
}
