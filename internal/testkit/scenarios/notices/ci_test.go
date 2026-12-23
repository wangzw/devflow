package notices

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestNotifyTargetCIFailureWithWaitingDeployment covers a failed target check
// beside a deployment waiting for approval: immediate failure notice, finished
// CI, no overdue anomaly (design-testing.md fixed L1 case, REQ-notice-010).
func TestNotifyTargetCIFailureWithWaitingDeployment(t *testing.T) {
	h := startHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
	}))
	architect, _ := newSessions(t, h)
	taskWithOwner(t, h, architect)
	h.Settle()

	targetHead := h.Repo(project).RemoteHeads()["main"]
	if targetHead == "" {
		t.Fatalf("sandbox target branch has no head")
	}
	start := h.Clock().Now().UTC()
	runStarted := start.Add(-20 * time.Minute)
	failureEnd := start.Add(5 * time.Second)
	h.GitHub().SetRun(project, workflowRun(10, "unit", targetHead, "completed", "failure", 1,
		runStarted, runStarted, failureEnd, completedJob("unit", "failure", runStarted, failureEnd)))
	h.GitHub().SetRun(project, workflowRun(20, "deploy", targetHead, "waiting", "", 1,
		runStarted, runStarted, failureEnd, fakegithub.Job{Name: "approve", Status: "waiting"}))

	h.Elapse(5 * time.Minute)

	notices := scene.Received(t, h, architect, 0)
	if len(notices) != 1 {
		t.Fatalf("architect received %s, want exactly one failure notice", describeNotifications(notices))
	}
	failure := notices[0]
	if failure.Event != recipients.EventTargetCIFailed {
		t.Fatalf("event = %q, want %q", failure.Event, recipients.EventTargetCIFailed)
	}
	assertItem(t, failure, "")
	assertRecipients(t, failure, "architect-a")

	facts := projectFacts(t, h, project)
	if facts.CI == nil {
		t.Fatalf("external CI facts are nil after failure observation")
	}
	if !facts.CI.FinishedAt.Equal(failureEnd) {
		t.Fatalf("external CI facts FinishedAt = %v, want %v while another workflow waits for approval: %+v", facts.CI.FinishedAt, failureEnd, *facts.CI)
	}
	if facts.CI.Commit != targetHead || facts.CI.Attempt != 1 || len(facts.CI.Failed) != 1 || facts.CI.Failed[0] != "unit" {
		t.Fatalf("external CI facts = %+v, want failed unit check for %s attempt 1", *facts.CI, targetHead)
	}
	h.Elapse(5 * time.Minute)
	waitingJobsPath := "/repos/" + project + "/actions/runs/20/attempts/1/jobs"
	legacyJobsPath := "/repos/" + project + "/actions/runs/20/jobs"
	waitingJobReads := 0
	legacyJobReads := 0
	for _, request := range h.GitHub().Requests() {
		switch request.Path {
		case waitingJobsPath:
			waitingJobReads++
		case legacyJobsPath:
			legacyJobReads++
		}
	}
	if waitingJobReads == 0 {
		t.Fatalf("FakeGitHub saw no request for %s, want the waiting workflow's attempt jobs read", waitingJobsPath)
	}
	if legacyJobReads != 0 {
		t.Fatalf("FakeGitHub saw %d requests for legacy %s, want attempt-level jobs only", legacyJobReads, legacyJobsPath)
	}
	if later := scene.Received(t, h, architect, failure.Number); len(later) != 0 {
		t.Fatalf("architect received %s after the waiting attempt read, want none", describeNotifications(later))
	}

	h.Elapse(10 * time.Minute)
	if later := scene.Received(t, h, architect, failure.Number); len(later) != 0 {
		t.Fatalf("architect received %s while deployment still waits, want none", describeNotifications(later))
	}
	if anomalies := scene.Anomalies(t, architect, project); len(anomalies) != 0 {
		t.Fatalf("anomalies after CI failure with waiting deployment = %+v, want none", anomalies)
	}
}
