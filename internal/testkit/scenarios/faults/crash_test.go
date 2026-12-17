package faults

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestReconcileCrashAfterApplyNoDuplicateNotice covers the module-boundary
// crash case "interrupted after a check applies, restart does not repeat the notice" and REQ-operations-021,
// REQ-reconcile-031: once a check has applied its anomaly and published its
// notification, a kill and restart on the same data directory keeps the same
// anomaly and publishes no second notification.
func TestReconcileCrashAfterApplyNoDuplicateNotice(t *testing.T) {
	h := startHarness(t, fullConfig(time.Minute, 15*time.Minute, 5*time.Minute))
	h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	owner1 := h.Session(projectName, ownerA)
	owner2 := h.Session(projectName, ownerB)
	taskID, taskIssue := scene.Task(t, h, projectName, owner1, "Crash task")
	scene.Task(t, h, projectName, owner2, "Crash task two")
	owner1.Do(t, "ledger.record", map[string]any{
		"items": []string{taskID},
		"event": "completed",
	}, nil)
	h.Settle()
	h.Clock().Advance(5 * time.Second)
	h.Settle()

	anomalies := scene.Anomalies(t, owner1, projectName)
	if len(anomalies) != 1 || anomalies[0].Kind != "issue-left-open" {
		t.Fatalf("anomalies after check = %+v, want one issue-left-open", anomalies)
	}
	anomalyID := anomalies[0].ID
	before := scene.Received(t, h, owner1, 0)
	if len(before) != 1 || before[0].Event != "anomaly" || len(before[0].Anomalies) != 1 || before[0].Anomalies[0] != anomalyID {
		t.Fatalf("notifications after first check = %+v, want one anomaly for %d", before, anomalyID)
	}
	if got := issue(t, h, projectName, taskIssue); got.State != "open" {
		t.Fatalf("task issue %d state = %q, want open", taskIssue, got.State)
	}

	h.Kill()
	h.Restart()
	h.Settle()

	after := scene.Anomalies(t, owner1, projectName)
	if len(after) != 1 || after[0].ID != anomalyID || after[0].Kind != "issue-left-open" {
		t.Fatalf("anomalies after restart = %+v, want anomaly %d kept", after, anomalyID)
	}
	if got := scene.Received(t, h, owner1, before[0].Number); len(got) != 0 {
		t.Fatalf("new notifications after restart = %+v, want none", got)
	}
	// A second scheduled check also must not publish the same anomaly again.
	h.Elapse(15 * time.Minute)
	if got := scene.Received(t, h, owner1, before[0].Number); len(got) != 0 {
		t.Fatalf("new notifications after another check = %+v, want none", got)
	}
	if got := scene.Anomalies(t, owner1, projectName); len(got) != 1 || got[0].ID != anomalyID {
		t.Fatalf("anomalies after second check = %+v, want %d once", got, anomalyID)
	}
	h.Stop()
}
