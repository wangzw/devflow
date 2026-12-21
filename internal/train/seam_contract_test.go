package train

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/metrics"
)

const seamContractHang = 5 * time.Second

var seamContractBaseTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type seamContractMetricsRecorder struct{}

func (seamContractMetricsRecorder) RecordHistogram(string, map[string]string, float64) {}

var (
	_ metrics.Recorder = seamContractMetricsRecorder{}
	_ github.Recorder  = seamContractMetricsRecorder{}
	_                  = func(o Options) metrics.Recorder { return o.Recorder }
	_                  = func(o ManagerOptions) metrics.Recorder { return o.Recorder }
	_                  = func(s *Service) metrics.Recorder { return s.recorder }
	_                  = func(m *Manager) metrics.Recorder { return m.recorder }
	_                  = func(r projectMetricsRecorder) metrics.Recorder { return r.base }
	_                  = func(c github.Config) github.Recorder { return c.Recorder }
)

type seamContractClock struct {
	now time.Time
}

func (c *seamContractClock) Now() time.Time {
	return c.now
}

func (*seamContractClock) After(time.Duration) <-chan time.Time {
	return nil
}

func seamContractProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main"}
}

func seamContractConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main"}
	return cfg
}

type seamContractCtxKey struct{}

type seamContractFakeLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *seamContractFakeLog) add(entry string) {
	l.mu.Lock()
	l.entries = append(l.entries, entry)
	l.mu.Unlock()
}

func (l *seamContractFakeLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

type seamContractFakeBackground struct {
	name string
	log  *seamContractFakeLog
	mu   sync.Mutex
	// counts records lifecycle calls per operation.
	starts, stops, waits int
}

func (b *seamContractFakeBackground) Start(context.Context) error {
	b.mu.Lock()
	b.starts++
	b.mu.Unlock()
	if b.log != nil {
		b.log.add("start:" + b.name)
	}
	return nil
}

func (b *seamContractFakeBackground) Stop(context.Context) error {
	b.mu.Lock()
	b.stops++
	b.mu.Unlock()
	if b.log != nil {
		b.log.add("stop:" + b.name)
	}
	return nil
}

func (b *seamContractFakeBackground) WaitIdle(context.Context) error {
	b.mu.Lock()
	b.waits++
	b.mu.Unlock()
	if b.log != nil {
		b.log.add("wait:" + b.name)
	}
	return nil
}

func (b *seamContractFakeBackground) counts() (starts, stops, waits int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.starts, b.stops, b.waits
}

type seamContractFakeArbiter struct {
	mu          sync.Mutex
	queued      int
	queuedCalls int
}

func (*seamContractFakeArbiter) Submit(segmentCandidate) {}

func (*seamContractFakeArbiter) Admit(time.Time) []admission { return nil }

func (*seamContractFakeArbiter) ObserveJobs(string, int64, int64, []github.Job, time.Time) {}

func (*seamContractFakeArbiter) RestoreReservation(string, int, string, time.Time, map[string]int, time.Time) {
}

func (*seamContractFakeArbiter) ReconcileExpired(string, []segmentCandidate, func() time.Time, func(int) (bool, error)) error {
	return nil
}

func (*seamContractFakeArbiter) ExpiredCandidates(string) []segmentCandidate { return nil }

func (*seamContractFakeArbiter) Release(string, int) {}

func (*seamContractFakeArbiter) ExpirePending(time.Time, time.Duration) []segmentCandidate {
	return nil
}

func (*seamContractFakeArbiter) Rebuild([]reservationSeed, capacitySnapshot) {}

func (*seamContractFakeArbiter) UpdateSnapshot(capacitySnapshot) {}

func (*seamContractFakeArbiter) ResourceView() map[string]ResourceSnapshot { return nil }

func (*seamContractFakeArbiter) resourceBlocked(segmentRow) (bool, string) { return false, "" }

func (*seamContractFakeArbiter) cleanupTarget(string) {}

func (a *seamContractFakeArbiter) queuedCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.queuedCalls++
	return a.queued
}

func (*seamContractFakeArbiter) TracksSegment(string, int) bool { return false }

func (*seamContractFakeArbiter) SelfHostedLabels() []string { return nil }

func (a *seamContractFakeArbiter) queuedCountCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queuedCalls
}

type seamContractActionCall struct {
	ctx     context.Context
	tx      *gorm.DB
	repo    string
	intent  actionIntent
	created time.Time
}

type seamContractFakeAction struct {
	log           *seamContractFakeLog
	mu            sync.Mutex
	starts, stops int
	waits         int
	enqueuedID    int64
	enqueueCalls  int
	lastEnqueue   seamContractActionCall
}

func (a *seamContractFakeAction) Start(context.Context) error {
	a.mu.Lock()
	a.starts++
	a.mu.Unlock()
	if a.log != nil {
		a.log.add("start:action")
	}
	return nil
}

func (a *seamContractFakeAction) Stop(context.Context) error {
	a.mu.Lock()
	a.stops++
	a.mu.Unlock()
	if a.log != nil {
		a.log.add("stop:action")
	}
	return nil
}

func (a *seamContractFakeAction) WaitIdle(context.Context) error {
	a.mu.Lock()
	a.waits++
	a.mu.Unlock()
	if a.log != nil {
		a.log.add("wait:action")
	}
	return nil
}

func (a *seamContractFakeAction) counts() (starts, stops, waits int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.starts, a.stops, a.waits
}

func (a *seamContractFakeAction) Enqueue(ctx context.Context, tx *gorm.DB, repo string, intent actionIntent) (int64, error) {
	return a.enqueueAction(ctx, tx, repo, intent, time.Time{})
}

func (a *seamContractFakeAction) enqueueAction(ctx context.Context, tx *gorm.DB, repo string, intent actionIntent, created time.Time) (int64, error) {
	a.mu.Lock()
	a.enqueueCalls++
	a.lastEnqueue = seamContractActionCall{ctx: ctx, tx: tx, repo: repo, intent: intent, created: created}
	id := a.enqueuedID
	a.mu.Unlock()
	return id, nil
}

func (*seamContractFakeAction) Register(string, actionHandler) {}

func (*seamContractFakeAction) Kick() {}

func (*seamContractFakeAction) ReconcilePending(context.Context) error { return nil }

func (*seamContractFakeAction) writePendingResult(context.Context, int64, actionResult) error {
	return nil
}

func (a *seamContractFakeAction) enqueueSnapshot() (seamContractActionCall, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastEnqueue, a.enqueueCalls
}

type seamContractFakeExtension struct {
	mu    sync.Mutex
	calls int
	ctx   context.Context
	actor *targetActor
	state *tickState
}

func (e *seamContractFakeExtension) ExtendTick(ctx context.Context, a *targetActor, st *tickState) error {
	e.mu.Lock()
	e.calls++
	e.ctx = ctx
	e.actor = a
	e.state = st
	e.mu.Unlock()
	return nil
}

func (e *seamContractFakeExtension) snapshot() (int, context.Context, *targetActor, *tickState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls, e.ctx, e.actor, e.state
}

type seamContractStageCall struct {
	kind  string
	ctx   context.Context
	svc   *Service
	arb   failureArbiterRuntime
	act   actionRuntime
	actor *targetActor
	state *tickState
	now   time.Time
}

type seamContractFakeStages struct {
	mu    sync.Mutex
	calls []seamContractStageCall
}

func (s *seamContractFakeStages) pollChecks(ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	s.record("pollChecks", ctx, svc, arb, act, a, st, now)
	return nil
}

func (s *seamContractFakeStages) schedule(ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	s.record("schedule", ctx, svc, arb, act, a, st, now)
	return nil
}

func (s *seamContractFakeStages) record(kind string, ctx context.Context, svc *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) {
	s.mu.Lock()
	s.calls = append(s.calls, seamContractStageCall{
		kind: kind, ctx: ctx, svc: svc, arb: arb, act: act, actor: a, state: st, now: now,
	})
	s.mu.Unlock()
}

func (s *seamContractFakeStages) snapshot() []seamContractStageCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seamContractStageCall(nil), s.calls...)
}

type seamContractFakeStatus struct {
	mu              sync.Mutex
	resourceTargets []string
	segmentTx       *gorm.DB
	segmentRows     []segmentRow
	targetTx        *gorm.DB
	targetRows      []targetRow
}

func (s *seamContractFakeStatus) Resources(target string) map[string]ResourceStatus {
	s.mu.Lock()
	s.resourceTargets = append(s.resourceTargets, target)
	s.mu.Unlock()
	return map[string]ResourceStatus{"hosted": {}}
}

func (s *seamContractFakeStatus) SegmentRuntime(tx *gorm.DB, seg segmentRow) (segmentRuntimeInfo, error) {
	s.mu.Lock()
	s.segmentTx = tx
	s.segmentRows = append(s.segmentRows, seg)
	s.mu.Unlock()
	return segmentRuntimeInfo{WaitingForCheck: "pending-check"}, nil
}

func (s *seamContractFakeStatus) TargetRuntime(tx *gorm.DB, target targetRow) (targetRuntimeInfo, error) {
	s.mu.Lock()
	s.targetTx = tx
	s.targetRows = append(s.targetRows, target)
	s.mu.Unlock()
	return targetRuntimeInfo{BreakageDetail: "broken"}, nil
}

func (s *seamContractFakeStatus) snapshot() (targets []string, segmentTx *gorm.DB, segmentRows []segmentRow, targetTx *gorm.DB, targetRows []targetRow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.resourceTargets...), s.segmentTx, append([]segmentRow(nil), s.segmentRows...),
		s.targetTx, append([]targetRow(nil), s.targetRows...)
}

type seamContractFakeVoidHook struct {
	log    *seamContractFakeLog
	mu     sync.Mutex
	calls  int
	ctx    context.Context
	target string
	ids    []int64
}

func (h *seamContractFakeVoidHook) SegmentsVoided(ctx context.Context, target string, segmentIDs []int64) error {
	h.mu.Lock()
	h.calls++
	h.ctx = ctx
	h.target = target
	h.ids = append([]int64(nil), segmentIDs...)
	h.mu.Unlock()
	if h.log != nil {
		h.log.add("voided")
	}
	return nil
}

func (h *seamContractFakeVoidHook) snapshot() (int, context.Context, string, []int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls, h.ctx, h.target, append([]int64(nil), h.ids...)
}

type seamContractFakePendingHook struct {
	log    *seamContractFakeLog
	mu     sync.Mutex
	calls  int
	ctx    context.Context
	target string
	ids    []int64
}

func (h *seamContractFakePendingHook) PendingActions(ctx context.Context, target string, actionIDs []int64) error {
	h.mu.Lock()
	h.calls++
	h.ctx = ctx
	h.target = target
	h.ids = append([]int64(nil), actionIDs...)
	h.mu.Unlock()
	if h.log != nil {
		h.log.add("pending")
	}
	return nil
}

func (h *seamContractFakePendingHook) snapshot() (int, context.Context, string, []int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls, h.ctx, h.target, append([]int64(nil), h.ids...)
}

type seamContractFakeMissingHook struct {
	mu      sync.Mutex
	calls   int
	ctx     context.Context
	actor   *targetActor
	state   *tickState
	outcome voidOutcome
}

func (h *seamContractFakeMissingHook) CleanupTargetMissing(ctx context.Context, a *targetActor, st *tickState, outcome voidOutcome) error {
	copied := voidOutcome{
		VoidedSegments: append([]int64(nil), outcome.VoidedSegments...),
		ActionIDs:      append([]int64(nil), outcome.ActionIDs...),
		NextBase:       outcome.NextBase,
	}
	h.mu.Lock()
	h.calls++
	h.ctx = ctx
	h.actor = a
	h.state = st
	h.outcome = copied
	h.mu.Unlock()
	return nil
}

func (h *seamContractFakeMissingHook) snapshot() (int, context.Context, *targetActor, *tickState, voidOutcome) {
	h.mu.Lock()
	defer h.mu.Unlock()
	outcome := voidOutcome{
		VoidedSegments: append([]int64(nil), h.outcome.VoidedSegments...),
		ActionIDs:      append([]int64(nil), h.outcome.ActionIDs...),
		NextBase:       h.outcome.NextBase,
	}
	return h.calls, h.ctx, h.actor, h.state, outcome
}

type seamContractFakeLandedHook struct {
	mu        sync.Mutex
	calls     int
	ctx       context.Context
	target    string
	segmentID int64
}

func (h *seamContractFakeLandedHook) SegmentLanded(ctx context.Context, target string, segmentID int64) error {
	h.mu.Lock()
	h.calls++
	h.ctx = ctx
	h.target = target
	h.segmentID = segmentID
	h.mu.Unlock()
	return nil
}

func (h *seamContractFakeLandedHook) snapshot() (int, context.Context, string, int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls, h.ctx, h.target, h.segmentID
}

var (
	_ backgroundService        = (*seamContractFakeBackground)(nil)
	_ actionRuntime            = (*seamContractFakeAction)(nil)
	_ failureArbiterRuntime    = (*seamContractFakeArbiter)(nil)
	_ tickStages               = (*seamContractFakeStages)(nil)
	_ tickExtension            = (*seamContractFakeExtension)(nil)
	_ statusSource             = (*seamContractFakeStatus)(nil)
	_ voidedSegmentHook        = (*seamContractFakeVoidHook)(nil)
	_ pendingActionHook        = (*seamContractFakePendingHook)(nil)
	_ targetMissingCleanupHook = (*seamContractFakeMissingHook)(nil)
	_ landedSegmentHook        = (*seamContractFakeLandedHook)(nil)
)

func seamContractRequireMethods(t *testing.T, iface reflect.Type, want []string) {
	t.Helper()
	got := make([]string, 0, iface.NumMethod())
	for i := 0; i < iface.NumMethod(); i++ {
		got = append(got, iface.Method(i).Name)
	}
	expected := append([]string(nil), want...)
	sort.Strings(got)
	sort.Strings(expected)
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("%s methods = %v, want %v", iface, got, expected)
	}
}

func seamContractRequireMethod(t *testing.T, iface reflect.Type, name string, params, results []reflect.Type) {
	t.Helper()
	var methodType reflect.Type
	found := false
	for i := 0; i < iface.NumMethod(); i++ {
		if m := iface.Method(i); m.Name == name {
			methodType = m.Type
			found = true
			break
		}
	}
	if !found {
		t.Errorf("%s missing method %s", iface, name)
		return
	}
	if methodType.NumIn() != len(params) || methodType.NumOut() != len(results) {
		t.Errorf("%s.%s signature = %s, want %d params and %d results", iface, name, methodType, len(params), len(results))
		return
	}
	for i, want := range params {
		if got := methodType.In(i); got != want {
			t.Errorf("%s.%s param %d = %s, want %s", iface, name, i, got, want)
		}
	}
	for i, want := range results {
		if got := methodType.Out(i); got != want {
			t.Errorf("%s.%s result %d = %s, want %s", iface, name, i, got, want)
		}
	}
}

func seamContractRequireFields(t *testing.T, typ reflect.Type, want []string) {
	t.Helper()
	if typ.Kind() != reflect.Struct {
		t.Fatalf("%s is not a struct", typ)
	}
	got := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		got = append(got, typ.Field(i).Name)
	}
	expected := append([]string(nil), want...)
	sort.Strings(got)
	sort.Strings(expected)
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("%s fields = %v, want %v", typ, got, expected)
	}
}

func seamContractRequireField(t *testing.T, typ reflect.Type, name string, want reflect.Type) {
	t.Helper()
	field, ok := typ.FieldByName(name)
	if !ok {
		t.Errorf("%s missing field %s", typ, name)
		return
	}
	if field.Type != want {
		t.Errorf("%s.%s type = %s, want %s", typ, name, field.Type, want)
	}
}

// TestSeamContractFrozenInterfacesAndHooks locks the method sets, signatures,
// hook registry fields and commit hook type consumed by split units.
func TestSeamContractFrozenInterfacesAndHooks(t *testing.T) {
	tCtx := reflect.TypeOf((*context.Context)(nil)).Elem()
	tErr := reflect.TypeOf((*error)(nil)).Elem()
	tString := reflect.TypeOf("")
	tInt := reflect.TypeOf(int(0))
	tInt64 := reflect.TypeOf(int64(0))
	tFloat64 := reflect.TypeOf(float64(0))
	tBool := reflect.TypeOf(false)
	tTime := reflect.TypeOf(time.Time{})
	tDuration := reflect.TypeOf(time.Duration(0))
	tStringMap := reflect.TypeOf(map[string]string(nil))
	tIntMap := reflect.TypeOf(map[string]int(nil))
	tService := reflect.TypeOf((*Service)(nil))
	tActor := reflect.TypeOf((*targetActor)(nil))
	tTickState := reflect.TypeOf((*tickState)(nil))
	tGorm := reflect.TypeOf((*gorm.DB)(nil))
	tArb := reflect.TypeOf((*failureArbiterRuntime)(nil)).Elem()
	tAct := reflect.TypeOf((*actionRuntime)(nil)).Elem()
	tEvent := reflect.TypeOf(Event{})
	tSegmentRow := reflect.TypeOf(segmentRow{})
	tTargetRow := reflect.TypeOf(targetRow{})
	tCandidate := reflect.TypeOf(segmentCandidate{})
	tCandidateSlice := reflect.TypeOf([]segmentCandidate(nil))
	tAdmissionSlice := reflect.TypeOf([]admission(nil))
	tJobSlice := reflect.TypeOf([]github.Job(nil))
	tReservationSeedSlice := reflect.TypeOf([]reservationSeed(nil))
	tCapacitySnapshot := reflect.TypeOf(capacitySnapshot{})
	tResourceSnapshotMap := reflect.TypeOf(map[string]ResourceSnapshot(nil))
	tInt64Slice := reflect.TypeOf([]int64(nil))
	tActionIntent := reflect.TypeOf(actionIntent{})
	tActionResult := reflect.TypeOf(actionResult{})
	tActionHandler := reflect.TypeOf(actionHandler(nil))
	tVoidOutcome := reflect.TypeOf(voidOutcome{})
	tSegmentRuntimeInfo := reflect.TypeOf(segmentRuntimeInfo{})
	tTargetRuntimeInfo := reflect.TypeOf(targetRuntimeInfo{})
	tResourceStatusMap := reflect.TypeOf(map[string]ResourceStatus(nil))
	tTimeFunc := reflect.TypeOf((func() time.Time)(nil))
	tActiveFunc := reflect.TypeOf((func(int) (bool, error))(nil))
	tCommitResult := reflect.TypeOf(commitResult{})

	tRecorder := reflect.TypeOf((*metrics.Recorder)(nil)).Elem()
	tBackground := reflect.TypeOf((*backgroundService)(nil)).Elem()
	tTickExtension := reflect.TypeOf((*tickExtension)(nil)).Elem()
	tTickStages := reflect.TypeOf((*tickStages)(nil)).Elem()
	tStatusSource := reflect.TypeOf((*statusSource)(nil)).Elem()
	tWatcher := reflect.TypeOf((*watcher)(nil)).Elem()
	tVoidedHook := reflect.TypeOf((*voidedSegmentHook)(nil)).Elem()
	tPendingHook := reflect.TypeOf((*pendingActionHook)(nil)).Elem()
	tMissingHook := reflect.TypeOf((*targetMissingCleanupHook)(nil)).Elem()
	tLandedHook := reflect.TypeOf((*landedSegmentHook)(nil)).Elem()

	seamContractRequireMethods(t, tRecorder, []string{"RecordHistogram"})
	seamContractRequireMethod(t, tRecorder, "RecordHistogram",
		[]reflect.Type{tString, tStringMap, tFloat64}, nil)
	if got := reflect.TypeOf(metrics.Labels(nil)); got != tStringMap {
		t.Errorf("metrics.Labels type = %s, want alias of %s", got, tStringMap)
	}
	var recorder metrics.Recorder = seamContractMetricsRecorder{}
	recorder.RecordHistogram("devflow_tick_duration_seconds", map[string]string{"target": "main", "project": "acme/app"}, 0.5)

	seamContractRequireMethods(t, tBackground, []string{"Start", "Stop", "WaitIdle"})
	for _, name := range []string{"Start", "Stop", "WaitIdle"} {
		seamContractRequireMethod(t, tBackground, name, []reflect.Type{tCtx}, []reflect.Type{tErr})
	}

	seamContractRequireMethods(t, tWatcher, []string{"enqueue", "close"})
	seamContractRequireMethod(t, tWatcher, "enqueue", []reflect.Type{tEvent}, []reflect.Type{tBool})
	seamContractRequireMethod(t, tWatcher, "close", nil, nil)

	seamContractRequireMethods(t, tTickExtension, []string{"ExtendTick"})
	seamContractRequireMethod(t, tTickExtension, "ExtendTick",
		[]reflect.Type{tCtx, tActor, tTickState}, []reflect.Type{tErr})

	seamContractRequireMethods(t, tTickStages, []string{"pollChecks", "schedule"})
	for _, name := range []string{"pollChecks", "schedule"} {
		seamContractRequireMethod(t, tTickStages, name,
			[]reflect.Type{tCtx, tService, tArb, tAct, tActor, tTickState, tTime}, []reflect.Type{tErr})
	}

	seamContractRequireMethods(t, tStatusSource, []string{"Resources", "SegmentRuntime", "TargetRuntime"})
	seamContractRequireMethod(t, tStatusSource, "Resources",
		[]reflect.Type{tString}, []reflect.Type{tResourceStatusMap})
	seamContractRequireMethod(t, tStatusSource, "SegmentRuntime",
		[]reflect.Type{tGorm, tSegmentRow}, []reflect.Type{tSegmentRuntimeInfo, tErr})
	seamContractRequireMethod(t, tStatusSource, "TargetRuntime",
		[]reflect.Type{tGorm, tTargetRow}, []reflect.Type{tTargetRuntimeInfo, tErr})

	seamContractRequireMethods(t, tVoidedHook, []string{"SegmentsVoided"})
	seamContractRequireMethod(t, tVoidedHook, "SegmentsVoided",
		[]reflect.Type{tCtx, tString, tInt64Slice}, []reflect.Type{tErr})
	seamContractRequireMethods(t, tPendingHook, []string{"PendingActions"})
	seamContractRequireMethod(t, tPendingHook, "PendingActions",
		[]reflect.Type{tCtx, tString, tInt64Slice}, []reflect.Type{tErr})
	seamContractRequireMethods(t, tMissingHook, []string{"CleanupTargetMissing"})
	seamContractRequireMethod(t, tMissingHook, "CleanupTargetMissing",
		[]reflect.Type{tCtx, tActor, tTickState, tVoidOutcome}, []reflect.Type{tErr})
	seamContractRequireMethods(t, tLandedHook, []string{"SegmentLanded"})
	seamContractRequireMethod(t, tLandedHook, "SegmentLanded",
		[]reflect.Type{tCtx, tString, tInt64}, []reflect.Type{tErr})

	seamContractRequireMethods(t, tArb, []string{
		"Submit", "Admit", "ObserveJobs", "RestoreReservation", "ReconcileExpired",
		"ExpiredCandidates", "Release", "ExpirePending", "Rebuild", "UpdateSnapshot",
		"ResourceView", "resourceBlocked", "cleanupTarget", "queuedCount",
		"TracksSegment", "SelfHostedLabels",
	})
	seamContractRequireMethod(t, tArb, "Submit", []reflect.Type{tCandidate}, nil)
	seamContractRequireMethod(t, tArb, "Admit", []reflect.Type{tTime}, []reflect.Type{tAdmissionSlice})
	seamContractRequireMethod(t, tArb, "ObserveJobs",
		[]reflect.Type{tString, tInt64, tInt64, tJobSlice, tTime}, nil)
	seamContractRequireMethod(t, tArb, "RestoreReservation",
		[]reflect.Type{tString, tInt, tString, tTime, tIntMap, tTime}, nil)
	seamContractRequireMethod(t, tArb, "ReconcileExpired",
		[]reflect.Type{tString, tCandidateSlice, tTimeFunc, tActiveFunc}, []reflect.Type{tErr})
	seamContractRequireMethod(t, tArb, "ExpiredCandidates",
		[]reflect.Type{tString}, []reflect.Type{tCandidateSlice})
	seamContractRequireMethod(t, tArb, "Release", []reflect.Type{tString, tInt}, nil)
	seamContractRequireMethod(t, tArb, "ExpirePending",
		[]reflect.Type{tTime, tDuration}, []reflect.Type{tCandidateSlice})
	seamContractRequireMethod(t, tArb, "Rebuild",
		[]reflect.Type{tReservationSeedSlice, tCapacitySnapshot}, nil)
	seamContractRequireMethod(t, tArb, "UpdateSnapshot", []reflect.Type{tCapacitySnapshot}, nil)
	seamContractRequireMethod(t, tArb, "ResourceView", nil, []reflect.Type{tResourceSnapshotMap})
	seamContractRequireMethod(t, tArb, "resourceBlocked",
		[]reflect.Type{tSegmentRow}, []reflect.Type{tBool, tString})
	seamContractRequireMethod(t, tArb, "cleanupTarget", []reflect.Type{tString}, nil)
	seamContractRequireMethod(t, tArb, "queuedCount", nil, []reflect.Type{tInt})
	seamContractRequireMethod(t, tArb, "TracksSegment",
		[]reflect.Type{tString, tInt}, []reflect.Type{tBool})
	seamContractRequireMethod(t, tArb, "SelfHostedLabels", nil, []reflect.Type{reflect.TypeOf([]string(nil))})

	seamContractRequireMethods(t, tAct, []string{
		"Start", "Stop", "WaitIdle", "Enqueue", "enqueueAction",
		"Register", "Kick", "ReconcilePending", "writePendingResult",
	})
	for _, name := range []string{"Start", "Stop", "WaitIdle"} {
		seamContractRequireMethod(t, tAct, name, []reflect.Type{tCtx}, []reflect.Type{tErr})
	}
	seamContractRequireMethod(t, tAct, "Enqueue",
		[]reflect.Type{tCtx, tGorm, tString, tActionIntent}, []reflect.Type{tInt64, tErr})
	seamContractRequireMethod(t, tAct, "enqueueAction",
		[]reflect.Type{tCtx, tGorm, tString, tActionIntent, tTime}, []reflect.Type{tInt64, tErr})
	seamContractRequireMethod(t, tAct, "Register",
		[]reflect.Type{tString, tActionHandler}, nil)
	seamContractRequireMethod(t, tAct, "Kick", nil, nil)
	seamContractRequireMethod(t, tAct, "ReconcilePending", []reflect.Type{tCtx}, []reflect.Type{tErr})
	seamContractRequireMethod(t, tAct, "writePendingResult",
		[]reflect.Type{tCtx, tInt64, tActionResult}, []reflect.Type{tErr})

	commitHook := reflect.TypeOf(commitPostHook(nil))
	if commitHook.NumIn() != 2 || commitHook.In(0) != tCtx || commitHook.In(1) != tCommitResult ||
		commitHook.NumOut() != 1 || commitHook.Out(0) != tErr {
		t.Errorf("commitPostHook type = %s, want func(context.Context, commitResult) error", commitHook)
	}

	hooksType := reflect.TypeOf(runtimeHooks{})
	if reflect.TypeOf(runtimeSeams) != hooksType {
		t.Errorf("runtimeSeams type = %s, want %s", reflect.TypeOf(runtimeSeams), hooksType)
	}
	seamContractRequireFields(t, hooksType, []string{
		"newArbiter", "newActionExecutor", "registerCheckActions", "newTickExtension",
		"newCleanupLoop", "newCapacityPoller", "newRunFollower", "newStatusSource",
		"newPostCommitHooks", "stages", "runTick", "tryTick", "bootstrapRuntime",
	})
	seamContractRequireField(t, hooksType, "newArbiter",
		reflect.TypeOf(func(*Service) failureArbiterRuntime { return nil }))
	seamContractRequireField(t, hooksType, "newActionExecutor",
		reflect.TypeOf(func(*Service) actionRuntime { return nil }))
	seamContractRequireField(t, hooksType, "registerCheckActions",
		reflect.TypeOf(func(*Service, failureArbiterRuntime, actionRuntime) {}))
	seamContractRequireField(t, hooksType, "newTickExtension",
		reflect.TypeOf(func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return nil }))
	seamContractRequireField(t, hooksType, "newCleanupLoop",
		reflect.TypeOf(func(*Service) backgroundService { return nil }))
	seamContractRequireField(t, hooksType, "newCapacityPoller",
		reflect.TypeOf(func(*Service, failureArbiterRuntime) backgroundService { return nil }))
	seamContractRequireField(t, hooksType, "newRunFollower",
		reflect.TypeOf(func(*Service) backgroundService { return nil }))
	seamContractRequireField(t, hooksType, "newStatusSource",
		reflect.TypeOf(func(*Service) statusSource { return nil }))
	seamContractRequireField(t, hooksType, "newPostCommitHooks",
		reflect.TypeOf(func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			return runtimePostCommitHooks{}
		}))
	seamContractRequireField(t, hooksType, "stages", tTickStages)
	seamContractRequireField(t, hooksType, "runTick",
		reflect.TypeOf(func(*targetActor, context.Context) error { return nil }))
	seamContractRequireField(t, hooksType, "tryTick",
		reflect.TypeOf(func(*targetActor, context.Context) (bool, error) { return false, nil }))
	seamContractRequireField(t, hooksType, "bootstrapRuntime",
		reflect.TypeOf(func(*Service, context.Context) {}))

	postHooksType := reflect.TypeOf(runtimePostCommitHooks{})
	seamContractRequireFields(t, postHooksType, []string{"Voided", "Pending", "TargetMissing", "Landed"})
	seamContractRequireField(t, postHooksType, "Voided", tVoidedHook)
	seamContractRequireField(t, postHooksType, "Pending", tPendingHook)
	seamContractRequireField(t, postHooksType, "TargetMissing", tMissingHook)
	seamContractRequireField(t, postHooksType, "Landed", tLandedHook)
}

// TestSeamContractRecorderTypesUseSharedMetrics checks train recorder fields
// use the shared metrics.Recorder type directly and rest alias values flow
// without conversion.
func TestSeamContractRecorderTypesUseSharedMetrics(t *testing.T) {
	shared := metrics.Recorder(seamContractMetricsRecorder{})
	var serviceOpts Options
	serviceOpts.Recorder = shared
	var managerOpts ManagerOptions
	managerOpts.Recorder = shared
	var restRecorder github.Recorder = shared
	var back metrics.Recorder = restRecorder
	if serviceOpts.Recorder != shared || managerOpts.Recorder != shared || back != shared {
		t.Fatal("recorder assignments did not preserve the shared metrics.Recorder value")
	}

	var restLabels github.Labels = metrics.Labels{"method": "BranchHead"}
	var plain map[string]string = restLabels
	var labels metrics.Labels = plain
	if len(labels) != 1 || labels["method"] != "BranchHead" {
		t.Fatalf("label aliases round trip = %v, want method=BranchHead", labels)
	}

	tRecorder := reflect.TypeOf((*metrics.Recorder)(nil)).Elem()
	checks := []struct {
		name  string
		typ   reflect.Type
		field string
	}{
		{name: "Options", typ: reflect.TypeOf(Options{}), field: "Recorder"},
		{name: "ManagerOptions", typ: reflect.TypeOf(ManagerOptions{}), field: "Recorder"},
		{name: "Service", typ: reflect.TypeOf((*Service)(nil)).Elem(), field: "recorder"},
		{name: "Manager", typ: reflect.TypeOf((*Manager)(nil)).Elem(), field: "recorder"},
		{name: "projectMetricsRecorder", typ: reflect.TypeOf(projectMetricsRecorder{}), field: "base"},
		{name: "rest.Config", typ: reflect.TypeOf(github.Config{}), field: "Recorder"},
	}
	for _, check := range checks {
		field, ok := check.typ.FieldByName(check.field)
		if !ok {
			t.Errorf("%s missing field %s", check.name, check.field)
			continue
		}
		if field.Type != tRecorder {
			t.Errorf("%s.%s type = %s, want %s", check.name, check.field, field.Type, tRecorder)
		}
	}
}

// TestSeamContractHooksInjectFakeProviders wires every runtimeSeams provider to
// a fake and checks it is installed, called with the right arguments and
// stopped in order.
func TestSeamContractHooksInjectFakeProviders(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	hookLog := &seamContractFakeLog{}
	lifecycleLog := &seamContractFakeLog{}
	hookCallLog := &seamContractFakeLog{}
	arbiter := &seamContractFakeArbiter{}
	action := &seamContractFakeAction{log: lifecycleLog, enqueuedID: 99}
	extension := &seamContractFakeExtension{}
	stagesFake := &seamContractFakeStages{}
	statusFake := &seamContractFakeStatus{}
	cleanupFake := &seamContractFakeBackground{name: "cleanup", log: lifecycleLog}
	capacityFake := &seamContractFakeBackground{name: "capacity", log: lifecycleLog}
	followerFake := &seamContractFakeBackground{name: "follower", log: lifecycleLog}
	voidFake := &seamContractFakeVoidHook{log: hookCallLog}
	pendingFake := &seamContractFakePendingHook{log: hookCallLog}
	missingFake := &seamContractFakeMissingHook{}
	landedFake := &seamContractFakeLandedHook{}

	var hookErrs []string
	recordHookErr := func(format string, args ...any) {
		hookErrs = append(hookErrs, fmt.Sprintf(format, args...))
	}
	var seenSvc *Service
	checkSvc := func(name string, s *Service) {
		hookLog.add(name)
		if s == nil {
			recordHookErr("%s got nil service", name)
			return
		}
		if seenSvc == nil {
			seenSvc = s
		} else if seenSvc != s {
			recordHookErr("%s service = %v, want %v", name, s, seenSvc)
		}
	}
	checkProviders := func(name string, arb failureArbiterRuntime, act actionRuntime) {
		if arb != failureArbiterRuntime(arbiter) {
			recordHookErr("%s arbiter = %v, want injected fake", name, arb)
		}
		if act != actionRuntime(action) {
			recordHookErr("%s action = %v, want injected fake", name, act)
		}
	}
	var (
		runTickCalls   int
		tryTickCalls   int
		bootstrapCalls int
		runTickActor   *targetActor
		tryTickActor   *targetActor
		runTickCtx     context.Context
		tryTickCtx     context.Context
		bootstrapSvc   *Service
		bootstrapCtx   context.Context
		bootstrapDone  = make(chan struct{})
	)
	runtimeSeams = runtimeHooks{
		newArbiter: func(s *Service) failureArbiterRuntime {
			checkSvc("arbiter", s)
			return arbiter
		},
		newActionExecutor: func(s *Service) actionRuntime {
			checkSvc("action", s)
			return action
		},
		registerCheckActions: func(s *Service, arb failureArbiterRuntime, act actionRuntime) {
			checkSvc("register", s)
			checkProviders("register", arb, act)
		},
		newTickExtension: func(s *Service, arb failureArbiterRuntime, act actionRuntime) tickExtension {
			checkSvc("extension", s)
			checkProviders("extension", arb, act)
			return extension
		},
		newPostCommitHooks: func(s *Service, arb failureArbiterRuntime, act actionRuntime) runtimePostCommitHooks {
			checkSvc("hooks", s)
			checkProviders("hooks", arb, act)
			return runtimePostCommitHooks{
				Voided:        voidFake,
				Pending:       pendingFake,
				TargetMissing: missingFake,
				Landed:        landedFake,
			}
		},
		newStatusSource: func(s *Service) statusSource {
			checkSvc("status", s)
			return statusFake
		},
		newCleanupLoop: func(s *Service) backgroundService {
			checkSvc("cleanup", s)
			return cleanupFake
		},
		newCapacityPoller: func(s *Service, arb failureArbiterRuntime) backgroundService {
			checkSvc("capacity", s)
			if arb != failureArbiterRuntime(arbiter) {
				recordHookErr("capacity arbiter = %v, want injected fake", arb)
			}
			return capacityFake
		},
		newRunFollower: func(s *Service) backgroundService {
			checkSvc("follower", s)
			return followerFake
		},
		stages: stagesFake,
		runTick: func(a *targetActor, ctx context.Context) error {
			runTickCalls++
			runTickActor = a
			runTickCtx = ctx
			return nil
		},
		tryTick: func(a *targetActor, ctx context.Context) (bool, error) {
			tryTickCalls++
			tryTickActor = a
			tryTickCtx = ctx
			return false, nil
		},
		bootstrapRuntime: func(s *Service, ctx context.Context) {
			bootstrapCalls++
			bootstrapSvc = s
			bootstrapCtx = ctx
			close(bootstrapDone)
		},
	}

	db := newStoreTestDB(t)
	svc, err := New(Options{
		Project: seamContractProject(7, "acme/seams"),
		Config:  seamContractConfig(),
		DB:      db,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   &seamContractClock{now: seamContractBaseTime},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), seamContractHang)
		defer cancel()
		_ = svc.Stop(stopCtx)
	})
	for _, msg := range hookErrs {
		t.Error(msg)
	}
	if seenSvc != svc {
		t.Errorf("hook service = %v, want %v", seenSvc, svc)
	}
	if got, want := hookLog.snapshot(), []string{
		"arbiter", "action", "register", "extension", "hooks", "status", "cleanup", "capacity", "follower",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("wireRuntime hook order = %v, want %v", got, want)
	}
	if svc.failureArbiter() != failureArbiterRuntime(arbiter) {
		t.Errorf("failureArbiter() = %v, want injected fake", svc.failureArbiter())
	}
	if svc.failureActionExecutor() != actionRuntime(action) {
		t.Errorf("failureActionExecutor() = %v, want injected fake", svc.failureActionExecutor())
	}
	if svc.tickExtension != tickExtension(extension) {
		t.Errorf("tickExtension = %v, want injected fake", svc.tickExtension)
	}
	if svc.stages() != tickStages(stagesFake) {
		t.Errorf("stages() = %v, want injected fake", svc.stages())
	}
	if svc.statusSource != statusSource(statusFake) {
		t.Errorf("statusSource = %v, want injected fake", svc.statusSource)
	}
	if svc.voidSegmentHook != voidedSegmentHook(voidFake) ||
		svc.pendingActionHook != pendingActionHook(pendingFake) ||
		svc.targetMissingHook != targetMissingCleanupHook(missingFake) ||
		svc.landedHook != landedSegmentHook(landedFake) {
		t.Errorf("post-commit hooks = %v/%v/%v/%v, want injected fakes",
			svc.voidSegmentHook, svc.pendingActionHook, svc.targetMissingHook, svc.landedHook)
	}
	if len(svc.extensions) != 4 ||
		svc.extensions[0] != backgroundService(cleanupFake) ||
		svc.extensions[1] != backgroundService(action) ||
		svc.extensions[2] != backgroundService(capacityFake) ||
		svc.extensions[3] != backgroundService(followerFake) {
		t.Errorf("extensions = %#v, want cleanup, action, capacity, follower", svc.extensions)
	}

	startCtx := context.WithValue(context.Background(), seamContractCtxKey{}, "start")
	if err = svc.Start(startCtx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if got, want := lifecycleLog.snapshot(), []string{
		"start:cleanup", "start:action", "start:capacity", "start:follower",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("extension start order = %v, want %v", got, want)
	}
	select {
	case <-bootstrapDone:
	case <-time.After(seamContractHang):
		t.Fatal("bootstrapRuntime hook did not complete")
	}
	if bootstrapCalls != 1 || bootstrapSvc != svc ||
		bootstrapCtx == nil || bootstrapCtx.Value(seamContractCtxKey{}) != "start" || bootstrapCtx.Err() != nil {
		t.Errorf("bootstrapRuntime calls=%d svcMatch=%v ctx=%v, want one call with service and live start values",
			bootstrapCalls, bootstrapSvc == svc, bootstrapCtx)
	}

	waitCtx := context.WithValue(context.Background(), seamContractCtxKey{}, "wait")
	if err = svc.WaitIdle(waitCtx); err != nil {
		t.Fatalf("WaitIdle() error = %v", err)
	}
	if arbiter.queuedCountCalls() == 0 {
		t.Error("WaitIdle did not consult the injected arbiter queuedCount")
	}
	if got, want := lifecycleLog.snapshot(), []string{
		"start:cleanup", "start:action", "start:capacity", "start:follower",
		"wait:cleanup", "wait:action", "wait:capacity", "wait:follower",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("extension wait order = %v, want %v", got, want)
	}

	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("actor missing after Start")
	}
	tickCtx := context.WithValue(context.Background(), seamContractCtxKey{}, "tick")
	if err = svc.TickNow(tickCtx, "main"); err != nil {
		t.Fatalf("TickNow() error = %v", err)
	}
	if runTickCalls != 1 || runTickActor != actor || runTickCtx != tickCtx {
		t.Errorf("runTick calls=%d actorMatch=%v ctxMatch=%v, want one call with actor and tick ctx",
			runTickCalls, runTickActor == actor, runTickCtx == tickCtx)
	}
	svc.periodicTick(tickCtx)
	if tryTickCalls != 1 || tryTickActor != actor || tryTickCtx != tickCtx {
		t.Errorf("tryTick calls=%d actorMatch=%v ctxMatch=%v, want one call with actor and tick ctx",
			tryTickCalls, tryTickActor == actor, tryTickCtx == tickCtx)
	}

	now := seamContractBaseTime
	state := &tickState{
		Target: targetRow{Repo: svc.repoKey(), Target: "main"},
		At:     now,
	}
	if err = svc.stages().pollChecks(tickCtx, svc, svc.failureArbiter(), svc.failureActionExecutor(), actor, state, now); err != nil {
		t.Fatalf("pollChecks() error = %v", err)
	}
	if err = svc.stages().schedule(tickCtx, svc, svc.failureArbiter(), svc.failureActionExecutor(), actor, state, now); err != nil {
		t.Fatalf("schedule() error = %v", err)
	}
	stageCalls := stagesFake.snapshot()
	if len(stageCalls) != 2 {
		t.Fatalf("stage calls = %d, want 2", len(stageCalls))
	}
	for i, wantKind := range []string{"pollChecks", "schedule"} {
		call := stageCalls[i]
		if call.kind != wantKind || call.ctx != tickCtx || call.svc != svc ||
			call.arb != failureArbiterRuntime(arbiter) || call.act != actionRuntime(action) ||
			call.actor != actor || call.state != state || !call.now.Equal(now) {
			t.Errorf("stage call %d = %+v, want %s with wired dependencies", i, call, wantKind)
		}
	}

	if err = svc.tickExtension.ExtendTick(tickCtx, actor, state); err != nil {
		t.Fatalf("ExtendTick() error = %v", err)
	}
	extCalls, extCtx, extActor, extState := extension.snapshot()
	if extCalls != 1 || extCtx != tickCtx || extActor != actor || extState != state {
		t.Errorf("ExtendTick calls=%d ctxMatch=%v actorMatch=%v stateMatch=%v",
			extCalls, extCtx == tickCtx, extActor == actor, extState == state)
	}

	resources := svc.statusSource.Resources("main")
	if len(resources) != 1 {
		t.Errorf("status Resources = %+v, want one pool", resources)
	}
	if _, ok := resources["hosted"]; !ok {
		t.Errorf("status Resources = %+v, want hosted pool", resources)
	}
	segmentInfo, err := svc.statusSource.SegmentRuntime(nil, segmentRow{ID: 9})
	if err != nil || segmentInfo.WaitingForCheck != "pending-check" {
		t.Errorf("SegmentRuntime = (%+v, %v), want pending-check", segmentInfo, err)
	}
	targetInfo, err := svc.statusSource.TargetRuntime(nil, targetRow{Target: "main"})
	if err != nil || targetInfo.BreakageDetail != "broken" {
		t.Errorf("TargetRuntime = (%+v, %v), want broken detail", targetInfo, err)
	}
	targets, segmentTx, segmentRows, targetTx, targetRows := statusFake.snapshot()
	if !reflect.DeepEqual(targets, []string{"main"}) || segmentTx != nil || len(segmentRows) != 1 ||
		segmentRows[0].ID != 9 || targetTx != nil || len(targetRows) != 1 || targetRows[0].Target != "main" {
		t.Errorf("status snapshot = targets:%v segmentTx:%v segmentRows:%+v targetTx:%v targetRows:%+v",
			targets, segmentTx, segmentRows, targetTx, targetRows)
	}

	hookOutcome := voidOutcome{VoidedSegments: []int64{11, 12}, ActionIDs: []int64{21, 22}}
	if err = svc.runVoidHooks(tickCtx, "main", hookOutcome); err != nil {
		t.Fatalf("runVoidHooks() error = %v", err)
	}
	if got, want := hookCallLog.snapshot(), []string{"voided", "pending"}; !reflect.DeepEqual(got, want) {
		t.Errorf("void hook order = %v, want %v", got, want)
	}
	voidCalls, voidCtx, voidTarget, voidIDs := voidFake.snapshot()
	if voidCalls != 1 || voidCtx != tickCtx || voidTarget != "main" || !reflect.DeepEqual(voidIDs, []int64{11, 12}) {
		t.Errorf("SegmentsVoided = calls:%d ctxMatch:%v target:%q ids:%v",
			voidCalls, voidCtx == tickCtx, voidTarget, voidIDs)
	}
	pendingCalls, pendingCtx, pendingTarget, pendingIDs := pendingFake.snapshot()
	if pendingCalls != 1 || pendingCtx != tickCtx || pendingTarget != "main" || !reflect.DeepEqual(pendingIDs, []int64{21, 22}) {
		t.Errorf("PendingActions = calls:%d ctxMatch:%v target:%q ids:%v",
			pendingCalls, pendingCtx == tickCtx, pendingTarget, pendingIDs)
	}
	if err = svc.targetMissingHook.CleanupTargetMissing(tickCtx, actor, state, hookOutcome); err != nil {
		t.Fatalf("CleanupTargetMissing() error = %v", err)
	}
	missingCalls, missingCtx, missingActor, missingState, missingOutcome := missingFake.snapshot()
	if missingCalls != 1 || missingCtx != tickCtx || missingActor != actor || missingState != state ||
		!reflect.DeepEqual(missingOutcome, hookOutcome) {
		t.Errorf("CleanupTargetMissing = calls:%d ctxMatch:%v actorMatch:%v stateMatch:%v outcome:%+v",
			missingCalls, missingCtx == tickCtx, missingActor == actor, missingState == state, missingOutcome)
	}
	if err = svc.landedHook.SegmentLanded(tickCtx, "main", 77); err != nil {
		t.Fatalf("SegmentLanded() error = %v", err)
	}
	landedCalls, landedCtx, landedTarget, landedID := landedFake.snapshot()
	if landedCalls != 1 || landedCtx != tickCtx || landedTarget != "main" || landedID != 77 {
		t.Errorf("SegmentLanded = calls:%d ctxMatch:%v target:%q id:%d",
			landedCalls, landedCtx == tickCtx, landedTarget, landedID)
	}

	intent := actionIntent{Kind: actionKindLand, Target: "main", SegmentID: 5, Head: "abc"}
	created := seamContractBaseTime.Add(time.Minute)
	id, err := enqueueActionIntent(tickCtx, svc, svc.failureActionExecutor(), nil, svc.repoKey(), intent, created)
	if err != nil || id != 99 {
		t.Fatalf("enqueueActionIntent = (%d, %v), want (99, nil)", id, err)
	}
	enqueueCall, enqueueCalls := action.enqueueSnapshot()
	if enqueueCalls != 1 || enqueueCall.ctx != tickCtx || enqueueCall.tx != nil ||
		enqueueCall.repo != "project:7" || enqueueCall.intent != intent || !enqueueCall.created.Equal(created) {
		t.Errorf("enqueueAction call = calls:%d ctxMatch:%v tx:%v repo:%q intent:%+v created:%v",
			enqueueCalls, enqueueCall.ctx == tickCtx, enqueueCall.tx, enqueueCall.repo,
			enqueueCall.intent, enqueueCall.created)
	}

	stopCtx := context.WithValue(context.Background(), seamContractCtxKey{}, "stop")
	if err = svc.Stop(stopCtx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if !errors.Is(bootstrapCtx.Err(), context.Canceled) {
		t.Errorf("bootstrap context error after Stop = %v, want context canceled", bootstrapCtx.Err())
	}
	if got, want := lifecycleLog.snapshot(), []string{
		"start:cleanup", "start:action", "start:capacity", "start:follower",
		"wait:cleanup", "wait:action", "wait:capacity", "wait:follower",
		"stop:cleanup", "stop:action", "stop:capacity", "stop:follower",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("extension lifecycle order = %v, want %v", got, want)
	}
	if starts, stops, waits := action.counts(); starts != 1 || stops != 1 || waits != 1 {
		t.Errorf("action lifecycle counts = (%d,%d,%d), want (1,1,1)", starts, stops, waits)
	}
	for name, bg := range map[string]*seamContractFakeBackground{
		"cleanup": cleanupFake, "capacity": capacityFake, "follower": followerFake,
	} {
		starts, stops, waits := bg.counts()
		if starts != 1 || stops != 1 || waits != 1 {
			t.Errorf("%s lifecycle counts = (%d,%d,%d), want (1,1,1)", name, starts, stops, waits)
		}
	}
	if !actor.isStopping() {
		t.Error("actor not stopping after Stop")
	}
	select {
	case <-actor.done:
	default:
		t.Error("actor goroutine did not exit after Stop")
	}
}

// TestSeamContractSkeletonDefaultsIsolatedFromDownstreamHooks simulates a
// downstream split unit registering hooks in init() and verifies skeleton test
// helpers and services built under them stay isolated from the global mutation.
func TestSeamContractSkeletonDefaultsIsolatedFromDownstreamHooks(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	downstreamCalls := 0
	runtimeSeams = runtimeHooks{
		stages: seamTestStages{},
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension {
			downstreamCalls++
			return seamTestExtension{}
		},
		newArbiter: func(*Service) failureArbiterRuntime {
			downstreamCalls++
			return &seamTestArbiter{}
		},
		runTick: func(*targetActor, context.Context) error {
			downstreamCalls++
			return errors.New("downstream runTick called")
		},
		tryTick: func(*targetActor, context.Context) (bool, error) {
			downstreamCalls++
			return true, errors.New("downstream tryTick called")
		},
		bootstrapRuntime: func(*Service, context.Context) { downstreamCalls++ },
	}

	db := newStoreTestDB(t)
	svc := actorTestNewService(t, db, actorTestProject(11, "acme/isolated"))
	if downstreamCalls != 0 {
		t.Errorf("New under skeleton seams called downstream hooks %d times", downstreamCalls)
	}
	if _, ok := svc.arb.(*seamTestArbiter); ok {
		t.Error("service captured downstream arbiter during skeleton test")
	}
	if _, ok := svc.tickExtension.(noopTickExtension); !ok {
		t.Errorf("service tickExtension = %T, want noopTickExtension", svc.tickExtension)
	}
	if _, ok := svc.stagesHook.(noopTickStages); !ok {
		t.Errorf("service stagesHook = %T, want noopTickStages", svc.stagesHook)
	}
	if _, ok := runtimeSeams.stages.(noopTickStages); !ok {
		t.Errorf("test seam stages = %T, want noopTickStages", runtimeSeams.stages)
	}
	if runtimeSeams.newTickExtension == nil {
		t.Fatal("test seam newTickExtension = nil")
	}
	if _, ok := runtimeSeams.newTickExtension(nil, nil, nil).(noopTickExtension); !ok {
		t.Errorf("test seam newTickExtension = %T, want noopTickExtension", runtimeSeams.newTickExtension(nil, nil, nil))
	}
	actor := &targetActor{s: svc, target: "main", repo: svc.repoKey()}
	ctx := context.Background()
	if err := actor.runTick(ctx); err != nil {
		t.Errorf("skeleton runTick error = %v, want nil", err)
	}
	if ran, err := actor.tryTick(ctx); ran || err != nil {
		t.Errorf("skeleton tryTick = (%v, %v), want (false, nil)", ran, err)
	}
	svc.bootstrapRuntime(ctx)
	if _, ok := svc.stages().(noopTickStages); !ok {
		t.Errorf("skeleton service stages() = %T, want noopTickStages", svc.stages())
	}
	if downstreamCalls != 0 {
		t.Errorf("skeleton test invoked downstream hooks %d times", downstreamCalls)
	}
}

// TestSeamContractDefaultAndNilHooksAreNoop checks default and nil hook values
// are safe no-ops and partially wired hooks fall back without panicking.
func TestSeamContractDefaultAndNilHooksAreNoop(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	runtimeSeams = runtimeTestSkeletonSeams()
	ctx := context.Background()

	if runtimeSeams.stages == nil {
		t.Error("default runtimeSeams.stages = nil")
	} else if _, ok := runtimeSeams.stages.(noopTickStages); !ok {
		t.Errorf("default runtimeSeams.stages = %T, want noopTickStages", runtimeSeams.stages)
	}
	if runtimeSeams.newTickExtension == nil {
		t.Error("default runtimeSeams.newTickExtension = nil")
	} else if _, ok := runtimeSeams.newTickExtension(nil, nil, nil).(noopTickExtension); !ok {
		t.Errorf("default newTickExtension = %T, want noopTickExtension", runtimeSeams.newTickExtension(nil, nil, nil))
	}
	if runtimeSeams.runTick == nil || runtimeSeams.tryTick == nil || runtimeSeams.bootstrapRuntime == nil {
		t.Fatal("default runtimeSeams dispatch functions must be non-nil")
	}
	actor := &targetActor{s: &Service{}, target: "main", repo: "project:7"}
	if err := actor.runTick(ctx); err != nil {
		t.Errorf("default runTick error = %v, want nil", err)
	}
	if ran, err := actor.tryTick(ctx); ran || err != nil {
		t.Errorf("default tryTick = (%v, %v), want (false, nil)", ran, err)
	}
	svcZero := &Service{}
	svcZero.bootstrapRuntime(ctx)

	if err := (noopTickStages{}).pollChecks(ctx, nil, nil, nil, nil, nil, time.Time{}); err != nil {
		t.Errorf("noopTickStages.pollChecks = %v, want nil", err)
	}
	if err := (noopTickStages{}).schedule(ctx, nil, nil, nil, nil, nil, time.Time{}); err != nil {
		t.Errorf("noopTickStages.schedule = %v, want nil", err)
	}
	if err := (noopTickExtension{}).ExtendTick(ctx, nil, nil); err != nil {
		t.Errorf("noopTickExtension.ExtendTick = %v, want nil", err)
	}

	runtimeSeams = runtimeHooks{}
	db := newStoreTestDB(t)
	zero, err := New(Options{
		Project: seamContractProject(7, "acme/zero"),
		Config:  seamContractConfig(),
		DB:      db,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   &seamContractClock{now: seamContractBaseTime},
	})
	if err != nil {
		t.Fatalf("zero-hook New() error = %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), seamContractHang)
		defer cancel()
		_ = zero.Stop(stopCtx)
	})
	if zero.arb != nil || zero.act != nil || zero.statusSource != nil {
		t.Errorf("zero hooks populated providers: arb=%v act=%v status=%v", zero.arb, zero.act, zero.statusSource)
	}
	if zero.voidSegmentHook != nil || zero.pendingActionHook != nil ||
		zero.targetMissingHook != nil || zero.landedHook != nil {
		t.Error("zero hooks populated post-commit hooks")
	}
	if _, ok := zero.tickExtension.(noopTickExtension); !ok {
		t.Errorf("zero-hook tickExtension = %T, want noopTickExtension", zero.tickExtension)
	}
	if _, ok := zero.stages().(noopTickStages); !ok {
		t.Errorf("zero-hook stages() = %T, want noopTickStages", zero.stages())
	}
	if len(zero.extensions) != 0 {
		t.Errorf("zero-hook extensions = %d, want 0", len(zero.extensions))
	}
	if err = zero.Start(ctx); err != nil {
		t.Fatalf("zero-hook Start() error = %v", err)
	}
	if err = zero.WaitIdle(ctx); err != nil {
		t.Fatalf("zero-hook WaitIdle() error = %v", err)
	}
	if err = zero.TickNow(ctx, "main"); err != nil {
		t.Fatalf("zero-hook TickNow() error = %v", err)
	}
	if err = zero.runVoidHooks(ctx, "main", voidOutcome{VoidedSegments: []int64{1}, ActionIDs: []int64{2}}); err != nil {
		t.Errorf("zero-hook runVoidHooks() error = %v", err)
	}
	stopZero, cancelZero := context.WithTimeout(ctx, seamContractHang)
	err = zero.Stop(stopZero)
	cancelZero()
	if err != nil {
		t.Fatalf("zero-hook Stop() error = %v", err)
	}

	runtimeSeams = runtimeHooks{
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return nil },
		newPostCommitHooks: func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			return runtimePostCommitHooks{}
		},
		newCleanupLoop:    func(*Service) backgroundService { return nil },
		newCapacityPoller: func(*Service, failureArbiterRuntime) backgroundService { return nil },
		newRunFollower:    func(*Service) backgroundService { return nil },
		newStatusSource:   func(*Service) statusSource { return nil },
	}
	partial, err := New(Options{
		Project: seamContractProject(8, "acme/partial"),
		Config:  seamContractConfig(),
		Clock:   &seamContractClock{now: seamContractBaseTime},
	})
	if err != nil {
		t.Fatalf("partial-hook New() error = %v", err)
	}
	if partial.failureArbiter() != nil || partial.failureActionExecutor() != nil || partial.statusSource != nil {
		t.Error("partial hooks populated nil-returning providers")
	}
	if _, ok := partial.tickExtension.(noopTickExtension); !ok {
		t.Errorf("partial-hook tickExtension = %T, want noopTickExtension", partial.tickExtension)
	}
	if _, ok := partial.stages().(noopTickStages); !ok {
		t.Errorf("partial-hook stages() = %T, want noopTickStages", partial.stages())
	}
	if len(partial.extensions) != 0 {
		t.Errorf("partial-hook extensions = %d, want 0", len(partial.extensions))
	}
	if partial.voidSegmentHook != nil || partial.pendingActionHook != nil ||
		partial.targetMissingHook != nil || partial.landedHook != nil {
		t.Error("partial hooks populated empty post-commit hooks")
	}
	partial.bootstrapRuntime(ctx)
	if err = partial.runVoidHooks(ctx, "main", voidOutcome{VoidedSegments: []int64{3}}); err != nil {
		t.Errorf("partial-hook runVoidHooks() error = %v", err)
	}
	stopPartial, cancelPartial := context.WithTimeout(ctx, seamContractHang)
	err = partial.Stop(stopPartial)
	cancelPartial()
	if err != nil {
		t.Fatalf("partial-hook Stop() error = %v", err)
	}

	var nilSvc *Service
	if nilSvc.repoKey() != "" || nilSvc.failureArbiter() != nil || nilSvc.failureActionExecutor() != nil {
		t.Error("nil Service accessors returned non-zero values")
	}
	if _, ok := nilSvc.stages().(noopTickStages); !ok {
		t.Errorf("nil Service stages() = %T, want noopTickStages", nilSvc.stages())
	}
	if err = nilSvc.runVoidHooks(ctx, "main", voidOutcome{}); err != nil {
		t.Errorf("nil Service runVoidHooks() error = %v", err)
	}
	nilSvc.bootstrapRuntime(ctx)
}
