package fakegithub

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestSetRepoDefaultsAndPreservesData checks auto IDs, defaults and preserving stored data on re-set.
func TestSetRepoDefaultsAndPreservesData(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	s := New(t, clk.Now)
	registerInspect(s)

	s.SetRepo("Acme/One", Repo{})
	first := getState(t, s, "acme/one")
	if first.ID == 0 {
		t.Error("auto-assigned repository ID is zero")
	}
	if first.DefaultBranch != "main" {
		t.Errorf("default branch = %q, want main", first.DefaultBranch)
	}
	if first.HeadsSet {
		t.Error("heads flag is set when Repo.Heads is nil")
	}

	s.SetRepo("Acme/Two", Repo{})
	second := getState(t, s, "Acme/Two")
	if second.ID == 0 || second.ID == first.ID {
		t.Errorf("second auto repository ID = %d, first = %d; want distinct nonzero IDs", second.ID, first.ID)
	}

	s.SetIssue("acme/one", Issue{Number: 1, Title: "keep"})
	s.AddComment("acme/one", 1, "hello")
	headsCalled := 0
	s.SetRepo("ACME/ONE", Repo{
		DefaultBranch: "dev",
		Private:       true,
		Heads: func() map[string]string {
			headsCalled++
			return map[string]string{"main": "abc"}
		},
	})

	updated := getState(t, s, "acme/one")
	if updated.ID != first.ID {
		t.Errorf("repository ID changed on re-set: got %d, want %d", updated.ID, first.ID)
	}
	if updated.Name != "ACME/ONE" {
		t.Errorf("full name = %q, want latest casing ACME/ONE", updated.Name)
	}
	if updated.DefaultBranch != "dev" || !updated.Private || !updated.HeadsSet {
		t.Errorf("metadata not updated: %+v", updated)
	}
	if _, ok := updated.Issues["1"]; !ok {
		t.Error("issue lost when SetRepo was called again")
	}
	if len(updated.Comments["1"]) != 1 {
		t.Errorf("comments lost when SetRepo was called again: %+v", updated.Comments)
	}
	if headsCalled != 0 {
		t.Errorf("Heads called %d times before a branch read", headsCalled)
	}
}

// TestSetRepoChangesIDKeepsDataAndNames checks that re-setting a repository with a new ID keeps its data and updates both names and the old-name redirect.
func TestSetRepoChangesIDKeepsDataAndNames(t *testing.T) {
	t.Parallel()

	s := New(t, newTestClock(time.Date(2026, 1, 3, 4, 5, 6, 0, time.UTC)).Now)
	registerInspect(s)

	s.SetRepo("acme/repo", Repo{})
	initial := getState(t, s, "acme/repo")
	if initial.ID == 0 {
		t.Fatal("auto-assigned repository ID is zero")
	}
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "keep"})
	s.Rename("acme/repo", "acme/renamed")

	newID := initial.ID + 100
	s.SetRepo("acme/renamed", Repo{ID: newID})

	byName := getState(t, s, "acme/renamed")
	if byName.ID != newID {
		t.Errorf("repository ID by name = %d, want %d", byName.ID, newID)
	}
	if issue, ok := byName.Issues["1"]; !ok || issue.Title != "keep" {
		t.Errorf("issues after ID change = %+v, want issue 1 preserved", byName.Issues)
	}
	byID := getStateByID(t, s, newID)
	if byID.ID != newID || byID.Name != "acme/renamed" {
		t.Errorf("repository by new ID = %+v, want ID %d name acme/renamed", byID, newID)
	}
	if issue, ok := byID.Issues["1"]; !ok || issue.Title != "keep" {
		t.Errorf("issues read by new ID = %+v, want issue 1 preserved", byID.Issues)
	}

	s.SetIssue("acme/renamed", Issue{Number: 2, Title: "after"})
	if issue, ok := getState(t, s, "acme/renamed").Issues["2"]; !ok || issue.Title != "after" {
		t.Errorf("SetIssue by current name after ID change failed: %+v", issue)
	}

	resp, _ := request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("old name status = %d, want 301", resp.StatusCode)
	}
	wantLocation := s.URL() + "/repositories/" + strconv.FormatInt(newID, 10)
	if loc := resp.Header.Get("Location"); loc != wantLocation {
		t.Errorf("old name Location = %q, want %q", loc, wantLocation)
	}
}

// TestIssueDefaultsAndReplace checks issue defaults, time reuse and replacement semantics.
func TestIssueDefaultsAndReplace(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
	s := New(t, clk.Now)
	registerInspect(s)
	s.SetRepo("acme/repo", Repo{ID: 1})

	t0 := clk.Now()
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "one"})
	issue := getState(t, s, "acme/repo").Issues["1"]
	if issue.State != "open" {
		t.Errorf("default state = %q, want open", issue.State)
	}
	if !issue.CreatedAt.Equal(t0) || !issue.UpdatedAt.Equal(t0) {
		t.Errorf("default times = %v, %v; want %v", issue.CreatedAt, issue.UpdatedAt, t0)
	}
	if !issue.ClosedAt.IsZero() {
		t.Errorf("open issue has ClosedAt %v", issue.ClosedAt)
	}

	t1 := clk.Advance(10 * time.Minute)
	reopened := t0.Add(2 * time.Minute)
	s.SetIssue("acme/repo", Issue{
		Number:     1,
		Title:      "two",
		State:      "closed",
		Labels:     []string{"bug"},
		ReopenedAt: []time.Time{reopened},
	})
	issue = getState(t, s, "acme/repo").Issues["1"]
	if issue.Title != "two" || issue.State != "closed" {
		t.Errorf("replacement issue = %+v", issue)
	}
	if len(issue.Labels) != 1 || issue.Labels[0] != "bug" {
		t.Errorf("labels = %v, want [bug]", issue.Labels)
	}
	if len(issue.ReopenedAt) != 1 || !issue.ReopenedAt[0].Equal(reopened) {
		t.Errorf("reopened times = %v, want [%v]", issue.ReopenedAt, reopened)
	}
	if !issue.CreatedAt.Equal(t0) {
		t.Errorf("CreatedAt = %v, want previous %v", issue.CreatedAt, t0)
	}
	if !issue.ClosedAt.Equal(t1) || !issue.UpdatedAt.Equal(t1) {
		t.Errorf("ClosedAt, UpdatedAt = %v, %v; want %v", issue.ClosedAt, issue.UpdatedAt, t1)
	}

	t2 := clk.Advance(20 * time.Minute)
	s.SetIssue("acme/repo", Issue{
		Number:   1,
		Title:    "three",
		ClosedAt: t0.Add(3 * time.Minute),
	})
	issue = getState(t, s, "acme/repo").Issues["1"]
	if issue.State != "open" {
		t.Errorf("state after omitted state = %q, want open", issue.State)
	}
	if !issue.ClosedAt.IsZero() {
		t.Errorf("open issue kept ClosedAt %v", issue.ClosedAt)
	}
	if len(issue.Labels) != 0 || len(issue.ReopenedAt) != 0 {
		t.Errorf("replacement kept old slices: labels %v, reopened %v", issue.Labels, issue.ReopenedAt)
	}
	if !issue.CreatedAt.Equal(t0) || !issue.UpdatedAt.Equal(t2) {
		t.Errorf("times = %v, %v; want %v, %v", issue.CreatedAt, issue.UpdatedAt, t0, t2)
	}

	explicitClosed := t0.Add(3 * time.Minute)
	t3 := clk.Advance(30 * time.Minute)
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "four", State: "closed", ClosedAt: explicitClosed})
	issue = getState(t, s, "acme/repo").Issues["1"]
	if !issue.ClosedAt.Equal(explicitClosed) {
		t.Errorf("explicit ClosedAt = %v, want %v", issue.ClosedAt, explicitClosed)
	}
	if !issue.CreatedAt.Equal(t0) || !issue.UpdatedAt.Equal(t3) {
		t.Errorf("times = %v, %v; want %v, %v", issue.CreatedAt, issue.UpdatedAt, t0, t3)
	}

	t4 := clk.Advance(40 * time.Minute)
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "five", State: "closed"})
	issue = getState(t, s, "acme/repo").Issues["1"]
	if !issue.ClosedAt.Equal(explicitClosed) {
		t.Errorf("ClosedAt on replace = %v, want previous %v", issue.ClosedAt, explicitClosed)
	}
	if !issue.CreatedAt.Equal(t0) || !issue.UpdatedAt.Equal(t4) {
		t.Errorf("times = %v, %v; want %v, %v", issue.CreatedAt, issue.UpdatedAt, t0, t4)
	}

	created := t0.Add(-time.Hour)
	updated := t0.Add(-time.Minute)
	closed := created.Add(time.Minute)
	s.SetIssue("acme/repo", Issue{
		Number:    2,
		Title:     "explicit",
		State:     "closed",
		CreatedAt: created,
		UpdatedAt: updated,
		ClosedAt:  closed,
		Deleted:   true,
	})
	explicit := getState(t, s, "acme/repo").Issues["2"]
	if !explicit.CreatedAt.Equal(created) || !explicit.UpdatedAt.Equal(updated) || !explicit.ClosedAt.Equal(closed) {
		t.Errorf("explicit times changed: %+v", explicit)
	}
	if !explicit.Deleted {
		t.Error("Deleted was not stored")
	}
}

// TestIssuesListsStoredIssuesForProject checks that Issues returns copies of
// every stored issue ordered by number, including deleted and transferred ones,
// without pull requests or issues from other projects.
func TestIssuesListsStoredIssuesForProject(t *testing.T) {
	t.Parallel()

	s := New(t, newTestClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)).Now)
	registerInspect(s)
	s.SetRepo("acme/one", Repo{})
	s.SetRepo("acme/two", Repo{})

	s.SetIssue("acme/one", Issue{Number: 7, Title: "seven", Labels: []string{"bug"}})
	s.SetIssue("acme/one", Issue{Number: 2, Title: "two", Deleted: true})
	s.SetIssue("acme/one", Issue{Number: 5, Title: "five", TransferredTo: "acme/two#9"})
	s.SetPullRequest("acme/one", PullRequest{Number: 3, Title: "pull"})
	s.SetIssue("acme/two", Issue{Number: 1, Title: "other"})

	issues := s.Issues("acme/one")
	if len(issues) != 3 {
		t.Fatalf("Issues returned %d issues, want 3: %+v", len(issues), issues)
	}
	wantNumbers := []int{2, 5, 7}
	for i, want := range wantNumbers {
		if issues[i].Number != want {
			t.Errorf("issue %d number = %d, want %d", i, issues[i].Number, want)
		}
	}
	if issues[2].Title != "seven" || len(issues[2].Labels) != 1 || issues[2].Labels[0] != "bug" {
		t.Errorf("issue 7 = %+v, want title seven with label bug", issues[2])
	}
	if !issues[0].Deleted || issues[1].TransferredTo != "acme/two#9" {
		t.Errorf("stored flags changed: %+v, %+v", issues[0], issues[1])
	}

	issues[2].Labels[0] = "changed"
	issues[2].Title = "changed"
	again := s.Issues("acme/one")
	if again[2].Title != "seven" || again[2].Labels[0] != "bug" {
		t.Errorf("mutating the returned list changed stored issue: %+v", again[2])
	}
	if got := s.Issues("acme/missing"); got != nil {
		t.Errorf("Issues for unknown project = %+v, want nil", got)
	}
}

// TestIssueTransferredToStored checks that TransferredTo is stored on the issue.
func TestIssueTransferredToStored(t *testing.T) {
	t.Parallel()

	s := New(t, newTestClock(time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)).Now)
	registerInspect(s)
	s.SetRepo("acme/repo", Repo{ID: 1})

	input := Issue{Number: 3, Title: "moved", TransferredTo: "other/repo#9"}
	s.SetIssue("acme/repo", input)
	if got := getState(t, s, "acme/repo").Issues["3"].TransferredTo; got != "other/repo#9" {
		t.Errorf("stored TransferredTo = %q, want other/repo#9", got)
	}
}

// TestPullRequestDefaultsAndReplace checks pull request defaults, time reuse and replacement semantics.
func TestPullRequestDefaultsAndReplace(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	s := New(t, clk.Now)
	registerInspect(s)
	s.SetRepo("acme/repo", Repo{ID: 1})

	t0 := clk.Now()
	s.SetPullRequest("acme/repo", PullRequest{
		Number:  1,
		Title:   "pr one",
		Head:    "feature",
		HeadSHA: "abc123",
	})
	pr := getState(t, s, "acme/repo").Pulls["1"]
	if pr.State != "open" {
		t.Errorf("default state = %q, want open", pr.State)
	}
	if !pr.CreatedAt.Equal(t0) || !pr.UpdatedAt.Equal(t0) {
		t.Errorf("default times = %v, %v; want %v", pr.CreatedAt, pr.UpdatedAt, t0)
	}

	t1 := clk.Advance(15 * time.Minute)
	s.SetPullRequest("acme/repo", PullRequest{Number: 1, Title: "pr two", State: "closed"})
	pr = getState(t, s, "acme/repo").Pulls["1"]
	if pr.Title != "pr two" || pr.State != "closed" {
		t.Errorf("replacement PR = %+v", pr)
	}
	if pr.Head != "" || pr.HeadSHA != "" {
		t.Errorf("replacement kept head fields: %+v", pr)
	}
	if !pr.CreatedAt.Equal(t0) || !pr.UpdatedAt.Equal(t1) {
		t.Errorf("replacement times = %v, %v; want %v, %v", pr.CreatedAt, pr.UpdatedAt, t0, t1)
	}

	created := t0.Add(-time.Hour)
	updated := t0.Add(-time.Minute)
	s.SetPullRequest("acme/repo", PullRequest{Number: 2, Title: "explicit", CreatedAt: created, UpdatedAt: updated})
	explicit := getState(t, s, "acme/repo").Pulls["2"]
	if !explicit.CreatedAt.Equal(created) || !explicit.UpdatedAt.Equal(updated) {
		t.Errorf("explicit PR times changed: %+v", explicit)
	}
}

// TestWorkflowRunDefaultsAndReplace checks workflow run defaults, time reuse and replacement semantics.
func TestWorkflowRunDefaultsAndReplace(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC))
	s := New(t, clk.Now)
	registerInspect(s)
	s.SetRepo("acme/repo", Repo{ID: 1})

	t0 := clk.Now()
	started := t0.Add(time.Second)
	completed := t0.Add(2 * time.Minute)
	s.SetRun("acme/repo", WorkflowRun{
		ID:         7,
		Name:       "CI",
		HeadSHA:    "sha7",
		Status:     "completed",
		Conclusion: "success",
		URL:        "https://github.com/acme/repo/actions/runs/7",
		Jobs: []Job{{
			Name:        "test",
			Status:      "completed",
			Conclusion:  "success",
			StartedAt:   started,
			CompletedAt: completed,
		}},
	})
	run := getState(t, s, "acme/repo").Runs["7"]
	if run.Event != "push" {
		t.Errorf("default event = %q, want push", run.Event)
	}
	if run.Attempt != 1 {
		t.Errorf("default attempt = %d, want 1", run.Attempt)
	}
	if !run.CreatedAt.Equal(t0) || !run.UpdatedAt.Equal(t0) {
		t.Errorf("default times = %v, %v; want %v", run.CreatedAt, run.UpdatedAt, t0)
	}
	if !run.StartedAt.IsZero() {
		t.Errorf("unspecified StartedAt = %v, want zero", run.StartedAt)
	}
	if run.Name != "CI" || run.Branch != "" || run.HeadSHA != "sha7" {
		t.Errorf("stored run fields = %+v", run)
	}
	if len(run.Jobs) != 1 || run.Jobs[0].Name != "test" || !run.Jobs[0].StartedAt.Equal(started) {
		t.Errorf("jobs = %+v", run.Jobs)
	}

	t1 := clk.Advance(25 * time.Minute)
	s.SetRun("acme/repo", WorkflowRun{
		ID:      7,
		Name:    "CI two",
		Branch:  "main",
		Event:   "pull_request",
		Status:  "queued",
		Attempt: 2,
	})
	run = getState(t, s, "acme/repo").Runs["7"]
	if run.Name != "CI two" || run.Branch != "main" || run.Event != "pull_request" || run.Attempt != 2 {
		t.Errorf("replacement run = %+v", run)
	}
	if run.Status != "queued" || run.Conclusion != "" || run.HeadSHA != "" || len(run.Jobs) != 0 {
		t.Errorf("replacement kept old fields: %+v", run)
	}
	if !run.CreatedAt.Equal(t0) || !run.UpdatedAt.Equal(t1) {
		t.Errorf("replacement times = %v, %v; want %v, %v", run.CreatedAt, run.UpdatedAt, t0, t1)
	}

	created := t0.Add(-time.Hour)
	updated := t0.Add(-time.Minute)
	runStarted := t0.Add(-30 * time.Minute)
	s.SetRun("acme/repo", WorkflowRun{
		ID:        8,
		Name:      "explicit",
		Event:     "workflow_dispatch",
		Attempt:   3,
		CreatedAt: created,
		StartedAt: runStarted,
		UpdatedAt: updated,
	})
	explicit := getState(t, s, "acme/repo").Runs["8"]
	if explicit.Event != "workflow_dispatch" || explicit.Attempt != 3 {
		t.Errorf("explicit run fields changed: %+v", explicit)
	}
	if !explicit.CreatedAt.Equal(created) || !explicit.StartedAt.Equal(runStarted) || !explicit.UpdatedAt.Equal(updated) {
		t.Errorf("explicit run times changed: %+v", explicit)
	}
}

// TestAddComment checks comment numbering, fixed author, timestamps and issue grouping.
func TestAddComment(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC))
	s := New(t, clk.Now)
	registerInspect(s)
	s.SetRepo("acme/repo", Repo{ID: 1})

	t0 := clk.Now()
	s.AddComment("acme/repo", 1, "first")
	t1 := clk.Advance(5 * time.Minute)
	s.AddComment("acme/repo", 1, "second")
	s.AddComment("acme/repo", 2, "third")

	comments := getState(t, s, "acme/repo").Comments
	first := comments["1"]
	if len(first) != 2 {
		t.Fatalf("comments on issue 1 = %d, want 2", len(first))
	}
	if first[0].ID != 1 || first[1].ID != 2 {
		t.Errorf("comment IDs = %d, %d; want 1, 2", first[0].ID, first[1].ID)
	}
	if first[0].Issue != 1 || first[1].Issue != 1 {
		t.Errorf("comment issue numbers = %d, %d; want 1, 1", first[0].Issue, first[1].Issue)
	}
	if first[0].Author != "commenter" || first[1].Author != "commenter" {
		t.Errorf("comment authors = %q, %q; want commenter", first[0].Author, first[1].Author)
	}
	if first[0].Body != "first" || first[1].Body != "second" {
		t.Errorf("comment bodies = %q, %q", first[0].Body, first[1].Body)
	}
	if !first[0].CreatedAt.Equal(t0) || !first[1].CreatedAt.Equal(t1) {
		t.Errorf("comment times = %v, %v; want %v, %v", first[0].CreatedAt, first[1].CreatedAt, t0, t1)
	}
	if !first[0].UpdatedAt.Equal(t0) || !first[1].UpdatedAt.Equal(t1) {
		t.Errorf("comment updated times = %v, %v; want %v, %v", first[0].UpdatedAt, first[1].UpdatedAt, t0, t1)
	}
	third := comments["2"]
	if len(third) != 1 || third[0].ID != 3 || third[0].Body != "third" {
		t.Errorf("comments on issue 2 = %+v", third)
	}
}

// TestAddCommentAdvancesOwnerUpdatedAt checks that comments advance the owner's updated time so it appears in since reads.
func TestAddCommentAdvancesOwnerUpdatedAt(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	registerInspect(s)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue", CreatedAt: base, UpdatedAt: base})
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    2,
		Title:     "pr",
		Head:      "topic",
		HeadSHA:   "sha",
		CreatedAt: base,
		UpdatedAt: base,
	})

	issueCommentAt := clk.Advance(5 * time.Minute)
	s.AddComment("acme/repo", 1, "issue comment")
	snap := getState(t, s, "acme/repo")
	if !snap.Issues["1"].UpdatedAt.Equal(issueCommentAt) {
		t.Errorf("issue updated_at after comment = %v, want %v", snap.Issues["1"].UpdatedAt, issueCommentAt)
	}
	if !snap.Pulls["2"].UpdatedAt.Equal(base) {
		t.Errorf("untouched PR updated_at = %v, want %v", snap.Pulls["2"].UpdatedAt, base)
	}

	queryAt := func(t *testing.T, at time.Time) []int {
		t.Helper()
		q := url.Values{
			"state":     {"all"},
			"sort":      {"updated"},
			"direction": {"asc"},
			"since":     {at.Format(time.RFC3339)},
		}
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?"+q.Encode(), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("issues since %v: status = %d, want 200 (body %s)", at, resp.StatusCode, body)
		}
		return issuesNumbers(t, "issues since", decodeIssuesArray(t, "issues since", body))
	}
	if got := queryAt(t, issueCommentAt); len(got) != 1 || got[0] != 1 {
		t.Errorf("issues since issue comment = %v, want [1]", got)
	}
	q := url.Values{"state": {"all"}, "sort": {"updated"}, "direction": {"asc"}, "since": {issueCommentAt.Format(time.RFC3339)}}
	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?"+q.Encode(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issues since issue comment: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	issueItems := decodeIssuesArray(t, "issues since issue comment", body)
	if got := issuesTime(t, "issue item updated_at", issueItems[0]["updated_at"]); !got.Equal(issueCommentAt) {
		t.Errorf("issue item updated_at = %v, want %v", got, issueCommentAt)
	}

	prCommentAt := clk.Advance(5 * time.Minute)
	s.AddComment("acme/repo", 2, "pr comment")
	snap = getState(t, s, "acme/repo")
	if !snap.Pulls["2"].UpdatedAt.Equal(prCommentAt) {
		t.Errorf("PR updated_at after comment = %v, want %v", snap.Pulls["2"].UpdatedAt, prCommentAt)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?state=all&sort=updated&direction=asc&since="+url.QueryEscape(prCommentAt.Format(time.RFC3339)), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issues since PR comment: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodeIssuesArray(t, "issues since PR comment", body)
	if got := issuesNumbers(t, "issues since PR comment", items); len(got) != 1 || got[0] != 2 {
		t.Fatalf("issues since PR comment numbers = %v, want [2]", got)
	}
	assertIssuesFields(t, "incremental PR item", items[0], issueFieldsWanted("pull_request")...)
	if got := issuesTime(t, "incremental PR updated_at", items[0]["updated_at"]); !got.Equal(prCommentAt) {
		t.Errorf("incremental PR updated_at = %v, want %v", got, prCommentAt)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls?state=all&sort=updated&direction=asc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pulls after comment: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	pullItems := decodePullsArray(t, "pulls after comment", body)
	if len(pullItems) != 1 || pullsInt(t, "pulls after comment number", pullItems[0]["number"]) != 2 {
		t.Fatalf("pulls after comment = %v, want only PR 2", pullItems)
	}
	if got := pullsTime(t, "PR item updated_at", pullItems[0]["updated_at"]); !got.Equal(prCommentAt) {
		t.Errorf("PR item updated_at = %v, want %v", got, prCommentAt)
	}
	if got := queryAt(t, prCommentAt.Add(time.Second)); len(got) != 0 {
		t.Errorf("issues since after all comments = %v, want []", got)
	}
}

// TestIssueAndPullRequestNumberConflicts checks that assigning a number in use by the other kind fails the test immediately.
func TestIssueAndPullRequestNumberConflicts(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		setup      func(s *Server)
		conflict   func(s *Server)
		checkState func(t *testing.T, snap stateSnapshot)
		wants      []string
	}{
		{
			name: "pull request over issue",
			setup: func(s *Server) {
				s.SetIssue("acme/repo", Issue{Number: 7, Title: "issue"})
			},
			conflict: func(s *Server) {
				s.SetPullRequest("acme/repo", PullRequest{Number: 7, Title: "pr", Head: "topic", HeadSHA: "sha"})
			},
			checkState: func(t *testing.T, snap stateSnapshot) {
				t.Helper()
				if _, exists := snap.Issues["7"]; !exists {
					t.Errorf("issue 7 missing after rejected PR set: %+v", snap.Issues)
				}
				if _, exists := snap.Pulls["7"]; exists {
					t.Errorf("rejected PR 7 was stored: %+v", snap.Pulls)
				}
			},
			wants: []string{"SetPullRequest", "pull request 7", "issue", "acme/repo"},
		},
		{
			name: "issue over pull request",
			setup: func(s *Server) {
				s.SetPullRequest("acme/repo", PullRequest{Number: 5, Title: "pr", Head: "topic", HeadSHA: "sha"})
			},
			conflict: func(s *Server) {
				s.SetIssue("acme/repo", Issue{Number: 5, Title: "issue"})
			},
			checkState: func(t *testing.T, snap stateSnapshot) {
				t.Helper()
				if _, exists := snap.Pulls["5"]; !exists {
					t.Errorf("PR 5 missing after rejected issue set: %+v", snap.Pulls)
				}
				if _, exists := snap.Issues["5"]; exists {
					t.Errorf("rejected issue 5 was stored: %+v", snap.Issues)
				}
			},
			wants: []string{"SetIssue", "issue 5", "pull request", "acme/repo"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			s := New(tb, nil)
			registerInspect(s)
			s.SetRepo("acme/repo", Repo{ID: 1})
			tc.setup(s)
			if callAndWait(func() { tc.conflict(s) }) {
				t.Fatalf("%s returned normally, want immediate failure", tc.name)
			}
			if !tb.hasFailed() {
				t.Fatalf("%s did not fail the test", tc.name)
			}
			joined := strings.Join(tb.messagesCopy(), "\n")
			for _, want := range tc.wants {
				if !strings.Contains(joined, want) {
					t.Errorf("%s failure message %q does not mention %q", tc.name, joined, want)
				}
			}
			tc.checkState(t, getState(t, s, "acme/repo"))
			tb.runCleanups()
		})
	}
}

// TestStoredSlicesAreCopied checks that mutating caller slices after setting data does not affect stored values.
func TestStoredSlicesAreCopied(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	s := New(t, newTestClock(t0).Now)
	registerInspect(s)
	s.SetRepo("acme/repo", Repo{ID: 1})

	labels := []string{"original"}
	reopened := []time.Time{t0}
	jobs := []Job{{Name: "job one", Status: "queued"}}
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue", Labels: labels, ReopenedAt: reopened})
	s.SetRun("acme/repo", WorkflowRun{ID: 9, Name: "run", Jobs: jobs})

	labels[0] = "changed"
	reopened[0] = t0.Add(time.Hour)
	jobs[0].Name = "changed"
	jobs[0].StartedAt = t0.Add(time.Hour)

	snap := getState(t, s, "acme/repo")
	issue := snap.Issues["1"]
	if len(issue.Labels) != 1 || issue.Labels[0] != "original" {
		t.Errorf("stored labels changed: %v", issue.Labels)
	}
	if len(issue.ReopenedAt) != 1 || !issue.ReopenedAt[0].Equal(t0) {
		t.Errorf("stored reopened times changed: %v", issue.ReopenedAt)
	}
	run := snap.Runs["9"]
	if len(run.Jobs) != 1 || run.Jobs[0].Name != "job one" || !run.Jobs[0].StartedAt.IsZero() {
		t.Errorf("stored jobs changed: %+v", run.Jobs)
	}
}

// TestSetMethodsRequireSetRepo checks that setting data or renaming an unknown project fails the test and names it.
func TestSetMethodsRequireSetRepo(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		call func(s *Server)
	}{
		{"SetIssue", func(s *Server) { s.SetIssue("owner/missing", Issue{Number: 1}) }},
		{"AddComment", func(s *Server) { s.AddComment("owner/missing", 1, "body") }},
		{"SetPullRequest", func(s *Server) { s.SetPullRequest("owner/missing", PullRequest{Number: 1}) }},
		{"SetRun", func(s *Server) { s.SetRun("owner/missing", WorkflowRun{ID: 1}) }},
		{"Rename", func(s *Server) { s.Rename("owner/missing", "owner/new") }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			s := New(tb, nil)
			if callAndWait(func() { tc.call(s) }) {
				t.Errorf("%s on a project without SetRepo returned normally, want immediate failure", tc.name)
			}
			if !tb.hasFailed() {
				t.Fatalf("%s on a project without SetRepo did not fail the test", tc.name)
			}
			joined := strings.Join(tb.messagesCopy(), "\n")
			if !strings.Contains(joined, "owner/missing") {
				t.Errorf("%s failure message %q does not name project owner/missing", tc.name, joined)
			}
			tb.runCleanups()
		})
	}
}

// TestSetRepoAutoIDAvoidsUsedIDs checks that auto-assigned repository IDs skip IDs already in use.
func TestSetRepoAutoIDAvoidsUsedIDs(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	registerInspect(s)
	s.SetRepo("acme/one", Repo{ID: 1})
	s.SetRepo("acme/two", Repo{})

	one := getState(t, s, "acme/one")
	two := getState(t, s, "acme/two")
	if one.ID != 1 || one.Name != "acme/one" {
		t.Errorf("explicit-ID repository = %+v, want ID 1 and name acme/one", one)
	}
	if two.ID == 0 || two.ID == one.ID {
		t.Errorf("auto repository ID = %d, want a nonzero ID different from %d", two.ID, one.ID)
	}
	if two.Name != "acme/two" {
		t.Errorf("auto repository name = %q, want acme/two", two.Name)
	}
}

// TestSetRepoIDConflictFailsTest checks that assigning an already used repository ID fails the test and names the occupying project.
func TestSetRepoIDConflictFailsTest(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("acme/taken", Repo{ID: 7})
	if callAndWait(func() { s.SetRepo("acme/other", Repo{ID: 7}) }) {
		t.Fatal("SetRepo with a taken ID returned normally, want immediate failure")
	}
	if !tb.hasFailed() {
		t.Fatal("SetRepo with a taken ID did not fail the test")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	if !strings.Contains(joined, "acme/taken") {
		t.Errorf("failure message %q does not name occupying project acme/taken", joined)
	}
	tb.runCleanups()
}

// TestSetMethodsOnlyAcceptCurrentName checks that data setters and Rename reject names left behind by a rename.
func TestSetMethodsOnlyAcceptCurrentName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		call func(s *Server)
	}{
		{"SetIssue", func(s *Server) { s.SetIssue("acme/old", Issue{Number: 1}) }},
		{"AddComment", func(s *Server) { s.AddComment("acme/old", 1, "body") }},
		{"SetPullRequest", func(s *Server) { s.SetPullRequest("acme/old", PullRequest{Number: 1}) }},
		{"SetRun", func(s *Server) { s.SetRun("acme/old", WorkflowRun{ID: 1}) }},
		{"Rename", func(s *Server) { s.Rename("acme/old", "acme/other") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			s := New(tb, nil)
			s.SetRepo("acme/old", Repo{ID: 1})
			s.Rename("acme/old", "acme/new")
			if callAndWait(func() { tc.call(s) }) {
				t.Fatalf("%s with an old name returned normally, want immediate failure", tc.name)
			}
			if !tb.hasFailed() {
				t.Fatalf("%s with an old name did not fail the test", tc.name)
			}
			joined := strings.Join(tb.messagesCopy(), "\n")
			if !strings.Contains(joined, "acme/old") {
				t.Errorf("%s failure message %q does not name old project acme/old", tc.name, joined)
			}
			tb.runCleanups()
		})
	}
}
