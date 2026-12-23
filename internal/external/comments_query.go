package external

import (
	"database/sql"
	"fmt"
	"math"

	"gorm.io/gorm"
)

const commentExceptBatch = 500

// IssueComments counts comments on issue in project id whose change sequence
// is after after and through through, excluding sequences in except. It reads
// only external_issue_comments inside the caller's transaction.
func IssueComments(tx *gorm.DB, id ProjectID, issue int, after, through int64, except []int64) (CommentCount, error) {
	excluded := make(map[int64]struct{}, len(except))
	for _, seq := range except {
		excluded[seq] = struct{}{}
	}

	var out CommentCount
	cursorSeq := after
	cursorComment := int64(math.MinInt64)
	for {
		batch, err := commentQueryBatch(tx, id, issue, after, through, cursorSeq, cursorComment)
		if err != nil {
			return CommentCount{}, err
		}
		for _, row := range batch {
			cursorSeq = row.seq
			cursorComment = row.commentID
			if _, skip := excluded[row.seq]; skip {
				continue
			}
			out.Count++
			text := validText(row.created)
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
		if len(batch) < commentExceptBatch {
			return out, nil
		}
	}
}

type commentQueryRow struct {
	commentID int64
	seq       int64
	created   sql.NullString
}

func commentQueryBatch(tx *gorm.DB, id ProjectID, issue int, after, through, cursorSeq, cursorComment int64) ([]commentQueryRow, error) {
	rows, err := tx.Raw(
		`SELECT comment_id, seq, created_at FROM external_issue_comments
		 WHERE project_id = ? AND issue = ? AND seq > ? AND seq <= ?
		   AND (seq > ? OR (seq = ? AND comment_id > ?))
		 ORDER BY seq ASC, comment_id ASC
		 LIMIT ?`,
		id, issue, after, through, cursorSeq, cursorSeq, cursorComment, commentExceptBatch,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	batch := make([]commentQueryRow, 0, commentExceptBatch)
	for rows.Next() {
		var row commentQueryRow
		if err := rows.Scan(&row.commentID, &row.seq, &row.created); err != nil {
			return nil, err
		}
		batch = append(batch, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return batch, nil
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
