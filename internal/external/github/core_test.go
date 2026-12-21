package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type coreCloseTransport struct {
	closed atomic.Bool
}

func (t *coreCloseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unused")
}

func (t *coreCloseTransport) CloseIdleConnections() {
	t.closed.Store(true)
}

func coreTestGHScript(t *testing.T, token string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "gh")
	body := "#!/bin/sh\nprintf '%s\\n' '" + token + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write gh script: %v", err)
	}
	return script
}

// TestCoreReadPagePathValidation checks invalid paths and URLs are rejected
// before any request is sent.
func TestCoreReadPagePathValidation(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)

	core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token"})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	cases := []struct {
		name  string
		path  string
		query url.Values
	}{
		{name: "empty path", path: ""},
		{name: "relative path without slash", path: "repos/owner/repo"},
		{name: "relative path with query", path: "/repos/owner/repo?x=1"},
		{name: "relative path with fragment", path: "/repos/owner/repo#frag"},
		{name: "network path URL", path: "//example.com/repos/owner/repo"},
		{name: "unsupported scheme", path: "ftp://127.0.0.1/repos/owner/repo"},
		{name: "relative URL scheme", path: "https:repos/owner/repo"},
		{name: "userinfo", path: "http://user:hunter2-secret@127.0.0.1/repos/owner/repo"},
		{name: "cross origin", path: "https://example.invalid/repos/owner/repo"},
		{name: "different scheme", path: strings.Replace(server.URL, "http://", "https://", 1) + "/repos/owner/repo"},
		{name: "full URL with query values", path: server.URL + "/repos/owner/repo?page=2", query: url.Values{"x": {"1"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := core.ReadPage(context.Background(), tc.path, tc.query, ReadOptions{})
			if err == nil {
				t.Fatal("ReadPage() error = nil, want validation error")
			}
			if strings.Contains(err.Error(), "hunter2-secret") {
				t.Fatalf("ReadPage() error %q leaks userinfo", err)
			}
			if strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("ReadPage() error %q leaks token", err)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("server hits = %d, want 0", hits.Load())
	}
}

// TestCoreReadPageBuildsPrefixQueryAndHeaders checks relative path prefixing,
// query encoding, request headers, absolute URL reuse, fragment stripping, and
// Next resolution.
func TestCoreReadPageBuildsPrefixQueryAndHeaders(t *testing.T) {
	type seenRequest struct {
		method string
		path   string
		query  string
		header http.Header
	}
	var (
		mu   sync.Mutex
		seen []seenRequest
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, seenRequest{
			method: r.Method,
			path:   r.URL.Path,
			query:  r.URL.RawQuery,
			header: r.Header.Clone(),
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/repos/owner/repo" && r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `</api/v3/repos/owner/repo?page=2>; rel="next"`)
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)

	core, err := NewCore(CoreConfig{
		BaseURL: server.URL + "/api/v3///",
		Token:   "core-secret-token",
	})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	query := url.Values{"b": {"2"}, "a": {"x y"}}
	page, err := core.ReadPage(context.Background(), "/repos/owner/repo", query, ReadOptions{Conditional: true})
	if err != nil {
		t.Fatalf("ReadPage() error = %v, want nil", err)
	}
	if string(page.Body) != `{"ok":true}` || !page.Modified {
		t.Fatalf("page = (%q, modified=%v), want body and modified", page.Body, page.Modified)
	}
	wantNext := server.URL + "/api/v3/repos/owner/repo?page=2"
	if page.Next != wantNext {
		t.Fatalf("Next = %q, want %q", page.Next, wantNext)
	}

	fullURL := page.Next + "#section"
	nextPage, err := core.ReadPage(context.Background(), fullURL, nil, ReadOptions{Conditional: true})
	if err != nil {
		t.Fatalf("ReadPage(Next) error = %v, want nil", err)
	}
	if !nextPage.Modified || nextPage.Next != "" {
		t.Fatalf("next page = %+v, want modified final page without Next", nextPage)
	}

	mu.Lock()
	got := append([]seenRequest(nil), seen...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("requests = %d, want 2", len(got))
	}
	if got[0].method != http.MethodGet || got[0].path != "/api/v3/repos/owner/repo" || got[0].query != "a=x+y&b=2" {
		t.Fatalf("first request = %+v, want GET prefixed path with encoded query", got[0])
	}
	if got[1].method != http.MethodGet || got[1].path != "/api/v3/repos/owner/repo" || got[1].query != "page=2" {
		t.Fatalf("second request = %+v, want GET next URL with fragment stripped", got[1])
	}
	for i, req := range got {
		if req.header.Get("Authorization") != "Bearer core-secret-token" {
			t.Errorf("request %d Authorization = %q, want bearer token", i, req.header.Get("Authorization"))
		}
		if req.header.Get("Accept") != "application/vnd.github+json" ||
			req.header.Get("X-GitHub-Api-Version") != "2022-11-28" ||
			req.header.Get("User-Agent") != "devflow" {
			t.Errorf("request %d headers = %v, want fixed GitHub headers", i, req.header)
		}
	}
}

func TestCoreReadPageRedirectOptionValidation(t *testing.T) {
	core, err := NewCore(CoreConfig{BaseURL: "http://127.0.0.1:1", Token: "tok"})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	if _, err := core.ReadPage(context.Background(), "/x", nil, ReadOptions{Redirect: RedirectCrossOriginStripAuth}); err == nil {
		t.Fatal("ReadPage() with cross-origin redirect policy error = nil, want error")
	}
}

func TestNewCoreValidationAndDefaults(t *testing.T) {
	cases := []struct {
		name string
		cfg  CoreConfig
	}{
		{"invalid base URL", CoreConfig{BaseURL: "https://ghe.example/api/v3", Token: "tok"}},
		{"userinfo base URL", CoreConfig{BaseURL: "https://user:secret@api.github.com", Token: "tok"}},
		{"missing credentials", CoreConfig{}},
		{"blank token", CoreConfig{Token: "   "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			core, err := NewCore(tc.cfg)
			if err == nil || core != nil {
				t.Fatalf("NewCore() = (%v, %v), want (nil, error)", core, err)
			}
			if strings.Contains(err.Error(), "user:secret") {
				t.Fatalf("NewCore() error %q leaks userinfo", err)
			}
		})
	}

	core, err := NewCore(CoreConfig{Token: "  trimmed-token  "})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	if core.baseURL != DefaultBaseURL {
		t.Fatalf("baseURL = %q, want %q", core.baseURL, DefaultBaseURL)
	}
	if core.apiVersion != DefaultAPIVersion || core.userAgent != DefaultUserAgent {
		t.Fatalf("apiVersion/userAgent = %q/%q, want defaults", core.apiVersion, core.userAgent)
	}
	if core.requestTimeout != DefaultRequestTimeout {
		t.Fatalf("requestTimeout = %v, want %v", core.requestTimeout, DefaultRequestTimeout)
	}
	if core.policy != TrainPolicy() {
		t.Fatalf("policy = %+v, want TrainPolicy()", core.policy)
	}
	if core.cache.capacity != DefaultETagCapacity {
		t.Fatalf("cache capacity = %d, want %d", core.cache.capacity, DefaultETagCapacity)
	}
	if core.cache.maxBytes != DefaultETagMaxBytes {
		t.Fatalf("cache maxBytes = %d, want %d", core.cache.maxBytes, DefaultETagMaxBytes)
	}
	if core.httpClient == nil || core.noRedirectClient == nil || core.noRedirectClient == core.httpClient {
		t.Fatal("HTTP clients not initialized as separate default and no-redirect clients")
	}
	if core.clock == nil || core.now == nil || core.after == nil {
		t.Fatal("clock/Now/After defaults are nil")
	}
	token, err := core.Token(context.Background())
	if err != nil || token != "trimmed-token" {
		t.Fatalf("Token() = (%q, %v), want trimmed token", token, err)
	}
}

func TestNewCoreCredentialPriority(t *testing.T) {
	t.Run("credentials beat token source and token", func(t *testing.T) {
		creds := NewCredentials(coreTestGHScript(t, "token-from-credentials"), nil)
		src := &countingTokenSource{token: "token-from-source"}
		core, err := NewCore(CoreConfig{
			Credentials: creds,
			TokenSource: src,
			Token:       "token-from-config",
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		token, err := core.Token(context.Background())
		if err != nil || token != "token-from-credentials" {
			t.Fatalf("Token() = (%q, %v), want credentials token", token, err)
		}
		if src.calls != 0 {
			t.Fatalf("TokenSource calls = %d, want 0", src.calls)
		}
	})

	t.Run("token source beats token", func(t *testing.T) {
		src := &countingTokenSource{token: "token-from-source"}
		core, err := NewCore(CoreConfig{
			TokenSource: src,
			Token:       "token-from-config",
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		token, err := core.Token(context.Background())
		if err != nil || token != "token-from-source" {
			t.Fatalf("Token() = (%q, %v), want token source token", token, err)
		}
	})

	t.Run("policy override and timeout", func(t *testing.T) {
		core, err := NewCore(CoreConfig{
			Token:          "tok",
			RequestTimeout: 7 * time.Second,
			BackoffMax:     9 * time.Second,
			ETagCapacity:   17,
			ETagMaxBytes:   2048,
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		if core.requestTimeout != 7*time.Second || core.policy.requestTimeout != 7*time.Second {
			t.Fatalf("requestTimeout = %v/%v, want 7s", core.requestTimeout, core.policy.requestTimeout)
		}
		if core.admission.backoffMax != 9*time.Second || core.policy.backoffMax != 9*time.Second {
			t.Fatalf("backoffMax = %v/%v, want 9s", core.admission.backoffMax, core.policy.backoffMax)
		}
		if core.cache.capacity != 17 || core.cache.maxBytes != 2048 {
			t.Fatalf("cache capacity/maxBytes = %d/%d, want 17/2048", core.cache.capacity, core.cache.maxBytes)
		}

		external, err := NewCore(CoreConfig{
			Token:          "tok",
			Policy:         ExternalReadPolicy(),
			RequestTimeout: 3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewCore(ExternalReadPolicy) error = %v, want nil", err)
		}
		if external.policy != ExternalReadPolicy() {
			t.Fatalf("policy = %+v, want ExternalReadPolicy()", external.policy)
		}
		if external.requestTimeout != DefaultRequestTimeout {
			t.Fatalf("external requestTimeout = %v, want %v", external.requestTimeout, DefaultRequestTimeout)
		}
	})
}

func TestCoreCloseIdleConnections(t *testing.T) {
	transport := &coreCloseTransport{}
	core, err := NewCore(CoreConfig{
		Token:      "tok",
		HTTPClient: &http.Client{Transport: transport},
	})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	core.CloseIdleConnections()
	if !transport.closed.Load() {
		t.Fatal("CloseIdleConnections() did not close the transport")
	}
	var nilCore *Core
	nilCore.CloseIdleConnections()
}

func TestCoreConcurrentReadPage(t *testing.T) {
	const (
		workers    = 8
		iterations = 4
	)
	const etag = `"core-etag"`
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(`{"value":"concurrent"}`))
	}))
	t.Cleanup(server.Close)
	core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "tok"})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, workers*iterations)
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				if _, err := core.Token(context.Background()); err != nil {
					errs <- err
					return
				}
				core.Pause()
				core.Low()
				page, err := core.ReadPage(context.Background(), "/repos/owner/repo", nil, ReadOptions{Conditional: true})
				if err != nil {
					errs <- err
					return
				}
				if string(page.Body) != `{"value":"concurrent"}` {
					errs <- errors.New("unexpected body: " + string(page.Body))
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if requests.Load() > workers*iterations {
		t.Fatalf("requests = %d, want at most %d", requests.Load(), workers*iterations)
	}
}
