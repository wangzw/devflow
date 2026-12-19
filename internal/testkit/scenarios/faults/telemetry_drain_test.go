package faults

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	telemetryDrainStep     = 6 * time.Second
	telemetryDrainAttempts = 3
)

func telemetryLedgerState(t *testing.T, h *testkit.Harness) (persisted, latest int64) {
	t.Helper()
	if err := h.DB().Raw(`SELECT COALESCE(ledger_seq, 0) FROM telemetry_state LIMIT 1`).Scan(&persisted).Error; err != nil {
		t.Fatalf("reading telemetry ledger_seq: %v", err)
	}
	if err := h.DB().Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&latest).Error; err != nil {
		t.Fatalf("reading latest ledger change seq: %v", err)
	}
	return persisted, latest
}

func telemetryWriterIdle(t *testing.T, h *testkit.Harness) bool {
	t.Helper()
	svc := testkit.Resolve[telemetry.Service](h)
	idler, ok := svc.(interface{ Idle() bool })
	if !ok {
		t.Fatalf("telemetry service %T does not report Idle", svc)
	}
	return idler.Idle()
}

func assertTelemetryLedgerDrained(t *testing.T, h *testkit.Harness) {
	t.Helper()
	persisted, latest := telemetryLedgerState(t, h)
	if persisted < latest {
		t.Fatalf("telemetry ledger_seq = %d, want at least latest ledger change seq %d", persisted, latest)
	}
	if !telemetryWriterIdle(t, h) {
		t.Fatalf("telemetry writer is not idle after draining ledger_seq = %d, latest = %d", persisted, latest)
	}
}

// drainTelemetryLedger advances the manual clock past telemetry's five-second
// poll interval until the writer has persisted ledger_seq and is idle; the
// writer's gap wait can consume the first advance.
func drainTelemetryLedger(t *testing.T, h *testkit.Harness) {
	t.Helper()
	for attempt := 0; attempt < telemetryDrainAttempts; attempt++ {
		h.Settle()
		persisted, latest := telemetryLedgerState(t, h)
		if persisted >= latest && telemetryWriterIdle(t, h) {
			return
		}
		h.Clock().Advance(telemetryDrainStep)
	}
	h.Settle()
	assertTelemetryLedgerDrained(t, h)
}

// TestTelemetryLedgerDrainBeforeWriteFault checks that draining after a ledger
// change persists ledger_seq and leaves the telemetry writer idle before a
// write fault is armed.
func TestTelemetryLedgerDrainBeforeWriteFault(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := startHarness(t,
		fullConfig(24*time.Hour, 24*time.Hour, 24*time.Hour),
		testkit.WithPlugins(fault.Plugin()),
	)
	h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	owner := fastSession(t, h, projectName, ownerA)
	createItemREST(t, h, owner, projectName, map[string]any{"kind": "task", "title": "Drain task"})
	h.Settle()

	persisted, latest := telemetryLedgerState(t, h)
	if latest == 0 {
		t.Fatalf("ledger_changes is empty after creating an item")
	}
	if persisted >= latest {
		t.Fatalf("telemetry ledger_seq = %d before drain, want less than latest ledger change seq %d", persisted, latest)
	}

	drainTelemetryLedger(t, h)
	assertTelemetryLedgerDrained(t, h)
	if fault.Fired() {
		t.Fatalf("write fault fired without being armed")
	}
	h.Stop()
}

// TestTelemetryLedgerUndrainedArmHitsLedgerSeqWrite checks that arming directly
// after a ledger change lets the telemetry writer consume the fault on its
// ledger_seq save, leaving the writer busy and ledger_seq unpersisted.
func TestTelemetryLedgerUndrainedArmHitsLedgerSeqWrite(t *testing.T) {
	fault := dbtest.NewWriteFault()
	h := startHarness(t,
		fullConfig(24*time.Hour, 24*time.Hour, 24*time.Hour),
		testkit.WithPlugins(fault.Plugin()),
	)
	h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	owner := fastSession(t, h, projectName, ownerA)
	createItemREST(t, h, owner, projectName, map[string]any{"kind": "task", "title": "Undrained task"})
	h.Settle()

	persisted, latest := telemetryLedgerState(t, h)
	if latest == 0 {
		t.Fatalf("ledger_changes is empty after creating an item")
	}
	if persisted >= latest {
		t.Fatalf("telemetry ledger_seq = %d before arming, want less than latest ledger change seq %d", persisted, latest)
	}

	fault.Arm(1)
	fired := false
	for attempt := 0; attempt < telemetryDrainAttempts; attempt++ {
		h.Clock().Advance(telemetryDrainStep)
		h.WaitFor("telemetry writer to attempt its ledger sequence write", func() bool {
			return fault.Fired() || telemetryWriterIdle(t, h)
		})
		if fault.Fired() {
			fired = true
			break
		}
	}
	if !fired {
		t.Fatalf("write fault armed without draining did not hit the telemetry ledger sequence write")
	}
	if telemetryWriterIdle(t, h) {
		t.Fatalf("telemetry writer is idle after its ledger sequence write failed, so Settle would not time out")
	}
	persisted, latest = telemetryLedgerState(t, h)
	if persisted >= latest {
		t.Fatalf("telemetry ledger_seq = %d after the failed save, want less than latest ledger change seq %d", persisted, latest)
	}

	advanceAndSettle(t, h, telemetryDrainStep)
	assertTelemetryLedgerDrained(t, h)
	h.Stop()
}
