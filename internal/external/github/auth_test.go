package github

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
	scriptPath, err := filepath.Abs(filepath.Join("testdata", "gh"))
	if err != nil {
		t.Fatalf("resolve gh script: %v", err)
	}
	script := filepath.Join(dir, "gh")
	if err := os.Symlink(scriptPath, script); err != nil {
		t.Fatalf("symlink gh script: %v", err)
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

// TestCredentialsRefreshTrimsOutput checks that refresh stores the token without its trailing newline.
func TestCredentialsRefreshTrimsOutput(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "ok", credentialsFirstToken+"\n")
	ctx, logs := credentialsContext()
	c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))

	if got := c.token(); got != "" {
		t.Fatalf("token before refresh = %q, want empty", got)
	}
	if _, err := c.refresh(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := c.token(); got != credentialsFirstToken {
		t.Fatalf("token = %q, want %q", got, credentialsFirstToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)
}

// TestCredentialsRefreshFailures checks that a missing gh, nonzero exit and empty output each return ErrAuth with a login message and replace no token.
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
			c := newCredentials(gh, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))

			_, err := c.refresh(ctx)
			if err == nil {
				t.Fatal("refresh succeeded, want ErrAuth")
			}
			if !errors.Is(err, ErrAuth) {
				t.Fatalf("error %v does not wrap ErrAuth", err)
			}
			if !strings.HasPrefix(err.Error(), "GitHub login problem") {
				t.Errorf("error %q does not start with the GitHub login problem", err)
			}
			if tc.detail != "" && !strings.Contains(err.Error(), tc.detail) {
				t.Errorf("error %q does not contain gh stderr %q", err, tc.detail)
			}
			credentialsAssertNoSecrets(t, err.Error(), credentialsFirstToken, credentialsLeakedToken)
			credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)
			if got := c.token(); got != "" {
				t.Errorf("token after failure = %q, want empty", got)
			}
		})
	}
}

// TestCredentialsInvalidOutput checks that multiline gh output is rejected as not being a credential without echoing it or replacing a good token.
func TestCredentialsInvalidOutput(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "ok", credentialsFirstToken+"\n")
	ctx, logs := credentialsContext()
	c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))
	if _, err := c.refresh(ctx); err != nil {
		t.Fatalf("first refresh: %v", err)
	}

	writeCredentialsFile(t, f.control, "multiline")
	_, err := c.refresh(ctx)
	if err == nil {
		t.Fatal("refresh succeeded, want ErrAuth")
	}
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("error %v does not wrap ErrAuth", err)
	}
	for _, want := range []string{"GitHub login problem", "is not a credential"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	credentialsAssertNoSecrets(t, err.Error(), credentialsFirstToken, "wrapper: notice", "made-up-token")
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, "wrapper: notice", "made-up-token")
	if got := c.token(); got != credentialsFirstToken {
		t.Errorf("token after invalid output = %q, want %q", got, credentialsFirstToken)
	}
}

// TestCredentialsMultilineFailureScrubsEveryLine checks that each non-empty stdout line is hidden when it appears alone in stderr or failure text.
func TestCredentialsMultilineFailureScrubsEveryLine(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "trace-fail", "")
	ctx, logs := credentialsContext()
	c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))

	_, err := c.refresh(ctx)
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("refresh error = %v, want ErrAuth", err)
	}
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
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	c := newCredentials(f.script, clk)
	ctx, logs := credentialsContext()

	errCh := make(chan error, 1)
	go func() {
		_, err := c.refresh(ctx)
		errCh <- err
	}()

	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	clk.Advance(20 * time.Second)

	err := credentialsWaitResult(t, errCh, "refresh after timeout")
	if err == nil {
		t.Fatal("refresh succeeded, want ErrAuth")
	}
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("error %v does not wrap ErrAuth", err)
	}
	if !strings.HasPrefix(err.Error(), "GitHub login problem") {
		t.Errorf("error %q does not start with the GitHub login problem", err)
	}
	for _, want := range []string{"timed out", "timeout stderr"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsLeakedToken)
	credentialsWaitProcessGone(t, childPID)
	if got := c.token(); got != "" {
		t.Errorf("token after timeout = %q, want empty", got)
	}
}

// TestCredentialsDetachedProcessTimeout checks that a descendant outside the process group holding stdout cannot keep refresh past the timeout.
func TestCredentialsDetachedProcessTimeout(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "detached-timeout", "")
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	c := newCredentials(f.script, clk)
	ctx, logs := credentialsContext()

	errCh := make(chan error, 1)
	go func() {
		_, err := c.refresh(ctx)
		errCh <- err
	}()

	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	credentialsKillProcess(t, childPID)
	select {
	case err := <-errCh:
		t.Fatalf("refresh returned before the clock advanced: %v", err)
	default:
	}

	clk.Advance(20 * time.Second)
	err := credentialsWaitResult(t, errCh, "refresh after detached timeout")
	if err == nil || !errors.Is(err, ErrAuth) {
		t.Fatalf("refresh error = %v, want ErrAuth", err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("error %q does not mention timeout", err)
	}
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
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	c := newCredentials(f.script, clk)
	ctx, logs := credentialsContext()
	cause := errors.New("stop refresh")
	cancelCtx, cancel := context.WithCancelCause(ctx)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.refresh(cancelCtx)
		errCh <- err
	}()

	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	credentialsKillProcess(t, childPID)
	cancel(cause)

	err := credentialsWaitResult(t, errCh, "refresh after detached cancel")
	if !errors.Is(err, cause) {
		t.Fatalf("refresh error = %v, want cause %v", err, cause)
	}
	if errors.Is(err, ErrAuth) {
		t.Errorf("refresh error = %v, must not wrap ErrAuth", err)
	}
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
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	c := newCredentials(f.script, clk)
	ctx, logs := credentialsContext()

	errCh := make(chan error, 1)
	go func() {
		_, err := c.refresh(ctx)
		errCh <- err
	}()
	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	credentialsKillProcess(t, childPID)

	err := credentialsWaitResult(t, errCh, "refresh after detached exit")
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := c.token(); got != credentialsDetachedToken {
		t.Fatalf("token = %q, want %q", got, credentialsDetachedToken)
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
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	c := newCredentials(f.script, clk)
	if _, err := c.refresh(ctx); err != nil {
		t.Fatalf("first refresh: %v", err)
	}

	writeCredentialsFile(t, f.control, "hang")
	cause := errors.New("timeout from caller")
	cancelCtx, cancel := context.WithCancelCause(ctx)
	errCh := make(chan error, 1)
	go func() {
		_, err := c.refresh(cancelCtx)
		errCh <- err
	}()
	credentialsWaitFile(t, f.markerFile)
	childPID := credentialsReadPID(t, f.childFile)
	cancel(cause)

	err := credentialsWaitResult(t, errCh, "refresh after cancel")
	if err == nil {
		t.Fatal("refresh succeeded, want cancellation error")
	}
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v, want to wrap cause %v", err, cause)
	}
	if errors.Is(err, ErrAuth) {
		t.Errorf("error = %v, must not wrap ErrAuth", err)
	}
	credentialsWaitProcessGone(t, childPID)
	if got := c.token(); got != credentialsFirstToken {
		t.Errorf("token after cancel = %q, want %q", got, credentialsFirstToken)
	}
	credentialsAssertNoSecrets(t, err.Error(), credentialsFirstToken, credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsLeakedToken)

	pre := newCredentialsFixture(t, "hang", "")
	canceledCtx, canceled := context.WithCancelCause(context.Background())
	preCause := errors.New("already stopped")
	canceled(preCause)
	preCancelled := newCredentials(pre.script, clk)
	_, err = preCancelled.refresh(canceledCtx)
	if !errors.Is(err, preCause) {
		t.Errorf("pre-canceled error = %v, want cause %v", err, preCause)
	}
	if _, statErr := os.Stat(pre.markerFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("pre-canceled refresh started gh: stat = %v", statErr)
	}
	if got := preCancelled.token(); got != "" {
		t.Errorf("pre-canceled token = %q, want empty", got)
	}
}

// TestCredentialsKeepsAndReplacesToken checks that a failed refresh keeps the previous token and a later success replaces it.
func TestCredentialsKeepsAndReplacesToken(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "ok", credentialsFirstToken+"\n")
	ctx, logs := credentialsContext()
	c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))

	if _, err := c.refresh(ctx); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if got := c.token(); got != credentialsFirstToken {
		t.Fatalf("token = %q, want %q", got, credentialsFirstToken)
	}

	writeCredentialsFile(t, f.control, "fail")
	_, err := c.refresh(ctx)
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("failed refresh error = %v, want ErrAuth", err)
	}
	if got := c.token(); got != credentialsFirstToken {
		t.Fatalf("token after failure = %q, want %q", got, credentialsFirstToken)
	}
	credentialsAssertNoSecrets(t, err.Error(), credentialsFirstToken, credentialsSecondToken, credentialsLeakedToken)
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsSecondToken, credentialsLeakedToken)

	writeCredentialsFile(t, f.tokenFile, credentialsSecondToken+"\n")
	writeCredentialsFile(t, f.control, "ok")
	if _, err := c.refresh(ctx); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if got := c.token(); got != credentialsSecondToken {
		t.Fatalf("token after second success = %q, want %q", got, credentialsSecondToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsFirstToken, credentialsSecondToken, credentialsLeakedToken)
}

// TestCredentialsArgsAndEnvironment checks the arguments passed to gh, the environment it inherits or overrides, and that token variables are removed.
func TestCredentialsArgsAndEnvironment(t *testing.T) {
	t.Parallel()

	f := newCredentialsFixture(t, "record", "")
	ctx, logs := credentialsContext()
	c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))
	c.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"GH_TOKEN=env-github-token",
		"GITHUB_TOKEN=env-github-token-two",
		"GH_PROMPT_DISABLED=0",
		"GH_NO_UPDATE_NOTIFIER=0",
	}

	if _, err := c.refresh(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := c.token(); got != credentialsRecordedToken {
		t.Fatalf("token = %q, want %q", got, credentialsRecordedToken)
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
		c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))
		c.outputLimit = 16
		if _, err := c.refresh(ctx); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		if got := c.token(); got != raw[:16] {
			t.Errorf("token = %q, want the first 16 bytes", got)
		}
		credentialsAssertNoSecrets(t, logs.String(), raw)
	})

	t.Run("stderr limit", func(t *testing.T) {
		t.Parallel()

		f := newCredentialsFixture(t, "flood", "")
		ctx, logs := credentialsContext()
		c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))
		c.outputLimit = 16
		_, err := c.refresh(ctx)
		if !errors.Is(err, ErrAuth) {
			t.Fatalf("error = %v, want ErrAuth", err)
		}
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
		c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))
		_, err := c.refresh(ctx)
		if !errors.Is(err, ErrAuth) {
			t.Fatalf("error = %v, want ErrAuth", err)
		}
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
		c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))
		errCh := make(chan error, 1)
		go func() {
			_, err := c.refresh(ctx)
			errCh <- err
		}()
		err := credentialsWaitResult(t, errCh, "refresh with flooded stderr")
		if !errors.Is(err, ErrAuth) {
			t.Fatalf("error = %v, want ErrAuth", err)
		}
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

// TestCredentialsConcurrent checks that concurrent refresh and token calls are race-free.
func TestCredentialsConcurrent(t *testing.T) {
	t.Parallel()

	const (
		refreshWorkers = 8
		tokenReaders   = 4
	)
	f := newCredentialsFixture(t, "ok", credentialsConcurrentToken+"\n")
	ctx, logs := credentialsContext()
	c := newCredentials(f.script, testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)))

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
					_ = c.token()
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
			if _, err := c.refresh(ctx); err != nil {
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
		t.Errorf("refresh: %v", err)
	}
	if got := c.token(); got != credentialsConcurrentToken {
		t.Fatalf("token = %q, want %q", got, credentialsConcurrentToken)
	}
	credentialsAssertNoSecrets(t, logs.String(), credentialsConcurrentToken, credentialsLeakedToken)
}
