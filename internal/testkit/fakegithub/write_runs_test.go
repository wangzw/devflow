package fakegithub

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type runsTestRun struct {
	ID           int64                     `json:"id"`
	Name         string                    `json:"name"`
	HeadBranch   *string                   `json:"head_branch"`
	HeadSHA      string                    `json:"head_sha"`
	Event        string                    `json:"event"`
	Status       string                    `json:"status"`
	Conclusion   *string                   `json:"conclusion"`
	CheckSuiteID int64                     `json:"check_suite_id"`
	RunAttempt   int                       `json:"run_attempt"`
	CreatedAt    *time.Time                `json:"created_at"`
	RunStartedAt *time.Time                `json:"run_started_at"`
	UpdatedAt    *time.Time                `json:"updated_at"`
	HTMLURL      string                    `json:"html_url"`
	PullRequests []runsTestPullRequestBody `json:"pull_requests"`
}

type runsTestPullRequestBody struct {
	Number int `json:"number"`
}

type runsTestRunList struct {
	TotalCount   int           `json:"total_count"`
	WorkflowRuns []runsTestRun `json:"workflow_runs"`
}

type runsTestStepBody struct {
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
}

type runsTestJob struct {
	ID          int64              `json:"id"`
	RunID       int64              `json:"run_id"`
	Name        string             `json:"name"`
	Status      string             `json:"status"`
	Conclusion  *string            `json:"conclusion"`
	Labels      []string           `json:"labels"`
	Steps       []runsTestStepBody `json:"steps"`
	HTMLURL     string             `json:"html_url"`
	StartedAt   *time.Time         `json:"started_at"`
	CompletedAt *time.Time         `json:"completed_at"`
}

type runsTestJobList struct {
	TotalCount int           `json:"total_count"`
	Jobs       []runsTestJob `json:"jobs"`
}

type runsTestRunnerLabel struct {
	Name string `json:"name"`
}

type runsTestRunner struct {
	ID     int64                 `json:"id"`
	Name   string                `json:"name"`
	Status string                `json:"status"`
	Busy   bool                  `json:"busy"`
	Labels []runsTestRunnerLabel `json:"labels"`
}

type runsTestRunnerList struct {
	TotalCount int              `json:"total_count"`
	Runners    []runsTestRunner `json:"runners"`
}

func runsTestDecodeRuns(t *testing.T, body []byte) runsTestRunList {
	t.Helper()
	var out runsTestRunList
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode workflow runs: %v (body %s)", err, body)
	}
	return out
}

func runsTestFetchRuns(t *testing.T, url string) (runsTestRunList, []byte, *http.Response) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, url, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body %s)", url, resp.StatusCode, body)
	}
	return runsTestDecodeRuns(t, body), body, resp
}

func runsTestDecodeJobs(t *testing.T, body []byte) runsTestJobList {
	t.Helper()
	var out runsTestJobList
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode jobs: %v (body %s)", err, body)
	}
	return out
}

func runsTestFetchJobs(t *testing.T, url string) (runsTestJobList, []byte, *http.Response) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, url, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body %s)", url, resp.StatusCode, body)
	}
	return runsTestDecodeJobs(t, body), body, resp
}

func runsTestIDs(runs []runsTestRun) []int64 {
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = run.ID
	}
	return ids
}

func runsTestFindRun(t *testing.T, runs []runsTestRun, id int64) runsTestRun {
	t.Helper()
	for _, run := range runs {
		if run.ID == id {
			return run
		}
	}
	t.Fatalf("run %d not found in %+v", id, runs)
	return runsTestRun{}
}

func runsTestFindJob(t *testing.T, jobs []runsTestJob, id int64) runsTestJob {
	t.Helper()
	for _, job := range jobs {
		if job.ID == id {
			return job
		}
	}
	t.Fatalf("job %d not found in %+v", id, jobs)
	return runsTestJob{}
}

func runsTestDecodeRunners(t *testing.T, body []byte) runsTestRunnerList {
	t.Helper()
	var out runsTestRunnerList
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode runners: %v (body %s)", err, body)
	}
	return out
}

func runsTestFetchRunners(t *testing.T, url string) (runsTestRunnerList, *http.Response) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, url, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body %s)", url, resp.StatusCode, body)
	}
	return runsTestDecodeRunners(t, body), resp
}

func runsTestTail(s string, n int) string {
	if n >= len(s) {
		return s
	}
	return s[len(s)-n:]
}

// TestWorkflowRunsListFiltersShapeAndPagination checks workflow run wire shape,
// head_sha/event/status/branch filters, pagination and request recording.
func TestWorkflowRunsListFiltersShapeAndPagination(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1, DefaultBranch: "main"})
	s.SetRepo("acme/other", Repo{ID: 2})
	s.SetWorkflowRuns("acme/other", WorkflowRun{ID: 2000, Name: "other", Event: "push", Status: "completed", HeadSHA: "head-other", CheckSuiteID: 900, RunAttempt: 1})
	input := []WorkflowRun{
		{
			ID: 1001, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
			HeadSHA: "head-a", HeadBranch: "train/main/seg-1", CheckSuiteID: 501, RunAttempt: 2,
			CreatedAt: start, StartedAt: start.Add(-10 * time.Minute), UpdatedAt: start.Add(-5 * time.Minute),
			URL: "https://example.test/runs/1001", PullRequests: []int{12, 13},
		},
		{
			ID: 1002, Name: "ci", Event: "push", Status: "completed", Conclusion: "success",
			HeadSHA: "head-b", Branch: "main", CheckSuiteID: 502, RunAttempt: 1,
			URL: "https://example.test/runs/1002", PullRequests: []int{},
		},
		{
			ID: 1003, Name: "nightly", Event: "schedule", Status: "in_progress",
			HeadSHA: "head-a", CheckSuiteID: 503, RunAttempt: 1,
			StartedAt: start.Add(-2 * time.Minute),
			URL:       "https://example.test/runs/1003",
		},
		{
			ID: 1004, Name: "ci", Event: "pull_request", Status: "queued",
			HeadSHA: "head-a", HeadBranch: "feature", CheckSuiteID: 504, RunAttempt: 1,
			URL: "https://example.test/runs/1004",
		},
	}
	s.SetWorkflowRuns("acme/repo", input...)
	input[0].Name = "mutated"
	input[0].PullRequests[0] = 999

	all, raw, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs")
	if all.TotalCount != 4 || !reflect.DeepEqual(runsTestIDs(all.WorkflowRuns), []int64{1004, 1003, 1002, 1001}) {
		t.Fatalf("all runs = total %d ids %v", all.TotalCount, runsTestIDs(all.WorkflowRuns))
	}
	run1001 := runsTestFindRun(t, all.WorkflowRuns, 1001)
	if run1001.Name != "ci" || run1001.Event != "pull_request" || run1001.Status != "completed" {
		t.Errorf("run1001 basic = %+v", run1001)
	}
	if run1001.Conclusion == nil || *run1001.Conclusion != "failure" ||
		run1001.HeadSHA != "head-a" || run1001.CheckSuiteID != 501 || run1001.RunAttempt != 2 {
		t.Errorf("run1001 identity = %+v", run1001)
	}
	if run1001.HeadBranch == nil || *run1001.HeadBranch != "train/main/seg-1" {
		t.Errorf("run1001 head_branch = %v", run1001.HeadBranch)
	}
	if run1001.RunStartedAt == nil || !run1001.RunStartedAt.Equal(start.Add(-10*time.Minute)) ||
		run1001.UpdatedAt == nil || !run1001.UpdatedAt.Equal(start.Add(-5*time.Minute)) ||
		run1001.CreatedAt == nil || !run1001.CreatedAt.Equal(start) {
		t.Errorf("run1001 times = %v / %v / %v", run1001.CreatedAt, run1001.RunStartedAt, run1001.UpdatedAt)
	}
	if run1001.HTMLURL != "https://example.test/runs/1001" ||
		!reflect.DeepEqual(run1001.PullRequests, []runsTestPullRequestBody{{Number: 12}, {Number: 13}}) {
		t.Errorf("run1001 url/prs = %+v / %+v", run1001.HTMLURL, run1001.PullRequests)
	}
	run1002 := runsTestFindRun(t, all.WorkflowRuns, 1002)
	if run1002.HeadBranch == nil || *run1002.HeadBranch != "main" {
		t.Errorf("run1002 head_branch = %v, want main", run1002.HeadBranch)
	}
	if run1002.RunStartedAt == nil || !run1002.RunStartedAt.Equal(start) ||
		run1002.UpdatedAt == nil || !run1002.UpdatedAt.Equal(start) ||
		run1002.CreatedAt == nil || !run1002.CreatedAt.Equal(start) {
		t.Errorf("run1002 default times = %v / %v / %v", run1002.CreatedAt, run1002.RunStartedAt, run1002.UpdatedAt)
	}
	if run1002.PullRequests == nil || len(run1002.PullRequests) != 0 {
		t.Errorf("run1002 pull_requests = %#v, want []", run1002.PullRequests)
	}
	run1003 := runsTestFindRun(t, all.WorkflowRuns, 1003)
	if run1003.HeadBranch != nil {
		t.Errorf("run1003 head_branch = %v, want null", run1003.HeadBranch)
	}
	if run1003.Conclusion != nil {
		t.Errorf("run1003 conclusion = %v, want nil", run1003.Conclusion)
	}
	if run1003.RunStartedAt == nil || !run1003.RunStartedAt.Equal(start.Add(-2*time.Minute)) ||
		run1003.UpdatedAt == nil || !run1003.UpdatedAt.Equal(start) {
		t.Errorf("run1003 times = %v / %v", run1003.RunStartedAt, run1003.UpdatedAt)
	}
	if !strings.Contains(string(raw), `"head_branch":null`) {
		t.Errorf("raw runs %s lack null head_branch", raw)
	}

	cases := []struct {
		name  string
		query string
		want  []int64
	}{
		{"head_sha", "?head_sha=head-a", []int64{1004, 1003, 1001}},
		{"event", "?event=pull_request", []int64{1004, 1001}},
		{"status completed", "?status=completed", []int64{1002, 1001}},
		{"status in_progress", "?status=in_progress", []int64{1003}},
		{"status queued", "?status=queued", []int64{1004}},
		{"combo", "?head_sha=head-a&event=pull_request&status=queued", []int64{1004}},
		{"no match", "?head_sha=head-b&event=pull_request", []int64{}},
		{"branch", "?branch=main", []int64{1002}},
		{"branch feature", "?branch=feature", []int64{1004}},
	}
	for _, tc := range cases {
		got, body, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs"+tc.query)
		if got.TotalCount != len(tc.want) || !reflect.DeepEqual(runsTestIDs(got.WorkflowRuns), tc.want) {
			t.Errorf("%s = total %d ids %v, want %d %v (body %s)", tc.name, got.TotalCount, runsTestIDs(got.WorkflowRuns), len(tc.want), tc.want, body)
		}
		if len(tc.want) == 0 && !strings.Contains(string(body), `"workflow_runs":[]`) {
			t.Errorf("%s body = %s, want empty workflow_runs array", tc.name, body)
		}
	}

	pageURL := s.URL() + "/repos/acme/repo/actions/runs?event=pull_request&per_page=1"
	resp, body := request(t, nil, http.MethodGet, pageURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("runs page 1 status = %d (body %s)", resp.StatusCode, body)
	}
	page1 := runsTestDecodeRuns(t, body)
	if page1.TotalCount != 2 || !reflect.DeepEqual(runsTestIDs(page1.WorkflowRuns), []int64{1004}) {
		t.Errorf("runs page 1 = total %d ids %v", page1.TotalCount, runsTestIDs(page1.WorkflowRuns))
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	checkLink(t, links["next"], s.URL()+"/repos/acme/repo/actions/runs", map[string]string{
		"event": "pull_request", "page": "2", "per_page": "1",
	})
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("runs response has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, pageURL, map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional runs = %d %q, want 304 empty", resp304.StatusCode, body304)
	}
	page2, _, _ := runsTestFetchRuns(t, pageURL+"&page=2")
	if page2.TotalCount != 2 || !reflect.DeepEqual(runsTestIDs(page2.WorkflowRuns), []int64{1001}) {
		t.Errorf("runs page 2 = total %d ids %v", page2.TotalCount, runsTestIDs(page2.WorkflowRuns))
	}

	other, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/other/actions/runs")
	if other.TotalCount != 1 || !reflect.DeepEqual(runsTestIDs(other.WorkflowRuns), []int64{2000}) {
		t.Errorf("other project runs = total %d ids %v, want [2000]", other.TotalCount, runsTestIDs(other.WorkflowRuns))
	}

	requests := s.Requests()
	found := false
	for _, rec := range requests {
		if rec.Path == "/repos/acme/repo/actions/runs" && rec.Route == "/repos/acme/repo/actions/runs" {
			found = true
			if !rec.Modelled || rec.Status != http.StatusOK {
				t.Errorf("runs request record = %+v", rec)
			}
			break
		}
	}
	if !found {
		t.Error("runs request not recorded")
	}
}

// TestWorkflowJobsFieldsAndPagination checks scripted job wire fields, cloning,
// pagination, missing runs and project isolation.
func TestWorkflowJobsFieldsAndPagination(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/other", Repo{ID: 2})
	s.SetWorkflowRuns("acme/repo",
		WorkflowRun{ID: 4001, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure", HeadSHA: "head-j", CheckSuiteID: 801, RunAttempt: 1},
		WorkflowRun{ID: 4002, Name: "ci", Event: "push", Status: "queued", HeadSHA: "head-j", CheckSuiteID: 802, RunAttempt: 1},
	)
	jobsInput := []Job{
		{
			ID: 4101, RunID: 4001, Name: "unit", Status: "completed", Conclusion: "failure",
			Labels: []string{"self-hosted", "linux"},
			Steps: []Step{
				{Name: "checkout", Status: "completed", Conclusion: "success"},
				{Name: "test", Status: "completed", Conclusion: "failure"},
			},
			URL: "https://example.test/jobs/4101", StartedAt: start, CompletedAt: start.Add(time.Minute),
		},
		{
			ID: 4102, RunID: 4001, Name: "lint", Status: "completed", Conclusion: "success",
			Labels: []string{}, Steps: []Step{}, URL: "https://example.test/jobs/4102",
		},
		{ID: 4103, RunID: 4001, Name: "build", Status: "in_progress", Labels: []string{"ubuntu-latest"}, Steps: []Step{{Name: "compile", Status: "in_progress"}}},
	}
	s.SetJobs("acme/repo", 4001, jobsInput...)
	jobsInput[0].Name = "mutated"
	jobsInput[0].Labels[0] = "mutated"
	jobsInput[0].Steps[0].Name = "mutated"
	s.SetWorkflowRuns("acme/other", WorkflowRun{ID: 4001, Name: "other", Event: "push", Status: "queued", HeadSHA: "head-j", CheckSuiteID: 901, RunAttempt: 1})
	s.SetJobs("acme/other", 4001, Job{ID: 9901, RunID: 4001, Name: "other", Status: "queued"})

	pageURL := s.URL() + "/repos/acme/repo/actions/runs/4001/jobs?filter=latest&per_page=2"
	resp, body := request(t, nil, http.MethodGet, pageURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("jobs page 1 status = %d (body %s)", resp.StatusCode, body)
	}
	page1 := runsTestDecodeJobs(t, body)
	if page1.TotalCount != 3 || len(page1.Jobs) != 2 || page1.Jobs[0].ID != 4101 || page1.Jobs[1].ID != 4102 {
		t.Fatalf("jobs page 1 = %+v", page1)
	}
	job4101 := page1.Jobs[0]
	if job4101.RunID != 4001 || job4101.Name != "unit" || job4101.Status != "completed" ||
		job4101.Conclusion == nil || *job4101.Conclusion != "failure" {
		t.Errorf("job4101 basic = %+v", job4101)
	}
	if !reflect.DeepEqual(job4101.Labels, []string{"self-hosted", "linux"}) ||
		len(job4101.Steps) != 2 || job4101.Steps[0].Name != "checkout" ||
		job4101.Steps[0].Conclusion == nil || *job4101.Steps[0].Conclusion != "success" ||
		job4101.Steps[1].Name != "test" || job4101.Steps[1].Conclusion == nil || *job4101.Steps[1].Conclusion != "failure" {
		t.Errorf("job4101 labels/steps = %+v / %+v", job4101.Labels, job4101.Steps)
	}
	if job4101.HTMLURL != "https://example.test/jobs/4101" {
		t.Errorf("job4101 html_url = %q", job4101.HTMLURL)
	}
	job4102 := page1.Jobs[1]
	if job4102.Labels == nil || len(job4102.Labels) != 0 || job4102.Steps == nil || len(job4102.Steps) != 0 {
		t.Errorf("job4102 empty fields = %+v", job4102)
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	checkLink(t, links["next"], s.URL()+"/repos/acme/repo/actions/runs/4001/jobs", map[string]string{
		"filter": "latest", "page": "2", "per_page": "2",
	})

	page2, _, _ := runsTestFetchJobs(t, pageURL+"&page=2")
	if page2.TotalCount != 3 || !reflect.DeepEqual([]int64{page2.Jobs[0].ID}, []int64{4103}) {
		t.Errorf("jobs page 2 = total %d %+v", page2.TotalCount, page2.Jobs)
	}
	job4103 := page2.Jobs[0]
	if job4103.Conclusion != nil || len(job4103.Steps) != 1 || job4103.Steps[0].Name != "compile" ||
		job4103.Steps[0].Conclusion != nil {
		t.Errorf("job4103 = %+v", job4103)
	}

	empty, _, _ := runsTestFetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/4002/jobs")
	if empty.TotalCount != 0 || empty.Jobs == nil || len(empty.Jobs) != 0 {
		t.Errorf("run without jobs = %+v, want total 0 and []", empty)
	}
	other, _, _ := runsTestFetchJobs(t, s.URL()+"/repos/acme/other/actions/runs/4001/jobs")
	if other.TotalCount != 1 || other.Jobs[0].ID != 9901 {
		t.Errorf("other project jobs = %+v, want [9901]", other)
	}
	for _, missing := range []string{
		"/repos/acme/repo/actions/runs/9999/jobs",
		"/repos/acme/repo/actions/runs/bad/jobs",
		"/repositories/1/actions/runs/9999/jobs",
	} {
		resp, body := request(t, nil, http.MethodGet, s.URL()+missing, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404 (body %s)", missing, resp.StatusCode, body)
		}
	}
}

// TestWorkflowInProgressJobsSynthetic checks synthetic in-progress runs and
// jobs, status-filter visibility and scripted ID collision avoidance.
func TestWorkflowInProgressJobsSynthetic(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	const scriptedRunID int64 = 1_000_000_000
	const scriptedJobID int64 = 1_000_000_001
	s.SetWorkflowRuns("acme/repo",
		WorkflowRun{ID: scriptedRunID, Name: "scripted", Event: "push", Status: "in_progress", HeadSHA: "head-x", CheckSuiteID: 601, RunAttempt: 1, StartedAt: start, UpdatedAt: start},
		WorkflowRun{ID: 2002, Name: "ci", Event: "push", Status: "queued", HeadSHA: "head-x", CheckSuiteID: 602, RunAttempt: 1, StartedAt: start, UpdatedAt: start},
	)
	s.SetJobs("acme/repo", scriptedRunID, Job{ID: scriptedJobID, RunID: scriptedRunID, Name: "scripted-job", Status: "in_progress", Labels: []string{}})
	s.SetJobs("acme/repo", 2002, Job{ID: 2201, RunID: 2002, Name: "queued-job", Status: "queued", Labels: []string{}})
	clk.Advance(time.Minute)
	syntheticAt := clk.Now()
	s.SetInProgressJobs("acme/repo", 3)

	unfiltered, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs")
	if !reflect.DeepEqual(runsTestIDs(unfiltered.WorkflowRuns), []int64{scriptedRunID, 2002}) {
		t.Errorf("unfiltered runs = %v, want scripted only", runsTestIDs(unfiltered.WorkflowRuns))
	}
	byHead, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?head_sha=head-x&status=in_progress")
	if !reflect.DeepEqual(runsTestIDs(byHead.WorkflowRuns), []int64{scriptedRunID}) {
		t.Errorf("head_sha status runs = %v, want scripted only", runsTestIDs(byHead.WorkflowRuns))
	}
	inProgress, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?status=in_progress")
	if inProgress.TotalCount != 2 || len(inProgress.WorkflowRuns) != 2 {
		t.Fatalf("in_progress runs = %+v, want 2", inProgress)
	}
	if inProgress.WorkflowRuns[0].ID != scriptedRunID || inProgress.WorkflowRuns[0].Name != "scripted" {
		t.Fatalf("first in_progress run = %+v, want scripted", inProgress.WorkflowRuns[0])
	}
	synthetic := inProgress.WorkflowRuns[1]
	if synthetic.ID == scriptedRunID || synthetic.ID == scriptedJobID {
		t.Fatalf("synthetic run ID %d collides with scripted IDs", synthetic.ID)
	}
	if synthetic.Name != "in-progress" || synthetic.Status != "in_progress" || synthetic.Conclusion != nil {
		t.Errorf("synthetic run fields = %+v", synthetic)
	}
	if synthetic.HeadSHA != "" || synthetic.RunAttempt != 1 || synthetic.CheckSuiteID == 0 ||
		synthetic.HeadBranch != nil || synthetic.PullRequests == nil || len(synthetic.PullRequests) != 0 {
		t.Errorf("synthetic run identity = %+v", synthetic)
	}
	if synthetic.RunStartedAt == nil || !synthetic.RunStartedAt.Equal(syntheticAt) ||
		synthetic.UpdatedAt == nil || !synthetic.UpdatedAt.Equal(syntheticAt) {
		t.Errorf("synthetic run times = %v / %v, want %v", synthetic.RunStartedAt, synthetic.UpdatedAt, syntheticAt)
	}
	resp, body := request(t, nil, http.MethodGet, fmt.Sprintf("%s/repos/acme/repo/actions/runs/%d", s.URL(), synthetic.ID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET synthetic run status = %d (body %s)", resp.StatusCode, body)
	}
	var single runsTestRun
	if err := json.Unmarshal(body, &single); err != nil || single.ID != synthetic.ID || single.Status != "in_progress" {
		t.Errorf("single synthetic run = %+v (err %v body %s)", single, err, body)
	}
	jobs, _, _ := runsTestFetchJobs(t, fmt.Sprintf("%s/repos/acme/repo/actions/runs/%d/jobs", s.URL(), synthetic.ID))
	if jobs.TotalCount != 3 || len(jobs.Jobs) != 3 {
		t.Fatalf("synthetic jobs = %+v, want 3", jobs)
	}
	seen := map[int64]bool{}
	for _, job := range jobs.Jobs {
		if job.RunID != synthetic.ID || job.Status != "in_progress" || job.Conclusion != nil ||
			job.ID == scriptedRunID || job.ID == scriptedJobID || seen[job.ID] {
			t.Errorf("synthetic job = %+v", job)
		}
		seen[job.ID] = true
	}
	queued, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?status=queued")
	if !reflect.DeepEqual(runsTestIDs(queued.WorkflowRuns), []int64{2002}) {
		t.Errorf("queued runs = %v, want [2002]", runsTestIDs(queued.WorkflowRuns))
	}

	s.SetInProgressJobs("acme/repo", 0)
	after, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?status=in_progress")
	if !reflect.DeepEqual(runsTestIDs(after.WorkflowRuns), []int64{scriptedRunID}) {
		t.Errorf("cleared in_progress runs = %v", runsTestIDs(after.WorkflowRuns))
	}
	resp, body = request(t, nil, http.MethodGet, fmt.Sprintf("%s/repos/acme/repo/actions/runs/%d", s.URL(), synthetic.ID), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("cleared synthetic run status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	resp, body = request(t, nil, http.MethodGet, fmt.Sprintf("%s/repos/acme/repo/actions/runs/%d/jobs", s.URL(), synthetic.ID), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("cleared synthetic jobs status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
}

// TestWorkflowRunAttemptsAndRerunHistory checks single run reads, attempt
// history before and after rerun and null head_branch serialization.
func TestWorkflowRunAttemptsAndRerunHistory(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	s.SetWorkflowRuns("acme/repo",
		WorkflowRun{
			ID: 7001, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
			HeadSHA: "head-a", HeadBranch: "train/main/seg-1", CheckSuiteID: 701, RunAttempt: 1,
			StartedAt: start.Add(-10 * time.Minute), UpdatedAt: start.Add(-2 * time.Minute),
			URL: "https://example.test/runs/7001", PullRequests: []int{12},
		},
		WorkflowRun{
			ID: 7002, Name: "ci", Event: "push", Status: "completed", Conclusion: "success",
			HeadSHA: "head-b", CheckSuiteID: 702, RunAttempt: 1,
			StartedAt: start, UpdatedAt: start,
		},
	)

	path := s.URL() + "/repos/acme/repo/actions/runs/7001"
	resp, body := request(t, nil, http.MethodGet, path, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET single run status = %d (body %s)", resp.StatusCode, body)
	}
	var single runsTestRun
	if err := json.Unmarshal(body, &single); err != nil {
		t.Fatalf("decode single run: %v (body %s)", err, body)
	}
	if single.ID != 7001 || single.Event != "pull_request" || single.Status != "completed" ||
		single.Conclusion == nil || *single.Conclusion != "failure" ||
		single.HeadSHA != "head-a" || single.CheckSuiteID != 701 || single.RunAttempt != 1 {
		t.Errorf("single run = %+v", single)
	}
	if single.HeadBranch == nil || *single.HeadBranch != "train/main/seg-1" ||
		single.UpdatedAt == nil || !single.UpdatedAt.Equal(start.Add(-2*time.Minute)) ||
		single.HTMLURL != "https://example.test/runs/7001" {
		t.Errorf("single run branch/times/url = %+v", single)
	}
	if !reflect.DeepEqual(single.PullRequests, []runsTestPullRequestBody{{Number: 12}}) {
		t.Errorf("single run pull_requests = %+v", single.PullRequests)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("single run has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, path, map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional single run = %d %q, want 304 empty", resp304.StatusCode, body304)
	}

	attempt1Path := path + "/attempts/1"
	resp, body = request(t, nil, http.MethodGet, attempt1Path, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("attempt 1 status = %d (body %s)", resp.StatusCode, body)
	}
	var attempt1 runsTestRun
	if err := json.Unmarshal(body, &attempt1); err != nil || attempt1.RunAttempt != 1 ||
		attempt1.Status != "completed" || attempt1.Conclusion == nil || *attempt1.Conclusion != "failure" {
		t.Errorf("attempt 1 = %+v (err %v body %s)", attempt1, err, body)
	}
	if attempt1.HeadBranch == nil || *attempt1.HeadBranch != "train/main/seg-1" ||
		attempt1.UpdatedAt == nil || !attempt1.UpdatedAt.Equal(start.Add(-2*time.Minute)) {
		t.Errorf("attempt 1 fields = %+v", attempt1)
	}

	t1 := start.Add(10 * time.Minute)
	clk.Advance(10 * time.Minute)
	resp, body = request(t, nil, http.MethodPost, path+"/rerun-failed-jobs", nil)
	if resp.StatusCode != http.StatusCreated || len(body) != 0 {
		t.Fatalf("rerun status = %d body %q, want 201 empty", resp.StatusCode, body)
	}
	resp, body = request(t, nil, http.MethodGet, attempt1Path, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("attempt 1 after rerun status = %d (body %s)", resp.StatusCode, body)
	}
	var saved runsTestRun
	if err := json.Unmarshal(body, &saved); err != nil || saved.RunAttempt != 1 ||
		saved.Conclusion == nil || *saved.Conclusion != "failure" ||
		saved.UpdatedAt == nil || !saved.UpdatedAt.Equal(start.Add(-2*time.Minute)) {
		t.Errorf("saved attempt 1 = %+v (err %v body %s)", saved, err, body)
	}
	attempt2Path := path + "/attempts/2"
	resp, body = request(t, nil, http.MethodGet, attempt2Path, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("attempt 2 status = %d (body %s)", resp.StatusCode, body)
	}
	var attempt2 runsTestRun
	if err := json.Unmarshal(body, &attempt2); err != nil || attempt2.RunAttempt != 2 ||
		attempt2.Status != "queued" || attempt2.Conclusion != nil ||
		attempt2.RunStartedAt == nil || !attempt2.RunStartedAt.Equal(t1) ||
		attempt2.UpdatedAt == nil || !attempt2.UpdatedAt.Equal(t1) {
		t.Errorf("attempt 2 = %+v (err %v body %s)", attempt2, err, body)
	}

	s.SetWorkflowRuns("acme/repo",
		WorkflowRun{
			ID: 7001, Name: "ci", Event: "pull_request", Status: "in_progress",
			HeadSHA: "head-a", HeadBranch: "train/main/seg-1", CheckSuiteID: 701, RunAttempt: 2,
			StartedAt: t1, UpdatedAt: t1, URL: "https://example.test/runs/7001", PullRequests: []int{12},
		},
		WorkflowRun{
			ID: 7002, Name: "ci", Event: "push", Status: "completed", Conclusion: "success",
			HeadSHA: "head-b", CheckSuiteID: 702, RunAttempt: 1,
			StartedAt: start, UpdatedAt: start,
		},
	)
	resp, body = request(t, nil, http.MethodGet, attempt2Path, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("attempt 2 in-progress status = %d (body %s)", resp.StatusCode, body)
	}
	attempt2 = runsTestRun{}
	if err := json.Unmarshal(body, &attempt2); err != nil || attempt2.Status != "in_progress" || attempt2.Conclusion != nil {
		t.Errorf("attempt 2 in progress = %+v (err %v body %s)", attempt2, err, body)
	}
	resp, body = request(t, nil, http.MethodGet, attempt1Path, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("saved attempt 1 after SetWorkflowRuns status = %d (body %s)", resp.StatusCode, body)
	}
	saved = runsTestRun{}
	if err := json.Unmarshal(body, &saved); err != nil || saved.RunAttempt != 1 ||
		saved.Conclusion == nil || *saved.Conclusion != "failure" ||
		saved.UpdatedAt == nil || !saved.UpdatedAt.Equal(start.Add(-2*time.Minute)) {
		t.Errorf("saved attempt 1 after replacement = %+v (err %v body %s)", saved, err, body)
	}

	for _, missing := range []string{
		"/repos/acme/repo/actions/runs/7001/attempts/0",
		"/repos/acme/repo/actions/runs/7001/attempts/3",
		"/repos/acme/repo/actions/runs/9999/attempts/1",
		"/repos/acme/repo/actions/runs/7001/attempts/bad",
		"/repos/acme/repo/actions/runs/bad/attempts/1",
		"/repos/acme/repo/actions/runs/9999",
		"/repos/acme/repo/actions/runs/bad",
	} {
		missingResp, missingBody := request(t, nil, http.MethodGet, s.URL()+missing, nil)
		if missingResp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404 (body %s)", missing, missingResp.StatusCode, missingBody)
		}
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runs/7002/attempts/1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("null head_branch run status = %d (body %s)", resp.StatusCode, body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode raw run: %v (body %s)", err, body)
	}
	if value, ok := raw["head_branch"]; !ok || string(value) != "null" {
		t.Errorf("head_branch = %q present=%v, want null", value, ok)
	}
}

// TestWorkflowRerunFailedJobs checks attempt advancement, failed jobs and
// check-run resets, preserved successful entries, latest selection restoration
// and missing run responses.
func TestWorkflowRerunFailedJobs(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 7, WriteEnabled: true})
	const suiteID int64 = 8001
	s.SetWorkflowRuns("acme/repo",
		WorkflowRun{
			ID: 6001, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
			HeadSHA: "head-r", CheckSuiteID: suiteID, RunAttempt: 1,
			StartedAt: start.Add(-time.Hour), UpdatedAt: start.Add(-30 * time.Minute),
			URL: "https://example.test/runs/6001",
		},
		WorkflowRun{
			ID: 6002, Name: "other", Event: "push", Status: "completed", Conclusion: "success",
			HeadSHA: "head-r", CheckSuiteID: 8999, RunAttempt: 1,
			StartedAt: start, UpdatedAt: start,
		},
	)
	s.SetJobs("acme/repo", 6001,
		Job{ID: 6101, RunID: 6001, Name: "failed", Status: "completed", Conclusion: "failure", Labels: []string{"linux"}, Steps: []Step{{Name: "run", Status: "completed", Conclusion: "failure"}}, StartedAt: start, CompletedAt: start.Add(time.Minute)},
		Job{ID: 6102, RunID: 6001, Name: "timed", Status: "completed", Conclusion: "timed_out"},
		Job{ID: 6103, RunID: 6001, Name: "cancelled", Status: "completed", Conclusion: "cancelled"},
		Job{ID: 6104, RunID: 6001, Name: "passed", Status: "completed", Conclusion: "success", Labels: []string{"linux"}},
		Job{ID: 6105, RunID: 6001, Name: "skipped", Status: "completed", Conclusion: "skipped"},
	)
	head := "head-r"
	s.SetChecks("acme/repo", head,
		CheckRun{ID: 7101, Name: "build", Status: "completed", Conclusion: "success", AppID: 1, CheckSuiteID: suiteID, StartedAt: start.Add(-2 * time.Hour), CompletedAt: start.Add(-90 * time.Minute)},
		CheckRun{ID: 7102, Name: "build", Status: "completed", Conclusion: "failure", AppID: 1, CheckSuiteID: suiteID, StartedAt: start.Add(-50 * time.Minute), CompletedAt: start.Add(-40 * time.Minute), Output: CheckRunOutput{Title: "failed"}},
		CheckRun{ID: 7103, Name: "test", Status: "completed", Conclusion: "success", AppID: 1, CheckSuiteID: suiteID, StartedAt: start.Add(-50 * time.Minute), CompletedAt: start.Add(-45 * time.Minute)},
		CheckRun{ID: 7104, Name: "lint", Status: "completed", Conclusion: "timed_out", AppID: 1, CheckSuiteID: suiteID, StartedAt: start.Add(-50 * time.Minute), CompletedAt: start.Add(-45 * time.Minute)},
		CheckRun{ID: 7105, Name: "other-suite", Status: "completed", Conclusion: "failure", AppID: 1, CheckSuiteID: 9999, StartedAt: start.Add(-50 * time.Minute), CompletedAt: start.Add(-45 * time.Minute)},
		CheckRun{ID: 7106, Name: "cancelled", Status: "completed", Conclusion: "cancelled", AppID: 1, CheckSuiteID: suiteID, StartedAt: start.Add(-50 * time.Minute), CompletedAt: start.Add(-45 * time.Minute)},
	)

	initialLatest, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs?check_name=build&filter=latest")
	if len(initialLatest.CheckRuns) != 1 || initialLatest.CheckRuns[0].ID != 7102 ||
		initialLatest.CheckRuns[0].Conclusion == nil || *initialLatest.CheckRuns[0].Conclusion != "failure" {
		t.Fatalf("initial latest build = %+v", initialLatest)
	}

	t1 := start.Add(10 * time.Minute)
	clk.Advance(10 * time.Minute)
	rerunPath := "/repos/acme/repo/actions/runs/6001/rerun-failed-jobs"
	resp, body := request(t, nil, http.MethodPost, s.URL()+rerunPath, nil)
	if resp.StatusCode != http.StatusCreated || len(body) != 0 {
		t.Fatalf("rerun status = %d body %q, want 201 empty", resp.StatusCode, body)
	}
	requests := s.Requests()
	lastRequest := requests[len(requests)-1]
	if lastRequest.Method != http.MethodPost || lastRequest.Path != rerunPath ||
		lastRequest.Route != "/repos/acme/repo/actions/runs/{run_id}/rerun-failed-jobs" ||
		lastRequest.Status != http.StatusCreated || !lastRequest.Modelled {
		t.Errorf("rerun request record = %+v", lastRequest)
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runs/6001", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("run read status = %d (body %s)", resp.StatusCode, body)
	}
	var rerunRun runsTestRun
	if err := json.Unmarshal(body, &rerunRun); err != nil {
		t.Fatalf("decode rerun run: %v (body %s)", err, body)
	}
	if rerunRun.RunAttempt != 2 || rerunRun.Status != "queued" || rerunRun.Conclusion != nil ||
		rerunRun.RunStartedAt == nil || !rerunRun.RunStartedAt.Equal(t1) ||
		rerunRun.UpdatedAt == nil || !rerunRun.UpdatedAt.Equal(t1) ||
		rerunRun.HeadSHA != head || rerunRun.CheckSuiteID != suiteID ||
		rerunRun.HTMLURL != "https://example.test/runs/6001" {
		t.Errorf("rerun run = %+v", rerunRun)
	}
	otherRun, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?head_sha="+head)
	gotOther := runsTestFindRun(t, otherRun.WorkflowRuns, 6002)
	if gotOther.RunAttempt != 1 || gotOther.Status != "completed" || gotOther.Conclusion == nil || *gotOther.Conclusion != "success" {
		t.Errorf("unrelated run changed = %+v", gotOther)
	}

	jobs, _, _ := runsTestFetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/6001/jobs")
	wantJobStatus := map[int64]string{6101: "queued", 6102: "queued", 6103: "queued", 6104: "completed", 6105: "completed"}
	wantConclusion := map[int64]string{6104: "success", 6105: "skipped"}
	for id, wantStatus := range wantJobStatus {
		job := runsTestFindJob(t, jobs.Jobs, id)
		if job.Status != wantStatus {
			t.Errorf("job %d status = %q, want %q", id, job.Status, wantStatus)
		}
		if want, has := wantConclusion[id]; has {
			if job.Conclusion == nil || *job.Conclusion != want {
				t.Errorf("job %d conclusion = %v, want %q", id, job.Conclusion, want)
			}
		} else if job.Conclusion != nil {
			t.Errorf("failed job %d conclusion = %q, want nil", id, *job.Conclusion)
		}
	}
	job6101 := runsTestFindJob(t, jobs.Jobs, 6101)
	if !reflect.DeepEqual(job6101.Labels, []string{"linux"}) || len(job6101.Steps) != 1 ||
		job6101.Steps[0].Name != "run" || job6101.Steps[0].Conclusion == nil || *job6101.Steps[0].Conclusion != "failure" {
		t.Errorf("failed job details changed = %+v", job6101)
	}
	if job6101.CompletedAt != nil {
		t.Errorf("requeued job completed_at = %v, want nil", job6101.CompletedAt)
	}

	checks, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs")
	for _, id := range []int64{7102, 7104, 7106} {
		check := checks.CheckRuns[id-7101]
		if check.ID != id || check.Status != "queued" || check.Conclusion != nil || check.CompletedAt != nil ||
			check.StartedAt == nil || !check.StartedAt.Equal(t1) {
			t.Errorf("failed check %d = %+v", id, check)
		}
	}
	if checks.CheckRuns[1].Name != "build" || checks.CheckRuns[1].Output.Title != "failed" {
		t.Errorf("failed check details changed = %+v", checks.CheckRuns[1])
	}
	for _, idx := range []int{0, 2, 4} {
		check := checks.CheckRuns[idx]
		if check.Status != "completed" || check.Conclusion == nil {
			t.Errorf("preserved check = %+v", check)
		}
	}

	latest, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs?filter=latest")
	if !reflect.DeepEqual(checkTestIDs(latest.CheckRuns), []int64{7102, 7103, 7104, 7105, 7106}) {
		t.Errorf("latest after rerun = %v", checkTestIDs(latest.CheckRuns))
	}
	if latest.CheckRuns[0].Status != "queued" || latest.CheckRuns[0].Conclusion != nil {
		t.Errorf("latest build after rerun = %+v", latest.CheckRuns[0])
	}
	t2 := t1.Add(2 * time.Minute)
	clk.Advance(2 * time.Minute)
	s.CompleteCheck("acme/repo", head, 7102, "success")
	restored, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs?check_name=build&filter=latest")
	if len(restored.CheckRuns) != 1 || restored.CheckRuns[0].ID != 7102 ||
		restored.CheckRuns[0].Status != "completed" || restored.CheckRuns[0].Conclusion == nil ||
		*restored.CheckRuns[0].Conclusion != "success" {
		t.Errorf("restored latest build = %+v", restored)
	}
	restoredRun := restored.CheckRuns[0]
	if restoredRun.StartedAt == nil || !restoredRun.StartedAt.Equal(t1) ||
		restoredRun.CompletedAt == nil || !restoredRun.CompletedAt.Equal(t2) {
		t.Errorf("restored times = %v / %v, want %v / %v", restoredRun.StartedAt, restoredRun.CompletedAt, t1, t2)
	}

	for _, missing := range []string{
		"/repos/acme/repo/actions/runs/9999/rerun-failed-jobs",
		"/repos/acme/repo/actions/runs/bad/rerun-failed-jobs",
	} {
		resp, body := request(t, nil, http.MethodPost, s.URL()+missing, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s status = %d, want 404 (body %s)", missing, resp.StatusCode, body)
		}
	}
}

// TestWorkflowCancelRun checks cancellation side effects on runs and jobs,
// completed run conflicts, queued run acceptance and missing runs.
func TestWorkflowCancelRun(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	s.SetWorkflowRuns("acme/repo",
		WorkflowRun{ID: 7001, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: "head-c", CheckSuiteID: 700, RunAttempt: 1, StartedAt: start.Add(-2 * time.Minute), UpdatedAt: start.Add(-time.Minute), URL: "https://example.test/runs/7001"},
		WorkflowRun{ID: 7002, Name: "ci", Event: "push", Status: "completed", Conclusion: "success", HeadSHA: "head-d", CheckSuiteID: 701, RunAttempt: 1, StartedAt: start.Add(-2 * time.Minute), UpdatedAt: start.Add(-time.Minute)},
		WorkflowRun{ID: 7201, Name: "queued", Event: "pull_request", Status: "queued", HeadSHA: "head-q", CheckSuiteID: 720, RunAttempt: 1, StartedAt: start, UpdatedAt: start},
	)
	s.SetJobs("acme/repo", 7001,
		Job{ID: 7101, RunID: 7001, Name: "running", Status: "in_progress", Labels: []string{"linux"}},
		Job{ID: 7102, RunID: 7001, Name: "waiting", Status: "queued", Labels: []string{"linux"}},
		Job{ID: 7103, RunID: 7001, Name: "passed", Status: "completed", Conclusion: "success"},
		Job{ID: 7104, RunID: 7001, Name: "failed", Status: "completed", Conclusion: "failure"},
	)
	s.SetJobs("acme/repo", 7201, Job{ID: 7301, RunID: 7201, Name: "waiting", Status: "queued", Labels: []string{}})

	t1 := start.Add(5 * time.Minute)
	clk.Advance(5 * time.Minute)
	cancelPath := "/repos/acme/repo/actions/runs/7001/cancel"
	resp, body := request(t, nil, http.MethodPost, s.URL()+cancelPath, nil)
	if resp.StatusCode != http.StatusAccepted || len(body) != 0 {
		t.Fatalf("cancel status = %d body %q, want 202 empty", resp.StatusCode, body)
	}
	requests := s.Requests()
	lastRequest := requests[len(requests)-1]
	if lastRequest.Method != http.MethodPost || lastRequest.Path != cancelPath ||
		lastRequest.Route != "/repos/acme/repo/actions/runs/{run_id}/cancel" ||
		lastRequest.Status != http.StatusAccepted || !lastRequest.Modelled {
		t.Errorf("cancel request record = %+v", lastRequest)
	}

	runs, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?head_sha=head-c")
	run := runsTestFindRun(t, runs.WorkflowRuns, 7001)
	if run.Status != "completed" || run.Conclusion == nil || *run.Conclusion != "cancelled" {
		t.Errorf("cancelled run = %+v", run)
	}
	if run.UpdatedAt == nil || !run.UpdatedAt.Equal(t1) ||
		run.RunStartedAt == nil || !run.RunStartedAt.Equal(start.Add(-2*time.Minute)) ||
		run.RunAttempt != 1 || run.HeadSHA != "head-c" {
		t.Errorf("cancelled run unrelated fields = %+v", run)
	}
	jobs, _, _ := runsTestFetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/7001/jobs")
	running := runsTestFindJob(t, jobs.Jobs, 7101)
	if running.Status != "completed" || running.Conclusion == nil || *running.Conclusion != "cancelled" ||
		!reflect.DeepEqual(running.Labels, []string{"linux"}) || running.CompletedAt == nil || !running.CompletedAt.Equal(t1) {
		t.Errorf("cancelled running job = %+v", running)
	}
	waiting := runsTestFindJob(t, jobs.Jobs, 7102)
	if waiting.Status != "queued" || waiting.Conclusion != nil {
		t.Errorf("queued job after cancel = %+v", waiting)
	}
	passed := runsTestFindJob(t, jobs.Jobs, 7103)
	if passed.Status != "completed" || passed.Conclusion == nil || *passed.Conclusion != "success" {
		t.Errorf("passed job after cancel = %+v", passed)
	}
	failed := runsTestFindJob(t, jobs.Jobs, 7104)
	if failed.Status != "completed" || failed.Conclusion == nil || *failed.Conclusion != "failure" {
		t.Errorf("failed job after cancel = %+v", failed)
	}

	for _, path := range []string{cancelPath, "/repos/acme/repo/actions/runs/7002/cancel"} {
		conflictResp, conflictBody := request(t, nil, http.MethodPost, s.URL()+path, nil)
		if conflictResp.StatusCode != http.StatusConflict {
			t.Fatalf("POST %s status = %d, want 409 (body %s)", path, conflictResp.StatusCode, conflictBody)
		}
		var errBody struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(conflictBody, &errBody); err != nil || errBody.Message == "" {
			t.Errorf("POST %s 409 body = %s, want message", path, conflictBody)
		}
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runs/7001", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET cancelled run status = %d (body %s)", resp.StatusCode, body)
	}
	var reloaded runsTestRun
	if err := json.Unmarshal(body, &reloaded); err != nil || reloaded.Status != "completed" ||
		reloaded.Conclusion == nil || *reloaded.Conclusion != "cancelled" ||
		reloaded.UpdatedAt == nil || !reloaded.UpdatedAt.Equal(t1) {
		t.Errorf("run after conflict = %+v (err %v)", reloaded, err)
	}

	resp, body = request(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/actions/runs/7201/cancel", nil)
	if resp.StatusCode != http.StatusAccepted || len(body) != 0 {
		t.Fatalf("cancel queued status = %d body %q, want 202 empty", resp.StatusCode, body)
	}
	queued, _, _ := runsTestFetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/7201/jobs")
	if queued.Jobs[0].Status != "queued" {
		t.Errorf("queued job after queued cancel = %+v", queued.Jobs[0])
	}

	for _, missing := range []string{
		"/repos/acme/repo/actions/runs/9999/cancel",
		"/repos/acme/repo/actions/runs/not-a-number/cancel",
	} {
		resp, body := request(t, nil, http.MethodPost, s.URL()+missing, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s status = %d, want 404 (body %s)", missing, resp.StatusCode, body)
		}
	}
}

// TestWorkflowRerunAndCancelApplyThenFail checks ApplyThenFail side effects for
// rerun and cancel, plain fault rejection, endpoint pattern matching including
// the repository-id route and fault consumption bookkeeping.
func TestWorkflowRerunAndCancelApplyThenFail(t *testing.T) {
	t.Parallel()

	t.Run("rerun apply then fail", func(t *testing.T) {
		start := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
		clk := newTestClock(start)
		s := New(t, clk.Now)
		s.SetRepo("acme/repo", Repo{ID: 7, WriteEnabled: true})
		s.SetWorkflowRuns("acme/repo",
			WorkflowRun{ID: 6501, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure", HeadSHA: "head-6501", CheckSuiteID: 650, RunAttempt: 1, StartedAt: start, UpdatedAt: start.Add(time.Minute)},
		)
		s.SetJobs("acme/repo", 6501, Job{ID: 6511, RunID: 6501, Name: "failed", Status: "completed", Conclusion: "failure"})
		s.SetChecks("acme/repo", "head-6501", CheckRun{ID: 6601, Name: "build", Status: "completed", Conclusion: "failure", AppID: 1, CheckSuiteID: 650, StartedAt: start, CompletedAt: start.Add(time.Minute)})
		s.Inject(Fault{
			Endpoint:      "POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs",
			Status:        http.StatusServiceUnavailable,
			Body:          `{"message":"rerun failed"}`,
			Headers:       map[string]string{"Retry-After": "5"},
			Times:         1,
			ApplyThenFail: true,
		})

		t1 := start.Add(3 * time.Minute)
		clk.Advance(3 * time.Minute)
		path := "/repos/acme/repo/actions/runs/6501/rerun-failed-jobs"
		resp, body := request(t, nil, http.MethodPost, s.URL()+path, nil)
		if resp.StatusCode != http.StatusServiceUnavailable || string(body) != `{"message":"rerun failed"}` {
			t.Fatalf("apply-then-fail status=%d body=%q", resp.StatusCode, body)
		}
		if got := resp.Header.Get("Retry-After"); got != "5" {
			t.Errorf("apply-then-fail Retry-After = %q, want 5", got)
		}
		requests := s.Requests()
		rec := requests[len(requests)-1]
		if rec.Method != http.MethodPost || rec.Route != "/repos/acme/repo/actions/runs/{run_id}/rerun-failed-jobs" ||
			rec.Status != http.StatusServiceUnavailable || !rec.Modelled {
			t.Errorf("apply-then-fail request record = %+v", rec)
		}
		runs, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?head_sha=head-6501")
		run := runsTestFindRun(t, runs.WorkflowRuns, 6501)
		if run.RunAttempt != 2 || run.Status != "queued" || run.Conclusion != nil ||
			run.RunStartedAt == nil || !run.RunStartedAt.Equal(t1) {
			t.Errorf("apply-then-fail run = %+v", run)
		}
		jobs, _, _ := runsTestFetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/6501/jobs")
		if job := runsTestFindJob(t, jobs.Jobs, 6511); job.Status != "queued" || job.Conclusion != nil {
			t.Errorf("apply-then-fail job = %+v", job)
		}
		checks, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/head-6501/check-runs")
		if check := checks.CheckRuns[0]; check.Status != "queued" || check.Conclusion != nil ||
			check.CompletedAt != nil || check.StartedAt == nil || !check.StartedAt.Equal(t1) {
			t.Errorf("apply-then-fail check = %+v", check)
		}
		if left := s.UnconsumedFaults(); len(left) != 0 {
			t.Errorf("unconsumed faults = %+v", left)
		}
	})

	t.Run("plain failure skips rerun", func(t *testing.T) {
		start := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
		clk := newTestClock(start)
		s := New(t, clk.Now)
		s.SetRepo("acme/repo", Repo{ID: 7, WriteEnabled: true})
		s.SetWorkflowRuns("acme/repo",
			WorkflowRun{ID: 6502, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure", HeadSHA: "head-6502", CheckSuiteID: 652, RunAttempt: 1, StartedAt: start, UpdatedAt: start.Add(time.Minute)},
		)
		s.SetJobs("acme/repo", 6502, Job{ID: 6521, RunID: 6502, Name: "failed", Status: "completed", Conclusion: "failure"})
		s.SetChecks("acme/repo", "head-6502", CheckRun{ID: 6621, Name: "build", Status: "completed", Conclusion: "failure", AppID: 1, CheckSuiteID: 652, StartedAt: start, CompletedAt: start.Add(time.Minute)})
		s.Inject(Fault{
			Endpoint: "POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs",
			Status:   http.StatusInternalServerError,
			Body:     `{"message":"plain"}`,
			Times:    1,
		})
		resp, body := request(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/actions/runs/6502/rerun-failed-jobs", nil)
		if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"message":"plain"}` {
			t.Fatalf("plain failure status=%d body=%q", resp.StatusCode, body)
		}
		runs, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?head_sha=head-6502")
		if run := runsTestFindRun(t, runs.WorkflowRuns, 6502); run.RunAttempt != 1 || run.Status != "completed" ||
			run.Conclusion == nil || *run.Conclusion != "failure" {
			t.Errorf("plain failure changed run = %+v", run)
		}
		jobs, _, _ := runsTestFetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/6502/jobs")
		if job := runsTestFindJob(t, jobs.Jobs, 6521); job.Status != "completed" || job.Conclusion == nil || *job.Conclusion != "failure" {
			t.Errorf("plain failure changed job = %+v", job)
		}
		checks, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/head-6502/check-runs")
		if check := checks.CheckRuns[0]; check.Status != "completed" || check.Conclusion == nil || *check.Conclusion != "failure" {
			t.Errorf("plain failure changed check = %+v", check)
		}
	})

	t.Run("cancel apply then fail via repository id", func(t *testing.T) {
		start := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
		clk := newTestClock(start)
		s := New(t, clk.Now)
		s.SetRepo("acme/repo", Repo{ID: 7, WriteEnabled: true})
		s.SetWorkflowRuns("acme/repo",
			WorkflowRun{ID: 7202, Name: "running", Event: "pull_request", Status: "in_progress", HeadSHA: "head-r", CheckSuiteID: 721, RunAttempt: 1, StartedAt: start, UpdatedAt: start},
		)
		s.SetJobs("acme/repo", 7202, Job{ID: 7302, RunID: 7202, Name: "running-job", Status: "in_progress", Labels: []string{}})
		s.Inject(Fault{
			Endpoint:      "POST /repos/{owner}/{repo}/actions/runs/{run_id}/cancel",
			Status:        http.StatusServiceUnavailable,
			Body:          `{"message":"cancel failed"}`,
			Headers:       map[string]string{"Retry-After": "3"},
			Times:         1,
			ApplyThenFail: true,
		})
		t1 := start.Add(time.Minute)
		clk.Advance(time.Minute)
		resp, body := request(t, nil, http.MethodPost, s.URL()+"/repositories/7/actions/runs/7202/cancel", nil)
		if resp.StatusCode != http.StatusServiceUnavailable || string(body) != `{"message":"cancel failed"}` {
			t.Fatalf("cancel apply-then-fail status=%d body=%q", resp.StatusCode, body)
		}
		if got := resp.Header.Get("Retry-After"); got != "3" {
			t.Errorf("cancel Retry-After = %q, want 3", got)
		}
		getResp, getBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runs/7202", nil)
		if getResp.StatusCode != http.StatusOK {
			t.Fatalf("GET cancelled run status = %d (body %s)", getResp.StatusCode, getBody)
		}
		var cancelledRun runsTestRun
		if err := json.Unmarshal(getBody, &cancelledRun); err != nil {
			t.Fatalf("decode cancelled run: %v (body %s)", err, getBody)
		}
		if cancelledRun.Status != "completed" ||
			cancelledRun.Conclusion == nil || *cancelledRun.Conclusion != "cancelled" ||
			cancelledRun.UpdatedAt == nil || !cancelledRun.UpdatedAt.Equal(t1) {
			t.Errorf("cancelled run = %+v", cancelledRun)
		}
		jobs, _, _ := runsTestFetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/7202/jobs")
		if job := runsTestFindJob(t, jobs.Jobs, 7302); job.Status != "completed" || job.Conclusion == nil || *job.Conclusion != "cancelled" {
			t.Errorf("cancelled job = %+v", job)
		}
		if left := s.UnconsumedFaults(); len(left) != 0 {
			t.Errorf("unconsumed faults = %+v", left)
		}

		s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/actions/runners", Status: http.StatusBadGateway})
		s.ClearFaults()
		if left := s.UnconsumedFaults(); len(left) != 0 {
			t.Errorf("faults after ClearFaults = %+v", left)
		}
	})
}

// TestWorkflowWriteGate checks that rerun and cancel stay unmodelled 501 for
// projects without writes enabled while enabled projects still handle them.
func TestWorkflowWriteGate(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	defer tb.runCleanups()
	s.SetRepo("acme/disabled", Repo{ID: 1})
	s.SetRepo("acme/enabled", Repo{ID: 2, WriteEnabled: true})
	for _, project := range []string{"acme/disabled", "acme/enabled"} {
		s.SetWorkflowRuns(project,
			WorkflowRun{ID: 1, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure", HeadSHA: "head", CheckSuiteID: 1, RunAttempt: 1},
		)
	}
	resp, body := request(t, nil, http.MethodPost, s.URL()+"/repos/acme/disabled/actions/runs/1/rerun-failed-jobs", nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("disabled rerun status = %d, want 501 (body %s)", resp.StatusCode, body)
	}
	resp, body = request(t, nil, http.MethodPost, s.URL()+"/repos/acme/disabled/actions/runs/1/cancel", nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("disabled cancel status = %d, want 501 (body %s)", resp.StatusCode, body)
	}
	runs, _, _ := runsTestFetchRuns(t, s.URL()+"/repos/acme/disabled/actions/runs?head_sha=head")
	if run := runsTestFindRun(t, runs.WorkflowRuns, 1); run.RunAttempt != 1 || run.Status != "completed" {
		t.Errorf("disabled write changed run = %+v", run)
	}
	resp, body = request(t, nil, http.MethodPost, s.URL()+"/repos/acme/enabled/actions/runs/1/rerun-failed-jobs", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("enabled rerun status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	reqs := s.Requests()
	if len(reqs) < 3 {
		t.Fatalf("recorded requests = %+v", reqs)
	}
	if reqs[0].Modelled || reqs[0].Route != "" || reqs[0].Status != http.StatusNotImplemented {
		t.Errorf("disabled rerun record = %+v", reqs[0])
	}
	if reqs[1].Modelled || reqs[1].Route != "" || reqs[1].Status != http.StatusNotImplemented {
		t.Errorf("disabled cancel record = %+v", reqs[1])
	}

	if tb.hasFailed() {
		t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report disabled writes")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	for _, want := range []string{
		"POST /repos/acme/disabled/actions/runs/1/rerun-failed-jobs",
		"POST /repos/acme/disabled/actions/runs/1/cancel",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("cleanup messages %q lack %q", joined, want)
		}
	}
}

// TestWorkflowInvalidQueries checks invalid query parameters on run, attempt,
// jobs, rerun, cancel and runners endpoints.
func TestWorkflowInvalidQueries(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		method string
		path   string
		want   string
	}{
		{"runs unknown", http.MethodGet, "/repos/acme/repo/actions/runs?state=open", "state"},
		{"runs empty head_sha", http.MethodGet, "/repos/acme/repo/actions/runs?head_sha=", "head_sha"},
		{"runs repeated head_sha", http.MethodGet, "/repos/acme/repo/actions/runs?head_sha=a&head_sha=b", "head_sha"},
		{"single run query", http.MethodGet, "/repos/acme/repo/actions/runs/1?tag=x", "tag"},
		{"attempt query", http.MethodGet, "/repos/acme/repo/actions/runs/1/attempts/1?tag=x", "tag"},
		{"jobs unknown", http.MethodGet, "/repos/acme/repo/actions/runs/1/jobs?run_id=1", "run_id"},
		{"rerun query", http.MethodPost, "/repos/acme/repo/actions/runs/1/rerun-failed-jobs?force=1", "force"},
		{"cancel query", http.MethodPost, "/repos/acme/repo/actions/runs/1/cancel?force=1", "force"},
		{"runners unknown", http.MethodGet, "/repos/acme/repo/actions/runners?status=online", "status"},
		{"logs unknown", http.MethodGet, "/repos/acme/repo/actions/jobs/1/logs/content?tag=x", "tag"},
		{"logs redirect unknown", http.MethodGet, "/repos/acme/repo/actions/jobs/1/logs?tag=x", "tag"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			s := New(tb, nil)
			defer tb.runCleanups()
			s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
			s.SetWorkflowRuns("acme/repo", WorkflowRun{ID: 1, Name: "ci", Status: "in_progress", CheckSuiteID: 1})
			s.SetJobLog("acme/repo", 1, "log")

			resp, body := request(t, nil, tc.method, s.URL()+tc.path, nil)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s %s status = %d, want 400 (body %s)", tc.method, tc.path, resp.StatusCode, body)
			}
			var got struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
				t.Errorf("%s %s body = %s, want error message", tc.method, tc.path, body)
			}
			if tb.hasFailed() {
				t.Errorf("failed before cleanup: %v", tb.messagesCopy())
			}
			tb.runCleanups()
			if !tb.hasFailed() {
				t.Errorf("%s %s did not fail at cleanup", tc.method, tc.path)
			}
			joined := strings.Join(tb.messagesCopy(), "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("failure message %q lacks %q", joined, tc.want)
			}
		})
	}
}

// TestLogsRedirectTruncationGoneAndIsolation checks job log redirects, text
// content, max_bytes and Range suffix truncation, empty and missing logs and
// project isolation.
func TestLogsRedirectTruncationGoneAndIsolation(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/other", Repo{ID: 2})
	logText := "alpha\nbeta\ngamma\ndelta\n"
	s.SetJobLog("acme/repo", 5001, logText)
	s.SetJobLog("acme/repo", 5002, "")
	s.SetJobLog("acme/other", 5001, "other log\n")

	logsPath := "/repos/acme/repo/actions/jobs/5001/logs"
	contentPath := "/repos/acme/repo/actions/jobs/5001/logs/content"

	resp, body := request(t, noRedirectClient(), http.MethodGet, s.URL()+logsPath, nil)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("logs status = %d, want 302 (body %q)", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Location"); got != contentPath {
		t.Errorf("logs Location = %q, want %q", got, contentPath)
	}
	if len(body) != 0 {
		t.Errorf("logs redirect body = %q, want empty", body)
	}

	followResp, err := (&http.Client{Timeout: 5 * time.Second}).Get(s.URL() + logsPath)
	if err != nil {
		t.Fatalf("follow logs redirect: %v", err)
	}
	followBody, err := io.ReadAll(followResp.Body)
	_ = followResp.Body.Close()
	if err != nil {
		t.Fatalf("read followed logs: %v", err)
	}
	if followResp.StatusCode != http.StatusOK || string(followBody) != logText {
		t.Fatalf("followed logs status=%d body=%q", followResp.StatusCode, followBody)
	}
	if followResp.Request.URL.Path != contentPath {
		t.Errorf("followed final path = %q, want %q", followResp.Request.URL.Path, contentPath)
	}

	contentResp, contentBody := request(t, nil, http.MethodGet, s.URL()+contentPath, nil)
	if contentResp.StatusCode != http.StatusOK || string(contentBody) != logText {
		t.Fatalf("content status=%d body=%q", contentResp.StatusCode, contentBody)
	}
	if got := contentResp.Header.Get("Content-Type"); got != "text/plain" {
		t.Errorf("content Content-Type = %q, want text/plain", got)
	}
	etag := contentResp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("content response has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, s.URL()+contentPath, map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional content = %d %q, want 304 empty", resp304.StatusCode, body304)
	}

	truncationCases := []struct {
		name   string
		path   string
		header map[string]string
		want   string
	}{
		{"max_bytes 6", contentPath + "?max_bytes=6", nil, runsTestTail(logText, 6)},
		{"max_bytes larger", contentPath + "?max_bytes=100", nil, logText},
		{"max_bytes zero", contentPath + "?max_bytes=0", nil, ""},
		{"max_bytes negative", contentPath + "?max_bytes=-3", nil, logText},
		{"max_bytes invalid", contentPath + "?max_bytes=abc", nil, logText},
		{"range suffix", contentPath, map[string]string{"Range": "bytes=-5"}, runsTestTail(logText, 5)},
		{"range suffix exact", contentPath, map[string]string{"Range": "bytes=-3"}, runsTestTail(logText, 3)},
		{"range larger", contentPath, map[string]string{"Range": "bytes=-999"}, logText},
		{"range unsupported", contentPath, map[string]string{"Range": "bytes=0-3"}, logText},
		{"max_bytes and range min", contentPath + "?max_bytes=10", map[string]string{"Range": "bytes=-4"}, runsTestTail(logText, 4)},
	}
	for _, tc := range truncationCases {
		t.Run("truncate/"+tc.name, func(t *testing.T) {
			caseResp, caseBody := request(t, nil, http.MethodGet, s.URL()+tc.path, tc.header)
			if caseResp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %q)", caseResp.StatusCode, caseBody)
			}
			if string(caseBody) != tc.want {
				t.Errorf("body = %q, want %q", caseBody, tc.want)
			}
		})
	}

	resp, _ = request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/acme/repo/actions/jobs/5001/logs?max_bytes=6", nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != contentPath+"?max_bytes=6" {
		t.Errorf("logs redirect with max_bytes = %d Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	followMaxResp, err := (&http.Client{Timeout: 5 * time.Second}).Get(s.URL() + logsPath + "?max_bytes=6")
	if err != nil {
		t.Fatalf("follow max_bytes redirect: %v", err)
	}
	followMaxBody, err := io.ReadAll(followMaxResp.Body)
	_ = followMaxResp.Body.Close()
	if err != nil || followMaxResp.StatusCode != http.StatusOK || string(followMaxBody) != runsTestTail(logText, 6) {
		t.Errorf("follow max_bytes = %d %q err %v", followMaxResp.StatusCode, followMaxBody, err)
	}

	resp, body = request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/acme/repo/actions/jobs/5002/logs", nil)
	if resp.StatusCode != http.StatusFound || len(body) != 0 {
		t.Errorf("empty log redirect = %d %q, want 302 empty", resp.StatusCode, body)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/jobs/5002/logs/content", nil)
	if resp.StatusCode != http.StatusOK || len(body) != 0 {
		t.Errorf("empty log content = %d %q, want 200 empty", resp.StatusCode, body)
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/other/actions/jobs/5001/logs/content", nil)
	if resp.StatusCode != http.StatusOK || string(body) != "other log\n" {
		t.Errorf("other project log = %d %q, want other log", resp.StatusCode, body)
	}

	for _, missing := range []string{
		"/repos/acme/repo/actions/jobs/9999/logs",
		"/repos/acme/repo/actions/jobs/9999/logs/content",
		"/repos/acme/repo/actions/jobs/not-a-number/logs",
		"/repos/acme/repo/actions/jobs/not-a-number/logs/content",
	} {
		resp, body := request(t, noRedirectClient(), http.MethodGet, s.URL()+missing, nil)
		if resp.StatusCode != http.StatusGone {
			t.Errorf("GET %s status = %d, want 410 (body %s)", missing, resp.StatusCode, body)
		}
		var errBody struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &errBody); err != nil || errBody.Message == "" {
			t.Errorf("GET %s 410 body = %s, want message", missing, body)
		}
	}
}

// TestRunnersListFieldsPaginationAndIsolation checks runner wire fields,
// cloning, pagination, conditionals, replacement, clearing and project
// isolation.
func TestRunnersListFieldsPaginationAndIsolation(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/other", Repo{ID: 2})
	runnersInput := []Runner{
		{ID: 1, Name: "self-hosted-1", Status: "online", Busy: false, Labels: []string{"self-hosted", "linux"}},
		{ID: 2, Name: "self-hosted-2", Status: "online", Busy: true, Labels: []string{"self-hosted", "gpu"}},
		{ID: 3, Name: "hosted-gh", Status: "offline", Busy: false, Labels: []string{"ubuntu-latest"}},
		{ID: 4, Name: "minimal", Status: "online", Labels: nil},
		{ID: 5, Name: "fifth", Status: "online", Busy: true, Labels: []string{"linux"}},
	}
	s.SetRunners("acme/repo", runnersInput...)
	runnersInput[0].Name = "mutated"
	runnersInput[0].Labels[0] = "mutated"
	s.SetRunners("acme/other", Runner{ID: 99, Name: "other", Status: "online"})

	page1, resp1 := runsTestFetchRunners(t, s.URL()+"/repos/acme/repo/actions/runners?per_page=2&page=1")
	if page1.TotalCount != 5 || len(page1.Runners) != 2 || page1.Runners[0].ID != 1 || page1.Runners[1].ID != 2 {
		t.Fatalf("runners page 1 = %+v", page1)
	}
	r1 := page1.Runners[0]
	if r1.Name != "self-hosted-1" || r1.Status != "online" || r1.Busy ||
		!reflect.DeepEqual(r1.Labels, []runsTestRunnerLabel{{Name: "self-hosted"}, {Name: "linux"}}) {
		t.Errorf("runner 1 = %+v", r1)
	}
	r2 := page1.Runners[1]
	if r2.Name != "self-hosted-2" || r2.Status != "online" || !r2.Busy ||
		!reflect.DeepEqual(r2.Labels, []runsTestRunnerLabel{{Name: "self-hosted"}, {Name: "gpu"}}) {
		t.Errorf("runner 2 = %+v", r2)
	}
	links := parseLinks(t, resp1.Header.Get("Link"))
	checkLink(t, links["next"], s.URL()+"/repos/acme/repo/actions/runners", map[string]string{
		"page": "2", "per_page": "2",
	})
	etag := resp1.Header.Get("ETag")
	if etag == "" {
		t.Fatal("runners response has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runners?per_page=2&page=1", map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional runners = %d %q, want 304 empty", resp304.StatusCode, body304)
	}

	page2, _ := runsTestFetchRunners(t, s.URL()+"/repos/acme/repo/actions/runners?per_page=2&page=2")
	if page2.TotalCount != 5 || len(page2.Runners) != 2 || page2.Runners[0].ID != 3 || page2.Runners[1].ID != 4 {
		t.Fatalf("runners page 2 = %+v", page2)
	}
	if r4 := page2.Runners[1]; r4.Name != "minimal" || r4.Labels == nil || len(r4.Labels) != 0 {
		t.Errorf("runner 4 empty labels = %+v", r4)
	}
	page3, _ := runsTestFetchRunners(t, s.URL()+"/repos/acme/repo/actions/runners?per_page=2&page=3")
	if page3.TotalCount != 5 || len(page3.Runners) != 1 || page3.Runners[0].ID != 5 || !page3.Runners[0].Busy {
		t.Fatalf("runners page 3 = %+v", page3)
	}

	other, _ := runsTestFetchRunners(t, s.URL()+"/repos/acme/other/actions/runners")
	if other.TotalCount != 1 || other.Runners[0].ID != 99 {
		t.Errorf("other project runners = %+v, want [99]", other)
	}

	s.SetRunners("acme/repo", Runner{ID: 9, Name: "changed", Status: "online", Busy: true, Labels: []string{"linux"}})
	_, changedResp := runsTestFetchRunners(t, s.URL()+"/repos/acme/repo/actions/runners")
	if changedResp.Header.Get("ETag") == etag {
		t.Errorf("runners ETag did not change after replacement")
	}
	s.SetRunners("acme/repo")
	empty, _ := runsTestFetchRunners(t, s.URL()+"/repos/acme/repo/actions/runners")
	if empty.TotalCount != 0 || empty.Runners == nil || len(empty.Runners) != 0 {
		t.Errorf("empty runners = %+v, want total 0 and []", empty)
	}
}
