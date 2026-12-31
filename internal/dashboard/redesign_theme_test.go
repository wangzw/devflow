package dashboard

import (
	"context"
	"fmt"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// redesignPageIsDarkExpr reports whether the computed background of body is
// dark, judged by its relative luminance.
const redesignPageIsDarkExpr = `(() => {
	const channels = getComputedStyle(document.body).backgroundColor.match(/[\d.]+/g).slice(0, 3).map(Number);
	const [r, g, b] = channels.map((value) => {
		const c = value / 255;
		return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
	});
	return 0.2126 * r + 0.7152 * g + 0.0722 * b < 0.5;
})()`

// redesignEmulateColorScheme sets the system colour scheme the page sees.
func redesignEmulateColorScheme(scheme string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}},
		})
		return err
	})
}

func setRedesignColorScheme(t *testing.T, ctx context.Context, scheme string) {
	t.Helper()
	if _, err := chromedp.Run(ctx, redesignEmulateColorScheme(scheme)); err != nil {
		t.Fatalf("failed to emulate %s system scheme: %v", scheme, err)
	}
}

// waitRedesignDark waits until the page is dark (or light) and fails otherwise.
func waitRedesignDark(t *testing.T, ctx context.Context, dark bool) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf("%s === %t", redesignPageIsDarkExpr, dark))
}

// TestRedesignThemeTokens verifies that the colour tokens follow the system
// setting until data-theme on the root element pins a theme.
func TestRedesignThemeTokens(t *testing.T) {
	t.Run("data-theme pins the theme", func(t *testing.T) {
		t.Parallel()
		base := serveRedesignTestPage(t, nil)
		ctx := openRedesignTestPage(t, base, "/", redesignEmulateColorScheme("dark"))
		waitRedesignDark(t, ctx, true)

		evalValue[bool](t, ctx, `(document.documentElement.dataset.theme = "light", true)`)
		waitRedesignDark(t, ctx, false)

		evalValue[bool](t, ctx, `(document.documentElement.removeAttribute("data-theme"), true)`)
		waitRedesignDark(t, ctx, true)

		setRedesignColorScheme(t, ctx, "light")
		waitRedesignDark(t, ctx, false)
		evalValue[bool](t, ctx, `(document.documentElement.dataset.theme = "dark", true)`)
		waitRedesignDark(t, ctx, true)
	})

	t.Run("follows the system setting without data-theme", func(t *testing.T) {
		t.Parallel()
		base := serveRedesignTestPage(t, nil)
		ctx := openRedesignTestPage(t, base, "/", redesignEmulateColorScheme("dark"))
		waitRedesignDark(t, ctx, true)

		setRedesignColorScheme(t, ctx, "light")
		waitRedesignDark(t, ctx, false)

		setRedesignColorScheme(t, ctx, "dark")
		waitRedesignDark(t, ctx, true)
	})
}

const redesignThemeStorageKey = "devflow.dashboard.theme"

// redesignThemeAtBodySource records data-theme of the root element at the
// moment the parser inserts body, which is before the deferred entry script of
// either page runs and so before the first paint.
const redesignThemeAtBodySource = `(() => {
  window.__themeAtBody = "unset";
  new MutationObserver((records, observer) => {
    for (const record of records) {
      for (const node of record.addedNodes) {
        if (node.nodeName === "BODY") {
          window.__themeAtBody = document.documentElement.getAttribute("data-theme");
          observer.disconnect();
          return;
        }
      }
    }
  }).observe(document, { childList: true, subtree: true });
})();`

func redesignSeedThemeSource(value string) string {
	return fmt.Sprintf(`try { window.localStorage.setItem(%s, %s); } catch (_) {}`,
		jsLiteral(redesignThemeStorageKey), jsLiteral(value))
}

// TestRedesignThemeFirstPaint verifies that both pages carry the saved theme
// on the root element before they paint, whatever the system setting is.
func TestRedesignThemeFirstPaint(t *testing.T) {
	for _, page := range []struct{ name, path string }{
		{"main page", "/"},
		{"replay page", "/replay/"},
	} {
		t.Run(page.name, func(t *testing.T) {
			t.Parallel()
			base := serveRedesignTestPage(t, nil)
			ctx := openRedesignTestPage(t, base, page.path,
				installPersistentConsoleErrorCapture(),
				redesignAddInitScript(redesignCSPCaptureSource),
				redesignAddInitScript(redesignThemeAtBodySource),
				redesignAddInitScript(redesignSeedThemeSource("dark")),
				redesignEmulateColorScheme("light"),
			)
			waitAppCondition(t, ctx, `document.readyState === "complete"`)
			if got := evalValue[string](t, ctx, `String(window.__themeAtBody)`); got != "dark" {
				t.Errorf("data-theme when body appeared = %q, want %q", got, "dark")
			}
			waitRedesignDark(t, ctx, true)
			capture := readRedesignCleanCapture(t, ctx)
			if page.path == "/" {
				assertRedesignCapturedClean(t, capture)
				return
			}
			// The replay page cannot load its data from the test server, so
			// only the policy violations are asserted there.
			if len(capture.Violations) != 0 {
				t.Errorf("Content Security Policy violations = %+v, want none", capture.Violations)
			}
		})
	}
}

// TestRedesignThemeStoredFallback verifies that an unknown stored value or
// unavailable storage leaves the page following the system setting.
func TestRedesignThemeStoredFallback(t *testing.T) {
	cases := []struct {
		name   string
		seed   string
		system string
		dark   bool
	}{
		{"unknown value", redesignSeedThemeSource("blue"), "dark", true},
		{"storage unavailable", `Object.defineProperty(window, "localStorage", {
  configurable: true,
  get() { throw new DOMException("localStorage is unavailable", "SecurityError"); },
});`, "light", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := serveRedesignTestPage(t, nil)
			ctx := openRedesignTestPage(t, base, "/",
				installPersistentConsoleErrorCapture(),
				redesignAddInitScript(redesignCSPCaptureSource),
				redesignAddInitScript(tc.seed),
				redesignEmulateColorScheme(tc.system),
			)
			waitAppCondition(t, ctx, `document.readyState === "complete"`)
			waitRedesignDark(t, ctx, tc.dark)
			if evalValue[bool](t, ctx, `document.documentElement.hasAttribute("data-theme")`) {
				t.Error("root element has data-theme, want none")
			}
			assertRedesignClean(t, ctx)
		})
	}
}
