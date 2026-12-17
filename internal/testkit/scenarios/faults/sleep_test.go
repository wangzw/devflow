package faults

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func dispatchedUnitOpened(t *testing.T, h *testkit.Harness) *testkit.FakeSession {
	t.Helper()
	h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	owner := fastSession(t, h, projectName, ownerA)
	assignee := fastSession(t, h, projectName, engineer)
	taskID := createItemREST(t, h, owner, projectName, map[string]any{"kind": "task", "title": "Sleep task"})
	scene.NewUnit(t, h, projectName, owner, assignee, scene.Options{
		Title:   "Sleep unit",
		Parent:  taskID,
		NoIssue: true,
		Until:   ledger.EventDispatched,
	})
	h.Settle()
	return owner
}

func assertDispatchedOverdue(t *testing.T, owner *testkit.FakeSession, h *testkit.Harness, want bool) []scene.Anomaly {
	t.Helper()
	list := scene.Anomalies(t, owner, projectName)
	overdue := anomaliesOfKind(list, "overdue")
	if want && len(overdue) != 1 {
		t.Fatalf("overdue anomalies = %+v, want one", overdue)
	}
	if !want && len(overdue) != 0 {
		t.Fatalf("overdue anomalies = %+v, want none", overdue)
	}
	if want && (!strings.Contains(overdue[0].Text, "派发") || !strings.Contains(overdue[0].Text, "30 分钟")) {
		t.Errorf("overdue text = %q, want dispatched timeout of 30 minutes", overdue[0].Text)
	}
	return list
}

// TestComputerSleepPausesTimeout covers the fixed L1 case "电脑休眠" and
// REQ-reconcile-041, REQ-operations-020: one manual clock advance of eight
// hours is excluded from the dispatched timeout, so the timeout appears only
// after the awake time exceeds the limit.
func TestComputerSleepPausesTimeout(t *testing.T) {
	h := startHarness(t, fullConfig(5*time.Minute, 5*time.Minute, 5*time.Minute))
	owner := dispatchedUnitOpened(t, h)

	h.Elapse(10 * time.Minute)
	assertDispatchedOverdue(t, owner, h, false)

	h.Clock().Advance(8 * time.Hour) // computer sleep
	h.Settle()
	assertDispatchedOverdue(t, owner, h, false)

	// Twenty awake minutes are not yet enough once the interval extension after
	// the gap is excluded; another two intervals cross the 30 minute limit.
	h.Elapse(20 * time.Minute)
	assertDispatchedOverdue(t, owner, h, false)
	h.Elapse(10 * time.Minute)
	assertDispatchedOverdue(t, owner, h, true)
	h.Stop()
}

// TestServiceDowntimePausesTimeout covers the downtime variant of the same
// fixed case and REQ-operations-020: stopping the service for eight hours and
// restarting it excludes that time from the dispatched timeout just like
// computer sleep.
func TestServiceDowntimePausesTimeout(t *testing.T) {
	h := startHarness(t, fullConfig(5*time.Minute, 5*time.Minute, 5*time.Minute))
	owner := dispatchedUnitOpened(t, h)

	h.Elapse(10 * time.Minute)
	assertDispatchedOverdue(t, owner, h, false)

	h.Stop()
	h.Clock().Advance(8 * time.Hour)
	h.Restart()
	h.Settle()
	assertDispatchedOverdue(t, owner, h, false)

	h.Elapse(20 * time.Minute)
	assertDispatchedOverdue(t, owner, h, false)
	h.Elapse(10 * time.Minute)
	assertDispatchedOverdue(t, owner, h, true)
	h.Stop()
}
