package train

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
)

const cleanupBatchSize = 1000

type cleanupLoop struct {
	db               *gorm.DB
	repo             string
	clock            clock.Clock
	logger           *slog.Logger
	historyRetention time.Duration
	eventRetention   time.Duration
	interval         time.Duration

	controlMu sync.Mutex
	roundMu   sync.Mutex
	mu        sync.Mutex
	started   bool
	cancel    context.CancelFunc
	done      chan struct{}
	roundDone chan struct{}
}

type cleanupStats struct {
	segments      int64
	actions       int64
	events        int64
	submitWindows int64
	batches       int
	maxBatch      int
}

type cleanupDelete struct {
	name  string
	table string
	where string
	args  []any
}

func newCleanupLoop(s *Service) *cleanupLoop {
	loop := &cleanupLoop{
		clock:            clock.Real(),
		logger:           slog.Default(),
		historyRetention: defaultHistoryRetention,
		eventRetention:   defaultEventRetention,
		interval:         defaultCleanupInterval,
	}
	if s == nil {
		return loop
	}
	loop.db = s.db
	loop.repo = s.repoKey()
	if s.clock != nil {
		loop.clock = s.clock
	}
	if s.logger != nil {
		loop.logger = s.logger
	}
	if s.cfg.HistoryRetention > 0 {
		loop.historyRetention = s.cfg.HistoryRetention
	}
	if s.cfg.EventRetention > 0 {
		loop.eventRetention = s.cfg.EventRetention
	}
	if s.cfg.CleanupInterval > 0 {
		loop.interval = s.cfg.CleanupInterval
	}
	return loop
}

func (l *cleanupLoop) Start(ctx context.Context) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	l.controlMu.Lock()
	defer l.controlMu.Unlock()

	l.mu.Lock()
	if l.started {
		l.mu.Unlock()
		return nil
	}
	if l.db == nil {
		l.mu.Unlock()
		return errors.New("train: cleanup database is not configured")
	}
	if l.repo == "" {
		l.mu.Unlock()
		return errors.New("train: cleanup project scope is not configured")
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	l.started = true
	l.cancel = cancel
	l.done = done
	l.mu.Unlock()

	go func() {
		defer close(done)
		l.loop(runCtx)
	}()
	return nil
}

func (l *cleanupLoop) Stop(ctx context.Context) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	l.controlMu.Lock()
	defer l.controlMu.Unlock()

	l.mu.Lock()
	if !l.started {
		l.mu.Unlock()
		return nil
	}
	cancel := l.cancel
	done := l.done
	l.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	l.mu.Lock()
	if l.done == done {
		l.started = false
		l.cancel = nil
		l.done = nil
	}
	l.mu.Unlock()
	return nil
}

func (l *cleanupLoop) WaitIdle(ctx context.Context) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		l.mu.Lock()
		done := l.roundDone
		l.mu.Unlock()
		if done == nil {
			return nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (l *cleanupLoop) loop(ctx context.Context) {
	interval := l.interval
	if interval <= 0 {
		interval = defaultCleanupInterval
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.clock.After(interval):
		}
		if ctx.Err() != nil {
			return
		}
		_ = l.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
	}
}

func (l *cleanupLoop) runOnce(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	l.roundMu.Lock()
	defer l.roundMu.Unlock()

	done := make(chan struct{})
	l.mu.Lock()
	l.roundDone = done
	l.mu.Unlock()
	_, err := l.runRound(ctx)
	l.mu.Lock()
	l.roundDone = nil
	l.mu.Unlock()
	close(done)

	if err == nil {
		return nil
	}
	if ctx.Err() == nil && l.logger != nil {
		l.logger.Error("train retention cleanup failed", "error", err)
	}
	return err
}

// runRound deletes expired history only for the loop's project repo key.
// Every select, delete and cleaned_event_id update carries the project
// predicate so Services sharing one database never remove each other's rows.
func (l *cleanupLoop) runRound(ctx context.Context) (cleanupStats, error) {
	var stats cleanupStats
	if l == nil || l.db == nil {
		return stats, errors.New("train: cleanup database is not configured")
	}
	if l.repo == "" {
		return stats, errors.New("train: cleanup project scope is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}

	var now time.Time
	if l.clock != nil {
		now = l.clock.Now().UTC()
	} else {
		now = time.Now().UTC()
	}
	historyCutoff := now.Add(-l.historyRetention)
	eventCutoff := now.Add(-l.eventRetention)
	steps := []cleanupDelete{
		{
			name:  "segments",
			table: "train_segments",
			where: "repo = ? AND state IN ? AND ended IS NOT NULL AND ended < ?",
			args:  []any{l.repo, []string{"landed", "voided"}, historyCutoff},
		},
		{
			name:  "actions",
			table: "train_actions",
			where: "repo = ? AND status IN ? AND finished IS NOT NULL AND finished < ?",
			args:  []any{l.repo, []string{"done", "failed"}, historyCutoff},
		},
		{
			name:  "events",
			table: "train_events",
			where: "repo = ? AND at < ?",
			args:  []any{l.repo, eventCutoff},
		},
		{
			name:  "submit_windows",
			table: "train_submit_windows",
			where: "repo = ? AND state = 'ended' AND ended_at IS NOT NULL AND ended_at < ?",
			args:  []any{l.repo, eventCutoff},
		},
	}

	for _, step := range steps {
		var (
			deleted  int64
			batches  int
			maxBatch int
			err      error
		)
		if step.name == "events" {
			deleted, batches, maxBatch, err = l.deleteEventsInBatches(ctx, step.where, step.args...)
		} else {
			deleted, batches, maxBatch, err = l.deleteInBatches(ctx, step.table, step.where, step.args...)
		}
		if err != nil {
			return stats, fmt.Errorf("delete expired %s: %w", step.name, err)
		}
		switch step.name {
		case "segments":
			stats.segments = deleted
		case "actions":
			stats.actions = deleted
		case "events":
			stats.events = deleted
		case "submit_windows":
			stats.submitWindows = deleted
		}
		stats.batches += batches
		if maxBatch > stats.maxBatch {
			stats.maxBatch = maxBatch
		}
	}
	return stats, nil
}

func (l *cleanupLoop) deleteInBatches(ctx context.Context, table, where string, args ...any) (int64, int, int, error) {
	var deleted int64
	var batches int
	var maxBatch int
	for {
		if err := ctx.Err(); err != nil {
			return deleted, batches, maxBatch, err
		}
		var ids []int64
		err := l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var preserve []int64
			if table == "train_actions" {
				var preserveErr error
				preserve, preserveErr = branchProtectedActionIDsToPreserve(tx, l.repo)
				if preserveErr != nil {
					return preserveErr
				}
			}
			selected, err := selectCleanupIDs(tx, table, where, preserve, args...)
			if err != nil {
				return err
			}
			ids = selected
			if len(ids) == 0 {
				return nil
			}
			return deleteCleanupRows(tx, table, l.repo, ids)
		})
		if err != nil {
			return deleted, batches, maxBatch, err
		}
		if len(ids) == 0 {
			return deleted, batches, maxBatch, nil
		}
		deleted += int64(len(ids))
		batches++
		if len(ids) > maxBatch {
			maxBatch = len(ids)
		}
		if len(ids) < cleanupBatchSize {
			return deleted, batches, maxBatch, nil
		}
	}
}

type cleanupEventRef struct {
	ID     int64  `gorm:"column:id"`
	Repo   string `gorm:"column:repo"`
	Target string `gorm:"column:target"`
}

type cleanupTargetKey struct {
	repo   string
	target string
}

func (l *cleanupLoop) deleteEventsInBatches(ctx context.Context, where string, args ...any) (int64, int, int, error) {
	var deleted int64
	var batches int
	var maxBatch int
	for {
		if err := ctx.Err(); err != nil {
			return deleted, batches, maxBatch, err
		}
		var rows []cleanupEventRef
		err := l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Table("train_events").
				Select("id, repo, target").
				Where(where, args...).
				Order("id ASC").
				Limit(cleanupBatchSize).
				Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) == 0 {
				return nil
			}
			ids := make([]int64, 0, len(rows))
			maxima := make(map[cleanupTargetKey]int64)
			for _, row := range rows {
				if row.Repo != l.repo {
					return fmt.Errorf("train: cleanup selected event %d outside project repo %q", row.ID, l.repo)
				}
				ids = append(ids, row.ID)
				key := cleanupTargetKey{repo: row.Repo, target: row.Target}
				if row.ID > maxima[key] {
					maxima[key] = row.ID
				}
			}
			if err := tx.Exec("DELETE FROM train_events WHERE repo = ? AND id IN ?", l.repo, ids).Error; err != nil {
				return err
			}
			keys := make([]cleanupTargetKey, 0, len(maxima))
			for key := range maxima {
				keys = append(keys, key)
			}
			sort.Slice(keys, func(i, j int) bool {
				if keys[i].repo != keys[j].repo {
					return keys[i].repo < keys[j].repo
				}
				return keys[i].target < keys[j].target
			})
			for _, key := range keys {
				if err := tx.Exec(
					"UPDATE train_targets SET cleaned_event_id = MAX(cleaned_event_id, ?) WHERE repo = ? AND target = ?",
					maxima[key], key.repo, key.target,
				).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return deleted, batches, maxBatch, err
		}
		if len(rows) == 0 {
			return deleted, batches, maxBatch, nil
		}
		deleted += int64(len(rows))
		batches++
		if len(rows) > maxBatch {
			maxBatch = len(rows)
		}
		if len(rows) < cleanupBatchSize {
			return deleted, batches, maxBatch, nil
		}
	}
}

func deleteCleanupRows(tx *gorm.DB, table, repo string, ids []int64) error {
	switch table {
	case "train_segments":
		return tx.Exec("DELETE FROM train_segments WHERE repo = ? AND id IN ?", repo, ids).Error
	case "train_actions":
		return tx.Exec("DELETE FROM train_actions WHERE repo = ? AND id IN ?", repo, ids).Error
	case "train_submit_windows":
		return tx.Exec("DELETE FROM train_submit_windows WHERE repo = ? AND id IN ?", repo, ids).Error
	default:
		return fmt.Errorf("train: unsupported cleanup table %q", table)
	}
}

func selectCleanupIDs(tx *gorm.DB, table, where string, exclude []int64, args ...any) ([]int64, error) {
	query := tx.Table(table).Where(where, args...)
	if len(exclude) > 0 {
		query = query.Where("id NOT IN ?", exclude)
	}
	var ids []int64
	err := query.
		Order("id ASC").
		Limit(cleanupBatchSize).
		Pluck("id", &ids).Error
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// branchProtectedActionIDsToPreserve returns the latest branch-protected
// failed land action for each open passed segment in repo so cleanup keeps the
// dedupe and status evidence until the segment ends.
func branchProtectedActionIDsToPreserve(tx *gorm.DB, repo string) ([]int64, error) {
	var segments []segmentRow
	if err := tx.Table("train_segments").
		Where("repo = ? AND state = ? AND ended IS NULL", repo, "passed").
		Find(&segments).Error; err != nil {
		return nil, err
	}
	if len(segments) == 0 {
		return nil, nil
	}
	var actions []actionRow
	if err := tx.Table("train_actions").
		Where("repo = ? AND kind = ? AND status IN ?", repo, actionKindLand, []string{string(actionFailed), string(actionDone)}).
		Order("id DESC").
		Find(&actions).Error; err != nil {
		return nil, err
	}
	preserve := make(map[int64]bool, len(segments))
	for _, seg := range segments {
		for _, row := range actions {
			if row.Target != seg.Target {
				continue
			}
			intent, err := decodeActionIntent(row)
			if err != nil {
				continue
			}
			if !landIntentMatches(intent, seg.ID, seg.Head) {
				continue
			}
			if storedActionResult(row.Result).ErrorKind != "branch-protected" {
				continue
			}
			preserve[row.ID] = true
			break
		}
	}
	if len(preserve) == 0 {
		return nil, nil
	}
	ids := make([]int64, 0, len(preserve))
	for id := range preserve {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}
