package l3

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

const (
	normalProject = "example/project"
	normalTimeout = 30 * time.Second
)

type normalSubmitRequest struct {
	Target      string `json:"target"`
	Branch      string `json:"branch"`
	Head        string `json:"head"`
	Base        string `json:"base"`
	Tag         string `json:"tag,omitempty"`
	RequestedBy string `json:"requested_by"`
	Mode        string `json:"mode,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func normalStart(t *testing.T, extra ...trainFixtureOption) (*trainFixture, string) {
	t.Helper()
	options := []trainFixtureOption{
		withTrainWritable(normalProject),
		withTrainFixtureTimeout(normalTimeout),
	}
	options = append(options, extra...)
	f := newTrainFixture(t, options...)
	base, ok := f.Repo(normalProject).RemoteHead("main")
	if !ok {
		t.Fatal("sandbox remote has no main branch")
	}
	f.GitHub().SetProtection(normalProject, "main",
		fakegithub.RequiredCheck{Context: "unit", AppID: 1},
		fakegithub.RequiredCheck{Context: "lint", AppID: 1},
	)
	f.GitHub().SetChecks(normalProject, base,
		fakegithub.CheckRun{ID: 9101, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9102},
		fakegithub.CheckRun{ID: 9103, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9104},
	)
	f.Start()
	f.Register(normalProject, "main")
	f.SyncTrain(normalProject, "main")
	return f, base
}

func normalSync(t *testing.T, f *trainFixture) {
	t.Helper()
	f.SyncTrain(normalProject, "main")
}

func normalStatus(f *trainFixture) train.StatusResponse {
	return f.Status(normalProject, "main")
}

func normalSubmit(t *testing.T, f *trainFixture, branch, head, base, tag, requestedBy string) train.SubmitResponse {
	t.Helper()
	// Submit as the notify session so segment notifications reach it through
	// SegmentSessionID, since segment events do not consult task owners.
	headers := map[string]string{"Devflow-Session": f.NotifySession(normalProject).Key()}
	res := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/submit", normalProject), headers, normalSubmitRequest{
		Target:      "main",
		Branch:      branch,
		Head:        head,
		Base:        base,
		Tag:         tag,
		RequestedBy: requestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("train.submit %s answered %d: %s", branch, res.Status, res.Body)
	}
	var response train.SubmitResponse
	res.DecodeJSON(t, &response)
	return response
}

func normalRetry(t *testing.T, f *trainFixture, id int64, requestedBy string) train.RetryResponse {
	t.Helper()
	res := f.Request(http.MethodPost, trainFixtureProjectPath(fmt.Sprintf("/api/v1/trains/segments/%d/retry", id), normalProject), nil, map[string]string{
		"requested_by": requestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("train.retry(%d) answered %d: %s", id, res.Status, res.Body)
	}
	var response train.RetryResponse
	res.DecodeJSON(t, &response)
	return response
}

func normalCancel(t *testing.T, f *trainFixture, id int64, reason, requestedBy string) train.CancelResponse {
	t.Helper()
	res := f.Request(http.MethodPost, trainFixtureProjectPath(fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id), normalProject), nil, map[string]string{
		"reason":       reason,
		"requested_by": requestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("train.cancel(%d) answered %d: %s", id, res.Status, res.Body)
	}
	var response train.CancelResponse
	res.DecodeJSON(t, &response)
	return response
}

func normalReport(t *testing.T, f *trainFixture) train.ReportResponse {
	t.Helper()
	res := f.Request(http.MethodGet, trainFixtureProjectPath("/api/v1/trains/targets/main/report", normalProject), nil, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("train.report answered %d: %s", res.Status, res.Body)
	}
	var report train.ReportResponse
	res.DecodeJSON(t, &report)
	return report
}

func normalEvents(t *testing.T, f *trainFixture) train.EventsPage {
	t.Helper()
	return f.Events(normalProject, "main", 0, 1000)
}

func normalRequireEvent(t *testing.T, events []train.Event, typ string, match func(train.Event) bool) train.Event {
	t.Helper()
	for _, event := range events {
		if event.Type == typ && (match == nil || match(event)) {
			return event
		}
	}
	t.Fatalf("event %q not found in %+v", typ, events)
	return train.Event{}
}

func normalWaitSegmentState(t *testing.T, f *trainFixture, id int64, want string) {
	t.Helper()
	f.WaitSegment(normalProject, id, "state "+want, func(segment train.SegmentResponse) bool {
		return segment.State == want
	})
}

func normalLookupSegment(status train.StatusResponse, id int64) (train.SegmentStatus, bool) {
	for _, segment := range status.Segments {
		if segment.SegmentID == id {
			return segment, true
		}
	}
	return train.SegmentStatus{}, false
}

func normalWaitOpenSegment(t *testing.T, f *trainFixture, id int64, cond func(train.SegmentStatus) bool) train.SegmentStatus {
	t.Helper()
	var got train.SegmentStatus
	f.WaitFor(fmt.Sprintf("segment %d condition", id), func() bool {
		segment, ok := normalLookupSegment(normalStatus(f), id)
		if !ok {
			return false
		}
		if cond == nil || cond(segment) {
			got = segment
			return true
		}
		return false
	})
	return got
}

func normalWaitChecking(t *testing.T, f *trainFixture, id int64) train.SegmentStatus {
	t.Helper()
	normalSync(t, f)
	return normalWaitOpenSegment(t, f, id, func(segment train.SegmentStatus) bool {
		return segment.State == "checking" && segment.CheckPR != nil
	})
}

func normalRequestCount(f *trainFixture, method, path string) int {
	count := 0
	for _, request := range f.GitHub().Requests() {
		if request.Method == method && request.Path == path {
			count++
		}
	}
	return count
}

func normalPullCreateCount(f *trainFixture) int {
	return normalRequestCount(f, http.MethodPost, "/repos/"+normalProject+"/pulls")
}

func normalPullCloseRequested(f *trainFixture, number int) bool {
	path := fmt.Sprintf("/repos/%s/pulls/%d", normalProject, number)
	for _, request := range f.GitHub().Requests() {
		if request.Method != http.MethodPatch || request.Path != path {
			continue
		}
		var payload struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(request.Body, &payload); err != nil {
			continue
		}
		if payload.State == "closed" {
			return true
		}
	}
	return false
}

func normalFakePulls(f *trainFixture) map[int]fakegithub.PullRequest {
	pulls := make(map[int]fakegithub.PullRequest)
	for _, pull := range f.GitHub().PullRequests(normalProject) {
		pulls[pull.Number] = pull
	}
	return pulls
}

func normalClone(t *testing.T, f *trainFixture) string {
	t.Helper()
	return f.Repo(normalProject).Clone("normal-session")
}

func normalCommitBranch(t *testing.T, f *trainFixture, clone, branch, base string, files map[string]string) string {
	t.Helper()
	repo := f.Repo(normalProject)
	if _, err := repo.Git(clone, "checkout", "-q", "-B", branch, base); err != nil {
		t.Fatalf("git checkout -B %s %s: %v", branch, base, err)
	}
	head := repo.Commit(clone, files)
	repo.Push(clone, branch)
	return head
}

// TestNormalJourney covers sequential submission, ordered landing, check requests and the landing journey.
func TestNormalJourney(t *testing.T) {
	t.Run("sequential submission and landing", func(t *testing.T) {
		f, base := normalStart(t)
		clone := normalClone(t, f)
		initial := normalStatus(f)
		if initial.TargetHead != base || initial.NextBase != base || len(initial.Segments) != 0 {
			t.Fatalf("initial status = %+v, want empty queue at %s", initial, base)
		}

		branch1 := "train/main/normal-one"
		head1 := normalCommitBranch(t, f, clone, branch1, base, map[string]string{"normal/one.txt": "one\n"})
		submitted1 := normalSubmit(t, f, branch1, head1, base, "issue-101", "engineer/session-a")
		if submitted1.SegmentID <= 0 || submitted1.State != "accepted" || submitted1.Position != 1 {
			t.Fatalf("first submit = %+v, want accepted at position 1", submitted1)
		}
		if len(submitted1.VoidedSegments) != 0 {
			t.Fatalf("first submit voided_segments = %+v", submitted1)
		}

		afterFirst := normalStatus(f)
		if afterFirst.NextBase != head1 {
			t.Fatalf("next_base after first submit = %s, want %s", afterFirst.NextBase, head1)
		}
		if len(afterFirst.Segments) != 1 || afterFirst.Segments[0].SegmentID != submitted1.SegmentID {
			t.Fatalf("segments after first submit = %+v, want [%d]", afterFirst.Segments, submitted1.SegmentID)
		}
		if afterFirst.Segments[0].Tag != "issue-101" || afterFirst.Segments[0].RequestedBy != "engineer/session-a" {
			t.Fatalf("first segment association = %+v, want issue-101 by session-a", afterFirst.Segments[0])
		}

		branch2 := "train/main/normal-two"
		head2 := normalCommitBranch(t, f, clone, branch2, head1, map[string]string{"normal/two.txt": "two\n"})
		submitted2 := normalSubmit(t, f, branch2, head2, head1, "issue-102", "engineer/session-b")
		if submitted2.SegmentID <= submitted1.SegmentID || submitted2.State != "accepted" || submitted2.Position != 2 {
			t.Fatalf("second submit = %+v, want accepted at position 2 after %d", submitted2, submitted1.SegmentID)
		}
		if len(submitted2.VoidedSegments) != 0 {
			t.Fatalf("second submit voided_segments = %v, want empty", submitted2.VoidedSegments)
		}

		queued := normalStatus(f)
		wantOrder := []int64{submitted1.SegmentID, submitted2.SegmentID}
		gotOrder := make([]int64, len(queued.Segments))
		for i, segment := range queued.Segments {
			gotOrder[i] = segment.SegmentID
		}
		if !slices.Equal(gotOrder, wantOrder) {
			t.Fatalf("snapshot segment order = %v, want acceptance order %v", gotOrder, wantOrder)
		}
		if queued.Segments[1].Tag != "issue-102" || queued.Segments[1].RequestedBy != "engineer/session-b" {
			t.Fatalf("second segment association = %+v, want issue-102 by session-b", queued.Segments[1])
		}

		seg1 := normalWaitChecking(t, f, submitted1.SegmentID)
		seg2 := normalWaitChecking(t, f, submitted2.SegmentID)
		pr1, pr2 := *seg1.CheckPR, *seg2.CheckPR
		if pr1 == pr2 {
			t.Fatalf("check requests share pr number %d", pr1)
		}
		if creates := normalPullCreateCount(f); creates != 2 {
			t.Fatalf("check request creates = %d, want 2", creates)
		}
		pulls := normalFakePulls(f)
		for _, item := range []struct {
			pr     int
			prefix string
		}{{pr1, "issue-101 "}, {pr2, "issue-102 "}} {
			if title := pulls[item.pr].Title; !strings.HasPrefix(title, item.prefix) {
				t.Fatalf("check request %d title = %q, want prefix %q", item.pr, title, item.prefix)
			}
		}

		f.GitHub().SetChecks(normalProject, head1,
			fakegithub.CheckRun{ID: 9201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9301},
			fakegithub.CheckRun{ID: 9202, Name: "lint", AppID: 1, Status: "in_progress", CheckSuiteID: 9302},
		)
		f.GitHub().SetChecks(normalProject, head2,
			fakegithub.CheckRun{ID: 9211, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9311},
			fakegithub.CheckRun{ID: 9212, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9312},
		)
		normalSync(t, f)

		waiting, ok := normalLookupSegment(normalStatus(f), submitted1.SegmentID)
		if !ok || waiting.State != "checking" || waiting.BlockedBy != "waiting_for_check" {
			t.Fatalf("segment 1 with incomplete required checks = %+v (found=%t), want checking/waiting_for_check", waiting, ok)
		}
		second, ok := normalLookupSegment(normalStatus(f), submitted2.SegmentID)
		if !ok || second.State != "passed" || second.BlockedBy != "predecessor_not_landed" {
			t.Fatalf("segment 2 = %+v (found=%t), want passed blocked by predecessor", second, ok)
		}
		if remote, ok := f.Repo(normalProject).RemoteHead("main"); !ok || remote != base {
			t.Fatalf("remote main before segment 1 passes = %s (ok=%t), want %s", remote, ok, base)
		}

		f.GitHub().SetChecks(normalProject, head1,
			fakegithub.CheckRun{ID: 9203, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9301},
			fakegithub.CheckRun{ID: 9204, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9302},
		)
		normalSync(t, f)
		normalWaitSegmentState(t, f, submitted1.SegmentID, "landed")
		normalSync(t, f)
		normalWaitSegmentState(t, f, submitted2.SegmentID, "landed")

		final := normalStatus(f)
		if final.TargetHead != head2 || final.NextBase != head2 || len(final.Segments) != 0 {
			t.Fatalf("final status = %+v, want target/next_base %s with no open segments", final, head2)
		}
		if remote, ok := f.Repo(normalProject).RemoteHead("main"); !ok || remote != head2 {
			t.Fatalf("remote main after landing = %s (ok=%t), want %s", remote, ok, head2)
		}

		events := normalEvents(t, f).Events
		accepted1 := normalRequireEvent(t, events, "segment_accepted", func(event train.Event) bool {
			return event.SegmentID == submitted1.SegmentID
		})
		if accepted1.Branch != branch1 || accepted1.Base != base || accepted1.Head != head1 ||
			accepted1.Tag != "issue-101" || accepted1.RequestedBy != "engineer/session-a" {
			t.Fatalf("segment 1 accepted event = %+v", accepted1)
		}
		accepted2 := normalRequireEvent(t, events, "segment_accepted", func(event train.Event) bool {
			return event.SegmentID == submitted2.SegmentID
		})
		if accepted2.Base != head1 || accepted2.Head != head2 || accepted2.Tag != "issue-102" ||
			accepted2.RequestedBy != "engineer/session-b" {
			t.Fatalf("segment 2 accepted event = %+v", accepted2)
		}

		var landedEvents []train.Event
		for _, event := range events {
			if event.Type == "segment_landed" {
				landedEvents = append(landedEvents, event)
			}
		}
		if len(landedEvents) != 2 {
			t.Fatalf("segment_landed events = %d, want 2: %+v", len(landedEvents), landedEvents)
		}
		if landedEvents[0].SegmentID != submitted1.SegmentID || landedEvents[0].Base != base || landedEvents[0].Head != head1 {
			t.Fatalf("first landed event = %+v, want segment 1 %s..%s", landedEvents[0], base, head1)
		}
		if landedEvents[1].SegmentID != submitted2.SegmentID || landedEvents[1].Base != head1 || landedEvents[1].Head != head2 {
			t.Fatalf("second landed event = %+v, want segment 2 %s..%s", landedEvents[1], head1, head2)
		}

		for _, item := range []struct {
			branch string
			pr     int
		}{{branch1, pr1}, {branch2, pr2}} {
			if !normalPullCloseRequested(f, item.pr) {
				t.Fatalf("check request %d for %s was not closed through fake GitHub", item.pr, item.branch)
			}
			path := "/repos/" + normalProject + "/git/refs/heads/" + item.branch
			if count := normalRequestCount(f, http.MethodDelete, path); count != 1 {
				t.Fatalf("branch delete requests for %s = %d, want 1", item.branch, count)
			}
			if sha, ok := f.Repo(normalProject).RemoteHead(item.branch); ok {
				t.Fatalf("remote branch %s still exists at %s after landing", item.branch, sha)
			}
		}
		for number, pull := range normalFakePulls(f) {
			if pull.State != "closed" {
				t.Fatalf("fake pull %d state = %q, want closed", number, pull.State)
			}
		}
	})

	t.Run("journey land a change", func(t *testing.T) {
		f, base := normalStart(t)
		watcher := f.NotifySession(normalProject)
		var notifyAfter int64
		clone := normalClone(t, f)
		status := normalStatus(f)
		if status.TargetHead != base || status.NextBase != base || len(status.Segments) != 0 {
			t.Fatalf("step 1 status = %+v, want target and next_base %s", status, base)
		}

		branch := "train/main/journey"
		head := normalCommitBranch(t, f, clone, branch, base, map[string]string{"src/feature.txt": "feature\n"})
		submitted := normalSubmit(t, f, branch, head, status.NextBase, "issue-61", "engineer/session-a")
		if submitted.SegmentID <= 0 || submitted.State != "accepted" || submitted.Position != 1 {
			t.Fatalf("step 3 submit = %+v, want accepted at position 1", submitted)
		}
		if len(submitted.VoidedSegments) != 0 {
			t.Fatalf("submit voided_segments = %v, want empty", submitted.VoidedSegments)
		}

		checking := normalWaitChecking(t, f, submitted.SegmentID)
		pr := *checking.CheckPR
		runURL := "https://example.test/runs/9401"
		jobURL := "https://example.test/jobs/9501"
		f.GitHub().SetChecks(normalProject, head,
			fakegithub.CheckRun{ID: 9201, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 9301, HeadSHA: head},
			fakegithub.CheckRun{ID: 9211, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9302, HeadSHA: head},
		)
		f.GitHub().SetWorkflowRuns(normalProject, fakegithub.WorkflowRun{
			ID: 9401, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: head,
			CheckSuiteID: 9301, RunAttempt: 1, URL: runURL, PullRequests: []int{pr},
		})
		f.GitHub().SetJobs(normalProject, 9401, fakegithub.Job{
			ID: 9501, RunID: 9401, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"}, URL: jobURL,
		})
		normalSync(t, f)

		// normalSync waits for train actions to finish; the check poll commits
		// run_started before its action completes, so it is already stored here.
		started := normalRequireEvent(t, normalEvents(t, f).Events, "run_started", func(event train.Event) bool {
			return event.SegmentID == submitted.SegmentID
		})
		if started.SegmentID != submitted.SegmentID || started.RunID != 9401 ||
			started.Trigger != "initial" || started.RunURL != runURL {
			t.Fatalf("step 5 run_started event = %+v", started)
		}

		f.GitHub().SetChecks(normalProject, head,
			fakegithub.CheckRun{ID: 9202, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9301, HeadSHA: head, DetailsURL: "https://example.test/checks/9202"},
			fakegithub.CheckRun{ID: 9212, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9302, HeadSHA: head},
		)
		f.GitHub().SetWorkflowRuns(normalProject, fakegithub.WorkflowRun{
			ID: 9401, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head,
			CheckSuiteID: 9301, RunAttempt: 1, URL: runURL, PullRequests: []int{pr},
		})
		f.GitHub().SetJobs(normalProject, 9401, fakegithub.Job{
			ID: 9501, RunID: 9401, Name: "unit", Status: "completed", Conclusion: "failure",
			Labels: []string{"ubuntu-latest"}, URL: jobURL,
		})
		f.GitHub().SetJobLog(normalProject, 9501, "=== RUN   TestJourneyFailure\n--- FAIL: TestJourneyFailure (0.01s)\n")
		normalSync(t, f)

		failed := normalWaitOpenSegment(t, f, submitted.SegmentID, func(segment train.SegmentStatus) bool {
			return segment.State == "failed"
		})
		if failed.Failure == nil {
			t.Fatalf("failed segment %d has no failure evidence", submitted.SegmentID)
		}
		if failed.BlockedBy != "failure_pending" {
			t.Fatalf("failed segment blocked_by = %q, want failure_pending", failed.BlockedBy)
		}
		if len(failed.Failure.Checks) != 1 {
			t.Fatalf("failure checks = %+v, want one", failed.Failure.Checks)
		}
		check := failed.Failure.Checks[0]
		if check.Check != "unit" || check.AppID != 1 || check.Source != "check_run" ||
			check.RunID == nil || *check.RunID != 9401 ||
			check.Job == nil || *check.Job != "unit" ||
			check.Conclusion == nil || *check.Conclusion != "failure" ||
			check.LogURL == nil || *check.LogURL != jobURL ||
			!slices.Equal(check.Tests, []string{"TestJourneyFailure"}) {
			t.Fatalf("step 6 failure check = %+v", check)
		}
		if !slices.Equal(failed.Failure.DiffFiles, []string{"src/feature.txt"}) ||
			failed.Failure.DiffFileCount != 1 || failed.Failure.Attempts != 1 {
			t.Fatalf("step 6 failure diff/attempts = %+v", failed.Failure)
		}
		if count := normalRequestCount(f, http.MethodGet, "/repos/"+normalProject+"/actions/jobs/9501/logs"); count == 0 {
			t.Fatalf("service did not read failed job log 9501")
		}
		failedNotif := f.WaitNotification(watcher, &notifyAfter,
			fmt.Sprintf("segment %d segment-failed notification", submitted.SegmentID),
			func(n testkit.Notification) bool {
				return n.Project == normalProject && n.Event == "segment-failed" && n.Train != nil &&
					n.Train.Target == "main" && n.Train.SegmentID != nil && *n.Train.SegmentID == submitted.SegmentID
			})
		failedSegment := f.SegmentForNotification(normalProject, failedNotif)
		if failedSegment.SegmentID != submitted.SegmentID || failedSegment.State != "failed" {
			t.Fatalf("segment from segment-failed notification = %+v, want segment %d failed", failedSegment, submitted.SegmentID)
		}
		failedEvent := f.EventForNotification(normalProject, failedNotif)
		if failedEvent.Type != "segment_failed" || failedEvent.SegmentID != submitted.SegmentID {
			t.Fatalf("event for segment-failed notification = %+v, want segment_failed for segment %d", failedEvent, submitted.SegmentID)
		}
		if failedNotif.Train == nil || failedEvent.ID != failedNotif.Train.EventID ||
			failedNotif.Train.SegmentID == nil || *failedNotif.Train.SegmentID != submitted.SegmentID {
			t.Fatalf("segment-failed notification %+v does not match event %+v", failedNotif, failedEvent)
		}

		retried := normalRetry(t, f, submitted.SegmentID, "engineer/session-a")
		if retried.State != "checking" {
			t.Fatalf("step 7 retry response = %+v, want checking", retried)
		}
		f.WaitTrainIdle()
		if count := normalRequestCount(f, http.MethodPost, "/repos/"+normalProject+"/actions/runs/9401/rerun-failed-jobs"); count != 1 {
			t.Fatalf("rerun-failed-jobs requests = %d, want 1", count)
		}

		f.GitHub().SetChecks(normalProject, head,
			fakegithub.CheckRun{ID: 9203, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9301, HeadSHA: head},
			fakegithub.CheckRun{ID: 9213, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9302, HeadSHA: head},
		)
		f.GitHub().SetWorkflowRuns(normalProject, fakegithub.WorkflowRun{
			ID: 9401, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadSHA: head,
			CheckSuiteID: 9301, RunAttempt: 2, URL: runURL, PullRequests: []int{pr},
		})
		f.GitHub().SetJobs(normalProject, 9401, fakegithub.Job{
			ID: 9501, RunID: 9401, Name: "unit", Status: "completed", Conclusion: "success",
			Labels: []string{"ubuntu-latest"}, URL: jobURL,
		})
		normalSync(t, f)
		normalWaitSegmentState(t, f, submitted.SegmentID, "landed")

		landed := normalRequireEvent(t, normalEvents(t, f).Events, "segment_landed", func(event train.Event) bool {
			return event.SegmentID == submitted.SegmentID
		})
		if landed.SegmentID != submitted.SegmentID || landed.Base != base || landed.Head != head {
			t.Fatalf("step 9 landing event = %+v, want %s..%s", landed, base, head)
		}

		report := normalReport(t, f)
		foundRange := false
		for _, entry := range report.Landed {
			if entry.SegmentID == submitted.SegmentID {
				if entry.Base != base || entry.Head != head {
					t.Fatalf("report landed range = %s..%s, want %s..%s", entry.Base, entry.Head, base, head)
				}
				foundRange = true
			}
		}
		if !foundRange {
			t.Fatalf("report landed %+v missing segment %d", report.Landed, submitted.SegmentID)
		}

		final := normalStatus(f)
		if final.TargetHead != head || final.NextBase != head || len(final.Segments) != 0 {
			t.Fatalf("step 8/9 status = %+v, want target/next_base %s and empty queue", final, head)
		}
		if remote, ok := f.Repo(normalProject).RemoteHead("main"); !ok || remote != head {
			t.Fatalf("remote main = %s (ok=%t), want %s", remote, ok, head)
		}
		if !normalPullCloseRequested(f, pr) {
			t.Fatalf("check request %d was not closed", pr)
		}
		if count := normalRequestCount(f, http.MethodDelete, "/repos/"+normalProject+"/git/refs/heads/"+branch); count != 1 {
			t.Fatalf("branch delete requests = %d, want 1", count)
		}
		if sha, ok := f.Repo(normalProject).RemoteHead(branch); ok {
			t.Fatalf("remote branch %s still exists at %s after landing", branch, sha)
		}
		if state := normalFakePulls(f)[pr]; state.State != "closed" {
			t.Fatalf("fake pull %d state = %q, want closed", pr, state.State)
		}
	})

	t.Run("cancel failed segment and rebuild on new base", func(t *testing.T) {
		f, base := normalStart(t)
		clone := normalClone(t, f)

		firstBranch := "train/main/rebuild-one"
		firstHead := normalCommitBranch(t, f, clone, firstBranch, base, map[string]string{"rebuild/feature.txt": "feature\n"})
		first := normalSubmit(t, f, firstBranch, firstHead, base, "issue-62", "engineer/session-a")
		if first.SegmentID <= 0 || first.State != "accepted" || first.Position != 1 {
			t.Fatalf("first submit = %+v, want accepted at position 1", first)
		}
		normalWaitChecking(t, f, first.SegmentID)
		f.GitHub().SetChecks(normalProject, firstHead,
			fakegithub.CheckRun{ID: 9251, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9351, HeadSHA: firstHead},
			fakegithub.CheckRun{ID: 9252, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9352, HeadSHA: firstHead},
		)
		normalSync(t, f)
		normalWaitOpenSegment(t, f, first.SegmentID, func(segment train.SegmentStatus) bool {
			return segment.State == "failed"
		})

		cancelled := normalCancel(t, f, first.SegmentID, "rebuild against current next_base", "engineer/session-a")
		if cancelled.NextBase != base || !slices.Equal(cancelled.VoidedSegments, []int64{first.SegmentID}) {
			t.Fatalf("cancel response = %+v, want next_base %s voiding [%d]", cancelled, base, first.SegmentID)
		}
		f.WaitTrainIdle()
		normalWaitSegmentState(t, f, first.SegmentID, "voided")

		secondBranch := "train/main/rebuild-two"
		secondHead := normalCommitBranch(t, f, clone, secondBranch, base, map[string]string{"rebuild/feature.txt": "feature\n"})
		if secondHead == firstHead {
			t.Fatalf("rebuilt head %q equals first head", secondHead)
		}
		second := normalSubmit(t, f, secondBranch, secondHead, base, "issue-62", "engineer/session-a")
		if second.SegmentID <= first.SegmentID || second.State != "accepted" || second.Position != 1 {
			t.Fatalf("rebuilt submit = %+v, want accepted after segment %d at position 1", second, first.SegmentID)
		}
		normalWaitChecking(t, f, second.SegmentID)
		f.GitHub().SetChecks(normalProject, secondHead,
			fakegithub.CheckRun{ID: 9261, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9361, HeadSHA: secondHead},
			fakegithub.CheckRun{ID: 9262, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9362, HeadSHA: secondHead},
		)
		normalSync(t, f)
		normalWaitSegmentState(t, f, second.SegmentID, "landed")
		if remote, ok := f.Repo(normalProject).RemoteHead("main"); !ok || remote != secondHead {
			t.Fatalf("remote main after rebuilt landing = %q (ok=%t), want %s", remote, ok, secondHead)
		}
		landed := normalRequireEvent(t, normalEvents(t, f).Events, "segment_landed", func(event train.Event) bool {
			return event.SegmentID == second.SegmentID
		})
		if landed.Base != base || landed.Head != secondHead {
			t.Fatalf("rebuilt landed event = %+v, want %s..%s", landed, base, secondHead)
		}
	})
}

const unrelatedProject = normalProject

func unrelatedStart(t *testing.T, setup func(f *trainFixture, base string)) (*trainFixture, string) {
	t.Helper()
	f := newTrainFixture(t,
		withTrainWritable(unrelatedProject),
		withTrainFixtureTimeout(normalTimeout),
	)
	base, ok := f.Repo(unrelatedProject).RemoteHead("main")
	if !ok {
		t.Fatal("sandbox remote has no main branch")
	}
	if setup != nil {
		setup(f, base)
	}
	f.Start()
	f.Register(unrelatedProject, "main")
	f.SyncTrain(unrelatedProject, "main")
	return f, base
}

func unrelatedSync(t *testing.T, f *trainFixture) {
	t.Helper()
	f.SyncTrain(unrelatedProject, "main")
}

func unrelatedStatus(f *trainFixture) train.StatusResponse {
	return f.Status(unrelatedProject, "main")
}

func unrelatedSubmit(t *testing.T, f *trainFixture, branch, head, base, tag, requestedBy string) train.SubmitResponse {
	t.Helper()
	res := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/submit", unrelatedProject), nil, normalSubmitRequest{
		Target:      "main",
		Branch:      branch,
		Head:        head,
		Base:        base,
		Tag:         tag,
		RequestedBy: requestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("train.submit answered %d: %s", res.Status, res.Body)
	}
	var response train.SubmitResponse
	res.DecodeJSON(t, &response)
	return response
}

func unrelatedWaitChecking(t *testing.T, f *trainFixture, id int64) train.SegmentStatus {
	t.Helper()
	unrelatedSync(t, f)
	var got train.SegmentStatus
	f.WaitFor(fmt.Sprintf("segment %d checking with check_pr", id), func() bool {
		segment, ok := normalLookupSegment(unrelatedStatus(f), id)
		if !ok || segment.State != "checking" || segment.CheckPR == nil {
			return false
		}
		got = segment
		return true
	})
	return got
}

func unrelatedWaitFailed(t *testing.T, f *trainFixture, id int64) train.SegmentStatus {
	t.Helper()
	var got train.SegmentStatus
	f.WaitFor(fmt.Sprintf("segment %d failed", id), func() bool {
		segment, ok := normalLookupSegment(unrelatedStatus(f), id)
		if !ok || segment.State != "failed" {
			return false
		}
		got = segment
		return true
	})
	return got
}

func unrelatedEvents(t *testing.T, f *trainFixture) []train.Event {
	t.Helper()
	return f.Events(unrelatedProject, "main", 0, 1000).Events
}

func unrelatedRequireEvent(t *testing.T, events []train.Event, typ string, match func(train.Event) bool) train.Event {
	t.Helper()
	return normalRequireEvent(t, events, typ, match)
}

func unrelatedRequestCount(f *trainFixture, method, pathPart string) int {
	count := 0
	for _, request := range f.GitHub().Requests() {
		if request.Method == method && strings.Contains(request.Path, pathPart) {
			count++
		}
	}
	return count
}

func unrelatedSegmentRunIDs(t *testing.T, f *trainFixture, segmentID int64) []int64 {
	t.Helper()
	rows, err := f.DB().Query("SELECT github_run_id FROM train_runs WHERE segment_id = ? ORDER BY id", segmentID)
	if err != nil {
		t.Fatalf("querying runs for segment %d: %v", segmentID, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scanning run id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating runs: %v", err)
	}
	return ids
}

func unrelatedSegmentCheckNames(t *testing.T, f *trainFixture, segmentID int64) []string {
	t.Helper()
	rows, err := f.DB().Query("SELECT name FROM train_check_runs WHERE segment_id = ? ORDER BY id", segmentID)
	if err != nil {
		t.Fatalf("querying check runs for segment %d: %v", segmentID, err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scanning check name: %v", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating check runs: %v", err)
	}
	return names
}

func unrelatedFailureTests(t *testing.T, f *trainFixture, segmentID int64) []string {
	t.Helper()
	rows, err := f.DB().Query("SELECT test FROM train_failures WHERE segment_id = ? ORDER BY id", segmentID)
	if err != nil {
		t.Fatalf("querying failures for segment %d: %v", segmentID, err)
	}
	defer func() { _ = rows.Close() }()
	var tests []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scanning failure test: %v", err)
		}
		tests = append(tests, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating failures: %v", err)
	}
	return tests
}

func unrelatedGitHubGET(t *testing.T, f *trainFixture, path string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, f.GitHub().URL()+path, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", path, err)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading GET %s response: %v", path, readErr)
	}
	if closeErr != nil {
		t.Fatalf("closing GET %s response: %v", path, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %s", path, resp.StatusCode, body)
	}
	return body
}

type unrelatedRunInfo struct {
	RunAttempt int    `json:"run_attempt"`
	Status     string `json:"status"`
}

type unrelatedJobInfo struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

func unrelatedFakeRun(t *testing.T, f *trainFixture, runID int64) unrelatedRunInfo {
	t.Helper()
	body := unrelatedGitHubGET(t, f, fmt.Sprintf("/repos/%s/actions/runs/%d", unrelatedProject, runID))
	var info unrelatedRunInfo
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatalf("decoding fake run %d %s: %v", runID, body, err)
	}
	return info
}

func unrelatedFakeJobs(t *testing.T, f *trainFixture, runID int64) map[int64]unrelatedJobInfo {
	t.Helper()
	body := unrelatedGitHubGET(t, f, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs", unrelatedProject, runID))
	var envelope struct {
		Jobs []unrelatedJobInfo `json:"jobs"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decoding fake jobs for run %d %s: %v", runID, body, err)
	}
	jobs := make(map[int64]unrelatedJobInfo, len(envelope.Jobs))
	for _, job := range envelope.Jobs {
		jobs[job.ID] = job
	}
	return jobs
}

func unrelatedEventCheckNames(event train.Event) []string {
	names := make([]string, 0, len(event.Failing))
	for _, failing := range event.Failing {
		names = append(names, failing.Check)
	}
	return names
}

func unrelatedPullCreateCount(f *trainFixture) int {
	return normalRequestCount(f, http.MethodPost, "/repos/"+unrelatedProject+"/pulls")
}

// TestUnrelatedWorkflow covers required-check workflow filtering and push-only target filtering.
func TestUnrelatedWorkflow(t *testing.T) {
	t.Run("declared required checks ignore unrelated segment workflow", func(t *testing.T) {
		f, base := unrelatedStart(t, func(f *trainFixture, base string) {
			f.GitHub().SetProtection(unrelatedProject, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
			f.GitHub().SetChecks(unrelatedProject, base, fakegithub.CheckRun{
				ID: 7111, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 7101,
			})
		})
		clone := f.Repo(unrelatedProject).Clone("unrelated-pass-session")
		branch := "train/main/unrelated-pass"
		head := normalCommitBranchFor(t, f, unrelatedProject, clone, branch, base, map[string]string{"unrelated/pass.txt": "ok\n"})
		submitted := unrelatedSubmit(t, f, branch, head, base, "issue-71", "engineer/session-a")
		checking := unrelatedWaitChecking(t, f, submitted.SegmentID)
		pr := *checking.CheckPR

		f.GitHub().SetChecks(unrelatedProject, head,
			fakegithub.CheckRun{ID: 7201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9301, HeadSHA: head},
			fakegithub.CheckRun{ID: 7202, Name: "deploy", AppID: 2, Status: "completed", Conclusion: "failure", CheckSuiteID: 9601, HeadSHA: head},
		)
		f.GitHub().SetWorkflowRuns(unrelatedProject,
			fakegithub.WorkflowRun{
				ID: 9401, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadSHA: head,
				CheckSuiteID: 9301, RunAttempt: 1, URL: "https://example.test/runs/9401", PullRequests: []int{pr},
			},
			fakegithub.WorkflowRun{
				ID: 9500, Name: "deploy-prod", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head,
				CheckSuiteID: 9601, RunAttempt: 1, URL: "https://example.test/runs/9500", PullRequests: []int{pr},
			},
		)
		f.GitHub().SetJobs(unrelatedProject, 9401, fakegithub.Job{ID: 9501, RunID: 9401, Name: "unit", Status: "completed", Conclusion: "success"})
		f.GitHub().SetJobs(unrelatedProject, 9500, fakegithub.Job{ID: 9510, RunID: 9500, Name: "unit", Status: "completed", Conclusion: "failure"})
		f.GitHub().SetJobLog(unrelatedProject, 9510, "--- FAIL: TestUnrelatedDeploy\n")
		unrelatedSync(t, f)
		normalWaitSegmentState(t, f, submitted.SegmentID, "landed")

		if ids := unrelatedSegmentRunIDs(t, f, submitted.SegmentID); !slices.Equal(ids, []int64{9401}) {
			t.Fatalf("recorded runs = %v, want only required run 9401", ids)
		}
		if names := unrelatedSegmentCheckNames(t, f, submitted.SegmentID); !slices.Equal(names, []string{"unit"}) {
			t.Fatalf("recorded check names = %v, want only unit", names)
		}
		if tests := unrelatedFailureTests(t, f, submitted.SegmentID); len(tests) != 0 {
			t.Fatalf("failure rows = %v, want none for unrelated failure", tests)
		}
		if count := unrelatedRequestCount(f, http.MethodGet, "/actions/jobs/9510/logs"); count != 0 {
			t.Fatalf("unrelated job log requests = %d, want 0", count)
		}
		if count := unrelatedRequestCount(f, http.MethodPost, "/rerun-failed-jobs"); count != 0 {
			t.Fatalf("rerun-failed-jobs requests = %d, want 0", count)
		}

		events := unrelatedEvents(t, f)
		for _, event := range events {
			if event.Type == "segment_failed" && event.SegmentID == submitted.SegmentID {
				t.Fatalf("unexpected segment_failed for unrelated workflow: %+v", event)
			}
		}
		unrelatedRequireEvent(t, events, "segment_passed", func(event train.Event) bool {
			return event.SegmentID == submitted.SegmentID
		})
		status := unrelatedStatus(f)
		if status.TargetHead != head || status.Broken != nil {
			t.Fatalf("final status = %+v, want healthy target at %s", status, head)
		}
	})

	t.Run("declared required checks ignore unrelated target workflow", func(t *testing.T) {
		f, base := unrelatedStart(t, func(f *trainFixture, base string) {
			f.GitHub().SetProtection(unrelatedProject, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
			f.GitHub().SetChecks(unrelatedProject, base,
				fakegithub.CheckRun{ID: 7301, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 7302, HeadSHA: base},
				fakegithub.CheckRun{ID: 7303, Name: "deploy", AppID: 2, Status: "completed", Conclusion: "failure", CheckSuiteID: 9601, HeadSHA: base},
			)
			f.GitHub().SetWorkflowRuns(unrelatedProject,
				fakegithub.WorkflowRun{
					ID: 9100, Name: "ci", Event: "push", Status: "completed", Conclusion: "success", HeadSHA: base,
					CheckSuiteID: 7302, RunAttempt: 1, URL: "https://example.test/runs/9100",
				},
				fakegithub.WorkflowRun{
					ID: 9500, Name: "deploy-prod", Event: "push", Status: "completed", Conclusion: "failure", HeadSHA: base,
					CheckSuiteID: 9601, RunAttempt: 1, URL: "https://example.test/runs/9500",
				},
			)
			f.GitHub().SetJobs(unrelatedProject, 9100, fakegithub.Job{ID: 9101, RunID: 9100, Name: "unit", Status: "completed", Conclusion: "success"})
			f.GitHub().SetJobs(unrelatedProject, 9500, fakegithub.Job{ID: 9510, RunID: 9500, Name: "unit", Status: "completed", Conclusion: "failure"})
			f.GitHub().SetJobLog(unrelatedProject, 9510, "--- FAIL: TestTargetUnrelated\n")
		})

		status := unrelatedStatus(f)
		if status.Broken != nil {
			t.Fatalf("target broken by unrelated workflow: %+v", status.Broken)
		}
		events := unrelatedEvents(t, f)
		for _, event := range events {
			if event.Type == "target_breakage_opened" {
				t.Fatalf("unexpected target_breakage_opened from unrelated workflow: %+v", event)
			}
		}
		if count := unrelatedRequestCount(f, http.MethodGet, "/actions/jobs/9510/logs"); count != 0 {
			t.Fatalf("unrelated target job log requests = %d, want 0", count)
		}

		clone := f.Repo(unrelatedProject).Clone("unrelated-target-session")
		branch := "train/main/unrelated-target"
		head := normalCommitBranchFor(t, f, unrelatedProject, clone, branch, base, map[string]string{"unrelated/target.txt": "ok\n"})
		submitted := unrelatedSubmit(t, f, branch, head, base, "issue-72", "engineer/session-a")
		if submitted.SegmentID <= 0 || submitted.State != "accepted" || submitted.Position != 1 {
			t.Fatalf("ordinary submit under healthy target = %+v, want accepted at position 1", submitted)
		}
	})

	t.Run("unrelated run with same job name is not evidence or rerun target", func(t *testing.T) {
		f, base := unrelatedStart(t, func(f *trainFixture, base string) {
			f.GitHub().SetProtection(unrelatedProject, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
			f.GitHub().SetChecks(unrelatedProject, base, fakegithub.CheckRun{
				ID: 7401, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 7402, HeadSHA: base,
			})
		})
		clone := f.Repo(unrelatedProject).Clone("unrelated-same-job-session")
		branch := "train/main/unrelated-same-job"
		head := normalCommitBranchFor(t, f, unrelatedProject, clone, branch, base, map[string]string{"unrelated/same-job.txt": "change\n"})
		submitted := unrelatedSubmit(t, f, branch, head, base, "issue-73", "engineer/session-a")
		checking := unrelatedWaitChecking(t, f, submitted.SegmentID)
		pr := *checking.CheckPR
		const requiredJobURL = "https://example.test/jobs/required-unit"
		const unrelatedJobURL = "https://example.test/jobs/unrelated-unit"

		f.GitHub().SetChecks(unrelatedProject, head,
			fakegithub.CheckRun{ID: 7501, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9301, HeadSHA: head},
			fakegithub.CheckRun{ID: 7502, Name: "deploy", AppID: 2, Status: "completed", Conclusion: "failure", CheckSuiteID: 9601, HeadSHA: head},
		)
		f.GitHub().SetWorkflowRuns(unrelatedProject,
			fakegithub.WorkflowRun{
				ID: 9401, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head,
				CheckSuiteID: 9301, RunAttempt: 1, URL: "https://example.test/runs/9401", PullRequests: []int{pr},
			},
			fakegithub.WorkflowRun{
				ID: 9500, Name: "deploy-prod", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head,
				CheckSuiteID: 9601, RunAttempt: 1, URL: "https://example.test/runs/9500", PullRequests: []int{pr},
			},
		)
		f.GitHub().SetJobs(unrelatedProject, 9401, fakegithub.Job{ID: 9501, RunID: 9401, Name: "unit", Status: "completed", Conclusion: "failure", URL: requiredJobURL})
		f.GitHub().SetJobs(unrelatedProject, 9500, fakegithub.Job{ID: 9510, RunID: 9500, Name: "unit", Status: "completed", Conclusion: "failure", URL: unrelatedJobURL})
		f.GitHub().SetJobLog(unrelatedProject, 9501, "--- FAIL: TestRequiredUnit\n")
		f.GitHub().SetJobLog(unrelatedProject, 9510, "--- FAIL: TestUnrelatedUnit\n")
		unrelatedSync(t, f)

		failed := unrelatedWaitFailed(t, f, submitted.SegmentID)
		if failed.Failure == nil || len(failed.Failure.Checks) != 1 {
			t.Fatalf("failure evidence = %+v, want one required check", failed.Failure)
		}
		check := failed.Failure.Checks[0]
		if check.Check != "unit" || check.RunID == nil || *check.RunID != 9401 ||
			check.Job == nil || *check.Job != "unit" ||
			check.LogURL == nil || *check.LogURL != requiredJobURL ||
			!slices.Equal(check.Tests, []string{"TestRequiredUnit"}) {
			t.Fatalf("failure check = %+v, want evidence from required run 9401", check)
		}
		if ids := unrelatedSegmentRunIDs(t, f, submitted.SegmentID); !slices.Equal(ids, []int64{9401}) {
			t.Fatalf("recorded runs = %v, want only required run 9401", ids)
		}
		if tests := unrelatedFailureTests(t, f, submitted.SegmentID); !slices.Equal(tests, []string{"TestRequiredUnit"}) {
			t.Fatalf("failure rows = %v, want only required test", tests)
		}
		if count := unrelatedRequestCount(f, http.MethodGet, "/actions/jobs/9510/logs"); count != 0 {
			t.Fatalf("unrelated job log requests = %d, want 0", count)
		}

		retryRes := f.Request(http.MethodPost, trainFixtureProjectPath(fmt.Sprintf("/api/v1/trains/segments/%d/retry", submitted.SegmentID), unrelatedProject), nil, map[string]string{
			"requested_by": "engineer/session-a",
		})
		if retryRes.Status != http.StatusOK {
			t.Fatalf("train.retry answered %d: %s", retryRes.Status, retryRes.Body)
		}
		var retried train.RetryResponse
		retryRes.DecodeJSON(t, &retried)
		if retried.State != "checking" {
			t.Fatalf("retry state = %q, want checking", retried.State)
		}
		f.WaitTrainIdle()

		requiredReruns := 0
		unrelatedReruns := 0
		for _, request := range f.GitHub().Requests() {
			if request.Method != http.MethodPost || !strings.HasSuffix(request.Path, "/rerun-failed-jobs") {
				continue
			}
			switch {
			case strings.Contains(request.Path, "/actions/runs/9401/"):
				requiredReruns++
			case strings.Contains(request.Path, "/actions/runs/9500/"):
				unrelatedReruns++
			default:
				t.Fatalf("unexpected rerun request %s %s", request.Method, request.Path)
			}
		}
		if requiredReruns != 1 || unrelatedReruns != 0 {
			t.Fatalf("rerun requests required/unrelated = %d/%d, want 1/0", requiredReruns, unrelatedReruns)
		}
		if requiredRun := unrelatedFakeRun(t, f, 9401); requiredRun.RunAttempt != 2 {
			t.Fatalf("required run attempt = %d, want 2", requiredRun.RunAttempt)
		}
		if unrelatedRun := unrelatedFakeRun(t, f, 9500); unrelatedRun.RunAttempt != 1 {
			t.Fatalf("unrelated run attempt = %d, want unchanged 1", unrelatedRun.RunAttempt)
		}
		if job := unrelatedFakeJobs(t, f, 9401)[9501]; job.Status != "queued" {
			t.Fatalf("required job status = %q, want queued", job.Status)
		}
		if job := unrelatedFakeJobs(t, f, 9500)[9510]; job.Status != "completed" || job.Conclusion != "failure" {
			t.Fatalf("unrelated job after retry = %+v, want untouched failure", job)
		}
	})

	t.Run("no protection ignores non-push target workflows and checks every push check", func(t *testing.T) {
		f, base := unrelatedStart(t, func(f *trainFixture, base string) {
			f.GitHub().SetChecks(unrelatedProject, base,
				fakegithub.CheckRun{ID: 9711, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9701, HeadSHA: base},
				fakegithub.CheckRun{ID: 9712, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9702, HeadSHA: base},
				fakegithub.CheckRun{ID: 9713, Name: "nightly", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9703, HeadSHA: base},
				fakegithub.CheckRun{ID: 9714, Name: "manual", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9704, HeadSHA: base},
			)
			f.GitHub().SetWorkflowRuns(unrelatedProject,
				fakegithub.WorkflowRun{ID: 9801, Name: "ci", Event: "push", Status: "completed", Conclusion: "success", HeadSHA: base, CheckSuiteID: 9701, RunAttempt: 1, URL: "https://example.test/runs/9801"},
				fakegithub.WorkflowRun{ID: 9802, Name: "lint", Event: "push", Status: "completed", Conclusion: "success", HeadSHA: base, CheckSuiteID: 9702, RunAttempt: 1, URL: "https://example.test/runs/9802"},
				fakegithub.WorkflowRun{ID: 9803, Name: "nightly", Event: "schedule", Status: "completed", Conclusion: "failure", HeadSHA: base, CheckSuiteID: 9703, RunAttempt: 1, URL: "https://example.test/runs/9803"},
				fakegithub.WorkflowRun{ID: 9804, Name: "manual", Event: "workflow_dispatch", Status: "completed", Conclusion: "failure", HeadSHA: base, CheckSuiteID: 9704, RunAttempt: 1, URL: "https://example.test/runs/9804"},
			)
			f.GitHub().SetJobs(unrelatedProject, 9801, fakegithub.Job{ID: 9811, RunID: 9801, Name: "unit", Status: "completed", Conclusion: "success"})
			f.GitHub().SetJobs(unrelatedProject, 9802, fakegithub.Job{ID: 9812, RunID: 9802, Name: "lint", Status: "completed", Conclusion: "success"})
			f.GitHub().SetJobs(unrelatedProject, 9803, fakegithub.Job{ID: 9813, RunID: 9803, Name: "nightly", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/9813"})
			f.GitHub().SetJobs(unrelatedProject, 9804, fakegithub.Job{ID: 9814, RunID: 9804, Name: "manual", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/9814"})
			f.GitHub().SetJobLog(unrelatedProject, 9813, "--- FAIL: TestNightly\n")
			f.GitHub().SetJobLog(unrelatedProject, 9814, "--- FAIL: TestManual\n")
		})

		status := unrelatedStatus(f)
		if status.Broken != nil {
			t.Fatalf("target broken by schedule or workflow_dispatch failure: %+v", status.Broken)
		}
		events := unrelatedEvents(t, f)
		for _, event := range events {
			if event.Type == "target_breakage_opened" {
				t.Fatalf("unexpected target_breakage_opened from non-push workflows: %+v", event)
			}
		}

		f.GitHub().SetChecks(unrelatedProject, base,
			fakegithub.CheckRun{ID: 9711, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9701, HeadSHA: base},
			fakegithub.CheckRun{ID: 9722, Name: "lint", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9702, HeadSHA: base},
			fakegithub.CheckRun{ID: 9713, Name: "nightly", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9703, HeadSHA: base},
			fakegithub.CheckRun{ID: 9714, Name: "manual", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9704, HeadSHA: base},
		)
		f.GitHub().SetWorkflowRuns(unrelatedProject,
			fakegithub.WorkflowRun{ID: 9801, Name: "ci", Event: "push", Status: "completed", Conclusion: "success", HeadSHA: base, CheckSuiteID: 9701, RunAttempt: 1, URL: "https://example.test/runs/9801"},
			fakegithub.WorkflowRun{ID: 9802, Name: "lint", Event: "push", Status: "completed", Conclusion: "failure", HeadSHA: base, CheckSuiteID: 9702, RunAttempt: 1, URL: "https://example.test/runs/9802"},
			fakegithub.WorkflowRun{ID: 9803, Name: "nightly", Event: "schedule", Status: "completed", Conclusion: "failure", HeadSHA: base, CheckSuiteID: 9703, RunAttempt: 1, URL: "https://example.test/runs/9803"},
			fakegithub.WorkflowRun{ID: 9804, Name: "manual", Event: "workflow_dispatch", Status: "completed", Conclusion: "failure", HeadSHA: base, CheckSuiteID: 9704, RunAttempt: 1, URL: "https://example.test/runs/9804"},
		)
		f.GitHub().SetJobs(unrelatedProject, 9802, fakegithub.Job{ID: 9812, RunID: 9802, Name: "lint", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/9812"})
		f.GitHub().SetJobLog(unrelatedProject, 9812, "--- FAIL: TestLint\n")
		unrelatedSync(t, f)

		f.WaitFor("target broken", func() bool {
			return unrelatedStatus(f).Broken != nil
		})
		broken := unrelatedStatus(f)
		var failingNames []string
		for _, failing := range broken.Broken.Failing {
			failingNames = append(failingNames, failing.Check)
		}
		if !slices.Equal(failingNames, []string{"lint"}) {
			t.Fatalf("broken failing checks = %v, want only push check lint", failingNames)
		}
		events = unrelatedEvents(t, f)
		opened := unrelatedRequireEvent(t, events, "target_breakage_opened", nil)
		if names := unrelatedEventCheckNames(opened); !slices.Equal(names, []string{"lint"}) {
			t.Fatalf("target_breakage_opened failing = %v, want only lint", names)
		}
		if count := unrelatedPullCreateCount(f); count != 0 {
			t.Fatalf("check request create requests = %d, want 0 for target-only checks", count)
		}
	})
}

func normalCommitBranchFor(t *testing.T, f *trainFixture, project, clone, branch, base string, files map[string]string) string {
	t.Helper()
	repo := f.Repo(project)
	if _, err := repo.Git(clone, "checkout", "-q", "-B", branch, base); err != nil {
		t.Fatalf("git checkout -B %s %s: %v", branch, base, err)
	}
	head := repo.Commit(clone, files)
	repo.Push(clone, branch)
	return head
}
