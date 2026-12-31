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
