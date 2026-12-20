package train

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/problem"
)

const cancelMaxReasonBytes = 1024

// Cancel voids an open segment together with every later open segment of its
// target, rolling next_base back and queueing pending external actions.
func (s *Service) Cancel(ctx context.Context, in CancelRequest) (CancelResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if perr := validateCancelRequest(in); perr != nil {
		return CancelResponse{}, perr
	}
	if s == nil || s.store == nil || s.db == nil {
		return CancelResponse{}, newInternalProblem(s, errors.New("train: database is not configured"))
	}

	repo := s.repoKey()
	segment, found, loadErr := s.store.segmentByID(s.db, repo, in.ID)
	if loadErr != nil {
		return CancelResponse{}, newStoreProblem(s, "loading segment", loadErr)
	}
	if !found || segment.Repo != repo {
		return CancelResponse{}, newNotFoundProblem("segment not found", "")
	}
	if perr := cancelSegmentStateProblem(segment); perr != nil {
		return CancelResponse{}, perr
	}

	actor, actorErr := s.ensureActor(segment.Target)
	if actorErr != nil {
		return CancelResponse{}, cancelActorProblem(s, actorErr)
	}

	var outcome voidOutcome
	result, commitErr := actor.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
		now := s.clockNow()
		current, ok, err := s.store.segmentByID(tx, repo, in.ID)
		if err != nil {
			return err
		}
		if !ok || current.Repo != repo {
			return newNotFoundProblem("segment not found", "")
		}
		if perr := cancelSegmentStateProblem(current); perr != nil {
			return perr
		}
		target, ok, err := s.store.targetByKey(tx, repo, current.Target)
		if err != nil {
			return err
		}
		if !ok {
			return newNotFoundProblem("target not found", "target is not registered")
		}
		if target.InvalidAt != nil {
			return newInvalidStateProblem("target is invalid", "the target is invalid; the segment cannot be cancelled", nil)
		}
		open, err := s.store.openSegments(tx, repo, current.Target)
		if err != nil {
			return err
		}
		unknownSeg, _, err := findUnknownLandingSegment(s.store, tx, repo, current.Target)
		if err != nil {
			return err
		}
		if unknownSeg != nil && unknownSeg.ID == current.ID {
			return landingUnknownProblem(current.ID)
		}
		finalNextBase, ok := cancelPreviousOpenHead(target, open, current.ID)
		if !ok {
			return newInvalidStateProblem("segment is not open", "the segment is not open", nil)
		}
		outcome, err = voidSegmentsTx(ctx, tx, s.store, repo, b, voidRequest{
			Target:        target,
			FromID:        current.ID,
			VoidedAt:      now,
			TargetReason:  "cancelled",
			NextReason:    "superseded",
			ReasonDetail:  in.Reason,
			By:            in.RequestedBy,
			FinalNextBase: finalNextBase,
			Why:           in.Reason,
		})
		if err != nil {
			return err
		}
		return nil
	}, func(hookCtx context.Context, _ commitResult) error {
		_ = s.runVoidHooks(hookCtx, segment.Target, outcome)
		return nil
	})
	if commitErr != nil {
		return CancelResponse{}, cancelProblemFromError(s, commitErr)
	}
	return CancelResponse{
		VoidedSegments: outcome.VoidedSegments,
		NextBase:       outcome.NextBase,
		Cursor:         result.Cursor,
	}, nil
}

func validateCancelRequest(in CancelRequest) *problem.Error {
	if strings.TrimSpace(in.RequestedBy) == "" {
		return newInvalidRequestProblem("requested_by is required", nil)
	}
	if len(in.RequestedBy) > cancelMaxReasonBytes {
		return newInvalidRequestProblem("requested_by must be at most 1024 bytes", nil)
	}
	if len(in.Reason) > cancelMaxReasonBytes {
		return newInvalidRequestProblem("reason must be at most 1024 bytes", nil)
	}
	return nil
}

func cancelSegmentStateProblem(segment segmentRow) *problem.Error {
	switch segment.State {
	case "landed":
		return newInvalidStateProblem("segment already landed", "a landed segment cannot be cancelled", nil)
	case "voided":
		return newInvalidStateProblem("segment already voided", "a voided segment cannot be cancelled", nil)
	case "accepted", "checking", "passed", "failed":
		if segment.Ended != nil {
			return newInvalidStateProblem("segment is not open", "an ended segment cannot be cancelled", nil)
		}
		return nil
	default:
		return newInvalidStateProblem("segment is not open", "the segment is not open", nil)
	}
}

func cancelProblemFromError(s *Service, err error) *problem.Error {
	var perr *problem.Error
	if errors.As(err, &perr) && perr != nil {
		return perr
	}
	if isContextError(err) {
		return contextProblem(s, err)
	}
	return newStoreProblem(s, "cancelling segment", err)
}

func cancelActorProblem(s *Service, err error) *problem.Error {
	if errors.Is(err, errActorStopped) {
		return newInternalProblem(s, err)
	}
	return newStoreProblem(s, "resolving target actor", err)
}
