// Package browser runs headless Chrome for page tests and shares one browser process among the tests of a process.
package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	timerKey = "devflow.testkit.browser.timers"

	// Chromium startup on the CI runner has stalled for about 25 seconds before making progress.
	defaultStartupTimeout = 60 * time.Second
	startTimeoutMargin    = 5 * time.Second
	startupAttempts       = 2
	closeTimeout          = 10 * time.Second
	outputLimit           = 64 << 10
	removeDirAttempts     = 20
	removeDirDelay        = 25 * time.Millisecond

	// browserTempDirName is the browser's TMPDIR relative to the browser directory; it must be a name found nowhere else, so a process running in another directory fails instead of writing there.
	browserTempDirName   = "devflow-browser-tmpdir"
	browserConfigDirName = "devflow-browser-config"
)

// startupTimeoutNanos sets the browser start timeout in nanoseconds; zero uses defaultStartupTimeout.
var startupTimeoutNanos atomic.Int64

func startupTimeout() time.Duration {
	if n := startupTimeoutNanos.Load(); n > 0 {
		return time.Duration(n)
	}
	return defaultStartupTimeout
}

// timerScript replaces the page's timers with a virtual clock that only Advance moves forward;
// it runs on every new document before the page's own scripts.
const timerScript = `(() => {
  const key = Symbol.for("devflow.testkit.browser.timers");
  if (globalThis[key]) {
    return;
  }
  const state = {
    now: 0,
    nextId: 1,
    timers: new Map(),
  };

  function delayOf(value) {
    const ms = Number(value);
    if (!Number.isFinite(ms) || ms < 0) {
      return 0;
    }
    return Math.trunc(ms);
  }

  function add(handler, delay, args, repeat) {
    let ms = delayOf(delay);
    if (repeat && ms < 1) {
      // A zero interval would never let Advance finish.
      ms = 1;
    }
    const id = state.nextId++;
    state.timers.set(id, {
      id: id,
      handler: handler,
      args: args,
      delay: ms,
      due: state.now + ms,
      repeat: repeat,
    });
    return id;
  }

  function invoke(timer) {
    if (typeof timer.handler !== "function") {
      throw new TypeError("timer handler is not a function");
    }
    timer.handler.apply(globalThis, timer.args);
  }

  function clear(id) {
    state.timers.delete(Number(id));
  }

  function manualSetTimeout(handler, delay, ...args) {
    return add(handler, delay, args, false);
  }

  function manualSetInterval(handler, delay, ...args) {
    return add(handler, delay, args, true);
  }

  state.advance = async function advance(delta) {
    const target = state.now + delta;
    let ran = 0;
    let failed = false;
    let failure = null;
    for (;;) {
      let next = null;
      for (const timer of state.timers.values()) {
        if (timer.due > target) {
          continue;
        }
        if (next === null || timer.due < next.due || (timer.due === next.due && timer.id < next.id)) {
          next = timer;
        }
      }
      if (next === null) {
        break;
      }
      ran += 1;
      if (ran > 1000000) {
        throw new Error("manual timers did not finish in Advance");
      }
      state.now = next.due;
      if (next.repeat) {
        next.due += next.delay;
      } else {
        state.timers.delete(next.id);
      }
      try {
        invoke(next);
      } catch (err) {
        if (!failed) {
          failed = true;
          failure = err instanceof Error ? err : new Error(String(err));
        }
      }
      // Yield enough microtask turns that promise chains started by the callback finish before the next timer is chosen.
      for (let turn = 0; turn < 32; turn++) {
        await null;
      }
    }
    state.now = target;
    if (failed) {
      throw failure;
    }
    return ran;
  };

  globalThis.setTimeout = manualSetTimeout;
  globalThis.setInterval = manualSetInterval;
  globalThis.clearTimeout = clear;
  globalThis.clearInterval = clear;
  globalThis[key] = state;
})();`

type options struct {
	manualTimers       bool
	allowCSPViolations bool
}

// Option configures a browser created by New.
type Option func(*options)

// WithManualTimers makes the page's setTimeout and setInterval fire only when Advance is called.
func WithManualTimers() Option {
	return func(o *options) {
		o.manualTimers = true
	}
}

// AllowCSPViolations makes Content Security Policy violations reported by the page not fail the test.
func AllowCSPViolations() Option {
	return func(o *options) {
		o.allowCSPViolations = true
	}
}

type state struct {
	tb       testing.TB
	manual   bool
	allowCSP bool
	closed   atomic.Bool

	mu       sync.Mutex
	finished bool
}

type contextKey struct{}

type browserProc struct {
	rootCtx      context.Context
	rootCancel   context.CancelFunc
	parentCancel context.CancelFunc
	output       *outputBuffer
	userDataDir  string
	lost         <-chan struct{}
	closing      atomic.Bool
	dead         atomic.Bool
	watchOnce    sync.Once
	shutdownOnce sync.Once
	shutdownErr  error

	mu           sync.Mutex
	users        map[*state]struct{}
	pendingClose bool

	// exiting and closed are guarded by sharedBrowser.mu.
	exiting bool
	closed  bool
}

type startAttempt struct {
	done chan struct{}
	err  error
}

var sharedBrowser = struct {
	mu       sync.Mutex
	current  *browserProc
	starting *startAttempt
	waiting  int
	// keep leaves the current process running when its last context ends.
	keep bool
	// procs tracks every browser process of this test process until it has closed and stopped cleaning up.
	procs map[*browserProc]struct{}
	// changed is closed and replaced whenever procs changes so waiters can wait without polling.
	changed chan struct{}
}{
	procs:   make(map[*browserProc]struct{}),
	changed: make(chan struct{}),
}

func notifyProcsLocked() {
	close(sharedBrowser.changed)
	sharedBrowser.changed = make(chan struct{})
}

// Main runs the tests of m with the shared browser process kept open between tests, so tests that run one after another reuse one process instead of starting one each.
// It closes the process after the last test and returns the exit code of m.Run, or 1 when the tests passed but closing the browser failed.
func Main(m *testing.M) int {
	closeKept := keepOpenForMain()
	code := m.Run()
	if err := closeKept(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to close the shared browser: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

// keepOpenForMain keeps the shared process open like keepOpen, but its close forces every shared process to stop even when leaked contexts never release.
func keepOpenForMain() func() error {
	sharedBrowser.mu.Lock()
	sharedBrowser.keep = true
	sharedBrowser.mu.Unlock()
	return func() error {
		return closeShared(true)
	}
}

// keepOpen keeps the shared process running when its last context ends until the returned function is called; that function closes the process when no context uses it and otherwise records a pending close that the last context or Main finishes.
func keepOpen() func() error {
	sharedBrowser.mu.Lock()
	sharedBrowser.keep = true
	sharedBrowser.mu.Unlock()
	return func() error {
		return closeShared(false)
	}
}

func closeShared(force bool) error {
	sharedBrowser.mu.Lock()
	sharedBrowser.keep = false
	proc := sharedBrowser.current
	inUse := 0
	if proc != nil {
		proc.mu.Lock()
		inUse = len(proc.users)
		if inUse > 0 {
			proc.pendingClose = true
		}
		proc.mu.Unlock()
	}
	var toClose []*browserProc
	if force {
		for p := range sharedBrowser.procs {
			if p.exiting {
				continue
			}
			p.closing.Store(true)
			toClose = append(toClose, p)
		}
		sharedBrowser.current = nil
	} else if proc != nil && inUse == 0 {
		sharedBrowser.current = nil
		proc.closing.Store(true)
		toClose = []*browserProc{proc}
	}
	sharedBrowser.mu.Unlock()

	var errs []error
	if !force && proc != nil && inUse > 0 {
		errs = append(errs, fmt.Errorf("shared browser is still in use by %d test context(s)", inUse))
	}
	for _, p := range toClose {
		if closeErr := p.shutdown(); closeErr != nil {
			errs = append(errs, closeErr)
		}
	}
	waitForExiting()
	return errors.Join(errs...)
}

// waitForExiting waits until every process that closed, exited or is running the unexpected-exit handler has finished its cleanup.
func waitForExiting() {
	for {
		sharedBrowser.mu.Lock()
		pending := false
		for p := range sharedBrowser.procs {
			if p.exiting || p.closed || !p.alive() {
				pending = true
				break
			}
		}
		changed := sharedBrowser.changed
		sharedBrowser.mu.Unlock()
		if !pending {
			return
		}
		<-changed
	}
}

// New returns a chromedp context for t on the headless browser process shared by this test process and closes its page when t ends.
// The first live New starts the shared browser in a private directory under TMPDIR that is its user data directory and working directory and, on Linux, holds its temporary files and crash reports; the last live context closes the browser and removes that directory, and a later New starts a new process, except under Main, which closes the browser after the last test.
// Each New gets a separate browser context and page, so storage, cookies, cache, exception and Content Security Policy listeners, and manual timers belong only to that test.
// A failed or timed-out start is retried once; failure names both attempts and includes the browser output. If the browser exits while t uses it, t fails with the reason and a later New starts a new process.
// It uses PUPPETEER_EXECUTABLE_PATH when set and otherwise lets chromedp find a browser, failing t with a message that names the variable when no browser starts and names the sandbox when the sandbox cannot start.
// An uncaught page exception always fails t; a Content Security Policy violation fails t unless AllowCSPViolations is given.
func New(t testing.TB, opts ...Option) context.Context {
	t.Helper()
	var cfg options
	for _, opt := range opts {
		opt(&cfg)
	}
	st := &state{tb: t, manual: cfg.manualTimers, allowCSP: cfg.allowCSPViolations}

	proc, err := acquireShared(st)
	if err != nil {
		st.markFinished()
		fatalStartFailure(t, err)
		return nil
	}
	childCtx, _ := chromedp.NewContext(
		proc.rootCtx,
		chromedp.WithNewBrowserContext(),
		chromedp.WithListener(st.handleEvent),
	)
	steps := []chromedp.Action[chromedp.Void]{enableLog()}
	if cfg.manualTimers {
		steps = append(steps, installManualTimers())
	}
	if err := chromedp.Do(childCtx, steps...); err != nil {
		st.markFinished()
		_ = chromedp.Cancel(childCtx)
		if releaseErr := releaseShared(proc, st, false, false); releaseErr != nil {
			err = fmt.Errorf("%w; failed to close the shared browser: %w", err, releaseErr)
		}
		if proc.failed() {
			t.Fatalf("browser process exited unexpectedly: %v", err)
		}
		t.Fatalf("failed to create test page: %v", err)
		return nil
	}

	t.Cleanup(func() {
		// One round trip lets page exceptions and log entries already produced arrive before closed discards them.
		drainCtx, cancel := context.WithTimeout(childCtx, 2*time.Second)
		_, _ = chromedp.Run(drainCtx, chromedp.Evaluate[int]("1"))
		cancel()
		failed := t.Failed()
		terminating := panicking()
		st.markFinished()
		closeErr := chromedp.Cancel(childCtx)
		if closeErr != nil && !proc.failed() {
			t.Errorf("failed to close test page: %v", closeErr)
		}
		if err := releaseShared(proc, st, failed, terminating); err != nil {
			t.Errorf("failed to close browser: %v", err)
		}
	})
	return context.WithValue(childCtx, contextKey{}, st)
}

func fatalStartFailure(t testing.TB, err error) {
	if strings.Contains(err.Error(), "No usable sandbox") {
		t.Fatalf("%v; the browser sandbox cannot start. Set CI=true so the test harness passes --no-sandbox, or allow unprivileged users to create user namespaces", err)
		return
	}
	t.Fatalf("%v; set PUPPETEER_EXECUTABLE_PATH to the path of a Chrome or Chromium executable", err)
}

func acquireShared(st *state) (*browserProc, error) {
	var failures []error
	for len(failures) < startupAttempts {
		sharedBrowser.mu.Lock()
		if proc := sharedBrowser.current; proc != nil {
			if proc.alive() {
				proc.addUser(st)
				proc.watch()
				sharedBrowser.mu.Unlock()
				return proc, nil
			}
			sharedBrowser.current = nil
		}
		if pending := sharedBrowser.starting; pending != nil {
			sharedBrowser.waiting++
			sharedBrowser.mu.Unlock()
			<-pending.done
			sharedBrowser.mu.Lock()
			sharedBrowser.waiting--
			sharedBrowser.mu.Unlock()
			if pending.err != nil {
				failures = append(failures, pending.err)
			}
			continue
		}
		pending := &startAttempt{done: make(chan struct{})}
		sharedBrowser.starting = pending
		sharedBrowser.mu.Unlock()

		proc, err := startBrowserAttempt()

		sharedBrowser.mu.Lock()
		sharedBrowser.starting = nil
		if err == nil {
			sharedBrowser.current = proc
			sharedBrowser.procs[proc] = struct{}{}
			notifyProcsLocked()
			proc.addUser(st)
			proc.watch()
		}
		pending.err = err
		close(pending.done)
		sharedBrowser.mu.Unlock()
		if err != nil {
			failures = append(failures, err)
			continue
		}
		return proc, nil
	}
	return nil, startFailure(failures)
}

func releaseShared(proc *browserProc, st *state, failed, terminating bool) error {
	sharedBrowser.mu.Lock()
	proc.mu.Lock()
	delete(proc.users, st)
	remaining := len(proc.users)
	closeProc := false
	switch {
	case remaining == 0:
		if sharedBrowser.current == proc {
			if sharedBrowser.keep && !proc.pendingClose && !failed && !terminating {
				// The kept process stays alive for the next test.
			} else {
				sharedBrowser.current = nil
				closeProc = true
			}
		} else {
			closeProc = true
		}
	case terminating:
		// The test process is terminating through a panic, so clean up the process directory even if another context has not released yet.
		if sharedBrowser.current == proc {
			sharedBrowser.current = nil
		}
		closeProc = true
	}
	if closeProc {
		proc.closing.Store(true)
	}
	proc.mu.Unlock()
	sharedBrowser.mu.Unlock()
	if !closeProc {
		return nil
	}
	return proc.shutdown()
}

// panicking reports whether the current goroutine is unwinding through a panic; testing runs cleanup functions while a panicking test unwinds.
func panicking() bool {
	pcs := make([]uintptr, 32)
	n := goruntime.Callers(2, pcs)
	frames := goruntime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if frame.Function == "runtime.gopanic" {
			return true
		}
		if !more {
			return false
		}
	}
}

func startFailure(failures []error) error {
	if len(failures) == startupAttempts && failures[0].Error() == failures[1].Error() {
		return fmt.Errorf("failed to start browser after two attempts: %w", failures[0])
	}
	parts := make([]string, len(failures))
	for i, err := range failures {
		parts[i] = err.Error()
	}
	return fmt.Errorf("failed to start browser after two attempts: first: %s; second: %s", parts[0], parts[len(parts)-1])
}

func allocatorOptions(userDataDir string, output *outputBuffer, timeout time.Duration) []chromedp.ExecAllocatorOption {
	opts := []chromedp.ExecAllocatorOption{
		chromedp.UserDataDir(userDataDir),
		// On Linux, Chromium creates its singleton socket under TMPDIR and a Unix socket path is limited to 108 bytes, so a relative TMPDIR keeps the path short however deep the browser directory is.
		chromedp.Env("TMPDIR=" + browserTempDirName),
		// On Linux, Chromium writes its crash reports under XDG_CONFIG_HOME, not under --user-data-dir.
		chromedp.Env("XDG_CONFIG_HOME=" + filepath.Join(userDataDir, browserConfigDirName)),
		// ModifyCmdFunc replaces chromedp's default command setup, which sets the parent-death signal on Linux.
		chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
			cmd.Dir = userDataDir
			setParentDeathSignal(cmd)
		}),
		// Lets the attempt timer end the wait so its timeout message includes the browser output.
		chromedp.StartTimeout(timeout + startTimeoutMargin),
		chromedp.CombinedOutput(output),
		// Skips setting up a GPU process for a headless browser that never draws, which shortens startup and avoids GPU-driver failures in containers.
		chromedp.Flag("disable-gpu", true),
		// Keeps shared memory files in the temporary directory because /dev/shm is small in many containers and can fill up under parallel tests.
		chromedp.Flag("disable-dev-shm-usage", true),
	}
	if ciEnabled() {
		// GitHub's Ubuntu runners restrict user namespaces, so Chrome's sandbox cannot start there.
		opts = append(opts, chromedp.Flag("no-sandbox", true))
	}
	if path := os.Getenv("PUPPETEER_EXECUTABLE_PATH"); path != "" {
		// The browser starts in its own directory, so a relative path is resolved here; a bare name is left to the PATH search.
		if filepath.Base(path) != path {
			if abs, err := filepath.Abs(path); err == nil {
				path = abs
			}
		}
		opts = append(opts, chromedp.ExecPath(path))
	}
	return opts
}

// newBrowserDir creates a browser directory under TMPDIR with the browser's temporary and configuration directories in it and returns its absolute path.
func newBrowserDir() (string, error) {
	dir, err := os.MkdirTemp("", "devflow-test-browser-")
	if err != nil {
		return "", fmt.Errorf("failed to create browser user data directory: %w", err)
	}
	abs, err := filepath.Abs(dir)
	for _, sub := range []string{browserTempDirName, browserConfigDirName} {
		if err == nil {
			err = os.Mkdir(filepath.Join(abs, sub), 0o700)
		}
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("failed to prepare browser user data directory: %w", err)
	}
	return abs, nil
}

func startBrowserAttempt() (*browserProc, error) {
	timeout := startupTimeout()
	userDataDir, err := newBrowserDir()
	if err != nil {
		return nil, err
	}
	output := &outputBuffer{}
	allocOpts := allocatorOptions(userDataDir, output, timeout)

	parentCtx, parentCancel := context.WithCancel(context.Background())
	rootCtx, rootCancel := chromedp.NewContext(
		parentCtx,
		chromedp.WithAllocatorOptions(allocOpts...),
	)
	var (
		finishMu sync.Mutex
		finished bool
		timedOut atomic.Bool
	)
	timer := time.AfterFunc(timeout, func() {
		finishMu.Lock()
		defer finishMu.Unlock()
		if finished {
			return
		}
		timedOut.Store(true)
		parentCancel()
	})
	runErr := chromedp.Do(rootCtx)
	finishMu.Lock()
	finished = true
	expired := timedOut.Load()
	finishMu.Unlock()
	timer.Stop()

	if runErr != nil || expired {
		parentCancel()
		rootCancel()
		killLeftovers(userDataDir)
		removeErr := removeUserDataDir(userDataDir)
		if expired {
			msg := fmt.Sprintf("startup timed out (%v)", timeout)
			if out := strings.TrimSpace(output.String()); out != "" {
				msg += "; browser output: " + out
			} else if runErr != nil {
				msg += ": " + runErr.Error()
			}
			if removeErr != nil {
				msg += fmt.Sprintf("; failed to remove user data directory: %v", removeErr)
			}
			return nil, errors.New(msg)
		}
		if runErr == nil {
			runErr = errors.New("browser stopped immediately after startup")
		}
		if out := strings.TrimSpace(output.String()); out != "" && !strings.Contains(runErr.Error(), out) {
			runErr = fmt.Errorf("%w; browser output: %s", runErr, out)
		}
		if removeErr != nil {
			runErr = fmt.Errorf("%w; failed to remove user data directory: %w", runErr, removeErr)
		}
		return nil, runErr
	}

	browser := chromedp.FromContext(rootCtx).Browser
	if browser == nil {
		parentCancel()
		rootCancel()
		killLeftovers(userDataDir)
		_ = removeUserDataDir(userDataDir)
		return nil, errors.New("no usable browser process after startup")
	}
	return &browserProc{
		rootCtx:      rootCtx,
		rootCancel:   rootCancel,
		parentCancel: parentCancel,
		output:       output,
		userDataDir:  userDataDir,
		lost:         browser.LostConnection,
		users:        make(map[*state]struct{}),
	}, nil
}

func (p *browserProc) addUser(st *state) {
	p.mu.Lock()
	p.users[st] = struct{}{}
	p.mu.Unlock()
}

func (p *browserProc) alive() bool {
	if p.dead.Load() || p.closing.Load() {
		return false
	}
	select {
	case <-p.lost:
		return false
	default:
		return true
	}
}

func (p *browserProc) failed() bool {
	if p.dead.Load() {
		return true
	}
	select {
	case <-p.lost:
		return true
	default:
		return false
	}
}

func (p *browserProc) watch() {
	p.watchOnce.Do(func() {
		go func() {
			<-p.lost
			sharedBrowser.mu.Lock()
			if p.closing.Load() {
				sharedBrowser.mu.Unlock()
				return
			}
			p.exiting = true
			sharedBrowser.mu.Unlock()
			p.handleUnexpectedExit()
			sharedBrowser.mu.Lock()
			p.exiting = false
			p.retireLocked()
			sharedBrowser.mu.Unlock()
		}()
	})
}

func (p *browserProc) retireLocked() {
	if !p.closed || p.exiting {
		return
	}
	if _, ok := sharedBrowser.procs[p]; !ok {
		return
	}
	delete(sharedBrowser.procs, p)
	if sharedBrowser.current == p {
		sharedBrowser.current = nil
	}
	notifyProcsLocked()
}

func (p *browserProc) handleUnexpectedExit() {
	p.dead.Store(true)
	reason := p.exitReason()
	sharedBrowser.mu.Lock()
	if sharedBrowser.current == p {
		sharedBrowser.current = nil
	}
	p.mu.Lock()
	users := make([]*state, 0, len(p.users))
	for st := range p.users {
		users = append(users, st)
	}
	p.mu.Unlock()
	sharedBrowser.mu.Unlock()
	for _, st := range users {
		st.reportExit(reason)
	}
	// Close even when contexts have not released, so a process that exits while kept open still removes its user data directory.
	_ = p.shutdown()
}

func (p *browserProc) exitReason() string {
	select {
	case <-p.rootCtx.Done():
	case <-time.After(time.Second):
	}
	reason := ""
	if _, err := chromedp.Run(p.rootCtx, chromedp.Evaluate[int]("1")); err != nil {
		reason = err.Error()
	}
	if reason == "" {
		reason = "lost connection to the browser"
	}
	if out := strings.TrimSpace(p.output.String()); out != "" {
		reason += "; browser output: " + out
	}
	return reason
}

// shutdown closes the process once; later calls return the result of the first.
func (p *browserProc) shutdown() error {
	p.shutdownOnce.Do(func() {
		p.shutdownErr = p.close()
	})
	return p.shutdownErr
}

func (p *browserProc) close() error {
	sharedBrowser.mu.Lock()
	p.closing.Store(true)
	sharedBrowser.mu.Unlock()
	var closeErr error
	if !p.failed() {
		done := make(chan error, 1)
		go func() {
			done <- chromedp.Cancel(p.rootCtx)
		}()
		select {
		case closeErr = <-done:
		case <-time.After(closeTimeout):
			closeErr = fmt.Errorf("timed out closing browser (%v)", closeTimeout)
			p.rootCancel()
			closeErr = errors.Join(closeErr, <-done)
		}
	}
	p.rootCancel()
	p.parentCancel()
	killLeftovers(p.userDataDir)
	removeErr := removeUserDataDir(p.userDataDir)
	var result error
	if closeErr != nil && !p.failed() {
		if removeErr != nil {
			result = fmt.Errorf("%w; failed to remove user data directory: %w", closeErr, removeErr)
		} else {
			result = closeErr
		}
	} else {
		result = removeErr
	}
	sharedBrowser.mu.Lock()
	p.closed = true
	p.retireLocked()
	sharedBrowser.mu.Unlock()
	return result
}

func (s *state) markFinished() {
	s.closed.Store(true)
	s.mu.Lock()
	s.finished = true
	s.mu.Unlock()
}

func (s *state) reportExit(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return
	}
	s.tb.Errorf("browser process exited unexpectedly: %s", reason)
}

type outputBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *outputBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) >= outputLimit {
		b.buf = append(b.buf[:0], p[len(p)-outputLimit:]...)
		return len(p), nil
	}
	if over := len(b.buf) + len(p) - outputLimit; over > 0 {
		copy(b.buf, b.buf[over:])
		b.buf = b.buf[:len(b.buf)-over]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *outputBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func removeUserDataDir(dir string) error {
	var lastErr error
	for range removeDirAttempts {
		if err := os.RemoveAll(dir); err != nil {
			lastErr = err
		} else if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			lastErr = err
		}
		time.Sleep(removeDirDelay)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("user data directory still exists: %s", dir)
	}
	return lastErr
}

// Advance triggers the page's timers that are due within d, in due order, without waiting for real time, yielding to microtasks after each callback.
// Timers scheduled by a callback with a due time still within d fire as well.
// It requires a context from New with WithManualTimers and returns an error otherwise, when d is negative, or when a timer callback throws; an uncaught exception in an async callback is reported to t as a page exception.
func Advance(ctx context.Context, d time.Duration) error {
	st, ok := ctx.Value(contextKey{}).(*state)
	if !ok || st == nil {
		return errors.New("browser.Advance requires a context returned by browser.New")
	}
	if !st.manual {
		return errors.New("browser.Advance requires WithManualTimers")
	}
	if d < 0 {
		return fmt.Errorf("browser.Advance duration must not be negative: %v", d)
	}
	ms := strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', -1, 64)
	expr := fmt.Sprintf(`(() => {
  const timers = globalThis[Symbol.for(%s)];
  if (!timers) {
    throw new Error("manual timers are not installed in the page");
  }
  return timers.advance(%s);
})()`, strconv.Quote(timerKey), ms)
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[int](expr, chromedp.EvalAwaitPromise)); err != nil {
		return fmt.Errorf("browser.Advance: %w", err)
	}
	return nil
}

func ciEnabled() bool {
	ci := strings.TrimSpace(os.Getenv("CI"))
	return ci != "" && !strings.EqualFold(ci, "false")
}

func enableLog() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, log.Enable, cdp.Empty{})
		return err
	})
}

func installManualTimers() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := true
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         timerScript,
			RunImmediately: &runNow,
		})
		return err
	})
}

func (s *state) handleEvent(ev any) {
	switch event := ev.(type) {
	case *runtime.EventExceptionThrown:
		s.reportException(event)
	case *log.EventEntryAdded:
		s.reportLogEntry(event)
	}
}

func (s *state) reportException(event *runtime.EventExceptionThrown) {
	if event.ExceptionDetails == nil || s.closed.Load() {
		return
	}
	details := event.ExceptionDetails
	msg := details.Text
	if details.Exception != nil {
		switch {
		case details.Exception.Description != "":
			msg = details.Exception.Description
		case len(details.Exception.Value) > 0:
			msg = string(details.Exception.Value)
		}
	}
	if details.URL != "" {
		msg = fmt.Sprintf("%s (%s:%d:%d)", msg, details.URL, details.LineNumber+1, details.ColumnNumber+1)
	}
	s.tb.Errorf("page threw an uncaught exception: %s", msg)
}

func (s *state) reportLogEntry(event *log.EventEntryAdded) {
	if event.Entry == nil || s.closed.Load() || s.allowCSP {
		return
	}
	entry := event.Entry
	if entry.Source != log.EntrySourceSecurity || !strings.Contains(entry.Text, "Content Security Policy") {
		return
	}
	msg := strings.TrimSpace(entry.Text)
	if entry.URL != "" {
		msg = fmt.Sprintf("%s (%s)", msg, entry.URL)
	}
	s.tb.Errorf("page violated the Content Security Policy: %s", msg)
}
