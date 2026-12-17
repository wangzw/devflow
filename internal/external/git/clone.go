package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Clone returns the main worktree path of the clone containing dir, or the
// bare repository path itself. dir may be a subdirectory, a linked worktree,
// or a symlink to any of them. It returns ErrNotRepo when dir does not exist,
// is not a directory, or is not inside a git repository. A clone whose .git
// cannot be read may be reported as ErrNotRepo or as an enclosing repository.
func (r *Runner) Clone(ctx context.Context, dir string) (string, error) {
	if err := checkContext(ctx); err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return "", fmt.Errorf("%w: %s", ErrNotRepo, dir)
		}
		return "", fmt.Errorf("cannot inspect directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %s is not a directory", ErrNotRepo, dir)
	}

	out, err := r.run(ctx, call{dir: dir, args: []string{"worktree", "list", "--porcelain", "-z"}})
	if err != nil {
		if exitErr, ok := notRepoExit(err); ok {
			detail := strings.TrimSpace(exitErr.Stderr)
			if detail == "" {
				return "", fmt.Errorf("%w: %s", ErrNotRepo, dir)
			}
			return "", fmt.Errorf("%w: %s: %s", ErrNotRepo, dir, detail)
		}
		return "", err
	}
	path, ok := firstWorktreePath(out)
	if !ok || path == "" {
		return "", fmt.Errorf("cannot parse clone path returned by git: %q", string(out))
	}
	return path, nil
}

func notRepoExit(err error) (*ExitError, bool) {
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		return nil, false
	}
	if exitErr.Code == 128 && strings.Contains(exitErr.Stderr, "not a git repository") {
		return exitErr, true
	}
	return nil, false
}

func firstWorktreePath(out []byte) (string, bool) {
	token, _, _ := bytes.Cut(out, []byte{0})
	path, ok := bytes.CutPrefix(token, []byte("worktree "))
	if !ok {
		return "", false
	}
	return string(path), true
}

// OriginURL returns the first raw remote.origin.url configured in dir, without
// applying insteadOf. dir may be a subdirectory of a repository or worktree. It
// returns ErrNotRepo when dir is not inside a repository, an error containing
// git's reason when the repository cannot be read, and an empty string with no
// error when no origin is configured.
func (r *Runner) OriginURL(ctx context.Context, dir string) (string, error) {
	if err := r.requireRepo(ctx, dir); err != nil {
		return "", err
	}
	return r.rawOriginURL(ctx, dir)
}

func (r *Runner) rawOriginURL(ctx context.Context, dir string) (string, error) {
	out, err := r.run(ctx, call{dir: dir, args: []string{"config", "--get-all", "-z", "remote.origin.url"}})
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) && exitErr.Code == 1 && strings.TrimSpace(exitErr.Stderr) == "" {
			return "", nil
		}
		return "", err
	}
	if len(out) == 0 {
		return "", nil
	}
	first, _, _ := bytes.Cut(out, []byte{0})
	return string(first), nil
}

// IsShallow reports whether the repository at dir is a shallow clone. dir must
// be the root of a repository or worktree.
func (r *Runner) IsShallow(ctx context.Context, dir string) (bool, error) {
	if err := r.requireRoot(ctx, dir); err != nil {
		return false, err
	}
	out, err := r.run(ctx, call{dir: dir, args: []string{"rev-parse", "--is-shallow-repository"}})
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(out)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("cannot parse shallow clone state from git: %q", strings.TrimSpace(string(out)))
	}
}

func (r *Runner) requireDir(ctx context.Context, dir string) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return fmt.Errorf("%w: %s", ErrNotRepo, dir)
		}
		return fmt.Errorf("cannot inspect directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrNotRepo, dir)
	}
	return nil
}

func (r *Runner) requireRepo(ctx context.Context, dir string) error {
	if err := r.requireDir(ctx, dir); err != nil {
		return err
	}
	_, err := r.run(ctx, call{dir: dir, args: []string{"rev-parse", "--git-dir"}})
	if err != nil {
		if exitErr, ok := notRepoExit(err); ok {
			return notRepoDetail(dir, exitErr)
		}
		return err
	}
	return nil
}

func (r *Runner) requireRoot(ctx context.Context, dir string) error {
	if err := r.requireDir(ctx, dir); err != nil {
		return err
	}
	dirCanon := canonicalPath(dir)
	gitDirOut, err := r.run(ctx, call{dir: dir, args: []string{"rev-parse", "--path-format=absolute", "--git-dir"}})
	if err != nil {
		if exitErr, ok := notRepoExit(err); ok {
			return notRepoDetail(dir, exitErr)
		}
		return err
	}
	gitDirCanon := canonicalPath(trimTrailingNewline(string(gitDirOut)))
	if gitDirCanon == dirCanon || gitDirCanon == canonicalPath(filepath.Join(dir, ".git")) {
		return nil
	}
	topOut, err := r.run(ctx, call{dir: dir, args: []string{"rev-parse", "--path-format=absolute", "--show-toplevel"}})
	if err == nil {
		if canonicalPath(trimTrailingNewline(string(topOut))) == dirCanon {
			return nil
		}
		return fmt.Errorf("%w: %s is not the root of a repository or worktree", ErrNotRepo, dir)
	}
	if exitErr, ok := notRepoExit(err); ok {
		return notRepoDetail(dir, exitErr)
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) && exitErr.Code == 128 && strings.Contains(exitErr.Stderr, "must be run in a work tree") {
		return fmt.Errorf("%w: %s is not the root of a repository or worktree", ErrNotRepo, dir)
	}
	return err
}

func notRepoDetail(dir string, exitErr *ExitError) error {
	detail := strings.TrimSpace(exitErr.Stderr)
	if detail == "" {
		return fmt.Errorf("%w: %s", ErrNotRepo, dir)
	}
	return fmt.Errorf("%w: %s: %s", ErrNotRepo, dir, detail)
}

func canonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

func trimTrailingNewline(s string) string {
	return strings.TrimSuffix(s, "\n")
}
