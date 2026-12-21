package external

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var pullStart = time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)

const (
	pullProject = "acme/app"
	pullAPIPath = "/repos/acme/app/pulls"
)

type pullTestFixture struct {
	m      *module
	server *fakegithub.Server
	clock  *testclock.Clock
	id     ProjectID
	part   part
}

func newPullTestFixture(t *testing.T) *pullTestFixture {
	t.Helper()
	clk := testclock.New(pullStart)
	server := fakegithub.New(t, clk.Now)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL()})
	m.registerPulls()
	if len(m.parts) != 1 || m.parts[0].name != "pulls" || m.parts[0].source != SourceGitHub || m.parts[0].read == nil {
		t.Fatalf("registerPulls parts = %+v, want one github pulls part with read", m.parts)
	}
	server.SetRepo(pullProject, fakegithub.Repo{})
	id := addProject(t, m, Project{
		Name: pullProject, Target: "main", Baseline: "base", RegisteredAt: pullStart,
	}, "")
	return &pullTestFixture{m: m, server: server, clock: clk, id: id, part: m.parts[0]}
}

func (f *pullTestFixture) run(t *testing.T) error {
	t.Helper()
	return runPart(t, f.m, f.id, f.part)
}

func (f *pullTestFixture) mustRun(t *testing.T) {
	t.Helper()
	if err := f.run(t); err != nil {
		t.Fatalf("run pulls part: %v", err)
	}
}

func (f *pullTestFixture) pulls(t *testing.T) []PullRequest {
	t.Helper()
	facts, err := f.m.Facts(f.m.db, f.id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	return facts.PullRequests
}

func checkPullRequest(t *testing.T, req fakegithub.Request, wantPage string) {
	t.Helper()
	if req.Method != http.MethodGet || req.Path != pullAPIPath {
		t.Errorf("request = %s %s, want GET %s", req.Method, req.Path, pullAPIPath)
	}
	q := requestQuery(t, req)
	if q.Get("state") != "open" || q.Get("sort") != "created" || q.Get("direction") != "desc" ||
		q.Get("per_page") != "100" || q.Get("page") != wantPage {
		t.Errorf("query = %q, want state=open sort=created direction=desc per_page=100 page=%q", req.Query, wantPage)
	}
}

// TestPullLifecycle checks that open pull requests are added, updated, removed
// when closed, and reappear with a new AppearedAt when reopened.
func TestPullLifecycle(t *testing.T) {
	t.Parallel()
	f := newPullTestFixture(t)
	openedOne := pullStart.Add(-3 * time.Hour)
	openedTwo := pullStart.Add(-2 * time.Hour)
	openedThree := pullStart.Add(-90 * time.Minute)
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 1, Title: "one", Head: "feature-one", HeadSHA: "c1", State: "open", CreatedAt: openedOne,
	})
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 2, Title: "two", Head: "feature-two", HeadSHA: "c2", State: "open", CreatedAt: openedTwo,
	})

	firstAt := f.clock.Now()
	f.mustRun(t)
	want := []PullRequest{
		{Number: 1, Title: "one", Branch: "feature-one", Commit: "c1", OpenedAt: openedOne, AppearedAt: firstAt},
		{Number: 2, Title: "two", Branch: "feature-two", Commit: "c2", OpenedAt: openedTwo, AppearedAt: firstAt},
	}
	if got := f.pulls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("pulls after first read = %+v, want %+v", got, want)
	}
	reqs := f.server.Requests()
	if len(reqs) != 1 || reqs[0].Status != http.StatusOK {
		t.Fatalf("first requests = %+v, want one 200", reqs)
	}
	checkPullRequest(t, reqs[0], "")

	f.clock.Advance(10 * time.Minute)
	secondAt := f.clock.Now()
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 1, Title: "one updated", Head: "feature-one-renamed", HeadSHA: "c1b", State: "open", CreatedAt: openedOne,
	})
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 3, Title: "three", Head: "feature-three", HeadSHA: "c3", State: "open", CreatedAt: openedThree,
	})
	f.mustRun(t)
	want = []PullRequest{
		{Number: 1, Title: "one updated", Branch: "feature-one-renamed", Commit: "c1b", OpenedAt: openedOne, AppearedAt: firstAt},
		{Number: 2, Title: "two", Branch: "feature-two", Commit: "c2", OpenedAt: openedTwo, AppearedAt: firstAt},
		{Number: 3, Title: "three", Branch: "feature-three", Commit: "c3", OpenedAt: openedThree, AppearedAt: secondAt},
	}
	if got := f.pulls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("pulls after update = %+v, want %+v", got, want)
	}
	reqs = f.server.Requests()
	if len(reqs) != 2 || reqs[1].Status != http.StatusOK {
		t.Fatalf("requests after update = %+v, want second 200", reqs)
	}
	checkPullRequest(t, reqs[1], "")

	f.clock.Advance(10 * time.Minute)
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 2, Title: "two", Head: "feature-two", HeadSHA: "c2", State: "closed", CreatedAt: openedTwo,
	})
	f.mustRun(t)
	want = []PullRequest{
		{Number: 1, Title: "one updated", Branch: "feature-one-renamed", Commit: "c1b", OpenedAt: openedOne, AppearedAt: firstAt},
		{Number: 3, Title: "three", Branch: "feature-three", Commit: "c3", OpenedAt: openedThree, AppearedAt: secondAt},
	}
	if got := f.pulls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("pulls after close = %+v, want %+v", got, want)
	}
	reqs = f.server.Requests()
	if len(reqs) != 3 || reqs[2].Status != http.StatusOK {
		t.Fatalf("requests after close = %+v, want third 200", reqs)
	}
	checkPullRequest(t, reqs[2], "")

	f.clock.Advance(10 * time.Minute)
	fourthAt := f.clock.Now()
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 2, Title: "two reopened", Head: "feature-two-new", HeadSHA: "c2b", State: "open", CreatedAt: openedTwo,
	})
	f.mustRun(t)
	want = []PullRequest{
		{Number: 1, Title: "one updated", Branch: "feature-one-renamed", Commit: "c1b", OpenedAt: openedOne, AppearedAt: firstAt},
		{Number: 2, Title: "two reopened", Branch: "feature-two-new", Commit: "c2b", OpenedAt: openedTwo, AppearedAt: fourthAt},
		{Number: 3, Title: "three", Branch: "feature-three", Commit: "c3", OpenedAt: openedThree, AppearedAt: secondAt},
	}
	if got := f.pulls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("pulls after reopen = %+v, want %+v", got, want)
	}
	reqs = f.server.Requests()
	if len(reqs) != 4 || reqs[3].Status != http.StatusOK {
		t.Fatalf("requests after reopen = %+v, want fourth 200", reqs)
	}
	checkPullRequest(t, reqs[3], "")
}

// TestPullBranchOrigins checks the branch spelling for pull requests from this
// repository, another existing repository and a deleted head repository.
func TestPullBranchOrigins(t *testing.T) {
	t.Parallel()
	f := newPullTestFixture(t)
	f.server.SetRepo("fork/app", fakegithub.Repo{})
	opened := pullStart.Add(-time.Hour)
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 1, Title: "same repo", Head: "feature", HeadSHA: "s1", CreatedAt: opened,
	})
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 2, Title: "forked", Head: "fork:feature", HeadSHA: "s2", CreatedAt: opened,
	})
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 3, Title: "deleted head", Head: "gone:feature", HeadSHA: "s3", CreatedAt: opened,
	})

	at := f.clock.Now()
	f.mustRun(t)
	want := []PullRequest{
		{Number: 1, Title: "same repo", Branch: "feature", Commit: "s1", OpenedAt: opened, AppearedAt: at},
		{Number: 2, Title: "forked", Branch: "fork:feature", Commit: "s2", OpenedAt: opened, AppearedAt: at},
		{Number: 3, Title: "deleted head", Branch: "gone:feature", Commit: "s3", OpenedAt: opened, AppearedAt: at},
	}
	if got := f.pulls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("pulls = %+v, want %+v", got, want)
	}
}

// TestPullSameOwnerForkFromConstructedJSON checks that a fork under the same
// owner is classified by repository ID rather than the label owner.
func TestPullSameOwnerForkFromConstructedJSON(t *testing.T) {
	t.Parallel()

	const raw = `{
		"number": 7,
		"title": "same owner fork",
		"created_at": "2026-05-06T06:08:09Z",
		"head": {"label": "acme:topic", "ref": "topic", "sha": "sha7",
			"repo": {"id": 2, "full_name": "acme/fork"}},
		"base": {"repo": {"id": 1, "full_name": "acme/app"}}
	}`
	var pull githubPull
	if err := json.Unmarshal([]byte(raw), &pull); err != nil {
		t.Fatalf("decode pull: %v", err)
	}
	got := pullFromResponse(pull)
	if got.Branch != "acme:topic" {
		t.Errorf("Branch = %q, want acme:topic", got.Branch)
	}
}

// TestPullRenamedRepository checks that same-repository and forked branches are
// classified by repository ID after the base repository is renamed.
func TestPullRenamedRepository(t *testing.T) {
	t.Parallel()
	f := newPullTestFixture(t)
	opened := pullStart.Add(-time.Hour)
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 1, Title: "same repo", Head: "topic", HeadSHA: "sha1", CreatedAt: opened,
	})
	f.server.Rename(pullProject, "acme/renamed")
	f.server.SetRepo("fork/renamed", fakegithub.Repo{})
	f.server.SetPullRequest("acme/renamed", fakegithub.PullRequest{
		Number: 2, Title: "fork repo", Head: "fork:topic", HeadSHA: "sha2", CreatedAt: opened.Add(time.Minute),
	})

	at := f.clock.Now()
	f.mustRun(t)
	want := []PullRequest{
		{Number: 1, Title: "same repo", Branch: "topic", Commit: "sha1", OpenedAt: opened, AppearedAt: at},
		{Number: 2, Title: "fork repo", Branch: "fork:topic", Commit: "sha2", OpenedAt: opened.Add(time.Minute), AppearedAt: at},
	}
	if got := f.pulls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("pulls = %+v, want %+v", got, want)
	}
	for _, req := range f.server.Requests() {
		if req.Method != http.MethodGet || !req.Modelled {
			t.Errorf("request = %+v, want modelled GET", req)
		}
	}
}

// TestPullPagination checks that reading follows pages of 100 open pull requests.
func TestPullPagination(t *testing.T) {
	t.Parallel()
	f := newPullTestFixture(t)
	want := make([]PullRequest, 0, 101)
	for n := 1; n <= 101; n++ {
		created := pullStart.Add(-time.Duration(102-n) * time.Minute)
		f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
			Number: n, Title: fmt.Sprintf("pull %d", n), Head: fmt.Sprintf("branch-%d", n),
			HeadSHA: fmt.Sprintf("sha-%d", n), State: "open", CreatedAt: created,
		})
		want = append(want, PullRequest{
			Number: n, Title: fmt.Sprintf("pull %d", n), Branch: fmt.Sprintf("branch-%d", n),
			Commit: fmt.Sprintf("sha-%d", n), OpenedAt: created, AppearedAt: pullStart,
		})
	}

	f.mustRun(t)
	if got := f.pulls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("pulls = %d entries, want %+v", len(got), want)
	}
	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	checkPullRequest(t, reqs[0], "")
	checkPullRequest(t, reqs[1], "2")
	if reqs[0].Status != http.StatusOK || reqs[1].Status != http.StatusOK {
		t.Errorf("statuses = [%d, %d], want [200, 200]", reqs[0].Status, reqs[1].Status)
	}
}

// TestPullReadFailureKeepsSnapshot checks that a failed read returns the
// client error and leaves the snapshot and database unchanged.
func TestPullReadFailureKeepsSnapshot(t *testing.T) {
	t.Parallel()
	f := newPullTestFixture(t)
	opened := pullStart.Add(-time.Hour)
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 1, Title: "one", Head: "feature", HeadSHA: "c1", State: "open", CreatedAt: opened,
	})
	f.mustRun(t)
	before := f.pulls(t)
	dumpBefore := dbtest.Dump(t, f.m.db)

	f.clock.Advance(10 * time.Minute)
	failureAt := f.clock.Now()
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 1, Title: "changed", Head: "changed-branch", HeadSHA: "c1b", State: "open", CreatedAt: opened,
	})
	f.server.SetPullRequest(pullProject, fakegithub.PullRequest{
		Number: 2, Title: "two", Head: "two-branch", HeadSHA: "c2", State: "open", CreatedAt: opened,
	})
	f.server.Fail(fakegithub.Fault{Kind: "server-error", Path: pullAPIPath, Times: 1})

	err := f.run(t)
	if err == nil {
		t.Fatal("run succeeded, want an error")
	}
	if kind, ok := rest.KindOf(err); !ok || kind != rest.GitHub {
		t.Errorf("error = %v, want github-error", err)
	}
	var readErr *readError
	if !errors.As(err, &readErr) || readErr.What != "PR" {
		t.Errorf("error = %v, want readError for PR", err)
	}
	if got := f.pulls(t); !reflect.DeepEqual(got, before) {
		t.Errorf("pulls after failure = %+v, want %+v", got, before)
	}
	if got := dbtest.Dump(t, f.m.db); got != dumpBefore {
		t.Errorf("failed read changed the database")
	}
	reqs := f.server.Requests()
	if len(reqs) != 2 || reqs[1].Status != http.StatusBadGateway || reqs[1].Path != pullAPIPath {
		t.Fatalf("requests = %+v, want second 502 to %s", reqs, pullAPIPath)
	}

	f.server.Fail(fakegithub.Fault{})
	f.mustRun(t)
	want := []PullRequest{
		{Number: 1, Title: "changed", Branch: "changed-branch", Commit: "c1b", OpenedAt: opened, AppearedAt: before[0].AppearedAt},
		{Number: 2, Title: "two", Branch: "two-branch", Commit: "c2", OpenedAt: opened, AppearedAt: failureAt},
	}
	if got := f.pulls(t); !reflect.DeepEqual(got, want) {
		t.Errorf("pulls after recovery = %+v, want %+v", got, want)
	}
}

// TestPullPartRegistration checks that registerPulls adds one GitHub pulls part.
func TestPullPartRegistration(t *testing.T) {
	t.Parallel()
	m := newModule(Options{Clock: testclock.New(pullStart)}, nil)
	m.registerPulls()
	if len(m.parts) != 1 {
		t.Fatalf("parts = %+v, want one", m.parts)
	}
	got := m.parts[0]
	if got.source != SourceGitHub || got.name != "pulls" || got.read == nil {
		t.Errorf("part = %+v, want github pulls part with read", got)
	}
}
