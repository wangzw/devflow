package train

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainapi "github.com/wangzw/devflow/internal/train"
)

// l2RunAfterPollInterval keeps the run-after poll duration distinct from the
// 20 second GitHub request timeout and other module intervals, so the three
// train poll loop timers (ticker, capacity poller and run follower) can be
// counted without stale request timers masking a missing loop.
const (
	l2RunAfterPollInterval   = 25 * time.Second
	l2RunAfterPollLoopTimers = 3
)

func l2RunAfterWaitPollTimers(t *testing.T, h *testkit.Harness, poll time.Duration, what string) {
	t.Helper()
	h.WaitFor(what, func() bool {
		deadline := h.Clock().Now().Add(poll)
		return h.Clock().WaitersFor(poll) == l2RunAfterPollLoopTimers &&
			h.Clock().WaitersAt(deadline) == l2RunAfterPollLoopTimers
	})
}

func l2RunAfterAdvancePoll(t *testing.T, h *testkit.Harness, poll time.Duration) {
	t.Helper()
	h.WaitTrainIdle()
	l2RunAfterWaitPollTimers(t, h, poll, "train poll timers armed")
	h.Clock().Advance(poll)
	l2RunAfterWaitPollTimers(t, h, poll, "train poll timers re-armed")
	h.WaitTrainIdle()
}

func l2RunAfterCancelRequestCount(h *testkit.Harness, runID int64) int {
	suffix := fmt.Sprintf("/actions/runs/%d/cancel", runID)
	count := 0
	for _, request := range h.GitHub().Requests() {
		if request.Method == http.MethodPost && strings.HasSuffix(request.Path, suffix) {
			count++
		}
	}
	return count
}

// TestRunEndingAfterDecision checks that a workflow run finishing after its
// segment landed is backfilled, reported once and emits one run_finished event.
func TestRunEndingAfterDecision(t *testing.T) {
	const poll = l2RunAfterPollInterval
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.train = func(c *trainapi.Config) {
			c.PollInterval = poll
		}
	})
	base := l2TrainPrepareTarget(t, h, "main")
	branch := "train/main/after-decision"
	segID, head, pr := l2TrainCreateCheckingSegment(t, h, "main", branch, base, "after-decision", nil)

	clockStart := h.Clock().Now()
	runStarted := clockStart.Add(-2 * time.Minute)
	updatedAt := clockStart.Add(-time.Minute)
	const (
		runID   int64 = 9101
		suiteID int64 = 9002
	)
	h.GitHub().SetChecks(l2TrainProject, head, fakegithub.CheckRun{
		ID: 9001, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: suiteID, HeadSHA: head,
	})
	h.GitHub().SetWorkflowRuns(l2TrainProject, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "in_progress",
		HeadSHA: head, CheckSuiteID: suiteID, RunAttempt: 1,
		StartedAt: runStarted, UpdatedAt: runStarted,
		URL: fmt.Sprintf("https://example.test/runs/%d", runID), PullRequests: []int{pr},
	})
	for i := 0; i < 5; i++ {
		l2TrainSync(t, h, "main")
		if l2TrainGetSegment(t, h, segID).State == "landed" {
			break
		}
	}
	if state := l2TrainGetSegment(t, h, segID).State; state != "landed" {
		t.Fatalf("segment %d state = %q, want landed", segID, state)
	}
	initial := l2RetTrainReport(t, h, "main", "")
	if initial.Checks.Runs != 0 {
		t.Fatalf("checks.runs before run ends = %d, want 0", initial.Checks.Runs)
	}

	h.GitHub().SetWorkflowRuns(l2TrainProject, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
		HeadSHA: head, CheckSuiteID: suiteID, RunAttempt: 1,
		StartedAt: runStarted, UpdatedAt: updatedAt,
		URL: fmt.Sprintf("https://example.test/runs/%d", runID), PullRequests: []int{pr},
	})
	l2RunAfterAdvancePoll(t, h, poll)
	h.WaitFor("run ending after decision recorded", func() bool {
		return l2RetTrainReport(t, h, "main", "").Checks.Runs == 1
	})
	h.WaitTrainIdle()
	if count, err := l2RetQueryCount(h, "SELECT COUNT(*) FROM train_runs WHERE github_run_id = ? AND ended IS NOT NULL", runID); err != nil || count != 1 {
		t.Fatalf("ended run row count for %d = %d (err=%v), want 1", runID, count, err)
	}

	report := l2RetTrainReport(t, h, "main", "")
	wantMedian := int64(updatedAt.Sub(runStarted) / time.Second)
	if report.Checks.Runs != 1 || report.Checks.Passed != 1 || report.Checks.Failed != 0 {
		t.Fatalf("checks = %+v, want 1 passed run", report.Checks)
	}
	if report.Checks.MedianRunSeconds != wantMedian {
		t.Fatalf("median_run_seconds = %d, want %d", report.Checks.MedianRunSeconds, wantMedian)
	}
	if report.Rates.FirstPassNumerator != 1 || report.Rates.FirstPassDenominator != 1 {
		t.Fatalf("first pass = %d/%d, want 1/1", report.Rates.FirstPassNumerator, report.Rates.FirstPassDenominator)
	}

	events := l2TrainTargetEvents(t, h, "main")
	runFinished := l2TrainFilterEvents(events, "run_finished", nil)
	if len(runFinished) != 1 {
		t.Fatalf("run_finished events = %d, want 1; events=%+v", len(runFinished), events)
	}
	event := runFinished[0]
	if event.RunID != runID {
		t.Fatalf("run_finished run_id = %d, want %d", event.RunID, runID)
	}
	if event.SegmentID != segID {
		t.Fatalf("run_finished segment_id = %d, want %d", event.SegmentID, segID)
	}
	if !event.StartedAt.Equal(runStarted) {
		t.Fatalf("run_finished started_at = %v, want %v", event.StartedAt, runStarted)
	}
	if !event.EndedAt.Equal(updatedAt) {
		t.Fatalf("run_finished ended_at = %v, want %v", event.EndedAt, updatedAt)
	}
	if event.Conclusion != "success" || event.Verdict != "passed" {
		t.Fatalf("run_finished conclusion/verdict = %q/%q, want success/passed", event.Conclusion, event.Verdict)
	}
}

// TestRunAppearingAfterVoid checks that a workflow run appearing after its
// segment was voided is recorded, cancelled once, reported as zero runs and
// excluded from the check wait histogram.
func TestRunAppearingAfterVoid(t *testing.T) {
	const poll = l2RunAfterPollInterval
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.train = func(c *trainapi.Config) {
			c.PollInterval = poll
		}
	})
	base := l2TrainPrepareTarget(t, h, "main")
	branch := "train/main/appearing-after-void"
	segID, head, _ := l2TrainCreateCheckingSegment(t, h, "main", branch, base, "appearing-after-void", nil)

	l2TrainPostOK(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", segID), map[string]any{
		"reason":       "void before run appears",
		"requested_by": "ops",
	})
	h.WaitTrainIdle()
	if state := l2TrainGetSegment(t, h, segID).State; state != "voided" {
		t.Fatalf("segment %d state = %q, want voided", segID, state)
	}
	if closed := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_actions WHERE kind = 'close_check_request' AND status = 'done'"); closed < 1 {
		t.Fatalf("closed check_request actions = %d, want at least 1", closed)
	}

	const (
		runID   int64 = 9301
		suiteID int64 = 9102
	)
	runStarted := h.Clock().Now()
	h.GitHub().SetChecks(l2TrainProject, head, fakegithub.CheckRun{
		ID: 9101, Name: "unit", AppID: 1, Status: "in_progress",
		CheckSuiteID: suiteID, HeadSHA: head,
	})
	h.GitHub().SetWorkflowRuns(l2TrainProject, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "in_progress",
		HeadSHA: head, HeadBranch: branch, CheckSuiteID: suiteID, RunAttempt: 1,
		StartedAt: runStarted, UpdatedAt: runStarted,
		URL: fmt.Sprintf("https://example.test/runs/%d", runID),
	})

	l2RunAfterAdvancePoll(t, h, poll)
	h.WaitFor("run appearing after void recorded and cancelled", func() bool {
		started := len(l2TrainFilterEvents(l2TrainTargetEvents(t, h, "main"), "run_started", func(event trainapi.Event) bool {
			return event.SegmentID == segID && event.RunID == runID
		}))
		return started == 1 && l2RunAfterCancelRequestCount(h, runID) >= 1
	})
	h.WaitTrainIdle()
	if count, err := l2RetQueryCount(h, "SELECT COUNT(*) FROM train_runs WHERE github_run_id = ?", runID); err != nil || count != 1 {
		t.Fatalf("run row count for %d = %d (err=%v), want 1", runID, count, err)
	}

	l2RunAfterAdvancePoll(t, h, poll)
	h.WaitFor("run appearing after void finished", func() bool {
		return len(l2TrainFilterEvents(l2TrainTargetEvents(t, h, "main"), "run_finished", func(event trainapi.Event) bool {
			return event.SegmentID == segID && event.RunID == runID
		})) > 0
	})
	h.WaitTrainIdle()
	if count, err := l2RetQueryCount(h, "SELECT COUNT(*) FROM train_runs WHERE github_run_id = ? AND ended IS NOT NULL", runID); err != nil || count != 1 {
		t.Fatalf("ended run row count for %d = %d (err=%v), want 1", runID, count, err)
	}

	events := l2TrainTargetEvents(t, h, "main")
	if count := l2RunAfterCancelRequestCount(h, runID); count != 1 {
		t.Fatalf("cancel requests for run %d = %d, want exactly 1", runID, count)
	}
	sequence := make([]string, 0, 3)
	for _, event := range events {
		if event.SegmentID != segID {
			continue
		}
		switch event.Type {
		case "segment_voided", "run_started", "run_finished":
			sequence = append(sequence, event.Type)
		}
	}
	wantSequence := []string{"segment_voided", "run_started", "run_finished"}
	if len(sequence) != len(wantSequence) {
		t.Fatalf("segment %d event sequence = %v, want %v; all events=%+v", segID, sequence, wantSequence, events)
	}
	for i := range wantSequence {
		if sequence[i] != wantSequence[i] {
			t.Fatalf("segment %d event sequence = %v, want %v", segID, sequence, wantSequence)
		}
	}

	report := l2RetTrainReport(t, h, "main", "")
	if report.Checks.Runs != 0 || report.Checks.Failed != 0 {
		t.Fatalf("report checks = %+v, want zero runs", report.Checks)
	}
	foundWait := false
	for _, histogram := range report.Performance.Histograms {
		if strings.HasSuffix(histogram.Name, "check_wait_seconds") && histogram.Labels["kind"] == "segment" {
			foundWait = true
			if histogram.Count != 0 {
				t.Fatalf("%s{kind=segment} count = %d, want 0", histogram.Name, histogram.Count)
			}
		}
	}
	if !foundWait {
		t.Fatalf("report performance lacks a check_wait_seconds{kind=segment} histogram: %+v", report.Performance.Histograms)
	}
}
