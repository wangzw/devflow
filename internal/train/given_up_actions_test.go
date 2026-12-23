package train

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

const givenUpHangTimeout = 10 * time.Second

type givenUpManualDeadlineContext struct {
	context.Context
	done chan struct{}
	mu   sync.Mutex
	err  error
}

func givenUpNewManualDeadlineContext() *givenUpManualDeadlineContext {
	return &givenUpManualDeadlineContext{Context: context.Background(), done: make(chan struct{})}
}

func (c *givenUpManualDeadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *givenUpManualDeadlineContext) Done() <-chan struct{} { return c.done }

func (c *givenUpManualDeadlineContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *givenUpManualDeadlineContext) expire(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err = err
	close(c.done)
}

func givenUpWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(givenUpHangTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// givenUpArmUpdateCallback runs hook on the nth update, closes the returned
// channel, and blocks the transaction until unblock is called.
func givenUpArmUpdateCallback(t *testing.T, db *gorm.DB, name string, nth int32, hook func()) (<-chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var count int32
	var hookOnce sync.Once
	if err := db.Callback().Update().Before("gorm:update").Register(name, func(*gorm.DB) {
		if atomic.AddInt32(&count, 1) != nth {
			return
		}
		hookOnce.Do(func() {
			hook()
			close(started)
			<-release
		})
	}); err != nil {
		t.Fatalf("registering update callback %s: %v", name, err)
	}
	return started, unblock
}

func givenUpAssertOperationWaitsForCommit(t *testing.T, label string, started <-chan struct{}, unblock func(), done <-chan error) error {
	t.Helper()
	givenUpWaitSignal(t, started, label+" update callback")
	select {
	case err := <-done:
		unblock()
		t.Fatalf("%s returned before the transaction finished: %v", label, err)
	case <-time.After(100 * time.Millisecond):
	}
	unblock()
	select {
	case err := <-done:
		return err
	case <-time.After(givenUpHangTimeout):
		t.Fatalf("%s did not return after the transaction finished", label)
		return nil
	}
}

// TestCancelCascadeContinuesWhenContextCanceledAfterLastCheck checks that canceling the context during the last segment update does not stop the already checked cascade void.
func TestCancelCascadeContinuesWhenContextCanceledAfterLastCheck(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	_, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{
		{State: "accepted"},
		{State: "checking"},
	})
	if len(segs) != 2 {
		t.Fatalf("seeded segments = %d, want 2", len(segs))
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_cancel_cascade_after_last_check", int32(len(segs)), cancel)
	var resp CancelResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Cancel(ctx, CancelRequest{
			ID:          segs[0].ID,
			Reason:      "withdraw",
			RequestedBy: "engineer/session-a",
		})
		done <- err
	}()
	err := givenUpAssertOperationWaitsForCommit(t, "Cancel", started, unblock, done)
	if err != nil {
		t.Fatalf("Cancel with a canceled context after the last check: %v", err)
	}
	wantVoided := []int64{segs[0].ID, segs[1].ID}
	if !slices.Equal(resp.VoidedSegments, wantVoided) {
		t.Errorf("Cancel voided_segments = %v, want %v", resp.VoidedSegments, wantVoided)
	}
	if resp.NextBase != "target-head" {
		t.Errorf("Cancel next_base = %q, want target-head", resp.NextBase)
	}
	for _, id := range wantVoided {
		row, found, err := env.svc.store.segmentByID(env.db, env.repo, id)
		if err != nil || !found || row.State != "voided" || row.Ended == nil {
			t.Errorf("segment %d after cancel = %+v found=%v err=%v, want voided", id, row, found, err)
		}
	}
	events := wi1Events(t, env, "main")
	if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "segment_voided" {
		t.Fatalf("events after cancel = %+v, want two segment_voided", events)
	}
	if target := wi1LoadTarget(t, env, "main"); target.LastCursor != events[1].ID {
		t.Errorf("target last_cursor = %d, want %d", target.LastCursor, events[1].ID)
	}
}

// TestCancelCascadeRollsBackWhenContextCanceledBetweenSegments checks that canceling the context before the next segment check rolls back the whole cascade without changing state.
func TestCancelCascadeRollsBackWhenContextCanceledBetweenSegments(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	_, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{
		{State: "accepted"},
		{State: "accepted"},
		{State: "accepted"},
	})
	targetBefore := wi1LoadTarget(t, env, "main")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_cancel_cascade_middle", 1, cancel)
	var resp CancelResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Cancel(ctx, CancelRequest{
			ID:          segs[0].ID,
			Reason:      "withdraw",
			RequestedBy: "engineer/session-a",
		})
		done <- err
	}()
	opErr := givenUpAssertOperationWaitsForCommit(t, "Cancel", started, unblock, done)
	if opErr == nil {
		t.Fatalf("Cancel with a canceled context between segments succeeded with %+v", resp)
	}
	code, status, ext := wi1ProblemCode(t, opErr)
	if code != apperr.ProblemType(apperr.Internal) || status != http.StatusInternalServerError || len(ext) != 0 {
		t.Errorf("problem = %q/%d ext=%v, want base 500", code, status, ext)
	}
	if len(resp.VoidedSegments) != 0 {
		t.Errorf("Cancel voided_segments = %v, want none", resp.VoidedSegments)
	}
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), givenUpHangTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle after rolled-back cancel: %v", err)
	}
	for _, want := range segs {
		row, found, err := env.svc.store.segmentByID(env.db, env.repo, want.ID)
		if err != nil || !found || row.State != "accepted" || row.Ended != nil || row.Why != "" {
			t.Errorf("segment %d after rolled-back cancel = %+v found=%v err=%v, want unchanged", want.ID, row, found, err)
		}
	}
	targetAfter, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
	if err != nil || !found || targetAfter.NextBase != targetBefore.NextBase || targetAfter.LastCursor != targetBefore.LastCursor {
		t.Errorf("target after rolled-back cancel = %+v found=%v err=%v, want next_base %q", targetAfter, found, err, targetBefore.NextBase)
	}
	if events := wi1Events(t, env, "main"); len(events) != 0 {
		t.Errorf("events after rolled-back cancel = %+v, want none", events)
	}
	if actions := wi1Actions(t, env, "main"); len(actions) != 0 {
		t.Errorf("actions after rolled-back cancel = %+v, want none", actions)
	}
}

// TestPauseCanceledDuringCommitReturnsTrueResult checks that a canceled pause whose transaction already started waits and returns the committed result.
func TestPauseCanceledDuringCommitReturnsTrueResult(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_pause_canceled_during_commit", 1, cancel)
	var resp PauseResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
		done <- err
	}()
	if err := givenUpAssertOperationWaitsForCommit(t, "Pause", started, unblock, done); err != nil {
		t.Fatalf("Pause with a canceled context: %v", err)
	}
	if resp.State != "paused" || resp.Reason != "maintenance" || !resp.Since.Equal(env.now()) {
		t.Errorf("Pause response = %+v, want paused at %v", resp, env.now())
	}
	row := wi1LoadTarget(t, env, "main")
	if !row.Paused || row.PausedReason != "maintenance" || row.PausedSince == nil || !row.PausedSince.Equal(env.now()) {
		t.Errorf("target after canceled pause = %+v, want paused", row)
	}
	events := wi1Events(t, env, "main")
	if len(events) != 1 || events[0].Type != "target_paused" {
		t.Errorf("events after canceled pause = %+v, want one target_paused", events)
	}
}

// TestPauseDeadlineDuringCommitReturnsTrueResult checks that an expired pause context whose transaction already started waits and returns the committed result.
func TestPauseDeadlineDuringCommitReturnsTrueResult(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	ctx := givenUpNewManualDeadlineContext()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_pause_deadline_during_commit", 1, func() {})
	var resp PauseResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "deadline", RequestedBy: "ops"})
		done <- err
	}()
	givenUpWaitSignal(t, started, "Pause update callback")
	ctx.expire(context.DeadlineExceeded)
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("Pause context error = %v, want deadline exceeded", ctx.Err())
	}
	select {
	case err := <-done:
		unblock()
		t.Fatalf("Pause returned before the transaction finished after deadline: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Pause after deadline expired during commit: %v", err)
		}
	case <-time.After(givenUpHangTimeout):
		t.Fatal("Pause did not return after the transaction finished")
	}
	if resp.State != "paused" || resp.Reason != "deadline" {
		t.Errorf("Pause response = %+v, want paused with reason deadline", resp)
	}
	row := wi1LoadTarget(t, env, "main")
	if !row.Paused || row.PausedReason != "deadline" {
		t.Errorf("target after deadline pause = %+v, want paused", row)
	}
	events := wi1Events(t, env, "main")
	if len(events) != 1 || events[0].Type != "target_paused" {
		t.Errorf("events after deadline pause = %+v, want one target_paused", events)
	}
}

// TestResumeCanceledDuringCommitReturnsTrueResult checks that a canceled resume whose transaction already started waits and returns the committed result.
func TestResumeCanceledDuringCommitReturnsTrueResult(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	row := wi1LoadTarget(t, env, "main")
	pausedAt := env.now().Add(-time.Minute)
	row.Paused = true
	row.PausedSince = wi1TimePtr(pausedAt)
	row.PausedReason = "maintenance"
	row.Updated = env.now()
	if err := env.svc.store.updateTarget(env.db, row); err != nil {
		t.Fatalf("seeding paused target: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_resume_canceled_during_commit", 1, cancel)
	var resp ResumeResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "done", RequestedBy: "ops"})
		done <- err
	}()
	if err := givenUpAssertOperationWaitsForCommit(t, "Resume", started, unblock, done); err != nil {
		t.Fatalf("Resume with a canceled context: %v", err)
	}
	if resp.State != "running" {
		t.Errorf("Resume state = %q, want running", resp.State)
	}
	rowAfter := wi1LoadTarget(t, env, "main")
	if rowAfter.Paused || rowAfter.PausedSince != nil || rowAfter.PausedReason != "" {
		t.Errorf("target after canceled resume = %+v, want pause cleared", rowAfter)
	}
	events := wi1Events(t, env, "main")
	if len(events) != 1 || events[0].Type != "target_resumed" {
		t.Errorf("events after canceled resume = %+v, want one target_resumed", events)
	}
}

// TestRetryCanceledDuringCommitReturnsTrueResult checks that a canceled retry whose transaction already started waits and returns the committed result.
func TestRetryCanceledDuringCommitReturnsTrueResult(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	seg := env.seedSegment("train/main/retry-canceled", "head-retry", "segment", "failed", nil, func(row *segmentRow) {
		row.FailedAt = lcTimePtr(env.now)
	})
	wi2SeedRunFailure(t, env, seg.ID, 702, 1, `{"hosted":1}`)
	act := newActionExecutor(env.svc)
	registerRerunFailedJobsHandler(env.svc, act)
	env.svc.act = act
	env.svc.pendingActionHook = &wi2PendingHook{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_retry_canceled_during_commit", 2, cancel)
	var resp RetryResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Retry(ctx, RetryRequest{ID: seg.ID, RequestedBy: "ops"})
		done <- err
	}()
	if err := givenUpAssertOperationWaitsForCommit(t, "Retry", started, unblock, done); err != nil {
		t.Fatalf("Retry with a canceled context: %v", err)
	}
	if resp.State != "checking" {
		t.Errorf("Retry response = %+v, want checking", resp)
	}
	events := env.events()
	if len(events) != 1 || events[0].Type != "segment_retry_requested" {
		t.Errorf("events after canceled retry = %+v, want segment_retry_requested", events)
	}
	if target := wi2TargetRow(t, env); target.LastCursor != events[0].ID {
		t.Errorf("target last_cursor = %d, want %d", target.LastCursor, events[0].ID)
	}
	got := env.segment(seg.ID)
	if got.State != "checking" || got.FailedAt != nil {
		t.Errorf("segment after canceled retry = %+v, want checking with cleared failed_at", got)
	}
	actions := env.actions()
	if len(actions) != 1 || actions[0].Kind != actionKindRerunFailedJobs {
		t.Errorf("actions after canceled retry = %+v, want one rerun_failed_jobs row", actions)
	}
}

// TestRetryCanceledBeforeLastCheckRollsBack checks that canceling a retry before the last context check returns 500 and leaves segment, events and actions unchanged.
func TestRetryCanceledBeforeLastCheckRollsBack(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	seg := env.seedSegment("train/main/retry-canceled-early", "head-retry-early", "segment", "failed", nil, func(row *segmentRow) {
		row.FailedAt = lcTimePtr(env.now)
	})
	wi2SeedRunFailure(t, env, seg.ID, 704, 1, `{"hosted":1}`)
	act := newActionExecutor(env.svc)
	env.svc.act = act
	env.svc.pendingActionHook = &wi2PendingHook{}
	beforeSeg := env.segment(seg.ID)
	beforeTarget := wi2TargetRow(t, env)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_retry_canceled_before_last_check", 1, cancel)
	var resp RetryResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Retry(ctx, RetryRequest{ID: seg.ID, RequestedBy: "ops"})
		done <- err
	}()
	err := givenUpAssertOperationWaitsForCommit(t, "Retry", started, unblock, done)
	if err == nil {
		t.Fatalf("Retry canceled before the last context check succeeded with %+v", resp)
	}
	code, status, ext := wi1ProblemCode(t, err)
	if code != apperr.ProblemType(apperr.Internal) || status != http.StatusInternalServerError || len(ext) != 0 {
		t.Errorf("problem = %q/%d ext=%v, want base 500", code, status, ext)
	}
	if resp.State != "" {
		t.Errorf("Retry response = %+v, want zero value", resp)
	}
	got := env.segment(seg.ID)
	if got.State != beforeSeg.State || !wi1TimePtrEqual(got.FailedAt, beforeSeg.FailedAt) || got.Ended != nil || got.Why != "" {
		t.Errorf("segment after rolled-back retry = %+v, want unchanged from %+v", got, beforeSeg)
	}
	if target := wi2TargetRow(t, env); target.NextBase != beforeTarget.NextBase || target.LastCursor != beforeTarget.LastCursor {
		t.Errorf("target after rolled-back retry = %+v, want next_base %q last_cursor %d", target, beforeTarget.NextBase, beforeTarget.LastCursor)
	}
	if events := env.events(); len(events) != 0 {
		t.Errorf("events after rolled-back retry = %+v, want none", events)
	}
	if actions := env.actions(); len(actions) != 0 {
		t.Errorf("actions after rolled-back retry = %+v, want none", actions)
	}
}

// TestAcceptCanceledDuringCommitReturnsTrueResult checks that a canceled accept whose transaction already started waits and returns the committed result.
func TestAcceptCanceledDuringCommitReturnsTrueResult(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	seg := env.seedSegment("train/main/accept-canceled", "head-accept", "segment", "failed", nil, func(row *segmentRow) {
		row.FailedAt = lcTimePtr(env.now)
	})
	wi2SeedRunFailure(t, env, seg.ID, 703, 1, `{"hosted":1}`)
	env.svc.act = nil
	env.svc.pendingActionHook = nil
	env.svc.voidSegmentHook = nil

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_accept_canceled_during_commit", 1, cancel)
	var resp AcceptResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Accept(ctx, AcceptRequest{ID: seg.ID, Reason: "known flaky", RequestedBy: "ops"})
		done <- err
	}()
	if err := givenUpAssertOperationWaitsForCommit(t, "Accept", started, unblock, done); err != nil {
		t.Fatalf("Accept with a canceled context: %v", err)
	}
	if resp.State != "passed" {
		t.Errorf("Accept response = %+v, want passed", resp)
	}
	events := env.events()
	if len(events) != 1 || events[0].Type != "segment_passed" {
		t.Errorf("events after canceled accept = %+v, want segment_passed", events)
	}
	if target := wi2TargetRow(t, env); target.LastCursor != events[0].ID {
		t.Errorf("target last_cursor = %d, want %d", target.LastCursor, events[0].ID)
	}
	got := env.segment(seg.ID)
	if got.State != "passed" || !got.AcceptedFailure || got.AcceptReason != "known flaky" || got.FailedAt != nil {
		t.Errorf("segment after canceled accept = %+v, want passed with accepted failure", got)
	}
}

// TestSubmitNormalCanceledDuringCommitReturnsTrueResult checks that a canceled normal submit whose transaction already started waits and returns the accepted segment.
func TestSubmitNormalCanceledDuringCommitReturnsTrueResult(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	submitRegisterTarget(t, env, "main", base)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_submit_normal_canceled_during_commit", 1, cancel)
	var resp SubmitResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Submit(ctx, SubmitRequest{
			Target:      "main",
			Branch:      "train/main/1",
			Head:        seg1,
			Base:        base,
			Tag:         "issue-83",
			RequestedBy: "dev",
		})
		done <- err
	}()
	if err := givenUpAssertOperationWaitsForCommit(t, "Submit", started, unblock, done); err != nil {
		t.Fatalf("Submit with a canceled context: %v", err)
	}
	if resp.SegmentID == 0 || resp.State != "accepted" || resp.Position != 1 {
		t.Errorf("Submit response = %+v, want accepted at position 1", resp)
	}
	if len(resp.VoidedSegments) != 0 {
		t.Errorf("Submit voided_segments = %v, want none", resp.VoidedSegments)
	}
	events := submitStoredEvents(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 1 || events[0].Type != "segment_accepted" {
		t.Fatalf("events after canceled submit = %+v, want segment_accepted", events)
	}
	target, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if err != nil || !found || target.NextBase != seg1 || target.LastCursor != events[0].ID {
		t.Errorf("target after canceled submit = %+v found=%v err=%v, want next_base %s last_cursor %d", target, found, err, seg1, events[0].ID)
	}
	seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
	if err != nil || !found || seg.State != "accepted" || seg.Head != seg1 || seg.Tag != "issue-83" {
		t.Errorf("segment after canceled submit = %+v found=%v err=%v", seg, found, err)
	}
}

// TestSubmitUrgentCanceledDuringCommitReturnsTrueResult checks that a canceled urgent submit whose transaction already started waits and returns the accepted segment.
func TestSubmitUrgentCanceledDuringCommitReturnsTrueResult(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	urgentHead := submitTestSHA('4')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/2", seg2)
	env.gh.setBranch("train/main/urgent", urgentHead)
	submitRegisterTarget(t, env, "main", base)

	var open []SubmitResponse
	for _, req := range []SubmitRequest{
		{Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev"},
		{Target: "main", Branch: "train/main/2", Head: seg2, Base: seg1, RequestedBy: "dev"},
	} {
		resp, err := env.svc.Submit(context.Background(), req)
		if err != nil {
			t.Fatalf("seeding %s: %v", req.Branch, err)
		}
		open = append(open, resp)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, unblock := givenUpArmUpdateCallback(t, env.db, "test:given_up_submit_urgent_canceled_during_commit", 2, cancel)
	var resp SubmitResponse
	done := make(chan error, 1)
	go func() {
		var err error
		resp, err = env.svc.Submit(ctx, SubmitRequest{
			Target:      "main",
			Branch:      "train/main/urgent",
			Head:        urgentHead,
			Base:        base,
			Mode:        submitModeUrgent,
			Reason:      "hotfix",
			Tag:         "issue-83",
			RequestedBy: "dev",
		})
		done <- err
	}()
	if err := givenUpAssertOperationWaitsForCommit(t, "Submit urgent", started, unblock, done); err != nil {
		t.Fatalf("Urgent submit with a canceled context: %v", err)
	}
	if resp.SegmentID == 0 || resp.State != "accepted" || resp.Position != 1 {
		t.Errorf("Urgent submit response = %+v, want accepted at position 1", resp)
	}
	wantVoided := []int64{open[0].SegmentID, open[1].SegmentID}
	if !slices.Equal(resp.VoidedSegments, wantVoided) {
		t.Errorf("Urgent submit voided_segments = %v, want %v", resp.VoidedSegments, wantVoided)
	}
	events := submitStoredEvents(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 5 {
		t.Fatalf("events after canceled urgent submit = %d, want 5", len(events))
	}
	newEvents := events[2:]
	if newEvents[0].Type != "segment_voided" || newEvents[1].Type != "segment_voided" || newEvents[2].Type != "segment_accepted" {
		t.Fatalf("events after seeding = %+v, want two segment_voided then segment_accepted", newEvents)
	}
	target, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if err != nil || !found || target.NextBase != urgentHead || target.LastCursor != newEvents[2].ID {
		t.Errorf("target after canceled urgent submit = %+v found=%v err=%v, want next_base %s last_cursor %d", target, found, err, urgentHead, newEvents[2].ID)
	}
	for _, id := range wantVoided {
		voidedSeg, voidedFound, voidedErr := env.svc.store.segmentByID(env.db, env.svc.repoKey(), id)
		if voidedErr != nil || !voidedFound || voidedSeg.State != "voided" || voidedSeg.Ended == nil || voidedSeg.Why != "hotfix" {
			t.Errorf("voided segment %d after canceled urgent submit = %+v found=%v err=%v, want voided with reason hotfix", id, voidedSeg, voidedFound, voidedErr)
		}
	}
	seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
	if err != nil || !found || seg.State != "accepted" || seg.Kind != "urgent" || seg.Head != urgentHead || seg.Base != base {
		t.Errorf("segment after canceled urgent submit = %+v found=%v err=%v, want accepted urgent at %s", seg, found, err, urgentHead)
	}
}

// TestActorAbandonedQueuedCancelDoesNotVoid checks that a queued cancel withdrawn after the caller gives up never executes once the actor is free.
func TestActorAbandonedQueuedCancelDoesNotVoid(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	_, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{{State: "accepted"}})
	targetBefore := wi1LoadTarget(t, env, "main")
	segID := segs[0].ID
	actor, ok := env.svc.actorByTarget("main")
	if !ok || actor == nil {
		t.Fatal("actor for main is not running")
	}

	blockerStarted := make(chan struct{})
	blockerRelease := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(blockerRelease) }) }
	t.Cleanup(unblock)
	blockerDone := make(chan error, 1)
	go func() {
		blockerDone <- actor.run(context.Background(), func() error {
			close(blockerStarted)
			<-blockerRelease
			return nil
		})
	}()
	givenUpWaitSignal(t, blockerStarted, "actor blocker")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelDone := make(chan error, 1)
	go func() {
		_, err := env.svc.Cancel(ctx, CancelRequest{ID: segID, Reason: "withdraw", RequestedBy: "ops"})
		cancelDone <- err
	}()
	actorTestWaitPending(t, actor, 2)
	cancel()
	select {
	case err := <-cancelDone:
		if err == nil {
			t.Fatal("Cancel with a canceled context succeeded")
		}
		code, status, ext := wi1ProblemCode(t, err)
		if code != apperr.ProblemType(apperr.Internal) || status != http.StatusInternalServerError || len(ext) != 0 {
			t.Errorf("problem = %q/%d ext=%v, want base 500", code, status, ext)
		}
	case <-time.After(givenUpHangTimeout):
		t.Fatal("Cancel did not return after the caller canceled while queued")
	}
	unblock()
	select {
	case err := <-blockerDone:
		if err != nil {
			t.Fatalf("actor blocker: %v", err)
		}
	case <-time.After(givenUpHangTimeout):
		t.Fatal("actor blocker did not finish")
	}
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), givenUpHangTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle after abandoned cancel: %v", err)
	}
	seg, found, err := env.svc.store.segmentByID(env.db, env.repo, segID)
	if err != nil || !found || seg.State != "accepted" || seg.Ended != nil || seg.Why != "" {
		t.Errorf("segment after abandoned cancel = %+v found=%v err=%v, want unchanged", seg, found, err)
	}
	targetAfter, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
	if err != nil || !found || targetAfter.NextBase != targetBefore.NextBase || targetAfter.LastCursor != targetBefore.LastCursor {
		t.Errorf("target after abandoned cancel = %+v found=%v err=%v, want unchanged", targetAfter, found, err)
	}
	if events := wi1Events(t, env, "main"); len(events) != 0 {
		t.Errorf("events after abandoned cancel = %+v, want none", events)
	}
	if actions := wi1Actions(t, env, "main"); len(actions) != 0 {
		t.Errorf("actions after abandoned cancel = %+v, want none", actions)
	}
}

// TestActorWithdrawRaceWithDequeue checks that tasks racing withdrawal against dequeue either run once and return their result or never run and return the context error.
func TestActorWithdrawRaceWithDequeue(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	actor, ok := env.svc.actorByTarget("main")
	if !ok || actor == nil {
		t.Fatal("actor for main is not running")
	}

	const rounds = 10
	const batch = actorMailboxCapacity
	for round := 0; round < rounds; round++ {
		blockerStarted := make(chan struct{})
		blockerRelease := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(blockerRelease) }) }
		blockerDone := make(chan error, 1)
		go func() {
			blockerDone <- actor.run(context.Background(), func() error {
				close(blockerStarted)
				<-blockerRelease
				return nil
			})
		}()
		givenUpWaitSignal(t, blockerStarted, "actor blocker")

		type taskOutcome struct {
			index int
			err   error
		}
		executed := make([]int32, batch)
		cancels := make([]context.CancelFunc, batch)
		outcomes := make(chan taskOutcome, batch)
		for i := 0; i < batch; i++ {
			ctx, cancel := context.WithCancel(context.Background())
			cancels[i] = cancel
			idx := i
			go func() {
				err := actor.run(ctx, func() error {
					atomic.AddInt32(&executed[idx], 1)
					return nil
				})
				outcomes <- taskOutcome{index: idx, err: err}
			}()
		}
		actorTestWaitPending(t, actor, batch+1)

		start := make(chan struct{})
		var cancelsWG sync.WaitGroup
		for _, cancel := range cancels {
			cancelsWG.Add(1)
			go func(cancel context.CancelFunc) {
				defer cancelsWG.Done()
				<-start
				cancel()
			}(cancel)
		}
		go func() {
			<-start
			unblock()
		}()
		close(start)

		got := make([]taskOutcome, 0, batch)
		for len(got) < batch {
			select {
			case outcome := <-outcomes:
				got = append(got, outcome)
			case <-time.After(givenUpHangTimeout):
				unblock()
				t.Fatalf("round %d: timed out waiting for abandoned tasks, got %d of %d", round, len(got), batch)
			}
		}
		cancelsWG.Wait()
		select {
		case err := <-blockerDone:
			if err != nil {
				t.Fatalf("round %d: actor blocker: %v", round, err)
			}
		case <-time.After(givenUpHangTimeout):
			unblock()
			t.Fatalf("round %d: actor blocker did not finish", round)
		}
		drained := make(chan error, 1)
		go func() {
			drained <- actor.run(context.Background(), func() error { return nil })
		}()
		select {
		case err := <-drained:
			if err != nil {
				t.Fatalf("round %d: draining actor queue: %v", round, err)
			}
		case <-time.After(givenUpHangTimeout):
			t.Fatalf("round %d: timed out draining actor queue", round)
		}
		for _, outcome := range got {
			finalExecuted := atomic.LoadInt32(&executed[outcome.index])
			switch {
			case outcome.err == nil:
				if finalExecuted != 1 {
					t.Errorf("round %d task %d returned success with final executed=%d, want 1", round, outcome.index, finalExecuted)
				}
			case errors.Is(outcome.err, context.Canceled):
				if finalExecuted != 0 {
					t.Errorf("round %d task %d returned context error with final executed=%d, want 0", round, outcome.index, finalExecuted)
				}
			default:
				t.Errorf("round %d task %d error = %v, want nil or context.Canceled", round, outcome.index, outcome.err)
			}
		}
	}
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), givenUpHangTimeout)
	defer cancelIdle()
	if err := env.svc.WaitIdle(idleCtx); err != nil {
		t.Fatalf("WaitIdle after withdraw race: %v", err)
	}
}
