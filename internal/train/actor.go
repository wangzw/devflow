package train

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

const actorMailboxCapacity = 64

var (
	errActorStopped      = errors.New("train: target actor is stopped")
	errWorkLockOnActor   = errors.New("train: work lock requested on the actor goroutine")
	errServiceStopping   = errors.New("train: service is stopping")
	errActorMailboxFull  = errors.New("train: target actor mailbox is full")
	errTargetUnavailable = errors.New("train: target is not available")
)

type commitResult struct {
	Events  []Event
	Cursor  int64
	HookErr error
}

type targetEntryMode int

const (
	targetAutoRegister targetEntryMode = iota
	targetExistingOnly
)

type watcher interface {
	enqueue(event Event) bool
	close()
}

type watchSubscription struct {
	Target     string
	Cursor     int64
	ObservedAt time.Time
}

func (st *tickState) hasBranchChanged(segmentID int64) bool {
	if st == nil {
		return false
	}
	for _, id := range st.BranchChanged {
		if id == segmentID {
			return true
		}
	}
	return false
}

type actorTaskState int

const (
	actorTaskQueued actorTaskState = iota
	actorTaskRunning
	actorTaskWithdrawn
)

type actorTask struct {
	fn    func() error
	done  chan error
	state actorTaskState
}

type targetActor struct {
	s      *Service
	target string
	repo   string

	goid  uint64
	ready chan struct{}
	done  chan struct{}

	mu            sync.Mutex
	queue         []*actorTask
	pending       int
	activeCommits int
	stopping      bool
	stopped       bool
	watchers      map[watcher]struct{}
	change        chan struct{}
	eventCh       chan struct{}

	cursorMu      sync.Mutex
	lastCursor    int64
	stopCursor    int64
	stopCursorSet bool
}

func newTargetActor(s *Service, target string) *targetActor {
	var repo string
	if s != nil {
		repo = s.repoKey()
	}
	a := &targetActor{
		s:        s,
		target:   target,
		repo:     repo,
		ready:    make(chan struct{}),
		done:     make(chan struct{}),
		watchers: make(map[watcher]struct{}),
		change:   make(chan struct{}),
		eventCh:  make(chan struct{}),
	}
	go func() {
		a.loop()
		if a.s != nil {
			a.s.finishRetiredActor(a)
		}
		close(a.done)
	}()
	<-a.ready
	return a
}

func (s *Service) finishRetiredActor(a *targetActor) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.retiring, a)
	s.mu.Unlock()
}

func currentGoroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	fields := strings.Fields(string(buf[:n]))
	if len(fields) < 2 {
		return 0
	}
	id, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// loop runs actor tasks strictly one at a time, so commits, watcher
// registration and target mutations never interleave.
func (a *targetActor) loop() {
	a.goid = currentGoroutineID()
	close(a.ready)
	for {
		task, ok := a.nextTask()
		if !ok {
			break
		}
		err := task.fn()
		a.mu.Lock()
		a.pending--
		a.noteActivity()
		a.broadcastChangeLocked()
		a.mu.Unlock()
		task.done <- err
	}
	a.mu.Lock()
	closed := make([]watcher, 0, len(a.watchers))
	for w := range a.watchers {
		closed = append(closed, w)
	}
	a.watchers = make(map[watcher]struct{})
	a.broadcastChangeLocked()
	a.mu.Unlock()
	for _, w := range closed {
		w.close()
	}
	a.wakeEvents()
}

func (a *targetActor) noteActivity() {
	if a.s != nil {
		a.s.activity.Add(1)
	}
}

func (a *targetActor) isStopping() bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopping || a.stopped
}

func (a *targetActor) nextTask() (*actorTask, bool) {
	for {
		a.mu.Lock()
		if len(a.queue) > 0 {
			task := a.queue[0]
			a.queue[0] = nil
			a.queue = a.queue[1:]
			task.state = actorTaskRunning
			a.broadcastChangeLocked()
			a.mu.Unlock()
			return task, true
		}
		if a.stopping {
			a.stopped = true
			a.broadcastChangeLocked()
			a.mu.Unlock()
			return nil, false
		}
		if a.change == nil {
			a.change = make(chan struct{})
		}
		ch := a.change
		a.mu.Unlock()
		<-ch
	}
}

func (a *targetActor) withdraw(task *actorTask) bool {
	if task == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if task.state != actorTaskQueued {
		return false
	}
	for i, queued := range a.queue {
		if queued != task {
			continue
		}
		copy(a.queue[i:], a.queue[i+1:])
		a.queue[len(a.queue)-1] = nil
		a.queue = a.queue[:len(a.queue)-1]
		task.state = actorTaskWithdrawn
		a.pending--
		a.noteActivity()
		a.broadcastChangeLocked()
		return true
	}
	return false
}

func (a *targetActor) broadcastChangeLocked() {
	if a.change != nil {
		close(a.change)
	}
	a.change = make(chan struct{})
}

func (a *targetActor) wakeEvents() {
	a.mu.Lock()
	if a.eventCh != nil {
		close(a.eventCh)
	}
	a.eventCh = make(chan struct{})
	a.mu.Unlock()
}

func (a *targetActor) eventSignal() <-chan struct{} {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.eventCh == nil {
		a.eventCh = make(chan struct{})
	}
	return a.eventCh
}

// submit queues fn on the actor goroutine without waiting for it to run.
func (a *targetActor) submit(fn func() error) error {
	if a == nil {
		return errActorStopped
	}
	if fn == nil {
		return nil
	}
	task := &actorTask{fn: fn, done: make(chan error, 1), state: actorTaskQueued}
	a.mu.Lock()
	if a.stopping || a.stopped {
		a.mu.Unlock()
		return errActorStopped
	}
	if len(a.queue) >= actorMailboxCapacity {
		a.mu.Unlock()
		return errActorMailboxFull
	}
	a.queue = append(a.queue, task)
	a.pending++
	a.noteActivity()
	a.broadcastChangeLocked()
	a.mu.Unlock()
	return nil
}

// run executes fn on the actor goroutine. Calls made from the actor itself run
// immediately so reentrant helpers such as commit do not queue behind the caller.
func (a *targetActor) run(ctx context.Context, fn func() error) error {
	if a == nil {
		return errActorStopped
	}
	if fn == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if a.goid != 0 && currentGoroutineID() == a.goid {
		return fn()
	}
	task := &actorTask{fn: fn, done: make(chan error, 1), state: actorTaskQueued}
	for {
		a.mu.Lock()
		if a.stopping || a.stopped {
			a.mu.Unlock()
			return errActorStopped
		}
		if len(a.queue) < actorMailboxCapacity {
			a.queue = append(a.queue, task)
			a.pending++
			a.noteActivity()
			a.broadcastChangeLocked()
			a.mu.Unlock()
			select {
			case err := <-task.done:
				return err
			case <-ctx.Done():
				if a.withdraw(task) {
					return ctx.Err()
				}
				return <-task.done
			}
		}
		if a.change == nil {
			a.change = make(chan struct{})
		}
		ch := a.change
		a.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type commitPostHook func(ctx context.Context, result commitResult) error

func (a *targetActor) commit(ctx context.Context, fn func(tx *gorm.DB, b *eventBatch) error) (commitResult, error) {
	return a.commitWithHooks(ctx, fn, nil)
}

// commitWithHooks serializes fn and the event append in one transaction on the
// actor goroutine; post hooks run after commit outside the transaction.
func (a *targetActor) commitWithHooks(ctx context.Context, fn func(tx *gorm.DB, b *eventBatch) error, post commitPostHook) (commitResult, error) {
	if a == nil {
		return commitResult{}, errActorStopped
	}
	if fn == nil {
		return commitResult{}, errors.New("train: nil commit function")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	hookCtx := context.WithoutCancel(ctx)
	var result commitResult
	err := a.run(ctx, func() error {
		if err := ctxErr(ctx); err != nil {
			return err
		}
		if a.s == nil || a.s.store == nil || a.s.db == nil {
			return errors.New("train: database is not configured")
		}
		a.mu.Lock()
		a.activeCommits++
		a.noteActivity()
		a.broadcastChangeLocked()
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			a.activeCommits--
			a.noteActivity()
			a.broadcastChangeLocked()
			a.mu.Unlock()
		}()

		batch := &eventBatch{}
		var events []Event
		var cursor int64
		err := a.s.db.Transaction(func(tx *gorm.DB) error {
			beforeTarget, beforeErr := readTargetUnavailableBaseTx(a.s.store, tx, a.repo, a.target)
			if beforeErr != nil {
				return beforeErr
			}
			if fnErr := fn(tx, batch); fnErr != nil {
				return fnErr
			}
			var capacityAt time.Time
			if batch.recheckCapacity {
				at := a.s.clockNow()
				for i := len(batch.drafts) - 1; i >= 0; i-- {
					if !batch.drafts[i].At.IsZero() {
						at = batch.drafts[i].At
						break
					}
				}
				capacityAt = at
				if capacityErr := a.s.recheckCapacityTx(tx, a.repo, a.target, batch, at); capacityErr != nil {
					return capacityErr
				}
			}
			afterTarget, afterErr := readTargetUnavailableBaseTx(a.s.store, tx, a.repo, a.target)
			if afterErr != nil {
				return afterErr
			}
			if recordErr := a.s.store.recordTargetUnavailableTx(tx, a.repo, a.target, beforeTarget, afterTarget, batch, capacityAt, a.s.clockNow()); recordErr != nil {
				return recordErr
			}
			var appendErr error
			events, cursor, appendErr = a.s.store.appendEventsWithSession(tx, a.repo, a.target, batch.drafts, batch.actorSessionID)
			return appendErr
		})
		if err != nil {
			return err
		}
		result = commitResult{Events: events, Cursor: cursor}
		a.noteCursor(cursor)
		a.deliverEvents(events)
		a.wakeEvents()
		if len(events) > 0 {
			a.s.eventCommitted()
		}
		if post != nil {
			result.HookErr = post(hookCtx, result)
		}
		return nil
	})
	if err != nil {
		return commitResult{}, err
	}
	return result, nil
}

func (a *targetActor) deliverEvents(events []Event) {
	if len(events) == 0 {
		return
	}
	for _, event := range events {
		a.mu.Lock()
		targets := make([]watcher, 0, len(a.watchers))
		for w := range a.watchers {
			targets = append(targets, w)
		}
		a.mu.Unlock()
		for _, w := range targets {
			if w.enqueue(event) {
				continue
			}
			a.mu.Lock()
			_, present := a.watchers[w]
			if present {
				delete(a.watchers, w)
				a.broadcastChangeLocked()
			}
			a.mu.Unlock()
			w.close()
		}
	}
}

func (a *targetActor) subscribeWatch(ctx context.Context, w watcher) (watchSubscription, bool) {
	if a == nil || w == nil {
		return watchSubscription{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return watchSubscription{}, false
	}
	if a.s == nil || a.s.store == nil || a.s.db == nil {
		return watchSubscription{}, false
	}
	var sub watchSubscription
	registered := false
	err := a.run(ctx, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, found, err := a.s.store.targetByKey(a.s.db, a.repo, a.target)
		if err != nil {
			return err
		}
		if !found || row.InvalidAt != nil {
			return errTargetUnavailable
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		a.mu.Lock()
		if a.watchers == nil {
			a.watchers = make(map[watcher]struct{})
		}
		a.watchers[w] = struct{}{}
		a.broadcastChangeLocked()
		a.mu.Unlock()
		observed := time.Time{}
		if row.ObservedAt != nil {
			observed = row.ObservedAt.UTC()
		}
		sub = watchSubscription{Target: a.target, Cursor: row.LastCursor, ObservedAt: observed}
		registered = true
		return nil
	})
	if err != nil || !registered {
		return watchSubscription{}, false
	}
	return sub, true
}

func (a *targetActor) removeWatcher(w watcher) {
	a.mu.Lock()
	if _, ok := a.watchers[w]; ok {
		delete(a.watchers, w)
		a.broadcastChangeLocked()
	}
	a.mu.Unlock()
}

func (a *targetActor) unsubscribeWatch(w watcher) {
	if a == nil || w == nil {
		return
	}
	_ = a.run(context.Background(), func() error {
		a.removeWatcher(w)
		return nil
	})
}

func (a *targetActor) closeWatchers() {
	a.closeWatchersWith(false)
}

func (a *targetActor) closeWatchersGraceful() {
	a.closeWatchersWith(true)
}

func (a *targetActor) closeWatchersWith(graceful bool) {
	if a == nil {
		return
	}
	_ = a.run(context.Background(), func() error {
		a.mu.Lock()
		closed := make([]watcher, 0, len(a.watchers))
		for w := range a.watchers {
			closed = append(closed, w)
		}
		a.watchers = make(map[watcher]struct{})
		a.broadcastChangeLocked()
		a.mu.Unlock()
		for _, w := range closed {
			if graceful {
				if gw, ok := w.(interface{ closeGraceful() }); ok {
					gw.closeGraceful()
					continue
				}
			}
			w.close()
		}
		a.wakeEvents()
		return nil
	})
}

func (a *targetActor) idleState() (bool, <-chan struct{}) {
	if a == nil {
		return true, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	idle := a.pending == 0 && a.activeCommits == 0 && len(a.watchers) == 0
	return idle, a.change
}

func (a *targetActor) lockWork(ctx context.Context) (func(), error) {
	if a == nil || a.s == nil {
		return nil, errActorStopped
	}
	if a.s.isActorGoroutine(a.target, currentGoroutineID()) {
		return nil, errWorkLockOnActor
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return a.s.workLock(a.target).lock(ctx)
}

func (a *targetActor) tryLockWork() (func(), bool) {
	if a == nil || a.s == nil {
		return nil, false
	}
	if a.s.isActorGoroutine(a.target, currentGoroutineID()) {
		return nil, false
	}
	return a.s.workLock(a.target).tryLock()
}

func (a *targetActor) noteCursor(cursor int64) {
	if a == nil {
		return
	}
	a.cursorMu.Lock()
	if cursor > a.lastCursor {
		a.lastCursor = cursor
	}
	a.cursorMu.Unlock()
}

// captureFinalCursor records the actor's event cursor once; later calls cannot
// advance the captured cursor, so retired actors keep a stable replay bound.
func (a *targetActor) captureFinalCursor() {
	if a == nil {
		return
	}
	a.cursorMu.Lock()
	if a.stopCursorSet {
		a.cursorMu.Unlock()
		return
	}
	known := a.lastCursor
	a.cursorMu.Unlock()
	cursor := known
	if a.s != nil && a.s.db != nil && a.s.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		var rowCursor int64
		err := a.s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			row, found, err := a.s.store.targetByKey(tx, a.repo, a.target)
			if err != nil {
				return err
			}
			if found {
				rowCursor = row.LastCursor
			}
			return nil
		}, &sql.TxOptions{ReadOnly: true})
		if err == nil {
			cursor = max(rowCursor, known)
		}
	}
	a.cursorMu.Lock()
	if !a.stopCursorSet {
		a.stopCursor = cursor
		a.stopCursorSet = true
	}
	a.cursorMu.Unlock()
}

func (a *targetActor) finalCursor() (int64, bool) {
	if a == nil {
		return 0, false
	}
	a.cursorMu.Lock()
	defer a.cursorMu.Unlock()
	return a.stopCursor, a.stopCursorSet
}

func (a *targetActor) beginStop() {
	if a == nil {
		return
	}
	a.captureFinalCursor()
	a.mu.Lock()
	if !a.stopping {
		a.stopping = true
		a.broadcastChangeLocked()
	}
	a.mu.Unlock()
	a.wakeEvents()
}

func (a *targetActor) stop(ctx context.Context) error {
	if a == nil {
		return errActorStopped
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if a.goid != 0 && currentGoroutineID() == a.goid {
		a.beginStop()
		return nil
	}
	a.beginStop()
	select {
	case <-a.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *targetActor) runTick(ctx context.Context) error {
	if runtimeSeams.runTick == nil {
		return nil
	}
	return runtimeSeams.runTick(a, ctx)
}

func (a *targetActor) tryTick(ctx context.Context) (bool, error) {
	if runtimeSeams.tryTick == nil {
		return false, nil
	}
	return runtimeSeams.tryTick(a, ctx)
}
