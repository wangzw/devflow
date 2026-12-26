package train

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

var checkDurationBase = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func checkDurationSeedSegment(t *testing.T, db *gorm.DB, repo, target string) int64 {
	t.Helper()
	row := segmentRow{
		Repo:        repo,
		Target:      target,
		Branch:      "train/" + target + "/" + t.Name() + time.Now().Format("150405.000000000"),
		Kind:        "normal",
		Base:        "base",
		Head:        "head",
		RequestedBy: "test",
		State:       "landed",
		AcceptedAt:  checkDurationBase,
	}
	if err := db.Table("train_segments").Create(&row).Error; err != nil {
		t.Fatalf("seeding segment: %v", err)
	}
	return row.ID
}

type checkDurationRun struct {
	attempt    int
	started    *time.Time
	ended      *time.Time
	conclusion string
}

var checkDurationRunSeq int64

func checkDurationSeedRun(t *testing.T, db *gorm.DB, repo string, segment int64, run checkDurationRun) {
	t.Helper()
	checkDurationRunSeq++
	row := runRow{
		Repo:        repo,
		SegmentID:   segment,
		GitHubRunID: checkDurationRunSeq,
		RunAttempt:  run.attempt,
		Started:     run.started,
		Ended:       run.ended,
		Conclusion:  run.conclusion,
	}
	if row.Conclusion == "" {
		row.Conclusion = "success"
	}
	if err := db.Table("train_runs").Create(&row).Error; err != nil {
		t.Fatalf("seeding run: %v", err)
	}
}

func checkDurationAt(minutes int) *time.Time {
	v := checkDurationBase.Add(time.Duration(minutes) * time.Minute)
	return &v
}

func checkDurationRead(t *testing.T, db *gorm.DB, m *Manager, project external.ProjectID, since time.Time) ([]CheckDuration, error) {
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
	return m.CheckDurations(tx, project, since)
}

func checkDurationRequire(t *testing.T, got []CheckDuration, err error, want []CheckDuration) {
	t.Helper()
	if err != nil {
		t.Fatalf("CheckDurations error = %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("CheckDurations returned %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Segment != want[i].Segment || !got[i].Started.Equal(want[i].Started) || !got[i].Ended.Equal(want[i].Ended) {
			t.Errorf("duration[%d] = %+v, want %+v", i, got[i], want[i])
		}
		if got[i].Started.Location() != time.UTC || got[i].Ended.Location() != time.UTC {
			t.Errorf("duration[%d] times are not UTC: %+v", i, got[i])
		}
	}
}

func TestCheckDurationEarliestStartLatestEnd(t *testing.T) {
	handle, manager, _ := unavailableReadTestManager(t)
	seg := checkDurationSeedSegment(t, handle, "project:1", "main")
	checkDurationSeedRun(t, handle, "project:1", seg, checkDurationRun{attempt: 1, started: checkDurationAt(2), ended: checkDurationAt(10)})
	checkDurationSeedRun(t, handle, "project:1", seg, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(7)})
	got, err := checkDurationRead(t, handle, manager, 1, time.Time{})
	checkDurationRequire(t, got, err, []CheckDuration{{Segment: seg, Started: *checkDurationAt(1), Ended: *checkDurationAt(10)}})
}

func TestCheckDurationIgnoresLaterAttempts(t *testing.T) {
	handle, manager, _ := unavailableReadTestManager(t)
	seg := checkDurationSeedSegment(t, handle, "project:1", "main")
	checkDurationSeedRun(t, handle, "project:1", seg, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(10)})
	checkDurationSeedRun(t, handle, "project:1", seg, checkDurationRun{attempt: 2, started: checkDurationAt(11), ended: checkDurationAt(30)})
	got, err := checkDurationRead(t, handle, manager, 1, time.Time{})
	checkDurationRequire(t, got, err, []CheckDuration{{Segment: seg, Started: *checkDurationAt(1), Ended: *checkDurationAt(10)}})
}

func TestCheckDurationSkipsUnfinishedFirstAttempt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		started *time.Time
		ended   *time.Time
	}{
		{name: "missing ended", started: checkDurationAt(2), ended: nil},
		{name: "missing started", started: nil, ended: checkDurationAt(9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle, manager, _ := unavailableReadTestManager(t)
			seg := checkDurationSeedSegment(t, handle, "project:1", "main")
			checkDurationSeedRun(t, handle, "project:1", seg, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(10)})
			checkDurationSeedRun(t, handle, "project:1", seg, checkDurationRun{attempt: 1, started: tc.started, ended: tc.ended})
			got, err := checkDurationRead(t, handle, manager, 1, time.Time{})
			checkDurationRequire(t, got, err, nil)
		})
	}
}

func TestCheckDurationSkipsCancelledFirstAttempt(t *testing.T) {
	handle, manager, _ := unavailableReadTestManager(t)
	cancelled := checkDurationSeedSegment(t, handle, "project:1", "main")
	checkDurationSeedRun(t, handle, "project:1", cancelled, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(10)})
	checkDurationSeedRun(t, handle, "project:1", cancelled, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(3), conclusion: "cancelled"})
	failed := checkDurationSeedSegment(t, handle, "project:1", "main")
	checkDurationSeedRun(t, handle, "project:1", failed, checkDurationRun{attempt: 1, started: checkDurationAt(20), ended: checkDurationAt(25), conclusion: "failure"})
	got, err := checkDurationRead(t, handle, manager, 1, time.Time{})
	checkDurationRequire(t, got, err, []CheckDuration{{Segment: failed, Started: *checkDurationAt(20), Ended: *checkDurationAt(25)}})
}

func TestCheckDurationSinceBoundaryAndFuture(t *testing.T) {
	handle, manager, _ := unavailableReadTestManager(t)
	early := checkDurationSeedSegment(t, handle, "project:1", "main")
	checkDurationSeedRun(t, handle, "project:1", early, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(9)})
	equal := checkDurationSeedSegment(t, handle, "project:1", "main")
	checkDurationSeedRun(t, handle, "project:1", equal, checkDurationRun{attempt: 1, started: checkDurationAt(2), ended: checkDurationAt(10)})
	future := checkDurationSeedSegment(t, handle, "project:1", "release")
	farFuture := checkDurationBase.Add(1000 * time.Hour)
	checkDurationSeedRun(t, handle, "project:1", future, checkDurationRun{attempt: 1, started: checkDurationAt(3), ended: &farFuture})
	got, err := checkDurationRead(t, handle, manager, 1, *checkDurationAt(10))
	checkDurationRequire(t, got, err, []CheckDuration{
		{Segment: equal, Started: *checkDurationAt(2), Ended: *checkDurationAt(10)},
		{Segment: future, Started: *checkDurationAt(3), Ended: farFuture},
	})
}

func TestCheckDurationOrdersByEndedThenSegment(t *testing.T) {
	handle, manager, _ := unavailableReadTestManager(t)
	a := checkDurationSeedSegment(t, handle, "project:1", "main")
	b := checkDurationSeedSegment(t, handle, "project:1", "main")
	c := checkDurationSeedSegment(t, handle, "project:1", "release")
	checkDurationSeedRun(t, handle, "project:1", a, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(20)})
	checkDurationSeedRun(t, handle, "project:1", b, checkDurationRun{attempt: 1, started: checkDurationAt(2), ended: checkDurationAt(10)})
	checkDurationSeedRun(t, handle, "project:1", c, checkDurationRun{attempt: 1, started: checkDurationAt(3), ended: checkDurationAt(10)})
	got, err := checkDurationRead(t, handle, manager, 1, time.Time{})
	checkDurationRequire(t, got, err, []CheckDuration{
		{Segment: b, Started: *checkDurationAt(2), Ended: *checkDurationAt(10)},
		{Segment: c, Started: *checkDurationAt(3), Ended: *checkDurationAt(10)},
		{Segment: a, Started: *checkDurationAt(1), Ended: *checkDurationAt(20)},
	})
}

func TestCheckDurationProjectScope(t *testing.T) {
	handle, manager, _ := unavailableReadTestManager(t)
	one := checkDurationSeedSegment(t, handle, "project:1", "main")
	two := checkDurationSeedSegment(t, handle, "project:2", "main")
	checkDurationSeedRun(t, handle, "project:1", one, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(5)})
	checkDurationSeedRun(t, handle, "project:2", two, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(8)})
	got, err := checkDurationRead(t, handle, manager, 2, time.Time{})
	checkDurationRequire(t, got, err, []CheckDuration{{Segment: two, Started: *checkDurationAt(1), Ended: *checkDurationAt(8)}})
	for _, project := range []external.ProjectID{0, 3} {
		got, err = checkDurationRead(t, handle, manager, project, time.Time{})
		checkDurationRequire(t, got, err, nil)
		if got == nil {
			t.Errorf("project %d: result is nil, want empty slice", project)
		}
	}
}

func TestCheckDurationReadOnlyAndTransaction(t *testing.T) {
	handle, manager, ext := unavailableReadTestManager(t)
	seg := checkDurationSeedSegment(t, handle, "project:1", "main")
	checkDurationSeedRun(t, handle, "project:1", seg, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(5)})

	otherDB := newStoreTestDB(t)
	otherSeg := checkDurationSeedSegment(t, otherDB, "project:1", "main")
	checkDurationSeedRun(t, otherDB, "project:1", otherSeg, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(50)})
	manager.db = otherDB

	before := dbtest.Dump(t, handle)
	got, err := checkDurationRead(t, handle, manager, 1, time.Time{})
	checkDurationRequire(t, got, err, []CheckDuration{{Segment: seg, Started: *checkDurationAt(1), Ended: *checkDurationAt(5)}})
	if after := dbtest.Dump(t, handle); after != before {
		t.Errorf("read changed database state:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if listCalls, tokenCalls := ext.counts(); listCalls != 0 || tokenCalls != 0 {
		t.Errorf("external calls after reads = list:%d token:%d, want 0/0", listCalls, tokenCalls)
	}
	if _, err := manager.CheckDurations(nil, 1, time.Time{}); err == nil {
		t.Error("CheckDurations with nil transaction error = nil, want error")
	}
}

func TestCheckDurationDatabaseError(t *testing.T) {
	handle, manager, _ := unavailableReadTestManager(t)
	seg := checkDurationSeedSegment(t, handle, "project:1", "main")
	checkDurationSeedRun(t, handle, "project:1", seg, checkDurationRun{attempt: 1, started: checkDurationAt(1), ended: checkDurationAt(5)})
	tx := handle.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning transaction: %v", tx.Error)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rolling back transaction: %v", err)
	}
	got, err := manager.CheckDurations(tx, 1, time.Time{})
	if err == nil {
		t.Fatal("CheckDurations on finished transaction error = nil, want error")
	}
	if len(got) != 0 {
		t.Errorf("CheckDurations on finished transaction returned %+v, want empty", got)
	}
}
