package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/external/github"
)

const (
	issueSinceKey      = "issues.since"
	issueFullKey       = "issues.full_at"
	issueMetadataKey   = "issues.metadata"
	issueMetadataValue = "1"
	issueBackoff       = 5 * time.Minute
	issueFullEvery     = 24 * time.Hour
)

type issueAPI struct {
	Number        int                  `json:"number"`
	Title         string               `json:"title"`
	State         string               `json:"state"`
	StateReason   *string              `json:"state_reason"`
	Labels        []issueAPILabel      `json:"labels"`
	Type          *issueAPIType        `json:"type"`
	CreatedAt     time.Time            `json:"created_at"`
	ClosedAt      *time.Time           `json:"closed_at"`
	UpdatedAt     time.Time            `json:"updated_at"`
	RepositoryURL string               `json:"repository_url"`
	PullRequest   *issueAPIPullRequest `json:"pull_request"`
}

type issueAPILabel struct {
	Name string `json:"name"`
}

type issueAPIType struct {
	Name string `json:"name"`
}

type issueAPIPullRequest struct {
	URL string `json:"url"`
}

type issueEventAPI struct {
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
}

type issuePrepared struct {
	issue        Issue
	keepReopened bool
}

func (m *module) registerIssueParts() {
	m.registerIssues()
	m.registerComments()
	m.registerPulls()
}

func (m *module) registerIssues() {
	m.register(part{source: SourceGitHub, name: "issues", read: m.readIssues})
}

func (m *module) readIssues(ctx context.Context, in roundInput) (apply, error) {
	startedAt := m.clock.Now()
	listPath := repositoryAPIPath(in.Project.Name) + "/issues"

	rawOrder := make([]int, 0)
	rawByNumber := make(map[int]issueAPI)
	addRaw := func(items []issueAPI) {
		for _, item := range items {
			if item.PullRequest != nil {
				continue
			}
			if _, ok := rawByNumber[item.Number]; !ok {
				rawOrder = append(rawOrder, item.Number)
			}
			rawByNumber[item.Number] = item
		}
	}
	deletions := make([]int, 0)

	first := in.Positions.Get(issueSinceKey) == ""
	backfill := !first && in.Positions.Get(issueMetadataKey) == ""
	fullDue := false
	setSince := false
	markMetadata := false
	var since time.Time

	if first {
		items, err := listAll[issueAPI](ctx, m.gh, listPath, issueListQuery("all", "created"))
		if err != nil {
			return nil, readFailed("issue", err)
		}
		items = dedupIssues(items)
		addRaw(items)
		setSince = true
		markMetadata = true
		if hasIssue(items) {
			if latest, ok := latestEntryUpdated(items); ok {
				since = issueSinceAfter(latest, startedAt)
			}
		}
		fullDue = true
	} else if backfill {
		items, err := listAll[issueAPI](ctx, m.gh, listPath, issueListQuery("all", "created"))
		if err != nil {
			return nil, readFailed("issue", err)
		}
		items = dedupIssues(items)
		addRaw(items)
		markMetadata = true
		fullDue = issueFullDue(startedAt, in.Positions.Get(issueFullKey))
		if fullDue {
			removed, err := m.compareOpenIssues(ctx, in, listPath, addRaw)
			if err != nil {
				return nil, readFailed("issue", err)
			}
			deletions = removed
		}
	} else {
		previous, err := parseIssueTime(in.Positions.Get(issueSinceKey))
		if err != nil {
			return nil, readFailed("issue", fmt.Errorf("failed to parse position %s: %w", issueSinceKey, err))
		}
		items, err := listUpdated[issueAPI](ctx, m.gh, listPath, url.Values{"state": {"all"}}, previous, func(item issueAPI) time.Time {
			return item.UpdatedAt
		})
		if err != nil {
			return nil, readFailed("issue", err)
		}
		items = dedupIssues(items)
		addRaw(items)
		if latest, ok := latestEntryUpdated(items); ok {
			since = issueSinceFromLatest(latest)
			setSince = true
		}
		fullDue = issueFullDue(startedAt, in.Positions.Get(issueFullKey))
		if fullDue {
			removed, err := m.compareOpenIssues(ctx, in, listPath, addRaw)
			if err != nil {
				return nil, readFailed("issue", err)
			}
			deletions = removed
		}
	}

	prepared := make([]issuePrepared, 0, len(rawOrder))
	for _, number := range rawOrder {
		raw := rawByNumber[number]
		if raw.PullRequest != nil {
			continue
		}
		labels := make([]string, 0, len(raw.Labels))
		for _, label := range raw.Labels {
			labels = append(labels, label.Name)
		}
		issue := Issue{
			Number:      raw.Number,
			Title:       raw.Title,
			Open:        raw.State == "open",
			StateLabels: labels,
			CreatedAt:   raw.CreatedAt.UTC(),
		}
		if raw.Type != nil {
			issue.Type = raw.Type.Name
		}
		if !issue.Open && raw.ClosedAt != nil {
			issue.ClosedAt = raw.ClosedAt.UTC()
		}
		keepReopened := true
		if issue.Open && raw.StateReason != nil && *raw.StateReason == "reopened" {
			reopenedAt, found, err := m.readIssueReopened(ctx, listPath, raw.Number)
			if err != nil {
				return nil, readFailed("issue", err)
			}
			if found {
				issue.ReopenedAt = reopenedAt
				keepReopened = false
			} else {
				speedlog.FromContext(ctx).Warn("issue reported reopened without a reopened event", "issue", raw.Number)
			}
		}
		prepared = append(prepared, issuePrepared{issue: issue, keepReopened: keepReopened})
	}

	var fullAt time.Time
	if fullDue {
		fullAt = m.clock.Now()
	}

	return func(w *snapshotWriter) error {
		existing, err := w.Issues()
		if err != nil {
			return err
		}
		current := make(map[int]Issue, len(existing))
		for _, issue := range existing {
			current[issue.Number] = issue
		}

		updates := make([]Issue, 0, len(prepared))
		for _, item := range prepared {
			issue := item.issue
			if old, ok := current[issue.Number]; ok {
				if item.keepReopened {
					issue.ReopenedAt = old.ReopenedAt
				} else if old.ReopenedAt.After(issue.ReopenedAt) {
					issue.ReopenedAt = old.ReopenedAt
				}
			} else if item.keepReopened {
				issue.ReopenedAt = time.Time{}
			}
			updates = append(updates, issue)
		}

		remove := make([]int, 0, len(deletions))
		for _, number := range deletions {
			if old, ok := current[number]; ok && old.Open {
				remove = append(remove, number)
			}
		}

		if err := w.PutIssues(updates); err != nil {
			return err
		}
		if err := w.DeleteIssues(remove); err != nil {
			return err
		}
		if setSince {
			value := ""
			if !since.IsZero() {
				value = formatIssueSince(since)
			}
			if err := w.SetPosition(issueSinceKey, value); err != nil {
				return err
			}
		}
		if fullDue {
			if err := w.SetPosition(issueFullKey, formatIssueFullAt(fullAt)); err != nil {
				return err
			}
		}
		if markMetadata {
			if err := w.SetPosition(issueMetadataKey, issueMetadataValue); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

func (m *module) compareOpenIssues(ctx context.Context, in roundInput, listPath string, addRaw func([]issueAPI)) ([]int, error) {
	open, err := listAll[issueAPI](ctx, m.gh, listPath, issueListQuery("open", "created"))
	if err != nil {
		return nil, err
	}
	open = dedupIssues(open)
	addRaw(open)

	present := make(map[int]struct{}, len(open))
	for _, item := range open {
		if item.PullRequest == nil {
			present[item.Number] = struct{}{}
		}
	}
	candidates := make([]int, 0)
	for _, issue := range in.Snapshot.Issues {
		if !issue.Open {
			continue
		}
		if _, ok := present[issue.Number]; !ok {
			candidates = append(candidates, issue.Number)
		}
	}
	sort.Ints(candidates)

	type fetchedIssue struct {
		candidate int
		issue     issueAPI
	}
	fetched := make([]fetchedIssue, 0, len(candidates))
	deletions := make([]int, 0)
	for _, number := range candidates {
		page, getErr := m.gh.Get(ctx, listPath+"/"+strconv.Itoa(number), nil)
		if getErr != nil {
			if errors.Is(getErr, github.ErrNotFound) {
				deletions = append(deletions, number)
				continue
			}
			return nil, getErr
		}
		var issue issueAPI
		if decodeErr := json.Unmarshal(page.Body, &issue); decodeErr != nil {
			return nil, fmt.Errorf("failed to parse response for issue %d: %w", number, decodeErr)
		}
		fetched = append(fetched, fetchedIssue{candidate: number, issue: issue})
	}
	if len(candidates) == 0 {
		return deletions, nil
	}

	repo, err := m.githubRepository(ctx, in.Project.Name)
	if err != nil {
		return nil, err
	}
	for _, result := range fetched {
		if result.issue.PullRequest != nil {
			deletions = append(deletions, result.candidate)
			continue
		}
		belongs, belongsErr := issueBelongsRepo(result.issue.RepositoryURL, repo.FullName)
		if belongsErr != nil {
			return nil, belongsErr
		}
		if !belongs {
			deletions = append(deletions, result.candidate)
			continue
		}
		if result.issue.Number != result.candidate {
			deletions = append(deletions, result.candidate)
		}
		addRaw([]issueAPI{result.issue})
	}
	return deletions, nil
}

func (m *module) readIssueReopened(ctx context.Context, listPath string, number int) (time.Time, bool, error) {
	events, err := listAll[issueEventAPI](ctx, m.gh, listPath+"/"+strconv.Itoa(number)+"/events", url.Values{"per_page": {"100"}})
	if err != nil {
		return time.Time{}, false, err
	}
	var latest time.Time
	found := false
	for _, event := range events {
		if event.Event != "reopened" {
			continue
		}
		at := event.CreatedAt.UTC()
		if !found || at.After(latest) {
			latest = at
			found = true
		}
	}
	return latest, found, nil
}

func issueListQuery(state, sortKey string) url.Values {
	return url.Values{
		"state":     {state},
		"sort":      {sortKey},
		"direction": {"asc"},
		"per_page":  {strconv.Itoa(listPageSize)},
	}
}

func issueFullDue(startedAt time.Time, lastText string) bool {
	if lastText == "" {
		return true
	}
	last, err := parseIssueTime(lastText)
	if err != nil {
		return true
	}
	if last.After(startedAt) {
		return true
	}
	return !startedAt.Before(last.Add(issueFullEvery))
}

func issueSinceAfter(latest, startedAt time.Time) time.Time {
	base := latest.UTC()
	if started := startedAt.UTC(); base.After(started) {
		base = started
	}
	return base.Add(-issueBackoff).Truncate(time.Second)
}

func issueSinceFromLatest(latest time.Time) time.Time {
	return latest.UTC().Add(-issueBackoff).Truncate(time.Second)
}

func dedupIssues(items []issueAPI) []issueAPI {
	order := make([]int, 0, len(items))
	byNumber := make(map[int]issueAPI, len(items))
	for _, item := range items {
		if _, ok := byNumber[item.Number]; !ok {
			order = append(order, item.Number)
		}
		byNumber[item.Number] = item
	}
	out := make([]issueAPI, 0, len(order))
	for _, number := range order {
		out = append(out, byNumber[number])
	}
	return out
}

func hasIssue(items []issueAPI) bool {
	for _, item := range items {
		if item.PullRequest == nil {
			return true
		}
	}
	return false
}

func latestEntryUpdated(items []issueAPI) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, item := range items {
		at := item.UpdatedAt
		if !found || at.After(latest) {
			latest = at
			found = true
		}
	}
	return latest, found
}

func issueBelongsRepo(repositoryURL, fullName string) (bool, error) {
	parsed, err := url.Parse(repositoryURL)
	if err != nil {
		return false, fmt.Errorf("issue repository_url %q is invalid: %w", repositoryURL, err)
	}
	_, rest, ok := strings.Cut(parsed.Path, "/repos/")
	if !ok {
		return false, fmt.Errorf("issue repository_url %q does not contain a repository path", repositoryURL)
	}
	name := strings.Trim(rest, "/")
	if name == "" {
		return false, fmt.Errorf("issue repository_url %q does not contain a repository path", repositoryURL)
	}
	return strings.EqualFold(name, fullName), nil
}

func parseIssueTime(text string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.UTC(), nil
}

func formatIssueSince(value time.Time) string {
	return value.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func formatIssueFullAt(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}
