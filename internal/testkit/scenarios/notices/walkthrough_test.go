package notices

import (
	"testing"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestNotifyWalkthroughLandingTwoNotifications checks the design-notify.md
// walkthrough landing pair: unit-landed and dependency-met arrive as separate
// numbered notices with independent recipients (REQ-notice-023).
func TestNotifyWalkthroughLandingTwoNotifications(t *testing.T) {
	h := startHarness(t, testkit.UpTo(notify.ModuleName))
	architect, engineer := newSessions(t, h)
	landed, waiting := landedAndWaitingUnits(t, h, architect, engineer)

	h.Settle()
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s before landing, want none", describeNotifications(got))
	}
	if got := scene.Received(t, h, architect, 0); len(got) != 0 {
		t.Fatalf("architect received %s before landing, want none", describeNotifications(got))
	}

	landed.To(ledger.EventLanded)

	engineerNotices := scene.Received(t, h, engineer, 0)
	architectNotices := scene.Received(t, h, architect, 0)
	if len(engineerNotices) != 1 {
		t.Fatalf("engineer received %s, want exactly one notice", describeNotifications(engineerNotices))
	}
	if len(architectNotices) != 1 {
		t.Fatalf("architect received %s, want exactly one notice", describeNotifications(architectNotices))
	}
	eng := engineerNotices[0]
	arch := architectNotices[0]
	if eng.Event != recipients.EventUnitLanded {
		t.Fatalf("engineer event = %q, want %q", eng.Event, recipients.EventUnitLanded)
	}
	if arch.Event != recipients.EventDependencyMet {
		t.Fatalf("architect event = %q, want %q", arch.Event, recipients.EventDependencyMet)
	}
	assertItem(t, eng, landed.ID)
	assertItem(t, arch, waiting.ID)
	assertRecipients(t, eng, "engineer-1")
	assertRecipients(t, arch, "architect-a")
	if eng.Number == arch.Number {
		t.Fatalf("both notices have number %d, want independent numbers", eng.Number)
	}
	if arch.Number <= eng.Number {
		t.Fatalf("dependency-met number = %d, want greater than unit-landed number %d", arch.Number, eng.Number)
	}

	if got := scene.Received(t, h, engineer, eng.Number); len(got) != 0 {
		t.Fatalf("engineer received %s after #%d, want none", describeNotifications(got), eng.Number)
	}
	if got := scene.Received(t, h, architect, arch.Number); len(got) != 0 {
		t.Fatalf("architect received %s after #%d, want none", describeNotifications(got), arch.Number)
	}
}

// TestNotifyWalkthroughResumeAfterInterruption checks the design-notify.md
// walkthrough continuation: changes recorded before an interruption yield both
// notices once after restart (REQ-notice-028).
func TestNotifyWalkthroughResumeAfterInterruption(t *testing.T) {
	h := startHarness(t, testkit.UpTo(ledger.ModuleName))
	architect, engineer := newSessions(t, h)
	landed, waiting := landedAndWaitingUnits(t, h, architect, engineer)

	landed.To(ledger.EventLanded)
	h.Kill()
	h.Restart(testkit.UpTo(notify.ModuleName))

	engineerNotices := scene.Received(t, h, engineer, 0)
	architectNotices := scene.Received(t, h, architect, 0)
	if len(engineerNotices) != 1 || len(architectNotices) != 1 {
		t.Fatalf("after restart engineer received %s and architect received %s, want one each",
			describeNotifications(engineerNotices), describeNotifications(architectNotices))
	}
	eng := engineerNotices[0]
	arch := architectNotices[0]
	if eng.Event != recipients.EventUnitLanded || arch.Event != recipients.EventDependencyMet {
		t.Fatalf("after restart events = %q and %q, want %q and %q",
			eng.Event, arch.Event, recipients.EventUnitLanded, recipients.EventDependencyMet)
	}
	assertItem(t, eng, landed.ID)
	assertItem(t, arch, waiting.ID)
	assertRecipients(t, eng, "engineer-1")
	assertRecipients(t, arch, "architect-a")
	if eng.Number == arch.Number {
		t.Fatalf("both resumed notices have number %d, want independent numbers", eng.Number)
	}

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

	h.Kill()
	h.Restart()
	if got := scene.Received(t, h, engineer, eng.Number); len(got) != 0 {
		t.Fatalf("engineer received %s after a second restart, want none", describeNotifications(got))
	}
	if got := scene.Received(t, h, architect, arch.Number); len(got) != 0 {
		t.Fatalf("architect received %s after a second restart, want none", describeNotifications(got))
	}
}

// TestNotifyWalkthroughResumeAfterFirstNotice covers design-notify.md
// walkthrough step 6: the first notice is saved and its position committed,
// then the service is killed before the second notice's transaction commits.
// Restarting the full service saves the second notice once with the next
// consecutive number and does not repeat the first (REQ-notice-028,
// REQ-notice-023).
func TestNotifyWalkthroughResumeAfterFirstNotice(t *testing.T) {
	blocker := &dependencyNotificationBlocker{}
	h := startHarness(t, testkit.WithPlugins(blocker.Plugin()))
	architect, engineer := newSessions(t, h)
	landed, waiting := landedAndWaitingUnits(t, h, architect, engineer)
	h.Settle()

	blocker.Arm()
	landed.To(ledger.EventLanded)
	if !blocker.Fired() {
		t.Fatalf("notification blocker did not fire while processing dependency-met")
	}

	beforeEngineer := scene.Received(t, h, engineer, 0)
	beforeArchitect := scene.Received(t, h, architect, 0)
	if len(beforeEngineer) != 1 {
		t.Fatalf("before restart engineer received %s, want saved unit-landed notice", describeNotifications(beforeEngineer))
	}
	if beforeEngineer[0].Event != recipients.EventUnitLanded {
		t.Fatalf("saved notice event = %q, want %q", beforeEngineer[0].Event, recipients.EventUnitLanded)
	}
	assertItem(t, beforeEngineer[0], landed.ID)
	assertRecipients(t, beforeEngineer[0], "engineer-1")
	if len(beforeArchitect) != 0 {
		t.Fatalf("before restart architect received %s, want dependency-met not yet saved", describeNotifications(beforeArchitect))
	}

	h.Kill()
	h.Restart(testkit.WithPlugins())
	engineerNotices := scene.Received(t, h, engineer, 0)
	architectNotices := scene.Received(t, h, architect, 0)
	if len(engineerNotices) != 1 || len(architectNotices) != 1 {
		t.Fatalf("after restart engineer received %s and architect received %s, want one each",
			describeNotifications(engineerNotices), describeNotifications(architectNotices))
	}
	eng := engineerNotices[0]
	arch := architectNotices[0]
	if eng.Event != recipients.EventUnitLanded || arch.Event != recipients.EventDependencyMet {
		t.Fatalf("after restart events = %q and %q, want %q and %q",
			eng.Event, arch.Event, recipients.EventUnitLanded, recipients.EventDependencyMet)
	}
	assertItem(t, eng, landed.ID)
	assertItem(t, arch, waiting.ID)
	assertRecipients(t, eng, "engineer-1")
	assertRecipients(t, arch, "architect-a")
	if eng.Number != beforeEngineer[0].Number {
		t.Fatalf("saved notice number changed from %d to %d after restart", beforeEngineer[0].Number, eng.Number)
	}
	if arch.Number != eng.Number+1 {
		t.Fatalf("notification numbers = %d and %d, want consecutive", eng.Number, arch.Number)
	}
	if got := scene.Received(t, h, engineer, eng.Number); len(got) != 0 {
		t.Fatalf("engineer received %s after #%d, want none", describeNotifications(got), eng.Number)
	}
	if got := scene.Received(t, h, architect, arch.Number); len(got) != 0 {
		t.Fatalf("architect received %s after #%d, want none", describeNotifications(got), arch.Number)
	}

	h.Kill()
	h.Restart()
	if got := scene.Received(t, h, engineer, eng.Number); len(got) != 0 {
		t.Fatalf("engineer received %s after a second restart, want none", describeNotifications(got))
	}
	if got := scene.Received(t, h, architect, arch.Number); len(got) != 0 {
		t.Fatalf("architect received %s after a second restart, want none", describeNotifications(got))
	}
}
