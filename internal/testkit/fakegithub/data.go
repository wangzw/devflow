package fakegithub

import (
	"slices"
	"strings"
	"time"
)

// Repo describes a repository's identity and settings.
type Repo struct {
	// ID is the GitHub repository number; zero assigns the next free number.
	ID int64
	// DefaultBranch is the branch used when none is named; empty means main.
	DefaultBranch string
	// Private hides the repository from reads lacking an Authorization header,
	// which answer 404.
	Private bool
	// Heads is called on branch reads from the request goroutine while the
	// server holds its data lock; it must not call Server setter methods,
	// which would deadlock. It returns branch names mapped to head commits;
	// nil or an empty map means the repository has no branches.
	Heads func() map[string]string
	// WriteEnabled allows non-GET requests for this project to match write
	// routes; false keeps them unmodelled 501 responses.
	WriteEnabled bool
	// Remote backs ref endpoints; nil makes them report missing or
	// unconfigured refs.
	Remote RemoteBridge
	// AbnormalPaginationAfter keeps emitting a next link from this page onward
	// for list endpoints of this repository; zero disables it. It overrides a
	// positive Server.AbnormalPaginationAfter when set.
	AbnormalPaginationAfter int
}

// Issue describes an issue in a repository.
type Issue struct {
	// Number is the issue number within its repository.
	Number int
	// Title is the issue title shown in issue listings.
	Title string
	// State is "open" or "closed"; empty means "open".
	State string
	// Labels are the names of labels attached to the issue.
	Labels []string
	// Type is the issue type name, such as Bug; empty means the issue has no type.
	Type string
	// CreatedAt and UpdatedAt are when the issue was created and last changed;
	// an empty CreatedAt reuses the previous issue's value and UpdatedAt means now.
	// Read times are UTC with second precision.
	CreatedAt, UpdatedAt time.Time
	// ClosedAt is when the issue was closed; an empty value means now when
	// closed and is cleared while open. The close remains an issue event.
	ClosedAt time.Time
	// ReopenedAt holds reopen times, returned as issue events. Issue events
	// include closed events before reopened events, using a recorded close time
	// when one is no later than the reopen and the reopen time otherwise.
	ReopenedAt []time.Time
	// Deleted removes the issue from reads so full comparisons see it as
	// absent.
	Deleted bool
	// TransferredTo is the "owner/repo#number" the issue was transferred to.
	// When non-empty, issue listings omit the issue and a single-issue read
	// answers a redirect.
	TransferredTo string
}

// PullRequest describes a pull request in a repository.
type PullRequest struct {
	// Number is the pull request number within its repository.
	Number int
	// Title is the pull request title shown in pull request listings.
	Title string
	// Body is the pull request description recorded when it is created.
	Body string
	// Head is the source branch, written as branch or owner:branch.
	Head string
	// HeadSHA is the commit at the head of the source branch.
	HeadSHA string
	// Base is the target branch name recorded when the pull request is
	// created; empty means the repository default branch in write responses.
	Base string
	// State is "open" or "closed"; empty means "open".
	State string
	// CreatedAt and UpdatedAt are when the pull request was created and last
	// changed; an empty CreatedAt reuses the previous value and UpdatedAt means now.
	// Read times are UTC with second precision.
	CreatedAt, UpdatedAt time.Time
}

// RequiredCheck is a required status check identity.
type RequiredCheck struct {
	// Context is the check context name.
	Context string `json:"context"`
	// AppID binds the check to a GitHub App; zero leaves it unbound.
	AppID int64 `json:"app_id"`
}

// CheckRunOutput is the output block of a check run.
type CheckRunOutput struct {
	// Title is the output title.
	Title string `json:"title"`
	// Summary is the output summary.
	Summary string `json:"summary"`
}

// CheckRun describes one scripted check run for a commit head.
type CheckRun struct {
	// ID is the check-run identifier.
	ID int64
	// Name is the check-run name.
	Name string
	// Status is the raw GitHub status.
	Status string
	// Conclusion is the raw GitHub conclusion; empty before completion.
	Conclusion string
	// AppID is the GitHub App identifier.
	AppID int64
	// CheckSuiteID is the associated check suite identifier.
	CheckSuiteID int64
	// HeadSHA is the commit the check ran on; empty uses the head given to SetChecks.
	HeadSHA string
	// StartedAt and CompletedAt are when the check run started and completed;
	// zero values use the injected clock.
	StartedAt, CompletedAt time.Time
	// DetailsURL links to check-run details.
	DetailsURL string
	// Output is the check-run output block.
	Output CheckRunOutput
}

// Status describes one scripted commit status for a commit head.
type Status struct {
	// ID is the status identifier; zero leaves it unset.
	ID int64
	// Context is the status context name.
	Context string
	// State is the raw GitHub state.
	State string
	// Description describes the status.
	Description string
	// TargetURL links to the status target.
	TargetURL string
	// CreatedAt is when the status was created; zero uses the injected clock.
	CreatedAt time.Time
}

// Step is one step of a workflow job.
type Step struct {
	// Name is the step name.
	Name string
	// Status is the raw GitHub status.
	Status string
	// Conclusion is the raw GitHub conclusion.
	Conclusion string
}

// Runner describes one scripted Actions runner.
type Runner struct {
	// ID is the runner identifier.
	ID int64
	// Name is the runner name.
	Name string
	// Status is the raw GitHub status.
	Status string
	// Busy reports whether the runner is executing a job.
	Busy bool
	// Labels are the runner labels.
	Labels []string
}

// WorkflowRun describes one GitHub Actions workflow run and its jobs.
type WorkflowRun struct {
	// ID is the run's GitHub id, used in /actions/runs/{run_id} paths; it is
	// not the run_number.
	ID int64
	// Name is the workflow that produced the run.
	Name string
	// Branch is the run's head_branch; empty means the repository's default branch
	// for runs stored with SetRun. SetWorkflowRuns uses HeadBranch instead.
	Branch string
	// HeadBranch is the run's head_branch for SetWorkflowRuns; empty is
	// serialized as null.
	HeadBranch string
	// HeadSHA is the commit the run checked out.
	HeadSHA string
	// Event triggered the run, usually "push"; empty means "push".
	Event string
	// Status is the run's current state, such as "completed".
	Status string
	// Conclusion is the run's result, such as "success", when completed.
	Conclusion string
	// Attempt is the run attempt number; zero means 1.
	Attempt int
	// RunAttempt is the run attempt number for SetWorkflowRuns; zero falls back
	// to Attempt and then 1.
	RunAttempt int
	// CheckSuiteID is the associated check suite identifier.
	CheckSuiteID int64
	// PullRequests are the associated pull request numbers.
	PullRequests []int
	// CreatedAt and StartedAt are when the run was created and started;
	// an empty CreatedAt reuses the previous value and zero StartedAt means not started.
	// Read times are UTC with second precision.
	CreatedAt, StartedAt time.Time
	// UpdatedAt is when the run last changed; empty means now. Read times are UTC
	// with second precision.
	UpdatedAt time.Time
	// URL is the run's web address on GitHub.
	URL string
	// Jobs are the jobs belonging to the run.
	Jobs []Job

	// branchDefaultsToRepo preserves SetRun's default-branch head_branch behavior
	// while SetWorkflowRuns leaves an empty head_branch as null.
	branchDefaultsToRepo bool
}

// Job describes one job of a workflow run.
type Job struct {
	// ID is the job's GitHub id.
	ID int64
	// RunID is the owning workflow run id; zero uses the run's id.
	RunID int64
	// Name is the job name shown in the run's job list.
	Name string
	// Status is the job's current state, such as "completed".
	Status string
	// Conclusion is the job's result, such as "success", when completed.
	Conclusion string
	// Labels are the runner labels requested by the job.
	Labels []string
	// Steps are the job steps.
	Steps []Step
	// URL is the job's web address on GitHub.
	URL string
	// StartedAt is when the job started; zero means it has not started. Read
	// times are UTC with second precision.
	StartedAt time.Time
	// CompletedAt is when the job finished; zero means it has not finished. Read
	// times are UTC with second precision.
	CompletedAt time.Time
}

type comment struct {
	ID        int64
	Issue     int
	Author    string
	Body      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type repository struct {
	id                      int64
	name                    string
	defaultBranch           string
	private                 bool
	heads                   func() map[string]string
	writeEnabled            bool
	remote                  RemoteBridge
	abnormalPaginationAfter int

	pushRestrictions          map[string]string
	protection                map[string][]RequiredCheck
	rulesets                  map[string][]RequiredCheck
	pushRequiredCheckFailures map[string]string

	issues         map[int]Issue
	closedEvents   map[int][]time.Time
	comments       map[int][]comment
	nextCommentID  int64
	issueExtras    map[int]issueExtra
	pulls          map[int]PullRequest
	runs           map[int64]WorkflowRun
	runAttempts    map[int64]map[int]WorkflowRun
	jobs           map[int64][]Job
	jobLogs        map[int64]string
	inProgressJobs int
	syntheticAt    time.Time
	checks         map[string][]CheckRun
	statuses       map[string][]Status
	runners        []Runner
}

// Rename changes the repository named from to the name to. The old name
// redirects to the repository by ID until another repository takes it.
func (s *Server) Rename(from, to string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	fromKey := strings.ToLower(from)
	id, ok := s.byName[fromKey]
	if !ok {
		s.t.Fatalf("fakegithub: Rename: project %q has no repository set by SetRepo", from)
		return
	}
	toKey := strings.ToLower(to)
	if existing, exists := s.byName[toKey]; exists && existing != id {
		s.t.Fatalf("fakegithub: Rename: project %q already exists", to)
		return
	}
	repo := s.repos[id]
	delete(s.byName, fromKey)
	repo.name = to
	s.byName[toKey] = id
	delete(s.redirects, toKey)
	if fromKey != toKey {
		s.redirects[fromKey] = id
	}
}

// SetRepo creates or updates the repository named owner/repo, including its
// write gate and remote bridge. Calling it again for the current name keeps
// stored issues, comments, pull requests and runs.
func (s *Server) SetRepo(project string, r Repo) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	key := strings.ToLower(project)
	defaultBranch := r.DefaultBranch
	if defaultBranch == "" {
		defaultBranch = "main"
	}

	if id, ok := s.byName[key]; ok {
		repo := s.repos[id]
		if r.ID != 0 && r.ID != id {
			if other, exists := s.repos[r.ID]; exists && other != repo {
				s.t.Fatalf("fakegithub: SetRepo: repository ID %d is already used by %q", r.ID, other.name)
				return
			}
			delete(s.repos, id)
			repo.id = r.ID
			s.repos[r.ID] = repo
			s.byName[key] = r.ID
			for name, redirect := range s.redirects {
				if redirect == id {
					s.redirects[name] = r.ID
				}
			}
		}
		repo.name = project
		repo.defaultBranch = defaultBranch
		repo.private = r.Private
		repo.heads = r.Heads
		repo.writeEnabled = r.WriteEnabled
		repo.remote = r.Remote
		repo.abnormalPaginationAfter = r.AbnormalPaginationAfter
		repo.initActionState()
		return
	}

	id := r.ID
	if id == 0 {
		id = s.nextID
		for s.repos[id] != nil {
			id++
		}
		s.nextID = id + 1
	} else if other, exists := s.repos[id]; exists {
		s.t.Fatalf("fakegithub: SetRepo: repository ID %d is already used by %q", id, other.name)
		return
	}

	delete(s.redirects, key)
	s.byName[key] = id
	s.repos[id] = &repository{
		id:                        id,
		name:                      project,
		defaultBranch:             defaultBranch,
		private:                   r.Private,
		heads:                     r.Heads,
		writeEnabled:              r.WriteEnabled,
		remote:                    r.Remote,
		abnormalPaginationAfter:   r.AbnormalPaginationAfter,
		pushRestrictions:          map[string]string{},
		protection:                map[string][]RequiredCheck{},
		rulesets:                  map[string][]RequiredCheck{},
		pushRequiredCheckFailures: map[string]string{},
		issues:                    map[int]Issue{},
		closedEvents:              map[int][]time.Time{},
		comments:                  map[int][]comment{},
		pulls:                     map[int]PullRequest{},
		runs:                      map[int64]WorkflowRun{},
		runAttempts:               map[int64]map[int]WorkflowRun{},
		jobs:                      map[int64][]Job{},
		jobLogs:                   map[int64]string{},
		checks:                    map[string][]CheckRun{},
		statuses:                  map[string][]Status{},
	}
}

// SetIssue stores or replaces the issue with i.Number. It fails the test if a
// pull request in the same repository already uses that number.
func (s *Server) SetIssue(project string, i Issue) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetIssue")
	if _, used := repo.pulls[i.Number]; used {
		s.t.Fatalf("fakegithub: SetIssue: issue %d is already used by a pull request in %q", i.Number, project)
		return
	}
	now := normalizeTime(s.now())
	old, hadOld := repo.issues[i.Number]

	out := cloneIssue(i)
	out.CreatedAt = normalizeTime(out.CreatedAt)
	out.UpdatedAt = normalizeTime(out.UpdatedAt)
	out.ClosedAt = normalizeTime(out.ClosedAt)
	for idx, at := range out.ReopenedAt {
		out.ReopenedAt[idx] = normalizeTime(at)
	}
	if out.State == "" {
		out.State = "open"
	}
	if out.CreatedAt.IsZero() {
		if hadOld && !old.CreatedAt.IsZero() {
			out.CreatedAt = old.CreatedAt
		} else {
			out.CreatedAt = now
		}
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = now
	}
	if out.State == "closed" {
		if out.ClosedAt.IsZero() {
			if hadOld && !old.ClosedAt.IsZero() {
				out.ClosedAt = old.ClosedAt
			} else {
				out.ClosedAt = now
			}
		}
	} else {
		out.ClosedAt = time.Time{}
	}
	repo.updateClosedEvents(i.Number, hadOld, old, out)
	repo.issues[i.Number] = out
}

// Issues returns a copy of every issue stored for project, ordered by number.
// Issues marked Deleted or TransferredTo are included; pull requests are not.
// It returns nil when project has no repository.
func (s *Server) Issues(project string) []Issue {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repositoryByNameLocked(project)
	if repo == nil {
		return nil
	}
	issues := make([]Issue, 0, len(repo.issues))
	for _, issue := range repo.issues {
		issues = append(issues, cloneIssue(issue))
	}
	slices.SortFunc(issues, func(a, b Issue) int {
		return cmpInt(a.Number, b.Number)
	})
	return issues
}

// AddComment appends a comment by "commenter" to the given issue or pull
// request and advances its updated time to the comment's time.
func (s *Server) AddComment(project string, issue int, body string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "AddComment")
	repo.nextCommentID++
	now := normalizeTime(s.now())
	c := comment{
		ID:        repo.nextCommentID,
		Issue:     issue,
		Author:    "commenter",
		Body:      body,
		CreatedAt: now,
		UpdatedAt: now,
	}
	repo.comments[issue] = append(repo.comments[issue], c)
	if target, ok := repo.issues[issue]; ok {
		target.UpdatedAt = now
		repo.issues[issue] = target
	}
	if pull, ok := repo.pulls[issue]; ok {
		pull.UpdatedAt = now
		repo.pulls[issue] = pull
	}
}

// SetPullRequest stores or replaces the pull request with p.Number. It fails
// the test if an issue in the same repository already uses that number.
func (s *Server) SetPullRequest(project string, p PullRequest) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetPullRequest")
	if _, used := repo.issues[p.Number]; used {
		s.t.Fatalf("fakegithub: SetPullRequest: pull request %d is already used by an issue in %q", p.Number, project)
		return
	}
	now := normalizeTime(s.now())
	old, hadOld := repo.pulls[p.Number]

	out := p
	out.CreatedAt = normalizeTime(out.CreatedAt)
	out.UpdatedAt = normalizeTime(out.UpdatedAt)
	if out.State == "" {
		out.State = "open"
	}
	if out.CreatedAt.IsZero() {
		if hadOld && !old.CreatedAt.IsZero() {
			out.CreatedAt = old.CreatedAt
		} else {
			out.CreatedAt = now
		}
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = now
	}
	repo.pulls[p.Number] = out
}

// SetRun stores or replaces the workflow run with r.ID.
func (s *Server) SetRun(project string, r WorkflowRun) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetRun")
	repo.initActionState()
	now := normalizeTime(s.now())
	old, hadOld := repo.runs[r.ID]

	out := cloneWorkflowRun(r)
	out.branchDefaultsToRepo = true
	out.CreatedAt = normalizeTime(out.CreatedAt)
	out.StartedAt = normalizeTime(out.StartedAt)
	out.UpdatedAt = normalizeTime(out.UpdatedAt)
	attempt := effectiveRunAttempt(out)
	out.Attempt = attempt
	out.RunAttempt = attempt
	out.Jobs = normalizeJobs(r.Jobs, out.ID)
	if out.Event == "" {
		out.Event = "push"
	}
	if out.CreatedAt.IsZero() {
		if hadOld && !old.CreatedAt.IsZero() {
			out.CreatedAt = old.CreatedAt
		} else {
			out.CreatedAt = now
		}
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = now
	}
	repo.runs[r.ID] = out
	repo.jobs[r.ID] = cloneJobs(out.Jobs)
}

func (r *repository) initActionState() {
	if r.runAttempts == nil {
		r.runAttempts = map[int64]map[int]WorkflowRun{}
	}
	if r.jobs == nil {
		r.jobs = map[int64][]Job{}
	}
	if r.jobLogs == nil {
		r.jobLogs = map[int64]string{}
	}
	if r.checks == nil {
		r.checks = map[string][]CheckRun{}
	}
	if r.statuses == nil {
		r.statuses = map[string][]Status{}
	}
}

func effectiveRunAttempt(run WorkflowRun) int {
	if run.RunAttempt != 0 {
		return run.RunAttempt
	}
	if run.Attempt != 0 {
		return run.Attempt
	}
	return 1
}

func cloneWorkflowRun(in WorkflowRun) WorkflowRun {
	out := in
	out.PullRequests = slices.Clone(in.PullRequests)
	out.Jobs = cloneJobs(in.Jobs)
	return out
}

func cloneJob(in Job) Job {
	out := in
	out.Labels = slices.Clone(in.Labels)
	out.Steps = slices.Clone(in.Steps)
	return out
}

func cloneJobs(in []Job) []Job {
	if in == nil {
		return nil
	}
	out := make([]Job, len(in))
	for i, job := range in {
		out[i] = cloneJob(job)
	}
	return out
}

func cloneCheckRun(in CheckRun) CheckRun {
	return in
}

func cloneCheckRuns(in []CheckRun) []CheckRun {
	if in == nil {
		return nil
	}
	out := make([]CheckRun, len(in))
	for i, run := range in {
		out[i] = cloneCheckRun(run)
	}
	return out
}

func cloneStatus(in Status) Status {
	return in
}

func cloneStatuses(in []Status) []Status {
	if in == nil {
		return nil
	}
	out := make([]Status, len(in))
	for i, status := range in {
		out[i] = cloneStatus(status)
	}
	return out
}

func cloneRunner(in Runner) Runner {
	out := in
	out.Labels = slices.Clone(in.Labels)
	return out
}

func normalizeJobs(in []Job, runID int64) []Job {
	if in == nil {
		return nil
	}
	out := make([]Job, len(in))
	for i, job := range in {
		current := cloneJob(job)
		if current.RunID == 0 {
			current.RunID = runID
		}
		current.StartedAt = normalizeTime(current.StartedAt)
		current.CompletedAt = normalizeTime(current.CompletedAt)
		out[i] = current
	}
	return out
}

func (s *Server) repoForSet(project, method string) *repository {
	id, ok := s.byName[strings.ToLower(project)]
	if !ok {
		s.t.Fatalf("fakegithub: %s: project %q has no repository set by SetRepo", method, project)
		return nil
	}
	return s.repos[id]
}

func cloneIssue(in Issue) Issue {
	out := in
	out.Labels = slices.Clone(in.Labels)
	out.ReopenedAt = slices.Clone(in.ReopenedAt)
	return out
}

func normalizeTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Time{}
	}
	return at.UTC().Truncate(time.Second)
}

func cmpTimeSeconds(a, b time.Time) int {
	return cmpInt64(a.Unix(), b.Unix())
}

func (r *repository) updateClosedEvents(number int, hadOld bool, old, out Issue) {
	events := slices.Clone(r.closedEvents[number])
	if hadOld && !old.ClosedAt.IsZero() {
		events = append(events, old.ClosedAt)
	}
	if !out.ClosedAt.IsZero() {
		events = append(events, out.ClosedAt)
	}
	if len(out.ReopenedAt) == 0 {
		events = nil
		if !out.ClosedAt.IsZero() {
			events = []time.Time{out.ClosedAt}
		}
	} else {
		lastReopen := out.ReopenedAt[0]
		for _, at := range out.ReopenedAt[1:] {
			if at.After(lastReopen) {
				lastReopen = at
			}
		}
		kept := events[:0]
		for _, at := range events {
			if !at.After(lastReopen) || (!out.ClosedAt.IsZero() && at.Equal(out.ClosedAt)) {
				kept = append(kept, at)
			}
		}
		events = kept
	}
	slices.SortFunc(events, cmpTimeSeconds)
	deduped := events[:0]
	for _, at := range events {
		if len(deduped) == 0 || !deduped[len(deduped)-1].Equal(at) {
			deduped = append(deduped, at)
		}
	}
	if len(deduped) == 0 {
		delete(r.closedEvents, number)
		return
	}
	if r.closedEvents == nil {
		r.closedEvents = map[int][]time.Time{}
	}
	r.closedEvents[number] = deduped
}
