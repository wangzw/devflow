package train

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

func stageSubmitWindowExpiry(ctx context.Context, s *Service, _ failureArbiterRuntime, _ actionRuntime, a *targetActor, st *tickState, now time.Time, timeout time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil || s.db == nil {
		return nil
	}
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if timeout <= 0 {
		return nil
	}
	targetName := checkStageTarget(a, st)
	if targetName == "" {
		return nil
	}
	actor, err := checkStageActor(s, a, targetName)
	if err != nil {
		return err
	}
	now = now.UTC()
	repo := checkStageRepo(s, actor)
	_, commitErr := actor.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
		txNow := s.clockNow().UTC()
		target, found, lookupErr := s.store.targetByKey(tx, repo, targetName)
		if lookupErr != nil {
			return lookupErr
		}
		if !found || target.InvalidAt != nil {
			return nil
		}
		open, openErr := s.store.openSubmitWindows(tx, repo, targetName)
		if openErr != nil {
			return openErr
		}
		var held *submitWindowRow
		for i := range open {
			row := open[i]
			if row.State != string(submitWindowHeld) || row.ExpiresAt == nil || row.ExpiresAt.After(now) {
				continue
			}
			held = &row
			break
		}
		if held == nil {
			return nil
		}
		return s.endSubmitWindowTx(tx, b, *held, submitWindowEndReasonExpired, txNow, timeout)
	}, nil)
	if commitErr != nil {
		return submitWindowExpiryProblem(s, commitErr)
	}
	return nil
}

func submitWindowExpiryProblem(s *Service, err error) *apperr.Error {
	return operationProblemFromError(s, "expiring submit window", err)
}
