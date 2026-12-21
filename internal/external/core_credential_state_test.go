package external

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func TestReadCredentialChangeClearsCoreState(t *testing.T) {
	t.Parallel()

	const (
		oldToken   = "old-token"
		freshToken = "fresh-token"
		repoPath   = "/repos/example/app"
	)
	resetAt := fixtureStart.Add(time.Hour)
	clk := testclock.New(fixtureStart)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(oldToken+"\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	script := tokenWriteScript(t, "gh", "#!/bin/sh\ncat "+originShellQuote(tokenFile)+"\n")

	var (
		mu    sync.Mutex
		mode  int
		auths []string
	)
	setMode := func(next int) {
		mu.Lock()
		mode = next
		mu.Unlock()
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		current := mode
		mu.Unlock()
		if r.URL.Path != repoPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch current {
		case 0:
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "500")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			_, _ = io.WriteString(w, `{"full_name":"example/app"}`)
		case 1:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
		case 2:
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
		default:
			_, _ = io.WriteString(w, `{"full_name":"example/app"}`)
		}
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	m := newModule(Options{Clock: clk, GitHubAPI: server.URL, GH: script}, nil)
	if _, err := readGitHubPage(t.Context(), m, repoPath, nil); err != nil {
		t.Fatalf("lazy read without Authenticate: %v", err)
	}
	if until, low := m.gh.Low(); !low || !until.Equal(resetAt) {
		t.Fatalf("Low() after low-quota read = (%v, %v), want (%v, true)", until, low, resetAt)
	}

	setMode(1)
	_, err := readGitHubPage(t.Context(), m, repoPath, nil)
	if err == nil {
		t.Fatal("unauthorized read succeeded, want error")
	}
	if kind, ok := github.KindOf(err); !ok || kind != github.Auth {
		t.Fatalf("unauthorized read error = %v, want auth", err)
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Fatalf("unauthorized read code = %q, %v; want external-unavailable", code, ok)
	}

	clk.Advance(10 * time.Minute)
	setMode(2)
	_, err = readGitHubPage(t.Context(), m, repoPath, nil)
	if err == nil {
		t.Fatal("rate-limited read succeeded, want error")
	}
	if kind, ok := github.KindOf(err); !ok || kind != github.RateLimited {
		t.Fatalf("rate-limited read error = %v, want rate-limited", err)
	}
	pauseUntil := fixtureStart.Add(12 * time.Minute)
	if until, paused := m.gh.Pause(); !paused || !until.Equal(pauseUntil) {
		t.Fatalf("Pause() after rate limit = (%v, %v), want (%v, true)", until, paused, pauseUntil)
	}
	if _, low := m.gh.Low(); !low {
		t.Fatal("Low() = false after 401 and rate limit, want previous low state")
	}

	mu.Lock()
	before := len(auths)
	mu.Unlock()
	if err := m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate with unchanged token: %v", err)
	}
	if until, paused := m.gh.Pause(); !paused || !until.Equal(pauseUntil) {
		t.Fatalf("Pause() after unchanged token = (%v, %v), want preserved %v", until, paused, pauseUntil)
	}
	if _, low := m.gh.Low(); !low {
		t.Fatal("Low() = false after unchanged token, want preserved low state")
	}
	if _, err := readGitHubPage(t.Context(), m, repoPath, nil); err == nil {
		t.Fatal("paused read succeeded, want rate-limited error")
	} else if kind, ok := github.KindOf(err); !ok || kind != github.RateLimited {
		t.Fatalf("paused read error = %v, want rate-limited", err)
	}
	mu.Lock()
	afterPausedRead := len(auths)
	mu.Unlock()
	if afterPausedRead != before {
		t.Fatalf("paused read sent requests: auths before %d after %d", before, afterPausedRead)
	}

	if err := os.WriteFile(tokenFile, []byte(freshToken+"\n"), 0o600); err != nil {
		t.Fatalf("write fresh token: %v", err)
	}
	setMode(3)
	if err := m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate with fresh token: %v", err)
	}
	if until, paused := m.gh.Pause(); paused {
		t.Fatalf("Pause() after credential change = (%v, true), want cleared", until)
	}
	if until, low := m.gh.Low(); low {
		t.Fatalf("Low() after credential change = (%v, true), want cleared", until)
	}
	if tok, err := m.Token(t.Context()); err != nil || tok != freshToken {
		t.Fatalf("Token() after credential change = (%q, %v), want %q", tok, err, freshToken)
	}
	if _, err := readGitHubPage(t.Context(), m, repoPath, nil); err != nil {
		t.Fatalf("read after credential change: %v", err)
	}

	mu.Lock()
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	wantAuths := []string{
		"Bearer " + oldToken,
		"Bearer " + oldToken,
		"Bearer " + oldToken,
		"Bearer " + freshToken,
	}
	if strings.Join(gotAuths, ",") != strings.Join(wantAuths, ",") {
		t.Errorf("Authorization values = %v, want %v", gotAuths, wantAuths)
	}
}
