package train

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

// TestStoreIsolationPendingActions checks that pending action counts, claims
// and land-intent completion are scoped to one project repo.
func TestStoreIsolationPendingActions(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	segA := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/isolation/pending-a", "head-a", "passed", nil)
	segB := storeTestSeedActionSegment(t, db, st, storeTestRepoB, "main", "train/isolation/pending-b", "head-b", "passed", nil)
	segInteg := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "integ", "train/isolation/pending-integ", "head-integ", "passed", nil)

	aMatch := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Head: segA.Head,
	}, actionPending, storeTestBaseTime)
	aWrongHead := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Head: "other-head",
	}, actionPending, storeTestBaseTime.Add(time.Second))
	aDone := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Head: segA.Head,
	}, actionDone, storeTestBaseTime.Add(2*time.Second))
	aCancel := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindCancelRun, actionIntent{
		Kind: actionKindCancelRun, Target: "main", SegmentID: segA.ID, RunID: 44,
	}, actionPending, storeTestBaseTime.Add(3*time.Second))
	bLand := storeTestInsertActionIntent(t, db, st, storeTestRepoB, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Head: segA.Head,
	}, actionPending, storeTestBaseTime.Add(4*time.Second))
	bCancel := storeTestInsertActionIntent(t, db, st, storeTestRepoB, "main", actionKindCancelRun, actionIntent{
		Kind: actionKindCancelRun, Target: "main", SegmentID: segA.ID, RunID: 55,
	}, actionPending, storeTestBaseTime.Add(5*time.Second))
	_ = segB
	_ = segInteg

	pendingCount := func(repo, target string) int {
		t.Helper()
		rows, err := listLandActions(st, db, repo, target)
		if err != nil {
			t.Fatalf("listLandActions %s/%s: %v", repo, target, err)
		}
		count := 0
		for _, row := range rows {
			if row.Repo != repo || row.Target != target || row.Kind != actionKindLand {
				t.Errorf("listLandActions %s/%s returned foreign row: %+v", repo, target, row)
			}
			if row.Status == string(actionPending) {
				count++
			}
		}
		return count
	}
	if got := pendingCount(storeTestRepoA, "main"); got != 2 {
		t.Errorf("pending land actions in repo A main = %d, want 2", got)
	}
	if got := pendingCount(storeTestRepoB, "main"); got != 1 {
		t.Errorf("pending land actions in repo B main = %d, want 1", got)
	}

	foundA, err := findPendingLandAction(st, db, storeTestRepoA, "main", segA.ID, segA.Head)
	if err != nil {
		t.Fatalf("findPendingLandAction repo A: %v", err)
	}
	if foundA == nil || foundA.ID != aMatch || foundA.Repo != storeTestRepoA {
		t.Errorf("findPendingLandAction repo A = %+v, want id %d in repo A", foundA, aMatch)
	}
	foundB, err := findPendingLandAction(st, db, storeTestRepoB, "main", segA.ID, segA.Head)
	if err != nil {
		t.Fatalf("findPendingLandAction repo B: %v", err)
	}
	if foundB == nil || foundB.ID != bLand || foundB.Repo != storeTestRepoB {
		t.Errorf("findPendingLandAction repo B = %+v, want id %d in repo B", foundB, bLand)
	}

	cancelA, err := st.pendingCancelRunActionsForSegment(db, storeTestRepoA, "main", segA.ID)
	if err != nil {
		t.Fatalf("pendingCancelRunActionsForSegment repo A: %v", err)
	}
	if len(cancelA) != 1 || !cancelA[44] {
		t.Errorf("pending cancel actions repo A = %v, want only run 44", cancelA)
	}
	cancelB, err := st.pendingCancelRunActionsForSegment(db, storeTestRepoB, "main", segA.ID)
	if err != nil {
		t.Fatalf("pendingCancelRunActionsForSegment repo B: %v", err)
	}
	if len(cancelB) != 1 || !cancelB[55] {
		t.Errorf("pending cancel actions repo B = %v, want only run 55", cancelB)
	}

	ended := storeTestBaseTime.Add(time.Hour)
	segA.State = "voided"
	segA.Ended = &ended
	if err := st.updateSegment(db, segA); err != nil {
		t.Fatalf("marking segment A ended: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, storeTestRepoA, segA)
	}); err != nil {
		t.Fatalf("finishPendingLandIntentsForSegmentTx repo A: %v", err)
	}
	if row := storeTestActionByID(t, db, aMatch); row.Status != string(actionFailed) {
		t.Errorf("repo A matching land action status = %q, want failed", row.Status)
	}
	for name, id := range map[string]int64{
		"A wrong head": aWrongHead,
		"A cancel":     aCancel,
		"B land":       bLand,
		"B cancel":     bCancel,
	} {
		row := storeTestActionByID(t, db, id)
		if row.Status != string(actionPending) || row.Finished != nil {
			t.Errorf("%s action changed across project or kind: %+v", name, row)
		}
	}
	if row := storeTestActionByID(t, db, aDone); row.Status != string(actionDone) {
		t.Errorf("repo A done action status = %q, want done", row.Status)
	}
	if got := pendingCount(storeTestRepoA, "main"); got != 1 {
		t.Errorf("pending land actions in repo A main after finish = %d, want 1", got)
	}
	if got := pendingCount(storeTestRepoB, "main"); got != 1 {
		t.Errorf("pending land actions in repo B main after repo A finish = %d, want 1", got)
	}
}

// TestStoreIsolationEventsPagesAndCursors checks that event pages, cursors and
// target cursors stay isolated even though train_events.id is global.
func TestStoreIsolationEventsPagesAndCursors(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	a1, cursorA1 := storeTestAppend(t, db, st, storeTestRepoA, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime, Payload: map[string]any{"tag": "a1"}},
	)
	if ids := storeTestEventIDs(t, a1); !reflect.DeepEqual(ids, []int64{1}) || cursorA1 != 1 {
		t.Fatalf("first repo A append = ids %v cursor %d, want [1] 1", ids, cursorA1)
	}
	b1, cursorB1 := storeTestAppend(t, db, st, storeTestRepoB, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(time.Second), Payload: map[string]any{"tag": "b1"}},
	)
	if ids := storeTestEventIDs(t, b1); !reflect.DeepEqual(ids, []int64{2}) || cursorB1 != 2 {
		t.Fatalf("first repo B append = ids %v cursor %d, want [2] 2", ids, cursorB1)
	}
	a2, cursorA2 := storeTestAppend(t, db, st, storeTestRepoA, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(2 * time.Second), Payload: map[string]any{"tag": "a2"}},
	)
	if ids := storeTestEventIDs(t, a2); !reflect.DeepEqual(ids, []int64{3}) || cursorA2 != 3 {
		t.Fatalf("second repo A append = ids %v cursor %d, want [3] 3", ids, cursorA2)
	}
	b2, cursorB2 := storeTestAppend(t, db, st, storeTestRepoB, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(3 * time.Second), Payload: map[string]any{"tag": "b2"}},
	)
	if ids := storeTestEventIDs(t, b2); !reflect.DeepEqual(ids, []int64{4}) || cursorB2 != 4 {
		t.Fatalf("second repo B append = ids %v cursor %d, want [4] 4", ids, cursorB2)
	}

	page := func(repo, target string, after, until int64, limit int) []int64 {
		t.Helper()
		events, err := st.eventsAfter(db, repo, target, after, until, limit)
		if err != nil {
			t.Fatalf("eventsAfter %s/%s after=%d until=%d limit=%d: %v", repo, target, after, until, limit, err)
		}
		return storeTestEventIDs(t, events)
	}
	if got := page(storeTestRepoA, "main", 0, 0, 0); !reflect.DeepEqual(got, []int64{1, 3}) {
		t.Errorf("repo A all events = %v, want [1 3]", got)
	}
	if got := page(storeTestRepoB, "main", 0, 0, 0); !reflect.DeepEqual(got, []int64{2, 4}) {
		t.Errorf("repo B all events = %v, want [2 4]", got)
	}
	if got := page(storeTestRepoA, "main", 0, 0, 1); !reflect.DeepEqual(got, []int64{1}) {
		t.Errorf("repo A first page = %v, want [1]", got)
	}
	if got := page(storeTestRepoA, "main", 1, 0, 1); !reflect.DeepEqual(got, []int64{3}) {
		t.Errorf("repo A second page = %v, want [3]", got)
	}
	if got := page(storeTestRepoA, "main", 0, 2, 0); !reflect.DeepEqual(got, []int64{1}) {
		t.Errorf("repo A until 2 = %v, want [1]", got)
	}
	if got := page(storeTestRepoB, "main", 0, 3, 0); !reflect.DeepEqual(got, []int64{2}) {
		t.Errorf("repo B until 3 = %v, want [2]", got)
	}
	if got := page(storeTestRepoA, "main", 0, 0, 0); !reflect.DeepEqual(got, []int64{1, 3}) {
		t.Errorf("repo A events after B interleaved = %v, want [1 3]", got)
	}
	if got := page(storeTestRepoA, "integ", 0, 0, 0); len(got) != 0 {
		t.Errorf("repo A other target events = %v, want none", got)
	}

	for _, tc := range []struct {
		repo, target string
		wantLatest   int64
	}{
		{storeTestRepoA, "main", 3},
		{storeTestRepoB, "main", 4},
	} {
		oldest, latest, err := st.eventBounds(db, tc.repo, tc.target)
		if err != nil {
			t.Fatalf("eventBounds %s/%s: %v", tc.repo, tc.target, err)
		}
		if oldest != 0 || latest != tc.wantLatest {
			t.Errorf("eventBounds %s/%s = %d/%d, want 0/%d", tc.repo, tc.target, oldest, latest, tc.wantLatest)
		}
		row, ok, err := st.targetByKey(db, tc.repo, tc.target)
		if err != nil || !ok {
			t.Fatalf("targetByKey %s/%s: ok=%v err=%v", tc.repo, tc.target, ok, err)
		}
		if row.LastCursor != tc.wantLatest {
			t.Errorf("target %s/%s last_cursor = %d, want %d", tc.repo, tc.target, row.LastCursor, tc.wantLatest)
		}
	}
}

// TestStoreIsolationCleanupDeleteByRepo checks that event cleanup deletes only
// the requested project's rows and keeps cleaned_event_id per target.
func TestStoreIsolationCleanupDeleteByRepo(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	storeTestAppend(t, db, st, storeTestRepoA, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime, Payload: map[string]any{"tag": "a1"}},
	)
	storeTestAppend(t, db, st, storeTestRepoB, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(time.Second), Payload: map[string]any{"tag": "b1"}},
	)
	storeTestAppend(t, db, st, storeTestRepoA, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(2 * time.Second), Payload: map[string]any{"tag": "a2"}},
	)
	storeTestAppend(t, db, st, storeTestRepoB, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(3 * time.Second), Payload: map[string]any{"tag": "b2"}},
	)

	// The limit covers events from both projects (ids 1..4), but only repo A
	// rows in that id range may be deleted and counted into cleaned_event_id.
	if err := st.deleteEventsThrough(db, storeTestRepoA, "main", 4); err != nil {
		t.Fatalf("deleteEventsThrough repo A: %v", err)
	}
	oldestA, latestA, err := st.eventBounds(db, storeTestRepoA, "main")
	if err != nil || oldestA != 3 || latestA != 3 {
		t.Errorf("repo A bounds after cleanup = %d/%d err=%v, want 3/3", oldestA, latestA, err)
	}
	oldestB, latestB, err := st.eventBounds(db, storeTestRepoB, "main")
	if err != nil || oldestB != 0 || latestB != 4 {
		t.Errorf("repo B bounds after repo A cleanup = %d/%d err=%v, want 0/4", oldestB, latestB, err)
	}
	eventsB, err := st.eventsAfter(db, storeTestRepoB, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter repo B: %v", err)
	}
	if ids := storeTestEventIDs(t, eventsB); !reflect.DeepEqual(ids, []int64{2, 4}) {
		t.Errorf("repo B events after repo A cleanup = %v, want [2 4]", ids)
	}
	eventsA, err := st.eventsAfter(db, storeTestRepoA, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter repo A: %v", err)
	}
	if len(storeTestEventIDs(t, eventsA)) != 0 {
		t.Errorf("repo A events after cleanup = %v, want none", storeTestEventIDs(t, eventsA))
	}

	storeTestAppend(t, db, st, storeTestRepoA, "main",
		EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(4 * time.Second), Payload: map[string]any{"tag": "a3"}},
	)
	if err = st.deleteEventsForTarget(db, storeTestRepoA, "main"); err != nil {
		t.Fatalf("deleteEventsForTarget repo A: %v", err)
	}
	oldestA, latestA, err = st.eventBounds(db, storeTestRepoA, "main")
	if err != nil || oldestA != 5 || latestA != 5 {
		t.Errorf("repo A bounds after target cleanup = %d/%d err=%v, want 5/5", oldestA, latestA, err)
	}
	oldestB, latestB, err = st.eventBounds(db, storeTestRepoB, "main")
	if err != nil || oldestB != 0 || latestB != 4 {
		t.Errorf("repo B bounds after repo A target cleanup = %d/%d err=%v, want 0/4", oldestB, latestB, err)
	}
	eventsB, err = st.eventsAfter(db, storeTestRepoB, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter repo B after repo A target cleanup: %v", err)
	}
	if ids := storeTestEventIDs(t, eventsB); !reflect.DeepEqual(ids, []int64{2, 4}) {
		t.Errorf("repo B events after repo A target cleanup = %v, want [2 4]", ids)
	}

	if err = st.deleteEventsForTarget(db, storeTestRepoB, "main"); err != nil {
		t.Fatalf("deleteEventsForTarget repo B: %v", err)
	}
	oldestB, latestB, err = st.eventBounds(db, storeTestRepoB, "main")
	if err != nil || oldestB != 4 || latestB != 4 {
		t.Errorf("repo B bounds after own target cleanup = %d/%d err=%v, want 4/4", oldestB, latestB, err)
	}
	if err = db.Transaction(func(tx *gorm.DB) error {
		return recordCleanedEvents(tx, storeTestRepoA, "main", 4)
	}); err != nil {
		t.Fatalf("recordCleanedEvents repo A: %v", err)
	}
	oldestA, latestA, err = st.eventBounds(db, storeTestRepoA, "main")
	if err != nil || oldestA != 5 || latestA != 5 {
		t.Errorf("repo A bounds after lower cleanup record = %d/%d err=%v, want 5/5", oldestA, latestA, err)
	}
	oldestB, latestB, err = st.eventBounds(db, storeTestRepoB, "main")
	if err != nil || oldestB != 4 || latestB != 4 {
		t.Errorf("repo B bounds changed by repo A recordCleanedEvents = %d/%d err=%v, want 4/4", oldestB, latestB, err)
	}
}

// TestStoreIsolationSegmentAndActionLookupByID checks that id-based segment
// and action mutations return not found or an error for cross-project ids.
func TestStoreIsolationSegmentAndActionLookupByID(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	prA := 501
	segA := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/isolation/lookup-a", "head-a", "checking", nil)
	segA.CheckPR = &prA
	if err := st.updateSegment(db, segA); err != nil {
		t.Fatalf("setting segment A check_pr: %v", err)
	}
	segB := storeTestSeedActionSegment(t, db, st, storeTestRepoB, "main", "train/isolation/lookup-b", "head-b", "passed", nil)

	if got, ok, err := st.segmentByID(db, storeTestRepoA, segA.ID); err != nil || !ok || got.Repo != storeTestRepoA {
		t.Errorf("segmentByID repo A own id = %+v ok=%v err=%v", got, ok, err)
	}
	if got, ok, err := st.segmentByID(db, storeTestRepoB, segA.ID); err != nil || ok {
		t.Errorf("segmentByID repo B segment A id = %+v ok=%v err=%v, want false nil", got, ok, err)
	}
	if got, ok, err := st.segmentByID(db, storeTestRepoA, segB.ID); err != nil || ok {
		t.Errorf("segmentByID repo A segment B id = %+v ok=%v err=%v, want false nil", got, ok, err)
	}

	crossUpdate := segB
	crossUpdate.Repo = storeTestRepoA
	crossUpdate.State = "voided"
	if err := st.updateSegment(db, crossUpdate); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("updateSegment cross-project id error = %v, want ErrRecordNotFound", err)
	}
	stillB, _, err := st.segmentByID(db, storeTestRepoB, segB.ID)
	if err != nil {
		t.Fatalf("reloading segment B: %v", err)
	}
	if stillB.State != "passed" || stillB.Repo != storeTestRepoB {
		t.Errorf("segment B changed by cross-project update: %+v", stillB)
	}
	if err = st.updateSegmentCheckPR(db, storeTestRepoA, segB.ID, 77); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("updateSegmentCheckPR cross-project id error = %v, want ErrRecordNotFound", err)
	}
	if stillB, _, err = st.segmentByID(db, storeTestRepoB, segB.ID); err != nil || stillB.CheckPR != nil {
		t.Errorf("segment B check_pr changed by cross-project update: %+v err=%v", stillB, err)
	}

	if claims, err := activeSegmentClaimsCheckPR(st, db, storeTestRepoB, "main", prA, "", "", 0); err != nil || claims {
		t.Errorf("activeSegmentClaimsCheckPR cross-project = %v err=%v, want false nil", claims, err)
	}
	if claims, err := activeSegmentClaimsCheckPR(st, db, storeTestRepoA, "main", prA, "", "", 0); err != nil || !claims {
		t.Errorf("activeSegmentClaimsCheckPR own project = %v err=%v, want true nil", claims, err)
	}

	aAction := storeTestInsertActionIntent(t, db, st, storeTestRepoA, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID, Head: segA.Head,
	}, actionPending, storeTestBaseTime)
	bAction := storeTestInsertActionIntent(t, db, st, storeTestRepoB, "main", actionKindLand, actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segB.ID, Head: segB.Head,
	}, actionPending, storeTestBaseTime.Add(time.Second))

	ended := storeTestBaseTime.Add(time.Hour)
	segA.Ended = &ended
	if err := st.updateSegment(db, segA); err != nil {
		t.Fatalf("ending segment A: %v", err)
	}
	segB.Ended = &ended
	if err := st.updateSegment(db, segB); err != nil {
		t.Fatalf("ending segment B: %v", err)
	}

	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, storeTestRepoA, segB)
	}); err == nil {
		t.Error("finishPendingLandIntentsForSegmentTx with repo A and segment B succeeded, want error")
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, storeTestRepoB, segA)
	}); err == nil {
		t.Error("finishPendingLandIntentsForSegmentTx with repo B and segment A succeeded, want error")
	}
	noRepo := segA
	noRepo.Repo = ""
	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, storeTestRepoA, noRepo)
	}); err == nil {
		t.Error("finishPendingLandIntentsForSegmentTx with segment missing repo succeeded, want error")
	}
	for name, id := range map[string]int64{"repo A": aAction, "repo B": bAction} {
		if row := storeTestActionByID(t, db, id); row.Status != string(actionPending) || row.Finished != nil {
			t.Errorf("%s action changed by mismatched finish: %+v", name, row)
		}
	}

	if err := db.Transaction(func(tx *gorm.DB) error {
		return finishPendingLandIntentsForSegmentTx(st, tx, storeTestRepoA, segA)
	}); err != nil {
		t.Fatalf("finishPendingLandIntentsForSegmentTx repo A own segment: %v", err)
	}
	if row := storeTestActionByID(t, db, aAction); row.Status != string(actionFailed) {
		t.Errorf("repo A action status = %q, want failed", row.Status)
	}
	if row := storeTestActionByID(t, db, bAction); row.Status != string(actionPending) || row.Finished != nil {
		t.Errorf("repo B action changed by repo A finish: %+v", row)
	}
}

// TestStoreIsolationForeignKeysAndProtection checks cross-project child-row
// protection and that foreign key cascades stay within the owning project.
func TestStoreIsolationForeignKeysAndProtection(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	segA := storeRunsTestInsertSegment(t, db, st, storeTestRepoA, "main", "train/fk/a", "checking", nil)
	segB := storeRunsTestInsertSegment(t, db, st, storeTestRepoB, "main", "train/fk/b", "checking", nil)
	runA := storeRunsTestInsertRun(t, db, st, runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 777, RunAttempt: 1})
	runB := storeRunsTestInsertRun(t, db, st, runRow{Repo: storeTestRepoB, SegmentID: segB.ID, GitHubRunID: 777, RunAttempt: 1})
	checkA := storeChecksTestInsertCheckRun(t, db, st, checkRunRow{
		Repo: storeTestRepoA, RunID: &runA.ID, SegmentID: segA.ID, CheckRunID: 601, Name: "unit-a",
	})
	storeChecksTestInsertCheckRun(t, db, st, checkRunRow{
		Repo: storeTestRepoB, RunID: &runB.ID, SegmentID: segB.ID, CheckRunID: 601, Name: "unit-b",
	})
	storeChecksTestInsertFailure(t, db, st, storeTestRepoA, segA.ID, failureRow{RunID: &runA.ID, Source: "check_run", CheckName: "unit"}, `[]`, 0)
	storeChecksTestInsertFailure(t, db, st, storeTestRepoB, segB.ID, failureRow{RunID: &runB.ID, Source: "check_run", CheckName: "unit"}, `[]`, 0)

	if err := st.insertRun(db, &runRow{Repo: storeTestRepoB, SegmentID: segA.ID, GitHubRunID: 778, RunAttempt: 1}); err == nil {
		t.Error("insertRun with another project's segment succeeded, want error")
	}
	if err := st.insertCheckRun(db, &checkRunRow{Repo: storeTestRepoA, SegmentID: segB.ID, CheckRunID: 602, Name: "foreign-segment"}); err == nil {
		t.Error("insertCheckRun with another project's segment succeeded, want error")
	}
	if err := st.insertCheckRun(db, &checkRunRow{Repo: storeTestRepoA, RunID: &runB.ID, SegmentID: segA.ID, CheckRunID: 603, Name: "foreign-run"}); err == nil {
		t.Error("insertCheckRun with another project's run succeeded, want error")
	}
	if err := st.insertFailure(db, storeTestRepoA, segB.ID, failureRow{Source: "status", CheckName: "foreign-segment"}, `[]`, 0); err == nil {
		t.Error("insertFailure with another project's segment succeeded, want error")
	}
	if err := st.insertFailure(db, storeTestRepoA, segA.ID, failureRow{RunID: &runB.ID, Source: "status", CheckName: "foreign-run"}, `[]`, 0); err == nil {
		t.Error("insertFailure with another project's run succeeded, want error")
	}
	if err := st.updateCheckRun(db, checkRunRow{Repo: storeTestRepoB, ID: checkA.ID, SegmentID: segB.ID, Name: "cross"}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("cross-project updateCheckRun error = %v, want ErrRecordNotFound", err)
	}
	if err := st.completeCheckRun(db, storeTestRepoB, checkA.ID, "completed", "success", nil, &storeTestBaseTime); err != nil {
		t.Errorf("cross-project completeCheckRun error = %v, want nil (no row matched)", err)
	}
	stillCheckA, ok, err := st.checkRunByID(db, storeTestRepoA, 601)
	if err != nil || !ok {
		t.Fatalf("reloading check run A: ok=%v err=%v", ok, err)
	}
	if stillCheckA.Name != "unit-a" || stillCheckA.Completed != nil {
		t.Errorf("check run A changed by cross-project writes: %+v", stillCheckA)
	}

	// The schema's foreign keys still enforce parent existence; the store
	// rejects ownership before reaching this insert.
	orphan := runRow{Repo: storeTestRepoA, SegmentID: 999999, GitHubRunID: 779, RunAttempt: 1}
	if err := db.Table("train_runs").Create(&orphan).Error; err == nil {
		t.Error("inserting a run with a missing segment succeeded, want foreign key error")
	}

	if err := db.Table("train_segments").Where("repo = ? AND id = ?", storeTestRepoA, segA.ID).Delete(&segmentRow{}).Error; err != nil {
		t.Fatalf("deleting segment A: %v", err)
	}
	if runs, err := st.runsForSegment(db, storeTestRepoA, segA.ID); err != nil || len(runs) != 0 {
		t.Errorf("runs A after cascade = %+v err=%v, want none", runs, err)
	}
	if checks, err := st.checkRunsForRun(db, storeTestRepoA, runA.ID); err != nil || len(checks) != 0 {
		t.Errorf("check runs A after cascade = %+v err=%v, want none", checks, err)
	}
	if failures, err := st.failuresForSegment(db, storeTestRepoA, segA.ID); err != nil || len(failures) != 0 {
		t.Errorf("failures A after cascade = %+v err=%v, want none", failures, err)
	}
	if runs, err := st.runsForSegment(db, storeTestRepoB, segB.ID); err != nil || len(runs) != 1 {
		t.Errorf("runs B after repo A cascade = %+v err=%v, want one", runs, err)
	}
	if checks, err := st.checkRunsForRun(db, storeTestRepoB, runB.ID); err != nil || len(checks) != 1 {
		t.Errorf("check runs B after repo A cascade = %+v err=%v, want one", checks, err)
	}
	if failures, err := st.failuresForSegment(db, storeTestRepoB, segB.ID); err != nil || len(failures) != 1 {
		t.Errorf("failures B after repo A cascade = %+v err=%v, want one", failures, err)
	}
}

// TestStoreIsolationTransactionRollback checks that a rolled-back transaction
// leaves neither project partially changed and surfaces ownership errors as
// rollbacks rather than cross-project writes.
func TestStoreIsolationTransactionRollback(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	segA := storeTestSeedActionSegment(t, db, st, storeTestRepoA, "main", "train/rollback/a", "head-a", "checking", nil)
	segB := storeTestSeedActionSegment(t, db, st, storeTestRepoB, "main", "train/rollback/b", "head-b", "checking", nil)
	storeRunsTestInsertRun(t, db, st, runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 811, RunAttempt: 1})
	storeRunsTestInsertRun(t, db, st, runRow{Repo: storeTestRepoB, SegmentID: segB.ID, GitHubRunID: 811, RunAttempt: 1})
	storeTestAppend(t, db, st, storeTestRepoA, "main", EventDraft{Type: "segment_accepted", At: storeTestBaseTime})
	storeTestAppend(t, db, st, storeTestRepoB, "main", EventDraft{Type: "segment_accepted", At: storeTestBaseTime.Add(time.Second)})

	beforeTargetA, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("loading target A baseline: %v", err)
	}
	beforeTargetB, _, err := st.targetByKey(db, storeTestRepoB, "main")
	if err != nil {
		t.Fatalf("loading target B baseline: %v", err)
	}
	rollbackErr := errors.New("rollback isolation sentinel")
	err = db.Transaction(func(tx *gorm.DB) error {
		targetA := beforeTargetA
		targetA.NextBase = "rolled-back-a"
		if txErr := st.updateTarget(tx, targetA); txErr != nil {
			return txErr
		}
		seg := segA
		seg.State = "voided"
		seg.Ended = &storeTestBaseTime
		if txErr := st.updateSegment(tx, seg); txErr != nil {
			return txErr
		}
		if _, txErr := st.insertAction(tx, actionRow{
			Repo: storeTestRepoA, Target: "main", Kind: actionKindLand,
			Intent: `{"segment_id":1}`, Status: string(actionPending), Created: storeTestBaseTime,
		}); txErr != nil {
			return txErr
		}
		if _, _, txErr := st.appendEvents(tx, storeTestRepoA, "main", []EventDraft{{
			Type: "segment_voided", At: storeTestBaseTime.Add(time.Minute),
		}}); txErr != nil {
			return txErr
		}
		if _, txErr := st.insertAction(tx, actionRow{
			Repo: storeTestRepoB, Target: "main", Kind: actionKindCancelRun,
			Intent: `{"run_id":811,"segment_id":2}`, Status: string(actionPending), Created: storeTestBaseTime,
		}); txErr != nil {
			return txErr
		}
		if txErr := st.deleteEventsForTarget(tx, storeTestRepoB, "main"); txErr != nil {
			return txErr
		}
		targetB := beforeTargetB
		targetB.NextBase = "rolled-back-b"
		if txErr := st.updateTarget(tx, targetB); txErr != nil {
			return txErr
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("transaction error = %v, want rollback sentinel", err)
	}

	afterTargetA, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("loading target A after rollback: %v", err)
	}
	afterTargetB, _, err := st.targetByKey(db, storeTestRepoB, "main")
	if err != nil {
		t.Fatalf("loading target B after rollback: %v", err)
	}
	if afterTargetA.NextBase != beforeTargetA.NextBase || afterTargetA.LastCursor != beforeTargetA.LastCursor {
		t.Errorf("target A changed by rollback: %+v", afterTargetA)
	}
	if afterTargetB.NextBase != beforeTargetB.NextBase || afterTargetB.LastCursor != beforeTargetB.LastCursor || afterTargetB.CleanedEventID != beforeTargetB.CleanedEventID {
		t.Errorf("target B changed by rollback: %+v", afterTargetB)
	}
	if got, _, segErr := st.segmentByID(db, storeTestRepoA, segA.ID); segErr != nil || got.State != "checking" || got.Ended != nil {
		t.Errorf("segment A after rollback = %+v err=%v, want checking open", got, segErr)
	}
	if got, _, segErr := st.segmentByID(db, storeTestRepoB, segB.ID); segErr != nil || got.State != "checking" || got.Ended != nil {
		t.Errorf("segment B after rollback = %+v err=%v, want checking open", got, segErr)
	}
	var actionCount, eventCount, runCount int64
	if countErr := db.Model(&actionRow{}).Count(&actionCount).Error; countErr != nil {
		t.Fatalf("counting actions: %v", countErr)
	}
	if countErr := db.Model(&eventRow{}).Count(&eventCount).Error; countErr != nil {
		t.Fatalf("counting events: %v", countErr)
	}
	if countErr := db.Model(&runRow{}).Count(&runCount).Error; countErr != nil {
		t.Fatalf("counting runs: %v", countErr)
	}
	if actionCount != 0 || eventCount != 2 || runCount != 2 {
		t.Errorf("after rollback actions=%d events=%d runs=%d, want 0/2/2", actionCount, eventCount, runCount)
	}
	if eventsB, eventsErr := st.eventsAfter(db, storeTestRepoB, "main", 0, 0, 0); eventsErr != nil || len(eventsB) != 1 {
		t.Errorf("repo B events after rollback = %+v err=%v, want one", eventsB, eventsErr)
	}

	// A transaction that performs a project A write and then tries to attach a
	// repo B run to repo A's segment must fail and roll back the A write.
	err = db.Transaction(func(tx *gorm.DB) error {
		targetA := beforeTargetA
		targetA.NextBase = "should-roll-back"
		if txErr := st.updateTarget(tx, targetA); txErr != nil {
			return txErr
		}
		cross := runRow{Repo: storeTestRepoB, SegmentID: segA.ID, GitHubRunID: 812, RunAttempt: 1}
		return st.insertRun(tx, &cross)
	})
	if err == nil {
		t.Fatal("transaction with cross-project run insert succeeded, want error")
	}
	afterTargetA, _, err = st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("loading target A after failed transaction: %v", err)
	}
	if afterTargetA.NextBase != beforeTargetA.NextBase {
		t.Errorf("target A next_base = %q after failed transaction, want %q", afterTargetA.NextBase, beforeTargetA.NextBase)
	}
	if _, found, err := st.runByGitHubAttempt(db, storeTestRepoB, 812, 1); err != nil || found {
		t.Errorf("cross-project run 812 exists after failed transaction: found=%v err=%v", found, err)
	}
}

// TestStoreAuditScopedWritesAndTables statically checks the train store files
// for unqualified table names and mutating queries without a repo filter.
func TestStoreAuditScopedWritesAndTables(t *testing.T) {
	files := []string{"store.go", "store_actions.go", "store_checks.go"}
	writeMethods := map[string]bool{
		"Updates":      true,
		"Update":       true,
		"UpdateColumn": true,
		"Delete":       true,
	}
	for _, file := range files {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, file, src, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", file, err)
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "Table":
				if len(call.Args) == 0 {
					t.Errorf("%s: Table call without argument", file)
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Errorf("%s: Table call with non-literal argument", file)
					return true
				}
				table, err := strconv.Unquote(lit.Value)
				if err != nil || !strings.HasPrefix(table, "train_") {
					t.Errorf("%s: table %q does not use the train_ prefix", file, table)
				}
			case "Raw", "Exec":
				if len(call.Args) == 0 {
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				sqlText, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				upper := strings.ToUpper(sqlText)
				if (strings.Contains(upper, "DELETE") || strings.Contains(upper, "UPDATE")) &&
					!strings.Contains(strings.ToLower(sqlText), "repo") {
					t.Errorf("%s: raw SQL %q has no repo filter", file, sqlText)
				}
			}
			return true
		})

		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			hasWrite := false
			hasRepoWhere := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if writeMethods[sel.Sel.Name] {
					hasWrite = true
				}
				if sel.Sel.Name == "Where" && len(call.Args) > 0 {
					if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if value, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(value, "repo = ?") {
							hasRepoWhere = true
						}
					}
				}
				return true
			})
			if hasWrite && !hasRepoWhere {
				t.Errorf("%s: function %s performs an update/delete without a repo = ? filter", file, fn.Name.Name)
			}
		}
	}
}
