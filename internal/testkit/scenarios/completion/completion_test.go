package completion

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

const testProject = "acme/widget"

func newScenarioHarness(t *testing.T, poll, every time.Duration, extra ...testkit.Option) *testkit.Harness {
	t.Helper()
	opts := []testkit.Option{
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = poll
			c.Reconcile.Interval = every
		}),
	}
	opts = append(opts, extra...)
	return testkit.NewHarness(t, opts...)
}

func startProject(t *testing.T, h *testkit.Harness, project string) (owner, assignee *testkit.FakeSession) {
	t.Helper()
	h.Start()
	h.Register(project)
	owner = h.Session(project, "architect")
	assignee = h.Session(project, "engineer-1")
	return owner, assignee
}

func record(t *testing.T, s *testkit.FakeSession, item string, event ledger.Event, fields map[string]any) {
	t.Helper()
	args := map[string]any{
		"items": []string{item},
		"event": string(event),
	}
	for key, value := range fields {
		args[key] = value
	}
	s.Do(t, "ledger.record", args, nil)
}

func updateIssue(t *testing.T, h *testkit.Harness, project string, number int, change func(*fakegithub.Issue)) {
	t.Helper()
	for _, issue := range h.GitHub().Issues(project) {
		if issue.Number != number {
			continue
		}
		issue.Labels = append([]string(nil), issue.Labels...)
		issue.ReopenedAt = append([]time.Time(nil), issue.ReopenedAt...)
		change(&issue)
		h.GitHub().SetIssue(project, issue)
		return
	}
	t.Fatalf("FakeGitHub has no issue %d in %s", number, project)
}

func isStatusLabel(label string) bool {
	switch label {
	case "in-progress", "needs-info", "needs-acceptance":
		return true
	default:
		return false
	}
}

func replaceStatusLabel(labels []string, label string) []string {
	kept := make([]string, 0, len(labels)+1)
	for _, existing := range labels {
		if !isStatusLabel(existing) {
			kept = append(kept, existing)
		}
	}
	if label != "" {
		kept = append(kept, label)
	}
	return kept
}

func setStatusLabel(t *testing.T, h *testkit.Harness, project string, number int, label string) {
	t.Helper()
	now := h.Clock().Now().UTC()
	updateIssue(t, h, project, number, func(issue *fakegithub.Issue) {
		issue.Labels = replaceStatusLabel(issue.Labels, label)
		issue.UpdatedAt = now
	})
}

func closeIssue(t *testing.T, h *testkit.Harness, project string, number int) {
	t.Helper()
	now := h.Clock().Now().UTC()
	updateIssue(t, h, project, number, func(issue *fakegithub.Issue) {
		issue.State = "closed"
		issue.ClosedAt = now
		issue.UpdatedAt = now
	})
}

func reopenIssue(t *testing.T, h *testkit.Harness, project string, number int, label string) {
	t.Helper()
	now := h.Clock().Now().UTC()
	updateIssue(t, h, project, number, func(issue *fakegithub.Issue) {
		issue.State = "open"
		issue.ClosedAt = time.Time{}
		issue.ReopenedAt = append(issue.ReopenedAt, now)
		issue.Labels = replaceStatusLabel(issue.Labels, label)
		issue.UpdatedAt = now
	})
}

func unitStart(t *testing.T, h *testkit.Harness, project string, assignee *testkit.FakeSession, u *scene.Unit) {
	t.Helper()
	record(t, assignee, u.ID, ledger.EventStarted, nil)
	setStatusLabel(t, h, project, u.Issue, "in-progress")
}

func unitSubmit(t *testing.T, h *testkit.Harness, project string, assignee *testkit.FakeSession, u *scene.Unit) {
	t.Helper()
	record(t, assignee, u.ID, ledger.EventSubmitted, map[string]any{
		"note":   "no commits; verified in place",
		"reason": "ready for acceptance",
	})
	setStatusLabel(t, h, project, u.Issue, "needs-acceptance")
}

func unitApprove(t *testing.T, h *testkit.Harness, project string, owner *testkit.FakeSession, u *scene.Unit) {
	t.Helper()
	record(t, owner, u.ID, ledger.EventApproved, map[string]any{"reason": "accepted"})
	setStatusLabel(t, h, project, u.Issue, "")
}

func createWorkItem(t *testing.T, s *testkit.FakeSession, project, parent, title string) {
	t.Helper()
	s.Do(t, "ledger.create", map[string]any{
		"project": project,
		"items": []map[string]any{{
			"kind":   "work-item",
			"title":  title,
			"parent": parent,
		}},
	}, nil)
}

func unitComplete(t *testing.T, h *testkit.Harness, project string, assignee *testkit.FakeSession, u *scene.Unit) {
	t.Helper()
	closeIssue(t, h, project, u.Issue)
	record(t, assignee, u.ID, ledger.EventCompleted, map[string]any{"note": "cleaned up"})
}

func anomaliesForItem(anomalies []scene.Anomaly, item string) []scene.Anomaly {
	var out []scene.Anomaly
	for _, anomaly := range anomalies {
		if anomaly.Item == item {
			out = append(out, anomaly)
		}
	}
	return out
}

func anomalyFor(anomalies []scene.Anomaly, item, kind string) (scene.Anomaly, bool) {
	for _, anomaly := range anomalies {
		if anomaly.Item == item && (kind == "" || anomaly.Kind == kind) {
			return anomaly, true
		}
	}
	return scene.Anomaly{}, false
}

func noticeForAnomaly(notices []testkit.Notification, id int64) (testkit.Notification, bool) {
	for _, notice := range notices {
		for _, anomalyID := range notice.Anomalies {
			if anomalyID == id {
				return notice, true
			}
		}
	}
	return testkit.Notification{}, false
}

func sameSet(a, b []string) bool {
	left := slices.Clone(a)
	right := slices.Clone(b)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}

func anomalyNotices(t *testing.T, h *testkit.Harness, s *testkit.FakeSession) []testkit.Notification {
	t.Helper()
	all := scene.Received(t, h, s, 0)
	var out []testkit.Notification
	for _, notice := range all {
		if notice.Event == "anomaly" {
			out = append(out, notice)
		}
	}
	return out
}

func githubIssueSnapshot(t *testing.T, h *testkit.Harness, project string) (map[int]bool, time.Time) {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var facts external.Facts
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		p, findErr := ext.Find(tx, project)
		if findErr != nil {
			return findErr
		}
		var factsErr error
		facts, factsErr = ext.Facts(tx, p.ID)
		return factsErr
	})
	if err != nil {
		t.Fatalf("reading external facts for %s: %v", project, err)
	}
	open := make(map[int]bool, len(facts.Issues))
	for _, issue := range facts.Issues {
		open[issue.Number] = issue.Open
	}
	return open, facts.ReadAt[external.SourceGitHub]
}

func requestSummary(h *testkit.Harness) []string {
	var out []string
	for _, req := range h.GitHub().Requests() {
		out = append(out, fmt.Sprintf("%s %s %d at=%s", req.Method, req.Path, req.Status, req.At.Format(time.RFC3339)))
	}
	return out
}

func issueListRequestedAt(h *testkit.Harness, at time.Time) bool {
	for _, req := range h.GitHub().Requests() {
		if req.Method == http.MethodGet && strings.HasSuffix(req.Path, "/issues") &&
			(req.Status == http.StatusOK || req.Status == http.StatusNotModified) && req.At.Equal(at) {
			return true
		}
	}
	return false
}

// TestStaleGitHubListWithinFiveSeconds checks the fixed L1 case where GitHub
// returns stale issue states within five seconds after task completion
// (REQ-reconcile-003).
func TestStaleGitHubListWithinFiveSeconds(t *testing.T) {
	h := newScenarioHarness(t, time.Second, 5*time.Minute)
	owner, _ := startProject(t, h, testProject)

	taskA, issueA := scene.Task(t, h, testProject, owner, "Corrected task")
	taskB, issueB := scene.Task(t, h, testProject, owner, "Uncorrected task")
	h.Settle()
	t0 := h.Clock().Now().UTC()

	record(t, owner, taskA, ledger.EventCompleted, nil)
	record(t, owner, taskB, ledger.EventCompleted, nil)
	h.Settle()
	if got := scene.Anomalies(t, owner, testProject); len(got) != 0 {
		t.Fatalf("anomalies before the five-second wait ended = %+v, want none", got)
	}

	for step := 1; step <= 4; step++ {
		h.Clock().Advance(time.Second)
		h.Settle()
	}
	atFour := t0.Add(4 * time.Second)
	if !issueListRequestedAt(h, atFour) {
		t.Fatalf("no successful issue list read at %s during the five-second wait; requests: %+v", atFour, requestSummary(h))
	}
	open, readAt := githubIssueSnapshot(t, h, testProject)
	if !readAt.Equal(atFour) {
		t.Fatalf("GitHub snapshot read_at = %s, want %s during the five-second wait", readAt, atFour)
	}
	if !open[issueA] || !open[issueB] {
		t.Fatalf("GitHub snapshot inside the five-second wait = %v, want both issues still open", open)
	}
	if got := scene.Anomalies(t, owner, testProject); len(got) != 0 {
		t.Fatalf("anomalies while the stale list is still within the wait = %+v, want none", got)
	}
	closeIssue(t, h, testProject, issueA)

	h.Clock().Advance(time.Second)
	h.Settle()
	atFive := t0.Add(5 * time.Second)
	open, readAt = githubIssueSnapshot(t, h, testProject)
	if readAt.Before(atFive) {
		t.Fatalf("GitHub snapshot read_at = %s, want it refreshed at or after %s", readAt, atFive)
	}
	if open[issueA] || !open[issueB] {
		t.Fatalf("GitHub snapshot after the wait = %v, want corrected issue %d closed and issue %d open", open, issueA, issueB)
	}
	anomalies := scene.Anomalies(t, owner, testProject)
	if len(anomalies) != 1 {
		t.Fatalf("anomalies after the immediate check = %+v, want exactly one", anomalies)
	}
	got := anomalies[0]
	if got.Kind != "issue-left-open" || got.Item != taskB {
		t.Fatalf("anomaly = %+v, want issue-left-open for task %s", got, taskB)
	}
	if !sameSet(got.Recipients, []string{"architect"}) {
		t.Fatalf("anomaly recipients = %v, want [architect]", got.Recipients)
	}
	if !got.Since.Equal(atFive) {
		t.Fatalf("anomaly since = %s, want %s", got.Since, atFive)
	}
	if got.Item == taskA || !strings.Contains(got.Text, fmt.Sprintf("#%d", issueB)) {
		t.Fatalf("anomaly text = %q, want it to mention issue #%d", got.Text, issueB)
	}

	notices := anomalyNotices(t, h, owner)
	if len(notices) != 1 {
		t.Fatalf("owner anomaly notices = %+v, want one", notices)
	}
	if !slices.Equal(notices[0].Anomalies, []int64{got.ID}) || !notices[0].At.Equal(atFive) {
		t.Fatalf("owner anomaly notice = %+v, want anomaly %d at %s", notices[0], got.ID, atFive)
	}
	h.Stop()
}

// TestDowntimeAndRestartedTaskCompletionChecks checks the fixed L1
// downtime/reopen and restarted-task cases (REQ-reconcile-014) and uncleaned
// branches at task completion (REQ-reconcile-003).
func TestDowntimeAndRestartedTaskCompletionChecks(t *testing.T) {
	h := newScenarioHarness(t, 5*time.Minute, 5*time.Minute)
	project := testProject
	owner, assignee := startProject(t, h, project)

	noCommitTask, _ := scene.Task(t, h, project, owner, "No commit unit task")
	noCommitUnit := scene.NewUnit(t, h, project, owner, assignee, scene.Options{
		Title:  "No commit unit",
		Parent: noCommitTask,
		Until:  ledger.EventDispatched,
	})
	unitStart(t, h, project, assignee, noCommitUnit)
	noCommitUnit.CompleteWorkItems()
	unitSubmit(t, h, project, assignee, noCommitUnit)
	unitApprove(t, h, project, owner, noCommitUnit)
	closeIssue(t, h, project, noCommitUnit.Issue)

	reopenedTask, reopenedTaskIssue := scene.Task(t, h, project, owner, "Reopened task")
	reopenedUnit := scene.NewUnit(t, h, project, owner, assignee, scene.Options{
		Title:  "Completed unit",
		Parent: reopenedTask,
		Until:  ledger.EventDispatched,
	})
	unitStart(t, h, project, assignee, reopenedUnit)
	reopenedUnit.CompleteWorkItems()
	unitSubmit(t, h, project, assignee, reopenedUnit)
	unitApprove(t, h, project, owner, reopenedUnit)
	unitComplete(t, h, project, assignee, reopenedUnit)
	closeIssue(t, h, project, reopenedTaskIssue)

	restartedTask, restartedTaskIssue := scene.Task(t, h, project, owner, "Restarted task")
	restartedUnit := scene.NewUnit(t, h, project, owner, assignee, scene.Options{
		Title:             "Unit that ends twice",
		Parent:            restartedTask,
		Until:             ledger.EventDispatched,
		PlanDeclaredItems: 1,
	})
	createWorkItem(t, owner, project, restartedUnit.ID, "Restarted unit work item")
	unitStart(t, h, project, assignee, restartedUnit)
	restartedUnit.CompleteWorkItems()
	unitSubmit(t, h, project, assignee, restartedUnit)
	unitApprove(t, h, project, owner, restartedUnit)
	unitComplete(t, h, project, assignee, restartedUnit)
	closeIssue(t, h, project, restartedTaskIssue)

	leftoverTask, leftoverTaskIssue := scene.Task(t, h, project, owner, "Task with uncleaned branch")
	leftoverUnit := scene.NewUnit(t, h, project, owner, assignee, scene.Options{
		Title:  "Unit leaving its branch",
		Parent: leftoverTask,
		Until:  ledger.EventDispatched,
	})
	leftoverBranch := fmt.Sprintf("feature/%d-unit", leftoverUnit.Issue)
	h.Settle()
	repo := h.Repo(project)
	if _, err := repo.Git(repo.Path(), "branch", leftoverBranch); err != nil {
		t.Fatalf("creating work branch %s: %v", leftoverBranch, err)
	}
	record(t, assignee, leftoverUnit.ID, ledger.EventStarted, map[string]any{"branch": leftoverBranch})
	setStatusLabel(t, h, project, leftoverUnit.Issue, "in-progress")
	leftoverUnit.CompleteWorkItems()
	unitSubmit(t, h, project, assignee, leftoverUnit)
	unitApprove(t, h, project, owner, leftoverUnit)
	unitComplete(t, h, project, assignee, leftoverUnit)

	record(t, owner, restartedTask, ledger.EventCompleted, nil)
	h.Elapse(5 * time.Second)
	if got := scene.Anomalies(t, owner, project); len(got) != 0 {
		t.Fatalf("anomalies after the first clean task completion = %+v, want none", got)
	}

	h.Stop()
	h.Clock().Advance(30 * time.Minute)
	reopenIssue(t, h, project, noCommitUnit.Issue, "")
	reopenIssue(t, h, project, reopenedTaskIssue, "in-progress")
	h.Clock().Advance(30 * time.Minute)
	h.Restart()
	h.Settle()
	restored := h.Clock().Now().UTC()
	if got := scene.Anomalies(t, owner, project); len(got) != 0 {
		t.Fatalf("anomalies after recovery before any completion = %+v, want none", got)
	}

	record(t, owner, reopenedTask, ledger.EventCompleted, nil)
	reopenedTaskCompleted := h.Clock().Now().UTC()
	closeIssue(t, h, project, leftoverTaskIssue)
	record(t, owner, leftoverTask, ledger.EventCompleted, nil)
	leftoverTaskCompleted := h.Clock().Now().UTC()
	h.Settle()
	if got := scene.Anomalies(t, owner, project); len(got) != 0 {
		t.Fatalf("anomalies before the immediate wait ended = %+v, want none", got)
	}
	h.Elapse(5 * time.Second)
	anomalies := scene.Anomalies(t, owner, project)
	if len(anomalies) != 2 {
		t.Fatalf("anomalies after the immediate task checks = %+v, want two", anomalies)
	}
	reopenedAnomaly, found := anomalyFor(anomalies, reopenedTask, "issue-reopened")
	if !found {
		t.Fatalf("anomalies after the immediate task check = %+v, want issue-reopened for task %s", anomalies, reopenedTask)
	}
	if !sameSet(reopenedAnomaly.Recipients, []string{"architect"}) {
		t.Fatalf("issue-reopened recipients = %v, want [architect]", reopenedAnomaly.Recipients)
	}
	if !reopenedAnomaly.Since.Equal(reopenedTaskCompleted.Add(5 * time.Second)) {
		t.Fatalf("issue-reopened since = %s, want %s", reopenedAnomaly.Since, reopenedTaskCompleted.Add(5*time.Second))
	}
	if _, hasLeftOpen := anomalyFor(anomalies, reopenedTask, "issue-left-open"); hasLeftOpen {
		t.Fatalf("anomalies include issue-left-open for the reopened task: %+v", anomalies)
	}
	leftoverAnomaly, hasLeftover := anomalyFor(anomalies, leftoverUnit.ID, "ref-left-behind")
	if !hasLeftover {
		t.Fatalf("anomalies after the immediate task check = %+v, want ref-left-behind for unit %s", anomalies, leftoverUnit.ID)
	}
	if !sameSet(leftoverAnomaly.Recipients, []string{"engineer-1"}) {
		t.Fatalf("ref-left-behind recipients = %v, want [engineer-1]", leftoverAnomaly.Recipients)
	}
	if _, hasLeftOpen := anomalyFor(anomalies, leftoverTask, "issue-left-open"); hasLeftOpen {
		t.Fatalf("anomalies include issue-left-open for the leftover-branch task: %+v", anomalies)
	}

	record(t, owner, restartedTask, ledger.EventReopened, map[string]any{"note": "restart task"})
	h.Clock().Advance(time.Second)
	h.Settle()
	reopenIssue(t, h, project, restartedTaskIssue, "")
	record(t, owner, restartedUnit.ID, ledger.EventReopened, map[string]any{"note": "restart unit"})
	reopenIssue(t, h, project, restartedUnit.Issue, "")
	h.Clock().Advance(2 * time.Second)
	h.Settle()
	record(t, assignee, restartedUnit.ID, ledger.EventDispatched, map[string]any{
		"assignee": "engineer-1",
		"reason":   "dispatched again after reopening",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 0},
			{"name": "plan-files", "value": 0},
			{"name": "plan-review-lines", "value": 0},
		},
	})
	setStatusLabel(t, h, project, restartedTaskIssue, "in-progress")
	unitStart(t, h, project, assignee, restartedUnit)
	unitSubmit(t, h, project, assignee, restartedUnit)
	unitApprove(t, h, project, owner, restartedUnit)
	unitComplete(t, h, project, assignee, restartedUnit)
	record(t, owner, restartedTask, ledger.EventCompleted, nil)
	restartedTaskCompleted := h.Clock().Now().UTC()
	h.Settle()
	if got := anomaliesForItem(scene.Anomalies(t, owner, project), restartedTask); len(got) != 0 {
		t.Fatalf("anomalies for the restarted task before the immediate wait ended = %+v, want none", got)
	}
	h.Elapse(5 * time.Second)
	anomalies = scene.Anomalies(t, owner, project)
	leftOpenAnomaly, hasLeftOpen := anomalyFor(anomalies, restartedTask, "issue-left-open")
	if !hasLeftOpen {
		t.Fatalf("anomalies after the restarted task completed = %+v, want issue-left-open for task %s", anomalies, restartedTask)
	}
	if !sameSet(leftOpenAnomaly.Recipients, []string{"architect"}) {
		t.Fatalf("issue-left-open recipients = %v, want [architect]", leftOpenAnomaly.Recipients)
	}
	if !leftOpenAnomaly.Since.Equal(restartedTaskCompleted.Add(5 * time.Second)) {
		t.Fatalf("issue-left-open since = %s, want %s", leftOpenAnomaly.Since, restartedTaskCompleted.Add(5*time.Second))
	}
	if _, hasReopened := anomalyFor(anomalies, restartedTask, "issue-reopened"); hasReopened {
		t.Fatalf("anomalies include issue-reopened for the restarted task: %+v", anomalies)
	}
	if kept, keptOK := anomalyFor(anomalies, reopenedTask, "issue-reopened"); !keptOK || kept.ID != reopenedAnomaly.ID {
		t.Fatalf("the earlier task issue-reopened anomaly changed: %+v", anomalies)
	}
	if kept, keptOK := anomalyFor(anomalies, leftoverUnit.ID, "ref-left-behind"); !keptOK || kept.ID != leftoverAnomaly.ID {
		t.Fatalf("the earlier ref-left-behind anomaly changed: %+v", anomalies)
	}

	record(t, assignee, noCommitUnit.ID, ledger.EventCompleted, map[string]any{"note": "cleaned up"})
	h.Settle()
	anomalies = scene.Anomalies(t, owner, project)
	if got := anomaliesForItem(anomalies, noCommitUnit.ID); len(got) != 0 {
		t.Fatalf("anomalies for the no-commit unit immediately after completion = %+v, want none inside the grace time", got)
	}
	h.Elapse(5 * time.Minute)
	anomalies = scene.Anomalies(t, owner, project)
	if got := anomaliesForItem(anomalies, noCommitUnit.ID); len(got) != 0 {
		t.Fatalf("anomalies for the no-commit unit while watching = %+v, want none", got)
	}
	h.Elapse(20 * time.Minute)
	anomalies = scene.Anomalies(t, owner, project)
	reopenedUnitAnomaly, ok := anomalyFor(anomalies, noCommitUnit.ID, "issue-reopened")
	if !ok {
		t.Fatalf("anomalies after the grace time = %+v, want issue-reopened for unit %s", anomalies, noCommitUnit.ID)
	}
	if !sameSet(reopenedUnitAnomaly.Recipients, []string{"architect"}) {
		t.Fatalf("issue-reopened recipients = %v, want [architect]", reopenedUnitAnomaly.Recipients)
	}
	if _, ok := anomalyFor(anomalies, noCommitUnit.ID, "issue-left-open"); ok {
		t.Fatalf("anomalies include issue-left-open for unit %s: %+v", noCommitUnit.ID, anomalies)
	}
	if reopenedUnitAnomaly.Since.Before(restored) {
		t.Fatalf("issue-reopened since = %s, want at or after recovery %s", reopenedUnitAnomaly.Since, restored)
	}
	if len(anomalies) != 4 {
		t.Fatalf("final anomalies = %+v, want exactly the four expected rows", anomalies)
	}

	ownerNotices := anomalyNotices(t, h, owner)
	if len(ownerNotices) != 3 {
		t.Fatalf("owner anomaly notices = %+v, want three", ownerNotices)
	}
	checks := []struct {
		name  string
		row   scene.Anomaly
		raise time.Time
	}{
		{"reopened task", reopenedAnomaly, reopenedAnomaly.Since},
		{"restarted task", leftOpenAnomaly, leftOpenAnomaly.Since},
		{"reopened no-commit unit", reopenedUnitAnomaly, reopenedUnitAnomaly.Since.Add(20 * time.Minute)},
	}
	for _, check := range checks {
		notice, found := noticeForAnomaly(ownerNotices, check.row.ID)
		if !found {
			t.Fatalf("no owner notice for %s anomaly %d", check.name, check.row.ID)
		}
		if !sameSet(notice.Recipients, []string{"architect"}) {
			t.Fatalf("%s anomaly notice recipients = %v, want [architect]", check.name, notice.Recipients)
		}
		if !notice.At.Equal(check.raise) {
			t.Fatalf("%s anomaly notice at = %s, want %s", check.name, notice.At, check.raise)
		}
	}
	assigneeNotices := anomalyNotices(t, h, assignee)
	if len(assigneeNotices) != 1 {
		t.Fatalf("assignee anomaly notices = %+v, want one", assigneeNotices)
	}
	leftoverNotice := assigneeNotices[0]
	if !slices.Equal(leftoverNotice.Anomalies, []int64{leftoverAnomaly.ID}) {
		t.Fatalf("assignee anomaly notice = %+v, want ref-left-behind anomaly %d", leftoverNotice, leftoverAnomaly.ID)
	}
	if !sameSet(leftoverNotice.Recipients, []string{"engineer-1"}) {
		t.Fatalf("assignee anomaly notice recipients = %v, want [engineer-1]", leftoverNotice.Recipients)
	}
	if !leftoverNotice.At.Equal(leftoverTaskCompleted.Add(5 * time.Second)) {
		t.Fatalf("ref-left-behind notice at = %s, want %s", leftoverNotice.At, leftoverTaskCompleted.Add(5*time.Second))
	}
	h.Stop()
}

// shortDispatchedRules copies the shipped rules with a seven-second dispatched
// limit so the limit expires inside the twenty-second request timeout window.
func shortDispatchedRules(t *testing.T) string {
	t.Helper()
	rulesPath := filepath.Join("..", "..", "..", "..", "skills", "devflow-workflow", "rules.yaml")
	data, err := os.ReadFile(rulesPath)
	if err != nil {
		t.Fatalf("reading rules file %s: %v", rulesPath, err)
	}
	old := "- {after: dispatched, expect: [started], limit: 3x, at-least: 5m, tell: [owner, assignee]}"
	replacement := "- {after: dispatched, expect: [started], limit: 7s, tell: [owner, assignee]}"
	if !strings.Contains(string(data), old) {
		t.Fatalf("rules file %s does not contain the dispatched rule to shorten", rulesPath)
	}
	updated := strings.Replace(string(data), old, replacement, 1)
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
		t.Fatalf("writing shortened rules file: %v", err)
	}
	return path
}

func pendingBlockedRequest(h *testkit.Harness, prefix string) bool {
	for _, req := range h.GitHub().Requests() {
		if strings.HasPrefix(req.Path, prefix) && req.Status == 0 {
			return true
		}
	}
	return false
}

func decodeAnomalies(body json.RawMessage) ([]scene.Anomaly, bool) {
	var out struct {
		Anomalies []struct {
			ID         int64           `json:"id"`
			Since      time.Time       `json:"since"`
			Kind       string          `json:"kind"`
			Item       json.RawMessage `json:"item"`
			Text       string          `json:"text"`
			Recipients []string        `json:"recipients"`
		} `json:"anomalies"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, false
	}
	result := make([]scene.Anomaly, 0, len(out.Anomalies))
	for _, item := range out.Anomalies {
		result = append(result, scene.Anomaly{
			ID:         item.ID,
			Since:      item.Since,
			Kind:       item.Kind,
			Item:       anomalyItemRef(item.Item),
			Text:       item.Text,
			Recipients: append([]string(nil), item.Recipients...),
		})
	}
	return result, true
}

func anomalyItemRef(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return asString
	}
	var asObject struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(raw, &asObject); err == nil && len(asObject.ID) > 0 {
		var id string
		if err := json.Unmarshal(asObject.ID, &id); err == nil {
			return id
		}
		return strings.TrimSpace(string(asObject.ID))
	}
	return trimmed
}

func waitForAnomalyKind(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, project, kind string) scene.Anomaly {
	t.Helper()
	var found scene.Anomaly
	h.WaitFor("anomaly "+kind+" for "+project, func() bool {
		result := s.Call("reconcile.list", map[string]any{"project": project})
		if result.Err != nil || result.Status != http.StatusOK {
			return false
		}
		anomalies, ok := decodeAnomalies(result.Body)
		if !ok {
			return false
		}
		for _, anomaly := range anomalies {
			if anomaly.Kind == kind {
				found = anomaly
				return true
			}
		}
		return false
	})
	return found
}

// TestStuckImmediateObservationKeepsOtherProjectOnTime checks the fixed L1
// case where one project's immediate observation never returns
// (REQ-reconcile-002).
func TestStuckImmediateObservationKeepsOtherProjectOnTime(t *testing.T) {
	blockedProject := "acme/blocked"
	otherProject := "acme/other"
	h := testkit.NewHarness(t,
		testkit.WithRules(shortDispatchedRules(t)),
		testkit.WithConfig(func(c *host.Config) {
			c.Reconcile.Interval = 2 * time.Second
		}),
	)
	h.Start()
	h.Register(blockedProject)
	h.Register(otherProject)

	blockedOwner := h.Session(blockedProject, "architect-a")
	otherOwner := h.Session(otherProject, "architect-b")
	otherAssignee := h.Session(otherProject, "engineer-b")

	blockedTask, blockedTaskIssue := scene.Task(t, h, blockedProject, blockedOwner, "Blocked task")
	closeIssue(t, h, blockedProject, blockedTaskIssue)
	overdueUnit := scene.NewUnit(t, h, otherProject, otherOwner, otherAssignee, scene.Options{
		Title: "Dispatched unit",
		Until: ledger.EventDispatched,
	})
	h.Settle()
	t0 := h.Clock().Now().UTC()

	h.GitHub().Fail(fakegithub.Fault{Kind: "timeout", Path: "/repos/" + blockedProject})
	record(t, blockedOwner, blockedTask, ledger.EventCompleted, nil)
	h.Settle()

	// Settled steps record the service as running before the observation blocks.
	h.Clock().Advance(2 * time.Second)
	h.Settle()
	h.Clock().Advance(2 * time.Second)
	h.Settle()
	if got := scene.Anomalies(t, otherOwner, otherProject); len(got) != 0 {
		t.Fatalf("other project anomalies before the limit expired = %+v, want none", got)
	}
	h.Clock().Advance(time.Second)

	h.WaitFor("the blocked project's GitHub request to hang", func() bool {
		return pendingBlockedRequest(h, "/repos/"+blockedProject)
	})
	h.Clock().Advance(2 * time.Second)
	h.Clock().Advance(2 * time.Second)

	found := waitForAnomalyKind(t, h, otherOwner, otherProject, "overdue")
	expectedSince := t0.Add(9 * time.Second)
	if !found.Since.Equal(expectedSince) {
		t.Fatalf("overdue anomaly since = %s, want %s (limit 7s, first scheduled check after it)", found.Since, expectedSince)
	}
	if !pendingBlockedRequest(h, "/repos/"+blockedProject) {
		t.Fatalf("the blocked project's GitHub request finished before the twenty-second timeout")
	}
	anomalies := scene.Anomalies(t, otherOwner, otherProject)
	if len(anomalies) != 1 {
		t.Fatalf("other project anomalies = %+v, want one overdue anomaly", anomalies)
	}
	got := anomalies[0]
	if got.Kind != "overdue" || got.Item != overdueUnit.ID {
		t.Fatalf("anomaly = %+v, want overdue for unit %s", got, overdueUnit.ID)
	}
	if !sameSet(got.Recipients, []string{"architect-b", "engineer-b"}) {
		t.Fatalf("anomaly recipients = %v, want architect-b and engineer-b", got.Recipients)
	}

	h.GitHub().Fail(fakegithub.Fault{})
	h.Stop()
}

// TestStuckImmediateObservationWithTrainStopsCleanly checks that a train
// GitHub bootstrap blocked on one project does not hang shutdown when the
// train module is explicitly enabled (REQ-reconcile-002).
func TestStuckImmediateObservationWithTrainStopsCleanly(t *testing.T) {
	blockedProject := "acme/blocked"
	h := testkit.NewHarness(t,
		testkit.WithTrain(),
		testkit.WithRules(shortDispatchedRules(t)),
		testkit.WithConfig(func(c *host.Config) {
			c.Reconcile.Interval = 2 * time.Second
		}),
	)
	t.Cleanup(func() { h.GitHub().Fail(fakegithub.Fault{}) })
	h.Start()
	h.Register(blockedProject)

	h.GitHub().Fail(fakegithub.Fault{Kind: "timeout", Path: "/repos/" + blockedProject})
	h.Clock().Advance(2 * time.Second)
	// Wait for the train bootstrap capacity read specifically; reconcile reads
	// the same repository and must not satisfy the condition early.
	h.WaitFor("the blocked project's train GitHub request to hang", func() bool {
		return pendingBlockedRequest(h, "/repos/"+blockedProject+"/actions/runs")
	})

	const stopBound = 5 * time.Second
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		h.Stop()
	}()
	select {
	case <-stopped:
	case <-time.After(stopBound):
		h.GitHub().Fail(fakegithub.Fault{})
		t.Fatalf("stopping the harness hung for more than %s with the blocked train request", stopBound)
	}
}
