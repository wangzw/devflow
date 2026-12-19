package faults

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func toolCallError(tool string, res toolResult) error {
	if res.Err != nil {
		return fmt.Errorf("%s failed: %w", tool, res.Err)
	}
	if res.Status != 200 {
		return fmt.Errorf("%s returned status %d (%s): %s", tool, res.Status, res.Code, string(res.Body))
	}
	return nil
}

func withSettledFailEach(t *testing.T, h *testkit.Harness, fault *dbtest.WriteFault, do func() error) {
	t.Helper()
	drainTelemetryLedger(t, h)
	dbtest.FailEachWrite(t, h.DB(), fault, do)
}

// TestToolCallsFailEachWrite covers the fixed L1 case "a single write completes only partly"
// for tool calls and REQ-operations-018/REQ-operations-021 transaction
// boundaries: every write statement of ledger.create (a batch with
// dependencies), ledger.record (satisfying another unit's dependency),
// ledger.delete, session.register (reconnecting) and reconcile.dismiss is
// failed in turn; each failure leaves the database unchanged and the final
// run succeeds once.
func TestToolCallsFailEachWrite(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := startHarness(t,
		fullConfig(time.Hour, time.Minute, time.Minute),
		testkit.WithPlugins(toolFaultPlugin(fault)),
	)
	h.Repo(projectName)
	now := h.Clock().Now().UTC()
	h.GitHub().SetIssue(projectName, fakegithub.Issue{
		Number:    1,
		Title:     "Unrecorded before dismiss",
		State:     "open",
		CreatedAt: now,
		UpdatedAt: now,
	})
	h.Register(projectName)
	h.Settle()
	owner := h.Session(projectName, ownerA)
	advanceAndSettle(t, h, time.Minute)
	advanceAndSettle(t, h, time.Minute)
	anomalies := scene.Anomalies(t, owner, projectName)
	if len(anomalies) != 1 || anomalies[0].Kind != "issue-unrecorded" {
		t.Fatalf("setup anomalies = %+v, want one issue-unrecorded", anomalies)
	}
	anomalyID := anomalies[0].ID

	taskID := taskWithoutIssue(t, h, owner, projectName, "Tool fault task")
	depTaskID := taskWithoutIssue(t, h, owner, projectName, "Tool fault dependency task")
	targetID := parseLedgerCreateID(t, owner, projectName, map[string]any{
		"kind": "unit", "title": "Record target", "parent": taskID,
	})
	waiterID := parseLedgerCreateID(t, owner, projectName, map[string]any{
		"kind": "unit", "title": "Record waiter", "parent": taskID,
		"depends_on": []map[string]any{{
			"on": targetID, "until": "started", "blocks": "start", "reason": "wait target",
		}},
	})
	reconnectOld := h.Session(projectName, "reconnect")
	reconnectOld.Exit()
	reconnectKey := strings.Repeat("b", 32)
	reconnectNew := h.Connect(reconnectKey)

	var startedEventID int64

	t.Run("ledger.create", func(t *testing.T) {
		args := map[string]any{
			"project": projectName,
			"items": []map[string]any{
				{
					"kind": "unit", "title": "Batch unit one", "parent": taskID,
					"depends_on": []map[string]any{{
						"on": depTaskID, "until": "completed", "blocks": "start", "reason": "wait task",
					}},
				},
				{
					"kind": "unit", "title": "Batch unit two", "parent": taskID,
					"depends_on": []map[string]any{{
						"on": depTaskID, "until": "completed", "blocks": "start", "reason": "wait task",
					}},
				},
			},
		}
		withSettledFailEach(t, h, fault, func() error {
			return toolCallError("ledger.create", callTool(t, owner, "ledger.create", args))
		})
	})

	t.Run("ledger.record", func(t *testing.T) {
		args := map[string]any{
			"items": []string{targetID},
			"event": "started",
		}
		withSettledFailEach(t, h, fault, func() error {
			res := callTool(t, owner, "ledger.record", args)
			if err := toolCallError("ledger.record", res); err != nil {
				return err
			}
			var out struct {
				Records []struct {
					EventID int64 `json:"event_id"`
				} `json:"records"`
			}
			if err := json.Unmarshal(res.Body, &out); err != nil {
				return fmt.Errorf("decoding ledger.record response: %w", err)
			}
			if len(out.Records) == 0 {
				return fmt.Errorf("ledger.record returned no records")
			}
			startedEventID = out.Records[0].EventID
			return nil
		})
		svc := testkit.Resolve[ledger.Service](h)
		var deps []ledger.Dependency
		err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
			var readErr error
			deps, readErr = svc.Dependencies(tx, ledger.ItemID(mustInt64(t, waiterID)))
			return readErr
		})
		if err != nil {
			t.Fatalf("reading dependencies after record: %v", err)
		}
		if len(deps) != 1 || !deps[0].Met {
			t.Fatalf("waiter dependencies after record = %+v, want one met dependency", deps)
		}
	})

	t.Run("ledger.delete", func(t *testing.T) {
		if startedEventID == 0 {
			t.Fatalf("ledger.record did not produce an event id")
		}
		args := map[string]any{"event": startedEventID, "reason": "recorded by mistake"}
		withSettledFailEach(t, h, fault, func() error {
			return toolCallError("ledger.delete", callTool(t, owner, "ledger.delete", args))
		})
		item := ledgerItem(t, h, targetID)
		if item.Status != ledger.EventCreated {
			t.Fatalf("target status after delete = %s, want created", item.Status)
		}
		svc := testkit.Resolve[ledger.Service](h)
		var deps []ledger.Dependency
		err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
			var readErr error
			deps, readErr = svc.Dependencies(tx, ledger.ItemID(mustInt64(t, waiterID)))
			return readErr
		})
		if err != nil {
			t.Fatalf("reading dependencies after delete: %v", err)
		}
		if len(deps) != 1 || deps[0].Met {
			t.Fatalf("waiter dependencies after delete = %+v, want one unmet dependency", deps)
		}
	})

	t.Run("session.register", func(t *testing.T) {
		args := map[string]any{
			"name":      "reconnect",
			"takeover":  true,
			"project":   projectName,
			"directory": h.Repo(projectName).Path(),
		}
		withSettledFailEach(t, h, fault, func() error {
			return toolCallError("session.register", callTool(t, reconnectNew, "session.register", args))
		})
		svc := testkit.Resolve[session.Service](h)
		var got session.Session
		err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
			var readErr error
			got, readErr = svc.ByName(tx, "reconnect")
			return readErr
		})
		if err != nil {
			t.Fatalf("looking up reconnected session: %v", err)
		}
		if got.Name != "reconnect" {
			t.Fatalf("reconnected session = %+v, want name reconnect", got)
		}
		if list := reconnectNew.Notifications(0); len(list.Notifications) != 0 {
			t.Fatalf("reconnected session notifications = %+v, want none", list.Notifications)
		}
	})

	t.Run("reconcile.dismiss", func(t *testing.T) {
		args := map[string]any{"ids": []int64{anomalyID}, "reason": "handled by test"}
		withSettledFailEach(t, h, fault, func() error {
			return toolCallError("reconcile.dismiss", callTool(t, owner, "reconcile.dismiss", args))
		})
		for _, a := range scene.Anomalies(t, owner, projectName) {
			if a.ID == anomalyID {
				t.Fatalf("dismissed anomaly %d still listed", anomalyID)
			}
		}
	})
	h.Stop()
}

func mustInt64(t *testing.T, id string) int64 {
	t.Helper()
	var n int64
	if _, err := fmt.Sscan(id, &n); err != nil {
		t.Fatalf("parsing id %q: %v", id, err)
	}
	return n
}
