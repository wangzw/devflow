package github

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestTokenRotationCacheScopeLRU checks ETag cache entries are scoped by token
// digest and evicted independently across token rotation.
func TestTokenRotationCacheScopeLRU(t *testing.T) {
	const (
		tokenOne = "ghp_alpha_secret_token_001"
		tokenTwo = "ghp_beta_secret_token_002"
	)
	ctx := context.Background()
	clock := newIntegrationClock()
	after := newIntegrationAfter(clock, false)
	src := &integrationTokenSource{token: tokenOne}
	srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		branch := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/git/ref/heads/")
		prefix := ""
		switch auth {
		case tokenOne:
			prefix = "one"
		case tokenTwo:
			prefix = "two"
		}
		etag := `"` + prefix + "-" + branch + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"sha-`+branch+`"}}`)
	})
	f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
		cfg.Token = ""
		cfg.TokenSource = src
		cfg.ETagCapacity = 3
	})
	view := f.View("main")
	call := func(branch string) {
		t.Helper()
		sha, err := view.BranchHead(ctx, branch)
		if err != nil || sha != "sha-"+branch {
			t.Fatalf("BranchHead(%q) = (%q, %v), want (sha-%s, nil)", branch, sha, err, branch)
		}
	}
	call("a")
	clock.Advance(time.Second)
	call("b")
	clock.Advance(time.Second)
	call("c")
	clock.Advance(time.Second)
	call("a")
	src.SetToken(tokenTwo)
	clock.Advance(time.Second)
	call("a")
	src.SetToken(tokenOne)
	clock.Advance(time.Second)
	call("a")
	clock.Advance(time.Second)
	call("b")

	reqs := srv.snapshot()
	if len(reqs) != 7 {
		t.Fatalf("requests = %d, want 7", len(reqs))
	}
	if got := integrationStatuses(reqs); !reflect.DeepEqual(got, []int{200, 200, 200, 304, 200, 304, 200}) {
		t.Fatalf("statuses = %v, want [200 200 200 304 200 304 200]", got)
	}
	if got := integrationConditionals(reqs); !reflect.DeepEqual(got, []string{
		"", "", "", `"one-a"`, "", `"one-a"`, "",
	}) {
		t.Fatalf("If-None-Match = %v, want [\"\" \"\" \"\" one-a \"\" one-a \"\"]", got)
	}
	for i, req := range reqs {
		wantToken := tokenOne
		if i == 4 {
			wantToken = tokenTwo
		}
		if got := req.header.Get("Authorization"); got != "Bearer "+wantToken {
			t.Fatalf("request %d Authorization = %q, want bearer token %d", i, got, i)
		}
		for name, values := range req.header {
			if strings.EqualFold(name, "Authorization") {
				continue
			}
			if strings.Contains(name, tokenOne) || strings.Contains(name, tokenTwo) {
				t.Fatalf("request %d header name %q contains raw token", i, name)
			}
			for _, value := range values {
				if strings.Contains(value, tokenOne) || strings.Contains(value, tokenTwo) {
					t.Fatalf("request %d header %s = %q contains raw token", i, name, value)
				}
			}
		}
		if strings.Contains(req.path, tokenOne) || strings.Contains(req.path, tokenTwo) ||
			strings.Contains(req.query, tokenOne) || strings.Contains(req.query, tokenTwo) {
			t.Fatalf("request %d URL path/query contains raw token: %s?%s", i, req.path, req.query)
		}
	}

	keys := integrationCacheKeys(f)
	if len(keys) == 0 {
		t.Fatal("cache is empty after cached requests")
	}
	digestOne := integrationTokenDigest(tokenOne)
	digestTwo := integrationTokenDigest(tokenTwo)
	hasOne, hasTwo := false, false
	for _, key := range keys {
		if strings.Contains(key, tokenOne) || strings.Contains(key, tokenTwo) {
			t.Fatalf("cache key %q contains raw token", key)
		}
		if strings.Contains(key, digestOne) {
			hasOne = true
		}
		if strings.Contains(key, digestTwo) {
			hasTwo = true
		}
	}
	if !hasOne || !hasTwo {
		t.Fatalf("cache keys %v do not scope both token digests", keys)
	}
}

// TestTokenRedaction checks tokens stay out of request-derived errors, cache keys, and metrics.
func TestTokenRedaction(t *testing.T) {
	ctx := context.Background()

	t.Run("classified error and request headers hide token", func(t *testing.T) {
		const rawToken = "ghp_redaction_secret_999"
		clock := newIntegrationClock()
		after := newIntegrationAfter(clock, false)
		srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusUnauthorized, `{"message":"bad credentials `+rawToken+`"}`)
		})
		f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
			cfg.Token = rawToken
		})
		_, err := f.View("main").BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("BranchHead() error = %v, want auth", err)
		}
		if strings.Contains(err.Error(), rawToken) {
			t.Fatalf("error %q contains raw token", err.Error())
		}
		if !strings.Contains(err.Error(), "[masked]") {
			t.Fatalf("error %q does not contain [masked] placeholder", err.Error())
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || strings.Contains(apiErr.Message, rawToken) {
			t.Fatalf("error message %q contains raw token", apiErr.Message)
		}
		if !strings.Contains(apiErr.Message, "[masked]") {
			t.Fatalf("error message %q does not contain [masked] placeholder", apiErr.Message)
		}
		reqs := srv.snapshot()
		if len(reqs) != 1 {
			t.Fatalf("requests = %d, want 1", len(reqs))
		}
		if got := reqs[0].header.Get("Authorization"); got != "Bearer "+rawToken {
			t.Fatalf("Authorization = %q, want bearer token", got)
		}
		for name, values := range reqs[0].header {
			if strings.EqualFold(name, "Authorization") {
				continue
			}
			for _, value := range values {
				if strings.Contains(value, rawToken) {
					t.Fatalf("request header %s = %q contains raw token", name, value)
				}
			}
		}
		if keys := integrationCacheKeys(f); len(keys) != 0 {
			t.Fatalf("cache keys after 401 = %v, want none", keys)
		}
	})

	t.Run("foreign token shapes hidden", func(t *testing.T) {
		const rawToken = "ghp_current_secret_777"
		const foreignClassic = "gho_foreign_secret_111"
		const foreignFineGrained = "github_pat_foreign_secret_222"
		clock := newIntegrationClock()
		after := newIntegrationAfter(clock, false)
		srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusUnauthorized, `{"message":"bad credentials `+foreignClassic+` and `+foreignFineGrained+`"}`)
		})
		f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
			cfg.Token = rawToken
		})
		_, err := f.View("main").BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("BranchHead() error = %v, want auth", err)
		}
		if strings.Contains(err.Error(), foreignClassic) || strings.Contains(err.Error(), foreignFineGrained) {
			t.Fatalf("error %q leaks foreign token shape", err.Error())
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Message != "bad credentials [masked] and [masked]" {
			t.Fatalf("error message = %q, want masked foreign token shapes", apiErr)
		}
	})

	t.Run("token source error hides underlying message", func(t *testing.T) {
		const rawToken = "ghp_source_secret_888"
		clock := newIntegrationClock()
		after := newIntegrationAfter(clock, false)
		srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"unused"}}`)
		})
		src := &integrationTokenSource{token: rawToken, err: errors.New("refresh failed for " + rawToken)}
		f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
			cfg.Token = ""
			cfg.TokenSource = src
		})
		_, err := f.View("main").BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("BranchHead() error = %v, want auth", err)
		}
		if strings.Contains(err.Error(), rawToken) {
			t.Fatalf("error %q contains raw token", err.Error())
		}
		if srv.count() != 0 {
			t.Fatalf("requests after token source error = %d, want 0", srv.count())
		}
		if src.Calls() != 1 {
			t.Fatalf("token source calls = %d, want 1", src.Calls())
		}
	})
}

// TestScrubTokensMasksMessageAndCurrentHead checks multiple tokens are masked
// in both message fields used by error classification and write conflicts.
func TestScrubTokensMasksMessageAndCurrentHead(t *testing.T) {
	err := &Error{
		Kind:        Conflict,
		Message:     "failed with token-a and token-b",
		CurrentHead: "head token-a",
	}
	got := scrubTokens(err, "token-a", "", "token-b")
	if strings.Contains(got.Message, "token-a") || strings.Contains(got.Message, "token-b") {
		t.Fatalf("Message = %q, contains raw token", got.Message)
	}
	if got.Message != "failed with [masked] and [masked]" {
		t.Fatalf("Message = %q, want masked placeholders", got.Message)
	}
	if got.CurrentHead != "head [masked]" {
		t.Fatalf("CurrentHead = %q, want masked placeholder", got.CurrentHead)
	}
	if scrubTokens(nil, "token-a") != nil {
		t.Fatal("scrubTokens(nil) = non-nil, want nil")
	}

	overlap := scrubTokens(&Error{
		Kind:        Conflict,
		Message:     "ghp_abcdef123456",
		CurrentHead: "head ghp_abcdef123456",
	}, "ghp_abcdef", "ghp_abcdef123456")
	if overlap.Message != "[masked]" {
		t.Fatalf("overlapping Message = %q, want [masked]", overlap.Message)
	}
	if overlap.CurrentHead != "head [masked]" {
		t.Fatalf("overlapping CurrentHead = %q, want head [masked]", overlap.CurrentHead)
	}

	foreign := scrubTokens(&Error{
		Kind:        Conflict,
		Message:     "foreign github_pat_shape_123 and gho_shape_456",
		CurrentHead: "head ghs_shape_789",
	}, "ghp_current_shape_000")
	if foreign.Message != "foreign [masked] and [masked]" {
		t.Fatalf("foreign Message = %q, want foreign token shapes masked", foreign.Message)
	}
	if foreign.CurrentHead != "head [masked]" {
		t.Fatalf("foreign CurrentHead = %q, want foreign token shape masked", foreign.CurrentHead)
	}
}

// TestTokenConfigCredentialsIntegration checks Config.Credentials performs two
// BranchHead reads with a lazily cached gh credential and reports auth failures
// without sending HTTP requests or leaking secrets.
func TestTokenConfigCredentialsIntegration(t *testing.T) {
	ctx := context.Background()

	t.Run("two branch head reads reuse cached credentials", func(t *testing.T) {
		dir := t.TempDir()
		const token = "ghp_config_credentials_123"
		argFile := filepath.Join(dir, "args")
		script := filepath.Join(dir, "gh")
		body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + argFile + "'\nprintf '%s\\n' '" + token + "'\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatalf("write gh script: %v", err)
		}
		clock := newIntegrationClock()
		after := newIntegrationAfter(clock, false)
		srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"sha-main"}}`)
		})
		creds := NewCredentials(script, nil)
		f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
			cfg.Token = ""
			cfg.Credentials = creds
		})
		if _, err := os.Stat(argFile); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("New() ran gh: stat args = %v", err)
		}
		view := f.View("main")
		for i := 0; i < 2; i++ {
			sha, err := view.BranchHead(ctx, "main")
			if err != nil || sha != "sha-main" {
				t.Fatalf("BranchHead() call %d = (%q, %v), want (sha-main, nil)", i+1, sha, err)
			}
		}
		reqs := srv.snapshot()
		if len(reqs) != 2 {
			t.Fatalf("HTTP requests = %d, want 2", len(reqs))
		}
		for i, req := range reqs {
			if got := req.header.Get("Authorization"); got != "Bearer "+token {
				t.Fatalf("request %d Authorization = %q, want bearer credentials token", i+1, got)
			}
		}
		data, err := os.ReadFile(argFile)
		if err != nil {
			t.Fatalf("read gh args: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != 1 || lines[0] != "auth token --hostname github.com" {
			t.Fatalf("gh invocations = %q, want one auth token --hostname github.com", string(data))
		}
	})

	t.Run("gh failure is auth with zero requests and redacted", func(t *testing.T) {
		dir := t.TempDir()
		const secret = "ghp_config_secret_456"
		script := filepath.Join(dir, "gh")
		body := "#!/bin/sh\nprintf '" + secret + "\\n'\nprintf '" + secret + " rejected\\n' >&2\nexit 1\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatalf("write gh script: %v", err)
		}
		clock := newIntegrationClock()
		after := newIntegrationAfter(clock, false)
		srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"unused"}}`)
		})
		f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
			cfg.Token = ""
			cfg.Credentials = NewCredentials(script, nil)
		})
		_, err := f.View("main").BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("BranchHead() error = %v, want auth", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q leaks secret", err.Error())
		}
		if srv.count() != 0 {
			t.Fatalf("HTTP requests after credential failure = %d, want 0", srv.count())
		}
	})
}

// TestTokenConfigTokenSourceIntegration checks Config.TokenSource performs two
// BranchHead reads and reports auth failures without sending HTTP requests.
func TestTokenConfigTokenSourceIntegration(t *testing.T) {
	ctx := context.Background()

	t.Run("two branch head reads use token source", func(t *testing.T) {
		const token = "ghp_config_source_789"
		clock := newIntegrationClock()
		after := newIntegrationAfter(clock, false)
		srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"sha-source"}}`)
		})
		src := &integrationTokenSource{token: token}
		f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
			cfg.Token = ""
			cfg.TokenSource = src
		})
		view := f.View("main")
		for i := 0; i < 2; i++ {
			sha, err := view.BranchHead(ctx, "main")
			if err != nil || sha != "sha-source" {
				t.Fatalf("BranchHead() call %d = (%q, %v), want (sha-source, nil)", i+1, sha, err)
			}
		}
		reqs := srv.snapshot()
		if len(reqs) != 2 {
			t.Fatalf("HTTP requests = %d, want 2", len(reqs))
		}
		for i, req := range reqs {
			if got := req.header.Get("Authorization"); got != "Bearer "+token {
				t.Fatalf("request %d Authorization = %q, want bearer source token", i+1, got)
			}
		}
		if src.Calls() != 2 {
			t.Fatalf("TokenSource calls = %d, want 2", src.Calls())
		}
	})

	t.Run("token source failure is auth with zero requests", func(t *testing.T) {
		const secret = "ghp_source_secret_789"
		clock := newIntegrationClock()
		after := newIntegrationAfter(clock, false)
		srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"unused"}}`)
		})
		src := &integrationTokenSource{token: secret, err: errors.New("refresh failed for " + secret)}
		f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
			cfg.Token = ""
			cfg.TokenSource = src
		})
		_, err := f.View("main").BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("BranchHead() error = %v, want auth", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q leaks source secret", err.Error())
		}
		if srv.count() != 0 {
			t.Fatalf("HTTP requests after token failure = %d, want 0", srv.count())
		}
		if src.Calls() != 1 {
			t.Fatalf("TokenSource calls = %d, want 1", src.Calls())
		}
	})
}

type tokenTestRefresher struct {
	token        string
	err          error
	tokenCalls   atomic.Int32
	refreshCalls atomic.Int32
}

func (r *tokenTestRefresher) Token(context.Context) (string, error) {
	r.tokenCalls.Add(1)
	if r.err != nil {
		return "", r.err
	}
	return r.token, nil
}

func (r *tokenTestRefresher) Refresh(context.Context) (bool, error) {
	r.refreshCalls.Add(1)
	if r.err != nil {
		return false, r.err
	}
	return true, nil
}

// TestTokenSeamTokenAndAuthenticate checks the package-internal Token and
// Authenticate seam semantics for refreshing and non-refreshing sources.
func TestTokenSeamTokenAndAuthenticate(t *testing.T) {
	ctx := context.Background()

	t.Run("authenticate refreshes refresher without token call", func(t *testing.T) {
		refresher := &tokenTestRefresher{token: "token-refreshed"}
		f, err := New(Config{Owner: "owner", Repo: "repo", TokenSource: refresher})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		if err := f.(*factory).Authenticate(ctx); err != nil {
			t.Fatalf("Authenticate() error = %v, want nil", err)
		}
		if refresher.refreshCalls.Load() != 1 || refresher.tokenCalls.Load() != 0 {
			t.Fatalf("calls = refresh %d token %d, want refresh 1 token 0", refresher.refreshCalls.Load(), refresher.tokenCalls.Load())
		}
	})

	t.Run("authenticate falls back to token for non-refresher", func(t *testing.T) {
		src := &countingTokenSource{token: "token-verified"}
		f, err := New(Config{Owner: "owner", Repo: "repo", TokenSource: src})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		if err := f.(*factory).Authenticate(ctx); err != nil {
			t.Fatalf("Authenticate() error = %v, want nil", err)
		}
		if src.calls != 1 {
			t.Fatalf("Token calls = %d, want 1", src.calls)
		}
	})

	t.Run("authenticate refresh failure is auth and redacted", func(t *testing.T) {
		const secret = "ghp_refresh_secret_000"
		refresher := &tokenTestRefresher{err: errors.New("refresh failed for " + secret)}
		f, err := New(Config{Owner: "owner", Repo: "repo", TokenSource: refresher})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		err = f.(*factory).Authenticate(ctx)
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("Authenticate() error = %v, want auth", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("Authenticate() error %q leaks secret", err.Error())
		}
	})

	t.Run("token trims whitespace and verifies returned value", func(t *testing.T) {
		src := &countingTokenSource{token: "  token-trimmed  "}
		f, err := New(Config{Owner: "owner", Repo: "repo", TokenSource: src})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		tok, err := f.(*factory).Token(ctx)
		if err != nil || tok != "token-trimmed" {
			t.Fatalf("Token() = (%q, %v), want trimmed token", tok, err)
		}
	})
}

// TestTokenRotationCacheScopeIsolation checks credential rotation switches
// cache scope without clearing old entries: a new token misses the old
// scope's entry, and returning to the old token still hits its cached 304.
func TestTokenRotationCacheScopeIsolation(t *testing.T) {
	const path = "/repos/owner/repo/git/ref/heads/main"
	const (
		tokenOne = "ghp_scope_token_one"
		tokenTwo = "ghp_scope_token_two"
	)
	clock := newIntegrationClock()
	after := newIntegrationAfter(clock, false)
	src := &integrationTokenSource{token: tokenOne}
	srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			integrationWriteJSON(w, http.StatusNotFound, `{"message":"unexpected path"}`)
			return
		}
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		etag := `"` + auth + `-etag"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		sha := "sha-one"
		if auth == tokenTwo {
			sha = "sha-two"
		}
		integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"`+sha+`"}}`)
	})
	f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
		cfg.Token = ""
		cfg.TokenSource = src
	})
	view := f.View("main")
	read := func(want string) {
		t.Helper()
		sha, err := view.BranchHead(context.Background(), "main")
		if err != nil || sha != want {
			t.Fatalf("BranchHead() = (%q, %v), want (%q, nil)", sha, err, want)
		}
	}
	read("sha-one")
	src.SetToken(tokenTwo)
	read("sha-two")
	src.SetToken(tokenOne)
	read("sha-one")
	src.SetToken(tokenTwo)
	read("sha-two")

	reqs := srv.snapshot()
	if got := integrationStatuses(reqs); !reflect.DeepEqual(got, []int{200, 200, 304, 304}) {
		t.Fatalf("statuses = %v, want [200 200 304 304]", got)
	}
	want := []string{"", "", `"` + tokenOne + `-etag"`, `"` + tokenTwo + `-etag"`}
	if got := integrationConditionals(reqs); !reflect.DeepEqual(got, want) {
		t.Fatalf("If-None-Match = %v, want %v", got, want)
	}
}
