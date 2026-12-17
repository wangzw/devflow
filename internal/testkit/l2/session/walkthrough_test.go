package session

import (
	"testing"
	"time"
)

// TestSessionContractWalkthrough checks the design-session.md walkthrough table
// from engineer-1's registration to the engineer-5 recovery.
func TestSessionContractWalkthrough(t *testing.T) {
	t.Run("design-walkthrough", func(t *testing.T) {
		h := startSessionHarness(t, project)
		dir := repoDir(h, project)

		setup := h.Connect("setup-key")
		registerGood(t, setup, "architect-a", project, dir, false)
		architect := requireSession(t, h, "architect-a", 0)

		key7f3a := h.Connect("7f3a")
		registerGood(t, key7f3a, "engineer-1", project, dir, false)
		engineer := requireSession(t, h, "engineer-1", 0)
		if engineer.ID == architect.ID {
			t.Fatalf("engineer-1 session ID = %d, want a session distinct from architect-a", engineer.ID)
		}

		unit := createUnit(t, setup, "walkthrough unit")
		dispatchUnits(t, setup, []int64{unit}, "engineer-1")
		requireItemAssigneeID(t, h, unit, engineer.ID)

		t0 := h.Clock().Now()
		_ = listNotices(t, key7f3a, nil)
		h.Settle()
		h.Clock().Advance(5 * time.Minute)

		key88b0 := h.Connect("88b0")
		problem := callProblem(t, key88b0, "session.register",
			registerArgs("engineer-1", project, dir, false), 409, "name-in-use")
		requireDetailContains(t, problem, "engineer-1", localRFC3339(t0), "takeover")
		requireSession(t, h, "engineer-1", engineer.ID)
		requireSession(t, h, "architect-a", architect.ID)
		_ = listNotices(t, key7f3a, nil)

		key7f3a.Exit()
		keyc210 := h.Connect("c210")
		registerGood(t, keyc210, "engineer-1", project, dir, true)
		requireSession(t, h, "engineer-1", engineer.ID)
		requireKeyTakenOver(t, h, "7f3a", "engineer-1")

		show := showItem(t, keyc210, unit)
		requireOwnerAssignee(t, show.Item, "architect-a", "engineer-1")
		requireItemAssigneeID(t, h, unit, engineer.ID)

		renameGood(t, keyc210, map[string]any{"to": "engineer-9"}, "engineer-9", project, dir)
		requireSession(t, h, "engineer-9", engineer.ID)
		show = showItem(t, keyc210, unit)
		requireOwnerAssignee(t, show.Item, "architect-a", "engineer-9")
		requireItemAssigneeID(t, h, unit, engineer.ID)

		keyc210.Exit()
		keye519 := h.Connect("e519")
		renameGood(t, keye519, map[string]any{
			"to":        "engineer-5",
			"from":      "engineer-9",
			"takeover":  true,
			"directory": dir,
			"project":   project,
		}, "engineer-5", project, dir)
		requireSession(t, h, "engineer-5", engineer.ID)
		requireKeyTakenOver(t, h, "7f3a", "engineer-5")
		requireKeyTakenOver(t, h, "c210", "engineer-5")
		show = showItem(t, keye519, unit)
		requireOwnerAssignee(t, show.Item, "architect-a", "engineer-5")
		requireItemAssigneeID(t, h, unit, engineer.ID)
	})
}
