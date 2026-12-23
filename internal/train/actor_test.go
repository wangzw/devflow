package train

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

const actorTestHangTimeout = 5 * time.Second

type actorTestCtxKey struct{}

func actorTestValidConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	return cfg
}

func actorTestProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main"}
}

func actorTestNewService(t *testing.T, db *gorm.DB, project external.Project) *Service {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	svc, err := New(Options{
		Project: project,
		Config:  actorTestValidConfig(),
		DB:      db,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(svc.workCancel)
	return svc
}

func actorTestSeedTarget(t *testing.T, svc *Service, db *gorm.DB, target string, observed, invalid *time.Time) targetRow {
	t.Helper()
	row := targetRow{
		Repo:           svc.repoKey(),
		Target:         target,
		TargetHead:     "1111111111111111111111111111111111111111",
		NextBase:       "1111111111111111111111111111111111111111",
		LastLandedHead: "1111111111111111111111111111111111111111",
		ObservedAt:     observed,
		InvalidAt:      invalid,
		Updated:        storeTestBaseTime,
	}
	if err := svc.store.createTarget(db, row); err != nil {
		t.Fatalf("createTarget(%s/%s): %v", row.Repo, target, err)
	}
	return row
}

func actorTestStartActor(t *testing.T, svc *Service, target string) *targetActor {
	t.Helper()
	a := newTargetActor(svc, target)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), actorTestHangTimeout)
		defer cancel()
		_ = a.stop(ctx)
	})
	return a
}

func actorTestNewEnv(t *testing.T) (*Service, *gorm.DB, *targetActor) {
	t.Helper()
	db := newStoreTestDB(t)
	svc := actorTestNewService(t, db, actorTestProject(7, "acme/app"))
	observed := storeTestBaseTime
	actorTestSeedTarget(t, svc, db, "main", &observed, nil)
	actor := actorTestStartActor(t, svc, "main")
	return svc, db, actor
}

func actorTestBareActor(t *testing.T) (*Service, *targetActor) {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	svc, err := New(Options{
		Project: actorTestProject(7, "acme/app"),
		Config:  actorTestValidConfig(),
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(svc.workCancel)
	return svc, actorTestStartActor(t, svc, "main")
}

func actorTestPausedDraft(at time.Time, reason string) EventDraft {
	return EventDraft{
		Type: "target_paused",
		At:   at,
		Payload: TargetPausedPayload{
			Target:        "main",
			SchemaVersion: 1,
			Since:         at,
			Reason:        reason,
			RequestedBy:   "tester",
		},
	}
}

func actorTestWaitPending(t *testing.T, a *targetActor, want int) {
	t.Helper()
	timeout := time.After(actorTestHangTimeout)
	for {
		a.mu.Lock()
		pending := a.pending
		change := a.change
		a.mu.Unlock()
		if pending == want {
			return
		}
		select {
		case <-change:
		case <-timeout:
			t.Fatalf("timed out waiting for actor pending=%d, have %d", want, pending)
		}
	}
}

func actorTestWaitStopping(t *testing.T, a *targetActor) {
	t.Helper()
	timeout := time.After(actorTestHangTimeout)
	for {
		a.mu.Lock()
		stopping := a.stopping || a.stopped
		change := a.change
		a.mu.Unlock()
		if stopping {
			return
		}
		select {
		case <-change:
		case <-timeout:
			t.Fatal("timed out waiting for actor to start stopping")
		}
	}
}

func actorTestWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(actorTestHangTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

type actorTestWatcher struct {
	mu         sync.Mutex
	max        int
	events     []Event
	closed     bool
	closedCh   chan struct{}
	closeCalls int
}

func newActorTestWatcher(max int) *actorTestWatcher {
	if max <= 0 {
		max = 64
	}
	return &actorTestWatcher{max: max, closedCh: make(chan struct{})}
}

func (w *actorTestWatcher) enqueue(event Event) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || len(w.events) >= w.max {
		return false
	}
	w.events = append(w.events, event)
	return true
}

func (w *actorTestWatcher) markClosedLocked() {
	if w.closed {
		return
	}
	w.closed = true
	close(w.closedCh)
}

func (w *actorTestWatcher) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closeCalls++
	w.markClosedLocked()
}

func (w *actorTestWatcher) markClosed() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.markClosedLocked()
}

func (w *actorTestWatcher) snapshot() []Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Event(nil), w.events...)
}

func (w *actorTestWatcher) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

func (w *actorTestWatcher) closeCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closeCalls
}

type actorTestGracefulWatcher struct {
	*actorTestWatcher
	gracefulCalls atomic.Int32
}

func (w *actorTestGracefulWatcher) closeGraceful() {
	w.gracefulCalls.Add(1)
	w.markClosed()
}

// TestActorCommitDeliversEventsAndWakesWaiters checks commit event append,
// cursor update, watcher delivery and event signal wakeups.
func TestActorCommitDeliversEventsAndWakesWaiters(t *testing.T) {
	svc, db, actor := actorTestNewEnv(t)
	ctx := context.Background()

	watcher := newActorTestWatcher(10)
	sub, ok := actor.subscribeWatch(ctx, watcher)
	if !ok {
		t.Fatal("subscribeWatch returned false")
	}
	if sub.Target != "main" || sub.Cursor != 0 || !sub.ObservedAt.Equal(storeTestBaseTime) {
		t.Errorf("subscription = %+v, want target main cursor 0 observed %v", sub, storeTestBaseTime)
	}
	watcher2 := newActorTestWatcher(10)
	if _, ok := actor.subscribeWatch(ctx, watcher2); !ok {
		t.Fatal("second subscribeWatch returned false")
	}

	signal := actor.eventSignal()
	firstAt := storeTestBaseTime.Add(time.Second)
	postCalled := false
	result, err := actor.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(firstAt, "maintenance"))
		return nil
	}, func(hookCtx context.Context, got commitResult) error {
		postCalled = true
		if hookCtx == nil {
			t.Error("post hook context is nil")
		}
		if len(got.Events) != 1 || got.Cursor == 0 {
			t.Errorf("post hook result = %+v, want one event", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("commitWithHooks: %v", err)
	}
	if !postCalled {
		t.Error("post hook was not called")
	}
	if result.HookErr != nil {
		t.Errorf("HookErr = %v, want nil", result.HookErr)
	}
	if len(result.Events) != 1 || result.Cursor == 0 || result.Events[0].ID != result.Cursor {
		t.Fatalf("commit result = %+v, want one event at cursor", result)
	}
	event := result.Events[0]
	if event.Type != "target_paused" || event.Target != "main" || event.SchemaVersion != 1 || event.Reason != "maintenance" {
		t.Errorf("committed event = %+v", event)
	}
	actorTestWaitSignal(t, signal, "event waiter wake on commit")
	for i, w := range []*actorTestWatcher{watcher, watcher2} {
		events := w.snapshot()
		if len(events) != 1 || events[0].ID != event.ID || events[0].Type != "target_paused" {
			t.Errorf("watcher %d events = %+v, want delivered event", i, events)
		}
		if w.isClosed() {
			t.Errorf("watcher %d unexpectedly closed", i)
		}
	}
	row, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target row: found=%v err=%v", found, err)
	}
	if row.LastCursor != result.Cursor {
		t.Errorf("target last_cursor = %d, want %d", row.LastCursor, result.Cursor)
	}

	emptySignal := actor.eventSignal()
	emptyResult, err := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		return nil
	})
	if err != nil {
		t.Fatalf("empty commit: %v", err)
	}
	if len(emptyResult.Events) != 0 || emptyResult.Cursor != result.Cursor {
		t.Errorf("empty commit result = %+v, want no events at cursor %d", emptyResult, result.Cursor)
	}
	actorTestWaitSignal(t, emptySignal, "event waiter wake on empty commit")
}

// TestActorCommitRollbackSkipsDelivery checks that a failed commit rolls back
// target mutations and delivers no events or wakeups.
func TestActorCommitRollbackSkipsDelivery(t *testing.T) {
	svc, db, actor := actorTestNewEnv(t)
	ctx := context.Background()

	watcher := newActorTestWatcher(10)
	if _, ok := actor.subscribeWatch(ctx, watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}
	signal := actor.eventSignal()
	before, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target before commit: found=%v err=%v", found, err)
	}

	boom := errors.New("boom")
	postCalled := false
	_, err = actor.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
		row, ok, txErr := svc.store.targetByKey(tx, svc.repoKey(), "main")
		if txErr != nil || !ok {
			return errors.New("missing target in transaction")
		}
		row.NextBase = "mutated"
		if updateErr := svc.store.updateTarget(tx, row); updateErr != nil {
			return updateErr
		}
		b.Add(actorTestPausedDraft(storeTestBaseTime, "rollback"))
		return boom
	}, func(context.Context, commitResult) error {
		postCalled = true
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("commit error = %v, want %v", err, boom)
	}
	if postCalled {
		t.Error("post hook called for a rolled back commit")
	}
	after, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target after rollback: found=%v err=%v", found, err)
	}
	if after.NextBase != before.NextBase || after.LastCursor != before.LastCursor {
		t.Errorf("target changed after rollback: before=%+v after=%+v", before, after)
	}
	if events := watcher.snapshot(); len(events) != 0 {
		t.Errorf("watcher received %d events on rollback", len(events))
	}
	select {
	case <-signal:
		t.Fatal("event waiter was woken by failed commit")
	default:
	}
	events, err := svc.store.eventsAfter(db, svc.repoKey(), "main", 0, 0, 10)
	if err != nil {
		t.Fatalf("eventsAfter: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("stored %d events on rollback, want 0", len(events))
	}
}

// TestActorCommitSerializedWithPostHooks checks that concurrent commits run one
// at a time, receive unique cursors, run post hooks and support reentrancy.
func TestActorCommitSerializedWithPostHooks(t *testing.T) {
	svc, db, actor := actorTestNewEnv(t)
	ctx := context.Background()

	const workers = 16
	var active int32
	var maxActive int32
	var postCalls int32
	var hookErrors int32
	hookErr := errors.New("post hook failure")
	type commitOutcome struct {
		result commitResult
		err    error
	}
	results := make(chan commitOutcome, workers)
	begin := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-begin
			at := storeTestBaseTime.Add(time.Duration(i) * time.Second)
			result, err := actor.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
				current := atomic.AddInt32(&active, 1)
				for {
					previous := atomic.LoadInt32(&maxActive)
					if current <= previous || atomic.CompareAndSwapInt32(&maxActive, previous, current) {
						break
					}
				}
				b.Add(actorTestPausedDraft(at, "serialized"))
				atomic.AddInt32(&active, -1)
				return nil
			}, func(context.Context, commitResult) error {
				if atomic.AddInt32(&postCalls, 1) == 1 {
					atomic.AddInt32(&hookErrors, 1)
					return hookErr
				}
				return nil
			})
			results <- commitOutcome{result: result, err: err}
		}(i)
	}
	close(begin)
	wg.Wait()
	close(results)

	if maxActive != 1 {
		t.Errorf("max concurrent commit functions = %d, want 1", maxActive)
	}
	seenIDs := make(map[int64]bool, workers)
	var maxCursor int64
	var returnedHookErrors int
	for outcome := range results {
		if outcome.err != nil {
			t.Errorf("commit error = %v", outcome.err)
			continue
		}
		if len(outcome.result.Events) != 1 {
			t.Errorf("commit events = %d, want 1", len(outcome.result.Events))
			continue
		}
		id := outcome.result.Events[0].ID
		if seenIDs[id] {
			t.Errorf("duplicate event id %d", id)
		}
		seenIDs[id] = true
		if outcome.result.Cursor != id {
			t.Errorf("cursor %d != event id %d", outcome.result.Cursor, id)
		}
		if outcome.result.Cursor > maxCursor {
			maxCursor = outcome.result.Cursor
		}
		if outcome.result.HookErr != nil {
			returnedHookErrors++
			if !errors.Is(outcome.result.HookErr, hookErr) {
				t.Errorf("HookErr = %v, want %v", outcome.result.HookErr, hookErr)
			}
		}
	}
	if len(seenIDs) != workers {
		t.Errorf("distinct event ids = %d, want %d", len(seenIDs), workers)
	}
	if atomic.LoadInt32(&postCalls) != workers {
		t.Errorf("post hook calls = %d, want %d", postCalls, workers)
	}
	if returnedHookErrors != 1 || atomic.LoadInt32(&hookErrors) != 1 {
		t.Errorf("returned hook errors = %d/%d, want 1/1", returnedHookErrors, hookErrors)
	}
	row, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("target row: found=%v err=%v", found, err)
	}
	if row.LastCursor != maxCursor {
		t.Errorf("target last_cursor = %d, want %d", row.LastCursor, maxCursor)
	}

	reentrantDone := make(chan error, 1)
	go func() {
		reentrantDone <- actor.run(ctx, func() error {
			_, err := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
				b.Add(actorTestPausedDraft(storeTestBaseTime.Add(time.Hour), "reentrant"))
				return nil
			})
			return err
		})
	}()
	select {
	case err := <-reentrantDone:
		if err != nil {
			t.Fatalf("reentrant commit: %v", err)
		}
	case <-time.After(actorTestHangTimeout):
		t.Fatal("reentrant commit deadlocked")
	}
}

// TestActorMailboxFullAndStoppedErrors checks mailbox capacity, canceled run
// requests and the stopped actor error for submit and run.
func TestActorMailboxFullAndStoppedErrors(t *testing.T) {
	_, actor := actorTestBareActor(t)
	ctx := context.Background()

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	blockerDone := make(chan error, 1)
	go func() {
		blockerDone <- actor.run(ctx, func() error {
			close(started)
			<-release
			return nil
		})
	}()
	actorTestWaitSignal(t, started, "blocking actor task")

	var ran int32
	for i := 0; i < actorMailboxCapacity; i++ {
		if err := actor.submit(func() error {
			atomic.AddInt32(&ran, 1)
			return nil
		}); err != nil {
			t.Fatalf("submit %d error = %v, want nil", i, err)
		}
	}
	if err := actor.submit(func() error { return nil }); !errors.Is(err, errActorMailboxFull) {
		t.Fatalf("submit beyond capacity error = %v, want errActorMailboxFull", err)
	}
	actorTestWaitPending(t, actor, actorMailboxCapacity+1)

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := actor.run(canceledCtx, func() error {
		t.Error("canceled run task executed")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Errorf("run with canceled context while mailbox full error = %v, want context.Canceled", err)
	}
	if err := actor.submit(func() error { return nil }); !errors.Is(err, errActorMailboxFull) {
		t.Errorf("submit after canceled run error = %v, want errActorMailboxFull", err)
	}

	unblock()
	if err := <-blockerDone; err != nil {
		t.Fatalf("blocking task: %v", err)
	}
	actorTestWaitPending(t, actor, 0)
	if got := atomic.LoadInt32(&ran); got != actorMailboxCapacity {
		t.Errorf("queued tasks ran %d times, want %d", got, actorMailboxCapacity)
	}

	stopCtx, stopCancel := context.WithTimeout(ctx, actorTestHangTimeout)
	defer stopCancel()
	if err := actor.stop(stopCtx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	<-actor.done
	if !actor.isStopping() {
		t.Error("isStopping() = false after stop")
	}
	if err := actor.submit(func() error { return nil }); !errors.Is(err, errActorStopped) {
		t.Errorf("submit after stop error = %v, want errActorStopped", err)
	}
	if err := actor.run(ctx, func() error {
		t.Error("run task after stop executed")
		return nil
	}); !errors.Is(err, errActorStopped) {
		t.Errorf("run after stop error = %v, want errActorStopped", err)
	}
}

// TestActorMailboxWithdrawOnCancel checks that a canceled queued run request
// releases its mailbox slot without executing.
func TestActorMailboxWithdrawOnCancel(t *testing.T) {
	_, actor := actorTestBareActor(t)

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	blockerDone := make(chan error, 1)
	go func() {
		blockerDone <- actor.run(context.Background(), func() error {
			close(started)
			<-release
			return nil
		})
	}()
	actorTestWaitSignal(t, started, "blocking actor task")

	var ran int32
	cancels := make([]context.CancelFunc, actorMailboxCapacity)
	errs := make(chan error, actorMailboxCapacity)
	var wg sync.WaitGroup
	for i := 0; i < actorMailboxCapacity; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancels[i] = cancel
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- actor.run(ctx, func() error {
				atomic.AddInt32(&ran, 1)
				return nil
			})
		}()
	}
	actorTestWaitPending(t, actor, actorMailboxCapacity+1)
	for _, cancel := range cancels {
		cancel()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("abandoned run error = %v, want context.Canceled", err)
		}
	}
	if got := atomic.LoadInt32(&ran); got != 0 {
		t.Errorf("abandoned tasks ran %d times, want 0", got)
	}
	actor.mu.Lock()
	pendingAfterWithdraw := actor.pending
	queueAfterWithdraw := len(actor.queue)
	actor.mu.Unlock()
	if pendingAfterWithdraw != 1 || queueAfterWithdraw != 0 {
		t.Fatalf("actor after withdraw: pending=%d queue=%d, want 1/0", pendingAfterWithdraw, queueAfterWithdraw)
	}

	submittedRan := make(chan struct{})
	if err := actor.submit(func() error {
		close(submittedRan)
		return nil
	}); err != nil {
		unblock()
		t.Fatalf("submit after withdraw error = %v", err)
	}
	unblock()
	actorTestWaitSignal(t, submittedRan, "submitted task after withdraw")
	select {
	case err := <-blockerDone:
		if err != nil {
			t.Fatalf("blocker task: %v", err)
		}
	case <-time.After(actorTestHangTimeout):
		t.Fatal("blocker task did not finish")
	}
	if got := atomic.LoadInt32(&ran); got != 0 {
		t.Errorf("abandoned tasks ran %d times after drain, want 0", got)
	}
}

// TestActorWatcherSubscribeDeliverUnsubscribeClose checks watcher subscription
// metadata, delivery, overflow removal, unsubscribe and closeWatchers.
func TestActorWatcherSubscribeDeliverUnsubscribeClose(t *testing.T) {
	svc, db, actor := actorTestNewEnv(t)
	ctx := context.Background()

	overflow := newActorTestWatcher(1)
	healthy := newActorTestWatcher(5)
	unsubscribed := newActorTestWatcher(5)
	for _, w := range []*actorTestWatcher{overflow, healthy, unsubscribed} {
		if _, ok := actor.subscribeWatch(ctx, w); !ok {
			t.Fatal("subscribeWatch returned false")
		}
	}
	actor.unsubscribeWatch(unsubscribed)

	addEvent := func(at time.Time, reason string) Event {
		t.Helper()
		result, err := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
			b.Add(actorTestPausedDraft(at, reason))
			return nil
		})
		if err != nil {
			t.Fatalf("commit %s: %v", reason, err)
		}
		if len(result.Events) != 1 {
			t.Fatalf("commit %s returned %d events", reason, len(result.Events))
		}
		return result.Events[0]
	}
	first := addEvent(storeTestBaseTime, "first")
	if events := overflow.snapshot(); len(events) != 1 || events[0].ID != first.ID {
		t.Fatalf("overflow watcher after first event = %+v", events)
	}
	if overflow.isClosed() {
		t.Fatal("overflow watcher closed before overflowing")
	}

	second := addEvent(storeTestBaseTime.Add(time.Second), "second")
	if !overflow.isClosed() {
		t.Fatal("overflow watcher was not closed after its buffer filled")
	}
	if events := overflow.snapshot(); len(events) != 1 || events[0].ID != first.ID {
		t.Errorf("overflow watcher events after overflow = %+v, want only first", events)
	}
	if overflow.closeCount() != 1 {
		t.Errorf("overflow close count = %d, want 1", overflow.closeCount())
	}
	healthyEvents := healthy.snapshot()
	if len(healthyEvents) != 2 || healthyEvents[0].ID != first.ID || healthyEvents[1].ID != second.ID {
		t.Errorf("healthy watcher events = %+v, want both in order", healthyEvents)
	}
	if events := unsubscribed.snapshot(); len(events) != 0 {
		t.Errorf("unsubscribed watcher received %d events", len(events))
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	rejected := newActorTestWatcher(5)
	if _, ok := actor.subscribeWatch(canceledCtx, rejected); ok {
		t.Fatal("subscribeWatch accepted a canceled context")
	}
	addEvent(storeTestBaseTime.Add(2*time.Second), "third")
	if events := rejected.snapshot(); len(events) != 0 {
		t.Errorf("rejected watcher received %d events", len(events))
	}

	invalidAt := storeTestBaseTime.Add(time.Minute)
	actorTestSeedTarget(t, svc, db, "invalid", nil, &invalidAt)
	missingActor := actorTestStartActor(t, svc, "missing")
	invalidActor := actorTestStartActor(t, svc, "invalid")
	for _, tc := range []struct {
		name  string
		actor *targetActor
	}{
		{name: "missing", actor: missingActor},
		{name: "invalid", actor: invalidActor},
	} {
		w := newActorTestWatcher(5)
		if _, ok := tc.actor.subscribeWatch(ctx, w); ok {
			t.Errorf("%s target subscribeWatch returned true", tc.name)
		}
	}

	actor.closeWatchers()
	if !healthy.isClosed() {
		t.Error("closeWatchers did not close healthy watcher")
	}
	actor.mu.Lock()
	remaining := len(actor.watchers)
	actor.mu.Unlock()
	if remaining != 0 {
		t.Errorf("watchers after closeWatchers = %d, want 0", remaining)
	}
	if events := healthy.snapshot(); len(events) != 3 {
		t.Errorf("healthy watcher events after close = %d, want 3", len(events))
	}
}

// TestActorWatcherGracefulClose checks graceful watcher closing both directly
// and reentrantly after beginning a stop on the actor goroutine.
func TestActorWatcherGracefulClose(t *testing.T) {
	_, _, actor := actorTestNewEnv(t)
	ctx := context.Background()

	gracefulWatcher := &actorTestGracefulWatcher{actorTestWatcher: newActorTestWatcher(5)}
	plainWatcher := newActorTestWatcher(5)
	if _, ok := actor.subscribeWatch(ctx, gracefulWatcher); !ok {
		t.Fatal("graceful watcher subscribe failed")
	}
	if _, ok := actor.subscribeWatch(ctx, plainWatcher); !ok {
		t.Fatal("plain watcher subscribe failed")
	}
	actor.closeWatchersGraceful()
	if got := gracefulWatcher.gracefulCalls.Load(); got != 1 {
		t.Errorf("graceful close calls = %d, want 1", got)
	}
	if gracefulWatcher.closeCount() != 0 {
		t.Errorf("graceful watcher close() calls = %d, want 0", gracefulWatcher.closeCount())
	}
	if !gracefulWatcher.isClosed() || !plainWatcher.isClosed() {
		t.Error("graceful close did not close both watchers")
	}
	if plainWatcher.closeCount() != 1 {
		t.Errorf("plain watcher close() calls = %d, want 1", plainWatcher.closeCount())
	}

	gracefulSecond := &actorTestGracefulWatcher{actorTestWatcher: newActorTestWatcher(5)}
	plainSecond := newActorTestWatcher(5)
	if _, ok := actor.subscribeWatch(ctx, gracefulSecond); !ok {
		t.Fatal("second graceful watcher subscribe failed")
	}
	if _, ok := actor.subscribeWatch(ctx, plainSecond); !ok {
		t.Fatal("second plain watcher subscribe failed")
	}
	signal := actor.eventSignal()
	taskDone := make(chan error, 1)
	go func() {
		taskDone <- actor.run(ctx, func() error {
			actor.beginStop()
			actor.closeWatchersGraceful()
			return nil
		})
	}()
	select {
	case err := <-taskDone:
		if err != nil {
			t.Fatalf("actor stop task: %v", err)
		}
	case <-time.After(actorTestHangTimeout):
		t.Fatal("actor stop task did not finish")
	}
	<-actor.done
	if !gracefulSecond.isClosed() || !plainSecond.isClosed() {
		t.Error("reentrant graceful close did not close watchers")
	}
	if got := gracefulSecond.gracefulCalls.Load(); got != 1 || gracefulSecond.closeCount() != 0 {
		t.Errorf("second graceful watcher graceful=%d close=%d, want 1/0", got, gracefulSecond.closeCount())
	}
	if plainSecond.closeCount() != 1 {
		t.Errorf("second plain watcher close calls = %d, want 1", plainSecond.closeCount())
	}
	select {
	case <-signal:
	default:
		t.Error("event waiter was not woken by beginStop")
	}
}

// TestActorStopDrainsAndClosesWatchers checks graceful stop drains queued
// work, closes watchers, rejects new work and returns only after loop exit.
func TestActorStopDrainsAndClosesWatchers(t *testing.T) {
	_, _, actor := actorTestNewEnv(t)
	ctx := context.Background()

	watcher := newActorTestWatcher(10)
	if _, ok := actor.subscribeWatch(ctx, watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}
	signal := actor.eventSignal()

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	taskDone := make(chan error, 1)
	go func() {
		taskDone <- actor.run(ctx, func() error {
			close(started)
			<-release
			return nil
		})
	}()
	actorTestWaitSignal(t, started, "blocking actor task")

	queuedRan := make(chan struct{})
	if err := actor.submit(func() error {
		close(queuedRan)
		return nil
	}); err != nil {
		t.Fatalf("submit queued task: %v", err)
	}
	actorTestWaitPending(t, actor, 2)

	stopDone := make(chan error, 1)
	go func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), actorTestHangTimeout)
		defer cancel()
		stopDone <- actor.stop(stopCtx)
	}()
	actorTestWaitStopping(t, actor)
	select {
	case err := <-stopDone:
		t.Fatalf("stop returned before draining: %v", err)
	default:
	}
	if err := actor.run(ctx, func() error { return nil }); !errors.Is(err, errActorStopped) {
		t.Errorf("run during stop error = %v, want errActorStopped", err)
	}
	if err := actor.submit(func() error { return nil }); !errors.Is(err, errActorStopped) {
		t.Errorf("submit during stop error = %v, want errActorStopped", err)
	}

	unblock()
	select {
	case err := <-taskDone:
		if err != nil {
			t.Fatalf("blocking task: %v", err)
		}
	case <-time.After(actorTestHangTimeout):
		t.Fatal("blocking task did not finish")
	}
	actorTestWaitSignal(t, queuedRan, "queued task drain")
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("stop: %v", err)
		}
	case <-time.After(actorTestHangTimeout):
		t.Fatal("stop did not return after drain")
	}
	select {
	case <-actor.done:
	case <-time.After(actorTestHangTimeout):
		t.Fatal("actor done channel not closed")
	}
	if !watcher.isClosed() {
		t.Error("watcher was not closed by stop")
	}
	select {
	case <-signal:
	default:
		t.Error("event waiter was not woken by stop")
	}

	_, actor2 := actorTestBareActor(t)
	actorGoroutineDone := make(chan error, 1)
	go func() {
		actorGoroutineDone <- actor2.run(ctx, func() error {
			return actor2.stop(ctx)
		})
	}()
	select {
	case err := <-actorGoroutineDone:
		if err != nil {
			t.Fatalf("stop from actor goroutine: %v", err)
		}
	case <-time.After(actorTestHangTimeout):
		t.Fatal("stop from actor goroutine deadlocked")
	}
	select {
	case <-actor2.done:
	case <-time.After(actorTestHangTimeout):
		t.Fatal("actor stopped from its own goroutine did not exit")
	}
}

// TestActorIdleStateTracksWorkAndWatchers checks idle state accounts for
// pending mailbox work, active commits and subscribed watchers.
func TestActorIdleStateTracksWorkAndWatchers(t *testing.T) {
	_, _, actor := actorTestNewEnv(t)
	ctx := context.Background()

	if idle, change := actor.idleState(); !idle || change == nil {
		t.Fatalf("idleState() on fresh actor = (%v, %v), want (true, non-nil)", idle, change)
	}

	watcher := newActorTestWatcher(5)
	if _, ok := actor.subscribeWatch(ctx, watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}
	if idle, _ := actor.idleState(); idle {
		t.Error("idleState() = true with a subscribed watcher")
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	taskDone := make(chan error, 1)
	go func() {
		taskDone <- actor.run(ctx, func() error {
			close(started)
			<-release
			return nil
		})
	}()
	actorTestWaitSignal(t, started, "blocking task")
	if idle, _ := actor.idleState(); idle {
		t.Error("idleState() = true while actor task is running")
	}
	unblock()
	if err := <-taskDone; err != nil {
		t.Fatalf("blocking task: %v", err)
	}

	actor.unsubscribeWatch(watcher)
	if idle, _ := actor.idleState(); !idle {
		t.Error("idleState() = false after removing pending work and watchers")
	}
}

// TestActorFinalCursorUniqueness checks final cursor capture is immutable after
// the first capture and falls back to the known cursor when no database exists.
func TestActorFinalCursorUniqueness(t *testing.T) {
	svc, db, actor := actorTestNewEnv(t)
	ctx := context.Background()

	if cursor, ok := actor.finalCursor(); ok || cursor != 0 {
		t.Fatalf("finalCursor before capture = (%d, %v), want (0, false)", cursor, ok)
	}
	result, err := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime, "first"))
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(time.Second), "second"))
		return nil
	})
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if len(result.Events) != 2 || result.Cursor == 0 {
		t.Fatalf("commit result = %+v, want two events", result)
	}
	actor.captureFinalCursor()
	captured, ok := actor.finalCursor()
	if !ok || captured != result.Cursor {
		t.Fatalf("finalCursor after capture = (%d, %v), want (%d, true)", captured, ok, result.Cursor)
	}

	laterEvents, laterCursor, err := svc.store.appendEvents(db, svc.repoKey(), "main", []EventDraft{
		actorTestPausedDraft(storeTestBaseTime.Add(2*time.Second), "later"),
	})
	if err != nil {
		t.Fatalf("appendEvents later: %v", err)
	}
	if len(laterEvents) != 1 || laterCursor <= result.Cursor {
		t.Fatalf("later append = %+v cursor %d, want cursor > %d", laterEvents, laterCursor, result.Cursor)
	}
	actor.captureFinalCursor()
	if again, ok := actor.finalCursor(); !ok || again != result.Cursor {
		t.Errorf("finalCursor after later capture = (%d, %v), want stable (%d, true)", again, ok, result.Cursor)
	}

	fresh := actorTestStartActor(t, svc, "main")
	fresh.captureFinalCursor()
	if cursor, ok := fresh.finalCursor(); !ok || cursor != laterCursor {
		t.Errorf("fresh actor finalCursor = (%d, %v), want (%d, true)", cursor, ok, laterCursor)
	}

	latestEvents, latestCursor, err := svc.store.appendEvents(db, svc.repoKey(), "main", []EventDraft{
		actorTestPausedDraft(storeTestBaseTime.Add(3*time.Second), "latest"),
	})
	if err != nil {
		t.Fatalf("appendEvents latest: %v", err)
	}
	if len(latestEvents) != 1 || latestCursor <= laterCursor {
		t.Fatalf("latest append = %+v cursor %d", latestEvents, latestCursor)
	}
	concurrent := actorTestStartActor(t, svc, "main")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			concurrent.captureFinalCursor()
			if cursor, ok := concurrent.finalCursor(); !ok || cursor != latestCursor {
				t.Errorf("concurrent finalCursor = (%d, %v), want (%d, true)", cursor, ok, latestCursor)
			}
		}()
	}
	wg.Wait()
	if cursor, ok := concurrent.finalCursor(); !ok || cursor != latestCursor {
		t.Errorf("finalCursor after concurrent captures = (%d, %v), want (%d, true)", cursor, ok, latestCursor)
	}

	knownOnly := &targetActor{target: "main"}
	knownOnly.noteCursor(42)
	knownOnly.captureFinalCursor()
	if cursor, ok := knownOnly.finalCursor(); !ok || cursor != 42 {
		t.Errorf("known-only finalCursor = (%d, %v), want (42, true)", cursor, ok)
	}
	var nilActor *targetActor
	if cursor, ok := nilActor.finalCursor(); ok || cursor != 0 {
		t.Errorf("nil actor finalCursor = (%d, %v), want (0, false)", cursor, ok)
	}
}

// TestActorStopVsCommitRace checks stop racing an in-flight commit and a queued
// commit: in-flight and queued commits drain, new commits fail with stopped.
func TestActorStopVsCommitRace(t *testing.T) {
	svc, db, actor := actorTestNewEnv(t)
	ctx := context.Background()

	watcher := newActorTestWatcher(10)
	if _, ok := actor.subscribeWatch(ctx, watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	commitEntered := make(chan struct{})
	releaseCommit := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(releaseCommit) }) }
	t.Cleanup(unblock)
	firstDone := make(chan error, 1)
	go func() {
		_, err := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
			close(commitEntered)
			<-releaseCommit
			b.Add(actorTestPausedDraft(storeTestBaseTime, "in-flight"))
			return nil
		})
		firstDone <- err
	}()
	actorTestWaitSignal(t, commitEntered, "in-flight commit")

	secondDone := make(chan error, 1)
	go func() {
		_, err := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
			b.Add(actorTestPausedDraft(storeTestBaseTime.Add(time.Second), "queued"))
			return nil
		})
		secondDone <- err
	}()
	actorTestWaitPending(t, actor, 2)

	stopDone := make(chan error, 1)
	go func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), actorTestHangTimeout)
		defer cancel()
		stopDone <- actor.stop(stopCtx)
	}()
	actorTestWaitStopping(t, actor)
	if _, err := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		t.Error("commit function ran after stop began")
		return nil
	}); !errors.Is(err, errActorStopped) {
		t.Errorf("commit after stop began error = %v, want errActorStopped", err)
	}
	if _, ok := actor.finalCursor(); !ok {
		t.Error("finalCursor not captured when stop began")
	}

	unblock()
	for name, ch := range map[string]<-chan error{
		"in-flight commit": firstDone,
		"queued commit":    secondDone,
	} {
		select {
		case err := <-ch:
			if err != nil {
				t.Errorf("%s error = %v, want nil", name, err)
			}
		case <-time.After(actorTestHangTimeout):
			t.Fatalf("%s did not finish", name)
		}
	}
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("stop: %v", err)
		}
	case <-time.After(actorTestHangTimeout):
		t.Fatal("stop did not return")
	}

	row, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("target row: found=%v err=%v", found, err)
	}
	events, err := svc.store.eventsAfter(db, svc.repoKey(), "main", 0, 0, 10)
	if err != nil {
		t.Fatalf("eventsAfter: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("stored events = %d, want 2", len(events))
	}
	if row.LastCursor != events[1].ID {
		t.Errorf("target last_cursor = %d, want %d", row.LastCursor, events[1].ID)
	}
	if got := len(watcher.snapshot()); got != 2 {
		t.Errorf("watcher events = %d, want 2", got)
	}
	if cursor, ok := actor.finalCursor(); !ok || cursor > row.LastCursor {
		t.Errorf("finalCursor = (%d, %v), want captured cursor <= %d", cursor, ok, row.LastCursor)
	}
}

// TestActorCommitProjectScopedEventBatch checks that actor commits update only
// their project's target row and events for the same target name.
func TestActorCommitProjectScopedEventBatch(t *testing.T) {
	db := newStoreTestDB(t)
	svcA := actorTestNewService(t, db, actorTestProject(7, "acme/first"))
	svcB := actorTestNewService(t, db, actorTestProject(8, "acme/second"))
	observedA := storeTestBaseTime
	observedB := storeTestBaseTime.Add(time.Minute)
	actorTestSeedTarget(t, svcA, db, "main", &observedA, nil)
	actorTestSeedTarget(t, svcB, db, "main", &observedB, nil)
	actorA := actorTestStartActor(t, svcA, "main")
	actorB := actorTestStartActor(t, svcB, "main")
	ctx := context.Background()

	if actorA.repo != "project:7" || actorB.repo != "project:8" {
		t.Fatalf("actor repos = %q/%q, want project:7/project:8", actorA.repo, actorB.repo)
	}
	watcherA := newActorTestWatcher(10)
	watcherB := newActorTestWatcher(10)
	subA, ok := actorA.subscribeWatch(ctx, watcherA)
	if !ok || subA.Cursor != 0 || !subA.ObservedAt.Equal(observedA) {
		t.Fatalf("subscribe A = (%+v, %v)", subA, ok)
	}
	subB, ok := actorB.subscribeWatch(ctx, watcherB)
	if !ok || subB.Cursor != 0 || !subB.ObservedAt.Equal(observedB) {
		t.Fatalf("subscribe B = (%+v, %v)", subB, ok)
	}

	resultA, err := actorA.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime, "from-a"))
		return nil
	})
	if err != nil {
		t.Fatalf("commit A: %v", err)
	}
	if len(watcherA.snapshot()) != 1 {
		t.Errorf("watcher A events = %d, want 1", len(watcherA.snapshot()))
	}
	if got := len(watcherB.snapshot()); got != 0 {
		t.Errorf("watcher B events after commit A = %d, want 0", got)
	}
	rowA, found, err := svcA.store.targetByKey(db, "project:7", "main")
	if err != nil || !found {
		t.Fatalf("target A: found=%v err=%v", found, err)
	}
	if rowA.LastCursor != resultA.Cursor {
		t.Errorf("target A last_cursor = %d, want %d", rowA.LastCursor, resultA.Cursor)
	}
	rowB, found, err := svcB.store.targetByKey(db, "project:8", "main")
	if err != nil || !found {
		t.Fatalf("target B: found=%v err=%v", found, err)
	}
	if rowB.LastCursor != 0 {
		t.Errorf("target B last_cursor = %d after commit A, want 0", rowB.LastCursor)
	}
	eventsA, err := svcA.store.eventsAfter(db, "project:7", "main", 0, 0, 10)
	if err != nil {
		t.Fatalf("eventsAfter A: %v", err)
	}
	eventsB, err := svcB.store.eventsAfter(db, "project:8", "main", 0, 0, 10)
	if err != nil {
		t.Fatalf("eventsAfter B: %v", err)
	}
	if len(eventsA) != 1 || len(eventsB) != 0 {
		t.Fatalf("project events = A:%d B:%d, want 1/0", len(eventsA), len(eventsB))
	}

	resultB, err := actorB.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(time.Second), "from-b"))
		return nil
	})
	if err != nil {
		t.Fatalf("commit B: %v", err)
	}
	if resultB.Cursor <= resultA.Cursor {
		t.Errorf("commit B result = %+v, want cursor > %d", resultB, resultA.Cursor)
	}
	rowA, found, err = svcA.store.targetByKey(db, "project:7", "main")
	if err != nil || !found {
		t.Fatalf("target A after commit B: found=%v err=%v", found, err)
	}
	if rowA.LastCursor != resultA.Cursor {
		t.Errorf("target A last_cursor changed to %d after commit B, want %d", rowA.LastCursor, resultA.Cursor)
	}
	rowB, found, err = svcB.store.targetByKey(db, "project:8", "main")
	if err != nil || !found {
		t.Fatalf("target B after commit B: found=%v err=%v", found, err)
	}
	if rowB.LastCursor != resultB.Cursor {
		t.Errorf("target B last_cursor = %d, want %d", rowB.LastCursor, resultB.Cursor)
	}
	if events := watcherA.snapshot(); len(events) != 1 || events[0].Reason != "from-a" {
		t.Errorf("watcher A events after commit B = %+v, want only from-a", events)
	}
	if events := watcherB.snapshot(); len(events) != 1 || events[0].Reason != "from-b" {
		t.Errorf("watcher B events = %+v, want only from-b", events)
	}
	eventsA, err = svcA.store.eventsAfter(db, "project:7", "main", 0, 0, 10)
	if err != nil {
		t.Fatalf("eventsAfter A after commit B: %v", err)
	}
	eventsB, err = svcB.store.eventsAfter(db, "project:8", "main", 0, 0, 10)
	if err != nil {
		t.Fatalf("eventsAfter B after commit B: %v", err)
	}
	if len(eventsA) != 1 || len(eventsB) != 1 || eventsB[0].Reason != "from-b" {
		t.Fatalf("project events after commit B = A:%+v B:%+v, want one each", eventsA, eventsB)
	}
}

// TestActorTickStateBranchChanged checks tickState branch-change lookup.
func TestActorTickStateBranchChanged(t *testing.T) {
	var nilState *tickState
	if nilState.hasBranchChanged(1) {
		t.Error("nil tickState hasBranchChanged = true")
	}
	st := &tickState{BranchChanged: []int64{2, 5}}
	if !st.hasBranchChanged(2) || !st.hasBranchChanged(5) {
		t.Error("tickState hasBranchChanged missed listed segment")
	}
	if st.hasBranchChanged(3) {
		t.Error("tickState hasBranchChanged matched unlisted segment")
	}
}

// TestActorTickSeamDispatchDefaults checks runTick, tryTick and bootstrapRuntime
// seam dispatch defaults and override arguments.
func TestActorTickSeamDispatchDefaults(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	ctx := context.WithValue(context.Background(), actorTestCtxKey{}, "dispatch")
	actor := &targetActor{s: &Service{}, target: "main", repo: "project:7"}

	runtimeSeams = runtimeTestSkeletonSeams()
	if runtimeSeams.runTick == nil || runtimeSeams.tryTick == nil || runtimeSeams.bootstrapRuntime == nil {
		t.Fatal("default runtimeSeams dispatch functions are nil")
	}
	if err := actor.runTick(ctx); err != nil {
		t.Errorf("default runTick error = %v, want nil", err)
	}
	if ran, err := actor.tryTick(ctx); ran || err != nil {
		t.Errorf("default tryTick = (%v, %v), want (false, nil)", ran, err)
	}
	svc := &Service{}
	svc.bootstrapRuntime(ctx)

	runtimeSeams = runtimeHooks{}
	if err := actor.runTick(ctx); err != nil {
		t.Errorf("nil runTick seam error = %v, want nil", err)
	}
	if ran, err := actor.tryTick(ctx); ran || err != nil {
		t.Errorf("nil tryTick seam = (%v, %v), want (false, nil)", ran, err)
	}
	svc.bootstrapRuntime(ctx)

	runErr := errors.New("run tick")
	tryErr := errors.New("try tick")
	var gotActor *targetActor
	var gotCtx context.Context
	var bootstrapped *Service
	var bootstrapCtx context.Context
	runtimeSeams = runtimeHooks{
		runTick: func(a *targetActor, c context.Context) error {
			gotActor = a
			gotCtx = c
			return runErr
		},
		tryTick: func(a *targetActor, c context.Context) (bool, error) {
			if a != actor || c != ctx {
				t.Errorf("tryTick args = (%v, %v), want actor/ctx", a, c)
			}
			return true, tryErr
		},
		bootstrapRuntime: func(s *Service, c context.Context) {
			bootstrapped = s
			bootstrapCtx = c
		},
	}
	if err := actor.runTick(ctx); !errors.Is(err, runErr) {
		t.Errorf("runTick error = %v, want %v", err, runErr)
	}
	if gotActor != actor || gotCtx != ctx {
		t.Errorf("runTick args = (%v, %v), want actor/ctx", gotActor, gotCtx)
	}
	if ran, err := actor.tryTick(ctx); !ran || !errors.Is(err, tryErr) {
		t.Errorf("tryTick = (%v, %v), want (true, %v)", ran, err, tryErr)
	}
	svc.bootstrapRuntime(ctx)
	if bootstrapped != svc || bootstrapCtx != ctx {
		t.Errorf("bootstrapRuntime args = (%v, %v), want service/ctx", bootstrapped, bootstrapCtx)
	}
}

// TestActorCommitEventCommittedHook checks that the service event callback runs
// once outside a committed event transaction, skips empty and rolled back
// transactions, and coexists with eventSignal waiters.
func TestActorCommitEventCommittedHook(t *testing.T) {
	svc, db, actor := actorTestNewEnv(t)
	ctx := context.Background()
	var calls int32
	var eventsAtCall int32
	svc.onEventsCommitted = func() {
		atomic.AddInt32(&calls, 1)
		events, err := svc.store.eventsAfter(db, svc.repoKey(), "main", 0, 0, 10)
		if err != nil {
			atomic.StoreInt32(&eventsAtCall, -1)
			return
		}
		atomic.StoreInt32(&eventsAtCall, int32(len(events)))
	}

	signal := actor.eventSignal()
	result, err := actor.commit(ctx, func(_ *gorm.DB, b *eventBatch) error {
		if got := atomic.LoadInt32(&calls); got != 0 {
			return errors.New("event callback ran inside the transaction")
		}
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(time.Second), "hook"))
		return nil
	})
	if err != nil {
		t.Fatalf("commit event: %v", err)
	}
	if len(result.Events) != 1 {
		t.Fatalf("commit events = %d, want 1", len(result.Events))
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("event callback calls = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&eventsAtCall); got != 1 {
		t.Fatalf("events visible in callback = %d, want 1 committed event", got)
	}
	actorTestWaitSignal(t, signal, "event waiter wake on event commit")

	signal = actor.eventSignal()
	emptyResult, err := actor.commit(ctx, func(_ *gorm.DB, _ *eventBatch) error {
		return nil
	})
	if err != nil {
		t.Fatalf("empty commit: %v", err)
	}
	if len(emptyResult.Events) != 0 {
		t.Fatalf("empty commit events = %d, want 0", len(emptyResult.Events))
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("event callback calls after empty commit = %d, want 1", got)
	}
	actorTestWaitSignal(t, signal, "event waiter wake on empty commit")

	boom := errors.New("boom")
	signal = actor.eventSignal()
	_, err = actor.commitWithHooks(ctx, func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(2*time.Second), "rollback"))
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("rolled back commit error = %v, want %v", err, boom)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("event callback calls after rollback = %d, want 1", got)
	}
	select {
	case <-signal:
		t.Fatal("event waiter woken by rolled back commit")
	default:
	}

	rowBefore, found, loadErr := svc.store.targetByKey(db, svc.repoKey(), "main")
	if loadErr != nil || !found {
		t.Fatalf("loading target before append failure: found=%v err=%v", found, loadErr)
	}
	signal = actor.eventSignal()
	var postHookCalls int32
	_, err = actor.commitWithHooks(ctx, func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(2*time.Second), "append-failure"))
		b.Add(subscribeTestInvalidEventDraft(storeTestBaseTime.Add(3 * time.Second)))
		return nil
	}, func(context.Context, commitResult) error {
		atomic.AddInt32(&postHookCalls, 1)
		return nil
	})
	subscribeTestRequireAppendFailure(t, err)
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("event callback calls after append failure = %d, want 1", got)
	}
	if got := atomic.LoadInt32(&postHookCalls); got != 0 {
		t.Errorf("post-commit hook calls after append failure = %d, want 0", got)
	}
	select {
	case <-signal:
		t.Fatal("event waiter woken by append failure")
	default:
	}
	rowAfter, found, loadErr := svc.store.targetByKey(db, svc.repoKey(), "main")
	if loadErr != nil || !found {
		t.Fatalf("loading target after append failure: found=%v err=%v", found, loadErr)
	}
	if rowAfter.LastCursor != rowBefore.LastCursor {
		t.Errorf("target last_cursor after append failure = %d, want %d", rowAfter.LastCursor, rowBefore.LastCursor)
	}
	events, queryErr := svc.store.eventsAfter(db, svc.repoKey(), "main", 0, 0, 10)
	if queryErr != nil {
		t.Fatalf("listing events after append failure: %v", queryErr)
	}
	if len(events) != 1 {
		t.Errorf("events after append failure = %d, want 1", len(events))
	}

	postErr := errors.New("post hook failed")
	result, err = actor.commitWithHooks(ctx, func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(3*time.Second), "post-error"))
		return nil
	}, func(context.Context, commitResult) error {
		return postErr
	})
	if err != nil {
		t.Fatalf("commit with post hook error: %v", err)
	}
	if !errors.Is(result.HookErr, postErr) {
		t.Fatalf("HookErr = %v, want %v", result.HookErr, postErr)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("event callback calls after post hook error = %d, want 2", got)
	}

	result, err = actor.commit(ctx, func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(4*time.Second), "two-a"))
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(5*time.Second), "two-b"))
		return nil
	})
	if err != nil {
		t.Fatalf("multi-event commit: %v", err)
	}
	if len(result.Events) != 2 {
		t.Fatalf("multi-event commit events = %d, want 2", len(result.Events))
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("event callback calls after multi-event commit = %d, want 3", got)
	}
}
