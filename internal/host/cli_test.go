package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	competingCLIPortEnv      = "DEVFLOW_TESTKIT_COMPETING_CLI_PORT"
	cliTestStartAttempts     = 5
	cliTestProjectAddTimeout = 10 * time.Second
	cliTestHelperEnv         = "DEVFLOW_HOST_CLI_PROJECT_ADD_HELPER"
	cliTestHelperConfigEnv   = "DEVFLOW_HOST_CLI_PROJECT_ADD_CONFIG"
	cliTestHelperResultEnv   = "DEVFLOW_HOST_CLI_PROJECT_ADD_RESULT"
)

func cliTestCompetingDialError(err error) bool {
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func cliTestOccupyAddress(t *testing.T) string {
	t.Helper()
	for attempt := 1; attempt <= cliTestStartAttempts; attempt++ {
		address := "127.0.0.1:" + strconv.Itoa(testkit.Port(t))
		holder, err := net.Listen("tcp", address)
		if err == nil {
			t.Logf("competing cli listener occupied %s", address)
			cliTestCloseAccepted(t, holder)
			return address
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("competing cli listener on %s: %v", address, err)
			return ""
		}
		if attempt == cliTestStartAttempts {
			t.Fatalf("competing cli listener could not occupy a free port after %d attempts (last %s: %v)",
				cliTestStartAttempts, address, err)
			return ""
		}
		t.Logf("competing cli listener candidate %s is already in use (attempt %d/%d); trying another port",
			address, attempt, cliTestStartAttempts)
	}
	return ""
}

func cliTestUnreachableAddress(t *testing.T, occupy bool) (string, bool) {
	t.Helper()
	if occupy && os.Getenv(competingCLIPortEnv) == "1" {
		return cliTestOccupyAddress(t), false
	}
	address := "127.0.0.1:" + strconv.Itoa(testkit.Port(t))
	conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return address, false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return address, true
	}
	if cliTestCompetingDialError(err) {
		t.Logf("project add address %s could not be checked because a competing listener is present: %v", address, err)
		return address, false
	}
	t.Fatalf("checking project add address %s: %v", address, err)
	return "", false
}

type cliTestResultFile struct {
	Code   int    `json:"code"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// TestCLIProjectAddServiceNotRunningHelper runs one project add command for
// TestCLIProjectAddFailures so a competing listener that never answers can be
// killed at the test timeout and retried on another address.
func TestCLIProjectAddServiceNotRunningHelper(t *testing.T) {
	if os.Getenv(cliTestHelperEnv) != "1" {
		t.Skip("helper test runs only from TestCLIProjectAddFailures")
	}
	result := cliRun("project", "add", "/work/example", "--config", os.Getenv(cliTestHelperConfigEnv))
	data, err := json.Marshal(cliTestResultFile{Code: result.code, Stdout: result.stdout, Stderr: result.stderr})
	if err != nil {
		t.Fatalf("encode project add result: %v", err)
	}
	if err := os.WriteFile(os.Getenv(cliTestHelperResultEnv), data, 0o600); err != nil {
		t.Fatalf("write project add result: %v", err)
	}
}

func cliTestRunProjectAdd(t *testing.T, configPath string, timeout time.Duration) (cliResult, bool) {
	t.Helper()
	resultPath := filepath.Join(t.TempDir(), "result.json")
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0],
		"-test.run=^TestCLIProjectAddServiceNotRunningHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		cliTestHelperEnv+"=1",
		cliTestHelperConfigEnv+"="+configPath,
		cliTestHelperResultEnv+"="+resultPath,
	)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return cliResult{}, true
	}
	if err != nil {
		t.Fatalf("project add helper process failed: %v\n%s", err, out)
		return cliResult{}, false
	}
	data, readErr := os.ReadFile(resultPath)
	if readErr != nil {
		t.Fatalf("read project add result %s: %v\n%s", resultPath, readErr, out)
		return cliResult{}, false
	}
	var file cliTestResultFile
	if unmarshalErr := json.Unmarshal(data, &file); unmarshalErr != nil {
		t.Fatalf("decode project add result %s: %v\n%s", resultPath, unmarshalErr, out)
		return cliResult{}, false
	}
	return cliResult{code: file.Code, stdout: file.Stdout, stderr: file.Stderr}, false
}

func cliTestCompetingServiceFailure(result cliResult, address string) bool {
	if result.code != 1 || result.stdout != "" {
		return false
	}
	if strings.Contains(result.stderr, "is not running") || !strings.Contains(result.stderr, address) {
		return false
	}
	for _, clue := range []string{
		"is not the devflow service",
		"disconnected from ",
		"timed out waiting for a response from ",
		"read the response from ",
		"returned ",
	} {
		if strings.Contains(result.stderr, clue) {
			return true
		}
	}
	return false
}

func cliTestCloseAccepted(t *testing.T, holder net.Listener) {
	t.Helper()
	t.Cleanup(func() { _ = holder.Close() })
	go func() {
		for {
			conn, err := holder.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
}

// TestCLIProjectAddServiceNotRunningWithCompetingListener checks that project
// add still reports a missing service when a competing listener holds the
// first address.
func TestCLIProjectAddServiceNotRunningWithCompetingListener(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCLIProjectAddFailures$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), competingCLIPortEnv+"=1")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("cli child test timed out after %s:\n%s", time.Minute, out)
	}
	if err != nil {
		t.Fatalf("TestCLIProjectAddFailures failed with a competing listener: %v\n%s", err, out)
	}
	for _, want := range []string{"--- PASS: TestCLIProjectAddFailures", "competing cli listener occupied", "retrying on another address"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

type cliResult struct {
	code   int
	stdout string
	stderr string
}

func cliRun(args ...string) cliResult {
	var stdout, stderr strings.Builder
	code := host.Main(args, &stdout, &stderr)
	return cliResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func cliTestWriteFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create directory for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func cliTestRules(t *testing.T, dir string) string {
	t.Helper()
	return cliTestWriteFile(t, filepath.Join(dir, "rules.yaml"), "version: 1\n")
}

func cliTestConfig(t *testing.T, listener string) string {
	t.Helper()
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	rules := cliTestRules(t, dir)
	content := fmt.Sprintf("host:\n  data-dir: %s\nreconcile:\n  rules: %s\n",
		strconv.Quote(dataDir), strconv.Quote(rules))
	if listener != "" {
		content += listener
	}
	return cliTestWriteFile(t, filepath.Join(dir, "config.yaml"), content)
}

func cliTestConfigForAddress(t *testing.T, address string) string {
	t.Helper()
	return cliTestConfig(t, fmt.Sprintf("http:\n  listeners:\n    main: {address: %s, write-timeout: 5m, drain-timeout: 10s}\n", strconv.Quote(address)))
}

func cliTestValidConfig(t *testing.T) string {
	t.Helper()
	return cliTestConfig(t, "")
}

func cliTestInvalidListenerConfig(t *testing.T) string {
	t.Helper()
	return cliTestConfigForAddress(t, "127.0.0.1:0")
}

func cliTestAssertError(t *testing.T, result cliResult, code int, wants ...string) {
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

func cliTestAssertHelp(t *testing.T, result cliResult, wants ...string) {
	t.Helper()
	if result.code != 0 {
		t.Errorf("exit code = %d, want 0; stdout %q; stderr %q", result.code, result.stdout, result.stderr)
	}
	if result.stderr != "" {
		t.Errorf("stderr = %q, want empty", result.stderr)
	}
	for _, want := range wants {
		if !strings.Contains(result.stdout, want) {
			t.Errorf("stdout %q does not contain %q", result.stdout, want)
		}
	}
}

// TestCLIServe checks the serve command's configuration validation, exit
// codes, stream choice, and empty or unknown arguments.
func TestCLIServe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	valid := cliTestValidConfig(t)
	t.Run("invalid listener address", func(t *testing.T) {
		bad := cliTestInvalidListenerConfig(t)
		result := cliRun("serve", "--config", bad)
		cliTestAssertError(t, result, 2, "http.listeners.main.address", "127.0.0.1:0", "port must be an integer from 1 to 65535")
		if got := strings.Count(result.stderr, "configuration file"); got != 1 {
			t.Errorf("configuration error appears %d times in stderr %q, want once", got, result.stderr)
		}
	})

	t.Run("missing configuration file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.yaml")
		result := cliRun("serve", "--config", missing)
		cliTestAssertError(t, result, 2, "configuration file", missing, "does not exist")
	})

	t.Run("empty config flag", func(t *testing.T) {
		for _, args := range [][]string{
			{"serve", "--config="},
			{"serve", "--config", ""},
		} {
			result := cliRun(args...)
			cliTestAssertError(t, result, 2, "--config", "must not be empty")
		}
	})

	t.Run("default config path uses HOME", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		result := cliRun("serve")
		cliTestAssertError(t, result, 2, filepath.Join(home, ".config", "devflow", "config.yaml"))
	})

	t.Run("extra positional argument", func(t *testing.T) {
		result := cliRun("serve", "--config", valid, "extra")
		cliTestAssertError(t, result, 2, "invalid command-line arguments")
		if strings.Contains(result.stderr, "Usage:") {
			t.Errorf("stderr %q prints full usage for a command-line error", result.stderr)
		}
	})

	t.Run("unknown flag", func(t *testing.T) {
		result := cliRun("serve", "--nonesuch")
		cliTestAssertError(t, result, 2, "invalid command-line arguments", "--nonesuch")
		if strings.Contains(result.stderr, "Usage:") {
			t.Errorf("stderr %q prints full usage for a command-line error", result.stderr)
		}
	})

	t.Run("help", func(t *testing.T) {
		result := cliRun("serve", "--help")
		cliTestAssertHelp(t, result, "--config", "FILE")
	})
}

type cliTestProjectRequest struct {
	Method string
	Path   string
	Body   []byte
}

func cliTestProjectServer(t *testing.T, status int, contentType, reply string, requests chan<- cliTestProjectRequest) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if requests != nil {
			requests <- cliTestProjectRequest{Method: r.Method, Path: r.URL.Path, Body: body}
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// TestCLIMigrate checks the migrate command's help, usage validation, exit
// codes, and offline success path.
func TestCLIMigrate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	valid := cliTestValidConfig(t)

	t.Run("invalid train configuration", func(t *testing.T) {
		dir := t.TempDir()
		rules := cliTestRules(t, dir)
		dataDir := filepath.Join(dir, "data")
		configPath := cliTestWriteFile(t, filepath.Join(dir, "config.yaml"),
			fmt.Sprintf("host:\n  data-dir: %s\ntrain:\n  max-targets: 0\nreconcile:\n  rules: %s\n",
				strconv.Quote(dataDir), strconv.Quote(rules)))
		result := cliRun("migrate", "--config", configPath)
		cliTestAssertError(t, result, 2, "train.max-targets", "configuration file")
		if got := strings.Count(result.stderr, "train.max-targets"); got != 1 {
			t.Errorf("train.max-targets appears %d times in stderr %q, want once", got, result.stderr)
		}
	})

	t.Run("missing configuration file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.yaml")
		result := cliRun("migrate", "--config", missing)
		cliTestAssertError(t, result, 2, "configuration file", missing, "does not exist")
	})

	t.Run("empty config flag", func(t *testing.T) {
		for _, args := range [][]string{
			{"migrate", "--config="},
			{"migrate", "--config", ""},
		} {
			result := cliRun(args...)
			cliTestAssertError(t, result, 2, "--config", "must not be empty")
		}
	})

	t.Run("default config path uses HOME", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		result := cliRun("migrate")
		cliTestAssertError(t, result, 2, filepath.Join(home, ".config", "devflow", "config.yaml"))
	})

	t.Run("extra positional argument", func(t *testing.T) {
		result := cliRun("migrate", "--config", valid, "extra")
		cliTestAssertError(t, result, 2, "invalid command-line arguments")
		if strings.Contains(result.stderr, "Usage:") {
			t.Errorf("stderr %q prints full usage for a command-line error", result.stderr)
		}
	})

	t.Run("unknown flag", func(t *testing.T) {
		result := cliRun("migrate", "--nonesuch")
		cliTestAssertError(t, result, 2, "invalid command-line arguments", "--nonesuch")
		if strings.Contains(result.stderr, "Usage:") {
			t.Errorf("stderr %q prints full usage for a command-line error", result.stderr)
		}
	})

	t.Run("help", func(t *testing.T) {
		result := cliRun("migrate", "--help")
		cliTestAssertHelp(t, result, "Usage:", "--config", "FILE", "offline", "backup", "migration", "fingerprint is missing or differs")
		if strings.Contains(result.stdout, "fingerprint differs") {
			t.Errorf("help %q still says backup only happens when fingerprint differs", result.stdout)
		}
	})

	t.Run("success", func(t *testing.T) {
		result := cliRun("migrate", "--config", valid)
		if result.code != 0 || result.stdout != "" || result.stderr != "" {
			t.Fatalf("migrate = code %d, stdout %q, stderr %q; want success with no output", result.code, result.stdout, result.stderr)
		}
	})
}

// TestCLIProjectAddSuccess checks a successful registration, the output line,
// the absolute path, the target omission, and a relative config path.
func TestCLIProjectAddSuccess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Run("relative config path and relative project path with target", func(t *testing.T) {
		requests := make(chan cliTestProjectRequest, 1)
		address := cliTestProjectServer(t, http.StatusOK, "application/json",
			`{"name":"owner/repo","target":"release"}`, requests)
		configPath := cliTestConfigForAddress(t, address)
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatalf("Getwd: %v", err)
		}
		relativeConfig, err := filepath.Rel(cwd, configPath)
		if err != nil {
			t.Fatalf("filepath.Rel: %v", err)
		}
		relativeProject := filepath.Join("relative", "project")
		result := cliRun("project", "add", relativeProject, "--target", "release", "--config", relativeConfig)
		if result.code != 0 {
			t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", result.code, result.stdout, result.stderr)
		}
		if result.stdout != "Registered project owner/repo with target branch release\n" {
			t.Errorf("stdout = %q, want one line with the project name and target branch", result.stdout)
		}
		if result.stderr != "" {
			t.Errorf("stderr = %q, want empty", result.stderr)
		}

		req := <-requests
		if req.Method != http.MethodPost || req.Path != "/api/v1/projects" {
			t.Errorf("request = %s %s, want POST /api/v1/projects", req.Method, req.Path)
		}
		var fields map[string]json.RawMessage
		if unmarshalErr := json.Unmarshal(req.Body, &fields); unmarshalErr != nil {
			t.Fatalf("request body %q is not JSON: %v", req.Body, unmarshalErr)
		}
		var gotPath, gotTarget string
		if unmarshalErr := json.Unmarshal(fields["path"], &gotPath); unmarshalErr != nil {
			t.Fatalf("path field: %v", unmarshalErr)
		}
		if unmarshalErr := json.Unmarshal(fields["target"], &gotTarget); unmarshalErr != nil {
			t.Fatalf("target field: %v", unmarshalErr)
		}
		wantPath, err := filepath.Abs(relativeProject)
		if err != nil {
			t.Fatalf("filepath.Abs: %v", err)
		}
		if gotPath != wantPath {
			t.Errorf("request path = %q, want %q", gotPath, wantPath)
		}
		if gotTarget != "release" {
			t.Errorf("request target = %q, want %q", gotTarget, "release")
		}
	})

	t.Run("without target", func(t *testing.T) {
		requests := make(chan cliTestProjectRequest, 1)
		address := cliTestProjectServer(t, http.StatusOK, "application/json",
			`{"name":"owner/repo","target":"trunk"}`, requests)
		configPath := cliTestConfigForAddress(t, address)
		projectPath := t.TempDir()
		result := cliRun("project", "add", projectPath, "--config", configPath)
		if result.code != 0 {
			t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", result.code, result.stdout, result.stderr)
		}
		if result.stdout != "Registered project owner/repo with target branch trunk\n" {
			t.Errorf("stdout = %q, want the project name and target branch", result.stdout)
		}
		if result.stderr != "" {
			t.Errorf("stderr = %q, want empty", result.stderr)
		}

		req := <-requests
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(req.Body, &fields); err != nil {
			t.Fatalf("request body %q is not JSON: %v", req.Body, err)
		}
		if _, ok := fields["target"]; ok {
			t.Errorf("request body has target field %q, want it omitted", fields["target"])
		}
		var gotPath string
		if err := json.Unmarshal(fields["path"], &gotPath); err != nil {
			t.Fatalf("path field: %v", err)
		}
		if gotPath != projectPath {
			t.Errorf("request path = %q, want %q", gotPath, projectPath)
		}
	})
}

// TestCLIProjectAddFailures checks service rejections, bad replies,
// connection failures, and invalid arguments before a request is made.
func TestCLIProjectAddFailures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Run("service rejects invalid argument with exit code 2", func(t *testing.T) {
		address := cliTestProjectServer(t, http.StatusBadRequest, "application/problem+json",
			`{"type":"urn:devflow:invalid-argument","title":"Bad Request","status":400,"detail":"path is not a git repository"}`, nil)
		configPath := cliTestConfigForAddress(t, address)
		result := cliRun("project", "add", "/work/example", "--config", configPath)
		cliTestAssertError(t, result, 2, "path is not a git repository")
		if got := strings.Count(result.stderr, "path is not a git repository"); got != 1 {
			t.Errorf("detail appears %d times in stderr %q, want once", got, result.stderr)
		}
	})

	t.Run("other coded problem document exits 1", func(t *testing.T) {
		address := cliTestProjectServer(t, http.StatusBadGateway, "application/problem+json",
			`{"type":"urn:devflow:external-unavailable","title":"Bad Gateway","status":502,"detail":"cannot read GitHub"}`, nil)
		configPath := cliTestConfigForAddress(t, address)
		result := cliRun("project", "add", "/work/example", "--config", configPath)
		cliTestAssertError(t, result, 1, "cannot read GitHub")
	})

	t.Run("ordinary 403 problem document exits 1", func(t *testing.T) {
		address := cliTestProjectServer(t, http.StatusForbidden, "application/problem+json",
			`{"type":"about:blank","title":"Forbidden","status":403,"detail":"request has an Origin header"}`, nil)
		configPath := cliTestConfigForAddress(t, address)
		result := cliRun("project", "add", "/work/example", "--config", configPath)
		cliTestAssertError(t, result, 1, "request has an Origin header")
	})

	t.Run("non-devflow reply exits 1", func(t *testing.T) {
		address := cliTestProjectServer(t, http.StatusBadGateway, "text/html", "<html>bad gateway</html>", nil)
		configPath := cliTestConfigForAddress(t, address)
		result := cliRun("project", "add", "/work/example", "--config", configPath)
		cliTestAssertError(t, result, 1, address, "is not the devflow service")
	})

	t.Run("service not running exits 1", func(t *testing.T) {
		address, result := cliTestProjectAddServiceNotRunning(t, cliTestProjectAddTimeout, nil)
		cliTestAssertError(t, result, 1, address, "is not running")
	})

	t.Run("missing path", func(t *testing.T) {
		result := cliRun("project", "add")
		cliTestAssertError(t, result, 2, "missing project path")
	})

	t.Run("empty path", func(t *testing.T) {
		result := cliRun("project", "add", "")
		cliTestAssertError(t, result, 2, "project path must not be empty")
	})

	t.Run("empty target", func(t *testing.T) {
		for _, args := range [][]string{
			{"project", "add", "/work/example", "--target="},
			{"project", "add", "/work/example", "--target", ""},
		} {
			result := cliRun(args...)
			cliTestAssertError(t, result, 2, "--target", "must not be empty")
		}
	})

	t.Run("empty config", func(t *testing.T) {
		result := cliRun("project", "add", "/work/example", "--config=")
		cliTestAssertError(t, result, 2, "--config", "must not be empty")
	})

	t.Run("missing config file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.yaml")
		result := cliRun("project", "add", "/work/example", "--config", missing)
		cliTestAssertError(t, result, 2, missing, "does not exist")
	})

	t.Run("invalid config file", func(t *testing.T) {
		dir := t.TempDir()
		configPath := cliTestWriteFile(t, filepath.Join(dir, "config.yaml"),
			fmt.Sprintf("host:\n  data-dir: %s\n", strconv.Quote(filepath.Join(dir, "data"))))
		result := cliRun("project", "add", "/work/example", "--config", configPath)
		cliTestAssertError(t, result, 2, "reconcile.rules", "missing key")
		if got := strings.Count(result.stderr, "configuration file"); got != 1 {
			t.Errorf("configuration error appears %d times in stderr %q, want once", got, result.stderr)
		}
	})

	t.Run("extra positional argument", func(t *testing.T) {
		configPath := cliTestValidConfig(t)
		result := cliRun("project", "add", "/work/example", "extra", "--config", configPath)
		cliTestAssertError(t, result, 2, "invalid command-line arguments")
		if strings.Contains(result.stderr, "Usage:") {
			t.Errorf("stderr %q prints full usage for a command-line error", result.stderr)
		}
	})

	t.Run("unknown flag", func(t *testing.T) {
		configPath := cliTestValidConfig(t)
		result := cliRun("project", "add", "/work/example", "--nonesuch", "--config", configPath)
		cliTestAssertError(t, result, 2, "invalid command-line arguments", "--nonesuch")
		if strings.Contains(result.stderr, "Usage:") {
			t.Errorf("stderr %q prints full usage for a command-line error", result.stderr)
		}
	})

	t.Run("missing flag value", func(t *testing.T) {
		for _, args := range [][]string{
			{"project", "add", "/work/example", "--target"},
			{"project", "add", "/work/example", "--config"},
		} {
			result := cliRun(args...)
			cliTestAssertError(t, result, 2, "invalid command-line arguments")
			if strings.Contains(result.stderr, "Usage:") {
				t.Errorf("%v stderr %q prints full usage for a command-line error", args, result.stderr)
			}
		}
	})
}

func cliTestProjectAddServiceNotRunning(
	t *testing.T,
	timeout time.Duration,
	beforeConnect func(attempt int, address string),
) (string, cliResult) {
	t.Helper()
	var (
		address string
		result  cliResult
	)
	for attempt := 1; attempt <= cliTestStartAttempts; attempt++ {
		var available bool
		address, available = cliTestUnreachableAddress(t, attempt == 1)
		if !available {
			if attempt == cliTestStartAttempts {
				t.Fatalf("project add address %s is held by a competing listener after %d attempts", address, attempt)
			}
			t.Logf("project add address %s reached a competing listener (attempt %d/%d); retrying on another address",
				address, attempt, cliTestStartAttempts)
			continue
		}
		if beforeConnect != nil {
			beforeConnect(attempt, address)
		}
		configPath := cliTestConfigForAddress(t, address)
		var hung bool
		result, hung = cliTestRunProjectAdd(t, configPath, timeout)
		if hung {
			if attempt == cliTestStartAttempts {
				t.Fatalf("project add address %s reached a competing listener that did not respond after %d attempts", address, attempt)
			}
			t.Logf("project add reached a competing listener at %s (attempt %d/%d); retrying on another address",
				address, attempt, cliTestStartAttempts)
			continue
		}
		expected := strings.Contains(result.stderr, address) && strings.Contains(result.stderr, "is not running")
		if expected || attempt == cliTestStartAttempts || !cliTestCompetingServiceFailure(result, address) {
			break
		}
		t.Logf("project add reached a competing listener at %s (attempt %d/%d); retrying on another address",
			address, attempt, cliTestStartAttempts)
	}
	return address, result
}

func cliTestCompetingHTTPListener(t *testing.T, address string) *atomic.Bool {
	t.Helper()
	ln, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("competing cli HTTP listener on %s: %v", address, err)
	}
	hit := &atomic.Bool{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit.Store(true)
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "<html>not devflow</html>")
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return hit
}

func cliTestCompetingAcceptAndHoldListener(t *testing.T, address string) *atomic.Bool {
	t.Helper()
	ln, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("competing cli holding listener on %s: %v", address, err)
	}
	hit := &atomic.Bool{}
	var mu sync.Mutex
	var conn net.Conn
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		held := conn
		mu.Unlock()
		if held != nil {
			_ = held.Close()
		}
	})
	go func() {
		accepted, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		hit.Store(true)
		mu.Lock()
		conn = accepted
		mu.Unlock()
		_ = ln.Close()
	}()
	return hit
}

// TestCLIProjectAddServiceNotRunningCompetingAfterCheck checks that a competing listener appearing after the precheck is retried on another address.
func TestCLIProjectAddServiceNotRunningCompetingAfterCheck(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	var original string
	var hit *atomic.Bool
	address, result := cliTestProjectAddServiceNotRunning(t, cliTestProjectAddTimeout, func(_ int, candidate string) {
		if hit != nil {
			return
		}
		original = candidate
		hit = cliTestCompetingHTTPListener(t, candidate)
	})
	if hit == nil || !hit.Load() {
		t.Fatalf("competing HTTP listener did not receive the project add request")
	}
	if address == original {
		t.Fatalf("project add stayed on competing address %s instead of retrying another address", address)
	}
	cliTestAssertError(t, result, 1, address, "is not running")
}

// TestCLIProjectAddServiceNotRunningCompetingHangingConnection checks that a listener that accepts a connection, closes its listener and keeps the connection open is retried on another address.
func TestCLIProjectAddServiceNotRunningCompetingHangingConnection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	var original string
	var hit *atomic.Bool
	address, result := cliTestProjectAddServiceNotRunning(t, 5*time.Second, func(_ int, candidate string) {
		if hit != nil {
			return
		}
		original = candidate
		hit = cliTestCompetingAcceptAndHoldListener(t, candidate)
	})
	if hit == nil || !hit.Load() {
		t.Fatalf("competing holding listener did not accept the project add connection")
	}
	if address == original {
		t.Fatalf("project add stayed on competing address %s instead of retrying another address", address)
	}
	cliTestAssertError(t, result, 1, address, "is not running")
}

// TestCLICompetingServiceFailureMatchesCompetingReplies checks the competing-service classifier for each reply clue and unrelated errors.
func TestCLICompetingServiceFailureMatchesCompetingReplies(t *testing.T) {
	const address = "127.0.0.1:12345"
	for _, tc := range []struct {
		name   string
		stderr string
		want   bool
	}{
		{name: "not devflow", stderr: address + " is not the devflow service (bad response)", want: true},
		{name: "disconnected", stderr: "disconnected from " + address + " before receiving a devflow response", want: true},
		{name: "timeout", stderr: "timed out waiting for a response from " + address + " (2m0s)", want: true},
		{name: "read response", stderr: "read the response from " + address + ": unexpected EOF", want: true},
		{name: "returned status", stderr: address + " returned 502; it may not be the devflow service", want: true},
		{name: "refused", stderr: "cannot connect to " + address + ": the devflow service is not running (dial tcp: connection refused)", want: false},
		{name: "wrong address", stderr: "disconnected from 127.0.0.1:1 before receiving a devflow response", want: false},
		{name: "unrelated error", stderr: address + ": configuration file does not exist", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := cliResult{code: 1, stderr: tc.stderr}
			if got := cliTestCompetingServiceFailure(result, address); got != tc.want {
				t.Fatalf("cliTestCompetingServiceFailure(%q) = %v, want %v", tc.stderr, got, tc.want)
			}
		})
	}
	if cliTestCompetingServiceFailure(cliResult{code: 2, stderr: address + " is not the devflow service"}, address) {
		t.Fatalf("cliTestCompetingServiceFailure accepted a non-1 exit code")
	}
	if cliTestCompetingServiceFailure(cliResult{code: 1, stdout: "x", stderr: address + " is not the devflow service"}, address) {
		t.Fatalf("cliTestCompetingServiceFailure accepted non-empty stdout")
	}
}

func cliTestCommandLine(t *testing.T, help, name string) string {
	t.Helper()
	for _, line := range strings.Split(help, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == name {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("help has no line for command %q:\n%s", name, help)
	return ""
}

// TestCLIHelpWithoutUnusedConfig checks that the root and project commands
// describe themselves without offering --config or completion.
func TestCLIHelpWithoutUnusedConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"root", []string{"--help"}},
		{"project", []string{"project", "--help"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := cliRun(tc.args...)
			cliTestAssertHelp(t, result)
			for _, unwanted := range []string{"--config", "LOCATOR", "completion"} {
				if strings.Contains(result.stdout, unwanted) {
					t.Errorf("help %q contains %q", result.stdout, unwanted)
				}
			}
		})
	}

	t.Run("project command line has a description", func(t *testing.T) {
		result := cliRun("--help")
		cliTestAssertHelp(t, result)
		line := cliTestCommandLine(t, result.stdout, "project")
		if len(strings.Fields(line)) < 2 {
			t.Errorf("project line %q has no description", line)
		}
	})
}

// TestCLIConfigFlagOnCommandsWithoutLoading checks that --config is rejected
// where configuration is not loaded.
func TestCLIConfigFlagOnCommandsWithoutLoading(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{
		{"--config", "/tmp/devflow.yaml"},
		{"--config=/tmp/devflow.yaml"},
		{"project", "--config", "/tmp/devflow.yaml"},
		{"project", "--config=/tmp/devflow.yaml"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			result := cliRun(args...)
			cliTestAssertError(t, result, 2, "invalid command-line arguments", "--config")
			if strings.Contains(result.stderr, "No subcommand was given") {
				t.Errorf("stderr %q treats the command as missing instead of rejecting --config", result.stderr)
			}
		})
	}
}

// TestCLIHiddenCompletion checks that the hidden completion request command is
// rejected like the completion command.
func TestCLIHiddenCompletion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{
		{"__complete", ""},
		{"__complete", "project", "--"},
		{"__completeNoDesc", ""},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			result := cliRun(args...)
			cliTestAssertError(t, result, 2, args[0])
			if strings.Contains(result.stderr, ":4") || strings.Contains(result.stderr, "serve\t") {
				t.Errorf("stderr %q prints completion candidates", result.stderr)
			}
		})
	}
}

// TestCLIUsageAndHelp checks missing subcommands, explicit help, unknown
// subcommands, and extra arguments on the root and intermediate commands.
func TestCLIUsageAndHelp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Run("no subcommand", func(t *testing.T) {
		result := cliRun()
		if result.code != 2 {
			t.Errorf("exit code = %d, want 2", result.code)
		}
		if result.stdout != "" {
			t.Errorf("stdout = %q, want empty", result.stdout)
		}
		if !strings.HasPrefix(result.stderr, "No subcommand was given") {
			t.Errorf("stderr = %q, want an error message about the missing subcommand", result.stderr)
		}
		for _, want := range []string{"Usage:", "serve", "migrate", "project", "stats", "version"} {
			if !strings.Contains(result.stderr, want) {
				t.Errorf("stderr %q does not print usage containing %q", result.stderr, want)
			}
		}
	})

	t.Run("project without subcommand", func(t *testing.T) {
		result := cliRun("project")
		if result.code != 2 {
			t.Errorf("exit code = %d, want 2", result.code)
		}
		if result.stdout != "" {
			t.Errorf("stdout = %q, want empty", result.stdout)
		}
		if !strings.HasPrefix(result.stderr, "No subcommand was given") {
			t.Errorf("stderr = %q, want an error message about the missing subcommand", result.stderr)
		}
		if !strings.Contains(result.stderr, "add") {
			t.Errorf("stderr %q does not print the project usage naming add", result.stderr)
		}
	})

	t.Run("help flags and help subcommand", func(t *testing.T) {
		for _, tc := range []struct {
			args  []string
			wants []string
		}{
			{[]string{"--help"}, []string{"Usage:", "serve", "migrate", "project", "stats", "version"}},
			{[]string{"-h"}, []string{"Usage:", "serve"}},
			{[]string{"help"}, []string{"Usage:", "serve", "migrate", "project", "stats", "version"}},
			{[]string{"migrate", "--help"}, []string{"Usage:", "--config", "FILE", "offline", "backup", "fingerprint is missing or differs"}},
			{[]string{"help", "migrate"}, []string{"Usage:", "--config", "FILE", "offline", "backup", "fingerprint is missing or differs"}},
			{[]string{"project", "--help"}, []string{"Usage:", "add"}},
			{[]string{"help", "project"}, []string{"Usage:", "add"}},
			{[]string{"project", "add", "--help"}, []string{"Usage:", "--target", "--config", "PATH"}},
			{[]string{"help", "project", "add"}, []string{"Usage:", "--target", "--config", "PATH"}},
			{[]string{"help", "help"}, []string{"Usage:", "help [command]"}},
			{[]string{"version", "--help"}, []string{"Usage:"}},
		} {
			t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
				cliTestAssertHelp(t, cliRun(tc.args...), tc.wants...)
			})
		}
	})

	t.Run("unknown help target", func(t *testing.T) {
		for _, tc := range []struct {
			args []string
			word string
		}{
			{args: []string{"help", "srve"}, word: "srve"},
			{args: []string{"help", "project", "nonesuch"}, word: "nonesuch"},
		} {
			result := cliRun(tc.args...)
			cliTestAssertError(t, result, 2, tc.word)
		}
	})

	t.Run("completion is an unknown command", func(t *testing.T) {
		for _, args := range [][]string{
			{"completion", "bash"},
			{"completion"},
			{"completion", "--help"},
		} {
			result := cliRun(args...)
			cliTestAssertError(t, result, 2, "completion")
			if strings.Contains(result.stderr, "# bash completion") || strings.Contains(result.stderr, "complete -") {
				t.Errorf("%v stderr contains a completion script: %q", args, result.stderr)
			}
		}
	})

	t.Run("unknown word", func(t *testing.T) {
		for _, args := range [][]string{
			{"nonesuch"},
			{"project", "nonesuch"},
		} {
			result := cliRun(args...)
			cliTestAssertError(t, result, 2, "invalid command-line arguments", "nonesuch")
			if strings.Contains(result.stderr, "Usage:") {
				t.Errorf("stderr %q prints full usage for an unknown subcommand", result.stderr)
			}
		}
	})

	t.Run("unknown root flag", func(t *testing.T) {
		result := cliRun("--nonesuch")
		cliTestAssertError(t, result, 2, "invalid command-line arguments", "--nonesuch")
		if strings.Contains(result.stderr, "Usage:") {
			t.Errorf("stderr %q prints full usage for an unknown flag", result.stderr)
		}
	})
}
