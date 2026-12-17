// Package browser runs headless Chrome for page tests, one browser process per test.
package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const timerKey = "devflow.testkit.browser.timers"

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
      throw new TypeError("计时器回调不是函数");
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
        throw new Error("手动计时器在 Advance 中没有结束");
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
}

type contextKey struct{}

// New starts a headless browser process with a user data directory of its own for t and returns a chromedp context whose browser is closed with chromedp.Cancel when the test ends.
// It uses PUPPETEER_EXECUTABLE_PATH when set and otherwise lets chromedp find a browser, failing t with a message that names the variable when no browser starts and names the sandbox when the sandbox cannot start.
// An uncaught page exception always fails t; a Content Security Policy violation fails t unless AllowCSPViolations is given.
func New(t testing.TB, opts ...Option) context.Context {
	t.Helper()
	var cfg options
	for _, opt := range opts {
		opt(&cfg)
	}
	st := &state{tb: t, manual: cfg.manualTimers, allowCSP: cfg.allowCSPViolations}

	userDataDir := t.TempDir()
	allocOpts := []chromedp.ExecAllocatorOption{
		chromedp.UserDataDir(userDataDir),
	}
	if ciEnabled() {
		// GitHub's Ubuntu runners restrict user namespaces, so Chrome's sandbox cannot start there.
		allocOpts = append(allocOpts, chromedp.Flag("no-sandbox", true))
	}
	if path := os.Getenv("PUPPETEER_EXECUTABLE_PATH"); path != "" {
		allocOpts = append(allocOpts, chromedp.ExecPath(path))
	}

	chromedpCtx, _ := chromedp.NewContext(
		context.Background(),
		chromedp.WithAllocatorOptions(allocOpts...),
		chromedp.WithListener(st.handleEvent),
	)
	steps := []chromedp.Action[chromedp.Void]{enableLog()}
	if cfg.manualTimers {
		steps = append(steps, installManualTimers())
	}
	if err := chromedp.Do(chromedpCtx, steps...); err != nil {
		st.closed.Store(true)
		_ = chromedp.Cancel(chromedpCtx)
		if strings.Contains(err.Error(), "No usable sandbox") {
			t.Fatalf("启动浏览器失败：%v；浏览器沙箱无法启动，可以设置环境变量 CI=true 让测试装置传入 --no-sandbox，或允许非特权用户创建用户命名空间", err)
		}
		t.Fatalf("启动浏览器失败：%v；请设置环境变量 PUPPETEER_EXECUTABLE_PATH 指向 Chrome 或 Chromium 可执行文件的路径", err)
		return nil
	}

	// Cleanup registered after TempDir runs first, so chromedp.Cancel stops the browser before its user data directory is removed.
	t.Cleanup(func() {
		// One round trip lets page exceptions and log entries already produced arrive before closed discards them.
		drainCtx, cancel := context.WithTimeout(chromedpCtx, 2*time.Second)
		_, _ = chromedp.Run(drainCtx, chromedp.Evaluate[int]("1"))
		cancel()
		st.closed.Store(true)
		if err := chromedp.Cancel(chromedpCtx); err != nil {
			t.Errorf("关闭浏览器失败：%v", err)
		}
	})
	return context.WithValue(chromedpCtx, contextKey{}, st)
}

// Advance triggers the page's timers that are due within d, in due order, without waiting for real time, yielding to microtasks after each callback.
// Timers scheduled by a callback with a due time still within d fire as well.
// It requires a context from New with WithManualTimers and returns an error otherwise, when d is negative, or when a timer callback throws; an uncaught exception in an async callback is reported to t as a page exception.
func Advance(ctx context.Context, d time.Duration) error {
	st, ok := ctx.Value(contextKey{}).(*state)
	if !ok || st == nil {
		return errors.New("browser.Advance 需要 browser.New 返回的 context")
	}
	if !st.manual {
		return errors.New("browser.Advance 需要 WithManualTimers")
	}
	if d < 0 {
		return fmt.Errorf("browser.Advance 的时长不能为负：%v", d)
	}
	ms := strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', -1, 64)
	expr := fmt.Sprintf(`(() => {
  const timers = globalThis[Symbol.for(%s)];
  if (!timers) {
    throw new Error("页面没有安装手动计时器");
  }
  return timers.advance(%s);
})()`, strconv.Quote(timerKey), ms)
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[int](expr, chromedp.EvalAwaitPromise)); err != nil {
		return fmt.Errorf("browser.Advance：%w", err)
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
		msg = fmt.Sprintf("%s（%s:%d:%d）", msg, details.URL, details.LineNumber+1, details.ColumnNumber+1)
	}
	s.tb.Errorf("页面抛出未捕获的异常：%s", msg)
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
		msg = fmt.Sprintf("%s（%s）", msg, entry.URL)
	}
	s.tb.Errorf("页面违反了内容安全策略：%s", msg)
}
