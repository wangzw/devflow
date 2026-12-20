package train

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type seamTestArbiter struct{}

func (*seamTestArbiter) Submit(segmentCandidate) {}

func (*seamTestArbiter) Admit(time.Time) []admission { return nil }

func (*seamTestArbiter) ObserveJobs(string, int64, int64, []github.Job, time.Time) {}

func (*seamTestArbiter) RestoreReservation(string, int, string, time.Time, map[string]int, time.Time) {
}

func (*seamTestArbiter) ReconcileExpired(string, []segmentCandidate, func() time.Time, func(int) (bool, error)) error {
	return nil
}

func (*seamTestArbiter) ExpiredCandidates(string) []segmentCandidate { return nil }

func (*seamTestArbiter) Release(string, int) {}

func (*seamTestArbiter) ExpirePending(time.Time, time.Duration) []segmentCandidate { return nil }

func (*seamTestArbiter) Rebuild([]reservationSeed, capacitySnapshot) {}

func (*seamTestArbiter) UpdateSnapshot(capacitySnapshot) {}

func (*seamTestArbiter) ResourceView() map[string]ResourceSnapshot { return nil }

func (*seamTestArbiter) resourceBlocked(segmentRow) (bool, string) { return false, "" }

func (*seamTestArbiter) cleanupTarget(string) {}

func (*seamTestArbiter) queuedCount() int { return 0 }

func (*seamTestArbiter) TracksSegment(string, int) bool { return false }

func (*seamTestArbiter) SelfHostedLabels() []string { return nil }

type seamTestAction struct{}

func (*seamTestAction) Start(context.Context) error { return nil }

func (*seamTestAction) Stop(context.Context) error { return nil }

func (*seamTestAction) WaitIdle(context.Context) error { return nil }

func (*seamTestAction) Enqueue(context.Context, *gorm.DB, string, actionIntent) (int64, error) {
	return 0, nil
}

func (*seamTestAction) enqueueAction(context.Context, *gorm.DB, string, actionIntent, time.Time) (int64, error) {
	return 0, nil
}

func (*seamTestAction) Register(string, actionHandler) {}

func (*seamTestAction) Kick() {}

func (*seamTestAction) ReconcilePending(context.Context) error { return nil }

func (*seamTestAction) writePendingResult(context.Context, int64, actionResult) error { return nil }

type seamTestStages struct{}

func (seamTestStages) pollChecks(context.Context, *Service, failureArbiterRuntime, actionRuntime, *targetActor, *tickState, time.Time) error {
	return nil
}

func (seamTestStages) schedule(context.Context, *Service, failureArbiterRuntime, actionRuntime, *targetActor, *tickState, time.Time) error {
	return nil
}

type seamTestExtension struct{}

func (seamTestExtension) ExtendTick(context.Context, *targetActor, *tickState) error { return nil }

type seamTestStatus struct{}

func (seamTestStatus) Resources(string) map[string]ResourceStatus { return nil }

func (seamTestStatus) SegmentRuntime(*gorm.DB, segmentRow) (segmentRuntimeInfo, error) {
	return segmentRuntimeInfo{}, nil
}

func (seamTestStatus) TargetRuntime(*gorm.DB, targetRow) (targetRuntimeInfo, error) {
	return targetRuntimeInfo{}, nil
}

type seamTestVoidedHook struct{}

func (seamTestVoidedHook) SegmentsVoided(context.Context, string, []int64) error { return nil }

type seamTestPendingHook struct{}

func (seamTestPendingHook) PendingActions(context.Context, string, []int64) error { return nil }

type seamTestTargetMissingHook struct{}

func (seamTestTargetMissingHook) CleanupTargetMissing(context.Context, *targetActor, *tickState, voidOutcome) error {
	return nil
}

type seamTestLandedHook struct{}

func (seamTestLandedHook) SegmentLanded(context.Context, string, int64) error { return nil }

var (
	_ backgroundService                                 = (*seamTestAction)(nil)
	_ actionRuntime                                     = (*seamTestAction)(nil)
	_ failureArbiterRuntime                             = (*seamTestArbiter)(nil)
	_ tickStages                                        = seamTestStages{}
	_ tickStages                                        = noopTickStages{}
	_ tickExtension                                     = seamTestExtension{}
	_ tickExtension                                     = noopTickExtension{}
	_ statusSource                                      = seamTestStatus{}
	_ voidedSegmentHook                                 = seamTestVoidedHook{}
	_ pendingActionHook                                 = seamTestPendingHook{}
	_ targetMissingCleanupHook                          = seamTestTargetMissingHook{}
	_ landedSegmentHook                                 = seamTestLandedHook{}
	_ func(*targetActor, context.Context) error         = (*targetActor).runTick
	_ func(*targetActor, context.Context) (bool, error) = (*targetActor).tryTick
)

func runtimeTestSkeletonSeams() runtimeHooks {
	return runtimeHooks{
		stages:           noopTickStages{},
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
}

// runtimeTestUseSkeletonSeams restores the skeleton-only hook set for a test.
// Production files' init() hooks (such as action_seams.go) are already
// installed in runtimeSeams, so tests that need the nil-provider skeleton
// defaults must use this helper rather than relying on the package defaults.
func runtimeTestUseSkeletonSeams(t *testing.T) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams = runtimeTestSkeletonSeams()
	t.Cleanup(func() { runtimeSeams = saved })
}

func TestSeamTypesFrozenSurface(t *testing.T) {
	if actorMailboxCapacity != 64 {
		t.Errorf("actorMailboxCapacity = %d, want 64", actorMailboxCapacity)
	}
	if arbiterHostedPool != "hosted" || arbiterPendingState != "pending" || arbiterPoolConflictDetail != "pool_conflict" {
		t.Errorf("arbiter constants = %q/%q/%q", arbiterHostedPool, arbiterPendingState, arbiterPoolConflictDetail)
	}
	for _, err := range []error{errActorStopped, errWorkLockOnActor, errServiceStopping, errActorMailboxFull, errTargetUnavailable} {
		if err == nil || err.Error() == "" {
			t.Errorf("actor error variable = %v, want non-empty error", err)
		}
	}

	opts := Options{
		Project:       external.Project{ID: 7, Name: "acme/app", Target: "main"},
		Config:        Config{},
		DB:            nil,
		External:      nil,
		Logger:        nil,
		Clock:         nil,
		Recorder:      nil,
		GitHub:        nil,
		GitHubFactory: nil,
	}
	if opts.Project.ID != 7 || opts.Project.Name != "acme/app" || opts.Project.Target != "main" {
		t.Errorf("Options project = %+v", opts.Project)
	}

	svc := &Service{}
	_ = svc.project
	_ = svc.cfg
	_ = svc.db
	_ = svc.store
	_ = svc.external
	_ = svc.logger
	_ = svc.clock
	_ = svc.recorder
	_ = svc.githubClient
	_ = svc.githubFactory
	_ = svc.extensions
	_ = svc.startedExtensions
	_ = svc.tickExtension
	_ = svc.statusSource
	_ = svc.voidSegmentHook
	_ = svc.pendingActionHook
	_ = svc.targetMissingHook
	_ = svc.landedHook
	_ = svc.arb
	_ = svc.act
	_ = &svc.regMu
	_ = svc.regLocks
	_ = svc.reservedTargets
	_ = &svc.activity
	_ = &svc.scheduleMu
	_ = &svc.mu
	_ = &svc.lifecycleMu
	_ = svc.actors
	_ = svc.retiring
	_ = svc.started
	_ = svc.stopping
	_ = svc.workCtx
	_ = svc.workCancel
	_ = svc.tickDone
	_ = svc.rounds
	_ = svc.roundChange
	_ = svc.syncWorks
	_ = svc.syncWorkChange
	_ = &svc.workMu
	_ = svc.workLocks
	_ = svc.pushTimeout
	_ = svc.judgmentTimeout
	_ = svc.landingWait
	_ = svc.submitTimeout
	_ = svc.repoKey()

	var registrationLock targetRegistrationLock
	_ = registrationLock.lock
	_ = registrationLock.refs

	actor := &targetActor{}
	_ = actor.s
	_ = actor.target
	_ = actor.repo
	_ = actor.goid
	_ = actor.ready
	_ = actor.done
	_ = &actor.mu
	_ = actor.queue
	_ = actor.pending
	_ = actor.activeCommits
	_ = actor.stopping
	_ = actor.stopped
	_ = actor.watchers
	_ = actor.change
	_ = actor.eventCh
	_ = &actor.cursorMu
	_ = actor.lastCursor
	_ = actor.stopCursor
	_ = actor.stopCursorSet

	_ = commitResult{Events: []Event{}, Cursor: 1, HookErr: nil}
	_ = watchSubscription{Target: "main", Cursor: 1, ObservedAt: time.Time{}}
	_ = targetAutoRegister
	_ = targetExistingOnly
	_ = actorTaskQueued
	_ = actorTaskRunning
	_ = actorTaskWithdrawn
	_ = actorTask{fn: func() error { return nil }, done: make(chan error, 1), state: actorTaskQueued}

	_ = tickState{Target: targetRow{}, Open: []segmentRow{}, At: time.Time{}, ObservedAt: time.Time{}, BranchChanged: []int64{}}
	_ = segmentRuntimeInfo{Failure: &FailureEvidence{}, WaitingForCheck: "", ResourceBlocked: false, ResourceBlockedDetail: "", BranchProtectedDetail: ""}
	_ = targetRuntimeInfo{Failing: []FailureCheck{}, BreakageDetail: ""}
	_ = runnerCapacity{Online: 1, Busy: 2}
	_ = capacitySnapshot{SelfHosted: map[string]runnerCapacity{}, HostedInProgress: 1, MaxConcurrentJobs: nil, PoolConflicts: map[string]bool{}, ObservedAt: time.Time{}}
	_ = segmentCandidate{Target: "main", Kind: "segment", SegmentID: 1, AcceptedAt: time.Time{}, Pools: map[string]int{}}
	_ = admission{Target: "main", SegmentID: 1, Pools: map[string]int{}, Granted: true, BlockedDetail: ""}
	_ = reservationSeed{Target: "main", SegmentID: 1, Pool: arbiterHostedPool, Demand: 1, State: arbiterPendingState, RunID: 1, CreatedAt: time.Time{}, Jobs: []github.Job{}}
	_ = ResourceSnapshot{Online: 1, Busy: 0, Pending: 1, Available: nil, MaxConcurrentJobs: nil, InProgress: nil}

	_ = runtimePostCommitHooks{
		Voided:        seamTestVoidedHook{},
		Pending:       seamTestPendingHook{},
		TargetMissing: seamTestTargetMissingHook{},
		Landed:        seamTestLandedHook{},
	}
	_ = runtimeHooks{
		newArbiter:           func(*Service) failureArbiterRuntime { return nil },
		newActionExecutor:    func(*Service) actionRuntime { return nil },
		registerCheckActions: func(*Service, failureArbiterRuntime, actionRuntime) {},
		newTickExtension:     func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return nil },
		newCleanupLoop:       func(*Service) backgroundService { return nil },
		newCapacityPoller:    func(*Service, failureArbiterRuntime) backgroundService { return nil },
		newRunFollower:       func(*Service) backgroundService { return nil },
		newStatusSource:      func(*Service) statusSource { return nil },
		newPostCommitHooks: func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			return runtimePostCommitHooks{}
		},
		stages:           nil,
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
	_ = targetEntryMode(0)
	_ = failureArbiterRuntime(&seamTestArbiter{})
	_ = actionRuntime(&seamTestAction{})
	_ = statusSource(seamTestStatus{})
	_ = (*Service).repoKey
	_ = (*Service).workLock
	_ = (*Service).isActorGoroutine
	_ = (*Service).stages
	_ = (*Service).bootstrapRuntime
	_ = (*targetActor).eventSignal
	_ = (*targetActor).isStopping
	_ = (*targetActor).subscribeWatch
	_ = (*targetActor).unsubscribeWatch
	_ = (*targetActor).closeWatchers
	_ = (*targetActor).captureFinalCursor
	_ = (*targetActor).finalCursor
	_ = (*targetActor).commitWithHooks
	_ = (*targetActor).lockWork
	_ = (*targetActor).tryLockWork
}

func TestRuntimeSeamsDefaultNoops(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	runtimeSeams = runtimeHooks{}

	ctx := context.Background()
	svc := &Service{}
	if _, ok := svc.stages().(noopTickStages); !ok {
		t.Fatalf("Service.stages() fallback = %T, want noopTickStages", svc.stages())
	}
	if err := (noopTickStages{}).pollChecks(ctx, svc, nil, nil, nil, nil, time.Time{}); err != nil {
		t.Errorf("noopTickStages.pollChecks = %v, want nil", err)
	}
	if err := (noopTickStages{}).schedule(ctx, svc, nil, nil, nil, nil, time.Time{}); err != nil {
		t.Errorf("noopTickStages.schedule = %v, want nil", err)
	}
	ext := noopTickExtension{}
	if err := ext.ExtendTick(ctx, nil, nil); err != nil {
		t.Errorf("noopTickExtension.ExtendTick = %v, want nil", err)
	}
	svc.bootstrapRuntime(ctx)
	actor := &targetActor{s: svc}
	if err := actor.runTick(ctx); err != nil {
		t.Errorf("default runTick = %v, want nil", err)
	}
	if ran, err := actor.tryTick(ctx); err != nil || ran {
		t.Errorf("default tryTick = (%v, %v), want (false, nil)", ran, err)
	}
	if runtimeSeams.newTickExtension != nil {
		t.Error("empty runtimeSeams.newTickExtension is non-nil, want nil")
	}

	var closed bool
	runtimeSeams = runtimeHooks{
		stages: seamTestStages{},
		runTick: func(a *targetActor, ctx context.Context) error {
			closed = true
			return errors.New("run tick")
		},
		tryTick: func(a *targetActor, ctx context.Context) (bool, error) {
			return true, nil
		},
		bootstrapRuntime: func(s *Service, ctx context.Context) {
			closed = true
		},
	}
	if _, ok := svc.stages().(seamTestStages); !ok {
		t.Fatalf("Service.stages() = %T, want seamTestStages", svc.stages())
	}
	svc.bootstrapRuntime(ctx)
	if !closed {
		t.Fatal("bootstrapRuntime hook was not called")
	}
	if err := actor.runTick(ctx); err == nil || err.Error() != "run tick" {
		t.Errorf("runTick error = %v, want run tick", err)
	}
	if ran, err := actor.tryTick(ctx); err != nil || !ran {
		t.Errorf("tryTick = (%v, %v), want (true, nil)", ran, err)
	}
	if runtimeSeams.newTickExtension != nil {
		t.Error("runtimeSeams.newTickExtension is non-nil, want nil")
	}
}
