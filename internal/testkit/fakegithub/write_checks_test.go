package fakegithub

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type checkTestCheckRun struct {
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

type checkTestCheckRuns struct {
	TotalCount int                 `json:"total_count"`
	CheckRuns  []checkTestCheckRun `json:"check_runs"`
}

type checkTestStatus struct {
	ID          int64     `json:"id"`
	Context     string    `json:"context"`
	State       string    `json:"state"`
	Description string    `json:"description"`
	TargetURL   string    `json:"target_url"`
	CreatedAt   time.Time `json:"created_at"`
}

type checkTestCombined struct {
	State      string            `json:"state"`
	SHA        string            `json:"sha"`
	TotalCount int               `json:"total_count"`
	Statuses   []checkTestStatus `json:"statuses"`
}

func checkTestDecodeRuns(t *testing.T, body []byte) checkTestCheckRuns {
	t.Helper()
	var out checkTestCheckRuns
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode check-runs: %v (body %s)", err, body)
	}
	return out
}

func checkTestIDs(runs []checkTestCheckRun) []int64 {
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = run.ID
	}
	return ids
}

func checkTestFetchRuns(t *testing.T, url string) (checkTestCheckRuns, []byte) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, url, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body %s)", url, resp.StatusCode, body)
	}
	return checkTestDecodeRuns(t, body), body
}

func checkTestFetchCombined(t *testing.T, url string) checkTestCombined {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, url, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body %s)", url, resp.StatusCode, body)
	}
	var out checkTestCombined
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode combined status: %v (body %s)", err, body)
	}
	return out
}

// TestCheckRunsFiltersShapeClockAndIsolation checks check-run wire fields,
// defaults, filters, latest selection, pagination, complete updates, project
// isolation and request recording.
func TestCheckRunsFiltersShapeClockAndIsolation(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/other", Repo{ID: 2})

	head := "head-a"
	input := []CheckRun{
		{
			ID: 101, Name: "build", Status: "completed", Conclusion: "success",
			AppID: 11, CheckSuiteID: 501,
			StartedAt: start.Add(-10 * time.Minute), CompletedAt: start.Add(-8 * time.Minute),
			DetailsURL: "https://example.test/checks/101",
			Output:     CheckRunOutput{Title: "Build", Summary: "all good"},
		},
		{
			ID: 102, Name: "build", Status: "completed", Conclusion: "failure",
			AppID: 22, CheckSuiteID: 502,
			StartedAt: start.Add(-5 * time.Minute), CompletedAt: start.Add(-4 * time.Minute),
		},
		{
			ID: 103, Name: "test", Status: "in_progress",
			AppID: 11, CheckSuiteID: 501, StartedAt: start.Add(-3 * time.Minute),
		},
		{
			ID: 104, Name: "build", Status: "completed", Conclusion: "success",
			AppID: 11, CheckSuiteID: 503,
			StartedAt: start.Add(-time.Minute), CompletedAt: start.Add(-30 * time.Second),
		},
		{
			ID: 105, Name: "build", Status: "completed", Conclusion: "success",
			AppID: 11, CheckSuiteID: 504,
			StartedAt: start.Add(-time.Minute), CompletedAt: start.Add(-30 * time.Second),
		},
	}
	s.SetChecks("acme/repo", head, input...)
	input[0].Name = "mutated"
	input[0].AppID = 999
	input[0].Output.Title = "mutated"
	s.SetChecks("acme/other", head, CheckRun{ID: 900, Name: "other", Status: "completed", Conclusion: "success"})
	s.SetChecks("acme/repo", "head-default", CheckRun{ID: 201, Name: "default", Status: "completed", Conclusion: "success"})

	all, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs")
	if all.TotalCount != 5 || !reflect.DeepEqual(checkTestIDs(all.CheckRuns), []int64{101, 102, 103, 104, 105}) {
		t.Fatalf("all runs = total %d ids %v", all.TotalCount, checkTestIDs(all.CheckRuns))
	}
	run101 := all.CheckRuns[0]
	if run101.Name != "build" || run101.Status != "completed" || run101.Conclusion == nil || *run101.Conclusion != "success" {
		t.Errorf("run101 = %+v", run101)
	}
	if run101.App.ID != 11 || run101.CheckSuite.ID != 501 || run101.HeadSHA != head {
		t.Errorf("run101 identity = %+v", run101)
	}
	if run101.StartedAt == nil || !run101.StartedAt.Equal(start.Add(-10*time.Minute)) ||
		run101.CompletedAt == nil || !run101.CompletedAt.Equal(start.Add(-8*time.Minute)) {
		t.Errorf("run101 times = %v / %v", run101.StartedAt, run101.CompletedAt)
	}
	if run101.DetailsURL != "https://example.test/checks/101" || run101.Output.Title != "Build" || run101.Output.Summary != "all good" {
		t.Errorf("run101 details/output = %+v", run101)
	}
	run103 := all.CheckRuns[2]
	if run103.Conclusion != nil || run103.CompletedAt != nil {
		t.Errorf("in-progress conclusion/completed = %v / %v, want nil/nil", run103.Conclusion, run103.CompletedAt)
	}
	if run103.StartedAt == nil || !run103.StartedAt.Equal(start.Add(-3*time.Minute)) {
		t.Errorf("run103 started_at = %v", run103.StartedAt)
	}

	defaults, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/head-default/check-runs")
	if len(defaults.CheckRuns) != 1 || defaults.CheckRuns[0].HeadSHA != "head-default" {
		t.Fatalf("default head runs = %+v", defaults)
	}
	defaultRun := defaults.CheckRuns[0]
	if defaultRun.StartedAt == nil || !defaultRun.StartedAt.Equal(start) ||
		defaultRun.CompletedAt == nil || !defaultRun.CompletedAt.Equal(start) {
		t.Errorf("default times = %v / %v, want %v", defaultRun.StartedAt, defaultRun.CompletedAt, start)
	}

	other, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/other/commits/"+head+"/check-runs")
	if other.TotalCount != 1 || other.CheckRuns[0].ID != 900 {
		t.Errorf("other project runs = %+v, want [900]", other)
	}

	cases := []struct {
		name  string
		query string
		want  []int64
	}{
		{"check_name", "?check_name=build", []int64{101, 102, 104, 105}},
		{"app_id", "?app_id=11", []int64{101, 103, 104, 105}},
		{"both", "?check_name=build&app_id=11", []int64{101, 104, 105}},
		{"none", "?check_name=test&app_id=22", []int64{}},
		{"latest", "?filter=latest", []int64{103, 105}},
		{"latest build", "?check_name=build&filter=latest", []int64{105}},
		{"latest app", "?app_id=22&filter=latest", []int64{102}},
	}
	for _, tc := range cases {
		got, body := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs"+tc.query)
		if got.TotalCount != len(tc.want) || !reflect.DeepEqual(checkTestIDs(got.CheckRuns), tc.want) {
			t.Errorf("%s = total %d ids %v, want %d %v (body %s)", tc.name, got.TotalCount, checkTestIDs(got.CheckRuns), len(tc.want), tc.want, body)
		}
		if len(tc.want) == 0 && !strings.Contains(string(body), `"check_runs":[]`) {
			t.Errorf("%s body = %s, want empty check_runs array", tc.name, body)
		}
	}

	pageURL := s.URL() + "/repos/acme/repo/commits/" + head + "/check-runs?check_name=build&per_page=2"
	resp, body := request(t, nil, http.MethodGet, pageURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 1 status = %d (body %s)", resp.StatusCode, body)
	}
	page1 := checkTestDecodeRuns(t, body)
	if page1.TotalCount != 4 || !reflect.DeepEqual(checkTestIDs(page1.CheckRuns), []int64{101, 102}) {
		t.Errorf("page 1 = total %d ids %v", page1.TotalCount, checkTestIDs(page1.CheckRuns))
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	checkLink(t, links["next"], s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs", map[string]string{
		"check_name": "build", "page": "2", "per_page": "2",
	})
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("check-runs response has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, pageURL, map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional check-runs = %d %q, want 304 empty", resp304.StatusCode, body304)
	}
	page2, _ := checkTestFetchRuns(t, pageURL+"&page=2")
	if page2.TotalCount != 4 || !reflect.DeepEqual(checkTestIDs(page2.CheckRuns), []int64{104, 105}) {
		t.Errorf("page 2 = total %d ids %v", page2.TotalCount, checkTestIDs(page2.CheckRuns))
	}

	clk.Advance(5 * time.Minute)
	s.CompleteCheck("acme/repo", head, 101, "neutral")
	after, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/"+head+"/check-runs")
	completed := after.CheckRuns[0]
	if completed.Status != "completed" || completed.Conclusion == nil || *completed.Conclusion != "neutral" {
		t.Errorf("completed check = %+v", completed)
	}
	if completed.StartedAt == nil || !completed.StartedAt.Equal(start.Add(-10*time.Minute)) ||
		completed.CompletedAt == nil || !completed.CompletedAt.Equal(start.Add(5*time.Minute)) {
		t.Errorf("completed check times = %v / %v", completed.StartedAt, completed.CompletedAt)
	}
	if !reflect.DeepEqual(after.CheckRuns[1], all.CheckRuns[1]) {
		t.Errorf("CompleteCheck changed other check:\nbefore %+v\nafter %+v", all.CheckRuns[1], after.CheckRuns[1])
	}

	requests := s.Requests()
	if len(requests) == 0 {
		t.Fatal("no requests recorded")
	}
	found := false
	for _, rec := range requests {
		if rec.Path == "/repos/acme/repo/commits/"+head+"/check-runs" && rec.Query == "" {
			found = true
			if !rec.Modelled || rec.Status != http.StatusOK || rec.Route != "/repos/acme/repo/commits/{ref}/check-runs" {
				t.Errorf("check-runs request record = %+v", rec)
			}
			break
		}
	}
	if !found {
		t.Error("check-runs request not recorded")
	}
}

// TestCheckRunsRefResolution checks branch, slash-branch and SHA ref resolution
// through the repository remote bridge and check-run/status isolation.
func TestCheckRunsRefResolution(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	clk := newTestClock(start)
	branchSHA := "fedcba9876543210fedcba9876543210fedcba98"
	releaseSHA := "0123456789abcdef0123456789abcdef01234567"
	bridge := newRefTestBridge(map[string]string{
		"feature/topic": branchSHA,
		"release/one":   releaseSHA,
	})
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1, Remote: bridge})
	s.SetChecks("acme/repo", branchSHA, CheckRun{ID: 1, Name: "ci", Status: "completed", Conclusion: "success"})
	s.SetChecks("acme/repo", releaseSHA, CheckRun{ID: 2, Name: "ci", Status: "completed", Conclusion: "success"})
	s.SetCommitStatuses("acme/repo", branchSHA, Status{Context: "ci", State: "success"})
	s.SetCommitStatuses("acme/repo", releaseSHA, Status{Context: "release", State: "pending"})

	byBranch, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/feature/topic/check-runs")
	if !reflect.DeepEqual(checkTestIDs(byBranch.CheckRuns), []int64{1}) {
		t.Errorf("branch ref runs = %v, want [1]", checkTestIDs(byBranch.CheckRuns))
	}
	byEncoded, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/feature%2Ftopic/check-runs")
	if !reflect.DeepEqual(checkTestIDs(byEncoded.CheckRuns), []int64{1}) {
		t.Errorf("encoded branch runs = %v, want [1]", checkTestIDs(byEncoded.CheckRuns))
	}
	bySlash, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/release/one/check-runs")
	if !reflect.DeepEqual(checkTestIDs(bySlash.CheckRuns), []int64{2}) {
		t.Errorf("slash branch runs = %v, want [2]", checkTestIDs(bySlash.CheckRuns))
	}
	bySHA, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/"+branchSHA+"/check-runs")
	if !reflect.DeepEqual(checkTestIDs(bySHA.CheckRuns), []int64{1}) {
		t.Errorf("sha ref runs = %v, want [1]", checkTestIDs(bySHA.CheckRuns))
	}
	missing, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/no-such-branch/check-runs")
	if missing.TotalCount != 0 || len(missing.CheckRuns) != 0 {
		t.Errorf("missing branch runs = %+v, want empty", missing)
	}

	s.SetChecks("acme/repo", "feature/topic", CheckRun{ID: 9, Name: "literal", Status: "completed", Conclusion: "success"})
	literal, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/feature/topic/check-runs")
	if !reflect.DeepEqual(checkTestIDs(literal.CheckRuns), []int64{9}) {
		t.Errorf("literal branch key runs = %v, want [9]", checkTestIDs(literal.CheckRuns))
	}

	status := checkTestFetchCombined(t, s.URL()+"/repos/acme/repo/commits/release/one/status")
	if status.State != "pending" || status.TotalCount != 1 || status.Statuses[0].Context != "release" {
		t.Errorf("slash branch combined status = %+v", status)
	}
	byID, _ := checkTestFetchRuns(t, s.URL()+"/repositories/1/commits/release/one/check-runs")
	if !reflect.DeepEqual(checkTestIDs(byID.CheckRuns), []int64{2}) {
		t.Errorf("by-id slash branch runs = %v, want [2]", checkTestIDs(byID.CheckRuns))
	}
}

// TestCheckRunsInvalidQueries checks that unknown, repeated, empty and invalid
// query parameters answer 400 and fail the test at cleanup.
func TestCheckRunsInvalidQueries(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		path string
		want string
	}{
		{"unknown parameter", "/repos/acme/repo/commits/head/check-runs?tag=x", "tag"},
		{"empty check_name", "/repos/acme/repo/commits/head/check-runs?check_name=", "check_name"},
		{"empty app_id", "/repos/acme/repo/commits/head/check-runs?app_id=", "app_id"},
		{"invalid app_id", "/repos/acme/repo/commits/head/check-runs?app_id=abc", "app_id"},
		{"empty filter", "/repos/acme/repo/commits/head/check-runs?filter=", "filter"},
		{"unsupported filter", "/repos/acme/repo/commits/head/check-runs?filter=all", "all"},
		{"repeated check_name", "/repos/acme/repo/commits/head/check-runs?check_name=a&check_name=b", "check_name"},
		{"unknown status parameter", "/repos/acme/repo/commits/head/status?tag=x", "tag"},
		{"unknown statuses parameter", "/repos/acme/repo/commits/head/statuses?tag=x", "tag"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			s := New(tb, nil)
			defer tb.runCleanups()
			s.SetRepo("acme/repo", Repo{ID: 1})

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
				t.Errorf("GET %s failed test before cleanup: %v", tc.path, tb.messagesCopy())
			}
			tb.runCleanups()
			if !tb.hasFailed() {
				t.Errorf("GET %s did not fail test at cleanup", tc.path)
			}
			joined := strings.Join(tb.messagesCopy(), "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("failure message %q lacks %q", joined, tc.want)
			}
		})
	}
}

// TestStatusCommitStatusesCombinedPaginationAndIsolation checks commit status
// wire fields, combined state, pagination, conditionals and project isolation.
func TestStatusCommitStatusesCombinedPaginationAndIsolation(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/other", Repo{ID: 2})

	head := "head-status"
	input := []Status{
		{ID: 201, Context: "build", State: "success", Description: "built", TargetURL: "https://example.test/build", CreatedAt: start.Add(-4 * time.Minute)},
		{ID: 202, Context: "unit", State: "pending", Description: "running", TargetURL: "https://example.test/unit"},
		{ID: 203, Context: "e2e", State: "success", Description: "passed", TargetURL: "https://example.test/e2e", CreatedAt: start.Add(-2 * time.Minute)},
		{ID: 204, Context: "deploy", State: "failure", Description: "failed", TargetURL: "https://example.test/deploy", CreatedAt: start.Add(-time.Minute)},
		{ID: 205, Context: "audit", State: "error", Description: "error", CreatedAt: start.Add(-time.Minute)},
	}
	s.SetCommitStatuses("acme/repo", head, input...)
	input[0].Context = "mutated"
	s.SetCommitStatuses("acme/other", head, Status{ID: 999, Context: "other", State: "success"})

	combined := checkTestFetchCombined(t, s.URL()+"/repos/acme/repo/commits/"+head+"/status")
	if combined.State != "failure" || combined.TotalCount != 5 || len(combined.Statuses) != 5 {
		t.Fatalf("combined status = %+v", combined)
	}
	if combined.SHA != head {
		t.Errorf("combined sha = %q, want %q", combined.SHA, head)
	}
	want := []checkTestStatus{
		{ID: 201, Context: "build", State: "success", Description: "built", TargetURL: "https://example.test/build", CreatedAt: start.Add(-4 * time.Minute)},
		{ID: 202, Context: "unit", State: "pending", Description: "running", TargetURL: "https://example.test/unit", CreatedAt: start},
		{ID: 203, Context: "e2e", State: "success", Description: "passed", TargetURL: "https://example.test/e2e", CreatedAt: start.Add(-2 * time.Minute)},
		{ID: 204, Context: "deploy", State: "failure", Description: "failed", TargetURL: "https://example.test/deploy", CreatedAt: start.Add(-time.Minute)},
		{ID: 205, Context: "audit", State: "error", Description: "error", CreatedAt: start.Add(-time.Minute)},
	}
	if !reflect.DeepEqual(combined.Statuses, want) {
		t.Errorf("combined statuses = %+v\nwant %+v", combined.Statuses, want)
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/commits/"+head+"/statuses", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET statuses status = %d (body %s)", resp.StatusCode, body)
	}
	var list []checkTestStatus
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode statuses: %v (body %s)", err, body)
	}
	if !reflect.DeepEqual(list, want) {
		t.Errorf("statuses list = %+v, want %+v", list, want)
	}

	stateCases := []struct {
		head     string
		statuses []Status
		want     string
	}{
		{head: "head-success", statuses: []Status{{Context: "a", State: "success"}, {Context: "b", State: "success"}}, want: "success"},
		{head: "head-pending", statuses: []Status{{Context: "a", State: "success"}, {Context: "b", State: "pending"}}, want: "pending"},
		{head: "head-none", statuses: []Status{}, want: "pending"},
		{head: "head-error", statuses: []Status{{Context: "a", State: "error"}}, want: "failure"},
	}
	for _, tc := range stateCases {
		s.SetCommitStatuses("acme/repo", tc.head, tc.statuses...)
		got := checkTestFetchCombined(t, s.URL()+"/repos/acme/repo/commits/"+tc.head+"/status")
		if got.State != tc.want || got.TotalCount != len(tc.statuses) || len(got.Statuses) != len(tc.statuses) {
			t.Errorf("%s = %+v, want state %q total %d", tc.head, got, tc.want, len(tc.statuses))
		}
		if len(tc.statuses) == 0 && got.Statuses == nil {
			t.Errorf("%s statuses decoded null, want []", tc.head)
		}
	}

	pageURL := s.URL() + "/repos/acme/repo/commits/" + head + "/status?per_page=2"
	resp, body = request(t, nil, http.MethodGet, pageURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("combined page 1 status = %d (body %s)", resp.StatusCode, body)
	}
	var page1 struct {
		State      string            `json:"state"`
		TotalCount int               `json:"total_count"`
		Statuses   []checkTestStatus `json:"statuses"`
	}
	if err := json.Unmarshal(body, &page1); err != nil {
		t.Fatalf("decode combined page: %v (body %s)", err, body)
	}
	if page1.State != "failure" || page1.TotalCount != 5 || len(page1.Statuses) != 2 ||
		page1.Statuses[0].ID != 201 || page1.Statuses[1].ID != 202 {
		t.Errorf("combined page 1 = %+v", page1)
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	checkLink(t, links["next"], s.URL()+"/repos/acme/repo/commits/"+head+"/status", map[string]string{
		"page": "2", "per_page": "2",
	})
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("combined status response has no ETag")
	}
	resp304, body304 := request(t, nil, http.MethodGet, pageURL, map[string]string{"If-None-Match": etag})
	if resp304.StatusCode != http.StatusNotModified || len(body304) != 0 {
		t.Errorf("conditional combined status = %d %q, want 304 empty", resp304.StatusCode, body304)
	}

	other := checkTestFetchCombined(t, s.URL()+"/repos/acme/other/commits/"+head+"/status")
	if other.State != "success" || other.TotalCount != 1 || other.Statuses[0].Context != "other" {
		t.Errorf("other project combined status = %+v", other)
	}
	unknown := checkTestFetchCombined(t, s.URL()+"/repos/acme/repo/commits/no-such-head/status")
	if unknown.State != "pending" || unknown.TotalCount != 0 || unknown.Statuses == nil {
		t.Errorf("unknown head combined status = %+v, want pending empty", unknown)
	}
}

// TestStatusClockDefaults checks that status and check-run setters use the
// injected clock for zero timestamps and that advancing it does not alter
// stored values.
func TestStatusClockDefaults(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	clk := newTestClock(start)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetCommitStatuses("acme/repo", "head", Status{ID: 1, Context: "ci", State: "pending"})
	s.SetChecks("acme/repo", "head", CheckRun{ID: 1, Name: "build", Status: "in_progress"})

	clk.Advance(10 * time.Minute)
	got := checkTestFetchCombined(t, s.URL()+"/repos/acme/repo/commits/head/status")
	if !got.Statuses[0].CreatedAt.Equal(start) {
		t.Errorf("status created_at = %v, want %v", got.Statuses[0].CreatedAt, start)
	}
	runs, _ := checkTestFetchRuns(t, s.URL()+"/repos/acme/repo/commits/head/check-runs")
	if runs.CheckRuns[0].StartedAt == nil || !runs.CheckRuns[0].StartedAt.Equal(start) {
		t.Errorf("check started_at = %v, want %v", runs.CheckRuns[0].StartedAt, start)
	}
	if runs.CheckRuns[0].CompletedAt != nil {
		t.Errorf("in-progress check completed_at = %v, want nil", runs.CheckRuns[0].CompletedAt)
	}
}
