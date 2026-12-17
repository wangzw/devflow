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
		t.Fatal("页面脚本没有执行")
	}
	assertLog := func(want ...string) {
		t.Helper()
		got := evaluate[[]string](t, ctx, "window.log")
		if !slices.Equal(got, want) {
			t.Fatalf("log = %v，应为 %v", got, want)
		}
	}
	assertLog()
	if err := Advance(ctx, -time.Millisecond); err == nil {
		t.Error("Advance 对负时长应当返回错误")
	}

	if err := Advance(ctx, 20*time.Millisecond); err != nil {
		t.Fatalf("Advance(20ms)：%v", err)
	}
	assertLog("a", "nested", "tick")

	if err := Advance(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("Advance(10ms)：%v", err)
	}
	assertLog("a", "nested", "tick", "b")

	if err := Advance(ctx, 50*time.Millisecond); err != nil {
		t.Fatalf("Advance(50ms)：%v", err)
	}
	assertLog("a", "nested", "tick", "b", "tick", "tick", "stop")

	if err := Advance(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("Advance(10ms)：%v", err)
	}
	assertLog("a", "nested", "tick", "b", "tick", "tick", "stop")

	navigate(t, ctx, srv.URL+"/csp")
	assertLog()
	if err := Advance(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("Advance(10ms)：%v", err)
	}
	assertLog("csp")

	navigate(t, ctx, srv.URL+"/microtasks")
	assertLog()
	if err := Advance(ctx, 100*time.Millisecond); err != nil {
		t.Fatalf("Advance(100ms)：%v", err)
	}
	assertLog("a", "after-await", "b", "nested")
}

// TestAdvanceWithoutManualTimers checks that the browser keeps native timers and rejects Advance without WithManualTimers.
func TestAdvanceWithoutManualTimers(t *testing.T) {
	t.Parallel()
	if err := Advance(context.Background(), time.Second); err == nil {
		t.Error("Advance 对不是 browser.New 返回的 context 应当返回错误")
	}
	ctx := New(t)
	if err := Advance(ctx, time.Second); err == nil {
		t.Error("Advance 在未启用 WithManualTimers 时应当返回错误")
	}
	fired, err := chromedp.Run(ctx, chromedp.Evaluate[bool](
		`new Promise(resolve => setTimeout(() => resolve(true), 10))`,
		chromedp.EvalAwaitPromise,
	))
	if err != nil {
		t.Fatalf("页面原生 setTimeout：%v", err)
	}
	if !fired {
		t.Error("页面原生 setTimeout 没有触发")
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
			t.Errorf("记录到意外的测试错误：%s", msg)
		}
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("记录到意外的 Fatal：%s", msg)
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
		t.Fatal("Advance 应当返回计时器回调抛出的异常")
	}
	if !strings.Contains(err.Error(), "timer boom") {
		t.Errorf("Advance 返回 %q，应包含 timer boom", err)
	}
	for _, msg := range rt.errorsSnapshot() {
		if !strings.Contains(msg, "timer boom") {
			t.Errorf("记录到意外的测试错误：%s", msg)
		}
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("记录到意外的 Fatal：%s", msg)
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
				t.Errorf("第 %d 次记录到意外的测试错误：%s", i+1, msg)
			}
		}
		for _, msg := range rt.fatalsSnapshot() {
			t.Errorf("第 %d 次记录到意外的 Fatal：%s", i+1, msg)
		}
		if !reported {
			lost++
		}
	}
	if lost > 0 {
		t.Errorf("%d of 20 次 async 回调异常没有报告（err 和清理后的错误均没有 async boom）", lost)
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
		t.Error("内联脚本不应执行")
	}
	rt.runCleanups()
	for _, msg := range rt.errorsSnapshot() {
		if !strings.Contains(msg, "Content Security Policy") {
			t.Errorf("记录到意外的测试错误：%s", msg)
		}
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("记录到意外的 Fatal：%s", msg)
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
		t.Fatal("页面没有触发内容安全策略违规")
	}
	if ran := evaluate[bool](t, ctx, "window.inlineRan === true"); ran {
		t.Error("内联脚本不应执行")
	}
	rt.runCleanups()
	for _, msg := range rt.errorsSnapshot() {
		t.Errorf("AllowCSPViolations 下不应记录错误：%s", msg)
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("记录到意外的 Fatal：%s", msg)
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
				t.Skip("以 root 运行时 chromedp 自己会加 --no-sandbox")
			}
			argsPath := filepath.Join(t.TempDir(), "args.txt")
			t.Setenv("DEVFLOW_TEST_BROWSER_ARGS", argsPath)
			script := writeScript(t, "record-args", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$DEVFLOW_TEST_BROWSER_ARGS\"\nexit 1\n")
			t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
			callNewExpectingFatal(t)
			data, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatalf("读取浏览器参数失败：%v", err)
			}
			args := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(args) == 0 || args[0] == "" {
				t.Fatal("浏览器没有收到任何参数")
			}
			if got := slices.Contains(args, "--no-sandbox"); got != tc.want {
				t.Errorf("CI=%q 时参数里含 --no-sandbox 为 %v，应为 %v：%v", tc.value, got, tc.want, args)
			}
			for _, flag := range []string{"--disable-gpu", "--disable-dev-shm-usage"} {
				if !slices.Contains(args, flag) {
					t.Errorf("启动参数里缺少 %s：%v", flag, args)
				}
			}
		})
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
		t.Fatalf("New 应当以 Fatal 失败，实际为 %v", recovered)
	}
	if !strings.Contains(stopped.message, "PUPPETEER_EXECUTABLE_PATH") {
		t.Errorf("错误信息里没有 PUPPETEER_EXECUTABLE_PATH：%s", stopped.message)
	}
}

// TestSandboxFailureSuggestsWorkaround checks that a browser failing to start its sandbox reports the sandbox and a workable remedy rather than asking for the browser path.
func TestSandboxFailureSuggestsWorkaround(t *testing.T) {
	script := writeScript(t, "no-sandbox-browser", "#!/bin/sh\nprintf '%s\\n' 'No usable sandbox! If you are running on Ubuntu 23.10+' >&2\nexit 1\n")
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
	stopped := callNewExpectingFatal(t)
	if !strings.Contains(stopped.message, "No usable sandbox") {
		t.Errorf("错误信息应保留启动错误：%s", stopped.message)
	}
	if !strings.Contains(stopped.message, "沙箱") {
		t.Errorf("错误信息应说明沙箱起不来：%s", stopped.message)
	}
	if !strings.Contains(stopped.message, "CI=true") && !strings.Contains(stopped.message, "--no-sandbox") {
		t.Errorf("错误信息应给出可行的办法：%s", stopped.message)
	}
	if strings.Contains(stopped.message, "PUPPETEER_EXECUTABLE_PATH") {
		t.Errorf("沙箱失败不应让人去设置 PUPPETEER_EXECUTABLE_PATH：%s", stopped.message)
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
		t.Errorf("两个同时运行的测试应共用一个浏览器进程：%d != %d", firstPID, secondPID)
	}

	verifyParallelBrowser(t, first, "first", srv.URL+"/?name=first")
	verifyParallelBrowser(t, second, "second", srv.URL+"/?name=second")
	if got := cacheLoads.Load(); got != 2 {
		t.Errorf("两个测试共用了 HTTP 缓存：/cached.js 只被请求了 %d 次，应为 2 次", got)
	}

	if _, err := chromedp.Run(first, chromedp.Evaluate[chromedp.Void](`localStorage.setItem("owner", "first")`)); err != nil {
		t.Fatalf("写入 localStorage：%v", err)
	}
	if got := evaluate[string](t, second, `localStorage.getItem("owner") || ""`); got != "" {
		t.Errorf("另一个测试读到了 localStorage 值 %q", got)
	}
	if got := evaluate[string](t, first, `localStorage.getItem("owner") || ""`); got != "first" {
		t.Errorf("写入的 localStorage 值 = %q，应为 first", got)
	}

	if _, err := chromedp.Run(first, chromedp.Evaluate[chromedp.Void](`document.cookie = "owner=first; path=/"`)); err != nil {
		t.Fatalf("写入 Cookie：%v", err)
	}
	if got := evaluate[string](t, second, `document.cookie`); got != "" {
		t.Errorf("另一个测试读到了 Cookie %q", got)
	}
	if got := evaluate[string](t, first, `document.cookie`); !strings.Contains(got, "owner=first") {
		t.Errorf("写入的 Cookie = %q，应包含 owner=first", got)
	}

	navigate(t, first, srv.URL+"/csp")
	firstTB.waitErrorContaining(t, "Content Security Policy")
	_ = evaluate[int](t, second, "1")
	for _, msg := range secondTB.errorsSnapshot() {
		if strings.Contains(msg, "Content Security Policy") {
			t.Errorf("另一个测试收到了第一个页面的 CSP 违规：%s", msg)
		}
	}

	navigate(t, first, srv.URL+"/boom?message=first+page+boom")
	firstTB.waitErrorContaining(t, "first page boom")
	_ = evaluate[int](t, second, "1")
	for _, msg := range secondTB.errorsSnapshot() {
		if strings.Contains(msg, "first page boom") {
			t.Errorf("另一个测试收到了第一个页面的异常：%s", msg)
		}
	}

	navigate(t, second, srv.URL+"/boom?message=second+page+boom")
	secondTB.waitErrorContaining(t, "second page boom")
	_ = evaluate[int](t, first, "1")

	firstTB.runCleanups()
	secondTB.runCleanups()
	for _, msg := range firstTB.errorsSnapshot() {
		if !strings.Contains(msg, "first page boom") && !strings.Contains(msg, "Content Security Policy") {
			t.Errorf("第一个测试记录到意外的错误：%s", msg)
		}
	}
	for _, msg := range secondTB.errorsSnapshot() {
		if !strings.Contains(msg, "second page boom") {
			t.Errorf("第二个测试记录到意外的错误：%s", msg)
		}
	}
	for _, msg := range firstTB.fatalsSnapshot() {
		t.Errorf("第一个测试记录到意外的 Fatal：%s", msg)
	}
	for _, msg := range secondTB.fatalsSnapshot() {
		t.Errorf("第二个测试记录到意外的 Fatal：%s", msg)
	}
}

func browserProcess(t *testing.T, ctx context.Context) *os.Process {
	t.Helper()
	c := chromedp.FromContext(ctx)
	if c == nil || c.Browser == nil || c.Browser.Process() == nil {
		t.Fatal("New 返回的 context 没有浏览器进程")
	}
	return c.Browser.Process()
}

func verifyParallelBrowser(t *testing.T, ctx context.Context, name, url string) {
	t.Helper()
	navigate(t, ctx, url)
	script := fmt.Sprintf(`window.fired = []; setTimeout(() => window.fired.push(%s), 100)`, strconv.Quote(name))
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[chromedp.Void](script)); err != nil {
		t.Fatalf("Evaluate：%v", err)
	}
	if title := evaluate[string](t, ctx, "document.title"); title != name {
		t.Fatalf("title = %q，应为 %q", title, name)
	}
	if err := Advance(ctx, 50*time.Millisecond); err != nil {
		t.Fatalf("Advance(50ms)：%v", err)
	}
	if fired := evaluate[[]string](t, ctx, "window.fired"); len(fired) != 0 {
		t.Fatalf("提前触发的计时器：%v", fired)
	}
	if err := Advance(ctx, 50*time.Millisecond); err != nil {
		t.Fatalf("Advance(50ms)：%v", err)
	}
	if fired := evaluate[[]string](t, ctx, "window.fired"); !slices.Equal(fired, []string{name}) {
		t.Fatalf("fired = %v，应为 [%s]", fired, name)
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
		t.Fatalf("New 应当以 Fatal 失败，实际为 %v", recovered)
	}
	return stopped
}

func navigate(t testing.TB, ctx context.Context, url string) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.Navigate(url)); err != nil {
		t.Fatalf("打开 %s 失败：%v", url, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ready := fmt.Sprintf(`location.href === new URL(%s, location.href).href && document.readyState === "complete"`, strconv.Quote(url))
	if err := WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Evaluate[bool](ready))
	}); err != nil {
		t.Fatalf("等待 %s 加载完成失败：%v", url, err)
	}
}

func evaluate[T any](t testing.TB, ctx context.Context, expr string) T {
	t.Helper()
	value, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr))
	if err != nil {
		t.Fatalf("Evaluate %q：%v", expr, err)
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
			t.Fatalf("等不到包含 %q 的异常，已记录：%v", want, r.errorsSnapshot())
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
			t.Fatalf("第 %d 个 New 没有返回 context", i)
		}
		got := browserProcess(t, r.ctx).Pid
		if i == 0 {
			pid = got
			continue
		}
		if got != pid {
			t.Errorf("第 %d 个 New 启动了另一个浏览器进程 %d，前面是 %d", i, got, pid)
		}
	}
	for i, r := range results {
		if got := evaluate[int](t, r.ctx, fmt.Sprintf("%d+1", i)); got != i+1 {
			t.Errorf("第 %d 个 context 计算 %d+1 = %d", i, i, got)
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
		t.Fatalf("共享浏览器进程 %d 没有在运行", pid)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("共享浏览器的用户数据目录不可用：%v", err)
	}

	firstTB.runCleanups()
	if !processAlive(pid) {
		t.Error("还有测试在用浏览器，进程却已退出")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("还有测试在用浏览器，用户数据目录已不存在：%v", err)
	}

	secondTB.runCleanups()
	if processAlive(pid) {
		t.Errorf("全部测试结束后浏览器进程 %d 仍在运行", pid)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("全部测试结束后用户数据目录 %q 仍存在：%v", dir, err)
	}
	sharedBrowser.mu.Lock()
	current := sharedBrowser.current
	sharedBrowser.mu.Unlock()
	if current != nil {
		t.Error("全部测试结束后仍记录着共享浏览器")
	}

	thirdTB := newRecordingTB(t)
	defer thirdTB.runCleanups()
	third := New(thirdTB)
	thirdProc := browserProcess(t, third)
	thirdDir := currentSharedUserDataDir(t)
	if thirdDir == dir {
		t.Errorf("再次 New 复用了已删除的用户数据目录 %q", dir)
	}
	if !processAlive(thirdProc.Pid) {
		t.Fatal("再次 New 没有启动新的浏览器进程")
	}
	if got := evaluate[int](t, third, "2+2"); got != 4 {
		t.Errorf("再次启动的浏览器计算 2+2 = %d", got)
	}
	thirdTB.runCleanups()
	if processAlive(thirdProc.Pid) {
		t.Errorf("再次启动的浏览器进程 %d 在清理后仍在运行", thirdProc.Pid)
	}
	if _, err := os.Stat(thirdDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("再次启动的用户数据目录 %q 在清理后仍存在：%v", thirdDir, err)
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
		t.Fatalf("读取启动记录失败：%v", err)
	}
	if got := strings.Count(string(data), "start\n"); got != 2 {
		t.Errorf("替身浏览器被启动了 %d 次，应为 2 次", got)
	}
	if got := evaluate[int](t, ctx, "1+1"); got != 2 {
		t.Errorf("重试成功后计算 1+1 = %d", got)
	}
	for _, msg := range rt.errorsSnapshot() {
		t.Errorf("记录到意外的测试错误：%s", msg)
	}
	for _, msg := range rt.fatalsSnapshot() {
		t.Errorf("记录到意外的 Fatal：%s", msg)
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
	for _, want := range []string{"试了两次", "启动超时", "stub browser hangs during startup"} {
		if !strings.Contains(stopped.message, want) {
			t.Errorf("错误信息缺少 %q：%s", want, stopped.message)
		}
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("读取浏览器进程号失败：%v", err)
	}
	pids := strings.Fields(string(data))
	if len(pids) != 2 {
		t.Errorf("替身浏览器被启动了 %d 次，应为 2 次：%v", len(pids), pids)
	}
	for _, text := range pids {
		pid, err := strconv.Atoi(text)
		if err != nil {
			t.Errorf("进程号 %q 无效：%v", text, err)
			continue
		}
		if processAlive(pid) {
			t.Errorf("启动超时的浏览器进程 %d 没有被关掉", pid)
		}
	}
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
		t.Fatalf("两个测试应共用浏览器进程：%d != %d", got, oldPID)
	}
	if err := oldProc.Kill(); err != nil {
		t.Fatalf("结束浏览器进程失败：%v", err)
	}

	firstTB.waitErrorContaining(t, "浏览器进程中途退出")
	secondTB.waitErrorContaining(t, "浏览器进程中途退出")
	for _, msg := range append(firstTB.errorsSnapshot(), secondTB.errorsSnapshot()...) {
		if !strings.Contains(msg, "浏览器进程中途退出") || !strings.Contains(msg, "killed") {
			t.Errorf("错误信息没有写明退出原因：%s", msg)
		}
	}

	thirdTB := newRecordingTB(t)
	defer thirdTB.runCleanups()
	third := New(thirdTB)
	thirdProc := browserProcess(t, third)
	if thirdProc.Pid == oldPID {
		t.Errorf("浏览器退出后再次 New 仍使用旧进程 %d", oldPID)
	}
	if got := evaluate[int](t, third, "1+1"); got != 2 {
		t.Errorf("新浏览器计算 1+1 = %d", got)
	}

	firstTB.runCleanups()
	secondTB.runCleanups()
	if got := evaluate[int](t, third, "2+2"); got != 4 {
		t.Errorf("清理旧测试影响了新浏览器，2+2 = %d", got)
	}
	for _, msg := range thirdTB.errorsSnapshot() {
		t.Errorf("新测试记录到意外的错误：%s", msg)
	}
	for _, msg := range thirdTB.fatalsSnapshot() {
		t.Errorf("新测试记录到意外的 Fatal：%s", msg)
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
	t.Fatal("找不到浏览器，请设置环境变量 PUPPETEER_EXECUTABLE_PATH")
	return ""
}

func currentSharedUserDataDir(t testing.TB) string {
	t.Helper()
	sharedBrowser.mu.Lock()
	defer sharedBrowser.mu.Unlock()
	if sharedBrowser.current == nil {
		t.Fatal("共享浏览器没有运行")
	}
	return sharedBrowser.current.userDataDir
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
