package train

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/problem"
)

const (
	errorCodeInvalidRequest  = "invalid-request"
	errorCodeNotFound        = "not-found"
	errorCodeCursorExpired   = "cursor-expired"
	errorCodeInvalidState    = "invalid-state"
	errorCodeConflict        = "conflict"
	errorCodeGitHubError     = "github-error"
	errorCodeTimeout         = "timeout"
	errorCodeAuthError       = "auth-error"
	errorCodeRateLimited     = "rate-limited"
	errorCodeBranchProtected = "branch-protected"
	errorCodeConfigError     = "config-error"
)

func newConfigError(key, value, detail string) *problem.ConfigError {
	return &problem.ConfigError{Key: key, Value: value, Detail: detail}
}

func newProblemError(status int, code, title, detail string, ext problem.Extensions, headers map[string]string) *problem.Error {
	return &problem.Error{
		Status:  status,
		Type:    problem.ProblemTypePrefix + code,
		Title:   title,
		Detail:  detail,
		Ext:     ext,
		Headers: headers,
	}
}

func newInvalidRequestProblem(detail string, ext problem.Extensions) *problem.Error {
	return newProblemError(http.StatusBadRequest, errorCodeInvalidRequest, "invalid request", detail, ext, nil)
}

// sharedError converts a train problem into the shared apperr contract used by
// Pause and Resume. Generic legacy titles drop so the code table supplies the
// shared title; occurrence titles, extensions and headers are preserved.
func sharedError(perr *problem.Error) *apperr.Error {
	if perr == nil {
		return nil
	}
	code := sharedErrorCode(perr)
	if code == "" {
		code = apperr.Internal
	}
	title := perr.Title
	if code == apperr.InvalidArgument && title == "invalid request" {
		title = ""
	}
	if code == apperr.NotFound && (title == "resource not found" || title == "not found") {
		title = ""
	}
	var ext apperr.Extensions
	if len(perr.Ext) > 0 {
		ext = apperr.Extensions(perr.Ext)
	}
	return &apperr.Error{
		Code:       code,
		Detail:     perr.Detail,
		Title:      title,
		Extensions: ext,
		Headers:    perr.Headers,
	}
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
	var perr *problem.Error
	if errors.As(err, &perr) && perr != nil {
		return sharedError(perr)
	}
	return sharedError(newInternalProblem(nil, err))
}

func sharedErrorCode(perr *problem.Error) apperr.Code {
	raw, ok := strings.CutPrefix(perr.Type, problem.ProblemTypePrefix)
	if !ok {
		if perr.Type == "" && perr.Status == http.StatusInternalServerError {
			return apperr.Internal
		}
		return ""
	}
	switch raw {
	case errorCodeInvalidRequest:
		return apperr.InvalidArgument
	case errorCodeNotFound:
		return apperr.NotFound
	case errorCodeCursorExpired:
		return apperr.CursorExpired
	case errorCodeInvalidState:
		return apperr.InvalidState
	case errorCodeConflict:
		return apperr.Conflict
	case errorCodeGitHubError:
		return apperr.GitHubError
	case errorCodeTimeout:
		return apperr.Timeout
	case errorCodeAuthError:
		return apperr.AuthError
	case errorCodeRateLimited:
		return apperr.RateLimited
	case errorCodeBranchProtected:
		return apperr.BranchProtected
	case errorCodeConfigError:
		return apperr.ConfigError
	default:
		return ""
	}
}

func newInvalidStateProblem(title, detail string, ext problem.Extensions) *problem.Error {
	if title == "" {
		title = "invalid state"
	}
	return newProblemError(http.StatusConflict, errorCodeInvalidState, title, detail, ext, nil)
}

func newConflictProblem(title, detail string, ext problem.Extensions) *problem.Error {
	if title == "" {
		title = "conflict"
	}
	return newProblemError(http.StatusConflict, errorCodeConflict, title, detail, ext, nil)
}

func newNotFoundProblem(title, detail string) *problem.Error {
	if title == "" {
		title = "resource not found"
	}
	return newProblemError(http.StatusNotFound, errorCodeNotFound, title, detail, nil, nil)
}

func landingUnknownProblem(segmentID int64) *problem.Error {
	detail := fmt.Sprintf(
		"the landing of segment %d may already have been pushed and its result is not known; the segment was not cancelled. Call train.sync to have the landing checked, then repeat the request. Or call train.pause first, so that it is not pushed again; its result is then known after about 45 seconds.",
		segmentID,
	)
	return newInvalidStateProblem("landing result is unknown", detail, problem.Extensions{"landing_segment_id": segmentID})
}

func urgentLandingUnknownProblem(segmentID int64) *problem.Error {
	detail := fmt.Sprintf(
		"the landing of segment %d may already have been pushed and its result is not known; the submission was not accepted. Call train.sync to have the landing checked, then repeat the request. To void the segment instead, call train.pause, wait about 45 seconds and call train.sync, cancel the segment, call train.resume, then submit again.",
		segmentID,
	)
	return newInvalidStateProblem("landing result is unknown", detail, problem.Extensions{"landing_segment_id": segmentID})
}

func newCursorExpiredProblem(oldestSupported, latest int64) *problem.Error {
	return newProblemError(
		http.StatusGone,
		errorCodeCursorExpired,
		"cursor expired",
		"events after the requested cursor have been cleaned up",
		problem.Extensions{
			"oldest_supported_cursor": oldestSupported,
			"latest_cursor":           latest,
		},
		nil,
	)
}

func problemFromGitHub(err error, notFoundDetail, conflictDetail string) *problem.Error {
	if err == nil {
		return nil
	}
	var ghErr *github.Error
	if !errors.As(err, &ghErr) || ghErr == nil {
		return newProblemError(http.StatusBadGateway, errorCodeGitHubError, "GitHub request failed", "upstream request failed", nil, nil)
	}
	message := strings.TrimSpace(ghErr.Message)
	switch ghErr.Kind {
	case github.Auth:
		if message == "" {
			message = "GitHub rejected the credentials"
		}
		return newProblemError(http.StatusBadGateway, errorCodeAuthError, "GitHub authentication failed", message, nil, nil)
	case github.RateLimited:
		if message == "" {
			message = "GitHub rate limit exceeded"
		}
		var headers map[string]string
		if ghErr.RetryAfter > 0 {
			seconds := int64((ghErr.RetryAfter + time.Second - 1) / time.Second)
			headers = map[string]string{"Retry-After": strconv.FormatInt(seconds, 10)}
		}
		return newProblemError(http.StatusServiceUnavailable, errorCodeRateLimited, "GitHub rate limited", message, nil, headers)
	case github.NotFound:
		detail := notFoundDetail
		if detail == "" {
			detail = "GitHub resource not found"
		}
		return newNotFoundProblem("not found", detail)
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
		return newProblemError(http.StatusConflict, errorCodeBranchProtected, "branch protected", message, nil, nil)
	default:
		if message == "" {
			message = "GitHub returned an error"
		}
		return newProblemError(http.StatusBadGateway, errorCodeGitHubError, "GitHub request failed", message, nil, nil)
	}
}
