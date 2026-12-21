package external

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type seqRequest struct {
	method      string
	path        string
	query       string
	auth        string
	ifNoneMatch string
	accept      string
	apiVersion  string
	userAgent   string
	status      int
}

type seqLog struct {
	mu       sync.Mutex
	requests []seqRequest
}

func (l *seqLog) record(r *http.Request) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, seqRequest{
		method:      r.Method,
		path:        r.URL.Path,
		query:       r.URL.RawQuery,
		auth:        r.Header.Get("Authorization"),
		ifNoneMatch: r.Header.Get("If-None-Match"),
		accept:      r.Header.Get("Accept"),
		apiVersion:  r.Header.Get("X-GitHub-Api-Version"),
		userAgent:   r.Header.Get("User-Agent"),
	})
	return len(l.requests) - 1
}

func (l *seqLog) setStatus(index, status int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index >= 0 && index < len(l.requests) {
		l.requests[index].status = status
	}
}

func (l *seqLog) snapshot() []seqRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]seqRequest(nil), l.requests...)
}

type seqWriter struct {
	http.ResponseWriter
	log   *seqLog
	index int
	wrote bool
}

func (w *seqWriter) WriteHeader(status int) {
	if !w.wrote {
		w.wrote = true
		w.log.setStatus(w.index, status)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *seqWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *seqWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func newSeqServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *seqLog) {
	t.Helper()
	log := &seqLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := log.record(r)
		sw := &seqWriter{ResponseWriter: w, log: log, index: index}
		handler(sw, r)
		if !sw.wrote {
			sw.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(server.Close)
	return server, log
}

func writeSeqJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func assertSeqRequest(t *testing.T, index int, got seqRequest, method, path string, query url.Values, auth, ifNoneMatch string, status int) {
	t.Helper()
	if got.method != method || got.path != path {
		t.Errorf("request[%d] = %s %s, want %s %s", index, got.method, got.path, method, path)
	}
	if query == nil {
		if got.query != "" {
			t.Errorf("request[%d] query = %q, want empty", index, got.query)
		}
	} else if want := query.Encode(); got.query != want {
		t.Errorf("request[%d] query = %q, want %q", index, got.query, want)
	}
	if got.auth != auth {
		t.Errorf("request[%d] Authorization = %q, want %q", index, got.auth, auth)
	}
	if got.ifNoneMatch != ifNoneMatch {
		t.Errorf("request[%d] If-None-Match = %q, want %q", index, got.ifNoneMatch, ifNoneMatch)
	}
	if got.accept != "application/vnd.github+json" {
		t.Errorf("request[%d] Accept = %q, want GitHub JSON media type", index, got.accept)
	}
	if got.apiVersion != github.DefaultAPIVersion {
		t.Errorf("request[%d] X-GitHub-Api-Version = %q, want %q", index, got.apiVersion, github.DefaultAPIVersion)
	}
	if got.userAgent != github.DefaultUserAgent {
		t.Errorf("request[%d] User-Agent = %q, want %q", index, got.userAgent, github.DefaultUserAgent)
	}
	if got.status != status {
		t.Errorf("request[%d] status = %d, want %d", index, got.status, status)
	}
}

// TestRequestSequenceConditionalIncrementalListing records the request
// sequence for conditional If-None-Match reads, 304 responses without Link and
// since-based incremental pagination.
func TestRequestSequenceConditionalIncrementalListing(t *testing.T) {
	t.Parallel()

	t.Run("304 without Link probes next page", func(t *testing.T) {
		t.Parallel()

		f := newListFixture(t)
		addListPulls(t, f.server, secondsFrom(listStart, 100))
		query := url.Values{"state": {"open"}, "per_page": {"100"}}

		first, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query)
		if err != nil {
			t.Fatalf("first listAll: %v", err)
		}
		if len(first) != 100 {
			t.Fatalf("first len = %d, want 100", len(first))
		}
		second, err := listAll[listedPull](t.Context(), f.m.gh, listPullPath, query)
		if err != nil {
			t.Fatalf("second listAll: %v", err)
		}
		if !reflect.DeepEqual(second, first) {
			t.Fatalf("second listAll = %+v, want %+v", second, first)
		}

		reqs := f.server.Requests()
		if len(reqs) != 3 {
			t.Fatalf("requests = %d, want 3", len(reqs))
		}
		wantQueries := []url.Values{
			{"state": {"open"}, "per_page": {"100"}},
			{"state": {"open"}, "per_page": {"100"}},
			{"state": {"open"}, "per_page": {"100"}, "page": {"2"}},
		}
		wantStatuses := []int{http.StatusOK, http.StatusNotModified, http.StatusOK}
		for i, req := range reqs {
			if req.Method != http.MethodGet || req.Path != listPullPath {
				t.Errorf("request[%d] = %s %s, want GET %s", i, req.Method, req.Path, listPullPath)
			}
			if got := requestQuery(t, req); !reflect.DeepEqual(got, wantQueries[i]) {
				t.Errorf("request[%d] query = %q, want %q", i, req.Query, wantQueries[i].Encode())
			}
			if req.Status != wantStatuses[i] {
				t.Errorf("request[%d] status = %d, want %d", i, req.Status, wantStatuses[i])
			}
			if req.Header.Get("Authorization") != "" {
				t.Errorf("request[%d] fakegithub returned Authorization header", i)
			}
			if i == 1 {
				if req.Header.Get("If-None-Match") == "" {
					t.Errorf("request[%d] has no If-None-Match", i)
				}
			} else if req.Header.Get("If-None-Match") != "" {
				t.Errorf("request[%d] If-None-Match = %q, want empty", i, req.Header.Get("If-None-Match"))
			}
		}
	})

	t.Run("since incremental pagination", func(t *testing.T) {
		t.Parallel()

		f := newListFixture(t)
		addListIssues(t, f.server, secondsFrom(listStart, 250))
		since := listStart.Add(700 * time.Millisecond)
		query := url.Values{"state": {"all"}}

		first, err := listUpdated(t.Context(), f.m.gh, listIssuePath, query, since, issueUpdated)
		if err != nil {
			t.Fatalf("first listUpdated: %v", err)
		}
		second, err := listUpdated(t.Context(), f.m.gh, listIssuePath, query, since, issueUpdated)
		if err != nil {
			t.Fatalf("second listUpdated: %v", err)
		}
		if len(first) != 252 || !reflect.DeepEqual(second, first) {
			t.Fatalf("results = %d/%d entries, want identical 252 entries", len(first), len(second))
		}

		reqs := f.server.Requests()
		if len(reqs) != 6 {
			t.Fatalf("requests = %d, want 6", len(reqs))
		}
		wantSinces := []string{
			listStart.Format(time.RFC3339),
			listStart.Add(100 * time.Second).Format(time.RFC3339),
			listStart.Add(199 * time.Second).Format(time.RFC3339),
		}
		for i, req := range reqs {
			if req.Method != http.MethodGet || req.Path != listIssuePath {
				t.Errorf("request[%d] = %s %s, want GET %s", i, req.Method, req.Path, listIssuePath)
			}
			q := requestQuery(t, req)
			wantQuery := url.Values{
				"state":     {"all"},
				"sort":      {"updated"},
				"direction": {"asc"},
				"per_page":  {"100"},
				"since":     {wantSinces[i%3]},
			}
			if !reflect.DeepEqual(q, wantQuery) {
				t.Errorf("request[%d] query = %q, want %q", i, req.Query, wantQuery.Encode())
			}
			wantStatus := http.StatusOK
			if i >= 3 {
				wantStatus = http.StatusNotModified
				if req.Header.Get("If-None-Match") == "" {
					t.Errorf("request[%d] has no If-None-Match", i)
				}
			} else if req.Header.Get("If-None-Match") != "" {
				t.Errorf("request[%d] If-None-Match = %q, want empty", i, req.Header.Get("If-None-Match"))
			}
			if req.Status != wantStatus {
				t.Errorf("request[%d] status = %d, want %d", i, req.Status, wantStatus)
			}
		}
	})
}

// TestRequestSequenceUnauthorizedBlockAndProbe records the two-request 401
// sequence: reject once, block for ten minutes without requests, then probe.
func TestRequestSequenceUnauthorizedBlockAndProbe(t *testing.T) {
	t.Parallel()

	const (
		path       = "/repos/example/app"
		bearerAuth = "Bearer devflow-test-token"
	)
	var (
		mu   sync.Mutex
		fail = true
	)
	server, log := newSeqServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		currentFail := fail
		mu.Unlock()
		if currentFail {
			writeSeqJSON(w, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
			return
		}
		w.Header().Set("ETag", `"probe-etag"`)
		writeSeqJSON(w, http.StatusOK, `{"id":42,"full_name":"example/app"}`)
	})
	clk := testclock.New(fixtureStart)
	m := newModule(Options{Clock: clk, GitHubAPI: server.URL, GH: testdataGH(t)}, nil)
	t.Cleanup(m.gh.CloseIdleConnections)
	query := url.Values{"state": {"open"}}

	_, err := readGitHubPage(t.Context(), m, path, query)
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Fatalf("401 read error = %v, want external-unavailable", err)
	} else if detail := boundaryDetail(t, err); detail != "GitHub login problem: GitHub login expired, reading /repos/example/app returned HTTP 401: Bad credentials" {
		t.Fatalf("401 detail = %q", detail)
	}
	if got := len(log.snapshot()); got != 1 {
		t.Fatalf("requests after 401 = %d, want 1", got)
	}

	const blockedDetail = "GitHub login problem: GitHub login has expired; no more requests will be sent before reading /repos/example/app, log in again"
	blocked := func() {
		t.Helper()
		_, readErr := readGitHubPage(t.Context(), m, path, query)
		if code, ok := apperr.CodeOf(readErr); !ok || code != apperr.ExternalUnavailable {
			t.Fatalf("blocked read error = %v, want external-unavailable", readErr)
		}
		if detail := boundaryDetail(t, readErr); detail != blockedDetail {
			t.Fatalf("blocked detail = %q, want %q", detail, blockedDetail)
		}
		if got := len(log.snapshot()); got != 1 {
			t.Fatalf("requests while blocked = %d, want 1", got)
		}
	}
	blocked()
	clk.Advance(10*time.Minute - time.Second)
	blocked()

	mu.Lock()
	fail = false
	mu.Unlock()
	clk.Advance(time.Second)
	page, err := readGitHubPage(t.Context(), m, path, query)
	if err != nil {
		t.Fatalf("probe read: %v", err)
	}
	if !page.Modified || !strings.Contains(string(page.Body), `"id":42`) {
		t.Errorf("probe page = modified %v body %q, want repository", page.Modified, page.Body)
	}

	reqs := log.snapshot()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	assertSeqRequest(t, 0, reqs[0], http.MethodGet, path, query, bearerAuth, "", http.StatusUnauthorized)
	assertSeqRequest(t, 1, reqs[1], http.MethodGet, path, query, bearerAuth, "", http.StatusOK)
}

func boundaryDetail(t *testing.T, err error) string {
	t.Helper()
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("error %T = %v, want *apperr.Error", err, err)
	}
	return appErr.Detail
}

type signalReadBody struct {
	io.ReadCloser
	once   *sync.Once
	signal chan struct{}
}

func (b *signalReadBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.once.Do(func() { close(b.signal) })
	}
	return n, err
}

// TestReadTotalDeadlineSpansRedirectAndBody checks that the 20-second total
// external read deadline runs on the injected clock and covers both redirect
// following and response body reading.
func TestReadTotalDeadlineSpansRedirectAndBody(t *testing.T) {
	t.Parallel()

	clk := testclock.New(fixtureStart)
	redirectStarted := make(chan struct{})
	finalStarted := make(chan struct{})
	releaseRedirect := make(chan struct{})
	stop := make(chan struct{})
	var (
		redirectOnce sync.Once
		releaseOnce  sync.Once
		finalOnce    sync.Once
		stopOnce     sync.Once
	)
	release := func() { releaseOnce.Do(func() { close(releaseRedirect) }) }
	stopServer := func() { stopOnce.Do(func() { close(stop) }) }
	server, log := newSeqServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/app/old":
			redirectOnce.Do(func() { close(redirectStarted) })
			select {
			case <-releaseRedirect:
			case <-stop:
				return
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Location", "/repos/example/app/new?page=2")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, "moved")
		case "/repos/example/app/new":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":42`)
			w.(http.Flusher).Flush()
			finalOnce.Do(func() { close(finalStarted) })
			select {
			case <-r.Context().Done():
			case <-stop:
			}
		default:
			http.NotFound(w, r)
		}
	})
	t.Cleanup(release)
	t.Cleanup(stopServer)

	bodyReadStarted := make(chan struct{})
	var bodyReadOnce sync.Once
	transport := moduleRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil || resp == nil {
			return resp, err
		}
		if req.URL.Path == "/repos/example/app/new" && resp.Body != nil {
			resp.Body = &signalReadBody{ReadCloser: resp.Body, once: &bodyReadOnce, signal: bodyReadStarted}
		}
		return resp, nil
	})
	opts := Options{Clock: clk, GitHubAPI: server.URL, GH: testdataGH(t)}
	m := newModule(opts, nil)
	if m.gh != nil {
		m.gh.CloseIdleConnections()
	}
	m.gh = newTestGitHubCore(t, opts, func(cfg *github.CoreConfig) {
		cfg.HTTPClient = &http.Client{Transport: transport}
	})
	t.Cleanup(m.gh.CloseIdleConnections)
	query := url.Values{"state": {"open"}}
	result := make(chan error, 1)
	go func() {
		_, err := readGitHubPage(context.Background(), m, "/repos/example/app/old", query)
		result <- err
	}()

	select {
	case <-redirectStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("redirect request did not start")
	}
	clk.Advance(15 * time.Second)
	release()
	select {
	case <-finalStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("redirect target did not start")
	}
	select {
	case <-bodyReadStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("response body read did not start")
	}
	clk.Advance(4 * time.Second)
	select {
	case err := <-result:
		t.Fatalf("read returned at 19s: %v", err)
	default:
	}
	clk.Advance(time.Second)
	var readErr error
	select {
	case readErr = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("read did not time out at 20 seconds")
	}

	if !clk.Now().Equal(fixtureStart.Add(20 * time.Second)) {
		t.Errorf("clock = %v, want %v", clk.Now(), fixtureStart.Add(20*time.Second))
	}
	if code, ok := apperr.CodeOf(readErr); !ok || code != apperr.ExternalUnavailable {
		t.Fatalf("timeout error = %v, want external-unavailable", readErr)
	}
	const wantDetail = "GitHub is temporarily unavailable: reading /repos/example/app/old timed out (20s)"
	if detail := boundaryDetail(t, readErr); detail != wantDetail {
		t.Errorf("timeout detail = %q, want %q", detail, wantDetail)
	}
	var restErr *github.Error
	if !errors.As(readErr, &restErr) || restErr == nil {
		t.Fatalf("timeout error %v does not preserve *github.Error cause", readErr)
	}
	if restErr.Kind != github.GitHub || restErr.Message != "GitHub request timed out" || restErr.Status != http.StatusOK {
		t.Errorf("rest timeout error = kind %q status %d message %q", restErr.Kind, restErr.Status, restErr.Message)
	}

	reqs := log.snapshot()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	assertSeqRequest(t, 0, reqs[0], http.MethodGet, "/repos/example/app/old", query, "Bearer devflow-test-token", "", http.StatusFound)
	assertSeqRequest(t, 1, reqs[1], http.MethodGet, "/repos/example/app/new", url.Values{"page": {"2"}}, "Bearer devflow-test-token", "", http.StatusOK)
}

// TestReadResponseBodyLimit checks that a GitHub response over 64 MiB fails
// the external read with the bounded-body error and one recorded request.
func TestReadResponseBodyLimit(t *testing.T) {
	if github.MaxResponseBodyBytes != 64<<20 {
		t.Fatalf("MaxResponseBodyBytes = %d, want 64 MiB", github.MaxResponseBodyBytes)
	}
	const bodySize = github.MaxResponseBodyBytes + 1
	stop := make(chan struct{})
	var stopOnce sync.Once
	server, log := newSeqServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/example/app" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.FormatInt(bodySize, 10))
		w.WriteHeader(http.StatusOK)
		chunk := make([]byte, 32*1024)
		for i := range chunk {
			chunk[i] = 'x'
		}
		remaining := int64(bodySize)
		for remaining > 0 {
			select {
			case <-stop:
				return
			default:
			}
			n := int64(len(chunk))
			if n > remaining {
				n = remaining
			}
			if _, err := w.Write(chunk[:n]); err != nil {
				return
			}
			remaining -= n
		}
	})
	t.Cleanup(func() { stopOnce.Do(func() { close(stop) }) })
	clk := testclock.New(fixtureStart)
	m := newModule(Options{Clock: clk, GitHubAPI: server.URL, GH: testdataGH(t)}, nil)
	t.Cleanup(m.gh.CloseIdleConnections)
	query := url.Values{"state": {"open"}}

	_, err := readGitHubPage(context.Background(), m, "/repos/example/app", query)
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Fatalf("oversized read error = %v, want external-unavailable", err)
	}
	const wantDetail = "GitHub is temporarily unavailable: response body for /repos/example/app is too large (limit 67108864 bytes)"
	if detail := boundaryDetail(t, err); detail != wantDetail {
		t.Errorf("oversized detail = %q, want %q", detail, wantDetail)
	}
	var restErr *github.Error
	if !errors.As(err, &restErr) || restErr == nil {
		t.Fatalf("oversized error %v does not preserve *github.Error cause", err)
	}
	if restErr.Kind != github.GitHub || restErr.Status != http.StatusOK || !strings.Contains(restErr.Message, "too large (limit 67108864 bytes)") {
		t.Errorf("rest oversized error = kind %q status %d message %q", restErr.Kind, restErr.Status, restErr.Message)
	}
	reqs := log.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	assertSeqRequest(t, 0, reqs[0], http.MethodGet, "/repos/example/app", query, "Bearer devflow-test-token", "", http.StatusOK)
}

// TestReadCredentialChangeIsolatesCacheScope checks that rotating the
// credential clears state and switches cache scope: the new token misses the
// old token's ETag entry, and rotating back still revalidates the old entry.
func TestReadCredentialChangeIsolatesCacheScope(t *testing.T) {
	t.Parallel()

	const (
		oldToken   = "scope-old-token"
		freshToken = "scope-fresh-token"
		path       = "/repos/example/app"
		oldETag    = `"scope-old-token-etag"`
		freshETag  = `"scope-fresh-token-etag"`
	)
	clk := testclock.New(fixtureStart)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(oldToken+"\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	script := tokenWriteScript(t, "gh", "#!/bin/sh\ncat "+originShellQuote(tokenFile)+"\n")
	server, log := newSeqServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		etag := oldETag
		body := `{"full_name":"example/app","credential":"` + oldToken + `"}`
		if r.Header.Get("Authorization") == "Bearer "+freshToken {
			etag = freshETag
			body = `{"full_name":"example/app","credential":"` + freshToken + `"}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	})
	m := newModule(Options{Clock: clk, GitHubAPI: server.URL, GH: script}, nil)
	t.Cleanup(m.gh.CloseIdleConnections)

	read := func(wantModified bool, wantBody string) {
		t.Helper()
		page, err := readGitHubPage(t.Context(), m, path, nil)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if page.Modified != wantModified {
			t.Errorf("Modified = %v, want %v", page.Modified, wantModified)
		}
		if !strings.Contains(string(page.Body), wantBody) {
			t.Errorf("body = %s, want %s", page.Body, wantBody)
		}
	}
	read(true, oldToken)
	read(false, oldToken)

	if err := os.WriteFile(tokenFile, []byte(freshToken+"\n"), 0o600); err != nil {
		t.Fatalf("write fresh token: %v", err)
	}
	if err := m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate fresh: %v", err)
	}
	read(true, freshToken)
	read(false, freshToken)

	if err := os.WriteFile(tokenFile, []byte(oldToken+"\n"), 0o600); err != nil {
		t.Fatalf("restore old token: %v", err)
	}
	if err := m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate old: %v", err)
	}
	read(false, oldToken)

	reqs := log.snapshot()
	if len(reqs) != 5 {
		t.Fatalf("requests = %d, want 5", len(reqs))
	}
	wantAuths := []string{"Bearer " + oldToken, "Bearer " + oldToken, "Bearer " + freshToken, "Bearer " + freshToken, "Bearer " + oldToken}
	wantConditionals := []string{"", oldETag, "", freshETag, oldETag}
	wantStatuses := []int{http.StatusOK, http.StatusNotModified, http.StatusOK, http.StatusNotModified, http.StatusNotModified}
	for i, req := range reqs {
		assertSeqRequest(t, i, req, http.MethodGet, path, nil, wantAuths[i], wantConditionals[i], wantStatuses[i])
	}
}

// TestReadErrorTextRedactsQueryAndCredential checks that live HTTP failures do
// not leak query secrets or credentials in returned or caused error text.
func TestReadErrorTextRedactsQueryAndCredential(t *testing.T) {
	t.Parallel()

	const (
		bearerSecret = "integration-secret-token"
		querySecret  = "raw-query-secret"
		path         = "/repos/example/app"
	)
	script := tokenWriteScript(t, "gh", "#!/bin/sh\nprintf '"+bearerSecret+"\\n'\n")
	server, log := newSeqServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeSeqJSON(w, http.StatusBadGateway, `{"message":"Bad Gateway at /repos/example/app?access_token=`+querySecret+` with token `+bearerSecret+`"}`)
	})
	m := newModule(Options{Clock: testclock.New(fixtureStart), GitHubAPI: server.URL, GH: script}, nil)
	t.Cleanup(m.gh.CloseIdleConnections)
	query := url.Values{"access_token": {querySecret}}

	_, err := readGitHubPage(t.Context(), m, path, query)
	if err == nil {
		t.Fatal("read succeeded, want 502 error")
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Fatalf("error = %v, want external-unavailable", err)
	}
	const wantDetail = "GitHub is temporarily unavailable: reading /repos/example/app returned HTTP 502: Bad Gateway at /repos/example/app with token [masked]"
	if detail := boundaryDetail(t, err); detail != wantDetail {
		t.Errorf("detail = %q, want %q", detail, wantDetail)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("error %T = %v, want *apperr.Error", err, err)
	}
	problem := apperr.Problem(err)
	texts := []string{err.Error(), appErr.Detail, problem.Detail}
	if appErr.Cause != nil {
		texts = append(texts, appErr.Cause.Error())
	}
	for i, text := range texts {
		if strings.Contains(text, bearerSecret) {
			t.Errorf("error text %d = %q leaks credential", i, text)
		}
		if strings.Contains(text, querySecret) {
			t.Errorf("error text %d = %q leaks query secret", i, text)
		}
	}
	if !strings.Contains(problem.Detail, "[masked]") {
		t.Errorf("problem detail = %q, want [masked] placeholder", problem.Detail)
	}

	reqs := log.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	assertSeqRequest(t, 0, reqs[0], http.MethodGet, path, query, "Bearer "+bearerSecret, "", http.StatusBadGateway)
}

// TestBoundaryErrorWordingIntegration checks path, status, recovery-time and
// login/permission wording are preserved through live HTTP boundary errors.
func TestBoundaryErrorWordingIntegration(t *testing.T) {
	t.Parallel()

	script := tokenWriteScript(t, "gh", "#!/bin/sh\nprintf 'wording-token\\n'\n")
	query := url.Values{"state": {"open"}}
	cases := []struct {
		name          string
		status        int
		headers       map[string]string
		body          string
		wantDetail    string
		wantPauseFrom time.Duration
	}{
		{
			name:       "401 login expired",
			status:     http.StatusUnauthorized,
			body:       `{"message":"Bad credentials"}`,
			wantDetail: "GitHub login problem: GitHub login expired, reading /repos/example/app returned HTTP 401: Bad credentials",
		},
		{
			name:       "403 permission denied",
			status:     http.StatusForbidden,
			body:       `{"message":"Resource not accessible"}`,
			wantDetail: "GitHub login problem: permission denied, reading /repos/example/app returned HTTP 403: Resource not accessible",
		},
		{
			name:       "404 not found",
			status:     http.StatusNotFound,
			body:       `{"message":"Not Found"}`,
			wantDetail: "the requested content does not exist on GitHub: reading /repos/example/app returned HTTP 404: Not Found",
		},
		{
			name:          "429 rate limit recovery time",
			status:        http.StatusTooManyRequests,
			headers:       map[string]string{"Retry-After": "120"},
			body:          `{"message":"slow down"}`,
			wantDetail:    "reading /repos/example/app failed: GitHub rate limited (HTTP 429): slow down, expected to recover at " + clock.Local(fixtureStart.Add(2*time.Minute)).Format(time.RFC3339),
			wantPauseFrom: 2 * time.Minute,
		},
		{
			name:       "502 server error",
			status:     http.StatusBadGateway,
			body:       `{"message":"Bad Gateway"}`,
			wantDetail: "GitHub is temporarily unavailable: reading /repos/example/app returned HTTP 502: Bad Gateway",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clk := testclock.New(fixtureStart)
			server, log := newSeqServer(t, func(w http.ResponseWriter, r *http.Request) {
				for key, value := range tc.headers {
					w.Header().Set(key, value)
				}
				writeSeqJSON(w, tc.status, tc.body)
			})
			m := newModule(Options{Clock: clk, GitHubAPI: server.URL, GH: script}, nil)
			t.Cleanup(m.gh.CloseIdleConnections)

			_, err := readGitHubPage(t.Context(), m, "/repos/example/app", query)
			if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
				t.Fatalf("error = %v, want external-unavailable", err)
			}
			if detail := boundaryDetail(t, err); detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", detail, tc.wantDetail)
			}
			problem := apperr.Problem(err)
			if want := apperr.ProblemTypePrefix + string(apperr.ExternalUnavailable); problem.Type != want {
				t.Errorf("problem type = %q, want %q", problem.Type, want)
			}
			if problem.Status != apperr.Status(apperr.ExternalUnavailable) {
				t.Errorf("problem status = %d, want %d", problem.Status, apperr.Status(apperr.ExternalUnavailable))
			}

			if tc.wantPauseFrom > 0 {
				until, paused := m.gh.Pause()
				pauseUntil := fixtureStart.Add(tc.wantPauseFrom)
				if !paused || !until.Equal(pauseUntil) {
					t.Errorf("Pause() = (%v, %v), want (%v, true)", until, paused, pauseUntil)
				}
				reqsBefore := log.snapshot()
				_, secondErr := readGitHubPage(t.Context(), m, "/repos/example/app", query)
				if code, ok := apperr.CodeOf(secondErr); !ok || code != apperr.ExternalUnavailable {
					t.Fatalf("paused read error = %v, want external-unavailable", secondErr)
				}
				wantSecond := "reading /repos/example/app failed: GitHub rate limited: GitHub rate limit exceeded, expected to recover at " + clock.Local(pauseUntil).Format(time.RFC3339)
				if detail := boundaryDetail(t, secondErr); detail != wantSecond {
					t.Errorf("paused detail = %q, want %q", detail, wantSecond)
				}
				if got := len(log.snapshot()); got != len(reqsBefore) {
					t.Errorf("paused read sent a request: %d -> %d", len(reqsBefore), got)
				}
			}

			reqs := log.snapshot()
			if len(reqs) != 1 {
				t.Fatalf("requests = %d, want 1", len(reqs))
			}
			assertSeqRequest(t, 0, reqs[0], http.MethodGet, "/repos/example/app", query, "Bearer wording-token", "", tc.status)
		})
	}
}

// TestConcurrentReadsAcrossProjectsAndParts runs issue, comment and pull
// reads for two projects concurrently against one shared Core and cache.
func TestConcurrentReadsAcrossProjectsAndParts(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	const secondProject = "example/other"
	f.server.SetRepo(secondProject, fakegithub.Repo{ID: 2})
	secondID := addProject(t, f.m, Project{
		Name: secondProject, Target: "main", Baseline: "base", RegisteredAt: issueStart,
	}, "/clone2")
	f.server.SetIssue(issueProjectName, fakegithub.Issue{
		Number: 2, Title: "issue", CreatedAt: issueStart, UpdatedAt: issueStart,
	})
	f.server.SetIssue(secondProject, fakegithub.Issue{
		Number: 2, Title: "issue", CreatedAt: issueStart, UpdatedAt: issueStart,
	})
	f.server.AddComment(issueProjectName, 2, "hello")
	f.server.AddComment(secondProject, 2, "hello")
	f.server.SetPullRequest(issueProjectName, fakegithub.PullRequest{
		Number: 1, Title: "pull", Head: "feature", CreatedAt: issueStart, UpdatedAt: issueStart,
	})
	f.server.SetPullRequest(secondProject, fakegithub.PullRequest{
		Number: 1, Title: "pull", Head: "feature", CreatedAt: issueStart, UpdatedAt: issueStart,
	})

	parts := make(map[string]part)
	for _, p := range f.m.parts {
		switch p.name {
		case "issues", "comments", "pulls":
			parts[p.name] = p
		}
	}
	partNames := make([]string, 0, len(parts))
	for name := range parts {
		partNames = append(partNames, name)
	}
	sort.Strings(partNames)
	if len(partNames) != 3 {
		t.Fatalf("selected parts = %v, want issues, comments, pulls", partNames)
	}

	type readTask struct {
		project string
		part    string
		p       part
		in      roundInput
	}
	var tasks []readTask
	for _, id := range []ProjectID{f.id, secondID} {
		project, err := f.m.Get(f.m.db, id)
		if err != nil {
			t.Fatalf("Get project %d: %v", id, err)
		}
		for _, name := range partNames {
			in, err := f.m.loadRound(t.Context(), id)
			if err != nil {
				t.Fatalf("loadRound(%s): %v", project.Name, err)
			}
			tasks = append(tasks, readTask{project: project.Name, part: name, p: parts[name], in: in})
		}
	}

	runWave := func() {
		t.Helper()
		start := make(chan struct{})
		errs := make(chan error, len(tasks))
		var wg sync.WaitGroup
		for _, task := range tasks {
			wg.Add(1)
			go func(task readTask) {
				defer wg.Done()
				<-start
				a, err := task.p.read(context.Background(), task.in)
				if err == nil && a == nil {
					err = fmt.Errorf("%s %s read returned no apply", task.project, task.part)
				}
				if err != nil {
					err = fmt.Errorf("%s %s: %w", task.project, task.part, err)
				}
				errs <- err
			}(task)
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent read: %v", err)
			}
		}
	}

	runWave()
	first := f.server.Requests()
	if len(first) != len(tasks) {
		t.Fatalf("first wave requests = %d, want %d", len(first), len(tasks))
	}
	wantPaths := map[string]bool{
		"/repos/" + issueProjectName + "/issues":          true,
		"/repos/" + issueProjectName + "/issues/comments": true,
		"/repos/" + issueProjectName + "/pulls":           true,
		"/repos/" + secondProject + "/issues":             true,
		"/repos/" + secondProject + "/issues/comments":    true,
		"/repos/" + secondProject + "/pulls":              true,
	}
	for i, req := range first {
		if req.Method != http.MethodGet || !wantPaths[req.Path] || !req.Modelled {
			t.Errorf("first wave request[%d] = %s %s modelled=%v", i, req.Method, req.Path, req.Modelled)
		}
		if req.Status != http.StatusOK {
			t.Errorf("first wave request[%d] status = %d, want 200", i, req.Status)
		}
	}

	runWave()
	all := f.server.Requests()
	if len(all) != 2*len(tasks) {
		t.Fatalf("total requests = %d, want %d", len(all), 2*len(tasks))
	}
	second := all[len(tasks):]
	for i, req := range second {
		if req.Method != http.MethodGet || !wantPaths[req.Path] || !req.Modelled {
			t.Errorf("second wave request[%d] = %s %s modelled=%v", i, req.Method, req.Path, req.Modelled)
		}
		if req.Status != http.StatusNotModified {
			t.Errorf("second wave request[%d] status = %d, want 304", i, req.Status)
		}
		if req.Header.Get("If-None-Match") == "" {
			t.Errorf("second wave request[%d] has no If-None-Match", i)
		}
	}
}
