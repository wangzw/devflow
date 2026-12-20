package train

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// TestToolsManifestEntries checks tool names, methods, paths, ordering, annotations and output schema presence.
func TestToolsManifestEntries(t *testing.T) {
	raw, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("generating the manifest: %v", err)
	}
	var manifest toolsManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decoding the manifest: %v", err)
	}
	if len(manifest.Tools) != len(trainOperations)-1 || len(manifest.Tools) != 11 {
		t.Fatalf("manifest has %d tools, want %d", len(manifest.Tools), len(trainOperations)-1)
	}
	expected := map[string]struct {
		method      string
		path        string
		readOnly    bool
		destructive bool
		idempotent  bool
	}{
		"train.status": {http.MethodGet, pathStatus, true, false, true},
		"train.submit": {http.MethodPost, pathSubmit, false, true, true},
		"train.cancel": {http.MethodPost, pathCancel, false, true, false},
		"train.retry":  {http.MethodPost, pathRetry, false, false, false},
		"train.accept": {http.MethodPost, pathAccept, false, false, false},
		"train.events": {http.MethodGet, pathEvents, true, false, true},
		"train.report": {http.MethodGet, pathReport, true, false, true},
		"train.sync":   {http.MethodPost, pathSync, false, false, true},
		"train.pause":  {http.MethodPost, pathPause, false, false, true},
		"train.resume": {http.MethodPost, pathResume, false, false, false},
		"train.config": {http.MethodGet, pathConfig, true, false, true},
	}
	seen := map[string]bool{}
	var gotOrder []string
	for _, tool := range manifest.Tools {
		gotOrder = append(gotOrder, tool.Name)
		want, ok := expected[tool.Name]
		if !ok {
			t.Errorf("unexpected tool %q", tool.Name)
			continue
		}
		seen[tool.Name] = true
		if tool.Method != want.method {
			t.Errorf("%s method = %s, want %s", tool.Name, tool.Method, want.method)
		}
		if tool.Path != openAPIPath(want.path) {
			t.Errorf("%s path = %s, want %s", tool.Name, tool.Path, openAPIPath(want.path))
		}
		if tool.Title == "" || tool.Description == "" {
			t.Errorf("%s title %q or description %q is empty", tool.Name, tool.Title, tool.Description)
		}
		if tool.Annotations.ReadOnlyHint != want.readOnly {
			t.Errorf("%s readOnlyHint = %v, want %v", tool.Name, tool.Annotations.ReadOnlyHint, want.readOnly)
		}
		if tool.Annotations.IdempotentHint != want.idempotent {
			t.Errorf("%s idempotentHint = %v, want %v", tool.Name, tool.Annotations.IdempotentHint, want.idempotent)
		}
		if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint != want.destructive {
			t.Errorf("%s destructiveHint = %v, want %v", tool.Name, tool.Annotations.DestructiveHint, want.destructive)
		}
		if tool.Annotations.OpenWorldHint != nil {
			t.Errorf("%s openWorldHint = %v, want unset", tool.Name, *tool.Annotations.OpenWorldHint)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("%s input schema type = %v, want object", tool.Name, tool.InputSchema["type"])
		}
		if tool.InputSchema["additionalProperties"] != false {
			t.Errorf("%s input schema additionalProperties = %v, want false", tool.Name, tool.InputSchema["additionalProperties"])
		}
		if tool.OutputSchema == nil {
			t.Errorf("%s carries no output schema", tool.Name)
		}
		if !slices.Equal(tool.SuccessMediaTypes, []string{"application/json"}) {
			t.Errorf("%s success media types = %v, want [application/json]", tool.Name, tool.SuccessMediaTypes)
		}
	}
	for name := range expected {
		if !seen[name] {
			t.Errorf("tool %q is missing from the manifest", name)
		}
	}
	for _, tool := range manifest.Tools {
		if tool.Name == "train.watch" {
			t.Errorf("manifest contains train.watch")
		}
	}
	wantOrder := []string{
		"train.config",
		"train.accept",
		"train.cancel",
		"train.retry",
		"train.submit",
		"train.events",
		"train.pause",
		"train.report",
		"train.resume",
		"train.status",
		"train.sync",
	}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Errorf("manifest tool order = %v, want %v", gotOrder, wantOrder)
	}
}

// TestToolsInputSchemas checks tool input schemas expose path, query and body properties as documented.
func TestToolsInputSchemas(t *testing.T) {
	raw, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("generating the manifest: %v", err)
	}
	var manifest toolsManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decoding the manifest: %v", err)
	}
	byName := map[string]toolsManifestEntry{}
	for _, tool := range manifest.Tools {
		byName[tool.Name] = tool
	}
	const projectDescription = "Project full name owner/repo; omitted uses the current session's default project; HTTP calls without a session and train.event subscriptions must provide it."
	for _, tool := range manifest.Tools {
		properties := schemaProperties(t, tool.InputSchema)
		project, ok := properties["project"].(map[string]any)
		if !ok {
			t.Errorf("%s input schema has no project property: %v", tool.Name, keysAny(properties))
			continue
		}
		if project["type"] != "string" || project["description"] != projectDescription {
			t.Errorf("%s project property = %#v, want described string", tool.Name, project)
		}
		if slices.Contains(schemaRequired(t, tool.InputSchema), "project") {
			t.Errorf("%s project property is required, want optional", tool.Name)
		}
		if body, ok := properties["body"].(map[string]any); ok {
			bodyProperties, _ := body["properties"].(map[string]any)
			if _, hasProject := bodyProperties["project"]; hasProject {
				t.Errorf("%s body schema includes project", tool.Name)
			}
			if body["additionalProperties"] != false {
				t.Errorf("%s body additionalProperties = %v, want false", tool.Name, body["additionalProperties"])
			}
		}
	}

	status := byName["train.status"]
	statusProperties := schemaProperties(t, status.InputSchema)
	if _, ok := statusProperties["target"]; !ok {
		t.Errorf("train.status input schema has no target property: %v", statusProperties)
	}
	if !slices.Equal(schemaRequired(t, status.InputSchema), []string{"target"}) {
		t.Errorf("train.status required = %v, want [target]", schemaRequired(t, status.InputSchema))
	}
	if _, hasBody := statusProperties["body"]; hasBody {
		t.Errorf("train.status input schema carries a body property")
	}

	submit := byName["train.submit"]
	submitProperties := schemaProperties(t, submit.InputSchema)
	if _, ok := submitProperties["body"]; !ok {
		t.Errorf("train.submit input schema has no body property: %v", keysAny(submitProperties))
	}
	if got := keysAny(submitProperties); !slices.Equal(got, []string{"body", "project"}) {
		t.Errorf("train.submit input schema properties = %v, want [body project]", got)
	}
	if !slices.Equal(schemaRequired(t, submit.InputSchema), []string{"body"}) {
		t.Errorf("train.submit required = %v, want [body]", schemaRequired(t, submit.InputSchema))
	}
	body, _ := submitProperties["body"].(map[string]any)
	bodyRequired := schemaRequired(t, body)
	for _, name := range []string{"target", "branch", "head", "base", "requested_by"} {
		if !slices.Contains(bodyRequired, name) {
			t.Errorf("train.submit body required %v lacks %q", bodyRequired, name)
		}
	}
	if slices.Contains(bodyRequired, "tag") || slices.Contains(bodyRequired, "mode") || slices.Contains(bodyRequired, "reason") {
		t.Errorf("train.submit body required %v includes an optional field", bodyRequired)
	}
	if got := body["additionalProperties"]; got != false {
		t.Errorf("train.submit body additionalProperties = %v, want false", got)
	}

	cancel := byName["train.cancel"]
	cancelProperties := schemaProperties(t, cancel.InputSchema)
	if _, ok := cancelProperties["id"]; !ok {
		t.Errorf("train.cancel input schema has no id property")
	}
	if _, ok := cancelProperties["body"]; !ok {
		t.Errorf("train.cancel input schema has no body property")
	}
	if got := keysAny(cancelProperties); !slices.Equal(got, []string{"body", "id", "project"}) {
		t.Errorf("train.cancel input schema properties = %v, want [body id project]", got)
	}
	gotCancelRequired := schemaRequired(t, cancel.InputSchema)
	slices.Sort(gotCancelRequired)
	if !slices.Equal(gotCancelRequired, []string{"body", "id"}) {
		t.Errorf("train.cancel required = %v, want [id body]", gotCancelRequired)
	}

	events := byName["train.events"]
	eventProperties := schemaProperties(t, events.InputSchema)
	for _, name := range []string{"project", "target", "since", "wait", "limit", "until"} {
		if _, ok := eventProperties[name]; !ok {
			t.Errorf("train.events input schema has no %q property", name)
		}
	}
	if !slices.Equal(schemaRequired(t, events.InputSchema), []string{"target"}) {
		t.Errorf("train.events required = %v, want [target]", schemaRequired(t, events.InputSchema))
	}

	config := byName["train.config"]
	configProperties := schemaProperties(t, config.InputSchema)
	if got := keysAny(configProperties); !slices.Equal(got, []string{"project"}) {
		t.Errorf("train.config input schema properties = %v, want [project]", got)
	}
	if len(schemaRequired(t, config.InputSchema)) != 0 {
		t.Errorf("train.config input schema has required fields: %v", schemaRequired(t, config.InputSchema))
	}
}

// TestToolsGeneratedSchemasAcceptContractValues checks generated schemas accept documented request and response values.
func TestToolsGeneratedSchemasAcceptContractValues(t *testing.T) {
	raw, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("generating the manifest: %v", err)
	}
	var manifest toolsManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decoding the manifest: %v", err)
	}
	byName := map[string]toolsManifestEntry{}
	for _, tool := range manifest.Tools {
		byName[tool.Name] = tool
	}

	submit := byName["train.submit"]
	submitSchema := submit.OutputSchema
	submitState, ok := schemaProperties(t, submitSchema)["state"].(map[string]any)
	if !ok {
		t.Fatalf("train.submit output schema has no state property: %#v", submitSchema)
	}
	states := []string{"accepted", "checking", "passed", "failed"}
	enum := stringSlice(submitState["enum"])
	wantEnum := append([]string(nil), states...)
	slices.Sort(enum)
	slices.Sort(wantEnum)
	if !slices.Equal(enum, wantEnum) {
		t.Errorf("train.submit output state enum = %v, want %v", stringSlice(submitState["enum"]), states)
	}
	resolvedSubmit := resolveJSONSchema(t, submitSchema)
	for _, state := range states {
		doc := map[string]any{
			"segment_id":      float64(1),
			"state":           state,
			"position":        float64(1),
			"accepted_at":     "2026-12-14T09:00:00Z",
			"voided_segments": []any{},
			"cursor":          float64(2),
		}
		if err := resolvedSubmit.Validate(doc); err != nil {
			t.Errorf("train.submit output schema rejects state %q: %v", state, err)
		}
	}

	statusInput := byName["train.status"].InputSchema
	resolvedInput := resolveJSONSchema(t, statusInput)
	for _, valid := range []map[string]any{
		{"target": "main"},
		{"target": "main", "project": "owner/repo"},
	} {
		if err := resolvedInput.Validate(valid); err != nil {
			t.Errorf("train.status input schema rejects %v: %v", valid, err)
		}
	}
	for _, invalid := range []map[string]any{
		{"target": "main", "project": 1},
		{"target": "main", "extra": true},
	} {
		if err := resolvedInput.Validate(invalid); err == nil {
			t.Errorf("train.status input schema accepts invalid %v", invalid)
		}
	}

	statusOutput := byName["train.status"].OutputSchema
	defs, ok := statusOutput["$defs"].(map[string]any)
	if !ok {
		t.Fatalf("train.status output schema has no $defs: %#v", keysAny(statusOutput))
	}
	paused, ok := defs["PausedStatus"].(map[string]any)
	if !ok {
		t.Fatalf("train.status output schema has no PausedStatus: %#v", keysAny(defs))
	}
	resolvedPaused := resolveJSONSchema(t, paused)
	if err := resolvedPaused.Validate(false); err != nil {
		t.Errorf("published PausedStatus schema rejects false: %v", err)
	}
	if err := resolvedPaused.Validate(map[string]any{
		"since":  "2026-12-14T09:50:00Z",
		"reason": "GitHub incident",
	}); err != nil {
		t.Errorf("published PausedStatus schema rejects pause object: %v", err)
	}
	if err := resolvedPaused.Validate(true); err == nil {
		t.Error("published PausedStatus schema accepts true")
	}
	resource, ok := defs["ResourceStatus"].(map[string]any)
	if !ok {
		t.Fatalf("train.status output schema has no ResourceStatus: %#v", keysAny(defs))
	}
	resourceProps, _ := resource["properties"].(map[string]any)
	maxSchema, ok := resourceProps["max_concurrent_jobs"].(map[string]any)
	if !ok {
		t.Fatalf("published ResourceStatus has no max_concurrent_jobs: %#v", keysAny(resourceProps))
	}
	if !schemaAllowsTypes(t, maxSchema, "null", "integer") {
		t.Errorf("published max_concurrent_jobs schema = %#v, want nullable integer", maxSchema)
	}
}

func schemaProperties(t *testing.T, schema map[string]any) map[string]any {
	t.Helper()
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("schema has no properties: %v", schema)
	}
	return properties
}

func schemaRequired(t *testing.T, schema map[string]any) []string {
	t.Helper()
	raw, ok := schema["required"]
	if !ok {
		return nil
	}
	items, ok := raw.([]any)
	if !ok {
		t.Fatalf("schema required is %T, want array", raw)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.(string))
	}
	return out
}

func keysAny(values map[string]any) []string {
	out := make([]string, 0, len(values))
	for key := range values {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}
