package train

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
)

type wi4ReleaseCall struct {
	target    string
	segmentID int
}

type wi4TestArbiter struct {
	failureArbiterRuntime

	mu       sync.Mutex
	releases []wi4ReleaseCall
	cleaned  []string
}

func (a *wi4TestArbiter) Release(target string, segmentID int) {
	a.mu.Lock()
	a.releases = append(a.releases, wi4ReleaseCall{target: target, segmentID: segmentID})
	a.mu.Unlock()
}

func (a *wi4TestArbiter) cleanupTarget(target string) {
	a.mu.Lock()
	a.cleaned = append(a.cleaned, target)
	a.mu.Unlock()
}

func (a *wi4TestArbiter) released() []wi4ReleaseCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]wi4ReleaseCall(nil), a.releases...)
}

func (a *wi4TestArbiter) cleanedTargets() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.cleaned...)
}

type wi4TestActionRuntime struct {
	actionRuntime

	mu    sync.Mutex
	kicks int
}

func (*wi4TestActionRuntime) Start(context.Context) error    { return nil }
func (*wi4TestActionRuntime) Stop(context.Context) error     { return nil }
func (*wi4TestActionRuntime) WaitIdle(context.Context) error { return nil }

func (a *wi4TestActionRuntime) Kick() {
	a.mu.Lock()
	a.kicks++
	a.mu.Unlock()
}

func (a *wi4TestActionRuntime) kickCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.kicks
}

type wi4VoidCall struct {
	kind       string
	target     string
	segmentIDs []int64
	actionIDs  []int64
	ctx        context.Context
}

type wi4RecordingVoidHook struct {
	mu          sync.Mutex
	calls       []wi4VoidCall
	segmentErr  error
	pendingErr  error
	segmentHook func(ctx context.Context, target string, ids []int64) error
}

func (h *wi4RecordingVoidHook) SegmentsVoided(ctx context.Context, target string, segmentIDs []int64) error {
	copied := append([]int64(nil), segmentIDs...)
	h.mu.Lock()
	h.calls = append(h.calls, wi4VoidCall{kind: "segments", target: target, segmentIDs: copied, ctx: ctx})
	fn := h.segmentHook
	h.mu.Unlock()
	if fn != nil {
		if err := fn(ctx, target, copied); err != nil {
			return err
		}
	}
	return h.segmentErr
}

func (h *wi4RecordingVoidHook) PendingActions(ctx context.Context, target string, actionIDs []int64) error {
	copied := append([]int64(nil), actionIDs...)
	h.mu.Lock()
	h.calls = append(h.calls, wi4VoidCall{kind: "actions", target: target, actionIDs: copied, ctx: ctx})
	h.mu.Unlock()
	return h.pendingErr
}

func (h *wi4RecordingVoidHook) snapshot() []wi4VoidCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]wi4VoidCall(nil), h.calls...)
}

type wi4CtxKey struct{}

func wi4FuncPointer(fn any) uintptr {
	if fn == nil {
		return 0
	}
	value := reflect.ValueOf(fn)
	if value.Kind() != reflect.Func || value.IsNil() {
		return 0
	}
	return value.Pointer()
}

// TestVoidPostCommitHooks checks each post-commit hook releases reservations,
// kicks the executor and cleans up missing targets through the frozen seams.
func TestVoidPostCommitHooks(t *testing.T) {
	t.Run("segments voided releases each reservation", func(t *testing.T) {
		arb := &wi4TestArbiter{}
		hooks := &postCommitHooks{arb: arb}
		if err := hooks.SegmentsVoided(context.Background(), "main", []int64{11, 12}); err != nil {
			t.Fatalf("SegmentsVoided: %v", err)
		}
		want := []wi4ReleaseCall{{target: "main", segmentID: 11}, {target: "main", segmentID: 12}}
		if got := arb.released(); !reflect.DeepEqual(got, want) {
			t.Errorf("releases = %+v, want %+v", got, want)
		}
		if err := (&postCommitHooks{}).SegmentsVoided(context.Background(), "main", []int64{1}); err != nil {
			t.Errorf("nil arbiter SegmentsVoided = %v, want nil", err)
		}
		var nilHooks *postCommitHooks
		if err := nilHooks.SegmentsVoided(context.Background(), "main", []int64{1}); err != nil {
			t.Errorf("nil hooks SegmentsVoided = %v, want nil", err)
		}
	})

	t.Run("segment landed releases reservation and kicks actions", func(t *testing.T) {
		arb := &wi4TestArbiter{}
		act := &wi4TestActionRuntime{}
		hooks := &postCommitHooks{arb: arb, act: act}
		if err := hooks.SegmentLanded(context.Background(), "main", 7); err != nil {
			t.Fatalf("SegmentLanded: %v", err)
		}
		if got := arb.released(); !reflect.DeepEqual(got, []wi4ReleaseCall{{target: "main", segmentID: 7}}) {
			t.Errorf("releases = %+v, want main/7", got)
		}
		if got := act.kickCount(); got != 1 {
			t.Errorf("kicks = %d, want 1", got)
		}
		(&postCommitHooks{arb: arb}).SegmentLanded(context.Background(), "main", 8)
		if got := arb.released(); len(got) != 2 || got[1].segmentID != 8 {
			t.Errorf("releases without action runtime = %+v, want second release 8", got)
		}
		if got := act.kickCount(); got != 1 {
			t.Errorf("kicks without action runtime = %d, want still 1", got)
		}
		var nilHooks *postCommitHooks
		if err := nilHooks.SegmentLanded(context.Background(), "main", 1); err != nil {
			t.Errorf("nil hooks SegmentLanded = %v, want nil", err)
		}
	})

	t.Run("pending actions logs and kicks once", func(t *testing.T) {
		var logs bytes.Buffer
		svc := &Service{logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
		act := &wi4TestActionRuntime{}
		hooks := &postCommitHooks{svc: svc, act: act}
		if err := hooks.PendingActions(context.Background(), "main", []int64{3, 4}); err != nil {
			t.Fatalf("PendingActions: %v", err)
		}
		if got := act.kickCount(); got != 1 {
			t.Errorf("kicks = %d, want 1", got)
		}
		text := logs.String()
		if !strings.Contains(text, "train pending actions enqueued") || !strings.Contains(text, "main") {
			t.Errorf("debug log = %q, want pending action entry for main", text)
		}
		if err := (&postCommitHooks{}).PendingActions(context.Background(), "main", []int64{1}); err != nil {
			t.Errorf("nil action runtime PendingActions = %v, want nil", err)
		}
		var nilHooks *postCommitHooks
		if err := nilHooks.PendingActions(context.Background(), "main", []int64{1}); err != nil {
			t.Errorf("nil hooks PendingActions = %v, want nil", err)
		}
	})

	t.Run("cleanup target missing uses actor or tick state target", func(t *testing.T) {
		arb := &wi4TestArbiter{}
		hooks := &postCommitHooks{arb: arb}
		actor := &targetActor{target: "main"}
		st := &tickState{Target: targetRow{Target: "other"}}
		if err := hooks.CleanupTargetMissing(context.Background(), actor, st, voidOutcome{}); err != nil {
			t.Fatalf("CleanupTargetMissing actor: %v", err)
		}
		if got := arb.cleanedTargets(); !reflect.DeepEqual(got, []string{"main"}) {
			t.Fatalf("cleaned targets = %v, want [main]", got)
		}
		if err := hooks.CleanupTargetMissing(context.Background(), nil, st, voidOutcome{}); err != nil {
			t.Fatalf("CleanupTargetMissing state: %v", err)
		}
		if got := arb.cleanedTargets(); !reflect.DeepEqual(got, []string{"main", "other"}) {
			t.Errorf("cleaned targets = %v, want [main other]", got)
		}
		if err := hooks.CleanupTargetMissing(context.Background(), nil, nil, voidOutcome{}); err != nil {
			t.Errorf("CleanupTargetMissing empty target = %v, want nil", err)
		}
		if got := arb.cleanedTargets(); len(got) != 2 {
			t.Errorf("cleaned targets after empty = %v, want unchanged", got)
		}
		var nilHooks *postCommitHooks
		if err := nilHooks.CleanupTargetMissing(context.Background(), actor, st, voidOutcome{}); err != nil {
			t.Errorf("nil hooks CleanupTargetMissing = %v, want nil", err)
		}
	})

	t.Run("newPostCommitHooks wires all four hooks", func(t *testing.T) {
		arb := &wi4TestArbiter{}
		act := &wi4TestActionRuntime{}
		svc := &Service{logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
		hooks := buildPostCommitHooks(svc, arb, act)
		if hooks.Voided == nil || hooks.Pending == nil || hooks.TargetMissing == nil || hooks.Landed == nil {
			t.Fatalf("newPostCommitHooks = %+v, want all four hooks", hooks)
		}
		concrete, ok := hooks.Voided.(*postCommitHooks)
		if !ok {
			t.Fatalf("Voided = %T, want *postCommitHooks", hooks.Voided)
		}
		if hooks.Pending != concrete || hooks.TargetMissing != concrete || hooks.Landed != concrete {
			t.Error("newPostCommitHooks did not share one hook implementation")
		}
		if concrete.svc != svc || concrete.arb != failureArbiterRuntime(arb) || concrete.act != actionRuntime(act) {
			t.Errorf("hook providers = %+v, want svc/arbiter/action wired", concrete)
		}
		if empty := buildPostCommitHooks(nil, nil, nil); empty.Voided != nil || empty.Pending != nil ||
			empty.TargetMissing != nil || empty.Landed != nil {
			t.Errorf("buildPostCommitHooks(nil) = %+v, want empty hooks", empty)
		}
		if partial := buildPostCommitHooks(nil, arb, nil); partial.Voided == nil {
			t.Error("newPostCommitHooks with arbiter only = nil, want hooks")
		}
	})

	t.Run("registration is idempotent and preserves other hooks", func(t *testing.T) {
		saved := runtimeSeams
		t.Cleanup(func() { runtimeSeams = saved })

		runtimeSeams = runtimeHooks{}
		registerPostCommitHooks()
		registerPostCommitHooks()
		if runtimeSeams.newPostCommitHooks == nil {
			t.Fatal("registerPostCommitHooks did not install newPostCommitHooks")
		}
		if runtimeSeams.newArbiter != nil || runtimeSeams.newActionExecutor != nil ||
			runtimeSeams.registerCheckActions != nil || runtimeSeams.newTickExtension != nil ||
			runtimeSeams.newCleanupLoop != nil || runtimeSeams.newCapacityPoller != nil ||
			runtimeSeams.newRunFollower != nil || runtimeSeams.newStatusSource != nil ||
			runtimeSeams.stages != nil || runtimeSeams.runTick != nil ||
			runtimeSeams.tryTick != nil || runtimeSeams.bootstrapRuntime != nil {
			t.Error("registerPostCommitHooks populated non-owned hooks")
		}
		first := wi4FuncPointer(runtimeSeams.newPostCommitHooks)

		arbiterSentinel := func(*Service) failureArbiterRuntime { return nil }
		actionSentinel := func(*Service) actionRuntime { return nil }
		checkSentinel := func(*Service, failureArbiterRuntime, actionRuntime) {}
		extensionSentinel := func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return nil }
		cleanupSentinel := func(*Service) backgroundService { return nil }
		pollerSentinel := func(*Service, failureArbiterRuntime) backgroundService { return nil }
		followerSentinel := func(*Service) backgroundService { return nil }
		statusSentinel := func(*Service) statusSource { return nil }
		runTickSentinel := func(*targetActor, context.Context) error { return nil }
		tryTickSentinel := func(*targetActor, context.Context) (bool, error) { return false, nil }
		bootstrapSentinel := func(*Service, context.Context) {}
		stages := &pipelineTestStages{}
		runtimeSeams = runtimeHooks{
			newArbiter:           arbiterSentinel,
			newActionExecutor:    actionSentinel,
			registerCheckActions: checkSentinel,
			newTickExtension:     extensionSentinel,
			newCleanupLoop:       cleanupSentinel,
			newCapacityPoller:    pollerSentinel,
			newRunFollower:       followerSentinel,
			newStatusSource:      statusSentinel,
			stages:               stages,
			runTick:              runTickSentinel,
			tryTick:              tryTickSentinel,
			bootstrapRuntime:     bootstrapSentinel,
		}
		registerPostCommitHooks()
		second := wi4FuncPointer(runtimeSeams.newPostCommitHooks)
		if first != second {
			t.Errorf("newPostCommitHooks pointer = %x, want idempotent %x", second, first)
		}
		checks := []struct {
			name      string
			got, want any
		}{
			{"newArbiter", runtimeSeams.newArbiter, arbiterSentinel},
			{"newActionExecutor", runtimeSeams.newActionExecutor, actionSentinel},
			{"registerCheckActions", runtimeSeams.registerCheckActions, checkSentinel},
			{"newTickExtension", runtimeSeams.newTickExtension, extensionSentinel},
			{"newCleanupLoop", runtimeSeams.newCleanupLoop, cleanupSentinel},
			{"newCapacityPoller", runtimeSeams.newCapacityPoller, pollerSentinel},
			{"newRunFollower", runtimeSeams.newRunFollower, followerSentinel},
			{"newStatusSource", runtimeSeams.newStatusSource, statusSentinel},
			{"runTick", runtimeSeams.runTick, runTickSentinel},
			{"tryTick", runtimeSeams.tryTick, tryTickSentinel},
			{"bootstrapRuntime", runtimeSeams.bootstrapRuntime, bootstrapSentinel},
		}
		for _, check := range checks {
			if wi4FuncPointer(check.got) != wi4FuncPointer(check.want) {
				t.Errorf("registerPostCommitHooks overwrote %s", check.name)
			}
		}
		if runtimeSeams.stages != stages {
			t.Errorf("registerPostCommitHooks overwrote stages: %T", runtimeSeams.stages)
		}

		cfg := DefaultConfig()
		cfg.DefaultTarget = "main"
		cfg.AllowedTargets = []string{"main"}
		svc, err := New(Options{
			Project: external.Project{ID: 71, Name: "acme/void-hooks", Target: "main"},
			Config:  cfg,
		})
		if err != nil {
			t.Fatalf("New() under registered hooks: %v", err)
		}
		t.Cleanup(svc.workCancel)
		if svc.voidSegmentHook == nil || svc.pendingActionHook == nil ||
			svc.targetMissingHook == nil || svc.landedHook == nil {
			t.Errorf("Service hooks = %+v, want all four wired", svc)
		}
	})
}

// TestVoidTargetAfterCommitRunsHooks checks hooks run in order with the caller
// context, errors are joined without aborting later hooks, and target names are
// passed through unchanged.
func TestVoidTargetAfterCommitRunsHooks(t *testing.T) {
	svc := &Service{logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
	hook := &wi4RecordingVoidHook{}
	svc.voidSegmentHook = hook
	svc.pendingActionHook = hook
	ctx := context.WithValue(context.Background(), wi4CtxKey{}, "caller")
	outcome := voidOutcome{VoidedSegments: []int64{1, 2}, ActionIDs: []int64{3, 4}, NextBase: "base"}
	if err := voidTargetAfterCommit(ctx, svc, "main", outcome); err != nil {
		t.Fatalf("voidTargetAfterCommit: %v", err)
	}
	calls := hook.snapshot()
	if len(calls) != 2 || calls[0].kind != "segments" || calls[1].kind != "actions" {
		t.Fatalf("hook calls = %+v, want segments then actions", calls)
	}
	if calls[0].target != "main" || calls[1].target != "main" {
		t.Errorf("hook targets = %q/%q, want main", calls[0].target, calls[1].target)
	}
	if !reflect.DeepEqual(calls[0].segmentIDs, []int64{1, 2}) || !reflect.DeepEqual(calls[1].actionIDs, []int64{3, 4}) {
		t.Errorf("hook ids = %v/%v, want [1 2]/[3 4]", calls[0].segmentIDs, calls[1].actionIDs)
	}
	for i, call := range calls {
		if call.ctx == nil || call.ctx.Value(wi4CtxKey{}) != "caller" {
			t.Errorf("hook %d ctx lost caller value", i)
		}
	}

	if err := voidTargetAfterCommit(context.Background(), svc, "other", outcome); err != nil {
		t.Fatalf("second voidTargetAfterCommit: %v", err)
	}
	if secondCalls := hook.snapshot(); len(secondCalls) != 4 || secondCalls[2].target != "other" || secondCalls[3].target != "other" {
		t.Errorf("second hook targets = %+v, want other", secondCalls[2:])
	}

	hook.segmentErr = errors.New("segment hook failed")
	hook.pendingErr = errors.New("pending hook failed")
	err := voidTargetAfterCommit(context.Background(), svc, "main", outcome)
	if err == nil {
		t.Fatal("voidTargetAfterCommit with hook errors = nil, want joined error")
	}
	if !errors.Is(err, hook.segmentErr) || !errors.Is(err, hook.pendingErr) {
		t.Errorf("error = %v, want both hook errors joined", err)
	}
	if !strings.Contains(err.Error(), "segments voided hook") || !strings.Contains(err.Error(), "pending actions hook") {
		t.Errorf("error = %v, want wrapped hook labels", err)
	}
	calls = hook.snapshot()
	if len(calls) != 6 || calls[4].kind != "segments" || calls[5].kind != "actions" {
		t.Errorf("hook calls with errors = %+v, want both hooks attempted in order", calls[4:])
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	hook.segmentErr, hook.pendingErr = nil, nil
	if err := voidTargetAfterCommit(canceled, svc, "main", outcome); err != nil {
		t.Fatalf("voidTargetAfterCommit canceled ctx: %v", err)
	}
	calls = hook.snapshot()
	last := calls[len(calls)-1]
	if last.ctx == nil || last.ctx.Err() != context.Canceled {
		t.Errorf("canceled ctx passed to hook = %v, want canceled context", last.ctx)
	}

	if err := voidTargetAfterCommit(context.Background(), nil, "main", outcome); err != nil {
		t.Errorf("nil service voidTargetAfterCommit = %v, want nil", err)
	}
	noHooks := &Service{}
	if err := voidTargetAfterCommit(context.Background(), noHooks, "main", outcome); err != nil {
		t.Errorf("no hooks voidTargetAfterCommit = %v, want nil", err)
	}
}

// TestVoidTargetCleanupHookDispatch checks the target-missing cleanup hook runs
// through the service hook path, observes copied outcomes and releases arbiter
// state for the actor's target.
func TestVoidTargetCleanupHookDispatch(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedBaselineTarget("main", "head-1", tickTestBase.Add(-time.Hour))
	arb := &wi4TestArbiter{}
	hooks := buildPostCommitHooks(env.svc, arb, nil)
	env.svc.targetMissingHook = hooks.TargetMissing
	actor := env.ensureActor("main")

	outcome := voidOutcome{VoidedSegments: []int64{1}, ActionIDs: []int64{2}}
	st := &tickState{Target: env.loadTarget("main"), Open: []segmentRow{{ID: 1}}}
	if err := env.svc.runTargetMissingHook(context.Background(), actor, st, outcome); err != nil {
		t.Fatalf("runTargetMissingHook: %v", err)
	}
	if got := arb.cleanedTargets(); !reflect.DeepEqual(got, []string{"main"}) {
		t.Fatalf("cleaned targets = %v, want [main]", got)
	}

	recording := &tickTestTargetMissingHook{}
	env.svc.targetMissingHook = recording
	ctx := context.WithValue(context.Background(), wi4CtxKey{}, "post-hook")
	if err := env.svc.runTargetMissingHook(ctx, actor, st, outcome); err != nil {
		t.Fatalf("runTargetMissingHook recording: %v", err)
	}
	if recording.calls != 1 {
		t.Fatalf("recording hook calls = %d, want 1", recording.calls)
	}
	if len(recording.states) != 1 || recording.states[0].Target.Target != "main" {
		t.Errorf("recording hook state = %+v, want target main", recording.states)
	}
	if len(recording.outcome) != 1 || !reflect.DeepEqual(recording.outcome[0].VoidedSegments, []int64{1}) ||
		!reflect.DeepEqual(recording.outcome[0].ActionIDs, []int64{2}) {
		t.Errorf("recording hook outcome = %+v, want copied void outcome", recording.outcome)
	}
	outcome.VoidedSegments[0] = 99
	if recording.outcome[0].VoidedSegments[0] != 1 {
		t.Error("target missing hook outcome aliases caller slices")
	}

	noTarget := &postCommitHooks{arb: arb}
	if err := noTarget.CleanupTargetMissing(context.Background(), &targetActor{}, &tickState{}, voidOutcome{}); err != nil {
		t.Errorf("CleanupTargetMissing without target = %v, want nil", err)
	}
	if got := arb.cleanedTargets(); len(got) != 1 {
		t.Errorf("cleaned targets after empty target = %v, want unchanged", got)
	}
}

// TestVoidPostCommitHooksStopActor checks actor goroutines retire after hooks
// have run so post-commit work does not leak goroutines.
func TestVoidPostCommitHooksStopActor(t *testing.T) {
	env := newTickTestEnv(t)
	arb := &wi4TestArbiter{}
	act := &wi4TestActionRuntime{}
	hooks := buildPostCommitHooks(env.svc, arb, act)
	actor := env.ensureActor("main")

	ctx := context.Background()
	if err := hooks.Voided.SegmentsVoided(ctx, "main", []int64{1}); err != nil {
		t.Fatalf("SegmentsVoided: %v", err)
	}
	if err := hooks.Landed.SegmentLanded(ctx, "main", 1); err != nil {
		t.Fatalf("SegmentLanded: %v", err)
	}
	if err := hooks.Pending.PendingActions(ctx, "main", []int64{2}); err != nil {
		t.Fatalf("PendingActions: %v", err)
	}
	if err := hooks.TargetMissing.CleanupTargetMissing(ctx, actor, nil, voidOutcome{}); err != nil {
		t.Fatalf("CleanupTargetMissing: %v", err)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	if err := env.svc.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-actor.done:
	case <-time.After(tickTestTimeout):
		t.Fatal("actor goroutine did not stop after hooks")
	}
}
