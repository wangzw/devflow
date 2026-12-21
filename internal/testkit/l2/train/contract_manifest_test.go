package train

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	speedevents "github.com/vislake/speed/pkg/mcp/events"

	"github.com/wangzw/devflow/internal/testkit"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

const trainContractManifestProjectDescription = "Project full name owner/repo; omitted uses the current session's default project; HTTP calls without a session and train.event subscriptions must provide it."

var trainContractManifestExpectedOperations = []struct {
	id           string
	method       string
	path         string
	statuses     []string
	successMedia string
}{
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

var trainContractManifestExpectedSchemas = []string{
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

var trainContractManifestExpectedTools = []string{
	"train.accept", "train.cancel", "train.config", "train.events",
	"train.pause", "train.report", "train.resume", "train.retry",
	"train.status", "train.submit", "train.sync",
}

var trainContractManifestBodyTools = []string{
	"train.accept", "train.cancel", "train.pause", "train.resume",
	"train.retry", "train.submit",
}

var trainContractManifestExpectedDisplays = []string{
	"mcp__devflow__train_accept", "mcp__devflow__train_cancel",
	"mcp__devflow__train_config", "mcp__devflow__train_events",
	"mcp__devflow__train_pause", "mcp__devflow__train_report",
	"mcp__devflow__train_resume", "mcp__devflow__train_retry",
	"mcp__devflow__train_status", "mcp__devflow__train_submit",
	"mcp__devflow__train_sync",
}

var trainContractManifestEventTypes = []string{
	"segment_accepted", "segment_retry_requested", "run_started",
	"run_finished", "segment_failed", "segment_passed",
	"segment_voided", "segment_landed", "target_breakage_opened",
	"target_breakage_closed", "target_paused", "target_resumed",
	"target_changed_externally", "target_missing",
}

const trainContractManifestEventInputSchema = `{
  "type": "object",
  "properties": {
    "project": {
      "type": "string",
      "minLength": 1,
      "pattern": "^(?:[A-Za-z0-9._-]{3,}|[A-Za-z0-9_-]|[A-Za-z0-9._-][A-Za-z0-9_-]|[A-Za-z0-9_-][A-Za-z0-9._-])/(?:[A-Za-z0-9._-]{3,}|[A-Za-z0-9_-]|[A-Za-z0-9._-][A-Za-z0-9_-]|[A-Za-z0-9_-][A-Za-z0-9._-])$",
      "description": "Project full name owner/repo; a subscription must provide it explicitly."
    },
    "target": {
      "type": "string",
      "minLength": 1,
      "description": "Target branch name; a slash is written as ~ in the path."
    },
    "segment_id": {
      "type": "integer",
      "minimum": 1,
      "description": "Only events whose own segment_id equals this value; target-level events are excluded."
    },
    "types": {
      "type": "array",
      "minItems": 1,
      "uniqueItems": true,
      "items": {
        "type": "string",
        "enum": [
          "segment_accepted", "segment_retry_requested", "run_started",
          "run_finished", "segment_failed", "segment_passed",
          "segment_voided", "segment_landed", "target_breakage_opened",
          "target_breakage_closed", "target_paused", "target_resumed",
          "target_changed_externally", "target_missing"
        ]
      },
      "description": "Only these event types; absent means every type."
    }
  },
  "required": ["project", "target"],
  "additionalProperties": false
}`

type trainContractManifestToolEntry struct {
	Name         string          `json:"name"`
	Title        string          `json:"title"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
}

type trainContractManifestToolFile struct {
	Tools []trainContractManifestToolEntry `json:"tools"`
}

func trainContractManifestRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("train contract manifest: reading working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("train contract manifest: no go.mod found above %s", dir)
		}
		dir = parent
	}
}

func trainContractManifestObject(t testing.TB, value any, label string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("train contract manifest: %s = %T, want object", label, value)
	}
	return object
}

func trainContractManifestStrings(t testing.TB, raw any, label string) []string {
	t.Helper()
	if raw == nil {
		return nil
	}
	values, ok := raw.([]any)
	if !ok {
		t.Fatalf("train contract manifest: %s = %T, want array", label, raw)
	}
	out := make([]string, 0, len(values))
	for index, value := range values {
		text, ok := value.(string)
		if !ok {
			t.Fatalf("train contract manifest: %s[%d] = %T, want string", label, index, value)
		}
		out = append(out, text)
	}
	return out
}

func trainContractManifestJSON(t testing.TB, value any, label string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("train contract manifest: encoding %s: %v", label, err)
	}
	return trainL2CanonicalJSON(t, raw, label)
}

func trainContractManifestAssertNoLegacyNames(t testing.TB, raw []byte, label string) {
	t.Helper()
	text := string(raw)
	for _, forbidden := range []string{
		"merge-train",
		"merge_" + "train_",
		"X-Observe-Schema",
		"X-Observe-Cursor",
		"application/vnd.merge-train.observe+json",
		"merge-train.observe.",
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("train contract manifest: %s contains legacy name %q", label, forbidden)
		}
	}
}

func trainContractManifestOperations(t testing.TB, document map[string]any) map[string]map[string]any {
	t.Helper()
	paths := trainContractManifestObject(t, document["paths"], "openapi paths")
	byID := map[string]map[string]any{}
	for path, rawItem := range paths {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		for method, rawOperation := range item {
			operation, ok := rawOperation.(map[string]any)
			if !ok {
				continue
			}
			id, _ := operation["operationId"].(string)
			if id == "" {
				continue
			}
			if _, duplicate := byID[id]; duplicate {
				t.Errorf("train contract manifest: OpenAPI operationId %q appears more than once", id)
			}
			copied := make(map[string]any, len(operation)+2)
			for key, value := range operation {
				copied[key] = value
			}
			copied["x-test-path"] = path
			copied["x-test-method"] = method
			byID[id] = copied
		}
	}
	return byID
}

func trainContractManifestSortedResponseStatuses(t testing.TB, responses map[string]any) []string {
	t.Helper()
	statuses := make([]string, 0, len(responses))
	for status := range responses {
		statuses = append(statuses, status)
	}
	slices.Sort(statuses)
	return statuses
}

func trainContractManifestMediaTypes(response map[string]any) []string {
	content, ok := response["content"].(map[string]any)
	if !ok {
		return nil
	}
	mediaTypes := make([]string, 0, len(content))
	for media := range content {
		mediaTypes = append(mediaTypes, media)
	}
	slices.Sort(mediaTypes)
	return mediaTypes
}

func trainContractManifestQueryProject(operation map[string]any) (description string, schema map[string]any, found, required bool) {
	rawParameters, _ := operation["parameters"].([]any)
	for _, rawParameter := range rawParameters {
		parameter, ok := rawParameter.(map[string]any)
		if !ok {
			continue
		}
		if parameter["in"] != "query" || parameter["name"] != "project" {
			continue
		}
		description, _ = parameter["description"].(string)
		schema, _ = parameter["schema"].(map[string]any)
		required, _ = parameter["required"].(bool)
		return description, schema, true, required
	}
	return "", nil, false, false
}

func trainContractManifestFragmentPaths(t testing.TB, fragment map[string]any, mergedPaths map[string]any) {
	t.Helper()
	fragmentPaths := trainContractManifestObject(t, fragment["paths"], "train fragment paths")
	for path, rawItem := range fragmentPaths {
		absolute := "/api/v1" + path
		mergedItem, ok := mergedPaths[absolute].(map[string]any)
		if !ok {
			t.Errorf("train contract manifest: /openapi.json lacks train path %s", absolute)
			continue
		}
		item := trainContractManifestObject(t, rawItem, absolute+" fragment path item")
		for method, rawFragmentOperation := range item {
			fragmentOperation := trainContractManifestObject(t, rawFragmentOperation, absolute+" "+method+" fragment operation")
			mergedRaw, ok := mergedItem[method]
			if !ok {
				t.Errorf("train contract manifest: /openapi.json path %s lacks method %s", absolute, method)
				continue
			}
			mergedOperation := trainContractManifestObject(t, mergedRaw, absolute+" "+method+" merged operation")
			fragmentID, _ := fragmentOperation["operationId"].(string)
			if mergedID, _ := mergedOperation["operationId"].(string); mergedID != fragmentID {
				t.Errorf("train contract manifest: %s %s operationId = %q, want %q", method, absolute, mergedID, fragmentID)
			}
			comparable := make(map[string]any, len(mergedOperation))
			for key, value := range mergedOperation {
				switch key {
				case "x-endpoint", "tags":
					continue
				}
				comparable[key] = value
			}
			got := trainContractManifestJSON(t, comparable, absolute+" merged operation")
			want := trainContractManifestJSON(t, fragmentOperation, absolute+" fragment operation")
			if got != want {
				t.Errorf("train contract manifest: %s %s merged operation = %s, fragment = %s", method, absolute, got, want)
			}
		}
	}
}

func trainContractManifestFragmentSchemas(t testing.TB, fragment map[string]any, mergedSchemas map[string]any) {
	t.Helper()
	fragmentComponents := trainContractManifestObject(t, fragment["components"], "train fragment components")
	fragmentSchemas := trainContractManifestObject(t, fragmentComponents["schemas"], "train fragment schemas")
	for name, rawSchema := range fragmentSchemas {
		mergedSchema, ok := mergedSchemas[name]
		if !ok {
			t.Errorf("train contract manifest: /openapi.json lacks train schema %q", name)
			continue
		}
		got := trainContractManifestJSON(t, mergedSchema, name+" merged schema")
		want := trainContractManifestJSON(t, rawSchema, name+" fragment schema")
		if got != want {
			t.Errorf("train contract manifest: component schema %q = %s, fragment = %s", name, got, want)
		}
	}
}

func trainContractManifestMCPInitializeServerName(t testing.TB, f *trainL2Fixture) string {
	t.Helper()
	response := f.HTTP.MustDo(t, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "train-contract-manifest", "version": "1"},
		},
	}, trainL2WithoutProject(),
		trainL2WithHeader("Accept", "application/json, text/event-stream"),
		trainL2WithHeader("MCP-Protocol-Version", "2025-11-25"),
	)
	response.RequireOK(t)
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("train contract manifest: initialize Content-Type = %q, want application/json", contentType)
	}
	document := response.JSON(t)
	result := trainContractManifestObject(t, document["result"], "initialize result")
	serverInfo := trainContractManifestObject(t, result["serverInfo"], "initialize result serverInfo")
	name, _ := serverInfo["name"].(string)
	return name
}

// TestContractManifestOpenAPI checks the merged /openapi.json against the
// committed train fragment, the fixed train paths, statuses, media types and
// component schemas, and the devflow MCP export extension.
func TestContractManifestOpenAPI(t *testing.T) {
	f := startTrainFixture(t)
	response := f.HTTP.MustDo(t, http.MethodGet, "/openapi.json", nil, trainL2WithoutProject())
	response.RequireOK(t)
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Errorf("train contract manifest: /openapi.json Content-Type = %q, want application/json", contentType)
	}
	trainContractManifestAssertNoLegacyNames(t, response.Body, "/openapi.json")

	document := response.JSON(t)
	if document["openapi"] != "3.1.0" {
		t.Errorf("train contract manifest: /openapi.json openapi = %v, want 3.1.0", document["openapi"])
	}
	info := trainContractManifestObject(t, document["info"], "openapi info")
	if info["title"] != "devflow" || info["version"] != "v1" {
		t.Errorf("train contract manifest: /openapi.json info = %v, want title devflow version v1", info)
	}

	fragments, ok := document["x-fragments"].([]any)
	if !ok {
		t.Fatalf("train contract manifest: /openapi.json x-fragments = %T, want array", document["x-fragments"])
	}
	trainFragmentEndpoint := ""
	for _, rawFragment := range fragments {
		fragment, _ := rawFragment.(map[string]any)
		if fragment["module"] == "train" {
			trainFragmentEndpoint, _ = fragment["endpoint"].(string)
		}
	}
	if trainFragmentEndpoint != "api" {
		t.Errorf("train contract manifest: /openapi.json x-fragments train endpoint = %q, want api", trainFragmentEndpoint)
	}

	root := trainContractManifestRoot(t)
	fragmentBytes, err := os.ReadFile(filepath.Join(root, "internal", "train", "openapi", "train.json"))
	if err != nil {
		t.Fatalf("train contract manifest: reading train.json: %v", err)
	}
	fragment := trainL2DecodeMap(t, fragmentBytes, "train fragment")
	mergedPaths := trainContractManifestObject(t, document["paths"], "openapi paths")
	mergedComponents := trainContractManifestObject(t, document["components"], "openapi components")
	mergedSchemas := trainContractManifestObject(t, mergedComponents["schemas"], "openapi components.schemas")
	trainContractManifestFragmentPaths(t, fragment, mergedPaths)
	trainContractManifestFragmentSchemas(t, fragment, mergedSchemas)

	operations := trainContractManifestOperations(t, document)
	seenTrain := 0
	for id := range operations {
		if strings.HasPrefix(id, "train.") {
			seenTrain++
		}
	}
	if seenTrain != len(trainContractManifestExpectedOperations) {
		t.Errorf("train contract manifest: merged OpenAPI has %d train operations, want %d", seenTrain, len(trainContractManifestExpectedOperations))
	}
	expectedTrainPaths := make(map[string]struct{}, len(trainContractManifestExpectedOperations))
	for _, expected := range trainContractManifestExpectedOperations {
		expectedTrainPaths[expected.path] = struct{}{}
		operation, ok := operations[expected.id]
		if !ok {
			t.Errorf("train contract manifest: merged OpenAPI is missing %s (%s %s)", expected.id, expected.method, expected.path)
			continue
		}
		if got := operation["x-test-path"]; got != expected.path {
			t.Errorf("train contract manifest: %s path = %v, want %s", expected.id, got, expected.path)
		}
		if got := operation["x-test-method"]; got != strings.ToLower(expected.method) {
			t.Errorf("train contract manifest: %s method = %v, want %s", expected.id, got, strings.ToLower(expected.method))
		}
		description, schema, found, required := trainContractManifestQueryProject(operation)
		if !found {
			t.Errorf("train contract manifest: %s has no project query parameter", expected.id)
		} else {
			if description != trainContractManifestProjectDescription {
				t.Errorf("train contract manifest: %s project query description = %q, want %q", expected.id, description, trainContractManifestProjectDescription)
			}
			if schema == nil || schema["type"] != "string" {
				t.Errorf("train contract manifest: %s project query schema = %v, want type string", expected.id, schema)
			}
			if required {
				t.Errorf("train contract manifest: %s project query is required, want optional", expected.id)
			}
		}

		responses := trainContractManifestObject(t, operation["responses"], expected.id+" responses")
		gotStatuses := trainContractManifestSortedResponseStatuses(t, responses)
		wantStatuses := slices.Clone(expected.statuses)
		slices.Sort(wantStatuses)
		if !slices.Equal(gotStatuses, wantStatuses) {
			t.Errorf("train contract manifest: %s response statuses = %v, want %v", expected.id, gotStatuses, wantStatuses)
		}
		for status, rawResponse := range responses {
			responseObject, isObject := rawResponse.(map[string]any)
			if !isObject {
				t.Errorf("train contract manifest: %s response %s is not an object", expected.id, status)
				continue
			}
			wantMedia := "application/problem+json"
			if status == "200" {
				wantMedia = expected.successMedia
			}
			gotMedia := trainContractManifestMediaTypes(responseObject)
			if !slices.Equal(gotMedia, []string{wantMedia}) {
				t.Errorf("train contract manifest: %s response %s media types = %v, want [%s]", expected.id, status, gotMedia, wantMedia)
			}
		}

		if rawRequest, hasRequest := operation["requestBody"]; hasRequest && rawRequest != nil {
			request, isRequestObject := rawRequest.(map[string]any)
			if !isRequestObject {
				t.Errorf("train contract manifest: %s requestBody is not an object", expected.id)
			} else {
				content, _ := request["content"].(map[string]any)
				media, _ := content["application/json"].(map[string]any)
				bodySchema, _ := media["schema"].(map[string]any)
				properties, _ := bodySchema["properties"].(map[string]any)
				if _, hasProject := properties["project"]; hasProject {
					t.Errorf("train contract manifest: %s request body schema declares project, want only the query parameter", expected.id)
				}
				if additional, valid := bodySchema["additionalProperties"].(bool); !valid || additional {
					t.Errorf("train contract manifest: %s request body schema additionalProperties = %v, want false", expected.id, bodySchema["additionalProperties"])
				}
			}
		}

		if expected.id == "train.watch" {
			if _, hasExtension := operation["x-speed-mcp"]; hasExtension {
				t.Errorf("train contract manifest: train.watch carries x-speed-mcp, want no MCP export")
			}
			continue
		}
		extension, hasExtension := operation["x-speed-mcp"].(map[string]any)
		if !hasExtension {
			t.Errorf("train contract manifest: %s lacks x-speed-mcp extension", expected.id)
			continue
		}
		servers := trainContractManifestStrings(t, extension["servers"], expected.id+" x-speed-mcp.servers")
		if !slices.Equal(servers, []string{"devflow"}) {
			t.Errorf("train contract manifest: %s x-speed-mcp.servers = %v, want [devflow]", expected.id, servers)
		}
	}
	for path := range mergedPaths {
		if strings.HasPrefix(path, "/api/v1/trains/") {
			if _, expected := expectedTrainPaths[path]; !expected {
				t.Errorf("train contract manifest: merged OpenAPI declares unexpected train path %s", path)
			}
		}
	}

	for _, name := range trainContractManifestExpectedSchemas {
		if _, ok := mergedSchemas[name]; !ok {
			t.Errorf("train contract manifest: merged OpenAPI components.schemas is missing train schema %q", name)
		}
	}
	for _, legacy := range []string{"/mcp/train", "/api/v1/status", "/api/v1/config", "/api/v1/submit", "/api/v1/segments/1/cancel"} {
		if _, ok := mergedPaths[legacy]; ok {
			t.Errorf("train contract manifest: merged OpenAPI declares legacy path %s", legacy)
		}
	}
	for path := range mergedPaths {
		if strings.HasPrefix(path, "/api/v1/segments/") {
			t.Errorf("train contract manifest: merged OpenAPI declares legacy segment path %s", path)
		}
	}
}

// TestContractManifestToolsList checks tools/list against the committed train
// MCP manifest, the project input rules, display names and the devflow server.
func TestContractManifestToolsList(t *testing.T) {
	f := startTrainFixture(t)
	if serverName := trainContractManifestMCPInitializeServerName(t, f); serverName != "devflow" {
		t.Errorf("train contract manifest: MCP serverInfo.name = %q, want devflow", serverName)
	}

	tools, err := f.Session.Tools()
	if err != nil {
		t.Fatalf("train contract manifest: listing MCP tools: %v", err)
	}
	listed := make(map[string]testkit.Tool, len(tools))
	for _, tool := range tools {
		if _, duplicate := listed[tool.Name]; duplicate {
			t.Errorf("train contract manifest: tools/list repeats tool %q", tool.Name)
		}
		listed[tool.Name] = tool
		if strings.HasPrefix(tool.Name, "mcp__") {
			t.Errorf("train contract manifest: tools/list exposes prefixed tool name %q", tool.Name)
		}
	}
	toolsDump, err := json.Marshal(tools)
	if err != nil {
		t.Fatalf("train contract manifest: encoding tools/list: %v", err)
	}
	trainContractManifestAssertNoLegacyNames(t, toolsDump, "tools/list")
	if _, ok := listed["train.watch"]; ok {
		t.Errorf("train contract manifest: tools/list exposes train.watch, want SSE watch only")
	}

	var gotTrain []string
	for name := range listed {
		if strings.HasPrefix(name, "train.") {
			gotTrain = append(gotTrain, name)
		}
	}
	slices.Sort(gotTrain)
	wantTrain := slices.Clone(trainContractManifestExpectedTools)
	slices.Sort(wantTrain)
	if !slices.Equal(gotTrain, wantTrain) {
		t.Errorf("train contract manifest: tools/list train tools = %v, want %v", gotTrain, wantTrain)
	}

	root := trainContractManifestRoot(t)
	manifestBytes, err := os.ReadFile(filepath.Join(root, "internal", "train", "mcp", "tools.json"))
	if err != nil {
		t.Fatalf("train contract manifest: reading tools.json: %v", err)
	}
	var manifest trainContractManifestToolFile
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("train contract manifest: decoding tools.json: %v", err)
	}
	manifestByName := make(map[string]trainContractManifestToolEntry, len(manifest.Tools))
	var manifestTrain []string
	for _, entry := range manifest.Tools {
		if _, duplicate := manifestByName[entry.Name]; duplicate {
			t.Errorf("train contract manifest: tools.json repeats tool %q", entry.Name)
		}
		manifestByName[entry.Name] = entry
		manifestTrain = append(manifestTrain, entry.Name)
		if entry.Name == "train.watch" {
			t.Errorf("train contract manifest: tools.json declares SSE-only train.watch")
		}
		if strings.Contains(entry.Name, "merge-train") {
			t.Errorf("train contract manifest: tools.json declares legacy tool %q", entry.Name)
		}
		if strings.TrimSpace(entry.Title) == "" || strings.TrimSpace(entry.Description) == "" {
			t.Errorf("train contract manifest: tools.json %s has an empty title or description", entry.Name)
		}
	}
	slices.Sort(manifestTrain)
	if !slices.Equal(manifestTrain, wantTrain) {
		t.Errorf("train contract manifest: tools.json tool names = %v, want %v", manifestTrain, wantTrain)
	}

	bodyTools := make(map[string]bool, len(trainContractManifestBodyTools))
	for _, name := range trainContractManifestBodyTools {
		bodyTools[name] = true
	}
	for _, name := range wantTrain {
		entry, ok := manifestByName[name]
		if !ok {
			t.Errorf("train contract manifest: tools.json is missing %s", name)
			continue
		}
		tool, ok := listed[name]
		if !ok {
			t.Errorf("train contract manifest: tools/list is missing %s", name)
			continue
		}
		if tool.Title != entry.Title {
			t.Errorf("train contract manifest: %s title = %q, want %q", name, tool.Title, entry.Title)
		}
		if tool.Description != entry.Description {
			t.Errorf("train contract manifest: %s description differs from tools.json", name)
		}
		if got, want := strings.TrimSpace(string(tool.InputSchema)), strings.TrimSpace(string(entry.InputSchema)); got == "" || want == "" || trainL2CanonicalJSON(t, tool.InputSchema, name+" listed input schema") != trainL2CanonicalJSON(t, entry.InputSchema, name+" manifest input schema") {
			t.Errorf("train contract manifest: %s input schema = %s, manifest = %s", name, got, want)
		}
		if got, want := strings.TrimSpace(string(tool.OutputSchema)), strings.TrimSpace(string(entry.OutputSchema)); got == "" || want == "" || trainL2CanonicalJSON(t, tool.OutputSchema, name+" listed output schema") != trainL2CanonicalJSON(t, entry.OutputSchema, name+" manifest output schema") {
			t.Errorf("train contract manifest: %s output schema = %s, manifest = %s", name, got, want)
		}
		trainContractManifestValidateToolSchema(t, name, tool.InputSchema, bodyTools[name])
	}

	var gotDisplays []string
	for _, name := range gotTrain {
		display := "mcp__devflow__" + strings.ReplaceAll(name, ".", "_")
		gotDisplays = append(gotDisplays, display)
		if strings.Contains(display, "merge-train") || strings.Contains(display, "watch") {
			t.Errorf("train contract manifest: unexpected train MCP display name %q", display)
		}
		if !strings.HasPrefix(display, "mcp__devflow__train_") {
			t.Errorf("train contract manifest: display name %q lacks mcp__devflow__train_ prefix", display)
		}
	}
	slices.Sort(gotDisplays)
	wantDisplays := slices.Clone(trainContractManifestExpectedDisplays)
	slices.Sort(wantDisplays)
	if !slices.Equal(gotDisplays, wantDisplays) {
		t.Errorf("train contract manifest: derived display names = %v, want %v", gotDisplays, wantDisplays)
	}
}

func trainContractManifestValidateToolSchema(t testing.TB, name string, raw json.RawMessage, bodyTool bool) {
	t.Helper()
	schema := trainL2DecodeMap(t, raw, name+" input schema")
	if schema["type"] != "object" {
		t.Errorf("train contract manifest: %s input schema type = %v, want object", name, schema["type"])
	}
	if additional, valid := schema["additionalProperties"].(bool); !valid || additional {
		t.Errorf("train contract manifest: %s input schema additionalProperties = %v, want false", name, schema["additionalProperties"])
	}
	properties := trainContractManifestObject(t, schema["properties"], name+" input schema properties")
	project, ok := properties["project"].(map[string]any)
	if !ok {
		t.Errorf("train contract manifest: %s input schema has no top-level project property", name)
	} else {
		if project["type"] != "string" {
			t.Errorf("train contract manifest: %s project property type = %v, want string", name, project["type"])
		}
		if project["description"] != trainContractManifestProjectDescription {
			t.Errorf("train contract manifest: %s project property description = %v, want %q", name, project["description"], trainContractManifestProjectDescription)
		}
	}
	if required := trainContractManifestStrings(t, schema["required"], name+" input schema required"); slices.Contains(required, "project") {
		t.Errorf("train contract manifest: %s marks project required, want optional with session default", name)
	}
	rawBody, hasBody := properties["body"]
	if !bodyTool {
		if hasBody {
			t.Errorf("train contract manifest: %s declares a body property, want none", name)
		}
		return
	}
	body, ok := rawBody.(map[string]any)
	if !ok {
		t.Errorf("train contract manifest: %s lacks a body object schema", name)
		return
	}
	if body["type"] != "object" {
		t.Errorf("train contract manifest: %s body schema type = %v, want object", name, body["type"])
	}
	bodyProperties, _ := body["properties"].(map[string]any)
	if _, hasProject := bodyProperties["project"]; hasProject {
		t.Errorf("train contract manifest: %s body schema declares project, want no project in body", name)
	}
	if additional, valid := body["additionalProperties"].(bool); !valid || additional {
		t.Errorf("train contract manifest: %s body schema additionalProperties = %v, want false", name, body["additionalProperties"])
	}
}

// TestContractManifestEventsList checks events/list declares train.event with
// the documented argument and payload schemas.
func TestContractManifestEventsList(t *testing.T) {
	f := startTrainFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), trainL2Timeout)
	defer cancel()
	result, err := f.Session.ListEvents(ctx)
	if err != nil {
		t.Fatalf("train contract manifest: ListEvents: %v", err)
	}
	if result == nil {
		t.Fatal("train contract manifest: ListEvents returned no result")
	}
	trainContractManifestAssertNoLegacyNames(t, result.Raw, "events/list")
	if result.ResultType != "complete" {
		t.Errorf("train contract manifest: events/list resultType = %q, want complete", result.ResultType)
	}
	if result.NextCursor != "" {
		t.Errorf("train contract manifest: events/list nextCursor = %q, want absent", result.NextCursor)
	}
	rawResult := trainL2DecodeMap(t, result.Raw, "events/list result")
	if _, present := rawResult["nextCursor"]; present {
		t.Errorf("train contract manifest: events/list result carries nextCursor: %s", result.Raw)
	}
	if len(result.Events) != 1 {
		t.Fatalf("train contract manifest: events/list returned %d event types, want 1: %+v", len(result.Events), result.Events)
	}
	event := result.Events[0]
	if event.Name != "train.event" {
		t.Errorf("train contract manifest: event type name = %q, want train.event", event.Name)
	}
	if event.Title != "Train event" {
		t.Errorf("train contract manifest: event type title = %q, want Train event", event.Title)
	}
	for _, phrase := range []string{"explicit project", "owner/repo", "decimal train_events.id value"} {
		if !strings.Contains(event.Description, phrase) {
			t.Errorf("train contract manifest: event type description lacks %q: %q", phrase, event.Description)
		}
	}
	if !slices.Equal(event.Delivery, []string{"push"}) {
		t.Errorf("train contract manifest: event type delivery = %v, want [push]", event.Delivery)
	}
	gotInput := trainL2CanonicalJSON(t, event.InputSchema, "train.event input schema")
	wantInput := trainL2CanonicalJSON(t, []byte(trainContractManifestEventInputSchema), "expected train.event input schema")
	if gotInput != wantInput {
		t.Errorf("train contract manifest: train.event inputSchema = %s, want %s", gotInput, wantInput)
	}

	payloadSchema := trainL2DecodeMap(t, event.PayloadSchema, "train.event payload schema")
	if payloadSchema["type"] != "object" {
		t.Errorf("train contract manifest: payload schema root type = %v, want object", payloadSchema["type"])
	}
	properties := trainContractManifestObject(t, payloadSchema["properties"], "train.event payload properties")
	required := trainContractManifestStrings(t, payloadSchema["required"], "train.event payload required")
	for _, field := range []string{"id", "type", "at", "target", "schema_version"} {
		if !slices.Contains(required, field) {
			t.Errorf("train contract manifest: payload schema required = %v, want %q included", required, field)
		}
	}
	if slices.Contains(required, "details_omitted") {
		t.Errorf("train contract manifest: payload schema requires details_omitted, want optional")
	}
	details, ok := properties["details_omitted"].(map[string]any)
	if !ok {
		t.Errorf("train contract manifest: payload schema properties.details_omitted = %T, want object", properties["details_omitted"])
	} else if details["type"] != "boolean" {
		t.Errorf("train contract manifest: payload schema details_omitted type = %v, want boolean", details["type"])
	}
	typeProperty, ok := properties["type"].(map[string]any)
	if !ok {
		t.Fatalf("train contract manifest: payload schema properties.type = %T, want object", properties["type"])
	}
	typeEnum := trainContractManifestStrings(t, typeProperty["enum"], "train.event payload type enum")
	if !slices.Equal(typeEnum, trainContractManifestEventTypes) {
		t.Errorf("train contract manifest: payload schema type enum = %v, want %v", typeEnum, trainContractManifestEventTypes)
	}
	schemaVersion, ok := properties["schema_version"].(map[string]any)
	if !ok {
		t.Errorf("train contract manifest: payload schema properties.schema_version = %T, want object", properties["schema_version"])
	} else if schemaVersion["type"] != "integer" {
		t.Errorf("train contract manifest: payload schema schema_version type = %v, want integer", schemaVersion["type"])
	}
	defs, ok := payloadSchema["$defs"].(map[string]any)
	if !ok {
		t.Errorf("train contract manifest: payload schema $defs = %T, want object", payloadSchema["$defs"])
	} else {
		for _, name := range []string{"FailureCheck", "FailureEvidence", "FixedBy"} {
			if _, ok := defs[name]; !ok {
				t.Errorf("train contract manifest: payload schema $defs missing %q", name)
			}
		}
	}
}

func trainContractManifestDeclaredEventType(t testing.TB) speedevents.Type {
	t.Helper()
	var found []speedevents.Type
	for _, resource := range trainsvc.Module(trainsvc.ModuleOptions{}).Resources {
		eventType, ok := resource.(speedevents.Type)
		if !ok || eventType.Name != "train.event" {
			continue
		}
		found = append(found, eventType)
	}
	if len(found) != 1 {
		t.Fatalf("train contract manifest: train module declares %d train.event resources, want 1", len(found))
	}
	return found[0]
}

// TestContractManifestEventGuardAndServer checks train.event is registered with
// Guard train.status by the devflow MCP server and its Guard refusals match it.
func TestContractManifestEventGuardAndServer(t *testing.T) {
	declared := trainContractManifestDeclaredEventType(t)
	if declared.Guard != "train.status" {
		t.Errorf("train contract manifest: train.event Guard = %q, want train.status", declared.Guard)
	}
	if !slices.Equal(declared.Servers, []string{"devflow"}) {
		t.Errorf("train contract manifest: train.event Servers = %v, want [devflow]", declared.Servers)
	}
	f := startTrainFixture(t)
	if serverName := trainContractManifestMCPInitializeServerName(t, f); serverName != "devflow" {
		t.Errorf("train contract manifest: MCP serverInfo.name = %q, want devflow", serverName)
	}
	ctx, cancel := context.WithTimeout(t.Context(), trainL2Timeout)
	defer cancel()

	stream, err := f.Session.OpenEventStream(ctx, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
	})
	if err != nil {
		t.Fatalf("train contract manifest: OpenEventStream on devflow server: %v", err)
	}
	active, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("train contract manifest: event stream Next active: %v", err)
	}
	if active.Kind != testkit.EventFrameActive || active.Active == nil || active.SubscriptionID == "" {
		t.Errorf("train contract manifest: first event frame = %+v, want active with subscription id", active)
	}
	if err := stream.Close(); err != nil {
		t.Errorf("train contract manifest: closing event stream: %v", err)
	}

	for _, tc := range []struct {
		name        string
		arguments   map[string]any
		wantStatus  int
		wantCode    int64
		wantMessage string
	}{
		{
			name:        "missing project refused by schema",
			arguments:   map[string]any{"target": f.Target},
			wantStatus:  http.StatusBadRequest,
			wantCode:    -32602,
			wantMessage: "schema",
		},
		{
			name:        "disallowed target refused by guard",
			arguments:   map[string]any{"project": f.Project, "target": "release"},
			wantStatus:  http.StatusBadRequest,
			wantCode:    -32602,
			wantMessage: "guard",
		},
		{
			name:        "unknown project refused by guard",
			arguments:   map[string]any{"project": "example/unknown", "target": f.Target},
			wantStatus:  http.StatusOK,
			wantCode:    -32024,
			wantMessage: "guard",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream, openErr := f.Session.OpenEventStream(ctx, testkit.EventsStreamOptions{
				Name:      "train.event",
				Arguments: tc.arguments,
			})
			if stream != nil {
				_ = stream.Close()
				t.Fatalf("train contract manifest: refusal returned a stream: %#v", stream)
			}
			var refusal *testkit.EventsRefusalError
			if !errors.As(openErr, &refusal) {
				t.Fatalf("train contract manifest: refusal error = %T %v, want *EventsRefusalError", openErr, openErr)
			}
			if refusal.HTTPStatus != tc.wantStatus || refusal.JSONRPCError.Code != tc.wantCode {
				t.Errorf("train contract manifest: refusal = HTTP %d code %d, want HTTP %d code %d",
					refusal.HTTPStatus, refusal.JSONRPCError.Code, tc.wantStatus, tc.wantCode)
			}
			if !strings.Contains(strings.ToLower(refusal.JSONRPCError.Message), tc.wantMessage) {
				t.Errorf("train contract manifest: refusal message = %q, want it to mention %q",
					refusal.JSONRPCError.Message, tc.wantMessage)
			}
		})
	}
}
