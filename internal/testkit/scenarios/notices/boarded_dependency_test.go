package notices

import (
	"testing"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestNotifyBoardedDependencyFollowsUnboarding checks that the session
// assigned to a boarded unit stacked on another unit is told when the other
// unit unboards and when it boards again, while the architect is not told.
func TestNotifyBoardedDependencyFollowsUnboarding(t *testing.T) {
	h := startHarness(t, testkit.UpTo(notify.ModuleName))
	architect, engineer := newSessions(t, h)
	other := h.Session(project, "engineer-2")
	taskID, _ := scene.Task(t, h, project, architect, "Stacking task")
	awaited := scene.NewUnit(t, h, project, architect, other, scene.Options{
		Title:           "Awaited unit",
		Parent:          taskID,
		Until:           ledger.EventBoarded,
		DiscardUnlanded: true,
	})
	stacked := scene.NewUnit(t, h, project, architect, engineer, scene.Options{
		Title:  "Stacked unit",
		Parent: taskID,
		Until:  ledger.EventBoarded,
		DependsOn: []map[string]any{{
			"on":     awaited.ID,
			"until":  string(ledger.EventBoarded),
			"blocks": string(ledger.StepBoard),
			"reason": "stacks on the awaited unit",
		}},
	})
	last := lastNotificationNumber(scene.Received(t, h, engineer, 0))

	awaited.To(ledger.EventUnboarded)
	received := scene.Received(t, h, engineer, last)
	unmet := singleEvent(t, received, recipients.EventDependencyUnmet)
	assertItem(t, unmet, stacked.ID)
	assertRecipients(t, unmet, "engineer-1")
	assertTextContains(t, unmet,
		"dependencies blocking boarding are no longer satisfied",
		"Cause: Unit "+awaited.ID+" (",
		") Unboarded",
	)
	for _, n := range scene.Received(t, h, architect, 0) {
		if n.Event == recipients.EventDependencyMet || n.Event == recipients.EventDependencyUnmet {
			t.Fatalf("architect received #%d %s, want no dependency notice", n.Number, n.Event)
		}
	}

	last = lastNotificationNumber(received)
	awaited.To(ledger.EventBoarded)
	met := singleEvent(t, scene.Received(t, h, engineer, last), recipients.EventDependencyMet)
	assertItem(t, met, stacked.ID)
}

func lastNotificationNumber(list []testkit.Notification) int64 {
	if len(list) == 0 {
		return 0
	}
	return list[len(list)-1].Number
}
