package external

import (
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
