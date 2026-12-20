package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	parentgithub "github.com/wangzw/devflow/internal/external/github"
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
}

// TestParentClientTokenSource checks the parent github.Client satisfies
// TokenSource, loads credentials lazily through gh, and caches them across
// rest requests.
func TestParentClientTokenSource(t *testing.T) {
	ctx := context.Background()
	const token = "ghp_parent_lazy_token_123"
	dir := t.TempDir()
	script := filepath.Join(dir, "gh")
	calls := filepath.Join(dir, "calls")
	scriptBody := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> '%s'\nprintf '%%s\\n' '%s'\n", calls, token)
	if err := os.WriteFile(script, []byte(scriptBody), 0o755); err != nil {
		t.Fatalf("write gh script: %v", err)
	}
	parent, err := parentgithub.New(parentgithub.Options{GH: script})
	if err != nil {
		t.Fatalf("parentgithub.New() error = %v, want nil", err)
	}
	clock := newIntegrationClock()
	after := newIntegrationAfter(clock, false)
	srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
		integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"abc"}}`)
	})
	f := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
		cfg.Token = ""
		cfg.TokenSource = parent
	})
	if _, statErr := os.Stat(calls); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("New() ran gh: stat calls = %v", statErr)
	}
	if srv.count() != 0 {
		t.Fatalf("New() sent %d requests, want 0", srv.count())
	}

	view := f.View("main")
	for i := 0; i < 2; i++ {
		sha, branchErr := view.BranchHead(ctx, "main")
		if branchErr != nil || sha != "abc" {
			t.Fatalf("BranchHead() call %d = (%q, %v), want (abc, nil)", i+1, sha, branchErr)
		}
	}
	reqs := srv.snapshot()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	for i, req := range reqs {
		if got := req.header.Get("Authorization"); got != "Bearer "+token {
			t.Fatalf("request %d Authorization = %q, want parent token", i, got)
		}
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("read gh calls: %v", err)
	}
	gotArgs := strings.Fields(string(data))
	wantArgs := []string{"auth", "token", "--hostname", "github.com"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("gh calls = %q, want %q", gotArgs, wantArgs)
	}

	t.Run("parent token failure maps to auth without a request", func(t *testing.T) {
		badParent, err := parentgithub.New(parentgithub.Options{GH: filepath.Join(dir, "missing-gh")})
		if err != nil {
			t.Fatalf("parentgithub.New() error = %v, want nil", err)
		}
		srv2 := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"unused"}}`)
		})
		f2 := newIntegrationFactory(t, srv2, clock, after, func(cfg *Config) {
			cfg.Token = ""
			cfg.TokenSource = badParent
		})
		_, err = f2.View("main").BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("BranchHead() error = %v, want auth", err)
		}
		if srv2.count() != 0 {
			t.Fatalf("requests after parent token failure = %d, want 0", srv2.count())
		}
	})
}
