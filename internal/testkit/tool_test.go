package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const trainToolsManifestPath = "../train/mcp/tools.json"

type trainToolsManifest struct {
	Tools []trainToolManifestEntry `json:"tools"`
}

type trainToolManifestEntry struct {
	Name         string          `json:"name"`
	Title        string          `json:"title"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
}

func loadTrainToolsManifest(t testing.TB) trainToolsManifest {
	t.Helper()
	raw, err := os.ReadFile(trainToolsManifestPath)
	if err != nil {
		t.Fatalf("testkit test: reading %s: %v", trainToolsManifestPath, err)
	}
	var manifest trainToolsManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("testkit test: decoding %s: %v", trainToolsManifestPath, err)
	}
	if len(manifest.Tools) == 0 {
		t.Fatalf("testkit test: %s declares no tools", trainToolsManifestPath)
	}
	return manifest
}

func trainManifestToolNames(manifest trainToolsManifest) []string {
	names := make([]string, 0, len(manifest.Tools))
	for _, tool := range manifest.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func trainToolDisplayName(name string) string {
	return "mcp__devflow__" + strings.ReplaceAll(name, ".", "_")
}

func validateToolProjectSchema(t testing.TB, label string, schema json.RawMessage) {
	t.Helper()
	var input struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(schema, &input); err != nil {
		t.Fatalf("testkit test: %s input schema is not JSON: %v", label, err)
	}
	if input.Type != "object" {
		t.Errorf("%s input schema type = %q, want object", label, input.Type)
	}
	projectRaw, ok := input.Properties["project"]
	if !ok {
		t.Errorf("%s input schema has no top-level project property", label)
	} else {
		var project struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(projectRaw, &project); err != nil {
			t.Errorf("%s project property is not JSON: %v", label, err)
		} else if project.Type != "string" {
			t.Errorf("%s project property type = %q, want string", label, project.Type)
		}
	}
	if slices.Contains(input.Required, "project") {
		t.Errorf("%s input schema marks project required, want optional with session default", label)
	}
	bodyRaw, hasBody := input.Properties["body"]
	if !hasBody {
		return
	}
	var body struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(bodyRaw, &body); err != nil {
		t.Errorf("%s body schema is not JSON: %v", label, err)
		return
	}
	if _, hasProject := body.Properties["project"]; hasProject {
		t.Errorf("%s body schema declares project, want top-level project only", label)
	}
}

// TestToolTrainManifest checks the train tool names and schemas in the
// repository's train MCP manifest, including their devflow display mapping.
func TestToolTrainManifest(t *testing.T) {
	t.Parallel()
	manifest := loadTrainToolsManifest(t)
	cases := []struct {
		name    string
		display string
	}{
		{name: "train.accept", display: "mcp__devflow__train_accept"},
		{name: "train.cancel", display: "mcp__devflow__train_cancel"},
		{name: "train.config", display: "mcp__devflow__train_config"},
		{name: "train.segment", display: "mcp__devflow__train_segment"},
		{name: "train.pause", display: "mcp__devflow__train_pause"},
		{name: "train.report", display: "mcp__devflow__train_report"},
		{name: "train.resume", display: "mcp__devflow__train_resume"},
		{name: "train.retry", display: "mcp__devflow__train_retry"},
		{name: "train.status", display: "mcp__devflow__train_status"},
		{name: "train.submit", display: "mcp__devflow__train_submit"},
		{name: "train.sync", display: "mcp__devflow__train_sync"},
	}
	if len(manifest.Tools) != len(cases) {
		t.Fatalf("%s declares %d tools, want %d", trainToolsManifestPath, len(manifest.Tools), len(cases))
	}
	entries := make(map[string]trainToolManifestEntry, len(manifest.Tools))
	for _, entry := range manifest.Tools {
		if _, duplicate := entries[entry.Name]; duplicate {
			t.Errorf("%s declares tool %s more than once", trainToolsManifestPath, entry.Name)
		}
		entries[entry.Name] = entry
		if entry.Name == "train.watch" {
			t.Errorf("%s declares SSE-only tool train.watch", trainToolsManifestPath)
		}
		if strings.Contains(entry.Name, "merge-train") {
			t.Errorf("%s declares legacy merge-train tool %s", trainToolsManifestPath, entry.Name)
		}
		validateToolProjectSchema(t, entry.Name, entry.InputSchema)
		if len(entry.OutputSchema) > 0 && !json.Valid(entry.OutputSchema) {
			t.Errorf("%s output schema for %s is not valid JSON", trainToolsManifestPath, entry.Name)
		}
	}

	wantNames := make([]string, 0, len(cases))
	for _, tc := range cases {
		wantNames = append(wantNames, tc.name)
	}
	slices.Sort(wantNames)
	gotNames := trainManifestToolNames(manifest)
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("%s tool names = %v, want %v", trainToolsManifestPath, gotNames, wantNames)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, ok := entries[tc.name]; !ok {
				t.Fatalf("%s does not declare %s", trainToolsManifestPath, tc.name)
			}
			if got := trainToolDisplayName(tc.name); got != tc.display {
				t.Errorf("trainToolDisplayName(%q) = %q, want %q", tc.name, got, tc.display)
			}
			display := trainToolDisplayName(tc.name)
			if strings.Contains(display, "mcp__merge-train__") {
				t.Errorf("display name %q uses the legacy merge-train server name", display)
			}
			if !strings.HasPrefix(display, "mcp__devflow__train_") {
				t.Errorf("display name %q lacks the mcp__devflow__train_ prefix", display)
			}
		})
	}
}

func (s *sessionTestMCP) addFullTool(tool *mcp.Tool, handler mcp.ToolHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools = append(s.tools, func(server *mcp.Server) {
		server.AddTool(tool, handler)
	})
}

func toolTestOKHandler(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return sessionTestText(`{"ok":true}`), nil
}

func toolTestByName(tools []Tool) map[string]Tool {
	out := make(map[string]Tool, len(tools))
	for _, tool := range tools {
		out[tool.Name] = tool
	}
	return out
}

// TestFakeSessionListTools checks tools/list pagination, tool metadata and raw
// input and output schemas returned by ListTools and Tools.
func TestFakeSessionListTools(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{pageSize: 1}
	state.addFullTool(&mcp.Tool{
		Name:        "test.first",
		Title:       "First Tool",
		Description: "The first test tool",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"project": map[string]any{"type": "string"},
			},
			"additionalProperties": false,
		},
		OutputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status": map[string]any{"type": "string"},
			},
		},
	}, toolTestOKHandler)
	state.addFullTool(&mcp.Tool{
		Name:        "test.second",
		Title:       "Second Tool",
		Description: "The second test tool",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"body": map[string]any{"type": "object"},
			},
		},
	}, toolTestOKHandler)
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "list-tools-key")
	t.Cleanup(s.Exit)

	tools, err := s.Tools()
	if err != nil {
		t.Fatalf("Tools() error = %v, want nil", err)
	}
	if len(tools) != 2 {
		t.Fatalf("Tools() returned %d tools, want 2", len(tools))
	}
	byName := toolTestByName(tools)
	first, ok := byName["test.first"]
	if !ok {
		t.Fatalf("Tools() returned %v, want test.first", tools)
	}
	if first.Title != "First Tool" || first.Description != "The first test tool" {
		t.Errorf("test.first = %+v, want title and description from tools/list", first)
	}
	if !json.Valid(first.InputSchema) {
		t.Errorf("test.first InputSchema = %q, want valid JSON", first.InputSchema)
	}
	if !sessionTestJSONEqual(t,
		string(first.InputSchema),
		`{"type":"object","properties":{"project":{"type":"string"}},"additionalProperties":false}`) {
		t.Errorf("test.first InputSchema = %s, want the raw server schema", first.InputSchema)
	}
	if !json.Valid(first.OutputSchema) {
		t.Errorf("test.first OutputSchema = %q, want valid JSON", first.OutputSchema)
	}
	if !sessionTestJSONEqual(t,
		string(first.OutputSchema),
		`{"type":"object","properties":{"status":{"type":"string"}}}`) {
		t.Errorf("test.first OutputSchema = %s, want the raw server schema", first.OutputSchema)
	}

	second, ok := byName["test.second"]
	if !ok {
		t.Fatalf("Tools() returned %v, want test.second", tools)
	}
	if second.Title != "Second Tool" || second.Description != "The second test tool" {
		t.Errorf("test.second = %+v, want title and description from tools/list", second)
	}
	if !sessionTestJSONEqual(t,
		string(second.InputSchema),
		`{"type":"object","properties":{"body":{"type":"object"}}}`) {
		t.Errorf("test.second InputSchema = %s, want the raw server schema", second.InputSchema)
	}
	if len(second.OutputSchema) != 0 {
		t.Errorf("test.second OutputSchema = %s, want nil for a tool without one", second.OutputSchema)
	}

	listRequests := 0
	for _, req := range state.recorded() {
		if bytes.Contains(req.Body, []byte(`"tools/list"`)) {
			listRequests++
		}
	}
	if listRequests != 2 {
		t.Errorf("tools/list requests = %d, want 2 pages", listRequests)
	}
}

// TestFakeSessionToolLookup checks Tool found and missing results, pagination
// lookup, and error propagation from a canceled context.
func TestFakeSessionToolLookup(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{pageSize: 1}
	state.addFullTool(&mcp.Tool{
		Name:        "test.alpha",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, toolTestOKHandler)
	state.addFullTool(&mcp.Tool{
		Name:        "test.beta",
		Title:       "Beta",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, toolTestOKHandler)
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "tool-lookup-key")
	t.Cleanup(s.Exit)

	ctx, cancel := context.WithTimeout(context.Background(), sessionTestTimeout)
	defer cancel()
	tool, found, err := s.Tool(ctx, "test.beta")
	if err != nil || !found {
		t.Fatalf("Tool(test.beta) = (%+v, %v, %v), want found without error", tool, found, err)
	}
	if tool.Name != "test.beta" || tool.Title != "Beta" {
		t.Errorf("Tool(test.beta) = %+v, want test.beta with title Beta", tool)
	}

	if _, alphaFound, alphaErr := s.Tool(ctx, "test.alpha"); alphaErr != nil || !alphaFound {
		t.Fatalf("Tool(test.alpha) = (found %v, err %v), want found without error", alphaFound, alphaErr)
	}

	missing, found, err := s.Tool(ctx, "test.missing")
	if err != nil || found {
		t.Fatalf("Tool(test.missing) = (%+v, %v, %v), want not found without error", missing, found, err)
	}
	if missing.Name != "" || missing.Title != "" || missing.Description != "" ||
		missing.InputSchema != nil || missing.OutputSchema != nil {
		t.Errorf("missing Tool = %+v, want the zero value", missing)
	}

	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, _, err := s.Tool(canceled, "test.alpha"); err == nil {
		t.Fatal("Tool with a canceled context returned no error")
	}
}

// TestFakeSessionToolsTimeout checks that Tools and ListTools return bounded
// errors when the service does not answer.
func TestFakeSessionToolsTimeout(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	s := Connect(t, srv.URL, "tools-timeout-key")
	t.Cleanup(s.Exit)
	s.callTimeout = 200 * time.Millisecond

	result := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := s.Tools()
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("Tools() returned no error against an unresponsive service")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("Tools() took %s, want it to return soon after the %s timeout", elapsed, s.callTimeout)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Tools() did not return within the bounded timeout")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.ListTools(ctx); err == nil {
		t.Fatal("ListTools() returned no error with an expired context")
	}
}

// TestFakeSessionToolsServerError checks that a service answering with an HTTP
// error does not make Tools or Tool fail the test and returns the error.
func TestFakeSessionToolsServerError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "mcp unavailable", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	s := Connect(t, srv.URL, "tools-error-key")
	t.Cleanup(s.Exit)
	s.callTimeout = 2 * time.Second

	if _, err := s.Tools(); err == nil {
		t.Fatal("Tools() returned no error from an HTTP 500 service")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, found, err := s.Tool(ctx, "test.any"); err == nil || found {
		t.Fatalf("Tool(test.any) = (found %v, err %v), want an error without a tool", found, err)
	}
}

// TestFakeSessionToolsAfterExit checks that tool listing returns errors rather
// than failing the test after Exit.
func TestFakeSessionToolsAfterExit(t *testing.T) {
	t.Parallel()
	capture := &sessionTestCaptureTB{TB: t}
	s := newFakeSession(capture, "http://127.0.0.1:1", "tools-after-exit-key")
	s.Exit()

	if _, err := s.Tools(); !errors.Is(err, errSessionExited) {
		t.Errorf("Tools() after Exit error = %v, want errSessionExited", err)
	}
	if _, err := s.ListTools(context.Background()); !errors.Is(err, errSessionExited) {
		t.Errorf("ListTools() after Exit error = %v, want errSessionExited", err)
	}
	if _, found, err := s.Tool(context.Background(), "test.any"); !errors.Is(err, errSessionExited) || found {
		t.Errorf("Tool() after Exit = (found %v, err %v), want errSessionExited", found, err)
	}
	if capture.Failed() {
		t.Fatalf("tool listing after Exit failed the test: %s", strings.Join(capture.messagesCopy(), "\n"))
	}
}

// TestFakeSessionToolsReconnectAfterRestart checks that tool listing reconnects
// when a restarted stateful service no longer knows the MCP session and that a
// downed service returns an error before later recovery.
func TestFakeSessionToolsReconnectAfterRestart(t *testing.T) {
	t.Parallel()
	first := &sessionTestMCP{stateful: true}
	first.addFullTool(&mcp.Tool{
		Name:        "test.old",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, toolTestOKHandler)
	firstServer := first.startRestartable(t)
	addr := firstServer.Listener.Addr().String()
	s := Connect(t, firstServer.URL, "tools-restart-key")
	t.Cleanup(s.Exit)

	tools, err := s.Tools()
	if err != nil {
		t.Fatalf("first Tools() error = %v, want nil", err)
	}
	if _, ok := toolTestByName(tools)["test.old"]; !ok {
		t.Fatalf("first Tools() = %v, want test.old", tools)
	}
	firstServer.Close()

	second := &sessionTestMCP{stateful: true}
	second.addFullTool(&mcp.Tool{
		Name:        "test.new",
		Title:       "New",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, toolTestOKHandler)
	secondServer := second.start(t, addr)

	tools, err = s.Tools()
	if err != nil {
		t.Fatalf("Tools() after stateful restart error = %v, want reconnect", err)
	}
	byName := toolTestByName(tools)
	if _, ok := byName["test.new"]; !ok {
		t.Fatalf("Tools() after restart = %v, want test.new", tools)
	}
	if _, ok := byName["test.old"]; ok {
		t.Errorf("Tools() after restart = %v, want test.old gone", tools)
	}
	secondServer.Close()

	if _, downErr := s.Tools(); downErr == nil {
		t.Fatal("Tools() while service is down returned no error")
	}

	third := &sessionTestMCP{stateful: true}
	third.addFullTool(&mcp.Tool{
		Name:        "test.third",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, toolTestOKHandler)
	third.start(t, addr)
	tools, err = s.Tools()
	if err != nil {
		t.Fatalf("Tools() after recovery error = %v, want nil", err)
	}
	if _, ok := toolTestByName(tools)["test.third"]; !ok {
		t.Fatalf("Tools() after recovery = %v, want test.third", tools)
	}
}

// TestFakeSessionToolsConcurrent checks that Tools, Tool and Call can run
// concurrently on one FakeSession.
func TestFakeSessionToolsConcurrent(t *testing.T) {
	t.Parallel()
	state := &sessionTestMCP{pageSize: 1}
	state.addFullTool(&mcp.Tool{
		Name:        "test.alpha",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, toolTestOKHandler)
	state.addFullTool(&mcp.Tool{
		Name:        "test.beta",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, toolTestOKHandler)
	srv := state.start(t, "")
	s := Connect(t, srv.URL, "tools-concurrent-key")
	t.Cleanup(s.Exit)

	const (
		workers    = 8
		iterations = 5
	)
	var wg sync.WaitGroup
	errs := make(chan error, workers*iterations*3)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				tools, err := s.Tools()
				if err != nil {
					errs <- fmt.Errorf("Tools: %w", err)
					continue
				}
				if len(tools) != 2 {
					errs <- fmt.Errorf("Tools returned %d tools, want 2", len(tools))
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), sessionTestTimeout)
				tool, found, err := s.Tool(ctx, "test.beta")
				cancel()
				if err != nil {
					errs <- fmt.Errorf("Tool(test.beta): %w", err)
					continue
				}
				if !found || tool.Name != "test.beta" {
					errs <- fmt.Errorf("Tool(test.beta) = (%+v, %v), want test.beta", tool, found)
					continue
				}
				result := s.Call("test.alpha", nil)
				if result.Err != nil {
					errs <- fmt.Errorf("Call(test.alpha): %w", result.Err)
					continue
				}
				if result.Status != http.StatusOK {
					errs <- fmt.Errorf("Call(test.alpha) status = %d, want 200", result.Status)
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestToolConvert(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"type":"object","properties":{}}`)
	tool, err := convertTool(&mcp.Tool{
		Name:         "test.raw",
		Title:        "Raw",
		Description:  "Raw schema tool",
		InputSchema:  raw,
		OutputSchema: raw,
	})
	if err != nil {
		t.Fatalf("convertTool() error = %v, want nil", err)
	}
	if tool.Name != "test.raw" || tool.Title != "Raw" || tool.Description != "Raw schema tool" {
		t.Errorf("convertTool() = %+v, want name, title and description", tool)
	}
	if string(tool.InputSchema) != string(raw) || string(tool.OutputSchema) != string(raw) {
		t.Errorf("convertTool() schemas = (%s, %s), want raw schema preserved", tool.InputSchema, tool.OutputSchema)
	}

	if _, err := convertTool(nil); err == nil {
		t.Fatal("convertTool(nil) returned no error")
	}
	if _, err := convertTools([]*mcp.Tool{nil}); err == nil {
		t.Fatal("convertTools with a null tool returned no error")
	}
	invalid := &mcp.Tool{Name: "test.invalid", InputSchema: func() {}}
	if _, err := convertTool(invalid); err == nil {
		t.Fatal("convertTool with an unencodable input schema returned no error")
	}
}

// TestFakeSessionHarnessToolsBeforeAndAfterTrain checks FakeSession tool
// listing against the devflow harness with train disabled and then enabled.
func TestFakeSessionHarnessToolsBeforeAndAfterTrain(t *testing.T) {
	manifest := loadTrainToolsManifest(t)
	wantTrain := trainManifestToolNames(manifest)
	manifestByName := make(map[string]trainToolManifestEntry, len(manifest.Tools))
	for _, entry := range manifest.Tools {
		manifestByName[entry.Name] = entry
	}

	h := NewHarness(t)
	h.Start()
	s := Connect(t, h.URL(), "harness-tools-key")
	t.Cleanup(s.Exit)

	tools, err := s.Tools()
	if err != nil {
		t.Fatalf("Tools() with train disabled error = %v", err)
	}
	before := toolTestByName(tools)
	for _, name := range wantTrain {
		if _, ok := before[name]; ok {
			t.Errorf("default Harness exposed train tool %s", name)
		}
	}

	h.Restart(WithTrain())
	tools, err = s.Tools()
	if err != nil {
		t.Fatalf("Tools() with train enabled error = %v", err)
	}
	after := toolTestByName(tools)
	var gotTrain []string
	for name := range after {
		if strings.HasPrefix(name, "train.") {
			gotTrain = append(gotTrain, name)
		}
	}
	slices.Sort(gotTrain)
	if !slices.Equal(gotTrain, wantTrain) {
		t.Fatalf("Harness train tools = %v, want %v", gotTrain, wantTrain)
	}
	for _, name := range wantTrain {
		tool, ok := after[name]
		if !ok {
			t.Errorf("Harness lacks train tool %s", name)
			continue
		}
		entry := manifestByName[name]
		if tool.Title != entry.Title {
			t.Errorf("%s title = %q, want %q", name, tool.Title, entry.Title)
		}
		if tool.Description != entry.Description {
			t.Errorf("%s description = %q, want %q", name, tool.Description, entry.Description)
		}
		validateToolProjectSchema(t, name, tool.InputSchema)
		if !sessionTestJSONEqual(t, string(tool.InputSchema), string(entry.InputSchema)) {
			t.Errorf("%s input schema differs from %s:\n got %s\nwant %s",
				name, trainToolsManifestPath, tool.InputSchema, entry.InputSchema)
		}
		if len(entry.OutputSchema) == 0 {
			if len(tool.OutputSchema) != 0 {
				t.Errorf("%s has output schema %s, want none", name, tool.OutputSchema)
			}
		} else if !sessionTestJSONEqual(t, string(tool.OutputSchema), string(entry.OutputSchema)) {
			t.Errorf("%s output schema differs from %s:\n got %s\nwant %s",
				name, trainToolsManifestPath, tool.OutputSchema, entry.OutputSchema)
		}
	}
	if _, ok := after["train.watch"]; ok {
		t.Error("Harness exposed SSE-only train.watch as an MCP tool")
	}
	h.Stop()
}
