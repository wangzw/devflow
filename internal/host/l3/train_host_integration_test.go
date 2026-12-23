package l3

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/train"
)

const (
	trainIntegrationAlpha = "acme/alpha"
	trainIntegrationBeta  = "acme/beta"
	trainIntegrationLazy  = "acme/lazy"

	trainIntegrationProjectDescription = "Project full name owner/repo; omitted uses the current session's default project; HTTP calls without a session and train.event subscriptions must provide it."

	trainIntegrationSecret = "gho_train_integration_secret_do_not_leak_9f3a"

	trainIntegrationDisabledConfig = `train:
  enabled: false
observe:
  enabled: false
`

	trainIntegrationDisabledOverridesConfig = `train:
  enabled: false
  max-targets: 7
  poll-interval: 30s
  projects:
    acme/beta:
      max-targets: 3
      allowed-targets: [main, develop]
observe:
  enabled: false
`
)

var trainIntegrationTrainTableNames = []string{
	"train_actions",
	"train_check_runs",
	"train_events",
	"train_failures",
	"train_runs",
	"train_segments",
	"train_target_unavailable",
	"train_targets",
}

var trainIntegrationFingerprintPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}\n$`)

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
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.retry", method: http.MethodPost, path: "/api/v1/trains/segments/{id}/retry",
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.accept", method: http.MethodPost, path: "/api/v1/trains/segments/{id}/accept",
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.events", method: http.MethodGet, path: "/api/v1/trains/{target}/events",
		statuses:     []string{"200", "400", "404", "410", "500", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.watch", method: http.MethodGet, path: "/api/v1/trains/{target}/watch",
		statuses:     []string{"200", "400", "404", "409", "500", "502", "503"},
		successMedia: "text/event-stream",
	},
	{
		id: "train.report", method: http.MethodGet, path: "/api/v1/trains/{target}/report",
		statuses:     []string{"200", "400", "404", "500", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.sync", method: http.MethodPost, path: "/api/v1/trains/{target}/sync",
		statuses:     []string{"200", "400", "404", "409", "500", "502", "503", "504"},
		successMedia: "application/json",
	},
	{
		id: "train.pause", method: http.MethodPost, path: "/api/v1/trains/{target}/pause",
		statuses:     []string{"200", "400", "404", "413", "415", "500", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.resume", method: http.MethodPost, path: "/api/v1/trains/{target}/resume",
		statuses:     []string{"200", "400", "404", "409", "413", "415", "500", "503"},
		successMedia: "application/json",
	},
	{
		id: "train.config", method: http.MethodGet, path: "/api/v1/trains/config",
		statuses:     []string{"200", "400", "404", "500", "503"},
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

func trainIntegrationMediaType(value string) string {
	parsed, _, err := mime.ParseMediaType(value)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(value))
	}
	return strings.ToLower(parsed)
}

func trainIntegrationDecodeJSON(t *testing.T, res trainFixtureResponse) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(res.Body, &decoded); err != nil {
		t.Fatalf("decode JSON response %q: %v", string(res.Body), err)
	}
	return decoded
}

func trainIntegrationExpectSuccess(t *testing.T, res trainFixtureResponse) map[string]any {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("response status = %d, want 200; body %s", res.Status, res.Body)
	}
	if media := trainIntegrationMediaType(res.Header.Get("Content-Type")); media != "application/json" {
		t.Errorf("response Content-Type = %q, want application/json", res.Header.Get("Content-Type"))
	}
	return trainIntegrationDecodeJSON(t, res)
}

func trainIntegrationRequireProblem(t *testing.T, res trainFixtureResponse, wantCode apperr.Code, wantTitle string) apperr.Document {
	t.Helper()
	wantStatus := apperr.Status(wantCode)
	if res.Status != wantStatus {
		t.Fatalf("problem status = %d, want %d for code %s; body %s", res.Status, wantStatus, wantCode, res.Body)
	}
	if !apperr.IsProblemMediaType(res.Header.Get("Content-Type")) {
		t.Fatalf("problem Content-Type = %q, want %s; body %s", res.Header.Get("Content-Type"), apperr.MediaType, res.Body)
	}
	doc, ok := apperr.DecodeDocument(res.Body)
	if !ok {
		t.Fatalf("decoding problem body %q: not a problem document", res.Body)
	}
	if !apperr.InNamespace(doc.Type) {
		t.Fatalf("problem type = %q, want urn:devflow namespace; body=%s", doc.Type, res.Body)
	}
	code, known := apperr.FromType(doc.Type)
	if !known || code != wantCode {
		t.Fatalf("problem type = %q (code %q known=%t), want code %s; body=%s", doc.Type, code, known, wantCode, res.Body)
	}
	if doc.Status != wantStatus {
		t.Fatalf("problem status member = %d, want %d; body=%s", doc.Status, wantStatus, res.Body)
	}
	if wantTitle != "" && doc.Title != wantTitle {
		t.Errorf("problem title = %q, want %q; body=%s", doc.Title, wantTitle, res.Body)
	}
	if strings.TrimSpace(doc.Title) == "" {
		t.Errorf("problem title is empty; body=%s", res.Body)
	}
	return doc
}

func trainIntegrationProjectPath(path, project string) string {
	if project == "" {
		return path
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + "project=" + url.QueryEscape(project)
}

func trainIntegrationMCPEnvelope(t *testing.T, res trainFixtureResponse) (json.RawMessage, json.RawMessage) {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("POST /mcp answered %d, want 200; body %s", res.Status, res.Body)
	}
	if got := trainIntegrationMediaType(res.Header.Get("Content-Type")); got != "application/json" {
		t.Errorf("POST /mcp Content-Type = %q, want application/json", res.Header.Get("Content-Type"))
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(res.Body, &envelope); err != nil {
		t.Fatalf("decode JSON-RPC envelope %s: %v", res.Body, err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		t.Fatalf("JSON-RPC error: %s", envelope.Error)
	}
	return envelope.Result, envelope.Error
}

func trainIntegrationMCPCall(t *testing.T, f *trainFixture, method string, params any, sessionKey string) json.RawMessage {
	t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	res := f.MCPRequest(body, sessionKey, nil)
	result, _ := trainIntegrationMCPEnvelope(t, res)
	return result
}

type trainIntegrationTool struct {
	Name        string         `json:"name"`
	InputSchema map[string]any `json:"inputSchema"`
}

func trainIntegrationToolsList(t *testing.T, f *trainFixture) []trainIntegrationTool {
	t.Helper()
	raw := trainIntegrationMCPCall(t, f, "tools/list", map[string]any{}, "")
	var result struct {
		Tools []trainIntegrationTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode tools/list result %s: %v", raw, err)
	}
	return result.Tools
}

type trainIntegrationToolCall struct {
	isError bool
	text    string
}

func trainIntegrationCallTool(t *testing.T, f *trainFixture, name string, arguments map[string]any, sessionKey string) trainIntegrationToolCall {
	t.Helper()
	if arguments == nil {
		arguments = map[string]any{}
	}
	res := f.MCPRequest(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": arguments},
	}, sessionKey, nil)
	resultRaw, _ := trainIntegrationMCPEnvelope(t, res)
	var result struct {
		IsError           bool              `json:"isError"`
		Content           []json.RawMessage `json:"content"`
		StructuredContent json.RawMessage   `json:"structuredContent"`
	}
	if err := json.Unmarshal(resultRaw, &result); err != nil {
		t.Fatalf("decode tools/call result %s: %v", resultRaw, err)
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
	return trainIntegrationToolCall{isError: result.IsError, text: text}
}

func trainIntegrationRegisterSessionWithKey(t *testing.T, f *trainFixture, key, name, project string) {
	t.Helper()
	args := map[string]any{"name": name, "takeover": true}
	if project != "" {
		args["project"] = project
		args["directory"] = f.Repo(project).Path()
	}
	call := trainIntegrationCallTool(t, f, "session.register", map[string]any{"body": args}, key)
	if call.isError {
		t.Fatalf("session.register %q failed: %s", name, call.text)
	}
	var reply struct {
		Name    string  `json:"name"`
		Project *string `json:"project"`
	}
	if err := json.Unmarshal([]byte(call.text), &reply); err != nil {
		t.Fatalf("decode session.register response %q: %v", call.text, err)
	}
	if reply.Name != name {
		t.Errorf("session.register returned name %q, want %q", reply.Name, name)
	}
	if project == "" {
		if reply.Project != nil {
			t.Errorf("projectless session.register returned project %v, want null", *reply.Project)
		}
	} else if reply.Project == nil || *reply.Project != project {
		t.Errorf("session.register returned project %v, want %q", reply.Project, project)
	}
}

func trainIntegrationRegisterSession(t *testing.T, f *trainFixture, name, project string) string {
	t.Helper()
	key := newTrainFixtureSessionKey(t)
	trainIntegrationRegisterSessionWithKey(t, f, key, name, project)
	return key
}

func trainIntegrationOpenReadOnlyDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		t.Fatalf("open read-only sqlite %s: %v", path, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func trainIntegrationOpenWritableDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	dsn := (&url.URL{Scheme: "file", Path: path}).String() + "?_pragma=busy_timeout(5000)&_timezone=UTC"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open writable sqlite %s: %v", path, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func trainIntegrationQueryInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var value int
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func trainIntegrationTrainTables(t *testing.T, dbPath string) []string {
	t.Helper()
	conn := trainIntegrationOpenReadOnlyDB(t, dbPath)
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
	if got := trainIntegrationTrainTables(t, dbPath); !slices.Equal(got, trainIntegrationTrainTableNames) {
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

func trainIntegrationEventsListRaw(t *testing.T, f *trainFixture) trainFixtureResponse {
	t.Helper()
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
	return f.MCPRequest(body, "", map[string]string{
		"Mcp-Protocol-Version": "2026-07-28",
		"Mcp-Method":           "events/list",
	})
}

func trainIntegrationEventsList(t *testing.T, f *trainFixture) map[string]any {
	t.Helper()
	resultRaw, _ := trainIntegrationMCPEnvelope(t, trainIntegrationEventsListRaw(t, f))
	var result map[string]any
	if err := json.Unmarshal(resultRaw, &result); err != nil {
		t.Fatalf("decode events/list result %s: %v", resultRaw, err)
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

func trainIntegrationAssertNoBackups(t *testing.T, f *trainFixture) {
	t.Helper()
	if names := wi445BackupNames(t, filepath.Join(f.dataDir, "backups")); len(names) != 0 {
		t.Errorf("backups = %v, want none", names)
	}
	if _, err := os.Stat(filepath.Join(f.dataDir, "backups")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backups directory exists: %v", err)
	}
}

// TestTrainHostOpenAPIAndMCPTools verifies the merged OpenAPI document, the
// MCP devflow tool schemas, the train.event registration and the absence of
// legacy merge-train MCP or HTTP routes.
func TestTrainHostOpenAPIAndMCPTools(t *testing.T) {
	f := newTrainFixture(t)
	f.Start()

	docRes := f.Request(http.MethodGet, "/openapi.json", nil, nil)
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

	tools := trainIntegrationToolsList(t, f)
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
	initRaw := trainIntegrationMCPCall(t, f, "initialize", map[string]any{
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

	eventListResult := trainIntegrationEventsList(t, f)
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
		res := f.Request(legacy.method, legacy.path, map[string]string{
			"Content-Type": "application/json",
			"Accept":       "application/json, text/event-stream",
		}, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		if res.Status != http.StatusNotFound {
			t.Errorf("%s %s answered %d, want 404; body %s", legacy.method, legacy.path, res.Status, res.Body)
		}
	}
}

// TestTrainHostHTTPProjectScope checks project resolution for every train
// endpoint, the apperr problem shape, session default project use and explicit
// MCP project selection.
func TestTrainHostHTTPProjectScope(t *testing.T) {
	f := newTrainFixture(t, withTrainProjectConfig(trainIntegrationBeta, func(c *train.Config) {
		c.MaxTargets = 7
	}))
	f.Start()
	alphaRepo := f.Repo(trainIntegrationAlpha)
	f.Register(trainIntegrationAlpha, "main")
	f.Register(trainIntegrationBeta, "main")
	alphaHead := alphaRepo.RemoteHeads()["main"]
	if alphaHead == "" {
		t.Fatal("alpha repository has no main head")
	}

	endpoints := trainIntegrationScopeEndpoints()
	if len(endpoints) != 12 {
		t.Fatalf("scope test lists %d endpoints, want 12", len(endpoints))
	}
	for _, endpoint := range endpoints {
		t.Run("missing project/"+endpoint.name, func(t *testing.T) {
			res := f.Request(endpoint.method, endpoint.path, nil, endpoint.body)
			doc := trainIntegrationRequireProblem(t, res, apperr.InvalidArgument, "Bad Request")
			if strings.Contains(doc.Detail, "urn:devflow:") {
				t.Errorf("detail carries devflow error shape: %q", doc.Detail)
			}
		})
		t.Run("unknown project/"+endpoint.name, func(t *testing.T) {
			path := trainIntegrationProjectPath(endpoint.path, "acme/unknown")
			res := f.Request(endpoint.method, path, nil, endpoint.body)
			doc := trainIntegrationRequireProblem(t, res, apperr.NotFound, "project not found")
			if doc.Detail == "" {
				t.Errorf("unknown project detail is empty")
			}
		})
	}

	db := f.DB()
	if got := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM train_targets"); got != 0 {
		t.Errorf("train_targets rows after unresolved calls = %d, want 0", got)
	}
	if got := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM train_events"); got != 0 {
		t.Errorf("train_events rows after unresolved calls = %d, want 0", got)
	}

	alphaKey := trainIntegrationRegisterSession(t, f, "train-scope-alpha", trainIntegrationAlpha)
	alphaHeader := map[string]string{"Devflow-Session": alphaKey}

	res := f.Request(http.MethodGet, "/api/v1/trains/config", alphaHeader, nil)
	var alphaConfig train.ConfigResponse
	if res.Status != http.StatusOK {
		t.Fatalf("session default config status = %d, want 200; body %s", res.Status, res.Body)
	}
	res.DecodeJSON(t, &alphaConfig)
	if alphaConfig.DefaultTarget != "main" {
		t.Errorf("session default config default_target = %q, want main", alphaConfig.DefaultTarget)
	}
	if alphaConfig.MaxTargets != 64 {
		t.Errorf("session default config max_targets = %d, want 64", alphaConfig.MaxTargets)
	}
	if !slices.Equal(alphaConfig.AllowedTargets, []string{"main"}) {
		t.Errorf("session default config allowed_targets = %v, want [main]", alphaConfig.AllowedTargets)
	}
	if strings.Contains(string(res.Body), trainIntegrationAlpha) || strings.Contains(string(res.Body), trainIntegrationBeta) {
		t.Errorf("config response leaks project coordinates: %s", res.Body)
	}

	res = f.Request(http.MethodGet, trainIntegrationProjectPath("/api/v1/trains/config", trainIntegrationBeta), alphaHeader, nil)
	var betaConfig train.ConfigResponse
	if res.Status != http.StatusOK {
		t.Fatalf("explicit beta config status = %d, want 200; body %s", res.Status, res.Body)
	}
	res.DecodeJSON(t, &betaConfig)
	if betaConfig.MaxTargets != 7 {
		t.Errorf("explicit beta config max_targets = %d, want 7", betaConfig.MaxTargets)
	}
	if betaConfig.DefaultTarget != "main" {
		t.Errorf("explicit beta config default_target = %q, want main", betaConfig.DefaultTarget)
	}

	res = f.Request(http.MethodGet, trainIntegrationProjectPath("/api/v1/trains/config", trainIntegrationAlpha), nil, nil)
	var explicitConfig train.ConfigResponse
	if res.Status != http.StatusOK {
		t.Fatalf("explicit alpha config status = %d, want 200; body %s", res.Status, res.Body)
	}
	res.DecodeJSON(t, &explicitConfig)
	if explicitConfig.MaxTargets != 64 {
		t.Errorf("explicit alpha config max_targets = %d, want 64", explicitConfig.MaxTargets)
	}

	res = f.Request(http.MethodGet, "/api/v1/trains/main/status", alphaHeader, nil)
	var status train.StatusResponse
	if res.Status != http.StatusOK {
		t.Fatalf("session default status status = %d, want 200; body %s", res.Status, res.Body)
	}
	res.DecodeJSON(t, &status)
	if status.Target != "main" {
		t.Errorf("status target = %q, want main", status.Target)
	}
	if status.TargetHead != alphaHead {
		t.Errorf("status target_head = %q, want alpha head %s", status.TargetHead, alphaHead)
	}
	if status.Paused.Paused {
		t.Errorf("status paused = true, want false: %+v", status.Paused)
	}
	res = f.Request(http.MethodGet, "/api/v1/trains/main/events?since=0", alphaHeader, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("session default events status = %d, want 200; body %s", res.Status, res.Body)
	}
	eventsPage := trainIntegrationDecodeJSON(t, res)
	if eventsPage["events"] == nil {
		t.Errorf("events response lacks events array: %s", res.Body)
	}
	res = f.Request(http.MethodGet, "/api/v1/trains/main/report", alphaHeader, nil)
	var report train.ReportResponse
	if res.Status != http.StatusOK {
		t.Fatalf("session default report status = %d, want 200; body %s", res.Status, res.Body)
	}
	res.DecodeJSON(t, &report)
	if report.Target != "main" {
		t.Errorf("report target = %q, want main", report.Target)
	}

	res = f.Request(http.MethodPost, "/api/v1/trains/main/pause", alphaHeader, map[string]any{
		"reason": "session default hold", "requested_by": "tester-alpha",
	})
	if res.Status != http.StatusOK {
		t.Fatalf("pause alpha via session default: status %d, body %s", res.Status, res.Body)
	}
	var pause train.PauseResponse
	res.DecodeJSON(t, &pause)
	if pause.State != "paused" || pause.Reason != "session default hold" {
		t.Errorf("pause alpha response = %+v, want paused with session default hold", pause)
	}
	res = f.Request(http.MethodGet, "/api/v1/trains/main/status", alphaHeader, nil)
	var alphaStatus train.StatusResponse
	if res.Status != http.StatusOK {
		t.Fatalf("alpha status after pause status = %d, want 200; body %s", res.Status, res.Body)
	}
	res.DecodeJSON(t, &alphaStatus)
	if !alphaStatus.Paused.Paused || alphaStatus.Paused.Reason != "session default hold" {
		t.Errorf("alpha paused after session default pause = %+v, want true session default hold", alphaStatus.Paused)
	}
	betaAfterPause := f.Status(trainIntegrationBeta, "main")
	if betaAfterPause.Paused.Paused || betaAfterPause.Paused.Reason != "" {
		t.Errorf("beta paused after alpha session default pause = %+v, want false", betaAfterPause.Paused)
	}
	res = f.Request(http.MethodPost, "/api/v1/trains/main/resume", alphaHeader, map[string]any{
		"reason": "session default go", "requested_by": "tester-alpha",
	})
	if res.Status != http.StatusOK {
		t.Fatalf("resume alpha via session default: status %d, body %s", res.Status, res.Body)
	}
	var resume train.ResumeResponse
	res.DecodeJSON(t, &resume)
	if resume.State != "running" {
		t.Errorf("resume alpha state = %q, want running", resume.State)
	}
	res = f.Request(http.MethodGet, "/api/v1/trains/main/status", alphaHeader, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("alpha status after resume status = %d, want 200; body %s", res.Status, res.Body)
	}
	res.DecodeJSON(t, &alphaStatus)
	if alphaStatus.Paused.Paused || alphaStatus.Paused.Reason != "" {
		t.Errorf("alpha paused after session default resume = %+v, want false", alphaStatus.Paused)
	}

	call := trainIntegrationCallTool(t, f, "train.config", nil, alphaKey)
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
	call = trainIntegrationCallTool(t, f, "train.config", map[string]any{"project": trainIntegrationBeta}, alphaKey)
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

	projectlessKey := trainIntegrationRegisterSession(t, f, "train-scope-projectless", "")
	res = f.Request(http.MethodGet, "/api/v1/trains/config", map[string]string{"Devflow-Session": projectlessKey}, nil)
	projectlessProblem := trainIntegrationRequireProblem(t, res, apperr.InvalidArgument, "Bad Request")
	if !strings.Contains(projectlessProblem.Detail, "without a project") {
		t.Errorf("projectless session detail = %q, want without a project", projectlessProblem.Detail)
	}
	res = f.Request(http.MethodGet, "/api/v1/trains/config", map[string]string{"Devflow-Session": newTrainFixtureSessionKey(t)}, nil)
	trainIntegrationRequireProblem(t, res, apperr.InvalidArgument, "Bad Request")
}

// TestTrainHostHealthReadyAndLegacyTools checks the operations probes and that
// legacy devflow session, ledger and notify tools remain registered and usable
// alongside train.
func TestTrainHostHealthReadyAndLegacyTools(t *testing.T) {
	f := newTrainFixture(t)
	f.Start()
	f.Register(trainIntegrationAlpha, "main")

	health := trainIntegrationExpectSuccess(t, f.Request(http.MethodGet, "/health", nil, nil))
	if health["status"] != "ok" || len(health) != 1 {
		t.Errorf("GET /health body = %v, want only status ok", health)
	}
	ready := trainIntegrationExpectSuccess(t, f.Request(http.MethodGet, "/ready", nil, nil))
	if ready["status"] != "ready" || len(ready) != 1 {
		t.Errorf("GET /ready body = %v, want only status ready", ready)
	}

	doc := trainIntegrationExpectSuccess(t, f.Request(http.MethodGet, "/openapi.json", nil, nil))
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

	tools := trainIntegrationToolsList(t, f)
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

	sessionKey := trainIntegrationRegisterSession(t, f, "legacy-smoke", trainIntegrationAlpha)
	create := trainIntegrationCallTool(t, f, "ledger.create", map[string]any{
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

	notify := trainIntegrationCallTool(t, f, "notify.list", nil, sessionKey)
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

// TestTrainHostLazyAuth verifies that the service starts without GitHub
// credentials, requests no token at startup, and returns the apperr auth-error
// problem without leaking secrets when a train GitHub operation runs.
func TestTrainHostLazyAuth(t *testing.T) {
	f := newTrainFixture(t, withTrainFixtureTimeout(20*time.Second))
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	f.Start()

	if res := f.Request(http.MethodGet, "/health", nil, nil); res.Status != http.StatusOK {
		t.Fatalf("GET /health answered %d, want 200; body %s", res.Status, res.Body)
	}
	if res := f.Request(http.MethodGet, "/ready", nil, nil); res.Status != http.StatusOK {
		t.Fatalf("GET /ready answered %d, want 200; body %s", res.Status, res.Body)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Fatalf("service invoked gh %d times at startup, want no token request", count)
	}
	if requests := f.GitHub().Requests(); len(requests) != 0 {
		t.Fatalf("service called GitHub %d times at startup, want none", len(requests))
	}
	dbPath := filepath.Join(f.dataDir, "state.db")
	trainIntegrationAssertTrainTables(t, dbPath)

	conn := trainIntegrationOpenWritableDB(t, dbPath)
	if _, err := conn.Exec(
		`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
		424242, trainIntegrationLazy, "main", strings.Repeat("c", 40), filepath.Join(f.dir, "clone"), time.Now().UTC(),
	); err != nil {
		t.Fatalf("seed project row: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close seeded project connection: %v", err)
	}

	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Fatalf("gh token invocation count = %d after seeding project, want none before a train GitHub operation", count)
	}
	statusPath := trainIntegrationProjectPath("/api/v1/trains/main/status", trainIntegrationLazy)
	res := f.Request(http.MethodGet, statusPath, nil, nil)
	problem := trainIntegrationRequireProblem(t, res, apperr.AuthError, "GitHub authentication failed")
	const loginPrefix = "GitHub login problem: cannot get GitHub login credentials:"
	if !strings.HasPrefix(problem.Detail, loginPrefix) || !strings.Contains(problem.Detail, "[masked]") {
		t.Errorf("auth problem detail = %q, want prefix %q with masked login detail", problem.Detail, loginPrefix)
	}
	if strings.Contains(string(res.Body), trainIntegrationSecret) {
		t.Errorf("auth problem response leaks the secret: %s", res.Body)
	}
	for name, values := range res.Header {
		for _, value := range values {
			if strings.Contains(value, trainIntegrationSecret) {
				t.Errorf("auth problem header %s leaks the secret", name)
			}
		}
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count == 0 {
		t.Errorf("gh token invocation count = 0, want at least one lazy request for the train GitHub operation")
	}
	if requests := f.GitHub().Requests(); len(requests) != 0 {
		t.Errorf("failed auth still sent %d GitHub requests, want none", len(requests))
	}
	if logs := f.LogText(); strings.Contains(logs, trainIntegrationSecret) {
		t.Errorf("service log leaks the secret: %s", logs)
	}
	if p := f.Process(); p != nil && strings.Contains(p.stderr.String(), trainIntegrationSecret) {
		t.Errorf("service stderr leaks the secret: %s", p.stderr.String())
	}

	if res := f.Request(http.MethodGet, "/health", nil, nil); res.Status != http.StatusOK {
		t.Errorf("GET /health after auth failure answered %d, want 200; body %s", res.Status, res.Body)
	}
}

func trainIntegrationAssertDisabledBaseline(t *testing.T, f *trainFixture, ghMarker string) {
	t.Helper()
	// The lock records the listener address only after the host action finishes
	// writing the fingerprint, so wait for that before reading it.
	f.waitStartupLock(t, f.Process().cmd.Process.Pid)
	trainIntegrationAssertDisabledRuntime(t, f, ghMarker)

	dbPath := filepath.Join(f.dataDir, "state.db")
	if tables := trainIntegrationTrainTables(t, dbPath); len(tables) != 0 {
		t.Errorf("disabled database has train tables %v, want none", tables)
	}
	if rows := trainIntegrationQueryInt(t, f.DB(), "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
		t.Errorf("disabled database has %d train migration rows, want 0", rows)
	}
	stored, err := os.ReadFile(filepath.Join(f.dataDir, "schema.fingerprint"))
	if err != nil {
		t.Fatalf("read disabled schema fingerprint: %v", err)
	}
	if !trainIntegrationFingerprintPattern.Match(stored) {
		t.Errorf("disabled schema fingerprint = %q, want sha256:<64 hex> newline", stored)
	}

	trainIntegrationStopDisabled(t, f)
}

func trainIntegrationAssertDisabledRuntime(t *testing.T, f *trainFixture, ghMarker string) {
	t.Helper()
	cfg, err := host.LoadConfig(f.configPath)
	if err != nil {
		t.Fatalf("LoadConfig(%s): %v", f.configPath, err)
	}
	if cfg.TrainEnabled {
		t.Fatal("TrainEnabled = true, want false for disabled configuration")
	}
	if cfg.Observe.Enabled {
		t.Fatal("Observe.Enabled = true, want false for disabled configuration")
	}

	for _, probe := range []string{"/health", "/ready"} {
		res := f.Request(http.MethodGet, probe, nil, nil)
		if res.Status != http.StatusOK {
			t.Errorf("GET %s answered %d, want 200; body %s", probe, res.Status, res.Body)
		}
	}

	for _, endpoint := range trainIntegrationScopeEndpoints() {
		res := f.Request(endpoint.method, endpoint.path, nil, endpoint.body)
		if res.Status != http.StatusNotFound {
			t.Errorf("%s %s answered %d while train disabled, want 404; body %s",
				endpoint.method, endpoint.path, res.Status, res.Body)
		}
	}
	for _, observePath := range []string{
		"/api/v1/observe/trains",
		"/api/v1/observe/trains/main",
		"/api/v1/observe/trains/main/changes",
		"/api/v1/observe/report",
		"/api/v1/observe/metrics",
	} {
		res := f.Request(http.MethodGet, observePath, nil, nil)
		if res.Status != http.StatusNotFound {
			t.Errorf("GET %s answered %d while observe disabled, want 404; body %s",
				observePath, res.Status, res.Body)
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
		res := f.Request(legacy.method, legacy.path, map[string]string{
			"Content-Type": "application/json",
			"Accept":       "application/json, text/event-stream",
		}, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		if res.Status != http.StatusNotFound {
			t.Errorf("%s %s answered %d while train disabled, want 404; body %s",
				legacy.method, legacy.path, res.Status, res.Body)
		}
	}

	doc := trainIntegrationExpectSuccess(t, f.Request(http.MethodGet, "/openapi.json", nil, nil))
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

	tools := trainIntegrationToolsList(t, f)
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

	eventsRes := trainIntegrationEventsListRaw(t, f)
	var eventsEnvelope struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if unmarshalErr := json.Unmarshal(eventsRes.Body, &eventsEnvelope); unmarshalErr != nil {
		t.Fatalf("decode disabled events/list envelope %s: %v", eventsRes.Body, unmarshalErr)
	}
	if eventsEnvelope.Error != nil {
		if eventsEnvelope.Error.Code != -32601 || !strings.Contains(eventsEnvelope.Error.Message, "events/list") {
			t.Errorf("disabled events/list error = %+v, want method-not-found without event types", eventsEnvelope.Error)
		}
	} else {
		var listed map[string]any
		if unmarshalErr := json.Unmarshal(eventsEnvelope.Result, &listed); unmarshalErr != nil {
			t.Fatalf("decode disabled events/list result %s: %v", eventsEnvelope.Result, unmarshalErr)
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

	if requests := f.GitHub().Requests(); len(requests) != 0 {
		t.Errorf("disabled service made %d GitHub requests, want none", len(requests))
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("disabled service invoked gh %d times, want no token request", count)
	}
}

func trainIntegrationStopDisabled(t *testing.T, f *trainFixture) {
	t.Helper()
	const stopBound = 2 * time.Second
	stoppedAt := time.Now()
	f.Stop()
	if elapsed := time.Since(stoppedAt); elapsed >= stopBound {
		t.Errorf("disabled Stop took %s, want under %s with no train drain wait", elapsed, stopBound)
	}
}

// TestTrainHostDisabledDefaultBaseline checks that explicit train.enabled and
// observe.enabled false leave devflow on the pre-train baseline.
func TestTrainHostDisabledDefaultBaseline(t *testing.T) {
	f := newTrainFixture(t, withTrainRawConfig(trainIntegrationDisabledConfig))
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	f.Start()
	trainIntegrationAssertDisabledBaseline(t, f, ghMarker)
}

// TestTrainHostDefaultEnabledStartup checks that a configuration omitting both
// train and observe sections starts with train and observe enabled, applies
// the train schema and writes the enabled fingerprint without a backup.
func TestTrainHostDefaultEnabledStartup(t *testing.T) {
	f := newTrainFixture(t, withTrainRawConfig(""))
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	cfg, err := host.LoadConfig(f.configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !cfg.TrainEnabled {
		t.Fatal("TrainEnabled = false, want default true")
	}
	if !cfg.Observe.Enabled {
		t.Fatal("Observe.Enabled = false, want default true")
	}

	f.Start()
	// The lock records the listener address only after the host action finishes
	// writing the fingerprint, so wait for that before reading the first-start value.
	f.waitStartupLock(t, f.Process().cmd.Process.Pid)
	dbPath := filepath.Join(f.dataDir, "state.db")
	trainIntegrationAssertTrainTables(t, dbPath)
	db := trainIntegrationOpenReadOnlyDB(t, dbPath)
	if rows := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", train.ModuleName, "0001_train_schema.sql"); rows != 1 {
		t.Errorf("default startup train migration rows = %d, want 1", rows)
	}
	fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
	fingerprint, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read default startup fingerprint: %v", err)
	}
	if !trainIntegrationFingerprintPattern.Match(fingerprint) {
		t.Errorf("default startup fingerprint = %q, want sha256:<64 hex> newline", fingerprint)
	}
	trainIntegrationAssertNoBackups(t, f)
	if res := f.Request(http.MethodGet, "/api/v1/observe/trains/main", nil, nil); res.Status == http.StatusNotFound {
		t.Errorf("GET /api/v1/observe/trains/main answered 404 with observe enabled; body %s", res.Body)
	}
	if requests := f.GitHub().Requests(); len(requests) != 0 {
		t.Errorf("default startup made %d GitHub requests, want none", len(requests))
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("default startup invoked gh %d times, want no token request", count)
	}
	f.Stop()

	result := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, result, "repeat default migrate")
	afterRepeat, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read fingerprint after repeat migrate: %v", err)
	}
	if !bytes.Equal(afterRepeat, fingerprint) {
		t.Errorf("repeat default migrate changed fingerprint = %q, want %q", afterRepeat, fingerprint)
	}
	trainIntegrationAssertNoBackups(t, f)
}

// TestTrainHostExistingBaselineDefaultStart checks that first default start on
// an existing baseline database takes exactly one safety backup, applies train
// migrations and updates the fingerprint, and repeated start creates no more
// backups.
func TestTrainHostExistingBaselineDefaultStart(t *testing.T) {
	f := newTrainFixture(t, withTrainRawConfig(trainIntegrationDisabledConfig))
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	result := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, result, "baseline migrate")
	dbPath := filepath.Join(f.dataDir, "state.db")
	fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
	baselineFingerprint, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read baseline fingerprint: %v", err)
	}
	if tables := trainIntegrationTrainTables(t, dbPath); len(tables) != 0 {
		t.Errorf("baseline migrate created train tables %v, want none", tables)
	}
	trainIntegrationAssertNoBackups(t, f)

	configBytes, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	wi445WriteFile(t, f.configPath, wi445HostConfig(t, string(configBytes)))
	cfg, err := host.LoadConfig(f.configPath)
	if err != nil {
		t.Fatalf("LoadConfig default: %v", err)
	}
	if !cfg.TrainEnabled || !cfg.Observe.Enabled {
		t.Fatalf("default LoadConfig TrainEnabled/Observe.Enabled = %v/%v, want true/true", cfg.TrainEnabled, cfg.Observe.Enabled)
	}

	f.Start()
	// The lock records the listener address only after the host action finishes
	// writing the fingerprint, so wait for that before reading the first-start value.
	f.waitStartupLock(t, f.Process().cmd.Process.Pid)
	trainIntegrationAssertTrainTables(t, dbPath)
	db := trainIntegrationOpenReadOnlyDB(t, dbPath)
	if rows := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 3 {
		t.Errorf("default start train migration rows = %d, want 3", rows)
	}
	enabledFingerprint, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read enabled fingerprint: %v", err)
	}
	if bytes.Equal(enabledFingerprint, baselineFingerprint) {
		t.Errorf("enabled fingerprint = %q, want different from baseline %q", enabledFingerprint, baselineFingerprint)
	}
	if !trainIntegrationFingerprintPattern.Match(enabledFingerprint) {
		t.Errorf("enabled fingerprint = %q, want sha256:<64 hex> newline", enabledFingerprint)
	}
	backups := wi445BackupNames(t, filepath.Join(f.dataDir, "backups"))
	if len(backups) != 1 {
		t.Fatalf("backups after first default start = %v, want one safety backup", backups)
	}
	backupPath := filepath.Join(f.dataDir, "backups", backups[0])
	if tables := trainIntegrationTrainTables(t, backupPath); len(tables) != 0 {
		t.Errorf("safety backup contains train tables %v, want baseline only", tables)
	}
	backupDB := trainIntegrationOpenReadOnlyDB(t, backupPath)
	if rows := trainIntegrationQueryInt(t, backupDB, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
		t.Errorf("safety backup has %d train migration rows, want none", rows)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("default start invoked gh %d times, want none", count)
	}
	f.Stop()

	f.Restart()
	afterRestart, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read fingerprint after restart: %v", err)
	}
	if !bytes.Equal(afterRestart, enabledFingerprint) {
		t.Errorf("fingerprint after restart = %q, want %q", afterRestart, enabledFingerprint)
	}
	if backups = wi445BackupNames(t, filepath.Join(f.dataDir, "backups")); len(backups) != 1 {
		t.Errorf("backups after repeated default start = %v, want the single safety backup", backups)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("repeated default start invoked gh %d times, want none", count)
	}
	f.Stop()
}

// TestTrainHostDisabledWithOverrides checks that explicit train.enabled: false
// with valid overrides behaves like the baseline while LoadConfig still
// validates those overrides.
func TestTrainHostDisabledWithOverrides(t *testing.T) {
	f := newTrainFixture(t, withTrainRawConfig(trainIntegrationDisabledOverridesConfig))
	cfg, err := host.LoadConfig(f.configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.TrainEnabled {
		t.Fatal("TrainEnabled = true, want false for explicit train.enabled: false")
	}
	beta, err := cfg.EffectiveTrainConfig(external.Project{Name: trainIntegrationBeta, Target: "main"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(beta) while disabled: %v", err)
	}
	if beta.MaxTargets != 3 || beta.PollInterval != 30*time.Second ||
		!slices.Equal(beta.AllowedTargets, []string{"main", "develop"}) {
		t.Errorf("disabled beta EffectiveTrainConfig = %+v, want stored override", beta)
	}
	other, err := cfg.EffectiveTrainConfig(external.Project{Name: "acme/other", Target: "main"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(other) while disabled: %v", err)
	}
	if other.MaxTargets != 7 || other.PollInterval != 30*time.Second ||
		!slices.Equal(other.AllowedTargets, []string{"main"}) {
		t.Errorf("disabled other EffectiveTrainConfig = %+v, want global overrides", other)
	}

	_, ghMarker := trainIntegrationInstallFailingGH(t)
	f.Start()
	trainIntegrationAssertDisabledBaseline(t, f, ghMarker)

	configBytes, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	base := wi445HostConfig(t, string(configBytes))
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
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			wi445WriteFile(t, configPath, base+tc.block)
			_, loadErr := host.LoadConfig(configPath)
			if loadErr == nil {
				t.Fatal("LoadConfig accepted invalid train override while disabled")
			}
			for _, want := range tc.wants {
				if !strings.Contains(loadErr.Error(), want) {
					t.Errorf("LoadConfig error %q does not contain %q", loadErr.Error(), want)
				}
			}
		})
	}
}

// TestTrainHostDisabledMigrateAndFingerprint checks disabled migrate creates
// only baseline tables and fingerprint, explicit false with overrides yields
// the same fingerprint, and enabling train against an existing baseline
// database changes the fingerprint and takes a safety backup before applying
// train migrations.
func TestTrainHostDisabledMigrateAndFingerprint(t *testing.T) {
	var disabledFingerprint []byte
	t.Run("disabled baseline enables train later", func(t *testing.T) {
		f := newTrainFixture(t, withTrainRawConfig(trainIntegrationDisabledConfig))
		_, ghMarker := trainIntegrationInstallFailingGH(t)
		result := f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, result, "disabled migrate")
		cfg, err := host.LoadConfig(f.configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.TrainEnabled || cfg.Observe.Enabled {
			t.Fatalf("TrainEnabled/Observe.Enabled = %v/%v, want false/false for explicit disable", cfg.TrainEnabled, cfg.Observe.Enabled)
		}
		dbPath := filepath.Join(f.dataDir, "state.db")
		fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
		disabledFingerprint, err = os.ReadFile(fingerprintPath)
		if err != nil {
			t.Fatalf("read disabled fingerprint: %v", err)
		}
		if !trainIntegrationFingerprintPattern.Match(disabledFingerprint) {
			t.Errorf("disabled fingerprint = %q, want sha256:<64 hex> newline", disabledFingerprint)
		}
		wi445AssertMode(t, fingerprintPath, 0o600)
		if tables := trainIntegrationTrainTables(t, dbPath); len(tables) != 0 {
			t.Errorf("disabled migrate created train tables %v, want none", tables)
		}
		db := trainIntegrationOpenReadOnlyDB(t, dbPath)
		if rows := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
			t.Errorf("disabled migrate recorded %d train migrations, want 0", rows)
		}
		trainIntegrationAssertNoBackups(t, f)
		if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
			t.Errorf("disabled migrate invoked gh %d times, want none", count)
		}

		configBytes, err := os.ReadFile(f.configPath)
		if err != nil {
			t.Fatalf("read config: %v", err)
		}
		wi445WriteFile(t, f.configPath, wi445HostConfig(t, string(configBytes))+"train:\n  enabled: true\nobserve:\n  enabled: false\n")
		result = f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, result, "enabled migrate over baseline")
		trainIntegrationAssertTrainTables(t, dbPath)
		db = trainIntegrationOpenReadOnlyDB(t, dbPath)
		if rows := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows == 0 {
			t.Error("enabled migrate over baseline recorded no train migrations")
		}
		enabledFingerprint, err := os.ReadFile(fingerprintPath)
		if err != nil {
			t.Fatalf("read enabled fingerprint: %v", err)
		}
		if bytes.Equal(enabledFingerprint, disabledFingerprint) {
			t.Errorf("enabled fingerprint = %q, want different from disabled %q", enabledFingerprint, disabledFingerprint)
		}
		wi445AssertMode(t, fingerprintPath, 0o600)
		backups := wi445BackupNames(t, filepath.Join(f.dataDir, "backups"))
		if len(backups) != 1 {
			t.Fatalf("backups after enabling train = %v, want one safety backup", backups)
		}
		backupPath := filepath.Join(f.dataDir, "backups", backups[0])
		if tables := trainIntegrationTrainTables(t, backupPath); len(tables) != 0 {
			t.Errorf("safety backup contains train tables %v, want baseline tables only", tables)
		}
		backupDB := trainIntegrationOpenReadOnlyDB(t, backupPath)
		if rows := trainIntegrationQueryInt(t, backupDB, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
			t.Errorf("safety backup has %d train migration rows, want baseline only", rows)
		}
		if got := trainIntegrationQueryInt(t, backupDB, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'projects'"); got != 1 {
			t.Errorf("safety backup projects table count = %d, want baseline schema", got)
		}
		if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
			t.Errorf("enabled migrate over baseline invoked gh %d times, want none", count)
		}

		result = f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, result, "repeat enabled migrate")
		backups = wi445BackupNames(t, filepath.Join(f.dataDir, "backups"))
		if len(backups) != 1 {
			t.Errorf("repeat enabled migrate backups = %v, want the single baseline backup", backups)
		}
		afterRepeat, err := os.ReadFile(fingerprintPath)
		if err != nil {
			t.Fatalf("read fingerprint after repeat migrate: %v", err)
		}
		if !bytes.Equal(afterRepeat, enabledFingerprint) {
			t.Errorf("fingerprint after repeat migrate = %q, want %q", afterRepeat, enabledFingerprint)
		}
	})
	t.Run("explicit disabled overrides share baseline fingerprint", func(t *testing.T) {
		if len(disabledFingerprint) == 0 {
			t.Fatal("disabled baseline fingerprint was not captured")
		}
		overrides := newTrainFixture(t, withTrainRawConfig(trainIntegrationDisabledOverridesConfig))
		_, ghMarker := trainIntegrationInstallFailingGH(t)
		result := overrides.run(t, "migrate", "--config", overrides.configPath)
		wi445AssertMigrateSuccess(t, result, "disabled-with-overrides migrate")
		dbPath := filepath.Join(overrides.dataDir, "state.db")
		fingerprintPath := filepath.Join(overrides.dataDir, "schema.fingerprint")
		fingerprint, err := os.ReadFile(fingerprintPath)
		if err != nil {
			t.Fatalf("read overrides fingerprint: %v", err)
		}
		if !bytes.Equal(fingerprint, disabledFingerprint) {
			t.Errorf("disabled-with-overrides fingerprint = %q, want baseline %q", fingerprint, disabledFingerprint)
		}
		wi445AssertMode(t, fingerprintPath, 0o600)
		if tables := trainIntegrationTrainTables(t, dbPath); len(tables) != 0 {
			t.Errorf("disabled-with-overrides migrate created train tables %v, want none", tables)
		}
		db := trainIntegrationOpenReadOnlyDB(t, dbPath)
		if rows := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 0 {
			t.Errorf("disabled-with-overrides migrate recorded %d train migrations, want 0", rows)
		}
		trainIntegrationAssertNoBackups(t, overrides)
		if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
			t.Errorf("disabled-with-overrides migrate invoked gh %d times, want none", count)
		}
		result = overrides.run(t, "migrate", "--config", overrides.configPath)
		wi445AssertMigrateSuccess(t, result, "repeat disabled-with-overrides migrate")
		trainIntegrationAssertNoBackups(t, overrides)
		if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
			t.Errorf("repeat disabled-with-overrides migrate invoked gh %d times, want none", count)
		}
	})
}

// TestTrainHostEnabledThenDisabledDormantSchema checks that disabling train
// after its migrations were recorded succeeds with dormant train schema:
// runtime train and observe surfaces stay unassembled, tables and rows are
// retained, fingerprint and backup state do not churn, and re-enabling train
// works without another backup.
func TestTrainHostEnabledThenDisabledDormantSchema(t *testing.T) {
	f := newTrainFixture(t)
	result := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, result, "enabled migrate")
	dbPath := filepath.Join(f.dataDir, "state.db")
	fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
	trainIntegrationAssertTrainTables(t, dbPath)
	db := trainIntegrationOpenReadOnlyDB(t, dbPath)
	if rows := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 3 {
		t.Fatalf("enabled migrate train migration rows = %d, want 3", rows)
	}
	beforeFingerprint, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read fingerprint before disabling: %v", err)
	}
	if !trainIntegrationFingerprintPattern.Match(beforeFingerprint) {
		t.Errorf("enabled fingerprint = %q, want sha256:<64 hex> newline", beforeFingerprint)
	}
	writable := trainIntegrationOpenWritableDB(t, dbPath)
	if _, execErr := writable.Exec(
		`INSERT INTO train_targets (repo, target, updated) VALUES (?, ?, ?)`,
		trainIntegrationAlpha, "main", "2026-01-01T00:00:00Z",
	); execErr != nil {
		t.Fatalf("insert train_targets marker: %v", execErr)
	}
	if closeErr := writable.Close(); closeErr != nil {
		t.Fatalf("close writable database: %v", closeErr)
	}
	trainIntegrationAssertNoBackups(t, f)
	configBytes, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	disabledConfig := wi445HostConfig(t, string(configBytes)) + trainIntegrationDisabledConfig
	wi445WriteFile(t, f.configPath, disabledConfig)
	cfg, err := host.LoadConfig(f.configPath)
	if err != nil {
		t.Fatalf("LoadConfig disabled: %v", err)
	}
	if cfg.TrainEnabled || cfg.Observe.Enabled {
		t.Fatalf("TrainEnabled/Observe.Enabled = %v/%v, want false/false after disabling train", cfg.TrainEnabled, cfg.Observe.Enabled)
	}

	assertRetained := func(what string) {
		t.Helper()
		trainIntegrationAssertTrainTables(t, dbPath)
		conn := trainIntegrationOpenReadOnlyDB(t, dbPath)
		if rows := trainIntegrationQueryInt(t, conn, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 3 {
			t.Errorf("%s train migration rows = %d, want retained 3", what, rows)
		}
		if rows := trainIntegrationQueryInt(t, conn,
			"SELECT count(*) FROM train_targets WHERE repo = ? AND target = ?", trainIntegrationAlpha, "main",
		); rows != 1 {
			t.Errorf("%s train_targets marker rows = %d, want retained 1", what, rows)
		}
		after, readErr := os.ReadFile(fingerprintPath)
		if readErr != nil {
			t.Fatalf("%s: read fingerprint: %v", what, readErr)
		}
		if !bytes.Equal(after, beforeFingerprint) {
			t.Errorf("%s fingerprint = %q, want unchanged %q", what, after, beforeFingerprint)
		}
		trainIntegrationAssertNoBackups(t, f)
	}

	result = f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, result, "dormant disabled migrate")
	assertRetained("dormant disabled migrate")
	result = f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, result, "repeat dormant disabled migrate")
	assertRetained("repeat dormant disabled migrate")

	_, ghMarker := trainIntegrationInstallFailingGH(t)
	f.Start()
	trainIntegrationAssertDisabledRuntime(t, f, ghMarker)
	assertRetained("dormant disabled serve")
	trainIntegrationStopDisabled(t, f)

	wi445WriteFile(t, f.configPath, string(configBytes))
	reenabled, err := host.LoadConfig(f.configPath)
	if err != nil {
		t.Fatalf("LoadConfig re-enabled: %v", err)
	}
	if !reenabled.TrainEnabled || !reenabled.Observe.Enabled {
		t.Fatalf("re-enabled TrainEnabled/Observe.Enabled = %v/%v, want true/true", reenabled.TrainEnabled, reenabled.Observe.Enabled)
	}
	result = f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, result, "re-enabled migrate")
	assertRetained("re-enabled migrate")

	f.Restart()
	doc := trainIntegrationExpectSuccess(t, f.Request(http.MethodGet, "/openapi.json", nil, nil))
	operations := trainIntegrationOpenAPIOperations(t, doc)
	if _, ok := operations["train.status"]; !ok {
		t.Error("re-enabled OpenAPI is missing train.status")
	}
	if res := f.Request(http.MethodGet, "/api/v1/observe/trains/main", nil, nil); res.Status == http.StatusNotFound {
		t.Errorf("GET /api/v1/observe/trains/main answered 404 after re-enabling; body %s", res.Body)
	}
	assertRetained("re-enabled serve")
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("re-enabled serve invoked gh %d times, want none", count)
	}
	f.Stop()
}

// TestTrainHostObserveRequiresTrainConfigError checks that explicit or default
// observe enabled with train disabled is rejected as a configuration error
// before durable state is created.
func TestTrainHostObserveRequiresTrainConfigError(t *testing.T) {
	f := newTrainFixture(t)
	configBytes, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	base := wi445HostConfig(t, string(configBytes))
	for _, tc := range []struct {
		name  string
		block string
	}{
		{name: "explicit observe enabled with train disabled", block: "train:\n  enabled: false\nobserve:\n  enabled: true\n"},
		{name: "default observe enabled with train disabled", block: "train:\n  enabled: false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := base + tc.block
			wi445WriteFile(t, f.configPath, content)
			_, loadErr := host.LoadConfig(f.configPath)
			if loadErr == nil {
				t.Fatal("LoadConfig accepted observe enabled with train disabled")
			}
			res := f.run(t, "serve", "--config", f.configPath)
			if res.Code != 2 || res.Signal != 0 {
				t.Fatalf("devflow serve exited %s, want exit code 2; stderr:\n%s", exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
			}
			if res.Stdout != "" {
				t.Errorf("devflow serve stdout = %q, want empty", res.Stdout)
			}
			for _, want := range []string{
				"observe.enabled",
				"requires train.enabled=true",
				"set observe.enabled: false when disabling train",
			} {
				if !strings.Contains(res.Stderr, want) {
					t.Errorf("stderr %q does not contain %q", res.Stderr, want)
				}
			}
			wi445AssertNoDurableState(t, f.dataDir)
		})
	}
	if requests := f.GitHub().Requests(); len(requests) != 0 {
		t.Errorf("FakeGitHub requests after rejected configs = %+v, want none", requests)
	}
}
