package train

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"gorm.io/gorm"
)

func storeTestSeedActionSegment(t *testing.T, db *gorm.DB, st *store, repo, target, branch, head, state string, ended *time.Time) segmentRow {
	t.Helper()
	seg := storeTestSegmentRow(repo, target, branch)
	seg.Head = head
	seg.State = state
	seg.Ended = ended
	if err := st.insertSegment(db, &seg); err != nil {
		t.Fatalf("inserting segment %s/%s %s: %v", repo, target, branch, err)
	}
	return seg
}

func storeTestInsertActionIntent(t *testing.T, db *gorm.DB, st *store, repo, target, kind string, intent actionIntent, status actionOutcome, created time.Time) int64 {
	t.Helper()
	raw, err := json.Marshal(intent)
	if err != nil {
		t.Fatalf("encoding action intent: %v", err)
	}
	id, err := st.insertAction(db, actionRow{
		Repo:    repo,
		Target:  target,
		Kind:    kind,
		Intent:  string(raw),
		Status:  string(status),
		Created: created,
	})
	if err != nil {
		t.Fatalf("inserting %s action: %v", kind, err)
	}
	return id
}

func storeTestActionByID(t *testing.T, db *gorm.DB, id int64) actionRow {
	t.Helper()
	var row actionRow
	if err := db.Table("train_actions").Where("id = ?", id).Take(&row).Error; err != nil {
		t.Fatalf("loading action %d: %v", id, err)
	}
	return row
}

// TestStoreActionsListAndPending checks project-scoped land action listing and matching pending intents.
func TestStoreActionsListAndPending(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "isolated")

	segA := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/actions/a", "head-a", "passed", nil)
	segInteg := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "integ", "train/actions/integ", "h-integ", "passed", nil)
	segB := storeTestSeedActionSegment(t, db, st, storeTestRepoB, "isolated", "train/actions/b", "h-b", "passed", nil)

	a1 := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Branch: segA.Branch, Head: segA.Head, SHA: segA.Head,
	}, actionPending, storeTestBaseTime)
	aDone := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Head: segA.Head,
	}, actionDone, storeTestBaseTime.Add(time.Second))
	cancelID := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindCancelRun, actionIntent{
		Kind: actionKindCancelRun, Target: "main", SegmentID: segA.ID, RunID: 44,
	}, actionPending, storeTestBaseTime.Add(2*time.Second))
	malformedID, err := st.insertAction(db, actionRow{
		Repo: storeTestRepoA, Target: "main", Kind: actionKindLand, Intent: "{bad",
		Status: string(actionPending), Created: storeTestBaseTime.Add(3 * time.Second),
	})
	if err != nil {
		t.Fatalf("inserting malformed land action: %v", err)
	}
	legacyID := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", Head: "legacy-head",
	}, actionPending, storeTestBaseTime.Add(4*time.Second))
	wrongHeadID := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Head: "other-head",
	}, actionPending, storeTestBaseTime.Add(5*time.Second))
	bMainID := storeTestInsertActionIntent(t, db, st, storeTestRepoB, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Head: segA.Head,
	}, actionPending, storeTestBaseTime.Add(6*time.Second))

	integDone := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "integ", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "integ", SegmentID: segInteg.ID, Head: segInteg.Head,
	}, actionDone, storeTestBaseTime.Add(7*time.Second))
	integMalformed, err := st.insertAction(db, actionRow{
		Repo: storeTestRepoA, Target: "integ", Kind: actionKindLand, Intent: " ",
		Status: string(actionPending), Created: storeTestBaseTime.Add(8 * time.Second),
	})
	if err != nil {
		t.Fatalf("inserting malformed integ action: %v", err)
	}
	integWrong := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "integ", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "integ", SegmentID: segInteg.ID, Head: "nope",
	}, actionPending, storeTestBaseTime.Add(9*time.Second))
	integMatch := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "integ", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "integ", SegmentID: segInteg.ID, Head: segInteg.Head,
	}, actionPending, storeTestBaseTime.Add(10*time.Second))
	integSHA := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "integ", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "integ", SegmentID: segInteg.ID, Head: "ignored-head", SHA: "h-sha",
	}, actionPending, storeTestBaseTime.Add(11*time.Second))
	integLegacy := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "integ", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "integ", Head: "legacy-integ",
	}, actionPending, storeTestBaseTime.Add(12*time.Second))
	_ = integLegacy

	rows, err := listLandActions(st, db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("listLandActions A main: %v", err)
	}
	var gotMain []int64
	for _, row := range rows {
		if row.Repo != storeTestRepoA || row.Target != "main" || row.Kind != actionKindLand {
			t.Errorf("listLandActions A main returned foreign row: %+v", row)
		}
		gotMain = append(gotMain, row.ID)
	}
	wantMain := []int64{a1, aDone, malformedID, legacyID, wrongHeadID}
	if !reflect.DeepEqual(gotMain, wantMain) {
		t.Errorf("listLandActions A main ids = %v, want %v", gotMain, wantMain)
	}

	rowsB, err := listLandActions(st, db, storeTestRepoB, "main")
	if err != nil {
		t.Fatalf("listLandActions B main: %v", err)
	}
	if len(rowsB) != 1 || rowsB[0].ID != bMainID || rowsB[0].Repo != storeTestRepoB {
		t.Errorf("listLandActions B main = %+v, want only id %d", rowsB, bMainID)
	}
	if missingRows, missingErr := listLandActions(st, db, storeTestRepoA, "missing"); missingErr != nil || len(missingRows) != 0 {
		t.Errorf("listLandActions missing target = %#v err=%v, want empty", missingRows, missingErr)
	}
	if fallbackRows, fallbackErr := listLandActions(st, nil, storeTestRepoA, "main"); fallbackErr != nil || len(fallbackRows) != len(wantMain) {
		t.Errorf("listLandActions with nil db fallback = %d rows err=%v, want %d", len(fallbackRows), fallbackErr, len(wantMain))
	}
	if _, err = listLandActions(nil, db, storeTestRepoA, "main"); err == nil {
		t.Error("listLandActions with nil store succeeded, want an error")
	}
	if _, err = listLandActions(st, db, "", "main"); err == nil {
		t.Error("listLandActions with empty repo succeeded, want an error")
	}

	found, err := findPendingLandAction(st, db, storeTestRepoA, "main", segA.ID, segA.Head)
	if err != nil {
		t.Fatalf("findPendingLandAction A main: %v", err)
	}
	if found == nil || found.ID != a1 {
		t.Errorf("findPendingLandAction A main = %+v, want id %d", found, a1)
	}
	found, err = findPendingLandAction(st, db, storeTestRepoA, "integ", segInteg.ID, segInteg.Head)
	if err != nil {
		t.Fatalf("findPendingLandAction A integ: %v", err)
	}
	if found == nil || found.ID != integMatch {
		t.Errorf("findPendingLandAction A integ = %+v, want id %d (skipping done, malformed, wrong head)", found, integMatch)
	}
	found, err = findPendingLandAction(st, db, storeTestRepoA, "integ", segInteg.ID, "h-sha")
	if err != nil {
		t.Fatalf("findPendingLandAction A integ sha: %v", err)
	}
	if found == nil || found.ID != integSHA {
		t.Errorf("findPendingLandAction A integ sha = %+v, want id %d", found, integSHA)
	}
	found, err = findPendingLandAction(st, db, storeTestRepoA, "integ", segInteg.ID, "legacy-integ")
	if err != nil {
		t.Fatalf("findPendingLandAction A integ legacy: %v", err)
	}
	if found == nil || found.ID != integLegacy {
		t.Errorf("findPendingLandAction A integ legacy = %+v, want id %d", found, integLegacy)
	}
	found, err = findPendingLandAction(st, db, storeTestRepoA, "integ", segInteg.ID, "unknown")
	if err != nil {
		t.Fatalf("findPendingLandAction A integ unknown: %v", err)
	}
	if found != nil {
		t.Errorf("findPendingLandAction A integ unknown = %+v, want nil", found)
	}
	if cancel := storeTestActionByID(t, db, cancelID); cancel.Status != string(actionPending) {
		t.Errorf("cancel action status = %q, want pending", cancel.Status)
	}
	if wrong := storeTestActionByID(t, db, wrongHeadID); wrong.Status != string(actionPending) {
		t.Errorf("wrong-head action status = %q, want pending", wrong.Status)
	}
	if malformed := storeTestActionByID(t, db, malformedID); malformed.Status != string(actionPending) {
		t.Errorf("malformed action status = %q, want pending", malformed.Status)
	}
	if done := storeTestActionByID(t, db, integDone); done.Status != string(actionDone) {
		t.Errorf("done action status = %q, want done", done.Status)
	}
	if malformed := storeTestActionByID(t, db, integMalformed); malformed.Status != string(actionPending) {
		t.Errorf("integ malformed action status = %q, want pending", malformed.Status)
	}
	if wrong := storeTestActionByID(t, db, integWrong); wrong.Status != string(actionPending) {
		t.Errorf("integ wrong action status = %q, want pending", wrong.Status)
	}

	bIsolated := storeTestInsertActionIntent(t, db, st, storeTestRepoB, "isolated", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "isolated", SegmentID: segB.ID, Head: segB.Head,
	}, actionPending, storeTestBaseTime.Add(13*time.Second))
	found, err = findPendingLandAction(st, db, storeTestRepoA, "isolated", segB.ID, segB.Head)
	if err != nil {
		t.Fatalf("findPendingLandAction A isolated: %v", err)
	}
	if found != nil {
		t.Errorf("findPendingLandAction A isolated = %+v, want nil (project B row invisible)", found)
	}
	found, err = findPendingLandAction(st, db, storeTestRepoB, "isolated", segB.ID, segB.Head)
	if err != nil {
		t.Fatalf("findPendingLandAction B isolated: %v", err)
	}
	if found == nil || found.ID != bIsolated || found.Repo != storeTestRepoB {
		t.Errorf("findPendingLandAction B isolated = %+v, want id %d", found, bIsolated)
	}
}

// TestStoreActionsFindUnknownLandingSegment checks the unknown landing segment lookup stays project scoped.
func TestStoreActionsFindUnknownLandingSegment(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	for _, target := range []string{"main", "notpassed", "noaction", "closed", "isolated"} {
		storeTestSeedTarget(t, db, st, storeTestRepoA, target)
	}
	storeTestSeedTarget(t, db, st, storeTestRepoB, "isolated")
	ended := storeTestBaseTime.Add(time.Hour)

	s1 := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/unknown/main", "head-main", "passed", nil)
	action1 := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: s1.ID, Head: s1.Head,
	}, actionPending, storeTestBaseTime)

	notPassed := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "notpassed", "train/unknown/notpassed", "head-np", "accepted", nil)
	storeTestInsertActionIntent(t, db, st, storeTestRepoA, "notpassed", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "notpassed", SegmentID: notPassed.ID, Head: notPassed.Head,
	}, actionPending, storeTestBaseTime.Add(time.Second))

	storeTestSeedActionSegment(t, db, st, storeTestRepoA, "closed", "train/unknown/closed", "head-closed", "passed", &ended)

	segB := storeTestSeedActionSegment(t, db, st, storeTestRepoB, "isolated", "train/unknown/b", "head-b", "passed", nil)
	storeTestInsertActionIntent(t, db, st, storeTestRepoA, "isolated", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "isolated", SegmentID: segB.ID, Head: segB.Head,
	}, actionPending, storeTestBaseTime.Add(2*time.Second))

	seg, row, err := findUnknownLandingSegment(st, db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("findUnknownLandingSegment A main: %v", err)
	}
	if seg == nil || row == nil || seg.ID != s1.ID || row.ID != action1 {
		t.Errorf("findUnknownLandingSegment A main = %+v / %+v, want segment %d action %d", seg, row, s1.ID, action1)
	}
	if gotSeg, gotRow, gotErr := findUnknownLandingSegment(st, db, storeTestRepoA, "notpassed"); gotErr != nil || gotSeg != nil || gotRow != nil {
		t.Errorf("findUnknownLandingSegment notpassed = %+v/%+v err=%v, want nil", gotSeg, gotRow, gotErr)
	}
	if gotSeg, gotRow, gotErr := findUnknownLandingSegment(st, db, storeTestRepoA, "noaction"); gotErr != nil || gotSeg != nil || gotRow != nil {
		t.Errorf("findUnknownLandingSegment noaction = %+v/%+v err=%v, want nil", gotSeg, gotRow, gotErr)
	}
	if gotSeg, gotRow, gotErr := findUnknownLandingSegment(st, db, storeTestRepoA, "closed"); gotErr != nil || gotSeg != nil || gotRow != nil {
		t.Errorf("findUnknownLandingSegment closed = %+v/%+v err=%v, want nil", gotSeg, gotRow, gotErr)
	}
	if gotSeg, gotRow, gotErr := findUnknownLandingSegment(st, db, storeTestRepoA, "isolated"); gotErr != nil || gotSeg != nil || gotRow != nil {
		t.Errorf("findUnknownLandingSegment A isolated = %+v/%+v err=%v, want nil", gotSeg, gotRow, gotErr)
	}
	seg, row, err = findUnknownLandingSegment(st, db, storeTestRepoB, "isolated")
	if err != nil {
		t.Fatalf("findUnknownLandingSegment B isolated: %v", err)
	}
	if seg != nil || row != nil {
		t.Errorf("findUnknownLandingSegment B isolated = %+v/%+v, want nil before B action exists", seg, row)
	}
	actionB := storeTestInsertActionIntent(t, db, st, storeTestRepoB, "isolated", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "isolated", SegmentID: segB.ID, Head: segB.Head,
	}, actionPending, storeTestBaseTime.Add(3*time.Second))
	seg, row, err = findUnknownLandingSegment(st, db, storeTestRepoB, "isolated")
	if err != nil {
		t.Fatalf("findUnknownLandingSegment B isolated after insert: %v", err)
	}
	if seg == nil || row == nil || seg.ID != segB.ID || row.ID != actionB || row.Repo != storeTestRepoB {
		t.Errorf("findUnknownLandingSegment B isolated = %+v/%+v, want segment %d action %d", seg, row, segB.ID, actionB)
	}
	if gotSeg, gotRow, gotErr := findUnknownLandingSegment(st, db, storeTestRepoB, "main"); gotErr != nil || gotSeg != nil || gotRow != nil {
		t.Errorf("findUnknownLandingSegment B main = %+v/%+v err=%v, want nil", gotSeg, gotRow, gotErr)
	}

	if _, _, err = findUnknownLandingSegment(nil, db, storeTestRepoA, "main"); err == nil {
		t.Error("findUnknownLandingSegment with nil store succeeded, want an error")
	}
	if _, _, err = findUnknownLandingSegment(st, nil, storeTestRepoA, "main"); err != nil {
		t.Errorf("findUnknownLandingSegment with nil db fallback: %v", err)
	}
	if _, _, err = findUnknownLandingSegment(st, db, "", "main"); err == nil {
		t.Error("findUnknownLandingSegment with empty repo succeeded, want an error")
	}
}

// TestStoreActionsFinishPendingLandIntents checks voiding ends only matching pending land intents in the same project.
func TestStoreActionsFinishPendingLandIntents(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	ended := storeTestBaseTime.Add(time.Hour)

	segMain := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/finish/main", "head-main", "voided", &ended)
	match := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segMain.ID, Head: segMain.Head,
	}, actionPending, storeTestBaseTime)
	wrongHead := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segMain.ID, Head: "other-head",
	}, actionPending, storeTestBaseTime.Add(time.Second))
	otherSegment := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segMain.ID + 1000, Head: segMain.Head,
	}, actionPending, storeTestBaseTime.Add(2*time.Second))
	cancel := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindCancelRun, actionIntent{
		Kind: actionKindCancelRun, Target: "main", SegmentID: segMain.ID, RunID: 55,
	}, actionPending, storeTestBaseTime.Add(3*time.Second))
	done := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segMain.ID, Head: segMain.Head,
	}, actionDone, storeTestBaseTime.Add(4*time.Second))
	malformed, err := st.insertAction(db, actionRow{
		Repo: storeTestRepoA, Target: "main", Kind: actionKindLand, Intent: "{bad",
		Status: string(actionPending), Created: storeTestBaseTime.Add(5 * time.Second),
	})
	if err != nil {
		t.Fatalf("inserting malformed action: %v", err)
	}
	repoB := storeTestInsertActionIntent(t, db, st, storeTestRepoB, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segMain.ID, Head: segMain.Head,
	}, actionPending, storeTestBaseTime.Add(6*time.Second))

	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, storeTestRepoA, segMain)
	}); err != nil {
		t.Fatalf("finishPendingLandIntentsForSegmentTx: %v", err)
	}
	got := storeTestActionByID(t, db, match)
	if got.Status != string(actionFailed) {
		t.Errorf("matching land action status = %q, want failed", got.Status)
	}
	if got.Finished == nil || !got.Finished.Equal(ended) || got.Finished.Location() != time.UTC {
		t.Errorf("matching land action finished = %v, want %v in UTC", got.Finished, ended)
	}
	result := storedActionResult(got.Result)
	if result.Error != "segment ended before landing completed" || result.ErrorKind != "segment-ended" {
		t.Errorf("matching land action result = %+v, want segment-ended failure", result)
	}
	for name, id := range map[string]int64{
		"wrong head":    wrongHead,
		"other segment": otherSegment,
		"cancel":        cancel,
	} {
		row := storeTestActionByID(t, db, id)
		if row.Status != string(actionPending) || row.Finished != nil || row.Result != "" {
			t.Errorf("%s action changed by finish: %+v", name, row)
		}
	}
	if row := storeTestActionByID(t, db, done); row.Status != string(actionDone) || row.Finished != nil {
		t.Errorf("done action changed by finish: %+v", row)
	}
	if row := storeTestActionByID(t, db, malformed); row.Status != string(actionPending) || row.Finished != nil {
		t.Errorf("malformed action changed by finish: %+v", row)
	}
	if row := storeTestActionByID(t, db, repoB); row.Status != string(actionPending) || row.Finished != nil || row.Result != "" {
		t.Errorf("project B action changed by project A finish: %+v", row)
	}

	if err := finishPendingLandIntentsForSegmentTx(st, nil, storeTestRepoA, segMain); err == nil {
		t.Error("finishPendingLandIntentsForSegmentTx with nil tx succeeded, want an error")
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(nil, tx, storeTestRepoA, segMain)
	}); err == nil {
		t.Error("finishPendingLandIntentsForSegmentTx with nil store succeeded, want an error")
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, "", segMain)
	}); err == nil {
		t.Error("finishPendingLandIntentsForSegmentTx with empty repo succeeded, want an error")
	}

	segB := storeTestSeedActionSegment(t, db, st, storeTestRepoB, "main", "train/finish/b", "head-b", "voided", &ended)
	actionB := storeTestInsertActionIntent(t, db, st, storeTestRepoB, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segB.ID, Head: segB.Head,
	}, actionPending, storeTestBaseTime.Add(7*time.Second))
	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, storeTestRepoA, segB)
	}); err == nil {
		t.Error("finishPendingLandIntentsForSegmentTx with mismatched segment repo succeeded, want an error")
	}
	if row := storeTestActionByID(t, db, actionB); row.Status != string(actionPending) || row.Finished != nil {
		t.Errorf("project B action changed by mismatched repo call: %+v", row)
	}

	segNoEnd := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "integ", "train/finish/integ", "head-noend", "passed", nil)
	actionNoEnd := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "integ", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "integ", SegmentID: segNoEnd.ID, Head: segNoEnd.Head,
	}, actionPending, storeTestBaseTime.Add(8*time.Second))
	before := time.Now().UTC().Add(-time.Second)
	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, storeTestRepoA, segNoEnd)
	}); err != nil {
		t.Fatalf("finishPendingLandIntentsForSegmentTx without ended time: %v", err)
	}
	after := time.Now().UTC().Add(time.Second)
	rowNoEnd := storeTestActionByID(t, db, actionNoEnd)
	if rowNoEnd.Status != string(actionFailed) || rowNoEnd.Finished == nil {
		t.Fatalf("matching action without ended time = %+v, want failed with finished time", rowNoEnd)
	}
	if rowNoEnd.Finished.Location() != time.UTC || rowNoEnd.Finished.Before(before) || rowNoEnd.Finished.After(after) {
		t.Errorf("finished = %v, want UTC time in [%v, %v]", rowNoEnd.Finished, before, after)
	}
}

// TestStoreActionsLatestSegmentDemand checks latest demand parsing and project scoping.
func TestStoreActionsLatestSegmentDemand(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	s1 := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/demand/a", "h1", "passed", nil)
	s2 := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/demand/b", "h2", "passed", nil)
	s3 := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/demand/c", "h3", "passed", nil)
	s4 := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/demand/d", "h4", "passed", nil)
	sB := storeTestSeedActionSegment(t, db, st, storeTestRepoB, "main", "train/demand/b-repo", "hb", "passed", nil)

	runs := []runRow{
		{Repo: storeTestRepoA, SegmentID: s1.ID, GitHubRunID: 100, RunAttempt: 1, DemandJSON: `{"hosted":1}`},
		{Repo: storeTestRepoA, SegmentID: s1.ID, GitHubRunID: 100, RunAttempt: 2, DemandJSON: `{"hosted":2,"self-hosted":1}`},
		{Repo: storeTestRepoA, SegmentID: s2.ID, GitHubRunID: 200, RunAttempt: 1, DemandJSON: `{"hosted":3}`},
		{Repo: storeTestRepoA, SegmentID: s2.ID, GitHubRunID: 200, RunAttempt: 2, DemandJSON: `{}`},
		{Repo: storeTestRepoA, SegmentID: s2.ID, GitHubRunID: 200, RunAttempt: 3, DemandJSON: `null`},
		{Repo: storeTestRepoA, SegmentID: s2.ID, GitHubRunID: 200, RunAttempt: 4, DemandJSON: `not-json`},
		{Repo: storeTestRepoA, SegmentID: s2.ID, GitHubRunID: 200, RunAttempt: 5, DemandJSON: `{"hosted":0,"":2}`},
		{Repo: storeTestRepoA, SegmentID: s4.ID, GitHubRunID: 400, RunAttempt: 1, DemandJSON: `  {"hosted":4}  `},
		{Repo: storeTestRepoB, SegmentID: sB.ID, GitHubRunID: 900, RunAttempt: 1, DemandJSON: `{"hosted":9}`},
	}
	for i := range runs {
		if err := st.insertRun(db, &runs[i]); err != nil {
			t.Fatalf("inserting run %d: %v", i, err)
		}
	}

	if got := latestSegmentDemand(st, db, storeTestRepoA, s1.ID); !reflect.DeepEqual(got, map[string]int{"hosted": 2, "self-hosted": 1}) {
		t.Errorf("latestSegmentDemand s1 = %v, want hosted 2 and self-hosted 1", got)
	}
	if got := latestSegmentDemand(st, db, storeTestRepoA, s2.ID); !reflect.DeepEqual(got, map[string]int{"hosted": 3}) {
		t.Errorf("latestSegmentDemand s2 = %v, want hosted 3", got)
	}
	if got := latestSegmentDemand(st, db, storeTestRepoA, s3.ID); got != nil {
		t.Errorf("latestSegmentDemand s3 = %v, want nil", got)
	}
	if got := latestSegmentDemand(st, db, storeTestRepoA, s4.ID); !reflect.DeepEqual(got, map[string]int{"hosted": 4}) {
		t.Errorf("latestSegmentDemand s4 = %v, want hosted 4", got)
	}
	if got := latestSegmentDemand(st, db, storeTestRepoB, sB.ID); !reflect.DeepEqual(got, map[string]int{"hosted": 9}) {
		t.Errorf("latestSegmentDemand repo B = %v, want hosted 9", got)
	}
	if got := latestSegmentDemand(st, db, storeTestRepoA, sB.ID); got != nil {
		t.Errorf("latestSegmentDemand cross-project segment = %v, want nil", got)
	}
	if got := latestSegmentDemand(st, db, storeTestRepoB, s1.ID); got != nil {
		t.Errorf("latestSegmentDemand cross-project repo = %v, want nil", got)
	}
	if got := latestSegmentDemand(st, nil, storeTestRepoA, s1.ID); !reflect.DeepEqual(got, map[string]int{"hosted": 2, "self-hosted": 1}) {
		t.Errorf("latestSegmentDemand nil db fallback = %v, want hosted 2 and self-hosted 1", got)
	}
	if got := latestSegmentDemand(nil, db, storeTestRepoA, s1.ID); got != nil {
		t.Errorf("latestSegmentDemand nil store = %v, want nil", got)
	}
	if got := latestSegmentDemand(st, db, "", s1.ID); got != nil {
		t.Errorf("latestSegmentDemand empty repo = %v, want nil", got)
	}
	if got := latestSegmentDemand(st, db, storeTestRepoA, 99999); got != nil {
		t.Errorf("latestSegmentDemand missing segment = %v, want nil", got)
	}
}
