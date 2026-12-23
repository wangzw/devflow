package external

import (
	"database/sql"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

const commentExceptBatch = 500

// IssueComments counts comments on issue in project id whose change sequence
// is after after and through through, excluding sequences in except. It reads
// only external_issue_comments inside the caller's transaction.
func IssueComments(tx *gorm.DB, id ProjectID, issue int, after, through int64, except []int64) (CommentCount, error) {
	query := `SELECT created_at FROM external_issue_comments
		WHERE project_id = ? AND issue = ? AND seq > ? AND seq <= ?`
	args := []any{id, issue, after, through}
	for start := 0; start < len(except); start += commentExceptBatch {
		end := start + commentExceptBatch
		if end > len(except) {
			end = len(except)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", end-start), ",")
		query += ` AND seq NOT IN (` + placeholders + `)`
		for _, seq := range except[start:end] {
			args = append(args, seq)
		}
	}

	rows, err := tx.Raw(query, args...).Rows()
	if err != nil {
		return CommentCount{}, err
	}
	defer func() { _ = rows.Close() }()

	var out CommentCount
	for rows.Next() {
		var created sql.NullString
		if err := rows.Scan(&created); err != nil {
			return CommentCount{}, err
		}
		out.Count++
		text := validText(created)
		if text == "" {
			continue
		}
		latest, err := parseTimeText(text)
		if err != nil {
			return CommentCount{}, fmt.Errorf("external_issue_comments created_at %q: %w", text, err)
		}
		if latest.After(out.Latest) {
			out.Latest = latest
		}
	}
	if err := rows.Err(); err != nil {
		return CommentCount{}, err
	}
	return out, nil
}

// CommentedIssues returns distinct issues in project order that have at least
// one comment whose change sequence is at most through.
func CommentedIssues(tx *gorm.DB, through int64) ([]IssueRef, error) {
	rows, err := tx.Raw(
		`SELECT DISTINCT project_id, issue FROM external_issue_comments
		 WHERE seq <= ? ORDER BY project_id ASC, issue ASC`,
		through,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]IssueRef, 0)
	for rows.Next() {
		var projectID int64
		var issue int
		if err := rows.Scan(&projectID, &issue); err != nil {
			return nil, err
		}
		out = append(out, IssueRef{ProjectID: ProjectID(projectID), Issue: issue})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// IssueComments delegates to the package-level query.
func (m *module) IssueComments(tx *gorm.DB, id ProjectID, issue int, after, through int64, except []int64) (CommentCount, error) {
	return IssueComments(tx, id, issue, after, through, except)
}

// CommentedIssues delegates to the package-level query.
func (m *module) CommentedIssues(tx *gorm.DB, through int64) ([]IssueRef, error) {
	return CommentedIssues(tx, through)
}
