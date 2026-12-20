package train

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

const coreTestHang = 5 * time.Second

var coreTestBaseTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type coreTestClock struct {
	now time.Time
}

func (c *coreTestClock) Now() time.Time {
	return c.now
}

func (*coreTestClock) After(time.Duration) <-chan time.Time {
	return nil
}

func coreTestProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main"}
}

func coreTestConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "topic/*"}
	return cfg
}

func coreTestDefaultSeams() runtimeHooks {
	return runtimeHooks{
		stages:           noopTickStages{},
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
}

func coreTestUseSeams(t *testing.T, seams runtimeHooks) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })
}

func coreTestNewService(t *testing.T, db *gorm.DB, project external.Project) *Service {
	t.Helper()
	svc, err := New(Options{
		Project: project,
		Config:  coreTestConfig(),
		DB:      db,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:   &coreTestClock{now: coreTestBaseTime},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), coreTestHang)
		defer cancel()
		_ = svc.Stop(ctx)
		svc.mu.Lock()
		cancelWork := svc.workCancel
		svc.mu.Unlock()
		if cancelWork != nil {
			cancelWork()
		}
	})
	return svc
}

func coreTestSeedTarget(t *testing.T, svc *Service, db *gorm.DB, target string) {
	t.Helper()
	row := targetRow{
		Repo:    svc.repoKey(),
		Target:  target,
		Updated: coreTestBaseTime,
	}
	if err := svc.store.createTarget(db, row); err != nil {
		t.Fatalf("createTarget(%s/%s): %v", row.Repo, target, err)
	}
}

func coreTestEventDraft(at time.Time, target, reason string) EventDraft {
	return EventDraft{
		Type: "target_paused",
		At:   at,
		Payload: TargetPausedPayload{
			Target:        target,
			SchemaVersion: 1,
			Since:         at,
			Reason:        reason,
			RequestedBy:   "core-test",
		},
	}
}

func coreTestServiceState(svc *Service) (started, stopping bool, actors int, tickDone chan struct{}) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return svc.started, svc.stopping, len(svc.actors), svc.tickDone
}

func coreTestStartedActorAndTicker(t *testing.T, svc *Service) (*targetActor, chan struct{}) {
	t.Helper()
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default actor missing after Start")
	}
	svc.mu.Lock()
	tickDone := svc.tickDone
	svc.mu.Unlock()
	if tickDone == nil {
		t.Fatal("tickDone = nil while started")
	}
	return actor, tickDone
}

func coreTestWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(coreTestHang):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func coreTestWaitPending(t *testing.T, a *targetActor, want int) {
	t.Helper()
	deadline := time.Now().Add(coreTestHang)
	for {
		a.mu.Lock()
		pending := a.pending
		change := a.change
		a.mu.Unlock()
		if pending == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for actor pending=%d, have %d", want, pending)
		}
		select {
		case <-change:
		case <-time.After(time.Millisecond):
		}
	}
}

func coreTestWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(coreTestHang)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func coreTestSettledGoroutines(t *testing.T) int {
	t.Helper()
	deadline := time.Now().Add(coreTestHang)
	last := runtime.NumGoroutine()
	stable := 0
	for {
		runtime.Gosched()
		count := runtime.NumGoroutine()
		if count == last {
			stable++
		} else {
			stable = 0
			last = count
		}
		if stable >= 3 {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine count did not settle, last = %d", last)
			return last
		}
		time.Sleep(time.Millisecond)
	}
}

func coreTestWaitGoroutinesAtMost(t *testing.T, max int, what string) {
	t.Helper()
	deadline := time.Now().Add(coreTestHang)
	for {
		if count := runtime.NumGoroutine(); count <= max {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: goroutines = %d, want <= %d", what, runtime.NumGoroutine(), max)
			return
		}
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
}

type coreTestWatcher struct {
	mu     sync.Mutex
	events []Event
	closed bool
}

func newCoreTestWatcher() *coreTestWatcher {
	return &coreTestWatcher{}
}

func (w *coreTestWatcher) enqueue(event Event) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	w.events = append(w.events, event)
	return true
}

func (w *coreTestWatcher) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
}

func (w *coreTestWatcher) snapshotEvents() []Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Event(nil), w.events...)
}

func (w *coreTestWatcher) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

var _ watcher = (*coreTestWatcher)(nil)

// TestCoreConcurrencyStartStopWaitIdleTickNow runs Start, Stop, WaitIdle and
// TickNow concurrently on one service, then checks clean shutdown and restart.
func TestCoreConcurrencyStartStopWaitIdleTickNow(t *testing.T) {
	var bootstraps, runTicks atomic.Int64
	seams := coreTestDefaultSeams()
	seams.bootstrapRuntime = func(*Service, context.Context) {
		bootstraps.Add(1)
	}
	seams.runTick = func(*targetActor, context.Context) error {
		runTicks.Add(1)
		return nil
	}
	coreTestUseSeams(t, seams)

	db := newStoreTestDB(t)
	svc := coreTestNewService(t, db, coreTestProject(7, "acme/concurrency"))
	coreTestSeedTarget(t, svc, db, "main")

	const (
		workers    = 2
		iterations = 8
	)
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iterations*4)
	startGate := make(chan struct{})
	var tickSuccess atomic.Int64
	launch := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			fn()
		}()
	}
	for i := 0; i < workers; i++ {
		launch(func() {
			for j := 0; j < iterations; j++ {
				if err := svc.Start(context.Background()); err != nil {
					errCh <- fmt.Errorf("Start: %w", err)
				}
				runtime.Gosched()
			}
		})
		launch(func() {
			for j := 0; j < iterations; j++ {
				ctx, cancel := context.WithTimeout(context.Background(), coreTestHang)
				err := svc.Stop(ctx)
				cancel()
				if err != nil {
					errCh <- fmt.Errorf("Stop: %w", err)
				}
				runtime.Gosched()
			}
		})
		launch(func() {
			for j := 0; j < iterations; j++ {
				ctx, cancel := context.WithTimeout(context.Background(), coreTestHang)
				err := svc.WaitIdle(ctx)
				cancel()
				if err != nil {
					errCh <- fmt.Errorf("WaitIdle: %w", err)
				}
				runtime.Gosched()
			}
		})
		launch(func() {
			for j := 0; j < iterations; j++ {
				deadline := time.Now().Add(coreTestHang)
				for {
					ctx, cancel := context.WithTimeout(context.Background(), coreTestHang)
					err := svc.TickNow(ctx, "main")
					cancel()
					if err == nil {
						tickSuccess.Add(1)
						break
					}
					if !errors.Is(err, errActorStopped) {
						errCh <- fmt.Errorf("TickNow: %w", err)
						break
					}
					if time.Now().After(deadline) {
						errCh <- errors.New("TickNow kept returning errActorStopped")
						break
					}
					if startErr := svc.Start(context.Background()); startErr != nil {
						errCh <- fmt.Errorf("restart for TickNow: %w", startErr)
						break
					}
					time.Sleep(time.Millisecond)
				}
				runtime.Gosched()
			}
		})
	}
	close(startGate)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent operation: %v", err)
	}
	if got, want := tickSuccess.Load(), int64(workers*iterations); got != want {
		t.Errorf("concurrent TickNow successes = %d, want %d", got, want)
	}
	if bootstraps.Load() == 0 {
		t.Error("bootstrapRuntime seam was never invoked")
	}
	if got := runTicks.Load(); got < int64(workers*iterations) {
		t.Errorf("runTick seam calls = %d, want at least %d", got, workers*iterations)
	}

	stopCtx, cancelStop := context.WithTimeout(context.Background(), coreTestHang)
	err := svc.Stop(stopCtx)
	cancelStop()
	if err != nil {
		t.Fatalf("final Stop() error = %v", err)
	}
	started, stopping, actors, tickDone := coreTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after final Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}

	if err = svc.Start(context.Background()); err != nil {
		t.Fatalf("restart Start() error = %v", err)
	}
	if _, ok := svc.actorByTarget("main"); !ok {
		t.Fatal("actor missing after restart")
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), coreTestHang)
	err = svc.WaitIdle(waitCtx)
	cancelWait()
	if err != nil {
		t.Fatalf("WaitIdle after restart error = %v", err)
	}
	tickCtx, cancelTick := context.WithTimeout(context.Background(), coreTestHang)
	err = svc.TickNow(tickCtx, "main")
	cancelTick()
	if err != nil {
		t.Fatalf("TickNow after restart error = %v", err)
	}
	stopCtx, cancelStop = context.WithTimeout(context.Background(), coreTestHang)
	err = svc.Stop(stopCtx)
	cancelStop()
	if err != nil {
		t.Fatalf("second Stop() error = %v", err)
	}
	started, stopping, actors, tickDone = coreTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after second Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}
}

// TestCoreRaceActorCommitVsServiceStop races an in-flight commit and queued
// commits with Service.Stop and WaitIdle, checking every commit drains once.
func TestCoreRaceActorCommitVsServiceStop(t *testing.T) {
	coreTestUseSeams(t, coreTestDefaultSeams())
	db := newStoreTestDB(t)
	svc := coreTestNewService(t, db, coreTestProject(7, "acme/race"))
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default actor missing after Start")
	}
	watcher := newCoreTestWatcher()
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	gate := make(chan struct{})
	var gateOnce sync.Once
	releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
	t.Cleanup(releaseGate)
	inFlightEntered := make(chan struct{})
	inFlightDone := make(chan error, 1)
	go func() {
		_, err := actor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
			close(inFlightEntered)
			<-gate
			b.Add(coreTestEventDraft(coreTestBaseTime, "main", "in-flight"))
			return nil
		})
		inFlightDone <- err
	}()
	coreTestWaitSignal(t, inFlightEntered, "in-flight commit")

	const queued = 4
	queuedResults := make(chan error, queued)
	for i := 0; i < queued; i++ {
		reason := fmt.Sprintf("queued-%d", i)
		go func() {
			_, err := actor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
				b.Add(coreTestEventDraft(coreTestBaseTime.Add(time.Second), "main", reason))
				return nil
			})
			queuedResults <- err
		}()
	}
	coreTestWaitPending(t, actor, queued+1)

	stopDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), coreTestHang)
		defer cancel()
		stopDone <- svc.Stop(ctx)
	}()
	idleDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), coreTestHang)
		defer cancel()
		idleDone <- svc.WaitIdle(ctx)
	}()
	coreTestWaitFor(t, "service stopping flag", func() bool { return svc.isStopping() })
	select {
	case err := <-idleDone:
		t.Fatalf("WaitIdle returned before in-flight commit drained: %v", err)
	default:
	}
	releaseGate()
	if err := <-inFlightDone; err != nil {
		t.Fatalf("in-flight commit error = %v", err)
	}
	for i := 0; i < queued; i++ {
		select {
		case err := <-queuedResults:
			if err != nil {
				t.Errorf("queued commit error = %v", err)
			}
		case <-time.After(coreTestHang):
			t.Fatalf("queued commit %d did not finish", i)
		}
	}
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
	case <-time.After(coreTestHang):
		t.Fatal("Stop did not return")
	}
	select {
	case err := <-idleDone:
		if err != nil {
			t.Errorf("WaitIdle() error = %v", err)
		}
	case <-time.After(coreTestHang):
		t.Fatal("WaitIdle did not return after Stop")
	}

	repo := svc.repoKey()
	events, err := svc.store.eventsAfter(db, repo, "main", 0, 0, queued+2)
	if err != nil {
		t.Fatalf("eventsAfter: %v", err)
	}
	if len(events) != queued+1 {
		t.Fatalf("stored events = %d, want %d", len(events), queued+1)
	}
	reasons := make(map[string]bool, len(events))
	var maxID int64
	for _, event := range events {
		reasons[event.Reason] = true
		if event.ID > maxID {
			maxID = event.ID
		}
	}
	if !reasons["in-flight"] {
		t.Error("missing in-flight event")
	}
	for i := 0; i < queued; i++ {
		if reason := fmt.Sprintf("queued-%d", i); !reasons[reason] {
			t.Errorf("missing event reason %q", reason)
		}
	}
	row, found, err := svc.store.targetByKey(db, repo, "main")
	if err != nil || !found {
		t.Fatalf("target row: found=%v err=%v", found, err)
	}
	if row.LastCursor != maxID {
		t.Errorf("target last_cursor = %d, want %d", row.LastCursor, maxID)
	}
	if got := len(watcher.snapshotEvents()); got != queued+1 {
		t.Errorf("watcher events = %d, want %d", got, queued+1)
	}
	if !watcher.isClosed() {
		t.Error("watcher was not closed by Stop")
	}
	if cursor, ok := actor.finalCursor(); !ok || cursor > row.LastCursor {
		t.Errorf("finalCursor = (%d, %v), want captured cursor <= %d", cursor, ok, row.LastCursor)
	}
	if _, err := actor.commit(context.Background(), func(*gorm.DB, *eventBatch) error { return nil }); !errors.Is(err, errActorStopped) {
		t.Errorf("commit after Stop error = %v, want errActorStopped", err)
	}
	started, stopping, actors, tickDone := coreTestServiceState(svc)
	if started || stopping || actors != 0 || tickDone != nil {
		t.Errorf("state after Stop = started:%v stopping:%v actors:%d tickDone:%v", started, stopping, actors, tickDone)
	}
}

// TestProjectKeyServicesIsolateStateAndRows verifies that two Services with
// different project IDs keep keys, locks, actors, targets and events isolated.
func TestProjectKeyServicesIsolateStateAndRows(t *testing.T) {
	coreTestUseSeams(t, coreTestDefaultSeams())
	db := newStoreTestDB(t)
	svcA := coreTestNewService(t, db, coreTestProject(7, "acme/first"))
	svcB := coreTestNewService(t, db, coreTestProject(8, "acme/second"))
	if svcA.repoKey() != "project:7" || svcB.repoKey() != "project:8" {
		t.Fatalf("repo keys = %q/%q, want project:7/project:8", svcA.repoKey(), svcB.repoKey())
	}
	var nilSvc *Service
	if nilSvc.repoKey() != "" {
		t.Errorf("nil Service repoKey = %q, want empty", nilSvc.repoKey())
	}

	ctx := context.Background()
	if err := svcA.Start(ctx); err != nil {
		t.Fatalf("Start A error = %v", err)
	}
	if err := svcB.Start(ctx); err != nil {
		t.Fatalf("Start B error = %v", err)
	}
	for _, tc := range []struct {
		svc  *Service
		repo string
	}{
		{svc: svcA, repo: "project:7"},
		{svc: svcB, repo: "project:8"},
	} {
		rows, err := tc.svc.store.listTargets(db, tc.repo)
		if err != nil {
			t.Fatalf("listTargets(%s): %v", tc.repo, err)
		}
		if len(rows) != 1 || rows[0].Repo != tc.repo || rows[0].Target != "main" {
			t.Errorf("rows(%s) = %+v, want one main target", tc.repo, rows)
		}
		if count, err := tc.svc.countTargets(); err != nil || count != 1 {
			t.Errorf("countTargets(%s) = (%d, %v), want 1", tc.repo, count, err)
		}
	}
	var total int64
	if err := db.Table("train_targets").Count(&total).Error; err != nil || total != 2 {
		t.Fatalf("total train_targets = (%d, %v), want 2", total, err)
	}
	extraB := targetRow{
		Repo:    "project:8",
		Target:  "topic/only-b",
		Updated: coreTestBaseTime,
	}
	if err := svcB.store.createTarget(db, extraB); err != nil {
		t.Fatalf("createTarget extra B: %v", err)
	}
	if _, found, err := svcB.store.targetByKey(db, "project:8", extraB.Target); err != nil || !found {
		t.Fatalf("extra B target = (found:%v, err:%v), want present", found, err)
	}
	if _, perr := svcA.actorFor(ctx, extraB.Target, targetExistingOnly); perr == nil {
		t.Error("service A resolved a target row that belongs to project B")
	}

	actorA, okA := svcA.actorByTarget("main")
	actorB, okB := svcB.actorByTarget("main")
	if !okA || !okB {
		t.Fatalf("actors present = A:%v B:%v, want both", okA, okB)
	}
	if actorA == actorB || actorA.repo != "project:7" || actorB.repo != "project:8" {
		t.Fatalf("actors = A:%+v B:%+v, want distinct project-scoped actors", actorA, actorB)
	}
	if svcA.workLock("main") == svcB.workLock("main") {
		t.Error("services share the same work lock for target main")
	}
	unlockA, ok := actorA.tryLockWork()
	if !ok {
		t.Fatal("actor A tryLockWork = false, want true")
	}
	if svcB.workLock("main").held() {
		t.Error("locking target main on A held B's work lock")
	}
	unlockB, ok := actorB.tryLockWork()
	if !ok {
		unlockA()
		t.Fatal("actor B tryLockWork = false, want true while A holds its own lock")
	}
	unlockB()
	unlockA()

	unlockRegA, err := svcA.lockTargetRegistration(ctx, "topic/shared")
	if err != nil {
		t.Fatalf("lockTargetRegistration A: %v", err)
	}
	regCtx, cancelReg := context.WithTimeout(ctx, time.Second)
	unlockRegB, err := svcB.lockTargetRegistration(regCtx, "topic/shared")
	cancelReg()
	if err != nil {
		unlockRegA()
		t.Fatalf("lockTargetRegistration B blocked by A: %v", err)
	}
	unlockRegB()
	unlockRegA()

	watcherA := newCoreTestWatcher()
	watcherB := newCoreTestWatcher()
	if _, ok := actorA.subscribeWatch(ctx, watcherA); !ok {
		t.Fatal("subscribeWatch A returned false")
	}
	if _, ok := actorB.subscribeWatch(ctx, watcherB); !ok {
		t.Fatal("subscribeWatch B returned false")
	}
	const perProject = 3
	var wg sync.WaitGroup
	commitErrs := make(chan error, 2)
	commitProject := func(actor *targetActor, prefix string) {
		defer wg.Done()
		for i := 0; i < perProject; i++ {
			reason := fmt.Sprintf("%s-%d", prefix, i)
			if _, commitErr := actor.commit(ctx, func(_ *gorm.DB, b *eventBatch) error {
				b.Add(coreTestEventDraft(coreTestBaseTime, "main", reason))
				return nil
			}); commitErr != nil {
				commitErrs <- fmt.Errorf("%s commit %d: %w", prefix, i, commitErr)
				return
			}
		}
	}
	wg.Add(2)
	go commitProject(actorA, "a")
	go commitProject(actorB, "b")
	wg.Wait()
	close(commitErrs)
	for commitErr := range commitErrs {
		t.Fatalf("concurrent project commits: %v", commitErr)
	}

	eventsA, err := svcA.store.eventsAfter(db, "project:7", "main", 0, 0, 10)
	if err != nil {
		t.Fatalf("eventsAfter A: %v", err)
	}
	eventsB, err := svcB.store.eventsAfter(db, "project:8", "main", 0, 0, 10)
	if err != nil {
		t.Fatalf("eventsAfter B: %v", err)
	}
	if len(eventsA) != perProject || len(eventsB) != perProject {
		t.Fatalf("project events = A:%d B:%d, want %d each", len(eventsA), len(eventsB), perProject)
	}
	for _, event := range eventsA {
		if !strings.HasPrefix(event.Reason, "a-") {
			t.Errorf("project A event reason = %q, want a- prefix", event.Reason)
		}
	}
	for _, event := range eventsB {
		if !strings.HasPrefix(event.Reason, "b-") {
			t.Errorf("project B event reason = %q, want b- prefix", event.Reason)
		}
	}
	if got := watcherA.snapshotEvents(); len(got) != perProject {
		t.Errorf("watcher A events = %d, want %d", len(got), perProject)
	}
	if got := watcherB.snapshotEvents(); len(got) != perProject {
		t.Errorf("watcher B events = %d, want %d", len(got), perProject)
	}
	maxIDA := eventsA[0].ID
	for _, event := range eventsA[1:] {
		if event.ID > maxIDA {
			maxIDA = event.ID
		}
	}
	maxIDB := eventsB[0].ID
	for _, event := range eventsB[1:] {
		if event.ID > maxIDB {
			maxIDB = event.ID
		}
	}
	rowA, found, err := svcA.store.targetByKey(db, "project:7", "main")
	if err != nil || !found || rowA.LastCursor != maxIDA {
		t.Errorf("target A row = (%+v, %v, %v), want cursor %d", rowA, found, err, maxIDA)
	}
	rowB, found, err := svcB.store.targetByKey(db, "project:8", "main")
	if err != nil || !found || rowB.LastCursor != maxIDB {
		t.Errorf("target B row = (%+v, %v, %v), want cursor %d", rowB, found, err, maxIDB)
	}

	stopA, cancelA := context.WithTimeout(ctx, coreTestHang)
	err = svcA.Stop(stopA)
	cancelA()
	if err != nil {
		t.Fatalf("Stop A error = %v", err)
	}
	startedA, stoppingA, actorsA, tickDoneA := coreTestServiceState(svcA)
	if startedA || stoppingA || actorsA != 0 || tickDoneA != nil {
		t.Errorf("service A state after Stop = started:%v stopping:%v actors:%d tickDone:%v", startedA, stoppingA, actorsA, tickDoneA)
	}
	select {
	case <-actorA.done:
	default:
		t.Error("actor A goroutine still running after Stop")
	}
	if !watcherA.isClosed() {
		t.Error("watcher A not closed by Stop A")
	}
	startedB, stoppingB, actorsB, _ := coreTestServiceState(svcB)
	if !startedB || stoppingB || actorsB != 1 {
		t.Errorf("service B state after Stop A = started:%v stopping:%v actors:%d", startedB, stoppingB, actorsB)
	}
	if actorB.isStopping() {
		t.Error("service B actor stopping after Stop A")
	}
	if watcherB.isClosed() {
		t.Error("watcher B closed by Stop A")
	}
	if _, commitErr := actorB.commit(ctx, func(_ *gorm.DB, b *eventBatch) error {
		b.Add(coreTestEventDraft(coreTestBaseTime.Add(time.Second), "main", "b-after-a-stop"))
		return nil
	}); commitErr != nil {
		t.Fatalf("commit B after Stop A error = %v", commitErr)
	}
	eventsA, err = svcA.store.eventsAfter(db, "project:7", "main", 0, 0, 10)
	if err != nil || len(eventsA) != perProject {
		t.Errorf("project A events after Stop A = (%d, %v), want %d", len(eventsA), err, perProject)
	}
	eventsB, err = svcB.store.eventsAfter(db, "project:8", "main", 0, 0, 10)
	if err != nil || len(eventsB) != perProject+1 {
		t.Fatalf("project B events after commit = (%d, %v), want %d", len(eventsB), err, perProject+1)
	}
	if eventsB[len(eventsB)-1].Reason != "b-after-a-stop" {
		t.Errorf("last B event reason = %q, want b-after-a-stop", eventsB[len(eventsB)-1].Reason)
	}
	if got := watcherB.snapshotEvents(); len(got) != perProject+1 {
		t.Errorf("watcher B events = %d, want %d", len(got), perProject+1)
	}

	stopB, cancelB := context.WithTimeout(ctx, coreTestHang)
	err = svcB.Stop(stopB)
	cancelB()
	if err != nil {
		t.Fatalf("Stop B error = %v", err)
	}
	if !watcherB.isClosed() {
		t.Error("watcher B not closed by Stop B")
	}
}

// TestCoreConcurrencyStopLetsGoroutinesExit checks that repeated start/stop
// cycles close actor, watcher and ticker goroutines and leak none.
func TestCoreConcurrencyStopLetsGoroutinesExit(t *testing.T) {
	coreTestUseSeams(t, coreTestDefaultSeams())
	db := newStoreTestDB(t)

	warm := coreTestNewService(t, db, coreTestProject(7, "acme/leak"))
	if err := warm.Start(context.Background()); err != nil {
		t.Fatalf("warm Start() error = %v", err)
	}
	warmActor, warmTickDone := coreTestStartedActorAndTicker(t, warm)
	stopWarm, cancelWarm := context.WithTimeout(context.Background(), coreTestHang)
	err := warm.Stop(stopWarm)
	cancelWarm()
	if err != nil {
		t.Fatalf("warm Stop() error = %v", err)
	}
	coreTestWaitSignal(t, warmActor.done, "warm actor exit")
	coreTestWaitSignal(t, warmTickDone, "warm ticker exit")
	baseline := coreTestSettledGoroutines(t)

	for cycle := 0; cycle < 3; cycle++ {
		svc := coreTestNewService(t, db, coreTestProject(7, "acme/leak"))
		if err := svc.Start(context.Background()); err != nil {
			t.Fatalf("cycle %d Start() error = %v", cycle, err)
		}
		actor, tickDone := coreTestStartedActorAndTicker(t, svc)
		select {
		case <-actor.done:
			t.Fatalf("cycle %d actor exited while running", cycle)
		default:
		}
		select {
		case <-tickDone:
			t.Fatalf("cycle %d ticker exited while running", cycle)
		default:
		}
		idleCtx, cancelIdle := context.WithTimeout(context.Background(), coreTestHang)
		err := svc.WaitIdle(idleCtx)
		cancelIdle()
		if err != nil {
			t.Fatalf("cycle %d WaitIdle() error = %v", cycle, err)
		}
		watcher := newCoreTestWatcher()
		if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
			t.Fatalf("cycle %d subscribeWatch returned false", cycle)
		}
		stopCtx, cancelStop := context.WithTimeout(context.Background(), coreTestHang)
		err = svc.Stop(stopCtx)
		cancelStop()
		if err != nil {
			t.Fatalf("cycle %d Stop() error = %v", cycle, err)
		}
		if !watcher.isClosed() {
			t.Errorf("cycle %d watcher was not closed by Stop", cycle)
		}
		coreTestWaitSignal(t, actor.done, fmt.Sprintf("cycle %d actor exit", cycle))
		coreTestWaitSignal(t, tickDone, fmt.Sprintf("cycle %d ticker exit", cycle))
		started, stopping, actors, remainingTick := coreTestServiceState(svc)
		if started || stopping || actors != 0 || remainingTick != nil {
			t.Errorf("cycle %d state after Stop = started:%v stopping:%v actors:%d tickDone:%v", cycle, started, stopping, actors, remainingTick)
		}
		coreTestWaitGoroutinesAtMost(t, baseline, fmt.Sprintf("cycle %d after Stop", cycle))
	}
}
