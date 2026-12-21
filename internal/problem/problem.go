package problem

import (
	"errors"
	"fmt"
	"net/http"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

// Extensions holds problem extension members placed at the top level of a problem document.
type Extensions map[string]any

// Error is an operation failure written as an RFC 9457 problem document.
type Error struct {
	// Status is the HTTP status code the response is written with.
	Status int
	// Type is the problem type URN.
	Type string
	// Title is a short summary of the problem kind.
	Title string
	// Detail explains this occurrence.
	Detail string
	// Ext holds extension members written at the top level of the problem body.
	Ext Extensions
	// Headers are response headers written before the status line.
	Headers map[string]string
}

// Error returns Detail when present, otherwise the standard status text for Status.
func (e *Error) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	return http.StatusText(e.Status)
}

// StatusCode returns the HTTP status code of the problem.
func (e *Error) StatusCode() int { return e.Status }

// Problem returns the speed problem document for e with e as its Cause.
func (e *Error) Problem() speedhttp.Problem {
	return speedhttp.Problem{
		Status: e.Status,
		Type:   e.Type,
		Title:  e.Title,
		Detail: e.Detail,
		Cause:  e,
	}
}

// ExtensionsOf returns the extension map of the *Error or *apperr.Error in p.Cause, or nil.
func ExtensionsOf(p speedhttp.Problem) Extensions {
	ext, _ := metadataOf(p)
	return ext
}

// Headers returns the response headers of the *Error or *apperr.Error in p.Cause, or nil.
func Headers(p speedhttp.Problem) map[string]string {
	_, headers := metadataOf(p)
	return headers
}

func metadataOf(p speedhttp.Problem) (Extensions, map[string]string) {
	if p.Cause == nil {
		return nil, nil
	}
	var appErr *apperr.Error
	if errors.As(p.Cause, &appErr) && appErr != nil && (len(appErr.Extensions) > 0 || len(appErr.Headers) > 0) {
		return Extensions(appErr.Extensions), appErr.Headers
	}
	var problemErr *Error
	if errors.As(p.Cause, &problemErr) && problemErr != nil {
		return problemErr.Ext, problemErr.Headers
	}
	return nil, nil
}

// ConfigError reports an invalid configuration value with its key path and detail.
type ConfigError struct {
	// Key is the configuration key path.
	Key string
	// Value is the rejected value.
	Value string
	// Detail explains why the value is invalid.
	Detail string
}

// Error renders the configuration error as config-error: <key> (<value>): <detail>.
func (e *ConfigError) Error() string {
	return fmt.Sprintf("config-error: %s (%s): %s", e.Key, e.Value, e.Detail)
}

// ProblemTypePrefix is the URN prefix carried by merge-train problem types.
const ProblemTypePrefix = "urn:merge-train:"
