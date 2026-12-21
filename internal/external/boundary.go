package external

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external/github"
)

const (
	githubUnavailablePrefix = "GitHub is temporarily unavailable"
	githubNotFoundPrefix    = "the requested content does not exist on GitHub"
	githubLoginProblem      = "GitHub login problem"

	githubCallerEndedReadPrefix       = "caller ended while reading "
	githubCallerEndedCredentialPrefix = "caller ended before GitHub login credentials were obtained"
)

func isGitHubCallerEnded(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(err, cause) {
			return true
		}
		if errors.Is(err, ctx.Err()) {
			return true
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := err.Error()
	return strings.HasPrefix(msg, githubCallerEndedReadPrefix) ||
		strings.HasPrefix(msg, githubCallerEndedCredentialPrefix)
}

func redactedGitHubPath(path string) string {
	if path == "" {
		return "/"
	}
	if parsed, err := url.Parse(path); err == nil {
		if escaped := parsed.EscapedPath(); escaped != "" {
			return escaped
		}
	}
	if index := strings.IndexAny(path, "?#"); index >= 0 {
		path = path[:index]
	}
	if path == "" {
		return "/"
	}
	return path
}

func sanitizeGitHubBoundaryMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" || !strings.Contains(message, "?") {
		return message
	}
	const urlTerminators = " \t\r\n\"'<>()"
	var out strings.Builder
	for i := 0; i < len(message); {
		start := strings.HasPrefix(message[i:], "http://") || strings.HasPrefix(message[i:], "https://")
		if !start && message[i] == '/' && (i == 0 || strings.ContainsRune(urlTerminators, rune(message[i-1]))) {
			start = true
		}
		if !start {
			out.WriteByte(message[i])
			i++
			continue
		}
		end := i
		for end < len(message) && !strings.ContainsRune(urlTerminators, rune(message[end])) {
			end++
		}
		token := message[i:end]
		if parsed, err := url.Parse(token); err == nil && (parsed.RawQuery != "" || parsed.ForceQuery) {
			parsed.RawQuery = ""
			parsed.ForceQuery = false
			token = parsed.String()
		}
		out.WriteString(token)
		i = end
	}
	return out.String()
}

func githubBoundaryMessage(restErr *github.Error) string {
	if restErr == nil {
		return ""
	}
	return sanitizeGitHubBoundaryMessage(restErr.Message)
}

type githubSanitizedCause struct {
	original error
	text     string
}

func (e *githubSanitizedCause) Error() string {
	return e.text
}

func (e *githubSanitizedCause) Unwrap() error {
	return e.original
}

func githubSafeCause(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	sanitized := sanitizeGitHubBoundaryMessage(text)
	if sanitized == text {
		return err
	}
	return &githubSanitizedCause{original: err, text: sanitized}
}

func describeGitHubResponse(path string, status int, message string) string {
	text := fmt.Sprintf("reading %s returned HTTP %d", path, status)
	if message = sanitizeGitHubBoundaryMessage(message); message != "" {
		return text + ": " + message
	}
	return text
}

func githubAuthDetail(restErr *github.Error, path string) string {
	msg := githubBoundaryMessage(restErr)
	switch {
	case strings.HasPrefix(msg, githubLoginProblem):
		return msg
	case strings.HasPrefix(msg, "GitHub login has expired; no more requests will be sent before reading "):
		return githubLoginProblem + ": " + msg
	case restErr.Status == http.StatusUnauthorized:
		return githubLoginProblem + ": GitHub login expired, " + describeGitHubResponse(path, restErr.Status, msg)
	case restErr.Status == http.StatusForbidden:
		return githubLoginProblem + ": permission denied, " + describeGitHubResponse(path, restErr.Status, msg)
	case msg != "":
		return githubLoginProblem + ": " + msg
	default:
		return githubLoginProblem
	}
}

func githubCredentialDetail(restErr *github.Error) string {
	msg := githubBoundaryMessage(restErr)
	switch {
	case strings.HasPrefix(msg, githubLoginProblem):
		return msg
	case msg != "":
		return githubLoginProblem + ": " + msg
	default:
		return githubLoginProblem
	}
}

func githubAuthenticateDetail(err error) string {
	var restErr *github.Error
	if errors.As(err, &restErr) && restErr != nil {
		if restErr.Kind == github.Auth {
			return githubCredentialDetail(restErr)
		}
		return githubErrorDetail(restErr, "", time.Time{})
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr != nil && appErr.Detail != "" {
		return appErr.Detail
	}
	return err.Error()
}

func githubRateLimitText(restErr *github.Error, now time.Time) string {
	until := restErr.ResetAt
	if restErr.RetryAfter > 0 {
		if now.IsZero() {
			now = time.Now()
		}
		until = now.Add(restErr.RetryAfter)
	}
	local := clock.Local(until).Format(time.RFC3339)
	msg := githubBoundaryMessage(restErr)
	switch {
	case restErr.Status != 0 && msg != "":
		return fmt.Sprintf("GitHub rate limited (HTTP %d): %s, expected to recover at %s", restErr.Status, msg, local)
	case msg != "":
		return fmt.Sprintf("GitHub rate limited: %s, expected to recover at %s", msg, local)
	case restErr.Status != 0:
		return fmt.Sprintf("GitHub rate limited (HTTP %d), expected to recover at %s", restErr.Status, local)
	default:
		return fmt.Sprintf("GitHub rate limited, expected to recover at %s", local)
	}
}

func githubGitHubFailureDetail(restErr *github.Error, path string) string {
	msg := githubBoundaryMessage(restErr)
	switch {
	case msg == "GitHub request timed out":
		return fmt.Sprintf("%s: reading %s timed out (%s)", githubUnavailablePrefix, path, github.DefaultRequestTimeout)
	case strings.HasPrefix(msg, "GitHub response body for "):
		return githubUnavailablePrefix + ": " + strings.TrimPrefix(msg, "GitHub ")
	case strings.HasPrefix(msg, "GitHub response body is too large"):
		return githubUnavailablePrefix + ": " + strings.TrimPrefix(msg, "GitHub ")
	case strings.HasPrefix(msg, "reading response body for ") && restErr.Status != 0:
		if before, after, ok := strings.Cut(msg, " failed: "); ok {
			return fmt.Sprintf("%s: %s failed (HTTP %d): %s", githubUnavailablePrefix, before, restErr.Status, after)
		}
		return githubUnavailablePrefix + ": " + msg
	case strings.HasPrefix(msg, "reading "):
		return githubUnavailablePrefix + ": " + msg
	case restErr.Status != 0:
		return githubUnavailablePrefix + ": " + describeGitHubResponse(path, restErr.Status, msg)
	case msg != "":
		return fmt.Sprintf("%s: reading %s failed: %s", githubUnavailablePrefix, path, msg)
	default:
		return fmt.Sprintf("%s: reading %s failed", githubUnavailablePrefix, path)
	}
}

func githubErrorDetail(restErr *github.Error, path string, now time.Time) string {
	switch {
	case restErr.Kind == github.Auth:
		return githubAuthDetail(restErr, path)
	case restErr.Kind == github.RateLimited:
		return fmt.Sprintf("reading %s failed: %s", path, githubRateLimitText(restErr, now))
	case restErr.Kind == github.NotFound || restErr.Status == http.StatusConflict ||
		restErr.Status == http.StatusGone || restErr.Status == http.StatusNotFound:
		return githubNotFoundPrefix + ": " + describeGitHubResponse(path, restErr.Status, restErr.Message)
	case restErr.Kind == github.Conflict || restErr.Kind == github.BranchProtected:
		return githubUnavailablePrefix + ": " + describeGitHubResponse(path, restErr.Status, restErr.Message)
	default:
		return githubGitHubFailureDetail(restErr, path)
	}
}

func githubBoundaryError(ctx context.Context, err error, path string, now time.Time) error {
	if err == nil {
		return nil
	}
	if isGitHubCallerEnded(ctx, err) {
		return err
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr != nil {
		return err
	}
	path = redactedGitHubPath(path)
	var restErr *github.Error
	if errors.As(err, &restErr) && restErr != nil {
		return apperr.Wrap(apperr.ExternalUnavailable, githubSafeCause(err), "%s", githubErrorDetail(restErr, path, now))
	}
	return apperr.Wrap(apperr.Internal, githubSafeCause(err), "reading %s failed: %v", path, restErrText(err))
}

func githubCredentialBoundaryError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if isGitHubCallerEnded(ctx, err) {
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		cause := context.Cause(ctx)
		if cause == nil {
			cause = ctx.Err()
		}
		return fmt.Errorf("%s: %w", githubCallerEndedCredentialPrefix, cause)
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr != nil {
		return err
	}
	var restErr *github.Error
	if errors.As(err, &restErr) && restErr != nil {
		return apperr.Wrap(apperr.AuthError, githubSafeCause(err), "%s", githubCredentialDetail(restErr))
	}
	return apperr.Wrap(apperr.AuthError, githubSafeCause(err), "%s: GitHub token unavailable", githubLoginProblem)
}

func githubAuthenticateError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if isGitHubCallerEnded(ctx, err) {
		return err
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr != nil {
		return err
	}
	return apperr.Wrap(apperr.ExternalUnavailable, githubSafeCause(err), "%s", githubAuthenticateDetail(err))
}

func restErrText(err error) string {
	if err == nil {
		return ""
	}
	return sanitizeGitHubBoundaryMessage(err.Error())
}
