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
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/mcp/events"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

const (
	trainIntegrationAlpha = "acme/alpha"
	trainIntegrationBeta  = "acme/beta"
	trainIntegrationLazy  = "acme/lazy"

	trainIntegrationProjectDescription = "Project full name owner/repo; omitted uses the current session's default project; HTTP calls without a session and train.event subscriptions must provide it."

	trainIntegrationSecret = "gho_train_integration_secret_do_not_leak_9f3a"

	trainIntegrationEnabledConfig = "train:\n  enabled: true\n"
)

var trainIntegrationTrainTableNames = []string{
	"train_actions",
	"train_check_runs",
	"train_events",
	"train_failures",
	"train_runs",
	"train_segments",
	"train_targets",
}

type trainIntegrationExpectedOperation struct {
	id           string
	method       string
	path         string
	statuses     []string
	successMedia string
}

var trainIntegrationExpectedOperations = []trainIntegrationExpectedOperation{
	{
		id: "train.status", method: http.MethodGet, path: "/api/v1/trains/{target}/status",
		statuses:     []string{"200", "400", "404", "409", "500", "502", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.submit", method: http.MethodPost, path: "/api/v1/trains/submit",
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500", "502", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.cancel", method: http.MethodPost, path: "/api/v1/trains/segments/{id}/cancel",
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500"},
		successMedia: "application/json",
	},
	{
		id: "train.retry", method: http.MethodPost, path: "/api/v1/trains/segments/{id}/retry",
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500"},
		successMedia: "application/json",
	},
	{
		id: "train.accept", method: http.MethodPost, path: "/api/v1/trains/segments/{id}/accept",
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500"},
		successMedia: "application/json",
	},
	{
		id: "train.events", method: http.MethodGet, path: "/api/v1/trains/{target}/events",
		statuses:     []string{"200", "400", "404", "410", "500"},
		successMedia: "application/json",
	},
	{
		id: "train.watch", method: http.MethodGet, path: "/api/v1/trains/{target}/watch",
		statuses:     []string{"200", "400", "404", "409", "500", "502", "503"},
		successMedia: "text/event-stream",
	},
	{
		id: "train.report", method: http.MethodGet, path: "/api/v1/trains/{target}/report",
		statuses:     []string{"200", "400", "404", "500"},
		successMedia: "application/json",
	},
	{
		id: "train.sync", method: http.MethodPost, path: "/api/v1/trains/{target}/sync",
		statuses:     []string{"200", "400", "404", "409", "500", "502", "503", "504"},
		successMedia: "application/json",
	},
	{
		id: "train.pause", method: http.MethodPost, path: "/api/v1/trains/{target}/pause",
		statuses:     []string{"200", "400", "404", "413", "415", "500"},
		successMedia: "application/json",
	},
	{
		id: "train.resume", method: http.MethodPost, path: "/api/v1/trains/{target}/resume",
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500"},
		successMedia: "application/json",
	},
	{
		id: "train.config", method: http.MethodGet, path: "/api/v1/trains/config",
		statuses:     []string{"200", "400", "404", "500"},
		successMedia: "application/json",
	},
}

var trainIntegrationExpectedSchemas = []string{
	"AcceptResponse", "BreakageStatus", "CancelResponse", "ConfigResponse",
	"ConflictErrorBody", "CursorExpiredErrorBody", "Event",
	"EventsInvalidRequestErrorBody", "EventsResponse", "FailureCheck",
	"FailureEvidence", "FixedBy", "InvalidRequestErrorBody", "PauseResponse",
	"PausedStatus", "Problem", "ReportBreakage", "ReportChecks", "ReportHasMore",
	"ReportHistogram", "ReportJob", "ReportLanded", "ReportPerformance",
	"ReportRates", "ReportResponse", "ReportVoided", "ResourceStatus",
	"ResumeResponse", "RetryResponse", "SegmentStatus", "StatusResponse",
	"SubmitResponse", "SyncResponse", "TargetConfig",
}

var trainIntegrationExpectedTools = []string{
	"train.accept", "train.cancel", "train.config", "train.events",
	"train.pause", "train.report", "train.resume", "train.retry",
	"train.status", "train.submit", "train.sync",
}

var trainIntegrationBodyTools = []string{
	"train.accept", "train.cancel", "train.pause", "train.resume",
	"train.retry", "train.submit",
}

var trainIntegrationLegacyOperations = []string{
	"session.register", "session.rename",
	"ledger.create", "ledger.record", "ledger.show", "ledger.update",
	"ledger.delete", "ledger.correct", "ledger.decide", "ledger.raise",
	"ledger.resolve", "ledger.start_wait", "ledger.end_wait",
	"ledger.link_agent", "ledger.unlink_agent",
	"notify.list", "reconcile.list", "reconcile.dismiss",
}

type trainIntegrationBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *trainIntegrationBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *trainIntegrationBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type trainIntegrationFixture struct {
	t      *testing.T
	env    *sandbox.Env
	github *fakegithub.Server

	dir        string
	dataDir    string
	configPath string
	config     Config
	clk        *testclock.Clock
	diag       trainIntegrationBuffer
	repos      map[string]*sandbox.Repo

	inst   *Instance
	client *http.Client
}

func newTrainIntegrationFixture(t *testing.T, trainBlock string) *trainIntegrationFixture {
	t.Helper()
	return newTrainIntegrationFixtureWithSandbox(t, trainBlock, true)
}

func newTrainIntegrationFixtureWithSandbox(t *testing.T, trainBlock string, useSandbox bool) *trainIntegrationFixture {
	t.Helper()
	f := &trainIntegrationFixture{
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
		"host:\n  data-dir: %s\nexternal:\n  github-api: %s\n  poll-interval: 1h\nreconcile:\n  rules: %s\n  interval: 1h\n  grace: 20m\n%s",
		strconv.Quote(f.dataDir), strconv.Quote(f.github.URL()), strconv.Quote(rules), trainBlock,
	)
	f.configPath = filepath.Join(f.dir, "config.yaml")
	if err := os.WriteFile(f.configPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return f
}

func (f *trainIntegrationFixture) start() {
	f.t.Helper()
	if f.inst != nil {
		f.t.Fatal("train integration fixture started twice")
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

func (f *trainIntegrationFixture) url() string {
	f.t.Helper()
	if f.inst == nil {
		f.t.Fatal("train integration fixture is not started")
	}
	return "http://" + f.inst.Addr()
}

func (f *trainIntegrationFixture) repo(project string) *sandbox.Repo {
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

type trainIntegrationResponse struct {
	status int
	header http.Header
	body   []byte
}

func (r trainIntegrationResponse) text() string {
	return string(r.body)
}

func (f *trainIntegrationFixture) request(method, path string, headers map[string]string, body any) trainIntegrationResponse {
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
	return trainIntegrationResponse{status: resp.StatusCode, header: header, body: raw}
}

func trainIntegrationDecodeJSON(t *testing.T, res trainIntegrationResponse) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(res.body, &decoded); err != nil {
		t.Fatalf("decode JSON response %q: %v", string(res.body), err)
	}
	return decoded
}

func trainIntegrationExpectSuccess(t *testing.T, res trainIntegrationResponse) map[string]any {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body %s", res.status, res.body)
	}
	media := trainIntegrationMediaType(res.header.Get("Content-Type"))
	if media != "application/json" {
		t.Errorf("response Content-Type = %q, want application/json", res.header.Get("Content-Type"))
	}
	return trainIntegrationDecodeJSON(t, res)
}

func trainIntegrationMediaType(value string) string {
	parsed, _, err := mime.ParseMediaType(value)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(value))
	}
	return strings.ToLower(parsed)
}

func trainIntegrationAssertProblem(t *testing.T, res trainIntegrationResponse, status int, typ, title string) map[string]any {
	t.Helper()
	if res.status != status {
		t.Fatalf("problem status = %d, want %d; body %s", res.status, status, res.body)
	}
	if got := trainIntegrationMediaType(res.header.Get("Content-Type")); got != "application/problem+json" {
		t.Errorf("problem Content-Type = %q, want application/problem+json", res.header.Get("Content-Type"))
	}
	if strings.HasPrefix(typ, "urn:merge-train:") && strings.Contains(string(res.body), `"urn:devflow:`) {
		t.Errorf("problem carries devflow error shape instead of merge-train shape: %s", res.body)
	}
	if strings.HasPrefix(typ, "urn:devflow:") && strings.Contains(string(res.body), `"urn:merge-train:`) {
		t.Errorf("problem carries merge-train error shape instead of devflow shape: %s", res.body)
	}
	body := trainIntegrationDecodeJSON(t, res)
	if got := body["type"]; got != typ {
		t.Errorf("problem type = %v, want %q; body %s", got, typ, res.body)
	}
	if title != "" && body["title"] != title {
		t.Errorf("problem title = %v, want %q; body %s", body["title"], title, res.body)
	}
	if got, ok := body["status"].(float64); !ok || int(got) != status {
		t.Errorf("problem status field = %v, want %d; body %s", body["status"], status, res.body)
	}
	if detail, ok := body["detail"].(string); !ok || strings.TrimSpace(detail) == "" {
		t.Errorf("problem detail = %v, want non-empty string; body %s", body["detail"], res.body)
	}
	return body
}

func trainIntegrationProjectPath(path, project string) string {
	if project == "" {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "project=" + url.QueryEscape(project)
}

func (f *trainIntegrationFixture) registerProject(project string) *sandbox.Repo {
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

func trainIntegrationNewSessionKey(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("generate session key: %v", err)
	}
	return hex.EncodeToString(buf)
}

func (f *trainIntegrationFixture) mcpPost(body map[string]any, sessionKey string, headers map[string]string) trainIntegrationResponse {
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

func trainIntegrationMCPEnvelope(t *testing.T, res trainIntegrationResponse) (json.RawMessage, json.RawMessage) {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("POST /mcp answered %d, want 200; body %s", res.status, res.body)
	}
	if got := trainIntegrationMediaType(res.header.Get("Content-Type")); got != "application/json" {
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

func (f *trainIntegrationFixture) mcpCall(method string, params any, sessionKey string) json.RawMessage {
	f.t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	res := f.mcpPost(body, sessionKey, nil)
	result, _ := trainIntegrationMCPEnvelope(f.t, res)
	return result
}

type trainIntegrationTool struct {
	Name        string         `json:"name"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (f *trainIntegrationFixture) toolsList() []trainIntegrationTool {
	f.t.Helper()
	raw := f.mcpCall("tools/list", map[string]any{}, "")
	var result struct {
		Tools []trainIntegrationTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		f.t.Fatalf("decode tools/list result %s: %v", raw, err)
	}
	return result.Tools
}

type trainIntegrationToolCall struct {
	isError bool
	text    string
	raw     []byte
}

func (f *trainIntegrationFixture) callTool(name string, arguments map[string]any, sessionKey string) trainIntegrationToolCall {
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
	resultRaw, _ := trainIntegrationMCPEnvelope(f.t, res)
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
	return trainIntegrationToolCall{isError: result.IsError, text: text, raw: res.body}
}

func (f *trainIntegrationFixture) registerSessionWithKey(key, name, project string) {
	f.t.Helper()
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
}

func (f *trainIntegrationFixture) registerSession(name, project string) string {
	f.t.Helper()
	key := trainIntegrationNewSessionKey(f.t)
	f.registerSessionWithKey(key, name, project)
	return key
}

func (f *trainIntegrationFixture) logText() string {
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

func trainIntegrationTrainTables(t *testing.T, dbPath string) []string {
	t.Helper()
	conn := backupTestOpen(t, dbPath, "busy_timeout(5000)")
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close %s: %v", dbPath, err)
		}
	}()
	rows, err := conn.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'train_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("query train tables in %s: %v", dbPath, err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close train tables rows: %v", err)
		}
	}()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan train table name: %v", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate train tables: %v", err)
	}
	return names
}

func trainIntegrationAssertTrainTables(t *testing.T, dbPath string) {
	t.Helper()
	got := trainIntegrationTrainTables(t, dbPath)
	if !slices.Equal(got, trainIntegrationTrainTableNames) {
		t.Errorf("train_* tables in %s = %v, want %v", dbPath, got, trainIntegrationTrainTableNames)
	}
}

func trainIntegrationOpenAPIOperations(t *testing.T, doc map[string]any) map[string]map[string]any {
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

func trainIntegrationSortedStatuses(t *testing.T, responses map[string]any) []string {
	t.Helper()
	statuses := make([]string, 0, len(responses))
	for status := range responses {
		statuses = append(statuses, status)
	}
	sort.Strings(statuses)
	return statuses
}

func trainIntegrationMediaTypes(t *testing.T, response map[string]any) []string {
	t.Helper()
	content, ok := response["content"].(map[string]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(content))
	for media := range content {
		out = append(out, media)
	}
	sort.Strings(out)
	return out
}

func trainIntegrationQueryProjectParameter(t *testing.T, op map[string]any) (string, map[string]any) {
	t.Helper()
	raw, _ := op["parameters"].([]any)
	for _, rawParam := range raw {
		param, ok := rawParam.(map[string]any)
		if !ok {
			continue
		}
		if param["in"] == "query" && param["name"] == "project" {
			schema, _ := param["schema"].(map[string]any)
			description, _ := param["description"].(string)
			return description, schema
		}
	}
	return "", nil
}

func trainIntegrationRequiredStrings(t *testing.T, raw any) []string {
	t.Helper()
	values, _ := raw.([]any)
	out := make([]string, 0, len(values))
	for _, value := range values {
		if text, ok := value.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// TestTrainIntegrationOpenAPIAndMCPTools verifies the merged OpenAPI document,
// the MCP devflow tool schemas, the train.event registration and the absence
// of legacy merge-train MCP or HTTP routes.
func TestTrainIntegrationOpenAPIAndMCPTools(t *testing.T) {
	f := newTrainIntegrationFixture(t, trainIntegrationEnabledConfig)
	f.start()

	docRes := f.request(http.MethodGet, "/openapi.json", nil, nil)
	doc := trainIntegrationExpectSuccess(t, docRes)
	operations := trainIntegrationOpenAPIOperations(t, doc)

	seenTrain := 0
	for id, op := range operations {
		if strings.HasPrefix(id, "train.") {
			seenTrain++
			if id == "train.watch" {
				if _, ok := op["x-speed-mcp"]; ok {
					t.Errorf("train.watch carries x-speed-mcp, want no MCP export")
				}
			} else {
				ext, ok := op["x-speed-mcp"].(map[string]any)
				if !ok {
					t.Errorf("%s lacks x-speed-mcp extension", id)
				} else {
					servers, _ := ext["servers"].([]any)
					if len(servers) != 1 || servers[0] != "devflow" {
						t.Errorf("%s x-speed-mcp.servers = %v, want [devflow]", id, ext["servers"])
					}
				}
			}
		}
	}
	if seenTrain != len(trainIntegrationExpectedOperations) {
		t.Errorf("merged OpenAPI has %d train operations, want %d", seenTrain, len(trainIntegrationExpectedOperations))
	}
	for _, want := range trainIntegrationExpectedOperations {
		op, ok := operations[want.id]
		if !ok {
			t.Errorf("merged OpenAPI is missing %s (%s %s)", want.id, want.method, want.path)
			continue
		}
		if gotPath := op["x-test-path"]; gotPath != want.path {
			t.Errorf("%s path = %v, want %s", want.id, gotPath, want.path)
		}
		if gotMethod := op["x-test-method"]; gotMethod != strings.ToLower(want.method) {
			t.Errorf("%s method = %v, want %s", want.id, gotMethod, strings.ToLower(want.method))
		}
		description, projectSchema := trainIntegrationQueryProjectParameter(t, op)
		if description != trainIntegrationProjectDescription {
			t.Errorf("%s project query description = %q, want %q", want.id, description, trainIntegrationProjectDescription)
		}
		if projectSchema == nil || projectSchema["type"] != "string" {
			t.Errorf("%s project query schema = %v, want type string", want.id, projectSchema)
		}
		if _, required := op["parameters"]; required {
			parameters, _ := op["parameters"].([]any)
			for _, rawParam := range parameters {
				param, _ := rawParam.(map[string]any)
				if param["name"] == "project" && param["in"] == "query" {
					if isRequired, _ := param["required"].(bool); isRequired {
						t.Errorf("%s project query is required, want optional", want.id)
					}
				}
			}
		}

		responses, ok := op["responses"].(map[string]any)
		if !ok {
			t.Fatalf("%s has no responses object", want.id)
		}
		gotStatuses := trainIntegrationSortedStatuses(t, responses)
		wantStatuses := slices.Clone(want.statuses)
		sort.Strings(wantStatuses)
		if !slices.Equal(gotStatuses, wantStatuses) {
			t.Errorf("%s response statuses = %v, want %v", want.id, gotStatuses, wantStatuses)
		}
		for status, rawResponse := range responses {
			response, ok := rawResponse.(map[string]any)
			if !ok {
				t.Errorf("%s response %s is not an object", want.id, status)
				continue
			}
			wantMedia := "application/problem+json"
			if status == "200" {
				wantMedia = want.successMedia
			}
			gotMedia := trainIntegrationMediaTypes(t, response)
			if len(gotMedia) != 1 || gotMedia[0] != wantMedia {
				t.Errorf("%s response %s media types = %v, want [%s]", want.id, status, gotMedia, wantMedia)
			}
		}
		for _, status := range []string{"400", "404", "500"} {
			if _, ok := responses[status]; !ok {
				t.Errorf("%s does not declare project-related response %s", want.id, status)
			}
		}

		rawRequest, hasRequest := op["requestBody"]
		if hasRequest && rawRequest != nil {
			request, ok := rawRequest.(map[string]any)
			if !ok {
				t.Errorf("%s requestBody is not an object", want.id)
				continue
			}
			content, _ := request["content"].(map[string]any)
			media, _ := content["application/json"].(map[string]any)
			schema, _ := media["schema"].(map[string]any)
			properties, _ := schema["properties"].(map[string]any)
			if _, hasProject := properties["project"]; hasProject {
				t.Errorf("%s request body schema declares project, want only the query parameter", want.id)
			}
			if additional, exists := schema["additionalProperties"].(bool); !exists || additional {
				t.Errorf("%s request body schema additionalProperties = %v, want false", want.id, schema["additionalProperties"])
			}
		}
	}

	components, _ := doc["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	for _, name := range trainIntegrationExpectedSchemas {
		if _, ok := schemas[name]; !ok {
			t.Errorf("merged OpenAPI components.schemas is missing train schema %q", name)
		}
	}
	if problem, _ := schemas["Problem"].(map[string]any); problem == nil {
		t.Errorf("merged OpenAPI lacks Problem schema")
	}
	if invalid, _ := schemas["InvalidRequestErrorBody"].(map[string]any); invalid == nil {
		t.Errorf("merged OpenAPI lacks InvalidRequestErrorBody schema")
	}

	tools := f.toolsList()
	byTool := map[string]trainIntegrationTool{}
	for _, tool := range tools {
		byTool[tool.Name] = tool
	}
	if _, ok := byTool["train.watch"]; ok {
		t.Errorf("tools/list exposes train.watch, want no MCP tool")
	}
	var gotTrainTools []string
	for name := range byTool {
		if strings.HasPrefix(name, "train.") {
			gotTrainTools = append(gotTrainTools, name)
		}
	}
	sort.Strings(gotTrainTools)
	wantTools := slices.Clone(trainIntegrationExpectedTools)
	sort.Strings(wantTools)
	if !slices.Equal(gotTrainTools, wantTools) {
		t.Errorf("tools/list train tools = %v, want %v", gotTrainTools, wantTools)
	}
	bodyTools := map[string]bool{}
	for _, name := range trainIntegrationBodyTools {
		bodyTools[name] = true
	}
	for _, name := range trainIntegrationExpectedTools {
		tool, ok := byTool[name]
		if !ok {
			t.Errorf("tools/list is missing %s", name)
			continue
		}
		schema := tool.InputSchema
		if schema["type"] != "object" {
			t.Errorf("%s input schema type = %v, want object", name, schema["type"])
		}
		if additional, valid := schema["additionalProperties"].(bool); !valid || additional {
			t.Errorf("%s input schema additionalProperties = %v, want false", name, schema["additionalProperties"])
		}
		properties, _ := schema["properties"].(map[string]any)
		project, ok := properties["project"].(map[string]any)
		if !ok {
			t.Errorf("%s input schema has no top-level project property", name)
		} else {
			if project["type"] != "string" {
				t.Errorf("%s project property type = %v, want string", name, project["type"])
			}
			if project["description"] != trainIntegrationProjectDescription {
				t.Errorf("%s project property description = %v, want %q", name, project["description"], trainIntegrationProjectDescription)
			}
		}
		if required := trainIntegrationRequiredStrings(t, schema["required"]); slices.Contains(required, "project") {
			t.Errorf("%s marks project required, want optional with session default", name)
		}
		rawBody, hasBody := properties["body"]
		if bodyTools[name] {
			body, ok := rawBody.(map[string]any)
			if !ok {
				t.Errorf("%s lacks a body object schema", name)
				continue
			}
			if body["type"] != "object" {
				t.Errorf("%s body schema type = %v, want object", name, body["type"])
			}
			bodyProps, _ := body["properties"].(map[string]any)
			if _, hasProject := bodyProps["project"]; hasProject {
				t.Errorf("%s body schema declares project, want no project in body", name)
			}
			if additional, valid := body["additionalProperties"].(bool); !valid || additional {
				t.Errorf("%s body schema additionalProperties = %v, want false", name, body["additionalProperties"])
			}
		} else if hasBody {
			t.Errorf("%s declares a body property, want none", name)
		}
	}

	displayNames := make([]string, 0, len(gotTrainTools))
	for _, name := range gotTrainTools {
		displayNames = append(displayNames, "mcp__devflow__"+strings.ReplaceAll(name, ".", "_"))
	}
	sort.Strings(displayNames)
	wantDisplay := []string{
		"mcp__devflow__train_accept", "mcp__devflow__train_cancel",
		"mcp__devflow__train_config", "mcp__devflow__train_events",
		"mcp__devflow__train_pause", "mcp__devflow__train_report",
		"mcp__devflow__train_resume", "mcp__devflow__train_retry",
		"mcp__devflow__train_status", "mcp__devflow__train_submit",
		"mcp__devflow__train_sync",
	}
	if !slices.Equal(displayNames, wantDisplay) {
		t.Errorf("derived display names = %v, want %v", displayNames, wantDisplay)
	}
	for _, name := range displayNames {
		if strings.Contains(name, "merge-train") || strings.Contains(name, "watch") {
			t.Errorf("unexpected train MCP display name %q", name)
		}
	}
	initRaw := f.mcpCall("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "train-integration", "version": "1"},
	}, "")
	var initResult struct {
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(initRaw, &initResult); err != nil {
		t.Fatalf("decode initialize result %s: %v", initRaw, err)
	}
	if initResult.ServerInfo.Name != "devflow" {
		t.Errorf("MCP serverInfo.name = %q, want devflow", initResult.ServerInfo.Name)
	}

	eventListResult := f.eventsList()
	if eventListResult["resultType"] != "complete" {
		t.Errorf("events/list resultType = %v, want complete", eventListResult["resultType"])
	}
	rawEvents, ok := eventListResult["events"].([]any)
	if !ok {
		t.Fatalf("events/list has no events array: %v", eventListResult)
	}
	var listedTrainEvent map[string]any
	for _, rawEvent := range rawEvents {
		event, _ := rawEvent.(map[string]any)
		if event["name"] == "train.event" {
			if listedTrainEvent != nil {
				t.Fatalf("events/list lists train.event more than once")
			}
			listedTrainEvent = event
		}
	}
	if listedTrainEvent == nil {
		t.Fatalf("events/list does not include train.event: %v", rawEvents)
	}
	if listedTrainEvent["title"] != "Train event" {
		t.Errorf("train.event title = %v, want Train event", listedTrainEvent["title"])
	}
	if description, _ := listedTrainEvent["description"].(string); !strings.Contains(description, "explicit project") {
		t.Errorf("train.event description lacks explicit project requirement: %q", description)
	}
	if delivery, _ := listedTrainEvent["delivery"].([]any); len(delivery) != 1 || delivery[0] != "push" {
		t.Errorf("train.event delivery = %v, want [push]", listedTrainEvent["delivery"])
	}
	inputSchema, _ := listedTrainEvent["inputSchema"].(map[string]any)
	if inputSchema["type"] != "object" {
		t.Errorf("train.event inputSchema type = %v, want object", inputSchema["type"])
	}
	if additional, valid := inputSchema["additionalProperties"].(bool); !valid || additional {
		t.Errorf("train.event inputSchema additionalProperties = %v, want false", inputSchema["additionalProperties"])
	}
	requiredArgs := trainIntegrationRequiredStrings(t, inputSchema["required"])
	for _, name := range []string{"project", "target"} {
		if !slices.Contains(requiredArgs, name) {
			t.Errorf("train.event inputSchema required = %v, want %q included", requiredArgs, name)
		}
	}
	inputProps, _ := inputSchema["properties"].(map[string]any)
	projectArg, ok := inputProps["project"].(map[string]any)
	if !ok {
		t.Errorf("train.event inputSchema lacks project property")
	} else {
		if projectArg["type"] != "string" || projectArg["minLength"] != float64(1) {
			t.Errorf("train.event project schema = %v, want non-empty string", projectArg)
		}
		if pattern, _ := projectArg["pattern"].(string); pattern == "" {
			t.Errorf("train.event project schema lacks project name pattern: %v", projectArg)
		}
		if projectDescription, _ := projectArg["description"].(string); !strings.Contains(strings.ToLower(projectDescription), "explicit") {
			t.Errorf("train.event project description = %q, want explicit requirement", projectDescription)
		}
	}
	payloadSchema, _ := listedTrainEvent["payloadSchema"].(map[string]any)
	payloadRequired := trainIntegrationRequiredStrings(t, payloadSchema["required"])
	for _, name := range []string{"id", "type", "at", "target", "schema_version"} {
		if !slices.Contains(payloadRequired, name) {
			t.Errorf("train.event payloadSchema required = %v, want %q included", payloadRequired, name)
		}
	}
	defs, _ := payloadSchema["$defs"].(map[string]any)
	for _, name := range []string{"FailureCheck", "FailureEvidence", "FixedBy"} {
		if _, ok := defs[name]; !ok {
			t.Errorf("train.event payloadSchema $defs missing %q", name)
		}
	}

	declaredEvents := core.Resources[events.Type](f.inst.registry)
	var declaredTrain []events.Type
	for _, resource := range declaredEvents {
		if resource.Value.Name == "train.event" {
			declaredTrain = append(declaredTrain, resource.Value)
		}
	}
	if len(declaredTrain) != 1 {
		t.Fatalf("registered train.event resources = %d, want 1", len(declaredTrain))
	}
	declared := declaredTrain[0]
	if declared.Guard != "train.status" {
		t.Errorf("train.event Guard = %q, want train.status", declared.Guard)
	}
	if !slices.Equal(declared.Servers, []string{"devflow"}) {
		t.Errorf("train.event Servers = %v, want [devflow]", declared.Servers)
	}
	var declaredArgs map[string]any
	if err := json.Unmarshal(declared.Arguments, &declaredArgs); err != nil {
		t.Fatalf("decode declared train.event arguments: %v", err)
	}
	declaredRequired := trainIntegrationRequiredStrings(t, declaredArgs["required"])
	for _, name := range []string{"project", "target"} {
		if !slices.Contains(declaredRequired, name) {
			t.Errorf("declared train.event arguments required = %v, want %q included", declaredRequired, name)
		}
	}

	for _, legacy := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/mcp/train"},
		{http.MethodPost, "/mcp/train"},
		{http.MethodGet, "/api/v1/status"},
		{http.MethodGet, "/api/v1/config"},
		{http.MethodPost, "/api/v1/submit"},
		{http.MethodPost, "/api/v1/segments/1/cancel"},
	} {
		res := f.request(legacy.method, legacy.path, map[string]string{
			"Content-Type": "application/json",
			"Accept":       "application/json, text/event-stream",
		}, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		if res.status != http.StatusNotFound {
			t.Errorf("%s %s answered %d, want 404; body %s", legacy.method, legacy.path, res.status, res.body)
		}
	}
}

func (f *trainIntegrationFixture) eventsListRaw() trainIntegrationResponse {
	f.t.Helper()
	body := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "events/list",
		"params": map[string]any{
			"_meta": map[string]any{
				"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
				"io.modelcontextprotocol/clientCapabilities": map[string]any{},
				"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "train-integration", "version": "1"},
			},
		},
	}
	return f.mcpPost(body, "", map[string]string{
		"Mcp-Protocol-Version": "2026-07-28",
		"Mcp-Method":           "events/list",
	})
}

func (f *trainIntegrationFixture) eventsList() map[string]any {
	f.t.Helper()
	resultRaw, _ := trainIntegrationMCPEnvelope(f.t, f.eventsListRaw())
	var result map[string]any
	if err := json.Unmarshal(resultRaw, &result); err != nil {
		f.t.Fatalf("decode events/list result %s: %v", resultRaw, err)
	}
	return result
}

type trainIntegrationEndpointCase struct {
	name   string
	method string
	path   string
	body   any
}

func trainIntegrationScopeEndpoints() []trainIntegrationEndpointCase {
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)
	return []trainIntegrationEndpointCase{
		{name: "status", method: http.MethodGet, path: "/api/v1/trains/main/status"},
		{
			name: "submit", method: http.MethodPost, path: "/api/v1/trains/submit",
			body: map[string]any{
				"target": "main", "branch": "train/main/feature",
				"head": head, "base": base, "requested_by": "tester",
			},
		},
		{
			name: "cancel", method: http.MethodPost, path: "/api/v1/trains/segments/1/cancel",
			body: map[string]any{"reason": "r", "requested_by": "tester"},
		},
		{
			name: "retry", method: http.MethodPost, path: "/api/v1/trains/segments/1/retry",
			body: map[string]any{"requested_by": "tester"},
		},
		{
			name: "accept", method: http.MethodPost, path: "/api/v1/trains/segments/1/accept",
			body: map[string]any{"reason": "r", "requested_by": "tester"},
		},
		{name: "events", method: http.MethodGet, path: "/api/v1/trains/main/events"},
		{name: "watch", method: http.MethodGet, path: "/api/v1/trains/main/watch"},
		{name: "report", method: http.MethodGet, path: "/api/v1/trains/main/report"},
		{name: "sync", method: http.MethodPost, path: "/api/v1/trains/main/sync"},
		{
			name: "pause", method: http.MethodPost, path: "/api/v1/trains/main/pause",
			body: map[string]any{"reason": "r", "requested_by": "tester"},
		},
		{
			name: "resume", method: http.MethodPost, path: "/api/v1/trains/main/resume",
			body: map[string]any{"reason": "r", "requested_by": "tester"},
		},
		{name: "config", method: http.MethodGet, path: "/api/v1/trains/config"},
	}
}

// TestTrainIntegrationHTTPProjectScope checks project resolution for every
// train endpoint, the merge-train problem shape, session default project use
// and explicit MCP project selection.
func TestTrainIntegrationHTTPProjectScope(t *testing.T) {
	f := newTrainIntegrationFixture(t, `train:
  enabled: true
  projects:
    acme/beta:
      max-targets: 7
`)
	f.start()
	alphaRepo := f.registerProject(trainIntegrationAlpha)
	f.registerProject(trainIntegrationBeta)
	alphaHead := alphaRepo.RemoteHeads()["main"]
	if alphaHead == "" {
		t.Fatal("alpha repository has no main head")
	}

	endpoints := trainIntegrationScopeEndpoints()
	if len(endpoints) != 12 {
		t.Fatalf("scope test lists %d endpoints, want 12", len(endpoints))
	}
	for _, endpoint := range endpoints {
		missingType, missingTitle := "urn:merge-train:invalid-request", "invalid request"
		unknownType, unknownTitle := "urn:merge-train:not-found", "project not found"
		if endpoint.name == "pause" || endpoint.name == "resume" {
			missingType, missingTitle = "urn:devflow:invalid-argument", "Bad Request"
			unknownType, unknownTitle = "urn:devflow:not-found", "project not found"
		}
		t.Run("missing project/"+endpoint.name, func(t *testing.T) {
			res := f.request(endpoint.method, endpoint.path, nil, endpoint.body)
			body := trainIntegrationAssertProblem(t, res, http.StatusBadRequest, missingType, missingTitle)
			if detail, _ := body["detail"].(string); strings.Contains(detail, "urn:devflow:") {
				t.Errorf("detail carries devflow error shape: %q", detail)
			}
		})
		t.Run("unknown project/"+endpoint.name, func(t *testing.T) {
			path := trainIntegrationProjectPath(endpoint.path, "acme/unknown")
			res := f.request(endpoint.method, path, nil, endpoint.body)
			body := trainIntegrationAssertProblem(t, res, http.StatusNotFound, unknownType, unknownTitle)
			if detail, _ := body["detail"].(string); detail == "" {
				t.Errorf("unknown project detail is empty")
			}
		})
	}

	// Failed project resolution must not create target state in either project.
	dbPath := pathsOf(f.dataDir).Database
	if got := startTestQueryInt(t, dbPath, "SELECT count(*) FROM train_targets"); got != 0 {
		t.Errorf("train_targets rows after unresolved calls = %d, want 0", got)
	}
	if got := startTestQueryInt(t, dbPath, "SELECT count(*) FROM train_events"); got != 0 {
		t.Errorf("train_events rows after unresolved calls = %d, want 0", got)
	}

	alphaKey := f.registerSession("train-scope-alpha", trainIntegrationAlpha)
	alphaHeader := map[string]string{"Devflow-Session": alphaKey}

	// Session default project is used when project is omitted.
	res := f.request(http.MethodGet, "/api/v1/trains/config", alphaHeader, nil)
	alphaConfig := trainIntegrationExpectSuccess(t, res)
	if alphaConfig["default_target"] != "main" {
		t.Errorf("session default config default_target = %v, want main", alphaConfig["default_target"])
	}
	if alphaConfig["max_targets"] != float64(64) {
		t.Errorf("session default config max_targets = %v, want 64", alphaConfig["max_targets"])
	}
	if allowed, _ := alphaConfig["allowed_targets"].([]any); len(allowed) != 1 || allowed[0] != "main" {
		t.Errorf("session default config allowed_targets = %v, want [main]", alphaConfig["allowed_targets"])
	}
	if strings.Contains(res.text(), trainIntegrationAlpha) || strings.Contains(res.text(), trainIntegrationBeta) {
		t.Errorf("config response leaks project coordinates: %s", res.text())
	}

	// Explicit project overrides the session default.
	res = f.request(http.MethodGet, trainIntegrationProjectPath("/api/v1/trains/config", trainIntegrationBeta), alphaHeader, nil)
	betaConfig := trainIntegrationExpectSuccess(t, res)
	if betaConfig["max_targets"] != float64(7) {
		t.Errorf("explicit beta config max_targets = %v, want 7", betaConfig["max_targets"])
	}
	if betaConfig["default_target"] != "main" {
		t.Errorf("explicit beta config default_target = %v, want main", betaConfig["default_target"])
	}

	// Explicit project works without a session.
	res = f.request(http.MethodGet, trainIntegrationProjectPath("/api/v1/trains/config", trainIntegrationAlpha), nil, nil)
	explicitConfig := trainIntegrationExpectSuccess(t, res)
	if explicitConfig["max_targets"] != float64(64) {
		t.Errorf("explicit alpha config max_targets = %v, want 64", explicitConfig["max_targets"])
	}

	// The session's default project also resolves read operations.
	res = f.request(http.MethodGet, "/api/v1/trains/main/status", alphaHeader, nil)
	status := trainIntegrationExpectSuccess(t, res)
	if status["target"] != "main" {
		t.Errorf("status target = %v, want main", status["target"])
	}
	if status["target_head"] != alphaHead {
		t.Errorf("status target_head = %v, want alpha head %s", status["target_head"], alphaHead)
	}
	if paused, ok := status["paused"].(bool); !ok || paused {
		t.Errorf("status paused = %v, want false", status["paused"])
	}
	res = f.request(http.MethodGet, "/api/v1/trains/main/events?since=0", alphaHeader, nil)
	if eventsPage := trainIntegrationExpectSuccess(t, res); eventsPage["events"] == nil {
		t.Errorf("events response lacks events array: %s", res.text())
	}
	res = f.request(http.MethodGet, "/api/v1/trains/main/report", alphaHeader, nil)
	report := trainIntegrationExpectSuccess(t, res)
	if report["target"] != "main" {
		t.Errorf("report target = %v, want main", report["target"])
	}

	// Write operations also use the session default project when omitted.
	res = f.request(http.MethodPost, "/api/v1/trains/main/pause", alphaHeader, map[string]any{
		"reason": "session default hold", "requested_by": "tester-alpha",
	})
	if res.status != http.StatusOK {
		t.Fatalf("pause alpha via session default: status %d, body %s", res.status, res.body)
	}
	res = f.request(http.MethodGet, "/api/v1/trains/main/status", alphaHeader, nil)
	status = trainIntegrationExpectSuccess(t, res)
	if paused, reason := trainIntegrationPaused(t, status); !paused || reason != "session default hold" {
		t.Errorf("alpha paused after session default pause = %v (%q), want true session default hold", paused, reason)
	}
	betaAfterPause := trainIntegrationStatus(t, f, trainIntegrationBeta)
	if paused, reason := trainIntegrationPaused(t, betaAfterPause); paused || reason != "" {
		t.Errorf("beta paused after alpha session default pause = %v (%q), want false", paused, reason)
	}
	res = f.request(http.MethodPost, "/api/v1/trains/main/resume", alphaHeader, map[string]any{
		"reason": "session default go", "requested_by": "tester-alpha",
	})
	if res.status != http.StatusOK {
		t.Fatalf("resume alpha via session default: status %d, body %s", res.status, res.body)
	}
	res = f.request(http.MethodGet, "/api/v1/trains/main/status", alphaHeader, nil)
	status = trainIntegrationExpectSuccess(t, res)
	if paused, reason := trainIntegrationPaused(t, status); paused || reason != "" {
		t.Errorf("alpha paused after session default resume = %v (%q), want false", paused, reason)
	}

	// MCP train tools use the same project resolution.
	call := f.callTool("train.config", nil, alphaKey)
	if call.isError {
		t.Fatalf("MCP train.config with session default failed: %s", call.text)
	}
	var mcpConfig map[string]any
	if err := json.Unmarshal([]byte(call.text), &mcpConfig); err != nil {
		t.Fatalf("decode MCP train.config response %q: %v", call.text, err)
	}
	if mcpConfig["max_targets"] != float64(64) {
		t.Errorf("MCP train.config session default max_targets = %v, want 64", mcpConfig["max_targets"])
	}
	call = f.callTool("train.config", map[string]any{"project": trainIntegrationBeta}, alphaKey)
	if call.isError {
		t.Fatalf("MCP train.config with explicit project failed: %s", call.text)
	}
	mcpConfig = nil
	if err := json.Unmarshal([]byte(call.text), &mcpConfig); err != nil {
		t.Fatalf("decode MCP explicit train.config response %q: %v", call.text, err)
	}
	if mcpConfig["max_targets"] != float64(7) {
		t.Errorf("MCP train.config explicit beta max_targets = %v, want 7", mcpConfig["max_targets"])
	}

	projectlessKey := f.registerSession("train-scope-projectless", "")
	res = f.request(http.MethodGet, "/api/v1/trains/config", map[string]string{"Devflow-Session": projectlessKey}, nil)
	projectlessProblem := trainIntegrationAssertProblem(t, res, http.StatusBadRequest, "urn:merge-train:invalid-request", "invalid request")
	if detail, _ := projectlessProblem["detail"].(string); !strings.Contains(detail, "without a project") {
		t.Errorf("projectless session detail = %q, want without a project", detail)
	}
	res = f.request(http.MethodGet, "/api/v1/trains/config", map[string]string{"Devflow-Session": trainIntegrationNewSessionKey(t)}, nil)
	trainIntegrationAssertProblem(t, res, http.StatusBadRequest, "urn:merge-train:invalid-request", "invalid request")
}

func trainIntegrationStatus(t *testing.T, f *trainIntegrationFixture, project string) map[string]any {
	t.Helper()
	res := f.request(http.MethodGet, trainIntegrationProjectPath("/api/v1/trains/main/status", project), nil, nil)
	return trainIntegrationExpectSuccess(t, res)
}

func trainIntegrationPaused(t *testing.T, status map[string]any) (bool, string) {
	t.Helper()
	raw, ok := status["paused"]
	if !ok {
		t.Fatalf("status has no paused field: %v", status)
	}
	if paused, isBool := raw.(bool); isBool {
		return paused, ""
	}
	object, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("status paused = %v (%T), want false or object", raw, raw)
	}
	reason, _ := object["reason"].(string)
	if since, _ := object["since"].(string); since == "" {
		t.Errorf("paused object lacks since: %v", object)
	}
	return true, reason
}

type trainIntegrationEvent struct {
	ID          int64  `json:"id"`
	Type        string `json:"type"`
	Target      string `json:"target"`
	Reason      string `json:"reason"`
	RequestedBy string `json:"requested_by"`
}

func trainIntegrationEvents(t *testing.T, f *trainIntegrationFixture, project string) []trainIntegrationEvent {
	t.Helper()
	path := trainIntegrationProjectPath("/api/v1/trains/main/events?since=0", project)
	res := f.request(http.MethodGet, path, nil, nil)
	if res.status != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %s", path, res.status, res.body)
	}
	var page struct {
		Events []trainIntegrationEvent `json:"events"`
	}
	if err := json.Unmarshal(res.body, &page); err != nil {
		t.Fatalf("decode events for %s: %v; body %s", project, err, res.body)
	}
	return page.Events
}

func trainIntegrationEventReasons(events []trainIntegrationEvent, eventType string) []string {
	var reasons []string
	for _, event := range events {
		if event.Type == eventType {
			reasons = append(reasons, event.Reason)
		}
	}
	return reasons
}

func trainIntegrationAssertConfigIsolation(t *testing.T, f *trainIntegrationFixture, project string, wantMaxTargets float64) {
	t.Helper()
	path := trainIntegrationProjectPath("/api/v1/trains/config", project)
	res := f.request(http.MethodGet, path, nil, nil)
	config := trainIntegrationExpectSuccess(t, res)
	if config["default_target"] != "main" {
		t.Errorf("%s config default_target = %v, want main", project, config["default_target"])
	}
	if config["max_targets"] != wantMaxTargets {
		t.Errorf("%s config max_targets = %v, want %v", project, config["max_targets"], wantMaxTargets)
	}
	targets, _ := config["targets"].([]any)
	if len(targets) != 1 {
		t.Fatalf("%s config targets = %v, want only [main]", project, config["targets"])
	}
	first, _ := targets[0].(map[string]any)
	if first["name"] != "main" || first["source"] != "configured" {
		t.Errorf("%s config target = %v, want main configured", project, targets[0])
	}
}

// TestTrainIntegrationTwoProjectsIsolation verifies two registered projects
// with the same target branch name and identical local branch naming keep
// separate state, events and effective configuration.
func TestTrainIntegrationTwoProjectsIsolation(t *testing.T) {
	f := newTrainIntegrationFixture(t, `train:
  enabled: true
  projects:
    acme/beta:
      max-targets: 7
`)
	alphaRepo := f.repo(trainIntegrationAlpha)
	betaRepo := f.repo(trainIntegrationBeta)
	betaClone := betaRepo.Path()
	betaHead := betaRepo.Commit(betaClone, map[string]string{"beta.txt": "beta\n"})
	betaRepo.Push(betaClone, "main")
	alphaHead := alphaRepo.RemoteHeads()["main"]
	if alphaHead == "" {
		t.Fatal("alpha repository has no main head")
	}
	if betaRemote := betaRepo.RemoteHeads()["main"]; betaRemote != betaHead {
		t.Fatalf("beta remote main = %q, want committed head %q", betaRemote, betaHead)
	}
	if alphaHead == betaHead {
		t.Fatalf("alpha and beta heads are equal (%s); isolation test needs distinct commits", alphaHead)
	}

	f.start()
	f.registerProject(trainIntegrationAlpha)
	f.registerProject(trainIntegrationBeta)

	trainIntegrationAssertConfigIsolation(t, f, trainIntegrationAlpha, 64)
	trainIntegrationAssertConfigIsolation(t, f, trainIntegrationBeta, 7)

	alphaStatus := trainIntegrationStatus(t, f, trainIntegrationAlpha)
	betaStatus := trainIntegrationStatus(t, f, trainIntegrationBeta)
	if alphaStatus["target_head"] != alphaHead {
		t.Errorf("alpha target_head = %v, want %s", alphaStatus["target_head"], alphaHead)
	}
	if betaStatus["target_head"] != betaHead {
		t.Errorf("beta target_head = %v, want %s", betaStatus["target_head"], betaHead)
	}
	if paused, reason := trainIntegrationPaused(t, alphaStatus); paused || reason != "" {
		t.Errorf("alpha initial paused = %v (%q), want false", paused, reason)
	}
	if paused, reason := trainIntegrationPaused(t, betaStatus); paused || reason != "" {
		t.Errorf("beta initial paused = %v (%q), want false", paused, reason)
	}

	pauseAlphaPath := trainIntegrationProjectPath("/api/v1/trains/main/pause", trainIntegrationAlpha)
	res := f.request(http.MethodPost, pauseAlphaPath, nil, map[string]any{
		"reason": "alpha hold", "requested_by": "tester-alpha",
	})
	if res.status != http.StatusOK {
		t.Fatalf("pause alpha: status %d, body %s", res.status, res.body)
	}
	pauseResponse := trainIntegrationDecodeJSON(t, res)
	if pauseResponse["state"] != "paused" || pauseResponse["reason"] != "alpha hold" {
		t.Errorf("pause alpha response = %v, want paused alpha hold", pauseResponse)
	}
	alphaStatus = trainIntegrationStatus(t, f, trainIntegrationAlpha)
	betaStatus = trainIntegrationStatus(t, f, trainIntegrationBeta)
	if paused, reason := trainIntegrationPaused(t, alphaStatus); !paused || reason != "alpha hold" {
		t.Errorf("alpha paused = %v (%q), want true alpha hold", paused, reason)
	}
	if paused, reason := trainIntegrationPaused(t, betaStatus); paused || reason != "" {
		t.Errorf("beta paused after alpha pause = %v (%q), want false", paused, reason)
	}

	pauseBetaPath := trainIntegrationProjectPath("/api/v1/trains/main/pause", trainIntegrationBeta)
	res = f.request(http.MethodPost, pauseBetaPath, nil, map[string]any{
		"reason": "beta hold", "requested_by": "tester-beta",
	})
	if res.status != http.StatusOK {
		t.Fatalf("pause beta: status %d, body %s", res.status, res.body)
	}
	alphaStatus = trainIntegrationStatus(t, f, trainIntegrationAlpha)
	betaStatus = trainIntegrationStatus(t, f, trainIntegrationBeta)
	if paused, reason := trainIntegrationPaused(t, alphaStatus); !paused || reason != "alpha hold" {
		t.Errorf("alpha paused after beta pause = %v (%q), want true alpha hold", paused, reason)
	}
	if paused, reason := trainIntegrationPaused(t, betaStatus); !paused || reason != "beta hold" {
		t.Errorf("beta paused = %v (%q), want true beta hold", paused, reason)
	}

	alphaEvents := trainIntegrationEvents(t, f, trainIntegrationAlpha)
	betaEvents := trainIntegrationEvents(t, f, trainIntegrationBeta)
	if got := trainIntegrationEventReasons(alphaEvents, "target_paused"); !slices.Equal(got, []string{"alpha hold"}) {
		t.Errorf("alpha paused event reasons = %v, want [alpha hold]", got)
	}
	if got := trainIntegrationEventReasons(betaEvents, "target_paused"); !slices.Equal(got, []string{"beta hold"}) {
		t.Errorf("beta paused event reasons = %v, want [beta hold]", got)
	}
	if got := trainIntegrationEventReasons(alphaEvents, "target_resumed"); len(got) != 0 {
		t.Errorf("alpha resumed event reasons before resume = %v, want none", got)
	}
	if got := trainIntegrationEventReasons(betaEvents, "target_resumed"); len(got) != 0 {
		t.Errorf("beta resumed event reasons before resume = %v, want none", got)
	}
	alphaIDs := map[int64]bool{}
	for _, event := range alphaEvents {
		alphaIDs[event.ID] = true
		if event.Target != "main" {
			t.Errorf("alpha event target = %q, want main", event.Target)
		}
		if event.RequestedBy == "tester-beta" || event.Reason == "beta hold" {
			t.Errorf("alpha events leak beta state: %+v", event)
		}
	}
	for _, event := range betaEvents {
		if alphaIDs[event.ID] {
			t.Errorf("beta event id %d also appears in alpha events", event.ID)
		}
		if event.Target != "main" {
			t.Errorf("beta event target = %q, want main", event.Target)
		}
		if event.RequestedBy == "tester-alpha" || event.Reason == "alpha hold" {
			t.Errorf("beta events leak alpha state: %+v", event)
		}
	}

	resumeAlphaPath := trainIntegrationProjectPath("/api/v1/trains/main/resume", trainIntegrationAlpha)
	res = f.request(http.MethodPost, resumeAlphaPath, nil, map[string]any{
		"reason": "alpha go", "requested_by": "tester-alpha",
	})
	if res.status != http.StatusOK {
		t.Fatalf("resume alpha: status %d, body %s", res.status, res.body)
	}
	resumeResponse := trainIntegrationDecodeJSON(t, res)
	if resumeResponse["state"] != "running" {
		t.Errorf("resume alpha response state = %v, want running", resumeResponse["state"])
	}
	alphaStatus = trainIntegrationStatus(t, f, trainIntegrationAlpha)
	betaStatus = trainIntegrationStatus(t, f, trainIntegrationBeta)
	if paused, reason := trainIntegrationPaused(t, alphaStatus); paused || reason != "" {
		t.Errorf("alpha paused after resume = %v (%q), want false", paused, reason)
	}
	if paused, reason := trainIntegrationPaused(t, betaStatus); !paused || reason != "beta hold" {
		t.Errorf("beta paused after alpha resume = %v (%q), want true beta hold", paused, reason)
	}

	alphaEvents = trainIntegrationEvents(t, f, trainIntegrationAlpha)
	betaEvents = trainIntegrationEvents(t, f, trainIntegrationBeta)
	if got := trainIntegrationEventReasons(alphaEvents, "target_paused"); !slices.Equal(got, []string{"alpha hold"}) {
		t.Errorf("alpha paused event reasons after resume = %v, want [alpha hold]", got)
	}
	if got := trainIntegrationEventReasons(alphaEvents, "target_resumed"); !slices.Equal(got, []string{"alpha go"}) {
		t.Errorf("alpha resumed event reasons = %v, want [alpha go]", got)
	}
	if got := trainIntegrationEventReasons(betaEvents, "target_paused"); !slices.Equal(got, []string{"beta hold"}) {
		t.Errorf("beta paused event reasons after alpha resume = %v, want [beta hold]", got)
	}
	if got := trainIntegrationEventReasons(betaEvents, "target_resumed"); len(got) != 0 {
		t.Errorf("beta resumed event reasons after alpha resume = %v, want none", got)
	}
}

func trainIntegrationInstallFailingGH(t *testing.T) (string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	binDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "gh-invoked")
	script := "#!/bin/sh\n" +
		"printf 'invoked\\n' >> " + strconv.Quote(marker) + "\n" +
		"printf '%s\\n' '" + trainIntegrationSecret + "'\n" +
		"printf '%s\\n' '" + trainIntegrationSecret + " rejected' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write failing fake gh: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return binDir, marker
}

func trainIntegrationGHMarkerCount(t *testing.T, marker string) int {
	t.Helper()
	raw, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("read gh marker %s: %v", marker, err)
	}
	return strings.Count(string(raw), "invoked\n")
}

// TestTrainIntegrationMigrateAndBackup verifies that the standalone migrate
// command creates the train tables and fingerprint without GitHub credentials,
// and that a stale fingerprint causes a safety backup before migrating.
func TestTrainIntegrationMigrateAndBackup(t *testing.T) {
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, trainIntegrationEnabledConfig)
	paths := pathsOf(dataDir)

	result := serveTestRun("migrate", "--config", configPath)
	if result.code != cliExitSuccess || result.stdout != "" || result.stderr != "" {
		t.Fatalf("devflow migrate = exit %d stdout %q stderr %q, want exit 0 with empty output",
			result.code, result.stdout, result.stderr)
	}
	c, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	modules := DefaultModules(c, clock.Real())
	wantFingerprint := migrateTestFingerprint(t, modules)
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, wantFingerprint+"\n")
	trainIntegrationAssertTrainTables(t, paths.Database)
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", "train"); got == 0 {
		t.Errorf("db_migrations has no train migration records")
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("fresh migrate backups = %v, want none", backups)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("fresh migrate invoked gh %d times, want none", count)
	}
	startTestAssertLockFree(t, dataDir)

	firstFingerprint := dbCheckTestRead(t, paths.Fingerprint)
	result = serveTestRun("migrate", "--config", configPath)
	if result.code != cliExitSuccess || result.stdout != "" || result.stderr != "" {
		t.Fatalf("second devflow migrate = exit %d stdout %q stderr %q, want exit 0 with empty output",
			result.code, result.stdout, result.stderr)
	}
	if got := dbCheckTestRead(t, paths.Fingerprint); !bytes.Equal(got, firstFingerprint) {
		t.Errorf("fingerprint after repeat migrate = %q, want %q", got, firstFingerprint)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("repeat migrate with matching fingerprint created backups %v", backups)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("repeat migrate invoked gh %d times, want none", count)
	}
	startTestAssertLockFree(t, dataDir)

	conn := backupTestOpen(t, paths.Database, "busy_timeout(5000)")
	if _, execErr := conn.Exec(
		`INSERT INTO train_targets (repo, target, target_head, updated) VALUES (?, ?, ?, ?)`,
		"project:1", "main", "deadbeef", "2026-12-17T10:00:00Z",
	); execErr != nil {
		_ = conn.Close()
		t.Fatalf("seed train_targets marker row: %v", execErr)
	}
	if closeErr := conn.Close(); closeErr != nil {
		t.Fatalf("close seed connection: %v", closeErr)
	}
	// A stale fingerprint stands in for a schema change and must trigger a
	// VACUUM INTO safety snapshot before the migrations run.
	dataDirTestWriteFile(t, paths.Fingerprint, 0o600, "sha256:stale-schema\n")

	result = serveTestRun("migrate", "--config", configPath)
	if result.code != cliExitSuccess || result.stdout != "" || result.stderr != "" {
		t.Fatalf("migrate after stale fingerprint = exit %d stdout %q stderr %q, want exit 0 with empty output",
			result.code, result.stdout, result.stderr)
	}
	backupPath := migrateTestBackupPath(t, paths.Backups)
	dataDirTestCheckDir(t, paths.Backups, 0o700)
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("stat backup %s: %v", backupPath, err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("backup permissions = %04o, want 0600", info.Mode().Perm())
	}
	if got := startTestQueryInt(t, backupPath,
		`SELECT count(*) FROM train_targets WHERE repo = ? AND target = ? AND target_head = ?`,
		"project:1", "main", "deadbeef"); got != 1 {
		t.Errorf("backup train_targets marker count = %d, want 1", got)
	}
	trainIntegrationAssertTrainTables(t, backupPath)
	if got := startTestQueryInt(t, paths.Database,
		`SELECT count(*) FROM train_targets WHERE repo = ? AND target = ? AND target_head = ?`,
		"project:1", "main", "deadbeef"); got != 1 {
		t.Errorf("current train_targets marker count after backup = %d, want 1", got)
	}
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, wantFingerprint+"\n")
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("backups after stale fingerprint = %v, want one", backups)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("backup migrate invoked gh %d times, want none", count)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestTrainIntegrationLazyAuth verifies that the service starts without
// GitHub credentials, requests no token at startup, and returns the merge-train
// auth-error problem without leaking secrets when a train GitHub operation runs.
func TestTrainIntegrationLazyAuth(t *testing.T) {
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	f := newTrainIntegrationFixtureWithSandbox(t, trainIntegrationEnabledConfig, false)
	f.start()

	res := f.request(http.MethodGet, "/health", nil, nil)
	if res.status != http.StatusOK {
		t.Fatalf("GET /health answered %d, want 200; body %s", res.status, res.body)
	}
	res = f.request(http.MethodGet, "/ready", nil, nil)
	if res.status != http.StatusOK {
		t.Fatalf("GET /ready answered %d, want 200; body %s", res.status, res.body)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Fatalf("service invoked gh %d times at startup, want no token request", count)
	}
	if requests := f.github.Requests(); len(requests) != 0 {
		t.Fatalf("service called GitHub %d times at startup, want none", len(requests))
	}
	dbPath := pathsOf(f.dataDir).Database
	trainIntegrationAssertTrainTables(t, dbPath)

	// Seed a registered project after startup so no external scheduler startup
	// observation requests a token; train.status must trigger the lazy token
	// request itself when it synchronizes the runtime.
	conn := backupTestOpen(t, dbPath, "busy_timeout(5000)")
	if _, execErr := conn.Exec(
		`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
		424242, trainIntegrationLazy, "main", strings.Repeat("c", 40), filepath.Join(f.dir, "clone"), startTestFixedTime,
	); execErr != nil {
		_ = conn.Close()
		t.Fatalf("seed project row: %v", execErr)
	}
	if closeErr := conn.Close(); closeErr != nil {
		t.Fatalf("close seeded project connection: %v", closeErr)
	}

	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Fatalf("gh token invocation count = %d after seeding project, want none before a train GitHub operation", count)
	}
	statusPath := trainIntegrationProjectPath("/api/v1/trains/main/status", trainIntegrationLazy)
	res = f.request(http.MethodGet, statusPath, nil, nil)
	problem := trainIntegrationAssertProblem(t, res, http.StatusBadGateway, "urn:merge-train:auth-error", "GitHub authentication failed")
	if detail, _ := problem["detail"].(string); !strings.Contains(detail, "GitHub token unavailable") {
		t.Errorf("auth problem detail = %q, want GitHub token unavailable", detail)
	}
	if strings.Contains(res.text(), trainIntegrationSecret) {
		t.Errorf("auth problem response leaks the secret: %s", res.body)
	}
	for name, values := range res.header {
		for _, value := range values {
			if strings.Contains(value, trainIntegrationSecret) {
				t.Errorf("auth problem header %s leaks the secret", name)
			}
		}
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count == 0 {
		t.Errorf("gh token invocation count = 0, want at least one lazy request for the train GitHub operation")
	}
	if requests := f.github.Requests(); len(requests) != 0 {
		t.Errorf("failed auth still sent %d GitHub requests, want none", len(requests))
	}
	if diag := f.diag.String(); strings.Contains(diag, trainIntegrationSecret) {
		t.Errorf("service diagnostics leak the secret: %s", diag)
	}
	if logs := f.logText(); strings.Contains(logs, trainIntegrationSecret) {
		t.Errorf("service log leaks the secret: %s", logs)
	}

	res = f.request(http.MethodGet, "/health", nil, nil)
	if res.status != http.StatusOK {
		t.Errorf("GET /health after auth failure answered %d, want 200; body %s", res.status, res.body)
	}
}

// TestTrainIntegrationHealthReadyAndLegacyTools checks the operations probes
// and that legacy devflow session, ledger and notify tools remain registered
// and usable alongside train.
func TestTrainIntegrationHealthReadyAndLegacyTools(t *testing.T) {
	f := newTrainIntegrationFixture(t, trainIntegrationEnabledConfig)
	f.start()
	f.registerProject(trainIntegrationAlpha)

	healthRes := f.request(http.MethodGet, "/health", nil, nil)
	health := trainIntegrationExpectSuccess(t, healthRes)
	if health["status"] != "ok" || len(health) != 1 {
		t.Errorf("GET /health body = %v, want only status ok", health)
	}
	readyRes := f.request(http.MethodGet, "/ready", nil, nil)
	ready := trainIntegrationExpectSuccess(t, readyRes)
	if ready["status"] != "ready" || len(ready) != 1 {
		t.Errorf("GET /ready body = %v, want only status ready", ready)
	}

	docRes := f.request(http.MethodGet, "/openapi.json", nil, nil)
	doc := trainIntegrationExpectSuccess(t, docRes)
	operations := trainIntegrationOpenAPIOperations(t, doc)
	for _, id := range trainIntegrationLegacyOperations {
		if _, ok := operations[id]; !ok {
			t.Errorf("merged OpenAPI is missing legacy operation %s", id)
		}
	}
	paths, _ := doc["paths"].(map[string]any)
	for _, path := range []string{
		"/api/v1/session/register", "/api/v1/session/rename",
		"/api/v1/ledger/create", "/api/v1/ledger/record",
		"/api/v1/notify/list", "/api/v1/reconcile/list",
		"/api/v1/trains/config", "/api/v1/trains/{target}/status",
	} {
		if _, ok := paths[path]; !ok {
			t.Errorf("merged OpenAPI is missing path %s", path)
		}
	}

	tools := f.toolsList()
	byName := map[string]trainIntegrationTool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	for _, name := range trainIntegrationLegacyOperations {
		if _, ok := byName[name]; !ok {
			t.Errorf("tools/list is missing legacy tool %s", name)
		}
	}
	for _, name := range trainIntegrationExpectedTools {
		if _, ok := byName[name]; !ok {
			t.Errorf("tools/list is missing train tool %s", name)
		}
	}
	for _, display := range []string{
		"mcp__devflow__session_register", "mcp__devflow__ledger_create",
		"mcp__devflow__notify_list", "mcp__devflow__train_status",
	} {
		found := false
		for name := range byName {
			if "mcp__devflow__"+strings.ReplaceAll(name, ".", "_") == display {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("tools/list lacks legacy display tool %s", display)
		}
	}

	sessionKey := f.registerSession("legacy-smoke", trainIntegrationAlpha)

	create := f.callTool("ledger.create", map[string]any{
		"body": map[string]any{
			"items": []map[string]any{{"kind": "task", "title": "Legacy smoke task"}},
		},
	}, sessionKey)
	if create.isError {
		t.Fatalf("ledger.create failed: %s", create.text)
	}
	var created struct {
		Items []struct {
			ID    int64  `json:"id"`
			Kind  string `json:"kind"`
			Title string `json:"title"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(create.text), &created); err != nil {
		t.Fatalf("decode ledger.create response %q: %v", create.text, err)
	}
	if len(created.Items) != 1 {
		t.Fatalf("ledger.create returned %d items, want 1 (%s)", len(created.Items), create.text)
	}
	if created.Items[0].ID <= 0 || created.Items[0].Kind != "task" || created.Items[0].Title != "Legacy smoke task" {
		t.Errorf("ledger.create item = %+v, want task with positive id and title", created.Items[0])
	}

	notify := f.callTool("notify.list", nil, sessionKey)
	if notify.isError {
		t.Fatalf("notify.list failed: %s", notify.text)
	}
	var notifications struct {
		Notifications []any `json:"notifications"`
	}
	if err := json.Unmarshal([]byte(notify.text), &notifications); err != nil {
		t.Fatalf("decode notify.list response %q: %v", notify.text, err)
	}
	if len(notifications.Notifications) != 0 {
		t.Errorf("notify.list returned %d notifications for a new session, want 0", len(notifications.Notifications))
	}
}

// trainIntegrationAssertDisabledBaseline checks that a running service with
// train disabled matches the pre-train baseline: no train module, routes, MCP
// tools, OpenAPI paths/schemas or train.event, no train migrations or schema
// fingerprint change, no GitHub/token requests and a prompt Stop without the
// train drain wait.
func trainIntegrationAssertDisabledBaseline(t *testing.T, f *trainIntegrationFixture, ghMarker string) {
	t.Helper()
	if f.config.TrainEnabled {
		t.Fatal("TrainEnabled = true, want false for disabled configuration")
	}
	if _, ok := f.inst.registry.Lookup(train.ModuleName); ok {
		t.Errorf("registered modules include %q, want no train module", train.ModuleName)
	}
	if _, err := core.Resolve[train.ManagerService](f.inst.registry); !errors.Is(err, core.ErrMissingProvider) {
		t.Errorf("resolve train.ManagerService while disabled: err = %v, want ErrMissingProvider", err)
	}

	for _, probe := range []string{"/health", "/ready"} {
		res := f.request(http.MethodGet, probe, nil, nil)
		if res.status != http.StatusOK {
			t.Errorf("GET %s answered %d, want 200; body %s", probe, res.status, res.body)
		}
	}

	for _, endpoint := range trainIntegrationScopeEndpoints() {
		res := f.request(endpoint.method, endpoint.path, nil, endpoint.body)
		if res.status != http.StatusNotFound {
			t.Errorf("%s %s answered %d while train disabled, want 404; body %s",
				endpoint.method, endpoint.path, res.status, res.body)
		}
	}
	for _, legacy := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/mcp/train"},
		{http.MethodPost, "/mcp/train"},
		{http.MethodGet, "/api/v1/status"},
		{http.MethodPost, "/api/v1/submit"},
	} {
		res := f.request(legacy.method, legacy.path, map[string]string{
			"Content-Type": "application/json",
			"Accept":       "application/json, text/event-stream",
		}, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		if res.status != http.StatusNotFound {
			t.Errorf("%s %s answered %d while train disabled, want 404; body %s",
				legacy.method, legacy.path, res.status, res.body)
		}
	}

	docRes := f.request(http.MethodGet, "/openapi.json", nil, nil)
	doc := trainIntegrationExpectSuccess(t, docRes)
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatalf("OpenAPI document has no paths object: %v", doc["paths"])
	}
	for path := range paths {
		if strings.HasPrefix(path, "/api/v1/trains") {
			t.Errorf("disabled OpenAPI declares train path %s", path)
		}
	}
	operations := trainIntegrationOpenAPIOperations(t, doc)
	for id := range operations {
		if strings.HasPrefix(id, "train.") {
			t.Errorf("disabled OpenAPI declares train operation %s", id)
		}
	}
	for _, id := range trainIntegrationLegacyOperations {
		if _, ok := operations[id]; !ok {
			t.Errorf("disabled OpenAPI is missing legacy operation %s", id)
		}
	}
	components, _ := doc["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	if problem, _ := schemas["Problem"].(map[string]any); problem == nil {
		t.Error("disabled OpenAPI lacks the shared Problem schema")
	}
	for _, name := range trainIntegrationExpectedSchemas {
		if name == "Problem" {
			continue
		}
		if _, ok := schemas[name]; ok {
			t.Errorf("disabled OpenAPI declares train schema %q", name)
		}
	}

	tools := f.toolsList()
	gotTools := make([]string, 0, len(tools))
	for _, tool := range tools {
		gotTools = append(gotTools, tool.Name)
	}
	sort.Strings(gotTools)
	wantTools := slices.Clone(trainIntegrationLegacyOperations)
	sort.Strings(wantTools)
	if !slices.Equal(gotTools, wantTools) {
		t.Errorf("disabled MCP tools = %v, want legacy tools %v", gotTools, wantTools)
	}
	for _, name := range gotTools {
		if strings.HasPrefix(name, "train.") {
			t.Errorf("disabled MCP tools include %s", name)
		}
	}

	eventsRes := f.eventsListRaw()
	var eventsEnvelope struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(eventsRes.body, &eventsEnvelope); err != nil {
		t.Fatalf("decode disabled events/list envelope %s: %v", eventsRes.body, err)
	}
	if eventsEnvelope.Error != nil {
		if eventsEnvelope.Error.Code != -32601 || !strings.Contains(eventsEnvelope.Error.Message, "events/list") {
			t.Errorf("disabled events/list error = %+v, want method-not-found without event types", eventsEnvelope.Error)
		}
	} else {
		var listed map[string]any
		if err := json.Unmarshal(eventsEnvelope.Result, &listed); err != nil {
			t.Fatalf("decode disabled events/list result %s: %v", eventsEnvelope.Result, err)
		}
		rawEvents, ok := listed["events"].([]any)
		if !ok {
			t.Fatalf("events/list has no events array while disabled: %v", listed)
		}
		for _, rawEvent := range rawEvents {
			event, _ := rawEvent.(map[string]any)
			if event["name"] == "train.event" {
				t.Errorf("disabled events/list declares train.event")
			}
		}
	}
	for _, resource := range core.Resources[events.Type](f.inst.registry) {
		if resource.Value.Name == "train.event" {
			t.Errorf("disabled registry declares train.event")
		}
	}

	dbPath := pathsOf(f.dataDir).Database
	if tables := trainIntegrationTrainTables(t, dbPath); len(tables) != 0 {
		t.Errorf("disabled database has train tables %v, want none", tables)
	}
	if rows := startTestQueryInt(t, dbPath, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
		t.Errorf("disabled database has %d train migration rows, want 0", rows)
	}
	wantFingerprint := migrateTestFingerprint(t, DefaultModules(f.config, f.clk))
	stored := dbCheckTestRead(t, pathsOf(f.dataDir).Fingerprint)
	if string(stored) != wantFingerprint+"\n" {
		t.Errorf("disabled schema fingerprint = %q, want baseline %q", string(stored), wantFingerprint+"\n")
	}
	enabledConfig := f.config
	enabledConfig.TrainEnabled = true
	enabledModules := DefaultModules(enabledConfig, f.clk)
	withoutTrain := slices.DeleteFunc(slices.Clone(enabledModules), func(module core.Module) bool {
		return module.Name == train.ModuleName
	})
	if baseline := migrateTestFingerprint(t, withoutTrain); baseline != wantFingerprint {
		t.Errorf("disabled fingerprint = %s, want pre-train baseline fingerprint %s", wantFingerprint, baseline)
	}

	if requests := f.github.Requests(); len(requests) != 0 {
		t.Errorf("disabled service made %d GitHub requests, want none", len(requests))
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("disabled service invoked gh %d times, want no token request", count)
	}

	const stopBound = 2 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), stopBound)
	defer cancel()
	stoppedAt := time.Now()
	if err := f.inst.Stop(ctx); err != nil {
		t.Errorf("disabled Stop: %v", err)
	}
	if elapsed := time.Since(stoppedAt); elapsed >= stopBound {
		t.Errorf("disabled Stop took %s, want under %s with no train drain wait", elapsed, stopBound)
	}
}

// TestTrainIntegrationDisabledDefaultBaseline checks that a configuration with
// no train section leaves devflow on the pre-train baseline.
func TestTrainIntegrationDisabledDefaultBaseline(t *testing.T) {
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	f := newTrainIntegrationFixtureWithSandbox(t, "", false)
	f.start()
	trainIntegrationAssertDisabledBaseline(t, f, ghMarker)
}

// TestTrainIntegrationDisabledWithOverrides checks that explicit
// train.enabled: false with valid overrides behaves like the baseline while
// LoadConfig still validates those overrides.
func TestTrainIntegrationDisabledWithOverrides(t *testing.T) {
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	f := newTrainIntegrationFixtureWithSandbox(t, `train:
  enabled: false
  max-targets: 7
  poll-interval: 30s
  projects:
    acme/beta:
      max-targets: 3
      allowed-targets: [main, develop]
`, false)
	f.start()
	if f.config.TrainEnabled {
		t.Fatal("TrainEnabled = true, want false for explicit train.enabled: false")
	}
	beta, err := f.config.EffectiveTrainConfig(external.Project{Name: trainIntegrationBeta, Target: "main"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(beta) while disabled: %v", err)
	}
	if beta.MaxTargets != 3 || beta.PollInterval != 30*time.Second ||
		!slices.Equal(beta.AllowedTargets, []string{"main", "develop"}) {
		t.Errorf("disabled beta EffectiveTrainConfig = %+v, want stored override", beta)
	}
	other, err := f.config.EffectiveTrainConfig(external.Project{Name: "acme/other", Target: "main"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(other) while disabled: %v", err)
	}
	if other.MaxTargets != 7 || other.PollInterval != 30*time.Second ||
		!slices.Equal(other.AllowedTargets, []string{"main"}) {
		t.Errorf("disabled other EffectiveTrainConfig = %+v, want global overrides", other)
	}
	trainIntegrationAssertDisabledBaseline(t, f, ghMarker)

	for _, tc := range []struct {
		name  string
		block string
		wants []string
	}{
		{
			name:  "invalid global value",
			block: "train:\n  enabled: false\n  max-targets: 0\n",
			wants: []string{"train.max-targets", "between 1 and 1000"},
		},
		{
			name:  "invalid project override",
			block: "train:\n  enabled: false\n  projects:\n    acme/beta:\n      max-targets: 0\n",
			wants: []string{"train.projects.acme/beta.max-targets", "between 1 and 1000"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath, _ := migrateTestWriteConfig(t, dir, tc.block)
			_, err := LoadConfig(configPath)
			if err == nil {
				t.Fatal("LoadConfig accepted invalid train override while disabled")
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("LoadConfig error %q does not contain %q", err.Error(), want)
				}
			}
		})
	}
}

// TestTrainIntegrationDisabledMigrateAndFingerprint checks disabled migrate
// creates only baseline tables and fingerprint, explicit false with overrides
// yields the same fingerprint, and enabling train against an existing baseline
// database changes the fingerprint and takes a safety backup before applying
// train migrations.
func TestTrainIntegrationDisabledMigrateAndFingerprint(t *testing.T) {
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	paths := pathsOf(dataDir)

	result := serveTestRun("migrate", "--config", configPath)
	if result.code != cliExitSuccess || result.stdout != "" || result.stderr != "" {
		t.Fatalf("disabled devflow migrate = exit %d stdout %q stderr %q, want exit 0 with empty output",
			result.code, result.stdout, result.stderr)
	}
	c, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if c.TrainEnabled {
		t.Fatal("TrainEnabled = true, want default false without train section")
	}
	disabledFingerprint := migrateTestFingerprint(t, DefaultModules(c, clock.Real()))
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, disabledFingerprint+"\n")
	if tables := trainIntegrationTrainTables(t, paths.Database); len(tables) != 0 {
		t.Errorf("disabled migrate created train tables %v, want none", tables)
	}
	if rows := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
		t.Errorf("disabled migrate recorded %d train migrations, want 0", rows)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("disabled migrate backups = %v, want none", backups)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("disabled migrate invoked gh %d times, want none", count)
	}
	startTestAssertLockFree(t, dataDir)

	enabledConfig := c
	enabledConfig.TrainEnabled = true
	enabledModules := DefaultModules(enabledConfig, clock.Real())
	enabledFingerprint := migrateTestFingerprint(t, enabledModules)
	if enabledFingerprint == disabledFingerprint {
		t.Errorf("enabled fingerprint = disabled fingerprint %s, want train migrations included", disabledFingerprint)
	}
	withoutTrain := slices.DeleteFunc(slices.Clone(enabledModules), func(module core.Module) bool {
		return module.Name == train.ModuleName
	})
	if baseline := migrateTestFingerprint(t, withoutTrain); baseline != disabledFingerprint {
		t.Errorf("disabled fingerprint = %s, want pre-train baseline fingerprint %s", disabledFingerprint, baseline)
	}

	overridesDir := t.TempDir()
	overridesConfigPath, overridesDataDir := migrateTestWriteConfig(t, overridesDir, `train:
  enabled: false
  max-targets: 7
  projects:
    acme/beta:
      max-targets: 3
`)
	result = serveTestRun("migrate", "--config", overridesConfigPath)
	if result.code != cliExitSuccess || result.stdout != "" || result.stderr != "" {
		t.Fatalf("disabled-with-overrides migrate = exit %d stdout %q stderr %q, want exit 0 with empty output",
			result.code, result.stdout, result.stderr)
	}
	overridesPaths := pathsOf(overridesDataDir)
	dataDirTestCheckFile(t, overridesPaths.Fingerprint, 0o600, disabledFingerprint+"\n")
	if tables := trainIntegrationTrainTables(t, overridesPaths.Database); len(tables) != 0 {
		t.Errorf("disabled-with-overrides migrate created train tables %v, want none", tables)
	}
	if rows := startTestQueryInt(t, overridesPaths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
		t.Errorf("disabled-with-overrides migrate recorded %d train migrations, want 0", rows)
	}
	if backups := migrateTestBackupNames(t, overridesPaths.Backups); len(backups) != 0 {
		t.Errorf("disabled-with-overrides migrate backups = %v, want none", backups)
	}
	startTestAssertLockFree(t, overridesDataDir)

	// Enabling train against the existing baseline database changes the schema
	// fingerprint and takes a safety backup before applying train migrations.
	configPath, dataDir = migrateTestWriteConfig(t, dir, trainIntegrationEnabledConfig)
	result = serveTestRun("migrate", "--config", configPath)
	if result.code != cliExitSuccess || result.stdout != "" || result.stderr != "" {
		t.Fatalf("enabled migrate over baseline = exit %d stdout %q stderr %q, want exit 0 with empty output",
			result.code, result.stdout, result.stderr)
	}
	trainIntegrationAssertTrainTables(t, paths.Database)
	if rows := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows == 0 {
		t.Error("enabled migrate over baseline recorded no train migrations")
	}
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, enabledFingerprint+"\n")
	backupPath := migrateTestBackupPath(t, paths.Backups)
	if tables := trainIntegrationTrainTables(t, backupPath); len(tables) != 0 {
		t.Errorf("safety backup contains train tables %v, want baseline tables only", tables)
	}
	if rows := startTestQueryInt(t, backupPath, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
		t.Errorf("safety backup has %d train migration rows, want baseline only", rows)
	}
	if got := startTestQueryInt(t, backupPath, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'projects'"); got != 1 {
		t.Errorf("safety backup projects table count = %d, want baseline schema", got)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("enabled migrate over baseline invoked gh %d times, want none", count)
	}
	startTestAssertLockFree(t, dataDir)

	result = serveTestRun("migrate", "--config", configPath)
	if result.code != cliExitSuccess || result.stdout != "" || result.stderr != "" {
		t.Fatalf("repeat enabled migrate = exit %d stdout %q stderr %q, want exit 0 with empty output",
			result.code, result.stdout, result.stderr)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 1 {
		t.Errorf("repeat enabled migrate backups = %v, want the single baseline backup", backups)
	}
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, enabledFingerprint+"\n")
	startTestAssertLockFree(t, dataDir)
}

// TestTrainIntegrationEnabledThenDisabledMigrationError checks that disabling
// train after its migrations were recorded is rejected as an unknown migration
// by migrate and start without modifying the database or taking a backup.
func TestTrainIntegrationEnabledThenDisabledMigrationError(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, trainIntegrationEnabledConfig)
	paths := pathsOf(dataDir)
	if err := runMigrateWithModules(context.Background(), configPath, DefaultModules); err != nil {
		t.Fatalf("enabled migrate: %v", err)
	}
	trainIntegrationAssertTrainTables(t, paths.Database)
	if rows := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows == 0 {
		t.Fatal("enabled migrate recorded no train migrations")
	}

	beforeDB := dbCheckTestRead(t, paths.Database)
	beforeFingerprint := dbCheckTestRead(t, paths.Fingerprint)

	configPath, _ = migrateTestWriteConfig(t, dir, "train:\n  enabled: false\n")
	c, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig disabled: %v", err)
	}
	if c.TrainEnabled {
		t.Fatal("TrainEnabled = true, want false after disabling train")
	}

	err = runMigrateWithModules(context.Background(), configPath, DefaultModules)
	startErr := startTestExpectStartError(t, err, StartUnknownMigration)
	for _, want := range []string{paths.Database, train.ModuleName, "newer version"} {
		if !strings.Contains(startErr.Detail, want) {
			t.Errorf("unknown-migration detail %q does not contain %q", startErr.Detail, want)
		}
	}
	if after := dbCheckTestRead(t, paths.Database); !bytes.Equal(beforeDB, after) {
		t.Error("disabled migrate changed the database with recorded train migrations")
	}
	if after := dbCheckTestRead(t, paths.Fingerprint); !bytes.Equal(beforeFingerprint, after) {
		t.Error("disabled migrate changed the schema fingerprint")
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("disabled migrate backups = %v, want none", backups)
	}
	startTestAssertLockFree(t, dataDir)

	result := serveTestRun("migrate", "--config", configPath)
	serveTestAssertError(t, result, cliExitRuntime, paths.Database, train.ModuleName, "newer version")
	if after := dbCheckTestRead(t, paths.Database); !bytes.Equal(beforeDB, after) {
		t.Error("devflow migrate changed the database with recorded train migrations")
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("devflow migrate backups = %v, want none", backups)
	}
	startTestAssertLockFree(t, dataDir)

	_, startErrRaw := Start(context.Background(), StartOptions{
		DataDir: dataDir,
		Clock:   clock.Real(),
		Load:    func() (Config, error) { return LoadConfig(configPath) },
		Modules: func(loaded Config) []core.Module { return DefaultModules(loaded, clock.Real()) },
		Stderr:  io.Discard,
	})
	startTestExpectStartError(t, startErrRaw, StartUnknownMigration)
	if after := dbCheckTestRead(t, paths.Database); !bytes.Equal(beforeDB, after) {
		t.Error("Start changed the database with recorded train migrations")
	}
	if after := dbCheckTestRead(t, paths.Fingerprint); !bytes.Equal(beforeFingerprint, after) {
		t.Error("Start changed the schema fingerprint")
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("Start backups = %v, want none", backups)
	}
	startTestAssertLockFree(t, dataDir)
}
