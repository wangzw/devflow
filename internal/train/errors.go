package train

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const (
	errorCodeInvalidRequest  = apperr.InvalidArgument
	errorCodeNotFound        = apperr.NotFound
	errorCodeCursorExpired   = apperr.CursorExpired
	errorCodeInvalidState    = apperr.InvalidState
	errorCodeConflict        = apperr.Conflict
	errorCodeGitHubError     = apperr.GitHubError
	errorCodeTimeout         = apperr.Timeout
	errorCodeAuthError       = apperr.AuthError
	errorCodeRateLimited     = apperr.RateLimited
	errorCodeBranchProtected = apperr.BranchProtected
	errorCodeConfigError     = apperr.ConfigError
)

func newConfigError(key, value, detail string) *apperr.Error {
	return apperr.NewConfigError(key, value, detail)
}

func newProblemError(code apperr.Code, title, detail string, ext apperr.Extensions, headers map[string]string) *apperr.Error {
	return &apperr.Error{
		Code:       code,
		Title:      title,
		Detail:     detail,
		Extensions: ext,
		Headers:    headers,
	}
}

func newInvalidRequestProblem(detail string, ext apperr.Extensions) *apperr.Error {
	return newProblemError(apperr.InvalidArgument, "", detail, ext, nil)
}

// sharedError passes an apperr error through unchanged for the Pause and
// Resume paths that report in the shared contract.
func sharedError(perr *apperr.Error) *apperr.Error {
	return perr
}

// sharedErrorFrom converts a Pause or Resume path error to the shared apperr
// contract, passing a shared error through unchanged.
func sharedErrorFrom(err error) *apperr.Error {
	if err == nil {
		return nil
	}
	var aerr *apperr.Error
	if errors.As(err, &aerr) && aerr != nil {
		return aerr
	}
	return newInternalProblem(nil, err)
}

func newInvalidStateProblem(title, detail string, ext apperr.Extensions) *apperr.Error {
	return newProblemError(apperr.InvalidState, title, detail, ext, nil)
}

func newConflictProblem(title, detail string, ext apperr.Extensions) *apperr.Error {
	return newProblemError(apperr.Conflict, title, detail, ext, nil)
}

func newNotFoundProblem(title, detail string) *apperr.Error {
	return newProblemError(apperr.NotFound, title, detail, nil, nil)
}

func landingUnknownProblem(segmentID int64) *apperr.Error {
	detail := fmt.Sprintf(
		"the landing of segment %d may already have been pushed and its result is not known; the segment was not cancelled. Call train.sync to have the landing checked, then repeat the request. Or call train.pause first, so that it is not pushed again; its result is then known after about 45 seconds.",
		segmentID,
	)
	return newInvalidStateProblem("landing result is unknown", detail, apperr.Extensions{"landing_segment_id": segmentID})
}

func urgentLandingUnknownProblem(segmentID int64) *apperr.Error {
	detail := fmt.Sprintf(
		"the landing of segment %d may already have been pushed and its result is not known; the submission was not accepted. Call train.sync to have the landing checked, then repeat the request. To void the segment instead, call train.pause, wait about 45 seconds and call train.sync, cancel the segment, call train.resume, then submit again.",
		segmentID,
	)
	return newInvalidStateProblem("landing result is unknown", detail, apperr.Extensions{"landing_segment_id": segmentID})
}

func newCursorExpiredProblem(oldestSupported, latest int64) *apperr.Error {
	return newProblemError(
		apperr.CursorExpired,
		"cursor expired",
		"events after the requested cursor have been cleaned up",
		apperr.Extensions{
			"oldest_supported_cursor": oldestSupported,
			"latest_cursor":           latest,
		},
		nil,
	)
}

func problemFromGitHub(err error, notFoundDetail, conflictDetail string) *apperr.Error {
	if err == nil {
		return nil
	}
	var ghErr *github.Error
	if !errors.As(err, &ghErr) || ghErr == nil {
		return newProblemError(apperr.GitHubError, "GitHub request failed", "upstream request failed", nil, nil)
	}
	message := strings.TrimSpace(ghErr.Message)
	switch ghErr.Kind {
	case github.Auth:
		if message == "" {
			message = "GitHub rejected the credentials"
		}
		return newProblemError(apperr.AuthError, "GitHub authentication failed", message, nil, nil)
	case github.RateLimited:
		if message == "" {
			message = "GitHub rate limit exceeded"
		}
		var headers map[string]string
		if ghErr.RetryAfter > 0 {
			seconds := int64((ghErr.RetryAfter + time.Second - 1) / time.Second)
			headers = map[string]string{"Retry-After": strconv.FormatInt(seconds, 10)}
		}
		return newProblemError(apperr.RateLimited, "GitHub rate limited", message, nil, headers)
	case github.NotFound:
		detail := notFoundDetail
		if detail == "" {
			detail = "GitHub resource not found"
		}
		return newNotFoundProblem("", detail)
	case github.Conflict:
		detail := conflictDetail
		if detail == "" {
			detail = "GitHub reported a conflict"
		}
		return newConflictProblem("conflict", detail, nil)
	case github.BranchProtected:
		if message == "" {
			message = "target branch protection rejected the update"
		}
		return newProblemError(apperr.BranchProtected, "branch protected", message, nil, nil)
	default:
		if message == "" {
			message = "GitHub returned an error"
		}
		return newProblemError(apperr.GitHubError, "GitHub request failed", message, nil, nil)
	}
}
