package rest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const (
	credentialsFirstToken      = "first-token"
	credentialsSecondToken     = "second-token"
	credentialsLeakedToken     = "leaked-token"
	credentialsRecordedToken   = "recorded-token"
	credentialsDetachedToken   = "detached-token"
	credentialsConcurrentToken = "concurrent-token"
)

const credentialsGHFixture = `#!/bin/sh
dir=$(CDPATH= cd "$(dirname "$0")" && pwd)
mode=$(cat "$dir/mode")

spawn_detached() {
	setsid /bin/sh -c '
		dir=$1
		printf "%s\n" "$$" > "$dir/child-pid"
		: > "$dir/detached"
		exec sleep 300
	' sh "$dir" &
	while [ ! -e "$dir/detached" ]; do :; done
}

case "$mode" in
ok)
	cat "$dir/token"
	;;
fail)
	printf 'leaked-token\n'
	printf 'not logged in\n' >&2
	cat "$dir/token" >&2
	exit 1
	;;
empty)
	;;
blank)
	printf '\n'
	;;
multiline)
	printf 'wrapper: notice\n'
	printf 'made-up-token\n'
	;;
record)
	printf '%s\n' "$@" > "$dir/args"
	printf '%s\n' "$GH_PROMPT_DISABLED" > "$dir/prompt-disabled"
	printf '%s\n' "$GH_NO_UPDATE_NOTIFIER" > "$dir/update-notifier"
	printf '%s\n' "$PATH" > "$dir/path"
	printf '%s\n' "${GH_TOKEN-<unset>}" > "$dir/gh-token"
	printf '%s\n' "${GITHUB_TOKEN-<unset>}" > "$dir/github-token"
	printf 'recorded-token\n'
	;;
timeout)
	printf 'leaked-token\n'
	sleep 300 &
	printf '%s\n' "$!" > "$dir/child-pid"
	printf 'timeout stderr leaked-token\n' >&2
	: > "$dir/marker"
	wait
	;;
hang)
	printf 'leaked-token\n'
	sleep 300 &
	printf '%s\n' "$!" > "$dir/child-pid"
	printf 'cancel stderr\n' >&2
	: > "$dir/marker"
	wait
	;;
detached-timeout)
	printf 'leaked-token\n'
	spawn_detached
	printf 'detached stderr\n' >&2
	: > "$dir/marker"
	wait
	;;
detached-exit)
	spawn_detached
	: > "$dir/marker"
	printf 'detached-token\n'
	exit 0
	;;
flood)
	head -c 200000 /dev/zero | tr '\0' x >&2
	exit 1
	;;
trace-fail)
	printf 'wrapper: notice\n'
	printf 'leaked-token\n'
	printf 'leaked-token\n' >&2
	printf 'wrapper: notice\n' >&2
	exit 1
	;;
boundary)
	printf 'leaked-token\n'
	head -c 490 /dev/zero | tr '\0' x >&2
	printf 'leaked-token tail more\n' >&2
	exit 1
	;;
gated)
	: > "$dir/marker"
	read line < "$dir/gate"
	cat "$dir/token"
	;;
esac
`

const credentialsCountingGH = `#!/bin/sh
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

func credentialsStart() time.Time {
	return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
}

type credentialsBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *credentialsBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *credentialsBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func credentialsContext() (context.Context, *credentialsBuffer) {
	buf := &credentialsBuffer{}
	logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return log.WithLogger(context.Background(), logger), buf
}

func writeCredentialsFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

type credentialsFixture struct {
	dir             string
	script          string
	control         string
	tokenFile       string
	argsFile        string
	promptFile      string
	notifierFile    string
	pathFile        string
	ghTokenFile     string
	githubTokenFile string
	markerFile      string
	childFile       string
}

func newCredentialsFixture(t *testing.T, mode, token string) *credentialsFixture {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "gh")
	if err := os.WriteFile(script, []byte(credentialsGHFixture), 0o755); err != nil {
		t.Fatalf("write gh script: %v", err)
	}
	f := &credentialsFixture{
		dir:             dir,
		script:          script,
		control:         filepath.Join(dir, "mode"),
		tokenFile:       filepath.Join(dir, "token"),
		argsFile:        filepath.Join(dir, "args"),
		promptFile:      filepath.Join(dir, "prompt-disabled"),
		notifierFile:    filepath.Join(dir, "update-notifier"),
		pathFile:        filepath.Join(dir, "path"),
		ghTokenFile:     filepath.Join(dir, "gh-token"),
		githubTokenFile: filepath.Join(dir, "github-token"),
		markerFile:      filepath.Join(dir, "marker"),
		childFile:       filepath.Join(dir, "child-pid"),
	}
	writeCredentialsFile(t, f.control, mode)
	writeCredentialsFile(t, f.tokenFile, token)
	return f
}

func credentialsAssertNoSecrets(t *testing.T, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("text contains credential %q: %s", secret, text)
		}
	}
}

func credentialsAssertAuthError(t *testing.T, err error, details ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want auth error")
	}
	kind, ok := KindOf(err)
	if !ok || kind != Auth {
		t.Fatalf("KindOf(%v) = (%q, %v), want auth", err, kind, ok)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %T does not contain *Error", err)
	}
	if apiErr.Status != 0 || apiErr.MayHaveSucceeded {
		t.Errorf("error = %+v, want status 0 and MayHaveSucceeded false", apiErr)
	}
	if !strings.Contains(err.Error(), "GitHub login problem") {
		t.Errorf("error %q does not contain the GitHub login problem", err)
	}
	for _, detail := range details {
		if !strings.Contains(err.Error(), detail) {
			t.Errorf("error %q does not contain %q", err, detail)
		}
	}
}

func credentialsAssertNoAuth(t *testing.T, err error) {
	t.Helper()
	if kind, ok := KindOf(err); ok && kind == Auth {
		t.Errorf("error %v must not be classified as Auth", err)
	}
}

func credentialsWaitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		_, err := os.Stat(path)
		if err == nil {
			return
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stat %s: %v", path, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		runtime.Gosched()
	}
}

func credentialsReadPID(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("pid file %s = %q, want a positive number", path, data)
	}
	return pid
}

func credentialsKillProcess(t *testing.T, pid int) {
	t.Helper()
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
}

func credentialsProcessGone(pid int) bool {
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true
	}
	if err != nil {
		return false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	end := bytes.LastIndexByte(data, ')')
	return end >= 0 && end+2 < len(data) && data[end+2] == 'Z'
}

func credentialsWaitProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !credentialsProcessGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d still running after timeout", pid)
		}
		runtime.Gosched()
	}
}

func credentialsWaitResult(t *testing.T, ch <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return", what)
		return nil
	}
}

func credentialsReleaseGate(t *testing.T, path string) {
	t.Helper()
	opened := make(chan *os.File, 1)
	failed := make(chan error, 1)
	go func() {
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			failed <- err
			return
		}
		opened <- file
	}()
	select {
	case err := <-failed:
		t.Fatalf("open gate %s: %v", path, err)
	case file := <-opened:
		if err := file.Close(); err != nil {
			t.Fatalf("close gate %s: %v", path, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("gated gh did not open %s", path)
	}
}

// TestCredentialsRefreshTrimsOutput checks that Refresh stores the token without its trailing newline.
func TestCredentialsRefreshTrimsOutput(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "ok", credentialsFirstToken+"\n")
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, testclock.New(credentialsStart()))

	if got := c.Current(); got != "" {
		t.Fatalf("Current before Refresh = %q, want empty", got)
	}
	changed, err := c.Refresh(ctx)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !changed {
		t.Error("Refresh changed = false, want true")
	}
	if got := c.Current(); got != credentialsFirstToken {
		t.Fatalf("Current = %q, want %q", got, credentialsFirstToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)
}

// TestCredentialsRefreshFailures checks that a missing gh, nonzero exit and empty output each return an Auth error with a login message and replace no token.
func TestCredentialsRefreshFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mode   string
		detail string
	}{
		{name: "missing executable"},
		{name: "nonzero exit", mode: "fail", detail: "not logged in"},
		{name: "no output", mode: "empty"},
		{name: "only newline", mode: "blank"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var gh string
			if tc.mode == "" {
				gh = filepath.Join(t.TempDir(), "missing-gh")
			} else {
				f := newCredentialsFixture(t, tc.mode, "")
				gh = f.script
			}
			ctx, logs := credentialsContext()
			c := NewCredentials(gh, testclock.New(credentialsStart()))

			changed, err := c.Refresh(ctx)
			if changed {
				t.Error("Refresh changed = true on failure")
			}
			var details []string
			if tc.detail != "" {
				details = append(details, tc.detail)
			}
			credentialsAssertAuthError(t, err, details...)
			credentialsAssertNoSecrets(t, err.Error(), credentialsFirstToken, credentialsLeakedToken)
			credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)
			if got := c.Current(); got != "" {
				t.Errorf("Current after failure = %q, want empty", got)
			}
		})
	}
}

// TestCredentialsInvalidOutput checks that multiline gh output is rejected as not being a credential without echoing it or replacing a good token.
func TestCredentialsInvalidOutput(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "ok", credentialsFirstToken+"\n")
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, testclock.New(credentialsStart()))
	if _, err := c.Refresh(ctx); err != nil {
		t.Fatalf("first Refresh: %v", err)
	}

	writeCredentialsFile(t, f.control, "multiline")
	_, err := c.Refresh(ctx)
	credentialsAssertAuthError(t, err, "is not a credential")
	credentialsAssertNoSecrets(t, err.Error(), credentialsFirstToken, "wrapper: notice", "made-up-token")
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, "wrapper: notice", "made-up-token")
	if got := c.Current(); got != credentialsFirstToken {
		t.Errorf("Current after invalid output = %q, want %q", got, credentialsFirstToken)
	}
}

// TestCredentialsMultilineFailureScrubsEveryLine checks that each non-empty stdout line is hidden when it appears alone in stderr or failure text.
func TestCredentialsMultilineFailureScrubsEveryLine(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "trace-fail", "")
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, testclock.New(credentialsStart()))

	_, err := c.Refresh(ctx)
	credentialsAssertAuthError(t, err)
	if !strings.Contains(err.Error(), "[masked]") {
		t.Errorf("error %q does not contain the redaction placeholder", err)
	}
	credentialsAssertNoSecrets(t, err.Error(), "wrapper: notice", credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), "wrapper: notice", credentialsLeakedToken)
}

// TestCredentialsTimeout checks that a hung gh is killed with its child process when the manual clock reaches the timeout.
func TestCredentialsTimeout(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "timeout", "")
	clk := testclock.New(credentialsStart())
	c := NewCredentials(f.script, clk)
	ctx, logs := credentialsContext()

	errCh := make(chan error, 1)
	go func() {
		_, err := c.Refresh(ctx)
		errCh <- err
	}()

	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	clk.Advance(20 * time.Second)

	err := credentialsWaitResult(t, errCh, "Refresh after timeout")
	credentialsAssertAuthError(t, err, "timed out", "timeout stderr")
	credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	credentialsWaitProcessGone(t, childPID)
	if got := c.Current(); got != "" {
		t.Errorf("Current after timeout = %q, want empty", got)
	}
}

// TestCredentialsDetachedProcessTimeout checks that a descendant outside the process group holding stdout cannot keep Refresh past the timeout.
func TestCredentialsDetachedProcessTimeout(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "detached-timeout", "")
	clk := testclock.New(credentialsStart())
	c := NewCredentials(f.script, clk)
	ctx, logs := credentialsContext()

	errCh := make(chan error, 1)
	go func() {
		_, err := c.Refresh(ctx)
		errCh <- err
	}()

	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	credentialsKillProcess(t, childPID)
	select {
	case err := <-errCh:
		t.Fatalf("Refresh returned before the clock advanced: %v", err)
	default:
	}

	clk.Advance(20 * time.Second)
	err := credentialsWaitResult(t, errCh, "Refresh after detached timeout")
	credentialsAssertAuthError(t, err, "timed out")
	if credentialsProcessGone(childPID) {
		t.Errorf("detached child %d exited with the gh process group", childPID)
	}
	credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
}

// TestCredentialsDetachedProcessCancel checks that canceling the caller context returns promptly when a descendant outside the process group holds stdout.
func TestCredentialsDetachedProcessCancel(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "detached-timeout", "")
	clk := testclock.New(credentialsStart())
	c := NewCredentials(f.script, clk)
	ctx, logs := credentialsContext()
	cause := errors.New("stop refresh")
	cancelCtx, cancel := context.WithCancelCause(ctx)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.Refresh(cancelCtx)
		errCh <- err
	}()

	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	credentialsKillProcess(t, childPID)
	cancel(cause)

	err := credentialsWaitResult(t, errCh, "Refresh after detached cancel")
	if !errors.Is(err, cause) {
		t.Fatalf("Refresh error = %v, want cause %v", err, cause)
	}
	credentialsAssertNoAuth(t, err)
	if credentialsProcessGone(childPID) {
		t.Errorf("detached child %d exited with the gh process group", childPID)
	}
	credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
}

// TestCredentialsDetachedProcessExitKeepsOutput checks that a successful gh whose descendant holds the pipe still yields the credential without advancing the clock.
func TestCredentialsDetachedProcessExitKeepsOutput(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "detached-exit", "")
	clk := testclock.New(credentialsStart())
	c := NewCredentials(f.script, clk)
	ctx, logs := credentialsContext()

	errCh := make(chan error, 1)
	go func() {
		_, err := c.Refresh(ctx)
		errCh <- err
	}()
	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	credentialsKillProcess(t, childPID)

	err := credentialsWaitResult(t, errCh, "Refresh after detached exit")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := c.Current(); got != credentialsDetachedToken {
		t.Fatalf("Current = %q, want %q", got, credentialsDetachedToken)
	}
	if credentialsProcessGone(childPID) {
		t.Errorf("detached child %d exited before the pipe closed", childPID)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsDetachedToken, credentialsLeakedToken)
}

// TestCredentialsCancellation checks that canceling the caller context kills gh and its child, keeps the previous token, and that a pre-canceled call starts no gh.
func TestCredentialsCancellation(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "ok", credentialsFirstToken+"\n")
	ctx, logs := credentialsContext()
	clk := testclock.New(credentialsStart())
	c := NewCredentials(f.script, clk)
	if _, err := c.Refresh(ctx); err != nil {
		t.Fatalf("first Refresh: %v", err)
	}

	writeCredentialsFile(t, f.control, "hang")
	cause := errors.New("timeout from caller")
	cancelCtx, cancel := context.WithCancelCause(ctx)
	errCh := make(chan error, 1)
	go func() {
		_, err := c.Refresh(cancelCtx)
		errCh <- err
	}()
	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	cancel(cause)

	err := credentialsWaitResult(t, errCh, "Refresh after cancel")
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v, want to wrap cause %v", err, cause)
	}
	credentialsAssertNoAuth(t, err)
	credentialsWaitProcessGone(t, childPID)
	if got := c.Current(); got != credentialsFirstToken {
		t.Errorf("Current after cancel = %q, want %q", got, credentialsFirstToken)
	}
	credentialsAssertNoSecrets(t, err.Error(), credentialsFirstToken, credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)

	pre := newCredentialsFixture(t, "hang", "")
	canceledCtx, canceled := context.WithCancelCause(context.Background())
	preCause := errors.New("already stopped")
	canceled(preCause)
	preCancelled := NewCredentials(pre.script, clk)
	_, err = preCancelled.Refresh(canceledCtx)
	if !errors.Is(err, preCause) {
		t.Errorf("pre-canceled error = %v, want cause %v", err, preCause)
	}
	if _, statErr := os.Stat(pre.markerFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("pre-canceled Refresh started gh: stat = %v", statErr)
	}
	if got := preCancelled.Current(); got != "" {
		t.Errorf("pre-canceled Current = %q, want empty", got)
	}
}

// TestCredentialsKeepsAndReplacesToken checks that a failed refresh keeps the previous token and a later success replaces it.
func TestCredentialsKeepsAndReplacesToken(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "ok", credentialsFirstToken+"\n")
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, testclock.New(credentialsStart()))

	if _, err := c.Refresh(ctx); err != nil {
		t.Fatalf("first Refresh: %v", err)
	}
	if got := c.Current(); got != credentialsFirstToken {
		t.Fatalf("Current = %q, want %q", got, credentialsFirstToken)
	}
	if changed, err := c.Refresh(ctx); err != nil || changed {
		t.Fatalf("same-token Refresh = (%v, %v), want (false, nil)", changed, err)
	}

	writeCredentialsFile(t, f.control, "fail")
	_, err := c.Refresh(ctx)
	credentialsAssertAuthError(t, err)
	if got := c.Current(); got != credentialsFirstToken {
		t.Fatalf("Current after failure = %q, want %q", got, credentialsFirstToken)
	}
	credentialsAssertNoSecrets(t, err.Error(), credentialsFirstToken, credentialsSecondToken, credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsSecondToken, credentialsLeakedToken)

	writeCredentialsFile(t, f.tokenFile, credentialsSecondToken+"\n")
	writeCredentialsFile(t, f.control, "ok")
	changed, err := c.Refresh(ctx)
	if err != nil {
		t.Fatalf("second Refresh: %v", err)
	}
	if !changed {
		t.Error("Refresh changed = false after token replacement, want true")
	}
	if got := c.Current(); got != credentialsSecondToken {
		t.Fatalf("Current after second success = %q, want %q", got, credentialsSecondToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsSecondToken, credentialsLeakedToken)
}

// TestCredentialsArgsAndEnvironment checks the arguments passed to gh, the environment it inherits or overrides, and that token variables are removed.
func TestCredentialsArgsAndEnvironment(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "record", "")
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, testclock.New(credentialsStart()))
	c.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"GH_TOKEN=env-github-token",
		"GITHUB_TOKEN=env-github-token-two",
		"GH_PROMPT_DISABLED=0",
		"GH_NO_UPDATE_NOTIFIER=0",
	}

	if _, err := c.Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := c.Current(); got != credentialsRecordedToken {
		t.Fatalf("Current = %q, want %q", got, credentialsRecordedToken)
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
		"GH_PROMPT_DISABLED":    f.promptFile,
		"GH_NO_UPDATE_NOTIFIER": f.notifierFile,
	} {
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			t.Fatalf("read %s value: %v", name, readErr)
		}
		if got := strings.TrimSpace(string(data)); got != "1" {
			t.Errorf("%s = %q, want %q", name, got, "1")
		}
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

	pathData, err := os.ReadFile(f.pathFile)
	if err != nil {
		t.Fatalf("read PATH: %v", err)
	}
	if got := strings.TrimSuffix(string(pathData), "\n"); got != os.Getenv("PATH") {
		t.Errorf("gh PATH = %q, want inherited %q", got, os.Getenv("PATH"))
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsRecordedToken)
}

// TestCredentialsBoundedOutput checks that gh output buffers discard bytes past their limit and that long stderr is truncated in errors.
func TestCredentialsBoundedOutput(t *testing.T) {
	t.Parallel()

	t.Run("limited buffer", func(t *testing.T) {
		t.Parallel()

		var buf limitedBuffer
		buf.limit = 8
		input := []byte("0123456789abcdef")
		if n, err := buf.Write(input); n != len(input) || err != nil {
			t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(input))
		}
		if n, err := buf.Write(input); n != len(input) || err != nil {
			t.Fatalf("second Write = (%d, %v), want (%d, nil)", n, err, len(input))
		}
		if got := buf.String(); got != "01234567" {
			t.Fatalf("buffer = %q, want first 8 bytes", got)
		}
	})

	t.Run("stdout limit", func(t *testing.T) {
		t.Parallel()

		raw := strings.Repeat("a", 40)
		f := newCredentialsFixture(t, "ok", raw+"\n")
		ctx, logs := credentialsContext()
		c := NewCredentials(f.script, testclock.New(credentialsStart()))
		c.outputLimit = 16
		if _, err := c.Refresh(ctx); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if got := c.Current(); got != raw[:16] {
			t.Errorf("Current = %q, want the first 16 bytes", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), raw)
	})

	t.Run("stderr limit", func(t *testing.T) {
		t.Parallel()

		f := newCredentialsFixture(t, "flood", "")
		ctx, logs := credentialsContext()
		c := NewCredentials(f.script, testclock.New(credentialsStart()))
		c.outputLimit = 16
		_, err := c.Refresh(ctx)
		credentialsAssertAuthError(t, err)
		if !strings.Contains(err.Error(), strings.Repeat("x", 16)) {
			t.Errorf("error %q lacks the first 16 stderr bytes", err)
		}
		if strings.Contains(err.Error(), strings.Repeat("x", 17)) {
			t.Errorf("error %q kept stderr bytes beyond the limit", err)
		}
		credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	})

	t.Run("scrub before truncate", func(t *testing.T) {
		t.Parallel()

		f := newCredentialsFixture(t, "boundary", "")
		ctx, logs := credentialsContext()
		c := NewCredentials(f.script, testclock.New(credentialsStart()))
		_, err := c.Refresh(ctx)
		credentialsAssertAuthError(t, err)
		if !strings.Contains(err.Error(), "[masked]") {
			t.Errorf("error %q lacks the redaction placeholder", err)
		}
		credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken, "leaked-to")
		credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken, "leaked-to")
	})

	t.Run("flood stderr", func(t *testing.T) {
		t.Parallel()

		f := newCredentialsFixture(t, "flood", "")
		ctx, logs := credentialsContext()
		c := NewCredentials(f.script, testclock.New(credentialsStart()))
		errCh := make(chan error, 1)
		go func() {
			_, err := c.Refresh(ctx)
			errCh <- err
		}()
		err := credentialsWaitResult(t, errCh, "Refresh with flooded stderr")
		credentialsAssertAuthError(t, err)
		if !utf8.ValidString(err.Error()) {
			t.Errorf("error text is not valid UTF-8")
		}
		if !strings.Contains(err.Error(), "…") {
			t.Errorf("error %q lacks a truncation mark", err)
		}
		if got := utf8.RuneCountInString(err.Error()); got > maxErrorRunes+300 {
			t.Errorf("error length = %d runes, want bounded near %d", got, maxErrorRunes)
		}
		credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	})
}

// TestCredentialsConcurrent checks that concurrent Refresh and Current calls are race-free.
func TestCredentialsConcurrent(t *testing.T) {
	t.Parallel()

	const (
		refreshWorkers = 8
		tokenReaders   = 4
	)
	f := newCredentialsFixture(t, "ok", credentialsConcurrentToken+"\n")
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, testclock.New(credentialsStart()))

	start := make(chan struct{})
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < tokenReaders; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			<-start
			for {
				select {
				case <-stop:
					return
				default:
					_ = c.Current()
					runtime.Gosched()
				}
			}
		}()
	}
	errCh := make(chan error, refreshWorkers)
	var refreshers sync.WaitGroup
	for i := 0; i < refreshWorkers; i++ {
		refreshers.Add(1)
		go func() {
			defer refreshers.Done()
			<-start
			if _, err := c.Refresh(ctx); err != nil {
				errCh <- err
			}
		}()
	}

	close(start)
	refreshers.Wait()
	close(stop)
	readers.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("Refresh: %v", err)
	}
	if got := c.Current(); got != credentialsConcurrentToken {
		t.Fatalf("Current = %q, want %q", got, credentialsConcurrentToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsConcurrentToken, credentialsLeakedToken)
}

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
	if err := os.WriteFile(f.script, []byte(credentialsCountingGH), 0o755); err != nil {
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

func credentialsWaitWaiters(t *testing.T, c *Credentials, want int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		c.loadMu.Lock()
		got := 0
		if c.loading != nil {
			got = c.loading.waiters
		}
		c.loadMu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d token waiters, got %d", want, got)
		}
		runtime.Gosched()
	}
}

// TestCredentialsLazyLoadsAndCaches checks that NewCredentials runs no gh, Token runs gh once with the expected arguments and environment, and later Token calls reuse the cached credential.
func TestCredentialsLazyLoadsAndCaches(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "record", "")
	clk := testclock.New(credentialsStart())
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, clk)
	c.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"GH_TOKEN=env-github-token",
		"GITHUB_TOKEN=env-github-token-two",
		"MERGE_TRAIN_GITHUB_TOKEN=env-merge-train-token",
	}

	if _, statErr := os.Stat(f.argsFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("NewCredentials ran gh: stat args = %v", statErr)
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
	if got := c.Current(); got != credentialsRecordedToken {
		t.Fatalf("Current = %q, want %q", got, credentialsRecordedToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsRecordedToken, "env-github-token", "env-github-token-two", "env-merge-train-token")
}

// TestCredentialsTokenFailures checks that gh failures, missing output, and invalid output return Auth errors without leaking output secrets or caching a credential.
func TestCredentialsTokenFailures(t *testing.T) {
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
			c := NewCredentials(gh, testclock.New(credentialsStart()))

			tok, err := c.Token(ctx)
			if tok != "" {
				t.Errorf("Token = %q with error, want empty", tok)
			}
			var details []string
			if tc.detail != "" {
				details = append(details, tc.detail)
			}
			credentialsAssertAuthError(t, err, details...)
			if tc.wantMasked && !strings.Contains(err.Error(), "[masked]") {
				t.Errorf("error %q does not contain the redaction placeholder", err)
			}
			credentialsAssertNoSecrets(t, err.Error(), secrets...)
			credentialsAssertNoSecrets(t, logs.String(), secrets...)
			if got := c.Current(); got != "" {
				t.Errorf("Current after failure = %q, want empty", got)
			}
		})
	}
}

// TestCredentialsTokenFailureIgnoresMergeTrainToken checks that a failed lazy load does not fall back to MERGE_TRAIN_GITHUB_TOKEN, redacts secrets echoed on stderr, and caches nothing.
func TestCredentialsTokenFailureIgnoresMergeTrainToken(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "fail", credentialsLeakedToken+"\n")
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, testclock.New(credentialsStart()))
	c.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"MERGE_TRAIN_GITHUB_TOKEN=env-merge-train-token",
		"GH_TOKEN=env-github-token",
		"GITHUB_TOKEN=env-github-token-two",
	}

	tok, err := c.Token(ctx)
	if tok != "" {
		t.Errorf("Token = %q with error, want empty", tok)
	}
	credentialsAssertAuthError(t, err, "not logged in", "[masked]")
	secrets := []string{credentialsLeakedToken, "env-merge-train-token", "env-github-token", "env-github-token-two"}
	credentialsAssertNoSecrets(t, err.Error(), secrets...)
	credentialsAssertNoSecrets(t, logs.String(), secrets...)
	if got := c.Current(); got != "" {
		t.Errorf("Current after failure = %q, want empty", got)
	}
}

// TestCredentialsTokenRetriesAfterFailure checks that a failed lazy load stores no credential so a later call runs gh again.
func TestCredentialsTokenRetriesAfterFailure(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "fail", "")
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, testclock.New(credentialsStart()))
	if _, tokenErr := c.Token(ctx); tokenErr == nil {
		t.Fatal("first Token succeeded, want auth error")
	} else if kind, ok := KindOf(tokenErr); !ok || kind != Auth {
		t.Fatalf("KindOf(%v) = (%q, %v), want auth", tokenErr, kind, ok)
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

// TestCredentialsTokenCancellation checks that canceling the caller context kills gh and its child before a credential is cached.
func TestCredentialsTokenCancellation(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "hang", "")
	clk := testclock.New(credentialsStart())
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, clk)
	cause := errors.New("stop token load")
	cancelCtx, cancel := context.WithCancelCause(ctx)

	result := make(chan credentialsTokenResult, 1)
	go func() {
		tok, tokenErr := c.Token(cancelCtx)
		result <- credentialsTokenResult{tok: tok, err: tokenErr}
	}()
	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	cancel(cause)

	got := credentialsWaitToken(t, result, "Token after cancel")
	if got.tok != "" {
		t.Errorf("Token = %q with error, want empty", got.tok)
	}
	if !errors.Is(got.err, cause) {
		t.Fatalf("Token error = %v, want cause %v", got.err, cause)
	}
	credentialsAssertNoAuth(t, got.err)
	credentialsWaitProcessGone(t, childPID)
	if got := c.Current(); got != "" {
		t.Errorf("Current after cancel = %q, want empty", got)
	}
	credentialsAssertNoSecrets(t, got.err.Error(), credentialsFirstToken, credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)

	pre := newCredentialsFixture(t, "hang", "")
	preCtx, preLogs := credentialsContext()
	preCredentials := NewCredentials(pre.script, testclock.New(credentialsStart()))
	preCause := errors.New("already stopped")
	canceledCtx, canceled := context.WithCancelCause(preCtx)
	canceled(preCause)
	tok, err := preCredentials.Token(canceledCtx)
	if tok != "" || !errors.Is(err, preCause) {
		t.Fatalf("pre-canceled Token = (%q, %v), want empty and cause %v", tok, err, preCause)
	}
	credentialsAssertNoAuth(t, err)
	if _, statErr := os.Stat(pre.markerFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("pre-canceled Token ran gh: stat = %v", statErr)
	}
	credentialsAssertNoSecrets(t, preLogs.String(), credentialsLeakedToken)

	writeCredentialsFile(t, pre.control, "ok")
	writeCredentialsFile(t, pre.tokenFile, credentialsFirstToken+"\n")
	tok, err = preCredentials.Token(preCtx)
	if err != nil {
		t.Fatalf("Token after canceled load: %v", err)
	}
	if tok != credentialsFirstToken {
		t.Fatalf("Token after canceled load = %q, want %q", tok, credentialsFirstToken)
	}
}

// TestCredentialsSharedLoadCancellation checks that shared credential loads are decoupled from each caller's context: waiter cancellation leaves the load running, leader cancellation lets a live waiter finish with the shared result, and no caller receives another caller's cancellation cause.
func TestCredentialsSharedLoadCancellation(t *testing.T) {
	t.Parallel()

	t.Run("waiter cancel keeps load", func(t *testing.T) {
		t.Parallel()

		f := newCountingGHFixture(t, "ok", credentialsConcurrentToken+"\n")
		ctx, logs := credentialsContext()
		c := NewCredentials(f.script, testclock.New(credentialsStart()))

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
		credentialsAssertNoAuth(t, gotWaiter.err)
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
		c := NewCredentials(f.script, testclock.New(credentialsStart()))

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
		credentialsAssertNoAuth(t, gotLeader.err)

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
		c := NewCredentials(f.script, testclock.New(credentialsStart()))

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
		credentialsAssertNoAuth(t, gotLeader.err)

		credentialsReleaseGate(t, f.gate)
		gotWaiter := credentialsWaitToken(t, waiterResult, "waiter Token")
		if gotWaiter.tok != "" {
			t.Errorf("waiter Token = %q with error, want empty", gotWaiter.tok)
		}
		if kind, ok := KindOf(gotWaiter.err); !ok || kind != Auth {
			t.Fatalf("waiter Token error = %v, want auth", gotWaiter.err)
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

	t.Run("last waiter cancel kills process group", func(t *testing.T) {
		t.Parallel()

		f := newCredentialsFixture(t, "hang", "")
		clk := testclock.New(credentialsStart())
		ctx, logs := credentialsContext()
		c := NewCredentials(f.script, clk)

		leaderCtx, cancelLeader := context.WithCancelCause(ctx)
		leaderCause := errors.New("leader stopped")
		leaderResult := make(chan credentialsTokenResult, 1)
		go func() {
			tok, err := c.Token(leaderCtx)
			leaderResult <- credentialsTokenResult{tok: tok, err: err}
		}()
		credentialsWaitFile(t, f.markerFile)
		childPID := credentialsReadPID(t, f.childFile)

		waiterCtx, cancelWaiter := context.WithCancelCause(ctx)
		waiterCause := errors.New("waiter stopped")
		waiterResult := make(chan credentialsTokenResult, 1)
		go func() {
			tok, err := c.Token(waiterCtx)
			waiterResult <- credentialsTokenResult{tok: tok, err: err}
		}()
		credentialsWaitWaiters(t, c, 2)
		cancelLeader(leaderCause)
		gotLeader := credentialsWaitToken(t, leaderResult, "leader Token")
		if !errors.Is(gotLeader.err, leaderCause) {
			t.Fatalf("leader Token error = %v, want cause %v", gotLeader.err, leaderCause)
		}
		credentialsAssertNoAuth(t, gotLeader.err)
		if credentialsProcessGone(childPID) {
			t.Errorf("gh child %d died while waiter was still waiting", childPID)
		}

		cancelWaiter(waiterCause)
		gotWaiter := credentialsWaitToken(t, waiterResult, "waiter Token")
		if !errors.Is(gotWaiter.err, waiterCause) {
			t.Fatalf("waiter Token error = %v, want cause %v", gotWaiter.err, waiterCause)
		}
		credentialsAssertNoAuth(t, gotWaiter.err)
		credentialsWaitProcessGone(t, childPID)
		credentialsWaitWaiters(t, c, 0)

		writeCredentialsFile(t, f.control, "ok")
		writeCredentialsFile(t, f.tokenFile, credentialsConcurrentToken+"\n")
		tok, err := c.Token(ctx)
		if err != nil {
			t.Fatalf("Token after last-waiter cancel: %v", err)
		}
		if tok != credentialsConcurrentToken {
			t.Fatalf("Token after last-waiter cancel = %q, want %q", tok, credentialsConcurrentToken)
		}
		credentialsAssertNoSecrets(t, logs.String(), credentialsConcurrentToken, credentialsLeakedToken)
	})
}

// TestCredentialsTokenTimeout checks that a hung gh is killed with its child when the internal timeout fires and returns an Auth error.
func TestCredentialsTokenTimeout(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "timeout", "")
	clk := testclock.New(credentialsStart())
	ctx, logs := credentialsContext()
	c := NewCredentials(f.script, clk)

	result := make(chan error, 1)
	go func() {
		_, tokenErr := c.Token(ctx)
		result <- tokenErr
	}()
	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	clk.Advance(20 * time.Second)

	err := credentialsWaitResult(t, result, "Token after timeout")
	credentialsAssertAuthError(t, err, "timed out", "timeout stderr", "[masked]")
	credentialsWaitProcessGone(t, childPID)
	credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	if got := c.Current(); got != "" {
		t.Errorf("Current after timeout = %q, want empty", got)
	}
}

// TestCredentialsConcurrentFirstLoad checks that concurrent first Token calls run gh once and share the credential or error.
func TestCredentialsConcurrentFirstLoad(t *testing.T) {
	t.Parallel()

	const workers = 8

	t.Run("success", func(t *testing.T) {
		t.Parallel()

		f := newCountingGHFixture(t, "ok", credentialsConcurrentToken+"\n")
		ctx, logs := credentialsContext()
		c := NewCredentials(f.script, testclock.New(credentialsStart()))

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
		c := NewCredentials(f.script, testclock.New(credentialsStart()))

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
			if kind, ok := KindOf(err); !ok || kind != Auth {
				t.Errorf("Token error = %v, want auth", err)
			}
			if err != nil {
				credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
			}
		}
		if got := f.callCount(t); got != 1 {
			t.Errorf("gh invocations = %d, want 1", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	})
}
