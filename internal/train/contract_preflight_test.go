package train

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

const preflightMCPPrefix = "mcp__devflow__"

type preflightErrorContractFixture struct {
	LegacyPrefix        string
	SharedPrefix        string
	InvalidRequestCode  string
	InvalidArgumentCode string
}

// preflightErrorContract is the single transition point for the error-contract
// convergence task (#428). Base 5920557 still declares non-Pause/Resume 400
// responses through internal/problem as urn:merge-train:invalid-request, while
// Pause and Resume already declare the shared internal/apperr.Error contract as
// urn:devflow:invalid-argument. When #428 deletes internal/problem and moves
// every problem type to the final 29-code urn:devflow: catalog (invalid-request
// merges into invalid-argument), clear LegacyPrefix here; every operation is
// then expected to use SharedPrefix+InvalidArgumentCode.
var preflightErrorContract = preflightErrorContractFixture{
	LegacyPrefix:        "urn:merge-train:",
	SharedPrefix:        apperr.ProblemTypePrefix,
	InvalidRequestCode:  "invalid-request",
	InvalidArgumentCode: string(apperr.InvalidArgument),
}

func (f preflightErrorContractFixture) expected400ProblemType(operationID string) string {
	if operationID == "train.pause" || operationID == "train.resume" {
		return f.SharedPrefix + f.InvalidArgumentCode
	}
	if f.LegacyPrefix != "" {
		return f.LegacyPrefix + f.InvalidRequestCode
	}
	return f.SharedPrefix + f.InvalidArgumentCode
}

type preflightOpenAPIOperation struct {
	method    string
	path      string
	operation map[string]any
}

// TestTrainContractPreflight is a fast, no-DB, no-network, no-GitHub check of
// the train spec, registered HTTP routes, committed OpenAPI fragment, MCP tool
// manifest, shared contract fixtures and train.event declaration.
func TestTrainContractPreflight(t *testing.T) {
	if got := apperr.ProblemType(apperr.InvalidArgument); got != preflightErrorContract.SharedPrefix+preflightErrorContract.InvalidArgumentCode {
		t.Errorf("apperr.ProblemType(InvalidArgument) = %q, want shared fixture %q", got, preflightErrorContract.SharedPrefix+preflightErrorContract.InvalidArgumentCode)
	}
	if code, ok := apperr.FromType(preflightErrorContract.SharedPrefix + preflightErrorContract.InvalidArgumentCode); !ok || code != apperr.InvalidArgument {
		t.Errorf("apperr.FromType(%q) = %q/%v, want %q/true", preflightErrorContract.SharedPrefix+preflightErrorContract.InvalidArgumentCode, code, ok, apperr.InvalidArgument)
	}
	if got := apperr.Status(apperr.InvalidArgument); got != http.StatusBadRequest {
		t.Errorf("apperr.Status(InvalidArgument) = %d, want 400", got)
	}

	if len(contractFixtureOperations) != 12 {
		t.Fatalf("contract fixtures have %d operations, want 12", len(contractFixtureOperations))
	}
	fixtures := make(map[string]contractOperationFixture, len(contractFixtureOperations))
	exported := make(map[string]contractOperationFixture, 11)
	for _, fixture := range contractFixtureOperations {
		if _, duplicate := fixtures[fixture.ID]; duplicate {
			t.Fatalf("contract fixture %q appears more than once", fixture.ID)
		}
		fixtures[fixture.ID] = fixture
		if fixture.Exported {
			exported[fixture.ID] = fixture
		}
		if got := openAPIPath(fixture.Path); got != fixture.OpenAPIPath {
			t.Errorf("%s fixture OpenAPIPath = %q, want %q", fixture.ID, fixture.OpenAPIPath, got)
		}
	}
	if len(exported) != 11 {
		t.Fatalf("contract fixtures export %d operations, want 11", len(exported))
	}
	if len(trainOperations) != len(fixtures) {
		t.Fatalf("trainOperations has %d operations, want %d", len(trainOperations), len(fixtures))
	}
	descriptors := make(map[string]speedhttp.OperationDescriptor, len(trainOperations))
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		if _, duplicate := descriptors[descriptor.ID]; duplicate {
			t.Errorf("trainOperations declares operation %q more than once", descriptor.ID)
		}
		descriptors[descriptor.ID] = descriptor
		if _, ok := fixtures[descriptor.ID]; !ok {
			t.Errorf("operation %q is missing from the shared contract fixtures", descriptor.ID)
		}
	}
	for id := range fixtures {
		if _, ok := descriptors[id]; !ok {
			t.Errorf("operation fixture %q is missing from trainOperations", id)
		}
	}

	committedOpenAPI, err := os.ReadFile("openapi/train.json")
	if err != nil {
		t.Fatalf("reading openapi/train.json: %v", err)
	}
	committedManifest, err := os.ReadFile("mcp/tools.json")
	if err != nil {
		t.Fatalf("reading mcp/tools.json: %v", err)
	}
	generatedOpenAPI, err := generateOpenAPIDocument()
	if err != nil {
		t.Fatalf("generating the OpenAPI fragment: %v", err)
	}
	generatedManifest, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("generating the MCP tool manifest: %v", err)
	}
	if !bytes.Equal(committedOpenAPI, generatedOpenAPI) {
		t.Errorf("openapi/train.json does not match generation (%d committed bytes, %d generated bytes); regenerate with UPDATE=1 go test ./internal/train -run '^TestContractFilesMatchGenerated$'", len(committedOpenAPI), len(generatedOpenAPI))
	}
	if !bytes.Equal(committedManifest, generatedManifest) {
		t.Errorf("mcp/tools.json does not match generation (%d committed bytes, %d generated bytes); regenerate with UPDATE=1 go test ./internal/train -run '^TestContractFilesMatchGenerated$'", len(committedManifest), len(generatedManifest))
	}

	var document map[string]any
	if err := json.Unmarshal(committedOpenAPI, &document); err != nil {
		t.Fatalf("decoding openapi/train.json: %v", err)
	}
	var manifest toolsManifest
	if err := json.Unmarshal(committedManifest, &manifest); err != nil {
		t.Fatalf("decoding mcp/tools.json: %v", err)
	}

	routeCounts := preflightCheckRoutes(t, fixtures)
	manifestByName, manifestFixtures := preflightCheckManifestIndex(t, manifest, exported)
	openAPIOperations := preflightCheckOpenAPIIndex(t, document, fixtures)

	for _, fixture := range contractFixtureOperations {
		descriptor, ok := descriptors[fixture.ID]
		if !ok {
			continue
		}
		preflightCheckDeclarationAndErrors(t, fixture, descriptor)
		if !fixture.Exported {
			continue
		}
		tool, ok := manifestByName[fixture.ID]
		if !ok {
			t.Errorf("MCP tool %s (%s) is missing from mcp/tools.json", fixture.ID, preflightMCPDisplayName(fixture.ID))
			continue
		}
		entryFixture, ok := manifestFixtures[fixture.ID]
		if !ok {
			t.Errorf("manifest entry fixture %q is missing", fixture.ID)
			continue
		}
		preflightCheckManifestTool(t, fixture, descriptor, tool, entryFixture, routeCounts)
	}

	for _, fixture := range contractFixtureOperations {
		openAPIOperation, ok := openAPIOperations[fixture.ID]
		if !ok {
			t.Errorf("OpenAPI operation %s is missing", fixture.ID)
			continue
		}
		if openAPIOperation.method != fixture.Method || openAPIOperation.path != fixture.OpenAPIPath {
			t.Errorf("%s OpenAPI operation is %s %s, want %s %s", fixture.ID, openAPIOperation.method, openAPIOperation.path, fixture.Method, fixture.OpenAPIPath)
		}
		preflightCheckOpenAPIOperation(t, fixture, openAPIOperation.operation)
	}

	for _, tool := range manifest.Tools {
		openAPIOperation, ok := openAPIOperations[tool.Name]
		if !ok {
			t.Errorf("MCP tool %s has no OpenAPI operation", tool.Name)
			continue
		}
		if openAPIOperation.method != tool.Method || openAPIOperation.path != tool.Path {
			t.Errorf("MCP tool %s targets %s %s, but OpenAPI declares %s %s", tool.Name, tool.Method, tool.Path, openAPIOperation.method, openAPIOperation.path)
		}
	}

	preflightCheckEventContract(t, fixtures, manifestByName, manifestFixtures)
}

func preflightMCPDisplayName(operationID string) string {
	return preflightMCPPrefix + strings.ReplaceAll(operationID, ".", "_")
}

func preflightCheckRoutes(t *testing.T, fixtures map[string]contractOperationFixture) map[string]int {
	t.Helper()
	endpoint := &routesTestEndpoint{}
	registerRoutes(endpoint, trainSpec, nil)
	root := trainSpec.APIRoot()
	routeCounts := make(map[string]int, len(endpoint.routes))
	for _, route := range endpoint.routes {
		key := route.method + " " + route.path
		routeCounts[key]++
		if routeCounts[key] > 1 {
			t.Errorf("route %s registered more than once", key)
		}
		if len(route.handlers) == 0 || route.handlers[len(route.handlers)-1] == nil {
			t.Errorf("route %s has no handler", key)
		}
		if !strings.HasPrefix(route.path, root+"/") {
			t.Errorf("route %s path %q is outside API root %q", route.method, route.path, root)
		}
		if strings.Contains(route.path, "/mcp/train") {
			t.Errorf("legacy merge-train route registered: %s", key)
		}
	}
	if len(endpoint.routes) != len(fixtures) {
		t.Errorf("registered %d routes, want %d", len(endpoint.routes), len(fixtures))
	}
	expected := make(map[string]string, len(fixtures))
	for _, fixture := range contractFixtureOperations {
		key := fixture.Method + " " + trainSpec.ResolvePath(fixture.Path)
		expected[key] = fixture.ID
		if routeCounts[key] != 1 {
			t.Errorf("%s route %s registered %d times, want 1", fixture.ID, key, routeCounts[key])
		}
		fromOpenAPI := fixture.Method + " " + trainSpec.ResolvePath(routesTestOpenAPIToGinPath(fixture.OpenAPIPath))
		if routeCounts[fromOpenAPI] != 1 {
			t.Errorf("%s OpenAPI route %s registered %d times, want 1", fixture.ID, fromOpenAPI, routeCounts[fromOpenAPI])
		}
	}
	for key := range routeCounts {
		if _, ok := expected[key]; !ok {
			t.Errorf("unexpected registered route %s", key)
		}
	}
	return routeCounts
}

func preflightCheckManifestIndex(t *testing.T, manifest toolsManifest, exported map[string]contractOperationFixture) (map[string]toolsManifestEntry, map[string]contractManifestEntryFixture) {
	t.Helper()
	if len(manifest.Tools) != 11 {
		t.Errorf("mcp/tools.json has %d tools, want 11", len(manifest.Tools))
	}
	byName := make(map[string]toolsManifestEntry, len(manifest.Tools))
	var order []string
	for _, tool := range manifest.Tools {
		order = append(order, tool.Name)
		if _, duplicate := byName[tool.Name]; duplicate {
			t.Errorf("MCP manifest tool %q appears more than once", tool.Name)
		}
		byName[tool.Name] = tool
	}
	if _, ok := byName["train.watch"]; ok {
		t.Errorf("MCP manifest contains train.watch, want absent")
	}
	if _, ok := byName["train.event"]; ok {
		t.Errorf("MCP manifest contains train.event, want absent")
	}
	if !slices.Equal(order, contractFixtureManifestOrder) {
		t.Errorf("MCP manifest tool order = %v, want fixture %v", order, contractFixtureManifestOrder)
	}
	expectedDisplayNames := make(map[string]string, len(exported))
	for id := range exported {
		display := preflightMCPDisplayName(id)
		if !strings.HasPrefix(display, "mcp__devflow__train_") {
			t.Errorf("%s display name %q does not start with mcp__devflow__train_", id, display)
		}
		expectedDisplayNames[display] = id
		if _, ok := byName[id]; !ok {
			t.Errorf("MCP tool %s (%s) is missing from mcp/tools.json", id, display)
		}
	}
	for _, tool := range manifest.Tools {
		fixture, ok := exported[tool.Name]
		if !ok {
			t.Errorf("mcp/tools.json contains unexpected tool %q", tool.Name)
			continue
		}
		if display := preflightMCPDisplayName(tool.Name); display != preflightMCPDisplayName(fixture.ID) {
			t.Errorf("tool %s display name = %q, want %q", tool.Name, display, preflightMCPDisplayName(fixture.ID))
		}
	}
	if len(expectedDisplayNames) != len(byName) {
		t.Errorf("derived %d display names from spec, manifest has %d tools", len(expectedDisplayNames), len(byName))
	}

	entryFixtures := make(map[string]contractManifestEntryFixture, len(contractFixtureManifestEntries))
	for _, entry := range contractFixtureManifestEntries {
		if _, duplicate := entryFixtures[entry.Name]; duplicate {
			t.Errorf("manifest entry fixture %q appears more than once", entry.Name)
		}
		entryFixtures[entry.Name] = entry
		if _, ok := exported[entry.Name]; !ok {
			t.Errorf("manifest entry fixture %q is not an exported operation", entry.Name)
		}
	}
	if len(entryFixtures) != len(exported) {
		t.Errorf("manifest entry fixtures cover %d tools, want %d", len(entryFixtures), len(exported))
	}
	return byName, entryFixtures
}

func preflightCheckOpenAPIIndex(t *testing.T, document map[string]any, fixtures map[string]contractOperationFixture) map[string]preflightOpenAPIOperation {
	t.Helper()
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		t.Fatalf("openapi/train.json has no paths object")
	}
	operations := make(map[string]preflightOpenAPIOperation, len(fixtures))
	for path, rawItem := range paths {
		item, ok := rawItem.(map[string]any)
		if !ok {
			t.Errorf("OpenAPI path %q is %T, want object", path, rawItem)
			continue
		}
		for method, rawOperation := range item {
			operation, ok := rawOperation.(map[string]any)
			if !ok {
				t.Errorf("OpenAPI %s %s operation is %T, want object", method, path, rawOperation)
				continue
			}
			id, _ := operation["operationId"].(string)
			if id == "" {
				t.Errorf("OpenAPI %s %s has no operationId", method, path)
				continue
			}
			if _, duplicate := operations[id]; duplicate {
				t.Errorf("OpenAPI operationId %q appears more than once", id)
			}
			operations[id] = preflightOpenAPIOperation{method: strings.ToUpper(method), path: path, operation: operation}
		}
	}
	if len(operations) != len(fixtures) {
		t.Errorf("openapi/train.json has %d operations, want %d", len(operations), len(fixtures))
	}
	for id := range operations {
		if _, ok := fixtures[id]; !ok {
			t.Errorf("openapi/train.json has unexpected operation %q", id)
		}
	}
	for _, fixture := range contractFixtureOperations {
		item, ok := paths[fixture.OpenAPIPath].(map[string]any)
		if !ok {
			t.Errorf("OpenAPI path %q for %s is missing", fixture.OpenAPIPath, fixture.ID)
			continue
		}
		operation, ok := item[strings.ToLower(fixture.Method)].(map[string]any)
		if !ok {
			t.Errorf("OpenAPI operation %s %s for %s is missing", strings.ToLower(fixture.Method), fixture.OpenAPIPath, fixture.ID)
			continue
		}
		if operation["operationId"] != fixture.ID {
			t.Errorf("OpenAPI %s %s operationId = %v, want %q", strings.ToLower(fixture.Method), fixture.OpenAPIPath, operation["operationId"], fixture.ID)
		}
	}
	return operations
}

func preflightCheckDeclarationAndErrors(t *testing.T, fixture contractOperationFixture, descriptor speedhttp.OperationDescriptor) {
	t.Helper()
	if descriptor.Method != fixture.Method || descriptor.Path != fixture.Path {
		t.Errorf("%s declaration = %s %s, want %s %s", fixture.ID, descriptor.Method, descriptor.Path, fixture.Method, fixture.Path)
	}
	if descriptor.Summary == "" || descriptor.Description == "" {
		t.Errorf("%s summary or description is empty", fixture.ID)
	}
	if descriptor.Access != speedhttp.AccessPublic {
		t.Errorf("%s access = %v, want public", fixture.ID, descriptor.Access)
	}
	if fixture.Exported {
		if descriptor.Tool == nil {
			t.Errorf("%s exports no tool, want devflow tool", fixture.ID)
		} else {
			if !slices.Equal(descriptor.Tool.Servers, []string{"devflow"}) {
				t.Errorf("%s tool servers = %v, want [devflow]", fixture.ID, descriptor.Tool.Servers)
			}
			if !slices.Equal(descriptor.Tool.Servers, fixture.ToolServers) {
				t.Errorf("%s tool servers = %v, want fixture %v", fixture.ID, descriptor.Tool.Servers, fixture.ToolServers)
			}
			extension := descriptor.Tool.Extension(descriptor.Method)
			if extension.ReadOnly != fixture.ReadOnly || extension.Destructive != fixture.Destructive || extension.Idempotent != fixture.Idempotent {
				t.Errorf("%s hinted annotations = %v/%v/%v, want %v/%v/%v", fixture.ID, extension.ReadOnly, extension.Destructive, extension.Idempotent, fixture.ReadOnly, fixture.Destructive, fixture.Idempotent)
			}
		}
	} else if descriptor.Tool != nil {
		t.Errorf("%s exports a tool, want none", fixture.ID)
	}
	if (descriptor.Request != nil) != fixture.HasRequestBody {
		t.Errorf("%s request body presence = %v, want %v", fixture.ID, descriptor.Request != nil, fixture.HasRequestBody)
	}
	if descriptor.Request != nil && descriptor.Request.Required != fixture.RequestBodyRequired {
		t.Errorf("%s request body required = %v, want %v", fixture.ID, descriptor.Request.Required, fixture.RequestBodyRequired)
	}

	var statuses []int
	found400 := false
	for _, response := range descriptor.Responses {
		statuses = append(statuses, response.Status)
		if response.Status == http.StatusOK {
			if response.Body == nil || response.Body.MediaType != fixture.SuccessMediaType {
				t.Errorf("%s 200 body = %+v, want media type %s", fixture.ID, response.Body, fixture.SuccessMediaType)
			}
			continue
		}
		if response.Status == http.StatusBadRequest {
			found400 = true
			wantType := preflightErrorContract.expected400ProblemType(fixture.ID)
			if response.ProblemType != wantType {
				t.Errorf("%s 400 problem type = %q, want %q", fixture.ID, response.ProblemType, wantType)
			}
		} else if response.ProblemType != "" {
			t.Errorf("%s %d problem type = %q, want empty outside 400", fixture.ID, response.Status, response.ProblemType)
		}
		if response.Body == nil {
			t.Errorf("%s %d has no error body", fixture.ID, response.Status)
			continue
		}
		if baseMediaType(response.Body.MediaType) != "application/problem+json" {
			t.Errorf("%s %d body media type = %q, want application/problem+json", fixture.ID, response.Status, response.Body.MediaType)
		}
		wantRef, ok := fixture.ResponseRefs[strconv.Itoa(response.Status)]
		if !ok {
			t.Errorf("%s %d response is missing from the response-ref fixture", fixture.ID, response.Status)
			continue
		}
		if wantStructure := contractResponseStructure(wantRef); wantStructure != nil && response.Body.Structure != wantStructure {
			t.Errorf("%s %d body structure = %v, want %v", fixture.ID, response.Status, response.Body.Structure, wantStructure)
		}
	}
	if !found400 {
		t.Errorf("%s declares no 400 error response", fixture.ID)
	}
	preflightEqualStrings(t, fixture.ID+" declared statuses", intsToStrings(statuses), intsToStrings(fixture.DeclaredStatuses))
}

func preflightCheckManifestTool(t *testing.T, fixture contractOperationFixture, descriptor speedhttp.OperationDescriptor, tool toolsManifestEntry, entryFixture contractManifestEntryFixture, routeCounts map[string]int) {
	t.Helper()
	if tool.Method != fixture.Method || tool.Path != fixture.OpenAPIPath {
		t.Errorf("%s manifest target = %s %s, want %s %s", tool.Name, tool.Method, tool.Path, fixture.Method, fixture.OpenAPIPath)
	}
	if tool.Title == "" || tool.Title != descriptor.Summary {
		t.Errorf("%s manifest title = %q, want operation summary %q", tool.Name, tool.Title, descriptor.Summary)
	}
	if tool.Description == "" || tool.Description != descriptor.Description {
		t.Errorf("%s manifest description does not match operation description", tool.Name)
	}
	if tool.Annotations.ReadOnlyHint != fixture.ReadOnly || tool.Annotations.IdempotentHint != fixture.Idempotent {
		t.Errorf("%s manifest annotations = %+v, want readOnly:%v idempotent:%v", tool.Name, tool.Annotations, fixture.ReadOnly, fixture.Idempotent)
	}
	if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint != fixture.Destructive {
		t.Errorf("%s manifest destructiveHint = %v, want %v", tool.Name, tool.Annotations.DestructiveHint, fixture.Destructive)
	}
	if tool.Annotations.OpenWorldHint != nil {
		t.Errorf("%s manifest openWorldHint = %v, want unset", tool.Name, *tool.Annotations.OpenWorldHint)
	}
	if !slices.Equal(tool.SuccessMediaTypes, []string{fixture.SuccessMediaType}) {
		t.Errorf("%s manifest success media types = %v, want [%s]", tool.Name, tool.SuccessMediaTypes, fixture.SuccessMediaType)
	}
	routeKey := tool.Method + " " + trainSpec.ResolvePath(routesTestOpenAPIToGinPath(tool.Path))
	if routeCounts[routeKey] != 1 {
		t.Errorf("%s manifest target route %s registered %d times, want 1", tool.Name, routeKey, routeCounts[routeKey])
	}
	if tool.InputSchema == nil {
		t.Errorf("%s manifest has no input schema", tool.Name)
	} else {
		if tool.InputSchema["type"] != "object" || tool.InputSchema["additionalProperties"] != false {
			t.Errorf("%s input schema root = %#v, want closed object", tool.Name, tool.InputSchema)
		}
		properties := preflightSchemaProperties(t, tool.InputSchema, tool.Name+" input")
		preflightEqualStrings(t, tool.Name+" input properties", preflightKeys(properties), entryFixture.InputProperties)
		required := preflightSchemaRequired(t, tool.InputSchema, tool.Name+" input")
		preflightEqualStrings(t, tool.Name+" input required", required, entryFixture.InputRequired)
		wantProperties := append([]string(nil), fixture.PathParams...)
		wantProperties = append(wantProperties, fixture.QueryParams...)
		if fixture.HasRequestBody {
			wantProperties = append(wantProperties, "body")
		}
		preflightEqualStrings(t, tool.Name+" spec-derived input properties", preflightKeys(properties), wantProperties)
		wantRequired := append([]string(nil), fixture.PathParams...)
		if fixture.HasRequestBody && fixture.RequestBodyRequired {
			wantRequired = append(wantRequired, "body")
		}
		preflightEqualStrings(t, tool.Name+" spec-derived input required", required, wantRequired)
	}
	if tool.OutputSchema == nil || tool.OutputSchema["type"] != "object" {
		t.Errorf("%s manifest output schema = %#v, want an object schema", tool.Name, tool.OutputSchema)
	} else {
		properties := preflightSchemaProperties(t, tool.OutputSchema, tool.Name+" output")
		preflightEqualStrings(t, tool.Name+" output properties", preflightKeys(properties), entryFixture.OutputProperties)
		required := preflightSchemaRequired(t, tool.OutputSchema, tool.Name+" output")
		preflightEqualStrings(t, tool.Name+" output required", required, entryFixture.OutputRequired)
	}
}

func preflightCheckOpenAPIOperation(t *testing.T, fixture contractOperationFixture, operation map[string]any) {
	t.Helper()
	if operation["operationId"] != fixture.ID {
		t.Errorf("OpenAPI operationId = %v, want %q", operation["operationId"], fixture.ID)
	}
	extensionRaw, hasExtension := operation["x-speed-mcp"]
	if fixture.Exported {
		if !hasExtension {
			t.Errorf("%s OpenAPI lacks x-speed-mcp, want server devflow", fixture.ID)
		} else {
			extension := preflightMap(t, extensionRaw, fixture.ID+" x-speed-mcp")
			if extension != nil {
				preflightEqualStrings(t, fixture.ID+" x-speed-mcp servers", preflightStringSlice(extension["servers"]), fixture.ToolServers)
			}
		}
	} else if hasExtension {
		t.Errorf("%s OpenAPI carries x-speed-mcp, want no MCP export", fixture.ID)
	}

	requestBody, hasBody := operation["requestBody"]
	if fixture.HasRequestBody {
		body := preflightMap(t, requestBody, fixture.ID+" requestBody")
		if body == nil {
			t.Errorf("%s OpenAPI request schema is missing", fixture.ID)
		} else {
			if body["required"] != fixture.RequestBodyRequired {
				t.Errorf("%s OpenAPI requestBody required = %v, want %v", fixture.ID, body["required"], fixture.RequestBodyRequired)
			}
			content := preflightMap(t, body["content"], fixture.ID+" requestBody content")
			if content != nil {
				preflightEqualStrings(t, fixture.ID+" request media types", preflightKeys(content), []string{"application/json"})
				schema := preflightJSONSchemaFromContent(t, content, fixture.ID+" request")
				if schema != nil {
					if schema["type"] != "object" || schema["additionalProperties"] != false {
						t.Errorf("%s request schema = %v, want closed object", fixture.ID, schema)
					}
					properties := preflightSchemaProperties(t, schema, fixture.ID+" request")
					preflightEqualStrings(t, fixture.ID+" request properties", preflightKeys(properties), fixture.BodyProps)
					if _, has := properties["project"]; has {
						t.Errorf("%s request properties include project", fixture.ID)
					}
					preflightEqualStrings(t, fixture.ID+" request required", preflightSchemaRequired(t, schema, fixture.ID+" request"), fixture.BodyRequired)
				}
			}
		}
	} else if hasBody {
		t.Errorf("%s OpenAPI has a requestBody without a request body fixture", fixture.ID)
	}

	responses, ok := operation["responses"].(map[string]any)
	if !ok {
		t.Errorf("%s OpenAPI has no responses object", fixture.ID)
		return
	}
	preflightEqualStrings(t, fixture.ID+" OpenAPI response statuses", preflightKeys(responses), fixture.OpenAPIStatuses)
	for _, status := range fixture.OpenAPIStatuses {
		rawResponse, ok := responses[status].(map[string]any)
		if !ok {
			t.Errorf("%s OpenAPI response %s is missing", fixture.ID, status)
			continue
		}
		content, _ := rawResponse["content"].(map[string]any)
		mediaTypes := preflightKeys(content)
		if status == "200" {
			if !slices.Equal(mediaTypes, []string{fixture.SuccessMediaType}) {
				t.Errorf("%s OpenAPI 200 media types = %v, want [%s]", fixture.ID, mediaTypes, fixture.SuccessMediaType)
				continue
			}
			if fixture.SuccessSchema != "" {
				if got := responseSchemaRef(t, rawResponse); got != fixture.SuccessSchema {
					t.Errorf("%s OpenAPI 200 schema = %q, want %q", fixture.ID, got, fixture.SuccessSchema)
				}
			}
			continue
		}
		if !slices.Equal(mediaTypes, []string{"application/problem+json"}) {
			t.Errorf("%s OpenAPI %s media types = %v, want [application/problem+json]", fixture.ID, status, mediaTypes)
			continue
		}
		wantRef, ok := fixture.ResponseRefs[status]
		if !ok {
			t.Errorf("%s OpenAPI %s has no response-ref fixture", fixture.ID, status)
			continue
		}
		if got := responseSchemaRef(t, rawResponse); got != wantRef {
			t.Errorf("%s OpenAPI %s schema = %q, want %q", fixture.ID, status, got, wantRef)
		}
	}

	var pathParams, queryParams []string
	if parameters, ok := operation["parameters"].([]any); ok {
		for _, rawParameter := range parameters {
			parameter, ok := rawParameter.(map[string]any)
			if !ok {
				t.Errorf("%s OpenAPI parameter is %T, want object", fixture.ID, rawParameter)
				continue
			}
			name, _ := parameter["name"].(string)
			switch parameter["in"] {
			case "path":
				pathParams = append(pathParams, name)
				if parameter["required"] != true {
					t.Errorf("%s OpenAPI path parameter %q is not required", fixture.ID, name)
				}
			case "query":
				queryParams = append(queryParams, name)
				if name == "project" {
					if required, _ := parameter["required"].(bool); required {
						t.Errorf("%s OpenAPI project query parameter is required, want optional", fixture.ID)
					}
				}
			}
		}
	}
	preflightEqualStrings(t, fixture.ID+" OpenAPI path parameters", pathParams, fixture.PathParams)
	preflightEqualStrings(t, fixture.ID+" OpenAPI query parameters", queryParams, fixture.QueryParams)
}

func preflightCheckEventContract(t *testing.T, fixtures map[string]contractOperationFixture, manifestByName map[string]toolsManifestEntry, manifestFixtures map[string]contractManifestEntryFixture) {
	t.Helper()
	declared := &trainEventType
	if declared.Name != "train.event" {
		t.Errorf("train.event declaration name = %q, want train.event", declared.Name)
	}
	if !slices.Equal(declared.Servers, []string{"devflow"}) {
		t.Errorf("train.event servers = %v, want [devflow]", declared.Servers)
	}
	if declared.Guard != "train.status" {
		t.Errorf("train.event Guard = %q, want train.status", declared.Guard)
	}
	guardFixture, ok := fixtures[declared.Guard]
	if !ok {
		t.Errorf("train.event Guard %q is missing from the contract fixtures", declared.Guard)
	} else {
		if !guardFixture.Exported {
			t.Errorf("train.event Guard %q is not an exported MCP tool", declared.Guard)
		}
		if guardFixture.Method != http.MethodGet || guardFixture.SuccessMediaType != "application/json" {
			t.Errorf("train.event Guard fixture = %s/%s, want GET/application/json", guardFixture.Method, guardFixture.SuccessMediaType)
		}
		if guardTool, ok := manifestByName[declared.Guard]; !ok {
			t.Errorf("train.event Guard tool %q is missing from mcp/tools.json", declared.Guard)
		} else {
			if guardTool.Method != guardFixture.Method || guardTool.Path != guardFixture.OpenAPIPath {
				t.Errorf("train.event Guard tool targets %s %s, want %s %s", guardTool.Method, guardTool.Path, guardFixture.Method, guardFixture.OpenAPIPath)
			}
			properties := preflightSchemaProperties(t, guardTool.InputSchema, "train.event Guard input")
			required := preflightSchemaRequired(t, guardTool.InputSchema, "train.event Guard input")
			if !slices.Contains(required, "target") || slices.Contains(required, "project") {
				t.Errorf("train.event Guard required = %v, want target required and project optional", required)
			}
			if _, ok := properties["project"]; !ok {
				t.Errorf("train.event Guard input has no project property: %v", preflightKeys(properties))
			}
			if entry, ok := manifestFixtures[declared.Guard]; ok {
				preflightEqualStrings(t, "train.event Guard input properties", preflightKeys(properties), entry.InputProperties)
				preflightEqualStrings(t, "train.event Guard input required", required, entry.InputRequired)
			} else {
				t.Errorf("manifest entry fixture %q is missing", declared.Guard)
			}
		}
	}

	var arguments map[string]any
	if err := json.Unmarshal(declared.Arguments, &arguments); err != nil {
		t.Fatalf("decoding train.event Arguments: %v", err)
	}
	if arguments["type"] != "object" || arguments["additionalProperties"] != false {
		t.Errorf("train.event Arguments root = %v/%v, want closed object", arguments["type"], arguments["additionalProperties"])
	}
	argumentProperties := preflightSchemaProperties(t, arguments, "train.event Arguments")
	preflightEqualStrings(t, "train.event Arguments properties", preflightKeys(argumentProperties), []string{"project", "segment_id", "target", "types"})
	preflightEqualStrings(t, "train.event Arguments required", preflightSchemaRequired(t, arguments, "train.event Arguments"), []string{"project", "target"})
	if project := preflightMap(t, argumentProperties["project"], "train.event project"); project != nil {
		pattern, _ := project["pattern"].(string)
		if project["type"] != "string" || project["minLength"] != float64(1) || pattern == "" {
			t.Errorf("train.event project schema = %v, want described non-empty string with pattern", project)
		}
	}
	if target := preflightMap(t, argumentProperties["target"], "train.event target"); target != nil {
		if target["type"] != "string" || target["minLength"] != float64(1) {
			t.Errorf("train.event target schema = %v, want non-empty string", target)
		}
	}
	if segment := preflightMap(t, argumentProperties["segment_id"], "train.event segment_id"); segment != nil {
		if segment["type"] != "integer" || segment["minimum"] != float64(1) {
			t.Errorf("train.event segment_id schema = %v, want positive integer", segment)
		}
	}
	typesSchema := preflightMap(t, argumentProperties["types"], "train.event types")
	var argumentTypes []string
	if typesSchema != nil {
		if typesSchema["type"] != "array" || typesSchema["minItems"] != float64(1) || typesSchema["uniqueItems"] != true {
			t.Errorf("train.event types schema = %v, want unique non-empty array", typesSchema)
		}
		items := preflightMap(t, typesSchema["items"], "train.event types items")
		if items != nil {
			if items["type"] != "string" {
				t.Errorf("train.event types items type = %v, want string", items["type"])
			}
			argumentTypes = preflightStringSlice(items["enum"])
			preflightEqualStrings(t, "train.event Arguments type enum", argumentTypes, allTrainEventTypes)
		}
	}

	var payload map[string]any
	if err := json.Unmarshal(declared.Payload, &payload); err != nil {
		t.Fatalf("decoding train.event Payload: %v", err)
	}
	if payload["type"] != "object" {
		t.Errorf("train.event Payload type = %v, want object", payload["type"])
	}
	payloadProperties := preflightSchemaProperties(t, payload, "train.event Payload")
	var eventFixture *contractComponentSchemaFixture
	for i := range contractFixtureComponentSchemasByType {
		if contractFixtureComponentSchemasByType[i].Name == "Event" {
			eventFixture = &contractFixtureComponentSchemasByType[i]
			break
		}
	}
	if eventFixture == nil {
		t.Errorf("contract fixtures have no Event component schema")
	} else {
		wantPayloadProperties := append(slices.Clone(eventFixture.Properties), "details_omitted")
		preflightEqualStrings(t, "train.event Payload properties", preflightKeys(payloadProperties), wantPayloadProperties)
		preflightEqualStrings(t, "train.event Payload required", preflightSchemaRequired(t, payload, "train.event Payload"), eventFixture.RequiredFields)
	}
	if payloadType := preflightMap(t, payloadProperties["type"], "train.event Payload type schema"); payloadType != nil {
		payloadTypes := preflightStringSlice(payloadType["enum"])
		preflightEqualStrings(t, "train.event Payload type enum", payloadTypes, allTrainEventTypes)
		if len(argumentTypes) > 0 {
			preflightEqualStrings(t, "train.event Payload vs Arguments types", payloadTypes, argumentTypes)
		}
	}
	if detailsOmitted := preflightMap(t, payloadProperties["details_omitted"], "train.event details_omitted"); detailsOmitted != nil {
		if detailsOmitted["type"] != "boolean" {
			t.Errorf("train.event details_omitted schema = %v, want boolean", detailsOmitted)
		}
	}
}

func preflightMap(t *testing.T, value any, label string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Errorf("%s = %T, want object", label, value)
		return nil
	}
	return object
}

func preflightSchemaProperties(t *testing.T, schema map[string]any, label string) map[string]any {
	t.Helper()
	if schema == nil {
		return nil
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Errorf("%s has no properties object", label)
		return nil
	}
	return properties
}

func preflightSchemaRequired(t *testing.T, schema map[string]any, label string) []string {
	t.Helper()
	if schema == nil {
		return nil
	}
	raw, ok := schema["required"]
	if !ok {
		return nil
	}
	items, ok := raw.([]any)
	if !ok {
		t.Errorf("%s required = %T, want array", label, raw)
		return nil
	}
	required := make([]string, 0, len(items))
	for _, item := range items {
		name, ok := item.(string)
		if !ok {
			t.Errorf("%s required entry = %T, want string", label, item)
			continue
		}
		required = append(required, name)
	}
	return required
}

func preflightJSONSchemaFromContent(t *testing.T, content map[string]any, label string) map[string]any {
	t.Helper()
	media, ok := content["application/json"].(map[string]any)
	if !ok {
		t.Errorf("%s has no application/json media type", label)
		return nil
	}
	schema, ok := media["schema"].(map[string]any)
	if !ok {
		t.Errorf("%s application/json schema = %T, want object", label, media["schema"])
		return nil
	}
	return schema
}

func preflightStringSlice(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if value, ok := item.(string); ok {
			out = append(out, value)
		}
	}
	return out
}

func preflightKeys(values map[string]any) []string {
	out := make([]string, 0, len(values))
	for key := range values {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

func preflightEqualStrings(t *testing.T, label string, got, want []string) {
	t.Helper()
	gotCopy := slices.Clone(got)
	wantCopy := slices.Clone(want)
	slices.Sort(gotCopy)
	slices.Sort(wantCopy)
	if !slices.Equal(gotCopy, wantCopy) {
		t.Errorf("%s = %v, want %v", label, gotCopy, wantCopy)
	}
}

func intsToStrings(values []int) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, strconv.Itoa(value))
	}
	return out
}
