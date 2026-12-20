package train

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
)

// TestToolsManifestMatchesGenerated checks that the committed MCP tool manifest matches generated output byte for byte.
func TestToolsManifestMatchesGenerated(t *testing.T) {
	generated, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("generating the MCP tool manifest: %v", err)
	}
	if os.Getenv("UPDATE") == "1" {
		if err = os.MkdirAll("mcp", 0o755); err != nil {
			t.Fatalf("creating mcp directory: %v", err)
		}
		if err = os.WriteFile("mcp/tools.json", generated, 0o644); err != nil {
			t.Fatalf("writing mcp/tools.json: %v", err)
		}
		return
	}
	stored, err := os.ReadFile("mcp/tools.json")
	if err != nil {
		t.Fatalf("reading mcp/tools.json: %v", err)
	}
	if !bytes.Equal(generated, stored) {
		t.Fatalf("mcp/tools.json is stale: stored file is %d bytes, generated manifest is %d bytes; run UPDATE=1 go test ./internal/train -run 'TestTools'",
			len(stored), len(generated))
	}
}

// TestToolsGenerationIsStable checks that repeated MCP manifest generation produces identical output.
func TestToolsGenerationIsStable(t *testing.T) {
	first, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("first generation: %v", err)
	}
	second, err := generateToolsManifest()
	if err != nil {
		t.Fatalf("second generation: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("two generations differ: %d and %d bytes", len(first), len(second))
	}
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
	manifest, err := toolsManifestFromDocument(document)
	if err != nil {
		t.Fatalf("building the test manifest: %v", err)
	}
	want := map[string]string{
		"train.a": "tool-a",
		"train.b": "description-b",
		"train.c": "summary-c",
	}
	if len(manifest.Tools) != len(want) {
		t.Fatalf("manifest has %d tools, want %d", len(manifest.Tools), len(want))
	}
	for _, tool := range manifest.Tools {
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
	manifest, err := toolsManifestFromDocument(document)
	if err != nil {
		t.Fatalf("building the test manifest: %v", err)
	}
	var names []string
	for _, tool := range manifest.Tools {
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
