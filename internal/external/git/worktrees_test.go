package git

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func mustRepoGit(t *testing.T, repo *sandbox.Repo, dir string, args ...string) string {
	t.Helper()
	out, err := repo.Git(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(out)
}

func findWorktree(t *testing.T, wts []Worktree, path string) Worktree {
	t.Helper()
	want := canonicalPath(path)
	for _, wt := range wts {
		if canonicalPath(wt.Path) == want {
			return wt
		}
	}
	t.Fatalf("worktree %q not found in %+v", path, wts)
	return Worktree{}
}

// TestLocalHeads checks sorted local branch names and commits in a clone and a
// bare repository.
func TestLocalHeads(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/heads")
	clone := repo.Path()
	r := New(Options{})
	ctx := context.Background()

	mustRepoGit(t, repo, clone, "branch", "feat/branch")
	mustRepoGit(t, repo, clone, "branch", "z-last")
	mustRepoGit(t, repo, clone, "branch", "a-first")
	mainCommit := mustRepoGit(t, repo, clone, "rev-parse", "refs/heads/main")

	zWorktree := repo.Worktree(clone, "z-last")
	zCommit := repo.Commit(zWorktree, map[string]string{"z.txt": "z\n"})
	if zCommit == mainCommit {
		t.Fatalf("z-last commit = %s, want a new commit", zCommit)
	}

	got, err := r.LocalHeads(ctx, clone)
	if err != nil {
		t.Fatalf("LocalHeads: %v", err)
	}
	want := []Ref{
		{Name: "a-first", Commit: mainCommit},
		{Name: "feat/branch", Commit: mainCommit},
		{Name: "main", Commit: mainCommit},
		{Name: "z-last", Commit: zCommit},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("LocalHeads = %+v, want %+v", got, want)
	}

	bareParent := t.TempDir()
	barePath := filepath.Join(bareParent, "bare.git")
	mustRepoGit(t, repo, bareParent, "clone", "--bare", "-q", "https://github.com/owner/heads.git", barePath)
	gotBare, err := r.LocalHeads(ctx, barePath)
	if err != nil {
		t.Fatalf("LocalHeads(bare): %v", err)
	}
	wantBare := []Ref{{Name: "main", Commit: repo.RemoteHeads()["main"]}}
	if !reflect.DeepEqual(gotBare, wantBare) {
		t.Errorf("LocalHeads(bare) = %+v, want %+v", gotBare, wantBare)
	}
}

// TestWorktrees lists ordinary, detached, unborn, linked and special-path
// worktrees with their branches and commits.
func TestWorktrees(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/worktrees")
	clone := repo.Path()
	r := New(Options{})
	ctx := context.Background()
	mainCommit := mustRepoGit(t, repo, clone, "rev-parse", "refs/heads/main")

	linked := repo.Worktree(clone, "feat/branch")

	detached := filepath.Join(t.TempDir(), "detached")
	mustRepoGit(t, repo, clone, "worktree", "add", "-q", "--detach", detached, mainCommit)

	orphan := filepath.Join(t.TempDir(), "orphan")
	mustRepoGit(t, repo, clone, "worktree", "add", "-q", "--detach", orphan, mainCommit)
	mustRepoGit(t, repo, orphan, "checkout", "-q", "--orphan", "orphan-branch")

	got, err := r.Worktrees(ctx, clone)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("Worktrees returned %d entries, want 4: %+v", len(got), got)
	}
	if !got[0].Main {
		t.Errorf("first worktree Main = false, want true: %+v", got[0])
	}
	for _, want := range []Worktree{
		{Path: testPath(t, clone), Branch: "main", Commit: mainCommit, Main: true},
		{Path: testPath(t, linked), Branch: "feat/branch", Commit: mainCommit},
		{Path: testPath(t, detached), Commit: mainCommit},
		{Path: testPath(t, orphan), Branch: "orphan-branch"},
	} {
		gotWT := findWorktree(t, got, want.Path)
		if gotWT != want {
			t.Errorf("worktree %q = %+v, want %+v", want.Path, gotWT, want)
		}
	}
}

// TestWorktreesPathWithNewline checks a worktree path containing spaces and a
// newline.
func TestWorktreesPathWithNewline(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/newline")
	dir := t.TempDir()
	mustRepoGit(t, repo, dir, "init", "-q", "-b", "main")
	repo.Edit(dir, func() {
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("initial\n"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
	})
	mustRepoGit(t, repo, dir, "add", "README.md")
	mustRepoGit(t, repo, dir, "commit", "-q", "-m", "initial")
	commit := mustRepoGit(t, repo, dir, "rev-parse", "HEAD")
	special := filepath.Join(t.TempDir(), "wt with space\nand newline")
	mustRepoGit(t, repo, dir, "worktree", "add", "-q", "-b", "special/branch", special, commit)

	got, err := New(Options{}).Worktrees(context.Background(), dir)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	for _, want := range []Worktree{
		{Path: testPath(t, dir), Branch: "main", Commit: commit, Main: true},
		{Path: testPath(t, special), Branch: "special/branch", Commit: commit},
	} {
		gotWT := findWorktree(t, got, want.Path)
		if gotWT != want {
			t.Errorf("worktree %q = %+v, want %+v", want.Path, gotWT, want)
		}
	}
}

// TestWorktreesMissing reports worktrees whose directory is gone, including a
// locked worktree.
func TestWorktreesMissing(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/missing")
	clone := repo.Path()
	r := New(Options{})
	ctx := context.Background()
	mainCommit := mustRepoGit(t, repo, clone, "rev-parse", "refs/heads/main")

	unlocked := repo.Worktree(clone, "gone")
	repo.Edit(unlocked, func() {
		if err := os.Rename(unlocked, unlocked+"-away"); err != nil {
			t.Fatalf("move worktree: %v", err)
		}
	})

	locked := repo.Worktree(clone, "locked-gone")
	mustRepoGit(t, repo, clone, "worktree", "lock", locked)
	repo.Edit(locked, func() {
		if err := os.Rename(locked, locked+"-away"); err != nil {
			t.Fatalf("move locked worktree: %v", err)
		}
	})

	got, err := r.Worktrees(ctx, clone)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	for _, want := range []Worktree{
		{Path: testPath(t, unlocked), Branch: "gone", Commit: mainCommit, Missing: true},
		{Path: testPath(t, locked), Branch: "locked-gone", Commit: mainCommit, Missing: true},
	} {
		gotWT := findWorktree(t, got, want.Path)
		if gotWT != want {
			t.Errorf("worktree %q = %+v, want %+v", want.Path, gotWT, want)
		}
	}
	if mainWT := findWorktree(t, got, clone); mainWT.Missing {
		t.Errorf("main worktree Missing = true: %+v", mainWT)
	}
}

// TestWorktreesBare checks the single entry reported for a bare repository.
func TestWorktreesBare(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/bare")
	parent := t.TempDir()
	barePath := filepath.Join(parent, "bare.git")
	mustRepoGit(t, repo, parent, "clone", "--bare", "-q", "https://github.com/owner/bare.git", barePath)

	got, err := New(Options{}).Worktrees(context.Background(), barePath)
	if err != nil {
		t.Fatalf("Worktrees(bare): %v", err)
	}
	want := []Worktree{{Path: testPath(t, barePath), Main: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Worktrees(bare) = %+v, want %+v", got, want)
	}
}

func conflictingWorktree(t *testing.T, env *sandbox.Env, project, branch string) (*sandbox.Repo, string, string) {
	t.Helper()
	repo := env.Repo(project)
	clone := repo.Path()
	wt := repo.Worktree(clone, branch)
	repo.Commit(wt, map[string]string{"README.md": "branch change\n"})
	repo.Commit(clone, map[string]string{"README.md": "main change\n"})
	return repo, clone, wt
}

// TestWorktreesRebaseMerge checks that a worktree stopped in a merge-backend
// rebase conflict reports the branch being rebased.
func TestWorktreesRebaseMerge(t *testing.T) {
	env := sandbox.Setup(t)
	repo, clone, wt := conflictingWorktree(t, env, "owner/rebase-merge", "feat/branch")
	if _, err := repo.Git(wt, "rebase", "main"); err == nil {
		t.Fatal("rebase succeeded, want conflict")
	}

	got, err := New(Options{}).Worktrees(context.Background(), clone)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	if found := findWorktree(t, got, wt); found.Branch != "feat/branch" {
		t.Errorf("rebasing worktree Branch = %q, want %q", found.Branch, "feat/branch")
	}
}

// TestWorktreesRebaseApply checks that a worktree stopped in an apply-backend
// rebase conflict reports the branch being rebased.
func TestWorktreesRebaseApply(t *testing.T) {
	env := sandbox.Setup(t)
	repo, clone, wt := conflictingWorktree(t, env, "owner/rebase-apply", "apply/branch")
	if _, err := repo.Git(wt, "rebase", "--apply", "main"); err == nil {
		t.Fatal("rebase succeeded, want conflict")
	}

	got, err := New(Options{}).Worktrees(context.Background(), clone)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	if found := findWorktree(t, got, wt); found.Branch != "apply/branch" {
		t.Errorf("rebasing worktree Branch = %q, want %q", found.Branch, "apply/branch")
	}
}

// TestWorktreesRebaseDetached checks that a detached worktree stopped in a
// rebase conflict has an empty Branch.
func TestWorktreesRebaseDetached(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/rebase-detached")
	clone := repo.Path()

	topic := repo.Worktree(clone, "topic")
	topicCommit := repo.Commit(topic, map[string]string{"README.md": "topic change\n"})
	detached := filepath.Join(t.TempDir(), "detached")
	mustRepoGit(t, repo, clone, "worktree", "add", "-q", "--detach", detached, topicCommit)
	repo.Commit(clone, map[string]string{"README.md": "main change\n"})

	if _, err := repo.Git(detached, "rebase", "main"); err == nil {
		t.Fatal("rebase succeeded, want conflict")
	}
	got, err := New(Options{}).Worktrees(context.Background(), clone)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	if found := findWorktree(t, got, detached); found.Branch != "" {
		t.Errorf("detached rebasing worktree Branch = %q, want empty", found.Branch)
	}
}

// TestWorktreesPathReplacedByFile checks that a worktree path or its parent
// replaced by a regular file marks only that worktree as missing.
func TestWorktreesPathReplacedByFile(t *testing.T) {
	_ = sandbox.Setup(t)
	root := t.TempDir()
	clone := filepath.Join(root, "repo")
	runGit(t, root, "init", "-q", "-b", "main", clone)
	writeTestFile(t, filepath.Join(clone, "README.md"), "initial\n")
	runGit(t, clone, "add", "README.md")
	runGit(t, clone, "commit", "-q", "-m", "initial")
	mainCommit := runGit(t, clone, "rev-parse", "HEAD")

	direct := filepath.Join(t.TempDir(), "direct")
	runGit(t, clone, "worktree", "add", "-q", "--detach", direct, mainCommit)
	if err := os.Rename(direct, direct+"-away"); err != nil {
		t.Fatalf("move direct worktree: %v", err)
	}
	if err := os.WriteFile(direct, []byte("x\n"), 0o600); err != nil {
		t.Fatalf("write file at worktree path: %v", err)
	}

	parent := filepath.Join(t.TempDir(), "parent")
	nested := filepath.Join(parent, "nested")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatalf("create parent: %v", err)
	}
	runGit(t, clone, "worktree", "add", "-q", "--detach", nested, mainCommit)
	if err := os.Rename(nested, filepath.Join(t.TempDir(), "nested-away")); err != nil {
		t.Fatalf("move nested worktree: %v", err)
	}
	if err := os.Remove(parent); err != nil {
		t.Fatalf("remove parent dir: %v", err)
	}
	if err := os.WriteFile(parent, []byte("x\n"), 0o600); err != nil {
		t.Fatalf("replace parent with file: %v", err)
	}

	got, err := New(Options{}).Worktrees(context.Background(), clone)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	for _, path := range []string{direct, nested} {
		found := findWorktree(t, got, testPath(t, path))
		if !found.Missing {
			t.Errorf("worktree %q Missing = false, want true: %+v", path, found)
		}
	}
	if mainWT := findWorktree(t, got, testPath(t, clone)); mainWT.Missing || mainWT.Branch != "main" {
		t.Errorf("main worktree = %+v, want present on main", mainWT)
	}
}

// TestWorktreesHeadOutsideRefsHeads checks that a worktree whose HEAD points
// outside refs/heads is returned with an empty Branch instead of failing the
// whole list.
func TestWorktreesHeadOutsideRefsHeads(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/worktree-jj")
	clone := repo.Path()
	mainCommit := mustRepoGit(t, repo, clone, "rev-parse", "refs/heads/main")
	wt := filepath.Join(t.TempDir(), "jj-wt")
	mustRepoGit(t, repo, clone, "worktree", "add", "-q", "--detach", wt, mainCommit)
	mustRepoGit(t, repo, clone, "update-ref", "refs/jj/root", mainCommit)
	mustRepoGit(t, repo, wt, "symbolic-ref", "HEAD", "refs/jj/root")

	got, err := New(Options{}).Worktrees(context.Background(), clone)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	found := findWorktree(t, got, wt)
	if found.Branch != "" || found.Commit != mainCommit {
		t.Errorf("worktree with refs/jj/root HEAD = %+v, want empty Branch and commit %s", found, mainCommit)
	}
	if mainWT := findWorktree(t, got, clone); mainWT.Branch != "main" {
		t.Errorf("main worktree Branch = %q, want main", mainWT.Branch)
	}
}

// TestWorktreesRebaseSwitchedBranch checks that after switching to another
// branch while a rebase is paused, Worktrees reports the branch git lists.
func TestWorktreesRebaseSwitchedBranch(t *testing.T) {
	env := sandbox.Setup(t)
	repo, clone, wt := conflictingWorktree(t, env, "owner/rebase-switched", "feat/branch")
	mustRepoGit(t, repo, clone, "branch", "other", "main")
	if _, err := repo.Git(wt, "rebase", "main"); err == nil {
		t.Fatal("rebase succeeded, want conflict")
	}
	if _, err := repo.Git(wt, "checkout", "-f", "other"); err != nil {
		t.Fatalf("checkout other during rebase: %v", err)
	}

	got, err := New(Options{}).Worktrees(context.Background(), clone)
	if err != nil {
		t.Fatalf("Worktrees: %v", err)
	}
	if found := findWorktree(t, got, wt); found.Branch != "other" {
		t.Errorf("switched rebasing worktree Branch = %q, want other", found.Branch)
	}
}
