package ledger

import (
	"context"
	"testing"
	"time"
)

// TestSizeFingerprintCoversReadyRows checks ready fields, state transitions,
// deletion, and project isolation.
func TestSizeFingerprintCoversReadyRows(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "1111111"})
	landed := e.event("architect-a", newEvent{Item: unit, Event: EventLanded, Commit: "2222222"})
	fp := func() string {
		t.Helper()
		return e.f.svc.SizeFingerprint(e.f.db, e.project)
	}
	update := func(event EventID, values map[string]any) {
		t.Helper()
		if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", event).Updates(values).Error; err != nil {
			t.Fatalf("updating size row for event %d: %v", event, err)
		}
	}

	pending := fp()
	if pending == "" {
		t.Fatal("SizeFingerprint returned empty string")
	}
	if again := fp(); again != pending {
		t.Fatalf("SizeFingerprint changed on repeat: %q -> %q", pending, again)
	}

	update(submitted, map[string]any{
		"state": string(SizeReady), "base": "b0b0b0b0", "base_derived": true, "commits": 2,
		"code_files": 1, "code_added": 5, "code_deleted": 1,
		"test_files": 1, "test_added": 3, "test_deleted": 0,
		"docs_files": 0, "docs_added": 0, "docs_deleted": 0,
		"generated_files": 0, "generated_added": 0, "generated_deleted": 0,
	})
	ready := fp()
	if ready == pending {
		t.Error("making a size ready did not change SizeFingerprint")
	}
	update(submitted, map[string]any{"code_added": 9})
	changed := fp()
	if changed == ready {
		t.Error("changing size values did not change SizeFingerprint")
	}

	// A second project's ready size does not change project one's fingerprint.
	project2 := e.f.external.addProject("example/other")
	item2 := itemRow{ProjectID: project2, Kind: KindUnit, Title: "other unit"}
	if err := e.f.db.Create(&item2).Error; err != nil {
		t.Fatalf("creating other project item: %v", err)
	}
	event2 := eventRow{ItemID: item2.ID, Position: 1, At: time.Now().UTC(), Event: EventSubmitted, Commit: "3333333"}
	if err := e.f.db.Create(&event2).Error; err != nil {
		t.Fatalf("creating other project event: %v", err)
	}
	if err := e.f.db.Create(&sizeRow{EventID: event2.ID, State: SizeReady, Base: "a0a0a0a0"}).Error; err != nil {
		t.Fatalf("creating other project size: %v", err)
	}
	if got := fp(); got != changed {
		t.Errorf("other project size changed project one fingerprint: %q -> %q", changed, got)
	}
	other := e.f.svc.SizeFingerprint(e.f.db, project2)
	if other == changed || other == "" {
		t.Errorf("other project fingerprint = %q, want distinct non-empty value", other)
	}

	update(submitted, map[string]any{"state": string(SizeNoCommits)})
	if got := fp(); got == changed {
		t.Error("removing ready state did not change SizeFingerprint")
	}
	update(submitted, map[string]any{"state": string(SizeReady)})
	if got := fp(); got != changed {
		t.Errorf("restoring ready state changed SizeFingerprint: %q -> %q", changed, got)
	}
	if err := e.f.db.Where("event_id = ?", submitted).Delete(&sizeRow{}).Error; err != nil {
		t.Fatalf("deleting size row: %v", err)
	}
	if got := fp(); got == changed {
		t.Error("deleting the ready row did not change SizeFingerprint")
	}
	update(landed, map[string]any{"state": string(SizeReady), "base": "c0c0c0c0"})
	deletedEvent := fp()
	if err := e.f.db.Model(&eventRow{}).Where("id = ?", landed).Update("deleted_at", time.Now().UTC()).Error; err != nil {
		t.Fatalf("marking event deleted: %v", err)
	}
	if got := fp(); got == deletedEvent {
		t.Error("deleting the event did not change SizeFingerprint")
	}
}

// TestSizeFingerprintQueryFailure checks a query failure is logged and
// reported as an empty string.
func TestSizeFingerprintQueryFailure(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := e.f.svc.SizeFingerprint(e.f.db.WithContext(ctx), e.project); got != "" {
		t.Errorf("SizeFingerprint with canceled context = %q, want empty", got)
	}
}
