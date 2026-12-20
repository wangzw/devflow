package train

import (
	"context"
	"errors"
	"net/http"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/problem"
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

func submitTimeLimitProblem(ctx context.Context, s *Service, err error) *problem.Error {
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
		http.StatusBadGateway,
		errorCodeGitHubError,
		"submission timed out",
		"the submission did not finish within 60 seconds; the segment was not accepted. Repeat the same request.",
		nil,
		nil,
	)
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func contextProblem(s *Service, err error) *problem.Error {
	if s != nil && s.logger != nil && err != nil {
		if errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.logger.Info("train request canceled by caller", "error", err)
		} else {
			s.logger.Error("train request context ended", "error", err)
		}
	}
	return baseServerProblem()
}

func githubContextProblem(s *Service, err error) *problem.Error {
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
	return newProblemError(http.StatusBadGateway, errorCodeGitHubError, "GitHub request failed", detail, nil, nil)
}

func baseServerProblem() *problem.Error {
	return &problem.Error{
		Status: http.StatusInternalServerError,
		Title:  http.StatusText(http.StatusInternalServerError),
		Detail: "internal server error",
	}
}

func newInternalProblem(s *Service, err error) *problem.Error {
	if s != nil && s.logger != nil && err != nil {
		s.logger.Error("train internal error", "error", err)
	}
	return baseServerProblem()
}

func newStoreProblem(s *Service, action string, err error) *problem.Error {
	if s != nil && s.logger != nil && err != nil {
		s.logger.Error("train storage error", "action", action, "error", err)
	}
	return baseServerProblem()
}
