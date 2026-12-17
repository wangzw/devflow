package faults

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func dispatchedUnitOpened(t *testing.T, h *testkit.Harness) (*testkit.FakeSession, *scene.Unit) {
	t.Helper()
	h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	owner := fastSession(t, h, projectName, ownerA)
	assignee := fastSession(t, h, projectName, engineer)
	taskID := createItemREST(t, h, owner, projectName, map[string]any{"kind": "task", "title": "Sleep task"})
	unit := scene.NewUnit(t, h, projectName, owner, assignee, scene.Options{
		Title:   "Sleep unit",
		Parent:  taskID,
		NoIssue: true,
		Until:   ledger.EventDispatched,
	})
	h.Settle()
	return owner, unit
}

func assertDispatchedOverdue(t *testing.T, owner *testkit.FakeSession, h *testkit.Harness, want bool, unitID string) []scene.Anomaly {
	t.Helper()
	list := scene.Anomalies(t, owner, projectName)
	overdue := anomaliesOfKind(list, "overdue")
	if want && len(overdue) != 1 {
		t.Fatalf("overdue anomalies = %+v, want one", overdue)
	}
	if !want && len(overdue) != 0 {
		t.Fatalf("overdue anomalies = %+v, want none", overdue)
	}
	if want {
		if overdue[0].Item != unitID {
			t.Errorf("overdue anomaly item = %q, want dispatched unit %s", overdue[0].Item, unitID)
		}
		if !strings.Contains(overdue[0].Text, "30 minutes") {
			t.Errorf("overdue text = %q, want the 30 minute limit", overdue[0].Text)
		}
	}
	return list
}

// TestComputerSleepPausesTimeout covers the fixed L1 case "computer sleep" and
// REQ-reconcile-041, REQ-operations-020: one manual clock advance of eight
// hours is excluded from the dispatched timeout, so the timeout appears only
// after the awake time exceeds the limit.
func TestComputerSleepPausesTimeout(t *testing.T) {
	h := startHarness(t, fullConfig(5*time.Minute, 5*time.Minute, 5*time.Minute))
	owner, unit := dispatchedUnitOpened(t, h)

	h.Elapse(10 * time.Minute)
	assertDispatchedOverdue(t, owner, h, false, unit.ID)

	h.Clock().Advance(8 * time.Hour) // computer sleep
	h.Settle()
	assertDispatchedOverdue(t, owner, h, false, unit.ID)

	// At 25 awake minutes after waking the extended interval keeps counted time
	// at the 30 minute boundary; five more minutes cross the limit.
	h.Elapse(25 * time.Minute)
	assertDispatchedOverdue(t, owner, h, false, unit.ID)
	h.Elapse(5 * time.Minute)
	assertDispatchedOverdue(t, owner, h, true, unit.ID)
	h.Stop()
}

// TestServiceDowntimePausesTimeout covers the downtime variant of the same
// fixed case and REQ-operations-020: stopping the service for eight hours and
// restarting it excludes that time from the dispatched timeout just like
// computer sleep.
func TestServiceDowntimePausesTimeout(t *testing.T) {
	h := startHarness(t, fullConfig(5*time.Minute, 5*time.Minute, 5*time.Minute))
	owner, unit := dispatchedUnitOpened(t, h)

	h.Elapse(10 * time.Minute)
	assertDispatchedOverdue(t, owner, h, false, unit.ID)

	h.Stop()
	h.Clock().Advance(8 * time.Hour)
	h.Restart()
	h.Settle()
	assertDispatchedOverdue(t, owner, h, false, unit.ID)

	h.Elapse(25 * time.Minute)
	assertDispatchedOverdue(t, owner, h, false, unit.ID)
	h.Elapse(5 * time.Minute)
	assertDispatchedOverdue(t, owner, h, true, unit.ID)
	h.Stop()
}
