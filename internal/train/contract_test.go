package train

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"
)

// TestContractGeneratedFiles runs the shared byte-for-byte checks for the generated OpenAPI fragment and MCP manifest; contract_files_test.go owns the generated-artifact consistency helpers.
func TestContractGeneratedFiles(t *testing.T) {
	assertOpenAPIDocumentMatchesGenerated(t)
	assertToolsManifestMatchesGenerated(t)
}

// TestContractNewOperations runs the shared spec declaration checks for the added operations; spec_test.go owns the declaration assertions.
func TestContractNewOperations(t *testing.T) {
	assertSpecDeclaresOperationsByID(t, "train.retry", "train.accept", "train.segment", "train.report", "train.sync")
}

// TestContractStatusObservedAtDescription runs the shared observed_at description checks; spec_test.go owns the declaration assertions.
func TestContractStatusObservedAtDescription(t *testing.T) {
	assertSpecObservedAtDescription(t)
}

// TestMCPToolsNewOperationInputSchemas checks the path, query and body input schema rules of the added tools.
func TestMCPToolsNewOperationInputSchemas(t *testing.T) {
	assertToolsInputSchemasForOperations(t, generatedToolsManifest(t), "train.retry", "train.accept", "train.segment", "train.report", "train.sync")
}

// TestMCPToolsManifestContract checks every exported tool matches its operation declaration and carries a JSON output schema.
func TestMCPToolsManifestContract(t *testing.T) {
	assertDescriptorManifestContract(t, generatedToolsManifest(t))
}

// TestContractUnsupportedMediaTypeResponses checks every operation with a request body declares the binding 415 response and the generated fragment publishes it.
func TestContractUnsupportedMediaTypeResponses(t *testing.T) {
	document := generatedOpenAPIDocumentMap(t)
	bodyOperations := 0
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		fixture := contractOperationFixtureByID(t, descriptor.ID)
		if (descriptor.Request != nil) != fixture.HasRequestBody {
			t.Errorf("%s fixture HasRequestBody = %v, want %v", descriptor.ID, fixture.HasRequestBody, descriptor.Request != nil)
		}
		operation := operationByID(t, document, descriptor.ID)
		responses, _ := operation["responses"].(map[string]any)
		_, hasOpenAPI415 := responses["415"]
		var declared415 *speedhttp.Response
		for i := range descriptor.Responses {
			response := &descriptor.Responses[i]
			if response.Status == http.StatusUnsupportedMediaType {
				declared415 = response
			}
		}
		if descriptor.Request == nil {
			if declared415 != nil {
				t.Errorf("%s has no request body but declares a 415 response", descriptor.ID)
			}
			if hasOpenAPI415 {
				t.Errorf("%s OpenAPI has no request body but declares a 415 response", descriptor.ID)
			}
			continue
		}
		bodyOperations++
		if declared415 == nil {
			t.Errorf("%s has a request body but declares no 415 response", descriptor.ID)
			continue
		}
		if declared415.Body == nil || declared415.Body.MediaType != "application/problem+json" || declared415.Body.Structure != reflect.TypeOf(speedhttp.ProblemDocument{}) {
			t.Errorf("%s 415 body = %+v, want base application/problem+json Problem", descriptor.ID, declared415.Body)
		}
		if declared415.ProblemType != "" {
			t.Errorf("%s 415 problem type = %q, want empty base problem", descriptor.ID, declared415.ProblemType)
		}
		raw415, ok := responses["415"].(map[string]any)
		if !ok {
			t.Errorf("%s OpenAPI lacks the 415 response", descriptor.ID)
			continue
		}
		content, _ := raw415["content"].(map[string]any)
		if got := keysAny(content); !slices.Equal(got, []string{"application/problem+json"}) {
			t.Errorf("%s OpenAPI 415 media types = %v, want [application/problem+json]", descriptor.ID, got)
		}
		if gotRef := responseSchemaRef(t, raw415); gotRef != "Problem" {
			t.Errorf("%s OpenAPI 415 schema = %q, want Problem", descriptor.ID, gotRef)
		}
	}
	if bodyOperations == 0 {
		t.Fatal("no operation declares a request body")
	}
}

// TestContractRetryAfterHeader checks rate-limited 503 responses declare the Retry-After header in the operations and generated fragment.
func TestContractRetryAfterHeader(t *testing.T) {
	assertOpenAPIRetryAfterHeader(t, generatedOpenAPIDocumentMap(t))
}

// TestContractClosedErrorStatuses checks every operation declares exactly its possible response statuses and the generated fragment matches them.
func TestContractClosedErrorStatuses(t *testing.T) {
	assertOpenAPIClosedResponseStatuses(t, generatedOpenAPIDocumentMap(t))
}

// TestContractOpenAPIDocument checks the generated fragment has unique operation IDs, every operation, JSON success media, request bodies, component schemas and no removed event/watch responses.
func TestContractOpenAPIDocument(t *testing.T) {
	document := generatedOpenAPIDocumentMap(t)
	assertOpenAPIDocumentStructure(t, document)
	assertOpenAPIComponentSchemas(t, document)
}

// TestContractErrorSchemas checks error problem extensions are optional and match the design.
func TestContractErrorSchemas(t *testing.T) {
	document := generatedOpenAPIDocumentMap(t)
	assertOpenAPIErrorSchemas(t, document)
	assertOpenAPIResponseRefs(t, document)
}
