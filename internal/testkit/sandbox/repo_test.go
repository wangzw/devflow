package sandbox

import (
	"bytes"
	"crypto/sha1"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type repoRecordedTB struct {
	testing.TB
	mu       sync.Mutex
	failed   bool
	messages []string
	cleanups []func()
}

func (r *repoRecordedTB) record(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *repoRecordedTB) Error(args ...any) {
	r.record("%s", fmt.Sprint(args...))
}

func (r *repoRecordedTB) Errorf(format string, args ...any) {
	r.record(format, args...)
}

func (r *repoRecordedTB) Fatal(args ...any) {
	r.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *repoRecordedTB) Fatalf(format string, args ...any) {
	r.record(format, args...)
	runtime.Goexit()
}

func (r *repoRecordedTB) Fail() {
	r.record("Fail called")
}

func (r *repoRecordedTB) FailNow() {
	r.record("FailNow called")
	runtime.Goexit()
}

func (r *repoRecordedTB) Cleanup(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cleanups = append(r.cleanups, fn)
}

func (r *repoRecordedTB) didFail() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *repoRecordedTB) failureMessages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.messages...)
}

func (r *repoRecordedTB) runCleanups() {
	r.mu.Lock()
	cleanups := append([]func(){}, r.cleanups...)
	r.cleanups = nil
	r.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

func repoRun(fn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	<-done
}

func repoSetupObserved(t *testing.T) (*repoRecordedTB, *Env) {
	t.Helper()
	obs := &repoRecordedTB{TB: t}
	var env *Env
	repoRun(func() { env = Setup(obs) })
	if env == nil || obs.didFail() {
		t.Fatalf("Setup failed: %v", obs.failureMessages())
	}
	return obs, env
}

func repoRawGit(t testing.TB, dir string, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func repoMustRawGit(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, stderr, err := repoRawGit(t, dir, args...)
	if err != nil {
		t.Fatalf("raw git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr))
	}
	return strings.TrimSpace(out)
}

func repoWriteFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func repoAssertHex40(t testing.TB, name, hash string) {
	t.Helper()
	if len(hash) != 40 {
		t.Fatalf("%s = %q, want a full 40-character commit hash", name, hash)
	}
	for _, c := range hash {
		if c >= '0' && c <= '9' {
			continue
		}
		if c >= 'a' && c <= 'f' {
			continue
		}
		t.Fatalf("%s = %q, want hexadecimal", name, hash)
	}
}

func repoAssertCommit(t testing.TB, dir, commit, message string, unix int64) {
	t.Helper()
	repoAssertHex40(t, "commit", commit)
	format := "%H%x00%an%x00%ae%x00%cn%x00%ce%x00%s%x00%at%x00%ct"
	out := repoMustRawGit(t, dir, "show", "-s", "--format="+format, commit)
	fields := strings.Split(out, "\x00")
	if len(fields) != 8 {
		t.Fatalf("commit metadata fields = %d: %q", len(fields), out)
	}
	if fields[0] != commit {
		t.Errorf("commit hash = %q, want %q", fields[0], commit)
	}
	for _, field := range []struct {
		name, got, want string
	}{
		{"author name", fields[1], envAuthorName},
		{"author email", fields[2], envAuthorEmail},
		{"committer name", fields[3], envAuthorName},
		{"committer email", fields[4], envAuthorEmail},
		{"subject", fields[5], message},
		{"author time", fields[6], fmt.Sprint(unix)},
		{"committer time", fields[7], fmt.Sprint(unix)},
	} {
		if field.got != field.want {
			t.Errorf("%s = %q, want %q", field.name, field.got, field.want)
		}
	}
}

func repoLSRemote(t testing.TB, dir string) map[string]string {
	t.Helper()
	out := repoMustRawGit(t, dir, "ls-remote", "--heads", "origin")
	heads := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		object, ref, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(ref, "refs/heads/") {
			t.Fatalf("malformed ls-remote line %q", line)
		}
		heads[strings.TrimPrefix(ref, "refs/heads/")] = object
	}
	return heads
}

func repoOriginMain(t testing.TB, dir string) string {
	t.Helper()
	return repoMustRawGit(t, dir, "rev-parse", "refs/remotes/origin/"+repoMainBranch)
}

func repoLocalHead(t testing.TB, dir, ref string) string {
	t.Helper()
	return repoMustRawGit(t, dir, "rev-parse", ref)
}

// TestRepoInitialState checks the initial bare remote, clone, commit and RemoteHeads.
func TestRepoInitialState(t *testing.T) {
	env := Setup(t)
	r := env.Repo("example/app")
	if again := env.Repo("example/app"); again != r {
		t.Fatalf("second Repo call returned a different pointer")
	}

	clone := r.Path()
	if !filepath.IsAbs(clone) {
		t.Fatalf("Path = %q, want absolute", clone)
	}
	if _, err := os.Stat(clone); err != nil {
		t.Fatalf("stat first clone: %v", err)
	}
	if got := repoMustRawGit(t, clone, "config", "--get", "remote.origin.url"); got != "https://github.com/example/app.git" {
		t.Errorf("remote.origin.url = %q", got)
	}
	if got := repoMustRawGit(t, clone, "symbolic-ref", "--short", "HEAD"); got != repoMainBranch {
		t.Errorf("HEAD branch = %q, want %q", got, repoMainBranch)
	}
	barePath := filepath.Join(env.bareDir, "example", "app.git")
	if info, err := os.Stat(barePath); err != nil || !info.IsDir() {
		t.Fatalf("bare repository at %s: %v", barePath, err)
	}
	initial := repoLocalHead(t, clone, "HEAD")
	repoAssertCommit(t, clone, initial, "commit 1", repoStartUnix)
	if got := repoOriginMain(t, clone); got != initial {
		t.Errorf("origin/main = %s, want %s", got, initial)
	}
	if got := repoMustRawGit(t, env.root, "--git-dir", barePath, "rev-parse", "refs/heads/"+repoMainBranch); got != initial {
		t.Errorf("bare main = %s, want %s", got, initial)
	}
	if heads := r.RemoteHeads(); !maps.Equal(heads, map[string]string{repoMainBranch: initial}) {
		t.Errorf("RemoteHeads = %v, want only main at %s", heads, initial)
	}
}

// TestRepoClonePaths checks relative and absolute clone destinations.
func TestRepoClonePaths(t *testing.T) {
	env := Setup(t)
	r := env.Repo("owner/repo")
	initial := repoLocalHead(t, r.Path(), "HEAD")

	relative := r.Clone("second")
	if !filepath.IsAbs(relative) {
		t.Fatalf("relative Clone returned %q, want absolute", relative)
	}
	if !strings.HasPrefix(relative, env.root+string(os.PathSeparator)) {
		t.Errorf("relative Clone returned %q, want under %s", relative, env.root)
	}
	absolute := filepath.Join(t.TempDir(), "nested", "absolute")
	if got := r.Clone(absolute); got != filepath.Clean(absolute) {
		t.Errorf("absolute Clone returned %q, want %q", got, filepath.Clean(absolute))
	}
	for _, dir := range []string{relative, absolute} {
		if got := repoMustRawGit(t, dir, "config", "--get", "remote.origin.url"); got != "https://github.com/owner/repo.git" {
			t.Errorf("clone %s origin url = %q", dir, got)
		}
		if got := repoLocalHead(t, dir, "HEAD"); got != initial {
			t.Errorf("clone %s HEAD = %s, want %s", dir, got, initial)
		}
	}
}

// TestRepoCommitDeterministic checks fixed commit metadata, increasing times, and that Git does not advance the sequence.
func TestRepoCommitDeterministic(t *testing.T) {
	type result struct {
		initial, first, second, manual, fourth string
	}
	var results []result
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			env := Setup(t)
			r := env.Repo("deterministic/repo")
			clone := r.Path()
			initial := repoLocalHead(t, clone, "HEAD")
			repoAssertCommit(t, clone, initial, "commit 1", repoStartUnix)

			start := time.Now()
			first := r.Commit(clone, map[string]string{"a.txt": "one\n"})
			elapsed := time.Since(start)
			if name == "first" {
				t.Logf("Commit elapsed: %v", elapsed)
			}
			repoAssertCommit(t, clone, first, "commit 2", repoStartUnix+1)

			second := r.Commit(clone, map[string]string{"nested/b.txt": "two\n", "a.txt": "three\n"})
			repoAssertCommit(t, clone, second, "commit 3", repoStartUnix+2)

			if _, err := r.Git(clone, "commit", "--allow-empty", "-q", "-m", "manual"); err != nil {
				t.Fatalf("Git commit: %v", err)
			}
			manual := repoLocalHead(t, clone, "HEAD")
			repoAssertCommit(t, clone, manual, "manual", repoStartUnix+2)

			fourth := r.Commit(clone, map[string]string{"c.txt": "four\n"})
			repoAssertCommit(t, clone, fourth, "commit 4", repoStartUnix+3)

			if first == initial || second == first || manual == second || fourth == manual {
				t.Errorf("commit sequence did not produce distinct hashes: %q %q %q %q %q", initial, first, second, manual, fourth)
			}
			results = append(results, result{initial: initial, first: first, second: second, manual: manual, fourth: fourth})
		})
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	if results[0] != results[1] {
		t.Errorf("same steps produced different commit hashes:\nfirst:  %+v\nsecond: %+v", results[0], results[1])
	}
}

// TestRepoWorktree checks creating worktrees from existing branches and from origin/main.
func TestRepoWorktree(t *testing.T) {
	env := Setup(t)
	r := env.Repo("worktree/repo")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	local := r.Commit(clone, map[string]string{"local.txt": "local\n"})
	if got := repoOriginMain(t, clone); got != initial {
		t.Fatalf("origin/main moved to %s after local commit, want %s", got, initial)
	}
	fresh := r.Worktree(clone, "feature")
	if !filepath.IsAbs(fresh) {
		t.Fatalf("Worktree returned %q, want absolute", fresh)
	}
	if got := repoMustRawGit(t, fresh, "symbolic-ref", "--short", "HEAD"); got != "feature" {
		t.Errorf("new worktree branch = %q, want feature", got)
	}
	if got := repoLocalHead(t, fresh, "HEAD"); got != initial {
		t.Errorf("new feature branch = %s, want origin/main %s, not local main %s", got, initial, local)
	}

	inWorktree := r.Commit(fresh, map[string]string{"feature.txt": "feature\n"})
	if got := repoLocalHead(t, fresh, "HEAD"); got != inWorktree {
		t.Errorf("worktree HEAD = %s, want %s", got, inWorktree)
	}
	if got := repoLocalHead(t, clone, "refs/heads/main"); got != local {
		t.Errorf("main changed to %s after committing in worktree, want %s", got, local)
	}
	worktrees := repoMustRawGit(t, clone, "worktree", "list", "--porcelain")
	if !strings.Contains(worktrees, "worktree "+fresh) {
		t.Errorf("worktree list does not include %s:\n%s", fresh, worktrees)
	}

	if _, err := r.Git(clone, "branch", "existing", local); err != nil {
		t.Fatalf("create existing branch: %v", err)
	}
	existing := r.Worktree(clone, "existing")
	if got := repoMustRawGit(t, existing, "symbolic-ref", "--short", "HEAD"); got != "existing" {
		t.Errorf("existing worktree branch = %q, want existing", got)
	}
	if got := repoLocalHead(t, existing, "HEAD"); got != local {
		t.Errorf("existing branch commit = %s, want %s", got, local)
	}
}

// TestRepoPushLandResetTarget checks pushes, landing, forced target updates, and unchanged clone origin/main refs.
func TestRepoPushLandResetTarget(t *testing.T) {
	env := Setup(t)
	r := env.Repo("external/repo")
	c1 := r.Path()
	c2 := r.Clone("second")
	initial := repoLocalHead(t, c1, "HEAD")

	if _, err := r.Git(c1, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(c1, map[string]string{"feature.txt": "feature\n"})
	r.Push(c1, "feature")
	if got := r.RemoteHeads()["feature"]; got != feature {
		t.Errorf("RemoteHeads feature = %q, want %q", got, feature)
	}
	if got := repoOriginMain(t, c1); got != initial {
		t.Errorf("origin/main in first clone = %s, want %s", got, initial)
	}
	if got := repoOriginMain(t, c2); got != initial {
		t.Errorf("origin/main in second clone = %s, want %s", got, initial)
	}

	r.Land("feature")
	if got := r.RemoteHeads()["main"]; got != feature {
		t.Errorf("RemoteHeads main after Land = %q, want %q", got, feature)
	}
	for _, dir := range []string{c1, c2} {
		heads := repoLSRemote(t, dir)
		if heads["main"] != feature || heads["feature"] != feature {
			t.Errorf("ls-remote in %s = %v, want main and feature at %s", dir, heads, feature)
		}
		if got := repoOriginMain(t, dir); got != initial {
			t.Errorf("origin/main in %s changed to %s after Land, want %s", dir, got, initial)
		}
	}

	if _, err := r.Git(c2, "checkout", "-q", "-b", "other", initial); err != nil {
		t.Fatalf("checkout other: %v", err)
	}
	other := r.Commit(c2, map[string]string{"other.txt": "other\n"})
	r.ResetTarget(other)
	if got := r.RemoteHeads()["main"]; got != other {
		t.Errorf("RemoteHeads main after ResetTarget = %q, want %q", got, other)
	}
	for _, dir := range []string{c1, c2} {
		heads := repoLSRemote(t, dir)
		if heads["main"] != other {
			t.Errorf("ls-remote main in %s = %q, want %q", dir, heads["main"], other)
		}
		if got := repoOriginMain(t, dir); got != initial {
			t.Errorf("origin/main in %s changed to %s after ResetTarget, want %s", dir, got, initial)
		}
	}
}

// TestRepoRemoteHeadsConcurrent checks calling RemoteHeads from another goroutine while the remote changes.
func TestRepoRemoteHeadsConcurrent(t *testing.T) {
	env := Setup(t)
	r := env.Repo("concurrent/repo")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")
	if _, err := r.Git(clone, "checkout", "-q", "-b", "work"); err != nil {
		t.Fatalf("checkout work: %v", err)
	}
	work := r.Commit(clone, map[string]string{"work.txt": "work\n"})

	start := make(chan struct{})
	results := make(chan map[string]string, 10)
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-start
		for i := 0; i < 10; i++ {
			results <- r.RemoteHeads()
		}
	}()
	close(start)
	r.Push(clone, "work")
	<-done
	close(results)
	for heads := range results {
		if heads == nil {
			t.Errorf("RemoteHeads returned nil")
		}
	}
	heads := r.RemoteHeads()
	if heads["main"] != initial || heads["work"] != work {
		t.Errorf("RemoteHeads = %v, want main %s and work %s", heads, initial, work)
	}
}

// TestRepoRemoteHeadsErrorReportsWithoutFatal checks that RemoteHeads reports a missing remote with Errorf and returns an empty map.
func TestRepoRemoteHeadsErrorReportsWithoutFatal(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("heads/error")
	moved := filepath.Join(env.root, "removed-bare.git")
	if err := os.Rename(r.barePath, moved); err != nil {
		t.Fatalf("move bare repository: %v", err)
	}
	var heads map[string]string
	repoRun(func() { heads = r.RemoteHeads() })
	if !obs.didFail() {
		t.Fatalf("RemoteHeads did not report the missing remote")
	}
	if heads == nil || len(heads) != 0 {
		t.Errorf("RemoteHeads returned %v, want a non-nil empty map", heads)
	}
	if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "RemoteHeads") {
		t.Errorf("RemoteHeads failure %q does not name RemoteHeads", joined)
	}
	repoRun(func() { obs.runCleanups() })
}

// TestRepoLandNotFastForwardFails checks that Land fails the test when the move is not a fast-forward.
func TestRepoLandNotFastForwardFails(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("nof/repo")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")
	var mainCommit string
	repoRun(func() {
		mainCommit = r.Commit(clone, map[string]string{"main.txt": "main\n"})
	})
	repoRun(func() { r.Land("main") })
	repoRun(func() {
		if _, err := r.Git(clone, "checkout", "-q", "-b", "other", initial); err != nil {
			t.Fatalf("checkout other: %v", err)
		}
	})
	var other string
	repoRun(func() {
		other = r.Commit(clone, map[string]string{"other.txt": "other\n"})
	})
	if obs.didFail() {
		t.Fatalf("setting up branch failed: %v", obs.failureMessages())
	}

	before := len(obs.failureMessages())
	repoRun(func() { r.Land("other") })
	messages := obs.failureMessages()
	if len(messages) == before {
		t.Fatalf("Land of a non-fast-forward did not fail")
	}
	joined := strings.Join(messages[before:], "\n")
	if !strings.Contains(joined, "fast-forward") {
		t.Errorf("Land failure %q does not mention fast-forward", joined)
	}
	if got := repoMustRawGit(t, env.root, "--git-dir", r.barePath, "rev-parse", "refs/heads/"+repoMainBranch); got != mainCommit {
		t.Errorf("bare main = %s after rejected Land, want %s", got, mainCommit)
	}
	repoRun(func() { obs.runCleanups() })
	if got := repoMustRawGit(t, clone, "rev-parse", "refs/heads/other"); got != other {
		t.Errorf("branch other = %s, want %s", got, other)
	}
}

// TestRepoBreak checks that Break makes ls-remote fail and keeps RemoteHeads until restored.
func TestRepoBreak(t *testing.T) {
	env := Setup(t)
	r := env.Repo("break/repo")
	clone := r.Path()
	before := r.RemoteHeads()
	if _, err := r.Git(clone, "ls-remote", "--heads", "origin"); err != nil {
		t.Fatalf("ls-remote before Break: %v", err)
	}

	r.Break()
	_, stderr, err := repoRawGit(t, clone, "ls-remote", "--heads", "origin")
	if err == nil {
		t.Fatalf("ls-remote succeeded while remote was broken")
	}
	if strings.TrimSpace(stderr) == "" {
		t.Errorf("ls-remote failure had empty stderr")
	}
	if got := r.RemoteHeads(); !maps.Equal(got, before) {
		t.Errorf("RemoteHeads during Break = %v, want %v", got, before)
	}

	r.Break()
	out := repoMustRawGit(t, clone, "ls-remote", "--heads", "origin")
	if !strings.Contains(out, "refs/heads/"+repoMainBranch) {
		t.Errorf("ls-remote after restore = %q, want main", out)
	}
	if got := r.RemoteHeads(); !maps.Equal(got, before) {
		t.Errorf("RemoteHeads after restore = %v, want %v", got, before)
	}
}

// TestRepoMethodsFailWhileBroken checks that Push, Land and ResetTarget fail while the remote is broken.
func TestRepoMethodsFailWhileBroken(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("brokenmethods/repo")
	clone := r.Path()
	repoRun(func() {
		if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
			t.Fatalf("checkout feature: %v", err)
		}
	})
	var feature string
	repoRun(func() {
		feature = r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	})
	repoRun(func() { r.Push(clone, "feature") })
	if obs.didFail() {
		t.Fatalf("setup before Break failed: %v", obs.failureMessages())
	}
	repoRun(func() { r.Break() })
	before := len(obs.failureMessages())

	calls := []struct {
		name string
		fn   func()
	}{
		{"Push", func() { r.Push(clone, "feature") }},
		{"Land", func() { r.Land("feature") }},
		{"ResetTarget", func() { r.ResetTarget(feature) }},
	}
	for _, call := range calls {
		start := len(obs.failureMessages())
		repoRun(call.fn)
		messages := obs.failureMessages()
		if len(messages) == start {
			t.Errorf("%s did not fail while the remote was broken", call.name)
			continue
		}
		if !strings.Contains(strings.Join(messages[start:], "\n"), "unavailable") {
			t.Errorf("%s failure = %v, want unavailable message", call.name, messages[start:])
		}
	}
	if len(obs.failureMessages()) <= before {
		t.Fatalf("no failures recorded during Break")
	}
	if heads := r.RemoteHeads(); heads["feature"] != feature {
		t.Errorf("RemoteHeads during Break = %v, want feature %s", heads, feature)
	}
	repoRun(func() { r.Break() })
	beforeCleanup := len(obs.failureMessages())
	repoRun(func() { obs.runCleanups() })
	if messages := obs.failureMessages(); len(messages) != beforeCleanup {
		t.Errorf("cleanup after failures reported unexpected changes: %v", messages[beforeCleanup:])
	}
}

// TestRepoAutoCheckRejectsUnsanctionedChanges checks that changes outside the Repo methods fail cleanup.
func TestRepoAutoCheckRejectsUnsanctionedChanges(t *testing.T) {
	cases := []struct {
		name   string
		want   string
		change func(t *testing.T, obs *repoRecordedTB, env *Env, r *Repo)
	}{
		{
			name: "file change",
			want: "README.md",
			change: func(t *testing.T, obs *repoRecordedTB, env *Env, r *Repo) {
				repoWriteFile(t, filepath.Join(r.Path(), "README.md"), "changed\n")
			},
		},
		{
			name: "new branch",
			want: "refs/heads/extra",
			change: func(t *testing.T, obs *repoRecordedTB, env *Env, r *Repo) {
				repoMustRawGit(t, r.Path(), "branch", "extra")
			},
		},
		{
			name: "config change",
			want: "config",
			change: func(t *testing.T, obs *repoRecordedTB, env *Env, r *Repo) {
				repoMustRawGit(t, r.Path(), "config", "sandbox.test", "changed")
			},
		},
		{
			name: "fetch other branch",
			want: "refs/remotes/origin/other",
			change: func(t *testing.T, obs *repoRecordedTB, env *Env, r *Repo) {
				var second string
				repoRun(func() { second = r.Clone("second") })
				repoRun(func() {
					if _, err := r.Git(second, "checkout", "-q", "-b", "other"); err != nil {
						t.Fatalf("checkout other: %v", err)
					}
				})
				repoRun(func() {
					r.Commit(second, map[string]string{"other.txt": "other\n"})
				})
				repoRun(func() { r.Push(second, "other") })
				if obs.didFail() {
					t.Fatalf("setup before raw fetch failed: %v", obs.failureMessages())
				}
				repoMustRawGit(t, r.Path(), "fetch", "-q", "--no-write-fetch-head", "origin", "other:refs/remotes/origin/other")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obs, env := repoSetupObserved(t)
			r := env.Repo("auto/repo")
			tc.change(t, obs, env, r)
			if obs.didFail() {
				t.Fatalf("unexpected failure before cleanup: %v", obs.failureMessages())
			}
			repoRun(func() { obs.runCleanups() })
			if !obs.didFail() {
				t.Fatalf("cleanup did not report %s", tc.name)
			}
			joined := strings.Join(obs.failureMessages(), "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("cleanup report %q does not contain %q", joined, tc.want)
			}
		})
	}
}

// TestRepoAutoCheckAllowsSanctionedChanges checks that Edit, Git, target-only fetches and deleted clones do not fail cleanup.
func TestRepoAutoCheckAllowsSanctionedChanges(t *testing.T) {
	t.Run("Edit", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("allowed/edit")
		repoRun(func() {
			r.Edit(r.Path(), func() {
				repoWriteFile(t, filepath.Join(r.Path(), "edited.txt"), "edited\n")
			})
		})
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Errorf("cleanup failed after Edit: %v", obs.failureMessages())
		}
	})

	t.Run("Git", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("allowed/git")
		repoRun(func() {
			if _, err := r.Git(r.Path(), "branch", "via-git"); err != nil {
				t.Fatalf("Git branch: %v", err)
			}
		})
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Errorf("cleanup failed after Git: %v", obs.failureMessages())
		}
	})

	t.Run("fetch target branch", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("allowed/fetch")
		first := r.Path()
		var second string
		repoRun(func() { second = r.Clone("second") })
		repoRun(func() {
			if _, err := r.Git(second, "checkout", "-q", "-b", "work"); err != nil {
				t.Fatalf("checkout work: %v", err)
			}
		})
		var work string
		repoRun(func() {
			work = r.Commit(second, map[string]string{"work.txt": "work\n"})
		})
		repoRun(func() { r.Land("work") })
		if obs.didFail() {
			t.Fatalf("setup for target fetch failed: %v", obs.failureMessages())
		}
		repoMustRawGit(t, first, "fetch", "-q", "--no-write-fetch-head", "origin", "main:refs/remotes/origin/main")
		if got := repoOriginMain(t, first); got != work {
			t.Fatalf("origin/main after fetch = %s, want %s", got, work)
		}
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Errorf("cleanup failed after fetching only the target branch: %v", obs.failureMessages())
		}
	})

	t.Run("deleted clone", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("allowed/deleted")
		var second string
		repoRun(func() { second = r.Clone("gone") })
		if err := os.RemoveAll(second); err != nil {
			t.Fatalf("remove clone: %v", err)
		}
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Errorf("cleanup failed after deleting a clone directory: %v", obs.failureMessages())
		}
	})

	t.Run("fetch target branch in cloned clone", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("allowed/fetch-clone")
		var second string
		repoRun(func() { second = r.Clone("second") })
		repoRun(func() {
			if _, err := r.Git(second, "checkout", "-q", "-b", "work"); err != nil {
				t.Fatalf("checkout work: %v", err)
			}
		})
		var work string
		repoRun(func() { work = r.Commit(second, map[string]string{"work.txt": "work\n"}) })
		repoRun(func() { r.Land("work") })
		if obs.didFail() {
			t.Fatalf("setup for target fetch failed: %v", obs.failureMessages())
		}
		const originHeadRef = "refs/remotes/origin/HEAD"
		if got := repoMustRawGit(t, second, "symbolic-ref", originHeadRef); got != "refs/remotes/origin/main" {
			t.Fatalf("origin/HEAD points to %q, want refs/remotes/origin/main", got)
		}
		beforeResolved := repoMustRawGit(t, second, "rev-parse", originHeadRef)
		repoMustRawGit(t, second, "fetch", "-q", "--no-write-fetch-head", "origin", "main:refs/remotes/origin/main")
		if got := repoMustRawGit(t, second, "rev-parse", originHeadRef); got != work || got == beforeResolved {
			t.Fatalf("origin/HEAD resolved %s -> %s, want %s", beforeResolved, got, work)
		}
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Errorf("cleanup failed after fetching only the target branch in a cloned clone: %v", obs.failureMessages())
		}
	})
}

// TestRepoGitEnvIgnoresInjectedGitVars checks that repo git processes ignore inherited identity variables.
func TestRepoGitEnvIgnoresInjectedGitVars(t *testing.T) {
	env := Setup(t)
	r := env.Repo("env/injected")
	clone := r.Path()
	for key, value := range map[string]string{
		"GIT_AUTHOR_NAME":     "Injected",
		"GIT_AUTHOR_EMAIL":    "injected@example.com",
		"GIT_AUTHOR_DATE":     "2030-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME":  "Injected",
		"GIT_COMMITTER_EMAIL": "injected@example.com",
		"GIT_COMMITTER_DATE":  "2030-01-01T00:00:00Z",
	} {
		t.Setenv(key, value)
	}
	commit := r.Commit(clone, map[string]string{"env.txt": "env\n"})
	repoAssertCommit(t, clone, commit, "commit 2", repoStartUnix+1)
	if _, err := r.Git(clone, "commit", "--allow-empty", "-q", "-m", "manual"); err != nil {
		t.Fatalf("Git commit: %v", err)
	}
	manual := repoLocalHead(t, clone, "HEAD")
	repoAssertCommit(t, clone, manual, "manual", repoStartUnix+1)
}

// TestRepoEditChecksBaselineBeforeChange checks that Edit reports an earlier outside change without running change.
func TestRepoEditChecksBaselineBeforeChange(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("edit/check")
	repoWriteFile(t, filepath.Join(r.Path(), "README.md"), "changed outside\n")

	ran := false
	repoRun(func() {
		r.Edit(r.Path(), func() { ran = true })
	})
	if !obs.didFail() {
		t.Fatalf("Edit did not report the earlier outside change")
	}
	if ran {
		t.Errorf("Edit ran change after the baseline check failed")
	}
	joined := strings.Join(obs.failureMessages(), "\n")
	if !strings.Contains(joined, "README.md") {
		t.Errorf("Edit failure %q does not mention README.md", joined)
	}
	repoRun(func() { obs.runCleanups() })
}

// TestRepoGitAndMethodErrors checks that Git returns stderr and methods fail the test with stderr.
func TestRepoGitAndMethodErrors(t *testing.T) {
	t.Run("Git error includes stderr", func(t *testing.T) {
		env := Setup(t)
		r := env.Repo("errors/git")
		out, err := r.Git(r.Path(), "checkout", "does-not-exist")
		if err == nil {
			t.Fatalf("Git checkout of a missing path succeeded: %q", out)
		}
		text := err.Error()
		if !strings.Contains(text, "error:") || !strings.Contains(text, "does-not-exist") {
			t.Errorf("Git error %q does not contain git stderr", text)
		}
	})

	t.Run("method failure includes stderr", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("errors/method")
		repoRun(func() { r.Push(r.Path(), "missing-branch") })
		if !obs.didFail() {
			t.Fatalf("Push of a missing branch did not fail")
		}
		joined := strings.Join(obs.failureMessages(), "\n")
		if !strings.Contains(joined, "error:") || !strings.Contains(joined, "missing-branch") {
			t.Errorf("Push failure %q does not contain git stderr", joined)
		}
		repoRun(func() { obs.runCleanups() })
	})
}

// TestRepoGitOnBareSkipsCloneCheck checks that Git in the bare repository does not compare it as a clone.
func TestRepoGitOnBareSkipsCloneCheck(t *testing.T) {
	env := Setup(t)
	r := env.Repo("bare/repo")
	initial := repoLocalHead(t, r.Path(), "HEAD")
	if _, err := r.Git(r.barePath, "update-ref", "refs/heads/bareonly", initial); err != nil {
		t.Fatalf("Git on bare repository: %v", err)
	}
	if got := r.RemoteHeads()["bareonly"]; got != initial {
		t.Errorf("RemoteHeads bareonly = %q, want %q", got, initial)
	}
}

// TestRepoScenarioForcePushBack checks the fixed case where a mistaken force push leaves the target branch and is later restored.
func TestRepoScenarioForcePushBack(t *testing.T) {
	env := Setup(t)
	r := env.Repo("scenario/force")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")
	commit := r.Commit(clone, map[string]string{"README.md": "second\n"})
	r.Land("main")
	if got := r.RemoteHeads()["main"]; got != commit {
		t.Fatalf("main after Land = %s, want %s", got, commit)
	}

	r.ResetTarget(initial)
	if got := r.RemoteHeads()["main"]; got != initial {
		t.Fatalf("main after mistaken force push = %s, want %s", got, initial)
	}
	if got := repoLSRemote(t, clone)["main"]; got != initial {
		t.Errorf("ls-remote main after mistaken force push = %s, want %s", got, initial)
	}

	r.ResetTarget(commit)
	if got := r.RemoteHeads()["main"]; got != commit {
		t.Fatalf("main after pushing back = %s, want %s", got, commit)
	}
	if got := repoLSRemote(t, clone)["main"]; got != commit {
		t.Errorf("ls-remote main after pushing back = %s, want %s", got, commit)
	}
	if got := repoOriginMain(t, clone); got != initial {
		t.Errorf("origin/main = %s, want unchanged %s", got, initial)
	}
}

// TestRepoScenarioUnpushedBranchLands checks the fixed case where an unpushed branch in an unregistered clone lands as a segment.
func TestRepoScenarioUnpushedBranchLands(t *testing.T) {
	env := Setup(t)
	r := env.Repo("scenario/unpushed")
	registered := r.Path()
	other := r.Clone("unregistered")
	initial := repoLocalHead(t, registered, "HEAD")

	if _, err := r.Git(other, "checkout", "-q", "-b", "work"); err != nil {
		t.Fatalf("checkout work: %v", err)
	}
	commit := r.Commit(other, map[string]string{"work.txt": "work\n"})
	heads := r.RemoteHeads()
	if _, ok := heads["work"]; ok {
		t.Fatalf("unpushed branch appears in RemoteHeads: %v", heads)
	}
	if _, _, err := repoRawGit(t, registered, "show-ref", "--verify", "--quiet", "refs/heads/work"); err == nil {
		t.Fatalf("branch work exists in the registered clone")
	}

	r.Land("work")
	heads = r.RemoteHeads()
	if heads["main"] != commit {
		t.Errorf("main after Land = %q, want %q", heads["main"], commit)
	}
	if _, ok := heads["work"]; ok {
		t.Errorf("Land pushed branch work to the remote: %v", heads)
	}
	for _, dir := range []string{registered, other} {
		if got := repoLSRemote(t, dir)["main"]; got != commit {
			t.Errorf("ls-remote main in %s = %s, want %s", dir, got, commit)
		}
		if got := repoOriginMain(t, dir); got != initial {
			t.Errorf("origin/main in %s = %s, want unchanged %s", dir, got, initial)
		}
	}
	if got := repoLocalHead(t, other, "refs/heads/work"); got != commit {
		t.Errorf("local work branch = %s, want %s", got, commit)
	}
}

// TestRepoScenarioForceWithLeaseRejected checks the fixed case where an elsewhere push makes force-with-lease fail.
func TestRepoScenarioForceWithLeaseRejected(t *testing.T) {
	env := Setup(t)
	r := env.Repo("scenario/lease")
	first := r.Path()
	second := r.Clone("second")
	initial := repoLocalHead(t, first, "HEAD")

	if _, err := r.Git(first, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature in first clone: %v", err)
	}
	firstCommit := r.Commit(first, map[string]string{"feature.txt": "first\n"})
	r.Push(first, "feature")

	if _, err := r.Git(second, "fetch", "-q", "--no-write-fetch-head", "origin", "feature:refs/remotes/origin/feature"); err != nil {
		t.Fatalf("fetch feature in second clone: %v", err)
	}
	if _, err := r.Git(second, "checkout", "-q", "-b", "feature", "origin/feature"); err != nil {
		t.Fatalf("checkout feature in second clone: %v", err)
	}
	elsewhere := r.Commit(second, map[string]string{"elsewhere.txt": "elsewhere\n"})
	r.Push(second, "feature")

	local := r.Commit(first, map[string]string{"local.txt": "local\n"})
	out, err := r.Git(first, "push", "--force-with-lease", "origin", "refs/heads/feature:refs/heads/feature")
	if err == nil {
		t.Fatalf("force-with-lease push succeeded: %q", out)
	}
	text := err.Error()
	if !strings.Contains(text, "stale info") && !strings.Contains(text, "rejected") {
		t.Errorf("force-with-lease error %q does not mention rejection", text)
	}
	heads := r.RemoteHeads()
	if heads["feature"] != elsewhere {
		t.Errorf("remote feature = %q, want elsewhere commit %q", heads["feature"], elsewhere)
	}
	repoMustRawGit(t, env.root, "--git-dir", r.barePath, "cat-file", "-e", elsewhere+"^{commit}")
	if got := repoLocalHead(t, first, "refs/heads/feature"); got != local {
		t.Errorf("local feature = %s, want %s", got, local)
	}
	if got := repoLocalHead(t, first, "refs/remotes/origin/feature"); got != firstCommit {
		t.Errorf("first clone origin/feature = %s, want stale %s", got, firstCommit)
	}
	if got := repoLocalHead(t, second, "refs/heads/feature"); got != elsewhere {
		t.Errorf("second clone feature = %s, want %s", got, elsewhere)
	}
	if initial == elsewhere {
		t.Errorf("elsewhere commit unexpectedly equals initial commit")
	}
}

// TestRepoScenarioTargetRewriteOldCommits checks the fixed case where the target branch is rewritten and old commits are cleaned in one clone but remain in another.
func TestRepoScenarioTargetRewriteOldCommits(t *testing.T) {
	env := Setup(t)
	r := env.Repo("scenario/rewrite")
	registered := r.Path()
	initial := repoLocalHead(t, registered, "HEAD")
	oldCommit := r.Commit(registered, map[string]string{"old.txt": "old\n"})
	r.Land("main")

	oldClone := r.Clone("oldclone")
	if got := repoLocalHead(t, oldClone, "HEAD"); got != oldCommit {
		t.Fatalf("old clone HEAD = %s, want %s", got, oldCommit)
	}

	if _, err := r.Git(registered, "checkout", "-q", "-b", "rewrite", initial); err != nil {
		t.Fatalf("checkout rewrite: %v", err)
	}
	newCommit := r.Commit(registered, map[string]string{"new.txt": "new\n"})
	r.ResetTarget(newCommit)
	if got := r.RemoteHeads()["main"]; got != newCommit {
		t.Fatalf("remote main = %s, want %s", got, newCommit)
	}

	steps := [][]string{
		{"fetch", "-q", "--no-write-fetch-head", "origin", "+main:refs/remotes/origin/main"},
		{"checkout", "-q", "-B", "main", "origin/main"},
		{"reflog", "expire", "--expire=now", "--all"},
		{"gc", "--prune=now", "--quiet"},
	}
	for _, args := range steps {
		if _, err := r.Git(oldClone, args...); err != nil {
			t.Fatalf("git %s in old clone: %v", strings.Join(args, " "), err)
		}
	}
	if _, _, err := repoRawGit(t, oldClone, "cat-file", "-e", oldCommit+"^{commit}"); err == nil {
		t.Errorf("old commit %s still exists in the cleaned clone", oldCommit)
	}
	repoMustRawGit(t, registered, "cat-file", "-e", oldCommit+"^{commit}")
	if got := repoLocalHead(t, oldClone, "HEAD"); got != newCommit {
		t.Errorf("cleaned clone HEAD = %s, want %s", got, newCommit)
	}
	if got := repoOriginMain(t, registered); got != initial {
		t.Errorf("registered clone origin/main = %s, want unchanged %s", got, initial)
	}
}

func repoRequireNoFailure(t *testing.T, obs *repoRecordedTB, what string) {
	t.Helper()
	if obs.didFail() {
		t.Fatalf("%s failed: %v", what, obs.failureMessages())
	}
}

func repoRequireCleanupNoChange(t *testing.T, obs *repoRecordedTB) {
	t.Helper()
	before := len(obs.failureMessages())
	repoRun(func() { obs.runCleanups() })
	if messages := obs.failureMessages(); len(messages) != before {
		t.Errorf("cleanup reported unexpected changes: %v", messages[before:])
	}
}

func repoRequireCleanupFailure(t *testing.T, obs *repoRecordedTB, want ...string) string {
	t.Helper()
	before := len(obs.failureMessages())
	repoRun(func() { obs.runCleanups() })
	messages := obs.failureMessages()
	if len(messages) == before {
		t.Fatalf("cleanup did not report a change")
	}
	joined := strings.Join(messages[before:], "\n")
	for _, text := range want {
		if !strings.Contains(joined, text) {
			t.Errorf("cleanup report %q does not contain %q", joined, text)
		}
	}
	return joined
}

// TestRepoAutoCheckMovedAndBuiltClones checks that moved clones and clones created through Git are checked at their new paths.
func TestRepoAutoCheckMovedAndBuiltClones(t *testing.T) {
	obs, env := repoSetupObserved(t)
	movedRepo := env.Repo("moved/repo")
	var moved string
	t.Run("moved clone", func(t *testing.T) {
		var clone string
		repoRun(func() { clone = movedRepo.Clone("second") })
		moved = filepath.Join(env.root, "second-moved")
		repoRun(func() {
			movedRepo.Edit(clone, func() {
				if err := os.Rename(clone, moved); err != nil {
					t.Fatalf("move clone: %v", err)
				}
			})
		})
		repoRequireNoFailure(t, obs, "moving the clone")
		repoRun(func() {
			movedRepo.Edit(moved, func() {
				repoWriteFile(t, filepath.Join(moved, "registered.txt"), "registered\n")
			})
		})
		repoRequireNoFailure(t, obs, "recording the moved clone")
	})

	bareRepo := env.Repo("bareclone/repo")
	bare := filepath.Join(env.root, "bare-copy")
	t.Run("bare clone", func(t *testing.T) {
		repoRun(func() {
			if _, err := bareRepo.Git(env.root, "clone", "-q", "--bare", repoOriginURLFor(bareRepo.project), bare); err != nil {
				t.Fatalf("clone --bare: %v", err)
			}
		})
		repoRequireNoFailure(t, obs, "creating the bare clone")
		if got := repoMustRawGit(t, bare, "rev-parse", "--is-bare-repository"); got != "true" {
			t.Fatalf("bare clone reports bare=%q, want true", got)
		}
		repoRun(func() {
			if _, err := bareRepo.Git(bare, "branch", "recorded", "main"); err != nil {
				t.Fatalf("record bare clone: %v", err)
			}
		})
		repoRequireNoFailure(t, obs, "recording the bare clone")
	})

	shallowRepo := env.Repo("shallow/repo")
	shallow := filepath.Join(env.root, "shallow-copy")
	t.Run("shallow clone", func(t *testing.T) {
		repoRun(func() {
			if _, err := shallowRepo.Git(env.root, "clone", "-q", "--depth=1", repoOriginURLFor(shallowRepo.project), shallow); err != nil {
				t.Fatalf("shallow clone: %v", err)
			}
		})
		repoRequireNoFailure(t, obs, "creating the shallow clone")
		if _, err := os.Stat(filepath.Join(shallow, ".git", "shallow")); err != nil {
			t.Fatalf("clone is not shallow: %v", err)
		}
		repoRun(func() {
			if _, err := shallowRepo.Git(shallow, "branch", "recorded", "HEAD"); err != nil {
				t.Fatalf("record shallow clone: %v", err)
			}
		})
		repoRequireNoFailure(t, obs, "recording the shallow clone")
	})

	repoWriteFile(t, filepath.Join(moved, "README.md"), "changed outside\n")
	repoMustRawGit(t, bare, "branch", "svc", "main")
	repoMustRawGit(t, shallow, "branch", "svc", "HEAD")
	joined := repoRequireCleanupFailure(t, obs, moved, bare, shallow, "README.md", "svc")
	if strings.Contains(joined, "registered.txt") {
		t.Errorf("cleanup reported the Edit that registered the moved clone: %s", joined)
	}
	if strings.Contains(joined, "recorded") {
		t.Errorf("cleanup reported the Git call that recorded a clone: %s", joined)
	}
}

// TestRepoCloneReplacesRecordAtSamePath checks that recloning into a recorded path replaces its old baseline.
func TestRepoCloneReplacesRecordAtSamePath(t *testing.T) {
	obs, env := repoSetupObserved(t)
	var firstProjectClone, second string
	t.Run("reclone passes", func(t *testing.T) {
		r := env.Repo("reclone/repo")
		firstProjectClone = r.Path()
		first := firstProjectClone
		repoRun(func() { second = r.Clone("second") })
		repoRun(func() { r.Commit(second, map[string]string{"old.txt": "old\n"}) })
		repoRun(func() {
			r.Edit(second, func() {
				if err := os.RemoveAll(second); err != nil {
					t.Fatalf("remove clone: %v", err)
				}
			})
		})
		repoRequireNoFailure(t, obs, "removing the clone")
		var advanced string
		repoRun(func() { advanced = r.Commit(first, map[string]string{"main.txt": "main\n"}) })
		repoRun(func() { r.Land("main") })
		repoRequireNoFailure(t, obs, "advancing main")
		var again string
		repoRun(func() { again = r.Clone("second") })
		repoRequireNoFailure(t, obs, "recloning at the same path")
		if again != second {
			t.Fatalf("reclone path = %q, want %q", again, second)
		}
		if got := repoOriginMain(t, again); got != advanced {
			t.Fatalf("recloned origin/main = %s, want %s", got, advanced)
		}
		repoRun(func() { r.Commit(again, map[string]string{"new.txt": "new\n"}) })
		repoRun(func() {
			if _, err := r.Git(again, "branch", "via-git"); err != nil {
				t.Fatalf("Git branch in replacement clone: %v", err)
			}
		})
		repoRequireNoFailure(t, obs, "Commit and Git in the replacement clone")
	})

	var outside string
	t.Run("external change after reclone fails", func(t *testing.T) {
		r := env.Repo("reclone/outside")
		repoRun(func() { outside = r.Clone("second") })
		repoRun(func() {
			r.Edit(outside, func() {
				if err := os.RemoveAll(outside); err != nil {
					t.Fatalf("remove clone: %v", err)
				}
			})
		})
		repoRun(func() { _ = r.Clone("second") })
		repoRequireNoFailure(t, obs, "recloning at the same path")
		repoWriteFile(t, filepath.Join(outside, "README.md"), "changed outside\n")
	})
	joined := repoRequireCleanupFailure(t, obs, outside)
	if strings.Contains(joined, firstProjectClone) {
		t.Errorf("cleanup reported the replacement clone that stayed clean: %s", joined)
	}
}

// TestRepoAutoCheckEditUnopenableCloneStaysClean checks that Edit can move or corrupt .git without failing cleanup.
func TestRepoAutoCheckEditUnopenableCloneStaysClean(t *testing.T) {
	t.Run("moved .git", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("unopenable/moved")
		clone := r.Path()
		saved := filepath.Join(env.root, "saved-git-dir")
		repoRun(func() {
			r.Edit(clone, func() {
				if err := os.Rename(filepath.Join(clone, ".git"), saved); err != nil {
					t.Fatalf("move .git: %v", err)
				}
			})
		})
		repoRequireNoFailure(t, obs, "Edit moving .git")
		repoRequireCleanupNoChange(t, obs)
	})

	t.Run("corrupted .git", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("unopenable/corrupt")
		clone := r.Path()
		saved := filepath.Join(env.root, "saved-git-dir-corrupt")
		repoRun(func() {
			r.Edit(clone, func() {
				if err := os.Rename(filepath.Join(clone, ".git"), saved); err != nil {
					t.Fatalf("move .git: %v", err)
				}
				if err := os.WriteFile(filepath.Join(clone, ".git"), []byte("corrupt\n"), 0o600); err != nil {
					t.Fatalf("write corrupt .git: %v", err)
				}
			})
		})
		repoRequireNoFailure(t, obs, "Edit corrupting .git")
		repoRequireCleanupNoChange(t, obs)
	})
}

// TestRepoAutoCheckUnopenableCloneOutsideEditFails checks that a clone broken outside Edit fails cleanup.
func TestRepoAutoCheckUnopenableCloneOutsideEditFails(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("unopenable/outside")
	clone := r.Path()
	saved := filepath.Join(env.root, "saved-outside-git")
	if err := os.Rename(filepath.Join(clone, ".git"), saved); err != nil {
		t.Fatalf("move .git: %v", err)
	}
	repoRequireCleanupFailure(t, obs, clone)
}

// TestRepoAutoCheckContinuesAfterBrokenClone checks that one clone that cannot be snapshotted does not stop other clone checks.
func TestRepoAutoCheckContinuesAfterBrokenClone(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("unopenable/continue")
	first := r.Path()
	var second string
	repoRun(func() { second = r.Clone("second") })
	repoRequireNoFailure(t, obs, "creating the second clone")
	saved := filepath.Join(env.root, "saved-continue-git")
	if err := os.Rename(filepath.Join(first, ".git"), saved); err != nil {
		t.Fatalf("move .git: %v", err)
	}
	repoWriteFile(t, filepath.Join(second, "README.md"), "changed outside\n")
	repoRequireCleanupFailure(t, obs, first, second, "README.md")
}

// TestRepoMultipleProjectsInOneEnv checks that worktree and relative clone paths do not collide across projects.
func TestRepoMultipleProjectsInOneEnv(t *testing.T) {
	obs, env := repoSetupObserved(t)
	a := env.Repo("own/a")
	b := env.Repo("own/b")
	var wtA, wtB, aSecond, bSecond, aOwn, bOwn string
	repoRun(func() { wtA = a.Worktree(a.Path(), "w") })
	repoRun(func() { wtB = b.Worktree(b.Path(), "w") })
	repoRun(func() { aSecond = a.Clone("second") })
	repoRun(func() { bSecond = b.Clone("second") })
	repoRun(func() { aOwn = a.Clone("own") })
	repoRun(func() { bOwn = b.Clone("own") })
	repoRequireNoFailure(t, obs, "using Repo methods on two projects")
	seen := make(map[string]bool)
	for _, path := range []string{a.Path(), wtA, aSecond, aOwn, b.Path(), wtB, bSecond, bOwn} {
		if path == "" {
			t.Fatalf("Repo method returned an empty path")
		}
		if seen[path] {
			t.Errorf("Repo methods returned duplicate path %q", path)
		}
		seen[path] = true
	}
	repoRequireCleanupNoChange(t, obs)
}

// TestRepoDisablesAutoMaintenance checks that sandbox-managed repositories have
// auto maintenance disabled and that a commit creating enough loose objects to
// pass the default gc.auto threshold leaves no maintenance lock files and
// passes the read-only check.
func TestRepoDisablesAutoMaintenance(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("maintenance/repo")
	clone := r.Path()
	other := r.Clone("second")
	wt := r.Worktree(clone, "feature")
	barePath := filepath.Join(env.bareDir, "maintenance", "repo.git")

	checkConfig := func(args []string, want map[string]string, where string) {
		for key, expected := range want {
			out, stderr, err := repoRawGit(t, env.root, append(args, "config", "--get", key)...)
			if err != nil {
				t.Errorf("%s %s: %v\n%s", where, key, err, strings.TrimSpace(stderr))
				continue
			}
			if got := strings.TrimSpace(out); got != expected {
				t.Errorf("%s %s = %q, want %q", where, key, got, expected)
			}
		}
	}
	wantConfig := map[string]string{"maintenance.auto": "false", "gc.auto": "0"}
	for _, dir := range []string{clone, other, wt} {
		checkConfig([]string{"-C", dir}, wantConfig, dir)
	}
	checkConfig([]string{"--git-dir", barePath}, wantConfig, barePath)

	// Git samples the objects/17 bucket against gc.auto/256, so 30 objects
	// with that hash prefix trigger auto maintenance under the default
	// gc.auto threshold.
	files := make(map[string]string, 30)
	for i := 0; len(files) < 30; i++ {
		content := fmt.Sprintf("bucket17-%d\n", i)
		sum := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content)))
		if fmt.Sprintf("%x", sum)[:2] != "17" {
			continue
		}
		files[fmt.Sprintf("files/f%02d.txt", len(files))] = content
	}
	lockPaths := []string{
		filepath.Join(clone, ".git", "gc.pid"),
		filepath.Join(clone, ".git", "objects", "maintenance.lock"),
		filepath.Join(barePath, "gc.pid"),
		filepath.Join(barePath, "objects", "maintenance.lock"),
	}
	var lockMu sync.Mutex
	var locks []string
	recordLocks := func() {
		for _, path := range lockPaths {
			if _, err := os.Stat(path); err == nil {
				lockMu.Lock()
				found := false
				for _, seen := range locks {
					if seen == path {
						found = true
						break
					}
				}
				if !found {
					locks = append(locks, path)
				}
				lockMu.Unlock()
			}
		}
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			recordLocks()
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()

	var commit string
	repoRun(func() { commit = r.Commit(clone, files) })
	repoRun(func() { r.Push(clone, "main") })
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		recordLocks()
		lockMu.Lock()
		found := len(locks) > 0
		lockMu.Unlock()
		if found {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(stop)
	wg.Wait()
	repoAssertHex40(t, "commit", commit)

	lockMu.Lock()
	seen := append([]string(nil), locks...)
	lockMu.Unlock()
	for _, path := range seen {
		t.Errorf("maintenance lock file appeared: %s", path)
	}
	repoRequireNoFailure(t, obs, "committing and pushing enough objects to trigger auto maintenance")
	repoRequireCleanupNoChange(t, obs)
}

// TestRepoUsesSetupGitPath checks that Repo methods and automatic checks use the git path found by Setup.
func TestRepoUsesSetupGitPath(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("savedgit/repo")
	clone := r.Path()
	wrapperDir := t.TempDir()
	marker := filepath.Join(wrapperDir, "called")
	script := filepath.Join(wrapperDir, "git")
	body := "#!/bin/sh\nprintf 'called\\n' >> " + envShellQuote(marker) + "\necho 'wrapper git must not run' >&2\nexit 99\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write wrapper git: %v", err)
	}
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got, err := exec.LookPath("git"); err != nil || got != script {
		t.Fatalf("LookPath(git) = %q, %v; want %q", got, err, script)
	}
	var commit string
	repoRun(func() { commit = r.Commit(clone, map[string]string{"saved.txt": "saved\n"}) })
	repoRequireNoFailure(t, obs, "Commit with wrapper git in PATH")
	repoAssertHex40(t, "commit", commit)
	repoRun(func() { r.Land("main") })
	repoRequireNoFailure(t, obs, "Land with wrapper git in PATH")
	if got := r.RemoteHeads()["main"]; got != commit {
		t.Errorf("RemoteHeads main = %q, want %q", got, commit)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("wrapper git ran during Commit or Land")
	}
	beforeCleanup := len(obs.failureMessages())
	repoRun(func() { obs.runCleanups() })
	if messages := obs.failureMessages(); len(messages) != beforeCleanup {
		t.Errorf("cleanup with wrapper git in PATH reported: %v", messages[beforeCleanup:])
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("wrapper git ran during cleanup")
	}
}

// TestRepoAutoCheckChecksEveryClone checks that cleanup reports outside changes in every recorded clone.
func TestRepoAutoCheckChecksEveryClone(t *testing.T) {
	obs, env := repoSetupObserved(t)
	var second, wt, clone string
	t.Run("cloned clone", func(t *testing.T) {
		r := env.Repo("every/clone")
		repoRun(func() { second = r.Clone("second") })
		repoRequireNoFailure(t, obs, "creating the second clone")
		repoWriteFile(t, filepath.Join(second, "README.md"), "changed outside\n")
	})

	t.Run("cloned clone worktree", func(t *testing.T) {
		r := env.Repo("every/worktree")
		var localSecond string
		repoRun(func() { localSecond = r.Clone("second") })
		repoRun(func() { wt = r.Worktree(localSecond, "feature") })
		repoRequireNoFailure(t, obs, "creating the second clone and its worktree")
		repoWriteFile(t, filepath.Join(wt, "README.md"), "changed outside\n")
	})

	t.Run("another project clone", func(t *testing.T) {
		_ = env.Repo("every/one")
		other := env.Repo("every/two")
		clone = other.Path()
		repoWriteFile(t, filepath.Join(clone, "README.md"), "changed outside\n")
	})
	joined := repoRequireCleanupFailure(t, obs, second, wt, clone, "README.md")
	for _, path := range []string{second, wt, clone} {
		if !strings.Contains(joined, path) {
			t.Errorf("cleanup report does not contain %s: %s", path, joined)
		}
	}
}

// TestRepoEditNestedMethods checks that methods called inside an outer Edit do not compare against the old baseline.
func TestRepoEditNestedMethods(t *testing.T) {
	obs, env := repoSetupObserved(t)
	t.Run("Git inside Edit", func(t *testing.T) {
		r := env.Repo("nested/git")
		clone := r.Path()
		repoRun(func() {
			r.Edit(clone, func() {
				repoWriteFile(t, filepath.Join(clone, "nested.txt"), "nested\n")
				if _, err := r.Git(clone, "add", "nested.txt"); err != nil {
					t.Fatalf("Git inside Edit: %v", err)
				}
			})
		})
		repoRequireNoFailure(t, obs, "Git inside Edit")
	})

	t.Run("Commit inside Edit", func(t *testing.T) {
		r := env.Repo("nested/commit")
		clone := r.Path()
		repoRun(func() {
			r.Edit(clone, func() {
				repoWriteFile(t, filepath.Join(clone, "staged.txt"), "staged\n")
				r.Commit(clone, map[string]string{"committed.txt": "committed\n"})
			})
		})
		repoRequireNoFailure(t, obs, "Commit inside Edit")
	})

	var clone string
	t.Run("external change after nested Edit fails", func(t *testing.T) {
		r := env.Repo("nested/outside")
		clone = r.Path()
		repoRun(func() {
			r.Edit(clone, func() {
				repoWriteFile(t, filepath.Join(clone, "nested.txt"), "nested\n")
				if _, err := r.Git(clone, "add", "nested.txt"); err != nil {
					t.Fatalf("Git inside Edit: %v", err)
				}
			})
		})
		repoRequireNoFailure(t, obs, "Git inside Edit")
		repoWriteFile(t, filepath.Join(clone, "outside.txt"), "outside\n")
	})
	joined := repoRequireCleanupFailure(t, obs, clone, "outside.txt")
	for _, unexpected := range []string{"nested.txt", "staged.txt", "committed.txt"} {
		if strings.Contains(joined, unexpected) {
			t.Errorf("cleanup reported %s from a nested Edit: %s", unexpected, joined)
		}
	}
}

// TestRepoEditRefreshAfterGoexit checks that a change stopped by t.Fatal still refreshes the baseline.
func TestRepoEditRefreshAfterGoexit(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("edit/goexit")
	clone := r.Path()
	repoRun(func() {
		r.Edit(clone, func() {
			repoWriteFile(t, filepath.Join(clone, "inside.txt"), "inside\n")
			obs.Fatalf("stop inside edit")
		})
	})
	messages := obs.failureMessages()
	if len(messages) != 1 || !strings.Contains(messages[0], "stop inside edit") {
		t.Fatalf("messages = %v, want only the injected failure", messages)
	}
	beforeCleanup := len(messages)
	repoRun(func() { obs.runCleanups() })
	if after := obs.failureMessages(); len(after) != beforeCleanup {
		t.Errorf("cleanup after Goexit in Edit reported: %v", after[beforeCleanup:])
	}
}

// TestRepoEditMissingWorktreeRestored checks that Edit finds a recorded worktree even while its directory is missing.
func TestRepoEditMissingWorktreeRestored(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("worktree/restore")
	var wt string
	repoRun(func() { wt = r.Worktree(r.Path(), "x") })
	moved := wt + ".moved"
	repoRun(func() {
		r.Edit(wt, func() {
			if err := os.Rename(wt, moved); err != nil {
				t.Fatalf("move worktree: %v", err)
			}
		})
	})
	repoRequireNoFailure(t, obs, "moving the worktree")
	repoRun(func() {
		r.Edit(wt, func() {
			if err := os.Rename(moved, wt); err != nil {
				t.Fatalf("restore worktree: %v", err)
			}
		})
	})
	repoRequireNoFailure(t, obs, "restoring the worktree")
	repoRequireCleanupNoChange(t, obs)
}

// TestRepoLandAmbiguousBranchFails checks that Land fails when a branch resolves to different commits in different clones.
func TestRepoLandAmbiguousBranchFails(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("land/ambiguous")
	first := r.Path()
	var second string
	repoRun(func() { second = r.Clone("second") })
	repoRun(func() {
		if _, err := r.Git(first, "checkout", "-q", "-b", "feature"); err != nil {
			t.Fatalf("checkout feature in first clone: %v", err)
		}
	})
	var c1 string
	repoRun(func() { c1 = r.Commit(first, map[string]string{"feature.txt": "first\n"}) })
	repoRun(func() { r.Push(first, "feature") })
	repoRun(func() {
		if _, err := r.Git(second, "fetch", "-q", "--no-write-fetch-head", "origin", "feature:refs/remotes/origin/feature"); err != nil {
			t.Fatalf("fetch feature in second clone: %v", err)
		}
	})
	repoRun(func() {
		if _, err := r.Git(second, "checkout", "-q", "-b", "feature", "origin/feature"); err != nil {
			t.Fatalf("checkout feature in second clone: %v", err)
		}
	})
	var c2 string
	repoRun(func() { c2 = r.Commit(second, map[string]string{"second.txt": "second\n"}) })
	repoRequireNoFailure(t, obs, "setting up divergent feature branches")
	initial := r.RemoteHeads()["main"]
	before := len(obs.failureMessages())
	repoRun(func() { r.Land("feature") })
	messages := obs.failureMessages()
	if len(messages) == before {
		t.Fatalf("Land of an ambiguous branch did not fail")
	}
	joined := strings.Join(messages[before:], "\n")
	for _, want := range []string{"feature", first, c1, second, c2} {
		if !strings.Contains(joined, want) {
			t.Errorf("Land failure %q does not contain %q", joined, want)
		}
	}
	if got := r.RemoteHeads()["main"]; got != initial {
		t.Errorf("RemoteHeads main = %q after failed Land, want %q", got, initial)
	}
	beforeSHA := len(obs.failureMessages())
	repoRun(func() { r.Land(c2) })
	if after := obs.failureMessages(); len(after) != beforeSHA {
		t.Errorf("Land of full commit hash failed: %v", after[beforeSHA:])
	}
	if got := r.RemoteHeads()["main"]; got != c2 {
		t.Errorf("RemoteHeads main after Land(full hash) = %q, want %q", got, c2)
	}
	repoRun(func() { obs.runCleanups() })
	if after := obs.failureMessages(); len(after) != beforeSHA {
		t.Errorf("cleanup reported unexpected changes: %v", after[beforeSHA:])
	}
}

// TestRepoGitDoesNotStartCallerEditor checks that rebase --continue uses a no-op editor instead of the caller's editor.
func TestRepoGitDoesNotStartCallerEditor(t *testing.T) {
	env := Setup(t)
	r := env.Repo("editor/repo")
	clone := r.Path()
	if _, err := r.Git(clone, "checkout", "-q", "-b", "work"); err != nil {
		t.Fatalf("checkout work: %v", err)
	}
	r.Commit(clone, map[string]string{"conflict.txt": "work\n"})
	if _, err := r.Git(clone, "checkout", "-q", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}
	r.Commit(clone, map[string]string{"conflict.txt": "main\n"})
	if _, err := r.Git(clone, "checkout", "-q", "work"); err != nil {
		t.Fatalf("checkout work again: %v", err)
	}
	if _, err := r.Git(clone, "rebase", "main"); err == nil {
		t.Fatalf("rebase onto main succeeded without a conflict")
	} else if !strings.Contains(strings.ToLower(err.Error()), "conflict") {
		t.Fatalf("rebase error = %q, want a conflict", err)
	}
	r.Edit(clone, func() {
		repoWriteFile(t, filepath.Join(clone, "conflict.txt"), "resolved\n")
	})
	if _, err := r.Git(clone, "add", "conflict.txt"); err != nil {
		t.Fatalf("add resolved file: %v", err)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "editor")
	marker := filepath.Join(dir, "editor-ran")
	body := "#!/bin/sh\nprintf 'editor-ran\\n' >> " + envShellQuote(marker) + "\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write editor script: %v", err)
	}
	t.Setenv("VISUAL", script)
	t.Setenv("EDITOR", script)
	if _, err := r.Git(clone, "rebase", "--continue"); err != nil {
		t.Fatalf("rebase --continue: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("rebase --continue ran the caller's editor")
	} else if !os.IsNotExist(err) {
		t.Errorf("stat editor marker: %v", err)
	}
}

// TestRepoSnapshotFailureIsNotUnopenable checks that a clone whose snapshot fails for a reason other than rev-parse fails the test instead of being treated as unopenable.
func TestRepoSnapshotFailureIsNotUnopenable(t *testing.T) {
	t.Run("unreadable file", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("snapshot/unreadable")
		clone := r.Path()
		readme := filepath.Join(clone, "README.md")
		repoRun(func() {
			r.Edit(clone, func() {
				if err := os.Chmod(readme, 0); err != nil {
					t.Fatalf("chmod README.md: %v", err)
				}
			})
		})
		if !obs.didFail() {
			t.Fatalf("Edit making a file unreadable did not fail the snapshot")
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "snapshot clone") {
			t.Errorf("Edit failure %q does not identify the snapshot failure", joined)
		}
		if err := os.Chmod(readme, 0o600); err != nil {
			t.Fatalf("restore README.md permissions: %v", err)
		}
		repoMustRawGit(t, clone, "branch", "outside", "main")
		joined := repoRequireCleanupFailure(t, obs, clone, "refs/heads/outside")
		if !strings.Contains(joined, "refs/heads/outside") {
			t.Errorf("cleanup report %q does not contain the outside branch", joined)
		}
	})

	t.Run("corrupted blob", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("snapshot/blob")
		clone := r.Path()
		blob := repoMustRawGit(t, clone, "rev-parse", "HEAD:README.md")
		objectPath := filepath.Join(clone, ".git", "objects", blob[:2], blob[2:])
		repoRun(func() {
			r.Edit(clone, func() {
				if err := os.Chmod(objectPath, 0o600); err != nil {
					t.Fatalf("chmod blob: %v", err)
				}
				if err := os.WriteFile(objectPath, []byte("corrupt\n"), 0o600); err != nil {
					t.Fatalf("corrupt blob: %v", err)
				}
			})
		})
		if !obs.didFail() {
			t.Fatalf("Edit corrupting a blob did not fail the snapshot")
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "snapshot clone") {
			t.Errorf("Edit failure %q does not identify the snapshot failure", joined)
		}
		before := len(obs.failureMessages())
		repoMustRawGit(t, clone, "branch", "outside", "main")
		repoRun(func() { obs.runCleanups() })
		after := obs.failureMessages()
		if len(after) == before {
			t.Fatalf("cleanup after an outside change on a clone with a snapshot failure reported nothing")
		}
		if joined := strings.Join(after[before:], "\n"); !strings.Contains(joined, "snapshot clone") {
			t.Errorf("cleanup failure %q does not identify the snapshot failure", joined)
		}
	})
}

// TestRepoAutoCheckUnopenableCloneComparesFiles checks that an unopenable clone still compares the files in its directory.
func TestRepoAutoCheckUnopenableCloneComparesFiles(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("snapshot/unopenable-files")
	clone := r.Path()
	saved := filepath.Join(env.root, "saved-unopenable-git")
	repoRun(func() {
		r.Edit(clone, func() {
			if err := os.Rename(filepath.Join(clone, ".git"), saved); err != nil {
				t.Fatalf("move .git: %v", err)
			}
		})
	})
	repoRequireNoFailure(t, obs, "Edit moving .git")
	repoWriteFile(t, filepath.Join(clone, "README.md"), "changed while unopenable\n")
	joined := repoRequireCleanupFailure(t, obs, clone, "README.md")
	if !strings.Contains(joined, "changed while unopenable") {
		t.Errorf("cleanup report %q does not contain the changed file contents", joined)
	}
}

// TestRepoEditOverlappingEdits checks that only the end of the last active Edit refreshes the baseline.
func TestRepoEditOverlappingEdits(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("edit/overlap")
	clone := r.Path()
	firstIn := make(chan struct{})
	secondIn := make(chan struct{})
	firstDone := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.Edit(clone, func() {
			close(firstIn)
			<-secondIn
		})
		close(firstDone)
	}()
	<-firstIn
	writeErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.Edit(clone, func() {
			close(secondIn)
			<-firstDone
			writeErr <- os.WriteFile(filepath.Join(clone, "overlap.txt"), []byte("overlap\n"), 0o600)
		})
	}()
	wg.Wait()
	if err := <-writeErr; err != nil {
		t.Fatalf("write overlap file: %v", err)
	}
	repoRequireNoFailure(t, obs, "overlapping Edits")
	repoRequireCleanupNoChange(t, obs)
}

// TestRepoEditUnrecordedCloneNestedGit checks that an Edit on an unrecorded clone refreshes the baseline after a nested Git call records it.
func TestRepoEditUnrecordedCloneNestedGit(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("edit/unrecorded")
	unrecorded := filepath.Join(env.root, "unrecorded-clone")
	repoRun(func() {
		if _, err := r.Git(env.root, "clone", "-q", repoOriginURLFor(r.project), unrecorded); err != nil {
			t.Fatalf("clone outside Repo methods: %v", err)
		}
	})
	repoRequireNoFailure(t, obs, "creating the unrecorded clone")
	repoRun(func() {
		r.Edit(unrecorded, func() {
			if _, err := r.Git(unrecorded, "branch", "recorded", "main"); err != nil {
				t.Fatalf("Git inside Edit on unrecorded clone: %v", err)
			}
			repoWriteFile(t, filepath.Join(unrecorded, "written.txt"), "written\n")
		})
	})
	repoRequireNoFailure(t, obs, "Edit on an unrecorded clone calling Git")
	repoWriteFile(t, filepath.Join(unrecorded, "README.md"), "changed outside\n")
	joined := repoRequireCleanupFailure(t, obs, unrecorded, "README.md")
	if strings.Contains(joined, "written.txt") {
		t.Errorf("cleanup reported the Edit's own file: %s", joined)
	}
}

// TestRepoSnapshotDoesNotMutatePATH checks that snapshots during Commit use Setup's git without temporarily changing PATH for other goroutines.
func TestRepoSnapshotDoesNotMutatePATH(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("find git: %v", err)
	}
	realGit, err = filepath.Abs(realGit)
	if err != nil {
		t.Fatalf("resolve git: %v", err)
	}
	wrapperDir := t.TempDir()
	wrapperGit := filepath.Join(wrapperDir, "git")
	wrapperScript := "#!/bin/sh\nexec " + envShellQuote(realGit) + " \"$@\"\n"
	if err := os.WriteFile(wrapperGit, []byte(wrapperScript), 0o700); err != nil {
		t.Fatalf("write wrapper git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wrapperDir, "gh"), []byte("#!/bin/sh\nexit 99\n"), 0o700); err != nil {
		t.Fatalf("write wrapper gh: %v", err)
	}
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	env := Setup(t)
	r := env.Repo("path/concurrent")
	clone := r.Path()

	standinDir := t.TempDir()
	standinGit := filepath.Join(standinDir, "git")
	standinGH := filepath.Join(standinDir, "gh")
	for _, path := range []string{standinGit, standinGH} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 99\n"), 0o700); err != nil {
			t.Fatalf("write stand-in %s: %v", path, err)
		}
	}
	t.Setenv("PATH", standinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	done := make(chan struct{})
	lookupErr := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			gotGit, gitErr := exec.LookPath("git")
			if gitErr != nil {
				lookupErr <- fmt.Errorf("LookPath(git): %w", gitErr)
				return
			}
			if gotGit != standinGit {
				lookupErr <- fmt.Errorf("LookPath(git) = %q, want %s", gotGit, standinGit)
				return
			}
			gotGH, ghErr := exec.LookPath("gh")
			if ghErr != nil {
				lookupErr <- fmt.Errorf("LookPath(gh): %w", ghErr)
				return
			}
			if gotGH != standinGH {
				lookupErr <- fmt.Errorf("LookPath(gh) = %q, want %s", gotGH, standinGH)
				return
			}
		}
	}()
	closed := false
	defer func() {
		if !closed {
			close(done)
		}
		wg.Wait()
	}()
	for i := 0; i < 3; i++ {
		r.Commit(clone, map[string]string{fmt.Sprintf("path-%d.txt", i): "path\n"})
	}
	close(done)
	closed = true
	wg.Wait()
	select {
	case err := <-lookupErr:
		t.Fatal(err)
	default:
	}
}

// TestRepoAutoCheckTemporaryDirectoryInsideRepository checks bare clones under a TMPDIR inside another git repository, directly and through a symlink.
func TestRepoAutoCheckTemporaryDirectoryInsideRepository(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		name := "direct"
		if symlink {
			name = "symlink"
		}
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			snapshotTestGit(t, base, "init", "-q", "-b", "main")
			snapshotWriteFile(t, filepath.Join(base, "outer.txt"), "outer\n")
			snapshotTestGit(t, base, "add", "outer.txt")
			snapshotTestGit(t, base, "commit", "-q", "-m", "outer")
			tmpReal := filepath.Join(base, "tmp")
			if err := os.MkdirAll(tmpReal, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", tmpReal, err)
			}
			tmpdir := tmpReal
			if symlink {
				link := filepath.Join(base, "tmp-link")
				if err := os.Symlink(tmpReal, link); err != nil {
					t.Fatalf("symlink %s: %v", link, err)
				}
				tmpdir = link
			}
			t.Setenv("TMPDIR", tmpdir)
			t.Setenv("GOTMPDIR", "")

			obs, env := repoSetupObserved(t)
			r := env.Repo("baretmp/repo")
			clone := r.Path()
			initial := repoLocalHead(t, clone, "HEAD")
			repoRun(func() {
				if _, err := r.Git(clone, "branch", "topush", initial); err != nil {
					t.Fatalf("create branch to push: %v", err)
				}
			})
			repoRun(func() {
				if _, err := r.Git(r.barePath, "update-ref", "refs/heads/bareonly", initial); err != nil {
					t.Fatalf("Git on managed bare remote: %v", err)
				}
			})
			repoRun(func() { r.Push(clone, "topush") })
			repoRequireNoFailure(t, obs, "Git on the managed bare remote followed by Push")

			bare := filepath.Join(env.root, "bare-copy")
			repoRun(func() {
				if _, err := r.Git(env.root, "clone", "-q", "--bare", repoOriginURLFor(r.project), bare); err != nil {
					t.Fatalf("clone --bare: %v", err)
				}
			})
			repoRequireNoFailure(t, obs, "creating the bare clone")
			if got := repoMustRawGit(t, bare, "rev-parse", "--is-bare-repository"); got != "true" {
				t.Fatalf("bare clone reports bare=%q, want true", got)
			}
			repoRun(func() {
				if _, err := r.Git(bare, "branch", "recorded", "main"); err != nil {
					t.Fatalf("record bare clone: %v", err)
				}
			})
			repoRequireNoFailure(t, obs, "recording the bare clone")

			repoMustRawGit(t, bare, "branch", "svc", "main")
			joined := repoRequireCleanupFailure(t, obs, bare, "refs/heads/svc")
			if !strings.Contains(joined, "refs/heads/svc") {
				t.Errorf("cleanup report %q does not contain the outside branch", joined)
			}
			if strings.Contains(joined, "refs/heads/bareonly") || strings.Contains(joined, "refs/heads/topush") {
				t.Errorf("cleanup reported managed remote changes: %s", joined)
			}
		})
	}
}

// TestRepoAutoCheckBareCloneRegisteredThroughWorktree checks that a bare repository registered through a linked worktree is still checked after the worktree is removed.
func TestRepoAutoCheckBareCloneRegisteredThroughWorktree(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("barewt/repo")
	bare := filepath.Join(env.root, "bare-worktree-repo")
	wt := filepath.Join(env.root, "bare-worktree")
	repoMustRawGit(t, env.root, "clone", "-q", "--bare", repoOriginURLFor(r.project), bare)
	repoMustRawGit(t, bare, "worktree", "add", "-q", "-b", "work", wt, "main")
	repoRun(func() {
		if _, err := r.Git(wt, "rev-parse", "HEAD"); err != nil {
			t.Fatalf("register bare clone through worktree: %v", err)
		}
	})
	repoRequireNoFailure(t, obs, "registering the bare clone through its worktree")
	repoRun(func() {
		if _, err := r.Git(bare, "worktree", "remove", "--force", wt); err != nil {
			t.Fatalf("remove worktree: %v", err)
		}
	})
	repoRequireNoFailure(t, obs, "removing the worktree")
	repoMustRawGit(t, bare, "branch", "outside", "main")
	joined := repoRequireCleanupFailure(t, obs, bare, "refs/heads/outside")
	if !strings.Contains(joined, "refs/heads/outside") {
		t.Errorf("cleanup report %q does not contain the outside branch", joined)
	}
}
