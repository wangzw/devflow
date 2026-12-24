package train

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainapi "github.com/wangzw/devflow/internal/train"
)

type cancelLogRecord struct {
	Level  string `json:"level"`
	Msg    string `json:"msg"`
	Module string `json:"module"`
	Error  string `json:"error"`
}

func cancelLogPath(h *testkit.Harness) string {
	return filepath.Join(h.DataDir(), "logs", "devflow.log")
}

func cancelLogLines(t *testing.T, h *testkit.Harness) []string {
	t.Helper()
	path := cancelLogPath(h)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("reading log file %s: %v", path, err)
	}
	text := string(data)
	if !strings.HasSuffix(text, "\n") {
		if idx := strings.LastIndexByte(text, '\n'); idx >= 0 {
			text = text[:idx+1]
		} else {
			text = ""
		}
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestCancelReturnsWhileSyncTargetHeadReadIsSlow checks that an HTTP cancel does not wait for a train.sync whose target head read is blocked by a GitHub request hook.
func TestCancelReturnsWhileSyncTargetHeadReadIsSlow(t *testing.T) {
	h := l2TrainStart(t, nil)
	base := l2TrainPrepareTarget(t, h, "main")
	const branch = "train/main/tick-slow-cancel"
	head := l2TrainCreateBranch(t, h, branch, base, map[string]string{"tick-slow-cancel.txt": "slow\n"})
	id := l2TrainSubmitSegment(t, h, "main", branch, head, base, "tick-slow-cancel")

	const branchPath = "/repos/example/project/git/ref/heads/main"
	entered, release := callerActionsBlockFirst(h, "GET "+branchPath, fakegithub.HookBefore)
	ctx, cancelSync := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancelSync()
	var syncResult l2TrainHTTPResult
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		syncResult = l2TrainSend(ctx, http.MethodPost, h.URL()+l2TrainPathWithProject(l2TrainTargetPath("main", "/sync")), "")
	}()
	t.Cleanup(func() {
		release()
		timer := time.NewTimer(l2TrainHangTimeout)
		defer timer.Stop()
		select {
		case <-syncDone:
			if syncResult.err != nil || syncResult.status != http.StatusOK {
				t.Errorf("slow train.sync status=%d err=%v body=%s", syncResult.status, syncResult.err, syncResult.body)
			}
		case <-timer.C:
			t.Error("slow train.sync did not finish")
		}
	})

	l2TrainWaitSignal(t, entered, "slow sync target head read hook")

	res := l2TrainDoWithin(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id), `{"reason":"stop while sync reads target head","requested_by":"ops"}`, l2TrainOperationWait)
	if res.status != http.StatusOK {
		t.Fatalf("POST cancel status = %d after %s, want 200, body=%s", res.status, res.elapsed, res.body)
	}
	if res.elapsed > l2TrainOperationWait {
		t.Fatalf("POST cancel returned after %s, want within %s", res.elapsed, l2TrainOperationWait)
	}
	document := l2TrainDecodeMap(t, res.body)
	rawVoided, _ := document["voided_segments"].([]any)
	if len(rawVoided) != 1 {
		t.Fatalf("cancel voided_segments = %#v, want [%d]", document["voided_segments"], id)
	}
	first, ok := rawVoided[0].(json.Number)
	if !ok {
		t.Fatalf("cancel voided_segments[0] = %#v, want integer", rawVoided[0])
	}
	if got, err := first.Int64(); err != nil || got != id {
		t.Fatalf("cancel voided_segments[0] = %v (err=%v), want %d", first, err, id)
	}
	if state := l2TrainGetSegment(t, h, id).State; state != "voided" {
		t.Errorf("segment %d state after cancel = %q, want voided", id, state)
	}
	release()
	l2TrainWaitSignal(t, syncDone, "slow train.sync")
	if syncResult.err != nil || syncResult.status != http.StatusOK {
		t.Fatalf("slow train.sync status=%d err=%v body=%s", syncResult.status, syncResult.err, syncResult.body)
	}
	h.WaitTrainIdle()
}

func callerActionStatusRaw(t *testing.T, h *testkit.Harness, target string) map[string]any {
	t.Helper()
	res := l2TrainDo(t, h, http.MethodGet, l2TrainTargetPath(target, "/status"), "")
	if res.status != http.StatusOK {
		t.Fatalf("GET train.status status = %d, body=%s", res.status, res.body)
	}
	return l2TrainDecodeMap(t, res.body)
}

func requirePausedObject(t *testing.T, raw map[string]any, wantSince time.Time, wantReason string) {
	t.Helper()
	paused, ok := raw["paused"].(map[string]any)
	if !ok {
		t.Fatalf("train.status paused = %#v, want pause object", raw["paused"])
	}
	if reason, _ := paused["reason"].(string); reason != wantReason {
		t.Errorf("train.status paused.reason = %q, want %q", reason, wantReason)
	}
	sinceText, _ := paused["since"].(string)
	since, err := time.Parse(time.RFC3339Nano, sinceText)
	if err != nil {
		t.Fatalf("train.status paused.since = %q: %v", sinceText, err)
	}
	if !since.Equal(wantSince) || since.Location() != time.UTC {
		t.Errorf("train.status paused.since = %v, want UTC %v", since, wantSince)
	}
}

// TestPauseResumeL2Path checks pause and resume over HTTP, including idempotent pause, paused status, intake blocking and lifecycle events.
func TestPauseResumeL2Path(t *testing.T) {
	h := l2TrainStart(t, nil)
	base := l2TrainPrepareTarget(t, h, "main")
	observer := l2TrainObserverFor(t, h, l2TrainProject)
	pauseAt := h.Clock().Now().UTC()
	status, document, body := l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath("main", "/pause"), map[string]any{
		"reason": "maintenance", "requested_by": "ops",
	})
	if status != http.StatusOK {
		t.Fatalf("POST train.pause status = %d, body=%s", status, body)
	}
	if state := l2TrainStringField(t, document, "state"); state != "paused" {
		t.Errorf("pause state = %q, want paused", state)
	}
	if reason := l2TrainStringField(t, document, "reason"); reason != "maintenance" {
		t.Errorf("pause reason = %q, want maintenance", reason)
	}
	pausedNotice := l2TrainWaitNotification(t, h, observer, "target-paused", l2TrainProject, "main", nil)
	sinceText := l2TrainStringField(t, document, "since")
	since, err := time.Parse(time.RFC3339Nano, sinceText)
	if err != nil || !since.Equal(pauseAt) || since.Location() != time.UTC {
		t.Errorf("pause since = %q (%v), want UTC %v", sinceText, err, pauseAt)
	}

	h.Clock().Advance(5 * time.Minute)
	status, repeat, repeatBody := l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath("main", "/pause"), map[string]any{
		"reason": "second reason", "requested_by": "ops-2",
	})
	if status != http.StatusOK {
		t.Fatalf("repeat POST train.pause status = %d, body=%s", status, repeatBody)
	}
	if state := l2TrainStringField(t, repeat, "state"); state != "paused" {
		t.Errorf("repeat pause state = %q, want paused", state)
	}
	if reason := l2TrainStringField(t, repeat, "reason"); reason != "maintenance" {
		t.Errorf("repeat pause reason = %q, want original maintenance", reason)
	}
	if got := l2TrainStringField(t, repeat, "since"); got != sinceText {
		t.Errorf("repeat pause since = %q, want original %q", got, sinceText)
	}
	requirePausedObject(t, callerActionStatusRaw(t, h, "main"), pauseAt, "maintenance")

	branch := "train/main/paused-submit"
	head := l2TrainCreateBranch(t, h, branch, base, map[string]string{"paused-submit.txt": "paused\n"})
	submitPayload := map[string]any{
		"target": "main", "branch": branch, "head": head, "base": base,
		"tag": "paused-submit", "requested_by": "session-a",
	}
	status, problemDoc, problemBody := l2TrainDoJSON(t, h, http.MethodPost, "/api/v1/trains/submit", submitPayload)
	if status != http.StatusConflict {
		t.Fatalf("POST train.submit while paused status = %d, want 409, body=%s", status, problemBody)
	}
	if title, _ := problemDoc["title"].(string); title != "target is paused" {
		t.Errorf("submit while paused title = %q, want target is paused, body=%s", title, problemBody)
	}

	resumedAt := h.Clock().Now().UTC()
	status, resumeDoc, resumeBody := l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath("main", "/resume"), map[string]any{
		"reason": "done", "requested_by": "ops",
	})
	if status != http.StatusOK {
		t.Fatalf("POST train.resume status = %d, body=%s", status, resumeBody)
	}
	if state := l2TrainStringField(t, resumeDoc, "state"); state != "running" {
		t.Errorf("resume state = %q, want running", state)
	}
	if raw := callerActionStatusRaw(t, h, "main"); raw["paused"] != false {
		t.Errorf("train.status paused after resume = %#v, want false", raw["paused"])
	}
	resumedNotice := l2TrainWaitNotification(t, h, observer, "target-resumed", l2TrainProject, "main", nil)

	status, submitDoc, submitBody := l2TrainDoJSON(t, h, http.MethodPost, "/api/v1/trains/submit", submitPayload)
	if status != http.StatusOK {
		t.Fatalf("POST train.submit after resume status = %d, body=%s", status, submitBody)
	}
	if state := l2TrainStringField(t, submitDoc, "state"); state != "accepted" {
		t.Errorf("submit after resume state = %q, want accepted", state)
	}

	status, retryResumeDoc, retryResumeBody := l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath("main", "/resume"), map[string]any{
		"reason": "again", "requested_by": "ops",
	})
	if status != http.StatusConflict {
		t.Fatalf("second POST train.resume status = %d, want 409, body=%s", status, retryResumeBody)
	}
	if title, _ := retryResumeDoc["title"].(string); title != "target is not paused" {
		t.Errorf("second resume title = %q, want target is not paused", title)
	}

	events := l2TrainTargetEvents(t, h, "main")
	pausedEvents, resumedEvents := 0, 0
	var pausedEventID, resumedEventID int64
	for _, event := range events {
		switch event.Type {
		case "target_paused":
			pausedEvents++
			pausedEventID = event.ID
			if event.Reason != "maintenance" || event.RequestedBy != "ops" || !event.Since.Equal(pauseAt) || !event.At.Equal(pauseAt) {
				t.Errorf("target_paused event = %+v, want reason maintenance by ops at %v", event, pauseAt)
			}
		case "target_resumed":
			resumedEvents++
			resumedEventID = event.ID
			if event.Reason != "done" || event.RequestedBy != "ops" || !event.Since.Equal(pauseAt) || !event.At.Equal(resumedAt) {
				t.Errorf("target_resumed event = %+v, want since %v at %v", event, pauseAt, resumedAt)
			}
		}
	}
	if pausedEvents != 1 {
		t.Errorf("target_paused events = %d, want 1", pausedEvents)
	}
	if resumedEvents != 1 {
		t.Errorf("target_resumed events = %d, want 1", resumedEvents)
	}
	if pausedNotice.Train == nil || pausedNotice.Train.EventID != pausedEventID {
		t.Errorf("target-paused notification train metadata = %+v, want event_id %d", pausedNotice.Train, pausedEventID)
	}
	if resumedNotice.Train == nil || resumedNotice.Train.EventID != resumedEventID {
		t.Errorf("target-resumed notification train metadata = %+v, want event_id %d", resumedNotice.Train, resumedEventID)
	}
	h.WaitTrainIdle()
}

func githubRequestCount(h *testkit.Harness, method, suffix string) int {
	count := 0
	for _, request := range h.GitHub().Requests() {
		if request.Method == method && strings.HasSuffix(request.Path, suffix) {
			count++
		}
	}
	return count
}

// TestRetryFailedSegmentL2Path checks retrying a failed segment over HTTP reruns failed jobs and lands after the rerun passes.
func TestRetryFailedSegmentL2Path(t *testing.T) {
	h := l2TrainStart(t, nil)
	base := l2TrainPrepareTarget(t, h, "main")
	id, head, pr := l2TrainCreateCheckingSegment(t, h, "main", "train/main/retry-l2", base, "retry-l2", nil)
	const (
		runID   = int64(7101)
		checkID = int64(7102)
		jobID   = int64(7103)
		suiteID = int64(7104)
	)
	l2TrainFailSegment(t, h, "main", id, head, pr, runID, checkID, jobID, suiteID, "--- FAIL: TestRetryL2\n")

	status, retryDoc, retryBody := l2TrainDoJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/retry", id), map[string]any{
		"requested_by": "ops",
	})
	if status != http.StatusOK {
		t.Fatalf("POST train.retry status = %d, body=%s", status, retryBody)
	}
	if state := l2TrainStringField(t, retryDoc, "state"); state != "checking" {
		t.Errorf("retry state = %q, want checking", state)
	}
	h.WaitTrainIdle()

	if state := l2TrainGetSegment(t, h, id).State; state != "checking" {
		t.Errorf("segment state after retry = %q, want checking", state)
	}
	if cleared := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_segments WHERE id = ? AND failed_at IS NULL", id); cleared != 1 {
		t.Errorf("segment failed_at not cleared after retry")
	}
	if count := githubRequestCount(h, http.MethodPost, fmt.Sprintf("/actions/runs/%d/rerun-failed-jobs", runID)); count != 1 {
		t.Errorf("rerun-failed-jobs requests for run %d = %d, want 1", runID, count)
	}
	if count := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_actions WHERE kind = ?", "rerun_failed_jobs"); count != 1 {
		t.Errorf("rerun_failed_jobs actions = %d, want 1", count)
	}

	events := l2TrainTargetEvents(t, h, "main")
	retryEvents := l2TrainFilterEvents(events, "segment_retry_requested", func(event trainapi.Event) bool {
		return event.SegmentID == id
	})
	if len(retryEvents) != 1 {
		t.Fatalf("segment_retry_requested events for %d = %+v, want 1; all events=%+v", id, retryEvents, events)
	}
	retryEvent := retryEvents[0]
	if retryEvent.RequestedBy != "ops" {
		t.Errorf("segment_retry_requested requested_by = %q, want ops", retryEvent.RequestedBy)
	}
	if len(retryEvent.RunIDs) != 1 || retryEvent.RunIDs[0] != runID {
		t.Errorf("segment_retry_requested run_ids = %v, want [%d]", retryEvent.RunIDs, runID)
	}

	h.GitHub().SetChecks(l2TrainProject, head, fakegithub.CheckRun{
		ID: checkID, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: suiteID, HeadSHA: head,
	})
	h.GitHub().SetWorkflowRuns(l2TrainProject, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
		HeadSHA: head, CheckSuiteID: suiteID, RunAttempt: 2,
		URL: fmt.Sprintf("https://example.test/runs/%d", runID), PullRequests: []int{pr},
	})
	l2TrainSync(t, h, "main")
	l2TrainWaitSegmentState(t, h, id, "landed")
	view := l2TrainGetStatus(t, h, "main")
	if view.TargetHead != head || view.NextBase != head || len(view.Segments) != 0 {
		t.Errorf("status after retry landing = %+v, want target/next_base %s and empty segments", view, head)
	}
	h.WaitTrainIdle()
}

// TestAcceptFailedSegmentL2Path checks accepting a failed segment over HTTP records the accepted failure and lands it.
func TestAcceptFailedSegmentL2Path(t *testing.T) {
	h := l2TrainStart(t, nil)
	base := l2TrainPrepareTarget(t, h, "main")
	id, head, pr := l2TrainCreateCheckingSegment(t, h, "main", "train/main/accept-l2", base, "accept-l2", nil)
	const (
		runID   = int64(7201)
		checkID = int64(7202)
		jobID   = int64(7203)
		suiteID = int64(7204)
	)
	l2TrainFailSegment(t, h, "main", id, head, pr, runID, checkID, jobID, suiteID, "--- FAIL: TestAcceptL2\n")

	status, acceptDoc, acceptBody := l2TrainDoJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/accept", id), map[string]any{
		"reason": "known flaky", "requested_by": "ops",
	})
	if status != http.StatusOK {
		t.Fatalf("POST train.accept status = %d, body=%s", status, acceptBody)
	}
	if state := l2TrainStringField(t, acceptDoc, "state"); state != "passed" {
		t.Errorf("accept state = %q, want passed", state)
	}
	if state := l2TrainGetSegment(t, h, id).State; state != "passed" {
		t.Errorf("segment state after accept = %q, want passed", state)
	}
	if accepted := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_segments WHERE id = ? AND accepted_failure = 1 AND accept_reason = ? AND failed_at IS NULL", id, "known flaky"); accepted != 1 {
		t.Errorf("segment accepted_failure/accept_reason/failed_at not recorded as expected")
	}
	if count := githubRequestCount(h, http.MethodPost, "/rerun-failed-jobs"); count != 0 {
		t.Errorf("rerun-failed-jobs requests after accept = %d, want 0", count)
	}

	events := l2TrainTargetEvents(t, h, "main")
	passedEvents := l2TrainFilterEvents(events, "segment_passed", func(event trainapi.Event) bool {
		return event.SegmentID == id
	})
	if len(passedEvents) != 1 {
		t.Fatalf("segment_passed events for %d = %+v, want 1; all events=%+v", id, passedEvents, events)
	}
	passedEvent := passedEvents[0]
	if !passedEvent.AcceptedFailure || passedEvent.Reason != "known flaky" {
		t.Errorf("segment_passed event = %+v, want accepted_failure reason known flaky", passedEvent)
	}

	l2TrainSeedTargetSuccess(t, h, head, 7210, 7211)
	l2TrainSync(t, h, "main")
	l2TrainWaitSegmentState(t, h, id, "landed")
	view := l2TrainGetStatus(t, h, "main")
	if view.TargetHead != head || view.NextBase != head || len(view.Segments) != 0 {
		t.Errorf("status after accepted landing = %+v, want target/next_base %s and empty segments", view, head)
	}
	h.WaitTrainIdle()
}
