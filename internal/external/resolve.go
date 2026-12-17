package external

import (
	"context"
	"errors"
	"slices"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
)

// ResolveCommit resolves sha to a full commit ID and committer date, searching
// every readable clone including shallow ones before fetching the target
// branch once and searching again. It returns CommitMissing only when every
// clone was readable, the registered clone has the target branch's complete
// history and the fetch succeeded; otherwise it returns CommitUnknown,
// including when the 30-second limit expires.
func (m *module) ResolveCommit(ctx context.Context, id ProjectID, sha string) (Commit, CommitState, error) {
	if err := validateCommitID("sha", sha); err != nil {
		return Commit{}, "", err
	}
	if err := ctx.Err(); err != nil {
		return Commit{}, "", context.Cause(ctx)
	}
	limited, cancel := withLimit(ctx, m.clock, commitQueryLimit)
	defer cancel()

	set, err := m.openResolveClones(ctx, limited, id)
	if err != nil {
		if ctx.Err() != nil {
			return Commit{}, "", context.Cause(ctx)
		}
		if errors.Is(err, errResolveCloneTimeout) {
			return m.resolveUnknown(ctx, id, sha, "verify clone timed out (30 seconds)")
		}
		return Commit{}, "", err
	}

	found, ok, err := m.searchCommit(limited, set, sha)
	if err != nil {
		return m.resolveSearchFailure(ctx, limited, id, sha, err)
	}
	if ok {
		return found, CommitExists, nil
	}

	if fetchErr := m.fetchTarget(limited, id); fetchErr != nil {
		if ctx.Err() != nil {
			return Commit{}, "", context.Cause(ctx)
		}
		if resolveTimedOut(ctx, limited) {
			return m.resolveUnknown(ctx, id, sha, resolveWithUnreadable("fetching target branch timed out (30 seconds)", set))
		}
		return m.resolveUnknown(ctx, id, sha, resolveWithUnreadable("fetching target branch failed: "+fetchErr.Error(), set))
	}
	if ctx.Err() != nil {
		return Commit{}, "", context.Cause(ctx)
	}
	if resolveTimedOut(ctx, limited) {
		return m.resolveUnknown(ctx, id, sha, "fetching target branch timed out (30 seconds)")
	}

	set, err = m.openResolveClones(ctx, limited, id)
	if err != nil {
		if ctx.Err() != nil {
			return Commit{}, "", context.Cause(ctx)
		}
		if errors.Is(err, errResolveCloneTimeout) {
			return m.resolveUnknown(ctx, id, sha, "verify clone timed out (30 seconds)")
		}
		return Commit{}, "", err
	}
	found, ok, err = m.searchCommit(limited, set, sha)
	if err != nil {
		return m.resolveSearchFailure(ctx, limited, id, sha, err)
	}
	if ok {
		return found, CommitExists, nil
	}
	if set.registeredPath == "" {
		return m.resolveUnknown(ctx, id, sha, emptyRegisteredCloneDetail)
	}
	if set.registeredShallow() {
		return m.resolveUnknown(ctx, id, sha, resolveWithUnreadable("registered clone has incomplete history: "+set.registered, set))
	}
	if len(set.unreadable) > 0 {
		return m.resolveUnknown(ctx, id, sha, resolveWithUnreadable("commit is not in any readable clone", set))
	}
	return Commit{}, CommitMissing, nil
}

var errResolveCloneTimeout = errors.New("resolve commit clone check timed out")

func (m *module) openResolveClones(ctx, limited context.Context, id ProjectID) (cloneSet, error) {
	set, err := m.openClones(limited, id)
	if err == nil {
		return set, nil
	}
	if ctx.Err() != nil {
		return cloneSet{}, context.Cause(ctx)
	}
	if resolveTimedOut(ctx, limited) {
		return cloneSet{}, errResolveCloneTimeout
	}
	if _, ok := apperr.CodeOf(err); ok {
		return cloneSet{}, err
	}
	return cloneSet{}, apperr.Wrap(apperr.ExternalUnavailable, err, "reading clones failed: %v", err)
}

// searchCommit looks for sha in every readable clone's object store. Shallow
// clones are included because only commit existence is asked here.
func (m *module) searchCommit(ctx context.Context, set cloneSet, sha string) (Commit, bool, error) {
	clones := resolveClonePaths(set)
	if len(clones) == 0 {
		return Commit{}, false, nil
	}
	resolved, found, err := m.git.ResolveCommit(ctx, clones[0], clones[1:], sha)
	if err != nil {
		return Commit{}, false, err
	}
	if !found {
		return Commit{}, false, nil
	}
	return Commit{SHA: resolved.Commit, At: resolved.At}, true, nil
}

func resolveClonePaths(set cloneSet) []string {
	paths := make([]string, 0, 1+len(set.complete)+len(set.shallow))
	seen := make(map[string]struct{}, 1+len(set.complete)+len(set.shallow))
	add := func(path string) {
		if path == "" {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	registeredShallow := set.registered != "" && slices.Contains(set.shallow, set.registered)
	if set.registered != "" && !registeredShallow {
		add(set.registered)
	}
	for _, path := range set.complete {
		add(path)
	}
	if set.registered != "" {
		add(set.registered)
	}
	for _, path := range set.shallow {
		add(path)
	}
	return paths
}

func (m *module) resolveSearchFailure(parent, limited context.Context, id ProjectID, sha string, err error) (Commit, CommitState, error) {
	if parent.Err() != nil {
		return Commit{}, "", context.Cause(parent)
	}
	if resolveTimedOut(parent, limited) {
		return m.resolveUnknown(parent, id, sha, "commit lookup timed out (30 seconds)")
	}
	return m.resolveUnknown(parent, id, sha, "commit lookup failed: "+err.Error())
}

func resolveTimedOut(parent, limited context.Context) bool {
	return parent.Err() == nil && limited.Err() != nil &&
		errors.Is(context.Cause(limited), context.DeadlineExceeded)
}

func resolveWithUnreadable(reason string, set cloneSet) string {
	if len(set.unreadable) == 0 {
		return reason
	}
	return reason + "; unreadable clones: " + set.unreadableDetails()
}

func (m *module) resolveUnknown(ctx context.Context, id ProjectID, sha, reason string) (Commit, CommitState, error) {
	log.FromContext(ctx).Info("resolve commit unknown",
		"project_id", int64(id),
		"sha", sha,
		"reason", reason,
	)
	return Commit{SHA: sha}, CommitUnknown, nil
}
