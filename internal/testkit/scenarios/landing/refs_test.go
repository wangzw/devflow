package landing

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestLandingWorkBranchInOtherClone covers the design-testing.md fixed L1 case
// where the work branch is not pushed and lives only in a clone that is not
// the registered clone: there is no branch-missing anomaly, and a merge
// segment built from it still lands normally (REQ-reconcile-011,
// REQ-ledger-033).
func TestLandingWorkBranchInOtherClone(t *testing.T) {
	h := newHarness(t, slowIntervals())
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "Other clone task")
	repo := h.Repo(testProject)
	h.Settle()
	other := repo.Clone("other")
	h.Settle()
	assignee.Do(t, "session.register", map[string]any{
		"name":      "engineer-1",
		"project":   testProject,
		"directory": other,
		"takeover":  true,
	}, nil)
	h.Settle()

	u := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Work branch in session clone",
		Parent: taskID,
		Dir:    other,
		Until:  ledger.EventApproved,
	})
	control := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Missing branch control",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	u.CompleteWorkItems()
	control.CompleteWorkItems()
	if u.Branch == "" || control.Branch == "" {
		t.Fatalf("work branches = %q and %q, want both set", u.Branch, control.Branch)
	}

	h.Settle()
	mustGit(t, repo, repo.Path(), "checkout", "-q", testTarget)
	mustGit(t, repo, repo.Path(), "branch", "-D", control.Branch)

	if heads := repo.RemoteHeads(); heads[u.Branch] != "" || heads[control.Branch] != "" {
		t.Fatalf("remote heads unexpectedly contain work branches: %s=%q, %s=%q",
			u.Branch, heads[u.Branch], control.Branch, heads[control.Branch])
	}
	if refExists(repo, repo.Path(), "refs/heads/"+u.Branch) {
		t.Fatalf("work branch %s exists in the registered clone", u.Branch)
	}
	if !refExists(repo, other, "refs/heads/"+u.Branch) {
		t.Fatalf("work branch %s is missing from the session clone %s", u.Branch, other)
	}
	if refExists(repo, other, "refs/heads/"+control.Branch) {
		t.Fatalf("control branch %s still exists in the session clone", control.Branch)
	}

	refreshProject(t, h, testProject)
	state := readExternalState(t, h, testProject, 0)
	foundBranch := false
	for _, branch := range state.facts.Branches {
		if branch.Name != u.Branch {
			continue
		}
		foundBranch = true
		seen := false
		for _, place := range branch.Places {
			if !place.Remote && place.Clone == other {
				seen = true
			}
			if place.Remote {
				t.Fatalf("work branch %s has remote place %+v, want only local session clone", u.Branch, place)
			}
		}
		if !seen {
			t.Fatalf("work branch %s places = %+v, want session clone %s", u.Branch, branch.Places, other)
		}
	}
	if !foundBranch {
		t.Fatalf("external facts do not include work branch %s", u.Branch)
	}

	h.Elapse(5 * time.Minute)
	if anomalies := scene.Anomalies(t, owner, testProject); len(anomalies) != 0 {
		t.Fatalf("anomalies before grace = %+v, want none", anomalies)
	}
	h.Elapse(20 * time.Minute)
	anomalies := scene.Anomalies(t, owner, testProject)
	missing := anomaliesOfKind(anomalies, reconcile.KindBranchMissing)
	if len(missing) != 1 {
		t.Fatalf("branch-missing anomalies = %+v (all %+v), want only control %s", missing, anomalies, control.ID)
	}
	if missing[0].Item != control.ID {
		t.Fatalf("branch-missing anomaly item = %q, want control unit %s", missing[0].Item, control.ID)
	}
	if _, found := anomalyForItem(anomalies, reconcile.KindBranchMissing, u.ID); found {
		t.Fatalf("unit %s got a branch-missing anomaly although its branch is in clone %s", u.ID, other)
	}
	assertRecipients(t, missing[0].Recipients, []string{"engineer-1"})

	for _, anomaly := range anomalies {
		if anomaly.Kind != string(reconcile.KindBranchMissing) && anomaly.Kind != string(reconcile.KindOverdue) {
			t.Fatalf("unexpected anomaly kind = %s in %+v", anomaly.Kind, anomalies)
		}
	}
	assertApprovedUnitOverdue(t, anomalies, u.ID)
	assertApprovedUnitOverdue(t, anomalies, control.ID)
	uAssigneeOverdue := approvedOverdueAnomalyID(t, anomalies, u.ID, "engineer-1")
	controlAssigneeOverdue := approvedOverdueAnomalyID(t, anomalies, control.ID, "engineer-1")
	uOwnerOverdue := approvedOverdueAnomalyID(t, anomalies, u.ID, "architect-a")
	controlOwnerOverdue := approvedOverdueAnomalyID(t, anomalies, control.ID, "architect-a")

	received := scene.Received(t, h, assignee, 0)
	anomalyNotices := notificationsByEvent(received, "anomaly")
	if len(anomalyNotices) != 2 {
		t.Fatalf("engineer-1 anomaly notifications = %+v, want overdue and branch-missing notices", anomalyNotices)
	}
	overdueNotice := anomalyNoticeWith(t, anomalyNotices, uAssigneeOverdue)
	assertAnomalyNotice(t, overdueNotice, []string{"engineer-1"}, uAssigneeOverdue, controlAssigneeOverdue)
	branchNotice := anomalyNoticeWith(t, anomalyNotices, missing[0].ID)
	assertAnomalyNotice(t, branchNotice, []string{"engineer-1"}, missing[0].ID)

	ownerNotices := notificationsByEvent(scene.Received(t, h, owner, 0), "anomaly")
	if len(ownerNotices) != 1 {
		t.Fatalf("owner anomaly notifications = %+v, want overdue notice", ownerNotices)
	}
	assertAnomalyNotice(t, ownerNotices[0], []string{"architect-a"}, uOwnerOverdue, controlOwnerOverdue)

	u.To(ledger.EventBoarded)
	u.To(ledger.EventLanded)
	if item := itemOf(t, h, u.ID); item.Status != ledger.EventLanded {
		t.Fatalf("unit status after landing = %s, want landed", item.Status)
	}
	events := eventsOf(t, h, u.ID)
	if len(events) == 0 || events[len(events)-1].Event != ledger.EventLanded ||
		events[len(events)-1].By != 0 || events[len(events)-1].Commit != u.Tip {
		t.Fatalf("last unit event = %+v, want service landing of %s", eventsLast(events), u.Tip)
	}
	if refExists(repo, other, "refs/heads/"+u.Branch) {
		t.Fatalf("work branch %s remains in session clone after landing cleanup", u.Branch)
	}
}

// TestLandingForcePushReturn covers the design-testing.md fixed L1 case where
// a mistaken force-push removes a landed commit from the target and a later
// push restores it: the anomaly appears and then clears by itself
// (REQ-reconcile-012, REQ-reconcile-032).
func TestLandingForcePushReturn(t *testing.T) {
	h := newHarness(t, slowIntervals())
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "Force push return task")
	repo := h.Repo(testProject)
	u := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Landed then force-pushed away",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	u.CompleteWorkItems()
	base, tip := u.Base, u.Tip
	u.To(ledger.EventLanded)
	if item := itemOf(t, h, u.ID); item.Status != ledger.EventLanded {
		t.Fatalf("unit status after landing = %s, want landed", item.Status)
	}

	h.Settle()
	repo.ResetTarget(base)
	refreshProject(t, h, testProject)
	removed := readExternalState(t, h, testProject, 0)
	if removed.facts.TargetHead != base {
		t.Fatalf("target head after force-push away = %s, want %s", removed.facts.TargetHead, base)
	}
	for _, commit := range removed.targetCommits {
		if commit.Commit == tip {
			t.Fatalf("landed commit %s is still listed as a target commit after force-push away", tip)
		}
	}

	h.Elapse(5 * time.Minute)
	if anomalies := scene.Anomalies(t, owner, testProject); len(anomalies) != 0 {
		t.Fatalf("anomalies before grace = %+v, want none", anomalies)
	}
	h.Elapse(20 * time.Minute)
	anomalies := scene.Anomalies(t, owner, testProject)
	missing := anomaliesOfKind(anomalies, reconcile.KindLandedCommitMissing)
	if len(missing) != 1 {
		t.Fatalf("landed-commit-missing anomalies = %+v (all %+v), want one for unit %s", missing, anomalies, u.ID)
	}
	anomaly := missing[0]
	if anomaly.Item != u.ID {
		t.Fatalf("anomaly item = %q, want unit %s", anomaly.Item, u.ID)
	}
	assertRecipients(t, anomaly.Recipients, []string{"architect-a", "engineer-1"})

	beforeRecoveryOwner := scene.Received(t, h, owner, 0)
	anomalyNotices := notificationsByEvent(beforeRecoveryOwner, "anomaly")
	if len(anomalyNotices) != 1 || len(anomalyNotices[0].Anomalies) != 1 || anomalyNotices[0].Anomalies[0] != anomaly.ID {
		t.Fatalf("owner anomaly notifications = %+v, want one for anomaly %d", anomalyNotices, anomaly.ID)
	}
	assertRecipients(t, anomalyNotices[0].Recipients, []string{"architect-a", "engineer-1"})

	h.Settle()
	repo.ResetTarget(tip)
	refreshProject(t, h, testProject)
	restored := readExternalState(t, h, testProject, 0)
	if restored.facts.TargetHead != tip {
		t.Fatalf("target head after pushing back = %s, want restored %s", restored.facts.TargetHead, tip)
	}
	restoredTip := false
	for _, commit := range restored.targetCommits {
		if commit.Commit == tip {
			restoredTip = true
		}
	}
	if !restoredTip {
		t.Fatalf("restored target commits = %+v, want landed commit %s", restored.targetCommits, tip)
	}

	h.Elapse(5 * time.Minute)
	after := scene.Anomalies(t, owner, testProject)
	if len(anomaliesOfKind(after, reconcile.KindLandedCommitMissing)) != 0 {
		t.Fatalf("landed-commit-missing anomalies after restore = %+v, want none", after)
	}
	if len(after) != 0 {
		t.Fatalf("anomalies after restore = %+v, want none", after)
	}
	afterOwner := scene.Received(t, h, owner, 0)
	if again := notificationsByEvent(afterOwner, "anomaly"); len(again) != len(anomalyNotices) {
		t.Fatalf("anomaly notifications after restore = %+v, want unchanged %+v", again, anomalyNotices)
	}
}

// TestLandingForceWithLeaseRejected covers the design-testing.md fixed L1 case
// where another party pushes to the remote work branch and the service
// observes several rounds before the session runs git push --force-with-lease:
// the service fetched the target branch but not the work branch, so git
// rejects the push and the other party's commit remains (REQ-operations-005).
func TestLandingForceWithLeaseRejected(t *testing.T) {
	h := newHarness(t)
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "Force with lease task")
	repo := h.Repo(testProject)
	u := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Work branch force-with-lease",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	branch := u.Branch
	c1 := u.Commit
	trackingRef := "refs/remotes/origin/" + branch
	targetTrackingRef := "refs/remotes/origin/" + testTarget

	h.Settle()
	repo.Push(repo.Path(), branch)
	mustGit(t, repo, repo.Path(), "fetch", "--no-write-fetch-head", "-q", "origin",
		"+refs/heads/"+branch+":"+trackingRef)
	if got := refValue(t, repo, repo.Path(), trackingRef); got != c1 {
		t.Fatalf("registered clone tracking ref %s = %s, want %s", trackingRef, got, c1)
	}

	h.Settle()
	peer := repo.Clone("peer")
	mustGit(t, repo, peer, "checkout", "-q", "-b", branch, "origin/"+branch)
	c2 := repo.Commit(peer, map[string]string{"peer-change.txt": "from peer\n"})
	repo.Push(peer, branch)
	if heads := repo.RemoteHeads(); heads[branch] != c2 {
		t.Fatalf("remote work branch head = %q, want peer commit %s", heads[branch], c2)
	}
	if got := refValue(t, repo, repo.Path(), trackingRef); got != c1 {
		t.Fatalf("tracking ref after peer push = %s, want still %s", got, c1)
	}

	h.Settle()
	c1Local := repo.Commit(repo.Path(), map[string]string{"local-change.txt": "local\n"})
	if c1Local == c2 {
		t.Fatalf("local commit and peer commit are both %s", c1Local)
	}

	oldTarget := refValue(t, repo, repo.Path(), targetTrackingRef)
	mustGit(t, repo, peer, "checkout", "-q", testTarget)
	targetTip := repo.Commit(peer, map[string]string{"target-advance.txt": "target\n"})
	repo.Push(peer, testTarget)
	if targetTip == oldTarget {
		t.Fatalf("target advance commit equals old target head %s", oldTarget)
	}
	if got := repo.RemoteHeads()[testTarget]; got != targetTip {
		t.Fatalf("remote target head = %s, want %s", got, targetTip)
	}

	h.Elapse(3 * time.Minute)

	if got := refValue(t, repo, repo.Path(), targetTrackingRef); got != targetTip {
		t.Fatalf("registered clone origin/%s after observation = %s, want fetched %s", testTarget, got, targetTip)
	}
	state := readExternalState(t, h, testProject, 0)
	if state.facts.TargetHead != targetTip {
		t.Fatalf("external target head after observation = %s, want %s", state.facts.TargetHead, targetTip)
	}
	if got := refValue(t, repo, repo.Path(), trackingRef); got != c1 {
		t.Fatalf("service updated work branch tracking ref to %s, want %s", got, c1)
	}
	if got := refValue(t, repo, repo.Path(), "refs/heads/"+branch); got != c1Local {
		t.Fatalf("local work branch = %s, want local commit %s", got, c1Local)
	}

	_, pushErr := repo.Git(repo.Path(), "push", "--force-with-lease", "origin", branch)
	if pushErr == nil {
		t.Fatalf("git push --force-with-lease succeeded, want rejection")
	}
	lower := strings.ToLower(pushErr.Error())
	if !strings.Contains(lower, "rejected") && !strings.Contains(lower, "stale") {
		t.Fatalf("git push --force-with-lease error = %v, want a rejected lease", pushErr)
	}
	if heads := repo.RemoteHeads(); heads[branch] != c2 {
		t.Fatalf("remote work branch head after rejected push = %q, want peer commit %s", heads[branch], c2)
	}
	if got := refValue(t, repo, repo.Path(), trackingRef); got != c1 {
		t.Fatalf("tracking ref after rejected push = %s, want %s", got, c1)
	}
}

func assertApprovedUnitOverdue(t *testing.T, anomalies []scene.Anomaly, item string) {
	t.Helper()
	want := map[string]string{
		"engineer-1":  "limit 5 minutes",
		"architect-a": "limit 10 minutes",
	}
	seen := make(map[string]bool, len(want))
	for _, anomaly := range anomalies {
		if anomaly.Kind != string(reconcile.KindOverdue) || anomaly.Item != item {
			continue
		}
		if len(anomaly.Recipients) != 1 {
			t.Fatalf("overdue anomaly for unit %s recipients = %v, want one", item, anomaly.Recipients)
		}
		recipient := anomaly.Recipients[0]
		limit, ok := want[recipient]
		if !ok {
			t.Fatalf("overdue anomaly for unit %s recipient = %q, want engineer-1 or architect-a", item, recipient)
		}
		if seen[recipient] {
			t.Fatalf("duplicate overdue anomaly for unit %s recipient %s", item, recipient)
		}
		if !strings.Contains(anomaly.Text, "passed since Approved without reaching Boarded or Completed; "+limit) {
			t.Fatalf("overdue anomaly text for unit %s recipient %s = %q, want %s", item, recipient, anomaly.Text, limit)
		}
		seen[recipient] = true
	}
	for recipient := range want {
		if !seen[recipient] {
			t.Fatalf("missing overdue anomaly for unit %s recipient %s in %+v", item, recipient, anomalies)
		}
	}
}

func approvedOverdueAnomalyID(t *testing.T, anomalies []scene.Anomaly, item, recipient string) int64 {
	t.Helper()
	var matches []int64
	for _, anomaly := range anomalies {
		if anomaly.Kind != string(reconcile.KindOverdue) || anomaly.Item != item || len(anomaly.Recipients) != 1 || anomaly.Recipients[0] != recipient {
			continue
		}
		matches = append(matches, anomaly.ID)
	}
	if len(matches) != 1 {
		t.Fatalf("overdue anomalies for unit %s recipient %s = %v, want one in %+v", item, recipient, matches, anomalies)
	}
	return matches[0]
}

func anomalyNoticeWith(t *testing.T, notices []testkit.Notification, anomalyID int64) testkit.Notification {
	t.Helper()
	var matches []testkit.Notification
	for _, notice := range notices {
		if slices.Contains(notice.Anomalies, anomalyID) {
			matches = append(matches, notice)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("anomaly notifications containing anomaly %d = %+v, want one", anomalyID, matches)
	}
	return matches[0]
}

func assertAnomalyNotice(t *testing.T, notice testkit.Notification, recipients []string, anomalyIDs ...int64) {
	t.Helper()
	if notice.Event != "anomaly" {
		t.Fatalf("notification event = %q, want anomaly: %+v", notice.Event, notice)
	}
	assertRecipients(t, notice.Recipients, recipients)
	got := append([]int64(nil), notice.Anomalies...)
	want := append([]int64(nil), anomalyIDs...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("notification anomalies = %v, want %v", got, want)
	}
}
