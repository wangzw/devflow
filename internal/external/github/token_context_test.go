package github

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

	"github.com/wangzw/devflow/internal/testkit/testclock"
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

// TestTokenSourceCustomCausePreserved checks canceled credential acquisition
// keeps a custom context cause without auth classification for read and write
// operations.
func TestTokenSourceCustomCausePreserved(t *testing.T) {
	for _, op := range tokenContextOperations() {
		for _, wrapped := range []bool{false, true} {
			name := "direct"
			if wrapped {
				name = "caller-ended wrapped"
			}
			t.Run(op.name+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithCancelCause(context.Background())
				cause := errors.New("custom caller stop")
				source := newTokenContextBlockingSource(wrapped)
				client, requests := newTokenContextTestClient(t, source)

				result := make(chan error, 1)
				go func() { result <- op.call(ctx, client) }()
				select {
				case <-source.started:
				case <-time.After(2 * time.Second):
					t.Fatal("TokenSource was not called")
				}
				cancel(cause)

				var err error
				select {
				case err = <-result:
				case <-time.After(2 * time.Second):
					t.Fatal("operation did not return after cancel")
				}
				if err == nil {
					t.Fatal("operation error = nil, want caller-ended error")
				}
				if !errors.Is(err, cause) {
					t.Fatalf("error = %v, want errors.Is custom cause %v", err, cause)
				}
				var restErr *Error
				if errors.As(err, &restErr) {
					t.Fatalf("error = %#v, want no *Error", restErr)
				}
				if kind, ok := KindOf(err); ok {
					t.Fatalf("KindOf(%v) = (%q, %v), want no rest error kind", err, kind, ok)
				}
				if !strings.Contains(err.Error(), "caller ended before GitHub login credentials were obtained") {
					t.Fatalf("error = %q, want caller-ended message", err.Error())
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
}

// TestTokenSourceCallerEndedPrecedesCredentialFailure checks an ended caller
// context wins over a credential source auth failure.
func TestTokenSourceCallerEndedPrecedesCredentialFailure(t *testing.T) {
	for _, op := range tokenContextOperations() {
		t.Run(op.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			cause := errors.New("caller deadline first")
			source := pipeTestTokenSourceFunc(func(context.Context) (string, error) {
				cancel(cause)
				return "", &Error{Kind: Auth, Message: "credential timed out for " + tokenContextSecret}
			})
			client, requests := newTokenContextTestClient(t, source)
			err := op.call(ctx, client)
			if err == nil {
				t.Fatal("operation error = nil, want caller-ended error")
			}
			if !errors.Is(err, cause) {
				t.Fatalf("error = %v, want errors.Is cause %v", err, cause)
			}
			var restErr *Error
			if errors.As(err, &restErr) {
				t.Fatalf("error = %#v, want caller-ended error without *Error", restErr)
			}
			if kind, ok := KindOf(err); ok {
				t.Fatalf("KindOf(%v) = (%q, %v), want no rest error kind", err, kind, ok)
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

// TestTokenSourceWriteUnknownResultPreserved checks write outcomes: an
// unattempted credential failure is not unknown, a credential failure after an
// unknown attempt keeps MayHaveSucceeded, and a context error stays unwrapped.
func TestTokenSourceWriteUnknownResultPreserved(t *testing.T) {
	const sha = "1111111111111111111111111111111111111111"

	t.Run("unattempted auth failure is not unknown", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		source := &tokenContextStaticSource{err: errors.New("refresh failed for " + tokenContextSecret)}
		f, err := New(Config{Owner: "owner", Repo: "repo", BaseURL: srv.URL, TokenSource: source})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		err = f.View("main").UpdateRef(context.Background(), "main", sha)
		var restErr *Error
		if !errors.As(err, &restErr) || restErr.Kind != Auth || restErr.Status != 0 {
			t.Fatalf("UpdateRef() error = %#v, want auth status 0", err)
		}
		if restErr.MayHaveSucceeded {
			t.Fatal("MayHaveSucceeded = true, want false")
		}
		if requests.Load() != 0 {
			t.Fatalf("HTTP requests = %d, want 0", requests.Load())
		}
		if strings.Contains(err.Error(), tokenContextSecret) {
			t.Fatalf("error %q leaks secret", err.Error())
		}
	})

	t.Run("auth failure after unknown attempt keeps MayHaveSucceeded", func(t *testing.T) {
		var patches atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPatch {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			patches.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
		}))
		t.Cleanup(srv.Close)
		var calls atomic.Int32
		source := pipeTestTokenSourceFunc(func(context.Context) (string, error) {
			if calls.Add(1) == 1 {
				return "ghp_first_write_token", nil
			}
			return "", errors.New("refresh failed for " + tokenContextSecret)
		})
		f, err := New(Config{Owner: "owner", Repo: "repo", BaseURL: srv.URL, TokenSource: source})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		err = f.View("main").UpdateRef(context.Background(), "main", sha)
		var restErr *Error
		if !errors.As(err, &restErr) || restErr.Kind != Auth || restErr.Status != 0 {
			t.Fatalf("UpdateRef() error = %#v, want auth status 0", err)
		}
		if !restErr.MayHaveSucceeded {
			t.Fatal("MayHaveSucceeded = false, want true after unknown attempt")
		}
		if patches.Load() != 1 {
			t.Fatalf("PATCH requests = %d, want 1", patches.Load())
		}
		if calls.Load() != 2 {
			t.Fatalf("TokenSource calls = %d, want 2", calls.Load())
		}
		if strings.Contains(err.Error(), tokenContextSecret) {
			t.Fatalf("error %q leaks secret", err.Error())
		}
	})

	t.Run("context error after unknown attempt stays unwrapped", func(t *testing.T) {
		var patches atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPatch {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			patches.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
		}))
		t.Cleanup(srv.Close)
		secondCall := make(chan struct{})
		var closeOnce sync.Once
		var calls atomic.Int32
		source := pipeTestTokenSourceFunc(func(ctx context.Context) (string, error) {
			if calls.Add(1) == 1 {
				return "ghp_first_write_token", nil
			}
			closeOnce.Do(func() { close(secondCall) })
			<-ctx.Done()
			return "", ctx.Err()
		})
		f, err := New(Config{Owner: "owner", Repo: "repo", BaseURL: srv.URL, TokenSource: source})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		ctx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("stop unknown write")
		result := make(chan error, 1)
		go func() { result <- f.View("main").UpdateRef(ctx, "main", sha) }()
		select {
		case <-secondCall:
		case <-time.After(2 * time.Second):
			t.Fatal("second credential fetch did not start")
		}
		cancel(cause)
		var callErr error
		select {
		case callErr = <-result:
		case <-time.After(2 * time.Second):
			t.Fatal("UpdateRef did not return after cancel")
		}
		if !errors.Is(callErr, cause) {
			t.Fatalf("UpdateRef() error = %v, want cause %v", callErr, cause)
		}
		var restErr *Error
		if errors.As(callErr, &restErr) {
			t.Fatalf("UpdateRef() error = %#v, want context error without *Error", restErr)
		}
		if kind, ok := KindOf(callErr); ok {
			t.Fatalf("KindOf(%v) = (%q, %v), want no rest error kind", callErr, kind, ok)
		}
		if patches.Load() != 1 {
			t.Fatalf("PATCH requests = %d, want 1", patches.Load())
		}
	})
}

// TestTokenSourceCredentialsTimeoutAndCallerDeadline checks shared credential
// internal timeout is an auth failure while a caller deadline keeps its cause.
func TestTokenSourceCredentialsTimeoutAndCallerDeadline(t *testing.T) {
	newCredentialClient := func(t *testing.T, f *credentialsFixture, clk *testclock.Clock) (Client, *integrationServer) {
		t.Helper()
		clock := newIntegrationClock()
		after := newIntegrationAfter(clock, false)
		srv := newIntegrationServer(t, func(w http.ResponseWriter, r *http.Request) {
			integrationWriteJSON(w, http.StatusOK, `{"object":{"sha":"unexpected"}}`)
		})
		fac := newIntegrationFactory(t, srv, clock, after, func(cfg *Config) {
			cfg.Token = ""
			cfg.Credentials = NewCredentials(f.script, clk)
		})
		return fac.View("main"), srv
	}

	t.Run("internal timeout is credential failure", func(t *testing.T) {
		f := newCredentialsFixture(t, "timeout", "")
		clk := testclock.New(credentialsStart())
		client, srv := newCredentialClient(t, f, clk)
		result := make(chan error, 1)
		go func() {
			_, err := client.BranchHead(context.Background(), "main")
			result <- err
		}()
		credentialsWaitFile(t, f.markerFile)
		childPID := credentialsReadPID(t, f.childFile)
		clk.Advance(20 * time.Second)
		err := credentialsWaitResult(t, result, "BranchHead after credential timeout")
		credentialsWaitProcessGone(t, childPID)
		if err == nil {
			t.Fatal("BranchHead() error = nil, want auth error")
		}
		if kind, ok := KindOf(err); !ok || kind != Auth {
			t.Fatalf("KindOf(%v) = (%q, %v), want auth", err, kind, ok)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, must not be a context error", err)
		}
		for _, want := range []string{"timed out", "[masked]"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err.Error(), want)
			}
		}
		credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
		if srv.count() != 0 {
			t.Fatalf("HTTP requests = %d, want 0", srv.count())
		}
	})

	t.Run("caller deadline wins over internal timeout", func(t *testing.T) {
		f := newCredentialsFixture(t, "hang", "")
		clk := testclock.New(credentialsStart())
		client, srv := newCredentialClient(t, f, clk)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := client.BranchHead(ctx, "main")
		if err == nil {
			t.Fatal("BranchHead() error = nil, want caller deadline error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want errors.Is context.DeadlineExceeded", err)
		}
		var restErr *Error
		if errors.As(err, &restErr) {
			t.Fatalf("error = %#v, want caller-ended error without *Error", restErr)
		}
		if kind, ok := KindOf(err); ok {
			t.Fatalf("KindOf(%v) = (%q, %v), want no rest error kind", err, kind, ok)
		}
		if !strings.Contains(err.Error(), "caller ended before GitHub login credentials were obtained") {
			t.Fatalf("error = %q, want caller-ended message", err.Error())
		}
		credentialsAssertNoSecrets(t, err.Error(), credentialsLeakedToken)
		if srv.count() != 0 {
			t.Fatalf("HTTP requests = %d, want 0", srv.count())
		}
	})
}
