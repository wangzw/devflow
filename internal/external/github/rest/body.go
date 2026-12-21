package rest

import (
	"errors"
	"fmt"
	"io"
	"net/http"
)

// responseBodyLimitError preserves the classified overflow error while letting
// internal callers recognize an overflow even after downstream handling.
type responseBodyLimitError struct {
	apiErr *Error
}

func (e *responseBodyLimitError) Error() string {
	return e.apiErr.Error()
}

func (e *responseBodyLimitError) Unwrap() error {
	return e.apiErr
}

func responseBodyTooLarge(err error) *Error {
	var limitErr *responseBodyLimitError
	if errors.As(err, &limitErr) && limitErr != nil {
		return limitErr.apiErr
	}
	return nil
}

func responseBodyLimitMessage(requestPath string, limit int64) string {
	if requestPath != "" {
		return fmt.Sprintf("GitHub response body for %s is too large (limit %d bytes)", requestPath, limit)
	}
	return fmt.Sprintf("GitHub response body is too large (limit %d bytes)", limit)
}

func readBoundedResponseBody(resp *http.Response, limit int64, requestPath string) ([]byte, error) {
	if resp == nil || resp.Body == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = MaxResponseBodyBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	_ = resp.Body.Close()
	if err != nil {
		return body, err
	}
	if int64(len(body)) > limit {
		return nil, newResponseBodyLimitError(resp.StatusCode, requestPath, limit)
	}
	return body, nil
}

func drainBoundedResponseBody(resp *http.Response, limit int64, requestPath string) error {
	if resp == nil || resp.Body == nil {
		return nil
	}
	if limit <= 0 {
		limit = MaxResponseBodyBytes
	}
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, limit+1))
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	if n > limit {
		return newResponseBodyLimitError(resp.StatusCode, requestPath, limit)
	}
	return nil
}

func newResponseBodyLimitError(status int, requestPath string, limit int64) error {
	return &responseBodyLimitError{
		apiErr: &Error{
			Kind:    GitHub,
			Status:  status,
			Message: responseBodyLimitMessage(requestPath, limit),
		},
	}
}
