package fakegithub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type actionsRunList struct {
	TotalCount   int             `json:"total_count"`
	WorkflowRuns []actionsRunRow `json:"workflow_runs"`
}

type actionsRunRow struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	HeadBranch   string     `json:"head_branch"`
	HeadSHA      string     `json:"head_sha"`
	Event        string     `json:"event"`
	Status       string     `json:"status"`
	Conclusion   *string    `json:"conclusion"`
	RunAttempt   int        `json:"run_attempt"`
	CreatedAt    time.Time  `json:"created_at"`
	RunStartedAt *time.Time `json:"run_started_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	HTMLURL      string     `json:"html_url"`
}

type actionsJobList struct {
	TotalCount int             `json:"total_count"`
	Jobs       []actionsJobRow `json:"jobs"`
}

type actionsJobRow struct {
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

func decodeActionsRuns(t *testing.T, body []byte) actionsRunList {
	t.Helper()
	var payload actionsRunList
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode workflow runs response: %v (body %s)", err, body)
	}
	return payload
}

func fetchActionsRuns(t *testing.T, rawURL string) (actionsRunList, []byte) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d, want 200 (body %s)", rawURL, resp.StatusCode, body)
	}
	return decodeActionsRuns(t, body), body
}

func decodeActionsJobs(t *testing.T, body []byte) actionsJobList {
	t.Helper()
	var payload actionsJobList
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode jobs response: %v (body %s)", err, body)
	}
	return payload
}

func fetchActionsJobs(t *testing.T, rawURL string) (actionsJobList, []byte) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d, want 200 (body %s)", rawURL, resp.StatusCode, body)
	}
	return decodeActionsJobs(t, body), body
}

// TestActionsRunsSameCreatedAtOrderedByIDDescending checks that runs created at
// the same time are ordered by run ID, larger first.
func TestActionsRunsSameCreatedAtOrderedByIDDescending(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 9, 13, 14, 15, 16, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	created := clk.Now().Add(-time.Minute)
	s.SetRun("acme/repo", WorkflowRun{ID: 8, Name: "CI", Status: "completed", CreatedAt: created, UpdatedAt: created})
	s.SetRun("acme/repo", WorkflowRun{ID: 3, Name: "CI", Status: "completed", CreatedAt: created, UpdatedAt: created})

	payload, _ := fetchActionsRuns(t, s.URL()+"/repos/acme/repo/actions/runs")
	if payload.TotalCount != 2 {
		t.Errorf("total_count = %d, want 2", payload.TotalCount)
	}
	if got := actionsRunIDs(payload); !slices.Equal(got, []int64{8, 3}) {
		t.Errorf("same-time run order = %v, want [8 3]", got)
	}
}

// TestActionsRunsFilterByStatus checks that the status query selects only
// runs with that status.
func TestActionsRunsFilterByStatus(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	base := time.Date(2026, 9, 13, 14, 15, 16, 0, time.UTC)
	s.SetRun("acme/repo", WorkflowRun{ID: 1, Name: "CI", Status: "queued", CreatedAt: base, UpdatedAt: base})
	s.SetRun("acme/repo", WorkflowRun{ID: 2, Name: "CI", Status: "in_progress", CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute)})
	s.SetRun("acme/repo", WorkflowRun{ID: 3, Name: "CI", Status: "completed", CreatedAt: base.Add(2 * time.Minute), UpdatedAt: base.Add(2 * time.Minute)})

	payload, _ := fetchActionsRuns(t, s.URL()+"/repos/acme/repo/actions/runs?status=queued")
	if payload.TotalCount != 1 || !slices.Equal(actionsRunIDs(payload), []int64{1}) {
		t.Errorf("queued runs = total %d ids %v, want total 1 ids [1]", payload.TotalCount, actionsRunIDs(payload))
	}
}

// TestActionsTimesTruncatedToSeconds checks that run and job timestamps drop
// sub-second precision, unset start times use the run creation time and
// nullable fields stay null.
func TestActionsTimesTruncatedToSeconds(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 9, 12, 13, 14, 15, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	base := clk.Now().Add(-time.Hour)
	created := base.Add(123456789 * time.Nanosecond)
	started := base.Add(time.Second + 987654321*time.Nanosecond)
	updated := base.Add(2*time.Second + 111111111*time.Nanosecond)
	s.SetRun("acme/repo", WorkflowRun{
		ID: 1, Name: "CI", Status: "completed", Conclusion: "success",
		CreatedAt: created, StartedAt: started, UpdatedAt: updated,
		Jobs: []Job{
			{Name: "build", Status: "completed", Conclusion: "success", StartedAt: started, CompletedAt: updated},
			{Name: "deploy", Status: "waiting"},
		},
	})

	payload, raw := fetchActionsRuns(t, s.URL()+"/repos/acme/repo/actions/runs")
	if payload.TotalCount != 1 || len(payload.WorkflowRuns) != 1 {
		t.Fatalf("runs = total %d len %d, want 1", payload.TotalCount, len(payload.WorkflowRuns))
	}
	run := payload.WorkflowRuns[0]
	wantCreated := base.Truncate(time.Second)
	wantStarted := base.Add(time.Second).Truncate(time.Second)
	wantUpdated := base.Add(2 * time.Second).Truncate(time.Second)
	if !run.CreatedAt.Equal(wantCreated) || run.CreatedAt.Nanosecond() != 0 {
		t.Errorf("created_at = %v, want %v", run.CreatedAt, wantCreated)
	}
	if run.RunStartedAt == nil || !run.RunStartedAt.Equal(wantStarted) || run.RunStartedAt.Nanosecond() != 0 {
		t.Errorf("run_started_at = %v, want %v", run.RunStartedAt, wantStarted)
	}
	if !run.UpdatedAt.Equal(wantUpdated) || run.UpdatedAt.Nanosecond() != 0 {
		t.Errorf("updated_at = %v, want %v", run.UpdatedAt, wantUpdated)
	}

	var rawRuns struct {
		WorkflowRuns []map[string]any `json:"workflow_runs"`
	}
	if err := json.Unmarshal(raw, &rawRuns); err != nil {
		t.Fatalf("decode raw runs: %v (body %s)", err, raw)
	}
	rawRun := rawRuns.WorkflowRuns[0]
	if got, want := rawRun["created_at"], wantCreated.Format(time.RFC3339); got != want {
		t.Errorf("raw created_at = %v, want %q", got, want)
	}
	if got, want := rawRun["run_started_at"], wantStarted.Format(time.RFC3339); got != want {
		t.Errorf("raw run_started_at = %v, want %q", got, want)
	}
	if got, want := rawRun["updated_at"], wantUpdated.Format(time.RFC3339); got != want {
		t.Errorf("raw updated_at = %v, want %q", got, want)
	}

	jobsPayload, jobsRaw := fetchActionsJobs(t, s.URL()+"/repos/acme/repo/actions/runs/1/jobs")
	if jobsPayload.TotalCount != 2 || len(jobsPayload.Jobs) != 2 {
		t.Fatalf("jobs = total %d len %d, want 2", jobsPayload.TotalCount, len(jobsPayload.Jobs))
	}
	job := jobsPayload.Jobs[0]
	if job.StartedAt == nil || !job.StartedAt.Equal(wantStarted) || job.StartedAt.Nanosecond() != 0 {
		t.Errorf("job started_at = %v, want %v", job.StartedAt, wantStarted)
	}
	if job.CompletedAt == nil || !job.CompletedAt.Equal(wantUpdated) || job.CompletedAt.Nanosecond() != 0 {
		t.Errorf("job completed_at = %v, want %v", job.CompletedAt, wantUpdated)
	}

	var rawJobs struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(jobsRaw, &rawJobs); err != nil {
		t.Fatalf("decode raw jobs: %v (body %s)", err, jobsRaw)
	}
	if got, want := rawJobs.Jobs[0]["started_at"], wantStarted.Format(time.RFC3339); got != want {
		t.Errorf("raw job started_at = %v, want %q", got, want)
	}
	if got, want := rawJobs.Jobs[0]["completed_at"], wantUpdated.Format(time.RFC3339); got != want {
		t.Errorf("raw job completed_at = %v, want %q", got, want)
	}
	waiting := rawJobs.Jobs[1]
	if got, want := waiting["started_at"], wantCreated.Format(time.RFC3339); got != want {
		t.Errorf("waiting job started_at = %v, want %q", got, want)
	}
	if waiting["completed_at"] != nil {
		t.Errorf("waiting job completed_at = %v, want null", waiting["completed_at"])
	}
}

// TestActionsEncodeErrorReportedAtCleanup checks that a response encoding
// failure answers 500 and fails the test at cleanup rather than during the request.
func TestActionsEncodeErrorReportedAtCleanup(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	defer tb.runCleanups()
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/bad-response", func(r *repository, req *http.Request) reply {
		return reply{Body: make(chan int)}
	})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/test/bad-response", nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("bad response status = %d, want 500 (body %s)", resp.StatusCode, body)
	}
	if tb.hasFailed() {
		t.Fatalf("encode error failed the test before cleanup: %v", tb.messagesCopy())
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not fail the test for encode error")
	}
	if joined := strings.Join(tb.messagesCopy(), "\n"); !strings.Contains(joined, "encode response") {
		t.Errorf("cleanup message %q does not mention encode response", joined)
	}
}

func actionsRunIDs(payload actionsRunList) []int64 {
	ids := make([]int64, len(payload.WorkflowRuns))
	for i, run := range payload.WorkflowRuns {
		ids[i] = run.ID
	}
	return ids
}

func findActionsRun(t *testing.T, payload actionsRunList, id int64) actionsRunRow {
	t.Helper()
	for _, run := range payload.WorkflowRuns {
		if run.ID == id {
			return run
		}
	}
	t.Fatalf("run %d not found in %+v", id, payload.WorkflowRuns)
	return actionsRunRow{}
}

func checkActionsKeys(t *testing.T, label string, got map[string]any, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s fields = %v, want exactly %v", label, got, want)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("%s missing field %q", label, key)
		}
	}
}

// TestActionsRunsFilterAndOrder checks run fields, branch and event filtering, default branch resolution and order.
func TestActionsRunsFilterAndOrder(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("Acme/Repo", Repo{ID: 42, DefaultBranch: "develop"})

	base := clk.Now().Add(-time.Hour)
	s.SetRun("Acme/Repo", WorkflowRun{
		ID:         1,
		Name:       "CI",
		HeadSHA:    "sha1",
		Status:     "completed",
		Conclusion: "success",
		CreatedAt:  base.Add(time.Minute),
		StartedAt:  base.Add(2 * time.Minute),
		UpdatedAt:  base.Add(3 * time.Minute),
		URL:        "https://github.com/Acme/Repo/actions/runs/1",
	})
	s.SetRun("Acme/Repo", WorkflowRun{
		ID:        4,
		Name:      "PR CI",
		Event:     "pull_request",
		Status:    "waiting",
		CreatedAt: base.Add(4 * time.Minute),
		UpdatedAt: base.Add(5 * time.Minute),
		URL:       "https://github.com/Acme/Repo/actions/runs/4",
	})
	s.SetRun("Acme/Repo", WorkflowRun{
		ID:         3,
		Name:       "CI",
		Branch:     "develop",
		Status:     "completed",
		Conclusion: "failure",
		CreatedAt:  base.Add(3 * time.Minute),
		UpdatedAt:  base.Add(4 * time.Minute),
		URL:        "https://github.com/Acme/Repo/actions/runs/3",
	})
	s.SetRun("Acme/Repo", WorkflowRun{
		ID:        2,
		Name:      "PR CI",
		Branch:    "feature",
		Event:     "pull_request",
		Status:    "in_progress",
		Attempt:   2,
		CreatedAt: base.Add(2 * time.Minute),
		StartedAt: base.Add(2*time.Minute + 30*time.Second),
		UpdatedAt: base.Add(3 * time.Minute),
		URL:       "https://github.com/Acme/Repo/actions/runs/2",
	})

	runsURL := s.URL() + "/repos/acme/repo/actions/runs"
	resp, body := request(t, nil, http.MethodGet, runsURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET runs status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	payload := decodeActionsRuns(t, body)
	if payload.TotalCount != 4 {
		t.Errorf("total_count = %d, want 4", payload.TotalCount)
	}
	if got := actionsRunIDs(payload); !slices.Equal(got, []int64{4, 3, 2, 1}) {
		t.Errorf("run order = %v, want [4 3 2 1]", got)
	}

	var raw struct {
		TotalCount   int              `json:"total_count"`
		WorkflowRuns []map[string]any `json:"workflow_runs"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode raw runs: %v (body %s)", err, body)
	}
	checkActionsKeys(t, "workflow run", raw.WorkflowRuns[0], []string{
		"id", "name", "head_branch", "head_sha", "event", "status",
		"conclusion", "check_suite_id", "run_attempt", "created_at", "run_started_at",
		"updated_at", "html_url", "pull_requests",
	})
	if got, want := raw.WorkflowRuns[0]["run_started_at"], base.Add(4*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("unstarted run run_started_at = %v, want %q", got, want)
	}
	if raw.WorkflowRuns[0]["conclusion"] != nil {
		t.Errorf("unfinished run conclusion = %v, want null", raw.WorkflowRuns[0]["conclusion"])
	}

	run4 := findActionsRun(t, payload, 4)
	if run4.HeadBranch != "develop" || run4.Event != "pull_request" || run4.Status != "waiting" {
		t.Errorf("run 4 = %+v", run4)
	}
	if run4.RunAttempt != 1 || run4.Conclusion != nil ||
		run4.RunStartedAt == nil || !run4.RunStartedAt.Equal(base.Add(4*time.Minute)) {
		t.Errorf("run 4 defaults/nullable fields = %+v", run4)
	}
	if !run4.CreatedAt.Equal(base.Add(4*time.Minute)) || !run4.UpdatedAt.Equal(base.Add(5*time.Minute)) {
		t.Errorf("run 4 times = %v, %v", run4.CreatedAt, run4.UpdatedAt)
	}
	if run4.HTMLURL != "https://github.com/Acme/Repo/actions/runs/4" {
		t.Errorf("run 4 html_url = %q", run4.HTMLURL)
	}

	run1 := findActionsRun(t, payload, 1)
	if run1.Name != "CI" || run1.HeadBranch != "develop" || run1.HeadSHA != "sha1" ||
		run1.Event != "push" || run1.Status != "completed" {
		t.Errorf("run 1 fields = %+v", run1)
	}
	if run1.Conclusion == nil || *run1.Conclusion != "success" {
		t.Errorf("run 1 conclusion = %v, want success", run1.Conclusion)
	}
	if run1.RunAttempt != 1 {
		t.Errorf("run 1 run_attempt = %d, want 1", run1.RunAttempt)
	}
	if !run1.CreatedAt.Equal(base.Add(time.Minute)) ||
		run1.RunStartedAt == nil || !run1.RunStartedAt.Equal(base.Add(2*time.Minute)) ||
		!run1.UpdatedAt.Equal(base.Add(3*time.Minute)) {
		t.Errorf("run 1 times = %v, %v, %v", run1.CreatedAt, run1.RunStartedAt, run1.UpdatedAt)
	}
	if run1.HTMLURL != "https://github.com/Acme/Repo/actions/runs/1" {
		t.Errorf("run 1 html_url = %q", run1.HTMLURL)
	}

	run2 := findActionsRun(t, payload, 2)
	if run2.HeadBranch != "feature" || run2.Event != "pull_request" || run2.Status != "in_progress" ||
		run2.RunAttempt != 2 || run2.Conclusion != nil {
		t.Errorf("run 2 = %+v", run2)
	}
	if run2.RunStartedAt == nil || !run2.RunStartedAt.Equal(base.Add(2*time.Minute+30*time.Second)) {
		t.Errorf("run 2 run_started_at = %v", run2.RunStartedAt)
	}

	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("runs response has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, runsURL, map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional runs response status = %d body %q, want 304 empty", resp304.StatusCode, body304)
	}

	cases := []struct {
		name    string
		query   string
		wantIDs []int64
	}{
		{"default branch", "?branch=develop", []int64{4, 3, 1}},
		{"default branch and push", "?branch=develop&event=push", []int64{3, 1}},
		{"explicit branch", "?branch=feature", []int64{2}},
		{"other branch", "?branch=release", nil},
		{"event pull request", "?event=pull_request", []int64{4, 2}},
		{"event push", "?event=push", []int64{3, 1}},
	}
	for _, tc := range cases {
		got, caseBody := fetchActionsRuns(t, runsURL+tc.query)
		if got.TotalCount != len(tc.wantIDs) {
			t.Errorf("%s: total_count = %d, want %d", tc.name, got.TotalCount, len(tc.wantIDs))
		}
		if ids := actionsRunIDs(got); !slices.Equal(ids, tc.wantIDs) {
			t.Errorf("%s: run order = %v, want %v", tc.name, ids, tc.wantIDs)
		}
		if tc.wantIDs == nil && !strings.Contains(string(caseBody), `"workflow_runs":[]`) {
			t.Errorf("%s: body %s, want empty workflow_runs array", tc.name, caseBody)
		}
	}

	byID, _ := fetchActionsRuns(t, s.URL()+"/repositories/42/actions/runs?branch=develop")
	if ids := actionsRunIDs(byID); !slices.Equal(ids, []int64{4, 3, 1}) {
		t.Errorf("by-id run order = %v, want [4 3 1]", ids)
	}
}

// TestActionsRunsPagination checks total_count, ordering, paging and Link headers for filtered runs.
func TestActionsRunsPagination(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 55})

	base := clk.Now().Add(-2 * time.Hour)
	for _, item := range []struct {
		id int64
		at time.Time
	}{
		{1, base},
		{2, base.Add(time.Minute)},
		{7, base.Add(2 * time.Minute)},
		{9, base.Add(3 * time.Minute)},
		{5, base.Add(4 * time.Minute)},
	} {
		s.SetRun("acme/repo", WorkflowRun{
			ID: item.id, Name: "CI", Status: "completed", Conclusion: "success",
			CreatedAt: item.at, UpdatedAt: item.at,
		})
	}
	s.SetRun("acme/repo", WorkflowRun{
		ID: 100, Branch: "other", CreatedAt: base.Add(10 * time.Minute), UpdatedAt: base.Add(10 * time.Minute),
	})
	s.SetRun("acme/repo", WorkflowRun{
		ID: 101, Event: "pull_request", CreatedAt: base.Add(11 * time.Minute), UpdatedAt: base.Add(11 * time.Minute),
	})

	basePath := s.URL() + "/repos/acme/repo/actions/runs"
	query := "branch=main&event=push&per_page=2"

	resp, body := request(t, nil, http.MethodGet, basePath+"?"+query, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 1 status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page1 := decodeActionsRuns(t, body)
	if page1.TotalCount != 5 || !slices.Equal(actionsRunIDs(page1), []int64{5, 9}) {
		t.Errorf("page 1 = total %d ids %v, want total 5 ids [5 9]", page1.TotalCount, actionsRunIDs(page1))
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	if len(links) != 3 {
		t.Errorf("page 1 Link relations = %v, want first, next, last", links)
	}
	if _, ok := links["prev"]; ok {
		t.Error("page 1 has prev")
	}
	checkLink(t, links["first"], basePath, map[string]string{
		"page": "1", "per_page": "2", "branch": "main", "event": "push",
	})
	checkLink(t, links["next"], basePath, map[string]string{
		"page": "2", "per_page": "2", "branch": "main", "event": "push",
	})
	checkLink(t, links["last"], basePath, map[string]string{
		"page": "3", "per_page": "2", "branch": "main", "event": "push",
	})

	resp, body = request(t, nil, http.MethodGet, basePath+"?"+query+"&page=2", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 2 status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page2 := decodeActionsRuns(t, body)
	if page2.TotalCount != 5 || !slices.Equal(actionsRunIDs(page2), []int64{7, 2}) {
		t.Errorf("page 2 = total %d ids %v, want total 5 ids [7 2]", page2.TotalCount, actionsRunIDs(page2))
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if len(links) != 4 {
		t.Errorf("page 2 Link relations = %v, want first, prev, next, last", links)
	}
	checkLink(t, links["prev"], basePath, map[string]string{"page": "1"})
	checkLink(t, links["next"], basePath, map[string]string{"page": "3"})

	resp, body = request(t, nil, http.MethodGet, basePath+"?"+query+"&page=3", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 3 status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page3 := decodeActionsRuns(t, body)
	if page3.TotalCount != 5 || !slices.Equal(actionsRunIDs(page3), []int64{1}) {
		t.Errorf("page 3 = total %d ids %v, want total 5 ids [1]", page3.TotalCount, actionsRunIDs(page3))
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if len(links) != 3 {
		t.Errorf("page 3 Link relations = %v, want first, prev, last", links)
	}
	if _, ok := links["next"]; ok {
		t.Error("page 3 has next")
	}
	checkLink(t, links["prev"], basePath, map[string]string{"page": "2"})
	checkLink(t, links["last"], basePath, map[string]string{"page": "3"})

	resp, body = request(t, nil, http.MethodGet, basePath+"?"+query+"&page=4", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 4 status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page4 := decodeActionsRuns(t, body)
	if page4.TotalCount != 5 || len(page4.WorkflowRuns) != 0 {
		t.Errorf("page 4 = total %d runs %v, want total 5 empty", page4.TotalCount, page4.WorkflowRuns)
	}
	if !strings.Contains(string(body), `"workflow_runs":[]`) {
		t.Errorf("page 4 body = %s, want empty workflow_runs array", body)
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if _, ok := links["next"]; ok {
		t.Error("page 4 has next")
	}
}

// TestActionsRunJobsAndRerun checks job fields, pagination, filter=latest and jobs after a rerun.
func TestActionsRunJobsAndRerun(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 11, 12, 13, 14, 15, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 7})

	t0 := clk.Now()
	started1 := t0.Add(time.Minute)
	completed1 := t0.Add(2 * time.Minute)
	runURL := "https://github.com/acme/repo/actions/runs/10"
	s.SetRun("acme/repo", WorkflowRun{
		ID:         10,
		Name:       "CI",
		HeadSHA:    "sha1",
		Status:     "completed",
		Conclusion: "failure",
		Attempt:    1,
		CreatedAt:  t0,
		StartedAt:  t0,
		UpdatedAt:  completed1,
		URL:        runURL,
		Jobs: []Job{
			{Name: "build", Status: "completed", Conclusion: "failure", StartedAt: started1, CompletedAt: completed1},
			{Name: "test", Status: "completed", Conclusion: "skipped", StartedAt: started1, CompletedAt: completed1},
		},
	})

	runsBefore, _ := fetchActionsRuns(t, s.URL()+"/repos/acme/repo/actions/runs")
	if run := findActionsRun(t, runsBefore, 10); run.RunAttempt != 1 {
		t.Errorf("run_attempt before rerun = %d, want 1", run.RunAttempt)
	}

	jobsURL := s.URL() + "/repos/acme/repo/actions/runs/10/jobs"
	resp, body := request(t, nil, http.MethodGet, jobsURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("jobs status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	payload := decodeActionsJobs(t, body)
	if payload.TotalCount != 2 || len(payload.Jobs) != 2 {
		t.Fatalf("jobs = total %d len %d, want total 2 len 2", payload.TotalCount, len(payload.Jobs))
	}
	if payload.Jobs[0].Name != "build" || payload.Jobs[1].Name != "test" {
		t.Errorf("job names = %q, %q; want build, test", payload.Jobs[0].Name, payload.Jobs[1].Name)
	}
	first := payload.Jobs[0]
	if first.Status != "completed" || first.Conclusion == nil || *first.Conclusion != "failure" {
		t.Errorf("first job = %+v", first)
	}
	if first.StartedAt == nil || !first.StartedAt.Equal(started1) ||
		first.CompletedAt == nil || !first.CompletedAt.Equal(completed1) {
		t.Errorf("first job times = %v, %v; want %v, %v", first.StartedAt, first.CompletedAt, started1, completed1)
	}

	var rawJobs struct {
		TotalCount int              `json:"total_count"`
		Jobs       []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(body, &rawJobs); err != nil {
		t.Fatalf("decode raw jobs: %v (body %s)", err, body)
	}
	checkActionsKeys(t, "job", rawJobs.Jobs[0], []string{
		"id", "run_id", "name", "status", "conclusion", "labels", "steps",
		"html_url", "started_at", "completed_at",
	})

	latest, latestBody := fetchActionsJobs(t, jobsURL+"?filter=latest")
	if !bytes.Equal(latestBody, body) {
		t.Errorf("filter=latest body differs:\n%s\nvs\n%s", latestBody, body)
	}
	if latest.TotalCount != 2 || len(latest.Jobs) != 2 {
		t.Errorf("filter=latest jobs = total %d len %d, want 2", latest.TotalCount, len(latest.Jobs))
	}

	respPage, bodyPage := request(t, nil, http.MethodGet, jobsURL+"?filter=latest&per_page=1&page=2", nil)
	if respPage.StatusCode != http.StatusOK {
		t.Fatalf("jobs page 2 status = %d, want 200 (body %s)", respPage.StatusCode, bodyPage)
	}
	paged := decodeActionsJobs(t, bodyPage)
	if paged.TotalCount != 2 || len(paged.Jobs) != 1 || paged.Jobs[0].Name != "test" {
		t.Errorf("jobs page 2 = total %d jobs %+v, want total 2 test", paged.TotalCount, paged.Jobs)
	}
	links := parseLinks(t, respPage.Header.Get("Link"))
	if len(links) != 3 {
		t.Errorf("jobs page 2 Link relations = %v, want first, prev, last", links)
	}
	if _, ok := links["next"]; ok {
		t.Error("jobs page 2 has next")
	}
	checkLink(t, links["prev"], jobsURL, map[string]string{
		"page": "1", "per_page": "1", "filter": "latest",
	})

	t1 := clk.Advance(time.Hour)
	s.SetRun("acme/repo", WorkflowRun{
		ID:        10,
		Name:      "CI",
		HeadSHA:   "sha1",
		Status:    "waiting",
		Attempt:   2,
		StartedAt: t1,
		URL:       runURL,
		Jobs: []Job{
			{Name: "build", Status: "completed", Conclusion: "success", StartedAt: t1.Add(time.Minute), CompletedAt: t1.Add(2 * time.Minute)},
			{Name: "deploy", Status: "waiting"},
		},
	})

	runsAfter, _ := fetchActionsRuns(t, s.URL()+"/repos/acme/repo/actions/runs?branch=main")
	if runsAfter.TotalCount != 1 {
		t.Fatalf("runs after rerun total_count = %d, want 1", runsAfter.TotalCount)
	}
	rerun := findActionsRun(t, runsAfter, 10)
	if rerun.RunAttempt != 2 || rerun.Status != "waiting" || rerun.Conclusion != nil {
		t.Errorf("run after rerun = %+v", rerun)
	}
	if !rerun.CreatedAt.Equal(t0) || !rerun.UpdatedAt.Equal(t1) {
		t.Errorf("run after rerun times = %v, %v; want %v, %v", rerun.CreatedAt, rerun.UpdatedAt, t0, t1)
	}
	if rerun.RunStartedAt == nil || !rerun.RunStartedAt.Equal(t1) {
		t.Errorf("run after rerun run_started_at = %v, want %v", rerun.RunStartedAt, t1)
	}

	rerunJobs, _ := fetchActionsJobs(t, jobsURL)
	if rerunJobs.TotalCount != 2 || len(rerunJobs.Jobs) != 2 {
		t.Fatalf("rerun jobs = total %d len %d, want 2", rerunJobs.TotalCount, len(rerunJobs.Jobs))
	}
	if rerunJobs.Jobs[0].Name != "build" || rerunJobs.Jobs[1].Name != "deploy" {
		t.Errorf("rerun job names = %q, %q; want build, deploy", rerunJobs.Jobs[0].Name, rerunJobs.Jobs[1].Name)
	}
	if rerunJobs.Jobs[0].Conclusion == nil || *rerunJobs.Jobs[0].Conclusion != "success" {
		t.Errorf("rerun build job = %+v", rerunJobs.Jobs[0])
	}
	deploy := rerunJobs.Jobs[1]
	if deploy.Status != "waiting" || deploy.Conclusion != nil ||
		deploy.StartedAt == nil || !deploy.StartedAt.Equal(t0) || deploy.CompletedAt != nil {
		t.Errorf("waiting deploy job = %+v", deploy)
	}
}

// TestActionsRunsCreatedFilter checks inclusive created range filtering,
// same-second ordering and combined filters.
func TestActionsRunsCreatedFilter(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 42})

	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	runs := []WorkflowRun{
		{ID: 1, Name: "CI", HeadSHA: "sha-old", Status: "completed", CreatedAt: base.Add(-time.Second), UpdatedAt: base.Add(-time.Second)},
		{ID: 2, Name: "CI", HeadSHA: "sha-a", Status: "completed", CreatedAt: base, UpdatedAt: base},
		{ID: 3, Name: "CI", HeadSHA: "sha-b", Status: "completed", CreatedAt: base, UpdatedAt: base},
		{ID: 4, Name: "CI", Branch: "feature", Event: "pull_request", HeadSHA: "sha-a", Status: "completed", CreatedAt: base.Add(30 * time.Minute), UpdatedAt: base.Add(30 * time.Minute)},
		{ID: 5, Name: "CI", HeadSHA: "sha-a", Status: "in_progress", CreatedAt: base.Add(time.Hour), UpdatedAt: base.Add(time.Hour)},
		{ID: 6, Name: "CI", HeadSHA: "sha-b", Status: "queued", CreatedAt: base.Add(time.Hour + time.Second), UpdatedAt: base.Add(time.Hour + time.Second)},
	}
	for _, run := range runs {
		s.SetRun("acme/repo", run)
	}

	basePath := s.URL() + "/repos/acme/repo/actions/runs"
	created := "created=2026-06-01T10:00:00Z..2026-06-01T11:00:00Z"
	cases := []struct {
		name    string
		query   string
		wantIDs []int64
	}{
		{"inclusive window", "?" + created, []int64{5, 4, 3, 2}},
		{"same second bounds", "?created=2026-06-01T10:00:00Z..2026-06-01T10:00:00Z", []int64{3, 2}},
		{"window before runs", "?created=2026-06-01T08:00:00Z..2026-06-01T09:00:00Z", nil},
		{"window after runs", "?created=2026-06-01T12:00:00Z..2026-06-01T13:00:00Z", nil},
		{"branch", "?" + created + "&branch=main", []int64{5, 3, 2}},
		{"event", "?" + created + "&event=push", []int64{5, 3, 2}},
		{"head_sha", "?" + created + "&head_sha=sha-a", []int64{5, 4, 2}},
		{"status", "?" + created + "&status=in_progress", []int64{5}},
		{"combined", "?" + created + "&branch=main&event=push&head_sha=sha-a&status=completed", []int64{2}},
		{"combined without status", "?" + created + "&branch=main&event=push&head_sha=sha-a", []int64{5, 2}},
	}
	for _, tc := range cases {
		payload, body := fetchActionsRuns(t, basePath+tc.query)
		if payload.TotalCount != len(tc.wantIDs) {
			t.Errorf("%s: total_count = %d, want %d", tc.name, payload.TotalCount, len(tc.wantIDs))
		}
		if ids := actionsRunIDs(payload); !slices.Equal(ids, tc.wantIDs) {
			t.Errorf("%s: run order = %v, want %v", tc.name, ids, tc.wantIDs)
		}
		if tc.wantIDs == nil && !strings.Contains(string(body), `"workflow_runs":[]`) {
			t.Errorf("%s: body %s, want empty workflow_runs array", tc.name, body)
		}
	}

	byID, _ := fetchActionsRuns(t, s.URL()+"/repositories/42/actions/runs?"+created)
	if ids := actionsRunIDs(byID); !slices.Equal(ids, []int64{5, 4, 3, 2}) {
		t.Errorf("by-id created filter = %v, want [5 4 3 2]", ids)
	}
}

// TestActionsRunsConditionalCap checks that filtered listings report all
// matches while returning at most 1000 runs, and unfiltered listings still
// return every run.
func TestActionsRunsConditionalCap(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 66})

	base := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	for i := 1; i <= 1005; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		s.SetRun("acme/repo", WorkflowRun{
			ID: int64(i), Name: "CI", Status: "completed", Conclusion: "success",
			CreatedAt: at, UpdatedAt: at,
		})
	}
	for i, id := range []int64{2001, 2002, 2003} {
		at := base.Add(-time.Hour + time.Duration(i)*time.Second)
		s.SetRun("acme/repo", WorkflowRun{
			ID: id, Name: "other", Branch: "feature", Status: "completed",
			CreatedAt: at, UpdatedAt: at,
		})
	}

	basePath := s.URL() + "/repos/acme/repo/actions/runs"
	filtered := basePath + "?branch=main&per_page=100"
	resp, body := request(t, nil, http.MethodGet, filtered+"&page=1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("filtered page 1 status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page1 := decodeActionsRuns(t, body)
	if page1.TotalCount != 1005 || len(page1.WorkflowRuns) != 100 ||
		len(page1.WorkflowRuns) > 0 && (page1.WorkflowRuns[0].ID != 1005 || page1.WorkflowRuns[99].ID != 906) {
		t.Errorf("filtered page 1 = total %d len %d, want total 1005 len 100 1005..906", page1.TotalCount, len(page1.WorkflowRuns))
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	checkLink(t, links["last"], basePath, map[string]string{"branch": "main", "per_page": "100", "page": "10"})
	checkLink(t, links["next"], basePath, map[string]string{"branch": "main", "per_page": "100", "page": "2"})

	resp, body = request(t, nil, http.MethodGet, filtered+"&page=10", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("filtered page 10 status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page10 := decodeActionsRuns(t, body)
	if page10.TotalCount != 1005 || len(page10.WorkflowRuns) != 100 || page10.WorkflowRuns[0].ID != 105 || page10.WorkflowRuns[99].ID != 6 {
		t.Errorf("filtered page 10 = total %d len %d, want total 1005 len 100 105..6",
			page10.TotalCount, len(page10.WorkflowRuns))
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if _, ok := links["next"]; ok {
		t.Error("filtered page 10 has next")
	}
	checkLink(t, links["last"], basePath, map[string]string{"page": "10"})
	checkLink(t, links["prev"], basePath, map[string]string{"page": "9"})

	resp, body = request(t, nil, http.MethodGet, filtered+"&page=11", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("filtered page 11 status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page11 := decodeActionsRuns(t, body)
	if page11.TotalCount != 1005 || len(page11.WorkflowRuns) != 0 {
		t.Errorf("filtered page 11 = total %d len %d, want total 1005 empty", page11.TotalCount, len(page11.WorkflowRuns))
	}
	if !strings.Contains(string(body), `"workflow_runs":[]`) {
		t.Errorf("filtered page 11 body = %s, want empty workflow_runs array", body)
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if _, ok := links["next"]; ok {
		t.Error("filtered page 11 has next")
	}
	checkLink(t, links["last"], basePath, map[string]string{"page": "10"})

	created := base.Add(time.Second).Format(time.RFC3339) + ".." + base.Add(1005*time.Second).Format(time.RFC3339)
	createdPath := basePath + "?created=" + created + "&per_page=100"
	createdPage11, _ := fetchActionsRuns(t, createdPath+"&page=11")
	if createdPage11.TotalCount != 1005 || len(createdPage11.WorkflowRuns) != 0 {
		t.Errorf("created page 11 = total %d len %d, want total 1005 empty", createdPage11.TotalCount, len(createdPage11.WorkflowRuns))
	}
	createdPage10, _ := fetchActionsRuns(t, createdPath+"&page=10")
	if createdPage10.TotalCount != 1005 || len(createdPage10.WorkflowRuns) != 100 {
		t.Errorf("created page 10 = total %d len %d, want total 1005 len 100", createdPage10.TotalCount, len(createdPage10.WorkflowRuns))
	}

	unfiltered, _ := fetchActionsRuns(t, basePath+"?per_page=100&page=11")
	if unfiltered.TotalCount != 1008 || len(unfiltered.WorkflowRuns) != 8 {
		t.Errorf("unfiltered page 11 = total %d len %d, want total 1008 len 8", unfiltered.TotalCount, len(unfiltered.WorkflowRuns))
	}
	if got := actionsRunIDs(unfiltered); !slices.Equal(got, []int64{5, 4, 3, 2, 1, 2003, 2002, 2001}) {
		t.Errorf("unfiltered page 11 ids = %v, want [5 4 3 2 1 2003 2002 2001]", got)
	}
	lastPage, _ := fetchActionsRuns(t, basePath+"?per_page=100&page=12")
	if lastPage.TotalCount != 1008 || len(lastPage.WorkflowRuns) != 0 {
		t.Errorf("unfiltered page 12 = total %d len %d, want total 1008 empty", lastPage.TotalCount, len(lastPage.WorkflowRuns))
	}
}

// TestActionsAttemptJobs checks per-attempt job reads, paging, ETag/304,
// the /repositories/{id} mirror and 404 responses.
func TestActionsAttemptJobs(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 11, 12, 13, 14, 15, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 42})

	t0 := clk.Now()
	s.SetRun("acme/repo", WorkflowRun{
		ID: 10, Name: "CI", Status: "completed", Conclusion: "failure", Attempt: 2,
		CreatedAt: t0, StartedAt: t0.Add(time.Minute), UpdatedAt: t0.Add(2 * time.Minute),
		Jobs: []Job{
			{ID: 201, Name: "build", Status: "completed", Conclusion: "failure"},
			{ID: 202, Name: "deploy", Status: "completed", Conclusion: "success"},
			{ID: 203, Name: "lint", Status: "completed", Conclusion: "success"},
		},
	})
	s.SetRunAttempt("acme/repo", 10, 1, WorkflowRun{
		Name: "CI", Status: "completed", Conclusion: "failure", Attempt: 1,
		CreatedAt: t0, StartedAt: t0, UpdatedAt: t0.Add(time.Minute),
	},
		Job{ID: 101, Name: "old-build", Status: "completed", Conclusion: "failure"},
		Job{ID: 102, Name: "old-test", Status: "completed", Conclusion: "failure"},
		Job{ID: 103, Name: "old-lint", Status: "completed", Conclusion: "success"},
	)

	attempt1URL := s.URL() + "/repos/acme/repo/actions/runs/10/attempts/1/jobs"
	resp, body := request(t, nil, http.MethodGet, attempt1URL+"?per_page=2&page=1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("attempt 1 jobs status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page1 := decodeActionsJobs(t, body)
	if page1.TotalCount != 3 || len(page1.Jobs) != 2 || page1.Jobs[0].Name != "old-build" || page1.Jobs[1].Name != "old-test" {
		t.Errorf("attempt 1 jobs page 1 = total %d jobs %+v", page1.TotalCount, page1.Jobs)
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	checkLink(t, links["next"], attempt1URL, map[string]string{"page": "2", "per_page": "2"})
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("attempt jobs response has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, attempt1URL+"?per_page=2&page=1", map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional attempt jobs status = %d body %q, want 304 empty", resp304.StatusCode, body304)
	}

	page2, _ := fetchActionsJobs(t, attempt1URL+"?per_page=2&page=2")
	if page2.TotalCount != 3 || len(page2.Jobs) != 1 || page2.Jobs[0].Name != "old-lint" {
		t.Errorf("attempt 1 jobs page 2 = total %d jobs %+v", page2.TotalCount, page2.Jobs)
	}
	byID, _ := fetchActionsJobs(t, s.URL()+"/repositories/42/actions/runs/10/attempts/1/jobs?per_page=2")
	if byID.TotalCount != 3 || len(byID.Jobs) != 2 || byID.Jobs[0].Name != "old-build" {
		t.Errorf("by-id attempt 1 jobs = total %d jobs %+v", byID.TotalCount, byID.Jobs)
	}

	currentAttempt, _ := fetchActionsJobs(t, s.URL()+"/repos/acme/repo/actions/runs/10/attempts/2/jobs")
	if currentAttempt.TotalCount != 3 || currentAttempt.Jobs[0].Name != "build" || currentAttempt.Jobs[1].Name != "deploy" || currentAttempt.Jobs[2].Name != "lint" {
		t.Errorf("attempt 2 jobs = total %d jobs %+v", currentAttempt.TotalCount, currentAttempt.Jobs)
	}
	latest, _ := fetchActionsJobs(t, s.URL()+"/repos/acme/repo/actions/runs/10/jobs")
	if latest.TotalCount != currentAttempt.TotalCount || latest.Jobs[0].Name != currentAttempt.Jobs[0].Name {
		t.Errorf("latest jobs = %+v, want current attempt jobs", latest)
	}

	for _, path := range []string{
		"/repos/acme/repo/actions/runs/999/attempts/1/jobs",
		"/repos/acme/repo/actions/runs/10/attempts/3/jobs",
		"/repos/acme/repo/actions/runs/10/attempts/0/jobs",
		"/repos/acme/repo/actions/runs/10/attempts/not-a-number/jobs",
		"/repos/acme/repo/actions/runs/not-a-number/attempts/1/jobs",
		"/repositories/42/actions/runs/10/attempts/3/jobs",
	} {
		resp, body := request(t, nil, http.MethodGet, s.URL()+path, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404 (body %s)", path, resp.StatusCode, body)
		}
		var got struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Message != "Not Found" {
			t.Errorf("%s body = %s, want GitHub Not Found message", path, body)
		}
	}
}

// TestActionsRunJobsNotFound checks 404 responses for missing and unparseable run IDs.
func TestActionsRunJobsNotFound(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 8})
	s.SetRun("acme/repo", WorkflowRun{ID: 11, Name: "CI"})

	for _, path := range []string{
		"/repos/acme/repo/actions/runs/999/jobs",
		"/repos/acme/repo/actions/runs/not-a-number/jobs",
		"/repositories/8/actions/runs/999/jobs",
	} {
		resp, body := request(t, nil, http.MethodGet, s.URL()+path, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404 (body %s)", path, resp.StatusCode, body)
		}
		var got struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Message != "Not Found" {
			t.Errorf("%s body = %s, want GitHub Not Found message", path, body)
		}
	}
}

// TestActionsUnsupportedQuery checks that unknown parameters and unsupported values fail the test and return an error.
func TestActionsUnsupportedQuery(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		path string
		want string
	}{
		{"unknown runs parameter", "/repos/acme/repo/actions/runs?state=open", "state"},
		{"empty branch", "/repos/acme/repo/actions/runs?branch=", "branch"},
		{"empty event", "/repos/acme/repo/actions/runs?event=", "event"},
		{"empty status", "/repos/acme/repo/actions/runs?status=", "status"},
		{"repeated branch", "/repos/acme/repo/actions/runs?branch=main&branch=develop", "branch"},
		{"empty created", "/repos/acme/repo/actions/runs?created=", "created"},
		{"created without range", "/repos/acme/repo/actions/runs?created=2026-06-01T10:00:00Z", "created"},
		{"created extra range", "/repos/acme/repo/actions/runs?created=2026-06-01T10:00:00Z..2026-06-01T11:00:00Z..2026-06-01T12:00:00Z", "created"},
		{"created missing from", "/repos/acme/repo/actions/runs?created=..2026-06-01T11:00:00Z", "created"},
		{"created missing to", "/repos/acme/repo/actions/runs?created=2026-06-01T10:00:00Z..", "created"},
		{"created malformed to", "/repos/acme/repo/actions/runs?created=2026-06-01T10:00:00Z..not-a-time", "created"},
		{"created non-utc", "/repos/acme/repo/actions/runs?created=2026-06-01T10:00:00%2B08:00..2026-06-01T11:00:00Z", "created"},
		{"created fractional", "/repos/acme/repo/actions/runs?created=2026-06-01T10:00:00.5Z..2026-06-01T11:00:00Z", "created"},
		{"repeated created", "/repos/acme/repo/actions/runs?created=2026-06-01T10:00:00Z..2026-06-01T11:00:00Z&created=2026-06-01T10:00:00Z..2026-06-01T11:00:00Z", "created"},
		{"unsupported jobs filter", "/repos/acme/repo/actions/runs/10/jobs?filter=all", "all"},
		{"empty jobs filter", "/repos/acme/repo/actions/runs/10/jobs?filter=", "filter"},
		{"unknown jobs parameter", "/repos/acme/repo/actions/runs/10/jobs?run_id=10", "run_id"},
		{"unknown attempt jobs parameter", "/repos/acme/repo/actions/runs/10/attempts/1/jobs?filter=latest", "filter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			s := New(tb, nil)
			defer tb.runCleanups()
			s.SetRepo("acme/repo", Repo{ID: 1})
			s.SetRun("acme/repo", WorkflowRun{ID: 10, Name: "CI"})

			resp, body := request(t, nil, http.MethodGet, s.URL()+tc.path, nil)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("GET %s status = %d, want 400 (body %s)", tc.path, resp.StatusCode, body)
			}
			var got struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
				t.Errorf("GET %s body = %s, want error message", tc.path, body)
			}
			if tb.hasFailed() {
				t.Errorf("GET %s failed the test before cleanup: %v", tc.path, tb.messagesCopy())
			}
			tb.runCleanups()
			if !tb.hasFailed() {
				t.Errorf("GET %s did not fail the test at cleanup", tc.path)
			}
			messages := tb.messagesCopy()
			if len(messages) != 1 {
				t.Errorf("GET %s recorded %d failure messages %v, want 1", tc.path, len(messages), messages)
			}
			joined := strings.Join(messages, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("failure message %q does not mention %q", joined, tc.want)
			}
		})
	}
}

// TestActionsFaultInjection checks that faults registered on the actions routes apply and expire.
func TestActionsFaultInjection(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 12, 13, 14, 15, 16, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 3})
	s.SetRun("acme/repo", WorkflowRun{ID: 21, Name: "CI"})

	runsURL := s.URL() + "/repos/acme/repo/actions/runs"
	s.Fail(Fault{Kind: "server-error", Path: "/repos/acme/repo/actions/runs", Times: 1})
	resp, body := request(t, nil, http.MethodGet, runsURL, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("faulted request status = %d, want 502 (body %s)", resp.StatusCode, body)
	}
	resp, body = request(t, nil, http.MethodGet, runsURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("request after fault status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	payload := decodeActionsRuns(t, body)
	if ids := actionsRunIDs(payload); !slices.Equal(ids, []int64{21}) {
		t.Errorf("runs after fault = %v, want [21]", ids)
	}
}
