package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func voidPrimitiveSeedTarget(t *testing.T, db *gorm.DB, st *store, repo, target, head string) targetRow {
	t.Helper()
	row := targetRow{
		Repo:           repo,
		Target:         target,
		TargetHead:     head,
		NextBase:       head,
		LastLandedHead: head,
		Updated:        storeTestBaseTime,
	}
	if err := st.createTarget(db, row); err != nil {
		t.Fatalf("creating target %s/%s: %v", repo, target, err)
	}
	return row
}

func voidPrimitiveSegment(repo, target, branch, head, state string) segmentRow {
	row := storeTestSegmentRow(repo, target, branch)
	row.Head = head
	row.State = state
	return row
}

func voidPrimitiveInsertSegment(t *testing.T, db *gorm.DB, st *store, row segmentRow) segmentRow {
	t.Helper()
	if err := st.insertSegment(db, &row); err != nil {
		t.Fatalf("inserting segment %s: %v", row.Branch, err)
	}
	return row
}

func voidPrimitiveInsertRun(t *testing.T, db *gorm.DB, st *store, repo string, row runRow) runRow {
	t.Helper()
	row.Repo = repo
	if err := st.insertRun(db, &row); err != nil {
		t.Fatalf("inserting run %d: %v", row.GitHubRunID, err)
	}
	return row
}

func voidPrimitiveVoid(t *testing.T, db *gorm.DB, st *store, repo string, req voidRequest) (voidOutcome, []Event, int64, error) {
	t.Helper()
	var outcome voidOutcome
	var events []Event
	var cursor int64
	err := db.Transaction(func(tx *gorm.DB) error {
		batch := &eventBatch{}
		var err error
		outcome, err = voidSegmentsTx(context.Background(), tx, st, repo, batch, req)
		if err != nil {
			return err
		}
		events, cursor, err = st.appendEvents(tx, repo, req.Target.Target, batch.drafts)
		return err
	})
	return outcome, events, cursor, err
}

func voidPrimitiveStoredPayloads(t *testing.T, db *gorm.DB, repo, target string) []map[string]any {
	t.Helper()
	var rows []eventRow
	if err := db.Table("train_events").
		Where("repo = ? AND target = ?", repo, target).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("reading stored events: %v", err)
	}
	payloads := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var fields map[string]any
		if err := json.Unmarshal([]byte(row.Payload), &fields); err != nil {
			t.Fatalf("decoding stored payload for event %d: %v", row.ID, err)
		}
		payloads = append(payloads, fields)
	}
	return payloads
}

func voidPrimitiveCount(t *testing.T, db *gorm.DB, table, query string, args ...any) int64 {
	t.Helper()
	handle := db.Table(table)
	if query != "" {
		handle = handle.Where(query, args...)
	}
	var count int64
	if err := handle.Count(&count).Error; err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return count
}

func TestQueueNextBaseAndPosition(t *testing.T) {
	target := targetRow{TargetHead: "target-head", LastLandedHead: "landed-head"}
	cases := []struct {
		name string
		open []segmentRow
		want string
	}{
		{"empty queue", nil, "target-head"},
		{"single segment", []segmentRow{{ID: 5, Head: "head-5"}}, "head-5"},
		{"multiple segments", []segmentRow{{ID: 5, Head: "head-5"}, {ID: 8, Head: "head-8"}, {ID: 10, Head: "head-10"}}, "head-10"},
		{"unsorted input", []segmentRow{{ID: 10, Head: "head-10"}, {ID: 5, Head: "head-5"}, {ID: 8, Head: "head-8"}}, "head-10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextBaseFor(target, tc.open); got != tc.want {
				t.Errorf("nextBaseFor(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}

	open := []segmentRow{{ID: 4, Head: "head-4"}, {ID: 9, Head: "head-9"}, {ID: 15, Head: "head-15"}}
	positions := []struct {
		id   int64
		want int
	}{
		{4, 1},
		{9, 2},
		{15, 3},
		{5, 0},
		{99, 0},
	}
	for _, tc := range positions {
		if got := openPosition(open, tc.id); got != tc.want {
			t.Errorf("openPosition(open, %d) = %d, want %d", tc.id, got, tc.want)
		}
	}
	if got := openPosition(nil, 1); got != 0 {
		t.Errorf("openPosition(empty, 1) = %d, want 0", got)
	}
}

func TestVoidPrimitiveCascade(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	target := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")
	seg1 := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/1", "head-1", "accepted"))
	seg2 := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/2", "head-2", "checking"))
	seg3 := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/3", "head-3", "passed"))
	seg4 := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/4", "head-4", "failed"))
	voidedAt := storeTestBaseTime.Add(5 * time.Minute)
	req := voidRequest{
		Target:        target,
		FromID:        seg2.ID,
		VoidedAt:      voidedAt,
		TargetReason:  "cancelled",
		NextReason:    "superseded",
		ReasonDetail:  "target moved; rebuilding",
		By:            "engineer/session-b",
		FinalNextBase: seg1.Head,
		Why:           "target moved; rebuilding",
	}
	outcome, events, cursor, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("voidSegmentsTx: %v", err)
	}
	wantIDs := []int64{seg2.ID, seg3.ID, seg4.ID}
	if !reflect.DeepEqual(outcome.VoidedSegments, wantIDs) {
		t.Errorf("voided segments = %v, want %v", outcome.VoidedSegments, wantIDs)
	}
	if outcome.NextBase != seg1.Head {
		t.Errorf("outcome next_base = %q, want %q", outcome.NextBase, seg1.Head)
	}
	if len(outcome.ActionIDs) != 0 {
		t.Errorf("outcome action IDs = %v, want none", outcome.ActionIDs)
	}
	if len(events) != 3 || cursor != 3 {
		t.Fatalf("events = %d cursor = %d, want 3 and 3", len(events), cursor)
	}
	if ids := storeTestEventIDs(t, events); !reflect.DeepEqual(ids, []int64{1, 2, 3}) {
		t.Errorf("event ids = %v, want [1 2 3]", ids)
	}

	segments := []segmentRow{seg2, seg3, seg4}
	reasons := []string{"cancelled", "superseded", "superseded"}
	for i, event := range events {
		segment := segments[i]
		if event.Type != "segment_voided" || event.Target != "main" || event.SchemaVersion != 1 {
			t.Errorf("event %d header = %+v", i, event)
		}
		if event.SegmentID != segment.ID || event.Branch != segment.Branch || event.Head != segment.Head {
			t.Errorf("event %d locator = %+v, want segment %+v", i, event, segment)
		}
		if event.Reason != reasons[i] || event.ReasonDetail != req.ReasonDetail || event.By != req.By {
			t.Errorf("event %d reason/detail/by = %q/%q/%q, want %q/%q/%q", i, event.Reason, event.ReasonDetail, event.By, reasons[i], req.ReasonDetail, req.By)
		}
		if event.NextBase != seg1.Head {
			t.Errorf("event %d next_base = %q, want %q", i, event.NextBase, seg1.Head)
		}
		if !event.At.Equal(voidedAt) {
			t.Errorf("event %d at = %v, want %v", i, event.At, voidedAt)
		}
	}

	payloads := voidPrimitiveStoredPayloads(t, db, storeTestRepoA, "main")
	if len(payloads) != 3 {
		t.Fatalf("stored payloads = %d, want 3", len(payloads))
	}
	wantKeys := []string{"branch", "by", "head", "next_base", "reason", "reason_detail", "schema_version", "segment_id", "target"}
	for i, payload := range payloads {
		for _, key := range wantKeys {
			if _, ok := payload[key]; !ok {
				t.Errorf("payload %d is missing key %q: %v", i, key, payload)
			}
		}
		segment := segments[i]
		if payload["target"] != "main" || payload["schema_version"] != float64(1) {
			t.Errorf("payload %d header = %v", i, payload)
		}
		if payload["segment_id"] != float64(segment.ID) || payload["branch"] != segment.Branch || payload["head"] != segment.Head {
			t.Errorf("payload %d locator = %v, want segment %+v", i, payload, segment)
		}
		if payload["reason"] != reasons[i] || payload["reason_detail"] != req.ReasonDetail || payload["by"] != req.By || payload["next_base"] != seg1.Head {
			t.Errorf("payload %d fields = %v", i, payload)
		}
	}

	gotTarget, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil || !ok {
		t.Fatalf("targetByKey: ok=%v err=%v", ok, err)
	}
	if gotTarget.NextBase != seg1.Head {
		t.Errorf("target next_base = %q, want %q", gotTarget.NextBase, seg1.Head)
	}
	if gotTarget.TargetHead != "head-0" || gotTarget.LastCursor != cursor {
		t.Errorf("target head/cursor = %q/%d, want head-0/%d", gotTarget.TargetHead, gotTarget.LastCursor, cursor)
	}

	open, err := st.openSegments(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("openSegments: %v", err)
	}
	if len(open) != 1 || open[0].ID != seg1.ID || open[0].State != "accepted" || open[0].Ended != nil || open[0].Why != "" {
		t.Errorf("open segments after cascade = %+v, want only unchanged segment %d", open, seg1.ID)
	}
	for i, original := range segments {
		got, ok, err := st.segmentByID(db, storeTestRepoA, original.ID)
		if err != nil || !ok {
			t.Fatalf("segmentByID(%d): ok=%v err=%v", original.ID, ok, err)
		}
		if got.State != "voided" || got.Why != req.Why {
			t.Errorf("voided segment %d state/why = %q/%q, want voided/%q", i, got.State, got.Why, req.Why)
		}
		if got.Ended == nil || !got.Ended.Equal(voidedAt) || got.Ended.Location() != time.UTC {
			t.Errorf("voided segment %d ended = %v, want %v in UTC", i, got.Ended, voidedAt)
		}
		if got.Branch != original.Branch || got.Base != original.Base || got.Head != original.Head || got.Kind != original.Kind || got.RequestedBy != original.RequestedBy {
			t.Errorf("voided segment %d lost immutable fields: got %+v want %+v", i, got, original)
		}
		if !got.AcceptedAt.Equal(original.AcceptedAt) {
			t.Errorf("voided segment %d accepted_at = %v, want %v", i, got.AcceptedAt, original.AcceptedAt)
		}
	}
}

func TestVoidPrimitiveAutomaticPath(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	target := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")
	seg1 := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/1", "head-1", "accepted"))
	seg2 := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/2", "head-2", "accepted"))
	voidedAt := storeTestBaseTime.Add(10 * time.Minute)
	req := voidRequest{
		Target:        target,
		FromID:        seg1.ID,
		VoidedAt:      voidedAt,
		TargetReason:  "target_changed",
		NextReason:    "",
		ReasonDetail:  "",
		By:            "",
		FinalNextBase: "new-target-head",
		Why:           "",
	}
	outcome, events, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("voidSegmentsTx automatic: %v", err)
	}
	wantIDs := []int64{seg1.ID, seg2.ID}
	if !reflect.DeepEqual(outcome.VoidedSegments, wantIDs) {
		t.Errorf("voided segments = %v, want %v", outcome.VoidedSegments, wantIDs)
	}
	if outcome.NextBase != "new-target-head" {
		t.Errorf("outcome next_base = %q, want new-target-head", outcome.NextBase)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	for i, event := range events {
		if event.Reason != "target_changed" || event.By != "system" || event.ReasonDetail != "" || event.NextBase != "new-target-head" {
			t.Errorf("event %d = reason %q by %q detail %q next_base %q", i, event.Reason, event.By, event.ReasonDetail, event.NextBase)
		}
	}
	payloads := voidPrimitiveStoredPayloads(t, db, storeTestRepoA, "main")
	if len(payloads) != 2 {
		t.Fatalf("stored payloads = %d, want 2", len(payloads))
	}
	for i, payload := range payloads {
		if _, ok := payload["reason_detail"]; !ok {
			t.Errorf("payload %d is missing reason_detail: %v", i, payload)
		}
		if payload["reason_detail"] != "" || payload["by"] != "system" || payload["next_base"] != "new-target-head" {
			t.Errorf("payload %d = %v", i, payload)
		}
	}
	open, err := st.openSegments(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("openSegments: %v", err)
	}
	if len(open) != 0 {
		t.Errorf("open segments after voiding all = %+v, want none", open)
	}
	gotTarget, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey: %v", err)
	}
	if gotTarget.NextBase != "new-target-head" {
		t.Errorf("target next_base = %q, want new-target-head", gotTarget.NextBase)
	}
	if actions := voidPrimitiveCount(t, db, "train_actions", ""); actions != 0 {
		t.Errorf("actions = %d for segments without checks, want 0", actions)
	}
}

func TestVoidPrimitiveActions(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	target := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")

	segA := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/a", "head-a", "accepted"))
	rowB := voidPrimitiveSegment(storeTestRepoA, "main", "train/main/b", "head-b", "checking")
	prB := 101
	rowB.CheckPR = &prB
	segB := voidPrimitiveInsertSegment(t, db, st, rowB)
	rowC := voidPrimitiveSegment(storeTestRepoA, "main", "train/main/c", "head-c", "passed")
	prC := 202
	rowC.CheckPR = &prC
	segC := voidPrimitiveInsertSegment(t, db, st, rowC)
	segD := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/d", "head-d", "failed"))
	segE := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/e", "head-e", "accepted"))

	endedAt := storeTestBaseTime.Add(2 * time.Minute)
	voidPrimitiveInsertRun(t, db, st, storeTestRepoA, runRow{SegmentID: segB.ID, GitHubRunID: 9000, RunAttempt: 1, URL: "https://example.test/runs/9000", Ended: &endedAt, Verdict: "passed"})
	voidPrimitiveInsertRun(t, db, st, storeTestRepoA, runRow{SegmentID: segB.ID, GitHubRunID: 9001, RunAttempt: 1, URL: "https://example.test/runs/9001"})
	voidPrimitiveInsertRun(t, db, st, storeTestRepoA, runRow{SegmentID: segB.ID, GitHubRunID: 9002, RunAttempt: 1, URL: "https://example.test/runs/9002"})
	voidPrimitiveInsertRun(t, db, st, storeTestRepoA, runRow{SegmentID: segC.ID, GitHubRunID: 9003, RunAttempt: 1, URL: "https://example.test/runs/9003", Ended: &endedAt, Verdict: "passed"})
	voidPrimitiveInsertRun(t, db, st, storeTestRepoA, runRow{SegmentID: segD.ID, GitHubRunID: 9004, RunAttempt: 1, URL: "https://example.test/runs/9004"})

	voidedAt := storeTestBaseTime.Add(15 * time.Minute)
	req := voidRequest{
		Target:        target,
		FromID:        segA.ID,
		VoidedAt:      voidedAt,
		TargetReason:  "cancelled",
		NextReason:    "superseded",
		ReasonDetail:  "withdrawing the segment",
		By:            "engineer/session-a",
		FinalNextBase: target.TargetHead,
		Why:           "withdrawing the segment",
	}
	outcome, _, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("voidSegmentsTx actions: %v", err)
	}
	wantVoided := []int64{segA.ID, segB.ID, segC.ID, segD.ID, segE.ID}
	if !reflect.DeepEqual(outcome.VoidedSegments, wantVoided) {
		t.Errorf("voided segments = %v, want %v", outcome.VoidedSegments, wantVoided)
	}

	var actions []actionRow
	if err := db.Table("train_actions").Order("id ASC").Find(&actions).Error; err != nil {
		t.Fatalf("reading actions: %v", err)
	}
	type expectedAction struct {
		kind   string
		intent string
	}
	want := []expectedAction{
		{actionKindCloseCheckRequest, `{"number":101,"branch":"train/main/b","head":"head-b"}`},
		{actionKindCancelRun, fmt.Sprintf(`{"run_id":9001,"segment_id":%d}`, segB.ID)},
		{actionKindCancelRun, fmt.Sprintf(`{"run_id":9002,"segment_id":%d}`, segB.ID)},
		{actionKindCloseCheckRequest, `{"number":202,"branch":"train/main/c","head":"head-c"}`},
		{actionKindCancelRun, fmt.Sprintf(`{"run_id":9004,"segment_id":%d}`, segD.ID)},
	}
	if len(actions) != len(want) {
		t.Fatalf("actions = %d (%+v), want %d", len(actions), actions, len(want))
	}
	wantActionIDs := make([]int64, 0, len(actions))
	for _, action := range actions {
		wantActionIDs = append(wantActionIDs, action.ID)
	}
	if !reflect.DeepEqual(outcome.ActionIDs, wantActionIDs) {
		t.Errorf("outcome action IDs = %v, want %v", outcome.ActionIDs, wantActionIDs)
	}
	for i, action := range actions {
		if action.Kind != want[i].kind || action.Intent != want[i].intent {
			t.Errorf("action %d = kind %q intent %q, want kind %q intent %q", i, action.Kind, action.Intent, want[i].kind, want[i].intent)
		}
		if action.Repo != storeTestRepoA || action.Target != "main" {
			t.Errorf("action %d target = %s/%s, want %s/main", i, action.Repo, action.Target, storeTestRepoA)
		}
		if action.Status != string(actionPending) || action.Result != "" || action.Finished != nil {
			t.Errorf("action %d status/result/finished = %q/%q/%v, want pending/\"\"/nil", i, action.Status, action.Result, action.Finished)
		}
		if !action.Created.Equal(voidedAt) || action.Created.Location() != time.UTC {
			t.Errorf("action %d created = %v, want %v in UTC", i, action.Created, voidedAt)
		}
	}
	if count := voidPrimitiveCount(t, db, "train_actions", "kind = ?", actionKindDeleteBranch); count != 0 {
		t.Errorf("delete_branch actions = %d, want 0", count)
	}
}

func TestVoidPrimitiveNoDuplicateVoid(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	target := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")
	row := voidPrimitiveSegment(storeTestRepoA, "main", "train/main/1", "head-1", "checking")
	pr := 101
	row.CheckPR = &pr
	seg := voidPrimitiveInsertSegment(t, db, st, row)
	voidPrimitiveInsertRun(t, db, st, storeTestRepoA, runRow{SegmentID: seg.ID, GitHubRunID: 9300, RunAttempt: 1})
	voidedAt := storeTestBaseTime.Add(3 * time.Minute)
	req := voidRequest{
		Target:        target,
		FromID:        seg.ID,
		VoidedAt:      voidedAt,
		TargetReason:  "cancelled",
		NextReason:    "superseded",
		ReasonDetail:  "cancel",
		By:            "engineer/session-a",
		FinalNextBase: target.TargetHead,
		Why:           "cancel",
	}
	first, firstEvents, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("first void: %v", err)
	}
	if !reflect.DeepEqual(first.VoidedSegments, []int64{seg.ID}) || len(firstEvents) != 1 || len(first.ActionIDs) != 2 {
		t.Fatalf("first void = outcome %+v events %d actions %d, want one segment, one event, two actions", first, len(firstEvents), len(first.ActionIDs))
	}
	second, secondEvents, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("second void: %v", err)
	}
	if len(second.VoidedSegments) != 0 || len(second.ActionIDs) != 0 {
		t.Errorf("second void = segments %v actions %v, want none", second.VoidedSegments, second.ActionIDs)
	}
	if len(secondEvents) != 0 {
		t.Errorf("second void events = %d, want 0", len(secondEvents))
	}
	if got := voidPrimitiveCount(t, db, "train_events", "repo = ? AND target = ?", storeTestRepoA, "main"); got != 1 {
		t.Errorf("events after repeat void = %d, want 1", got)
	}
	if got := voidPrimitiveCount(t, db, "train_actions", "repo = ? AND target = ?", storeTestRepoA, "main"); got != 2 {
		t.Errorf("actions after repeat void = %d, want 2", got)
	}
}

func TestVoidPrimitiveProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	targetA := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")
	targetB := voidPrimitiveSeedTarget(t, db, st, storeTestRepoB, "main", "head-0")
	rowA := voidPrimitiveSegment(storeTestRepoA, "main", "train/main/a", "head-a", "checking")
	prA := 11
	rowA.CheckPR = &prA
	segA := voidPrimitiveInsertSegment(t, db, st, rowA)
	voidPrimitiveInsertRun(t, db, st, storeTestRepoA, runRow{SegmentID: segA.ID, GitHubRunID: 7001, RunAttempt: 1})
	rowB := voidPrimitiveSegment(storeTestRepoB, "main", "train/main/b", "head-b", "checking")
	prB := 22
	rowB.CheckPR = &prB
	segB := voidPrimitiveInsertSegment(t, db, st, rowB)
	voidPrimitiveInsertRun(t, db, st, storeTestRepoB, runRow{SegmentID: segB.ID, GitHubRunID: 7002, RunAttempt: 1})

	req := voidRequest{
		Target:        targetA,
		FromID:        segA.ID,
		VoidedAt:      storeTestBaseTime.Add(4 * time.Minute),
		TargetReason:  "cancelled",
		NextReason:    "superseded",
		ReasonDetail:  "project A only",
		By:            "engineer/session-a",
		FinalNextBase: targetA.TargetHead,
		Why:           "cancel",
	}
	outcome, events, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("void repo A: %v", err)
	}
	if !reflect.DeepEqual(outcome.VoidedSegments, []int64{segA.ID}) || len(events) != 1 || len(outcome.ActionIDs) != 2 {
		t.Fatalf("repo A void = outcome %+v events %d, want segment %d with two actions", outcome, len(events), segA.ID)
	}

	gotA, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil || !ok {
		t.Fatalf("target A: ok=%v err=%v", ok, err)
	}
	if gotA.LastCursor != 1 {
		t.Errorf("target A cursor = %d, want 1", gotA.LastCursor)
	}
	gotB, ok, err := st.targetByKey(db, storeTestRepoB, "main")
	if err != nil || !ok {
		t.Fatalf("target B: ok=%v err=%v", ok, err)
	}
	if gotB.NextBase != targetB.NextBase || gotB.LastCursor != 0 {
		t.Errorf("target B next_base/cursor = %q/%d, want %q/0", gotB.NextBase, gotB.LastCursor, targetB.NextBase)
	}

	gotSegB, ok, err := st.segmentByID(db, storeTestRepoB, segB.ID)
	if err != nil || !ok {
		t.Fatalf("segment B: ok=%v err=%v", ok, err)
	}
	if gotSegB.State != "checking" || gotSegB.Ended != nil || gotSegB.Why != "" {
		t.Errorf("segment B changed by repo A void: %+v", gotSegB)
	}
	openB, err := st.openSegments(db, storeTestRepoB, "main")
	if err != nil {
		t.Fatalf("open segments B: %v", err)
	}
	if len(openB) != 1 || openB[0].ID != segB.ID {
		t.Errorf("open segments B = %+v, want segment %d", openB, segB.ID)
	}

	if got := voidPrimitiveCount(t, db, "train_actions", "repo = ?", storeTestRepoA); got != 2 {
		t.Errorf("repo A actions = %d, want 2", got)
	}
	if got := voidPrimitiveCount(t, db, "train_actions", "repo = ?", storeTestRepoB); got != 0 {
		t.Errorf("repo B actions = %d, want 0", got)
	}
	if got := voidPrimitiveCount(t, db, "train_events", "repo = ?", storeTestRepoA); got != 1 {
		t.Errorf("repo A events = %d, want 1", got)
	}
	if got := voidPrimitiveCount(t, db, "train_events", "repo = ?", storeTestRepoB); got != 0 {
		t.Errorf("repo B events = %d, want 0", got)
	}
}

func TestVoidPrimitiveRollback(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	target := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")
	row := voidPrimitiveSegment(storeTestRepoA, "main", "train/main/1", "head-1", "checking")
	pr := 101
	row.CheckPR = &pr
	seg := voidPrimitiveInsertSegment(t, db, st, row)
	voidPrimitiveInsertRun(t, db, st, storeTestRepoA, runRow{SegmentID: seg.ID, GitHubRunID: 9100, RunAttempt: 1})
	req := voidRequest{
		Target:        target,
		FromID:        seg.ID,
		VoidedAt:      storeTestBaseTime.Add(5 * time.Minute),
		TargetReason:  "cancelled",
		NextReason:    "superseded",
		ReasonDetail:  strings.Repeat("x", storeMaxEventBytes+1),
		By:            "engineer/session-b",
		FinalNextBase: target.TargetHead,
		Why:           "oversized",
	}
	if _, _, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req); err == nil {
		t.Fatal("voidSegmentsTx with an oversized event succeeded, want an error")
	}
	gotTarget, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil || !ok {
		t.Fatalf("targetByKey after rollback: ok=%v err=%v", ok, err)
	}
	if gotTarget.NextBase != target.NextBase || gotTarget.LastCursor != 0 {
		t.Errorf("target after rollback next_base/cursor = %q/%d, want %q/0", gotTarget.NextBase, gotTarget.LastCursor, target.NextBase)
	}
	gotSeg, ok, err := st.segmentByID(db, storeTestRepoA, seg.ID)
	if err != nil || !ok {
		t.Fatalf("segmentByID after rollback: ok=%v err=%v", ok, err)
	}
	if gotSeg.State != "checking" || gotSeg.Ended != nil || gotSeg.Why != "" {
		t.Errorf("segment after rollback = %+v, want unchanged checking row", gotSeg)
	}
	if got := voidPrimitiveCount(t, db, "train_actions", ""); got != 0 {
		t.Errorf("actions after rollback = %d, want 0", got)
	}
	if got := voidPrimitiveCount(t, db, "train_events", ""); got != 0 {
		t.Errorf("events after rollback = %d, want 0", got)
	}
}

func TestVoidPrimitiveCallerRollbackAfterAppend(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	target := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")
	seg := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/1", "head-1", "accepted"))
	sentinel := errors.New("rollback after append")
	req := voidRequest{
		Target:        target,
		FromID:        seg.ID,
		VoidedAt:      storeTestBaseTime.Add(6 * time.Minute),
		TargetReason:  "cancelled",
		NextReason:    "superseded",
		ReasonDetail:  "rolled back",
		By:            "engineer/session-b",
		FinalNextBase: target.TargetHead,
		Why:           "rolled back",
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		batch := &eventBatch{}
		if _, err := voidSegmentsTx(context.Background(), tx, st, storeTestRepoA, batch, req); err != nil {
			return err
		}
		if _, _, err := st.appendEvents(tx, storeTestRepoA, "main", batch.drafts); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("transaction error = %v, want %v", err, sentinel)
	}
	gotTarget, _, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil {
		t.Fatalf("targetByKey: %v", err)
	}
	if gotTarget.NextBase != target.NextBase || gotTarget.LastCursor != 0 {
		t.Errorf("target after rollback next_base/cursor = %q/%d, want %q/0", gotTarget.NextBase, gotTarget.LastCursor, target.NextBase)
	}
	gotSeg, ok, err := st.segmentByID(db, storeTestRepoA, seg.ID)
	if err != nil || !ok {
		t.Fatalf("segmentByID: ok=%v err=%v", ok, err)
	}
	if gotSeg.State != "accepted" || gotSeg.Ended != nil || gotSeg.Why != "" {
		t.Errorf("segment after rollback = %+v, want unchanged accepted row", gotSeg)
	}
	if got := voidPrimitiveCount(t, db, "train_events", ""); got != 0 {
		t.Errorf("events after rollback = %d, want 0", got)
	}
}
