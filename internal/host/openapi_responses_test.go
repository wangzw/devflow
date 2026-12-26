package host

import (
	"net/http"
	"strings"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const hostResponseGenericGoneDescription = "The identifier was taken over by another session, or the cursor has expired"

var hostResponseLegacyStatuses = []int{
	http.StatusBadRequest,
	http.StatusUnauthorized,
	http.StatusNotFound,
	http.StatusConflict,
	http.StatusUnprocessableEntity,
	http.StatusInternalServerError,
	http.StatusBadGateway,
	http.StatusServiceUnavailable,
}

func hostResponseStatusCounts(responses []speedhttp.Response) map[int]int {
	counts := make(map[int]int, len(responses))
	for _, response := range responses {
		counts[response.Status]++
	}
	return counts
}

func assertHostGenericGone(t *testing.T, id string, responses []speedhttp.Response) {
	t.Helper()
	goneCount := 0
	for _, response := range responses {
		if response.Status != http.StatusGone {
			continue
		}
		goneCount++
		if response.Description != hostResponseGenericGoneDescription {
			t.Errorf("operation %s 410 description = %q, want the generic 410 description", id, response.Description)
		}
		if response.ProblemType != "" {
			t.Errorf("operation %s 410 ProblemType = %q, want empty", id, response.ProblemType)
		}
	}
	if goneCount != 1 {
		t.Errorf("operation %s declares %d 410 responses, want exactly 1", id, goneCount)
	}
}

// TestHostResponseDeclarations checks the module-level response declarations:
// every apperr.Responses() consumer declares one generic 410, projects.register
// declares it too, and among train operations only train.claim and train.release
// declare one 410. Observe is disabled in this Config and is not part of the
// module surface resources; its five operations are covered by
// TestObserveResponseDeclarations in internal/observe.
func TestHostResponseDeclarations(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	operations := make(map[string]speedhttp.OperationDescriptor)
	for _, module := range DefaultModules(Config{TrainEnabled: true}, clk) {
		for _, resource := range module.Resources {
			switch value := resource.(type) {
			case speedhttp.Operations:
				for _, operation := range value {
					descriptor := operation.Descriptor()
					if _, duplicate := operations[descriptor.ID]; duplicate {
						t.Errorf("operation %s is declared more than once in module resources", descriptor.ID)
					}
					operations[descriptor.ID] = descriptor
				}
			case speedhttp.Spec:
				_ = value
			}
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

	consumers := make(map[string]bool)
	trainOperations := 0
	for id, descriptor := range operations {
		counts := hostResponseStatusCounts(descriptor.Responses)
		if strings.HasPrefix(id, "train.") {
			trainOperations++
			if id == "train.claim" || id == "train.release" {
				if counts[http.StatusGone] != 1 {
					t.Errorf("train operation %s declares %d 410 responses, want 1", id, counts[http.StatusGone])
				}
			} else if counts[http.StatusGone] > 0 {
				t.Errorf("train operation %s declares 410", id)
			}
			continue
		}
		isConsumer := true
		for _, status := range hostResponseLegacyStatuses {
			if counts[status] == 0 {
				isConsumer = false
				break
			}
		}
		if !isConsumer {
			continue
		}
		consumers[id] = true
		assertHostGenericGone(t, id, descriptor.Responses)
	}
	if trainOperations == 0 {
		t.Fatal("module resources declare no train.* operations")
	}
	for _, id := range expectedPublic {
		if !consumers[id] {
			t.Errorf("expected apperr.Responses() consumer %s is missing from module resources", id)
		}
	}

	registerDescriptor := registerProjectOperation.Descriptor()
	if registerDescriptor.ID != "projects.register" {
		t.Errorf("registerProjectOperation ID = %q, want projects.register", registerDescriptor.ID)
	}
	if _, inResources := operations[registerDescriptor.ID]; inResources {
		t.Errorf("projects.register unexpectedly appears in module resources")
	}
	assertHostGenericGone(t, registerDescriptor.ID, registerDescriptor.Responses)
}
