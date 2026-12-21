package observe

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	observeHeaderSchema       = "X-Devflow-Observe-Schema"
	observeHeaderCursor       = "X-Devflow-Observe-Cursor"
	observeHeaderCacheControl = "Cache-Control"
	observeHeaderETag         = "ETag"

	observeCacheControlValue = "no-store"

	observeJSONMediaType    = "application/json; charset=utf-8"
	observeMetricsMediaType = "text/plain; version=0.0.4; charset=utf-8"
	observeAcceptMediaType  = "application/vnd.devflow.observe+json"
)

const (
	reportMaxSinceAge  = 30 * 24 * time.Hour
	maxWaitSeconds     = 30
	reportSinceAllowed = "RFC3339 timestamp within the last 30 days and not in the future"
)

var (
	causeQueryPattern      = regexp.MustCompile(`\?[^\s"'<>]*`)
	causeUserInfoPattern   = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s@]+@`)
	causeCredentialPattern = regexp.MustCompile(`(?i)\b(token|access_token|api_key|apikey|x-api-key|password|passwd|secret|authorization)\s*[=:]\s*(?:(?:Bearer|Basic)\s+)?("[^"]*"|[^\s,;]+)`)
	causeBearerPattern     = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
)

type statusCoder interface {
	StatusCode() int
}

type problemSource interface {
	Problem() speedhttp.Problem
}

func negotiateObserveAccept(accept string) *apperr.Error {
	accept = strings.TrimSpace(accept)
	if accept == "" {
		return nil
	}
	sawObserve := false
	for _, item := range splitQuotedList(accept) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		mediaType, params, err := mime.ParseMediaType(item)
		if err != nil {
			base := item
			if index := strings.IndexByte(base, ';'); index >= 0 {
				base = base[:index]
			}
			if strings.EqualFold(strings.TrimSpace(base), observeAcceptMediaType) {
				sawObserve = true
			}
			continue
		}
		if !strings.EqualFold(mediaType, observeAcceptMediaType) {
			continue
		}
		if quality, hasQuality := params["q"]; hasQuality {
			if parsed, parseErr := strconv.ParseFloat(quality, 64); parseErr == nil && parsed <= 0 {
				continue
			}
		}
		sawObserve = true
		version, hasVersion := params["version"]
		if !hasVersion || version == "1" {
			return nil
		}
	}
	if sawObserve {
		return errInvalidArgument("unsupported observe API version")
	}
	return nil
}

func errInvalidArgument(format string, args ...any) *apperr.Error {
	return apperr.New(apperr.InvalidArgument, format, args...)
}

func errUnknownProject(format string, args ...any) *apperr.Error {
	return apperr.New(apperr.UnknownProject, format, args...)
}

func errNotFound(format string, args ...any) *apperr.Error {
	return apperr.New(apperr.NotFound, format, args...)
}

func errExternalUnavailable(format string, args ...any) *apperr.Error {
	return apperr.New(apperr.ExternalUnavailable, format, args...)
}

func errStopping(format string, args ...any) *apperr.Error {
	return apperr.New(apperr.Stopping, format, args...)
}

func errInternal(cause error) *apperr.Error {
	text := causeText(cause)
	if text == "" {
		return &apperr.Error{Code: apperr.Internal}
	}
	return apperr.Wrap(apperr.Internal, errors.New(text), "")
}

func mapObserveError(err error) *apperr.Error {
	if err == nil {
		return nil
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr != nil {
		if isCatalogCode(appErr.Code) {
			return &apperr.Error{
				Code:   appErr.Code,
				Detail: causeText(errors.New(appErr.Detail)),
			}
		}
		return &apperr.Error{Code: apperr.Internal}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &apperr.Error{Code: apperr.ExternalUnavailable, Detail: "request timed out"}
	}
	if errors.Is(err, context.Canceled) {
		return &apperr.Error{Code: apperr.ExternalUnavailable, Detail: "request canceled"}
	}
	if hasConfigErrorText(err) {
		return &apperr.Error{
			Code:   apperr.ConfigError,
			Detail: causeText(err),
		}
	}
	var wireProblem speedhttp.Problem
	hasProblem := false
	var source problemSource
	if errors.As(err, &source) && source != nil {
		wireProblem = source.Problem()
		hasProblem = true
	}
	status := 0
	if hasProblem && wireProblem.Status > 0 {
		status = wireProblem.Status
	}
	if status == 0 {
		var coder statusCoder
		if errors.As(err, &coder) && coder != nil {
			status = coder.StatusCode()
		}
	}
	detail := ""
	if hasProblem {
		detail = wireProblem.Detail
	}
	if detail == "" {
		detail = err.Error()
	}
	if code, ok := legacyErrorCode(wireProblem.Type, hasProblem); ok {
		return &apperr.Error{Code: code, Detail: causeText(errors.New(detail))}
	}
	if status == http.StatusInternalServerError && isTrainingStopping(detail, err) {
		safe := causeText(errors.New(detail))
		if safe == "" {
			safe = "train is stopping"
		}
		return &apperr.Error{Code: apperr.Stopping, Detail: safe}
	}
	code := statusErrorCode(status)
	if code == apperr.Internal {
		return &apperr.Error{Code: apperr.Internal}
	}
	return &apperr.Error{Code: code, Detail: causeText(errors.New(detail))}
}

func mapResolveError(err error) *apperr.Error {
	mapped := mapObserveError(err)
	if mapped == nil {
		return nil
	}
	if mapped.Code == apperr.NotFound || mapped.Code == apperr.UnknownProject {
		return &apperr.Error{Code: apperr.UnknownProject, Detail: mapped.Detail, Cause: mapped.Cause}
	}
	return mapped
}

func mapReadError(err error) *apperr.Error {
	return mapObserveError(err)
}

func mapCallError(ctx context.Context, err error, mapper func(error) *apperr.Error) *apperr.Error {
	if err == nil {
		return nil
	}
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil &&
			(errors.Is(ctxErr, context.Canceled) || errors.Is(ctxErr, context.DeadlineExceeded)) {
			if errors.Is(err, ctxErr) {
				if code, ok := apperr.CodeOf(err); !ok || !isCatalogCode(code) || code == apperr.Internal {
					return mapObserveError(ctxErr)
				}
			} else {
				mapped := mapObserveError(err)
				if mapped.Code == apperr.Internal {
					return mapObserveError(ctxErr)
				}
			}
		}
	}
	return mapper(err)
}

func statusErrorCode(status int) apperr.Code {
	switch status {
	case http.StatusBadRequest:
		return apperr.InvalidArgument
	case http.StatusNotFound:
		return apperr.NotFound
	case http.StatusConflict:
		return apperr.InvalidState
	case http.StatusGone:
		return apperr.InvalidArgument
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return apperr.ExternalUnavailable
	case http.StatusServiceUnavailable:
		return apperr.Stopping
	default:
		return apperr.Internal
	}
}

func legacyErrorCode(problemType string, hasProblem bool) (apperr.Code, bool) {
	if !hasProblem {
		return "", false
	}
	suffix := problemType
	if index := strings.LastIndex(suffix, ":"); index >= 0 {
		suffix = suffix[index+1:]
	}
	switch suffix {
	case "dependency-unavailable":
		return apperr.ExternalUnavailable, true
	case "invalid-request":
		return apperr.InvalidArgument, true
	case "not-found":
		return apperr.NotFound, true
	case "unknown-project":
		return apperr.UnknownProject, true
	case "stopping":
		return apperr.Stopping, true
	case "config-error":
		return apperr.ConfigError, true
	case "cursor-expired":
		return apperr.InvalidArgument, true
	case "invalid-state":
		return apperr.InvalidState, true
	case "conflict":
		return apperr.Conflict, true
	case "github-error":
		return apperr.GitHubError, true
	case "timeout":
		return apperr.ExternalUnavailable, true
	case "auth-error":
		return apperr.AuthError, true
	case "rate-limited":
		return apperr.RateLimited, true
	case "branch-protected":
		return apperr.BranchProtected, true
	default:
		return "", false
	}
}

func isCatalogCode(code apperr.Code) bool {
	switch code {
	case apperr.InvalidArgument, apperr.EventNotApplicable, apperr.NoSessionKey, apperr.NotRegistered,
		apperr.TakenOver, apperr.NameInUse, apperr.AlreadyRegistered, apperr.ProjectMismatch,
		apperr.UnknownProject, apperr.UnknownSession, apperr.NotRecorded, apperr.NotFound,
		apperr.CommitNotFound, apperr.IssueTaken, apperr.DependencyCycle, apperr.AlreadyResolved,
		apperr.NotDismissible, apperr.ExternalUnavailable, apperr.Stopping, apperr.Internal,
		apperr.CursorExpired, apperr.InvalidState, apperr.Conflict, apperr.GitHubError,
		apperr.Timeout, apperr.AuthError, apperr.RateLimited, apperr.BranchProtected,
		apperr.ConfigError:
		return true
	default:
		return false
	}
}

func isTrainingStopping(detail string, err error) bool {
	if strings.Contains(strings.ToLower(detail), "train is stopping") {
		return true
	}
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "train is stopping")
}

func hasConfigErrorText(err error) bool {
	for current := err; current != nil; current = errors.Unwrap(current) {
		if strings.HasPrefix(strings.TrimSpace(current.Error()), "config-error:") {
			return true
		}
	}
	return false
}

func sanitizedValue(value string) string {
	return causeText(errors.New(value))
}

func causeText(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	message = causeUserInfoPattern.ReplaceAllString(message, "$1")
	message = causeQueryPattern.ReplaceAllString(message, "")
	message = causeBearerPattern.ReplaceAllString(message, "Bearer [redacted]")
	message = causeCredentialPattern.ReplaceAllString(message, "$1=[redacted]")
	return strings.Join(strings.Fields(message), " ")
}

func observeCommonHeaderValues() []speedhttp.HeaderValue {
	return []speedhttp.HeaderValue{
		{Name: observeHeaderSchema, Value: observeSchema},
		{Name: observeHeaderCacheControl, Value: observeCacheControlValue},
	}
}

func observeHeaderValues(etag string, cursor *int64) []speedhttp.HeaderValue {
	values := observeCommonHeaderValues()
	if etag != "" {
		values = append(values, speedhttp.HeaderValue{Name: observeHeaderETag, Value: etag})
	}
	if cursor != nil {
		values = append(values, speedhttp.HeaderValue{
			Name:  observeHeaderCursor,
			Value: strconv.FormatInt(*cursor, 10),
		})
	}
	return values
}

func withObserveSuccessHeaders(reply speedhttp.Reply) speedhttp.Reply {
	return speedhttp.WithHeaders(reply, observeCommonHeaderValues()...)
}

func withObserveCursor(reply speedhttp.Reply, cursor int64) speedhttp.Reply {
	return speedhttp.WithHeaders(reply, speedhttp.HeaderValue{
		Name:  observeHeaderCursor,
		Value: strconv.FormatInt(cursor, 10),
	})
}

func withObserveETag(reply speedhttp.Reply, etag string) speedhttp.Reply {
	return speedhttp.WithHeaders(reply, speedhttp.HeaderValue{
		Name:  observeHeaderETag,
		Value: etag,
	})
}

func withObserveTrainHeaders(reply speedhttp.Reply, etag string, cursor int64) speedhttp.Reply {
	return speedhttp.WithHeaders(reply,
		speedhttp.HeaderValue{Name: observeHeaderETag, Value: etag},
		speedhttp.HeaderValue{Name: observeHeaderCursor, Value: strconv.FormatInt(cursor, 10)},
	)
}

func etagMatches(ifNoneMatch, etag string) bool {
	if strings.TrimSpace(ifNoneMatch) == "" {
		return false
	}
	etag = stripWeakETag(strings.TrimSpace(etag))
	for _, candidate := range splitQuotedList(ifNoneMatch) {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" {
			return true
		}
		if stripWeakETag(candidate) == etag {
			return true
		}
	}
	return false
}

func stripWeakETag(value string) string {
	if strings.HasPrefix(value, "W/") || strings.HasPrefix(value, "w/") {
		return strings.TrimSpace(value[2:])
	}
	return value
}

func splitQuotedList(value string) []string {
	var parts []string
	start := 0
	inQuotes := false
	escaped := false
	for index := 0; index < len(value); index++ {
		char := value[index]
		if escaped {
			escaped = false
			continue
		}
		if inQuotes {
			switch char {
			case '\\':
				escaped = true
			case '"':
				inQuotes = false
			}
			continue
		}
		switch char {
		case '"':
			inQuotes = true
		case ',':
			parts = append(parts, value[start:index])
			start = index + 1
		}
	}
	return append(parts, value[start:])
}

func decodeTargetPath(raw string) string {
	return strings.ReplaceAll(raw, "~", "/")
}

func parseCursor(raw string, latest int64) (int64, bool, *apperr.Error) {
	if raw == "" {
		return latest, false, nil
	}
	cursor, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || cursor < 0 {
		return 0, true, errInvalidArgument("cursor must be a non-negative integer")
	}
	if cursor > latest {
		return 0, true, errInvalidArgument("cursor is greater than the latest cursor %d", latest)
	}
	return cursor, true, nil
}

func parseWait(raw string) (int, *apperr.Error) {
	if raw == "" {
		return 0, nil
	}
	wait, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || wait < 0 || wait > maxWaitSeconds {
		return 0, errInvalidArgument("wait must be an integer from 0 to 30")
	}
	return int(wait), nil
}

func resolveSince(raw string, now time.Time, window time.Duration) (time.Time, *apperr.Error) {
	if raw == "" {
		return now.Add(-window), nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, errInvalidArgument("since must be a %s", reportSinceAllowed)
	}
	if parsed.Before(now.Add(-reportMaxSinceAge)) || parsed.After(now) {
		return time.Time{}, errInvalidArgument("since is outside the allowed window: since must be a %s", reportSinceAllowed)
	}
	return parsed, nil
}
