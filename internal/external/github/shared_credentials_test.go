package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type sharedTokenSource interface {
	Token(ctx context.Context) (string, error)
}

var _ sharedTokenSource = (*Client)(nil)

type countingGHFixture struct {
	dir    string
	script string
	gate   string
	marker string
	calls  string
	mode   string
	token  string
}

func newCountingGHFixture(t *testing.T, mode, token string) *countingGHFixture {
	t.Helper()
	dir := t.TempDir()
	f := &countingGHFixture{
		dir:    dir,
		script: filepath.Join(dir, "gh"),
		gate:   filepath.Join(dir, "gate"),
		marker: filepath.Join(dir, "marker"),
		calls:  filepath.Join(dir, "calls"),
		mode:   filepath.Join(dir, "mode"),
		token:  filepath.Join(dir, "token"),
	}
	if err := syscall.Mkfifo(f.gate, 0o600); err != nil {
		t.Fatalf("mkfifo gate: %v", err)
	}
	script := `#!/bin/sh
dir=$(CDPATH= cd "$(dirname "$0")" && pwd)
printf '%s\n' "$$" >> "$dir/calls"
: > "$dir/marker"
if (set -C; : > "$dir/leader") 2>/dev/null; then
	read line < "$dir/gate"
else
	printf 'not logged in\n' >&2
	exit 1
fi
mode=$(cat "$dir/mode")
case "$mode" in
ok)
	cat "$dir/token"
	;;
fail)
	printf 'leaked-token\n'
	printf 'not logged in\n' >&2
	exit 1
	;;
esac
`
	if err := os.WriteFile(f.script, []byte(script), 0o755); err != nil {
		t.Fatalf("write counting gh: %v", err)
	}
	writeCredentialsFile(t, f.mode, mode)
	writeCredentialsFile(t, f.token, token)
	return f
}

func (f *countingGHFixture) callCount(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(f.calls)
	if err != nil {
		t.Fatalf("read calls: %v", err)
	}
	return len(strings.Fields(string(data)))
}

type credentialsTokenResult struct {
	tok string
	err error
}

func credentialsWaitToken(t *testing.T, ch <-chan credentialsTokenResult, what string) credentialsTokenResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return", what)
		return credentialsTokenResult{}
	}
}

func credentialsWaitWaiters(t *testing.T, c *Client, want int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		c.creds.loadMu.Lock()
		got := 0
		if c.creds.loading != nil {
			got = c.creds.loading.waiters
		}
		c.creds.loadMu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d token waiters, got %d", want, got)
		}
		runtime.Gosched()
	}
}

// TestClientTokenLazyLoadsAndCaches checks that New runs no gh, Token runs gh once with the expected arguments and environment, and later Token calls reuse the cached credential.
func TestClientTokenLazyLoadsAndCaches(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "record", "")
	clk := testclock.New(clientTestStart())
	ctx, logs := credentialsContext()
	c, err := New(Options{GH: f.script, Clock: clk})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.creds.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"GH_TOKEN=env-github-token",
		"GITHUB_TOKEN=env-github-token-two",
		"MERGE_TRAIN_GITHUB_TOKEN=env-merge-train-token",
	}

	if _, statErr := os.Stat(f.argsFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("New ran gh: stat args = %v", statErr)
	}
	tok, err := c.Token(ctx)
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if tok != credentialsRecordedToken {
		t.Fatalf("Token = %q, want %q", tok, credentialsRecordedToken)
	}

	argsData, err := os.ReadFile(f.argsFile)
	if err != nil {
		t.Fatalf("read args file: %v", err)
	}
	gotArgs := strings.Split(strings.TrimSuffix(string(argsData), "\n"), "\n")
	wantArgs := []string{"auth", "token", "--hostname", "github.com"}
	if !slices.Equal(gotArgs, wantArgs) {
		t.Errorf("gh args = %q, want %q", gotArgs, wantArgs)
	}
	for name, file := range map[string]string{
		"GH_TOKEN":     f.ghTokenFile,
		"GITHUB_TOKEN": f.githubTokenFile,
	} {
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			t.Fatalf("read %s value: %v", name, readErr)
		}
		if got := strings.TrimSpace(string(data)); got != "<unset>" {
			t.Errorf("gh saw %s = %q, want it removed", name, got)
		}
	}

	writeCredentialsFile(t, f.control, "fail")
	tok, err = c.Token(ctx)
	if err != nil {
		t.Fatalf("cached Token: %v", err)
	}
	if tok != credentialsRecordedToken {
		t.Fatalf("cached Token = %q, want %q", tok, credentialsRecordedToken)
	}
	if got := c.creds.token(); got != credentialsRecordedToken {
		t.Fatalf("cached credential = %q, want %q", got, credentialsRecordedToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsRecordedToken, "env-github-token", "env-github-token-two", "env-merge-train-token")
}

// TestClientTokenFailures checks that gh failures, missing output, and invalid output wrap ErrAuth without leaking output secrets or caching a credential.
func TestClientTokenFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		mode       string
		detail     string
		wantMasked bool
	}{
		{name: "missing executable"},
		{name: "nonzero exit", mode: "fail", detail: "not logged in"},
		{name: "no output", mode: "empty"},
		{name: "only newline", mode: "blank"},
		{name: "invalid output", mode: "multiline", detail: "is not a credential"},
		{name: "secret in stderr", mode: "trace-fail", wantMasked: true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var gh string
			var secrets []string
			if tc.mode == "" {
				gh = filepath.Join(t.TempDir(), "missing-gh")
			} else {
				f := newCredentialsFixture(t, tc.mode, "")
				gh = f.script
				secrets = []string{credentialsFirstToken, credentialsLeakedToken, "wrapper: notice", "made-up-token"}
			}
			ctx, logs := credentialsContext()
			c, err := New(Options{GH: gh, Clock: testclock.New(clientTestStart())})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			tok, err := c.Token(ctx)
			if err == nil {
				t.Fatal("Token succeeded, want ErrAuth")
			}
			if tok != "" {
				t.Errorf("Token = %q with error, want empty", tok)
			}
			if !errors.Is(err, ErrAuth) {
				t.Fatalf("error %v does not wrap ErrAuth", err)
			}
			if !strings.HasPrefix(err.Error(), "GitHub login problem") {
				t.Errorf("error %q does not start with the GitHub login problem", err)
			}
			if tc.detail != "" && !strings.Contains(err.Error(), tc.detail) {
				t.Errorf("error %q does not contain %q", err, tc.detail)
			}
			if tc.wantMasked && !strings.Contains(err.Error(), "[masked]") {
				t.Errorf("error %q does not contain the redaction placeholder", err)
			}
			credentialsAssertNoSecrets(t, err.Error(), secrets...)
			credentialsAssertNoSecrets(t, logs.String(), secrets...)
			if got := c.creds.token(); got != "" {
				t.Errorf("credential after failure = %q, want empty", got)
			}
		})
	}
}

// TestClientTokenFailureIgnoresMergeTrainToken checks that a failed lazy load does not fall back to MERGE_TRAIN_GITHUB_TOKEN, redacts secrets echoed on stderr, and caches nothing.
func TestClientTokenFailureIgnoresMergeTrainToken(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "fail", credentialsLeakedToken+"\n")
	ctx, logs := credentialsContext()
	c, err := New(Options{GH: f.script, Clock: testclock.New(clientTestStart())})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.creds.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"MERGE_TRAIN_GITHUB_TOKEN=env-merge-train-token",
		"GH_TOKEN=env-github-token",
		"GITHUB_TOKEN=env-github-token-two",
	}

	tok, err := c.Token(ctx)
	if err == nil {
		t.Fatal("Token succeeded, want ErrAuth")
	}
	if tok != "" {
		t.Errorf("Token = %q with error, want empty", tok)
	}
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("error %v does not wrap ErrAuth", err)
	}
	if !strings.HasPrefix(err.Error(), "GitHub login problem") {
		t.Errorf("error %q does not start with the GitHub login problem", err)
	}
	for _, want := range []string{"not logged in", "[masked]"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	secrets := []string{credentialsLeakedToken, "env-merge-train-token", "env-github-token", "env-github-token-two"}
	credentialsAssertNoSecrets(t, err.Error(), secrets...)
	credentialsAssertNoSecrets(t, logs.String(), secrets...)
	if got := c.creds.token(); got != "" {
		t.Errorf("credential after failure = %q, want empty", got)
	}
}

// TestClientTokenRetriesAfterFailure checks that a failed lazy load stores no credential so a later call runs gh again.
func TestClientTokenRetriesAfterFailure(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "fail", "")
	ctx, logs := credentialsContext()
	c, err := New(Options{GH: f.script, Clock: testclock.New(clientTestStart())})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, tokenErr := c.Token(ctx); !errors.Is(tokenErr, ErrAuth) {
		t.Fatalf("first Token error = %v, want ErrAuth", tokenErr)
	}
	writeCredentialsFile(t, f.tokenFile, credentialsFirstToken+"\n")
	writeCredentialsFile(t, f.control, "ok")
	tok, err := c.Token(ctx)
	if err != nil {
		t.Fatalf("second Token: %v", err)
	}
	if tok != credentialsFirstToken {
		t.Fatalf("second Token = %q, want %q", tok, credentialsFirstToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)
}

// TestClientTokenCancellation checks that canceling the caller context kills gh and its child before a credential is cached.
func TestClientTokenCancellation(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "hang", "")
	clk := testclock.New(clientTestStart())
	ctx, logs := credentialsContext()
	c, err := New(Options{GH: f.script, Clock: clk})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cause := errors.New("stop token load")
	cancelCtx, cancel := context.WithCancelCause(ctx)

	type tokenResult struct {
		tok string
		err error
	}
	result := make(chan tokenResult, 1)
	go func() {
		tok, tokenErr := c.Token(cancelCtx)
		result <- tokenResult{tok: tok, err: tokenErr}
	}()
	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	cancel(cause)

	var got tokenResult
	select {
	case got = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("Token after cancel did not return")
	}
	if got.tok != "" {
		t.Errorf("Token = %q with error, want empty", got.tok)
	}
	if !errors.Is(got.err, cause) {
		t.Fatalf("Token error = %v, want cause %v", got.err, cause)
	}
	if errors.Is(got.err, ErrAuth) {
		t.Errorf("Token error = %v, must not wrap ErrAuth", got.err)
	}
	credentialsWaitProcessGone(t, childPID)
	if got := c.creds.token(); got != "" {
		t.Errorf("credential after cancel = %q, want empty", got)
	}
	credentialsAssertNoSecrets(t, got.err.Error(), credentialsFirstToken, credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)

	pre := newCredentialsFixture(t, "hang", "")
	preCtx, preLogs := credentialsContext()
	preClient, err := New(Options{GH: pre.script, Clock: testclock.New(clientTestStart())})
	if err != nil {
		t.Fatalf("New pre-canceled client: %v", err)
	}
	preCause := errors.New("already stopped")
	canceledCtx, canceled := context.WithCancelCause(preCtx)
	canceled(preCause)
	tok, err := preClient.Token(canceledCtx)
	if tok != "" || !errors.Is(err, preCause) || errors.Is(err, ErrAuth) {
		t.Fatalf("pre-canceled Token = (%q, %v), want empty and cause %v", tok, err, preCause)
	}
	if _, statErr := os.Stat(pre.markerFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("pre-canceled Token ran gh: stat = %v", statErr)
	}
	credentialsAssertNoSecrets(t, preLogs.String(), credentialsLeakedToken)

	writeCredentialsFile(t, pre.control, "ok")
	writeCredentialsFile(t, pre.tokenFile, credentialsFirstToken+"\n")
	tok, err = preClient.Token(preCtx)
	if err != nil {
		t.Fatalf("Token after canceled load: %v", err)
	}
	if tok != credentialsFirstToken {
		t.Fatalf("Token after canceled load = %q, want %q", tok, credentialsFirstToken)
	}
}

// TestClientTokenSharedLoadCancellation checks that shared credential loads are decoupled from each caller's context: waiter cancellation leaves the load running, leader cancellation lets a live waiter finish with the shared result, and no caller receives another caller's cancellation cause.
func TestClientTokenSharedLoadCancellation(t *testing.T) {
	t.Parallel()

	t.Run("waiter cancel keeps load", func(t *testing.T) {
		t.Parallel()

		f := newCountingGHFixture(t, "ok", credentialsConcurrentToken+"\n")
		ctx, logs := credentialsContext()
		c, err := New(Options{GH: f.script, Clock: testclock.New(clientTestStart())})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		leaderResult := make(chan credentialsTokenResult, 1)
		go func() {
			tok, err := c.Token(ctx)
			leaderResult <- credentialsTokenResult{tok: tok, err: err}
		}()
		credentialsWaitFile(t, f.marker)

		waiterCtx, cancelWaiter := context.WithCancelCause(ctx)
		waiterCause := errors.New("waiter stopped")
		waiterResult := make(chan credentialsTokenResult, 1)
		go func() {
			tok, err := c.Token(waiterCtx)
			waiterResult <- credentialsTokenResult{tok: tok, err: err}
		}()
		credentialsWaitWaiters(t, c, 2)
		cancelWaiter(waiterCause)

		gotWaiter := credentialsWaitToken(t, waiterResult, "waiter Token")
		if gotWaiter.tok != "" {
			t.Errorf("waiter Token = %q with error, want empty", gotWaiter.tok)
		}
		if !errors.Is(gotWaiter.err, waiterCause) {
			t.Fatalf("waiter Token error = %v, want cause %v", gotWaiter.err, waiterCause)
		}
		if errors.Is(gotWaiter.err, ErrAuth) {
			t.Errorf("waiter Token error = %v, must not wrap ErrAuth", gotWaiter.err)
		}
		select {
		case res := <-leaderResult:
			t.Fatalf("leader Token returned before the gate was released: tok=%q err=%v", res.tok, res.err)
		default:
		}

		credentialsReleaseGate(t, f.gate)
		gotLeader := credentialsWaitToken(t, leaderResult, "leader Token")
		if gotLeader.err != nil {
			t.Fatalf("leader Token: %v", gotLeader.err)
		}
		if gotLeader.tok != credentialsConcurrentToken {
			t.Errorf("leader Token = %q, want %q", gotLeader.tok, credentialsConcurrentToken)
		}
		if got := f.callCount(t); got != 1 {
			t.Errorf("gh invocations = %d, want 1", got)
		}
		credentialsAssertNoSecrets(t, gotWaiter.err.Error(), credentialsConcurrentToken, credentialsLeakedToken)
		credentialsAssertNoSecrets(t, logs.String(), credentialsConcurrentToken, credentialsLeakedToken)
	})

	t.Run("leader cancel keeps load success", func(t *testing.T) {
		t.Parallel()

		f := newCountingGHFixture(t, "ok", credentialsConcurrentToken+"\n")
		ctx, logs := credentialsContext()
		c, err := New(Options{GH: f.script, Clock: testclock.New(clientTestStart())})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		leaderCtx, cancelLeader := context.WithCancelCause(ctx)
		leaderCause := errors.New("leader stopped")
		leaderResult := make(chan credentialsTokenResult, 1)
		go func() {
			tok, err := c.Token(leaderCtx)
			leaderResult <- credentialsTokenResult{tok: tok, err: err}
		}()
		credentialsWaitFile(t, f.marker)

		waiterResult := make(chan credentialsTokenResult, 1)
		go func() {
			tok, err := c.Token(ctx)
			waiterResult <- credentialsTokenResult{tok: tok, err: err}
		}()
		credentialsWaitWaiters(t, c, 2)
		cancelLeader(leaderCause)

		gotLeader := credentialsWaitToken(t, leaderResult, "leader Token")
		if gotLeader.tok != "" {
			t.Errorf("leader Token = %q with error, want empty", gotLeader.tok)
		}
		if !errors.Is(gotLeader.err, leaderCause) {
			t.Fatalf("leader Token error = %v, want cause %v", gotLeader.err, leaderCause)
		}
		if errors.Is(gotLeader.err, ErrAuth) {
			t.Errorf("leader Token error = %v, must not wrap ErrAuth", gotLeader.err)
		}

		credentialsReleaseGate(t, f.gate)
		gotWaiter := credentialsWaitToken(t, waiterResult, "waiter Token")
		if gotWaiter.err != nil {
			t.Fatalf("waiter Token: %v", gotWaiter.err)
		}
		if gotWaiter.tok != credentialsConcurrentToken {
			t.Errorf("waiter Token = %q, want %q", gotWaiter.tok, credentialsConcurrentToken)
		}
		if got := f.callCount(t); got != 1 {
			t.Errorf("gh invocations = %d, want 1", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), credentialsConcurrentToken, credentialsLeakedToken)
	})

	t.Run("leader cancel keeps load failure", func(t *testing.T) {
		t.Parallel()

		f := newCountingGHFixture(t, "fail", "")
		ctx, logs := credentialsContext()
		c, err := New(Options{GH: f.script, Clock: testclock.New(clientTestStart())})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		leaderCtx, cancelLeader := context.WithCancelCause(ctx)
		leaderCause := errors.New("leader stopped")
		leaderResult := make(chan credentialsTokenResult, 1)
		go func() {
			tok, err := c.Token(leaderCtx)
			leaderResult <- credentialsTokenResult{tok: tok, err: err}
		}()
		credentialsWaitFile(t, f.marker)

		waiterResult := make(chan credentialsTokenResult, 1)
		go func() {
			tok, err := c.Token(ctx)
			waiterResult <- credentialsTokenResult{tok: tok, err: err}
		}()
		credentialsWaitWaiters(t, c, 2)
		cancelLeader(leaderCause)

		gotLeader := credentialsWaitToken(t, leaderResult, "leader Token")
		if gotLeader.tok != "" {
			t.Errorf("leader Token = %q with error, want empty", gotLeader.tok)
		}
		if !errors.Is(gotLeader.err, leaderCause) {
			t.Fatalf("leader Token error = %v, want cause %v", gotLeader.err, leaderCause)
		}
		if errors.Is(gotLeader.err, ErrAuth) {
			t.Errorf("leader Token error = %v, must not wrap ErrAuth", gotLeader.err)
		}

		credentialsReleaseGate(t, f.gate)
		gotWaiter := credentialsWaitToken(t, waiterResult, "waiter Token")
		if gotWaiter.tok != "" {
			t.Errorf("waiter Token = %q with error, want empty", gotWaiter.tok)
		}
		if !errors.Is(gotWaiter.err, ErrAuth) {
			t.Fatalf("waiter Token error = %v, want ErrAuth", gotWaiter.err)
		}
		if errors.Is(gotWaiter.err, leaderCause) || strings.Contains(gotWaiter.err.Error(), "caller ended") {
			t.Errorf("waiter Token error = %v, must not carry the leader's cancellation", gotWaiter.err)
		}
		if got := f.callCount(t); got != 1 {
			t.Errorf("gh invocations = %d, want 1", got)
		}
		credentialsAssertNoSecrets(t, gotWaiter.err.Error(), credentialsLeakedToken)
		credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	})
}

// TestClientTokenTimeout checks that a hung gh is killed with its child when the internal timeout fires and returns ErrAuth.
func TestClientTokenTimeout(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "timeout", "")
	clk := testclock.New(clientTestStart())
	ctx, logs := credentialsContext()
	c, err := New(Options{GH: f.script, Clock: clk})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	result := make(chan error, 1)
	go func() {
		_, tokenErr := c.Token(ctx)
		result <- tokenErr
	}()
	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	clk.Advance(20 * time.Second)

	err = credentialsWaitResult(t, result, "Token after timeout")
	if err == nil {
		t.Fatal("Token succeeded, want ErrAuth")
	}
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("error %v does not wrap ErrAuth", err)
	}
	for _, want := range []string{"timed out", "timeout stderr", "[masked]"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	credentialsWaitProcessGone(t, childPID)
	credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	if got := c.creds.token(); got != "" {
		t.Errorf("credential after timeout = %q, want empty", got)
	}
}

// TestClientTokenConcurrentFirstLoad checks that concurrent first Token calls run gh once and share the credential or error.
func TestClientTokenConcurrentFirstLoad(t *testing.T) {
	t.Parallel()

	const workers = 8

	t.Run("success", func(t *testing.T) {
		t.Parallel()

		f := newCountingGHFixture(t, "ok", credentialsConcurrentToken+"\n")
		ctx, logs := credentialsContext()
		c, err := New(Options{GH: f.script, Clock: testclock.New(clientTestStart())})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		start := make(chan struct{})
		results := make(chan credentialsTokenResult, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				tok, err := c.Token(ctx)
				results <- credentialsTokenResult{tok: tok, err: err}
			}()
		}
		close(start)
		credentialsWaitFile(t, f.marker)
		credentialsWaitWaiters(t, c, workers)
		credentialsReleaseGate(t, f.gate)

		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Token calls did not return")
		}
		close(results)
		for res := range results {
			if res.err != nil {
				t.Errorf("Token: %v", res.err)
			}
			if res.tok != credentialsConcurrentToken {
				t.Errorf("Token = %q, want %q", res.tok, credentialsConcurrentToken)
			}
		}
		if got := f.callCount(t); got != 1 {
			t.Errorf("gh invocations = %d, want 1", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), credentialsConcurrentToken, credentialsLeakedToken)
	})

	t.Run("failure shared", func(t *testing.T) {
		t.Parallel()

		f := newCountingGHFixture(t, "fail", "")
		ctx, logs := credentialsContext()
		c, err := New(Options{GH: f.script, Clock: testclock.New(clientTestStart())})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		start := make(chan struct{})
		errs := make(chan error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				tok, err := c.Token(ctx)
				if tok != "" {
					t.Errorf("Token = %q with error, want empty", tok)
				}
				errs <- err
			}()
		}
		close(start)
		credentialsWaitFile(t, f.marker)
		credentialsWaitWaiters(t, c, workers)
		credentialsReleaseGate(t, f.gate)

		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Token calls did not return")
		}
		close(errs)
		for err := range errs {
			if !errors.Is(err, ErrAuth) {
				t.Errorf("Token error = %v, want ErrAuth", err)
			}
			credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
		}
		if got := f.callCount(t); got != 1 {
			t.Errorf("gh invocations = %d, want 1", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	})
}

// TestClientTokenNewCredentialClearsState checks that a credential obtained by Token clears a rate-limit pause, low quota, and 401 rejection recorded for a previous credential.
func TestClientTokenNewCredentialClearsState(t *testing.T) {
	t.Parallel()

	t.Run("pause and quota", func(t *testing.T) {
		t.Parallel()

		start := clientTestStart()
		clk := testclock.New(start)
		reset := start.Add(time.Hour)
		var newMode atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if newMode.Load() {
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "4999")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
				_, _ = io.WriteString(w, `{"ok":true}`)
				return
			}
			w.Header().Set("X-RateLimit-Limit", "100")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
		}))
		defer srv.Close()

		f := newCredentialsFixture(t, "ok", "paused-token\n")
		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "paused-token")
		_, err := c.Get(ctx, "/repos/acme/repo", nil)
		var rl *RateLimited
		if !errors.As(err, &rl) {
			t.Fatalf("Get error = %v, want *RateLimited", err)
		}
		if until, paused := c.Pause(); !paused || !until.Equal(reset) {
			t.Fatalf("Pause = (%v, %v), want (%v, true)", until, paused, reset)
		}
		if until, low := c.Low(); !low || !until.Equal(reset) {
			t.Fatalf("Low = (%v, %v), want (%v, true)", until, low, reset)
		}

		c.creds.mu.Lock()
		c.creds.tok = ""
		c.creds.mu.Unlock()
		writeCredentialsFile(t, f.tokenFile, "fresh-token\n")
		newMode.Store(true)
		tok, err := c.Token(ctx)
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tok != "fresh-token" {
			t.Fatalf("Token = %q, want fresh-token", tok)
		}
		if until, paused := c.Pause(); paused || !until.IsZero() {
			t.Errorf("Pause after new credential = (%v, %v), want not paused", until, paused)
		}
		if until, low := c.Low(); low || !until.IsZero() {
			t.Errorf("Low after new credential = (%v, %v), want false", until, low)
		}
		page, err := c.Get(ctx, "/repos/acme/repo", nil)
		if err != nil {
			t.Fatalf("Get after new credential: %v", err)
		}
		if string(page.Body) != `{"ok":true}` {
			t.Errorf("body after new credential = %q", page.Body)
		}
		credentialsAssertNoSecrets(t, logs.String(), "paused-token", "fresh-token")
	})

	t.Run("rejected credential", func(t *testing.T) {
		t.Parallel()

		clk := testclock.New(clientTestStart())
		var (
			mu      sync.Mutex
			seen    []string
			newMode atomic.Bool
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if !newMode.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"message":"Bad credentials"}`)
				return
			}
			_, _ = io.WriteString(w, `{"ok":true}`)
		}))
		defer srv.Close()

		f := newCredentialsFixture(t, "ok", "rejected-token\n")
		ctx, logs := credentialsContext()
		c := clientTestNew(t, Options{API: srv.URL, GH: f.script, Clock: clk}, "rejected-token")
		if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
			t.Fatalf("first Get error = %v, want ErrAuth", err)
		}
		if _, err := c.Get(ctx, "/repos/acme/repo", nil); !errors.Is(err, ErrAuth) {
			t.Fatalf("blocked Get error = %v, want ErrAuth", err)
		}
		mu.Lock()
		if len(seen) != 1 {
			t.Errorf("requests while blocked = %d (%v), want 1", len(seen), seen)
		}
		mu.Unlock()

		c.creds.mu.Lock()
		c.creds.tok = ""
		c.creds.mu.Unlock()
		writeCredentialsFile(t, f.tokenFile, "fresh-token\n")
		newMode.Store(true)
		tok, err := c.Token(ctx)
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tok != "fresh-token" {
			t.Fatalf("Token = %q, want fresh-token", tok)
		}
		c.authMu.Lock()
		rejected, rejectAt, activeProbe := c.rejected, c.rejectAt, c.activeProbe
		c.authMu.Unlock()
		if rejected != "" || !rejectAt.IsZero() || activeProbe != 0 {
			t.Errorf("auth state after new credential = (rejected %q, rejectAt %v, activeProbe %d), want cleared", rejected, rejectAt, activeProbe)
		}
		if probe, blocked := c.rejectedBlocked("rejected-token"); blocked || probe != 0 {
			t.Errorf("rejectedBlocked(old token) = (%d, %v), want (0, false)", probe, blocked)
		}
		page, err := c.Get(ctx, "/repos/acme/repo", nil)
		if err != nil {
			t.Fatalf("Get after new credential: %v", err)
		}
		if string(page.Body) != `{"ok":true}` {
			t.Errorf("body after new credential = %q", page.Body)
		}
		mu.Lock()
		got := append([]string(nil), seen...)
		mu.Unlock()
		if !slices.Equal(got, []string{"Bearer rejected-token", "Bearer fresh-token"}) {
			t.Errorf("Authorization values = %v, want rejected then fresh token", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), "rejected-token", "fresh-token")
	})
}

// TestRedact checks that Redact masks every occurrence of each non-empty secret, longest first, without modifying the caller's slice.
func TestRedact(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		text    string
		secrets []string
		want    string
	}{
		{name: "empty text", text: "", secrets: []string{"secret"}, want: ""},
		{name: "no secrets", text: "hello", want: "hello"},
		{name: "empty secrets", text: "hello world", secrets: []string{"", "", ""}, want: "hello world"},
		{name: "repeated occurrences", text: "a secret b secret", secrets: []string{"secret"}, want: "a [masked] b [masked]"},
		{name: "longest first", text: "token token-prefix", secrets: []string{"token", "token-prefix"}, want: "[masked] [masked]"},
		{name: "longest first reversed input", text: "token-prefix token", secrets: []string{"token-prefix", "token"}, want: "[masked] [masked]"},
		{name: "ignores empty among secrets", text: "token", secrets: []string{"", "token", ""}, want: "[masked]"},
		{name: "overlapping repeated", text: "abcabc abc", secrets: []string{"abc", "bc", ""}, want: "[masked][masked] [masked]"},
		{name: "shorter secret inside placeholder", text: "long--a", secrets: []string{"a", "long"}, want: "[masked]--[masked]"},
		{name: "shorter secret inside placeholder reversed", text: "long--a", secrets: []string{"long", "a"}, want: "[masked]--[masked]"},
		{name: "longer secret overlapping shorter prefix", text: "abcde", secrets: []string{"ab", "bcde"}, want: "a[masked]"},
		{name: "longer secret overlapping shorter prefix reversed", text: "abcde", secrets: []string{"bcde", "ab"}, want: "a[masked]"},
		{name: "non-overlapping shorter kept", text: "abxbcde", secrets: []string{"ab", "bcde"}, want: "[masked]x[masked]"},
		{name: "multiline stdout prefix secret", text: "error: ghp_abcdef123456", secrets: []string{"error: ghp_", "ghp_abcdef123456"}, want: "error: [masked]"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := Redact(tc.text, tc.secrets...); got != tc.want {
				t.Errorf("Redact(%q, %q) = %q, want %q", tc.text, tc.secrets, got, tc.want)
			}
		})
	}

	secrets := []string{"short", "very-long-secret"}
	if got := Redact("very-long-secret short", secrets...); got != "[masked] [masked]" {
		t.Errorf("Redact = %q, want two placeholders", got)
	}
	if !slices.Equal(secrets, []string{"short", "very-long-secret"}) {
		t.Errorf("Redact reordered caller slice: %q", secrets)
	}
}
