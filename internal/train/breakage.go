package train

import (
	"context"
	"encoding/json"
	"errors"

	"gorm.io/gorm"

	github "github.com/wangzw/devflow/internal/external/github"
)

func stageLandAndBreakage(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState) error {
	if s == nil || a == nil || st == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	landErr := stageLanding(ctx, s, arb, act, a, st)
	if err := ctxErr(ctx); err != nil {
		return joinStageErrors(landErr, err)
	}
	breakErr := stageBreakage(ctx, s, a)
	return joinStageErrors(landErr, breakErr)
}

func joinStageErrors(first, second error) error {
	switch {
	case first != nil && second != nil:
		return errors.Join(first, second)
	case first != nil:
		return first
	default:
		return second
	}
}

func stageBreakage(ctx context.Context, s *Service, a *targetActor) error {
	if s == nil || s.store == nil || s.db == nil || a == nil {
		return nil
	}
	if err := ctxErr(ctx); err != nil {
		return err
	}
	repo := a.repo
	if repo == "" {
		repo = s.repoKey()
	}
	target, found, err := s.store.targetByKey(s.db, repo, a.target)
	if err != nil {
		return err
	}
	if !found || target.InvalidAt != nil {
		return nil
	}
	head := target.TargetHead
	if head == "" {
		return nil
	}
	client := s.githubFor(a.target)
	if client == nil {
		return nil
	}
	required, err := client.RequiredChecks(ctx, a.target)
	if err != nil {
		return handleTargetCheckError(ctx, s, a, err)
	}
	evaluation, err := evaluateTargetChecks(ctx, client, required, head)
	if err != nil {
		return handleTargetCheckError(ctx, s, a, err)
	}
	if evaluation.State == checkStateChecking {
		return nil
	}
	if evaluation.State == checkStateFailed {
		return applyBreakageFailure(ctx, s, a, repo, head, client, evaluation)
	}
	if evaluation.State == checkStatePassed {
		return applyBreakagePassed(ctx, s, a, repo, head)
	}
	return nil
}

func handleTargetCheckError(ctx context.Context, s *Service, a *targetActor, err error) error {
	if err == nil {
		return nil
	}
	if ctxErr(ctx) != nil {
		return err
	}
	kind, ok := github.KindOf(err)
	if ok && kind == github.GitHub {
		if s != nil && s.logger != nil && a != nil {
			s.logger.Warn("train target checks failed; retrying next tick", "target", a.target, "error", err)
		}
		return nil
	}
	if ok {
		return problemFromGitHub(err, "", "")
	}
	return err
}

func applyBreakageFailure(ctx context.Context, s *Service, a *targetActor, repo, head string, client github.Client, evaluation checkEvaluation) error {
	failing, err := buildTargetFailure(ctx, s, client, failedCheckInputs(evaluation.Failures, nil))
	if err != nil {
		return err
	}
	if failing == nil {
		failing = []FailureCheck{}
	}
	detail, err := json.Marshal(failing)
	if err != nil {
		return err
	}
	_, err = a.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		now := s.clockNow()
		target, found, lookupErr := s.store.targetByKey(tx, repo, a.target)
		if lookupErr != nil {
			return lookupErr
		}
		if !found || target.InvalidAt != nil || target.TargetHead != head {
			return nil
		}
		updated := target
		updated.BrokenDetail = string(detail)
		updated.Updated = now
		if target.BrokenAt == nil {
			since := now
			updated.BrokenAt = &since
			updated.BrokenHead = head
			updated.FixSegmentID = nil
			if b != nil {
				b.Add(EventDraft{
					Type: "target_breakage_opened",
					At:   now,
					Payload: TargetBreakageOpenedPayload{
						Target:        a.target,
						SchemaVersion: storeEventSchemaVersion,
						Since:         since,
						Failing:       failing,
						LastPassed:    updated.BrokenLastPassed,
					},
				})
			}
		}
		return s.store.updateTarget(tx, updated)
	})
	return err
}

func applyBreakagePassed(ctx context.Context, s *Service, a *targetActor, repo, head string) error {
	_, err := a.commit(ctx, func(tx *gorm.DB, b *eventBatch) error {
		now := s.clockNow()
		target, found, lookupErr := s.store.targetByKey(tx, repo, a.target)
		if lookupErr != nil {
			return lookupErr
		}
		if !found || target.InvalidAt != nil || target.TargetHead != head {
			return nil
		}
		if target.BrokenAt != nil {
			if head == target.BrokenHead {
				if target.BrokenLastPassed == head {
					return nil
				}
				updated := target
				updated.BrokenLastPassed = head
				updated.Updated = now
				return s.store.updateTarget(tx, updated)
			}
			if target.BrokenHead == "" {
				return nil
			}
			since := target.BrokenAt.UTC()
			var fixedBy int64
			if target.FixSegmentID != nil && *target.FixSegmentID > 0 {
				fixedBy = *target.FixSegmentID
			}
			updated := target
			updated.BrokenAt = nil
			updated.BrokenHead = ""
			updated.BrokenDetail = ""
			updated.FixSegmentID = nil
			updated.BrokenLastPassed = head
			updated.Updated = now
			if updateErr := s.store.updateTarget(tx, updated); updateErr != nil {
				return updateErr
			}
			if b != nil {
				b.Add(EventDraft{
					Type: "target_breakage_closed",
					At:   now,
					Payload: TargetBreakageClosedPayload{
						Target:        a.target,
						SchemaVersion: storeEventSchemaVersion,
						Since:         since,
						ClosedAt:      now,
						FixedBy: FixedBy{
							SegmentID: fixedBy,
							Head:      head,
						},
					},
				})
			}
			return nil
		}
		if target.BrokenLastPassed == head {
			return nil
		}
		updated := target
		updated.BrokenLastPassed = head
		updated.Updated = now
		return s.store.updateTarget(tx, updated)
	})
	return err
}
