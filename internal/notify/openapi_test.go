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

func eventsGeneratedOpenAPI(t *testing.T) map[string]any {
	t.Helper()
	operations, _ := eventsModuleResources(t)
	raw, err := openapigen.Generate("devflow", "v1", operations)
	if err != nil {
		t.Fatalf("generating the notify.events fragment: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding the generated fragment: %v", err)
	}
	return document
}

func eventsOpenAPIObject(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s = %#v, want a JSON object", what, value)
	}
	return object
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
	if len(operations) != 1 {
		t.Fatalf("module declares %d operations, want 1", len(operations))
	}
	descriptor := operations[0].Descriptor()
	if descriptor.ID != "notify.events" || descriptor.Method != http.MethodGet || descriptor.Path != eventsPath {
		t.Errorf("operation = %s %s %s, want %s %s notify.events",
			descriptor.Method, descriptor.Path, descriptor.ID,
			http.MethodGet, eventsPath)
	}
	if len(specs) != 1 {
		t.Fatalf("module declares %d specs, want 1", len(specs))
	}
	spec := specs[0]
	if spec.Endpoint != apiEndpoint || spec.Prefix != "api" || spec.Version != "v1" {
		t.Errorf("spec endpoint/prefix/version = %q/%q/%q, want %q/%q/%q",
			spec.Endpoint, spec.Prefix, spec.Version, apiEndpoint, "api", "v1")
	}
	if spec.Scope != "" {
		t.Errorf("spec scope = %q, want empty", spec.Scope)
	}

	generated, err := openapigen.Generate("devflow", "v1", operations)
	if err != nil {
		t.Fatalf("generating the notify.events fragment: %v", err)
	}
	name := filepath.Join("openapi", "notify_events.json")
	if os.Getenv("UPDATE") == "1" {
		if err = os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatalf("creating openapi directory: %v", err)
		}
		if err = os.WriteFile(name, generated, 0o644); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
		return
	}
	onDisk, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("reading %s: %v (run UPDATE=1 to generate)", name, err)
	}
	if !bytes.Equal(onDisk, generated) {
		t.Errorf("%s differs from the generated fragment; run UPDATE=1 to regenerate", name)
	}
	if !bytes.Equal(spec.Document, generated) {
		t.Errorf("embedded fragment differs from the generated fragment")
	}
	oldName := filepath.Join("openapi", "notify_list.json")
	if _, err := os.Stat(oldName); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("removed fragment %s still exists (err = %v)", oldName, err)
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
	const wantDescription = "Immediately return notifications sent to this session with a number greater than after; does not wait for new notifications. last is the highest number returned by this call, to pass as after in the next query. more is present as true only when more notifications remain unreturned. wake always reports whether the session can be woken, and report_peers_address is present when the session should report its peers address again. When there are no notifications, notifications is an empty list and last, more and report_peers_address are omitted. woken confirms a wake message number without changing which notifications are returned. When after is omitted or greater than the highest existing number, all notifications within the retention period are returned."
	if description != wantDescription {
		t.Errorf("description = %q, want %q", description, wantDescription)
	}
	if strings.Contains(description, "notify.list") {
		t.Errorf("description still mentions notify.list: %q", description)
	}

	parameters, _ := get["parameters"].([]any)
	if len(parameters) != 2 {
		t.Fatalf("parameters = %#v, want after and woken parameters", parameters)
	}
	after := eventsOpenAPIObject(t, parameters[0], "after parameter")
	if after["name"] != "after" || after["in"] != "query" {
		t.Errorf("parameter = %v, want query parameter after", after)
	}
	if required, _ := after["required"].(bool); required {
		t.Error("after parameter is required, want optional")
	}
	afterSchema := eventsOpenAPIObject(t, after["schema"], "after schema")
	if afterSchema["type"] != "integer" {
		t.Errorf("after schema type = %v, want integer", afterSchema["type"])
	}
	woken := eventsOpenAPIObject(t, parameters[1], "woken parameter")
	if woken["name"] != "woken" || woken["in"] != "query" {
		t.Errorf("parameter = %v, want query parameter woken", woken)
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

	toolExtension := eventsOpenAPIObject(t, get[speedhttp.ToolExtensionKey], "x-speed-mcp")
	servers, _ := toolExtension["servers"].([]any)
	if !slices.Equal(servers, []any{"devflow"}) {
		t.Errorf("tool servers = %v, want [devflow]", servers)
	}

	responses := eventsOpenAPIObject(t, get["responses"], "responses")
	ok := eventsOpenAPIObject(t, responses["200"], "200 response")
	content := eventsOpenAPIObject(t, ok["content"], "200 content")
	media := eventsOpenAPIObject(t, content["application/json"], "200 application/json")
	responseSchema := eventsResolveSchema(t, document,
		eventsOpenAPIObject(t, media["schema"], "200 schema"))
	properties := eventsOpenAPIObject(t, responseSchema["properties"], "output properties")
	for _, name := range []string{"notifications", "last", "more", "wake", "report_peers_address"} {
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
	for _, name := range []string{"last", "more", "report_peers_address"} {
		if slices.Contains(required, name) {
			t.Errorf("required = %v includes optional field %q", required, name)
		}
		if eventsSchemaAllowsNull(properties[name]) {
			t.Errorf("output property %q allows null: %v", name, properties[name])
		}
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

	components := eventsOpenAPIObject(t, document["components"], "components")
	schemas := eventsOpenAPIObject(t, components["schemas"], "components.schemas")
	for name := range schemas {
		if name != "Problem" && !strings.HasPrefix(name, "notify") {
			t.Errorf("component schema %q does not start with notify", name)
		}
	}
	for _, name := range []string{"notifyEventsOutput", "notifyNotification", "notifyItem"} {
		if _, ok := schemas[name]; !ok {
			t.Errorf("components.schemas has no %q", name)
		}
	}
	if _, ok := schemas["notifyListOutput"]; ok {
		t.Errorf("components.schemas still contains notifyListOutput")
	}
}
