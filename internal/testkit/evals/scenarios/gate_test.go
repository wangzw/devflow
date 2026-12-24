package scenarios

import (
	"testing"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

// TestScenarioGateDispatch checks that NewToolGate dispatches tool requests by
// name and ignores unlisted tools, malformed requests and nil handlers.
func TestScenarioGateDispatch(t *testing.T) {
	world := &evals.World{}
	var calls []string
	handlers := map[string]func(*evals.World){
		"notify.events": func(w *evals.World) {
			if w != world {
				t.Errorf("handler world = %p, want %p", w, world)
			}
			calls = append(calls, "notify.events")
		},
		"ledger.show": func(*evals.World) {
			calls = append(calls, "ledger.show")
		},
		"ignored": nil,
	}
	gate := NewToolGate(handlers)
	handlers["notify.events"] = func(*evals.World) {
		t.Error("NewToolGate kept a live reference to the handlers map")
	}

	gate(world, "tool:notify.events")
	gate(world, "tool:ledger.show")
	gate(world, "tool:unlisted")
	gate(world, "tool:ignored")
	gate(world, "not-a-tool-request")
	gate(world, "")

	if len(calls) != 2 || calls[0] != "notify.events" || calls[1] != "ledger.show" {
		t.Fatalf("dispatched calls = %v, want [notify.events ledger.show]", calls)
	}

	empty := NewToolGate(nil)
	empty(world, "tool:notify.events")
}

// TestScenarioGateDispatchNilTools checks that NewToolGate skips empty names
// and nil handlers without panicking.
func TestScenarioGateDispatchNilTools(t *testing.T) {
	var called bool
	gate := NewToolGate(map[string]func(*evals.World){
		"":        func(*evals.World) { called = true },
		"   ":     func(*evals.World) { called = true },
		"present": nil,
	})
	gate(&evals.World{}, "tool:")
	gate(&evals.World{}, "tool:   ")
	gate(&evals.World{}, "tool:present")
	if called {
		t.Fatal("NewToolGate invoked a handler registered under an empty tool name")
	}
}
