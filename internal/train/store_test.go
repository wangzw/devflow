package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

const (
	storeTestRepoA       = "project:1"
	storeTestRepoB       = "project:2"
	storeTestHangTimeout = 10 * time.Second
)

var storeTestBaseTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

func storeTestRequireMultiConnectionPool(t *testing.T, db *gorm.DB) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("reaching the test connection pool: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), storeTestHangTimeout)
	defer cancel()
	first, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("taking the first pooled connection: %v", err)
	}
	defer func() { _ = first.Close() }()
	second, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("taking a second simultaneous pooled connection: %v", err)
	}
	defer func() { _ = second.Close() }()
	if first == second {
		t.Error("the pool handed out the same connection twice, want two distinct connections")
	}
}

func storeTestTargetRow(repo, target string) targetRow {
	return targetRow{
		Repo:           repo,
		Target:         target,
		TargetHead:     "1111111111111111111111111111111111111111",
		NextBase:       "1111111111111111111111111111111111111111",
		LastLandedHead: "1111111111111111111111111111111111111111",
		Updated:        storeTestBaseTime,
	}
}

func storeTestSeedTarget(t *testing.T, db *gorm.DB, st *store, repo, target string) targetRow {
	t.Helper()
	row := storeTestTargetRow(repo, target)
	if err := st.createTarget(db, row); err != nil {
		t.Fatalf("creating target %s/%s: %v", repo, target, err)
	}
	return row
}

func storeTestSegmentRow(repo, target, branch string) segmentRow {
	return segmentRow{
		Repo:        repo,
		Target:      target,
		Branch:      branch,
		Kind:        "segment",
		Base:        "base",
		Head:        "head",
		RequestedBy: "tester",
		State:       "accepted",
		AcceptedAt:  storeTestBaseTime,
	}
}

func storeTestEventJSON(t *testing.T, event Event) map[string]any {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encoding event: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decoding encoded event %s: %v", raw, err)
	}
	return fields
}

func storeTestEventIDs(t *testing.T, events []Event) []int64 {
	t.Helper()
	ids := make([]int64, 0, len(events))
	for _, event := range events {
		fields := storeTestEventJSON(t, event)
		id, ok := fields["id"].(float64)
		if !ok {
			t.Fatalf("event has no numeric id: %v", fields)
		}
		ids = append(ids, int64(id))
	}
	return ids
}

func storeTestAppend(t *testing.T, db *gorm.DB, st *store, repo, target string, drafts ...EventDraft) ([]Event, int64) {
	t.Helper()
	events, cursor, err := st.appendEvents(db, repo, target, drafts)
	if err != nil {
		t.Fatalf("appending %d events to %s/%s: %v", len(drafts), repo, target, err)
	}
	return events, cursor
}

// TestStoreTargets checks target create, lookup, update and project-filtered list behavior.
func TestStoreTargets(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	zone := time.FixedZone("UTC+8", 8*3600)
	observed := time.Date(2026, 12, 14, 17, 42, 0, 123456789, zone)
	invalid := observed.Add(time.Minute)
	brokenAt := observed.Add(2 * time.Minute)
	pausedSince := observed.Add(3 * time.Minute)
	fixID := int64(41)

	row := targetRow{
		Repo:             storeTestRepoA,
		Target:           "main",
		TargetHead:       "head-1",
		NextBase:         "base-1",
		LastLandedHead:   "landed-1",
		LastCursor:       0,
		ObservedAt:       &observed,
		InvalidAt:        &invalid,
		BrokenAt:         &brokenAt,
		BrokenHead:       "broken-head",
		BrokenDetail:     `{"failing":["unit"]}`,
		BrokenLastPassed: "last-passed",
		FixSegmentID:     &fixID,
		Paused:           true,
		PausedSince:      &pausedSince,
		PausedReason:     "maintenance",
		Updated:          observed.Add(4 * time.Minute),
	}
	if err := st.createTarget(db, row); err != nil {
		t.Fatalf("createTarget: %v", err)
	}
	if err := st.createTarget(db, row); err == nil {
		t.Fatal("creating the same target twice succeeded, want a unique constraint error")
	}

	got, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey: %v", err)
	}
	if !ok {
		t.Fatal("targetByKey did not find the target")
	}
	if got.TargetHead != row.TargetHead || got.NextBase != row.NextBase || got.LastLandedHead != row.LastLandedHead {
		t.Errorf("target heads = %+v, want %+v", got, row)
	}
	if got.BrokenHead != row.BrokenHead || got.BrokenDetail != row.BrokenDetail || got.BrokenLastPassed != row.BrokenLastPassed {
		t.Errorf("broken fields = %+v, want %+v", got, row)
	}
	if got.FixSegmentID == nil || *got.FixSegmentID != fixID || !got.Paused || got.PausedReason != row.PausedReason {
		t.Errorf("fix/paused fields = %+v, want %+v", got, row)
	}
	for name, pair := range map[string][2]*time.Time{
		"observed_at":  {got.ObservedAt, row.ObservedAt},
		"invalid_at":   {got.InvalidAt, row.InvalidAt},
		"broken_at":    {got.BrokenAt, row.BrokenAt},
		"paused_since": {got.PausedSince, row.PausedSince},
	} {
		if pair[0] == nil || pair[1] == nil {
			t.Errorf("%s = %v, want %v", name, pair[0], pair[1])
			continue
		}
		if !pair[0].Equal(*pair[1]) {
			t.Errorf("%s = %v, want %v", name, pair[0], *pair[1])
		}
		if pair[0].Location() != time.UTC {
			t.Errorf("%s location = %v, want UTC", name, pair[0].Location())
		}
	}
	if !got.Updated.Equal(row.Updated) || got.Updated.Location() != time.UTC {
		t.Errorf("updated = %v, want %v in UTC", got.Updated, row.Updated)
	}

	if _, missingOK, missingErr := st.targetByKey(db, storeTestRepoA, "missing"); missingErr != nil || missingOK {
		t.Fatalf("targetByKey(missing) = _, ok=%v, err=%v, want false, nil", missingOK, missingErr)
	}

	other := storeTestTargetRow(storeTestRepoB, "main")
	if err = st.createTarget(db, other); err != nil {
		t.Fatalf("createTarget repo B: %v", err)
	}
	integ := storeTestTargetRow(storeTestRepoA, "integ/release-1")
	if err = st.createTarget(db, integ); err != nil {
		t.Fatalf("createTarget integ: %v", err)
	}
	targets, err := st.listTargets(db, storeTestRepoA)
	if err != nil {
		t.Fatalf("listTargets: %v", err)
	}
	var keys []string
	for _, target := range targets {
		keys = append(keys, target.Repo+"/"+target.Target)
	}
	wantKeys := []string{"project:1/integ/release-1", "project:1/main"}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Errorf("listTargets keys = %v, want %v", keys, wantKeys)
	}
	otherTargets, err := st.listTargets(db, storeTestRepoB)
	if err != nil {
		t.Fatalf("listTargets repo B: %v", err)
	}
	if len(otherTargets) != 1 || otherTargets[0].Repo != storeTestRepoB || otherTargets[0].Target != "main" {
		t.Errorf("listTargets repo B = %+v, want only project:2/main", otherTargets)
	}
	emptyTargets, err := st.listTargets(db, "project:missing")
	if err != nil {
		t.Fatalf("listTargets missing repo: %v", err)
	}
	if emptyTargets == nil || len(emptyTargets) != 0 {
		t.Errorf("listTargets missing repo = %#v, want non-nil empty slice", emptyTargets)
	}

	got.ObservedAt = nil
	got.InvalidAt = nil
	got.BrokenAt = nil
	got.FixSegmentID = nil
	got.Paused = false
	got.PausedSince = nil
	got.PausedReason = ""
	got.NextBase = "base-2"
	got.LastCursor = 7
	got.Updated = observed.Add(10 * time.Minute)
	if err = st.updateTarget(db, got); err != nil {
		t.Fatalf("updateTarget: %v", err)
	}
	updated, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil || !ok {
		t.Fatalf("targetByKey after update: ok=%v err=%v", ok, err)
	}
	if updated.NextBase != "base-2" || updated.LastCursor != 7 {
		t.Errorf("updated next_base/last_cursor = %q/%d, want base-2/7", updated.NextBase, updated.LastCursor)
	}
	if updated.ObservedAt != nil || updated.InvalidAt != nil || updated.BrokenAt != nil || updated.PausedSince != nil || updated.FixSegmentID != nil {
		t.Errorf("nullable fields were not cleared: %+v", updated)
	}
	if updated.Paused || updated.PausedReason != "" {
		t.Errorf("paused not cleared: %+v", updated)
	}
	if !updated.Updated.Equal(observed.Add(10*time.Minute)) || updated.Updated.Location() != time.UTC {
		t.Errorf("updated = %v, want %v", updated, observed.Add(10*time.Minute))
	}
	if err = st.updateTarget(db, updated); err != nil {
		t.Errorf("updateTarget with unchanged values: %v", err)
	}

	stale := updated
	stale.LastCursor = 3
	stale.NextBase = "base-3"
	if err = st.updateTarget(db, stale); err != nil {
		t.Fatalf("updateTarget stale cursor: %v", err)
	}
	monotonic, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey monotonic: %v", err)
	}
	if monotonic.LastCursor != 7 {
		t.Errorf("last_cursor = %d after stale update, want 7 (must not move backwards)", monotonic.LastCursor)
	}
	if monotonic.NextBase != "base-3" {
		t.Errorf("next_base = %q, want base-3", monotonic.NextBase)
	}

	missing := storeTestTargetRow(storeTestRepoA, "missing")
	if err := st.updateTarget(db, missing); err == nil {
		t.Error("updating a missing target succeeded, want an error")
	}
}

// TestStoreTargetProjectIsolation checks that same-named targets in two projects stay isolated.
func TestStoreTargetProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	a := storeTestTargetRow(storeTestRepoA, "main")
	a.TargetHead = "head-a"
	b := storeTestTargetRow(storeTestRepoB, "main")
	b.TargetHead = "head-b"
	if err := st.createTarget(db, a); err != nil {
		t.Fatalf("createTarget A: %v", err)
	}
	if err := st.createTarget(db, b); err != nil {
		t.Fatalf("createTarget B: %v", err)
	}

	gotA, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil || !ok || gotA.TargetHead != "head-a" {
		t.Fatalf("targetByKey A = %+v ok=%v err=%v", gotA, ok, err)
	}
	gotB, ok, err := st.targetByKey(db, storeTestRepoB, "main")
	if err != nil || !ok || gotB.TargetHead != "head-b" {
		t.Fatalf("targetByKey B = %+v ok=%v err=%v", gotB, ok, err)
	}
	if _, found3, err3 := st.targetByKey(db, "project:3", "main"); err3 != nil || found3 {
		t.Fatalf("targetByKey project 3: ok=%v err=%v, want false, nil", found3, err3)
	}

	gotA.TargetHead = "head-a2"
	gotA.NextBase = "base-a2"
	gotA.Paused = true
	gotA.Updated = storeTestBaseTime.Add(time.Minute)
	if err = st.updateTarget(db, gotA); err != nil {
		t.Fatalf("updateTarget A: %v", err)
	}
	afterB, _, err := st.targetByKey(db, storeTestRepoB, "main")
	if err != nil {
		t.Fatalf("targetByKey B after A update: %v", err)
	}
	if afterB.TargetHead != "head-b" || afterB.NextBase != b.NextBase || afterB.Paused {
		t.Errorf("project B target changed by project A update: %+v", afterB)
	}

	invalidAt := storeTestBaseTime.Add(2 * time.Minute)
	if err = st.updateTargetColumns(db, storeTestRepoB, "main", map[string]any{"invalid_at": invalidAt, "updated": invalidAt}); err != nil {
		t.Fatalf("updateTargetColumns B: %v", err)
	}
	afterA, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey A after B column update: %v", err)
	}
	if afterA.InvalidAt != nil || afterA.Updated.Equal(invalidAt) {
		t.Errorf("project A target changed by project B column update: %+v", afterA)
	}
	if err = st.updateTargetColumns(db, storeTestRepoA, "missing", map[string]any{"updated": invalidAt}); err == nil {
		t.Error("updating a missing target by columns succeeded, want an error")
	}
	if err = st.updateTargetColumns(db, storeTestRepoA, "main", map[string]any{"repo": storeTestRepoB}); err == nil {
		t.Error("changing target repo through updateTargetColumns succeeded, want an error")
	}
	if err = st.updateTargetColumns(db, storeTestRepoA, "main", map[string]any{"target": "other"}); err == nil {
		t.Error("changing target key through updateTargetColumns succeeded, want an error")
	}
}

// TestStoreUpdateTargetColumnsPreservesUnrelatedFields checks that partial target column updates do not clear unrelated fields.
func TestStoreUpdateTargetColumnsPreservesUnrelatedFields(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	pausedSince := storeTestBaseTime
	brokenAt := storeTestBaseTime.Add(-time.Hour)
	fixID := int64(7)
	row := storeTestTargetRow(storeTestRepoA, "main")
	row.NextBase = "next-base"
	row.LastCursor = 5
	row.BrokenAt = &brokenAt
	row.BrokenHead = "broken-head"
	row.FixSegmentID = &fixID
	row.Paused = true
	row.PausedSince = &pausedSince
	row.PausedReason = "maintenance"
	if err := st.createTarget(db, row); err != nil {
		t.Fatalf("createTarget: %v", err)
	}

	invalidAt := storeTestBaseTime.Add(time.Minute)
	if err := st.updateTargetColumns(db, storeTestRepoA, "main", map[string]any{
		"invalid_at": invalidAt,
		"updated":    invalidAt,
	}); err != nil {
		t.Fatalf("marking invalid by columns: %v", err)
	}
	got, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil || !ok {
		t.Fatalf("loading target after column update: ok=%v err=%v", ok, err)
	}
	if got.InvalidAt == nil || !got.InvalidAt.Equal(invalidAt) || !got.Updated.Equal(invalidAt) {
		t.Errorf("invalid_at/updated = %v/%v, want %v", got.InvalidAt, got.Updated, invalidAt)
	}
	if !got.Paused || got.PausedReason != "maintenance" || got.PausedSince == nil || !got.PausedSince.Equal(pausedSince) {
		t.Errorf("pause fields clobbered: %+v", got)
	}
	if got.BrokenAt == nil || !got.BrokenAt.Equal(brokenAt) || got.BrokenHead != "broken-head" || got.FixSegmentID == nil || *got.FixSegmentID != fixID {
		t.Errorf("broken fields clobbered: %+v", got)
	}
	if got.NextBase != "next-base" || got.LastCursor != 5 || got.TargetHead != row.TargetHead || got.LastLandedHead != row.LastLandedHead {
		t.Errorf("unrelated columns clobbered: %+v", got)
	}

	observed := storeTestBaseTime.Add(2 * time.Minute)
	if err = st.updateTargetColumns(db, storeTestRepoA, "main", map[string]any{
		"target_head":      "new-head",
		"next_base":        "new-head",
		"last_landed_head": "new-head",
		"observed_at":      observed,
		"invalid_at":       nil,
		"updated":          observed,
	}); err != nil {
		t.Fatalf("recovering by columns: %v", err)
	}
	recovered, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil || !ok {
		t.Fatalf("loading recovered target: ok=%v err=%v", ok, err)
	}
	if recovered.InvalidAt != nil {
		t.Errorf("invalid_at = %v, want nil", recovered.InvalidAt)
	}
	if recovered.TargetHead != "new-head" || recovered.NextBase != "new-head" || recovered.LastLandedHead != "new-head" {
		t.Errorf("heads = %q/%q/%q, want new-head", recovered.TargetHead, recovered.NextBase, recovered.LastLandedHead)
	}
	if recovered.ObservedAt == nil || !recovered.ObservedAt.Equal(observed) {
		t.Errorf("observed_at = %v, want %v", recovered.ObservedAt, observed)
	}
	if !recovered.Paused || recovered.PausedReason != "maintenance" || recovered.PausedSince == nil {
		t.Errorf("pause fields clobbered on recovery: %+v", recovered)
	}
	if recovered.BrokenHead != "broken-head" || recovered.FixSegmentID == nil || *recovered.FixSegmentID != fixID {
		t.Errorf("broken fields clobbered on recovery: %+v", recovered)
	}
}

// TestStoreSegmentsRunsAndActions checks segment insert/update, run listing, action insert and repo ownership checks.
func TestStoreSegmentsRunsAndActions(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	zone := time.FixedZone("UTC+8", 8*3600)
	accepted := time.Date(2026, 12, 14, 18, 0, 0, 0, zone)
	checkPR := 101
	endedAt := accepted.Add(time.Hour)

	first := storeTestSegmentRow(storeTestRepoA, "main", "train/main/1")
	first.Tag = "issue-1"
	first.CheckPR = &checkPR
	first.AcceptedAt = accepted
	first.DiffFiles = `["a.go"]`
	if err := st.insertSegment(db, &first); err != nil {
		t.Fatalf("insertSegment first: %v", err)
	}
	if first.ID == 0 {
		t.Fatal("insertSegment did not assign an id")
	}
	second := storeTestSegmentRow(storeTestRepoA, "main", "train/main/2")
	if err := st.insertSegment(db, &second); err != nil {
		t.Fatalf("insertSegment second: %v", err)
	}
	if second.ID <= first.ID {
		t.Errorf("segment ids = %d, %d, want increasing", first.ID, second.ID)
	}
	third := storeTestSegmentRow(storeTestRepoA, "main", "train/main/3")
	third.State = "landed"
	third.Ended = &endedAt
	if err := st.insertSegment(db, &third); err != nil {
		t.Fatalf("insertSegment third: %v", err)
	}

	open, err := st.openSegments(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("openSegments: %v", err)
	}
	if len(open) != 2 || open[0].ID != first.ID || open[1].ID != second.ID {
		t.Fatalf("openSegments = %+v, want ids %d and %d", open, first.ID, second.ID)
	}
	if !open[0].AcceptedAt.Equal(accepted) || open[0].AcceptedAt.Location() != time.UTC {
		t.Errorf("accepted_at = %v, want %v in UTC", open[0].AcceptedAt, accepted)
	}
	if open[0].CheckPR == nil || *open[0].CheckPR != checkPR || open[0].DiffFiles != `["a.go"]` || open[0].Tag != "issue-1" {
		t.Errorf("segment fields = %+v, want check_pr %d, diff_files, tag", open[0], checkPR)
	}

	loaded, ok, err := st.segmentByID(db, storeTestRepoA, first.ID)
	if err != nil || !ok {
		t.Fatalf("segmentByID(%d): ok=%v err=%v", first.ID, ok, err)
	}
	if loaded.ID != first.ID || loaded.Branch != first.Branch || loaded.Repo != storeTestRepoA {
		t.Errorf("segmentByID = %+v, want id %d branch %q repo %q", loaded, first.ID, first.Branch, storeTestRepoA)
	}
	if _, crossOK, crossErr := st.segmentByID(db, storeTestRepoB, first.ID); crossErr != nil || crossOK {
		t.Fatalf("cross-repo segmentByID: ok=%v err=%v, want false, nil", crossOK, crossErr)
	}
	if _, missingOK, missingErr := st.segmentByID(db, storeTestRepoA, 9999); missingErr != nil || missingOK {
		t.Fatalf("segmentByID(missing): ok=%v err=%v, want false, nil", missingOK, missingErr)
	}

	failedAt := accepted.Add(30 * time.Minute)
	newPR := 202
	loaded.State = "failed"
	loaded.CheckPR = &newPR
	loaded.Why = "retry later"
	loaded.AcceptedFailure = true
	loaded.AcceptReason = "known flaky"
	loaded.FailedAt = &failedAt
	loaded.DiffFiles = `["b.go","c.go"]`
	if err = st.updateSegment(db, loaded); err != nil {
		t.Fatalf("updateSegment: %v", err)
	}
	updated, _, err := st.segmentByID(db, storeTestRepoA, first.ID)
	if err != nil {
		t.Fatalf("segmentByID after update: %v", err)
	}
	if updated.State != "failed" || updated.CheckPR == nil || *updated.CheckPR != newPR || !updated.AcceptedFailure || updated.AcceptReason != "known flaky" || updated.DiffFiles != `["b.go","c.go"]` {
		t.Errorf("updated segment = %+v", updated)
	}
	if updated.FailedAt == nil || !updated.FailedAt.Equal(failedAt) || updated.FailedAt.Location() != time.UTC {
		t.Errorf("failed_at = %v, want %v in UTC", updated.FailedAt, failedAt)
	}
	if updated.Why != "retry later" {
		t.Errorf("why = %q, want retry later", updated.Why)
	}

	crossRepo := updated
	crossRepo.Repo = storeTestRepoB
	crossRepo.State = "voided"
	if err = st.updateSegment(db, crossRepo); err == nil {
		t.Error("cross-project updateSegment succeeded, want an error")
	}
	if afterCross, _, afterCrossErr := st.segmentByID(db, storeTestRepoA, first.ID); afterCrossErr != nil || afterCross.State != "failed" {
		t.Errorf("segment changed by cross-project update: %+v err=%v", afterCross, afterCrossErr)
	}

	updated.State = "voided"
	updated.Ended = &endedAt
	updated.Why = "cancelled"
	if err = st.updateSegment(db, updated); err != nil {
		t.Fatalf("updateSegment voided: %v", err)
	}
	if err = st.updateSegment(db, updated); err != nil {
		t.Errorf("updateSegment with unchanged values: %v", err)
	}
	open, err = st.openSegments(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("openSegments after void: %v", err)
	}
	if len(open) != 1 || open[0].ID != second.ID {
		t.Fatalf("openSegments after void = %+v, want only id %d", open, second.ID)
	}
	missingSegment := storeTestSegmentRow(storeTestRepoA, "main", "train/main/missing")
	missingSegment.ID = 9999
	if err = st.updateSegment(db, missingSegment); err == nil {
		t.Error("updating a missing segment succeeded, want an error")
	}

	started := accepted.Add(time.Minute)
	finished := accepted.Add(2 * time.Minute)
	run1 := runRow{
		Repo:        storeTestRepoA,
		SegmentID:   first.ID,
		GitHubRunID: 9001,
		RunAttempt:  1,
		URL:         "https://example.test/runs/9001",
		Started:     &started,
		Ended:       &finished,
		Verdict:     "passed",
		DemandJSON:  `{"hosted":1}`,
		Conclusion:  "success",
		FailedJobs:  `["unit"]`,
		FailedTests: `["TestOne"]`,
	}
	if err = st.insertRun(db, &run1); err != nil {
		t.Fatalf("inserting run1: %v", err)
	}
	run2 := runRow{Repo: storeTestRepoA, SegmentID: first.ID, GitHubRunID: 9001, RunAttempt: 2, URL: "https://example.test/runs/9001/2", Verdict: "failed"}
	if err = st.insertRun(db, &run2); err != nil {
		t.Fatalf("inserting run2: %v", err)
	}
	run3 := runRow{Repo: storeTestRepoA, SegmentID: second.ID, GitHubRunID: 9002, RunAttempt: 1, URL: "https://example.test/runs/9002", Verdict: "other"}
	if err = st.insertRun(db, &run3); err != nil {
		t.Fatalf("inserting run3: %v", err)
	}
	if err = st.insertRun(db, &runRow{Repo: storeTestRepoB, SegmentID: first.ID, GitHubRunID: 9999, RunAttempt: 1}); err == nil {
		t.Error("inserting a run with the wrong segment repo succeeded, want an error")
	}
	if err = st.insertRun(db, &runRow{Repo: storeTestRepoA, SegmentID: 99999, GitHubRunID: 9998, RunAttempt: 1}); err == nil {
		t.Error("inserting a run for a missing segment succeeded, want an error")
	}

	runs, err := st.runsForSegment(db, storeTestRepoA, first.ID)
	if err != nil {
		t.Fatalf("runsForSegment: %v", err)
	}
	if len(runs) != 2 || runs[0].ID != run1.ID || runs[1].ID != run2.ID {
		t.Fatalf("runsForSegment = %+v, want ids %d and %d", runs, run1.ID, run2.ID)
	}
	if runs[0].GitHubRunID != 9001 || runs[0].RunAttempt != 1 || runs[0].Verdict != "passed" || runs[0].DemandJSON != `{"hosted":1}` {
		t.Errorf("run1 fields = %+v", runs[0])
	}
	if runs[0].FailedJobs != `["unit"]` || runs[0].FailedTests != `["TestOne"]` {
		t.Errorf("run1 failed columns = %q/%q, want [\"unit\"]/[\"TestOne\"]", runs[0].FailedJobs, runs[0].FailedTests)
	}
	if runs[0].Started == nil || !runs[0].Started.Equal(started) || runs[0].Started.Location() != time.UTC {
		t.Errorf("run started = %v, want %v in UTC", runs[0].Started, started)
	}
	if empty, emptyErr := st.runsForSegment(db, storeTestRepoA, 9999); emptyErr != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("runsForSegment(missing) = %#v, err=%v, want non-nil empty slice", empty, emptyErr)
	}
	if cross, crossErr := st.runsForSegment(db, storeTestRepoB, first.ID); crossErr != nil || cross == nil || len(cross) != 0 {
		t.Fatalf("cross-repo runsForSegment = %#v, err=%v, want non-nil empty slice", cross, crossErr)
	}

	pending := actionRow{
		Repo:    storeTestRepoA,
		Target:  "main",
		Kind:    actionKindCloseCheckRequest,
		Intent:  `{"number":101,"branch":"train/main/1","head":"abc"}`,
		Status:  string(actionPending),
		Created: accepted,
	}
	pendingID, err := st.insertAction(db, pending)
	if err != nil {
		t.Fatalf("insertAction pending: %v", err)
	}
	if pendingID == 0 {
		t.Error("insertAction pending returned zero ID")
	}
	done := pending
	done.Kind = actionKindCancelRun
	done.Intent = `{"run_id":9001,"segment_id":1}`
	done.Status = string(actionDone)
	done.Created = accepted.Add(time.Minute)
	done.Finished = &finished
	doneID, err := st.insertAction(db, done)
	if err != nil {
		t.Fatalf("insertAction done: %v", err)
	}
	if doneID == 0 || doneID == pendingID {
		t.Errorf("insertAction done returned ID %d, want new non-zero ID distinct from %d", doneID, pendingID)
	}
	var actions []actionRow
	if err = db.Order("id ASC").Find(&actions).Error; err != nil {
		t.Fatalf("reading actions: %v", err)
	}
	if len(actions) != 2 {
		t.Fatalf("actions count = %d, want 2", len(actions))
	}
	if actions[0].ID != pendingID || actions[1].ID != doneID {
		t.Errorf("action row IDs = [%d %d], want [%d %d]", actions[0].ID, actions[1].ID, pendingID, doneID)
	}
	if actions[0].Status != string(actionPending) || actions[0].Intent != pending.Intent || actions[0].Finished != nil {
		t.Errorf("pending action = %+v", actions[0])
	}
	if actions[0].Created.Location() != time.UTC || !actions[0].Created.Equal(accepted) {
		t.Errorf("pending action created = %v, want %v in UTC", actions[0].Created, accepted)
	}
	if actions[1].Status != string(actionDone) || actions[1].Finished == nil || !actions[1].Finished.Equal(finished) || actions[1].Finished.Location() != time.UTC {
		t.Errorf("done action = %+v, want finished %v in UTC", actions[1], finished)
	}
}

// TestStoreSegmentProjectIsolation checks open segment listing, branch uniqueness and segment ownership per project.
func TestStoreSegmentProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	first := storeTestSegmentRow(storeTestRepoA, "main", "train/shared/1")
	if err := st.insertSegment(db, &first); err != nil {
		t.Fatalf("insertSegment first: %v", err)
	}
	sameBranchOtherTarget := storeTestSegmentRow(storeTestRepoA, "integ", "train/shared/1")
	if err := st.insertSegment(db, &sameBranchOtherTarget); err == nil {
		t.Fatal("inserting the same open branch for another target succeeded, want a unique index error")
	}
	sameBranchOtherRepo := storeTestSegmentRow(storeTestRepoB, "main", "train/shared/1")
	if err := st.insertSegment(db, &sameBranchOtherRepo); err != nil {
		t.Fatalf("inserting the same branch in another repo: %v", err)
	}
	unknownTarget := storeTestSegmentRow(storeTestRepoA, "missing-target", "train/main/unknown")
	if err := st.insertSegment(db, &unknownTarget); err == nil {
		t.Error("inserting a segment for a missing target succeeded, want an error")
	}
	wrongRepo := storeTestSegmentRow("project:3", "main", "train/main/wrong")
	if err := st.insertSegment(db, &wrongRepo); err == nil {
		t.Error("inserting a segment for a missing target repo succeeded, want an error")
	}
	wrongParentRepo := storeTestSegmentRow(storeTestRepoB, "integ", "train/main/wrong-parent")
	if err := st.insertSegment(db, &wrongParentRepo); err == nil {
		t.Error("inserting a segment whose target exists only in another repo succeeded, want an error")
	}

	ended := storeTestBaseTime.Add(time.Hour)
	first.State = "voided"
	first.Ended = &ended
	if err := st.updateSegment(db, first); err != nil {
		t.Fatalf("ending first segment: %v", err)
	}
	reused := storeTestSegmentRow(storeTestRepoA, "integ", "train/shared/1")
	if err := st.insertSegment(db, &reused); err != nil {
		t.Fatalf("reusing ended branch failed: %v", err)
	}
	endedReused := storeTestSegmentRow(storeTestRepoA, "main", "train/shared/1")
	endedReused.ID = 0
	endedReused.Ended = &ended
	if err := st.insertSegment(db, &endedReused); err != nil {
		t.Fatalf("inserting another ended segment for the same branch failed: %v", err)
	}

	openA, err := st.openSegments(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("openSegments A: %v", err)
	}
	if len(openA) != 0 {
		t.Errorf("openSegments A main = %+v, want none (first ended, endedReused ended)", openA)
	}
	openB, err := st.openSegments(db, storeTestRepoB, "main")
	if err != nil {
		t.Fatalf("openSegments B: %v", err)
	}
	if len(openB) != 1 || openB[0].ID != sameBranchOtherRepo.ID || openB[0].Repo != storeTestRepoB {
		t.Errorf("openSegments B = %+v, want only repo B segment %d", openB, sameBranchOtherRepo.ID)
	}
}

// TestStoreRunCascade checks run deletion cascades from segments and stays project scoped.
func TestStoreRunCascade(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
	segA := storeTestSegmentRow(storeTestRepoA, "main", "train/cascade/a")
	segB := storeTestSegmentRow(storeTestRepoB, "main", "train/cascade/b")
	if err := st.insertSegment(db, &segA); err != nil {
		t.Fatalf("insertSegment A: %v", err)
	}
	if err := st.insertSegment(db, &segB); err != nil {
		t.Fatalf("insertSegment B: %v", err)
	}
	runA := runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 7001, RunAttempt: 1}
	runB := runRow{Repo: storeTestRepoB, SegmentID: segB.ID, GitHubRunID: 7002, RunAttempt: 1}
	if err := st.insertRun(db, &runA); err != nil {
		t.Fatalf("insertRun A: %v", err)
	}
	if err := st.insertRun(db, &runB); err != nil {
		t.Fatalf("insertRun B: %v", err)
	}
	if err := db.Table("train_segments").Where("id = ?", segA.ID).Delete(&segmentRow{}).Error; err != nil {
		t.Fatalf("deleting segment A: %v", err)
	}
	runsA, err := st.runsForSegment(db, storeTestRepoA, segA.ID)
	if err != nil || len(runsA) != 0 {
		t.Errorf("runs for deleted segment A = %+v err=%v, want none", runsA, err)
	}
	runsB, err := st.runsForSegment(db, storeTestRepoB, segB.ID)
	if err != nil || len(runsB) != 1 {
		t.Errorf("runs for segment B = %+v err=%v, want one", runsB, err)
	}
}

// TestStoreTransactionRollback checks that rolled-back store transactions leave no partial writes.
func TestStoreTransactionRollback(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	baseline := storeTestSegmentRow(storeTestRepoA, "main", "train/main/base")
	if err := st.insertSegment(db, &baseline); err != nil {
		t.Fatalf("insertSegment baseline: %v", err)
	}
	rollbackErr := errors.New("rollback sentinel")
	var transientSegmentID int64
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := st.createTarget(tx, storeTestTargetRow(storeTestRepoA, "integ")); err != nil {
			return err
		}
		transient := storeTestSegmentRow(storeTestRepoA, "main", "train/main/transient")
		if err := st.insertSegment(tx, &transient); err != nil {
			return err
		}
		transientSegmentID = transient.ID
		if _, err := st.insertAction(tx, actionRow{
			Repo: storeTestRepoA, Target: "main", Kind: actionKindCancelRun, Intent: `{}`, Status: string(actionPending), Created: storeTestBaseTime,
		}); err != nil {
			return err
		}
		if _, _, err := st.appendEvents(tx, storeTestRepoA, "main", []EventDraft{{
			Type: "segment_accepted", At: storeTestBaseTime, Payload: map[string]any{"tag": "rolled back"},
		}}); err != nil {
			return err
		}
		changed := baseline
		changed.State = "voided"
		changed.Ended = &storeTestBaseTime
		if err := st.updateSegment(tx, changed); err != nil {
			return err
		}
		target, ok, err := st.targetByKey(tx, storeTestRepoA, "main")
		if err != nil || !ok {
			return errors.New("baseline target missing inside transaction")
		}
		target.NextBase = "rolled-back"
		if err := st.updateTarget(tx, target); err != nil {
			return err
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("transaction error = %v, want %v", err, rollbackErr)
	}

	if _, found, foundErr := st.targetByKey(db, storeTestRepoA, "integ"); foundErr != nil || found {
		t.Errorf("rolled-back target exists: ok=%v err=%v", found, foundErr)
	}
	if _, found, foundErr := st.segmentByID(db, storeTestRepoA, transientSegmentID); foundErr != nil || found {
		t.Errorf("rolled-back segment %d exists: ok=%v err=%v", transientSegmentID, found, foundErr)
	}
	after, _, err := st.segmentByID(db, storeTestRepoA, baseline.ID)
	if err != nil {
		t.Fatalf("segmentByID baseline: %v", err)
	}
	if after.State != "accepted" || after.Ended != nil {
		t.Errorf("baseline segment changed by rolled-back transaction: %+v", after)
	}
	target, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey after rollback: %v", err)
	}
	if target.NextBase != "1111111111111111111111111111111111111111" {
		t.Errorf("target next_base = %q after rollback, want the original value", target.NextBase)
	}
	if target.LastCursor != 0 {
		t.Errorf("target last_cursor = %d after rollback, want 0", target.LastCursor)
	}
	var actionCount, eventCount int64
	if countErr := db.Raw("SELECT COUNT(*) FROM train_actions").Row().Scan(&actionCount); countErr != nil {
		t.Fatalf("counting actions: %v", countErr)
	}
	if countErr := db.Raw("SELECT COUNT(*) FROM train_events").Row().Scan(&eventCount); countErr != nil {
		t.Fatalf("counting events: %v", countErr)
	}
	if actionCount != 0 || eventCount != 0 {
		t.Errorf("after rollback actions=%d events=%d, want 0 and 0", actionCount, eventCount)
	}
}

// TestStoreUniqueConstraints checks project-scoped unique indexes for targets, segments and runs.
func TestStoreUniqueConstraints(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	segA := storeTestSegmentRow(storeTestRepoA, "main", "train/unique/a")
	if err := st.insertSegment(db, &segA); err != nil {
		t.Fatalf("insertSegment A: %v", err)
	}
	segB := storeTestSegmentRow(storeTestRepoB, "main", "train/unique/b")
	if err := st.insertSegment(db, &segB); err != nil {
		t.Fatalf("insertSegment B: %v", err)
	}

	runA := runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 8001, RunAttempt: 1}
	if err := st.insertRun(db, &runA); err != nil {
		t.Fatalf("inserting run A: %v", err)
	}
	if err := st.insertRun(db, &runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 8001, RunAttempt: 1}); err == nil {
		t.Error("inserting a duplicate (repo, github_run_id, run_attempt) in the same repo succeeded, want a unique error")
	}
	if err := st.insertRun(db, &runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 8001, RunAttempt: 2}); err != nil {
		t.Errorf("inserting the same github_run_id with a new attempt: %v", err)
	}
	if err := st.insertRun(db, &runRow{Repo: storeTestRepoA, SegmentID: segA.ID, GitHubRunID: 8002, RunAttempt: 1}); err != nil {
		t.Errorf("inserting a different github_run_id with the same attempt: %v", err)
	}
	if err := st.insertRun(db, &runRow{Repo: storeTestRepoB, SegmentID: segB.ID, GitHubRunID: 8001, RunAttempt: 1}); err != nil {
		t.Errorf("inserting the same github_run_id in another repo: %v", err)
	}
}

// TestStoreEmptyRepoRejected checks that an empty project key is rejected on every store operation.
func TestStoreEmptyRepoRejected(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	if err := st.createTarget(db, storeTestTargetRow("", "main")); err == nil {
		t.Error("createTarget with empty repo succeeded, want an error")
	}
	if err := st.createTarget(db, storeTestTargetRow(storeTestRepoA, "main")); err != nil {
		t.Fatalf("createTarget seed: %v", err)
	}
	seed := storeTestSegmentRow(storeTestRepoA, "main", "train/empty/seed")
	if err := st.insertSegment(db, &seed); err != nil {
		t.Fatalf("insertSegment seed: %v", err)
	}
	if _, ok, err := st.targetByKey(db, "", "main"); err == nil || ok {
		t.Errorf("targetByKey empty repo: ok=%v err=%v, want error", ok, err)
	}
	if _, err := st.listTargets(db, ""); err == nil {
		t.Error("listTargets empty repo succeeded, want an error")
	}
	if err := st.updateTarget(db, storeTestTargetRow("", "main")); err == nil {
		t.Error("updateTarget empty repo succeeded, want an error")
	}
	if err := st.updateTargetColumns(db, "", "main", map[string]any{"updated": storeTestBaseTime}); err == nil {
		t.Error("updateTargetColumns empty repo succeeded, want an error")
	}
	if _, err := st.openSegments(db, "", "main"); err == nil {
		t.Error("openSegments empty repo succeeded, want an error")
	}
	if _, _, err := st.segmentByID(db, "", seed.ID); err == nil {
		t.Error("segmentByID empty repo succeeded, want an error")
	}
	emptySeg := storeTestSegmentRow("", "main", "train/empty/seg")
	if err := st.insertSegment(db, &emptySeg); err == nil {
		t.Error("insertSegment empty repo succeeded, want an error")
	}
	emptyUpdate := seed
	emptyUpdate.Repo = ""
	if err := st.updateSegment(db, emptyUpdate); err == nil {
		t.Error("updateSegment empty repo succeeded, want an error")
	}
	emptyRun := runRow{Repo: "", SegmentID: seed.ID, GitHubRunID: 1, RunAttempt: 1}
	if err := st.insertRun(db, &emptyRun); err == nil {
		t.Error("insertRun empty repo succeeded, want an error")
	}
	if _, err := st.runsForSegment(db, "", seed.ID); err == nil {
		t.Error("runsForSegment empty repo succeeded, want an error")
	}
	if _, err := st.insertAction(db, actionRow{Repo: "", Target: "main", Kind: actionKindLand, Intent: "{}", Status: string(actionPending), Created: storeTestBaseTime}); err == nil {
		t.Error("insertAction empty repo succeeded, want an error")
	}
	if _, _, err := st.appendEvents(db, "", "main", []EventDraft{{Type: "target_paused", At: storeTestBaseTime}}); err == nil {
		t.Error("appendEvents empty repo succeeded, want an error")
	}
	if _, err := st.eventsAfter(db, "", "main", 0, 0, 0); err == nil {
		t.Error("eventsAfter empty repo succeeded, want an error")
	}
	if _, _, err := st.eventBounds(db, "", "main"); err == nil {
		t.Error("eventBounds empty repo succeeded, want an error")
	}
	if err := st.deleteEventsThrough(db, "", "main", 1); err == nil {
		t.Error("deleteEventsThrough empty repo succeeded, want an error")
	}
	if err := st.deleteEventsForTarget(db, "", "main"); err == nil {
		t.Error("deleteEventsForTarget empty repo succeeded, want an error")
	}
}

// TestStoreConcurrentTargetUpdates checks concurrent target updates do not overwrite unrelated columns and preserve cursors.
func TestStoreConcurrentTargetUpdates(t *testing.T) {
	db := newWALStoreTestDB(t)
	st := newStore(db)
	storeTestRequireMultiConnectionPool(t, db)

	targets := []string{"main", "integ"}
	for _, target := range targets {
		storeTestSeedTarget(t, db, st, storeTestRepoA, target)
	}
	const eventCount = 5
	const updateCount = 5
	type finalState struct {
		nextBase string
		paused   bool
		updated  time.Time
	}
	finals := map[string]finalState{
		"main":  {nextBase: "main-final", paused: true, updated: storeTestBaseTime.Add(updateCount * time.Minute)},
		"integ": {nextBase: "integ-final", paused: false, updated: storeTestBaseTime.Add(updateCount * time.Minute)},
	}
	errs := make(chan error, len(targets)*2*(eventCount+updateCount))
	var wg sync.WaitGroup
	for _, target := range targets {
		want := finals[target]
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			for i := 0; i < eventCount; i++ {
				_, _, err := st.appendEvents(db, storeTestRepoA, target, []EventDraft{{
					Type:    "segment_accepted",
					At:      storeTestBaseTime.Add(time.Duration(i) * time.Second),
					Payload: map[string]any{"tag": fmt.Sprintf("%s-event-%d", target, i)},
				}})
				if err != nil {
					errs <- fmt.Errorf("append %s event %d: %w", target, i, err)
					return
				}
			}
		}(target)
		wg.Add(1)
		go func(target string, want finalState) {
			defer wg.Done()
			for i := 0; i < updateCount; i++ {
				row, ok, err := st.targetByKey(db, storeTestRepoA, target)
				if err != nil || !ok {
					errs <- fmt.Errorf("reading target %s for update %d: ok=%v err=%w", target, i, ok, err)
					return
				}
				row.NextBase = fmt.Sprintf("%s-base-%d", target, i)
				row.Paused = i%2 == 0
				row.PausedReason = fmt.Sprintf("%s-reason-%d", target, i)
				row.Updated = storeTestBaseTime.Add(time.Duration(i+1) * time.Minute)
				if i == updateCount-1 {
					row.NextBase = want.nextBase
					row.Paused = want.paused
					row.PausedReason = target + "-final-reason"
					row.Updated = want.updated
				}
				if err := st.updateTarget(db, row); err != nil {
					errs <- fmt.Errorf("updating target %s iteration %d: %w", target, i, err)
					return
				}
			}
		}(target, want)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent store write: %v", err)
	}

	for _, target := range targets {
		want := finals[target]
		events, err := st.eventsAfter(db, storeTestRepoA, target, 0, 0, 0)
		if err != nil {
			t.Fatalf("eventsAfter %s: %v", target, err)
		}
		if len(events) != eventCount {
			t.Errorf("events for %s = %d, want %d", target, len(events), eventCount)
		}
		ids := storeTestEventIDs(t, events)
		row, ok, err := st.targetByKey(db, storeTestRepoA, target)
		if err != nil || !ok {
			t.Fatalf("targetByKey %s: ok=%v err=%v", target, ok, err)
		}
		if row.NextBase != want.nextBase || row.Paused != want.paused || row.PausedReason != target+"-final-reason" {
			t.Errorf("target %s fields = next_base %q paused %v reason %q, want %q %v %q",
				target, row.NextBase, row.Paused, row.PausedReason, want.nextBase, want.paused, target+"-final-reason")
		}
		if !row.Updated.Equal(want.updated) {
			t.Errorf("target %s updated = %v, want %v", target, row.Updated, want.updated)
		}
		if len(ids) == 0 || row.LastCursor != ids[len(ids)-1] {
			t.Errorf("target %s last_cursor = %d, want last event id %d", target, row.LastCursor, ids[len(ids)-1])
		}
	}
}
