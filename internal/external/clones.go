package external

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
)

const cloneReadLimit = 30 * time.Second

func emptyRegisteredCloneError() error {
	return apperr.New(apperr.Internal, "the registered clone already belongs to another project; register it again with a new path")
}

func (m *module) registerClonePart() {
	m.register(part{
		source: SourceClone,
		name:   "clone",
		read:   m.readClonePart,
	})
}

func (m *module) readClonePart(ctx context.Context, in roundInput) (apply, error) {
	if in.Clone == "" {
		return nil, readFailed("local branches and worktrees", emptyRegisteredCloneError())
	}

	var heads []seenHead
	var worktrees []Worktree
	var missingSession []string
	var failures cloneFailures
	for _, row := range in.Clones {
		gone, checkout, err := cloneDirectoryGone(row.Path)
		if err != nil {
			failures = append(failures, fmt.Errorf("cannot inspect clone %s: %w", row.Path, err))
			continue
		}
		if gone {
			if row.ByUser {
				if checkout != "" {
					failures = append(failures, fmt.Errorf("clone %s checkout directory %s no longer exists", row.Path, checkout))
				} else {
					failures = append(failures, fmt.Errorf("clone %s directory does not exist", row.Path))
				}
			} else {
				if checkout != "" {
					log.FromContext(ctx).Info("drop session clone with missing checkout",
						"path", row.Path,
						"checkout", checkout,
					)
				}
				missingSession = append(missingSession, row.Path)
			}
			continue
		}
		cloneHeads, cloneWorktrees, err := m.readClone(ctx, row.Path)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		heads = append(heads, cloneHeads...)
		worktrees = append(worktrees, cloneWorktrees...)
	}
	if len(failures) > 0 {
		return nil, readFailed("local branches and worktrees", failures)
	}

	return func(w *snapshotWriter) error {
		stillMissing := make([]string, 0, len(missingSession))
		for _, path := range missingSession {
			gone, _, err := cloneDirectoryGone(path)
			if err != nil {
				return fmt.Errorf("cannot inspect clone %s: %w", path, err)
			}
			if gone {
				stillMissing = append(stillMissing, path)
			}
		}
		if err := w.DeleteClones(stillMissing); err != nil {
			return err
		}
		oldBranches, err := w.Branches()
		if err != nil {
			return err
		}
		oldWorktrees, err := w.Worktrees()
		if err != nil {
			return err
		}
		now := m.clock.Now().UTC()
		mergedBranches := mergeBranches(oldBranches, func(clone string) bool { return clone != "" }, heads, now)
		mergedWorktrees := mergeWorktrees(oldWorktrees, worktrees, now)
		if err := w.PutBranches(mergedBranches); err != nil {
			return err
		}
		return w.PutWorktrees(mergedWorktrees)
	}, nil
}

func (m *module) readClone(ctx context.Context, path string) ([]seenHead, []Worktree, error) {
	limited, cancel := withLimit(ctx, m.clock, cloneReadLimit)
	defer cancel()

	refs, err := m.git.LocalHeads(limited, path)
	if err != nil {
		if limitTimedOut(ctx, limited) {
			return nil, nil, fmt.Errorf("reading clone %s timed out (%s)", path, limitText(cloneReadLimit))
		}
		return nil, nil, fmt.Errorf("reading clone %s failed: %w", path, err)
	}
	rawWorktrees, err := m.git.Worktrees(limited, path)
	if err != nil {
		if limitTimedOut(ctx, limited) {
			return nil, nil, fmt.Errorf("reading clone %s timed out (%s)", path, limitText(cloneReadLimit))
		}
		return nil, nil, fmt.Errorf("reading clone %s worktrees failed: %w", path, err)
	}

	heads := make([]seenHead, 0, len(refs))
	for _, ref := range refs {
		heads = append(heads, seenHead{Branch: ref.Name, Clone: path, Commit: ref.Commit})
	}
	worktrees := make([]Worktree, 0, len(rawWorktrees))
	for _, wt := range rawWorktrees {
		if wt.Main || wt.Missing {
			continue
		}
		worktrees = append(worktrees, Worktree{
			Path:   wt.Path,
			Clone:  path,
			Branch: wt.Branch,
			Commit: wt.Commit,
		})
	}
	return heads, worktrees, nil
}

func cloneDirectoryGone(path string) (bool, string, error) {
	missing, err := clonePathMissing(path)
	if err != nil || missing {
		return missing, "", err
	}
	checkoutMissing, checkout, err := cloneCheckoutMissing(path)
	if err != nil {
		return false, "", err
	}
	if checkoutMissing {
		return true, checkout, nil
	}
	return false, "", nil
}

func cloneCheckoutMissing(path string) (bool, string, error) {
	data, err := os.ReadFile(filepath.Join(path, "config")) //nolint:gosec // Reads the git config of a clone path recorded in the database.
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return false, "", nil
		}
		return false, "", err
	}
	worktree, ok := configCoreWorktree(data)
	if !ok {
		return false, "", nil
	}
	checkout := worktree
	if !filepath.IsAbs(checkout) {
		checkout = filepath.Join(path, checkout)
	}
	checkout = filepath.Clean(checkout)
	missing, err := clonePathMissing(checkout)
	if err != nil {
		return false, "", err
	}
	return missing, checkout, nil
}

func configCoreWorktree(data []byte) (string, bool) {
	section := ""
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if end := strings.IndexByte(line, ']'); end > 0 {
				section = strings.ToLower(strings.TrimSpace(line[1:end]))
			}
			continue
		}
		if section != "core" {
			continue
		}
		key, value, hasValue := strings.Cut(line, "=")
		if strings.ToLower(strings.TrimSpace(key)) != "worktree" || !hasValue {
			continue
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, `"`) {
			if unquoted, err := strconv.Unquote(value); err == nil {
				value = unquoted
			}
		}
		if value != "" {
			return value, true
		}
	}
	return "", false
}

func clonePathMissing(path string) (bool, error) {
	info, err := os.Stat(path) //nolint:gosec // Checks clone, worktree and core.worktree paths reported by git or the database.
	if err == nil {
		return !info.IsDir(), nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return true, nil
	}
	return false, err
}

type cloneFailures []error

func (e cloneFailures) Error() string {
	parts := make([]string, len(e))
	for i, err := range e {
		parts[i] = err.Error()
	}
	return strings.Join(parts, "; ")
}

func (e cloneFailures) Unwrap() []error {
	return e
}
