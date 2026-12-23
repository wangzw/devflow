package train

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github"
)

func segmentBlockedRows(t *testing.T, env *tickTestEnv, target string) []eventRow {
	t.Helper()
	var rows []eventRow
	if err := env.db.Table("train_events").
		Where("repo = ? AND target = ? AND type = ?", env.repo, target, eventTypeSegmentBlocked).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("listing segment_blocked events: %v", err)
	}
	return rows
}

func segmentBlockedPayloadFor(t *testing.T, row eventRow) SegmentBlockedPayload {
	t.Helper()
	var payload SegmentBlockedPayload
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		t.Fatalf("decoding segment_blocked payload %q: %v", row.Payload, err)
	}
	return payload
}

func segmentBlockedClaimAgain(t *testing.T, env *tickTestEnv) landingClaim {
	t.Helper()
	actor := env.ensureActor("main")
	claim, err := landingClaimWithLock(t, actor, &tickState{})
	if err != nil || claim == nil {
		t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
	}
	return *claim
}

func segmentBlockedRecord(t *testing.T, env *tickTestEnv, claim landingClaim, pushErr error) error {
	t.Helper()
	actor := env.ensureActor("main")
	return landingRecordWithLock(t, actor, claim, pushErr)
}

// TestSegmentBlocked verifies branch-protected landing rejection appends one
// deduplicated segment_blocked event per passed episode and keeps status detail.
func TestSegmentBlocked(t *testing.T) {
	t.Run("first rejection appends event and unifies detail", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		actor, claim, seg := landingClaimFresh(t, env, nil)
		sessionID := int64(42)
		seg.SessionID = &sessionID
		if err := env.svc.store.updateSegment(env.db, seg); err != nil {
			t.Fatalf("setting segment session: %v", err)
		}
		const message = `Required status check "ci/test" is failing.`
		err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: message})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

		row := env.loadAction(claim.ActionID)
		if row.Status != string(actionFailed) || row.Finished == nil {
			t.Fatalf("land action = %+v, want failed with finished", row)
		}
		result := decodeActionResult(row.Result)
		if result.ErrorKind != "branch-protected" || result.Error != message || result.UnknownAt != nil {
			t.Errorf("land result = %+v, want branch-protected with GitHub message %q", result, message)
		}
		gotSeg := env.loadSegment(seg.ID)
		if gotSeg.State != "passed" || gotSeg.Ended != nil {
			t.Errorf("segment = %+v, want open passed", gotSeg)
		}
		target := env.loadTarget("main")
		if target.TargetHead != "base-0" || target.LastLandedHead != "base-0" || target.NextBase != "base-0" {
			t.Errorf("target = %+v, want unchanged base-0", target)
		}

		events := env.events("main")
		if len(events) != 1 || events[0].Type != eventTypeSegmentBlocked || events[0].SegmentID != seg.ID {
			t.Fatalf("events = %+v, want one segment_blocked for segment %d", events, seg.ID)
		}
		rows := segmentBlockedRows(t, env, "main")
		if len(rows) != 1 || rows[0].Target != "main" || !rows[0].At.Equal(tickTestBase) {
			t.Fatalf("segment_blocked rows = %+v, want one row for main at %v", rows, tickTestBase)
		}
		if rows[0].SegmentBranch != seg.Branch || rows[0].SegmentHead != seg.Head {
			t.Errorf("segment_blocked internal columns = (%q, %q), want (%q, %q)",
				rows[0].SegmentBranch, rows[0].SegmentHead, seg.Branch, seg.Head)
		}
		if rows[0].SegmentSessionID == nil || *rows[0].SegmentSessionID != sessionID {
			t.Errorf("segment_blocked segment_session_id = %v, want %d", rows[0].SegmentSessionID, sessionID)
		}
		if rows[0].ActorSessionID != nil {
			t.Errorf("segment_blocked actor_session_id = %d, want NULL on service path", *rows[0].ActorSessionID)
		}
		payload := segmentBlockedPayloadFor(t, rows[0])
		if payload.Target != "main" || payload.SchemaVersion != storeEventSchemaVersion || payload.SegmentID != seg.ID ||
			payload.BlockedBy != "branch_protected" || payload.Detail != message {
			t.Errorf("segment_blocked payload = %+v, want target main schema %d segment %d branch_protected detail %q",
				payload, storeEventSchemaVersion, seg.ID, message)
		}

		status, statusErr := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if statusErr != nil {
			t.Fatalf("Status: %v", statusErr)
		}
		if len(status.Segments) != 1 {
			t.Fatalf("status segments = %+v, want one", status.Segments)
		}
		blocked := status.Segments[0]
		if blocked.State != "passed" || blocked.BlockedBy != "branch_protected" || blocked.BlockedDetail == nil || *blocked.BlockedDetail != message {
			t.Errorf("status segment = %+v, want passed branch_protected with detail %q", blocked, message)
		}
	})

	t.Run("empty GitHub message uses fallback detail", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		actor, claim, seg := landingClaimFresh(t, env, nil)
		err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "  "})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

		result := decodeActionResult(env.loadAction(claim.ActionID).Result)
		if result.ErrorKind != "branch-protected" || result.Error != "branch protection rejected the update" {
			t.Errorf("land result = %+v, want fallback branch protection detail", result)
		}
		rows := segmentBlockedRows(t, env, "main")
		if len(rows) != 1 {
			t.Fatalf("segment_blocked rows = %+v, want one", rows)
		}
		payload := segmentBlockedPayloadFor(t, rows[0])
		if payload.SegmentID != seg.ID || payload.BlockedBy != "branch_protected" || payload.Detail != "branch protection rejected the update" {
			t.Errorf("segment_blocked payload = %+v, want fallback detail", payload)
		}
		status, statusErr := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if statusErr != nil {
			t.Fatalf("Status: %v", statusErr)
		}
		if blocked := status.Segments[0]; blocked.BlockedBy != "branch_protected" || blocked.BlockedDetail == nil || *blocked.BlockedDetail != payload.Detail {
			t.Errorf("status segment = %+v, want blocked detail %q", blocked, payload.Detail)
		}
	})

	t.Run("same blocked reason with changed detail does not repeat", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		actor, claim, seg := landingClaimFresh(t, env, nil)
		err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "first message"})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

		second := segmentBlockedClaimAgain(t, env)
		err = segmentBlockedRecord(t, env, second, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "second message"})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)
		if result := decodeActionResult(env.loadAction(second.ActionID).Result); result.ErrorKind != "branch-protected" || result.Error != "second message" {
			t.Errorf("second land result = %+v, want new GitHub message", result)
		}

		rows := segmentBlockedRows(t, env, "main")
		if len(rows) != 1 {
			t.Fatalf("segment_blocked rows = %+v, want only the first rejection", rows)
		}
		payload := segmentBlockedPayloadFor(t, rows[0])
		if payload.SegmentID != seg.ID || payload.Detail != "first message" {
			t.Errorf("segment_blocked payload = %+v, want first message for segment %d", payload, seg.ID)
		}
		status, statusErr := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if statusErr != nil {
			t.Fatalf("Status: %v", statusErr)
		}
		if blocked := status.Segments[0]; blocked.BlockedBy != "branch_protected" || blocked.BlockedDetail == nil || *blocked.BlockedDetail != "second message" {
			t.Errorf("status segment = %+v, want latest blocked detail second message", blocked)
		}
	})

	temporaryFailures := []struct {
		name     string
		pushErr  error
		wantKind string
	}{
		{
			name:     "rate limited",
			pushErr:  &github.Error{Kind: github.RateLimited, Status: 429, Message: "slow down"},
			wantKind: "rate-limited",
		},
		{
			name:     "github error",
			pushErr:  &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway"},
			wantKind: "github-error",
		},
		{
			name:     "not sent",
			pushErr:  &github.Error{Kind: github.GitHub, Status: 0, Message: "dial failed"},
			wantKind: "not-sent",
		},
	}
	for _, tc := range temporaryFailures {
		t.Run("temporary failure between rejections does not repeat: "+tc.name, func(t *testing.T) {
			env := newTickTestEnv(t)
			actor, claim, seg := landingClaimFresh(t, env, nil)
			err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "first message"})
			tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

			temporary := segmentBlockedClaimAgain(t, env)
			if temporaryErr := segmentBlockedRecord(t, env, temporary, tc.pushErr); temporaryErr != nil {
				t.Fatalf("temporary land failure error = %v, want nil", temporaryErr)
			}
			if result := decodeActionResult(env.loadAction(temporary.ActionID).Result); result.ErrorKind != tc.wantKind {
				t.Errorf("temporary land result = %+v, want error_kind %q", result, tc.wantKind)
			}

			third := segmentBlockedClaimAgain(t, env)
			err = segmentBlockedRecord(t, env, third, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "second message"})
			tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

			rows := segmentBlockedRows(t, env, "main")
			if len(rows) != 1 {
				t.Fatalf("segment_blocked rows = %+v, want one after temporary failure", rows)
			}
			payload := segmentBlockedPayloadFor(t, rows[0])
			if payload.SegmentID != seg.ID || payload.Detail != "first message" {
				t.Errorf("segment_blocked payload = %+v, want first rejection for segment %d", payload, seg.ID)
			}
		})

		t.Run("temporary failure alone produces no event: "+tc.name, func(t *testing.T) {
			env := newTickTestEnv(t)
			actor, claim, seg := landingClaimFresh(t, env, nil)
			if err := landingRecordWithLock(t, actor, claim, tc.pushErr); err != nil {
				t.Fatalf("temporary land failure error = %v, want nil", err)
			}
			if result := decodeActionResult(env.loadAction(claim.ActionID).Result); result.ErrorKind != tc.wantKind {
				t.Errorf("temporary land result = %+v, want error_kind %q", result, tc.wantKind)
			}
			if events := env.events("main"); len(events) != 0 {
				t.Errorf("events = %+v, want none", events)
			}
			if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
				t.Errorf("segment = %+v, want open passed", got)
			}
		})
	}

	t.Run("unknown pending result produces no event", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor, claim, seg := landingClaimFresh(t, env, nil)
		unknown := &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		if err := landingRecordWithLock(t, actor, claim, unknown); err != nil {
			t.Fatalf("unknown landing result error = %v, want nil", err)
		}
		if row := env.loadAction(claim.ActionID); row.Status != string(actionPending) || row.Finished != nil {
			t.Fatalf("land action after unknown = %+v, want pending", row)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events after unknown = %+v, want none", events)
		}

		reused := segmentBlockedClaimAgain(t, env)
		if reused.ActionID != claim.ActionID || reused.PrevUnknownAt == nil {
			t.Fatalf("reused claim = %+v, want pending intent %d with previous unknown time", reused, claim.ActionID)
		}
		if err := segmentBlockedRecord(t, env, reused, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "protected"}); err != nil {
			t.Fatalf("determinate failure after unknown error = %v, want nil", err)
		}
		row := env.loadAction(claim.ActionID)
		if row.Status != string(actionPending) || row.Finished != nil {
			t.Fatalf("land action after unknown plus rejection = %+v, want pending", row)
		}
		if result := decodeActionResult(row.Result); result.ErrorKind != "" {
			t.Errorf("land result = %+v, want pending without branch-protected result", result)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events after unknown plus rejection = %+v, want none", events)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = %+v, want open passed", got)
		}
	})

	t.Run("protection fixed lands normally", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor, claim, seg := landingClaimFresh(t, env, nil)
		err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "protected"})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

		fixed := segmentBlockedClaimAgain(t, env)
		if err := segmentBlockedRecord(t, env, fixed, nil); err != nil {
			t.Fatalf("landing after protection fixed: %v", err)
		}
		if row := env.loadAction(fixed.ActionID); row.Status != string(actionDone) || row.Finished == nil {
			t.Errorf("land action after fix = %+v, want done", row)
		}
		got := env.loadSegment(seg.ID)
		if got.State != "landed" || got.Ended == nil {
			t.Errorf("segment after fix = %+v, want landed", got)
		}
		target := env.loadTarget("main")
		if target.TargetHead != seg.Head || target.LastLandedHead != seg.Head {
			t.Errorf("target after fix = %+v, want head %s", target, seg.Head)
		}
		events := env.events("main")
		var blocked, landed int
		for _, event := range events {
			switch event.Type {
			case eventTypeSegmentBlocked:
				blocked++
			case eventTypeSegmentLanded:
				landed++
			}
		}
		if blocked != 1 || landed != 1 || len(events) != 2 {
			t.Errorf("events after fix = %+v, want one segment_blocked and one segment_landed", events)
		}
	})

	t.Run("new segment after previous leaves passed computes independently", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor, claim, seg := landingClaimFresh(t, env, nil)
		err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "first segment"})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

		if _, cancelErr := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "rebuild", RequestedBy: "ops"}); cancelErr != nil {
			t.Fatalf("Cancel: %v", cancelErr)
		}
		if old := env.loadSegment(seg.ID); old.State != "voided" || old.Ended == nil {
			t.Fatalf("old segment = %+v, want voided", old)
		}

		next := env.seedSegment("main", "train/main/2", "base-0", "head-2", "passed", nil)
		nextClaim := segmentBlockedClaimAgain(t, env)
		if nextClaim.SegmentID != next.ID {
			t.Fatalf("next claim segment = %d, want %d", nextClaim.SegmentID, next.ID)
		}
		err = segmentBlockedRecord(t, env, nextClaim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "second segment"})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

		rows := segmentBlockedRows(t, env, "main")
		if len(rows) != 2 {
			t.Fatalf("segment_blocked rows = %+v, want one per segment", rows)
		}
		first := segmentBlockedPayloadFor(t, rows[0])
		second := segmentBlockedPayloadFor(t, rows[1])
		if first.SegmentID != seg.ID || first.Detail != "first segment" {
			t.Errorf("first payload = %+v, want segment %d first segment", first, seg.ID)
		}
		if second.SegmentID != next.ID || second.Detail != "second segment" {
			t.Errorf("second payload = %+v, want segment %d second segment", second, next.ID)
		}
	})

	t.Run("non-landing branch-protected produces no event", func(t *testing.T) {
		env := newActionTestEnv(t)
		env.act.Register(actionKindCreateCheckRequest, func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error) {
			return actionResult{}, "", &github.Error{Kind: github.BranchProtected, Status: 422, Message: "protected"}
		})
		id := env.enqueue(t, actionIntent{
			Kind:      actionKindCreateCheckRequest,
			Target:    "main",
			SegmentID: 1,
			Branch:    "train/main/1",
			Base:      "base-0",
			Head:      "head-1",
		})
		env.act.Kick()
		env.waitIdle(t)

		row := env.loadAction(t, id)
		if row.Status != string(actionFailed) || decodeActionResult(row.Result).ErrorKind != "branch-protected" {
			t.Fatalf("create_check_request action = %+v, want failed branch-protected", row)
		}
		var count int64
		if err := env.db.Table("train_events").Where("repo = ? AND type = ?", env.repo, eventTypeSegmentBlocked).Count(&count).Error; err != nil {
			t.Fatalf("counting segment_blocked events: %v", err)
		}
		if count != 0 {
			t.Errorf("segment_blocked count = %d, want 0 for non-landing branch-protected", count)
		}
	})

	t.Run("cleanup past retention keeps dedupe evidence for repeated rejection", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		env.svc.cfg.HistoryRetention = 30 * 24 * time.Hour
		env.svc.cfg.EventRetention = 45 * 24 * time.Hour
		actor, claim, seg := landingClaimFresh(t, env, nil)
		err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "first message"})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)
		if _, pauseErr := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"}); pauseErr != nil {
			t.Fatalf("Pause: %v", pauseErr)
		}

		env.clk.Advance(31 * 24 * time.Hour)
		loop := newCleanupLoop(env.svc)
		stats, err := loop.runRound(context.Background())
		if err != nil {
			t.Fatalf("runRound: %v", err)
		}
		if stats.actions != 0 {
			t.Errorf("cleanup deleted %d actions, want 0 while preserved action awaited segment end", stats.actions)
		}
		preserved := env.loadAction(claim.ActionID)
		if preserved.Status != string(actionFailed) {
			t.Fatalf("preserved land action = %+v, want failed", preserved)
		}
		status, statusErr := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if statusErr != nil {
			t.Fatalf("Status after cleanup: %v", statusErr)
		}
		if len(status.Segments) != 1 || status.Segments[0].BlockedBy != "branch_protected" ||
			status.Segments[0].BlockedDetail == nil || *status.Segments[0].BlockedDetail != "first message" {
			t.Errorf("status segments after cleanup = %+v, want branch_protected with first message", status.Segments)
		}

		if _, resumeErr := env.svc.Resume(context.Background(), ResumeRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"}); resumeErr != nil {
			t.Fatalf("Resume: %v", resumeErr)
		}
		second := segmentBlockedClaimAgain(t, env)
		if second.SegmentID != seg.ID {
			t.Fatalf("second claim segment = %d, want %d", second.SegmentID, seg.ID)
		}
		err = segmentBlockedRecord(t, env, second, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "second message"})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)

		rows := segmentBlockedRows(t, env, "main")
		if len(rows) != 1 {
			t.Fatalf("segment_blocked rows = %+v, want only the first rejection after cleanup", rows)
		}
		if payload := segmentBlockedPayloadFor(t, rows[0]); payload.SegmentID != seg.ID || payload.Detail != "first message" {
			t.Errorf("segment_blocked payload = %+v, want first message for segment %d", payload, seg.ID)
		}
		status, statusErr = env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if statusErr != nil {
			t.Fatalf("Status after repeated rejection: %v", statusErr)
		}
		if len(status.Segments) != 1 || status.Segments[0].BlockedBy != "branch_protected" ||
			status.Segments[0].BlockedDetail == nil || *status.Segments[0].BlockedDetail != "second message" {
			t.Errorf("status segments after repeated rejection = %+v, want branch_protected with second message", status.Segments)
		}
	})

	t.Run("cleanup removes preserved branch-protected action after segment ends", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.HistoryRetention = 30 * 24 * time.Hour
		env.svc.cfg.EventRetention = 45 * 24 * time.Hour
		actor, claim, seg := landingClaimFresh(t, env, nil)
		err := landingRecordWithLock(t, actor, claim, &github.Error{Kind: github.BranchProtected, Status: 422, Message: "first message"})
		tickTestRequireProblem(t, err, http.StatusConflict, apperr.BranchProtected)
		env.clk.Advance(31 * 24 * time.Hour)

		loop := newCleanupLoop(env.svc)
		if _, err := loop.runRound(context.Background()); err != nil {
			t.Fatalf("first runRound: %v", err)
		}
		env.loadAction(claim.ActionID)
		if _, cancelErr := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "rebuild", RequestedBy: "ops"}); cancelErr != nil {
			t.Fatalf("Cancel: %v", cancelErr)
		}
		if _, err := loop.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound: %v", err)
		}
		for _, action := range env.actions("main") {
			if action.ID == claim.ActionID {
				t.Errorf("preserved branch-protected action %d still present after segment ended", claim.ActionID)
			}
		}
	})

	t.Run("existing blocked detail and action rows stay unchanged", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		observed := tickTestBase.Add(-time.Hour)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		const oldError = "github: branch-protected (422): old format message"
		oldID := landingSeedLandActionRaw(t, env, "main", seg.ID, seg.Branch, seg.Base, seg.Head, seg.Head,
			string(actionFailed), tickTestBase.Add(-time.Minute), &actionResult{Error: oldError, ErrorKind: "branch-protected"})

		status, statusErr := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if statusErr != nil {
			t.Fatalf("Status: %v", statusErr)
		}
		if len(status.Segments) != 1 || status.Segments[0].BlockedBy != "branch_protected" ||
			status.Segments[0].BlockedDetail == nil || *status.Segments[0].BlockedDetail != oldError {
			t.Errorf("status segments = %+v, want old blocked detail unchanged", status.Segments)
		}
		row := env.loadAction(oldID)
		if result := decodeActionResult(row.Result); result.ErrorKind != "branch-protected" || result.Error != oldError {
			t.Errorf("old action result = %+v, want unchanged %q", result, oldError)
		}
	})
}
