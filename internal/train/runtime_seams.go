package train

import (
	"context"
	"time"

	"gorm.io/gorm"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

// Recorder is the train package's metrics callback.
type Recorder interface {
	RecordHistogram(name string, labels map[string]string, seconds float64)
}

type backgroundService interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	WaitIdle(ctx context.Context) error
}

type tickExtension interface {
	ExtendTick(ctx context.Context, a *targetActor, st *tickState) error
}

type tickState struct {
	Target        targetRow
	Open          []segmentRow
	At            time.Time
	ObservedAt    time.Time
	BranchChanged []int64
}

type voidedSegmentHook interface {
	SegmentsVoided(ctx context.Context, target string, segmentIDs []int64) error
}

type pendingActionHook interface {
	PendingActions(ctx context.Context, target string, actionIDs []int64) error
}

type targetMissingCleanupHook interface {
	CleanupTargetMissing(ctx context.Context, a *targetActor, st *tickState, outcome voidOutcome) error
}

type landedSegmentHook interface {
	SegmentLanded(ctx context.Context, target string, segmentID int64) error
}

type segmentRuntimeInfo struct {
	Failure               *FailureEvidence
	WaitingForCheck       string
	ResourceBlocked       bool
	ResourceBlockedDetail string
	BranchProtectedDetail string
}

type targetRuntimeInfo struct {
	Failing        []FailureCheck
	BreakageDetail string
}

type statusSource interface {
	Resources(target string) map[string]ResourceStatus
	SegmentRuntime(tx *gorm.DB, seg segmentRow) (segmentRuntimeInfo, error)
	TargetRuntime(tx *gorm.DB, target targetRow) (targetRuntimeInfo, error)
}

// Shared arbiter constants and value types implemented by the action-arbiter unit.
const (
	arbiterHostedPool         = "hosted"
	arbiterPendingState       = "pending"
	arbiterPoolConflictDetail = "pool_conflict"
)

type runnerCapacity struct {
	Online int
	Busy   int
}

type capacitySnapshot struct {
	SelfHosted        map[string]runnerCapacity
	HostedInProgress  int
	MaxConcurrentJobs *int
	PoolConflicts     map[string]bool
	ObservedAt        time.Time
}

type segmentCandidate struct {
	Target     string
	Kind       string
	SegmentID  int
	AcceptedAt time.Time
	Pools      map[string]int
}

type admission struct {
	Target        string
	SegmentID     int
	Pools         map[string]int
	Granted       bool
	BlockedDetail string
}

type reservationSeed struct {
	Target    string
	SegmentID int
	Pool      string
	Demand    int
	State     string
	RunID     int64
	CreatedAt time.Time
	Jobs      []github.Job
}

// ResourceSnapshot is the resource view of one pool.
type ResourceSnapshot struct {
	Online            int
	Busy              int
	Pending           int
	Available         *int
	MaxConcurrentJobs *int
	InProgress        *int
}

type failureArbiterRuntime interface {
	Submit(candidate segmentCandidate)
	Admit(now time.Time) []admission
	ObserveJobs(target string, segmentID, runID int64, jobs []github.Job, now time.Time)
	RestoreReservation(target string, segmentID int, kind string, acceptedAt time.Time, pools map[string]int, now time.Time)
	ReconcileExpired(target string, candidates []segmentCandidate, now func() time.Time, active func(segmentID int) (bool, error)) error
	ExpiredCandidates(target string) []segmentCandidate
	Release(target string, segmentID int)
	ExpirePending(now time.Time, pollInterval time.Duration) []segmentCandidate
	Rebuild(seeds []reservationSeed, snapshot capacitySnapshot)
	UpdateSnapshot(snapshot capacitySnapshot)
	ResourceView() map[string]ResourceSnapshot
	resourceBlocked(seg segmentRow) (bool, string)
	cleanupTarget(target string)
	queuedCount() int
	TracksSegment(target string, segmentID int) bool
	SelfHostedLabels() []string
}

type actionRuntime interface {
	backgroundService
	Enqueue(ctx context.Context, tx *gorm.DB, repo string, intent actionIntent) (int64, error)
	enqueueAction(ctx context.Context, tx *gorm.DB, repo string, intent actionIntent, created time.Time) (int64, error)
	Register(kind string, h actionHandler)
	Kick()
	ReconcilePending(ctx context.Context) error
	writePendingResult(ctx context.Context, id int64, res actionResult) error
}

type tickStages interface {
	pollChecks(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error
	schedule(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error
}

type noopTickStages struct{}

func (noopTickStages) pollChecks(context.Context, *Service, failureArbiterRuntime, actionRuntime, *targetActor, *tickState, time.Time) error {
	return nil
}

func (noopTickStages) schedule(context.Context, *Service, failureArbiterRuntime, actionRuntime, *targetActor, *tickState, time.Time) error {
	return nil
}

type noopTickExtension struct{}

func (noopTickExtension) ExtendTick(context.Context, *targetActor, *tickState) error {
	return nil
}

type runtimePostCommitHooks struct {
	Voided        voidedSegmentHook
	Pending       pendingActionHook
	TargetMissing targetMissingCleanupHook
	Landed        landedSegmentHook
}

// runtimeHooks is the package-internal provider registry set by each split unit's init().
// Only the split unit that owns a field assigns it; the skeleton leaves nil/no-op defaults.
type runtimeHooks struct {
	newArbiter           func(*Service) failureArbiterRuntime
	newActionExecutor    func(*Service) actionRuntime
	registerCheckActions func(*Service, failureArbiterRuntime, actionRuntime)
	newTickExtension     func(*Service, failureArbiterRuntime, actionRuntime) tickExtension
	newCleanupLoop       func(*Service) backgroundService
	newCapacityPoller    func(*Service, failureArbiterRuntime) backgroundService
	newRunFollower       func(*Service) backgroundService
	newStatusSource      func(*Service) statusSource
	newPostCommitHooks   func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks
	stages               tickStages
	runTick              func(*targetActor, context.Context) error
	tryTick              func(*targetActor, context.Context) (bool, error)
	bootstrapRuntime     func(*Service, context.Context)
}

var runtimeSeams = runtimeHooks{
	stages:           noopTickStages{},
	newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
	runTick:          func(*targetActor, context.Context) error { return nil },
	tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
	bootstrapRuntime: func(*Service, context.Context) {},
}

var (
	_ tickStages    = noopTickStages{}
	_ tickExtension = noopTickExtension{}
)
