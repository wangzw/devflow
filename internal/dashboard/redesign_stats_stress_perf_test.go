//go:build perf

package dashboard_test

import (
	"context"
	"testing"
)

const statsStressLongTaskSource = `(() => {
  window.__statsLongTasks = [];
  window.__statsLongTaskSupported = false;
  try {
    if (typeof PerformanceObserver === "undefined") return;
    const supported = Array.isArray(PerformanceObserver.supportedEntryTypes) &&
      PerformanceObserver.supportedEntryTypes.includes("longtask");
    window.__statsLongTaskSupported = supported;
    if (!supported) return;
    const observer = new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        window.__statsLongTasks.push({
          startTime: Number(entry.startTime || 0),
          duration: Number(entry.duration || 0),
        });
      }
    });
    observer.observe({ type: "longtask", buffered: true });
    window.__statsLongTaskObserver = observer;
  } catch (_) {}
})();`

type statsStressLongTask struct {
	StartTime float64 `json:"startTime"`
	Duration  float64 `json:"duration"`
}

type statsStressLongTaskResult struct {
	Supported bool                  `json:"supported"`
	Tasks     []statsStressLongTask `json:"tasks"`
}

func statsReadLongTasks(t *testing.T, ctx context.Context) ([]statsStressLongTask, float64, float64) {
	t.Helper()
	result := redesignEval[statsStressLongTaskResult](t, ctx, `(() => ({
		supported: Boolean(window.__statsLongTaskSupported),
		tasks: Array.isArray(window.__statsLongTasks) ? window.__statsLongTasks.slice() : [],
	}))()`)
	if !result.Supported {
		t.Fatal("browser does not support long task performance entries")
	}
	total := 0.0
	maximum := 0.0
	for _, task := range result.Tasks {
		total += task.Duration
		if task.Duration > maximum {
			maximum = task.Duration
		}
	}
	return result.Tasks, total, maximum
}

// TestRedesignStatsStressPerf checks the long-task budget of the Stats view on
// the stress data: over 16 seconds of refresh rounds at most 1000ms of long
// tasks in total and none over 200ms. make perf runs it.
func TestRedesignStatsStressPerf(t *testing.T) {
	ctx, log, base, projects := statsOpenStressPage(t, "en-US", 1440, statsStressLongTaskSource)
	initial, initialTotal, initialLongest := statsReadLongTasks(t, ctx)
	t.Logf("first load: %d long tasks, total %.1fms, longest %.1fms", len(initial), initialTotal, initialLongest)
	if !redesignEval[bool](t, ctx, `(() => { window.__statsLongTasks = []; return true; })()`) {
		t.Fatal("cannot reset the long task record")
	}
	statsStressRounds(t, ctx, log, base, projects, nil)
	tasks, total, longest := statsReadLongTasks(t, ctx)
	t.Logf("16 seconds: %d long tasks, total %.1fms, longest %.1fms", len(tasks), total, longest)
	if total > 1000 {
		t.Errorf("long tasks total %.1fms in 16s, want at most 1000ms (%+v)", total, tasks)
	}
	if longest > 200 {
		t.Errorf("longest task %.1fms, want at most 200ms (%+v)", longest, tasks)
	}
	redesignAssertClean(t, ctx)
}
