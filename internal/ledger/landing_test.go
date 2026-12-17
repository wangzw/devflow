package ledger

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	landingLoopCommit = "0123456789abcdef0123456789abcdef01234567"
	landingLoopBase   = "fedcba9876543210fedcba9876543210fedcba98"
)

type landingLoopRig struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func newLandingLoopRig(t *testing.T) *landingLoopRig {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		return external.Commit{SHA: sha}, external.CommitExists, nil
	}
	f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		return true, nil
	}
	return &landingLoopRig{t: t, f: f, project: project}
}

func startLandingService(t *testing.T, svc *service, ctx context.Context) {
	t.Helper()
	t.Cleanup(svc.landing.stop)
	if err := svc.landing.start(ctx); err != nil {
		t.Fatalf("ledger test: starting landing loop: %v", err)
	}
}

func (r *landingLoopRig) start(ctx context.Context) {
	r.t.Helper()
	startLandingService(r.t, r.f.svc, ctx)
}

func (r *landingLoopRig) unit(title string) ItemID {
	r.t.Helper()
	return r.unitIn(r.project, title)
}

func (r *landingLoopRig) unitIn(project external.ProjectID, title string) ItemID {
	r.t.Helper()
	row := itemRow{ProjectID: project, Kind: KindUnit, Title: title}
	if err := r.f.db.Create(&row).Error; err != nil {
		r.t.Fatalf("ledger test: creating unit %q: %v", title, err)
	}
	r.f.event(r.t, "", newEvent{Item: row.ID, Event: EventCreated})
	return row.ID
}

func (r *landingLoopRig) board(item ItemID, commit string) EventID {
	r.t.Helper()
	return r.f.event(r.t, "", newEvent{
		Item:   item,
		Event:  EventBoarded,
		Commit: commit,
		Base:   landingLoopBase,
		Branch: "segment/test",
	})
}

func (r *landingLoopRig) boardWithWake(item ItemID, commit string) EventID {
	r.t.Helper()
	var id EventID
	err := r.f.svc.write(r.t.Context(), r.f.clock.Now(), func(w *writer) error {
		var err error
		id, err = w.addEvent(newEvent{
			Item:   item,
			Event:  EventBoarded,
			Commit: commit,
			Base:   landingLoopBase,
			Branch: "segment/test",
		})
		return err
	})
	if err != nil {
		r.t.Fatalf("ledger test: recording boarded event: %v", err)
	}
	return id
}

func (r *landingLoopRig) landed(item ItemID) []eventRow {
	r.t.Helper()
	var rows []eventRow
	if err := r.f.db.Where("item_id = ? AND event = ? AND deleted_at IS NULL", item, EventLanded).
		Order("id ASC").Find(&rows).Error; err != nil {
		r.t.Fatalf("ledger test: loading landed events for unit %d: %v", item, err)
	}
	return rows
}

func landingLoopTargetCIMetrics(t *testing.T, f *fixture) []metricRow {
	t.Helper()
	var out []metricRow
	for _, row := range lcMetrics(t, f) {
		if row.Name == targetCIMetricName {
			out = append(out, row)
		}
	}
	return out
}

func (r *landingLoopRig) addChangeQuiet(change external.Change) int64 {
	r.t.Helper()
	ext := r.f.external
	ext.mu.Lock()
	ext.nextSeq++
	change.Seq = ext.nextSeq
	ext.changes = append(ext.changes, change)
	seq := change.Seq
	ext.mu.Unlock()
	return seq
}

func landingLoopWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func landingLoopWaitSignal(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

func landingLoopWaitIdle(t *testing.T, svc *service) {
	t.Helper()
	landingLoopWaitFor(t, "landing loop to be idle", svc.Idle)
}

type landingLoopGate struct {
	blockFirstOnly bool
	result         bool

	mu          sync.Mutex
	calls       int
	entered     chan struct{}
	release     chan struct{}
	enteredOnce sync.Once
	releaseOnce sync.Once
}

func newLandingLoopGate(blockFirstOnly bool) *landingLoopGate {
	return &landingLoopGate{
		blockFirstOnly: blockFirstOnly,
		result:         true,
		entered:        make(chan struct{}),
		release:        make(chan struct{}),
	}
}

func (g *landingLoopGate) onTarget(ctx context.Context, _ external.ProjectID, _ string) (bool, error) {
	g.mu.Lock()
	g.calls++
	call := g.calls
	g.mu.Unlock()
	if g.blockFirstOnly && call > 1 {
		return true, nil
	}
	g.enteredOnce.Do(func() { close(g.entered) })
	select {
	case <-g.release:
		return g.result, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (g *landingLoopGate) releaseTarget() {
	g.releaseOnce.Do(func() { close(g.release) })
}

type landingLoopSubscribeExternal struct {
	*fakeExternal

	onSubscribe func()
}

func (e *landingLoopSubscribeExternal) Subscribe() <-chan struct{} {
	if e.onSubscribe != nil {
		e.onSubscribe()
	}
	return e.fakeExternal.Subscribe()
}

type landingLoopChangesErrorExternal struct {
	*fakeExternal

	mu  sync.Mutex
	err error
}

func (e *landingLoopChangesErrorExternal) Changes(tx *gorm.DB, after int64, limit int) ([]external.Change, error) {
	e.mu.Lock()
	err := e.err
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return e.fakeExternal.Changes(tx, after, limit)
}

func (e *landingLoopChangesErrorExternal) setError(err error) {
	e.mu.Lock()
	e.err = err
	e.mu.Unlock()
}

// TestLandingLoopRunsImmediatelyOnStart checks starting the service applies pending external changes before any wake or tick.
func TestLandingLoopRunsImmediatelyOnStart(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	base := r.f.clock.Now()
	started := base.Add(-time.Hour)
	r.f.external.addChange(lcCIFinished(t, r.project, 1, started, started.Add(12*time.Minute)))

	r.start(r.t.Context())
	landingLoopWaitFor(t, "target CI metric from the startup run", func() bool {
		return len(lcMetrics(t, r.f)) == 1
	})
	rows := lcMetrics(t, r.f)
	if row := rows[0]; row.ProjectID != r.project || row.Name != targetCIMetricName || row.Value != 720 || !row.At.Equal(base) {
		t.Fatalf("metric = %+v, want project %d target-ci 720 written at %v", row, r.project, base)
	}
	if pos, ok := lcPosition(t, r.f); !ok || pos != 1 {
		t.Fatalf("position = (%d, %v), want (1, true)", pos, ok)
	}
	landingLoopWaitIdle(t, r.f.svc)
}

// TestLandingLoopRegistersLandingFromDowntime checks REQ-operations-017: a unit boarded and landed while the service was stopped is registered at startup.
func TestLandingLoopRegistersLandingFromDowntime(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	unit := r.unit("unit")
	r.board(unit, landingLoopCommit)
	r.f.clock.Advance(3 * time.Minute)
	at := r.f.clock.Now()

	r.start(r.t.Context())
	landingLoopWaitFor(t, "landed event registered at startup", func() bool {
		return len(r.landed(unit)) == 1
	})
	landed := r.landed(unit)[0]
	if landed.Commit != landingLoopCommit || landed.Base != "" || landed.By != nil || !landed.At.Equal(at) {
		t.Fatalf("landed event = %+v, want service landing of %s at %v", landed, landingLoopCommit, at)
	}
	landingLoopWaitIdle(t, r.f.svc)
}

// TestLandingLoopChecksAfterBoardingWithoutClockAdvance checks boarding wakes the worker to check the target branch without advancing the clock.
func TestLandingLoopChecksAfterBoardingWithoutClockAdvance(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	unit := r.unit("unit")
	gate := newLandingLoopGate(false)
	r.f.external.OnTargetFn = gate.onTarget

	r.start(r.t.Context())
	landingLoopWaitIdle(t, r.f.svc)
	boardedAt := r.f.clock.Now()
	r.boardWithWake(unit, landingLoopCommit)
	landingLoopWaitSignal(t, "landing check after board wake", gate.entered)
	if r.f.svc.Idle() {
		t.Fatal("Idle = true while a boarded unit is being checked")
	}
	gate.releaseTarget()
	landingLoopWaitFor(t, "landed event after board wake", func() bool {
		return len(r.landed(unit)) == 1
	})
	landed := r.landed(unit)[0]
	if landed.Commit != landingLoopCommit || !landed.At.Equal(boardedAt) {
		t.Fatalf("landed event = %+v, want commit %s at %v", landed, landingLoopCommit, boardedAt)
	}
	landingLoopWaitIdle(t, r.f.svc)
}

// TestLandingLoopRunsOnExternalSignal checks an external change signal wakes the worker and processes the changes.
func TestLandingLoopRunsOnExternalSignal(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	r.start(r.t.Context())
	landingLoopWaitIdle(t, r.f.svc)

	base := r.f.clock.Now().Add(-10 * time.Minute)
	r.f.external.addChange(lcCIFinished(t, r.project, 1, base, base.Add(5*time.Minute)))
	landingLoopWaitFor(t, "target CI metric from signal", func() bool {
		return len(lcMetrics(t, r.f)) == 1
	})
	rows := lcMetrics(t, r.f)
	if rows[0].Value != 300 {
		t.Fatalf("metric value = %v, want 300", rows[0].Value)
	}
	if pos, ok := lcPosition(t, r.f); !ok || pos != 1 {
		t.Fatalf("position = (%d, %v), want (1, true)", pos, ok)
	}
	landingLoopWaitIdle(t, r.f.svc)
}

// TestLandingLoopProcessesOnMinuteTickWhenSignalLost checks a missed external signal is handled by the minute tick.
func TestLandingLoopProcessesOnMinuteTickWhenSignalLost(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	r.start(r.t.Context())
	landingLoopWaitIdle(t, r.f.svc)

	base := r.f.clock.Now().Add(-10 * time.Minute)
	r.addChangeQuiet(lcCIFinished(t, r.project, 1, base, base.Add(5*time.Minute)))
	if r.f.svc.Idle() {
		t.Fatal("Idle = true with an unprocessed external change")
	}
	if rows := lcMetrics(t, r.f); len(rows) != 0 {
		t.Fatalf("metrics before the minute tick = %+v, want none", rows)
	}

	r.f.clock.Advance(time.Minute)
	landingLoopWaitFor(t, "target CI metric after the minute tick", func() bool {
		return len(lcMetrics(t, r.f)) == 1
	})
	rows := lcMetrics(t, r.f)
	if rows[0].Value != 300 {
		t.Fatalf("metric value = %v, want 300", rows[0].Value)
	}
	if pos, ok := lcPosition(t, r.f); !ok || pos != 1 {
		t.Fatalf("position = (%d, %v), want (1, true)", pos, ok)
	}
	landingLoopWaitIdle(t, r.f.svc)
}

// TestLandingLoopChecksLandingWhenReadChangesFails checks a failed external-change write still runs landing checks and segment backfill, is logged as an error, and the wake from the landed event retries the read.
func TestLandingLoopChecksLandingWhenReadChangesFails(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	r.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, _ string) ([]string, error) {
		return []string{tip}, nil
	}
	unit := r.unit("unit")
	boarded := r.board(unit, landingLoopCommit)
	base := r.f.clock.Now().Add(-time.Minute)
	r.f.external.addChange(external.Change{
		ProjectID: r.project,
		Kind:      external.ChangeTargetMoved,
		At:        base,
	})
	r.f.fault.Arm(1)
	h := &landingCheckLog{}
	r.start(landingCheckContext(t.Context(), h))
	landingLoopWaitFor(t, "landed event despite readChanges failure", func() bool {
		return len(r.landed(unit)) == 1
	})
	landingLoopWaitIdle(t, r.f.svc)

	if !r.f.fault.Fired() {
		t.Fatal("write fault did not fire during readChanges")
	}
	errorRecords := 0
	for _, rec := range h.snapshot() {
		if rec.level == slog.LevelError {
			errorRecords++
			if got := landingCheckAttr(rec, "error"); !strings.Contains(got, dbtest.ErrInjected.Error()) {
				t.Fatalf("error log = %q, want it to contain %q", got, dbtest.ErrInjected.Error())
			}
		}
	}
	if errorRecords != 1 {
		t.Fatalf("error log records = %d, want 1", errorRecords)
	}
	landed := r.landed(unit)[0]
	if landed.Commit != landingLoopCommit || landed.By != nil {
		t.Fatalf("landed event = %+v, want service landing of %s", landed, landingLoopCommit)
	}
	var segments int64
	if err := r.f.db.Model(&segmentCommitRow{}).Where("event_id = ?", boarded).Count(&segments).Error; err != nil {
		t.Fatalf("ledger test: counting segment commits: %v", err)
	}
	if segments == 0 {
		t.Fatal("fillSegments did not run after readChanges failed")
	}
	if pos, ok := lcPosition(t, r.f); !ok || pos != 1 {
		t.Fatalf("position after landing wake retried readChanges = (%d, %v), want (1, true)", pos, ok)
	}
}

// TestLandingLoopStopCancelsOnTargetWait checks stop cancels an OnTarget wait once without warnings or errors.
func TestLandingLoopStopCancelsOnTargetWait(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	other := r.f.external.addProject("example/other")
	unit := r.unit("unit")
	otherUnit := r.unitIn(other, "other")
	r.board(unit, landingLoopCommit)
	r.board(otherUnit, landingLoopCommit)
	entered := make(chan struct{})
	returned := make(chan struct{})
	var enteredOnce, returnedOnce sync.Once
	targetCalls := 0
	r.f.external.OnTargetFn = func(ctx context.Context, _ external.ProjectID, _ string) (bool, error) {
		targetCalls++
		enteredOnce.Do(func() { close(entered) })
		<-ctx.Done()
		returnedOnce.Do(func() { close(returned) })
		return false, ctx.Err()
	}
	h := &landingCheckLog{}
	r.start(landingCheckContext(t.Context(), h))
	landingLoopWaitSignal(t, "OnTarget wait", entered)
	r.f.svc.landing.stop()
	select {
	case <-returned:
	default:
		t.Fatal("stop returned before the OnTarget call ended")
	}
	if targetCalls != 1 {
		t.Fatalf("OnTarget calls = %d, want 1", targetCalls)
	}
	if got := len(r.landed(unit)); got != 0 {
		t.Fatalf("landed event count after cancellation = %d, want 0", got)
	}
	if got := len(r.landed(otherUnit)); got != 0 {
		t.Fatalf("other unit landed event count after cancellation = %d, want 0", got)
	}
	for _, rec := range h.snapshot() {
		if rec.level >= slog.LevelWarn {
			t.Fatalf("log after stop = %+v, want no warnings or errors", rec)
		}
	}
	if !r.f.svc.Idle() {
		t.Fatal("Idle after stop = false, want true")
	}
	r.f.svc.landing.stop()
}

// TestLandingLoopHandlesChangesAfterRestart checks REQ-operations-017: a restarted instance processes pending changes and landings, and a third instance adds nothing.
func TestLandingLoopHandlesChangesAfterRestart(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	unit := r.unit("unit")
	r.board(unit, landingLoopCommit)
	base := r.f.clock.Now().Add(-time.Minute)
	r.f.external.addChange(lcCIFinished(t, r.project, 1, base, base.Add(10*time.Minute)))

	first := newService(r.f.db, r.f.external, r.f.sessions, r.f.clock)
	startLandingService(t, first, r.t.Context())
	landingLoopWaitFor(t, "target CI metric from the restarted instance", func() bool {
		return len(landingLoopTargetCIMetrics(t, r.f)) == 1
	})
	landingLoopWaitFor(t, "landing from the restarted instance", func() bool {
		return len(r.landed(unit)) == 1
	})
	landingLoopWaitIdle(t, first)
	first.landing.stop()

	metrics := landingLoopTargetCIMetrics(t, r.f)
	if len(metrics) != 1 || metrics[0].Value != 600 {
		t.Fatalf("target-ci metrics after restart = %+v, want one metric with value 600", metrics)
	}
	landed := r.landed(unit)
	if len(landed) != 1 || landed[0].Commit != landingLoopCommit {
		t.Fatalf("landed events after restart = %+v, want one with commit %s", landed, landingLoopCommit)
	}
	if pos, ok := lcPosition(t, r.f); !ok || pos != 1 {
		t.Fatalf("position after restart = (%d, %v), want (1, true)", pos, ok)
	}

	second := newService(r.f.db, r.f.external, r.f.sessions, r.f.clock)
	startLandingService(t, second, r.t.Context())
	landingLoopWaitIdle(t, second)
	if got := len(landingLoopTargetCIMetrics(t, r.f)); got != 1 {
		t.Fatalf("target-ci metric count after second instance = %d, want 1", got)
	}
	if got := len(r.landed(unit)); got != 1 {
		t.Fatalf("landed event count after second instance = %d, want 1", got)
	}
	if pos, ok := lcPosition(t, r.f); !ok || pos != 1 {
		t.Fatalf("position after second instance = (%d, %v), want (1, true)", pos, ok)
	}
}

// TestLandingIdleBeforeStartDoesNotQuery checks Idle is true before start without querying external changes.
func TestLandingIdleBeforeStartDoesNotQuery(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	base := r.f.clock.Now().Add(-time.Minute)
	r.addChangeQuiet(lcCIFinished(t, r.project, 1, base, base.Add(time.Minute)))
	r.f.svc.landing.wake()

	if !r.f.svc.Idle() {
		t.Fatal("Idle before start = false, want true")
	}
	if got := r.f.external.callCount("Changes"); got != 0 {
		t.Fatalf("Changes calls before start = %d, want 0", got)
	}
}

// TestLandingIdleWhileRunning checks Idle stays false while a run is waiting in OnTarget.
func TestLandingIdleWhileRunning(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	unit := r.unit("unit")
	gate := newLandingLoopGate(false)
	r.f.external.OnTargetFn = gate.onTarget

	r.start(r.t.Context())
	landingLoopWaitIdle(t, r.f.svc)
	r.boardWithWake(unit, landingLoopCommit)
	landingLoopWaitSignal(t, "landing check while running", gate.entered)
	for range 3 {
		if r.f.svc.Idle() {
			t.Fatal("Idle = true while a run is waiting in OnTarget")
		}
	}
	gate.releaseTarget()
	landingLoopWaitFor(t, "landed event", func() bool {
		return len(r.landed(unit)) == 1
	})
	landingLoopWaitIdle(t, r.f.svc)
}

// TestLandingIdleTracksUnsignaledExternalChange checks Idle is false for an external change written before its signal and true after processing.
func TestLandingIdleTracksUnsignaledExternalChange(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	r.start(r.t.Context())
	landingLoopWaitIdle(t, r.f.svc)

	base := r.f.clock.Now().Add(-10 * time.Minute)
	r.addChangeQuiet(lcCIFinished(t, r.project, 1, base, base.Add(5*time.Minute)))
	if r.f.svc.Idle() {
		t.Fatal("Idle = true with an external change written before its signal")
	}
	if rows := lcMetrics(t, r.f); len(rows) != 0 {
		t.Fatalf("metrics before the signal = %+v, want none", rows)
	}

	r.f.external.signal()
	landingLoopWaitFor(t, "target CI metric after signal", func() bool {
		return len(lcMetrics(t, r.f)) == 1
	})
	landingLoopWaitIdle(t, r.f.svc)
}

// TestLandingIdleAfterReadChangesFailure checks Idle becomes true after a failed readChanges run and false again when a new change arrives.
func TestLandingIdleAfterReadChangesFailure(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	r.start(r.t.Context())
	landingLoopWaitIdle(t, r.f.svc)

	base := r.f.clock.Now().Add(-10 * time.Minute)
	r.f.fault.Arm(1)
	r.f.external.addChange(lcCIFinished(t, r.project, 1, base, base.Add(5*time.Minute)))
	landingLoopWaitFor(t, "idle after a failed readChanges run", r.f.svc.Idle)
	if !r.f.svc.Idle() {
		t.Fatal("Idle after failed readChanges = false, want true")
	}
	if !r.f.fault.Fired() {
		t.Fatal("write fault did not fire during readChanges")
	}
	if rows := lcMetrics(t, r.f); len(rows) != 0 {
		t.Fatalf("metrics after failed readChanges = %+v, want none", rows)
	}
	if pos, ok := lcPosition(t, r.f); ok {
		t.Fatalf("position after failed readChanges = (%d, true), want absent", pos)
	}

	r.addChangeQuiet(lcCIFinished(t, r.project, 2, base, base.Add(time.Minute)))
	if r.f.svc.Idle() {
		t.Fatal("Idle = true after a new change following the failure")
	}
}

// TestLandingIdleAfterNextDueBeforeRunEnds checks Idle stays false from the next interval deadline until the run it starts finishes.
func TestLandingIdleAfterNextDueBeforeRunEnds(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	unit := r.unit("unit")
	r.board(unit, landingLoopCommit)
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		return false, nil
	}

	r.start(r.t.Context())
	landingLoopWaitIdle(t, r.f.svc)

	gate := newLandingLoopGate(false)
	gate.result = false
	r.f.external.mu.Lock()
	r.f.external.OnTargetFn = gate.onTarget
	r.f.external.mu.Unlock()

	r.f.clock.Advance(time.Minute)
	if r.f.svc.Idle() {
		t.Fatal("Idle = true at the next due time before its run starts")
	}
	landingLoopWaitSignal(t, "run started by the next due time", gate.entered)
	for range 3 {
		if r.f.svc.Idle() {
			t.Fatal("Idle = true after the next due time while the run is still waiting")
		}
	}
	gate.releaseTarget()
	landingLoopWaitIdle(t, r.f.svc)
}

// TestLandingIdleAfterStop checks Idle is true after stop and the worker does not process later wakes or ticks.
func TestLandingIdleAfterStop(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	r.start(r.t.Context())
	landingLoopWaitIdle(t, r.f.svc)

	base := r.f.clock.Now().Add(-time.Minute)
	r.addChangeQuiet(lcCIFinished(t, r.project, 1, base, base.Add(time.Minute)))
	if r.f.svc.Idle() {
		t.Fatal("Idle = true with an unprocessed change before stop")
	}
	changesBefore := r.f.external.callCount("Changes")

	r.f.svc.landing.stop()
	if !r.f.svc.Idle() {
		t.Fatal("Idle after stop = false, want true")
	}
	r.f.svc.landing.stop()
	if !r.f.svc.Idle() {
		t.Fatal("Idle after repeated stop = false, want true")
	}
	if got := r.f.external.callCount("Changes"); got != changesBefore {
		t.Fatalf("Changes calls after stop = %d, want %d", got, changesBefore)
	}
	r.f.svc.landing.wake()
	r.f.clock.Advance(time.Minute)
	if rows := lcMetrics(t, r.f); len(rows) != 0 {
		t.Fatalf("metrics after stop = %+v, want none", rows)
	}
}

// TestLandingIdleReturnsFalseWhenChangesQueryFails checks Idle is false when the external changes query fails and true after it recovers.
func TestLandingIdleReturnsFalseWhenChangesQueryFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		return external.Commit{SHA: sha}, external.CommitExists, nil
	}
	f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		return true, nil
	}
	ext := &landingLoopChangesErrorExternal{fakeExternal: f.external}
	f.svc = newService(f.db, ext, f.sessions, f.clock)
	r := &landingLoopRig{t: t, f: f, project: project}

	r.start(r.t.Context())
	landingLoopWaitIdle(t, f.svc)

	ext.setError(errors.New("changes unavailable"))
	if f.svc.Idle() {
		t.Fatal("Idle = true when the external changes query failed")
	}
	ext.setError(nil)
	if !f.svc.Idle() {
		t.Fatal("Idle = false after the external changes query recovered")
	}
}

// TestLandingLoopReportsLandingFailureAndFillsSegments checks a failed landing registration still runs segment backfill in the same run and is logged as an error.
func TestLandingLoopReportsLandingFailureAndFillsSegments(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	r.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, _ string) ([]string, error) {
		return []string{tip}, nil
	}
	unit := r.unit("unit")
	boarded := r.board(unit, landingLoopCommit)
	r.f.fault.Arm(1)
	h := &landingCheckLog{}
	r.start(landingCheckContext(t.Context(), h))
	landingLoopWaitFor(t, "error record for failed landing registration", func() bool {
		for _, rec := range h.snapshot() {
			if rec.level == slog.LevelError {
				return true
			}
		}
		return false
	})
	landingLoopWaitIdle(t, r.f.svc)

	if !r.f.fault.Fired() {
		t.Fatal("write fault did not fire during landing registration")
	}
	errorRecords := 0
	for _, rec := range h.snapshot() {
		if rec.level == slog.LevelError {
			errorRecords++
			if got := landingCheckAttr(rec, "error"); !strings.Contains(got, dbtest.ErrInjected.Error()) {
				t.Fatalf("error log = %q, want it to contain %q", got, dbtest.ErrInjected.Error())
			}
		}
	}
	if errorRecords != 1 {
		t.Fatalf("error log records = %d, want 1", errorRecords)
	}
	if got := len(r.landed(unit)); got != 0 {
		t.Fatalf("landed event count after failed registration = %d, want 0", got)
	}
	var rows []segmentCommitRow
	if err := r.f.db.Where("event_id = ?", boarded).Find(&rows).Error; err != nil {
		t.Fatalf("ledger test: loading segment commits: %v", err)
	}
	if len(rows) != 1 || rows[0].Commit != landingLoopCommit {
		t.Fatalf("segment commits = %+v, want one commit %s", rows, landingLoopCommit)
	}
}

// TestLandingLoopWarnsOncePerProjectAcrossSteps checks one run logs at most one warning per project across landing checks and segment backfill.
func TestLandingLoopWarnsOncePerProjectAcrossSteps(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	other := r.f.external.addProject("example/other")
	r.f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		if id == r.project {
			return external.Project{ID: id, Name: "example/app"}, nil
		}
		return external.Project{}, errors.New("project name unavailable")
	}
	unit := r.unit("unit")
	otherUnit := r.unitIn(other, "other")
	r.board(unit, landingLoopCommit)
	r.board(otherUnit, landingLoopCommit)
	targetErr := errors.New("target head unavailable")
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		return false, targetErr
	}
	r.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		return external.Commit{SHA: sha}, external.CommitUnknown, nil
	}
	h := &landingCheckLog{}
	if err := r.f.svc.landing.run(landingCheckContext(t.Context(), h)); err != nil {
		t.Fatalf("landing.run: %v", err)
	}
	warns := make(map[string]int)
	for _, rec := range h.snapshot() {
		if rec.level != slog.LevelWarn {
			t.Fatalf("unexpected log record = %+v, want only warnings", rec)
		}
		project := landingCheckAttr(rec, "project")
		if project == "" {
			t.Fatalf("warning record = %+v, want a project", rec)
		}
		reason := landingCheckAttr(rec, "error")
		if reason == "" {
			reason = landingCheckAttr(rec, "reason")
		}
		if reason == "" {
			t.Fatalf("warning record = %+v, want a reason", rec)
		}
		warns[project]++
	}
	want := map[string]int{"example/app": 1, fmt.Sprintf("%d", other): 1}
	if len(warns) != len(want) {
		t.Fatalf("warnings per project = %v, want %v", warns, want)
	}
	for project, count := range want {
		if warns[project] != count {
			t.Fatalf("warnings per project = %v, want %v", warns, want)
		}
	}
}

// TestLandingIdleKeepsTailAfterPositionReadFailure checks a failed position read keeps the remembered tail so Idle stays true until a new external change arrives.
func TestLandingIdleKeepsTailAfterPositionReadFailure(t *testing.T) {
	t.Parallel()
	r := newLandingLoopRig(t)
	h := &landingCheckLog{}
	r.start(landingCheckContext(t.Context(), h))
	landingLoopWaitIdle(t, r.f.svc)

	base := r.f.clock.Now().Add(-10 * time.Minute)
	r.f.external.addChange(lcCIFinished(t, r.project, 1, base, base.Add(5*time.Minute)))
	landingLoopWaitFor(t, "target CI metric", func() bool {
		return len(lcMetrics(t, r.f)) == 1
	})
	landingLoopWaitIdle(t, r.f.svc)

	var fired atomic.Bool
	const callbackName = "ledger-test-fail-position-read"
	if err := r.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "ledger_positions" {
			fired.Store(true)
			tx.AddError(errors.New("position read injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering position read failure: %v", err)
	}
	t.Cleanup(func() {
		if err := r.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing position read failure: %v", err)
		}
	})

	r.f.external.signal()
	landingLoopWaitFor(t, "failed position read", fired.Load)
	landingLoopWaitFor(t, "loop idle after failed position read", func() bool {
		return r.f.svc.landing.loop.Idle()
	})
	if !r.f.svc.Idle() {
		t.Fatal("Idle after failed position read = false, want true")
	}
	r.addChangeQuiet(lcCIFinished(t, r.project, 1, base, base.Add(time.Minute)))
	if r.f.svc.Idle() {
		t.Fatal("Idle = true after a new external change")
	}
}

// TestLandingLoopSubscribesBeforeStarting checks the worker subscribes to external signals before starting its loop.
func TestLandingLoopSubscribesBeforeStarting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var svc *service
	ext := &landingLoopSubscribeExternal{fakeExternal: f.external}
	ext.onSubscribe = func() {
		if !svc.landing.loop.Idle() {
			t.Error("landing loop is running when Subscribe is called")
		}
		if got := f.external.callCount("Changes"); got != 0 {
			t.Errorf("Changes calls before Subscribe = %d, want 0", got)
		}
	}
	svc = newService(f.db, ext, f.sessions, f.clock)
	startLandingService(t, svc, t.Context())
	landingLoopWaitIdle(t, svc)
}
