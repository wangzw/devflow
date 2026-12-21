package train

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
	"github.com/vislake/speed/pkg/mcp/manifest"
)

func generateOpenAPIDocument() ([]byte, error) {
	document, err := openapigen.Generate(trainOpenAPITitle, "v1", trainOperations)
	if err != nil {
		return nil, fmt.Errorf("generating the train OpenAPI fragment: %w", err)
	}
	return document, nil
}

type toolsManifest struct {
	Tools []toolsManifestEntry `json:"tools"`
}

type toolsManifestEntry struct {
	Name              string                   `json:"name"`
	Title             string                   `json:"title,omitempty"`
	Description       string                   `json:"description,omitempty"`
	Method            string                   `json:"method"`
	Path              string                   `json:"path"`
	Annotations       toolsManifestAnnotations `json:"annotations"`
	SuccessMediaTypes []string                 `json:"success_media_types"`
	InputSchema       map[string]any           `json:"inputSchema"`
	OutputSchema      map[string]any           `json:"outputSchema,omitempty"`
}

type toolsManifestAnnotations struct {
	DestructiveHint *bool `json:"destructiveHint,omitempty"`
	IdempotentHint  bool  `json:"idempotentHint"`
	OpenWorldHint   *bool `json:"openWorldHint,omitempty"`
	ReadOnlyHint    bool  `json:"readOnlyHint"`
}

func generateToolsManifest() ([]byte, error) {
	document, err := generateOpenAPIDocument()
	if err != nil {
		return nil, err
	}
	spec := trainSpec
	spec.Document = document
	built, err := toolsManifestFromSpec(spec)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(built); err != nil {
		return nil, fmt.Errorf("encoding the train MCP tool manifest: %w", err)
	}
	return []byte(out.String()), nil
}

func toolsManifestFromSpec(spec speedhttp.Spec) (toolsManifest, error) {
	servers, err := manifest.Build(
		[]core.Resource[speedhttp.Spec]{{Module: ModuleName, Value: spec}},
		manifest.Options{DeclaredEndpoints: []string{spec.Endpoint}, Servers: []string{"devflow"}},
	)
	if err != nil {
		return toolsManifest{}, fmt.Errorf("building the train MCP tool manifest: %w", err)
	}
	if len(servers) != 1 || servers[0].Name != "devflow" {
		return toolsManifest{}, fmt.Errorf("building the train MCP tool manifest: got %d servers, want one named devflow", len(servers))
	}
	entries := make([]toolsManifestEntry, 0, len(servers[0].Tools))
	for _, tool := range servers[0].Tools {
		entry, err := manifestEntryFromTool(tool, spec)
		if err != nil {
			return toolsManifest{}, fmt.Errorf("building the tool manifest entry of %s: %w", tool.Definition.Name, err)
		}
		entries = append(entries, entry)
	}
	return toolsManifest{Tools: entries}, nil
}

func manifestEntryFromTool(tool manifest.Tool, spec speedhttp.Spec) (toolsManifestEntry, error) {
	if tool.Definition == nil {
		return toolsManifestEntry{}, fmt.Errorf("the tool has no definition")
	}
	if tool.Definition.Annotations == nil {
		return toolsManifestEntry{}, fmt.Errorf("the tool has no annotations")
	}
	root := spec.APIRoot()
	if !strings.HasPrefix(tool.Path, root) {
		return toolsManifestEntry{}, fmt.Errorf("path %q does not start with the API root %q", tool.Path, root)
	}
	path := strings.TrimPrefix(tool.Path, root)
	if path == "" {
		return toolsManifestEntry{}, fmt.Errorf("path %q is empty after removing the API root %q", tool.Path, root)
	}
	inputSchema, ok := tool.Definition.InputSchema.(map[string]any)
	if !ok {
		return toolsManifestEntry{}, fmt.Errorf("input schema has type %T, want map[string]any", tool.Definition.InputSchema)
	}
	mediaTypes := []string{}
	if tool.SuccessMediaType != "" {
		mediaTypes = []string{tool.SuccessMediaType}
	}
	entry := toolsManifestEntry{
		Name:        tool.Definition.Name,
		Title:       tool.Definition.Title,
		Description: tool.Definition.Description,
		Method:      tool.Method,
		Path:        path,
		Annotations: toolsManifestAnnotations{
			DestructiveHint: cloneBoolPtr(tool.Definition.Annotations.DestructiveHint),
			IdempotentHint:  tool.Definition.Annotations.IdempotentHint,
			OpenWorldHint:   cloneBoolPtr(tool.Definition.Annotations.OpenWorldHint),
			ReadOnlyHint:    tool.Definition.Annotations.ReadOnlyHint,
		},
		SuccessMediaTypes: mediaTypes,
		InputSchema:       inputSchema,
	}
	if tool.Definition.OutputSchema != nil {
		outputSchema, ok := tool.Definition.OutputSchema.(map[string]any)
		if !ok {
			return toolsManifestEntry{}, fmt.Errorf("output schema has type %T, want map[string]any", tool.Definition.OutputSchema)
		}
		entry.OutputSchema = outputSchema
	}
	return entry, nil
}

func cloneBoolPtr(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func baseMediaType(mediaType string) string {
	parsed, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(mediaType))
	}
	return strings.ToLower(parsed)
}

// TestToolsManifestMatchesGenerated runs the shared MCP manifest byte-for-byte check; contract_files_test.go owns the generated-artifact consistency helpers.
func TestToolsManifestMatchesGenerated(t *testing.T) {
	assertToolsManifestMatchesGenerated(t)
}

// TestToolsManifestUsesUnifiedErrorCodes checks exported tool descriptions use the unified invalid-argument code, no stale invalid-request text, and only platform URN formats.
func TestToolsManifestUsesUnifiedErrorCodes(t *testing.T) {
	raw, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("generating the MCP tool manifest: %v", err)
	}
	if bytes.Contains(raw, []byte("invalid-request")) {
		t.Errorf("manifest contains stale invalid-request text")
	}
	assertOnlyPlatformURNFormats(t, "tools manifest", raw)
	var manifest toolsManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decoding the manifest: %v", err)
	}
	for _, tool := range manifest.Tools {
		if !strings.Contains(tool.Description, "invalid-argument") {
			t.Errorf("%s description lacks invalid-argument: %q", tool.Name, tool.Description)
		}
	}
}

// TestToolsGenerationIsStable runs the shared MCP manifest generation stability check; contract_files_test.go owns the generated-artifact consistency helpers.
func TestToolsGenerationIsStable(t *testing.T) {
	assertToolsGenerationIsStable(t)
}

// TestToolsManifestFormatting checks the frozen manifest envelope, indentation, trailing newline and HTML escaping behavior.
func TestToolsManifestFormatting(t *testing.T) {
	raw, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("generating the manifest: %v", err)
	}
	if !bytes.HasSuffix(raw, []byte("\n")) {
		t.Errorf("manifest lacks a trailing newline")
	}
	if !bytes.HasPrefix(raw, []byte("{\n  \"tools\": [")) {
		t.Errorf("manifest prefix = %q, want two-space indented tools object", raw[:min(len(raw), 40)])
	}
	if bytes.Contains(raw, []byte(`\u003c`)) || bytes.Contains(raw, []byte(`\u003e`)) || bytes.Contains(raw, []byte(`\u0026`)) {
		t.Errorf("manifest contains HTML-escaped characters")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("decoding manifest: %v", err)
	}
	if len(top) != 1 {
		var topKeys []string
		for key := range top {
			topKeys = append(topKeys, key)
		}
		slices.Sort(topKeys)
		t.Errorf("manifest top-level keys = %v, want only tools", topKeys)
	}
	if _, ok := top["tools"]; !ok {
		t.Errorf("manifest has no tools member")
	}
}

// TestToolsDescriptionFallback checks tool descriptions fall back to the operation description.
func TestToolsDescriptionFallback(t *testing.T) {
	type fallbackResponse struct {
		Value string `json:"value" required:"true"`
	}
	success := []speedhttp.Response{jsonSuccess("ok")}
	ops := speedhttp.Operations{
		speedhttp.NewOperation[struct{}, fallbackResponse](
			"train.a", http.MethodGet, "/a", "summary-a", "description-a", nil,
			success,
			speedhttp.Public(),
			speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}, Description: "tool-a", ReadOnly: boolPtr(true), Destructive: boolPtr(false), Idempotent: boolPtr(true)}),
		),
		speedhttp.NewOperation[struct{}, fallbackResponse](
			"train.b", http.MethodGet, "/b", "summary-b", "description-b", nil,
			success,
			speedhttp.Public(),
			speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}, ReadOnly: boolPtr(true), Destructive: boolPtr(false), Idempotent: boolPtr(true)}),
		),
		speedhttp.NewOperation[struct{}, fallbackResponse](
			"train.c", http.MethodGet, "/c", "summary-c", "", nil,
			success,
			speedhttp.Public(),
			speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}, ReadOnly: boolPtr(true), Destructive: boolPtr(false), Idempotent: boolPtr(true)}),
		),
	}
	document, err := openapigen.Generate("test", "1", ops)
	if err != nil {
		t.Fatalf("generating the test fragment: %v", err)
	}
	built, err := toolsManifestFromSpec(speedhttp.Spec{Endpoint: "api", Document: document})
	if err != nil {
		t.Fatalf("building the test manifest: %v", err)
	}
	want := map[string]string{
		"train.a": "tool-a",
		"train.b": "description-b",
		"train.c": "summary-c",
	}
	if len(built.Tools) != len(want) {
		t.Fatalf("manifest has %d tools, want %d", len(built.Tools), len(want))
	}
	for _, tool := range built.Tools {
		if tool.Description != want[tool.Name] {
			t.Errorf("%s description = %q, want %q", tool.Name, tool.Description, want[tool.Name])
		}
	}
}

// TestToolsManifestFiltersOtherServers checks only operations exported to the devflow server enter the manifest.
func TestToolsManifestFiltersOtherServers(t *testing.T) {
	type response struct {
		Value string `json:"value" required:"true"`
	}
	ops := speedhttp.Operations{
		speedhttp.NewOperation[struct{}, response](
			"train.other", http.MethodGet, "/other", "summary", "description", nil,
			[]speedhttp.Response{jsonSuccess("ok")},
			speedhttp.Public(),
			speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"other"}}),
		),
		speedhttp.NewOperation[struct{}, response](
			"train.kept", http.MethodGet, "/kept", "summary", "description", nil,
			[]speedhttp.Response{jsonSuccess("ok")},
			speedhttp.Public(),
			speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
		),
	}
	document, err := openapigen.Generate("devflow", "v1", ops)
	if err != nil {
		t.Fatalf("generating the test fragment: %v", err)
	}
	built, err := toolsManifestFromSpec(speedhttp.Spec{Endpoint: "api", Document: document})
	if err != nil {
		t.Fatalf("building the test manifest: %v", err)
	}
	var names []string
	for _, tool := range built.Tools {
		names = append(names, tool.Name)
	}
	if !slices.Equal(names, []string{"train.kept"}) {
		t.Errorf("manifest tools = %v, want [train.kept]", names)
	}
	var decoded map[string]any
	if err := json.Unmarshal(document, &decoded); err != nil {
		t.Fatalf("decoding fragment: %v", err)
	}
	kept := operationAt(t, decoded, "get", "/kept")
	extension, _ := kept[speedhttp.ToolExtensionKey].(map[string]any)
	servers, _ := extension["servers"].([]any)
	if !slices.Equal(servers, []any{"devflow"}) {
		t.Errorf("kept operation servers = %v, want [devflow]", servers)
	}
}
