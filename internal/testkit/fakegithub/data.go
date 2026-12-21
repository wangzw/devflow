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

// WorkflowRun describes one GitHub Actions workflow run and its jobs.
type WorkflowRun struct {
	// ID is the run's GitHub id, used in /actions/runs/{run_id} paths; it is
	// not the run_number.
	ID int64
	// Name is the workflow that produced the run.
	Name string
	// Branch is the run's head_branch; empty means the repository's default branch.
	Branch string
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
}

// Job describes one job of a workflow run.
type Job struct {
	// Name is the job name shown in the run's job list.
	Name string
	// Status is the job's current state, such as "completed".
	Status string
	// Conclusion is the job's result, such as "success", when completed.
	Conclusion string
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
	id            int64
	name          string
	defaultBranch string
	private       bool
	heads         func() map[string]string
	writeEnabled  bool
	remote        RemoteBridge

	pushRestrictions map[string]string

	issues        map[int]Issue
	closedEvents  map[int][]time.Time
	comments      map[int][]comment
	nextCommentID int64
	issueExtras   map[int]issueExtra
	pulls         map[int]PullRequest
	runs          map[int64]WorkflowRun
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
		id:               id,
		name:             project,
		defaultBranch:    defaultBranch,
		private:          r.Private,
		heads:            r.Heads,
		writeEnabled:     r.WriteEnabled,
		remote:           r.Remote,
		pushRestrictions: map[string]string{},
		issues:           map[int]Issue{},
		closedEvents:     map[int][]time.Time{},
		comments:         map[int][]comment{},
		pulls:            map[int]PullRequest{},
		runs:             map[int64]WorkflowRun{},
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
	now := normalizeTime(s.now())
	old, hadOld := repo.runs[r.ID]

	out := r
	out.CreatedAt = normalizeTime(out.CreatedAt)
	out.StartedAt = normalizeTime(out.StartedAt)
	out.UpdatedAt = normalizeTime(out.UpdatedAt)
	out.Jobs = slices.Clone(r.Jobs)
	for idx := range out.Jobs {
		out.Jobs[idx].StartedAt = normalizeTime(out.Jobs[idx].StartedAt)
		out.Jobs[idx].CompletedAt = normalizeTime(out.Jobs[idx].CompletedAt)
	}
	if out.Event == "" {
		out.Event = "push"
	}
	if out.Attempt == 0 {
		out.Attempt = 1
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
