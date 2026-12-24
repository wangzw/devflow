package reconcile

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
)

func reconcileOpenAPIResources(t *testing.T) (map[string]speedhttp.Declared, []speedhttp.Spec) {
	t.Helper()
	m := Module(Options{})
	operations := make(map[string]speedhttp.Declared)
	var specs []speedhttp.Spec
	for _, resource := range m.Resources {
		switch value := resource.(type) {
		case speedhttp.Operations:
			for _, operation := range value {
				id := operation.Descriptor().ID
				if _, exists := operations[id]; exists {
					t.Fatalf("operation %q is declared more than once", id)
				}
				operations[id] = operation
			}
		case speedhttp.Spec:
			specs = append(specs, value)
		}
	}
	return operations, specs
}

func reconcileOpenAPIObject(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s = %#v, want a JSON object", what, value)
	}
	return object
}

func reconcileOpenAPIResolveSchema(t *testing.T, document map[string]any, schema map[string]any) map[string]any {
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
		components := reconcileOpenAPIObject(t, document["components"], "components")
		schemas := reconcileOpenAPIObject(t, components["schemas"], "components.schemas")
		schema = reconcileOpenAPIObject(t, schemas[name], "schema "+name)
	}
	t.Fatalf("schema reference chain did not terminate")
	return nil
}

func reconcileOpenAPIAllowsNull(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		if nullable, ok := typed["nullable"].(bool); ok && nullable {
			return true
		}
		switch kind := typed["type"].(type) {
		case string:
			return kind == "null"
		case []any:
			return slices.Contains(kind, any("null"))
		}
		for _, key := range []string{"anyOf", "oneOf"} {
			items, _ := typed[key].([]any)
			for _, item := range items {
				if reconcileOpenAPIAllowsNull(item) {
					return true
				}
			}
		}
		return false
	case []any:
		for _, item := range typed {
			if reconcileOpenAPIAllowsNull(item) {
				return true
			}
		}
	}
	return false
}

func reconcileOpenAPIStrings(t *testing.T, value any, out *[]string) {
	t.Helper()
	switch typed := value.(type) {
	case map[string]any:
		for _, child := range typed {
			reconcileOpenAPIStrings(t, child, out)
		}
	case []any:
		for _, child := range typed {
			reconcileOpenAPIStrings(t, child, out)
		}
	case string:
		*out = append(*out, typed)
	}
}

func reconcileOpenAPIRequired(t *testing.T, schema map[string]any) []string {
	t.Helper()
	raw, ok := schema["required"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, value := range raw {
		name, ok := value.(string)
		if !ok {
			t.Fatalf("required entry %#v is not a string", value)
		}
		out = append(out, name)
	}
	return out
}

// TestOpenAPIFragmentsMatchDeclarations checks that both embedded fragments
// match the generator output, rewriting them when UPDATE=1.
func TestOpenAPIFragmentsMatchDeclarations(t *testing.T) {
	if os.Getenv("UPDATE") != "1" {
		t.Parallel()
	}
	operations, specs := reconcileOpenAPIResources(t)
	if len(operations) != 2 {
		t.Fatalf("module declares %d operations, want 2", len(operations))
	}
	if len(specs) != 2 {
		t.Fatalf("module declares %d specs, want 2", len(specs))
	}
	for _, spec := range specs {
		if spec.Endpoint != "api" || spec.Prefix != "api" || spec.Version != "v1" || spec.Scope != "" {
			t.Errorf("spec endpoint/prefix/version/scope = %q/%q/%q/%q, want api/api/v1/empty",
				spec.Endpoint, spec.Prefix, spec.Version, spec.Scope)
		}
	}
	cases := []struct {
		id   string
		file string
	}{
		{"reconcile.list", "openapi/reconcile_list.json"},
		{"reconcile.dismiss", "openapi/reconcile_dismiss.json"},
	}
	matchedSpecs := make([]bool, len(specs))
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			operation, ok := operations[tc.id]
			if !ok {
				t.Fatalf("module declares no operation %q", tc.id)
			}
			goneCount := 0
			for _, response := range operation.Descriptor().Responses {
				if response.Status != http.StatusGone {
					continue
				}
				goneCount++
				if response.Description != "The identifier was taken over by another session, or the cursor has expired" {
					t.Errorf("operation %s 410 description = %q, want the generic 410 description", tc.id, response.Description)
				}
				if response.ProblemType != "" {
					t.Errorf("operation %s 410 ProblemType = %q, want empty", tc.id, response.ProblemType)
				}
			}
			if goneCount != 1 {
				t.Errorf("operation %s declares %d 410 responses, want 1", tc.id, goneCount)
			}
			generated, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{operation})
			if err != nil {
				t.Fatalf("generate %s: %v", tc.id, err)
			}
			for i, spec := range specs {
				if bytes.Equal(spec.Document, generated) {
					matchedSpecs[i] = true
				}
			}
			onDisk, err := os.ReadFile(tc.file)
			if err != nil && os.Getenv("UPDATE") != "1" {
				t.Fatalf("read %s: %v", tc.file, err)
			}
			if os.Getenv("UPDATE") == "1" {
				if writeErr := os.WriteFile(tc.file, generated, 0o644); writeErr != nil {
					t.Fatalf("rewrite %s: %v", tc.file, writeErr)
				}
				return
			}
			if !bytes.Equal(onDisk, generated) {
				t.Fatalf("%s does not match the declarations; run UPDATE=1 go test ./internal/reconcile -run TestOpenAPI", tc.file)
			}
		})
	}
	if os.Getenv("UPDATE") != "1" {
		for i, matched := range matchedSpecs {
			if !matched {
				t.Errorf("spec %d document does not match any generated fragment", i)
			}
		}
	}
}

// TestOpenAPISchemaAndToolDescription checks both tools' paths, parameters,
// schemas, tool exports and descriptions.
func TestOpenAPISchemaAndToolDescription(t *testing.T) {
	t.Parallel()
	operations, specs := reconcileOpenAPIResources(t)
	if len(specs) != 2 {
		t.Fatalf("module declares %d specs, want 2", len(specs))
	}

	listOperation, ok := operations["reconcile.list"]
	if !ok {
		t.Fatal("module declares no reconcile.list operation")
	}
	listGenerated, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{listOperation})
	if err != nil {
		t.Fatalf("generate reconcile.list: %v", err)
	}
	var listDocument map[string]any
	if decodeErr := json.Unmarshal(listGenerated, &listDocument); decodeErr != nil {
		t.Fatalf("decode reconcile.list fragment: %v", decodeErr)
	}
	listPaths := reconcileOpenAPIObject(t, listDocument["paths"], "list paths")
	listPath := reconcileOpenAPIObject(t, listPaths["/reconcile/list"], "paths[/reconcile/list]")
	get := reconcileOpenAPIObject(t, listPath["get"], "GET /reconcile/list")
	if get["operationId"] != "reconcile.list" {
		t.Errorf("list operationId = %v, want reconcile.list", get["operationId"])
	}
	listDescription, _ := get["description"].(string)
	for _, want := range []string{"item", "project", "since", "anomaly"} {
		if !strings.Contains(listDescription, want) {
			t.Errorf("list description %q does not mention %q", listDescription, want)
		}
	}
	parameters, _ := get["parameters"].([]any)
	if len(parameters) != 2 {
		t.Fatalf("list parameters = %#v, want item and project", parameters)
	}
	parameterNames := make([]string, 0, len(parameters))
	for _, raw := range parameters {
		parameter := reconcileOpenAPIObject(t, raw, "list parameter")
		name, _ := parameter["name"].(string)
		parameterNames = append(parameterNames, name)
		if parameter["in"] != "query" {
			t.Errorf("parameter %q in = %v, want query", name, parameter["in"])
		}
		if required, _ := parameter["required"].(bool); required {
			t.Errorf("parameter %q is required, want optional", name)
		}
		schema := reconcileOpenAPIObject(t, parameter["schema"], "parameter "+name+" schema")
		if schema["type"] != "string" {
			t.Errorf("parameter %q schema type = %v, want string", name, schema["type"])
		}
	}
	slices.Sort(parameterNames)
	if !slices.Equal(parameterNames, []string{"item", "project"}) {
		t.Errorf("list parameter names = %v, want [item project]", parameterNames)
	}
	reconcileOpenAPIAssertTool(t, get, "devflow")
	reconcileOpenAPIAssertNoNextStepText(t, listDocument)

	listResponses := reconcileOpenAPIObject(t, get["responses"], "list responses")
	listOK := reconcileOpenAPIObject(t, listResponses["200"], "list 200 response")
	listContent := reconcileOpenAPIObject(t, listOK["content"], "list 200 content")
	listMedia := reconcileOpenAPIObject(t, listContent["application/json"], "list 200 application/json")
	listSchema := reconcileOpenAPIResolveSchema(t, listDocument,
		reconcileOpenAPIObject(t, listMedia["schema"], "list 200 schema"))
	listProperties := reconcileOpenAPIObject(t, listSchema["properties"], "list output properties")
	anomaliesProperty, ok := listProperties["anomalies"]
	if !ok {
		t.Fatal("list output has no anomalies property")
	}
	anomaliesSchema := reconcileOpenAPIObject(t, anomaliesProperty, "anomalies property")
	if anomaliesSchema["type"] != "array" {
		t.Errorf("anomalies type = %v, want array", anomaliesSchema["type"])
	}
	anomalySchema := reconcileOpenAPIResolveSchema(t, listDocument,
		reconcileOpenAPIObject(t, anomaliesSchema["items"], "anomalies items"))
	anomalyProperties := reconcileOpenAPIObject(t, anomalySchema["properties"], "reconcileAnomaly properties")
	for _, name := range []string{"id", "since", "kind", "item", "text", "recipients"} {
		if _, present := anomalyProperties[name]; !present {
			t.Errorf("reconcileAnomaly has no %q property", name)
		}
	}
	if idSchema := reconcileOpenAPIObject(t, anomalyProperties["id"], "anomaly id schema"); idSchema["type"] != "integer" {
		t.Errorf("anomaly id type = %v, want integer", idSchema["type"])
	}
	if sinceSchema := reconcileOpenAPIObject(t, anomalyProperties["since"], "anomaly since schema"); sinceSchema["format"] != "date-time" {
		t.Errorf("anomaly since format = %v, want date-time", sinceSchema["format"])
	}
	if !reconcileOpenAPIAllowsNull(anomalyProperties["item"]) {
		t.Errorf("anomaly item does not allow null: %v", anomalyProperties["item"])
	}
	itemSchema := reconcileOpenAPIResolveSchema(t, listDocument,
		reconcileOpenAPIObject(t, reconcileOpenAPIObject(t, anomalyProperties["item"], "anomaly item schema")["anyOf"].([]any)[1], "item ref"))
	itemProperties := reconcileOpenAPIObject(t, itemSchema["properties"], "reconcileItem properties")
	for _, name := range []string{"id", "kind", "title", "issue", "status"} {
		if _, present := itemProperties[name]; !present {
			t.Errorf("reconcileItem has no %q property", name)
		}
	}
	if !reconcileOpenAPIAllowsNull(itemProperties["issue"]) {
		t.Errorf("reconcileItem issue does not allow null: %v", itemProperties["issue"])
	}
	recipientsSchema := reconcileOpenAPIObject(t, anomalyProperties["recipients"], "recipients schema")
	if recipientsSchema["type"] != "array" {
		t.Errorf("recipients type = %v, want array", recipientsSchema["type"])
	}
	recipientItems := reconcileOpenAPIObject(t, recipientsSchema["items"], "recipients items")
	if recipientItems["type"] != "string" {
		t.Errorf("recipients items type = %v, want string", recipientItems["type"])
	}

	dismissOperation, ok := operations["reconcile.dismiss"]
	if !ok {
		t.Fatal("module declares no reconcile.dismiss operation")
	}
	dismissGenerated, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{dismissOperation})
	if err != nil {
		t.Fatalf("generate reconcile.dismiss: %v", err)
	}
	var dismissDocument map[string]any
	if err := json.Unmarshal(dismissGenerated, &dismissDocument); err != nil {
		t.Fatalf("decode reconcile.dismiss fragment: %v", err)
	}
	dismissPaths := reconcileOpenAPIObject(t, dismissDocument["paths"], "dismiss paths")
	dismissPath := reconcileOpenAPIObject(t, dismissPaths["/reconcile/dismiss"], "paths[/reconcile/dismiss]")
	post := reconcileOpenAPIObject(t, dismissPath["post"], "POST /reconcile/dismiss")
	if post["operationId"] != "reconcile.dismiss" {
		t.Errorf("dismiss operationId = %v, want reconcile.dismiss", post["operationId"])
	}
	dismissDescription, _ := post["description"].(string)
	for _, want := range []string{"ids", "reason", "dismissed", "gone"} {
		if !strings.Contains(dismissDescription, want) {
			t.Errorf("dismiss description %q does not mention %q", dismissDescription, want)
		}
	}
	if strings.Contains(dismissDescription, "reason reason") {
		t.Errorf("dismiss description %q repeats reason", dismissDescription)
	}
	reconcileOpenAPIAssertTool(t, post, "devflow")
	reconcileOpenAPIAssertNoNextStepText(t, dismissDocument)

	requestBody := reconcileOpenAPIObject(t, post["requestBody"], "dismiss request body")
	if required, _ := requestBody["required"].(bool); !required {
		t.Error("dismiss requestBody is not required")
	}
	requestContent := reconcileOpenAPIObject(t, requestBody["content"], "dismiss request content")
	requestMedia := reconcileOpenAPIObject(t, requestContent["application/json"], "dismiss request application/json")
	bodySchema := reconcileOpenAPIResolveSchema(t, dismissDocument,
		reconcileOpenAPIObject(t, requestMedia["schema"], "dismiss body schema"))
	bodyProperties := reconcileOpenAPIObject(t, bodySchema["properties"], "dismiss body properties")
	for _, name := range []string{"ids", "reason"} {
		if _, ok := bodyProperties[name]; !ok {
			t.Errorf("dismiss body has no %q property", name)
		}
	}
	idsSchema := reconcileOpenAPIObject(t, bodyProperties["ids"], "ids schema")
	if idsSchema["type"] != "array" {
		t.Errorf("ids type = %v, want array", idsSchema["type"])
	}
	if idsItems := reconcileOpenAPIObject(t, idsSchema["items"], "ids items"); idsItems["type"] != "integer" {
		t.Errorf("ids items type = %v, want integer", idsItems["type"])
	}
	if reasonSchema := reconcileOpenAPIObject(t, bodyProperties["reason"], "reason schema"); reasonSchema["type"] != "string" {
		t.Errorf("reason type = %v, want string", reasonSchema["type"])
	}
	for _, name := range []string{"ids", "reason"} {
		if !slices.Contains(reconcileOpenAPIRequired(t, bodySchema), name) {
			t.Errorf("dismiss body required list does not include %q", name)
		}
	}

	dismissResponses := reconcileOpenAPIObject(t, post["responses"], "dismiss responses")
	dismissOK := reconcileOpenAPIObject(t, dismissResponses["200"], "dismiss 200 response")
	dismissContent := reconcileOpenAPIObject(t, dismissOK["content"], "dismiss 200 content")
	dismissMedia := reconcileOpenAPIObject(t, dismissContent["application/json"], "dismiss 200 application/json")
	dismissSchema := reconcileOpenAPIResolveSchema(t, dismissDocument,
		reconcileOpenAPIObject(t, dismissMedia["schema"], "dismiss 200 schema"))
	dismissProperties := reconcileOpenAPIObject(t, dismissSchema["properties"], "dismiss output properties")
	for _, name := range []string{"dismissed", "gone"} {
		property, ok := dismissProperties[name]
		if !ok {
			t.Errorf("dismiss output has no %q property", name)
			continue
		}
		propertySchema := reconcileOpenAPIObject(t, property, name+" schema")
		if propertySchema["type"] != "array" {
			t.Errorf("%s type = %v, want array", name, propertySchema["type"])
		}
		items := reconcileOpenAPIObject(t, propertySchema["items"], name+" items")
		if items["type"] != "integer" {
			t.Errorf("%s items type = %v, want integer", name, items["type"])
		}
	}

	reconcileOpenAPIAssertComponentNames(t, listDocument)
	reconcileOpenAPIAssertComponentNames(t, dismissDocument)
	for _, name := range []string{"reconcileListOutput", "reconcileAnomaly", "reconcileItem"} {
		schemas := reconcileOpenAPIObject(t,
			reconcileOpenAPIObject(t, listDocument["components"], "list components")["schemas"], "list schemas")
		if _, ok := schemas[name]; !ok {
			t.Errorf("reconcile.list fragment has no component %q", name)
		}
	}
	for _, name := range []string{"reconcileDismissBody", "reconcileDismissOutput"} {
		schemas := reconcileOpenAPIObject(t,
			reconcileOpenAPIObject(t, dismissDocument["components"], "dismiss components")["schemas"], "dismiss schemas")
		if _, ok := schemas[name]; !ok {
			t.Errorf("reconcile.dismiss fragment has no component %q", name)
		}
	}
}

func reconcileOpenAPIAssertTool(t *testing.T, operation map[string]any, server string) {
	t.Helper()
	extension := reconcileOpenAPIObject(t, operation[speedhttp.ToolExtensionKey], "x-speed-mcp")
	servers, _ := extension["servers"].([]any)
	if !slices.Equal(servers, []any{server}) {
		t.Errorf("tool servers = %v, want [%s]", servers, server)
	}
	security, _ := operation["security"].([]any)
	if len(security) != 0 {
		t.Errorf("security = %v, want empty for a public operation", security)
	}
}

func reconcileOpenAPIAssertNoNextStepText(t *testing.T, document map[string]any) {
	t.Helper()
	var texts []string
	reconcileOpenAPIStrings(t, document, &texts)
	for _, text := range texts {
		for _, forbidden := range []string{"next step", "should", "suggest", "retry", "ought", "please first", "please use", "please call", "please confirm", "please check", "please execute", "please wait"} {
			if strings.Contains(strings.ToLower(text), forbidden) {
				t.Errorf("generated document text %q contains next-step wording %q", text, forbidden)
			}
		}
	}
}

func reconcileOpenAPIAssertComponentNames(t *testing.T, document map[string]any) {
	t.Helper()
	components := reconcileOpenAPIObject(t, document["components"], "components")
	schemas := reconcileOpenAPIObject(t, components["schemas"], "components.schemas")
	for name := range schemas {
		if name != "Problem" && !strings.HasPrefix(name, "reconcile") {
			t.Errorf("component schema %q does not start with reconcile", name)
		}
	}
}
