package fakegithub

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestControlIssueLifecycle checks create, change, comment, close, reopen,
// numbering, copies and ordering through the evaluation control methods.
func TestControlIssueLifecycle(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 7, DefaultBranch: "develop", Private: true})
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "seed"})
	s.SetPullRequest("acme/repo", PullRequest{Number: 3, Title: "open pr"})

	createdAt := clk.Now()
	created := s.CreateIssue("acme/repo", IssueDetail{
		Issue:     Issue{Number: 99, Title: "first", Labels: []string{"in-progress"}},
		Body:      "body",
		Type:      "Task",
		Assignees: []string{"engineer-1"},
		Parent:    1,
		Comments: []IssueComment{
			{ID: 10, Author: "architect-1", Body: "seeded", CreatedAt: createdAt},
			{Author: "engineer-1", Body: "reply"},
		},
	})
	if created.Number != 4 {
		t.Errorf("created number = %d, want 4 (max issue/PR + 1)", created.Number)
	}
	if created.ID == 0 || created.ID == 10 {
		t.Errorf("created ID = %d, want a fresh nonzero ID", created.ID)
	}
	if created.State != "open" || created.Title != "first" || created.Body != "body" || created.Type != "Task" {
		t.Errorf("created issue = %+v", created)
	}
	if !slices.Equal(created.Labels, []string{"in-progress"}) || !slices.Equal(created.Assignees, []string{"engineer-1"}) || created.Parent != 1 {
		t.Errorf("created fields = labels %v assignees %v parent %d", created.Labels, created.Assignees, created.Parent)
	}
	if !created.CreatedAt.Equal(createdAt) || !created.UpdatedAt.Equal(createdAt) {
		t.Errorf("created times = %v/%v, want %v", created.CreatedAt, created.UpdatedAt, createdAt)
	}
	if len(created.Comments) != 2 || created.Comments[0].ID != 10 || created.Comments[1].ID == 0 || created.Comments[1].Author != "engineer-1" {
		t.Errorf("created comments = %+v", created.Comments)
	}

	details := s.IssueDetails("ACME/REPO")
	if len(details) != 2 || details[0].Number != 1 || details[1].Number != 4 {
		t.Fatalf("issues = %+v, want numbers [1 4]", details)
	}
	if details[1].ID != created.ID || details[1].Body != "body" || details[1].Type != "Task" {
		t.Errorf("second issue detail = %+v", details[1])
	}

	details[1].Labels[0] = "changed"
	details[1].Assignees[0] = "changed"
	details[1].Comments[0].Body = "changed"
	again := s.IssueDetails("acme/repo")
	if again[1].Labels[0] != "in-progress" || again[1].Assignees[0] != "engineer-1" || again[1].Comments[0].Body != "seeded" {
		t.Errorf("IssueDetails returned aliased slices: %+v", again[1])
	}

	s.AddComment("acme/repo", 4, "from AddComment")
	if err := s.Comment("acme/repo", 4, "engineer-1-k7f2", "from Comment"); err != nil {
		t.Fatalf("Comment: %v", err)
	}
	if err := s.Comment("acme/repo", 99, "engineer-1-k7f2", "missing"); err == nil {
		t.Error("Comment on missing issue returned nil error")
	}
	if err := s.ChangeIssue("acme/repo", 99, func(*IssueDetail) {}); err == nil {
		t.Error("ChangeIssue on missing issue returned nil error")
	}
	if err := s.ChangeIssue("acme/missing", 1, func(*IssueDetail) {}); err == nil {
		t.Error("ChangeIssue on missing project returned nil error")
	}
	if err := s.Comment("acme/missing", 1, "a", "b"); err == nil {
		t.Error("Comment on missing project returned nil error")
	}
	afterComment := s.IssueDetails("acme/repo")[1]
	if len(afterComment.Comments) != 4 || afterComment.Comments[2].Author != "commenter" || afterComment.Comments[3].Author != "engineer-1-k7f2" {
		t.Errorf("comments after additions = %+v", afterComment.Comments)
	}
	if !afterComment.UpdatedAt.Equal(createdAt) {
		t.Errorf("Comment changed issue UpdatedAt to %v, want %v", afterComment.UpdatedAt, createdAt)
	}

	closedAt := clk.Advance(time.Hour)
	if err := s.ChangeIssue("acme/repo", 4, func(d *IssueDetail) {
		d.Title = "renamed"
		d.Body = "new body"
		d.Type = "Bug"
		d.State = "closed"
		d.StateReason = "not_planned"
		d.Labels = []string{"bug", "withdrawn"}
		d.Assignees = []string{"reviewer-1"}
		d.Parent = 0
	}); err != nil {
		t.Fatalf("ChangeIssue close: %v", err)
	}
	closed := s.IssueDetails("acme/repo")[1]
	if closed.Title != "renamed" || closed.Body != "new body" || closed.Type != "Bug" || closed.State != "closed" {
		t.Errorf("closed fields = %+v", closed)
	}
	if closed.StateReason != "not_planned" || !closed.ClosedAt.Equal(closedAt) || !closed.UpdatedAt.Equal(closedAt) {
		t.Errorf("closed reason/times = %q %v %v, want not_planned/%v", closed.StateReason, closed.ClosedAt, closed.UpdatedAt, closedAt)
	}
	if !slices.Equal(closed.Labels, []string{"bug", "withdrawn"}) || !slices.Equal(closed.Assignees, []string{"reviewer-1"}) || closed.Parent != 0 {
		t.Errorf("closed labels/assignees/parent = %v/%v/%d", closed.Labels, closed.Assignees, closed.Parent)
	}
	if len(closed.ReopenedAt) != 0 {
		t.Errorf("closed ReopenedAt = %v, want empty", closed.ReopenedAt)
	}
	if len(closed.Comments) != 4 || closed.Comments[0].Body != "seeded" {
		t.Errorf("close changed comments: %+v", closed.Comments)
	}

	reopenAt := clk.Advance(time.Minute)
	if err := s.ChangeIssue("acme/repo", 4, func(d *IssueDetail) {
		d.State = "open"
	}); err != nil {
		t.Fatalf("ChangeIssue reopen: %v", err)
	}
	reopened := s.IssueDetails("acme/repo")[1]
	if reopened.State != "open" || reopened.StateReason != "" || !reopened.ClosedAt.IsZero() {
		t.Errorf("reopened state/reason/closedAt = %q/%q/%v", reopened.State, reopened.StateReason, reopened.ClosedAt)
	}
	if len(reopened.ReopenedAt) != 1 || !reopened.ReopenedAt[0].Equal(reopenAt) {
		t.Errorf("ReopenedAt = %v, want [%v]", reopened.ReopenedAt, reopenAt)
	}
	if !reopened.UpdatedAt.Equal(reopenAt) {
		t.Errorf("reopened UpdatedAt = %v, want %v", reopened.UpdatedAt, reopenAt)
	}

	secondClose := clk.Advance(time.Minute)
	if err := s.ChangeIssue("acme/repo", 4, func(d *IssueDetail) {
		d.State = "closed"
		d.StateReason = "duplicate"
	}); err != nil {
		t.Fatalf("ChangeIssue second close: %v", err)
	}
	closedAgain := s.IssueDetails("acme/repo")[1]
	if closedAgain.StateReason != "duplicate" || !closedAgain.ClosedAt.Equal(secondClose) || len(closedAgain.ReopenedAt) != 1 {
		t.Errorf("second close = reason %q closedAt %v reopenedAt %v", closedAgain.StateReason, closedAgain.ClosedAt, closedAgain.ReopenedAt)
	}

	pulls := s.PullRequests("acme/repo")
	if len(pulls) != 1 || pulls[0].Number != 3 {
		t.Errorf("PullRequests = %+v, want only #3", pulls)
	}
	if nilPulls := s.PullRequests("acme/missing"); nilPulls != nil {
		t.Errorf("PullRequests for missing repo = %v, want nil", nilPulls)
	}
	if len(s.IssueDetails("acme/repo")) != 2 || s.IssueDetails("acme/missing") != nil {
		t.Errorf("IssueDetails missing repo should be nil")
	}
	meta, ok := s.RepoDetails("acme/repo")
	if !ok || meta.ID != 7 || meta.DefaultBranch != "develop" || !meta.Private {
		t.Errorf("RepoDetails = %+v ok=%v", meta, ok)
	}
	if _, ok := s.RepoDetails("acme/missing"); ok {
		t.Error("RepoDetails found missing repo")
	}
	if reqs := s.Requests(); len(reqs) != 0 {
		t.Errorf("control methods recorded requests: %+v", reqs)
	}
}

// TestControlOrderingAndOmissions checks issue ordering, hidden issues and
// fresh copies of pull request reads.
func TestControlOrderingAndOmissions(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetIssue("acme/repo", Issue{Number: 5, Title: "five"})
	s.SetIssue("acme/repo", Issue{Number: 2, Title: "two"})
	s.SetIssue("acme/repo", Issue{Number: 3, Title: "deleted", Deleted: true})
	s.SetIssue("acme/repo", Issue{Number: 4, Title: "moved", TransferredTo: "other/repo#9"})
	s.SetPullRequest("acme/repo", PullRequest{Number: 6, Title: "six", CreatedAt: clk.Now(), UpdatedAt: clk.Now()})

	created := s.CreateIssue("acme/repo", IssueDetail{Issue: Issue{Title: "new"}})
	if created.Number != 7 {
		t.Errorf("created number = %d, want 7 after deleted/transferred/PR numbers", created.Number)
	}
	details := s.IssueDetails("acme/repo")
	if len(details) != 3 || details[0].Number != 2 || details[1].Number != 5 || details[2].Number != 7 {
		t.Errorf("IssueDetails numbers = %+v, want [2 5 7]", detailNumbers(details))
	}
	if len(s.PullRequests("acme/repo")) != 1 {
		t.Error("PullRequests lost pull request")
	}
}

// TestControlEventsTimesAndReadBack checks control-path close/reopen events,
// UTC second normalization and HTTP readback of control writes.
func TestControlEventsTimesAndReadBack(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 6, 10, 0, 0, 123456789, time.UTC)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	trunc := func(at time.Time) time.Time { return at.UTC().Truncate(time.Second) }

	created := s.CreateIssue("acme/repo", IssueDetail{Issue: Issue{Title: "first"}})
	if !created.CreatedAt.Equal(trunc(base)) || !created.UpdatedAt.Equal(trunc(base)) || created.CreatedAt.Nanosecond() != 0 {
		t.Fatalf("created times = %v/%v, want %v", created.CreatedAt, created.UpdatedAt, trunc(base))
	}
	if err := s.Comment("acme/repo", created.Number, "engineer-1", "note"); err != nil {
		t.Fatalf("Comment: %v", err)
	}
	afterComment := s.IssueDetails("acme/repo")[0]
	if len(afterComment.Comments) != 1 || !afterComment.Comments[0].CreatedAt.Equal(trunc(base)) {
		t.Fatalf("comment times = %+v, want %v", afterComment.Comments, trunc(base))
	}

	t1 := clk.Advance(time.Minute)
	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) {
		d.State = "closed"
		d.Labels = []string{"bug"}
	}); err != nil {
		t.Fatalf("close: %v", err)
	}
	closed := s.IssueDetails("acme/repo")[0]
	if closed.StateReason != "completed" || !closed.ClosedAt.Equal(trunc(t1)) || !closed.UpdatedAt.Equal(trunc(t1)) {
		t.Fatalf("closed = reason %q closedAt %v updatedAt %v, want completed/%v", closed.StateReason, closed.ClosedAt, closed.UpdatedAt, trunc(t1))
	}
	t2 := clk.Advance(time.Minute)
	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) {
		d.State = "open"
	}); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	reopened := s.IssueDetails("acme/repo")[0]
	if len(reopened.ReopenedAt) != 1 || !reopened.ReopenedAt[0].Equal(trunc(t2)) {
		t.Fatalf("ReopenedAt = %v, want [%v]", reopened.ReopenedAt, trunc(t2))
	}

	t3 := clk.Advance(time.Minute)
	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) { d.State = "closed" }); err != nil {
		t.Fatalf("second close: %v", err)
	}
	t4 := clk.Advance(time.Minute)
	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) { d.State = "open" }); err != nil {
		t.Fatalf("second reopen: %v", err)
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/1/events", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET events status = %d body %s", resp.StatusCode, body)
	}
	events := decodeIssuesArray(t, "events", body)
	wantEvents := []struct {
		event string
		at    time.Time
	}{
		{"closed", trunc(t1)},
		{"reopened", trunc(t2)},
		{"closed", trunc(t3)},
		{"reopened", trunc(t4)},
	}
	if len(events) != len(wantEvents) {
		t.Fatalf("events = %v, want %v", events, wantEvents)
	}
	for i, want := range wantEvents {
		if got := issuesString(t, "event type", events[i]["event"]); got != want.event {
			t.Errorf("event %d type = %q, want %q", i, got, want.event)
		}
		if got := issuesTime(t, "event time", events[i]["created_at"]); !got.Equal(want.at) {
			t.Errorf("event %d time = %v, want %v", i, got, want.at)
		}
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?state=all", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET issues status = %d body %s", resp.StatusCode, body)
	}
	items := decodeIssuesArray(t, "issues", body)
	if len(items) != 1 {
		t.Fatalf("issues = %v, want 1", items)
	}
	item := items[0]
	if got := issuesString(t, "state", item["state"]); got != "open" {
		t.Errorf("state = %q, want open", got)
	}
	if got := issuesLabels(t, "labels", item["labels"]); !slices.Equal(got, []string{"bug"}) {
		t.Errorf("labels = %v, want [bug]", got)
	}
	if got := issuesTime(t, "updated_at", item["updated_at"]); !got.Equal(trunc(t4)) {
		t.Errorf("updated_at = %v, want %v", got, trunc(t4))
	}
	if raw := issuesString(t, "updated_at", item["updated_at"]); raw != "2026-03-06T10:04:00Z" {
		t.Errorf("updated_at string = %q", raw)
	}

	s.SetIssue("acme/repo", Issue{Number: 3, Title: "closed seed"})
	if err := s.ChangeIssue("acme/repo", 3, func(d *IssueDetail) { d.State = "closed" }); err != nil {
		t.Fatalf("close seed: %v", err)
	}
	seedClosedAt := trunc(t4)
	if err := s.ChangeIssue("acme/repo", 3, func(d *IssueDetail) { d.State = "open" }); err != nil {
		t.Fatalf("reopen seed: %v", err)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/3/events", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET seed events status = %d body %s", resp.StatusCode, body)
	}
	seedEvents := decodeIssuesArray(t, "seed events", body)
	if len(seedEvents) != 2 || issuesString(t, "seed event 0", seedEvents[0]["event"]) != "closed" ||
		!issuesTime(t, "seed event 0", seedEvents[0]["created_at"]).Equal(seedClosedAt) ||
		issuesString(t, "seed event 1", seedEvents[1]["event"]) != "reopened" {
		t.Fatalf("seed events = %v, want closed@%v then reopened", seedEvents, seedClosedAt)
	}

	createdClosed := s.CreateIssue("acme/repo", IssueDetail{Issue: Issue{Title: "created closed", State: "closed"}})
	if createdClosed.StateReason != "completed" || !createdClosed.ClosedAt.Equal(trunc(t4)) {
		t.Fatalf("created closed = %+v, want completed at %v", createdClosed, trunc(t4))
	}
	t5 := clk.Advance(time.Second)
	if err := s.ChangeIssue("acme/repo", createdClosed.Number, func(d *IssueDetail) { d.State = "open" }); err != nil {
		t.Fatalf("reopen created closed: %v", err)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/"+strconv.Itoa(createdClosed.Number)+"/events", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET created closed events status = %d body %s", resp.StatusCode, body)
	}
	createdEvents := decodeIssuesArray(t, "created closed events", body)
	if len(createdEvents) != 2 || issuesString(t, "created event 0", createdEvents[0]["event"]) != "closed" ||
		!issuesTime(t, "created event 0", createdEvents[0]["created_at"]).Equal(trunc(t4)) ||
		issuesString(t, "created event 1", createdEvents[1]["event"]) != "reopened" ||
		!issuesTime(t, "created event 1", createdEvents[1]["created_at"]).Equal(trunc(t5)) {
		t.Fatalf("created closed events = %v, want closed@%v reopened@%v", createdEvents, trunc(t4), trunc(t5))
	}

	s.SetPullRequest("acme/repo", PullRequest{Number: 5, Title: "pr"})
	if err := s.Comment("acme/repo", 5, "engineer-1", "pr note"); err != nil {
		t.Fatalf("Comment PR: %v", err)
	}
	prComments := s.PullRequestComments("acme/repo", 5)
	if len(prComments) != 1 || prComments[0].Body != "pr note" || prComments[0].Author != "engineer-1" || !prComments[0].CreatedAt.Equal(trunc(t5)) {
		t.Fatalf("PullRequestComments = %+v", prComments)
	}
	if got := s.PullRequestComments("acme/repo", 99); got != nil {
		t.Fatalf("PullRequestComments missing PR = %v, want nil", got)
	}
}

// TestControlNormalizesNonUTCTimes checks that control writes normalize
// non-UTC clock and supplied times to UTC seconds in reads and HTTP responses.
func TestControlNormalizesNonUTCTimes(t *testing.T) {
	t.Parallel()

	zone := time.FixedZone("UTC+8", 8*60*60)
	base := time.Date(2026, 5, 6, 15, 4, 5, 987654321, zone)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	trunc := func(at time.Time) time.Time { return at.UTC().Truncate(time.Second) }
	checkTime := func(label string, got, want time.Time) {
		t.Helper()
		if !got.Equal(want) || got.Location() != time.UTC || got.Nanosecond() != 0 {
			t.Errorf("%s = %v (location %s, ns %d), want %v", label, got, got.Location(), got.Nanosecond(), want)
		}
	}
	checkRaw := func(label string, value any, want time.Time) {
		t.Helper()
		if got, expected := issuesString(t, label, value), trunc(want).Format(time.RFC3339); got != expected {
			t.Errorf("%s = %q, want %q", label, got, expected)
		}
	}
	getIssue := func(number int) map[string]any {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/"+strconv.Itoa(number), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET issue %d status = %d body %s", number, resp.StatusCode, body)
		}
		return decodeIssuesObject(t, "issue "+strconv.Itoa(number), body)
	}

	created := s.CreateIssue("acme/repo", IssueDetail{Issue: Issue{Title: "clocked"}})
	checkTime("created.CreatedAt", created.CreatedAt, trunc(base))
	checkTime("created.UpdatedAt", created.UpdatedAt, trunc(base))
	if err := s.Comment("acme/repo", created.Number, "engineer-1", "note"); err != nil {
		t.Fatalf("Comment: %v", err)
	}
	details := s.IssueDetails("acme/repo")
	if len(details) != 1 || len(details[0].Comments) != 1 {
		t.Fatalf("IssueDetails after create/comment = %+v", details)
	}
	checkTime("comment.CreatedAt", details[0].Comments[0].CreatedAt, trunc(base))

	closedAt := clk.Advance(time.Minute + 700*time.Millisecond)
	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) { d.State = "closed" }); err != nil {
		t.Fatalf("close: %v", err)
	}
	closed := s.IssueDetails("acme/repo")[0]
	checkTime("closed.ClosedAt", closed.ClosedAt, trunc(closedAt))
	checkTime("closed.UpdatedAt", closed.UpdatedAt, trunc(closedAt))
	closedHTTP := getIssue(created.Number)
	checkRaw("closed issue created_at", closedHTTP["created_at"], base)
	checkRaw("closed issue updated_at", closedHTTP["updated_at"], closedAt)
	checkRaw("closed issue closed_at", closedHTTP["closed_at"], closedAt)

	reopenedAt := clk.Advance(time.Minute + 200*time.Millisecond)
	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) { d.State = "open" }); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	reopened := s.IssueDetails("acme/repo")[0]
	if len(reopened.ReopenedAt) != 1 {
		t.Fatalf("ReopenedAt = %v, want one entry", reopened.ReopenedAt)
	}
	checkTime("reopened.ReopenedAt[0]", reopened.ReopenedAt[0], trunc(reopenedAt))
	checkTime("reopened.UpdatedAt", reopened.UpdatedAt, trunc(reopenedAt))
	reopenedHTTP := getIssue(created.Number)
	checkRaw("reopened issue created_at", reopenedHTTP["created_at"], base)
	checkRaw("reopened issue updated_at", reopenedHTTP["updated_at"], reopenedAt)
	if reopenedHTTP["closed_at"] != nil {
		t.Errorf("reopened issue closed_at = %v, want null", reopenedHTTP["closed_at"])
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/"+strconv.Itoa(created.Number)+"/events", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET events status = %d body %s", resp.StatusCode, body)
	}
	events := decodeIssuesArray(t, "events", body)
	if len(events) != 2 {
		t.Fatalf("events = %v, want 2", events)
	}
	checkRaw("event 0 created_at", events[0]["created_at"], closedAt)
	checkRaw("event 1 created_at", events[1]["created_at"], reopenedAt)

	suppliedAt := time.Date(2026, 5, 7, 1, 2, 3, 456789012, zone)
	supplied := s.CreateIssue("acme/repo", IssueDetail{
		Issue:    Issue{Title: "supplied", CreatedAt: suppliedAt, UpdatedAt: suppliedAt},
		Comments: []IssueComment{{Author: "architect-1", Body: "seeded", CreatedAt: suppliedAt}},
	})
	checkTime("supplied.CreatedAt", supplied.CreatedAt, trunc(suppliedAt))
	checkTime("supplied.UpdatedAt", supplied.UpdatedAt, trunc(suppliedAt))
	if len(supplied.Comments) != 1 {
		t.Fatalf("supplied comments = %+v", supplied.Comments)
	}
	checkTime("supplied comment.CreatedAt", supplied.Comments[0].CreatedAt, trunc(suppliedAt))
	suppliedHTTP := getIssue(supplied.Number)
	checkRaw("supplied issue created_at", suppliedHTTP["created_at"], suppliedAt)
	checkRaw("supplied issue updated_at", suppliedHTTP["updated_at"], suppliedAt)

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments?sort=created&direction=asc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET comments status = %d body %s", resp.StatusCode, body)
	}
	comments := decodeIssuesArray(t, "comments", body)
	if len(comments) != 2 {
		t.Fatalf("comments = %v, want 2", comments)
	}
	checkRaw("comment 0 created_at", comments[0]["created_at"], base)
	checkRaw("comment 1 created_at", comments[1]["created_at"], suppliedAt)
}

// TestControlChangeIssueNormalizesSuppliedTimes checks that times supplied to
// a ChangeIssue callback are read back as UTC seconds.
func TestControlChangeIssueNormalizesSuppliedTimes(t *testing.T) {
	t.Parallel()

	zone := time.FixedZone("UTC+8", 8*60*60)
	clk := newTestClock(time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	created := s.CreateIssue("acme/repo", IssueDetail{Issue: Issue{Title: "supplied"}})

	reopenedAt := time.Date(2026, 5, 7, 10, 11, 12, 987654321, zone)
	commentedAt := time.Date(2026, 5, 8, 11, 12, 13, 123456789, zone)
	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) {
		d.ReopenedAt = []time.Time{reopenedAt}
		d.Comments = []IssueComment{{Author: "architect-1", Body: "seeded", CreatedAt: commentedAt}}
	}); err != nil {
		t.Fatalf("ChangeIssue: %v", err)
	}
	checkUTC := func(label string, got, want time.Time) {
		t.Helper()
		if !got.Equal(want) || got.Location() != time.UTC || got.Nanosecond() != 0 {
			t.Errorf("%s = %v (location %s, ns %d), want %v", label, got, got.Location(), got.Nanosecond(), want)
		}
	}
	got := s.IssueDetails("acme/repo")[0]
	if len(got.ReopenedAt) != 1 {
		t.Fatalf("ReopenedAt = %v, want one entry", got.ReopenedAt)
	}
	checkUTC("ReopenedAt[0]", got.ReopenedAt[0], reopenedAt.UTC().Truncate(time.Second))
	if len(got.Comments) != 1 {
		t.Fatalf("Comments = %+v, want one comment", got.Comments)
	}
	checkUTC("Comments[0].CreatedAt", got.Comments[0].CreatedAt, commentedAt.UTC().Truncate(time.Second))

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET comments status = %d body %s", resp.StatusCode, body)
	}
	comments := decodeIssuesArray(t, "comments", body)
	if len(comments) != 1 {
		t.Fatalf("HTTP comments = %v, want one", comments)
	}
	if gotRaw, wantRaw := issuesString(t, "comment created_at", comments[0]["created_at"]), commentedAt.UTC().Truncate(time.Second).Format(time.RFC3339); gotRaw != wantRaw {
		t.Errorf("comment created_at = %q, want %q", gotRaw, wantRaw)
	}
}

func detailNumbers(details []IssueDetail) []int {
	out := make([]int, len(details))
	for i, d := range details {
		out[i] = d.Number
	}
	return out
}

// TestControlWritesDoNotModelServiceRequests checks that control calls stay
// out of Requests and a service write still answers 501 and fails the test.
func TestControlWritesDoNotModelServiceRequests(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	clk := newTestClock(time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC))
	s := New(tb, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	created := s.CreateIssue("acme/repo", IssueDetail{
		Issue: Issue{Title: "control"},
		Body:  "written without HTTP",
	})
	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) {
		d.Labels = []string{"in-progress"}
		d.State = "closed"
		d.StateReason = "completed"
	}); err != nil {
		t.Fatalf("ChangeIssue: %v", err)
	}
	if err := s.Comment("acme/repo", created.Number, "engineer-1", "note"); err != nil {
		t.Fatalf("Comment: %v", err)
	}
	if reqs := s.Requests(); len(reqs) != 0 {
		t.Fatalf("control calls recorded %d requests: %+v", len(reqs), reqs)
	}

	resp, body := request(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/issues", nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("service write status = %d, want 501 (body %s)", resp.StatusCode, body)
	}
	reqs := s.Requests()
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != "/repos/acme/repo/issues" || reqs[0].Modelled || reqs[0].Status != http.StatusNotImplemented {
		t.Errorf("recorded request = %+v, want one unmodelled 501 POST", reqs)
	}
	if tb.hasFailed() {
		t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not fail the test for the service write")
	}
	if joined := strings.Join(tb.messagesCopy(), "\n"); !strings.Contains(joined, "POST /repos/acme/repo/issues") {
		t.Errorf("cleanup message %q does not name the write", joined)
	}
}
