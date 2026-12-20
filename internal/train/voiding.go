package train

import "context"

type postCommitHooks struct {
	svc *Service
	arb failureArbiterRuntime
	act actionRuntime
}

// SegmentsVoided releases the arbiter reservations held by the voided segments.
func (h *postCommitHooks) SegmentsVoided(ctx context.Context, target string, segmentIDs []int64) error {
	if h == nil || h.arb == nil {
		return nil
	}
	for _, id := range segmentIDs {
		h.arb.Release(target, int(id))
	}
	return nil
}

// SegmentLanded releases the arbiter reservation held by a landed segment and wakes cleanup actions.
func (h *postCommitHooks) SegmentLanded(ctx context.Context, target string, segmentID int64) error {
	if h == nil {
		return nil
	}
	if h.arb != nil {
		h.arb.Release(target, int(segmentID))
	}
	if h.act != nil {
		h.act.Kick()
	}
	return nil
}

// PendingActions wakes the action executor for actions persisted by the committed transaction.
func (h *postCommitHooks) PendingActions(ctx context.Context, target string, actionIDs []int64) error {
	if h == nil || h.act == nil {
		return nil
	}
	h.logPendingActions(target, actionIDs)
	h.act.Kick()
	return nil
}

func (h *postCommitHooks) logPendingActions(target string, actionIDs []int64) {
	if h == nil || h.svc == nil || h.svc.logger == nil || len(actionIDs) == 0 {
		return
	}
	h.svc.logger.Debug("train pending actions enqueued", "target", target, "action_ids", actionIDs)
}

// CleanupTargetMissing releases every reservation and runtime entry owned by the missing target.
func (h *postCommitHooks) CleanupTargetMissing(ctx context.Context, a *targetActor, st *tickState, outcome voidOutcome) error {
	if h == nil {
		return nil
	}
	target := ""
	if a != nil {
		target = a.target
	}
	if target == "" && st != nil {
		target = st.Target.Target
	}
	if target == "" {
		return nil
	}
	if h.arb != nil {
		h.arb.cleanupTarget(target)
	}
	return nil
}

func buildPostCommitHooks(s *Service, arb failureArbiterRuntime, act actionRuntime) runtimePostCommitHooks {
	if s == nil && arb == nil && act == nil {
		return runtimePostCommitHooks{}
	}
	h := &postCommitHooks{svc: s, arb: arb, act: act}
	return runtimePostCommitHooks{
		Voided:        h,
		Pending:       h,
		TargetMissing: h,
		Landed:        h,
	}
}

func registerPostCommitHooks() {
	runtimeSeams.newPostCommitHooks = buildPostCommitHooks
}

func init() {
	registerPostCommitHooks()
}

func voidTargetAfterCommit(ctx context.Context, s *Service, target string, outcome voidOutcome) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.runVoidHooks(ctx, target, outcome)
}
