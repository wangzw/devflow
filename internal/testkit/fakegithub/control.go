package fakegithub

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// IssueDetail is an issue with the fields the evaluation gh double reads and
// writes. It is used only by evaluation control methods and is not part of
// GitHub API read responses.
type IssueDetail struct {
	// Issue embeds the base issue fields.
	Issue
	// ID is the numeric issue id used when adding a sub-issue through the API.
	ID int64
	// Body and Type are the issue body and type name. Type shadows Issue.Type:
	// CreateIssue prefers a non-empty Type and otherwise keeps Issue.Type, while
	// ChangeIssue takes the outer Type unless it equals the old type and
	// Issue.Type changed.
	Body, Type string
	// StateReason is completed, not_planned or duplicate; empty when none.
	StateReason string
	// Assignees are the assigned login names.
	Assignees []string
	// Parent is the parent issue number; zero when the issue has no parent.
	Parent int
	// Comments are the issue comments in creation order.
	Comments []IssueComment
}

// IssueComment is one comment on an issue.
type IssueComment struct {
	// ID is the numeric comment id.
	ID int64
	// Author and Body are the comment author login and text.
	Author, Body string
	// CreatedAt is when the comment was created.
	CreatedAt time.Time
}

type issueExtra struct {
	id          int64
	body        string
	stateReason string
	assignees   []string
	parent      int
}

// CreateIssue adds an issue to the repository. The issue number is one more
// than the largest issue or pull request number in the repository. The
// returned detail is a copy of the stored issue.
func (s *Server) CreateIssue(project string, d IssueDetail) IssueDetail {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "CreateIssue")
	now := normalizeTime(s.now())
	number := 1
	for n := range repo.issues {
		if n >= number {
			number = n + 1
		}
	}
	for n := range repo.pulls {
		if n >= number {
			number = n + 1
		}
	}

	out := cloneIssue(d.Issue)
	out.Number = number
	if d.Type != "" {
		out.Type = d.Type
	}
	if out.State == "" {
		out.State = "open"
	}
	out.CreatedAt = normalizeTime(out.CreatedAt)
	out.UpdatedAt = normalizeTime(out.UpdatedAt)
	out.ClosedAt = normalizeTime(out.ClosedAt)
	for idx, at := range out.ReopenedAt {
		out.ReopenedAt[idx] = normalizeTime(at)
	}
	if out.CreatedAt.IsZero() {
		out.CreatedAt = now
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = now
	}
	if out.State == "closed" {
		if d.StateReason == "" {
			d.StateReason = "completed"
		}
		if out.ClosedAt.IsZero() {
			out.ClosedAt = now
		}
	} else {
		out.ClosedAt = time.Time{}
	}
	repo.updateClosedEvents(number, false, Issue{}, out)
	repo.issues[number] = out

	id := d.ID
	if id == 0 {
		id = int64(number) + 1
		for _, extra := range repo.issueExtras {
			if extra.id >= id {
				id = extra.id + 1
			}
		}
	}
	if repo.issueExtras == nil {
		repo.issueExtras = map[int]issueExtra{}
	}
	repo.issueExtras[number] = issueExtra{
		id:          id,
		body:        d.Body,
		stateReason: d.StateReason,
		assignees:   slices.Clone(d.Assignees),
		parent:      d.Parent,
	}

	if len(d.Comments) > 0 {
		comments := make([]comment, 0, len(d.Comments))
		for _, c := range d.Comments {
			commentID := c.ID
			if commentID == 0 {
				repo.nextCommentID++
				commentID = repo.nextCommentID
			} else if commentID > repo.nextCommentID {
				repo.nextCommentID = commentID
			}
			created := normalizeTime(c.CreatedAt)
			if created.IsZero() {
				created = now
			}
			comments = append(comments, comment{
				ID:        commentID,
				Issue:     number,
				Author:    c.Author,
				Body:      c.Body,
				CreatedAt: created,
				UpdatedAt: created,
			})
		}
		repo.comments[number] = comments
	}

	detail, _ := s.issueDetailLocked(repo, number)
	return detail
}

// ChangeIssue applies change to the issue with the given number and advances
// its UpdatedAt. It returns an error when the project or issue does not exist.
// Closing fills ClosedAt; reopening appends to ReopenedAt and clears
// StateReason and ClosedAt.
func (s *Server) ChangeIssue(project string, number int, change func(*IssueDetail)) error {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	id, ok := s.byName[lowerProject(project)]
	if !ok {
		return fmt.Errorf("fakegithub: ChangeIssue: project %q has no repository", project)
	}
	repo := s.repos[id]
	before, ok := s.issueDetailLocked(repo, number)
	if !ok {
		return fmt.Errorf("fakegithub: ChangeIssue: issue %d not found in %q", number, project)
	}
	oldIssue, hadOld := repo.issues[number]
	beforeState := before.State
	beforeComments := slices.Clone(before.Comments)

	if change != nil {
		change(&before)
	}
	now := normalizeTime(s.now())
	before.Number = number
	if before.State == "" {
		before.State = "open"
	}
	before.CreatedAt = normalizeTime(before.CreatedAt)
	before.UpdatedAt = now
	before.ClosedAt = normalizeTime(before.ClosedAt)
	for idx, at := range before.ReopenedAt {
		before.ReopenedAt[idx] = normalizeTime(at)
	}
	for idx := range before.Comments {
		before.Comments[idx].CreatedAt = normalizeTime(before.Comments[idx].CreatedAt)
	}
	if before.State == "closed" {
		if before.StateReason == "" {
			before.StateReason = "completed"
		}
		if before.ClosedAt.IsZero() {
			before.ClosedAt = now
		}
	} else {
		if beforeState == "closed" {
			before.ReopenedAt = append(before.ReopenedAt, now)
			before.StateReason = ""
		}
		before.ClosedAt = time.Time{}
	}

	issueType := before.Type
	if issueType == oldIssue.Type && before.Issue.Type != oldIssue.Type {
		issueType = before.Issue.Type
	}
	out := cloneIssue(before.Issue)
	out.Type = issueType
	repo.updateClosedEvents(number, hadOld, oldIssue, out)
	repo.issues[number] = out
	if repo.issueExtras == nil {
		repo.issueExtras = map[int]issueExtra{}
	}
	repo.issueExtras[number] = issueExtra{
		id:          before.ID,
		body:        before.Body,
		stateReason: before.StateReason,
		assignees:   slices.Clone(before.Assignees),
		parent:      before.Parent,
	}
	if !commentsEqual(beforeComments, before.Comments) {
		repo.comments[number] = s.commentsFromDetailLocked(repo, number, before.Comments, now)
	}
	return nil
}

// Comment appends a comment by author to the issue or pull request with the
// given number. It returns an error when the project or target does not exist.
func (s *Server) Comment(project string, number int, author, body string) error {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	id, ok := s.byName[lowerProject(project)]
	if !ok {
		return fmt.Errorf("fakegithub: Comment: project %q has no repository", project)
	}
	repo := s.repos[id]
	issue, isIssue := repo.issues[number]
	_, isPull := repo.pulls[number]
	if isIssue && (issue.Deleted || issue.TransferredTo != "") {
		isIssue = false
	}
	if !isIssue && !isPull {
		return fmt.Errorf("fakegithub: Comment: issue %d not found in %q", number, project)
	}
	repo.nextCommentID++
	now := normalizeTime(s.now())
	repo.comments[number] = append(repo.comments[number], comment{
		ID:        repo.nextCommentID,
		Issue:     number,
		Author:    author,
		Body:      body,
		CreatedAt: now,
		UpdatedAt: now,
	})
	return nil
}

// PullRequestComments returns copies of the comments on the pull request with
// the given number in creation order. It returns nil when the project or pull
// request does not exist.
func (s *Server) PullRequestComments(project string, number int) []IssueComment {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	id, ok := s.byName[lowerProject(project)]
	if !ok {
		return nil
	}
	repo := s.repos[id]
	if _, ok := repo.pulls[number]; !ok {
		return nil
	}
	comments := repo.comments[number]
	if len(comments) == 0 {
		return nil
	}
	out := make([]IssueComment, len(comments))
	for i, c := range comments {
		out[i] = IssueComment{ID: c.ID, Author: c.Author, Body: c.Body, CreatedAt: c.CreatedAt}
	}
	return out
}

// IssueDetails returns copies of the repository's issues ordered by number.
// It returns nil when the project has no repository.
func (s *Server) IssueDetails(project string) []IssueDetail {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	id, ok := s.byName[lowerProject(project)]
	if !ok {
		return nil
	}
	repo := s.repos[id]
	numbers := make([]int, 0, len(repo.issues))
	for number := range repo.issues {
		numbers = append(numbers, number)
	}
	sort.Ints(numbers)
	out := make([]IssueDetail, 0, len(numbers))
	for _, number := range numbers {
		if detail, ok := s.issueDetailLocked(repo, number); ok {
			out = append(out, detail)
		}
	}
	return out
}

// PullRequests returns copies of the repository's pull requests ordered by
// number. It returns nil when the project has no repository.
func (s *Server) PullRequests(project string) []PullRequest {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	id, ok := s.byName[lowerProject(project)]
	if !ok {
		return nil
	}
	repo := s.repos[id]
	numbers := make([]int, 0, len(repo.pulls))
	for number := range repo.pulls {
		numbers = append(numbers, number)
	}
	sort.Ints(numbers)
	out := make([]PullRequest, 0, len(numbers))
	for _, number := range numbers {
		out = append(out, repo.pulls[number])
	}
	return out
}

// RepoDetails returns the repository's stored metadata with Heads cleared. It
// returns false when the project has no repository.
func (s *Server) RepoDetails(project string) (Repo, bool) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	id, ok := s.byName[lowerProject(project)]
	if !ok {
		return Repo{}, false
	}
	repo := s.repos[id]
	return Repo{
		ID:            repo.id,
		DefaultBranch: repo.defaultBranch,
		Private:       repo.private,
		WriteEnabled:  repo.writeEnabled,
		Remote:        repo.remote,
	}, true
}

func (s *Server) issueDetailLocked(repo *repository, number int) (IssueDetail, bool) {
	issue, ok := repo.issues[number]
	if !ok || issue.Deleted || issue.TransferredTo != "" {
		return IssueDetail{}, false
	}
	detail := IssueDetail{Issue: cloneIssue(issue)}
	detail.Type = issue.Type
	if extra, ok := repo.issueExtras[number]; ok {
		detail.ID = extra.id
		detail.Body = extra.body
		detail.StateReason = extra.stateReason
		detail.Assignees = slices.Clone(extra.assignees)
		detail.Parent = extra.parent
	}
	if comments := repo.comments[number]; len(comments) > 0 {
		detail.Comments = make([]IssueComment, len(comments))
		for i, c := range comments {
			detail.Comments[i] = IssueComment{
				ID:        c.ID,
				Author:    c.Author,
				Body:      c.Body,
				CreatedAt: c.CreatedAt,
			}
		}
	}
	return detail, true
}

func (s *Server) commentsFromDetailLocked(repo *repository, issue int, comments []IssueComment, now time.Time) []comment {
	if len(comments) == 0 {
		return nil
	}
	out := make([]comment, 0, len(comments))
	for _, c := range comments {
		id := c.ID
		if id == 0 {
			repo.nextCommentID++
			id = repo.nextCommentID
		} else if id > repo.nextCommentID {
			repo.nextCommentID = id
		}
		created := normalizeTime(c.CreatedAt)
		if created.IsZero() {
			created = now
		}
		out = append(out, comment{
			ID:        id,
			Issue:     issue,
			Author:    c.Author,
			Body:      c.Body,
			CreatedAt: created,
			UpdatedAt: created,
		})
	}
	return out
}

func commentsEqual(a, b []IssueComment) bool {
	return slices.Equal(a, b)
}

func lowerProject(project string) string {
	return strings.ToLower(project)
}

// SetChecks replaces the check-runs scripted for head in project. Empty
// StartedAt or CompletedAt values use the injected clock, and an empty HeadSHA
// uses head.
func (s *Server) SetChecks(project, head string, runs ...CheckRun) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetChecks")
	if repo == nil {
		return
	}
	repo.initActionState()
	now := normalizeTime(s.now())
	copied := make([]CheckRun, len(runs))
	for i, run := range runs {
		current := cloneCheckRun(run)
		if current.HeadSHA == "" {
			current.HeadSHA = head
		}
		current.StartedAt = normalizeTime(current.StartedAt)
		current.CompletedAt = normalizeTime(current.CompletedAt)
		if current.StartedAt.IsZero() {
			current.StartedAt = now
		}
		if current.Status == "completed" && current.CompletedAt.IsZero() {
			current.CompletedAt = now
		}
		copied[i] = current
	}
	repo.checks[head] = copied
}

// CompleteCheck marks the check-run with checkRunID under head completed with
// conclusion at the injected clock time. A missing check-run is reported at
// cleanup.
func (s *Server) CompleteCheck(project, head string, checkRunID int64, conclusion string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "CompleteCheck")
	if repo == nil {
		return
	}
	repo.initActionState()
	now := normalizeTime(s.now())
	checks := repo.checks[head]
	for i := range checks {
		if checks[i].ID == checkRunID {
			checks[i].Status = "completed"
			checks[i].Conclusion = conclusion
			checks[i].CompletedAt = now
			repo.checks[head] = checks
			return
		}
	}
	s.recordFailure("fakegithub: CompleteCheck: check-run %d not found for head %q in %q", checkRunID, head, project)
}

// SetCommitStatuses replaces the commit statuses scripted for head in project.
// An empty CreatedAt uses the injected clock.
func (s *Server) SetCommitStatuses(project, head string, statuses ...Status) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetCommitStatuses")
	if repo == nil {
		return
	}
	repo.initActionState()
	now := normalizeTime(s.now())
	copied := make([]Status, len(statuses))
	for i, status := range statuses {
		current := cloneStatus(status)
		current.CreatedAt = normalizeTime(current.CreatedAt)
		if current.CreatedAt.IsZero() {
			current.CreatedAt = now
		}
		copied[i] = current
	}
	repo.statuses[head] = copied
}

// SetWorkflowRuns replaces the workflow runs scripted for project. Empty
// timestamps use the injected clock. Saved rerun attempts are preserved.
func (s *Server) SetWorkflowRuns(project string, runs ...WorkflowRun) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetWorkflowRuns")
	if repo == nil {
		return
	}
	repo.initActionState()
	now := normalizeTime(s.now())
	replaced := make(map[int64]WorkflowRun, len(runs))
	for _, run := range runs {
		out := cloneWorkflowRun(run)
		out.branchDefaultsToRepo = false
		if out.Event == "" {
			out.Event = "push"
		}
		attempt := effectiveRunAttempt(out)
		out.Attempt = attempt
		out.RunAttempt = attempt
		out.CreatedAt = normalizeTime(out.CreatedAt)
		out.StartedAt = normalizeTime(out.StartedAt)
		out.UpdatedAt = normalizeTime(out.UpdatedAt)
		if out.CreatedAt.IsZero() {
			out.CreatedAt = now
		}
		if out.StartedAt.IsZero() {
			out.StartedAt = now
		}
		if out.UpdatedAt.IsZero() {
			out.UpdatedAt = now
		}
		if run.Jobs != nil {
			out.Jobs = normalizeJobs(run.Jobs, out.ID)
			repo.jobs[out.ID] = cloneJobs(out.Jobs)
		}
		replaced[out.ID] = out
	}
	repo.runs = replaced
}

// SetJobs replaces the jobs scripted for runID in project.
func (s *Server) SetJobs(project string, runID int64, jobs ...Job) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetJobs")
	if repo == nil {
		return
	}
	repo.initActionState()
	copied := normalizeJobs(jobs, runID)
	if copied == nil {
		copied = []Job{}
	}
	repo.jobs[runID] = copied
	if run, ok := repo.runs[runID]; ok {
		run.Jobs = cloneJobs(copied)
		repo.runs[runID] = run
	}
}

// SetRunAttempt stores the run and jobs for one attempt of runID in project.
// When attempt is the run's current attempt it also updates the current run
// and jobs; when no current run exists the attempt becomes current. Explicit
// jobs take precedence; when jobs are omitted the run's Jobs are used. A zero
// run.ID uses runID; attempt <= 0 fails the test.
func (s *Server) SetRunAttempt(project string, runID int64, attempt int, run WorkflowRun, jobs ...Job) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetRunAttempt")
	if repo == nil {
		return
	}
	if attempt <= 0 {
		s.t.Fatalf("fakegithub: SetRunAttempt: attempt must be positive, got %d", attempt)
		return
	}
	repo.initActionState()
	now := normalizeTime(s.now())
	out := cloneWorkflowRun(run)
	out.branchDefaultsToRepo = true
	if out.ID == 0 {
		out.ID = runID
	}
	out.Attempt = attempt
	out.RunAttempt = attempt
	if out.Event == "" {
		out.Event = "push"
	}
	out.CreatedAt = normalizeTime(out.CreatedAt)
	out.StartedAt = normalizeTime(out.StartedAt)
	out.UpdatedAt = normalizeTime(out.UpdatedAt)
	prior, hadPrior := repo.runAttempts[runID][attempt]
	current, hasCurrent := repo.runs[runID]
	if out.CreatedAt.IsZero() {
		switch {
		case hadPrior && !prior.CreatedAt.IsZero():
			out.CreatedAt = prior.CreatedAt
		case hasCurrent && !current.CreatedAt.IsZero():
			out.CreatedAt = current.CreatedAt
		default:
			out.CreatedAt = now
		}
	}
	if out.UpdatedAt.IsZero() {
		if hadPrior && !prior.UpdatedAt.IsZero() {
			out.UpdatedAt = prior.UpdatedAt
		} else {
			out.UpdatedAt = now
		}
	}
	normalized := normalizeJobs(jobs, runID)
	if len(jobs) == 0 {
		normalized = normalizeJobs(run.Jobs, runID)
	}
	if normalized == nil {
		normalized = []Job{}
	}
	out.Jobs = cloneJobs(normalized)
	if repo.runAttempts[runID] == nil {
		repo.runAttempts[runID] = map[int]WorkflowRun{}
	}
	repo.runAttempts[runID][attempt] = cloneWorkflowRun(out)
	if repo.attemptJobs[runID] == nil {
		repo.attemptJobs[runID] = map[int][]Job{}
	}
	repo.attemptJobs[runID][attempt] = cloneJobs(normalized)
	if !hasCurrent || effectiveRunAttempt(current) == attempt {
		repo.runs[runID] = cloneWorkflowRun(out)
		repo.jobs[runID] = cloneJobs(normalized)
	}
}

// SetAttemptJobs replaces the jobs for one attempt of runID in project. When
// attempt is the run's current attempt it also replaces the current jobs.
// attempt <= 0 fails the test.
func (s *Server) SetAttemptJobs(project string, runID int64, attempt int, jobs ...Job) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetAttemptJobs")
	if repo == nil {
		return
	}
	if attempt <= 0 {
		s.t.Fatalf("fakegithub: SetAttemptJobs: attempt must be positive, got %d", attempt)
		return
	}
	repo.initActionState()
	normalized := normalizeJobs(jobs, runID)
	if normalized == nil {
		normalized = []Job{}
	}
	if repo.attemptJobs[runID] == nil {
		repo.attemptJobs[runID] = map[int][]Job{}
	}
	repo.attemptJobs[runID][attempt] = cloneJobs(normalized)
	if saved, ok := repo.runAttempts[runID][attempt]; ok {
		saved.Jobs = cloneJobs(normalized)
		repo.runAttempts[runID][attempt] = saved
	}
	if current, ok := repo.runs[runID]; ok && effectiveRunAttempt(current) == attempt {
		current.Jobs = cloneJobs(normalized)
		repo.runs[runID] = current
		repo.jobs[runID] = cloneJobs(normalized)
	}
}

// SetJobLog stores the log text for jobID in project. An empty text is a
// present empty log; only jobs without a SetJobLog entry answer 410.
func (s *Server) SetJobLog(project string, jobID int64, text string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetJobLog")
	if repo == nil {
		return
	}
	repo.initActionState()
	repo.jobLogs[jobID] = text
}

// SetInProgressJobs sets how many synthetic in-progress jobs and runs exist for
// project. A non-positive count clears them.
func (s *Server) SetInProgressJobs(project string, n int) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetInProgressJobs")
	if repo == nil {
		return
	}
	repo.initActionState()
	if n <= 0 {
		repo.inProgressJobs = 0
		repo.syntheticAt = time.Time{}
		return
	}
	repo.inProgressJobs = n
	repo.syntheticAt = normalizeTime(s.now())
}

// SetRunners replaces the Actions runners scripted for project.
func (s *Server) SetRunners(project string, runners ...Runner) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetRunners")
	if repo == nil {
		return
	}
	repo.initActionState()
	if runners == nil {
		repo.runners = nil
		return
	}
	copied := make([]Runner, len(runners))
	for i, runner := range runners {
		copied[i] = cloneRunner(runner)
	}
	repo.runners = copied
}
