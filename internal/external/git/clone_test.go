package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

// TestCloneLocations checks that Clone resolves subdirectories, linked
// worktrees, symlinks, and bare repositories to the same main path.
func TestCloneLocations(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/clone")
	clone := repo.Path()
	want := testPath(t, clone)
	r := New(Options{})
	ctx := context.Background()

	if got, err := r.Clone(ctx, clone); err != nil || got != want {
		t.Fatalf("Clone(clone) = %q, %v; want %q", got, err, want)
	}

	subdir := filepath.Join(clone, "nested", "dir")
	repo.Edit(clone, func() {
		if err := os.MkdirAll(subdir, 0o700); err != nil {
			t.Fatalf("create subdir: %v", err)
		}
	})
	if got, err := r.Clone(ctx, subdir); err != nil || got != want {
		t.Errorf("Clone(subdir) = %q, %v; want %q", got, err, want)
	}

	worktree := repo.Worktree(clone, "feature/branch")
	if got, err := r.Clone(ctx, worktree); err != nil || got != want {
		t.Errorf("Clone(worktree) = %q, %v; want %q", got, err, want)
	}

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(clone, link); err != nil {
		t.Fatalf("symlink clone: %v", err)
	}
	if got, err := r.Clone(ctx, link); err != nil || got != want {
		t.Errorf("Clone(symlink) = %q, %v; want %q", got, err, want)
	}

	bareParent := t.TempDir()
	barePath := filepath.Clean(filepath.Join(bareParent, "bare.git"))
	if _, err := repo.Git(bareParent, "clone", "--bare", "-q", "https://github.com/owner/clone.git", barePath); err != nil {
		t.Fatalf("create bare clone: %v", err)
	}
	wantBare := testPath(t, barePath)
	if got, err := r.Clone(ctx, barePath); err != nil || got != wantBare {
		t.Errorf("Clone(bare) = %q, %v; want %q", got, err, wantBare)
	}
}

// TestCloneNotRepo checks the three ErrNotRepo cases and that other git
// failures remain *ExitError.
func TestCloneNotRepo(t *testing.T) {
	_ = sandbox.Setup(t)
	base := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", base)
	r := New(Options{})
	ctx := context.Background()

	missing := filepath.Join(base, "missing")
	if _, err := r.Clone(ctx, missing); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Clone(missing) error = %v, want ErrNotRepo", err)
	} else if !startsInEnglish(err.Error()) {
		t.Errorf("Clone(missing) error = %q, want an English start", err.Error())
	}

	file := filepath.Join(base, "file.txt")
	if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := r.Clone(ctx, file); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Clone(file) error = %v, want ErrNotRepo", err)
	}
	underFile := filepath.Join(file, "child")
	if _, err := r.Clone(ctx, underFile); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Clone(under file) error = %v, want ErrNotRepo", err)
	}

	emptyDir := filepath.Join(base, "empty")
	if err := os.MkdirAll(emptyDir, 0o700); err != nil {
		t.Fatalf("create empty dir: %v", err)
	}
	if _, err := r.Clone(ctx, emptyDir); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Clone(empty dir) error = %v, want ErrNotRepo", err)
	}

	canceled, cancel := context.WithCancelCause(ctx)
	cause := errors.New("stop test")
	cancel(cause)
	if _, err := r.Clone(canceled, missing); !errors.Is(err, cause) {
		t.Errorf("Clone(canceled, missing) error = %v, want cause wrapped", err)
	} else if errors.Is(err, ErrNotRepo) {
		t.Errorf("Clone(canceled, missing) error = %v, must not be ErrNotRepo", err)
	}

	script := writeFakeGit(t, `#!/bin/sh
printf 'fatal: detected dubious ownership in repository at /tmp/x\n' >&2
exit 128
`)
	fake := New(Options{Git: script})
	_, err := fake.Clone(ctx, t.TempDir())
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Clone(dubious ownership) error = %v, want *ExitError", err)
	}
	if errors.Is(err, ErrNotRepo) {
		t.Errorf("Clone(dubious ownership) error = %v, must not be ErrNotRepo", err)
	}
	if exitErr.Code != 128 || !strings.Contains(exitErr.Stderr, "dubious ownership") {
		t.Errorf("ExitError = %+v, want code 128 with stderr", exitErr)
	}
}

// TestOriginURL checks that OriginURL returns the raw configured URL rather
// than the insteadOf-expanded URL.
func TestOriginURL(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/origin")
	r := New(Options{})
	ctx := context.Background()

	got, err := r.OriginURL(ctx, repo.Path())
	if err != nil {
		t.Fatalf("OriginURL: %v", err)
	}
	if want := "https://github.com/owner/origin.git"; got != want {
		t.Errorf("OriginURL = %q, want %q", got, want)
	}
	if strings.Contains(got, "file://") {
		t.Errorf("OriginURL = %q, should not apply insteadOf", got)
	}
	if _, addErr := repo.Git(repo.Path(), "remote", "set-url", "--add", "origin", "https://gitlab.com/owner/other.git"); addErr != nil {
		t.Fatalf("add second origin URL: %v", addErr)
	}
	got, err = r.OriginURL(ctx, repo.Path())
	if err != nil {
		t.Fatalf("OriginURL with two URLs: %v", err)
	}
	if want := "https://github.com/owner/origin.git"; got != want {
		t.Errorf("OriginURL with two URLs = %q, want first value %q", got, want)
	}

	subdir := filepath.Join(repo.Path(), "nested")
	repo.Edit(repo.Path(), func() {
		if mkErr := os.MkdirAll(subdir, 0o700); mkErr != nil {
			t.Fatalf("create subdir: %v", mkErr)
		}
	})
	gotSubdir, err := r.OriginURL(ctx, subdir)
	if err != nil || gotSubdir != "https://github.com/owner/origin.git" {
		t.Errorf("OriginURL(subdir) = %q, %v; want first origin URL", gotSubdir, err)
	}
}

func TestOriginURLNotRepo(t *testing.T) {
	_ = sandbox.Setup(t)
	base := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", base)
	r := New(Options{})
	ctx := context.Background()

	emptyDir := filepath.Join(base, "empty")
	if err := os.MkdirAll(emptyDir, 0o700); err != nil {
		t.Fatalf("create empty dir: %v", err)
	}
	for _, dir := range []string{filepath.Join(base, "missing"), emptyDir} {
		_, err := r.OriginURL(ctx, dir)
		var exitErr *ExitError
		if !errors.Is(err, ErrNotRepo) && !errors.As(err, &exitErr) {
			t.Errorf("OriginURL(%s) error = %v, want ErrNotRepo or *ExitError", dir, err)
		}
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.OriginURL(canceled, filepath.Join(base, "missing")); !errors.Is(err, context.Canceled) {
		t.Errorf("OriginURL(canceled, missing) error = %v, want context.Canceled", err)
	}
}

func TestOriginURLDubiousOwnership(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/dubious")
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	_, err := New(Options{}).OriginURL(context.Background(), repo.Path())
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("OriginURL error = %v, want *ExitError", err)
	}
	if !strings.Contains(exitErr.Stderr, "dubious ownership") {
		t.Errorf("OriginURL error = %q, want dubious ownership", err.Error())
	}
}

// TestOriginURLNoOrigin checks that a repository without an origin returns an
// empty string and no error.
func TestOriginURLNoOrigin(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/origin")
	dir := t.TempDir()
	if _, err := repo.Git(dir, "init", "-q"); err != nil {
		t.Fatalf("init repository: %v", err)
	}
	r := New(Options{})
	got, err := r.OriginURL(context.Background(), dir)
	if err != nil {
		t.Fatalf("OriginURL: %v", err)
	}
	if got != "" {
		t.Errorf("OriginURL = %q, want empty", got)
	}
}

// TestOriginURLCredentials checks that URLs with credentials in git errors are
// masked in the returned error.
func TestOriginURLCredentials(t *testing.T) {
	script := writeFakeGit(t, `#!/bin/sh
printf "fatal: unable to access 'https://user:secret@example.com/owner/repo.git': failed\n" >&2
exit 128
`)
	r := New(Options{Git: script})
	_, err := r.OriginURL(context.Background(), t.TempDir())
	if err == nil {
		t.Fatal("OriginURL succeeded, want error")
	}
	for _, secret := range []string{"user", "secret"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error = %q, leaks %q", err.Error(), secret)
		}
	}
	if !strings.Contains(err.Error(), "https://***:***@example.com/owner/repo.git") {
		t.Errorf("error = %q, want masked URL", err.Error())
	}
}

// TestCloneIgnoresGitDir checks that GIT_DIR in the service environment does
// not redirect Clone, OriginURL, or IsShallow to another repository.
func TestCloneIgnoresGitDir(t *testing.T) {
	env := sandbox.Setup(t)
	repoA := env.Repo("owner/a")
	repoB := env.Repo("owner/b")
	t.Setenv("GIT_DIR", filepath.Join(repoB.Path(), ".git"))

	r := New(Options{})
	ctx := context.Background()

	gotClone, err := r.Clone(ctx, repoA.Path())
	if want := testPath(t, repoA.Path()); err != nil || gotClone != want {
		t.Errorf("Clone = %q, %v; want %q", gotClone, err, want)
	}
	gotURL, err := r.OriginURL(ctx, repoA.Path())
	if err != nil || gotURL != "https://github.com/owner/a.git" {
		t.Errorf("OriginURL = %q, %v; want owner/a URL", gotURL, err)
	}
	shallow, err := r.IsShallow(ctx, repoA.Path())
	if err != nil || shallow {
		t.Errorf("IsShallow = %v, %v; want false, nil", shallow, err)
	}
}

// TestShallowClone checks that IsShallow distinguishes full and shallow clones.
func TestShallowClone(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/shallow")
	clone := repo.Path()

	repo.Commit(clone, map[string]string{"one.txt": "1\n"})
	repo.Push(clone, "main")
	repo.Commit(clone, map[string]string{"two.txt": "2\n"})
	repo.Push(clone, "main")

	parent := t.TempDir()
	shallowPath := filepath.Join(parent, "shallow")
	if _, err := repo.Git(parent, "clone", "-q", "--depth", "1", "https://github.com/owner/shallow.git", shallowPath); err != nil {
		t.Fatalf("create shallow clone: %v", err)
	}

	r := New(Options{})
	ctx := context.Background()

	full := repo.Clone("full")
	for _, dir := range []string{clone, full} {
		shallow, err := r.IsShallow(ctx, dir)
		if err != nil {
			t.Fatalf("IsShallow(%s): %v", dir, err)
		}
		if shallow {
			t.Errorf("IsShallow(%s) = true, want false", dir)
		}
	}
	shallow, err := r.IsShallow(ctx, shallowPath)
	if err != nil {
		t.Fatalf("IsShallow(shallow): %v", err)
	}
	if !shallow {
		t.Errorf("IsShallow(shallow) = false, want true")
	}
	wantShallow := testPath(t, shallowPath)
	if got, err := r.Clone(ctx, shallowPath); err != nil || got != wantShallow {
		t.Errorf("Clone(shallow) = %q, %v; want %q", got, err, wantShallow)
	}
}

func cloneLayoutGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestCloneLayoutsAcceptedByMethods checks that Clone results for a bare
// repository at proj/.git with a worktree, a submodule git directory, and a
// repository with core.worktree are accepted by every root-checked method,
// both as dir and as an alternate.
func TestCloneLayoutsAcceptedByMethods(t *testing.T) {
	_ = sandbox.Setup(t)
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	cloneLayoutGit(t, root, "init", "-q", "--bare", "-b", "main", remote)
	seed := filepath.Join(root, "seed")
	if err := os.MkdirAll(seed, 0o700); err != nil {
		t.Fatalf("create seed: %v", err)
	}
	cloneLayoutGit(t, seed, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("initial\n"), 0o600); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	cloneLayoutGit(t, seed, "add", "README.md")
	cloneLayoutGit(t, seed, "commit", "-q", "-m", "initial")
	cloneLayoutGit(t, seed, "push", "-q", remote, "main")

	bareRoot := filepath.Join(root, "bare-layout")
	proj := filepath.Join(bareRoot, "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatalf("create bare proj: %v", err)
	}
	cloneLayoutGit(t, root, "clone", "-q", "--bare", remote, filepath.Join(proj, ".git"))
	cloneLayoutGit(t, filepath.Join(proj, ".git"), "worktree", "add", "-q", filepath.Join(bareRoot, "wt"), "main")

	subParent := filepath.Join(root, "sub-layout")
	if err := os.MkdirAll(subParent, 0o700); err != nil {
		t.Fatalf("create submodule parent: %v", err)
	}
	cloneLayoutGit(t, subParent, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(subParent, "parent.txt"), []byte("parent\n"), 0o600); err != nil {
		t.Fatalf("write parent file: %v", err)
	}
	cloneLayoutGit(t, subParent, "add", "parent.txt")
	cloneLayoutGit(t, subParent, "commit", "-q", "-m", "parent")
	cloneLayoutGit(t, subParent, "-c", "protocol.file.allow=always", "submodule", "add", "-q", remote, "sub")
	sub := filepath.Join(subParent, "sub")

	coreRoot := filepath.Join(root, "core-layout")
	wt := filepath.Join(coreRoot, "proj")
	elsewhere := filepath.Join(coreRoot, "elsewhere")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatalf("create core.worktree repo: %v", err)
	}
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatalf("create core.worktree target: %v", err)
	}
	cloneLayoutGit(t, wt, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(wt, "README.md"), []byte("core\n"), 0o600); err != nil {
		t.Fatalf("write core.worktree file: %v", err)
	}
	cloneLayoutGit(t, wt, "add", "README.md")
	cloneLayoutGit(t, wt, "commit", "-q", "-m", "core")
	cloneLayoutGit(t, wt, "remote", "add", "origin", remote)
	cloneLayoutGit(t, wt, "config", "core.worktree", elsewhere)

	normal := filepath.Join(root, "normal")
	cloneLayoutGit(t, root, "clone", "-q", remote, normal)

	layouts := []struct {
		name      string
		start     string
		wantClone string
	}{
		{"bare-dotgit-worktree", proj, testPath(t, proj)},
		{"submodule", sub, testPath(t, filepath.Join(subParent, ".git", "modules", "sub"))},
		{"core-worktree", wt, testPath(t, wt)},
	}
	r := New(Options{})
	ctx := context.Background()
	for _, tc := range layouts {
		cloneDir, err := r.Clone(ctx, tc.start)
		if err != nil {
			t.Fatalf("Clone(%s): %v", tc.name, err)
		}
		if cloneDir != tc.wantClone {
			t.Fatalf("Clone(%s) = %q, want %q", tc.name, cloneDir, tc.wantClone)
		}
		head := cloneLayoutGit(t, cloneDir, "rev-parse", "HEAD")
		checks := []struct {
			name string
			run  func() error
		}{
			{"RemoteHeads", func() error { _, err := r.RemoteHeads(ctx, cloneDir); return err }},
			{"FetchTarget", func() error { return r.FetchTarget(ctx, cloneDir, "main") }},
			{"LocalHeads", func() error { _, err := r.LocalHeads(ctx, cloneDir); return err }},
			{"Worktrees", func() error { _, err := r.Worktrees(ctx, cloneDir); return err }},
			{"IsShallow", func() error { _, err := r.IsShallow(ctx, cloneDir); return err }},
			{"Exists", func() error { _, err := r.Exists(ctx, cloneDir, nil, []string{head}); return err }},
			{"RevList", func() error { _, err := r.RevList(ctx, cloneDir, nil, []string{head}, nil); return err }},
			{"IsAncestor", func() error { _, err := r.IsAncestor(ctx, cloneDir, nil, head, head); return err }},
			{"Describe", func() error { _, err := r.Describe(ctx, cloneDir, []string{head}); return err }},
		}
		for _, check := range checks {
			if err := check.run(); err != nil {
				t.Errorf("%s(%s): %v", check.name, tc.name, err)
			}
		}
		altChecks := []struct {
			name string
			run  func() error
		}{
			{"Exists(alternate)", func() error { _, err := r.Exists(ctx, normal, []string{cloneDir}, []string{head}); return err }},
			{"RevList(alternate)", func() error {
				_, err := r.RevList(ctx, normal, []string{cloneDir}, []string{head}, nil)
				return err
			}},
			{"IsAncestor(alternate)", func() error {
				_, err := r.IsAncestor(ctx, normal, []string{cloneDir}, head, head)
				return err
			}},
		}
		for _, check := range altChecks {
			if err := check.run(); err != nil {
				t.Errorf("%s(%s): %v", check.name, tc.name, err)
			}
		}
	}
}
