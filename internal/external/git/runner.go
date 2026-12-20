package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Options configures the executables used by a Runner.
type Options struct {
	// Git is the git executable; empty means "git".
	Git string
	// GH is the GitHub CLI used as git's credential helper when the user has
	// not configured a credential helper for an HTTP(S) origin outside the
	// system scope; empty means "gh".
	GH string
	// SSH is the ssh executable; empty means "ssh".
	SSH string
}

// Runner executes git commands for the external module. It has no mutable
// state and is safe for concurrent use.
//
// Commands run in a new session with an empty standard input and a fixed
// environment, and git is called with core.hooksPath=/dev/null and all
// configured hooks disabled. When ctx ends before a command finishes, the
// whole process group first receives SIGTERM, then SIGKILL after a short grace
// period, and the returned error wraps context.Cause(ctx); a deadline expiry is
// reported as a timeout. FetchTarget advances refs/remotes/origin/<target>;
// FetchCommits writes fetched objects and, on its fallback fetch, updates
// refs/remotes/origin/*. No method changes worktrees, local branches, tags or
// FETCH_HEAD, or runs hooks.
type Runner struct {
	git string
	gh  string
	ssh string
}

// New returns a Runner, replacing empty Options fields with their defaults.
func New(o Options) *Runner {
	r := &Runner{git: o.Git, gh: o.GH, ssh: o.SSH}
	if r.git == "" {
		r.git = "git"
	}
	if r.gh == "" {
		r.gh = "gh"
	}
	if r.ssh == "" {
		r.ssh = "ssh"
	}
	return r
}

type call struct {
	dir            string
	args           []string
	stdin          []byte
	env            []string
	allowLazyFetch bool
}

const (
	stderrCaptureLimit = 64 << 10
	cmdWaitDelay       = 500 * time.Millisecond
	cancelGracePeriod  = 300 * time.Millisecond
	// sshPromptProgram always fails, so older OpenSSH without
	// SSH_ASKPASS_REQUIRE cannot open a GUI prompt while DISPLAY stays set for
	// credential helpers.
	sshPromptProgram = "/usr/bin/false"
)

var strippedEnv = map[string]struct{}{
	"LANGUAGE":                         {},
	"LC_ALL":                           {},
	"SSH_ASKPASS":                      {},
	"GIT_TERMINAL_PROMPT":              {},
	"GIT_ASKPASS":                      {},
	"SSH_ASKPASS_REQUIRE":              {},
	"GCM_INTERACTIVE":                  {},
	"GH_PROMPT_DISABLED":               {},
	"GIT_OPTIONAL_LOCKS":               {},
	"GIT_NO_REPLACE_OBJECTS":           {},
	"GIT_NO_LAZY_FETCH":                {},
	"GIT_DIR":                          {},
	"GIT_WORK_TREE":                    {},
	"GIT_INDEX_FILE":                   {},
	"GIT_COMMON_DIR":                   {},
	"GIT_OBJECT_DIRECTORY":             {},
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": {},
	"GIT_NAMESPACE":                    {},
	"GIT_CONFIG":                       {},
	"GIT_CONFIG_COUNT":                 {},
	"GIT_CONFIG_PARAMETERS":            {},
	"GIT_GRAFT_FILE":                   {},
	"GIT_IMPLICIT_WORK_TREE":           {},
	"GIT_PREFIX":                       {},
	"GIT_REPLACE_REF_BASE":             {},
	"GIT_SHALLOW_FILE":                 {},
}

var fixedEnv = []string{
	"LC_ALL=C",
	"GIT_TERMINAL_PROMPT=0",
	"GIT_ASKPASS=",
	"SSH_ASKPASS=" + sshPromptProgram,
	"SSH_ASKPASS_REQUIRE=never",
	"GCM_INTERACTIVE=never",
	"GH_PROMPT_DISABLED=1",
	"GIT_OPTIONAL_LOCKS=0",
	"GIT_NO_REPLACE_OBJECTS=1",
	"GIT_GRAFT_FILE=/dev/null/devflow-grafts",
}

// run runs git in a new session with a fixed environment. A non-zero exit
// returns an *ExitError and still returns stdout. Context cancellation stops
// the process group and returns context.Cause wrapped.
func (r *Runner) run(ctx context.Context, c call) ([]byte, error) {
	args := make([]string, 0, len(c.args)+4)
	args = append(args, "-C", c.dir, "-c", "core.hooksPath=/dev/null")
	args = append(args, c.args...)
	return runCommand(ctx, r.git, "git", args, c.args, c.stdin, commandEnv(c.env, !c.allowLazyFetch))
}

func runCommand(ctx context.Context, program, name string, args, displayArgs []string, stdin []byte, env []string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, commandContextError(name, ctx)
	}

	cmd := exec.Command(program, args...) //nolint:gosec // Program is a configured git/ssh executable and arguments are passed directly.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout bytes.Buffer
	stderr := &tailBuffer{limit: stderrCaptureLimit}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = cmdWaitDelay

	if err := cmd.Start(); err != nil {
		return stdout.Bytes(), fmt.Errorf("cannot run %s command: %w", name, err)
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	var runErr error
	select {
	case runErr = <-waitCh:
		if ctx.Err() != nil {
			stopProcessGroup(cmd.Process.Pid)
		}
	case <-ctx.Done():
		runErr = cancelCommand(cmd, waitCh)
	}
	if ctx.Err() != nil {
		return stdout.Bytes(), commandContextError(name, ctx)
	}
	if runErr == nil {
		return stdout.Bytes(), nil
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return stdout.Bytes(), newExitError(name, displayArgs, exitErr.ExitCode(), stderr.Bytes())
	}
	if errors.Is(runErr, exec.ErrWaitDelay) && cmd.ProcessState != nil {
		code := cmd.ProcessState.ExitCode()
		if code == 0 {
			return stdout.Bytes(), nil
		}
		if code > 0 {
			return stdout.Bytes(), newExitError(name, displayArgs, code, stderr.Bytes())
		}
	}
	return stdout.Bytes(), fmt.Errorf("cannot run %s command: %w", name, runErr)
}

func newExitError(name string, args []string, code int, stderr []byte) *ExitError {
	return &ExitError{
		Args:    append([]string(nil), args...),
		Code:    code,
		Stderr:  cleanStderr(stderr),
		program: name,
	}
}

func cancelCommand(cmd *exec.Cmd, waitCh <-chan error) error {
	start := time.Now()
	pgid := cmd.Process.Pid
	signalProcessGroup(pgid, syscall.SIGTERM)
	timer := time.NewTimer(cancelGracePeriod)
	defer timer.Stop()
	var waitErr error
	waited := false
	for {
		if waited && processGroupGone(pgid) {
			return waitErr
		}
		select {
		case err := <-waitCh:
			waitErr = err
			waited = true
			waitCh = nil
			if processGroupGone(pgid) {
				return waitErr
			}
		case <-timer.C:
			signalProcessGroup(pgid, syscall.SIGKILL)
			if !waited {
				waitErr = <-waitCh
			}
			waitProcessGroupGone(pgid, start.Add(time.Second))
			return waitErr
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func stopProcessGroup(pgid int) {
	signalProcessGroup(pgid, syscall.SIGTERM)
	deadline := time.Now().Add(cancelGracePeriod)
	for !processGroupGone(pgid) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !processGroupGone(pgid) {
		signalProcessGroup(pgid, syscall.SIGKILL)
		waitProcessGroupGone(pgid, time.Now().Add(cancelGracePeriod))
	}
}

func waitProcessGroupGone(pgid int, deadline time.Time) {
	for !processGroupGone(pgid) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

func signalProcessGroup(pgid int, sig syscall.Signal) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, sig)
}

func processGroupGone(pgid int) bool {
	if pgid <= 0 {
		return true
	}
	return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}

func commandContextError(name string, ctx context.Context) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, context.DeadlineExceeded) {
		return fmt.Errorf("command %s timed out: %w", name, cause)
	}
	return fmt.Errorf("command %s was canceled: %w", name, cause)
}

func checkContext(ctx context.Context) error {
	if ctx.Err() == nil {
		return nil
	}
	cause := context.Cause(ctx)
	if errors.Is(cause, context.DeadlineExceeded) {
		return fmt.Errorf("operation timed out: %w", cause)
	}
	return fmt.Errorf("operation was canceled: %w", cause)
}

func commandEnv(extra []string, noLazyFetch bool) []string {
	drop := make(map[string]struct{}, len(strippedEnv)+len(extra))
	for name := range strippedEnv {
		drop[name] = struct{}{}
	}
	override := make(map[string]struct{}, len(extra))
	for _, entry := range extra {
		if name, _, ok := strings.Cut(entry, "="); ok && name != "" {
			drop[name] = struct{}{}
			override[name] = struct{}{}
		}
	}

	base := os.Environ()
	env := make([]string, 0, len(base)+len(fixedEnv)+len(extra)+1)
	for _, entry := range base {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		if _, skip := drop[name]; skip {
			continue
		}
		env = append(env, entry)
	}
	for _, entry := range fixedEnv {
		name, _, _ := strings.Cut(entry, "=")
		if _, skip := override[name]; skip {
			continue
		}
		env = append(env, entry)
	}
	if noLazyFetch {
		if _, skip := override["GIT_NO_LAZY_FETCH"]; !skip {
			env = append(env, "GIT_NO_LAZY_FETCH=1")
		}
	}
	env = append(env, extra...)
	return env
}

type tailBuffer struct {
	buf   []byte
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.limit <= 0 {
		return n, nil
	}
	if len(p) >= b.limit {
		b.buf = append(b.buf[:0], p[len(p)-b.limit:]...)
		return n, nil
	}
	if over := len(b.buf) + len(p) - b.limit; over > 0 {
		copy(b.buf, b.buf[over:])
		b.buf = b.buf[:len(b.buf)-over]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *tailBuffer) Bytes() []byte {
	return b.buf
}
