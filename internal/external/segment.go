package external

import (
	"context"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

// ValidateSegmentLinear reports whether base..head is a linear history in the
// project's registered clone. Missing commits are fetched safely under a
// per-project lock before the history is checked. It returns invalid-argument
// for a malformed base or head, unknown-project when id does not exist, and
// external-unavailable when the registered clone is missing, unreadable or
// shallow, the commits remain missing after fetching, or git fails. Caller
// cancellation returns context.Cause(ctx) unchanged.
func (m *module) ValidateSegmentLinear(ctx context.Context, id ProjectID, base, head string) (LinearState, error) {
	if err := ctx.Err(); err != nil {
		return "", context.Cause(ctx)
	}
	if err := validateSegmentCommitIDs(base, head); err != nil {
		return "", err
	}
	clone, err := m.segmentClone(ctx, id)
	if err != nil {
		return "", err
	}
	baseExists, err := m.segmentCommitExists(ctx, clone, base)
	if err != nil {
		return "", err
	}
	headExists, err := m.segmentCommitExists(ctx, clone, head)
	if err != nil {
		return "", err
	}
	if !baseExists || !headExists {
		lock := m.segmentFetchLock(id)
		select {
		case lock <- struct{}{}:
			defer func() { <-lock }()
		case <-ctx.Done():
			return "", context.Cause(ctx)
		}

		baseExists, err = m.segmentCommitExists(ctx, clone, base)
		if err != nil {
			return "", err
		}
		headExists, err = m.segmentCommitExists(ctx, clone, head)
		if err != nil {
			return "", err
		}
		if !baseExists || !headExists {
			if err = ctx.Err(); err != nil {
				return "", context.Cause(ctx)
			}
			if err = m.git.FetchCommits(ctx, clone, base, head); err != nil {
				return "", segmentGitError(ctx, err, "fetch segment commits")
			}
			baseExists, err = m.segmentCommitExists(ctx, clone, base)
			if err != nil {
				return "", err
			}
			headExists, err = m.segmentCommitExists(ctx, clone, head)
			if err != nil {
				return "", err
			}
			if !baseExists {
				return "", segmentMissingCommit("base", base, clone)
			}
			if !headExists {
				return "", segmentMissingCommit("head", head, clone)
			}
		}
	}

	ancestor, err := m.git.IsAncestor(ctx, clone, nil, base, head)
	if err != nil {
		return "", segmentGitError(ctx, err, "check whether base is an ancestor of head")
	}
	if !ancestor {
		return LinearNotDescendant, nil
	}
	merges, err := m.git.MergeCommits(ctx, clone, base, head)
	if err != nil {
		return "", segmentGitError(ctx, err, "check segment merge commits")
	}
	if len(merges) > 0 {
		return LinearMergeCommit, nil
	}
	return LinearOK, nil
}

// SegmentDiffFiles returns the changed file paths between base and head in the
// project's registered clone without fetching. The result is a non-nil slice.
// It returns invalid-argument for a malformed base or head, unknown-project
// when id does not exist, and external-unavailable for a missing, unreadable
// or shallow clone, missing commits, or git failures. Caller cancellation
// returns context.Cause(ctx) unchanged.
func (m *module) SegmentDiffFiles(ctx context.Context, id ProjectID, base, head string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	if err := validateSegmentCommitIDs(base, head); err != nil {
		return nil, err
	}
	clone, err := m.segmentClone(ctx, id)
	if err != nil {
		return nil, err
	}
	files, err := m.git.DiffNames(ctx, clone, base, head)
	if err != nil {
		return nil, segmentGitError(ctx, err, "read segment diff")
	}
	if files == nil {
		files = []string{}
	}
	return files, nil
}

// LocalCommitRelation reports where head sits relative to base using only
// commits already present in the project's registered clone, without fetching.
// It returns invalid-argument for a malformed base or head, unknown-project
// when id does not exist, and external-unavailable for a missing, unreadable
// or shallow clone, missing commits, or git failures. Caller cancellation
// returns context.Cause(ctx) unchanged.
func (m *module) LocalCommitRelation(ctx context.Context, id ProjectID, base, head string) (CommitRelation, error) {
	if err := ctx.Err(); err != nil {
		return "", context.Cause(ctx)
	}
	if err := validateSegmentCommitIDs(base, head); err != nil {
		return "", err
	}
	clone, err := m.segmentClone(ctx, id)
	if err != nil {
		return "", err
	}
	baseExists, err := m.segmentCommitExists(ctx, clone, base)
	if err != nil {
		return "", err
	}
	if !baseExists {
		return "", segmentMissingCommit("base", base, clone)
	}
	headExists, err := m.segmentCommitExists(ctx, clone, head)
	if err != nil {
		return "", err
	}
	if !headExists {
		return "", segmentMissingCommit("head", head, clone)
	}
	if base == head {
		return CommitIdentical, nil
	}
	ahead, err := m.git.IsAncestor(ctx, clone, nil, base, head)
	if err != nil {
		return "", segmentGitError(ctx, err, "check whether head contains base")
	}
	if ahead {
		return CommitAhead, nil
	}
	behind, err := m.git.IsAncestor(ctx, clone, nil, head, base)
	if err != nil {
		return "", segmentGitError(ctx, err, "check whether base contains head")
	}
	if behind {
		return CommitBehind, nil
	}
	return CommitDiverged, nil
}

// segmentClone reads the project's registered clone in a read-only
// transaction and requires it to be openable and not shallow.
func (m *module) segmentClone(ctx context.Context, id ProjectID) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", context.Cause(ctx)
	}
	var registered string
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		var readErr error
		registered, _, readErr = m.clonesOf(tx, id)
		return readErr
	})
	if err != nil {
		return "", segmentBaseError(ctx, err, "read project")
	}
	set, err := m.registeredCloneSet(ctx, registered)
	if err != nil {
		return "", segmentBaseError(ctx, err, "verify registered clone")
	}
	if err := requireRegisteredClone(set); err != nil {
		return "", err
	}
	return set.registered, nil
}

func (m *module) segmentCommitExists(ctx context.Context, clone, sha string) (bool, error) {
	exists, err := m.git.CommitExists(ctx, clone, sha)
	if err != nil {
		return false, segmentGitError(ctx, err, "check commit "+sha)
	}
	return exists, nil
}

func (m *module) segmentFetchLock(id ProjectID) chan struct{} {
	value, _ := m.segmentFetches.LoadOrStore(id, make(chan struct{}, 1))
	lock, ok := value.(chan struct{})
	if !ok {
		panic("external: invalid segment fetch lock type")
	}
	return lock
}

func validateSegmentCommitIDs(base, head string) error {
	if err := validateCommitID("base", base); err != nil {
		return err
	}
	return validateCommitID("head", head)
}

func segmentBaseError(ctx context.Context, err error, action string) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if _, ok := apperr.CodeOf(err); ok {
		return err
	}
	return apperr.Wrap(apperr.ExternalUnavailable, err, "%s failed: %v", action, err)
}

func segmentGitError(ctx context.Context, err error, action string) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if _, ok := apperr.CodeOf(err); ok {
		return err
	}
	return apperr.Wrap(apperr.ExternalUnavailable, err, "%s failed: %v", action, err)
}

func segmentMissingCommit(param, value, clone string) error {
	return apperr.New(apperr.ExternalUnavailable, "cannot find %s commit %s in registered clone %s", param, value, clone)
}
