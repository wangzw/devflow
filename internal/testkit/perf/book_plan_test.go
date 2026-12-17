package perf

import (
	"fmt"
	"math/rand"
	"testing"
)

// TestEndedTaskCompletionsCoverEachTaskOnce checks that early and final task
// completion batches partition the ended tasks, so every completed task event
// is recorded exactly once and the planned event row count is exact.
func TestEndedTaskCompletionsCoverEachTaskOnce(t *testing.T) {
	sizes := []Size{
		{Projects: 2, Items: 40, Events: 200},
		{Projects: 2, Items: 200, Events: 2_000},
		{Projects: 4, Items: 1_000, Events: 10_000},
		Full,
	}
	for _, size := range sizes {
		t.Run(fmt.Sprintf("%dx%d", size.Projects, size.Items), func(t *testing.T) {
			plan, err := newBookPlan(size, rand.New(rand.NewSource(buildSeed)))
			if err != nil {
				t.Fatalf("newBookPlan(%+v): %v", size, err)
			}
			lastProject := len(plan.projects) - 1
			counts := make(map[*itemPlan]int, len(plan.endedTasks))
			for project := 0; project < lastProject; project++ {
				for _, task := range earlyEndedTasks(plan, project) {
					if task.project != project {
						t.Fatalf("early task %s belongs to project %d, not %d", task.key, task.project, project)
					}
					counts[task]++
				}
			}
			for _, task := range finalEndedTasks(plan, lastProject) {
				if task.project != lastProject && (plan.hub == nil || plan.hub.parent == nil || task != plan.hub.parent) {
					t.Fatalf("final task %s belongs to project %d, not %d", task.key, task.project, lastProject)
				}
				counts[task]++
			}
			if len(counts) != len(plan.endedTasks) {
				t.Fatalf("task completion batches cover %d ended tasks, want %d", len(counts), len(plan.endedTasks))
			}
			for _, task := range plan.endedTasks {
				if counts[task] != 1 {
					t.Fatalf("ended task %s is completed %d times, want once", task.key, counts[task])
				}
			}
		})
	}
}
