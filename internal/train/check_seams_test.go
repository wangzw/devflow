package train

import (
	"context"
	"reflect"
	"testing"

	"github.com/wangzw/devflow/internal/external"
)

// checkSeamsBaselineSeams returns the skeleton default seams with only the
// check seam hooks owned by this unit installed.
func checkSeamsBaselineSeams() runtimeHooks {
	seams := runtimeTestSkeletonSeams()
	seams.registerCheckActions = registerCheckActions
	seams.stages = checkLifecycleStages{}
	return seams
}

// checkSeamsUseBaseline resets runtimeSeams to the skeleton baseline with this
// unit's check seams installed and restores the prior hooks on cleanup.
func checkSeamsUseBaseline(t *testing.T) runtimeHooks {
	t.Helper()
	saved := runtimeSeams
	seams := checkSeamsBaselineSeams()
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })
	return seams
}

func checkSeamsFuncPointer(fn any) uintptr {
	if fn == nil {
		return 0
	}
	value := reflect.ValueOf(fn)
	if value.Kind() != reflect.Func || value.IsNil() {
		return 0
	}
	return value.Pointer()
}

func TestCheckSeamsRegisterRuntimeHooks(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.registerCheckActions == nil {
		t.Fatal("runtimeSeams.registerCheckActions = nil")
	}
	if checkSeamsFuncPointer(saved.registerCheckActions) != checkSeamsFuncPointer(registerCheckActions) {
		t.Fatal("runtimeSeams.registerCheckActions is not this unit's registerCheckActions")
	}
	if _, ok := saved.stages.(checkLifecycleStages); !ok {
		t.Fatalf("runtimeSeams.stages = %T, want checkLifecycleStages", saved.stages)
	}
	if saved.newTickExtension == nil || saved.runTick == nil ||
		saved.tryTick == nil || saved.bootstrapRuntime == nil {
		t.Error("skeleton default hooks missing after check seams init")
	}

	baseline := checkSeamsUseBaseline(t)
	if baseline.registerCheckActions == nil {
		t.Fatal("baseline registerCheckActions = nil")
	}
	if _, ok := baseline.stages.(checkLifecycleStages); !ok {
		t.Fatalf("baseline stages = %T, want checkLifecycleStages", baseline.stages)
	}
	if baseline.newArbiter != nil || baseline.newActionExecutor != nil ||
		baseline.newCleanupLoop != nil || baseline.newCapacityPoller != nil ||
		baseline.newRunFollower != nil || baseline.newStatusSource != nil ||
		baseline.newPostCommitHooks != nil {
		t.Error("check baseline populated hooks owned by other units")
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

// TestCheckSeamsBaselineIgnoresSiblingInitHooks simulates sibling units'
// init() hooks being present, verifies check seam ownership does not overwrite
// them, then verifies the check baseline clears them before Service.New.
func TestCheckSeamsBaselineIgnoresSiblingInitHooks(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	siblingCalls := 0
	arb := &seamTestArbiter{}
	act := &seamTestAction{}
	cleanup := &seamContractFakeBackground{name: "cleanup"}
	capacity := &seamContractFakeBackground{name: "capacity"}
	follower := &seamContractFakeBackground{name: "follower"}
	status := &seamContractFakeStatus{}
	postHooks := runtimePostCommitHooks{
		Voided:        seamTestVoidedHook{},
		Pending:       seamTestPendingHook{},
		TargetMissing: seamTestTargetMissingHook{},
		Landed:        seamTestLandedHook{},
	}
	newArbiter := func(*Service) failureArbiterRuntime {
		siblingCalls++
		return arb
	}
	newActionExecutor := func(*Service) actionRuntime {
		siblingCalls++
		return act
	}
	newCleanupLoop := func(*Service) backgroundService {
		siblingCalls++
		return cleanup
	}
	newCapacityPoller := func(*Service, failureArbiterRuntime) backgroundService {
		siblingCalls++
		return capacity
	}
	newRunFollower := func(*Service) backgroundService {
		siblingCalls++
		return follower
	}
	newStatusSource := func(*Service) statusSource {
		siblingCalls++
		return status
	}
	newPostCommitHooks := func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
		siblingCalls++
		return postHooks
	}

	simulated := runtimeTestSkeletonSeams()
	simulated.newArbiter = newArbiter
	simulated.newActionExecutor = newActionExecutor
	simulated.newCleanupLoop = newCleanupLoop
	simulated.newCapacityPoller = newCapacityPoller
	simulated.newRunFollower = newRunFollower
	simulated.newStatusSource = newStatusSource
	simulated.newPostCommitHooks = newPostCommitHooks
	simulated.registerCheckActions = saved.registerCheckActions
	simulated.stages = saved.stages
	runtimeSeams = simulated

	if checkSeamsFuncPointer(runtimeSeams.registerCheckActions) != checkSeamsFuncPointer(saved.registerCheckActions) {
		t.Error("check seams init did not install this unit's registerCheckActions")
	}
	if _, ok := runtimeSeams.stages.(checkLifecycleStages); !ok {
		t.Errorf("check seams init stages = %T, want checkLifecycleStages", runtimeSeams.stages)
	}
	sentinels := []struct {
		name      string
		got, want any
	}{
		{"newArbiter", runtimeSeams.newArbiter, newArbiter},
		{"newActionExecutor", runtimeSeams.newActionExecutor, newActionExecutor},
		{"newCleanupLoop", runtimeSeams.newCleanupLoop, newCleanupLoop},
		{"newCapacityPoller", runtimeSeams.newCapacityPoller, newCapacityPoller},
		{"newRunFollower", runtimeSeams.newRunFollower, newRunFollower},
		{"newStatusSource", runtimeSeams.newStatusSource, newStatusSource},
		{"newPostCommitHooks", runtimeSeams.newPostCommitHooks, newPostCommitHooks},
	}
	for _, check := range sentinels {
		if checkSeamsFuncPointer(check.got) != checkSeamsFuncPointer(check.want) {
			t.Errorf("check seams init overwrote sibling hook %s", check.name)
		}
	}
	if runtimeSeams.newTickExtension == nil || runtimeSeams.runTick == nil ||
		runtimeSeams.tryTick == nil || runtimeSeams.bootstrapRuntime == nil {
		t.Error("check seams init cleared skeleton default hooks")
	}

	checkSeamsUseBaseline(t)
	if runtimeSeams.registerCheckActions == nil {
		t.Fatal("check baseline registerCheckActions = nil")
	}
	if _, ok := runtimeSeams.stages.(checkLifecycleStages); !ok {
		t.Fatalf("check baseline stages = %T, want checkLifecycleStages", runtimeSeams.stages)
	}
	if runtimeSeams.newArbiter != nil || runtimeSeams.newActionExecutor != nil ||
		runtimeSeams.newCleanupLoop != nil || runtimeSeams.newCapacityPoller != nil ||
		runtimeSeams.newRunFollower != nil || runtimeSeams.newStatusSource != nil ||
		runtimeSeams.newPostCommitHooks != nil {
		t.Fatal("check baseline retained sibling hooks")
	}
	if runtimeSeams.newTickExtension == nil || runtimeSeams.runTick == nil ||
		runtimeSeams.tryTick == nil || runtimeSeams.bootstrapRuntime == nil {
		t.Error("check baseline missing skeleton default hooks")
	}

	db := newStoreTestDB(t)
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	svc, err := New(Options{
		Project: external.Project{ID: 62, Name: "acme/baseline", Target: "main"},
		Config:  cfg,
		DB:      db,
	})
	if err != nil {
		t.Fatalf("New under check baseline: %v", err)
	}
	t.Cleanup(svc.workCancel)
	if siblingCalls != 0 {
		t.Fatalf("check baseline called sibling hooks %d times, want 0", siblingCalls)
	}
	if svc.arb != nil || svc.act != nil || svc.statusSource != nil ||
		svc.voidSegmentHook != nil || svc.pendingActionHook != nil ||
		svc.targetMissingHook != nil || svc.landedHook != nil {
		t.Errorf("check baseline service wired sibling hooks: arb=%v act=%v status=%v",
			svc.arb, svc.act, svc.statusSource)
	}
	if len(svc.extensions) != 0 {
		t.Fatalf("check baseline service extensions = %d, want 0", len(svc.extensions))
	}
	if _, ok := svc.stages().(checkLifecycleStages); !ok {
		t.Fatalf("check baseline service stages() = %T, want checkLifecycleStages", svc.stages())
	}
}

func TestCheckSeamsWireRuntimeRegistersActions(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	baseline := checkSeamsBaselineSeams()
	runtimeSeams = baseline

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
		t.Fatalf("New with baseline seams: %v", err)
	}
	if _, ok := svc.stages().(checkLifecycleStages); !ok {
		t.Fatalf("baseline svc.stages() = %T, want checkLifecycleStages", svc.stages())
	}
	if svc.arb != nil || svc.act != nil {
		t.Fatalf("baseline svc arb=%T act=%T, want nil", svc.arb, svc.act)
	}
	if len(svc.extensions) != 0 {
		t.Fatalf("baseline svc.extensions = %d, want 0", len(svc.extensions))
	}

	arb := newLCArbiter()
	act := newLCActionRuntime(nil)
	arbiterCalls := 0
	actionCalls := 0
	checkCalls := 0
	seams := baseline
	seams.newArbiter = func(s *Service) failureArbiterRuntime {
		arbiterCalls++
		if s == nil {
			t.Fatal("newArbiter received nil service")
		}
		return arb
	}
	seams.newActionExecutor = func(s *Service) actionRuntime {
		actionCalls++
		if s == nil {
			t.Error("newActionExecutor received nil service")
		}
		return act
	}
	seams.registerCheckActions = func(s *Service, gotArb failureArbiterRuntime, a actionRuntime) {
		checkCalls++
		if s == nil || gotArb != failureArbiterRuntime(arb) || a != actionRuntime(act) {
			t.Errorf("registerCheckActions args = svc:%v arb:%T act:%T, want service/sentinel arb/act", s != nil, gotArb, a)
		}
		baseline.registerCheckActions(s, gotArb, a)
	}
	runtimeSeams = seams

	svc2, err := New(opts)
	if err != nil {
		t.Fatalf("New with wired hooks: %v", err)
	}
	if arbiterCalls != 1 || actionCalls != 1 || checkCalls != 1 {
		t.Fatalf("hook calls arbiter=%d action=%d checks=%d, want 1 each", arbiterCalls, actionCalls, checkCalls)
	}
	if svc2.arb != failureArbiterRuntime(arb) || svc2.act != actionRuntime(act) {
		t.Fatalf("svc arb/act = %T/%T, want wired arbiter/action runtime", svc2.arb, svc2.act)
	}
	if len(svc2.extensions) != 1 || svc2.extensions[0] != backgroundService(act) {
		t.Fatalf("svc extensions = %#v, want only wired action runtime", svc2.extensions)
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
