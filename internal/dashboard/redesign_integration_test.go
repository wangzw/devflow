package dashboard_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/dashboard"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

const (
	redesignIntegrationCSP        = "default-src 'self'; frame-ancestors 'none'"
	redesignIntegrationProject    = "example/app"
	redesignIntegrationReloadKey  = "devflow.dashboard.redesign.last-reload-at"
	redesignIntegrationIncomplete = "The page did not load completely; it will reload automatically"
)

var redesignIntegrationProjects = []string{
	"example/api", "example/app", "example/cli", "example/docs", "example/web",
}

const redesignIntegrationInitSource = `(() => {
  window.__redesignConsoleErrors = [];
  window.__redesignCSPViolations = [];
  const original = console.error.bind(console);
  console.error = (...args) => {
    window.__redesignConsoleErrors.push(args.map((arg) => {
      if (arg instanceof Error) return arg.name + ": " + arg.message;
      return String(arg);
    }).join(" "));
    original(...args);
  };
  document.addEventListener("securitypolicyviolation", (event) => {
    window.__redesignCSPViolations.push({
      violatedDirective: String(event.violatedDirective || ""),
      blockedURI: String(event.blockedURI || ""),
      sourceFile: String(event.sourceFile || ""),
      lineNumber: Number(event.lineNumber || 0),
    });
  });
})();`

type redesignNetRequest struct {
	ID     network.RequestID
	Method string
	URL    string
	Status int
}

type redesignNetLog struct {
	mu    sync.Mutex
	order []*redesignNetRequest
	byID  map[network.RequestID]*redesignNetRequest
}

func (l *redesignNetLog) handle(ev any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch event := ev.(type) {
	case *network.EventRequestWillBeSent:
		request := &redesignNetRequest{
			ID:     event.RequestID,
			Method: event.Request.Method,
			URL:    event.Request.URL,
		}
		l.byID[event.RequestID] = request
		l.order = append(l.order, request)
	case *network.EventResponseReceived:
		if request, ok := l.byID[event.RequestID]; ok {
			request.Status = int(event.Response.Status)
			if request.URL == "" {
				request.URL = event.Response.URL
			}
		}
	}
}

func (l *redesignNetLog) snapshot() []redesignNetRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]redesignNetRequest, 0, len(l.order))
	for _, request := range l.order {
		out = append(out, *request)
	}
	return out
}

func redesignListenNetwork(t *testing.T, ctx context.Context) *redesignNetLog {
	t.Helper()
	log := &redesignNetLog{byID: make(map[network.RequestID]*redesignNetRequest)}
	if err := chromedp.Listen(ctx, log.handle); err != nil {
		t.Fatalf("listening for redesign network requests: %v", err)
	}
	return log
}

func redesignAddInitScript(t *testing.T, ctx context.Context, source string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("installing redesign page script: %v", err)
	}
}

func redesignEval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	value, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
	if err != nil {
		t.Fatalf("evaluating redesign page expression: %v", err)
	}
	return value
}

func redesignWait(t *testing.T, ctx context.Context, timeout time.Duration, what, expr string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		matched, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expr, chromedp.EvalAwaitPromise))
		if err == nil && matched {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: err=%v", what, err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func redesignWaitStatus(t *testing.T, ctx context.Context, timeout time.Duration, state string) {
	t.Helper()
	redesignWait(t, ctx, timeout, "redesign status "+state, fmt.Sprintf(
		`(() => { const node = document.getElementById("status"); return Boolean(node && node.dataset.state === %s); })()`,
		jsString(state),
	))
}

func redesignSettleFrames(t *testing.T, ctx context.Context) {
	t.Helper()
	redesignEval[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)
}

func jsString(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func redesignEmbedded(t *testing.T, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(dashboard.WebFS(), name)
	if err != nil {
		t.Fatalf("reading embedded %s: %v", name, err)
	}
	return data
}

func redesignHTTPGet(t *testing.T, client *http.Client, url string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", url, err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("reading GET %s: %v", url, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing GET %s: %v", url, closeErr)
	}
	return response.StatusCode, response.Header.Clone(), body
}

func redesignHarness(t *testing.T, observe bool, projects ...string) *testkit.Harness {
	t.Helper()
	opts := []testkit.Option{}
	if observe {
		opts = append(opts,
			testkit.WithTrain(),
			testkit.WithConfig(func(c *host.Config) {
				c.Observe.Enabled = true
				c.Observe.Metrics = false
			}),
		)
	}
	h := testkit.NewHarness(t, opts...)
	h.Start()
	for _, project := range projects {
		h.Register(project)
	}
	h.Settle()
	return h
}

func redesignCallOK(t *testing.T, s *testkit.FakeSession, tool string, args map[string]any, out any) {
	t.Helper()
	result := s.Call(tool, args)
	if result.Err != nil {
		t.Fatalf("redesign test tool %s: %v", tool, result.Err)
	}
	if result.Status != http.StatusOK {
		t.Fatalf("redesign test tool %s answered %d code %q: %s", tool, result.Status, result.Code, result.Body)
	}
	if out != nil {
		result.Decode(t, out)
	}
}

func redesignSeedData(t *testing.T, h *testkit.Harness) {
	t.Helper()
	architect := h.Session(redesignIntegrationProject, "architect-redesign")
	engineer := h.Session(redesignIntegrationProject, "engineer-redesign")
	var created struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	redesignCallOK(t, architect, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "unit", "title": "Now"}},
	}, &created)
	if len(created.Items) != 1 || created.Items[0].ID == 0 {
		t.Fatalf("ledger.create returned %+v, want one unit", created)
	}
	unit := created.Items[0].ID
	ref := strconv.FormatInt(unit, 10)
	redesignCallOK(t, architect, "ledger.record", map[string]any{
		"items":    []string{ref},
		"event":    "dispatched",
		"assignee": "engineer-redesign",
	}, nil)
	redesignCallOK(t, engineer, "ledger.record", map[string]any{
		"items": []string{ref},
		"event": "started",
	}, nil)
	redesignCallOK(t, architect, "ledger.raise", map[string]any{
		"item":           ref,
		"kind":           "decision",
		"question":       "Cannot reach the service",
		"context":        "Recorded content must stay verbatim across language switches.",
		"options":        []string{"Yes", "No"},
		"recommendation": "Yes",
	}, nil)
	h.Settle()
}

func redesignOpenPage(t *testing.T, base string, actions ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	ctx, _ := redesignOpenPageWithNetwork(t, base, actions...)
	return ctx
}

func redesignOpenPageWithNetwork(t *testing.T, base string, actions ...chromedp.Action[chromedp.Void]) (context.Context, *redesignNetLog) {
	t.Helper()
	ctx := browser.New(t, browser.WithManualTimers())
	if len(actions) > 0 {
		if err := chromedp.Do(ctx, actions...); err != nil {
			t.Fatalf("installing redesign browser setup: %v", err)
		}
	}
	redesignAddInitScript(t, ctx, redesignIntegrationInitSource)
	log := redesignListenNetwork(t, ctx)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/redesign/")); err != nil {
		t.Fatalf("opening redesign page: %v", err)
	}
	return ctx, log
}

type redesignCSPViolation struct {
	ViolatedDirective string `json:"violatedDirective"`
	BlockedURI        string `json:"blockedURI"`
	SourceFile        string `json:"sourceFile"`
	LineNumber        int    `json:"lineNumber"`
}

func redesignAssertClean(t *testing.T, ctx context.Context) {
	t.Helper()
	violations := redesignEval[[]redesignCSPViolation](t, ctx, `window.__redesignCSPViolations || []`)
	if len(violations) != 0 {
		t.Errorf("redesign CSP violations = %+v, want none", violations)
	}
	errors := redesignEval[[]string](t, ctx, `window.__redesignConsoleErrors || []`)
	if len(errors) != 0 {
		t.Errorf("redesign console errors = %v, want none", errors)
	}
}

func redesignAssertRequests(t *testing.T, base string, requests []redesignNetRequest) {
	t.Helper()
	if len(requests) == 0 {
		t.Fatal("redesign page made no requests")
	}
	for _, request := range requests {
		if request.Method != http.MethodGet {
			t.Errorf("redesign request %s %s used %s, want GET", request.Method, request.URL, request.Method)
		}
		if !strings.HasPrefix(request.URL, base+"/") {
			t.Errorf("redesign request %q is outside the test origin %q", request.URL, base)
		}
	}
}

type redesignShellState struct {
	Lang               string   `json:"lang"`
	StatusState        string   `json:"statusState"`
	StatusText         string   `json:"statusText"`
	StatusRole         string   `json:"statusRole"`
	StatusLive         string   `json:"statusLive"`
	StatusAtomic       string   `json:"statusAtomic"`
	StatusTimeLive     string   `json:"statusTimeLive"`
	StatusContainsTime bool     `json:"statusContainsTime"`
	LiveIDs            []string `json:"liveIds"`
	Views              []struct {
		Href    string `json:"href"`
		Text    string `json:"text"`
		Current string `json:"current"`
		Key     string `json:"key"`
	} `json:"views"`
	Language []struct {
		Text    string `json:"text"`
		Lang    string `json:"lang"`
		Pressed string `json:"pressed"`
		Key     string `json:"key"`
	} `json:"language"`
	ProjectSelect struct {
		Present bool     `json:"present"`
		Key     string   `json:"key"`
		Label   string   `json:"label"`
		Value   string   `json:"value"`
		Options []string `json:"options"`
	} `json:"projectSelect"`
	FocusKeys      []string `json:"focusKeys"`
	UniqueKeys     bool     `json:"uniqueKeys"`
	MissingKey     []string `json:"missingKey"`
	Interactives   []string `json:"interactives"`
	MissingFocus   []string `json:"missingFocus"`
	InlineScripts  int      `json:"inlineScripts"`
	StyleTags      int      `json:"styleTags"`
	StyleAttrs     int      `json:"styleAttrs"`
	DemoControls   []string `json:"demoControls"`
	TopbarWrap     string   `json:"topbarWrap"`
	TopbarHeight   float64  `json:"topbarHeight"`
	CenterSpread   float64  `json:"centerSpread"`
	SkipText       string   `json:"skipText"`
	SkipKey        string   `json:"skipKey"`
	SkipHref       string   `json:"skipHref"`
	Tabs           int      `json:"tabs"`
	ReplayKey      string   `json:"replayKey"`
	ReplayHref     string   `json:"replayHref"`
	OldReplayLink  bool     `json:"oldReplayLink"`
	Title          string   `json:"title"`
	PausedPressed  string   `json:"pausedPressed"`
	PauseText      string   `json:"pauseText"`
	NowText        string   `json:"nowText"`
	ContentText    string   `json:"contentText"`
	HeadingTabs    []string `json:"headingTabs"`
	ProjectOptions []string `json:"projectOptions"`
}

func redesignReadShell(t *testing.T, ctx context.Context) redesignShellState {
	t.Helper()
	return redesignEval[redesignShellState](t, ctx, `(async () => {
		const i18n = await import("/shared/i18n.js");
		const keys = Array.from(document.querySelectorAll("[data-focus-key]"))
			.map((node) => node.getAttribute("data-focus-key") || "");
		const interactives = Array.from(document.querySelectorAll("a[href], button, select, input, textarea"))
			.map((node) => node.tagName.toLowerCase() + ":" + (node.getAttribute("data-focus-key") || ""));
		const missingFocus = Array.from(document.querySelectorAll("a[href], button, select, input, textarea"))
			.filter((node) => !(node.getAttribute("data-focus-key") || ""))
			.map((node) => node.tagName.toLowerCase() + ":" + (node.textContent || "").trim());
		const status = document.getElementById("status");
		const statusTime = document.getElementById("status-time");
		const live = Array.from(document.querySelectorAll('[role="status"], [aria-live]'))
			.filter((node) => node !== statusTime || node.getAttribute("aria-live") !== "off");
		const select = document.querySelector("#projects select.project-select");
		const topbar = document.querySelector("header.topbar");
		const topbarStyle = topbar ? getComputedStyle(topbar) : null;
		const children = topbar ? Array.from(topbar.children) : [];
		const centers = children.map((child) => {
			const rect = child.getBoundingClientRect();
			return rect.top + rect.height / 2;
		});
		const spread = centers.length > 0
			? Math.max(0, Math.max(...centers) - Math.min(...centers))
			: 0;
		const toggle = document.getElementById("refresh-toggle");
		const now = document.getElementById("refresh-now");
		const demo = [];
		for (const [id, label] of [["proto-bar", "proto-bar"], ["mark-viewed", "mark-viewed"], ["changed-marker", "changed-marker"]]) {
			if (document.getElementById(id)) demo.push(label);
		}
		if (document.querySelector("[data-theme]")) demo.push("data-theme");
		if ((document.body.textContent || "").includes("Mark as viewed")) demo.push("Mark as viewed");
		const views = Array.from(document.querySelectorAll("#views > a"));
		return {
			lang: document.documentElement.lang,
			statusState: status ? status.dataset.state || "" : "",
			statusText: status ? (status.textContent || "").trim() : "",
			statusRole: status ? status.getAttribute("role") || "" : "",
			statusLive: status ? status.getAttribute("aria-live") || "" : "",
			statusAtomic: status ? status.getAttribute("aria-atomic") || "" : "",
			statusTimeLive: statusTime ? statusTime.getAttribute("aria-live") || "" : "",
			statusContainsTime: Boolean(status && statusTime && status.contains(statusTime)),
			liveIds: live.map((node) => node.id || ""),
			views: views.map((node) => ({
				href: node.getAttribute("href") || "",
				text: (node.textContent || "").trim(),
				current: node.getAttribute("aria-current") || "",
				key: node.getAttribute("data-focus-key") || "",
			})),
			language: Array.from(document.querySelectorAll("#language > button")).map((node) => ({
				text: (node.textContent || "").trim(),
				lang: node.getAttribute("lang") || "",
				pressed: node.getAttribute("aria-pressed") || "",
				key: node.getAttribute("data-focus-key") || "",
			})),
			projectSelect: {
				present: Boolean(select),
				key: select ? select.getAttribute("data-focus-key") || "" : "",
				label: select ? select.getAttribute("aria-label") || "" : "",
				value: select ? select.value : "",
				options: select ? Array.from(select.options).map((option) => option.textContent || "") : [],
			},
			focusKeys: keys,
			uniqueKeys: keys.length > 0 && new Set(keys).size === keys.length && keys.every((key) => key !== ""),
			missingKey: Array.from(i18n.missingKeys()).sort(),
			interactives,
			missingFocus,
			inlineScripts: Array.from(document.querySelectorAll("script"))
				.filter((node) => !node.getAttribute("src") || (node.textContent || "").trim() !== "").length,
			styleTags: document.querySelectorAll("style").length,
			styleAttrs: document.querySelectorAll("[style]").length,
			demoControls: demo,
			topbarWrap: topbarStyle ? topbarStyle.flexWrap : "",
			topbarHeight: topbar ? topbar.getBoundingClientRect().height : 0,
			centerSpread: spread,
			skipText: (document.querySelector(".skip-link")?.textContent || "").trim(),
			skipKey: document.querySelector(".skip-link")?.getAttribute("data-focus-key") || "",
			skipHref: document.querySelector(".skip-link")?.getAttribute("href") || "",
			tabs: views.length,
			replayKey: views[4] ? views[4].getAttribute("data-focus-key") || "" : "",
			replayHref: views[4] ? views[4].getAttribute("href") || "" : "",
			oldReplayLink: Boolean(document.getElementById("replay-link")),
			title: document.title,
			pausedPressed: toggle ? toggle.getAttribute("aria-pressed") || "" : "",
			pauseText: toggle ? (toggle.textContent || "").trim() : "",
			nowText: now ? (now.textContent || "").trim() : "",
			contentText: (document.getElementById("content")?.textContent || "").trim(),
			headingTabs: views.map((node) => (node.textContent || "").trim()),
			projectOptions: select ? Array.from(select.options).map((option) => option.value || "") : [],
		};
	})()`)
}

func redesignWaitForObserveResponses(t *testing.T, log *redesignNetLog, projects []string, timeout time.Duration) []redesignNetRequest {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		snapshot := log.snapshot()
		trains := map[string]int{}
		reports := map[string]int{}
		for _, request := range snapshot {
			if request.Status != http.StatusOK {
				continue
			}
			trainsEntry := strings.Index(request.URL, "/api/v1/observe/trains?project=")
			if trainsEntry >= 0 {
				project, err := urlQueryProject(request.URL)
				if err == nil {
					trains[project]++
				}
			}
			reportEntry := strings.Index(request.URL, "/api/v1/observe/report?project=")
			if reportEntry >= 0 {
				project, err := urlQueryProject(request.URL)
				if err == nil {
					reports[project]++
				}
			}
		}
		complete := true
		for _, project := range projects {
			if trains[project] == 0 || reports[project] == 0 {
				complete = false
				break
			}
		}
		if complete {
			return snapshot
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for observe fleet/report responses for %v (fleet=%v report=%v, requests=%+v)",
				projects, trains, reports, snapshot)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func redesignWaitForObserveAttempts(t *testing.T, log *redesignNetLog, projects []string, timeout time.Duration) []redesignNetRequest {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		snapshot := log.snapshot()
		trains := map[string]bool{}
		reports := map[string]bool{}
		for _, request := range snapshot {
			if request.Status == 0 {
				continue
			}
			if strings.Contains(request.URL, "/api/v1/observe/trains?project=") {
				if project, err := urlQueryProject(request.URL); err == nil {
					trains[project] = true
				}
			}
			if strings.Contains(request.URL, "/api/v1/observe/report?project=") {
				if project, err := urlQueryProject(request.URL); err == nil {
					reports[project] = true
				}
			}
		}
		complete := true
		for _, project := range projects {
			if !trains[project] || !reports[project] {
				complete = false
				break
			}
		}
		if complete {
			return snapshot
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for observe attempts for %v: %+v", projects, snapshot)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func redesignWaitDashboardQuery(t *testing.T, log *redesignNetLog, base, query string, timeout time.Duration) {
	t.Helper()
	want := base + "/api/v1/dashboard?" + query
	deadline := time.Now().Add(timeout)
	for {
		for _, request := range log.snapshot() {
			if request.URL == want && request.Status == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for GET %s; requests=%+v", want, log.snapshot())
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func redesignObserveCounts(log *redesignNetLog, project string) (int, int) {
	fleet := 0
	report := 0
	for _, request := range log.snapshot() {
		if request.Status == 0 {
			continue
		}
		if strings.Contains(request.URL, "/api/v1/observe/trains?project=") {
			if got, err := urlQueryProject(request.URL); err == nil && got == project {
				fleet++
			}
		}
		if strings.Contains(request.URL, "/api/v1/observe/report?project=") {
			if got, err := urlQueryProject(request.URL); err == nil && got == project {
				report++
			}
		}
	}
	return fleet, report
}

func redesignWaitObserveAtLeast(t *testing.T, log *redesignNetLog, project string, fleetWant, reportWant int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		fleet, report := redesignObserveCounts(log, project)
		if fleet >= fleetWant && report >= reportWant {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for observe %s fleet=%d report=%d, want at least %d/%d",
				project, fleet, report, fleetWant, reportWant)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func redesignWaitNetworkQuiet(t *testing.T, log *redesignNetLog, quiet, timeout time.Duration) []redesignNetRequest {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := len(log.snapshot())
	stableSince := time.Now()
	for {
		current := len(log.snapshot())
		if current != last {
			last = current
			stableSince = time.Now()
		}
		if time.Since(stableSince) >= quiet {
			return log.snapshot()
		}
		if time.Now().After(deadline) {
			return log.snapshot()
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func urlQueryProject(raw string) (string, error) {
	index := strings.Index(raw, "?")
	if index < 0 {
		return "", fmt.Errorf("no query in %q", raw)
	}
	request, err := http.NewRequest(http.MethodGet, "http://local/"+raw[index:], nil)
	if err != nil {
		return "", err
	}
	return request.URL.Query().Get("project"), nil
}

// TestRedesignIntegration verifies the real embedded redesign page, the real
// host entry and the real dashboard and observe services together: resources,
// header, project dropdown, language switching, recorded content boundaries
// and browser default language.
func TestRedesignIntegration(t *testing.T) {
	h := redesignHarness(t, true, redesignIntegrationProjects...)
	redesignSeedData(t, h)
	base := h.URL()
	client := &http.Client{Timeout: 10 * time.Second}

	t.Run("real page boots with real services and resources", func(t *testing.T) {
		ctx, log := redesignOpenPageWithNetwork(t, base, redesignLanguageScript("en-US"))
		redesignWaitStatus(t, ctx, 10*time.Second, "ok")
		redesignWait(t, ctx, 10*time.Second, "project dropdown", `Boolean(document.querySelector("#projects select.project-select"))`)
		requests := redesignWaitForObserveResponses(t, log, redesignIntegrationProjects, 10*time.Second)
		redesignSettleFrames(t, ctx)

		shell := redesignReadShell(t, ctx)
		if shell.Lang != "en" || shell.StatusState != "ok" || shell.StatusText != "Updated" {
			t.Errorf("initial shell = lang %q state %q text %q, want en/ok/Updated",
				shell.Lang, shell.StatusState, shell.StatusText)
		}
		if shell.StatusRole != "status" || shell.StatusLive != "polite" || shell.StatusAtomic != "true" ||
			shell.StatusTimeLive != "off" || shell.StatusContainsTime {
			t.Errorf("live region = role %q live %q atomic %q time-live %q contained %t",
				shell.StatusRole, shell.StatusLive, shell.StatusAtomic, shell.StatusTimeLive, shell.StatusContainsTime)
		}
		if len(shell.LiveIDs) != 1 || shell.LiveIDs[0] != "status" {
			t.Errorf("live regions = %v, want only #status", shell.LiveIDs)
		}
		if shell.Tabs != 5 || shell.ReplayKey != "nav:replay" || shell.ReplayHref != "/replay/" || shell.OldReplayLink {
			t.Errorf("tabs = %d replay key %q href %q old link %t, want five tabs with Replay fifth",
				shell.Tabs, shell.ReplayKey, shell.ReplayHref, shell.OldReplayLink)
		}
		wantTabs := []string{"Now", "Work", "Audit", "Stats", "Replay"}
		if strings.Join(shell.HeadingTabs, "|") != strings.Join(wantTabs, "|") {
			t.Errorf("header tabs = %v, want %v", shell.HeadingTabs, wantTabs)
		}
		if !shell.ProjectSelect.Present || shell.ProjectSelect.Key != "project-select" ||
			len(shell.ProjectSelect.Options) != 6 ||
			shell.ProjectSelect.Options[0] != "All projects (5)" {
			t.Errorf("project dropdown = %+v, want select with All projects and five projects", shell.ProjectSelect)
		}
		if shell.TopbarWrap != "nowrap" || shell.TopbarHeight > 64 || shell.CenterSpread > 8 {
			t.Errorf("topbar single line = wrap %q height %.1f center spread %.1f, want nowrap single line",
				shell.TopbarWrap, shell.TopbarHeight, shell.CenterSpread)
		}
		if !shell.UniqueKeys || len(shell.MissingFocus) != 0 {
			t.Errorf("focus keys unique=%t missing=%v all=%v", shell.UniqueKeys, shell.MissingFocus, shell.FocusKeys)
		}
		if shell.SkipKey != "skip-link" || shell.SkipHref != "#content" || shell.SkipText != "Skip to content" {
			t.Errorf("skip link = key %q href %q text %q", shell.SkipKey, shell.SkipHref, shell.SkipText)
		}
		if shell.InlineScripts != 0 || shell.StyleTags != 0 || shell.StyleAttrs != 0 {
			t.Errorf("inline elements = scripts %d styles %d attrs %d, want none",
				shell.InlineScripts, shell.StyleTags, shell.StyleAttrs)
		}
		if len(shell.DemoControls) != 0 {
			t.Errorf("demo-only controls present: %v", shell.DemoControls)
		}
		if len(shell.MissingKey) != 0 {
			t.Errorf("missing Chinese keys on initial render = %v", shell.MissingKey)
		}
		if shell.ContentText != "" {
			t.Errorf("#content should stay empty before view work items, got %q", shell.ContentText)
		}
		if shell.Title != "(1) devflow Dashboard" {
			t.Errorf("document title = %q, want (1) devflow Dashboard with one pending item", shell.Title)
		}
		redesignAssertRequests(t, base, requests)
		redesignAssertClean(t, ctx)

		seen := map[string]int{}
		for _, request := range requests {
			if request.URL == "" {
				continue
			}
			path := strings.TrimPrefix(strings.TrimPrefix(request.URL, base), "?")
			if index := strings.IndexAny(path, "?#"); index >= 0 {
				path = path[:index]
			}
			seen[path] = request.Status
		}
		for _, path := range []string{
			"/redesign/", "/redesign/boot.js", "/redesign/app.js", "/redesign/kernel.js",
			"/redesign/model.js", "/redesign/patch.js", "/redesign/views.js", "/redesign/style.css",
			"/shared/tokens.css", "/shared/base.css", "/shared/components.css",
			"/shared/i18n.js", "/shared/locale-zh.js", "/shared/time.js", "/shared/ui.js",
			"/trains.js", "/api/v1/dashboard",
		} {
			if status, ok := seen[path]; !ok || status != http.StatusOK {
				t.Errorf("page resource %s status = %d present=%t, want 200", path, status, ok)
			}
		}
		// All referenced shared resources are served even before views import them.
		for _, path := range []string{"/shared/charts.js", "/trend.js"} {
			status, header, body := redesignHTTPGet(t, client, base+path)
			if status != http.StatusOK || len(body) == 0 {
				t.Errorf("GET %s = %d bytes %d, want 200 non-empty", path, status, len(body))
			}
			if got := header.Get("Content-Security-Policy"); got != redesignIntegrationCSP {
				t.Errorf("GET %s Content-Security-Policy = %q, want %q", path, got, redesignIntegrationCSP)
			}
		}

		// Real dashboard and observe services answer with their schemas.
		status, _, body := redesignHTTPGet(t, client, base+"/api/v1/dashboard")
		if status != http.StatusOK {
			t.Fatalf("GET /api/v1/dashboard = %d: %s", status, body)
		}
		var raw struct {
			Projects []string `json:"projects"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			t.Fatalf("dashboard JSON: %v", err)
		}
		if strings.Join(raw.Projects, "|") != strings.Join(redesignIntegrationProjects, "|") {
			t.Errorf("dashboard projects = %v, want %v", raw.Projects, redesignIntegrationProjects)
		}
		for _, endpoint := range []string{"/api/v1/observe/trains", "/api/v1/observe/report"} {
			status, _, body := redesignHTTPGet(t, client, base+endpoint+"?project=example%2Fapp")
			if status != http.StatusOK {
				t.Errorf("GET %s = %d: %s", endpoint, status, body)
			}
		}
	})

	t.Run("language switch preserves shell state and recorded content", func(t *testing.T) {
		ctx, log := redesignOpenPageWithNetwork(t, base, redesignLanguageScript("en-US"))
		redesignWaitStatus(t, ctx, 10*time.Second, "ok")
		redesignWait(t, ctx, 10*time.Second, "project dropdown", `Boolean(document.querySelector("#projects select.project-select"))`)
		redesignWaitForObserveResponses(t, log, redesignIntegrationProjects, 10*time.Second)
		redesignSettleFrames(t, ctx)
		redesignWaitNetworkQuiet(t, log, 150*time.Millisecond, 5*time.Second)

		// Choose a project, switch to Work and pause before changing language.
		redesignEval[bool](t, ctx, `(() => {
			const select = document.querySelector("#projects select.project-select");
			select.value = "example/app";
			select.dispatchEvent(new Event("change", { bubbles: true }));
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "project in address", `window.location.search === "?project=example%2Fapp"`)
		redesignWaitDashboardQuery(t, log, base, "project=example%2Fapp", 10*time.Second)
		redesignWaitObserveAtLeast(t, log, redesignIntegrationProject, 2, 2, 10*time.Second)
		redesignWait(t, ctx, 10*time.Second, "selected project data", `document.getElementById("status")?.dataset.state === "ok" && document.title.startsWith("(1) ")`)
		redesignWaitNetworkQuiet(t, log, 150*time.Millisecond, 5*time.Second)
		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('#views [data-focus-key="nav:work"]').click();
			document.getElementById("refresh-toggle").click();
			const tab = document.querySelector('#views [data-focus-key="nav:work"]');
			tab.focus();
			return true;
		})()`)
		redesignWait(t, ctx, 5*time.Second, "work view and pause", `window.location.search === "?project=example%2Fapp&view=work" && document.getElementById("refresh-toggle").getAttribute("aria-pressed") === "true"`)
		redesignSettleFrames(t, ctx)
		redesignWaitNetworkQuiet(t, log, 150*time.Millisecond, 5*time.Second)
		before := redesignReadShell(t, ctx)
		if before.StatusState != "paused" || before.StatusText != "Paused" ||
			before.PausedPressed != "true" || before.PauseText != "Resume refresh" {
			t.Fatalf("paused state before language switch = state %q text %q pressed %q label %q",
				before.StatusState, before.StatusText, before.PausedPressed, before.PauseText)
		}
		requestsBefore := len(log.snapshot())
		locationBefore := redesignEval[string](t, ctx, `window.location.href`)

		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('#language [data-focus-key="language:zh"]').click();
			return true;
		})()`)
		redesignWait(t, ctx, 5*time.Second, "Chinese header", `document.documentElement.lang === "zh-CN" && document.getElementById("status").textContent === "已暂停"`)
		redesignSettleFrames(t, ctx)
		zh := redesignReadShell(t, ctx)
		if zh.Lang != "zh-CN" || zh.StatusState != "paused" || zh.StatusText != "已暂停" ||
			zh.PausedPressed != "true" || zh.PauseText != "继续刷新" || zh.NowText != "立即刷新" {
			t.Errorf("Chinese shell = lang %q state %q status %q pressed %q pause %q now %q",
				zh.Lang, zh.StatusState, zh.StatusText, zh.PausedPressed, zh.PauseText, zh.NowText)
		}
		if zh.SkipText != "跳到主内容" {
			t.Errorf("Chinese skip link = %q", zh.SkipText)
		}
		wantZhTabs := []string{"当前", "工作", "审计", "统计", "回放"}
		if strings.Join(zh.HeadingTabs, "|") != strings.Join(wantZhTabs, "|") {
			t.Errorf("Chinese tabs = %v, want %v", zh.HeadingTabs, wantZhTabs)
		}
		if zh.Views[1].Key != "nav:work" || zh.Views[1].Current != "page" {
			t.Errorf("current view after language switch = %+v, want work", zh.Views[1])
		}
		if zh.ReplayHref != "/replay/?project=example%2Fapp" {
			t.Errorf("Replay href after project selection = %q, want project parameter", zh.ReplayHref)
		}
		if zh.ProjectSelect.Value != "example/app" ||
			zh.ProjectSelect.Options[0] != "全部项目（5 个）" ||
			strings.Join(zh.ProjectOptions[1:], "|") != strings.Join(redesignIntegrationProjects, "|") {
			t.Errorf("project dropdown after language switch = %+v options %v", zh.ProjectSelect, zh.ProjectOptions)
		}
		if zh.Language[0].Pressed != "false" || zh.Language[1].Pressed != "true" {
			t.Errorf("Chinese language pressed = %+v", zh.Language)
		}
		if len(zh.MissingKey) != 0 {
			t.Errorf("missing Chinese keys after language switch = %v", zh.MissingKey)
		}
		if zh.Title != before.Title {
			t.Errorf("document title changed from %q to %q across language switch", before.Title, zh.Title)
		}
		if got := redesignEval[string](t, ctx, `window.location.href`); got != locationBefore {
			t.Errorf("language switch changed address from %q to %q", locationBefore, got)
		}
		if got := len(log.snapshot()); got != requestsBefore {
			t.Errorf("language switch made %d new requests, want 0", got-requestsBefore)
		}
		if got := redesignEval[string](t, ctx, `document.activeElement?.getAttribute("data-focus-key") || ""`); got != "nav:work" {
			t.Errorf("language switch lost focus: active key %q, want nav:work", got)
		}

		// Real API recorded titles and error-like text keep their exact strings
		// while the same English words translate through explicit t() calls.
		rawContent := redesignEval[struct {
			Question string `json:"question"`
			Title    string `json:"title"`
			Now      string `json:"now"`
			Error    string `json:"error"`
			Rendered string `json:"rendered"`
		}](t, ctx, `(async () => {
			const i18n = await import("/shared/i18n.js");
			const ui = await import("/shared/ui.js");
			const modelMod = await import("/redesign/model.js");
			const raw = await (await fetch("/api/v1/dashboard")).json();
			const built = modelMod.buildModel(raw, "", {}, { now: Date.now() });
			const question = built.needs.length > 0 ? built.needs[0].question : "";
			const unit = built.units.find((entry) => entry.item && entry.item.title === "Now");
			const title = unit ? unit.item.title : "";
			const errorText = "Cannot reach the service";
			const node = ui.h("p", null, ui.raw(question), "|", title, "|", errorText);
			return {
				question,
				title,
				now: i18n.t("Now"),
				error: i18n.t(errorText),
				rendered: node.textContent || "",
			};
		})()`)
		if rawContent.Question != "Cannot reach the service" || rawContent.Title != "Now" {
			t.Errorf("recorded content after model = question %q title %q, want verbatim", rawContent.Question, rawContent.Title)
		}
		if rawContent.Now != "当前" || rawContent.Error != "连不上服务" {
			t.Errorf("explicit translations = %q/%q, want 当前/连不上服务", rawContent.Now, rawContent.Error)
		}
		if rawContent.Rendered != "Cannot reach the service|Now|Cannot reach the service" {
			t.Errorf("plain/raw rendered content = %q, want untranslated ledger text", rawContent.Rendered)
		}
		if got := redesignEval[[]string](t, ctx, `(async () => {
			const i18n = await import("/shared/i18n.js");
			return Array.from(i18n.missingKeys()).sort();
		})()`); len(got) != 0 {
			t.Errorf("missing keys after raw content check = %v", got)
		}

		// The direct dashboard fetch above is not a language-switch request.
		redesignWaitNetworkQuiet(t, log, 150*time.Millisecond, 5*time.Second)
		requestsBeforeEnglish := len(log.snapshot())
		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('#language [data-focus-key="language:en"]').click();
			return true;
		})()`)
		redesignWait(t, ctx, 5*time.Second, "English header restored", `document.documentElement.lang === "en" && document.getElementById("status").textContent === "Paused"`)
		redesignSettleFrames(t, ctx)
		en := redesignReadShell(t, ctx)
		if en.Lang != "en" || en.StatusState != "paused" || en.StatusText != "Paused" ||
			en.PausedPressed != "true" || en.PauseText != "Resume refresh" ||
			en.Views[1].Current != "page" || en.ProjectSelect.Value != "example/app" {
			t.Errorf("English restored shell = %+v", en)
		}
		if en.Language[0].Pressed != "true" || en.Language[1].Pressed != "false" {
			t.Errorf("English language pressed = %+v", en.Language)
		}
		if len(en.MissingKey) != 0 {
			t.Errorf("missing keys after returning to English = %v", en.MissingKey)
		}
		if got := len(log.snapshot()); got != requestsBeforeEnglish {
			t.Errorf("return to English made %d new requests, want 0", got-requestsBeforeEnglish)
		}
		redesignAssertClean(t, ctx)
	})

	t.Run("browser default language and stored preference", func(t *testing.T) {
		cases := []struct {
			name      string
			browser   string
			stored    string
			wantLang  string
			wantSkip  string
			wantPause string
			enPressed string
		}{
			{"browser zh default", "zh-CN", "", "zh-CN", "跳到主内容", "暂停刷新", "false"},
			{"stored en beats browser zh", "zh-CN", "en", "en", "Skip to content", "Pause refresh", "true"},
			{"stored zh beats browser en", "en-US", "zh", "zh-CN", "跳到主内容", "暂停刷新", "false"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ctx := redesignOpenPage(t, base,
					redesignLanguageScript(tc.browser),
					redesignStoredLocaleScript(tc.stored),
				)
				redesignWaitStatus(t, ctx, 10*time.Second, "ok")
				redesignSettleFrames(t, ctx)
				shell := redesignReadShell(t, ctx)
				if shell.Lang != tc.wantLang || shell.SkipText != tc.wantSkip || shell.PauseText != tc.wantPause {
					t.Errorf("initial shell = lang %q skip %q pause %q, want %q/%q/%q",
						shell.Lang, shell.SkipText, shell.PauseText, tc.wantLang, tc.wantSkip, tc.wantPause)
				}
				if shell.Language[0].Pressed != tc.enPressed {
					t.Errorf("EN pressed = %q, want %q", shell.Language[0].Pressed, tc.enPressed)
				}
				if len(shell.MissingKey) != 0 {
					t.Errorf("missing keys = %v", shell.MissingKey)
				}
				redesignAssertClean(t, ctx)
			})
		}
	})
}

func redesignLanguageScript(language string) chromedp.Action[chromedp.Void] {
	source := fmt.Sprintf(`(() => {
  const value = %s;
  Object.defineProperty(navigator, "language", {
    configurable: true,
    get: () => value,
  });
})();`, jsString(language))
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func redesignStoredLocaleScript(locale string) chromedp.Action[chromedp.Void] {
	source := fmt.Sprintf(`(() => {
  try {
    if (%s === "") {
      window.localStorage.removeItem("devflow.dashboard.locale");
    } else {
      window.localStorage.setItem("devflow.dashboard.locale", %s);
    }
  } catch (_) {}
})();`, jsString(locale), jsString(locale))
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

// TestRedesignCSP checks that the redesign entry serves the shell and every
// referenced asset with the same Content-Security-Policy headers as the legacy
// page and loads without CSP violations or console errors.
func TestRedesignCSP(t *testing.T) {
	h := redesignHarness(t, false, redesignIntegrationProject)
	base := h.URL()
	client := &http.Client{Timeout: 10 * time.Second}

	status, legacyHeader, legacyBody := redesignHTTPGet(t, client, base+"/")
	if status != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", status)
	}
	if string(legacyBody) != string(redesignEmbedded(t, "index.html")) {
		t.Error("GET / did not return the embedded legacy homepage")
	}
	if got := legacyHeader.Get("Content-Security-Policy"); got != redesignIntegrationCSP {
		t.Fatalf("legacy Content-Security-Policy = %q, want %q", got, redesignIntegrationCSP)
	}
	status, shellHeader, shellBody := redesignHTTPGet(t, client, base+"/redesign/")
	if status != http.StatusOK {
		t.Fatalf("GET /redesign/ = %d, want 200", status)
	}
	if string(shellBody) != string(redesignEmbedded(t, "redesign/index.html")) {
		t.Error("GET /redesign/ did not return the embedded redesign shell")
	}
	if got := shellHeader.Get("Content-Security-Policy"); got != legacyHeader.Get("Content-Security-Policy") {
		t.Errorf("/redesign/ Content-Security-Policy = %q, legacy = %q", got, legacyHeader.Get("Content-Security-Policy"))
	}
	if got := shellHeader.Get("X-Content-Type-Options"); got != legacyHeader.Get("X-Content-Type-Options") || got != "nosniff" {
		t.Errorf("/redesign/ X-Content-Type-Options = %q, legacy = %q", got, legacyHeader.Get("X-Content-Type-Options"))
	}
	if got := shellHeader.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("/redesign/ Cache-Control = %q, want no-cache", got)
	}

	assets := []string{
		"/redesign/boot.js", "/redesign/app.js", "/redesign/kernel.js", "/redesign/model.js",
		"/redesign/patch.js", "/redesign/views.js", "/redesign/style.css",
		"/shared/tokens.css", "/shared/base.css", "/shared/components.css",
		"/shared/i18n.js", "/shared/locale-zh.js", "/shared/time.js", "/shared/ui.js",
		"/shared/charts.js", "/trains.js", "/trend.js",
	}
	for _, path := range assets {
		status, header, body := redesignHTTPGet(t, client, base+path)
		if status != http.StatusOK || len(body) == 0 {
			t.Errorf("GET %s = %d bytes %d, want 200 non-empty", path, status, len(body))
		}
		if string(body) != string(redesignEmbedded(t, strings.TrimPrefix(path, "/"))) {
			t.Errorf("GET %s does not match the embedded file", path)
		}
		if got := header.Get("Content-Security-Policy"); got != legacyHeader.Get("Content-Security-Policy") {
			t.Errorf("GET %s Content-Security-Policy = %q, want legacy header", path, got)
		}
		if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q, want nosniff", path, got)
		}
	}
	for _, path := range []string{
		"/redesign/server.py", "/redesign/sample.js", "/redesign/stress.js",
		"/redesign/prototype-config.json", "/redesign/missing.js",
	} {
		status, _, body := redesignHTTPGet(t, client, base+path)
		if status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404; body %s", path, status, body)
		}
	}

	ctx, log := redesignOpenPageWithNetwork(t, base, redesignLanguageScript("en-US"))
	redesignWaitStatus(t, ctx, 10*time.Second, "ok")
	redesignSettleFrames(t, ctx)
	redesignAssertClean(t, ctx)
	redesignAssertRequests(t, base, log.snapshot())
}

// TestRedesignLegacyIsolation verifies that the legacy homepage and replay
// page remain the embedded originals and load without redesign resources.
func TestRedesignLegacyIsolation(t *testing.T) {
	h := redesignHarness(t, false)
	base := h.URL()
	client := &http.Client{Timeout: 10 * time.Second}

	for _, tc := range []struct {
		path   string
		asset  string
		header string
	}{
		{"/", "index.html", redesignIntegrationCSP},
		{"/replay/", "replay/index.html", redesignIntegrationCSP},
		{"/redesign/", "redesign/index.html", redesignIntegrationCSP},
	} {
		status, headers, body := redesignHTTPGet(t, client, base+tc.path)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", tc.path, status)
		}
		if string(body) != string(redesignEmbedded(t, tc.asset)) {
			t.Errorf("GET %s does not match embedded %s", tc.path, tc.asset)
		}
		if got := headers.Get("Content-Security-Policy"); got != tc.header {
			t.Errorf("GET %s Content-Security-Policy = %q, want %q", tc.path, got, tc.header)
		}
		if got := headers.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q, want nosniff", tc.path, got)
		}
	}
	for _, name := range []string{"index.html", "style.css", "app.js", "replay/index.html", "replay/style.css", "replay/app.js"} {
		content := string(redesignEmbedded(t, name))
		for _, forbidden := range []string{"/redesign/", "/shared/tokens.css", "/shared/base.css", "/shared/i18n.js", "boot.js"} {
			if strings.Contains(content, forbidden) {
				t.Errorf("legacy asset %s references redesign marker %q", name, forbidden)
			}
		}
	}

	ctx := browser.New(t, browser.WithManualTimers())
	redesignAddInitScript(t, ctx, redesignIntegrationInitSource)
	legacy := redesignListenNetwork(t, ctx)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("opening legacy homepage: %v", err)
	}
	redesignWaitStatus(t, ctx, 10*time.Second, "no-projects")
	redesignSettleFrames(t, ctx)
	legacyShell := redesignEval[struct {
		MarkViewed bool   `json:"markViewed"`
		ReplayLink bool   `json:"replayLink"`
		ProtoBar   bool   `json:"protoBar"`
		Redesign   bool   `json:"redesign"`
		SkipText   string `json:"skipText"`
	}](t, ctx, `(() => ({
		markViewed: Boolean(document.getElementById("mark-viewed")),
		replayLink: Boolean(document.getElementById("replay-link")),
		protoBar: Boolean(document.getElementById("proto-bar")),
		redesign: Boolean(document.querySelector("#views, .topbar, #language")),
		skipText: (document.querySelector(".skip-link")?.textContent || "").trim(),
	}))()`)
	if !legacyShell.MarkViewed || !legacyShell.ReplayLink || legacyShell.ProtoBar || legacyShell.Redesign ||
		legacyShell.SkipText != "Skip to content" {
		t.Errorf("legacy homepage shell = %+v, want old controls only", legacyShell)
	}
	for _, request := range legacy.snapshot() {
		if strings.Contains(request.URL, "/redesign/") {
			t.Errorf("legacy homepage requested redesign asset %s", request.URL)
		}
		for _, shared := range []string{
			"/shared/tokens.css", "/shared/base.css", "/shared/components.css",
			"/shared/i18n.js", "/shared/locale-zh.js", "/shared/ui.js", "/shared/charts.js",
		} {
			if strings.Contains(request.URL, shared) {
				t.Errorf("legacy homepage requested redesign asset %s", request.URL)
			}
		}
	}
	redesignAssertClean(t, ctx)

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/replay/")); err != nil {
		t.Fatalf("opening legacy replay page: %v", err)
	}
	redesignWaitStatus(t, ctx, 10*time.Second, "no-projects")
	redesignWait(t, ctx, 5*time.Second, "replay project select", `Boolean(document.getElementById("replay-project"))`)
	replayShell := redesignEval[struct {
		Project bool   `json:"project"`
		Back    string `json:"back"`
		Proto   bool   `json:"proto"`
		Title   string `json:"title"`
	}](t, ctx, `(() => ({
		project: Boolean(document.getElementById("replay-project")),
		back: document.getElementById("back-link")?.getAttribute("href") || "",
		proto: Boolean(document.getElementById("proto-bar")),
		title: document.title,
	}))()`)
	if !replayShell.Project || replayShell.Back == "" || replayShell.Proto {
		t.Errorf("legacy replay shell = %+v, want replay controls only", replayShell)
	}
	redesignAssertClean(t, ctx)
}

func redesignStaticServer(t *testing.T, block func(*http.Request) bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	index := redesignEmbedded(t, "redesign/index.html")
	files := http.FileServerFS(dashboard.WebFS())
	loads := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", redesignIntegrationCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		switch {
		case r.URL.Path == "/redesign":
			target := "/redesign/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusPermanentRedirect)
			return
		case r.URL.Path == "/redesign/":
			loads.Add(1)
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(index)
			return
		case block != nil && block(r):
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		case strings.HasPrefix(r.URL.Path, "/redesign/"):
			relative := strings.TrimPrefix(r.URL.Path, "/redesign/")
			info, err := fs.Stat(dashboard.WebFS(), "redesign/"+relative)
			if relative == "" || err != nil || info.IsDir() {
				http.NotFound(w, r)
				return
			}
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server, loads
}

func redesignInstallClock(initial time.Time) chromedp.Action[chromedp.Void] {
	initialMillis := strconv.FormatInt(initial.UnixMilli(), 10)
	source := fmt.Sprintf(`(() => {
  const key = "devflow.testkit.redesign.app-clock";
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
})();`, initialMillis)
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func redesignWaitLoads(t *testing.T, loads *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if loads.Load() >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("redesign shell loads = %d, want at least %d", loads.Load(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func redesignAssertIncomplete(t *testing.T, ctx context.Context) {
	t.Helper()
	redesignWaitStatus(t, ctx, 10*time.Second, "incomplete")
	info := redesignEval[struct {
		State string `json:"state"`
		Text  string `json:"text"`
		Time  string `json:"time"`
		Live  string `json:"live"`
	}](t, ctx, `(() => {
		const status = document.getElementById("status");
		const time = document.getElementById("status-time");
		return {
			state: status ? status.dataset.state || "" : "",
			text: status ? (status.textContent || "").trim() : "",
			time: time ? time.textContent || "" : "",
			live: status ? status.getAttribute("aria-live") || "" : "",
		};
	})()`)
	if info.State != "incomplete" || info.Text != redesignIntegrationIncomplete || info.Time != "" || info.Live != "polite" {
		t.Errorf("incomplete status = %+v, want state incomplete with message and no age", info)
	}
}

// TestRedesignBoot verifies that blocking a module boot.js imports shows the
// incomplete state and reloads at most once per 60 seconds.
func TestRedesignBoot(t *testing.T) {
	initial := time.UnixMilli(1_765_000_000_000)
	server, loads := redesignStaticServer(t, func(r *http.Request) bool {
		return r.URL.Path == "/redesign/kernel.js"
	})
	ctx := browser.New(t, browser.WithManualTimers())
	if err := chromedp.Do(ctx, redesignInstallClock(initial)); err != nil {
		t.Fatalf("installing redesign clock: %v", err)
	}
	redesignAddInitScript(t, ctx, redesignIntegrationInitSource)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/redesign/")); err != nil {
		t.Fatalf("opening redesigned page with blocked kernel: %v", err)
	}
	redesignWaitLoads(t, loads, 2)
	redesignAssertIncomplete(t, ctx)
	stored := redesignEval[string](t, ctx, fmt.Sprintf(`window.sessionStorage.getItem(%s) || ""`, jsString(redesignIntegrationReloadKey)))
	if stored != strconv.FormatInt(initial.UnixMilli(), 10) {
		t.Errorf("stored reload timestamp = %q, want %d", stored, initial.UnixMilli())
	}
	if got := loads.Load(); got != 2 {
		t.Fatalf("loads after first automatic reload = %d, want 2", got)
	}
	if err := browser.Advance(ctx, 59*time.Second); err != nil {
		t.Fatalf("advancing 59 seconds: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := loads.Load(); got != 2 {
		t.Fatalf("page reloaded inside the 60 second interval: loads = %d, want 2", got)
	}
	if err := browser.Advance(ctx, time.Second); err != nil {
		t.Fatalf("advancing to 60 seconds: %v", err)
	}
	redesignWaitLoads(t, loads, 3)
	redesignAssertIncomplete(t, ctx)
	if err := browser.Advance(ctx, 59*time.Second); err != nil {
		t.Fatalf("advancing another 59 seconds: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := loads.Load(); got != 3 {
		t.Fatalf("page reloaded again inside the next 60 second interval: loads = %d, want 3", got)
	}
	redesignAssertClean(t, ctx)
}

func redesignEmulateMedia(t *testing.T, ctx context.Context, feature, value string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: feature, Value: value}},
		})
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("emulating %s=%s: %v", feature, value, err)
	}
}

// TestRedesignAccessibility checks the shell accessibility baseline, focus
// keys, skip-link keyboard activation, reduced-motion and dark theme styles,
// the live status region and single-line header for more than four projects.
func TestRedesignAccessibility(t *testing.T) {
	h := redesignHarness(t, false, redesignIntegrationProjects...)
	base := h.URL()
	ctx, log := redesignOpenPageWithNetwork(t, base, redesignLanguageScript("en-US"))
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("setting redesign viewport: %v", err)
	}
	redesignWaitStatus(t, ctx, 10*time.Second, "ok")
	redesignWait(t, ctx, 10*time.Second, "five project select", `(() => {
		const select = document.querySelector("#projects select.project-select");
		return Boolean(select && select.options.length === 6);
	})()`)
	redesignSettleFrames(t, ctx)

	shell := redesignReadShell(t, ctx)
	if shell.Tabs != 5 || shell.HeadingTabs[4] != "Replay" || shell.ReplayKey != "nav:replay" {
		t.Errorf("header tabs = %d %v replay %q, want five tabs with Replay fifth",
			shell.Tabs, shell.HeadingTabs, shell.ReplayKey)
	}
	if !shell.ProjectSelect.Present || shell.ProjectSelect.Key != "project-select" ||
		len(shell.ProjectOptions) != 6 {
		t.Errorf("project dropdown = %+v options %v, want select with five projects", shell.ProjectSelect, shell.ProjectOptions)
	}
	if shell.TopbarWrap != "nowrap" || shell.TopbarHeight > 64 || shell.CenterSpread > 8 {
		t.Errorf("topbar wraps: wrap %q height %.1f center spread %.1f", shell.TopbarWrap, shell.TopbarHeight, shell.CenterSpread)
	}
	if !shell.UniqueKeys || len(shell.MissingFocus) != 0 {
		t.Errorf("focus keys unique=%t missing=%v keys=%v", shell.UniqueKeys, shell.MissingFocus, shell.FocusKeys)
	}
	if shell.StatusRole != "status" || shell.StatusLive != "polite" || shell.StatusAtomic != "true" ||
		shell.StatusTimeLive != "off" || shell.StatusContainsTime || len(shell.LiveIDs) != 1 {
		t.Errorf("status live region = %+v", shell)
	}
	if shell.InlineScripts != 0 || shell.StyleTags != 0 || shell.StyleAttrs != 0 {
		t.Errorf("inline elements = scripts %d styles %d attrs %d", shell.InlineScripts, shell.StyleTags, shell.StyleAttrs)
	}
	if len(shell.DemoControls) != 0 {
		t.Errorf("demo controls = %v", shell.DemoControls)
	}

	// Keyboard activation of the skip link.
	redesignEval[bool](t, ctx, `(() => { if (document.activeElement?.blur) document.activeElement.blur(); return true; })()`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\t")); err != nil {
		t.Fatalf("pressing Tab: %v", err)
	}
	skip := redesignEval[struct {
		Key          string  `json:"key"`
		Text         string  `json:"text"`
		FocusVisible bool    `json:"focusVisible"`
		OutlineStyle string  `json:"outlineStyle"`
		OutlineWidth float64 `json:"outlineWidth"`
		Visible      bool    `json:"visible"`
	}](t, ctx, `(() => {
		const el = document.activeElement;
		const style = el ? getComputedStyle(el) : null;
		const rect = el ? el.getBoundingClientRect() : null;
		return {
			key: el?.getAttribute("data-focus-key") || "",
			text: (el?.textContent || "").trim(),
			focusVisible: Boolean(el && el.matches(":focus-visible")),
			outlineStyle: style ? style.outlineStyle : "",
			outlineWidth: style ? parseFloat(style.outlineWidth) || 0 : 0,
			visible: Boolean(rect && rect.width > 1 && rect.height > 1 && rect.top >= 0),
		};
	})()`)
	if skip.Key != "skip-link" || skip.Text != "Skip to content" || !skip.Visible ||
		!skip.FocusVisible || skip.OutlineStyle == "none" || skip.OutlineWidth < 2 {
		t.Fatalf("first Tab stop = %+v, want visible focus-visible skip link", skip)
	}
	redesignWaitForObserveAttempts(t, log, redesignIntegrationProjects, 10*time.Second)
	beforeRequests := redesignWaitNetworkQuiet(t, log, 150*time.Millisecond, 5*time.Second)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("activating skip link: %v", err)
	}
	redesignWait(t, ctx, 5*time.Second, "skip link focuses content",
		`window.location.hash === "#content" && document.activeElement === document.getElementById("content")`)
	redesignSettleFrames(t, ctx)
	afterRequests := log.snapshot()
	countPageRequests := func(requests []redesignNetRequest) int {
		count := 0
		for _, request := range requests {
			if !strings.HasSuffix(request.URL, "/favicon.ico") {
				count++
			}
		}
		return count
	}
	if got, want := countPageRequests(afterRequests), countPageRequests(beforeRequests); got != want {
		t.Errorf("skip link activation made %d new requests, want 0: %+v", got-want, afterRequests)
	}

	// prefers-reduced-motion and dark media emulation shape the base styles.
	redesignEmulateMedia(t, ctx, "prefers-reduced-motion", "reduce")
	motion := redesignEval[struct {
		Matches        bool   `json:"matches"`
		Transition     string `json:"transition"`
		Animation      string `json:"animation"`
		ScrollBehavior string `json:"scrollBehavior"`
	}](t, ctx, `(() => {
		const probe = document.createElement("div");
		probe.style.transition = "opacity 1s linear";
		probe.style.animation = "pulse 1s linear infinite";
		document.body.appendChild(probe);
		const style = getComputedStyle(probe);
		const transition = style.transitionDuration;
		const animation = style.animationName;
		probe.remove();
		const root = document.documentElement;
		const previous = root.style.scrollBehavior;
		root.style.scrollBehavior = "smooth";
		const scrollBehavior = getComputedStyle(root).scrollBehavior;
		root.style.scrollBehavior = previous;
		return {
			matches: window.matchMedia("(prefers-reduced-motion: reduce)").matches,
			transition,
			animation,
			scrollBehavior,
		};
	})()`)
	if !motion.Matches || motion.Animation != "none" || motion.ScrollBehavior != "auto" {
		t.Errorf("reduced motion = %+v, want matches with no animation and auto scroll", motion)
	}
	for _, part := range strings.Split(motion.Transition, ",") {
		if strings.TrimSpace(part) != "0s" {
			t.Errorf("reduced motion transition duration = %q, want 0s", motion.Transition)
			break
		}
	}
	redesignEmulateMedia(t, ctx, "prefers-reduced-motion", "no-preference")

	redesignEmulateMedia(t, ctx, "prefers-color-scheme", "light")
	light := redesignEval[struct {
		Page       string `json:"page"`
		Background string `json:"background"`
		Dark       bool   `json:"dark"`
	}](t, ctx, `(() => ({
		page: getComputedStyle(document.documentElement).getPropertyValue("--page").trim(),
		background: getComputedStyle(document.body).backgroundColor,
		dark: window.matchMedia("(prefers-color-scheme: dark)").matches,
	}))()`)
	if light.Page != "#f4f5f7" || light.Background != "rgb(244, 245, 247)" || light.Dark {
		t.Errorf("light theme = %+v, want light page token", light)
	}
	redesignEmulateMedia(t, ctx, "prefers-color-scheme", "dark")
	dark := redesignEval[struct {
		Page       string `json:"page"`
		Background string `json:"background"`
		Dark       bool   `json:"dark"`
		ThemeTog   bool   `json:"themeToggle"`
	}](t, ctx, `(() => ({
		page: getComputedStyle(document.documentElement).getPropertyValue("--page").trim(),
		background: getComputedStyle(document.body).backgroundColor,
		dark: window.matchMedia("(prefers-color-scheme: dark)").matches,
		themeToggle: Boolean(document.querySelector("[data-theme], #theme-toggle, .theme-toggle")),
	}))()`)
	if dark.Page != "#0d1014" || dark.Background != "rgb(13, 16, 20)" || !dark.Dark || dark.ThemeTog {
		t.Errorf("dark theme = %+v, want dark page token without a theme switch", dark)
	}
	tokens := string(redesignEmbedded(t, "shared/tokens.css"))
	baseCSS := string(redesignEmbedded(t, "shared/base.css"))
	if !strings.Contains(tokens, "@media (prefers-color-scheme: dark)") {
		t.Error("shared/tokens.css lacks prefers-color-scheme dark media query")
	}
	if !strings.Contains(baseCSS, ":focus-visible") || !strings.Contains(baseCSS, "prefers-reduced-motion: reduce") {
		t.Error("shared/base.css lacks focus-visible or reduced-motion rules")
	}
	redesignAssertClean(t, ctx)
}

// TestRedesignI18nIntegration adds real-page integration checks for the
// Chinese catalog while the detailed i18n unit tests exercise the module.
func TestRedesignI18nIntegration(t *testing.T) {
	h := redesignHarness(t, false, redesignIntegrationProject)
	base := h.URL()
	ctx := redesignOpenPage(t, base, redesignLanguageScript("en-US"))
	redesignWaitStatus(t, ctx, 10*time.Second, "ok")
	redesignSettleFrames(t, ctx)
	redesignEval[bool](t, ctx, `(() => { document.querySelector('#language [data-focus-key="language:zh"]').click(); return true; })()`)
	redesignWait(t, ctx, 5*time.Second, "Chinese status", `document.documentElement.lang === "zh-CN" && document.getElementById("status").textContent === "已更新"`)
	missing := redesignEval[[]string](t, ctx, `(async () => {
		const i18n = await import("/shared/i18n.js");
		return Array.from(i18n.missingKeys()).sort();
	})()`)
	if len(missing) != 0 {
		t.Errorf("missing keys after rendering Chinese real page = %v", missing)
	}
	storage := redesignEval[string](t, ctx, `window.localStorage.getItem("devflow.dashboard.locale") || ""`)
	if storage != "zh" {
		t.Errorf("stored locale = %q, want zh", storage)
	}
	redesignAssertClean(t, ctx)
}
