package train

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

const failureActionMaxTextBytes = 1024

type failedRunRequest struct {
	RunID           int64
	PreviousAttempt int
}

func validateRequiredTextField(field, value string) *apperr.Error {
	if strings.TrimSpace(value) == "" {
		return newInvalidRequestProblem(field+" is required", nil)
	}
	return nil
}

func validateTextFieldLimit(field, value string) *apperr.Error {
	if len(value) > failureActionMaxTextBytes {
		return newInvalidRequestProblem(fmt.Sprintf("%s must be at most %d bytes", field, failureActionMaxTextBytes), nil)
	}
	return nil
}

func validateRequestedByField(requestedBy string) *apperr.Error {
	if perr := validateRequiredTextField("requested_by", requestedBy); perr != nil {
		return perr
	}
	return validateTextFieldLimit("requested_by", requestedBy)
}

func validateReasonLimitField(reason string) *apperr.Error {
	return validateTextFieldLimit("reason", reason)
}

func validateAcceptRequest(in AcceptRequest) *apperr.Error {
	if perr := validateRequestedByField(in.RequestedBy); perr != nil {
		return perr
	}
	if perr := validateRequiredTextField("reason", in.Reason); perr != nil {
		return perr
	}
	return validateReasonLimitField(in.Reason)
}

func retryableSegmentProblem(segment segmentRow) *apperr.Error {
	if segment.State != "failed" || segment.Ended != nil {
		return newInvalidStateProblem("segment is not failed", "only failed segments can be retried", nil)
	}
	return nil
}

func acceptableSegmentProblem(segment segmentRow) *apperr.Error {
	if segment.State != "failed" || segment.Ended != nil {
		return newInvalidStateProblem("segment is not failed", "only failed segments can accept a failure", nil)
	}
	return nil
}

func retryTargetProblem(target targetRow, segment segmentRow) *apperr.Error {
	if target.InvalidAt != nil {
		return newInvalidStateProblem("target is invalid", "the target is invalid; the segment cannot be retried", nil)
	}
	if target.Paused {
		return newInvalidStateProblem("target is paused", "a paused target cannot retry a segment", nil)
	}
	if failureTargetBroken(target) && segment.Kind != "urgent" {
		return newInvalidStateProblem("target is broken", "a broken target can only retry urgent segments", nil)
	}
	return nil
}

func failureTargetBroken(target targetRow) bool {
	return target.BrokenAt != nil || target.BrokenHead != ""
}

func failedRunsForSegment(st *store, db *gorm.DB, repo string, segmentID int64) ([]failedRunRequest, error) {
	if st == nil {
		return nil, errors.New("train: store is not configured")
	}
	failures, err := st.failuresForSegment(db, repo, segmentID)
	if err != nil {
		return nil, err
	}
	runs, err := st.runsForSegment(db, repo, segmentID)
	if err != nil {
		return nil, err
	}
	runByID := make(map[int64]runRow, len(runs))
	for _, run := range runs {
		runByID[run.ID] = run
	}
	attempts := make(map[int64]int)
	for _, failure := range failures {
		if failure.RunID == nil {
			continue
		}
		run, ok := runByID[*failure.RunID]
		if !ok || run.GitHubRunID <= 0 {
			continue
		}
		attempt := run.RunAttempt
		if attempt < 1 {
			attempt = 1
		}
		if attempt > attempts[run.GitHubRunID] {
			attempts[run.GitHubRunID] = attempt
		}
	}
	ids := make([]int64, 0, len(attempts))
	for id := range attempts {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	result := make([]failedRunRequest, 0, len(ids))
	for _, id := range ids {
		result = append(result, failedRunRequest{RunID: id, PreviousAttempt: attempts[id]})
	}
	return result, nil
}

func problemErrorFrom(err error) *apperr.Error {
	var perr *apperr.Error
	if errors.As(err, &perr) && perr != nil {
		return perr
	}
	return nil
}

func actorStoppedProblem(s *Service, err error) *apperr.Error {
	if !errors.Is(err, errActorStopped) {
		return nil
	}
	return newInternalProblem(s, err)
}

func contextProblemFromError(s *Service, ctx context.Context, err error) *apperr.Error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return contextProblem(s, ctxErr)
	}
	if isContextError(err) {
		return contextProblem(s, err)
	}
	return nil
}

func readProblemFromError(s *Service, ctx context.Context, action string, err error) *apperr.Error {
	if perr := passThroughProblem(err); perr != nil {
		return perr
	}
	if perr := contextProblemFromError(s, ctx, err); perr != nil {
		return perr
	}
	return newStoreProblem(s, action, err)
}

func operationProblemFromError(s *Service, action string, err error) *apperr.Error {
	if perr := problemErrorFrom(err); perr != nil {
		return perr
	}
	if isContextError(err) {
		return contextProblem(s, err)
	}
	if perr := actorStoppedProblem(s, err); perr != nil {
		return perr
	}
	return newStoreProblem(s, action, err)
}

func failureActionProblem(s *Service, action string, err error) *apperr.Error {
	return operationProblemFromError(s, action, err)
}

func failureActionActorProblem(s *Service, err error) *apperr.Error {
	if perr := actorStoppedProblem(s, err); perr != nil {
		return perr
	}
	return newStoreProblem(s, "resolving target actor", err)
}

func registerRerunFailedJobsHandler(s *Service, act actionRuntime) {
	if s == nil || act == nil {
		return
	}
	act.Register(actionKindRerunFailedJobs, rerunFailedJobsHandler(s))
}

func rerunFailedJobsHandler(s *Service) actionHandler {
	return func(ctx context.Context, _ *gorm.DB, row actionRow) (actionResult, actionOutcome, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		if s == nil {
			return actionResult{Error: "train: service is nil", ErrorKind: "invalid-request"}, actionFailed, nil
		}
		intent, err := decodeActionIntent(row)
		if err != nil {
			return actionResult{Error: err.Error(), ErrorKind: "invalid-request"}, actionFailed, nil
		}
		if intent.RunID <= 0 {
			return actionResult{Error: "rerun_failed_jobs intent is missing run_id", ErrorKind: "invalid-request"}, actionFailed, nil
		}
		if row.Repo != "" && row.Repo != s.repoKey() {
			return actionResult{}, actionDone, nil
		}
		target := actionTarget(row, intent)
		if target == "" {
			target = s.cfg.DefaultTarget
		}
		active, activeErr := checkActionSegmentActive(s, intent.SegmentID, target, "")
		if activeErr != nil {
			return actionResult{Error: activeErr.Error(), ErrorKind: "github-error"}, actionPending, activeErr
		}
		if !active {
			return actionResult{}, actionDone, nil
		}
		gh := s.githubFor(target)
		if gh == nil {
			clientErr := errors.New("GitHub client is not configured")
			return actionResult{Error: clientErr.Error(), ErrorKind: "github-error"}, actionPending, clientErr
		}
		rerun, err := gh.RerunFailedJobs(ctx, intent.RunID)
		if err != nil {
			return actionResult{}, "", err
		}
		runID := rerun.RunID
		if runID <= 0 {
			runID = intent.RunID
		}
		return actionResult{RunID: runID}, actionDone, nil
	}
}
