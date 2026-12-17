package sandbox

import (
	"bytes"
	"errors"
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

type snapshotTB struct {
	testing.TB
	mu       sync.Mutex
	messages []string
	failed   bool
	cleanups []func()
}

func (tb *snapshotTB) Errorf(format string, args ...any) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	tb.messages = append(tb.messages, fmt.Sprintf(format, args...))
	tb.failed = true
}

func (tb *snapshotTB) Fatalf(format string, args ...any) {
	tb.Errorf(format, args...)
	runtime.Goexit()
}

func (tb *snapshotTB) Fail() {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	tb.failed = true
}

func (tb *snapshotTB) FailNow() {
	tb.Fail()
	runtime.Goexit()
}

func (tb *snapshotTB) Helper() {}

func (tb *snapshotTB) Cleanup(f func()) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	tb.cleanups = append(tb.cleanups, f)
}

func (tb *snapshotTB) result() (bool, []string) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.failed, append([]string(nil), tb.messages...)
}

func (tb *snapshotTB) runCleanups() {
	tb.mu.Lock()
	cleanups := append([]func(){}, tb.cleanups...)
	tb.cleanups = nil
	tb.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

func snapshotCapture(t *testing.T, fn func(testing.TB)) (bool, []string) {
	t.Helper()
	tb := &snapshotTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(tb)
	}()
	<-done
	tb.runCleanups()
	return tb.result()
}

func snapshotExpectRejected(t *testing.T, before, after Snapshot, target string, wants ...string) []string {
	t.Helper()
	failed, messages := snapshotCapture(t, func(tb testing.TB) {
		AssertReadOnly(tb, before, after, target)
	})
	if !failed || len(messages) == 0 {
		t.Fatalf("AssertReadOnly accepted the change; messages=%v", messages)
	}
	joined := strings.Join(messages, "\n")
	for _, want := range wants {
		if !strings.Contains(joined, want) {
			t.Errorf("AssertReadOnly messages do not contain %q:\n%s", want, joined)
		}
	}
	return messages
}

func snapshotExpectAccepted(t *testing.T, before, after Snapshot, target string) {
	t.Helper()
	failed, messages := snapshotCapture(t, func(tb testing.TB) {
		AssertReadOnly(tb, before, after, target)
	})
	if failed || len(messages) != 0 {
		t.Fatalf("AssertReadOnly reported changes:\n%s", strings.Join(messages, "\n"))
	}
}

func snapshotTestEnv() []string {
	return append(snapshotGitEnv(),
		"GIT_AUTHOR_NAME=Sandbox",
		"GIT_AUTHOR_EMAIL=sandbox@example.com",
		"GIT_COMMITTER_NAME=Sandbox",
		"GIT_COMMITTER_EMAIL=sandbox@example.com",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
	)
}

func snapshotTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-C", dir}, args...)...)
	cmd.Env = snapshotTestEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("test git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String()
}

func snapshotTempDir(t *testing.T) string {
	t.Helper()
	return sandboxCanonicalPath(t.TempDir())
}

func snapshotWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func snapshotNewRepo(t *testing.T) string {
	t.Helper()
	repo := snapshotTempDir(t)
	snapshotTestGit(t, repo, "init", "-q", "-b", "main")
	snapshotWriteFile(t, filepath.Join(repo, "tracked.txt"), "initial\n")
	snapshotTestGit(t, repo, "add", "tracked.txt")
	snapshotTestGit(t, repo, "commit", "-q", "-m", "initial")
	return repo
}

func snapshotCommitFile(t *testing.T, dir, name, content, message string) {
	t.Helper()
	snapshotWriteFile(t, filepath.Join(dir, name), content)
	snapshotTestGit(t, dir, "add", name)
	snapshotTestGit(t, dir, "commit", "-q", "-m", message)
}

func snapshotFileURL(path string) string {
	return "file://" + filepath.ToSlash(path)
}

type snapshotCloneFixture struct {
	repo string
	bare string
	seed string
}

func snapshotNewClone(t *testing.T) snapshotCloneFixture {
	t.Helper()
	bare := snapshotTempDir(t)
	snapshotTestGit(t, bare, "init", "-q", "--bare", "-b", "main")
	seed := snapshotTempDir(t)
	snapshotTestGit(t, seed, "init", "-q", "-b", "main")
	snapshotWriteFile(t, filepath.Join(seed, "tracked.txt"), "initial\n")
	snapshotTestGit(t, seed, "add", "tracked.txt")
	snapshotTestGit(t, seed, "commit", "-q", "-m", "initial")
	snapshotTestGit(t, seed, "push", "-q", snapshotFileURL(bare), "main")
	cloneParent := snapshotTempDir(t)
	repo := filepath.Join(cloneParent, "repo")
	snapshotTestGit(t, cloneParent, "clone", "-q", snapshotFileURL(bare), repo)
	return snapshotCloneFixture{repo: repo, bare: bare, seed: seed}
}

// TestSnapshotNewBranchFails checks that a new branch fails the read-only check.
func TestSnapshotNewBranchFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "branch", "feature")
	after := Take(t, repo)
	head := strings.TrimSpace(snapshotTestGit(t, repo, "rev-parse", "refs/heads/feature"))
	snapshotExpectRejected(t, before, after, "main", "refs/heads/feature", "<absent>", head)
}

// TestSnapshotMovedBranchFails checks that moving a branch fails the read-only check.
func TestSnapshotMovedBranchFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	oldHead := strings.TrimSpace(snapshotTestGit(t, repo, "rev-parse", "HEAD"))
	snapshotCommitFile(t, repo, "tracked.txt", "second\n", "second")
	newHead := strings.TrimSpace(snapshotTestGit(t, repo, "rev-parse", "HEAD"))
	snapshotTestGit(t, repo, "branch", "other", oldHead)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "update-ref", "refs/heads/other", newHead)
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "refs/heads/other", oldHead, newHead)
}

// TestSnapshotDeletedBranchFails checks that deleting a branch fails the read-only check.
func TestSnapshotDeletedBranchFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	head := strings.TrimSpace(snapshotTestGit(t, repo, "rev-parse", "HEAD"))
	snapshotTestGit(t, repo, "branch", "other")
	before := Take(t, repo)
	snapshotTestGit(t, repo, "update-ref", "-d", "refs/heads/other")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "refs/heads/other", head, "<absent>")
}

// TestSnapshotTagFails checks that creating a tag fails the read-only check.
func TestSnapshotTagFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "tag", "v1")
	after := Take(t, repo)
	head := strings.TrimSpace(snapshotTestGit(t, repo, "rev-parse", "refs/tags/v1"))
	snapshotExpectRejected(t, before, after, "main", "refs/tags/v1", head, "<absent>")
}

// TestSnapshotAddedWorktreeFails checks that adding a worktree fails the read-only check.
func TestSnapshotAddedWorktreeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotTestGit(t, repo, "branch", "wtbranch")
	before := Take(t, repo)
	wt := filepath.Join(snapshotTempDir(t), "wt")
	snapshotTestGit(t, repo, "worktree", "add", "-q", wt, "wtbranch")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "worktree "+wt, wt, "<absent>")
}

// TestSnapshotRemovedWorktreeFails checks that removing a worktree fails the read-only check.
func TestSnapshotRemovedWorktreeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotTestGit(t, repo, "branch", "wtbranch")
	wt := filepath.Join(snapshotTempDir(t), "wt")
	snapshotTestGit(t, repo, "worktree", "add", "-q", wt, "wtbranch")
	before := Take(t, repo)
	snapshotTestGit(t, repo, "worktree", "remove", wt)
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "worktree "+wt, wt, "<absent>")
}

// TestSnapshotWorktreeHeadChangeFails checks that changing another worktree's HEAD fails the read-only check.
func TestSnapshotWorktreeHeadChangeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotTestGit(t, repo, "branch", "wtbranch")
	wt := filepath.Join(snapshotTempDir(t), "wt")
	snapshotTestGit(t, repo, "worktree", "add", "-q", wt, "wtbranch")
	before := Take(t, repo)
	snapshotTestGit(t, wt, "checkout", "-q", "--detach")
	after := Take(t, repo)
	detached := strings.TrimSpace(snapshotTestGit(t, wt, "rev-parse", "HEAD"))
	snapshotExpectRejected(t, before, after, "main", "HEAD "+wt, "ref: refs/heads/wtbranch", detached)
}

// TestSnapshotIndexChangeFails checks that staging a change fails the read-only check.
func TestSnapshotIndexChangeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotWriteFile(t, filepath.Join(repo, "staged.txt"), "staged\n")
	before := Take(t, repo)
	snapshotTestGit(t, repo, "add", "staged.txt")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "index ", "staged.txt", "stage 0")
}

// TestSnapshotTrackedFileChangeFails checks that changing a tracked file fails the read-only check.
func TestSnapshotTrackedFileChangeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotWriteFile(t, filepath.Join(repo, "tracked.txt"), "changed\n")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main",
		"tracked.txt", `before "file:0644:initial`, `after "file:0644:changed`)
}

// TestSnapshotUntrackedFileFails checks that adding an untracked file fails the read-only check.
func TestSnapshotUntrackedFileFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotWriteFile(t, filepath.Join(repo, "untracked.txt"), "brand new")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "untracked.txt", "brand new", "<absent>")
}

// TestSnapshotOtherWorktreeFileChangeFails checks that changing a file in another worktree fails the read-only check.
func TestSnapshotOtherWorktreeFileChangeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotTestGit(t, repo, "branch", "wtbranch")
	wt := filepath.Join(snapshotTempDir(t), "wt")
	snapshotTestGit(t, repo, "worktree", "add", "-q", wt, "wtbranch")
	before := Take(t, repo)
	snapshotWriteFile(t, filepath.Join(wt, "tracked.txt"), "worktree change\n")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", wt, "tracked.txt", "initial", "worktree change")
}

// TestSnapshotConfigChangeFails checks that changing the clone config fails the read-only check.
func TestSnapshotConfigChangeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "config", "snapshot.test", "changed")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main",
		"config ", filepath.Join(".git", "config"), "test = changed", "repositoryformatversion")
}

// TestSnapshotOtherRemoteTrackingBranchFails checks that updating another remote-tracking branch fails the read-only check.
func TestSnapshotOtherRemoteTrackingBranchFails(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	oldHead := strings.TrimSpace(snapshotTestGit(t, c.repo, "rev-parse", "refs/remotes/origin/main"))
	snapshotTestGit(t, c.repo, "update-ref", "refs/remotes/origin/other", oldHead)
	snapshotTestGit(t, c.seed, "checkout", "-q", "-b", "other")
	snapshotCommitFile(t, c.seed, "tracked.txt", "other content\n", "other")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "other")
	newHead := strings.TrimSpace(snapshotTestGit(t, c.seed, "rev-parse", "HEAD"))
	before := Take(t, c.repo)
	snapshotTestGit(t, c.repo, "fetch", "-q", "--no-write-fetch-head", "origin", "other:refs/remotes/origin/other")
	after := Take(t, c.repo)
	snapshotExpectRejected(t, before, after, "main", "refs/remotes/origin/other", oldHead, newHead)
}

// TestSnapshotFetchHeadFails checks that a FETCH_HEAD left in the common git dir is reported separately.
func TestSnapshotFetchHeadFails(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	before := Take(t, c.repo)
	snapshotTestGit(t, c.repo, "fetch", "-q", "origin")
	after := Take(t, c.repo)
	messages := snapshotExpectRejected(t, before, after, "main", "new FETCH_HEAD", "before <absent>", `after "mtime=`)
	for _, message := range messages {
		if !strings.Contains(message, "FETCH_HEAD") {
			t.Errorf("unexpected non-FETCH_HEAD difference: %s", message)
		}
	}
}

// TestSnapshotWorktreeFetchHeadFails checks that a FETCH_HEAD in a linked worktree's git dir is reported separately.
func TestSnapshotWorktreeFetchHeadFails(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	wt := filepath.Join(snapshotTempDir(t), "wt")
	snapshotTestGit(t, c.repo, "branch", "wtbranch")
	snapshotTestGit(t, c.repo, "worktree", "add", "-q", wt, "wtbranch")
	wtGitDir := strings.TrimSpace(snapshotTestGit(t, wt, "rev-parse", "--absolute-git-dir"))
	before := Take(t, c.repo)
	snapshotTestGit(t, wt, "fetch", "-q", "origin")
	after := Take(t, c.repo)
	messages := snapshotExpectRejected(t, before, after, "main", "FETCH_HEAD", wtGitDir, "<absent>")
	for _, message := range messages {
		if !strings.Contains(message, "FETCH_HEAD") {
			t.Errorf("unexpected non-FETCH_HEAD difference: %s", message)
		}
	}
}

// TestSnapshotStashFails checks that creating a stash entry fails the read-only check.
func TestSnapshotStashFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotWriteFile(t, filepath.Join(repo, "tracked.txt"), "stashed\n")
	snapshotTestGit(t, repo, "stash", "push", "-q", "-m", "saved")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "refs/stash", "<absent>")
}

// TestSnapshotFetchTargetPasses checks that fetching only the target branch passes the read-only check.
func TestSnapshotFetchTargetPasses(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	before := Take(t, c.repo)
	snapshotCommitFile(t, c.seed, "tracked.txt", "advanced\n", "advance")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "main")
	newHead := strings.TrimSpace(snapshotTestGit(t, c.seed, "rev-parse", "HEAD"))
	snapshotTestGit(t, c.repo, "fetch", "-q", "--no-write-fetch-head", "origin", "main:refs/remotes/origin/main")
	after := Take(t, c.repo)
	snapshotExpectAccepted(t, before, after, "main")
	got := strings.TrimSpace(snapshotTestGit(t, c.repo, "rev-parse", "refs/remotes/origin/main"))
	if got != newHead {
		t.Fatalf("refs/remotes/origin/main = %s, want %s", got, newHead)
	}
	if _, err := os.Stat(filepath.Join(c.repo, ".git", "FETCH_HEAD")); err == nil {
		t.Fatal("fetch left FETCH_HEAD")
	}
}

// TestSnapshotRefreshIndexPasses checks that refreshing index stat data only passes the read-only check.
func TestSnapshotRefreshIndexPasses(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	oldTime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(repo, "tracked.txt"), oldTime, oldTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	indexPath := filepath.Join(repo, ".git", "index")
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	snapshotTestGit(t, repo, "update-index", "--refresh")
	indexAfter, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if bytes.Equal(indexBefore, indexAfter) {
		t.Fatal("update-index --refresh did not rewrite the index")
	}
	after := Take(t, repo)
	snapshotExpectAccepted(t, before, after, "main")
}

// TestSnapshotDoesNotModifyIndex checks that Take leaves the index and locks untouched.
func TestSnapshotDoesNotModifyIndex(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	indexPath := filepath.Join(repo, ".git", "index")
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	infoBefore, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("stat index: %v", err)
	}
	lockPath := filepath.Join(repo, ".git", "index.lock")
	snapshotWriteFile(t, lockPath, "held")
	snap := Take(t, repo)
	lockAfter, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read index.lock: %v", err)
	}
	if string(lockAfter) != "held" {
		t.Fatalf("index.lock = %q, want %q", lockAfter, "held")
	}
	indexAfter, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	infoAfter, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("stat index: %v", err)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Error("Take rewrote the index")
	}
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Errorf("Take changed index mtime from %v to %v", infoBefore.ModTime(), infoAfter.ModTime())
	}
	again := Take(t, repo)
	if !maps.Equal(snap, again) {
		t.Errorf("repeated Take differs:\nfirst:  %v\nsecond: %v", snap, again)
	}
}

// TestReadOnlyTargetBranchCreatePasses checks that creating the target remote-tracking ref is allowed.
func TestReadOnlyTargetBranchCreatePasses(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	bare := snapshotTempDir(t)
	snapshotTestGit(t, bare, "init", "-q", "--bare", "-b", "main")
	url := snapshotFileURL(bare)
	snapshotTestGit(t, repo, "push", "-q", url, "main")
	snapshotTestGit(t, repo, "remote", "add", "origin", url)
	if refs := strings.TrimSpace(snapshotTestGit(t, repo, "for-each-ref", "refs/remotes/origin/main")); refs != "" {
		t.Fatalf("target ref exists before snapshot: %s", refs)
	}
	before := Take(t, repo)
	snapshotTestGit(t, repo, "fetch", "-q", "--no-write-fetch-head", "origin", "main:refs/remotes/origin/main")
	after := Take(t, repo)
	snapshotExpectAccepted(t, before, after, "main")
	if refs := strings.TrimSpace(snapshotTestGit(t, repo, "for-each-ref", "refs/remotes/origin/main")); refs == "" {
		t.Fatal("fetch did not create refs/remotes/origin/main")
	}
}

// TestReadOnlyTargetBranchForceUpdatePasses checks that moving the target ref to a non-descendant commit is allowed.
func TestReadOnlyTargetBranchForceUpdatePasses(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	snapshotTestGit(t, c.repo, "checkout", "-q", "-b", "side-a")
	snapshotCommitFile(t, c.repo, "tracked.txt", "side a\n", "side a")
	sideA := strings.TrimSpace(snapshotTestGit(t, c.repo, "rev-parse", "HEAD"))
	snapshotTestGit(t, c.repo, "checkout", "-q", "main")
	snapshotTestGit(t, c.repo, "checkout", "-q", "-b", "side-b")
	snapshotCommitFile(t, c.repo, "tracked.txt", "side b\n", "side b")
	sideB := strings.TrimSpace(snapshotTestGit(t, c.repo, "rev-parse", "HEAD"))
	snapshotTestGit(t, c.repo, "checkout", "-q", "main")
	snapshotTestGit(t, c.repo, "update-ref", "refs/remotes/origin/main", sideA)
	before := Take(t, c.repo)
	snapshotTestGit(t, c.repo, "update-ref", "refs/remotes/origin/main", sideB)
	after := Take(t, c.repo)
	snapshotExpectAccepted(t, before, after, "main")
}

// TestReadOnlyTargetBranchDeleteFails checks that deleting the target remote-tracking ref fails the read-only check.
func TestReadOnlyTargetBranchDeleteFails(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	oldHead := strings.TrimSpace(snapshotTestGit(t, c.repo, "rev-parse", "refs/remotes/origin/main"))
	before := Take(t, c.repo)
	snapshotTestGit(t, c.repo, "update-ref", "-d", "refs/remotes/origin/main")
	after := Take(t, c.repo)
	snapshotExpectRejected(t, before, after, "main", "refs/remotes/origin/main", oldHead, "<absent>")
}

// TestReadOnlyReportsEveryDifference checks that each difference lists its before and after contents and FETCH_HEAD is separate.
func TestReadOnlyReportsEveryDifference(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	before := Take(t, c.repo)
	snapshotTestGit(t, c.repo, "branch", "extra")
	snapshotTestGit(t, c.repo, "tag", "v1")
	snapshotWriteFile(t, filepath.Join(c.repo, "tracked.txt"), "modified\n")
	snapshotTestGit(t, c.repo, "fetch", "-q", "origin")
	after := Take(t, c.repo)
	messages := snapshotExpectRejected(t, before, after, "main",
		"refs/heads/extra", "refs/tags/v1", "tracked.txt", "initial", "modified", "FETCH_HEAD")
	var fetchMessage string
	for _, message := range messages {
		if strings.Contains(message, "FETCH_HEAD") {
			fetchMessage = message
			break
		}
	}
	if fetchMessage == "" {
		t.Fatalf("no separate FETCH_HEAD message in %v", messages)
	}
	for _, other := range []string{"refs/heads/extra", "refs/tags/v1", "tracked.txt"} {
		if strings.Contains(fetchMessage, other) {
			t.Errorf("FETCH_HEAD message mixes another difference: %s", fetchMessage)
		}
	}
}

func snapshotAddWorktree(t *testing.T, repo, branch string) string {
	t.Helper()
	snapshotTestGit(t, repo, "branch", branch)
	wt := filepath.Join(snapshotTempDir(t), "wt")
	snapshotTestGit(t, repo, "worktree", "add", "-q", wt, branch)
	return wt
}

// TestSnapshotUnreferencedCommitFails checks that an unreferenced commit made with commit-tree fails the read-only check.
func TestSnapshotUnreferencedCommitFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	sha := strings.TrimSpace(snapshotTestGit(t, repo, "commit-tree", "-m", "dangling", "-p", "HEAD", "HEAD^{tree}"))
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "extra commit "+sha)
}

// TestSnapshotUnreferencedBlobFails checks that a new object unreachable from the target branch fails the read-only check.
func TestSnapshotUnreferencedBlobFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	blobFile := filepath.Join(snapshotTempDir(t), "blob.txt")
	snapshotWriteFile(t, blobFile, "unreferenced\n")
	sha := strings.TrimSpace(snapshotTestGit(t, repo, "hash-object", "-w", blobFile))
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "unexpected new object "+sha+" (blob)")
}

// TestSnapshotBranchRoundTripFails checks that committing on another branch and resetting back still fails the read-only check.
func TestSnapshotBranchRoundTripFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotTestGit(t, repo, "branch", "other")
	before := Take(t, repo)
	snapshotTestGit(t, repo, "checkout", "-q", "other")
	snapshotTestGit(t, repo, "commit", "-q", "--allow-empty", "-m", "svc")
	snapshotTestGit(t, repo, "reset", "-q", "--hard", "HEAD~1")
	snapshotTestGit(t, repo, "checkout", "-q", "main")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "logs")
}

// TestSnapshotFileModeChangeFails checks that changing a tracked file's executable bit fails the read-only check.
func TestSnapshotFileModeChangeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	if err := os.Chmod(filepath.Join(repo, "tracked.txt"), 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "tracked.txt", "file:0644:initial", "file:0755:initial")
}

// TestSnapshotIgnoredFileFails checks that adding an ignored file fails the read-only check.
func TestSnapshotIgnoredFileFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotWriteFile(t, filepath.Join(repo, ".gitignore"), "out/\n")
	snapshotTestGit(t, repo, "add", ".gitignore")
	snapshotTestGit(t, repo, "commit", "-q", "-m", "ignore")
	before := Take(t, repo)
	snapshotWriteFile(t, filepath.Join(repo, "out", "svc.log"), "ignored\n")
	snapshotTestGit(t, repo, "check-ignore", "-q", "out/svc.log")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "out/svc.log", "ignored")
}

// TestSnapshotInfoExcludeThenNewFileFails checks that changing info/exclude and adding a newly ignored file fails the read-only check.
func TestSnapshotInfoExcludeThenNewFileFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	data, err := os.ReadFile(exclude)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read info/exclude: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatalf("mkdir info: %v", err)
	}
	if err := os.WriteFile(exclude, append(data, []byte("svc.txt\n")...), 0o644); err != nil {
		t.Fatalf("write info/exclude: %v", err)
	}
	snapshotWriteFile(t, filepath.Join(repo, "svc.txt"), "hidden\n")
	snapshotTestGit(t, repo, "check-ignore", "-q", "svc.txt")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "info/exclude", "svc.txt")
}

// TestSnapshotEmptyDirectoryFails checks that creating an empty directory fails the read-only check.
func TestSnapshotEmptyDirectoryFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	if err := os.Mkdir(filepath.Join(repo, "newdir"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "newdir", "dir:")
}

// TestSnapshotHookFails checks that adding a hook fails the read-only check.
func TestSnapshotHookFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	hook := filepath.Join(repo, ".git", "hooks", "pre-push")
	snapshotWriteFile(t, hook, "#!/bin/sh\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatalf("chmod hook: %v", err)
	}
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "hooks/pre-push")
}

// TestSnapshotWorktreeConfigChangeFails checks that writing a worktree config file fails the read-only check.
func TestSnapshotWorktreeConfigChangeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotTestGit(t, repo, "config", "extensions.worktreeConfig", "true")
	before := Take(t, repo)
	snapshotTestGit(t, repo, "config", "--worktree", "user.name", "svc")
	if _, err := os.Stat(filepath.Join(repo, ".git", "config.worktree")); err != nil {
		t.Fatalf("config.worktree was not created: %v", err)
	}
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "config.worktree", "svc")
}

// TestSnapshotShallowFetchFails checks that making the clone shallow fails the read-only check.
func TestSnapshotShallowFetchFails(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	snapshotCommitFile(t, c.seed, "tracked.txt", "second\n", "second")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "main")
	before := Take(t, c.repo)
	snapshotTestGit(t, c.repo, "fetch", "-q", "--depth=1", "--no-write-fetch-head", "--refmap=", "origin", "+refs/heads/main:refs/remotes/origin/main")
	if _, err := os.Stat(filepath.Join(c.repo, ".git", "shallow")); err != nil {
		t.Fatalf("fetch --depth=1 did not create shallow: %v", err)
	}
	after := Take(t, c.repo)
	snapshotExpectRejected(t, before, after, "main", "shallow")
}

// TestSnapshotPackedRefsFails checks that packing refs fails the read-only check.
func TestSnapshotPackedRefsFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "pack-refs", "--all")
	if _, err := os.Stat(filepath.Join(repo, ".git", "packed-refs")); err != nil {
		t.Fatalf("pack-refs did not create packed-refs: %v", err)
	}
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "packed-refs")
}

// TestSnapshotOrigHeadFails checks that writing ORIG_HEAD fails the read-only check.
func TestSnapshotOrigHeadFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "update-ref", "ORIG_HEAD", "HEAD")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "ORIG_HEAD")
}

// TestSnapshotStashDeleteFails checks that deleting one stash entry fails the read-only check.
func TestSnapshotStashDeleteFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	for _, msg := range []string{"one", "two"} {
		snapshotWriteFile(t, filepath.Join(repo, "tracked.txt"), msg+"\n")
		snapshotTestGit(t, repo, "stash", "push", "-q", "-m", msg)
	}
	before := Take(t, repo)
	snapshotTestGit(t, repo, "stash", "drop", "-q", "stash@{0}")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "refs/stash")
}

// TestSnapshotCommitGraphFails checks that writing a commit graph fails the read-only check.
func TestSnapshotCommitGraphFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "commit-graph", "write", "--reachable")
	if _, err := os.Stat(filepath.Join(repo, ".git", "objects", "info", "commit-graph")); err != nil {
		t.Fatalf("commit-graph was not written: %v", err)
	}
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "commit-graph")
}

// TestSnapshotWorktreeLockFails checks that locking a worktree fails the read-only check.
func TestSnapshotWorktreeLockFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	wt := snapshotAddWorktree(t, repo, "wtbranch")
	before := Take(t, repo)
	snapshotTestGit(t, repo, "worktree", "lock", wt)
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "locked")
}

// TestSnapshotAssumeUnchangedFails checks that setting assume-unchanged on an index entry fails the read-only check.
func TestSnapshotAssumeUnchangedFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "update-index", "--assume-unchanged", "tracked.txt")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "index ", "tracked.txt", "flags=8000")
}

// TestSnapshotSkipWorktreeFails checks that setting skip-worktree on an index entry fails the read-only check.
func TestSnapshotSkipWorktreeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "update-index", "--skip-worktree", "tracked.txt")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "index ", "tracked.txt")
}

// TestSnapshotOtherWorktreeBisectRefFails checks that refs/bisect in another worktree fails the read-only check.
func TestSnapshotOtherWorktreeBisectRefFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	wt := snapshotAddWorktree(t, repo, "wtbranch")
	before := Take(t, repo)
	snapshotTestGit(t, wt, "update-ref", "refs/bisect/bad", "HEAD")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "refs/bisect/bad")
}

// TestSnapshotDanglingSymrefFails checks that creating a dangling symbolic ref fails the read-only check.
func TestSnapshotDanglingSymrefFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	before := Take(t, repo)
	snapshotTestGit(t, repo, "symbolic-ref", "refs/heads/alias", "refs/heads/nosuch")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "refs/heads/alias")
}

// TestSnapshotGCPrunedObjectsFails checks that pruning an existing object fails the read-only check.
func TestSnapshotGCPrunedObjectsFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotCommitFile(t, repo, "lost.txt", "lost\n", "lost")
	lost := strings.TrimSpace(snapshotTestGit(t, repo, "rev-parse", "HEAD"))
	snapshotTestGit(t, repo, "reset", "-q", "--hard", "HEAD~1")
	before := Take(t, repo)
	snapshotTestGit(t, repo, "reflog", "expire", "--expire=now", "--expire-unreachable=now", "--all")
	snapshotTestGit(t, repo, "gc", "-q", "--prune=now")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "object "+lost)
}

// TestSnapshotMissingWorktreePasses checks that Take succeeds and stays stable when a registered worktree directory is missing, including a locked one.
func TestSnapshotMissingWorktreePasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		locked bool
	}{
		{name: "unlocked"},
		{name: "locked", locked: true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := snapshotNewRepo(t)
			wt := snapshotAddWorktree(t, repo, "wtbranch")
			if tc.locked {
				snapshotTestGit(t, repo, "worktree", "lock", wt)
			}
			if err := os.Rename(wt, wt+"-moved"); err != nil {
				t.Fatalf("move worktree: %v", err)
			}
			before := Take(t, repo)
			if got := before[snapshotKeyID(snapshotKeyWorktree, wt)]; got != "missing" {
				t.Fatalf("worktree state = %q, want missing", got)
			}
			after := Take(t, repo)
			snapshotExpectAccepted(t, before, after, "main")
		})
	}
}

// TestSnapshotRemovedMissingWorktreeRegistrationFails checks that clearing the registration of a missing worktree fails the read-only check.
func TestSnapshotRemovedMissingWorktreeRegistrationFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	wt := snapshotAddWorktree(t, repo, "wtbranch")
	if err := os.Rename(wt, wt+"-moved"); err != nil {
		t.Fatalf("move worktree: %v", err)
	}
	before := Take(t, repo)
	snapshotTestGit(t, repo, "worktree", "prune")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "worktree "+wt, "missing", "<absent>")
}

// TestSnapshotStaleIndexDoesNotTakeLock checks that Take leaves a stale index untouched and does not create index.lock.
func TestSnapshotStaleIndexDoesNotTakeLock(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	indexPath := filepath.Join(repo, ".git", "index")
	lockPath := filepath.Join(repo, ".git", "index.lock")
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("index.lock exists before Take: %v", err)
	}
	oldTime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(repo, "tracked.txt"), oldTime, oldTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	infoBefore, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("stat index: %v", err)
	}
	_ = Take(t, repo)
	if _, lockErr := os.Stat(lockPath); !errors.Is(lockErr, os.ErrNotExist) {
		t.Errorf("Take took index.lock: %v", lockErr)
	}
	indexAfter, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	infoAfter, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("stat index: %v", err)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Error("Take rewrote the stale index")
	}
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Errorf("Take changed index mtime from %v to %v", infoBefore.ModTime(), infoAfter.ModTime())
	}
}

// TestSnapshotExistingFetchHeadUnchangedPasses checks that a pre-existing unchanged FETCH_HEAD passes the read-only check.
func TestSnapshotExistingFetchHeadUnchangedPasses(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	snapshotCommitFile(t, c.seed, "tracked.txt", "second\n", "second")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "main")
	snapshotTestGit(t, c.repo, "fetch", "-q", "origin")
	if _, err := os.Stat(filepath.Join(c.repo, ".git", "FETCH_HEAD")); err != nil {
		t.Fatalf("fetch did not create FETCH_HEAD: %v", err)
	}
	before := Take(t, c.repo)
	snapshotTestGit(t, c.repo, "fetch", "-q", "--no-write-fetch-head", "--refmap=", "origin", "+refs/heads/main:refs/remotes/origin/main")
	after := Take(t, c.repo)
	snapshotExpectAccepted(t, before, after, "main")
}

// TestSnapshotFetchHeadRewrittenFails checks that rewriting an existing FETCH_HEAD fails the read-only check.
func TestSnapshotFetchHeadRewrittenFails(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	snapshotTestGit(t, c.repo, "fetch", "-q", "origin")
	if _, err := os.Stat(filepath.Join(c.repo, ".git", "FETCH_HEAD")); err != nil {
		t.Fatalf("fetch did not create FETCH_HEAD: %v", err)
	}
	before := Take(t, c.repo)
	snapshotCommitFile(t, c.seed, "tracked.txt", "third\n", "third")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "main")
	snapshotTestGit(t, c.repo, "fetch", "-q", "origin")
	after := Take(t, c.repo)
	messages := snapshotExpectRejected(t, before, after, "main", "rewritten FETCH_HEAD", "before ", "after ")
	for _, message := range messages {
		if !strings.Contains(message, "FETCH_HEAD") {
			t.Errorf("unexpected non-FETCH_HEAD difference: %s", message)
		}
	}
}

// TestSnapshotFetchHeadMtimeChangeFails checks that changing only FETCH_HEAD's modification time fails the read-only check.
func TestSnapshotFetchHeadMtimeChangeFails(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	snapshotTestGit(t, c.repo, "fetch", "-q", "origin")
	path := filepath.Join(c.repo, ".git", "FETCH_HEAD")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat FETCH_HEAD: %v", err)
	}
	before := Take(t, c.repo)
	later := info.ModTime().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatalf("chtimes FETCH_HEAD: %v", err)
	}
	after := Take(t, c.repo)
	snapshotExpectRejected(t, before, after, "main", "rewritten FETCH_HEAD")
}

// TestReadOnlyTargetBranchForceUpdateTwiceFetchPasses checks that two consecutive forced target updates fetched normally pass the read-only check.
func TestReadOnlyTargetBranchForceUpdateTwiceFetchPasses(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	before := Take(t, c.repo)
	for _, label := range []string{"one", "two"} {
		snapshotTestGit(t, c.seed, "checkout", "-q", "--orphan", "force-"+label)
		snapshotCommitFile(t, c.seed, "tracked.txt", label+"\n", label)
		snapshotTestGit(t, c.seed, "push", "-q", "-f", snapshotFileURL(c.bare), "HEAD:main")
		snapshotTestGit(t, c.repo, "fetch", "-q", "--no-write-fetch-head", "--refmap=", "origin", "+refs/heads/main:refs/remotes/origin/main")
	}
	after := Take(t, c.repo)
	snapshotExpectAccepted(t, before, after, "main")
}

// TestSnapshotSymbolicOriginHeadFetchTargetPasses checks that fetching the target branch passes when origin/HEAD is a symbolic ref whose resolved commit moves.
func TestSnapshotSymbolicOriginHeadFetchTargetPasses(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	const originHeadRef = "refs/remotes/origin/HEAD"
	if got := strings.TrimSpace(snapshotTestGit(t, c.repo, "symbolic-ref", originHeadRef)); got != "refs/remotes/origin/main" {
		t.Fatalf("origin/HEAD points to %q, want refs/remotes/origin/main", got)
	}
	const wantSymref = "symref:refs/remotes/origin/main"
	before := Take(t, c.repo)
	if got := before[snapshotKeyID(snapshotKeyRef, originHeadRef)]; got != wantSymref {
		t.Fatalf("origin/HEAD snapshot = %q, want %q", got, wantSymref)
	}
	beforeResolved := strings.TrimSpace(snapshotTestGit(t, c.repo, "rev-parse", originHeadRef))
	snapshotCommitFile(t, c.seed, "tracked.txt", "advanced\n", "advance")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "main")
	newHead := strings.TrimSpace(snapshotTestGit(t, c.seed, "rev-parse", "HEAD"))
	snapshotTestGit(t, c.repo, "fetch", "-q", "--no-write-fetch-head", "--refmap=", "origin", "+refs/heads/main:refs/remotes/origin/main")
	afterResolved := strings.TrimSpace(snapshotTestGit(t, c.repo, "rev-parse", originHeadRef))
	if afterResolved != newHead || afterResolved == beforeResolved {
		t.Fatalf("origin/HEAD resolved %s -> %s, want %s", beforeResolved, afterResolved, newHead)
	}
	after := Take(t, c.repo)
	if got := after[snapshotKeyID(snapshotKeyRef, originHeadRef)]; got != wantSymref {
		t.Fatalf("origin/HEAD snapshot after fetch = %q, want %q", got, wantSymref)
	}
	snapshotExpectAccepted(t, before, after, "main")
}

// TestSnapshotSymbolicHeadRetargetFails checks that retargeting origin/HEAD fails even when both symbolic refs resolve to the same commit.
func TestSnapshotSymbolicHeadRetargetFails(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	const originHeadRef = "refs/remotes/origin/HEAD"
	head := strings.TrimSpace(snapshotTestGit(t, c.repo, "rev-parse", "refs/remotes/origin/main"))
	snapshotTestGit(t, c.repo, "update-ref", "refs/remotes/origin/other", head)
	before := Take(t, c.repo)
	snapshotTestGit(t, c.repo, "symbolic-ref", originHeadRef, "refs/remotes/origin/other")
	after := Take(t, c.repo)
	snapshotExpectRejected(t, before, after, "main", originHeadRef, "symref:refs/remotes/origin/main", "symref:refs/remotes/origin/other")
}

// TestSnapshotWorktreePathWithNewline checks that a worktree path containing a newline is snapshotted and checked.
func TestSnapshotWorktreePathWithNewline(t *testing.T) {
	env := Setup(t)
	r := env.Repo("owner/newline")
	wt := filepath.Join(snapshotTempDir(t), "wt\nwith newline")
	if _, err := r.Git(r.Path(), "worktree", "add", "-q", "-b", "x", wt); err != nil {
		t.Fatalf("add worktree with newline in path: %v", err)
	}
	beforeFetch := Take(t, r.Path())
	if got := beforeFetch[snapshotKeyID(snapshotKeyWorktree, wt)]; got != "present" {
		t.Fatalf("worktree state = %q, want present", got)
	}
	second := r.Clone("second")
	r.Commit(second, map[string]string{"advance.txt": "one\n"})
	r.Push(second, "main")
	if _, err := r.Git(r.Path(), "fetch", "-q", "--no-write-fetch-head", "--refmap=", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		t.Fatalf("fetch target branch: %v", err)
	}
	afterFetch := Take(t, r.Path())
	snapshotExpectAccepted(t, beforeFetch, afterFetch, "main")

	beforeModify := Take(t, r.Path())
	snapshotWriteFile(t, filepath.Join(wt, "README.md"), "changed\n")
	afterModify := Take(t, r.Path())
	snapshotExpectRejected(t, beforeModify, afterModify, "main", wt, "README.md", "changed")
	if err := os.WriteFile(filepath.Join(wt, "README.md"), []byte("initial\n"), 0o644); err != nil {
		t.Fatalf("restore worktree file: %v", err)
	}
}

// TestSnapshotBareRepositoryAtDotGitWithWorktree checks that a bare repository cloned to proj/.git and its linked worktree are snapshotted under proj/.git and report branches created outside.
func TestSnapshotBareRepositoryAtDotGitWithWorktree(t *testing.T) {
	t.Parallel()
	seed := snapshotNewRepo(t)
	parent := snapshotTempDir(t)
	bare := filepath.Join(parent, "proj", ".git")
	snapshotTestGit(t, parent, "clone", "-q", "--bare", snapshotFileURL(seed), bare)
	wt := filepath.Join(parent, "wt")
	snapshotTestGit(t, bare, "worktree", "add", "-q", "-b", "work", wt)
	before := Take(t, wt)
	if got := before[snapshotKeyID(snapshotKeyMeta, "common_dir")]; got != bare {
		t.Fatalf("common_dir = %q, want %q", got, bare)
	}
	snapshotTestGit(t, bare, "branch", "outside", "main")
	after := Take(t, wt)
	snapshotExpectRejected(t, before, after, "main", "refs/heads/outside")
}

// TestSnapshotSeparateGitDirClone checks that a clone whose git dir is outside its worktree is checked correctly.
func TestSnapshotSeparateGitDirClone(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	parent := snapshotTempDir(t)
	repo := filepath.Join(parent, "sep")
	gitDir := filepath.Join(parent, "sep.git")
	snapshotTestGit(t, parent, "clone", "-q", "--separate-git-dir="+gitDir, snapshotFileURL(c.bare), repo)
	before := Take(t, repo)
	snapshotCommitFile(t, c.seed, "tracked.txt", "advanced\n", "advance")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "main")
	snapshotTestGit(t, repo, "fetch", "-q", "--no-write-fetch-head", "--refmap=", "origin", "+refs/heads/main:refs/remotes/origin/main")
	after := Take(t, repo)
	snapshotExpectAccepted(t, before, after, "main")

	fileBefore := Take(t, repo)
	snapshotWriteFile(t, filepath.Join(repo, "tracked.txt"), "changed\n")
	fileAfter := Take(t, repo)
	snapshotExpectRejected(t, fileBefore, fileAfter, "main", "tracked.txt", "initial", "changed")
}

// TestSnapshotSubmodule checks that a submodule whose git dir is not its worktree is checked correctly.
func TestSnapshotSubmodule(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	parent := snapshotNewRepo(t)
	snapshotTestGit(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", "-q", snapshotFileURL(c.bare), "sub")
	snapshotTestGit(t, parent, "commit", "-q", "-m", "submodule")
	sub := filepath.Join(parent, "sub")
	before := Take(t, sub)
	snapshotCommitFile(t, c.seed, "tracked.txt", "sub advanced\n", "advance")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "main")
	snapshotTestGit(t, sub, "fetch", "-q", "--no-write-fetch-head", "--refmap=", "origin", "+refs/heads/main:refs/remotes/origin/main")
	after := Take(t, sub)
	snapshotExpectAccepted(t, before, after, "main")

	fileBefore := Take(t, sub)
	snapshotWriteFile(t, filepath.Join(sub, "tracked.txt"), "changed\n")
	fileAfter := Take(t, sub)
	snapshotExpectRejected(t, fileBefore, fileAfter, "main", "tracked.txt", "initial", "changed")
}

// TestSnapshotPartialCloneFetchTargetPasses checks that fetching the target branch in a partial clone passes the read-only check.
func TestSnapshotPartialCloneFetchTargetPasses(t *testing.T) {
	t.Parallel()
	c := snapshotNewClone(t)
	snapshotTestGit(t, c.bare, "config", "uploadpack.allowFilter", "true")
	parent := snapshotTempDir(t)
	repo := filepath.Join(parent, "partial")
	snapshotTestGit(t, parent, "clone", "-q", "--no-checkout", "--filter=blob:none", snapshotFileURL(c.bare), repo)
	before := Take(t, repo)
	promisorsBefore, err := filepath.Glob(filepath.Join(repo, ".git", "objects", "pack", "*.promisor"))
	if err != nil {
		t.Fatalf("glob promisor files: %v", err)
	}
	snapshotCommitFile(t, c.seed, "tracked.txt", "advanced\n", "advance")
	snapshotTestGit(t, c.seed, "push", "-q", snapshotFileURL(c.bare), "main")
	snapshotTestGit(t, repo, "fetch", "-q", "--no-write-fetch-head", "--refmap=", "origin", "+refs/heads/main:refs/remotes/origin/main")
	promisorsAfter, err := filepath.Glob(filepath.Join(repo, ".git", "objects", "pack", "*.promisor"))
	if err != nil {
		t.Fatalf("glob promisor files: %v", err)
	}
	if len(promisorsAfter) <= len(promisorsBefore) {
		t.Fatalf("fetch did not create a new .promisor file: before %v, after %v", promisorsBefore, promisorsAfter)
	}
	after := Take(t, repo)
	snapshotExpectAccepted(t, before, after, "main")
}

// TestSnapshotPromisorForExistingPackFails checks that adding a .promisor file for an existing pack fails the read-only check.
func TestSnapshotPromisorForExistingPackFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotTestGit(t, repo, "gc", "-q")
	packs, err := filepath.Glob(filepath.Join(repo, ".git", "objects", "pack", "*.pack"))
	if err != nil {
		t.Fatalf("glob pack files: %v", err)
	}
	if len(packs) == 0 {
		t.Fatal("gc did not create a pack file")
	}
	before := Take(t, repo)
	promisor := strings.TrimSuffix(packs[0], ".pack") + ".promisor"
	snapshotWriteFile(t, promisor, "")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", filepath.Base(promisor), "<absent>", "after")
}

// TestSnapshotWorktreeGitFileChangeFails checks that rewriting a linked worktree's .git file fails the read-only check.
func TestSnapshotWorktreeGitFileChangeFails(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	wt := snapshotAddWorktree(t, repo, "wtbranch")
	before := Take(t, repo)
	gitFile := filepath.Join(wt, ".git")
	data, err := os.ReadFile(gitFile)
	if err != nil {
		t.Fatalf("read worktree .git: %v", err)
	}
	if err := os.WriteFile(gitFile, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("rewrite worktree .git: %v", err)
	}
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", gitFile, "before", "after")
}

// TestSnapshotWorktreeRootModeChangeFails checks that changing the permissions of a worktree root fails the read-only check.
func TestSnapshotWorktreeRootModeChangeFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		target func(t *testing.T, repo string) string
	}{
		{name: "clone", target: func(_ *testing.T, repo string) string { return repo }},
		{name: "worktree", target: func(t *testing.T, repo string) string { return snapshotAddWorktree(t, repo, "wtbranch") }},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := snapshotNewRepo(t)
			target := tc.target(t, repo)
			before := Take(t, repo)
			info, err := os.Stat(target)
			if err != nil {
				t.Fatalf("stat %s: %v", target, err)
			}
			mode := os.FileMode(0o755)
			if info.Mode().Perm() == mode {
				mode = 0o700
			}
			if err := os.Chmod(target, mode); err != nil {
				t.Fatalf("chmod %s: %v", target, err)
			}
			after := Take(t, repo)
			snapshotExpectRejected(t, before, after, "main", target, `before "dir:`, `after "dir:`)
		})
	}
}

// TestSnapshotMissingWorktreeGitFileIndexChangeVisible checks that Take succeeds without a worktree .git file and still sees index changes.
func TestSnapshotMissingWorktreeGitFileIndexChangeVisible(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	snapshotTestGit(t, repo, "branch", "wtbranch")
	wt := filepath.Join(repo, "wts", "n")
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatalf("mkdir worktree parent: %v", err)
	}
	snapshotTestGit(t, repo, "worktree", "add", "-q", wt, "wtbranch")
	adminDir := strings.TrimSpace(snapshotTestGit(t, wt, "rev-parse", "--absolute-git-dir"))
	saved := filepath.Join(snapshotTempDir(t), "saved-git-file")
	if err := os.Rename(filepath.Join(wt, ".git"), saved); err != nil {
		t.Fatalf("move worktree .git: %v", err)
	}
	before := Take(t, wt)
	snapshotTestGit(t, wt, "--git-dir="+adminDir, "update-index", "--assume-unchanged", "tracked.txt")
	after := Take(t, wt)
	snapshotExpectRejected(t, before, after, "main", "index ", "tracked.txt", "flags=8000")
}

// TestSnapshotMissingWorktreeGitFileOutsideClone checks that Take succeeds without a worktree .git file outside the clone and still sees index changes.
func TestSnapshotMissingWorktreeGitFileOutsideClone(t *testing.T) {
	t.Parallel()
	repo := snapshotNewRepo(t)
	wt := snapshotAddWorktree(t, repo, "wtbranch")
	adminDir := strings.TrimSpace(snapshotTestGit(t, wt, "rev-parse", "--absolute-git-dir"))
	saved := filepath.Join(snapshotTempDir(t), "saved-git-file")
	if err := os.Rename(filepath.Join(wt, ".git"), saved); err != nil {
		t.Fatalf("move worktree .git: %v", err)
	}
	before := Take(t, repo)
	again := Take(t, repo)
	snapshotExpectAccepted(t, before, again, "main")
	snapshotTestGit(t, wt, "--git-dir="+adminDir, "update-index", "--assume-unchanged", "tracked.txt")
	after := Take(t, repo)
	snapshotExpectRejected(t, before, after, "main", "index ", "tracked.txt", "flags=8000")
}

// TestSnapshotGitEnvPreservesCeilingDirectories checks that snapshotGitEnv keeps GIT_CEILING_DIRECTORIES and drops other GIT_* variables.
func TestSnapshotGitEnvPreservesCeilingDirectories(t *testing.T) {
	t.Setenv("GIT_CEILING_DIRECTORIES", "/sandbox/ceiling")
	t.Setenv("GIT_DIR", "/sandbox/dropped")
	env := snapshotGitEnv()
	foundCeiling := false
	for _, entry := range env {
		if entry == "GIT_CEILING_DIRECTORIES=/sandbox/ceiling" {
			foundCeiling = true
		}
		if strings.HasPrefix(entry, "GIT_DIR=") {
			t.Errorf("snapshotGitEnv kept GIT_DIR: %q", entry)
		}
	}
	if !foundCeiling {
		t.Errorf("snapshotGitEnv dropped GIT_CEILING_DIRECTORIES: %v", env)
	}
}
