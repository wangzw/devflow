package host_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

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
	t.Run("valid configuration still cannot start the service", func(t *testing.T) {
		result := cliRun("serve", "--config", valid)
		cliTestAssertError(t, result, 1, "this version cannot start the service yet")
		if got := strings.Count(result.stderr, "this version cannot start the service yet"); got != 1 {
			t.Errorf("error line appears %d times in stderr %q, want once", got, result.stderr)
		}
	})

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
		port := testkit.Port(t)
		address := "127.0.0.1:" + strconv.Itoa(port)
		configPath := cliTestConfigForAddress(t, address)
		result := cliRun("project", "add", "/work/example", "--config", configPath)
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
		for _, want := range []string{"Usage:", "serve", "project", "version"} {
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
			{[]string{"--help"}, []string{"Usage:", "serve", "project", "version"}},
			{[]string{"-h"}, []string{"Usage:", "serve"}},
			{[]string{"help"}, []string{"Usage:", "serve", "project", "version"}},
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
