package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const (
	credentialOldToken   = "old-token"
	credentialFreshToken = "fresh-token"
)

func credentialTestHarness(t *testing.T, f *credentialsFixture, handler http.HandlerFunc, mutate func(*Config)) (*pipeTestHarness, *Credentials) {
	t.Helper()
	creds := NewCredentials(f.script, testclock.New(time.Unix(1700000000, 0)))
	h := newPipeTestHarness(t, handler, func(cfg *Config) {
		cfg.Token = ""
		cfg.Credentials = creds
		if mutate != nil {
			mutate(cfg)
		}
	})
	return h, creds
}

func credentialResetCounter(f *factory) *atomic.Int32 {
	var resets atomic.Int32
	f.addCredentialResetHook(func() { resets.Add(1) })
	return &resets
}

// TestCredentialNewCredentialClearsState checks that lazy loading or refreshing
// to a different credential clears pause, low quota, backoff and probe state
// reserved for the previous credential.
func TestCredentialNewCredentialClearsState(t *testing.T) {
	t.Parallel()

	t.Run("lazy load clears pause and low quota", func(t *testing.T) {
		t.Parallel()

		start := time.Unix(1700000000, 0)
		resetAt := start.Add(time.Hour)
		var newMode atomic.Bool
		var (
			mu    sync.Mutex
			auths []string
		)
		handler := func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if newMode.Load() {
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "4999")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				_, _ = io.WriteString(w, `{"object":{"sha":"fresh-sha"}}`)
				return
			}
			w.Header().Set("X-RateLimit-Limit", "100")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
		}
		f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
		h, creds := credentialTestHarness(t, f, handler, func(cfg *Config) {
			cfg.Budget = Budget{perTick: defaultPerTick, limit: 1000, reserve: 10}
		})
		view := h.factory.View("main")
		if _, err := view.BranchHead(context.Background(), "main"); err == nil {
			t.Fatal("BranchHead() error = nil, want rate-limited error")
		}
		before := integrationGateSnapshot(h.factory)
		if !before.resetPending || !before.resetAt.Equal(resetAt) {
			t.Fatalf("gate pause = (pending %v, reset %v), want active until %v", before.resetPending, before.resetAt, resetAt)
		}
		if before.limit != 100 || before.remaining != 0 {
			t.Fatalf("gate quota = (%d/%d), want exhausted 0/100", before.remaining, before.limit)
		}
		if until, low := h.factory.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("Low() before credential change = (%v, %v), want (%v, true)", until, low, resetAt)
		}
		resets := credentialResetCounter(h.factory)

		creds.mu.Lock()
		creds.tok = ""
		creds.mu.Unlock()
		writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
		newMode.Store(true)
		tok, err := h.factory.Token(context.Background())
		if err != nil || tok != credentialFreshToken {
			t.Fatalf("Token() after lazy reload = (%q, %v), want %q", tok, err, credentialFreshToken)
		}
		if got := resets.Load(); got != 1 {
			t.Fatalf("credential reset hooks after lazy change = %d, want 1", got)
		}
		after := integrationGateSnapshot(h.factory)
		if after.resetPending || !after.resetAt.IsZero() || !after.secondaryUntil.IsZero() || after.resource != "" {
			t.Fatalf("gate pause after new credential = %+v, want cleared", after)
		}
		if after.limit != 1000 || after.reserve != 10 || after.remaining != 1000 || after.tokens != 1000 {
			t.Fatalf("gate quota after new credential = %+v, want configured 1000/10 full", after)
		}
		if after.backoffAttempt != 0 || after.backoff != 0 || !after.backoffUntil.IsZero() || after.probeInFlight {
			t.Fatalf("gate backoff after new credential = %+v, want cleared", after)
		}
		if until, low := h.factory.Low(); low || !until.IsZero() {
			t.Fatalf("Low() after new credential = (%v, %v), want (zero, false)", until, low)
		}

		sha, err := view.BranchHead(context.Background(), "main")
		if err != nil || sha != "fresh-sha" {
			t.Fatalf("BranchHead() after new credential = (%q, %v), want fresh-sha", sha, err)
		}
		mu.Lock()
		gotAuths := append([]string(nil), auths...)
		mu.Unlock()
		wantAuths := []string{"Bearer " + credentialOldToken, "Bearer " + credentialFreshToken}
		if strings.Join(gotAuths, ",") != strings.Join(wantAuths, ",") {
			t.Fatalf("Authorization values = %v, want %v", gotAuths, wantAuths)
		}
	})

	t.Run("refresh clears pause and low quota", func(t *testing.T) {
		t.Parallel()

		start := time.Unix(1700000000, 0)
		resetAt := start.Add(time.Hour)
		var newMode atomic.Bool
		handler := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if newMode.Load() {
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "4999")
				_, _ = io.WriteString(w, `{"object":{"sha":"fresh-sha"}}`)
				return
			}
			w.Header().Set("X-RateLimit-Limit", "100")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
		}
		f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
		h, _ := credentialTestHarness(t, f, handler, nil)
		view := h.factory.View("main")
		if _, err := view.BranchHead(context.Background(), "main"); err == nil {
			t.Fatal("BranchHead() error = nil, want rate-limited error")
		}
		if snap := integrationGateSnapshot(h.factory); !snap.resetPending {
			t.Fatalf("gate resetPending = false, want true before refresh")
		}
		if until, low := h.factory.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("Low() before refresh = (%v, %v), want (%v, true)", until, low, resetAt)
		}
		resets := credentialResetCounter(h.factory)

		writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
		newMode.Store(true)
		if err := h.factory.Authenticate(context.Background()); err != nil {
			t.Fatalf("Authenticate() error = %v, want nil", err)
		}
		if got := resets.Load(); got != 1 {
			t.Fatalf("credential reset hooks after refresh = %d, want 1", got)
		}
		after := integrationGateSnapshot(h.factory)
		if after.resetPending || !after.resetAt.IsZero() || after.limit != defaultQuotaLimit || after.remaining != defaultQuotaLimit || after.tokens != float64(defaultQuotaLimit) {
			t.Fatalf("gate state after refresh = %+v, want cleared defaults", after)
		}
		if until, low := h.factory.Low(); low || !until.IsZero() {
			t.Fatalf("Low() after refresh = (%v, %v), want (zero, false)", until, low)
		}
		sha, err := view.BranchHead(context.Background(), "main")
		if err != nil || sha != "fresh-sha" {
			t.Fatalf("BranchHead() after refresh = (%q, %v), want fresh-sha", sha, err)
		}
	})

	t.Run("new credential clears backoff and probe", func(t *testing.T) {
		t.Parallel()

		handler := func(w http.ResponseWriter, r *http.Request) {
			pipeTestWriteJSON(w, http.StatusServiceUnavailable, `{"message":"unavailable"}`)
		}
		f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
		h, _ := credentialTestHarness(t, f, handler, nil)
		view := h.factory.View("main")
		if _, err := view.BranchHead(context.Background(), "main"); err == nil {
			t.Fatal("BranchHead() error = nil, want github error after 503 retries")
		}
		before := integrationGateSnapshot(h.factory)
		if before.backoffAttempt != maxRequestAttempts || before.backoffUntil.IsZero() {
			t.Fatalf("gate backoff before change = %+v, want %d attempts with future limit", before, maxRequestAttempts)
		}
		adm := h.factory.admission
		adm.mu.Lock()
		adm.probeInFlight = true
		adm.probeWaiter = &waiter{}
		adm.mu.Unlock()
		resets := credentialResetCounter(h.factory)

		writeCredentialsFile(t, f.tokenFile, credentialOldToken+"\n")
		if err := h.factory.Authenticate(context.Background()); err != nil {
			t.Fatalf("Authenticate() with same token error = %v, want nil", err)
		}
		if got := resets.Load(); got != 0 {
			t.Fatalf("credential reset hooks after unchanged refresh = %d, want 0", got)
		}
		same := integrationGateSnapshot(h.factory)
		if same.backoffAttempt != maxRequestAttempts || !same.probeInFlight {
			t.Fatalf("gate backoff after unchanged refresh = %+v, want retained", same)
		}

		writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
		if err := h.factory.Authenticate(context.Background()); err != nil {
			t.Fatalf("Authenticate() with new token error = %v, want nil", err)
		}
		if got := resets.Load(); got != 1 {
			t.Fatalf("credential reset hooks after changed refresh = %d, want 1", got)
		}
		after := integrationGateSnapshot(h.factory)
		if after.backoffAttempt != 0 || after.backoff != 0 || !after.backoffUntil.IsZero() || after.probeInFlight {
			t.Fatalf("gate backoff after new credential = %+v, want cleared", after)
		}
		adm.mu.Lock()
		probeWaiter := adm.probeWaiter
		adm.mu.Unlock()
		if probeWaiter != nil {
			t.Fatal("gate probeWaiter after new credential is non-nil, want cleared")
		}
	})

	t.Run("token refresher change clears state", func(t *testing.T) {
		t.Parallel()

		handler := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
		}
		refresher := &tokenTestRefresher{token: "refreshed-token"}
		h := newPipeTestHarness(t, handler, func(cfg *Config) {
			cfg.Token = ""
			cfg.TokenSource = refresher
		})
		view := h.factory.View("main")
		if _, err := view.BranchHead(context.Background(), "main"); err == nil {
			t.Fatal("BranchHead() error = nil, want rate-limited error")
		}
		before := integrationGateSnapshot(h.factory)
		if before.secondaryUntil.IsZero() {
			t.Fatal("gate secondaryUntil = zero, want secondary pause before refresh")
		}
		resets := credentialResetCounter(h.factory)
		if err := h.factory.Authenticate(context.Background()); err != nil {
			t.Fatalf("Authenticate() error = %v, want nil", err)
		}
		if refresher.refreshCalls.Load() != 1 {
			t.Fatalf("Refresh calls = %d, want 1", refresher.refreshCalls.Load())
		}
		if got := resets.Load(); got != 1 {
			t.Fatalf("credential reset hooks = %d, want 1", got)
		}
		if after := integrationGateSnapshot(h.factory); !after.secondaryUntil.IsZero() {
			t.Fatalf("gate secondaryUntil after refresher change = %v, want zero", after.secondaryUntil)
		}
	})
}

// TestCredentialUnchangedOrFailedRefreshKeepsState checks that refreshing the
// same credential or failing to obtain a new credential preserves pause state
// and the previous cached credential.
func TestCredentialUnchangedOrFailedRefreshKeepsState(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
	}
	f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
	h, creds := credentialTestHarness(t, f, handler, nil)
	if changed, refreshErr := creds.Refresh(context.Background()); refreshErr != nil || !changed {
		t.Fatalf("Refresh() before request = (%v, %v), want (true, nil)", changed, refreshErr)
	}
	if tok := creds.Current(); tok != credentialOldToken {
		t.Fatalf("Current() after preload = %q, want %q", tok, credentialOldToken)
	}
	wantUntil := h.clock.Now().Add(30 * time.Second)
	view := h.factory.View("main")
	sha, err := view.BranchHead(context.Background(), "main")
	if sha != "" {
		t.Fatalf("BranchHead() sha = %q, want empty on error", sha)
	}
	if kind, ok := KindOf(err); !ok || kind != RateLimited {
		t.Fatalf("BranchHead() error = %v, want rate-limited", err)
	}
	before := integrationGateSnapshot(h.factory)
	if !before.secondaryUntil.Equal(wantUntil) {
		t.Fatalf("gate secondaryUntil = %v, want %v (BranchHead error: %v)", before.secondaryUntil, wantUntil, err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("HTTP requests = %d, want 1", got)
	}
	resets := credentialResetCounter(h.factory)

	writeCredentialsFile(t, f.tokenFile, credentialOldToken+"\n")
	if err = h.factory.Authenticate(context.Background()); err != nil {
		t.Fatalf("Authenticate() same token error = %v, want nil", err)
	}
	if got := resets.Load(); got != 0 {
		t.Fatalf("credential reset hooks after same token = %d, want 0", got)
	}
	if same := integrationGateSnapshot(h.factory); !same.secondaryUntil.Equal(wantUntil) {
		t.Fatalf("gate secondaryUntil after same token = %v, want %v", same.secondaryUntil, wantUntil)
	}

	writeCredentialsFile(t, f.control, "fail")
	err = h.factory.Authenticate(context.Background())
	if err == nil {
		t.Fatal("Authenticate() failure error = nil, want auth error")
	}
	if kind, ok := KindOf(err); !ok || kind != Auth {
		t.Fatalf("Authenticate() failure kind = %q (%v), want auth", kind, ok)
	}
	if got := resets.Load(); got != 0 {
		t.Fatalf("credential reset hooks after failure = %d, want 0", got)
	}
	if got := creds.Current(); got != credentialOldToken {
		t.Fatalf("Current() after failed refresh = %q, want %q", got, credentialOldToken)
	}
	if failed := integrationGateSnapshot(h.factory); !failed.secondaryUntil.Equal(wantUntil) {
		t.Fatalf("gate secondaryUntil after failed refresh = %v, want %v", failed.secondaryUntil, wantUntil)
	}
}

// TestCredentialUnauthorizedThenNewCredential checks that a 401 response is
// classified as Auth and a later credential change clears stale state and
// authorizes the following request with the fresh credential.
func TestCredentialUnauthorizedThenNewCredential(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		auths []string
	)
	handler := func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		auths = append(auths, auth)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if auth != "Bearer "+credentialFreshToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		_, _ = io.WriteString(w, `{"object":{"sha":"fresh-sha"}}`)
	}
	f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
	h, _ := credentialTestHarness(t, f, handler, nil)
	view := h.factory.View("main")
	_, err := view.BranchHead(context.Background(), "main")
	if kind, ok := KindOf(err); !ok || kind != Auth {
		t.Fatalf("BranchHead() error = %v, want auth", err)
	}
	resets := credentialResetCounter(h.factory)

	writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
	if authErr := h.factory.Authenticate(context.Background()); authErr != nil {
		t.Fatalf("Authenticate() error = %v, want nil", authErr)
	}
	if got := resets.Load(); got != 1 {
		t.Fatalf("credential reset hooks after new credential = %d, want 1", got)
	}
	after := integrationGateSnapshot(h.factory)
	if after.resetPending || !after.resetAt.IsZero() || !after.secondaryUntil.IsZero() || after.backoffAttempt != 0 || after.probeInFlight {
		t.Fatalf("gate state after new credential = %+v, want cleared", after)
	}
	sha, err := view.BranchHead(context.Background(), "main")
	if err != nil || sha != "fresh-sha" {
		t.Fatalf("BranchHead() with fresh credential = (%q, %v), want fresh-sha", sha, err)
	}
	mu.Lock()
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	wantAuths := []string{"Bearer " + credentialOldToken, "Bearer " + credentialFreshToken}
	if strings.Join(gotAuths, ",") != strings.Join(wantAuths, ",") {
		t.Fatalf("Authorization values = %v, want %v", gotAuths, wantAuths)
	}
}

// TestCredentialConcurrentAuthenticateKeepsNewPause checks that two
// Authenticate calls yielding the same credential do not clear a pause started
// between them.
func TestCredentialConcurrentAuthenticateKeepsNewPause(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
	}
	f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
	gate := filepath.Join(f.dir, "gate")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatalf("mkfifo gate: %v", err)
	}
	h, creds := credentialTestHarness(t, f, handler, nil)
	fac := h.factory
	ctx := context.Background()
	if err := fac.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate() old token error = %v, want nil", err)
	}

	writeCredentialsFile(t, f.control, "gated")
	writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
	firstResult := make(chan error, 1)
	go func() { firstResult <- fac.Authenticate(ctx) }()
	credentialsWaitFile(t, f.markerFile)

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { credentialsReleaseGate(t, gate) })
	}
	defer release()

	writeCredentialsFile(t, f.control, "ok")
	if err := fac.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate() new token error = %v, want nil", err)
	}
	if got := creds.Current(); got != credentialFreshToken {
		t.Fatalf("Current() = %q, want %q", got, credentialFreshToken)
	}
	view := h.factory.View("main")
	if _, err := view.BranchHead(ctx, "main"); err == nil {
		t.Fatal("BranchHead() error = nil, want rate-limited error")
	}
	wantUntil := h.clock.Now().Add(time.Minute)
	paused := integrationGateSnapshot(h.factory)
	if !paused.secondaryUntil.Equal(wantUntil) {
		t.Fatalf("gate secondaryUntil = %v, want %v", paused.secondaryUntil, wantUntil)
	}
	resets := credentialResetCounter(fac)

	release()
	if err := credentialsWaitResult(t, firstResult, "gated Authenticate"); err != nil {
		t.Fatalf("gated Authenticate() error = %v, want nil", err)
	}
	if got := resets.Load(); got != 0 {
		t.Fatalf("credential reset hooks after same-token Authenticate = %d, want 0", got)
	}
	if after := integrationGateSnapshot(h.factory); !after.secondaryUntil.Equal(wantUntil) {
		t.Fatalf("gate secondaryUntil after gated Authenticate = %v, want %v", after.secondaryUntil, wantUntil)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("HTTP requests = %d, want 1", got)
	}
}

// TestCredentialChangeKeepsCacheEntries checks that credential rotation leaves
// cache storage intact while new credentials do not hit entries scoped to the
// previous token digest.
func TestCredentialChangeKeepsCacheEntries(t *testing.T) {
	t.Parallel()

	var (
		mu           sync.Mutex
		statuses     []int
		conditionals []string
	)
	handler := func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		etag := `"old-etag"`
		if auth == "Bearer "+credentialFreshToken {
			etag = `"fresh-etag"`
		}
		ifNone := r.Header.Get("If-None-Match")
		mu.Lock()
		conditionals = append(conditionals, ifNone)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", etag)
		if ifNone == etag {
			mu.Lock()
			statuses = append(statuses, http.StatusNotModified)
			mu.Unlock()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		mu.Lock()
		statuses = append(statuses, http.StatusOK)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"object":{"sha":"cached-sha"}}`)
	}
	f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
	h, _ := credentialTestHarness(t, f, handler, nil)
	view := h.factory.View("main")
	for i := 0; i < 2; i++ {
		sha, err := view.BranchHead(context.Background(), "main")
		if err != nil || sha != "cached-sha" {
			t.Fatalf("BranchHead() call %d = (%q, %v), want cached-sha", i+1, sha, err)
		}
	}
	writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
	if err := h.factory.Authenticate(context.Background()); err != nil {
		t.Fatalf("Authenticate() error = %v, want nil", err)
	}
	sha, err := view.BranchHead(context.Background(), "main")
	if err != nil || sha != "cached-sha" {
		t.Fatalf("BranchHead() after rotation = (%q, %v), want cached-sha", sha, err)
	}
	mu.Lock()
	gotStatuses := append([]int(nil), statuses...)
	gotConditionals := append([]string(nil), conditionals...)
	mu.Unlock()
	if len(gotStatuses) != 3 || gotStatuses[0] != http.StatusOK || gotStatuses[1] != http.StatusNotModified || gotStatuses[2] != http.StatusOK {
		t.Fatalf("statuses = %v, want [200 304 200]", gotStatuses)
	}
	if len(gotConditionals) != 3 || gotConditionals[0] != "" || gotConditionals[1] != `"old-etag"` || gotConditionals[2] != "" {
		t.Fatalf("If-None-Match values = %v, want [\"\" old-etag \"\"]", gotConditionals)
	}
	keys := integrationCacheKeys(h.factory)
	digestOld := integrationTokenDigest(credentialOldToken)
	digestFresh := integrationTokenDigest(credentialFreshToken)
	hasOld, hasFresh := false, false
	for _, key := range keys {
		if strings.Contains(key, credentialOldToken) || strings.Contains(key, credentialFreshToken) {
			t.Fatalf("cache key %q contains raw token", key)
		}
		if strings.Contains(key, digestOld) {
			hasOld = true
		}
		if strings.Contains(key, digestFresh) {
			hasFresh = true
		}
	}
	if !hasOld || !hasFresh {
		t.Fatalf("cache keys %v want both old and fresh token digest scopes retained", keys)
	}
}

// TestCredentialExternalReadNewCredentialClearsState checks that a changed
// ExternalRead credential clears pause, low quota, and 401 rejection/probe
// state through both refresh and lazy loading while an unchanged credential
// keeps them.
func TestCredentialExternalReadNewCredentialClearsState(t *testing.T) {
	t.Parallel()

	t.Run("refresh clears pause low and rejected state", func(t *testing.T) {
		t.Parallel()

		start := time.Unix(1700000000, 0)
		resetAt := start.Add(time.Hour)
		var (
			mu       sync.Mutex
			auths    []string
			requests atomic.Int32
		)
		handler := func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			mu.Lock()
			auths = append(auths, auth)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if auth != "Bearer "+credentialOldToken {
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "4999")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				_, _ = io.WriteString(w, `{"object":{"sha":"fresh-sha"}}`)
				return
			}
			if requests.Add(1) == 1 {
				w.Header().Set("Retry-After", "600")
				w.Header().Set("X-RateLimit-Limit", "100")
				w.Header().Set("X-RateLimit-Remaining", "19")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
		}
		f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
		h, _ := credentialTestHarness(t, f, handler, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		fac := h.factory
		view := fac.View("main")
		ctx := context.Background()

		_, err := view.BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("first BranchHead() error = %v, want rate-limited", err)
		}
		if until, paused := fac.Pause(); !paused || !until.Equal(start.Add(10*time.Minute)) {
			t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, start.Add(10*time.Minute))
		}
		if until, low := fac.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("Low() = (%v, %v), want (%v, true)", until, low, resetAt)
		}
		_, err = view.BranchHead(ctx, "main")
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("paused BranchHead() error = %v, want rate-limited", err)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests while paused = %d, want 1", requests.Load())
		}

		h.clock.Advance(10 * time.Minute)
		_, err = view.BranchHead(ctx, "main")
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("401 BranchHead() error = %v, want status 401", err)
		}
		if probe, blocked := fac.admission.credentialProbe(credentialOldToken); probe != 0 || !blocked {
			t.Fatalf("credentialProbe(old-token) = (%d, %v), want (0, true)", probe, blocked)
		}
		if _, low := fac.Low(); !low {
			t.Fatal("Low() after 401 = false, want true")
		}
		h.clock.Advance(10 * time.Minute)
		if probe, blocked := fac.admission.credentialProbe(credentialOldToken); probe == 0 || blocked {
			t.Fatalf("credentialProbe(old-token) after window = (%d, %v), want active probe", probe, blocked)
		}

		resets := credentialResetCounter(fac)
		writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
		if authErr := fac.Authenticate(ctx); authErr != nil {
			t.Fatalf("Authenticate() error = %v, want nil", authErr)
		}
		if got := resets.Load(); got != 1 {
			t.Fatalf("credential reset hooks after change = %d, want 1", got)
		}
		if until, paused := fac.Pause(); paused || !until.IsZero() {
			t.Fatalf("Pause() after new credential = (%v, %v), want (zero, false)", until, paused)
		}
		if until, low := fac.Low(); low || !until.IsZero() {
			t.Fatalf("Low() after new credential = (%v, %v), want (zero, false)", until, low)
		}
		if probe, blocked := fac.admission.credentialProbe(credentialOldToken); probe != 0 || blocked {
			t.Fatalf("credentialProbe(old-token) after new credential = (%d, %v), want (0, false)", probe, blocked)
		}
		if probe, blocked := fac.admission.credentialProbe(credentialFreshToken); probe != 0 || blocked {
			t.Fatalf("credentialProbe(fresh-token) after new credential = (%d, %v), want (0, false)", probe, blocked)
		}
		fac.admission.mu.Lock()
		rejected, activeProbe := fac.admission.rejectedToken, fac.admission.activeCredentialProbe
		fac.admission.mu.Unlock()
		if rejected != "" || activeProbe != 0 {
			t.Fatalf("rejected state after new credential = (%q, %d), want empty and zero", rejected, activeProbe)
		}

		sha, err := view.BranchHead(ctx, "main")
		if err != nil || sha != "fresh-sha" {
			t.Fatalf("BranchHead() with fresh credential = (%q, %v), want fresh-sha", sha, err)
		}
		mu.Lock()
		gotAuths := append([]string(nil), auths...)
		mu.Unlock()
		wantAuths := []string{"Bearer " + credentialOldToken, "Bearer " + credentialOldToken, "Bearer " + credentialFreshToken}
		if strings.Join(gotAuths, ",") != strings.Join(wantAuths, ",") {
			t.Fatalf("Authorization values = %v, want %v", gotAuths, wantAuths)
		}
	})

	t.Run("lazy load clears pause and low quota", func(t *testing.T) {
		t.Parallel()

		start := time.Unix(1700000000, 0)
		resetAt := start.Add(time.Hour)
		var newMode atomic.Bool
		handler := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if newMode.Load() {
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "4999")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				_, _ = io.WriteString(w, `{"object":{"sha":"fresh-sha"}}`)
				return
			}
			w.Header().Set("Retry-After", "600")
			w.Header().Set("X-RateLimit-Limit", "100")
			w.Header().Set("X-RateLimit-Remaining", "19")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
		}
		f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
		h, creds := credentialTestHarness(t, f, handler, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		fac := h.factory
		view := fac.View("main")
		ctx := context.Background()
		if _, err := view.BranchHead(ctx, "main"); err == nil {
			t.Fatal("BranchHead() error = nil, want rate-limited error")
		}
		if until, paused := fac.Pause(); !paused || !until.Equal(start.Add(10*time.Minute)) {
			t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, start.Add(10*time.Minute))
		}
		if until, low := fac.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("Low() = (%v, %v), want (%v, true)", until, low, resetAt)
		}
		resets := credentialResetCounter(fac)

		creds.mu.Lock()
		creds.tok = ""
		creds.mu.Unlock()
		writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
		newMode.Store(true)
		tok, err := fac.Token(ctx)
		if err != nil || tok != credentialFreshToken {
			t.Fatalf("Token() after lazy reload = (%q, %v), want %q", tok, err, credentialFreshToken)
		}
		if got := resets.Load(); got != 1 {
			t.Fatalf("credential reset hooks after lazy change = %d, want 1", got)
		}
		if until, paused := fac.Pause(); paused || !until.IsZero() {
			t.Fatalf("Pause() after lazy change = (%v, %v), want (zero, false)", until, paused)
		}
		if until, low := fac.Low(); low || !until.IsZero() {
			t.Fatalf("Low() after lazy change = (%v, %v), want (zero, false)", until, low)
		}
		sha, err := view.BranchHead(ctx, "main")
		if err != nil || sha != "fresh-sha" {
			t.Fatalf("BranchHead() after lazy change = (%q, %v), want fresh-sha", sha, err)
		}
	})

	t.Run("unchanged credential keeps pause and low quota", func(t *testing.T) {
		t.Parallel()

		start := time.Unix(1700000000, 0)
		resetAt := start.Add(time.Hour)
		handler := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "600")
			w.Header().Set("X-RateLimit-Limit", "100")
			w.Header().Set("X-RateLimit-Remaining", "19")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
		}
		f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
		h, _ := credentialTestHarness(t, f, handler, func(cfg *Config) {
			cfg.Policy = ExternalReadPolicy()
		})
		fac := h.factory
		view := fac.View("main")
		ctx := context.Background()
		if _, err := view.BranchHead(ctx, "main"); err == nil {
			t.Fatal("BranchHead() error = nil, want rate-limited error")
		}
		resets := credentialResetCounter(fac)
		writeCredentialsFile(t, f.tokenFile, credentialOldToken+"\n")
		if err := fac.Authenticate(ctx); err != nil {
			t.Fatalf("Authenticate() with same token error = %v, want nil", err)
		}
		if got := resets.Load(); got != 0 {
			t.Fatalf("credential reset hooks after unchanged refresh = %d, want 0", got)
		}
		if until, paused := fac.Pause(); !paused || !until.Equal(start.Add(10*time.Minute)) {
			t.Fatalf("Pause() after unchanged refresh = (%v, %v), want (%v, true)", until, paused, start.Add(10*time.Minute))
		}
		if until, low := fac.Low(); !low || !until.Equal(resetAt) {
			t.Fatalf("Low() after unchanged refresh = (%v, %v), want (%v, true)", until, low, resetAt)
		}
	})
}

// TestCredentialExternalReadConcurrentAuthenticateKeepsNewPause checks that
// two Authenticate calls yielding the same ExternalRead credential do not clear
// a pause started between them.
func TestCredentialExternalReadConcurrentAuthenticateKeepsNewPause(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
	}
	f := newCredentialsFixture(t, "ok", credentialOldToken+"\n")
	gate := filepath.Join(f.dir, "gate")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatalf("mkfifo gate: %v", err)
	}
	h, creds := credentialTestHarness(t, f, handler, func(cfg *Config) {
		cfg.Policy = ExternalReadPolicy()
	})
	fac := h.factory
	ctx := context.Background()
	if err := fac.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate() old token error = %v, want nil", err)
	}

	writeCredentialsFile(t, f.control, "gated")
	writeCredentialsFile(t, f.tokenFile, credentialFreshToken+"\n")
	firstResult := make(chan error, 1)
	go func() { firstResult <- fac.Authenticate(ctx) }()
	credentialsWaitFile(t, f.markerFile)

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { credentialsReleaseGate(t, gate) })
	}
	defer release()

	writeCredentialsFile(t, f.control, "ok")
	if err := fac.Authenticate(ctx); err != nil {
		t.Fatalf("Authenticate() new token error = %v, want nil", err)
	}
	if got := creds.Current(); got != credentialFreshToken {
		t.Fatalf("Current() = %q, want %q", got, credentialFreshToken)
	}
	view := fac.View("main")
	if _, err := view.BranchHead(ctx, "main"); err == nil {
		t.Fatal("BranchHead() error = nil, want rate-limited error")
	}
	wantUntil := h.clock.Now().Add(time.Minute)
	if until, paused := fac.Pause(); !paused || !until.Equal(wantUntil) {
		t.Fatalf("Pause() = (%v, %v), want (%v, true)", until, paused, wantUntil)
	}
	resets := credentialResetCounter(fac)

	release()
	if err := credentialsWaitResult(t, firstResult, "gated Authenticate"); err != nil {
		t.Fatalf("gated Authenticate() error = %v, want nil", err)
	}
	if got := resets.Load(); got != 0 {
		t.Fatalf("credential reset hooks after same-token Authenticate = %d, want 0", got)
	}
	if until, paused := fac.Pause(); !paused || !until.Equal(wantUntil) {
		t.Fatalf("Pause() after gated Authenticate = (%v, %v), want (%v, true)", until, paused, wantUntil)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("HTTP requests = %d, want 1", got)
	}
}
