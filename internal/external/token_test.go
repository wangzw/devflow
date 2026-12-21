package external

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/github"
)

var _ github.TokenSource = (*module)(nil)

func tokenWriteScript(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	return path
}

func tokenWaitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestTokenLazyAndCached checks that Token runs gh only on the first call,
// uses the shared auth command, and reuses the cached credential.
func TestTokenLazyAndCached(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := filepath.Join(dir, "gh")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + originShellQuote(argsFile) + "\nprintf 'lazy-token-123\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	m := newModule(Options{GH: script}, nil)

	if _, err := os.Stat(argsFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("newModule ran gh before Token: stat args = %v", err)
	}
	tok, err := m.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if tok != "lazy-token-123" {
		t.Errorf("Token = %q, want lazy-token-123", tok)
	}
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read gh args: %v", err)
	}
	if got, want := strings.TrimSpace(string(data)), "auth token --hostname github.com"; got != want {
		t.Errorf("gh args = %q, want %q", got, want)
	}
	tok, err = m.Token(context.Background())
	if err != nil || tok != "lazy-token-123" {
		t.Errorf("second Token = %q, %v; want cached lazy-token-123", tok, err)
	}
	data, err = os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read gh args after cache: %v", err)
	}
	if lines := strings.Count(strings.TrimSpace(string(data)), "\n"); lines != 0 {
		t.Errorf("gh ran %d extra times for cached credential", lines)
	}
}

// TestTokenFailureReportsAuthAndRedacts checks that gh failures report an
// apperr auth-error with the shared auth error as cause, mask echoed output,
// and report a missing gh executable.
func TestTokenFailureReportsAuthAndRedacts(t *testing.T) {
	t.Parallel()

	const secret = "secret-token-value"
	script := tokenWriteScript(t, "gh", "#!/bin/sh\nprintf '"+secret+"\\n'\nprintf '"+secret+" rejected\\n' >&2\nexit 1\n")
	m := newModule(Options{GH: script}, nil)
	_, err := m.Token(context.Background())
	if err == nil {
		t.Fatal("Token succeeded, want auth error")
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.AuthError {
		t.Errorf("error %v code = %q, %v; want auth-error", err, code, ok)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("error %T = %v, want *apperr.Error", err, err)
	}
	if kind, ok := github.KindOf(appErr.Cause); !ok || kind != github.Auth {
		t.Errorf("cause %v is not a shared GitHub auth error", appErr.Cause)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(appErr.Detail, secret) {
		t.Errorf("error %q leaks the credential", err)
	}
	if !strings.Contains(appErr.Detail, "[masked]") {
		t.Errorf("detail %q does not use the [masked] placeholder", appErr.Detail)
	}
	if strings.Contains(appErr.Detail, "github auth") {
		t.Errorf("detail %q leaks shared domain error formatting", appErr.Detail)
	}

	missing := newModule(Options{GH: filepath.Join(t.TempDir(), "missing-gh")}, nil)
	_, err = missing.Token(context.Background())
	if err == nil {
		t.Errorf("missing gh error = %v, want auth error", err)
	} else if code, ok := apperr.CodeOf(err); !ok || code != apperr.AuthError {
		t.Errorf("missing gh error = %v, want auth-error", err)
	} else if kind, ok := github.KindOf(err); !ok || kind != github.Auth {
		t.Errorf("missing gh error = %v, want auth cause", err)
	}
}

// TestTokenCallerCancel checks pre-canceled and in-flight cancellation preserve
// the caller's cause.
func TestTokenCallerCancel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := filepath.Join(dir, "gh")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + originShellQuote(argsFile) + "\nprintf 'cancel-token\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	m := newModule(Options{GH: script}, nil)

	cause := errors.New("caller canceled token")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	_, err := m.Token(ctx)
	if !errors.Is(err, cause) {
		t.Fatalf("pre-canceled Token error = %v, want cause %v", err, cause)
	}
	if code, ok := apperr.CodeOf(err); ok {
		t.Errorf("pre-canceled Token error has apperr code %q, want caller error unchanged", code)
	}
	if _, statErr := os.Stat(argsFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("pre-canceled Token ran gh: stat args = %v", statErr)
	}
	_, err = (&module{}).Token(ctx)
	if !errors.Is(err, cause) {
		t.Fatalf("missing client Token error = %v, want cause %v", err, cause)
	}
	if code, ok := apperr.CodeOf(err); ok {
		t.Errorf("missing client Token error has apperr code %q, want caller error unchanged", code)
	}

	started := filepath.Join(dir, "started")
	slow := filepath.Join(dir, "gh-slow")
	slowBody := "#!/bin/sh\n: > " + originShellQuote(started) + "\nexec sleep 30\n"
	if err := os.WriteFile(slow, []byte(slowBody), 0o700); err != nil {
		t.Fatalf("write slow fake gh: %v", err)
	}
	slowModule := newModule(Options{GH: slow}, nil)
	cancelCtx, cancelFunc := context.WithCancelCause(context.Background())
	defer cancelFunc(nil)
	flightCause := errors.New("caller canceled in-flight token")
	result := make(chan error, 1)
	go func() {
		_, tokenErr := slowModule.Token(cancelCtx)
		result <- tokenErr
	}()
	tokenWaitFile(t, started)
	cancelFunc(flightCause)
	select {
	case err := <-result:
		if !errors.Is(err, flightCause) {
			t.Errorf("in-flight cancel error = %v, want cause %v", err, flightCause)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Token did not return after cancellation")
	}
}

// TestTokenTrainCoreRegression checks that the Train Core consuming the
// external module as its TokenSource preserves success, wrapped auth detail,
// and caller cancellation causes across the apperr boundary.
func TestTokenTrainCoreRegression(t *testing.T) {
	t.Parallel()

	newTrainCore := func(t *testing.T, source github.TokenSource) *github.Core {
		t.Helper()
		core, err := github.NewCore(github.CoreConfig{
			BaseURL:     "https://api.github.com",
			TokenSource: source,
		})
		if err != nil {
			t.Fatalf("NewCore: %v", err)
		}
		return core
	}

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		script := tokenWriteScript(t, "gh", "#!/bin/sh\nprintf 'train-token-123\\n'\n")
		m := newModule(Options{GH: script}, nil)
		tok, err := newTrainCore(t, m).Token(context.Background())
		if err != nil || tok != "train-token-123" {
			t.Fatalf("Core.Token = (%q, %v), want train-token-123", tok, err)
		}
	})

	t.Run("auth failure", func(t *testing.T) {
		t.Parallel()
		const secret = "train-secret-token"
		script := tokenWriteScript(t, "gh", "#!/bin/sh\nprintf '"+secret+"\\n'\nprintf '"+secret+" rejected\\n' >&2\nexit 1\n")
		m := newModule(Options{GH: script}, nil)
		_, err := newTrainCore(t, m).Token(context.Background())
		if err == nil {
			t.Fatal("Core.Token succeeded, want auth error")
		}
		var restErr *github.Error
		if !errors.As(err, &restErr) || restErr == nil {
			t.Fatalf("Core.Token error %T = %v, want *github.Error", err, err)
		}
		if restErr.Kind != github.Auth || restErr.Status != 0 {
			t.Errorf("Core.Token error = kind %q status %d, want auth without status", restErr.Kind, restErr.Status)
		}
		if !strings.HasPrefix(restErr.Message, "GitHub login problem: cannot get GitHub login credentials:") {
			t.Errorf("Core.Token error message = %q, want wrapped login detail", restErr.Message)
		}
		if !strings.Contains(restErr.Message, "[masked]") {
			t.Errorf("Core.Token error message = %q, want masked detail", restErr.Message)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("Core.Token error %q leaks secret", err)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("Core.Token error has apperr code %q, want shared internal auth error", code)
		}
	})

	t.Run("pre-cancel", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		marker := filepath.Join(dir, "called")
		script := tokenWriteScript(t, "gh", "#!/bin/sh\n: > "+originShellQuote(marker)+"\nprintf 'never\\n'\n")
		m := newModule(Options{GH: script}, nil)
		cause := errors.New("train pre-cancel")
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)
		tok, err := newTrainCore(t, m).Token(ctx)
		if err == nil || tok != "" {
			t.Fatalf("Core.Token = (%q, %v), want caller cancellation", tok, err)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("Core.Token error = %v, want cause %v", err, cause)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("Core.Token error has apperr code %q, want unchanged caller error", code)
		}
		if kind, ok := github.KindOf(err); ok {
			t.Errorf("Core.Token error has rest kind %q, want no auth classification", kind)
		}
		if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("pre-canceled token ran gh: stat marker = %v", statErr)
		}
	})

	t.Run("custom context cause", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		started := filepath.Join(dir, "started")
		script := tokenWriteScript(t, "gh", "#!/bin/sh\n: > "+originShellQuote(started)+"\nexec sleep 30\n")
		m := newModule(Options{GH: script}, nil)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		cause := errors.New("train custom cause")
		result := make(chan error, 1)
		go func() {
			_, err := newTrainCore(t, m).Token(ctx)
			result <- err
		}()
		tokenWaitFile(t, started)
		cancel(cause)
		select {
		case err := <-result:
			if err == nil {
				t.Fatal("Core.Token error = nil, want caller cancellation")
			}
			if !errors.Is(err, cause) {
				t.Fatalf("Core.Token error = %v, want cause %v", err, cause)
			}
			if code, ok := apperr.CodeOf(err); ok {
				t.Errorf("Core.Token error has apperr code %q, want unchanged caller error", code)
			}
			if kind, ok := github.KindOf(err); ok {
				t.Errorf("Core.Token error has rest kind %q, want no auth classification", kind)
			}
			if !strings.Contains(err.Error(), "caller ended before GitHub login credentials were obtained") {
				t.Errorf("Core.Token error = %q, want caller-ended message", err.Error())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Core.Token did not return after cancellation")
		}
	})
}

// TestTokenConcurrentCallsShareCache checks that concurrent callers receive the
// same credential while gh runs once.
func TestTokenConcurrentCallsShareCache(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls")
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	script := filepath.Join(dir, "gh")
	body := "#!/bin/sh\nprintf 'x\\n' >> " + originShellQuote(callsFile) +
		"\n: > " + originShellQuote(started) +
		"\nwhile [ ! -e " + originShellQuote(release) + " ]; do sleep 0.01; done" +
		"\nprintf 'shared-token-456\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	m := newModule(Options{GH: script}, nil)

	const callers = 8
	startCh := make(chan struct{})
	tokens := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-startCh
			tokens[index], errs[index] = m.Token(context.Background())
		}(i)
	}
	close(startCh)
	tokenWaitFile(t, started)
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatalf("release fake gh: %v", err)
	}
	wg.Wait()

	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Errorf("caller %d error = %v", i, errs[i])
		}
		if tokens[i] != "shared-token-456" {
			t.Errorf("caller %d token = %q, want shared-token-456", i, tokens[i])
		}
	}
	data, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatalf("read calls file: %v", err)
	}
	if got := len(strings.Fields(string(data))); got != 1 {
		t.Errorf("gh invocations = %d, want 1", got)
	}
}
