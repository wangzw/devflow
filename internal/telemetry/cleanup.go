package telemetry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
)

const (
	// DefaultRetention is the default retention period for raw telemetry.
	DefaultRetention = 2160 * time.Hour
	// MinRetention is the shortest retention period allowed in configuration.
	MinRetention = 24 * time.Hour
	// CleanupBatchSize is the most rows one cleanup transaction deletes.
	CleanupBatchSize = 1000
	// CleanupBatchInterval is the minimum wait between cleanup batches.
	CleanupBatchInterval = 100 * time.Millisecond
	// CleanupRoundLimit is the longest a cleanup round runs before stopping.
	CleanupRoundLimit = 10 * time.Minute
	// CleanupRetryDelay is the wait after an unfinished round before another round.
	CleanupRetryDelay = 10 * time.Minute

	cleanupCatchUp = 24 * time.Hour
	cleanupHour    = 4
)

var (
	errInvalidRetention  = errors.New("telemetry: retention must be at least one second")
	errCleanupNoProgress = errors.New("telemetry: cleanup batch deleted no rows")
)

// CleanupState is the cleanup progress saved in telemetry_state.
type CleanupState struct {
	LastCleanupAt time.Time
	Retention     time.Duration
	Found         bool
}

// LoadCleanupState reads telemetry_state through tx. A row whose
// last_cleanup_at is zero has never run cleanup and is reported as not found.
func LoadCleanupState(tx *gorm.DB) (CleanupState, error) {
	row, found, err := loadState(tx)
	if err != nil {
		return CleanupState{}, err
	}
	if !found || row.LastCleanupAt.IsZero() {
		return CleanupState{}, nil
	}
	return CleanupState{
		LastCleanupAt: row.LastCleanupAt,
		Retention:     time.Duration(row.LastRetention) * time.Second,
		Found:         true,
	}, nil
}

// CleanupNeededAtStartup reports whether cleanup should run immediately at
// startup: no saved state exists, the saved last cleanup is earlier than 24
// hours before now, or retention is shorter than the saved retention.
func CleanupNeededAtStartup(state CleanupState, retention time.Duration, now time.Time) bool {
	if !state.Found {
		return true
	}
	if state.LastCleanupAt.Before(normalizeTime(now).Add(-cleanupCatchUp)) {
		return true
	}
	return retention < state.Retention
}

// NextCleanupAt returns when the next cleanup round may start. It returns now
// when the startup rules make cleanup due or when the next local 04:00 after
// the saved cleanup is not later than now; otherwise it returns that 04:00.
func NextCleanupAt(state CleanupState, retention time.Duration, now time.Time) time.Time {
	now = normalizeTime(now)
	if CleanupNeededAtStartup(state, retention, now) {
		return now
	}
	last := clock.Local(state.LastCleanupAt)
	next := time.Date(last.Year(), last.Month(), last.Day(), cleanupHour, 0, 0, 0, last.Location())
	if !next.After(last) {
		next = next.AddDate(0, 0, 1)
	}
	if !next.After(now) {
		return now
	}
	return normalizeTime(next)
}

// CleanupStepResult reports what one cleanup step changed. Done is true after
// the round deleted all expired rows and saved state. NextRoundAt is set when
// the round reached its deadline unfinished; a new round may start then.
type CleanupStepResult struct {
	DeletedEvents  int64
	DeletedPoints  int64
	DeletedMinutes int64
	DeletedAgents  int64
	DeletedRuns    int64
	Done           bool
	NextRoundAt    time.Time
}

// CleanupRound holds one cleanup round across caller-driven steps. It starts no
// goroutine, sleeps on no call, and executes at most one batch transaction per
// Step call. It is not safe for concurrent use.
type CleanupRound struct {
	retention        time.Duration
	cutoff           time.Time
	deadline         time.Time
	done             bool
	stopped          bool
	watermarkWritten bool
	nextRound        time.Time
}

// StartCleanupRound starts a round at now with the given retention, deleting
// rows older than now minus retention. It returns an error when retention is
// shorter than one second.
func StartCleanupRound(now time.Time, retention time.Duration) (*CleanupRound, error) {
	if retention < time.Second {
		return nil, errInvalidRetention
	}
	start := normalizeTime(now)
	return &CleanupRound{
		retention: retention,
		cutoff:    start.Add(-retention),
		deadline:  start.Add(CleanupRoundLimit),
	}, nil
}

// Cutoff returns the exclusive age limit for raw rows the round deletes.
func (r *CleanupRound) Cutoff() time.Time { return r.cutoff }

// Deadline returns the time after which the round starts no further batch.
func (r *CleanupRound) Deadline() time.Time { return r.deadline }

// Done reports whether the round deleted everything expired and saved state.
func (r *CleanupRound) Done() bool { return r.done }

// Step deletes at most one batch of expired raw telemetry, telemetry_minutes
// rows whose whole minute ends by the cutoff, or empty expired runs in its own
// write transaction. When nothing expired remains, it saves last_cleanup_at
// and last_retention in a transaction and marks the round done.
// Once now reaches the round deadline it makes no database change and returns
// NextRoundAt. Callers space successful calls by CleanupBatchInterval. It
// returns an error and leaves state unchanged when a transaction fails.
func (r *CleanupRound) Step(ctx context.Context, db *gorm.DB, now time.Time) (CleanupStepResult, error) {
	if r.done {
		return CleanupStepResult{Done: true}, nil
	}
	if r.stopped {
		return CleanupStepResult{NextRoundAt: r.nextRound}, nil
	}
	now = normalizeTime(now)
	if !now.Before(r.deadline) {
		r.stopped = true
		r.nextRound = r.deadline.Add(CleanupRetryDelay)
		return CleanupStepResult{NextRoundAt: r.nextRound}, nil
	}

	var result CleanupStepResult
	wroteState := false
	err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		if !r.watermarkWritten {
			if err := advanceCleanupWatermark(tx, r.cutoff); err != nil {
				return err
			}
		}
		deleted, err := r.deleteBatch(tx, &result)
		if err != nil {
			return err
		}
		if deleted {
			return nil
		}
		if err := writeCleanupState(tx, stateRow{
			LastCleanupAt: now,
			LastRetention: int64(r.retention / time.Second),
		}); err != nil {
			return err
		}
		wroteState = true
		return nil
	})
	if err != nil {
		return CleanupStepResult{}, err
	}
	r.watermarkWritten = true
	if wroteState {
		r.done = true
		result.Done = true
		return result, nil
	}
	if result.DeletedEvents+result.DeletedPoints+result.DeletedMinutes+result.DeletedAgents+result.DeletedRuns == 0 {
		return CleanupStepResult{}, errCleanupNoProgress
	}
	return result, nil
}

func (r *CleanupRound) deleteBatch(tx *gorm.DB, result *CleanupStepResult) (bool, error) {
	exists, err := existsRows(tx, `SELECT EXISTS(SELECT 1 FROM telemetry_events WHERE at < ?)`, r.cutoff)
	if err != nil {
		return false, fmt.Errorf("telemetry: checking expired events: %w", err)
	}
	if exists {
		res := tx.Exec(
			`DELETE FROM telemetry_events WHERE id IN (
				SELECT id FROM telemetry_events WHERE at < ? ORDER BY at, id LIMIT ?)`,
			r.cutoff, CleanupBatchSize,
		)
		if res.Error != nil {
			return false, fmt.Errorf("telemetry: deleting expired events: %w", res.Error)
		}
		result.DeletedEvents = res.RowsAffected
		return true, nil
	}

	exists, err = existsRows(tx, `SELECT EXISTS(SELECT 1 FROM telemetry_points WHERE at < ?)`, r.cutoff)
	if err != nil {
		return false, fmt.Errorf("telemetry: checking expired points: %w", err)
	}
	if exists {
		res := tx.Exec(
			`DELETE FROM telemetry_points WHERE id IN (
				SELECT id FROM telemetry_points WHERE at < ? ORDER BY at, id LIMIT ?)`,
			r.cutoff, CleanupBatchSize,
		)
		if res.Error != nil {
			return false, fmt.Errorf("telemetry: deleting expired points: %w", res.Error)
		}
		result.DeletedPoints = res.RowsAffected
		return true, nil
	}

	cutoffMinute := unixMinute(r.cutoff)
	exists, err = existsRows(tx, `SELECT EXISTS(SELECT 1 FROM telemetry_minutes WHERE minute < ?)`, cutoffMinute)
	if err != nil {
		return false, fmt.Errorf("telemetry: checking expired replay minutes: %w", err)
	}
	if exists {
		res := tx.Exec(
			`DELETE FROM telemetry_minutes WHERE (session_id, minute) IN (
				SELECT session_id, minute FROM telemetry_minutes WHERE minute < ? ORDER BY minute LIMIT ?)`,
			cutoffMinute, CleanupBatchSize,
		)
		if res.Error != nil {
			return false, fmt.Errorf("telemetry: deleting expired replay minutes: %w", res.Error)
		}
		result.DeletedMinutes = res.RowsAffected
		return true, nil
	}

	exists, err = existsRows(tx, expiredRunsCheckSQL, r.cutoff)
	if err != nil {
		return false, fmt.Errorf("telemetry: checking expired runs: %w", err)
	}
	if exists {
		deleted, deleteErr := r.deleteExpiredRuns(tx, result)
		if deleteErr != nil {
			return false, deleteErr
		}
		return deleted, nil
	}
	return false, nil
}

const expiredRunsCheckSQL = `SELECT EXISTS(
	SELECT 1 FROM telemetry_runs AS r
	WHERE r.last_received_at < ?
	  AND NOT EXISTS (SELECT 1 FROM telemetry_events AS e WHERE e.run_id = r.id)
	  AND NOT EXISTS (SELECT 1 FROM telemetry_points AS p WHERE p.run_id = r.id)
)`

const expiredRunsSelectSQL = `SELECT r.id, COUNT(a.agent_id) AS agents
	FROM telemetry_runs AS r
	LEFT JOIN telemetry_agents AS a ON a.run_id = r.id
	WHERE r.last_received_at < ?
	  AND NOT EXISTS (SELECT 1 FROM telemetry_events AS e WHERE e.run_id = r.id)
	  AND NOT EXISTS (SELECT 1 FROM telemetry_points AS p WHERE p.run_id = r.id)
	GROUP BY r.id
	ORDER BY r.id
	LIMIT ?`

const expiredRunAgentsDeleteSQL = `DELETE FROM telemetry_agents
	WHERE run_id = ? AND agent_id IN (
		SELECT agent_id FROM telemetry_agents WHERE run_id = ? LIMIT ?)`

func (r *CleanupRound) deleteExpiredRuns(tx *gorm.DB, result *CleanupStepResult) (bool, error) {
	var candidates []struct {
		ID     int64
		Agents int64
	}
	if err := tx.Raw(expiredRunsSelectSQL, r.cutoff, CleanupBatchSize).Scan(&candidates).Error; err != nil {
		return false, fmt.Errorf("telemetry: selecting expired runs: %w", err)
	}
	if len(candidates) == 0 {
		return false, nil
	}
	runIDs := make([]int64, 0, len(candidates))
	var agentRows int64
	for _, candidate := range candidates {
		if int64(len(runIDs)+1)+agentRows+candidate.Agents > CleanupBatchSize {
			break
		}
		runIDs = append(runIDs, candidate.ID)
		agentRows += candidate.Agents
	}
	if len(runIDs) == 0 {
		res := tx.Exec(expiredRunAgentsDeleteSQL, candidates[0].ID, candidates[0].ID, CleanupBatchSize)
		if res.Error != nil {
			return false, fmt.Errorf("telemetry: deleting expired run agents: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return false, nil
		}
		result.DeletedAgents = res.RowsAffected
		return true, nil
	}
	res := tx.Exec(`DELETE FROM telemetry_agents WHERE run_id IN ?`, runIDs)
	if res.Error != nil {
		return false, fmt.Errorf("telemetry: deleting expired run agents: %w", res.Error)
	}
	result.DeletedAgents = res.RowsAffected
	res = tx.Exec(`DELETE FROM telemetry_runs WHERE id IN ?`, runIDs)
	if res.Error != nil {
		return false, fmt.Errorf("telemetry: deleting expired runs: %w", res.Error)
	}
	result.DeletedRuns = res.RowsAffected
	return true, nil
}

func existsRows(tx *gorm.DB, query string, arg any) (bool, error) {
	var exists bool
	if err := tx.Raw(query, arg).Row().Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

func writeCleanupState(tx *gorm.DB, state stateRow) error {
	if err := tx.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention) VALUES (?, ?)
		 ON CONFLICT DO UPDATE SET
			last_cleanup_at = excluded.last_cleanup_at,
			last_retention = excluded.last_retention`,
		state.LastCleanupAt, state.LastRetention,
	).Error; err != nil {
		return fmt.Errorf("telemetry: saving cleanup state: %w", err)
	}
	return nil
}
