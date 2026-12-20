package train

import (
	"context"
	"net/http"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/problem"
)

type referenceSkeletonHookGitHub struct {
	github.Client
	mu       sync.Mutex
	branches map[string]string
	hook     func(context.Context, string) (string, error, bool)
}

func newReferenceSkeletonHookGitHub(branches map[string]string) *referenceSkeletonHookGitHub {
	copied := make(map[string]string, len(branches))
	for branch, head := range branches {
		copied[branch] = head
	}
	return &referenceSkeletonHookGitHub{branches: copied}
}

func (g *referenceSkeletonHookGitHub) setBranchHook(hook func(context.Context, string) (string, error, bool)) {
	g.mu.Lock()
	g.hook = hook
	g.mu.Unlock()
}

func (g *referenceSkeletonHookGitHub) BranchHead(ctx context.Context, branch string) (string, error) {
	g.mu.Lock()
	hook := g.hook
	head, found := g.branches[branch]
	g.mu.Unlock()
	if hook != nil {
		if hookedHead, err, handled := hook(ctx, branch); handled {
			return hookedHead, err
		}
	}
	if found {
		return head, nil
	}
	return "", &github.Error{Kind: github.NotFound, Message: "branch not found"}
}

type referenceSkeletonWaitingExtension struct {
	mu          sync.Mutex
	calls       int
	busy        bool
	firstCalled chan struct{}
	firstOnce   sync.Once
	busyEntered chan struct{}
	busyOnce    sync.Once
	release     chan struct{}
	releaseOnce sync.Once
}

func newReferenceSkeletonWaitingExtension() *referenceSkeletonWaitingExtension {
	return &referenceSkeletonWaitingExtension{
		firstCalled: make(chan struct{}),
		busyEntered: make(chan struct{}),
		release:     make(chan struct{}),
	}
}

func (*referenceSkeletonWaitingExtension) Start(context.Context) error { return nil }
func (*referenceSkeletonWaitingExtension) Stop(context.Context) error  { return nil }

func (w *referenceSkeletonWaitingExtension) setBusy(busy bool) {
	w.mu.Lock()
	w.busy = busy
	w.mu.Unlock()
}

func (w *referenceSkeletonWaitingExtension) releaseWork() {
	w.releaseOnce.Do(func() { close(w.release) })
}

func (w *referenceSkeletonWaitingExtension) WaitIdle(ctx context.Context) error {
	w.mu.Lock()
	w.calls++
	call := w.calls
	busy := w.busy
	w.mu.Unlock()
	if call == 1 {
		w.firstOnce.Do(func() { close(w.firstCalled) })
		return nil
	}
	if busy {
		w.busyOnce.Do(func() { close(w.busyEntered) })
		select {
		case <-w.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// TestReferenceSkeletonActorRunSerialization ports the actor request
// serialization behavior from reference actor_test.go: queued run requests run
// one at a time in submission order, and concurrent callers never overlap.
func TestReferenceSkeletonActorRunSerialization(t *testing.T) {
	_, actor := actorTestBareActor(t)
	ctx := context.Background()

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- actor.run(ctx, func() error {
			close(started)
			<-release
			return nil
		})
	}()
	actorTestWaitSignal(t, started, "first actor run task")

	secondStarted := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- actor.run(ctx, func() error {
			close(secondStarted)
			return nil
		})
	}()
	actorTestWaitPending(t, actor, 2)
	select {
	case <-secondStarted:
		unblock()
		t.Fatal("second run task started while the first task was still running")
	default:
	}
	unblock()
	if err := <-firstDone; err != nil {
		t.Fatalf("first task error = %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second task error = %v", err)
	}
	select {
	case <-secondStarted:
	default:
		t.Fatal("second task did not run after the first task completed")
	}

	var active int32
	var maxActive int32
	var count int32
	const workers = 48
	var wg sync.WaitGroup
	begin := make(chan struct{})
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			err := actor.run(ctx, func() error {
				current := atomic.AddInt32(&active, 1)
				for {
					previous := atomic.LoadInt32(&maxActive)
					if current <= previous || atomic.CompareAndSwapInt32(&maxActive, previous, current) {
						break
					}
				}
				runtime.Gosched()
				atomic.AddInt32(&count, 1)
				atomic.AddInt32(&active, -1)
				return nil
			})
			if err != nil {
				errs <- err
			}
		}()
	}
	close(begin)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent actor run error = %v", err)
	}
	if maxActive > 1 {
		t.Errorf("max concurrent actor run tasks = %d, want 1", maxActive)
	}
	if count != workers {
		t.Errorf("completed actor run tasks = %d, want %d", count, workers)
	}
}

// TestReferenceSkeletonVoidMissingTarget ports the missing-target rollback case
// from reference queue_test.go: voiding for a target row that does not exist
// fails without changing the segment, target, actions or events.
func TestReferenceSkeletonVoidMissingTarget(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	target := voidPrimitiveSeedTarget(t, db, st, storeTestRepoA, "main", "head-0")
	seg := voidPrimitiveInsertSegment(t, db, st, voidPrimitiveSegment(storeTestRepoA, "main", "train/main/1", "head-1", "accepted"))
	req := voidRequest{
		Target:        targetRow{Repo: storeTestRepoA, Target: "missing"},
		FromID:        seg.ID,
		VoidedAt:      storeTestBaseTime.Add(7 * time.Minute),
		TargetReason:  "cancelled",
		NextReason:    "superseded",
		By:            "engineer/session-b",
		FinalNextBase: "unused",
	}
	if _, _, _, err := voidPrimitiveVoid(t, db, st, storeTestRepoA, req); err == nil {
		t.Fatal("voidSegmentsTx for a missing target succeeded, want an error")
	}
	gotTarget, ok, err := st.targetByKey(db, storeTestRepoA, "main")
	if err != nil || !ok {
		t.Fatalf("targetByKey: ok=%v err=%v", ok, err)
	}
	if gotTarget.NextBase != target.TargetHead || gotTarget.LastCursor != 0 {
		t.Errorf("target after missing-target failure next_base/cursor = %q/%d, want %q/0", gotTarget.NextBase, gotTarget.LastCursor, target.TargetHead)
	}
	gotSeg, ok, err := st.segmentByID(db, storeTestRepoA, seg.ID)
	if err != nil || !ok {
		t.Fatalf("segmentByID: ok=%v err=%v", ok, err)
	}
	if gotSeg.State != "accepted" || gotSeg.Ended != nil || gotSeg.Why != "" {
		t.Errorf("segment changed by missing-target failure: %+v", gotSeg)
	}
	if got := voidPrimitiveCount(t, db, "train_actions", ""); got != 0 {
		t.Errorf("actions after missing-target failure = %d, want 0", got)
	}
	if got := voidPrimitiveCount(t, db, "train_events", ""); got != 0 {
		t.Errorf("events after missing-target failure = %d, want 0", got)
	}
}

// TestReferenceSkeletonBackgroundExtensionStopOrder ports the extension
// lifecycle ordering from reference actor_test.go: extensions start and stop in
// order, and extensions stop before actors are shut down or watchers closed.
func TestReferenceSkeletonBackgroundExtensionStopOrder(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	log := &engineTestLog{}
	var stopChecked atomic.Bool
	extA := &engineTestBackground{name: "a", log: log}
	extA.stopFn = func(context.Context) error {
		actor, ok := svc.actorByTarget("main")
		if !ok || actor == nil {
			t.Error("actor removed before extensions stopped")
			return nil
		}
		actor.mu.Lock()
		watchers := len(actor.watchers)
		actor.mu.Unlock()
		if watchers != 1 {
			t.Errorf("watchers during extension Stop = %d, want 1", watchers)
		}
		stopChecked.Store(true)
		return nil
	}
	extB := &engineTestBackground{name: "b", log: log}
	svc.extensions = []backgroundService{extA, extB}
	engineTestStart(t, svc)
	if got := log.snapshot(); !reflect.DeepEqual(got, []string{"start:a", "start:b"}) {
		t.Errorf("Start order = %v, want [start:a start:b]", got)
	}
	actor, ok := svc.actorByTarget("main")
	if !ok || actor == nil {
		t.Fatal("default actor missing after Start")
	}
	watcher := newEngineTestWatcher()
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	stopCtx, cancelStop := context.WithTimeout(context.Background(), engineTestHang)
	defer cancelStop()
	if err := svc.Stop(stopCtx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if got := log.snapshot(); !reflect.DeepEqual(got, []string{"start:a", "start:b", "stop:a", "stop:b"}) {
		t.Errorf("lifecycle order = %v, want extension starts then stops in order", got)
	}
	if !stopChecked.Load() {
		t.Error("extension Stop callback did not run before actor shutdown")
	}
	if !watcher.isClosed() {
		t.Error("watcher was not closed by Stop")
	}
	if _, ok := svc.actorByTarget("main"); ok {
		t.Error("actor remained registered after Stop")
	}
}

// TestReferenceSkeletonWaitIdleExtensionWorkFromActor ports the WaitIdle
// re-check behavior from reference actor_test.go: when actor activity makes a
// background extension busy after WaitIdle's first poll, WaitIdle polls again
// and waits for that extension work to finish.
func TestReferenceSkeletonWaitIdleExtensionWorkFromActor(t *testing.T) {
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, newEngineTestGitHub(map[string]string{"main": "head-main"}))
	engineTestStart(t, svc)
	ctx := context.Background()
	actor, ok := svc.actorByTarget("main")
	if !ok || actor == nil {
		t.Fatal("default actor missing after Start")
	}
	ext := newReferenceSkeletonWaitingExtension()
	svc.mu.Lock()
	svc.extensions = []backgroundService{ext}
	svc.mu.Unlock()
	t.Cleanup(ext.releaseWork)

	blockerStarted := make(chan struct{})
	blockerRelease := make(chan struct{})
	var blockerOnce sync.Once
	releaseBlocker := func() { blockerOnce.Do(func() { close(blockerRelease) }) }
	t.Cleanup(releaseBlocker)
	blockerDone := make(chan error, 1)
	go func() {
		blockerDone <- actor.run(ctx, func() error {
			close(blockerStarted)
			<-blockerRelease
			return nil
		})
	}()
	actorTestWaitSignal(t, blockerStarted, "actor blocker")

	busySet := make(chan struct{})
	activityDone := make(chan error, 1)
	go func() {
		activityDone <- actor.run(ctx, func() error {
			ext.setBusy(true)
			close(busySet)
			return nil
		})
	}()
	actorTestWaitPending(t, actor, 2)

	waitCtx, cancelWait := context.WithTimeout(context.Background(), engineTestHang)
	defer cancelWait()
	idleDone := make(chan error, 1)
	go func() { idleDone <- svc.WaitIdle(waitCtx) }()
	select {
	case <-ext.firstCalled:
	case <-time.After(engineTestHang):
		t.Fatal("WaitIdle did not call extension WaitIdle")
	}
	releaseBlocker()
	select {
	case <-busySet:
	case <-time.After(engineTestHang):
		t.Fatal("actor activity task did not run")
	}
	select {
	case err := <-idleDone:
		t.Fatalf("WaitIdle returned while extension work was pending: %v", err)
	case <-ext.busyEntered:
	}
	select {
	case err := <-idleDone:
		t.Fatalf("WaitIdle returned before extension work finished: %v", err)
	default:
	}
	ext.releaseWork()
	select {
	case err := <-idleDone:
		if err != nil {
			t.Errorf("WaitIdle after extension released error = %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("WaitIdle did not return after extension released")
	}
	select {
	case err := <-blockerDone:
		if err != nil {
			t.Errorf("actor blocker error = %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("actor blocker did not finish")
	}
	select {
	case err := <-activityDone:
		if err != nil {
			t.Errorf("actor activity error = %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("actor activity did not finish")
	}
}

// TestReferenceSkeletonRegistrationLockContextDeadline ports the registration
// lock deadline case from reference lock_test.go: a waiter whose context ends
// receives a base 500 problem, releases its lock reference, and leaves the
// registration lock usable and clean after the holder finishes.
func TestReferenceSkeletonRegistrationLockContextDeadline(t *testing.T) {
	type actorResult struct {
		actor *targetActor
		perr  *problem.Error
	}
	db := newStoreTestDB(t)
	gh := newReferenceSkeletonHookGitHub(map[string]string{"main": "head-0", "integ/slow": "head-slow"})
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var hookOnce sync.Once
	gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch != "integ/slow" {
			return "", nil, false
		}
		hookOnce.Do(func() {
			close(entered)
			<-release
		})
		return "head-slow", nil, true
	})
	svc := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), db, nil, gh, newEngineTestClock(), engineTestDefaultSeams())
	engineTestStart(t, svc)

	firstCh := make(chan actorResult, 1)
	go func() {
		actor, perr := svc.actorFor(context.Background(), "integ/slow", targetAutoRegister)
		firstCh <- actorResult{actor: actor, perr: perr}
	}()
	select {
	case <-entered:
	case <-time.After(engineTestHang):
		unblock()
		t.Fatal("first registration did not reach BranchHead")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	secondCh := make(chan *problem.Error, 1)
	go func() {
		_, perr := svc.actorFor(ctx, "integ/slow", targetAutoRegister)
		secondCh <- perr
	}()
	engineTestWaitFor(t, "second registration waiting on the registration lock", func() bool {
		svc.regMu.Lock()
		defer svc.regMu.Unlock()
		entry := svc.regLocks["integ/slow"]
		return entry != nil && entry.refs == 2
	})
	select {
	case second := <-secondCh:
		unblock()
		t.Fatalf("second registration returned before context cancellation: %+v", second)
	default:
	}
	cancel()

	var second *problem.Error
	returned := false
	select {
	case second = <-secondCh:
		returned = true
	case <-time.After(engineTestHang):
		t.Error("second registration did not return within timeout while waiting for the registration lock")
	}
	if returned {
		if second == nil {
			t.Error("second registration succeeded, want a context error while the lock is held")
		} else {
			engineTestRequireProblem(t, second, http.StatusInternalServerError, "")
		}
		svc.regMu.Lock()
		lockCount := len(svc.regLocks)
		refs := 0
		if entry := svc.regLocks["integ/slow"]; entry != nil {
			refs = entry.refs
		}
		svc.regMu.Unlock()
		if lockCount != 1 || refs != 1 {
			t.Errorf("registration locks after abandoned wait = entries %d, refs %d; want 1, 1", lockCount, refs)
		}
	}

	unblock()
	select {
	case first := <-firstCh:
		if first.perr != nil {
			t.Errorf("first registration error = %v, want nil", first.perr)
		}
		if first.actor == nil {
			t.Error("first registration returned a nil actor")
		}
	case <-time.After(engineTestHang):
		t.Fatal("first registration did not finish after release")
	}
	if !returned {
		select {
		case second = <-secondCh:
			if second == nil {
				t.Error("second registration succeeded after release, want context error before acquiring")
			} else {
				engineTestRequireProblem(t, second, http.StatusInternalServerError, "")
			}
		case <-time.After(engineTestHang):
			t.Error("second registration did not finish after release")
		}
	}

	thirdCtx, thirdCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer thirdCancel()
	actor, perr := svc.actorFor(thirdCtx, "integ/slow", targetAutoRegister)
	if perr != nil || actor == nil {
		t.Fatalf("registration after release = actor %v err %v, want success", actor, perr)
	}
	svc.regMu.Lock()
	remaining := len(svc.regLocks)
	svc.regMu.Unlock()
	if remaining != 0 {
		t.Errorf("registration lock entries remaining = %d, want 0", remaining)
	}
}
