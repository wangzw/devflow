package external

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

const remoteLimit = 30 * time.Second

func (m *module) registerRemotePart() {
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read:   m.readRemote,
	})
}

func (m *module) readRemote(ctx context.Context, in roundInput) (apply, error) {
	if in.Clone == "" {
		return nil, readFailed("remote", emptyRegisteredCloneError())
	}

	limited, cancel := withLimit(ctx, m.clock, remoteLimit)
	refs, err := m.git.RemoteHeads(limited, in.Clone)
	if err != nil {
		var failure error
		if limitTimedOut(ctx, limited) {
			failure = apperr.Wrap(apperr.ExternalUnavailable, err, "git ls-remote in clone %s timed out (%s)", in.Clone, limitText(remoteLimit))
		} else {
			failure = apperr.Wrap(apperr.ExternalUnavailable, err, "git ls-remote in clone %s failed: %v", in.Clone, err)
		}
		cancel()
		return nil, readFailed("remote", failure)
	}
	cancel()
	now := m.clock.Now().UTC()

	remoteHead := ""
	for _, ref := range refs {
		if ref.Name == in.Project.Target {
			remoteHead = ref.Commit
			break
		}
	}
	if remoteHead == "" {
		return nil, readFailed("remote", apperr.New(apperr.ExternalUnavailable, "remote has no target branch %q", in.Project.Target))
	}

	budget := remoteLimit
	var present bool
	timedOut, err := m.runRemoteGit(ctx, &budget, func(c context.Context) error {
		var checkErr error
		present, checkErr = m.remoteCommitExists(c, in.Clone, remoteHead)
		return checkErr
	})
	if timedOut {
		return nil, readFailed("remote", apperr.New(apperr.ExternalUnavailable,
			"in clone %s, checking whether target branch tip %s is in the clone timed out (%s)", in.Clone, remoteHead, limitText(remoteLimit)))
	}
	if err != nil {
		return nil, readFailed("remote", err)
	}

	var change targetChange
	if in.Snapshot.TargetHead != remoteHead || !present {
		if err = m.fetchTarget(ctx, in.Project.ID); err != nil {
			return nil, readFailed("remote", remoteFetchFailure(in.Project.Target, err))
		}
		timedOut, err = m.runRemoteGit(ctx, &budget, func(c context.Context) error {
			var checkErr error
			present, checkErr = m.remoteCommitExists(c, in.Clone, remoteHead)
			return checkErr
		})
		if timedOut {
			return nil, readFailed("remote", apperr.New(apperr.ExternalUnavailable,
				"in clone %s, checking whether target branch tip %s is in the clone timed out (%s)", in.Clone, remoteHead, limitText(remoteLimit)))
		}
		if err != nil {
			return nil, readFailed("remote", err)
		}
		if !present {
			return nil, readFailed("remote", apperr.New(apperr.ExternalUnavailable,
				"after fetching, clone %s still has no target branch %s tip %s", in.Clone, in.Project.Target, remoteHead))
		}

		var known []TargetCommit
		if err = dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
			var readErr error
			known, readErr = m.TargetCommits(tx, in.Project.ID)
			return readErr
		}); err != nil {
			return nil, readFailed("remote", err)
		}
		knownIDs := make([]string, len(known))
		for i, commit := range known {
			knownIDs[i] = commit.Commit
		}

		timedOut, err = m.runRemoteGit(ctx, &budget, func(c context.Context) error {
			var computeErr error
			change, computeErr = m.computeTarget(c, targetInput{
				Clone:        in.Clone,
				From:         in.Snapshot.TargetHead,
				Baseline:     in.Project.Baseline,
				Known:        knownIDs,
				To:           remoteHead,
				RewriteLimit: rewriteLimit,
			})
			return computeErr
		})
		if timedOut {
			return nil, readFailed("remote", apperr.Wrap(apperr.ExternalUnavailable, err,
				"timed out computing target branch movement in clone %s (%s)", in.Clone, limitText(remoteLimit)))
		}
		if err != nil {
			return nil, readFailed("remote", err)
		}
	}

	heads := make([]seenHead, len(refs))
	for i, ref := range refs {
		heads[i] = seenHead{Branch: ref.Name, Clone: "", Commit: ref.Commit}
	}

	return func(w *snapshotWriter) error {
		currentTarget, currentHead, currentBaseline, err := w.Target()
		if err != nil {
			return err
		}
		if currentTarget != in.Project.Target || currentHead != in.Snapshot.TargetHead || currentBaseline != in.Project.Baseline {
			return errors.New("target branch, target branch tip or baseline changed during read; aborting this write")
		}

		oldBranches, err := w.Branches()
		if err != nil {
			return err
		}
		merged := mergeBranches(oldBranches, func(clone string) bool { return clone == "" }, heads, now)
		if err := w.PutBranches(merged); err != nil {
			return err
		}

		if change.Moved || in.Snapshot.TargetHead != remoteHead {
			existing, err := w.TargetCommits()
			if err != nil {
				return err
			}
			if err := w.PutTarget(remoteHead, change.Baseline, remoteTargetCommits(existing, change, now)); err != nil {
				return err
			}
		}
		if change.Moved {
			return w.Emit(ChangeTargetMoved, now, TargetMovedData{
				From:   change.From,
				To:     remoteHead,
				Forced: change.Forced,
			})
		}
		return nil
	}, nil
}

func (m *module) runRemoteGit(ctx context.Context, budget *time.Duration, fn func(context.Context) error) (bool, error) {
	start := m.clock.Now()
	limited, cancel := withLimit(ctx, m.clock, *budget)
	err := fn(limited)
	timedOut := limitTimedOut(ctx, limited)
	cancel()
	if elapsed := m.clock.Now().Sub(start); elapsed > 0 {
		*budget -= elapsed
		if *budget < 0 {
			*budget = 0
		}
	}
	return timedOut, err
}

func remoteFetchFailure(target string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return apperr.Wrap(apperr.ExternalUnavailable, err, "fetching target branch %s timed out (%s)", target, limitText(fetchLimit))
	}
	if errors.Is(err, context.Canceled) {
		return fetchStoppedError()
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr.Detail != "" {
		return err
	}
	return apperr.Wrap(apperr.ExternalUnavailable, err, "fetching target branch failed: %v", err)
}

func (m *module) remoteCommitExists(ctx context.Context, clone, commit string) (bool, error) {
	found, err := m.git.Exists(ctx, clone, nil, []string{commit})
	if err != nil {
		return false, apperr.Wrap(apperr.ExternalUnavailable, err, "checking whether target branch tip %s is in clone %s failed: %v", commit, clone, err)
	}
	return found[commit] != "", nil
}

func remoteTargetCommits(existing []TargetCommit, change targetChange, now time.Time) []TargetCommit {
	dropped := make(map[string]struct{}, len(change.Dropped))
	for _, commit := range change.Dropped {
		dropped[commit] = struct{}{}
	}
	out := make([]TargetCommit, 0, len(existing)+len(change.Added))
	seen := make(map[string]struct{}, len(existing)+len(change.Added))
	for _, commit := range existing {
		if _, ok := dropped[commit.Commit]; ok {
			continue
		}
		seen[commit.Commit] = struct{}{}
		out = append(out, commit)
	}
	for _, commit := range change.Added {
		if _, ok := seen[commit.Commit]; ok {
			continue
		}
		seen[commit.Commit] = struct{}{}
		out = append(out, TargetCommit{
			Commit:  commit.Commit,
			Subject: commit.Subject,
			Author:  commit.Author,
			SeenAt:  now,
		})
	}
	return out
}
