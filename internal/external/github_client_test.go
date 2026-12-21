package external

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external/github/rest"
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

	if _, err := newGitHubCore(Options{Clock: clk}, func(cfg *rest.CoreConfig) {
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
	}, func(cfg *rest.CoreConfig) {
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
	} else if kind, ok := rest.KindOf(err); !ok || kind != rest.RateLimited {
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
	apiErr := func(kind rest.Kind, status int) error {
		return &rest.Error{Kind: kind, Status: status}
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil},
		{name: "unrelated", err: errors.New("boom")},
		{name: "not found 404", err: apiErr(rest.NotFound, http.StatusNotFound), want: true},
		{name: "not found 410", err: apiErr(rest.NotFound, http.StatusGone), want: true},
		{name: "conflict 409", err: apiErr(rest.Conflict, http.StatusConflict), want: true},
		{name: "wrapped conflict 409", err: fmt.Errorf("read failed: %w", apiErr(rest.Conflict, http.StatusConflict)), want: true},
		{name: "conflict 422 non-fast-forward", err: apiErr(rest.Conflict, http.StatusUnprocessableEntity)},
		{name: "github 422", err: apiErr(rest.GitHub, http.StatusUnprocessableEntity)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := githubReadMissing(tc.err); got != tc.want {
				t.Errorf("githubReadMissing(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
