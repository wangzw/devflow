package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

func (m *module) migrate(ctx context.Context) error {
	var marker bool
	if err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		_, ok, err := readIssueMark(tx, 0, 0)
		if err != nil {
			return fmt.Errorf("notify: read issue mark upgrade marker: %w", err)
		}
		marker = ok
		return nil
	}); err != nil {
		return err
	}
	if !marker {
		return nil
	}

	return dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		seq, ok, err := readIssueMark(tx, 0, 0)
		if err != nil {
			return fmt.Errorf("notify: read issue mark upgrade marker: %w", err)
		}
		if !ok {
			return nil
		}
		if m.external == nil {
			return fmt.Errorf("notify: migrate issue marks: external service is unavailable")
		}
		refs, err := m.external.CommentedIssues(tx, seq)
		if err != nil {
			return fmt.Errorf("notify: list commented issues: %w", err)
		}
		for _, ref := range refs {
			if err := tx.Exec(
				`INSERT OR IGNORE INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)`,
				int64(ref.ProjectID), ref.Issue, seq,
			).Error; err != nil {
				return fmt.Errorf("notify: insert issue mark for project %d issue %d: %w", ref.ProjectID, ref.Issue, err)
			}
		}
		result := tx.Exec(`DELETE FROM notify_issue_marks WHERE project_id = 0 AND issue = 0`)
		if result.Error != nil {
			return fmt.Errorf("notify: delete issue mark upgrade marker: %w", result.Error)
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("notify: delete issue mark upgrade marker: deleted %d rows, want 1", result.RowsAffected)
		}
		return nil
	})
}

// migratePositions writes the initial train position at the latest train event
// when no train position exists yet. It is a no-op when train is disabled or a
// train position row is already present.
func (m *module) migratePositions(ctx context.Context) error {
	source := newTrainSource(m.train)
	if !source.enabled() {
		return nil
	}
	return dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		var count int64
		if err := tx.Raw(
			`SELECT count(*) FROM notify_positions WHERE stream = ?`, streamTrain,
		).Scan(&count).Error; err != nil {
			return fmt.Errorf("notify: read train position: %w", err)
		}
		if count > 0 {
			return nil
		}
		_, latest, err := source.bounds(tx)
		if err != nil {
			return fmt.Errorf("notify: read train source bounds: %w", err)
		}
		if err := writePosition(tx, streamTrain, latest); err != nil {
			return fmt.Errorf("notify: write initial train position: %w", err)
		}
		return nil
	})
}

func readIssueMark(tx *gorm.DB, projectID int64, issue int) (int64, bool, error) {
	var seq int64
	err := tx.Raw(
		`SELECT seq FROM notify_issue_marks WHERE project_id = ? AND issue = ?`,
		projectID, issue,
	).Row().Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return seq, true, nil
}
