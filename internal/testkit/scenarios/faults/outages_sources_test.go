package faults

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestRemoteOutagePausesRemoteOnly covers the fixed L1 case "remote fetch failure"
// and REQ-operations-018, REQ-operations-020, REQ-operations-021: a remote
// fetch failure pauses the remote source and its boarding timer while github
// checks keep running; the outage clears when the remote is readable again and
// the timer resumes.
func TestRemoteOutagePausesRemoteOnly(t *testing.T) {
	h := startHarness(t, fullConfig(time.Minute, 15*time.Minute, 5*time.Minute))
	h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	sessA := h.Session(projectName, ownerA)
	sessB := h.Session(projectName, ownerB)
	taskID := taskWithoutIssue(t, h, sessA, projectName, "Remote outage task")
	unit := scene.NewUnit(t, h, projectName, sessB, sessB, scene.Options{
		Title:   "Remote outage unit",
		Parent:  taskID,
		NoIssue: true,
		Until:   ledger.EventBoarded,
	})
	h.Settle()

	repo := h.Repo(projectName)
	repo.Break()
	now := h.Clock().Now().UTC()
	h.GitHub().SetIssue(projectName, fakegithub.Issue{
		Number:    1,
		Title:     "GitHub during remote outage",
		State:     "open",
		CreatedAt: now,
		UpdatedAt: now,
	})

	advanceAndSettle(t, h, time.Minute)
	firstFailure := h.Clock().Now().UTC()
	if _, open := openOutage(outages(t, h, projectName), "remote"); open {
		t.Fatalf("remote outage opened after one failed round")
	}
	advanceAndSettle(t, h, time.Minute)
	if _, open := openOutage(outages(t, h, projectName), "remote"); open {
		t.Fatalf("remote outage opened after two failed rounds")
	}
	advanceAndSettle(t, h, time.Minute)
	open, ok := openOutage(outages(t, h, projectName), "remote")
	if !ok {
		t.Fatalf("remote outage did not open after three failed rounds: %+v", outages(t, h, projectName))
	}
	if !open.From.Equal(firstFailure) {
		t.Errorf("remote outage starts at %v, want %v", open.From, firstFailure)
	}
	if _, open := openOutage(outages(t, h, projectName), "github"); open {
		t.Fatalf("github outage opened while only the remote failed")
	}

	// Advance past the 15 minute check interval in two hops below the 45 minute
	// service-gap threshold. The first check starts watching the new issue.
	advanceAndSettle(t, h, 42*time.Minute)
	advanceAndSettle(t, h, 15*time.Minute)

	list := scene.Anomalies(t, sessA, projectName)
	unreadable := anomaliesOfKind(list, "external-unreadable")
	if len(unreadable) != 1 || !strings.Contains(strings.ToLower(unreadable[0].Text), "remote") {
		t.Fatalf("external-unreadable = %+v, want the remote source only", unreadable)
	}
	if got := sortedNames(unreadable[0].Recipients); len(got) != 2 || got[0] != ownerA || got[1] != ownerB {
		t.Errorf("remote unreadable recipients = %v, want [%s %s]", got, ownerA, ownerB)
	}
	issueAnomalies := anomaliesOfKind(list, "issue-unrecorded")
	if len(issueAnomalies) != 1 || !strings.Contains(issueAnomalies[0].Text, "GitHub during remote outage") {
		t.Fatalf("issue-unrecorded during remote outage = %+v, want the github issue raised", issueAnomalies)
	}
	if got := anomaliesOfKind(list, "overdue"); len(got) != 0 {
		t.Fatalf("overdue after 60 minutes = %+v, want none", got)
	}
	issueID := issueAnomalies[0].ID

	// Wall time now exceeds the one hour boarding limit while the remote stays
	// unreadable; the timer must still not propose a timeout.
	advanceAndSettle(t, h, 15*time.Minute)
	list = scene.Anomalies(t, sessA, projectName)
	if got := anomaliesOfKind(list, "overdue"); len(got) != 0 {
		t.Fatalf("overdue after 75 minutes with the remote unreadable = %+v, want none", got)
	}
	if got := anomaliesOfKind(list, "external-unreadable"); len(got) != 1 || !strings.Contains(strings.ToLower(got[0].Text), "remote") {
		t.Fatalf("remote unreadable anomaly changed during outage: %+v", got)
	}

	repo.Break() // restore the remote
	advanceAndSettle(t, h, 12*time.Minute)
	if _, open := openOutage(outages(t, h, projectName), "remote"); open {
		t.Fatalf("remote outage did not close after restoring the remote: %+v", outages(t, h, projectName))
	}
	advanceAndSettle(t, h, 3*time.Minute)
	list = scene.Anomalies(t, sessA, projectName)
	for _, a := range anomaliesOfKind(list, "external-unreadable") {
		t.Fatalf("external-unreadable remained after recovery: %+v", a)
	}
	if got := anomaliesOfKind(list, "overdue"); len(got) != 0 {
		t.Fatalf("overdue immediately after recovery = %+v, want none", got)
	}
	if got := anomaliesOfKind(list, "issue-unrecorded"); len(got) != 1 || got[0].ID != issueID {
		t.Fatalf("github issue anomaly after recovery = %+v, want %d kept", got, issueID)
	}

	// The timer resumes once the remote is readable and raises after another
	// hour of counted time.
	advanceAndSettle(t, h, 45*time.Minute)
	advanceAndSettle(t, h, 45*time.Minute)
	list = scene.Anomalies(t, sessA, projectName)
	overdue := anomaliesOfKind(list, "overdue")
	if len(overdue) != 1 {
		t.Fatalf("overdue after recovery = %+v, want one", overdue)
	}
	if overdue[0].Item != unit.ID {
		t.Errorf("overdue anomaly item = %q, want boarded unit %s", overdue[0].Item, unit.ID)
	}
	if overdue[0].Text == "" {
		t.Errorf("overdue anomaly has empty text")
	}
	h.Stop()
}

// TestRegisteredCloneMissingPausesPerSource covers the fixed L1 case
// "the registered clone is missing" and REQ-operations-018, REQ-operations-020: moving the
// registered clone away causes remote and clone outages while github checks
// keep running, and clone-dependent reference checks stay paused even though
// github shows a would-be inconsistency.
func TestRegisteredCloneMissingPausesPerSource(t *testing.T) {
	h := startHarness(t, fullConfig(time.Minute, 15*time.Minute, 5*time.Minute))
	repo := h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	sessA := h.Session(projectName, ownerA)
	sessB := h.Session(projectName, ownerB)
	scene.Task(t, h, projectName, sessA, "Clone outage task")
	scene.Task(t, h, projectName, sessB, "Clone outage task two")
	h.Settle()

	const readableProject = "acme/readable"
	h.Repo(readableProject)
	h.Register(readableProject)
	h.Settle()
	readableOwner := h.Session(readableProject, "architect-readable")
	scene.Task(t, h, readableProject, readableOwner, "Readable task")
	readableNow := h.Clock().Now().UTC()
	h.GitHub().SetPullRequest(readableProject, fakegithub.PullRequest{
		Number:    20,
		Title:     "Readable unrecorded PR",
		Head:      "feature/readable-pr",
		HeadSHA:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		State:     "open",
		CreatedAt: readableNow,
		UpdatedAt: readableNow,
	})

	now := h.Clock().Now().UTC()
	h.GitHub().SetIssue(projectName, fakegithub.Issue{
		Number:    3,
		Title:     "GitHub during clone outage",
		State:     "open",
		CreatedAt: now,
		UpdatedAt: now,
	})
	h.GitHub().SetPullRequest(projectName, fakegithub.PullRequest{
		Number:    10,
		Title:     "Unrecorded PR during clone outage",
		Head:      "feature/unrecorded",
		HeadSHA:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		State:     "open",
		CreatedAt: now,
		UpdatedAt: now,
	})
	moved := filepath.Join(h.DataDir(), "moved-registered-clone")
	if err := os.Rename(repo.Path(), moved); err != nil {
		t.Fatalf("moving the registered clone aside: %v", err)
	}

	advanceAndSettle(t, h, time.Minute)
	advanceAndSettle(t, h, time.Minute)
	advanceAndSettle(t, h, time.Minute)
	listOutages := outages(t, h, projectName)
	if _, ok := openOutage(listOutages, "remote"); !ok {
		t.Fatalf("remote outage did not open after moving the registered clone: %+v", listOutages)
	}
	if _, ok := openOutage(listOutages, "clone"); !ok {
		t.Fatalf("clone outage did not open after moving the registered clone: %+v", listOutages)
	}
	if _, ok := openOutage(listOutages, "github"); ok {
		t.Fatalf("github outage opened after moving the registered clone: %+v", listOutages)
	}

	advanceAndSettle(t, h, 42*time.Minute)
	advanceAndSettle(t, h, 15*time.Minute)
	list := scene.Anomalies(t, sessA, projectName)
	unreadable := anomaliesOfKind(list, "external-unreadable")
	if len(unreadable) != 2 {
		t.Fatalf("external-unreadable = %+v, want remote and clone outages", unreadable)
	}
	var remoteText, cloneText bool
	for _, a := range unreadable {
		lower := strings.ToLower(a.Text)
		isRemote := strings.Contains(lower, "remote")
		isClone := strings.Contains(lower, "clone")
		if !isRemote && !isClone {
			t.Errorf("unexpected external-unreadable text %q", a.Text)
		}
		remoteText = remoteText || isRemote
		cloneText = cloneText || isClone
		if got := sortedNames(a.Recipients); len(got) != 2 || got[0] != ownerA || got[1] != ownerB {
			t.Errorf("external-unreadable recipients = %v, want [%s %s]", got, ownerA, ownerB)
		}
	}
	if !remoteText || !cloneText {
		t.Errorf("external-unreadable texts do not name both remote and clone: %+v", unreadable)
	}
	issueAnomalies := anomaliesOfKind(list, "issue-unrecorded")
	if len(issueAnomalies) != 1 || !strings.Contains(issueAnomalies[0].Text, "GitHub during clone outage") {
		t.Fatalf("issue-unrecorded = %+v, want github issue check to continue", issueAnomalies)
	}
	if got := sortedNames(issueAnomalies[0].Recipients); len(got) != 2 || got[0] != ownerA || got[1] != ownerB {
		t.Errorf("issue-unrecorded recipients = %v, want [%s %s]", got, ownerA, ownerB)
	}
	if got := anomaliesOfKind(list, "ref-unrecorded"); len(got) != 0 {
		t.Fatalf("ref-unrecorded during clone outage = %+v, want paused", got)
	}
	readableList := scene.Anomalies(t, readableOwner, readableProject)
	var readableRef *scene.Anomaly
	for i := range readableList {
		if readableList[i].Kind == "ref-unrecorded" && strings.Contains(readableList[i].Text, "feature/readable-pr") {
			readableRef = &readableList[i]
		}
	}
	if readableRef == nil {
		t.Fatalf("readable project anomalies = %+v, want ref-unrecorded for its PR", readableList)
	}
	if readableRef.Item != "" || len(readableRef.Recipients) != 1 || readableRef.Recipients[0] != "architect-readable" {
		t.Fatalf("readable project ref-unrecorded = %+v, want no item and recipient architect-readable", *readableRef)
	}
	h.Stop()
	_ = moved
}
