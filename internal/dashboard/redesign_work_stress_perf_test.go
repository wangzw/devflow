//go:build perf

package dashboard

import (
	"testing"
)

// assertRedesignWorkStressBudget checks the long-task budget of 16 seconds of
// stress data: at most 1000ms of long tasks in total and none over 200ms.
func assertRedesignWorkStressBudget(t *testing.T, label string, got redesignWorkStressObservation) {
	t.Helper()
	total, longest := redesignWorkStressLongTaskTotals(got)
	t.Logf("%s: %d long tasks, total %.1fms, longest %.1fms", label, len(got.LongTasks), total, longest)
	if total > 1000 {
		t.Errorf("%s: long tasks total %.1fms in 16s, want at most 1000ms (%+v)", label, total, got.LongTasks)
	}
	if longest > 200 {
		t.Errorf("%s: longest task %.1fms, want at most 200ms (%+v)", label, longest, got.LongTasks)
	}
}

// TestRedesignWorkStressPerf checks the long-task budget of Board and Plan on
// the demo's stress data; make perf runs it.
func TestRedesignWorkStressPerf(t *testing.T) {
	t.Run("Board", func(t *testing.T) {
		ctx, _ := openRedesignWorkStressPage(t, "/?view=work", 1440)
		if days := clickRedesignWorkStress(t, ctx, `#work [data-focus-key="done-days:7"]`,
			`() => document.querySelector('#work [data-focus-key="done-days:7"]').getAttribute("aria-pressed")`); !days.Found || !days.Hit || days.After != "true" {
			t.Fatalf("7 days click = %+v, want the Done column to cover 7 days", days)
		}
		got := observeRedesignWorkStress(t, ctx)
		assertRedesignWorkStressBudget(t, "Board", got)
	})

	t.Run("Plan with and without a selection", func(t *testing.T) {
		ctx, _ := openRedesignWorkStressPage(t, "/?view=work&layout=plan", 1440)
		got := observeRedesignWorkStress(t, ctx)
		assertRedesignWorkStressBudget(t, "Plan", got)
		node := clickRedesignWorkStress(t, ctx, `#work .plan-node`, `(node) => node.getAttribute("aria-pressed")`)
		if !node.Found || !node.Hit || node.After != "true" {
			t.Fatalf("plan node click = %+v, want the node selected", node)
		}
		selected := observeRedesignWorkStress(t, ctx)
		assertRedesignWorkStressBudget(t, "Plan with a selection", selected)
	})
}
