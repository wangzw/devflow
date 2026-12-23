package external

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

type positionSnapshot map[string]string

func (p positionSnapshot) Get(key string) string {
	return p[key]
}

func projectExists(tx *gorm.DB, id ProjectID) (bool, error) {
	var count int64
	if err := tx.Raw(`SELECT count(*) FROM projects WHERE id = ?`, id).Scan(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func readReadAt(tx *gorm.DB, id ProjectID) (map[Source]time.Time, error) {
	rows, err := tx.Raw(
		`SELECT source, read_at FROM external_positions WHERE project_id = ? ORDER BY source`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[Source]time.Time)
	for rows.Next() {
		var source string
		var readAt sql.NullString
		if err := rows.Scan(&source, &readAt); err != nil {
			return nil, err
		}
		if !readAt.Valid || readAt.String == "" {
			continue
		}
		parsed, err := parseTimeText(readAt.String)
		if err != nil {
			return nil, err
		}
		if parsed.IsZero() {
			continue
		}
		out[Source(source)] = parsed
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (m *module) Facts(tx *gorm.DB, id ProjectID) (Facts, error) {
	exists, err := projectExists(tx, id)
	if err != nil {
		return Facts{}, err
	}
	if !exists {
		return Facts{}, unknownProject(tx)
	}

	issueRows, err := loadIssueRows(tx, id)
	if err != nil {
		return Facts{}, err
	}
	issues, err := issuesFromRows(issueRows)
	if err != nil {
		return Facts{}, err
	}
	branchRows, err := loadBranchRows(tx, id)
	if err != nil {
		return Facts{}, err
	}
	branches, err := branchesFromRows(branchRows)
	if err != nil {
		return Facts{}, err
	}
	worktreeRows, err := loadWorktreeRows(tx, id)
	if err != nil {
		return Facts{}, err
	}
	worktrees, err := worktreesFromRows(worktreeRows)
	if err != nil {
		return Facts{}, err
	}
	pullRows, err := loadPullRequestRows(tx, id)
	if err != nil {
		return Facts{}, err
	}
	pullRequests, err := pullRequestsFromRows(pullRows)
	if err != nil {
		return Facts{}, err
	}
	targetHead, err := readTargetHead(tx, id)
	if err != nil {
		return Facts{}, err
	}
	ciRow, hasCI, err := readLatestCIRow(tx, id)
	if err != nil {
		return Facts{}, err
	}
	var ci *CIRound
	if hasCI {
		round, roundErr := ciRow.round()
		if roundErr != nil {
			return Facts{}, roundErr
		}
		latest := round.CIRound
		latest.Failed = slices.Clone(latest.Failed)
		ci = &latest
	}
	failure, failingSince, err := readCIFailing(tx, id)
	if err != nil {
		return Facts{}, err
	}
	readAt, err := readReadAt(tx, id)
	if err != nil {
		return Facts{}, err
	}
	return Facts{
		Issues:         issues,
		Branches:       branches,
		Worktrees:      worktrees,
		PullRequests:   pullRequests,
		TargetHead:     targetHead,
		CI:             ci,
		CIFailure:      failure,
		CIFailingSince: failingSince,
		ReadAt:         readAt,
	}, nil
}

func (m *module) TargetCommits(tx *gorm.DB, id ProjectID) ([]TargetCommit, error) {
	exists, err := projectExists(tx, id)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, unknownProject(tx)
	}
	rows, err := loadTargetCommitRows(tx, id)
	if err != nil {
		return nil, err
	}
	return targetCommitsFromRows(rows)
}

func (m *module) targetHead(tx *gorm.DB, id ProjectID) (string, error) {
	exists, err := projectExists(tx, id)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", unknownProject(tx)
	}
	return readTargetHead(tx, id)
}

func (m *module) loadRound(ctx context.Context, id ProjectID) (roundInput, error) {
	var input roundInput
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		project, err := m.Get(tx, id)
		if err != nil {
			return err
		}
		clone, clones, err := m.clonesOf(tx, id)
		if err != nil {
			return err
		}
		keys, err := readPositionKeys(tx, id)
		if err != nil {
			return err
		}
		facts, err := m.Facts(tx, id)
		if err != nil {
			return err
		}
		input = roundInput{
			Project:   project,
			Clone:     clone,
			Clones:    clones,
			Positions: positionSnapshot(keys),
			Snapshot:  facts,
		}
		return nil
	})
	if err != nil {
		return roundInput{}, err
	}
	return input, nil
}

func (m *module) commitPart(ctx context.Context, id ProjectID, a apply, then func(tx *gorm.DB) error) error {
	emitted := false
	err := dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		w := &snapshotWriter{tx: tx, project: id}
		if a != nil {
			if err := a(w); err != nil {
				return err
			}
			if w.readErr != nil {
				return w.readErr
			}
		}
		if then != nil {
			if err := then(tx); err != nil {
				return err
			}
		}
		emitted = w.emitted
		return nil
	})
	if err != nil {
		return err
	}
	if emitted {
		m.wake()
	}
	return nil
}

func (m *module) clearTarget(tx *gorm.DB, id ProjectID) error {
	exists, err := projectExists(tx, id)
	if err != nil {
		return err
	}
	if !exists {
		return unknownProject(tx)
	}

	var present int
	if err = tx.Raw(`SELECT EXISTS(SELECT 1 FROM external_target_commits WHERE project_id = ?)`, id).Row().Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		if err = tx.Exec(`DELETE FROM external_target_commits WHERE project_id = ?`, id).Error; err != nil {
			return err
		}
	}
	if err = tx.Raw(`SELECT EXISTS(SELECT 1 FROM external_target_ci WHERE project_id = ?)`, id).Row().Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		if err = tx.Exec(`DELETE FROM external_target_ci WHERE project_id = ?`, id).Error; err != nil {
			return err
		}
	}
	for _, table := range []string{"external_ci_attempts", "external_ci_tracked", "external_ci_carried"} {
		if err = tx.Raw(`SELECT EXISTS(SELECT 1 FROM `+table+` WHERE project_id = ?)`, id).Row().Scan(&present); err != nil {
			return err
		}
		if present != 0 {
			if err = tx.Exec(`DELETE FROM `+table+` WHERE project_id = ?`, id).Error; err != nil {
				return err
			}
		}
	}

	var sources []string
	if err = tx.Raw(`SELECT source FROM external_positions WHERE project_id = ? ORDER BY source`, id).Scan(&sources).Error; err != nil {
		return err
	}

	for _, source := range sources {
		var row positionRow
		row, err = loadPositionRow(tx, id, source)
		if err != nil {
			return err
		}
		if !row.exists {
			continue
		}
		changed := false
		if row.targetHead != "" {
			row.targetHead = ""
			changed = true
		}
		if row.ciFailing != "" || row.ciFailingSince != "" {
			row.ciFailing = ""
			row.ciFailingSince = ""
			changed = true
		}
		var positions map[string]string
		positions, err = decodePositions(row.positions)
		if err != nil {
			return err
		}
		removed := false
		for key := range positions {
			if strings.HasPrefix(key, "ci.") {
				delete(positions, key)
				removed = true
			}
		}
		if removed {
			var encoded string
			encoded, err = encodePositions(positions)
			if err != nil {
				return err
			}
			row.positions = encoded
			changed = true
		}
		if changed {
			if err = savePositionRow(tx, id, source, row); err != nil {
				return err
			}
		}
	}
	return nil
}
