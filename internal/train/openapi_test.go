package train

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	speedhttp "github.com/vislake/speed/pkg/http"
)

// TestOpenAPIDocumentMatchesGenerated runs the shared OpenAPI byte-for-byte check; contract_files_test.go owns the generated-artifact consistency helpers.
func TestOpenAPIDocumentMatchesGenerated(t *testing.T) {
	assertOpenAPIDocumentMatchesGenerated(t)
}

// TestOpenAPIGenerationIsStable runs the shared OpenAPI generation stability check; contract_files_test.go owns the generated-artifact consistency helpers.
func TestOpenAPIGenerationIsStable(t *testing.T) {
	assertOpenAPIGenerationIsStable(t)
}

// TestOpenAPIDocumentStructure checks the OpenAPI title, version, paths, methods, operation ids, tool export hints and removed event/watch contract absence.
func TestOpenAPIDocumentStructure(t *testing.T) {
	assertOpenAPIDocumentStructure(t, readOpenAPIDocumentMap(t))
}

// TestOpenAPIProjectQueryParameter checks every operation declares the optional project query parameter with the exact description.
func TestOpenAPIProjectQueryParameter(t *testing.T) {
	assertOpenAPIProjectQueryParameter(t, readOpenAPIDocumentMap(t))
}

// TestOpenAPIClosedResponseStatuses checks every operation declares exactly its possible response statuses and media types.
func TestOpenAPIClosedResponseStatuses(t *testing.T) {
	assertOpenAPIClosedResponseStatuses(t, readOpenAPIDocumentMap(t))
}

// TestOpenAPIRetryAfterHeader checks rate-limited 503 responses declare the Retry-After header in the operations and fragment.
func TestOpenAPIRetryAfterHeader(t *testing.T) {
	assertOpenAPIRetryAfterHeader(t, readOpenAPIDocumentMap(t))
}

// TestOpenAPIErrorSchemasCarryExtensions checks that error schemas carry their required base fields and optional extension fields.
func TestOpenAPIErrorSchemasCarryExtensions(t *testing.T) {
	assertOpenAPIErrorSchemas(t, readOpenAPIDocumentMap(t))
}

// TestOpenAPIRequestAndResponseSchemas checks that request and response schemas cover every documented field.
func TestOpenAPIRequestAndResponseSchemas(t *testing.T) {
	assertOpenAPIRequestAndResponseSchemas(t, readOpenAPIDocumentMap(t))
}

// TestOpenAPIPausedStatusUnionSchema checks that the paused schema accepts both false and the pause object.
func TestOpenAPIPausedStatusUnionSchema(t *testing.T) {
	document := readOpenAPIDocumentMap(t)
	component := openAPIComponentSchema(t, document, "PausedStatus")
	oneOf, ok := component["oneOf"].([]any)
	if !ok || len(oneOf) != 2 {
		t.Fatalf("PausedStatus schema oneOf = %#v, want two union branches", component["oneOf"])
	}
	resolved := resolveJSONSchema(t, component)
	assertPausedStatusSchemaValues(t, resolved, "PausedStatus schema")
	if err := resolved.Validate(map[string]any{"since": time.Date(2026, 12, 14, 9, 50, 0, 0, time.UTC).Format(time.RFC3339)}); err == nil {
		t.Error("PausedStatus schema accepts an object without reason")
	}
	for _, value := range []any{PausedStatus{}, PausedStatus{Paused: true, Since: time.Date(2026, 12, 14, 9, 50, 0, 0, time.UTC), Reason: "GitHub incident"}} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshalling PausedStatus: %v", err)
		}
		var instance any
		if err := json.Unmarshal(encoded, &instance); err != nil {
			t.Fatalf("decoding marshalled PausedStatus %s: %v", encoded, err)
		}
		if err := resolved.Validate(instance); err != nil {
			t.Errorf("PausedStatus schema rejects runtime value %s: %v", encoded, err)
		}
	}
}

// TestOpenAPISubmitResponseStateEnum checks that the submit response state enum allows every open segment state.
func TestOpenAPISubmitResponseStateEnum(t *testing.T) {
	document := readOpenAPIDocumentMap(t)
	component := openAPIComponentSchema(t, document, "SubmitResponse")
	required := stringSlice(component["required"])
	positionIndex := slices.Index(required, "position")
	if positionIndex < 0 || !slices.Contains(required, "accepted_at") {
		t.Errorf("SubmitResponse required = %v, want position and accepted_at", required)
	} else if acceptedIndex := slices.Index(required, "accepted_at"); acceptedIndex != positionIndex+1 {
		t.Errorf("SubmitResponse required = %v, want accepted_at immediately after position", required)
	}
	properties, _ := component["properties"].(map[string]any)
	acceptedAtSchema, ok := properties["accepted_at"].(map[string]any)
	if !ok {
		t.Fatalf("SubmitResponse has no accepted_at property: %#v", properties)
	}
	if acceptedAtSchema["format"] != "date-time" || acceptedAtSchema["type"] != "string" {
		t.Errorf("SubmitResponse.accepted_at schema = %#v, want date-time string", acceptedAtSchema)
	}
	if got := acceptedAtSchema["description"]; got != "When the segment was accepted, in UTC." {
		t.Errorf("SubmitResponse.accepted_at description = %#v, want the train.status accepted_at description", got)
	}
	assertSubmitResponseStateSchema(t, component, "SubmitResponse")
}

// TestOpenAPIResourceStatusHostedLimitNullability checks that hosted max_concurrent_jobs is nullable in the schema.
func TestOpenAPIResourceStatusHostedLimitNullability(t *testing.T) {
	document := readOpenAPIDocumentMap(t)
	component := openAPIComponentSchema(t, document, "ResourceStatus")
	properties, _ := component["properties"].(map[string]any)
	maxSchema, ok := properties["max_concurrent_jobs"].(map[string]any)
	if !ok {
		t.Fatalf("ResourceStatus has no max_concurrent_jobs schema: %#v", keysAny(properties))
	}
	if !schemaAllowsTypes(t, maxSchema, "null", "integer") {
		t.Errorf("max_concurrent_jobs schema = %#v, want nullable integer", maxSchema)
	}
	required := stringSlice(component["required"])
	for _, optional := range []string{"online", "busy", "max_concurrent_jobs", "in_progress"} {
		if slices.Contains(required, optional) {
			t.Errorf("ResourceStatus marks %q required across self-hosted and hosted pools", optional)
		}
	}
}

func assertOpenAPIDocumentStructure(t *testing.T, document map[string]any) {
	t.Helper()
	if got := document["openapi"]; got != "3.1.0" {
		t.Errorf("openapi = %v, want 3.1.0", got)
	}
	if trainOpenAPITitle != "devflow" {
		t.Errorf("trainOpenAPITitle = %q, want devflow", trainOpenAPITitle)
	}
	info, _ := document["info"].(map[string]any)
	if info["title"] != trainOpenAPITitle {
		t.Errorf("info.title = %v, want %q", info["title"], trainOpenAPITitle)
	}
	if info["version"] != "v1" {
		t.Errorf("info.version = %v, want v1", info["version"])
	}

	paths, _ := document["paths"].(map[string]any)
	seen := map[string]struct{ method, path string }{}
	for path, rawItem := range paths {
		if strings.Contains(path, "/events") || strings.Contains(path, "/watch") || strings.Contains(path, "/trains/{target}/") {
			t.Errorf("train.json contains removed path %q", path)
		}
		item, _ := rawItem.(map[string]any)
		for method, rawOperation := range item {
			operation, ok := rawOperation.(map[string]any)
			if !ok {
				continue
			}
			id, _ := operation["operationId"].(string)
			if id == "" {
				continue
			}
			if _, duplicate := seen[id]; duplicate {
				t.Errorf("operationId %q appears more than once", id)
			}
			seen[id] = struct{ method, path string }{method: method, path: path}
		}
	}
	if len(seen) != len(trainOperations) {
		t.Errorf("train.json has %d operationIds, want %d", len(seen), len(trainOperations))
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		got, ok := seen[descriptor.ID]
		if !ok {
			t.Errorf("operation %s is missing from train.json", descriptor.ID)
			continue
		}
		if got.method != strings.ToLower(descriptor.Method) {
			t.Errorf("%s method = %s, want %s", descriptor.ID, got.method, strings.ToLower(descriptor.Method))
		}
		if wantPath := openAPIPath(descriptor.Path); got.path != wantPath {
			t.Errorf("%s path = %s, want %s", descriptor.ID, got.path, wantPath)
		}

		operation := operationByID(t, document, descriptor.ID)
		responses, _ := operation["responses"].(map[string]any)
		response, _ := responses["200"].(map[string]any)
		content, _ := response["content"].(map[string]any)
		if got := keysAny(content); !slices.Equal(got, []string{"application/json"}) {
			t.Errorf("%s 200 media types = %v, want [application/json]", descriptor.ID, got)
		}
		wantGone := descriptor.ID == "train.claim" || descriptor.ID == "train.release"
		declaredGone := 0
		for _, response := range descriptor.Responses {
			if response.Status == http.StatusGone {
				declaredGone++
			}
		}
		_, openAPIGone := responses["410"]
		if wantGone {
			if declaredGone != 1 {
				t.Errorf("%s declares %d 410 responses, want 1", descriptor.ID, declaredGone)
			}
			if !openAPIGone {
				t.Errorf("%s OpenAPI lacks 410 response", descriptor.ID)
			}
		} else {
			if declaredGone != 0 {
				t.Errorf("%s declares unexpected 410 responses", descriptor.ID)
			}
			if openAPIGone {
				t.Errorf("%s OpenAPI declares unexpected 410 response", descriptor.ID)
			}
		}
		for status, rawResponse := range responses {
			response, _ := rawResponse.(map[string]any)
			content, _ := response["content"].(map[string]any)
			if _, ok := content["text/event-stream"]; ok {
				t.Errorf("%s %s declares removed event stream media", descriptor.ID, status)
			}
		}
		extension, hasExtension := operation["x-speed-mcp"]
		if !hasExtension {
			t.Errorf("%s operation lacks x-speed-mcp, want an MCP export", descriptor.ID)
		} else {
			extensionObject, _ := extension.(map[string]any)
			servers, _ := extensionObject["servers"].([]any)
			if !slices.Equal(servers, []any{"devflow"}) {
				t.Errorf("%s x-speed-mcp servers = %v, want [devflow]", descriptor.ID, servers)
			}
		}

		if descriptor.Request != nil {
			requestBody, _ := operation["requestBody"].(map[string]any)
			if requestBody == nil || requestBody["required"] != true {
				t.Errorf("%s requestBody = %#v, want a required body", descriptor.ID, requestBody)
			}
		} else if _, hasBody := operation["requestBody"]; hasBody {
			t.Errorf("%s declares a requestBody without a body request", descriptor.ID)
		}
	}

	if _, ok := openAPISchemas(t, document)["Problem"]; !ok {
		t.Errorf("train.json has no shared Problem schema")
	}
	assertNoRemovedContractTokens(t, "OpenAPI document", document)
}

func assertOpenAPIProjectQueryParameter(t *testing.T, document map[string]any) {
	t.Helper()
	for _, declared := range trainOperations {
		expected := declared.Descriptor()
		operation := operationByID(t, document, expected.ID)
		parameters, _ := operation["parameters"].([]any)
		var project map[string]any
		for _, rawParameter := range parameters {
			parameter, _ := rawParameter.(map[string]any)
			if parameter["name"] == "project" && parameter["in"] == "query" {
				project = parameter
				break
			}
		}
		if project == nil {
			t.Errorf("%s has no project query parameter", expected.ID)
			continue
		}
		if required, _ := project["required"].(bool); required {
			t.Errorf("%s project query parameter is required, want optional", expected.ID)
		}
		if got, _ := project["description"].(string); got != contractFixtureProjectDescription {
			t.Errorf("%s project description = %q, want %q", expected.ID, got, contractFixtureProjectDescription)
		}
		schema, _ := project["schema"].(map[string]any)
		if schema["type"] != "string" {
			t.Errorf("%s project schema = %#v, want string", expected.ID, schema)
		}
	}
}

func assertOpenAPIClosedResponseStatuses(t *testing.T, document map[string]any) {
	t.Helper()
	if len(contractFixtureOperations) != len(trainOperations) {
		t.Fatalf("expected status fixture has %d operations, trainOperations has %d", len(contractFixtureOperations), len(trainOperations))
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		fixture := contractOperationFixtureByID(t, descriptor.ID)
		operation := operationByID(t, document, descriptor.ID)
		responses, _ := operation["responses"].(map[string]any)
		gotOpenAPI := keysAny(responses)
		wantOpenAPI := append([]string(nil), fixture.OpenAPIStatuses...)
		slices.Sort(wantOpenAPI)
		if !slices.Equal(gotOpenAPI, wantOpenAPI) {
			t.Errorf("%s OpenAPI statuses = %v, want %v", descriptor.ID, gotOpenAPI, wantOpenAPI)
		}

		wantDeclared := append([]string(nil), fixture.OpenAPIStatuses...)
		if descriptor.Request != nil {
			wantDeclared = slices.DeleteFunc(wantDeclared, func(status string) bool { return status == "413" })
		}
		slices.Sort(wantDeclared)
		var wantFixtureDeclared []string
		for _, status := range fixture.DeclaredStatuses {
			wantFixtureDeclared = append(wantFixtureDeclared, fmt.Sprintf("%d", status))
		}
		slices.Sort(wantFixtureDeclared)
		if !slices.Equal(wantFixtureDeclared, wantDeclared) {
			t.Errorf("%s declared status fixture = %v, want %v", descriptor.ID, wantFixtureDeclared, wantDeclared)
		}

		var gotDeclared []string
		wantProblemType := operationInvalidArgumentProblemType(descriptor.ID)
		for _, response := range descriptor.Responses {
			gotDeclared = append(gotDeclared, fmt.Sprintf("%d", response.Status))
			if response.Status == http.StatusBadRequest && response.ProblemType != wantProblemType {
				t.Errorf("%s 400 problem type = %q, want %q", descriptor.ID, response.ProblemType, wantProblemType)
			}
			if response.Status != http.StatusBadRequest && response.ProblemType != "" {
				t.Errorf("%s %d problem type = %q, want empty", descriptor.ID, response.Status, response.ProblemType)
			}
		}
		slices.Sort(gotDeclared)
		if !slices.Equal(gotDeclared, wantDeclared) {
			t.Errorf("%s declared statuses = %v, want %v", descriptor.ID, gotDeclared, wantDeclared)
		}

		for status, rawResponse := range responses {
			response, _ := rawResponse.(map[string]any)
			content, _ := response["content"].(map[string]any)
			mediaTypes := keysAny(content)
			if status == "200" {
				wantMedia := []string{fixture.SuccessMediaType}
				if !slices.Equal(mediaTypes, wantMedia) {
					t.Errorf("%s %s media types = %v, want %v", descriptor.ID, status, mediaTypes, wantMedia)
				}
				continue
			}
			if !slices.Equal(mediaTypes, []string{"application/problem+json"}) {
				t.Errorf("%s %s media types = %v, want [application/problem+json]", descriptor.ID, status, mediaTypes)
			}
		}
	}
}

func assertOpenAPIRetryAfterHeader(t *testing.T, document map[string]any) {
	t.Helper()
	foundRateLimited := 0
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		fixture := contractOperationFixtureByID(t, descriptor.ID)
		wantRateLimited := fixture.RateLimited
		if contractFixtureRateLimitedOperations[descriptor.ID] != wantRateLimited {
			t.Errorf("%s RateLimited fixture = %v, want %v", descriptor.ID, wantRateLimited, contractFixtureRateLimitedOperations[descriptor.ID])
		}
		operation := operationByID(t, document, descriptor.ID)
		responses, _ := operation["responses"].(map[string]any)
		var serviceUnavailable *speedhttp.Response
		for i := range descriptor.Responses {
			response := &descriptor.Responses[i]
			hasRetryAfter := false
			for _, header := range response.Headers {
				if header.Name != "Retry-After" {
					continue
				}
				hasRetryAfter = true
				if strings.TrimSpace(header.Description) == "" || !strings.Contains(header.Description, "rate limit") {
					t.Errorf("%s %d Retry-After header description = %q, want it specific to the rate limit", descriptor.ID, response.Status, header.Description)
				}
			}
			if response.Status == http.StatusServiceUnavailable {
				serviceUnavailable = response
				if !strings.Contains(response.Description, "stopping") {
					t.Errorf("%s 503 description = %q, want it to cover stopping", descriptor.ID, response.Description)
				}
				if wantRateLimited && !hasRetryAfter {
					t.Errorf("%s 503 response does not declare Retry-After", descriptor.ID)
				}
				if !wantRateLimited && hasRetryAfter {
					t.Errorf("%s 503 response declares Retry-After, want only rate-limited operations", descriptor.ID)
				}
				continue
			}
			if hasRetryAfter {
				t.Errorf("%s %d response declares Retry-After, want only on 503", descriptor.ID, response.Status)
			}
		}
		for status, rawResponse := range responses {
			response, _ := rawResponse.(map[string]any)
			headers, _ := response["headers"].(map[string]any)
			_, hasRetryAfter := headers["Retry-After"]
			if status == "503" && wantRateLimited {
				if !hasRetryAfter {
					t.Errorf("%s OpenAPI 503 response lacks Retry-After", descriptor.ID)
				}
				continue
			}
			if hasRetryAfter {
				t.Errorf("%s OpenAPI %s response declares Retry-After, want only on rate-limited 503", descriptor.ID, status)
			}
		}
		if serviceUnavailable == nil {
			t.Errorf("%s does not declare a 503 response", descriptor.ID)
			continue
		}
		raw503, ok := responses["503"].(map[string]any)
		if !ok {
			t.Errorf("%s OpenAPI has no 503 response", descriptor.ID)
			continue
		}
		if description, _ := raw503["description"].(string); !strings.Contains(description, "stopping") {
			t.Errorf("%s OpenAPI 503 description = %q, want it to cover stopping", descriptor.ID, description)
		}
		if !wantRateLimited {
			continue
		}
		foundRateLimited++
		headers, _ := raw503["headers"].(map[string]any)
		retryAfter, ok := headers["Retry-After"].(map[string]any)
		if !ok {
			t.Errorf("%s OpenAPI 503 response has no Retry-After header", descriptor.ID)
			continue
		}
		if description, _ := retryAfter["description"].(string); strings.TrimSpace(description) == "" || !strings.Contains(description, "rate limit") {
			t.Errorf("%s OpenAPI Retry-After header description = %q, want it specific to the rate limit", descriptor.ID, description)
		}
		schema, _ := retryAfter["schema"].(map[string]any)
		if schema["type"] != "string" {
			t.Errorf("%s OpenAPI Retry-After schema = %#v, want string", descriptor.ID, schema)
		}
	}
	if foundRateLimited != len(contractFixtureRateLimitedOperations) {
		t.Errorf("found %d rate-limited operations, want %d", foundRateLimited, len(contractFixtureRateLimitedOperations))
	}
}

func assertOpenAPIErrorSchemas(t *testing.T, document map[string]any) {
	t.Helper()
	schemas := openAPISchemas(t, document)
	for _, body := range contractFixtureErrorBodies {
		schema, ok := schemas[body.Name].(map[string]any)
		if !ok {
			t.Errorf("component schema %q is missing", body.Name)
			continue
		}
		properties, _ := schema["properties"].(map[string]any)
		for _, field := range append(append([]string(nil), contractFixtureProblemFields...), body.ExtensionFields...) {
			if _, ok := properties[field]; !ok {
				t.Errorf("%s lacks property %q", body.Name, field)
			}
		}
		required := stringSlice(schema["required"])
		for _, field := range contractFixtureProblemRequired {
			if !slices.Contains(required, field) {
				t.Errorf("%s required = %v, want %q required", body.Name, required, field)
			}
		}
		for _, field := range body.ExtensionFields {
			if slices.Contains(required, field) {
				t.Errorf("%s marks extension %q required", body.Name, field)
			}
		}
	}
}

func assertOpenAPIComponentSchemas(t *testing.T, document map[string]any) {
	t.Helper()
	schemas := openAPISchemas(t, document)
	for _, name := range contractFixtureComponentSchemas {
		if _, ok := schemas[name]; !ok {
			t.Errorf("train.json lacks component schema %q", name)
		}
	}
	for _, fixture := range contractFixtureComponentSchemasByType {
		raw, ok := schemas[fixture.Name].(map[string]any)
		if !ok {
			t.Errorf("component schema %q is missing", fixture.Name)
			continue
		}
		properties, _ := raw["properties"].(map[string]any)
		gotProperties := keysAny(properties)
		wantProperties := append([]string(nil), fixture.Properties...)
		slices.Sort(wantProperties)
		if !slices.Equal(gotProperties, wantProperties) {
			t.Errorf("component schema %q properties = %v, want %v", fixture.Name, gotProperties, wantProperties)
		}
		gotRequired := stringSlice(raw["required"])
		slices.Sort(gotRequired)
		wantRequired := append([]string(nil), fixture.RequiredFields...)
		slices.Sort(wantRequired)
		if !slices.Equal(gotRequired, wantRequired) {
			t.Errorf("component schema %q required = %v, want %v", fixture.Name, gotRequired, wantRequired)
		}
	}
}

func assertOpenAPIResponseRefs(t *testing.T, document map[string]any) {
	t.Helper()
	for _, fixture := range contractFixtureOperations {
		operation := operationByID(t, document, fixture.ID)
		responses, _ := operation["responses"].(map[string]any)
		var statuses []string
		for status := range responses {
			statuses = append(statuses, status)
		}
		slices.Sort(statuses)
		var wantStatuses []string
		for status := range fixture.ResponseRefs {
			wantStatuses = append(wantStatuses, status)
		}
		slices.Sort(wantStatuses)
		if !slices.Equal(statuses, wantStatuses) {
			t.Errorf("%s response statuses with schema refs = %v, want %v", fixture.ID, statuses, wantStatuses)
		}
		for _, status := range statuses {
			wantRef := fixture.ResponseRefs[status]
			rawResponse, ok := responses[status].(map[string]any)
			if !ok {
				t.Errorf("%s has no %s response", fixture.ID, status)
				continue
			}
			if gotRef := responseSchemaRef(t, rawResponse); gotRef != wantRef {
				t.Errorf("%s %s response references %q, want %q", fixture.ID, status, gotRef, wantRef)
			}
		}
	}
}

func assertOpenAPIRequestAndResponseSchemas(t *testing.T, document map[string]any) {
	t.Helper()
	assertOpenAPIComponentSchemas(t, document)
	schemas := openAPISchemas(t, document)

	for _, schemaName := range []string{"ReportLanded", "ReportVoided"} {
		raw, ok := schemas[schemaName].(map[string]any)
		if !ok {
			continue
		}
		if required := stringSlice(raw["required"]); !slices.Contains(required, "tag") {
			t.Errorf("component schema %q required = %v, want tag required", schemaName, required)
		}
		properties, _ := raw["properties"].(map[string]any)
		tagSchema, _ := properties["tag"].(map[string]any)
		if tagSchema["type"] != "string" {
			t.Errorf("component schema %q tag type = %v, want string", schemaName, tagSchema["type"])
		}
		description, _ := tagSchema["description"].(string)
		for _, needle := range contractFixtureReportTagDescriptionNeedles[schemaName] {
			if !strings.Contains(description, needle) {
				t.Errorf("component schema %q tag description = %q, want it to mention %q", schemaName, description, needle)
			}
		}
	}

	statusComponent := openAPIComponentSchema(t, document, "StatusResponse")
	statusProperties, _ := statusComponent["properties"].(map[string]any)
	observedAtSchema, _ := statusProperties["observed_at"].(map[string]any)
	observedAtDescription, _ := observedAtSchema["description"].(string)
	for _, needle := range contractFixtureObservedAtNeedles {
		if !strings.Contains(observedAtDescription, needle) {
			t.Errorf("StatusResponse.observed_at description = %q, want it to mention %q", observedAtDescription, needle)
		}
	}
	for _, name := range contractFixturePublicCursorSchemas {
		properties, _ := openAPIComponentSchema(t, document, name)["properties"].(map[string]any)
		if _, ok := properties["cursor"]; ok {
			t.Errorf("%s exposes public cursor property", name)
		}
	}
	segmentResponse := openAPIComponentSchema(t, document, "SegmentResponse")
	segmentResponseProperties, _ := segmentResponse["properties"].(map[string]any)
	segmentStateSchema, _ := segmentResponseProperties["state"].(map[string]any)
	gotSegmentResponseStates := stringSlice(segmentStateSchema["enum"])
	slices.Sort(gotSegmentResponseStates)
	wantSegmentResponseStates := append([]string(nil), contractFixtureSegmentResponseState...)
	slices.Sort(wantSegmentResponseStates)
	if !slices.Equal(gotSegmentResponseStates, wantSegmentResponseStates) {
		t.Errorf("SegmentResponse state enum = %v, want %v", gotSegmentResponseStates, wantSegmentResponseStates)
	}
	segmentResponseRequired := stringSlice(segmentResponse["required"])
	for _, optional := range contractFixtureSegmentOptional {
		if _, ok := segmentResponseProperties[optional]; !ok {
			t.Errorf("SegmentResponse lacks optional property %q", optional)
		}
		if slices.Contains(segmentResponseRequired, optional) {
			t.Errorf("SegmentResponse marks conditional property %q required", optional)
		}
	}
	if landedAtSchema, _ := segmentResponseProperties["landed_at"].(map[string]any); landedAtSchema["format"] != "date-time" || landedAtSchema["type"] != "string" {
		t.Errorf("SegmentResponse.landed_at schema = %#v, want date-time string", landedAtSchema)
	}
	if voidedSchema, _ := segmentResponseProperties["voided"].(map[string]any); voidedSchema["$ref"] != "#/components/schemas/SegmentVoided" {
		t.Errorf("SegmentResponse.voided schema = %#v, want SegmentVoided reference", voidedSchema)
	}
	if failureSchema, _ := segmentResponseProperties["failure"].(map[string]any); failureSchema["$ref"] != "#/components/schemas/FailureEvidence" {
		t.Errorf("SegmentResponse.failure schema = %#v, want FailureEvidence reference", failureSchema)
	}

	for _, fixture := range contractFixtureOperations {
		operation := operationByID(t, document, fixture.ID)
		requestBody, hasBody := operation["requestBody"].(map[string]any)
		if !fixture.HasRequestBody {
			if hasBody {
				t.Errorf("%s declares a requestBody without one", fixture.ID)
			}
			continue
		}
		if !hasBody {
			t.Errorf("%s has no requestBody", fixture.ID)
			continue
		}
		if requestBody["required"] != fixture.RequestBodyRequired {
			t.Errorf("%s requestBody required = %v, want %v", fixture.ID, requestBody["required"], fixture.RequestBodyRequired)
		}
		content, _ := requestBody["content"].(map[string]any)
		if got := keysAny(content); !slices.Equal(got, []string{"application/json"}) {
			t.Errorf("%s request body media types = %v, want [application/json]", fixture.ID, got)
		}
		schema := inlineSchemaFromContent(t, requestBody["content"])
		if schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Errorf("%s request body schema = %v, want closed object", fixture.ID, schema)
		}
		properties, _ := schema["properties"].(map[string]any)
		gotProperties := keysAny(properties)
		wantProperties := append([]string(nil), fixture.BodyProps...)
		slices.Sort(wantProperties)
		if !slices.Equal(gotProperties, wantProperties) {
			t.Errorf("%s request properties = %v, want %v", fixture.ID, gotProperties, wantProperties)
		}
		if slices.Contains(gotProperties, "project") {
			t.Errorf("%s request properties include project", fixture.ID)
		}
		required := stringSlice(schema["required"])
		slices.Sort(required)
		wantRequired := append([]string(nil), fixture.BodyRequired...)
		slices.Sort(wantRequired)
		if !slices.Equal(required, wantRequired) {
			t.Errorf("%s request required = %v, want %v", fixture.ID, required, wantRequired)
		}
	}

	for _, fixture := range contractFixtureOperations {
		operation := operationByID(t, document, fixture.ID)
		var pathNames, queryNames []string
		parameters, _ := operation["parameters"].([]any)
		for _, rawParameter := range parameters {
			parameter, _ := rawParameter.(map[string]any)
			name, _ := parameter["name"].(string)
			switch parameter["in"] {
			case "path":
				pathNames = append(pathNames, name)
				if parameter["required"] != true {
					t.Errorf("%s path parameter %q is not required", fixture.ID, name)
				}
			case "query":
				queryNames = append(queryNames, name)
				if name == "project" {
					if required, _ := parameter["required"].(bool); required {
						t.Errorf("%s project query parameter is required, want optional", fixture.ID)
					}
				}
			}
		}
		slices.Sort(pathNames)
		slices.Sort(queryNames)
		wantPath := append([]string(nil), fixture.PathParams...)
		wantQuery := append([]string(nil), fixture.QueryParams...)
		slices.Sort(wantPath)
		slices.Sort(wantQuery)
		if !slices.Equal(pathNames, wantPath) {
			t.Errorf("%s path parameters = %v, want %v", fixture.ID, pathNames, wantPath)
		}
		if !slices.Equal(queryNames, wantQuery) {
			t.Errorf("%s query parameters = %v, want %v", fixture.ID, queryNames, wantQuery)
		}
	}

	assertOpenAPIResponseRefs(t, document)
}

func assertSubmitResponseStateSchema(t *testing.T, schema map[string]any, label string) {
	t.Helper()
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("%s has no properties: %#v", label, schema)
	}
	stateSchema, ok := properties["state"].(map[string]any)
	if !ok {
		t.Fatalf("%s has no state property: %#v", label, properties)
	}
	enum := stringSlice(stateSchema["enum"])
	want := append([]string(nil), contractFixtureSubmitStates...)
	slices.Sort(enum)
	slices.Sort(want)
	if !slices.Equal(enum, want) {
		t.Errorf("%s state enum = %v, want %v", label, stringSlice(stateSchema["enum"]), contractFixtureSubmitStates)
	}
	resolved := resolveJSONSchema(t, schema)
	for _, state := range contractFixtureSubmitStates {
		doc := map[string]any{
			"segment_id":      float64(1),
			"state":           state,
			"position":        float64(1),
			"accepted_at":     "2026-12-14T09:00:00Z",
			"voided_segments": []any{},
		}
		if err := resolved.Validate(doc); err != nil {
			t.Errorf("%s schema rejects state %q: %v", label, state, err)
		}
	}
	bad := map[string]any{
		"segment_id":      float64(1),
		"state":           "voided",
		"position":        float64(1),
		"accepted_at":     "2026-12-14T09:00:00Z",
		"voided_segments": []any{},
	}
	if err := resolved.Validate(bad); err == nil {
		t.Errorf("%s schema accepts state voided", label)
	}
}

func assertPausedStatusSchemaValues(t *testing.T, resolved *jsonschema.Resolved, label string) {
	t.Helper()
	if err := resolved.Validate(false); err != nil {
		t.Errorf("%s rejects false: %v", label, err)
	}
	paused := map[string]any{
		"since":  "2026-12-14T09:50:00Z",
		"reason": "GitHub incident",
	}
	if err := resolved.Validate(paused); err != nil {
		t.Errorf("%s rejects pause object: %v", label, err)
	}
	if err := resolved.Validate(true); err == nil {
		t.Errorf("%s accepts true, want only false or an object", label)
	}
}

func contractOperationFixtureByID(t *testing.T, id string) contractOperationFixture {
	t.Helper()
	for _, fixture := range contractFixtureOperations {
		if fixture.ID == id {
			return fixture
		}
	}
	t.Fatalf("operation fixture %q is missing", id)
	return contractOperationFixture{}
}

func readOpenAPIDocumentMap(t *testing.T) map[string]any {
	t.Helper()
	return decodeOpenAPIDocument(t, readOpenAPIDocument(t))
}

func generatedOpenAPIDocumentMap(t *testing.T) map[string]any {
	t.Helper()
	raw, err := generateOpenAPIDocument()
	if err != nil {
		t.Fatalf("generating the OpenAPI fragment: %v", err)
	}
	return decodeOpenAPIDocument(t, raw)
}

func decodeOpenAPIDocument(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding train.json: %v", err)
	}
	return document
}

func openAPISchemas(t *testing.T, document map[string]any) map[string]any {
	t.Helper()
	components, _ := document["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	if schemas == nil {
		t.Fatal("train.json has no components.schemas")
	}
	return schemas
}

func inlineSchemaFromContent(t *testing.T, raw any) map[string]any {
	t.Helper()
	content, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("content is %T, want object", raw)
	}
	media, ok := content["application/json"].(map[string]any)
	if !ok {
		t.Fatalf("content %v has no application/json media type", keysAny(content))
	}
	schema, ok := media["schema"].(map[string]any)
	if !ok {
		t.Fatalf("application/json schema is %T, want object", media["schema"])
	}
	return schema
}

func responseSchemaRef(t *testing.T, response map[string]any) string {
	t.Helper()
	content, _ := response["content"].(map[string]any)
	for _, mediaType := range keysAny(content) {
		if mediaType != "application/json" && mediaType != "application/problem+json" {
			continue
		}
		media, _ := content[mediaType].(map[string]any)
		schema, _ := media["schema"].(map[string]any)
		ref, _ := schema["$ref"].(string)
		if name, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok {
			return name
		}
	}
	t.Fatalf("response has no component schema reference: %v", response)
	return ""
}

func readOpenAPIDocument(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("openapi/train.json")
	if err != nil {
		t.Fatalf("reading openapi/train.json: %v", err)
	}
	return raw
}

func operationAt(t *testing.T, document map[string]any, method, path string) map[string]any {
	t.Helper()
	paths, _ := document["paths"].(map[string]any)
	item, ok := paths[path].(map[string]any)
	if !ok {
		t.Fatalf("path %q is missing from train.json", path)
	}
	operation, ok := item[method].(map[string]any)
	if !ok {
		t.Fatalf("%s %s is missing from train.json", method, path)
	}
	return operation
}

func operationByID(t *testing.T, document map[string]any, id string) map[string]any {
	t.Helper()
	paths, _ := document["paths"].(map[string]any)
	for _, rawItem := range paths {
		item, _ := rawItem.(map[string]any)
		for _, rawOperation := range item {
			operation, ok := rawOperation.(map[string]any)
			if ok && operation["operationId"] == id {
				return operation
			}
		}
	}
	t.Fatalf("operation %s is missing from train.json", id)
	return nil
}

func stringSlice(raw any) []string {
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

func openAPIComponentSchema(t *testing.T, document map[string]any, name string) map[string]any {
	t.Helper()
	component, ok := openAPISchemas(t, document)[name].(map[string]any)
	if !ok {
		t.Fatalf("component schema %q is missing", name)
	}
	return component
}

func resolveJSONSchema(t *testing.T, schema map[string]any) *jsonschema.Resolved {
	t.Helper()
	encoded, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshaling schema: %v", err)
	}
	var value jsonschema.Schema
	if err = json.Unmarshal(encoded, &value); err != nil {
		t.Fatalf("decoding schema %s: %v", encoded, err)
	}
	resolved, err := value.Resolve(nil)
	if err != nil {
		t.Fatalf("resolving schema %s: %v", encoded, err)
	}
	return resolved
}

func schemaAllowsTypes(t *testing.T, schema map[string]any, want ...string) bool {
	t.Helper()
	var got []string
	switch typ := schema["type"].(type) {
	case string:
		got = []string{typ}
	case []any:
		for _, item := range typ {
			name, ok := item.(string)
			if !ok {
				t.Fatalf("schema type item is %T, want string", item)
			}
			got = append(got, name)
		}
	default:
		return false
	}
	wantCopy := append([]string(nil), want...)
	slices.Sort(got)
	slices.Sort(wantCopy)
	return slices.Equal(got, wantCopy)
}

var removedContractTokens = []string{"train.events", "train.watch", "train.event", "EventsResponse", "latest cursor", "text/event-stream"}

func assertNoRemovedContractTokens(t *testing.T, label string, value any) {
	t.Helper()
	switch typed := value.(type) {
	case []byte:
		text := string(typed)
		if strings.Contains(text, `"cursor":`) {
			t.Errorf("%s contains a public cursor property", label)
		}
		for _, token := range removedContractTokens {
			if strings.Contains(text, token) {
				t.Errorf("%s contains removed contract token %q", label, token)
			}
		}
	case map[string]any:
		for key, child := range typed {
			if key == "cursor" {
				t.Errorf("%s contains a public cursor property", label)
			}
			assertNoRemovedContractTokens(t, label, child)
		}
	case []any:
		for _, child := range typed {
			assertNoRemovedContractTokens(t, label, child)
		}
	case string:
		for _, token := range removedContractTokens {
			if strings.Contains(typed, token) {
				t.Errorf("%s contains removed contract token %q", label, token)
			}
		}
	}
}

func openAPIPath(path string) string {
	var out []byte
	for i := 0; i < len(path); i++ {
		if path[i] == ':' {
			out = append(out, '{')
			for i+1 < len(path) && path[i+1] != '/' {
				i++
				out = append(out, path[i])
			}
			out = append(out, '}')
			continue
		}
		out = append(out, path[i])
	}
	return string(out)
}
