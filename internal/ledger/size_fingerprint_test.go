package ledger

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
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
		got, err := e.f.svc.SizeFingerprint(e.f.db, e.project, 0)
		if err != nil {
			t.Fatalf("SizeFingerprint: %v", err)
		}
		return got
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
	other, err := e.f.svc.SizeFingerprint(e.f.db, project2, 0)
	if err != nil {
		t.Fatalf("SizeFingerprint for other project: %v", err)
	}
	if other == changed || other == "" {
		t.Errorf("other project fingerprint = %q, want distinct non-empty value", other)
	}
	batch, err := e.f.svc.SizeFingerprints(e.f.db, []external.ProjectID{e.project, project2, e.project}, 0)
	if err != nil {
		t.Fatalf("SizeFingerprints: %v", err)
	}
	if len(batch) != 2 || batch[e.project] != changed || batch[project2] != other {
		t.Errorf("SizeFingerprints = %+v, want project %d=%q and project %d=%q",
			batch, e.project, changed, project2, other)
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

// TestSizeFingerprintBaselineFilter checks only ready rows after the baseline
// contribute to the fingerprint so a lagging baseline does not rescan history.
func TestSizeFingerprintBaselineFilter(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	first := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "1111111"})
	second := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "2222222"})
	for _, id := range []EventID{first, second} {
		if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", id).Updates(map[string]any{
			"state": string(SizeReady), "base": "b0b0b0b0", "code_added": 1,
		}).Error; err != nil {
			t.Fatalf("making size of event %d ready: %v", id, err)
		}
	}
	fp := func(after EventID) string {
		t.Helper()
		got, err := e.f.svc.SizeFingerprint(e.f.db, e.project, after)
		if err != nil {
			t.Fatalf("SizeFingerprint(after=%d): %v", after, err)
		}
		return got
	}
	update := func(event EventID, values map[string]any) {
		t.Helper()
		if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", event).Updates(values).Error; err != nil {
			t.Fatalf("updating size row for event %d: %v", event, err)
		}
	}

	all := fp(0)
	afterFirst := fp(first)
	if all == afterFirst {
		t.Fatalf("baseline excluding the first ready row did not change fingerprint: %q", all)
	}
	update(first, map[string]any{"code_added": 50})
	if got := fp(first); got != afterFirst {
		t.Errorf("changing a ready row at or before the baseline changed fingerprint: %q -> %q", afterFirst, got)
	}
	if got := fp(0); got == all {
		t.Error("changing a ready row after baseline zero did not change fingerprint")
	}
	changeBeforeSecond := fp(first)
	update(second, map[string]any{"code_added": 70})
	if got := fp(first); got == changeBeforeSecond {
		t.Error("changing the ready row after the baseline did not change fingerprint")
	}
	empty := fp(second)
	if got := fp(second); got != empty {
		t.Errorf("fingerprint after the last event changed: %q -> %q", empty, got)
	}
	update(second, map[string]any{"code_added": 90})
	if got := fp(second); got != empty {
		t.Errorf("changing a ready row at or before the baseline changed empty fingerprint: %q -> %q", empty, got)
	}
}

// TestSizeFingerprintQueryFailure checks a query failure is logged and returned
// as an error instead of an empty fingerprint.
func TestSizeFingerprintQueryFailure(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := e.f.svc.SizeFingerprint(e.f.db.WithContext(ctx), e.project, 0)
	if !errors.Is(err, context.Canceled) || got != "" {
		t.Errorf("SizeFingerprint with canceled context = (%q, %v), want (empty, context canceled)", got, err)
	}
}

func seedReadySizeRows(t testing.TB, e *sizeEnv, project external.ProjectID, count int) EventID {
	t.Helper()
	item := itemRow{ProjectID: project, Kind: KindUnit, Title: fmt.Sprintf("%d ready rows", count)}
	if err := e.f.db.Create(&item).Error; err != nil {
		t.Fatalf("creating item for ready rows: %v", err)
	}
	at := time.Now().UTC()
	const chunk = 500
	for start := 0; start < count; start += chunk {
		n := min(chunk, count-start)
		firstPosition := start + 1
		lastPosition := start + n
		if err := e.f.db.Exec(`
			WITH RECURSIVE seq(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM seq WHERE x < ?)
			INSERT INTO events (item_id, position, at, event, "commit")
			SELECT ?, ? - 1 + x, ?, 'submitted', 'c1c1c1c1' FROM seq
		`, n, int64(item.ID), firstPosition, at).Error; err != nil {
			t.Fatalf("creating events %d to %d: %v", firstPosition, lastPosition, err)
		}
		if err := e.f.db.Exec(`
			INSERT INTO event_sizes (
				event_id, state, base, base_derived, commits,
				code_files, code_added, code_deleted,
				test_files, test_added, test_deleted,
				docs_files, docs_added, docs_deleted,
				generated_files, generated_added, generated_deleted
			)
			SELECT e.id, 'ready', 'b0b0b0b0', 1, 2,
			       3, 1 + (e.id % 1000), 1,
			       2, 1 + (e.id % 500), 0,
			       1, 1 + (e.id % 250), 0,
			       0, 0, 0
			FROM events AS e
			WHERE e.item_id = ? AND e.position BETWEEN ? AND ?
			ORDER BY e.id ASC
		`, int64(item.ID), firstPosition, lastPosition).Error; err != nil {
			t.Fatalf("creating ready size rows %d to %d: %v", firstPosition, lastPosition, err)
		}
	}
	var last EventID
	if err := e.f.db.Model(&eventRow{}).Where("item_id = ?", item.ID).
		Select("MAX(id)").Scan(&last).Error; err != nil {
		t.Fatalf("finding last ready event: %v", err)
	}
	return last
}

// TestSizeFingerprintTenThousandReadyRows measures the cost of fingerprinting
// ten thousand ready size rows across four projects and checks the fingerprint
// stays bounded by the baseline.
func TestSizeFingerprintTenThousandReadyRows(t *testing.T) {
	e := newSizeEnv(t)
	const (
		projects   = 4
		perProject = 2_500
	)
	projectIDs := []external.ProjectID{e.project}
	for i := 1; i < projects; i++ {
		projectIDs = append(projectIDs, e.f.external.addProject(fmt.Sprintf("example/ready-%d", i)))
	}
	var last EventID
	for _, project := range projectIDs {
		if end := seedReadySizeRows(t, e, project, perProject); end > last {
			last = end
		}
	}

	start := time.Now()
	got, err := e.f.svc.SizeFingerprints(e.f.db, projectIDs, 0)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SizeFingerprints with %d ready rows: %v", projects*perProject, err)
	}
	if len(got) != projects {
		t.Fatalf("SizeFingerprints entries = %d, want %d", len(got), projects)
	}
	for _, project := range projectIDs {
		if got[project] == "" {
			t.Fatalf("SizeFingerprints[%d] is empty", project)
		}
	}
	t.Logf("SizeFingerprints scanned %d ready rows across %d projects in %s",
		projects*perProject, projects, elapsed)
	if elapsed > 5*time.Second {
		t.Errorf("SizeFingerprints on %d ready rows took %s, want at most 5s", projects*perProject, elapsed)
	}
	again, err := e.f.svc.SizeFingerprints(e.f.db, projectIDs, 0)
	if err != nil {
		t.Fatalf("repeated SizeFingerprints: %v", err)
	}
	if !reflect.DeepEqual(again, got) {
		t.Error("repeated SizeFingerprints changed with no writes")
	}

	start = time.Now()
	empty, err := e.f.svc.SizeFingerprints(e.f.db, projectIDs, last)
	baselineElapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SizeFingerprints after the last event: %v", err)
	}
	for _, project := range projectIDs {
		if empty[project] == got[project] {
			t.Errorf("baseline filtering did not exclude ready rows for project %d", project)
		}
	}
	t.Logf("SizeFingerprints after the last event skipped %d ready rows in %s",
		projects*perProject, baselineElapsed)
}
