package train

import (
	"context"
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

type commitPostHook func(ctx context.Context, result commitResult) error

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

func (a *targetActor) eventSignal() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.eventCh
}

func (a *targetActor) isStopping() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopping || a.stopped
}

func (a *targetActor) subscribeWatch(ctx context.Context, w watcher) (watchSubscription, bool) {
	return watchSubscription{}, false
}

func (a *targetActor) unsubscribeWatch(w watcher) {}

func (a *targetActor) closeWatchers() {}

func (a *targetActor) captureFinalCursor() {}

func (a *targetActor) finalCursor() (int64, bool) {
	if a == nil {
		return 0, false
	}
	a.cursorMu.Lock()
	defer a.cursorMu.Unlock()
	return a.stopCursor, a.stopCursorSet
}

func (a *targetActor) commitWithHooks(ctx context.Context, fn func(tx *gorm.DB, b *eventBatch) error, post commitPostHook) (commitResult, error) {
	return commitResult{}, errors.New("train: target actor commit is not implemented")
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
