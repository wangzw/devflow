// Package apperr defines devflow's single error type, unified error code table and problem documents in the urn:devflow: namespace. Configuration errors fold into Error and problem responses share one mechanism.
package apperr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"
)

// Code is a devflow error code.
type Code string

const (
	// InvalidArgument indicates a parameter is missing, malformed or out of range, or its parent and child violate the three-level hierarchy.
	InvalidArgument Code = "invalid-argument"
	// EventNotApplicable indicates the event does not apply to this kind of entry.
	EventNotApplicable Code = "event-not-applicable"
	// NoSessionKey indicates the request has no session identifier.
	NoSessionKey Code = "no-session-key"
	// NotRegistered indicates the identifier has never registered a name.
	NotRegistered Code = "not-registered"
	// TakenOver indicates the name was registered by another session and the current identifier is no longer valid.
	TakenOver Code = "taken-over"
	// NameInUse indicates the name is in use, or the new name for a rename already exists.
	NameInUse Code = "name-in-use"
	// AlreadyRegistered indicates the identifier has registered a name and cannot register under another name or reconnect to another session.
	AlreadyRegistered Code = "already-registered"
	// ProjectMismatch indicates the directory, project and name given at session registration do not match one another.
	ProjectMismatch Code = "project-mismatch"
	// UnknownProject indicates the project is not registered.
	UnknownProject Code = "unknown-project"
	// UnknownSession indicates no session has this name.
	UnknownSession Code = "unknown-session"
	// NotRecorded indicates the issue has never been recorded.
	NotRecorded Code = "not-recorded"
	// NotFound indicates no entry, event, pending item or anomaly has this id.
	NotFound Code = "not-found"
	// CommitNotFound indicates the commit exists in no clone and on no remote.
	CommitNotFound Code = "commit-not-found"
	// IssueTaken indicates the issue already corresponds to another entry.
	IssueTaken Code = "issue-taken"
	// DependencyCycle indicates the dependencies form a cycle.
	DependencyCycle Code = "dependency-cycle"
	// AlreadyResolved indicates the pending item already has another result.
	AlreadyResolved Code = "already-resolved"
	// NotDismissible indicates this kind of anomaly cannot be dismissed by giving a reason.
	NotDismissible Code = "not-dismissible"
	// ExternalUnavailable indicates the operation must read an external system and cannot reach it now.
	ExternalUnavailable Code = "external-unavailable"
	// Stopping indicates the service is stopping.
	Stopping Code = "stopping"
	// Internal indicates an internal service error and that the ledger has not changed.
	Internal Code = "internal"
	// CursorExpired indicates events after the requested cursor have been cleaned up.
	CursorExpired Code = "cursor-expired"
	// InvalidState indicates the request conflicts with the current state of the resource.
	InvalidState Code = "invalid-state"
	// Conflict indicates the request conflicts with the current state of another resource.
	Conflict Code = "conflict"
	// GitHubError indicates GitHub is unreachable or returned an error.
	GitHubError Code = "github-error"
	// Timeout indicates the operation did not finish within its limit.
	Timeout Code = "timeout"
	// AuthError indicates GitHub rejected the credentials.
	AuthError Code = "auth-error"
	// RateLimited indicates a GitHub rate limit is exhausted.
	RateLimited Code = "rate-limited"
	// BranchProtected indicates target branch protection rejected the update.
	BranchProtected Code = "branch-protected"
	// ConfigError indicates an invalid configuration value.
	ConfigError Code = "config-error"
)

const (
	// ProblemTypePrefix is the URN prefix of every devflow problem type.
	ProblemTypePrefix = "urn:devflow:"
	internalDetail    = "Internal service error; the ledger was not changed"
)

// Extensions holds problem extension members placed at the top level of a problem document.
type Extensions map[string]any

type codeInfo struct {
	status int
	title  string
}

var codeTable = map[Code]codeInfo{
	InvalidArgument:     {http.StatusBadRequest, "Bad Request"},
	EventNotApplicable:  {http.StatusBadRequest, "Bad Request"},
	NoSessionKey:        {http.StatusUnauthorized, "Unauthorized"},
	NotRegistered:       {http.StatusUnauthorized, "Unauthorized"},
	TakenOver:           {http.StatusGone, "Gone"},
	NameInUse:           {http.StatusConflict, "Conflict"},
	AlreadyRegistered:   {http.StatusConflict, "Conflict"},
	ProjectMismatch:     {http.StatusConflict, "Conflict"},
	UnknownProject:      {http.StatusNotFound, "Not Found"},
	UnknownSession:      {http.StatusNotFound, "Not Found"},
	NotRecorded:         {http.StatusNotFound, "Not Found"},
	NotFound:            {http.StatusNotFound, "Not Found"},
	CommitNotFound:      {http.StatusUnprocessableEntity, "Unprocessable Entity"},
	IssueTaken:          {http.StatusConflict, "Conflict"},
	DependencyCycle:     {http.StatusConflict, "Conflict"},
	AlreadyResolved:     {http.StatusConflict, "Conflict"},
	NotDismissible:      {http.StatusConflict, "Conflict"},
	ExternalUnavailable: {http.StatusBadGateway, "Bad Gateway"},
	Stopping:            {http.StatusServiceUnavailable, "Service Unavailable"},
	Internal:            {http.StatusInternalServerError, "Internal Server Error"},
	CursorExpired:       {http.StatusGone, "cursor expired"},
	InvalidState:        {http.StatusConflict, "invalid state"},
	Conflict:            {http.StatusConflict, "conflict"},
	GitHubError:         {http.StatusBadGateway, "GitHub request failed"},
	Timeout:             {http.StatusGatewayTimeout, "timeout"},
	AuthError:           {http.StatusBadGateway, "GitHub authentication failed"},
	RateLimited:         {http.StatusServiceUnavailable, "GitHub rate limited"},
	BranchProtected:     {http.StatusConflict, "branch protected"},
	ConfigError:         {http.StatusInternalServerError, "configuration error"},
}

// Error is the error returned to tool callers.
type Error struct {
	// Code is the error code.
	Code Code
	// Detail is the human-readable explanation shown to callers.
	Detail string
	// Cause is the reason written to the log only.
	Cause error
	// Title is the occurrence title; empty uses the code table default.
	Title string
	// Extensions are problem extension members placed at the top level of the response.
	Extensions Extensions
	// Headers are response headers written before the status line.
	Headers map[string]string

	config *configParts
}

type configParts struct {
	key   string
	value string
}

// Error formats the code, Detail and Cause as one line for logging.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Code == ConfigError && e.config != nil {
		return fmt.Sprintf("config-error: %s (%s): %s", e.config.key, e.config.value, e.Detail)
	}
	parts := []string{string(e.Code)}
	if e.Detail != "" {
		parts = append(parts, e.Detail)
	}
	if e.Cause != nil {
		parts = append(parts, e.Cause.Error())
	}
	return strings.Join(parts, ": ")
}

// Unwrap returns Cause so errors.Is and errors.As can follow the cause chain.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// New returns an error with the code and formatted Detail.
func New(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// NewConfigError returns a config-error *Error for the rejected value of key with detail as the reason.
func NewConfigError(key, value, detail string) *Error {
	return &Error{Code: ConfigError, Detail: detail, config: &configParts{key: key, value: value}}
}

// ConfigParts returns the key, value and reason of a config error built by NewConfigError; ok is false for any other error.
func (e *Error) ConfigParts() (key, value, reason string, ok bool) {
	if e == nil || e.Code != ConfigError || e.config == nil {
		return "", "", "", false
	}
	return e.config.key, e.config.value, e.Detail, true
}

// Wrap returns an error with the code, formatted Detail and cause.
func Wrap(code Code, cause error, format string, args ...any) *Error {
	return &Error{Code: code, Detail: fmt.Sprintf(format, args...), Cause: cause}
}

// CodeOf extracts the error code with errors.As from err and its wrapping chain; it returns false when err is not an *Error or the chain contains none.
func CodeOf(err error) (Code, bool) {
	e, ok := asError(err)
	if !ok {
		return "", false
	}
	return e.Code, true
}

// Status returns the HTTP status code for code; a code outside the table returns 500.
func Status(code Code) int {
	if info, ok := codeTable[code]; ok {
		return info.status
	}
	return http.StatusInternalServerError
}

// Problem converts err into a problem document. An *Error uses its Code, Detail and Cause, except that a code outside the table is answered as internal with its own Detail or the fixed internal Detail when empty; any other error is answered as internal with the fixed Detail. The response Type is urn:devflow:<code>, Status equals Status(Code), and Cause is not part of the response.
func Problem(err error) speedhttp.Problem {
	if isDirectNilError(err) {
		err = nil
	}
	if e, ok := asError(err); ok {
		code := e.Code
		if !knownCode(code) {
			code = Internal
		}
		detail := e.Detail
		if detail == "" && code == Internal {
			detail = internalDetail
		}
		title := e.Title
		if title == "" {
			title = defaultTitle(code)
		}
		cause := e.Cause
		if len(e.Extensions) > 0 || len(e.Headers) > 0 {
			cause = e
		}
		return speedhttp.Problem{
			Type:   typeOf(code),
			Status: Status(code),
			Title:  title,
			Detail: detail,
			Cause:  cause,
		}
	}
	return speedhttp.Problem{
		Type:   typeOf(Internal),
		Status: Status(Internal),
		Title:  defaultTitle(Internal),
		Detail: internalDetail,
		Cause:  err,
	}
}

// Fail writes the error response and stops the handler chain; it is only for handwritten gin handlers and middleware. It logs err with the devflow failure grading rules, because these routes do not go through an operation's returned-failure grader.
func Fail(c *gin.Context, err error) {
	logError(c.Request.Context(), err)
	speedhttp.Fail(c, Problem(err))
}

// StatusCode returns the HTTP status code for the error code, so speed can choose the response status.
func (e *Error) StatusCode() int {
	if e == nil {
		return http.StatusInternalServerError
	}
	return Status(e.Code)
}

// Problem returns the problem document for this error.
func (e *Error) Problem() speedhttp.Problem {
	if e == nil {
		return Problem(nil)
	}
	return Problem(e)
}

// Handler wraps a typed operation's handler. Ordinary errors become internal errors with their original error as the cause, and *Error values, direct or wrapped, keep their error code. Returned failures are logged by speed's FailureGrader, implemented by Responder.GradeFailure, not by Handler.
//
// A direct *Error is returned unchanged, preserving its pointer identity. Any other error is returned in an internal wrapper whose Error method keeps the full outer error text, whose Unwrap keeps the cause chain, and whose StatusCode and Problem delegate to the *Error found in the chain; an ordinary error is normalized to an internal *Error first. This lets speed answer with the devflow status and lets the grader distinguish a wrapped, joined or caused error from a direct causeless one.
//
// A panic whose value is an *Error is logged at Error with the "error" key holding the panic error text and the "stack" key holding the panic stack once, and is answered as an internal error carrying an internal already-logged marker so the grader writes no second record. Any other panic is propagated unchanged.
func Handler[In, Out any](h func(context.Context, In) (Out, error)) func(context.Context, In) (Out, error) {
	return func(ctx context.Context, in In) (out Out, err error) {
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			e, ok := r.(*Error)
			if !ok {
				panic(r)
			}
			log.FromContext(ctx).Error("request handler panicked", "error", e.Error(), "stack", string(debug.Stack()))
			var cause error
			if e != nil {
				cause = e
			}
			err = newLoggedFailure(Wrap(Internal, cause, "%s", internalDetail))
		}()
		out, err = h(ctx, in)
		if err == nil {
			return out, nil
		}
		return out, wrapReturnedError(err)
	}
}

// Responses returns one failure response for each of the nine legacy generic statuses, for operation declarations; it intentionally does not cover every status in the 29-code table (504 is omitted), the 410 response has no ProblemType and covers both taken-over and cursor-expired, and the 400 response's ProblemType is urn:devflow:invalid-argument.
func Responses() []speedhttp.Response {
	return []speedhttp.Response{
		speedhttp.ProblemResponseOf(http.StatusBadRequest, "Invalid request parameters or format", typeOf(InvalidArgument)),
		speedhttp.ProblemResponse(http.StatusUnauthorized, "Missing session identifier or unregistered identifier"),
		speedhttp.ProblemResponse(http.StatusNotFound, "The requested object does not exist"),
		speedhttp.ProblemResponse(http.StatusConflict, "The request conflicts with the current state"),
		speedhttp.ProblemResponse(http.StatusGone, "The identifier was taken over by another session, or the cursor has expired"),
		speedhttp.ProblemResponse(http.StatusUnprocessableEntity, "Commit does not exist"),
		speedhttp.ProblemResponse(http.StatusInternalServerError, "Internal service error"),
		speedhttp.ProblemResponse(http.StatusBadGateway, "External system unavailable"),
		speedhttp.ProblemResponse(http.StatusServiceUnavailable, "The service is stopping"),
	}
}

// FromType extracts the error code from "urn:devflow:<code>" and returns false for an unknown prefix or code. A reader treats a 500 response without a code as internal.
func FromType(problemType string) (Code, bool) {
	raw, ok := strings.CutPrefix(problemType, ProblemTypePrefix)
	if !ok {
		return "", false
	}
	code := Code(raw)
	if !knownCode(code) {
		return "", false
	}
	return code, true
}

// ProblemType returns the URN problem type for code.
func ProblemType(code Code) string {
	return typeOf(code)
}

// InNamespace reports whether problemType starts with the urn:devflow: prefix.
func InNamespace(problemType string) bool {
	return strings.HasPrefix(problemType, ProblemTypePrefix)
}

func typeOf(code Code) string {
	return ProblemTypePrefix + string(code)
}

func defaultTitle(code Code) string {
	if info, ok := codeTable[code]; ok {
		return info.title
	}
	return http.StatusText(Status(code))
}

func knownCode(code Code) bool {
	_, ok := codeTable[code]
	return ok
}

func isDirectNilError(err error) bool {
	e, ok := err.(*Error) //nolint:errorlint // The contract distinguishes a directly stored typed-nil *Error from wrapped errors.
	return ok && e == nil
}

func asError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) && e != nil {
		return e, true
	}
	return nil, false
}

func logError(ctx context.Context, err error) {
	if err == nil {
		return
	}
	logger := log.FromContext(ctx)
	if ctx != nil && ctx.Err() == context.Canceled && errors.Is(err, context.Canceled) {
		logger.Debug("request canceled", "error", err)
		return
	}
	e, ok := asError(err)
	if !ok || !knownCode(e.Code) || e.Code == Internal {
		logger.Error("request handling failed", "error", err)
		return
	}
	if direct, isDirect := err.(*Error); isDirect && direct == e && e.Cause == nil { //nolint:errorlint // The logging contract checks direct identity with the chain's *Error, not a wrapper.
		return
	}
	logger.Warn("request handling failed", "error", err)
}
