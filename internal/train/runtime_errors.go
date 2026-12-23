package train

import (
	"context"
	"errors"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github"
)

type submitTimeLimitError struct{}

func (submitTimeLimitError) Error() string { return "train: submission time limit reached" }

func (submitTimeLimitError) Unwrap() error { return context.DeadlineExceeded }

func (submitTimeLimitError) ServiceDeadlineCause() {}

var errSubmitTimeLimit error = submitTimeLimitError{}

func (s *Service) submitTimeLimit() time.Duration {
	if s != nil && s.submitTimeout > 0 {
		return s.submitTimeout
	}
	return defaultSubmitTimeout
}

func submitTimeLimitProblem(ctx context.Context, s *Service, err error) *apperr.Error {
	if ctx == nil || err == nil || !errors.Is(context.Cause(ctx), errSubmitTimeLimit) {
		return nil
	}
	kind, isGitHub := github.KindOf(err)
	if !isContextError(err) && (!isGitHub || kind != github.GitHub) {
		return nil
	}
	if s != nil && s.logger != nil {
		s.logger.Error("train submission timed out", "error", err)
	}
	return newProblemError(
		apperr.GitHubError,
		"submission timed out",
		"the submission did not finish within 60 seconds; the segment was not accepted. Repeat the same request.",
		nil,
		nil,
	)
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func contextProblem(s *Service, err error) *apperr.Error {
	if s != nil && s.logger != nil && err != nil {
		if errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.logger.Info("train request canceled by caller", "error", err)
		} else {
			s.logger.Error("train request context ended", "error", err)
		}
	}
	p := baseServerProblem()
	p.Cause = err
	return p
}

func githubContextProblem(s *Service, err error) *apperr.Error {
	if s != nil && s.logger != nil && err != nil {
		if errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.logger.Info("train request canceled by caller", "error", err)
		} else {
			s.logger.Error("train GitHub request failed", "error", err)
		}
	}
	detail := "GitHub request was canceled"
	if errors.Is(err, context.DeadlineExceeded) {
		detail = "GitHub request timed out"
	}
	p := newProblemError(apperr.GitHubError, "GitHub request failed", detail, nil, nil)
	p.Cause = err
	return p
}

func baseServerProblem() *apperr.Error {
	return newProblemError(apperr.Internal, "Internal Server Error", "internal server error", nil, nil)
}

func newInternalProblem(s *Service, err error) *apperr.Error {
	if s != nil && s.logger != nil && err != nil {
		s.logger.Error("train internal error", "error", err)
	}
	return baseServerProblem()
}

func newStoreProblem(s *Service, action string, err error) *apperr.Error {
	if s != nil && s.logger != nil && err != nil {
		s.logger.Error("train storage error", "action", action, "error", err)
	}
	return baseServerProblem()
}
