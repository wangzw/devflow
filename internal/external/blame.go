package external

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
)

const blameLimit = 30 * time.Second

// Blame returns the commits that wrote the lines of commit's parent that commit
// changed or deleted, summed per writer commit and ordered by line count
// descending, then commit ID ascending. A root commit returns an empty list.
// A merge commit returns invalid-argument with detail "merge commit"; a commit
// missing from every readable clone while the registered clone has complete
// history returns invalid-argument with detail "commit no longer exists";
// malformed commit IDs return invalid-argument. Shallow or unreadable clones,
// a commit only in a shallow clone and git failures return external-unavailable.
// When the 30-second limit expires the error wraps ErrBlameTimeout, keeps code
// external-unavailable and has detail "timed out (30 seconds)". Caller
// cancellation returns context.Cause(ctx) unchanged.
func (m *module) Blame(ctx context.Context, id ProjectID, commit string) ([]Blamed, error) {
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	limited, cancel := withLimit(ctx, m.clock, blameLimit)
	defer cancel()

	set, err := m.openClones(limited, id)
	if err != nil {
		return nil, blameError(ctx, limited, err, "read project and clones")
	}
	if err = validateCommitID("commit", commit); err != nil {
		return nil, err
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
