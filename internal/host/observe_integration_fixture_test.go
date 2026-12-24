package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const (
	observeIntegrationAlpha = "acme/alpha"
	observeIntegrationBeta  = "acme/beta"
)

type observeIntegrationBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *observeIntegrationBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *observeIntegrationBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type observeIntegrationFixture struct {
	t      *testing.T
	env    *sandbox.Env
	github *fakegithub.Server

	dir        string
	dataDir    string
	configPath string
	config     Config
	clk        *testclock.Clock
	diag       observeIntegrationBuffer
	repos      map[string]*sandbox.Repo

	inst   *Instance
	client *http.Client
}

// newObserveIntegrationFixture appends trainBlock verbatim to the fixture
// config; an empty block leaves the loaded production defaults, train and
// observe enabled. The fixture always writes peers.enabled: false because peers
// defaults on in production but integration tests must not connect to a real
// Broker. Tests that need a disabled baseline pass explicit false entries.
func newObserveIntegrationFixture(t *testing.T, trainBlock string) *observeIntegrationFixture {
	t.Helper()
	return newObserveIntegrationFixtureWithSandbox(t, trainBlock, true)
}

func newObserveIntegrationFixtureWithSandbox(t *testing.T, trainBlock string, useSandbox bool) *observeIntegrationFixture {
	t.Helper()
	f := &observeIntegrationFixture{
		t:     t,
		repos: map[string]*sandbox.Repo{},
	}
	if useSandbox {
		f.env = sandbox.Setup(t)
	}
	f.github = fakegithub.New(t, func() time.Time { return startTestFixedTime })
	f.dir = t.TempDir()
	f.dataDir = filepath.Join(f.dir, "data")
	rules := filepath.Join(f.dir, "rules.yaml")
	if err := os.WriteFile(rules, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatalf("write rules file: %v", err)
	}
	content := fmt.Sprintf(
		"host:\n  data-dir: %s\nexternal:\n  github-api: %s\n  poll-interval: 1h\nreconcile:\n  rules: %s\n  interval: 1h\n  grace: 20m\n%s"+
			"peers:\n  enabled: false\n",
		strconv.Quote(f.dataDir), strconv.Quote(f.github.URL()), strconv.Quote(rules), trainBlock,
	)
	f.configPath = filepath.Join(f.dir, "config.yaml")
	if err := os.WriteFile(f.configPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return f
}

func (f *observeIntegrationFixture) start() {
	f.t.Helper()
	if f.inst != nil {
		f.t.Fatal("observe integration fixture started twice")
	}
	c, err := LoadConfig(f.configPath)
	if err != nil {
		f.t.Fatalf("LoadConfig(%s): %v", f.configPath, err)
	}
	c.Address = "127.0.0.1:0"
	c.WriteTimeout = 5 * time.Second
	c.Drain = 2 * time.Second
	f.config = c
	f.clk = testclock.New(startTestFixedTime)
	inst := startTestStart(f.t, context.Background(), StartOptions{
		DataDir: f.dataDir,
		Clock:   f.clk,
		Load:    func() (Config, error) { return c, nil },
		Modules: func(loaded Config) []core.Module {
			return DefaultModules(loaded, f.clk)
		},
		Stderr: &f.diag,
	})
	f.inst = inst
	f.client = startTestHTTPClient(f.t)
}

func (f *observeIntegrationFixture) url() string {
	f.t.Helper()
	if f.inst == nil {
		f.t.Fatal("observe integration fixture is not started")
	}
	return "http://" + f.inst.Addr()
}

func (f *observeIntegrationFixture) repo(project string) *sandbox.Repo {
	f.t.Helper()
	if f.env == nil {
		f.t.Fatalf("project repository %q requested without a sandbox", project)
	}
	if repo, ok := f.repos[project]; ok {
		return repo
	}
	repo := f.env.Repo(project)
	f.github.SetRepo(project, fakegithub.Repo{Heads: repo.RemoteHeads})
	f.repos[project] = repo
	return repo
}

type observeIntegrationResponse struct {
	status int
	header http.Header
	body   []byte
}

func (f *observeIntegrationFixture) request(method, path string, headers map[string]string, body any) observeIntegrationResponse {
	f.t.Helper()
	var reader io.Reader
	switch value := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(value)
	case string:
		reader = strings.NewReader(value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			f.t.Fatalf("encode %s %s body: %v", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, f.url()+path, reader)
	if err != nil {
		f.t.Fatalf("build %s %s: %v", method, path, err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			f.t.Errorf("close %s %s response: %v", method, path, closeErr)
		}
	}()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatalf("read %s %s response: %v", method, path, err)
	}
	header := make(http.Header, len(resp.Header))
	for name, values := range resp.Header {
		header[name] = slices.Clone(values)
	}
	return observeIntegrationResponse{status: resp.StatusCode, header: header, body: raw}
}

func observeIntegrationExpectSuccess(t *testing.T, res observeIntegrationResponse) map[string]any {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body %s", res.status, res.body)
	}
	if media := observeIntegrationMediaType(res.header.Get("Content-Type")); media != "application/json" {
		t.Errorf("response Content-Type = %q, want application/json", res.header.Get("Content-Type"))
	}
	var decoded map[string]any
	if err := json.Unmarshal(res.body, &decoded); err != nil {
		t.Fatalf("decode JSON response %q: %v", string(res.body), err)
	}
	return decoded
}

func observeIntegrationMediaType(value string) string {
	parsed, _, err := mime.ParseMediaType(value)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(value))
	}
	return strings.ToLower(parsed)
}

func observeIntegrationProjectPath(path, project string) string {
	if project == "" {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "project=" + url.QueryEscape(project)
}

func (f *observeIntegrationFixture) registerProject(project string) *sandbox.Repo {
	f.t.Helper()
	repo := f.repo(project)
	res := f.request(http.MethodPost, "/api/v1/projects", nil, map[string]any{
		"path":   repo.Path(),
		"target": "main",
	})
	if res.status != http.StatusOK {
		f.t.Fatalf("register project %q: status %d, body %s", project, res.status, res.body)
	}
	var reply struct {
		Name   string `json:"name"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(res.body, &reply); err != nil {
		f.t.Fatalf("decode project registration %q response %s: %v", project, res.body, err)
	}
	if reply.Name != project || reply.Target != "main" {
		f.t.Fatalf("project registration %q returned %+v, want name %q target main", project, reply, project)
	}
	return repo
}

func (f *observeIntegrationFixture) mcpPost(body map[string]any, sessionKey string, headers map[string]string) observeIntegrationResponse {
	f.t.Helper()
	merged := map[string]string{}
	has := func(name string) bool {
		for key := range merged {
			if strings.EqualFold(key, name) {
				return true
			}
		}
		return false
	}
	if sessionKey != "" {
		merged["Devflow-Session"] = sessionKey
	}
	for name, value := range headers {
		merged[name] = value
	}
	if !has("Content-Type") {
		merged["Content-Type"] = "application/json"
	}
	if !has("Accept") {
		merged["Accept"] = "application/json, text/event-stream"
	}
	if !has("MCP-Protocol-Version") {
		merged["MCP-Protocol-Version"] = "2025-11-25"
	}
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatalf("encode MCP request %v: %v", body, err)
	}
	return f.request(http.MethodPost, "/mcp", merged, raw)
}

func observeIntegrationMCPEnvelope(t *testing.T, res observeIntegrationResponse) (json.RawMessage, json.RawMessage) {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("POST /mcp answered %d, want 200; body %s", res.status, res.body)
	}
	if got := observeIntegrationMediaType(res.header.Get("Content-Type")); got != "application/json" {
		t.Errorf("POST /mcp Content-Type = %q, want application/json", res.header.Get("Content-Type"))
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(res.body, &envelope); err != nil {
		t.Fatalf("decode JSON-RPC envelope %s: %v", res.body, err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		t.Fatalf("JSON-RPC error: %s", envelope.Error)
	}
	return envelope.Result, envelope.Error
}

func (f *observeIntegrationFixture) mcpCall(method string, params any, sessionKey string) json.RawMessage {
	f.t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	res := f.mcpPost(body, sessionKey, nil)
	result, _ := observeIntegrationMCPEnvelope(f.t, res)
	return result
}

type observeIntegrationTool struct {
	Name        string         `json:"name"`
	InputSchema map[string]any `json:"inputSchema"`
}

type observeIntegrationToolCall struct {
	isError bool
	text    string
	raw     []byte
}

func (f *observeIntegrationFixture) callTool(name string, arguments map[string]any, sessionKey string) observeIntegrationToolCall {
	f.t.Helper()
	if arguments == nil {
		arguments = map[string]any{}
	}
	res := f.mcpPost(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": arguments},
	}, sessionKey, nil)
	resultRaw, _ := observeIntegrationMCPEnvelope(f.t, res)
	var result struct {
		IsError           bool              `json:"isError"`
		Content           []json.RawMessage `json:"content"`
		StructuredContent json.RawMessage   `json:"structuredContent"`
	}
	if err := json.Unmarshal(resultRaw, &result); err != nil {
		f.t.Fatalf("decode tools/call result %s: %v", resultRaw, err)
	}
	text := ""
	for _, contentRaw := range result.Content {
		var item struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(contentRaw, &item); err != nil {
			continue
		}
		if item.Type == "text" {
			text = item.Text
			break
		}
	}
	if text == "" && len(result.StructuredContent) > 0 && string(result.StructuredContent) != "null" {
		text = string(result.StructuredContent)
	}
	return observeIntegrationToolCall{isError: result.IsError, text: text, raw: res.body}
}

func observeIntegrationNewSessionKey(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("generate session key: %v", err)
	}
	return hex.EncodeToString(buf)
}

func (f *observeIntegrationFixture) registerSession(name, project string) string {
	f.t.Helper()
	key := observeIntegrationNewSessionKey(f.t)
	args := map[string]any{"name": name, "takeover": true}
	if project != "" {
		args["project"] = project
		args["directory"] = f.repo(project).Path()
	}
	call := f.callTool("session.register", map[string]any{"body": args}, key)
	if call.isError {
		f.t.Fatalf("session.register %q failed: %s", name, call.text)
	}
	var reply struct {
		Name    string  `json:"name"`
		Project *string `json:"project"`
	}
	if err := json.Unmarshal([]byte(call.text), &reply); err != nil {
		f.t.Fatalf("decode session.register response %q: %v", call.text, err)
	}
	if reply.Name != name {
		f.t.Errorf("session.register returned name %q, want %q", reply.Name, name)
	}
	if project == "" {
		if reply.Project != nil {
			f.t.Errorf("projectless session.register returned project %v, want null", *reply.Project)
		}
	} else if reply.Project == nil || *reply.Project != project {
		f.t.Errorf("session.register returned project %v, want %q", reply.Project, project)
	}
	return key
}

func (f *observeIntegrationFixture) toolsList() []observeIntegrationTool {
	f.t.Helper()
	raw := f.mcpCall("tools/list", map[string]any{}, "")
	var result struct {
		Tools []observeIntegrationTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		f.t.Fatalf("decode tools/list result %s: %v", raw, err)
	}
	return result.Tools
}

func (f *observeIntegrationFixture) logText() string {
	f.t.Helper()
	raw, err := os.ReadFile(pathsOf(f.dataDir).Log)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		f.t.Fatalf("read service log: %v", err)
	}
	return string(raw)
}

func observeIntegrationOpenAPIOperations(t *testing.T, doc map[string]any) map[string]map[string]any {
	t.Helper()
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatalf("OpenAPI document has no paths object: %v", doc["paths"])
	}
	byID := map[string]map[string]any{}
	for path, rawItem := range paths {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		for method, rawOp := range item {
			op, ok := rawOp.(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			if id == "" {
				continue
			}
			if _, duplicate := byID[id]; duplicate {
				t.Errorf("OpenAPI operationId %q appears more than once", id)
			}
			copyOp := make(map[string]any, len(op)+2)
			for k, v := range op {
				copyOp[k] = v
			}
			copyOp["x-test-path"] = path
			copyOp["x-test-method"] = method
			byID[id] = copyOp
		}
	}
	return byID
}
