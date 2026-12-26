package train

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/session"
)

// Claim claims a submit window for the calling session on the target. A session
// with an open window gets it unchanged; otherwise the window is granted when
// none is held or queues behind the holder. Segments defaults to 1 and must be
// between 1 and train_capacity. Session errors from session.Service.Require are
// returned unchanged.
func (s *Service) Claim(ctx context.Context, in ClaimRequest) (ClaimResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return ClaimResponse{}, newInternalProblem(nil, errors.New("train: service is nil"))
	}
	if perr := validateRequiredTextField("requested_by", in.RequestedBy); perr != nil {
		return ClaimResponse{}, sharedError(perr)
	}
	segments := 1
	if in.Segments != nil {
		segments = *in.Segments
		if segments < 1 || segments > s.cfg.TrainCapacity {
			return ClaimResponse{}, newInvalidRequestProblem(fmt.Sprintf("segments must be between 1 and %d", s.cfg.TrainCapacity), nil)
		}
	}
	actor, perr := s.actorFor(ctx, in.Target, targetAutoRegister)
	if perr != nil {
		return ClaimResponse{}, sharedError(perr)
	}

	var response ClaimResponse
	_, commitErr := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		callerID, err := s.requireCallerSession(ctx, tx, b)
		if err != nil {
			return err
		}
		repo := actor.repo
		target := actor.target
		now := s.clockNow()
		open, err := s.store.openSubmitWindows(tx, repo, target)
		if err != nil {
			return err
		}
		if !submitWindowOpenHasState(open, submitWindowHeld) && submitWindowOpenHasState(open, submitWindowWaiting) {
			if handOverErr := s.handOverSubmitWindowTx(tx, b, repo, target, now, s.cfg.SubmitWindowTimeout); handOverErr != nil {
				return handOverErr
			}
			open, err = s.store.openSubmitWindows(tx, repo, target)
			if err != nil {
				return err
			}
		}
		current, err := s.currentSubmitWindowSessions(tx, open)
		if err != nil {
			return err
		}
		targetInfo, found, err := s.store.targetByKey(tx, repo, target)
		if err != nil {
			return err
		}
		if !found || targetInfo.InvalidAt != nil {
			return newNotFoundProblem("target not found", "target is not registered or is invalid")
		}
		openSegments, err := s.store.openSegments(tx, repo, target)
		if err != nil {
			return err
		}
		nextBase := nextBaseFor(targetInfo, openSegments)

		existing, held := submitWindowOpenForSession(open, current, callerID)
		if existing != nil {
			response = submitWindowClaimResponse(*existing, open, held, nextBase)
			return nil
		}

		row := submitWindowRow{
			Repo:        repo,
			Target:      target,
			SessionID:   int64(callerID),
			Tag:         in.Tag,
			RequestedBy: in.RequestedBy,
			Segments:    segments,
			State:       string(submitWindowHeld),
			ClaimedAt:   now,
		}
		if held == nil {
			expiresAt := now.Add(s.cfg.SubmitWindowTimeout)
			row.GrantedAt = &now
			row.ExpiresAt = &expiresAt
			if err := s.store.insertSubmitWindow(tx, &row); err != nil {
				return err
			}
			if b != nil {
				b.Add(EventDraft{
					Type: eventTypeSubmitWindowGranted,
					At:   now,
					Payload: SubmitWindowGrantedPayload{
						Target:        target,
						SchemaVersion: storeEventSchemaVersion,
						WindowID:      row.ID,
						Tag:           row.Tag,
						RequestedBy:   row.RequestedBy,
						NextBase:      nextBase,
						ExpiresAt:     expiresAt,
						Queued:        false,
					},
				})
			}
			response = ClaimResponse{
				WindowID:  row.ID,
				State:     string(submitWindowHeld),
				Segments:  segments,
				Position:  0,
				NextBase:  &nextBase,
				ExpiresAt: &expiresAt,
			}
			return nil
		}

		row.State = string(submitWindowWaiting)
		position := 1
		for _, other := range open {
			if other.State == string(submitWindowWaiting) && !other.ClaimedAt.After(now) {
				position++
			}
		}
		if err := s.store.insertSubmitWindow(tx, &row); err != nil {
			return err
		}
		if b != nil {
			b.Add(EventDraft{
				Type: eventTypeSubmitWindowClaimed,
				At:   now,
				Payload: SubmitWindowClaimedPayload{
					Target:        target,
					SchemaVersion: storeEventSchemaVersion,
					WindowID:      row.ID,
					Tag:           row.Tag,
					RequestedBy:   row.RequestedBy,
					Position:      position,
				},
			})
		}
		holder := submitWindowHolderOf(*held)
		response = ClaimResponse{
			WindowID: row.ID,
			State:    string(submitWindowWaiting),
			Segments: segments,
			Position: position,
			Holder:   &holder,
		}
		return nil
	})
	if commitErr != nil {
		return ClaimResponse{}, operationProblemFromError(s, "claiming submit window", commitErr)
	}
	return response, nil
}

// Release ends the calling session's open submit window on the target; ending
// a held window hands it over to the earliest waiter. It returns not-found when
// the caller has no open window, and session errors from session.Service.Require
// are returned unchanged.
func (s *Service) Release(ctx context.Context, in ReleaseRequest) (ReleaseResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return ReleaseResponse{}, newInternalProblem(nil, errors.New("train: service is nil"))
	}
	actor, perr := s.actorFor(ctx, in.Target, targetExistingOnly)
	if perr != nil {
		return ReleaseResponse{}, sharedError(perr)
	}

	var response ReleaseResponse
	_, commitErr := actor.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		callerID, err := s.requireCallerSession(ctx, tx, b)
		if err != nil {
			return err
		}
		repo := actor.repo
		target := actor.target
		now := s.clockNow()
		open, err := s.store.openSubmitWindows(tx, repo, target)
		if err != nil {
			return err
		}
		current, err := s.currentSubmitWindowSessions(tx, open)
		if err != nil {
			return err
		}
		var window *submitWindowRow
		for i := range open {
			if submitWindowEffectiveSession(open[i], current) == callerID {
				row := open[i]
				window = &row
				break
			}
		}
		if window == nil {
			return newNotFoundProblem("submit window not found", "the calling session has no open submit window for this target")
		}
		if err := s.endSubmitWindowTx(tx, b, *window, submitWindowEndReasonReleased, now, s.cfg.SubmitWindowTimeout); err != nil {
			return err
		}
		response = ReleaseResponse{
			WindowID:  window.ID,
			State:     string(submitWindowEnded),
			EndReason: string(submitWindowEndReasonReleased),
		}
		return nil
	})
	if commitErr != nil {
		return ReleaseResponse{}, operationProblemFromError(s, "releasing submit window", commitErr)
	}
	return response, nil
}

func (s *Service) requireCallerSession(ctx context.Context, tx *gorm.DB, b *eventBatch) (session.SessionID, error) {
	if s == nil || s.sessions == nil {
		return 0, newInternalProblem(s, errors.New("train: session service is not configured"))
	}
	caller, err := s.sessions.Require(ctx, tx)
	if err != nil {
		return 0, err
	}
	if b != nil {
		b.actorSessionID = caller.Session.ID
	}
	return caller.Session.ID, nil
}

func submitWindowOpenHasState(open []submitWindowRow, state submitWindowState) bool {
	for _, row := range open {
		if row.State == string(state) {
			return true
		}
	}
	return false
}

func (s *Service) currentSubmitWindowSessions(tx *gorm.DB, open []submitWindowRow) (map[session.SessionID]session.SessionID, error) {
	if len(open) == 0 {
		return map[session.SessionID]session.SessionID{}, nil
	}
	ids := make([]session.SessionID, 0, len(open))
	for _, row := range open {
		ids = append(ids, session.SessionID(row.SessionID))
	}
	return s.sessions.CurrentOf(tx, ids)
}

func submitWindowEffectiveSession(row submitWindowRow, current map[session.SessionID]session.SessionID) session.SessionID {
	id := session.SessionID(row.SessionID)
	if mapped, ok := current[id]; ok {
		return mapped
	}
	return id
}

func submitWindowOpenForSession(open []submitWindowRow, current map[session.SessionID]session.SessionID, caller session.SessionID) (*submitWindowRow, *submitWindowRow) {
	var existing, held *submitWindowRow
	for i := range open {
		if open[i].State == string(submitWindowHeld) && held == nil {
			held = &open[i]
		}
		if existing == nil && submitWindowEffectiveSession(open[i], current) == caller {
			existing = &open[i]
		}
	}
	return existing, held
}

func submitWindowWaitingPosition(open []submitWindowRow, row submitWindowRow) int {
	position := 1
	for _, other := range open {
		if other.State != string(submitWindowWaiting) || other.ID == row.ID {
			continue
		}
		if other.ClaimedAt.Before(row.ClaimedAt) || (other.ClaimedAt.Equal(row.ClaimedAt) && other.ID < row.ID) {
			position++
		}
	}
	return position
}

func submitWindowHolderOf(row submitWindowRow) SubmitWindowHolder {
	holder := SubmitWindowHolder{Tag: row.Tag, RequestedBy: row.RequestedBy}
	if row.ExpiresAt != nil {
		holder.ExpiresAt = row.ExpiresAt.UTC()
	}
	return holder
}

func submitWindowClaimResponse(row submitWindowRow, open []submitWindowRow, held *submitWindowRow, nextBase string) ClaimResponse {
	response := ClaimResponse{WindowID: row.ID, State: row.State, Segments: row.Segments}
	if row.State == string(submitWindowHeld) {
		response.NextBase = &nextBase
		if row.ExpiresAt != nil {
			expiresAt := row.ExpiresAt.UTC()
			response.ExpiresAt = &expiresAt
		}
		return response
	}
	response.Position = submitWindowWaitingPosition(open, row)
	if held != nil {
		holder := submitWindowHolderOf(*held)
		response.Holder = &holder
	}
	return response
}
