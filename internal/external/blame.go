package external

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external/git"
)

const blameLimit = 30 * time.Second

// Blame returns the commits that wrote the parent lines commit changed or
// deleted, summed per writer and ordered by line count descending, then commit
// ID ascending; a root commit returns an empty list. Definite rejections return
// invalid-argument, and a shallow registered clone, a commit only in a shallow
// clone, unreadable clones or git failures return external-unavailable. Timeouts
// wrap ErrBlameTimeout, caller cancellation returns context.Cause(ctx) unchanged
// and an unregistered project returns unknown-project.
func (m *module) Blame(ctx context.Context, id ProjectID, commit string) ([]Blamed, error) {
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	limited, cancel := withLimit(ctx, m.clock, blameLimit)
	defer cancel()

	if err := dbtx.Read(limited, m.db, func(tx *gorm.DB) error {
		_, readErr := m.Get(tx, id)
		return readErr
	}); err != nil {
		return nil, blameError(ctx, limited, err, "read project")
	}
	if err := validateCommitID("commit", commit); err != nil {
		return nil, err
	}
	set, err := m.openClones(limited, id)
	if err != nil {
		return nil, blameError(ctx, limited, err, "read clones")
	}
	if err = requireRegisteredClone(set); err != nil {
		return nil, err
	}
	if len(set.unreadable) > 0 {
		return nil, apperr.New(apperr.ExternalUnavailable, "cannot open clone: %s", set.unreadableDetails())
	}

	blamed, err := m.git.Blame(limited, set.registered, set.complete, commit)
	if err != nil {
		return nil, m.blameGitError(ctx, limited, set, commit, err)
	}
	result := make([]Blamed, len(blamed))
	for i, item := range blamed {
		result[i] = Blamed{Commit: strings.ToLower(item.Commit), Lines: item.Lines}
	}
	return result, nil
}

func (m *module) blameGitError(parent, limited context.Context, set cloneSet, commit string, err error) error {
	if parent.Err() != nil {
		return context.Cause(parent)
	}
	if limitTimedOut(parent, limited) {
		return blameTimeoutError()
	}
	switch {
	case errors.Is(err, git.ErrMergeCommit):
		return apperr.New(apperr.InvalidArgument, "merge commit")
	case errors.Is(err, git.ErrAmbiguousCommit):
		return apperr.New(apperr.InvalidArgument, "ambiguous commit id")
	case errors.Is(err, git.ErrMissing):
		return m.blameMissingCommit(parent, limited, set, commit)
	default:
		return blameError(parent, limited, err, "blame commit "+commit)
	}
}

func (m *module) blameMissingCommit(parent, limited context.Context, set cloneSet, commit string) error {
	holders := make([]string, 0)
	for _, path := range set.shallow {
		found, err := m.git.Exists(limited, path, nil, []string{commit})
		if err != nil {
			return blameError(parent, limited, err, "look up commit in shallow clone "+path)
		}
		if found[commit] != "" {
			holders = append(holders, path)
		}
	}
	if len(holders) > 0 {
		return apperr.New(apperr.ExternalUnavailable, "commit %s is only in shallow clone %s, which has incomplete history", commit, strings.Join(holders, ", "))
	}
	return apperr.New(apperr.InvalidArgument, "commit no longer exists")
}

func blameError(parent, limited context.Context, err error, action string) error {
	if err == nil {
		return nil
	}
	if parent.Err() != nil {
		return context.Cause(parent)
	}
	if limitTimedOut(parent, limited) {
		return blameTimeoutError()
	}
	if _, ok := apperr.CodeOf(err); ok {
		return err
	}
	return apperr.Wrap(apperr.ExternalUnavailable, err, "%s failed: %v", action, err)
}

func blameTimeoutError() error {
	return apperr.Wrap(apperr.ExternalUnavailable, ErrBlameTimeout, "timed out (%s)", limitText(blameLimit))
}
