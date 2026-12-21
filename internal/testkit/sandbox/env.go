// Package sandbox provides a real-git test environment with an isolated git
// configuration, a fake gh CLI, read-only clone snapshots, a remote bridge for
// fake GitHub write endpoints, and deterministic repository fixtures.
// Writable repositories allow expected remote and remote-tracking updates while
// still rejecting out-of-scope clone changes.
package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Token is the credential printed by the fake gh; tests use it to check that
// logs, databases, and command lines never contain credentials.
const Token = "devflow-sandbox-token" //nolint:gosec // Test credential printed by the fake gh CLI.

const (
	envAuthorName  = "Devflow Sandbox"
	envAuthorEmail = "sandbox@devflow.invalid"

	envSetupMarker = "DEVFLOW_SANDBOX_SETUP"
	envGHLogName   = "gh-unexpected.log"
)

// Env holds the temporary directories and paths created by Setup.
type Env struct {
	t         testing.TB
	root      string
	bareDir   string
	ghPath    string
	gitPath   string
	repoStore envRepoStore
}

// Setup creates a fake gh CLI and a test-only git configuration in a temporary
// directory and sets the process environment, restoring it when the test ends.
// Call Setup before starting the service so the service stops before Setup
// checks the clones. Setup fails the test when git is not in PATH, when called
// more than once for the same test, or when called from a parallel test.
func Setup(t testing.TB) *Env {
	t.Helper()

	marker := fmt.Sprintf("%d:%s", os.Getpid(), t.Name())
	if os.Getenv(envSetupMarker) == marker {
		t.Fatalf("sandbox.Setup: already called for this test; call it only once")
	}

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("sandbox.Setup: git not found in PATH: %v", err)
	}
	gitPath, err = filepath.Abs(gitPath)
	if err != nil {
		t.Fatalf("sandbox.Setup: resolve git path %s: %v", gitPath, err)
	}

	envSetenv(t, envSetupMarker, marker)

	root := sandboxCanonicalPath(t.TempDir())
	bareDir := filepath.Join(root, "repos")
	binDir := filepath.Join(root, "bin")
	xdgDir := filepath.Join(root, "xdg")
	templateDir := filepath.Join(root, "templates")
	for _, dir := range []string{bareDir, binDir, filepath.Join(xdgDir, "git"), filepath.Join(xdgDir, "go", "telemetry"), templateDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("sandbox.Setup: create %s: %v", dir, err)
		}
	}

	for _, file := range []string{filepath.Join(xdgDir, "git", "ignore"), filepath.Join(xdgDir, "git", "attributes")} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatalf("sandbox.Setup: create %s: %v", file, err)
		}
	}
	if err := os.WriteFile(filepath.Join(xdgDir, "go", "telemetry", "mode"), []byte("off"), 0o600); err != nil {
		t.Fatalf("sandbox.Setup: disable go telemetry: %v", err)
	}

	configFile := filepath.Join(root, "gitconfig")
	if err := os.WriteFile(configFile, []byte(envGitConfigText(bareDir)), 0o600); err != nil {
		t.Fatalf("sandbox.Setup: write %s: %v", configFile, err)
	}

	ghPath := filepath.Join(binDir, "gh")
	ghLog := filepath.Join(root, envGHLogName)
	if err := os.WriteFile(ghPath, []byte(envGHScript(ghLog)), 0o700); err != nil { //nolint:gosec // The fake gh CLI must be executable.
		t.Fatalf("sandbox.Setup: write %s: %v", ghPath, err)
	}

	env := &Env{
		t:       t,
		root:    root,
		bareDir: bareDir,
		ghPath:  ghPath,
		gitPath: gitPath,
	}

	var inherited []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GIT_") {
			inherited = append(inherited, name)
		}
	}
	envUnset(t, inherited...)
	envUnset(t, "http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY")

	if goEnv := envGoEnvFile(); goEnv != "" {
		envSetenv(t, "GOENV", goEnv)
	}
	envSetenv(t, "GIT_CEILING_DIRECTORIES", envCeilingDirectories(root))
	envSetenv(t, "GIT_CONFIG_GLOBAL", configFile)
	envSetenv(t, "GIT_CONFIG_NOSYSTEM", "1")
	envSetenv(t, "GIT_ALLOW_PROTOCOL", "file")
	envSetenv(t, "XDG_CONFIG_HOME", xdgDir)
	envSetenv(t, "GIT_TEMPLATE_DIR", templateDir)
	envSetenv(t, "PATH", envPrependPATH(binDir, os.Getenv("PATH")))

	t.Cleanup(env.cleanup)
	return env
}

// GH returns the path of the fake gh executable.
func (e *Env) GH() string {
	return e.ghPath
}

func (e *Env) cleanup() {
	e.checkUnexpectedGH()
	e.checkClones()
}

func (e *Env) checkUnexpectedGH() {
	data, err := os.ReadFile(filepath.Join(e.root, envGHLogName))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.t.Errorf("sandbox: read %s: %v", envGHLogName, err)
		}
		return
	}
	log := strings.TrimRight(string(data), "\n")
	if log == "" {
		return
	}
	e.t.Errorf("sandbox gh: unexpected calls:\n%s", log)
}

func envSetenv(t testing.TB, key, value string) {
	var panicValue any
	func() {
		defer func() {
			panicValue = recover()
		}()
		t.Setenv(key, value)
	}()
	if panicValue != nil {
		t.Fatalf("sandbox.Setup: cannot use a parallel test: %v", panicValue)
	}
}

func envUnset(t testing.TB, names ...string) {
	t.Helper()
	for _, name := range names {
		value, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("sandbox.Setup: unset %s: %v", name, err)
		}
		t.Cleanup(func() {
			if err := os.Setenv(name, value); err != nil {
				t.Errorf("sandbox.Setup: restore %s: %v", name, err)
			}
		})
	}
}

func envPrependPATH(dir, path string) string {
	if path == "" {
		return dir
	}
	return dir + string(os.PathListSeparator) + path
}

func envGoEnvFile() string {
	if file := os.Getenv("GOENV"); file != "" {
		return file
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "go", "env")
}

func sandboxCanonicalPath(path string) string {
	if path == "" {
		return path
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

func envCeilingDirectories(root string) string {
	candidates := []string{os.TempDir(), filepath.Dir(root)}
	if dir := os.Getenv("GOTMPDIR"); dir != "" {
		candidates = append(candidates, dir)
	}
	seen := make(map[string]bool, len(candidates)*2)
	var dirs []string
	add := func(dir string) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	for _, dir := range candidates {
		abs, err := filepath.Abs(dir)
		if err != nil {
			abs = filepath.Clean(dir)
		} else {
			abs = filepath.Clean(abs)
		}
		add(abs)
		add(sandboxCanonicalPath(abs))
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

func envGitConfigText(bareDir string) string {
	baseURL := "file://" + filepath.ToSlash(bareDir) + "/"
	var b strings.Builder
	fmt.Fprintf(&b, "[user]\n\tname = %s\n\temail = %s\n", strconv.Quote(envAuthorName), strconv.Quote(envAuthorEmail))
	fmt.Fprintf(&b, "[init]\n\tdefaultBranch = main\n")
	fmt.Fprintf(&b, "[url %s]\n", strconv.Quote(baseURL))
	for _, prefix := range []string{
		"https://github.com/",
		"git@github.com:",
		"ssh://git@github.com/",
		"ssh://git@ssh.github.com:443/",
	} {
		fmt.Fprintf(&b, "\tinsteadOf = %s\n", strconv.Quote(prefix))
	}
	return b.String()
}

const envGHScriptTemplate = `#!/bin/sh
token=__TOKEN__
log=__LOG__
orig="$*"
fail() {
    printf 'gh %s\n' "$orig" >> "$log"
    printf 'sandbox gh: unsupported call: %s\n' "$orig" >&2
    exit 2
}
if [ "$#" -eq 0 ] || [ "$1" != "auth" ]; then
    fail
fi
shift
if [ "$#" -eq 0 ]; then
    fail
fi
case "$1" in
    token)
        shift
        while [ "$#" -gt 0 ]; do
            case "$1" in
                --hostname)
                    shift
                    if [ "$#" -eq 0 ] || [ -z "$1" ]; then
                        fail
                    fi
                    shift
                    ;;
                --hostname=*)
                    if [ -z "${1#--hostname=}" ]; then
                        fail
                    fi
                    shift
                    ;;
                *)
                    fail
                    ;;
            esac
        done
        printf '%s\n' "$token"
        ;;
    git-credential)
        shift
        if [ "$#" -ne 1 ]; then
            fail
        fi
        case "$1" in
            get)
                cat >/dev/null
                printf 'username=x-access-token\npassword=%s\n\n' "$token"
                ;;
            store|erase)
                cat >/dev/null
                ;;
            *)
                fail
                ;;
        esac
        ;;
    *)
        fail
        ;;
esac
exit 0
`

func envGHScript(logPath string) string {
	return strings.NewReplacer("__TOKEN__", envShellQuote(Token), "__LOG__", envShellQuote(logPath)).Replace(envGHScriptTemplate)
}

func envShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
