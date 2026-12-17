package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Worktree describes one worktree reported by git.
type Worktree struct {
	// Path is the worktree path reported by git.
	Path string
	// Branch is the checked-out branch without refs/heads/, or the branch
	// being rebased when git reports the worktree as detached. It is empty when
	// detached, bare, or its HEAD points outside refs/heads/.
	Branch string
	// Commit is the full hash at HEAD; it is empty for a bare repository or a
	// branch without commits.
	Commit string
	// Main is true for the main worktree, which git lists first.
	Main bool
	// Missing is true when Path does not exist or is not a directory.
	Missing bool
}

type parsedWorktree struct {
	Worktree
	detached bool
}

// LocalHeads lists the local branches of the repository at dir, sorted by
// name. dir must be the root of a repository or worktree.
func (r *Runner) LocalHeads(ctx context.Context, dir string) ([]Ref, error) {
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, call{
		dir:  dir,
		args: []string{"for-each-ref", "--format=%(refname)%00%(objectname)", "refs/heads"},
	})
	if err != nil {
		return nil, err
	}
	var refs []Ref
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		refname, commit, ok := strings.Cut(line, "\x00")
		if !ok {
			return nil, fmt.Errorf("cannot parse branch returned by git: %q", line)
		}
		name, ok := strings.CutPrefix(refname, "refs/heads/")
		if !ok {
			return nil, fmt.Errorf("cannot parse branch returned by git: %q", refname)
		}
		refs = append(refs, Ref{Name: name, Commit: commit})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	return refs, nil
}

// Worktrees lists every worktree git reports for dir, including the main
// worktree and worktrees whose directory no longer exists. dir must be the
// root of a repository or worktree.
func (r *Runner) Worktrees(ctx context.Context, dir string) ([]Worktree, error) {
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, call{dir: dir, args: []string{"worktree", "list", "--porcelain", "-z"}})
	if err != nil {
		return nil, err
	}
	parsed, err := parseWorktrees(out)
	if err != nil {
		return nil, err
	}
	wts := make([]Worktree, 0, len(parsed))
	for i, entry := range parsed {
		wt := entry.Worktree
		wt.Main = i == 0
		missing, err := worktreeMissing(ctx, wt.Path)
		if err != nil {
			return nil, err
		}
		wt.Missing = missing
		if entry.detached {
			branch, ok, err := rebaseBranch(ctx, wt.Path)
			if err != nil {
				return nil, err
			}
			if ok {
				wt.Branch = branch
			}
		}
		wts = append(wts, wt)
	}
	return wts, nil
}

func parseWorktrees(out []byte) ([]parsedWorktree, error) {
	var wts []parsedWorktree
	var current parsedWorktree
	started := false
	flush := func() {
		if started {
			wts = append(wts, current)
			current = parsedWorktree{}
			started = false
		}
	}
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			flush()
			continue
		}
		token := string(raw)
		if path, ok := strings.CutPrefix(token, "worktree "); ok {
			flush()
			current.Path = path
			started = true
			continue
		}
		if !started {
			return nil, fmt.Errorf("cannot parse worktree list returned by git: %q", token)
		}
		switch {
		case strings.HasPrefix(token, "HEAD "):
			sha := strings.TrimPrefix(token, "HEAD ")
			if strings.Trim(sha, "0") != "" {
				current.Commit = sha
			}
		case strings.HasPrefix(token, "branch "):
			refname := strings.TrimPrefix(token, "branch ")
			if name, ok := strings.CutPrefix(refname, "refs/heads/"); ok {
				current.Branch = name
			} else {
				current.Branch = ""
			}
		case token == "detached":
			current.Branch = ""
			current.detached = true
		}
	}
	flush()
	return wts, nil
}

func worktreeMissing(ctx context.Context, path string) (bool, error) {
	if err := checkContext(ctx); err != nil {
		return false, err
	}
	info, err := os.Stat(path)
	if err == nil {
		return !info.IsDir(), nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return true, nil
	}
	return false, fmt.Errorf("cannot inspect worktree directory %s: %w", path, err)
}

func rebaseBranch(ctx context.Context, path string) (string, bool, error) {
	if err := checkContext(ctx); err != nil {
		return "", false, err
	}
	gitDir, err := worktreeGitDir(ctx, path)
	if err != nil {
		return "", false, err
	}
	if gitDir == "" {
		return "", false, nil
	}
	for _, dir := range []string{"rebase-merge", "rebase-apply"} {
		if err := checkContext(ctx); err != nil {
			return "", false, err
		}
		data, err := os.ReadFile(filepath.Join(gitDir, dir, "head-name")) //nolint:gosec // Reads git rebase state for a worktree reported by git.
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return "", false, fmt.Errorf("cannot read rebase state: %w", err)
		}
		branch, ok := branchFromHeadName(data)
		return branch, ok, nil
	}
	return "", false, nil
}

func worktreeGitDir(ctx context.Context, path string) (string, error) {
	if err := checkContext(ctx); err != nil {
		return "", err
	}
	dotgit := filepath.Join(path, ".git")
	info, err := os.Stat(dotgit)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return "", nil
		}
		return "", fmt.Errorf("cannot inspect %s: %w", dotgit, err)
	}
	if info.IsDir() {
		return dotgit, nil
	}
	data, err := os.ReadFile(dotgit) //nolint:gosec // Reads the .git file of a worktree reported by git.
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return "", nil
		}
		return "", fmt.Errorf("cannot read %s: %w", dotgit, err)
	}
	line := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	target, ok := strings.CutPrefix(line, "gitdir: ")
	if !ok || target == "" {
		return "", nil
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(path, target)
	}
	return filepath.Clean(target), nil
}

func branchFromHeadName(data []byte) (string, bool) {
	name := strings.TrimRight(string(data), "\r\n")
	if name == "detached HEAD" {
		return "", true
	}
	if branch, ok := strings.CutPrefix(name, "refs/heads/"); ok {
		return branch, true
	}
	return "", false
}
