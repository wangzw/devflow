package external

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	defaultObservationSlots = 4
	lowQuotaIntervalFactor  = 5
)

type schedulerState int

const (
	schedulerIdle schedulerState = iota
	schedulerStarting
	schedulerStarted
	schedulerStopped
)

type roundTrigger int

const (
	triggerScheduled roundTrigger = iota
	triggerObserved
	triggerRefreshed
)

func strongerTrigger(a, b roundTrigger) roundTrigger {
	if b > a {
		return b
	}
	return a
}

// roundOutcome is the result of one observation round handed to callers
// waiting for it.
type roundOutcome struct {
	Failed  map[Source]string
	Err     error
	Stopped bool
}

// roundWait is one caller waiting for a round; outcome is buffered so delivery
// never blocks the round.
type roundWait struct {
	ctx     context.Context
	outcome chan roundOutcome
	done    bool
}

func newRoundWait(ctx context.Context) *roundWait {
	return &roundWait{ctx: ctx, outcome: make(chan roundOutcome, 1)}
}

func (w *roundWait) active() bool {
	return w.ctx.Err() == nil
}

func (w *roundWait) deliver(outcome roundOutcome) {
	if w.done {
		return
	}
	w.done = true
	w.outcome <- outcome
}

// projectWorker holds one project's executor and the coordination state for
// its rounds: what caused the pending round, callers waiting for one, and when
// GitHub was last read.
type projectWorker struct {
	id       ProjectID
	loop     *worker.Loop
	stopping <-chan struct{}

	mu             sync.Mutex
	arming         bool
	reading        bool
	armingTrigger  roundTrigger
	pendingTrigger roundTrigger
	waiting        []*roundWait
	inRound        []*roundWait
	lastGitHub     time.Time
	stopped        bool
}

type scheduler struct {
	startMu        sync.Mutex
	mu             sync.Mutex
	state          schedulerState
	ctx            context.Context
	cancel         context.CancelFunc
	workers        map[ProjectID]*projectWorker
	pendingObserve map[ProjectID]struct{}
	slots          chan struct{}
	stopping       chan struct{}
	stopDone       chan struct{}
	stopOnce       sync.Once
}

func newScheduler() scheduler {
	return scheduler{
		stopping: make(chan struct{}),
		stopDone: make(chan struct{}),
	}
}

func moduleLogger(reg *core.Registry) (*slog.Logger, error) {
	logger, err := speedlog.NamedFor(reg, ModuleName)
	if err == nil {
		return logger, nil
	}
	if errors.Is(err, core.ErrMissingProvider) {
		return speedlog.Default(), nil
	}
	return nil, err
}

func (m *module) startScheduler(ctx context.Context, reg *core.Registry) error {
	m.sched.startMu.Lock()
	defer m.sched.startMu.Unlock()

	logger, err := moduleLogger(reg)
	if err != nil {
		return err
	}

	m.sched.mu.Lock()
	switch m.sched.state {
	case schedulerStopped, schedulerStarting, schedulerStarted:
		m.sched.mu.Unlock()
		return nil
	}
	m.sched.state = schedulerStarting
	m.sched.pendingObserve = make(map[ProjectID]struct{})
	m.sched.mu.Unlock()

	var projects []Project
	err = dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		if clearErr := m.clearReads(tx); clearErr != nil {
			return clearErr
		}
		list, listErr := m.List(tx)
		if listErr != nil {
			return listErr
		}
		now := m.clock.Now()
		if baselineErr := ensureCIBaselines(tx, list, now, logger); baselineErr != nil {
			return baselineErr
		}
		projects = list
		return nil
	})
	if err != nil {
		m.sched.mu.Lock()
		if m.sched.state == schedulerStarting {
			m.sched.state = schedulerIdle
			m.sched.pendingObserve = nil
		}
		m.sched.mu.Unlock()
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	runCtx = speedlog.WithLogger(runCtx, logger)

	m.sched.mu.Lock()
	if m.sched.state == schedulerStopped {
		m.sched.mu.Unlock()
		cancel()
		return nil
	}
	m.sched.state = schedulerStarted
	m.sched.ctx = runCtx
	m.sched.cancel = cancel
	if m.sched.workers == nil {
		m.sched.workers = make(map[ProjectID]*projectWorker)
	}
	m.sched.slots = make(chan struct{}, m.slots)

	pending := m.sched.pendingObserve
	m.sched.pendingObserve = nil
	for _, project := range projects {
		trigger := triggerScheduled
		if _, observed := pending[project.ID]; observed {
			trigger = triggerObserved
			delete(pending, project.ID)
		}
		if _, exists := m.sched.workers[project.ID]; exists {
			continue
		}
		m.startWorkerLocked(project.ID, trigger)
	}
	for id := range pending {
		m.startWorkerLocked(id, triggerObserved)
	}
	m.sched.mu.Unlock()
	return nil
}

func (m *module) startWorkerLocked(id ProjectID, trigger roundTrigger) *projectWorker {
	w := m.newProjectWorker(id)
	w.pendingTrigger = trigger
	m.sched.workers[id] = w
	w.loop.Start(m.sched.ctx)
	return w
}

func (m *module) newProjectWorker(id ProjectID) *projectWorker {
	w := &projectWorker{id: id, stopping: m.sched.stopping}
	w.loop = worker.New(m.clock, worker.Options{
		Name:       fmt.Sprintf("external-observe-%d", id),
		Every:      m.pollInterval,
		MinBackoff: 0,
		MaxBackoff: 0,
	}, func(ctx context.Context) error {
		return m.runProjectRound(ctx, w)
	})
	return w
}

func (m *module) observe(id ProjectID) {
	m.sched.mu.Lock()
	switch m.sched.state {
	case schedulerStarting:
		m.sched.pendingObserve[id] = struct{}{}
		m.sched.mu.Unlock()
		return
	case schedulerIdle, schedulerStopped:
		m.sched.mu.Unlock()
		return
	}
	if w := m.sched.workers[id]; w != nil {
		w.requestWake(triggerObserved)
	} else {
		m.startWorkerLocked(id, triggerObserved)
	}
	m.sched.mu.Unlock()
}

func (m *module) stopScheduler() {
	m.sched.startMu.Lock()
	defer m.sched.startMu.Unlock()

	m.sched.mu.Lock()
	stopping := m.sched.stopping
	done := m.sched.stopDone
	m.sched.mu.Unlock()

	m.sched.stopOnce.Do(func() {
		m.sched.mu.Lock()
		m.sched.state = schedulerStopped
		m.sched.pendingObserve = nil
		cancel := m.sched.cancel
		workers := make([]*projectWorker, 0, len(m.sched.workers))
		for _, w := range m.sched.workers {
			workers = append(workers, w)
		}
		m.sched.mu.Unlock()

		close(stopping)
		if cancel != nil {
			cancel()
		}
		for _, w := range workers {
			w.signalStop()
		}
		for _, w := range workers {
			w.waitStop()
		}
		close(done)
	})
	<-done
}

// Idle reports whether every project executor has no work that can run now.
func (m *module) Idle() bool {
	m.sched.mu.Lock()
	state := m.sched.state
	schedCtx := m.sched.ctx
	workers := make([]*projectWorker, 0, len(m.sched.workers))
	for _, w := range m.sched.workers {
		workers = append(workers, w)
	}
	m.sched.mu.Unlock()
	if state == schedulerStarting {
		return false
	}
	if schedCtx != nil && schedCtx.Err() != nil {
		for _, w := range workers {
			if !w.loop.Idle() {
				return false
			}
		}
		return true
	}
	for _, w := range workers {
		if !w.idle() {
			return false
		}
	}
	return true
}

func (w *projectWorker) idle() bool {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return true
	}
	busy := w.pendingTrigger != triggerScheduled || len(w.waiting) > 0 || len(w.inRound) > 0
	w.mu.Unlock()
	if busy {
		return false
	}
	return w.loop.Idle()
}

func (w *projectWorker) requestWake(trigger roundTrigger) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requestWakeLocked(trigger)
}

func (w *projectWorker) requestWakeLocked(trigger roundTrigger) {
	if w.stopped {
		return
	}
	if w.arming && !w.reading {
		w.armingTrigger = strongerTrigger(w.armingTrigger, trigger)
		return
	}
	w.pendingTrigger = strongerTrigger(w.pendingTrigger, trigger)
	w.loop.Wake()
}

// reserveRefresh registers a caller waiting for the next round that starts
// reading after this call. It returns nil when observation is not running.
func (m *module) reserveRefresh(ctx context.Context, id ProjectID) *roundWait {
	m.sched.mu.Lock()
	if m.sched.state != schedulerStarted || m.sched.ctx.Err() != nil {
		m.sched.mu.Unlock()
		return nil
	}
	w := m.sched.workers[id]
	if w == nil {
		w = m.newProjectWorker(id)
		w.pendingTrigger = triggerRefreshed
		wait := newRoundWait(ctx)
		w.mu.Lock()
		w.waiting = append(w.waiting, wait)
		w.mu.Unlock()
		m.sched.workers[id] = w
		m.sched.mu.Unlock()
		w.loop.Start(m.sched.ctx)
		return wait
	}
	m.sched.mu.Unlock()

	wait := newRoundWait(ctx)
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return nil
	}
	w.waiting = append(w.waiting, wait)
	switch {
	case w.arming && !w.reading:
		w.mu.Unlock()
		return wait
	case w.reading:
		w.requestWakeLocked(triggerRefreshed)
		w.mu.Unlock()
		return wait
	}
	w.mu.Unlock()
	return w.waitForRoundStart(wait)
}

// waitForRoundStart waits until the newly queued waiter is either taken by a
// starting round or is known to need a wake.
func (w *projectWorker) waitForRoundStart(wait *roundWait) *roundWait {
	for {
		w.mu.Lock()
		if w.stopped || wait.done {
			if w.stopped && !wait.done {
				wait.deliver(roundOutcome{Stopped: true})
			}
			w.mu.Unlock()
			return wait
		}
		if !w.ownsWaitLocked(wait) {
			w.mu.Unlock()
			return wait
		}
		if w.arming && !w.reading {
			w.mu.Unlock()
			return wait
		}
		if w.reading {
			w.requestWakeLocked(triggerRefreshed)
			w.mu.Unlock()
			return wait
		}
		if w.loop.Idle() {
			w.requestWakeLocked(triggerRefreshed)
			w.mu.Unlock()
			return wait
		}
		w.mu.Unlock()
		runtime.Gosched()
	}
}

func (w *projectWorker) ownsWaitLocked(target *roundWait) bool {
	for _, wait := range w.waiting {
		if wait == target {
			return true
		}
	}
	return false
}

func (m *module) acquireSlot(ctx context.Context) error {
	select {
	case m.sched.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *module) releaseSlot() {
	<-m.sched.slots
}

func (m *module) runProjectRound(ctx context.Context, w *projectWorker) error {
	w.mu.Lock()
	if w.stopped || w.isStopping() {
		w.mu.Unlock()
		return nil
	}
	w.arming = true
	w.armingTrigger = w.pendingTrigger
	w.pendingTrigger = triggerScheduled
	w.mu.Unlock()

	if err := m.acquireSlot(ctx); err != nil {
		w.mu.Lock()
		w.arming = false
		w.armingTrigger = triggerScheduled
		if ctx.Err() != nil {
			w.pendingTrigger = triggerScheduled
			for _, wait := range w.waiting {
				wait.deliver(roundOutcome{Stopped: true})
			}
			w.waiting = nil
		}
		w.mu.Unlock()
		return err
	}
	defer m.releaseSlot()

	w.mu.Lock()
	w.arming = false
	if w.stopped || w.isStopping() {
		w.armingTrigger = triggerScheduled
		w.mu.Unlock()
		return nil
	}
	startedAt := m.clock.Now()
	w.reading = true
	trigger := w.armingTrigger
	w.armingTrigger = triggerScheduled
	waiting := w.waiting
	w.waiting = nil
	w.inRound = waiting[:0]
	for _, wait := range waiting {
		if wait.active() {
			w.inRound = append(w.inRound, wait)
		}
	}
	options := roundOptions{Scheduled: trigger != triggerRefreshed}
	if trigger == triggerScheduled {
		if _, low := m.gh.Low(); low && !w.lastGitHub.IsZero() &&
			!startedAt.Before(w.lastGitHub) &&
			startedAt.Sub(w.lastGitHub) < time.Duration(lowQuotaIntervalFactor)*m.pollInterval {
			options.Skip = map[Source]bool{SourceGitHub: true}
		}
	}
	if options.Skip == nil || !options.Skip[SourceGitHub] {
		w.lastGitHub = startedAt
	}
	w.mu.Unlock()

	failed, err := m.runRound(ctx, w.id, options)

	outcome := roundOutcome{Failed: failed, Err: err}
	w.mu.Lock()
	w.reading = false
	if w.isStopping() || ctx.Err() != nil {
		w.pendingTrigger = triggerScheduled
		outcome = roundOutcome{Stopped: true}
		for _, wait := range w.waiting {
			wait.deliver(outcome)
		}
		w.waiting = nil
		for _, wait := range w.inRound {
			wait.deliver(outcome)
		}
		w.inRound = nil
		w.mu.Unlock()
		return err
	}
	for _, wait := range w.inRound {
		wait.deliver(outcome)
	}
	w.inRound = nil
	w.mu.Unlock()
	return err
}

func (w *projectWorker) isStopping() bool {
	select {
	case <-w.stopping:
		return true
	default:
		return false
	}
}

func (w *projectWorker) signalStop() {
	w.mu.Lock()
	w.stopped = true
	waiters := append(w.waiting, w.inRound...)
	w.waiting = nil
	w.inRound = nil
	for _, wait := range waiters {
		wait.deliver(roundOutcome{Stopped: true})
	}
	w.mu.Unlock()
}

func (w *projectWorker) waitStop() {
	w.loop.Stop()
}

func (m *module) currentSchedulerState() schedulerState {
	m.sched.mu.Lock()
	defer m.sched.mu.Unlock()
	return m.sched.state
}

func (m *module) schedulerContext() context.Context {
	m.sched.mu.Lock()
	defer m.sched.mu.Unlock()
	return m.sched.ctx
}
