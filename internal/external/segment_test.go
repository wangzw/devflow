package external

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type segmentProject struct {
	clone string
	bare  string
	base  string
	id    ProjectID
}

func segmentRequireCode(t *testing.T, err error, want apperr.Code) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", want)
	}
	code, ok := apperr.CodeOf(err)
	if !ok || code != want {
		t.Fatalf("error = %v (code %q, present %v), want %s", err, code, ok, want)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("error %v is not *apperr.Error", err)
	}
	return appErr
}

func segmentGitTry(dir string, args ...string) (string, error) {
	all := append([]string{
		"-C", dir,
		"-c", "user.name=Segment Test",
		"-c", "user.email=segment@example.com",
		"-c", "commit.gpgsign=false",
		"-c", "maintenance.auto=false",
		"-c", "gc.auto=0",
	}, args...)
	cmd := exec.Command("git", all...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func segmentGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := segmentGitTry(dir, args...)
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return out
}

func segmentCommit(t *testing.T, dir, message string, writes map[string]string, removes ...string) string {
	t.Helper()
	for name, content := range writes {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("create %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	for _, name := range removes {
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Fatalf("remove %s: %v", name, err)
		}
	}
	segmentGit(t, dir, "add", "-A")
	segmentGit(t, dir, "commit", "-q", "--allow-empty", "-m", message)
	return segmentGit(t, dir, "rev-parse", "HEAD")
}

func segmentPush(t *testing.T, dir, branch string) {
	t.Helper()
	segmentGit(t, dir, "push", "-q", "origin", "refs/heads/"+branch+":refs/heads/"+branch)
}

func segmentClone(t *testing.T, bare, target string) string {
	t.Helper()
	segmentGit(t, filepath.Dir(target), "clone", "-q", bare, target)
	return target
}

func newSegmentProject(t *testing.T, m *module, name string) *segmentProject {
	t.Helper()
	dir := t.TempDir()
	bare := filepath.Join(dir, "origin.git")
	clone := filepath.Join(dir, "clone")
	segmentGit(t, dir, "init", "-q", "--bare", "-b", "main", bare)
	segmentClone(t, bare, clone)
	base := segmentCommit(t, clone, "initial", map[string]string{"README.md": "initial\n"})
	segmentPush(t, clone, "main")
	id := addProject(t, m, Project{
		Name:         name,
		Target:       "main",
		Baseline:     base,
		RegisteredAt: testModuleNow,
	}, clone)
	return &segmentProject{clone: clone, bare: bare, base: base, id: id}
}

func segmentShallowClone(t *testing.T, bare string) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "shallow")
	segmentGit(t, filepath.Dir(target), "clone", "-q", "--depth", "1", "file://"+filepath.ToSlash(bare), target)
	if got := segmentGit(t, target, "rev-parse", "--is-shallow-repository"); got != "true" {
		t.Fatalf("shallow clone reports %q, want true", got)
	}
	return target
}

func segmentRealGit(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	return path
}

func segmentQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func segmentInstallGit(t *testing.T, m *module, body string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "fake-git")
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	original := m.git
	m.git = git.New(git.Options{Git: script})
	t.Cleanup(func() { m.git = original })
}

func segmentLoggingGitBody(realGit, logPath string) string {
	return fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %s\nexec %s \"$@\"\n",
		segmentQuote(logPath), segmentQuote(realGit))
}

func segmentBlockingFetchBody(realGit, logPath, pidPath, releasePath string) string {
	return fmt.Sprintf(`#!/bin/sh
sub=
dir=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then
    if [ "$want" = C ]; then dir=$arg; fi
    want=
    continue
  fi
  case "$arg" in
    -C) want=C; continue ;;
    -c) want=c; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
if [ "$sub" = fetch ]; then
  printf '%%s\n' "$dir" >> %s
  printf '%%s\n' "$$" > %s
  while [ ! -e %s ]; do sleep 0.01; done
fi
exec %s "$@"
`, segmentQuote(logPath), segmentQuote(pidPath), segmentQuote(releasePath), segmentQuote(realGit))
}

func segmentHangBody(realGit, marker, pidPath, match string) string {
	return fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = %s ]; then
    printf 'started' > %s
    printf '%%s\n' "$$" > %s
    exec sleep 30
  fi
done
exec %s "$@"
`, segmentQuote(match), segmentQuote(marker), segmentQuote(pidPath), segmentQuote(realGit))
}

func segmentLogLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func segmentWaitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func segmentWaitLines(t *testing.T, path string, want int) []string {
	t.Helper()
	var lines []string
	segmentWaitFor(t, fmt.Sprintf("%d git log lines in %s", want, path), func() bool {
		lines = segmentLogLines(t, path)
		return len(lines) >= want
	})
	return lines
}

func segmentWaitStarted(t *testing.T, marker, pidPath string) int {
	t.Helper()
	segmentWaitFor(t, "hanging git start", func() bool {
		if marker != "" {
			if _, err := os.Stat(marker); err != nil {
				return false
			}
		}
		data, err := os.ReadFile(pidPath)
		if err != nil {
			return false
		}
		_, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	})
	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse pid %q: %v", string(data), err)
	}
	return pid
}

func segmentProcessAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func segmentWatchCanceled(t *testing.T, marker, pidPath string, cause error, call func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	result := make(chan error, 1)
	go func() { result <- call(ctx) }()
	pid := segmentWaitStarted(t, marker, pidPath)
	cancel(cause)
	var err error
	select {
	case err = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("call did not return after caller cancellation")
	}
	if err != cause { //nolint:errorlint // The contract requires context.Cause(ctx) returned unchanged.
		t.Errorf("cancel error = %v, want context cause returned unchanged (%v)", err, cause)
	}
	if !errors.Is(err, cause) {
		t.Errorf("cancel error %v does not wrap cause %v", err, cause)
	}
	if segmentProcessAlive(pid) {
		t.Errorf("hanging git process %d is still running after cancellation", pid)
	}
}

type segmentValidateResult struct {
	state LinearState
	err   error
}

func segmentValidateCall(m *module, ctx context.Context, id ProjectID, base, head string) <-chan segmentValidateResult {
	result := make(chan segmentValidateResult, 1)
	go func() {
		state, err := m.ValidateSegmentLinear(ctx, id, base, head)
		result <- segmentValidateResult{state: state, err: err}
	}()
	return result
}

func segmentAwaitValidate(t *testing.T, what string, ch <-chan segmentValidateResult) segmentValidateResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return segmentValidateResult{}
	}
}

// TestValidateSegmentLinearStates checks linear, identical, non-descendant and
// merge-commit segments using only local commits.
func TestValidateSegmentLinearStates(t *testing.T) {
	t.Run("linear and identical", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-linear")
		head := segmentCommit(t, repo.clone, "second", map[string]string{"second.txt": "second\n"})
		got, err := m.ValidateSegmentLinear(t.Context(), repo.id, repo.base, head)
		if err != nil || got != LinearOK {
			t.Errorf("ValidateSegmentLinear(base, head) = %q, %v; want linear", got, err)
		}
		got, err = m.ValidateSegmentLinear(t.Context(), repo.id, head, head)
		if err != nil || got != LinearOK {
			t.Errorf("ValidateSegmentLinear(head, head) = %q, %v; want linear", got, err)
		}
	})

	t.Run("non-descendant", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-fork")
		segmentGit(t, repo.clone, "checkout", "-q", "-b", "left")
		left := segmentCommit(t, repo.clone, "left", map[string]string{"left.txt": "left\n"})
		segmentGit(t, repo.clone, "checkout", "-q", "main")
		segmentGit(t, repo.clone, "checkout", "-q", "-b", "right")
		right := segmentCommit(t, repo.clone, "right", map[string]string{"right.txt": "right\n"})
		got, err := m.ValidateSegmentLinear(t.Context(), repo.id, left, right)
		if err != nil || got != LinearNotDescendant {
			t.Errorf("ValidateSegmentLinear(left, right) = %q, %v; want not-descendant", got, err)
		}
		got, err = m.ValidateSegmentLinear(t.Context(), repo.id, right, left)
		if err != nil || got != LinearNotDescendant {
			t.Errorf("ValidateSegmentLinear(right, left) = %q, %v; want not-descendant", got, err)
		}
	})

	t.Run("merge commit", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-merge")
		segmentGit(t, repo.clone, "checkout", "-q", "-b", "feature")
		segmentCommit(t, repo.clone, "feature", map[string]string{"feature.txt": "feature\n"})
		segmentGit(t, repo.clone, "checkout", "-q", "main")
		linear := segmentCommit(t, repo.clone, "main", map[string]string{"main.txt": "main\n"})
		segmentGit(t, repo.clone, "merge", "-q", "--no-ff", "-m", "merge feature", "feature")
		merged := segmentGit(t, repo.clone, "rev-parse", "HEAD")

		got, err := m.ValidateSegmentLinear(t.Context(), repo.id, repo.base, merged)
		if err != nil || got != LinearMergeCommit {
			t.Errorf("ValidateSegmentLinear(base, merge) = %q, %v; want merge-commit", got, err)
		}
		got, err = m.ValidateSegmentLinear(t.Context(), repo.id, repo.base, linear)
		if err != nil || got != LinearOK {
			t.Errorf("ValidateSegmentLinear(base, linear) = %q, %v; want linear", got, err)
		}
	})
}

// TestValidateSegmentLinearFetchReadOnly checks fetching missing remote commits
// and that validation leaves the worktree, local branches, tags and FETCH_HEAD unchanged.
func TestValidateSegmentLinearFetchReadOnly(t *testing.T) {
	m := newTestModule(t)
	repo := newSegmentProject(t, m, "example/segment-fetch")
	pusher := segmentClone(t, repo.bare, filepath.Join(t.TempDir(), "pusher"))
	head := segmentCommit(t, pusher, "remote head", map[string]string{"remote.txt": "remote\n"})
	segmentGit(t, pusher, "push", "-q", "origin", "refs/heads/main:refs/heads/main")
	segmentGit(t, pusher, "tag", "remote-tag", head)
	segmentGit(t, pusher, "push", "-q", "origin", "refs/tags/remote-tag")
	if refs := segmentGit(t, repo.bare, "show-ref", "--tags"); !strings.Contains(refs, "refs/tags/remote-tag") {
		t.Fatalf("remote tag missing after setup: %s", refs)
	}
	if _, verifyErr := segmentGitTry(repo.clone, "cat-file", "-e", head+"^{commit}"); verifyErr == nil {
		t.Fatal("registered clone already has remote head before validation")
	}

	segmentGit(t, repo.clone, "tag", "local-tag", repo.base)
	segmentGit(t, repo.clone, "checkout", "-q", "-b", "local-branch")
	segmentGit(t, repo.clone, "checkout", "-q", "main")
	beforeHead := segmentGit(t, repo.clone, "rev-parse", "HEAD")
	beforeBranch := segmentGit(t, repo.clone, "symbolic-ref", "--short", "HEAD")
	beforeStatus := segmentGit(t, repo.clone, "status", "--porcelain")
	beforeReadme, err := os.ReadFile(filepath.Join(repo.clone, "README.md"))
	if err != nil {
		t.Fatalf("read worktree file: %v", err)
	}
	beforeHeads := segmentGit(t, repo.clone, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	beforeTags := segmentGit(t, repo.clone, "for-each-ref", "--format=%(refname) %(objectname)", "refs/tags")
	fetchHeadPath := filepath.Join(repo.clone, ".git", "FETCH_HEAD")
	beforeFetchHead, beforeFetchErr := os.ReadFile(fetchHeadPath)
	beforeFetchExisted := beforeFetchErr == nil
	if beforeFetchErr != nil && !errors.Is(beforeFetchErr, os.ErrNotExist) {
		t.Fatalf("read FETCH_HEAD: %v", beforeFetchErr)
	}

	got, err := m.ValidateSegmentLinear(t.Context(), repo.id, repo.base, head)
	if err != nil || got != LinearOK {
		t.Fatalf("ValidateSegmentLinear after fetch = %q, %v; want linear", got, err)
	}
	if _, verifyErr := segmentGitTry(repo.clone, "cat-file", "-e", head+"^{commit}"); verifyErr != nil {
		t.Fatalf("fetched head is not local: %v", verifyErr)
	}

	afterHead := segmentGit(t, repo.clone, "rev-parse", "HEAD")
	afterBranch := segmentGit(t, repo.clone, "symbolic-ref", "--short", "HEAD")
	afterStatus := segmentGit(t, repo.clone, "status", "--porcelain")
	afterReadme, err := os.ReadFile(filepath.Join(repo.clone, "README.md"))
	if err != nil {
		t.Fatalf("read worktree file after fetch: %v", err)
	}
	afterHeads := segmentGit(t, repo.clone, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	afterTags := segmentGit(t, repo.clone, "for-each-ref", "--format=%(refname) %(objectname)", "refs/tags")
	afterFetchHead, afterFetchErr := os.ReadFile(fetchHeadPath)
	afterFetchExisted := afterFetchErr == nil
	if afterFetchErr != nil && !errors.Is(afterFetchErr, os.ErrNotExist) {
		t.Fatalf("read FETCH_HEAD after fetch: %v", afterFetchErr)
	}
	if beforeHead != afterHead || beforeBranch != afterBranch || beforeStatus != afterStatus || string(beforeReadme) != string(afterReadme) {
		t.Errorf("worktree or checked-out branch changed: head %q->%q branch %q->%q status %q->%q",
			beforeHead, afterHead, beforeBranch, afterBranch, beforeStatus, afterStatus)
	}
	if beforeHeads != afterHeads {
		t.Errorf("local branches changed:\nbefore:\n%s\nafter:\n%s", beforeHeads, afterHeads)
	}
	if beforeTags != afterTags {
		t.Errorf("tags changed:\nbefore:\n%s\nafter:\n%s", beforeTags, afterTags)
	}
	if strings.Contains(afterTags, "remote-tag") {
		t.Error("fetch fetched a tag")
	}
	if beforeFetchExisted != afterFetchExisted || string(beforeFetchHead) != string(afterFetchHead) {
		t.Errorf("FETCH_HEAD changed: existed %v->%v, content %q->%q",
			beforeFetchExisted, afterFetchExisted, string(beforeFetchHead), string(afterFetchHead))
	}
}

// TestValidateSegmentLinearFetchFallback checks a segment whose commits arrive
// through the remote heads fallback path.
func TestValidateSegmentLinearFetchFallback(t *testing.T) {
	m := newTestModule(t)
	repo := newSegmentProject(t, m, "example/segment-fallback")
	pusher := segmentClone(t, repo.bare, filepath.Join(t.TempDir(), "pusher"))
	base := segmentCommit(t, pusher, "remote base", map[string]string{"one.txt": "one\n"})
	head := segmentCommit(t, pusher, "remote head", map[string]string{"two.txt": "two\n"})
	segmentGit(t, pusher, "push", "-q", "origin", "refs/heads/main:refs/heads/main")
	if _, err := segmentGitTry(repo.clone, "cat-file", "-e", base+"^{commit}"); err == nil {
		t.Fatal("registered clone already has remote base before validation")
	}
	got, err := m.ValidateSegmentLinear(t.Context(), repo.id, base, head)
	if err != nil || got != LinearOK {
		t.Fatalf("ValidateSegmentLinear(remote base, remote head) = %q, %v; want linear", got, err)
	}
}

// TestValidateSegmentLinearFetchFailures checks remote failures and commits
// that remain missing after fetching.
func TestValidateSegmentLinearFetchFailures(t *testing.T) {
	t.Run("remote unavailable", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-offline")
		pusher := segmentClone(t, repo.bare, filepath.Join(t.TempDir(), "pusher"))
		head := segmentCommit(t, pusher, "remote head", map[string]string{"offline.txt": "x\n"})
		segmentGit(t, pusher, "push", "-q", "origin", "refs/heads/main:refs/heads/main")
		if err := os.Rename(repo.bare, repo.bare+".offline"); err != nil {
			t.Fatalf("hide origin: %v", err)
		}
		_, err := m.ValidateSegmentLinear(t.Context(), repo.id, repo.base, head)
		appErr := segmentRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "fetch segment commits failed") {
			t.Errorf("detail = %q, want fetch failure context", appErr.Detail)
		}
		if _, verifyErr := segmentGitTry(repo.clone, "cat-file", "-e", head+"^{commit}"); verifyErr == nil {
			t.Fatal("offline fetch unexpectedly imported head")
		}
	})

	t.Run("still missing", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-missing")
		missing := strings.Repeat("9", 40)
		_, err := m.ValidateSegmentLinear(t.Context(), repo.id, repo.base, missing)
		appErr := segmentRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "fetch segment commits failed") {
			t.Errorf("detail = %q, want fetch failure context", appErr.Detail)
		}
		if _, verifyErr := segmentGitTry(repo.clone, "cat-file", "-e", missing+"^{commit}"); verifyErr == nil {
			t.Fatal("missing commit unexpectedly exists")
		}
	})
}

// TestValidateSegmentLinearSerialization checks that same-project fetches are
// serialized, cancellation while waiting is honored, and different projects
// fetch in parallel.
func TestValidateSegmentLinearSerialization(t *testing.T) {
	t.Run("same project", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-serial")
		pusher := segmentClone(t, repo.bare, filepath.Join(t.TempDir(), "pusher"))
		head := segmentCommit(t, pusher, "remote head", map[string]string{"serial.txt": "serial\n"})
		segmentGit(t, pusher, "push", "-q", "origin", "refs/heads/main:refs/heads/main")

		dir := t.TempDir()
		logPath := filepath.Join(dir, "fetch.log")
		pidPath := filepath.Join(dir, "fetch.pid")
		releasePath := filepath.Join(dir, "release")
		t.Cleanup(func() { _ = os.WriteFile(releasePath, []byte("go"), 0o600) })
		segmentInstallGit(t, m, segmentBlockingFetchBody(segmentRealGit(t), logPath, pidPath, releasePath))

		first := segmentValidateCall(m, context.Background(), repo.id, head, head)
		segmentWaitLines(t, logPath, 1)

		waitCtx, cancelWait := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancelWait()
		second := segmentValidateCall(m, waitCtx, repo.id, head, head)
		res := segmentAwaitValidate(t, "canceled waiter", second)
		if !errors.Is(res.err, context.DeadlineExceeded) {
			t.Errorf("waiting caller error = %v, want context.DeadlineExceeded", res.err)
		}
		if lines := segmentLogLines(t, logPath); len(lines) != 1 {
			t.Errorf("fetch invocations while first blocked = %d, want 1", len(lines))
		}

		third := segmentValidateCall(m, context.Background(), repo.id, head, head)
		time.Sleep(100 * time.Millisecond)
		select {
		case res := <-third:
			t.Fatalf("waiting caller returned before release: %+v", res)
		default:
		}
		if lines := segmentLogLines(t, logPath); len(lines) != 1 {
			t.Errorf("fetch invocations while serialized = %d, want 1", len(lines))
		}

		if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
			t.Fatalf("release fetch: %v", err)
		}
		for label, ch := range map[string]<-chan segmentValidateResult{"first": first, "third": third} {
			res := segmentAwaitValidate(t, label, ch)
			if res.err != nil || res.state != LinearOK {
				t.Errorf("%s ValidateSegmentLinear = %q, %v; want linear", label, res.state, res.err)
			}
		}
		if lines := segmentLogLines(t, logPath); len(lines) != 1 {
			t.Errorf("total fetch invocations = %d, want 1", len(lines))
		}
	})

	t.Run("different projects", func(t *testing.T) {
		m := newTestModule(t)
		first := newSegmentProject(t, m, "example/segment-parallel-a")
		second := newSegmentProject(t, m, "example/segment-parallel-b")
		var heads [2]string
		for i, repo := range []*segmentProject{first, second} {
			pusher := segmentClone(t, repo.bare, filepath.Join(t.TempDir(), fmt.Sprintf("pusher-%d", i)))
			heads[i] = segmentCommit(t, pusher, "remote head", map[string]string{fmt.Sprintf("file-%d.txt", i): "x\n"})
			segmentGit(t, pusher, "push", "-q", "origin", "refs/heads/main:refs/heads/main")
		}

		dir := t.TempDir()
		logPath := filepath.Join(dir, "fetch.log")
		pidPath := filepath.Join(dir, "fetch.pid")
		releasePath := filepath.Join(dir, "release")
		t.Cleanup(func() { _ = os.WriteFile(releasePath, []byte("go"), 0o600) })
		segmentInstallGit(t, m, segmentBlockingFetchBody(segmentRealGit(t), logPath, pidPath, releasePath))

		firstResult := segmentValidateCall(m, context.Background(), first.id, heads[0], heads[0])
		segmentWaitLines(t, logPath, 1)
		secondResult := segmentValidateCall(m, context.Background(), second.id, heads[1], heads[1])
		segmentWaitLines(t, logPath, 2)
		if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
			t.Fatalf("release fetch: %v", err)
		}
		for label, ch := range map[string]<-chan segmentValidateResult{"first": firstResult, "second": secondResult} {
			res := segmentAwaitValidate(t, label, ch)
			if res.err != nil || res.state != LinearOK {
				t.Errorf("%s ValidateSegmentLinear = %q, %v; want linear", label, res.state, res.err)
			}
		}
	})

	t.Run("cancel during fetch", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-cancel-fetch")
		pusher := segmentClone(t, repo.bare, filepath.Join(t.TempDir(), "pusher"))
		head := segmentCommit(t, pusher, "remote head", map[string]string{"cancel.txt": "cancel\n"})
		segmentGit(t, pusher, "push", "-q", "origin", "refs/heads/main:refs/heads/main")

		dir := t.TempDir()
		logPath := filepath.Join(dir, "fetch.log")
		pidPath := filepath.Join(dir, "fetch.pid")
		releasePath := filepath.Join(dir, "release")
		t.Cleanup(func() { _ = os.WriteFile(releasePath, []byte("go"), 0o600) })
		segmentInstallGit(t, m, segmentBlockingFetchBody(segmentRealGit(t), logPath, pidPath, releasePath))

		cause := errors.New("caller stopped segment fetch")
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		result := segmentValidateCall(m, ctx, repo.id, head, head)
		segmentWaitLines(t, logPath, 1)
		pid := segmentWaitStarted(t, "", pidPath)
		cancel(cause)
		select {
		case res := <-result:
			if res.err != cause { //nolint:errorlint // The contract requires context.Cause(ctx) returned unchanged.
				t.Errorf("cancel error = %v, want context cause returned unchanged (%v)", res.err, cause)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("ValidateSegmentLinear did not return after cancellation")
		}
		if segmentProcessAlive(pid) {
			t.Errorf("fetch process %d is still running after cancellation", pid)
		}
	})

	t.Run("no internal deadline", func(t *testing.T) {
		clk := testclock.New(testModuleNow)
		o := Options{Clock: clk, PollInterval: time.Minute}
		handle := dbtest.Open(t, Module(o))
		m := newModule(o, handle)
		repo := newSegmentProject(t, m, "example/segment-deadline")
		pusher := segmentClone(t, repo.bare, filepath.Join(t.TempDir(), "pusher"))
		head := segmentCommit(t, pusher, "remote head", map[string]string{"deadline.txt": "deadline\n"})
		segmentGit(t, pusher, "push", "-q", "origin", "refs/heads/main:refs/heads/main")

		dir := t.TempDir()
		logPath := filepath.Join(dir, "fetch.log")
		pidPath := filepath.Join(dir, "fetch.pid")
		releasePath := filepath.Join(dir, "release")
		t.Cleanup(func() { _ = os.WriteFile(releasePath, []byte("go"), 0o600) })
		segmentInstallGit(t, m, segmentBlockingFetchBody(segmentRealGit(t), logPath, pidPath, releasePath))

		result := segmentValidateCall(m, context.Background(), repo.id, head, head)
		segmentWaitLines(t, logPath, 1)
		if got := clk.Waiters(); got != 0 {
			t.Errorf("clock waiters during segment fetch = %d, want 0", got)
		}
		clk.Advance(time.Hour)
		select {
		case res := <-result:
			t.Fatalf("ValidateSegmentLinear returned after clock advance: %+v", res)
		default:
		}
		if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
			t.Fatalf("release fetch: %v", err)
		}
		res := segmentAwaitValidate(t, "fetch after clock advance", result)
		if res.err != nil || res.state != LinearOK {
			t.Errorf("ValidateSegmentLinear = %q, %v; want linear", res.state, res.err)
		}
	})
}

// TestSegmentDiffFiles checks changed paths, empty results, missing commits and
// clone failures.
func TestSegmentDiffFiles(t *testing.T) {
	m := newTestModule(t)
	repo := newSegmentProject(t, m, "example/segment-diff")
	base := segmentCommit(t, repo.clone, "files", map[string]string{
		"remove.txt":    "remove\n",
		"old name.txt":  "old\n",
		"keep.txt":      "keep\n",
		"unchanged.txt": "unchanged\n",
	})
	head := segmentCommit(t, repo.clone, "changes", map[string]string{
		"README.md":              "changed\n",
		"keep.txt":               "keep changed\n",
		"old name.txt":           "old changed\n",
		"new dir/added file.txt": "added\n",
		"plain.txt":              "plain\n",
	}, "remove.txt")
	empty := segmentCommit(t, repo.clone, "empty", nil)

	got, err := m.SegmentDiffFiles(t.Context(), repo.id, base, head)
	if err != nil {
		t.Fatalf("SegmentDiffFiles: %v", err)
	}
	want := []string{"README.md", "keep.txt", "new dir/added file.txt", "old name.txt", "plain.txt", "remove.txt"}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("SegmentDiffFiles = %v, want %v", got, want)
	}

	emptyFiles, err := m.SegmentDiffFiles(t.Context(), repo.id, head, head)
	if err != nil {
		t.Fatalf("SegmentDiffFiles(same commit): %v", err)
	}
	if emptyFiles == nil || len(emptyFiles) != 0 {
		t.Errorf("SegmentDiffFiles(same commit) = %#v, want empty non-nil slice", emptyFiles)
	}
	emptyFiles, err = m.SegmentDiffFiles(t.Context(), repo.id, head, empty)
	if err != nil || emptyFiles == nil || len(emptyFiles) != 0 {
		t.Errorf("SegmentDiffFiles(empty commit) = %#v, %v; want empty non-nil slice", emptyFiles, err)
	}

	missing := strings.Repeat("e", 40)
	_, err = m.SegmentDiffFiles(t.Context(), repo.id, base, missing)
	appErr := segmentRequireCode(t, err, apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, "read segment diff failed") {
		t.Errorf("missing head detail = %q, want git failure context", appErr.Detail)
	}
	_, err = m.SegmentDiffFiles(t.Context(), repo.id, missing, head)
	segmentRequireCode(t, err, apperr.ExternalUnavailable)
}

// TestSegmentDiffFilesUnreadableClone checks that an unreadable registered
// clone fails with external-unavailable.
func TestSegmentDiffFilesUnreadableClone(t *testing.T) {
	m := newTestModule(t)
	repo := newSegmentProject(t, m, "example/segment-diff-unreadable")
	head := segmentCommit(t, repo.clone, "second", map[string]string{"second.txt": "second\n"})
	if err := os.Rename(repo.clone, repo.clone+".moved"); err != nil {
		t.Fatalf("move clone: %v", err)
	}
	_, err := m.SegmentDiffFiles(t.Context(), repo.id, repo.base, head)
	appErr := segmentRequireCode(t, err, apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, "cannot open registered clone") {
		t.Errorf("detail = %q, want unreadable registered clone", appErr.Detail)
	}
}

// TestSegmentReadOnlyNoRemoteAccess checks that SegmentDiffFiles and
// LocalCommitRelation succeed with an unreachable origin and never run fetch,
// ls-remote or push.
func TestSegmentReadOnlyNoRemoteAccess(t *testing.T) {
	m := newTestModule(t)
	repo := newSegmentProject(t, m, "example/segment-readonly")
	base := segmentCommit(t, repo.clone, "base", map[string]string{"a.txt": "a\n"})
	head := segmentCommit(t, repo.clone, "head", map[string]string{"b.txt": "b\n"})
	if _, err := segmentGitTry(repo.clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "unreachable.git")); err != nil {
		t.Fatalf("point origin at unreachable path: %v", err)
	}
	logPath := filepath.Join(t.TempDir(), "git.log")
	segmentInstallGit(t, m, segmentLoggingGitBody(segmentRealGit(t), logPath))

	files, err := m.SegmentDiffFiles(t.Context(), repo.id, base, head)
	if err != nil || !slices.Equal(files, []string{"b.txt"}) {
		t.Errorf("SegmentDiffFiles = %v, %v; want [b.txt]", files, err)
	}
	relation, err := m.LocalCommitRelation(t.Context(), repo.id, base, head)
	if err != nil || relation != CommitAhead {
		t.Errorf("LocalCommitRelation = %q, %v; want ahead", relation, err)
	}
	for _, line := range segmentLogLines(t, logPath) {
		for _, field := range strings.Fields(line) {
			switch field {
			case "fetch", "ls-remote", "push":
				t.Errorf("read-only segment call ran remote git command: %s", line)
			}
		}
	}
}

// TestSegmentCommonErrors checks unknown projects, invalid commit IDs, clone
// registration and shallow clones across all three segment methods.
func TestSegmentCommonErrors(t *testing.T) {
	validBase := strings.Repeat("a", 40)
	validHead := strings.Repeat("b", 40)
	type segmentCall struct {
		name string
		call func(m *module, ctx context.Context, id ProjectID, base, head string) error
	}
	calls := []segmentCall{
		{"ValidateSegmentLinear", func(m *module, ctx context.Context, id ProjectID, base, head string) error {
			_, err := m.ValidateSegmentLinear(ctx, id, base, head)
			return err
		}},
		{"SegmentDiffFiles", func(m *module, ctx context.Context, id ProjectID, base, head string) error {
			_, err := m.SegmentDiffFiles(ctx, id, base, head)
			return err
		}},
		{"LocalCommitRelation", func(m *module, ctx context.Context, id ProjectID, base, head string) error {
			_, err := m.LocalCommitRelation(ctx, id, base, head)
			return err
		}},
	}

	t.Run("unknown project", func(t *testing.T) {
		m := newTestModule(t)
		for _, c := range calls {
			err := c.call(m, t.Context(), 4242, validBase, validHead)
			segmentRequireCode(t, err, apperr.UnknownProject)
		}
	})

	t.Run("invalid commit ID", func(t *testing.T) {
		m := newTestModule(t)
		id := addProject(t, m, Project{Name: "example/segment-invalid", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}, "")
		invalid := []string{"", "abc123", "ggggggg", strings.Repeat("a", 65), "a b c d"}
		for _, bad := range invalid {
			for _, c := range calls {
				if err := c.call(m, t.Context(), id, bad, validHead); err == nil {
					t.Errorf("%s base %q succeeded, want invalid-argument", c.name, bad)
				} else {
					segmentRequireCode(t, err, apperr.InvalidArgument)
				}
				if err := c.call(m, t.Context(), id, validBase, bad); err == nil {
					t.Errorf("%s head %q succeeded, want invalid-argument", c.name, bad)
				} else {
					segmentRequireCode(t, err, apperr.InvalidArgument)
				}
			}
		}
	})

	t.Run("no registered clone", func(t *testing.T) {
		m := newTestModule(t)
		id := addProject(t, m, Project{Name: "example/segment-noclone", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}, "")
		for _, c := range calls {
			err := c.call(m, t.Context(), id, validBase, validHead)
			segmentRequireCode(t, err, apperr.ExternalUnavailable)
		}
	})

	t.Run("session clone is not registered", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-session-source")
		id := addProject(t, m, Project{Name: "example/segment-session", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}, "")
		if err := m.AddClone(m.db, id, repo.clone); err != nil {
			t.Fatalf("AddClone session: %v", err)
		}
		if got, err := m.Get(m.db, id); err != nil || got.Clone != "" {
			t.Fatalf("Get(session project).Clone = %q, %v; want empty", got.Clone, err)
		}
		for _, c := range calls {
			err := c.call(m, t.Context(), id, validBase, validHead)
			segmentRequireCode(t, err, apperr.ExternalUnavailable)
		}
	})

	t.Run("occupied clone", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-occupied")
		taker := addProject(t, m, Project{Name: "example/segment-taker", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}, "")
		if err := m.AddClone(m.db, taker, repo.clone); err != nil {
			t.Fatalf("AddClone takeover: %v", err)
		}
		if got, err := m.Get(m.db, repo.id); err != nil || got.Clone != "" {
			t.Fatalf("Get(original).Clone = %q, %v; want empty", got.Clone, err)
		}
		for _, c := range calls {
			err := c.call(m, t.Context(), repo.id, validBase, validHead)
			segmentRequireCode(t, err, apperr.ExternalUnavailable)
		}
	})

	t.Run("unreadable clone", func(t *testing.T) {
		m := newTestModule(t)
		missing := filepath.Join(t.TempDir(), "missing-clone")
		id := addProject(t, m, Project{Name: "example/segment-unreadable", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}, missing)
		for _, c := range calls {
			err := c.call(m, t.Context(), id, validBase, validHead)
			appErr := segmentRequireCode(t, err, apperr.ExternalUnavailable)
			if !strings.Contains(appErr.Detail, "cannot open registered clone") {
				t.Errorf("%s detail = %q, want unreadable clone context", c.name, appErr.Detail)
			}
		}
	})

	t.Run("shallow clone", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-shallow")
		segmentCommit(t, repo.clone, "second", map[string]string{"second.txt": "second\n"})
		segmentPush(t, repo.clone, "main")
		shallow := segmentShallowClone(t, repo.bare)
		id := addProject(t, m, Project{Name: "example/segment-shallow-project", Target: "main", Baseline: repo.base, RegisteredAt: testModuleNow}, shallow)
		for _, c := range calls {
			err := c.call(m, t.Context(), id, repo.base, repo.base)
			appErr := segmentRequireCode(t, err, apperr.ExternalUnavailable)
			if !strings.Contains(appErr.Detail, "shallow clone") {
				t.Errorf("%s detail = %q, want shallow clone context", c.name, appErr.Detail)
			}
		}
	})

	t.Run("pre-canceled context", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-precancel")
		head := segmentCommit(t, repo.clone, "second", map[string]string{"second.txt": "second\n"})
		cause := errors.New("caller stopped before segment call")
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)
		for _, c := range calls {
			err := c.call(m, ctx, repo.id, repo.base, head)
			if err != cause { //nolint:errorlint // The contract requires context.Cause(ctx) returned unchanged.
				t.Errorf("%s pre-canceled error = %v, want cause returned unchanged", c.name, err)
			}
			if _, ok := apperr.CodeOf(err); ok {
				t.Errorf("%s pre-canceled error has apperr code", c.name)
			}
		}
	})
}

// TestLocalCommitRelation checks identical, ahead, behind and diverged
// relations, missing commits, unavailable clones and no remote access.
func TestLocalCommitRelation(t *testing.T) {
	m := newTestModule(t)
	repo := newSegmentProject(t, m, "example/segment-relation")
	base := segmentCommit(t, repo.clone, "base", map[string]string{"base.txt": "base\n"})
	head := segmentCommit(t, repo.clone, "head", map[string]string{"head.txt": "head\n"})

	if got, err := m.LocalCommitRelation(t.Context(), repo.id, head, head); err != nil || got != CommitIdentical {
		t.Errorf("LocalCommitRelation(head, head) = %q, %v; want identical", got, err)
	}
	if got, err := m.LocalCommitRelation(t.Context(), repo.id, base, head); err != nil || got != CommitAhead {
		t.Errorf("LocalCommitRelation(base, head) = %q, %v; want ahead", got, err)
	}
	if got, err := m.LocalCommitRelation(t.Context(), repo.id, head, base); err != nil || got != CommitBehind {
		t.Errorf("LocalCommitRelation(head, base) = %q, %v; want behind", got, err)
	}

	segmentGit(t, repo.clone, "checkout", "-q", "-b", "left", repo.base)
	left := segmentCommit(t, repo.clone, "left", map[string]string{"left.txt": "left\n"})
	segmentGit(t, repo.clone, "checkout", "-q", "main")
	segmentGit(t, repo.clone, "checkout", "-q", "-b", "right", repo.base)
	right := segmentCommit(t, repo.clone, "right", map[string]string{"right.txt": "right\n"})
	segmentGit(t, repo.clone, "checkout", "-q", "main")
	if got, err := m.LocalCommitRelation(t.Context(), repo.id, left, right); err != nil || got != CommitDiverged {
		t.Errorf("LocalCommitRelation(left, right) = %q, %v; want diverged", got, err)
	}

	missing := strings.Repeat("c", 40)
	for _, pair := range [][2]string{{base, missing}, {missing, base}} {
		_, err := m.LocalCommitRelation(t.Context(), repo.id, pair[0], pair[1])
		appErr := segmentRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot find") {
			t.Errorf("missing commit detail = %q, want missing commit context", appErr.Detail)
		}
	}
}

// TestLocalCommitRelationUnavailableClone checks missing and unreadable clones.
func TestLocalCommitRelationUnavailableClone(t *testing.T) {
	m := newTestModule(t)
	missing := filepath.Join(t.TempDir(), "missing-clone")
	id := addProject(t, m, Project{Name: "example/segment-relation-missing", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}, missing)
	_, err := m.LocalCommitRelation(t.Context(), id, strings.Repeat("a", 40), strings.Repeat("b", 40))
	appErr := segmentRequireCode(t, err, apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, "cannot open registered clone") {
		t.Errorf("detail = %q, want unreadable clone context", appErr.Detail)
	}
}

// TestLocalCommitRelationNoRemoteFetch checks relation evaluation succeeds
// when the origin is unreachable.
func TestLocalCommitRelationNoRemoteFetch(t *testing.T) {
	m := newTestModule(t)
	repo := newSegmentProject(t, m, "example/segment-relation-offline")
	base := segmentCommit(t, repo.clone, "base", map[string]string{"base.txt": "base\n"})
	head := segmentCommit(t, repo.clone, "head", map[string]string{"head.txt": "head\n"})
	if _, err := segmentGitTry(repo.clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "unreachable.git")); err != nil {
		t.Fatalf("point origin at unreachable path: %v", err)
	}
	if got, err := m.LocalCommitRelation(t.Context(), repo.id, base, head); err != nil || got != CommitAhead {
		t.Errorf("LocalCommitRelation with unreachable origin = %q, %v; want ahead", got, err)
	}
	if got, err := m.LocalCommitRelation(t.Context(), repo.id, head, base); err != nil || got != CommitBehind {
		t.Errorf("LocalCommitRelation reverse with unreachable origin = %q, %v; want behind", got, err)
	}
}

// TestSegmentCallerCancellation checks in-flight cancellation preserves the
// caller's cause and stops the git process for diff and relation calls.
func TestSegmentCallerCancellation(t *testing.T) {
	t.Run("SegmentDiffFiles", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-cancel-diff")
		head := segmentCommit(t, repo.clone, "second", map[string]string{"second.txt": "second\n"})
		dir := t.TempDir()
		marker := filepath.Join(dir, "started")
		pidPath := filepath.Join(dir, "git.pid")
		segmentInstallGit(t, m, segmentHangBody(segmentRealGit(t), marker, pidPath, "diff"))
		cause := errors.New("caller stopped diff")
		segmentWatchCanceled(t, marker, pidPath, cause, func(ctx context.Context) error {
			_, err := m.SegmentDiffFiles(ctx, repo.id, repo.base, head)
			return err
		})
	})

	t.Run("LocalCommitRelation", func(t *testing.T) {
		m := newTestModule(t)
		repo := newSegmentProject(t, m, "example/segment-cancel-relation")
		head := segmentCommit(t, repo.clone, "second", map[string]string{"second.txt": "second\n"})
		dir := t.TempDir()
		marker := filepath.Join(dir, "started")
		pidPath := filepath.Join(dir, "git.pid")
		segmentInstallGit(t, m, segmentHangBody(segmentRealGit(t), marker, pidPath, "merge-base"))
		cause := errors.New("caller stopped relation")
		segmentWatchCanceled(t, marker, pidPath, cause, func(ctx context.Context) error {
			_, err := m.LocalCommitRelation(ctx, repo.id, repo.base, head)
			return err
		})
	})
}
