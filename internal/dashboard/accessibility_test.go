package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func replyAccessibilityPage(t *testing.T, req appRequest) {
	t.Helper()
	doc := homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:00:00+08:00", "Accessibility check question", true,
	)
	replyApp(t, req, http.StatusOK, "application/json", marshalDocument(t, doc))
}

func openAccessibilityPage(t *testing.T) (context.Context, string, *scriptedAPI) {
	t.Helper()
	api := newScriptedAPI()
	ctx, base := openAppPage(t, api, "/")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("set desktop viewport: %v", err)
	}
	first := waitAppRequest(t, api)
	replyAccessibilityPage(t, first)
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	return ctx, base, api
}

func pressAccessibilityKey(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(key)); err != nil {
		t.Fatalf("key event %q failed: %v", key, err)
	}
}

func expandAccessibilityControls(t *testing.T, ctx context.Context) {
	t.Helper()
	evalValue[bool](t, ctx, `(() => {
		for (const toggle of document.querySelectorAll(".section-toggle[aria-expanded='false']")) toggle.click();
		for (const toggle of document.querySelectorAll(".unit-toggle[aria-expanded='false']")) toggle.click();
		for (const details of document.querySelectorAll("main details")) details.open = true;
		return true;
	})()`)
	settleAppFrames(t, ctx)
}

type accessibilityTabStop struct {
	Key  string `json:"key"`
	Tag  string `json:"tag"`
	ID   string `json:"id"`
	Text string `json:"text"`
}

type accessibilityFocusState struct {
	Tag          string  `json:"tag"`
	Key          string  `json:"key"`
	ID           string  `json:"id"`
	FocusVisible bool    `json:"focusVisible"`
	OutlineStyle string  `json:"outlineStyle"`
	OutlineWidth float64 `json:"outlineWidth"`
	OutlineColor string  `json:"outlineColor"`
	Background   string  `json:"background"`
	Rects        int     `json:"rects"`
}

// TestAccessibilitySkipLinkAndKeyboardFocus checks that the skip link is the
// first Tab stop, becomes visible when focused, moves focus to main#content,
// that the dashboard has exactly one Replay link, and that every interactive
// control receives a visible focus outline through real keyboard navigation.
func TestAccessibilitySkipLinkAndKeyboardFocus(t *testing.T) {
	t.Parallel()
	ctx, base, api := openAccessibilityPage(t)

	pressAccessibilityKey(t, ctx, "\t")
	skip := evalValue[struct {
		Tag          string  `json:"tag"`
		Class        string  `json:"class"`
		Key          string  `json:"key"`
		Text         string  `json:"text"`
		Href         string  `json:"href"`
		FocusVisible bool    `json:"focusVisible"`
		OutlineStyle string  `json:"outlineStyle"`
		OutlineWidth float64 `json:"outlineWidth"`
		Top          float64 `json:"top"`
		Left         float64 `json:"left"`
		Width        float64 `json:"width"`
		Height       float64 `json:"height"`
		ZIndex       float64 `json:"zIndex"`
		HeaderZIndex float64 `json:"headerZIndex"`
	}](t, ctx, `(() => {
		const el = document.activeElement;
		if (!el) return {};
		const style = getComputedStyle(el);
		const rect = el.getBoundingClientRect();
		const header = document.querySelector("header");
		return {
			tag: el.tagName || "",
			class: el.className || "",
			key: el.dataset.focusKey || "",
			text: (el.textContent || "").trim(),
			href: el.getAttribute("href") || "",
			focusVisible: el.matches(":focus-visible"),
			outlineStyle: style.outlineStyle,
			outlineWidth: parseFloat(style.outlineWidth) || 0,
			top: rect.top,
			left: rect.left,
			width: rect.width,
			height: rect.height,
			zIndex: parseFloat(style.zIndex) || 0,
			headerZIndex: header ? (parseFloat(getComputedStyle(header).zIndex) || 0) : 0,
		};
	})()`)
	if skip.Tag != "A" || !strings.Contains(skip.Class, "skip-link") || skip.Key != "skip-link" ||
		skip.Text != "Skip to content" || skip.Href != "#content" {
		t.Fatalf("first Tab stop = %+v, want skip link", skip)
	}
	if !skip.FocusVisible || skip.OutlineStyle == "none" || skip.OutlineWidth < 2 {
		t.Errorf("skip link focus-visible style = %+v", skip)
	}
	if skip.Width <= 1 || skip.Height <= 1 || skip.Top < 0 || skip.Left < 0 || skip.ZIndex <= skip.HeaderZIndex {
		t.Errorf("focused skip link is not visibly above the sticky header: %+v", skip)
	}

	beforeEnter := appFetch(t, ctx).Count
	pressAccessibilityKey(t, ctx, "\r")
	waitAppCondition(t, ctx, `window.location.hash === "#content" && document.activeElement === document.getElementById("content")`)
	settleAppFrames(t, ctx)
	if got := evalValue[string](t, ctx, `window.location.hash`); got != "#content" {
		t.Errorf("hash after skip link = %q, want #content", got)
	}
	if got := evalValue[bool](t, ctx, `Boolean(document.getElementById("content")?.textContent.trim())`); !got {
		t.Error("main#content became empty after skip link activation")
	}
	if after := appFetch(t, ctx).Count; after != beforeEnter {
		t.Errorf("skip link activation changed fetch count from %d to %d", beforeEnter, after)
	}

	replay := evalValue[struct {
		Count       int      `json:"count"`
		SameAsTop   bool     `json:"sameAsTop"`
		Href        string   `json:"href"`
		Current     string   `json:"current"`
		Key         string   `json:"key"`
		NavReplay   int      `json:"navReplay"`
		NavHrefs    []string `json:"navHrefs"`
		NavKeys     []string `json:"navKeys"`
		MainPresent bool     `json:"mainPresent"`
	}](t, ctx, `(() => {
		const links = Array.from(document.querySelectorAll("a")).filter((a) => a.textContent.trim() === "Replay");
		const top = document.getElementById("replay-link");
		const navLinks = Array.from(document.querySelectorAll("nav#projects a"));
		return {
			count: links.length,
			sameAsTop: links.length === 1 && links[0] === top,
			href: top ? (top.getAttribute("href") || "") : "",
			current: top ? (top.getAttribute("aria-current") || "") : "",
			key: top ? (top.dataset.focusKey || "") : "",
			navReplay: document.querySelectorAll("nav#projects a.replay-link[data-project]").length,
			navHrefs: navLinks.map((a) => a.getAttribute("href") || ""),
			navKeys: navLinks.map((a) => a.dataset.focusKey || ""),
			mainPresent: document.querySelector("main#content") !== null,
		};
	})()`)
	if replay.Count != 1 || !replay.SameAsTop || replay.Href != "/replay/" || replay.Current != "" ||
		replay.Key != "replay-link" || replay.NavReplay != 0 || !replay.MainPresent {
		t.Errorf("replay link and main structure = %+v", replay)
	}
	if !slices.Equal(replay.NavHrefs, []string{"/", "/?project=example%2Fapp"}) ||
		!slices.Equal(replay.NavKeys, []string{"project:all", "project:example/app"}) {
		t.Errorf("project nav links = %v keys = %v", replay.NavHrefs, replay.NavKeys)
	}

	// Reload the page so sequential focus navigation starts from the document
	// beginning for the full keyboard traversal below.
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("reopen accessibility page: %v", err)
	}
	second := waitAppRequest(t, api)
	replyAccessibilityPage(t, second)
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	expandAccessibilityControls(t, ctx)

	tabStops := evalValue[[]accessibilityTabStop](t, ctx, `(() => {
		const nodes = Array.from(document.querySelectorAll("a[href], button, summary, input, select, textarea, [tabindex]"))
			.filter((el) => !el.disabled && el.tabIndex >= 0 && el.getClientRects().length > 0 &&
				getComputedStyle(el).visibility !== "hidden");
		return nodes.map((el) => ({
			key: el.dataset.focusKey || "",
			tag: el.tagName,
			id: el.id || "",
			text: (el.getAttribute("aria-label") || el.textContent || "").trim().slice(0, 80),
		}));
	})()`)
	if len(tabStops) < 20 {
		t.Fatalf("tab stops = %d, want all expanded dashboard controls", len(tabStops))
	}
	expectedKeys := map[string]bool{}
	for _, stop := range tabStops {
		if stop.Key == "" {
			t.Errorf("tab stop <%s id=%q text=%q> has no data-focus-key", stop.Tag, stop.ID, stop.Text)
			continue
		}
		if expectedKeys[stop.Key] {
			t.Errorf("duplicate data-focus-key %q", stop.Key)
		}
		expectedKeys[stop.Key] = true
	}
	if !evalValue[bool](t, ctx, `(() => {
		if (document.activeElement && document.activeElement.blur) document.activeElement.blur();
		return true;
	})()`) {
		t.Fatal("failed to clear initial focus")
	}
	visited := map[string]int{}
	for i := range tabStops {
		pressAccessibilityKey(t, ctx, "\t")
		focus := evalValue[accessibilityFocusState](t, ctx, `(() => {
			const el = document.activeElement;
			if (!el) return {};
			const transparent = (value) => !value || value === "rgba(0, 0, 0, 0)" || value === "transparent";
			const effectiveBg = (node) => {
				let current = node;
				while (current) {
					const bg = getComputedStyle(current).backgroundColor;
					if (!transparent(bg)) return bg;
					current = current.parentElement;
				}
				return getComputedStyle(document.body).backgroundColor;
			};
			const style = getComputedStyle(el);
			return {
				tag: el.tagName || "",
				key: el.dataset ? (el.dataset.focusKey || "") : "",
				id: el.id || "",
				focusVisible: el.matches(":focus-visible"),
				outlineStyle: style.outlineStyle,
				outlineWidth: parseFloat(style.outlineWidth) || 0,
				outlineColor: style.outlineColor,
				background: effectiveBg(el),
				rects: el.getClientRects().length,
			};
		})()`)
		if !focus.FocusVisible || focus.OutlineStyle == "none" || focus.OutlineWidth < 2 {
			t.Errorf("Tab stop %d <%s key=%q> lacks a visible focus outline: %+v", i+1, focus.Tag, focus.Key, focus)
		}
		if focus.OutlineColor != "" && focus.Background != "" {
			if ratio := contrastRatio(parseRGB(t, focus.OutlineColor), parseRGB(t, focus.Background)); ratio < 3 {
				t.Errorf("Tab stop %d <%s key=%q> focus outline contrast = %.2f (outline %s, bg %s), want at least 3",
					i+1, focus.Tag, focus.Key, ratio, focus.OutlineColor, focus.Background)
			}
		}
		if focus.Key == "" || focus.Rects == 0 {
			t.Errorf("Tab stop %d <%s id=%q> not focusable with a focus key: %+v", i+1, focus.Tag, focus.ID, focus)
		}
		visited[focus.Key]++
	}
	for key := range expectedKeys {
		if visited[key] == 0 {
			t.Errorf("keyboard Tab never reached focus key %q", key)
		}
	}
	for _, key := range []string{"refresh-toggle", "refresh-now"} {
		if expectedKeys[key] == false {
			t.Errorf("refresh control focus key %q is not reachable in the Tab pass", key)
		}
	}
	for key, count := range visited {
		if count > 1 {
			t.Errorf("focus key %q visited %d times in one Tab pass", key, count)
		}
	}
}

// TestAccessibilitySummaryNames checks that every summary and toggle button has
// a nonempty, distinct accessible name and that arrows stay out of the name.
func TestAccessibilitySummaryNames(t *testing.T) {
	t.Parallel()
	ctx, _, _ := openAccessibilityPage(t)
	expandAccessibilityControls(t, ctx)

	controls := evalValue[[]struct {
		Tag       string `json:"tag"`
		Class     string `json:"class"`
		Key       string `json:"key"`
		Name      string `json:"name"`
		Visible   bool   `json:"visible"`
		TextField string `json:"textField"`
	}](t, ctx, `(() => Array.from(document.querySelectorAll("summary, button"))
		.filter((el) => el.getClientRects().length > 0 && !el.closest("[hidden]"))
		.map((el) => ({
			tag: el.tagName,
			class: el.className || "",
			key: el.dataset.focusKey || "",
			name: (el.getAttribute("aria-label") || el.textContent || "").trim(),
			visible: el.getClientRects().length > 0,
			textField: (el.textContent || "").trim(),
		})))()`)
	if len(controls) < 20 {
		t.Fatalf("summary and toggle controls = %d, want all dashboard controls", len(controls))
	}
	names := map[string]string{}
	for _, control := range controls {
		name := strings.Join(strings.Fields(control.Name), " ")
		if name == "" {
			t.Errorf("control <%s class=%q key=%q> has an empty accessible name", control.Tag, control.Class, control.Key)
			continue
		}
		if strings.ContainsAny(name, "\u25b8\u25be") {
			t.Errorf("control <%s class=%q> accessible name contains an arrow: %q", control.Tag, control.Class, name)
		}
		if previous, exists := names[name]; exists {
			t.Errorf("accessible name %q is shared by %q and %q", name, previous, control.Key)
		}
		names[name] = control.Key
	}
	wantNames := []string{
		"Needs you (2)",
		"Agent anomalies (active 2 · main issue not recorded)",
		"Tasks (2)",
		"Decisions (6 · 2 user)",
		"Details for example/app#18",
		"More in In progress: 2 more: 2 In progress",
		"How these numbers are counted",
		"Data table: Token usage by day (chart:example/app:tokens)",
	}
	for _, want := range wantNames {
		if _, ok := names[want]; !ok {
			t.Errorf("missing accessible name %q", want)
		}
	}
	if got, ok := names["Data table: Token usage by day (chart:example/app:tokens)"]; !ok || got != "chart:example/app:tokens" {
		t.Errorf("token chart data table accessible name belongs to %q", got)
	}
	if got, ok := names["More in In progress: 2 more: 2 In progress"]; !ok || got != "units-collapse:in-progress" {
		t.Errorf("units collapse accessible name belongs to %q", got)
	}
	rootFound := false
	taskFound := false
	for name := range names {
		if strings.HasPrefix(name, "Units without a task") {
			rootFound = true
		}
		if strings.Contains(name, "example/app") && strings.Contains(name, "2 / 6 landed") &&
			strings.Contains(name, "owner:") {
			taskFound = true
		}
	}
	if !rootFound {
		t.Error("missing accessible name for Units without a task summary")
	}
	if !taskFound {
		t.Error("missing accessible name carrying project, owner and landed progress for task row")
	}

	axNames := accessibilityControlNames(t, ctx)
	if len(axNames) != len(controls) {
		t.Errorf("accessible tree controls = %d, want %d", len(axNames), len(controls))
	}
	axSeen := map[string]bool{}
	for _, name := range axNames {
		normalized := strings.Join(strings.Fields(name), " ")
		if normalized == "" {
			t.Error("accessibility tree control has an empty name")
			continue
		}
		if strings.ContainsAny(normalized, "\u25b8\u25be") {
			t.Errorf("accessibility tree control name contains an arrow: %q", normalized)
		}
		if axSeen[normalized] {
			t.Errorf("accessibility tree control name %q is duplicated", normalized)
		}
		axSeen[normalized] = true
	}
	for _, want := range wantNames {
		if !axSeen[want] {
			t.Errorf("accessibility tree is missing control name %q", want)
		}
	}
}

func accessibilityControlNames(t *testing.T, ctx context.Context) []string {
	t.Helper()
	var nodes []*accessibility.Node
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		result, err := cdp.Call(ctx, target, accessibility.GetFullAXTree, accessibility.GetFullAXTreeParams{})
		if err != nil {
			return err
		}
		nodes = result.Nodes
		return nil
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("read accessibility tree: %v", err)
	}
	var names []string
	for _, node := range nodes {
		if node.Ignored || node.Role == nil || node.Name == nil {
			continue
		}
		var role, name string
		if err := json.Unmarshal(node.Role.Value, &role); err != nil {
			continue
		}
		if role != "button" && role != "DisclosureTriangle" {
			continue
		}
		if err := json.Unmarshal(node.Name.Value, &name); err != nil {
			continue
		}
		names = append(names, name)
	}
	return names
}

func emulatePrefersReducedMotion(t *testing.T, ctx context.Context, value string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: value}},
		})
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("emulate prefers-reduced-motion %s: %v", value, err)
	}
}

// TestAccessibilityRefreshControlsKeyboard checks the refresh controls and the
// changed-since-last-viewed marker through real keyboard activation and unique
// focus keys.
func TestAccessibilityRefreshControlsKeyboard(t *testing.T) {
	t.Parallel()
	ctx, _, api := openAccessibilityPage(t)

	keys := evalValue[struct {
		All      []string `json:"all"`
		Unique   bool     `json:"unique"`
		Toggle   string   `json:"toggle"`
		Now      string   `json:"now"`
		Mark     string   `json:"mark"`
		Marker   string   `json:"marker"`
		MarkText string   `json:"markText"`
	}](t, ctx, `(() => {
		const all = Array.from(document.querySelectorAll("[data-focus-key]"))
			.map((el) => el.dataset.focusKey || "");
		return {
			all,
			unique: new Set(all).size === all.length && all.every((key) => key !== ""),
			toggle: document.getElementById("refresh-toggle")?.dataset.focusKey || "",
			now: document.getElementById("refresh-now")?.dataset.focusKey || "",
			mark: document.getElementById("mark-viewed")?.dataset.focusKey || "",
			marker: (document.getElementById("changed-marker")?.getAttribute("role") || "") + "/" +
				(document.getElementById("changed-marker")?.getAttribute("aria-live") || ""),
			markText: (document.getElementById("mark-viewed")?.textContent || "").trim(),
		};
	})()`)
	if !keys.Unique {
		t.Errorf("data-focus-key values are not unique or not all set: %v", keys.All)
	}
	if keys.Toggle != "refresh-toggle" || keys.Now != "refresh-now" || keys.Mark != "mark-viewed" ||
		keys.Marker != "status/polite" || keys.MarkText != "Mark as viewed" {
		t.Errorf("refresh controls or marker keys = %+v", keys)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		if (document.activeElement && document.activeElement.blur) document.activeElement.blur();
		return true;
	})()`); !got {
		t.Fatal("failed to clear initial focus")
	}

	pressAccessibilityKey(t, ctx, "\t")
	if got := evalValue[string](t, ctx, `(document.activeElement?.dataset.focusKey || "")`); got != "skip-link" {
		t.Fatalf("first Tab stop = %q, want skip-link", got)
	}
	pressAccessibilityKey(t, ctx, "\t")
	if got := evalValue[string](t, ctx, `(document.activeElement?.dataset.focusKey || "")`); got != "replay-link" {
		t.Fatalf("second Tab stop = %q, want replay-link", got)
	}
	pressAccessibilityKey(t, ctx, "\t")
	if got := evalValue[string](t, ctx, `(document.activeElement?.id || "")`); got != "refresh-toggle" {
		t.Fatalf("third Tab stop = %q, want refresh-toggle", got)
	}

	fetchBefore := appFetch(t, ctx).Count
	pressAccessibilityKey(t, ctx, "\r")
	toggled := readAppRefreshControls(t, ctx)
	if toggled.ToggleText != "Resume refresh" {
		t.Errorf("refresh toggle text after Enter = %q, want Resume refresh", toggled.ToggleText)
	}
	if after := appFetch(t, ctx).Count; after != fetchBefore {
		t.Errorf("pausing refresh changed fetch count from %d to %d", fetchBefore, after)
	}

	pressAccessibilityKey(t, ctx, "\t")
	focus := evalValue[accessibilityFocusState](t, ctx, `(() => {
		const el = document.activeElement;
		if (!el) return {};
		const style = getComputedStyle(el);
		return {
			tag: el.tagName || "",
			key: el.dataset ? (el.dataset.focusKey || "") : "",
			id: el.id || "",
			focusVisible: el.matches(":focus-visible"),
			outlineStyle: style.outlineStyle,
			outlineWidth: parseFloat(style.outlineWidth) || 0,
			rects: el.getClientRects().length,
		};
	})()`)
	if focus.ID != "refresh-now" || focus.Key != "refresh-now" || !focus.FocusVisible ||
		focus.OutlineStyle == "none" || focus.OutlineWidth < 2 {
		t.Fatalf("focus on Refresh now = %+v", focus)
	}

	fetchBefore = appFetch(t, ctx).Count
	pressAccessibilityKey(t, ctx, "\r")
	manual := waitAppRequest(t, api)
	if manual.method != "GET" || manual.path != "/api/v1/dashboard" || manual.rawQuery != "" {
		t.Errorf("manual keyboard refresh = %s %s?%s, want GET /api/v1/dashboard", manual.method, manual.path, manual.rawQuery)
	}
	if after := appFetch(t, ctx).Count; after != fetchBefore+1 {
		t.Errorf("manual keyboard refresh fetch count = %d, want %d", after, fetchBefore+1)
	}
	replyApp(t, manual, http.StatusOK, "application/json", marshalDocument(t, homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:05:00+08:00", "Accessibility keyboard change", true,
	)))
	waitAppState(t, ctx, "ok")
	waitAppCondition(t, ctx, `(() => {
		const marker = document.getElementById("changed-marker");
		return Boolean(marker && !marker.hidden && document.getElementById("refresh-toggle")?.textContent === "Resume refresh");
	})()`)

	pressAccessibilityKey(t, ctx, "\t")
	markFocus := evalValue[accessibilityFocusState](t, ctx, `(() => {
		const el = document.activeElement;
		if (!el) return {};
		const style = getComputedStyle(el);
		return {
			tag: el.tagName || "",
			key: el.dataset ? (el.dataset.focusKey || "") : "",
			id: el.id || "",
			focusVisible: el.matches(":focus-visible"),
			outlineStyle: style.outlineStyle,
			outlineWidth: parseFloat(style.outlineWidth) || 0,
			rects: el.getClientRects().length,
		};
	})()`)
	if markFocus.ID != "mark-viewed" || markFocus.Key != "mark-viewed" || !markFocus.FocusVisible ||
		markFocus.OutlineStyle == "none" || markFocus.OutlineWidth < 2 {
		t.Fatalf("focus on Mark as viewed = %+v", markFocus)
	}

	fetchBefore = appFetch(t, ctx).Count
	pressAccessibilityKey(t, ctx, "\r")
	if got := readAppRefreshControls(t, ctx); !got.MarkerHidden {
		t.Errorf("changed marker after keyboard Mark as viewed = %+v", got)
	}
	if after := appFetch(t, ctx).Count; after != fetchBefore {
		t.Errorf("Mark as viewed changed fetch count from %d to %d", fetchBefore, after)
	}
	if got := evalValue[string](t, ctx, `document.getElementById("refresh-toggle").textContent.trim()`); got != "Resume refresh" {
		t.Errorf("Mark as viewed changed pause state: toggle text = %q", got)
	}
}

type accessibilityContrastSample struct {
	Name string `json:"name"`
	FG   string `json:"fg"`
	BG   string `json:"bg"`
}

type accessibilityContrastReport struct {
	Text              []accessibilityContrastSample `json:"text"`
	Shape             []accessibilityContrastSample `json:"shape"`
	FocusActiveKey    string                        `json:"focusActiveKey"`
	FocusOutlineColor string                        `json:"focusOutlineColor"`
	FocusOutlineStyle string                        `json:"focusOutlineStyle"`
	FocusOutlineWidth float64                       `json:"focusOutlineWidth"`
	FocusBackgrounds  []accessibilityContrastSample `json:"focusBackgrounds"`
}

const accessibilityContrastExpr = `(() => {
	const transparent = (value) => !value || value === "rgba(0, 0, 0, 0)" || value === "transparent";
	const effectiveBg = (el) => {
		let node = el;
		while (node) {
			const bg = getComputedStyle(node).backgroundColor;
			if (!transparent(bg)) return bg;
			node = node.parentElement;
		}
		return getComputedStyle(document.body).backgroundColor;
	};
	const text = [];
	const shape = [];
	const addText = (name, el) => {
		if (!el) return;
		text.push({ name, fg: getComputedStyle(el).color, bg: effectiveBg(el) });
	};
	const addShape = (name, fg, bg) => {
		if (!fg || transparent(fg) || !bg || transparent(bg)) return;
		shape.push({ name, fg, bg });
	};
	document.querySelectorAll(".status-pill").forEach((el, index) => {
		addText("status-pill " + index + " " + (el.className || "") + " " + (el.textContent || "").trim(), el);
	});
	document.querySelectorAll(".unit-column > h3").forEach((el, index) => {
		const column = el.closest(".unit-column")?.dataset.column || String(index);
		addText("unit-column-header " + column + " " + (el.textContent || "").trim(), el);
		const style = getComputedStyle(el);
		addShape("unit-column-border " + column, style.borderBottomColor, effectiveBg(el));
	});
	document.querySelectorAll(".decision-choice").forEach((el, index) => {
		addText("decision-choice " + index, el);
	});
	document.querySelectorAll(".progress-segment").forEach((el, index) => {
		const column = el.dataset.column || String(index);
		addShape("progress-segment " + column + " " + index,
			getComputedStyle(el).backgroundColor, effectiveBg(el.parentElement));
	});
	document.querySelectorAll("a[href]").forEach((el, index) => {
		const name = el.dataset.focusKey || (el.textContent || "").trim().slice(0, 30);
		addText("link " + index + " " + name, el);
	});
	for (const selector of [".badge", ".agent-status", ".kind-tag", ".project"]) {
		document.querySelectorAll(selector).forEach((el, index) => {
			addText(selector + " " + index + " " + (el.textContent || "").trim().slice(0, 30), el);
		});
	}
	document.querySelectorAll(".refresh-controls button, .unit-toggle").forEach((el, index) => {
		const label = el.id || el.className || el.dataset.focusKey || String(index);
		const style = getComputedStyle(el);
		addText("control " + index + " " + label, el);
		addShape("control-border " + index + " " + label + " own", style.borderTopColor, effectiveBg(el));
		const parentBg = el.parentElement ? effectiveBg(el.parentElement) : effectiveBg(el);
		addShape("control-border " + index + " " + label + " parent", style.borderTopColor, parentBg);
	});
	const status = document.getElementById("status");
	const header = document.querySelector("header");
	for (const state of ["loading", "ok", "stale", "incomplete", "unknown-project", "no-projects"]) {
		status.dataset.state = state;
		const style = getComputedStyle(status);
		addText("status " + state, status);
		addShape("status-border " + state + " own", style.borderLeftColor, style.backgroundColor);
		const headerBg = header ? getComputedStyle(header).backgroundColor : effectiveBg(status);
		addShape("status-border " + state + " header", style.borderLeftColor, headerBg);
	}
	const marker = document.getElementById("changed-marker");
	if (marker) {
		marker.hidden = false;
		const style = getComputedStyle(marker);
		addText("changed-marker", marker);
		addShape("changed-marker-border own", style.borderLeftColor, style.backgroundColor);
		addShape("changed-marker-border parent", style.borderLeftColor, effectiveBg(marker.parentElement));
	}
	const active = document.activeElement;
	const activeStyle = active ? getComputedStyle(active) : null;
	const probe = document.createElement("span");
	document.body.append(probe);
	const bgOf = (name) => {
		probe.style.backgroundColor = "var(" + name + ")";
		const value = getComputedStyle(probe).backgroundColor;
		probe.style.backgroundColor = "";
		return value;
	};
	const focusBackgrounds = ["--bg", "--surface", "--surface-alt", "--warn-bg", "--danger-bg"]
		.map((name) => ({ name, fg: "", bg: bgOf(name) }));
	probe.remove();
	return {
		text,
		shape,
		focusActiveKey: active ? ((active.dataset && active.dataset.focusKey) || active.tagName || "") : "",
		focusOutlineColor: activeStyle ? activeStyle.outlineColor : "",
		focusOutlineStyle: activeStyle ? activeStyle.outlineStyle : "",
		focusOutlineWidth: activeStyle ? (parseFloat(activeStyle.outlineWidth) || 0) : 0,
		focusBackgrounds,
	};
})()`

// TestAccessibilityStatusContrast checks text, border, progress segment,
// control and focus outline contrast in light and dark schemes.
func TestAccessibilityStatusContrast(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	doc := homepageIntegrationMutatedWalkthrough(
		t, "2026-12-17T10:00:00+08:00", "Contrast check question", true,
	)
	active := doc["active"].(map[string]any)
	units := append([]any{}, active["units"].([]any)...)
	units = append(units,
		homepageIntegrationExtraUnit(50, "example/app", "Submitted"),
		homepageIntegrationExtraUnit(51, "example/app", "Unboarded"),
		homepageIntegrationExtraUnit(52, "example/app", "Returned"),
	)
	active["units"] = units
	tasks := active["tasks"].([]any)
	task := tasks[0].(map[string]any)
	allUnits := append([]any{}, task["all_units"].([]any)...)
	allUnits = append(allUnits,
		homepageIntegrationExtraUnit(53, "example/app", "Submitted"),
		homepageIntegrationExtraUnit(54, "example/app", "Mystery"),
	)
	task["all_units"] = allUnits
	renderValue(t, ctx, doc, "example/app")
	expandAccessibilityControls(t, ctx)

	if got := evalValue[bool](t, ctx, `(() => {
		if (document.activeElement && document.activeElement.blur) document.activeElement.blur();
		return true;
	})()`); !got {
		t.Fatal("failed to clear initial focus")
	}
	pressAccessibilityKey(t, ctx, "\t")
	if got := evalValue[string](t, ctx, `(document.activeElement?.dataset?.focusKey || "")`); got != "skip-link" {
		t.Fatalf("focused element before contrast check = %q, want skip-link", got)
	}

	for _, scheme := range []string{"light", "dark"} {
		t.Run(scheme, func(t *testing.T) {
			emulateColorScheme(t, ctx, scheme)
			report := evalValue[accessibilityContrastReport](t, ctx, accessibilityContrastExpr)
			var textNames strings.Builder
			for _, sample := range report.Text {
				textNames.WriteString(sample.Name)
				textNames.WriteString("\n")
				ratio := contrastRatio(parseRGB(t, sample.FG), parseRGB(t, sample.BG))
				if ratio < 4.5 {
					t.Errorf("%s text contrast = %.2f (fg %s, bg %s), want at least 4.5",
						sample.Name, ratio, sample.FG, sample.BG)
				}
			}
			var shapeNames strings.Builder
			for _, sample := range report.Shape {
				shapeNames.WriteString(sample.Name)
				shapeNames.WriteString("\n")
				ratio := contrastRatio(parseRGB(t, sample.FG), parseRGB(t, sample.BG))
				if ratio < 3 {
					t.Errorf("%s shape contrast = %.2f (fg %s, bg %s), want at least 3",
						sample.Name, ratio, sample.FG, sample.BG)
				}
			}
			for _, want := range []string{
				"status-pill", "column-queued", "column-in-progress", "column-in-review",
				"column-ready-to-land", "column-done", "column-other",
				"unit-column-header queued", "unit-column-header in-progress",
				"unit-column-header in-review", "unit-column-header ready-to-land Ready to land",
				"unit-column-header done", "unit-column-header other Other",
				"decision-choice 0", "status loading", "status ok", "status stale",
				"status incomplete", "status unknown-project", "status no-projects",
				"changed-marker",
			} {
				if !strings.Contains(textNames.String(), want) {
					t.Errorf("text contrast samples are missing %q", want)
				}
			}
			for _, want := range []string{
				"progress-segment queued", "progress-segment in-progress", "progress-segment in-review",
				"progress-segment ready-to-land", "progress-segment done", "progress-segment other",
				"unit-column-border", "status-border stale", "status-border ok",
				"changed-marker-border", "control-border",
			} {
				if !strings.Contains(shapeNames.String(), want) {
					t.Errorf("shape contrast samples are missing %q", want)
				}
			}
			if report.FocusActiveKey != "skip-link" {
				t.Errorf("focused element during contrast check = %q, want skip-link", report.FocusActiveKey)
			}
			if report.FocusOutlineStyle == "none" || report.FocusOutlineWidth < 2 {
				t.Errorf("focus outline style = %q width = %.1f, want solid at least 2px",
					report.FocusOutlineStyle, report.FocusOutlineWidth)
			}
			focusColor := parseRGB(t, report.FocusOutlineColor)
			if len(report.FocusBackgrounds) == 0 {
				t.Fatal("focus outline background samples are missing")
			}
			for _, bg := range report.FocusBackgrounds {
				ratio := contrastRatio(focusColor, parseRGB(t, bg.BG))
				if ratio < 3 {
					t.Errorf("focus outline contrast against %s (%s) = %.2f, want at least 3",
						bg.Name, bg.BG, ratio)
				}
			}
		})
	}
}

// TestAccessibilityReducedMotionAndStickyStatus checks that reduced motion
// disables transitions, animations and smooth scrolling, and that the status
// stays inside the viewport while the page is scrolled to the bottom.
func TestAccessibilityReducedMotionAndStickyStatus(t *testing.T) {
	t.Parallel()
	ctx, _, _ := openAccessibilityPage(t)
	expandAccessibilityControls(t, ctx)
	emulatePrefersReducedMotion(t, ctx, "reduce")

	motion := evalValue[struct {
		Matches           bool   `json:"matches"`
		Transition        string `json:"transition"`
		Animation         string `json:"animation"`
		AnimationDuration string `json:"animationDuration"`
		ScrollBehavior    string `json:"scrollBehavior"`
	}](t, ctx, `(() => {
		const probe = document.createElement("div");
		probe.style.transition = "opacity 1s linear";
		probe.style.animation = "pulse 1s linear infinite";
		document.body.append(probe);
		const probeStyle = getComputedStyle(probe);
		const transition = probeStyle.transitionDuration;
		const animation = probeStyle.animationName;
		const animationDuration = probeStyle.animationDuration;
		probe.remove();
		const root = document.documentElement;
		const previous = root.style.scrollBehavior;
		root.style.scrollBehavior = "smooth";
		const scrollBehavior = getComputedStyle(root).scrollBehavior;
		root.style.scrollBehavior = previous;
		return {
			matches: window.matchMedia("(prefers-reduced-motion: reduce)").matches,
			transition: transition,
			animation: animation,
			animationDuration: animationDuration,
			scrollBehavior: scrollBehavior,
		};
	})()`)
	if !motion.Matches {
		t.Fatal("prefers-reduced-motion emulation did not match")
	}
	for _, part := range strings.Split(motion.Transition, ",") {
		if strings.TrimSpace(part) != "0s" {
			t.Errorf("reduced motion transition duration = %q, want 0s", motion.Transition)
			break
		}
	}
	if motion.Animation != "none" {
		t.Errorf("reduced motion animation name = %q, want none", motion.Animation)
	}
	for _, part := range strings.Split(motion.AnimationDuration, ",") {
		if strings.TrimSpace(part) != "0s" {
			t.Errorf("reduced motion animation duration = %q, want 0s", motion.AnimationDuration)
			break
		}
	}
	if motion.ScrollBehavior != "auto" {
		t.Errorf("reduced motion scroll-behavior = %q, want auto", motion.ScrollBehavior)
	}

	evalValue[bool](t, ctx, `(() => {
		window.scrollTo(0, document.documentElement.scrollHeight);
		return true;
	})()`)
	settleAppFrames(t, ctx)
	sticky := evalValue[struct {
		ScrollY       float64 `json:"scrollY"`
		MaxScroll     float64 `json:"maxScroll"`
		HeaderPos     string  `json:"headerPos"`
		HeaderTop     float64 `json:"headerTop"`
		StatusTop     float64 `json:"statusTop"`
		StatusBottom  float64 `json:"statusBottom"`
		StatusLeft    float64 `json:"statusLeft"`
		StatusRight   float64 `json:"statusRight"`
		StatusVisible bool    `json:"statusVisible"`
		InHeader      bool    `json:"inHeader"`
		ToggleTop     float64 `json:"toggleTop"`
		ToggleBottom  float64 `json:"toggleBottom"`
		NowTop        float64 `json:"nowTop"`
		NowBottom     float64 `json:"nowBottom"`
		ControlsVis   bool    `json:"controlsVisible"`
		InnerWidth    float64 `json:"innerWidth"`
		InnerHeight   float64 `json:"innerHeight"`
	}](t, ctx, `(() => {
		const header = document.querySelector("header");
		const status = document.getElementById("status");
		const toggle = document.getElementById("refresh-toggle");
		const now = document.getElementById("refresh-now");
		const headerRect = header ? header.getBoundingClientRect() : null;
		const rect = status ? status.getBoundingClientRect() : null;
		const toggleRect = toggle ? toggle.getBoundingClientRect() : null;
		const nowRect = now ? now.getBoundingClientRect() : null;
		return {
			scrollY: window.scrollY,
			maxScroll: document.documentElement.scrollHeight - window.innerHeight,
			headerPos: header ? getComputedStyle(header).position : "",
			headerTop: headerRect ? headerRect.top : -1,
			statusTop: rect ? rect.top : -1,
			statusBottom: rect ? rect.bottom : -1,
			statusLeft: rect ? rect.left : -1,
			statusRight: rect ? rect.right : -1,
			statusVisible: Boolean(status && status.getClientRects().length > 0),
			inHeader: Boolean(header && status && header.contains(status)),
			toggleTop: toggleRect ? toggleRect.top : -1,
			toggleBottom: toggleRect ? toggleRect.bottom : -1,
			nowTop: nowRect ? nowRect.top : -1,
			nowBottom: nowRect ? nowRect.bottom : -1,
			controlsVisible: Boolean(toggle && now && toggle.getClientRects().length > 0 && now.getClientRects().length > 0),
			innerWidth: window.innerWidth,
			innerHeight: window.innerHeight,
		};
	})()`)
	if sticky.ScrollY <= 0 || sticky.ScrollY < sticky.MaxScroll-2 {
		t.Fatalf("page did not scroll to bottom: %+v", sticky)
	}
	if sticky.HeaderPos != "sticky" || sticky.HeaderTop < -0.5 || sticky.HeaderTop > 0.5 {
		t.Errorf("header position while scrolled = %+v", sticky)
	}
	if !sticky.StatusVisible || !sticky.InHeader || sticky.StatusTop < 0 || sticky.StatusBottom > sticky.InnerHeight ||
		sticky.StatusLeft < 0 || sticky.StatusRight > sticky.InnerWidth {
		t.Errorf("status while scrolled to bottom = %+v, want visible inside viewport", sticky)
	}
	if !sticky.ControlsVis || sticky.ToggleTop < 0 || sticky.ToggleBottom > sticky.InnerHeight ||
		sticky.NowTop < 0 || sticky.NowBottom > sticky.InnerHeight {
		t.Errorf("refresh controls while scrolled to bottom = %+v, want visible inside viewport", sticky)
	}
}

type accessibilityProgressBar struct {
	Role             string `json:"role"`
	AriaLabel        string `json:"ariaLabel"`
	Title            string `json:"title"`
	Breakdown        string `json:"breakdown"`
	BreakdownVisible bool   `json:"breakdownVisible"`
	Segments         int    `json:"segments"`
	SegmentTitles    bool   `json:"segmentTitles"`
	SummaryText      string `json:"summaryText"`
}

// TestAccessibilityProgressTextBreakdown checks that every progress bar has a
// visible text breakdown matching its aria-label, so progress is not conveyed
// by color alone.
func TestAccessibilityProgressTextBreakdown(t *testing.T) {
	t.Parallel()
	ctx, _, _ := openAccessibilityPage(t)
	expandAccessibilityControls(t, ctx)

	bars := evalValue[[]accessibilityProgressBar](t, ctx, `(() => Array.from(document.querySelectorAll("main .progress-bar")).map((bar) => {
		const summary = bar.closest("summary");
		const breakdown = summary ? summary.querySelector(".progress-breakdown") : null;
		const segments = Array.from(bar.querySelectorAll(".progress-segment"));
		return {
			role: bar.getAttribute("role") || "",
			ariaLabel: bar.getAttribute("aria-label") || "",
			title: bar.getAttribute("title") || "",
			breakdown: breakdown ? (breakdown.textContent || "") : "",
			breakdownVisible: Boolean(breakdown && breakdown.getClientRects().length > 0 &&
				!breakdown.closest("[hidden]") && getComputedStyle(breakdown).display !== "none"),
			segments: segments.length,
			segmentTitles: segments.every((segment) => (segment.getAttribute("title") || "") !== ""),
			summaryText: summary ? (summary.textContent || "") : "",
		};
	}))()`)
	if len(bars) < 2 {
		t.Fatalf("progress bars = %d, want task and units-without-task bars", len(bars))
	}
	sawOther := false
	sawDone := false
	for i, bar := range bars {
		if bar.Role != "img" || bar.AriaLabel == "" || bar.Title != bar.AriaLabel {
			t.Errorf("progress bar %d role/aria/title = %q/%q/%q", i, bar.Role, bar.AriaLabel, bar.Title)
		}
		if bar.Breakdown == "" || !bar.BreakdownVisible {
			t.Errorf("progress bar %d breakdown = %q visible=%v, want visible text", i, bar.Breakdown, bar.BreakdownVisible)
		}
		wantBreakdown := bar.AriaLabel
		if strings.HasPrefix(wantBreakdown, "Unit progress: ") {
			wantBreakdown = strings.TrimPrefix(wantBreakdown, "Unit progress: ")
		}
		if wantBreakdown == "" || bar.Breakdown != wantBreakdown {
			t.Errorf("progress bar %d breakdown = %q, want %q from aria-label %q",
				i, bar.Breakdown, wantBreakdown, bar.AriaLabel)
		}
		if !strings.Contains(bar.SummaryText, bar.Breakdown) {
			t.Errorf("progress bar %d summary text %q omits breakdown %q", i, bar.SummaryText, bar.Breakdown)
		}
		if bar.Segments == 0 || !bar.SegmentTitles {
			t.Errorf("progress bar %d segments = %d with titles=%v, want titled segments", i, bar.Segments, bar.SegmentTitles)
		}
		sawOther = sawOther || strings.Contains(bar.Breakdown, "Other")
		sawDone = sawDone || strings.Contains(bar.Breakdown, "Done")
	}
	if !sawOther || !sawDone {
		t.Errorf("progress breakdowns missing Done=%v Other=%v coverage", sawDone, sawOther)
	}
}

// TestAccessibilityKeyboardOperations checks that section toggles, unit card
// toggles, task and decision summaries, the statistics method and nested chart details
// all work with real Tab/Enter/Space keyboard input without trapping focus.
func TestAccessibilityKeyboardOperations(t *testing.T) {
	t.Parallel()
	ctx, _, _ := openAccessibilityPage(t)
	if !evalValue[bool](t, ctx, `(() => {
		if (document.activeElement && document.activeElement.blur) document.activeElement.blur();
		return true;
	})()`) {
		t.Fatal("failed to clear initial focus")
	}
	visited := map[string]int{}
	activeKey := func() string {
		return evalValue[string](t, ctx, `document.activeElement && document.activeElement.dataset
			? (document.activeElement.dataset.focusKey || "") : ""`)
	}
	tabUntil := func(what string, match func(string) bool) string {
		t.Helper()
		for step := 0; step < 500; step++ {
			pressAccessibilityKey(t, ctx, "\t")
			key := activeKey()
			if key == "" {
				t.Fatalf("Tab step %d for %s left focus on an element without a focus key", step+1, what)
			}
			visited[key] += 1
			if visited[key] > 2 {
				t.Fatalf("keyboard focus trapped on %q while looking for %s", key, what)
			}
			if match(key) {
				return key
			}
		}
		t.Fatalf("keyboard Tab never reached %s", what)
		return ""
	}
	requireKey := func(want, what string) {
		t.Helper()
		if got := activeKey(); got != want {
			t.Fatalf("focus after %s = %q, want %q", what, got, want)
		}
	}

	tabUntil("Needs you toggle", func(key string) bool { return key == "section-toggle:needs" })
	pressAccessibilityKey(t, ctx, " ")
	if !evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#needs > h2 > .section-toggle");
		const body = document.getElementById("needs-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden &&
			document.getElementById("needs").querySelector(".waiting-item").getClientRects().length > 0);
	})()`) {
		t.Error("Space did not expand Needs you")
	}
	requireKey("section-toggle:needs", "Space on Needs you")
	pressAccessibilityKey(t, ctx, " ")
	if !evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#needs > h2 > .section-toggle");
		const body = document.getElementById("needs-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" && body && body.hidden);
	})()`) {
		t.Error("Space did not collapse Needs you")
	}

	tabUntil("Tasks toggle", func(key string) bool { return key == "section-toggle:tasks" })
	pressAccessibilityKey(t, ctx, "\r")
	if !evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#tasks > h2 > .section-toggle");
		const body = document.getElementById("tasks-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden);
	})()`) {
		t.Error("Enter did not expand Tasks")
	}
	requireKey("section-toggle:tasks", "Enter on Tasks")

	tabUntil("task summary", func(key string) bool { return strings.HasPrefix(key, "task:") })
	taskKey := activeKey()
	pressAccessibilityKey(t, ctx, "\r")
	if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const summary = document.querySelector('[data-focus-key=%s]');
		const details = summary ? summary.closest("details") : null;
		return Boolean(details && details.open);
	})()`, jsLiteral(taskKey))) {
		t.Errorf("Enter did not open task details for %q", taskKey)
	}
	requireKey(taskKey, "Enter on task summary")

	tabUntil("unit card toggle", func(key string) bool { return strings.HasPrefix(key, "unit-toggle:") })
	unitKey := activeKey()
	pressAccessibilityKey(t, ctx, "\r")
	if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const button = document.querySelector('[data-focus-key=%s]');
		const details = button ? document.getElementById(button.getAttribute("aria-controls") || "") : null;
		return Boolean(button && button.getAttribute("aria-expanded") === "true" && details && !details.hidden);
	})()`, jsLiteral(unitKey))) {
		t.Errorf("Enter did not expand unit card %q", unitKey)
	}
	requireKey(unitKey, "Enter on unit card toggle")
	pressAccessibilityKey(t, ctx, " ")
	if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const button = document.querySelector('[data-focus-key=%s]');
		const details = button ? document.getElementById(button.getAttribute("aria-controls") || "") : null;
		return Boolean(button && button.getAttribute("aria-expanded") === "false" && details && details.hidden);
	})()`, jsLiteral(unitKey))) {
		t.Errorf("Space did not collapse unit card %q", unitKey)
	}

	tabUntil("Decisions toggle", func(key string) bool { return key == "section-toggle:decisions" })
	pressAccessibilityKey(t, ctx, "\r")
	if !evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#decisions > h2 > .section-toggle");
		const body = document.getElementById("decisions-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden);
	})()`) {
		t.Error("Enter did not expand Decisions")
	}
	tabUntil("decision summary", func(key string) bool { return strings.HasPrefix(key, "decision:") })
	decisionKey := activeKey()
	pressAccessibilityKey(t, ctx, "\r")
	if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const summary = document.querySelector('[data-focus-key=%s]');
		const details = summary ? summary.closest("details") : null;
		return Boolean(details && details.open);
	})()`, jsLiteral(decisionKey))) {
		t.Errorf("Enter did not open decision details for %q", decisionKey)
	}

	tabUntil("statistics method summary", func(key string) bool { return key == "stats-method:example/app" })
	pressAccessibilityKey(t, ctx, "\r")
	if !evalValue[bool](t, ctx, `document.querySelector('#stats details[data-key="stats-method:example/app"]').open`) {
		t.Error("Enter did not open How these numbers are counted")
	}
	tabUntil("chart details summary", func(key string) bool { return strings.HasPrefix(key, "chart:") })
	chartKey := activeKey()
	pressAccessibilityKey(t, ctx, "\r")
	if !evalValue[bool](t, ctx, fmt.Sprintf(`document.querySelector('[data-focus-key=%s]').closest("details").open`, jsLiteral(chartKey))) {
		t.Errorf("Enter did not open chart details for %q", chartKey)
	}
	requireKey(chartKey, "Enter on chart details summary")
}
