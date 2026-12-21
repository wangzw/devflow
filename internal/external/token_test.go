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
	"github.com/wangzw/devflow/internal/external/github/rest"
)

var _ rest.TokenSource = (*module)(nil)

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

// TestTokenFailureReportsAuthAndRedacts checks that gh failures report a
// shared GitHub auth error, mask echoed output, and report a missing gh executable.
func TestTokenFailureReportsAuthAndRedacts(t *testing.T) {
	t.Parallel()

	const secret = "secret-token-value"
	script := tokenWriteScript(t, "gh", "#!/bin/sh\nprintf '"+secret+"\\n'\nprintf '"+secret+" rejected\\n' >&2\nexit 1\n")
	m := newModule(Options{GH: script}, nil)
	_, err := m.Token(context.Background())
	if err == nil {
		t.Fatal("Token succeeded, want auth error")
	}
	if kind, ok := rest.KindOf(err); !ok || kind != rest.Auth {
		t.Errorf("error %v is not a shared GitHub auth error", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error %q leaks the credential", err)
	}
	if !strings.Contains(err.Error(), "[masked]") {
		t.Errorf("error %q does not use the [masked] placeholder", err)
	}
	if _, ok := apperr.CodeOf(err); ok {
		t.Errorf("error %v has an apperr code, want shared domain error", err)
	}

	missing := newModule(Options{GH: filepath.Join(t.TempDir(), "missing-gh")}, nil)
	_, err = missing.Token(context.Background())
	if err == nil {
		t.Errorf("missing gh error = %v, want auth error", err)
	} else if kind, ok := rest.KindOf(err); !ok || kind != rest.Auth {
		t.Errorf("missing gh error = %v, want auth error", err)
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
	if _, statErr := os.Stat(argsFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("pre-canceled Token ran gh: stat args = %v", statErr)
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
