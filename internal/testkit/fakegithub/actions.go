package fakegithub

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"
)

func init() {
	addRoutes(func(s *Server) {
		s.route("/actions/runs", s.readActionsRuns)
		s.route("/actions/runs/{run_id}/jobs", s.readActionsRunJobs)
	})
}

type actionsRunBody struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	HeadBranch   string     `json:"head_branch"`
	HeadSHA      string     `json:"head_sha"`
	Event        string     `json:"event"`
	Status       string     `json:"status"`
	Conclusion   *string    `json:"conclusion"`
	RunAttempt   int        `json:"run_attempt"`
	CreatedAt    *time.Time `json:"created_at"`
	RunStartedAt *time.Time `json:"run_started_at"`
	UpdatedAt    *time.Time `json:"updated_at"`
	HTMLURL      string     `json:"html_url"`
}

type actionsJobBody struct {
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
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
	if reason = actionsUnsupportedQuery(q, "branch", "event", "page", "per_page", "status"); reason != "" {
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
	status := q.Get("status")
	if _, ok := q["status"]; ok && status == "" {
		return s.actionsBadRequest(req, `query parameter "status" must not be empty`)
	}

	runs := make([]WorkflowRun, 0, len(r.runs))
	for _, run := range r.runs {
		if branch != "" && actionsRunBranch(r, run) != branch {
			continue
		}
		if event != "" && run.Event != event {
			continue
		}
		if status != "" && run.Status != status {
			continue
		}
		runs = append(runs, run)
	}
	sort.SliceStable(runs, func(i, j int) bool {
		if !runs[i].CreatedAt.Equal(runs[j].CreatedAt) {
			return runs[i].CreatedAt.After(runs[j].CreatedAt)
		}
		return runs[i].ID > runs[j].ID
	})
	items := make([]any, len(runs))
	for i, run := range runs {
		items[i] = actionsRunJSON(r, run)
	}
	return reply{
		List: items,
		Wrap: func(page []any, total int) any {
			return actionsRunsEnvelope{TotalCount: total, WorkflowRuns: page}
		},
	}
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
	if !ok {
		return actionsNotFound()
	}

	jobs := make([]any, len(run.Jobs))
	for i, job := range run.Jobs {
		jobs[i] = actionsJobJSON(job, run.CreatedAt)
	}
	return reply{
		List: jobs,
		Wrap: func(page []any, total int) any {
			return actionsJobsEnvelope{TotalCount: total, Jobs: page}
		},
	}
}

func actionsRunJSON(r *repository, run WorkflowRun) actionsRunBody {
	return actionsRunBody{
		ID:           run.ID,
		Name:         run.Name,
		HeadBranch:   actionsRunBranch(r, run),
		HeadSHA:      run.HeadSHA,
		Event:        run.Event,
		Status:       run.Status,
		Conclusion:   actionsNullableString(run.Conclusion),
		RunAttempt:   run.Attempt,
		CreatedAt:    actionsNullableTime(run.CreatedAt),
		RunStartedAt: actionsStartTime(run.StartedAt, run.CreatedAt),
		UpdatedAt:    actionsNullableTime(run.UpdatedAt),
		HTMLURL:      run.URL,
	}
}

func actionsJobJSON(job Job, created time.Time) actionsJobBody {
	return actionsJobBody{
		Name:        job.Name,
		Status:      job.Status,
		Conclusion:  actionsNullableString(job.Conclusion),
		StartedAt:   actionsStartTime(job.StartedAt, created),
		CompletedAt: actionsNullableTime(job.CompletedAt),
	}
}

func actionsRunBranch(r *repository, run WorkflowRun) string {
	if run.Branch != "" {
		return run.Branch
	}
	return r.defaultBranch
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
