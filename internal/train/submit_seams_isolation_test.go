package train

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const ssiHang = 5 * time.Second

func ssiFuncPointer(fn any) uintptr {
	if fn == nil {
		return 0
	}
	value := reflect.ValueOf(fn)
	if value.Kind() != reflect.Func || value.IsNil() {
		return 0
	}
	return value.Pointer()
}

func ssiRequireHooksEqual(t *testing.T, when string, want, got runtimeHooks) {
	t.Helper()
	fields := []struct {
		name      string
		want, got any
	}{
		{"newArbiter", want.newArbiter, got.newArbiter},
		{"newActionExecutor", want.newActionExecutor, got.newActionExecutor},
		{"registerCheckActions", want.registerCheckActions, got.registerCheckActions},
		{"newTickExtension", want.newTickExtension, got.newTickExtension},
		{"newCleanupLoop", want.newCleanupLoop, got.newCleanupLoop},
		{"newCapacityPoller", want.newCapacityPoller, got.newCapacityPoller},
		{"newRunFollower", want.newRunFollower, got.newRunFollower},
		{"newStatusSource", want.newStatusSource, got.newStatusSource},
		{"newPostCommitHooks", want.newPostCommitHooks, got.newPostCommitHooks},
		{"runTick", want.runTick, got.runTick},
		{"tryTick", want.tryTick, got.tryTick},
		{"bootstrapRuntime", want.bootstrapRuntime, got.bootstrapRuntime},
	}
	for _, field := range fields {
		if ssiFuncPointer(field.want) != ssiFuncPointer(field.got) {
			t.Errorf("%s: hook %s changed: want %x got %x", when, field.name,
				ssiFuncPointer(field.want), ssiFuncPointer(field.got))
		}
	}
	if !reflect.DeepEqual(want.stages, got.stages) {
		t.Errorf("%s: stages changed: want %T got %T", when, want.stages, got.stages)
	}
}

func ssiSentinelHooks(sentinel backgroundService) runtimeHooks {
	return runtimeHooks{
		newArbiter:           func(*Service) failureArbiterRuntime { return nil },
		newActionExecutor:    func(*Service) actionRuntime { return nil },
		registerCheckActions: func(*Service, failureArbiterRuntime, actionRuntime) {},
		newTickExtension:     func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
		newCleanupLoop:       func(*Service) backgroundService { return sentinel },
		newCapacityPoller:    func(*Service, failureArbiterRuntime) backgroundService { return nil },
		newRunFollower:       func(*Service) backgroundService { return sentinel },
		newStatusSource:      func(*Service) statusSource { return nil },
		newPostCommitHooks: func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			return runtimePostCommitHooks{}
		},
		stages:           seamTestStages{},
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
}

func ssiMustNewService(t *testing.T, project external.Project, cfg Config, db *gorm.DB, ext external.Service, gh github.Client, clk clock.Clock) *Service {
	t.Helper()
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: ext,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("New(project %d): %v", project.ID, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), ssiHang)
		defer cancel()
		if err := svc.Stop(ctx); err != nil {
			t.Errorf("stopping service %d: %v", project.ID, err)
		}
	})
	return svc
}

func ssiCleanupLoopFromService(t *testing.T, svc *Service) *cleanupLoop {
	t.Helper()
	for _, ext := range svc.extensions {
		if loop, ok := ext.(*cleanupLoop); ok && loop != nil {
			return loop
		}
	}
	t.Fatalf("service %s extensions do not contain *cleanupLoop: %#v", svc.repoKey(), svc.extensions)
	return nil
}

func ssiFollowerFromService(t *testing.T, svc *Service) *runFollower {
	t.Helper()
	for _, ext := range svc.extensions {
		if follower, ok := ext.(*runFollower); ok && follower != nil {
			return follower
		}
	}
	t.Fatalf("service %s extensions do not contain *runFollower: %#v", svc.repoKey(), svc.extensions)
	return nil
}

func ssiWaitGoroutineGone(t *testing.T, name string) {
	t.Helper()
	deadline := time.Now().Add(ssiHang)
	for {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		if !strings.Contains(string(buf[:n]), name) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine containing %q is still running", name)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestSubmitHookRegistration checks the package init registration is visible,
// idempotent, nil-safe and never overwrites hooks owned by other units.
func TestSubmitHookRegistration(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	if saved.newCleanupLoop == nil {
		t.Fatal("runtimeSeams.newCleanupLoop = nil after submit seams init")
	}
	if saved.newRunFollower == nil {
		t.Fatal("runtimeSeams.newRunFollower = nil after submit seams init")
	}
	if ssiFuncPointer(saved.newCleanupLoop) != ssiFuncPointer(newCleanupLoopForSeam) {
		t.Error("runtimeSeams.newCleanupLoop is not this unit's cleanup provider")
	}
	if ssiFuncPointer(saved.newRunFollower) != ssiFuncPointer(newRunFollowerForSeam) {
		t.Error("runtimeSeams.newRunFollower is not this unit's follower provider")
	}

	sentinel := &cleanupTestBackground{}
	original := ssiSentinelHooks(sentinel)
	runtimeSeams = original
	registerCleanupLoopSeam()
	registerRunFollowerSeam()
	if got := runtimeSeams.newCleanupLoop(nil); got != sentinel {
		t.Errorf("registerCleanupLoopSeam overwrote existing hook: got %v, want sentinel", got)
	}
	if got := runtimeSeams.newRunFollower(nil); got != sentinel {
		t.Errorf("registerRunFollowerSeam overwrote existing hook: got %v, want sentinel", got)
	}
	ssiRequireHooksEqual(t, "preserve existing hooks", original, runtimeSeams)

	runtimeSeams.newCleanupLoop = nil
	runtimeSeams.newRunFollower = nil
	registerCleanupLoopSeam()
	registerRunFollowerSeam()
	if runtimeSeams.newCleanupLoop == nil || runtimeSeams.newRunFollower == nil {
		t.Fatal("registration helpers did not install owned hooks")
	}
	expected := original
	expected.newCleanupLoop = runtimeSeams.newCleanupLoop
	expected.newRunFollower = runtimeSeams.newRunFollower
	ssiRequireHooksEqual(t, "install owned hooks without touching siblings", expected, runtimeSeams)

	cleanupPointer := ssiFuncPointer(runtimeSeams.newCleanupLoop)
	followerPointer := ssiFuncPointer(runtimeSeams.newRunFollower)
	registerCleanupLoopSeam()
	registerRunFollowerSeam()
	if got := ssiFuncPointer(runtimeSeams.newCleanupLoop); got != cleanupPointer {
		t.Errorf("registerCleanupLoopSeam not idempotent: pointer %x, want %x", got, cleanupPointer)
	}
	if got := ssiFuncPointer(runtimeSeams.newRunFollower); got != followerPointer {
		t.Errorf("registerRunFollowerSeam not idempotent: pointer %x, want %x", got, followerPointer)
	}
	ssiRequireHooksEqual(t, "idempotent registration", expected, runtimeSeams)
	if got := runtimeSeams.newCleanupLoop(nil); got != nil {
		t.Errorf("cleanup provider for nil service = %v, want nil", got)
	}
	if got := runtimeSeams.newRunFollower(nil); got != nil {
		t.Errorf("follower provider for nil service = %v, want nil", got)
	}
}

// TestSubmitSeamRegistrationVisibleThroughServiceNew checks Service.New wires
// both registered loops and every sibling hook in the fixed extension order,
// filtering nil extension providers while preserving order.
func TestSubmitSeamRegistrationVisibleThroughServiceNew(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newCleanupLoop == nil || saved.newRunFollower == nil {
		t.Fatal("submit seams init registration missing")
	}

	db := newStoreTestDB(t)
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	clk := newSubmitTestClock(submitTestTime)

	t.Run("all hooks wired in extension order", func(t *testing.T) {
		var (
			arbiterCalls, actionCalls, registerCalls   int
			extensionCalls, capacityCalls              int
			statusCalls, postHooksCalls                int
			runTickCalls, tryTickCalls, bootstrapCalls int
		)
		arb := &seamTestArbiter{}
		act := &seamContractFakeAction{}
		ext := &seamContractFakeExtension{}
		capacity := &seamContractFakeBackground{name: "capacity"}
		status := &seamContractFakeStatus{}
		stages := &seamContractFakeStages{}
		postHooks := runtimePostCommitHooks{
			Voided:        seamTestVoidedHook{},
			Pending:       seamTestPendingHook{},
			TargetMissing: seamTestTargetMissingHook{},
			Landed:        seamTestLandedHook{},
		}

		seams := runtimeTestSkeletonSeams()
		seams.stages = stages
		seams.newCleanupLoop = saved.newCleanupLoop
		seams.newRunFollower = saved.newRunFollower
		seams.newArbiter = func(s *Service) failureArbiterRuntime {
			arbiterCalls++
			if s == nil {
				t.Error("newArbiter received nil service")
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
		seams.registerCheckActions = func(s *Service, gotArb failureArbiterRuntime, gotAct actionRuntime) {
			registerCalls++
			if s == nil || gotArb != failureArbiterRuntime(arb) || gotAct != actionRuntime(act) {
				t.Errorf("registerCheckActions args svc=%v arb=%T act=%T, want service/sentinel arb/act", s != nil, gotArb, gotAct)
			}
		}
		seams.newTickExtension = func(s *Service, gotArb failureArbiterRuntime, gotAct actionRuntime) tickExtension {
			extensionCalls++
			if s == nil || gotArb != failureArbiterRuntime(arb) || gotAct != actionRuntime(act) {
				t.Errorf("newTickExtension args svc=%v arb=%T act=%T", s != nil, gotArb, gotAct)
			}
			return ext
		}
		seams.newCapacityPoller = func(s *Service, gotArb failureArbiterRuntime) backgroundService {
			capacityCalls++
			if s == nil || gotArb != failureArbiterRuntime(arb) {
				t.Errorf("newCapacityPoller args svc=%v arb=%T", s != nil, gotArb)
			}
			return capacity
		}
		seams.newStatusSource = func(s *Service) statusSource {
			statusCalls++
			if s == nil {
				t.Error("newStatusSource received nil service")
			}
			return status
		}
		seams.newPostCommitHooks = func(s *Service, gotArb failureArbiterRuntime, gotAct actionRuntime) runtimePostCommitHooks {
			postHooksCalls++
			if s == nil || gotArb != failureArbiterRuntime(arb) || gotAct != actionRuntime(act) {
				t.Errorf("newPostCommitHooks args svc=%v arb=%T act=%T", s != nil, gotArb, gotAct)
			}
			return postHooks
		}
		seams.runTick = func(*targetActor, context.Context) error { runTickCalls++; return nil }
		seams.tryTick = func(*targetActor, context.Context) (bool, error) { tryTickCalls++; return false, nil }
		seams.bootstrapRuntime = func(*Service, context.Context) { bootstrapCalls++ }
		runtimeSeams = seams

		svc := ssiMustNewService(t, external.Project{ID: 91, Name: "acme/visible", Target: "main"}, cfg, db, nil, nil, clk)
		if arbiterCalls != 1 || actionCalls != 1 || registerCalls != 1 || extensionCalls != 1 ||
			capacityCalls != 1 || statusCalls != 1 || postHooksCalls != 1 {
			t.Fatalf("hook calls arbiter=%d action=%d register=%d extension=%d capacity=%d status=%d post=%d, want 1 each",
				arbiterCalls, actionCalls, registerCalls, extensionCalls, capacityCalls, statusCalls, postHooksCalls)
		}
		if runTickCalls != 0 || tryTickCalls != 0 || bootstrapCalls != 0 {
			t.Fatalf("New invoked tick hooks run=%d try=%d bootstrap=%d, want 0", runTickCalls, tryTickCalls, bootstrapCalls)
		}
		if svc.arb != failureArbiterRuntime(arb) || svc.act != actionRuntime(act) ||
			svc.tickExtension != tickExtension(ext) || svc.statusSource != statusSource(status) {
			t.Errorf("wired providers arb=%T act=%T ext=%T status=%T", svc.arb, svc.act, svc.tickExtension, svc.statusSource)
		}
		if _, ok := svc.voidSegmentHook.(seamTestVoidedHook); !ok {
			t.Errorf("voidSegmentHook = %T, want seamTestVoidedHook", svc.voidSegmentHook)
		}
		if _, ok := svc.pendingActionHook.(seamTestPendingHook); !ok {
			t.Errorf("pendingActionHook = %T, want seamTestPendingHook", svc.pendingActionHook)
		}
		if _, ok := svc.targetMissingHook.(seamTestTargetMissingHook); !ok {
			t.Errorf("targetMissingHook = %T, want seamTestTargetMissingHook", svc.targetMissingHook)
		}
		if _, ok := svc.landedHook.(seamTestLandedHook); !ok {
			t.Errorf("landedHook = %T, want seamTestLandedHook", svc.landedHook)
		}
		if svc.stages() != tickStages(stages) {
			t.Errorf("stages() = %T, want wired stages", svc.stages())
		}
		if len(svc.extensions) != 4 ||
			svc.extensions[1] != backgroundService(act) ||
			svc.extensions[2] != backgroundService(capacity) {
			t.Fatalf("extensions = %#v, want cleanup, action, capacity, follower", svc.extensions)
		}
		loop, ok := svc.extensions[0].(*cleanupLoop)
		if !ok || loop == nil || loop.repo != svc.repoKey() || loop.db != db || loop.clock != clk {
			t.Errorf("cleanup extension = %T %+v, want registered cleanupLoop scoped to service", svc.extensions[0], svc.extensions[0])
		}
		follower, ok := svc.extensions[3].(*runFollower)
		if !ok || follower == nil || follower.svc != svc || follower.clk != clk {
			t.Errorf("follower extension = %T %+v, want registered runFollower scoped to service", svc.extensions[3], svc.extensions[3])
		}
		ssiRequireHooksEqual(t, "Service.New", seams, runtimeSeams)
	})

	t.Run("nil providers are skipped in extension order", func(t *testing.T) {
		follower := &seamContractFakeBackground{name: "follower"}
		seams := runtimeTestSkeletonSeams()
		seams.newCleanupLoop = func(*Service) backgroundService { return nil }
		seams.newActionExecutor = func(*Service) actionRuntime { return nil }
		seams.newCapacityPoller = func(*Service, failureArbiterRuntime) backgroundService { return nil }
		seams.newRunFollower = func(*Service) backgroundService { return follower }
		runtimeSeams = seams

		svc := ssiMustNewService(t, external.Project{ID: 92, Name: "acme/nils", Target: "main"}, cfg, db, nil, nil, clk)
		if len(svc.extensions) != 1 || svc.extensions[0] != backgroundService(follower) {
			t.Fatalf("extensions = %#v, want only follower after nil providers are skipped", svc.extensions)
		}

		cleanup := &seamContractFakeBackground{name: "cleanup"}
		capacity := &seamContractFakeBackground{name: "capacity"}
		seams.newCleanupLoop = func(*Service) backgroundService { return cleanup }
		seams.newCapacityPoller = func(*Service, failureArbiterRuntime) backgroundService { return capacity }
		seams.newRunFollower = func(*Service) backgroundService { return nil }
		runtimeSeams = seams

		svc = ssiMustNewService(t, external.Project{ID: 93, Name: "acme/nils-mid", Target: "main"}, cfg, db, nil, nil, clk)
		if len(svc.extensions) != 2 ||
			svc.extensions[0] != backgroundService(cleanup) ||
			svc.extensions[1] != backgroundService(capacity) {
			t.Fatalf("extensions = %#v, want cleanup then capacity with action/follower nil", svc.extensions)
		}
	})
}

// TestSubmitSeamExtensionOrderAndShutdown checks Service.Start, WaitIdle and
// Stop drive extensions in the fixed order [cleanup, action, capacity,
// follower] and stop idempotently without leaving goroutines.
func TestSubmitSeamExtensionOrderAndShutdown(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	log := &seamContractFakeLog{}
	cleanup := &seamContractFakeBackground{name: "cleanup", log: log}
	act := &seamContractFakeAction{log: log}
	capacity := &seamContractFakeBackground{name: "capacity", log: log}
	follower := &seamContractFakeBackground{name: "follower", log: log}

	seams := runtimeTestSkeletonSeams()
	seams.newArbiter = func(*Service) failureArbiterRuntime { return &seamTestArbiter{} }
	seams.newActionExecutor = func(*Service) actionRuntime { return act }
	seams.newCleanupLoop = func(*Service) backgroundService { return cleanup }
	seams.newCapacityPoller = func(*Service, failureArbiterRuntime) backgroundService { return capacity }
	seams.newRunFollower = func(*Service) backgroundService { return follower }
	runtimeSeams = seams

	db := newStoreTestDB(t)
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	clk := &lcClock{now: lcBaseTime}
	svc := ssiMustNewService(t, external.Project{ID: 94, Name: "acme/shutdown", Target: "main"}, cfg, db, nil, nil, clk)
	if len(svc.extensions) != 4 ||
		svc.extensions[0] != backgroundService(cleanup) ||
		svc.extensions[1] != backgroundService(act) ||
		svc.extensions[2] != backgroundService(capacity) ||
		svc.extensions[3] != backgroundService(follower) {
		t.Fatalf("extensions = %#v, want cleanup, action, capacity, follower", svc.extensions)
	}

	ctx, cancel := context.WithTimeout(context.Background(), ssiHang)
	defer cancel()
	if err := svc.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle before Start: %v", err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default target actor missing after Start")
	}
	if err := svc.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-actor.done:
	case <-ctx.Done():
		t.Fatal("actor did not stop")
	}

	want := []string{
		"wait:cleanup", "wait:action", "wait:capacity", "wait:follower",
		"start:cleanup", "start:action", "start:capacity", "start:follower",
		"stop:cleanup", "stop:action", "stop:capacity", "stop:follower",
	}
	if got := log.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("lifecycle log = %v, want %v", got, want)
	}
	if starts, stops, waits := cleanup.counts(); starts != 1 || stops != 1 || waits != 1 {
		t.Errorf("cleanup counts = %d/%d/%d, want 1/1/1", starts, stops, waits)
	}
	if starts, stops, waits := act.counts(); starts != 1 || stops != 1 || waits != 1 {
		t.Errorf("action counts = %d/%d/%d, want 1/1/1", starts, stops, waits)
	}
	if starts, stops, waits := capacity.counts(); starts != 1 || stops != 1 || waits != 1 {
		t.Errorf("capacity counts = %d/%d/%d, want 1/1/1", starts, stops, waits)
	}
	if starts, stops, waits := follower.counts(); starts != 1 || stops != 1 || waits != 1 {
		t.Errorf("follower counts = %d/%d/%d, want 1/1/1", starts, stops, waits)
	}
}

// TestSubmitSeamBackgroundLoopsStopWaitIdleNoLeak starts the registered
// cleanup and run-follower loops and verifies Stop/WaitIdle are clean and
// leave no loop goroutines behind.
func TestSubmitSeamBackgroundLoopsStopWaitIdleNoLeak(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newCleanupLoop == nil || saved.newRunFollower == nil {
		t.Fatal("submit seams init registration missing")
	}
	seams := runtimeTestSkeletonSeams()
	seams.newCleanupLoop = saved.newCleanupLoop
	seams.newRunFollower = saved.newRunFollower
	runtimeSeams = seams

	db := newStoreTestDB(t)
	cfg := cleanupTestConfig()
	cfg.HistoryRetention = 30 * 24 * time.Hour
	cfg.EventRetention = 30 * 24 * time.Hour
	cfg.CleanupInterval = time.Hour
	clk := newCleanupTestClock(cleanupTestBaseTime)
	svc := ssiMustNewService(t, cleanupTestProject(95, "acme/loops"), cfg, db, nil, nil, clk)
	if len(svc.extensions) != 2 {
		t.Fatalf("extensions = %d, want cleanup and follower", len(svc.extensions))
	}
	loop := ssiCleanupLoopFromService(t, svc)
	follower := ssiFollowerFromService(t, svc)
	if loop.repo != svc.repoKey() || loop.db != db || loop.clock != clk {
		t.Errorf("cleanup loop = repo %q db %v clock %v, want service-scoped", loop.repo, loop.db, loop.clock)
	}
	if follower.svc != svc || follower.clk != clk {
		t.Errorf("run follower = svc %v clk %v, want service-scoped", follower.svc, follower.clk)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), ssiHang)
		defer cancel()
		_ = loop.Stop(ctx)
		_ = follower.Stop(ctx)
	})
	if err := loop.Start(context.Background()); err != nil {
		t.Fatalf("cleanup Start: %v", err)
	}
	if err := follower.Start(context.Background()); err != nil {
		t.Fatalf("follower Start: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ssiHang)
	defer cancel()
	if err := loop.WaitIdle(ctx); err != nil {
		t.Errorf("cleanup WaitIdle: %v", err)
	}
	if err := follower.WaitIdle(ctx); err != nil {
		t.Errorf("follower WaitIdle: %v", err)
	}
	if err := loop.Stop(ctx); err != nil {
		t.Errorf("cleanup Stop: %v", err)
	}
	if err := follower.Stop(ctx); err != nil {
		t.Errorf("follower Stop: %v", err)
	}
	ssiWaitGoroutineGone(t, "train.(*cleanupLoop).loop")
	ssiWaitGoroutineGone(t, "train.(*runFollower).loop")
	if err := loop.Stop(ctx); err != nil {
		t.Errorf("cleanup second Stop: %v", err)
	}
	if err := follower.Stop(ctx); err != nil {
		t.Errorf("follower second Stop: %v", err)
	}
	loop.mu.Lock()
	loopStarted := loop.started
	loop.mu.Unlock()
	follower.mu.Lock()
	followerStarted := follower.started
	follower.mu.Unlock()
	if loopStarted || followerStarted {
		t.Errorf("loops still started after Stop: cleanup=%v follower=%v", loopStarted, followerStarted)
	}
}

// TestSubmitIsolationSharedRequestsTargetsAndEvents submits the same request
// to two Services sharing one database and target name, checking project
// scoping of segments, target rows, events, linear validation calls and urgent
// voiding.
func TestSubmitIsolationSharedRequestsTargetsAndEvents(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newCleanupLoop == nil || saved.newRunFollower == nil {
		t.Fatal("submit seams init registration missing")
	}
	seams := runtimeTestSkeletonSeams()
	seams.newCleanupLoop = saved.newCleanupLoop
	seams.newRunFollower = saved.newRunFollower
	runtimeSeams = seams

	db := newStoreTestDB(t)
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	urgentHead := submitTestSHA('3')
	gh := newSubmitTestGitHub(map[string]string{
		"main":              base,
		"train/main/shared": head,
		"train/main/urgent": urgentHead,
	})
	extA := &submitTestExternal{}
	extB := &submitTestExternal{}
	clk := newSubmitTestClock(submitTestTime)
	cfg := submitTestConfig()
	svcA := ssiMustNewService(t, external.Project{ID: 71, Name: "acme/a", Target: "main"}, cfg, db, extA, gh, clk)
	svcB := ssiMustNewService(t, external.Project{ID: 72, Name: "acme/b", Target: "main"}, cfg, db, extB, gh, clk)
	repoA, repoB := svcA.repoKey(), svcB.repoKey()
	if repoA == repoB {
		t.Fatalf("repo keys collide: %q", repoA)
	}
	if svcA.extensions[0] == svcB.extensions[0] || svcA.extensions[1] == svcB.extensions[1] {
		t.Fatal("background extensions shared between project services")
	}
	for _, svc := range []*Service{svcA, svcB} {
		if _, perr := svc.actorFor(context.Background(), "main", targetAutoRegister); perr != nil {
			t.Fatalf("registering target for %s: %v", svc.repoKey(), perr)
		}
	}

	req := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/shared",
		Head:        head,
		Base:        base,
		Tag:         "shared-tag",
		RequestedBy: "dev",
	}
	respA, err := svcA.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("project A submit: %v", err)
	}
	respB, err := svcB.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("project B submit after project A: %v", err)
	}
	if respA.SegmentID == respB.SegmentID || respA.State != "accepted" || respB.State != "accepted" {
		t.Fatalf("responses A=%+v B=%+v, want distinct accepted segments", respA, respB)
	}
	if calls := extA.records(); len(calls) != 1 || calls[0].ID != 71 || extA.tokenCount() != 0 {
		t.Errorf("project A linear validation calls = %+v tokens=%d, want one for project 71", calls, extA.tokenCount())
	}
	if calls := extB.records(); len(calls) != 1 || calls[0].ID != 72 || extB.tokenCount() != 0 {
		t.Errorf("project B linear validation calls = %+v tokens=%d, want one for project 72", calls, extB.tokenCount())
	}

	replayA, err := svcA.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("project A replay: %v", err)
	}
	replayB, err := svcB.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("project B replay: %v", err)
	}
	if replayA.SegmentID != respA.SegmentID || replayB.SegmentID != respB.SegmentID {
		t.Fatalf("replays A=%+v B=%+v, want own segment ids %d/%d", replayA, replayB, respA.SegmentID, respB.SegmentID)
	}
	if len(extA.records()) != 1 || len(extB.records()) != 1 {
		t.Errorf("replay re-validated linear history: A=%d B=%d, want 1 each", len(extA.records()), len(extB.records()))
	}

	for _, tc := range []struct {
		name      string
		repo      string
		svc       *Service
		segmentID int64
	}{
		{"project A", repoA, svcA, respA.SegmentID},
		{"project B", repoB, svcB, respB.SegmentID},
	} {
		if got := submitCountRows(t, db, "train_segments", "repo = ? AND id = ?", tc.repo, tc.segmentID); got != 1 {
			t.Errorf("%s segment count = %d, want 1", tc.name, got)
		}
		if got := submitCountRows(t, db, "train_segments", "repo = ?", tc.repo); got != 1 {
			t.Errorf("%s total segments = %d, want 1", tc.name, got)
		}
		if got := submitCountRows(t, db, "train_targets", "repo = ? AND target = ?", tc.repo, "main"); got != 1 {
			t.Errorf("%s target rows = %d, want 1", tc.name, got)
		}
		if got := submitCountRows(t, db, "train_events", "repo = ? AND target = ?", tc.repo, "main"); got != 1 {
			t.Errorf("%s event rows = %d, want 1", tc.name, got)
		}
		events, eventsErr := tc.svc.store.eventsAfter(db, tc.repo, "main", 0, 0, 0)
		if eventsErr != nil {
			t.Fatalf("%s eventsAfter: %v", tc.name, eventsErr)
		}
		if len(events) != 1 || events[0].Type != "segment_accepted" || events[0].SegmentID != tc.segmentID {
			t.Errorf("%s events = %+v, want one segment_accepted for %d", tc.name, events, tc.segmentID)
		}
		target, found, targetErr := tc.svc.store.targetByKey(db, tc.repo, "main")
		if targetErr != nil || !found || target.NextBase != head {
			t.Errorf("%s target = %+v found=%v err=%v, want next_base %s", tc.name, target, found, targetErr, head)
		}
	}

	urgentReq := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/urgent",
		Head:        urgentHead,
		Base:        base,
		Mode:        "urgent",
		Reason:      "urgent project A only",
		RequestedBy: "alice",
	}
	if _, submitErr := svcA.Submit(context.Background(), urgentReq); submitErr != nil {
		t.Fatalf("project A urgent submit: %v", submitErr)
	}
	segA, found, err := svcA.store.segmentByID(db, repoA, respA.SegmentID)
	if err != nil || !found || segA.State != "voided" {
		t.Errorf("project A normal segment = %+v found=%v err=%v, want voided", segA, found, err)
	}
	segB, found, err := svcB.store.segmentByID(db, repoB, respB.SegmentID)
	if err != nil || !found || segB.State != "accepted" || segB.Ended != nil {
		t.Errorf("project B segment changed by project A urgent insert: %+v found=%v err=%v", segB, found, err)
	}
	eventsB, err := svcB.store.eventsAfter(db, repoB, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("project B eventsAfter: %v", err)
	}
	if len(eventsB) != 1 || eventsB[0].SegmentID != respB.SegmentID {
		t.Errorf("project B events after urgent A = %+v, want only original segment event", eventsB)
	}
}

// TestFollowupIsolationAcrossProjects runs the registered run follower on two
// Services sharing one database and target/run identifiers, verifying only
// the owning project's run and events change.
func TestFollowupIsolationAcrossProjects(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newCleanupLoop == nil || saved.newRunFollower == nil {
		t.Fatal("submit seams init registration missing")
	}
	seams := runtimeTestSkeletonSeams()
	seams.newCleanupLoop = saved.newCleanupLoop
	seams.newRunFollower = saved.newRunFollower
	runtimeSeams = seams

	db := newStoreTestDB(t)
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	ghA, ghB := newLCGitHub(), newLCGitHub()
	clientA, clientB := newRFClient(ghA), newRFClient(ghB)
	svcA := ssiMustNewService(t, external.Project{ID: 81, Name: "acme/follow-a", Target: "main"}, cfg, db, nil, clientA, newRFClock(lcBaseTime))
	svcB := ssiMustNewService(t, external.Project{ID: 82, Name: "acme/follow-b", Target: "main"}, cfg, db, nil, clientB, newRFClock(lcBaseTime))
	repoA, repoB := svcA.repoKey(), svcB.repoKey()
	followerA := ssiFollowerFromService(t, svcA)
	followerB := ssiFollowerFromService(t, svcB)
	if followerA == followerB || followerA.svc != svcA || followerB.svc != svcB {
		t.Fatalf("followers not isolated per service: A=%p B=%p", followerA, followerB)
	}

	storeTestSeedTarget(t, db, svcA.store, repoA, "main")
	storeTestSeedTarget(t, db, svcB.store, repoB, "main")
	for _, svc := range []*Service{svcA, svcB} {
		if _, err := svc.ensureActor("main"); err != nil {
			t.Fatalf("ensuring actor for %s: %v", svc.repoKey(), err)
		}
	}
	branch, head := "train/main/iso", "head-iso"
	seed := func(svc *Service, repo string) (segmentRow, runRow) {
		seg := segmentRow{
			Repo: repo, Target: "main", Branch: branch, Kind: "segment",
			Base: "base-" + branch, Head: head, RequestedBy: "tester",
			State: "failed", AcceptedAt: lcBaseTime.Add(-20 * time.Minute),
			Ended: rfTimePtr(lcBaseTime.Add(-10 * time.Minute)),
		}
		if err := svc.store.insertSegment(db, &seg); err != nil {
			t.Fatalf("insert segment %s: %v", repo, err)
		}
		run := runRow{
			Repo: repo, SegmentID: seg.ID, GitHubRunID: 8101, RunAttempt: 1,
			URL: "https://example.test/runs/8101/1", Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute)),
		}
		if err := svc.store.insertRun(db, &run); err != nil {
			t.Fatalf("insert run %s: %v", repo, err)
		}
		return seg, run
	}
	segA, runA := seed(svcA, repoA)
	segB, runB := seed(svcB, repoB)
	attempt := rfAttemptRun(8101, 1, "completed", "failure", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-5*time.Minute), runA.URL)
	clientA.setAttempt(8101, 1, attempt)
	clientB.setAttempt(8101, 1, attempt)
	endedAt := lcBaseTime.Add(-5 * time.Minute)

	if err := followerA.runRound(context.Background()); err != nil {
		t.Fatalf("follower A runRound: %v", err)
	}
	gotA, found, err := svcA.store.runByID(db, repoA, runA.ID)
	if err != nil || !found || gotA.Ended == nil || !gotA.Ended.Equal(endedAt) {
		t.Fatalf("project A run = %+v found=%v err=%v, want ended at %s", gotA, found, err, endedAt)
	}
	gotB, found, err := svcB.store.runByID(db, repoB, runB.ID)
	if err != nil || !found || gotB.Ended != nil {
		t.Fatalf("project B run changed by follower A: %+v found=%v err=%v", gotB, found, err)
	}
	eventsA, err := svcA.store.eventsAfter(db, repoA, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("project A eventsAfter: %v", err)
	}
	if len(eventsA) != 1 || eventsA[0].Type != "run_finished" || eventsA[0].SegmentID != segA.ID {
		t.Fatalf("project A events = %+v, want one run_finished for %d", eventsA, segA.ID)
	}
	eventsB, err := svcB.store.eventsAfter(db, repoB, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("project B eventsAfter: %v", err)
	}
	if len(eventsB) != 0 {
		t.Fatalf("project B events after follower A = %+v, want none", eventsB)
	}
	if calls := clientA.attemptCallsSnapshot(); len(calls) != 1 {
		t.Fatalf("project A attempt calls = %+v, want 1", calls)
	}
	if calls := clientB.attemptCallsSnapshot(); len(calls) != 0 {
		t.Fatalf("project B attempt calls after follower A = %+v, want none", calls)
	}

	if roundErr := followerB.runRound(context.Background()); roundErr != nil {
		t.Fatalf("follower B runRound: %v", roundErr)
	}
	gotB, found, err = svcB.store.runByID(db, repoB, runB.ID)
	if err != nil || !found || gotB.Ended == nil || !gotB.Ended.Equal(endedAt) {
		t.Fatalf("project B run after own follower = %+v found=%v err=%v, want ended", gotB, found, err)
	}
	eventsB, err = svcB.store.eventsAfter(db, repoB, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("project B eventsAfter: %v", err)
	}
	if len(eventsB) != 1 || eventsB[0].Type != "run_finished" || eventsB[0].SegmentID != segB.ID {
		t.Fatalf("project B events = %+v, want one run_finished for %d", eventsB, segB.ID)
	}
	eventsA, err = svcA.store.eventsAfter(db, repoA, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("project A eventsAfter: %v", err)
	}
	if len(eventsA) != 1 || eventsA[0].SegmentID != segA.ID {
		t.Fatalf("project A events changed by follower B = %+v", eventsA)
	}
	if calls := clientB.attemptCallsSnapshot(); len(calls) != 1 {
		t.Fatalf("project B attempt calls = %+v, want 1", calls)
	}
	if calls := clientA.attemptCallsSnapshot(); len(calls) != 1 {
		t.Fatalf("project A attempt calls after follower B = %+v, want still 1", calls)
	}
}

// TestCleanupIsolationViaServiceNew runs the registered cleanup loops from two
// Services sharing one database and target name, checking only stale rows of
// the owning project are deleted and event cursors stay per project.
func TestCleanupIsolationViaServiceNew(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newCleanupLoop == nil || saved.newRunFollower == nil {
		t.Fatal("submit seams init registration missing")
	}
	seams := runtimeTestSkeletonSeams()
	seams.newCleanupLoop = saved.newCleanupLoop
	seams.newRunFollower = saved.newRunFollower
	runtimeSeams = seams

	db := newStoreTestDB(t)
	cfg := cleanupTestConfig()
	cfg.HistoryRetention = 30 * 24 * time.Hour
	cfg.EventRetention = 30 * 24 * time.Hour
	cfg.CleanupInterval = time.Hour
	clkA, clkB := newCleanupTestClock(cleanupTestBaseTime), newCleanupTestClock(cleanupTestBaseTime)
	svcA := ssiMustNewService(t, cleanupTestProject(91, "acme/clean-a"), cfg, db, nil, nil, clkA)
	svcB := ssiMustNewService(t, cleanupTestProject(92, "acme/clean-b"), cfg, db, nil, nil, clkB)
	repoA, repoB := svcA.repoKey(), svcB.repoKey()
	loopA := ssiCleanupLoopFromService(t, svcA)
	loopB := ssiCleanupLoopFromService(t, svcB)
	if loopA == loopB || loopA.repo != repoA || loopB.repo != repoB ||
		loopA.db != db || loopB.db != db || loopA.clock != clkA || loopB.clock != clkB {
		t.Fatalf("cleanup loops not isolated per service: A=%+v B=%+v", loopA, loopB)
	}

	storeTestSeedTarget(t, db, svcA.store, repoA, "main")
	storeTestSeedTarget(t, db, svcB.store, repoB, "main")
	now := cleanupTestBaseTime.UTC()
	old := now.Add(-31 * 24 * time.Hour)
	oldEnded := old.UTC()
	recentEnded := now.Add(-time.Hour)
	segA, runA := cleanupTestSeedSegment(t, db, svcA.store,
		cleanupTestSegmentRow(repoA, "main", "train/main/iso-a", "landed", old.Add(-time.Hour), &oldEnded), 9301, &oldEnded, false)
	freshA, _ := cleanupTestSeedSegment(t, db, svcA.store,
		cleanupTestSegmentRow(repoA, "main", "train/main/fresh-a", "landed", now.Add(-2*time.Hour), &recentEnded), 0, nil, false)
	segB, runB := cleanupTestSeedSegment(t, db, svcB.store,
		cleanupTestSegmentRow(repoB, "main", "train/main/iso-b", "landed", old.Add(-time.Hour), &oldEnded), 9302, &oldEnded, false)
	freshB, _ := cleanupTestSeedSegment(t, db, svcB.store,
		cleanupTestSegmentRow(repoB, "main", "train/main/fresh-b", "landed", now.Add(-2*time.Hour), &recentEnded), 0, nil, false)

	actionAOld := cleanupTestInsertAction(t, db, svcA.store, repoA, "main", "land", "done", old, &oldEnded)
	actionAFresh := cleanupTestInsertAction(t, db, svcA.store, repoA, "main", "land", "done", now.Add(-2*time.Hour), &recentEnded)
	actionBOld := cleanupTestInsertAction(t, db, svcB.store, repoB, "main", "land", "done", old, &oldEnded)
	actionBFresh := cleanupTestInsertAction(t, db, svcB.store, repoB, "main", "land", "done", now.Add(-2*time.Hour), &recentEnded)

	eventAOld, _ := storeTestAppend(t, db, svcA.store, repoA, "main", cleanupTestEventDraft(old, "a-old"))
	eventBOld, _ := storeTestAppend(t, db, svcB.store, repoB, "main", cleanupTestEventDraft(old, "b-old"))
	eventARecent, _ := storeTestAppend(t, db, svcA.store, repoA, "main", cleanupTestEventDraft(now.Add(-time.Hour), "a-recent"))
	eventBRecent, _ := storeTestAppend(t, db, svcB.store, repoB, "main", cleanupTestEventDraft(now.Add(-time.Hour), "b-recent"))
	if len(eventAOld) != 1 || len(eventBOld) != 1 || len(eventARecent) != 1 || len(eventBRecent) != 1 {
		t.Fatal("seeding cleanup events failed")
	}

	statsA, err := loopA.runRound(context.Background())
	if err != nil {
		t.Fatalf("cleanup project A: %v", err)
	}
	if statsA.segments != 1 || statsA.actions != 1 || statsA.events != 1 {
		t.Errorf("cleanup A stats = %+v, want segments=1 actions=1 events=1", statsA)
	}
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 0, segA.ID)
	cleanupTestRequireCount(t, db, "train_runs", "id = ?", 0, runA.ID)
	cleanupTestRequireCount(t, db, "train_check_runs", "run_id = ?", 0, runA.ID)
	cleanupTestRequireCount(t, db, "train_failures", "segment_id = ?", 0, segA.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, freshA.ID)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 0, actionAOld)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionAFresh)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 0, eventAOld[0].ID)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, eventARecent[0].ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, segB.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, freshB.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, segB.ID)
	cleanupTestRequireCount(t, db, "train_runs", "id = ?", 1, runB.ID)
	cleanupTestRequireCount(t, db, "train_check_runs", "run_id = ?", 1, runB.ID)
	cleanupTestRequireCount(t, db, "train_failures", "segment_id = ?", 1, segB.ID)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionBOld)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionBFresh)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, eventBOld[0].ID)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, eventBRecent[0].ID)
	targetA, found, err := svcA.store.targetByKey(db, repoA, "main")
	if err != nil || !found || targetA.CleanedEventID != eventAOld[0].ID {
		t.Errorf("project A target = %+v found=%v err=%v, want cleaned %d", targetA, found, err, eventAOld[0].ID)
	}
	targetB, found, err := svcB.store.targetByKey(db, repoB, "main")
	if err != nil || !found || targetB.CleanedEventID != 0 {
		t.Errorf("project B target changed by A cleanup = %+v found=%v err=%v, want cleaned 0", targetB, found, err)
	}

	statsB, err := loopB.runRound(context.Background())
	if err != nil {
		t.Fatalf("cleanup project B: %v", err)
	}
	if statsB.segments != 1 || statsB.actions != 1 || statsB.events != 1 {
		t.Errorf("cleanup B stats = %+v, want segments=1 actions=1 events=1", statsB)
	}
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 0, segB.ID)
	cleanupTestRequireCount(t, db, "train_runs", "id = ?", 0, runB.ID)
	cleanupTestRequireCount(t, db, "train_check_runs", "run_id = ?", 0, runB.ID)
	cleanupTestRequireCount(t, db, "train_failures", "segment_id = ?", 0, segB.ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, freshB.ID)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 0, actionBOld)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionBFresh)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 0, eventBOld[0].ID)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, eventBRecent[0].ID)
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 1, freshA.ID)
	cleanupTestRequireCount(t, db, "train_actions", "id = ?", 1, actionAFresh)
	cleanupTestRequireCount(t, db, "train_events", "id = ?", 1, eventARecent[0].ID)
	targetB, found, err = svcB.store.targetByKey(db, repoB, "main")
	if err != nil || !found || targetB.CleanedEventID != eventBOld[0].ID {
		t.Errorf("project B target = %+v found=%v err=%v, want cleaned %d", targetB, found, err, eventBOld[0].ID)
	}
	targetA, found, err = svcA.store.targetByKey(db, repoA, "main")
	if err != nil || !found || targetA.CleanedEventID != eventAOld[0].ID || targetA.LastCursor != eventARecent[0].ID {
		t.Errorf("project A target changed by B cleanup = %+v found=%v err=%v", targetA, found, err)
	}
}

var ssiSQLTableRef = regexp.MustCompile(`(?i)\b(?:from|join|update|into|table|references)\s+"?([a-z_][a-z0-9_]*)`)

func ssiSQLTableRefs(query string) []string {
	matches := ssiSQLTableRef.FindAllStringSubmatch(query, -1)
	refs := make([]string, 0, len(matches))
	for _, match := range matches {
		refs = append(refs, match[1])
	}
	return refs
}

// TestSubmitSeamStaticGuard scans this unit's production files with the
// existing runtime import helpers for git/exec/token environment access and
// legacy tables, and additionally requires every SQL literal table reference
// to use the train_ prefix.
func TestSubmitSeamStaticGuard(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed to locate the train package directory")
	}
	root := filepath.Dir(thisFile)
	files := []string{"submit.go", "submit_schedule.go", "run_followup.go", "cleanup.go", "submit_seams.go"}

	var violations []runtimeImportViolation
	for _, name := range files {
		path := filepath.Join(root, name)
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		found, err := runtimeImportCollect(root, name, fset, file)
		if err != nil {
			t.Fatalf("scanning %s: %v", name, err)
		}
		violations = append(violations, found...)
		ast.Inspect(file, func(node ast.Node) bool {
			lit, ok := node.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value := runtimeImportUnquote(lit)
			if !runtimeImportLooksLikeSQL(value) {
				return true
			}
			for _, table := range ssiSQLTableRefs(value) {
				if strings.HasPrefix(strings.ToLower(table), "train_") {
					continue
				}
				violations = append(violations, runtimeImportViolation{
					kind: "sql",
					pos:  runtimeImportPosition(root, fset, lit.Pos()),
					msg:  "SQL literal references non-train_ table " + table,
				})
			}
			return true
		})
	}
	if len(violations) > 0 {
		for _, v := range violations {
			t.Errorf("%s %s: %s", v.kind, v.pos, v.msg)
		}
	}

	sample := "SELECT * FROM audit_logs JOIN train_segments ON train_segments.id = audit_logs.id"
	refs := ssiSQLTableRefs(sample)
	if !reflect.DeepEqual(refs, []string{"audit_logs", "train_segments"}) {
		t.Fatalf("ssiSQLTableRefs(%q) = %v, want [audit_logs train_segments]", sample, refs)
	}
}
