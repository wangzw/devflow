package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	beatWorkerName      = "reconcile-beat"
	scheduledWorkerName = "reconcile-scheduled"

	aliveIdleIntervals = 3
)

// beat records that the service is running. It reads the clock after taking
// the write lock so the returned time is the same for the whole check.
func (s *service) beat(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
		now = s.now()
		var prev positionRow
		err := tx.
			Where("name = ? AND project_id = ?", positionNameAlive, 0).
			Take(&prev).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return writeAlive(tx, now)
		}
		if err != nil {
			return err
		}
		if prev.At != nil && !prev.At.IsZero() {
			recorded := *prev.At
			switch {
			case recorded.After(now):
				if err := rollbackFutureRecords(tx, now); err != nil {
					return err
				}
			case now.Sub(recorded) > aliveIdleIntervals*s.interval:
				if err := tx.Create(&gapRow{From: recorded, To: now}).Error; err != nil {
					return err
				}
			}
		}
		return writeAlive(tx, now)
	})
	if err != nil {
		return time.Time{}, err
	}
	return now, nil
}

func writeAlive(tx *gorm.DB, at time.Time) error {
	row := positionRow{Name: positionNameAlive, ProjectID: 0, At: &at}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}, {Name: "project_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"at"}),
	}).Create(&row).Error
}

// rollbackFutureRecords withdraws records written with a clock that ran ahead
// before being set back, so they cannot freeze checks until the old future.
func rollbackFutureRecords(tx *gorm.DB, now time.Time) error {
	if err := tx.Where(`"from" > ?`, now).Delete(&gapRow{}).Error; err != nil {
		return err
	}
	if err := tx.Model(&gapRow{}).Where(`"to" > ?`, now).Update("to", now).Error; err != nil {
		return err
	}
	if err := tx.Model(&anomalyRow{}).
		Where("cleared_at IS NULL AND since > ?", now).
		Update("since", now).Error; err != nil {
		return err
	}
	return tx.Model(&anomalyRow{}).
		Where("dismissed_at IS NOT NULL AND dismissed_at > ?", now).
		Update("dismissed_at", now).Error
}

func (s *service) runBeat(ctx context.Context) error {
	_, err := s.beat(ctx)
	return err
}

func (s *service) runScheduled(ctx context.Context) (err error) {
	started := s.now()
	defer func() {
		attributes := []any{"duration", s.now().Sub(started)}
		if err != nil {
			attributes = append(attributes, "error", err)
		}
		s.loggerOr().Info("reconcile: scheduled round finished", attributes...)
	}()
	now, err := s.beat(ctx)
	if err != nil {
		return err
	}
	rules, problem := s.refreshRules()
	var projects []external.Project
	err = dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		var listErr error
		projects, listErr = s.external.List(tx)
		return listErr
	})
	if err != nil {
		return err
	}
	if len(projects) == 0 {
		if baselineErr := s.recordEmptyContentBaseline(ctx, now, rules); baselineErr != nil {
			return baselineErr
		}
		if baselineErr := s.recordEmptyLimitsBaseline(ctx, now, rules); baselineErr != nil {
			return baselineErr
		}
	}
	var errs []error
	for _, project := range projects {
		if ctxErr := ctx.Err(); ctxErr != nil {
			errs = append(errs, ctxErr)
			break
		}
		checkErr := s.checkScheduledProject(ctx, project, now, rules, problem)
		if checkErr != nil {
			errs = append(errs, checkErr)
			if ctx.Err() != nil {
				break
			}
		}
	}
	err = errors.Join(errs...)
	return err
}

// recordEmptyContentBaseline writes the first content baseline as zero when a
// scheduled round has no registered projects, so later events are still checked.
func (s *service) recordEmptyContentBaseline(ctx context.Context, now time.Time, r *rules.Rules) error {
	return s.recordEmptyBaseline(ctx, now, positionNameContent, r != nil && r.Content != nil)
}

func (s *service) recordEmptyBaseline(ctx context.Context, now time.Time, name string, enabled bool) error {
	if !enabled {
		return nil
	}
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	return dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
		rolledBack, err := checkRolledBack(tx, now)
		if err != nil || rolledBack {
			return err
		}
		return writePositionBaseline(tx, name, 0)
	})
}

func (s *service) checkScheduledProject(ctx context.Context, project external.Project, now time.Time, rules *rules.Rules, problem string) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			stack := debug.Stack()
			s.loggerOr().Error("reconcile: scheduled check panicked",
				"project", project.ID, "project_name", project.Name,
				"panic", recovered, "stack", string(stack))
			err = fmt.Errorf("reconcile: project %d (%s): check panicked: %v", project.ID, project.Name, recovered)
		}
	}()
	err = s.checkScheduled(ctx, checkRequest{
		Project:      project.ID,
		Now:          now,
		Rules:        rules,
		RulesProblem: problem,
	})
	if err != nil {
		err = fmt.Errorf("reconcile: project %d (%s): %w", project.ID, project.Name, err)
	}
	return err
}

func (s *service) refreshRules() (*rules.Rules, string) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	return s.rulesFile.refresh()
}

func (s *service) checkScheduled(ctx context.Context, r checkRequest) error {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	return s.check(ctx, r)
}

// Start reads the starting ledger position before subscribing so completions after the listener opens are not missed.
func (s *service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.startCalled {
		panic("reconcile: Start called more than once")
	}
	s.startCalled = true
	if s.stopped {
		return nil
	}
	clk := s.clock
	if clk == nil {
		clk = clock.Real()
		s.clock = clk
	}
	base, err := s.readLastSeq(ctx)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	signals := s.ledger.Subscribe()

	s.beatLoop = worker.New(clk, worker.Options{
		Name:  beatWorkerName,
		Every: s.interval,
	}, s.runBeat)
	s.scheduledLoop = worker.New(clk, worker.Options{
		Name:  scheduledWorkerName,
		Every: s.interval,
	}, s.runScheduled)

	s.started = true
	loopCtx := speedlog.WithLogger(runCtx, s.loggerOr())
	s.startImmediateWatch(loopCtx, clk, signals, base)
	s.beatLoop.Start(loopCtx)
	s.scheduledLoop.Start(loopCtx)
	return nil
}

func (s *service) Stop() {
	s.mu.Lock()
	s.stopped = true
	cancel := s.cancel
	beats := s.beatLoop
	scheduled := s.scheduledLoop
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if beats != nil {
		beats.Stop()
	}
	if scheduled != nil {
		scheduled.Stop()
	}
	s.wg.Wait()
}

// Idle checks the upstream change position first, then immediate checks, then
// both loops, so work moving between those stages is not missed.
func (s *service) Idle() bool {
	s.mu.Lock()
	started, stopped := s.started, s.stopped
	beats, scheduled := s.beatLoop, s.scheduledLoop
	s.mu.Unlock()
	if !started || stopped {
		return true
	}

	var lastSeq int64
	err := dbtx.Read(context.Background(), s.db, func(tx *gorm.DB) error {
		var seqErr error
		lastSeq, seqErr = s.ledger.LastSeq(tx)
		return seqErr
	})
	if err != nil {
		return false
	}

	if !s.idleImmediate(lastSeq) {
		return false
	}
	if beats != nil && !beats.Idle() {
		return false
	}
	if scheduled != nil && !scheduled.Idle() {
		return false
	}
	return true
}

func (s *service) readLastSeq(ctx context.Context) (int64, error) {
	var seq int64
	err := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		var seqErr error
		seq, seqErr = s.ledger.LastSeq(tx)
		return seqErr
	})
	return seq, err
}

func (s *service) now() time.Time {
	if s.clock != nil {
		return s.clock.Now()
	}
	return clock.Real().Now()
}

func (s *service) loggerOr() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default().With("module", ModuleName)
}
