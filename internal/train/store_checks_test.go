package train

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"gorm.io/gorm"
)

func storeChecksTestInsertCheckRun(t *testing.T, db *gorm.DB, st *store, row checkRunRow) checkRunRow {
	t.Helper()
	if err := st.insertCheckRun(db, &row); err != nil {
		t.Fatalf("inserting check run %d in %s: %v", row.CheckRunID, row.Repo, err)
	}
	return row
}

func storeChecksTestInsertFailure(t *testing.T, db *gorm.DB, st *store, repo string, segmentID int64, row failureRow, diffFilesJSON string, diffFileCount int) {
	t.Helper()
	if err := st.insertFailure(db, repo, segmentID, row, diffFilesJSON, diffFileCount); err != nil {
		t.Fatalf("inserting failure for segment %d in %s: %v", segmentID, repo, err)
	}
}

func storeChecksTestInsertAction(t *testing.T, db *gorm.DB, st *store, row actionRow) int64 {
	t.Helper()
	id, err := st.insertAction(db, row)
	if err != nil {
		t.Fatalf("inserting action %s in %s: %v", row.Kind, row.Repo, err)
	}
	return id
}

// TestStoreCanonicalCheckRun checks check-run timestamp canonicalization.
func TestStoreCanonicalCheckRun(t *testing.T) {
	zone := time.FixedZone("UTC+8", 8*3600)
	started := time.Date(2026, 12, 14, 17, 0, 0, 0, zone)
	completed := started.Add(time.Minute)
	row := canonicalCheckRun(checkRunRow{Started: &started, Completed: &completed})
	if row.Started == nil || row.Started.Location() != time.UTC || !row.Started.Equal(started) {
		t.Errorf("canonical started = %v, want %v in UTC", row.Started, started)
	}
	if row.Completed == nil || row.Completed.Location() != time.UTC || !row.Completed.Equal(completed) {
		t.Errorf("canonical completed = %v, want %v in UTC", row.Completed, completed)
	}
	empty := canonicalCheckRun(checkRunRow{})
	if empty.Started != nil || empty.Completed != nil {
		t.Errorf("canonical nil times = %+v, want nil times", empty)
	}
}

// TestStoreChecksRunAndCheckRunUpsert checks run and check-run persistence, lookup and completion behavior.
func TestStoreChecksRunAndCheckRunUpsert(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	seg := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/checks/upsert", "checking", nil)
	zone := time.FixedZone("UTC+8", 8*3600)
	started := time.Date(2026, 12, 14, 17, 0, 0, 0, zone)
	ended := started.Add(time.Minute)
	run := storeRunsTestInsertRun(t, db, st, runRow{
		Repo:        storeTestRepoA,
		SegmentID:   seg.ID,
		GitHubRunID: 902,
		RunAttempt:  1,
		URL:         "https://example.test/runs/902",
		Started:     &started,
		Verdict:     "failed",
		Conclusion:  "failure",
	})

	checkRun := storeChecksTestInsertCheckRun(t, db, st, checkRunRow{
		Repo:       storeTestRepoA,
		RunID:      &run.ID,
		SegmentID:  seg.ID,
		CheckRunID: 501,
		Name:       "unit",
		AppID:      7,
		Conclusion: "failure",
		State:      "completed",
		Started:    &started,
		Completed:  &ended,
	})
	foundCheck, ok, err := st.checkRunByRunAndID(db, storeTestRepoA, run.ID, 501)
	if err != nil || !ok {
		t.Fatalf("checkRunByRunAndID() found=%v err=%v", ok, err)
	}
	if foundCheck.ID != checkRun.ID || foundCheck.Name != "unit" || foundCheck.AppID != 7 || foundCheck.Conclusion != "failure" || foundCheck.State != "completed" {
		t.Fatalf("stored check run = %+v", foundCheck)
	}
	if foundCheck.Started == nil || foundCheck.Started.Location() != time.UTC || !foundCheck.Started.Equal(started) {
		t.Errorf("stored check run started = %v, want %v in UTC", foundCheck.Started, started)
	}
	if foundCheck.Completed == nil || foundCheck.Completed.Location() != time.UTC || !foundCheck.Completed.Equal(ended) {
		t.Errorf("stored check run completed = %v, want %v in UTC", foundCheck.Completed, ended)
	}
	if _, ok, err = st.checkRunByRunAndID(db, storeTestRepoA, run.ID, 502); err != nil || ok {
		t.Errorf("checkRunByRunAndID missing check: found=%v err=%v, want false nil", ok, err)
	}
	if _, ok, err = st.checkRunByRunAndID(db, storeTestRepoB, run.ID, 501); err != nil || ok {
		t.Errorf("checkRunByRunAndID wrong repo: found=%v err=%v, want false nil", ok, err)
	}
	byID, ok, err := st.checkRunByID(db, storeTestRepoA, 501)
	if err != nil || !ok || byID.ID != checkRun.ID {
		t.Errorf("checkRunByID repo A: row=%+v ok=%v err=%v", byID, ok, err)
	}
	if _, ok, err = st.checkRunByID(db, storeTestRepoB, 501); err != nil || ok {
		t.Errorf("checkRunByID wrong repo: found=%v err=%v, want false nil", ok, err)
	}

	checkRun.Conclusion = "success"
	checkRun.State = "completed"
	if err = st.updateCheckRun(db, checkRun); err != nil {
		t.Fatalf("updating check run: %v", err)
	}
	updated, ok, err := st.checkRunByID(db, storeTestRepoA, 501)
	if err != nil || !ok || updated.Conclusion != "success" {
		t.Fatalf("updated check run = %+v ok=%v err=%v, want success", updated, ok, err)
	}

	second := storeChecksTestInsertCheckRun(t, db, st, checkRunRow{
		Repo:       storeTestRepoA,
		RunID:      &run.ID,
		SegmentID:  seg.ID,
		CheckRunID: 502,
		Name:       "lint",
		AppID:      7,
		State:      "in_progress",
		Started:    &started,
	})
	checks, err := st.checkRunsForRun(db, storeTestRepoA, run.ID)
	if err != nil || len(checks) != 2 {
		t.Fatalf("checkRunsForRun() len=%d err=%v, want 2", len(checks), err)
	}
	if checks[0].CheckRunID != 501 || checks[0].Conclusion != "success" || checks[1].CheckRunID != 502 {
		t.Fatalf("check runs = %+v", checks)
	}
	otherChecks, err := st.checkRunsForRun(db, storeTestRepoB, run.ID)
	if err != nil || len(otherChecks) != 0 || otherChecks == nil {
		t.Errorf("checkRunsForRun wrong repo = %#v err=%v, want non-nil empty", otherChecks, err)
	}

	completedAt := started.Add(2 * time.Minute)
	if err = st.completeCheckRun(db, storeTestRepoB, second.ID, "completed", "failure", &started, &completedAt); err != nil {
		t.Fatalf("completeCheckRun wrong repo: %v", err)
	}
	unchanged, _, err := st.checkRunByID(db, storeTestRepoA, 502)
	if err != nil {
		t.Fatalf("reloading check run after wrong-repo complete: %v", err)
	}
	if unchanged.State != "in_progress" || unchanged.Completed != nil {
		t.Errorf("check run changed by wrong-repo completeCheckRun: %+v", unchanged)
	}
	if err = st.completeCheckRun(db, storeTestRepoA, second.ID, "completed", "failure", &started, &completedAt); err != nil {
		t.Fatalf("completeCheckRun: %v", err)
	}
	completed, _, err := st.checkRunByID(db, storeTestRepoA, 502)
	if err != nil {
		t.Fatalf("reloading completed check run: %v", err)
	}
	if completed.State != "completed" || completed.Conclusion != "failure" || completed.Completed == nil || !completed.Completed.Equal(completedAt) {
		t.Errorf("completed check run = %+v", completed)
	}
	if err = st.completeCheckRun(db, storeTestRepoA, second.ID, "completed", "success", &started, &time.Time{}); err != nil {
		t.Fatalf("second completeCheckRun: %v", err)
	}
	stillCompleted, _, err := st.checkRunByID(db, storeTestRepoA, 502)
	if err != nil {
		t.Fatalf("reloading check run after second complete: %v", err)
	}
	if stillCompleted.Conclusion != "failure" || stillCompleted.Completed == nil || !stillCompleted.Completed.Equal(completedAt) {
		t.Errorf("second completeCheckRun changed completed row: %+v", stillCompleted)
	}
}

// TestStoreChecksFailuresAndCheckPR checks failure persistence and segment check PR updates per project.
func TestStoreChecksFailuresAndCheckPR(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	seg := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/checks/failures-a", "checking", nil)
	otherSeg := storeRunsTestInsertSegment(t, db, st, storeTestRepoB, "main", "train/checks/failures-b", "checking", nil)

	if err := st.updateSegmentCheckPR(db, storeTestRepoA, seg.ID, 101); err != nil {
		t.Fatalf("updating check_pr: %v", err)
	}
	updated, ok, err := st.segmentByID(db, storeTestRepoA, seg.ID)
	if err != nil || !ok || updated.CheckPR == nil || *updated.CheckPR != 101 {
		t.Fatalf("segment check_pr = %v ok=%v err=%v, want 101", updated.CheckPR, ok, err)
	}
	if err = st.updateSegmentCheckPR(db, storeTestRepoB, seg.ID, 202); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("cross-project updateSegmentCheckPR error = %v, want ErrRecordNotFound", err)
	}
	unchanged, _, err := st.segmentByID(db, storeTestRepoA, seg.ID)
	if err != nil {
		t.Fatalf("reloading segment: %v", err)
	}
	if unchanged.CheckPR == nil || *unchanged.CheckPR != 101 {
		t.Errorf("segment check_pr = %v after cross-project update, want 101", unchanged.CheckPR)
	}
	if err = st.updateSegmentCheckPR(db, storeTestRepoA, 999999, 303); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("updateSegmentCheckPR missing segment error = %v, want ErrRecordNotFound", err)
	}

	run := storeRunsTestInsertRun(t, db, st, runRow{
		Repo:        storeTestRepoA,
		SegmentID:   seg.ID,
		GitHubRunID: 903,
		RunAttempt:  1,
		Started:     &storeTestBaseTime,
	})
	otherRun := storeRunsTestInsertRun(t, db, st, runRow{
		Repo:        storeTestRepoB,
		SegmentID:   otherSeg.ID,
		GitHubRunID: 903,
		RunAttempt:  1,
	})
	rows := []failureRow{
		{
			RunID: &run.ID, Source: "check_run", CheckName: "unit", AppID: 7, Test: "TestA",
			Job: "unit", Conclusion: "failure", LogURL: "https://example.test/log", Evidence: `{"check":"unit"}`,
		},
		{
			RunID: &run.ID, Source: "check_run", CheckName: "unit", AppID: 7, Test: "TestB",
			Job: "unit", Conclusion: "failure", LogURL: "https://example.test/log", Evidence: `{"check":"unit"}`,
		},
	}
	for _, row := range rows {
		storeChecksTestInsertFailure(t, db, st, storeTestRepoA, seg.ID, row, `["a.txt","b.txt"]`, 2)
	}
	stored, err := st.failuresForSegment(db, storeTestRepoA, seg.ID)
	if err != nil || len(stored) != 2 {
		t.Fatalf("failuresForSegment() len=%d err=%v, want 2", len(stored), err)
	}
	if stored[0].Repo != storeTestRepoA || stored[0].SegmentID != seg.ID || stored[0].RunID == nil || *stored[0].RunID != run.ID || stored[0].Test != "TestA" || stored[0].DiffFileCount != 2 || stored[0].DiffFilesJSON != `["a.txt","b.txt"]` {
		t.Fatalf("stored failure = %+v", stored[0])
	}
	otherRows, err := st.failuresForSegment(db, storeTestRepoB, seg.ID)
	if err != nil || len(otherRows) != 0 || otherRows == nil {
		t.Errorf("failuresForSegment wrong repo = %#v err=%v, want non-nil empty", otherRows, err)
	}

	storeChecksTestInsertFailure(t, db, st, storeTestRepoB, otherSeg.ID, failureRow{
		RunID: &otherRun.ID, Source: "check_run", CheckName: "unit", Test: "Other",
		Conclusion: "failure",
	}, `[]`, 0)
	if err = st.insertFailure(db, storeTestRepoA, seg.ID, failureRow{
		RunID: &otherRun.ID, Source: "check_run", CheckName: "cross",
	}, `[]`, 0); err == nil {
		t.Error("insertFailure with a run from another repo succeeded, want an error")
	}
	if err = st.insertFailure(db, storeTestRepoA, otherSeg.ID, failureRow{Source: "check_run"}, `[]`, 0); err == nil {
		t.Error("insertFailure with a segment from another repo succeeded, want an error")
	}

	if err = st.deleteFailuresForSegment(db, storeTestRepoB, seg.ID); err != nil {
		t.Fatalf("deleteFailuresForSegment wrong repo: %v", err)
	}
	remaining, err := st.failuresForSegment(db, storeTestRepoA, seg.ID)
	if err != nil || len(remaining) != 2 {
		t.Errorf("failures after wrong-repo delete len=%d err=%v, want 2", len(remaining), err)
	}
	if err = st.deleteFailuresForSegment(db, storeTestRepoA, seg.ID); err != nil {
		t.Fatalf("deleting failures: %v", err)
	}
	stored, err = st.failuresForSegment(db, storeTestRepoA, seg.ID)
	if err != nil || len(stored) != 0 {
		t.Fatalf("failures after delete len=%d err=%v, want 0", len(stored), err)
	}
	otherStored, err := st.failuresForSegment(db, storeTestRepoB, otherSeg.ID)
	if err != nil || len(otherStored) != 1 {
		t.Errorf("other project failures len=%d err=%v, want 1", len(otherStored), err)
	}
}

// TestStoreCheckUpsertBehaviorsAndIsolation checks project-scoped check-run upserts, parent ownership and field preservation.
func TestStoreCheckUpsertBehaviorsAndIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	segA := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/checks/upsert-a", "checking", nil)
	segB := storeRunsTestInsertSegment(t, db, st, storeTestRepoB, "main", "train/checks/upsert-b", "checking", nil)
	runA := storeRunsTestInsertRun(t, db, st, runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 910, RunAttempt: 1})
	runB := storeRunsTestInsertRun(t, db, st, runRow{Repo: storeTestRepoB, SegmentID: segB.ID, GitHubRunID: 910, RunAttempt: 1})
	started := storeTestBaseTime
	completed := storeTestBaseTime.Add(time.Minute)

	nextA := checkRunRow{
		Repo: storeTestRepoA, RunID: &runA.ID, SegmentID: segA.ID, CheckRunID: 501,
		Name: "unit-a", AppID: 7, Conclusion: "failure", State: "completed",
		Started: &started, Completed: &completed,
	}
	insertedA, found, err := st.upsertCheckRun(db, &nextA)
	if err != nil || found || insertedA.ID == 0 {
		t.Fatalf("upsert new check run A: row=%+v found=%v err=%v", insertedA, found, err)
	}
	if insertedA.Repo != storeTestRepoA || insertedA.Name != "unit-a" || insertedA.RunID == nil || *insertedA.RunID != runA.ID || insertedA.SegmentID != segA.ID {
		t.Errorf("inserted check run A = %+v", insertedA)
	}
	nextB := checkRunRow{
		Repo: storeTestRepoB, RunID: &runB.ID, SegmentID: segB.ID, CheckRunID: 501,
		Name: "unit-b", AppID: 9, Conclusion: "success", State: "completed",
		Started: &started, Completed: &completed,
	}
	insertedB, found, err := st.upsertCheckRun(db, &nextB)
	if err != nil || found || insertedB.ID == 0 {
		t.Fatalf("upsert new check run B: row=%+v found=%v err=%v", insertedB, found, err)
	}
	if insertedB.Repo != storeTestRepoB || insertedB.Name != "unit-b" {
		t.Errorf("inserted check run B = %+v", insertedB)
	}
	if insertedA.ID == insertedB.ID {
		t.Errorf("check run IDs in different repos collide: %d", insertedA.ID)
	}
	checkA, ok, err := st.checkRunByID(db, storeTestRepoA, 501)
	if err != nil || !ok || checkA.Name != "unit-a" || checkA.Repo != storeTestRepoA {
		t.Errorf("check run A after B insert = %+v ok=%v err=%v", checkA, ok, err)
	}
	checkB, ok, err := st.checkRunByID(db, storeTestRepoB, 501)
	if err != nil || !ok || checkB.Name != "unit-b" || checkB.Repo != storeTestRepoB {
		t.Errorf("check run B = %+v ok=%v err=%v", checkB, ok, err)
	}
	checksA, err := st.checkRunsForRun(db, storeTestRepoA, runA.ID)
	if err != nil || len(checksA) != 1 || checksA[0].Name != "unit-a" {
		t.Errorf("check runs A = %+v err=%v", checksA, err)
	}
	checksB, err := st.checkRunsForRun(db, storeTestRepoB, runB.ID)
	if err != nil || len(checksB) != 1 || checksB[0].Name != "unit-b" {
		t.Errorf("check runs B = %+v err=%v", checksB, err)
	}

	regressed := checkRunRow{
		Repo: storeTestRepoA, RunID: &runA.ID, SegmentID: segA.ID, CheckRunID: 501,
		Name: "ignored", State: "in_progress",
	}
	preserved, found, err := st.upsertCheckRun(db, &regressed)
	if err != nil || !found {
		t.Fatalf("upsert completed check run: found=%v err=%v, want true nil", found, err)
	}
	if preserved.ID != checkA.ID || preserved.Name != "unit-a" || preserved.Completed == nil || !preserved.Completed.Equal(completed) {
		t.Errorf("completed check run was not preserved: %+v", preserved)
	}
	afterPreserve, _, err := st.checkRunByID(db, storeTestRepoA, 501)
	if err != nil {
		t.Fatalf("reloading preserved check run: %v", err)
	}
	if afterPreserve.Name != "unit-a" || afterPreserve.State != "completed" || afterPreserve.Completed == nil {
		t.Errorf("preserved check run changed in store: %+v", afterPreserve)
	}

	incomplete := checkRunRow{
		Repo: storeTestRepoA, RunID: &runA.ID, SegmentID: segA.ID, CheckRunID: 502,
		Name: "lint", State: "in_progress", Started: &started,
	}
	insertedIncomplete, found, err := st.upsertCheckRun(db, &incomplete)
	if err != nil || found {
		t.Fatalf("upsert incomplete check run: row=%+v found=%v err=%v", insertedIncomplete, found, err)
	}
	merge := checkRunRow{
		Repo: storeTestRepoA, CheckRunID: 502, Name: "lint", Conclusion: "success", State: "completed",
		Completed: &completed,
	}
	merged, found, err := st.upsertCheckRun(db, &merge)
	if err != nil || !found {
		t.Fatalf("upsert merge check run: row=%+v found=%v err=%v", merged, found, err)
	}
	if merged.RunID == nil || *merged.RunID != runA.ID || merged.SegmentID != segA.ID || merged.Conclusion != "success" || merged.Completed == nil {
		t.Errorf("merged check run = %+v, want preserved run and segment with completion", merged)
	}
	reloadedMerge, _, err := st.checkRunByID(db, storeTestRepoA, 502)
	if err != nil {
		t.Fatalf("reloading merged check run: %v", err)
	}
	if reloadedMerge.RunID == nil || *reloadedMerge.RunID != runA.ID || reloadedMerge.SegmentID != segA.ID || reloadedMerge.Conclusion != "success" || reloadedMerge.Completed == nil {
		t.Errorf("stored merged check run = %+v", reloadedMerge)
	}

	recomplete := checkRunRow{
		Repo: storeTestRepoA, CheckRunID: 501, Name: "unit-a-updated", AppID: 7,
		Conclusion: "success", State: "completed", Completed: &completed,
	}
	updatedCompleted, found, err := st.upsertCheckRun(db, &recomplete)
	if err != nil || !found {
		t.Fatalf("upsert re-completed check run: row=%+v found=%v err=%v", updatedCompleted, found, err)
	}
	if updatedCompleted.ID != checkA.ID || updatedCompleted.Name != "unit-a-updated" || updatedCompleted.RunID == nil || *updatedCompleted.RunID != runA.ID || updatedCompleted.SegmentID != segA.ID {
		t.Errorf("re-completed check run = %+v", updatedCompleted)
	}

	if _, _, err = st.upsertCheckRun(db, nil); err == nil {
		t.Error("upsertCheckRun(nil) succeeded, want an error")
	}
	if _, _, err = st.upsertCheckRun(db, &checkRunRow{CheckRunID: 503}); err == nil {
		t.Error("upsertCheckRun with empty repo succeeded, want an error")
	}
	if err = st.insertCheckRun(db, &checkRunRow{Repo: storeTestRepoA, RunID: &runB.ID, SegmentID: segA.ID, CheckRunID: 601}); err == nil {
		t.Error("insertCheckRun with a run from another repo succeeded, want an error")
	}
	if err = st.insertCheckRun(db, &checkRunRow{Repo: storeTestRepoA, SegmentID: segB.ID, CheckRunID: 602}); err == nil {
		t.Error("insertCheckRun with a segment from another repo succeeded, want an error")
	}
	if err = st.insertCheckRun(db, nil); err == nil {
		t.Error("insertCheckRun(nil) succeeded, want an error")
	}

	crossUpdate := afterPreserve
	crossUpdate.RunID = &runB.ID
	if err = st.updateCheckRun(db, crossUpdate); err == nil {
		t.Error("updateCheckRun with a run from another repo succeeded, want an error")
	}
	crossUpdate = afterPreserve
	crossUpdate.SegmentID = segB.ID
	if err = st.updateCheckRun(db, crossUpdate); err == nil {
		t.Error("updateCheckRun with a segment from another repo succeeded, want an error")
	}
	crossUpdate = afterPreserve
	crossUpdate.Repo = storeTestRepoB
	if err = st.updateCheckRun(db, crossUpdate); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("cross-project updateCheckRun error = %v, want ErrRecordNotFound", err)
	}
	stillCheckA, _, err := st.checkRunByID(db, storeTestRepoA, 501)
	if err != nil {
		t.Fatalf("reloading check run A after cross updates: %v", err)
	}
	if stillCheckA.RunID == nil || *stillCheckA.RunID != runA.ID || stillCheckA.SegmentID != segA.ID || stillCheckA.Repo != storeTestRepoA {
		t.Errorf("check run A changed by cross updates: %+v", stillCheckA)
	}
	if err = st.updateCheckRun(db, checkRunRow{Repo: storeTestRepoA, ID: 999999, SegmentID: segA.ID}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("updateCheckRun missing row error = %v, want ErrRecordNotFound", err)
	}
}

// TestStoreCheckRequestAndCancelHelpers checks check-request detection, pending cancel actions and newer branch-head filtering.
func TestStoreCheckRequestAndCancelHelpers(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	pr := 55
	prSegment := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/checks/pr", "checking", &pr)
	if had, err := st.segmentHadCheckRequest(db, prSegment); err != nil || !had {
		t.Errorf("segmentHadCheckRequest with check_pr: had=%v err=%v, want true nil", had, err)
	}
	openSegment := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/checks/open", "checking", nil)
	if had, err := st.segmentHadCheckRequest(db, openSegment); err != nil || had {
		t.Errorf("segmentHadCheckRequest open without check_pr: had=%v err=%v, want false nil", had, err)
	}

	ended := storeTestBaseTime.Add(time.Hour)
	endedSegment := storeTestSegmentRow(storeTestRepoA, "main", "train/checks/ended")
	endedSegment.State = "voided"
	endedSegment.Ended = &ended
	if err := st.insertSegment(db, &endedSegment); err != nil {
		t.Fatalf("inserting ended segment: %v", err)
	}
	storeChecksTestInsertAction(t, db, st, actionRow{
		Repo: storeTestRepoA, Target: "main", Kind: actionKindCloseCheckRequest,
		Intent: `{"segment_id":` + storeRunsTestInt64String(endedSegment.ID) + `}`,
		Status: string(actionPending), Created: ended,
	})
	if had, err := st.segmentHadCheckRequest(db, endedSegment); err != nil || !had {
		t.Errorf("segmentHadCheckRequest with close action: had=%v err=%v, want true nil", had, err)
	}
	storeChecksTestInsertAction(t, db, st, actionRow{
		Repo: storeTestRepoB, Target: "main", Kind: actionKindCloseCheckRequest,
		Intent: `{"segment_id":` + storeRunsTestInt64String(endedSegment.ID) + `}`,
		Status: string(actionPending), Created: ended,
	})
	if had, err := st.segmentHadCheckRequest(db, endedSegment); err != nil || !had {
		t.Errorf("segmentHadCheckRequest with cross-project action: had=%v err=%v, want true from own project", had, err)
	}

	noActionEnded := storeTestSegmentRow(storeTestRepoA, "main", "train/checks/ended-none")
	noActionEnded.State = "voided"
	noActionEnded.Ended = &ended
	if err := st.insertSegment(db, &noActionEnded); err != nil {
		t.Fatalf("inserting ended segment without action: %v", err)
	}
	storeChecksTestInsertAction(t, db, st, actionRow{
		Repo: storeTestRepoB, Target: "main", Kind: actionKindCloseCheckRequest,
		Intent: `{"segment_id":` + storeRunsTestInt64String(noActionEnded.ID) + `}`,
		Status: string(actionPending), Created: ended.Add(time.Minute),
	})
	storeChecksTestInsertAction(t, db, st, actionRow{
		Repo: storeTestRepoA, Target: "main", Kind: actionKindCloseCheckRequest,
		Intent: `not-json`, Status: string(actionPending), Created: ended.Add(2 * time.Minute),
	})
	storeChecksTestInsertAction(t, db, st, actionRow{
		Repo: storeTestRepoA, Target: "main", Kind: actionKindCloseCheckRequest,
		Intent: `{"segment_id":` + storeRunsTestInt64String(noActionEnded.ID+1000) + `}`,
		Status: string(actionPending), Created: ended.Add(3 * time.Minute),
	})
	if had, err := st.segmentHadCheckRequest(db, noActionEnded); err != nil || had {
		t.Errorf("segmentHadCheckRequest with only unrelated actions: had=%v err=%v, want false nil", had, err)
	}
	beforeEnded := storeTestSegmentRow(storeTestRepoA, "main", "train/checks/ended-early")
	beforeEnded.State = "voided"
	beforeEnded.Ended = &ended
	if err := st.insertSegment(db, &beforeEnded); err != nil {
		t.Fatalf("inserting ended segment for early action: %v", err)
	}
	storeChecksTestInsertAction(t, db, st, actionRow{
		Repo: storeTestRepoA, Target: "main", Kind: actionKindCloseCheckRequest,
		Intent: `{"segment_id":` + storeRunsTestInt64String(beforeEnded.ID) + `}`,
		Status: string(actionPending), Created: ended.Add(-2 * time.Hour),
	})
	if had, err := st.segmentHadCheckRequest(db, beforeEnded); err != nil || had {
		t.Errorf("segmentHadCheckRequest with early action: had=%v err=%v, want false nil", had, err)
	}
	if had, err := st.segmentHadCheckRequest(db, segmentRow{Repo: ""}); err == nil || had {
		t.Errorf("segmentHadCheckRequest empty repo: had=%v err=%v, want error", had, err)
	}

	seg := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/checks/cancel", "checking", nil)
	insertCancel := func(repo, target, status, intent string) {
		storeChecksTestInsertAction(t, db, st, actionRow{
			Repo: repo, Target: target, Kind: actionKindCancelRun, Intent: intent, Status: status, Created: storeTestBaseTime,
		})
	}
	insertCancel(storeTestRepoA, "main", string(actionPending), `{"run_id":7,"segment_id":`+storeRunsTestInt64String(seg.ID)+`}`)
	insertCancel(storeTestRepoA, "main", string(actionPending), `{"run_id":8,"segment_id":`+storeRunsTestInt64String(seg.ID+1)+`}`)
	insertCancel(storeTestRepoA, "main", string(actionDone), `{"run_id":9,"segment_id":`+storeRunsTestInt64String(seg.ID)+`}`)
	insertCancel(storeTestRepoA, "main", string(actionPending), `not-json`)
	insertCancel(storeTestRepoA, "main", string(actionPending), `{"run_id":0,"segment_id":`+storeRunsTestInt64String(seg.ID)+`}`)
	insertCancel(storeTestRepoA, "main", string(actionPending), `{"run_id":10,"segment_id":`+storeRunsTestInt64String(seg.ID)+`}`)
	insertCancel(storeTestRepoB, "main", string(actionPending), `{"run_id":11,"segment_id":`+storeRunsTestInt64String(seg.ID)+`}`)
	insertCancel(storeTestRepoA, "integ", string(actionPending), `{"run_id":12,"segment_id":`+storeRunsTestInt64String(seg.ID)+`}`)

	pending, err := st.pendingCancelRunActionsForSegment(db, storeTestRepoA, "main", seg.ID)
	if err != nil {
		t.Fatalf("pendingCancelRunActionsForSegment: %v", err)
	}
	if len(pending) != 2 || !pending[7] || !pending[10] {
		t.Errorf("pending cancel actions A = %v, want runs 7 and 10", pending)
	}
	pendingB, err := st.pendingCancelRunActionsForSegment(db, storeTestRepoB, "main", seg.ID)
	if err != nil {
		t.Fatalf("pendingCancelRunActionsForSegment B: %v", err)
	}
	if len(pendingB) != 1 || !pendingB[11] {
		t.Errorf("pending cancel actions B = %v, want run 11", pendingB)
	}
	pendingInteg, err := st.pendingCancelRunActionsForSegment(db, storeTestRepoA, "integ", seg.ID)
	if err != nil {
		t.Fatalf("pendingCancelRunActionsForSegment integ: %v", err)
	}
	if len(pendingInteg) != 1 || !pendingInteg[12] {
		t.Errorf("pending cancel actions integ = %v, want run 12", pendingInteg)
	}
	if _, err := st.pendingCancelRunActionsForSegment(db, "", "main", seg.ID); err == nil {
		t.Error("pendingCancelRunActionsForSegment empty repo succeeded, want an error")
	}

	newerBranch := "train/checks/newer"
	newerHead := "head-newer"
	olderA := storeTestSegmentRow(storeTestRepoA, "main", newerBranch)
	olderA.Head = newerHead
	olderA.State = "voided"
	olderA.Ended = &ended
	if err := st.insertSegment(db, &olderA); err != nil {
		t.Fatalf("inserting older segment A: %v", err)
	}
	otherProject := storeTestSegmentRow(storeTestRepoB, "main", newerBranch)
	otherProject.Head = newerHead
	otherProject.State = "voided"
	otherProject.Ended = &ended
	if err := st.insertSegment(db, &otherProject); err != nil {
		t.Fatalf("inserting segment B: %v", err)
	}
	if newer, err := st.hasNewerSegmentWithBranchHead(db, storeTestRepoA, olderA.ID, newerBranch, newerHead); err != nil || newer {
		t.Errorf("hasNewerSegmentWithBranchHead across projects: newer=%v err=%v, want false nil", newer, err)
	}
	newerA := storeTestSegmentRow(storeTestRepoA, "main", newerBranch)
	newerA.Head = newerHead
	newerA.State = "voided"
	newerA.Ended = &ended
	if err := st.insertSegment(db, &newerA); err != nil {
		t.Fatalf("inserting newer segment A: %v", err)
	}
	if newer, err := st.hasNewerSegmentWithBranchHead(db, storeTestRepoA, olderA.ID, newerBranch, newerHead); err != nil || !newer {
		t.Errorf("hasNewerSegmentWithBranchHead same project: newer=%v err=%v, want true nil", newer, err)
	}
	if newer, err := st.hasNewerSegmentWithBranchHead(db, storeTestRepoA, newerA.ID, newerBranch, newerHead); err != nil || newer {
		t.Errorf("hasNewerSegmentWithBranchHead latest: newer=%v err=%v, want false nil", newer, err)
	}
	if newer, err := st.hasNewerSegmentWithBranchHead(db, storeTestRepoA, olderA.ID, newerBranch, "other-head"); err != nil || newer {
		t.Errorf("hasNewerSegmentWithBranchHead head mismatch: newer=%v err=%v, want false nil", newer, err)
	}
	if newer, err := st.hasNewerSegmentWithBranchHead(db, storeTestRepoA, olderA.ID, "other-branch", newerHead); err != nil || newer {
		t.Errorf("hasNewerSegmentWithBranchHead branch mismatch: newer=%v err=%v, want false nil", newer, err)
	}
	if newer, err := st.hasNewerSegmentWithBranchHead(db, storeTestRepoB, otherProject.ID, newerBranch, newerHead); err != nil || newer {
		t.Errorf("hasNewerSegmentWithBranchHead repo B: newer=%v err=%v, want false nil", newer, err)
	}
	if _, err := st.hasNewerSegmentWithBranchHead(db, "", 1, newerBranch, newerHead); err == nil {
		t.Error("hasNewerSegmentWithBranchHead empty repo succeeded, want an error")
	}
}

func storeRunsTestInt64String(v int64) string {
	return strconv.FormatInt(v, 10)
}

// TestStoreChecksActiveSegmentClaimsCheckPR checks the shared check PR claim helper across projects and filters.
func TestStoreChecksActiveSegmentClaimsCheckPR(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	prA := storeRunsTestIntPtr(101)
	claimA := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/pr/101", "checking", prA)
	claimA.Head = "head-101"
	if err := st.updateSegment(db, claimA); err != nil {
		t.Fatalf("setting claimA head: %v", err)
	}
	claimB := storeRunsTestInsertSegment(t, db, st, storeTestRepoB, "main", "train/pr/101", "checking", prA)
	branchSegment := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/branch/2", "checking", nil)
	branchSegment.Head = "head-2"
	if err := st.updateSegment(db, branchSegment); err != nil {
		t.Fatalf("setting branch segment head: %v", err)
	}
	endedAt := storeTestBaseTime.Add(time.Hour)
	endedSegment := storeTestSegmentRow(storeTestRepoA, "main", "train/pr/102")
	endedSegment.State = "checking"
	endedSegment.CheckPR = storeRunsTestIntPtr(102)
	endedSegment.Ended = &endedAt
	if err := st.insertSegment(db, &endedSegment); err != nil {
		t.Fatalf("inserting ended checking segment: %v", err)
	}
	storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/pr/103", "accepted", storeRunsTestIntPtr(103))

	hasClaim := func(label string, stArg *store, dbArg *gorm.DB, repo, target string, number int, branch, head string, exclude int64, want bool) {
		t.Helper()
		got, err := activeSegmentClaimsCheckPR(stArg, dbArg, repo, target, number, branch, head, exclude)
		if err != nil {
			t.Fatalf("%s: activeSegmentClaimsCheckPR error = %v", label, err)
		}
		if got != want {
			t.Errorf("%s: activeSegmentClaimsCheckPR = %v, want %v", label, got, want)
		}
	}
	hasClaim("repo A number", st, db, storeTestRepoA, "main", 101, "", "", 0, true)
	hasClaim("repo A nil db uses store", st, nil, storeTestRepoA, "main", 101, "", "", 0, true)
	hasClaim("repo B number", st, db, storeTestRepoB, "main", 101, "", "", 0, true)
	hasClaim("repo C number", st, db, "project:3", "main", 101, "", "", 0, false)
	hasClaim("target filter excludes", st, db, storeTestRepoA, "integ", 101, "", "", 0, false)
	hasClaim("empty target matches all", st, db, storeTestRepoA, "", 101, "", "", 0, true)
	hasClaim("missing target", st, db, storeTestRepoA, "missing", 101, "", "", 0, false)
	hasClaim("exclude claim", st, db, storeTestRepoA, "main", 101, "", "", claimA.ID, false)
	hasClaim("exclude other", st, db, storeTestRepoA, "main", 101, "", "", claimB.ID, true)
	hasClaim("branch and head claim", st, db, storeTestRepoA, "main", 202, "train/branch/2", "head-2", 0, true)
	hasClaim("branch head mismatch", st, db, storeTestRepoA, "main", 202, "train/branch/2", "other-head", 0, false)
	hasClaim("branch without head ignored", st, db, storeTestRepoA, "main", 202, "train/branch/2", "", 0, false)
	hasClaim("check pr still matches with branch", st, db, storeTestRepoA, "main", 101, "train/other", "other-head", 0, true)
	hasClaim("ended segment ignored", st, db, storeTestRepoA, "main", 102, "", "", 0, false)
	hasClaim("accepted state ignored", st, db, storeTestRepoA, "main", 103, "", "", 0, false)
	hasClaim("branch and head claim on numbered segment", st, db, storeTestRepoA, "main", 202, "train/pr/101", "head-101", 0, true)
	hasClaim("number with excluded segment", st, db, storeTestRepoA, "main", 101, "train/pr/101", "head-101", claimA.ID, false)

	if got, err := activeSegmentClaimsCheckPR(nil, db, storeTestRepoA, "main", 101, "", "", 0); err == nil || got {
		t.Errorf("activeSegmentClaimsCheckPR nil store = %v err=%v, want error", got, err)
	}
	if got, err := activeSegmentClaimsCheckPR(newStore(nil), nil, storeTestRepoA, "main", 101, "", "", 0); err == nil || got {
		t.Errorf("activeSegmentClaimsCheckPR nil database = %v err=%v, want error", got, err)
	}
	if got, err := activeSegmentClaimsCheckPR(st, db, "", "main", 101, "", "", 0); err == nil || got {
		t.Errorf("activeSegmentClaimsCheckPR empty repo = %v err=%v, want error", got, err)
	}
}

// TestStoreChecksCascadeProjectScoped checks segment and run cascade deletes stay within one project.
func TestStoreChecksCascadeProjectScoped(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	segA := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/cascade/checks-a", "checking", nil)
	segB := storeRunsTestInsertSegment(t, db, st, storeTestRepoB, "main", "train/cascade/checks-b", "checking", nil)

	runA := storeRunsTestInsertRun(t, db, st, runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 920, RunAttempt: 1})
	runB := storeRunsTestInsertRun(t, db, st, runRow{Repo: storeTestRepoB, SegmentID: segB.ID, GitHubRunID: 920, RunAttempt: 1})
	storeChecksTestInsertCheckRun(t, db, st, checkRunRow{
		Repo: storeTestRepoA, RunID: &runA.ID, SegmentID: segA.ID, CheckRunID: 701, Name: "unit-a",
	})
	storeChecksTestInsertCheckRun(t, db, st, checkRunRow{
		Repo: storeTestRepoB, RunID: &runB.ID, SegmentID: segB.ID, CheckRunID: 701, Name: "unit-b",
	})
	storeChecksTestInsertFailure(t, db, st, storeTestRepoA, segA.ID, failureRow{
		RunID: &runA.ID, Source: "check_run", CheckName: "unit",
	}, `[]`, 0)
	storeChecksTestInsertFailure(t, db, st, storeTestRepoA, segA.ID, failureRow{
		Source: "status", CheckName: "external",
	}, `[]`, 0)
	storeChecksTestInsertFailure(t, db, st, storeTestRepoB, segB.ID, failureRow{
		RunID: &runB.ID, Source: "check_run", CheckName: "unit",
	}, `[]`, 0)
	storeChecksTestInsertFailure(t, db, st, storeTestRepoB, segB.ID, failureRow{
		Source: "status", CheckName: "external",
	}, `[]`, 0)

	if err := db.Table("train_segments").Where("repo = ? AND id = ?", storeTestRepoA, segA.ID).Delete(&segmentRow{}).Error; err != nil {
		t.Fatalf("deleting segment A: %v", err)
	}
	if runs, err := st.runsForSegment(db, storeTestRepoA, segA.ID); err != nil || len(runs) != 0 {
		t.Errorf("runs for deleted segment A = %+v err=%v, want none", runs, err)
	}
	if checks, err := st.checkRunsForRun(db, storeTestRepoA, runA.ID); err != nil || len(checks) != 0 {
		t.Errorf("check runs for deleted run A = %+v err=%v, want none", checks, err)
	}
	if failures, err := st.failuresForSegment(db, storeTestRepoA, segA.ID); err != nil || len(failures) != 0 {
		t.Errorf("failures for deleted segment A = %+v err=%v, want none", failures, err)
	}
	if runs, err := st.runsForSegment(db, storeTestRepoB, segB.ID); err != nil || len(runs) != 1 {
		t.Errorf("runs for segment B = %+v err=%v, want one", runs, err)
	}
	if checks, err := st.checkRunsForRun(db, storeTestRepoB, runB.ID); err != nil || len(checks) != 1 {
		t.Errorf("check runs for run B = %+v err=%v, want one", checks, err)
	}
	if failures, err := st.failuresForSegment(db, storeTestRepoB, segB.ID); err != nil || len(failures) != 2 {
		t.Errorf("failures for segment B = %+v err=%v, want two", failures, err)
	}

	if err := db.Table("train_runs").Where("repo = ? AND id = ?", storeTestRepoB, runB.ID).Delete(&runRow{}).Error; err != nil {
		t.Fatalf("deleting run B: %v", err)
	}
	if checks, err := st.checkRunsForRun(db, storeTestRepoB, runB.ID); err != nil || len(checks) != 0 {
		t.Errorf("check runs after run B delete = %+v err=%v, want none", checks, err)
	}
	failuresB, err := st.failuresForSegment(db, storeTestRepoB, segB.ID)
	if err != nil || len(failuresB) != 1 || failuresB[0].RunID != nil {
		t.Errorf("failures for segment B after run delete = %+v err=%v, want one unlinked failure", failuresB, err)
	}
}

// TestStoreChecksEmptyRepoRejected checks that every checks store entry rejects an empty project key.
func TestStoreChecksEmptyRepoRejected(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	if err := st.updateRun(db, runRow{Repo: "", ID: 1}); err == nil {
		t.Error("updateRun empty repo succeeded, want an error")
	}
	if _, ok, err := st.runByGitHubAttempt(db, "", 1, 1); err == nil || ok {
		t.Errorf("runByGitHubAttempt empty repo: ok=%v err=%v, want error", ok, err)
	}
	if _, ok, err := st.runByID(db, "", 1); err == nil || ok {
		t.Errorf("runByID empty repo: ok=%v err=%v, want error", ok, err)
	}
	if _, err := st.segmentHadCheckRequest(db, segmentRow{Repo: ""}); err == nil {
		t.Error("segmentHadCheckRequest empty repo succeeded, want an error")
	}
	if _, err := st.pendingCancelRunActionsForSegment(db, "", "main", 1); err == nil {
		t.Error("pendingCancelRunActionsForSegment empty repo succeeded, want an error")
	}
	if _, err := st.hasNewerSegmentWithBranchHead(db, "", 1, "branch", "head"); err == nil {
		t.Error("hasNewerSegmentWithBranchHead empty repo succeeded, want an error")
	}
	if _, err := st.finishRun(db, "", 1, storeTestBaseTime, "failed", "failure"); err == nil {
		t.Error("finishRun empty repo succeeded, want an error")
	}
	if _, ok, err := st.checkRunByRunAndID(db, "", 1, 1); err == nil || ok {
		t.Errorf("checkRunByRunAndID empty repo: ok=%v err=%v, want error", ok, err)
	}
	if _, ok, err := st.checkRunByID(db, "", 1); err == nil || ok {
		t.Errorf("checkRunByID empty repo: ok=%v err=%v, want error", ok, err)
	}
	if _, _, err := st.upsertCheckRun(db, &checkRunRow{CheckRunID: 1}); err == nil {
		t.Error("upsertCheckRun empty repo succeeded, want an error")
	}
	if err := st.insertCheckRun(db, &checkRunRow{SegmentID: 1, CheckRunID: 1}); err == nil {
		t.Error("insertCheckRun empty repo succeeded, want an error")
	}
	if err := st.updateCheckRun(db, checkRunRow{ID: 1}); err == nil {
		t.Error("updateCheckRun empty repo succeeded, want an error")
	}
	if err := st.completeCheckRun(db, "", 1, "completed", "success", nil, nil); err == nil {
		t.Error("completeCheckRun empty repo succeeded, want an error")
	}
	if _, err := st.checkRunsForRun(db, "", 1); err == nil {
		t.Error("checkRunsForRun empty repo succeeded, want an error")
	}
	if err := st.deleteFailuresForSegment(db, "", 1); err == nil {
		t.Error("deleteFailuresForSegment empty repo succeeded, want an error")
	}
	if err := st.insertFailure(db, "", 1, failureRow{}, "[]", 0); err == nil {
		t.Error("insertFailure empty repo succeeded, want an error")
	}
	if _, err := st.failuresForSegment(db, "", 1); err == nil {
		t.Error("failuresForSegment empty repo succeeded, want an error")
	}
	if err := st.updateSegmentCheckPR(db, "", 1, 1); err == nil {
		t.Error("updateSegmentCheckPR empty repo succeeded, want an error")
	}
	if _, err := activeSegmentClaimsCheckPR(st, db, "", "main", 1, "", "", 0); err == nil {
		t.Error("activeSegmentClaimsCheckPR empty repo succeeded, want an error")
	}
}
