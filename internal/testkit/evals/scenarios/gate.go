package scenarios

import (
	"strings"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

// NewToolGate returns a GateFunc that dispatches tool:<name> gate requests to
// handlers by tool name. Tools without a handler are ignored.
func NewToolGate(handlers map[string]func(*evals.World)) evals.GateFunc {
	copied := make(map[string]func(*evals.World), len(handlers))
	for tool, handler := range handlers {
		if strings.TrimSpace(tool) == "" || handler == nil {
			continue
		}
		copied[tool] = handler
	}
	return func(w *evals.World, request string) {
		tool, ok := strings.CutPrefix(request, "tool:")
		if !ok {
			return
		}
		if handler := copied[tool]; handler != nil {
			handler(w)
		}
	}
}
