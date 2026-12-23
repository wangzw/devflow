package external

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"
)

const (
	commentsPartName    = "comments"
	commentsReadName    = "comments"
	commentsSinceKey    = "comments.since"
	commentsBaselineKey = "comments.baseline"
	commentsCursorKey   = "comments.cursor"
	commentOverlap      = 5 * time.Minute
	commentGhostAuthor  = "ghost"
	commentMaxPages     = 10
	commentMaxDuration  = 60 * time.Second
)

func (m *module) registerComments() {
	m.register(part{
		source: SourceGitHub,
		name:   commentsPartName,
		read:   m.readComments,
	})
}

type githubIssueComment struct {
	ID        int64              `json:"id"`
	Body      string             `json:"body"`
	User      *githubCommentUser `json:"user"`
	CreatedAt time.Time          `json:"created_at"`
	UpdatedAt time.Time          `json:"updated_at"`
	HTMLURL   string             `json:"html_url"`
	IssueURL  string             `json:"issue_url"`
}

type githubCommentUser struct {
	Login string `json:"login"`
}

type commentRecord struct {
	id        int64
	createdAt time.Time
	updatedAt time.Time
	pull      bool
}

type commentEvent struct {
	at   time.Time
	data IssueCommentData
}

func issueCommentChange(raw []byte, project string, baseline time.Time) (commentRecord, IssueCommentData, bool, error) {
	var payload githubIssueComment
	if err := json.Unmarshal(raw, &payload); err != nil {
		return commentRecord{}, IssueCommentData{}, false, fmt.Errorf("failed to parse GitHub comment: %w", err)
	}
	isPull, err := commentIsPullRequest(payload.HTMLURL)
	if err != nil {
		return commentRecord{}, IssueCommentData{}, false, err
	}
	record := commentRecord{
		id:        payload.ID,
		createdAt: payload.CreatedAt.UTC().Truncate(time.Second),
		updatedAt: payload.UpdatedAt.UTC().Truncate(time.Second),
		pull:      isPull,
	}
	if record.pull {
		return record, IssueCommentData{}, false, nil
	}
	if record.createdAt.Before(baseline) {
		return record, IssueCommentData{}, false, nil
	}
	issue, matches, err := issueNumberForProject(payload.IssueURL, project)
	if err != nil {
		return record, IssueCommentData{}, false, err
	}
	if !matches {
		return record, IssueCommentData{}, false, nil
	}
	author := commentGhostAuthor
	if payload.User != nil && payload.User.Login != "" {
		author = payload.User.Login
	}
	return record, IssueCommentData{
		Issue:     issue,
		CommentID: payload.ID,
		Author:    author,
		Body:      payload.Body,
		URL:       payload.HTMLURL,
	}, true, nil
}

func commentIsPullRequest(raw string) (bool, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false, fmt.Errorf("comment html_url is invalid: %w", err)
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 4 || parts[0] == "" || parts[1] == "" {
		return false, fmt.Errorf("comment html_url is invalid: %s", raw)
	}
	switch parts[2] {
	case "pull":
		return true, nil
	case "issues":
		return false, nil
	default:
		return false, fmt.Errorf("comment html_url has no issue or pull path: %s", raw)
	}
}

func issueNumberForProject(raw, project string) (int, bool, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return 0, false, fmt.Errorf("comment issue_url is invalid: %w", err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return 0, false, fmt.Errorf("comment issue_url is invalid: %s", raw)
	}
	path := strings.TrimSuffix(parsed.Path, "/")
	const marker = "/issues/"
	index := strings.LastIndex(path, marker)
	if index < 0 {
		return 0, false, fmt.Errorf("comment issue_url has no issue number: %s", raw)
	}
	text := path[index+len(marker):]
	if text == "" || strings.Contains(text, "/") {
		return 0, false, fmt.Errorf("comment issue_url has no issue number: %s", raw)
	}
	number, err := strconv.Atoi(text)
	if err != nil || number < 1 {
		return 0, false, fmt.Errorf("comment issue_url has an invalid issue number: %s", raw)
	}
	owner, repo, ok := commentURLRepository(path[:index])
	if !ok {
		return 0, false, fmt.Errorf("comment issue_url has no repository: %s", raw)
	}
	expectedOwner, expectedRepo, ok := strings.Cut(project, "/")
	if !ok || expectedOwner == "" || expectedRepo == "" {
		return 0, false, fmt.Errorf("project name %q is invalid", project)
	}
	if !strings.EqualFold(owner, expectedOwner) || !strings.EqualFold(repo, expectedRepo) {
		return 0, false, nil
	}
	return number, true, nil
}

func commentURLRepository(prefix string) (string, string, bool) {
	parts := strings.Split(strings.Trim(prefix, "/"), "/")
	switch {
	case len(parts) == 3 && parts[0] == "repos":
		return parts[1], parts[2], parts[1] != "" && parts[2] != ""
	case len(parts) == 2:
		return parts[0], parts[1], parts[0] != "" && parts[1] != ""
	default:
		return "", "", false
	}
}

func commentUpdated(raw json.RawMessage) time.Time {
	var header struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return time.Time{}
	}
	return header.UpdatedAt.UTC().Truncate(time.Second)
}

type commentPosition struct {
	since    time.Time
	baseline time.Time
	cursor   *commentCursor
}

type commentCursor struct {
	since time.Time
	page  int
}

type commentCursorText struct {
	Since string `json:"since"`
	Page  int    `json:"page"`
}

func parseCommentTime(text string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, fmt.Errorf("comment position %q has an invalid format: %w", text, err)
	}
	return parsed.UTC().Truncate(time.Second), nil
}

func parseCommentCursor(text string) (commentCursor, error) {
	var raw commentCursorText
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return commentCursor{}, fmt.Errorf("comment cursor has invalid JSON: %w", err)
	}
	if raw.Page < 1 {
		return commentCursor{}, fmt.Errorf("comment cursor page %d is invalid", raw.Page)
	}
	since, err := parseCommentTime(raw.Since)
	if err != nil {
		return commentCursor{}, err
	}
	return commentCursor{since: since, page: raw.Page}, nil
}

func encodeCommentCursor(cursor commentCursor) (string, error) {
	raw, err := json.Marshal(commentCursorText{
		Since: cursor.since.UTC().Format(time.RFC3339),
		Page:  cursor.page,
	})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func resolveCommentPosition(ctx context.Context, project Project, positions positions, now time.Time) commentPosition {
	floor := project.RegisteredAt.UTC().Truncate(time.Second)
	roundStart := now.UTC().Truncate(time.Second)
	bad := false

	var since time.Time
	if text := positions.Get(commentsSinceKey); text == "" {
		since = floor
	} else if parsed, err := parseCommentTime(text); err != nil {
		speedlog.FromContext(ctx).Warn("comment position cannot be parsed; resetting comment positions", "project", project.Name, "key", commentsSinceKey)
		bad = true
	} else {
		since = parsed
		if since.Before(floor) {
			since = floor
		}
	}

	var baseline time.Time
	hasBaseline := false
	if text := positions.Get(commentsBaselineKey); text == "" {
		hasBaseline = false
	} else if parsed, err := parseCommentTime(text); err != nil {
		speedlog.FromContext(ctx).Warn("comment position cannot be parsed; resetting comment positions", "project", project.Name, "key", commentsBaselineKey)
		bad = true
	} else {
		baseline = parsed
		hasBaseline = true
	}

	if bad {
		return commentPosition{since: roundStart, baseline: roundStart}
	}

	var cursor *commentCursor
	if text := positions.Get(commentsCursorKey); text != "" {
		parsed, err := parseCommentCursor(text)
		if err != nil {
			speedlog.FromContext(ctx).Warn("comment cursor cannot be parsed; ignoring stored cursor", "project", project.Name, "key", commentsCursorKey)
		} else {
			cursor = &parsed
		}
	}

	if !hasBaseline {
		baseline = since
	}
	return commentPosition{since: since, baseline: baseline, cursor: cursor}
}

func setRegistrationCommentPositions(tx *gorm.DB, id ProjectID, at time.Time) error {
	row, err := loadPositionRow(tx, id, string(SourceGitHub))
	if err != nil {
		return err
	}
	positions, err := decodePositions(row.positions)
	if err != nil {
		return err
	}
	stamp := at.UTC().Truncate(time.Second).Format(time.RFC3339)
	positions[commentsSinceKey] = stamp
	positions[commentsBaselineKey] = stamp
	encoded, err := encodePositions(positions)
	if err != nil {
		return err
	}
	row.positions = encoded
	return savePositionRow(tx, id, string(SourceGitHub), row)
}

func (m *module) readComments(ctx context.Context, in roundInput) (apply, error) {
	startedAt := m.clock.Now()
	pos := resolveCommentPosition(ctx, in.Project, in.Positions, startedAt)

	startSince := pos.since
	startPage := 1
	if pos.cursor != nil {
		startSince = pos.cursor.since
		startPage = pos.cursor.page
	}
	path := repositoryAPIPath(in.Project.Name) + "/issues/comments"
	budget := &listBudget{
		maxRequests: commentMaxPages,
		maxDuration: commentMaxDuration,
		started:     startedAt,
		now:         func() time.Time { return m.clock.Now().UTC() },
	}
	items, complete, next, err := listUpdatedBounded[json.RawMessage](ctx, m, path, nil, startSince, commentUpdated, budget, startPage)
	if err != nil {
		return nil, readFailed(commentsReadName, err)
	}

	pending := make([]commentEvent, 0)
	pendingIndex := make(map[int64]int)
	var latest time.Time
	for _, raw := range items {
		record, data, eligible, changeErr := issueCommentChange(raw, in.Project.Name, pos.baseline)
		if changeErr != nil {
			return nil, readFailed(commentsReadName, changeErr)
		}
		if latest.IsZero() || record.updatedAt.After(latest) {
			latest = record.updatedAt
		}
		if !eligible {
			continue
		}
		if index, ok := pendingIndex[record.id]; ok {
			pending[index] = commentEvent{at: record.createdAt, data: data}
		} else {
			pendingIndex[record.id] = len(pending)
			pending = append(pending, commentEvent{at: record.createdAt, data: data})
		}
	}

	nextSince := pos.since
	if complete {
		candidate := startedAt.UTC().Truncate(time.Second).Add(-commentOverlap)
		if candidate.After(nextSince) {
			nextSince = candidate
		}
	} else if !latest.IsZero() {
		candidate := latest.Add(-commentOverlap)
		if candidate.After(nextSince) {
			nextSince = candidate
		}
	}

	sinceText := nextSince.UTC().Format(time.RFC3339)
	baselineText := pos.baseline.UTC().Format(time.RFC3339)
	cursorText := ""
	if !complete {
		encoded, err := encodeCommentCursor(commentCursor(next))
		if err != nil {
			return nil, readFailed(commentsReadName, err)
		}
		cursorText = encoded
	}
	return func(w *snapshotWriter) error {
		if err := w.storeIssueComments(pending); err != nil {
			return err
		}
		if err := w.SetPosition(commentsSinceKey, sinceText); err != nil {
			return err
		}
		if err := w.SetPosition(commentsBaselineKey, baselineText); err != nil {
			return err
		}
		return w.SetPosition(commentsCursorKey, cursorText)
	}, nil
}

func (w *snapshotWriter) storeIssueComments(pending []commentEvent) error {
	if len(pending) == 0 {
		return nil
	}
	existing, err := existingIssueCommentIDs(w.tx, w.project, pending)
	if err != nil {
		return err
	}
	for _, event := range pending {
		id := event.data.CommentID
		if existing[id] {
			continue
		}
		seq, err := w.emit(ChangeIssueComment, event.at, event.data)
		if err != nil {
			return err
		}
		if err := w.tx.Exec(
			`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq) VALUES (?, ?, ?, ?, ?)`,
			w.project, id, event.data.Issue, timeText(event.at), seq,
		).Error; err != nil {
			return err
		}
		existing[id] = true
	}
	return nil
}

func existingIssueCommentIDs(tx *gorm.DB, project ProjectID, pending []commentEvent) (map[int64]bool, error) {
	out := make(map[int64]bool, len(pending))
	ids := make([]int64, len(pending))
	for i, event := range pending {
		ids[i] = event.data.CommentID
	}
	const chunkSize = 500
	for start := 0; start < len(ids); start += chunkSize {
		end := min(start+chunkSize, len(ids))
		chunk := ids[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(chunk)), ", ")
		args := make([]any, 1, len(chunk)+1)
		args[0] = project
		for _, id := range chunk {
			args = append(args, id)
		}
		var found []int64
		if err := tx.Raw(
			`SELECT comment_id FROM external_issue_comments WHERE project_id = ? AND comment_id IN (`+placeholders+`)`,
			args...,
		).Scan(&found).Error; err != nil {
			return nil, err
		}
		for _, id := range found {
			out[id] = true
		}
	}
	return out, nil
}
