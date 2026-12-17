package notify

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
)

func listModuleResources(t *testing.T) (speedhttp.Operations, []speedhttp.Spec) {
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

func listGeneratedOpenAPI(t *testing.T) map[string]any {
	t.Helper()
	operations, _ := listModuleResources(t)
	raw, err := openapigen.Generate("devflow", "v1", operations)
	if err != nil {
		t.Fatalf("generating the notify.list fragment: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding the generated fragment: %v", err)
	}
	return document
}

func listOpenAPIObject(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s = %#v, want a JSON object", what, value)
	}
	return object
}

func listResolveSchema(t *testing.T, document map[string]any, schema map[string]any) map[string]any {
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
		components := listOpenAPIObject(t, document["components"], "components")
		schemas := listOpenAPIObject(t, components["schemas"], "components.schemas")
		schema = listOpenAPIObject(t, schemas[name], "schema "+name)
	}
	t.Fatalf("schema reference chain did not terminate")
	return nil
}

func listSchemaAllowsNull(value any) bool {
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
				if listSchemaAllowsNull(item) {
					return true
				}
			}
		}
		return false
	case []any:
		for _, item := range typed {
			if listSchemaAllowsNull(item) {
				return true
			}
		}
	}
	return false
}

// TestOpenAPIFragmentMatchesDeclaration checks that the generated notify.list
// fragment matches the operation declaration and the committed document.
func TestOpenAPIFragmentMatchesDeclaration(t *testing.T) {
	t.Parallel()
	operations, specs := listModuleResources(t)
	if len(operations) != 1 {
		t.Fatalf("module declares %d operations, want 1", len(operations))
	}
	descriptor := operations[0].Descriptor()
	if descriptor.ID != "notify.list" || descriptor.Method != http.MethodGet || descriptor.Path != listPath {
		t.Errorf("operation = %s %s %s, want %s %s notify.list",
			descriptor.Method, descriptor.Path, descriptor.ID,
			http.MethodGet, listPath)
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
		t.Fatalf("generating the notify.list fragment: %v", err)
	}
	name := filepath.Join("openapi", "notify_list.json")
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
}

// TestOpenAPISchemaAndToolDescription checks the notify.list path, operationId,
// description, optional after parameter and response schema.
func TestOpenAPISchemaAndToolDescription(t *testing.T) {
	t.Parallel()
	document := listGeneratedOpenAPI(t)

	paths := listOpenAPIObject(t, document["paths"], "paths")
	pathItem := listOpenAPIObject(t, paths["/notify/list"], "paths[/notify/list]")
	get := listOpenAPIObject(t, pathItem["get"], "GET /notify/list")
	if get["operationId"] != "notify.list" {
		t.Errorf("operationId = %v, want %q", get["operationId"], "notify.list")
	}
	description, _ := get["description"].(string)
	const wantDescription = "Immediately return notifications sent to this session with a number greater than after; does not wait for new notifications. last is the highest number returned by this call, to pass as after in the next query. When there are no new notifications, only an empty list is returned, without last or more. When after is omitted or greater than the highest existing number, all notifications within the retention period are returned."
	if description != wantDescription {
		t.Errorf("description = %q, want %q", description, wantDescription)
	}

	parameters, _ := get["parameters"].([]any)
	if len(parameters) != 1 {
		t.Fatalf("parameters = %#v, want one after parameter", parameters)
	}
	after := listOpenAPIObject(t, parameters[0], "after parameter")
	if after["name"] != "after" || after["in"] != "query" {
		t.Errorf("parameter = %v, want query parameter after", after)
	}
	if required, _ := after["required"].(bool); required {
		t.Error("after parameter is required, want optional")
	}
	afterSchema := listOpenAPIObject(t, after["schema"], "after schema")
	if afterSchema["type"] != "integer" {
		t.Errorf("after schema type = %v, want integer", afterSchema["type"])
	}

	toolExtension := listOpenAPIObject(t, get[speedhttp.ToolExtensionKey], "x-speed-mcp")
	servers, _ := toolExtension["servers"].([]any)
	if !slices.Equal(servers, []any{"devflow"}) {
		t.Errorf("tool servers = %v, want [devflow]", servers)
	}

	responses := listOpenAPIObject(t, get["responses"], "responses")
	ok := listOpenAPIObject(t, responses["200"], "200 response")
	content := listOpenAPIObject(t, ok["content"], "200 content")
	media := listOpenAPIObject(t, content["application/json"], "200 application/json")
	responseSchema := listResolveSchema(t, document,
		listOpenAPIObject(t, media["schema"], "200 schema"))
	properties := listOpenAPIObject(t, responseSchema["properties"], "output properties")
	for _, name := range []string{"notifications", "last", "more"} {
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
	for _, name := range []string{"last", "more"} {
		if slices.Contains(required, name) {
			t.Errorf("required = %v includes optional field %q", required, name)
		}
		if listSchemaAllowsNull(properties[name]) {
			t.Errorf("output property %q allows null: %v", name, properties[name])
		}
	}

	components := listOpenAPIObject(t, document["components"], "components")
	schemas := listOpenAPIObject(t, components["schemas"], "components.schemas")
	for name := range schemas {
		if name != "Problem" && !strings.HasPrefix(name, "notify") {
			t.Errorf("component schema %q does not start with notify", name)
		}
	}
	for _, name := range []string{"notifyListOutput", "notifyNotification", "notifyItem"} {
		if _, ok := schemas[name]; !ok {
			t.Errorf("components.schemas has no %q", name)
		}
	}
}
