package observe

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

// TestObservabilityChangesNewEventTypes drives real train flows that append
// segment_blocked and target_capacity_available, then reads each event back
// positionally through observe.changes and checks the projected payload.
func TestObservabilityChangesNewEventTypes(t *testing.T) {
	t.Run("segment_blocked", func(t *testing.T) {
		f := startObserveL2FixtureWithConfig(t, nil, observabilityTrainConfig(nil))
		base := observabilityPrepareTarget(t, f, f.A.Name, observeL2TargetMain)
		ids := newObservabilityIDs()

		firstID, firstHead, _, firstPR := observabilityStartChecking(t, f, f.A.Name, observeL2TargetMain,
			"train/main/changes-blocked", "changes-blocked", nil)
		now := f.H.Clock().Now().UTC()
		observabilityScriptOutcome(t, f, f.A.Name, firstHead, firstPR, "success",
			now.Add(-time.Minute), now, "", ids)

		// Pausing lets the running check finish and record segment_passed while
		// deferring landing to a later sync after the target resumes.
		observabilityPause(t, f, f.A.Name, observeL2TargetMain, "limit landing")
		observabilitySync(t, f, f.A.Name, observeL2TargetMain)
		view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if state := observeViewsString(t, observabilitySegment(t, view, firstID), "state"); state != "passed" {
			t.Fatalf("observe l2: blocked segment state = %q, want passed", state)
		}
		observabilityResume(t, f, f.A.Name, observeL2TargetMain, "test landing")
		f.H.GitHub().SetPushRestriction(f.A.Name, observeL2TargetMain, "protected-main")

		before, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		prev := observeViewsInt(t, before, "cursor")
		syncResp := observabilityPostSync(t, f, f.A.Name, observeL2TargetMain)
		requireObserveProblem(t, syncResp, http.StatusConflict, apperr.BranchProtected)
		f.H.WaitTrainIdle()

		page, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(int64(prev), "0")...)
		if len(page.Events) != 1 {
			t.Fatalf("observe l2: blocked events = %+v, want exactly one", page.Events)
		}
		event := page.Events[0]
		if event.Type != "segment_blocked" || event.Target != observeL2TargetMain ||
			event.SegmentID == nil || *event.SegmentID != firstID || !event.Known {
			t.Errorf("observe l2: blocked event = %+v, want segment_blocked segment %d target main known", event, firstID)
		}
		if page.Cursor != int64(prev) || page.NextCursor != event.Cursor || event.Cursor <= int64(prev) {
			t.Errorf("observe l2: blocked page cursors = %d/%d event %d, want start %d and next at event",
				page.Cursor, page.NextCursor, event.Cursor, prev)
		}
		wantPayload := map[string]any{
			"schema_version": float64(1),
			"blocked_by":     "branch_protected",
			"detail":         "Cannot update protected ref",
		}
		if !reflect.DeepEqual(event.Payload, wantPayload) {
			t.Errorf("observe l2: blocked payload = %#v, want %#v", event.Payload, wantPayload)
		}
		for _, other := range page.Events {
			if other.Type == "segment_landed" {
				t.Errorf("observe l2: blocked page contains segment_landed: %+v", page.Events)
			}
		}

		stable, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if observeViewsString(t, stable, "head") != base {
			t.Errorf("observe l2: blocked target head = %v, want %s", stable["head"], base)
		}
		if state := observeViewsString(t, observabilitySegment(t, stable, firstID), "state"); state != "passed" {
			t.Errorf("observe l2: blocked segment state = %q, want passed", state)
		}

		// Repeat the read with the same cursor and confirm reads change nothing.
		stableEvents := len(observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain))
		repeat, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(int64(prev), "0")...)
		if !reflect.DeepEqual(repeat, page) {
			t.Errorf("observe l2: repeated blocked read = %+v, want %+v", repeat, page)
		}
		after, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		observabilityCheckReadOnlyTrainView(t, stable, after)
		if state := observeViewsString(t, observabilitySegment(t, after, firstID), "state"); state != "passed" {
			t.Errorf("observe l2: blocked segment state after reads = %q, want passed", state)
		}
		if got := len(observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain)); got != stableEvents {
			t.Errorf("observe l2: stored events after blocked reads = %d, want %d", got, stableEvents)
		}
	})

	t.Run("target_capacity_available", func(t *testing.T) {
		f := startObserveL2FixtureWithConfig(t, nil, observabilityTrainConfig(func(c *trainsvc.Config) {
			c.TrainCapacity = 1
		}))
		observabilityPrepareTarget(t, f, f.A.Name, observeL2TargetMain)
		ids := newObservabilityIDs()

		firstID, firstHead, _, firstPR := observabilityStartChecking(t, f, f.A.Name, observeL2TargetMain,
			"train/main/changes-capacity", "changes-capacity", nil)
		now := f.H.Clock().Now().UTC()
		observabilityScriptOutcome(t, f, f.A.Name, firstHead, firstPR, "success",
			now.Add(-time.Minute), now, "", ids)

		observabilityPause(t, f, f.A.Name, observeL2TargetMain, "limit landing")
		observabilitySync(t, f, f.A.Name, observeL2TargetMain)
		view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if state := observeViewsString(t, observabilitySegment(t, view, firstID), "state"); state != "passed" {
			t.Fatalf("observe l2: capacity segment state = %q, want passed", state)
		}
		observabilityResume(t, f, f.A.Name, observeL2TargetMain, "test landing")

		before, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		prev := observeViewsInt(t, before, "cursor")
		observabilitySync(t, f, f.A.Name, observeL2TargetMain)

		page, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(int64(prev), "0")...)
		if len(page.Events) != 2 {
			t.Fatalf("observe l2: landing events = %+v, want segment_landed then target_capacity_available", page.Events)
		}
		landed := page.Events[0]
		if landed.Type != "segment_landed" || landed.SegmentID == nil || *landed.SegmentID != firstID {
			t.Errorf("observe l2: first landing event = %+v, want segment_landed for segment %d", landed, firstID)
		}
		event := page.Events[1]
		if event.Type != "target_capacity_available" || event.Target != observeL2TargetMain ||
			event.SegmentID != nil || !event.Known {
			t.Errorf("observe l2: capacity event = %+v, want target main target_capacity_available with nil segment_id and known", event)
		}
		if page.Cursor != int64(prev) || page.NextCursor != event.Cursor || event.Cursor <= landed.Cursor {
			t.Errorf("observe l2: capacity page cursors = %d/%d events %d,%d, want start %d and next at last event",
				page.Cursor, page.NextCursor, landed.Cursor, event.Cursor, prev)
		}
		wantPayload := map[string]any{
			"schema_version": float64(1),
			"open":           float64(0),
			"capacity":       float64(1),
		}
		if !reflect.DeepEqual(event.Payload, wantPayload) {
			t.Errorf("observe l2: capacity payload = %#v, want %#v", event.Payload, wantPayload)
		}
		capacityCount := 0
		for _, item := range page.Events {
			if item.Type == "target_capacity_available" {
				capacityCount++
			}
		}
		if capacityCount != 1 {
			t.Errorf("observe l2: capacity event count = %d, want 1", capacityCount)
		}

		stable, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if observeViewsString(t, stable, "head") != firstHead {
			t.Errorf("observe l2: landed target head = %v, want %s", stable["head"], firstHead)
		}
		observabilityRequireEmptyArray(t, stable["segments"], "landed segments")

		stableEvents := len(observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain))
		repeat, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(int64(prev), "0")...)
		if !reflect.DeepEqual(repeat, page) {
			t.Errorf("observe l2: repeated capacity read = %+v, want %+v", repeat, page)
		}
		after, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		observabilityCheckReadOnlyTrainView(t, stable, after)
		if got := len(observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain)); got != stableEvents {
			t.Errorf("observe l2: stored events after capacity reads = %d, want %d", got, stableEvents)
		}

		afterCursor := observeViewsInt(t, after, "cursor")
		observabilitySync(t, f, f.A.Name, observeL2TargetMain)
		afterSync, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if got := observeViewsInt(t, afterSync, "cursor"); got != afterCursor {
			t.Errorf("observe l2: cursor after repeated sync = %d, want %d", got, afterCursor)
		}
		if got := len(observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain)); got != stableEvents {
			t.Errorf("observe l2: stored events after repeated sync = %d, want %d", got, stableEvents)
		}
		duplicate, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(int64(afterCursor), "0")...)
		if len(duplicate.Events) != 0 || duplicate.NextCursor != int64(afterCursor) {
			t.Errorf("observe l2: events after repeated sync = %+v, want none", duplicate)
		}
		repeatedPage, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
			observabilityChangesQuery(int64(prev), "0")...)
		repeatedCapacity := 0
		for _, item := range repeatedPage.Events {
			if item.Type == "target_capacity_available" {
				repeatedCapacity++
			}
		}
		if repeatedCapacity != 1 {
			t.Errorf("observe l2: capacity event count after repeated sync = %d, want 1", repeatedCapacity)
		}
	})
}

func observabilityCheckReadOnlyTrainView(t *testing.T, before, after map[string]any) {
	t.Helper()
	if observeViewsString(t, after, "head") != observeViewsString(t, before, "head") {
		t.Errorf("observe l2: head after reads = %v, want %v", after["head"], before["head"])
	}
	if !reflect.DeepEqual(after["segments"], before["segments"]) {
		t.Errorf("observe l2: segments after reads = %#v, want %#v", after["segments"], before["segments"])
	}
	if observeViewsInt(t, after, "cursor") != observeViewsInt(t, before, "cursor") {
		t.Errorf("observe l2: cursor after reads = %d, want %d",
			observeViewsInt(t, after, "cursor"), observeViewsInt(t, before, "cursor"))
	}
}
