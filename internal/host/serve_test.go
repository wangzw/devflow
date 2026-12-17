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
	"time"
	"unicode"
	"unicode/utf8"
)

// TestServeInvalidDataDir checks that a data directory DataDirOf rejects exits 2 and an unusable one exits 1.
func TestServeInvalidDataDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	t.Run("relative data directory", func(t *testing.T) {
		dir := t.TempDir()
		rules := serveTestRules(t, dir)
		configPath := serveTestWriteFile(t, filepath.Join(dir, "config.yaml"),
			fmt.Sprintf("host:\n  data-dir: relative/data\nreconcile:\n  rules: %s\n", strconv.Quote(rules)))
		result := serveTestRun("serve", "--config", configPath)
		serveTestAssertError(t, result, 2, "host.data-dir", "relative/data", "必须是绝对路径或以 ~/ 开头")
		if got := strings.Count(result.stderr, "host.data-dir"); got != 1 {
			t.Errorf("host.data-dir appears %d times in stderr %q, want once", got, result.stderr)
		}
	})

	t.Run("unusable data directory", func(t *testing.T) {
		dir := t.TempDir()
		blocker := serveTestWriteFile(t, filepath.Join(dir, "blocker"), "不是目录")
		dataDir := filepath.Join(blocker, "data")
		rules := serveTestRules(t, dir)
		configPath := serveTestWriteFile(t, filepath.Join(dir, "config.yaml"),
			fmt.Sprintf("host:\n  data-dir: %s\nreconcile:\n  rules: %s\n", strconv.Quote(dataDir), strconv.Quote(rules)))
		result := serveTestRun("serve", "--config", configPath)
		serveTestAssertError(t, result, 1, "数据目录", dataDir)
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
	first, _ := utf8.DecodeRuneInString(result.stderr)
	if !unicode.Is(unicode.Han, first) {
		t.Errorf("stderr %q does not start with Chinese", result.stderr)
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

// TestServeWritesStderrDirectly checks that a startup failure reaches the
// output immediately and the returned error carries only the exit code.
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
		blocker := serveTestWriteFile(t, filepath.Join(dir, "blocker"), "不是目录")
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
		_, _ = fmt.Fprintln(o.Stderr, "启动期间写入的一句话")
		return fake, nil
	}
	run := startSignalsRun(start, StartOptions{Stderr: stderr}, signals)

	select {
	case line := <-lines:
		if line != "启动期间写入的一句话\n" {
			t.Errorf("stderr = %q, want the line written during start", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start 期间写入的话在服务仍在运行时读不到")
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
