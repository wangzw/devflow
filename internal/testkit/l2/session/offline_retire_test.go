package session

import (
	"testing"
	"time"
)

// TestOfflineQuestionResolvedByHandover checks that when an offline session is
// retired through a hand-over, the service resolves the open question about it,
// naming the retirement time, the session that ran it and the receiving session,
// and does not ask about it again.
func TestOfflineQuestionResolvedByHandover(t *testing.T) {
	h := startOfflineHarness(t)
	dir := repoDir(h, project)
	architect := h.Connect("retire-architect-b-key")
	registerGood(t, architect, "architect-b", project, dir, false)
	engineer := h.Connect("retire-engineer-1-key")
	registerGood(t, engineer, "engineer-1", project, dir, false)
	receiver := h.Connect("retire-engineer-2-key")
	registerGood(t, receiver, "engineer-2", project, dir, false)

	unit := createUnit(t, architect, "retire unit")
	dispatchUnits(t, architect, []int64{unit}, "engineer-1")
	recordEvents(t, engineer, "started", []int64{unit}, nil)

	elapseActive(t, h, offlineAfter+time.Minute, architect, receiver)
	asked := offlineQuestions(t, architect, "engineer-1")
	if len(asked) != 1 {
		t.Fatalf("questions about engineer-1 = %+v, want one", asked)
	}
	requireUnresolved(t, asked[0])

	var out handoverResponse
	decodeStrict(t, callOK(t, architect, "session.handover", map[string]any{"from": "engineer-1", "to": "engineer-2"}).Body, &out)
	elapseActive(t, h, time.Minute, architect, receiver)
	requireRetireResolved(t, offlineQuestions(t, architect, "engineer-1"), asked[0].ID, out.RetiredAt,
		"engineer-1", "architect-b", "engineer-2")

	elapseRounds(t, h, 3, architect, receiver)
	requireRetireResolved(t, offlineQuestions(t, architect, "engineer-1"), asked[0].ID, out.RetiredAt,
		"engineer-1", "architect-b", "engineer-2")
}

// TestOfflineQuestionResolvedByRetire checks that when an offline session that
// holds nothing is retired without a hand-over, the service resolves the open
// question about it, naming the retirement time, the session that ran it and that
// nothing was handed over.
func TestOfflineQuestionResolvedByRetire(t *testing.T) {
	h := startOfflineHarness(t)
	dir := repoDir(h, project)
	architect := h.Connect("retire-architect-b-key")
	registerGood(t, architect, "architect-b", project, dir, false)
	idle := h.Connect("retire-engineer-3-key")
	registerGood(t, idle, "engineer-3", project, dir, false)

	elapseActive(t, h, offlineAfter+time.Minute, architect)
	asked := offlineQuestions(t, architect, "engineer-3")
	if len(asked) != 1 {
		t.Fatalf("questions about engineer-3 = %+v, want one", asked)
	}
	requireUnresolved(t, asked[0])

	var out retireResponse
	decodeStrict(t, callOK(t, architect, "session.retire", map[string]any{"name": "engineer-3"}).Body, &out)
	elapseActive(t, h, time.Minute, architect)
	requireRetireResolved(t, offlineQuestions(t, architect, "engineer-3"), asked[0].ID, out.RetiredAt,
		"engineer-3", "architect-b", "without a hand-over")
}

func requireRetireResolved(t *testing.T, asked []offlinePendingWire, id int64, retiredAt time.Time, wants ...string) {
	t.Helper()
	if len(asked) != 1 || asked[0].ID != id {
		t.Fatalf("questions after the retirement = %+v, want only question %d", asked, id)
	}
	requireResolved(t, asked[0], "service", localRFC3339(retiredAt))
	for _, want := range wants {
		requireResolved(t, asked[0], "service", want)
	}
}
