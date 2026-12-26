package train

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// TestToolsManifestEntries checks tool names, methods, paths, ordering, annotations and output schema presence.
func TestToolsManifestEntries(t *testing.T) {
	assertToolsManifestEntries(t, generatedToolsManifest(t))
}

// TestToolsInputSchemas checks tool input schemas expose path, query and body properties as documented.
func TestToolsInputSchemas(t *testing.T) {
	assertToolsInputSchemasForOperations(t, generatedToolsManifest(t))
}

// TestToolsGeneratedSchemasAcceptContractValues checks generated schemas accept documented request and response values.
func TestToolsGeneratedSchemasAcceptContractValues(t *testing.T) {
	manifest := generatedToolsManifest(t)
	byName := manifestToolsByName(manifest)

	submit, ok := byName["train.submit"]
	if !ok {
		t.Fatal("train.submit is missing from the manifest")
	}
	assertSubmitResponseStateSchema(t, submit.OutputSchema, "train.submit output")

	status, ok := byName["train.status"]
	if !ok {
		t.Fatal("train.status is missing from the manifest")
	}
	resolvedInput := resolveJSONSchema(t, status.InputSchema)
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

	statusOutput := status.OutputSchema
	defs, ok := statusOutput["$defs"].(map[string]any)
	if !ok {
		t.Fatalf("train.status output schema has no $defs: %#v", keysAny(statusOutput))
	}
	paused, ok := defs["PausedStatus"].(map[string]any)
	if !ok {
		t.Fatalf("train.status output schema has no PausedStatus: %#v", keysAny(defs))
	}
	assertPausedStatusSchemaValues(t, resolveJSONSchema(t, paused), "published PausedStatus schema")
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

	segment, ok := byName["train.segment"]
	if !ok {
		t.Fatal("train.segment is missing from the manifest")
	}
	resolvedSegment := resolveJSONSchema(t, segment.OutputSchema)
	for _, state := range contractFixtureSegmentResponseState {
		value := map[string]any{
			"segment_id":       float64(7),
			"target":           "main",
			"branch":           "segment/7",
			"base":             "base",
			"head":             "head",
			"tag":              "",
			"state":            state,
			"accepted_failure": false,
			"failed":           false,
		}
		if err := resolvedSegment.Validate(value); err != nil {
			t.Errorf("train.segment output schema rejects state %q: %v", state, err)
		}
	}
	failedWithoutEvidence := map[string]any{
		"segment_id":       float64(7),
		"target":           "main",
		"branch":           "segment/7",
		"base":             "base",
		"head":             "head",
		"tag":              "",
		"state":            "failed",
		"accepted_failure": false,
		"failed":           true,
	}
	if err := resolvedSegment.Validate(failedWithoutEvidence); err != nil {
		t.Errorf("train.segment output schema rejects failed=true without failure evidence: %v", err)
	}
	upgradedVoidedWithoutReason := map[string]any{
		"segment_id":       float64(7),
		"target":           "main",
		"branch":           "segment/7",
		"base":             "base",
		"head":             "head",
		"tag":              "",
		"state":            "voided",
		"accepted_failure": false,
		"failed":           false,
		"voided": map[string]any{
			"reason":        "",
			"reason_detail": "",
			"at":            "2026-12-14T09:00:00Z",
		},
	}
	if err := resolvedSegment.Validate(upgradedVoidedWithoutReason); err != nil {
		t.Errorf("train.segment output schema rejects upgraded voided segment with empty reason: %v", err)
	}
	for _, name := range []string{"train.status", "train.submit", "train.cancel", "train.retry", "train.accept", "train.sync"} {
		tool, ok := byName[name]
		if !ok {
			t.Errorf("%s is missing from the manifest", name)
			continue
		}
		properties := schemaProperties(t, tool.OutputSchema)
		if _, ok := properties["cursor"]; ok {
			t.Errorf("%s output schema exposes public cursor property", name)
		}
	}
}

func assertToolsManifestEntries(t *testing.T, manifest toolsManifest) {
	t.Helper()
	expected := make(map[string]contractOperationFixture, len(contractFixtureOperations))
	exported := 0
	for _, fixture := range contractFixtureOperations {
		if fixture.Exported {
			expected[fixture.ID] = fixture
			exported++
		}
	}
	if len(manifest.Tools) != exported || len(manifest.Tools) != len(contractFixtureManifestOrder) {
		t.Fatalf("manifest has %d tools, want %d", len(manifest.Tools), exported)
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
		if seen[tool.Name] {
			t.Errorf("tool %q appears more than once", tool.Name)
		}
		seen[tool.Name] = true
		if tool.Method != want.Method {
			t.Errorf("%s method = %s, want %s", tool.Name, tool.Method, want.Method)
		}
		if tool.Path != want.OpenAPIPath {
			t.Errorf("%s path = %s, want %s", tool.Name, tool.Path, want.OpenAPIPath)
		}
		if tool.Title == "" || tool.Description == "" {
			t.Errorf("%s title %q or description %q is empty", tool.Name, tool.Title, tool.Description)
		}
		if tool.Annotations.ReadOnlyHint != want.ReadOnly {
			t.Errorf("%s readOnlyHint = %v, want %v", tool.Name, tool.Annotations.ReadOnlyHint, want.ReadOnly)
		}
		if tool.Annotations.IdempotentHint != want.Idempotent {
			t.Errorf("%s idempotentHint = %v, want %v", tool.Name, tool.Annotations.IdempotentHint, want.Idempotent)
		}
		if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint != want.Destructive {
			t.Errorf("%s destructiveHint = %v, want %v", tool.Name, tool.Annotations.DestructiveHint, want.Destructive)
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
		if tool.OutputSchema == nil || tool.OutputSchema["type"] != "object" {
			t.Errorf("%s output schema = %#v, want an object schema", tool.Name, tool.OutputSchema)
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
	if !slices.Equal(gotOrder, contractFixtureManifestOrder) {
		t.Errorf("manifest tool order = %v, want %v", gotOrder, contractFixtureManifestOrder)
	}
	byName := manifestToolsByName(manifest)
	for _, removed := range []string{"train.events", "train.watch", "train.event"} {
		if _, ok := byName[removed]; ok {
			t.Errorf("manifest contains removed tool %q", removed)
		}
	}
}

func assertToolsInputSchemasForOperations(t *testing.T, manifest toolsManifest, ids ...string) {
	t.Helper()
	if len(ids) == 0 {
		for _, fixture := range contractFixtureOperations {
			if fixture.Exported {
				ids = append(ids, fixture.ID)
			}
		}
	}
	byName := manifestToolsByName(manifest)
	for _, id := range ids {
		operationFixture := contractOperationFixtureByID(t, id)
		var entryFixture contractManifestEntryFixture
		found := false
		for _, entry := range contractFixtureManifestEntries {
			if entry.Name == id {
				entryFixture = entry
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("manifest entry fixture %q is missing", id)
		}
		tool, ok := byName[id]
		if !ok {
			t.Errorf("tool %q is missing from the manifest", id)
			continue
		}
		if tool.InputSchema["type"] != "object" || tool.InputSchema["additionalProperties"] != false {
			t.Errorf("%s input schema root = %#v, want closed object", id, tool.InputSchema)
		}
		properties := schemaProperties(t, tool.InputSchema)
		gotProperties := keysAny(properties)
		wantProperties := append([]string(nil), entryFixture.InputProperties...)
		slices.Sort(wantProperties)
		if !slices.Equal(gotProperties, wantProperties) {
			t.Errorf("%s input properties = %v, want %v", id, gotProperties, wantProperties)
		}
		gotRequired := schemaRequired(t, tool.InputSchema)
		slices.Sort(gotRequired)
		wantRequired := append([]string(nil), entryFixture.InputRequired...)
		slices.Sort(wantRequired)
		if !slices.Equal(gotRequired, wantRequired) {
			t.Errorf("%s input required = %v, want %v", id, gotRequired, wantRequired)
		}
		project, ok := properties["project"].(map[string]any)
		if !ok {
			t.Errorf("%s input schema has no project property: %v", id, gotProperties)
		} else if project["type"] != "string" || project["description"] != contractFixtureProjectDescription {
			t.Errorf("%s project property = %#v, want described string", id, project)
		}
		if slices.Contains(gotRequired, "project") {
			t.Errorf("%s project property is required, want optional", id)
		}
		if !slices.Equal(tool.SuccessMediaTypes, []string{"application/json"}) {
			t.Errorf("%s success media types = %v, want [application/json]", id, tool.SuccessMediaTypes)
		}
		body, hasBody := properties["body"]
		if hasBody != operationFixture.HasRequestBody {
			t.Errorf("%s body property present = %v, want %v", id, hasBody, operationFixture.HasRequestBody)
		}
		for name, rawProperty := range properties {
			switch name {
			case "project":
				continue
			case "body":
				if !operationFixture.HasRequestBody {
					continue
				}
				bodySchema, _ := body.(map[string]any)
				if bodySchema["type"] != "object" || bodySchema["additionalProperties"] != false {
					t.Errorf("%s body schema = %#v, want closed object", id, bodySchema)
				}
				bodyProperties := schemaProperties(t, bodySchema)
				if _, hasProject := bodyProperties["project"]; hasProject {
					t.Errorf("%s body schema includes project", id)
				}
				gotBodyProperties := keysAny(bodyProperties)
				wantBodyProperties := append([]string(nil), operationFixture.BodyProps...)
				slices.Sort(wantBodyProperties)
				if !slices.Equal(gotBodyProperties, wantBodyProperties) {
					t.Errorf("%s body properties = %v, want %v", id, gotBodyProperties, wantBodyProperties)
				}
				gotBodyRequired := schemaRequired(t, bodySchema)
				slices.Sort(gotBodyRequired)
				wantBodyRequired := append([]string(nil), operationFixture.BodyRequired...)
				slices.Sort(wantBodyRequired)
				if !slices.Equal(gotBodyRequired, wantBodyRequired) {
					t.Errorf("%s body required = %v, want %v", id, gotBodyRequired, wantBodyRequired)
				}
				for fieldName, rawProperty := range bodyProperties {
					schema, _ := rawProperty.(map[string]any)
					wantType := "string"
					if id == "train.claim" && fieldName == "segments" {
						wantType = "integer"
					}
					if schema["type"] != wantType {
						t.Errorf("%s body property %s schema = %#v, want %s", id, fieldName, rawProperty, wantType)
					}
				}
			case "id":
				schema, _ := rawProperty.(map[string]any)
				if schema["type"] != "integer" {
					t.Errorf("%s path id schema = %#v, want integer", id, rawProperty)
				}
			default:
				schema, _ := rawProperty.(map[string]any)
				if schema["type"] != "string" {
					t.Errorf("%s property %s schema = %#v, want string", id, name, rawProperty)
				}
			}
		}
	}
}

func assertDescriptorManifestContract(t *testing.T, manifest toolsManifest) {
	t.Helper()
	exportedOperations := 0
	for _, declared := range trainOperations {
		if declared.Descriptor().Tool != nil {
			exportedOperations++
		}
	}
	if len(manifest.Tools) != exportedOperations {
		t.Fatalf("manifest has %d tools, want %d", len(manifest.Tools), exportedOperations)
	}
	byID := make(map[string]toolsManifestEntry, len(manifest.Tools))
	for _, tool := range manifest.Tools {
		if _, duplicate := byID[tool.Name]; duplicate {
			t.Errorf("tool %q appears more than once", tool.Name)
		}
		byID[tool.Name] = tool
	}
	for _, removed := range []string{"train.events", "train.watch", "train.event"} {
		if _, ok := byID[removed]; ok {
			t.Errorf("manifest contains removed tool %q", removed)
		}
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		if descriptor.Tool == nil {
			t.Errorf("%s exports no tool", descriptor.ID)
			continue
		}
		if !slices.Equal(descriptor.Tool.Servers, []string{"devflow"}) {
			t.Errorf("%s tool servers = %v, want [devflow]", descriptor.ID, descriptor.Tool.Servers)
		}
		tool, ok := byID[descriptor.ID]
		if !ok {
			t.Errorf("tool %q is missing from the manifest", descriptor.ID)
			continue
		}
		if tool.Name != descriptor.ID {
			t.Errorf("tool name = %q, want operationId %q", tool.Name, descriptor.ID)
		}
		if tool.Title != descriptor.Summary {
			t.Errorf("%s title = %q, want %q", descriptor.ID, tool.Title, descriptor.Summary)
		}
		if tool.Description == "" || tool.Description != descriptor.Description {
			t.Errorf("%s description = %q, want operation description %q", descriptor.ID, tool.Description, descriptor.Description)
		}
		if tool.Method != descriptor.Method || tool.Path != openAPIPath(descriptor.Path) {
			t.Errorf("%s targets %s %s, want %s %s", descriptor.ID, tool.Method, tool.Path, descriptor.Method, openAPIPath(descriptor.Path))
		}
		extension := descriptor.Tool.Extension(descriptor.Method)
		if tool.Annotations.ReadOnlyHint != extension.ReadOnly ||
			tool.Annotations.IdempotentHint != extension.Idempotent ||
			tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint != extension.Destructive {
			t.Errorf("%s annotations = %+v, want readOnly:%v destructive:%v idempotent:%v",
				descriptor.ID, tool.Annotations, extension.ReadOnly, extension.Destructive, extension.Idempotent)
		}
		if tool.Annotations.OpenWorldHint != nil {
			t.Errorf("%s openWorldHint = %v, want unset", descriptor.ID, *tool.Annotations.OpenWorldHint)
		}
		expectedProperties := make([]string, 0, 8)
		if descriptor.Input != nil {
			expectedProperties = append(expectedProperties, taggedFieldNames(descriptor.Input, "path")...)
			expectedProperties = append(expectedProperties, taggedFieldNames(descriptor.Input, "query")...)
		}
		if descriptor.Request != nil {
			expectedProperties = append(expectedProperties, "body")
		}
		slices.Sort(expectedProperties)
		gotProperties := keysAny(schemaProperties(t, tool.InputSchema))
		if !slices.Equal(gotProperties, expectedProperties) {
			t.Errorf("%s input schema properties = %v, want %v", descriptor.ID, gotProperties, expectedProperties)
		}
		expectedRequired := append([]string(nil), taggedFieldNamesOrNil(descriptor.Input, "path")...)
		if descriptor.Request != nil && descriptor.Request.Required {
			expectedRequired = append(expectedRequired, "body")
		}
		slices.Sort(expectedRequired)
		gotRequired := schemaRequired(t, tool.InputSchema)
		slices.Sort(gotRequired)
		if !slices.Equal(gotRequired, expectedRequired) {
			t.Errorf("%s input schema required = %v, want %v", descriptor.ID, gotRequired, expectedRequired)
		}
		if tool.OutputSchema == nil || tool.OutputSchema["type"] != "object" {
			t.Errorf("%s output schema = %#v, want an object schema", descriptor.ID, tool.OutputSchema)
		}
		if !slices.Equal(tool.SuccessMediaTypes, []string{"application/json"}) {
			t.Errorf("%s success media types = %v, want [application/json]", descriptor.ID, tool.SuccessMediaTypes)
		}
	}
}

func assertManifestOutputSchemas(t *testing.T, manifest toolsManifest) {
	t.Helper()
	exportedOperations := 0
	for _, declared := range trainOperations {
		if declared.Descriptor().Tool != nil {
			exportedOperations++
		}
	}
	if len(manifest.Tools) != exportedOperations {
		t.Fatalf("manifest has %d tools, want %d", len(manifest.Tools), exportedOperations)
	}
	expected := make(map[string]contractManifestEntryFixture, len(contractFixtureManifestEntries))
	for _, fixture := range contractFixtureManifestEntries {
		expected[fixture.Name] = fixture
	}
	byName := make(map[string]toolsManifestEntry, len(manifest.Tools))
	for _, tool := range manifest.Tools {
		if _, duplicate := byName[tool.Name]; duplicate {
			t.Errorf("tool %q appears more than once", tool.Name)
		}
		byName[tool.Name] = tool
		if _, ok := expected[tool.Name]; !ok {
			t.Errorf("unexpected tool %q in manifest", tool.Name)
		}
	}
	for _, removed := range []string{"train.events", "train.watch", "train.event"} {
		if _, ok := byName[removed]; ok {
			t.Errorf("manifest contains removed tool %q", removed)
		}
	}
	for name, fixture := range expected {
		tool, ok := byName[name]
		if !ok {
			t.Errorf("tool %q is missing from the manifest", name)
			continue
		}
		if tool.OutputSchema == nil || tool.OutputSchema["type"] != "object" {
			t.Errorf("%s output schema = %#v, want an object schema", name, tool.OutputSchema)
			continue
		}
		gotProperties := keysAny(schemaProperties(t, tool.OutputSchema))
		wantProperties := append([]string(nil), fixture.OutputProperties...)
		slices.Sort(wantProperties)
		if !slices.Equal(gotProperties, wantProperties) {
			t.Errorf("%s output properties = %v, want %v", name, gotProperties, wantProperties)
		}
		gotRequired := schemaRequired(t, tool.OutputSchema)
		slices.Sort(gotRequired)
		wantRequired := append([]string(nil), fixture.OutputRequired...)
		slices.Sort(wantRequired)
		if !slices.Equal(gotRequired, wantRequired) {
			t.Errorf("%s output required = %v, want %v", name, gotRequired, wantRequired)
		}
	}
}

func generatedToolsManifest(t *testing.T) toolsManifest {
	t.Helper()
	raw, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("generating the manifest: %v", err)
	}
	var manifest toolsManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decoding the manifest: %v", err)
	}
	return manifest
}

func manifestToolsByName(manifest toolsManifest) map[string]toolsManifestEntry {
	byName := make(map[string]toolsManifestEntry, len(manifest.Tools))
	for _, tool := range manifest.Tools {
		byName[tool.Name] = tool
	}
	return byName
}

func taggedFieldNamesOrNil(typ reflect.Type, tagName string) []string {
	if typ == nil {
		return nil
	}
	return taggedFieldNames(typ, tagName)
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
