package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

// TestConfigDefaults checks that New fills every zero Config field with the
// design defaults and builds the default connection pool.
func TestConfigDefaults(t *testing.T) {
	f, err := New(Config{
		Owner: " owner ",
		Repo:  " repo ",
		Token: " token-value ",
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	fac, ok := f.(*factory)
	if !ok {
		t.Fatalf("New() returned %T, want *factory", f)
	}
	if fac.owner != "owner" || fac.repo != "repo" {
		t.Fatalf("owner/repo = %q/%q, want trimmed owner/repo", fac.owner, fac.repo)
	}
	if fac.baseURL != "https://api.github.com" {
		t.Fatalf("baseURL = %q, want default", fac.baseURL)
	}
	if fac.apiVersion != "2022-11-28" {
		t.Fatalf("apiVersion = %q, want 2022-11-28", fac.apiVersion)
	}
	if fac.userAgent != "devflow" {
		t.Fatalf("userAgent = %q, want devflow", fac.userAgent)
	}
	if fac.requestTimeout != 20*time.Second {
		t.Fatalf("requestTimeout = %v, want 20s", fac.requestTimeout)
	}
	if fac.admission.backoffMax != 20*time.Second {
		t.Fatalf("gate backoffMax = %v, want 20s", fac.admission.backoffMax)
	}
	if fac.cache.capacity != DefaultETagCapacity {
		t.Fatalf("cache capacity = %d, want %d", fac.cache.capacity, DefaultETagCapacity)
	}
	if fac.cache.maxBytes != DefaultETagMaxBytes {
		t.Fatalf("cache maxBytes = %d, want %d", fac.cache.maxBytes, DefaultETagMaxBytes)
	}
	if fac.recorder != nil {
		t.Fatal("recorder = non-nil, want nil default")
	}
	if fac.policy != TrainPolicy() {
		t.Fatalf("policy = %+v, want TrainPolicy()", fac.policy)
	}
	if fac.httpClient == nil {
		t.Fatal("httpClient = nil, want default client")
	}
	transport, ok := fac.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("default transport = %T, want *http.Transport", fac.httpClient.Transport)
	}
	if transport.MaxIdleConns != 64 {
		t.Errorf("MaxIdleConns = %d, want 64", transport.MaxIdleConns)
	}
	if transport.MaxIdleConnsPerHost != 32 {
		t.Errorf("MaxIdleConnsPerHost = %d, want 32", transport.MaxIdleConnsPerHost)
	}
	if transport.IdleConnTimeout != 90*time.Second {
		t.Errorf("IdleConnTimeout = %v, want 90s", transport.IdleConnTimeout)
	}
	if transport.TLSHandshakeTimeout != 10*time.Second {
		t.Errorf("TLSHandshakeTimeout = %v, want 10s", transport.TLSHandshakeTimeout)
	}
	if transport.ResponseHeaderTimeout != 15*time.Second {
		t.Errorf("ResponseHeaderTimeout = %v, want 15s", transport.ResponseHeaderTimeout)
	}
	if transport.HTTP2 == nil {
		t.Fatal("HTTP2 config is nil")
	}
	if transport.HTTP2.SendPingTimeout != 30*time.Second {
		t.Errorf("HTTP2 SendPingTimeout = %v, want 30s", transport.HTTP2.SendPingTimeout)
	}
	if transport.HTTP2.PingTimeout != 10*time.Second {
		t.Errorf("HTTP2 PingTimeout = %v, want 10s", transport.HTTP2.PingTimeout)
	}
	if fac.httpClient.Timeout != 0 {
		t.Errorf("default client Timeout = %v, want 0", fac.httpClient.Timeout)
	}
	if fac.httpClient.CheckRedirect == nil {
		t.Fatal("default client CheckRedirect = nil, want ErrUseLastResponse")
	}
	if redirectErr := fac.httpClient.CheckRedirect(nil, nil); !errors.Is(redirectErr, http.ErrUseLastResponse) {
		t.Errorf("default client CheckRedirect error = %v, want ErrUseLastResponse", redirectErr)
	}
	if fac.noRedirectClient == nil || fac.noRedirectClient == fac.httpClient {
		t.Fatal("noRedirectClient is nil or aliases the default client")
	}
	if fac.noRedirectClient.Transport != fac.httpClient.Transport {
		t.Fatal("noRedirectClient does not share the default transport")
	}
	if redirectErr := fac.noRedirectClient.CheckRedirect(nil, nil); !errors.Is(redirectErr, http.ErrUseLastResponse) {
		t.Errorf("noRedirectClient CheckRedirect error = %v, want ErrUseLastResponse", redirectErr)
	}
	if fac.now == nil {
		t.Fatal("Now = nil, want time.Now")
	}
	before := time.Now()
	got := fac.now()
	after := time.Now()
	if got.Before(before) || got.After(after) {
		t.Fatalf("Now() = %v, want between %v and %v", got, before, after)
	}
	if fac.after == nil {
		t.Fatal("After = nil, want time.After")
	}
	select {
	case <-fac.after(0):
	case <-time.After(time.Second):
		t.Fatal("default After(0) did not deliver a value")
	}
	tok, err := fac.tokens.Token(context.Background())
	if err != nil || tok != "token-value" {
		t.Fatalf("token source = (%q, %v), want (token-value, nil)", tok, err)
	}
}

// TestConfigValidation checks required fields and invalid base URLs are
// rejected while a TokenSource alone satisfies credentials.
func TestConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"missing owner", Config{Repo: "repo", Token: "tok"}},
		{"blank owner", Config{Owner: "   ", Repo: "repo", Token: "tok"}},
		{"missing repo", Config{Owner: "owner", Token: "tok"}},
		{"missing token", Config{Owner: "owner", Repo: "repo"}},
		{"blank token", Config{Owner: "owner", Repo: "repo", Token: "  "}},
		{"bad url syntax", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "://bad"}},
		{"missing scheme", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "api.github.com"}},
		{"unsupported scheme", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "ftp://example.com"}},
		{"missing host", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://"}},
		{"plain http on api.github.com", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "http://api.github.com"}},
		{"enterprise host", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://ghe.example/api/v3"}},
		{"enterprise test host", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://ghe.example.test/api/v3"}},
		{"non-loopback host", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://example.com"}},
		{"empty query", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://api.github.com/api?"}},
		{"query in base", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://api.github.com/api?x=1"}},
		{"fragment in base", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://api.github.com/api#frag"}},
		{"empty fragment in base", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://api.github.com/#"}},
		{"userinfo in base", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://user:secret@api.github.com"}},
		{"port zero", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://api.github.com:0"}},
		{"port too large", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "http://127.0.0.1:65536"}},
		{"non-numeric port", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "http://127.0.0.1:abc"}},
		{"empty port", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://api.github.com:"}},
		{"opaque base", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https:api.github.com"}},
		{"invalid escape", Config{Owner: "owner", Repo: "repo", Token: "tok", BaseURL: "https://api.github.com/%ZZ"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg); err == nil {
				t.Fatal("New() error = nil, want error")
			}
		})
	}

	if _, err := New(Config{
		Owner: "owner",
		Repo:  "repo",
		TokenSource: pipeTestTokenSourceFunc(func(context.Context) (string, error) {
			return "tok", nil
		}),
	}); err != nil {
		t.Fatalf("New() with TokenSource only error = %v, want nil", err)
	}

	if _, err := New(Config{
		Owner:  "owner",
		Repo:   "repo",
		Token:  "tok",
		Policy: ExternalReadPolicy(),
	}); err != nil {
		t.Fatalf("New() with ExternalReadPolicy error = %v, want nil", err)
	}

	_, err := New(Config{
		Owner:   "owner",
		Repo:    "repo",
		Token:   "tok",
		BaseURL: "https://user:hunter2-secret@api.github.com",
	})
	if err == nil {
		t.Fatal("New() with userinfo error = nil, want error")
	}
	if strings.Contains(err.Error(), "hunter2-secret") || strings.Contains(err.Error(), "user:hunter2") {
		t.Fatalf("New() error %q leaks userinfo", err)
	}
}

// TestConfigCredentialPriority checks Credentials, TokenSource and Token
// precedence, missing-credential validation, and that New does not run gh.
func TestConfigCredentialPriority(t *testing.T) {
	newCredentialScript := func(t *testing.T, token string) (string, string) {
		t.Helper()
		dir := t.TempDir()
		calls := filepath.Join(dir, "calls")
		script := filepath.Join(dir, "gh")
		body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + calls + "'\nprintf '%s\\n' '" + token + "'\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatalf("write gh script: %v", err)
		}
		return script, calls
	}

	t.Run("credentials take precedence over token source and token", func(t *testing.T) {
		script, calls := newCredentialScript(t, "token-from-credentials")
		creds := NewCredentials(script, nil)
		src := &countingTokenSource{token: "token-from-source"}
		f, err := New(Config{
			Owner:       "owner",
			Repo:        "repo",
			Token:       "token-from-config",
			TokenSource: src,
			Credentials: creds,
		})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		if _, statErr := os.Stat(calls); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("New() ran gh: stat calls = %v", statErr)
		}
		tok, err := f.(*factory).Token(context.Background())
		if err != nil || tok != "token-from-credentials" {
			t.Fatalf("Token() = (%q, %v), want credentials token", tok, err)
		}
		if src.calls != 0 {
			t.Fatalf("TokenSource calls = %d, want 0", src.calls)
		}
	})

	t.Run("credentials alone configure lazy gh", func(t *testing.T) {
		script, calls := newCredentialScript(t, "token-only-credentials")
		f, err := New(Config{
			Owner:       "owner",
			Repo:        "repo",
			Credentials: NewCredentials(script, nil),
		})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		if _, statErr := os.Stat(calls); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("New() ran gh: stat calls = %v", statErr)
		}
		tok, err := f.(*factory).Token(context.Background())
		if err != nil || tok != "token-only-credentials" {
			t.Fatalf("Token() = (%q, %v), want credentials token", tok, err)
		}
	})

	t.Run("token source overrides token", func(t *testing.T) {
		src := &countingTokenSource{token: "token-from-source"}
		f, err := New(Config{
			Owner:       "owner",
			Repo:        "repo",
			Token:       "token-from-config",
			TokenSource: src,
		})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		tok, err := f.(*factory).Token(context.Background())
		if err != nil || tok != "token-from-source" {
			t.Fatalf("Token() = (%q, %v), want token source token", tok, err)
		}
		if src.calls != 1 {
			t.Fatalf("TokenSource calls = %d, want 1", src.calls)
		}
	})

	t.Run("token fallback trims whitespace", func(t *testing.T) {
		f, err := New(Config{Owner: "owner", Repo: "repo", Token: "  token-from-config  "})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		tok, err := f.(*factory).Token(context.Background())
		if err != nil || tok != "token-from-config" {
			t.Fatalf("Token() = (%q, %v), want trimmed token", tok, err)
		}
	})

	t.Run("all credential sources missing is a config error", func(t *testing.T) {
		for _, cfg := range []Config{
			{Owner: "owner", Repo: "repo"},
			{Owner: "owner", Repo: "repo", Token: "  ", GH: "gh"},
			{Owner: "owner", Repo: "repo", GH: "gh", Clock: clock.Real()},
		} {
			if _, err := New(cfg); err == nil {
				t.Fatalf("New(%+v) error = nil, want config error", cfg)
			}
		}
	})
}

type countingTokenSource struct {
	token string
	err   error
	calls int
}

func (s *countingTokenSource) Token(context.Context) (string, error) {
	s.calls++
	if s.err != nil {
		return "", s.err
	}
	return s.token, nil
}

// TestValidateBaseURL checks the accepted and rejected GitHub REST base URLs.
func TestValidateBaseURL(t *testing.T) {
	for _, raw := range []string{
		"https://api.github.com",
		"https://api.github.com/",
		"https://api.github.com/api/v3",
		"https://api.github.com/api/v3/",
		"http://127.0.0.1",
		"http://127.0.0.1:9000",
		"http://127.0.0.1:9000/api/v3/",
		"https://127.255.255.255:65535",
		"http://127.0.0.2:9000/api",
		"http://[::1]:9000",
		"https://[::1]",
		"http://localhost",
		"https://localhost:9000/api",
	} {
		t.Run("accept "+raw, func(t *testing.T) {
			if err := ValidateBaseURL(raw); err != nil {
				t.Fatalf("ValidateBaseURL(%q) error = %v, want nil", raw, err)
			}
		})
	}

	rejected := []struct {
		name   string
		raw    string
		wants  []string
		forbid []string
	}{
		{"empty", "", []string{"http"}, nil},
		{"blank", "   ", []string{"http"}, nil},
		{"plain http on api.github.com", "http://api.github.com", []string{"https://api.github.com", "loopback address"}, nil},
		{"enterprise host", "https://ghe.example/api/v3", []string{"api.github.com", "loopback address", "127.0.0.0/8", "::1", "localhost"}, nil},
		{"enterprise test host", "https://ghe.example.test/api/v3", []string{"loopback address"}, nil},
		{"example host", "https://example.com", []string{"loopback address"}, nil},
		{"non-loopback ipv4", "http://192.168.1.1", []string{"loopback address"}, nil},
		{"non-loopback ipv6", "http://[::2]", []string{"loopback address"}, nil},
		{"lookalike host", "http://127.0.0.1.evil.example", []string{"loopback address"}, nil},
		{"unsupported scheme", "ftp://example.com", []string{"http"}, nil},
		{"missing scheme", "api.github.com", []string{"http"}, nil},
		{"bad syntax", "://bad", []string{"http"}, nil},
		{"missing host", "https://", []string{"http"}, nil},
		{"empty host", "http://:8080", []string{"http"}, nil},
		{"opaque", "https:api.github.com", []string{"http"}, nil},
		{"userinfo", "https://alice:hunter2-secret@api.github.com", []string{"user information"}, []string{"alice", "hunter2-secret"}},
		{"username token", "https://ghp_SECRET@127.0.0.1", []string{"user information"}, []string{"ghp_SECRET"}},
		{"bad escape", "https://api.github.com/%ZZ", []string{"http"}, []string{"%ZZ"}},
		{"bad escape in userinfo", "https://u:sec%ZZ@api.github.com", []string{"http"}, []string{"sec%ZZ"}},
		{"query", "https://api.github.com/api?x=1", []string{"query"}, nil},
		{"empty query", "https://api.github.com/api?", []string{"query"}, nil},
		{"fragment", "https://api.github.com/api#frag", []string{"fragment"}, nil},
		{"empty fragment", "https://api.github.com/#", []string{"fragment"}, nil},
		{"port zero", "http://127.0.0.1:0", []string{"1 to 65535"}, nil},
		{"api port zero", "https://api.github.com:0", []string{"1 to 65535"}, nil},
		{"port too large", "http://127.0.0.1:65536", []string{"1 to 65535"}, nil},
		{"port out of range", "http://127.0.0.1:99999", []string{"1 to 65535"}, nil},
		{"non-numeric port", "http://127.0.0.1:abc", []string{"1 to 65535"}, nil},
		{"empty port", "https://api.github.com:", []string{"1 to 65535"}, nil},
	}
	for _, tc := range rejected {
		t.Run("reject "+tc.name, func(t *testing.T) {
			err := ValidateBaseURL(tc.raw)
			if err == nil {
				t.Fatalf("ValidateBaseURL(%q) error = nil, want error", tc.raw)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("ValidateBaseURL(%q) error %q does not contain %q", tc.raw, err, want)
				}
			}
			for _, forbid := range tc.forbid {
				if strings.Contains(err.Error(), forbid) {
					t.Errorf("ValidateBaseURL(%q) error %q contains %q", tc.raw, err, forbid)
				}
			}
		})
	}
}

// TestParseBaseURL checks defaults, trailing slash removal, raw path clearing
// and validation errors.
func TestParseBaseURL(t *testing.T) {
	accepted := []struct {
		raw  string
		want string
	}{
		{"", DefaultBaseURL},
		{"   ", DefaultBaseURL},
		{"https://api.github.com", "https://api.github.com"},
		{"https://api.github.com/", "https://api.github.com"},
		{" https://api.github.com/api/v3/// ", "https://api.github.com/api/v3"},
		{"http://127.0.0.1:9000/api/v3/", "http://127.0.0.1:9000/api/v3"},
		{"https://api.github.com/api%2Fv3", "https://api.github.com/api/v3"},
	}
	for _, tc := range accepted {
		t.Run("parse "+tc.raw, func(t *testing.T) {
			got, err := ParseBaseURL(tc.raw)
			if err != nil {
				t.Fatalf("ParseBaseURL(%q) error = %v, want nil", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseBaseURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
	for _, raw := range []string{
		"http://api.github.com",
		"https://ghe.example/api/v3",
		"https://ghe.example.test/api/v3",
		"https://user:hunter2-secret@api.github.com",
		"https://api.github.com/api?x=1",
		"https://api.github.com/api#frag",
		"https://api.github.com:0",
	} {
		t.Run("reject "+raw, func(t *testing.T) {
			if got, err := ParseBaseURL(raw); err == nil {
				t.Fatalf("ParseBaseURL(%q) = %q, want error", raw, got)
			}
		})
	}
}

// TestConfigBaseURLPrefix checks trailing slashes are stripped and a base path
// prefix is preserved on requests.
func TestConfigBaseURLPrefix(t *testing.T) {
	var seenPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	f, err := New(Config{
		Owner:      "owner",
		Repo:       "repo",
		Token:      "tok",
		BaseURL:    srv.URL + "/api/v3///",
		HTTPClient: &http.Client{},
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	fac := f.(*factory)
	if fac.baseURL != srv.URL+"/api/v3" {
		t.Fatalf("baseURL = %q, want %q", fac.baseURL, srv.URL+"/api/v3")
	}
	view := fac.View("main").(*clientView)
	var out map[string]bool
	if err := view.getJSON(context.Background(), "BranchHead", "/repos/owner/repo/ping", nil, false, &out); err != nil {
		t.Fatalf("getJSON() error = %v, want nil", err)
	}
	if seenPath != "/api/v3/repos/owner/repo/ping" {
		t.Fatalf("request path = %q, want Enterprise prefix preserved", seenPath)
	}
	if !out["ok"] {
		t.Fatalf("decoded body = %v, want ok=true", out)
	}
}

// TestNewHTTPClientInjectionUnchanged checks an injected HTTPClient and its
// transport are used as-is and never mutated.
func TestNewHTTPClientInjectionUnchanged(t *testing.T) {
	transport := &http.Transport{MaxIdleConns: 3, MaxIdleConnsPerHost: 2}
	redirect := func(*http.Request, []*http.Request) error { return nil }
	client := &http.Client{
		Transport:     transport,
		Timeout:       7 * time.Second,
		CheckRedirect: redirect,
	}
	f, err := New(Config{
		Owner:      "owner",
		Repo:       "repo",
		Token:      "tok",
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	fac := f.(*factory)
	if fac.httpClient != client {
		t.Fatal("factory did not use the injected HTTPClient")
	}
	if client.Transport != transport {
		t.Fatal("injected client Transport changed")
	}
	if client.Timeout != 7*time.Second {
		t.Fatalf("injected client Timeout = %v, want 7s", client.Timeout)
	}
	if client.CheckRedirect == nil {
		t.Fatal("injected client CheckRedirect was cleared")
	}
	if err := client.CheckRedirect(nil, nil); err != nil {
		t.Fatalf("injected CheckRedirect changed: returned %v", err)
	}
	if transport.MaxIdleConns != 3 || transport.MaxIdleConnsPerHost != 2 || transport.ResponseHeaderTimeout != 0 {
		t.Fatalf("injected transport was modified: %+v", transport)
	}
	if fac.noRedirectClient == client {
		t.Fatal("noRedirectClient aliases injected HTTPClient")
	}
	if fac.noRedirectClient.Transport != transport {
		t.Fatal("noRedirectClient does not share the injected transport")
	}
	if err := fac.noRedirectClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("noRedirectClient CheckRedirect error = %v, want ErrUseLastResponse", err)
	}
}

// TestClientDefaultTransportHTTP2HealthCheck checks the default client clones
// http.DefaultTransport with the shared pool and HTTP/2 health-check settings.
func TestClientDefaultTransportHTTP2HealthCheck(t *testing.T) {
	f, err := New(Config{
		Owner: "owner",
		Repo:  "repo",
		Token: "tok",
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	fac := f.(*factory)
	if fac.httpClient.Transport == http.DefaultTransport {
		t.Fatal("default transport was not cloned")
	}
	tr, ok := fac.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("default transport = %T, want *http.Transport", fac.httpClient.Transport)
	}
	t.Cleanup(tr.CloseIdleConnections)
	if tr.MaxIdleConns != 64 || tr.MaxIdleConnsPerHost != 32 {
		t.Errorf("idle conns = (%d, %d), want (64, 32)", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
	if tr.IdleConnTimeout != 90*time.Second ||
		tr.TLSHandshakeTimeout != 10*time.Second ||
		tr.ResponseHeaderTimeout != 15*time.Second {
		t.Errorf("timeouts = (%v, %v, %v), want (90s, 10s, 15s)",
			tr.IdleConnTimeout, tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
	}
	if tr.HTTP2 == nil {
		t.Fatal("HTTP2 config is nil")
	}
	if tr.HTTP2.SendPingTimeout != 30*time.Second || tr.HTTP2.PingTimeout != 10*time.Second {
		t.Errorf("HTTP2 ping timeouts = (%v, %v), want (30s, 10s)",
			tr.HTTP2.SendPingTimeout, tr.HTTP2.PingTimeout)
	}
	if fac.httpClient.Timeout != 0 {
		t.Errorf("default client Timeout = %v, want 0", fac.httpClient.Timeout)
	}
	if fac.httpClient.CheckRedirect == nil {
		t.Fatal("default client CheckRedirect = nil, want ErrUseLastResponse")
	}
	if redirectErr := fac.httpClient.CheckRedirect(nil, nil); !errors.Is(redirectErr, http.ErrUseLastResponse) {
		t.Errorf("default client CheckRedirect error = %v, want ErrUseLastResponse", redirectErr)
	}
}

// TestClientDefaultTransportFallback checks a non-*http.Transport
// DefaultTransport falls back to an equivalently configured *http.Transport.
func TestClientDefaultTransportFallback(t *testing.T) {
	base := pipeTestRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unused")
	})
	tr := configuredTransport(base)
	t.Cleanup(tr.CloseIdleConnections)
	if tr.Proxy == nil {
		t.Fatal("fallback transport Proxy = nil, want ProxyFromEnvironment")
	}
	if tr.MaxIdleConns != 64 || tr.MaxIdleConnsPerHost != 32 {
		t.Errorf("idle conns = (%d, %d), want (64, 32)", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
	if tr.IdleConnTimeout != 90*time.Second ||
		tr.TLSHandshakeTimeout != 10*time.Second ||
		tr.ResponseHeaderTimeout != 15*time.Second {
		t.Errorf("timeouts = (%v, %v, %v), want (90s, 10s, 15s)",
			tr.IdleConnTimeout, tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
	}
	if tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout != 30*time.Second || tr.HTTP2.PingTimeout != 10*time.Second {
		t.Fatalf("HTTP2 config = %+v, want send ping 30s and ping 10s", tr.HTTP2)
	}
}

// TestClientDefaultTransportRequest checks the default client reaches an
// httptest server and does not follow redirects automatically.
func TestClientDefaultTransportRequest(t *testing.T) {
	t.Run("request succeeds", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"abc123"}}`)
		}))
		t.Cleanup(server.Close)
		f, err := New(Config{
			Owner:   "owner",
			Repo:    "repo",
			Token:   "tok",
			BaseURL: server.URL,
		})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		sha, err := f.View("main").BranchHead(context.Background(), "main")
		if err != nil {
			t.Fatalf("BranchHead() error = %v, want nil", err)
		}
		if sha != "abc123" {
			t.Fatalf("BranchHead() = %q, want abc123", sha)
		}
	})

	t.Run("redirect not followed", func(t *testing.T) {
		var targetRequests atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetRequests.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"object":{"sha":"wrong"}}`)
		}))
		t.Cleanup(target.Close)
		var sourceRequests atomic.Int32
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sourceRequests.Add(1)
			http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
		}))
		t.Cleanup(source.Close)
		f, err := New(Config{
			Owner:   "owner",
			Repo:    "repo",
			Token:   "tok",
			BaseURL: source.URL,
		})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		_, err = f.View("main").BranchHead(context.Background(), "main")
		if err == nil {
			t.Fatal("BranchHead() error = nil, want redirect error")
		}
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("BranchHead() error = %v, want github-error", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusFound {
			t.Fatalf("BranchHead() error = %#v, want status 302", err)
		}
		if sourceRequests.Load() != 1 {
			t.Fatalf("source requests = %d, want 1", sourceRequests.Load())
		}
		if targetRequests.Load() != 0 {
			t.Fatalf("redirect target requests = %d, want 0", targetRequests.Load())
		}
	})
}

// TestNewAppliesCustomSettings checks explicit Config values override every
// default.
func TestNewAppliesCustomSettings(t *testing.T) {
	now := func() time.Time { return time.Unix(1700000000, 0) }
	after := func(time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- now()
		return ch
	}
	rec := &pipeTestRecorder{}
	f, err := New(Config{
		Owner:          "owner",
		Repo:           "repo",
		BaseURL:        "https://api.github.com/api/v3/",
		TokenSource:    pipeTestTokenSourceFunc(func(context.Context) (string, error) { return "tok", nil }),
		APIVersion:     "2099-01-01",
		UserAgent:      "custom-agent",
		Now:            now,
		After:          after,
		RequestTimeout: 7 * time.Second,
		BackoffMax:     9 * time.Second,
		ETagCapacity:   17,
		ETagMaxBytes:   12345,
		Recorder:       rec,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	fac := f.(*factory)
	if fac.baseURL != "https://api.github.com/api/v3" {
		t.Fatalf("baseURL = %q, want prefix without trailing slash", fac.baseURL)
	}
	if fac.apiVersion != "2099-01-01" || fac.userAgent != "custom-agent" {
		t.Fatalf("apiVersion/userAgent = %q/%q, want custom values", fac.apiVersion, fac.userAgent)
	}
	if fac.requestTimeout != 7*time.Second {
		t.Fatalf("requestTimeout = %v, want 7s", fac.requestTimeout)
	}
	if fac.admission.backoffMax != 9*time.Second {
		t.Fatalf("gate backoffMax = %v, want 9s", fac.admission.backoffMax)
	}
	if fac.policy.backoffMax != 9*time.Second || fac.policy.requestTimeout != 7*time.Second {
		t.Fatalf("policy backoffMax/requestTimeout = %v/%v, want 9s/7s",
			fac.policy.backoffMax, fac.policy.requestTimeout)
	}
	if fac.cache.capacity != 17 {
		t.Fatalf("cache capacity = %d, want 17", fac.cache.capacity)
	}
	if fac.cache.maxBytes != 12345 {
		t.Fatalf("cache maxBytes = %d, want 12345", fac.cache.maxBytes)
	}
	if fac.recorder != rec {
		t.Fatal("recorder was not stored")
	}
	if got := fac.now(); !got.Equal(time.Unix(1700000000, 0)) {
		t.Fatalf("Now() = %v, want injected time", got)
	}
	select {
	case <-fac.after(time.Second):
	default:
		t.Fatal("injected After did not deliver immediately")
	}
}
