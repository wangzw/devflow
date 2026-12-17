package reconcile

import (
	"context"
	"encoding/json"
	"runtime/debug"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

const (
	immediateWait           = 5 * time.Second
	immediateRefreshTimeout = time.Minute
	immediatePollInterval   = time.Minute

	waitRearmMovement = time.Millisecond
	waitMaxRearms     = 3
)

type immediateTaskState uint8

const (
	immediateWaiting immediateTaskState = iota
	immediateActive
)

type immediateTask struct {
	item      ledger.ItemID
	project   external.ProjectID
	waitUntil time.Time
	waitGen   uint64
	wake      chan struct{}
	state     immediateTaskState
	again     bool
}

type immediateWaitOutcome int

const (
	immediateWaitDue immediateWaitOutcome = iota
	immediateWaitReset
	immediateWaitCanceled
)

func newImmediateTask(item ledger.ItemID, project external.ProjectID, waitUntil time.Time) *immediateTask {
	return &immediateTask{
		item:      item,
		project:   project,
		waitUntil: waitUntil,
		state:     immediateWaiting,
		wake:      make(chan struct{}, 1),
	}
}

func wakeImmediateTask(task *immediateTask) {
	select {
	case task.wake <- struct{}{}:
	default:
	}
}

type immediateSeed struct {
	item    ledger.ItemID
	project external.ProjectID
}

// startImmediateWatch installs the ledger position read before the change
// subscription opened, then starts the watcher for completed tasks.
func (s *service) startImmediateWatch(ctx context.Context, clk clock.Clock, signals <-chan struct{}, base int64) {
	s.immMu.Lock()
	s.immSeq = base
	s.immReadFailed = false
	s.immFailedSeqKnown = false
	s.immNextReadAt = clk.Now().Add(immediatePollInterval)
	s.immMu.Unlock()
	s.wg.Add(1)
	go s.watchImmediate(ctx, signals)
}

// idleImmediate reports whether no immediate check is due, running, or waiting
// to run, and whether every ledger change has been read.
func (s *service) idleImmediate(lastSeq int64) bool {
	s.immMu.Lock()
	defer s.immMu.Unlock()
	now := s.now()
	if s.immReadFailed {
		if !s.immNextReadAt.IsZero() && !now.Before(s.immNextReadAt) {
			return false
		}
		if s.immFailedSeqKnown {
			if lastSeq > s.immFailedSeq {
				return false
			}
		} else if lastSeq > s.immSeq {
			return false
		}
	} else if lastSeq > s.immSeq {
		return false
	}
	for _, task := range s.immTasks {
		if task.state == immediateWaiting {
			if !task.waitUntil.After(now) {
				return false
			}
			continue
		}
		return false
	}
	return true
}

func (s *service) checkImmediate(ctx context.Context, r checkRequest) error {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	r.Rules, r.RulesProblem = s.rulesFile.current()
	return s.check(ctx, r)
}

func (s *service) watchImmediate(ctx context.Context, signals <-chan struct{}) {
	defer s.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		s.watchImmediateStep(ctx, signals)
	}
}

func (s *service) watchImmediateStep(ctx context.Context, signals <-chan struct{}) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.loggerOr().Error("reconcile: immediate watcher panicked",
				"panic", recovered, "stack", string(debug.Stack()))
		}
	}()
	s.immMu.Lock()
	deadline := s.immNextReadAt
	s.immMu.Unlock()
	if deadline.IsZero() {
		deadline = s.now().Add(immediatePollInterval)
	}
	if _, ok := s.waitForSignalOrDeadline(ctx, deadline, signals); !ok {
		return
	}
	s.readImmediateChanges(ctx)
}

func (s *service) waitForSignalOrDeadline(ctx context.Context, deadline time.Time, signals <-chan struct{}) (bool, bool) {
	rearms := 0
	for {
		if ctx.Err() != nil {
			return false, false
		}
		now := s.now()
		if !deadline.After(now) {
			return false, true
		}
		wait := deadline.Sub(now)
		if wait > immediatePollInterval {
			wait = immediatePollInterval
		}
		ch := s.clockAfter(wait)
		afterNow := s.now()
		if !deadline.After(afterNow) {
			return false, true
		}
		if afterNow.Sub(now) >= waitRearmMovement && rearms < waitMaxRearms {
			rearms++
			continue
		}
		select {
		case <-ctx.Done():
			return false, false
		case <-signals:
			return true, true
		case <-ch:
			return false, true
		}
	}
}

func (s *service) waitForClockDeadline(ctx context.Context, deadline time.Time, limit time.Duration) bool {
	rearms := 0
	for {
		if ctx.Err() != nil {
			return false
		}
		now := s.now()
		if !deadline.After(now) {
			return true
		}
		wait := deadline.Sub(now)
		if limit > 0 && wait > limit {
			wait = limit
		}
		ch := s.clockAfter(wait)
		afterNow := s.now()
		if !deadline.After(afterNow) {
			return true
		}
		if afterNow.Sub(now) >= waitRearmMovement && rearms < waitMaxRearms {
			rearms++
			continue
		}
		select {
		case <-ctx.Done():
			return false
		case <-ch:
			return true
		}
	}
}

func (s *service) readImmediateChanges(ctx context.Context) {
	s.immMu.Lock()
	pos := s.immSeq
	s.immMu.Unlock()

	var (
		startSeq   int64
		startKnown bool
		newPos     int64
		seeds      []immediateSeed
	)
	readErr := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		seq, err := s.ledger.LastSeq(tx)
		if err != nil {
			return err
		}
		startSeq = seq
		startKnown = true

		cursor := pos
		maxSeq := pos
		seen := make(map[ledger.ItemID]bool)
		for {
			batch, changesErr := s.ledger.Changes(tx, cursor, gatherChangePageSize)
			if changesErr != nil {
				return changesErr
			}
			if len(batch) == 0 {
				break
			}
			next := cursor
			for _, change := range batch {
				if change.Seq > next {
					next = change.Seq
				}
				seed, ok, seedErr := s.completedTaskChange(tx, change)
				if seedErr != nil {
					return seedErr
				}
				if ok && !seen[seed.item] {
					seen[seed.item] = true
					seeds = append(seeds, seed)
				}
			}
			if next > maxSeq {
				maxSeq = next
			}
			if next <= cursor {
				break
			}
			cursor = next
		}
		if startSeq > maxSeq {
			maxSeq = startSeq
		}
		newPos = maxSeq
		return nil
	})
	if ctx.Err() != nil {
		return
	}
	now := s.now()
	if readErr != nil {
		s.immMu.Lock()
		s.immReadFailed = true
		s.immFailedSeqKnown = startKnown
		if startKnown {
			s.immFailedSeq = startSeq
		}
		s.immNextReadAt = now.Add(immediatePollInterval)
		s.immMu.Unlock()
		s.loggerOr().Warn("reconcile: reading ledger changes failed", "error", readErr)
		return
	}

	var starts []*immediateTask
	s.immMu.Lock()
	s.immReadFailed = false
	s.immFailedSeqKnown = false
	s.immNextReadAt = now.Add(immediatePollInterval)
	if newPos > s.immSeq {
		s.immSeq = newPos
	}
	for _, seed := range seeds {
		if existing := s.immTasks[seed.item]; existing != nil {
			if existing.state == immediateWaiting {
				existing.waitUntil = now.Add(immediateWait)
				existing.waitGen++
				wakeImmediateTask(existing)
			} else {
				existing.again = true
			}
			continue
		}
		task := newImmediateTask(seed.item, seed.project, now.Add(immediateWait))
		s.immTasks[seed.item] = task
		starts = append(starts, task)
	}
	s.immMu.Unlock()

	for _, task := range starts {
		s.launchImmediateTask(ctx, task)
	}
}

func (s *service) completedTaskChange(tx *gorm.DB, change ledger.Change) (immediateSeed, bool, error) {
	if change.Kind != ledger.ChangeEvent || change.Item == 0 {
		return immediateSeed{}, false, nil
	}
	var data ledger.EventData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		s.loggerOr().Warn("reconcile: ignoring unreadable ledger change data", "seq", change.Seq, "error", err)
		return immediateSeed{}, false, nil
	}
	if data.Event != ledger.EventCompleted {
		return immediateSeed{}, false, nil
	}
	item, err := s.ledger.Get(tx, change.Item)
	if err != nil {
		if code, ok := apperr.CodeOf(err); ok && code == apperr.NotFound {
			return immediateSeed{}, false, nil
		}
		return immediateSeed{}, false, err
	}
	if item.Kind != ledger.KindTask {
		return immediateSeed{}, false, nil
	}
	project := change.Project
	if project == 0 {
		project = item.Project
	}
	return immediateSeed{item: change.Item, project: project}, true, nil
}

func (s *service) launchImmediateTask(ctx context.Context, task *immediateTask) {
	s.mu.Lock()
	if !s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go s.runImmediateTask(ctx, task)
}

func (s *service) waitForImmediateTask(ctx context.Context, task *immediateTask) bool {
	for {
		s.immMu.Lock()
		deadline := task.waitUntil
		gen := task.waitGen
		s.immMu.Unlock()
		outcome := s.waitForTaskDeadline(ctx, task, gen, deadline)
		if outcome == immediateWaitCanceled {
			return false
		}
		if outcome == immediateWaitReset {
			continue
		}
		s.immMu.Lock()
		current := s.immTasks[task.item]
		if current != task {
			s.immMu.Unlock()
			return false
		}
		if task.waitGen != gen {
			s.immMu.Unlock()
			continue
		}
		task.state = immediateActive
		s.immMu.Unlock()
		return true
	}
}

func (s *service) waitForTaskDeadline(ctx context.Context, task *immediateTask, gen uint64, deadline time.Time) immediateWaitOutcome {
	rearms := 0
	for {
		if ctx.Err() != nil {
			return immediateWaitCanceled
		}
		s.immMu.Lock()
		changed := task.waitGen != gen
		wake := task.wake
		s.immMu.Unlock()
		if changed {
			return immediateWaitReset
		}
		now := s.now()
		if !deadline.After(now) {
			return immediateWaitDue
		}
		wait := deadline.Sub(now)
		if wait > immediateWait {
			wait = immediateWait
		}
		ch := s.clockAfter(wait)
		afterNow := s.now()
		if !deadline.After(afterNow) {
			return immediateWaitDue
		}
		if afterNow.Sub(now) >= waitRearmMovement && rearms < waitMaxRearms {
			rearms++
			continue
		}
		select {
		case <-ctx.Done():
			return immediateWaitCanceled
		case <-wake:
			return immediateWaitReset
		case <-ch:
			s.immMu.Lock()
			same := task.waitGen == gen && s.immTasks[task.item] == task
			s.immMu.Unlock()
			if !same {
				return immediateWaitReset
			}
			return immediateWaitDue
		}
	}
}

func (s *service) runImmediateTask(ctx context.Context, task *immediateTask) {
	defer s.wg.Done()
	defer func() {
		if recovered := recover(); recovered != nil {
			s.loggerOr().Error("reconcile: immediate check panicked",
				"project", task.project, "item", task.item,
				"panic", recovered, "stack", string(debug.Stack()))
		}
	}()
	defer s.finishImmediateTask(ctx, task.item)

	if !s.waitForImmediateTask(ctx, task) {
		return
	}
	notBefore := s.now()

	if err := s.refreshObservation(ctx, task.project); err != nil && ctx.Err() == nil {
		s.loggerOr().Warn("reconcile: immediate observation failed",
			"project", task.project, "item", task.item, "error", err)
	}
	if ctx.Err() != nil {
		return
	}
	started := s.now()
	now, err := s.beat(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.loggerOr().Error("reconcile: immediate run beat failed",
				"project", task.project, "item", task.item, "error", err)
		}
		s.loggerOr().Info("reconcile: immediate check finished",
			"project", task.project, "item", task.item,
			"duration", s.now().Sub(started), "error", err)
		return
	}
	checkErr := s.checkImmediate(ctx, checkRequest{
		Project:   task.project,
		Now:       now,
		Task:      task.item,
		NotBefore: notBefore,
	})
	if checkErr != nil && ctx.Err() == nil {
		s.loggerOr().Error("reconcile: immediate check failed",
			"project", task.project, "item", task.item, "error", checkErr)
	}
	attributes := []any{
		"project", task.project, "item", task.item,
		"duration", s.now().Sub(started),
	}
	if checkErr != nil {
		attributes = append(attributes, "error", checkErr)
	}
	s.loggerOr().Info("reconcile: immediate check finished", attributes...)
}

func (s *service) finishImmediateTask(ctx context.Context, item ledger.ItemID) {
	s.immMu.Lock()
	task := s.immTasks[item]
	var rescheduled *immediateTask
	if task != nil {
		retry := task.again
		delete(s.immTasks, item)
		if retry && ctx.Err() == nil {
			if existing := s.immTasks[item]; existing != nil {
				existing.again = true
			} else {
				rescheduled = newImmediateTask(item, task.project, s.now().Add(immediateWait))
				s.immTasks[item] = rescheduled
			}
		}
	}
	s.immMu.Unlock()
	if rescheduled != nil {
		s.launchImmediateTask(ctx, rescheduled)
	}
}

func (s *service) refreshObservation(ctx context.Context, project external.ProjectID) error {
	refreshCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	deadline := s.now().Add(immediateRefreshTimeout)
	timerDone := make(chan struct{})
	go func() {
		defer close(timerDone)
		defer func() {
			if recovered := recover(); recovered != nil {
				s.loggerOr().Error("reconcile: immediate Refresh timer panicked",
					"project", project, "panic", recovered, "stack", string(debug.Stack()))
				cancel()
			}
		}()
		if s.waitForClockDeadline(refreshCtx, deadline, immediateRefreshTimeout) {
			cancel()
		}
	}()

	err := s.external.Refresh(refreshCtx, project)
	cancel()
	<-timerDone
	return err
}

func (s *service) clockAfter(d time.Duration) <-chan time.Time {
	if s.clock != nil {
		return s.clock.After(d)
	}
	return clock.Real().After(d)
}
