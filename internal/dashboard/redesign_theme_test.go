package dashboard

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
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

const redesignThemePressedExpr = `Array.from(document.querySelectorAll("#theme button"))
	.filter((button) => button.getAttribute("aria-pressed") === "true")
	.map((button) => button.dataset.themeChoice)
	.join(",")`

const redesignThemeStoredExpr = `String(window.localStorage.getItem("devflow.dashboard.theme"))`

// waitRedesignThemeMounted waits until the switch has set its pressed state.
func waitRedesignThemeMounted(t *testing.T, ctx context.Context) {
	t.Helper()
	waitAppCondition(t, ctx, `document.querySelector('#theme [aria-pressed="true"]') !== null`)
}

func clickRedesignTheme(t *testing.T, ctx context.Context, choice string) {
	t.Helper()
	if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const button = document.querySelector('#theme button[data-theme-choice=%q]');
		if (!button) return false;
		button.focus();
		button.click();
		return true;
	})()`, choice)) {
		t.Fatalf("no %s theme button", choice)
	}
}

func focusRedesignKey(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const node = document.querySelector('[data-focus-key=%q]');
		if (!node) return false;
		node.focus();
		return document.activeElement === node;
	})()`, key)) {
		t.Fatalf("failed to focus %s", key)
	}
}

func pressRedesignKey(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(key)); err != nil {
		t.Fatalf("pressing %q: %v", key, err)
	}
}

func activeRedesignFocusKey(t *testing.T, ctx context.Context) string {
	t.Helper()
	return evalValue[string](t, ctx, `document.activeElement?.getAttribute("data-focus-key") || ""`)
}

// TestRedesignThemeSwitch verifies that choosing a theme applies at once
// without reloading or requesting anything, is saved, and survives a reload.
func TestRedesignThemeSwitch(t *testing.T) {
	base := serveRedesignTestPage(t, nil)
	ctx := browser.New(t, browser.WithManualTimers())
	requests := newRedesignShellRequests()
	if err := chromedp.Listen(ctx, requests.handle); err != nil {
		t.Fatalf("listening for page requests: %v", err)
	}
	if err := chromedp.Do(ctx, redesignEmulateColorScheme("light"), chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to open redesign page: %v", err)
	}
	waitRedesignThemeMounted(t, ctx)
	if got := evalValue[string](t, ctx, redesignThemePressedExpr); got != "system" {
		t.Fatalf("pressed theme button without a saved choice = %q, want system", got)
	}
	requests.waitIdle(t, 10*time.Second)
	sentBefore := len(requests.snapshot())
	originBefore := evalValue[float64](t, ctx, `performance.timeOrigin`)

	clickRedesignTheme(t, ctx, "dark")
	waitRedesignDark(t, ctx, true)
	if got := evalValue[string](t, ctx, redesignThemePressedExpr); got != "dark" {
		t.Errorf("pressed theme buttons after choosing dark = %q, want dark", got)
	}
	if got := evalValue[string](t, ctx, redesignThemeStoredExpr); got != "dark" {
		t.Errorf("stored theme = %q, want dark", got)
	}
	settleAppFrames(t, ctx)
	if origin := evalValue[float64](t, ctx, `performance.timeOrigin`); origin != originBefore {
		t.Errorf("choosing a theme reloaded the page: timeOrigin %v, want %v", origin, originBefore)
	}
	var sent []redesignShellRequest
	for _, request := range requests.snapshot()[sentBefore:] {
		if request.sentByPage() {
			sent = append(sent, request)
		}
	}
	if len(sent) != 0 {
		t.Errorf("choosing a theme made %d new requests %+v, want 0", len(sent), sent)
	}

	if _, err := chromedp.Run(ctx, chromedp.Reload()); err != nil {
		t.Fatalf("reloading the page: %v", err)
	}
	waitRedesignThemeMounted(t, ctx)
	waitRedesignDark(t, ctx, true)
	if got := evalValue[string](t, ctx, redesignThemePressedExpr); got != "dark" {
		t.Errorf("pressed theme button after reload = %q, want dark", got)
	}
}

// TestRedesignThemeFollowSystem verifies that choosing "Follow system" clears
// the saved choice and hands the theme back to the system setting.
func TestRedesignThemeFollowSystem(t *testing.T) {
	base := serveRedesignTestPage(t, nil)
	ctx := openRedesignTestPage(t, base, "/",
		redesignAddInitScript(redesignSeedThemeSource("light")),
		redesignEmulateColorScheme("dark"),
	)
	waitRedesignThemeMounted(t, ctx)
	waitRedesignDark(t, ctx, false)

	clickRedesignTheme(t, ctx, "system")
	waitRedesignDark(t, ctx, true)
	if got := evalValue[string](t, ctx, redesignThemeStoredExpr); got != "null" {
		t.Errorf("stored theme after following the system = %q, want none", got)
	}
	if evalValue[bool](t, ctx, `document.documentElement.hasAttribute("data-theme")`) {
		t.Error("root element has data-theme after following the system, want none")
	}
	if got := evalValue[string](t, ctx, redesignThemePressedExpr); got != "system" {
		t.Errorf("pressed theme button after following the system = %q, want system", got)
	}
}

// TestRedesignThemeKeyboard verifies the keyboard path and the accessible
// names of the switch in both languages.
func TestRedesignThemeKeyboard(t *testing.T) {
	base := serveRedesignTestPage(t, nil)
	ctx := openRedesignTestPage(t, base, "/", redesignEmulateColorScheme("light"))
	waitRedesignThemeMounted(t, ctx)

	focusRedesignKey(t, ctx, "language:zh")
	for _, want := range []string{"theme:system", "theme:light", "theme:dark"} {
		pressRedesignKey(t, ctx, "\t")
		if got := activeRedesignFocusKey(t, ctx); got != want {
			t.Fatalf("Tab stop = %q, want %q", got, want)
		}
	}
	pressRedesignKey(t, ctx, " ")
	waitRedesignDark(t, ctx, true)
	if got := activeRedesignFocusKey(t, ctx); got != "theme:dark" {
		t.Errorf("focus after Space on dark = %q, want theme:dark", got)
	}
	focusRedesignKey(t, ctx, "theme:light")
	pressRedesignKey(t, ctx, "\r")
	waitRedesignDark(t, ctx, false)
	if got := activeRedesignFocusKey(t, ctx); got != "theme:light" {
		t.Errorf("focus after Enter on light = %q, want theme:light", got)
	}
	if got := evalValue[string](t, ctx, redesignThemePressedExpr); got != "light" {
		t.Errorf("pressed theme button after Enter on light = %q, want light", got)
	}

	names := `JSON.stringify([
		document.getElementById("theme").getAttribute("aria-label"),
		...Array.from(document.querySelectorAll("#theme button")).map((button) => button.getAttribute("aria-label")),
	])`
	if got := evalValue[string](t, ctx, names); got != `["Theme","Follow system","Light","Dark"]` {
		t.Errorf("English names = %s", got)
	}
	focusRedesignKey(t, ctx, "language:zh")
	pressRedesignKey(t, ctx, "\r")
	waitAppCondition(t, ctx, `document.getElementById("theme").getAttribute("aria-label") === "主题"`)
	if got := evalValue[string](t, ctx, names); got != `["主题","跟随系统","浅色","深色"]` {
		t.Errorf("Chinese names = %s", got)
	}
	if got := evalValue[string](t, ctx, `import("/shared/i18n.js").then((mod) => JSON.stringify(Array.from(mod.missingKeys()).filter((key) => ["Theme", "Follow system", "Light", "Dark"].includes(key))))`); got != "[]" {
		t.Errorf("theme keys missing from the Chinese catalog: %s", got)
	}
}

// TestRedesignThemeRestore verifies that a page restored from the back-forward
// cache takes the saved theme again and shows it as pressed.
func TestRedesignThemeRestore(t *testing.T) {
	base := serveRedesignTestPage(t, nil)
	ctx := openRedesignTestPage(t, base, "/", redesignEmulateColorScheme("light"))
	waitRedesignThemeMounted(t, ctx)
	waitRedesignDark(t, ctx, false)

	evalValue[bool](t, ctx, `(window.localStorage.setItem("devflow.dashboard.theme", "dark"),
		window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })), true)`)
	waitAppCondition(t, ctx, `document.documentElement.dataset.theme === "dark" && document.querySelector('#theme [data-theme-choice="dark"]').getAttribute("aria-pressed") === "true"`)
	if got := evalValue[string](t, ctx, redesignThemePressedExpr); got != "dark" {
		t.Errorf("pressed theme button after restore = %q, want dark", got)
	}
}

// TestRedesignThemeAcrossPages verifies that the main page and the replay page
// share one saved choice: a theme picked on either page is on the other at its
// first paint and shown as pressed in its switch.
func TestRedesignThemeAcrossPages(t *testing.T) {
	base := serveRedesignTestPage(t, nil)
	ctx := openRedesignTestPage(t, base, "/",
		redesignAddInitScript(redesignThemeAtBodySource),
		redesignEmulateColorScheme("light"),
	)
	waitRedesignThemeMounted(t, ctx)
	clickRedesignTheme(t, ctx, "dark")
	waitRedesignDark(t, ctx, true)

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/replay/")); err != nil {
		t.Fatalf("opening the replay page: %v", err)
	}
	waitRedesignThemeMounted(t, ctx)
	if got := evalValue[string](t, ctx, `String(window.__themeAtBody)`); got != "dark" {
		t.Errorf("data-theme when the replay body appeared = %q, want dark", got)
	}
	waitRedesignDark(t, ctx, true)
	if got := evalValue[string](t, ctx, redesignThemePressedExpr); got != "dark" {
		t.Errorf("pressed theme button on the replay page = %q, want dark", got)
	}

	clickRedesignTheme(t, ctx, "light")
	waitRedesignDark(t, ctx, false)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("opening the main page: %v", err)
	}
	waitRedesignThemeMounted(t, ctx)
	if got := evalValue[string](t, ctx, `String(window.__themeAtBody)`); got != "light" {
		t.Errorf("data-theme when the main body appeared = %q, want light", got)
	}
	waitRedesignDark(t, ctx, false)
	if got := evalValue[string](t, ctx, redesignThemePressedExpr); got != "light" {
		t.Errorf("pressed theme button on the main page = %q, want light", got)
	}
}
