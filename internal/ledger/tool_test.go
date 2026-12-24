package ledger

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
	"github.com/vislake/speed/pkg/mcp/manifest"
	"github.com/vislake/speed/pkg/ops/openapi"
)

// TestToolsList checks tools lists the thirteen expected tool slots.
func TestToolsList(t *testing.T) {
	t.Parallel()
	ts := tools()
	if len(ts) != 13 {
		t.Fatalf("tools() returned %d tools, want 13", len(ts))
	}
	for i, tl := range ts {
		if !tl.implemented() && !reflect.DeepEqual(tl, tool{}) {
			t.Errorf("tool %d is partially set: %+v", i, tl)
		}
	}
}

var ledgerNextStepTerms = []string{
	"next step", "next", "please", "should", "suggest", "retry", "ought",
	"try", "consider", "recommend", "you can", "need to",
}

var ledgerNextStepPattern = func() *regexp.Regexp {
	quoted := make([]string, len(ledgerNextStepTerms))
	for i, term := range ledgerNextStepTerms {
		quoted[i] = regexp.QuoteMeta(term)
	}
	return regexp.MustCompile(`(?i)\b(?:` + strings.Join(quoted, "|") + `)\b`)
}()

func collectFragmentDescriptions(value any, out *[]string) {
	switch typed := value.(type) {
	case map[string]any:
		for key, elem := range typed {
			if key == "description" || key == "summary" {
				if text, ok := elem.(string); ok {
					*out = append(*out, text)
				}
			}
			collectFragmentDescriptions(elem, out)
		}
	case []any:
		for _, elem := range typed {
			collectFragmentDescriptions(elem, out)
		}
	}
}

// TestLedgerToolTextNoNextStepWording checks ledger tool summaries, operation
// descriptions and field descriptions in fragments contain no next-step wording.
func TestLedgerToolTextNoNextStepWording(t *testing.T) {
	t.Parallel()
	for _, term := range []string{"next", "please", "should"} {
		if !ledgerNextStepPattern.MatchString("x " + term + " y") {
			t.Errorf("next-step pattern did not match %q", term)
		}
	}
	var texts []string
	for _, tl := range tools() {
		if !tl.implemented() {
			continue
		}
		desc := tl.operation.Descriptor()
		texts = append(texts, desc.Summary, desc.Description)
		generated, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{tl.operation})
		if err != nil {
			t.Fatalf("generating fragment for %s: %v", desc.ID, err)
		}
		for _, raw := range [][]byte{generated, tl.spec.Document} {
			if len(raw) == 0 {
				continue
			}
			var doc any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("decoding fragment for %s: %v", desc.ID, err)
			}
			collectFragmentDescriptions(doc, &texts)
		}
	}
	if len(texts) == 0 {
		t.Fatal("no ledger tool text collected")
	}
	for _, text := range texts {
		if term := ledgerNextStepPattern.FindString(text); term != "" {
			t.Errorf("tool text %q contains next-step wording %q", text, term)
		}
	}
}

// TestToolFragments checks each implemented tool OpenAPI fragment matches its declaration.
func TestToolFragments(t *testing.T) {
	t.Parallel()
	update := os.Getenv("UPDATE") == "1"
	for _, tl := range tools() {
		if !tl.implemented() {
			if !reflect.DeepEqual(tl, tool{}) {
				t.Errorf("unimplemented tool is not zero: %+v", tl)
			}
			continue
		}
		desc := tl.operation.Descriptor()
		goneCount := 0
		for _, response := range desc.Responses {
			if response.Status != http.StatusGone {
				continue
			}
			goneCount++
			if response.Description != "The identifier was taken over by another session, or the cursor has expired" {
				t.Errorf("tool %s 410 description = %q, want the generic 410 description", desc.ID, response.Description)
			}
			if response.ProblemType != "" {
				t.Errorf("tool %s 410 ProblemType = %q, want empty", desc.ID, response.ProblemType)
			}
		}
		if goneCount != 1 {
			t.Errorf("tool %s declares %d 410 responses, want 1", desc.ID, goneCount)
		}
		if tl.spec.Endpoint != apiEndpoint || tl.spec.Prefix != "api" || tl.spec.Version != "v1" {
			t.Errorf("tool %s spec endpoint/prefix/version = %q/%q/%q, want %q/%q/%q",
				desc.ID, tl.spec.Endpoint, tl.spec.Prefix, tl.spec.Version, apiEndpoint, "api", "v1")
		}
		generated, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{tl.operation})
		if err != nil {
			t.Fatalf("generating fragment for %s: %v", desc.ID, err)
		}
		name := filepath.Join("openapi", strings.ReplaceAll(desc.ID, ".", "_")+".json")
		if update {
			if err = os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				t.Fatalf("creating openapi directory: %v", err)
			}
			if err = os.WriteFile(name, generated, 0o644); err != nil {
				t.Fatalf("writing %s: %v", name, err)
			}
			continue
		}
		onDisk, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("reading %s: %v (run UPDATE=1 to generate)", name, err)
		}
		if !bytes.Equal(onDisk, generated) {
			t.Errorf("%s differs from the generated fragment; run UPDATE=1 to regenerate", name)
		}
		if !bytes.Equal(tl.spec.Document, generated) {
			t.Errorf("embedded fragment for %s differs from the generated fragment", desc.ID)
		}
	}
}

// TestToolFragmentsRequiredAndDescriptions checks required fields and descriptions in the create and update fragments.
func TestToolFragmentsRequiredAndDescriptions(t *testing.T) {
	t.Parallel()
	type schemaDoc struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	schemas := make(map[string]map[string]json.RawMessage)
	for _, tl := range tools() {
		if !tl.implemented() {
			continue
		}
		desc := tl.operation.Descriptor()
		if desc.ID != "ledger.create" && desc.ID != "ledger.update" {
			continue
		}
		generated, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{tl.operation})
		if err != nil {
			t.Fatalf("generating fragment for %s: %v", desc.ID, err)
		}
		var document struct {
			Components struct {
				Schemas map[string]json.RawMessage `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(generated, &document); err != nil {
			t.Fatalf("decoding fragment for %s: %v", desc.ID, err)
		}
		schemas[desc.ID] = document.Components.Schemas
	}
	getSchema := func(fragment, name string) schemaDoc {
		t.Helper()
		raw, ok := schemas[fragment][name]
		if !ok {
			t.Fatalf("%s has no schema %s", fragment, name)
		}
		var s schemaDoc
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("decoding schema %s in %s: %v", name, fragment, err)
		}
		return s
	}
	checkRequired := func(fragment, name string, want ...string) {
		t.Helper()
		got := getSchema(fragment, name).Required
		set := make(map[string]bool, len(got))
		for _, field := range got {
			set[field] = true
		}
		for _, field := range want {
			if !set[field] {
				t.Errorf("%s schema %s required = %v, want %s", fragment, name, got, field)
			}
		}
	}
	checkRequired("ledger.create", "ledgerCreateBody", "items")
	checkRequired("ledger.create", "ledgerCreateItemInput", "kind", "title")
	checkRequired("ledger.create", "ledgerDependencyInput", "on", "until", "blocks", "reason")
	checkRequired("ledger.update", "ledgerUpdateBody", "item")
	checkRequired("ledger.update", "ledgerDependencyInput", "on", "until", "blocks", "reason")
	checkRequired("ledger.update", "ledgerUpdateRemoveDependency", "on")

	var createDep, updateDep any
	if err := json.Unmarshal(schemas["ledger.create"]["ledgerDependencyInput"], &createDep); err != nil {
		t.Fatalf("decoding create dependency schema: %v", err)
	}
	if err := json.Unmarshal(schemas["ledger.update"]["ledgerDependencyInput"], &updateDep); err != nil {
		t.Fatalf("decoding update dependency schema: %v", err)
	}
	if !reflect.DeepEqual(createDep, updateDep) {
		t.Errorf("create and update dependency schemas differ:\ncreate: %v\nupdate: %v", createDep, updateDep)
	}

	checkRefDescription := func(fragment, schemaName, property string) {
		t.Helper()
		desc := getSchema(fragment, schemaName).Properties[property].Description
		for _, want := range []string{"12", "#41", "example/app#41", "session's default project"} {
			if !strings.Contains(desc, want) {
				t.Errorf("%s %s.%s description = %q, does not contain %q", fragment, schemaName, property, desc, want)
			}
		}
	}
	checkRefDescription("ledger.create", "ledgerCreateItemInput", "parent")
	checkRefDescription("ledger.create", "ledgerDependencyInput", "on")
	checkRefDescription("ledger.update", "ledgerUpdateBody", "item")
	checkRefDescription("ledger.update", "ledgerUpdateBody", "parent")
	checkRefDescription("ledger.update", "ledgerDependencyInput", "on")
	checkRefDescription("ledger.update", "ledgerUpdateRemoveDependency", "on")

	checkUntilDescription := func(fragment, schemaName string) {
		t.Helper()
		desc := getSchema(fragment, schemaName).Properties["until"].Description
		for _, want := range []string{"Task", "Unit", "Work item", "started", "submitted", "approved", "boarded", "landed", "completed"} {
			if !strings.Contains(desc, want) {
				t.Errorf("%s %s.until description = %q, does not contain %q", fragment, schemaName, desc, want)
			}
		}
	}
	checkUntilDescription("ledger.create", "ledgerDependencyInput")
	checkUntilDescription("ledger.update", "ledgerDependencyInput")
	checkUntilDescription("ledger.update", "ledgerUpdateRemoveDependency")
	for _, pair := range [][2]string{{"ledger.create", "ledgerDependencyInput"}, {"ledger.update", "ledgerDependencyInput"}} {
		desc := getSchema(pair[0], pair[1]).Properties["blocks"].Description
		for _, want := range []string{"start", "board", "Unit"} {
			if !strings.Contains(desc, want) {
				t.Errorf("%s %s.blocks description = %q, does not contain %q", pair[0], pair[1], desc, want)
			}
		}
	}
}

// TestToolFragmentsMergeAndManifest checks all fragments merge into one document and one devflow tools server.
func TestToolFragmentsMergeAndManifest(t *testing.T) {
	t.Parallel()
	m := Module(Options{})
	var specs []core.Resource[speedhttp.Spec]
	var operations speedhttp.Operations
	for _, resource := range m.Resources {
		switch value := resource.(type) {
		case speedhttp.Operations:
			operations = append(operations, value...)
		case speedhttp.Spec:
			specs = append(specs, core.Resource[speedhttp.Spec]{Module: m.Name, Value: value})
		}
	}

	var implemented []tool
	for _, tl := range tools() {
		if tl.implemented() {
			implemented = append(implemented, tl)
		}
	}
	if len(operations) != len(implemented) {
		t.Errorf("module declares %d operations, want %d", len(operations), len(implemented))
	}
	if len(specs) != len(implemented) {
		t.Errorf("module declares %d specs, want %d", len(specs), len(implemented))
	}

	merged, err := openapi.Merge(specs, openapi.Options{Title: "devflow", Version: "v1"})
	if err != nil {
		t.Fatalf("merging fragments: %v", err)
	}
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err = json.Unmarshal(merged, &document); err != nil {
		t.Fatalf("reading merged document: %v", err)
	}
	for _, tl := range implemented {
		desc := tl.operation.Descriptor()
		path := tl.spec.ResolvePath(desc.Path)
		methods, ok := document.Paths[path]
		if !ok {
			t.Errorf("merged document has no path %s", path)
			continue
		}
		if _, ok := methods[strings.ToLower(desc.Method)]; !ok {
			t.Errorf("merged document has no %s %s", desc.Method, path)
		}
	}

	var unknown []string
	servers, err := manifest.Build(specs, manifest.Options{
		DeclaredEndpoints: []string{apiEndpoint},
		Servers:           []string{"devflow"},
		OnUnknownServer: func(module, operation, server string) {
			unknown = append(unknown, module+" "+operation+" "+server)
		},
	})
	if err != nil {
		t.Fatalf("building manifest: %v", err)
	}
	if len(unknown) > 0 {
		t.Errorf("tools exported to servers other than devflow: %v", unknown)
	}
	if len(servers) != 1 || servers[0].Name != "devflow" {
		t.Fatalf("manifest servers = %+v, want one server named devflow", servers)
	}
	built := make(map[string]bool, len(servers[0].Tools))
	for _, builtTool := range servers[0].Tools {
		built[builtTool.Definition.Name] = true
		if builtTool.Module != ModuleName || builtTool.Endpoint != apiEndpoint {
			t.Errorf("tool %s comes from module %q endpoint %q, want %q/%q",
				builtTool.Definition.Name, builtTool.Module, builtTool.Endpoint, ModuleName, apiEndpoint)
		}
	}
	for _, tl := range implemented {
		desc := tl.operation.Descriptor()
		if !built[desc.ID] {
			t.Errorf("tool %s is not in the devflow server", desc.ID)
		}
	}
}
