package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
)

func eventsModuleResources(t *testing.T) (speedhttp.Operations, []speedhttp.Spec) {
	t.Helper()
	m := Module(Options{})
	var operations speedhttp.Operations
	var specs []speedhttp.Spec
	for _, resource := range m.Resources {
		switch value := resource.(type) {
		case speedhttp.Operations:
			operations = append(operations, value...)
		case speedhttp.Spec:
			specs = append(specs, value)
		}
	}
	return operations, specs
}

func operationByID(t *testing.T, operations speedhttp.Operations, id string) speedhttp.Declared {
	t.Helper()
	for _, operation := range operations {
		if operation.Descriptor().ID == id {
			return operation
		}
	}
	t.Fatalf("operations %v have no operation %q", operations, id)
	return nil
}

func generateOpenAPIForOperation(t *testing.T, operation speedhttp.Declared) []byte {
	t.Helper()
	raw, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{operation})
	if err != nil {
		t.Fatalf("generating the %s fragment: %v", operation.Descriptor().ID, err)
	}
	return raw
}

func decodeOpenAPI(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding the generated fragment: %v", err)
	}
	return document
}

func eventsGeneratedOpenAPI(t *testing.T) map[string]any {
	t.Helper()
	operations, _ := eventsModuleResources(t)
	events := operationByID(t, operations, eventsOperationID)
	return decodeOpenAPI(t, generateOpenAPIForOperation(t, events))
}

func eventsOpenAPIObject(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s = %#v, want a JSON object", what, value)
	}
	return object
}

func eventsOpenAPIRequired(t *testing.T, schema map[string]any, what string) []string {
	t.Helper()
	rawRequired, ok := schema["required"].([]any)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(rawRequired))
	for _, value := range rawRequired {
		name, ok := value.(string)
		if !ok {
			t.Fatalf("%s required entry = %#v, want a string", what, value)
		}
		names = append(names, name)
	}
	return names
}

func eventsResolveSchema(t *testing.T, document map[string]any, schema map[string]any) map[string]any {
	t.Helper()
	for range 8 {
		ref, ok := schema["$ref"].(string)
		if !ok {
			return schema
		}
		name, ok := strings.CutPrefix(ref, "#/components/schemas/")
		if !ok {
			t.Fatalf("schema reference %q is not a component schema", ref)
		}
		components := eventsOpenAPIObject(t, document["components"], "components")
		schemas := eventsOpenAPIObject(t, components["schemas"], "components.schemas")
		schema = eventsOpenAPIObject(t, schemas[name], "schema "+name)
	}
	t.Fatalf("schema reference chain did not terminate")
	return nil
}

func eventsSchemaAllowsNull(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		if nullable, ok := typed["nullable"].(bool); ok && nullable {
			return true
		}
		switch kind := typed["type"].(type) {
		case string:
			if kind == "null" {
				return true
			}
		case []any:
			if slices.Contains(kind, any("null")) {
				return true
			}
		}
		for _, key := range []string{"anyOf", "oneOf"} {
			items, _ := typed[key].([]any)
			for _, item := range items {
				if eventsSchemaAllowsNull(item) {
					return true
				}
			}
		}
		return false
	case []any:
		for _, item := range typed {
			if eventsSchemaAllowsNull(item) {
				return true
			}
		}
	}
	return false
}

// TestOpenAPIFragmentMatchesDeclaration checks that the generated notify.events
// fragment matches the operation declaration and the committed document, and
// that the removed notify.list fragment is gone.
func TestOpenAPIFragmentMatchesDeclaration(t *testing.T) {
	t.Parallel()
	operations, specs := eventsModuleResources(t)
	if len(operations) != 2 {
		t.Fatalf("module declares %d operations, want 2", len(operations))
	}
	eventsOperation := operationByID(t, operations, eventsOperationID)
	stateOperation := operationByID(t, operations, stateOperationID)
	events := eventsOperation.Descriptor()
	if events.Method != http.MethodGet || events.Path != eventsPath {
		t.Errorf("operation = %s %s %s, want %s %s notify.events",
			events.Method, events.Path, events.ID,
			http.MethodGet, eventsPath)
	}
	goneCount := 0
	for _, response := range events.Responses {
		if response.Status != http.StatusGone {
			continue
		}
		goneCount++
		if response.Description != "The identifier was taken over by another session, or the cursor has expired" {
			t.Errorf("operation %s 410 description = %q, want the generic 410 description", events.ID, response.Description)
		}
		if response.ProblemType != "" {
			t.Errorf("operation %s 410 ProblemType = %q, want empty", events.ID, response.ProblemType)
		}
	}
	if goneCount != 1 {
		t.Errorf("operation %s declares %d 410 responses, want 1", events.ID, goneCount)
	}
	if len(specs) != 2 {
		t.Fatalf("module declares %d specs, want 2", len(specs))
	}
	for _, spec := range specs {
		if spec.Endpoint != apiEndpoint || spec.Prefix != "api" || spec.Version != "v1" {
			t.Errorf("spec endpoint/prefix/version = %q/%q/%q, want %q/%q/%q",
				spec.Endpoint, spec.Prefix, spec.Version, apiEndpoint, "api", "v1")
		}
		if spec.Scope != "" {
			t.Errorf("spec scope = %q, want empty", spec.Scope)
		}
	}

	eventsGenerated := generateOpenAPIForOperation(t, eventsOperation)
	stateGenerated := generateOpenAPIForOperation(t, stateOperation)
	eventsName := filepath.Join("openapi", "notify_events.json")
	stateName := filepath.Join("openapi", "notify_state.json")
	if os.Getenv("UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(eventsName), 0o755); err != nil {
			t.Fatalf("creating openapi directory: %v", err)
		}
		if err := os.WriteFile(eventsName, eventsGenerated, 0o644); err != nil {
			t.Fatalf("writing %s: %v", eventsName, err)
		}
		if err := os.WriteFile(stateName, stateGenerated, 0o644); err != nil {
			t.Fatalf("writing %s: %v", stateName, err)
		}
		return
	}
	for _, tc := range []struct {
		name      string
		generated []byte
	}{
		{name: eventsName, generated: eventsGenerated},
		{name: stateName, generated: stateGenerated},
	} {
		onDisk, err := os.ReadFile(tc.name)
		if err != nil {
			t.Fatalf("reading %s: %v (run UPDATE=1 to generate)", tc.name, err)
		}
		if !bytes.Equal(onDisk, tc.generated) {
			t.Errorf("%s differs from the generated fragment; run UPDATE=1 to regenerate", tc.name)
		}
		embeddedCount := 0
		for _, spec := range specs {
			if bytes.Equal(spec.Document, tc.generated) {
				embeddedCount++
			}
		}
		if embeddedCount != 1 {
			t.Errorf("%d embedded specs match %s, want 1", embeddedCount, tc.name)
		}
	}
	oldName := filepath.Join("openapi", "notify_list.json")
	if _, err := os.Stat(oldName); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("removed fragment %s still exists (err = %v)", oldName, err)
	}
}

// TestNotifyStateOpenAPIFragment checks the notify.state fragment: the path,
// method, operationId, absence of parameters, 200 JSON response, 410 error
// declaration, required session output and absence of x-speed-mcp.
func TestNotifyStateOpenAPIFragment(t *testing.T) {
	t.Parallel()
	operations, specs := eventsModuleResources(t)
	stateOperation := operationByID(t, operations, stateOperationID)
	generated := generateOpenAPIForOperation(t, stateOperation)
	document := decodeOpenAPI(t, generated)

	paths := eventsOpenAPIObject(t, document["paths"], "paths")
	if _, ok := paths["/notify/events"]; ok {
		t.Errorf("notify.state fragment contains /notify/events")
	}
	pathItem := eventsOpenAPIObject(t, paths[statePath], "paths[/notify/state]")
	get := eventsOpenAPIObject(t, pathItem["get"], "GET /notify/state")
	if get["operationId"] != stateOperationID {
		t.Errorf("operationId = %v, want %q", get["operationId"], stateOperationID)
	}
	if summary, _ := get["summary"].(string); summary == "" {
		t.Error("summary is empty, want an English summary")
	}
	description, _ := get["description"].(string)
	if description == "" {
		t.Error("description is empty, want an English description")
	}
	if !strings.Contains(description, "Read-only") || !strings.Contains(description, "session") {
		t.Errorf("description = %q, want a read-only session guard description", description)
	}
	if parameters, ok := get["parameters"]; ok && parameters != nil {
		t.Errorf("parameters = %#v, want none", parameters)
	}
	if _, ok := get["requestBody"]; ok {
		t.Errorf("requestBody = %#v, want none", get["requestBody"])
	}
	if _, ok := get[speedhttp.ToolExtensionKey]; ok {
		t.Errorf("%s is present, want notify.state not exported as an MCP tool", speedhttp.ToolExtensionKey)
	}

	responses := eventsOpenAPIObject(t, get["responses"], "responses")
	success := eventsOpenAPIObject(t, responses["200"], "200 response")
	content := eventsOpenAPIObject(t, success["content"], "200 content")
	media := eventsOpenAPIObject(t, content["application/json"], "200 application/json")
	responseSchema := eventsResolveSchema(t, document,
		eventsOpenAPIObject(t, media["schema"], "200 schema"))
	properties := eventsOpenAPIObject(t, responseSchema["properties"], "output properties")
	sessionProperty, ok := properties["session"]
	if !ok {
		t.Fatalf("output properties %v have no session", properties)
	}
	sessionSchema := eventsOpenAPIObject(t, sessionProperty, "session schema")
	if sessionSchema["type"] != "string" {
		t.Errorf("session schema type = %v, want string", sessionSchema["type"])
	}
	if eventsSchemaAllowsNull(sessionSchema) {
		t.Errorf("session schema allows null: %v", sessionSchema)
	}
	if required := eventsOpenAPIRequired(t, responseSchema, "output schema"); !slices.Contains(required, "session") {
		t.Errorf("required = %v, want session required", required)
	}

	gone, ok := responses["410"]
	if !ok {
		t.Fatalf("responses %v have no 410", responses)
	}
	goneResponse := eventsOpenAPIObject(t, gone, "410 response")
	if goneResponse["description"] != "The identifier was taken over by another session, or the cursor has expired" {
		t.Errorf("410 description = %q, want the generic 410 description", goneResponse["description"])
	}

	if !bytes.Equal(notifyStateDocument, generated) {
		t.Errorf("embedded notify_state document differs from the generated fragment")
	}
	matched := false
	for _, spec := range specs {
		if bytes.Equal(spec.Document, generated) {
			matched = true
			break
		}
	}
	if !matched {
		t.Errorf("module specs do not embed the generated notify.state fragment")
	}
}

// TestOpenAPISchemaAndToolDescription checks the notify.events path,
// operationId, description, optional integer query parameters and response
// schema.
func TestOpenAPISchemaAndToolDescription(t *testing.T) {
	t.Parallel()
	document := eventsGeneratedOpenAPI(t)

	paths := eventsOpenAPIObject(t, document["paths"], "paths")
	if _, ok := paths["/notify/list"]; ok {
		t.Errorf("paths still contain removed /notify/list")
	}
	pathItem := eventsOpenAPIObject(t, paths["/notify/events"], "paths[/notify/events]")
	get := eventsOpenAPIObject(t, pathItem["get"], "GET /notify/events")
	if get["operationId"] != "notify.events" {
		t.Errorf("operationId = %v, want %q", get["operationId"], "notify.events")
	}
	description, _ := get["description"].(string)
	const wantDescription = "Immediately return notifications sent to this session with a number greater than the read start; does not wait for new notifications. " +
		"after is optional: an after no greater than this session's offered position is adopted as the read start and advances the acknowledged position to at least after; an after greater than offered is not adopted, sets reset to true, and reads from the acknowledged position: when a retained notification for this session exists between the acknowledged position and after, the response returns only notifications numbered below after, and otherwise reads without an upper bound. " +
		"When after is omitted, reading starts after the acknowledged position. " +
		"last is the highest number returned by this call, to pass as after in the next query. " +
		"more is present as true only when a notification for this session with a number greater than the last returned number remains, including numbers at or above an unadopted after; when no notifications are returned, it is present only when one remains after the read start. " +
		"reset is present as true only when after was not adopted. " +
		"wake always reports whether the session can be woken, and report_peers_address is present when the session should report its peers address again. " +
		"When there are no notifications, notifications is an empty list and last, more and report_peers_address are omitted. " +
		"woken confirms a wake message number without changing which notifications are returned, and pushed confirms a subscription-written notification number without changing which notifications are returned; woken and pushed are independent and may be given together."
	if description != wantDescription {
		t.Errorf("description = %q, want %q", description, wantDescription)
	}
	if strings.Contains(description, "notify.list") {
		t.Errorf("description still mentions notify.list: %q", description)
	}
	for _, want := range []string{"pushed confirms a subscription-written notification number", "independent", "given together"} {
		if !strings.Contains(description, want) {
			t.Errorf("description %q does not mention %q", description, want)
		}
	}
	for _, stale := range []string{"highest existing number", "all notifications within the retention period", "greater than the highest"} {
		if strings.Contains(description, stale) {
			t.Errorf("description still contains stale max-based rule %q: %q", stale, description)
		}
	}

	parameters, _ := get["parameters"].([]any)
	if len(parameters) != 3 {
		t.Fatalf("parameters = %#v, want after, woken and pushed parameters", parameters)
	}
	after := eventsOpenAPIObject(t, parameters[0], "after parameter")
	if after["name"] != "after" || after["in"] != "query" {
		t.Errorf("parameter = %v, want query parameter after", after)
	}
	if required, _ := after["required"].(bool); required {
		t.Error("after parameter is required, want optional")
	}
	const wantAfterDescription = "Notification number from the last query response. Adopted when no greater than the session's offered position; otherwise reading starts after the acknowledged position and reset is true, and when a retained notification for this session exists between the acknowledged position and after only notifications numbered below after are returned. When omitted, reading starts after the acknowledged position"
	if afterDescription, _ := after["description"].(string); afterDescription != wantAfterDescription {
		t.Errorf("after description = %q, want %q", afterDescription, wantAfterDescription)
	} else {
		for _, stale := range []string{"highest existing number", "all notifications within the retention period", "greater than the highest"} {
			if strings.Contains(afterDescription, stale) {
				t.Errorf("after description still contains stale max-based rule %q: %q", stale, afterDescription)
			}
		}
	}
	afterSchema := eventsOpenAPIObject(t, after["schema"], "after schema")
	if afterSchema["type"] != "integer" {
		t.Errorf("after schema type = %v, want integer", afterSchema["type"])
	}
	woken := eventsOpenAPIObject(t, parameters[1], "woken parameter")
	if woken["name"] != "woken" || woken["in"] != "query" {
		t.Errorf("parameter = %v, want query parameter woken", woken)
	}
	const wantWokenDescription = "Notification number from a wake message; confirms wake delivery without changing the notifications returned. Must be positive"
	if wokenDescription, _ := woken["description"].(string); wokenDescription != wantWokenDescription {
		t.Errorf("woken description = %q, want %q", wokenDescription, wantWokenDescription)
	}
	if required, _ := woken["required"].(bool); required {
		t.Error("woken parameter is required, want optional")
	}
	wokenSchema := eventsOpenAPIObject(t, woken["schema"], "woken schema")
	if wokenSchema["type"] == "string" || wokenSchema["type"] != "integer" {
		t.Errorf("woken schema type = %v, want integer", wokenSchema["type"])
	}
	if eventsSchemaAllowsNull(wokenSchema) {
		t.Errorf("woken schema allows null: %v", wokenSchema)
	}
	pushed := eventsOpenAPIObject(t, parameters[2], "pushed parameter")
	if pushed["name"] != "pushed" || pushed["in"] != "query" {
		t.Errorf("parameter = %v, want query parameter pushed", pushed)
	}
	const wantPushedDescription = "Notification number from a subscription write; confirms the subscription without changing the notifications returned. Must be positive"
	if pushedDescription, _ := pushed["description"].(string); pushedDescription != wantPushedDescription {
		t.Errorf("pushed description = %q, want %q", pushedDescription, wantPushedDescription)
	}
	if required, _ := pushed["required"].(bool); required {
		t.Error("pushed parameter is required, want optional")
	}
	pushedSchema := eventsOpenAPIObject(t, pushed["schema"], "pushed schema")
	if pushedSchema["type"] == "string" || pushedSchema["type"] != "integer" {
		t.Errorf("pushed schema type = %v, want integer", pushedSchema["type"])
	}
	if eventsSchemaAllowsNull(pushedSchema) {
		t.Errorf("pushed schema allows null: %v", pushedSchema)
	}

	toolExtension := eventsOpenAPIObject(t, get[speedhttp.ToolExtensionKey], "x-speed-mcp")
	servers, _ := toolExtension["servers"].([]any)
	if !slices.Equal(servers, []any{"devflow"}) {
		t.Errorf("tool servers = %v, want [devflow]", servers)
	}
	for _, hint := range []string{"read_only", "idempotent"} {
		if value, ok := toolExtension[hint].(bool); !ok || value {
			t.Errorf("x-speed-mcp.%s = %v, want false", hint, toolExtension[hint])
		}
	}

	responses := eventsOpenAPIObject(t, get["responses"], "responses")
	ok := eventsOpenAPIObject(t, responses["200"], "200 response")
	content := eventsOpenAPIObject(t, ok["content"], "200 content")
	media := eventsOpenAPIObject(t, content["application/json"], "200 application/json")
	responseSchema := eventsResolveSchema(t, document,
		eventsOpenAPIObject(t, media["schema"], "200 schema"))
	properties := eventsOpenAPIObject(t, responseSchema["properties"], "output properties")
	for _, name := range []string{"notifications", "last", "more", "reset", "wake", "report_peers_address"} {
		if _, ok := properties[name]; !ok {
			t.Errorf("output properties %v have no %q", properties, name)
		}
	}
	var required []string
	if rawRequired, ok := responseSchema["required"].([]any); ok {
		for _, value := range rawRequired {
			if name, ok := value.(string); ok {
				required = append(required, name)
			}
		}
	}
	for _, name := range []string{"last", "more", "reset", "report_peers_address"} {
		if slices.Contains(required, name) {
			t.Errorf("required = %v includes optional field %q", required, name)
		}
		if eventsSchemaAllowsNull(properties[name]) {
			t.Errorf("output property %q allows null: %v", name, properties[name])
		}
	}
	resetSchema := eventsOpenAPIObject(t, properties["reset"], "reset schema")
	if resetSchema["type"] != "boolean" {
		t.Errorf("reset schema type = %v, want boolean", resetSchema["type"])
	}
	const wantResetDescription = "Present as true only when after was not adopted"
	if resetSchema["description"] != wantResetDescription {
		t.Errorf("reset description = %q, want %q", resetSchema["description"], wantResetDescription)
	}
	moreSchema := eventsOpenAPIObject(t, properties["more"], "more schema")
	const wantMoreDescription = "Present as true only when a notification for this session with a number greater than the last returned number remains, including numbers at or above an unadopted after; when no notifications are returned, only when one remains after the read start"
	if moreSchema["description"] != wantMoreDescription {
		t.Errorf("more description = %q, want %q", moreSchema["description"], wantMoreDescription)
	}
	for _, name := range []string{"notifications", "wake"} {
		if !slices.Contains(required, name) {
			t.Errorf("required = %v omits required field %q", required, name)
		}
		if eventsSchemaAllowsNull(properties[name]) {
			t.Errorf("output property %q allows null: %v", name, properties[name])
		}
	}
	wakeSchema := eventsOpenAPIObject(t, properties["wake"], "wake schema")
	if wakeSchema["type"] != "boolean" {
		t.Errorf("wake schema type = %v, want boolean", wakeSchema["type"])
	}

	notificationsSchema := eventsOpenAPIObject(t, properties["notifications"], "notifications schema")
	if notificationsSchema["type"] != "array" {
		t.Errorf("notifications schema type = %v, want array", notificationsSchema["type"])
	}
	notificationSchema := eventsResolveSchema(t, document,
		eventsOpenAPIObject(t, notificationsSchema["items"], "notifications items schema"))
	notificationProperties := eventsOpenAPIObject(t, notificationSchema["properties"], "notification properties")
	notificationRequired := eventsOpenAPIRequired(t, notificationSchema, "notification schema")
	for _, name := range []string{"closed_anomalies", "train", "delayed", "handed_over"} {
		if slices.Contains(notificationRequired, name) {
			t.Errorf("notification required = %v includes optional field %q", notificationRequired, name)
		}
		property, ok := notificationProperties[name]
		if !ok {
			t.Errorf("notification properties %v have no %q", notificationProperties, name)
			continue
		}
		if eventsSchemaAllowsNull(property) {
			t.Errorf("notification property %q allows null: %v", name, property)
		}
	}
	closedAnomaliesSchema := eventsOpenAPIObject(t, notificationProperties["closed_anomalies"], "closed_anomalies schema")
	if closedAnomaliesSchema["type"] != "array" {
		t.Errorf("closed_anomalies schema type = %v, want array", closedAnomaliesSchema["type"])
	}
	closedAnomaliesItems := eventsOpenAPIObject(t, closedAnomaliesSchema["items"], "closed_anomalies items schema")
	if closedAnomaliesItems["type"] != "integer" || closedAnomaliesItems["format"] != "int64" {
		t.Errorf("closed_anomalies items schema = %v, want integer int64", closedAnomaliesItems)
	}
	delayedSchema := eventsOpenAPIObject(t, notificationProperties["delayed"], "delayed schema")
	if delayedSchema["type"] != "boolean" {
		t.Errorf("delayed schema type = %v, want boolean", delayedSchema["type"])
	}
	trainSchema := eventsResolveSchema(t, document,
		eventsOpenAPIObject(t, notificationProperties["train"], "train schema"))
	trainProperties := eventsOpenAPIObject(t, trainSchema["properties"], "train properties")
	for name, wantType := range map[string]string{"target": "string", "event_id": "integer", "segment_id": "integer"} {
		property, ok := trainProperties[name]
		if !ok {
			t.Errorf("train properties %v have no %q", trainProperties, name)
			continue
		}
		schema := eventsOpenAPIObject(t, property, "train "+name+" schema")
		if schema["type"] != wantType {
			t.Errorf("train %s schema type = %v, want %s", name, schema["type"], wantType)
		}
		if name != "target" && schema["format"] != "int64" {
			t.Errorf("train %s schema format = %v, want int64", name, schema["format"])
		}
	}
	trainRequired := eventsOpenAPIRequired(t, trainSchema, "train schema")
	for _, name := range []string{"target", "event_id"} {
		if !slices.Contains(trainRequired, name) {
			t.Errorf("train required = %v omits %q", trainRequired, name)
		}
	}
	if slices.Contains(trainRequired, "segment_id") {
		t.Errorf("train required = %v includes optional segment_id", trainRequired)
	}
	handedOverProperty := eventsOpenAPIObject(t, notificationProperties["handed_over"], "handed_over schema")
	if description, _ := handedOverProperty["description"].(string); description == "" {
		t.Error("handed_over has no description")
	}
	handedOverSchema := eventsResolveSchema(t, document, handedOverProperty)
	handedOverProperties := eventsOpenAPIObject(t, handedOverSchema["properties"], "handed_over properties")
	for name, wantType := range map[string]string{"from": "string", "number": "integer"} {
		schema := eventsOpenAPIObject(t, handedOverProperties[name], "handed_over "+name+" schema")
		if schema["type"] != wantType {
			t.Errorf("handed_over %s schema type = %v, want %s", name, schema["type"], wantType)
		}
		if description, _ := schema["description"].(string); description == "" {
			t.Errorf("handed_over %s has no description", name)
		}
		if eventsSchemaAllowsNull(schema) {
			t.Errorf("handed_over %s allows null: %v", name, schema)
		}
	}
	if required := eventsOpenAPIRequired(t, handedOverSchema, "handed_over schema"); !slices.Equal(required, []string{"from", "number"}) {
		t.Errorf("handed_over required = %v, want [from number]", required)
	}

	components := eventsOpenAPIObject(t, document["components"], "components")
	schemas := eventsOpenAPIObject(t, components["schemas"], "components.schemas")
	for name := range schemas {
		if name != "Problem" && !strings.HasPrefix(name, "notify") {
			t.Errorf("component schema %q does not start with notify", name)
		}
	}
	for _, name := range []string{"notifyEventsOutput", "notifyNotification", "notifyItem", "notifyTrainMetadata", "notifyHandedOver"} {
		if _, ok := schemas[name]; !ok {
			t.Errorf("components.schemas has no %q", name)
		}
	}
	if _, ok := schemas["notifyListOutput"]; ok {
		t.Errorf("components.schemas still contains notifyListOutput")
	}
}
