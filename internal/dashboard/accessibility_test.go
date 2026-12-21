package dashboard

import (
	"context"
	"encoding/json"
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
		if !focus.FocusVisible || focus.OutlineStyle == "none" || focus.OutlineWidth < 2 {
			t.Errorf("Tab stop %d <%s key=%q> lacks a visible focus outline: %+v", i+1, focus.Tag, focus.Key, focus)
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
		"Agent anomalies (2)",
		"Tasks (2)",
		"Decisions (4)",
		"Details for example/app#18",
		"More in In progress: 2 more: 2 In progress",
		"Trends by day for example/app",
		"Date and value for each point: Token usage",
	}
	for _, want := range wantNames {
		if _, ok := names[want]; !ok {
			t.Errorf("missing accessible name %q", want)
		}
	}
	if got, ok := names["Trends by day for example/app"]; !ok || got != "stats-trends:example/app" {
		t.Errorf("Trends by day accessible name belongs to %q", got)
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
		InnerWidth    float64 `json:"innerWidth"`
		InnerHeight   float64 `json:"innerHeight"`
	}](t, ctx, `(() => {
		const header = document.querySelector("header");
		const status = document.getElementById("status");
		const headerRect = header ? header.getBoundingClientRect() : null;
		const rect = status ? status.getBoundingClientRect() : null;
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
}
