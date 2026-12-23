package apperr

import (
	"context"
	"errors"
	"log/slog"
	nethttp "net/http"

	speedhttp "github.com/vislake/speed/pkg/http"
)

// GradeFailure grades the log record speed writes for a failure an operation handler returned, implementing speed's failure grader with devflow's error rules.
func (Responder) GradeFailure(ctx context.Context, f speedhttp.ReturnedFailure) (slog.Level, bool) {
	if failureLogged(f.Err) {
		return 0, false
	}
	if ctx != nil && ctx.Err() == context.Canceled && errors.Is(f.Err, context.Canceled) {
		return slog.LevelDebug, true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e, ok := asError(f.Err)
	if !ok {
		return speedhttp.DefaultFailureGrade(ctx, f)
	}
	if !knownCode(e.Code) || e.Code == Internal {
		return slog.LevelError, true
	}
	if direct, isDirect := f.Err.(*Error); isDirect && direct == e && e.Cause == nil { //nolint:errorlint // The grading contract checks direct identity with the chain's *Error, not a wrapper.
		return 0, false
	}
	return slog.LevelWarn, true
}

// failureError keeps the outer error text and cause chain while answering with the status and problem of the *Error found in that chain.
type failureError struct {
	text   error
	chain  error
	target *Error
}

func (e *failureError) Error() string {
	if e == nil || e.text == nil {
		return "<nil>"
	}
	return e.text.Error()
}

func (e *failureError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.chain
}

func (e *failureError) StatusCode() int {
	if e == nil {
		return nethttp.StatusInternalServerError
	}
	return e.target.StatusCode()
}

func (e *failureError) Problem() speedhttp.Problem {
	if e == nil {
		return Problem(nil)
	}
	return e.target.Problem()
}

// wrapReturnedError preserves a direct *Error pointer and returns an internal wrapper for every other error.
func wrapReturnedError(err error) error {
	if e, ok := asError(err); ok {
		if direct, isDirect := err.(*Error); isDirect && direct == e { //nolint:errorlint // Direct identity is part of the Handler contract.
			return err
		}
		return &failureError{text: err, chain: err, target: e}
	}
	cause := err
	if isDirectNilError(err) {
		cause = nil
	}
	normalized := Wrap(Internal, cause, "%s", internalDetail)
	return &failureError{text: err, chain: normalized, target: normalized}
}

// loggedFailure marks the internal error returned after Handler logged an *Error panic.
type loggedFailure interface {
	failureLogged()
}

type loggedFailureError struct {
	*failureError
}

func (*loggedFailureError) failureLogged() {}

func newLoggedFailure(e *Error) error {
	return &loggedFailureError{failureError: &failureError{text: e, chain: e, target: e}}
}

func failureLogged(err error) bool {
	var marker loggedFailure
	return errors.As(err, &marker)
}
