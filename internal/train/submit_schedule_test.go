package train

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

const submitScheduleFailedLogText = "train schedule after submission failed"

type submitTestScheduleCall struct {
	ctx   context.Context
	svc   *Service
	arb   failureArbiterRuntime
	act   actionRuntime
	actor *targetActor
	st    *tickState
	now   time.Time
}

type submitTestRecordingStages struct {
	mu        sync.Mutex
	calls     []submitTestScheduleCall
	pollCalls int
	err       error
}

func (s *submitTestRecordingStages) pollChecks(context.Context, *Service, failureArbiterRuntime, actionRuntime, *targetActor, *tickState, time.Time) error {
	s.mu.Lock()
	s.pollCalls++
	s.mu.Unlock()
	return nil
}

func (s *submitTestRecordingStages) schedule(ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, actor *targetActor, st *tickState, now time.Time) error {
	s.mu.Lock()
	s.calls = append(s.calls, submitTestScheduleCall{
		ctx: ctx, svc: svc, arb: arb, act: act, actor: actor, st: st, now: now,
	})
	err := s.err
	s.mu.Unlock()
	return err
}

func (s *submitTestRecordingStages) snapshot() []submitTestScheduleCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]submitTestScheduleCall(nil), s.calls...)
}

func (s *submitTestRecordingStages) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *submitTestRecordingStages) pollCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pollCalls
}

func submitScheduleWarnRecords(env *submitTestEnv) []submitTestLogRecord {
	var out []submitTestLogRecord
	for _, record := range env.logs.snapshot() {
		if record.msg == submitScheduleFailedLogText {
			out = append(out, record)
		}
	}
	return out
}

func submitRequireScheduleWarn(t *testing.T, record submitTestLogRecord, target string, segmentID int64) {
	t.Helper()
	if record.level != slog.LevelWarn {
		t.Fatalf("schedule failure log level = %s, want WARN: %#v", record.level, record)
	}
	if got := record.attrs["target"]; got != target {
		t.Errorf("schedule failure log target = %q, want %q", got, target)
	}
	if got := fmt.Sprint(record.attrs["segment_id"]); got != fmt.Sprint(segmentID) {
		t.Errorf("schedule failure log segment_id = %q, want %d", got, segmentID)
	}
	if got := fmt.Sprint(record.attrs["error"]); got == "" {
		t.Errorf("schedule failure log error is empty: %#v", record)
	}
}

// TestSubmitScheduleSeamInvokedForAcceptedSubmissions checks accepted normal and urgent submissions queue one schedule pass while replays and rejects do not.
func TestSubmitScheduleSeamInvokedForAcceptedSubmissions(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	urgentHead := submitTestSHA('4')
	gh := newSubmitTestGitHub(map[string]string{
		"main":              base,
		"train/main/1":      seg1,
		"train/main/2":      seg2,
		"train/main/urgent": urgentHead,
	})
	stages := &submitTestRecordingStages{}
	env := newSubmitTestService(t, submitTestServiceOptions{gh: gh, stages: stages, start: true})

	req1 := SubmitRequest{
		Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev",
	}
	resp, err := env.svc.Submit(context.Background(), req1)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if resp.State != "accepted" {
		t.Fatalf("submit response state = %q, want accepted", resp.State)
	}
	submitTestWaitFor(t, "schedule seam call after normal submit", func() bool {
		return stages.count() == 1
	})
	submitWaitIdle(t, env)
	calls := stages.snapshot()
	if len(calls) != 1 {
		t.Fatalf("schedule calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.svc != env.svc || call.actor == nil || call.actor.target != "main" {
		t.Errorf("schedule call targets svc=%v actor=%+v, want service and main actor", call.svc, call.actor)
	}
	if call.arb != env.svc.arb || call.act != env.svc.act {
		t.Errorf("schedule call arb/act = %v/%v, want service instances", call.arb, call.act)
	}
	if call.st != nil {
		t.Errorf("schedule call tickState = %+v, want nil", call.st)
	}
	if !call.now.Equal(submitTestTime) {
		t.Errorf("schedule call now = %v, want %v", call.now, submitTestTime)
	}
	if call.ctx == nil {
		t.Error("schedule call context is nil")
	}
	if got := stages.pollCount(); got != 0 {
		t.Errorf("pollChecks calls = %d, want 0", got)
	}

	if _, err = env.svc.Submit(context.Background(), req1); err != nil {
		t.Fatalf("idempotent Submit: %v", err)
	}
	submitWaitIdle(t, env)
	if got := stages.count(); got != 1 {
		t.Errorf("schedule calls after replay = %d, want 1", got)
	}

	rejected := SubmitRequest{
		Target: "main", Branch: "train/main/2", Head: seg2, Base: submitTestSHA('9'), RequestedBy: "dev",
	}
	_, err = env.svc.Submit(context.Background(), rejected)
	submitCheckProblem(t, err, 409, "conflict")
	submitWaitIdle(t, env)
	if got := stages.count(); got != 1 {
		t.Errorf("schedule calls after rejected submit = %d, want 1", got)
	}

	urgentReq := SubmitRequest{
		Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: seg1,
		Mode: "urgent", Reason: "urgent schedule", RequestedBy: "dev",
	}
	urgentResp, err := env.svc.Submit(context.Background(), urgentReq)
	if err != nil {
		t.Fatalf("urgent Submit: %v", err)
	}
	if urgentResp.State != "accepted" {
		t.Fatalf("urgent response state = %q, want accepted", urgentResp.State)
	}
	submitTestWaitFor(t, "schedule seam call after urgent submit", func() bool {
		return stages.count() == 2
	})
	submitWaitIdle(t, env)
	if _, err = env.svc.Submit(context.Background(), urgentReq); err != nil {
		t.Fatalf("urgent idempotent Submit: %v", err)
	}
	submitWaitIdle(t, env)
	if got := stages.count(); got != 2 {
		t.Errorf("schedule calls after urgent replay = %d, want 2", got)
	}
	seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
	if err != nil || !found {
		t.Fatalf("loading segment: found=%v err=%v", found, err)
	}
	if seg.State != "accepted" || seg.Ended != nil {
		t.Errorf("normal segment after replay/reject = %+v, want accepted by schedule no-op seam", seg)
	}
}

// TestSubmitScheduleErrorLogsWarn checks a schedule seam error is logged without failing the accepted submission.
func TestSubmitScheduleErrorLogsWarn(t *testing.T) {
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	gh := newSubmitTestGitHub(map[string]string{
		"main":                      base,
		"train/main/schedule-error": head,
	})
	stages := &submitTestRecordingStages{err: errors.New("schedule read failed")}
	env := newSubmitTestService(t, submitTestServiceOptions{gh: gh, stages: stages, start: true})

	resp, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/schedule-error", Head: head, Base: base, RequestedBy: "dev",
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if resp.State != "accepted" || resp.SegmentID == 0 {
		t.Fatalf("response = %+v, want accepted segment", resp)
	}
	submitTestWaitFor(t, "failing schedule seam call", func() bool {
		return stages.count() == 1
	})
	submitWaitIdle(t, env)
	records := submitScheduleWarnRecords(env)
	if len(records) != 1 {
		t.Fatalf("schedule failure WARN records = %d, want 1: %#v", len(records), env.logs.snapshot())
	}
	submitRequireScheduleWarn(t, records[0], "main", resp.SegmentID)
	if got := fmt.Sprint(records[0].attrs["error"]); !strings.Contains(got, "schedule read failed") {
		t.Errorf("schedule failure log error = %q, want schedule read failed", got)
	}
	seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
	if err != nil || !found {
		t.Fatalf("loading segment: found=%v err=%v", found, err)
	}
	if seg.State != "accepted" {
		t.Errorf("segment state after schedule failure = %q, want accepted", seg.State)
	}
}

// TestSubmitScheduleMailboxFullLogsWarn checks queueSchedule returns immediately and logs a warning when the actor mailbox is full.
func TestSubmitScheduleMailboxFullLogsWarn(t *testing.T) {
	gh := newSubmitTestGitHub(map[string]string{"main": submitTestSHA('1')})
	stages := &submitTestRecordingStages{}
	env := newSubmitTestService(t, submitTestServiceOptions{gh: gh, stages: stages, start: true})
	actor, ok := env.svc.actorByTarget("main")
	if !ok {
		t.Fatal("default target actor was not created by Start")
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFn()
	if err := actor.submit(func() error {
		close(entered)
		<-release
		return nil
	}); err != nil {
		t.Fatalf("blocking actor: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(submitTestHang):
		t.Fatal("blocking actor task did not start")
	}
	for i := 0; i < actorMailboxCapacity; i++ {
		if err := actor.submit(func() error { return nil }); err != nil {
			t.Fatalf("filling actor mailbox at task %d: %v", i, err)
		}
	}

	const segmentID = int64(42)
	start := time.Now()
	env.svc.queueSchedule(context.Background(), actor, segmentID)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("queueSchedule took %s with a full mailbox, want immediate return", elapsed)
	}
	records := submitScheduleWarnRecords(env)
	if len(records) != 1 {
		t.Fatalf("schedule failure WARN records = %d, want 1: %#v", len(records), env.logs.snapshot())
	}
	submitRequireScheduleWarn(t, records[0], "main", segmentID)
	if got := fmt.Sprint(records[0].attrs["error"]); !strings.Contains(got, errActorMailboxFull.Error()) {
		t.Errorf("schedule failure log error = %q, want %q", got, errActorMailboxFull.Error())
	}
	if got := stages.count(); got != 0 {
		t.Errorf("schedule seam calls with full mailbox = %d, want 0", got)
	}
	releaseFn()
	submitWaitIdle(t, env)
	if got := stages.count(); got != 0 {
		t.Errorf("schedule seam calls after release = %d, want 0", got)
	}
}

// TestSubmitScheduleSilentWhenInactiveOrStopping checks queueSchedule does nothing before Start, while stopping and for nil inputs.
func TestSubmitScheduleSilentWhenInactiveOrStopping(t *testing.T) {
	base := submitTestSHA('1')
	gh := newSubmitTestGitHub(map[string]string{"main": base})

	t.Run("not started", func(t *testing.T) {
		stages := &submitTestRecordingStages{}
		env := newSubmitTestService(t, submitTestServiceOptions{gh: gh, stages: stages})
		actor := submitRegisterTarget(t, env, "main", base)
		env.svc.queueSchedule(context.Background(), actor, 7)
		submitWaitIdle(t, env)
		if got := stages.count(); got != 0 {
			t.Errorf("schedule seam calls before Start = %d, want 0", got)
		}
		if records := submitScheduleWarnRecords(env); len(records) != 0 {
			t.Errorf("schedule warnings before Start = %+v, want none", records)
		}
	})

	t.Run("stopping flag set", func(t *testing.T) {
		stages := &submitTestRecordingStages{}
		env := newSubmitTestService(t, submitTestServiceOptions{gh: gh, stages: stages, start: true})
		actor, ok := env.svc.actorByTarget("main")
		if !ok {
			t.Fatal("default target actor was not created by Start")
		}
		env.svc.mu.Lock()
		env.svc.stopping = true
		env.svc.mu.Unlock()
		t.Cleanup(func() {
			env.svc.mu.Lock()
			env.svc.stopping = false
			env.svc.mu.Unlock()
		})
		env.svc.queueSchedule(context.Background(), actor, 8)
		submitWaitIdle(t, env)
		if got := stages.count(); got != 0 {
			t.Errorf("schedule seam calls while stopping = %d, want 0", got)
		}
		if records := submitScheduleWarnRecords(env); len(records) != 0 {
			t.Errorf("schedule warnings while stopping = %+v, want none", records)
		}
	})

	t.Run("queued task skipped when stopping starts before it runs", func(t *testing.T) {
		stages := &submitTestRecordingStages{}
		env := newSubmitTestService(t, submitTestServiceOptions{gh: gh, stages: stages, start: true})
		actor, ok := env.svc.actorByTarget("main")
		if !ok {
			t.Fatal("default target actor was not created by Start")
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
		defer releaseFn()
		if err := actor.submit(func() error {
			close(entered)
			<-release
			return nil
		}); err != nil {
			t.Fatalf("blocking actor: %v", err)
		}
		select {
		case <-entered:
		case <-time.After(submitTestHang):
			t.Fatal("blocking actor task did not start")
		}
		env.svc.queueSchedule(context.Background(), actor, 9)
		env.svc.mu.Lock()
		env.svc.stopping = true
		env.svc.mu.Unlock()
		t.Cleanup(func() {
			env.svc.mu.Lock()
			env.svc.stopping = false
			env.svc.mu.Unlock()
		})
		releaseFn()
		submitWaitIdle(t, env)
		if got := stages.count(); got != 0 {
			t.Errorf("schedule seam calls after stopping = %d, want 0", got)
		}
		if records := submitScheduleWarnRecords(env); len(records) != 0 {
			t.Errorf("schedule warnings after stopping = %+v, want none", records)
		}
	})

	t.Run("nil inputs", func(t *testing.T) {
		stages := &submitTestRecordingStages{}
		env := newSubmitTestService(t, submitTestServiceOptions{gh: gh, stages: stages})
		actor := submitRegisterTarget(t, env, "main", base)
		var nilSvc *Service
		nilSvc.queueSchedule(context.Background(), actor, 10)
		env.svc.queueSchedule(context.Background(), nil, 11)
		if got := stages.count(); got != 0 {
			t.Errorf("schedule seam calls for nil inputs = %d, want 0", got)
		}
	})
}
