package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

func evalValue[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	evalCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var value T
	err := browser.Retry(evalCtx, func(ctx context.Context) error {
		got, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
		if err != nil {
			return err
		}
		value = got
		return nil
	})
	if err != nil {
		t.Fatalf("failed to evaluate %s: %v", expr, err)
	}
	return value
}

func jsLiteral(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func homepageEval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	evalCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var value T
	err := browser.Retry(evalCtx, func(ctx context.Context) error {
		got, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
		if err != nil {
			return err
		}
		value = got
		return nil
	})
	if err != nil {
		t.Fatalf("failed to evaluate %s: %v", expr, err)
	}
	return value
}

func homepageJSString(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func setHomepageBrowserTimezone(t *testing.T, ctx context.Context, timezone string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(
			ctx,
			target,
			emulation.SetTimezoneOverride,
			emulation.SetTimezoneOverrideParams{TimezoneID: timezone},
		)
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("set browser timezone %s: %v", timezone, err)
	}
}

func homepageTimezoneAction(timezone string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(
			ctx,
			target,
			emulation.SetTimezoneOverride,
			emulation.SetTimezoneOverrideParams{TimezoneID: timezone},
		)
		return err
	})
}

const fetchCounterScript = `(() => {
  if (globalThis.__devflowFetchCounter) {
    return;
  }
  const original = globalThis.fetch.bind(globalThis);
  const state = { count: 0, settled: 0, observeCount: 0, observeSettled: 0, observeCalls: [] };
  globalThis.__devflowFetchCounter = state;
  globalThis.fetch = (...args) => {
    const input = args[0];
    const url = typeof input === "string" ? input : (input && input.url ? input.url : "");
    const observe = url.includes("/api/v1/observe/");
    if (observe) {
      state.observeCount += 1;
      const init = args[1] && typeof args[1] === "object" ? args[1] : {};
      const headers = init.headers && typeof init.headers === "object" ? init.headers : {};
      const call = {
        url,
        method: typeof init.method === "string" ? init.method : "",
        cache: typeof init.cache === "string" ? init.cache : "",
        accept: typeof headers.Accept === "string" ? headers.Accept : "",
        headerNames: Object.keys(headers),
        hasSignal: Boolean(init.signal && typeof init.signal === "object"),
        aborted: Boolean(init.signal && init.signal.aborted),
      };
      if (init.signal && typeof init.signal.addEventListener === "function") {
        init.signal.addEventListener("abort", () => {
          call.aborted = true;
        });
      }
      state.observeCalls.push(call);
    } else {
      state.count += 1;
    }
    const pending = original(...args);
    pending.then(
      () => {
        if (observe) {
          state.observeSettled += 1;
        } else {
          state.settled += 1;
        }
      },
      () => {
        if (observe) {
          state.observeSettled += 1;
        } else {
          state.settled += 1;
        }
      },
    );
    return pending;
  };
})();`

func installFetchCounter() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         fetchCounterScript,
			RunImmediately: &runNow,
		})
		return err
	})
}

type appObserveCall struct {
	URL         string   `json:"url"`
	Method      string   `json:"method"`
	Cache       string   `json:"cache"`
	Accept      string   `json:"accept"`
	HeaderNames []string `json:"headerNames"`
	HasSignal   bool     `json:"hasSignal"`
	Aborted     bool     `json:"aborted"`
}

type appFetchState struct {
	Count          int              `json:"count"`
	Settled        int              `json:"settled"`
	ObserveCount   int              `json:"observeCount"`
	ObserveSettled int              `json:"observeSettled"`
	ObserveCalls   []appObserveCall `json:"observeCalls"`
}

func appFetch(t *testing.T, ctx context.Context) appFetchState {
	t.Helper()
	return evalValue[appFetchState](t, ctx, `globalThis.__devflowFetchCounter || { count: 0, settled: 0, observeCount: 0, observeSettled: 0, observeCalls: [] }`)
}

const appClockStorageKey = "devflow.testkit.app-clock"

func installAppClock(initial time.Time) chromedp.Action[chromedp.Void] {
	initialMillis := strconv.FormatInt(initial.UnixMilli(), 10)
	source := fmt.Sprintf(`(() => {
  const key = %s;
  const initial = %s;
  Date.now = () => {
    try {
      const raw = window.sessionStorage.getItem(key);
      if (raw === null) {
        window.sessionStorage.setItem(key, initial);
        return initial;
      }
      const parsed = Number(raw);
      return Number.isFinite(parsed) ? parsed : initial;
    } catch (_) {
      return initial;
    }
  };
})();`, jsLiteral(appClockStorageKey), initialMillis)
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

const appConsoleErrorStorageKey = "devflow.testkit.console-errors"

func installPersistentConsoleErrorCapture() chromedp.Action[chromedp.Void] {
	source := fmt.Sprintf(`(() => {
  const key = %s;
  let errors = [];
  try {
    const raw = window.sessionStorage.getItem(key);
    const parsed = raw === null ? [] : JSON.parse(raw);
    if (Array.isArray(parsed)) {
      errors = parsed.map((item) => String(item));
    }
  } catch (_) {
    errors = [];
  }
  window.__appConsoleErrors = errors;
  const original = console.error.bind(console);
  window.__appOrigConsoleError = original;
  console.error = (...args) => {
    window.__appConsoleErrors.push(args.map((arg) => {
      if (arg instanceof Error) return arg.name + ": " + arg.message;
      return String(arg);
    }).join(" "));
    try {
      window.sessionStorage.setItem(key, JSON.stringify(window.__appConsoleErrors));
    } catch (_) {
      // Keep logging errors even when the test storage is unavailable.
    }
    original(...args);
  };
})();`, jsLiteral(appConsoleErrorStorageKey))
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func disableAppSessionStorage() chromedp.Action[chromedp.Void] {
	source := `(() => {
  Object.defineProperty(window, "sessionStorage", {
    configurable: true,
    get() {
      throw new DOMException("sessionStorage is unavailable", "SecurityError");
    },
  });
})();`
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func waitAppRequestSettled(t *testing.T, ctx context.Context, before int) appFetchState {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { const state = globalThis.__devflowFetchCounter; return Boolean(state && state.settled > %d); })()`,
		before,
	)
	waitAppCondition(t, ctx, expr)
	return appFetch(t, ctx)
}

func settleAppFrames(t *testing.T, ctx context.Context) {
	t.Helper()
	evalValue[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)
}

func advanceApp(t *testing.T, ctx context.Context, d time.Duration) {
	t.Helper()
	if err := browser.Advance(ctx, d); err != nil {
		t.Fatalf("failed to advance page timers by %v: %v", d, err)
	}
}

func waitAppCondition(t *testing.T, ctx context.Context, expr string) {
	t.Helper()
	pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := browser.WaitFor(pollCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Poll[bool](expr, chromedp.WithPollingTimeout(0)))
	})
	if err != nil {
		t.Fatalf("failed waiting for page condition: %v", err)
	}
}

func waitAppState(t *testing.T, ctx context.Context, state string) {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { const node = document.getElementById("status"); return Boolean(node && node.dataset.state === %s); })()`,
		jsLiteral(state),
	)
	waitAppCondition(t, ctx, expr)
}
