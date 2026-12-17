package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func testPath(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	parent := filepath.Dir(abs)
	if parent == abs {
		t.Fatalf("resolve %s: parent does not exist", path)
	}
	return filepath.Join(testPath(t, parent), filepath.Base(abs))
}

func ownSession(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", os.Getpid()))
		if err != nil {
			t.Fatalf("read own stat: %v", err)
		}
		text := string(data)
		end := strings.LastIndexByte(text, ')')
		if end < 0 {
			t.Fatalf("malformed own stat: %q", text)
		}
		fields := strings.Fields(text[end+1:])
		if len(fields) < 4 {
			t.Fatalf("malformed own stat: %q", text)
		}
		return fields[3]
	}
	pid := strconv.Itoa(os.Getpid())
	out, err := exec.Command("ps", "-o", "sess=", "-p", pid).Output()
	if err != nil {
		t.Fatalf("ps own session: %v", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 1 {
		t.Fatalf("ps own session = %q", out)
	}
	return fields[0]
}

func writeSessionReport() string {
	if runtime.GOOS == "linux" {
		return `info=$(awk '{print $6}' /proc/$$/stat)
printf '%s %s\n' "$$" "$info" > "$DEVFLOW_TEST_SESSION"`
	}
	return `info=$(ps -o pgid= -o sess= -p $$ | tr -s ' ')
set -- $info
printf '%s %s %s\n' "$$" "$1" "$2" > "$DEVFLOW_TEST_SESSION"`
}

func writeFakeGit(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-git")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	return path
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func startsInEnglish(s string) bool {
	if s == "" {
		return false
	}
	c := s[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// TestRunExitError checks that a failing git command returns stdout and an
// *ExitError with the exit code, arguments and stderr.
func TestRunExitError(t *testing.T) {
	script := writeFakeGit(t, "#!/bin/sh\nprintf 'out\\n'\nprintf 'fatal: boom\\n' >&2\nexit 3\n")
	r := New(Options{Git: script})

	out, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"status", "--short"}})
	if string(out) != "out\n" {
		t.Errorf("stdout = %q, want %q", out, "out\n")
	}
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("error = %v, want *ExitError", err)
	}
	if exitErr.Code != 3 {
		t.Errorf("Code = %d, want 3", exitErr.Code)
	}
	if got, want := strings.Join(exitErr.Args, " "), "status --short"; got != want {
		t.Errorf("Args = %q, want %q", got, want)
	}
	if !strings.Contains(exitErr.Stderr, "fatal: boom") {
		t.Errorf("Stderr = %q, want git stderr", exitErr.Stderr)
	}
	if !startsInEnglish(err.Error()) {
		t.Errorf("Error() = %q, want an English start", err.Error())
	}
	if !strings.Contains(err.Error(), "fatal: boom") {
		t.Errorf("Error() = %q, want git stderr included", err.Error())
	}
}

// TestRunStderrSanitized checks that credentials in stderr URLs are masked and
// that only the final 4 KiB is kept.
func TestRunStderrSanitized(t *testing.T) {
	t.Run("credentials", func(t *testing.T) {
		script := writeFakeGit(t, `#!/bin/sh
printf "fatal: unable to access 'https://alice:s3cr3t@example.com/owner/repo.git': boom\n" >&2
printf "fatal: unable to access 'https://token-only@example.com/owner/repo.git': boom\n" >&2
printf "fatal: unable to access 'https://user:se/cret@127.0.0.1:1/o/r.git': boom\n" >&2
printf "fatal: unable to access 'https://127.0.0.1:1/o/r.git?access_token=SECRET': boom\n" >&2
printf "fatal: unable to access 'https://example.com/owner/repo.git': plain\n" >&2
printf "fatal: repository 'git@github.com:owner/repo.git' does not exist\n" >&2
exit 128
`)
		r := New(Options{Git: script})
		_, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"fetch"}})
		var exitErr *ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("error = %v, want *ExitError", err)
		}
		for _, secret := range []string{"alice", "s3cr3t", "token-only", "user", "se/cret", "SECRET", "git@github.com"} {
			if strings.Contains(exitErr.Stderr, secret) || strings.Contains(err.Error(), secret) {
				t.Errorf("error leaks %q: %q", secret, exitErr.Stderr)
			}
		}
		for _, want := range []string{
			"https://***:***@example.com/owner/repo.git",
			"https://***@example.com/owner/repo.git",
			"https://***:***@127.0.0.1:1/o/r.git",
			"https://127.0.0.1:1/o/r.git?access_token=***",
			"https://example.com/owner/repo.git",
			"***@github.com:owner/repo.git",
		} {
			if !strings.Contains(exitErr.Stderr, want) {
				t.Errorf("Stderr = %q, want %q", exitErr.Stderr, want)
			}
		}
	})

	t.Run("tail", func(t *testing.T) {
		payload := strings.Repeat("a", 5000) + "TAIL\n"
		script := writeFakeGit(t, "#!/bin/sh\nprintf '%s' "+shellQuote(payload)+" >&2\nexit 2\n")
		r := New(Options{Git: script})
		_, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"fetch"}})
		var exitErr *ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("error = %v, want *ExitError", err)
		}
		if len(exitErr.Stderr) != maxStderr {
			t.Errorf("len(Stderr) = %d, want %d", len(exitErr.Stderr), maxStderr)
		}
		if !strings.HasSuffix(exitErr.Stderr, "TAIL\n") {
			t.Errorf("Stderr tail = %q, want TAIL", exitErr.Stderr)
		}
	})

	t.Run("utf8 tail", func(t *testing.T) {
		payload := strings.Repeat("\u4e2d", 1366)
		script := writeFakeGit(t, "#!/bin/sh\nprintf '%s' "+shellQuote(payload)+" >&2\nexit 2\n")
		r := New(Options{Git: script})
		_, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"fetch"}})
		var exitErr *ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("error = %v, want *ExitError", err)
		}
		if !utf8.ValidString(exitErr.Stderr) {
			t.Errorf("Stderr is not valid UTF-8: %q", exitErr.Stderr)
		}
		if len(exitErr.Stderr) > maxStderr {
			t.Errorf("len(Stderr) = %d, want at most %d", len(exitErr.Stderr), maxStderr)
		}
		if !strings.HasPrefix(exitErr.Stderr, "\u4e2d") {
			t.Errorf("Stderr starts in the middle of a character: %q", exitErr.Stderr[:min(8, len(exitErr.Stderr))])
		}
	})

	t.Run("invalid utf8", func(t *testing.T) {
		raw := make([]byte, 0, 5200)
		for i := 0; i < 5200; i++ {
			raw = append(raw, 0xff)
		}
		dataFile := filepath.Join(t.TempDir(), "raw")
		if err := os.WriteFile(dataFile, raw, 0o600); err != nil {
			t.Fatalf("write raw stderr: %v", err)
		}
		script := writeFakeGit(t, "#!/bin/sh\ncat "+shellQuote(dataFile)+" >&2\nexit 2\n")
		r := New(Options{Git: script})
		_, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"fetch"}})
		var exitErr *ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("error = %v, want *ExitError", err)
		}
		if !utf8.ValidString(exitErr.Stderr) {
			t.Errorf("Stderr from invalid bytes is not valid UTF-8")
		}
		if len(exitErr.Stderr) > maxStderr || len(exitErr.Stderr) == 0 {
			t.Errorf("len(Stderr) = %d, want within (0, %d]", len(exitErr.Stderr), maxStderr)
		}
	})
}

func waitForFileContent(t *testing.T, path string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			if text := strings.TrimSpace(string(data)); text != "" {
				return text
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRunContextCancel checks that cancellation returns within one second with
// context.Cause wrapped and that a grandchild process is gone.
func TestRunContextCancel(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	script := writeFakeGit(t, "#!/bin/sh\nsleep 30 &\nprintf '%s\\n' \"$!\" > "+shellQuote(pidFile)+"\nwait\n")
	r := New(Options{Git: script})

	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop test")
	done := make(chan error, 1)
	go func() {
		_, err := r.run(ctx, call{dir: t.TempDir(), args: []string{"wait"}})
		done <- err
	}()

	pidText := waitForFileContent(t, pidFile, 5*time.Second)
	pid := 0
	for _, c := range pidText {
		if c < '0' || c > '9' {
			t.Fatalf("malformed pid %q", pidText)
		}
		pid = pid*10 + int(c-'0')
	}
	if pid <= 0 {
		t.Fatalf("malformed pid %q", pidText)
	}

	start := time.Now()
	cancel(cause)
	select {
	case err := <-done:
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("run returned after %v, want within 1s", elapsed)
		}
		if !errors.Is(err, cause) {
			t.Errorf("error = %v, want wrapping cause", err)
		}
		if !startsInEnglish(err.Error()) {
			t.Errorf("error = %q, want an English start", err.Error())
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return within one second after cancel")
	}

	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("grandchild %d still exists after return: %v", pid, err)
	}
}

// TestRunContextCancelGraceful checks that a command that handles SIGTERM
// writes its marker before returning and that the error wraps the cause.
func TestRunContextCancelGraceful(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "term-marker")
	ready := filepath.Join(t.TempDir(), "ready")
	t.Setenv("DEVFLOW_TEST_MARKER", marker)
	t.Setenv("DEVFLOW_TEST_READY", ready)
	script := writeFakeGit(t, `#!/bin/sh
trap 'printf "term\n" > "$DEVFLOW_TEST_MARKER"; exit 0' TERM
printf 'ready\n' > "$DEVFLOW_TEST_READY"
sleep 30 &
wait $!
`)
	r := New(Options{Git: script})
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop test")
	done := make(chan error, 1)
	go func() {
		_, err := r.run(ctx, call{dir: t.TempDir(), args: []string{"wait"}})
		done <- err
	}()
	waitForFileContent(t, ready, 5*time.Second)
	start := time.Now()
	cancel(cause)
	select {
	case err := <-done:
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("run returned after %v, want within 1s", elapsed)
		}
		if !errors.Is(err, cause) {
			t.Errorf("error = %v, want wrapping cause", err)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return within one second after cancel")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("SIGTERM marker missing after return: %v", err)
	}
}

// TestRunContextCancelIgnoresTerm checks that a process and its grandchild
// ignoring SIGTERM are killed within one second of cancellation.
func TestRunContextCancelIgnoresTerm(t *testing.T) {
	pidsFile := filepath.Join(t.TempDir(), "pids")
	t.Setenv("DEVFLOW_TEST_PIDS", pidsFile)
	script := writeFakeGit(t, `#!/bin/sh
trap '' TERM
sh -c 'trap "" TERM; sleep 30' &
printf '%s\n%s\n' "$$" "$!" > "$DEVFLOW_TEST_PIDS"
while :; do sleep 1; done
`)
	r := New(Options{Git: script})
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop test")
	done := make(chan error, 1)
	go func() {
		_, err := r.run(ctx, call{dir: t.TempDir(), args: []string{"wait"}})
		done <- err
	}()
	text := waitForFileContent(t, pidsFile, 5*time.Second)
	var pids []int
	for _, field := range strings.Fields(text) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 0 {
			t.Fatalf("malformed pid %q", field)
		}
		pids = append(pids, pid)
	}
	if len(pids) != 2 {
		t.Fatalf("pids = %v, want two", pids)
	}
	start := time.Now()
	cancel(cause)
	select {
	case err := <-done:
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("run returned after %v, want within 1s", elapsed)
		}
		if !errors.Is(err, cause) {
			t.Errorf("error = %v, want wrapping cause", err)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return within one second after cancel")
	}
	for _, pid := range pids {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("process %d still exists after return: %v", pid, err)
		}
	}
}

// TestRunCancelRealFetchLeavesNoRefLock checks that canceling a real git fetch
// holding a reference lock lets git remove the lock, and a later fetch works.
func TestRunCancelRealFetchLeavesNoRefLock(t *testing.T) {
	_ = sandbox.Setup(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	runGit(t, root, "init", "--bare", "-q", "-b", "main", remote)
	work := filepath.Join(root, "work")
	runGit(t, root, "init", "-q", "-b", "main", work)
	writeTestFile(t, filepath.Join(work, "file.txt"), "one\n")
	runGit(t, work, "add", "file.txt")
	runGit(t, work, "commit", "-q", "-m", "one")
	runGit(t, work, "push", "-q", remote, "main")
	clone := filepath.Join(root, "clone")
	runGit(t, root, "clone", "-q", "file://"+remote, clone)

	writeTestFile(t, filepath.Join(work, "file.txt"), "two\n")
	runGit(t, work, "add", "file.txt")
	runGit(t, work, "commit", "-q", "-m", "two")
	newMain := runGit(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "-q", remote, "main")

	marker := filepath.Join(t.TempDir(), "hook-marker")
	hooks := filepath.Join(t.TempDir(), "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatalf("create hooks dir: %v", err)
	}
	hook := "#!/bin/sh\nif [ \"$1\" = prepared ] && [ ! -f " + shellQuote(marker) + " ]; then\n" +
		"  printf 'prepared\\n' > " + shellQuote(marker) + "\n  sleep 30\nfi\n"
	if err := os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(hook), 0o700); err != nil {
		t.Fatalf("write hook: %v", err)
	}

	// The -c after the runner's fixed core.hooksPath=/dev/null enables a test
	// hook that pauses git while it holds the reference lock.
	args := []string{
		"-c", "core.hooksPath=" + hooks,
		"fetch",
		"--no-tags",
		"--no-recurse-submodules",
		"--no-write-fetch-head",
		"--no-auto-maintenance",
		"--no-write-commit-graph",
		"--no-prune",
		"--refmap=",
		"origin",
		"+refs/heads/main:refs/remotes/origin/main",
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop fetch")
	done := make(chan error, 1)
	go func() {
		_, err := New(Options{}).run(ctx, call{dir: clone, args: args})
		done <- err
	}()
	waitForFileContent(t, marker, 5*time.Second)
	lockPath := filepath.Join(clone, ".git", "refs", "remotes", "origin", "main.lock")
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("ref lock %s not held while hook runs: %v", lockPath, err)
	}
	start := time.Now()
	cancel(cause)
	select {
	case err := <-done:
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("run returned after %v, want within 1s", elapsed)
		}
		if !errors.Is(err, cause) {
			t.Errorf("error = %v, want cause wrapped", err)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return within one second after cancel")
	}
	var locks []string
	if err := filepath.Walk(filepath.Join(clone, ".git"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(info.Name(), ".lock") {
			locks = append(locks, path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk clone git dir: %v", err)
	}
	if len(locks) != 0 {
		t.Errorf("locks left after cancel: %v", locks)
	}
	runGit(t, clone, "fetch", "origin")
	if got := runGit(t, clone, "rev-parse", "refs/remotes/origin/main"); got != newMain {
		t.Errorf("origin/main = %q, want %q", got, newMain)
	}
}

// TestRunTimeout checks that an expired deadline is reported in English as a
// timeout while still matching context.DeadlineExceeded.
func TestRunTimeout(t *testing.T) {
	script := writeFakeGit(t, "#!/bin/sh\nsleep 30\n")
	r := New(Options{Git: script})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := r.run(ctx, call{dir: t.TempDir(), args: []string{"wait"}})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("run returned after %v, want within 1s", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "timed out") || !startsInEnglish(err.Error()) {
		t.Errorf("error = %q, want an English timeout message", err.Error())
	}
}

// TestRunWaitDelaySuccess checks that a successful exit is kept when a
// background child keeps standard error open, and that a non-zero exit still
// returns *ExitError.
func TestRunWaitDelaySuccess(t *testing.T) {
	t.Run("zero exit", func(t *testing.T) {
		script := writeFakeGit(t, "#!/bin/sh\nsleep 2 >/dev/null </dev/null &\nprintf 'ok\\n'\nexit 0\n")
		r := New(Options{Git: script})
		start := time.Now()
		out, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"upload-pack"}})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if string(out) != "ok\n" {
			t.Errorf("stdout = %q, want ok", out)
		}
		if elapsed > 2*time.Second {
			t.Errorf("run took %v, want about one second or less", elapsed)
		}
	})

	t.Run("non-zero exit", func(t *testing.T) {
		script := writeFakeGit(t, "#!/bin/sh\nsleep 2 >/dev/null </dev/null &\nprintf 'boom\\n' >&2\nexit 3\n")
		r := New(Options{Git: script})
		_, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"upload-pack"}})
		var exitErr *ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("error = %v, want *ExitError", err)
		}
		if exitErr.Code != 3 || !strings.Contains(exitErr.Stderr, "boom") {
			t.Errorf("ExitError = %+v, want code 3 with stderr", exitErr)
		}
	})
}

// TestRunNoControllingTerminal checks that git and ssh children are session
// leaders in a new session and cannot open /dev/tty.
func TestRunNoControllingTerminal(t *testing.T) {
	ownSID := ownSession(t)
	report := writeSessionReport()
	checkReport := func(t *testing.T, file string) {
		t.Helper()
		text := waitForFileContent(t, file, 5*time.Second)
		fields := strings.Fields(text)
		if runtime.GOOS == "linux" {
			if len(fields) != 2 {
				t.Fatalf("session report = %q, want pid and sid", text)
			}
			if fields[0] != fields[1] {
				t.Errorf("child pid %s != session %s, want session leader", fields[0], fields[1])
			}
			if fields[1] == ownSID {
				t.Errorf("child session %s equals test session, want a new session", fields[1])
			}
			return
		}
		if len(fields) != 3 {
			t.Fatalf("session report = %q, want pid, pgid and session", text)
		}
		if fields[0] != fields[1] {
			t.Errorf("child pid %s != pgid %s, want process group leader", fields[0], fields[1])
		}
		if fields[2] == ownSID {
			t.Errorf("child session %s equals test session, want a new session", fields[2])
		}
	}

	t.Run("git", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "session")
		t.Setenv("DEVFLOW_TEST_SESSION", file)
		script := writeFakeGit(t, `#!/bin/sh
if ( : </dev/tty ) 2>/dev/null; then
    printf 'has-tty\n' >&2
    exit 1
fi
`+report+`
printf 'ok\n'
`)
		r := New(Options{Git: script})
		out, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"check"}})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if string(out) != "ok\n" {
			t.Errorf("stdout = %q, want ok", out)
		}
		checkReport(t, file)
	})

	t.Run("ssh", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "session")
		t.Setenv("DEVFLOW_TEST_SESSION", file)
		script := writeScript(t, t.TempDir(), "ssh", `#!/bin/sh
if ( : </dev/tty ) 2>/dev/null; then
    printf 'has-tty\n' >&2
    exit 1
fi
`+report+`
printf 'hostname resolved.example.com\n'
`)
		r := New(Options{SSH: script})
		got, err := r.SSHHost(context.Background(), "alias")
		if err != nil {
			t.Fatalf("SSHHost: %v", err)
		}
		if got != "resolved.example.com" {
			t.Errorf("SSHHost = %q, want resolved.example.com", got)
		}
		checkReport(t, file)
	})
}

// TestRunEnvironment checks the environment and arguments passed to git.
func TestRunEnvironment(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/env")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	root := t.TempDir()
	dump := filepath.Join(root, "env.txt")
	argsFile := filepath.Join(root, "args.txt")
	script := "#!/bin/sh\nenv > " + shellQuote(dump) + "\nprintf '%s\\n' \"$@\" > " + shellQuote(argsFile) + "\nexec " + shellQuote(realGit) + " \"$@\"\n"
	wrapper := writeFakeGit(t, script)

	for key, value := range map[string]string{
		"LANGUAGE":                         "fr",
		"LC_ALL":                           "en_US.UTF-8",
		"DISPLAY":                          ":0",
		"SSH_ASKPASS":                      "/bin/true",
		"GIT_DIR":                          "/nonexistent/other.git",
		"GIT_WORK_TREE":                    "/nonexistent/other",
		"GIT_INDEX_FILE":                   "/nonexistent/index",
		"GIT_COMMON_DIR":                   "/nonexistent/other.git",
		"GIT_OBJECT_DIRECTORY":             "/nonexistent/objects",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": "/nonexistent/alternates",
		"GIT_NAMESPACE":                    "bogus",
		"GIT_CONFIG":                       "/nonexistent/config",
		"GIT_CONFIG_COUNT":                 "1",
		"GIT_CONFIG_PARAMETERS":            "'bogus'='x'",
		"GIT_GRAFT_FILE":                   "/nonexistent/grafts",
		"GIT_IMPLICIT_WORK_TREE":           "/nonexistent/wt",
		"GIT_PREFIX":                       "bad/",
		"GIT_REPLACE_REF_BASE":             "refs/replace-bad/",
		"GIT_SHALLOW_FILE":                 "/nonexistent/shallow",
		"GIT_TERMINAL_PROMPT":              "1",
		"GIT_ASKPASS":                      "/bin/true",
		"SSH_ASKPASS_REQUIRE":              "force",
		"GCM_INTERACTIVE":                  "always",
		"GH_PROMPT_DISABLED":               "0",
		"GIT_OPTIONAL_LOCKS":               "1",
		"GIT_NO_REPLACE_OBJECTS":           "0",
		"GIT_NO_LAZY_FETCH":                "0",
	} {
		t.Setenv(key, value)
	}

	r := New(Options{Git: wrapper})
	got, err := r.OriginURL(context.Background(), repo.Path())
	if err != nil {
		t.Fatalf("OriginURL: %v", err)
	}
	if want := "https://github.com/owner/env.git"; got != want {
		t.Fatalf("OriginURL = %q, want %q", got, want)
	}

	envValues := make(map[string][]string)
	data, err := os.ReadFile(dump)
	if err != nil {
		t.Fatalf("read env dump: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		envValues[name] = append(envValues[name], value)
	}

	fixed := map[string]string{
		"LC_ALL":                 "C",
		"GIT_TERMINAL_PROMPT":    "0",
		"GIT_ASKPASS":            "",
		"SSH_ASKPASS":            sshPromptProgram,
		"SSH_ASKPASS_REQUIRE":    "never",
		"GCM_INTERACTIVE":        "never",
		"GH_PROMPT_DISABLED":     "1",
		"GIT_OPTIONAL_LOCKS":     "0",
		"GIT_NO_REPLACE_OBJECTS": "1",
		"GIT_NO_LAZY_FETCH":      "1",
		"GIT_GRAFT_FILE":         "/dev/null/devflow-grafts",
	}
	for name, want := range fixed {
		values := envValues[name]
		if len(values) != 1 || values[0] != want {
			t.Errorf("%s = %q, want exactly [%q]", name, values, want)
		}
	}
	if values := envValues["DISPLAY"]; len(values) != 1 || values[0] != ":0" {
		t.Errorf("DISPLAY = %q, want exactly [\":0\"]", values)
	}
	if promptErr := exec.Command(sshPromptProgram).Run(); promptErr == nil {
		t.Errorf("%s succeeded, want a failing program for SSH_ASKPASS", sshPromptProgram)
	}
	absent := []string{
		"LANGUAGE",
		"GIT_DIR",
		"GIT_WORK_TREE",
		"GIT_INDEX_FILE",
		"GIT_COMMON_DIR",
		"GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_NAMESPACE",
		"GIT_CONFIG",
		"GIT_CONFIG_COUNT",
		"GIT_CONFIG_PARAMETERS",
		"GIT_IMPLICIT_WORK_TREE",
		"GIT_PREFIX",
		"GIT_REPLACE_REF_BASE",
		"GIT_SHALLOW_FILE",
	}
	for _, name := range absent {
		if values, ok := envValues[name]; ok {
			t.Errorf("%s present with %q, want removed", name, values)
		}
	}
	for _, name := range []string{"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"} {
		values := envValues[name]
		want := os.Getenv(name)
		if len(values) != 1 || values[0] != want {
			t.Errorf("%s = %q, want exactly [%q]", name, values, want)
		}
	}

	argData, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read args: %v", err)
	}
	gotArgs := strings.Split(strings.TrimSuffix(string(argData), "\n"), "\n")
	wantArgs := []string{"-C", repo.Path(), "-c", "core.hooksPath=/dev/null", "config", "--get-all", "-z", "remote.origin.url"}
	if strings.Join(gotArgs, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Errorf("args = %q, want %q", gotArgs, wantArgs)
	}
}

// TestRunPerCallEnv checks that per-call environment entries are added and
// replace inherited values of the same name.
func TestRunPerCallEnv(t *testing.T) {
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", "inherited")
	script := writeFakeGit(t, "#!/bin/sh\nprintf '%s|%s\\n' \"$CUSTOM\" \"$GIT_ALTERNATE_OBJECT_DIRECTORIES\"\n")
	r := New(Options{Git: script})

	out, err := r.run(context.Background(), call{
		dir:  t.TempDir(),
		args: []string{"show-env"},
		env:  []string{"CUSTOM=value", "GIT_ALTERNATE_OBJECT_DIRECTORIES=alternate"},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if got, want := string(out), "value|alternate\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

// TestRunStdin checks that stdin is empty by default and that a call can
// provide input.
func TestRunStdin(t *testing.T) {
	script := writeFakeGit(t, `#!/bin/sh
if IFS= read -r line; then
    printf 'data:%s\n' "$line"
else
    printf 'empty\n'
fi
`)
	r := New(Options{Git: script})

	out, err := r.run(context.Background(), call{dir: t.TempDir(), args: []string{"read"}})
	if err != nil {
		t.Fatalf("run with empty stdin: %v", err)
	}
	if got, want := string(out), "empty\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}

	out, err = r.run(context.Background(), call{dir: t.TempDir(), args: []string{"read"}, stdin: []byte("hello\n")})
	if err != nil {
		t.Fatalf("run with stdin: %v", err)
	}
	if got, want := string(out), "data:hello\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}
