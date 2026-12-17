package external

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	commentsPartName     = "comments"
	commentsReadName     = "comments"
	commentsSinceKey     = "comments.since"
	commentsProcessedKey = "comments.processed"
	commentOverlap       = 5 * time.Minute
	commentGhostAuthor   = "ghost"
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

func issueCommentChange(raw []byte, since time.Time) (commentRecord, IssueCommentData, bool, error) {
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
	if record.createdAt.Before(since) {
		return record, IssueCommentData{}, false, nil
	}
	issue, err := issueNumberFromCommentURL(payload.IssueURL)
	if err != nil {
		return record, IssueCommentData{}, false, err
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

func issueNumberFromCommentURL(raw string) (int, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return 0, fmt.Errorf("comment issue_url is invalid: %w", err)
	}
	path := strings.TrimSuffix(parsed.Path, "/")
	const marker = "/issues/"
	index := strings.LastIndex(path, marker)
	if index < 0 {
		return 0, fmt.Errorf("comment issue_url has no issue number: %s", raw)
	}
	text := path[index+len(marker):]
	if text == "" || strings.Contains(text, "/") {
		return 0, fmt.Errorf("comment issue_url has no issue number: %s", raw)
	}
	number, err := strconv.Atoi(text)
	if err != nil || number < 1 {
		return 0, fmt.Errorf("comment issue_url has an invalid issue number: %s", raw)
	}
	return number, nil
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

func commentStartTime(project Project, positions positions) (time.Time, error) {
	floor := project.RegisteredAt.UTC().Truncate(time.Second)
	text := positions.Get(commentsSinceKey)
	if text == "" {
		return floor, nil
	}
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, fmt.Errorf("comment start time %q has an invalid format: %w", text, err)
	}
	since := parsed.UTC().Truncate(time.Second)
	if since.Before(floor) {
		since = floor
	}
	return since, nil
}

func decodeProcessedComments(text string) (map[int64]time.Time, error) {
	processed := make(map[int64]time.Time)
	if text == "" || text == "null" {
		return processed, nil
	}
	if err := json.Unmarshal([]byte(text), &processed); err != nil {
		return nil, fmt.Errorf("processed comment IDs have an invalid format: %w", err)
	}
	if processed == nil {
		processed = make(map[int64]time.Time)
	}
	return processed, nil
}

func encodeProcessedComments(processed map[int64]time.Time) (string, error) {
	if len(processed) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(processed)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func (m *module) readComments(ctx context.Context, in roundInput) (apply, error) {
	since, err := commentStartTime(in.Project, in.Positions)
	if err != nil {
		return nil, readFailed(commentsReadName, err)
	}
	processed, err := decodeProcessedComments(in.Positions.Get(commentsProcessedKey))
	if err != nil {
		return nil, readFailed(commentsReadName, err)
	}

	path := repositoryAPIPath(in.Project.Name) + "/issues/comments"
	items, err := listUpdated[json.RawMessage](ctx, m.gh, path, nil, since, commentUpdated)
	if err != nil {
		return nil, readFailed(commentsReadName, err)
	}

	pending := make([]commentEvent, 0)
	pendingIndex := make(map[int64]int)
	var latest time.Time
	for _, raw := range items {
		record, data, emit, changeErr := issueCommentChange(raw, since)
		if changeErr != nil {
			return nil, readFailed(commentsReadName, changeErr)
		}
		if latest.IsZero() || record.updatedAt.After(latest) {
			latest = record.updatedAt
		}
		if record.pull {
			continue
		}
		if !emit {
			delete(processed, record.id)
			continue
		}
		if index, ok := pendingIndex[record.id]; ok {
			pending[index] = commentEvent{at: record.createdAt, data: data}
		} else if _, seen := processed[record.id]; !seen {
			pendingIndex[record.id] = len(pending)
			pending = append(pending, commentEvent{at: record.createdAt, data: data})
		}
		processed[record.id] = record.updatedAt
	}

	nextSince := since
	if !latest.IsZero() {
		if candidate := latest.Add(-commentOverlap); candidate.After(nextSince) {
			nextSince = candidate
		}
	}
	for id, updated := range processed {
		if updated.Before(nextSince) {
			delete(processed, id)
		}
	}
	sinceText := nextSince.UTC().Format(time.RFC3339)
	processedText, err := encodeProcessedComments(processed)
	if err != nil {
		return nil, readFailed(commentsReadName, err)
	}

	return func(w *snapshotWriter) error {
		for _, event := range pending {
			if err := w.Emit(ChangeIssueComment, event.at, event.data); err != nil {
				return err
			}
		}
		if err := w.SetPosition(commentsSinceKey, sinceText); err != nil {
			return err
		}
		return w.SetPosition(commentsProcessedKey, processedText)
	}, nil
}
