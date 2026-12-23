package fakegithub

import (
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

type checkRunWire struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
	CheckSuite struct {
		ID int64 `json:"id"`
	} `json:"check_suite"`
	HeadSHA     string     `json:"head_sha"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	DetailsURL  string     `json:"details_url"`
	Output      struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

type checkRunsWire struct {
	TotalCount int            `json:"total_count"`
	CheckRuns  []checkRunWire `json:"check_runs"`
}

type statusWire struct {
	ID          int64     `json:"id"`
	Context     string    `json:"context"`
	State       string    `json:"state"`
	Description string    `json:"description"`
	TargetURL   string    `json:"target_url"`
	CreatedAt   time.Time `json:"created_at"`
}

type combinedWire struct {
	State      string       `json:"state"`
	SHA        string       `json:"sha"`
	TotalCount int          `json:"total_count"`
	Statuses   []statusWire `json:"statuses"`
}

func fetchCheckRuns(t *testing.T, rawURL string) (checkRunsWire, *http.Response, []byte) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", rawURL, resp.StatusCode, body)
	}
	return mustDecode[checkRunsWire](t, body), resp, body
}

func fetchCombined(t *testing.T, rawURL string) combinedWire {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", rawURL, resp.StatusCode, body)
	}
	return mustDecode[combinedWire](t, body)
}

func checkIDs(runs []checkRunWire) []int64 {
	out := make([]int64, len(runs))
	for i, run := range runs {
		out[i] = run.ID
	}
	return out
}

func TestChecksAndStatuses(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/other", Repo{ID: 2})
	branchSHA := "fedcba9876543210fedcba9876543210fedcba98"
	s.SetRepo("acme/branch", Repo{ID: 3, Remote: newTestBridge(map[string]string{"feature/topic": branchSHA, "release/one": "r-sha"})})

	head := "head-a"
	input := []CheckRun{
		{
			ID: 101, Name: "build", Status: "completed", Conclusion: "success", AppID: 11, CheckSuiteID: 501,
			StartedAt: start.Add(-10 * time.Minute), CompletedAt: start.Add(-8 * time.Minute),
			DetailsURL: "https://example.test/checks/101", Output: CheckRunOutput{Title: "Build", Summary: "all good"},
		},
		{
			ID: 102, Name: "build", Status: "completed", Conclusion: "failure", AppID: 22, CheckSuiteID: 502,
			StartedAt: start.Add(-5 * time.Minute),
		},
		{ID: 103, Name: "test", Status: "in_progress", AppID: 11, CheckSuiteID: 501, StartedAt: start.Add(-3 * time.Minute)},
		{ID: 104, Name: "build", Status: "completed", Conclusion: "success", AppID: 11, StartedAt: start.Add(-time.Minute)},
		{ID: 105, Name: "build", Status: "completed", Conclusion: "success", AppID: 11, StartedAt: start.Add(-time.Minute)},
	}
	s.SetChecks("acme/repo", head, input...)
	input[0].Name = "mutated"
	input[0].Output.Title = "mutated"
	s.SetChecks("acme/other", head, CheckRun{ID: 900, Name: "other", Status: "completed", Conclusion: "success"})
	s.SetChecks("acme/repo", "head-default", CheckRun{ID: 201, Name: "default", Status: "completed", Conclusion: "success"})

	all, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs")
	if all.TotalCount != 5 || !reflect.DeepEqual(checkIDs(all.CheckRuns), []int64{101, 102, 103, 104, 105}) {
		t.Fatalf("all runs = %+v", all)
	}
	r101 := all.CheckRuns[0]
	if r101.Name != "build" || r101.Conclusion == nil || *r101.Conclusion != "success" || r101.App.ID != 11 ||
		r101.CheckSuite.ID != 501 || r101.HeadSHA != head || r101.StartedAt == nil || !r101.StartedAt.Equal(start.Add(-10*time.Minute)) ||
		r101.CompletedAt == nil || !r101.CompletedAt.Equal(start.Add(-8*time.Minute)) ||
		r101.DetailsURL != "https://example.test/checks/101" || r101.Output.Title != "Build" || r101.Output.Summary != "all good" {
		t.Errorf("run 101 = %+v", r101)
	}
	if all.CheckRuns[2].Conclusion != nil || all.CheckRuns[2].CompletedAt != nil {
		t.Errorf("in-progress check = %+v, want nil conclusion/completed", all.CheckRuns[2])
	}
	defaults, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/repo/commits/head-default/check-runs")
	if len(defaults.CheckRuns) != 1 || defaults.CheckRuns[0].HeadSHA != "head-default" ||
		defaults.CheckRuns[0].StartedAt == nil || !defaults.CheckRuns[0].StartedAt.Equal(start) ||
		defaults.CheckRuns[0].CompletedAt == nil || !defaults.CheckRuns[0].CompletedAt.Equal(start) {
		t.Errorf("default head check = %+v", defaults)
	}
	other, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/other/commits/"+head+"/check-runs")
	if other.TotalCount != 1 || other.CheckRuns[0].ID != 900 {
		t.Errorf("other project check runs = %+v", other)
	}

	for _, tc := range []struct {
		query string
		want  []int64
	}{
		{"?check_name=build", []int64{101, 102, 104, 105}},
		{"?app_id=11", []int64{101, 103, 104, 105}},
		{"?check_name=build&app_id=11", []int64{101, 104, 105}},
		{"?check_name=test&app_id=22", []int64{}},
		{"?filter=latest", []int64{103, 105}},
		{"?check_name=build&filter=latest", []int64{105}},
		{"?app_id=22&filter=latest", []int64{102}},
	} {
		got, _, body := fetchCheckRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs"+tc.query)
		if got.TotalCount != len(tc.want) || !reflect.DeepEqual(checkIDs(got.CheckRuns), tc.want) {
			t.Errorf("%s = total %d ids %v, want %v body=%s", tc.query, got.TotalCount, checkIDs(got.CheckRuns), tc.want, body)
		}
		if len(tc.want) == 0 && !strings.Contains(string(body), `"check_runs":[]`) {
			t.Errorf("%s body = %s, want empty array", tc.query, body)
		}
	}

	pageURL := s.URL() + "/repos/acme/repo/commits/" + head + "/check-runs?check_name=build&per_page=2"
	page1, resp, _ := fetchCheckRuns(t, pageURL)
	if page1.TotalCount != 4 || !reflect.DeepEqual(checkIDs(page1.CheckRuns), []int64{101, 102}) {
		t.Errorf("page1 = %+v", page1)
	}
	checkLink(t, parseLinks(t, resp.Header.Get("Link"))["next"], s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs",
		map[string]string{"check_name": "build", "page": "2", "per_page": "2"})
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("check-runs response has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, pageURL, map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional check-runs = %d %q", resp304.StatusCode, body304)
	}
	page2, _, _ := fetchCheckRuns(t, pageURL+"&page=2")
	if !reflect.DeepEqual(checkIDs(page2.CheckRuns), []int64{104, 105}) {
		t.Errorf("page2 = %+v", page2)
	}
	clk.Advance(5 * time.Minute)
	s.CompleteCheck("acme/repo", head, 101, "neutral")
	after, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs")
	if got := after.CheckRuns[0]; got.Conclusion == nil || *got.Conclusion != "neutral" ||
		got.StartedAt == nil || !got.StartedAt.Equal(start.Add(-10*time.Minute)) ||
		got.CompletedAt == nil || !got.CompletedAt.Equal(start.Add(5*time.Minute)) {
		t.Errorf("completed check = %+v", got)
	}
	if !reflect.DeepEqual(after.CheckRuns[1], all.CheckRuns[1]) {
		t.Errorf("CompleteCheck changed another check: %+v vs %+v", after.CheckRuns[1], all.CheckRuns[1])
	}

	s.SetChecks("acme/branch", branchSHA, CheckRun{ID: 1, Name: "ci", Status: "completed", Conclusion: "success"})
	s.SetCommitStatuses("acme/branch", branchSHA, Status{Context: "ci", State: "success"})
	byBranch, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/branch/commits/feature/topic/check-runs")
	byEncoded, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/branch/commits/feature%2Ftopic/check-runs")
	bySHA, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/branch/commits/"+branchSHA+"/check-runs")
	missing, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/branch/commits/no-such-branch/check-runs")
	if !reflect.DeepEqual(checkIDs(byBranch.CheckRuns), []int64{1}) || !reflect.DeepEqual(checkIDs(byEncoded.CheckRuns), []int64{1}) ||
		!reflect.DeepEqual(checkIDs(bySHA.CheckRuns), []int64{1}) || missing.TotalCount != 0 {
		t.Errorf("ref resolution branch=%v encoded=%v sha=%v missing=%v", checkIDs(byBranch.CheckRuns), checkIDs(byEncoded.CheckRuns), checkIDs(bySHA.CheckRuns), missing)
	}
	combinedBranch := fetchCombined(t, s.URL()+"/repos/acme/branch/commits/feature/topic/status")
	if combinedBranch.State != "success" || combinedBranch.SHA != "feature/topic" || combinedBranch.TotalCount != 1 {
		t.Errorf("branch combined status = %+v", combinedBranch)
	}

	statusHead := "head-status"
	statusInput := []Status{
		{ID: 201, Context: "build", State: "success", Description: "built", TargetURL: "https://example.test/build", CreatedAt: start.Add(-4 * time.Minute)},
		{ID: 202, Context: "unit", State: "pending", Description: "running"},
		{ID: 203, Context: "e2e", State: "success", CreatedAt: start.Add(-2 * time.Minute)},
		{ID: 204, Context: "deploy", State: "failure", CreatedAt: start.Add(-time.Minute)},
		{ID: 205, Context: "audit", State: "error", CreatedAt: start.Add(-time.Minute)},
	}
	s.SetCommitStatuses("acme/repo", statusHead, statusInput...)
	statusInput[0].Context = "mutated"
	s.SetCommitStatuses("acme/other", statusHead, Status{ID: 999, Context: "other", State: "success"})
	combined := fetchCombined(t, s.URL()+"/repos/acme/repo/commits/"+statusHead+"/status")
	wantStatuses := []statusWire{
		{ID: 201, Context: "build", State: "success", Description: "built", TargetURL: "https://example.test/build", CreatedAt: start.Add(-4 * time.Minute)},
		{ID: 202, Context: "unit", State: "pending", Description: "running", CreatedAt: start.Add(5 * time.Minute)},
		{ID: 203, Context: "e2e", State: "success", CreatedAt: start.Add(-2 * time.Minute)},
		{ID: 204, Context: "deploy", State: "failure", CreatedAt: start.Add(-time.Minute)},
		{ID: 205, Context: "audit", State: "error", CreatedAt: start.Add(-time.Minute)},
	}
	if combined.State != "failure" || combined.TotalCount != 5 || combined.SHA != statusHead || !reflect.DeepEqual(combined.Statuses, wantStatuses) {
		t.Errorf("combined statuses = %+v, want %+v", combined, wantStatuses)
	}
	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/commits/"+statusHead+"/statuses", nil)
	if list := mustDecode[[]statusWire](t, body); resp.StatusCode != http.StatusOK || !reflect.DeepEqual(list, wantStatuses) {
		t.Errorf("statuses list status=%d list=%+v", resp.StatusCode, list)
	}
	for _, tc := range []struct {
		head     string
		statuses []Status
		want     string
	}{
		{"head-success", []Status{{Context: "a", State: "success"}, {Context: "b", State: "success"}}, "success"},
		{"head-pending", []Status{{Context: "a", State: "success"}, {Context: "b", State: "pending"}}, "pending"},
		{"head-none", []Status{}, "pending"},
		{"head-error", []Status{{Context: "a", State: "error"}}, "failure"},
	} {
		s.SetCommitStatuses("acme/repo", tc.head, tc.statuses...)
		got := fetchCombined(t, s.URL()+"/repos/acme/repo/commits/"+tc.head+"/status")
		if got.State != tc.want || got.TotalCount != len(tc.statuses) || len(got.Statuses) != len(tc.statuses) {
			t.Errorf("%s = %+v, want state %s", tc.head, got, tc.want)
		}
		if len(tc.statuses) == 0 && got.Statuses == nil {
			t.Errorf("%s statuses decoded null", tc.head)
		}
	}
	pageStatusURL := s.URL() + "/repos/acme/repo/commits/" + statusHead + "/status?per_page=2"
	resp, body = request(t, nil, http.MethodGet, pageStatusURL, nil)
	pageCombined := mustDecode[combinedWire](t, body)
	if resp.StatusCode != http.StatusOK || pageCombined.TotalCount != 5 || len(pageCombined.Statuses) != 2 || pageCombined.Statuses[0].ID != 201 {
		t.Errorf("combined page = %+v", pageCombined)
	}
	checkLink(t, parseLinks(t, resp.Header.Get("Link"))["next"], s.URL()+"/repos/acme/repo/commits/"+statusHead+"/status",
		map[string]string{"page": "2", "per_page": "2"})
	if etag := resp.Header.Get("ETag"); etag == "" {
		t.Error("combined status response has no ETag")
	} else if r304, _ := request(t, nil, http.MethodGet, pageStatusURL, map[string]string{"If-None-Match": etag}); r304.StatusCode != http.StatusNotModified {
		t.Errorf("conditional combined status = %d", r304.StatusCode)
	}
	if other := fetchCombined(t, s.URL()+"/repos/acme/other/commits/"+statusHead+"/status"); other.TotalCount != 1 || other.Statuses[0].Context != "other" {
		t.Errorf("other combined status = %+v", other)
	}
	if unknown := fetchCombined(t, s.URL()+"/repos/acme/repo/commits/none/status"); unknown.State != "pending" || unknown.TotalCount != 0 || unknown.Statuses == nil {
		t.Errorf("unknown combined status = %+v", unknown)
	}

	tb := newRecordingTB(t)
	bad := New(tb, nil)
	bad.SetRepo("acme/repo", Repo{ID: 1})
	for _, tc := range []struct{ path, want string }{
		{"/repos/acme/repo/commits/head/check-runs?tag=x", "tag"},
		{"/repos/acme/repo/commits/head/check-runs?check_name=", "check_name"},
		{"/repos/acme/repo/commits/head/check-runs?app_id=abc", "app_id"},
		{"/repos/acme/repo/commits/head/check-runs?filter=all", "all"},
		{"/repos/acme/repo/commits/head/check-runs?check_name=a&check_name=b", "check_name"},
		{"/repos/acme/repo/commits/head/status?tag=x", "tag"},
		{"/repos/acme/repo/commits/head/statuses?tag=x", "tag"},
	} {
		resp, body := request(t, nil, http.MethodGet, bad.URL()+tc.path, nil)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), tc.want) {
			t.Errorf("GET %s status=%d body=%s, want 400 mentioning %s", tc.path, resp.StatusCode, body, tc.want)
		}
	}
	tb.runCleanups()
	if !tb.hasFailed() || !strings.Contains(strings.Join(tb.messagesCopy(), "\n"), "unsupported query parameter") {
		t.Errorf("invalid query cleanup = %v", tb.messagesCopy())
	}
}

type workflowRunWire struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	HeadBranch   *string    `json:"head_branch"`
	HeadSHA      string     `json:"head_sha"`
	Event        string     `json:"event"`
	Status       string     `json:"status"`
	Conclusion   *string    `json:"conclusion"`
	CheckSuiteID int64      `json:"check_suite_id"`
	RunAttempt   int        `json:"run_attempt"`
	CreatedAt    *time.Time `json:"created_at"`
	RunStartedAt *time.Time `json:"run_started_at"`
	UpdatedAt    *time.Time `json:"updated_at"`
	HTMLURL      string     `json:"html_url"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
}

type workflowRunsWire struct {
	TotalCount   int               `json:"total_count"`
	WorkflowRuns []workflowRunWire `json:"workflow_runs"`
}

type jobWire struct {
	ID         int64    `json:"id"`
	RunID      int64    `json:"run_id"`
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	Conclusion *string  `json:"conclusion"`
	Labels     []string `json:"labels"`
	Steps      []struct {
		Name       string  `json:"name"`
		Status     string  `json:"status"`
		Conclusion *string `json:"conclusion"`
	} `json:"steps"`
	HTMLURL     string     `json:"html_url"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

type jobsWire struct {
	TotalCount int       `json:"total_count"`
	Jobs       []jobWire `json:"jobs"`
}

func fetchRuns(t *testing.T, rawURL string) (workflowRunsWire, *http.Response, []byte) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", rawURL, resp.StatusCode, body)
	}
	return mustDecode[workflowRunsWire](t, body), resp, body
}

func fetchJobs(t *testing.T, rawURL string) jobsWire {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", rawURL, resp.StatusCode, body)
	}
	return mustDecode[jobsWire](t, body)
}

func runIDs(runs []workflowRunWire) []int64 {
	out := make([]int64, len(runs))
	for i, run := range runs {
		out[i] = run.ID
	}
	return out
}

func findRun(t *testing.T, runs []workflowRunWire, id int64) workflowRunWire {
	t.Helper()
	for _, run := range runs {
		if run.ID == id {
			return run
		}
	}
	t.Fatalf("run %d not found in %+v", id, runs)
	return workflowRunWire{}
}

func TestWorkflowRunsAndJobs(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1, DefaultBranch: "main", WriteEnabled: true})
	s.SetRepo("acme/other", Repo{ID: 2})
	s.SetWorkflowRuns("acme/other", WorkflowRun{ID: 2000, Name: "other", Event: "push", Status: "completed", HeadSHA: "other"})
	input := []WorkflowRun{
		{
			ID: 1001, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: "head-a",
			HeadBranch: "train/main/seg-1", CheckSuiteID: 501, RunAttempt: 2,
			CreatedAt: start, StartedAt: start.Add(-10 * time.Minute), UpdatedAt: start.Add(-5 * time.Minute),
			URL: "https://example.test/runs/1001", PullRequests: []int{12, 13},
		},
		{
			ID: 1002, Name: "ci", Event: "push", Status: "completed", Conclusion: "success", HeadSHA: "head-b", Branch: "main",
			CheckSuiteID: 502, RunAttempt: 1, URL: "https://example.test/runs/1002",
		},
		{ID: 1003, Name: "nightly", Event: "schedule", Status: "in_progress", HeadSHA: "head-a", CheckSuiteID: 503, RunAttempt: 1},
		{ID: 1004, Name: "ci", Event: "pull_request", Status: "queued", HeadSHA: "head-a", HeadBranch: "feature", CheckSuiteID: 504, RunAttempt: 1},
	}
	s.SetWorkflowRuns("acme/repo", input...)
	input[0].Name = "mutated"
	input[0].PullRequests[0] = 999

	all, _, raw := fetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs")
	if all.TotalCount != 4 || !reflect.DeepEqual(runIDs(all.WorkflowRuns), []int64{1004, 1003, 1002, 1001}) {
		t.Fatalf("all runs = %+v", all)
	}
	if r := findRun(t, all.WorkflowRuns, 1001); r.Name != "ci" || r.Event != "pull_request" || r.Status != "completed" ||
		r.Conclusion == nil || *r.Conclusion != "failure" || r.HeadSHA != "head-a" || r.CheckSuiteID != 501 || r.RunAttempt != 2 ||
		r.HeadBranch == nil || *r.HeadBranch != "train/main/seg-1" || r.HTMLURL != "https://example.test/runs/1001" ||
		len(r.PullRequests) != 2 || r.PullRequests[0].Number != 12 || r.CreatedAt == nil || !r.CreatedAt.Equal(start) ||
		r.RunStartedAt == nil || !r.RunStartedAt.Equal(start.Add(-10*time.Minute)) || r.UpdatedAt == nil || !r.UpdatedAt.Equal(start.Add(-5*time.Minute)) {
		t.Errorf("run 1001 = %+v", r)
	}
	if r := findRun(t, all.WorkflowRuns, 1002); r.HeadBranch == nil || *r.HeadBranch != "main" || r.PullRequests == nil {
		t.Errorf("run 1002 = %+v", r)
	}
	if r := findRun(t, all.WorkflowRuns, 1003); r.HeadBranch != nil || r.Conclusion != nil || !strings.Contains(string(raw), `"head_branch":null`) {
		t.Errorf("run 1003 = %+v raw=%s", r, raw)
	}
	for _, tc := range []struct {
		query string
		want  []int64
	}{
		{"?head_sha=head-a", []int64{1004, 1003, 1001}},
		{"?event=pull_request", []int64{1004, 1001}},
		{"?status=completed", []int64{1002, 1001}},
		{"?status=in_progress", []int64{1003}},
		{"?status=queued", []int64{1004}},
		{"?head_sha=head-a&event=pull_request&status=queued", []int64{1004}},
		{"?branch=main", []int64{1002}},
		{"?head_sha=none", []int64{}},
	} {
		got, _, body := fetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs"+tc.query)
		if got.TotalCount != len(tc.want) || !reflect.DeepEqual(runIDs(got.WorkflowRuns), tc.want) {
			t.Errorf("%s = %+v want %v", tc.query, got, tc.want)
		}
		if len(tc.want) == 0 && !strings.Contains(string(body), `"workflow_runs":[]`) {
			t.Errorf("%s body = %s, want empty array", tc.query, body)
		}
	}
	pageURL := s.URL() + "/repos/acme/repo/actions/runs?event=pull_request&per_page=1"
	page1, resp, _ := fetchRuns(t, pageURL)
	if page1.TotalCount != 2 || !reflect.DeepEqual(runIDs(page1.WorkflowRuns), []int64{1004}) {
		t.Errorf("page1 = %+v", page1)
	}
	checkLink(t, parseLinks(t, resp.Header.Get("Link"))["next"], s.URL()+"/repos/acme/repo/actions/runs",
		map[string]string{"event": "pull_request", "page": "2", "per_page": "1"})
	if etag := resp.Header.Get("ETag"); etag == "" {
		t.Error("runs response has no ETag")
	} else if r304, _ := request(t, nil, http.MethodGet, pageURL, map[string]string{"If-None-Match": etag}); r304.StatusCode != http.StatusNotModified {
		t.Errorf("conditional runs = %d", r304.StatusCode)
	}
	page2, _, _ := fetchRuns(t, pageURL+"&page=2")
	if !reflect.DeepEqual(runIDs(page2.WorkflowRuns), []int64{1001}) {
		t.Errorf("page2 = %+v", page2)
	}
	if other, _, _ := fetchRuns(t, s.URL()+"/repos/acme/other/actions/runs"); other.TotalCount != 1 || other.WorkflowRuns[0].ID != 2000 {
		t.Errorf("other runs = %+v", other)
	}

	runPath := s.URL() + "/repos/acme/repo/actions/runs/1001"
	resp, body := request(t, nil, http.MethodGet, runPath, nil)
	single := mustDecode[workflowRunWire](t, body)
	if resp.StatusCode != http.StatusOK || single.ID != 1001 || single.RunAttempt != 2 || single.CheckSuiteID != 501 {
		t.Errorf("single run status=%d got=%+v", resp.StatusCode, single)
	}
	if etag := resp.Header.Get("ETag"); etag == "" {
		t.Error("single run has no ETag")
	} else if r304, _ := request(t, nil, http.MethodGet, runPath, map[string]string{"If-None-Match": etag}); r304.StatusCode != http.StatusNotModified {
		t.Errorf("conditional single run = %d", r304.StatusCode)
	}

	s.SetJobs("acme/repo", 1001,
		Job{
			ID: 4101, Name: "unit", Status: "completed", Conclusion: "failure", Labels: []string{"self-hosted", "linux"},
			Steps: []Step{{Name: "checkout", Status: "completed", Conclusion: "success"}, {Name: "test", Status: "completed", Conclusion: "failure"}},
			URL:   "https://example.test/jobs/4101", StartedAt: start, CompletedAt: start.Add(time.Minute),
		},
		Job{ID: 4102, RunID: 1001, Name: "lint", Status: "completed", Conclusion: "success", Labels: []string{}, Steps: []Step{}, URL: "https://example.test/jobs/4102"},
		Job{ID: 4103, Name: "e2e", Status: "queued"},
	)
	jobs := fetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/1001/jobs")
	if jobs.TotalCount != 3 || len(jobs.Jobs) != 3 || jobs.Jobs[0].ID != 4101 || jobs.Jobs[0].RunID != 1001 ||
		jobs.Jobs[0].HTMLURL != "https://example.test/jobs/4101" || len(jobs.Jobs[0].Steps) != 2 ||
		jobs.Jobs[0].Steps[1].Conclusion == nil || *jobs.Jobs[0].Steps[1].Conclusion != "failure" ||
		!reflect.DeepEqual(jobs.Jobs[0].Labels, []string{"self-hosted", "linux"}) ||
		jobs.Jobs[1].RunID != 1001 || jobs.Jobs[2].Conclusion != nil {
		t.Errorf("jobs = %+v", jobs)
	}
	jobsPage, respPage, _ := func() (jobsWire, *http.Response, []byte) {
		jobsResp, jobsRaw := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runs/1001/jobs?per_page=2&page=1", nil)
		return mustDecode[jobsWire](t, jobsRaw), jobsResp, jobsRaw
	}()
	if jobsPage.TotalCount != 3 || len(jobsPage.Jobs) != 2 || len(jobsPage.Jobs[0].Labels) != 2 {
		t.Errorf("jobs page = %+v", jobsPage)
	}
	checkLink(t, parseLinks(t, respPage.Header.Get("Link"))["next"], s.URL()+"/repos/acme/repo/actions/runs/1001/jobs",
		map[string]string{"page": "2", "per_page": "2"})
	if notFound, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runs/999/jobs", nil); notFound.StatusCode != http.StatusNotFound {
		t.Errorf("missing jobs status = %d, want 404", notFound.StatusCode)
	}

	s.SetInProgressJobs("acme/repo", 2)
	synth, _, _ := fetchRuns(t, s.URL()+"/repos/acme/repo/actions/runs?status=in_progress")
	if synth.TotalCount != 2 || len(synth.WorkflowRuns) != 2 {
		t.Fatalf("synthetic in-progress runs = %+v", synth)
	}
	var synthetic workflowRunWire
	for _, run := range synth.WorkflowRuns {
		if run.Name == "in-progress" {
			synthetic = run
		}
	}
	if synthetic.ID == 0 {
		t.Fatalf("synthetic in-progress run missing: %+v", synth.WorkflowRuns)
	}
	runID := synthetic.ID
	synthJobs := fetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/"+itoa(runID)+"/jobs")
	if synthJobs.TotalCount != 2 || synthJobs.Jobs[0].Name != "in-progress-1" || synthJobs.Jobs[1].Status != "in_progress" {
		t.Errorf("synthetic jobs = %+v", synthJobs)
	}
	s.SetInProgressJobs("acme/repo", 0)
	if clearedResp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runs/"+itoa(runID), nil); clearedResp.StatusCode != http.StatusNotFound {
		t.Errorf("cleared synthetic run status = %d, want 404", clearedResp.StatusCode)
	}

	clk.Advance(10 * time.Minute)
	resp, body = request(t, nil, http.MethodPost, runPath+"/rerun-failed-jobs", nil)
	if resp.StatusCode != http.StatusCreated || len(body) != 0 {
		t.Fatalf("rerun status=%d body=%q", resp.StatusCode, body)
	}
	saved := fetchSingleRun(t, runPath+"/attempts/2")
	if saved.RunAttempt != 2 || saved.Conclusion == nil || *saved.Conclusion != "failure" || saved.UpdatedAt == nil || !saved.UpdatedAt.Equal(start.Add(-5*time.Minute)) {
		t.Errorf("saved attempt 2 = %+v", saved)
	}
	attempt3 := fetchSingleRun(t, runPath+"/attempts/3")
	if attempt3.RunAttempt != 3 || attempt3.Status != "queued" || attempt3.Conclusion != nil ||
		attempt3.RunStartedAt == nil || !attempt3.RunStartedAt.Equal(start.Add(10*time.Minute)) {
		t.Errorf("attempt 3 = %+v", attempt3)
	}
	afterJobs := fetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/1001/jobs")
	if j := afterJobs.Jobs[0]; j.Status != "queued" || j.Conclusion != nil {
		t.Errorf("rerun failed job = %+v", j)
	}
	if j := afterJobs.Jobs[1]; j.Status != "completed" || j.Conclusion == nil || *j.Conclusion != "success" {
		t.Errorf("rerun changed successful job = %+v", j)
	}
	if missingResp, _ := request(t, nil, http.MethodGet, runPath+"/attempts/4", nil); missingResp.StatusCode != http.StatusNotFound {
		t.Errorf("missing attempt status = %d, want 404", missingResp.StatusCode)
	}

	cancelPath := s.URL() + "/repos/acme/repo/actions/runs"
	s.SetWorkflowRuns("acme/repo", WorkflowRun{ID: 3001, Name: "c", Event: "push", Status: "in_progress", HeadSHA: "h", CheckSuiteID: 1, RunAttempt: 1},
		WorkflowRun{ID: 3002, Name: "done", Event: "push", Status: "completed", Conclusion: "success", HeadSHA: "h2", CheckSuiteID: 2, RunAttempt: 1})
	s.SetJobs("acme/repo", 3001, Job{ID: 1, Name: "active", Status: "in_progress"}, Job{ID: 2, Name: "waiting", Status: "queued"})
	resp, _ = request(t, nil, http.MethodPost, cancelPath+"/3001/cancel", nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("cancel status = %d, want 202", resp.StatusCode)
	}
	cancelledRun := fetchSingleRun(t, cancelPath+"/3001")
	if cancelledRun.Status != "completed" || cancelledRun.Conclusion == nil || *cancelledRun.Conclusion != "cancelled" {
		t.Errorf("cancelled run = %+v", cancelledRun)
	}
	if jobs := fetchJobs(t, cancelPath+"/3001/jobs"); jobs.Jobs[0].Status != "completed" || jobs.Jobs[0].Conclusion == nil ||
		*jobs.Jobs[0].Conclusion != "cancelled" || jobs.Jobs[1].Status != "queued" {
		t.Errorf("cancelled jobs = %+v", jobs)
	}
	if resp, _ := request(t, nil, http.MethodPost, cancelPath+"/3002/cancel", nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("cancel completed status = %d, want 409", resp.StatusCode)
	}

	tb := newRecordingTB(t)
	bad := New(tb, nil)
	bad.SetRepo("acme/repo", Repo{ID: 1})
	for _, path := range []string{
		"/repos/acme/repo/actions/runs?branch=",
		"/repos/acme/repo/actions/runs?event=",
		"/repos/acme/repo/actions/runs?head_sha=",
		"/repos/acme/repo/actions/runs?status=",
		"/repos/acme/repo/actions/runs?tag=x",
		"/repos/acme/repo/actions/runs/1/jobs?filter=all",
		"/repos/acme/repo/actions/jobs/1/logs?tag=x",
		"/repos/acme/repo/actions/jobs/1/logs/content?tag=x",
		"/repos/acme/repo/actions/runners?tag=x",
	} {
		resp, body := request(t, nil, http.MethodGet, bad.URL()+path, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s status=%d body=%s, want 400", path, resp.StatusCode, body)
		}
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Error("invalid workflow queries did not report cleanup failures")
	}
}

// TestWorkflowRerunAttemptHistory checks that rerun-failed-jobs keeps the old
// attempt's run and jobs readable while the current attempt gets the requeued
// jobs.
func TestWorkflowRerunAttemptHistory(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 5, 7, 8, 9, 10, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 9, WriteEnabled: true})

	started := start
	completed := start.Add(2 * time.Minute)
	s.SetRun("acme/repo", WorkflowRun{
		ID: 20, Name: "CI", Status: "completed", Conclusion: "failure", Attempt: 1,
		CreatedAt: start, StartedAt: started, UpdatedAt: completed,
		Jobs: []Job{
			{ID: 101, Name: "build", Status: "completed", Conclusion: "failure", StartedAt: started, CompletedAt: completed},
			{ID: 102, Name: "unit", Status: "completed", Conclusion: "failure", StartedAt: started, CompletedAt: completed},
			{ID: 103, Name: "lint", Status: "completed", Conclusion: "success", StartedAt: started, CompletedAt: completed},
		},
	})

	rerunAt := clk.Advance(10 * time.Minute)
	runPath := s.URL() + "/repos/acme/repo/actions/runs/20"
	resp, body := request(t, nil, http.MethodPost, runPath+"/rerun-failed-jobs", nil)
	if resp.StatusCode != http.StatusCreated || len(body) != 0 {
		t.Fatalf("rerun status = %d body = %q, want 201 empty", resp.StatusCode, body)
	}

	saved := fetchSingleRun(t, runPath+"/attempts/1")
	if saved.RunAttempt != 1 || saved.Status != "completed" || saved.Conclusion == nil || *saved.Conclusion != "failure" ||
		saved.UpdatedAt == nil || !saved.UpdatedAt.Equal(completed) {
		t.Errorf("saved attempt 1 = %+v", saved)
	}
	oldJobs := fetchJobs(t, runPath+"/attempts/1/jobs")
	if oldJobs.TotalCount != 3 || len(oldJobs.Jobs) != 3 {
		t.Fatalf("attempt 1 jobs = total %d len %d, want 3", oldJobs.TotalCount, len(oldJobs.Jobs))
	}
	if oldJobs.Jobs[0].Name != "build" || oldJobs.Jobs[0].Status != "completed" ||
		oldJobs.Jobs[0].Conclusion == nil || *oldJobs.Jobs[0].Conclusion != "failure" ||
		oldJobs.Jobs[1].Name != "unit" || oldJobs.Jobs[1].Conclusion == nil || *oldJobs.Jobs[1].Conclusion != "failure" ||
		oldJobs.Jobs[2].Name != "lint" || oldJobs.Jobs[2].Conclusion == nil || *oldJobs.Jobs[2].Conclusion != "success" {
		t.Errorf("attempt 1 jobs were changed by rerun: %+v", oldJobs.Jobs)
	}
	if oldJobs.Jobs[0].StartedAt == nil || !oldJobs.Jobs[0].StartedAt.Equal(started) ||
		oldJobs.Jobs[0].CompletedAt == nil || !oldJobs.Jobs[0].CompletedAt.Equal(completed) {
		t.Errorf("attempt 1 job times = %v, %v; want %v, %v", oldJobs.Jobs[0].StartedAt, oldJobs.Jobs[0].CompletedAt, started, completed)
	}

	current := fetchSingleRun(t, runPath+"/attempts/2")
	latestRun := fetchSingleRun(t, runPath)
	if current.RunAttempt != 2 || current.Status != "queued" || current.Conclusion != nil ||
		current.RunStartedAt == nil || !current.RunStartedAt.Equal(rerunAt) ||
		current.RunAttempt != latestRun.RunAttempt || current.Status != latestRun.Status {
		t.Errorf("current attempt 2 = %+v, latest run = %+v", current, latestRun)
	}
	currentJobs := fetchJobs(t, runPath+"/jobs")
	attempt2Jobs := fetchJobs(t, runPath+"/attempts/2/jobs")
	filterLatest := fetchJobs(t, runPath+"/jobs?filter=latest")
	for _, got := range []jobsWire{attempt2Jobs, filterLatest} {
		if got.TotalCount != currentJobs.TotalCount || len(got.Jobs) != len(currentJobs.Jobs) {
			t.Errorf("current attempt jobs = %+v, want %+v", got, currentJobs)
		}
	}
	if currentJobs.TotalCount != 3 || currentJobs.Jobs[0].Status != "queued" || currentJobs.Jobs[0].Conclusion != nil ||
		currentJobs.Jobs[0].StartedAt == nil || !currentJobs.Jobs[0].StartedAt.Equal(rerunAt) || currentJobs.Jobs[0].CompletedAt != nil ||
		currentJobs.Jobs[1].Status != "queued" || currentJobs.Jobs[1].Conclusion != nil ||
		currentJobs.Jobs[2].Status != "completed" || currentJobs.Jobs[2].Conclusion == nil || *currentJobs.Jobs[2].Conclusion != "success" ||
		currentJobs.Jobs[2].CompletedAt == nil || !currentJobs.Jobs[2].CompletedAt.Equal(completed) {
		t.Errorf("current attempt jobs = %+v", currentJobs.Jobs)
	}

	byID := fetchJobs(t, s.URL()+"/repositories/9/actions/runs/20/attempts/1/jobs")
	if byID.TotalCount != 3 || byID.Jobs[0].Name != "build" || byID.Jobs[0].Conclusion == nil || *byID.Jobs[0].Conclusion != "failure" {
		t.Errorf("by-id attempt 1 jobs = %+v", byID)
	}
	if resp, _ := request(t, nil, http.MethodGet, runPath+"/attempts/3", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing attempt 3 status = %d, want 404", resp.StatusCode)
	}
	if resp, _ := request(t, nil, http.MethodGet, runPath+"/attempts/3/jobs", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing attempt 3 jobs status = %d, want 404", resp.StatusCode)
	}
}

// TestWorkflowRerunAttemptSetters checks SetRunAttempt and SetAttemptJobs for
// saved and current attempts, zero run IDs and invalid calls.
func TestWorkflowRerunAttemptSetters(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 5, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 7})

	t0 := start
	t1 := start.Add(10 * time.Minute)
	s.SetRun("acme/repo", WorkflowRun{
		ID: 20, Name: "CI", Status: "completed", Conclusion: "failure", Attempt: 2,
		CreatedAt: t0, StartedAt: t0, UpdatedAt: t0.Add(2 * time.Minute),
		Jobs: []Job{{ID: 201, Name: "current", Status: "completed", Conclusion: "failure"}},
	})
	s.SetRunAttempt("acme/repo", 20, 1, WorkflowRun{
		Name: "CI", Status: "completed", Conclusion: "failure", Attempt: 1,
		CreatedAt: t0, StartedAt: t0, UpdatedAt: t0.Add(time.Minute),
	}, Job{ID: 101, Name: "old", Status: "completed", Conclusion: "failure"})

	runPath := s.URL() + "/repos/acme/repo/actions/runs/20"
	saved := fetchSingleRun(t, runPath+"/attempts/1")
	if saved.ID != 20 || saved.RunAttempt != 1 || saved.Status != "completed" || saved.Conclusion == nil || *saved.Conclusion != "failure" {
		t.Errorf("saved attempt 1 = %+v", saved)
	}
	oldJobs := fetchJobs(t, runPath+"/attempts/1/jobs")
	if oldJobs.TotalCount != 1 || oldJobs.Jobs[0].Name != "old" {
		t.Errorf("saved attempt 1 jobs = %+v", oldJobs)
	}
	if latest := fetchSingleRun(t, runPath); latest.RunAttempt != 2 || latest.Status != "completed" || latest.Conclusion == nil || *latest.Conclusion != "failure" {
		t.Errorf("current run after saving attempt 1 = %+v", latest)
	}
	if currentJobs := fetchJobs(t, runPath+"/jobs"); currentJobs.TotalCount != 1 || currentJobs.Jobs[0].Name != "current" {
		t.Errorf("current jobs after saving attempt 1 = %+v", currentJobs)
	}

	s.SetAttemptJobs("acme/repo", 20, 1,
		Job{ID: 102, Name: "replacement-a", Status: "completed", Conclusion: "success"},
		Job{ID: 103, Name: "replacement-b", Status: "completed", Conclusion: "skipped"},
	)
	replaced := fetchJobs(t, runPath+"/attempts/1/jobs")
	if replaced.TotalCount != 2 || replaced.Jobs[0].Name != "replacement-a" || replaced.Jobs[1].Name != "replacement-b" {
		t.Errorf("replaced attempt 1 jobs = %+v", replaced)
	}
	if currentJobs := fetchJobs(t, runPath+"/jobs"); currentJobs.TotalCount != 1 || currentJobs.Jobs[0].Name != "current" {
		t.Errorf("replacing attempt 1 jobs changed current jobs: %+v", currentJobs)
	}
	if saved := fetchSingleRun(t, runPath+"/attempts/1"); saved.RunAttempt != 1 {
		t.Errorf("replacing attempt 1 jobs changed saved run: %+v", saved)
	}

	s.SetAttemptJobs("acme/repo", 20, 2, Job{ID: 202, Name: "synced", Status: "queued"})
	for _, path := range []string{"/jobs", "/attempts/2/jobs"} {
		got := fetchJobs(t, runPath+path)
		if got.TotalCount != 1 || got.Jobs[0].Name != "synced" || got.Jobs[0].Status != "queued" {
			t.Errorf("%s after syncing current attempt jobs = %+v", path, got)
		}
	}
	if latest := fetchSingleRun(t, runPath); latest.RunAttempt != 2 || latest.Status != "completed" {
		t.Errorf("syncing current jobs changed current run: %+v", latest)
	}

	s.SetRunAttempt("acme/repo", 20, 2, WorkflowRun{
		ID: 20, Name: "CI", Status: "in_progress", Attempt: 2,
		CreatedAt: t0, StartedAt: t1, UpdatedAt: t1,
	}, Job{ID: 203, Name: "updated-current", Status: "in_progress"})
	current := fetchSingleRun(t, runPath)
	if current.RunAttempt != 2 || current.Status != "in_progress" || current.Conclusion != nil ||
		current.RunStartedAt == nil || !current.RunStartedAt.Equal(t1) || current.UpdatedAt == nil || !current.UpdatedAt.Equal(t1) {
		t.Errorf("current run after SetRunAttempt = %+v", current)
	}
	if currentJobs := fetchJobs(t, runPath+"/jobs"); currentJobs.TotalCount != 1 || currentJobs.Jobs[0].Name != "updated-current" {
		t.Errorf("current jobs after SetRunAttempt = %+v", currentJobs)
	}
	if attemptJobs := fetchJobs(t, runPath+"/attempts/2/jobs"); attemptJobs.TotalCount != 1 || attemptJobs.Jobs[0].Name != "updated-current" {
		t.Errorf("attempt 2 jobs after SetRunAttempt = %+v", attemptJobs)
	}
	if attempt2 := fetchSingleRun(t, runPath+"/attempts/2"); attempt2.Status != "in_progress" || attempt2.RunAttempt != 2 {
		t.Errorf("attempt 2 run after SetRunAttempt = %+v", attempt2)
	}
	if saved := fetchSingleRun(t, runPath+"/attempts/1"); saved.RunAttempt != 1 || saved.ID != 20 {
		t.Errorf("SetRunAttempt on current changed saved attempt 1: %+v", saved)
	}

	s.SetRunAttempt("acme/repo", 40, 1, WorkflowRun{
		Name: "embedded", Status: "completed", Conclusion: "failure", Attempt: 1,
		CreatedAt: t0, UpdatedAt: t0,
		Jobs: []Job{
			{ID: 401, Name: "embedded-a", Status: "completed", Conclusion: "failure"},
			{ID: 402, Name: "embedded-b", Status: "completed", Conclusion: "skipped"},
		},
	})
	embeddedRunPath := s.URL() + "/repos/acme/repo/actions/runs/40"
	if jobs := fetchJobs(t, embeddedRunPath+"/attempts/1/jobs"); jobs.TotalCount != 2 ||
		jobs.Jobs[0].Name != "embedded-a" || jobs.Jobs[1].Name != "embedded-b" {
		t.Errorf("SetRunAttempt embedded jobs = %+v, want run Jobs fallback", jobs)
	}
	if jobs := fetchJobs(t, embeddedRunPath+"/jobs"); jobs.TotalCount != 2 || jobs.Jobs[0].Name != "embedded-a" {
		t.Errorf("SetRunAttempt embedded current jobs = %+v, want run Jobs fallback", jobs)
	}
	s.SetRunAttempt("acme/repo", 40, 1, WorkflowRun{
		Name: "embedded", Status: "completed", Conclusion: "failure", Attempt: 1,
		CreatedAt: t0, UpdatedAt: t0,
		Jobs: []Job{{ID: 403, Name: "ignored", Status: "completed", Conclusion: "failure"}},
	}, Job{ID: 404, Name: "explicit", Status: "completed", Conclusion: "failure"})
	if jobs := fetchJobs(t, embeddedRunPath+"/attempts/1/jobs"); jobs.TotalCount != 1 || jobs.Jobs[0].Name != "explicit" {
		t.Errorf("SetRunAttempt explicit jobs = %+v, want explicit override", jobs)
	}

	s.SetRunAttempt("acme/repo", 30, 1, WorkflowRun{
		Name: "new", Status: "completed", Conclusion: "success", CreatedAt: t0, UpdatedAt: t0,
	})
	newRun := fetchSingleRun(t, s.URL()+"/repos/acme/repo/actions/runs/30")
	if newRun.ID != 30 || newRun.RunAttempt != 1 || newRun.Status != "completed" {
		t.Errorf("new run from SetRunAttempt = %+v", newRun)
	}
	if newJobs := fetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/30/attempts/1/jobs"); newJobs.TotalCount != 0 {
		t.Errorf("new run attempt jobs = %+v, want empty", newJobs)
	}

	tb := newRecordingTB(t)
	bad := New(tb, nil)
	defer tb.runCleanups()
	bad.SetRepo("acme/repo", Repo{ID: 1})
	for _, tc := range []struct {
		name string
		call func()
	}{
		{"SetRunAttempt zero attempt", func() { bad.SetRunAttempt("acme/repo", 10, 0, WorkflowRun{}) }},
		{"SetRunAttempt negative attempt", func() { bad.SetRunAttempt("acme/repo", 10, -1, WorkflowRun{}) }},
		{"SetAttemptJobs zero attempt", func() { bad.SetAttemptJobs("acme/repo", 10, 0) }},
		{"SetAttemptJobs negative attempt", func() { bad.SetAttemptJobs("acme/repo", 10, -1) }},
		{"SetRunAttempt unregistered project", func() { bad.SetRunAttempt("acme/missing", 10, 1, WorkflowRun{}) }},
		{"SetAttemptJobs unregistered project", func() { bad.SetAttemptJobs("acme/missing", 10, 1) }},
	} {
		if callAndWait(tc.call) {
			t.Errorf("%s returned normally, want test failure", tc.name)
		}
	}
	tb.runCleanups()
	joined := strings.Join(tb.messagesCopy(), "\n")
	for _, want := range []string{
		"SetRunAttempt: attempt must be positive",
		"SetAttemptJobs: attempt must be positive",
		`SetRunAttempt: project "acme/missing" has no repository`,
		`SetAttemptJobs: project "acme/missing" has no repository`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("setter failure messages %q do not contain %q", joined, want)
		}
	}
}

func fetchSingleRun(t *testing.T, rawURL string) workflowRunWire {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", rawURL, resp.StatusCode, body)
	}
	return mustDecode[workflowRunWire](t, body)
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}

func TestWorkflowRerunApplyThenFailAndLogs(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	s.SetRepo("acme/other", Repo{ID: 2})
	s.SetWorkflowRuns("acme/repo",
		WorkflowRun{ID: 8001, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure", HeadSHA: "h", CheckSuiteID: 801, RunAttempt: 1},
		WorkflowRun{ID: 8002, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure", HeadSHA: "h2", CheckSuiteID: 802, RunAttempt: 1})
	s.SetJobs("acme/repo", 8001, Job{ID: 8101, Name: "unit", Status: "completed", Conclusion: "failure"})
	s.SetChecks("acme/repo", "h", CheckRun{ID: 90, Name: "ci", Status: "completed", Conclusion: "failure", CheckSuiteID: 801})
	s.Inject(Fault{
		Endpoint: "POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs",
		Status:   http.StatusBadGateway, Body: `{"message":"applied then failed"}`, Times: 1, ApplyThenFail: true,
	})
	resp, body := request(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/actions/runs/8001/rerun-failed-jobs", nil)
	if resp.StatusCode != http.StatusBadGateway || string(body) != `{"message":"applied then failed"}` {
		t.Fatalf("rerun apply-then-fail status=%d body=%s", resp.StatusCode, body)
	}
	if got := fetchSingleRun(t, s.URL()+"/repos/acme/repo/actions/runs/8001"); got.RunAttempt != 2 || got.Status != "queued" {
		t.Errorf("rerun side effect = %+v", got)
	}
	if jobs := fetchJobs(t, s.URL()+"/repos/acme/repo/actions/runs/8001/jobs"); jobs.Jobs[0].Status != "queued" {
		t.Errorf("rerun job side effect = %+v", jobs)
	}
	if checks, _, _ := fetchCheckRuns(t, s.URL()+"/repos/acme/repo/commits/h/check-runs"); checks.CheckRuns[0].Status != "queued" {
		t.Errorf("rerun check side effect = %+v", checks)
	}
	s.SetRunners("acme/repo", Runner{ID: 9201, Name: "runner-1", Status: "online", Busy: true, Labels: []string{"self-hosted"}})
	s.SetRunners("acme/other", Runner{ID: 1, Name: "other-runner", Status: "offline"})
	runnerURL := s.URL() + "/repos/acme/repo/actions/runners?per_page=1"
	runnerResp, runnerBody := request(t, nil, http.MethodGet, runnerURL, nil)
	runners := mustDecode[struct {
		TotalCount int `json:"total_count"`
		Runners    []struct {
			ID     int64  `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
			Busy   bool   `json:"busy"`
			Labels []struct {
				Name string `json:"name"`
			} `json:"labels"`
		} `json:"runners"`
	}](t, runnerBody)
	if runnerResp.StatusCode != http.StatusOK || runners.TotalCount != 1 || runners.Runners[0].ID != 9201 ||
		runners.Runners[0].Name != "runner-1" || !runners.Runners[0].Busy || runners.Runners[0].Labels[0].Name != "self-hosted" {
		t.Errorf("runners = %+v", runners)
	}
	if etag := runnerResp.Header.Get("ETag"); etag == "" {
		t.Error("runners response has no ETag")
	} else if r304, _ := request(t, nil, http.MethodGet, runnerURL, map[string]string{"If-None-Match": etag}); r304.StatusCode != http.StatusNotModified {
		t.Errorf("conditional runners = %d", r304.StatusCode)
	}

	logText := "alpha\nbeta\ngamma\ndelta\n"
	s.SetJobLog("acme/repo", 5001, logText)
	s.SetJobLog("acme/repo", 5002, "")
	s.SetJobLog("acme/other", 5001, "other log\n")
	logsPath := "/repos/acme/repo/actions/jobs/5001/logs"
	contentPath := "/repos/acme/repo/actions/jobs/5001/logs/content"
	redirectResp, redirectBody := request(t, noRedirectClient(), http.MethodGet, s.URL()+logsPath, nil)
	if redirectResp.StatusCode != http.StatusFound || redirectResp.Header.Get("Location") != contentPath || len(redirectBody) != 0 {
		t.Fatalf("logs redirect status=%d location=%q body=%q", redirectResp.StatusCode, redirectResp.Header.Get("Location"), redirectBody)
	}
	redirectETag := redirectResp.Header.Get("ETag")
	if redirectETag == "" {
		t.Fatal("logs redirect has no ETag")
	}
	redirect304, body304 := request(t, noRedirectClient(), http.MethodGet, s.URL()+logsPath, map[string]string{"If-None-Match": redirectETag})
	if redirect304.StatusCode != http.StatusNotModified || len(body304) != 0 || redirect304.Header.Get("ETag") != redirectETag {
		t.Errorf("conditional redirect status=%d etag=%q body=%q", redirect304.StatusCode, redirect304.Header.Get("ETag"), body304)
	}
	followResp, err := (&http.Client{Timeout: 5 * time.Second}).Get(s.URL() + logsPath)
	if err != nil {
		t.Fatalf("follow logs redirect: %v", err)
	}
	followBody, err := io.ReadAll(followResp.Body)
	_ = followResp.Body.Close()
	if err != nil || followResp.StatusCode != http.StatusOK || string(followBody) != logText || followResp.Request.URL.Path != contentPath {
		t.Fatalf("followed logs status=%d body=%q err=%v", followResp.StatusCode, followBody, err)
	}
	contentResp, contentBody := request(t, nil, http.MethodGet, s.URL()+contentPath, nil)
	if contentResp.StatusCode != http.StatusOK || string(contentBody) != logText || contentResp.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("content status=%d body=%q type=%q", contentResp.StatusCode, contentBody, contentResp.Header.Get("Content-Type"))
	}
	contentETag := contentResp.Header.Get("ETag")
	if contentETag == "" {
		t.Fatal("content has no ETag")
	}
	if r304, _ := request(t, nil, http.MethodGet, s.URL()+contentPath, map[string]string{"If-None-Match": contentETag}); r304.StatusCode != http.StatusNotModified {
		t.Errorf("conditional content = %d", r304.StatusCode)
	}
	truncatedURL := s.URL() + contentPath + "?max_bytes=6"
	truncatedResp, truncatedBody := request(t, nil, http.MethodGet, truncatedURL, nil)
	if truncatedResp.StatusCode != http.StatusOK || string(truncatedBody) != logTextTail(logText, 6) || truncatedResp.Header.Get("ETag") == contentETag {
		t.Errorf("truncated content status=%d body=%q etag=%q", truncatedResp.StatusCode, truncatedBody, truncatedResp.Header.Get("ETag"))
	}
	if truncatedETag := truncatedResp.Header.Get("ETag"); truncatedETag == "" {
		t.Error("truncated content has no ETag")
	} else {
		if r304, _ := request(t, nil, http.MethodGet, truncatedURL, map[string]string{"If-None-Match": truncatedETag}); r304.StatusCode != http.StatusNotModified {
			t.Errorf("conditional truncated = %d", r304.StatusCode)
		}
		full, fullBody := request(t, nil, http.MethodGet, s.URL()+contentPath, map[string]string{"If-None-Match": truncatedETag})
		if full.StatusCode != http.StatusOK || string(fullBody) != logText || full.Header.Get("ETag") == truncatedETag {
			t.Errorf("full with truncated tag status=%d etag=%q body=%q", full.StatusCode, full.Header.Get("ETag"), fullBody)
		}
	}
	for _, tc := range []struct {
		name, query, rangeHeader, want string
	}{
		{"max_bytes larger", "?max_bytes=100", "", logText},
		{"max_bytes zero", "?max_bytes=0", "", ""},
		{"max_bytes negative", "?max_bytes=-3", "", logText},
		{"max_bytes invalid", "?max_bytes=abc", "", logText},
		{"range suffix", "", "bytes=-5", logTextTail(logText, 5)},
		{"range exact", "", "bytes=-3", logTextTail(logText, 3)},
		{"range larger", "", "bytes=-999", logText},
		{"range unsupported", "", "bytes=0-3", logText},
		{"min", "?max_bytes=10", "bytes=-4", logTextTail(logText, 4)},
	} {
		header := map[string]string{}
		if tc.rangeHeader != "" {
			header["Range"] = tc.rangeHeader
		}
		resp, body := request(t, nil, http.MethodGet, s.URL()+contentPath+tc.query, header)
		if resp.StatusCode != http.StatusOK || string(body) != tc.want {
			t.Errorf("%s status=%d body=%q want %q", tc.name, resp.StatusCode, body, tc.want)
		}
	}
	maxRedirect, _ := request(t, noRedirectClient(), http.MethodGet, s.URL()+logsPath+"?max_bytes=6", nil)
	if maxRedirect.StatusCode != http.StatusFound || maxRedirect.Header.Get("Location") != contentPath+"?max_bytes=6" || maxRedirect.Header.Get("ETag") == redirectETag {
		t.Errorf("max_bytes redirect status=%d loc=%q etag=%q", maxRedirect.StatusCode, maxRedirect.Header.Get("Location"), maxRedirect.Header.Get("ETag"))
	}
	s.SetJobLog("acme/repo", 5001, "new-log")
	updatedRedirect, updatedBody := request(t, noRedirectClient(), http.MethodGet, s.URL()+logsPath, nil)
	newRedirectETag := updatedRedirect.Header.Get("ETag")
	if updatedRedirect.StatusCode != http.StatusFound || len(updatedBody) != 0 || newRedirectETag == "" || newRedirectETag == redirectETag {
		t.Fatalf("updated redirect status=%d body=%q etag=%q old=%q", updatedRedirect.StatusCode, updatedBody, newRedirectETag, redirectETag)
	}
	staleRedirect, staleBody := request(t, noRedirectClient(), http.MethodGet, s.URL()+logsPath, map[string]string{"If-None-Match": redirectETag})
	if staleRedirect.StatusCode != http.StatusFound || len(staleBody) != 0 || staleRedirect.Header.Get("ETag") != newRedirectETag {
		t.Errorf("stale redirect status=%d body=%q etag=%q want %q", staleRedirect.StatusCode, staleBody, staleRedirect.Header.Get("ETag"), newRedirectETag)
	}
	updated304, updated304Body := request(t, noRedirectClient(), http.MethodGet, s.URL()+logsPath, map[string]string{"If-None-Match": newRedirectETag})
	if updated304.StatusCode != http.StatusNotModified || len(updated304Body) != 0 || updated304.Header.Get("ETag") != newRedirectETag {
		t.Errorf("updated redirect conditional status=%d etag=%q body=%q", updated304.StatusCode, updated304.Header.Get("ETag"), updated304Body)
	}
	updatedContent, updatedContentBody := request(t, nil, http.MethodGet, s.URL()+contentPath, nil)
	if updatedContent.StatusCode != http.StatusOK || string(updatedContentBody) != "new-log" || updatedContent.Header.Get("ETag") == contentETag {
		t.Errorf("updated content status=%d body=%q etag=%q", updatedContent.StatusCode, updatedContentBody, updatedContent.Header.Get("ETag"))
	}
	if resp, _ := request(t, nil, http.MethodGet, s.URL()+logsPath, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("follow updated redirect status = %d", resp.StatusCode)
	}
	emptyRedirect, emptyBody := request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/acme/repo/actions/jobs/5002/logs", nil)
	if emptyRedirect.StatusCode != http.StatusFound || len(emptyBody) != 0 {
		t.Errorf("empty log redirect status=%d body=%q", emptyRedirect.StatusCode, emptyBody)
	}
	emptyContent, emptyContentBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/jobs/5002/logs/content", nil)
	if emptyContent.StatusCode != http.StatusOK || len(emptyContentBody) != 0 {
		t.Errorf("empty log content status=%d body=%q", emptyContent.StatusCode, emptyContentBody)
	}
	if other, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/other/actions/jobs/5001/logs/content", nil); other.StatusCode != http.StatusOK || string(body) != "other log\n" {
		t.Errorf("other project log status=%d body=%q", other.StatusCode, body)
	}
	for _, missing := range []string{
		"/repos/acme/repo/actions/jobs/9999/logs",
		"/repos/acme/repo/actions/jobs/9999/logs/content",
		"/repos/acme/repo/actions/jobs/not-a-number/logs",
		"/repos/acme/repo/actions/jobs/not-a-number/logs/content",
	} {
		resp, body := request(t, noRedirectClient(), http.MethodGet, s.URL()+missing, nil)
		if resp.StatusCode != http.StatusGone || !strings.Contains(string(body), "Gone") {
			t.Errorf("GET %s status=%d body=%s, want 410", missing, resp.StatusCode, body)
		}
	}
}

func logTextTail(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return text[len(text)-n:]
}
