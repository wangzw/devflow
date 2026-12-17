package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create script dir: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatalf("write script %s: %v", path, err)
	}
	return path
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmdArgs := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", cmdArgs...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

type httpRemote struct {
	server     *httptest.Server
	mainCommit string
	heads      map[string]string
}

func newHTTPRemote(t *testing.T, user, pass string) httpRemote {
	t.Helper()
	t.Setenv("no_proxy", "127.0.0.1,localhost")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	root := t.TempDir()
	bare := filepath.Join(root, "repo.git")
	runGit(t, root, "init", "--bare", "-q", "-b", "main", bare)

	work := filepath.Join(t.TempDir(), "work")
	runGit(t, filepath.Dir(work), "init", "-q", "-b", "main", work)
	writeTestFile(t, filepath.Join(work, "README.md"), "one\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-q", "-m", "commit 1")
	runGit(t, work, "push", "-q", bare, "main")

	runGit(t, work, "checkout", "-q", "-b", "feature/x")
	writeTestFile(t, filepath.Join(work, "branch.txt"), "branch\n")
	runGit(t, work, "add", "branch.txt")
	runGit(t, work, "commit", "-q", "-m", "branch commit")
	branchCommit := runGit(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "-q", bare, "feature/x")

	runGit(t, work, "checkout", "-q", "main")
	writeTestFile(t, filepath.Join(work, "main.txt"), "main\n")
	runGit(t, work, "add", "main.txt")
	runGit(t, work, "commit", "-q", "-m", "main commit")
	mainCommit := runGit(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "-q", bare, "main")

	execOut, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execOut)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Fatalf("git-http-backend not found at %s: %v", backend, err)
	}
	handler := &cgi.Handler{
		Path: backend,
		Env: []string{
			"GIT_PROJECT_ROOT=" + root,
			"GIT_HTTP_EXPORT_ALL=1",
			"REMOTE_USER=" + user,
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + os.Getenv("HOME"),
			"GIT_CONFIG_GLOBAL=" + os.Getenv("GIT_CONFIG_GLOBAL"),
			"GIT_CONFIG_NOSYSTEM=" + os.Getenv("GIT_CONFIG_NOSYSTEM"),
			"GIT_ALLOW_PROTOCOL=" + os.Getenv("GIT_ALLOW_PROTOCOL"),
			"GIT_TERMINAL_PROMPT=0",
			"LC_ALL=C",
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPass, ok := r.BasicAuth()
		if !ok || gotUser != user || gotPass != pass {
			w.Header().Set("WWW-Authenticate", `Basic realm="devflow"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return httpRemote{
		server:     server,
		mainCommit: mainCommit,
		heads: map[string]string{
			"main":      mainCommit,
			"feature/x": branchCommit,
		},
	}
}

func setOrigin(t *testing.T, repo *sandbox.Repo, clone, origin string) {
	t.Helper()
	if _, err := repo.Git(clone, "remote", "set-url", "origin", origin); err != nil {
		t.Fatalf("set origin to %s: %v", origin, err)
	}
}

func copyFakeGH(t *testing.T, src string) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read fake gh: %v", err)
	}
	path := filepath.Join(t.TempDir(), "test bin", "gh")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create fake gh dir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	return path
}

func writeGitWrapper(t *testing.T, argsFile string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(argsFile) + "\nexec " + shellQuote(realGit) + " \"$@\"\n"
	return writeScript(t, t.TempDir(), "git-wrapper", body)
}

func writeGHHelper(t *testing.T, marker, password string) string {
	t.Helper()
	body := `#!/bin/sh
printf '%s\n' "$*" >> ` + shellQuote(marker) + `
case "$3" in
  get)
    cat >/dev/null
    printf 'username=x-access-token\npassword=%s\n\n' ` + shellQuote(password) + `
    ;;
  *)
    cat >/dev/null
    ;;
esac
exit 0
`
	return writeScript(t, t.TempDir(), "gh", body)
}

func writeSilentGH(t *testing.T, marker string) string {
	t.Helper()
	body := `#!/bin/sh
printf '%s\n' "$*" >> ` + shellQuote(marker) + `
cat >/dev/null
exit 0
`
	return writeScript(t, t.TempDir(), "gh", body)
}

func assertRefs(t *testing.T, got []Ref, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("got %d refs, want %d: %+v", len(got), len(want), got)
	}
	seen := make(map[string]bool, len(got))
	for _, ref := range got {
		if strings.HasPrefix(ref.Name, "refs/") {
			t.Errorf("ref name = %q, want without refs/heads/ prefix", ref.Name)
		}
		if seen[ref.Name] {
			t.Errorf("duplicate ref %q", ref.Name)
		}
		seen[ref.Name] = true
		if ref.Commit != want[ref.Name] {
			t.Errorf("ref %q = %q, want %q", ref.Name, ref.Commit, want[ref.Name])
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("missing ref %q", name)
		}
	}
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func nonEmptyLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestRemoteHeads checks that RemoteHeads lists all remote branches without
// refs/heads/ prefixes.
func TestRemoteHeads(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/remote-heads")
	clone := repo.Path()

	if _, err := repo.Git(clone, "checkout", "-q", "-b", "feature/branch"); err != nil {
		t.Fatalf("create branch: %v", err)
	}
	repo.Commit(clone, map[string]string{"branch.txt": "branch\n"})
	repo.Push(clone, "feature/branch")
	if _, err := repo.Git(clone, "checkout", "-q", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}

	refs, err := New(Options{}).RemoteHeads(context.Background(), clone)
	if err != nil {
		t.Fatalf("RemoteHeads: %v", err)
	}
	assertRefs(t, refs, repo.RemoteHeads())
}

// TestRemoteHeadsBreak checks that RemoteHeads returns *ExitError while the
// remote is unreachable.
func TestRemoteHeadsBreak(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/remote-break")
	clone := repo.Path()
	repo.Break()
	defer repo.Break()

	_, err := New(Options{}).RemoteHeads(context.Background(), clone)
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("RemoteHeads error = %v, want *ExitError", err)
	}
	if !startsInEnglish(err.Error()) {
		t.Errorf("RemoteHeads error = %q, want an English start", err.Error())
	}
}

// TestFetchTarget checks that FetchTarget updates only the target
// remote-tracking ref and obeys all fetch restrictions.
func TestFetchTarget(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/fetch-target")
	clone := repo.Path()

	initialOut, initialErr := repo.Git(clone, "rev-parse", "refs/heads/main")
	if initialErr != nil {
		t.Fatalf("read initial main: %v", initialErr)
	}
	initialMain := strings.TrimSpace(initialOut)

	otherClone := repo.Clone("other-clone")
	if _, err := repo.Git(otherClone, "tag", "new-tag"); err != nil {
		t.Fatalf("tag: %v", err)
	}
	if _, err := repo.Git(otherClone, "push", "-q", "origin", "refs/tags/new-tag"); err != nil {
		t.Fatalf("push tag: %v", err)
	}
	if _, err := repo.Git(otherClone, "checkout", "-q", "-b", "other"); err != nil {
		t.Fatalf("create other branch: %v", err)
	}
	repo.Commit(otherClone, map[string]string{"other.txt": "other\n"})
	repo.Push(otherClone, "other")
	if _, err := repo.Git(otherClone, "checkout", "-q", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}
	newMain := repo.Commit(otherClone, map[string]string{"main.txt": "main\n"})
	repo.Push(otherClone, "main")

	bundleFile := filepath.Join(t.TempDir(), "bundle.bundle")
	if _, err := repo.Git(otherClone, "branch", "bundle-extra", initialMain); err != nil {
		t.Fatalf("create bundle branch: %v", err)
	}
	if _, err := repo.Git(otherClone, "bundle", "create", bundleFile, "--branches"); err != nil {
		t.Fatalf("create bundle: %v", err)
	}
	bundleURI := "file://" + filepath.ToSlash(bundleFile)

	for _, kv := range [][2]string{
		{"fetch.prune", "true"},
		{"fetch.writeCommitGraph", "true"},
		{"fetch.bundleURI", bundleURI},
	} {
		if _, err := repo.Git(clone, "config", kv[0], kv[1]); err != nil {
			t.Fatalf("config %s: %v", kv[0], err)
		}
	}
	if _, err := repo.Git(clone, "config", "--replace-all", "remote.origin.fetch",
		"+refs/heads/main:refs/remotes/origin/extra"); err != nil {
		t.Fatalf("config remote.origin.fetch: %v", err)
	}
	if _, err := repo.Git(clone, "update-ref", "-d", "refs/remotes/origin/HEAD"); err != nil {
		t.Fatalf("delete origin/HEAD: %v", err)
	}
	refsBefore := refsSnapshot(t, repo, clone)

	hookMarker := filepath.Join(t.TempDir(), "hook-ran")
	repo.Edit(clone, func() {
		hooksDir := filepath.Join(clone, ".git", "hooks")
		if err := os.MkdirAll(hooksDir, 0o700); err != nil {
			t.Fatalf("create hooks dir: %v", err)
		}
		hook := "#!/bin/sh\nprintf 'ran\\n' >> " + shellQuote(hookMarker) + "\n"
		if err := os.WriteFile(filepath.Join(hooksDir, "reference-transaction"), []byte(hook), 0o700); err != nil {
			t.Fatalf("write hook: %v", err)
		}
	})

	r := New(Options{})
	ctx := context.Background()
	if err := r.FetchTarget(ctx, clone, "main"); err != nil {
		t.Fatalf("FetchTarget: %v", err)
	}

	gotMain, readMainErr := repo.Git(clone, "rev-parse", "refs/remotes/origin/main")
	if readMainErr != nil {
		t.Fatalf("read origin/main: %v", readMainErr)
	}
	if strings.TrimSpace(gotMain) != newMain {
		t.Errorf("origin/main = %q, want %q", strings.TrimSpace(gotMain), newMain)
	}
	refsAfter := refsSnapshot(t, repo, clone)
	if len(refsAfter) != len(refsBefore) {
		t.Errorf("ref count changed from %d to %d: before=%v after=%v", len(refsBefore), len(refsAfter), refsBefore, refsAfter)
	}
	for name, value := range refsAfter {
		if name == "refs/remotes/origin/main" {
			continue
		}
		if before, ok := refsBefore[name]; !ok || before != value {
			t.Errorf("ref %s changed from %q to %q", name, before, value)
		}
	}
	for _, ref := range []string{"refs/remotes/origin/extra", "refs/remotes/origin/other", "refs/tags/new-tag", "refs/remotes/origin/HEAD"} {
		if _, err := repo.Git(clone, "rev-parse", "--verify", "--quiet", ref); err == nil {
			t.Errorf("unexpected ref %s exists after FetchTarget", ref)
		}
	}
	for _, path := range []string{
		filepath.Join(clone, ".git", "FETCH_HEAD"),
		filepath.Join(clone, ".git", "objects", "info", "commit-graph"),
		filepath.Join(clone, ".git", "objects", "info", "commit-graphs"),
		hookMarker,
	} {
		if pathExists(path) {
			t.Errorf("%s exists after FetchTarget, want absent", path)
		}
	}
	for _, name := range []string{"refs/bundles/main", "refs/bundles/bundle-extra"} {
		if _, err := repo.Git(clone, "rev-parse", "--verify", "--quiet", name); err == nil {
			t.Errorf("bundle ref %s exists after FetchTarget", name)
		}
	}

	repo.ResetTarget(initialMain)
	if err := r.FetchTarget(ctx, clone, "main"); err != nil {
		t.Fatalf("FetchTarget after force update: %v", err)
	}
	gotMain, readMainErr = repo.Git(clone, "rev-parse", "refs/remotes/origin/main")
	if readMainErr != nil {
		t.Fatalf("read origin/main after force update: %v", readMainErr)
	}
	if strings.TrimSpace(gotMain) != initialMain {
		t.Errorf("origin/main after force update = %q, want %q", strings.TrimSpace(gotMain), initialMain)
	}

	fetchErr := r.FetchTarget(ctx, clone, "no-such-branch")
	var exitErr *ExitError
	if !errors.As(fetchErr, &exitErr) {
		t.Errorf("FetchTarget(missing branch) error = %v, want *ExitError", fetchErr)
	}
	if !errors.Is(fetchErr, ErrMissing) {
		t.Errorf("FetchTarget(missing branch) error = %v, want ErrMissing", fetchErr)
	}
	if pathExists(filepath.Join(clone, ".git", "FETCH_HEAD")) {
		t.Errorf("FETCH_HEAD exists after failed FetchTarget")
	}
}

func refsSnapshot(t *testing.T, repo *sandbox.Repo, dir string) map[string]string {
	t.Helper()
	out, err := repo.Git(dir, "for-each-ref", "--format=%(refname) %(symref) %(objectname)")
	if err != nil {
		t.Fatalf("list refs: %v", err)
	}
	refs := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		switch len(fields) {
		case 2:
			refs[fields[0]] = fields[1]
		case 3:
			refs[fields[0]] = fields[1] + " " + fields[2]
		default:
			t.Fatalf("malformed ref line %q", line)
		}
	}
	return refs
}

// TestFetchTargetInvalidTargets checks that empty or option-like targets are
// rejected before git runs.
func TestFetchTargetInvalidTargets(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "git-called")
	script := writeScript(t, t.TempDir(), "fake-git", "#!/bin/sh\nprintf 'called\\n' >> "+shellQuote(marker)+"\nexit 1\n")
	r := New(Options{Git: script})
	for _, target := range []string{"", "-main", "--all", "*", "feat/*", "HEAD", "main:refs/heads/evil", "a?b", "a[b", "a^b", "a~b", "a b", "a\tb", "a..b", ".hidden", "a/.hidden", "a.lock", "a/.lock", "@{upstream}", "a\\b", "a.", "/leading", "trailing/", "a//b"} {
		err := r.FetchTarget(context.Background(), t.TempDir(), target)
		if err == nil {
			t.Errorf("FetchTarget(%q) succeeded, want error", target)
			continue
		}
		if !startsInEnglish(err.Error()) {
			t.Errorf("FetchTarget(%q) error = %q, want an English start", target, err.Error())
		}
		var exitErr *ExitError
		if errors.As(err, &exitErr) {
			t.Errorf("FetchTarget(%q) error = %v, want validation error not *ExitError", target, err)
		}
	}
	if pathExists(marker) {
		t.Errorf("git was invoked for an invalid target")
	}
}

// TestSSHHost checks alias resolution, hostname fallback, invalid hosts, and
// missing ssh handling.
func TestSSHHost(t *testing.T) {
	realSSH, err := exec.LookPath("ssh")
	if err != nil {
		t.Fatalf("ssh not found: %v", err)
	}
	config := filepath.Join(t.TempDir(), "ssh-config")
	writeTestFile(t, config, "Host alias\n    HostName resolved.example.com\n")
	script := writeScript(t, t.TempDir(), "ssh", "#!/bin/sh\nexec "+shellQuote(realSSH)+" -F "+shellQuote(config)+" \"$@\"\n")
	r := New(Options{SSH: script})
	ctx := context.Background()

	got, err := r.SSHHost(ctx, "alias")
	if err != nil {
		t.Fatalf("SSHHost(alias): %v", err)
	}
	if got != "resolved.example.com" {
		t.Errorf("SSHHost(alias) = %q, want resolved.example.com", got)
	}
	got, err = r.SSHHost(ctx, "plain.example.org")
	if err != nil {
		t.Fatalf("SSHHost(plain): %v", err)
	}
	if got != "plain.example.org" {
		t.Errorf("SSHHost(plain) = %q, want plain.example.org", got)
	}

	invalidMarker := filepath.Join(t.TempDir(), "ssh-invalid")
	invalidScript := writeScript(t, t.TempDir(), "ssh", "#!/bin/sh\nprintf 'called\\n' >> "+shellQuote(invalidMarker)+"\nexit 1\n")
	invalid := New(Options{SSH: invalidScript})
	for _, host := range []string{"", " leading", "with space", "with\ttab", "line\nbreak", "-oProxyCommand=bad", "--help"} {
		_, hostErr := invalid.SSHHost(ctx, host)
		if hostErr == nil {
			t.Errorf("SSHHost(%q) succeeded, want error", host)
			continue
		}
		if !startsInEnglish(hostErr.Error()) {
			t.Errorf("SSHHost(%q) error = %q, want an English start", host, hostErr.Error())
		}
	}
	if pathExists(invalidMarker) {
		t.Errorf("ssh was invoked for an invalid host")
	}

	missing := New(Options{SSH: filepath.Join(t.TempDir(), "no-such-ssh")})
	got, err = missing.SSHHost(ctx, "example.org")
	if err != nil || got != "example.org" {
		t.Errorf("SSHHost with missing ssh path = %q, %v; want example.org, nil", got, err)
	}
	t.Setenv("PATH", t.TempDir())
	got, err = New(Options{}).SSHHost(ctx, "example.org")
	if err != nil || got != "example.org" {
		t.Errorf("SSHHost with ssh absent from PATH = %q, %v; want example.org, nil", got, err)
	}
}

// TestCredentialRemoteHeadsWithGH checks that RemoteHeads authenticates over
// HTTP with a gh helper whose path contains spaces and without credentials on
// the command line.
func TestCredentialRemoteHeadsWithGH(t *testing.T) {
	env := sandbox.Setup(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "http:file")
	remote := newHTTPRemote(t, "x-access-token", sandbox.Token)

	repo := env.Repo("owner/cred-remote")
	clone := repo.Path()
	setOrigin(t, repo, clone, remote.server.URL+"/repo.git")

	gh := copyFakeGH(t, env.GH())
	argsFile := filepath.Join(t.TempDir(), "git-args")
	wrapper := writeGitWrapper(t, argsFile)
	r := New(Options{Git: wrapper, GH: gh})

	refs, err := r.RemoteHeads(context.Background(), clone)
	if err != nil {
		t.Fatalf("RemoteHeads: %v", err)
	}
	assertRefs(t, refs, remote.heads)

	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read git args: %v", err)
	}
	if strings.Contains(string(args), sandbox.Token) {
		t.Errorf("git command line contains credentials: %s", args)
	}
}

// TestCredentialFetchTargetWithGH checks that FetchTarget authenticates over
// HTTP with a gh helper whose path contains spaces and without credentials on
// the command line.
func TestCredentialFetchTargetWithGH(t *testing.T) {
	env := sandbox.Setup(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "http:file")
	remote := newHTTPRemote(t, "x-access-token", sandbox.Token)

	repo := env.Repo("owner/cred-fetch")
	clone := repo.Path()
	setOrigin(t, repo, clone, remote.server.URL+"/repo.git")

	gh := copyFakeGH(t, env.GH())
	argsFile := filepath.Join(t.TempDir(), "git-args")
	wrapper := writeGitWrapper(t, argsFile)
	r := New(Options{Git: wrapper, GH: gh})

	if err := r.FetchTarget(context.Background(), clone, "main"); err != nil {
		t.Fatalf("FetchTarget: %v", err)
	}
	got, err := repo.Git(clone, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("read origin/main: %v", err)
	}
	if strings.TrimSpace(got) != remote.mainCommit {
		t.Errorf("origin/main = %q, want %q", strings.TrimSpace(got), remote.mainCommit)
	}

	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read git args: %v", err)
	}
	if strings.Contains(string(args), sandbox.Token) {
		t.Errorf("git command line contains credentials: %s", args)
	}
}

// TestCredentialStoreSkipsGH checks that a configured store helper is used
// alone and gh is neither invoked nor able to add credentials to the store.
func TestCredentialStoreSkipsGH(t *testing.T) {
	env := sandbox.Setup(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "http:file")
	remote := newHTTPRemote(t, "x-access-token", sandbox.Token)

	repo := env.Repo("owner/cred-store")
	clone := repo.Path()
	originURL := remote.server.URL + "/repo.git"
	setOrigin(t, repo, clone, originURL)
	parsed, parseErr := url.Parse(originURL)
	if parseErr != nil {
		t.Fatalf("parse origin URL: %v", parseErr)
	}
	storeFile := filepath.Join(t.TempDir(), "git-credentials")
	initial := "http://x-access-token:" + sandbox.Token + "@" + parsed.Host + "\n"
	writeTestFile(t, storeFile, initial)
	if _, cfgErr := repo.Git(clone, "config", "credential.helper", "store --file="+storeFile); cfgErr != nil {
		t.Fatalf("config credential.helper: %v", cfgErr)
	}

	marker := filepath.Join(t.TempDir(), "gh-called")
	gh := writeGHHelper(t, marker, "gh-secret-token")
	r := New(Options{GH: gh})
	ctx := context.Background()

	refs, remoteErr := r.RemoteHeads(ctx, clone)
	if remoteErr != nil {
		t.Errorf("RemoteHeads: %v", remoteErr)
	} else {
		assertRefs(t, refs, remote.heads)
	}
	if fetchErr := r.FetchTarget(ctx, clone, "main"); fetchErr != nil {
		t.Errorf("FetchTarget: %v", fetchErr)
	}

	if pathExists(marker) {
		t.Errorf("gh helper was invoked when a store helper is configured")
	}
	after, readErr := os.ReadFile(storeFile)
	if readErr != nil {
		t.Fatalf("read store file: %v", readErr)
	}
	text := string(after)
	if strings.Contains(text, "gh-secret-token") {
		t.Errorf("store file contains gh credential: %q", text)
	}
	if lines := nonEmptyLines(text); len(lines) != 1 {
		t.Errorf("store file has %d entries, want 1: %q", len(lines), text)
	}
	if !strings.Contains(text, sandbox.Token) {
		t.Errorf("store file lost existing credential: %q", text)
	}
}

// TestCredentialMissingFailsFast checks that requests without credentials fail
// with *ExitError within one second instead of waiting for input.
func TestCredentialMissingFailsFast(t *testing.T) {
	env := sandbox.Setup(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "http:file")
	remote := newHTTPRemote(t, "x-access-token", sandbox.Token)

	repo := env.Repo("owner/cred-missing")
	clone := repo.Path()
	setOrigin(t, repo, clone, remote.server.URL+"/repo.git")

	marker := filepath.Join(t.TempDir(), "gh-called")
	gh := writeSilentGH(t, marker)
	r := New(Options{GH: gh})
	ctx := context.Background()

	operations := []struct {
		name string
		run  func() error
	}{
		{"RemoteHeads", func() error {
			_, err := r.RemoteHeads(ctx, clone)
			return err
		}},
		{"FetchTarget", func() error {
			return r.FetchTarget(ctx, clone, "main")
		}},
	}
	for _, op := range operations {
		start := time.Now()
		err := op.run()
		elapsed := time.Since(start)
		var exitErr *ExitError
		if !errors.As(err, &exitErr) {
			t.Errorf("%s error = %v, want *ExitError", op.name, err)
		}
		if elapsed > time.Second {
			t.Errorf("%s took %v, want within 1s", op.name, elapsed)
		}
		if err != nil && !startsInEnglish(err.Error()) {
			t.Errorf("%s error = %q, want an English start", op.name, err.Error())
		}
	}
	if !pathExists(marker) {
		t.Errorf("gh helper was not tried; marker %s missing", marker)
	}
}

func writeArgLogWrapper(t *testing.T, log string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	body := "#!/bin/sh\nprintf 'BEGIN\\000' >> " + shellQuote(log) + "\nfor arg in \"$@\"; do printf '%s\\000' \"$arg\" >> " + shellQuote(log) + "; done\nexec " + shellQuote(realGit) + " \"$@\"\n"
	return writeScript(t, t.TempDir(), "git-args", body)
}

func writeArgEnvLogWrapper(t *testing.T, argsLog, envLog string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	body := "#!/bin/sh\n" +
		"printf 'BEGIN\\000' >> " + shellQuote(argsLog) + "\n" +
		"for arg in \"$@\"; do printf '%s\\000' \"$arg\" >> " + shellQuote(argsLog) + "; done\n" +
		"printf 'BEGIN\\000' >> " + shellQuote(envLog) + "\n" +
		"env | while IFS= read -r entry; do printf '%s\\000' \"$entry\" >> " + shellQuote(envLog) + "; done\n" +
		"exec " + shellQuote(realGit) + " \"$@\"\n"
	return writeScript(t, t.TempDir(), "git-args-env", body)
}

func readArgLog(t *testing.T, log string) [][]string {
	t.Helper()
	return readLogBlocks(t, log)
}

func readLogBlocks(t *testing.T, log string) [][]string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		t.Fatalf("read log: %v", err)
	}
	var blocks [][]string
	for _, part := range bytes.Split(data, []byte("BEGIN\x00")) {
		if len(part) == 0 {
			continue
		}
		fields := bytes.Split(part, []byte{0})
		if len(fields) > 0 && len(fields[len(fields)-1]) == 0 {
			fields = fields[:len(fields)-1]
		}
		block := make([]string, len(fields))
		for i, field := range fields {
			block[i] = string(field)
		}
		blocks = append(blocks, block)
	}
	return blocks
}

func hasArgPair(args []string, first, second string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == first && args[i+1] == second {
			return true
		}
	}
	return false
}

func hasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func gitUploadPackPath(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	return filepath.Join(strings.TrimSpace(string(out)), "git-upload-pack")
}

// TestFetchTargetArgs checks the fetch options, fixed configuration and
// per-hook disabling environment, including hook names with dots, spaces and
// equals signs.
func TestFetchTargetArgs(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/fetch-args")
	clone := repo.Path()
	for _, kv := range [][2]string{
		{"hook.a=b.event", "reference-transaction"},
		{"hook.simple.event", "reference-transaction"},
		{"hook.my.hook name.event", "reference-transaction"},
	} {
		if _, err := repo.Git(clone, "config", kv[0], kv[1]); err != nil {
			t.Fatalf("config %s: %v", kv[0], err)
		}
	}
	argsLog := filepath.Join(t.TempDir(), "args.log")
	envLog := filepath.Join(t.TempDir(), "env.log")
	r := New(Options{Git: writeArgEnvLogWrapper(t, argsLog, envLog)})
	if err := r.FetchTarget(context.Background(), clone, "main"); err != nil {
		t.Fatalf("FetchTarget: %v", err)
	}
	argsBlocks := readArgLog(t, argsLog)
	envBlocks := readLogBlocks(t, envLog)
	if len(argsBlocks) != len(envBlocks) {
		t.Fatalf("logged %d argument blocks and %d environment blocks, want equal", len(argsBlocks), len(envBlocks))
	}
	fetchIndex := -1
	for i, args := range argsBlocks {
		if hasArg(args, "fetch") {
			fetchIndex = i
			break
		}
	}
	if fetchIndex < 0 {
		t.Fatalf("no fetch invocation in %q", argsBlocks)
	}
	args := argsBlocks[fetchIndex]
	for _, pair := range [][2]string{
		{"-c", "remote.origin.followRemoteHEAD=never"},
		{"-c", "fetch.bundleURI="},
		{"-c", "fetch.unpackLimit=" + fetchUnpackLimit},
	} {
		if !hasArgPair(args, pair[0], pair[1]) {
			t.Errorf("fetch args %q missing pair %q %q", args, pair[0], pair[1])
		}
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" && strings.HasPrefix(args[i+1], "hook.") {
			t.Errorf("fetch args %q disable hooks on the command line, want GIT_CONFIG_COUNT", args)
		}
	}
	fetchEnv := make([]string, len(envBlocks[fetchIndex]))
	copy(fetchEnv, envBlocks[fetchIndex])
	envValues := make(map[string]string)
	for _, entry := range fetchEnv {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			envValues[name] = value
		}
	}
	for name, want := range map[string]string{
		"GIT_CONFIG_COUNT":   "3",
		"GIT_CONFIG_KEY_0":   "hook.a=b.enabled",
		"GIT_CONFIG_VALUE_0": "false",
		"GIT_CONFIG_KEY_1":   "hook.my.hook name.enabled",
		"GIT_CONFIG_VALUE_1": "false",
		"GIT_CONFIG_KEY_2":   "hook.simple.enabled",
		"GIT_CONFIG_VALUE_2": "false",
	} {
		if got := envValues[name]; got != want {
			t.Errorf("fetch env %s = %q, want %q", name, got, want)
		}
	}
	cmd := exec.Command("git", "-C", clone, "config", "--get", "hook.a=b.enabled")
	cmd.Env = fetchEnv
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "false" {
		t.Errorf("git config with fetch env got %q, %v; want hook.a=b.enabled false", out, err)
	}
	for _, flag := range []string{
		"--no-tags",
		"--no-recurse-submodules",
		"--no-write-fetch-head",
		"--no-auto-maintenance",
		"--no-write-commit-graph",
		"--no-prune",
		"--refmap=",
		"origin",
		"+refs/heads/main:refs/remotes/origin/main",
	} {
		if !hasArg(args, flag) {
			t.Errorf("fetch args %q missing %q", args, flag)
		}
	}
}

func TestValidateTargetValidNames(t *testing.T) {
	for _, target := range []string{"main", "feat/branch", "release-1.0", "café", "a@b", "x_y"} {
		if err := validateTarget(target); err != nil {
			t.Errorf("validateTarget(%q) = %v, want nil", target, err)
		}
	}
	for _, target := range []string{"*", "feat/*", "HEAD", "main:refs/heads/evil", "a..b", "a.lock", "@{x}", "a b"} {
		if err := validateTarget(target); err == nil {
			t.Errorf("validateTarget(%q) succeeded, want error", target)
		}
	}
}

// TestFetchTargetBarePreservesHead checks that fetching in a bare clone does
// not rewrite HEAD to the remote default branch.
func TestFetchTargetBarePreservesHead(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/fetch-bare-head")
	other := repo.Clone("other")
	if _, err := repo.Git(other, "checkout", "-q", "-b", "other"); err != nil {
		t.Fatalf("checkout other: %v", err)
	}
	repo.Commit(other, map[string]string{"other.txt": "other\n"})
	repo.Push(other, "other")
	if _, err := repo.Git(other, "checkout", "-q", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}
	parent := t.TempDir()
	barePath := filepath.Join(parent, "bare.git")
	if _, err := repo.Git(parent, "clone", "--bare", "-q", "https://github.com/owner/fetch-bare-head.git", barePath); err != nil {
		t.Fatalf("clone bare: %v", err)
	}
	if _, err := repo.Git(barePath, "symbolic-ref", "HEAD", "refs/heads/other"); err != nil {
		t.Fatalf("set bare HEAD: %v", err)
	}
	if err := New(Options{}).FetchTarget(context.Background(), barePath, "main"); err != nil {
		t.Fatalf("FetchTarget(bare): %v", err)
	}
	head, err := repo.Git(barePath, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		t.Fatalf("read bare HEAD: %v", err)
	}
	if strings.TrimSpace(head) != "other" {
		t.Errorf("bare HEAD = %q, want other", strings.TrimSpace(head))
	}
}

// TestFetchTargetSymbolicTarget checks that a symbolic
// refs/remotes/origin/<target> is rejected without fetching.
func TestFetchTargetSymbolicTarget(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/fetch-symbolic")
	clone := repo.Path()
	work := repo.Worktree(clone, "work")
	workCommit := mustRepoGit(t, repo, work, "rev-parse", "HEAD")
	if _, err := repo.Git(clone, "symbolic-ref", "refs/remotes/origin/main", "refs/heads/work"); err != nil {
		t.Fatalf("set symbolic origin/main: %v", err)
	}
	log := filepath.Join(t.TempDir(), "args.log")
	r := New(Options{Git: writeArgLogWrapper(t, log)})
	err := r.FetchTarget(context.Background(), clone, "main")
	if err == nil {
		t.Fatal("FetchTarget succeeded on symbolic origin/main, want error")
	}
	if !startsInEnglish(err.Error()) {
		t.Errorf("error = %q, want an English start", err.Error())
	}
	for _, args := range readArgLog(t, log) {
		if hasArg(args, "fetch") {
			t.Errorf("fetch ran despite symbolic target: %q", args)
		}
	}
	got, err := repo.Git(work, "rev-parse", "refs/heads/work")
	if err != nil {
		t.Fatalf("read work branch: %v", err)
	}
	if strings.TrimSpace(got) != workCommit {
		t.Errorf("refs/heads/work changed from %q to %q", workCommit, strings.TrimSpace(got))
	}
}

// TestNoOriginRemoteAndFetch checks that a repository without origin does not
// treat a same-named directory as the remote.
func TestNoOriginRemoteAndFetch(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/no-origin")
	clone := repo.Path()
	if _, err := repo.Git(clone, "remote", "remove", "origin"); err != nil {
		t.Fatalf("remove origin: %v", err)
	}
	if _, err := repo.Git(clone, "init", "--bare", "-q", "origin"); err != nil {
		t.Fatalf("create origin dir repo: %v", err)
	}
	log := filepath.Join(t.TempDir(), "args.log")
	r := New(Options{Git: writeArgLogWrapper(t, log)})
	ctx := context.Background()
	if _, err := r.RemoteHeads(ctx, clone); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Errorf("RemoteHeads without origin error = %v, want error mentioning origin", err)
	}
	if err := r.FetchTarget(ctx, clone, "main"); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Errorf("FetchTarget without origin error = %v, want error mentioning origin", err)
	}
	for _, args := range readArgLog(t, log) {
		if hasArg(args, "fetch") || (hasArg(args, "ls-remote") && hasArg(args, "--heads")) {
			t.Errorf("git ran a remote command without origin: %q", args)
		}
	}
	if _, err := repo.Git(clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/main"); err == nil {
		t.Errorf("refs/remotes/origin/main exists after rejected FetchTarget")
	}
}

func TestRemoteDubiousOwnership(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/remote-dubious")
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	_, err := New(Options{}).RemoteHeads(context.Background(), repo.Path())
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("RemoteHeads error = %v, want *ExitError", err)
	}
	if !strings.Contains(err.Error(), "dubious ownership") {
		t.Errorf("RemoteHeads error = %q, want dubious ownership reason", err.Error())
	}
}

func expectNotRepo(t *testing.T, name string, err error) {
	t.Helper()
	if !errors.Is(err, ErrNotRepo) {
		t.Errorf("%s error = %v, want ErrNotRepo", name, err)
	}
}

// TestMethodsRequireRepositoryRoot checks that methods other than Clone and
// OriginURL reject a plain subdirectory and never fall back to the enclosing
// repository, including paths containing colons.
func TestMethodsRequireRepositoryRoot(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/root-check")
	clone := repo.Path()
	initialMain := strings.TrimSpace(mustRepoGit(t, repo, clone, "rev-parse", "refs/heads/main"))
	other := repo.Clone("other")
	altCommit := repo.Commit(other, map[string]string{"alt.txt": "alt\n"})
	newMain := repo.Commit(other, map[string]string{"main.txt": "main\n"})
	repo.Push(other, "main")

	plain := filepath.Join(clone, "plain")
	colon := filepath.Join(clone, "with:colon")
	repo.Edit(clone, func() {
		if err := os.MkdirAll(plain, 0o700); err != nil {
			t.Fatalf("create plain subdir: %v", err)
		}
		if err := os.MkdirAll(colon, 0o700); err != nil {
			t.Fatalf("create colon subdir: %v", err)
		}
	})

	r := New(Options{})
	ctx := context.Background()
	if got, err := r.Clone(ctx, plain); err != nil || got != testPath(t, clone) {
		t.Errorf("Clone(subdir) = %q, %v; want %q", got, err, testPath(t, clone))
	}
	if got, err := r.OriginURL(ctx, plain); err != nil || got != "https://github.com/owner/root-check.git" {
		t.Errorf("OriginURL(subdir) = %q, %v; want origin URL", got, err)
	}

	for _, subdir := range []string{plain, colon} {
		_, err := r.RemoteHeads(ctx, subdir)
		expectNotRepo(t, "RemoteHeads("+subdir+")", err)
		expectNotRepo(t, "FetchTarget("+subdir+")", r.FetchTarget(ctx, subdir, "main"))
		_, err = r.LocalHeads(ctx, subdir)
		expectNotRepo(t, "LocalHeads("+subdir+")", err)
		_, err = r.Worktrees(ctx, subdir)
		expectNotRepo(t, "Worktrees("+subdir+")", err)
		_, err = r.IsShallow(ctx, subdir)
		expectNotRepo(t, "IsShallow("+subdir+")", err)
		_, err = r.Exists(ctx, subdir, nil, []string{altCommit})
		expectNotRepo(t, "Exists("+subdir+")", err)
		_, err = r.RevList(ctx, subdir, nil, []string{altCommit}, nil)
		expectNotRepo(t, "RevList("+subdir+")", err)
		_, err = r.IsAncestor(ctx, subdir, nil, initialMain, altCommit)
		expectNotRepo(t, "IsAncestor("+subdir+")", err)
		_, err = r.Describe(ctx, subdir, []string{initialMain})
		expectNotRepo(t, "Describe("+subdir+")", err)

		_, err = r.Exists(ctx, clone, []string{subdir}, []string{altCommit})
		expectNotRepo(t, "Exists(alternate "+subdir+")", err)
		_, err = r.RevList(ctx, clone, []string{subdir}, []string{altCommit}, nil)
		expectNotRepo(t, "RevList(alternate "+subdir+")", err)
		_, err = r.IsAncestor(ctx, clone, []string{subdir}, initialMain, altCommit)
		expectNotRepo(t, "IsAncestor(alternate "+subdir+")", err)
	}
	gotMain, err := repo.Git(clone, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("read outer origin/main: %v", err)
	}
	if strings.TrimSpace(gotMain) != initialMain {
		t.Errorf("outer origin/main = %q, want unchanged %q (not %s)", strings.TrimSpace(gotMain), initialMain, newMain)
	}
}

// TestCanceledContextBeforeFilesystemReads checks that every method returns
// context.Cause wrapped for an ended context even when dir does not exist.
func TestCanceledContextBeforeFilesystemReads(t *testing.T) {
	_ = sandbox.Setup(t)
	base := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", base)
	missing := filepath.Join(base, "missing")
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop test")
	cancel(cause)
	r := New(Options{})
	sha := strings.Repeat("a", 40)
	checks := []struct {
		name string
		run  func() error
	}{
		{"Clone", func() error { _, err := r.Clone(ctx, missing); return err }},
		{"OriginURL", func() error { _, err := r.OriginURL(ctx, missing); return err }},
		{"RemoteHeads", func() error { _, err := r.RemoteHeads(ctx, missing); return err }},
		{"FetchTarget", func() error { return r.FetchTarget(ctx, missing, "main") }},
		{"LocalHeads", func() error { _, err := r.LocalHeads(ctx, missing); return err }},
		{"Worktrees", func() error { _, err := r.Worktrees(ctx, missing); return err }},
		{"IsShallow", func() error { _, err := r.IsShallow(ctx, missing); return err }},
		{"Exists", func() error { _, err := r.Exists(ctx, missing, nil, []string{sha}); return err }},
		{"RevList", func() error { _, err := r.RevList(ctx, missing, nil, []string{sha}, nil); return err }},
		{"IsAncestor", func() error { _, err := r.IsAncestor(ctx, missing, nil, sha, sha); return err }},
		{"Describe", func() error { _, err := r.Describe(ctx, missing, []string{sha}); return err }},
	}
	for _, check := range checks {
		err := check.run()
		if !errors.Is(err, cause) {
			t.Errorf("%s canceled error = %v, want cause wrapped", check.name, err)
		} else if errors.Is(err, ErrNotRepo) {
			t.Errorf("%s canceled error = %v, must not be ErrNotRepo", check.name, err)
		}
	}
}

// TestFetchTargetEnvNoLazyFetch checks that fetch neither sets nor inherits
// GIT_NO_LAZY_FETCH, while other commands set it.
func TestFetchTargetEnvNoLazyFetch(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/fetch-env")
	clone := repo.Path()
	realGit, lookErr := exec.LookPath("git")
	if lookErr != nil {
		t.Fatalf("look up git: %v", lookErr)
	}
	dump := filepath.Join(t.TempDir(), "env.dump")
	body := "#!/bin/sh\nenv > " + shellQuote(dump) + "\nexec " + shellQuote(realGit) + " \"$@\"\n"
	wrapper := writeScript(t, t.TempDir(), "git-env", body)
	t.Setenv("GIT_NO_LAZY_FETCH", "1")

	r := New(Options{Git: wrapper})
	if err := r.FetchTarget(context.Background(), clone, "main"); err != nil {
		t.Fatalf("FetchTarget: %v", err)
	}
	data, readErr := os.ReadFile(dump)
	if readErr != nil {
		t.Fatalf("read fetch env: %v", readErr)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "GIT_NO_LAZY_FETCH=") {
			t.Errorf("fetch environment contains %q, want absent", line)
		}
	}
	if !strings.Contains(string(data), "LC_ALL=C\n") || !strings.Contains(string(data), "GIT_GRAFT_FILE=/dev/null/devflow-grafts\n") {
		t.Errorf("fetch environment missing fixed variables: %q", data)
	}

	if _, headsErr := r.RemoteHeads(context.Background(), clone); headsErr != nil {
		t.Fatalf("RemoteHeads: %v", headsErr)
	}
	data, readErr = os.ReadFile(dump)
	if readErr != nil {
		t.Fatalf("read RemoteHeads env: %v", readErr)
	}
	if !strings.Contains(string(data), "GIT_NO_LAZY_FETCH=1\n") {
		t.Errorf("RemoteHeads environment lacks GIT_NO_LAZY_FETCH=1: %q", data)
	}
}

// TestFetchTargetSubmoduleNotRecursed checks that a checked-out submodule is
// not fetched even when fetch.recurseSubmodules is true.
func TestFetchTargetSubmoduleNotRecursed(t *testing.T) {
	_ = sandbox.Setup(t)
	root := t.TempDir()

	subRemote := filepath.Join(root, "sub.git")
	runGit(t, root, "init", "--bare", "-q", "-b", "main", subRemote)
	subWork := filepath.Join(root, "subwork")
	runGit(t, root, "init", "-q", "-b", "main", subWork)
	writeTestFile(t, filepath.Join(subWork, "file.txt"), "one\n")
	runGit(t, subWork, "add", "file.txt")
	runGit(t, subWork, "commit", "-q", "-m", "sub1")
	runGit(t, subWork, "push", "-q", subRemote, "main")

	superRemote := filepath.Join(root, "super.git")
	runGit(t, root, "init", "--bare", "-q", "-b", "main", superRemote)
	superWork := filepath.Join(root, "superwork")
	runGit(t, root, "init", "-q", "-b", "main", superWork)
	writeTestFile(t, filepath.Join(superWork, "README.md"), "super\n")
	runGit(t, superWork, "add", "README.md")
	runGit(t, superWork, "commit", "-q", "-m", "super1")
	runGit(t, superWork, "-c", "protocol.file.allow=always", "submodule", "add", "-q", subRemote, "sub")
	runGit(t, superWork, "commit", "-q", "-m", "add sub")
	runGit(t, superWork, "push", "-q", superRemote, "main")

	clone := filepath.Join(root, "clone")
	runGit(t, root, "-c", "protocol.file.allow=always", "clone", "-q", superRemote, clone)
	runGit(t, clone, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "-q")
	subClone := filepath.Join(clone, "sub")
	subRefsBefore := runGit(t, subClone, "for-each-ref", "--format=%(refname) %(objectname)")

	writeTestFile(t, filepath.Join(subWork, "file.txt"), "two\n")
	runGit(t, subWork, "add", "file.txt")
	runGit(t, subWork, "commit", "-q", "-m", "sub2")
	s2 := runGit(t, subWork, "rev-parse", "HEAD")
	runGit(t, subWork, "push", "-q", subRemote, "main")

	superSub := filepath.Join(superWork, "sub")
	runGit(t, superSub, "fetch", "-q", subRemote, "main")
	runGit(t, superSub, "checkout", "-q", s2)
	runGit(t, superWork, "add", "sub")
	runGit(t, superWork, "commit", "-q", "-m", "update sub")
	super2 := runGit(t, superWork, "rev-parse", "HEAD")
	runGit(t, superWork, "push", "-q", superRemote, "main")

	runGit(t, clone, "config", "fetch.recurseSubmodules", "true")
	if err := New(Options{}).FetchTarget(context.Background(), clone, "main"); err != nil {
		t.Fatalf("FetchTarget: %v", err)
	}
	gotMain := runGit(t, clone, "rev-parse", "refs/remotes/origin/main")
	if gotMain != super2 {
		t.Errorf("origin/main = %q, want %q", gotMain, super2)
	}
	subRefsAfter := runGit(t, subClone, "for-each-ref", "--format=%(refname) %(objectname)")
	if subRefsAfter != subRefsBefore {
		t.Errorf("submodule refs changed:\nbefore:\n%s\nafter:\n%s", subRefsBefore, subRefsAfter)
	}
}

// TestFetchTargetPartialCloneAndLazyFetch checks that fetching a
// blob:limit partial clone succeeds when the remote pack needs a promisor
// object, and that Exists still avoids network access for missing commits.
func TestFetchTargetPartialCloneAndLazyFetch(t *testing.T) {
	_ = sandbox.Setup(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	runGit(t, root, "init", "--bare", "-q", "-b", "main", remote)
	runGit(t, remote, "config", "uploadpack.allowFilter", "true")
	runGit(t, remote, "config", "uploadpack.allowAnySHA1InWant", "true")

	work := filepath.Join(root, "work")
	runGit(t, root, "init", "-q", "-b", "main", work)
	writeTestFile(t, filepath.Join(work, "small.txt"), "small\n")
	runGit(t, work, "add", "small.txt")
	runGit(t, work, "commit", "-q", "-m", "initial")
	runGit(t, work, "push", "-q", remote, "main")

	clone := filepath.Join(root, "clone")
	runGit(t, root, "clone", "-q", "--filter=blob:limit=3k", "file://"+remote, clone)

	big := strings.Repeat("x", 4000)
	writeTestFile(t, filepath.Join(work, "big.txt"), big)
	runGit(t, work, "add", "big.txt")
	runGit(t, work, "commit", "-q", "-m", "big")
	c1 := runGit(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "-q", remote, "main")

	r := New(Options{})
	ctx := context.Background()
	if err := r.FetchTarget(ctx, clone, "main"); err != nil {
		t.Fatalf("FetchTarget(big): %v", err)
	}
	if got := runGit(t, clone, "rev-parse", "refs/remotes/origin/main"); got != c1 {
		t.Fatalf("origin/main = %q, want %q", got, c1)
	}

	writeTestFile(t, filepath.Join(work, "big.txt"), strings.Repeat("y", 2500))
	runGit(t, work, "add", "big.txt")
	runGit(t, work, "commit", "-q", "-m", "truncated")
	c2 := runGit(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "-q", remote, "main")

	if err := r.FetchTarget(ctx, clone, "main"); err != nil {
		t.Fatalf("FetchTarget(truncated): %v", err)
	}
	if got := runGit(t, clone, "rev-parse", "refs/remotes/origin/main"); got != c2 {
		t.Errorf("origin/main = %q, want %q", got, c2)
	}

	moved := remote + "-away"
	if err := os.Rename(remote, moved); err != nil {
		t.Fatalf("move remote away: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Rename(moved, remote)
	})
	missing := strings.Repeat("1", 40)
	found, err := r.Exists(ctx, clone, nil, []string{missing})
	if err != nil {
		t.Errorf("Exists(missing) error = %v, want nil without network", err)
	}
	if len(found) != 0 {
		t.Errorf("Exists(missing) = %v, want empty", found)
	}
	found, err = r.Exists(ctx, clone, nil, []string{c2})
	if err != nil || found[c2] != c2 {
		t.Errorf("Exists(existing) = %v, %v; want %s", found, err, c2)
	}
}

// TestCredentialUsernameInURL checks that a user name in the origin URL is
// kept for matching a credential section and that the user's helper is used
// instead of gh.
func TestCredentialUsernameInURL(t *testing.T) {
	env := sandbox.Setup(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "http:file")
	remote := newHTTPRemote(t, "alice", "secret")

	repo := env.Repo("owner/cred-username")
	clone := repo.Path()
	parsed, parseErr := url.Parse(remote.server.URL)
	if parseErr != nil {
		t.Fatalf("parse server URL: %v", parseErr)
	}
	parsed.User = url.User("alice")
	originURL := strings.TrimRight(parsed.String(), "/") + "/repo.git"
	setOrigin(t, repo, clone, originURL)

	storeFile := filepath.Join(t.TempDir(), "git-credentials")
	writeTestFile(t, storeFile, "http://alice:secret@"+parsed.Host+"\n")
	if _, cfgErr := repo.Git(clone, "config", "credential.http://alice@"+parsed.Host+".helper", "store --file="+storeFile); cfgErr != nil {
		t.Fatalf("config credential helper: %v", cfgErr)
	}
	marker := filepath.Join(t.TempDir(), "gh-called")
	gh := writeGHHelper(t, marker, "gh-secret")
	argsFile := filepath.Join(t.TempDir(), "git-args")
	wrapper := writeGitWrapper(t, argsFile)
	r := New(Options{Git: wrapper, GH: gh})
	ctx := context.Background()

	refs, headsErr := r.RemoteHeads(ctx, clone)
	if headsErr != nil {
		t.Fatalf("RemoteHeads: %v", headsErr)
	}
	assertRefs(t, refs, remote.heads)
	if fetchErr := r.FetchTarget(ctx, clone, "main"); fetchErr != nil {
		t.Fatalf("FetchTarget: %v", fetchErr)
	}
	if pathExists(marker) {
		t.Errorf("gh was invoked although user configured credential.https://alice@host.helper")
	}
	args, argsErr := os.ReadFile(argsFile)
	if argsErr != nil {
		t.Fatalf("read git args: %v", argsErr)
	}
	if strings.Contains(string(args), "credential.helper=") {
		t.Errorf("git args added credential.helper: %s", args)
	}
	if strings.Contains(string(args), "secret") || strings.Contains(string(args), "gh-secret") {
		t.Errorf("git args contain a password: %s", args)
	}
}

// TestCredentialPasswordNotOnCommandLine checks that a password in the origin
// URL never appears in git command arguments.
func TestCredentialPasswordNotOnCommandLine(t *testing.T) {
	env := sandbox.Setup(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "http:file")
	remote := newHTTPRemote(t, "alice", "verysecret")
	repo := env.Repo("owner/cred-password")
	clone := repo.Path()
	parsed, parseErr := url.Parse(remote.server.URL)
	if parseErr != nil {
		t.Fatalf("parse server URL: %v", parseErr)
	}
	parsed.User = url.UserPassword("alice", "verysecret")
	setOrigin(t, repo, clone, strings.TrimRight(parsed.String(), "/")+"/repo.git")
	storeFile := filepath.Join(t.TempDir(), "git-credentials")
	writeTestFile(t, storeFile, "http://alice:verysecret@"+parsed.Host+"\n")
	if _, cfgErr := repo.Git(clone, "config", "credential.http://alice@"+parsed.Host+".helper", "store --file="+storeFile); cfgErr != nil {
		t.Fatalf("config credential helper: %v", cfgErr)
	}
	argsFile := filepath.Join(t.TempDir(), "git-args")
	wrapper := writeGitWrapper(t, argsFile)
	r := New(Options{Git: wrapper})
	if _, headsErr := r.RemoteHeads(context.Background(), clone); headsErr != nil {
		t.Fatalf("RemoteHeads: %v", headsErr)
	}
	if fetchErr := r.FetchTarget(context.Background(), clone, "main"); fetchErr != nil {
		t.Fatalf("FetchTarget: %v", fetchErr)
	}
	args, argsErr := os.ReadFile(argsFile)
	if argsErr != nil {
		t.Fatalf("read git args: %v", argsErr)
	}
	if strings.Contains(string(args), "verysecret") {
		t.Errorf("git command line contains password: %s", args)
	}
}

func TestCredentialMatchURL(t *testing.T) {
	u, err := url.Parse("https://alice:secret@example.com/owner/repo.git")
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	if got := credentialMatchURL(u); got != "https://alice@example.com/owner/repo.git" {
		t.Errorf("credentialMatchURL = %q, want user kept and password removed", got)
	}
	u, err = url.Parse("https://token-only@example.com/owner/repo.git")
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	if got := credentialMatchURL(u); got != "https://token-only@example.com/owner/repo.git" {
		t.Errorf("credentialMatchURL = %q, want user name kept for urlmatch", got)
	}
}

// TestCredentialSystemHelperUsesGH checks that a helper in the system scope
// alone does not count as user configuration: gh is used and the system helper
// receives nothing.
func TestCredentialSystemHelperUsesGH(t *testing.T) {
	env := sandbox.Setup(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "http:file")
	remote := newHTTPRemote(t, "x-access-token", sandbox.Token)

	repo := env.Repo("owner/cred-system")
	clone := repo.Path()
	setOrigin(t, repo, clone, remote.server.URL+"/repo.git")

	systemStore := filepath.Join(t.TempDir(), "system-credentials")
	systemConfig := filepath.Join(t.TempDir(), "system-gitconfig")
	writeTestFile(t, systemConfig, "[credential]\n\thelper = store --file="+systemStore+"\n")
	t.Setenv("GIT_CONFIG_SYSTEM", systemConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")

	marker := filepath.Join(t.TempDir(), "gh-called")
	gh := writeGHHelper(t, marker, sandbox.Token)
	r := New(Options{GH: gh})
	ctx := context.Background()
	refs, err := r.RemoteHeads(ctx, clone)
	if err != nil {
		t.Fatalf("RemoteHeads: %v", err)
	}
	assertRefs(t, refs, remote.heads)
	if err := r.FetchTarget(ctx, clone, "main"); err != nil {
		t.Fatalf("FetchTarget: %v", err)
	}
	if !pathExists(marker) {
		t.Errorf("gh was not invoked when only system credential helper was configured")
	}
	if data, err := os.ReadFile(systemStore); err == nil && len(data) != 0 {
		t.Errorf("system credential store received data: %q", data)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("read system credential store: %v", err)
	}
}

// TestSSHHostErrorNamesSSH checks that ssh failures are reported as ssh
// failures rather than git failures.
func TestSSHHostErrorNamesSSH(t *testing.T) {
	script := writeScript(t, t.TempDir(), "ssh", "#!/bin/sh\nprintf 'Bad configuration option\\n' >&2\nexit 255\n")
	_, err := New(Options{SSH: script}).SSHHost(context.Background(), "alias")
	if err == nil {
		t.Fatal("SSHHost succeeded, want error")
	}
	if strings.Contains(err.Error(), "command git failed") || !strings.Contains(err.Error(), "command ssh failed") {
		t.Errorf("error = %q, want ssh failure text", err.Error())
	}
	if !strings.Contains(err.Error(), "Bad configuration option") {
		t.Errorf("error = %q, want ssh stderr", err.Error())
	}
	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 255 {
		t.Errorf("error = %v, want *ExitError with code 255", err)
	}
}

func TestSSHHostCancelAndTimeout(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
		t.Setenv("DEVFLOW_TEST_PID", pidFile)
		script := writeScript(t, t.TempDir(), "ssh", "#!/bin/sh\nsleep 30 &\nprintf '%s\\n' \"$!\" > \"$DEVFLOW_TEST_PID\"\nwait\n")
		r := New(Options{SSH: script})
		ctx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("stop test")
		done := make(chan error, 1)
		go func() {
			_, err := r.SSHHost(ctx, "alias")
			done <- err
		}()
		text := waitForFileContent(t, pidFile, 5*time.Second)
		pid, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil {
			t.Fatalf("malformed pid %q: %v", text, err)
		}
		start := time.Now()
		cancel(cause)
		select {
		case err := <-done:
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Errorf("SSHHost returned after %v, want within 1s", elapsed)
			}
			if !errors.Is(err, cause) {
				t.Errorf("SSHHost error = %v, want cause wrapped", err)
			}
		case <-time.After(time.Second):
			t.Fatal("SSHHost did not return within one second after cancel")
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("grandchild %d still exists after return: %v", pid, err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		script := writeScript(t, t.TempDir(), "ssh", "#!/bin/sh\nsleep 30\n")
		r := New(Options{SSH: script})
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := r.SSHHost(ctx, "alias")
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("SSHHost returned after %v, want within 1s", elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("SSHHost error = %v, want context.DeadlineExceeded", err)
		}
		if !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "ssh") {
			t.Errorf("SSHHost error = %q, want an English ssh timeout", err.Error())
		}
	})
}

// TestSSHHostEnvironment checks the environment passed to ssh.
func TestSSHHostEnvironment(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "env.dump")
	t.Setenv("DEVFLOW_TEST_DUMP", dump)
	script := writeScript(t, t.TempDir(), "ssh", "#!/bin/sh\nenv > \"$DEVFLOW_TEST_DUMP\"\nprintf 'hostname resolved.example.com\\n'\n")
	for key, value := range map[string]string{
		"LANGUAGE":                         "fr",
		"LC_ALL":                           "en_US.UTF-8",
		"DISPLAY":                          ":0",
		"SSH_ASKPASS":                      "/bin/true",
		"SSH_ASKPASS_REQUIRE":              "force",
		"GIT_TERMINAL_PROMPT":              "1",
		"GIT_ASKPASS":                      "/bin/true",
		"GIT_OPTIONAL_LOCKS":               "1",
		"GIT_NO_REPLACE_OBJECTS":           "0",
		"GIT_NO_LAZY_FETCH":                "0",
		"GIT_DIR":                          "/nonexistent/other.git",
		"GIT_CONFIG":                       "/nonexistent/config",
		"GIT_GRAFT_FILE":                   "/nonexistent/grafts",
		"GIT_SHALLOW_FILE":                 "/nonexistent/shallow",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": "/nonexistent/alternates",
	} {
		t.Setenv(key, value)
	}
	if _, err := New(Options{SSH: script}).SSHHost(context.Background(), "alias"); err != nil {
		t.Fatalf("SSHHost: %v", err)
	}
	data, err := os.ReadFile(dump)
	if err != nil {
		t.Fatalf("read ssh env: %v", err)
	}
	values := make(map[string][]string)
	for _, line := range strings.Split(string(data), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[name] = append(values[name], value)
	}
	fixed := map[string]string{
		"LC_ALL":                 "C",
		"GIT_TERMINAL_PROMPT":    "0",
		"GIT_ASKPASS":            "",
		"SSH_ASKPASS":            sshPromptProgram,
		"SSH_ASKPASS_REQUIRE":    "never",
		"GIT_OPTIONAL_LOCKS":     "0",
		"GIT_NO_REPLACE_OBJECTS": "1",
		"GIT_NO_LAZY_FETCH":      "1",
		"GIT_GRAFT_FILE":         "/dev/null/devflow-grafts",
	}
	for name, want := range fixed {
		if got := values[name]; len(got) != 1 || got[0] != want {
			t.Errorf("ssh env %s = %q, want [%q]", name, got, want)
		}
	}
	if got := values["DISPLAY"]; len(got) != 1 || got[0] != ":0" {
		t.Errorf("ssh env DISPLAY = %q, want [\":0\"]", got)
	}
	for _, name := range []string{
		"LANGUAGE", "GIT_DIR", "GIT_CONFIG",
		"GIT_SHALLOW_FILE", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
	} {
		if got, ok := values[name]; ok {
			t.Errorf("ssh env %s present with %q, want absent", name, got)
		}
	}
}

// TestSSHHostWaitDelaySuccess checks that a successful ssh exit is kept when
// a background child holds standard error open.
func TestSSHHostWaitDelaySuccess(t *testing.T) {
	script := writeScript(t, t.TempDir(), "ssh", "#!/bin/sh\nsleep 2 >/dev/null </dev/null &\nprintf 'hostname resolved.example.com\\n'\nexit 0\n")
	start := time.Now()
	got, err := New(Options{SSH: script}).SSHHost(context.Background(), "alias")
	if err != nil {
		t.Fatalf("SSHHost: %v", err)
	}
	if got != "resolved.example.com" {
		t.Errorf("SSHHost = %q, want resolved.example.com", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("SSHHost took %v, want about one second or less", elapsed)
	}
}

// TestFetchWaitDelaySuccess checks that RemoteHeads and FetchTarget keep
// successful results while an upload-pack descendant still holds stderr open.
func TestFetchWaitDelaySuccess(t *testing.T) {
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

	uploadPack := gitUploadPackPath(t)
	holderDir := t.TempDir()
	pidFile := filepath.Join(holderDir, "holder.pid")
	holder := writeScript(t, holderDir, "uploadpack",
		"#!/bin/sh\n"+
			"sleep 30 >/dev/null </dev/null &\n"+
			"printf '%s\\n' \"$!\" >> "+shellQuote(pidFile)+"\n"+
			"exec "+shellQuote(uploadPack)+" \"$@\"\n")
	runGit(t, clone, "config", "remote.origin.uploadpack", holder)

	t.Cleanup(func() {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		for _, field := range strings.Fields(string(data)) {
			if pid, parseErr := strconv.Atoi(field); parseErr == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	holderStillRunning := func(what string, want int) {
		t.Helper()
		data, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatalf("%s: read holder pids: %v", what, err)
		}
		fields := strings.Fields(string(data))
		if len(fields) != want {
			t.Fatalf("%s: holder pids = %v, want %d", what, fields, want)
		}
		for _, field := range fields {
			pid, err := strconv.Atoi(field)
			if err != nil || pid <= 0 {
				t.Fatalf("malformed holder pid %q", field)
			}
			if err := syscall.Kill(pid, 0); err != nil {
				t.Errorf("%s returned only after background holder %d exited: %v", what, pid, err)
			}
		}
	}

	r := New(Options{})
	ctx := context.Background()
	refs, err := r.RemoteHeads(ctx, clone)
	if err != nil {
		t.Fatalf("RemoteHeads: %v", err)
	}
	holderStillRunning("RemoteHeads", 1)
	assertRefs(t, refs, map[string]string{"main": newMain})

	if err := r.FetchTarget(ctx, clone, "main"); err != nil {
		t.Fatalf("FetchTarget: %v", err)
	}
	holderStillRunning("FetchTarget", 2)
	if got := runGit(t, clone, "rev-parse", "refs/remotes/origin/main"); got != newMain {
		t.Errorf("origin/main = %q, want %q", got, newMain)
	}
}

// TestUploadPackHelper is the helper process used as a throttled upload-pack.
func TestUploadPackHelper(t *testing.T) {
	if os.Getenv("DEVFLOW_TEST_UPLOADPACK") != "1" {
		return
	}
	real := os.Getenv("DEVFLOW_TEST_REAL_UPLOADPACK")
	repo := os.Getenv("DEVFLOW_TEST_UPLOADPACK_REPO")
	mode := os.Getenv("DEVFLOW_TEST_UPLOADPACK_MODE")
	marker := os.Getenv("DEVFLOW_TEST_UPLOADPACK_MARKER")
	cmd := exec.Command(real, repo)
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	mark := func() {
		if marker != "" {
			_ = os.WriteFile(marker, []byte("ready\n"), 0o600)
		}
	}
	limit := 20000
	if mode == "late" {
		limit = 120000
	}
	buf := make([]byte, 4096)
	var held []byte
	total := 0
	marked := false
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			switch {
			case mode == "finish" && total < limit:
				_, _ = os.Stdout.Write(buf[:n])
				total += n
			case mode == "finish":
				if held != nil {
					_, _ = os.Stdout.Write(held)
				}
				held = append(held[:0], buf[:n]...)
			case !marked && total < limit && total+n >= limit:
				cut := limit - total
				_, _ = os.Stdout.Write(buf[:cut])
				total += cut
				mark()
				marked = true
				time.Sleep(10 * time.Second)
				if cut < n {
					_, _ = os.Stdout.Write(buf[cut:n])
					total += n - cut
				}
			default:
				_, _ = os.Stdout.Write(buf[:n])
				total += n
			}
		}
		if err != nil {
			break
		}
	}
	if mode == "finish" && held != nil {
		mark()
		time.Sleep(10 * time.Second)
		_, _ = os.Stdout.Write(held)
	}
	_ = cmd.Wait()
	os.Exit(0)
}

func writeUploadPackWrapper(t *testing.T, mode, marker string) string {
	t.Helper()
	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("locate test binary: %v", err)
	}
	body := "#!/bin/sh\nexec env DEVFLOW_TEST_UPLOADPACK=1 DEVFLOW_TEST_REAL_UPLOADPACK=" + shellQuote(gitUploadPackPath(t)) +
		" DEVFLOW_TEST_UPLOADPACK_REPO=\"$1\" DEVFLOW_TEST_UPLOADPACK_MODE=" + shellQuote(mode) +
		" DEVFLOW_TEST_UPLOADPACK_MARKER=" + shellQuote(marker) +
		" " + shellQuote(testBin) + " -test.run='^TestUploadPackHelper$'\n"
	return writeScript(t, t.TempDir(), "uploadpack", body)
}

func forbiddenObjectFiles(t *testing.T, clone string) []string {
	t.Helper()
	objects := filepath.Join(clone, ".git", "objects")
	var names []string
	err := filepath.WalkDir(objects, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		name := entry.Name()
		if strings.HasPrefix(name, "tmp_pack_") || strings.HasPrefix(name, "tmp_idx_") ||
			strings.HasPrefix(name, "tmp_rev_") || (strings.HasPrefix(name, "pack-") && strings.HasSuffix(name, ".keep")) {
			rel, err := filepath.Rel(objects, path)
			if err != nil {
				return err
			}
			names = append(names, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk objects: %v", err)
	}
	sort.Strings(names)
	return names
}

// TestFetchTargetCancelLeavesNoPackFiles checks that repeated canceled fetches
// leave temporary pack files untouched.
func TestFetchTargetCancelLeavesNoPackFiles(t *testing.T) {
	_ = sandbox.Setup(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	runGit(t, root, "init", "--bare", "-q", "-b", "main", remote)
	work := filepath.Join(root, "work")
	runGit(t, root, "init", "-q", "-b", "main", work)
	writeTestFile(t, filepath.Join(work, "small.txt"), "small\n")
	runGit(t, work, "add", "small.txt")
	runGit(t, work, "commit", "-q", "-m", "initial")
	runGit(t, work, "push", "-q", remote, "main")
	clone := filepath.Join(root, "clone")
	runGit(t, root, "clone", "-q", "file://"+remote, clone)

	bigDir := filepath.Join(work, "big")
	if err := os.MkdirAll(bigDir, 0o700); err != nil {
		t.Fatalf("create big dir: %v", err)
	}
	var x uint32 = 1
	for i := 0; i < 150; i++ {
		data := make([]byte, 2000)
		for j := range data {
			x ^= x << 13
			x ^= x >> 17
			x ^= x << 5
			data[j] = byte(x)
		}
		if err := os.WriteFile(filepath.Join(bigDir, fmt.Sprintf("f%03d.bin", i)), data, 0o600); err != nil {
			t.Fatalf("write big file %d: %v", i, err)
		}
	}
	runGit(t, work, "add", "big")
	runGit(t, work, "commit", "-q", "-m", "big")
	bigCommit := runGit(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "-q", remote, "main")

	packDir := filepath.Join(clone, ".git", "objects", "pack")
	if err := os.MkdirAll(packDir, 0o700); err != nil {
		t.Fatalf("create pack dir: %v", err)
	}
	for _, name := range []string{"tmp_pack_keep", "tmp_idx_keep", "tmp_rev_keep", "pack-preexisting.keep"} {
		if err := os.WriteFile(filepath.Join(packDir, name), []byte("keep"), 0o600); err != nil {
			t.Fatalf("write pre-existing %s: %v", name, err)
		}
	}
	before := forbiddenObjectFiles(t, clone)

	for _, mode := range []string{"middle", "late", "finish"} {
		marker := filepath.Join(t.TempDir(), "uploadpack-marker")
		runGit(t, clone, "config", "remote.origin.uploadpack", writeUploadPackWrapper(t, mode, marker))
		ctx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("stop fetch")
		done := make(chan error, 1)
		go func() {
			done <- New(Options{}).FetchTarget(ctx, clone, "main")
		}()
		deadline := time.Now().Add(5 * time.Second)
		marked := false
		for time.Now().Before(deadline) {
			if _, err := os.Stat(marker); err == nil {
				marked = true
				break
			}
			select {
			case err := <-done:
				cancel(cause)
				t.Fatalf("mode %s: fetch returned before marker: %v", mode, err)
			default:
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !marked {
			cancel(cause)
			t.Fatalf("mode %s: upload-pack did not reach marker", mode)
		}
		cancel(cause)
		select {
		case err := <-done:
			if !errors.Is(err, cause) {
				t.Errorf("mode %s: error = %v, want cause wrapped", mode, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("mode %s: FetchTarget did not return", mode)
		}
		after := forbiddenObjectFiles(t, clone)
		if strings.Join(after, "\x00") != strings.Join(before, "\x00") {
			t.Errorf("mode %s changed temporary pack files: before=%v after=%v", mode, before, after)
		}
	}

	runGit(t, clone, "config", "--unset", "remote.origin.uploadpack")
	if err := New(Options{}).FetchTarget(context.Background(), clone, "main"); err != nil {
		t.Fatalf("normal fetch after cancellations: %v", err)
	}
	if got := runGit(t, clone, "rev-parse", "refs/remotes/origin/main"); got != bigCommit {
		t.Errorf("origin/main = %q, want %q", got, bigCommit)
	}
}
