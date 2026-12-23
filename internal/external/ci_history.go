package external

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"gorm.io/gorm"
)

const (
	ciSinceKey       = "ci.since"
	ciBaselineKey    = "ci.baseline"
	ciWindowKey      = "ci.window"
	ciRecheckKey     = "ci.recheck"
	ciRecheckPending = "pending"
	ciBaselineSpan   = 35 * 24 * time.Hour

	ciCarriedListingOpen      = ""
	ciCarriedListingDone      = "done"
	ciCarriedListingTruncated = "truncated"
)

type ciBaselineState int

const (
	ciBaselineMissing ciBaselineState = iota
	ciBaselineValid
	ciBaselineBroken
)

type ciBaselineInfo struct {
	State      ciBaselineState
	Baseline   time.Time
	Since      time.Time
	Window     time.Time
	HasWindow  bool
	ProblemKey string
	Err        error
}

func inspectCIBaseline(p positions) ciBaselineInfo {
	baselineText := p.Get(ciBaselineKey)
	sinceText := p.Get(ciSinceKey)
	if baselineText == "" && sinceText == "" {
		return ciBaselineInfo{State: ciBaselineMissing}
	}
	if baselineText == "" {
		return ciBaselineInfo{State: ciBaselineBroken, ProblemKey: ciBaselineKey}
	}
	baseline, err := parseTimeText(baselineText)
	if err != nil {
		return ciBaselineInfo{State: ciBaselineBroken, ProblemKey: ciBaselineKey, Err: err}
	}
	if sinceText == "" {
		return ciBaselineInfo{State: ciBaselineBroken, ProblemKey: ciSinceKey}
	}
	since, err := parseTimeText(sinceText)
	if err != nil {
		return ciBaselineInfo{State: ciBaselineBroken, ProblemKey: ciSinceKey, Err: err}
	}
	info := ciBaselineInfo{State: ciBaselineValid, Baseline: baseline, Since: since}
	if windowText := p.Get(ciWindowKey); windowText != "" {
		window, windowErr := parseTimeText(windowText)
		if windowErr != nil {
			return ciBaselineInfo{State: ciBaselineBroken, ProblemKey: ciWindowKey, Err: windowErr}
		}
		info.Window = window
		info.HasWindow = true
	}
	return info
}

type ciBaselineWarnedKey struct{}

func withCIBaselineWarned(ctx context.Context) context.Context {
	return context.WithValue(ctx, ciBaselineWarnedKey{}, true)
}

func ciBaselineWarned(ctx context.Context) bool {
	warned, _ := ctx.Value(ciBaselineWarnedKey{}).(bool)
	return warned
}

func warnCIBaseline(logger *slog.Logger, project string, info ciBaselineInfo) {
	logger.Warn("CI baseline position is invalid; resetting CI baseline",
		"project", project,
		"key", info.ProblemKey,
		"error", info.Err,
	)
}

func ensureCIBaselines(tx *gorm.DB, projects []Project, now time.Time, logger *slog.Logger) error {
	for _, project := range projects {
		row, err := loadPositionRow(tx, project.ID, string(SourceGitHub))
		if err != nil {
			return err
		}
		keys, err := decodePositions(row.positions)
		if err != nil {
			return err
		}
		info := inspectCIBaseline(positionSnapshot(keys))
		switch info.State {
		case ciBaselineValid:
			continue
		case ciBaselineBroken:
			warnCIBaseline(logger, project.Name, info)
		}
		if err := writeCIBaseline(tx, project.ID, now); err != nil {
			return err
		}
	}
	return nil
}

func loadCICarriedAnnounced(tx *gorm.DB, id ProjectID) (map[string]int, error) {
	rows, err := tx.Raw(
		`SELECT "commit", announced FROM external_ci_carried WHERE project_id = ?`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]int)
	for rows.Next() {
		var commit string
		var announced int
		if err := rows.Scan(&commit, &announced); err != nil {
			return nil, err
		}
		out[commit] = announced
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func syncCICarriedAnnounced(tx *gorm.DB, id ProjectID, commit string, announced int) error {
	return tx.Exec(
		`UPDATE external_ci_carried SET announced = ?
		 WHERE project_id = ? AND "commit" = ? AND announced < ?`,
		announced, id, commit, announced,
	).Error
}

// writeCIBaseline resets the CI baseline keys on the project's github position
// row while preserving its other columns and position keys.
func writeCIBaseline(tx *gorm.DB, id ProjectID, at time.Time) error {
	row, err := loadPositionRow(tx, id, string(SourceGitHub))
	if err != nil {
		return err
	}
	positions, err := decodePositions(row.positions)
	if err != nil {
		return err
	}
	positions[ciBaselineKey] = timeText(at)
	positions[ciSinceKey] = timeText(at.Add(-ciBaselineSpan))
	positions[ciRecheckKey] = ciRecheckPending
	delete(positions, ciWindowKey)
	encoded, err := encodePositions(positions)
	if err != nil {
		return err
	}
	row.positions = encoded
	return savePositionRow(tx, id, string(SourceGitHub), row)
}

// ciAttemptRow is one processed or staged attempt of a target branch workflow
// run. Its presence means the attempt has been handled or is being staged for
// an unfinished carried round; there is no separate marker column.
type ciAttemptRow struct {
	Run        int64
	Attempt    int
	Commit     string
	CreatedAt  time.Time
	StartedAt  time.Time
	FinishedAt time.Time
	Conclusion string
	FailedJobs []string
	URL        string
}

// ciTrackedRow is a workflow run that has not finished being read yet.
type ciTrackedRow struct {
	Run        int64
	Commit     string
	CreatedAt  time.Time
	TrackedAt  time.Time
	LastReadAt time.Time
}

// ciCarriedRow is a CI round carried over from the previous stored format.
type ciCarriedRow struct {
	Commit       string
	CreatedAt    time.Time
	Announced    int
	Listing      string
	ListFailedAt time.Time
	ListFailures int
}

func parseCINullableTime(value sql.NullString) (time.Time, error) {
	if !value.Valid {
		return time.Time{}, nil
	}
	return parseTimeText(value.String)
}

func encodeCIFailedJobs(names []string) (string, error) {
	if names == nil {
		names = []string{}
	}
	return encodeJSON(names)
}

func scanCIAttemptRows(rows *sql.Rows) ([]ciAttemptRow, error) {
	out := make([]ciAttemptRow, 0)
	for rows.Next() {
		var (
			row                   ciAttemptRow
			createdAt             string
			startedAt, finishedAt sql.NullString
			failedJobs            string
		)
		if err := rows.Scan(
			&row.Run, &row.Attempt, &row.Commit, &createdAt, &startedAt, &finishedAt,
			&row.Conclusion, &failedJobs, &row.URL,
		); err != nil {
			return nil, err
		}
		var err error
		if row.CreatedAt, err = parseTimeText(createdAt); err != nil {
			return nil, fmt.Errorf("external_ci_attempts created_at: %w", err)
		}
		if row.StartedAt, err = parseCINullableTime(startedAt); err != nil {
			return nil, fmt.Errorf("external_ci_attempts started_at: %w", err)
		}
		if row.FinishedAt, err = parseCINullableTime(finishedAt); err != nil {
			return nil, fmt.Errorf("external_ci_attempts finished_at: %w", err)
		}
		if row.FailedJobs, err = decodeStrings(failedJobs); err != nil {
			return nil, fmt.Errorf("external_ci_attempts failed_jobs: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func loadCIAttemptsByCommit(tx *gorm.DB, id ProjectID, commit string) ([]ciAttemptRow, error) {
	rows, err := tx.Raw(
		`SELECT "run", attempt, "commit", created_at, started_at, finished_at, conclusion, failed_jobs, url
		 FROM external_ci_attempts
		 WHERE project_id = ? AND "commit" = ?
		 ORDER BY "run" ASC, attempt ASC`,
		id, commit,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanCIAttemptRows(rows)
}

func loadCIAttemptsByRun(tx *gorm.DB, id ProjectID, run int64) ([]ciAttemptRow, error) {
	rows, err := tx.Raw(
		`SELECT "run", attempt, "commit", created_at, started_at, finished_at, conclusion, failed_jobs, url
		 FROM external_ci_attempts
		 WHERE project_id = ? AND "run" = ?
		 ORDER BY attempt ASC`,
		id, run,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanCIAttemptRows(rows)
}

func loadCIAttempt(tx *gorm.DB, id ProjectID, run int64, attempt int) (ciAttemptRow, bool, error) {
	rows, err := tx.Raw(
		`SELECT "run", attempt, "commit", created_at, started_at, finished_at, conclusion, failed_jobs, url
		 FROM external_ci_attempts
		 WHERE project_id = ? AND "run" = ? AND attempt = ?`,
		id, run, attempt,
	).Rows()
	if err != nil {
		return ciAttemptRow{}, false, err
	}
	defer func() { _ = rows.Close() }()
	loaded, err := scanCIAttemptRows(rows)
	if err != nil {
		return ciAttemptRow{}, false, err
	}
	if len(loaded) == 0 {
		return ciAttemptRow{}, false, nil
	}
	return loaded[0], true, nil
}

func ciAttemptExists(tx *gorm.DB, id ProjectID, run int64, attempt int) (bool, error) {
	var count int64
	if err := tx.Raw(
		`SELECT count(*) FROM external_ci_attempts WHERE project_id = ? AND "run" = ? AND attempt = ?`,
		id, run, attempt,
	).Scan(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func loadMaxCIAttempt(tx *gorm.DB, id ProjectID, run int64) (int, error) {
	var attempt int
	if err := tx.Raw(
		`SELECT COALESCE(MAX(attempt), 0) FROM external_ci_attempts WHERE project_id = ? AND "run" = ?`,
		id, run,
	).Scan(&attempt).Error; err != nil {
		return 0, err
	}
	return attempt, nil
}

func loadCIMaxAttemptsByRun(tx *gorm.DB, id ProjectID) (map[int64]int, error) {
	rows, err := tx.Raw(
		`SELECT "run", MAX(attempt) FROM external_ci_attempts WHERE project_id = ? GROUP BY "run"`,
		id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]int)
	for rows.Next() {
		var (
			run     int64
			attempt int
		)
		if err := rows.Scan(&run, &attempt); err != nil {
			return nil, err
		}
		out[run] = attempt
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func scanCITrackedRows(rows *sql.Rows) ([]ciTrackedRow, error) {
	out := make([]ciTrackedRow, 0)
	for rows.Next() {
		var (
			row                   ciTrackedRow
			createdAt             string
			trackedAt, lastReadAt sql.NullString
		)
		if err := rows.Scan(&row.Run, &row.Commit, &createdAt, &trackedAt, &lastReadAt); err != nil {
			return nil, err
		}
		var err error
		if row.CreatedAt, err = parseTimeText(createdAt); err != nil {
			return nil, fmt.Errorf("external_ci_tracked created_at: %w", err)
		}
		if row.TrackedAt, err = parseCINullableTime(trackedAt); err != nil {
			return nil, fmt.Errorf("external_ci_tracked tracked_at: %w", err)
		}
		if row.LastReadAt, err = parseCINullableTime(lastReadAt); err != nil {
			return nil, fmt.Errorf("external_ci_tracked last_read_at: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func loadCITracked(tx *gorm.DB, id ProjectID) ([]ciTrackedRow, error) {
	rows, err := tx.Raw(
		`SELECT "run", "commit", created_at, tracked_at, last_read_at
		 FROM external_ci_tracked
		 WHERE project_id = ?
		 ORDER BY CASE WHEN last_read_at IS NULL OR last_read_at = '' THEN 0 ELSE 1 END ASC,
		          last_read_at ASC, "run" ASC`,
		id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanCITrackedRows(rows)
}

func loadCITrackedRun(tx *gorm.DB, id ProjectID, run int64) (ciTrackedRow, bool, error) {
	rows, err := tx.Raw(
		`SELECT "run", "commit", created_at, tracked_at, last_read_at
		 FROM external_ci_tracked
		 WHERE project_id = ? AND "run" = ?`,
		id, run,
	).Rows()
	if err != nil {
		return ciTrackedRow{}, false, err
	}
	defer func() { _ = rows.Close() }()
	loaded, err := scanCITrackedRows(rows)
	if err != nil {
		return ciTrackedRow{}, false, err
	}
	if len(loaded) == 0 {
		return ciTrackedRow{}, false, nil
	}
	return loaded[0], true, nil
}

func loadCITrackedPendingByCommit(tx *gorm.DB, id ProjectID, commit string) ([]ciTrackedRow, error) {
	rows, err := tx.Raw(
		`SELECT "run", "commit", created_at, tracked_at, last_read_at
		 FROM external_ci_tracked
		 WHERE project_id = ? AND "commit" = ?
		   AND (last_read_at IS NULL OR last_read_at = '')
		 ORDER BY created_at ASC, "run" ASC`,
		id, commit,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanCITrackedRows(rows)
}

func scanCICarriedRows(rows *sql.Rows) ([]ciCarriedRow, error) {
	out := make([]ciCarriedRow, 0)
	for rows.Next() {
		var (
			row          ciCarriedRow
			createdAt    string
			listFailedAt sql.NullString
		)
		if err := rows.Scan(
			&row.Commit, &createdAt, &row.Announced, &row.Listing, &listFailedAt, &row.ListFailures,
		); err != nil {
			return nil, err
		}
		var err error
		if row.CreatedAt, err = parseTimeText(createdAt); err != nil {
			return nil, fmt.Errorf("external_ci_carried created_at: %w", err)
		}
		if row.ListFailedAt, err = parseCINullableTime(listFailedAt); err != nil {
			return nil, fmt.Errorf("external_ci_carried list_failed_at: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func loadCICarriedRows(tx *gorm.DB, id ProjectID) ([]ciCarriedRow, error) {
	rows, err := tx.Raw(
		`SELECT "commit", created_at, announced, listing, list_failed_at, list_failures
		 FROM external_ci_carried
		 WHERE project_id = ?
		 ORDER BY created_at ASC, "commit" ASC`,
		id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanCICarriedRows(rows)
}

func loadCICarriedMap(tx *gorm.DB, id ProjectID) (map[string]ciCarriedRow, error) {
	rows, err := loadCICarriedRows(tx, id)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ciCarriedRow, len(rows))
	for _, row := range rows {
		out[row.Commit] = row
	}
	return out, nil
}

func loadCICarriedByCommit(tx *gorm.DB, id ProjectID, commit string) (ciCarriedRow, bool, error) {
	rows, err := tx.Raw(
		`SELECT "commit", created_at, announced, listing, list_failed_at, list_failures
		 FROM external_ci_carried
		 WHERE project_id = ? AND "commit" = ?`,
		id, commit,
	).Rows()
	if err != nil {
		return ciCarriedRow{}, false, err
	}
	defer func() { _ = rows.Close() }()
	loaded, err := scanCICarriedRows(rows)
	if err != nil {
		return ciCarriedRow{}, false, err
	}
	if len(loaded) == 0 {
		return ciCarriedRow{}, false, nil
	}
	return loaded[0], true, nil
}

// ciCarriedListingUnfinished reports whether a carried round is still being
// listed or still has tracked runs waiting to be read.
func ciCarriedListingUnfinished(listing string, pendingTracked int) bool {
	switch listing {
	case ciCarriedListingOpen:
		return true
	case ciCarriedListingDone:
		return pendingTracked > 0
	default:
		return false
	}
}

// loadUnfinishedCICarriedCommits returns commits whose carried round has not
// finished reading its attempts yet.
func loadUnfinishedCICarriedCommits(tx *gorm.DB, id ProjectID) (map[string]struct{}, error) {
	rows, err := tx.Raw(
		`SELECT c."commit"
		 FROM external_ci_carried c
		 WHERE c.project_id = ?
		   AND (
		     c.listing = ''
		     OR (
		       c.listing = 'done'
		       AND EXISTS (
		         SELECT 1 FROM external_ci_tracked t
		         WHERE t.project_id = c.project_id
		           AND t."commit" = c."commit"
		           AND (t.last_read_at IS NULL OR t.last_read_at = '')
		       )
		     )
		   )`,
		id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]struct{})
	for rows.Next() {
		var commit string
		if err := rows.Scan(&commit); err != nil {
			return nil, err
		}
		out[commit] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func ciAttemptEndedBeforeBaseline(row ciAttemptRow, baseline ciBaselineInfo) bool {
	if baseline.State != ciBaselineValid || row.FinishedAt.IsZero() {
		return false
	}
	return row.FinishedAt.Before(baseline.Baseline)
}

// ciAttemptIsResult classifies an ended attempt as a result or processed-only
// according to the history baseline and carried round rules.
func ciAttemptIsResult(row ciAttemptRow, baseline ciBaselineInfo, carried *ciCarriedRow) bool {
	if carried != nil {
		if carried.Listing == ciCarriedListingTruncated {
			return false
		}
		if ciAttemptEndedBeforeBaseline(row, baseline) && row.Attempt <= carried.Announced {
			return false
		}
		return true
	}
	return !ciAttemptEndedBeforeBaseline(row, baseline)
}

func (w *snapshotWriter) SaveCIAttempt(row ciAttemptRow) error {
	failedJobs, err := encodeCIFailedJobs(row.FailedJobs)
	if err != nil {
		return err
	}
	return w.tx.Exec(
		`INSERT INTO external_ci_attempts
			(project_id, "run", attempt, "commit", created_at, started_at, finished_at, conclusion, failed_jobs, url)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (project_id, "run", attempt) DO UPDATE SET
			"commit" = excluded."commit",
			created_at = excluded.created_at,
			started_at = excluded.started_at,
			finished_at = excluded.finished_at,
			conclusion = excluded.conclusion,
			failed_jobs = excluded.failed_jobs,
			url = excluded.url`,
		w.project, row.Run, row.Attempt, row.Commit, timeText(row.CreatedAt),
		nullableText(timeText(row.StartedAt)), nullableText(timeText(row.FinishedAt)),
		row.Conclusion, failedJobs, row.URL,
	).Error
}

func (w *snapshotWriter) InsertCITracked(row ciTrackedRow) error {
	return w.tx.Exec(
		`INSERT INTO external_ci_tracked (project_id, "run", "commit", created_at, tracked_at, last_read_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		w.project, row.Run, row.Commit, timeText(row.CreatedAt),
		nullableText(timeText(row.TrackedAt)), nullableText(timeText(row.LastReadAt)),
	).Error
}

func (w *snapshotWriter) UpdateCITracked(row ciTrackedRow) error {
	return w.tx.Exec(
		`UPDATE external_ci_tracked
		 SET "commit" = ?, created_at = ?, tracked_at = ?, last_read_at = ?
		 WHERE project_id = ? AND "run" = ?`,
		row.Commit, timeText(row.CreatedAt),
		nullableText(timeText(row.TrackedAt)), nullableText(timeText(row.LastReadAt)),
		w.project, row.Run,
	).Error
}

func (w *snapshotWriter) SetCITrackedLastRead(run int64, at time.Time) error {
	return w.tx.Exec(
		`UPDATE external_ci_tracked SET last_read_at = ? WHERE project_id = ? AND "run" = ?`,
		nullableText(timeText(at)), w.project, run,
	).Error
}

func (w *snapshotWriter) DeleteCITracked(run int64) error {
	return w.tx.Exec(
		`DELETE FROM external_ci_tracked WHERE project_id = ? AND "run" = ?`,
		w.project, run,
	).Error
}

func (w *snapshotWriter) UpdateCICarried(row ciCarriedRow) error {
	return w.tx.Exec(
		`UPDATE external_ci_carried
		 SET announced = ?, listing = ?, list_failed_at = ?, list_failures = ?
		 WHERE project_id = ? AND "commit" = ?`,
		row.Announced, row.Listing, nullableText(timeText(row.ListFailedAt)), row.ListFailures,
		w.project, row.Commit,
	).Error
}

func (w *snapshotWriter) DeleteCICarried(commit string) error {
	return w.tx.Exec(
		`DELETE FROM external_ci_carried WHERE project_id = ? AND "commit" = ?`,
		w.project, commit,
	).Error
}

func loadCICarriedPendingByCommit(tx *gorm.DB, id ProjectID) (map[string]int, error) {
	rows, err := tx.Raw(
		`SELECT "commit", count(*) FROM external_ci_tracked
		 WHERE project_id = ? AND (last_read_at IS NULL OR last_read_at = '')
		 GROUP BY "commit"`,
		id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]int)
	for rows.Next() {
		var (
			commit string
			count  int
		)
		if err := rows.Scan(&commit, &count); err != nil {
			return nil, err
		}
		out[commit] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func loadCITrackedCountByCommit(tx *gorm.DB, id ProjectID) (map[string]int, error) {
	rows, err := tx.Raw(
		`SELECT "commit", count(*) FROM external_ci_tracked
		 WHERE project_id = ?
		 GROUP BY "commit"`,
		id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]int)
	for rows.Next() {
		var (
			commit string
			count  int
		)
		if err := rows.Scan(&commit, &count); err != nil {
			return nil, err
		}
		out[commit] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
