package train

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/problem"
)

// Pause records a manual pause for an existing target; repeating while paused
// returns the existing state, since and reason without another event.
func (s *Service) Pause(ctx context.Context, in PauseRequest) (PauseResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if perr := validatePauseFields(in.RequestedBy, in.Reason); perr != nil {
		return PauseResponse{}, perr
	}
	actor, perr := s.actorFor(ctx, in.Target, targetExistingOnly)
	if perr != nil {
		return PauseResponse{}, sharedError(perr)
	}

	var response PauseResponse
	_, commitErr := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		row, found, err := s.store.targetByKey(tx, actor.repo, actor.target)
		if err != nil {
			return err
		}
		if !found || row.InvalidAt != nil {
			return newNotFoundProblem("target not found", "target is not registered or is invalid")
		}
		if row.Paused {
			unknownSeg, _, landErr := findUnknownLandingSegment(s.store, tx, actor.repo, actor.target)
			if landErr != nil {
				return landErr
			}
			response = PauseResponse{State: "paused", Since: pauseSinceOf(row), Reason: row.PausedReason}
			if unknownSeg != nil {
				response.LandingSegmentID = unknownSeg.ID
			}
			return nil
		}
		now := s.clockNow()
		row.Paused = true
		row.PausedSince = &now
		row.PausedReason = in.Reason
		row.Updated = now
		if updateErr := s.store.updateTarget(tx, row); updateErr != nil {
			return updateErr
		}
		b.Add(EventDraft{
			Type: "target_paused",
			At:   now,
			Payload: TargetPausedPayload{
				Target:        actor.target,
				SchemaVersion: storeEventSchemaVersion,
				Since:         now,
				Reason:        in.Reason,
				RequestedBy:   in.RequestedBy,
			},
		})
		unknownSeg, _, landErr := findUnknownLandingSegment(s.store, tx, actor.repo, actor.target)
		if landErr != nil {
			return landErr
		}
		response = PauseResponse{State: "paused", Since: now, Reason: in.Reason}
		if unknownSeg != nil {
			response.LandingSegmentID = unknownSeg.ID
		}
		return nil
	})
	if commitErr != nil {
		return PauseResponse{}, pauseOperationProblem(s, commitErr)
	}
	return response, nil
}

// Resume clears the manual pause for an existing target and appends
// target_resumed. It returns invalid-state when not paused and reports broken
// while breakage remains.
func (s *Service) Resume(ctx context.Context, in ResumeRequest) (ResumeResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if perr := validatePauseFields(in.RequestedBy, in.Reason); perr != nil {
		return ResumeResponse{}, perr
	}
	actor, perr := s.actorFor(ctx, in.Target, targetExistingOnly)
	if perr != nil {
		return ResumeResponse{}, sharedError(perr)
	}

	var response ResumeResponse
	_, commitErr := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		row, found, err := s.store.targetByKey(tx, actor.repo, actor.target)
		if err != nil {
			return err
		}
		if !found || row.InvalidAt != nil {
			return newNotFoundProblem("target not found", "target is not registered or is invalid")
		}
		if !row.Paused {
			return newInvalidStateProblem("target is not paused", "target is not paused", nil)
		}
		now := s.clockNow()
		pausedSince := pauseSinceOf(row)
		row.Paused = false
		row.PausedSince = nil
		row.PausedReason = ""
		row.Updated = now
		if updateErr := s.store.updateTarget(tx, row); updateErr != nil {
			return updateErr
		}
		b.Add(EventDraft{
			Type: "target_resumed",
			At:   now,
			Payload: TargetResumedPayload{
				Target:        actor.target,
				SchemaVersion: storeEventSchemaVersion,
				Since:         pausedSince,
				Reason:        in.Reason,
				RequestedBy:   in.RequestedBy,
			},
		})
		response = ResumeResponse{State: "running"}
		if pauseTargetIsBroken(row) {
			response.State = "broken"
		}
		return nil
	})
	if commitErr != nil {
		return ResumeResponse{}, pauseOperationProblem(s, commitErr)
	}
	return response, nil
}

func validatePauseFields(requestedBy, reason string) *apperr.Error {
	if perr := validateRequestedByField(requestedBy); perr != nil {
		return sharedError(perr)
	}
	if perr := validateReasonLimitField(reason); perr != nil {
		return sharedError(perr)
	}
	return nil
}

func pauseSinceOf(row targetRow) time.Time {
	if row.PausedSince == nil {
		return time.Time{}
	}
	return row.PausedSince.UTC()
}

func pauseTargetIsBroken(row targetRow) bool {
	return row.BrokenAt != nil || row.BrokenHead != ""
}

func pauseOperationProblem(s *Service, err error) *apperr.Error {
	var aerr *apperr.Error
	if errors.As(err, &aerr) && aerr != nil {
		return aerr
	}
	var perr *problem.Error
	if errors.As(err, &perr) && perr != nil {
		return sharedError(perr)
	}
	if isContextError(err) {
		return sharedError(contextProblem(s, err))
	}
	if errors.Is(err, errActorStopped) {
		return sharedError(newInternalProblem(s, err))
	}
	return sharedError(newStoreProblem(s, "updating target pause state", err))
}
