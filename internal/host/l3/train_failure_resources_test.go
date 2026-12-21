package l3

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

const wi436Project = "example/project"

func wi436TargetPath(target string) string {
	return url.PathEscape(strings.ReplaceAll(target, "/", "~"))
}

func wi436ProjectPath(path, project string) string {
	return trainFixtureProjectPath(path, project)
}

func wi436Sync(t *testing.T, f *trainFixture, project, target string) {
	t.Helper()
	f.SyncTrain(project, target)
}

func wi436Submit(t *testing.T, f *trainFixture, project string, body map[string]any) train.SubmitResponse {
	t.Helper()
	if _, ok := body["target"]; !ok {
		body["target"] = f.Target(project)
	}
	res := f.Request(http.MethodPost, wi436ProjectPath("/api/v1/trains/submit", project), nil, body)
	if res.Status != http.StatusOK {
		t.Fatalf("submit %+v answered %d: %s", body, res.Status, res.Body)
	}
	var out train.SubmitResponse
	res.DecodeJSON(t, &out)
	return out
}

func wi436SegmentAction(t *testing.T, f *trainFixture, project string, id int64, action string, body any, out any) {
	t.Helper()
	path := wi436ProjectPath("/api/v1/trains/segments/"+strconv.FormatInt(id, 10)+"/"+action, project)
	res := f.Request(http.MethodPost, path, nil, body)
	if res.Status != http.StatusOK {
		t.Fatalf("%s segment %d answered %d: %s", action, id, res.Status, res.Body)
	}
	if out != nil {
		res.DecodeJSON(t, out)
	}
}

func wi436Cancel(t *testing.T, f *trainFixture, project string, id int64, reason string) train.CancelResponse {
	t.Helper()
	var out train.CancelResponse
	wi436SegmentAction(t, f, project, id, "cancel", map[string]any{
		"reason": reason, "requested_by": "l3-test",
	}, &out)
	return out
}

func wi436Segment(status train.StatusResponse, id int64) (train.SegmentStatus, bool) {
	for _, seg := range status.Segments {
		if seg.SegmentID == id {
			return seg, true
		}
	}
	return train.SegmentStatus{}, false
}

func wi436TryStatus(f *trainFixture, project, target string) (train.StatusResponse, bool) {
	target = f.resolveTarget(project, target)
	path := wi436ProjectPath("/api/v1/trains/"+wi436TargetPath(target)+"/status", project)
	res, err := f.DoRequest(http.MethodGet, path, nil, nil)
	if err != nil || res.Status != http.StatusOK {
		return train.StatusResponse{}, false
	}
	var status train.StatusResponse
	if err := json.Unmarshal(res.Body, &status); err != nil {
		return train.StatusResponse{}, false
	}
	return status, true
}

func wi436WaitStatus(t *testing.T, f *trainFixture, project, target string, pred func(train.StatusResponse) bool) train.StatusResponse {
	t.Helper()
	deadline := time.Now().Add(f.wait)
	var got train.StatusResponse
	for {
		status, ok := wi436TryStatus(f, project, target)
		if ok && (pred == nil || pred(status)) {
			return status
		}
		got = status
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out after %s waiting for status %s/%s; last=%+v", f.wait, project, target, got)
			return train.StatusResponse{}
		}
		time.Sleep(trainFixturePollInterval)
	}
}

func wi436WaitSegment(t *testing.T, f *trainFixture, project, target string, id int64, pred func(train.SegmentStatus) bool) train.SegmentStatus {
	t.Helper()
	var got train.SegmentStatus
	status := wi436WaitStatus(t, f, project, target, func(status train.StatusResponse) bool {
		seg, ok := wi436Segment(status, id)
		if !ok {
			return false
		}
		got = seg
		return pred == nil || pred(seg)
	})
	seg, ok := wi436Segment(status, id)
	if ok {
		return seg
	}
	return got
}

func wi436WaitChecking(t *testing.T, f *trainFixture, project, target string, id int64) train.SegmentStatus {
	t.Helper()
	wi436Sync(t, f, project, target)
	return wi436WaitSegment(t, f, project, target, id, func(seg train.SegmentStatus) bool {
		return seg.State == "checking" && seg.CheckPR != nil
	})
}

func wi436CreateBranch(t *testing.T, f *trainFixture, project, base, branch string, files map[string]string) string {
	t.Helper()
	head, _ := wi436CreateBranchClone(t, f, project, base, branch, files)
	return head
}

func wi436CreateBranchClone(t *testing.T, f *trainFixture, project, base, branch string, files map[string]string) (string, string) {
	t.Helper()
	repo := f.Repo(project)
	clone := repo.Clone("wi436-" + strings.NewReplacer("/", "-", "~", "-").Replace(branch))
	if _, err := repo.Git(clone, "checkout", "-q", "-b", branch, base); err != nil {
		t.Fatalf("creating branch %s from %s: %v", branch, base, err)
	}
	head := repo.Commit(clone, files)
	repo.Push(clone, branch)
	return head, clone
}

func wi436RemoteHead(t *testing.T, f *trainFixture, project, branch string) string {
	t.Helper()
	head, ok := f.Repo(project).RemoteHead(branch)
	if !ok || head == "" {
		t.Fatalf("remote branch %q is missing", branch)
	}
	return head
}

func wi436RequestCount(f *trainFixture, method, path string) int {
	count := 0
	for _, request := range f.GitHub().Requests() {
		if request.Method == method && request.Path == path {
			count++
		}
	}
	return count
}

func wi436SuffixCount(f *trainFixture, method, suffix string) int {
	count := 0
	for _, request := range f.GitHub().Requests() {
		if request.Method == method && strings.HasSuffix(request.Path, suffix) {
			count++
		}
	}
	return count
}

func wi436DBInt(t *testing.T, f *trainFixture, query string, args ...any) int {
	t.Helper()
	var value int
	if err := f.DB().QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func wi436DBString(t *testing.T, f *trainFixture, query string, args ...any) string {
	t.Helper()
	var value string
	if err := f.DB().QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func wi436StartProject(t *testing.T, f *trainFixture, project string) {
	t.Helper()
	f.Start()
	f.Register(project, "main")
	wi436Sync(t, f, project, "main")
}

func TestAcceptFailure(t *testing.T) {
	const project = wi436Project
	f := newTrainFixture(t, withTrainWritable(project), withTrainConfig(func(c *train.Config) {
		c.PollInterval = time.Hour
		c.FailureTimeout = 24 * time.Hour
	}))
	base := wi436RemoteHead(t, f, project, "main")
	f.GitHub().SetProtection(project, "main")
	f.GitHub().SetChecks(project, base, fakegithub.CheckRun{
		ID: 6101, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 6102, HeadSHA: base,
	})
	wi436StartProject(t, f, project)

	branch1 := "train/main/accept-one"
	head1 := wi436CreateBranch(t, f, project, base, branch1, map[string]string{"accept/one.txt": "one\n"})
	submitted1 := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branch1, "head": head1, "base": base,
		"tag": "issue-81", "requested_by": "engineer/session-a",
	})
	if submitted1.SegmentID <= 0 || submitted1.State != "accepted" || submitted1.Position != 1 {
		t.Fatalf("first submit = %+v, want accepted at position 1", submitted1)
	}
	checking1 := wi436WaitChecking(t, f, project, "main", submitted1.SegmentID)
	if checking1.CheckPR == nil {
		t.Fatalf("segment %d has no check PR", submitted1.SegmentID)
	}
	pr1 := *checking1.CheckPR
	const acceptJobURL = "https://example.test/jobs/8101"
	f.GitHub().SetChecks(project, head1, fakegithub.CheckRun{
		ID: 8111, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 8211, HeadSHA: head1, DetailsURL: "https://example.test/checks/8111",
	})
	f.GitHub().SetWorkflowRuns(project, fakegithub.WorkflowRun{
		ID: 8311, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head1,
		HeadBranch: branch1, CheckSuiteID: 8211, RunAttempt: 1, URL: "https://example.test/runs/8311", PullRequests: []int{pr1},
	})
	f.GitHub().SetJobs(project, 8311, fakegithub.Job{
		ID: 8101, RunID: 8311, Name: "unit", Status: "completed", Conclusion: "failure",
		Labels: []string{"ubuntu-latest"}, URL: acceptJobURL,
	})
	f.GitHub().SetJobLog(project, 8101, "=== RUN   TestAcceptedFailure\n--- FAIL: TestAcceptedFailure (0.01s)\n")
	wi436Sync(t, f, project, "main")
	failed := wi436WaitSegment(t, f, project, "main", submitted1.SegmentID, func(seg train.SegmentStatus) bool {
		return seg.State == "failed"
	})
	if failed.Failure == nil || len(failed.Failure.Checks) != 1 || failed.Failure.Attempts != 1 {
		t.Fatalf("segment 1 failure evidence = %+v", failed.Failure)
	}
	if got := failed.Failure.Checks[0]; got.Check != "unit" || len(got.Tests) != 1 || got.Tests[0] != "TestAcceptedFailure" {
		t.Fatalf("segment 1 failure check = %+v, want unit/TestAcceptedFailure", got)
	}
	if !strings.Contains(wi436DBString(t, f, "SELECT test FROM train_failures WHERE segment_id = ?", submitted1.SegmentID), "TestAcceptedFailure") {
		t.Fatal("train_failures did not record TestAcceptedFailure")
	}

	branch2 := "train/main/accept-two"
	head2 := wi436CreateBranch(t, f, project, head1, branch2, map[string]string{"accept/two.txt": "two\n"})
	submitted2 := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branch2, "head": head2, "base": head1,
		"tag": "issue-82", "requested_by": "engineer/session-b",
	})
	if submitted2.SegmentID <= submitted1.SegmentID || submitted2.State != "accepted" || submitted2.Position != 2 {
		t.Fatalf("second submit = %+v, want accepted at position 2", submitted2)
	}
	checking2 := wi436WaitChecking(t, f, project, "main", submitted2.SegmentID)
	if checking2.CheckPR == nil {
		t.Fatalf("segment %d has no check PR", submitted2.SegmentID)
	}
	pr2 := *checking2.CheckPR
	f.GitHub().SetChecks(project, head2, fakegithub.CheckRun{
		ID: 8121, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 8221, HeadSHA: head2,
	})
	f.GitHub().SetWorkflowRuns(project,
		fakegithub.WorkflowRun{
			ID: 8311, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head1,
			HeadBranch: branch1, CheckSuiteID: 8211, RunAttempt: 1, URL: "https://example.test/runs/8311", PullRequests: []int{pr1},
		},
		fakegithub.WorkflowRun{
			ID: 8321, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadSHA: head2,
			HeadBranch: branch2, CheckSuiteID: 8221, RunAttempt: 1, URL: "https://example.test/runs/8321", PullRequests: []int{pr2},
		},
	)
	wi436Sync(t, f, project, "main")
	status := wi436WaitStatus(t, f, project, "main", func(status train.StatusResponse) bool {
		if len(status.Segments) != 2 {
			return false
		}
		first, second := status.Segments[0], status.Segments[1]
		return first.SegmentID == submitted1.SegmentID && first.State == "failed" && first.BlockedBy == "failure_pending" &&
			second.SegmentID == submitted2.SegmentID && second.State == "passed" && second.BlockedBy == "predecessor_not_landed"
	})
	if status.TargetHead != base {
		t.Fatalf("target head before accept = %s, want %s", status.TargetHead, base)
	}
	if remote := wi436RemoteHead(t, f, project, "main"); remote != base {
		t.Fatalf("remote main before accept = %s, want %s", remote, base)
	}

	reason := "known flaky test, tracked in issue 52"
	var accepted train.AcceptResponse
	wi436SegmentAction(t, f, project, submitted1.SegmentID, "accept", map[string]any{
		"reason": reason, "requested_by": "engineer/session-b",
	}, &accepted)
	if accepted.State != "passed" || accepted.Cursor <= 0 {
		t.Fatalf("accept response = %+v, want passed", accepted)
	}

	events := f.Events(project, "main", 0, 1000).Events
	var passedEvent *train.Event
	for i := range events {
		if events[i].Type == "segment_passed" && events[i].SegmentID == submitted1.SegmentID && events[i].AcceptedFailure {
			passedEvent = &events[i]
			break
		}
	}
	if passedEvent == nil || passedEvent.Reason != reason {
		t.Fatalf("accepted segment_passed event = %+v, want accepted_failure reason %q", passedEvent, reason)
	}
	if count := wi436SuffixCount(f, http.MethodPost, "/rerun-failed-jobs"); count != 0 {
		t.Fatalf("rerun-failed-jobs requests after accept = %d, want 0", count)
	}

	for attempt := 0; attempt < 6; attempt++ {
		wi436Sync(t, f, project, "main")
		if wi436DBString(t, f, "SELECT state FROM train_segments WHERE id = ?", submitted2.SegmentID) == "landed" {
			break
		}
	}
	if got := wi436DBString(t, f, "SELECT state FROM train_segments WHERE id = ?", submitted1.SegmentID); got != "landed" {
		t.Fatalf("segment 1 state = %q, want landed", got)
	}
	if got := wi436DBString(t, f, "SELECT state FROM train_segments WHERE id = ?", submitted2.SegmentID); got != "landed" {
		t.Fatalf("segment 2 state = %q, want landed", got)
	}
	final := f.Status(project, "main")
	if final.TargetHead != head2 || final.NextBase != head2 || len(final.Segments) != 0 {
		t.Fatalf("final status = %+v, want target/next_base %s with empty queue", final, head2)
	}
	if remote := wi436RemoteHead(t, f, project, "main"); remote != head2 {
		t.Fatalf("remote main after landing = %s, want %s", remote, head2)
	}
	events = f.Events(project, "main", 0, 1000).Events
	var landed []train.Event
	for _, event := range events {
		if event.Type == "segment_landed" {
			landed = append(landed, event)
		}
	}
	if len(landed) != 2 {
		t.Fatalf("segment_landed events = %d, want 2", len(landed))
	}
	if landed[0].SegmentID != submitted1.SegmentID || landed[0].Base != base || landed[0].Head != head1 {
		t.Fatalf("first landed event = %+v, want segment 1 %s..%s", landed[0], base, head1)
	}
	if landed[1].SegmentID != submitted2.SegmentID || landed[1].Base != head1 || landed[1].Head != head2 {
		t.Fatalf("second landed event = %+v, want segment 2 %s..%s", landed[1], head1, head2)
	}
	for _, event := range events {
		if event.Type == "segment_retry_requested" {
			t.Fatalf("unexpected segment_retry_requested after accept: %+v", event)
		}
	}

	for _, item := range []struct {
		branch string
		pr     int
	}{{branch1, pr1}, {branch2, pr2}} {
		closed := false
		for _, req := range f.GitHub().Requests() {
			if req.Method != http.MethodPatch || req.Path != fmt.Sprintf("/repos/%s/pulls/%d", project, item.pr) {
				continue
			}
			var payload map[string]any
			if err := json.Unmarshal(req.Body, &payload); err == nil && payload["state"] == "closed" {
				closed = true
			}
		}
		if !closed {
			t.Fatalf("check PR %d was not closed", item.pr)
		}
		if count := wi436RequestCount(f, http.MethodDelete, "/repos/"+project+"/git/refs/heads/"+item.branch); count != 1 {
			t.Fatalf("branch delete requests for %s = %d, want 1", item.branch, count)
		}
		if sha, ok := f.Repo(project).RemoteHead(item.branch); ok {
			t.Fatalf("remote branch %s still exists at %s", item.branch, sha)
		}
	}
	for _, pull := range f.GitHub().PullRequests(project) {
		if pull.State != "closed" {
			t.Fatalf("fake pull %d state = %q, want closed", pull.Number, pull.State)
		}
	}
}

func TestRetryFailure(t *testing.T) {
	const project = wi436Project
	f := newTrainFixture(t, withTrainWritable(project), withTrainConfig(func(c *train.Config) {
		c.PollInterval = time.Hour
		c.FailureTimeout = 24 * time.Hour
	}))
	base := wi436RemoteHead(t, f, project, "main")
	f.GitHub().SetProtection(project, "main",
		fakegithub.RequiredCheck{Context: "unit", AppID: 1},
		fakegithub.RequiredCheck{Context: "lint", AppID: 1},
	)
	f.GitHub().SetChecks(project, base,
		fakegithub.CheckRun{ID: 8101, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 8102},
		fakegithub.CheckRun{ID: 8103, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 8104},
	)
	wi436StartProject(t, f, project)

	branch := "train/main/retry"
	head := wi436CreateBranch(t, f, project, base, branch, map[string]string{"internal/cache/eviction.go": "package cache\n"})
	submitted := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branch, "head": head, "base": base,
		"tag": "issue-52", "requested_by": "engineer/session-a",
	})
	if submitted.SegmentID <= 0 || submitted.State != "accepted" || submitted.Position != 1 {
		t.Fatalf("submit = %+v, want accepted at position 1", submitted)
	}
	checking := wi436WaitChecking(t, f, project, "main", submitted.SegmentID)
	if checking.CheckPR == nil {
		t.Fatalf("segment %d has no check PR", submitted.SegmentID)
	}
	pr := *checking.CheckPR

	const (
		runID  = int64(9401)
		runURL = "https://example.test/runs/9401"
		jobURL = "https://example.test/jobs/9501"
	)
	f.GitHub().SetChecks(project, head,
		fakegithub.CheckRun{ID: 9201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9301, HeadSHA: head, DetailsURL: "https://example.test/checks/9201"},
		fakegithub.CheckRun{ID: 9202, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9301, HeadSHA: head},
	)
	f.GitHub().SetWorkflowRuns(project, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head,
		HeadBranch: branch, CheckSuiteID: 9301, RunAttempt: 1, URL: runURL, PullRequests: []int{pr},
	})
	f.GitHub().SetJobs(project, runID,
		fakegithub.Job{ID: 9501, RunID: runID, Name: "unit", Status: "completed", Conclusion: "failure", Labels: []string{"ubuntu-latest"}, URL: jobURL},
		fakegithub.Job{ID: 9502, RunID: runID, Name: "lint", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}, URL: "https://example.test/jobs/9502"},
	)
	f.GitHub().SetJobLog(project, 9501, "=== RUN   TestCacheEviction\n--- FAIL: TestCacheEviction (0.01s)\n")
	wi436Sync(t, f, project, "main")

	failed := wi436WaitSegment(t, f, project, "main", submitted.SegmentID, func(seg train.SegmentStatus) bool {
		return seg.State == "failed"
	})
	if failed.BlockedBy != "failure_pending" {
		t.Fatalf("failed segment blocked_by = %q, want failure_pending", failed.BlockedBy)
	}
	if failed.Failure == nil || len(failed.Failure.Checks) != 1 {
		t.Fatalf("failed segment evidence = %+v, want one failed check", failed.Failure)
	}
	check := failed.Failure.Checks[0]
	if check.Check != "unit" || check.AppID != 1 || check.Source != "check_run" ||
		check.RunID == nil || *check.RunID != runID ||
		check.Job == nil || *check.Job != "unit" ||
		check.Conclusion == nil || *check.Conclusion != "failure" ||
		check.LogURL == nil || *check.LogURL != jobURL ||
		check.State != nil || check.TargetURL != nil ||
		len(check.Tests) != 1 || check.Tests[0] != "TestCacheEviction" {
		t.Fatalf("initial failure check = %+v", check)
	}
	if len(failed.Failure.DiffFiles) != 1 || failed.Failure.DiffFiles[0] != "internal/cache/eviction.go" ||
		failed.Failure.DiffFileCount != 1 || failed.Failure.Attempts != 1 {
		t.Fatalf("initial failure diff/attempts = %+v", failed.Failure)
	}
	if count := wi436SuffixCount(f, http.MethodGet, "/actions/jobs/9501/logs"); count == 0 {
		t.Fatal("service did not read failed job log 9501")
	}

	wi436Sync(t, f, project, "main")
	stillFailed := wi436WaitSegment(t, f, project, "main", submitted.SegmentID, func(seg train.SegmentStatus) bool {
		return seg.State == "failed"
	})
	if stillFailed.State != "failed" || stillFailed.BlockedBy != "failure_pending" {
		t.Fatalf("failed segment after another tick = %+v", stillFailed)
	}
	if got := f.Status(project, "main"); got.TargetHead != base {
		t.Fatalf("target head while segment failed = %s, want %s", got.TargetHead, base)
	}
	if remote := wi436RemoteHead(t, f, project, "main"); remote != base {
		t.Fatalf("remote main while segment failed = %s, want %s", remote, base)
	}

	var retried train.RetryResponse
	wi436SegmentAction(t, f, project, submitted.SegmentID, "retry", map[string]any{
		"requested_by": "engineer/session-a",
	}, &retried)
	if retried.State != "checking" || retried.Cursor <= 0 {
		t.Fatalf("retry response = %+v, want checking", retried)
	}
	f.WaitTrainIdle()
	if count := wi436SuffixCount(f, http.MethodPost, "/actions/runs/9401/rerun-failed-jobs"); count != 1 {
		t.Fatalf("rerun-failed-jobs requests for run %d = %d, want 1", runID, count)
	}
	if count := wi436SuffixCount(f, http.MethodPost, "/rerun-failed-jobs"); count != 1 {
		t.Fatalf("total rerun-failed-jobs requests = %d, want 1", count)
	}

	runBody := trainFixtureGitHubRequest(t, f, http.MethodGet, "/repos/"+project+"/actions/runs/9401", nil)
	if runBody.Status != http.StatusOK {
		t.Fatalf("reading fake run answered %d: %s", runBody.Status, runBody.Body)
	}
	var runInfo struct {
		RunAttempt int    `json:"run_attempt"`
		Status     string `json:"status"`
	}
	runBody.DecodeJSON(t, &runInfo)
	if runInfo.RunAttempt != 2 || runInfo.Status != "queued" {
		t.Fatalf("fake run after retry = %+v, want attempt 2 queued", runInfo)
	}
	jobsBody := trainFixtureGitHubRequest(t, f, http.MethodGet, "/repos/"+project+"/actions/runs/9401/jobs", nil)
	var jobs struct {
		Jobs []struct {
			ID         int64  `json:"id"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	jobsBody.DecodeJSON(t, &jobs)
	states := map[int64]struct{ status, conclusion string }{}
	for _, job := range jobs.Jobs {
		states[job.ID] = struct{ status, conclusion string }{job.Status, job.Conclusion}
	}
	if got := states[9501]; got.status != "queued" || got.conclusion != "" {
		t.Fatalf("failed job 9501 after rerun = %+v, want queued", got)
	}
	if got := states[9502]; got.status != "completed" || got.conclusion != "success" {
		t.Fatalf("successful job 9502 after rerun = %+v, want untouched completed success", got)
	}

	events := f.Events(project, "main", 0, 1000).Events
	var retryEvent *train.Event
	for i := range events {
		if events[i].Type == "segment_retry_requested" && events[i].SegmentID == submitted.SegmentID {
			retryEvent = &events[i]
			break
		}
	}
	if retryEvent == nil || retryEvent.RequestedBy != "engineer/session-a" {
		t.Fatalf("segment_retry_requested = %+v, want requested_by engineer/session-a", retryEvent)
	}
	if len(retryEvent.RunIDs) != 1 || retryEvent.RunIDs[0] != runID {
		t.Fatalf("segment_retry_requested run_ids = %v, want [%d]", retryEvent.RunIDs, runID)
	}

	f.GitHub().SetChecks(project, head,
		fakegithub.CheckRun{ID: 9203, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9301, HeadSHA: head},
		fakegithub.CheckRun{ID: 9204, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9301, HeadSHA: head},
	)
	f.GitHub().SetWorkflowRuns(project, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head,
		HeadBranch: branch, CheckSuiteID: 9301, RunAttempt: 2, URL: runURL, PullRequests: []int{pr},
	})
	f.GitHub().SetJobs(project, runID,
		fakegithub.Job{ID: 9501, RunID: runID, Name: "unit", Status: "completed", Conclusion: "failure", Labels: []string{"ubuntu-latest"}, URL: jobURL},
		fakegithub.Job{ID: 9502, RunID: runID, Name: "lint", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"}, URL: "https://example.test/jobs/9502"},
	)
	f.GitHub().SetJobLog(project, 9501, "=== RUN   TestCacheEvictionSecond\n--- FAIL: TestCacheEvictionSecond (0.02s)\n")
	wi436Sync(t, f, project, "main")
	second := wi436WaitSegment(t, f, project, "main", submitted.SegmentID, func(seg train.SegmentStatus) bool {
		return seg.State == "failed" && seg.Failure != nil && seg.Failure.Attempts == 2
	})
	if second.Failure == nil || len(second.Failure.Checks) != 1 {
		t.Fatalf("second failure evidence = %+v, want one failed check", second.Failure)
	}
	secondCheck := second.Failure.Checks[0]
	if secondCheck.Check != "unit" || secondCheck.Source != "check_run" ||
		secondCheck.RunID == nil || *secondCheck.RunID != runID ||
		secondCheck.Job == nil || *secondCheck.Job != "unit" ||
		secondCheck.Conclusion == nil || *secondCheck.Conclusion != "failure" ||
		secondCheck.LogURL == nil || *secondCheck.LogURL != jobURL ||
		len(secondCheck.Tests) != 1 || secondCheck.Tests[0] != "TestCacheEvictionSecond" {
		t.Fatalf("second failure check = %+v", secondCheck)
	}
	if second.Failure.Attempts != 2 || len(second.Failure.DiffFiles) != 1 || second.Failure.DiffFiles[0] != "internal/cache/eviction.go" || second.Failure.DiffFileCount != 1 {
		t.Fatalf("second failure summary = %+v", second.Failure)
	}
	if count := wi436SuffixCount(f, http.MethodPost, "/rerun-failed-jobs"); count != 1 {
		t.Fatalf("rerun-failed-jobs requests after second failure = %d, want still 1", count)
	}
	events = f.Events(project, "main", 0, 1000).Events
	var failedEvents []train.Event
	for _, event := range events {
		if event.Type == "segment_failed" && event.SegmentID == submitted.SegmentID {
			failedEvents = append(failedEvents, event)
		}
	}
	if len(failedEvents) != 2 {
		t.Fatalf("segment_failed events = %d, want 2", len(failedEvents))
	}
	if failedEvents[1].Failure == nil || failedEvents[1].Failure.Attempts != 2 {
		t.Fatalf("latest segment_failed failure = %+v, want attempts 2", failedEvents[1].Failure)
	}

	rows, err := f.DB().Query("SELECT test, conclusion, job, log_url FROM train_failures WHERE segment_id = ? ORDER BY id", submitted.SegmentID)
	if err != nil {
		t.Fatalf("querying train_failures: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var count int
	for rows.Next() {
		var testName, conclusion, job, logURL string
		if err := rows.Scan(&testName, &conclusion, &job, &logURL); err != nil {
			t.Fatalf("scanning failure row: %v", err)
		}
		count++
		if testName != "TestCacheEvictionSecond" || conclusion != "failure" || job != "unit" || logURL != jobURL {
			t.Fatalf("failure row = test %q conclusion %q job %q log_url %q, want updated evidence", testName, conclusion, job, logURL)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating failure rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("failure rows = %d, want 1 updated row", count)
	}
}

func TestResourcesCrossTargetCapacity(t *testing.T) {
	const project = wi436Project
	concurrency := 1
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainConfig(func(c *train.Config) {
			c.AllowedTargets = []string{"main", "integ/*"}
			c.MaxConcurrentJobs = &concurrency
			c.PollInterval = 10 * time.Minute
			c.FailureTimeout = 24 * time.Hour
		}),
	)
	mainBase := wi436RemoteHead(t, f, project, "main")
	integHead := wi436CreateBranch(t, f, project, mainBase, "integ/a", map[string]string{"integ.txt": "target\n"})
	headMain := wi436CreateBranch(t, f, project, mainBase, "train/main/res-l3-main", map[string]string{"resources.txt": "l3-main\n"})
	headInteg := wi436CreateBranch(t, f, project, integHead, "train/integ/a/res-l3-integ", map[string]string{"resources.txt": "l3-integ\n"})
	f.GitHub().SetProtection(project, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetProtection(project, "integ/a", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetChecks(project, mainBase, fakegithub.CheckRun{ID: 6201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 6202, HeadSHA: mainBase})
	f.GitHub().SetChecks(project, integHead, fakegithub.CheckRun{ID: 6211, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 6212, HeadSHA: integHead})
	wi436StartProject(t, f, project)

	for _, item := range []struct{ target, base string }{{"main", mainBase}, {"integ/a", integHead}} {
		status := f.Status(project, item.target)
		if status.TargetHead != item.base || status.NextBase != item.base {
			t.Fatalf("target %s head/next_base = %s/%s, want %s", item.target, status.TargetHead, status.NextBase, item.base)
		}
	}

	submissions := []map[string]any{
		{"target": "main", "branch": "train/main/res-l3-main", "head": headMain, "base": mainBase, "tag": "resources", "requested_by": "session-resources"},
		{"target": "integ/a", "branch": "train/integ/a/res-l3-integ", "head": headInteg, "base": integHead, "tag": "resources", "requested_by": "session-resources"},
	}
	type result struct {
		status int
		body   []byte
		err    error
	}
	results := make([]result, len(submissions))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range submissions {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			path := wi436ProjectPath("/api/v1/trains/submit", project)
			res, err := f.DoRequest(http.MethodPost, path, nil, submissions[index])
			results[index] = result{status: res.Status, body: res.Body, err: err}
		}(i)
	}
	close(start)
	wg.Wait()
	segmentIDs := map[string]int64{}
	for i, res := range results {
		if res.err != nil || res.status != http.StatusOK {
			t.Fatalf("concurrent submit %d = status %d err %v body %s", i, res.status, res.err, res.body)
		}
		var out train.SubmitResponse
		if err := json.Unmarshal(res.body, &out); err != nil {
			t.Fatalf("decoding submit %d: %v", i, err)
		}
		if out.State != "accepted" {
			t.Fatalf("submit %d state = %q, want accepted", i, out.State)
		}
		target := submissions[i]["target"].(string)
		segmentIDs[target] = out.SegmentID
	}
	// Submissions enqueue work; one tick admits the first target and leaves the
	// other blocked on the shared hosted pool.
	for attempt := 0; attempt < 6; attempt++ {
		wi436Sync(t, f, project, "main")
		for _, target := range []string{"main", "integ/a"} {
			if _, ok := wi436TryStatus(f, project, target); !ok {
				break
			}
		}
		if wi436OneCheckingOneAccepted(f, project, segmentIDs) {
			break
		}
	}
	wi436WaitStatus(t, f, project, "main", func(train.StatusResponse) bool {
		return wi436OneCheckingOneAccepted(f, project, segmentIDs)
	})

	statuses := map[string]train.StatusResponse{}
	for _, target := range []string{"main", "integ/a"} {
		status := f.Status(project, target)
		if len(status.Segments) != 1 {
			t.Fatalf("target %s open segments = %+v, want 1", target, status.Segments)
		}
		statuses[target] = status
		res := status.Resources["hosted"]
		if res.MaxConcurrentJobs == nil || *res.MaxConcurrentJobs != 1 || res.InProgress == nil || *res.InProgress != 0 || res.Pending != 1 || res.Available == nil || *res.Available != 0 {
			t.Fatalf("target %s hosted resources = %+v, want max=1 in_progress=0 pending=1 available=0", target, res)
		}
	}
	var winnerTarget, loserTarget string
	var winnerSeg, loserSeg train.SegmentStatus
	for _, target := range []string{"main", "integ/a"} {
		seg, ok := wi436Segment(statuses[target], segmentIDs[target])
		if !ok {
			t.Fatalf("segment %d missing from target %s", segmentIDs[target], target)
		}
		switch seg.State {
		case "checking":
			winnerTarget, winnerSeg = target, seg
		case "accepted":
			loserTarget, loserSeg = target, seg
		default:
			t.Fatalf("target %s segment %d state = %q, want checking or accepted", target, seg.SegmentID, seg.State)
		}
	}
	if winnerTarget == "" || loserTarget == "" {
		t.Fatalf("winner=%q loser=%q, want one checking and one accepted", winnerTarget, loserTarget)
	}
	if winnerSeg.CheckPR == nil {
		t.Fatalf("winner segment %d has nil check_pr", winnerSeg.SegmentID)
	}
	if loserSeg.BlockedBy != "resources" {
		t.Fatalf("loser blocked_by = %q, want resources", loserSeg.BlockedBy)
	}
	if loserSeg.BlockedDetail == nil || *loserSeg.BlockedDetail != "pool=hosted demand=1 available=0" {
		t.Fatalf("loser blocked_detail = %v, want pool=hosted demand=1 available=0", loserSeg.BlockedDetail)
	}

	cancel := wi436Cancel(t, f, project, winnerSeg.SegmentID, "release capacity")
	if len(cancel.VoidedSegments) != 1 || cancel.VoidedSegments[0] != winnerSeg.SegmentID {
		t.Fatalf("cancel %d voided_segments = %v, want [%d]", winnerSeg.SegmentID, cancel.VoidedSegments, winnerSeg.SegmentID)
	}
	for attempt := 0; attempt < 4; attempt++ {
		wi436Sync(t, f, project, loserTarget)
		status, ok := wi436TryStatus(f, project, loserTarget)
		if !ok || len(status.Segments) != 1 {
			continue
		}
		seg := status.Segments[0]
		if seg.State == "checking" && seg.CheckPR != nil {
			break
		}
	}
	finalStatus := f.Status(project, loserTarget)
	if len(finalStatus.Segments) != 1 {
		t.Fatalf("loser target segments = %+v, want 1", finalStatus.Segments)
	}
	finalSeg := finalStatus.Segments[0]
	if finalSeg.SegmentID != loserSeg.SegmentID || finalSeg.State != "checking" || finalSeg.CheckPR == nil {
		t.Fatalf("loser segment after capacity release = %+v, want checking with check_pr", finalSeg)
	}
}

func wi436OneCheckingOneAccepted(f *trainFixture, project string, ids map[string]int64) bool {
	checking, accepted := 0, 0
	for _, target := range []string{"main", "integ/a"} {
		status, ok := wi436TryStatus(f, project, target)
		if !ok || len(status.Segments) != 1 {
			return false
		}
		seg, ok := wi436Segment(status, ids[target])
		if !ok {
			return false
		}
		switch seg.State {
		case "checking":
			if seg.CheckPR == nil {
				return false
			}
			checking++
		case "accepted":
			accepted++
		default:
			return false
		}
	}
	return checking == 1 && accepted == 1
}
