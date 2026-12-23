package fakegithub

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

func init() {
	addRoutes(func(s *Server) {
		s.route("/actions/runs", s.readActionsRuns)
		s.route("/actions/runs/{run_id}/jobs", s.readActionsRunJobs)
		s.route("/actions/runs/{run_id}/attempts/{attempt_number}/jobs", s.readActionsRunAttemptJobs)
	})
}

type actionsRunBody struct {
	ID           int64                    `json:"id"`
	Name         string                   `json:"name"`
	HeadBranch   *string                  `json:"head_branch"`
	HeadSHA      string                   `json:"head_sha"`
	Event        string                   `json:"event"`
	Status       string                   `json:"status"`
	Conclusion   *string                  `json:"conclusion"`
	CheckSuiteID int64                    `json:"check_suite_id"`
	RunAttempt   int                      `json:"run_attempt"`
	CreatedAt    *time.Time               `json:"created_at"`
	RunStartedAt *time.Time               `json:"run_started_at"`
	UpdatedAt    *time.Time               `json:"updated_at"`
	HTMLURL      string                   `json:"html_url"`
	PullRequests []actionsPullRequestBody `json:"pull_requests"`
}

type actionsPullRequestBody struct {
	Number int `json:"number"`
}

type actionsStepBody struct {
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
}

type actionsJobBody struct {
	ID          int64             `json:"id"`
	RunID       int64             `json:"run_id"`
	Name        string            `json:"name"`
	Status      string            `json:"status"`
	Conclusion  *string           `json:"conclusion"`
	Labels      []string          `json:"labels"`
	Steps       []actionsStepBody `json:"steps"`
	HTMLURL     string            `json:"html_url"`
	StartedAt   *time.Time        `json:"started_at"`
	CompletedAt *time.Time        `json:"completed_at"`
}

type actionsRunsEnvelope struct {
	TotalCount   int   `json:"total_count"`
	WorkflowRuns []any `json:"workflow_runs"`
}

type actionsJobsEnvelope struct {
	TotalCount int   `json:"total_count"`
	Jobs       []any `json:"jobs"`
}

type actionsErrorBody struct {
	Message string `json:"message"`
}

func (s *Server) readActionsRuns(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "branch", "created", "event", "head_sha", "page", "per_page", "status"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	branch := q.Get("branch")
	if _, ok := q["branch"]; ok && branch == "" {
		return s.actionsBadRequest(req, `query parameter "branch" must not be empty`)
	}
	event := q.Get("event")
	if _, ok := q["event"]; ok && event == "" {
		return s.actionsBadRequest(req, `query parameter "event" must not be empty`)
	}
	headSHA := q.Get("head_sha")
	if _, ok := q["head_sha"]; ok && headSHA == "" {
		return s.actionsBadRequest(req, `query parameter "head_sha" must not be empty`)
	}
	status := q.Get("status")
	if _, ok := q["status"]; ok && status == "" {
		return s.actionsBadRequest(req, `query parameter "status" must not be empty`)
	}
	var createdFrom, createdTo time.Time
	hasCreated := false
	if _, ok := q["created"]; ok {
		from, to, reason := parseActionsCreated(q.Get("created"))
		if reason != "" {
			return s.actionsBadRequest(req, reason)
		}
		createdFrom, createdTo = from, to
		hasCreated = true
	}
	filtered := hasCreated
	for _, key := range []string{"branch", "event", "head_sha", "status"} {
		if _, ok := q[key]; ok {
			filtered = true
			break
		}
	}

	runs := make([]WorkflowRun, 0, len(r.runs))
	for _, run := range r.runs {
		if branch != "" && actionsRunBranch(r, run) != branch {
			continue
		}
		if event != "" && run.Event != event {
			continue
		}
		if headSHA != "" && run.HeadSHA != headSHA {
			continue
		}
		if status != "" && run.Status != status {
			continue
		}
		if hasCreated && !actionsWithinCreated(run.CreatedAt, createdFrom, createdTo) {
			continue
		}
		runs = append(runs, cloneWorkflowRun(run))
	}
	sort.SliceStable(runs, func(i, j int) bool {
		if !runs[i].CreatedAt.Equal(runs[j].CreatedAt) {
			return runs[i].CreatedAt.After(runs[j].CreatedAt)
		}
		return runs[i].ID > runs[j].ID
	})
	if status == "in_progress" && headSHA == "" && event == "" && branch == "" {
		if synthetic, _, ok := r.syntheticStateLocked(); ok {
			if !hasCreated || actionsWithinCreated(synthetic.CreatedAt, createdFrom, createdTo) {
				runs = append(runs, synthetic)
			}
		}
	}
	fullTotal := len(runs)
	items := make([]any, len(runs))
	for i, run := range runs {
		items[i] = actionsRunJSON(r, run)
	}
	var listed []any
	if filtered && len(items) > actionsRunListCap {
		listed = items[:actionsRunListCap]
	} else {
		listed = items
	}
	return reply{
		List: listed,
		Wrap: func(page []any, total int) any {
			return actionsRunsEnvelope{TotalCount: fullTotal, WorkflowRuns: page}
		},
	}
}

const actionsRunListCap = 1000

func parseActionsCreated(raw string) (time.Time, time.Time, string) {
	if raw == "" {
		return time.Time{}, time.Time{}, `query parameter "created" must not be empty`
	}
	if strings.Count(raw, "..") != 1 {
		return time.Time{}, time.Time{}, `query parameter "created" must be <from>..<to>`
	}
	fromRaw, toRaw, _ := strings.Cut(raw, "..")
	if fromRaw == "" || toRaw == "" {
		return time.Time{}, time.Time{}, `query parameter "created" must have both <from> and <to>`
	}
	from, ok := parseActionsCreatedTime(fromRaw)
	if !ok {
		return time.Time{}, time.Time{}, fmt.Sprintf("query parameter \"created\" from %q must be a UTC RFC3339 timestamp in seconds", fromRaw)
	}
	to, ok := parseActionsCreatedTime(toRaw)
	if !ok {
		return time.Time{}, time.Time{}, fmt.Sprintf("query parameter \"created\" to %q must be a UTC RFC3339 timestamp in seconds", toRaw)
	}
	return from, to, ""
}

func parseActionsCreatedTime(raw string) (time.Time, bool) {
	if !strings.HasSuffix(raw, "Z") {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || parsed.Nanosecond() != 0 {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func actionsWithinCreated(at, from, to time.Time) bool {
	at = at.UTC().Truncate(time.Second)
	return !at.Before(from) && !at.After(to)
}

func (s *Server) readActionsRunJobs(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "filter", "page", "per_page"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if values, ok := q["filter"]; ok && values[0] != "latest" {
		return s.actionsBadRequest(req, fmt.Sprintf("unsupported filter %q", values[0]))
	}

	id, err := strconv.ParseInt(req.PathValue("run_id"), 10, 64)
	if err != nil {
		return actionsNotFound()
	}
	run, ok := r.runs[id]
	var jobsInput []Job
	if ok {
		jobsInput = r.jobs[id]
		if jobsInput == nil {
			jobsInput = run.Jobs
		}
	} else if synthetic, syntheticJobs, found := r.syntheticStateLocked(); found && synthetic.ID == id {
		run = synthetic
		jobsInput = syntheticJobs
		ok = true
	}
	if !ok {
		return actionsNotFound()
	}

	jobs := make([]any, len(jobsInput))
	for i, job := range jobsInput {
		jobs[i] = actionsJobJSON(job, run)
	}
	return reply{
		List: jobs,
		Wrap: func(page []any, total int) any {
			return actionsJobsEnvelope{TotalCount: total, Jobs: page}
		},
	}
}

func (s *Server) readActionsRunAttemptJobs(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "page", "per_page"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}

	runID, err := strconv.ParseInt(req.PathValue("run_id"), 10, 64)
	if err != nil {
		return actionsNotFound()
	}
	attempt, err := strconv.Atoi(req.PathValue("attempt_number"))
	if err != nil || attempt <= 0 {
		return actionsNotFound()
	}
	run, jobsInput, ok := actionsAttemptJobs(r, runID, attempt)
	if !ok {
		return actionsNotFound()
	}

	jobs := make([]any, len(jobsInput))
	for i, job := range jobsInput {
		jobs[i] = actionsJobJSON(job, run)
	}
	return reply{
		List: jobs,
		Wrap: func(page []any, total int) any {
			return actionsJobsEnvelope{TotalCount: total, Jobs: page}
		},
	}
}

func actionsAttemptJobs(r *repository, runID int64, attempt int) (WorkflowRun, []Job, bool) {
	if run, ok := r.runs[runID]; ok {
		if effectiveRunAttempt(run) == attempt {
			jobsInput := r.jobs[runID]
			if jobsInput == nil {
				jobsInput = run.Jobs
			}
			return run, jobsInput, true
		}
		if saved, ok := r.runAttempts[runID][attempt]; ok {
			if jobs, ok := r.attemptJobs[runID][attempt]; ok {
				return saved, jobs, true
			}
			return saved, saved.Jobs, true
		}
		return WorkflowRun{}, nil, false
	}
	if synthetic, syntheticJobs, ok := r.syntheticStateLocked(); ok && synthetic.ID == runID {
		if effectiveRunAttempt(synthetic) == attempt {
			return synthetic, syntheticJobs, true
		}
	}
	return WorkflowRun{}, nil, false
}

func actionsRunJSON(r *repository, run WorkflowRun) actionsRunBody {
	prs := make([]actionsPullRequestBody, len(run.PullRequests))
	for i, number := range run.PullRequests {
		prs[i] = actionsPullRequestBody{Number: number}
	}
	branch := actionsRunBranch(r, run)
	var headBranch *string
	if branch != "" {
		headBranch = &branch
	}
	return actionsRunBody{
		ID:           run.ID,
		Name:         run.Name,
		HeadBranch:   headBranch,
		HeadSHA:      run.HeadSHA,
		Event:        run.Event,
		Status:       run.Status,
		Conclusion:   actionsNullableString(run.Conclusion),
		CheckSuiteID: run.CheckSuiteID,
		RunAttempt:   effectiveRunAttempt(run),
		CreatedAt:    actionsNullableTime(run.CreatedAt),
		RunStartedAt: actionsStartTime(run.StartedAt, run.CreatedAt),
		UpdatedAt:    actionsNullableTime(run.UpdatedAt),
		HTMLURL:      run.URL,
		PullRequests: prs,
	}
}

func actionsJobJSON(job Job, run WorkflowRun) actionsJobBody {
	runID := job.RunID
	if runID == 0 {
		runID = run.ID
	}
	labels := make([]string, len(job.Labels))
	copy(labels, job.Labels)
	steps := make([]actionsStepBody, len(job.Steps))
	for i, step := range job.Steps {
		steps[i] = actionsStepBody{
			Name:       step.Name,
			Status:     step.Status,
			Conclusion: actionsNullableString(step.Conclusion),
		}
	}
	return actionsJobBody{
		ID:          job.ID,
		RunID:       runID,
		Name:        job.Name,
		Status:      job.Status,
		Conclusion:  actionsNullableString(job.Conclusion),
		Labels:      labels,
		Steps:       steps,
		HTMLURL:     job.URL,
		StartedAt:   actionsStartTime(job.StartedAt, run.CreatedAt),
		CompletedAt: actionsNullableTime(job.CompletedAt),
	}
}

func actionsRunBranch(r *repository, run WorkflowRun) string {
	if run.HeadBranch != "" {
		return run.HeadBranch
	}
	if run.Branch != "" {
		return run.Branch
	}
	if run.branchDefaultsToRepo {
		return r.defaultBranch
	}
	return ""
}

func actionsParseQuery(req *http.Request) (url.Values, string) {
	q, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		return nil, "malformed query string"
	}
	return q, ""
}

func actionsUnsupportedQuery(q url.Values, allowed ...string) string {
	keys := make([]string, 0, len(q))
	for key := range q {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		supported := false
		for _, name := range allowed {
			if key == name {
				supported = true
				break
			}
		}
		if !supported {
			return fmt.Sprintf("unsupported query parameter %q", key)
		}
		if len(q[key]) != 1 {
			return fmt.Sprintf("query parameter %q given %d times", key, len(q[key]))
		}
	}
	return ""
}

func (s *Server) actionsBadRequest(req *http.Request, reason string) reply {
	s.recordFailure("fakegithub: %s: %s", req.URL.RequestURI(), reason)
	return reply{
		Status: http.StatusBadRequest,
		Body:   actionsErrorBody{Message: reason},
	}
}

func actionsNotFound() reply {
	return reply{
		Status: http.StatusNotFound,
		Body:   actionsErrorBody{Message: "Not Found"},
	}
}

func actionsNullableString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func actionsNullableTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	utc := value.UTC().Truncate(time.Second)
	return &utc
}

func actionsStartTime(value, created time.Time) *time.Time {
	if value.IsZero() {
		value = created
	}
	utc := value.UTC().Truncate(time.Second)
	return &utc
}

const syntheticIDBase int64 = 1_000_000_000

func (r *repository) syntheticIDsLocked(count int) (int64, []int64) {
	used := make(map[int64]struct{}, len(r.runs)+len(r.jobs)+count+1)
	for _, run := range r.runs {
		used[run.ID] = struct{}{}
		for _, job := range run.Jobs {
			used[job.ID] = struct{}{}
		}
	}
	for runID, jobs := range r.jobs {
		used[runID] = struct{}{}
		for _, job := range jobs {
			used[job.ID] = struct{}{}
		}
	}
	cursor := syntheticIDBase
	next := func() int64 {
		for {
			if _, taken := used[cursor]; !taken {
				used[cursor] = struct{}{}
				id := cursor
				cursor++
				return id
			}
			cursor++
		}
	}
	runID := next()
	jobIDs := make([]int64, count)
	for i := range jobIDs {
		jobIDs[i] = next()
	}
	return runID, jobIDs
}

func (r *repository) syntheticStateLocked() (WorkflowRun, []Job, bool) {
	if r.inProgressJobs <= 0 {
		return WorkflowRun{}, nil, false
	}
	runID, jobIDs := r.syntheticIDsLocked(r.inProgressJobs)
	run := WorkflowRun{
		ID:           runID,
		Name:         "in-progress",
		Status:       "in_progress",
		CheckSuiteID: runID,
		Attempt:      1,
		RunAttempt:   1,
		CreatedAt:    r.syntheticAt,
		StartedAt:    r.syntheticAt,
		UpdatedAt:    r.syntheticAt,
		PullRequests: []int{},
	}
	jobs := make([]Job, r.inProgressJobs)
	for i := range jobs {
		jobs[i] = Job{
			ID:        jobIDs[i],
			RunID:     runID,
			Name:      fmt.Sprintf("in-progress-%d", i+1),
			Status:    "in_progress",
			Labels:    []string{},
			Steps:     []Step{},
			StartedAt: r.syntheticAt,
		}
	}
	return run, jobs, true
}
