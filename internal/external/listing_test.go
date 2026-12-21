package external

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var listStart = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

const (
	listProject   = "example/app"
	listIssuePath = "/repos/example/app/issues"
	listPullPath  = "/repos/example/app/pulls"
)

type listedIssue struct {
	Number    int       `json:"number"`
	UpdatedAt time.Time `json:"updated_at"`
}

type listedPull struct {
	Number    int       `json:"number"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func issueUpdated(item listedIssue) time.Time {
	return item.UpdatedAt
}

type listFixture struct {
	m      *module
	server *fakegithub.Server
	clock  *testclock.Clock
}

func newListFixture(t *testing.T) *listFixture {
	t.Helper()
	clk := testclock.New(listStart)
	server := fakegithub.New(t, clk.Now)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL()})
	if err := m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	server.SetRepo(listProject, fakegithub.Repo{})
	return &listFixture{m: m, server: server, clock: clk}
}

func addListIssues(t *testing.T, server *fakegithub.Server, updatedAt []time.Time) {
	t.Helper()
	for i, at := range updatedAt {
		number := i + 1
		server.SetIssue(listProject, fakegithub.Issue{
			Number:    number,
			Title:     fmt.Sprintf("issue %d", number),
			CreatedAt: listStart,
			UpdatedAt: at,
		})
	}
}

func addListPulls(t *testing.T, server *fakegithub.Server, createdAt []time.Time) {
	t.Helper()
	for i, at := range createdAt {
		number := i + 1
		server.SetPullRequest(listProject, fakegithub.PullRequest{
			Number:    number,
			Title:     fmt.Sprintf("pull %d", number),
			Head:      fmt.Sprintf("feature-%d", number),
			CreatedAt: at,
			UpdatedAt: at,
		})
	}
}

func secondsFrom(start time.Time, count int) []time.Time {
	times := make([]time.Time, count)
	for i := range times {
		times[i] = start.Add(time.Duration(i+1) * time.Second)
	}
	return times
}

func repeatedTime(count int, at time.Time) []time.Time {
	times := make([]time.Time, count)
	for i := range times {
		times[i] = at
	}
	return times
}

func requestQuery(t *testing.T, req fakegithub.Request) url.Values {
	t.Helper()
	query, err := url.ParseQuery(req.Query)
	if err != nil {
		t.Fatalf("parse request query %q: %v", req.Query, err)
	}
	return query
}

func checkIssueOrder(t *testing.T, items []listedIssue) {
	t.Helper()
	for i := 1; i < len(items); i++ {
		if items[i].UpdatedAt.Before(items[i-1].UpdatedAt) {
			t.Fatalf("result updated times not ascending at %d: %v after %v", i, items[i].UpdatedAt, items[i-1].UpdatedAt)
		}
	}
}

func lastIssueByNumber(items []listedIssue) map[int]listedIssue {
	last := make(map[int]listedIssue, len(items))
	for _, item := range items {
		last[item.Number] = item
	}
	return last
}

func checkAllIssuesSeen(t *testing.T, items []listedIssue, count int) map[int]listedIssue {
	t.Helper()
	last := lastIssueByNumber(items)
	if len(last) != count {
		t.Fatalf("distinct issues = %d, want %d", len(last), count)
	}
	for number := 1; number <= count; number++ {
		if _, ok := last[number]; !ok {
			t.Fatalf("issue %d is missing", number)
		}
	}
	return last
}

// TestListUpdatedUnderOnePage checks that a list shorter than one page returns
// all matching entries in update order with the required query parameters.
func TestListUpdatedUnderOnePage(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListIssues(t, f.server, secondsFrom(listStart, 3))
	query := url.Values{"state": {"all"}}

	got, err := listUpdated(t.Context(), f.m.gh, listIssuePath, query, listStart, issueUpdated)
	if err != nil {
		t.Fatalf("listUpdated: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len(result) = %d, want 3", len(got))
	}
	for i, wantNumber := range []int{1, 2, 3} {
		if got[i].Number != wantNumber {
			t.Errorf("result[%d].Number = %d, want %d", i, got[i].Number, wantNumber)
		}
	}
	checkIssueOrder(t, got)
	if query.Get("sort") != "" || query.Get("per_page") != "" {
		t.Errorf("caller query was modified: %v", query)
	}

	reqs := f.server.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	if reqs[0].Status != http.StatusOK {
		t.Errorf("request status = %d, want 200", reqs[0].Status)
	}
	q := requestQuery(t, reqs[0])
	if q.Get("sort") != "updated" || q.Get("direction") != "asc" || q.Get("per_page") != "100" {
		t.Errorf("query = %q, want sort=updated direction=asc per_page=100", reqs[0].Query)
	}
	if q.Get("since") != listStart.Format(time.RFC3339) {
		t.Errorf("since = %q, want %q", q.Get("since"), listStart.Format(time.RFC3339))
	}
	if q.Get("state") != "all" || q.Get("page") != "" {
		t.Errorf("query = %q, want state=all and no page", reqs[0].Query)
	}
}

// TestListUpdatedExactlyOnePage checks that a full single page restarts from
// its latest update time and returns the boundary entry again.
func TestListUpdatedExactlyOnePage(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListIssues(t, f.server, secondsFrom(listStart, 100))

	got, err := listUpdated(t.Context(), f.m.gh, listIssuePath, nil, listStart, issueUpdated)
	if err != nil {
		t.Fatalf("listUpdated: %v", err)
	}
	if len(got) != 101 {
		t.Fatalf("len(result) = %d, want 101", len(got))
	}
	last := checkAllIssuesSeen(t, got, 100)
	if !last[100].UpdatedAt.Equal(listStart.Add(100 * time.Second)) {
		t.Errorf("last issue updated = %v, want %v", last[100].UpdatedAt, listStart.Add(100*time.Second))
	}
	checkIssueOrder(t, got)

	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	second := requestQuery(t, reqs[1])
	wantSince := listStart.Add(100 * time.Second).Format(time.RFC3339)
	if second.Get("since") != wantSince || second.Get("page") != "" {
		t.Errorf("second request query = %q, want since=%s without page", reqs[1].Query, wantSince)
	}
}

// TestListUpdatedMultiplePagesAndConditionalRepeat checks restarting from each
// full page's latest update time and that repeating the same start gets only
// 304 answers with identical addresses.
func TestListUpdatedMultiplePagesAndConditionalRepeat(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListIssues(t, f.server, secondsFrom(listStart, 250))
	since := listStart.Add(700 * time.Millisecond)
	query := url.Values{"state": {"all"}}

	got, err := listUpdated(t.Context(), f.m.gh, listIssuePath, query, since, issueUpdated)
	if err != nil {
		t.Fatalf("listUpdated: %v", err)
	}
	if len(got) != 252 {
		t.Fatalf("len(result) = %d, want 252", len(got))
	}
	checkAllIssuesSeen(t, got, 250)
	checkIssueOrder(t, got)

	reqs := f.server.Requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	wantSinces := []time.Time{
		listStart,
		listStart.Add(100 * time.Second),
		listStart.Add(199 * time.Second),
	}
	for i, req := range reqs {
		if req.Status != http.StatusOK {
			t.Errorf("request[%d] status = %d, want 200", i, req.Status)
		}
		q := requestQuery(t, req)
		if q.Get("since") != wantSinces[i].Format(time.RFC3339) {
			t.Errorf("request[%d] since = %q, want %q", i, q.Get("since"), wantSinces[i].Format(time.RFC3339))
		}
		if q.Get("page") != "" || q.Get("sort") != "updated" || q.Get("direction") != "asc" || q.Get("per_page") != "100" {
			t.Errorf("request[%d] query = %q", i, req.Query)
		}
	}

	before := len(f.server.Requests())
	repeat, err := listUpdated(t.Context(), f.m.gh, listIssuePath, query, since, issueUpdated)
	if err != nil {
		t.Fatalf("second listUpdated: %v", err)
	}
	if !reflect.DeepEqual(repeat, got) {
		t.Errorf("second result differs from first")
	}
	repeated := f.server.Requests()[before:]
	if len(repeated) != len(reqs) {
		t.Fatalf("second requests = %d, want %d", len(repeated), len(reqs))
	}
	for i, req := range repeated {
		if req.Path != reqs[i].Path || req.Query != reqs[i].Query {
			t.Errorf("request[%d] = %s?%s, want %s?%s", i, req.Path, req.Query, reqs[i].Path, reqs[i].Query)
		}
		if req.Status != http.StatusNotModified {
			t.Errorf("request[%d] status = %d, want 304", i, req.Status)
		}
	}
}

// TestListUpdatedSameUpdatedTimePages checks that pages whose entries all
// share the start time are followed through Page.Next until exhausted.
func TestListUpdatedSameUpdatedTimePages(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	at := listStart.Add(time.Minute)
	addListIssues(t, f.server, repeatedTime(250, at))

	got, err := listUpdated(t.Context(), f.m.gh, listIssuePath, nil, at, issueUpdated)
	if err != nil {
		t.Fatalf("listUpdated: %v", err)
	}
	if len(got) != 250 {
		t.Fatalf("len(result) = %d, want 250", len(got))
	}
	checkAllIssuesSeen(t, got, 250)
	for i, item := range got {
		if item.Number != i+1 {
			t.Fatalf("result[%d].Number = %d, want %d", i, item.Number, i+1)
		}
	}

	reqs := f.server.Requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	for i, wantPage := range []string{"", "2", "3"} {
		q := requestQuery(t, reqs[i])
		if q.Get("page") != wantPage {
			t.Errorf("request[%d] page = %q, want %q", i, q.Get("page"), wantPage)
		}
		if q.Get("since") != at.Format(time.RFC3339) {
			t.Errorf("request[%d] since = %q, want %q", i, q.Get("since"), at.Format(time.RFC3339))
		}
	}
}

// TestListUpdatedLaterTimeWhilePaging checks that following Page.Next stops at
// the first page with a later update time and restarts from that time.
func TestListUpdatedLaterTimeWhilePaging(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	early := listStart
	late := listStart.Add(time.Hour)
	times := make([]time.Time, 0, 230)
	for range 150 {
		times = append(times, early)
	}
	for range 80 {
		times = append(times, late)
	}
	addListIssues(t, f.server, times)

	got, err := listUpdated(t.Context(), f.m.gh, listIssuePath, nil, early, issueUpdated)
	if err != nil {
		t.Fatalf("listUpdated: %v", err)
	}
	if len(got) != 280 {
		t.Fatalf("len(result) = %d, want 280", len(got))
	}
	checkAllIssuesSeen(t, got, 230)
	checkIssueOrder(t, got)

	reqs := f.server.Requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	if q := requestQuery(t, reqs[1]); q.Get("page") != "2" {
		t.Errorf("second request page = %q, want 2", q.Get("page"))
	}
	third := requestQuery(t, reqs[2])
	if reqs[2].Path != listIssuePath || third.Get("since") != late.Format(time.RFC3339) || third.Get("page") != "" {
		t.Errorf("third request = %s?%s, want fresh request since=%s without page", reqs[2].Path, reqs[2].Query, late.Format(time.RFC3339))
	}
}

type updateAfterResponseTransport struct {
	base       http.RoundTripper
	mu         sync.Mutex
	calls      int
	afterFirst func()
}

func (t *updateAfterResponseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if err := resp.Body.Close(); err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))

	t.mu.Lock()
	t.calls++
	call := t.calls
	t.mu.Unlock()
	if call == 1 && t.afterFirst != nil {
		t.afterFirst()
	}
	return resp, nil
}

type cachedPageTransport struct {
	base http.RoundTripper
	path string

	mu     sync.Mutex
	etag   string
	cached bool
}

func (tr *cachedPageTransport) isFirstPage(req *http.Request) bool {
	if req.URL.Path != tr.path {
		return false
	}
	page := req.URL.Query().Get("page")
	return page == "" || page == "1"
}

func (tr *cachedPageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	first := tr.isFirstPage(req)
	tr.mu.Lock()
	etag := tr.etag
	cached := tr.cached
	tr.mu.Unlock()
	if first && cached && etag != "" && req.Header.Get("If-None-Match") == etag {
		return &http.Response{
			StatusCode: http.StatusNotModified,
			Status:     "304 Not Modified",
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(nil)),
			Request:    req,
		}, nil
	}
	resp, err := tr.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if first && resp.StatusCode == http.StatusOK && resp.Header.Get("ETag") != "" {
		tr.mu.Lock()
		if tr.etag == "" {
			tr.etag = resp.Header.Get("ETag")
		}
		tr.mu.Unlock()
	}
	return resp, nil
}

func (tr *cachedPageTransport) cacheAsUnmodified() {
	tr.mu.Lock()
	tr.cached = true
	tr.mu.Unlock()
}

func testdataGH(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("testdata", "gh"))
	if err != nil {
		t.Fatalf("resolve testdata/gh: %v", err)
	}
	return path
}

// TestListUpdatedItemUpdatedWhileReading checks that an entry updated while
// the list is being read is returned with its new time and nothing is skipped.
func TestListUpdatedItemUpdatedWhileReading(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListIssues(t, f.server, secondsFrom(listStart, 150))
	newTime := listStart.Add(300 * time.Second)
	transport := &updateAfterResponseTransport{
		base: http.DefaultTransport,
		afterFirst: func() {
			f.server.SetIssue(listProject, fakegithub.Issue{
				Number:    50,
				Title:     "issue 50",
				CreatedAt: listStart,
				UpdatedAt: newTime,
			})
		},
	}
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

	got, err := listUpdated(t.Context(), client, listIssuePath, url.Values{"state": {"all"}}, listStart, issueUpdated)
	if err != nil {
		t.Fatalf("listUpdated: %v", err)
	}
	if len(got) != 152 {
		t.Fatalf("len(result) = %d, want 152", len(got))
	}
	last := checkAllIssuesSeen(t, got, 150)
	if !last[50].UpdatedAt.Equal(newTime) {
		t.Errorf("issue 50 updated = %v, want %v", last[50].UpdatedAt, newTime)
	}
	checkIssueOrder(t, got)

	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	second := requestQuery(t, reqs[1])
	wantSince := listStart.Add(100 * time.Second).Format(time.RFC3339)
	if second.Get("since") != wantSince || second.Get("page") != "" {
		t.Errorf("second query = %q, want since=%s without page", reqs[1].Query, wantSince)
	}
}

// TestListUpdatedPageFailure checks that a failure while paging returns the
// client error and no partial result.
func TestListUpdatedPageFailure(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListIssues(t, f.server, secondsFrom(listStart, 150))
	f.server.Fail(fakegithub.Fault{Kind: "page-failure", Path: listIssuePath})

	got, err := listUpdated(t.Context(), f.m.gh, listIssuePath, nil, listStart, issueUpdated)
	if err == nil {
		t.Fatal("listUpdated succeeded, want an error")
	}
	if kind, ok := github.KindOf(err); !ok || kind != github.GitHub {
		t.Errorf("error = %v, want github-error", err)
	}
	if got != nil {
		t.Errorf("result = %d entries, want nil", len(got))
	}
	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	if reqs[0].Status != http.StatusOK || reqs[1].Status != http.StatusBadGateway {
		t.Errorf("statuses = [%d, %d], want [200, 502]", reqs[0].Status, reqs[1].Status)
	}
}

// TestListUpdatedCachedFullPageProbesNextPage checks that an unchanged cached
// full page of equal times without Link reads the following page.
func TestListUpdatedCachedFullPageProbesNextPage(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	at := listStart.Add(time.Minute)
	addListIssues(t, f.server, repeatedTime(100, at))
	since := at.Add(-5 * time.Minute)
	transport := &cachedPageTransport{base: http.DefaultTransport, path: listIssuePath}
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
	query := url.Values{"state": {"all"}}

	first, err := listUpdated(t.Context(), client, listIssuePath, query, since, issueUpdated)
	if err != nil {
		t.Fatalf("first listUpdated: %v", err)
	}
	checkAllIssuesSeen(t, first, 100)
	f.server.SetIssue(listProject, fakegithub.Issue{
		Number: 101, Title: "issue 101", CreatedAt: listStart, UpdatedAt: at.Add(time.Hour),
	})
	transport.cacheAsUnmodified()
	before := len(f.server.Requests())

	got, err := listUpdated(t.Context(), client, listIssuePath, query, since, issueUpdated)
	if err != nil {
		t.Fatalf("second listUpdated: %v", err)
	}
	last := checkAllIssuesSeen(t, got, 101)
	if !last[101].UpdatedAt.Equal(at.Add(time.Hour)) {
		t.Errorf("issue 101 updated = %v, want %v", last[101].UpdatedAt, at.Add(time.Hour))
	}
	reqs := f.server.Requests()[before:]
	if len(reqs) != 1 {
		t.Fatalf("second requests = %d, want one probe", len(reqs))
	}
	probe := requestQuery(t, reqs[0])
	if reqs[0].Path != listIssuePath || probe.Get("page") != "2" || probe.Get("since") != at.Format(time.RFC3339) {
		t.Errorf("probe request = %s?%s, want page=2 since=%s", reqs[0].Path, reqs[0].Query, at.Format(time.RFC3339))
	}
	if reqs[0].Status != http.StatusOK {
		t.Errorf("probe status = %d, want 200", reqs[0].Status)
	}
}

// TestListAllPaginates checks that listAll follows Page.Next through every
// page and preserves the caller's query parameters.
func TestListAllPaginates(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListPulls(t, f.server, secondsFrom(listStart, 250))
	query := url.Values{
		"state":     {"open"},
		"per_page":  {"100"},
		"sort":      {"created"},
		"direction": {"asc"},
	}

	got, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query)
	if err != nil {
		t.Fatalf("listAll: %v", err)
	}
	if len(got) != 250 {
		t.Fatalf("len(result) = %d, want 250", len(got))
	}
	for i, item := range got {
		if item.Number != i+1 {
			t.Fatalf("result[%d].Number = %d, want %d", i, item.Number, i+1)
		}
	}
	if query.Get("page") != "" {
		t.Errorf("caller query gained page: %v", query)
	}

	reqs := f.server.Requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	for i, wantPage := range []string{"", "2", "3"} {
		q := requestQuery(t, reqs[i])
		if q.Get("page") != wantPage || q.Get("per_page") != "100" || q.Get("state") != "open" ||
			q.Get("sort") != "created" || q.Get("direction") != "asc" {
			t.Errorf("request[%d] query = %q, want page=%q and original parameters", i, reqs[i].Query, wantPage)
		}
		if reqs[i].Status != http.StatusOK {
			t.Errorf("request[%d] status = %d, want 200", i, reqs[i].Status)
		}
	}
}

// TestListAllCachedFullPageProbesNextPage checks that a cached full page with
// no Next requests the following page and stops at the empty page.
func TestListAllCachedFullPageProbesNextPage(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListPulls(t, f.server, secondsFrom(listStart, 100))
	query := url.Values{
		"state":    {"open"},
		"per_page": {"100"},
	}

	first, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query)
	if err != nil {
		t.Fatalf("first listAll: %v", err)
	}
	if len(first) != 100 {
		t.Fatalf("first len(result) = %d, want 100", len(first))
	}
	before := len(f.server.Requests())
	second, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query)
	if err != nil {
		t.Fatalf("second listAll: %v", err)
	}
	if !reflect.DeepEqual(second, first) {
		t.Errorf("second result differs from first")
	}

	reqs := f.server.Requests()[before:]
	if len(reqs) != 2 {
		t.Fatalf("second requests = %d, want 2", len(reqs))
	}
	if reqs[0].Status != http.StatusNotModified {
		t.Errorf("first repeated request status = %d, want 304", reqs[0].Status)
	}
	probe := requestQuery(t, reqs[1])
	if reqs[1].Path != listPullPath || probe.Get("page") != "2" || probe.Get("per_page") != "100" || probe.Get("state") != "open" {
		t.Errorf("probe request = %s?%s, want page=2 with original parameters", reqs[1].Path, reqs[1].Query)
	}
	if reqs[1].Status != http.StatusOK {
		t.Errorf("probe status = %d, want 200", reqs[1].Status)
	}
}

// TestListAllCachedLastPageProbesNextPage checks the same probe after a cached
// Page.Next link leads to a cached full last page without Next.
func TestListAllCachedLastPageProbesNextPage(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListPulls(t, f.server, secondsFrom(listStart, 200))
	query := url.Values{
		"state":    {"open"},
		"per_page": {"100"},
	}

	first, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query)
	if err != nil {
		t.Fatalf("first listAll: %v", err)
	}
	if len(first) != 200 {
		t.Fatalf("first len(result) = %d, want 200", len(first))
	}
	before := len(f.server.Requests())
	second, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query)
	if err != nil {
		t.Fatalf("second listAll: %v", err)
	}
	if !reflect.DeepEqual(second, first) {
		t.Errorf("second result differs from first")
	}

	reqs := f.server.Requests()[before:]
	if len(reqs) != 3 {
		t.Fatalf("second requests = %d, want 3", len(reqs))
	}
	if reqs[0].Status != http.StatusNotModified || reqs[1].Status != http.StatusNotModified {
		t.Errorf("repeated statuses = [%d, %d], want [304, 304]", reqs[0].Status, reqs[1].Status)
	}
	if q := requestQuery(t, reqs[1]); q.Get("page") != "2" {
		t.Errorf("second request page = %q, want 2", q.Get("page"))
	}
	probe := requestQuery(t, reqs[2])
	if reqs[2].Path != listPullPath || probe.Get("page") != "3" || probe.Get("per_page") != "100" || probe.Get("state") != "open" {
		t.Errorf("probe request = %s?%s, want page=3 with original parameters", reqs[2].Path, reqs[2].Query)
	}
	if reqs[2].Status != http.StatusOK {
		t.Errorf("probe status = %d, want 200", reqs[2].Status)
	}
}

// TestListAllCachedFullPageReadsNewEntry checks that a cached full page
// answered 304 without Link probes and keeps the new entry on the next page.
func TestListAllCachedFullPageReadsNewEntry(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListPulls(t, f.server, secondsFrom(listStart, 100))
	query := url.Values{
		"state":     {"open"},
		"per_page":  {"100"},
		"sort":      {"created"},
		"direction": {"asc"},
	}
	transport := &cachedPageTransport{base: http.DefaultTransport, path: listPullPath}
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

	first, err := listAll[listedPull](t.Context(), client, listPullPath, query)
	if err != nil {
		t.Fatalf("first listAll: %v", err)
	}
	if len(first) != 100 {
		t.Fatalf("first len(result) = %d, want 100", len(first))
	}
	addedAt := listStart.Add(101 * time.Second)
	f.server.SetPullRequest(listProject, fakegithub.PullRequest{
		Number: 101, Title: "pull 101", Head: "feature-101",
		CreatedAt: addedAt, UpdatedAt: addedAt,
	})
	transport.cacheAsUnmodified()
	before := len(f.server.Requests())

	second, err := listAll[listedPull](t.Context(), client, listPullPath, query)
	if err != nil {
		t.Fatalf("second listAll: %v", err)
	}
	if len(second) != 101 {
		t.Fatalf("second len(result) = %d, want 101", len(second))
	}
	for i, item := range second {
		if item.Number != i+1 {
			t.Fatalf("second[%d].Number = %d, want %d", i, item.Number, i+1)
		}
	}
	reqs := f.server.Requests()[before:]
	if len(reqs) != 1 {
		t.Fatalf("second requests = %d, want one probe", len(reqs))
	}
	probe := requestQuery(t, reqs[0])
	if reqs[0].Path != listPullPath || probe.Get("page") != "2" || probe.Get("sort") != "created" {
		t.Errorf("probe request = %s?%s, want page=2 with original parameters", reqs[0].Path, reqs[0].Query)
	}
	if reqs[0].Status != http.StatusOK {
		t.Errorf("probe status = %d, want 200", reqs[0].Status)
	}
}

// TestListAllPageFailure checks that a failure on a later page returns the
// client error without a partial result, including after cached pages.
func TestListAllPageFailure(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListPulls(t, f.server, secondsFrom(listStart, 150))
	query := url.Values{
		"state":    {"open"},
		"per_page": {"100"},
	}
	if _, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query); err != nil {
		t.Fatalf("first listAll: %v", err)
	}
	before := len(f.server.Requests())
	f.server.Fail(fakegithub.Fault{Kind: "page-failure", Path: listPullPath})

	got, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query)
	if err == nil {
		t.Fatal("listAll succeeded, want an error")
	}
	if kind, ok := github.KindOf(err); !ok || kind != github.GitHub {
		t.Errorf("error = %v, want github-error", err)
	}
	if got != nil {
		t.Errorf("result = %d entries, want nil", len(got))
	}
	reqs := f.server.Requests()[before:]
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	if reqs[0].Status != http.StatusNotModified || reqs[1].Status != http.StatusBadGateway {
		t.Errorf("statuses = [%d, %d], want [304, 502]", reqs[0].Status, reqs[1].Status)
	}
}

type listTransportRequest struct {
	url         string
	ifNoneMatch string
}

type listResponseTransport struct {
	mu       sync.Mutex
	requests []listTransportRequest
	etag     string
	body     []byte
	link     string
	cached   bool
}

func (tr *listResponseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr.mu.Lock()
	tr.requests = append(tr.requests, listTransportRequest{
		url:         req.URL.String(),
		ifNoneMatch: req.Header.Get("If-None-Match"),
	})
	cached := tr.cached && tr.etag != "" && req.Header.Get("If-None-Match") == tr.etag
	etag := tr.etag
	body := tr.body
	link := tr.link
	tr.mu.Unlock()
	if cached {
		return &http.Response{
			StatusCode: http.StatusNotModified,
			Status:     "304 Not Modified",
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(nil)),
			Request:    req,
		}, nil
	}
	header := http.Header{"Content-Type": {"application/json"}}
	if etag != "" {
		header.Set("ETag", etag)
	}
	if link != "" {
		header.Set("Link", link)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     header,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}, nil
}

func (tr *listResponseTransport) snapshot() []listTransportRequest {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]listTransportRequest(nil), tr.requests...)
}

func newListTestCore(t *testing.T, transport http.RoundTripper) *github.Core {
	t.Helper()
	core := newTestGitHubCore(t, Options{
		GitHubAPI: "http://127.0.0.1:1",
		GH:        testdataGH(t),
		Clock:     testclock.New(listStart),
	}, func(cfg *github.CoreConfig) {
		cfg.HTTPClient = &http.Client{Transport: transport}
	})
	if err := core.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	return core
}

// TestListUpdatedConditionalDecode checks that a repeated list read sends the
// cached ETag and decodes the 304 cached body into the same entries.
func TestListUpdatedConditionalDecode(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	addListIssues(t, f.server, secondsFrom(listStart, 3))
	query := url.Values{"state": {"all"}}

	first, err := listUpdated(t.Context(), f.m.gh, listIssuePath, query, listStart, issueUpdated)
	if err != nil {
		t.Fatalf("first listUpdated: %v", err)
	}
	if len(first) != 3 {
		t.Fatalf("first len(result) = %d, want 3", len(first))
	}
	before := len(f.server.Requests())
	second, err := listUpdated(t.Context(), f.m.gh, listIssuePath, query, listStart, issueUpdated)
	if err != nil {
		t.Fatalf("second listUpdated: %v", err)
	}
	if !reflect.DeepEqual(second, first) {
		t.Errorf("second result = %+v, want cached %+v", second, first)
	}
	reqs := f.server.Requests()[before:]
	if len(reqs) != 1 {
		t.Fatalf("second requests = %d, want 1", len(reqs))
	}
	if reqs[0].Status != http.StatusNotModified {
		t.Errorf("second status = %d, want 304", reqs[0].Status)
	}
	if reqs[0].Header.Get("If-None-Match") == "" {
		t.Error("second request has no If-None-Match header")
	}
	checkAllIssuesSeen(t, second, 3)
	checkIssueOrder(t, second)
}

// TestListUpdatedCursorQueryStopsProbe checks that a cached full page with a
// cursor query stops without probing a numeric next page, while decoding the
// cached body from the conditional 304 response.
func TestListUpdatedCursorQueryStopsProbe(t *testing.T) {
	t.Parallel()
	at := listStart.Add(time.Minute)
	items := make([]listedIssue, listPageSize)
	for i := range items {
		items[i] = listedIssue{Number: i + 1, UpdatedAt: at}
	}
	body, err := json.Marshal(items)
	if err != nil {
		t.Fatalf("marshal list body: %v", err)
	}
	const etag = `"cursor-page-etag"`
	transport := &listResponseTransport{etag: etag, body: body, cached: true}
	core := newListTestCore(t, transport)
	query := url.Values{"after": {"cursor-1"}}

	first, err := listUpdated(t.Context(), core, listIssuePath, query, at, issueUpdated)
	if err != nil {
		t.Fatalf("first listUpdated: %v", err)
	}
	if len(first) != listPageSize {
		t.Fatalf("first len(result) = %d, want %d", len(first), listPageSize)
	}
	second, err := listUpdated(t.Context(), core, listIssuePath, query, at, issueUpdated)
	if err != nil {
		t.Fatalf("second listUpdated: %v", err)
	}
	if !reflect.DeepEqual(second, first) {
		t.Error("second result differs from first after cached 304 decode")
	}
	reqs := transport.snapshot()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2 (cursor query must not probe page 2)", len(reqs))
	}
	if reqs[1].ifNoneMatch != etag {
		t.Errorf("second If-None-Match = %q, want %q", reqs[1].ifNoneMatch, etag)
	}
	for i, raw := range []string{reqs[0].url, reqs[1].url} {
		u, parseErr := url.Parse(raw)
		if parseErr != nil {
			t.Fatalf("parse request %d URL %q: %v", i, raw, parseErr)
		}
		q := u.Query()
		if q.Get("after") != "cursor-1" || q.Get("page") != "" {
			t.Errorf("request[%d] query = %q, want after=cursor-1 and no page", i, u.RawQuery)
		}
		if q.Get("per_page") != "100" || q.Get("sort") != "updated" || q.Get("direction") != "asc" {
			t.Errorf("request[%d] query = %q, want page parameters", i, u.RawQuery)
		}
		if q.Get("since") != at.Format(time.RFC3339) {
			t.Errorf("request[%d] since = %q, want %q", i, q.Get("since"), at.Format(time.RFC3339))
		}
	}
}

// TestListAllRejectsCrossOriginLink checks that a next link on another origin
// fails without requesting that host.
func TestListAllRejectsCrossOriginLink(t *testing.T) {
	t.Parallel()
	transport := &listResponseTransport{
		body: []byte(`[{"number":1,"created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"}]`),
		link: `<https://evil.example/repos/example/app/pulls?page=2>; rel="next"`,
	}
	core := newListTestCore(t, transport)
	got, err := listAll[listedPull](t.Context(), core, listPullPath, url.Values{"state": {"open"}, "per_page": {"100"}})
	if err == nil {
		t.Fatal("listAll succeeded, want cross-origin Link error")
	}
	if got != nil {
		t.Errorf("result = %d entries, want nil", len(got))
	}
	if kind, ok := github.KindOf(err); !ok || kind != github.GitHub {
		t.Errorf("error = %v, want github-error", err)
	}
	if !strings.Contains(err.Error(), "cross-origin Link") {
		t.Errorf("error = %q, want cross-origin Link", err)
	}
	if reqs := transport.snapshot(); len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
}

// TestListHelpersCursorAndFollowingPage checks cursor query detection, next-page
// request construction and page number parsing.
func TestListHelpersCursorAndFollowingPage(t *testing.T) {
	t.Parallel()
	cursorCases := []struct {
		name  string
		path  string
		query url.Values
		want  bool
	}{
		{name: "relative after", path: listIssuePath, query: url.Values{"after": {"c1"}}, want: true},
		{name: "relative before", path: listIssuePath, query: url.Values{"before": {"c1"}}, want: true},
		{name: "relative page", path: listIssuePath, query: url.Values{"page": {"2"}}, want: false},
		{name: "relative nil query", path: listIssuePath, want: false},
		{name: "absolute after", path: "https://api.github.com" + listIssuePath + "?after=c1", want: true},
		{name: "absolute page", path: "https://api.github.com" + listIssuePath + "?page=2", want: false},
	}
	for _, tc := range cursorCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasCursorQuery(tc.path, tc.query); got != tc.want {
				t.Errorf("hasCursorQuery(%q, %v) = %v, want %v", tc.path, tc.query, got, tc.want)
			}
		})
	}

	path, query, ok := followingPageRequest(listIssuePath, url.Values{"page": {"2"}, "state": {"all"}})
	if !ok || path != listIssuePath || !reflect.DeepEqual(query, url.Values{"page": {"3"}, "state": {"all"}}) {
		t.Errorf("followingPageRequest(relative) = (%q, %v, %v)", path, query, ok)
	}
	const absolute = "https://api.github.com" + listIssuePath + "?page=2&state=all"
	path, query, ok = followingPageRequest(absolute, nil)
	wantAbsolute := "https://api.github.com" + listIssuePath + "?page=3&state=all"
	if !ok || query != nil || path != wantAbsolute {
		t.Errorf("followingPageRequest(absolute) = (%q, %v, %v), want %q", path, query, ok, wantAbsolute)
	}
	if _, _, ok := followingPageRequest("://bad", nil); ok {
		t.Error("followingPageRequest(invalid URL) ok = true, want false")
	}
	for raw, want := range map[string]int{"": 1, "0": 1, "bad": 1, "2": 2} {
		if got := pageNumber(url.Values{"page": {raw}}); got != want {
			t.Errorf("pageNumber(%q) = %d, want %d", raw, got, want)
		}
	}
}
