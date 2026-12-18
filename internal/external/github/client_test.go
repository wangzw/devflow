package github

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const clientTestToken = "client-test-token"

func clientTestStart() time.Time {
	return time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
}

func clientTestNew(t *testing.T, o Options, token string) *Client {
	t.Helper()
	if o.Clock == nil {
		o.Clock = testclock.New(clientTestStart())
	}
	c, err := New(o)
	if err != nil {
		t.Fatalf("New(%+v): %v", o, err)
	}
	if token != "" {
		c.creds.mu.Lock()
		c.creds.tok = token
		c.creds.mu.Unlock()
	}
	return c
}

type clientTestRecordedRequest struct {
	Method        string
	Host          string
	Path          string
	Authorization string
}

type clientTestRecordingTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	reqs []clientTestRecordedRequest
}

func clientTestHTTP(t *testing.T) (*clientTestRecordingTransport, *http.Client) {
	t.Helper()
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	rt := &clientTestRecordingTransport{base: base}
	return rt, &http.Client{Transport: rt}
}

func (rt *clientTestRecordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.reqs = append(rt.reqs, clientTestRecordedRequest{
		Method:        req.Method,
		Host:          req.URL.Host,
		Path:          req.URL.Path,
		Authorization: req.Header.Get("Authorization"),
	})
	rt.mu.Unlock()
	return rt.base.RoundTrip(req)
}

func (rt *clientTestRecordingTransport) Requests() []clientTestRecordedRequest {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]clientTestRecordedRequest(nil), rt.reqs...)
}

func (rt *clientTestRecordingTransport) CloseIdleConnections() {
	if closer, ok := rt.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

type clientTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (f clientTestRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type clientTestErrorBody struct {
	data []byte
	sent bool
}

func (r *clientTestErrorBody) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, r.data), nil
	}
	return 0, io.ErrUnexpectedEOF
}

func (r *clientTestErrorBody) Close() error { return nil }

func clientTestWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func clientTestWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func clientTestLogRecords(t *testing.T, buf *credentialsBuffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	dec := json.NewDecoder(strings.NewReader(buf.String()))
	for {
		var rec map[string]any
		err := dec.Decode(&rec)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode log record: %v (log %s)", err, buf.String())
		}
		records = append(records, rec)
	}
	return records
}

func clientTestLevelRecords(records []map[string]any, level string) []map[string]any {
	var out []map[string]any
	for _, rec := range records {
		if rec["level"] == level {
			out = append(out, rec)
		}
	}
	return out
}

func clientTestFindReadLog(t *testing.T, records []map[string]any, level, path string, status int) map[string]any {
	t.Helper()
	for _, rec := range records {
		if rec["level"] != level || rec["path"] != path {
			continue
		}
		if got, ok := rec["status"].(float64); ok && int(got) == status {
			return rec
		}
	}
	t.Fatalf("no %s log for %s with status %d in %v", level, path, status, records)
	return nil
}

func clientTestAssertReadLog(t *testing.T, rec map[string]any, host, path string) {
	t.Helper()
	if rec["method"] != http.MethodGet {
		t.Errorf("log method = %v, want GET", rec["method"])
	}
	if rec["host"] != host {
		t.Errorf("log host = %v, want %s", rec["host"], host)
	}
	if rec["path"] != path {
		t.Errorf("log path = %v, want %s", rec["path"], path)
	}
	if _, ok := rec["duration"]; !ok {
		t.Errorf("log record lacks duration: %v", rec)
	}
}

func clientTestPauseWarn(records []map[string]any) []map[string]any {
	var out []map[string]any
	for _, rec := range records {
		if rec["level"] != "WARN" {
			continue
		}
		if _, ok := rec["until"]; ok {
			out = append(out, rec)
		}
	}
	return out
}

func clientTestHost(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse URL %q: %v", rawURL, err)
	}
	return u.Host
}

// TestClientPagination checks following Link next addresses to read every page, resolving relative links, returning no Next on the last page, and omitting query parameters from logs.
func TestClientPagination(t *testing.T) {
	t.Parallel()

	items := map[int][]string{
		1: {"p1a", "p1b"},
		2: {"p2a", "p2b"},
		3: {"p3a", "p3b"},
		4: {"p4a"},
	}
	var (
		mu          sync.Mutex
		queries     []string
		headerErrs  []string
		totalPages  = len(items)
		headerNames = map[string]string{
			"Accept":               githubAccept,
			"X-GitHub-Api-Version": githubAPIVersion,
			"User-Agent":           defaultUserAgent,
		}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path != "/api/v3/repos/acme/repo/items" {
			http.NotFound(w, r)
			return
		}
		for name, want := range headerNames {
			if got := r.Header.Get(name); got != want {
				mu.Lock()
				headerErrs = append(headerErrs, fmt.Sprintf("%s = %q, want %q", name, got, want))
				mu.Unlock()
			}
		}
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil || page == 0 {
			page = 1
		}
		body, err := json.Marshal(items[page])
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		link := func(rel string, p int) string {
			return fmt.Sprintf("</api/v3/repos/acme/repo/items?per_page=2&page=%d>; rel=%q", p, rel)
		}
		switch page {
		case 1:
			w.Header().Set("Link", link("next", 2)+", "+link("last", totalPages))
		case 2:
			w.Header().Set("Link", link("next", 3)+", "+link("prev", 1))
		case 3:
			w.Header().Set("Link", link("next", 4)+", "+link("prev", 2))
		case 4:
			w.Header().Set("Link", link("prev", 3)+", "+link("first", 1))
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	clk := testclock.New(clientTestStart())
	rt, hc := clientTestHTTP(t)
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL + "/api/v3/", HTTP: hc, Clock: clk}, clientTestToken)

	current := "/repos/acme/repo/items"
	query := url.Values{"per_page": {"2"}}
	var all []string
	pages := 0
	for {
		page, err := c.Get(ctx, current, query)
		if err != nil {
			t.Fatalf("Get page %d: %v", pages+1, err)
		}
		if !page.Modified {
			t.Errorf("page %d Modified = false, want true", pages+1)
		}
		var batch []string
		if decodeErr := json.Unmarshal(page.Body, &batch); decodeErr != nil {
			t.Fatalf("decode page %d body: %v", pages+1, decodeErr)
		}
		all = append(all, batch...)
		pages++
		if page.Next == "" {
			break
		}
		next, err := url.Parse(page.Next)
		if err != nil {
			t.Fatalf("parse Next %q: %v", page.Next, err)
		}
		if next.Scheme != "http" || next.Host != clientTestHost(t, srv.URL) {
			t.Errorf("Next = %q, want absolute URL on %s", page.Next, srv.URL)
		}
		if next.Path != "/api/v3/repos/acme/repo/items" {
			t.Errorf("Next path = %q, want API prefix", next.Path)
		}
		current = page.Next
		query = nil
		if pages > totalPages {
			t.Fatal("pagination did not end")
		}
	}

	if pages != totalPages {
		t.Errorf("pages = %d, want %d", pages, totalPages)
	}
	var wantAll []string
	for i := 1; i <= totalPages; i++ {
		wantAll = append(wantAll, items[i]...)
	}
	if !slices.Equal(all, wantAll) {
		t.Errorf("items = %v, want %v", all, wantAll)
	}
	wantQueries := []string{
		"per_page=2",
		"per_page=2&page=2",
		"per_page=2&page=3",
		"per_page=2&page=4",
	}
	mu.Lock()
	gotQueries := append([]string(nil), queries...)
	gotHeaderErrs := append([]string(nil), headerErrs...)
	mu.Unlock()
	if !slices.Equal(gotQueries, wantQueries) {
		t.Errorf("queries = %v, want %v", gotQueries, wantQueries)
	}
	for _, msg := range gotHeaderErrs {
		t.Error(msg)
	}

	reqs := rt.Requests()
	if len(reqs) != totalPages {
		t.Fatalf("transport requests = %d, want %d", len(reqs), totalPages)
	}
	for i, req := range reqs {
		if req.Method != http.MethodGet || req.Host != clientTestHost(t, srv.URL) || req.Authorization != "Bearer "+clientTestToken {
			t.Errorf("request %d = %+v, want GET with credential to %s", i, req, srv.URL)
		}
	}

	records := clientTestLogRecords(t, logs)
	if len(records) != totalPages {
		t.Fatalf("log records = %d, want %d", len(records), totalPages)
	}
	for _, rec := range records {
		clientTestAssertReadLog(t, rec, clientTestHost(t, srv.URL), "/api/v3/repos/acme/repo/items")
		if rec["level"] != "DEBUG" {
			t.Errorf("log level = %v, want DEBUG", rec["level"])
		}
		if got, ok := rec["status"].(float64); !ok || int(got) != http.StatusOK {
			t.Errorf("log status = %v, want 200", rec["status"])
		}
	}
	raw := logs.String()
	credentialsAssertNoSecrets(t, raw, clientTestToken, "per_page", "page=")
}

// TestClientConditionalRequests checks ETag conditional requests, cached body reuse on 304, and a fresh body after content changes.
func TestClientConditionalRequests(t *testing.T) {
	t.Parallel()

	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1, DefaultBranch: "main"})
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), Clock: clk}, clientTestToken)

	first, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	if !first.Modified {
		t.Error("first Get Modified = false, want true")
	}
	if !bytes.Contains(first.Body, []byte(`"default_branch":"main"`)) {
		t.Errorf("first body = %s", first.Body)
	}
	reqs := s.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests after first Get = %d, want 1", len(reqs))
	}
	if got := reqs[0].Header.Get("If-None-Match"); got != "" {
		t.Errorf("first If-None-Match = %q, want empty", got)
	}
	if reqs[0].Header.Get("Accept") != githubAccept ||
		reqs[0].Header.Get("X-GitHub-Api-Version") != githubAPIVersion ||
		reqs[0].Header.Get("User-Agent") != defaultUserAgent {
		t.Errorf("first request headers = %v", reqs[0].Header)
	}

	second, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("second Get: %v", err)
	}
	if second.Modified {
		t.Error("second Get Modified = true, want false")
	}
	if !bytes.Equal(second.Body, first.Body) {
		t.Errorf("304 body = %s, want %s", second.Body, first.Body)
	}
	if second.Next != first.Next {
		t.Errorf("304 Next = %q, want %q", second.Next, first.Next)
	}
	reqs = s.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests after second Get = %d, want 2", len(reqs))
	}
	if got := reqs[1].Header.Get("If-None-Match"); got == "" {
		t.Error("second request sent no If-None-Match")
	}
	if reqs[1].Status != http.StatusNotModified {
		t.Errorf("second request status = %d, want 304", reqs[1].Status)
	}

	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1, DefaultBranch: "dev"})
	third, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("third Get: %v", err)
	}
	if !third.Modified {
		t.Error("third Get Modified = false, want true")
	}
	if !bytes.Contains(third.Body, []byte(`"default_branch":"dev"`)) {
		t.Errorf("third body = %s, want updated content", third.Body)
	}
	if bytes.Equal(third.Body, first.Body) {
		t.Error("third body equals first body after content change")
	}
	reqs = s.Requests()
	if len(reqs) != 3 || reqs[2].Status != http.StatusOK {
		t.Errorf("third request = %+v, want status 200", reqs)
	}
	if got := reqs[2].Header.Get("If-None-Match"); got == "" {
		t.Error("third request sent no If-None-Match")
	}

	records := clientTestLogRecords(t, logs)
	if len(records) != 3 {
		t.Fatalf("log records = %d, want 3", len(records))
	}
	wantStatuses := []int{200, 304, 200}
	for i, rec := range records {
		clientTestAssertReadLog(t, rec, clientTestHost(t, s.URL()), "/repos/acme/repo")
		if rec["level"] != "DEBUG" {
			t.Errorf("log %d level = %v, want DEBUG", i, rec["level"])
		}
		if got, ok := rec["status"].(float64); !ok || int(got) != wantStatuses[i] {
			t.Errorf("log %d status = %v, want %d", i, rec["status"], wantStatuses[i])
		}
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientConditionalNextComesFromCache checks that a 304 returns the cached body and Next link even when the 304 carries no Link header.
func TestClientConditionalNextComesFromCache(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		headers []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("If-None-Match"))
		mu.Unlock()
		if r.Header.Get("If-None-Match") == `"list-etag"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"list-etag"`)
		w.Header().Set("Link", `</list?page=2>; rel="next"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`["item"]`))
	}))
	defer srv.Close()

	clk := testclock.New(clientTestStart())
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, Clock: clk}, clientTestToken)

	first, err := c.Get(ctx, "/list", nil)
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	wantNext := srv.URL + "/list?page=2"
	if first.Next != wantNext {
		t.Fatalf("Next = %q, want %q", first.Next, wantNext)
	}
	second, err := c.Get(ctx, "/list", nil)
	if err != nil {
		t.Fatalf("second Get: %v", err)
	}
	if second.Modified {
		t.Error("second Modified = true, want false")
	}
	if !bytes.Equal(second.Body, first.Body) {
		t.Errorf("second body = %s, want %s", second.Body, first.Body)
	}
	if second.Next != first.Next {
		t.Errorf("second Next = %q, want %q", second.Next, first.Next)
	}
	mu.Lock()
	gotHeaders := append([]string(nil), headers...)
	mu.Unlock()
	if !slices.Equal(gotHeaders, []string{"", `"list-etag"`}) {
		t.Errorf("If-None-Match headers = %v, want [\"\" \"list-etag\"]", gotHeaders)
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientResponseWithoutETagIsNotCached checks that responses without ETag are never revalidated with If-None-Match.
func TestClientResponseWithoutETagIsNotCached(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		headers []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("If-None-Match"))
		mu.Unlock()
		_, _ = w.Write([]byte(`["item"]`))
	}))
	defer srv.Close()

	clk := testclock.New(clientTestStart())
	ctx, _ := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, Clock: clk}, clientTestToken)

	for i := 0; i < 2; i++ {
		page, err := c.Get(ctx, "/items", nil)
		if err != nil {
			t.Fatalf("Get %d: %v", i, err)
		}
		if !page.Modified {
			t.Errorf("Get %d Modified = false, want true", i)
		}
	}
	mu.Lock()
	gotHeaders := append([]string(nil), headers...)
	mu.Unlock()
	if !slices.Equal(gotHeaders, []string{"", ""}) {
		t.Errorf("If-None-Match headers = %v, want none", gotHeaders)
	}
}

// TestClientCacheEvictionLRU checks that cached bodies stay within the cache limit and that the least recently used entry is evicted first.
func TestClientCacheEvictionLRU(t *testing.T) {
	t.Parallel()

	bodies := map[string]string{"/a": "aaaa", "/b": "bbbb", "/c": "cccc"}
	var (
		mu             sync.Mutex
		ifNoneMatches  []string
		requestedPaths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := bodies[r.URL.Path]
		etag := `"etag` + r.URL.Path + `"`
		mu.Lock()
		ifNoneMatches = append(ifNoneMatches, r.Header.Get("If-None-Match"))
		requestedPaths = append(requestedPaths, r.URL.Path)
		mu.Unlock()
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	clk := testclock.New(clientTestStart())
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, Clock: clk}, clientTestToken)
	c.cache = newCache(8)

	get := func(path, wantBody string, wantModified bool) {
		t.Helper()
		page, err := c.Get(ctx, path, nil)
		if err != nil {
			t.Fatalf("Get %s: %v", path, err)
		}
		if string(page.Body) != wantBody {
			t.Errorf("Get %s body = %q, want %q", path, page.Body, wantBody)
		}
		if page.Modified != wantModified {
			t.Errorf("Get %s Modified = %v, want %v", path, page.Modified, wantModified)
		}
	}

	get("/a", "aaaa", true)
	get("/b", "bbbb", true)
	get("/a", "aaaa", false)
	get("/c", "cccc", true)
	get("/a", "aaaa", false)
	get("/b", "bbbb", true)

	mu.Lock()
	gotMatches := append([]string(nil), ifNoneMatches...)
	gotPaths := append([]string(nil), requestedPaths...)
	mu.Unlock()
	wantMatches := []string{"", "", `"etag/a"`, "", `"etag/a"`, ""}
	if !slices.Equal(gotMatches, wantMatches) {
		t.Errorf("If-None-Match sequence = %v, want %v", gotMatches, wantMatches)
	}
	if !slices.Equal(gotPaths, []string{"/a", "/b", "/a", "/c", "/a", "/b"}) {
		t.Errorf("requested paths = %v", gotPaths)
	}
	c.cache.mu.Lock()
	total := c.cache.total
	c.cache.mu.Unlock()
	if total > 8 {
		t.Errorf("cache total = %d, want at most 8", total)
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientCredentialChangeKeepsCache checks that replacing the credential still revalidates the cached entry with If-None-Match.
func TestClientCredentialChangeKeepsCache(t *testing.T) {
	t.Parallel()

	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/private", fakegithub.Repo{ID: 9, Private: true})
	rt, hc := clientTestHTTP(t)
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), HTTP: hc, Clock: clk}, "token-one")

	first, err := c.Get(ctx, "/repos/acme/private", nil)
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	if !first.Modified {
		t.Error("first Modified = false, want true")
	}

	c.creds.mu.Lock()
	c.creds.tok = "token-two"
	c.creds.mu.Unlock()
	second, err := c.Get(ctx, "/repos/acme/private", nil)
	if err != nil {
		t.Fatalf("second Get: %v", err)
	}
	if second.Modified {
		t.Error("second Modified = true, want false")
	}
	if !bytes.Equal(second.Body, first.Body) {
		t.Errorf("second body = %s, want %s", second.Body, first.Body)
	}

	reqs := rt.Requests()
	if len(reqs) != 2 {
		t.Fatalf("transport requests = %d, want 2", len(reqs))
	}
	if reqs[0].Authorization != "Bearer token-one" {
		t.Errorf("first Authorization = %q, want Bearer token-one", reqs[0].Authorization)
	}
	if reqs[1].Authorization != "Bearer token-two" {
		t.Errorf("second Authorization = %q, want Bearer token-two", reqs[1].Authorization)
	}
	fakeReqs := s.Requests()
	if len(fakeReqs) != 2 || fakeReqs[1].Status != http.StatusNotModified {
		t.Errorf("fake requests = %+v, want second status 304", fakeReqs)
	}
	if fakeReqs[1].Header.Get("If-None-Match") == "" {
		t.Error("second fake request sent no If-None-Match")
	}
	credentialsAssertNoSecrets(t, logs.String(), "token-one", "token-two")
}

// TestClientFollowsRepositoryRename checks that reading a renamed repository by its old name follows the redirect to the new numeric endpoint.
func TestClientFollowsRepositoryRename(t *testing.T) {
	t.Parallel()

	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/old", fakegithub.Repo{ID: 77, DefaultBranch: "main"})
	s.Rename("acme/old", "acme/new")
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), Clock: clk}, clientTestToken)

	page, err := c.Get(ctx, "/repos/acme/old", nil)
	if err != nil {
		t.Fatalf("Get old name: %v", err)
	}
	if !page.Modified {
		t.Error("Modified = false, want true")
	}
	if !bytes.Contains(page.Body, []byte(`"id":77`)) || !bytes.Contains(page.Body, []byte(`"full_name":"acme/new"`)) {
		t.Errorf("body = %s, want repository 77 named acme/new", page.Body)
	}
	reqs := s.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	if reqs[0].Path != "/repos/acme/old" || reqs[0].Status != http.StatusMovedPermanently {
		t.Errorf("first request = %+v, want old name 301", reqs[0])
	}
	if reqs[1].Path != "/repositories/77" || reqs[1].Status != http.StatusOK {
		t.Errorf("second request = %+v, want new endpoint 200", reqs[1])
	}
	records := clientTestLogRecords(t, logs)
	if len(records) != 1 {
		t.Fatalf("log records = %d, want 1", len(records))
	}
	clientTestAssertReadLog(t, records[0], clientTestHost(t, s.URL()), "/repos/acme/old")
	if records[0]["level"] != "DEBUG" {
		t.Errorf("log level = %v, want DEBUG", records[0]["level"])
	}
	if got, ok := records[0]["status"].(float64); !ok || int(got) != http.StatusOK {
		t.Errorf("log status = %v, want 200", records[0]["status"])
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientFollowsSameHostRedirects checks that 301, 302, 307 and 308 redirects on the API host are followed with the credential intact.
func TestClientFollowsSameHostRedirects(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			var (
				mu    sync.Mutex
				paths []string
				hdrs  []http.Header
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				hdrs = append(hdrs, r.Header.Clone())
				mu.Unlock()
				switch r.URL.Path {
				case "/start":
					w.Header().Set("Location", "/final")
					w.WriteHeader(status)
					_, _ = w.Write([]byte("moved"))
				case "/final":
					_, _ = w.Write([]byte(`{"ok":true}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			clk := testclock.New(clientTestStart())
			rt, hc := clientTestHTTP(t)
			ctx, logs := credentialsContext()
			c := clientTestNew(t, Options{API: srv.URL, HTTP: hc, Clock: clk}, clientTestToken)

			page, err := c.Get(ctx, "/start", nil)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if string(page.Body) != `{"ok":true}` || !page.Modified || page.Next != "" {
				t.Errorf("page = %+v, want final body", page)
			}
			rtReqs := rt.Requests()
			if len(rtReqs) != 2 {
				t.Fatalf("transport requests = %d, want 2", len(rtReqs))
			}
			for i, req := range rtReqs {
				if req.Method != http.MethodGet || req.Host != clientTestHost(t, srv.URL) || req.Authorization != "Bearer "+clientTestToken {
					t.Errorf("transport request %d = %+v, want GET with credential to API host", i, req)
				}
			}
			mu.Lock()
			gotPaths := append([]string(nil), paths...)
			gotHeaders := append([]http.Header(nil), hdrs...)
			mu.Unlock()
			if !slices.Equal(gotPaths, []string{"/start", "/final"}) {
				t.Errorf("server paths = %v, want [/start /final]", gotPaths)
			}
			for i, h := range gotHeaders {
				if h.Get("Accept") != githubAccept || h.Get("X-GitHub-Api-Version") != githubAPIVersion || h.Get("User-Agent") != defaultUserAgent {
					t.Errorf("redirect hop %d headers = %v", i, h)
				}
			}
			records := clientTestLogRecords(t, logs)
			if len(records) != 1 {
				t.Fatalf("log records = %d, want 1", len(records))
			}
			clientTestAssertReadLog(t, records[0], clientTestHost(t, srv.URL), "/start")
			if records[0]["level"] != "DEBUG" {
				t.Errorf("log level = %v, want DEBUG", records[0]["level"])
			}
			credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
		})
	}
}

// TestClientDoesNotFollowCrossHostRedirects checks that redirects to another host return ErrUnavailable and never send the credential or another request.
func TestClientDoesNotFollowCrossHostRedirects(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				_, _ = w.Write([]byte("target"))
			}))
			defer target.Close()
			location := strings.Replace(target.URL, "127.0.0.1", "localhost", 1) + "/moved"

			var redirectHits atomic.Int32
			redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				redirectHits.Add(1)
				w.Header().Set("Location", location)
				w.WriteHeader(status)
				_, _ = w.Write([]byte("redirect"))
			}))
			defer redirect.Close()

			clk := testclock.New(clientTestStart())
			rt, hc := clientTestHTTP(t)
			ctx, logs := credentialsContext()
			c := clientTestNew(t, Options{API: redirect.URL, HTTP: hc, Clock: clk}, clientTestToken)

			_, err := c.Get(ctx, "/start", nil)
			if err == nil {
				t.Fatal("Get succeeded, want ErrUnavailable")
			}
			if !errors.Is(err, ErrUnavailable) {
				t.Errorf("error %v does not wrap ErrUnavailable", err)
			}
			for _, want := range []string{"/start", fmt.Sprintf("HTTP %d", status), "another host", "localhost"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if errors.Is(err, ErrAuth) || errors.Is(err, ErrNotFound) {
				t.Errorf("error %v also matches another classification", err)
			}
			credentialsAssertNoSecrets(t, err.Error(), clientTestToken)

			if got := redirectHits.Load(); got != 1 {
				t.Errorf("redirect server hits = %d, want 1", got)
			}
			if got := targetHits.Load(); got != 0 {
				t.Errorf("target server hits = %d, want 0", got)
			}
			reqs := rt.Requests()
			if len(reqs) != 1 {
				t.Fatalf("transport requests = %d, want 1", len(reqs))
			}
			if reqs[0].Host != clientTestHost(t, redirect.URL) || reqs[0].Authorization != "Bearer "+clientTestToken {
				t.Errorf("transport request = %+v, want credential only to API host", reqs[0])
			}
			records := clientTestLogRecords(t, logs)
			warns := clientTestLevelRecords(records, "WARN")
			if len(warns) != 1 {
				t.Fatalf("WARN records = %v, want 1", warns)
			}
			clientTestAssertReadLog(t, warns[0], clientTestHost(t, redirect.URL), "/start")
			if got, ok := warns[0]["status"].(float64); !ok || int(got) != status {
				t.Errorf("log status = %v, want %d", warns[0]["status"], status)
			}
			credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
		})
	}
}

// TestClientNoCredentialSendsNoRequest checks that Get without a credential returns ErrAuth, logs nothing with a credential, and sends no request.
func TestClientNoCredentialSendsNoRequest(t *testing.T) {
	t.Parallel()

	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
	rt, hc := clientTestHTTP(t)
	ctx, logs := credentialsContext()
	c, err := New(Options{API: s.URL(), HTTP: hc, Clock: clk})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, err = c.Get(ctx, "/repos/acme/repo", nil)
	if err == nil {
		t.Fatal("Get succeeded, want ErrAuth")
	}
	if !errors.Is(err, ErrAuth) {
		t.Errorf("error %v does not wrap ErrAuth", err)
	}
	for _, want := range []string{"GitHub login problem", "cannot get GitHub login credentials", "/repos/acme/repo"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if len(s.Requests()) != 0 {
		t.Errorf("fake requests = %d, want 0", len(s.Requests()))
	}
	if got := len(rt.Requests()); got != 0 {
		t.Errorf("transport requests = %d, want 0", got)
	}
	records := clientTestLogRecords(t, logs)
	if len(records) != 1 {
		t.Fatalf("log records = %d, want 1", len(records))
	}
	clientTestAssertReadLog(t, records[0], clientTestHost(t, s.URL()), "/repos/acme/repo")
	if records[0]["level"] != "WARN" {
		t.Errorf("log level = %v, want WARN", records[0]["level"])
	}
	if got, ok := records[0]["status"].(float64); !ok || int(got) != 0 {
		t.Errorf("log status = %v, want 0", records[0]["status"])
	}
}

// TestClientRejectsOtherHostWithoutSending checks that an absolute URL on another host or scheme is refused before sending a request and that a same-host absolute URL is accepted.
func TestClientRejectsOtherHostWithoutSending(t *testing.T) {
	t.Parallel()

	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
	rt, hc := clientTestHTTP(t)
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), HTTP: hc, Clock: clk}, clientTestToken)

	if _, err := c.Get(ctx, "/repos/acme/repo", nil); err != nil {
		t.Fatalf("normal Get: %v", err)
	}
	reqs := rt.Requests()
	if len(reqs) != 1 {
		t.Fatalf("transport requests = %d, want 1", len(reqs))
	}
	if reqs[0].Host != clientTestHost(t, s.URL()) || reqs[0].Authorization != "Bearer "+clientTestToken {
		t.Fatalf("normal request = %+v, want credential to API host", reqs[0])
	}
	if got := s.Requests()[0].Header.Get("Authorization"); got != "" {
		t.Errorf("fakegithub recorded Authorization = %q, want stripped", got)
	}

	fullURL := s.URL() + "/repos/acme/repo"
	if _, err := c.Get(ctx, fullURL, nil); err != nil {
		t.Fatalf("same-host full URL Get: %v", err)
	}
	reqs = rt.Requests()
	if len(reqs) != 2 || reqs[1].Host != clientTestHost(t, s.URL()) || reqs[1].Authorization != "Bearer "+clientTestToken {
		t.Errorf("transport requests after full URL = %+v, want second credential to API host", reqs)
	}

	host := clientTestHost(t, s.URL())
	before := len(rt.Requests())
	beforeFake := len(s.Requests())
	for _, target := range []string{
		"https://example.invalid/repos/acme/repo",
		"https://" + host + "/repos/acme/repo",
	} {
		_, err := c.Get(ctx, target, nil)
		if err == nil {
			t.Fatalf("Get %s succeeded, want error", target)
		}
		if !strings.Contains(err.Error(), "host or scheme") {
			t.Errorf("error for %s = %q, want host or scheme mismatch", target, err)
		}
		credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
	}
	_, err := c.Get(ctx, fullURL+"?x=1", url.Values{"y": {"z"}})
	if err == nil {
		t.Fatal("full URL with query values succeeded, want error")
	}
	if got := len(rt.Requests()); got != before {
		t.Errorf("transport requests = %d, want %d", got, before)
	}
	if got := len(s.Requests()); got != beforeFake {
		t.Errorf("fake requests = %d, want %d", got, beforeFake)
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientPauseResumeAndLogs checks that a rate-limited response pauses Get without requests or logs during the pause and resumes at Until.
func TestClientPauseResumeAndLogs(t *testing.T) {
	t.Parallel()

	start := clientTestStart()
	clk := testclock.New(start)
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
	retryAfter := 2 * time.Minute
	s.Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: retryAfter, Times: 1})
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), Clock: clk}, clientTestToken)

	_, err := c.Get(ctx, "/repos/acme/repo", nil)
	var rl *RateLimited
	if !errors.As(err, &rl) {
		t.Fatalf("Get error = %v, want *RateLimited", err)
	}
	wantUntil := start.Add(retryAfter)
	if !rl.Until.Equal(wantUntil) {
		t.Fatalf("Until = %v, want %v", rl.Until, wantUntil)
	}
	if until, paused := c.Pause(); !paused || !until.Equal(wantUntil) {
		t.Errorf("Pause() = (%v, %v), want (%v, true)", until, paused, wantUntil)
	}
	if got := len(s.Requests()); got != 1 {
		t.Fatalf("fake requests = %d, want 1", got)
	}
	records := clientTestLogRecords(t, logs)
	warns := clientTestPauseWarn(records)
	if len(warns) != 1 || warns[0]["until"] != clock.Local(wantUntil).Format(time.RFC3339) {
		t.Fatalf("pause warns = %v, want one at %s", warns, clock.Local(wantUntil).Format(time.RFC3339))
	}
	clientTestFindReadLog(t, records, "WARN", "/repos/acme/repo", http.StatusTooManyRequests)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)

	before := len(records)
	_, err = c.Get(ctx, "/repos/acme/repo", nil)
	var pausedRL *RateLimited
	if !errors.As(err, &pausedRL) {
		t.Fatalf("paused Get error = %v, want *RateLimited", err)
	}
	if !pausedRL.Until.Equal(wantUntil) {
		t.Errorf("paused Until = %v, want %v", pausedRL.Until, wantUntil)
	}
	for _, want := range []string{"/repos/acme/repo", "rate limit", clock.Local(wantUntil).Format(time.RFC3339)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("paused error = %q, want %q", err, want)
		}
	}
	if got := len(s.Requests()); got != 1 {
		t.Errorf("fake requests during pause = %d, want 1", got)
	}
	if after := clientTestLogRecords(t, logs); len(after) != before {
		t.Errorf("log records during pause = %d, want %d", len(after), before)
	}

	clk.Advance(wantUntil.Sub(clk.Now()))
	if until, paused := c.Pause(); paused || !until.IsZero() {
		t.Errorf("Pause after Until = (%v, %v), want not paused", until, paused)
	}
	page, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("Get after pause: %v", err)
	}
	if len(page.Body) == 0 || !page.Modified {
		t.Errorf("page after pause = %+v, want modified body", page)
	}
	if got := len(s.Requests()); got != 2 {
		t.Errorf("fake requests after pause = %d, want 2", got)
	}
	records = clientTestLogRecords(t, logs)
	clientTestFindReadLog(t, records, "DEBUG", "/repos/acme/repo", http.StatusOK)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientLowAndQuotaExhaustion checks Low at and below the 20 percent boundary and that a successful response with zero remaining pauses later requests.
func TestClientLowAndQuotaExhaustion(t *testing.T) {
	t.Parallel()

	start := clientTestStart()
	clk := testclock.New(start)
	reset := start.Add(5 * time.Minute)
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), Clock: clk}, clientTestToken)

	s.SetQuota(100, 20, reset)
	if _, err := c.Get(ctx, "/repos/acme/repo", url.Values{"step": {"1"}}); err != nil {
		t.Fatalf("Get at 20 percent: %v", err)
	}
	if until, low := c.Low(); low || !until.IsZero() {
		t.Errorf("Low at exactly 20 percent = (%v, %v), want false", until, low)
	}

	s.SetQuota(100, 19, reset)
	if _, err := c.Get(ctx, "/repos/acme/repo", url.Values{"step": {"2"}}); err != nil {
		t.Fatalf("Get at 19 percent: %v", err)
	}
	if until, low := c.Low(); !low || !until.Equal(reset) {
		t.Errorf("Low at 19 percent = (%v, %v), want (%v, true)", until, low, reset)
	}

	clk.Advance(reset.Sub(clk.Now()))
	if until, low := c.Low(); low || !until.IsZero() {
		t.Errorf("Low after reset = (%v, %v), want false", until, low)
	}

	exhaustedReset := clk.Now().Add(3 * time.Minute)
	s.SetQuota(100, 0, exhaustedReset)
	if _, err := c.Get(ctx, "/repos/acme/repo", url.Values{"step": {"3"}}); err != nil {
		t.Fatalf("Get exhausting quota: %v", err)
	}
	if until, paused := c.Pause(); !paused || !until.Equal(exhaustedReset) {
		t.Errorf("Pause after successful exhaustion = (%v, %v), want (%v, true)", until, paused, exhaustedReset)
	}
	if until, low := c.Low(); !low || !until.Equal(exhaustedReset) {
		t.Errorf("Low after exhaustion = (%v, %v), want (%v, true)", until, low, exhaustedReset)
	}
	records := clientTestLogRecords(t, logs)
	warns := clientTestPauseWarn(records)
	if len(warns) != 1 || warns[0]["until"] != clock.Local(exhaustedReset).Format(time.RFC3339) {
		t.Errorf("pause warns = %v, want one at %s", warns, clock.Local(exhaustedReset).Format(time.RFC3339))
	}
	clientTestFindReadLog(t, records, "DEBUG", "/repos/acme/repo", http.StatusOK)

	before := len(s.Requests())
	_, err := c.Get(ctx, "/repos/acme/repo", url.Values{"step": {"4"}})
	var rl *RateLimited
	if !errors.As(err, &rl) {
		t.Fatalf("paused Get error = %v, want *RateLimited", err)
	}
	if !rl.Until.Equal(exhaustedReset) {
		t.Errorf("paused Until = %v, want %v", rl.Until, exhaustedReset)
	}
	if got := len(s.Requests()); got != before {
		t.Errorf("requests during exhausted pause = %d, want %d", got, before)
	}
	clk.Advance(exhaustedReset.Sub(clk.Now()))
	if _, err := c.Get(ctx, "/repos/acme/repo", url.Values{"step": {"5"}}); err != nil {
		t.Fatalf("Get after exhausted pause: %v", err)
	}
	if got := len(s.Requests()); got != before+1 {
		t.Errorf("requests after pause = %d, want %d", got, before+1)
	}
	raw := logs.String()
	credentialsAssertNoSecrets(t, raw, clientTestToken, "step")
}

// TestClientCallerCancellation checks that canceling the caller context returns an error wrapping context.Cause, not ErrUnavailable, and sends no credential to a canceled call.
func TestClientCallerCancellation(t *testing.T) {
	t.Parallel()

	var (
		hits    atomic.Int32
		arrived = make(chan struct{}, 4)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	clk := testclock.New(clientTestStart())
	ctxLog, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, Clock: clk}, clientTestToken)

	ctx, cancel := context.WithCancel(ctxLog)
	result := make(chan error, 1)
	go func() {
		_, err := c.Get(ctx, "/repos/acme/repo", nil)
		result <- err
	}()
	clientTestWaitSignal(t, arrived, "request arrival")
	cancel()
	var err error
	select {
	case err = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("Get did not return after cancel")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Errorf("error = %v, must not wrap ErrUnavailable", err)
	}
	credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
	records := clientTestLogRecords(t, logs)
	clientTestFindReadLog(t, records, "WARN", "/repos/acme/repo", 0)
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)

	canceled, stop := context.WithCancel(ctxLog)
	stop()
	before := hits.Load()
	if _, getErr := c.Get(canceled, "/repos/acme/repo", nil); !errors.Is(getErr, context.Canceled) {
		t.Errorf("pre-canceled Get error = %v, want context.Canceled", getErr)
	}
	if got := hits.Load(); got != before {
		t.Errorf("server hits for pre-canceled call = %d, want %d", got, before)
	}

	cause := errors.New("custom stop")
	causeCtx, cancelCause := context.WithCancelCause(ctxLog)
	causeResult := make(chan error, 1)
	go func() {
		_, getErr := c.Get(causeCtx, "/repos/acme/repo", nil)
		causeResult <- getErr
	}()
	clientTestWaitSignal(t, arrived, "second request arrival")
	cancelCause(cause)
	select {
	case err = <-causeResult:
	case <-time.After(5 * time.Second):
		t.Fatal("Get did not return after cancel cause")
	}
	if !errors.Is(err, cause) {
		t.Errorf("error = %v, do not wrap custom cause %v", err, cause)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Errorf("error = %v, must not wrap ErrUnavailable", err)
	}
}

// TestClientConcurrentUse checks that concurrent Get, Authenticate, Pause and Low calls are race-free.
func TestClientConcurrentUse(t *testing.T) {
	const (
		workers    = 6
		iterations = 8
	)
	f := newCredentialsFixture(t, "ok", clientTestToken+"\n")
	t.Parallel()

	clk := testclock.New(clientTestStart())
	s := fakegithub.New(t, clk.Now)
	s.SetRepo("acme/repo", fakegithub.Repo{ID: 1})
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: s.URL(), GH: f.script, Clock: clk}, "")
	if err := c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}

	start := make(chan struct{})
	errCh := make(chan error, workers*(iterations+1))
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				switch (i + worker) % 3 {
				case 0:
					if err := c.Authenticate(ctx); err != nil {
						errCh <- fmt.Errorf("worker %d Authenticate: %w", worker, err)
					}
				case 1:
					_, _ = c.Pause()
				case 2:
					_, _ = c.Low()
				}
				page, err := c.Get(ctx, "/repos/acme/repo", nil)
				if err != nil {
					errCh <- fmt.Errorf("worker %d Get: %w", worker, err)
					return
				}
				if len(page.Body) == 0 {
					errCh <- fmt.Errorf("worker %d got empty body", worker)
					return
				}
			}
		}(worker)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken, "auth token --hostname github.com")
}

// TestClientRejectsUnsupportedAPI checks that New accepts only api.github.com over https and loopback addresses over http or https, and rejects others before sending any request.
func TestClientRejectsUnsupportedAPI(t *testing.T) {
	t.Parallel()

	clk := testclock.New(clientTestStart())
	rt := &clientTestRecordingTransport{base: &http.Transport{}}
	t.Cleanup(rt.CloseIdleConnections)
	hc := &http.Client{Transport: rt}

	for _, target := range []string{
		"https://ghe.example.test/api/v3",
		"http://api.github.com",
		"http://ghe.example.test/api/v3",
		"https://user:pass@api.github.com",
		"ftp://api.github.com",
		"https://",
	} {
		c, err := New(Options{API: target, HTTP: hc, Clock: clk})
		if err == nil {
			t.Errorf("New(%q) succeeded, want error", target)
			continue
		}
		if c != nil {
			t.Errorf("New(%q) returned client %v with error", target, c)
		}
		if !strings.Contains(err.Error(), "external.github-api") {
			t.Errorf("error for %q = %q, want external.github-api", target, err)
		}
		if strings.Contains(err.Error(), "user:pass") {
			t.Errorf("error for %q leaks user info: %q", target, err)
		}
	}

	for _, target := range []string{
		"https://api.github.com",
		"https://api.github.com/",
		"https://api.github.com/api/v3",
		"http://127.0.0.1:1234",
		"http://127.0.0.2:1234",
		"https://127.0.0.1:1234",
		"http://localhost:1234",
		"https://localhost:1234",
		"http://[::1]:1234",
		"https://[::1]:1234",
	} {
		c, err := New(Options{API: target, HTTP: hc, Clock: clk})
		if err != nil {
			t.Errorf("New(%q): %v", target, err)
			continue
		}
		c.http.CloseIdleConnections()
	}
	if got := len(rt.Requests()); got != 0 {
		t.Errorf("transport requests = %d, want 0", got)
	}
}

// TestClientDefaultTransportHTTP2HealthCheck checks that the default client uses its own transport with HTTP/2 ping timeouts configured.
func TestClientDefaultTransportHTTP2HealthCheck(t *testing.T) {
	t.Parallel()

	c, err := New(Options{API: "https://api.github.com", Clock: testclock.New(clientTestStart())})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T, want *http.Transport", c.http.Transport)
	}
	t.Cleanup(tr.CloseIdleConnections)
	if c.http.Transport == http.DefaultTransport {
		t.Error("default transport was not cloned")
	}
	if tr.HTTP2 == nil {
		t.Fatal("HTTP2 config is nil")
	}
	if tr.HTTP2.SendPingTimeout <= 0 || tr.HTTP2.PingTimeout <= 0 {
		t.Errorf("HTTP2 ping timeouts = (%v, %v), want positive", tr.HTTP2.SendPingTimeout, tr.HTTP2.PingTimeout)
	}
}

type clientTestResult struct {
	page Page
	err  error
}

type clientTestForwardPair struct {
	client net.Conn
	server net.Conn
	frozen atomic.Bool
}

type clientTestForwarder struct {
	listener   net.Listener
	target     string
	mu         sync.Mutex
	pairs      []*clientTestForwardPair
	frozenRead chan struct{}
	frozenOnce sync.Once
	closed     chan struct{}
	closedOnce sync.Once
}

func newClientTestForwarder(t *testing.T, target string) *clientTestForwarder {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("forwarder listen: %v", err)
	}
	f := &clientTestForwarder{
		listener:   ln,
		target:     target,
		frozenRead: make(chan struct{}),
		closed:     make(chan struct{}),
	}
	t.Cleanup(f.close)
	go f.acceptLoop()
	return f
}

func (f *clientTestForwarder) Addr() string {
	return f.listener.Addr().String()
}

func (f *clientTestForwarder) acceptLoop() {
	for {
		client, err := f.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", f.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		pair := &clientTestForwardPair{client: client, server: server}
		f.mu.Lock()
		f.pairs = append(f.pairs, pair)
		f.mu.Unlock()
		go f.copyPair(pair, client, server, true)
		go f.copyPair(pair, server, client, false)
	}
}

func (f *clientTestForwarder) copyPair(pair *clientTestForwardPair, src, dst net.Conn, fromClient bool) {
	defer src.Close()
	defer dst.Close()
	defer f.closedOnce.Do(func() { close(f.closed) })
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if pair.frozen.Load() {
				if fromClient {
					f.frozenOnce.Do(func() { close(f.frozenRead) })
				}
			} else if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (f *clientTestForwarder) freezeExisting() {
	f.mu.Lock()
	for _, pair := range f.pairs {
		pair.frozen.Store(true)
	}
	f.mu.Unlock()
}

func (f *clientTestForwarder) connectionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pairs)
}

func (f *clientTestForwarder) close() {
	_ = f.listener.Close()
	f.mu.Lock()
	pairs := append([]*clientTestForwardPair(nil), f.pairs...)
	f.mu.Unlock()
	for _, pair := range pairs {
		_ = pair.client.Close()
		_ = pair.server.Close()
	}
}

// TestClientHTTP2RecoversFromSilentConnectionLoss checks that after a request times out on a blackholed HTTP/2 connection, the next Get succeeds on a new connection.
func TestClientHTTP2RecoversFromSilentConnectionLoss(t *testing.T) {
	t.Parallel()

	var (
		sawHTTP2      atomic.Bool
		requestCount  atomic.Int32
		http2Requests atomic.Int32
	)
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		if r.ProtoMajor == 2 {
			sawHTTP2.Store(true)
			http2Requests.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	backend.EnableHTTP2 = true
	backend.StartTLS()
	t.Cleanup(backend.Close)

	fwd := newClientTestForwarder(t, backend.Listener.Addr().String())
	closeGate := make(chan struct{})
	var closeGateOnce sync.Once
	releaseCloseGate := func() { closeGateOnce.Do(func() { close(closeGate) }) }
	defer releaseCloseGate()
	base := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: 2 * time.Second,
			PingTimeout:     time.Second,
			// Block error-triggered closes until the manual timeout is observed.
			CountError: func(string) {
				<-closeGate
			},
		},
	}
	t.Cleanup(base.CloseIdleConnections)
	rt := &clientTestRecordingTransport{base: base}

	clk := testclock.New(clientTestStart())
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: "https://" + fwd.Addr(), HTTP: &http.Client{Transport: rt}, Clock: clk}, clientTestToken)

	page, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	if string(page.Body) != `{"ok":true}` {
		t.Fatalf("first body = %q", page.Body)
	}
	if !sawHTTP2.Load() {
		t.Fatal("backend did not see an HTTP/2 request")
	}
	if got := fwd.connectionCount(); got != 1 {
		t.Fatalf("connections after first Get = %d, want 1", got)
	}

	fwd.freezeExisting()
	secondWritten := make(chan error, 1)
	var secondWrittenOnce sync.Once
	secondCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			secondWrittenOnce.Do(func() { secondWritten <- info.Err })
		},
	})
	result := make(chan error, 1)
	go func() {
		_, err := c.Get(secondCtx, "/repos/acme/repo", nil)
		result <- err
	}()
	assertOpen := func(phase string) {
		t.Helper()
		select {
		case <-fwd.closed:
			t.Fatalf("connection closed before %s", phase)
		default:
		}
	}
	select {
	case err := <-secondWritten:
		if err != nil {
			t.Fatalf("second request write: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second request was not written on the existing connection")
	}
	select {
	case <-fwd.frozenRead:
	case <-time.After(5 * time.Second):
		t.Fatal("second request was not sent on the existing connection")
	}
	if got := fwd.connectionCount(); got != 1 {
		t.Fatalf("connections before timeout = %d, want 1", got)
	}
	assertOpen("manual timeout")
	clk.Advance(20 * time.Second)
	var secondErr error
	select {
	case secondErr = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("second Get did not time out")
	}
	if secondErr == nil || !errors.Is(secondErr, ErrUnavailable) || !strings.Contains(secondErr.Error(), "timed out") {
		t.Fatalf("second Get error = %v, want timeout ErrUnavailable", secondErr)
	}
	assertOpen("health check closure")
	releaseCloseGate()
	select {
	case <-fwd.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("health check did not close the dead connection")
	}

	third := make(chan clientTestResult, 1)
	go func() {
		page, err := c.Get(ctx, "/repos/acme/repo", nil)
		third <- clientTestResult{page: page, err: err}
	}()
	select {
	case got := <-third:
		if got.err != nil {
			t.Fatalf("Get after timeout: %v", got.err)
		}
		if string(got.page.Body) != `{"ok":true}` {
			t.Errorf("body after timeout = %q", got.page.Body)
		}
	case <-time.After(5 * time.Second):
		clk.Advance(20 * time.Second)
		<-third
		t.Fatal("Get after timeout did not succeed on a new connection")
	}
	if got := fwd.connectionCount(); got != 2 {
		t.Errorf("connections after recovery = %d, want 2", got)
	}
	if got := requestCount.Load(); got != 2 {
		t.Errorf("backend requests = %d, want 2", got)
	}
	if got := http2Requests.Load(); got != 2 {
		t.Errorf("HTTP/2 backend requests = %d, want 2", got)
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientHTTP2TimeoutKeepsOtherRequest checks that one request timing out does not break another in-flight request sharing its HTTP/2 connection.
func TestClientHTTP2TimeoutKeepsOtherRequest(t *testing.T) {
	t.Parallel()

	slowStarted := make(chan struct{})
	otherStarted := make(chan struct{})
	releaseOther := make(chan struct{})
	var slowOnce, otherOnce, releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseOther) })
	}
	defer release()

	var sawHTTP2 atomic.Bool
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 2 {
			sawHTTP2.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/warm":
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "/slow":
			slowOnce.Do(func() { close(slowStarted) })
			<-r.Context().Done()
		case "/other":
			otherOnce.Do(func() { close(otherStarted) })
			<-releaseOther
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	backend.EnableHTTP2 = true
	backend.StartTLS()
	t.Cleanup(backend.Close)

	base := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
	}
	t.Cleanup(base.CloseIdleConnections)
	rt := &clientTestRecordingTransport{base: base}
	clk := testclock.New(clientTestStart())
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: backend.URL, HTTP: &http.Client{Transport: rt}, Clock: clk}, clientTestToken)

	if _, err := c.Get(ctx, "/warm", nil); err != nil {
		t.Fatalf("warm Get: %v", err)
	}
	if !sawHTTP2.Load() {
		t.Fatal("backend did not see an HTTP/2 request")
	}

	slowResult := make(chan error, 1)
	go func() {
		_, err := c.Get(ctx, "/slow", nil)
		slowResult <- err
	}()
	select {
	case <-slowStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("slow request did not reach the server")
	}

	clk.Advance(19 * time.Second)
	otherResult := make(chan clientTestResult, 1)
	go func() {
		page, err := c.Get(ctx, "/other", nil)
		otherResult <- clientTestResult{page: page, err: err}
	}()
	select {
	case <-otherStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("other request did not reach the server")
	}

	clk.Advance(time.Second)
	select {
	case err := <-slowResult:
		if err == nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("slow Get error = %v, want timeout ErrUnavailable", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow Get did not time out")
	}

	release()
	select {
	case got := <-otherResult:
		if got.err != nil {
			t.Fatalf("other Get error = %v, want success", got.err)
		}
		if string(got.page.Body) != `{"ok":true}` {
			t.Errorf("other body = %q", got.page.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("other Get did not return")
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientUnauthorizedBlocksAndNewCredentialClears checks that a 401 does not start a pause and blocks requests until Authenticate stores a different credential.
func TestClientUnauthorizedBlocksAndNewCredentialClears(t *testing.T) {
	t.Parallel()

	start := clientTestStart()
	clk := testclock.New(start)
	reset := start.Add(time.Hour)
	var (
		mu      sync.Mutex
		seen    []string
		newMode atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, auth)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !newMode.Load() {
			w.Header().Set("X-RateLimit-Limit", "60")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4999")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	f := newCredentialsFixture(t, "ok", "old-token\n")
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
	if err := c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate old: %v", err)
	}

	_, err := c.Get(ctx, "/repos/acme/repo", nil)
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("first Get error = %v, want ErrAuth", err)
	}
	if until, paused := c.Pause(); paused || !until.IsZero() {
		t.Errorf("Pause after 401 = (%v, %v), want not paused", until, paused)
	}
	if until, low := c.Low(); low || !until.IsZero() {
		t.Errorf("Low after 401 = (%v, %v), want false", until, low)
	}

	if _, err = c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("blocked Get error = %v, want ErrAuth", err)
	}
	if err = c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate same token: %v", err)
	}
	if _, err = c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("same-token Get error = %v, want ErrAuth", err)
	}
	mu.Lock()
	blockedSeen := append([]string(nil), seen...)
	mu.Unlock()
	if len(blockedSeen) != 1 {
		t.Fatalf("requests while blocked = %d (%v), want 1", len(blockedSeen), blockedSeen)
	}

	writeCredentialsFile(t, f.tokenFile, "new-token\n")
	newMode.Store(true)
	if err = c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate new: %v", err)
	}
	page, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("Get after new credential: %v", err)
	}
	if string(page.Body) != `{"ok":true}` {
		t.Errorf("body after new credential = %q", page.Body)
	}
	mu.Lock()
	gotSeen := append([]string(nil), seen...)
	mu.Unlock()
	if !slices.Equal(gotSeen, []string{"Bearer old-token", "Bearer new-token"}) {
		t.Errorf("Authorization values = %v, want old then new token", gotSeen)
	}
	if until, paused := c.Pause(); paused || !until.IsZero() {
		t.Errorf("Pause after new credential = (%v, %v), want not paused", until, paused)
	}
	if until, low := c.Low(); low || !until.IsZero() {
		t.Errorf("Low after new credential = (%v, %v), want false", until, low)
	}
	credentialsAssertNoSecrets(t, logs.String(), "old-token", "new-token")
}

// TestClientUnauthorizedProbeAfterTenMinutes checks that after 10 minutes one probe request is allowed, a new 401 starts another wait, and a success clears the block.
func TestClientUnauthorizedProbeAfterTenMinutes(t *testing.T) {
	t.Parallel()

	start := clientTestStart()
	clk := testclock.New(start)
	var (
		requests atomic.Int32
		valid    atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if !valid.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	f := newCredentialsFixture(t, "ok", "rejected-token\n")
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
	if err := c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("first Get error = %v, want ErrAuth", err)
	}
	if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("blocked Get error = %v, want ErrAuth", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests before probe = %d, want 1", got)
	}

	clk.Advance(9 * time.Minute)
	if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("Get at 9 minutes error = %v, want ErrAuth", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests at 9 minutes = %d, want 1", got)
	}
	clk.Advance(time.Minute)
	if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("probe Get error = %v, want ErrAuth", err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests after 10-minute probe = %d, want 2", got)
	}
	if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("post-probe blocked Get error = %v, want ErrAuth", err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests immediately after probe = %d, want 2", got)
	}

	clk.Advance(10 * time.Minute)
	valid.Store(true)
	page, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("Get after valid probe: %v", err)
	}
	if string(page.Body) != `{"ok":true}` {
		t.Errorf("body = %q", page.Body)
	}
	if _, err := c.Get(ctx, "/repos/acme/repo", nil); err != nil {
		t.Fatalf("Get after cleared block: %v", err)
	}
	if got := requests.Load(); got != 4 {
		t.Errorf("requests after success = %d, want 4", got)
	}
	credentialsAssertNoSecrets(t, logs.String(), "rejected-token")
}

// TestClientUnauthorizedConcurrentProbeSendsOne checks that when the rejection window elapses only one concurrent Get sends a probe while the others fail immediately.
func TestClientUnauthorizedConcurrentProbeSendsOne(t *testing.T) {
	t.Parallel()

	const workers = 20
	start := clientTestStart()
	clk := testclock.New(start)
	var requests atomic.Int32
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseProbe) })
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 2 {
			close(probeStarted)
			<-releaseProbe
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
	}))
	defer srv.Close()
	defer release()

	f := newCredentialsFixture(t, "ok", "rejected-token\n")
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
	if err := c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("first Get error = %v, want ErrAuth", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests after first 401 = %d, want 1", got)
	}
	clk.Advance(10 * time.Minute)

	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			_, err := c.Get(ctx, "/repos/acme/repo", nil)
			results <- err
		}()
	}
	select {
	case <-probeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("probe request did not reach the server")
	}

	deadline := time.After(5 * time.Second)
	for blocked := 0; blocked < workers-1; {
		select {
		case err := <-results:
			if !errors.Is(err, ErrAuth) {
				t.Fatalf("blocked Get error = %v, want ErrAuth", err)
			}
			blocked++
		case <-deadline:
			t.Fatalf("only %d blocked Gets returned while the probe was in flight", blocked)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests while probe in flight = %d, want 2", got)
	}

	release()
	select {
	case err := <-results:
		if !errors.Is(err, ErrAuth) {
			t.Fatalf("probe Get error = %v, want ErrAuth", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("probe Get did not return")
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests after probe = %d, want 2", got)
	}
	credentialsAssertNoSecrets(t, logs.String(), "rejected-token")
}

// TestClientUnauthorizedProbeReleasedWithoutResponse checks that a canceled or timed-out probe lets the next Get probe again.
func TestClientUnauthorizedProbeReleasedWithoutResponse(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		cancel bool
	}{
		{name: "caller cancel", cancel: true},
		{name: "request timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			start := clientTestStart()
			clk := testclock.New(start)
			var requests atomic.Int32
			probeStarted := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch n {
				case 1:
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
				case 2:
					close(probeStarted)
					<-r.Context().Done()
				default:
					_, _ = io.WriteString(w, `{"ok":true}`)
				}
			}))
			defer srv.Close()

			f := newCredentialsFixture(t, "ok", "rejected-token\n")
			ctx, logs := credentialsContext()
			c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
			if err := c.Authenticate(ctx); err != nil {
				t.Fatalf("Authenticate: %v", err)
			}
			if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
				t.Fatalf("first Get error = %v, want ErrAuth", err)
			}
			clk.Advance(10 * time.Minute)

			probeCtx := ctx
			cancel := func() {}
			if tc.cancel {
				var cancelProbe context.CancelFunc
				probeCtx, cancelProbe = context.WithCancel(ctx)
				cancel = cancelProbe
			}
			defer cancel()

			probeResult := make(chan error, 1)
			go func() {
				_, err := c.Get(probeCtx, "/repos/acme/repo", nil)
				probeResult <- err
			}()
			select {
			case <-probeStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("probe request did not reach the server")
			}
			if tc.cancel {
				cancel()
			} else {
				clk.Advance(20 * time.Second)
			}
			select {
			case err := <-probeResult:
				if tc.cancel {
					if !errors.Is(err, context.Canceled) || errors.Is(err, ErrAuth) {
						t.Fatalf("canceled probe error = %v, want context.Canceled only", err)
					}
				} else if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "timed out") {
					t.Fatalf("timed out probe error = %v, want timeout ErrUnavailable", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("probe Get did not return")
			}

			page, err := c.Get(ctx, "/repos/acme/repo", nil)
			if err != nil {
				t.Fatalf("Get after probe ended without response: %v", err)
			}
			if string(page.Body) != `{"ok":true}` {
				t.Errorf("body = %q", page.Body)
			}
			if got := requests.Load(); got != 3 {
				t.Errorf("requests = %d, want 3", got)
			}
			credentialsAssertNoSecrets(t, logs.String(), "rejected-token")
		})
	}
}

// TestClientUnauthorizedProbeNonAcceptedStatusKeepsBlock checks that a probe answered with 403 or 5xx keeps requests blocked for another 10 minutes.
func TestClientUnauthorizedProbeNonAcceptedStatusKeepsBlock(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		status    int
		message   string
		wantErr   error
		wantExtra string
	}{
		{name: "forbidden", status: http.StatusForbidden, message: "Maximum number of login attempts exceeded", wantErr: ErrAuth, wantExtra: "permission denied"},
		{name: "server error", status: http.StatusBadGateway, message: "Bad Gateway", wantErr: ErrUnavailable, wantExtra: "HTTP 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			start := clientTestStart()
			clk := testclock.New(start)
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch n {
				case 1:
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
				case 2:
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, fmt.Sprintf(`{"message":%q}`, tc.message))
				default:
					_, _ = io.WriteString(w, `{"ok":true}`)
				}
			}))
			defer srv.Close()

			f := newCredentialsFixture(t, "ok", "rejected-token\n")
			ctx, logs := credentialsContext()
			c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
			if err := c.Authenticate(ctx); err != nil {
				t.Fatalf("Authenticate: %v", err)
			}
			if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
				t.Fatalf("first Get error = %v, want ErrAuth", err)
			}
			clk.Advance(10 * time.Minute)

			_, err := c.Get(ctx, "/repos/acme/repo", nil)
			if !errors.Is(err, tc.wantErr) || !strings.Contains(err.Error(), tc.wantExtra) {
				t.Fatalf("probe Get error = %v, want %v containing %q", err, tc.wantErr, tc.wantExtra)
			}
			var rl *RateLimited
			if errors.As(err, &rl) {
				t.Fatalf("probe Get error = %v, must not be *RateLimited", err)
			}
			if until, paused := c.Pause(); paused || !until.IsZero() {
				t.Errorf("Pause after probe = (%v, %v), want not paused", until, paused)
			}

			if _, blockedErr := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(blockedErr, ErrAuth) {
				t.Fatalf("blocked Get error = %v, want ErrAuth", blockedErr)
			}
			clk.Advance(10*time.Minute - time.Second)
			if _, blockedErr := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(blockedErr, ErrAuth) {
				t.Fatalf("Get before the new window ends error = %v, want ErrAuth", blockedErr)
			}
			if got := requests.Load(); got != 2 {
				t.Fatalf("requests during new window = %d, want 2", got)
			}

			clk.Advance(time.Second)
			page, err := c.Get(ctx, "/repos/acme/repo", nil)
			if err != nil {
				t.Fatalf("Get after the new window: %v", err)
			}
			if string(page.Body) != `{"ok":true}` {
				t.Errorf("body = %q", page.Body)
			}
			if got := requests.Load(); got != 3 {
				t.Errorf("requests after recovery = %d, want 3", got)
			}
			credentialsAssertNoSecrets(t, logs.String(), "rejected-token")
		})
	}
}

// TestClientUnauthorizedProbeAcceptedStatusClearsBlock checks that an accepted credential status clears a rejection block.
func TestClientUnauthorizedProbeAcceptedStatusClearsBlock(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			start := clientTestStart()
			clk := testclock.New(start)
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch n {
				case 1:
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
				case 2:
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"message":"missing"}`)
				default:
					_, _ = io.WriteString(w, `{"ok":true}`)
				}
			}))
			defer srv.Close()

			f := newCredentialsFixture(t, "ok", "rejected-token\n")
			ctx, logs := credentialsContext()
			c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
			if err := c.Authenticate(ctx); err != nil {
				t.Fatalf("Authenticate: %v", err)
			}
			if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
				t.Fatalf("first Get error = %v, want ErrAuth", err)
			}
			clk.Advance(10 * time.Minute)

			if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrNotFound) {
				t.Fatalf("probe Get error = %v, want ErrNotFound", err)
			}
			page, err := c.Get(ctx, "/repos/acme/repo", nil)
			if err != nil {
				t.Fatalf("Get after accepted probe: %v", err)
			}
			if string(page.Body) != `{"ok":true}` {
				t.Errorf("body = %q", page.Body)
			}
			if got := requests.Load(); got != 3 {
				t.Errorf("requests = %d, want 3", got)
			}
			credentialsAssertNoSecrets(t, logs.String(), "rejected-token")
		})
	}

	t.Run("not modified", func(t *testing.T) {
		t.Parallel()

		start := clientTestStart()
		clk := testclock.New(start)
		var (
			mode        atomic.Int32
			conditional atomic.Bool
			requests    atomic.Int32
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch mode.Load() {
			case 0:
				w.Header().Set("ETag", `"etag-1"`)
				_, _ = io.WriteString(w, `{"v":1}`)
			case 1:
				if r.Header.Get("If-None-Match") == `"etag-1"` {
					conditional.Store(true)
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			case 2:
				if r.Header.Get("If-None-Match") != `"etag-1"` {
					t.Errorf("conditional header = %q, want etag-1", r.Header.Get("If-None-Match"))
				}
				w.WriteHeader(http.StatusNotModified)
			default:
				_, _ = io.WriteString(w, `{"ok":true}`)
			}
		}))
		defer srv.Close()

		f := newCredentialsFixture(t, "ok", "rejected-token\n")
		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
		if err := c.Authenticate(ctx); err != nil {
			t.Fatalf("Authenticate: %v", err)
		}
		if _, err := c.Get(ctx, "/cached", nil); err != nil {
			t.Fatalf("prime Get: %v", err)
		}

		mode.Store(1)
		if _, err := c.Get(ctx, "/cached", nil); !errors.Is(err, ErrAuth) {
			t.Fatalf("first rejected Get error = %v, want ErrAuth", err)
		}
		if !conditional.Load() {
			t.Fatal("401 request did not carry If-None-Match")
		}
		clk.Advance(10 * time.Minute)

		mode.Store(2)
		page, err := c.Get(ctx, "/cached", nil)
		if err != nil {
			t.Fatalf("probe Get: %v", err)
		}
		if page.Modified || string(page.Body) != `{"v":1}` {
			t.Errorf("probe page = (%q, modified=%v), want cached body and unmodified", page.Body, page.Modified)
		}

		mode.Store(3)
		page, err = c.Get(ctx, "/other", nil)
		if err != nil {
			t.Fatalf("Get after 304 probe: %v", err)
		}
		if string(page.Body) != `{"ok":true}` {
			t.Errorf("body after 304 probe = %q", page.Body)
		}
		if got := requests.Load(); got != 4 {
			t.Errorf("requests = %d, want 4", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), "rejected-token")
	})
}

// TestClientUnauthorizedClockRollbackProbes checks that moving the clock before the 401 time permits a probe request.
func TestClientUnauthorizedClockRollbackProbes(t *testing.T) {
	t.Parallel()

	start := clientTestStart()
	base := testclock.New(start)
	clk := &quotaTestOffsetClock{base: base}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	f := newCredentialsFixture(t, "ok", "rejected-token\n")
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
	if err := c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
		t.Fatalf("first Get error = %v, want ErrAuth", err)
	}
	clk.add(-8 * time.Hour)

	page, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("Get after clock rollback: %v", err)
	}
	if string(page.Body) != `{"ok":true}` {
		t.Errorf("body after clock rollback = %q", page.Body)
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests after rollback = %d, want 2", got)
	}
	credentialsAssertNoSecrets(t, logs.String(), "rejected-token")
}

// TestClientConcurrentAuthenticateKeepsNewPause checks that two Authenticate calls yielding the same credential do not clear a pause started between them.
func TestClientConcurrentAuthenticateKeepsNewPause(t *testing.T) {
	t.Parallel()

	start := clientTestStart()
	clk := testclock.New(start)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
	}))
	defer srv.Close()

	f := newCredentialsFixture(t, "ok", "old-token\n")
	gate := filepath.Join(f.dir, "gate")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatalf("mkfifo gate: %v", err)
	}
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
	if err := c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate old: %v", err)
	}

	writeCredentialsFile(t, f.control, "gated")
	writeCredentialsFile(t, f.tokenFile, "new-token\n")
	firstResult := make(chan error, 1)
	go func() {
		firstResult <- c.Authenticate(ctx)
	}()
	credentialsWaitFile(t, f.markerFile)

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { credentialsReleaseGate(t, gate) })
	}
	defer release()

	writeCredentialsFile(t, f.control, "ok")
	if err := c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate new: %v", err)
	}
	_, err := c.Get(ctx, "/repos/acme/repo", nil)
	var rl *RateLimited
	if !errors.As(err, &rl) {
		t.Fatalf("Get error = %v, want *RateLimited", err)
	}
	wantUntil := start.Add(time.Minute)
	if until, paused := c.Pause(); !paused || !until.Equal(wantUntil) {
		t.Fatalf("Pause = (%v, %v), want (%v, true)", until, paused, wantUntil)
	}

	release()
	if err := credentialsWaitResult(t, firstResult, "gated Authenticate"); err != nil {
		t.Fatalf("gated Authenticate: %v", err)
	}
	if until, paused := c.Pause(); !paused || !until.Equal(wantUntil) {
		t.Errorf("Pause after gated Authenticate = (%v, %v), want (%v, true)", until, paused, wantUntil)
	}
	credentialsAssertNoSecrets(t, logs.String(), "old-token", "new-token")
}

// TestClientNewCredentialClearsPauseAndQuota checks that Authenticate with a different credential clears a rate-limit pause and Low.
func TestClientNewCredentialClearsPauseAndQuota(t *testing.T) {
	t.Parallel()

	start := clientTestStart()
	clk := testclock.New(start)
	reset := start.Add(time.Hour)
	var newMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if newMode.Load() {
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "4999")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		w.Header().Set("X-RateLimit-Limit", "100")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
	}))
	defer srv.Close()

	f := newCredentialsFixture(t, "ok", "paused-token\n")
	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "")
	if err := c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate old: %v", err)
	}
	_, err := c.Get(ctx, "/repos/acme/repo", nil)
	var rl *RateLimited
	if !errors.As(err, &rl) {
		t.Fatalf("Get error = %v, want *RateLimited", err)
	}
	if until, paused := c.Pause(); !paused || !until.Equal(reset) {
		t.Fatalf("Pause = (%v, %v), want (%v, true)", until, paused, reset)
	}
	if until, low := c.Low(); !low || !until.Equal(reset) {
		t.Fatalf("Low = (%v, %v), want (%v, true)", until, low, reset)
	}

	writeCredentialsFile(t, f.tokenFile, "fresh-token\n")
	newMode.Store(true)
	if err = c.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate new: %v", err)
	}
	if until, paused := c.Pause(); paused || !until.IsZero() {
		t.Errorf("Pause after new credential = (%v, %v), want not paused", until, paused)
	}
	if until, low := c.Low(); low || !until.IsZero() {
		t.Errorf("Low after new credential = (%v, %v), want false", until, low)
	}
	page, err := c.Get(ctx, "/repos/acme/repo", nil)
	if err != nil {
		t.Fatalf("Get after new credential: %v", err)
	}
	if string(page.Body) != `{"ok":true}` {
		t.Errorf("body = %q", page.Body)
	}
	credentialsAssertNoSecrets(t, logs.String(), "paused-token", "fresh-token")
}

// TestClientRedirectStopsWhenQuotaExhausted checks that a redirect response exhausting the quota is not followed.
func TestClientRedirectStopsWhenQuotaExhausted(t *testing.T) {
	t.Parallel()

	start := clientTestStart()
	clk := testclock.New(start)
	reset := start.Add(time.Hour)
	var (
		mu    sync.Mutex
		paths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		if r.URL.Path == "/a" {
			w.Header().Set("Location", "/b")
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, Clock: clk}, clientTestToken)
	_, err := c.Get(ctx, "/a", nil)
	var rl *RateLimited
	if !errors.As(err, &rl) {
		t.Fatalf("Get error = %v, want *RateLimited", err)
	}
	if !rl.Until.Equal(reset) {
		t.Errorf("Until = %v, want %v", rl.Until, reset)
	}
	if until, paused := c.Pause(); !paused || !until.Equal(reset) {
		t.Errorf("Pause = (%v, %v), want (%v, true)", until, paused, reset)
	}
	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	mu.Unlock()
	if !slices.Equal(gotPaths, []string{"/a"}) {
		t.Errorf("requested paths = %v, want [/a]", gotPaths)
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientRejects304WithoutCondition checks that a 304 to an unconditional request returns ErrUnavailable.
func TestClientRejects304WithoutCondition(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, Clock: testclock.New(clientTestStart())}, clientTestToken)
	_, err := c.Get(ctx, "/x", nil)
	if err == nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Get error = %v, want ErrUnavailable", err)
	}
	for _, want := range []string{"/x", "HTTP 304"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("server hits = %d, want 1", got)
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientNotModifiedLinkUpdatesCache checks that a 304 Link header sets Next and updates the cache, while a 304 without Link keeps the cached Next.
func TestClientNotModifiedLinkUpdatesCache(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		step        int
		ifNoneMatch []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ifNoneMatch = append(ifNoneMatch, r.Header.Get("If-None-Match"))
		step++
		current := step
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch current {
		case 1:
			w.Header().Set("ETag", `"list-etag"`)
			_, _ = io.WriteString(w, `["item"]`)
		case 2:
			w.Header().Set("Link", `</list?page=2>; rel="next"`)
			w.WriteHeader(http.StatusNotModified)
		case 3:
			w.WriteHeader(http.StatusNotModified)
		case 4:
			w.Header().Set("Link", `</list?page=3>; rel="next"`)
			w.WriteHeader(http.StatusNotModified)
		default:
			w.WriteHeader(http.StatusNotModified)
		}
	}))
	defer srv.Close()

	ctx, logs := credentialsContext()
	c := clientTestNew(t, Options{API: srv.URL, Clock: testclock.New(clientTestStart())}, clientTestToken)

	first, err := c.Get(ctx, "/list", nil)
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	if first.Next != "" || !first.Modified {
		t.Fatalf("first page = %+v, want modified last page", first)
	}
	steps := []struct {
		wantNext string
	}{
		{wantNext: srv.URL + "/list?page=2"},
		{wantNext: srv.URL + "/list?page=2"},
		{wantNext: srv.URL + "/list?page=3"},
		{wantNext: srv.URL + "/list?page=3"},
	}
	for i, tc := range steps {
		page, err := c.Get(ctx, "/list", nil)
		if err != nil {
			t.Fatalf("Get %d: %v", i+2, err)
		}
		if page.Modified {
			t.Errorf("Get %d Modified = true, want false", i+2)
		}
		if !bytes.Equal(page.Body, first.Body) {
			t.Errorf("Get %d body = %s, want %s", i+2, page.Body, first.Body)
		}
		if page.Next != tc.wantNext {
			t.Errorf("Get %d Next = %q, want %q", i+2, page.Next, tc.wantNext)
		}
	}
	mu.Lock()
	gotHeaders := append([]string(nil), ifNoneMatch...)
	mu.Unlock()
	wantHeaders := []string{"", `"list-etag"`, `"list-etag"`, `"list-etag"`, `"list-etag"`}
	if !slices.Equal(gotHeaders, wantHeaders) {
		t.Errorf("If-None-Match sequence = %v, want %v", gotHeaders, wantHeaders)
	}
	credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
}

// TestClientSanitizesCredentialEchoes checks that a credential echoed in a GitHub message or transport error is redacted from errors and logs.
func TestClientSanitizesCredentialEchoes(t *testing.T) {
	t.Parallel()

	t.Run("response message", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprintf(w, `{"message":"echo %s"}`, auth)
		}))
		defer srv.Close()

		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: srv.URL, Clock: testclock.New(clientTestStart())}, clientTestToken)
		_, err := c.Get(ctx, "/repos/acme/repo", nil)
		if err == nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Get error = %v, want ErrUnavailable", err)
		}
		credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
		credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
		if !strings.Contains(err.Error(), "[masked]") {
			t.Errorf("error %q does not contain the redaction placeholder", err)
		}
		records := clientTestLogRecords(t, logs)
		failure := clientTestFindReadLog(t, records, "WARN", "/repos/acme/repo", http.StatusInternalServerError)
		if failure["error"] == nil || !strings.Contains(fmt.Sprint(failure["error"]), "[masked]") {
			t.Errorf("log error = %v, want redaction placeholder", failure["error"])
		}
	})

	t.Run("transport error", func(t *testing.T) {
		t.Parallel()

		rt := clientTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  req.Method,
				URL: req.URL.String(),
				Err: fmt.Errorf("proxy rejected %s", req.Header.Get("Authorization")),
			}
		})
		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{
			API:   "http://127.0.0.1:1",
			HTTP:  &http.Client{Transport: rt},
			Clock: testclock.New(clientTestStart()),
		}, clientTestToken)
		_, err := c.Get(ctx, "/repos/acme/repo", nil)
		if err == nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Get error = %v, want ErrUnavailable", err)
		}
		credentialsAssertNoSecrets(t, err.Error(), clientTestToken)
		credentialsAssertNoSecrets(t, logs.String(), clientTestToken)
		if !strings.Contains(err.Error(), "[masked]") {
			t.Errorf("error %q does not contain the redaction placeholder", err)
		}
		records := clientTestLogRecords(t, logs)
		failure := clientTestFindReadLog(t, records, "WARN", "/repos/acme/repo", 0)
		if failure["error"] == nil || !strings.Contains(fmt.Sprint(failure["error"]), "[masked]") {
			t.Errorf("log error = %v, want redaction placeholder", failure["error"])
		}
	})
}
