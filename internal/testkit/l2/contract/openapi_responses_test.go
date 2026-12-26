package contract

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const openapiResponseGenericGoneDescription = "The identifier was taken over by another session, or the cursor has expired"

var openapiResponseLegacyStatuses = []string{"400", "401", "404", "409", "422", "500", "502", "503"}

var openapiResponseMethods = map[string]bool{
	"get":     true,
	"post":    true,
	"put":     true,
	"patch":   true,
	"delete":  true,
	"head":    true,
	"options": true,
	"trace":   true,
}

type openapiResponseDeclaration struct {
	Description string                     `json:"description"`
	Content     map[string]json.RawMessage `json:"content"`
}

func assertOpenAPIGenericGone(t *testing.T, operationID string, responses map[string]openapiResponseDeclaration) {
	t.Helper()
	response, ok := responses["410"]
	if !ok {
		t.Errorf("operation %s has no 410 response", operationID)
		return
	}
	if response.Description != openapiResponseGenericGoneDescription {
		t.Errorf("operation %s 410 description = %q, want the generic 410 description", operationID, response.Description)
	}
	if _, ok := response.Content["application/problem+json"]; !ok {
		t.Errorf("operation %s 410 lacks application/problem+json content", operationID)
	}
}

// TestOpenAPIDeclarationsIncludeGone checks the merged /openapi.json document:
// the 18 public Responses consumers and every operation with the eight legacy
// common statuses declare the generic 410, only train.claim and train.release
// declare 410 among train operations, and observe paths and projects.register
// are absent.
func TestOpenAPIDeclarationsIncludeGone(t *testing.T) {
	h := startHarness(t, projectA)
	response, err := http.Get(h.URL() + "/openapi.json")
	if err != nil {
		t.Fatalf("GET /openapi.json: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /openapi.json answered %d, want 200", response.StatusCode)
	}
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
		t.Fatalf("decoding /openapi.json: %v", err)
	}

	operations := make(map[string]map[string]openapiResponseDeclaration)
	for path, item := range document.Paths {
		for method, raw := range item {
			if !openapiResponseMethods[strings.ToLower(method)] {
				continue
			}
			var operation struct {
				OperationID string                                `json:"operationId"`
				Responses   map[string]openapiResponseDeclaration `json:"responses"`
			}
			if err := json.Unmarshal(raw, &operation); err != nil {
				t.Fatalf("decoding %s %s operation: %v", method, path, err)
			}
			if operation.OperationID == "" {
				t.Fatalf("%s %s has no operationId", method, path)
			}
			if _, duplicate := operations[operation.OperationID]; duplicate {
				t.Errorf("operationId %q appears more than once", operation.OperationID)
			}
			operations[operation.OperationID] = operation.Responses
		}
	}

	expectedPublic := []string{
		"ledger.correct",
		"ledger.create",
		"ledger.decide",
		"ledger.delete",
		"ledger.end_wait",
		"ledger.link_agent",
		"ledger.raise",
		"ledger.record",
		"ledger.resolve",
		"ledger.show",
		"ledger.start_wait",
		"ledger.unlink_agent",
		"ledger.update",
		"reconcile.list",
		"reconcile.dismiss",
		"session.register",
		"session.rename",
		"session.handover",
		"session.retire",
		"notify.events",
	}
	for _, id := range expectedPublic {
		responses, ok := operations[id]
		if !ok {
			t.Errorf("/openapi.json is missing operation %s", id)
			continue
		}
		assertOpenAPIGenericGone(t, id, responses)
	}

	trainOperations := 0
	var trainGone []string
	for id, responses := range operations {
		if strings.HasPrefix(id, "train.") {
			trainOperations++
			if _, ok := responses["410"]; ok {
				trainGone = append(trainGone, id)
			}
		}
		isConsumer := true
		for _, status := range openapiResponseLegacyStatuses {
			if _, ok := responses[status]; !ok {
				isConsumer = false
				break
			}
		}
		if isConsumer {
			assertOpenAPIGenericGone(t, id, responses)
		}
	}
	if trainOperations == 0 {
		t.Fatal("/openapi.json declares no train.* operations")
	}
	slices.Sort(trainGone)
	if !slices.Equal(trainGone, []string{"train.claim", "train.release"}) {
		t.Errorf("train operations declaring 410 = %v, want [train.claim train.release]", trainGone)
	}

	for path := range document.Paths {
		if strings.Contains(strings.ToLower(path), "observe") {
			t.Errorf("/openapi.json declares observe path %s", path)
		}
		if path == "/api/v1/projects" {
			t.Errorf("/openapi.json declares projects path %s", path)
		}
	}
	for id := range operations {
		if strings.HasPrefix(id, "observe.") {
			t.Errorf("/openapi.json declares observe operation %s", id)
		}
		if id == "projects.register" {
			t.Errorf("/openapi.json declares projects.register")
		}
	}
}
