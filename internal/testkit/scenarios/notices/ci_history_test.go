package notices

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

func expectedTargetCIFailedText(commit string, runID int64, failed string) string {
	return fmt.Sprintf("Target branch main CI failed\nCommit %s, not in any unit\nFailed checks: %s\nLink: %s",
		shortCommit(commit), failed, runURL(runID))
}

func expectedTargetCIRecoveredText(commit string) string {
	return fmt.Sprintf("Target branch main CI recovered\nCommit %s", shortCommit(commit))
}

// TestNotifyTargetCIHistoryRerun checks a target branch run whose first
// attempt failed and second attempt passed before the service's next read: the
// history read produces target-ci-failed and target-ci-recovered in finish
// order, notifies project owners with sequential numbers, projects the final
// passing attempt, reads attempt jobs through the attempt route instead of the
// legacy sampling path, and stays quiet on later reads and restart
// (REQ-notice-010, REQ-notice-017, REQ-notice-028, REQ-notice-049,
// REQ-notice-053).
func TestNotifyTargetCIHistoryRerun(t *testing.T) {
	h := startHarness(t, testkit.UpTo(notify.ModuleName))
	architect, engineer := newSessions(t, h)
	taskWithOwner(t, h, architect)
	h.Settle()

	targetHead := h.Repo(project).RemoteHeads()["main"]
	if targetHead == "" {
		t.Fatalf("sandbox target branch has no head")
	}
	base := h.Clock().Now().UTC()
	attempt1Started := base
	attempt1Finished := base.Add(5 * time.Second)
	attempt2Started := base.Add(10 * time.Second)
	attempt2Finished := base.Add(20 * time.Second)
	setAttemptFailed(h, 10, 1, targetHead, "unit", base, attempt1Started, attempt1Finished, "build")
	setAttemptPassed(h, 10, 2, targetHead, "unit", base, attempt2Started, attempt2Finished, "unit")

	beforeChanges := readExternalChangeKinds(t, h, project)
	h.Elapse(time.Minute)

	got := scene.Received(t, h, architect, 0)
	if len(got) != 2 {
		t.Fatalf("architect received %s, want target-ci-failed then target-ci-recovered", describeNotifications(got))
	}
	assertEventsInOrder(t, got, recipients.EventTargetCIFailed, recipients.EventTargetCIRecovered)
	assertUniqueAscendingNumbers(t, got)
	failure, recovery := got[0], got[1]
	if failure.Number >= recovery.Number {
		t.Fatalf("failure number %d, recovery number %d, want failure before recovery", failure.Number, recovery.Number)
	}
	for _, notice := range got {
		assertItem(t, notice, "")
		assertRecipients(t, notice, "architect-a")
		assertDelayed(t, notice, false)
	}
	if want := expectedTargetCIFailedText(targetHead, 10, "build"); failure.Text != want {
		t.Fatalf("failure text = %q, want %q", failure.Text, want)
	}
	if want := expectedTargetCIRecoveredText(targetHead); recovery.Text != want {
		t.Fatalf("recovery text = %q, want %q", recovery.Text, want)
	}
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s, want none", describeNotifications(got))
	}

	facts := projectFacts(t, h, project)
	if facts.CI == nil {
		t.Fatalf("external CI facts are nil after rerun recovery")
	}
	if facts.CI.Commit != targetHead || facts.CI.Attempt != 2 ||
		!facts.CI.StartedAt.Equal(attempt2Started) || !facts.CI.FinishedAt.Equal(attempt2Finished) ||
		len(facts.CI.Failed) != 0 || facts.CI.URL != runURL(10) {
		t.Fatalf("external CI facts = %+v, want passing attempt 2 %s finished %v", *facts.CI, targetHead, attempt2Finished)
	}
	if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Fatalf("external CI failure = %+v since %v, want none after recovery", facts.CIFailure, facts.CIFailingSince)
	}

	attempt1Jobs := "/repos/" + project + "/actions/runs/10/attempts/1/jobs"
	attempt1Run := "/repos/" + project + "/actions/runs/10/attempts/1"
	legacyJobs := "/repos/" + project + "/actions/runs/10/jobs"
	var jobsReads, attemptReads, legacyReads int
	for _, request := range h.GitHub().Requests() {
		switch request.Path {
		case attempt1Jobs:
			jobsReads++
		case attempt1Run:
			attemptReads++
		case legacyJobs:
			legacyReads++
		}
	}
	if jobsReads == 0 {
		t.Fatalf("FakeGitHub saw no request for attempt jobs %s", attempt1Jobs)
	}
	if attemptReads == 0 {
		t.Fatalf("FakeGitHub saw no request for attempt %s", attempt1Run)
	}
	if legacyReads != 0 {
		t.Fatalf("FakeGitHub saw %d requests for legacy %s, want attempt-level reads only", legacyReads, legacyJobs)
	}

	changes := readExternalChangeKinds(t, h, project)
	delta := changes[len(beforeChanges):]
	failedAt := slices.Index(delta, "target-ci-failed")
	recoveredAt := slices.Index(delta, "target-ci-recovered")
	if failedAt < 0 || recoveredAt < 0 || failedAt >= recoveredAt {
		t.Fatalf("new external changes = %v, want target-ci-failed before target-ci-recovered", delta)
	}
	counts := readExternalCICounts(t, h, project)
	if counts.Attempts != 2 || counts.TargetCI != 1 || counts.Tracked != 0 || counts.Carried != 0 {
		t.Fatalf("CI row counts = %+v, want 2 attempts, 1 target CI, no tracked or carried rows", counts)
	}

	h.Elapse(time.Minute)
	if got := scene.Received(t, h, architect, recovery.Number); len(got) != 0 {
		t.Fatalf("architect received %s after another read, want none", describeNotifications(got))
	}
	if got := readExternalChangeKinds(t, h, project); !slices.Equal(got, changes) {
		t.Fatalf("external changes after another read = %v, want unchanged %v", got, changes)
	}
	if got := readExternalCICounts(t, h, project); got != counts {
		t.Fatalf("CI row counts after another read = %+v, want %+v", got, counts)
	}

	h.Restart()
	if got := scene.Received(t, h, architect, recovery.Number); len(got) != 0 {
		t.Fatalf("architect received %s after restart, want none", describeNotifications(got))
	}
	if got := readExternalChangeKinds(t, h, project); !slices.Equal(got, changes) {
		t.Fatalf("external changes after restart = %v, want unchanged %v", got, changes)
	}
	if got := readExternalCICounts(t, h, project); got != counts {
		t.Fatalf("CI row counts after restart = %+v, want %+v", got, counts)
	}
	afterRestart := projectFacts(t, h, project)
	if afterRestart.CI == nil || afterRestart.CI.Attempt != 2 || !afterRestart.CI.FinishedAt.Equal(attempt2Finished) ||
		afterRestart.CIFailure != nil || !afterRestart.CIFailingSince.IsZero() {
		t.Fatalf("external CI facts after restart = %+v failure %+v since %v, want passing attempt 2", afterRestart.CI, afterRestart.CIFailure, afterRestart.CIFailingSince)
	}
}

// TestNotifyTargetCIHistoryWriteFaultRollsBack checks a CI history part write
// fault rolls back positions, attempt, tracked, carried and target CI rows and
// emitted changes together; the next round reads the same run again and emits
// each result once (REQ-operations-035, REQ-notice-050, REQ-notice-058).
func TestNotifyTargetCIHistoryWriteFaultRollsBack(t *testing.T) {
	blocker := newTableWriteBlocker("external_ci_attempts")
	h := startHarness(t, testkit.UpTo(notify.ModuleName), testkit.WithPlugins(blocker.Plugin()))
	architect, _ := newSessions(t, h)
	taskWithOwner(t, h, architect)
	h.Settle()

	targetHead := h.Repo(project).RemoteHeads()["main"]
	if targetHead == "" {
		t.Fatalf("sandbox target branch has no head")
	}
	base := h.Clock().Now().UTC()
	attempt1Finished := base.Add(5 * time.Second)
	attempt2Started := base.Add(10 * time.Second)
	attempt2Finished := base.Add(20 * time.Second)
	setAttemptFailed(h, 10, 1, targetHead, "unit", base, base, attempt1Finished, "build")
	setAttemptPassed(h, 10, 2, targetHead, "unit", base, attempt2Started, attempt2Finished, "unit")
	otherCommit := "1111111111111111111111111111111111111111"
	setWorkflowAttempt(h, workflowRun(20, "deploy", otherCommit, "waiting", "", 1, base, base, base))

	beforeChanges := readExternalChangeKinds(t, h, project)
	beforePosition := readExternalPositions(t, h, project)["github"]
	if beforePosition.Positions["ci.baseline"] == "" || beforePosition.Positions["ci.since"] == "" {
		t.Fatalf("external CI positions before fault = %+v, want baseline and since", beforePosition.Positions)
	}

	blocker.Arm()
	h.Elapse(time.Minute)
	if !blocker.Fired() {
		t.Fatalf("external_ci_attempts write blocker did not fire")
	}
	if got := scene.Received(t, h, architect, 0); len(got) != 0 {
		t.Fatalf("architect received %s after failed CI write, want none", describeNotifications(got))
	}
	if counts := readExternalCICounts(t, h, project); counts != (externalCICounts{}) {
		t.Fatalf("CI row counts after failed write = %+v, want none", counts)
	}
	if got := readExternalChangeKinds(t, h, project); !slices.Equal(got, beforeChanges) {
		t.Fatalf("external changes after failed write = %v, want unchanged %v", got, beforeChanges)
	}
	afterFault := readExternalPositions(t, h, project)["github"]
	for _, key := range []string{"ci.baseline", "ci.since", "ci.recheck", "ci.window"} {
		if afterFault.Positions[key] != beforePosition.Positions[key] {
			t.Fatalf("position %s after failed write = %q, want unchanged %q", key, afterFault.Positions[key], beforePosition.Positions[key])
		}
	}
	if afterFault.CIFailing != beforePosition.CIFailing || afterFault.CIFailingSince != beforePosition.CIFailingSince {
		t.Fatalf("CI failure columns after failed write = %q/%q, want unchanged %q/%q",
			afterFault.CIFailing, afterFault.CIFailingSince, beforePosition.CIFailing, beforePosition.CIFailingSince)
	}
	if facts := projectFacts(t, h, project); facts.CI != nil || facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Fatalf("external CI facts after failed write = %+v failure %+v since %v, want none", facts.CI, facts.CIFailure, facts.CIFailingSince)
	}

	blocker.Disarm()
	h.Elapse(time.Minute)

	got := scene.Received(t, h, architect, 0)
	if len(got) != 2 {
		t.Fatalf("architect received %s after retry, want target-ci-failed then target-ci-recovered once", describeNotifications(got))
	}
	assertEventsInOrder(t, got, recipients.EventTargetCIFailed, recipients.EventTargetCIRecovered)
	assertUniqueAscendingNumbers(t, got)
	for _, notice := range got {
		assertItem(t, notice, "")
		assertRecipients(t, notice, "architect-a")
	}
	if want := expectedTargetCIFailedText(targetHead, 10, "build"); got[0].Text != want {
		t.Fatalf("failure text = %q, want %q", got[0].Text, want)
	}
	if want := expectedTargetCIRecoveredText(targetHead); got[1].Text != want {
		t.Fatalf("recovery text = %q, want %q", got[1].Text, want)
	}
	changes := readExternalChangeKinds(t, h, project)
	delta := changes[len(beforeChanges):]
	failedAt := slices.Index(delta, "target-ci-failed")
	recoveredAt := slices.Index(delta, "target-ci-recovered")
	if failedAt < 0 || recoveredAt < 0 || failedAt >= recoveredAt {
		t.Fatalf("new external changes after retry = %v, want target-ci-failed before target-ci-recovered", delta)
	}
	counts := readExternalCICounts(t, h, project)
	if counts.Attempts != 2 || counts.Tracked != 1 || counts.Carried != 0 || counts.TargetCI != 1 {
		t.Fatalf("CI row counts after retry = %+v, want 2 attempts, 1 tracked, 1 target CI", counts)
	}
	facts := projectFacts(t, h, project)
	if facts.CI == nil || facts.CI.Commit != targetHead || facts.CI.Attempt != 2 ||
		!facts.CI.FinishedAt.Equal(attempt2Finished) || len(facts.CI.Failed) != 0 ||
		facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Fatalf("external CI facts after retry = %+v failure %+v since %v, want passing attempt 2", facts.CI, facts.CIFailure, facts.CIFailingSince)
	}

	h.Elapse(time.Minute)
	h.Restart()
	if later := scene.Received(t, h, architect, got[1].Number); len(later) != 0 {
		t.Fatalf("architect received %s after later read and restart, want none", describeNotifications(later))
	}
	if gotChanges := readExternalChangeKinds(t, h, project); !slices.Equal(gotChanges, changes) {
		t.Fatalf("external changes after later read and restart = %v, want unchanged %v", gotChanges, changes)
	}
	if gotCounts := readExternalCICounts(t, h, project); gotCounts != counts {
		t.Fatalf("CI row counts after later read and restart = %+v, want %+v", gotCounts, counts)
	}
}
