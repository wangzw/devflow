package landing

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestLandingTargetRewriteOldCommitsCleaned covers the design-testing.md fixed
// L1 case where the target branch history is rewritten before registration
// and the old commits have been cleaned from the clone: remote stays readable,
// landing is recorded normally, and rewritten commits are not reported
// (REQ-reconcile-015).
func TestLandingTargetRewriteOldCommitsCleaned(t *testing.T) {
	h := newHarness(t, slowIntervals())
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "Rewrite cleaned task")
	h.Settle()
	repo := h.Repo(testProject)
	refreshProject(t, h, testProject)
	oldHead := repo.RemoteHeads()[testTarget]
	initial := readExternalState(t, h, testProject, 0)
	if initial.facts.TargetHead != oldHead {
		t.Fatalf("initial target head = %s, want %s", initial.facts.TargetHead, oldHead)
	}

	const tempRef = "refs/heads/rewrite-cleaned"
	tip := fastImportOrphanHistory(t, repo, repo.Path(), tempRef, 3)
	repo.ResetTarget(tip)
	h.Settle()
	cleanCloneHistory(t, repo, repo.Path(), tip, tempRef)

	if commitExists(repo, repo.Path(), oldHead) {
		t.Fatalf("old target commit %s is still present in the clone after cleanup", oldHead)
	}
	if !commitExists(repo, repo.Path(), tip) {
		t.Fatalf("rewritten target commit %s is missing from the clone after cleanup", tip)
	}

	refreshProject(t, h, testProject)
	rewritten := readExternalState(t, h, testProject, 0)
	if rewritten.facts.TargetHead != tip {
		t.Fatalf("target head after rewrite = %s, want %s", rewritten.facts.TargetHead, tip)
	}
	if rewritten.facts.ReadAt["remote"].IsZero() {
		t.Fatalf("remote read time is zero after observing the rewritten target")
	}
	if rewritten.project.Baseline != tip {
		t.Fatalf("project baseline after rewrite with missing old commits = %s, want %s", rewritten.project.Baseline, tip)
	}
	if len(rewritten.targetCommits) != 0 {
		t.Fatalf("target commits after rewrite = %+v, want none", rewritten.targetCommits)
	}
	if len(rewritten.changes) != 1 {
		t.Fatalf("external changes after rewrite = %+v, want one", rewritten.changes)
	}
	if rewritten.changes[0].Kind != "target-moved" {
		t.Fatalf("external change kind = %s, want target-moved", rewritten.changes[0].Kind)
	}
	var moved struct {
		From   string `json:"from"`
		To     string `json:"to"`
		Forced bool   `json:"forced"`
	}
	if err := json.Unmarshal(rewritten.changes[0].Data, &moved); err != nil {
		t.Fatalf("decoding target move change: %v", err)
	}
	if moved.From != oldHead || moved.To != tip || !moved.Forced {
		t.Fatalf("target move = %+v, want forced %s -> %s", moved, oldHead, tip)
	}

	u := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Landed after rewritten history",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	u.CompleteWorkItems()
	u.To(ledger.EventLanded)
	if item := itemOf(t, h, u.ID); item.Status != ledger.EventLanded {
		t.Fatalf("unit status after landing = %s, want landed", item.Status)
	}
	events := eventsOf(t, h, u.ID)
	if len(events) == 0 || events[len(events)-1].Event != ledger.EventLanded ||
		events[len(events)-1].By != 0 || events[len(events)-1].Commit != u.Tip {
		t.Fatalf("last unit event = %+v, want service landing of %s", eventsLast(events), u.Tip)
	}
	afterLanding := readExternalState(t, h, testProject, 0)
	if len(afterLanding.targetCommits) != 1 || afterLanding.targetCommits[0].Commit != u.Tip {
		t.Fatalf("target commits after landing = %+v, want only landed segment tip %s", afterLanding.targetCommits, u.Tip)
	}

	h.Elapse(5 * time.Minute)
	if anomalies := scene.Anomalies(t, owner, testProject); len(anomalies) != 0 {
		t.Fatalf("anomalies before grace = %+v, want none", anomalies)
	}
	h.Elapse(20 * time.Minute)
	if anomalies := scene.Anomalies(t, owner, testProject); len(anomalies) != 0 {
		t.Fatalf("anomalies after grace = %+v, want none", anomalies)
	}
	for _, session := range []*testkit.FakeSession{owner, assignee} {
		received := scene.Received(t, h, session, 0)
		if anomalyNotices := notificationsByEvent(received, "anomaly"); len(anomalyNotices) != 0 {
			t.Fatalf("anomaly notifications = %+v, want none", anomalyNotices)
		}
	}

	other := repo.Clone("rewrite-direct-target")
	h.Settle()
	direct := repo.Commit(other, map[string]string{"direct-target.txt": "direct\n"})
	repo.Push(other, "main")
	h.Elapse(10 * time.Minute)
	h.Elapse(25 * time.Minute)
	positives := scene.Anomalies(t, owner, testProject)
	var positive *scene.Anomaly
	for i := range positives {
		if positives[i].Kind == string(reconcile.KindTargetCommitUnrecorded) && strings.Contains(positives[i].Text, direct[:7]) {
			positive = &positives[i]
		}
	}
	if positive == nil {
		t.Fatalf("positive control anomalies = %+v, want target-commit-unrecorded for %s", positives, direct[:7])
	}
	if positive.Item != "" || len(positive.Recipients) != 1 || positive.Recipients[0] != "architect-a" {
		t.Fatalf("positive control anomaly = %+v, want no item and recipient architect-a", *positive)
	}
	var positiveNotice *testkit.Notification
	for _, notice := range scene.Received(t, h, owner, 0) {
		if notice.Event == "anomaly" && slices.Contains(notice.Anomalies, positive.ID) {
			copied := notice
			positiveNotice = &copied
			break
		}
	}
	if positiveNotice == nil {
		t.Fatalf("owner received no anomaly notification for positive control anomaly %d", positive.ID)
	}
	if len(positiveNotice.Recipients) != 1 || positiveNotice.Recipients[0] != "architect-a" {
		t.Fatalf("positive control notification recipients = %v, want [architect-a]", positiveNotice.Recipients)
	}
}

// TestLandingTargetRewriteOldCommitsKept covers the design-testing.md fixed
// L1 case where the target branch history is rewritten before registration and
// the old commits are still in the clone: more than 200 rewritten commits are
// not reported, while at-most-200 commits are reported and merged into one
// notification (REQ-reconcile-015, REQ-reconcile-033).
func TestLandingTargetRewriteOldCommitsKept(t *testing.T) {
	cases := []struct {
		name       string
		commits    int
		wantReport bool
	}{
		{name: "over-limit-201-suppressed", commits: 201, wantReport: false},
		{name: "at-limit-200-reported", commits: 200, wantReport: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, slowIntervals())
			owner, _ := setupProject(t, h, testProject)
			_, _ = scene.Task(t, h, testProject, owner, fmt.Sprintf("Rewrite kept %d task", tc.commits))
			h.Settle()
			repo := h.Repo(testProject)
			refreshProject(t, h, testProject)
			oldHead := repo.RemoteHeads()[testTarget]
			initial := readExternalState(t, h, testProject, 0)
			if initial.facts.TargetHead != oldHead {
				t.Fatalf("initial target head = %s, want %s", initial.facts.TargetHead, oldHead)
			}

			tempRef := fmt.Sprintf("refs/heads/rewrite-kept-%d", tc.commits)
			tip := fastImportOrphanHistory(t, repo, repo.Path(), tempRef, tc.commits)
			countOut, countErr := repo.Git(repo.Path(), "rev-list", "--count", tip)
			if countErr != nil {
				t.Fatalf("counting imported commits: %v", countErr)
			}
			if got := strings.TrimSpace(countOut); got != fmt.Sprintf("%d", tc.commits) {
				t.Fatalf("imported commit count = %s, want %d", got, tc.commits)
			}
			repo.ResetTarget(tip)
			mustGit(t, repo, repo.Path(), "update-ref", "-d", tempRef)
			if !commitExists(repo, repo.Path(), oldHead) {
				t.Fatalf("old target commit %s disappeared from the clone", oldHead)
			}

			refreshProject(t, h, testProject)
			state := readExternalState(t, h, testProject, 0)
			if state.facts.TargetHead != tip {
				t.Fatalf("target head after rewrite = %s, want %s", state.facts.TargetHead, tip)
			}
			if len(state.changes) != 1 || state.changes[0].Kind != "target-moved" {
				t.Fatalf("external changes after rewrite = %+v, want one target-moved", state.changes)
			}
			var moved struct {
				From   string `json:"from"`
				To     string `json:"to"`
				Forced bool   `json:"forced"`
			}
			if err := json.Unmarshal(state.changes[0].Data, &moved); err != nil {
				t.Fatalf("decoding target-moved change: %v", err)
			}
			if moved.From != oldHead || moved.To != tip || !moved.Forced {
				t.Fatalf("target-moved data = %+v, want forced %s -> %s", moved, oldHead, tip)
			}

			if !tc.wantReport {
				if state.project.Baseline != tip {
					t.Fatalf("baseline after >200 rewrite = %s, want new tip %s", state.project.Baseline, tip)
				}
				if len(state.targetCommits) != 0 {
					t.Fatalf("target commits after >200 rewrite = %d, want 0", len(state.targetCommits))
				}
				h.Elapse(5 * time.Minute)
				if anomalies := scene.Anomalies(t, owner, testProject); len(anomalies) != 0 {
					t.Fatalf("anomalies before grace = %+v, want none", anomalies)
				}
				h.Elapse(20 * time.Minute)
				if anomalies := scene.Anomalies(t, owner, testProject); len(anomalies) != 0 {
					t.Fatalf("anomalies after grace = %+v, want none", anomalies)
				}
				received := scene.Received(t, h, owner, 0)
				if len(received) != 0 {
					t.Fatalf("notifications for >200 rewrite = %+v, want none", received)
				}
				return
			}

			if state.project.Baseline != oldHead {
				t.Fatalf("baseline after <=200 rewrite = %s, want unchanged %s", state.project.Baseline, oldHead)
			}
			if len(state.targetCommits) != tc.commits {
				t.Fatalf("target commits after <=200 rewrite = %d, want %d", len(state.targetCommits), tc.commits)
			}
			shortOnTarget := make(map[string]string, len(state.targetCommits))
			for _, commit := range state.targetCommits {
				short := commit.Commit
				if len(short) > 7 {
					short = short[:7]
				}
				shortOnTarget[short] = commit.Commit
			}
			if len(shortOnTarget) != tc.commits {
				t.Fatalf("distinct target commit short hashes = %d, want %d", len(shortOnTarget), tc.commits)
			}

			h.Elapse(5 * time.Minute)
			if anomalies := scene.Anomalies(t, owner, testProject); len(anomalies) != 0 {
				t.Fatalf("anomalies before grace = %+v, want none", anomalies)
			}
			if received := scene.Received(t, h, owner, 0); len(received) != 0 {
				t.Fatalf("notifications before grace = %+v, want none", received)
			}

			h.Elapse(20 * time.Minute)
			anomalies := scene.Anomalies(t, owner, testProject)
			if len(anomalies) != tc.commits {
				t.Fatalf("anomalies after grace = %d, want %d", len(anomalies), tc.commits)
			}
			anomalyIDs := make(map[int64]bool, len(anomalies))
			mentions := make(map[string]int, len(shortOnTarget))
			for _, anomaly := range anomalies {
				if anomaly.Kind != string(reconcile.KindTargetCommitUnrecorded) {
					t.Fatalf("anomaly kind = %s, want %s", anomaly.Kind, reconcile.KindTargetCommitUnrecorded)
				}
				if anomaly.Item != "" {
					t.Fatalf("target commit anomaly item = %q, want empty", anomaly.Item)
				}
				assertRecipients(t, anomaly.Recipients, []string{"architect-a"})
				var found []string
				for short := range shortOnTarget {
					if strings.Contains(anomaly.Text, short) {
						found = append(found, short)
					}
				}
				if len(found) != 1 {
					t.Fatalf("anomaly text %q mentions target commits %v, want exactly one", anomaly.Text, found)
				}
				mentions[found[0]]++
				anomalyIDs[anomaly.ID] = true
			}
			if len(mentions) != len(shortOnTarget) {
				t.Fatalf("anomalies cover %d distinct target commits, want %d", len(mentions), len(shortOnTarget))
			}
			for short := range shortOnTarget {
				if mentions[short] != 1 {
					t.Fatalf("target commit %s is mentioned by %d anomalies, want exactly one", short, mentions[short])
				}
			}

			received := scene.Received(t, h, owner, 0)
			if len(received) != 1 {
				t.Fatalf("notifications after grace = %d, want one merged anomaly notification: %+v", len(received), received)
			}
			notice := received[0]
			if notice.Event != "anomaly" || notice.Number != 1 {
				t.Fatalf("merged notification = %+v, want first anomaly notification", notice)
			}
			assertRecipients(t, notice.Recipients, []string{"architect-a"})
			if len(notice.Anomalies) != tc.commits {
				t.Fatalf("notification lists %d anomalies, want %d", len(notice.Anomalies), tc.commits)
			}
			notified := make(map[int64]bool, len(notice.Anomalies))
			for _, id := range notice.Anomalies {
				notified[id] = true
			}
			if len(notified) != len(anomalyIDs) {
				t.Fatalf("notification anomaly IDs = %d distinct, want %d", len(notified), len(anomalyIDs))
			}
			for id := range anomalyIDs {
				if !notified[id] {
					t.Fatalf("notification does not list anomaly %d", id)
				}
			}
			mentioned := 0
			for short := range shortOnTarget {
				if strings.Contains(notice.Text, short) {
					mentioned++
				}
			}
			if mentioned == 0 {
				t.Fatalf("merged notification text %q mentions no target commit", notice.Text)
			}
		})
	}
}
