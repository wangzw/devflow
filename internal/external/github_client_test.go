package external

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type moduleTokenSourceFunc func(context.Context) (string, error)

func (f moduleTokenSourceFunc) Token(ctx context.Context) (string, error) {
	return f(ctx)
}

type moduleRoundTripFunc func(*http.Request) (*http.Response, error)

func (f moduleRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// TestModuleCoreConfiguration checks that the shared Core keeps the old
// configuration error behavior and accepts injected credentials and clients.
func TestModuleCoreConfiguration(t *testing.T) {
	t.Parallel()

	clk := testclock.New(testModuleNow)
	valid := newModule(Options{Clock: clk, GitHubAPI: "https://api.github.com/api/v3"}, nil)
	if valid.initErr != nil || valid.gh == nil {
		t.Fatalf("newModule(valid) = gh %v, error %v; want configured Core", valid.gh, valid.initErr)
	}
	for _, target := range []string{
		"https://ghe.example.test/api/v3",
		"http://api.github.com",
		"ftp://api.github.com",
		"https://user:secret@api.github.com",
		"https://",
	} {
		m := newModule(Options{Clock: clk, GitHubAPI: target}, nil)
		if m.initErr == nil || m.gh != nil {
			t.Errorf("newModule(%q) = gh %v, error %v; want init error", target, m.gh, m.initErr)
			continue
		}
		if !strings.Contains(m.initErr.Error(), "external.github-api") {
			t.Errorf("newModule(%q) error = %q, want external.github-api", target, m.initErr)
		}
		if strings.Contains(m.initErr.Error(), "user:secret") || strings.Contains(m.initErr.Error(), "secret") {
			t.Errorf("newModule(%q) error leaks userinfo: %q", target, m.initErr)
		}
	}

	if _, err := newGitHubCore(Options{Clock: clk}, func(cfg *github.CoreConfig) {
		cfg.Credentials = nil
	}); err == nil {
		t.Fatal("newGitHubCore(missing credentials) error = nil, want error")
	}
}

// TestModuleCoreInjection checks that a custom TokenSource and HTTPClient
// configure the shared Core used through the module.
func TestModuleCoreInjection(t *testing.T) {
	t.Parallel()

	var (
		gotPath string
		gotAuth string
	)
	transport := moduleRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotPath = req.URL.Path
		gotAuth = req.Header.Get("Authorization")
		body := `{"id":42,"full_name":"example/app"}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})
	core, err := newGitHubCore(Options{
		GitHubAPI: "http://127.0.0.1:1",
		Clock:     testclock.New(testModuleNow),
	}, func(cfg *github.CoreConfig) {
		cfg.Credentials = nil
		cfg.TokenSource = moduleTokenSourceFunc(func(context.Context) (string, error) {
			return "injected-token", nil
		})
		cfg.HTTPClient = &http.Client{Transport: transport}
	})
	if err != nil {
		t.Fatalf("newGitHubCore: %v", err)
	}
	m := &module{gh: core}

	tok, err := m.Token(context.Background())
	if err != nil || tok != "injected-token" {
		t.Fatalf("Token = (%q, %v), want injected-token", tok, err)
	}
	page, err := readGitHubPage(context.Background(), m.gh, "/repos/example/app", nil)
	if err != nil {
		t.Fatalf("readGitHubPage: %v", err)
	}
	if !strings.Contains(string(page.Body), `"full_name":"example/app"`) {
		t.Errorf("page body = %q, want repository", page.Body)
	}
	if gotPath != "/repos/example/app" || gotAuth != "Bearer injected-token" {
		t.Errorf("request = path %q auth %q, want repository and injected token", gotPath, gotAuth)
	}
}

// TestModuleCoreStateDelegation checks that authentication, pause and low
// quota state come from the shared Core.
func TestModuleCoreStateDelegation(t *testing.T) {
	f := newFixture(t)
	f.Repo("example/app")
	if _, paused := f.M.gh.Pause(); paused {
		t.Fatal("new Core is paused, want unpaused")
	}
	if _, low := f.M.gh.Low(); low {
		t.Fatal("new Core reports low quota, want sufficient quota")
	}
	reset := f.Clock.Now().Add(time.Hour)
	f.GitHub.SetQuota(5000, 500, reset)
	if _, err := readGitHubPage(t.Context(), f.M.gh, "/repos/example/app", nil); err != nil {
		t.Fatalf("read under low quota: %v", err)
	}
	until, low := f.M.gh.Low()
	if !low || !until.Equal(reset) {
		t.Errorf("Low() = (%v, %v), want (%v, true)", until, low, reset)
	}

	f.GitHub.Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: 2 * time.Minute, Times: 1})
	if _, err := readGitHubPage(t.Context(), f.M.gh, "/repos/example/app", nil); err == nil {
		t.Fatal("read during rate limit succeeded, want error")
	} else if kind, ok := github.KindOf(err); !ok || kind != github.RateLimited {
		t.Fatalf("rate-limit error = %v, want rate-limited", err)
	}
	until, paused := f.M.gh.Pause()
	if !paused || !until.Equal(f.Clock.Now().Add(2*time.Minute)) {
		t.Errorf("Pause() = (%v, %v), want (%v, true)", until, paused, f.Clock.Now().Add(2*time.Minute))
	}

	if err := f.M.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if tok, err := f.M.Token(t.Context()); err != nil || tok == "" {
		t.Errorf("Token = (%q, %v), want non-empty credential", tok, err)
	}
}

// TestGitHubReadMissingPredicate checks that reads treat NotFound and HTTP 409
// as missing while an HTTP 422 non-fast-forward Conflict remains a read failure.
func TestGitHubReadMissingPredicate(t *testing.T) {
	t.Parallel()
	apiErr := func(kind github.Kind, status int) error {
		return &github.Error{Kind: kind, Status: status}
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil},
		{name: "unrelated", err: errors.New("boom")},
		{name: "not found 404", err: apiErr(github.NotFound, http.StatusNotFound), want: true},
		{name: "not found 410", err: apiErr(github.NotFound, http.StatusGone), want: true},
		{name: "conflict 409", err: apiErr(github.Conflict, http.StatusConflict), want: true},
		{name: "wrapped conflict 409", err: fmt.Errorf("read failed: %w", apiErr(github.Conflict, http.StatusConflict)), want: true},
		{name: "conflict 422 non-fast-forward", err: apiErr(github.Conflict, http.StatusUnprocessableEntity)},
		{name: "github 422", err: apiErr(github.GitHub, http.StatusUnprocessableEntity)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := githubReadMissing(tc.err); got != tc.want {
				t.Errorf("githubReadMissing(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

type coreTestRequest struct {
	method      string
	path        string
	query       string
	auth        string
	conditional string
}

// TestReadGitHubPageSameOriginRedirect checks external reads follow
// same-origin redirects as GET with the credential and query intact.
func TestReadGitHubPageSameOriginRedirect(t *testing.T) {
	t.Parallel()
	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		t.Run(fmt.Sprintf("%d", status), func(t *testing.T) {
			t.Parallel()

			var (
				mu       sync.Mutex
				requests []coreTestRequest
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, coreTestRequest{
					method:      r.Method,
					path:        r.URL.Path,
					query:       r.URL.RawQuery,
					auth:        r.Header.Get("Authorization"),
					conditional: r.Header.Get("If-None-Match"),
				})
				mu.Unlock()
				switch r.URL.Path {
				case "/repos/example/old":
					w.Header().Set("Location", "/repos/example/new?state=open")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "moved")
				case "/repos/example/new":
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":1,"full_name":"example/new"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)

			core := newTestGitHubCore(t, Options{
				GitHubAPI: server.URL,
				GH:        testdataGH(t),
				Clock:     testclock.New(fixtureStart),
			})
			t.Cleanup(core.CloseIdleConnections)
			page, err := readGitHubPage(t.Context(), core, "/repos/example/old", nil)
			if err != nil {
				t.Fatalf("readGitHubPage: %v", err)
			}
			if !page.Modified || !strings.Contains(string(page.Body), `"full_name":"example/new"`) {
				t.Errorf("page = modified %v body %q, want redirected repository", page.Modified, page.Body)
			}
			mu.Lock()
			got := append([]coreTestRequest(nil), requests...)
			mu.Unlock()
			if len(got) != 2 {
				t.Fatalf("requests = %+v, want 2", got)
			}
			if got[0].method != http.MethodGet || got[0].path != "/repos/example/old" || got[0].query != "" {
				t.Errorf("first request = %+v, want GET /repos/example/old", got[0])
			}
			if got[1].method != http.MethodGet || got[1].path != "/repos/example/new" || got[1].query != "state=open" {
				t.Errorf("second request = %+v, want GET /repos/example/new?state=open", got[1])
			}
			for i, req := range got {
				if req.auth != "Bearer devflow-test-token" {
					t.Errorf("request %d Authorization = %q, want bearer token", i, req.auth)
				}
				if req.conditional != "" {
					t.Errorf("request %d If-None-Match = %q, want empty on first read", i, req.conditional)
				}
			}
		})
	}
}

// TestReadGitHubPageCrossOriginRedirectRejected checks external reads reject
// cross-origin redirects without contacting the target or leaking query secrets.
func TestReadGitHubPageCrossOriginRedirectRejected(t *testing.T) {
	t.Parallel()
	const secret = "raw-secret-token-value"
	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		t.Run(fmt.Sprintf("%d", status), func(t *testing.T) {
			t.Parallel()

			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":1}`)
			}))
			t.Cleanup(target.Close)

			var (
				originHits  atomic.Int32
				mu          sync.Mutex
				originAuth  string
				originQuery string
			)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originHits.Add(1)
				mu.Lock()
				originAuth = r.Header.Get("Authorization")
				originQuery = r.URL.RawQuery
				mu.Unlock()
				w.Header().Set("Location", target.URL+"/moved?token="+secret)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "redirect")
			}))
			t.Cleanup(origin.Close)

			core := newTestGitHubCore(t, Options{
				GitHubAPI: origin.URL,
				GH:        testdataGH(t),
				Clock:     testclock.New(fixtureStart),
			})
			t.Cleanup(core.CloseIdleConnections)
			query := url.Values{"access_token": {secret}}
			_, err := readGitHubPage(t.Context(), core, "/repos/example/app", query)
			if err == nil {
				t.Fatal("readGitHubPage succeeded, want cross-origin redirect rejection")
			}
			if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
				t.Fatalf("code = %q, %v; want external-unavailable (error %v)", code, ok, err)
			}
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr == nil {
				t.Fatalf("error %T = %v, want *apperr.Error", err, err)
			}
			if gotType := fmt.Sprintf("%T", err); gotType != "*apperr.Error" {
				t.Errorf("error type = %s, want direct *apperr.Error", gotType)
			}
			targetHost := strings.TrimPrefix(target.URL, "http://")
			for _, want := range []string{
				"GitHub is temporarily unavailable: reading /repos/example/app returned HTTP " + fmt.Sprint(status),
				"redirected to another host " + targetHost,
				"not following",
			} {
				if !strings.Contains(appErr.Detail, want) {
					t.Errorf("detail = %q, want %q", appErr.Detail, want)
				}
			}
			if strings.Contains(appErr.Detail, secret) || strings.Contains(err.Error(), secret) {
				t.Errorf("error %q leaks query secret", err)
			}
			problem := apperr.Problem(err)
			if want := apperr.ProblemTypePrefix + string(apperr.ExternalUnavailable); problem.Type != want {
				t.Errorf("problem type = %q, want %q", problem.Type, want)
			}
			if problem.Status != apperr.Status(apperr.ExternalUnavailable) {
				t.Errorf("problem status = %d, want %d", problem.Status, apperr.Status(apperr.ExternalUnavailable))
			}
			if strings.Contains(problem.Type, "urn:merge-train") || strings.Contains(err.Error(), "urn:merge-train") {
				t.Errorf("error %v uses a legacy URN", err)
			}
			var restErr *github.Error
			if !errors.As(err, &restErr) || restErr == nil {
				t.Fatalf("error %v does not preserve *github.Error cause", err)
			}
			if restErr.Kind != github.GitHub || restErr.Status != status {
				t.Errorf("rest error = kind %q status %d, want github %d", restErr.Kind, restErr.Status, status)
			}
			if got := originHits.Load(); got != 1 {
				t.Errorf("origin hits = %d, want 1", got)
			}
			if got := targetHits.Load(); got != 0 {
				t.Errorf("target hits = %d, want 0", got)
			}
			mu.Lock()
			gotAuth, gotQuery := originAuth, originQuery
			mu.Unlock()
			if gotAuth != "Bearer devflow-test-token" {
				t.Errorf("origin Authorization = %q, want bearer token", gotAuth)
			}
			if wantQuery := query.Encode(); gotQuery != wantQuery {
				t.Errorf("origin query = %q, want %q", gotQuery, wantQuery)
			}
		})
	}
}

// TestReadGitHubPageUnauthorizedBlocks checks a 401 read blocks further
// requests with the same credential until the ten-minute probe.
func TestReadGitHubPageUnauthorizedBlocks(t *testing.T) {
	t.Parallel()
	const path = "/repos/example/app"

	var (
		mu       sync.Mutex
		requests int
		auths    []string
		fail     = true
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		auths = append(auths, r.Header.Get("Authorization"))
		currentFail := fail
		mu.Unlock()
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if currentFail {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":42,"full_name":"example/app"}`)
	}))
	t.Cleanup(server.Close)

	clk := testclock.New(fixtureStart)
	core := newTestGitHubCore(t, Options{
		GitHubAPI: server.URL,
		GH:        testdataGH(t),
		Clock:     clk,
	})
	t.Cleanup(core.CloseIdleConnections)

	_, err := readGitHubPage(t.Context(), core, path, nil)
	if err == nil {
		t.Fatal("unauthorized read succeeded, want error")
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("error %T = %v, want *apperr.Error", err, err)
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Errorf("code = %q, %v; want external-unavailable", code, ok)
	}
	const wantAuthDetail = "GitHub login problem: GitHub login expired, reading /repos/example/app returned HTTP 401: Bad credentials"
	if appErr.Detail != wantAuthDetail {
		t.Errorf("detail = %q, want %q", appErr.Detail, wantAuthDetail)
	}
	if kind, ok := github.KindOf(err); !ok || kind != github.Auth {
		t.Errorf("rest kind = %q, %v; want auth", kind, ok)
	}

	_, err = readGitHubPage(t.Context(), core, path, nil)
	if err == nil {
		t.Fatal("blocked read succeeded, want auth error")
	}
	appErr = nil
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("blocked error %T = %v, want *apperr.Error", err, err)
	}
	const wantBlockedDetail = "GitHub login problem: GitHub login has expired; no more requests will be sent before reading /repos/example/app, log in again"
	if appErr.Detail != wantBlockedDetail {
		t.Errorf("blocked detail = %q, want %q", appErr.Detail, wantBlockedDetail)
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Errorf("blocked code = %q, %v; want external-unavailable", code, ok)
	}
	var restErr *github.Error
	if !errors.As(err, &restErr) || restErr == nil || restErr.Kind != github.Auth || restErr.Status != 0 {
		t.Errorf("blocked rest error = %+v, want auth without status", restErr)
	}
	mu.Lock()
	if got := requests; got != 1 {
		t.Fatalf("requests after blocked read = %d, want 1", got)
	}
	mu.Unlock()

	clk.Advance(10*time.Minute - time.Second)
	_, err = readGitHubPage(t.Context(), core, path, nil)
	if err == nil {
		t.Fatal("read before probe window succeeded, want blocked error")
	}
	appErr = nil
	if !errors.As(err, &appErr) || appErr == nil || appErr.Detail != wantBlockedDetail {
		t.Errorf("read before probe window = %v, want blocked detail %q", err, wantBlockedDetail)
	}
	mu.Lock()
	if got := requests; got != 1 {
		t.Fatalf("requests within block window = %d, want 1", got)
	}
	fail = false
	mu.Unlock()

	clk.Advance(time.Second)
	page, err := readGitHubPage(t.Context(), core, path, nil)
	if err != nil {
		t.Fatalf("probe read at 10 minutes: %v", err)
	}
	if !page.Modified || !strings.Contains(string(page.Body), `"full_name":"example/app"`) {
		t.Errorf("probe page = modified %v body %q, want repository", page.Modified, page.Body)
	}
	mu.Lock()
	gotRequests := requests
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	if gotRequests != 2 {
		t.Errorf("requests after accepted probe = %d, want 2", gotRequests)
	}
	for i, auth := range gotAuths {
		if auth != "Bearer devflow-test-token" {
			t.Errorf("request %d Authorization = %q, want bearer token", i, auth)
		}
	}
}

// TestReadGitHubPageCallerCanceledPreservesCause checks caller cancellation
// returns the context cause unchanged before credential acquisition.
func TestReadGitHubPageCallerCanceledPreservesCause(t *testing.T) {
	t.Parallel()

	core := newTestGitHubCore(t, Options{
		GitHubAPI: "http://127.0.0.1:1",
		GH:        filepath.Join(t.TempDir(), "missing-gh"),
		Clock:     testclock.New(fixtureStart),
	})
	t.Cleanup(core.CloseIdleConnections)
	cause := errors.New("caller stopped read")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)

	_, err := readGitHubPage(ctx, core, "/repos/example/app", nil)
	if err == nil {
		t.Fatal("readGitHubPage succeeded, want caller cancellation")
	}
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v, want cause %v", err, cause)
	}
	if !strings.Contains(err.Error(), "caller ended while reading /repos/example/app") {
		t.Errorf("error = %q, want caller-ended read message", err.Error())
	}
	if code, ok := apperr.CodeOf(err); ok {
		t.Errorf("error %v has apperr code %q, want caller error unchanged", err, code)
	}
	if kind, ok := github.KindOf(err); ok {
		t.Errorf("error %v has rest kind %q, want unchanged caller context", err, kind)
	}
}
