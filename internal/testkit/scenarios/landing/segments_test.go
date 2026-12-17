package landing

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestLandingPreviousSegmentUnrecordedLands covers the design-testing.md fixed
// L1 case where the previous merge segment was never registered as boarded and
// the next segment was: both land, a commit of the previous segment is raised
// as not belonging to any unit, and UnitOf does not attribute it to the next
// unit (REQ-reconcile-015).
func TestLandingPreviousSegmentUnrecordedLands(t *testing.T) {
	h := newHarness(t, slowIntervals())
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "Unrecorded segment task")
	repo := h.Repo(testProject)
	h.Settle()
	base := repo.RemoteHeads()[testTarget]

	uA := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Previous unregistered segment",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	uB := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Next registered segment",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	seg1Name := "train/main/prev-unrecorded"
	seg2Name := "train/main/next-unrecorded"
	seg1Tip, _ := buildSegmentBranch(t, h, testProject, repo.Path(), seg1Name, base, uA.Commit)
	seg2Tip, _ := buildSegmentBranch(t, h, testProject, repo.Path(), seg2Name, seg1Tip, uB.Commit)
	if seg2Tip == seg1Tip || seg2Tip == uB.Commit {
		t.Fatalf("stacked segment tip = %s, want a new commit on top of %s", seg2Tip, seg1Tip)
	}
	board := recordBoarded(t, assignee, uB.ID, seg2Name, seg2Tip, seg1Tip)
	if board.Records[0].Duplicate {
		t.Fatalf("initial boarded record was reported as duplicate")
	}

	h.Settle()
	repo.Land(seg1Name)
	repo.Land(seg2Name)
	refreshProject(t, h, testProject)
	if item := itemOf(t, h, uB.ID); item.Status != ledger.EventLanded {
		t.Fatalf("unit %s status after both segments landed = %s, want landed", uB.ID, item.Status)
	}
	if item := itemOf(t, h, uA.ID); item.Status != ledger.EventApproved {
		t.Fatalf("unit %s status = %s, want approved", uA.ID, item.Status)
	}

	// Close the landed unit's issue and clean all branches as the session
	// would after landing, leaving only the unregistered segment's commits as
	// an anomaly candidate.
	uB.CloseIssue()
	h.Settle()
	uBItem := parseItemID(t, uB.ID)
	if id, ok := unitOf(t, h, testProject, seg2Tip); !ok || id != uBItem {
		t.Fatalf("UnitOf(registered segment tip) = (%d, %v), want (%d, true)", id, ok, uBItem)
	}
	if id, ok := unitOf(t, h, testProject, seg1Tip); ok {
		t.Fatalf("UnitOf(previous segment commit) = (%d, true), want not found", id)
	}

	for _, branch := range []string{seg1Name, seg2Name} {
		mustGit(t, repo, repo.Path(), "push", "-q", "origin", "--delete", branch)
		mustGit(t, repo, repo.Path(), "branch", "-D", branch)
	}
	mustGit(t, repo, repo.Path(), "checkout", "-q", uA.Branch)
	mustGit(t, repo, repo.Path(), "branch", "-D", uB.Branch)

	h.Elapse(5 * time.Minute)
	if anomalies := scene.Anomalies(t, owner, testProject); len(anomalies) != 0 {
		t.Fatalf("anomalies before grace = %+v, want none", anomalies)
	}
	h.Elapse(20 * time.Minute)
	anomalies := scene.Anomalies(t, owner, testProject)
	if len(anomalies) != 1 {
		t.Fatalf("anomalies after grace = %+v, want one target commit anomaly", anomalies)
	}
	anomaly := anomalies[0]
	if anomaly.Kind != string(reconcile.KindTargetCommitUnrecorded) {
		t.Fatalf("anomaly kind = %s, want %s", anomaly.Kind, reconcile.KindTargetCommitUnrecorded)
	}
	prevShort := seg1Tip[:7]
	if !strings.Contains(anomaly.Text, prevShort) {
		t.Fatalf("anomaly text = %q, want previous segment commit %s", anomaly.Text, prevShort)
	}
	if anomaly.Item != "" {
		t.Fatalf("target commit anomaly item = %q, want empty", anomaly.Item)
	}
	assertRecipients(t, anomaly.Recipients, []string{"architect-a"})

	received := scene.Received(t, h, owner, 0)
	anomalyNotices := notificationsByEvent(received, "anomaly")
	if len(anomalyNotices) != 1 {
		t.Fatalf("anomaly notifications = %+v, want one", anomalyNotices)
	}
	if len(anomalyNotices[0].Anomalies) != 1 || anomalyNotices[0].Anomalies[0] != anomaly.ID {
		t.Fatalf("notification anomalies = %v, want [%d]", anomalyNotices[0].Anomalies, anomaly.ID)
	}
	assertRecipients(t, anomalyNotices[0].Recipients, []string{"architect-a"})
}

// TestLandingPreviousSegmentWrongBaseReRegistered covers the design-testing.md
// fixed L1 case where the next segment is registered with an earlier base,
// deleted, and registered again with the correct base: UnitOf stops returning
// the next unit for the previous segment's commit (REQ-ledger-033,
// REQ-reconcile-015).
func TestLandingPreviousSegmentWrongBaseReRegistered(t *testing.T) {
	h := newHarness(t)
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "Wrong base task")
	repo := h.Repo(testProject)
	h.Settle()
	base := repo.RemoteHeads()[testTarget]

	uA := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Previous unregistered segment",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	uB := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Registered segment with wrong base",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	seg1Name := "train/main/wrong-base-prev"
	seg2Name := "train/main/wrong-base-next"
	seg1Tip, _ := buildSegmentBranch(t, h, testProject, repo.Path(), seg1Name, base, uA.Commit)
	seg2Tip, _ := buildSegmentBranch(t, h, testProject, repo.Path(), seg2Name, seg1Tip, uB.Commit)

	wrong := recordBoarded(t, assignee, uB.ID, seg2Name, seg2Tip, base)
	wrongID := wrong.Records[0].EventID
	uBItem := parseItemID(t, uB.ID)
	if id, ok := unitOf(t, h, testProject, seg1Tip); !ok || id != uBItem {
		t.Fatalf("UnitOf(previous commit) with wrong base = (%d, %v), want (%d, true)", id, ok, uBItem)
	}

	deleteLedgerEvent(t, assignee, wrongID, "base was earlier than the segment base")
	if item := itemOf(t, h, uB.ID); item.Status != ledger.EventApproved {
		t.Fatalf("unit status after deleting boarded event = %s, want approved", item.Status)
	}
	if id, ok := unitOf(t, h, testProject, seg1Tip); ok {
		t.Fatalf("UnitOf(previous commit) after deleting wrong boarded event = (%d, true), want not found", id)
	}

	correct := recordBoarded(t, assignee, uB.ID, seg2Name, seg2Tip, seg1Tip)
	if correct.Records[0].Duplicate {
		t.Fatalf("re-registering with correct base was reported as duplicate")
	}
	if id, ok := unitOf(t, h, testProject, seg1Tip); ok {
		t.Fatalf("UnitOf(previous commit) after correct base = (%d, true), want not found", id)
	}
	if id, ok := unitOf(t, h, testProject, seg2Tip); !ok || id != uBItem {
		t.Fatalf("UnitOf(next segment commit) after correct base = (%d, %v), want (%d, true)", id, ok, uBItem)
	}
}
