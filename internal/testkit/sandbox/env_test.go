package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

type envRecordedTB struct {
	testing.TB
	mu          sync.Mutex
	failed      bool
	messages    []string
	cleanups    []func()
	setenvPanic any
}

func envNewRecordingTB(tb testing.TB) *envRecordedTB {
	return &envRecordedTB{TB: tb}
}

func (r *envRecordedTB) record(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *envRecordedTB) Error(args ...any) {
	r.record("%s", fmt.Sprint(args...))
}

func (r *envRecordedTB) Errorf(format string, args ...any) {
	r.record(format, args...)
}

func (r *envRecordedTB) Fatal(args ...any) {
	r.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *envRecordedTB) Fatalf(format string, args ...any) {
	r.record(format, args...)
	runtime.Goexit()
}

func (r *envRecordedTB) Fail() {
	r.record("Fail called")
}

func (r *envRecordedTB) FailNow() {
	r.record("FailNow called")
	runtime.Goexit()
}

func (r *envRecordedTB) Cleanup(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cleanups = append(r.cleanups, fn)
}

func (r *envRecordedTB) Setenv(key, value string) {
	if r.setenvPanic != nil {
		panic(r.setenvPanic)
	}
	r.TB.Setenv(key, value)
}

func (r *envRecordedTB) didFail() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *envRecordedTB) failureMessages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.messages...)
}

func (r *envRecordedTB) runCleanups() {
	r.mu.Lock()
	cleanups := append([]func(){}, r.cleanups...)
	r.cleanups = nil
	r.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

func envRunSetup(tb testing.TB) *Env {
	done := make(chan struct{})
	var env *Env
	go func() {
		defer close(done)
		env = Setup(tb)
	}()
	<-done
	return env
}

func envRunCmd(t *testing.T, stdin, name string, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func envRunGit(t *testing.T, dir string, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	cmd.Env = envWithCLocale(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func envWithCLocale(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if name == "LC_ALL" {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "LC_ALL=C")
}

func envMustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, errOut, err := envRunGit(t, dir, args...)
	if err != nil {
		t.Fatalf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, errOut)
	}
	return out
}

func envMustCmd(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, errOut, err := envRunCmd(t, "", name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v: %s", name, strings.Join(args, " "), err, errOut)
	}
	return out
}

func envExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func envWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func envUnsetForTest(t *testing.T, name string) {
	t.Helper()
	value, ok := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatalf("unset %s: %v", name, err)
	}
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(name, value)
		} else {
			_ = os.Unsetenv(name)
		}
	})
}

// TestSetupGitConfigIsolation checks that the test git configuration replaces
// the user's identity, signing, alias, ignore and attribute settings, and sets
// the default branch and an empty template directory.
func TestSetupGitConfigIsolation(t *testing.T) {
	envUnsetForTest(t, "GIT_CONFIG_GLOBAL")

	userHome := t.TempDir()
	userIgnore := filepath.Join(userHome, "ignore")
	userAttrs := filepath.Join(userHome, "attributes")
	envWriteFile(t, userIgnore, "*.ignored\n")
	envWriteFile(t, userAttrs, "*.userattr userattr=set\n")
	envWriteFile(t, filepath.Join(userHome, ".config", "git", "ignore"), "*.xdgignored\n")
	envWriteFile(t, filepath.Join(userHome, ".config", "git", "attributes"), "*.xdgattr xdgattr=set\n")
	envWriteFile(t, filepath.Join(userHome, ".gitconfig"), fmt.Sprintf(`[user]
	name = Real User
	email = real@example.com
	signingKey = DEADBEEF
[commit]
	gpgsign = true
[alias]
	co = checkout
[core]
	excludesFile = %s
	attributesFile = %s
`, filepath.ToSlash(userIgnore), filepath.ToSlash(userAttrs)))

	t.Setenv("HOME", userHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(userHome, ".config"))

	work := t.TempDir()
	if got := strings.TrimSpace(envMustGit(t, work, "config", "--global", "--get", "user.name")); got != "Real User" {
		t.Fatalf("before Setup, user.name = %q, want Real User", got)
	}
	if got := strings.TrimSpace(envMustGit(t, work, "config", "--global", "--get", "alias.co")); got != "checkout" {
		t.Fatalf("before Setup, alias.co = %q, want checkout", got)
	}
	if got := strings.TrimSpace(envMustGit(t, work, "config", "--global", "--get", "commit.gpgsign")); got != "true" {
		t.Fatalf("before Setup, commit.gpgsign = %q, want true", got)
	}

	Setup(t)

	if got := strings.TrimSpace(envMustGit(t, work, "config", "--global", "--get", "user.name")); got != envAuthorName {
		t.Errorf("after Setup, user.name = %q, want %q", got, envAuthorName)
	}
	if got := strings.TrimSpace(envMustGit(t, work, "config", "--global", "--get", "user.email")); got != envAuthorEmail {
		t.Errorf("after Setup, user.email = %q, want %q", got, envAuthorEmail)
	}
	for _, key := range []string{"alias.co", "commit.gpgsign", "user.signingKey", "gc.auto", "maintenance.auto"} {
		out, errOut, err := envRunGit(t, work, "config", "--global", "--get", key)
		if err == nil {
			t.Errorf("global config %s = %q, want absent", key, strings.TrimSpace(out))
		} else if envExitCode(err) != 1 {
			t.Errorf("git config --global --get %s: exit %d: %q", key, envExitCode(err), errOut)
		}
	}
	configList := strings.Split(strings.TrimSpace(envMustGit(t, work, "config", "--global", "--list", "--name-only")), "\n")
	for _, key := range configList {
		switch key {
		case "user.name", "user.email", "init.defaultbranch":
			continue
		}
		if !strings.HasSuffix(key, ".insteadof") {
			t.Errorf("sandbox git config contains unexpected key %q", key)
		}
	}

	repo := t.TempDir()
	envMustGit(t, repo, "init", "-q")
	if got := strings.TrimSpace(envMustGit(t, repo, "symbolic-ref", "--short", "HEAD")); got != "main" {
		t.Errorf("default branch = %q, want main", got)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "hooks")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("git init created hooks from a template: %v", err)
	}

	envWriteFile(t, filepath.Join(repo, "file.txt"), "hello\n")
	envMustGit(t, repo, "add", "file.txt")
	envMustGit(t, repo, "commit", "-q", "-m", "initial")
	if got := strings.TrimSpace(envMustGit(t, repo, "log", "-1", "--format=%an|%ae|%s")); got != envAuthorName+"|"+envAuthorEmail+"|initial" {
		t.Errorf("commit author = %q, want the sandbox identity", got)
	}

	envWriteFile(t, filepath.Join(repo, "secret.ignored"), "x\n")
	envWriteFile(t, filepath.Join(repo, "other.xdgignored"), "x\n")
	for _, path := range []string{"secret.ignored", "other.xdgignored"} {
		out, errOut, err := envRunGit(t, repo, "check-ignore", "-q", path)
		if envExitCode(err) != 1 {
			t.Errorf("git check-ignore %s: exit %d, out %q, err %q; want not ignored", path, envExitCode(err), out, errOut)
		}
	}
	for _, tc := range []struct{ attr, path string }{
		{"userattr", "a.userattr"},
		{"xdgattr", "a.xdgattr"},
	} {
		want := tc.path + ": " + tc.attr + ": unspecified\n"
		if got := envMustGit(t, repo, "check-attr", tc.attr, "--", tc.path); got != want {
			t.Errorf("git check-attr %s %s = %q, want %q", tc.attr, tc.path, got, want)
		}
	}
}

// TestSetupURLRewrites checks that the four GitHub URL forms reach the same
// bare repository, that the configured origin URL stays unchanged, and that
// the rewritten file URL supports shallow clones.
func TestSetupURLRewrites(t *testing.T) {
	env := Setup(t)

	barePath := filepath.Join(env.bareDir, "owner", "repo.git")
	if err := os.MkdirAll(filepath.Dir(barePath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(barePath), err)
	}
	envMustGit(t, env.root, "init", "--bare", "-q", barePath)

	seed := t.TempDir()
	envMustGit(t, seed, "init", "-q")
	envWriteFile(t, filepath.Join(seed, "README.md"), "seed\n")
	envMustGit(t, seed, "add", "README.md")
	envMustGit(t, seed, "commit", "-q", "-m", "initial")
	commit := strings.TrimSpace(envMustGit(t, seed, "rev-parse", "HEAD"))
	envMustGit(t, seed, "push", "-q", barePath, "HEAD:refs/heads/main")

	wantLS := commit + "\trefs/heads/main\n"
	wantURL := "file://" + filepath.ToSlash(barePath)

	urls := []string{
		"https://github.com/owner/repo.git",
		"git@github.com:owner/repo.git",
		"ssh://git@github.com/owner/repo.git",
		"ssh://git@ssh.github.com:443/owner/repo.git",
	}
	for _, url := range urls {
		dir := t.TempDir()
		envMustGit(t, dir, "init", "-q")
		envMustGit(t, dir, "remote", "add", "origin", url)
		if got := strings.TrimSpace(envMustGit(t, dir, "config", "--get", "remote.origin.url")); got != url {
			t.Errorf("remote.origin.url = %q, want %q", got, url)
		}
		if got := strings.TrimSpace(envMustGit(t, dir, "remote", "get-url", "origin")); got != wantURL {
			t.Errorf("rewritten URL for %q = %q, want %q", url, got, wantURL)
		}
		if got := envMustGit(t, dir, "ls-remote", "--heads", "origin"); got != wantLS {
			t.Errorf("ls-remote %q = %q, want %q", url, got, wantLS)
		}
	}

	shallow := filepath.Join(t.TempDir(), "shallow")
	envMustGit(t, t.TempDir(), "clone", "-q", "--depth", "1", "https://github.com/owner/repo.git", shallow)
	if _, err := os.Stat(filepath.Join(shallow, ".git", "shallow")); err != nil {
		t.Errorf("shallow clone from rewritten URL has no .git/shallow: %v", err)
	}

	if got := os.Getenv("GIT_ALLOW_PROTOCOL"); got != "file" {
		t.Errorf("GIT_ALLOW_PROTOCOL = %q, want file", got)
	}
	t.Setenv("GIT_SSH_COMMAND", "false")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	unrewritten := []struct {
		url   string
		proto string
	}{
		{"git@ssh.github.com:owner/repo.git", "ssh"},
		{"https://user@github.com/owner/repo.git", "https"},
		{"ssh://git@github.com:22/owner/repo.git", "ssh"},
		{"http://github.com/owner/repo.git", "http"},
	}
	for _, tc := range unrewritten {
		dir := t.TempDir()
		envMustGit(t, dir, "init", "-q")
		out, errOut, err := envRunGit(t, dir, "ls-remote", tc.url)
		if err == nil {
			t.Errorf("ls-remote %q succeeded with %q; want transport not allowed", tc.url, out)
			continue
		}
		want := "transport '" + tc.proto + "' not allowed"
		if !strings.Contains(errOut, want) {
			t.Errorf("ls-remote %q stderr = %q, want %q", tc.url, errOut, want)
		}
	}
}

// TestEnvRunGitForcesCLocale checks that envRunGit runs git with the C locale.
func TestEnvRunGitForcesCLocale(t *testing.T) {
	bin := t.TempDir()
	script := filepath.Join(bin, "git")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$LC_ALL\"\n"), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("LANGUAGE", "zh")

	out, errOut, err := envRunGit(t, t.TempDir(), "version")
	if err != nil {
		t.Fatalf("envRunGit: %v: %s", err, errOut)
	}
	if got := strings.TrimSpace(out); got != "C" {
		t.Errorf("git LC_ALL = %q, want C", got)
	}
}

// TestSetupIsolatesGitDiscovery checks that git cannot discover a repository
// above the test's temporary directories.
func TestSetupIsolatesGitDiscovery(t *testing.T) {
	tmpdir := filepath.Join(t.TempDir(), "tmpdir")
	if err := os.MkdirAll(tmpdir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tmpdir, err)
	}
	outer := filepath.Dir(tmpdir)
	envMustGit(t, outer, "init", "-q")
	envWriteFile(t, filepath.Join(outer, "outer.txt"), "outer\n")
	envMustGit(t, outer, "add", "outer.txt")
	envMustGit(t, outer, "-c", "user.name=Outer", "-c", "user.email=outer@example.com", "commit", "-q", "-m", "outer")

	t.Run("tmpdir inside repository", func(t *testing.T) {
		t.Setenv("TMPDIR", tmpdir)
		t.Setenv("GOTMPDIR", "")
		env := Setup(t)
		if !strings.HasPrefix(env.root, sandboxCanonicalPath(tmpdir)+string(os.PathSeparator)) {
			t.Fatalf("sandbox root %s is not under TMPDIR %s", env.root, tmpdir)
		}

		plain := t.TempDir()
		out, errOut, err := envRunGit(t, plain, "rev-parse", "--show-toplevel")
		if err == nil {
			t.Errorf("git rev-parse --show-toplevel in %s succeeded with %q, want not a git repository", plain, strings.TrimSpace(out))
		} else if !strings.Contains(errOut, "not a git repository") {
			t.Errorf("git rev-parse --show-toplevel in %s stderr = %q, want not a git repository", plain, errOut)
		}

		repo := t.TempDir()
		envMustGit(t, repo, "init", "-q")
		wantRepo := sandboxCanonicalPath(repo)
		if got := strings.TrimSpace(envMustGit(t, repo, "rev-parse", "--show-toplevel")); got != wantRepo {
			t.Errorf("git rev-parse --show-toplevel in %s = %q, want %s", repo, got, wantRepo)
		}

		failed, messages := snapshotCapture(t, func(tb testing.TB) {
			Take(tb, plain)
		})
		if !failed {
			t.Errorf("Take on %s outside any repository succeeded, want failure", plain)
		} else if joined := strings.Join(messages, "\n"); !strings.Contains(joined, "not a git repository") {
			t.Errorf("Take failure in %s = %q, want not a git repository", plain, joined)
		}
	})
}

// TestSetupCanonicalizesSymlinkedTemporaryDirectory checks that Setup, Repo
// paths, and git output agree when TMPDIR is a symbolic link.
func TestSetupCanonicalizesSymlinkedTemporaryDirectory(t *testing.T) {
	base := sandboxCanonicalPath(t.TempDir())
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", realDir, err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatalf("symlink %s: %v", link, err)
	}
	t.Run("symlinked TMPDIR", func(t *testing.T) {
		t.Setenv("TMPDIR", link)
		t.Setenv("GOTMPDIR", "")

		env := Setup(t)
		if !strings.HasPrefix(env.root, sandboxCanonicalPath(link)+string(os.PathSeparator)) {
			t.Fatalf("sandbox root %s is not under canonical TMPDIR %s", env.root, link)
		}
		if env.root != sandboxCanonicalPath(env.root) {
			t.Errorf("sandbox root %s is not canonical", env.root)
		}
		repo := env.Repo("canonical/repo")
		clone := repo.Path()
		if got := strings.TrimSpace(envMustGit(t, clone, "rev-parse", "--show-toplevel")); got != clone {
			t.Errorf("git rev-parse --show-toplevel = %q, want %q", got, clone)
		}
		wt := repo.Worktree(clone, "feature")
		if got := envMustGit(t, clone, "worktree", "list", "--porcelain"); !strings.Contains(got, "worktree "+wt) {
			t.Errorf("worktree list does not contain %q:\n%s", wt, got)
		}
	})
}

// TestSetupClearsProxyForLocalHTTP checks that Setup clears inherited proxy
// variables so git can reach a local HTTP server once http is allowed.
func TestSetupClearsProxyForLocalHTTP(t *testing.T) {
	const proxy = "http://127.0.0.1:1"
	for _, key := range testProxyEnvVars {
		t.Setenv(key, proxy)
	}
	Setup(t)
	for _, key := range testProxyEnvVars {
		if value, ok := os.LookupEnv(key); ok {
			t.Errorf("%s = %q during the sandbox test, want unset", key, value)
		}
	}

	base := t.TempDir()
	bare := filepath.Join(base, "repo.git")
	envMustGit(t, base, "init", "--bare", "-q", bare)
	seed := t.TempDir()
	envMustGit(t, seed, "init", "-q")
	envWriteFile(t, filepath.Join(seed, "README.md"), "seed\n")
	envMustGit(t, seed, "add", "README.md")
	envMustGit(t, seed, "commit", "-q", "-m", "initial")
	commit := strings.TrimSpace(envMustGit(t, seed, "rev-parse", "HEAD"))
	envMustGit(t, seed, "push", "-q", bare, "HEAD:refs/heads/main")
	envMustGit(t, bare, "update-server-info")

	server := httptest.NewServer(http.FileServer(http.Dir(base)))
	t.Cleanup(server.Close)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file:http")
	url := server.URL + "/repo.git"
	out, errOut, err := envRunGit(t, t.TempDir(), "ls-remote", url)
	if err != nil {
		t.Fatalf("git ls-remote %s: %v: %s", url, err, errOut)
	}
	want := commit + "\trefs/heads/main\n"
	if !strings.Contains(out, want) {
		t.Errorf("git ls-remote %s = %q, want line %q", url, out, want)
	}
}

// TestSetupPreservesGoEnvFile checks that Setup keeps using the Go environment
// file that was effective before it changed XDG_CONFIG_HOME.
func TestSetupPreservesGoEnvFile(t *testing.T) {
	envUnsetForTest(t, "GOENV")
	envUnsetForTest(t, "GOFLAGS")
	configDir := t.TempDir()
	envWriteFile(t, filepath.Join(configDir, "go", "env"), "GOFLAGS=-mod=mod\n")
	t.Setenv("XDG_CONFIG_HOME", configDir)
	t.Setenv("HOME", t.TempDir())

	wantPath := filepath.Join(configDir, "go", "env")
	if got := strings.TrimSpace(envMustCmd(t, "go", "env", "GOENV")); got != wantPath {
		t.Fatalf("before Setup, go env GOENV = %q, want %q", got, wantPath)
	}
	if got := strings.TrimSpace(envMustCmd(t, "go", "env", "GOFLAGS")); got != "-mod=mod" {
		t.Fatalf("before Setup, go env GOFLAGS = %q, want -mod=mod", got)
	}

	env := Setup(t)
	if got := os.Getenv("GOENV"); got != wantPath {
		t.Errorf("after Setup, GOENV = %q, want %q", got, wantPath)
	}
	if got := strings.TrimSpace(envMustCmd(t, "go", "env", "GOFLAGS")); got != "-mod=mod" {
		t.Errorf("after Setup, go env GOFLAGS = %q, want -mod=mod", got)
	}
	mode, err := os.ReadFile(filepath.Join(env.root, "xdg", "go", "telemetry", "mode"))
	if err != nil {
		t.Fatalf("read go telemetry mode: %v", err)
	}
	if got := strings.TrimSpace(string(mode)); got != "off" {
		t.Errorf("go telemetry mode = %q, want off", got)
	}
}

// TestSetupStoresAbsoluteGitPath checks that Setup stores the absolute path of
// the git binary it finds.
func TestSetupStoresAbsoluteGitPath(t *testing.T) {
	work := t.TempDir()
	bin := filepath.Join(work, "relbin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", bin, err)
	}
	script := filepath.Join(bin, "git")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Chdir(work)
	t.Setenv("PATH", "relbin")
	t.Setenv("GODEBUG", "execerrdot=0")

	env := Setup(t)
	want, err := filepath.Abs(script)
	if err != nil {
		t.Fatalf("abs %s: %v", script, err)
	}
	if !filepath.IsAbs(env.gitPath) {
		t.Errorf("gitPath = %q, want an absolute path", env.gitPath)
	}
	if env.gitPath != want {
		t.Errorf("gitPath = %q, want %q", env.gitPath, want)
	}
}

// TestSetupFakeGH checks the fake gh credential commands and that an unexpected
// call exits nonzero and is reported when the test cleans up.
func TestSetupFakeGH(t *testing.T) {
	env := Setup(t)

	info, err := os.Stat(env.GH())
	if err != nil {
		t.Fatalf("stat fake gh: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Errorf("fake gh %s is not executable", env.GH())
	}
	if path := os.Getenv("PATH"); !strings.HasPrefix(path, filepath.Dir(env.GH())+string(os.PathListSeparator)) {
		t.Errorf("PATH = %q, want fake gh directory first", path)
	}

	t.Run("auth token", func(t *testing.T) {
		for _, args := range [][]string{
			{"auth", "token"},
			{"auth", "token", "--hostname", "github.com"},
			{"auth", "token", "--hostname=github.com"},
		} {
			out, errOut, err := envRunCmd(t, "", env.GH(), args...)
			if err != nil {
				t.Errorf("gh %v: %v: %s", args, err, errOut)
				continue
			}
			if out != Token+"\n" {
				t.Errorf("gh %v stdout = %q, want %q", args, out, Token+"\n")
			}
			if errOut != "" {
				t.Errorf("gh %v stderr = %q, want empty", args, errOut)
			}
		}
	})

	t.Run("git-credential get", func(t *testing.T) {
		request := "protocol=https\nhost=github.com\n\n"
		want := "username=x-access-token\npassword=" + Token + "\n\n"
		out, errOut, err := envRunCmd(t, request, env.GH(), "auth", "git-credential", "get")
		if err != nil {
			t.Fatalf("gh auth git-credential get: %v: %s", err, errOut)
		}
		if out != want {
			t.Errorf("gh auth git-credential get stdout = %q, want %q", out, want)
		}
		if errOut != "" {
			t.Errorf("gh auth git-credential get stderr = %q, want empty", errOut)
		}
	})

	t.Run("git-credential store and erase", func(t *testing.T) {
		stdin := "protocol=https\nhost=github.com\nusername=x-access-token\npassword=" + Token + "\n\n"
		for _, op := range []string{"store", "erase"} {
			out, errOut, err := envRunCmd(t, stdin, env.GH(), "auth", "git-credential", op)
			if err != nil {
				t.Errorf("gh auth git-credential %s: %v: %s", op, err, errOut)
				continue
			}
			if out != "" {
				t.Errorf("gh auth git-credential %s stdout = %q, want empty", op, out)
			}
			if errOut != "" {
				t.Errorf("gh auth git-credential %s stderr = %q, want empty", op, errOut)
			}
		}
	})

	t.Run("unexpected call fails at cleanup", func(t *testing.T) {
		obs := envNewRecordingTB(t)
		observed := envRunSetup(obs)
		if observed == nil || obs.didFail() {
			t.Fatalf("Setup failed: %v", obs.failureMessages())
		}
		unexpected := [][]string{
			{"api", "user"},
			{"pr", "create", "--title", "hello world"},
			{"auth", "git-credential", "get", "--hostname", "github.com"},
			{"auth", "git-credential", "--hostname", "github.com", "get"},
			{"auth", "git-credential", "store", "--force"},
			{"auth", "git-credential", "erase", "-h"},
		}
		for _, args := range unexpected {
			out, errOut, err := envRunCmd(t, "protocol=https\nhost=github.com\n\n", observed.GH(), args...)
			if err == nil {
				t.Fatalf("unexpected gh %v succeeded with %q", args, out)
			}
			if envExitCode(err) == 0 {
				t.Errorf("gh %v exit %d, stderr %q", args, envExitCode(err), errOut)
			}
			if out != "" {
				t.Errorf("gh %v stdout = %q, want empty", args, out)
			}
			if !strings.Contains(errOut, "unsupported call") {
				t.Errorf("gh %v stderr = %q, want unsupported call", args, errOut)
			}
		}
		obs.runCleanups()
		if !obs.didFail() {
			t.Fatalf("cleanup did not report the unexpected gh calls")
		}
		joined := strings.Join(obs.failureMessages(), "\n")
		for _, args := range unexpected {
			want := "gh " + strings.Join(args, " ")
			if !strings.Contains(joined, want) {
				t.Errorf("cleanup report %q does not list %q", joined, want)
			}
		}
	})
}

// TestSetupRequiresGit checks that Setup fails the test instead of skipping
// when git is absent from PATH.
func TestSetupRequiresGit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	obs := envNewRecordingTB(t)
	env := envRunSetup(obs)
	if env != nil {
		t.Errorf("Setup returned an Env without git")
	}
	if !obs.didFail() {
		t.Fatalf("Setup did not fail when git is not in PATH")
	}
	joined := strings.Join(obs.failureMessages(), "\n")
	if !strings.Contains(joined, "git") || !strings.Contains(joined, "PATH") {
		t.Errorf("Setup failure %q does not mention git not found in PATH", joined)
	}
	obs.runCleanups()
}

// TestSetupCalledTwiceFails checks that a second Setup call in the same test
// fails with a message explaining why.
func TestSetupCalledTwiceFails(t *testing.T) {
	t.Run("second call", func(t *testing.T) {
		first := envNewRecordingTB(t)
		firstEnv := envRunSetup(first)
		if firstEnv == nil || first.didFail() {
			t.Fatalf("first Setup failed: %v", first.failureMessages())
		}

		second := envNewRecordingTB(t)
		secondEnv := envRunSetup(second)
		if secondEnv != nil {
			t.Errorf("second Setup returned an Env")
		}
		if !second.didFail() {
			t.Fatalf("second Setup did not fail")
		}
		joined := strings.Join(second.failureMessages(), "\n")
		if !strings.Contains(joined, "once") {
			t.Errorf("second Setup failure %q does not say Setup may be called only once", joined)
		}

		first.runCleanups()
		if first.didFail() {
			t.Errorf("first Setup cleanup failed: %v", first.failureMessages())
		}
	})
}

// TestSetupParallelMisuseFails checks that Setup reports a failure when
// t.Setenv rejects the call because the test is parallel.
func TestSetupParallelMisuseFails(t *testing.T) {
	obs := envNewRecordingTB(t)
	obs.setenvPanic = "testing: test using t.Setenv, t.Chdir, or cryptotest.SetGlobalRandom can not use t.Parallel"

	env := envRunSetup(obs)
	if env != nil {
		t.Errorf("Setup returned an Env after t.Setenv panicked")
	}
	if !obs.didFail() {
		t.Fatalf("Setup did not report the parallel misuse")
	}
	joined := strings.Join(obs.failureMessages(), "\n")
	if !strings.Contains(joined, "parallel") {
		t.Errorf("Setup failure %q does not mention parallel", joined)
	}
}

type envValue struct {
	value string
	set   bool
}

func envSnapshot(keys []string) map[string]envValue {
	snap := make(map[string]envValue, len(keys))
	for _, key := range keys {
		value, ok := os.LookupEnv(key)
		snap[key] = envValue{value: value, set: ok}
	}
	return snap
}

// testInheritedGitEnvVars lists the git variables that Setup must clear. The
// list is written out here independently of the implementation.
var testInheritedGitEnvVars = []string{
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_COMMON_DIR",
	"GIT_INDEX_FILE",
	"GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_SHALLOW_FILE",
	"GIT_GRAFT_FILE",
	"GIT_REPLACE_REF_BASE",
	"GIT_NAMESPACE",
	"GIT_CONFIG",
	"GIT_CONFIG_COUNT",
	"GIT_CONFIG_PARAMETERS",
	"GIT_CONFIG_KEY_0",
	"GIT_CONFIG_VALUE_0",
	"GIT_CONFIG_KEY_1",
	"GIT_CONFIG_VALUE_1",
	"GIT_CONFIG_SYSTEM",
	"GIT_ATTR_SOURCE",
	"GIT_PREFIX",
	"GIT_AUTHOR_NAME",
	"GIT_AUTHOR_EMAIL",
	"GIT_AUTHOR_DATE",
	"GIT_COMMITTER_NAME",
	"GIT_COMMITTER_EMAIL",
	"GIT_COMMITTER_DATE",
	"GIT_DEFAULT_HASH",
	"GIT_SSH",
	"GIT_SSH_COMMAND",
	"GIT_SSH_VARIANT",
	"GIT_OPTIONAL_LOCKS",
	"GIT_TERMINAL_PROMPT",
	"GIT_ASKPASS",
	"GIT_EXEC_PATH",
	"GIT_FLUSH",
	"GIT_ALLOW_PROTOCOL",
	"GIT_CUSTOM_THING",
}

// testProxyEnvVars lists the proxy variables that Setup must clear. The list is
// written out here independently of the implementation.
var testProxyEnvVars = []string{
	"http_proxy",
	"HTTP_PROXY",
	"https_proxy",
	"HTTPS_PROXY",
	"all_proxy",
	"ALL_PROXY",
}

// TestSetupRestoresEnvironment checks that Setup clears every GIT_* variable
// it did not set, clears proxy variables, sets the sandbox ones, and restores
// the environment when the test's cleanup runs.
func TestSetupRestoresEnvironment(t *testing.T) {
	keys := append([]string{"PATH", "HOME", "XDG_CONFIG_HOME", "GOENV", envSetupMarker}, testInheritedGitEnvVars...)
	keys = append(append(keys, "GIT_CEILING_DIRECTORIES"), testProxyEnvVars...)
	saved := envSnapshot(keys)
	t.Cleanup(func() {
		for _, key := range keys {
			s := saved[key]
			if s.set {
				if err := os.Setenv(key, s.value); err != nil {
					t.Errorf("restore %s: %v", key, err)
				}
			} else if err := os.Unsetenv(key); err != nil {
				t.Errorf("restore %s: %v", key, err)
			}
		}
	})

	sandboxOwned := map[string]string{
		"GIT_CONFIG_GLOBAL":   "/sentinel/global-config",
		"GIT_CONFIG_NOSYSTEM": "0",
		"GIT_TEMPLATE_DIR":    "/sentinel/template-dir",
		"GIT_ALLOW_PROTOCOL":  "https",
	}
	for _, key := range testInheritedGitEnvVars {
		value := "sentinel-" + key
		if fixed, ok := sandboxOwned[key]; ok {
			value = fixed
		}
		if err := os.Setenv(key, value); err != nil {
			t.Fatalf("set %s: %v", key, err)
		}
	}
	for key, value := range map[string]string{
		"XDG_CONFIG_HOME":         "/sentinel/xdg-config",
		"GIT_CEILING_DIRECTORIES": "/sentinel/git-ceiling",
	} {
		if err := os.Setenv(key, value); err != nil {
			t.Fatalf("set %s: %v", key, err)
		}
	}
	for _, key := range testProxyEnvVars {
		if err := os.Setenv(key, "sentinel-"+key); err != nil {
			t.Fatalf("set %s: %v", key, err)
		}
	}
	if err := os.Unsetenv("GOENV"); err != nil {
		t.Fatalf("unset GOENV: %v", err)
	}
	if err := os.Unsetenv(envSetupMarker); err != nil {
		t.Fatalf("unset %s: %v", envSetupMarker, err)
	}

	before := envSnapshot(keys)
	pathBefore := before["PATH"]
	homeBefore := before["HOME"]

	t.Run("setup and cleanup", func(t *testing.T) {
		env := Setup(t)
		for _, key := range testInheritedGitEnvVars {
			switch key {
			case "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_TEMPLATE_DIR", "GIT_ALLOW_PROTOCOL":
				continue
			}
			if value, ok := os.LookupEnv(key); ok {
				t.Errorf("%s = %q during the sandbox test, want unset", key, value)
			}
		}
		if got := os.Getenv("GIT_CONFIG_NOSYSTEM"); got != "1" {
			t.Errorf("GIT_CONFIG_NOSYSTEM = %q, want 1", got)
		}
		if got := os.Getenv("GIT_ALLOW_PROTOCOL"); got != "file" {
			t.Errorf("GIT_ALLOW_PROTOCOL = %q, want file", got)
		}
		for _, key := range testProxyEnvVars {
			if value, ok := os.LookupEnv(key); ok {
				t.Errorf("%s = %q during the sandbox test, want unset", key, value)
			}
		}
		if got, want := os.Getenv("GOENV"), filepath.Join("/sentinel/xdg-config", "go", "env"); got != want {
			t.Errorf("GOENV = %q, want %q", got, want)
		}
		ceiling := os.Getenv("GIT_CEILING_DIRECTORIES")
		if ceiling == "" || ceiling == "/sentinel/git-ceiling" {
			t.Errorf("GIT_CEILING_DIRECTORIES = %q, want directories covering the sandbox temporary directories", ceiling)
		} else {
			parts := strings.Split(ceiling, string(os.PathListSeparator))
			for _, want := range []string{filepath.Clean(os.TempDir()), filepath.Clean(filepath.Dir(env.root))} {
				found := false
				for _, part := range parts {
					if filepath.Clean(part) == want {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("GIT_CEILING_DIRECTORIES = %q, want it to include %s", ceiling, want)
				}
			}
		}
		for key, sentinel := range map[string]string{
			"XDG_CONFIG_HOME":  "/sentinel/xdg-config",
			"GIT_TEMPLATE_DIR": "/sentinel/template-dir",
		} {
			got := os.Getenv(key)
			if got == "" || got == sentinel {
				t.Errorf("%s = %q, want a path under the sandbox directory", key, got)
			} else if !strings.HasPrefix(got, env.root) {
				t.Errorf("%s = %q, want a path under %s", key, got, env.root)
			}
		}
		configFile := os.Getenv("GIT_CONFIG_GLOBAL")
		if configFile == "" || configFile == "/sentinel/global-config" {
			t.Errorf("GIT_CONFIG_GLOBAL = %q, want the sandbox config file", configFile)
		} else if !strings.HasPrefix(configFile, env.root) {
			t.Errorf("GIT_CONFIG_GLOBAL = %q, want a file under %s", configFile, env.root)
		}
		if got := os.Getenv(envSetupMarker); got == "" {
			t.Errorf("%s is empty during the sandbox test", envSetupMarker)
		}
		ghDir := filepath.Dir(env.GH())
		if !strings.HasPrefix(os.Getenv("PATH"), ghDir+string(os.PathListSeparator)) {
			t.Errorf("PATH = %q, want the fake gh directory first", os.Getenv("PATH"))
		}
		if pathBefore.set && os.Getenv("PATH") != ghDir+string(os.PathListSeparator)+pathBefore.value {
			t.Errorf("PATH = %q, want fake gh directory prepended to %q", os.Getenv("PATH"), pathBefore.value)
		}
		if got := os.Getenv("HOME"); got != homeBefore.value {
			t.Errorf("HOME = %q during the test, want %q unchanged", got, homeBefore.value)
		}

		work := t.TempDir()
		envMustGit(t, work, "init", "-q")
		if got := strings.TrimSpace(envMustGit(t, work, "rev-parse", "--show-object-format")); got != "sha1" {
			t.Errorf("object format = %q, want sha1 without inherited GIT_DEFAULT_HASH", got)
		}
		envWriteFile(t, filepath.Join(work, "f.txt"), "hello\n")
		envMustGit(t, work, "add", "f.txt")
		envMustGit(t, work, "commit", "-q", "-m", "check")
		if got := strings.TrimSpace(envMustGit(t, work, "log", "-1", "--format=%an|%ae")); got != envAuthorName+"|"+envAuthorEmail {
			t.Errorf("commit author = %q, want the sandbox identity without inherited GIT_AUTHOR_*", got)
		}
	})

	after := envSnapshot(keys)
	for _, key := range keys {
		if before[key] != after[key] {
			t.Errorf("%s after the test = %+v, want %+v", key, after[key], before[key])
		}
	}
}
