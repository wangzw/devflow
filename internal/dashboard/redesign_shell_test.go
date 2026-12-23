package dashboard

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

const (
	redesignReloadStorageKey = "devflow.dashboard.redesign.last-reload-at"
	redesignIncompleteText   = "The page did not load completely; it will reload automatically"
)

func redesignResolveReference(ref string) (string, bool) {
	if ref == "" || strings.HasPrefix(ref, "#") {
		return "", false
	}
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "//") {
		return "", false
	}
	clean := ref
	if index := strings.IndexAny(clean, "?#"); index >= 0 {
		clean = clean[:index]
	}
	if clean == "" {
		return "", false
	}
	if strings.HasPrefix(clean, "/") {
		return strings.TrimPrefix(clean, "/"), true
	}
	resolved := path.Clean("redesign/" + clean)
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return "", false
	}
	return resolved, true
}

func redesignInlineViolations(source []byte) []string {
	var violations []string
	for _, tag := range tagRE.FindAllString(string(source), -1) {
		if isClosingTag(tag) {
			continue
		}
		if tagName(tag) == "style" {
			violations = append(violations, fmt.Sprintf("redesign shell has a style element: %s", tag))
		}
		for _, attr := range tagAttrs(tag) {
			if attr.name == "style" {
				violations = append(violations, fmt.Sprintf("redesign shell has an inline style attribute: %s", tag))
			}
			if strings.HasPrefix(attr.name, "on") {
				violations = append(violations, fmt.Sprintf("redesign shell has an event handler attribute %q: %s", attr.name, tag))
			}
			if attr.name == "href" || attr.name == "src" {
				lower := strings.ToLower(strings.TrimSpace(attr.value))
				if strings.HasPrefix(lower, "javascript:") {
					violations = append(violations, fmt.Sprintf("redesign shell has a javascript URL: %s", tag))
				}
				if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "//") {
					violations = append(violations, fmt.Sprintf("redesign shell references an external address: %s", tag))
				}
			}
		}
	}
	for _, match := range scriptRE.FindAllSubmatch(source, -1) {
		opening := tagAttrs("<script" + string(match[1]) + ">")
		if _, ok := attrValue(opening, "src"); !ok {
			violations = append(violations, fmt.Sprintf("redesign shell has an inline script element with no src: %s", match[0]))
		}
		if strings.TrimSpace(string(match[2])) != "" {
			violations = append(violations, fmt.Sprintf("redesign shell has an inline script element with content: %s", match[0]))
		}
	}
	return violations
}

func redesignContains(parent, target *htmlNode) bool {
	for _, child := range parent.children {
		if child == target || redesignContains(child, target) {
			return true
		}
	}
	return false
}

func checkRedesignCss(t *testing.T) {
	t.Helper()
	css := readSharedWebFile(t, "redesign/style.css")
	for _, want := range []string{
		".topbar", "flex-wrap: nowrap", ".projects", ".project-select", ".project-only",
		".views", ".topbar-tools", ".status", ".status-time", ".refresh-controls",
		".segmented", ".language", "main",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("redesign/style.css missing %q", want)
		}
	}
	lower := strings.ToLower(css)
	for _, forbidden := range []string{
		"proto-bar", "prototype", "data-theme", "sample.js", "stress.js", "server.py",
		"http://", "https://",
	} {
		if strings.Contains(lower, forbidden) {
			t.Errorf("redesign/style.css contains forbidden marker %q", forbidden)
		}
	}
}

func checkRedesignScripts(t *testing.T) {
	t.Helper()
	boot := readSharedWebFile(t, "redesign/boot.js")
	for _, want := range []string{
		`import("./app.js")`,
		`import("/shared/i18n.js")`,
		"applyDocumentLanguage",
		redesignReloadStorageKey,
		"sessionStorage",
		"60000",
		"reload",
	} {
		if !strings.Contains(boot, want) {
			t.Errorf("redesign/boot.js missing %q", want)
		}
	}
	app := readSharedWebFile(t, "redesign/app.js")
	for _, want := range []string{
		`/shared/i18n.js`, "applyDocumentLanguage", `./kernel.js`, "createController", "controller.start()",
	} {
		if !strings.Contains(app, want) {
			t.Errorf("redesign/app.js missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"fetch(", "setInterval", "setTimeout", "views.js", "model.js", "patch.js",
		"proto-bar", "prototype-config", "devflow.prototype", "sample.js", "stress.js",
		"server.py", "data-theme",
	} {
		if strings.Contains(app, forbidden) {
			t.Errorf("redesign/app.js entry contains %q", forbidden)
		}
	}
	for _, name := range []string{"redesign/index.html", "redesign/boot.js", "redesign/app.js", "redesign/style.css"} {
		content := strings.ToLower(readSharedWebFile(t, name))
		for _, forbidden := range []string{
			"proto-bar", "prototype-config", "devflow.prototype", "sample.js", "stress.js",
			"server.py", "data-theme",
		} {
			if strings.Contains(content, forbidden) {
				t.Errorf("%s contains forbidden marker %q", name, forbidden)
			}
		}
	}
	for _, name := range []string{"redesign/index.html", "redesign/boot.js", "redesign/style.css"} {
		content := strings.ToLower(readSharedWebFile(t, name))
		for _, forbidden := range []string{
			"shared/ui.js", "shared/charts.js", "charts.js", "model.js", "patch.js", "kernel.js", "views.js",
		} {
			if strings.Contains(content, forbidden) {
				t.Errorf("%s contains forbidden marker %q", name, forbidden)
			}
		}
	}
}

func TestRedesignShell(t *testing.T) {
	t.Run("static shell", func(t *testing.T) {
		t.Parallel()
		index := []byte(readSharedWebFile(t, "redesign/index.html"))
		root := parseHTMLDocument(t, index)

		htmlNodes := root.findTag("html")
		if len(htmlNodes) != 1 {
			t.Fatalf("found %d html elements, want 1", len(htmlNodes))
		}
		requireAttr(t, "html", htmlNodes[0], "lang", "en")
		titles := root.findTag("title")
		if len(titles) != 1 || strings.TrimSpace(titles[0].fullText()) == "" {
			t.Fatal("redesign/index.html has no non-empty title")
		}

		ids := map[string]int{}
		focusKeys := map[string]int{}
		for _, node := range root.findAll(func(node *htmlNode) bool {
			_, hasID := node.attr("id")
			_, hasKey := node.attr("data-focus-key")
			return hasID || hasKey
		}) {
			if id, ok := node.attr("id"); ok {
				ids[id]++
			}
			if key, ok := node.attr("data-focus-key"); ok {
				if key == "" {
					t.Errorf("<%s> has an empty data-focus-key", node.tag)
				}
				focusKeys[key]++
			}
		}
		for id, count := range ids {
			if count != 1 {
				t.Errorf("element id %q is used %d times, want 1", id, count)
			}
		}
		for key, count := range focusKeys {
			if count != 1 {
				t.Errorf("data-focus-key %q is used %d times, want 1", key, count)
			}
		}
		for _, node := range root.findAll(func(node *htmlNode) bool {
			switch node.tag {
			case "a", "button", "select", "input", "textarea":
				return true
			default:
				return false
			}
		}) {
			if key, ok := node.attr("data-focus-key"); !ok || key == "" {
				t.Errorf("<%s> is interactive without data-focus-key", node.tag)
			}
		}

		bodies := root.findTag("body")
		if len(bodies) != 1 {
			t.Fatalf("found %d body elements, want 1", len(bodies))
		}
		if len(bodies[0].children) == 0 {
			t.Fatal("body has no skip link")
		}
		skipLink := bodies[0].children[0]
		if skipLink.tag != "a" || !skipLink.hasClass("skip-link") {
			class, _ := skipLink.attr("class")
			t.Errorf("body first element = <%s class=%q>, want skip link anchor", skipLink.tag, class)
		}
		requireAttr(t, ".skip-link", skipLink, "href", "#content")
		requireAttr(t, ".skip-link", skipLink, "data-focus-key", "skip-link")
		requireText(t, ".skip-link", skipLink, "Skip to content")

		mains := root.findTag("main")
		if len(mains) != 1 {
			t.Fatalf("found %d main elements, want 1", len(mains))
		}
		requireAttr(t, "main", mains[0], "id", "content")
		requireAttr(t, "main", mains[0], "tabindex", "-1")
		if len(mains[0].children) != 0 {
			t.Errorf("main shell has %d children, want empty content area", len(mains[0].children))
		}

		var styles []string
		var iconHref string
		for _, link := range root.findTag("link") {
			rel, _ := link.attr("rel")
			href, _ := link.attr("href")
			switch rel {
			case "icon":
				iconHref = href
			case "stylesheet":
				styles = append(styles, href)
			default:
				t.Errorf("unexpected link rel=%q href=%q", rel, href)
			}
		}
		wantStyles := []string{"/shared/tokens.css", "/shared/base.css", "/shared/components.css", "./style.css"}
		if !slices.Equal(styles, wantStyles) {
			t.Errorf("redesign stylesheets = %v, want %v", styles, wantStyles)
		}
		if iconHref != "/favicon.ico" {
			t.Errorf("redesign favicon href = %q, want /favicon.ico", iconHref)
		}
		for _, ref := range append([]string{iconHref}, styles...) {
			resolved, ok := redesignResolveReference(ref)
			if !ok {
				t.Errorf("redesign resource reference %q is not a local path", ref)
				continue
			}
			info, err := fs.Stat(WebFS(), resolved)
			if err != nil || info.IsDir() || info.Size() == 0 {
				t.Errorf("redesign resource reference %q resolves to %q, stat err=%v", ref, resolved, err)
			}
		}

		scripts := root.findTag("script")
		if len(scripts) != 1 {
			t.Fatalf("found %d script elements, want 1 external boot script", len(scripts))
		}
		boot := scripts[0]
		requireAttr(t, "script", boot, "src", "./boot.js")
		if scriptType, ok := boot.attr("type"); ok && scriptType != "text/javascript" && scriptType != "application/javascript" {
			t.Errorf("boot script type = %q, want a classic script", scriptType)
		}
		requireText(t, "boot script body", boot, "")
		for _, violation := range redesignInlineViolations(index) {
			t.Error(violation)
		}

		status := requireElementByID(t, root, "status")
		requireAttr(t, "#status", status, "role", "status")
		requireAttr(t, "#status", status, "aria-live", "polite")
		requireAttr(t, "#status", status, "aria-atomic", "true")
		requireAttr(t, "#status", status, "data-state", "loading")
		requireText(t, "#status", status, "Loading...")
		statusTime := requireElementByID(t, root, "status-time")
		requireAttr(t, "#status-time", statusTime, "aria-live", "off")
		if redesignContains(status, statusTime) {
			t.Error("#status-time must be outside the #status live region")
		}
		roleStatus := root.findAll(func(node *htmlNode) bool {
			role, ok := node.attr("role")
			return ok && role == "status"
		})
		if len(roleStatus) != 1 || roleStatus[0] != status {
			t.Errorf("role=status elements = %d, want only #status", len(roleStatus))
		}
		for _, node := range root.findAll(func(node *htmlNode) bool {
			_, ok := node.attr("aria-live")
			return ok
		}) {
			if node != status && node != statusTime {
				name, _ := node.attr("id")
				t.Errorf("unexpected aria-live region on <%s id=%q>", node.tag, name)
			}
		}

		headers := root.findTag("header")
		if len(headers) != 1 {
			t.Fatalf("found %d header elements, want 1", len(headers))
		}
		header := headers[0]
		if !header.hasClass("topbar") {
			class, _ := header.attr("class")
			t.Errorf("header class = %q, want topbar", class)
		}
		for _, id := range []string{"projects", "views", "status", "refresh-toggle", "refresh-now", "language"} {
			node := requireElementByID(t, root, id)
			if !redesignContains(header, node) {
				t.Errorf("#%s is outside the header", id)
			}
		}

		projects := requireElementByID(t, root, "projects")
		if projects.tag != "nav" || !projects.hasClass("projects") {
			class, _ := projects.attr("class")
			t.Errorf("#projects tag/class = %q %q, want nav.projects", projects.tag, class)
		}
		projectLinks := projects.findTag("a")
		if len(projectLinks) != 1 {
			t.Fatalf("#projects has %d anchors, want All projects", len(projectLinks))
		}
		requireAttr(t, "#projects a", projectLinks[0], "href", "./")
		requireAttr(t, "#projects a", projectLinks[0], "data-focus-key", "project:all")
		requireText(t, "#projects a", projectLinks[0], "All projects")

		views := requireElementByID(t, root, "views")
		if views.tag != "nav" || !views.hasClass("views") {
			class, _ := views.attr("class")
			t.Errorf("#views tag/class = %q %q, want nav.views", views.tag, class)
		}
		var tabs []*htmlNode
		for _, child := range views.children {
			if child.tag == "a" {
				tabs = append(tabs, child)
			}
		}
		wantTabs := []struct {
			text   string
			href   string
			key    string
			active bool
		}{
			{"Now", "./", "nav:now", true},
			{"Work", "./?view=work", "nav:work", false},
			{"Audit", "./?view=audit", "nav:audit", false},
			{"Stats", "./?view=stats", "nav:stats", false},
			{"Replay", "/replay/", "nav:replay", false},
		}
		if len(tabs) != len(wantTabs) {
			t.Fatalf("#views has %d tab links, want %d", len(tabs), len(wantTabs))
		}
		for i, want := range wantTabs {
			tab := tabs[i]
			requireText(t, fmt.Sprintf("#views tab %d", i), tab, want.text)
			requireAttr(t, fmt.Sprintf("#views tab %d", i), tab, "href", want.href)
			requireAttr(t, fmt.Sprintf("#views tab %d", i), tab, "data-focus-key", want.key)
			current, _ := tab.attr("aria-current")
			if want.active {
				if current != "page" {
					t.Errorf("#views tab %q aria-current = %q, want page", want.text, current)
				}
			} else if current != "" {
				t.Errorf("#views tab %q aria-current = %q, want none", want.text, current)
			}
		}
		if got := len(root.findAll(func(node *htmlNode) bool {
			id, ok := node.attr("id")
			return ok && id == "replay-link"
		})); got != 0 {
			t.Errorf("found %d legacy #replay-link elements, want none", got)
		}

		tools := root.findAll(func(node *htmlNode) bool { return node.hasClass("topbar-tools") })
		if len(tools) != 1 {
			t.Fatalf("found %d .topbar-tools containers, want 1", len(tools))
		}
		language := requireElementByID(t, root, "language")
		if len(tools[0].children) == 0 || tools[0].children[len(tools[0].children)-1] != language {
			t.Error("#language should be the rightmost .topbar-tools group")
		}
		if language.tag != "div" || !language.hasClass("segmented") || !language.hasClass("language") {
			class, _ := language.attr("class")
			t.Errorf("#language tag/class = %q %q, want div.segmented.language", language.tag, class)
		}
		requireAttr(t, "#language", language, "role", "group")
		requireAttr(t, "#language", language, "aria-label", "Language")
		langButtons := language.findTag("button")
		if len(langButtons) != 2 {
			t.Fatalf("#language has %d buttons, want EN and 中文", len(langButtons))
		}
		for i, tc := range []struct {
			text    string
			lang    string
			key     string
			pressed string
		}{
			{"EN", "en", "language:en", "true"},
			{"中文", "zh-CN", "language:zh", "false"},
		} {
			button := langButtons[i]
			requireText(t, "#language button "+tc.text, button, tc.text)
			requireAttr(t, "#language button "+tc.text, button, "type", "button")
			requireAttr(t, "#language button "+tc.text, button, "lang", tc.lang)
			requireAttr(t, "#language button "+tc.text, button, "aria-pressed", tc.pressed)
			requireAttr(t, "#language button "+tc.text, button, "data-focus-key", tc.key)
		}

		refreshGroups := root.findAll(func(node *htmlNode) bool { return node.hasClass("refresh-controls") })
		if len(refreshGroups) != 1 {
			t.Fatalf("found %d .refresh-controls groups, want 1", len(refreshGroups))
		}
		refreshGroup := refreshGroups[0]
		if refreshGroup.tag != "div" {
			t.Errorf(".refresh-controls tag = %q, want div", refreshGroup.tag)
		}
		requireAttr(t, ".refresh-controls", refreshGroup, "role", "group")
		requireAttr(t, ".refresh-controls", refreshGroup, "aria-label", "Refresh controls")
		refreshToggle := requireElementByID(t, root, "refresh-toggle")
		requireAttr(t, "#refresh-toggle", refreshToggle, "type", "button")
		requireAttr(t, "#refresh-toggle", refreshToggle, "aria-pressed", "false")
		requireAttr(t, "#refresh-toggle", refreshToggle, "data-focus-key", "refresh-toggle")
		requireText(t, "#refresh-toggle", refreshToggle, "Pause refresh")
		refreshNow := requireElementByID(t, root, "refresh-now")
		requireAttr(t, "#refresh-now", refreshNow, "type", "button")
		requireAttr(t, "#refresh-now", refreshNow, "data-focus-key", "refresh-now")
		requireText(t, "#refresh-now", refreshNow, "Refresh now")

		for _, id := range []string{"proto-bar", "mark-viewed", "changed-marker"} {
			if len(root.findAll(func(node *htmlNode) bool {
				got, ok := node.attr("id")
				return ok && got == id
			})) != 0 {
				t.Errorf("redesign shell contains demo-only #%s", id)
			}
		}
		for _, node := range root.findAll(func(node *htmlNode) bool {
			_, ok := node.attr("data-theme")
			return ok || node.hasClass("proto-bar")
		}) {
			t.Errorf("redesign shell contains demo-only theme/prototype node <%s>", node.tag)
		}
		for _, name := range []string{
			"server.py", "sample.js", "stress.js", "prototype-config.json",
			"redesign/server.py", "redesign/sample.js", "redesign/stress.js",
			"redesign/prototype-config.json", "redesign/components.css", "redesign/charts.js",
			"redesign/views/now.js", "redesign/views/units.js", "redesign/views/work.js",
			"redesign/views/audit.js", "redesign/views/stats.js",
		} {
			if _, err := fs.Stat(WebFS(), name); err == nil {
				t.Errorf("demo-only or later-work-item file %s is present in WebFS", name)
			}
		}
		for _, name := range []string{
			"redesign/model.js", "redesign/patch.js", "redesign/kernel.js", "redesign/views.js",
		} {
			info, err := fs.Stat(WebFS(), name)
			if err != nil || info.IsDir() || info.Size() == 0 {
				t.Errorf("integrated redesign module %s is missing or empty: stat err=%v", name, err)
			}
		}

		checkRedesignCss(t)
		checkRedesignScripts(t)
	})

	t.Run("served shell", func(t *testing.T) {
		t.Parallel()
		base := serveRedesignTestPage(t, nil)
		ctx := browser.New(t, browser.WithManualTimers())
		if err := chromedp.Do(ctx,
			installPersistentConsoleErrorCapture(),
			redesignAddInitScript(redesignCSPCaptureSource),
			redesignAddInitScript(`try { window.localStorage.setItem("devflow.dashboard.locale", "zh"); } catch (_) {}`),
		); err != nil {
			t.Fatalf("failed to install page script: %v", err)
		}
		if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/redesign/")); err != nil {
			t.Fatalf("failed to open redesign shell: %v", err)
		}
		waitAppCondition(t, ctx, `(() => {
			if (document.readyState !== "complete") return false;
			if (document.documentElement.lang !== "zh-CN") return false;
			const status = document.getElementById("status");
			if (!status || status.dataset.state !== "stale") return false;
			if ((status.textContent || "").trim() !== "连不上服务") return false;
			const skip = document.querySelector(".skip-link");
			if (!skip || (skip.textContent || "").trim() !== "跳到主内容") return false;
			const toggle = document.getElementById("refresh-toggle");
			if (!toggle || (toggle.textContent || "").trim() !== "暂停刷新") return false;
			if (document.querySelectorAll("#views > a").length !== 5) return false;
			return performance.getEntriesByType("resource").some((entry) => entry.name.endsWith("/redesign/app.js"));
		})()`)
		settleAppFrames(t, ctx)

		type buttonInfo struct {
			Text    string `json:"text"`
			Lang    string `json:"lang"`
			Pressed string `json:"pressed"`
			Key     string `json:"key"`
		}
		type linkInfo struct {
			Href    string `json:"href"`
			Text    string `json:"text"`
			Current string `json:"current"`
			Key     string `json:"key"`
		}
		type shellInfo struct {
			Lang               string       `json:"lang"`
			FirstTag           string       `json:"firstTag"`
			FirstClass         string       `json:"firstClass"`
			FirstHref          string       `json:"firstHref"`
			FirstKey           string       `json:"firstKey"`
			FirstText          string       `json:"firstText"`
			StatusRole         string       `json:"statusRole"`
			StatusLive         string       `json:"statusLive"`
			StatusAtomic       string       `json:"statusAtomic"`
			StatusState        string       `json:"statusState"`
			StatusText         string       `json:"statusText"`
			StatusTimeLive     string       `json:"statusTimeLive"`
			StatusTimeEmpty    bool         `json:"statusTimeEmpty"`
			StatusContainsTime bool         `json:"statusContainsTime"`
			LiveCount          int          `json:"liveCount"`
			LiveIDs            []string     `json:"liveIds"`
			HeaderPresent      bool         `json:"headerPresent"`
			ProjectsPresent    bool         `json:"projectsPresent"`
			Views              []linkInfo   `json:"views"`
			Language           []buttonInfo `json:"language"`
			LanguageInHeader   bool         `json:"languageInHeader"`
			RefreshToggleText  string       `json:"refreshToggleText"`
			RefreshNowText     string       `json:"refreshNowText"`
			StyleTags          int          `json:"styleTags"`
			Scripts            int          `json:"scripts"`
			InlineScripts      int          `json:"inlineScripts"`
			ProtoBar           bool         `json:"protoBar"`
			ReplayLink         bool         `json:"replayLink"`
			TopbarPosition     string       `json:"topbarPosition"`
			TopbarWrap         string       `json:"topbarWrap"`
			StageQueued        string       `json:"stageQueued"`
		}
		info := evalValue[shellInfo](t, ctx, `(() => {
			const first = document.body ? document.body.firstElementChild : null;
			const status = document.getElementById("status");
			const statusTime = document.getElementById("status-time");
			const live = Array.from(document.querySelectorAll('[role="status"], [aria-live]'))
				.filter((node) => node !== statusTime || node.getAttribute("aria-live") !== "off");
			const views = Array.from(document.querySelectorAll("#views > a")).map((node) => ({
				href: node.getAttribute("href") || "",
				text: (node.textContent || "").trim(),
				current: node.getAttribute("aria-current") || "",
				key: node.getAttribute("data-focus-key") || "",
			}));
			const language = Array.from(document.querySelectorAll("#language > button")).map((node) => ({
				text: (node.textContent || "").trim(),
				lang: node.getAttribute("lang") || "",
				pressed: node.getAttribute("aria-pressed") || "",
				key: node.getAttribute("data-focus-key") || "",
			}));
			const topbar = document.querySelector("header.topbar");
			const topbarStyle = topbar ? getComputedStyle(topbar) : null;
			const rootStyle = getComputedStyle(document.documentElement);
			const toggle = document.getElementById("refresh-toggle");
			const now = document.getElementById("refresh-now");
			return {
				lang: document.documentElement.lang,
				firstTag: first ? first.tagName.toLowerCase() : "",
				firstClass: first ? first.className : "",
				firstHref: first ? first.getAttribute("href") || "" : "",
				firstKey: first ? first.getAttribute("data-focus-key") || "" : "",
				firstText: first ? (first.textContent || "").trim() : "",
				statusRole: status ? status.getAttribute("role") || "" : "",
				statusLive: status ? status.getAttribute("aria-live") || "" : "",
				statusAtomic: status ? status.getAttribute("aria-atomic") || "" : "",
				statusState: status ? status.dataset.state || "" : "",
				statusText: status ? (status.textContent || "").trim() : "",
				statusTimeLive: statusTime ? statusTime.getAttribute("aria-live") || "" : "",
				statusTimeEmpty: Boolean(statusTime && (statusTime.textContent || "") === ""),
				statusContainsTime: Boolean(status && statusTime && status.contains(statusTime)),
				liveCount: live.length,
				liveIds: live.map((node) => node.id || ""),
				headerPresent: Boolean(topbar),
				projectsPresent: Boolean(topbar && topbar.querySelector("nav#projects")),
				views,
				language,
				languageInHeader: Boolean(topbar && topbar.querySelector("#language")),
				refreshToggleText: toggle ? (toggle.textContent || "").trim() : "",
				refreshNowText: now ? (now.textContent || "").trim() : "",
				styleTags: document.querySelectorAll("style").length,
				scripts: document.querySelectorAll("script").length,
				inlineScripts: Array.from(document.querySelectorAll("script"))
					.filter((node) => !node.getAttribute("src") || (node.textContent || "").trim() !== "").length,
				protoBar: Boolean(document.getElementById("proto-bar")),
				replayLink: Boolean(document.getElementById("replay-link")),
				topbarPosition: topbarStyle ? topbarStyle.position : "",
				topbarWrap: topbarStyle ? topbarStyle.flexWrap : "",
				stageQueued: rootStyle.getPropertyValue("--stage-queued").trim(),
			};
		})()`)
		if info.Lang != "zh-CN" {
			t.Errorf("html lang after boot = %q, want zh-CN from stored locale", info.Lang)
		}
		if info.FirstTag != "a" || info.FirstClass != "skip-link" || info.FirstHref != "#content" ||
			info.FirstKey != "skip-link" || info.FirstText != "跳到主内容" {
			t.Errorf("first body element = %+v, want translated skip link", info)
		}
		if info.StatusRole != "status" || info.StatusLive != "polite" || info.StatusAtomic != "true" ||
			info.StatusState != "stale" || info.StatusText != "连不上服务" {
			t.Errorf("status attributes = role %q live %q atomic %q state %q text %q, want stale Chinese status",
				info.StatusRole, info.StatusLive, info.StatusAtomic, info.StatusState, info.StatusText)
		}
		if info.StatusTimeLive != "off" || !info.StatusTimeEmpty || info.StatusContainsTime {
			t.Errorf("status time = live %q empty %t contained %t, want outside #status with aria-live off",
				info.StatusTimeLive, info.StatusTimeEmpty, info.StatusContainsTime)
		}
		if info.LiveCount != 1 || !slices.Equal(info.LiveIDs, []string{"status"}) {
			t.Errorf("live regions = %d ids %v, want only #status", info.LiveCount, info.LiveIDs)
		}
		if !info.HeaderPresent || !info.ProjectsPresent || !info.LanguageInHeader {
			t.Errorf("header structure missing: header=%t projects=%t language=%t",
				info.HeaderPresent, info.ProjectsPresent, info.LanguageInHeader)
		}
		wantViews := []linkInfo{
			{"./", "当前", "page", "nav:now"},
			{"./?view=work", "工作", "", "nav:work"},
			{"./?view=audit", "审计", "", "nav:audit"},
			{"./?view=stats", "统计", "", "nav:stats"},
			{"/replay/", "回放", "", "nav:replay"},
		}
		if len(info.Views) != len(wantViews) {
			t.Errorf("header tabs = %d, want %d", len(info.Views), len(wantViews))
		} else {
			for i, want := range wantViews {
				if info.Views[i] != want {
					t.Errorf("header tab %d = %+v, want %+v", i, info.Views[i], want)
				}
			}
		}
		wantLanguage := []buttonInfo{
			{"EN", "en", "false", "language:en"},
			{"中文", "zh-CN", "true", "language:zh"},
		}
		if !slices.Equal(info.Language, wantLanguage) {
			t.Errorf("language buttons = %+v, want %+v", info.Language, wantLanguage)
		}
		if info.RefreshToggleText != "暂停刷新" || info.RefreshNowText != "立即刷新" {
			t.Errorf("refresh controls = %q / %q, want translated Chinese labels",
				info.RefreshToggleText, info.RefreshNowText)
		}
		if info.StyleTags != 0 || info.Scripts != 1 || info.InlineScripts != 0 {
			t.Errorf("inline resources = style %d scripts %d inline %d, want 0/1/0",
				info.StyleTags, info.Scripts, info.InlineScripts)
		}
		if info.ProtoBar || info.ReplayLink {
			t.Errorf("demo elements present: proto-bar=%t replay-link=%t", info.ProtoBar, info.ReplayLink)
		}
		if info.TopbarPosition != "sticky" || info.TopbarWrap != "nowrap" {
			t.Errorf("topbar style = position %q wrap %q, want sticky/nowrap", info.TopbarPosition, info.TopbarWrap)
		}
		if info.StageQueued != "#a3adba" {
			t.Errorf("shared token --stage-queued = %q, want #a3adba", info.StageQueued)
		}
		assertRedesignClean(t, ctx)
		assertRedesignShellHeaderWidths(t, ctx)
	})

	t.Run("startup failure reload throttle", func(t *testing.T) {
		t.Parallel()
		initial := time.UnixMilli(1_765_000_000_000)
		loads := newRedesignShellLoads()
		base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
			if r.URL.Path == "/redesign/" {
				loads.Inc()
			}
			if r.URL.Path == "/redesign/app.js" {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return true
			}
			return false
		})
		ctx := openRedesignTestPage(t, base, "/redesign/", installAppClock(initial))
		loads.Wait(t, 2)
		assertRedesignIncomplete(t, ctx)
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(initial.UnixMilli(), 10) {
			t.Errorf("stored reload time = %q, want %d", stored, initial.UnixMilli())
		}
		if got := loads.Load(); got != 2 {
			t.Fatalf("page loads after first automatic reload = %d, want 2", got)
		}
		at := initial
		advanceRedesignClock(t, ctx, &at, 59*time.Second)
		if got := loads.Load(); got != 2 {
			t.Fatalf("page reloaded before the 60 second interval: loads = %d, want 2", got)
		}
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(initial.UnixMilli(), 10) {
			t.Errorf("stored reload time inside interval = %q, want %d", stored, initial.UnixMilli())
		}
		advanceRedesignClock(t, ctx, &at, 1*time.Second)
		loads.Wait(t, 3)
		assertRedesignIncomplete(t, ctx)
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(at.UnixMilli(), 10) {
			t.Errorf("stored reload time after scheduled reload = %q, want current clock %d", stored, at.UnixMilli())
		}
	})

	t.Run("startup failure waits for the stored interval", func(t *testing.T) {
		t.Parallel()
		initial := time.UnixMilli(1_765_000_000_000)
		recent := initial.Add(-10 * time.Second)
		loads := newRedesignShellLoads()
		base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
			if r.URL.Path == "/redesign/" {
				loads.Inc()
			}
			if r.URL.Path == "/redesign/app.js" {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return true
			}
			return false
		})
		ctx := openRedesignTestPage(t, base, "/redesign/",
			installAppClock(initial),
			redesignSeedReloadOnce(t, recent),
		)
		waitAppState(t, ctx, "incomplete")
		assertRedesignIncomplete(t, ctx)
		if got := loads.Load(); got != 1 {
			t.Fatalf("page reloaded inside the stored 60 second interval: loads = %d, want 1", got)
		}
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(recent.UnixMilli(), 10) {
			t.Errorf("stored reload time = %q, want %d", stored, recent.UnixMilli())
		}
		at := initial
		advanceRedesignClock(t, ctx, &at, 49*time.Second)
		if got := loads.Load(); got != 1 {
			t.Fatalf("page reloaded before the remaining interval elapsed: loads = %d, want 1", got)
		}
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(recent.UnixMilli(), 10) {
			t.Errorf("stored reload time before remaining interval = %q, want %d", stored, recent.UnixMilli())
		}
		advanceRedesignClock(t, ctx, &at, 1*time.Second)
		loads.Wait(t, 2)
		assertRedesignIncomplete(t, ctx)
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(at.UnixMilli(), 10) {
			t.Errorf("stored reload time after scheduled reload = %q, want current clock %d", stored, at.UnixMilli())
		}
	})

	t.Run("startup failure ignores a stale future reload timestamp", func(t *testing.T) {
		t.Parallel()
		initial := time.UnixMilli(1_765_000_000_000)
		future := initial.Add(10 * time.Minute)
		loads := newRedesignShellLoads()
		base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
			if r.URL.Path == "/redesign/" {
				loads.Inc()
			}
			if r.URL.Path == "/redesign/app.js" {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return true
			}
			return false
		})
		ctx := openRedesignTestPage(t, base, "/redesign/",
			installAppClock(initial),
			redesignSeedReloadOnce(t, future),
		)
		loads.Wait(t, 2)
		assertRedesignIncomplete(t, ctx)
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(initial.UnixMilli(), 10) {
			t.Errorf("stored reload time after ignoring future timestamp = %q, want %d", stored, initial.UnixMilli())
		}
		at := initial
		advanceRedesignClock(t, ctx, &at, 60*time.Second)
		loads.Wait(t, 3)
		assertRedesignIncomplete(t, ctx)
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(at.UnixMilli(), 10) {
			t.Errorf("stored reload time after second reload = %q, want current clock %d", stored, at.UnixMilli())
		}
	})

	t.Run("startup failure without session storage", func(t *testing.T) {
		t.Parallel()
		loads := newRedesignShellLoads()
		base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
			if r.URL.Path == "/redesign/" {
				loads.Inc()
			}
			if r.URL.Path == "/redesign/app.js" {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return true
			}
			return false
		})
		ctx := openRedesignTestPage(t, base, "/redesign/",
			installAppClock(time.UnixMilli(1_765_000_000_000)),
			disableAppSessionStorage(),
		)
		waitAppState(t, ctx, "incomplete")
		assertRedesignIncomplete(t, ctx)
		advanceApp(t, ctx, 120*time.Second)
		if got := loads.Load(); got != 1 {
			t.Errorf("page loads without sessionStorage = %d, want 1 (no automatic reload)", got)
		}
	})
}

func serveRedesignTestPage(t *testing.T, override func(*http.Request, http.ResponseWriter) bool) string {
	t.Helper()
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.HandleMethodNotAllowed = true
	engine.GET("/*path", func(c *gin.Context) {
		if override != nil && override(c.Request, c.Writer) {
			return
		}
		if serveRedesignPage(c.Writer, c.Request) {
			return
		}
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	return server.URL
}

func redesignAddInitScript(source string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func redesignSeedReloadOnce(t *testing.T, at time.Time) chromedp.Action[chromedp.Void] {
	t.Helper()
	value := strconv.FormatInt(at.UnixMilli(), 10)
	source := fmt.Sprintf(`(() => {
  const marker = "devflow.testkit.redesign-reload-seeded";
  try {
    if (window.sessionStorage.getItem(marker) !== null) {
      return;
    }
    window.sessionStorage.setItem(marker, "1");
    window.sessionStorage.setItem(%s, %s);
  } catch (_) {}
})();`, jsLiteral(redesignReloadStorageKey), value)
	return redesignAddInitScript(source)
}

func openRedesignTestPage(t *testing.T, base, location string, actions ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	ctx := browser.New(t, browser.WithManualTimers())
	if len(actions) > 0 {
		if err := chromedp.Do(ctx, actions...); err != nil {
			t.Fatalf("failed to install redesign page script: %v", err)
		}
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+location)); err != nil {
		t.Fatalf("failed to open redesign page: %v", err)
	}
	return ctx
}

type redesignShellLoads struct {
	mu      sync.Mutex
	count   int32
	changed chan struct{}
}

func newRedesignShellLoads() *redesignShellLoads {
	return &redesignShellLoads{changed: make(chan struct{})}
}

func (l *redesignShellLoads) Inc() {
	l.mu.Lock()
	l.count++
	close(l.changed)
	l.changed = make(chan struct{})
	l.mu.Unlock()
}

func (l *redesignShellLoads) Load() int32 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.count
}

func (l *redesignShellLoads) Wait(t *testing.T, want int32) {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		l.mu.Lock()
		got := l.count
		changed := l.changed
		l.mu.Unlock()
		if got >= want {
			return
		}
		select {
		case <-changed:
		case <-deadline.C:
			t.Fatalf("page load count = %d, want at least %d", got, want)
		}
	}
}

func advanceRedesignClock(t *testing.T, ctx context.Context, at *time.Time, d time.Duration) {
	t.Helper()
	*at = at.Add(d)
	value := strconv.FormatInt(at.UnixMilli(), 10)
	if !evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		try {
			window.sessionStorage.setItem(%s, %s);
			return true;
		} catch (_) {
			return false;
		}
	})()`, jsLiteral(appClockStorageKey), value)) {
		t.Fatalf("failed to advance page clock to %d", at.UnixMilli())
	}
	advanceApp(t, ctx, d)
}

type redesignShellHeaderWidthResult struct {
	DocumentOverflow        bool     `json:"documentOverflow"`
	HeaderOverflow          bool     `json:"headerOverflow"`
	UnknownDocumentOverflow bool     `json:"unknownDocumentOverflow"`
	UnknownHeaderOverflow   bool     `json:"unknownHeaderOverflow"`
	TopbarWrap              string   `json:"topbarWrap"`
	HeaderHeight            float64  `json:"headerHeight"`
	CenterSpread            float64  `json:"centerSpread"`
	ProjectIssues           []string `json:"projectIssues"`
	TruncatedLinks          []string `json:"truncatedLinks"`
	SelectPresent           bool     `json:"selectPresent"`
	SelectIssue             string   `json:"selectIssue"`
	StatusTimeDisplay       string   `json:"statusTimeDisplay"`
	StatusTimeWidth         float64  `json:"statusTimeWidth"`
}

func assertRedesignShellHeaderWidths(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, width := range []int{360, 400, 820, 1100, 1440} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		got := evalValue[redesignShellHeaderWidthResult](t, ctx, `(() => {
			const header = document.querySelector("header.topbar");
			const projects = document.getElementById("projects");
			const originalNodes = Array.from(projects.childNodes);
			const status = document.getElementById("status");
			const statusTime = document.getElementById("status-time");
			const originalStatusText = status.textContent;
			const originalStatusState = status.getAttribute("data-state") || "";
			const originalTimeText = statusTime.textContent;
			const originalTimeTitle = statusTime.getAttribute("title");
			const headerClipped = (element) => {
				let ancestor = element.parentElement;
				while (ancestor && ancestor !== header) {
					const style = getComputedStyle(ancestor);
					const clipping = ["hidden", "auto", "scroll", "clip"];
					if (clipping.includes(style.overflowX) || clipping.includes(style.overflowY)) {
						return true;
					}
					ancestor = ancestor.parentElement;
				}
				return false;
			};
			const rectIssue = (element, label) => {
				const rect = element.getBoundingClientRect();
				if (rect.width <= 0 || rect.height <= 0 ||
					rect.left < 4 || rect.right > window.innerWidth - 4 ||
					rect.top < 4 || rect.bottom > window.innerHeight - 4) {
					return label + ":rect:" + JSON.stringify([rect.left, rect.top, rect.right, rect.bottom]);
				}
				if (headerClipped(element)) {
					return label + ":clip";
				}
				return "";
			};
			const truncatedLinks = [];
			const collectTruncated = () => {
				for (const link of Array.from(projects.querySelectorAll("a"))) {
					const label = (link.textContent || "").trim();
					if (label.length > 0 && label.length < 22 && link.scrollWidth > link.clientWidth + 1) {
						truncatedLinks.push(label + ":" + link.scrollWidth + ">" + link.clientWidth);
					}
				}
			};
			let selectNode = null;
			if (window.innerWidth <= 760) {
				collectTruncated();
				selectNode = document.createElement("select");
				selectNode.className = "project-select";
				selectNode.setAttribute("aria-label", "Project");
				selectNode.setAttribute("data-focus-key", "project-select");
				for (const label of ["All projects (5)", "example/alpha-service", "example/beta-service", "example/gamma-service", "example/delta-service", "example/epsilon-service"]) {
					const option = document.createElement("option");
					option.textContent = label;
					option.value = label === "All projects (5)" ? "" : label;
					selectNode.appendChild(option);
				}
				projects.replaceChildren(selectNode);
			} else {
				const names = window.innerWidth === 820
					? ["example/alpha-service", "example/beta-service"]
					: ["example/alpha-service", "example/beta-service", "example/gamma-service"];
				for (const name of names) {
					const link = document.createElement("a");
					link.className = "nav-link";
					link.textContent = name;
					link.setAttribute("href", "./");
					link.setAttribute("data-focus-key", "project:" + name);
					projects.appendChild(link);
				}
			}
			statusTime.textContent = "updated 30s ago";
			const statusTimeStyle = getComputedStyle(statusTime);
			const statusTimeWidth = statusTime.getBoundingClientRect().width;
			const projectIssues = [];
			for (const element of Array.from(projects.querySelectorAll("a, select"))) {
				const issue = rectIssue(element, element.getAttribute("data-focus-key") || "project");
				if (issue !== "") projectIssues.push(issue);
			}
			if (window.innerWidth > 760) {
				collectTruncated();
			}
			let selectIssue = "";
			if (selectNode) {
				const rect = selectNode.getBoundingClientRect();
				if (rect.width < 48 || rect.right > window.innerWidth - 4 || selectNode.options.length !== 6) {
					selectIssue = "rect:" + JSON.stringify([rect.left, rect.right]) + ":options:" + selectNode.options.length;
				}
			}
			const style = getComputedStyle(header);
			const visibleChildren = Array.from(header.children).filter((child) => child.offsetParent !== null);
			const centers = visibleChildren.map((child) => {
				const rect = child.getBoundingClientRect();
				return rect.top + rect.height / 2;
			});
			const spread = centers.length > 0 ? Math.max(0, Math.max(...centers) - Math.min(...centers)) : 0;
			const documentOverflow = document.documentElement.scrollWidth > window.innerWidth + 1;
			const headerOverflow = header.scrollWidth > header.clientWidth + 1;
			status.setAttribute("data-state", "unknown-project");
			status.textContent = "Project example/" + "very-long-unknown-project-name-".repeat(10) + " is not registered.";
			const unknownDocumentOverflow = document.documentElement.scrollWidth > window.innerWidth + 1;
			const unknownHeaderOverflow = header.scrollWidth > header.clientWidth + 1;
			status.textContent = originalStatusText;
			if (originalStatusState) {
				status.setAttribute("data-state", originalStatusState);
			} else {
				status.removeAttribute("data-state");
			}
			statusTime.textContent = originalTimeText;
			if (originalTimeTitle === null) {
				statusTime.removeAttribute("title");
			} else {
				statusTime.setAttribute("title", originalTimeTitle);
			}
			projects.replaceChildren(...originalNodes);
			return {
				documentOverflow,
				headerOverflow,
				unknownDocumentOverflow,
				unknownHeaderOverflow,
				topbarWrap: style.flexWrap,
				headerHeight: header.getBoundingClientRect().height,
				centerSpread: spread,
				projectIssues,
				truncatedLinks,
				selectPresent: Boolean(selectNode),
				selectIssue,
				statusTimeDisplay: statusTimeStyle.display,
				statusTimeWidth,
			};
		})()`)
		if got.DocumentOverflow || got.HeaderOverflow {
			t.Errorf("width %d shell header overflow: document %t header %t", width, got.DocumentOverflow, got.HeaderOverflow)
		}
		if got.UnknownDocumentOverflow || got.UnknownHeaderOverflow {
			t.Errorf("width %d long unknown project overflow: document %t header %t",
				width, got.UnknownDocumentOverflow, got.UnknownHeaderOverflow)
		}
		if len(got.ProjectIssues) != 0 {
			t.Errorf("width %d project control clipping/focus issues: %v", width, got.ProjectIssues)
		}
		if len(got.TruncatedLinks) != 0 {
			t.Errorf("width %d truncated project links: %v", width, got.TruncatedLinks)
		}
		if width <= 760 {
			if !got.SelectPresent || got.SelectIssue != "" {
				t.Errorf("width %d narrow project layout = select %t issue %q, want readable select",
					width, got.SelectPresent, got.SelectIssue)
			}
		} else if got.SelectPresent {
			t.Errorf("width %d unexpectedly switched project links to select", width)
		}
		if got.StatusTimeDisplay == "none" || got.StatusTimeWidth <= 0 {
			t.Errorf("width %d status time display %q width %.1f, want visible",
				width, got.StatusTimeDisplay, got.StatusTimeWidth)
		}
		if got.TopbarWrap != "nowrap" || got.CenterSpread > 8 || got.HeaderHeight > 64 {
			t.Errorf("width %d topbar = wrap %q spread %.1f height %.1f, want single line",
				width, got.TopbarWrap, got.CenterSpread, got.HeaderHeight)
		}
	}
}

func redesignStoredReloadAt(t *testing.T, ctx context.Context) string {
	t.Helper()
	return evalValue[string](t, ctx, fmt.Sprintf(`(() => {
		const value = window.sessionStorage.getItem(%s);
		return value === null ? "" : value;
	})()`, jsLiteral(redesignReloadStorageKey)))
}

func assertRedesignIncomplete(t *testing.T, ctx context.Context) {
	t.Helper()
	waitAppState(t, ctx, "incomplete")
	result := evalValue[struct {
		Text      string `json:"text"`
		Live      string `json:"live"`
		TimeEmpty bool   `json:"timeEmpty"`
		TimeLive  string `json:"timeLive"`
		Contains  bool   `json:"contains"`
		State     string `json:"state"`
	}](t, ctx, `(() => {
		const status = document.getElementById("status");
		const time = document.getElementById("status-time");
		const live = document.querySelector('[role="status"], [aria-live]');
		return {
			text: status ? status.textContent || "" : "",
			live: live ? live.textContent || "" : "",
			timeEmpty: Boolean(time && (time.textContent || "") === ""),
			timeLive: time ? time.getAttribute("aria-live") || "" : "",
			contains: Boolean(status && time && status.contains(time)),
			state: status ? status.dataset.state || "" : "",
		};
	})()`)
	if result.State != "incomplete" {
		t.Errorf("status data-state = %q, want incomplete", result.State)
	}
	if result.Text != redesignIncompleteText || result.Live != redesignIncompleteText {
		t.Errorf("incomplete status text = %q / live %q, want %q", result.Text, result.Live, redesignIncompleteText)
	}
	if !result.TimeEmpty || result.TimeLive != "off" || result.Contains {
		t.Errorf("status time in incomplete state = empty %t live %q contains %t",
			result.TimeEmpty, result.TimeLive, result.Contains)
	}
}
