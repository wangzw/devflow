package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestReadPagePortPagination ports the legacy Get pagination scenario through
// Core.ReadPage: multi-page relative Link following, absolute Next, query
// preservation, headers, and final-page Next empty.
func TestReadPagePortPagination(t *testing.T) {
	items := map[int][]string{
		1: {"p1a", "p1b"},
		2: {"p2a", "p2b"},
		3: {"p3a", "p3b"},
		4: {"p4a"},
	}
	var (
		mu      sync.Mutex
		queries []string
		headers []http.Header
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v3/repos/acme/repo/items" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		headers = append(headers, r.Header.Clone())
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
		link := func(rel string, p int) string {
			return `</api/v3/repos/acme/repo/items?per_page=2&page=` + strconv.Itoa(p) + `>; rel="` + rel + `"`
		}
		switch page {
		case 1:
			w.Header().Set("Link", link("next", 2)+", "+link("last", len(items)))
		case 2:
			w.Header().Set("Link", link("next", 3)+", "+link("prev", 1))
		case 3:
			w.Header().Set("Link", link("next", 4)+", "+link("prev", 2))
		case 4:
			w.Header().Set("Link", link("prev", 3)+", "+link("first", 1))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	core, err := NewCore(CoreConfig{
		BaseURL: server.URL + "/api/v3/",
		Token:   "port-secret-token",
		Policy:  ExternalReadPolicy(),
	})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}

	currentPath := "/repos/acme/repo/items"
	currentQuery := url.Values{"per_page": {"2"}}
	var all []string
	for pages := 0; ; pages++ {
		if pages > len(items) {
			t.Fatal("pagination did not end")
		}
		page, err := core.ReadPage(context.Background(), currentPath, currentQuery, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("ReadPage page %d error = %v", pages+1, err)
		}
		if !page.Modified {
			t.Errorf("page %d Modified = false, want true", pages+1)
		}
		var batch []string
		if decodeErr := json.Unmarshal(page.Body, &batch); decodeErr != nil {
			t.Fatalf("decode page %d: %v", pages+1, decodeErr)
		}
		all = append(all, batch...)
		if page.Next == "" {
			if pages+1 != len(items) {
				t.Fatalf("last page = %d, want %d", pages+1, len(items))
			}
			break
		}
		next, err := url.Parse(page.Next)
		if err != nil {
			t.Fatalf("parse Next %q: %v", page.Next, err)
		}
		if next.Scheme != "http" || next.Host != strings.TrimPrefix(server.URL, "http://") {
			t.Errorf("Next = %q, want absolute URL on %s", page.Next, server.URL)
		}
		if next.Path != "/api/v3/repos/acme/repo/items" {
			t.Errorf("Next path = %q, want API prefix", next.Path)
		}
		currentPath = page.Next
		currentQuery = nil
	}
	var want []string
	for i := 1; i <= len(items); i++ {
		want = append(want, items[i]...)
	}
	if !slices.Equal(all, want) {
		t.Fatalf("items = %v, want %v", all, want)
	}
	mu.Lock()
	gotQueries := append([]string(nil), queries...)
	gotHeaders := append([]http.Header(nil), headers...)
	mu.Unlock()
	wantQueries := []string{"per_page=2", "per_page=2&page=2", "per_page=2&page=3", "per_page=2&page=4"}
	if !slices.Equal(gotQueries, wantQueries) {
		t.Fatalf("queries = %v, want %v", gotQueries, wantQueries)
	}
	for i, header := range gotHeaders {
		if header.Get("Authorization") != "Bearer port-secret-token" {
			t.Errorf("request %d Authorization = %q, want bearer token", i, header.Get("Authorization"))
		}
		if header.Get("Accept") != "application/vnd.github+json" ||
			header.Get("X-GitHub-Api-Version") != "2022-11-28" ||
			header.Get("User-Agent") != "devflow" {
			t.Errorf("request %d headers = %v, want fixed GitHub headers", i, header)
		}
	}
}

// TestReadPagePortConditionalRefresh ports the legacy conditional request
// scenario: first 200, cached 304, then a changed 200 with a new ETag.
func TestReadPagePortConditionalRefresh(t *testing.T) {
	var (
		mu      sync.Mutex
		version atomic.Int32
		ifNone  []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ifNone = append(ifNone, r.Header.Get("If-None-Match"))
		mu.Unlock()
		body := `{"default_branch":"main"}`
		etag := `"repo-v1"`
		if version.Load() == 1 {
			body = `{"default_branch":"dev"}`
			etag = `"repo-v2"`
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token", Policy: ExternalReadPolicy()})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	first, err := core.ReadPage(context.Background(), "/repos/acme/repo", nil, ReadOptions{Conditional: true})
	if err != nil || !first.Modified || !strings.Contains(string(first.Body), `"default_branch":"main"`) {
		t.Fatalf("first ReadPage() = (%q, modified=%v, %v), want modified main", first.Body, first.Modified, err)
	}
	second, err := core.ReadPage(context.Background(), "/repos/acme/repo", nil, ReadOptions{Conditional: true})
	if err != nil || second.Modified || string(second.Body) != string(first.Body) {
		t.Fatalf("second ReadPage() = (%q, modified=%v, %v), want cached 304 body", second.Body, second.Modified, err)
	}
	version.Store(1)
	third, err := core.ReadPage(context.Background(), "/repos/acme/repo", nil, ReadOptions{Conditional: true})
	if err != nil || !third.Modified || !strings.Contains(string(third.Body), `"default_branch":"dev"`) {
		t.Fatalf("third ReadPage() = (%q, modified=%v, %v), want modified dev", third.Body, third.Modified, err)
	}
	mu.Lock()
	got := append([]string(nil), ifNone...)
	mu.Unlock()
	if !slices.Equal(got, []string{"", `"repo-v1"`, `"repo-v1"`}) {
		t.Fatalf("If-None-Match = %v, want [\"\" repo-v1 repo-v1]", got)
	}
}

// TestReadPagePortRepositoryRename ports the legacy repository rename
// redirect scenario through Core.ReadPage.
func TestReadPagePortRepositoryRename(t *testing.T) {
	var (
		mu    sync.Mutex
		paths []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/acme/old":
			w.Header().Set("Location", "/repositories/77")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/repositories/77":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":77,"full_name":"acme/new"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token", Policy: ExternalReadPolicy()})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	page, err := core.ReadPage(context.Background(), "/repos/acme/old", nil, ReadOptions{Conditional: true})
	if err != nil {
		t.Fatalf("ReadPage() error = %v, want nil", err)
	}
	if !page.Modified || !strings.Contains(string(page.Body), `"id":77`) || !strings.Contains(string(page.Body), `"full_name":"acme/new"`) {
		t.Fatalf("page = (%q, modified=%v), want redirected repository", page.Body, page.Modified)
	}
	mu.Lock()
	got := append([]string(nil), paths...)
	mu.Unlock()
	if !slices.Equal(got, []string{"/repos/acme/old", "/repositories/77"}) {
		t.Fatalf("paths = %v, want [/repos/acme/old /repositories/77]", got)
	}
}

// TestReadPagePortCrossOriginRedirectRejected ports the legacy cross-host
// redirect rejection through Core.ReadPage without contacting the target.
func TestReadPagePortCrossOriginRedirectRejected(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(target.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target.URL+"/steal")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(server.Close)
	core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token", Policy: ExternalReadPolicy()})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	_, err = core.ReadPage(context.Background(), "/start", nil, ReadOptions{Conditional: true})
	if err == nil {
		t.Fatal("ReadPage() error = nil, want cross-origin rejection")
	}
	if kind, ok := KindOf(err); !ok || kind != GitHub {
		t.Fatalf("error = %v, want github-error", err)
	}
	for _, want := range []string{"/start", "HTTP 302", "redirected to another host", strings.TrimPrefix(target.URL, "http://"), "not following"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err.Error(), want)
		}
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error %q leaks token", err.Error())
	}
	if targetHits.Load() != 0 {
		t.Fatalf("target hits = %d, want 0", targetHits.Load())
	}
}

// TestReadPagePortCredentialFailureAndOversizedBody ports legacy auth failure
// and body size/redaction scenarios through Core.ReadPage.
func TestReadPagePortCredentialFailureAndOversizedBody(t *testing.T) {
	t.Run("credential failure sends no request", func(t *testing.T) {
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = w.Write([]byte(`{}`))
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{
			BaseURL:     server.URL,
			TokenSource: &integrationTokenSource{err: errors.New("gh auth failed secret-token")},
			Policy:      ExternalReadPolicy(),
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		_, err = core.ReadPage(context.Background(), "/repos/acme/repo", nil, ReadOptions{Conditional: true})
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("ReadPage() error = %v, want auth", err)
		}
		if strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("ReadPage() error %q leaks token", err.Error())
		}
		if requests.Load() != 0 {
			t.Fatalf("requests = %d, want 0", requests.Load())
		}
	})

	t.Run("oversized body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, strings.Repeat("x", 32))
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{
			BaseURL:              server.URL,
			Token:                "secret-token",
			Policy:               ExternalReadPolicy(),
			maxResponseBodyBytes: 16,
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		_, err = core.ReadPage(context.Background(), "/big", nil, ReadOptions{Conditional: true})
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusOK {
			t.Fatalf("oversized ReadPage() error = %#v, want github-error status 200", err)
		}
		for _, want := range []string{"/big", "too large", "limit 16 bytes"} {
			if !strings.Contains(apiErr.Message, want) {
				t.Errorf("oversized message %q does not contain %q", apiErr.Message, want)
			}
		}
	})

	t.Run("echoed token redaction", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"echo Bearer secret-token"}`)
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{
			BaseURL: server.URL,
			Token:   "secret-token",
			Policy:  ExternalReadPolicy(),
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		_, err = core.ReadPage(context.Background(), "/err", nil, ReadOptions{Conditional: true})
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusInternalServerError {
			t.Fatalf("redaction ReadPage() error = %#v, want github-error status 500", err)
		}
		if strings.Contains(err.Error(), "secret-token") || !strings.Contains(err.Error(), "[masked]") {
			t.Fatalf("error = %q, want redacted token placeholder", err.Error())
		}
	})
}

// TestReadPagePortExternalReadTimeoutAndCancellation ports the legacy 20s
// total timeout across redirects and response bodies and caller cancellation
// through Core.ReadPage with ExternalReadPolicy and an injected clock.
func TestReadPagePortExternalReadTimeoutAndCancellation(t *testing.T) {
	t.Run("total timeout spans redirect and body", func(t *testing.T) {
		clk := testclock.New(time.Unix(1700000000, 0))
		bodyStarted := make(chan struct{})
		var attempts atomic.Int32
		transport := pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
			if _, ok := req.Context().Deadline(); ok {
				t.Error("ExternalRead request has wall-clock deadline, want injected clock")
			}
			if attempts.Add(1) == 1 {
				clk.Advance(15 * time.Second)
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     externalTestHeader("Location", "/moved"),
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     externalTestHeader("Content-Type", "application/json"),
				Body:       &pipeTestBlockingBody{ctx: req.Context(), started: bodyStarted},
				Request:    req,
			}, nil
		})
		core, err := NewCore(CoreConfig{
			BaseURL:    "http://127.0.0.1:1",
			Token:      "secret-token",
			Policy:     ExternalReadPolicy(),
			Clock:      clk,
			HTTPClient: &http.Client{Transport: transport},
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		errCh := make(chan error, 1)
		go func() {
			_, callErr := core.ReadPage(context.Background(), "/start", nil, ReadOptions{Conditional: true})
			errCh <- callErr
		}()
		select {
		case <-bodyStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("body read did not start after redirect")
		}
		clk.Advance(4 * time.Second)
		select {
		case err := <-errCh:
			t.Fatalf("ReadPage() error = %v at 19s, want still waiting for 20s limit", err)
		default:
		}
		clk.Advance(time.Second)
		var readErr error
		select {
		case readErr = <-errCh:
		case <-time.After(2 * time.Second):
			t.Fatal("ReadPage() did not time out after 20 seconds")
		}
		var apiErr *Error
		if !errors.As(readErr, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusOK || apiErr.Message != "GitHub request timed out" {
			t.Fatalf("ReadPage() error = %#v, want github timeout status 200", readErr)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
	})

	t.Run("caller cancellation during body preserves cause", func(t *testing.T) {
		bodyStarted := make(chan struct{})
		transport := pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     externalTestHeader("Content-Type", "application/json"),
				Body:       &pipeTestBlockingBody{ctx: req.Context(), started: bodyStarted},
				Request:    req,
			}, nil
		})
		core, err := NewCore(CoreConfig{
			BaseURL:    "http://127.0.0.1:1",
			Token:      "secret-token",
			Policy:     ExternalReadPolicy(),
			HTTPClient: &http.Client{Transport: transport},
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		ctx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("caller stopped reading")
		errCh := make(chan error, 1)
		go func() {
			_, callErr := core.ReadPage(ctx, "/slow", nil, ReadOptions{Conditional: true})
			errCh <- callErr
		}()
		select {
		case <-bodyStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("body read did not start")
		}
		cancel(cause)
		var readErr error
		select {
		case readErr = <-errCh:
		case <-time.After(2 * time.Second):
			t.Fatal("ReadPage() did not return after cancel")
		}
		if !errors.Is(readErr, cause) {
			t.Fatalf("ReadPage() error = %v, want cause %v", readErr, cause)
		}
		var apiErr *Error
		if errors.As(readErr, &apiErr) {
			t.Fatalf("ReadPage() error = %#v, want no *Error", apiErr)
		}
		if strings.Contains(readErr.Error(), "secret-token") {
			t.Fatalf("ReadPage() error %q leaks token", readErr.Error())
		}
	})
}
