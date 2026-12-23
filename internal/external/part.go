package external

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

type part struct {
	source Source
	name   string
	read   func(ctx context.Context, in roundInput) (apply, error)
}

type roundInput struct {
	Project   Project
	Clone     string
	Clones    []cloneRow
	Positions positions
	Snapshot  Facts
	startedAt time.Time
}

type apply func(w *snapshotWriter) error

type positions interface {
	Get(key string) string
}

type snapshotWriter struct {
	tx      *gorm.DB
	project ProjectID
	emitted bool
	readErr error
}

type ciRound struct {
	CIRound
	CreatedAt time.Time
	Run       int64
	Announced int
	Result    string
}

type readError struct {
	What   string
	Reason string
	Err    error
}

func (e *readError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return "cannot read " + e.What + ": " + e.Reason
}

func (e *readError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func readFailed(what string, err error) error {
	if err == nil {
		return nil
	}
	var existing *readError
	if errors.As(err, &existing) {
		return err
	}
	reason := err.Error()
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr.Detail != "" {
		reason = strings.ReplaceAll(reason, appErr.Error(), appErr.Detail)
	}
	return &readError{What: what, Reason: reason, Err: err}
}

func (m *module) register(p part) {
	m.parts = append(m.parts, p)
}

func (m *module) registerParts() {
	m.registerIssueParts()
	m.registerCIPart()
	m.registerRemotePart()
	m.registerClonePart()
}

const snapshotTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

func timeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(snapshotTimeLayout)
}

func nullableText(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func parseTimeText(text string) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}
	parsed, err := time.Parse(snapshotTimeLayout, text)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.UTC(), nil
}

func validText(value sql.NullString) string {
	if !value.Valid {
		return ""
	}
	return value.String
}

func encodeJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func decodeStrings(text string) ([]string, error) {
	var values []string
	if text == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(text), &values); err != nil {
		return nil, err
	}
	return values, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

type issueRow struct {
	number     int
	title      string
	open       int
	labels     string
	issueType  string
	createdAt  string
	closedAt   string
	reopenedAt string
}

func makeIssueRow(issue Issue) (issueRow, error) {
	labels, err := encodeJSON(issue.StateLabels)
	if err != nil {
		return issueRow{}, err
	}
	return issueRow{
		number:     issue.Number,
		title:      issue.Title,
		open:       boolInt(issue.Open),
		labels:     labels,
		issueType:  issue.Type,
		createdAt:  timeText(issue.CreatedAt),
		closedAt:   timeText(issue.ClosedAt),
		reopenedAt: timeText(issue.ReopenedAt),
	}, nil
}

func (r issueRow) issue() (Issue, error) {
	labels, err := decodeStrings(r.labels)
	if err != nil {
		return Issue{}, err
	}
	createdAt, err := parseTimeText(r.createdAt)
	if err != nil {
		return Issue{}, err
	}
	closedAt, err := parseTimeText(r.closedAt)
	if err != nil {
		return Issue{}, err
	}
	reopenedAt, err := parseTimeText(r.reopenedAt)
	if err != nil {
		return Issue{}, err
	}
	return Issue{
		Number:      r.number,
		Title:       r.title,
		Open:        r.open != 0,
		StateLabels: labels,
		Type:        r.issueType,
		CreatedAt:   createdAt,
		ClosedAt:    closedAt,
		ReopenedAt:  reopenedAt,
	}, nil
}

func loadIssueRows(tx *gorm.DB, id ProjectID) (map[int]issueRow, error) {
	rows, err := tx.Raw(
		`SELECT number, title, is_open, state_labels, type, created_at, closed_at, reopened_at
		 FROM external_issues WHERE project_id = ? ORDER BY number`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int]issueRow)
	for rows.Next() {
		var row issueRow
		var createdAt, closedAt, reopenedAt sql.NullString
		if err := rows.Scan(&row.number, &row.title, &row.open, &row.labels, &row.issueType, &createdAt, &closedAt, &reopenedAt); err != nil {
			return nil, err
		}
		row.createdAt = validText(createdAt)
		row.closedAt = validText(closedAt)
		row.reopenedAt = validText(reopenedAt)
		out[row.number] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func issuesFromRows(rows map[int]issueRow) ([]Issue, error) {
	numbers := make([]int, 0, len(rows))
	for number := range rows {
		numbers = append(numbers, number)
	}
	sort.Ints(numbers)
	out := make([]Issue, 0, len(numbers))
	for _, number := range numbers {
		issue, err := rows[number].issue()
		if err != nil {
			return nil, err
		}
		out = append(out, issue)
	}
	return out, nil
}

func (w *snapshotWriter) Issues() ([]Issue, error) {
	rows, err := loadIssueRows(w.tx, w.project)
	if err != nil {
		return nil, err
	}
	return issuesFromRows(rows)
}

func (w *snapshotWriter) PutIssues(in []Issue) error {
	desired := make(map[int]issueRow, len(in))
	for _, issue := range in {
		row, err := makeIssueRow(issue)
		if err != nil {
			return err
		}
		desired[row.number] = row
	}
	existing, err := loadIssueRows(w.tx, w.project)
	if err != nil {
		return err
	}
	numbers := make([]int, 0, len(desired))
	for number := range desired {
		numbers = append(numbers, number)
	}
	sort.Ints(numbers)
	changed := make([]issueRow, 0, len(numbers))
	for _, number := range numbers {
		if old, ok := existing[number]; ok && old == desired[number] {
			continue
		}
		changed = append(changed, desired[number])
	}
	if len(changed) == 0 {
		return nil
	}

	const batchSize = 100
	for start := 0; start < len(changed); start += batchSize {
		end := min(start+batchSize, len(changed))
		chunk := changed[start:end]
		var query strings.Builder
		query.WriteString(`INSERT INTO external_issues (project_id, number, title, is_open, state_labels, type, created_at, closed_at, reopened_at) VALUES `)
		args := make([]any, 0, len(chunk)*9)
		for i, row := range chunk {
			if i > 0 {
				query.WriteString(", ")
			}
			query.WriteString("(?, ?, ?, ?, ?, ?, ?, ?, ?)")
			args = append(args, w.project, row.number, row.title, row.open, row.labels, row.issueType, nullableText(row.createdAt), nullableText(row.closedAt), nullableText(row.reopenedAt))
		}
		query.WriteString(` ON CONFLICT (project_id, number) DO UPDATE SET
			title = excluded.title, is_open = excluded.is_open, state_labels = excluded.state_labels,
			type = excluded.type, created_at = excluded.created_at,
			closed_at = excluded.closed_at, reopened_at = excluded.reopened_at`)
		if err := w.tx.Exec(query.String(), args...).Error; err != nil {
			return err
		}
	}
	return nil
}

func (w *snapshotWriter) DeleteIssues(numbers []int) error {
	if len(numbers) == 0 {
		return nil
	}
	seen := make(map[int]struct{}, len(numbers))
	unique := make([]int, 0, len(numbers))
	for _, number := range numbers {
		if _, ok := seen[number]; ok {
			continue
		}
		seen[number] = struct{}{}
		unique = append(unique, number)
	}
	sort.Ints(unique)

	const chunkSize = 500
	for start := 0; start < len(unique); start += chunkSize {
		end := min(start+chunkSize, len(unique))
		chunk := unique[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(chunk)), ", ")
		args := make([]any, 1, len(chunk)+1)
		args[0] = w.project
		for _, number := range chunk {
			args = append(args, number)
		}
		var count int64
		if err := w.tx.Raw(
			`SELECT count(*) FROM external_issues WHERE project_id = ? AND number IN (`+placeholders+`)`,
			args...,
		).Scan(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			continue
		}
		if err := w.tx.Exec(
			`DELETE FROM external_issues WHERE project_id = ? AND number IN (`+placeholders+`)`,
			args...,
		).Error; err != nil {
			return err
		}
	}
	return nil
}

type branchKey struct {
	name   string
	remote int
	clone  string
}

type branchRow struct {
	name       string
	remote     int
	clone      string
	commit     string
	changedAt  string
	appearedAt string
}

func compareBranchKey(a, b branchKey) int {
	if c := strings.Compare(a.name, b.name); c != 0 {
		return c
	}
	if a.remote != b.remote {
		return a.remote - b.remote
	}
	return strings.Compare(a.clone, b.clone)
}

func loadBranchRows(tx *gorm.DB, id ProjectID) (map[branchKey]branchRow, error) {
	rows, err := tx.Raw(
		`SELECT name, remote, clone, "commit", changed_at, appeared_at
		 FROM external_branches WHERE project_id = ?`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[branchKey]branchRow)
	for rows.Next() {
		var row branchRow
		var changedAt, appearedAt sql.NullString
		if err := rows.Scan(&row.name, &row.remote, &row.clone, &row.commit, &changedAt, &appearedAt); err != nil {
			return nil, err
		}
		row.changedAt = validText(changedAt)
		row.appearedAt = validText(appearedAt)
		out[branchKey{name: row.name, remote: row.remote, clone: row.clone}] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func branchesFromRows(rows map[branchKey]branchRow) ([]Branch, error) {
	byName := make(map[string]*Branch)
	names := make([]string, 0)
	for key, row := range rows {
		changedAt, err := parseTimeText(row.changedAt)
		if err != nil {
			return nil, err
		}
		appearedAt, err := parseTimeText(row.appearedAt)
		if err != nil {
			return nil, err
		}
		branch, ok := byName[key.name]
		if !ok {
			branch = &Branch{Name: key.name, AppearedAt: appearedAt, Places: make([]Place, 0)}
			byName[key.name] = branch
			names = append(names, key.name)
		}
		branch.Places = append(branch.Places, Place{
			Remote:    key.remote != 0,
			Clone:     key.clone,
			Commit:    row.commit,
			ChangedAt: changedAt,
		})
	}
	sort.Strings(names)
	out := make([]Branch, 0, len(names))
	for _, name := range names {
		branch := byName[name]
		sort.Slice(branch.Places, func(i, j int) bool {
			a, b := branch.Places[i], branch.Places[j]
			if a.Clone != b.Clone {
				return a.Clone < b.Clone
			}
			if a.Remote != b.Remote {
				return !a.Remote
			}
			return a.Commit < b.Commit
		})
		out = append(out, *branch)
	}
	return out, nil
}

func (w *snapshotWriter) Branches() ([]Branch, error) {
	rows, err := loadBranchRows(w.tx, w.project)
	if err != nil {
		return nil, err
	}
	return branchesFromRows(rows)
}

func (w *snapshotWriter) PutBranches(all []Branch) error {
	desired := make(map[branchKey]branchRow)
	for _, branch := range all {
		appearedAt := timeText(branch.AppearedAt)
		for _, place := range branch.Places {
			remote := boolInt(place.Remote)
			key := branchKey{name: branch.Name, remote: remote, clone: place.Clone}
			desired[key] = branchRow{
				name:       branch.Name,
				remote:     remote,
				clone:      place.Clone,
				commit:     place.Commit,
				changedAt:  timeText(place.ChangedAt),
				appearedAt: appearedAt,
			}
		}
	}
	existing, err := loadBranchRows(w.tx, w.project)
	if err != nil {
		return err
	}

	removed := make([]branchKey, 0)
	for key := range existing {
		if _, ok := desired[key]; !ok {
			removed = append(removed, key)
		}
	}
	sort.Slice(removed, func(i, j int) bool { return compareBranchKey(removed[i], removed[j]) < 0 })
	for _, key := range removed {
		if err := w.tx.Exec(
			`DELETE FROM external_branches WHERE project_id = ? AND name = ? AND remote = ? AND clone = ?`,
			w.project, key.name, key.remote, key.clone,
		).Error; err != nil {
			return err
		}
	}

	keys := make([]branchKey, 0, len(desired))
	for key := range desired {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return compareBranchKey(keys[i], keys[j]) < 0 })
	for _, key := range keys {
		row := desired[key]
		old, exists := existing[key]
		if exists && old == row {
			continue
		}
		if exists {
			if err := w.tx.Exec(
				`UPDATE external_branches SET "commit" = ?, changed_at = ?, appeared_at = ?
				 WHERE project_id = ? AND name = ? AND remote = ? AND clone = ?`,
				row.commit, nullableText(row.changedAt), nullableText(row.appearedAt),
				w.project, key.name, key.remote, key.clone,
			).Error; err != nil {
				return err
			}
			continue
		}
		if err := w.tx.Exec(
			`INSERT INTO external_branches (project_id, name, remote, clone, "commit", changed_at, appeared_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			w.project, row.name, row.remote, row.clone, row.commit,
			nullableText(row.changedAt), nullableText(row.appearedAt),
		).Error; err != nil {
			return err
		}
	}
	return nil
}

type worktreeKey struct {
	clone string
	path  string
}

type worktreeRow struct {
	clone      string
	path       string
	branch     string
	commit     string
	appearedAt string
}

func compareWorktreeKey(a, b worktreeKey) int {
	if c := strings.Compare(a.clone, b.clone); c != 0 {
		return c
	}
	return strings.Compare(a.path, b.path)
}

func loadWorktreeRows(tx *gorm.DB, id ProjectID) (map[worktreeKey]worktreeRow, error) {
	rows, err := tx.Raw(
		`SELECT clone, path, branch, "commit", appeared_at
		 FROM external_worktrees WHERE project_id = ? ORDER BY clone, path`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[worktreeKey]worktreeRow)
	for rows.Next() {
		var row worktreeRow
		var appearedAt sql.NullString
		if err := rows.Scan(&row.clone, &row.path, &row.branch, &row.commit, &appearedAt); err != nil {
			return nil, err
		}
		row.appearedAt = validText(appearedAt)
		out[worktreeKey{clone: row.clone, path: row.path}] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func worktreesFromRows(rows map[worktreeKey]worktreeRow) ([]Worktree, error) {
	keys := make([]worktreeKey, 0, len(rows))
	for key := range rows {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return compareWorktreeKey(keys[i], keys[j]) < 0 })
	out := make([]Worktree, 0, len(keys))
	for _, key := range keys {
		row := rows[key]
		appearedAt, err := parseTimeText(row.appearedAt)
		if err != nil {
			return nil, err
		}
		out = append(out, Worktree{
			Path:       row.path,
			Clone:      row.clone,
			Branch:     row.branch,
			Commit:     row.commit,
			AppearedAt: appearedAt,
		})
	}
	return out, nil
}

func (w *snapshotWriter) Worktrees() ([]Worktree, error) {
	rows, err := loadWorktreeRows(w.tx, w.project)
	if err != nil {
		return nil, err
	}
	return worktreesFromRows(rows)
}

func (w *snapshotWriter) PutWorktrees(all []Worktree) error {
	desired := make(map[worktreeKey]worktreeRow, len(all))
	for _, worktree := range all {
		key := worktreeKey{clone: worktree.Clone, path: worktree.Path}
		desired[key] = worktreeRow{
			clone:      worktree.Clone,
			path:       worktree.Path,
			branch:     worktree.Branch,
			commit:     worktree.Commit,
			appearedAt: timeText(worktree.AppearedAt),
		}
	}
	existing, err := loadWorktreeRows(w.tx, w.project)
	if err != nil {
		return err
	}

	removed := make([]worktreeKey, 0)
	for key := range existing {
		if _, ok := desired[key]; !ok {
			removed = append(removed, key)
		}
	}
	sort.Slice(removed, func(i, j int) bool { return compareWorktreeKey(removed[i], removed[j]) < 0 })
	for _, key := range removed {
		if err := w.tx.Exec(
			`DELETE FROM external_worktrees WHERE project_id = ? AND clone = ? AND path = ?`,
			w.project, key.clone, key.path,
		).Error; err != nil {
			return err
		}
	}

	keys := make([]worktreeKey, 0, len(desired))
	for key := range desired {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return compareWorktreeKey(keys[i], keys[j]) < 0 })
	for _, key := range keys {
		row := desired[key]
		old, exists := existing[key]
		if exists && old == row {
			continue
		}
		if exists {
			if err := w.tx.Exec(
				`UPDATE external_worktrees SET branch = ?, "commit" = ?, appeared_at = ?
				 WHERE project_id = ? AND clone = ? AND path = ?`,
				row.branch, row.commit, nullableText(row.appearedAt),
				w.project, key.clone, key.path,
			).Error; err != nil {
				return err
			}
			continue
		}
		if err := w.tx.Exec(
			`INSERT INTO external_worktrees (project_id, clone, path, branch, "commit", appeared_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			w.project, row.clone, row.path, row.branch, row.commit, nullableText(row.appearedAt),
		).Error; err != nil {
			return err
		}
	}
	return nil
}

type pullRequestRow struct {
	number     int
	title      string
	branch     string
	commit     string
	openedAt   string
	appearedAt string
}

func loadPullRequestRows(tx *gorm.DB, id ProjectID) (map[int]pullRequestRow, error) {
	rows, err := tx.Raw(
		`SELECT number, title, branch, "commit", opened_at, appeared_at
		 FROM external_pull_requests WHERE project_id = ? ORDER BY number`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int]pullRequestRow)
	for rows.Next() {
		var row pullRequestRow
		var openedAt, appearedAt sql.NullString
		if err := rows.Scan(&row.number, &row.title, &row.branch, &row.commit, &openedAt, &appearedAt); err != nil {
			return nil, err
		}
		row.openedAt = validText(openedAt)
		row.appearedAt = validText(appearedAt)
		out[row.number] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func pullRequestsFromRows(rows map[int]pullRequestRow) ([]PullRequest, error) {
	numbers := make([]int, 0, len(rows))
	for number := range rows {
		numbers = append(numbers, number)
	}
	sort.Ints(numbers)
	out := make([]PullRequest, 0, len(numbers))
	for _, number := range numbers {
		row := rows[number]
		openedAt, err := parseTimeText(row.openedAt)
		if err != nil {
			return nil, err
		}
		appearedAt, err := parseTimeText(row.appearedAt)
		if err != nil {
			return nil, err
		}
		out = append(out, PullRequest{
			Number:     row.number,
			Title:      row.title,
			Branch:     row.branch,
			Commit:     row.commit,
			OpenedAt:   openedAt,
			AppearedAt: appearedAt,
		})
	}
	return out, nil
}

func (w *snapshotWriter) PullRequests() ([]PullRequest, error) {
	rows, err := loadPullRequestRows(w.tx, w.project)
	if err != nil {
		return nil, err
	}
	return pullRequestsFromRows(rows)
}

func (w *snapshotWriter) PutPullRequests(open []PullRequest) error {
	desired := make(map[int]pullRequestRow, len(open))
	for _, pull := range open {
		desired[pull.Number] = pullRequestRow{
			number:     pull.Number,
			title:      pull.Title,
			branch:     pull.Branch,
			commit:     pull.Commit,
			openedAt:   timeText(pull.OpenedAt),
			appearedAt: timeText(pull.AppearedAt),
		}
	}
	existing, err := loadPullRequestRows(w.tx, w.project)
	if err != nil {
		return err
	}

	removed := make([]int, 0)
	for number := range existing {
		if _, ok := desired[number]; !ok {
			removed = append(removed, number)
		}
	}
	sort.Ints(removed)
	for _, number := range removed {
		if err := w.tx.Exec(
			`DELETE FROM external_pull_requests WHERE project_id = ? AND number = ?`,
			w.project, number,
		).Error; err != nil {
			return err
		}
	}

	numbers := make([]int, 0, len(desired))
	for number := range desired {
		numbers = append(numbers, number)
	}
	sort.Ints(numbers)
	for _, number := range numbers {
		row := desired[number]
		old, exists := existing[number]
		if exists && old == row {
			continue
		}
		if exists {
			if err := w.tx.Exec(
				`UPDATE external_pull_requests SET title = ?, branch = ?, "commit" = ?, opened_at = ?, appeared_at = ?
				 WHERE project_id = ? AND number = ?`,
				row.title, row.branch, row.commit, nullableText(row.openedAt), nullableText(row.appearedAt),
				w.project, number,
			).Error; err != nil {
				return err
			}
			continue
		}
		if err := w.tx.Exec(
			`INSERT INTO external_pull_requests (project_id, number, title, branch, "commit", opened_at, appeared_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			w.project, row.number, row.title, row.branch, row.commit,
			nullableText(row.openedAt), nullableText(row.appearedAt),
		).Error; err != nil {
			return err
		}
	}
	return nil
}

type targetCommitRow struct {
	commit   string
	position int
	subject  string
	author   string
	seenAt   string
}

func loadTargetCommitRows(tx *gorm.DB, id ProjectID) (map[string]targetCommitRow, error) {
	rows, err := tx.Raw(
		`SELECT "commit", position, subject, author, seen_at
		 FROM external_target_commits WHERE project_id = ? ORDER BY position, "commit"`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]targetCommitRow)
	for rows.Next() {
		var row targetCommitRow
		var seenAt sql.NullString
		if err := rows.Scan(&row.commit, &row.position, &row.subject, &row.author, &seenAt); err != nil {
			return nil, err
		}
		row.seenAt = validText(seenAt)
		out[row.commit] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func targetCommitsFromRows(rows map[string]targetCommitRow) ([]TargetCommit, error) {
	ordered := make([]targetCommitRow, 0, len(rows))
	for _, row := range rows {
		ordered = append(ordered, row)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].position != ordered[j].position {
			return ordered[i].position < ordered[j].position
		}
		return ordered[i].commit < ordered[j].commit
	})
	out := make([]TargetCommit, 0, len(ordered))
	for _, row := range ordered {
		seenAt, err := parseTimeText(row.seenAt)
		if err != nil {
			return nil, err
		}
		out = append(out, TargetCommit{
			Commit:  row.commit,
			Subject: row.subject,
			Author:  row.author,
			SeenAt:  seenAt,
		})
	}
	return out, nil
}

func (w *snapshotWriter) TargetCommits() ([]TargetCommit, error) {
	rows, err := loadTargetCommitRows(w.tx, w.project)
	if err != nil {
		return nil, err
	}
	return targetCommitsFromRows(rows)
}

func (w *snapshotWriter) Target() (target, head, baseline string, err error) {
	var projectTarget, projectBaseline string
	scan := w.tx.Raw(`SELECT target, baseline FROM projects WHERE id = ?`, w.project).Row().Scan(&projectTarget, &projectBaseline)
	if errors.Is(scan, sql.ErrNoRows) {
		return "", "", "", unknownProject(w.tx)
	}
	if scan != nil {
		return "", "", "", scan
	}
	head, err = readTargetHead(w.tx, w.project)
	if err != nil {
		return "", "", "", err
	}
	return projectTarget, head, projectBaseline, nil
}

func (w *snapshotWriter) PutTarget(head, baseline string, commits []TargetCommit) error {
	_, currentHead, currentBaseline, err := w.Target()
	if err != nil {
		return err
	}
	if baseline != currentBaseline {
		if err = w.tx.Exec(`UPDATE projects SET baseline = ? WHERE id = ?`, baseline, w.project).Error; err != nil {
			return err
		}
	}
	if head != currentHead {
		var row positionRow
		row, err = loadPositionRow(w.tx, w.project, string(SourceRemote))
		if err != nil {
			return err
		}
		row.targetHead = head
		if err = savePositionRow(w.tx, w.project, string(SourceRemote), row); err != nil {
			return err
		}
	}

	existing, err := loadTargetCommitRows(w.tx, w.project)
	if err != nil {
		return err
	}
	desired := make(map[string]targetCommitRow, len(commits))
	order := make([]string, 0, len(commits))
	for position, commit := range commits {
		row := targetCommitRow{
			commit:   commit.Commit,
			position: position,
			subject:  commit.Subject,
			author:   commit.Author,
			seenAt:   timeText(commit.SeenAt),
		}
		if _, ok := desired[row.commit]; !ok {
			order = append(order, row.commit)
		}
		desired[row.commit] = row
	}

	removed := make([]string, 0)
	for commit := range existing {
		if _, ok := desired[commit]; !ok {
			removed = append(removed, commit)
		}
	}
	sort.Strings(removed)
	for _, commit := range removed {
		if err := w.tx.Exec(
			`DELETE FROM external_target_commits WHERE project_id = ? AND "commit" = ?`,
			w.project, commit,
		).Error; err != nil {
			return err
		}
	}

	for _, commit := range order {
		row := desired[commit]
		old, exists := existing[commit]
		if exists && old == row {
			continue
		}
		if exists {
			if err := w.tx.Exec(
				`UPDATE external_target_commits SET position = ?, subject = ?, author = ?, seen_at = ?
				 WHERE project_id = ? AND "commit" = ?`,
				row.position, row.subject, row.author, nullableText(row.seenAt), w.project, commit,
			).Error; err != nil {
				return err
			}
			continue
		}
		if err := w.tx.Exec(
			`INSERT INTO external_target_commits (project_id, "commit", position, subject, author, seen_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			w.project, commit, row.position, row.subject, row.author, nullableText(row.seenAt),
		).Error; err != nil {
			return err
		}
	}
	return nil
}

type ciRow struct {
	commit     string
	attempt    int
	announced  int
	run        int64
	startedAt  string
	finishedAt string
	result     string
	failed     string
	url        string
	createdAt  string
}

func makeCIRow(round ciRound) (ciRow, error) {
	failed, err := encodeJSON(round.Failed)
	if err != nil {
		return ciRow{}, err
	}
	return ciRow{
		commit:     round.Commit,
		attempt:    round.Attempt,
		announced:  round.Announced,
		run:        round.Run,
		startedAt:  timeText(round.StartedAt),
		finishedAt: timeText(round.FinishedAt),
		result:     round.Result,
		failed:     failed,
		url:        round.URL,
		createdAt:  timeText(round.CreatedAt),
	}, nil
}

func (r ciRow) round() (ciRound, error) {
	failed, err := decodeStrings(r.failed)
	if err != nil {
		return ciRound{}, err
	}
	startedAt, err := parseTimeText(r.startedAt)
	if err != nil {
		return ciRound{}, err
	}
	finishedAt, err := parseTimeText(r.finishedAt)
	if err != nil {
		return ciRound{}, err
	}
	createdAt, err := parseTimeText(r.createdAt)
	if err != nil {
		return ciRound{}, err
	}
	return ciRound{
		CIRound: CIRound{
			Commit:     r.commit,
			Attempt:    r.attempt,
			StartedAt:  startedAt,
			FinishedAt: finishedAt,
			Failed:     failed,
			URL:        r.url,
		},
		CreatedAt: createdAt,
		Run:       r.run,
		Announced: r.announced,
		Result:    r.result,
	}, nil
}

func loadCIRows(tx *gorm.DB, id ProjectID) (map[string]ciRow, error) {
	rows, err := tx.Raw(
		`SELECT "commit", attempt, announced, "run", started_at, finished_at, result, failed, url, created_at
		 FROM external_target_ci WHERE project_id = ?`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]ciRow)
	for rows.Next() {
		var row ciRow
		var startedAt, finishedAt, createdAt sql.NullString
		if err := rows.Scan(&row.commit, &row.attempt, &row.announced, &row.run, &startedAt, &finishedAt, &row.result, &row.failed, &row.url, &createdAt); err != nil {
			return nil, err
		}
		row.startedAt = validText(startedAt)
		row.finishedAt = validText(finishedAt)
		row.createdAt = validText(createdAt)
		out[row.commit] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func readLatestCIRow(tx *gorm.DB, id ProjectID) (ciRow, bool, error) {
	var row ciRow
	var startedAt, finishedAt, createdAt sql.NullString
	scan := tx.Raw(
		`SELECT "commit", attempt, announced, "run", started_at, finished_at, result, failed, url, created_at
		 FROM external_target_ci WHERE project_id = ?
		 ORDER BY created_at DESC, "run" DESC, "commit" DESC LIMIT 1`, id,
	).Row().Scan(
		&row.commit, &row.attempt, &row.announced, &row.run, &startedAt, &finishedAt,
		&row.result, &row.failed, &row.url, &createdAt,
	)
	if errors.Is(scan, sql.ErrNoRows) {
		return ciRow{}, false, nil
	}
	if scan != nil {
		return ciRow{}, false, scan
	}
	row.startedAt = validText(startedAt)
	row.finishedAt = validText(finishedAt)
	row.createdAt = validText(createdAt)
	return row, true, nil
}

func ciRoundsFromRows(rows map[string]ciRow) ([]ciRound, error) {
	out := make([]ciRound, 0, len(rows))
	for _, row := range rows {
		round, err := row.round()
		if err != nil {
			return nil, err
		}
		out = append(out, round)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		if out[i].Run != out[j].Run {
			return out[i].Run < out[j].Run
		}
		return out[i].Commit < out[j].Commit
	})
	return out, nil
}

func (w *snapshotWriter) CIRounds() ([]ciRound, error) {
	rows, err := loadCIRows(w.tx, w.project)
	if err != nil {
		return nil, err
	}
	return ciRoundsFromRows(rows)
}

func (w *snapshotWriter) PutCIRounds(rounds []ciRound) error {
	if len(rounds) == 0 {
		return nil
	}
	existing, err := loadCIRows(w.tx, w.project)
	if err != nil {
		return err
	}
	for _, round := range rounds {
		row, err := makeCIRow(round)
		if err != nil {
			return err
		}
		if old, ok := existing[row.commit]; ok && old == row {
			continue
		}
		if err := w.tx.Exec(
			`INSERT INTO external_target_ci
				(project_id, "commit", attempt, announced, "run", started_at, finished_at, result, failed, url, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (project_id, "commit") DO UPDATE SET
				attempt = excluded.attempt, announced = excluded.announced, "run" = excluded."run",
				started_at = excluded.started_at, finished_at = excluded.finished_at,
				result = excluded.result, failed = excluded.failed, url = excluded.url, created_at = excluded.created_at`,
			w.project, row.commit, row.attempt, row.announced, row.run, nullableText(row.startedAt),
			nullableText(row.finishedAt), row.result, row.failed, row.url, nullableText(row.createdAt),
		).Error; err != nil {
			return err
		}
		existing[row.commit] = row
	}
	return nil
}

func (w *snapshotWriter) DeleteCIRounds(commits []string) error {
	if len(commits) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(commits))
	unique := make([]string, 0, len(commits))
	for _, commit := range commits {
		if commit == "" {
			continue
		}
		if _, ok := seen[commit]; ok {
			continue
		}
		seen[commit] = struct{}{}
		unique = append(unique, commit)
	}
	sort.Strings(unique)

	const chunkSize = 500
	for start := 0; start < len(unique); start += chunkSize {
		end := min(start+chunkSize, len(unique))
		chunk := unique[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(chunk)), ", ")
		args := make([]any, 1, len(chunk)+1)
		args[0] = w.project
		for _, commit := range chunk {
			args = append(args, commit)
		}
		if err := w.tx.Exec(
			`DELETE FROM external_target_ci WHERE project_id = ? AND "commit" IN (`+placeholders+`)`,
			args...,
		).Error; err != nil {
			return err
		}
	}
	return nil
}

type positionRow struct {
	exists         bool
	readAt         string
	failures       int
	firstFailureAt string
	positions      string
	targetHead     string
	ciFailing      string
	ciFailingSince string
}

func loadPositionRow(tx *gorm.DB, id ProjectID, source string) (positionRow, error) {
	rows, err := tx.Raw(
		`SELECT read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since
		 FROM external_positions WHERE project_id = ? AND source = ?`, id, source,
	).Rows()
	if err != nil {
		return positionRow{}, err
	}
	defer func() { _ = rows.Close() }()

	row := positionRow{positions: "{}"}
	if rows.Next() {
		row.exists = true
		var readAt, firstFailure, positions, targetHead, ciFailing, ciSince sql.NullString
		if err := rows.Scan(&readAt, &row.failures, &firstFailure, &positions, &targetHead, &ciFailing, &ciSince); err != nil {
			return positionRow{}, err
		}
		row.readAt = validText(readAt)
		row.firstFailureAt = validText(firstFailure)
		row.positions = validText(positions)
		if row.positions == "" {
			row.positions = "{}"
		}
		row.targetHead = validText(targetHead)
		row.ciFailing = validText(ciFailing)
		row.ciFailingSince = validText(ciSince)
	}
	if err := rows.Err(); err != nil {
		return positionRow{}, err
	}
	return row, nil
}

func savePositionRow(tx *gorm.DB, id ProjectID, source string, row positionRow) error {
	positions := row.positions
	if positions == "" {
		positions = "{}"
	}
	return tx.Exec(
		`INSERT INTO external_positions
			(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (project_id, source) DO UPDATE SET
			read_at = excluded.read_at, failures = excluded.failures,
			first_failure_at = excluded.first_failure_at, positions = excluded.positions,
			target_head = excluded.target_head, ci_failing = excluded.ci_failing,
			ci_failing_since = excluded.ci_failing_since`,
		id, source, nullableText(row.readAt), row.failures, nullableText(row.firstFailureAt),
		positions, row.targetHead, nullableText(row.ciFailing), nullableText(row.ciFailingSince),
	).Error
}

func decodePositions(text string) (map[string]string, error) {
	positions := make(map[string]string)
	if text == "" || text == "null" {
		return positions, nil
	}
	if err := json.Unmarshal([]byte(text), &positions); err != nil {
		return nil, err
	}
	if positions == nil {
		positions = make(map[string]string)
	}
	return positions, nil
}

func encodePositions(positions map[string]string) (string, error) {
	if len(positions) == 0 {
		return "{}", nil
	}
	encoded, err := json.Marshal(positions)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func positionSource(key string) (Source, error) {
	part, rest, ok := strings.Cut(key, ".")
	if !ok || part == "" || rest == "" {
		return "", apperr.New(apperr.InvalidArgument, "position key %q must start with a part name and a dot", key)
	}
	switch part {
	case "issues", "comments", "pulls", "ci":
		return SourceGitHub, nil
	case "remote":
		return SourceRemote, nil
	case "clone":
		return SourceClone, nil
	default:
		return "", apperr.New(apperr.InvalidArgument, "position key %q does not start with a known part name", key)
	}
}

func readPositionKeys(tx *gorm.DB, id ProjectID) (map[string]string, error) {
	rows, err := tx.Raw(
		`SELECT positions FROM external_positions WHERE project_id = ? ORDER BY source`, id,
	).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]string)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		positions, err := decodePositions(raw)
		if err != nil {
			return nil, err
		}
		for key, value := range positions {
			out[key] = value
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func readTargetHead(tx *gorm.DB, id ProjectID) (string, error) {
	row, err := loadPositionRow(tx, id, string(SourceRemote))
	if err != nil {
		return "", err
	}
	return row.targetHead, nil
}

func encodeCIFailure(failure *CIRound) (string, error) {
	if failure == nil {
		return "", nil
	}
	normalized := *failure
	normalized.StartedAt = normalizeTime(failure.StartedAt)
	normalized.FinishedAt = normalizeTime(failure.FinishedAt)
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func decodeCIFailure(text string) (*CIRound, error) {
	if text == "" {
		return nil, nil
	}
	var round CIRound
	if err := json.Unmarshal([]byte(text), &round); err != nil {
		return nil, err
	}
	round.StartedAt = normalizeTime(round.StartedAt)
	round.FinishedAt = normalizeTime(round.FinishedAt)
	return &round, nil
}

func normalizeTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

func readCIFailing(tx *gorm.DB, id ProjectID) (*CIRound, time.Time, error) {
	row, err := loadPositionRow(tx, id, string(SourceGitHub))
	if err != nil {
		return nil, time.Time{}, err
	}
	failure, err := decodeCIFailure(row.ciFailing)
	if err != nil {
		return nil, time.Time{}, err
	}
	since, err := parseTimeText(row.ciFailingSince)
	if err != nil {
		return nil, time.Time{}, err
	}
	return failure, since, nil
}

func (w *snapshotWriter) CIFailing() (*CIRound, time.Time, error) {
	return readCIFailing(w.tx, w.project)
}

func (w *snapshotWriter) SetCIFailing(failure *CIRound, since time.Time) error {
	row, err := loadPositionRow(w.tx, w.project, string(SourceGitHub))
	if err != nil {
		return err
	}
	encoded, err := encodeCIFailure(failure)
	if err != nil {
		return err
	}
	sinceText := timeText(since)
	if row.ciFailing == encoded && row.ciFailingSince == sinceText {
		return nil
	}
	row.ciFailing = encoded
	row.ciFailingSince = sinceText
	return savePositionRow(w.tx, w.project, string(SourceGitHub), row)
}

func (w *snapshotWriter) DeleteClones(paths []string) error {
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}

		var byUser int
		scan := w.tx.Raw(
			`SELECT registered_by_user FROM clones WHERE project_id = ? AND path = ?`,
			w.project, path,
		).Row().Scan(&byUser)
		if errors.Is(scan, sql.ErrNoRows) {
			continue
		}
		if scan != nil {
			return scan
		}
		if byUser != 0 {
			continue
		}
		if err := w.tx.Exec(
			`DELETE FROM external_branches WHERE project_id = ? AND clone = ?`, w.project, path,
		).Error; err != nil {
			return err
		}
		if err := w.tx.Exec(
			`DELETE FROM external_worktrees WHERE project_id = ? AND clone = ?`, w.project, path,
		).Error; err != nil {
			return err
		}
		if err := w.tx.Exec(
			`DELETE FROM clones WHERE project_id = ? AND path = ? AND registered_by_user = 0`, w.project, path,
		).Error; err != nil {
			return err
		}
	}
	return nil
}

func (w *snapshotWriter) Position(key string) string {
	keys, err := readPositionKeys(w.tx, w.project)
	if err != nil {
		w.readErr = err
		return ""
	}
	return keys[key]
}

func (w *snapshotWriter) SetPosition(key, value string) error {
	source, err := positionSource(key)
	if err != nil {
		return err
	}
	row, err := loadPositionRow(w.tx, w.project, string(source))
	if err != nil {
		return err
	}
	positions, err := decodePositions(row.positions)
	if err != nil {
		return err
	}
	current, had := positions[key]
	if value == "" {
		if !had {
			return nil
		}
		delete(positions, key)
	} else {
		if had && current == value {
			return nil
		}
		positions[key] = value
	}
	encoded, err := encodePositions(positions)
	if err != nil {
		return err
	}
	row.positions = encoded
	return savePositionRow(w.tx, w.project, string(source), row)
}
