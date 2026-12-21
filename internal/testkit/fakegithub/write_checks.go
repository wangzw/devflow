package fakegithub

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func init() {
	addRoutes(func(s *Server) {
		s.route("/commits/{ref}/check-runs", s.readCheckRuns)
		s.route("/commits/{ref}/status", s.readCombinedStatus)
		s.route("/commits/{ref}/statuses", s.readCommitStatusList)
	})
}

type checkRunIDBody struct {
	ID int64 `json:"id"`
}

type checkRunBody struct {
	ID          int64          `json:"id"`
	Name        string         `json:"name"`
	Status      string         `json:"status"`
	Conclusion  *string        `json:"conclusion"`
	App         checkRunIDBody `json:"app"`
	CheckSuite  checkRunIDBody `json:"check_suite"`
	HeadSHA     string         `json:"head_sha"`
	StartedAt   *time.Time     `json:"started_at"`
	CompletedAt *time.Time     `json:"completed_at"`
	DetailsURL  string         `json:"details_url"`
	Output      CheckRunOutput `json:"output"`
}

type checkRunsEnvelope struct {
	TotalCount int   `json:"total_count"`
	CheckRuns  []any `json:"check_runs"`
}

type commitStatusBody struct {
	ID          int64  `json:"id"`
	Context     string `json:"context"`
	State       string `json:"state"`
	Description string `json:"description"`
	TargetURL   string `json:"target_url"`
	CreatedAt   string `json:"created_at"`
}

type commitStatusEnvelope struct {
	State      string `json:"state"`
	SHA        string `json:"sha"`
	TotalCount int    `json:"total_count"`
	Statuses   []any  `json:"statuses"`
}

func looksLikeCommitSHA(ref string) bool {
	if len(ref) != 40 {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func (r *repository) checksForRef(ref string) []CheckRun {
	if runs, ok := r.checks[ref]; ok {
		return cloneCheckRuns(runs)
	}
	if r.remote != nil && !looksLikeCommitSHA(ref) {
		if sha, ok := r.remote.RemoteHead(ref); ok {
			if runs, ok := r.checks[sha]; ok {
				return cloneCheckRuns(runs)
			}
		}
	}
	return nil
}

func (r *repository) statusesForRef(ref string) []Status {
	if statuses, ok := r.statuses[ref]; ok {
		return cloneStatuses(statuses)
	}
	if r.remote != nil && !looksLikeCommitSHA(ref) {
		if sha, ok := r.remote.RemoteHead(ref); ok {
			if statuses, ok := r.statuses[sha]; ok {
				return cloneStatuses(statuses)
			}
		}
	}
	return nil
}

func (s *Server) readCheckRuns(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "app_id", "check_name", "filter", "page", "per_page"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	for _, name := range []string{"app_id", "check_name", "filter"} {
		if _, ok := q[name]; ok && q.Get(name) == "" {
			return s.actionsBadRequest(req, fmt.Sprintf("query parameter %q must not be empty", name))
		}
	}
	if filter, ok := q["filter"]; ok && filter[0] != "latest" {
		return s.actionsBadRequest(req, fmt.Sprintf("unsupported filter %q", filter[0]))
	}
	var appID int64
	filterApp := false
	if raw, ok := q["app_id"]; ok {
		parsed, err := strconv.ParseInt(raw[0], 10, 64)
		if err != nil {
			return s.actionsBadRequest(req, fmt.Sprintf("invalid app_id %q", raw[0]))
		}
		appID = parsed
		filterApp = true
	}
	name := q.Get("check_name")
	filterLatest := q.Get("filter") == "latest"

	runs := r.checksForRef(req.PathValue("ref"))
	filtered := make([]CheckRun, 0, len(runs))
	for _, run := range runs {
		if name != "" && run.Name != name {
			continue
		}
		if filterApp && run.AppID != appID {
			continue
		}
		filtered = append(filtered, run)
	}
	if filterLatest {
		filtered = pickLatestCheckRuns(filtered)
	}
	items := make([]any, len(filtered))
	for i, run := range filtered {
		items[i] = checkRunJSON(run)
	}
	return reply{
		List: items,
		Wrap: func(page []any, total int) any {
			return checkRunsEnvelope{TotalCount: total, CheckRuns: page}
		},
	}
}

func pickLatestCheckRuns(runs []CheckRun) []CheckRun {
	best := make(map[string]int, len(runs))
	for i, run := range runs {
		index, ok := best[run.Name]
		if !ok {
			best[run.Name] = i
			continue
		}
		current := runs[index]
		if run.StartedAt.After(current.StartedAt) ||
			(run.StartedAt.Equal(current.StartedAt) && run.ID > current.ID) {
			best[run.Name] = i
		}
	}
	out := make([]CheckRun, 0, len(best))
	for i, run := range runs {
		if best[run.Name] == i {
			out = append(out, cloneCheckRun(run))
		}
	}
	return out
}

func checkRunJSON(run CheckRun) checkRunBody {
	return checkRunBody{
		ID:          run.ID,
		Name:        run.Name,
		Status:      run.Status,
		Conclusion:  actionsNullableString(run.Conclusion),
		App:         checkRunIDBody{ID: run.AppID},
		CheckSuite:  checkRunIDBody{ID: run.CheckSuiteID},
		HeadSHA:     run.HeadSHA,
		StartedAt:   actionsNullableTime(run.StartedAt),
		CompletedAt: actionsNullableTime(run.CompletedAt),
		DetailsURL:  run.DetailsURL,
		Output:      run.Output,
	}
}

func (s *Server) readCombinedStatus(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "page", "per_page"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	statuses := r.statusesForRef(req.PathValue("ref"))
	items := make([]any, len(statuses))
	for i, status := range statuses {
		items[i] = commitStatusJSON(status)
	}
	state := combinedStatusState(statuses)
	ref := req.PathValue("ref")
	return reply{
		List: items,
		Wrap: func(page []any, total int) any {
			return commitStatusEnvelope{State: state, SHA: ref, TotalCount: total, Statuses: page}
		},
	}
}

func (s *Server) readCommitStatusList(r *repository, req *http.Request) reply {
	q, reason := actionsParseQuery(req)
	if reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	if reason = actionsUnsupportedQuery(q, "page", "per_page"); reason != "" {
		return s.actionsBadRequest(req, reason)
	}
	statuses := r.statusesForRef(req.PathValue("ref"))
	items := make([]any, len(statuses))
	for i, status := range statuses {
		items[i] = commitStatusJSON(status)
	}
	return reply{List: items}
}

func commitStatusJSON(status Status) commitStatusBody {
	return commitStatusBody{
		ID:          status.ID,
		Context:     status.Context,
		State:       status.State,
		Description: status.Description,
		TargetURL:   status.TargetURL,
		CreatedAt:   status.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func combinedStatusState(statuses []Status) string {
	if len(statuses) == 0 {
		return "pending"
	}
	pending := false
	for _, status := range statuses {
		switch status.State {
		case "failure", "error":
			return "failure"
		case "success":
		default:
			pending = true
		}
	}
	if pending {
		return "pending"
	}
	return "success"
}

// rewriteCommitRefPath sets URL.RawPath for commit refs containing slashes so
// ServeMux matches the single-segment {ref} route wildcard while URL.Path
// remains the decoded original request path.
func rewriteCommitRefPath(req *http.Request) {
	if req.URL.RawPath != "" {
		return
	}
	segments := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")
	var prefixLen int
	switch {
	case len(segments) >= 6 && segments[0] == "repos" && segments[3] == "commits":
		prefixLen = 4
	case len(segments) >= 5 && segments[0] == "repositories" && segments[2] == "commits":
		prefixLen = 3
	default:
		return
	}
	suffix := segments[len(segments)-1]
	if suffix != "check-runs" && suffix != "status" && suffix != "statuses" {
		return
	}
	refParts := segments[prefixLen : len(segments)-1]
	if len(refParts) <= 1 {
		return
	}
	ref := strings.Join(refParts, "/")
	req.URL.RawPath = "/" + strings.Join(segments[:prefixLen], "/") + "/" + url.PathEscape(ref) + "/" + suffix
}
