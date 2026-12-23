package train

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"gorm.io/gorm"
)

var voidColumnsPayloadKeys = []string{
	"target", "schema_version", "segment_id", "branch", "head",
	"reason", "reason_detail", "by", "next_base",
}

func voidColumnsLoadSegment(t *testing.T, db *gorm.DB, repo string, id int64) segmentRow {
	t.Helper()
	row, ok, err := newStore(db).segmentByID(db, repo, id)
	if err != nil || !ok {
		t.Fatalf("loading segment %d: ok=%v err=%v", id, ok, err)
	}
	return row
}

func voidColumnsAssertSegment(t *testing.T, db *gorm.DB, repo string, id int64, wantReason, wantDetail string, wantAt time.Time) segmentRow {
	t.Helper()
	seg := voidColumnsLoadSegment(t, db, repo, id)
	if seg.State != "voided" {
		t.Errorf("segment %d state = %q, want voided", id, seg.State)
	}
	if seg.VoidReason != wantReason {
		t.Errorf("segment %d void_reason = %q, want %q", id, seg.VoidReason, wantReason)
	}
	if seg.VoidReasonDetail != wantDetail {
		t.Errorf("segment %d void_reason_detail = %q, want %q", id, seg.VoidReasonDetail, wantDetail)
	}
	if seg.VoidedAt == nil || !seg.VoidedAt.Equal(wantAt) || seg.VoidedAt.Location() != time.UTC {
		t.Errorf("segment %d voided_at = %v, want %v UTC", id, seg.VoidedAt, wantAt)
	}
	if seg.Ended == nil || !seg.Ended.Equal(wantAt) || seg.Ended.Location() != time.UTC {
		t.Errorf("segment %d ended = %v, want %v UTC", id, seg.Ended, wantAt)
	}
	if seg.VoidedAt != nil && seg.Ended != nil && !seg.VoidedAt.Equal(*seg.Ended) {
		t.Errorf("segment %d voided_at = %v, ended = %v, want equal", id, seg.VoidedAt, seg.Ended)
	}
	return seg
}

func voidColumnsAssertPayload(t *testing.T, payload map[string]any, seg segmentRow, event *Event) {
	t.Helper()
	if len(payload) != len(voidColumnsPayloadKeys) {
		t.Errorf("segment %d payload keys = %v, want exactly %v", seg.ID, payload, voidColumnsPayloadKeys)
	}
	for _, key := range voidColumnsPayloadKeys {
		if _, ok := payload[key]; !ok {
			t.Errorf("segment %d payload missing key %q: %v", seg.ID, key, payload)
		}
	}
	if payload["target"] != seg.Target || payload["schema_version"] != float64(1) {
		t.Errorf("segment %d payload header = %v", seg.ID, payload)
	}
	if payload["segment_id"] != float64(seg.ID) {
		t.Errorf("segment %d payload segment_id = %v", seg.ID, payload["segment_id"])
	}
	if payload["branch"] != seg.Branch || payload["head"] != seg.Head {
		t.Errorf("segment %d payload branch/head = %v/%v, want %q/%q", seg.ID, payload["branch"], payload["head"], seg.Branch, seg.Head)
	}
	if payload["reason"] != seg.VoidReason {
		t.Errorf("segment %d payload reason = %v, want %q", seg.ID, payload["reason"], seg.VoidReason)
	}
	if payload["reason_detail"] != seg.VoidReasonDetail {
		t.Errorf("segment %d payload reason_detail = %v, want %q", seg.ID, payload["reason_detail"], seg.VoidReasonDetail)
	}
	if event != nil && seg.VoidedAt != nil && !event.At.Equal(*seg.VoidedAt) {
		t.Errorf("segment %d payload event at = %v, want voided_at %v", seg.ID, event.At, *seg.VoidedAt)
	}
}

func voidColumnsDecodePayload(t *testing.T, raw string) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decoding payload %q: %v", raw, err)
	}
	return payload
}

// TestVoidColumnsPrimitiveCascade checks cascading voids write matching reason, detail and time columns and repeat voids do not change them.
func TestVoidColumnsPrimitiveCascade(t *testing.T) {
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
	outcome, events, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("voidSegmentsTx: %v", err)
	}
	wantIDs := []int64{seg2.ID, seg3.ID, seg4.ID}
	if !reflect.DeepEqual(outcome.VoidedSegments, wantIDs) {
		t.Fatalf("voided segments = %v, want %v", outcome.VoidedSegments, wantIDs)
	}
	if len(events) != len(wantIDs) {
		t.Fatalf("events = %d, want %d", len(events), len(wantIDs))
	}

	segments := []segmentRow{seg2, seg3, seg4}
	reasons := []string{"cancelled", "superseded", "superseded"}
	for i, event := range events {
		seg := voidColumnsAssertSegment(t, db, storeTestRepoA, segments[i].ID, reasons[i], req.ReasonDetail, voidedAt)
		if event.Reason != seg.VoidReason || event.ReasonDetail != seg.VoidReasonDetail || !event.At.Equal(voidedAt) {
			t.Errorf("event %d = %+v, want reason/detail/at matching segment columns", i, event)
		}
		payload := voidColumnsDecodePayload(t, mustVoidColumnsEventPayload(t, db, event.ID))
		voidColumnsAssertPayload(t, payload, seg, &event)
		if payload["by"] != req.By || payload["next_base"] != seg1.Head {
			t.Errorf("segment %d payload by/next_base = %v/%v, want %q/%q", seg.ID, payload["by"], payload["next_base"], req.By, seg1.Head)
		}
	}

	second, _, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("second voidSegmentsTx: %v", err)
	}
	if len(second.VoidedSegments) != 0 {
		t.Fatalf("second voidSegmentsTx voided = %v, want none", second.VoidedSegments)
	}
	for i, original := range segments {
		got := voidColumnsAssertSegment(t, db, storeTestRepoA, original.ID, reasons[i], req.ReasonDetail, voidedAt)
		if got.Why != req.Why || got.State != "voided" {
			t.Errorf("segment %d changed after repeated void call: %+v", original.ID, got)
		}
	}
}

// TestVoidColumnsPrimitiveAutomaticPath checks automatic voids write empty detail and target reason to segment columns.
func TestVoidColumnsPrimitiveAutomaticPath(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	target := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")
	seg1 := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/1", "head-1", "accepted"))
	seg2 := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/2", "head-2", "checking"))
	voidedAt := storeTestBaseTime.Add(10 * time.Minute)
	req := voidRequest{
		Target:        target,
		FromID:        seg1.ID,
		VoidedAt:      voidedAt,
		TargetReason:  "target_changed",
		NextReason:    "target_changed",
		ReasonDetail:  "",
		By:            "system",
		FinalNextBase: "new-target-head",
		Why:           "",
	}
	_, events, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req)
	if err != nil {
		t.Fatalf("voidSegmentsTx automatic: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	for i, id := range []int64{seg1.ID, seg2.ID} {
		seg := voidColumnsAssertSegment(t, db, storeTestRepoA, id, "target_changed", "", voidedAt)
		payload := voidColumnsDecodePayload(t, mustVoidColumnsEventPayload(t, db, events[i].ID))
		voidColumnsAssertPayload(t, payload, seg, &events[i])
		if payload["by"] != "system" || payload["reason_detail"] != "" || payload["next_base"] != "new-target-head" {
			t.Errorf("segment %d automatic payload = %v", id, payload)
		}
	}
}

func mustVoidColumnsEventPayload(t *testing.T, db *gorm.DB, eventID int64) string {
	t.Helper()
	var row eventRow
	if err := db.Table("train_events").Where("id = ?", eventID).Take(&row).Error; err != nil {
		t.Fatalf("loading event %d: %v", eventID, err)
	}
	return row.Payload
}

// TestVoidColumnsCancelCascade checks cancel cascades write void columns and matching payloads for every voided segment.
func TestVoidColumnsCancelCascade(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	const (
		targetHead  = "target-head"
		reason      = "target moved; rebuilding against new next_base"
		requestedBy = "engineer/session-b"
	)
	_, segs := wi1SeedQueue(t, env, targetHead, []wi1SegmentSpec{
		{State: "accepted"},
		{State: "failed"},
		{State: "checking"},
		{State: "passed"},
	})
	targetSeg := segs[1]
	resp, err := env.svc.Cancel(context.Background(), CancelRequest{
		ID:          targetSeg.ID,
		Reason:      reason,
		RequestedBy: requestedBy,
	})
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	wantVoided := []int64{segs[1].ID, segs[2].ID, segs[3].ID}
	if !reflect.DeepEqual(resp.VoidedSegments, wantVoided) {
		t.Fatalf("voided_segments = %v, want %v", resp.VoidedSegments, wantVoided)
	}
	events := wi1Events(t, env, "main")
	payloads := wi1Payloads(t, env, "main")
	if len(events) != len(wantVoided) || len(payloads) != len(wantVoided) {
		t.Fatalf("events/payloads = %d/%d, want %d", len(events), len(payloads), len(wantVoided))
	}
	reasons := []string{"cancelled", "superseded", "superseded"}
	for i, id := range wantVoided {
		seg := voidColumnsAssertSegment(t, env.db, env.repo, id, reasons[i], reason, env.now())
		event := events[i]
		if event.Reason != reasons[i] || event.ReasonDetail != reason || event.By != requestedBy || event.NextBase != segs[0].Head {
			t.Errorf("event %d = %+v", i, event)
		}
		voidColumnsAssertPayload(t, payloads[i], seg, &event)
		if payloads[i]["by"] != requestedBy || payloads[i]["next_base"] != segs[0].Head {
			t.Errorf("payload %d = %v", i, payloads[i])
		}
	}
}

// TestVoidColumnsUrgentInsert checks urgent insertion voids subsequent segments with urgent_insert reason and detail columns.
func TestVoidColumnsUrgentInsert(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	seg3 := submitTestSHA('4')
	urgentHead := submitTestSHA('5')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/2", seg2)
	env.gh.setBranch("train/main/3", seg3)
	env.gh.setBranch("train/main/urgent", urgentHead)
	submitRegisterTarget(t, env, "main", base)

	var initial []SubmitResponse
	for _, req := range []SubmitRequest{
		{Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev"},
		{Target: "main", Branch: "train/main/2", Head: seg2, Base: seg1, RequestedBy: "dev"},
		{Target: "main", Branch: "train/main/3", Head: seg3, Base: seg2, RequestedBy: "dev"},
	} {
		resp, err := env.svc.Submit(context.Background(), req)
		if err != nil {
			t.Fatalf("seeding segment %s: %v", req.Branch, err)
		}
		initial = append(initial, resp)
	}
	beforeEvents := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main"))
	req := SubmitRequest{
		Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: seg1,
		Tag: "hotfix-1", RequestedBy: "alice", Mode: "urgent", Reason: "security fix must land first",
	}
	resp, err := env.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("urgent submit: %v", err)
	}
	wantVoided := []int64{initial[1].SegmentID, initial[2].SegmentID}
	if !submitInt64Equal(resp.VoidedSegments, wantVoided) {
		t.Fatalf("urgent voided_segments = %v, want %v", resp.VoidedSegments, wantVoided)
	}
	events := submitStoredEvents(t, env.db, env.svc.repoKey(), "main")
	if len(events) != beforeEvents+3 {
		t.Fatalf("events = %d, want %d", len(events), beforeEvents+3)
	}
	for i, id := range wantVoided {
		row := events[beforeEvents+i]
		if row.Type != "segment_voided" {
			t.Fatalf("event %d type = %q, want segment_voided", i, row.Type)
		}
		seg := voidColumnsAssertSegment(t, env.db, env.svc.repoKey(), id, "urgent_insert", req.Reason, submitTestTime)
		payload := submitStoredPayload(t, row)
		voidColumnsAssertPayload(t, payload, seg, nil)
		if payload["reason_detail"] != req.Reason || payload["by"] != "alice" || payload["next_base"] != urgentHead {
			t.Errorf("segment %d urgent payload = %v", id, payload)
		}
	}
}

// TestVoidColumnsFailureTimeout checks failure timeout voids write timeout reason with empty detail.
func TestVoidColumnsFailureTimeout(t *testing.T) {
	env := newTickTestEnv(t)
	now := tickTestBase
	env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	failedAt := now.Add(-30 * time.Minute)
	pr1, pr2 := 21, 22
	seg1 := wi4SeedFailedSegment(t, env, "main", "train/main/t1", "base-0", "head-1", "failed", &pr1, &failedAt)
	seg2 := env.seedSegment("main", "train/main/t2", "head-1", "head-2", "accepted", &pr2)
	seg3 := env.seedSegment("main", "train/main/t3", "head-2", "head-3", "checking", nil)
	actor := env.ensureActor("main")
	st := wi4FailureTimeoutState(env, "main", now)
	voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor, st, now, 30*time.Minute)
	if err != nil {
		t.Fatalf("stageFailureTimeout: %v", err)
	}
	wantVoided := []int64{seg1.ID, seg2.ID, seg3.ID}
	if !reflect.DeepEqual(voided, wantVoided) {
		t.Fatalf("voided = %v, want %v", voided, wantVoided)
	}
	events := env.events("main")
	payloads := voidPrimitiveStoredPayloads(t, env.db, env.repo, "main")
	if len(events) != len(wantVoided) || len(payloads) != len(wantVoided) {
		t.Fatalf("events/payloads = %d/%d, want %d", len(events), len(payloads), len(wantVoided))
	}
	for i, id := range wantVoided {
		seg := voidColumnsAssertSegment(t, env.db, env.repo, id, "timeout", "", now)
		voidColumnsAssertPayload(t, payloads[i], seg, &events[i])
		if payloads[i]["by"] != "system" || payloads[i]["reason_detail"] != "" || payloads[i]["next_base"] != "target-head" {
			t.Errorf("segment %d timeout payload = %v", id, payloads[i])
		}
	}
}

// TestVoidColumnsTickTargetMissing checks a tick with a missing target voids segments with target_missing columns that stay stable.
func TestVoidColumnsTickTargetMissing(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
	seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
	checkPR := 101
	seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "checking", &checkPR)
	env.gh.removeBranch("main")
	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("TickNow missing target: %v", err)
	}
	events := env.events("main")
	payloads := voidPrimitiveStoredPayloads(t, env.db, env.repo, "main")
	if len(events) != 3 || len(payloads) != 3 {
		t.Fatalf("events/payloads = %d/%d, want 3", len(events), len(payloads))
	}
	before := make([]segmentRow, 0, 2)
	for i, id := range []int64{seg1.ID, seg2.ID} {
		seg := voidColumnsAssertSegment(t, env.db, env.repo, id, "target_missing", "", tickTestBase)
		before = append(before, seg)
		voidColumnsAssertPayload(t, payloads[i], seg, &events[i])
		if payloads[i]["by"] != "system" || payloads[i]["reason_detail"] != "" || payloads[i]["next_base"] != "head-0" {
			t.Errorf("segment %d target_missing payload = %v", id, payloads[i])
		}
	}
	for i, id := range []int64{seg1.ID, seg2.ID} {
		got := voidColumnsLoadSegment(t, env.db, env.repo, id)
		if got.VoidReason != before[i].VoidReason || got.VoidReasonDetail != before[i].VoidReasonDetail ||
			got.VoidedAt == nil || before[i].VoidedAt == nil || !got.VoidedAt.Equal(*before[i].VoidedAt) ||
			got.Ended == nil || before[i].Ended == nil || !got.Ended.Equal(*before[i].Ended) {
			t.Errorf("segment %d void columns changed on repeated read: got %+v want %+v", id, got, before[i])
		}
	}
}

// TestVoidColumnsTickTargetExternalChange checks external target changes void segments with target_changed columns that stay stable.
func TestVoidColumnsTickTargetExternalChange(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
	seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
	checkPR := 304
	seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "checking", &checkPR)
	env.gh.setBranch("main", "new-head")
	env.gh.setBranch(seg1.Branch, seg1.Head)
	env.gh.setBranch(seg2.Branch, seg2.Head)
	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("TickNow external change: %v", err)
	}
	events := env.events("main")
	payloads := voidPrimitiveStoredPayloads(t, env.db, env.repo, "main")
	if len(events) != 3 || len(payloads) != 3 {
		t.Fatalf("events/payloads = %d/%d, want 3", len(events), len(payloads))
	}
	before := make([]segmentRow, 0, 2)
	for i, id := range []int64{seg1.ID, seg2.ID} {
		seg := voidColumnsAssertSegment(t, env.db, env.repo, id, "target_changed", "", tickTestBase)
		before = append(before, seg)
		voidColumnsAssertPayload(t, payloads[i], seg, &events[i])
		if payloads[i]["by"] != "system" || payloads[i]["reason_detail"] != "" || payloads[i]["next_base"] != "new-head" {
			t.Errorf("segment %d target_changed payload = %v", id, payloads[i])
		}
	}
	for i := 0; i < 2; i++ {
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("repeat TickNow %d: %v", i, err)
		}
	}
	if got := len(env.events("main")); got != len(events) {
		t.Errorf("events after repeated ticks = %d, want %d", got, len(events))
	}
	for i, id := range []int64{seg1.ID, seg2.ID} {
		got := voidColumnsLoadSegment(t, env.db, env.repo, id)
		if got.VoidReason != before[i].VoidReason || got.VoidReasonDetail != before[i].VoidReasonDetail ||
			got.VoidedAt == nil || before[i].VoidedAt == nil || !got.VoidedAt.Equal(*before[i].VoidedAt) ||
			got.Ended == nil || before[i].Ended == nil || !got.Ended.Equal(*before[i].Ended) {
			t.Errorf("segment %d void columns changed after repeated ticks: got %+v want %+v", id, got, before[i])
		}
	}
}

// TestVoidColumnsTickBranchChange checks branch content changes void affected segments with branch_changed and superseded columns.
func TestVoidColumnsTickBranchChange(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
	env.gh.setBranch("main", "head-0")
	seg1 := env.seedSegment("main", "train/main/1", "base-1", "seg-head-1", "accepted", nil)
	checkPR := 504
	seg2 := env.seedSegment("main", "train/main/2", "base-2", "seg-head-2", "checking", &checkPR)
	seg3 := env.seedSegment("main", "train/main/3", "base-3", "seg-head-3", "passed", nil)
	env.gh.setBranch(seg1.Branch, seg1.Head)
	env.gh.setBranch(seg2.Branch, "changed-seg-head")
	env.gh.setBranch(seg3.Branch, seg3.Head)
	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("TickNow branch change: %v", err)
	}
	events := env.events("main")
	payloads := voidPrimitiveStoredPayloads(t, env.db, env.repo, "main")
	if len(events) != 2 || len(payloads) != 2 {
		t.Fatalf("events/payloads = %d/%d, want 2", len(events), len(payloads))
	}
	reasons := []string{"branch_changed", "superseded"}
	for i, id := range []int64{seg2.ID, seg3.ID} {
		seg := voidColumnsAssertSegment(t, env.db, env.repo, id, reasons[i], "", tickTestBase)
		voidColumnsAssertPayload(t, payloads[i], seg, &events[i])
		if payloads[i]["by"] != "system" || payloads[i]["reason_detail"] != "" || payloads[i]["next_base"] != seg1.Head {
			t.Errorf("segment %d branch_changed payload = %v", id, payloads[i])
		}
	}
	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("repeat TickNow after branch change: %v", err)
	}
	if got := len(env.events("main")); got != len(events) {
		t.Errorf("events after repeated tick = %d, want %d", got, len(events))
	}
	for i, id := range []int64{seg2.ID, seg3.ID} {
		voidColumnsAssertSegment(t, env.db, env.repo, id, reasons[i], "", tickTestBase)
	}
}
