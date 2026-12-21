package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

type bodyLimitCountingBody struct {
	reader *bytes.Reader
	read   int64
	closed bool
}

func (b *bodyLimitCountingBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	b.read += int64(n)
	return n, err
}

func (b *bodyLimitCountingBody) Close() error {
	b.closed = true
	return nil
}

func newBodyLimitView(t *testing.T, limit int64, rt http.RoundTripper) (*factory, *clientView) {
	t.Helper()
	clock := newPipeTestClock()
	after := newPipeTestAfter(clock)
	f, err := New(Config{
		Owner:                "owner",
		Repo:                 "repo",
		BaseURL:              "https://api.github.com",
		Token:                "secret-token",
		HTTPClient:           &http.Client{Transport: rt},
		Now:                  clock.Now,
		After:                after.After,
		maxResponseBodyBytes: limit,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	fac, ok := f.(*factory)
	if !ok {
		t.Fatalf("New() returned %T, want *factory", f)
	}
	view, ok := fac.View("main").(*clientView)
	if !ok {
		t.Fatalf("View() returned %T, want *clientView", fac.View("main"))
	}
	return fac, view
}

func requireBodyLimitError(t *testing.T, err error, wantStatus int, limit int64) *Error {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want response body limit error")
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr == nil {
		t.Fatalf("error = %v (%T), want *Error", err, err)
	}
	if apiErr.Kind != GitHub {
		t.Fatalf("error kind = %q, want %q", apiErr.Kind, GitHub)
	}
	if apiErr.Status != wantStatus {
		t.Fatalf("error status = %d, want %d", apiErr.Status, wantStatus)
	}
	for _, want := range []string{"too large", fmt.Sprintf("limit %d bytes", limit)} {
		if !strings.Contains(apiErr.Message, want) {
			t.Fatalf("error message = %q, want %q", apiErr.Message, want)
		}
	}
	return apiErr
}

// TestResponseBodyLimitDefault checks the production default remains 64 MiB.
func TestResponseBodyLimitDefault(t *testing.T) {
	if MaxResponseBodyBytes != int64(64<<20) {
		t.Fatalf("MaxResponseBodyBytes = %d, want %d", MaxResponseBodyBytes, int64(64<<20))
	}
	f, err := New(Config{Owner: "owner", Repo: "repo", Token: "tok"})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	fac, ok := f.(*factory)
	if !ok {
		t.Fatalf("New() returned %T, want *factory", f)
	}
	if fac.maxResponseBodyBytes != MaxResponseBodyBytes {
		t.Fatalf("factory maxResponseBodyBytes = %d, want %d", fac.maxResponseBodyBytes, MaxResponseBodyBytes)
	}
}

// TestResponseBodyLimitExactAndOverflow checks a body at exactly the limit
// succeeds and one byte over fails with a classified limit error.
func TestResponseBodyLimitExactAndOverflow(t *testing.T) {
	const body = `{"object":{"sha":"deadbeef"}}`
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}

	t.Run("exact limit", func(t *testing.T) {
		h := newPipeTestHarness(t, handler, func(cfg *Config) {
			cfg.maxResponseBodyBytes = int64(len(body))
		})
		sha, err := h.view.BranchHead(context.Background(), "main")
		if err != nil {
			t.Fatalf("BranchHead() error = %v, want nil", err)
		}
		if sha != "deadbeef" {
			t.Fatalf("BranchHead() sha = %q, want deadbeef", sha)
		}
	})

	t.Run("limit plus one", func(t *testing.T) {
		limit := int64(len(body) - 1)
		h := newPipeTestHarness(t, handler, func(cfg *Config) {
			cfg.maxResponseBodyBytes = limit
		})
		_, err := h.view.BranchHead(context.Background(), "main")
		requireBodyLimitError(t, err, http.StatusOK, limit)
		if strings.Contains(err.Error(), "deadbeef") {
			t.Fatalf("error %q contains response body content", err)
		}
	})
}

// TestResponseBodyLimitReadErrorBody checks an oversized error body is reported
// with its status and limit without leaking body content.
func TestResponseBodyLimitReadErrorBody(t *testing.T) {
	const (
		limit  = int64(32)
		secret = "response-body-secret"
	)
	var requests atomic.Int32
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, secret+strings.Repeat("x", 4*1024))
	}, func(cfg *Config) {
		cfg.maxResponseBodyBytes = limit
	})
	_, err := h.view.BranchHead(context.Background(), "main")
	requireBodyLimitError(t, err, http.StatusInternalServerError, limit)
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), strings.Repeat("x", 8)) {
		t.Fatalf("error %q leaks response body", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}

// TestResponseBodyLimitWriteSuccessAndErrorBody checks write success and error
// bodies share the bounded reader.
func TestResponseBodyLimitWriteSuccessAndErrorBody(t *testing.T) {
	const (
		limit  = int64(48)
		secret = "write-body-secret"
	)
	cases := []struct {
		name   string
		status int
	}{
		{name: "success body", status: http.StatusOK},
		{name: "error body", status: http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, secret+strings.Repeat("y", 2*1024))
			}, func(cfg *Config) {
				cfg.maxResponseBodyBytes = limit
			})
			err := h.view.CloseCheckRequest(context.Background(), 7)
			requireBodyLimitError(t, err, tc.status, limit)
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), strings.Repeat("y", 8)) {
				t.Fatalf("error %q leaks response body", err)
			}
			if requests.Load() != 1 {
				t.Fatalf("requests = %d, want 1", requests.Load())
			}
		})
	}
}

// TestResponseBodyLimitJobLogErrorBody checks the JobLog error body is bounded.
func TestResponseBodyLimitJobLogErrorBody(t *testing.T) {
	const (
		limit  = int64(40)
		secret = "job-log-error-secret"
	)
	var requests atomic.Int32
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, secret+strings.Repeat("z", 2*1024))
	}, func(cfg *Config) {
		cfg.maxResponseBodyBytes = limit
	})
	_, err := h.view.JobLog(context.Background(), 1, 8)
	requireBodyLimitError(t, err, http.StatusInternalServerError, limit)
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), strings.Repeat("z", 8)) {
		t.Fatalf("error %q leaks response body", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}

// TestResponseBodyLimitJobLogSuccessTail checks JobLog success keeps tail
// semantics for multi-MiB and exact-boundary reads despite a small error cap.
func TestResponseBodyLimitJobLogSuccessTail(t *testing.T) {
	const (
		bodySize = 3*1024*1024 + 57
		limit    = int64(1024)
	)
	bodyBytes := make([]byte, bodySize)
	for i := range bodyBytes {
		bodyBytes[i] = byte('a' + i%26)
	}
	body := string(bodyBytes)
	cases := []struct {
		name     string
		maxBytes int64
		want     string
	}{
		{name: "tail below error limit", maxBytes: 16, want: body[len(body)-16:]},
		{name: "multi-megabyte tail", maxBytes: 2*1024*1024 + 11, want: body[len(body)-(2*1024*1024+11):]},
		{name: "exact body boundary", maxBytes: bodySize, want: body},
		{name: "one byte over body", maxBytes: bodySize + 1, want: body},
		{name: "body minus one", maxBytes: bodySize - 1, want: body[1:]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, body)
			}, func(cfg *Config) {
				cfg.maxResponseBodyBytes = limit
			})
			got, err := h.view.JobLog(context.Background(), 1, tc.maxBytes)
			if err != nil {
				t.Fatalf("JobLog() error = %v, want nil", err)
			}
			if len(got) != len(tc.want) || got != tc.want {
				t.Fatalf("JobLog(%d) length = %d, want %d and matching tail", tc.maxBytes, len(got), len(tc.want))
			}
		})
	}
}

// TestResponseBodyLimitJobLogRedirectBody checks JobLog redirect response bodies
// go through the bounded reader and stop before following the redirect.
func TestResponseBodyLimitJobLogRedirectBody(t *testing.T) {
	const (
		limit  = int64(24)
		secret = "redirect-body-secret"
	)
	bodyText := secret + strings.Repeat("r", 4*1024)
	counting := &bodyLimitCountingBody{reader: bytes.NewReader([]byte(bodyText))}
	var calls atomic.Int32
	rt := pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		header := make(http.Header)
		header.Set("Location", "/tail")
		return &http.Response{
			StatusCode:    http.StatusFound,
			Status:        "302 Found",
			Header:        header,
			Body:          counting,
			ContentLength: int64(len(bodyText)),
			Request:       req,
		}, nil
	})
	_, view := newBodyLimitView(t, limit, rt)
	_, err := view.JobLog(context.Background(), 1, 8)
	requireBodyLimitError(t, err, http.StatusFound, limit)
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), strings.Repeat("r", 8)) {
		t.Fatalf("error %q leaks response body", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("round trips = %d, want 1", calls.Load())
	}
	if counting.read != limit+1 {
		t.Fatalf("redirect body read = %d bytes, want %d", counting.read, limit+1)
	}
	if !counting.closed {
		t.Fatal("redirect response body was not closed")
	}
}

// TestResponseBodyLimitDoesNotReadFullResponse checks every read and write path
// reads at most limit+1 bytes, closes the body, and classifies the error.
func TestResponseBodyLimitDoesNotReadFullResponse(t *testing.T) {
	const (
		limit  = int64(64)
		secret = "oversized-secret-body"
	)
	bodyText := secret + strings.Repeat("s", 1<<20)
	cases := []struct {
		name   string
		status int
		call   func(*clientView) error
	}{
		{
			name:   "read success",
			status: http.StatusOK,
			call: func(v *clientView) error {
				_, err := v.BranchHead(context.Background(), "main")
				return err
			},
		},
		{
			name:   "read error",
			status: http.StatusInternalServerError,
			call: func(v *clientView) error {
				_, err := v.BranchHead(context.Background(), "main")
				return err
			},
		},
		{
			name:   "write success",
			status: http.StatusOK,
			call: func(v *clientView) error {
				return v.CloseCheckRequest(context.Background(), 7)
			},
		},
		{
			name:   "write error",
			status: http.StatusInternalServerError,
			call: func(v *clientView) error {
				return v.CloseCheckRequest(context.Background(), 7)
			},
		},
		{
			name:   "job log error",
			status: http.StatusInternalServerError,
			call: func(v *clientView) error {
				_, err := v.JobLog(context.Background(), 1, 8)
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			counting := &bodyLimitCountingBody{reader: bytes.NewReader([]byte(bodyText))}
			rt := pipeTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    tc.status,
					Status:        fmt.Sprintf("%d %s", tc.status, http.StatusText(tc.status)),
					Header:        make(http.Header),
					Body:          counting,
					ContentLength: int64(len(bodyText)),
					Request:       req,
				}, nil
			})
			_, view := newBodyLimitView(t, limit, rt)
			err := tc.call(view)
			requireBodyLimitError(t, err, tc.status, limit)
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), strings.Repeat("s", 8)) {
				t.Fatalf("error %q leaks response body", err)
			}
			if counting.read != limit+1 {
				t.Fatalf("response body read = %d bytes, want %d", counting.read, limit+1)
			}
			if !counting.closed {
				t.Fatal("response body was not closed")
			}
		})
	}
}
