package host

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
	"github.com/vislake/speed/pkg/mcp"
	"github.com/vislake/speed/pkg/ops"
)

const listenerConfigLocator = "listener:config"

type listenerConfigSource struct {
	document []byte
}

func (listenerConfigSource) Scheme() string { return "listener" }

func (s listenerConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

type listenerEchoInput struct {
	Message string `json:"message"`
}

type listenerEchoOutput struct {
	Message string `json:"message"`
	Session string `json:"session"`
}

type listenerSessionKey struct{}

var listenerEchoOperation = speedhttp.NewOperation[listenerEchoInput, listenerEchoOutput](
	"test.echo", http.MethodPost, "/test/echo",
	"Echo a message", "Returns the message and the session header sent with the call.",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "The message to echo.",
		Required:    true,
		Name:        "listenerEchoBody",
	},
	[]speedhttp.Response{{
		Status:      http.StatusOK,
		Description: "The echoed message and the session header.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}},
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{mcpServerName}, Description: "Echo a message"}),
)

func listenerEchoHandler(ctx context.Context, in listenerEchoInput) (listenerEchoOutput, error) {
	session, _ := ctx.Value(listenerSessionKey{}).(string)
	return listenerEchoOutput{Message: in.Message, Session: session}, nil
}

func listenerObserve(endpoint string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Test-Endpoint", endpoint)
		if session := c.GetHeader("Devflow-Session"); session != "" {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), listenerSessionKey{}, session))
		}
		c.Next()
	}
}

func listenerTestModule(fragment, document []byte, ready chan<- struct{}) core.Module {
	return core.Module{
		// The name sorts before host-web so this layer registers before the host
		// guard; the foreign Host cases fail if the guard moves below StageGuard.
		Name:     "host-test-listener",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Resources: []any{
			listenerConfigSource{document: document},
			speedhttp.Operations{listenerEchoOperation},
			speedhttp.Spec{
				Endpoint: endpointAPIName,
				Prefix:   endpointAPIName,
				Version:  "v1",
				Document: fragment,
			},
		},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			for _, name := range []string{endpointAPIName, endpointOpsName, endpointOtelName, endpointDashboardName} {
				endpoint, endpointErr := router.Endpoint(name)
				if endpointErr != nil {
					return endpointErr
				}
				endpoint.Use(speedhttp.Middleware{
					Name:    "listener-test-observe",
					Stage:   speedhttp.StageIdentify,
					Handler: listenerObserve(name),
				})
			}
			api, err := router.Endpoint(endpointAPIName)
			if err != nil {
				return err
			}
			api.Route(listenerEchoOperation.Method, "/api/v1"+listenerEchoOperation.Path,
				listenerEchoOperation.Handle(listenerEchoHandler))
			return nil
		},
		Serve: func(context.Context, *core.Registry, any) error {
			if ready != nil {
				close(ready)
			}
			return nil
		},
	}
}

type listenerAssembly struct {
	dispatcher speedhttp.Dispatcher
}

type listenerResponse struct {
	status int
	header http.Header
	body   []byte
}

func newListenerAssembly(t *testing.T, writeTimeout, drain time.Duration) *listenerAssembly {
	t.Helper()
	return newListenerAssemblyWith(t, writeTimeout, drain)
}

func newListenerAssemblyWith(t *testing.T, writeTimeout, drain time.Duration, extra ...core.Module) *listenerAssembly {
	t.Helper()
	document, err := json.Marshal(httpSections("127.0.0.1:0", writeTimeout, drain))
	if err != nil {
		t.Fatalf("marshalling the speed config sections: %v", err)
	}
	fragment, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{listenerEchoOperation})
	if err != nil {
		t.Fatalf("generating the test operation fragment: %v", err)
	}

	logFile := filepath.Join(t.TempDir(), "listener.log")
	ready := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(guardTestLoggerModule(t, logFile))
	reg.Register(speedhttp.Module())
	reg.Register(mcp.Module())
	reg.Register(ops.Module())
	reg.Register(webModule(false))
	reg.Register(listenerTestModule(fragment, document, ready))
	for _, module := range extra {
		reg.Register(module)
	}

	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", listenerConfigLocator})
	if err != nil {
		t.Fatalf("loading the listener config document: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-ready:
	case runErr := <-result:
		cancel()
		t.Fatalf("the listener assembly stopped before serving: %v", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the listener assembly did not reach Serve within 5s")
	}

	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		cancel()
		t.Fatalf("resolving the dispatcher: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("the listener assembly stopped with an error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the listener assembly did not stop within 5s")
		}
	})
	return &listenerAssembly{dispatcher: dispatcher}
}

func (a *listenerAssembly) request(t *testing.T, method, path, host string, headers map[string]string, body []byte) listenerResponse {
	t.Helper()
	return a.dispatch(t, endpointAPIName, method, path, host, headers, body, false)
}

func (a *listenerAssembly) dispatch(t *testing.T, endpoint, method, path, host string, headers map[string]string, body []byte, chunked bool) listenerResponse {
	t.Helper()
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Host = host
	if chunked {
		req.ContentLength = -1
		req.TransferEncoding = []string{"chunked"}
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	if err := a.dispatcher.Dispatch(t.Context(), endpoint, recorder, req); err != nil {
		t.Fatalf("dispatching %s %s: %v", method, path, err)
	}
	return listenerResponse{status: recorder.Code, header: recorder.Header(), body: recorder.Body.Bytes()}
}

const otelPriorityMaxBody = int64(4 << 20)

func otelPriorityModule(stopping *atomic.Bool) core.Module {
	return core.Module{
		Name:     "host-test-otel-priority",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			endpoint, err := router.Endpoint(endpointOtelName)
			if err != nil {
				return err
			}
			endpoint.Route(http.MethodPost, "/otel/v1/logs", func(c *gin.Context) {
				if stopping.Load() {
					c.Status(http.StatusServiceUnavailable)
					return
				}
				if c.GetHeader("Content-Type") != "application/x-protobuf" {
					c.Status(http.StatusUnsupportedMediaType)
					return
				}
				body, readErr := io.ReadAll(io.LimitReader(c.Request.Body, otelPriorityMaxBody+1))
				if readErr != nil {
					c.Status(http.StatusBadRequest)
					return
				}
				if int64(len(body)) > otelPriorityMaxBody {
					c.Status(http.StatusRequestEntityTooLarge)
					return
				}
				c.Status(http.StatusOK)
			})
			return nil
		},
	}
}

// TestListenerOtelEndpointStatusPriority checks that the otel endpoint does
// not impose its own early body limit, so telemetry's stopping, content type
// and size checks apply in the same order for Content-Length and chunked
// requests.
func TestListenerOtelEndpointStatusPriority(t *testing.T) {
	t.Parallel()
	var stopping atomic.Bool
	assembly := newListenerAssemblyWith(t, 5*time.Minute, 5*time.Second, otelPriorityModule(&stopping))
	body := bytes.Repeat([]byte("a"), int(otelPriorityMaxBody)+1)
	cases := []struct {
		name        string
		stopping    bool
		contentType string
		chunked     bool
		want        int
	}{
		{"stopping content length", true, "application/x-protobuf", false, http.StatusServiceUnavailable},
		{"stopping chunked", true, "application/json", true, http.StatusServiceUnavailable},
		{"content type content length", false, "application/json", false, http.StatusUnsupportedMediaType},
		{"content type chunked", false, "application/json", true, http.StatusUnsupportedMediaType},
		{"size content length", false, "application/x-protobuf", false, http.StatusRequestEntityTooLarge},
		{"size chunked", false, "application/x-protobuf", true, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stopping.Store(tc.stopping)
			response := assembly.dispatch(t, endpointOtelName, http.MethodPost, "/otel/v1/logs", "127.0.0.1",
				map[string]string{"Content-Type": tc.contentType}, body, tc.chunked)
			if response.status != tc.want {
				t.Fatalf("status = %d, want %d; body %s", response.status, tc.want, response.body)
			}
			if got := response.header.Get("X-Test-Endpoint"); got != endpointOtelName {
				t.Errorf("request reached endpoint %q, want %q", got, endpointOtelName)
			}
		})
	}
}

// TestListenerEndpoints checks that each endpoint answers its own paths and
// that a foreign Host is refused before identification or body limiting.
func TestListenerEndpoints(t *testing.T) {
	t.Parallel()
	assembly := newListenerAssembly(t, 5*time.Minute, 5*time.Second)

	cases := []struct {
		name     string
		method   string
		path     string
		host     string
		status   int
		endpoint string
	}{
		{"health", http.MethodGet, "/health", "127.0.0.1", http.StatusOK, endpointOpsName},
		{"ready", http.MethodGet, "/ready", "localhost:40800", http.StatusOK, endpointOpsName},
		{"openapi", http.MethodGet, "/openapi.json", "[::1]", http.StatusOK, endpointOpsName},
		{"unregistered api path", http.MethodGet, "/api/v1/missing", "127.0.0.1", http.StatusNotFound, endpointAPIName},
		{"api prefix itself", http.MethodGet, "/api", "127.0.0.1", http.StatusNotFound, endpointAPIName},
		{"unregistered otel path", http.MethodPost, "/otel/v1/logs", "127.0.0.1", http.StatusNotFound, endpointOtelName},
		{"otel prefix itself", http.MethodPost, "/otel", "127.0.0.1", http.StatusNotFound, endpointOtelName},
		{"root", http.MethodGet, "/", "127.0.0.1", http.StatusNotFound, endpointDashboardName},
		{"other dashboard path", http.MethodGet, "/missing", "127.0.0.1", http.StatusNotFound, endpointDashboardName},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := assembly.request(t, tc.method, tc.path, tc.host, nil, nil)
			if response.status != tc.status {
				t.Fatalf("%s %s answered %d, want %d; body %s", tc.method, tc.path, response.status, tc.status, response.body)
			}
			if got := response.header.Get("X-Test-Endpoint"); got != tc.endpoint {
				t.Errorf("%s %s reached endpoint %q, want %q", tc.method, tc.path, got, tc.endpoint)
			}
		})
	}

	for _, tc := range []struct {
		name string
		path string
	}{
		{"registered ops path", "/health"},
		{"registered api path", "/api/v1/test/echo"},
		{"unregistered api path", "/api/v1/missing"},
		{"otel path", "/otel/v1/logs"},
		{"unregistered root path", "/"},
		{"mcp path", "/mcp"},
	} {
		t.Run("foreign host on "+tc.name, func(t *testing.T) {
			response := assembly.request(t, http.MethodGet, tc.path, "evil.example", nil, nil)
			if response.status != http.StatusForbidden {
				t.Fatalf("GET %s with Host evil.example answered %d, want 403; body %s", tc.path, response.status, response.body)
			}
			if got := response.header.Get("X-Test-Endpoint"); got != "" {
				t.Errorf("GET %s with Host evil.example reached endpoint %q", tc.path, got)
			}
		})
	}

	t.Run("foreign host with oversized mcp body", func(t *testing.T) {
		body := bytes.Repeat([]byte("a"), 2<<20)
		response := assembly.request(t, http.MethodPost, "/mcp", "evil.example",
			map[string]string{"Content-Type": "application/json"}, body)
		if response.status != http.StatusForbidden {
			t.Fatalf("POST /mcp with Host evil.example and a %d-byte body answered %d, want 403; body %s",
				len(body), response.status, response.body)
		}
		if got := response.header.Get("X-Test-Endpoint"); got != "" {
			t.Errorf("POST /mcp with Host evil.example reached endpoint %q", got)
		}
	})
}

// TestListenerLocalHostname checks that the machine's own hostname is served,
// with and without a port, through the assembled web module.
func TestListenerLocalHostname(t *testing.T) {
	t.Parallel()
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Skip("os.Hostname is unavailable")
	}
	assembly := newListenerAssembly(t, 5*time.Minute, 5*time.Second)
	for _, host := range []string{hostname, hostname + ":40800"} {
		response := assembly.request(t, http.MethodGet, "/health", host, nil, nil)
		if response.status != http.StatusOK {
			t.Fatalf("GET /health with Host %q answered %d, want 200; body %s", host, response.status, response.body)
		}
	}
}

type listenerMCPResponse struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func listenerRPC(t *testing.T, assembly *listenerAssembly, body map[string]any, session string) listenerMCPResponse {
	t.Helper()
	headers := map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"MCP-Protocol-Version": "2025-11-25",
	}
	if session != "" {
		headers["Devflow-Session"] = session
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encoding the JSON-RPC request: %v", err)
	}
	response := assembly.request(t, http.MethodPost, "/mcp", "localhost", headers, encoded)
	if response.status != http.StatusOK {
		t.Fatalf("POST /mcp answered %d, want 200; body %s", response.status, response.body)
	}
	var decoded listenerMCPResponse
	if err := json.Unmarshal(response.body, &decoded); err != nil {
		t.Fatalf("decoding the JSON-RPC answer: %v; body %s", err, response.body)
	}
	if len(decoded.Error) > 0 && string(decoded.Error) != "null" {
		t.Fatalf("the JSON-RPC answer carries error %s", decoded.Error)
	}
	return decoded
}

// TestListenerMCP checks that a registered tool is listed and can be called
// through /mcp with the Devflow-Session header preserved.
func TestListenerMCP(t *testing.T) {
	t.Parallel()
	assembly := newListenerAssembly(t, 5*time.Minute, 5*time.Second)

	list := listenerRPC(t, assembly, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
		"params":  map[string]any{},
	}, "")
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &listed); err != nil {
		t.Fatalf("decoding tools/list: %v; result %s", err, list.Result)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name == "test.echo" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tools/list returned %+v, want test.echo", listed.Tools)
	}

	call := listenerRPC(t, assembly, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "test.echo",
			"arguments": map[string]any{
				"body": map[string]any{"message": "hello"},
			},
		},
	}, "listener-session")
	var called struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(call.Result, &called); err != nil {
		t.Fatalf("decoding tools/call: %v; result %s", err, call.Result)
	}
	if called.IsError {
		t.Fatalf("tools/call reported an error result: %s", call.Result)
	}
	if len(called.Content) != 1 || called.Content[0].Type != "text" {
		t.Fatalf("tools/call content is %+v, want one text item", called.Content)
	}
	var echoed listenerEchoOutput
	if err := json.Unmarshal([]byte(called.Content[0].Text), &echoed); err != nil {
		t.Fatalf("decoding the tool result %q: %v", called.Content[0].Text, err)
	}
	if echoed.Message != "hello" || echoed.Session != "listener-session" {
		t.Fatalf("the tool saw %+v, want message hello and session listener-session", echoed)
	}
}

func listenerLookup(t *testing.T, root any, keys ...string) any {
	t.Helper()
	value := root
	for i, key := range keys {
		object, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("the config document has no object at %v", keys[:i])
		}
		next, ok := object[key]
		if !ok {
			t.Fatalf("the config document has no key %q at %v", key, keys[:i+1])
		}
		value = next
	}
	return value
}

func listenerStrings(t *testing.T, value any) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("the value %v is not a list", value)
	}
	out := make([]string, len(items))
	for i, item := range items {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("the list item %v is not a string", item)
		}
		out[i] = text
	}
	return out
}

// TestListenerDocument checks that httpSections emits the configured listener,
// endpoints, MCP server and ops metadata.
func TestListenerDocument(t *testing.T) {
	t.Parallel()
	const address = "127.0.0.1:40700"
	const writeTimeout = 5 * time.Minute
	const drain = 7 * time.Second
	raw, err := json.Marshal(httpSections(address, writeTimeout, drain))
	if err != nil {
		t.Fatalf("marshalling httpSections: %v", err)
	}
	var document map[string]any
	if err = json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding the config document: %v", err)
	}
	if len(document) != 3 {
		keys := make([]string, 0, len(document))
		for key := range document {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		t.Errorf("the document has keys %v, want only http, mcp and ops", keys)
	}

	main := listenerLookup(t, document, "http", "listeners", mainListenerName).(map[string]any)
	if len(main) != 3 {
		t.Errorf("the main listener carries %v, want only address, write-timeout and drain-timeout", main)
	}
	if got := main["address"]; got != address {
		t.Errorf("main.address is %v, want %q", got, address)
	}
	if got := main["write-timeout"]; got != writeTimeout.String() {
		t.Errorf("main.write-timeout is %v, want %s", got, writeTimeout.String())
	}
	if got := main["drain-timeout"]; got != drain.String() {
		t.Errorf("main.drain-timeout is %v, want %q", got, drain.String())
	}
	for _, key := range []string{"read-header-timeout", "read-timeout", "idle-timeout"} {
		if _, present := main[key]; present {
			t.Errorf("main carries %q, want only the required limits", key)
		}
	}

	endpoints := []struct {
		name     string
		prefixes []string
	}{
		{endpointAPIName, []string{"/api", "/mcp"}},
		{endpointOpsName, []string{"/health", "/ready", "/openapi.json"}},
		{endpointOtelName, []string{"/otel"}},
		{endpointDashboardName, []string{"/"}},
	}
	for _, endpoint := range endpoints {
		if got := listenerLookup(t, document, "http", "endpoints", endpoint.name, "listener"); got != mainListenerName {
			t.Errorf("endpoint %s hangs on %v, want %s", endpoint.name, got, mainListenerName)
		}
		got := listenerStrings(t, listenerLookup(t, document, "http", "endpoints", endpoint.name, "prefixes"))
		if !slices.Equal(got, endpoint.prefixes) {
			t.Errorf("endpoint %s claims %v, want %v", endpoint.name, got, endpoint.prefixes)
		}
	}
	if got := listenerLookup(t, document, "http", "endpoints", endpointOtelName, "max-body-bytes"); got != float64(otelMaxBodyBytes) {
		t.Errorf("otel endpoint max-body-bytes = %v, want %d", got, otelMaxBodyBytes)
	}
	if _, present := listenerLookup(t, document, "http", "endpoints", endpointDashboardName).(map[string]any)["max-body-bytes"]; present {
		t.Error("dashboard endpoint carries max-body-bytes, want the default")
	}

	if got := listenerLookup(t, document, "mcp", "servers", mcpServerName, "endpoint"); got != endpointAPIName {
		t.Errorf("mcp server %s uses endpoint %v, want %s", mcpServerName, got, endpointAPIName)
	}
	if got := listenerLookup(t, document, "mcp", "servers", mcpServerName, "path"); got != mcpServerPath {
		t.Errorf("mcp server %s is mounted at %v, want %s", mcpServerName, got, mcpServerPath)
	}
	if got := listenerLookup(t, document, "ops", "endpoint"); got != endpointOpsName {
		t.Errorf("ops endpoint is %v, want %s", got, endpointOpsName)
	}
	if got := listenerLookup(t, document, "ops", "title"); got != "devflow" {
		t.Errorf("ops title is %v, want devflow", got)
	}
	if got := listenerLookup(t, document, "ops", "version"); got != "v1" {
		t.Errorf("ops version is %v, want v1", got)
	}
	if t.Failed() {
		t.Logf("the config document was %s", raw)
	}

	const otherWriteTimeout = 30 * time.Second
	otherRaw, err := json.Marshal(httpSections(address, otherWriteTimeout, drain))
	if err != nil {
		t.Fatalf("marshalling httpSections with another write timeout: %v", err)
	}
	var other map[string]any
	if err = json.Unmarshal(otherRaw, &other); err != nil {
		t.Fatalf("decoding the config document: %v", err)
	}
	if got := listenerLookup(t, other, "http", "listeners", mainListenerName, "write-timeout"); got != otherWriteTimeout.String() {
		t.Errorf("main.write-timeout is %v, want %s", got, otherWriteTimeout.String())
	}
}
