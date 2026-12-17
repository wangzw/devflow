package external

import (
	"context"
	"slices"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
)

const rewriteLimit = 200

type targetInput struct {
	Clone              string
	From, Baseline, To string
	Known              []string
	RewriteLimit       int
}

type targetChange struct {
	Moved, Forced bool
	From          string
	Baseline      string
	Added         []git.Commit
	Dropped       []string
}

func (m *module) computeTarget(ctx context.Context, in targetInput) (targetChange, error) {
	if in.Clone == "" {
		return targetChange{}, apperr.New(apperr.ExternalUnavailable, "no registered clone")
	}
	shallow, err := m.git.IsShallow(ctx, in.Clone)
	if err != nil {
		return targetChange{}, apperr.Wrap(apperr.ExternalUnavailable, err, "verifying registered clone %s failed: %v", in.Clone, err)
	}
	if shallow {
		return targetChange{}, apperr.New(apperr.ExternalUnavailable, "registered clone %s is a shallow clone with incomplete history", in.Clone)
	}

	oldTip := in.From
	if oldTip == "" {
		oldTip = in.Baseline
	}
	if in.To == oldTip {
		return targetChange{From: oldTip, Baseline: in.Baseline}, nil
	}

	found, err := m.git.Exists(ctx, in.Clone, nil, targetBaseIDs(in.To, oldTip, in.Baseline))
	if err != nil {
		return targetChange{}, apperr.Wrap(apperr.ExternalUnavailable, err, "commit lookup failed: %v", err)
	}
	toFull := found[in.To]
	if toFull == "" {
		return targetChange{}, apperr.New(apperr.ExternalUnavailable, "target branch tip %s is not in registered clone %s", in.To, in.Clone)
	}
	oldTipFull := ""
	if oldTip != "" {
		oldTipFull = found[oldTip]
	}
	oldTipExists := oldTipFull != ""
	baselineFull := ""
	if in.Baseline != "" {
		baselineFull = found[in.Baseline]
	}

	forced := !oldTipExists
	if oldTipExists {
		var oldTipAncestor bool
		oldTipAncestor, err = m.git.IsAncestor(ctx, in.Clone, nil, oldTipFull, toFull)
		if err != nil {
			return targetChange{}, apperr.Wrap(apperr.ExternalUnavailable, err, "checking whether old tip is an ancestor of new tip failed: %v", err)
		}
		forced = !oldTipAncestor
	}

	baseline := in.Baseline
	if baselineFull == "" {
		if oldTipExists {
			baselineFull = oldTipFull
		} else {
			baselineFull = toFull
		}
		baseline = baselineFull
	}

	exclude := make([]string, 0, 2)
	if oldTipExists && oldTipFull != baselineFull {
		exclude = append(exclude, oldTipFull)
	}
	exclude = append(exclude, baselineFull)
	var addedIDs []string
	if !slices.Contains(exclude, toFull) {
		addedIDs, err = m.git.RevList(ctx, in.Clone, nil, []string{toFull}, exclude)
		if err != nil {
			return targetChange{}, apperr.Wrap(apperr.ExternalUnavailable, err, "reading new target branch commit failed: %v", err)
		}
		slices.Reverse(addedIDs)
	}

	if forced && len(addedIDs) > in.RewriteLimit {
		baselineAncestor := baselineFull == toFull
		if !baselineAncestor {
			baselineAncestor, err = m.git.IsAncestor(ctx, in.Clone, nil, baselineFull, toFull)
			if err != nil {
				return targetChange{}, apperr.Wrap(apperr.ExternalUnavailable, err, "checking whether baseline is an ancestor of the new tip failed: %v", err)
			}
		}
		if !baselineAncestor {
			baseline = toFull
			addedIDs = nil
		}
	}

	change := targetChange{
		Moved:    true,
		Forced:   forced,
		From:     oldTip,
		Baseline: baseline,
	}
	if len(addedIDs) > 0 {
		change.Added, err = m.git.Describe(ctx, in.Clone, addedIDs)
		if err != nil {
			return targetChange{}, apperr.Wrap(apperr.ExternalUnavailable, err, "reading new commit description failed: %v", err)
		}
	}
	if forced {
		change.Dropped, err = m.targetDropped(ctx, in, toFull)
		if err != nil {
			return targetChange{}, err
		}
	}
	return change, nil
}

func targetBaseIDs(ids ...string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}

func (m *module) targetDropped(ctx context.Context, in targetInput, toFull string) ([]string, error) {
	if len(in.Known) == 0 {
		return nil, nil
	}
	found := make(map[string]string)
	ids := targetBaseIDs(in.Known...)
	if len(ids) > 0 {
		var err error
		found, err = m.git.Exists(ctx, in.Clone, nil, ids)
		if err != nil {
			return nil, apperr.Wrap(apperr.ExternalUnavailable, err, "looking up recorded commit failed: %v", err)
		}
	}

	existingFull := make([]string, 0, len(in.Known))
	seen := make(map[string]struct{}, len(in.Known))
	for _, commit := range in.Known {
		full := found[commit]
		if full == "" {
			continue
		}
		if _, ok := seen[full]; ok {
			continue
		}
		seen[full] = struct{}{}
		existingFull = append(existingFull, full)
	}
	notReachable := make(map[string]struct{})
	if len(existingFull) > 0 {
		commits, err := m.git.RevList(ctx, in.Clone, nil, existingFull, []string{toFull})
		if err != nil {
			return nil, apperr.Wrap(apperr.ExternalUnavailable, err, "checking whether recorded commit is reachable failed: %v", err)
		}
		for _, full := range commits {
			notReachable[full] = struct{}{}
		}
	}

	var dropped []string
	for _, commit := range in.Known {
		full := found[commit]
		if full == "" {
			dropped = append(dropped, commit)
			continue
		}
		if _, ok := notReachable[full]; ok {
			dropped = append(dropped, commit)
		}
	}
	return dropped, nil
}
