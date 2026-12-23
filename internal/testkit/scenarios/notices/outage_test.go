package notices

import (
	"sort"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestNotifyOutageExternalChanges checks the outage behavior of
// REQ-operations-017: while stopped, a comment arrives, two target moves land a
// segment, and CI fails; after restart landing is recorded once and each
// change notifies once.
func TestNotifyOutageExternalChanges(t *testing.T) {
	h := startHarness(t, testkit.UpTo(notify.ModuleName))
	architect, engineer := newSessions(t, h)
	taskID, _ := scene.Task(t, h, project, architect, "Outage task")
	landed := scene.NewUnit(t, h, project, architect, engineer, scene.Options{
		Title:  "Outage landed unit",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	scene.NewUnit(t, h, project, architect, engineer, scene.Options{
		Title:  "Outage open unit",
		Parent: taskID,
	})
	h.Settle()

	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s before the outage, want none", describeNotifications(got))
	}
	if got := scene.Received(t, h, architect, 0); len(got) != 0 {
		t.Fatalf("architect received %s before the outage, want none", describeNotifications(got))
	}
	other := cloneForTargetMove(t, h, "outage-other")
	repo := h.Repo(project)
	beforeStop := repo.RemoteHeads()["main"]
	if beforeStop == "" || beforeStop != landed.Base {
		t.Fatalf("target head before stop = %q, want boarded base %q", beforeStop, landed.Base)
	}

	h.Stop()
	h.Clock().Advance(10 * time.Minute)

	h.GitHub().AddComment(project, landed.Issue, "comment while the service is stopped")
	repo.Land(landed.Segment)
	if got := repo.RemoteHeads()["main"]; got != landed.Tip {
		t.Fatalf("remote target after first move = %q, want segment tip %q", got, landed.Tip)
	}
	secondHead := pushTargetAdvance(t, h, other, map[string]string{"outage-second.txt": "second\n"})
	if secondHead == landed.Tip {
		t.Fatalf("second target move reused tip %s", secondHead)
	}
	if got := repo.RemoteHeads()["main"]; got != secondHead {
		t.Fatalf("remote target after second move = %q, want %q", got, secondHead)
	}
	now := h.Clock().Now().UTC()
	ciStarted := now.Add(-2 * time.Minute)
	ciFailed := now.Add(-time.Minute)
	h.GitHub().SetRun(project, workflowRun(30, "unit", secondHead, "completed", "failure", 1,
		ciStarted, ciStarted, ciFailed, completedJob("unit", "failure", ciStarted, ciFailed)))

	h.Restart()

	architectNotices := scene.Received(t, h, architect, 0)
	engineerNotices := scene.Received(t, h, engineer, 0)
	assertEvents(t, architectNotices, recipients.EventIssueComment, recipients.EventTargetCIFailed)
	assertEvents(t, engineerNotices, recipients.EventUnitLanded)
	assertUniqueAscendingNumbers(t, architectNotices)
	assertUniqueAscendingNumbers(t, engineerNotices)

	comment := singleEvent(t, architectNotices, recipients.EventIssueComment)
	ciFailure := singleEvent(t, architectNotices, recipients.EventTargetCIFailed)
	landing := singleEvent(t, engineerNotices, recipients.EventUnitLanded)
	assertItem(t, comment, landed.ID)
	assertItem(t, ciFailure, "")
	assertItem(t, landing, landed.ID)
	assertRecipients(t, comment, "architect-a")
	assertRecipients(t, ciFailure, "architect-a")
	assertRecipients(t, landing, "engineer-1")

	all := append(append([]testkit.Notification(nil), architectNotices...), engineerNotices...)
	sort.Slice(all, func(i, j int) bool { return all[i].Number < all[j].Number })
	assertUniqueAscendingNumbers(t, all)

	item, events := ledgerItemAndEvents(t, h, landed.ID)
	if item.Status != ledger.EventLanded {
		t.Fatalf("landed unit status = %s, want %s", item.Status, ledger.EventLanded)
	}
	landedEvents := 0
	for _, event := range events {
		if event.Event == ledger.EventLanded {
			landedEvents++
		}
	}
	if landedEvents != 1 {
		t.Fatalf("landed unit has %d landed events, want 1", landedEvents)
	}
}

// TestNotifyOutageCIRecovery checks the outage case of REQ-operations-017 where
// CI was failing before the stop and recovers while stopped: restart yields one
// target-ci-recovered notice.
func TestNotifyOutageCIRecovery(t *testing.T) {
	h := startHarness(t, testkit.UpTo(notify.ModuleName))
	architect, _ := newSessions(t, h)
	taskWithOwner(t, h, architect)
	h.Settle()

	targetHead := h.Repo(project).RemoteHeads()["main"]
	start := h.Clock().Now().UTC()
	failureEnd := start.Add(5 * time.Second)
	setWorkflowAttempt(h, workflowRun(1, "unit", targetHead, "completed", "failure", 1,
		start, start, failureEnd, completedJob("unit", "failure", start, failureEnd)))
	h.Elapse(time.Minute)

	initial := scene.Received(t, h, architect, 0)
	if len(initial) != 1 {
		t.Fatalf("architect received %s after the initial failure, want exactly one notice", describeNotifications(initial))
	}
	failure := initial[0]
	if failure.Event != recipients.EventTargetCIFailed {
		t.Fatalf("initial event = %q, want %q", failure.Event, recipients.EventTargetCIFailed)
	}
	if facts := projectFacts(t, h, project); facts.CIFailure == nil {
		t.Fatalf("external CI is not failing before the stop")
	}

	h.Stop()
	h.Clock().Advance(10 * time.Minute)
	recoveredAt := h.Clock().Now().UTC()
	setWorkflowAttempt(h, workflowRun(1, "unit", targetHead, "completed", "success", 2,
		start, recoveredAt, recoveredAt, completedJob("unit", "success", recoveredAt, recoveredAt)))
	h.Restart()

	recovered := scene.Received(t, h, architect, failure.Number)
	if len(recovered) != 1 {
		t.Fatalf("architect received %s after restart, want exactly one recovery notice", describeNotifications(recovered))
	}
	if recovered[0].Event != recipients.EventTargetCIRecovered {
		t.Fatalf("after restart event = %q, want %q", recovered[0].Event, recipients.EventTargetCIRecovered)
	}
	if recovered[0].Number <= failure.Number {
		t.Fatalf("recovery number = %d, want greater than failure number %d", recovered[0].Number, failure.Number)
	}
	assertItem(t, recovered[0], "")
	assertRecipients(t, recovered[0], "architect-a")
	if facts := projectFacts(t, h, project); facts.CIFailure != nil {
		t.Fatalf("external CI still failing after the recovery observation: %+v", *facts.CIFailure)
	}

	all := scene.Received(t, h, architect, 0)
	assertEvents(t, all, recipients.EventTargetCIFailed, recipients.EventTargetCIRecovered)
	assertUniqueAscendingNumbers(t, all)
}

// TestNotifyOutageFailureAndRecoveryNoNotice keeps its historical name while
// checking the outage case of REQ-operations-017 where CI fails and recovers
// while stopped: failure and recovery notify live, and CI history reads also
// process the outage failure and recovery in finish order after restart.
func TestNotifyOutageFailureAndRecoveryNoNotice(t *testing.T) {
	h := startHarness(t, testkit.UpTo(notify.ModuleName))
	architect, engineer := newSessions(t, h)
	taskWithOwner(t, h, architect)
	h.Settle()

	repo := h.Repo(project)
	targetHead := repo.RemoteHeads()["main"]
	other := cloneForTargetMove(t, h, "outage-recovery-other")
	start := h.Clock().Now().UTC()

	failureEnd := start.Add(5 * time.Second)
	setWorkflowAttempt(h, workflowRun(1, "unit", targetHead, "completed", "failure", 1,
		start, start, failureEnd, completedJob("unit", "failure", start, failureEnd)))
	h.Elapse(time.Minute)
	liveFailure := scene.Received(t, h, architect, 0)
	if len(liveFailure) != 1 || liveFailure[0].Event != recipients.EventTargetCIFailed {
		t.Fatalf("live failure notifications = %s, want exactly one %q", describeNotifications(liveFailure), recipients.EventTargetCIFailed)
	}

	liveRecoveryAt := h.Clock().Now().UTC()
	setWorkflowAttempt(h, workflowRun(1, "unit", targetHead, "completed", "success", 2,
		start, liveRecoveryAt, liveRecoveryAt, completedJob("unit", "success", liveRecoveryAt, liveRecoveryAt)))
	h.Elapse(time.Minute)
	liveRecovery := scene.Received(t, h, architect, liveFailure[0].Number)
	if len(liveRecovery) != 1 || liveRecovery[0].Event != recipients.EventTargetCIRecovered {
		t.Fatalf("live recovery notifications = %s, want exactly one %q", describeNotifications(liveRecovery), recipients.EventTargetCIRecovered)
	}
	cursor := liveRecovery[0].Number

	h.Stop()
	h.Clock().Advance(10 * time.Minute)
	stoppedAt := h.Clock().Now().UTC()
	secondHead := pushTargetAdvance(t, h, other, map[string]string{"outage-recovered.txt": "recovered\n"})
	if secondHead == targetHead {
		t.Fatalf("target advance did not create a new commit")
	}
	failedWhileStopped := stoppedAt.Add(-4 * time.Minute)
	recoveredWhileStopped := stoppedAt.Add(-time.Minute)
	setWorkflowAttempt(h, workflowRun(2, "unit", secondHead, "completed", "failure", 1,
		failedWhileStopped, failedWhileStopped, failedWhileStopped.Add(5*time.Second),
		completedJob("unit", "failure", failedWhileStopped, failedWhileStopped.Add(5*time.Second))))
	setWorkflowAttempt(h, workflowRun(2, "unit", secondHead, "completed", "success", 2,
		failedWhileStopped, recoveredWhileStopped, recoveredWhileStopped,
		completedJob("unit", "success", recoveredWhileStopped, recoveredWhileStopped)))
	h.Restart()

	later := scene.Received(t, h, architect, cursor)
	if len(later) != 2 || later[0].Event != recipients.EventTargetCIFailed || later[1].Event != recipients.EventTargetCIRecovered {
		t.Fatalf("architect received %s after restart, want %s then %s for an outage failure and recovery",
			describeNotifications(later), recipients.EventTargetCIFailed, recipients.EventTargetCIRecovered)
	}
	assertUniqueAscendingNumbers(t, later)
	for _, notice := range later {
		assertItem(t, notice, "")
		assertRecipients(t, notice, "architect-a")
	}
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s after restart, want none", describeNotifications(got))
	}

	facts := projectFacts(t, h, project)
	if facts.TargetHead != secondHead {
		t.Fatalf("observed target head = %q, want %q", facts.TargetHead, secondHead)
	}
	if facts.CI == nil || facts.CI.Commit != secondHead || facts.CI.FinishedAt.IsZero() || len(facts.CI.Failed) != 0 {
		t.Fatalf("observed CI after restart = %+v, want finished passing round on %s", facts.CI, secondHead)
	}
	if facts.CIFailure != nil {
		t.Fatalf("observed CI failure after restart = %+v, want none", *facts.CIFailure)
	}

	all := scene.Received(t, h, architect, 0)
	assertEvents(t, all,
		recipients.EventTargetCIFailed, recipients.EventTargetCIRecovered,
		recipients.EventTargetCIFailed, recipients.EventTargetCIRecovered)
	assertUniqueAscendingNumbers(t, all)
}
