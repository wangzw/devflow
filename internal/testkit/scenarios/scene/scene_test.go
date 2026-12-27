package scene

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

type captureTB struct {
	testing.TB
	failed bool
	msgs   []string
}

func (c *captureTB) Helper() {}

func (c *captureTB) Fatalf(format string, args ...any) {
	c.failed = true
	c.msgs = append(c.msgs, fmt.Sprintf(format, args...))
}

func newSceneHarness(t *testing.T) (*testkit.Harness, *testkit.FakeSession, *testkit.FakeSession, string, int) {
	t.Helper()
	h := testkit.NewHarness(t, testkit.UpTo(ledger.ModuleName))
	h.Start()
	h.Register("acme/widget")
	owner := h.Session("acme/widget", "architect")
	assignee := h.Session("acme/widget", "engineer-1")
	taskID, taskIssue := Task(t, h, "acme/widget", owner, "Scene task")
	return h, owner, assignee, taskID, taskIssue
}

func itemFor(t *testing.T, h *testkit.Harness, id string) ledger.Item {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatalf("parsing item ID %q: %v", id, err)
	}
	svc := testkit.Resolve[ledger.Service](h)
	var item ledger.Item
	err = dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		item, getErr = svc.Get(tx, ledger.ItemID(n))
		return getErr
	})
	if err != nil {
		t.Fatalf("reading ledger item %s: %v", id, err)
	}
	return item
}

func issueFor(t *testing.T, h *testkit.Harness, project string, number int) (fakegithub.Issue, bool) {
	t.Helper()
	for _, issue := range h.GitHub().Issues(project) {
		if issue.Number == number {
			return issue, true
		}
	}
	return fakegithub.Issue{}, false
}

func mustIssue(t *testing.T, h *testkit.Harness, project string, number int) fakegithub.Issue {
	t.Helper()
	issue, ok := issueFor(t, h, project, number)
	if !ok {
		t.Fatalf("FakeGitHub has no issue %d for %q", number, project)
	}
	return issue
}

func issueCommentBodies(t *testing.T, h *testkit.Harness, project string, issue int) []string {
	t.Helper()
	url := fmt.Sprintf("%s/repos/%s/issues/comments", h.GitHub().URL(), project)
	resp, err := http.Get(url) //nolint:gosec // Reads the test's own fake GitHub server.
	if err != nil {
		t.Fatalf("reading comments for issue %d: %v", issue, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading comments body for issue %d: %v", issue, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("comments for issue %d status = %d: %s", issue, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var comments []struct {
		Body     string `json:"body"`
		IssueURL string `json:"issue_url"`
	}
	if err := json.Unmarshal(raw, &comments); err != nil {
		t.Fatalf("decoding comments for issue %d: %v", issue, err)
	}
	suffix := fmt.Sprintf("/issues/%d", issue)
	bodies := make([]string, 0, len(comments))
	for _, comment := range comments {
		if strings.HasSuffix(comment.IssueURL, suffix) {
			bodies = append(bodies, comment.Body)
		}
	}
	return bodies
}

func assertGitHubIssue(t *testing.T, h *testkit.Harness, project string, number int, wantTitle, wantState string, wantLabels, wantComments []string) fakegithub.Issue {
	t.Helper()
	got := mustIssue(t, h, project, number)
	if got.Title != wantTitle {
		t.Fatalf("issue %d title = %q, want %q", number, got.Title, wantTitle)
	}
	if got.State != wantState {
		t.Fatalf("issue %d state = %q, want %q", number, got.State, wantState)
	}
	assertLabels(t, number, got.Labels, wantLabels)
	if comments := issueCommentBodies(t, h, project, number); strings.Join(comments, "\n") != strings.Join(wantComments, "\n") {
		t.Fatalf("issue %d comments = %q, want %q", number, comments, wantComments)
	}
	return got
}

func assertLabels(t *testing.T, number int, got, want []string) {
	t.Helper()
	gotSorted := slices.Clone(got)
	wantSorted := slices.Clone(want)
	slices.Sort(gotSorted)
	slices.Sort(wantSorted)
	if !slices.Equal(gotSorted, wantSorted) {
		t.Fatalf("issue %d labels = %v, want %v", number, got, want)
	}
}

func commitCount(t *testing.T, repo *testkit.SandboxRepo, dir, from, to string) int {
	t.Helper()
	out, err := repo.Git(dir, "rev-list", "--count", from+".."+to)
	if err != nil {
		t.Fatalf("counting commits %s..%s: %v", from, to, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("parsing commit count %q: %v", out, err)
	}
	return n
}

// TestSceneCreatedUnitAndSkipError covers the design-testing.md scenario opening
// acceptance that an empty Until stops at created with no status label, that
// To fails when it would skip steps, and that a NoIssue unit advances without
// an issue (REQ-workflow-012, REQ-workflow-015).
func TestSceneCreatedUnitAndSkipError(t *testing.T) {
	h, _, assignee, taskID, taskIssue := newSceneHarness(t)
	u := NewUnit(t, h, "acme/widget", h.Session("acme/widget", "architect"), assignee, Options{
		Title:  "Created only",
		Parent: taskID,
		Until:  "",
	})
	if u == nil || u.ID == "" {
		t.Fatalf("NewUnit returned %+v", u)
	}
	if u.Issue <= taskIssue {
		t.Fatalf("unit issue = %d, want greater than task issue %d", u.Issue, taskIssue)
	}
	if u.Branch != "" || u.Commit != "" || u.Segment != "" || u.Tip != "" || u.Base != "" {
		t.Fatalf("created unit has branches set: %+v", u)
	}
	item := itemFor(t, h, u.ID)
	if item.Kind != ledger.KindUnit || item.Status != ledger.EventCreated {
		t.Fatalf("unit item = %+v, want unit at created", item)
	}
	if !u.hasIssue {
		t.Fatalf("created unit hasIssue = false, want an issue")
	}
	h.GitHub().AddComment("acme/widget", u.Issue, "created unit comment")
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Created only", "open", nil, []string{"created unit comment"})

	cap := &captureTB{TB: t}
	realTB := u.t
	u.t = cap
	u.To(ledger.EventApproved)
	u.t = realTB
	if !cap.failed {
		t.Fatalf("To(approved) from created succeeded, want an error")
	}
	if u.state != ledger.EventCreated || u.Branch != "" {
		t.Fatalf("failed To changed unit: state=%s branch=%q", u.state, u.Branch)
	}
	if got := itemFor(t, h, u.ID); got.Status != ledger.EventCreated {
		t.Fatalf("ledger status after failed To = %s, want created", got.Status)
	}

	noIssue := NewUnit(t, h, "acme/widget", h.Session("acme/widget", "architect"), assignee, Options{
		Title:           "No issue unit",
		Parent:          taskID,
		NoIssue:         true,
		Until:           "",
		DiscardUnlanded: true,
	})
	if noIssue.Issue != 0 || noIssue.hasIssue {
		t.Fatalf("NoIssue unit issue = %d, hasIssue=%v, want no issue", noIssue.Issue, noIssue.hasIssue)
	}
	if got := itemFor(t, h, noIssue.ID); got.Issue != 0 || got.Status != ledger.EventCreated {
		t.Fatalf("NoIssue unit item = %+v, want created without issue", got)
	}
	if issues := h.GitHub().Issues("acme/widget"); len(issues) != 2 {
		t.Fatalf("FakeGitHub issues after NoIssue unit = %+v, want only task and first unit", issues)
	}
	noIssue.To(ledger.EventDispatched)
	noIssue.To(ledger.EventStarted)
	noIssueBranch := noIssue.Branch
	noIssue.To(ledger.EventSubmitted)
	noIssue.To(ledger.EventApproved)
	noIssue.To(ledger.EventCompleted)
	if got := itemFor(t, h, noIssue.ID); got.Status != ledger.EventCompleted {
		t.Fatalf("NoIssue unit status after completing = %s, want completed", got.Status)
	}
	if exists, err := localBranchExists(h.Repo("acme/widget"), h.Repo("acme/widget").Path(), noIssueBranch); err != nil || exists {
		t.Fatalf("NoIssue unit work branch %s still exists (exists=%v, err=%v)", noIssueBranch, exists, err)
	}
	if issues := h.GitHub().Issues("acme/widget"); len(issues) != 2 {
		t.Fatalf("FakeGitHub issues after NoIssue unit completed = %+v, want no new issue", issues)
	}

	u.SetLabel("needs-info")
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Created only", "open", []string{"needs-info"}, []string{"created unit comment"})
	u.SetLabel("")
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Created only", "open", nil, []string{"created unit comment"})
	u.CloseIssue()
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Created only", "closed", nil, []string{"created unit comment"})
	h.Stop()
}

// TestSceneFetchTargetAfterForcedRewrite covers a unit starting after a forced
// target rewrite updates the remote-tracking ref to an orphan commit
// (design-testing.md, REQ-workflow-015).
func TestSceneFetchTargetAfterForcedRewrite(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	rewrite := repo.Clone("forced-rewrite")
	h.Settle()
	if _, err := repo.Git(rewrite, "checkout", "-q", "--orphan", "rewrite"); err != nil {
		t.Fatalf("creating an orphan branch for the forced rewrite: %v", err)
	}
	rewritten := repo.Commit(rewrite, map[string]string{"rewritten.txt": "rewritten\n"})
	repo.ResetTarget(rewritten)
	h.Settle()
	if got := repo.RemoteHeads()["main"]; got != rewritten {
		t.Fatalf("remote main after ResetTarget = %q, want %q", got, rewritten)
	}

	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Started after forced rewrite",
		Parent: taskID,
		Until:  ledger.EventDispatched,
	})
	u.To(ledger.EventStarted)
	if u.Branch == "" || len(u.Commit) != 40 {
		t.Fatalf("started unit branch/commit = %q/%q", u.Branch, u.Commit)
	}
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Started after forced rewrite", "open", []string{"in-progress"}, nil)
	if head, err := branchHeadOf(repo, repo.Path(), u.Branch); err != nil || head != u.Commit {
		t.Fatalf("work branch %s head = %q (err=%v), want %s", u.Branch, head, err, u.Commit)
	}

	u.To(ledger.EventSubmitted)
	u.To(ledger.EventApproved)
	u.To(ledger.EventBoarded)
	if u.Base != rewritten {
		t.Fatalf("segment base after forced rewrite = %s, want %s", u.Base, rewritten)
	}
	if ok, err := isAncestor(repo, repo.Path(), rewritten, u.Tip); err != nil || !ok {
		t.Fatalf("segment tip %s is not based on rewritten target %s (err=%v)", u.Tip, rewritten, err)
	}
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Started after forced rewrite", "open", nil, nil)
	h.Stop()
}

// TestSceneUnitStepsAndBranches covers the design-testing.md scenario opening
// acceptance up to boarding, including the issue label and close rules of
// REQ-workflow-015 and REQ-workflow-016, work and merge segment branches,
// replaying a commit after the target moves, and completion/withdrawal
// cleanup. The landing and no-anomaly acceptance is covered by
// TestSceneAcceptanceTwoUnitsLandedAndCompleted.
func TestSceneUnitStepsAndBranches(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	targetHead := repo.RemoteHeads()["main"]
	if targetHead == "" {
		t.Fatalf("sandbox has no main head")
	}

	u1 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "First unit",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	if u1.Branch == "" || len(u1.Commit) != 40 {
		t.Fatalf("boarded unit work branch/commit = %q/%q", u1.Branch, u1.Commit)
	}
	if !strings.HasPrefix(u1.Segment, "train/main/") || len(u1.Tip) != 40 || len(u1.Base) != 40 {
		t.Fatalf("boarded unit segment = branch %q tip %q base %q", u1.Segment, u1.Tip, u1.Base)
	}
	if u1.Base != targetHead {
		t.Fatalf("unit segment base = %s, want target head %s", u1.Base, targetHead)
	}
	if u1.Tip != u1.Commit {
		t.Fatalf("unmoved target segment tip = %s, want work branch head %s", u1.Tip, u1.Commit)
	}
	if got := commitCount(t, repo, repo.Path(), u1.Base, u1.Tip); got != 1 {
		t.Fatalf("unmoved target segment has %d commits, want 1", got)
	}
	if item := itemFor(t, h, u1.ID); item.Status != ledger.EventBoarded {
		t.Fatalf("unit status = %s, want boarded", item.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u1.Issue, "First unit", "open", nil, nil)
	if exists, err := localBranchExists(repo, h.Repo("acme/widget").Path(), u1.Branch); err != nil || !exists {
		t.Fatalf("work branch %s missing (exists=%v, err=%v)", u1.Branch, exists, err)
	}
	if head, err := branchHeadOf(repo, repo.Path(), u1.Branch); err != nil || head != u1.Commit {
		t.Fatalf("work branch head = %q (err=%v), want %s", head, err, u1.Commit)
	}
	if head, err := branchHeadOf(repo, repo.Path(), u1.Segment); err != nil || head != u1.Tip {
		t.Fatalf("segment branch head = %q (err=%v), want %s", head, err, u1.Tip)
	}
	if heads := repo.RemoteHeads(); heads[u1.Segment] != u1.Tip {
		t.Fatalf("remote segment head = %q, want %s", heads[u1.Segment], u1.Tip)
	}
	if heads := repo.RemoteHeads(); heads["main"] != targetHead {
		t.Fatalf("boarding changed target branch from %s to %s", targetHead, heads["main"])
	}

	u2 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Second unit",
		Parent: taskID,
	})
	h.GitHub().AddComment("acme/widget", u2.Issue, "u2 transition comment")
	assertGitHubIssue(t, h, "acme/widget", u2.Issue, "Second unit", "open", nil, []string{"u2 transition comment"})
	expectStep := func(event ledger.Event, status ledger.Event, labels string, ended bool) {
		t.Helper()
		u2.To(event)
		if got := itemFor(t, h, u2.ID); got.Status != status {
			t.Fatalf("after %s status = %s, want %s", event, got.Status, status)
		}
		if u2.state != status {
			t.Fatalf("after %s unit state = %s, want %s", event, u2.state, status)
		}
		var wantLabels []string
		if labels != "" {
			wantLabels = strings.Split(labels, ",")
		}
		wantState := "open"
		if ended {
			wantState = "closed"
		}
		assertGitHubIssue(t, h, "acme/widget", u2.Issue, "Second unit", wantState, wantLabels, []string{"u2 transition comment"})
	}
	expectStep(ledger.EventDispatched, ledger.EventDispatched, "", false)
	expectStep(ledger.EventStarted, ledger.EventStarted, "in-progress", false)
	expectStep(ledger.EventSubmitted, ledger.EventSubmitted, "needs-acceptance", false)
	expectStep(ledger.EventReturned, ledger.EventReturned, "in-progress", false)
	expectStep(ledger.EventStarted, ledger.EventStarted, "in-progress", false)
	expectStep(ledger.EventSubmitted, ledger.EventSubmitted, "needs-acceptance", false)
	expectStep(ledger.EventApproved, ledger.EventApproved, "", false)
	expectStep(ledger.EventBoarded, ledger.EventBoarded, "", false)
	if u2.Segment == "" || u2.Segment == u1.Segment {
		t.Fatalf("segment branches = %q and %q, want two distinct names", u1.Segment, u2.Segment)
	}
	if heads := repo.RemoteHeads(); heads[u2.Segment] != u2.Tip {
		t.Fatalf("remote second segment head = %q, want %s", heads[u2.Segment], u2.Tip)
	}

	u3 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Completed unit",
		Parent:          taskID,
		Until:           ledger.EventApproved,
		DiscardUnlanded: true,
	})
	u3Branch := u3.Branch
	u3.To(ledger.EventCompleted)
	if got := itemFor(t, h, u3.ID); got.Status != ledger.EventCompleted {
		t.Fatalf("completed unit status = %s", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u3.Issue, "Completed unit", "closed", nil, nil)
	if exists, err := localBranchExists(repo, repo.Path(), u3Branch); err != nil || exists {
		t.Fatalf("completed unit work branch %s still exists (exists=%v, err=%v)", u3Branch, exists, err)
	}

	u4 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Withdrawn unit",
		Parent:          taskID,
		Until:           ledger.EventStarted,
		DiscardUnlanded: true,
	})
	u4Branch := u4.Branch
	u4.To(ledger.EventWithdrawn)
	if got := itemFor(t, h, u4.ID); got.Status != ledger.EventWithdrawn {
		t.Fatalf("withdrawn unit status = %s", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u4.Issue, "Withdrawn unit", "closed", []string{"in-progress"}, nil)
	if exists, err := localBranchExists(repo, repo.Path(), u4Branch); err != nil || exists {
		t.Fatalf("withdrawn unit work branch %s still exists (exists=%v, err=%v)", u4Branch, exists, err)
	}

	u5 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Unit after target move",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	other := repo.Clone("other")
	h.Settle()
	advanced := repo.Commit(other, map[string]string{"target-advance.txt": "advance\n"})
	repo.Push(other, "main")
	h.Settle()
	u5.To(ledger.EventBoarded)
	if u5.Base != advanced {
		t.Fatalf("segment base = %s, want moved target head %s", u5.Base, advanced)
	}
	if u5.Tip == u5.Commit {
		t.Fatalf("segment tip %s reused work commit after target moved", u5.Tip)
	}
	if ok, err := isAncestor(repo, repo.Path(), advanced, u5.Tip); err != nil || !ok {
		t.Fatalf("segment tip %s is not based on moved target %s (err=%v)", u5.Tip, advanced, err)
	}
	if got := commitCount(t, repo, repo.Path(), u5.Base, u5.Tip); got != 1 {
		t.Fatalf("moved target segment has %d commits, want 1 replayed commit", got)
	}
	if heads := repo.RemoteHeads(); heads[u5.Segment] != u5.Tip {
		t.Fatalf("remote segment head = %q, want %s", heads[u5.Segment], u5.Tip)
	}
	assertGitHubIssue(t, h, "acme/widget", u5.Issue, "Unit after target move", "open", nil, nil)

	u6 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Unboarded unit",
		Parent:          taskID,
		Until:           ledger.EventBoarded,
		DiscardUnlanded: true,
	})
	u6Segment, u6Branch := u6.Segment, u6.Branch
	u6.To(ledger.EventUnboarded)
	if got := itemFor(t, h, u6.ID); got.Status != ledger.EventUnboarded {
		t.Fatalf("unboarded unit status = %s", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u6.Issue, "Unboarded unit", "open", nil, nil)
	if heads := repo.RemoteHeads(); heads[u6Segment] != "" {
		t.Fatalf("unboarded segment branch %s remains on the remote", u6Segment)
	}
	if exists, err := localBranchExists(repo, repo.Path(), u6Segment); err != nil || exists {
		t.Fatalf("unboarded segment branch %s still exists locally (exists=%v, err=%v)", u6Segment, exists, err)
	}
	if u6.Segment != "" || u6.Tip != "" || u6.Base != "" {
		t.Fatalf("unboarded unit kept segment fields: %q/%q/%q", u6.Segment, u6.Tip, u6.Base)
	}
	if exists, err := localBranchExists(repo, repo.Path(), u6Branch); err != nil || !exists {
		t.Fatalf("unboarded unit work branch %s missing (exists=%v, err=%v)", u6Branch, exists, err)
	}
	h.Stop()
}

// TestSceneAcceptanceTwoUnitsLandedAndCompleted covers the design-testing.md
// scenario opening acceptance: two units under one task run from creation
// through landing, branch cleanup and task completion; elapsing one hour
// raises no anomalies (REQ-workflow-015, REQ-reconcile-001).
func TestSceneAcceptanceTwoUnitsLandedAndCompleted(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
	}))
	h.Start()
	h.Register("acme/widget")
	owner := h.Session("acme/widget", "architect-a")
	assignee := h.Session("acme/widget", "engineer-1")
	repo := h.Repo("acme/widget")

	taskID, taskIssue := Task(t, h, "acme/widget", owner, "Acceptance task")
	titles := []string{"First acceptance unit", "Second acceptance unit"}
	units := make([]*Unit, len(titles))
	for i, title := range titles {
		units[i] = NewUnit(t, h, "acme/widget", owner, assignee, Options{
			Title:  title,
			Parent: taskID,
		})
	}
	for i, u := range units {
		if u.Branch != "" || u.Segment != "" {
			t.Fatalf("created unit %s has branch %q and segment %q, want none", u.ID, u.Branch, u.Segment)
		}
		assertGitHubIssue(t, h, "acme/widget", u.Issue, titles[i], "open", nil, nil)
	}

	for i, u := range units {
		u.To(ledger.EventDispatched)
		u.To(ledger.EventStarted)
		u.CompleteWorkItems()
		u.To(ledger.EventSubmitted)
		u.To(ledger.EventApproved)
		u.To(ledger.EventBoarded)
		segment, branch, tip := u.Segment, u.Branch, u.Tip
		u.To(ledger.EventLanded)
		if got := itemFor(t, h, u.ID); got.Status != ledger.EventLanded {
			t.Fatalf("unit %s status after landing = %s, want landed", u.ID, got.Status)
		}
		assertGitHubIssue(t, h, "acme/widget", u.Issue, titles[i], "closed", nil, nil)
		if heads := repo.RemoteHeads(); heads["main"] != tip {
			t.Fatalf("remote main after unit %s landing = %q, want %s", u.ID, heads["main"], tip)
		}
		for _, name := range []string{segment, branch} {
			if heads := repo.RemoteHeads(); heads[name] != "" {
				t.Fatalf("landed branch %s remains on the remote after unit %s landing", name, u.ID)
			}
			if exists, err := localBranchExists(repo, repo.Path(), name); err != nil || exists {
				t.Fatalf("landed branch %s still exists locally after unit %s landing (exists=%v, err=%v)",
					name, u.ID, exists, err)
			}
		}
	}
	// Let the ledger propagate children-ended before completing the task.
	h.Settle()

	now := h.Clock().Now().UTC()
	task := mustIssue(t, h, "acme/widget", taskIssue)
	task.State = "closed"
	task.ClosedAt = now
	task.UpdatedAt = now
	h.GitHub().SetIssue("acme/widget", task)
	owner.Do(t, "ledger.record", map[string]any{
		"items": []string{taskID},
		"event": string(ledger.EventCompleted),
		"note":  "completed",
	}, nil)
	h.Settle()
	if got := itemFor(t, h, taskID); got.Status != ledger.EventCompleted {
		t.Fatalf("task status after completion = %s, want completed", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", taskIssue, "Acceptance task", "closed", []string{"in-progress"}, nil)

	h.Elapse(time.Hour)
	if anomalies := Anomalies(t, owner, "acme/widget"); len(anomalies) != 0 {
		t.Fatalf("anomalies after one hour = %+v, want none", anomalies)
	}
	for _, s := range []*testkit.FakeSession{owner, assignee} {
		for _, notice := range Received(t, h, s, 0) {
			if notice.Event == "anomaly" {
				t.Fatalf("session received anomaly notice after one hour: %+v", notice)
			}
		}
	}

	// Positive control on the same path: a direct commit on the target branch
	// must raise an anomaly after grace and notify the owner.
	other := repo.Clone("acceptance-direct-target")
	h.Settle()
	direct := repo.Commit(other, map[string]string{"direct-target.txt": "direct\n"})
	repo.Push(other, "main")
	h.Elapse(10 * time.Minute)
	h.Elapse(25 * time.Minute)
	positives := Anomalies(t, owner, "acme/widget")
	var positive *Anomaly
	for i := range positives {
		if positives[i].Kind == "target-commit-unrecorded" && strings.Contains(positives[i].Text, direct[:7]) {
			positive = &positives[i]
		}
	}
	if positive == nil {
		t.Fatalf("positive control anomalies after direct target commit = %+v, want target-commit-unrecorded for %s", positives, direct[:7])
	}
	if positive.Item != "" || len(positive.Recipients) != 1 || positive.Recipients[0] != "architect-a" {
		t.Fatalf("positive control anomaly = %+v, want no item and recipient architect-a", *positive)
	}
	var positiveNotice *testkit.Notification
	for _, notice := range Received(t, h, owner, 0) {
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
	h.Stop()
}

// TestSceneTaskDispatchIssuePreservesTaskIssue covers REQ-workflow-016 and the
// rules.yaml issue-state unit-dispatched rule (in-progress and needs-acceptance
// are allowed status labels). Dispatching a child unit changes only the parent
// task issue's status label when needed, preserving its title, other labels and
// comments. FakeGitHub does not model an issue body separately.
func TestSceneTaskDispatchIssuePreservesTaskIssue(t *testing.T) {
	h, owner, assignee, taskID, taskIssue := newSceneHarness(t)
	now := h.Clock().Now().UTC()
	created := now.Add(-3 * time.Hour)
	old := now.Add(-2 * time.Hour)
	setParentIssue := func(labels []string) {
		t.Helper()
		h.GitHub().SetIssue("acme/widget", fakegithub.Issue{
			Number:    taskIssue,
			Title:     "Parent title",
			State:     "open",
			Labels:    labels,
			CreatedAt: created,
			UpdatedAt: old,
		})
	}

	setParentIssue([]string{"area/x", "needs-info", "kind/feature"})
	h.GitHub().AddComment("acme/widget", taskIssue, "keep this comment")

	NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Dispatched child",
		Parent: taskID,
		Until:  ledger.EventDispatched,
	})
	got := mustIssue(t, h, "acme/widget", taskIssue)
	if got.Title != "Parent title" || got.State != "open" {
		t.Fatalf("parent task issue after dispatch = %+v, want title and open state preserved", got)
	}
	assertLabels(t, taskIssue, got.Labels, []string{"area/x", "kind/feature", "in-progress"})
	if !got.UpdatedAt.Equal(now) {
		t.Fatalf("parent task UpdatedAt after label change = %v, want %v", got.UpdatedAt, now)
	}
	if comments := issueCommentBodies(t, h, "acme/widget", taskIssue); strings.Join(comments, "|") != "keep this comment" {
		t.Fatalf("parent task comments after dispatch = %v, want preserved", comments)
	}

	setParentIssue([]string{"area/x", "in-progress", "kind/feature"})
	NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Child with allowed label",
		Parent: taskID,
		Until:  ledger.EventDispatched,
	})
	got = mustIssue(t, h, "acme/widget", taskIssue)
	assertLabels(t, taskIssue, got.Labels, []string{"area/x", "in-progress", "kind/feature"})
	if !got.UpdatedAt.Equal(old) {
		t.Fatalf("parent task UpdatedAt with allowed in-progress = %v, want unchanged %v", got.UpdatedAt, old)
	}
	if comments := issueCommentBodies(t, h, "acme/widget", taskIssue); strings.Join(comments, "|") != "keep this comment" {
		t.Fatalf("parent task comments after unchanged dispatch = %v, want preserved", comments)
	}

	setParentIssue([]string{"kind/feature", "needs-acceptance"})
	NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Child with needs-acceptance",
		Parent: taskID,
		Until:  ledger.EventDispatched,
	})
	got = mustIssue(t, h, "acme/widget", taskIssue)
	assertLabels(t, taskIssue, got.Labels, []string{"kind/feature", "needs-acceptance"})
	if !got.UpdatedAt.Equal(old) {
		t.Fatalf("parent task UpdatedAt with allowed needs-acceptance = %v, want unchanged %v", got.UpdatedAt, old)
	}
	if got.Title != "Parent title" {
		t.Fatalf("parent task title = %q, want Parent title", got.Title)
	}
	h.Stop()
}

// TestSceneLabelsPreserveNonStatus covers non-status labels staying on the unit
// issue through SetLabel and status transitions and on the parent task issue
// through dispatch (REQ-workflow-015, REQ-workflow-016).
func TestSceneLabelsPreserveNonStatus(t *testing.T) {
	h, owner, assignee, taskID, taskIssue := newSceneHarness(t)
	now := h.Clock().Now().UTC()
	parent := mustIssue(t, h, "acme/widget", taskIssue)
	h.GitHub().SetIssue("acme/widget", fakegithub.Issue{
		Number:    taskIssue,
		Title:     "Parent title",
		State:     "open",
		Labels:    []string{"kind/feature", "area/x"},
		CreatedAt: parent.CreatedAt,
		UpdatedAt: now,
	})
	h.GitHub().AddComment("acme/widget", taskIssue, "parent comment")

	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Label unit",
		Parent: taskID,
		Until:  "",
	})
	created := mustIssue(t, h, "acme/widget", u.Issue)
	h.GitHub().SetIssue("acme/widget", fakegithub.Issue{
		Number:    u.Issue,
		Title:     created.Title,
		State:     created.State,
		Labels:    []string{"kind/feature", "area/x"},
		CreatedAt: created.CreatedAt,
		UpdatedAt: now,
	})
	h.GitHub().AddComment("acme/widget", u.Issue, "unit comment")

	u.SetLabel("needs-info")
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Label unit", "open",
		[]string{"kind/feature", "area/x", "needs-info"}, []string{"unit comment"})

	u.To(ledger.EventDispatched)
	assertGitHubIssue(t, h, "acme/widget", taskIssue, "Parent title", "open",
		[]string{"kind/feature", "area/x", "in-progress"}, []string{"parent comment"})
	u.To(ledger.EventStarted)
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Label unit", "open",
		[]string{"kind/feature", "area/x", "in-progress"}, []string{"unit comment"})
	h.Stop()
}

// TestSceneBoardedTransitions covers a boarded unit withdrawn or returned
// without unboarding keeping its merge segment for later landing, while
// withdrawal after unboarding cleans up (design-testing.md fixed L1 case, REQ-ledger-033).
func TestSceneBoardedTransitions(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")

	u1 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Withdrawn from boarded",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	u1Segment, u1Tip := u1.Segment, u1.Tip
	h.GitHub().AddComment("acme/widget", u1.Issue, "withdrawn comment")
	u1.To(ledger.EventWithdrawn)
	if got := itemFor(t, h, u1.ID); got.Status != ledger.EventWithdrawn {
		t.Fatalf("withdrawn-from-boarded status = %s, want withdrawn", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u1.Issue, "Withdrawn from boarded", "closed", nil, []string{"withdrawn comment"})
	if heads := repo.RemoteHeads(); heads[u1Segment] != u1Tip {
		t.Fatalf("withdrawn-from-boarded segment %s remote head = %q, want %s", u1Segment, heads[u1Segment], u1Tip)
	}
	if exists, err := localBranchExists(repo, repo.Path(), u1Segment); err != nil || !exists {
		t.Fatalf("withdrawn-from-boarded segment branch %s missing (exists=%v, err=%v)", u1Segment, exists, err)
	}
	if !u1.hasSegment() {
		t.Fatalf("withdrawn-from-boarded unit lost Segment field")
	}

	u2 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Returned from boarded",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	u2Segment, u2Tip := u2.Segment, u2.Tip
	h.GitHub().AddComment("acme/widget", u2.Issue, "returned comment")
	u2.To(ledger.EventReturned)
	if got := itemFor(t, h, u2.ID); got.Status != ledger.EventReturned {
		t.Fatalf("returned-from-boarded status = %s, want returned", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u2.Issue, "Returned from boarded", "open", []string{"in-progress"}, []string{"returned comment"})
	if heads := repo.RemoteHeads(); heads[u2Segment] != u2Tip {
		t.Fatalf("returned-from-boarded segment %s remote head = %q, want %s", u2Segment, heads[u2Segment], u2Tip)
	}
	if exists, err := localBranchExists(repo, repo.Path(), u2Segment); err != nil || !exists {
		t.Fatalf("returned-from-boarded segment branch %s missing (exists=%v, err=%v)", u2Segment, exists, err)
	}

	u3 := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Unboarded then withdrawn",
		Parent:          taskID,
		Until:           ledger.EventBoarded,
		DiscardUnlanded: true,
	})
	u3Segment, u3Branch := u3.Segment, u3.Branch
	u3.To(ledger.EventUnboarded)
	if u3.Segment != "" {
		t.Fatalf("unboarded unit kept Segment field %q", u3.Segment)
	}
	u3.To(ledger.EventWithdrawn)
	if got := itemFor(t, h, u3.ID); got.Status != ledger.EventWithdrawn {
		t.Fatalf("unboarded-then-withdrawn status = %s, want withdrawn", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u3.Issue, "Unboarded then withdrawn", "closed", nil, nil)
	if heads := repo.RemoteHeads(); heads[u3Segment] != "" {
		t.Fatalf("unboarded-then-withdrawn segment %s still exists remotely", u3Segment)
	}
	if exists, err := localBranchExists(repo, repo.Path(), u3Branch); err != nil || exists {
		t.Fatalf("unboarded-then-withdrawn work branch %s still exists (exists=%v, err=%v)", u3Branch, exists, err)
	}

	transitions := []struct {
		name       string
		from       ledger.Event
		ended      bool
		hasSegment bool
		to         ledger.Event
		wantErr    bool
	}{
		{"boarded to returned", ledger.EventBoarded, false, true, ledger.EventReturned, false},
		{"boarded to withdrawn", ledger.EventBoarded, false, true, ledger.EventWithdrawn, false},
		{"returned with segment to landed", ledger.EventReturned, false, true, ledger.EventLanded, false},
		{"returned without segment to landed", ledger.EventReturned, false, false, ledger.EventLanded, true},
		{"withdrawn with segment to landed", ledger.EventWithdrawn, true, true, ledger.EventLanded, false},
		{"withdrawn without segment to landed", ledger.EventWithdrawn, true, false, ledger.EventLanded, true},
	}
	for _, tc := range transitions {
		err := checkTransition(tc.from, tc.ended, tc.hasSegment, tc.to)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: checkTransition(%s, ended=%v, hasSegment=%v, %s) error = %v, wantErr %v",
				tc.name, tc.from, tc.ended, tc.hasSegment, tc.to, err, tc.wantErr)
		}
	}
	h.Stop()
}

// TestSceneSegmentReplaysCommits covers every unit commit being replayed
// individually onto a moved target base without a squash merge commit
// (design-testing.md, REQ-workflow-015).
func TestSceneSegmentReplaysCommits(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Multi-commit unit",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	firstCommit := u.Commit

	h.Settle()
	_ = repo.Commit(repo.Path(), map[string]string{"unit-extra-1.txt": "one\n"})
	h.Settle()
	_ = repo.Commit(repo.Path(), map[string]string{"unit-extra-2.txt": "two\n"})
	h.Settle()
	workHead, workErr := branchHeadOf(repo, repo.Path(), u.Branch)
	if workErr != nil {
		t.Fatalf("reading work branch head: %v", workErr)
	}
	if workHead == firstCommit {
		t.Fatalf("work branch head did not advance after extra commits")
	}

	other := repo.Clone("replay-other")
	h.Settle()
	advanced := repo.Commit(other, map[string]string{"target-advance.txt": "advance\n"})
	repo.Push(other, "main")
	h.Settle()

	u.To(ledger.EventBoarded)
	if u.Base != advanced {
		t.Fatalf("segment base = %s, want moved target head %s", u.Base, advanced)
	}
	if u.Commit != workHead {
		t.Fatalf("unit Commit = %s, want work branch head %s", u.Commit, workHead)
	}
	if u.Tip == workHead {
		t.Fatalf("replayed segment tip %s reused work branch head", u.Tip)
	}
	if got := commitCount(t, repo, repo.Path(), u.Base, u.Tip); got != 3 {
		t.Fatalf("replayed segment has %d commits, want 3 individual commits", got)
	}
	if ok, ancErr := isAncestor(repo, repo.Path(), advanced, u.Tip); ancErr != nil || !ok {
		t.Fatalf("replayed segment tip %s is not based on moved target %s (err=%v)", u.Tip, advanced, ancErr)
	}
	head, headErr := branchHeadOf(repo, repo.Path(), u.Branch)
	if headErr != nil || head != workHead {
		t.Fatalf("work branch head after replay = %q (err=%v), want %s", head, headErr, workHead)
	}
	files, filesErr := repo.Git(repo.Path(), "ls-tree", "-r", "--name-only", u.Tip)
	if filesErr != nil {
		t.Fatalf("listing files in replayed tip: %v", filesErr)
	}
	for _, name := range []string{fmt.Sprintf("unit-%s.txt", u.ID), "unit-extra-1.txt", "unit-extra-2.txt"} {
		if !strings.Contains(files, name) {
			t.Errorf("replayed tip files %q do not include %s", files, name)
		}
	}
	h.Stop()
}

// TestSceneSegmentStartRecomputesMergeBase covers boarding computing the
// merge-base at boarding time rather than reusing an earlier start commit
// (design-testing.md, REQ-workflow-015).
func TestSceneSegmentStartRecomputesMergeBase(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	initial := repo.RemoteHeads()["main"]
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Rebased before boarding",
		Parent: taskID,
		Until:  ledger.EventStarted,
	})
	h.Settle()
	_ = repo.Commit(repo.Path(), map[string]string{"unit-extra-1.txt": "one\n"})
	h.Settle()
	_ = repo.Commit(repo.Path(), map[string]string{"unit-extra-2.txt": "two\n"})
	h.Settle()

	other := repo.Clone("merge-base-other")
	h.Settle()
	firstTarget := repo.Commit(other, map[string]string{"target-advance-1.txt": "one\n"})
	repo.Push(other, "main")
	h.Settle()
	if _, err := repo.Git(repo.Path(), "fetch", "-q", "origin"); err != nil {
		t.Fatalf("fetching first target advance into the work clone: %v", err)
	}
	if _, err := repo.Git(repo.Path(), "rebase", "-q", "--onto", "origin/main", initial); err != nil {
		t.Fatalf("rebasing the unit commits onto %s: %v", firstTarget, err)
	}
	rebasedHead, err := branchHeadOf(repo, repo.Path(), u.Branch)
	if err != nil {
		t.Fatalf("reading rebased work branch head: %v", err)
	}
	if got := commitCount(t, repo, repo.Path(), firstTarget, rebasedHead); got != 3 {
		t.Fatalf("rebased work branch has %d commits since %s, want 3", got, firstTarget)
	}

	h.Settle()
	secondTarget := repo.Commit(other, map[string]string{"target-advance-2.txt": "two\n"})
	repo.Push(other, "main")
	h.Settle()

	u.To(ledger.EventSubmitted)
	u.To(ledger.EventApproved)
	u.To(ledger.EventBoarded)
	if u.Base != secondTarget {
		t.Fatalf("segment base = %s, want second target head %s", u.Base, secondTarget)
	}
	if u.Tip == rebasedHead {
		t.Fatalf("segment tip %s reused rebased work branch head", u.Tip)
	}
	if got := commitCount(t, repo, repo.Path(), u.Base, u.Tip); got != 3 {
		t.Fatalf("replayed segment has %d commits, want 3 unit commits", got)
	}
	if ok, ancErr := isAncestor(repo, repo.Path(), secondTarget, u.Tip); ancErr != nil || !ok {
		t.Fatalf("segment tip %s is not based on %s (err=%v)", u.Tip, secondTarget, ancErr)
	}
	head, headErr := branchHeadOf(repo, repo.Path(), u.Branch)
	if headErr != nil || head != rebasedHead {
		t.Fatalf("work branch head after replay = %q (err=%v), want %s", head, headErr, rebasedHead)
	}
	files, filesErr := repo.Git(repo.Path(), "ls-tree", "-r", "--name-only", u.Tip)
	if filesErr != nil {
		t.Fatalf("listing files in replayed tip: %v", filesErr)
	}
	for _, name := range []string{fmt.Sprintf("unit-%s.txt", u.ID), "unit-extra-1.txt", "unit-extra-2.txt"} {
		if !strings.Contains(files, name) {
			t.Errorf("replayed tip files %q do not include %s", files, name)
		}
	}
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Rebased before boarding", "open", nil, nil)
	h.Stop()
}

// TestSceneOptionsDirLinkedWorktree covers Options.Dir pointing at a linked
// worktree whose branch the unit adopts, replays after target moves and
// removes with its branch on cleanup (design-testing.md, REQ-workflow-015).
func TestSceneOptionsDirLinkedWorktree(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	h.Settle()
	wt := repo.Worktree(repo.Path(), "feature/linked")
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("linked worktree %s missing before unit: %v", wt, err)
	}
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Linked worktree unit",
		Parent:          taskID,
		Dir:             wt,
		Until:           ledger.EventApproved,
		DiscardUnlanded: true,
	})
	if u.Branch != "feature/linked" {
		t.Fatalf("linked worktree unit branch = %q, want feature/linked", u.Branch)
	}
	if cur, err := currentBranch(repo, wt); err != nil || cur != "feature/linked" {
		t.Fatalf("linked worktree current branch = %q (err=%v), want feature/linked", cur, err)
	}

	other := repo.Clone("linked-other")
	h.Settle()
	advanced := repo.Commit(other, map[string]string{"target-advance.txt": "advance\n"})
	repo.Push(other, "main")
	h.Settle()
	u.To(ledger.EventBoarded)
	if u.Base != advanced {
		t.Fatalf("linked worktree segment base = %s, want moved target head %s", u.Base, advanced)
	}
	if u.Tip == u.Commit {
		t.Fatalf("linked worktree segment tip %s reused work commit after target moved", u.Tip)
	}
	if ok, ancErr := isAncestor(repo, repo.Path(), advanced, u.Tip); ancErr != nil || !ok {
		t.Fatalf("linked worktree segment tip %s is not based on %s (err=%v)", u.Tip, advanced, ancErr)
	}
	if cur, err := currentBranch(repo, wt); err != nil || cur != "feature/linked" {
		t.Fatalf("linked worktree branch changed during boarding: %q (err=%v)", cur, err)
	}
	if head, err := branchHeadOf(repo, wt, u.Branch); err != nil || head != u.Commit {
		t.Fatalf("linked worktree work branch head = %q (err=%v), want %s", head, err, u.Commit)
	}

	segment, branch := u.Segment, u.Branch
	u.To(ledger.EventUnboarded)
	if heads := repo.RemoteHeads(); heads[segment] != "" {
		t.Fatalf("unboarded segment %s still exists remotely", segment)
	}
	if exists, err := localBranchExists(repo, repo.Path(), branch); err != nil || !exists {
		t.Fatalf("linked worktree branch %s missing after unboarding (exists=%v, err=%v)", branch, exists, err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("linked worktree missing after unboarding: %v", err)
	}

	u.To(ledger.EventWithdrawn)
	if got := itemFor(t, h, u.ID); got.Status != ledger.EventWithdrawn {
		t.Fatalf("linked worktree unit status = %s, want withdrawn", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Linked worktree unit", "closed", nil, nil)
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("linked worktree %s still exists after cleanup (err=%v)", wt, err)
	}
	if exists, err := localBranchExists(repo, repo.Path(), branch); err != nil || exists {
		t.Fatalf("linked worktree branch %s still exists after cleanup (exists=%v, err=%v)", branch, exists, err)
	}
	h.Stop()
}

// TestSceneCleanupRejectsDirtyWorktree covers cleanup failing on a linked
// worktree with uncommitted changes instead of discarding them
// (design-testing.md, REQ-workflow-015).
func TestSceneCleanupRejectsDirtyWorktree(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	h.Settle()
	wt := repo.Worktree(repo.Path(), "feature/dirty")
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Dirty worktree unit",
		Parent:          taskID,
		Dir:             wt,
		Until:           ledger.EventApproved,
		DiscardUnlanded: true,
	})
	dirty := filepath.Join(wt, "uncommitted.txt")
	var writeErr error
	repo.Edit(wt, func() {
		writeErr = os.WriteFile(dirty, []byte("keep me\n"), 0o600)
	})
	if writeErr != nil {
		t.Fatalf("writing an uncommitted file in worktree %s: %v", wt, writeErr)
	}
	if err := u.cleanupAfterEnd(); err == nil {
		t.Fatalf("cleanup of worktree %s with uncommitted changes succeeded, want error", wt)
	}
	if _, err := os.Stat(dirty); err != nil {
		t.Fatalf("cleanup removed uncommitted file in %s: %v", wt, err)
	}
	if exists, err := localBranchExists(repo, repo.Path(), u.Branch); err != nil || !exists {
		t.Fatalf("worktree branch %s missing after rejected cleanup (exists=%v, err=%v)", u.Branch, exists, err)
	}
	var removeErr error
	repo.Edit(wt, func() {
		removeErr = os.Remove(dirty)
	})
	if removeErr != nil {
		t.Fatalf("removing the test's uncommitted file: %v", removeErr)
	}
	if err := u.cleanupAfterEnd(); err != nil {
		t.Fatalf("cleanup after removing uncommitted change: %v", err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("linked worktree %s still exists after cleanup (err=%v)", wt, err)
	}
	h.Stop()
}

// TestSceneCleanupUnlandedBranches covers cleanup failing on a branch with
// commits not on the target unless Options.DiscardUnlanded allows deletion
// (design-testing.md, REQ-workflow-015).
func TestSceneCleanupUnlandedBranches(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")

	kept := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Unlanded by default",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	err := kept.cleanupAfterEnd()
	if err == nil {
		t.Fatalf("cleanup of unlanded branch %s succeeded, want an error", kept.Branch)
	}
	if exists, existsErr := localBranchExists(repo, repo.Path(), kept.Branch); existsErr != nil || !exists {
		t.Fatalf("unlanded branch %s missing after rejected cleanup (exists=%v, err=%v)", kept.Branch, exists, existsErr)
	}

	discarded := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Unlanded discarded",
		Parent:          taskID,
		Until:           ledger.EventApproved,
		DiscardUnlanded: true,
	})
	if err := discarded.cleanupAfterEnd(); err != nil {
		t.Fatalf("cleanup with DiscardUnlanded: %v", err)
	}
	if exists, err := localBranchExists(repo, repo.Path(), discarded.Branch); err != nil || exists {
		t.Fatalf("branch %s still exists after declared discard (exists=%v, err=%v)", discarded.Branch, exists, err)
	}
	h.Stop()
}

// TestSceneCleanupLandedBranchUsesCherryCheck covers cleanup deleting a work
// branch whose patches are on the target after landing without
// Options.DiscardUnlanded (design-testing.md, REQ-workflow-015).
func TestSceneCleanupLandedBranchUsesCherryCheck(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Landed cleanup",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	other := repo.Clone("cleanup-other")
	h.Settle()
	repo.Commit(other, map[string]string{"target-advance.txt": "advance\n"})
	repo.Push(other, "main")
	h.Settle()
	u.To(ledger.EventBoarded)
	segment, branch := u.Segment, u.Branch
	if u.Tip == u.Commit {
		t.Fatalf("segment tip %s reused the work commit; want a replayed commit", u.Tip)
	}
	repo.Land(segment)
	h.Settle()
	if err := u.cleanupAfterEnd(); err != nil {
		t.Fatalf("cleanup after landing: %v", err)
	}
	for _, name := range []string{segment, branch} {
		if exists, err := localBranchExists(repo, repo.Path(), name); err != nil || exists {
			t.Fatalf("landed branch %s still exists after cleanup (exists=%v, err=%v)", name, exists, err)
		}
	}
	if heads := repo.RemoteHeads(); heads[segment] != "" {
		t.Fatalf("landed segment %s still exists on the remote", segment)
	}
	h.Stop()
}

// TestSceneReturnedReboardRemovesOldSegment covers restarting a returned unit
// removing its old merge segment branch locally and remotely before re-boarding
// (design-testing.md scenario opening, REQ-workflow-015).
func TestSceneReturnedReboardRemovesOldSegment(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Returned and re-boarded",
		Parent:          taskID,
		Until:           ledger.EventApproved,
		DiscardUnlanded: true,
	})
	other := repo.Clone("reboard-other")
	h.Settle()
	firstBase := repo.Commit(other, map[string]string{"target-advance-1.txt": "one\n"})
	repo.Push(other, "main")
	h.Settle()
	u.To(ledger.EventBoarded)
	oldSegment, oldTip, oldBase := u.Segment, u.Tip, u.Base
	if oldBase != firstBase || oldTip == u.Commit {
		t.Fatalf("old segment base/tip = %s/%s, work commit %s, want replayed onto %s",
			oldBase, oldTip, u.Commit, firstBase)
	}
	u.To(ledger.EventReturned)
	if heads := repo.RemoteHeads(); heads[oldSegment] != oldTip {
		t.Fatalf("returned old segment %s remote head = %q, want kept %s", oldSegment, heads[oldSegment], oldTip)
	}
	if exists, err := localBranchExists(repo, repo.Path(), oldSegment); err != nil || !exists {
		t.Fatalf("returned old segment branch %s missing (exists=%v, err=%v)", oldSegment, exists, err)
	}

	h.Settle()
	secondBase := repo.Commit(other, map[string]string{"target-advance-2.txt": "two\n"})
	repo.Push(other, "main")
	h.Settle()
	u.To(ledger.EventStarted)
	u.To(ledger.EventSubmitted)
	u.To(ledger.EventApproved)
	u.To(ledger.EventBoarded)

	if u.Base != secondBase {
		t.Fatalf("new segment base = %s, want %s", u.Base, secondBase)
	}
	if u.Segment == "" || u.Segment == oldSegment {
		t.Fatalf("new segment = %q, want a distinct branch from old %q", u.Segment, oldSegment)
	}
	if heads := repo.RemoteHeads(); heads[oldSegment] != "" {
		t.Fatalf("old segment branch %s remains on the remote after re-boarding", oldSegment)
	}
	if exists, err := localBranchExists(repo, repo.Path(), oldSegment); err != nil || exists {
		t.Fatalf("old segment branch %s still exists locally after re-boarding (exists=%v, err=%v)", oldSegment, exists, err)
	}
	if heads := repo.RemoteHeads(); heads[u.Segment] != u.Tip {
		t.Fatalf("new segment %s remote head = %q, want %s", u.Segment, heads[u.Segment], u.Tip)
	}
	if exists, err := localBranchExists(repo, repo.Path(), u.Segment); err != nil || !exists {
		t.Fatalf("new segment branch %s missing (exists=%v, err=%v)", u.Segment, exists, err)
	}
	if head, err := branchHeadOf(repo, repo.Path(), u.Segment); err != nil || head != u.Tip {
		t.Fatalf("new segment branch head = %q (err=%v), want %s", head, err, u.Tip)
	}
	if got := itemFor(t, h, u.ID); got.Status != ledger.EventBoarded {
		t.Fatalf("re-boarded unit status = %s, want boarded", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Returned and re-boarded", "open", nil, nil)
	h.Stop()
}

// TestSceneRetiredSegmentNotCleanedFromAnotherUnit covers a returned unit
// re-boarding in the same manual clock second while another unit boards, with
// the first unit's cleanup leaving the second unit's segment branch intact
// (design-testing.md scenario opening, REQ-workflow-015).
func TestSceneRetiredSegmentNotCleanedFromAnotherUnit(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	a := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Re-boarded unit",
		Parent:          taskID,
		Until:           ledger.EventBoarded,
		DiscardUnlanded: true,
	})
	oldSegment := a.Segment
	a.To(ledger.EventReturned)
	a.To(ledger.EventStarted)
	a.To(ledger.EventSubmitted)
	a.To(ledger.EventApproved)
	a.To(ledger.EventBoarded)
	if a.Segment == "" {
		t.Fatalf("re-boarded unit has no segment; old segment was %s", oldSegment)
	}
	b := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Other unit",
		Parent:          taskID,
		Until:           ledger.EventBoarded,
		DiscardUnlanded: true,
	})
	if b.Segment == "" || b.Segment == a.Segment {
		t.Fatalf("segment branches = %q and %q, want two distinct names", a.Segment, b.Segment)
	}
	aSegment, bSegment, bTip := a.Segment, b.Segment, b.Tip
	a.To(ledger.EventLanded)
	if heads := repo.RemoteHeads(); heads[aSegment] != "" {
		t.Fatalf("landed unit's segment %s remains on the remote", aSegment)
	}
	if heads := repo.RemoteHeads(); heads[bSegment] != bTip {
		t.Fatalf("other unit's segment %s remote head = %q, want %s kept after first unit's cleanup", bSegment, heads[bSegment], bTip)
	}
	if exists, err := localBranchExists(repo, repo.Path(), bSegment); err != nil || !exists {
		t.Fatalf("other unit's segment branch %s missing after first unit's cleanup (exists=%v, err=%v)", bSegment, exists, err)
	}
	h.Stop()
}

// TestSceneReturnedSegmentKeptUntilLanding covers a returned unit keeping its
// merge segment until landing and cleaning it up afterwards
// (design-testing.md scenario opening, REQ-workflow-015).
func TestSceneReturnedSegmentKeptUntilLanding(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Returned then landed",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	other := repo.Clone("landing-other")
	h.Settle()
	_ = repo.Commit(other, map[string]string{"target-advance.txt": "advance\n"})
	repo.Push(other, "main")
	h.Settle()
	u.To(ledger.EventBoarded)
	segment, tip, branch := u.Segment, u.Tip, u.Branch
	if tip == u.Commit {
		t.Fatalf("segment tip %s reused the work commit; want a replayed commit", tip)
	}
	u.To(ledger.EventReturned)
	if u.Segment != segment {
		t.Fatalf("returned unit segment = %q, want kept %q", u.Segment, segment)
	}
	if heads := repo.RemoteHeads(); heads[segment] != tip {
		t.Fatalf("returned segment %s remote head = %q, want kept %s", segment, heads[segment], tip)
	}
	if exists, err := localBranchExists(repo, repo.Path(), segment); err != nil || !exists {
		t.Fatalf("returned segment branch %s missing before landing (exists=%v, err=%v)", segment, exists, err)
	}
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Returned then landed", "open", []string{"in-progress"}, nil)

	repo.Land(segment)
	h.Settle()
	if got := repo.RemoteHeads()["main"]; got != tip {
		t.Fatalf("remote main after landing = %q, want segment tip %s", got, tip)
	}
	if err := u.cleanupAfterEnd(); err != nil {
		t.Fatalf("cleanup after landing returned segment: %v", err)
	}
	for _, name := range []string{segment, branch} {
		if heads := repo.RemoteHeads(); heads[name] != "" {
			t.Fatalf("landed branch %s remains on the remote", name)
		}
		if exists, err := localBranchExists(repo, repo.Path(), name); err != nil || exists {
			t.Fatalf("landed branch %s still exists locally (exists=%v, err=%v)", name, exists, err)
		}
	}
	h.Stop()
}

// TestSceneReopenedUnitCleansTrackedSegment covers a merge segment kept by a
// boarded unit withdrawn and then reopened staying tracked and removed by final
// cleanup (design-testing.md scenario opening, REQ-workflow-015).
func TestSceneReopenedUnitCleansTrackedSegment(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	repo := h.Repo("acme/widget")
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:           "Reopened abandoned segment",
		Parent:          taskID,
		Until:           ledger.EventBoarded,
		DiscardUnlanded: true,
	})
	segment, tip, branch := u.Segment, u.Tip, u.Branch
	u.To(ledger.EventWithdrawn)
	if got := itemFor(t, h, u.ID); got.Status != ledger.EventWithdrawn {
		t.Fatalf("withdrawn-from-boarded status = %s, want withdrawn", got.Status)
	}
	if heads := repo.RemoteHeads(); heads[segment] != tip {
		t.Fatalf("withdrawn-from-boarded segment %s remote head = %q, want kept %s", segment, heads[segment], tip)
	}
	u.To(ledger.EventReopened)
	if got := itemFor(t, h, u.ID); got.Status != ledger.EventReopened {
		t.Fatalf("reopened unit status = %s, want reopened", got.Status)
	}
	if u.Segment != "" {
		t.Fatalf("reopened unit kept Segment field %q", u.Segment)
	}
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Reopened abandoned segment", "open", nil, nil)

	u.To(ledger.EventDispatched)
	u.To(ledger.EventStarted)
	u.To(ledger.EventSubmitted)
	u.To(ledger.EventApproved)
	u.To(ledger.EventCompleted)
	if got := itemFor(t, h, u.ID); got.Status != ledger.EventCompleted {
		t.Fatalf("completed unit status = %s, want completed", got.Status)
	}
	assertGitHubIssue(t, h, "acme/widget", u.Issue, "Reopened abandoned segment", "closed", nil, nil)
	if heads := repo.RemoteHeads(); heads[segment] != "" {
		t.Fatalf("abandoned segment %s remains on the remote after final cleanup", segment)
	}
	for _, name := range []string{segment, branch} {
		if exists, err := localBranchExists(repo, repo.Path(), name); err != nil || exists {
			t.Fatalf("abandoned branch %s still exists after final cleanup (exists=%v, err=%v)", name, exists, err)
		}
	}
	h.Stop()
}

// TestSceneNextIssueAvoidsExistingIssues covers item IDs that are not
// contiguous and next issue numbering above the maximum in both the ledger and
// FakeGitHub (design-testing.md scenario opening, REQ-workflow-015).
func TestSceneNextIssueAvoidsExistingIssues(t *testing.T) {
	h, owner, assignee, firstID, _ := newSceneHarness(t)
	h.Register("acme/other")
	otherOwner := h.Session("acme/other", "architect-other")
	Task(t, h, "acme/other", otherOwner, "Other project task")
	h.GitHub().SetIssue("acme/widget", fakegithub.Issue{Number: 12, Title: "Pre-existing issue"})
	secondID, secondIssue := Task(t, h, "acme/widget", owner, "Second task")
	if secondIssue != 13 {
		t.Fatalf("second task issue = %d, want 13 above FakeGitHub issue 12", secondIssue)
	}
	firstNum, firstErr := strconv.Atoi(firstID)
	secondNum, secondErr := strconv.Atoi(secondID)
	if firstErr != nil || secondErr != nil || secondNum <= firstNum+1 {
		t.Fatalf("task item IDs = %q and %q, want non-contiguous IDs in acme/widget", firstID, secondID)
	}
	owner.Do(t, "ledger.create", map[string]any{
		"project": "acme/widget",
		"items": []map[string]any{{
			"kind":  "task",
			"title": "Spaced task",
			"issue": 30,
		}},
	}, nil)
	thirdID, thirdIssue := Task(t, h, "acme/widget", owner, "Third task")
	if thirdIssue != 31 {
		t.Fatalf("third task issue = %d, want 31 above ledger issue 30", thirdIssue)
	}
	if thirdID == "" || secondID == "" {
		t.Fatalf("Task returned empty item IDs: %q, %q", secondID, thirdID)
	}
	h.GitHub().SetIssue("acme/widget", fakegithub.Issue{Number: 40, Title: "Higher fake issue"})
	_, fourthIssue := Task(t, h, "acme/widget", owner, "Fourth task")
	if fourthIssue != 41 {
		t.Fatalf("fourth task issue = %d, want 41 above FakeGitHub issue 40", fourthIssue)
	}
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Next unit issue",
		Parent: secondID,
	})
	if u.Issue != 42 {
		t.Fatalf("next unit issue = %d, want 42", u.Issue)
	}
	h.Stop()
}

// TestSceneSessionNameRenamed covers setup resolving a renamed assignee's
// current registered name so dispatch records that name
// (design-testing.md scenario opening, REQ-session-009).
func TestSceneSessionNameRenamed(t *testing.T) {
	h, owner, assignee, taskID, _ := newSceneHarness(t)
	assignee.Do(t, "session.rename", map[string]any{"to": "engineer-renamed"}, nil)
	u := NewUnit(t, h, "acme/widget", owner, assignee, Options{
		Title:  "Unit with renamed assignee",
		Parent: taskID,
		Until:  ledger.EventDispatched,
	})
	item := itemFor(t, h, u.ID)
	if item.Status != ledger.EventDispatched {
		t.Fatalf("unit status after dispatch = %s, want dispatched", item.Status)
	}
	svc := testkit.Resolve[session.Service](h)
	var renamed session.Session
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		renamed, getErr = svc.ByName(tx, "engineer-renamed")
		return getErr
	})
	if err != nil {
		t.Fatalf("looking up renamed session through session.Service: %v", err)
	}
	if item.Assignee != renamed.ID {
		t.Fatalf("unit assignee = %d, want renamed session ID %d", item.Assignee, renamed.ID)
	}
	h.Stop()
}
