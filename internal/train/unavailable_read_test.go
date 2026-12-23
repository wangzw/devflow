package train

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func unavailableReadTestManager(t *testing.T) (*gorm.DB, *Manager, *managerTestExternal) {
	t.Helper()
	handle := newStoreTestDB(t)
	ext := &managerTestExternal{}
	reg := trainModuleTestBaseRegistry(t, handle, newTrainModuleTestRouter("api"), ext, &managerResolveSessions{})
	manager := trainModuleTestNewManager(t, reg, Module(trainModuleTestOptions(nil)))
	return handle, manager, ext
}

func unavailableReadSeedTarget(t *testing.T, db *gorm.DB, repo, target string) {
	t.Helper()
	row := targetRow{
		Repo:    repo,
		Target:  target,
		Updated: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := db.Table("train_targets").Create(&row).Error; err != nil {
		t.Fatalf("seeding target %s/%s: %v", repo, target, err)
	}
}

func unavailableReadSeedInterval(
	t *testing.T,
	db *gorm.DB,
	repo, target string,
	condition TargetUnavailableCondition,
	start time.Time,
	end *time.Time,
) {
	t.Helper()
	row := targetUnavailableRow{
		Repo:      repo,
		Target:    target,
		Condition: string(condition),
		StartedAt: start.UTC(),
	}
	if end != nil {
		ended := end.UTC()
		row.EndedAt = &ended
	}
	if err := db.Table("train_target_unavailable").Create(&row).Error; err != nil {
		t.Fatalf("seeding unavailable interval for %s/%s/%s: %v", repo, target, condition, err)
	}
}

func unavailableReadInTx(
	t *testing.T,
	db *gorm.DB,
	reader TargetUnavailableReader,
	project external.ProjectID,
	target string,
) ([]TargetUnavailableInterval, error) {
	t.Helper()
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning read transaction: %v", tx.Error)
	}
	defer func() {
		if err := tx.Rollback().Error; err != nil {
			t.Errorf("rolling back read transaction: %v", err)
		}
	}()
	return reader.TargetUnavailable(tx, project, target)
}

func unavailableReadRequireIntervals(
	t *testing.T,
	got []TargetUnavailableInterval,
	err error,
	want []TargetUnavailableInterval,
) {
	t.Helper()
	if err != nil {
		t.Fatalf("TargetUnavailable error = %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("TargetUnavailable returned %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Condition != want[i].Condition ||
			!got[i].Start.Equal(want[i].Start) ||
			!got[i].End.Equal(want[i].End) {
			t.Errorf("interval[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func unavailableReadRequireEmpty(t *testing.T, got []TargetUnavailableInterval, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("TargetUnavailable error = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("TargetUnavailable returned %+v, want empty", got)
	}
}

func unavailableReadSameTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// TestTargetUnavailableReaderFiltersProjectTargetAndOrders checks project and
// target scoping, explicit empty results, ascending ordering and zero End for
// open intervals.
func TestTargetUnavailableReaderFiltersProjectTargetAndOrders(t *testing.T) {
	handle, manager, _ := unavailableReadTestManager(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	for _, key := range []struct{ repo, target string }{
		{"project:1", "main"},
		{"project:1", "release"},
		{"project:1", "idle"},
		{"project:2", "main"},
	} {
		unavailableReadSeedTarget(t, handle, key.repo, key.target)
	}
	t0 := base
	t1 := base.Add(10 * time.Minute)
	t2 := base.Add(20 * time.Minute)
	t3 := base.Add(30 * time.Minute)

	// Insert out of chronological order so ordering by started_at and then id
	// is observable; same starts and overlapping conditions must all return.
	unavailableReadSeedInterval(t, handle, "project:1", "main", TargetUnavailablePaused, t2, nil)
	unavailableReadSeedInterval(t, handle, "project:1", "main", TargetUnavailableBroken, t0, &t1)
	unavailableReadSeedInterval(t, handle, "project:1", "main", TargetUnavailableFull, t0, &t3)
	releaseEnd := base.Add(5 * time.Minute)
	unavailableReadSeedInterval(t, handle, "project:1", "release", TargetUnavailablePaused, base, &releaseEnd)
	projectTwoEnd := base.Add(2 * time.Minute)
	unavailableReadSeedInterval(t, handle, "project:2", "main", TargetUnavailableBroken, base, &projectTwoEnd)
	// A stray interval for a target that is not registered in train_targets is
	// not returned.
	unavailableReadSeedInterval(t, handle, "project:1", "missing", TargetUnavailableFull, base, &projectTwoEnd)

	manager.mu.Lock()
	state := manager.state
	manager.mu.Unlock()
	if state != managerStateNew {
		t.Fatalf("manager state = %v, want new before Start", state)
	}

	got, err := unavailableReadInTx(t, handle, manager, 1, "main")
	unavailableReadRequireIntervals(t, got, err, []TargetUnavailableInterval{
		{Condition: TargetUnavailableBroken, Start: t0, End: t1},
		{Condition: TargetUnavailableFull, Start: t0, End: t3},
		{Condition: TargetUnavailablePaused, Start: t2},
	})
	if len(got) == 3 && !got[2].End.IsZero() {
		t.Errorf("open interval End = %v, want zero", got[2].End)
	}

	got, err = unavailableReadInTx(t, handle, manager, 1, "release")
	unavailableReadRequireIntervals(t, got, err, []TargetUnavailableInterval{
		{Condition: TargetUnavailablePaused, Start: base, End: releaseEnd},
	})

	got, err = unavailableReadInTx(t, handle, manager, 2, "main")
	unavailableReadRequireIntervals(t, got, err, []TargetUnavailableInterval{
		{Condition: TargetUnavailableBroken, Start: base, End: projectTwoEnd},
	})

	for _, tc := range []struct {
		name    string
		project external.ProjectID
		target  string
	}{
		{name: "registered target without rows", project: 1, target: "idle"},
		{name: "unregistered target", project: 1, target: "missing"},
		{name: "unregistered project", project: 3, target: "main"},
		{name: "project zero", project: 0, target: "main"},
		{name: "empty target", project: 1, target: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := unavailableReadInTx(t, handle, manager, tc.project, tc.target)
			unavailableReadRequireEmpty(t, got, err)
		})
	}
}

// TestTargetUnavailableReaderCallerTransactionAndReadOnly checks that reads
// use only the caller's transaction, roll back cleanly, work before Start, and
// leave database state and external calls untouched.
func TestTargetUnavailableReaderCallerTransactionAndReadOnly(t *testing.T) {
	handle, manager, ext := unavailableReadTestManager(t)
	base := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	brokenAt := base
	pausedSince := base.Add(time.Minute)
	if err := handle.Exec(`INSERT INTO train_targets
		(repo, target, updated, broken_at, broken_head, paused, paused_since, at_capacity)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"project:1", "main", base, brokenAt, "head-1", true, pausedSince, true).Error; err != nil {
		t.Fatalf("seeding active target state: %v", err)
	}
	loadTarget := func() targetRow {
		t.Helper()
		var row targetRow
		if err := handle.Table("train_targets").
			Where("repo = ? AND target = ?", "project:1", "main").
			Take(&row).Error; err != nil {
			t.Fatalf("loading target state: %v", err)
		}
		return row
	}
	beforeTarget := loadTarget()
	assertTargetUnchanged := func() {
		t.Helper()
		after := loadTarget()
		if after.AtCapacity != beforeTarget.AtCapacity ||
			after.Paused != beforeTarget.Paused ||
			after.BrokenHead != beforeTarget.BrokenHead ||
			!after.Updated.Equal(beforeTarget.Updated) ||
			!unavailableReadSameTimePtr(after.BrokenAt, beforeTarget.BrokenAt) ||
			!unavailableReadSameTimePtr(after.PausedSince, beforeTarget.PausedSince) ||
			!unavailableReadSameTimePtr(after.InvalidAt, beforeTarget.InvalidAt) {
			t.Errorf("target state changed: before=%+v after=%+v", beforeTarget, after)
		}
	}

	manager.mu.Lock()
	state := manager.state
	manager.mu.Unlock()
	if state != managerStateNew {
		t.Fatalf("manager state = %v, want new before Start", state)
	}

	// Point the manager at another database so a read that bypasses tx would
	// observe the other database's interval.
	otherDB := newStoreTestDB(t)
	unavailableReadSeedTarget(t, otherDB, "project:1", "main")
	otherEnd := base.Add(time.Hour)
	unavailableReadSeedInterval(t, otherDB, "project:1", "main", TargetUnavailableFull, base.Add(-time.Hour), &otherEnd)
	manager.db = otherDB

	tx := handle.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning caller transaction: %v", tx.Error)
	}
	insertedStart := base.Add(5 * time.Minute)
	if err := tx.Exec(`INSERT INTO train_target_unavailable
		(repo, target, condition, started_at, ended_at) VALUES (?, ?, ?, ?, ?)`,
		"project:1", "main", "broken", insertedStart, nil).Error; err != nil {
		t.Fatalf("inserting uncommitted interval: %v", err)
	}
	got, err := manager.TargetUnavailable(tx, 1, "main")
	unavailableReadRequireIntervals(t, got, err, []TargetUnavailableInterval{
		{Condition: TargetUnavailableBroken, Start: insertedStart},
	})
	if rollbackErr := tx.Rollback().Error; rollbackErr != nil {
		t.Fatalf("rolling back caller transaction: %v", rollbackErr)
	}
	manager.db = handle

	got, err = unavailableReadInTx(t, handle, manager, 1, "main")
	unavailableReadRequireEmpty(t, got, err)
	for _, table := range []string{"train_target_unavailable", "train_events", "train_actions"} {
		var count int64
		if countErr := handle.Table(table).Count(&count).Error; countErr != nil {
			t.Fatalf("counting %s: %v", table, countErr)
		}
		if count != 0 {
			t.Errorf("%s rows = %d, want 0", table, count)
		}
	}

	beforeRead := dbtest.Dump(t, handle)
	got, err = unavailableReadInTx(t, handle, manager, 1, "main")
	unavailableReadRequireEmpty(t, got, err)
	afterRead := dbtest.Dump(t, handle)
	if afterRead != beforeRead {
		t.Errorf("read changed database state:\nbefore:\n%s\nafter:\n%s", beforeRead, afterRead)
	}
	assertTargetUnchanged()

	if listCalls, tokenCalls := ext.counts(); listCalls != 0 || tokenCalls != 0 {
		t.Errorf("external calls after reads = list:%d token:%d, want 0/0", listCalls, tokenCalls)
	}

	if _, err := manager.TargetUnavailable(nil, 1, "main"); err == nil {
		t.Error("TargetUnavailable with nil transaction error = nil, want error")
	}
}

// TestTargetUnavailableReaderErrors checks missing schema and database errors
// are returned instead of an empty result.
func TestTargetUnavailableReaderErrors(t *testing.T) {
	t.Run("missing unavailable table", func(t *testing.T) {
		handle, manager, _ := unavailableReadTestManager(t)
		unavailableReadSeedTarget(t, handle, "project:1", "main")
		if err := handle.Exec("DROP TABLE train_target_unavailable").Error; err != nil {
			t.Fatalf("dropping train_target_unavailable: %v", err)
		}
		got, err := unavailableReadInTx(t, handle, manager, 1, "main")
		if err == nil {
			t.Fatal("TargetUnavailable on missing table error = nil, want error")
		}
		if len(got) != 0 {
			t.Errorf("TargetUnavailable on missing table returned %+v, want empty", got)
		}
	})

	t.Run("missing target table", func(t *testing.T) {
		handle, manager, _ := unavailableReadTestManager(t)
		unavailableReadSeedTarget(t, handle, "project:1", "main")
		if err := handle.Exec("DROP TABLE train_targets").Error; err != nil {
			t.Fatalf("dropping train_targets: %v", err)
		}
		got, err := unavailableReadInTx(t, handle, manager, 1, "main")
		if err == nil {
			t.Fatal("TargetUnavailable on missing target table error = nil, want error")
		}
		if len(got) != 0 {
			t.Errorf("TargetUnavailable on missing target table returned %+v, want empty", got)
		}
	})

	t.Run("database error", func(t *testing.T) {
		handle, manager, _ := unavailableReadTestManager(t)
		unavailableReadSeedTarget(t, handle, "project:1", "main")
		tx := handle.Begin()
		if tx.Error != nil {
			t.Fatalf("beginning transaction: %v", tx.Error)
		}
		if err := tx.Rollback().Error; err != nil {
			t.Fatalf("rolling back transaction: %v", err)
		}
		got, err := manager.TargetUnavailable(tx, 1, "main")
		if err == nil {
			t.Fatal("TargetUnavailable on finished transaction error = nil, want error")
		}
		if len(got) != 0 {
			t.Errorf("TargetUnavailable on finished transaction returned %+v, want empty", got)
		}
	})
}
