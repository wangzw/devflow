package train

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
)

func storeRunsTestIntPtr(v int) *int { return &v }

func storeRunsTestInsertSegment(t *testing.T, db *gorm.DB, st *store, repo, target, branch, state string, checkPR *int) segmentRow {
	t.Helper()
	seg := storeTestSegmentRow(repo, target, branch)
	seg.State = state
	seg.CheckPR = checkPR
	if err := st.insertSegment(db, &seg); err != nil {
		t.Fatalf("inserting segment %s/%s: %v", repo, branch, err)
	}
	return seg
}

func storeRunsTestInsertRun(t *testing.T, db *gorm.DB, st *store, row runRow) runRow {
	t.Helper()
	if err := st.insertRun(db, &row); err != nil {
		t.Fatalf("inserting run %d in %s: %v", row.GitHubRunID, row.Repo, err)
	}
	return row
}

// TestStoreRunsCRUDAndProjectIsolation checks run lookup, update, finish and project isolation with identical GitHub run IDs.
func TestStoreRunsCRUDAndProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	segA := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/main/a", "checking", nil)
	segB := storeRunsTestInsertSegment(t, db, st, storeTestRepoB, "main", "train/main/b", "checking", nil)

	zone := time.FixedZone("UTC+8", 8*3600)
	started := time.Date(2026, 12, 14, 17, 0, 0, 0, zone)
	ended := started.Add(2 * time.Minute)
	runA := storeRunsTestInsertRun(t, db, st, runRow{
		Repo:        storeTestRepoA,
		SegmentID:   segA.ID,
		GitHubRunID: 901,
		RunAttempt:  1,
		URL:         "https://example.test/runs/901/a",
		Started:     &started,
		Ended:       &ended,
		Verdict:     "failed",
		DemandJSON:  `{"hosted":1}`,
		Conclusion:  "failure",
		FailedJobs:  `["unit"]`,
		FailedTests: `["TestOne"]`,
	})
	runB := storeRunsTestInsertRun(t, db, st, runRow{
		Repo:        storeTestRepoB,
		SegmentID:   segB.ID,
		GitHubRunID: 901,
		RunAttempt:  1,
		URL:         "https://example.test/runs/901/b",
		Verdict:     "passed",
		Conclusion:  "success",
	})

	foundA, ok, err := st.runByGitHubAttempt(db, storeTestRepoA, 901, 1)
	if err != nil || !ok {
		t.Fatalf("runByGitHubAttempt repo A: found=%v err=%v", ok, err)
	}
	if foundA.ID != runA.ID || foundA.URL != runA.URL || foundA.Verdict != "failed" || foundA.FailedTests != `["TestOne"]` {
		t.Fatalf("stored run A = %+v", foundA)
	}
	if foundA.Started == nil || foundA.Started.Location() != time.UTC || !foundA.Started.Equal(started) {
		t.Errorf("stored run A started = %v, want %v in UTC", foundA.Started, started)
	}
	if foundA.Ended == nil || foundA.Ended.Location() != time.UTC || !foundA.Ended.Equal(ended) {
		t.Errorf("stored run A ended = %v, want %v in UTC", foundA.Ended, ended)
	}
	foundB, ok, err := st.runByGitHubAttempt(db, storeTestRepoB, 901, 1)
	if err != nil || !ok {
		t.Fatalf("runByGitHubAttempt repo B: found=%v err=%v", ok, err)
	}
	if foundB.ID != runB.ID || foundB.URL != runB.URL || foundB.Verdict != "passed" {
		t.Errorf("stored run B = %+v", foundB)
	}
	if _, ok, err = st.runByGitHubAttempt(db, storeTestRepoA, 901, 2); err != nil || ok {
		t.Errorf("runByGitHubAttempt attempt 2: found=%v err=%v, want false nil", ok, err)
	}
	if _, ok, err = st.runByGitHubAttempt(db, "project:missing", 901, 1); err != nil || ok {
		t.Errorf("runByGitHubAttempt missing project: found=%v err=%v, want false nil", ok, err)
	}

	row, ok, err := st.runByID(db, storeTestRepoA, runA.ID)
	if err != nil || !ok || row.ID != runA.ID {
		t.Errorf("runByID repo A runA: row=%+v ok=%v err=%v", row, ok, err)
	}
	if _, ok, err = st.runByID(db, storeTestRepoA, runB.ID); err != nil || ok {
		t.Errorf("runByID repo A runB: found=%v err=%v, want false nil", ok, err)
	}
	if _, ok, err = st.runByID(db, storeTestRepoB, runA.ID); err != nil || ok {
		t.Errorf("runByID repo B runA: found=%v err=%v, want false nil", ok, err)
	}

	updated := foundA
	updated.Verdict = "passed"
	updated.Conclusion = "success"
	updated.Ended = nil
	updated.Started = &started
	if err = st.updateRun(db, updated); err != nil {
		t.Fatalf("updating run: %v", err)
	}
	reloaded, ok, err := st.runByGitHubAttempt(db, storeTestRepoA, 901, 1)
	if err != nil || !ok {
		t.Fatalf("loading updated run: found=%v err=%v", ok, err)
	}
	if reloaded.Verdict != "passed" || reloaded.Conclusion != "success" || reloaded.Ended != nil {
		t.Errorf("updated run = %+v", reloaded)
	}
	cross := updated
	cross.Repo = storeTestRepoB
	cross.Verdict = "cross-project"
	if err = st.updateRun(db, cross); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("cross-project updateRun error = %v, want ErrRecordNotFound", err)
	}
	stillA, _, err := st.runByID(db, storeTestRepoA, runA.ID)
	if err != nil {
		t.Fatalf("reloading run A after cross-project update: %v", err)
	}
	if stillA.Verdict != "passed" {
		t.Errorf("run A verdict = %q after cross-project update, want passed", stillA.Verdict)
	}
	if err = st.updateRun(db, runRow{Repo: "", ID: runA.ID}); err == nil {
		t.Error("updateRun with empty repo succeeded, want an error")
	}

	finishAt := time.Date(2026, 12, 14, 18, 30, 0, 0, zone)
	var changed bool
	if changed, err = st.finishRun(db, storeTestRepoB, runA.ID, finishAt, "failed", "failure"); err != nil || changed {
		t.Errorf("finishRun with wrong repo: changed=%v err=%v, want false nil", changed, err)
	}
	unchanged, _, err := st.runByID(db, storeTestRepoA, runA.ID)
	if err != nil {
		t.Fatalf("reloading run A after wrong-repo finishRun: %v", err)
	}
	if unchanged.Ended != nil || unchanged.Verdict != "passed" {
		t.Errorf("run A changed by wrong-repo finishRun: %+v", unchanged)
	}
	if changed, err = st.finishRun(db, storeTestRepoA, runA.ID, finishAt, "failed", "failure"); err != nil || !changed {
		t.Errorf("finishRun: changed=%v err=%v, want true nil", changed, err)
	}
	finished, _, err := st.runByID(db, storeTestRepoA, runA.ID)
	if err != nil {
		t.Fatalf("reloading finished run: %v", err)
	}
	if finished.Verdict != "failed" || finished.Conclusion != "failure" || finished.Ended == nil || finished.Ended.Location() != time.UTC || !finished.Ended.Equal(finishAt) {
		t.Errorf("finished run = %+v, want failed/failure ended %v UTC", finished, finishAt)
	}
	if changed, err = st.finishRun(db, storeTestRepoA, runA.ID, finishAt.Add(time.Minute), "passed", "success"); err != nil || changed {
		t.Errorf("second finishRun: changed=%v err=%v, want false nil", changed, err)
	}
	if changed, err = st.finishRun(db, storeTestRepoA, 0, finishAt, "failed", "failure"); err == nil || changed {
		t.Errorf("finishRun invalid id: changed=%v err=%v, want error", changed, err)
	}
	if changed, err = st.finishRun(db, "", runA.ID, finishAt, "failed", "failure"); err == nil || changed {
		t.Errorf("finishRun empty repo: changed=%v err=%v, want error", changed, err)
	}

	runBAfter, ok, err := st.runByID(db, storeTestRepoB, runB.ID)
	if err != nil || !ok {
		t.Fatalf("reloading run B: found=%v err=%v", ok, err)
	}
	if runBAfter.Verdict != "passed" || runBAfter.Ended != nil {
		t.Errorf("run B changed by repo A operations: %+v", runBAfter)
	}
}

// TestStoreRunInsertOwnership checks that runs require their segment to exist in the same project repo.
func TestStoreRunInsertOwnership(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	segA := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/main/a", "checking", nil)

	wrongRepo := runRow{Repo: storeTestRepoB, SegmentID: segA.ID, GitHubRunID: 903, RunAttempt: 1}
	if err := st.insertRun(db, &wrongRepo); err == nil {
		t.Error("insertRun with a segment from another repo succeeded, want an error")
	}
	empty := runRow{Repo: "", SegmentID: segA.ID, GitHubRunID: 904, RunAttempt: 1}
	if err := st.insertRun(db, &empty); err == nil {
		t.Error("insertRun with empty repo succeeded, want an error")
	}
}
