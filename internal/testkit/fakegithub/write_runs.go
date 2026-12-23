package fakegithub

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func init() {
	addRoutes(func(s *Server) {
		s.route("/actions/runs/{run_id}", s.readActionsRun)
		s.route("/actions/runs/{run_id}/attempts/{attempt_number}", s.readActionsRunAttempt)
		s.route("/actions/jobs/{job_id}/logs", s.readJobLogsRedirect)
		s.route("/actions/jobs/{job_id}/logs/content", s.readJobLogsContent)
		s.route("/actions/runners", s.readActionsRunners)
		s.writeRoute(http.MethodPost, "/actions/runs/{run_id}/rerun-failed-jobs", s.rerunFailedJobs)
		s.writeRoute(http.MethodPost, "/actions/runs/{run_id}/cancel", s.cancelRun)
	})
}

type actionsRunnerLabelBody struct {
	Name string `json:"name"`
}

type actionsRunnerBody struct {
	ID     int64                    `json:"id"`
	Name   string                   `json:"name"`
	Status string                   `json:"status"`
	Busy   bool                     `json:"busy"`
	Labels []actionsRunnerLabelBody `json:"labels"`
}

type actionsRunnersEnvelope struct {
	TotalCount int   `json:"total_count"`
	Runners    []any `json:"runners"`
}

func actionsNoQuery(s *Server, req *http.Request) (bool, reply) {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return false, s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q); reason != "" {
		return false, s.actionsBadRequest(req, reason)
	}
	return true, reply{}
}

func lookupActionsRun(r *repository, runID int64) (WorkflowRun, bool) {
	if run, ok := r.runs[runID]; ok {
		return cloneWorkflowRun(run), true
	}
	if synthetic, _, ok := r.syntheticStateLocked(); ok && synthetic.ID == runID {
		return synthetic, true
	}
	return WorkflowRun{}, false
}

func (s *Server) readActionsRun(r *repository, req *http.Request) reply {
	if ok, bad := actionsNoQuery(s, req); !ok {
		return bad
	}
	runID, err := strconv.ParseInt(req.PathValue("run_id"), 10, 64)
	if err != nil {
		return actionsNotFound()
	}
	run, ok := lookupActionsRun(r, runID)
	if !ok {
		return actionsNotFound()
	}
	return reply{Body: actionsRunJSON(r, run)}
}

func (s *Server) readActionsRunAttempt(r *repository, req *http.Request) reply {
	if ok, bad := actionsNoQuery(s, req); !ok {
		return bad
	}
	runID, err := strconv.ParseInt(req.PathValue("run_id"), 10, 64)
	if err != nil {
		return actionsNotFound()
	}
	attempt, err := strconv.Atoi(req.PathValue("attempt_number"))
	if err != nil || attempt <= 0 {
		return actionsNotFound()
	}
	if run, ok := r.runs[runID]; ok {
		if effectiveRunAttempt(run) == attempt {
			return reply{Body: actionsRunJSON(r, cloneWorkflowRun(run))}
		}
		if saved, ok := r.runAttempts[runID][attempt]; ok {
			return reply{Body: actionsRunJSON(r, cloneWorkflowRun(saved))}
		}
		return actionsNotFound()
	}
	if synthetic, _, ok := r.syntheticStateLocked(); ok && synthetic.ID == runID {
		if effectiveRunAttempt(synthetic) == attempt {
			return reply{Body: actionsRunJSON(r, synthetic)}
		}
	}
	return actionsNotFound()
}

func (s *Server) readJobLogsRedirect(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "max_bytes"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	jobID, err := strconv.ParseInt(req.PathValue("job_id"), 10, 64)
	if err != nil {
		return fakeErrorReply(http.StatusGone, "Gone")
	}
	text, ok := r.jobLogs[jobID]
	if !ok {
		return fakeErrorReply(http.StatusGone, "Gone")
	}
	location := "/repos/" + r.name + "/actions/jobs/" + strconv.FormatInt(jobID, 10) + "/logs/content"
	if req.URL.RawQuery != "" {
		location += "?" + req.URL.RawQuery
	}
	return reply{Status: http.StatusFound, Location: location, ETagSeed: text}
}

func (s *Server) readJobLogsContent(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "max_bytes"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	jobID, err := strconv.ParseInt(req.PathValue("job_id"), 10, 64)
	if err != nil {
		return fakeErrorReply(http.StatusGone, "Gone")
	}
	text, ok := r.jobLogs[jobID]
	if !ok {
		return fakeErrorReply(http.StatusGone, "Gone")
	}
	body := []byte(text)
	if limit, ok := jobLogByteLimit(q, req.Header.Get("Range")); ok && int64(len(body)) > limit {
		body = body[len(body)-int(limit):]
	}
	return reply{ContentType: "text/plain", RawBody: body}
}

func jobLogByteLimit(q url.Values, rangeHeader string) (int64, bool) {
	var limit int64
	found := false
	if raw := q.Get("max_bytes"); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed >= 0 {
			limit = parsed
			found = true
		}
	}
	if raw := strings.TrimSpace(rangeHeader); raw != "" {
		lower := strings.ToLower(raw)
		if strings.HasPrefix(lower, "bytes=-") {
			suffix := strings.TrimSpace(raw[len("bytes=-"):])
			if parsed, err := strconv.ParseInt(suffix, 10, 64); err == nil && parsed >= 0 {
				if !found || parsed < limit {
					limit = parsed
					found = true
				}
			}
		}
	}
	return limit, found
}

func (s *Server) readActionsRunners(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "page", "per_page"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	items := make([]any, len(r.runners))
	for i, runner := range r.runners {
		labels := make([]actionsRunnerLabelBody, len(runner.Labels))
		for j, label := range runner.Labels {
			labels[j] = actionsRunnerLabelBody{Name: label}
		}
		items[i] = actionsRunnerBody{
			ID:     runner.ID,
			Name:   runner.Name,
			Status: runner.Status,
			Busy:   runner.Busy,
			Labels: labels,
		}
	}
	return reply{
		List: items,
		Wrap: func(page []any, total int) any {
			return actionsRunnersEnvelope{TotalCount: total, Runners: page}
		},
	}
}

func isFailedConclusion(conclusion string) bool {
	switch conclusion {
	case "failure", "timed_out", "cancelled":
		return true
	default:
		return false
	}
}

func (s *Server) rerunFailedJobs(r *repository, req *http.Request) reply {
	if ok, bad := actionsNoQuery(s, req); !ok {
		return bad
	}
	runID, err := strconv.ParseInt(req.PathValue("run_id"), 10, 64)
	if err != nil {
		return actionsNotFound()
	}
	run, ok := r.runs[runID]
	if !ok {
		return actionsNotFound()
	}
	now := normalizeTime(s.now())
	if r.runAttempts == nil {
		r.runAttempts = map[int64]map[int]WorkflowRun{}
	}
	if r.runAttempts[runID] == nil {
		r.runAttempts[runID] = map[int]WorkflowRun{}
	}
	if r.attemptJobs == nil {
		r.attemptJobs = map[int64]map[int][]Job{}
	}
	if r.attemptJobs[runID] == nil {
		r.attemptJobs[runID] = map[int][]Job{}
	}
	oldAttempt := effectiveRunAttempt(run)
	oldJobs, hasJobs := r.jobs[runID]
	if !hasJobs && run.Jobs != nil {
		oldJobs = run.Jobs
		hasJobs = true
	}
	saved := cloneWorkflowRun(run)
	saved.Attempt = oldAttempt
	saved.RunAttempt = oldAttempt
	saved.Jobs = cloneJobs(oldJobs)
	r.runAttempts[runID][oldAttempt] = saved
	r.attemptJobs[runID][oldAttempt] = cloneJobs(oldJobs)
	nextAttempt := oldAttempt + 1
	run.Attempt = nextAttempt
	run.RunAttempt = nextAttempt
	run.Status = "queued"
	run.Conclusion = ""
	run.StartedAt = now
	run.UpdatedAt = now
	if hasJobs {
		updated := cloneJobs(oldJobs)
		for i := range updated {
			if isFailedConclusion(updated[i].Conclusion) {
				updated[i].Status = "queued"
				updated[i].Conclusion = ""
				updated[i].StartedAt = now
				updated[i].CompletedAt = time.Time{}
			}
		}
		r.jobs[runID] = updated
		run.Jobs = cloneJobs(updated)
	}
	r.runs[runID] = run
	for head, checks := range r.checks {
		changed := false
		updated := cloneCheckRuns(checks)
		for i := range updated {
			if updated[i].CheckSuiteID == run.CheckSuiteID && isFailedConclusion(updated[i].Conclusion) {
				updated[i].Status = "queued"
				updated[i].Conclusion = ""
				updated[i].CompletedAt = time.Time{}
				updated[i].StartedAt = now
				changed = true
			}
		}
		if changed {
			r.checks[head] = updated
		}
	}
	return reply{Status: http.StatusCreated}
}

func (s *Server) cancelRun(r *repository, req *http.Request) reply {
	if ok, bad := actionsNoQuery(s, req); !ok {
		return bad
	}
	runID, err := strconv.ParseInt(req.PathValue("run_id"), 10, 64)
	if err != nil {
		return actionsNotFound()
	}
	run, ok := r.runs[runID]
	if !ok {
		return actionsNotFound()
	}
	if run.Status == "completed" {
		return fakeErrorReply(http.StatusConflict, "Cannot cancel a completed run")
	}
	now := normalizeTime(s.now())
	if jobs, ok := r.jobs[runID]; ok {
		updated := cloneJobs(jobs)
		for i := range updated {
			if updated[i].Status == "in_progress" {
				updated[i].Status = "completed"
				updated[i].Conclusion = "cancelled"
				updated[i].CompletedAt = now
			}
		}
		r.jobs[runID] = updated
		run.Jobs = cloneJobs(updated)
	}
	run.Status = "completed"
	run.Conclusion = "cancelled"
	run.UpdatedAt = now
	r.runs[runID] = run
	return reply{Status: http.StatusAccepted}
}
