package ledger

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func whlAssertWaitLoad(t *testing.T, label string, wait ledgerWait, want *hostload.Sample) {
	t.Helper()
	if want == nil {
		if wait.HostLoad1 != nil || wait.HostCPUs != nil || wait.HostMemRatio != nil {
			t.Errorf("%s host load = (%v, %v, %v), want all null",
				label, wait.HostLoad1, wait.HostCPUs, wait.HostMemRatio)
		}
		return
	}
	if wait.HostLoad1 == nil || wait.HostCPUs == nil || wait.HostMemRatio == nil {
		t.Fatalf("%s host load = (%v, %v, %v), want (%v, %v, %v)",
			label, wait.HostLoad1, wait.HostCPUs, wait.HostMemRatio,
			want.Load1, want.CPUs, want.MemAvailableRatio)
	}
	if *wait.HostLoad1 != want.Load1 || *wait.HostCPUs != want.CPUs || *wait.HostMemRatio != want.MemAvailableRatio {
		t.Errorf("%s host load = (%v, %v, %v), want (%v, %v, %v)",
			label, *wait.HostLoad1, *wait.HostCPUs, *wait.HostMemRatio,
			want.Load1, want.CPUs, want.MemAvailableRatio)
	}
}

// TestWaitHostLoadRecordsLoadSample checks a load wait records the sampled
// host load and returns it in start_wait and show.
func TestWaitHostLoadRecordsLoadSample(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	sample := hostload.Sample{Load1: 13.2, CPUs: 128, MemAvailableRatio: 0.92}
	e.f.svc.hostLoad = hostload.Fixed{Value: sample}
	unit := wtUnit(t, e, "engineer-1", "Unit")
	started, raw := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "tests use all cores",
	})
	if started.Duplicate || started.Wait.ID == 0 {
		t.Fatalf("start_wait = %+v, duplicate = %v, want a new wait", started.Wait, started.Duplicate)
	}
	wtAssertWaitKeys(t, "start_wait wait", showObject(t, raw)["wait"])
	whlAssertWaitLoad(t, "start_wait wait", started.Wait, &sample)

	showRaw := e.rawOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
	shownRaw := wtRawWaitByID(t, showObject(t, showRaw)["waits"], started.Wait.ID)
	wtAssertWaitKeys(t, "show wait", mustMarshalJSON(t, shownRaw))
	shown := e.callOK("engineer-1", map[string]any{"item": fmt.Sprint(unit)})
	if len(shown.Waits) != 1 {
		t.Fatalf("show waits = %+v, want one wait", shown.Waits)
	}
	whlAssertWaitLoad(t, "show wait", shown.Waits[0], &sample)

	stored := wtWaitByID(t, e, started.Wait.ID)
	if stored.HostLoad == nil || *stored.HostLoad != sample {
		t.Errorf("stored host load = %+v, want %+v", stored.HostLoad, sample)
	}
}

// TestWaitHostLoadAnswerWaitHasNullLoad checks an answer wait records null host
// load in start_wait and show even when a sampler is configured.
func TestWaitHostLoadAnswerWaitHasNullLoad(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	e.f.svc.hostLoad = hostload.Fixed{Value: hostload.Sample{Load1: 13.2, CPUs: 128, MemAvailableRatio: 0.92}}
	started, raw := wtStartOK(t, e, "engineer-1", map[string]any{
		"kind": WaitAnswer, "waited_session": "architect", "reason": "answer needed",
	})
	waitRaw := showObject(t, showObject(t, raw)["wait"])
	whlAssertWaitLoad(t, "start_wait answer", started.Wait, nil)
	showAssertNull(t, "start_wait.host_load1", waitRaw["host_load1"])
	showAssertNull(t, "start_wait.host_cpus", waitRaw["host_cpus"])
	showAssertNull(t, "start_wait.host_mem_available_ratio", waitRaw["host_mem_available_ratio"])

	showRaw := e.rawOK("engineer-1", map[string]any{})
	shownRaw := wtRawWaitByID(t, showObject(t, showRaw)["waits"], started.Wait.ID)
	wtAssertWaitKeys(t, "show answer wait", mustMarshalJSON(t, shownRaw))
	showAssertNull(t, "show.host_load1", shownRaw["host_load1"])
	showAssertNull(t, "show.host_cpus", shownRaw["host_cpus"])
	showAssertNull(t, "show.host_mem_available_ratio", shownRaw["host_mem_available_ratio"])
	shown := e.callOK("engineer-1", map[string]any{})
	if len(shown.Waits) != 1 {
		t.Fatalf("show waits = %+v, want one wait", shown.Waits)
	}
	whlAssertWaitLoad(t, "show answer wait", shown.Waits[0], nil)
}

// TestWaitHostLoadSamplingErrorStillRecordsWait checks a sampling error records
// the load wait with null host load fields.
func TestWaitHostLoadSamplingErrorStillRecordsWait(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	e.f.svc.hostLoad = hostload.Fixed{Err: errors.New("load unavailable")}
	unit := wtUnit(t, e, "engineer-1", "Unit")
	started, raw := wtStartOK(t, e, "engineer-1", map[string]any{
		"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "tests use all cores",
	})
	if started.Duplicate || started.Wait.ID == 0 {
		t.Fatalf("start_wait = %+v, duplicate = %v, want a new wait", started.Wait, started.Duplicate)
	}
	whlAssertWaitLoad(t, "start_wait wait", started.Wait, nil)
	waitRaw := showObject(t, showObject(t, raw)["wait"])
	showAssertNull(t, "start_wait.host_load1", waitRaw["host_load1"])
	showAssertNull(t, "start_wait.host_cpus", waitRaw["host_cpus"])
	showAssertNull(t, "start_wait.host_mem_available_ratio", waitRaw["host_mem_available_ratio"])
	if got := wtWaitCount(t, e); got != 1 {
		t.Errorf("wait count = %d, want 1", got)
	}
}

// TestWaitHostLoadDuplicateKeepsOriginalSample checks a duplicate returns the
// original wait with its first sample after the sampler value changes.
func TestWaitHostLoadDuplicateKeepsOriginalSample(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	first := hostload.Sample{Load1: 13.2, CPUs: 128, MemAvailableRatio: 0.92}
	e.f.svc.hostLoad = hostload.Fixed{Value: first}
	unit := wtUnit(t, e, "engineer-1", "Unit")
	args := map[string]any{"item": fmt.Sprint(unit), "kind": WaitLoad, "reason": "tests use all cores"}
	started, _ := wtStartOK(t, e, "engineer-1", args)
	if started.Duplicate {
		t.Fatal("first load wait reported duplicate")
	}

	e.f.svc.hostLoad = hostload.Fixed{Value: hostload.Sample{Load1: 2.5, CPUs: 64, MemAvailableRatio: 0.4}}
	again, _ := wtStartOK(t, e, "engineer-1", args)
	if !again.Duplicate || again.Wait.ID != started.Wait.ID {
		t.Fatalf("duplicate start_wait = %+v, want duplicate of wait %d", again, started.Wait.ID)
	}
	whlAssertWaitLoad(t, "duplicate wait", again.Wait, &first)
	stored := wtWaitByID(t, e, started.Wait.ID)
	if stored.HostLoad == nil || *stored.HostLoad != first {
		t.Errorf("stored host load = %+v, want %+v", stored.HostLoad, first)
	}
}

// TestWaitHostLoadMigrationUpgrade checks upgrading a 0011 database applies
// 0012 and leaves existing waits with null host load columns.
func TestWaitHostLoadMigrationUpgrade(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openMigrationsAt(t, path, ledgerMigrationsThrough(t, "0011_pending_session.sql"))
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := old.Exec(
		`INSERT INTO waits (id, project_id, kind, reason, started_at, started_by) VALUES (5, 7, 'load', 'legacy', ?, 3)`,
		at,
	).Error; err != nil {
		t.Fatalf("seeding waits: %v", err)
	}
	closeOld()

	db, _ := openMigrationsAt(t, path, Module(Options{Clock: testclock.New(at)}))
	applied := metricsAppliedMigrations(t, db)
	if len(applied) == 0 || applied[len(applied)-1] != "0012_wait_host_load.sql" {
		t.Fatalf("applied migrations = %v, want 0012_wait_host_load.sql last", applied)
	}
	var row struct {
		Load1 *float64 `gorm:"column:host_load1"`
		CPUs  *int     `gorm:"column:host_cpus"`
		Ratio *float64 `gorm:"column:host_mem_available_ratio"`
	}
	if err := db.Raw(
		`SELECT host_load1, host_cpus, host_mem_available_ratio FROM waits WHERE id = 5`,
	).Scan(&row).Error; err != nil {
		t.Fatalf("reading upgraded waits host load columns: %v", err)
	}
	if row.Load1 != nil || row.CPUs != nil || row.Ratio != nil {
		t.Errorf("upgraded wait host load = (%v, %v, %v), want all null", row.Load1, row.CPUs, row.Ratio)
	}
	var got []Wait
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		var err error
		got, err = newService(db, nil, nil, testclock.New(at)).Waits(tx, WaitFilter{ID: 5})
		return err
	}); err != nil {
		t.Fatalf("reading waits: %v", err)
	}
	if len(got) != 1 || got[0].ID != 5 || got[0].Kind != WaitLoad || got[0].Reason != "legacy" || got[0].HostLoad != nil {
		t.Errorf("upgraded waits = %+v, want the legacy load wait with no host load", got)
	}
}
