package host

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/clock"
)

// TestServeStartupMigratesAndWritesFingerprint checks serve still applies the
// declared migrations and writes the schema fingerprint after startup.
func TestServeStartupMigratesAndWritesFingerprint(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "")
	files := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE serve_items (id INTEGER PRIMARY KEY); INSERT INTO serve_items (id) VALUES (1);",
		)},
	}
	modules := func(Config) []core.Module {
		return migrateTestModules("serve-migration", files, nil)
	}
	stderr := &strings.Builder{}
	o := StartOptions{
		DataDir: dataDir,
		Load: func() (Config, error) {
			c, err := LoadConfig(configPath)
			if err != nil {
				return Config{}, err
			}
			c.Address = "127.0.0.1:0"
			return c, nil
		},
		Clock:   clock.Real(),
		Modules: modules,
		Stderr:  stderr,
	}
	signals := make(chan os.Signal, 1)
	result := make(chan int, 1)
	go func() {
		result <- runUntilStopped(serveStart, o, signals, func(int) {})
	}()
	addr := signalsWaitForLockAddress(t, dataDir, result, stderr)
	signalsWaitForHealthy(t, addr)

	paths := pathsOf(dataDir)
	wantFingerprint := migrateTestFingerprint(t, modules(Config{}))
	dataDirTestCheckFile(t, paths.Fingerprint, 0o600, wantFingerprint+"\n")
	if got := startTestQueryInt(t, paths.Database, "SELECT count(*) FROM serve_items WHERE id = 1"); got != 1 {
		t.Errorf("serve_items rows = %d, want 1", got)
	}
	if backups := migrateTestBackupNames(t, paths.Backups); len(backups) != 0 {
		t.Errorf("fresh serve startup backups = %v, want none", backups)
	}

	signals <- syscall.SIGTERM
	if code := startTestWait(t, result, "serve startup returns"); code != 0 {
		t.Errorf("serve exit code = %d, want 0", code)
	}
	startTestAssertLockFree(t, dataDir)
}

// TestServeInvalidDataDir checks that a data directory DataDirOf rejects exits 2 and an unusable one exits 1.
func TestServeInvalidDataDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	t.Run("relative data directory", func(t *testing.T) {
		dir := t.TempDir()
		rules := serveTestRules(t, dir)
		configPath := serveTestWriteFile(t, filepath.Join(dir, "config.yaml"),
			fmt.Sprintf("host:\n  data-dir: relative/data\nreconcile:\n  rules: %s\n", strconv.Quote(rules)))
		result := serveTestRun("serve", "--config", configPath)
		serveTestAssertError(t, result, 2, "host.data-dir", "relative/data", "must be an absolute path or start with ~/")
		if got := strings.Count(result.stderr, "host.data-dir"); got != 1 {
			t.Errorf("host.data-dir appears %d times in stderr %q, want once", got, result.stderr)
		}
	})

	t.Run("unusable data directory", func(t *testing.T) {
		dir := t.TempDir()
		blocker := serveTestWriteFile(t, filepath.Join(dir, "blocker"), "not a directory")
		dataDir := filepath.Join(blocker, "data")
		rules := serveTestRules(t, dir)
		configPath := serveTestWriteFile(t, filepath.Join(dir, "config.yaml"),
			fmt.Sprintf("host:\n  data-dir: %s\nreconcile:\n  rules: %s\n", strconv.Quote(dataDir), strconv.Quote(rules)))
		result := serveTestRun("serve", "--config", configPath)
		serveTestAssertError(t, result, 1, "data directory", dataDir)
		assertSingleExplanation(t, result.stderr, dataDir)
	})
}

type serveTestResult struct {
	code   int
	stdout string
	stderr string
}

func serveTestRun(args ...string) serveTestResult {
	var stdout, stderr strings.Builder
	code := Main(args, &stdout, &stderr)
	return serveTestResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func serveTestWriteFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create directory for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func serveTestRules(t *testing.T, dir string) string {
	t.Helper()
	return serveTestWriteFile(t, filepath.Join(dir, "rules.yaml"), "version: 1\n")
}

func serveTestAssertError(t *testing.T, result serveTestResult, code int, wants ...string) {
	t.Helper()
	if result.code != code {
		t.Errorf("exit code = %d, want %d; stdout %q; stderr %q", result.code, code, result.stdout, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout = %q, want empty", result.stdout)
	}
	if result.stderr == "" {
		t.Error("stderr is empty, want an error message")
	}
	first := result.stderr[0]
	if first < 0x20 || first > 0x7e {
		t.Errorf("stderr %q does not start with ASCII text", result.stderr)
	}
	if strings.HasPrefix(result.stderr, "Error:") || strings.Contains(result.stderr, "\nError:") {
		t.Errorf("stderr %q carries a raw program error prefix", result.stderr)
	}
	for _, want := range wants {
		if !strings.Contains(result.stderr, want) {
			t.Errorf("stderr %q does not contain %q", result.stderr, want)
		}
	}
}

type serveTestWriterFunc func([]byte) (int, error)

func (f serveTestWriterFunc) Write(p []byte) (int, error) { return f(p) }

// TestServeWritesStderrDirectly checks that a startup failure is written to the
// given stderr writer once and the returned error carries only the exit code.
func TestServeWritesStderrDirectly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	t.Run("invalid data directory", func(t *testing.T) {
		dir := t.TempDir()
		rules := serveTestRules(t, dir)
		configPath := serveTestWriteFile(t, filepath.Join(dir, "config.yaml"),
			fmt.Sprintf("host:\n  data-dir: relative/data\nreconcile:\n  rules: %s\n", strconv.Quote(rules)))
		var stderr strings.Builder
		err := serve(configPath, &stderr)
		if err == nil {
			t.Fatal("serve returned nil error for an invalid data directory")
		}
		code, message := cliFailure(err)
		if code != 2 {
			t.Errorf("exit code = %d, want 2", code)
		}
		if message != "" {
			t.Errorf("returned message = %q, want empty because serve wrote the failure itself", message)
		}
		if got := strings.Count(stderr.String(), "host.data-dir"); got != 1 {
			t.Errorf("host.data-dir appears %d times in stderr %q, want once", got, stderr.String())
		}
	})

	t.Run("startup failure", func(t *testing.T) {
		dir := t.TempDir()
		blocker := serveTestWriteFile(t, filepath.Join(dir, "blocker"), "not a directory")
		dataDir := filepath.Join(blocker, "data")
		rules := serveTestRules(t, dir)
		configPath := serveTestWriteFile(t, filepath.Join(dir, "config.yaml"),
			fmt.Sprintf("host:\n  data-dir: %s\nreconcile:\n  rules: %s\n", strconv.Quote(dataDir), strconv.Quote(rules)))
		var stderr strings.Builder
		err := serve(configPath, &stderr)
		if err == nil {
			t.Fatal("serve returned nil error for an unusable data directory")
		}
		code, message := cliFailure(err)
		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if message != "" {
			t.Errorf("returned message = %q, want empty because serve wrote the failure itself", message)
		}
		assertSingleExplanation(t, stderr.String(), dataDir)
	})
}

// TestServeWritesStderrWhileRunning checks that a line serve's start writes to
// StartOptions.Stderr is readable before the stop signal is sent.
func TestServeWritesStderrWhileRunning(t *testing.T) {
	dir := t.TempDir()
	configPath := serveTestWriteFile(t, filepath.Join(dir, "config.yaml"),
		fmt.Sprintf("host:\n  data-dir: %s\n", strconv.Quote(filepath.Join(dir, "data"))))
	lines := make(chan string, 1)
	stderr := serveTestWriterFunc(func(p []byte) (int, error) {
		select {
		case lines <- string(p):
		default:
		}
		return len(p), nil
	})
	previous := serveStart
	serveStart = func(_ context.Context, o StartOptions) (stopper, error) {
		if _, err := fmt.Fprintln(o.Stderr, "line written during start"); err != nil {
			return nil, err
		}
		return &signalsFakeStopper{}, nil
	}
	t.Cleanup(func() { serveStart = previous })

	result := make(chan error, 1)
	go func() { result <- serve(configPath, stderr) }()

	select {
	case line := <-lines:
		if line != "line written during start\n" {
			t.Errorf("stderr = %q, want the line written during start", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not forward a line written during start while it was running")
	}
	select {
	case err := <-result:
		t.Fatalf("serve returned %v before the stop signal", err)
	default:
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("sending SIGTERM to the test process: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("serve returned %v after SIGTERM, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return after SIGTERM")
	}
}

// TestRunUntilStoppedWritesStderrWhileRunning checks that a line written
// during start can be read while the service is still running.
func TestRunUntilStoppedWritesStderrWhileRunning(t *testing.T) {
	t.Parallel()
	lines := make(chan string, 1)
	stderr := serveTestWriterFunc(func(p []byte) (int, error) {
		lines <- string(p)
		return len(p), nil
	})
	signals := make(chan os.Signal, 1)
	t.Cleanup(func() { close(signals) })
	fake := &signalsFakeStopper{}
	start := func(_ context.Context, o StartOptions) (stopper, error) {
		_, _ = fmt.Fprintln(o.Stderr, "a line written during start")
		return fake, nil
	}
	run := startSignalsRun(start, StartOptions{Stderr: stderr}, signals)

	select {
	case line := <-lines:
		if line != "a line written during start\n" {
			t.Errorf("stderr = %q, want the line written during start", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a line written during start cannot be read while the service is still running")
	}
	select {
	case code := <-run.result:
		t.Fatalf("serveUntilStopped returned %d before the stop signal", code)
	default:
	}
	signals <- syscall.SIGTERM
	if got := run.awaitCode(t); got != 0 {
		t.Errorf("exit code = %d, want 0", got)
	}
	if calls := fake.calls.Load(); calls != 1 {
		t.Errorf("Stop calls = %d, want 1", calls)
	}
}
