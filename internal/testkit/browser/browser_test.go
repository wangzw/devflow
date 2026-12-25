package browser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestManualTimers checks that manual timers wait for Advance, fire in due order and honor clear and nesting.
func TestManualTimers(t *testing.T) {
	t.Parallel()
	const pageScript = `
		window.loaded = true;
		window.log = [];
		setTimeout(() => window.log.push("b"), 30);
		setTimeout(() => {
			window.log.push("a");
			setTimeout(() => window.log.push("nested"), 5);
		}, 10);
		const tick = setInterval(() => window.log.push("tick"), 20);
		const cancelled = setTimeout(() => window.log.push("cancelled"), 15);
		clearTimeout(cancelled);
		setTimeout(() => {
			clearInterval(tick);
			window.log.push("stop");
		}, 75);`
	const cspScript = `window.log = []; setTimeout(() => window.log.push("csp"), 10);`

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><script>%s</script>`, pageScript)
	})
	mux.HandleFunc("/csp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><script src="/page.js"></script>`)
	})
	mux.HandleFunc("/page.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		fmt.Fprint(w, cspScript)
	})
	mux.HandleFunc("/microtasks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><script>
			window.log = [];
			setTimeout(async () => {
				window.log.push("a");
				await null;
				await null;
				await null;
				window.log.push("after-await");
				setTimeout(() => window.log.push("nested"), 5);
			}, 10);
			setTimeout(() => window.log.push("b"), 12);
		</script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx := New(t, WithManualTimers())
	navigate(t, ctx, srv.URL)
	if loaded := evaluate[bool](t, ctx, "window.loaded"); !loaded {
		t.Fatal("page script did not run")
	}
	assertLog := func(want ...string) {
		t.Helper()
		got := evaluate[[]string](t, ctx, "window.log")
		if !slices.Equal(got, want) {
			t.Fatalf("log = %v, want %v", got, want)
		}
	}
	assertLog()
	if err := Advance(ctx, -time.Millisecond); err == nil {
		t.Error("Advance should return an error for negative duration")
	}

	if err := Advance(ctx, 20*time.Millisecond); err != nil {
		t.Fatalf("Advance(20ms): %v", err)
	}
	assertLog("a", "nested", "tick")

	if err := Advance(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("Advance(10ms): %v", err)
	}
	assertLog("a", "nested", "tick", "b")

	if err := Advance(ctx, 50*time.Millisecond); err != nil {
		t.Fatalf("Advance(50ms): %v", err)
	}
	assertLog("a", "nested", "tick", "b", "tick", "tick", "stop")

	if err := Advance(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("Advance(10ms): %v", err)
	}
	assertLog("a", "nested", "tick", "b", "tick", "tick", "stop")

	navigate(t, ctx, srv.URL+"/csp")
	assertLog()
	if err := Advance(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("Advance(10ms): %v", err)
	}
	assertLog("csp")

	navigate(t, ctx, srv.URL+"/microtasks")
	assertLog()
	if err := Advance(ctx, 100*time.Millisecond); err != nil {
		t.Fatalf("Advance(100ms): %v", err)
	}
	assertLog("a", "after-await", "b", "nested")
}

// TestAdvanceWithoutManualTimers checks that the browser keeps native timers and rejects Advance without WithManualTimers.
func TestAdvanceWithoutManualTimers(t *testing.T) {
	t.Parallel()
	if err := Advance(context.Background(), time.Second); err == nil {
		t.Error("Advance should return an error for a context not returned by browser.New")
	}
	ctx := New(t)
	if err := Advance(ctx, time.Second); err == nil {
		t.Error("Advance should return an error without WithManualTimers")
	}
	fired, err := chromedp.Run(ctx, chromedp.Evaluate[bool](
		`new Promise(resolve => setTimeout(() => resolve(true), 10))`,
		chromedp.EvalAwaitPromise,
	))
	if err != nil {
		t.Fatalf("native page setTimeout: %v", err)
	}
	if !fired {
		t.Error("native page setTimeout did not fire")
	}
}

// TestUncaughtExceptionFailsTest checks that an uncaught page exception reaches the test and includes the message.
func TestUncaughtExceptionFailsTest(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><script>throw new Error("direct boom")</script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	rt := newRecordingTB(t)
	defer rt.runCleanups()
	ctx := New(rt)

	navigate(t, ctx, srv.URL)
	rt.waitErrorContaining(t, "direct boom")

	rt.runCleanups()
	for _, msg := range rt.errorsSnapshot() {
		if !strings.Contains(msg, "direct boom") {
			t.Errorf("unexpected test error recorded: %s", msg)
		}
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("unexpected Fatal recorded: %s", msg)
	}
}

// TestTimerCallbackExceptionReturnedByAdvance checks that a timer callback throwing makes Advance return the error immediately, so a test ending right after Advance still fails.
func TestTimerCallbackExceptionReturnedByAdvance(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><script>setTimeout(() => { throw new Error("timer boom"); }, 10)</script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	rt := newRecordingTB(t)
	defer rt.runCleanups()
	ctx := New(rt, WithManualTimers())
	navigate(t, ctx, srv.URL)

	err := Advance(ctx, 10*time.Millisecond)
	rt.runCleanups()
	if err == nil {
		t.Fatal("Advance should return the error thrown by the timer callback")
	}
	if !strings.Contains(err.Error(), "timer boom") {
		t.Errorf("Advance returned %q, want it to contain timer boom", err)
	}
	for _, msg := range rt.errorsSnapshot() {
		if !strings.Contains(msg, "timer boom") {
			t.Errorf("unexpected test error recorded: %s", msg)
		}
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("unexpected Fatal recorded: %s", msg)
	}
}

// TestAsyncTimerExceptionReportedBeforeCleanup checks that an exception from an async timer callback is reported even when cleanup runs right after Advance.
func TestAsyncTimerExceptionReportedBeforeCleanup(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><script>setTimeout(async () => { throw new Error("async boom"); }, 10)</script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Keep the shared browser process alive while each iteration closes its own page.
	_ = New(t)
	lost := 0
	for i := 0; i < 20; i++ {
		rt := newRecordingTB(t)
		ctx := New(rt, WithManualTimers())
		navigate(t, ctx, srv.URL)
		err := Advance(ctx, 10*time.Millisecond)
		rt.runCleanups()
		reported := err != nil && strings.Contains(err.Error(), "async boom")
		for _, msg := range rt.errorsSnapshot() {
			if strings.Contains(msg, "async boom") {
				reported = true
			} else {
				t.Errorf("unexpected test error recorded at attempt %d: %s", i+1, msg)
			}
		}
		for _, msg := range rt.fatalsSnapshot() {
			t.Errorf("unexpected Fatal recorded at attempt %d: %s", i+1, msg)
		}
		if !reported {
			lost++
		}
	}
	if lost > 0 {
		t.Errorf("%d of 20 async callback errors were not reported (neither err nor cleanup error contains async boom)", lost)
	}
}

// TestCSPViolationFailsTest checks that a Content Security Policy violation reported in the browser log fails the test.
func TestCSPViolationFailsTest(t *testing.T) {
	url := newCSPPageServer(t)
	rt := newRecordingTB(t)
	defer rt.runCleanups()
	ctx := New(rt)
	navigate(t, ctx, url)

	rt.waitErrorContaining(t, "Content Security Policy")
	if ran := evaluate[bool](t, ctx, "window.inlineRan === true"); ran {
		t.Error("inline script should not execute")
	}
	rt.runCleanups()
	for _, msg := range rt.errorsSnapshot() {
		if !strings.Contains(msg, "Content Security Policy") {
			t.Errorf("unexpected test error recorded: %s", msg)
		}
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("unexpected Fatal recorded: %s", msg)
	}
}

// TestAllowCSPViolations checks that AllowCSPViolations suppresses the CSP failure while the blocked inline script still does not run.
func TestAllowCSPViolations(t *testing.T) {
	url := newCSPPageServer(t)
	rt := newRecordingTB(t)
	defer rt.runCleanups()
	ctx := New(rt, AllowCSPViolations())
	navigate(t, ctx, url)

	if violations := evaluate[float64](t, ctx, "window.cspViolations"); violations == 0 {
		t.Fatal("page did not trigger a Content Security Policy violation")
	}
	if ran := evaluate[bool](t, ctx, "window.inlineRan === true"); ran {
		t.Error("inline script should not execute")
	}
	rt.runCleanups()
	for _, msg := range rt.errorsSnapshot() {
		t.Errorf("no error should be recorded with AllowCSPViolations: %s", msg)
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("unexpected Fatal recorded: %s", msg)
	}
}

func newCSPPageServer(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><script src="/page.js"></script><script>window.inlineRan = true;</script>`)
	})
	mux.HandleFunc("/page.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		fmt.Fprint(w, `window.cspViolations = 0; document.addEventListener("securitypolicyviolation", () => { window.cspViolations += 1; });`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestNoSandboxOnlyInCI checks that --no-sandbox reaches the browser only when CI is set to a value other than false.
func TestNoSandboxOnlyInCI(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  bool
	}{
		{"empty", "", false},
		{"false", "false", false},
		{"upper false with spaces", " FALSE ", false},
		{"true", "true", true},
		{"one", "1", true},
		{"github", "github", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CI", tc.value)
			if got := ciEnabled(); got != tc.want {
				t.Errorf("ciEnabled() with CI=%q = %v, want %v", tc.value, got, tc.want)
			}
			if os.Getuid() == 0 && !tc.want {
				t.Skip("when running as root, chromedp adds --no-sandbox itself")
			}
			argsPath := filepath.Join(t.TempDir(), "args.txt")
			t.Setenv("DEVFLOW_TEST_BROWSER_ARGS", argsPath)
			script := writeScript(t, "record-args", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$DEVFLOW_TEST_BROWSER_ARGS\"\nexit 1\n")
			t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
			callNewExpectingFatal(t)
			data, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatalf("failed to read browser arguments: %v", err)
			}
			args := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(args) == 0 || args[0] == "" {
				t.Fatal("browser received no arguments")
			}
			if got := slices.Contains(args, "--no-sandbox"); got != tc.want {
				t.Errorf("with CI=%q, --no-sandbox in arguments = %v, want %v: %v", tc.value, got, tc.want, args)
			}
			for _, flag := range []string{"--disable-gpu", "--disable-dev-shm-usage"} {
				if !slices.Contains(args, flag) {
					t.Errorf("startup arguments are missing %s: %v", flag, args)
				}
			}
		})
	}
}

// TestStartTimeoutOutlastsStartupTimeout checks that the default startup timeout is 60 seconds and the allocator start timeout outlasts the attempt timer.
func TestStartTimeoutOutlastsStartupTimeout(t *testing.T) {
	setStartupTimeout(t, 0)
	const wantDefault = 60 * time.Second
	if defaultStartupTimeout != wantDefault {
		t.Errorf("defaultStartupTimeout = %v, want %v", defaultStartupTimeout, wantDefault)
	}
	timeout := startupTimeout()
	if timeout != wantDefault {
		t.Errorf("startupTimeout() = %v, want %v", timeout, wantDefault)
	}
	allocCtx, cancel := chromedp.NewExecAllocator(context.Background(), allocatorOptions(t.TempDir(), &outputBuffer{}, timeout)...)
	defer cancel()
	allocator := chromedp.FromContext(allocCtx).Allocator
	value := reflect.ValueOf(allocator)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		t.Fatalf("allocator has unexpected value %T", allocator)
	}
	// chromedp.ExecAllocator has no accessor for the timeout set by chromedp.StartTimeout.
	field := value.Elem().FieldByName("startTimeout")
	if !field.IsValid() || field.Kind() != reflect.Int64 {
		t.Fatalf("chromedp allocator has no startTimeout field: %T", allocator)
	}
	startTimeout := time.Duration(field.Int())
	if startTimeout <= timeout {
		t.Errorf("chromedp start timeout = %v, want greater than startup timeout %v", startTimeout, timeout)
	}
}

// TestMissingBrowserNamesEnvVar checks that a wrong browser path fails the test with a message naming PUPPETEER_EXECUTABLE_PATH.
func TestMissingBrowserNamesEnvVar(t *testing.T) {
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", filepath.Join(t.TempDir(), "no-such-browser"))
	rt := newRecordingTB(t)
	defer rt.runCleanups()

	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		New(rt)
	}()
	stopped, ok := recovered.(fatalStop)
	if !ok {
		t.Fatalf("New should fail with Fatal, actual %v", recovered)
	}
	if !strings.Contains(stopped.message, "PUPPETEER_EXECUTABLE_PATH") {
		t.Errorf("error message has no PUPPETEER_EXECUTABLE_PATH: %s", stopped.message)
	}
}

// TestSandboxFailureSuggestsWorkaround checks that a browser failing to start its sandbox reports the sandbox and a workable remedy rather than asking for the browser path.
func TestSandboxFailureSuggestsWorkaround(t *testing.T) {
	script := writeScript(t, "no-sandbox-browser", "#!/bin/sh\nprintf '%s\\n' 'No usable sandbox! If you are running on Ubuntu 23.10+' >&2\nexit 1\n")
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
	stopped := callNewExpectingFatal(t)
	if !strings.Contains(stopped.message, "No usable sandbox") {
		t.Errorf("error message should keep the startup error: %s", stopped.message)
	}
	if !strings.Contains(stopped.message, "sandbox") {
		t.Errorf("error message should explain that the sandbox cannot start: %s", stopped.message)
	}
	if !strings.Contains(stopped.message, "CI=true") && !strings.Contains(stopped.message, "--no-sandbox") {
		t.Errorf("error message should give an actionable remedy: %s", stopped.message)
	}
	if strings.Contains(stopped.message, "PUPPETEER_EXECUTABLE_PATH") {
		t.Errorf("sandbox failure should not tell users to set PUPPETEER_EXECUTABLE_PATH: %s", stopped.message)
	}
}

// TestParallelTestsAreIsolated checks that two tests sharing the browser process cannot see each other's storage, cookies, page exceptions or timers.
func TestParallelTestsAreIsolated(t *testing.T) {
	var cacheLoads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>%s</title><script src="/cached.js"></script>`, r.URL.Query().Get("name"))
	})
	mux.HandleFunc("/cached.js", func(w http.ResponseWriter, r *http.Request) {
		cacheLoads.Add(1)
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		fmt.Fprint(w, `window.cached = (window.cached || 0) + 1;`)
	})
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><script>throw new Error(%q)</script>`, r.URL.Query().Get("message"))
	})
	mux.HandleFunc("/csp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><script>window.inlineRan = true;</script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	firstTB := newRecordingTB(t)
	secondTB := newRecordingTB(t)
	defer firstTB.runCleanups()
	defer secondTB.runCleanups()

	first := New(firstTB, WithManualTimers())
	second := New(secondTB, WithManualTimers())
	firstPID := browserProcess(t, first).Pid
	secondPID := browserProcess(t, second).Pid
	if firstPID != secondPID {
		t.Errorf("two concurrently running tests should share one browser process: %d != %d", firstPID, secondPID)
	}

	verifyParallelBrowser(t, first, "first", srv.URL+"/?name=first")
	verifyParallelBrowser(t, second, "second", srv.URL+"/?name=second")
	if got := cacheLoads.Load(); got != 2 {
		t.Errorf("two tests shared the HTTP cache: /cached.js was requested %d times, want 2", got)
	}

	if _, err := chromedp.Run(first, chromedp.Evaluate[chromedp.Void](`localStorage.setItem("owner", "first")`)); err != nil {
		t.Fatalf("write localStorage: %v", err)
	}
	if got := evaluate[string](t, second, `localStorage.getItem("owner") || ""`); got != "" {
		t.Errorf("another test read localStorage value %q", got)
	}
	if got := evaluate[string](t, first, `localStorage.getItem("owner") || ""`); got != "first" {
		t.Errorf("written localStorage value = %q, want first", got)
	}

	if _, err := chromedp.Run(first, chromedp.Evaluate[chromedp.Void](`document.cookie = "owner=first; path=/"`)); err != nil {
		t.Fatalf("write Cookie: %v", err)
	}
	if got := evaluate[string](t, second, `document.cookie`); got != "" {
		t.Errorf("another test read Cookie %q", got)
	}
	if got := evaluate[string](t, first, `document.cookie`); !strings.Contains(got, "owner=first") {
		t.Errorf("written Cookie = %q, want it to contain owner=first", got)
	}

	navigate(t, first, srv.URL+"/csp")
	firstTB.waitErrorContaining(t, "Content Security Policy")
	_ = evaluate[int](t, second, "1")
	for _, msg := range secondTB.errorsSnapshot() {
		if strings.Contains(msg, "Content Security Policy") {
			t.Errorf("another test received CSP violation from the first page: %s", msg)
		}
	}

	navigate(t, first, srv.URL+"/boom?message=first+page+boom")
	firstTB.waitErrorContaining(t, "first page boom")
	_ = evaluate[int](t, second, "1")
	for _, msg := range secondTB.errorsSnapshot() {
		if strings.Contains(msg, "first page boom") {
			t.Errorf("another test received exception from the first page: %s", msg)
		}
	}

	navigate(t, second, srv.URL+"/boom?message=second+page+boom")
	secondTB.waitErrorContaining(t, "second page boom")
	_ = evaluate[int](t, first, "1")

	firstTB.runCleanups()
	secondTB.runCleanups()
	for _, msg := range firstTB.errorsSnapshot() {
		if !strings.Contains(msg, "first page boom") && !strings.Contains(msg, "Content Security Policy") {
			t.Errorf("first test recorded unexpected error: %s", msg)
		}
	}
	for _, msg := range secondTB.errorsSnapshot() {
		if !strings.Contains(msg, "second page boom") {
			t.Errorf("second test recorded unexpected error: %s", msg)
		}
	}
	for _, msg := range firstTB.fatalsSnapshot() {
		t.Errorf("first test recorded unexpected Fatal: %s", msg)
	}
	for _, msg := range secondTB.fatalsSnapshot() {
		t.Errorf("second test recorded unexpected Fatal: %s", msg)
	}
}

func browserProcess(t *testing.T, ctx context.Context) *os.Process {
	t.Helper()
	c := chromedp.FromContext(ctx)
	if c == nil || c.Browser == nil || c.Browser.Process() == nil {
		t.Fatal("context returned by New has no browser process")
	}
	return c.Browser.Process()
}

func verifyParallelBrowser(t *testing.T, ctx context.Context, name, url string) {
	t.Helper()
	navigate(t, ctx, url)
	script := fmt.Sprintf(`window.fired = []; setTimeout(() => window.fired.push(%s), 100)`, strconv.Quote(name))
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[chromedp.Void](script)); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if title := evaluate[string](t, ctx, "document.title"); title != name {
		t.Fatalf("title = %q, want %q", title, name)
	}
	if err := Advance(ctx, 50*time.Millisecond); err != nil {
		t.Fatalf("Advance(50ms): %v", err)
	}
	if fired := evaluate[[]string](t, ctx, "window.fired"); len(fired) != 0 {
		t.Fatalf("timer fired early: %v", fired)
	}
	if err := Advance(ctx, 50*time.Millisecond); err != nil {
		t.Fatalf("Advance(50ms): %v", err)
	}
	if fired := evaluate[[]string](t, ctx, "window.fired"); !slices.Equal(fired, []string{name}) {
		t.Fatalf("fired = %v, want [%s]", fired, name)
	}
}

func writeScript(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func callNewExpectingFatal(t *testing.T) fatalStop {
	t.Helper()
	rt := newRecordingTB(t)
	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		New(rt)
	}()
	stopped, ok := recovered.(fatalStop)
	if !ok {
		t.Fatalf("New should fail with Fatal, actual %v", recovered)
	}
	return stopped
}

func navigate(t testing.TB, ctx context.Context, url string) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.Navigate(url)); err != nil {
		t.Fatalf("failed to open %s: %v", url, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ready := fmt.Sprintf(`location.href === new URL(%s, location.href).href && document.readyState === "complete"`, strconv.Quote(url))
	if err := WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Evaluate[bool](ready))
	}); err != nil {
		t.Fatalf("failed waiting for %s to load: %v", url, err)
	}
}

func evaluate[T any](t testing.TB, ctx context.Context, expr string) T {
	t.Helper()
	value, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr))
	if err != nil {
		t.Fatalf("Evaluate %q: %v", expr, err)
	}
	return value
}

type recordingTB struct {
	testing.TB
	mu       sync.Mutex
	errors   []string
	fatals   []string
	cleanups []func()
	errorCh  chan string
}

type fatalStop struct {
	message string
}

func newRecordingTB(t *testing.T) *recordingTB {
	return &recordingTB{TB: t, errorCh: make(chan string, 16)}
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Errorf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.mu.Lock()
	r.errors = append(r.errors, msg)
	r.mu.Unlock()
	select {
	case r.errorCh <- msg:
	default:
	}
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.mu.Lock()
	r.fatals = append(r.fatals, msg)
	r.mu.Unlock()
	panic(fatalStop{message: msg})
}

func (r *recordingTB) Cleanup(f func()) {
	r.mu.Lock()
	r.cleanups = append(r.cleanups, f)
	r.mu.Unlock()
}

func (r *recordingTB) runCleanups() {
	r.mu.Lock()
	cleanups := slices.Clone(r.cleanups)
	r.cleanups = nil
	r.mu.Unlock()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

func (r *recordingTB) waitErrorContaining(t *testing.T, want string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		r.mu.Lock()
		found := false
		for _, msg := range r.errors {
			if strings.Contains(msg, want) {
				found = true
				break
			}
		}
		r.mu.Unlock()
		if found {
			return
		}
		select {
		case <-r.errorCh:
		case <-timer.C:
			t.Fatalf("timed out waiting for exception containing %q; recorded: %v", want, r.errorsSnapshot())
		}
	}
}

func (r *recordingTB) errorsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.errors)
}

func (r *recordingTB) fatalsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.fatals)
}

type cleanupPool struct {
	mu  sync.Mutex
	tbs []*recordingTB
}

func (p *cleanupPool) add(rt *recordingTB) {
	p.mu.Lock()
	p.tbs = append(p.tbs, rt)
	p.mu.Unlock()
}

func (p *cleanupPool) run() {
	p.mu.Lock()
	tbs := slices.Clone(p.tbs)
	p.mu.Unlock()
	for _, rt := range tbs {
		rt.runCleanups()
	}
}

type newOutcome struct {
	rt      *recordingTB
	ctx     context.Context
	stopped fatalStop
}

func callNewAsync(t *testing.T, pool *cleanupPool, out chan<- newOutcome) {
	rt := newRecordingTB(t)
	pool.add(rt)
	var finished newOutcome
	finished.rt = rt
	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		finished.ctx = New(rt)
	}()
	if stopped, ok := recovered.(fatalStop); ok {
		finished.stopped = stopped
	} else if recovered != nil {
		finished.stopped = fatalStop{message: fmt.Sprintf("%v", recovered)}
	}
	out <- finished
}

func receiveNewOutcome(t *testing.T, ch <-chan newOutcome, name string, wait time.Duration) newOutcome {
	t.Helper()
	select {
	case o := <-ch:
		return o
	case <-time.After(wait):
		t.Fatalf("%s New did not return", name)
		return newOutcome{}
	}
}

func waitForStarts(t testing.TB, path string, want int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil && strings.Count(string(data), "start ") >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("browser did not reach start %d", want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitForSharedWaiter(t *testing.T, starts string, maxStarts int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if sharedWaiterCount() > 0 {
			data, err := os.ReadFile(starts)
			if err == nil {
				count := strings.Count(string(data), "start ")
				if count > 0 && count <= maxStarts {
					return
				}
				if count > maxStarts {
					t.Fatalf("New entered the shared startup wait after %d browser starts, want it to wait during start %d", count, maxStarts)
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("New did not enter the shared startup wait")
		}
		time.Sleep(time.Millisecond)
	}
}

func sharedWaiterCount() int {
	sharedBrowser.mu.Lock()
	defer sharedBrowser.mu.Unlock()
	return sharedBrowser.waiting
}

func readStartCount(t testing.TB, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read startup record: %v", err)
	}
	return strings.Count(string(data), "start ")
}

// TestConcurrentNewStartsOneBrowser checks that concurrent calls to New share one browser process.
func TestConcurrentNewStartsOneBrowser(t *testing.T) {
	const count = 8
	type result struct {
		tb  *recordingTB
		ctx context.Context
	}
	results := make([]result, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			rt := newRecordingTB(t)
			results[i] = result{tb: rt, ctx: New(rt)}
		}(i)
	}
	close(start)
	wg.Wait()
	defer func() {
		for _, r := range results {
			if r.tb != nil {
				r.tb.runCleanups()
			}
		}
	}()

	pid := 0
	for i, r := range results {
		if r.ctx == nil {
			t.Fatalf("New call %d returned no context", i)
		}
		got := browserProcess(t, r.ctx).Pid
		if i == 0 {
			pid = got
			continue
		}
		if got != pid {
			t.Errorf("New call %d started another browser process %d, previous was %d", i, got, pid)
		}
	}
	for i, r := range results {
		if got := evaluate[int](t, r.ctx, fmt.Sprintf("%d+1", i)); got != i+1 {
			t.Errorf("context %d computed %d+1 = %d", i, i, got)
		}
	}
}

// TestSharedBrowserStopsAfterLastTest checks that the shared process and its user data directory are gone after the last cleanup and that a later New starts a new process.
func TestSharedBrowserStopsAfterLastTest(t *testing.T) {
	firstTB := newRecordingTB(t)
	secondTB := newRecordingTB(t)
	defer firstTB.runCleanups()
	defer secondTB.runCleanups()

	first := New(firstTB)
	_ = New(secondTB)
	proc := browserProcess(t, first)
	pid := proc.Pid
	dir := currentSharedUserDataDir(t)
	if !processAlive(pid) {
		t.Fatalf("shared browser process %d is not running", pid)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("shared browser user data directory is unavailable: %v", err)
	}

	firstTB.runCleanups()
	if !processAlive(pid) {
		t.Error("browser process exited while tests were still using it")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("user data directory disappeared while tests were still using browser: %v", err)
	}

	secondTB.runCleanups()
	if processAlive(pid) {
		t.Errorf("browser process %d is still running after all tests ended", pid)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("user data directory %q still exists after all tests ended: %v", dir, err)
	}
	sharedBrowser.mu.Lock()
	current := sharedBrowser.current
	sharedBrowser.mu.Unlock()
	if current != nil {
		t.Error("shared browser is still recorded after all tests ended")
	}

	thirdTB := newRecordingTB(t)
	defer thirdTB.runCleanups()
	third := New(thirdTB)
	thirdProc := browserProcess(t, third)
	thirdDir := currentSharedUserDataDir(t)
	if thirdDir == dir {
		t.Errorf("later New reused deleted user data directory %q", dir)
	}
	if !processAlive(thirdProc.Pid) {
		t.Fatal("later New did not start a new browser process")
	}
	if got := evaluate[int](t, third, "2+2"); got != 4 {
		t.Errorf("restarted browser computed 2+2 = %d", got)
	}
	thirdTB.runCleanups()
	if processAlive(thirdProc.Pid) {
		t.Errorf("restarted browser process %d is still running after cleanup", thirdProc.Pid)
	}
	if _, err := os.Stat(thirdDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("restarted user data directory %q still exists after cleanup: %v", thirdDir, err)
	}
}

// TestKeptBrowserServesLaterTests checks that while the shared process is kept open it outlives its last context and serves a later New, and that closing it stops the process and removes its user data directory.
func TestKeptBrowserServesLaterTests(t *testing.T) {
	closeKept := keepOpen()
	closed := false
	defer func() {
		if !closed {
			_ = closeKept()
		}
	}()
	firstTB := newRecordingTB(t)
	secondTB := newRecordingTB(t)
	defer firstTB.runCleanups()
	defer secondTB.runCleanups()

	first := New(firstTB)
	pid := browserProcess(t, first).Pid
	dir := currentSharedUserDataDir(t)
	firstTB.runCleanups()
	if !processAlive(pid) {
		t.Fatalf("kept browser process %d exited after its last context ended", pid)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("kept browser user data directory is unavailable after its last context ended: %v", err)
	}

	second := New(secondTB)
	if got := browserProcess(t, second).Pid; got != pid {
		t.Errorf("later New uses browser process %d, want the kept process %d", got, pid)
	}
	if got := evaluate[int](t, second, "3+3"); got != 6 {
		t.Errorf("kept browser computed 3+3 = %d", got)
	}
	secondTB.runCleanups()
	if !processAlive(pid) {
		t.Fatalf("kept browser process %d exited after the later context ended", pid)
	}

	closed = true
	if err := closeKept(); err != nil {
		t.Fatalf("closing the kept browser: %v", err)
	}
	if processAlive(pid) {
		t.Errorf("kept browser process %d is still running after it was closed", pid)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("kept user data directory %q still exists after it was closed: %v", dir, err)
	}
	sharedBrowser.mu.Lock()
	current, keep := sharedBrowser.current, sharedBrowser.keep
	sharedBrowser.mu.Unlock()
	if current != nil || keep {
		t.Errorf("after closing, shared browser recorded %t and kept %t, want neither", current != nil, keep)
	}
}

// TestBrowserShutdownHelperProcess blocks until killed when started by TestSharedBrowserShutdownKillsLeftovers or TestKillLeftoversFindsRewrittenCommandLines.
func TestBrowserShutdownHelperProcess(t *testing.T) {
	if os.Getenv("DEVFLOW_TEST_BROWSER_HELPER") != "1" {
		t.Skip("only runs as the helper process for TestSharedBrowserShutdownKillsLeftovers and TestKillLeftoversFindsRewrittenCommandLines")
	}
	if err := os.WriteFile(os.Getenv("DEVFLOW_TEST_BROWSER_READY"), []byte("ready"), 0o600); err != nil {
		t.Fatalf("failed to signal readiness: %v", err)
	}
	time.Sleep(time.Hour)
}

// TestSharedBrowserShutdownKillsLeftovers checks that closing the last test kills helper processes carrying its user data directory and removes the directory.
func TestSharedBrowserShutdownKillsLeftovers(t *testing.T) {
	rt := newRecordingTB(t)
	t.Cleanup(rt.runCleanups)
	ctx := New(rt)
	pid := browserProcess(t, ctx).Pid
	dir := currentSharedUserDataDir(t)
	if got := evaluate[int](t, ctx, "1+1"); got != 2 {
		t.Errorf("shared browser computed 1+1 = %d", got)
	}

	ready := filepath.Join(t.TempDir(), "ready")
	helper := exec.Command(os.Args[0], "-test.run=^TestBrowserShutdownHelperProcess$", "--", "--user-data-dir="+dir)
	helper.Env = append(os.Environ(), "DEVFLOW_TEST_BROWSER_HELPER=1", "DEVFLOW_TEST_BROWSER_READY="+ready)
	if err := helper.Start(); err != nil {
		t.Fatalf("failed to start helper process: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- helper.Wait()
	}()
	exited := false
	t.Cleanup(func() {
		if exited {
			return
		}
		_ = helper.Process.Kill()
		<-waitCh
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper process did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}

	rt.runCleanups()
	select {
	case <-waitCh:
		exited = true
	case <-time.After(2 * time.Second):
		t.Fatalf("helper process carrying %s survived browser shutdown", dir)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("user data directory %q still exists after shutdown: %v", dir, err)
	}
	if processAlive(pid) {
		t.Errorf("browser process %d is still running after shutdown", pid)
	}
	for _, msg := range rt.errorsSnapshot() {
		t.Errorf("unexpected test error recorded during shutdown: %s", msg)
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("unexpected Fatal recorded during shutdown: %s", msg)
	}
}

// TestBrowserStartRetriesAfterFailure checks that a browser failing once is started again and the retry succeeds.
func TestBrowserStartRetriesAfterFailure(t *testing.T) {
	realBrowser := realBrowserPath(t)
	attempts := filepath.Join(t.TempDir(), "attempts")
	marker := filepath.Join(t.TempDir(), "marker")
	script := writeScript(t, "flaky-browser", `#!/bin/sh
printf 'start\n' >> "$ATTEMPTS"
if [ ! -e "$MARKER" ]; then
  : > "$MARKER"
  echo "stub browser fails its first start" >&2
  exit 1
fi
exec "$REAL_BROWSER" "$@"
`)
	t.Setenv("ATTEMPTS", attempts)
	t.Setenv("MARKER", marker)
	t.Setenv("REAL_BROWSER", realBrowser)
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)

	rt := newRecordingTB(t)
	defer rt.runCleanups()
	ctx := New(rt)
	data, err := os.ReadFile(attempts)
	if err != nil {
		t.Fatalf("failed to read startup record: %v", err)
	}
	if got := strings.Count(string(data), "start\n"); got != 2 {
		t.Errorf("stub browser was started %d times, want 2", got)
	}
	if got := evaluate[int](t, ctx, "1+1"); got != 2 {
		t.Errorf("after retry succeeded, computed 1+1 = %d", got)
	}
	for _, msg := range rt.errorsSnapshot() {
		t.Errorf("unexpected test error recorded: %s", msg)
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("unexpected Fatal recorded: %s", msg)
	}
}

// TestBrowserStartTimeoutReportsTwoAttempts checks that a browser hanging at startup is killed, tried twice, and reported with its output.
func TestBrowserStartTimeoutReportsTwoAttempts(t *testing.T) {
	setStartupTimeout(t, 500*time.Millisecond)
	pidFile := filepath.Join(t.TempDir(), "pids")
	script := writeScript(t, "hanging-browser", `#!/bin/sh
echo "$$" >> "$PIDS"
echo "stub browser hangs during startup" >&2
exec sleep 60
`)
	t.Setenv("PIDS", pidFile)
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)

	stopped := callNewExpectingFatal(t)
	for _, want := range []string{"failed to start browser after two attempts", "startup timed out", "stub browser hangs during startup"} {
		if !strings.Contains(stopped.message, want) {
			t.Errorf("error message is missing %q: %s", want, stopped.message)
		}
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("failed to read browser PID: %v", err)
	}
	pids := strings.Fields(string(data))
	if len(pids) != 2 {
		t.Errorf("stub browser was started %d times, want 2: %v", len(pids), pids)
	}
	for _, text := range pids {
		pid, err := strconv.Atoi(text)
		if err != nil {
			t.Errorf("invalid PID %q: %v", text, err)
			continue
		}
		if processAlive(pid) {
			t.Errorf("timed-out browser process %d was not killed", pid)
		}
	}
}

// TestBrowserStartTimeoutKillsChildProcesses checks that a startup timeout terminates browser helper processes that share the user data directory before removing it.
func TestBrowserStartTimeoutKillsChildProcesses(t *testing.T) {
	dir := t.TempDir()
	childPids := filepath.Join(dir, "children")
	mainPids := filepath.Join(dir, "mains")
	userDirs := filepath.Join(dir, "user-data-dirs")
	child := writeScript(t, "child-browser", "#!/bin/sh\nwhile :; do sleep 1; done\n")
	parent := writeScript(t, "parent-browser", `#!/bin/sh
data_dir=""
for arg in "$@"; do
  case "$arg" in
    --user-data-dir=*) data_dir="$arg" ;;
  esac
done
printf '%s\n' "${data_dir#--user-data-dir=}" >> "$USER_DIRS"
"$CHILD_BROWSER" "$data_dir" >/dev/null 2>&1 &
echo "$!" >> "$CHILD_PIDS"
echo "$$" >> "$MAIN_PIDS"
echo "stub browser hangs during startup" >&2
exec sleep 60
`)
	t.Setenv("CI", "true")
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", parent)
	t.Setenv("CHILD_BROWSER", child)
	t.Setenv("CHILD_PIDS", childPids)
	t.Setenv("MAIN_PIDS", mainPids)
	t.Setenv("USER_DIRS", userDirs)
	setStartupTimeout(t, 500*time.Millisecond)
	t.Cleanup(func() {
		for _, path := range []string{mainPids, childPids} {
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			for _, field := range strings.Fields(string(data)) {
				pid, err := strconv.Atoi(field)
				if err == nil && processAlive(pid) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})

	stopped := callNewExpectingFatal(t)
	if !strings.Contains(stopped.message, "failed to start browser after two attempts") || !strings.Contains(stopped.message, "startup timed out") {
		t.Fatalf("error should report the startup timeout: %s", stopped.message)
	}

	mains := readPIDs(t, mainPids)
	children := readPIDs(t, childPids)
	dirs := readLines(t, userDirs)
	all := append(slices.Clone(mains), children...)
	if len(mains) != 2 || len(children) != 2 || len(dirs) != 2 {
		t.Fatalf("stub recorded mains=%v children=%v user dirs=%v, want two of each", mains, children, dirs)
	}
	for _, pid := range all {
		if processAlive(pid) {
			t.Errorf("browser process %d survived startup timeout", pid)
		}
	}
	for _, d := range dirs {
		if _, err := os.Stat(d); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("user data directory %q still exists after startup timeout: %v", d, err)
		}
	}
}

// TestBrowserStartWaiterRetriesAfterSharedFailure checks that a New call waiting on a shared start that fails gets its own retry and succeeds when a later start works.
func TestBrowserStartWaiterRetriesAfterSharedFailure(t *testing.T) {
	realBrowser := realBrowserPath(t)
	dir := t.TempDir()
	starts := filepath.Join(dir, "starts")
	script := writeScript(t, "recovers-on-third-start", `#!/bin/sh
echo "start $$" >> "$STARTS"
n=$(wc -l < "$STARTS")
if [ "$n" -le 2 ]; then
  echo "stub browser $$ hangs during startup" >&2
  exec sleep 60
fi
sleep 3
exec "$REAL_BROWSER" "$@"
`)
	t.Setenv("CI", "true")
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
	t.Setenv("STARTS", starts)
	t.Setenv("REAL_BROWSER", realBrowser)
	const timeout = 2 * time.Second
	setStartupTimeout(t, timeout)
	pool := &cleanupPool{}
	t.Cleanup(pool.run)

	firstCh := make(chan newOutcome, 1)
	go callNewAsync(t, pool, firstCh)
	waitForStarts(t, starts, 1)
	waitForStarts(t, starts, 2)
	secondCh := make(chan newOutcome, 1)
	go callNewAsync(t, pool, secondCh)
	waitForSharedWaiter(t, starts, 2)
	startupTimeoutNanos.Store(0)
	first := receiveNewOutcome(t, firstCh, "first", 75*time.Second)
	second := receiveNewOutcome(t, secondCh, "second", 75*time.Second)

	startCount := readStartCount(t, starts)
	t.Logf("browser starts=%d; first fatal=%q; second fatal=%q", startCount, first.stopped.message, second.stopped.message)
	if startCount != 3 {
		t.Errorf("browser was started %d times, want 3", startCount)
	}
	for _, want := range []string{"failed to start browser after two attempts", "startup timed out (2s)", "first:", "second:", "stub browser"} {
		if !strings.Contains(first.stopped.message, want) {
			t.Errorf("first New error is missing %q: %s", want, first.stopped.message)
		}
	}
	if second.stopped.message != "" {
		t.Errorf("second New failed even though a later start succeeded: %s", second.stopped.message)
	}
	if second.ctx == nil {
		t.Fatal("second New returned no context")
	}
	if got := evaluate[int](t, second.ctx, "1+1"); got != 2 {
		t.Errorf("second context computed 1+1 = %d", got)
	}
	first.rt.runCleanups()
	second.rt.runCleanups()
	for _, msg := range first.rt.errorsSnapshot() {
		t.Errorf("first test recorded unexpected error: %s", msg)
	}
	if fatals := first.rt.fatalsSnapshot(); len(fatals) != 1 || fatals[0] != first.stopped.message {
		t.Errorf("first test recorded fatals %v, want only %q", fatals, first.stopped.message)
	}
	for _, msg := range second.rt.errorsSnapshot() {
		t.Errorf("second test recorded unexpected error: %s", msg)
	}
	for _, msg := range second.rt.fatalsSnapshot() {
		t.Errorf("second test recorded unexpected Fatal: %s", msg)
	}
}

// TestBrowserStartWaiterCountsSharedAttemptFailures checks that a New call waiting on a failed shared attempt counts that failure and fails after at most two attempts.
func TestBrowserStartWaiterCountsSharedAttemptFailures(t *testing.T) {
	setStartupTimeout(t, 2*time.Second)
	dir := t.TempDir()
	starts := filepath.Join(dir, "starts")
	script := writeScript(t, "always-hanging-browser", `#!/bin/sh
echo "start $$" >> "$STARTS"
echo "stub browser $$ hangs during startup" >&2
exec sleep 60
`)
	t.Setenv("STARTS", starts)
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
	pool := &cleanupPool{}
	t.Cleanup(pool.run)

	firstCh := make(chan newOutcome, 1)
	go callNewAsync(t, pool, firstCh)
	waitForStarts(t, starts, 1)
	secondCh := make(chan newOutcome, 1)
	go callNewAsync(t, pool, secondCh)
	waitForSharedWaiter(t, starts, 1)
	first := receiveNewOutcome(t, firstCh, "first", 30*time.Second)
	second := receiveNewOutcome(t, secondCh, "second", 30*time.Second)

	t.Logf("browser starts=%d; first fatal=%q; second fatal=%q", readStartCount(t, starts), first.stopped.message, second.stopped.message)
	if got := readStartCount(t, starts); got != 2 {
		t.Errorf("browser was started %d times, want 2", got)
	}
	for _, tc := range []struct {
		name string
		o    newOutcome
	}{
		{"first", first},
		{"second", second},
	} {
		for _, want := range []string{"failed to start browser after two attempts", "startup timed out", "first:", "second:", "stub browser"} {
			if !strings.Contains(tc.o.stopped.message, want) {
				t.Errorf("%s New error is missing %q: %s", tc.name, want, tc.o.stopped.message)
			}
		}
		tc.o.rt.runCleanups()
		for _, msg := range tc.o.rt.errorsSnapshot() {
			t.Errorf("%s test recorded unexpected error: %s", tc.name, msg)
		}
		if fatals := tc.o.rt.fatalsSnapshot(); len(fatals) != 1 || fatals[0] != tc.o.stopped.message {
			t.Errorf("%s test recorded fatals %v, want only %q", tc.name, fatals, tc.o.stopped.message)
		}
	}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read %s: %v", path, err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func readPIDs(t *testing.T, path string) []int {
	t.Helper()
	var pids []int
	for _, line := range readLines(t, path) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatalf("invalid PID %q in %s: %v", line, path, err)
		}
		pids = append(pids, pid)
	}
	return pids
}

// TestBrowserExitFailsCurrentTestsAndNextNewRestarts checks that a browser exiting mid-test fails current tests with the reason and a later New starts a new process.
func TestBrowserExitFailsCurrentTestsAndNextNewRestarts(t *testing.T) {
	firstTB := newRecordingTB(t)
	secondTB := newRecordingTB(t)
	defer firstTB.runCleanups()
	defer secondTB.runCleanups()

	first := New(firstTB)
	second := New(secondTB)
	oldProc := browserProcess(t, first)
	oldPID := oldProc.Pid
	if got := browserProcess(t, second).Pid; got != oldPID {
		t.Fatalf("two tests should share a browser process: %d != %d", got, oldPID)
	}
	if err := oldProc.Kill(); err != nil {
		t.Fatalf("failed to end browser process: %v", err)
	}

	firstTB.waitErrorContaining(t, "browser process exited unexpectedly")
	secondTB.waitErrorContaining(t, "browser process exited unexpectedly")
	for _, msg := range append(firstTB.errorsSnapshot(), secondTB.errorsSnapshot()...) {
		if !strings.Contains(msg, "browser process exited unexpectedly") || !strings.Contains(msg, "killed") {
			t.Errorf("error message does not state the exit reason: %s", msg)
		}
	}

	thirdTB := newRecordingTB(t)
	defer thirdTB.runCleanups()
	third := New(thirdTB)
	thirdProc := browserProcess(t, third)
	if thirdProc.Pid == oldPID {
		t.Errorf("New after browser exit still uses old process %d", oldPID)
	}
	if got := evaluate[int](t, third, "1+1"); got != 2 {
		t.Errorf("new browser computed 1+1 = %d", got)
	}

	firstTB.runCleanups()
	secondTB.runCleanups()
	if got := evaluate[int](t, third, "2+2"); got != 4 {
		t.Errorf("cleaning up old test affected new browser, 2+2 = %d", got)
	}
	for _, msg := range thirdTB.errorsSnapshot() {
		t.Errorf("new test recorded unexpected error: %s", msg)
	}
	for _, msg := range thirdTB.fatalsSnapshot() {
		t.Errorf("new test recorded unexpected Fatal: %s", msg)
	}
}

func setStartupTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := startupTimeoutNanos.Swap(int64(d))
	t.Cleanup(func() {
		startupTimeoutNanos.Store(old)
	})
}

func realBrowserPath(t testing.TB) string {
	t.Helper()
	if path := os.Getenv("PUPPETEER_EXECUTABLE_PATH"); path != "" {
		// Stub browsers exec this path from the browser directory, so a relative path is resolved here; a bare name is left to the PATH search.
		if filepath.Base(path) != path {
			abs, err := filepath.Abs(path)
			if err != nil {
				t.Fatalf("failed to resolve PUPPETEER_EXECUTABLE_PATH %q: %v", path, err)
			}
			return abs
		}
		return path
	}
	for _, candidate := range []string{
		"headless_shell",
		"headless-shell",
		"chromium",
		"chromium-browser",
		"google-chrome",
		"google-chrome-stable",
		"chrome",
		"/usr/bin/google-chrome",
		"/snap/bin/chromium",
	} {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	t.Fatal("cannot find a browser; set the PUPPETEER_EXECUTABLE_PATH environment variable")
	return ""
}

func currentSharedUserDataDir(t testing.TB) string {
	t.Helper()
	sharedBrowser.mu.Lock()
	defer sharedBrowser.mu.Unlock()
	if sharedBrowser.current == nil {
		t.Fatal("shared browser is not running")
	}
	return sharedBrowser.current.userDataDir
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
