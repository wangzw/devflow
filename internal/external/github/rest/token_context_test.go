package rest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const tokenContextSecret = "ghp_context_secret_token_321"

type tokenContextOperation struct {
	name string
	call func(context.Context, Client) error
}

func tokenContextOperations() []tokenContextOperation {
	return []tokenContextOperation{
		{
			name: "read BranchHead",
			call: func(ctx context.Context, client Client) error {
				_, err := client.BranchHead(ctx, "main")
				return err
			},
		},
		{
			name: "write UpdateRef",
			call: func(ctx context.Context, client Client) error {
				return client.UpdateRef(ctx, "main", strings.Repeat("1", 40))
			},
		},
		{
			name: "write RerunFailedJobs",
			call: func(ctx context.Context, client Client) error {
				_, err := client.RerunFailedJobs(ctx, 42)
				return err
			},
		},
	}
}

type tokenContextBlockingSource struct {
	started chan struct{}
	once    sync.Once
	wrapped bool
	calls   atomic.Int32
}

func newTokenContextBlockingSource(wrapped bool) *tokenContextBlockingSource {
	return &tokenContextBlockingSource{
		started: make(chan struct{}),
		wrapped: wrapped,
	}
}

func (s *tokenContextBlockingSource) Token(ctx context.Context) (string, error) {
	s.calls.Add(1)
	s.once.Do(func() { close(s.started) })
	<-ctx.Done()
	if s.wrapped {
		return "", fmt.Errorf("caller ended before GitHub login credentials were obtained: %w", ctx.Err())
	}
	return "", ctx.Err()
}

type tokenContextStaticSource struct {
	token string
	err   error
	calls atomic.Int32
}

func (s *tokenContextStaticSource) Token(context.Context) (string, error) {
	s.calls.Add(1)
	if s.err != nil {
		return "", s.err
	}
	return s.token, nil
}

func newTokenContextTestClient(t *testing.T, source TokenSource) (Client, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"object":{"sha":"unexpected"}}`)
	}))
	t.Cleanup(server.Close)
	factory, err := New(Config{
		Owner:       "owner",
		Repo:        "repo",
		BaseURL:     server.URL,
		TokenSource: source,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	return factory.View("main"), &requests
}

// TestTokenSourceContextErrorsPreserved checks canceled and timed-out token
// acquisition returns the caller context error without an auth classification,
// HTTP request, or leaked secret.
func TestTokenSourceContextErrorsPreserved(t *testing.T) {
	contextCases := []struct {
		name       string
		want       error
		newContext func() (context.Context, func())
	}{
		{
			name: "cancel",
			want: context.Canceled,
			newContext: func() (context.Context, func()) {
				ctx, cancel := context.WithCancel(context.Background())
				return ctx, cancel
			},
		},
		{
			name: "deadline",
			want: context.DeadlineExceeded,
			newContext: func() (context.Context, func()) {
				ctx := newManualDeadlineContext()
				return ctx, func() { ctx.expire(context.DeadlineExceeded) }
			},
		},
	}
	errorForms := []struct {
		name    string
		wrapped bool
	}{
		{name: "direct"},
		{name: "caller-ended wrapped", wrapped: true},
	}

	for _, op := range tokenContextOperations() {
		for _, ctxCase := range contextCases {
			for _, form := range errorForms {
				t.Run(op.name+"/"+ctxCase.name+"/"+form.name, func(t *testing.T) {
					ctx, endContext := ctxCase.newContext()
					defer endContext()
					source := newTokenContextBlockingSource(form.wrapped)
					client, requests := newTokenContextTestClient(t, source)

					result := make(chan error, 1)
					go func() { result <- op.call(ctx, client) }()

					select {
					case <-source.started:
					case <-time.After(2 * time.Second):
						t.Fatal("TokenSource was not called")
					}
					endContext()

					var err error
					select {
					case err = <-result:
					case <-time.After(2 * time.Second):
						t.Fatal("operation did not return after the context ended")
					}
					if err == nil {
						t.Fatal("operation error = nil, want context error")
					}
					if !errors.Is(err, ctxCase.want) {
						t.Fatalf("error = %v, want errors.Is %v", err, ctxCase.want)
					}
					var restErr *Error
					if errors.As(err, &restErr) {
						t.Fatalf("error = %#v, want context error without *Error", restErr)
					}
					if kind, ok := KindOf(err); ok {
						t.Fatalf("KindOf(%v) = (%q, %v), want no rest error kind", err, kind, ok)
					}
					if got := requests.Load(); got != 0 {
						t.Errorf("HTTP requests = %d, want 0", got)
					}
					if got := source.calls.Load(); got != 1 {
						t.Errorf("TokenSource calls = %d, want 1", got)
					}
					if strings.Contains(err.Error(), tokenContextSecret) {
						t.Errorf("error %q contains secret", err.Error())
					}
				})
			}
		}
	}

	t.Run("ended context precedes non-context source error", func(t *testing.T) {
		for _, op := range tokenContextOperations() {
			for _, ctxCase := range contextCases {
				t.Run(op.name+"/"+ctxCase.name, func(t *testing.T) {
					ctx, endContext := ctxCase.newContext()
					endContext()
					source := &tokenContextStaticSource{
						err: errors.New("refresh failed for " + tokenContextSecret),
					}
					client, requests := newTokenContextTestClient(t, source)
					err := op.call(ctx, client)
					if err == nil {
						t.Fatal("operation error = nil, want context error")
					}
					if !errors.Is(err, ctxCase.want) {
						t.Fatalf("error = %v, want errors.Is %v", err, ctxCase.want)
					}
					var restErr *Error
					if errors.As(err, &restErr) {
						t.Fatalf("error = %#v, want context error without *Error", restErr)
					}
					if got := requests.Load(); got != 0 {
						t.Errorf("HTTP requests = %d, want 0", got)
					}
					if strings.Contains(err.Error(), tokenContextSecret) {
						t.Errorf("error %q contains secret", err.Error())
					}
				})
			}
		}
	})
}

// TestTokenSourceNonContextErrorRemainsAuth checks non-context token source
// failures and empty tokens remain an auth error without requests or leaked secrets.
func TestTokenSourceNonContextErrorRemainsAuth(t *testing.T) {
	sourceCases := []struct {
		name   string
		source func() (*tokenContextStaticSource, string)
	}{
		{
			name: "source error",
			source: func() (*tokenContextStaticSource, string) {
				return &tokenContextStaticSource{
					err: errors.New("refresh failed for " + tokenContextSecret),
				}, tokenContextSecret
			},
		},
		{
			name: "empty token",
			source: func() (*tokenContextStaticSource, string) {
				return &tokenContextStaticSource{}, tokenContextSecret
			},
		},
		{
			name: "blank token",
			source: func() (*tokenContextStaticSource, string) {
				return &tokenContextStaticSource{token: " \t\n "}, tokenContextSecret
			},
		},
	}

	for _, sourceCase := range sourceCases {
		for _, op := range tokenContextOperations() {
			t.Run(sourceCase.name+"/"+op.name, func(t *testing.T) {
				source, secret := sourceCase.source()
				client, requests := newTokenContextTestClient(t, source)
				err := op.call(context.Background(), client)
				if err == nil {
					t.Fatal("operation error = nil, want auth error")
				}
				kind, ok := KindOf(err)
				if !ok || kind != Auth {
					t.Fatalf("KindOf(%v) = (%q, %v), want auth", err, kind, ok)
				}
				var restErr *Error
				if !errors.As(err, &restErr) {
					t.Fatalf("error %T does not contain *Error", err)
				}
				if restErr.Kind != Auth || restErr.Status != 0 || restErr.Message != "GitHub token unavailable" {
					t.Fatalf("error = %+v, want auth with status 0 and generic message", restErr)
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error = %v, must not be a context error", err)
				}
				if strings.Contains(err.Error(), secret) || strings.Contains(restErr.Message, secret) {
					t.Fatalf("error %q leaks secret %q", err.Error(), secret)
				}
				if got := requests.Load(); got != 0 {
					t.Errorf("HTTP requests = %d, want 0", got)
				}
				if got := source.calls.Load(); got != 1 {
					t.Errorf("TokenSource calls = %d, want 1", got)
				}
			})
		}
	}
}
