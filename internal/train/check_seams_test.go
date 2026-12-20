package train

import (
	"context"
	"testing"

	"github.com/wangzw/devflow/internal/external"
)

func TestCheckSeamsRegisterRuntimeHooks(t *testing.T) {
	if runtimeSeams.registerCheckActions == nil {
		t.Fatal("runtimeSeams.registerCheckActions = nil")
	}
	if _, ok := runtimeSeams.stages.(checkLifecycleStages); !ok {
		t.Fatalf("runtimeSeams.stages = %T, want checkLifecycleStages", runtimeSeams.stages)
	}
	if runtimeSeams.newArbiter != nil || runtimeSeams.newActionExecutor != nil ||
		runtimeSeams.newCleanupLoop != nil || runtimeSeams.newCapacityPoller != nil ||
		runtimeSeams.newRunFollower != nil || runtimeSeams.newStatusSource != nil ||
		runtimeSeams.newPostCommitHooks != nil {
		t.Error("check seams init populated hooks owned by other units")
	}
	if runtimeSeams.newTickExtension == nil || runtimeSeams.runTick == nil ||
		runtimeSeams.tryTick == nil || runtimeSeams.bootstrapRuntime == nil {
		t.Error("skeleton default hooks missing after check seams init")
	}

	act := newLCActionRuntime(nil)
	registerCheckActions(nil, nil, act)
	registerCheckActions(&Service{}, nil, nil)
	act.mu.Lock()
	empty := len(act.handlers)
	act.mu.Unlock()
	if empty != 0 {
		t.Fatal("registerCheckActions registered handlers for nil service or runtime")
	}

	registerCheckActions(&Service{}, nil, act)
	act.mu.Lock()
	createH := act.handlers[actionKindCreateCheckRequest]
	rerunH := act.handlers[actionKindRerunFailedJobs]
	act.mu.Unlock()
	if createH == nil || rerunH == nil {
		t.Fatalf("registered handlers create=%v rerun=%v, want both", createH != nil, rerunH != nil)
	}
	res, out, err := createH(context.Background(), nil, actionRow{Kind: actionKindCreateCheckRequest, Intent: "{}"})
	if err != nil || out != actionFailed || res.ErrorKind != "invalid-request" {
		t.Fatalf("create handler = (%+v, %q, %v), want invalid-request failure", res, out, err)
	}
	res, out, err = rerunH(context.Background(), nil, actionRow{Kind: actionKindRerunFailedJobs, Intent: "{}"})
	if err != nil || out != actionFailed || res.ErrorKind != "invalid-request" {
		t.Fatalf("rerun handler = (%+v, %q, %v), want invalid-request failure", res, out, err)
	}
}

func TestCheckSeamsWireRuntimeRegistersActions(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	db := newStoreTestDB(t)
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	opts := Options{
		Project: external.Project{ID: 61, Name: "acme/app", Target: "main"},
		Config:  cfg,
		DB:      db,
	}
	svc, err := New(opts)
	if err != nil {
		t.Fatalf("New with default seams: %v", err)
	}
	if _, ok := svc.stages().(checkLifecycleStages); !ok {
		t.Fatalf("default svc.stages() = %T, want checkLifecycleStages", svc.stages())
	}
	if svc.act != nil {
		t.Fatalf("default svc.act = %T, want nil", svc.act)
	}

	act := newLCActionRuntime(nil)
	actionCalls := 0
	checkCalls := 0
	seams := saved
	seams.newActionExecutor = func(s *Service) actionRuntime {
		actionCalls++
		if s == nil {
			t.Error("newActionExecutor received nil service")
		}
		return act
	}
	seams.registerCheckActions = func(s *Service, arb failureArbiterRuntime, a actionRuntime) {
		checkCalls++
		if s == nil || arb != nil || a != act {
			t.Errorf("registerCheckActions args = svc:%v arb:%T act:%T, want service/nil/act", s != nil, arb, a)
		}
		saved.registerCheckActions(s, arb, a)
	}
	runtimeSeams = seams

	svc2, err := New(opts)
	if err != nil {
		t.Fatalf("New with wired hooks: %v", err)
	}
	if actionCalls != 1 || checkCalls != 1 {
		t.Fatalf("hook calls action=%d checks=%d, want 1 and 1", actionCalls, checkCalls)
	}
	if svc2.act != act {
		t.Fatalf("svc.act = %T, want wired action runtime", svc2.act)
	}
	if _, ok := svc2.stages().(checkLifecycleStages); !ok {
		t.Fatalf("svc.stages() = %T, want checkLifecycleStages", svc2.stages())
	}
	act.mu.Lock()
	_, hasCreate := act.handlers[actionKindCreateCheckRequest]
	_, hasRerun := act.handlers[actionKindRerunFailedJobs]
	act.mu.Unlock()
	if !hasCreate || !hasRerun {
		t.Fatalf("wired handlers create=%v rerun=%v, want both", hasCreate, hasRerun)
	}
}

func TestCheckSeamsStagesDispatch(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	seg := env.seedSegment("train/main/seam-schedule", "head-seam-schedule", "segment", "accepted", nil, nil)
	stages := env.svc.stages()
	if _, ok := stages.(checkLifecycleStages); !ok {
		t.Fatalf("env.svc.stages() = %T, want checkLifecycleStages", stages)
	}
	if err := stages.pollChecks(context.Background(), env.svc, env.arb, env.act, env.actor, env.tickState(), env.now); err != nil {
		t.Fatalf("pollChecks without checking segments: %v", err)
	}
	env.arb.admissions = []admission{{Target: env.target, SegmentID: int(seg.ID), Granted: true}}
	if err := stages.schedule(context.Background(), env.svc, env.arb, env.act, env.actor, env.tickState(), env.now); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if got := env.segment(seg.ID); got.State != checkStateChecking {
		t.Fatalf("segment after schedule = %q, want checking", got.State)
	}
	enqueued := env.act.enqueuedSnapshot()
	if len(enqueued) != 1 {
		t.Fatalf("enqueued actions = %d, want 1", len(enqueued))
	}
	item := enqueued[0]
	if item.repo != env.repo || item.intent.Kind != actionKindCreateCheckRequest ||
		item.intent.Target != env.target || item.intent.SegmentID != seg.ID ||
		item.intent.Branch != seg.Branch || item.intent.Head != seg.Head {
		t.Fatalf("enqueued action = %+v, want create_check_request for segment %d", item, seg.ID)
	}
	if env.act.kickCount() != 1 {
		t.Fatalf("action runtime kicks = %d, want 1", env.act.kickCount())
	}
	submitted := env.arb.submittedSnapshot()
	if len(submitted) != 1 || submitted[0].SegmentID != int(seg.ID) || submitted[0].Target != env.target {
		t.Fatalf("submitted candidates = %+v, want segment %d on %s", submitted, seg.ID, env.target)
	}
}
