package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var issueStart = time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)

const (
	issueProjectName = "example/app"
	issueRepoPath    = "/repos/example/app"
	issueListPath    = issueRepoPath + "/issues"
)

type issueFixture struct {
	t      *testing.T
	m      *module
	server *fakegithub.Server
	clock  *testclock.Clock
	id     ProjectID
}

func newIssueFixture(t *testing.T, extra ...core.Module) *issueFixture {
	t.Helper()
	clk := testclock.New(issueStart)
	server := fakegithub.New(t, clk.Now)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL()}, extra...)
	m.registerParts()
	id := addProject(t, m, Project{
		Name: issueProjectName, Target: "main", Baseline: "base", RegisteredAt: issueStart,
	}, "/clone")
	server.SetRepo(issueProjectName, fakegithub.Repo{})
	return &issueFixture{t: t, m: m, server: server, clock: clk, id: id}
}

func (f *issueFixture) setIssue(i fakegithub.Issue) {
	f.server.SetIssue(issueProjectName, i)
}

func (f *issueFixture) setPull(p fakegithub.PullRequest) {
	f.server.SetPullRequest(issueProjectName, p)
}

func (f *issueFixture) part(t *testing.T) part {
	t.Helper()
	return issuePartNamed(t, f.m)
}

func issuePartNamed(t *testing.T, m *module) part {
	t.Helper()
	for _, p := range m.parts {
		if p.name == "issues" {
			if p.source != SourceGitHub || p.read == nil {
				t.Fatalf("issues part = source %q read nil=%v, want github with read", p.source, p.read == nil)
			}
			return p
		}
	}
	t.Fatalf("issues part is not registered: %+v", m.parts)
	return part{}
}

func (f *issueFixture) run(t *testing.T) error {
	t.Helper()
	return runPart(t, f.m, f.id, f.part(t))
}

func (f *issueFixture) facts(t *testing.T) Facts {
	t.Helper()
	facts, err := f.m.Facts(f.m.db, f.id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	return facts
}

func (f *issueFixture) positions(t *testing.T) positions {
	t.Helper()
	in, err := f.m.loadRound(t.Context(), f.id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	return in.Positions
}

func (f *issueFixture) advanceToFullDue(t *testing.T) {
	t.Helper()
	last, err := parseIssueTime(f.positions(t).Get(issueFullKey))
	if err != nil {
		t.Fatalf("parse full at: %v", err)
	}
	if target := last.Add(24 * time.Hour); target.After(f.clock.Now()) {
		f.clock.Advance(target.Sub(f.clock.Now()))
	}
}

func issueNumbers(facts Facts) []int {
	numbers := make([]int, 0, len(facts.Issues))
	for _, issue := range facts.Issues {
		numbers = append(numbers, issue.Number)
	}
	return numbers
}

func issueByNumber(facts Facts, number int) (Issue, bool) {
	for _, issue := range facts.Issues {
		if issue.Number == number {
			return issue, true
		}
	}
	return Issue{}, false
}

func issueRequestsPath(server *fakegithub.Server, path string) []fakegithub.Request {
	var out []fakegithub.Request
	for _, req := range server.Requests() {
		if req.Path == path {
			out = append(out, req)
		}
	}
	return out
}

func requestIndex(requests []fakegithub.Request, path string) int {
	for i, req := range requests {
		if req.Path == path {
			return i
		}
	}
	return -1
}

type issueRoundTripFunc func(*http.Request) (*http.Response, error)

func (f issueRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func issueJSONResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func issueClient(t *testing.T, f *issueFixture, transport http.RoundTripper) *github.Core {
	t.Helper()
	client := newTestGitHubCore(t, Options{
		GitHubAPI: f.server.URL(),
		GH:        testdataGH(t),
		Clock:     f.clock,
	}, func(cfg *github.CoreConfig) {
		cfg.HTTPClient = &http.Client{Transport: transport}
	})
	if err := client.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	return client
}

func externalModuleFromRegistry(t *testing.T, o Options) *module {
	t.Helper()
	handle := newTestModule(t).db
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-external-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Supply(externalModuleTestDB{handle: handle}, "test-external-db")
	reg.Register(Module(o))

	var got Service
	err := reg.Drive(t.Context(), core.Drive{
		Depth:        core.StageNew,
		Participants: []string{ModuleName},
		Action: func(_ context.Context, r *core.Registry) error {
			var resolveErr error
			got, resolveErr = core.Resolve[Service](r)
			return resolveErr
		},
	})
	if err != nil {
		t.Fatalf("drive registry: %v", err)
	}
	m, ok := got.(*module)
	if !ok {
		t.Fatalf("resolved service = %T, want *module", got)
	}
	return m
}

// TestIssueRegistration checks that Module.New registers the issues part from GitHub.
func TestIssueRegistration(t *testing.T) {
	t.Parallel()

	clk := testclock.New(issueStart)
	server := fakegithub.New(t, clk.Now)
	m := externalModuleFromRegistry(t, Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL(), GH: testdataGH(t)})
	issuePartNamed(t, m)
}

// TestIssueModuleRegisteredParts checks that Module.New registers the GitHub
// issues, comments and pulls parts.
func TestIssueModuleRegisteredParts(t *testing.T) {
	t.Parallel()

	clk := testclock.New(issueStart)
	server := fakegithub.New(t, clk.Now)
	m := externalModuleFromRegistry(t, Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL(), GH: testdataGH(t)})
	for _, name := range []string{"issues", "comments", "pulls"} {
		found := false
		for _, p := range m.parts {
			if p.name == name {
				found = true
				if p.source != SourceGitHub || p.read == nil {
					t.Errorf("part %q = source %q read nil=%v, want github with read", name, p.source, p.read == nil)
				}
			}
		}
		if !found {
			t.Errorf("registered parts %+v do not include %q", m.parts, name)
		}
	}
}

// TestIssueFirstReadAndIncremental checks full first read, unchanged repeats and incremental updates.
func TestIssueFirstReadAndIncremental(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "open one", State: "open", Labels: []string{"bug", "p1"},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "closed two", State: "closed", Labels: []string{"done"},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-8 * time.Minute),
		ClosedAt: t0.Add(-20 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 3, Title: "open three", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-4 * time.Minute),
	})
	f.setPull(fakegithub.PullRequest{
		Number: 4, Title: "pull four", Head: "feature-four",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-time.Minute),
	})

	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	facts := f.facts(t)
	if nums := issueNumbers(facts); !reflect.DeepEqual(nums, []int{1, 2, 3}) {
		t.Fatalf("issues = %v, want [1 2 3] without pull request 4", nums)
	}
	one, _ := issueByNumber(facts, 1)
	if one.Title != "open one" || !one.Open || !reflect.DeepEqual(one.StateLabels, []string{"bug", "p1"}) ||
		!one.ClosedAt.IsZero() || !one.ReopenedAt.IsZero() {
		t.Errorf("issue 1 = %+v", one)
	}
	two, _ := issueByNumber(facts, 2)
	if two.Open || !two.ClosedAt.Equal(t0.Add(-20*time.Minute)) || !two.ReopenedAt.IsZero() ||
		!reflect.DeepEqual(two.StateLabels, []string{"done"}) {
		t.Errorf("issue 2 = %+v", two)
	}
	three, _ := issueByNumber(facts, 3)
	if three.StateLabels == nil || len(three.StateLabels) != 0 {
		t.Errorf("issue 3 labels = %#v, want empty non-nil", three.StateLabels)
	}

	requests := f.server.Requests()
	if len(requests) != 1 {
		t.Fatalf("first read requests = %d, want 1", len(requests))
	}
	if requests[0].Path != issueListPath || requests[0].Status != http.StatusOK {
		t.Errorf("first request = %+v", requests[0])
	}
	q := requestQuery(t, requests[0])
	if q.Get("state") != "all" || q.Get("sort") != "created" || q.Get("direction") != "asc" ||
		q.Get("per_page") != "100" || q.Get("since") != "" || q.Get("page") != "" {
		t.Errorf("first query = %q", requests[0].Query)
	}
	wantSince := t0.Add(-6 * time.Minute)
	if got := f.positions(t).Get(issueSinceKey); got != wantSince.Format(time.RFC3339) {
		t.Errorf("since = %q, want %q", got, wantSince.Format(time.RFC3339))
	}
	fullAt, err := parseIssueTime(f.positions(t).Get(issueFullKey))
	if err != nil || !fullAt.Equal(t0) {
		t.Errorf("full at = %v (%v), want %v", fullAt, err, t0)
	}

	before := dbtest.Dump(t, f.m.db)
	if err := f.run(t); err != nil {
		t.Fatalf("second read: %v", err)
	}
	requests = f.server.Requests()
	if len(requests) != 2 {
		t.Fatalf("second read requests = %d, want 2", len(requests))
	}
	second := requestQuery(t, requests[1])
	if requests[1].Path != issueListPath || second.Get("state") != "all" ||
		second.Get("sort") != "updated" || second.Get("direction") != "asc" ||
		second.Get("per_page") != "100" || second.Get("since") != wantSince.Format(time.RFC3339) {
		t.Errorf("second request = %s?%s", requests[1].Path, requests[1].Query)
	}
	if got := f.positions(t).Get(issueSinceKey); got != wantSince.Format(time.RFC3339) {
		t.Errorf("since after unchanged read = %q, want %q", got, wantSince.Format(time.RFC3339))
	}

	if err := f.run(t); err != nil {
		t.Fatalf("third read: %v", err)
	}
	requests = f.server.Requests()
	if len(requests) != 3 || requests[2].Status != http.StatusNotModified {
		t.Fatalf("third read requests = %+v, want third 304", requests)
	}
	if after := dbtest.Dump(t, f.m.db); after != before {
		t.Errorf("unchanged reads changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}

	f.clock.Advance(time.Minute)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "renamed one", State: "open", Labels: []string{"bug", "p2"},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(30 * time.Second),
	})
	f.setIssue(fakegithub.Issue{
		Number: 5, Title: "new five", State: "open",
		CreatedAt: t0.Add(20 * time.Second), UpdatedAt: t0.Add(40 * time.Second),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("incremental read: %v", err)
	}
	facts = f.facts(t)
	if nums := issueNumbers(facts); !reflect.DeepEqual(nums, []int{1, 2, 3, 5}) {
		t.Fatalf("issues after incremental = %v, want [1 2 3 5]", nums)
	}
	one, _ = issueByNumber(facts, 1)
	if one.Title != "renamed one" || !reflect.DeepEqual(one.StateLabels, []string{"bug", "p2"}) {
		t.Errorf("issue 1 after update = %+v", one)
	}
	five, _ := issueByNumber(facts, 5)
	if five.Title != "new five" || !five.Open {
		t.Errorf("issue 5 = %+v", five)
	}
	wantNextSince := t0.Add(40*time.Second - issueBackoff)
	if got := f.positions(t).Get(issueSinceKey); got != wantNextSince.Format(time.RFC3339) {
		t.Errorf("since after incremental = %q, want %q", got, wantNextSince.Format(time.RFC3339))
	}
}

// TestIssueEmptyFirstRead checks that a first read with no issues leaves the start empty and repeats as a first read.
func TestIssueEmptyFirstRead(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setPull(fakegithub.PullRequest{
		Number: 1, Title: "only pull", Head: "feature", CreatedAt: t0, UpdatedAt: t0,
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first empty read: %v", err)
	}
	facts := f.facts(t)
	if facts.Issues == nil || len(facts.Issues) != 0 {
		t.Errorf("issues = %#v, want empty non-nil", facts.Issues)
	}
	if got := f.positions(t).Get(issueSinceKey); got != "" {
		t.Errorf("since = %q, want empty", got)
	}
	if got := f.positions(t).Get(issueFullKey); got == "" {
		t.Error("full at is empty after first read")
	}
	q := requestQuery(t, f.server.Requests()[0])
	if q.Get("sort") != "created" || q.Get("since") != "" || q.Get("state") != "all" {
		t.Errorf("first query = %q, want full creation read", f.server.Requests()[0].Query)
	}

	f.clock.Advance(time.Minute)
	updated := t0.Add(30 * time.Second)
	f.setIssue(fakegithub.Issue{Number: 2, Title: "later", State: "open", CreatedAt: t0, UpdatedAt: updated})
	if err := f.run(t); err != nil {
		t.Fatalf("second read after empty first: %v", err)
	}
	requests := f.server.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	q = requestQuery(t, requests[1])
	if q.Get("sort") != "created" || q.Get("since") != "" || q.Get("state") != "all" {
		t.Errorf("second query = %q, want another first read", requests[1].Query)
	}
	nums := issueNumbers(f.facts(t))
	if !reflect.DeepEqual(nums, []int{2}) {
		t.Errorf("issues = %v, want [2]", nums)
	}
	wantSince := updated.Add(-issueBackoff)
	if got := f.positions(t).Get(issueSinceKey); got != wantSince.Format(time.RFC3339) {
		t.Errorf("since = %q, want %q", got, wantSince.Format(time.RFC3339))
	}
}

// TestIssueFirstReadStartLimitedByReadingMoment checks that the first start is
// limited by when reading began when a later page is updated during the read.
func TestIssueFirstReadStartLimitedByReadingMoment(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	createdAt := func(number int) time.Time {
		return t0.Add(-time.Duration(151-number) * time.Second)
	}
	for number := 1; number <= 150; number++ {
		f.setIssue(fakegithub.Issue{
			Number: number, Title: fmt.Sprintf("issue %d", number), State: "open",
			CreatedAt: createdAt(number), UpdatedAt: t0.Add(-time.Hour),
		})
	}
	transport := &updateAfterResponseTransport{
		base: http.DefaultTransport,
		afterFirst: func() {
			f.clock.Advance(2 * time.Minute)
			f.setIssue(fakegithub.Issue{
				Number: 10, Title: "page one changed", State: "open",
				CreatedAt: createdAt(10), UpdatedAt: f.clock.Now(),
			})
			f.clock.Advance(6 * time.Minute)
			f.setIssue(fakegithub.Issue{
				Number: 101, Title: "page two changed", State: "open",
				CreatedAt: createdAt(101), UpdatedAt: f.clock.Now(),
			})
		},
	}
	f.m.gh = issueClient(t, f, transport)
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	wantSince := t0.Add(-5 * time.Minute)
	if got := f.positions(t).Get(issueSinceKey); got != wantSince.Format(time.RFC3339) {
		t.Errorf("since after first read = %q, want %q", got, wantSince.Format(time.RFC3339))
	}
	facts := f.facts(t)
	if one, ok := issueByNumber(facts, 10); !ok || one.Title != "issue 10" {
		t.Errorf("issue 10 after first read = %+v ok=%v, want buffered title", one, ok)
	}
	if one, ok := issueByNumber(facts, 101); !ok || one.Title != "page two changed" {
		t.Errorf("issue 101 after first read = %+v ok=%v, want updated title", one, ok)
	}

	if err := f.run(t); err != nil {
		t.Fatalf("second read: %v", err)
	}
	one, ok := issueByNumber(f.facts(t), 10)
	if !ok || one.Title != "page one changed" {
		t.Errorf("issue 10 after second read = %+v ok=%v, want page one changed", one, ok)
	}
}

// TestIssuePullRequestsAdvanceStart checks that incremental rounds advance the
// issue start from pull request updates too, keeping later reads to one request.
func TestIssuePullRequestsAdvanceStart(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "old issue", State: "open",
		CreatedAt: t0.Add(-2 * time.Hour), UpdatedAt: t0.Add(-time.Hour),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	if got, want := f.positions(t).Get(issueSinceKey), t0.Add(-65*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("since after first read = %q, want %q", got, want)
	}
	for i := 1; i <= 150; i++ {
		updated := t0.Add(time.Duration(i) * time.Minute)
		f.setPull(fakegithub.PullRequest{
			Number: i + 1, Title: fmt.Sprintf("pull %d", i), Head: fmt.Sprintf("branch-%d", i),
			HeadSHA: fmt.Sprintf("sha-%d", i), CreatedAt: updated, UpdatedAt: updated,
		})
	}
	f.clock.Advance(151 * time.Minute)

	if err := f.run(t); err != nil {
		t.Fatalf("incremental read with pull requests: %v", err)
	}
	wantSince := t0.Add(145 * time.Minute)
	if got := f.positions(t).Get(issueSinceKey); got != wantSince.Format(time.RFC3339) {
		t.Errorf("since after pull request updates = %q, want %q", got, wantSince.Format(time.RFC3339))
	}
	if nums := issueNumbers(f.facts(t)); !reflect.DeepEqual(nums, []int{1}) {
		t.Errorf("issues = %v, want [1] without pull requests", nums)
	}

	for round := 1; round <= 2; round++ {
		before := len(f.server.Requests())
		if err := f.run(t); err != nil {
			t.Fatalf("unchanged round %d: %v", round, err)
		}
		reqs := f.server.Requests()[before:]
		if len(reqs) != 1 {
			t.Fatalf("unchanged round %d requests = %d, want 1", round, len(reqs))
		}
		q := requestQuery(t, reqs[0])
		if q.Get("since") != wantSince.Format(time.RFC3339) {
			t.Errorf("unchanged round %d since = %q, want %q", round, q.Get("since"), wantSince.Format(time.RFC3339))
		}
		wantStatus := http.StatusOK
		if round == 2 {
			wantStatus = http.StatusNotModified
		}
		if reqs[0].Status != wantStatus {
			t.Errorf("unchanged round %d status = %d, want %d", round, reqs[0].Status, wantStatus)
		}
	}
}

// TestIssueCommentUpdatesIncrement checks that a comment-only issue enters the since list and keeps its fields.
func TestIssueCommentUpdatesIncrement(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "discussed", State: "open", Labels: []string{"bug"},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	before := f.facts(t)
	beforeSince := f.positions(t).Get(issueSinceKey)

	f.clock.Advance(time.Minute)
	f.server.AddComment(issueProjectName, 1, "a new comment")
	if err := f.run(t); err != nil {
		t.Fatalf("incremental read after comment: %v", err)
	}
	after := f.facts(t)
	if !reflect.DeepEqual(after.Issues, before.Issues) {
		t.Errorf("issues changed after comment-only update\nbefore: %+v\nafter: %+v", before.Issues, after.Issues)
	}
	requests := f.server.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	q := requestQuery(t, requests[1])
	if q.Get("since") != beforeSince || q.Get("sort") != "updated" || q.Get("direction") != "asc" {
		t.Errorf("second query = %q", requests[1].Query)
	}
	wantSince := f.clock.Now().Add(-issueBackoff)
	if got := f.positions(t).Get(issueSinceKey); got != wantSince.Format(time.RFC3339) {
		t.Errorf("since = %q, want %q", got, wantSince.Format(time.RFC3339))
	}
}

// TestIssueReopenedBetweenRounds checks close and reopen between rounds, later close, and never-reopened values.
func TestIssueReopenedBetweenRounds(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "work", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	one, _ := issueByNumber(f.facts(t), 1)
	if !one.ReopenedAt.IsZero() {
		t.Errorf("never reopened issue ReopenedAt = %v, want zero", one.ReopenedAt)
	}
	if reqs := issueRequestsPath(f.server, issueListPath+"/1/events"); len(reqs) != 0 {
		t.Errorf("events requested for never reopened issue: %+v", reqs)
	}

	closedAt := t0.Add(30 * time.Second)
	reopenedAt := t0.Add(45 * time.Second)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "work", State: "closed", ClosedAt: closedAt,
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: closedAt,
	})
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "work", State: "open", ReopenedAt: []time.Time{reopenedAt},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: reopenedAt,
	})
	f.clock.Advance(time.Minute)
	if err := f.run(t); err != nil {
		t.Fatalf("reopened read: %v", err)
	}
	one, _ = issueByNumber(f.facts(t), 1)
	if !one.Open || !one.ClosedAt.IsZero() || !one.ReopenedAt.Equal(reopenedAt) {
		t.Errorf("reopened issue = %+v, want open closed-at zero reopened-at %v", one, reopenedAt)
	}
	eventReqs := issueRequestsPath(f.server, issueListPath+"/1/events")
	if len(eventReqs) != 1 || eventReqs[0].Status != http.StatusOK {
		t.Fatalf("events requests = %+v, want one 200", eventReqs)
	}
	if q := requestQuery(t, eventReqs[0]); q.Get("per_page") != "100" {
		t.Errorf("events query = %q, want per_page=100", eventReqs[0].Query)
	}

	reclosedAt := t0.Add(2 * time.Minute)
	f.clock.Advance(time.Minute)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "work", State: "closed", ReopenedAt: []time.Time{reopenedAt},
		ClosedAt: reclosedAt, CreatedAt: t0.Add(-time.Hour), UpdatedAt: reclosedAt,
	})
	eventCount := len(issueRequestsPath(f.server, issueListPath+"/1/events"))
	if err := f.run(t); err != nil {
		t.Fatalf("reclosed read: %v", err)
	}
	one, _ = issueByNumber(f.facts(t), 1)
	if one.Open || !one.ClosedAt.Equal(reclosedAt) || !one.ReopenedAt.Equal(reopenedAt) {
		t.Errorf("reclosed issue = %+v, want closed at %v reopened at %v", one, reclosedAt, reopenedAt)
	}
	if got := len(issueRequestsPath(f.server, issueListPath+"/1/events")); got != eventCount {
		t.Errorf("events requests after reclose = %d, want unchanged %d", got, eventCount)
	}
}

// TestIssueReopenedLatestEvent checks that the latest reopened event wins over earlier ones.
func TestIssueReopenedLatestEvent(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	first := t0.Add(-20 * time.Minute)
	second := t0.Add(-10 * time.Minute)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "twice", State: "open", ReopenedAt: []time.Time{first, second},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: second,
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	one, _ := issueByNumber(f.facts(t), 1)
	if !one.ReopenedAt.Equal(second) {
		t.Errorf("ReopenedAt = %v, want latest %v", one.ReopenedAt, second)
	}
}

// TestIssueIncrementalStartIgnoresLocalClock checks that incremental rounds
// compute the start from the latest update only, not the local clock.
func TestIssueIncrementalStartIgnoresLocalClock(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	updatedAt := t0.Add(10 * time.Minute)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "future update", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: updatedAt,
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	if got, want := f.positions(t).Get(issueSinceKey), t0.Add(-5*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("since after first read = %q, want %q", got, want)
	}
	for round := 1; round <= 3; round++ {
		f.clock.Advance(time.Minute)
		if err := f.run(t); err != nil {
			t.Fatalf("incremental round %d: %v", round, err)
		}
	}
	reqs := f.server.Requests()
	if len(reqs) != 4 {
		t.Fatalf("requests = %d, want 4", len(reqs))
	}
	wantSince := updatedAt.Add(-5 * time.Minute).Format(time.RFC3339)
	for _, index := range []int{2, 3} {
		q := requestQuery(t, reqs[index])
		if q.Get("since") != wantSince {
			t.Errorf("request %d since = %q, want %q", index, q.Get("since"), wantSince)
		}
	}
	if reqs[2].Status != http.StatusOK || reqs[3].Status != http.StatusNotModified {
		t.Errorf("last two statuses = [%d, %d], want [200, 304]", reqs[2].Status, reqs[3].Status)
	}
	if got := f.positions(t).Get(issueSinceKey); got != wantSince {
		t.Errorf("stored since = %q, want %q", got, wantSince)
	}
}

// TestIssueReopenedBeyondFirstPage checks that a reopening event on a later
// events page wins over reopenings on the first page.
func TestIssueReopenedBeyondFirstPage(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	first := t0.Add(-time.Hour)
	reopens := make([]time.Time, 51)
	for i := range reopens {
		reopens[i] = first.Add(time.Duration(i) * time.Minute)
	}
	latest := reopens[len(reopens)-1]
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "busy", State: "open",
		CreatedAt: first, UpdatedAt: latest, ReopenedAt: reopens,
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	one, ok := issueByNumber(f.facts(t), 1)
	if !ok || !one.ReopenedAt.Equal(latest) {
		t.Errorf("ReopenedAt = %v ok=%v, want latest %v", one.ReopenedAt, ok, latest)
	}
	if reqs := issueRequestsPath(f.server, issueListPath+"/1/events"); len(reqs) != 2 {
		t.Errorf("events requests = %d, want 2", len(reqs))
	}
}

// TestIssueReopenedDuringDowntime checks that a reopen while the service is down is recognised after restart.
func TestIssueReopenedDuringDowntime(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "work", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	oldSince := f.positions(t).Get(issueSinceKey)

	f.clock.Advance(2 * time.Hour)
	reopenedAt := f.clock.Now()
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "work", State: "open", ReopenedAt: []time.Time{reopenedAt},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: reopenedAt,
	})
	restarted := newModule(Options{
		Clock: f.clock, PollInterval: time.Minute, GitHubAPI: f.server.URL(), GH: testdataGH(t),
	}, f.m.db)
	restarted.registerParts()
	restartedPart := issuePartNamed(t, restarted)
	if err := runPart(t, restarted, f.id, restartedPart); err != nil {
		t.Fatalf("read after restart: %v", err)
	}
	one, _ := issueByNumber(f.facts(t), 1)
	if !one.Open || !one.ReopenedAt.Equal(reopenedAt) {
		t.Errorf("issue after downtime reopen = %+v, want ReopenedAt %v", one, reopenedAt)
	}
	last := f.server.Requests()[len(f.server.Requests())-2]
	if last.Path != issueListPath {
		t.Errorf("incremental request path = %q, want %q", last.Path, issueListPath)
	}
	if q := requestQuery(t, last); q.Get("since") != oldSince || q.Get("sort") != "updated" {
		t.Errorf("request after restart query = %q, want since %s", last.Query, oldSince)
	}
}

// TestIssueReopenedEventsMissingWarns checks that missing reopened events keep the old time and log one warning.
func TestIssueReopenedEventsMissingWarns(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	earlier := t0.Add(-15 * time.Minute)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "work", State: "open", ReopenedAt: []time.Time{earlier},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: earlier,
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	one, _ := issueByNumber(f.facts(t), 1)
	if !one.ReopenedAt.Equal(earlier) {
		t.Fatalf("first ReopenedAt = %v, want %v", one.ReopenedAt, earlier)
	}

	later := t0.Add(30 * time.Second)
	f.clock.Advance(time.Minute)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "work", State: "open", ReopenedAt: []time.Time{later},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: later,
	})
	transport := issueRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/events") {
			return issueJSONResponse(req, http.StatusOK, `[]`), nil
		}
		return http.DefaultTransport.RoundTrip(req)
	})
	f.m.gh = issueClient(t, f, transport)

	ctx, buf := registerCapturedContext()
	if err := f.m.gh.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	in, err := f.m.loadRound(ctx, f.id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	a, err := f.part(t).read(ctx, in)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := f.m.commitPart(ctx, f.id, a, nil); err != nil {
		t.Fatalf("commitPart: %v", err)
	}
	one, _ = issueByNumber(f.facts(t), 1)
	if !one.ReopenedAt.Equal(earlier) {
		t.Errorf("ReopenedAt after missing events = %v, want preserved %v", one.ReopenedAt, earlier)
	}
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	warns := 0
	for _, record := range records {
		if record["level"] == slog.LevelWarn.String() {
			warns++
			if !strings.Contains(strings.ToLower(fmt.Sprint(record["msg"])), "reopen") {
				t.Errorf("warning message = %v, want mention of reopen", record["msg"])
			}
		}
	}
	if warns != 1 {
		t.Errorf("warnings = %d, want 1; log=%s", warns, buf.String())
	}
}

// TestIssueDailyCompareNotDue checks that missing open issues are not queried before 24 hours pass.
func TestIssueDailyCompareNotDue(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "keep", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "vanish", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	fullAt := f.positions(t).Get(issueFullKey)
	f.clock.Advance(24*time.Hour - time.Second)
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "vanish", State: "open", Deleted: true,
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("read before full due: %v", err)
	}
	nums := issueNumbers(f.facts(t))
	if !reflect.DeepEqual(nums, []int{1, 2}) {
		t.Errorf("issues before full due = %v, want [1 2]", nums)
	}
	if reqs := issueRequestsPath(f.server, issueListPath+"/2"); len(reqs) != 0 {
		t.Errorf("queried issue 2 before full due: %+v", reqs)
	}
	for _, req := range f.server.Requests() {
		if req.Path == issueListPath && requestQuery(t, req).Get("state") == "open" {
			t.Errorf("read open list before full due: %s?%s", req.Path, req.Query)
		}
	}
	if got := f.positions(t).Get(issueFullKey); got != fullAt {
		t.Errorf("full at = %q, want unchanged %q", got, fullAt)
	}
}

// TestIssueFutureFullAtIsDue checks that a stored full comparison time in the
// future counts as due and is replaced with the current time.
func TestIssueFutureFullAtIsDue(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "keep", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "deleted", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	future := t0.Add(30 * 24 * time.Hour)
	snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
		return w.SetPosition(issueFullKey, formatIssueFullAt(future))
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "deleted", State: "open", Deleted: true,
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("full comparison read: %v", err)
	}
	if nums := issueNumbers(f.facts(t)); !reflect.DeepEqual(nums, []int{1}) {
		t.Errorf("issues = %v, want [1]", nums)
	}
	fullAt, err := parseIssueTime(f.positions(t).Get(issueFullKey))
	if err != nil || !fullAt.Equal(t0) {
		t.Errorf("full at = %v (%v), want current time %v", fullAt, err, t0)
	}
}

// TestIssueDailyCompareAddsAndDeletes checks full comparison adding new issues and deleting missing deleted ones.
func TestIssueDailyCompareAddsAndDeletes(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "keep", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "deleted", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	oldFullAt := f.positions(t).Get(issueFullKey)
	f.advanceToFullDue(t)
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "deleted", State: "open", Deleted: true,
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 5, Title: "older unseen", State: "open",
		CreatedAt: t0.Add(-2 * time.Hour), UpdatedAt: t0.Add(-50 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("full comparison read: %v", err)
	}
	facts := f.facts(t)
	if nums := issueNumbers(facts); !reflect.DeepEqual(nums, []int{1, 5}) {
		t.Errorf("issues after full compare = %v, want [1 5]", nums)
	}
	if got := f.positions(t).Get(issueFullKey); got == oldFullAt || got == "" {
		t.Errorf("full at = %q, want updated from %q", got, oldFullAt)
	}

	requests := f.server.Requests()
	openList := -1
	for i, req := range requests {
		if req.Path == issueListPath && requestQuery(t, req).Get("state") == "open" {
			openList = i
			q := requestQuery(t, req)
			if q.Get("sort") != "created" || q.Get("direction") != "asc" || q.Get("per_page") != "100" {
				t.Errorf("open list query = %q", req.Query)
			}
			break
		}
	}
	if openList < 0 {
		t.Fatalf("no full open list request in %+v", requests)
	}
	issueGet := requestIndex(requests, issueListPath+"/2")
	repoGet := requestIndex(requests, issueRepoPath)
	if issueGet < 0 || repoGet < 0 || issueGet < openList || repoGet < issueGet {
		t.Errorf("request order open=%d issue=%d repo=%d, want open < issue < repo\nrequests=%+v", openList, issueGet, repoGet, requests)
	}
}

// TestIssueDailyCompareTransferred checks that issues transferred to readable or unreadable repositories are removed.
func TestIssueDailyCompareTransferred(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		target   string
		readable bool
	}{
		{name: "readable", target: "other/repo#12", readable: true},
		{name: "unreadable", target: "ghost/repo#5", readable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newIssueFixture(t)
			t0 := issueStart
			f.setIssue(fakegithub.Issue{
				Number: 1, Title: "keep", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
			})
			f.setIssue(fakegithub.Issue{
				Number: 2, Title: "moves", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
			})
			if err := f.run(t); err != nil {
				t.Fatalf("first read: %v", err)
			}
			f.advanceToFullDue(t)
			f.setIssue(fakegithub.Issue{
				Number: 2, Title: "moves", State: "open", TransferredTo: tc.target,
				CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
			})
			if tc.readable {
				f.server.SetRepo("other/repo", fakegithub.Repo{})
				f.server.SetIssue("other/repo", fakegithub.Issue{
					Number: 12, Title: "moved", State: "open",
					CreatedAt: t0.Add(-time.Hour), UpdatedAt: f.clock.Now(),
				})
			}
			if err := f.run(t); err != nil {
				t.Fatalf("full comparison read: %v", err)
			}
			if nums := issueNumbers(f.facts(t)); !reflect.DeepEqual(nums, []int{1}) {
				t.Errorf("issues = %v, want [1]", nums)
			}
			reqs := issueRequestsPath(f.server, issueListPath+"/2")
			if len(reqs) == 0 {
				t.Fatal("issue 2 was not queried")
			}
			if tc.readable {
				if reqs[0].Status != http.StatusMovedPermanently {
					t.Errorf("original request status = %d, want 301", reqs[0].Status)
				}
				followed := issueRequestsPath(f.server, "/repos/other/repo/issues/12")
				if len(followed) != 1 || followed[0].Status != http.StatusOK {
					t.Errorf("followed requests = %+v, want one 200 to /repos/other/repo/issues/12", followed)
				}
			} else if reqs[0].Status != http.StatusNotFound {
				t.Errorf("unreadable transfer status = %d, want 404", reqs[0].Status)
			}
		})
	}
}

// TestIssueDailyCompareClosedUpdates checks that a missing issue that only closed is updated rather than removed.
func TestIssueDailyCompareClosedUpdates(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "keep", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "closes", State: "open", Labels: []string{"old"},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	f.advanceToFullDue(t)
	closedAt := f.clock.Now()
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "closes", State: "closed", Labels: []string{"new"},
		ClosedAt: closedAt, CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("full comparison read: %v", err)
	}
	facts := f.facts(t)
	two, ok := issueByNumber(facts, 2)
	if !ok {
		t.Fatal("issue 2 was removed instead of updated")
	}
	if two.Open || !two.ClosedAt.Equal(closedAt) || !reflect.DeepEqual(two.StateLabels, []string{"new"}) {
		t.Errorf("issue 2 = %+v, want closed at %v with new labels", two, closedAt)
	}
	if reqs := issueRequestsPath(f.server, issueListPath+"/2"); len(reqs) == 0 {
		t.Error("issue 2 was not queried individually")
	}
}

// TestIssueDailyCompareRenamedRepo checks that a renamed repository does not cause open snapshot issues to be removed.
func TestIssueDailyCompareRenamedRepo(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "keep", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "closes after rename", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	f.server.Rename(issueProjectName, "example/new")
	f.advanceToFullDue(t)
	closedAt := f.clock.Now()
	f.server.SetIssue("example/new", fakegithub.Issue{
		Number: 2, Title: "closes after rename", State: "closed", ClosedAt: closedAt,
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("full comparison read after rename: %v", err)
	}
	facts := f.facts(t)
	two, ok := issueByNumber(facts, 2)
	if !ok || two.Open || !two.ClosedAt.Equal(closedAt) {
		t.Errorf("issue 2 after rename = %+v ok=%v, want retained closed at %v", two, ok, closedAt)
	}
	requests := f.server.Requests()
	if !hasRequestWithStatus(requests, issueListPath+"/2", http.StatusMovedPermanently) {
		t.Errorf("no 301 request for issue 2 in %+v", requests)
	}
	followed := issueRequestsPath(f.server, "/repositories/1/issues/2")
	if len(followed) != 1 || followed[0].Status != http.StatusOK {
		t.Errorf("followed requests = %+v, want one 200 to /repositories/1/issues/2", followed)
	}
}

func hasRequestWithStatus(requests []fakegithub.Request, path string, status int) bool {
	for _, req := range requests {
		if req.Path == path && req.Status == status {
			return true
		}
	}
	return false
}

// TestIssueDailyCompareQueryFailure checks that one failed individual query removes nothing.
func TestIssueDailyCompareQueryFailure(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	for n := 1; n <= 2; n++ {
		f.setIssue(fakegithub.Issue{
			Number: n, Title: fmt.Sprintf("issue %d", n), State: "open",
			CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-time.Duration(10-n) * time.Minute),
		})
	}
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	f.advanceToFullDue(t)
	for n := 1; n <= 2; n++ {
		f.setIssue(fakegithub.Issue{
			Number: n, Title: fmt.Sprintf("issue %d", n), State: "open", Deleted: true,
			CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-time.Duration(10-n) * time.Minute),
		})
	}
	before := dbtest.Dump(t, f.m.db)
	f.server.Fail(fakegithub.Fault{Kind: "server-error", Path: issueListPath + "/2", Times: 1})
	if err := f.run(t); err == nil {
		t.Fatal("full comparison succeeded despite failed individual query")
	}
	if after := dbtest.Dump(t, f.m.db); after != before {
		t.Errorf("failed individual query changed the database")
	}
	f.server.Fail(fakegithub.Fault{})
	if err := f.run(t); err != nil {
		t.Fatalf("recovery read: %v", err)
	}
	if nums := issueNumbers(f.facts(t)); len(nums) != 0 {
		t.Errorf("issues after recovery = %v, want none", nums)
	}
}

// TestIssueDailyCompareRepoFailure checks that a failed repository read removes nothing, including after 404s.
func TestIssueDailyCompareRepoFailure(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "keep", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "deleted", State: "open", CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	f.advanceToFullDue(t)
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "deleted", State: "open", Deleted: true,
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	before := dbtest.Dump(t, f.m.db)
	original := f.m.gh
	transport := issueRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == issueRepoPath {
			return issueJSONResponse(req, http.StatusUnauthorized, `{"message":"Bad credentials"}`), nil
		}
		return http.DefaultTransport.RoundTrip(req)
	})
	f.m.gh = issueClient(t, f, transport)
	err := f.run(t)
	if err == nil {
		t.Fatal("full comparison succeeded despite failed repository read")
	}
	if kind, ok := github.KindOf(err); !ok || kind != github.Auth {
		t.Errorf("error = %v, want auth", err)
	}
	var readErr *readError
	if !errors.As(err, &readErr) || readErr.What != "issue" {
		t.Errorf("error = %v, want *readError with What issue", err)
	} else {
		var appErr *apperr.Error
		if !errors.As(err, &appErr) {
			t.Errorf("error = %v, want wrapping *apperr.Error", err)
		} else {
			if readErr.Reason != appErr.Detail {
				t.Errorf("readError Reason = %q, want apperr Detail %q", readErr.Reason, appErr.Detail)
			}
			if readErr.Reason == appErr.Error() {
				t.Errorf("readError Reason = %q must not include error code or cause", readErr.Reason)
			}
			if err.Error() != "cannot read issue: "+appErr.Detail {
				t.Errorf("readError Error() = %q, want detail from apperr", err.Error())
			}
		}
	}
	if after := dbtest.Dump(t, f.m.db); after != before {
		t.Errorf("failed repository read changed the database")
	}
	if reqs := issueRequestsPath(f.server, issueListPath+"/2"); len(reqs) == 0 || reqs[0].Status != http.StatusGone {
		t.Errorf("issue 2 query before repo failure = %+v, want 410", reqs)
	}
	f.m.gh = original
	if err := f.run(t); err != nil {
		t.Fatalf("recovery read: %v", err)
	}
	if nums := issueNumbers(f.facts(t)); !reflect.DeepEqual(nums, []int{1}) {
		t.Errorf("issues after recovery = %v, want [1]", nums)
	}
}

// TestIssueDailyCompareRemovesOnlyOpenInTransaction checks deletion uses the snapshot open at write time.
func TestIssueDailyCompareRemovesOnlyOpenInTransaction(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	for _, n := range []int{1, 2, 3} {
		f.setIssue(fakegithub.Issue{
			Number: n, Title: fmt.Sprintf("issue %d", n), State: "open",
			CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-time.Duration(10-n) * time.Minute),
		})
	}
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	f.advanceToFullDue(t)
	for _, n := range []int{2, 3} {
		f.setIssue(fakegithub.Issue{
			Number: n, Title: fmt.Sprintf("issue %d", n), State: "open", Deleted: true,
			CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-time.Duration(10-n) * time.Minute),
		})
	}
	if err := f.m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	in, err := f.m.loadRound(t.Context(), f.id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	a, err := f.part(t).read(t.Context(), in)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	closedAt := f.clock.Now()
	snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
		issues, err := w.Issues()
		if err != nil {
			return err
		}
		for i := range issues {
			if issues[i].Number == 2 {
				issues[i].Open = false
				issues[i].ClosedAt = closedAt
			}
		}
		return w.PutIssues(issues)
	})
	if err := f.m.commitPart(t.Context(), f.id, a, nil); err != nil {
		t.Fatalf("commitPart: %v", err)
	}
	facts := f.facts(t)
	if nums := issueNumbers(facts); !reflect.DeepEqual(nums, []int{1, 2}) {
		t.Errorf("issues = %v, want [1 2] with 2 kept closed and 3 removed", nums)
	}
	two, _ := issueByNumber(facts, 2)
	if two.Open || !two.ClosedAt.Equal(closedAt) {
		t.Errorf("issue 2 = %+v, want retained closed at %v", two, closedAt)
	}
}

// TestIssueFaultsAndRecovery checks read faults leave snapshot and position unchanged and recovery catches up.
func TestIssueFaultsAndRecovery(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		fault    fakegithub.Fault
		advance  time.Duration
		setup    func(t *testing.T, f *issueFixture)
		checkErr func(t *testing.T, err error)
	}{
		{
			name:    "auth",
			fault:   fakegithub.Fault{Kind: "auth", Times: 1},
			advance: 10 * time.Minute,
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				if kind, ok := github.KindOf(err); !ok || kind != github.Auth {
					t.Errorf("error = %v, want auth", err)
				}
			},
		},
		{
			name:    "rate limit",
			fault:   fakegithub.Fault{Kind: "rate-limit", RetryAfter: time.Minute, Times: 1},
			advance: time.Minute,
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				if kind, ok := github.KindOf(err); !ok || kind != github.RateLimited {
					t.Errorf("error = %v, want rate-limited", err)
				}
			},
		},
		{
			name:  "server error",
			fault: fakegithub.Fault{Kind: "server-error", Times: 1},
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				if kind, ok := github.KindOf(err); !ok || kind != github.GitHub {
					t.Errorf("error = %v, want github-error", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newIssueFixture(t)
			t0 := issueStart
			f.setIssue(fakegithub.Issue{
				Number: 1, Title: "base", State: "open",
				CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
			})
			if err := f.run(t); err != nil {
				t.Fatalf("first read: %v", err)
			}
			f.clock.Advance(time.Minute)
			now := f.clock.Now()
			f.setIssue(fakegithub.Issue{
				Number: 1, Title: "updated", State: "open",
				CreatedAt: t0.Add(-time.Hour), UpdatedAt: now,
			})
			f.setIssue(fakegithub.Issue{
				Number: 2, Title: "new", State: "open",
				CreatedAt: now, UpdatedAt: now,
			})
			before := dbtest.Dump(t, f.m.db)
			f.server.Fail(tc.fault)
			err := f.run(t)
			if err == nil {
				t.Fatalf("read succeeded despite %s", tc.name)
			}
			tc.checkErr(t, err)
			if after := dbtest.Dump(t, f.m.db); after != before {
				t.Errorf("failed read changed the database")
			}
			f.server.Fail(fakegithub.Fault{})
			if tc.advance > 0 {
				f.clock.Advance(tc.advance)
			}
			if err := f.run(t); err != nil {
				t.Fatalf("recovery read: %v", err)
			}
			facts := f.facts(t)
			if nums := issueNumbers(facts); !reflect.DeepEqual(nums, []int{1, 2}) {
				t.Errorf("issues after recovery = %v, want [1 2]", nums)
			}
			one, _ := issueByNumber(facts, 1)
			if one.Title != "updated" {
				t.Errorf("issue 1 title = %q, want updated", one.Title)
			}
		})
	}

	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		f := newIssueFixture(t)
		t0 := issueStart
		f.setIssue(fakegithub.Issue{
			Number: 1, Title: "base", State: "open",
			CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
		})
		if err := f.run(t); err != nil {
			t.Fatalf("first read: %v", err)
		}
		f.clock.Advance(time.Minute)
		now := f.clock.Now()
		f.setIssue(fakegithub.Issue{
			Number: 1, Title: "updated", State: "open",
			CreatedAt: t0.Add(-time.Hour), UpdatedAt: now,
		})
		before := dbtest.Dump(t, f.m.db)
		f.server.Fail(fakegithub.Fault{Kind: "timeout", Times: 1})
		p := f.part(t)
		baseRequests := len(f.server.Requests())
		errCh := make(chan error, 1)
		go func() {
			errCh <- runPart(t, f.m, f.id, p)
		}()
		changed := f.server.RequestNotification()
		if len(f.server.Requests()) <= baseRequests {
			select {
			case <-changed:
			case <-time.After(60 * time.Second):
				t.Fatal("timeout request never reached the server")
			}
		}
		f.clock.Advance(20 * time.Second)
		var err error
		select {
		case err = <-errCh:
		case <-time.After(60 * time.Second):
			t.Fatal("timed-out read did not return")
		}
		if kind, ok := github.KindOf(err); !ok || kind != github.GitHub {
			t.Errorf("error = %v, want github-error", err)
		}
		if after := dbtest.Dump(t, f.m.db); after != before {
			t.Errorf("timed-out read changed the database")
		}
		if err := f.run(t); err != nil {
			t.Fatalf("recovery read: %v", err)
		}
		one, _ := issueByNumber(f.facts(t), 1)
		if one.Title != "updated" {
			t.Errorf("issue 1 title after recovery = %q, want updated", one.Title)
		}
	})
}

// TestIssuePaginationFailure checks list pagination failures leave snapshot and position unchanged, both first and incremental.
func TestIssuePaginationFailure(t *testing.T) {
	t.Parallel()

	t.Run("first read", func(t *testing.T) {
		t.Parallel()
		f := newIssueFixture(t)
		for i := 1; i <= 101; i++ {
			f.setIssue(fakegithub.Issue{
				Number: i, Title: fmt.Sprintf("issue %d", i), State: "open",
				CreatedAt: issueStart.Add(time.Duration(i) * time.Second),
				UpdatedAt: issueStart.Add(-time.Hour),
			})
		}
		before := dbtest.Dump(t, f.m.db)
		f.server.Fail(fakegithub.Fault{Kind: "page-failure", Times: 1})
		if err := f.run(t); err == nil {
			t.Fatal("first read succeeded despite page failure")
		}
		if after := dbtest.Dump(t, f.m.db); after != before {
			t.Errorf("failed first read changed the database")
		}
		f.server.Fail(fakegithub.Fault{})
		if err := f.run(t); err != nil {
			t.Fatalf("recovery first read: %v", err)
		}
		facts := f.facts(t)
		if len(facts.Issues) != 101 {
			t.Errorf("issues after recovery = %d, want 101", len(facts.Issues))
		}
		if f.positions(t).Get(issueSinceKey) == "" || f.positions(t).Get(issueFullKey) == "" {
			t.Errorf("positions after recovery = %q / %q", f.positions(t).Get(issueSinceKey), f.positions(t).Get(issueFullKey))
		}
	})

	t.Run("incremental", func(t *testing.T) {
		t.Parallel()
		f := newIssueFixture(t)
		for i := 1; i <= 101; i++ {
			f.setIssue(fakegithub.Issue{
				Number: i, Title: fmt.Sprintf("issue %d", i), State: "open",
				CreatedAt: issueStart.Add(-time.Hour), UpdatedAt: issueStart.Add(-10 * time.Minute),
			})
		}
		if err := f.run(t); err != nil {
			t.Fatalf("first read: %v", err)
		}
		f.clock.Advance(time.Minute)
		f.setIssue(fakegithub.Issue{
			Number: 102, Title: "issue 102", State: "open",
			CreatedAt: f.clock.Now(), UpdatedAt: f.clock.Now(),
		})
		before := dbtest.Dump(t, f.m.db)
		f.server.Fail(fakegithub.Fault{Kind: "page-failure", Times: 1})
		if err := f.run(t); err == nil {
			t.Fatal("incremental read succeeded despite page failure")
		}
		if after := dbtest.Dump(t, f.m.db); after != before {
			t.Errorf("failed incremental read changed the database")
		}
		f.server.Fail(fakegithub.Fault{})
		if err := f.run(t); err != nil {
			t.Fatalf("recovery incremental read: %v", err)
		}
		facts := f.facts(t)
		if len(facts.Issues) != 102 {
			t.Errorf("issues after recovery = %d, want 102", len(facts.Issues))
		}
		if _, ok := issueByNumber(facts, 102); !ok {
			t.Error("issue 102 was not added after recovery")
		}
	})
}

// TestIssueFailEachWrite checks that every failed write in an issue part transaction rolls everything back.
func TestIssueFailEachWrite(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	f := newIssueFixture(t, snapshotFaultModule(fault))
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "one", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "two", State: "open",
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	f.advanceToFullDue(t)
	now := f.clock.Now()
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "one changed", State: "open", Labels: []string{"new"},
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: now,
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "two", State: "open", Deleted: true,
		CreatedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 3, Title: "three", State: "open",
		CreatedAt: now, UpdatedAt: now,
	})
	p := f.part(t)
	dbtest.FailEachWrite(t, f.m.db, fault, func() error {
		return runPart(t, f.m, f.id, p)
	})
	facts := f.facts(t)
	if nums := issueNumbers(facts); !reflect.DeepEqual(nums, []int{1, 3}) {
		t.Errorf("issues after FailEachWrite = %v, want [1 3]", nums)
	}
	one, _ := issueByNumber(facts, 1)
	if one.Title != "one changed" || !reflect.DeepEqual(one.StateLabels, []string{"new"}) {
		t.Errorf("issue 1 after FailEachWrite = %+v", one)
	}
	if f.positions(t).Get(issueSinceKey) == "" || f.positions(t).Get(issueFullKey) == "" {
		t.Error("positions missing after FailEachWrite")
	}
}
