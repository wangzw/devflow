package train

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

func submitWindowTestSubmitRequest(branch, base, head string) SubmitRequest {
	return SubmitRequest{
		Target:      "main",
		Branch:      branch,
		Head:        head,
		Base:        base,
		Tag:         "a-tag",
		RequestedBy: "alice",
	}
}

func submitWindowTestHolderOfRow(t *testing.T, row submitWindowRow) SubmitWindowHolder {
	t.Helper()
	if row.ExpiresAt == nil {
		t.Fatalf("window row %d has nil expires_at", row.ID)
	}
	return SubmitWindowHolder{Tag: row.Tag, RequestedBy: row.RequestedBy, ExpiresAt: *row.ExpiresAt}
}

func submitWindowTestAssertHeldProblem(t *testing.T, err error, holder SubmitWindowHolder, nextBase string) *apperr.Error {
	t.Helper()
	perr := submitWindowTestAssertProblem(t, err, apperr.Conflict, http.StatusConflict, "submit window is held")
	if perr.Detail != "another session holds the submit window for this target; claim the window and submit when it is granted" {
		t.Errorf("problem detail = %q", perr.Detail)
	}
	raw, ok := perr.Extensions["window_holder"]
	if !ok {
		t.Fatalf("problem extensions lack window_holder: %v", perr.Extensions)
	}
	got, ok := raw.(SubmitWindowHolder)
	if !ok {
		t.Fatalf("problem extension window_holder = %#v (%T), want SubmitWindowHolder", raw, raw)
	}
	if got.Tag != holder.Tag || got.RequestedBy != holder.RequestedBy || !got.ExpiresAt.Equal(holder.ExpiresAt) {
		t.Errorf("window_holder = %+v, want %+v", got, holder)
	}
	if gotBase := submitExtString(t, perr.Extensions, "next_base"); gotBase != nextBase {
		t.Errorf("next_base = %q, want %q", gotBase, nextBase)
	}
	return perr
}

// TestSubmitRejectedWhileOtherHoldsWindow checks normal submits from another
// session, a sessionless caller and a queued caller get the window-held 409.
func TestSubmitRejectedWhileOtherHoldsWindow(t *testing.T) {
	ctx := context.Background()
	base := submitTestSHA('1')
	head := submitTestSHA('2')

	setup := func(t *testing.T) (*submitTestEnv, *submitWindowTestSessions, submitWindowRow) {
		t.Helper()
		env, sess := newSubmitWindowTestEnv(t, nil)
		env.gh.setBranch("train/main/seg-a", head)
		sess.setCaller(102)
		if _, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-tag", RequestedBy: "bob"}); err != nil {
			t.Fatalf("B Claim: %v", err)
		}
		return env, sess, submitWindowTestRows(t, env, "main")[0]
	}
	assertRejected := func(t *testing.T, env *submitTestEnv, held submitWindowRow) {
		t.Helper()
		_, err := env.svc.Submit(ctx, submitWindowTestSubmitRequest("train/main/seg-a", base, head))
		submitWindowTestAssertHeldProblem(t, err, submitWindowTestHolderOfRow(t, held), base)
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments after rejected submit = %d, want 0", got)
		}
		if calls := len(env.ext.records()); calls != 0 {
			t.Errorf("ValidateSegmentLinear calls = %d, want 0 after window rejection", calls)
		}
		after := submitWindowTestRowByID(t, env, held.ID)
		if after.State != string(submitWindowHeld) || after.Submitted != 0 || after.SegmentID != nil {
			t.Errorf("held window changed after rejection: %+v", after)
		}
	}

	t.Run("other session", func(t *testing.T) {
		env, sess, held := setup(t)
		sess.setCaller(101)
		assertRejected(t, env, held)
	})

	t.Run("no session", func(t *testing.T) {
		env, sess, held := setup(t)
		sess.setRequireErr(apperr.New(apperr.NoSessionKey, "session has no identifier"))
		assertRejected(t, env, held)
	})

	t.Run("queued caller", func(t *testing.T) {
		env, sess, held := setup(t)
		sess.setCaller(103)
		queued, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "c-tag", RequestedBy: "carol"})
		if err != nil {
			t.Fatalf("C Claim: %v", err)
		}
		if queued.State != "waiting" {
			t.Fatalf("C Claim state = %q, want waiting", queued.State)
		}
		assertRejected(t, env, held)
	})
}

// TestSubmitByHolderEndsWindow checks the holder's single-segment submit ends
// the window as submitted, hands it to the waiter and orders the events.
func TestSubmitByHolderEndsWindow(t *testing.T) {
	ctx := context.Background()
	env, sess := newSubmitWindowTestEnv(t, nil)
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	env.gh.setBranch("train/main/seg-a", head)

	sess.setCaller(101)
	held, err := env.svc.Claim(ctx, ClaimRequest{
		Target: "main", Tag: "a-tag", RequestedBy: "alice", Segments: submitWindowTestIntPtr(1),
	})
	if err != nil {
		t.Fatalf("A Claim: %v", err)
	}
	if held.State != "held" {
		t.Fatalf("A Claim state = %q, want held", held.State)
	}
	env.clk.Advance(30 * time.Second)
	sess.setCaller(102)
	waiting, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-tag", RequestedBy: "bob"})
	if err != nil {
		t.Fatalf("B Claim: %v", err)
	}
	if waiting.State != "waiting" {
		t.Fatalf("B Claim state = %q, want waiting", waiting.State)
	}
	submitNow := env.clk.Now()

	sess.setCaller(101)
	resp, err := env.svc.Submit(ctx, submitWindowTestSubmitRequest("train/main/seg-a", base, head))
	if err != nil {
		t.Fatalf("A Submit: %v", err)
	}
	if resp.SegmentID <= 0 || resp.State != "accepted" || resp.Position != 1 {
		t.Fatalf("A Submit response = %+v, want accepted segment at position 1", resp)
	}

	afterHeld := submitWindowTestRowByID(t, env, held.WindowID)
	if afterHeld.State != string(submitWindowEnded) || afterHeld.EndReason == nil || *afterHeld.EndReason != "submitted" {
		t.Fatalf("holder row after submit = %+v, want ended/submitted", afterHeld)
	}
	if afterHeld.Submitted != 1 || afterHeld.SegmentID == nil || *afterHeld.SegmentID != resp.SegmentID {
		t.Errorf("holder row submitted/segment = %d/%v, want 1/%d", afterHeld.Submitted, afterHeld.SegmentID, resp.SegmentID)
	}
	submitWindowTestAssertTime(t, "holder ended_at", afterHeld.EndedAt, submitNow)

	afterNext := submitWindowTestRowByID(t, env, waiting.WindowID)
	if afterNext.State != string(submitWindowHeld) {
		t.Errorf("waiting row state = %q, want held", afterNext.State)
	}
	submitWindowTestAssertTime(t, "waiting granted_at", afterNext.GrantedAt, submitNow)
	wantExpires := submitNow.Add(env.svc.cfg.SubmitWindowTimeout)
	submitWindowTestAssertTime(t, "waiting expires_at", afterNext.ExpiresAt, wantExpires)

	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 5 {
		t.Fatalf("events = %d, want 5", len(events))
	}
	wantTypes := []string{
		eventTypeSubmitWindowGranted, eventTypeSubmitWindowClaimed,
		"segment_accepted", eventTypeSubmitWindowEnded, eventTypeSubmitWindowGranted,
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Errorf("event %d type = %q, want %q", i, events[i].Type, want)
		}
	}
	for _, row := range events[2:] {
		eventMetadataAssertActor(t, row, 101)
	}
	submitWindowTestAssertEventSession(t, events[0], 101)
	submitWindowTestAssertEventSession(t, events[1], 102)
	submitWindowTestAssertEventSession(t, events[3], 101)
	submitWindowTestAssertEventSession(t, events[4], 102)

	endedPayload := submitWindowTestEndedPayload(t, events[3])
	if endedPayload.WindowID != held.WindowID || endedPayload.Tag != "a-tag" || endedPayload.RequestedBy != "alice" ||
		endedPayload.EndReason != "submitted" || endedPayload.Segments != 1 || endedPayload.Submitted != 1 {
		t.Errorf("ended payload = %+v, want window %d submitted 1 of 1", endedPayload, held.WindowID)
	}
	if endedPayload.SubmittedSegmentID == nil || *endedPayload.SubmittedSegmentID != resp.SegmentID {
		t.Errorf("ended payload submitted_segment_id = %v, want %d", endedPayload.SubmittedSegmentID, resp.SegmentID)
	}
	grantedPayload := submitWindowTestGrantedPayload(t, events[4])
	if grantedPayload.WindowID != waiting.WindowID || grantedPayload.Tag != "b-tag" || grantedPayload.RequestedBy != "bob" ||
		grantedPayload.NextBase != head || !grantedPayload.Queued {
		t.Errorf("granted payload = %+v, want queued grant for waiter %d next_base %q", grantedPayload, waiting.WindowID, head)
	}
	submitWindowTestAssertTimeValue(t, "granted payload expires_at", grantedPayload.ExpiresAt, wantExpires)
}

// TestSubmitByHolderCountsSegments checks two accepted segments count up to the
// requested total, keep the expiry after the first and end on the second.
func TestSubmitByHolderCountsSegments(t *testing.T) {
	ctx := context.Background()
	env, sess := newSubmitWindowTestEnv(t, nil)
	base := submitTestSHA('1')
	head1 := submitTestSHA('2')
	head2 := submitTestSHA('3')
	env.gh.setBranch("train/main/1", head1)
	env.gh.setBranch("train/main/2", head2)

	sess.setCaller(101)
	held, err := env.svc.Claim(ctx, ClaimRequest{
		Target: "main", Tag: "a-tag", RequestedBy: "alice", Segments: submitWindowTestIntPtr(2),
	})
	if err != nil {
		t.Fatalf("A Claim: %v", err)
	}
	initial := submitWindowTestRowByID(t, env, held.WindowID)
	sess.setCaller(102)
	waiting, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-tag", RequestedBy: "bob"})
	if err != nil {
		t.Fatalf("B Claim: %v", err)
	}
	if waiting.State != "waiting" {
		t.Fatalf("B Claim state = %q, want waiting", waiting.State)
	}

	sess.setCaller(101)
	first, err := env.svc.Submit(ctx, submitWindowTestSubmitRequest("train/main/1", base, head1))
	if err != nil {
		t.Fatalf("first Submit: %v", err)
	}
	if first.SegmentID <= 0 || first.State != "accepted" || first.Position != 1 {
		t.Fatalf("first response = %+v, want accepted at position 1", first)
	}
	afterFirst := submitWindowTestRowByID(t, env, held.WindowID)
	if afterFirst.State != string(submitWindowHeld) || afterFirst.Submitted != 1 || afterFirst.EndReason != nil || afterFirst.EndedAt != nil {
		t.Fatalf("holder row after first segment = %+v, want held with submitted 1", afterFirst)
	}
	if afterFirst.SegmentID == nil || *afterFirst.SegmentID != first.SegmentID {
		t.Errorf("holder segment_id after first = %v, want %d", afterFirst.SegmentID, first.SegmentID)
	}
	submitWindowTestAssertTime(t, "holder expires_at after first", afterFirst.ExpiresAt, *initial.ExpiresAt)
	waitingAfterFirst := submitWindowTestRowByID(t, env, waiting.WindowID)
	if waitingAfterFirst.State != string(submitWindowWaiting) {
		t.Errorf("waiting row state after first = %q, want waiting", waitingAfterFirst.State)
	}
	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 3 || events[2].Type != "segment_accepted" {
		t.Fatalf("events after first = %+v, want two claims and one segment_accepted", events)
	}

	second, err := env.svc.Submit(ctx, submitWindowTestSubmitRequest("train/main/2", head1, head2))
	if err != nil {
		t.Fatalf("second Submit: %v", err)
	}
	if second.SegmentID <= 0 || second.State != "accepted" || second.Position != 2 {
		t.Fatalf("second response = %+v, want accepted at position 2", second)
	}
	afterSecond := submitWindowTestRowByID(t, env, held.WindowID)
	if afterSecond.State != string(submitWindowEnded) || afterSecond.EndReason == nil || *afterSecond.EndReason != "submitted" {
		t.Fatalf("holder row after second = %+v, want ended/submitted", afterSecond)
	}
	if afterSecond.Submitted != 2 || afterSecond.SegmentID == nil || *afterSecond.SegmentID != second.SegmentID {
		t.Errorf("holder row after second submitted/segment = %d/%v, want 2/%d", afterSecond.Submitted, afterSecond.SegmentID, second.SegmentID)
	}
	afterWaiting := submitWindowTestRowByID(t, env, waiting.WindowID)
	if afterWaiting.State != string(submitWindowHeld) {
		t.Errorf("waiting row state after second = %q, want held", afterWaiting.State)
	}

	events = eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 6 {
		t.Fatalf("events after second = %d, want 6", len(events))
	}
	wantTypes := []string{
		eventTypeSubmitWindowGranted, eventTypeSubmitWindowClaimed,
		"segment_accepted", "segment_accepted", eventTypeSubmitWindowEnded, eventTypeSubmitWindowGranted,
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Errorf("event %d type = %q, want %q", i, events[i].Type, want)
		}
	}
	endedPayload := submitWindowTestEndedPayload(t, events[4])
	if endedPayload.WindowID != held.WindowID || endedPayload.EndReason != "submitted" ||
		endedPayload.Segments != 2 || endedPayload.Submitted != 2 {
		t.Errorf("ended payload = %+v, want window %d submitted 2 of 2", endedPayload, held.WindowID)
	}
	if endedPayload.SubmittedSegmentID == nil || *endedPayload.SubmittedSegmentID != second.SegmentID {
		t.Errorf("ended payload submitted_segment_id = %v, want %d", endedPayload.SubmittedSegmentID, second.SegmentID)
	}
	grantedPayload := submitWindowTestGrantedPayload(t, events[5])
	if grantedPayload.WindowID != waiting.WindowID || !grantedPayload.Queued {
		t.Errorf("granted payload = %+v, want queued grant for waiter %d", grantedPayload, waiting.WindowID)
	}
}

// TestSubmitByHolderRejectedKeepsWindow checks a holder's stale-base rejection
// leaves the window submitted count and expiry unchanged.
func TestSubmitByHolderRejectedKeepsWindow(t *testing.T) {
	ctx := context.Background()
	env, sess := newSubmitWindowTestEnv(t, nil)
	base := submitTestSHA('1')
	staleBase := submitTestSHA('9')
	head := submitTestSHA('2')
	env.gh.setBranch("train/main/seg-a", head)

	sess.setCaller(101)
	held, err := env.svc.Claim(ctx, ClaimRequest{
		Target: "main", Tag: "a-tag", RequestedBy: "alice", Segments: submitWindowTestIntPtr(2),
	})
	if err != nil {
		t.Fatalf("A Claim: %v", err)
	}
	initial := submitWindowTestRowByID(t, env, held.WindowID)

	_, err = env.svc.Submit(ctx, submitWindowTestSubmitRequest("train/main/seg-a", staleBase, head))
	perr := submitWindowTestAssertProblem(t, err, apperr.Conflict, http.StatusConflict, "base is stale")
	if perr.Detail != "base must equal next_base" {
		t.Errorf("problem detail = %q, want base must equal next_base", perr.Detail)
	}
	if got := submitExtString(t, perr.Extensions, "next_base"); got != base {
		t.Errorf("next_base = %q, want %q", got, base)
	}

	after := submitWindowTestRowByID(t, env, held.WindowID)
	if after.State != string(submitWindowHeld) || after.Submitted != 0 || after.SegmentID != nil || after.EndReason != nil || after.EndedAt != nil {
		t.Errorf("window row after rejected submit = %+v, want held with submitted 0", after)
	}
	submitWindowTestAssertTime(t, "expires_at after rejection", after.ExpiresAt, *initial.ExpiresAt)
	if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
		t.Errorf("segments after rejected submit = %d, want 0", got)
	}
	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 1 || events[0].Type != eventTypeSubmitWindowGranted {
		t.Errorf("events after rejected submit = %+v, want only the claim grant", events)
	}
}

// TestUrgentSubmitIgnoresWindow checks urgent submits are accepted while
// another session holds the window and do not count for the holder.
func TestUrgentSubmitIgnoresWindow(t *testing.T) {
	ctx := context.Background()
	base := submitTestSHA('1')
	head := submitTestSHA('2')

	t.Run("accepted while another session holds", func(t *testing.T) {
		env, sess := newSubmitWindowTestEnv(t, nil)
		env.gh.setBranch("train/main/urgent", head)
		sess.setCaller(102)
		held, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-tag", RequestedBy: "bob"})
		if err != nil {
			t.Fatalf("B Claim: %v", err)
		}
		initial := submitWindowTestRowByID(t, env, held.WindowID)

		sess.setCaller(101)
		req := submitWindowTestSubmitRequest("train/main/urgent", base, head)
		req.Mode = submitModeUrgent
		req.Reason = "hotfix"
		resp, err := env.svc.Submit(ctx, req)
		if err != nil {
			t.Fatalf("urgent Submit: %v", err)
		}
		if resp.SegmentID <= 0 || resp.State != "accepted" || len(resp.VoidedSegments) != 0 {
			t.Fatalf("urgent response = %+v, want accepted with no voided segments", resp)
		}
		after := submitWindowTestRowByID(t, env, held.WindowID)
		if after.State != string(submitWindowHeld) || after.Submitted != 0 || after.SegmentID != nil || after.EndReason != nil || after.EndedAt != nil {
			t.Errorf("held window after urgent submit = %+v, want unchanged", after)
		}
		submitWindowTestAssertTime(t, "expires_at after urgent submit", after.ExpiresAt, *initial.ExpiresAt)
		events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
		if len(events) != 2 || events[1].Type != "segment_accepted" {
			t.Errorf("events after urgent submit = %+v, want claim grant and segment_accepted", events)
		}
	})

	t.Run("holder urgent submission is not counted", func(t *testing.T) {
		env, sess := newSubmitWindowTestEnv(t, nil)
		env.gh.setBranch("train/main/urgent", head)
		sess.setCaller(101)
		held, err := env.svc.Claim(ctx, ClaimRequest{
			Target: "main", Tag: "a-tag", RequestedBy: "alice", Segments: submitWindowTestIntPtr(1),
		})
		if err != nil {
			t.Fatalf("A Claim: %v", err)
		}
		initial := submitWindowTestRowByID(t, env, held.WindowID)

		req := submitWindowTestSubmitRequest("train/main/urgent", base, head)
		req.Mode = submitModeUrgent
		req.Reason = "hotfix"
		resp, err := env.svc.Submit(ctx, req)
		if err != nil {
			t.Fatalf("holder urgent Submit: %v", err)
		}
		if resp.SegmentID <= 0 || resp.State != "accepted" {
			t.Fatalf("holder urgent response = %+v, want accepted", resp)
		}
		after := submitWindowTestRowByID(t, env, held.WindowID)
		if after.State != string(submitWindowHeld) || after.Submitted != 0 || after.SegmentID != nil || after.EndReason != nil || after.EndedAt != nil {
			t.Errorf("holder window after urgent submit = %+v, want held with submitted 0", after)
		}
		submitWindowTestAssertTime(t, "expires_at after holder urgent", after.ExpiresAt, *initial.ExpiresAt)
		events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
		if len(events) != 2 || events[1].Type != "segment_accepted" {
			t.Errorf("events after holder urgent submit = %+v, want claim grant and segment_accepted", events)
		}
	})
}

// TestSubmitReplayBeforeWindowCheck checks an idempotent replay wins over the
// window-held rejection when another session later holds the window.
func TestSubmitReplayBeforeWindowCheck(t *testing.T) {
	ctx := context.Background()
	env, sess := newSubmitWindowTestEnv(t, nil)
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	env.gh.setBranch("train/main/seg-a", head)

	sess.setCaller(101)
	req := submitWindowTestSubmitRequest("train/main/seg-a", base, head)
	first, err := env.svc.Submit(ctx, req)
	if err != nil {
		t.Fatalf("first Submit: %v", err)
	}

	sess.setCaller(102)
	held, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-tag", RequestedBy: "bob"})
	if err != nil {
		t.Fatalf("B Claim: %v", err)
	}
	if held.State != "held" {
		t.Fatalf("B Claim state = %q, want held", held.State)
	}
	initial := submitWindowTestRowByID(t, env, held.WindowID)
	beforeEvents := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")

	sess.setCaller(101)
	replay, err := env.svc.Submit(ctx, req)
	if err != nil {
		t.Fatalf("replay Submit: %v, want idempotent replay", err)
	}
	if replay.SegmentID != first.SegmentID || replay.State != first.State ||
		replay.Position != first.Position || !replay.AcceptedAt.Equal(first.AcceptedAt) {
		t.Errorf("replay response = %+v, want original %+v", replay, first)
	}
	after := submitWindowTestRowByID(t, env, held.WindowID)
	if after.State != string(submitWindowHeld) || after.Submitted != 0 || after.SegmentID != nil {
		t.Errorf("held window after replay = %+v, want unchanged", after)
	}
	submitWindowTestAssertTime(t, "expires_at after replay", after.ExpiresAt, *initial.ExpiresAt)
	afterEvents := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(afterEvents) != len(beforeEvents) {
		t.Errorf("events after replay = %d, want %d", len(afterEvents), len(beforeEvents))
	}
}

// TestSubmitByTakeoverOfHolder checks a session taking over the holder may
// submit normally and its accepted segment counts against the held window.
func TestSubmitByTakeoverOfHolder(t *testing.T) {
	ctx := context.Background()
	env, sess := newSubmitWindowTestEnv(t, nil)
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	env.gh.setBranch("train/main/seg-a", head)

	sess.setCaller(101)
	held, err := env.svc.Claim(ctx, ClaimRequest{
		Target: "main", Tag: "a-tag", RequestedBy: "alice", Segments: submitWindowTestIntPtr(2),
	})
	if err != nil {
		t.Fatalf("A Claim: %v", err)
	}
	initial := submitWindowTestRowByID(t, env, held.WindowID)

	sess.setCurrent(map[session.SessionID]session.SessionID{101: 102})
	sess.setCaller(102)
	resp, err := env.svc.Submit(ctx, submitWindowTestSubmitRequest("train/main/seg-a", base, head))
	if err != nil {
		t.Fatalf("takeover Submit: %v", err)
	}
	if resp.SegmentID <= 0 || resp.State != "accepted" {
		t.Fatalf("takeover response = %+v, want accepted", resp)
	}
	after := submitWindowTestRowByID(t, env, held.WindowID)
	if after.SessionID != 101 {
		t.Errorf("window row session_id = %d, want original 101", after.SessionID)
	}
	if after.State != string(submitWindowHeld) || after.Submitted != 1 || after.EndReason != nil || after.EndedAt != nil {
		t.Errorf("window row after takeover submit = %+v, want held with submitted 1", after)
	}
	if after.SegmentID == nil || *after.SegmentID != resp.SegmentID {
		t.Errorf("window segment_id = %v, want %d", after.SegmentID, resp.SegmentID)
	}
	submitWindowTestAssertTime(t, "expires_at after takeover submit", after.ExpiresAt, *initial.ExpiresAt)
	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 2 || events[1].Type != "segment_accepted" {
		t.Errorf("events after takeover submit = %+v, want claim grant and segment_accepted", events)
	}
}

// TestSubmitRecheckSeesWindowHandedOver checks the write transaction rechecks
// the held window: a submit that passed the pre-check as holder is rejected
// when another session holds the window by commit time.
func TestSubmitRecheckSeesWindowHandedOver(t *testing.T) {
	ctx := context.Background()
	env, sess := newSubmitWindowTestEnv(t, nil)
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	env.gh.setBranch("train/main/race", head)

	sess.setCaller(101)
	held, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "a-tag", RequestedBy: "alice"})
	if err != nil {
		t.Fatalf("A Claim: %v", err)
	}
	sess.setCaller(102)
	waiting, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-tag", RequestedBy: "bob"})
	if err != nil {
		t.Fatalf("B Claim: %v", err)
	}

	entered, unblock := submitOutsideBlockValidation(t, env.ext)
	done := make(chan submitOutsideOutcome, 1)
	sess.setCaller(101)
	go func() {
		resp, err := env.svc.Submit(ctx, submitWindowTestSubmitRequest("train/main/race", base, head))
		done <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitSignal(t, entered, "submit validation")

	if _, err := env.svc.Release(ctx, ReleaseRequest{Target: "main"}); err != nil {
		unblock()
		t.Fatalf("A Release while submit waits: %v", err)
	}
	handed := submitWindowTestRowByID(t, env, waiting.WindowID)
	if handed.State != string(submitWindowHeld) || handed.Submitted != 0 {
		unblock()
		t.Fatalf("handed over window = %+v, want held with submitted 0", handed)
	}
	unblock()
	outcome := submitOutsideAwaited(t, done, "submit after handover")
	if outcome.err == nil {
		t.Fatalf("Submit after handover succeeded with %+v, want 409 submit window is held", outcome.resp)
	}
	submitWindowTestAssertHeldProblem(t, outcome.err, submitWindowTestHolderOfRow(t, handed), base)

	var segments int64
	if err := env.db.Table("train_segments").Count(&segments).Error; err != nil {
		t.Fatalf("counting segments: %v", err)
	}
	if segments != 0 {
		t.Errorf("segments = %d, want none", segments)
	}
	stillHeld := submitWindowTestRowByID(t, env, waiting.WindowID)
	if stillHeld.State != string(submitWindowHeld) || stillHeld.Submitted != 0 || stillHeld.SegmentID != nil {
		t.Errorf("holder row after rejected submit = %+v, want held with submitted 0", stillHeld)
	}
	ended := submitWindowTestRowByID(t, env, held.WindowID)
	if ended.State != string(submitWindowEnded) || ended.EndReason == nil || *ended.EndReason != "released" {
		t.Errorf("A row after release = %+v, want ended/released", ended)
	}
	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 4 || events[3].Type == "segment_accepted" {
		t.Fatalf("events = %+v, want four window events and no segment_accepted", events)
	}
}
