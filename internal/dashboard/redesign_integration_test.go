package dashboard_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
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
	mu      sync.Mutex
	order   []*redesignNetRequest
	byID    map[network.RequestID]*redesignNetRequest
	pending map[network.RequestID]struct{}
	changed chan struct{}
}

func newRedesignNetLog() *redesignNetLog {
	return &redesignNetLog{
		byID:    make(map[network.RequestID]*redesignNetRequest),
		pending: make(map[network.RequestID]struct{}),
		changed: make(chan struct{}),
	}
}

func (l *redesignNetLog) signalLocked() {
	close(l.changed)
	l.changed = make(chan struct{})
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
		l.pending[event.RequestID] = struct{}{}
	case *network.EventResponseReceived:
		if request, ok := l.byID[event.RequestID]; ok {
			request.Status = int(event.Response.Status)
			if request.URL == "" {
				request.URL = event.Response.URL
			}
		}
		delete(l.pending, event.RequestID)
	case *network.EventLoadingFailed:
		delete(l.pending, event.RequestID)
	default:
		return
	}
	l.signalLocked()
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

func (l *redesignNetLog) waitFor(t *testing.T, timeout time.Duration, what string, match func([]redesignNetRequest, int) bool) []redesignNetRequest {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		l.mu.Lock()
		out := make([]redesignNetRequest, 0, len(l.order))
		for _, request := range l.order {
			out = append(out, *request)
		}
		pending := len(l.pending)
		changed := l.changed
		l.mu.Unlock()
		if match(out, pending) {
			return out
		}
		select {
		case <-changed:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s; requests=%+v pending=%d", what, out, pending)
		}
	}
}

func (l *redesignNetLog) waitIdle(t *testing.T, timeout time.Duration, what string) []redesignNetRequest {
	t.Helper()
	return l.waitFor(t, timeout, what, func(requests []redesignNetRequest, pending int) bool {
		return len(requests) > 0 && pending == 0
	})
}

func redesignListenNetwork(t *testing.T, ctx context.Context) *redesignNetLog {
	t.Helper()
	log := newRedesignNetLog()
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
	return redesignOpenLocationWithNetwork(t, base, "/redesign/", actions...)
}

func redesignOpenLocationWithNetwork(t *testing.T, base, location string, actions ...chromedp.Action[chromedp.Void]) (context.Context, *redesignNetLog) {
	t.Helper()
	ctx := browser.New(t, browser.WithManualTimers())
	if len(actions) > 0 {
		if err := chromedp.Do(ctx, actions...); err != nil {
			t.Fatalf("installing redesign browser setup: %v", err)
		}
	}
	redesignAddInitScript(t, ctx, redesignIntegrationInitSource)
	log := redesignListenNetwork(t, ctx)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+location)); err != nil {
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

type redesignIntegrationCleanCapture struct {
	Initialized bool                   `json:"initialized"`
	Violations  []redesignCSPViolation `json:"violations"`
	Errors      []string               `json:"errors"`
}

type redesignIntegrationCleanReporter interface {
	Helper()
	Fatal(args ...any)
	Errorf(format string, args ...any)
}

// assertRedesignIntegrationCapturedClean keeps the integration capture guard
// testable without a live page.
func assertRedesignIntegrationCapturedClean(tb redesignIntegrationCleanReporter, capture redesignIntegrationCleanCapture) {
	tb.Helper()
	if !capture.Initialized {
		tb.Fatal("redesign CSP or console capture was not initialized")
		return
	}
	if len(capture.Violations) != 0 {
		tb.Errorf("redesign CSP violations = %+v, want none", capture.Violations)
	}
	if len(capture.Errors) != 0 {
		tb.Errorf("redesign console errors = %v, want none", capture.Errors)
	}
}

func redesignAssertClean(t *testing.T, ctx context.Context) {
	t.Helper()
	capture := redesignEval[redesignIntegrationCleanCapture](t, ctx, `(() => ({
		initialized: Array.isArray(window.__redesignCSPViolations) && Array.isArray(window.__redesignConsoleErrors),
		violations: Array.isArray(window.__redesignCSPViolations) ? window.__redesignCSPViolations.slice() : [],
		errors: Array.isArray(window.__redesignConsoleErrors) ? window.__redesignConsoleErrors.slice() : [],
	}))()`)
	assertRedesignIntegrationCapturedClean(t, capture)
}

type redesignFakeIntegrationCleanReporter struct {
	fatal  int
	errors int
}

func (r *redesignFakeIntegrationCleanReporter) Helper() {}

func (r *redesignFakeIntegrationCleanReporter) Fatal(args ...any) {
	r.fatal++
}

func (r *redesignFakeIntegrationCleanReporter) Errorf(format string, args ...any) {
	r.errors++
}

func TestRedesignIntegrationCleanCaptureGuard(t *testing.T) {
	t.Parallel()
	violation := redesignCSPViolation{ViolatedDirective: "script-src", BlockedURI: "inline", SourceFile: "test.js", LineNumber: 1}
	cases := []struct {
		name       string
		capture    redesignIntegrationCleanCapture
		wantFatal  int
		wantErrors int
	}{
		{name: "clean", capture: redesignIntegrationCleanCapture{Initialized: true}},
		{name: "no arrays", capture: redesignIntegrationCleanCapture{}, wantFatal: 1},
		{name: "console only", capture: redesignIntegrationCleanCapture{Errors: []string{"console error"}}, wantFatal: 1},
		{name: "csp only", capture: redesignIntegrationCleanCapture{Violations: []redesignCSPViolation{violation}}, wantFatal: 1},
		{
			name: "csp violation after init",
			capture: redesignIntegrationCleanCapture{
				Initialized: true,
				Violations:  []redesignCSPViolation{violation},
			},
			wantErrors: 1,
		},
		{
			name: "console error after init",
			capture: redesignIntegrationCleanCapture{
				Initialized: true,
				Errors:      []string{"console error"},
			},
			wantErrors: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reporter := &redesignFakeIntegrationCleanReporter{}
			assertRedesignIntegrationCapturedClean(reporter, tc.capture)
			if reporter.fatal != tc.wantFatal || reporter.errors != tc.wantErrors {
				t.Fatalf("integration capture guard for %q = fatal %d errors %d, want fatal %d errors %d",
					tc.name, reporter.fatal, reporter.errors, tc.wantFatal, tc.wantErrors)
			}
		})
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
	PauseName      string   `json:"pauseName"`
	NowText        string   `json:"nowText"`
	NowName        string   `json:"nowName"`
	ContentText    string   `json:"contentText"`
	HeadingTabs    []string `json:"headingTabs"`
	TabBadges      []string `json:"tabBadges"`
	TabBadgeLabels []string `json:"tabBadgeLabels"`
	TabBadgeTones  []string `json:"tabBadgeTones"`
	ProjectOptions []string `json:"projectOptions"`

	Header dashboard.RedesignHeaderInvariants `json:"header"`
}

func redesignReadShell(t *testing.T, ctx context.Context) redesignShellState {
	t.Helper()
	return redesignEval[redesignShellState](t, ctx, `(async () => {`+dashboard.RedesignHeaderInvariantsJS+`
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
		const toggle = document.getElementById("refresh-toggle");
		const now = document.getElementById("refresh-now");
		const demo = [];
		for (const [id, label] of [["proto-bar", "proto-bar"], ["mark-viewed", "mark-viewed"], ["changed-marker", "changed-marker"]]) {
			if (document.getElementById(id)) demo.push(label);
		}
		if (document.querySelector("[data-theme]")) demo.push("data-theme");
		if ((document.body.textContent || "").includes("Mark as viewed")) demo.push("Mark as viewed");
		const views = Array.from(document.querySelectorAll("#views > a"));
		const badges = views.map((node) => node.querySelector(".badge"));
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
			styleAttrs: Array.from(document.querySelectorAll("[style]")).filter((node) => {
				const style = node.style;
				if (!style || style.length === 0) return true;
				for (let i = 0; i < style.length; i += 1) {
					if (!String(style.item(i)).startsWith("--")) return true;
				}
				return false;
			}).length,
			demoControls: demo,
			header: headerInvariants(),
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
			pauseName: toggle ? toggle.getAttribute("aria-label") || "" : "",
			nowText: now ? (now.textContent || "").trim() : "",
			nowName: now ? now.getAttribute("aria-label") || "" : "",
			contentText: (document.getElementById("content")?.textContent || "").trim(),
			headingTabs: views.map((node) => Array.from(node.childNodes)
				.filter((child) => child.nodeType === Node.TEXT_NODE)
				.map((child) => child.textContent || "")
				.join("")
				.trim()),
			tabBadges: badges.map((node) => (node ? (node.textContent || "").trim() : "")),
			tabBadgeLabels: badges.map((node) => (node ? node.getAttribute("aria-label") || "" : "")),
			tabBadgeTones: badges.map((node) => (node ? node.getAttribute("data-tone") || "" : "")),
			projectOptions: select ? Array.from(select.options).map((option) => option.value || "") : [],
		};
	})()`)
}

func redesignCountResponses(requests []redesignNetRequest, suffix string, status int) int {
	count := 0
	for _, request := range requests {
		if request.Status == status && strings.HasSuffix(request.URL, suffix) {
			count++
		}
	}
	return count
}

func redesignCountPageRequests(requests []redesignNetRequest) int {
	count := 0
	for _, request := range requests {
		if strings.HasSuffix(request.URL, "/favicon.ico") {
			continue
		}
		count++
	}
	return count
}

func redesignWaitForObserveResponses(t *testing.T, log *redesignNetLog, projects []string, timeout time.Duration) []redesignNetRequest {
	t.Helper()
	return log.waitFor(t, timeout, "observe fleet/report responses for "+strings.Join(projects, ","), func(requests []redesignNetRequest, _ int) bool {
		trains := map[string]int{}
		reports := map[string]int{}
		for _, request := range requests {
			if request.Status != http.StatusOK {
				continue
			}
			if strings.Contains(request.URL, "/api/v1/observe/trains?project=") {
				if project, err := urlQueryProject(request.URL); err == nil {
					trains[project]++
				}
			}
			if strings.Contains(request.URL, "/api/v1/observe/report?project=") {
				if project, err := urlQueryProject(request.URL); err == nil {
					reports[project]++
				}
			}
		}
		for _, project := range projects {
			if trains[project] == 0 || reports[project] == 0 {
				return false
			}
		}
		return true
	})
}

func redesignWaitForObserveAttempts(t *testing.T, log *redesignNetLog, projects []string, timeout time.Duration) []redesignNetRequest {
	t.Helper()
	return log.waitFor(t, timeout, "observe attempts for "+strings.Join(projects, ","), func(requests []redesignNetRequest, _ int) bool {
		trains := map[string]bool{}
		reports := map[string]bool{}
		for _, request := range requests {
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
		for _, project := range projects {
			if !trains[project] || !reports[project] {
				return false
			}
		}
		return true
	})
}

func redesignWaitDashboardQuery(t *testing.T, log *redesignNetLog, base, query string, timeout time.Duration) {
	t.Helper()
	want := base + "/api/v1/dashboard?" + query
	log.waitFor(t, timeout, "GET "+want, func(requests []redesignNetRequest, _ int) bool {
		for _, request := range requests {
			if request.URL == want && request.Status == http.StatusOK {
				return true
			}
		}
		return false
	})
}

func redesignObserveCountsFrom(requests []redesignNetRequest, project string) (int, int) {
	fleet := 0
	report := 0
	for _, request := range requests {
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

func redesignObserveCounts(log *redesignNetLog, project string) (int, int) {
	return redesignObserveCountsFrom(log.snapshot(), project)
}

func redesignWaitObserveAtLeast(t *testing.T, log *redesignNetLog, project string, fleetWant, reportWant int, timeout time.Duration) {
	t.Helper()
	log.waitFor(t, timeout, fmt.Sprintf("observe %s fleet>=%d report>=%d", project, fleetWant, reportWant), func(requests []redesignNetRequest, _ int) bool {
		fleet, report := redesignObserveCountsFrom(requests, project)
		return fleet >= fleetWant && report >= reportWant
	})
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
			t.Errorf("header tab labels = %v, want %v", shell.HeadingTabs, wantTabs)
		}
		if strings.Join(shell.TabBadges, "|") != "1|1|||" ||
			strings.Join(shell.TabBadgeLabels, "|") != "1 attention items|1 open unit|||" ||
			strings.Join(shell.TabBadgeTones, "|") != "critical||||" {
			t.Errorf("header tab badges = text %v labels %v tones %v, want Now and Work badges",
				shell.TabBadges, shell.TabBadgeLabels, shell.TabBadgeTones)
		}
		if !shell.ProjectSelect.Present || shell.ProjectSelect.Key != "project-select" ||
			len(shell.ProjectSelect.Options) != 6 ||
			shell.ProjectSelect.Options[0] != "All projects (5)" {
			t.Errorf("project dropdown = %+v, want select with All projects (5) and five projects", shell.ProjectSelect)
		}
		for _, problem := range shell.Header.Problems() {
			t.Errorf("header: %s", problem)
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
		if !strings.Contains(shell.ContentText, "Needs you") ||
			!strings.Contains(shell.ContentText, "Cannot reach the service") {
			t.Errorf("#content should render the Now view with the seeded pending item, got %q", shell.ContentText)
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
			"/redesign/views/now.js", "/redesign/views/units.js", "/redesign/trains-loader.js",
			"/redesign/views/work.js",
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
		redesignWait(t, ctx, 10*time.Second, "document complete", `document.readyState === "complete"`)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "initial page load requests")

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
		log.waitFor(t, 10*time.Second, "selected project dashboard response", func(requests []redesignNetRequest, pending int) bool {
			return pending == 0 && redesignCountResponses(requests, "/api/v1/dashboard?project=example%2Fapp", http.StatusOK) >= 1
		})
		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('#views [data-focus-key="nav:work"]').click();
			document.getElementById("refresh-toggle").click();
			const tab = document.querySelector('#views [data-focus-key="nav:work"]');
			tab.focus();
			return true;
		})()`)
		redesignWait(t, ctx, 5*time.Second, "work view and pause", `window.location.search === "?project=example%2Fapp&view=work" && document.getElementById("refresh-toggle").getAttribute("aria-pressed") === "true"`)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "work view and pause requests")
		// Scroll the document so the language switch can preserve its position.
		redesignEval[bool](t, ctx, `(() => {
			const spacer = document.createElement("div");
			spacer.id = "redesign-scroll-spacer";
			spacer.style.height = "2400px";
			document.body.appendChild(spacer);
			window.scrollTo(0, 360);
			return true;
		})()`)
		redesignSettleFrames(t, ctx)
		before := redesignReadShell(t, ctx)
		if scrollY := redesignEval[float64](t, ctx, `window.scrollY`); scrollY != 360 {
			t.Fatalf("scroll before language switch = %.1f, want 360", scrollY)
		}
		if before.StatusState != "paused" || before.StatusText != "Paused" ||
			before.PausedPressed != "true" || before.PauseText != "Resume" || before.PauseName != "Resume refresh" {
			t.Fatalf("paused state before language switch = state %q text %q pressed %q label %q name %q",
				before.StatusState, before.StatusText, before.PausedPressed, before.PauseText, before.PauseName)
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
			zh.PausedPressed != "true" || zh.PauseText != "继续" || zh.PauseName != "继续刷新" ||
			zh.NowText != "刷新" || zh.NowName != "立即刷新" {
			t.Errorf("Chinese shell = lang %q state %q status %q pressed %q pause %q (%q) now %q (%q)",
				zh.Lang, zh.StatusState, zh.StatusText, zh.PausedPressed, zh.PauseText, zh.PauseName,
				zh.NowText, zh.NowName)
		}
		if zh.SkipText != "跳到主内容" {
			t.Errorf("Chinese skip link = %q", zh.SkipText)
		}
		wantZhTabs := []string{"当前", "工作", "审计", "统计", "回放"}
		if strings.Join(zh.HeadingTabs, "|") != strings.Join(wantZhTabs, "|") {
			t.Errorf("Chinese tab labels = %v, want %v", zh.HeadingTabs, wantZhTabs)
		}
		if strings.Join(zh.TabBadges, "|") != "1|1|||" ||
			strings.Join(zh.TabBadgeLabels, "|") != "1 项需要关注|1 个未结束单元|||" ||
			strings.Join(zh.TabBadgeTones, "|") != "critical||||" {
			t.Errorf("Chinese tab badges = text %v labels %v tones %v, want Now and Work badges",
				zh.TabBadges, zh.TabBadgeLabels, zh.TabBadgeTones)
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
		if scrollY := redesignEval[float64](t, ctx, `window.scrollY`); scrollY != 360 {
			t.Errorf("language switch changed scroll position: %.1f, want 360", scrollY)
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
		log.waitFor(t, 10*time.Second, "direct dashboard fetch response", func(requests []redesignNetRequest, pending int) bool {
			return pending == 0 && redesignCountResponses(requests, "/api/v1/dashboard", http.StatusOK) >= 2
		})
		requestsBeforeEnglish := len(log.snapshot())
		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('#language [data-focus-key="language:en"]').click();
			return true;
		})()`)
		redesignWait(t, ctx, 5*time.Second, "English header restored", `document.documentElement.lang === "en" && document.getElementById("status").textContent === "Paused"`)
		redesignSettleFrames(t, ctx)
		if scrollY := redesignEval[float64](t, ctx, `window.scrollY`); scrollY != 360 {
			t.Errorf("language switch back changed scroll position: %.1f, want 360", scrollY)
		}
		redesignEval[bool](t, ctx, `(() => {
			document.getElementById("redesign-scroll-spacer")?.remove();
			window.scrollTo(0, 0);
			return true;
		})()`)
		en := redesignReadShell(t, ctx)
		if en.Lang != "en" || en.StatusState != "paused" || en.StatusText != "Paused" ||
			en.PausedPressed != "true" || en.PauseText != "Resume" || en.PauseName != "Resume refresh" ||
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

	t.Run("real browser URL startup and history", func(t *testing.T) {
		ctx, log := redesignOpenLocationWithNetwork(t, base,
			"/redesign/?project=%20EXAMPLE%2FAPP%20&view=work&layout=plan",
			redesignLanguageScript("en-US"),
		)
		redesignWait(t, ctx, 10*time.Second, "canonical URL startup shell", `(() => {
			const select = document.querySelector("#projects select.project-select");
			if (!select || select.value !== "example/app") return false;
			const status = document.getElementById("status");
			if (!status || status.dataset.state !== "ok") return false;
			if (document.querySelector('#views [data-focus-key="nav:work"]')?.getAttribute("aria-current") !== "page") return false;
			if (document.querySelector('#views [data-focus-key="nav:replay"]')?.getAttribute("href") !== "/replay/?project=example%2Fapp") return false;
			if (document.title !== "(1) devflow Dashboard") return false;
			return true;
		})()`)
		redesignWaitForObserveResponses(t, log, []string{redesignIntegrationProject}, 10*time.Second)
		redesignWait(t, ctx, 10*time.Second, "document complete", `document.readyState === "complete"`)
		redesignSettleFrames(t, ctx)
		log.waitIdle(t, 10*time.Second, "URL startup requests")
		requests := log.snapshot()
		if got := redesignCountResponses(requests, "/api/v1/dashboard?project=EXAMPLE%2FAPP", http.StatusOK); got != 1 {
			t.Errorf("initial mixed-case dashboard requests = %d, want 1; requests=%+v", got, requests)
		}
		if got := redesignCountResponses(requests, "/api/v1/observe/trains?project=example%2Fapp", http.StatusOK); got != 1 {
			t.Errorf("canonical observe fleet requests = %d, want 1", got)
		}
		redesignEval[bool](t, ctx, `(() => { window.__redesignHistoryMarker = "kept"; return true; })()`)

		// View navigation writes the canonical project name and drops the work layout.
		redesignEval[bool](t, ctx, `(() => {
			document.querySelector('#views [data-focus-key="nav:audit"]').click();
			return true;
		})()`)
		redesignWait(t, ctx, 5*time.Second, "audit URL", `(() => {
			const params = new URLSearchParams(window.location.search);
			return params.get("project") === "example/app" && params.get("view") === "audit" && !params.has("layout") &&
				document.querySelector('#views [data-focus-key="nav:audit"]')?.getAttribute("aria-current") === "page";
		})()`)
		if got := redesignEval[string](t, ctx, `window.__redesignHistoryMarker || ""`); got != "kept" {
			t.Errorf("view navigation reloaded the document: marker %q, want kept", got)
		}

		// Browser history restores both view-only and project-changing entries in place.
		redesignEval[bool](t, ctx, `(() => { window.history.back(); return true; })()`)
		redesignWait(t, ctx, 5*time.Second, "history back to work plan", `(() => {
			const params = new URLSearchParams(window.location.search);
			return params.get("project") === " EXAMPLE/APP " && params.get("view") === "work" && params.get("layout") === "plan" &&
				document.querySelector('#views [data-focus-key="nav:work"]')?.getAttribute("aria-current") === "page" &&
				document.querySelector("#projects select.project-select")?.value === "example/app";
		})()`)
		if got := redesignEval[string](t, ctx, `window.__redesignHistoryMarker || ""`); got != "kept" {
			t.Errorf("history back reloaded the document: marker %q, want kept", got)
		}
		redesignEval[bool](t, ctx, `(() => { window.history.forward(); return true; })()`)
		redesignWait(t, ctx, 5*time.Second, "history forward to audit", `(() => {
			const params = new URLSearchParams(window.location.search);
			return params.get("project") === "example/app" && params.get("view") === "audit" &&
				document.querySelector('#views [data-focus-key="nav:audit"]')?.getAttribute("aria-current") === "page";
		})()`)

		// Switch projects, then walk back and forward through real history.
		redesignEval[bool](t, ctx, `(() => {
			const select = document.querySelector("#projects select.project-select");
			select.value = "example/web";
			select.dispatchEvent(new Event("change", { bubbles: true }));
			return true;
		})()`)
		redesignWait(t, ctx, 10*time.Second, "web project selection", `(() => {
			const params = new URLSearchParams(window.location.search);
			const status = document.getElementById("status");
			return params.get("project") === "example/web" && params.get("view") === "audit" &&
				document.querySelector("#projects select.project-select")?.value === "example/web" &&
				status?.dataset.state === "ok" && document.title === "devflow Dashboard";
		})()`)
		redesignWaitForObserveResponses(t, log, []string{"example/web"}, 10*time.Second)
		log.waitFor(t, 10*time.Second, "web project dashboard response", func(requests []redesignNetRequest, pending int) bool {
			return pending == 0 && redesignCountResponses(requests, "/api/v1/dashboard?project=example%2Fweb", http.StatusOK) >= 1
		})
		redesignEval[bool](t, ctx, `(() => { window.history.back(); return true; })()`)
		redesignWait(t, ctx, 10*time.Second, "history back to app audit", `(() => {
			const params = new URLSearchParams(window.location.search);
			const status = document.getElementById("status");
			return params.get("project") === "example/app" && params.get("view") === "audit" &&
				document.querySelector("#projects select.project-select")?.value === "example/app" &&
				status?.dataset.state === "ok" && document.title === "(1) devflow Dashboard" &&
				document.querySelector('#views [data-focus-key="nav:audit"]')?.getAttribute("aria-current") === "page";
		})()`)
		log.waitFor(t, 10*time.Second, "app project history back response", func(requests []redesignNetRequest, pending int) bool {
			return pending == 0 && redesignCountResponses(requests, "/api/v1/dashboard?project=example%2Fapp", http.StatusOK) >= 1
		})
		redesignEval[bool](t, ctx, `(() => { window.history.forward(); return true; })()`)
		redesignWait(t, ctx, 10*time.Second, "history forward to web audit", `(() => {
			const params = new URLSearchParams(window.location.search);
			const status = document.getElementById("status");
			return params.get("project") === "example/web" && params.get("view") === "audit" &&
				document.querySelector("#projects select.project-select")?.value === "example/web" &&
				status?.dataset.state === "ok" && document.title === "devflow Dashboard";
		})()`)
		if got := redesignEval[string](t, ctx, `window.__redesignHistoryMarker || ""`); got != "kept" {
			t.Errorf("history navigation reloaded the document: marker %q, want kept", got)
		}
		redesignSettleFrames(t, ctx)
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
			wantName  string
			enPressed string
		}{
			{"browser zh default", "zh-CN", "", "zh-CN", "跳到主内容", "暂停", "暂停刷新", "false"},
			{"stored en beats browser zh", "zh-CN", "en", "en", "Skip to content", "Pause", "Pause refresh", "true"},
			{"stored zh beats browser en", "en-US", "zh", "zh-CN", "跳到主内容", "暂停", "暂停刷新", "false"},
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
				if shell.Lang != tc.wantLang || shell.SkipText != tc.wantSkip || shell.PauseText != tc.wantPause ||
					shell.PauseName != tc.wantName {
					t.Errorf("initial shell = lang %q skip %q pause %q (%q), want %q/%q/%q (%q)",
						shell.Lang, shell.SkipText, shell.PauseText, shell.PauseName,
						tc.wantLang, tc.wantSkip, tc.wantPause, tc.wantName)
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
		"/redesign/views/now.js", "/redesign/views/units.js", "/redesign/trains-loader.js",
		"/redesign/views/work.js",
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

	// Custom properties must update and clear through CSSOM without tripping
	// the strict style-src policy.
	vars := redesignEval[struct {
		FirstOk      bool   `json:"firstOk"`
		FirstChanged bool   `json:"firstChanged"`
		SecondOk     bool   `json:"secondOk"`
		SecondChange bool   `json:"secondChanged"`
		InitialShare string `json:"initialShare"`
		InitialTone  string `json:"initialTone"`
		InitialFill  string `json:"initialFill"`
		Share        string `json:"share"`
		Tone         string `json:"tone"`
		Fill         string `json:"fill"`
		Computed     string `json:"computed"`
		Violations   *int   `json:"violations"`
	}](t, ctx, `(async () => {
		const patch = await import("/redesign/patch.js");
		const ui = await import("/shared/ui.js");
		const root = document.createElement("div");
		root.id = "redesign-csp-vars";
		document.body.appendChild(root);
		const store = patch.createUiStore();
		const renderer = patch.createRenderer({ root: root, document: document, window: window });
		const view = {
			key: "csp-vars",
			blocks(model) {
				return [{
					key: "bars",
					signature: patch.stableSignature({ stage: model.stage, segments: model.segments }),
					build: () => ui.h("section", { class: "progress", "data-stage": model.stage },
						model.segments.map((segment) => ui.h("i", {
							class: "progress-seg",
							"data-render-key": "seg:" + segment.id,
							vars: segment.vars,
						}))),
				}];
			},
		};
		const context = { ui: store, locale: "en" };
		const first = renderer.render(view, {
			stage: "done",
			segments: [
				{ id: "a", vars: { "--share": "40", "--tone": "warn" } },
				{ id: "b", vars: { "--share": "10" } },
			],
		}, context);
		const node = root.querySelector('[data-render-key="seg:a"]');
		const initial = {
			share: node.style.getPropertyValue("--share"),
			tone: node.style.getPropertyValue("--tone"),
			fill: node.style.getPropertyValue("--fill"),
		};
		const second = renderer.render(view, {
			stage: "warn",
			segments: [
				{ id: "a", vars: { "--share": "70", "--fill": "20%" } },
				{ id: "b", vars: { "--share": "10" } },
			],
		}, context);
		const result = {
			firstOk: first.ok,
			firstChanged: first.changed,
			secondOk: second.ok,
			secondChanged: second.changed,
			initialShare: initial.share,
			initialTone: initial.tone,
			initialFill: initial.fill,
			share: node.style.getPropertyValue("--share"),
			tone: node.style.getPropertyValue("--tone"),
			fill: node.style.getPropertyValue("--fill"),
			computed: getComputedStyle(node).getPropertyValue("--share").trim(),
			violations: Array.isArray(window.__redesignCSPViolations) ? window.__redesignCSPViolations.length : null,
		};
		root.remove();
		return result;
	})()`)
	if !vars.FirstOk || !vars.FirstChanged || !vars.SecondOk || !vars.SecondChange {
		t.Errorf("CSP vars render results = %+v, want both renders committed", vars)
	}
	if vars.InitialShare != "40" || vars.InitialTone != "warn" || vars.InitialFill != "" {
		t.Errorf("initial CSP vars = share %q tone %q fill %q, want 40/warn/empty",
			vars.InitialShare, vars.InitialTone, vars.InitialFill)
	}
	if vars.Share != "70" || vars.Tone != "" || vars.Fill != "20%" || vars.Computed != "70" {
		t.Errorf("updated CSP vars = share %q tone %q fill %q computed %q, want 70/empty/20 percent/70",
			vars.Share, vars.Tone, vars.Fill, vars.Computed)
	}
	if vars.Violations == nil || *vars.Violations != 0 {
		t.Errorf("CSSOM vars render securitypolicyviolation count = %v, want 0", vars.Violations)
	}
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
		{"/app.js", "app.js", redesignIntegrationCSP},
		{"/replay/", "replay/index.html", redesignIntegrationCSP},
		{"/replay/app.js", "replay/app.js", redesignIntegrationCSP},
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
		for _, forbidden := range []string{
			"/redesign/", "/shared/tokens.css", "/shared/base.css", "/shared/components.css",
			"/shared/i18n.js", "/shared/locale-zh.js", "/shared/time.js", "/shared/ui.js",
			"/shared/charts.js", "boot.js", "kernel.js", "model.js", "patch.js", "views.js",
		} {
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
	legacyRequests := legacy.snapshot()
	sawLegacyApp := false
	for _, request := range legacyRequests {
		if strings.HasSuffix(request.URL, "/app.js") && request.Status == http.StatusOK {
			sawLegacyApp = true
		}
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
	if !sawLegacyApp {
		t.Errorf("legacy homepage did not load legacy app.js; requests=%+v", legacyRequests)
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
	replayRequests := legacy.snapshot()
	sawReplayApp := false
	for _, request := range replayRequests {
		if strings.HasSuffix(request.URL, "/replay/app.js") && request.Status == http.StatusOK {
			sawReplayApp = true
		}
		if strings.Contains(request.URL, "/redesign/") {
			t.Errorf("legacy replay page requested redesign asset %s", request.URL)
		}
	}
	if !sawReplayApp {
		t.Errorf("legacy replay page did not load replay/app.js; requests=%+v", replayRequests)
	}
	redesignAssertClean(t, ctx)
}

type redesignLoadCounter struct {
	mu      sync.Mutex
	count   int32
	changed chan struct{}
}

func newRedesignLoadCounter() *redesignLoadCounter {
	return &redesignLoadCounter{changed: make(chan struct{})}
}

func (l *redesignLoadCounter) Inc() {
	l.mu.Lock()
	l.count++
	close(l.changed)
	l.changed = make(chan struct{})
	l.mu.Unlock()
}

func (l *redesignLoadCounter) Load() int32 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.count
}

func (l *redesignLoadCounter) Wait(t *testing.T, want int32) {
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
			t.Fatalf("redesign shell loads = %d, want at least %d", got, want)
		}
	}
}

func redesignBlockingProxy(t *testing.T, targetBase string, block func(*http.Request) bool) (*httptest.Server, *redesignLoadCounter) {
	t.Helper()
	target, err := url.Parse(targetBase)
	if err != nil {
		t.Fatalf("parsing proxy target %q: %v", targetBase, err)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(target)
			request.Out.Host = target.Host
		},
	}
	loads := newRedesignLoadCounter()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redesign/" {
			loads.Inc()
		}
		if block != nil && block(r) {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server, loads
}

const redesignAppClockKey = "devflow.testkit.redesign.app-clock"

func redesignInstallClock(initial time.Time) chromedp.Action[chromedp.Void] {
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
})();`, jsString(redesignAppClockKey), initialMillis)
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func redesignAdvanceClock(t *testing.T, ctx context.Context, at *time.Time, d time.Duration) {
	t.Helper()
	*at = at.Add(d)
	value := strconv.FormatInt(at.UnixMilli(), 10)
	if !redesignEval[bool](t, ctx, fmt.Sprintf(`(() => {
		try {
			window.sessionStorage.setItem(%s, %s);
			return true;
		} catch (_) {
			return false;
		}
	})()`, jsString(redesignAppClockKey), value)) {
		t.Fatalf("failed to advance redesign clock to %d", at.UnixMilli())
	}
	if err := browser.Advance(ctx, d); err != nil {
		t.Fatalf("advancing page timers by %v: %v", d, err)
	}
}

func redesignAssertIncomplete(t *testing.T, ctx context.Context, wantText string) {
	t.Helper()
	redesignWaitStatus(t, ctx, 10*time.Second, "incomplete")
	info := redesignEval[struct {
		State  string `json:"state"`
		Text   string `json:"text"`
		Time   string `json:"time"`
		Live   string `json:"live"`
		Role   string `json:"role"`
		Atomic string `json:"atomic"`
	}](t, ctx, `(() => {
		const status = document.getElementById("status");
		const time = document.getElementById("status-time");
		return {
			state: status ? status.dataset.state || "" : "",
			text: status ? (status.textContent || "").trim() : "",
			time: time ? time.textContent || "" : "",
			live: status ? status.getAttribute("aria-live") || "" : "",
			role: status ? status.getAttribute("role") || "" : "",
			atomic: status ? status.getAttribute("aria-atomic") || "" : "",
		};
	})()`)
	if info.State != "incomplete" || info.Text != wantText || info.Time != "" ||
		info.Live != "polite" || info.Role != "status" || info.Atomic != "true" {
		t.Errorf("incomplete status = %+v, want state incomplete with %q and no age", info, wantText)
	}
}

func redesignAssertStatusVisible(t *testing.T, ctx context.Context, wantState, wantText, wantTimePrefix string) {
	t.Helper()
	info := redesignEval[struct {
		State              string    `json:"state"`
		Text               string    `json:"text"`
		Role               string    `json:"role"`
		Live               string    `json:"live"`
		Atomic             string    `json:"atomic"`
		LiveCount          int       `json:"liveCount"`
		LiveIsStatus       bool      `json:"liveIsStatus"`
		Display            string    `json:"display"`
		Visibility         string    `json:"visibility"`
		StyleClip          string    `json:"styleClip"`
		StyleClipRect      string    `json:"styleClipRect"`
		ClipAncestor       string    `json:"clipAncestor"`
		Rect               []float64 `json:"rect"`
		InsideViewport     bool      `json:"insideViewport"`
		ScrollFits         bool      `json:"scrollFits"`
		ScrollWidth        float64   `json:"scrollWidth"`
		ScrollHeight       float64   `json:"scrollHeight"`
		ClientWidth        float64   `json:"clientWidth"`
		ClientHeight       float64   `json:"clientHeight"`
		TimeText           string    `json:"timeText"`
		TimeDisplay        string    `json:"timeDisplay"`
		TimeVisibility     string    `json:"timeVisibility"`
		TimeStyleClip      string    `json:"timeStyleClip"`
		TimeStyleClipRect  string    `json:"timeStyleClipRect"`
		TimeClipAncestor   string    `json:"timeClipAncestor"`
		TimeRect           []float64 `json:"timeRect"`
		TimeInsideViewport bool      `json:"timeInsideViewport"`
		TimeInsideHeader   bool      `json:"timeInsideHeader"`
		DotFirst           bool      `json:"dotFirst"`
		DotHidden          string    `json:"dotHidden"`
		DotText            string    `json:"dotText"`
		DotRect            []float64 `json:"dotRect"`
		DotInside          bool      `json:"dotInside"`
		DotColor           string    `json:"dotColor"`
		DotWant            string    `json:"dotWant"`
	}](t, ctx, `(() => {
		const status = document.getElementById("status");
		const time = document.getElementById("status-time");
		const header = document.querySelector("header.topbar");
		const dot = status ? status.querySelector(":scope > .dot") : null;
		const dotRect = dot ? dot.getBoundingClientRect() : { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
		const statusBox = status ? status.getBoundingClientRect() : { left: 0, top: 0, right: 0, bottom: 0 };
		// A good read is green, a read loading, paused or without projects is
		// grey, a failed read while earlier content stays is amber, and a failed
		// read with nothing to show, an unknown project or an incomplete page is
		// red.
		const dotToken = {
			ok: "--good",
			loading: "--stage-queued",
			paused: "--stage-queued",
			"no-projects": "--stage-queued",
			stale: "--warn",
			error: "--critical",
			"unknown-project": "--critical",
			incomplete: "--critical",
		}[status ? status.dataset.state || "" : ""] || "";
		const tokenColor = (token) => {
			if (token === "") return "";
			const probe = document.createElement("i");
			probe.style.backgroundColor = "var(" + token + ")";
			document.body.appendChild(probe);
			const color = getComputedStyle(probe).backgroundColor;
			probe.remove();
			return color;
		};
		const style = status ? getComputedStyle(status) : null;
		const timeStyle = time ? getComputedStyle(time) : null;
		const rect = status ? status.getBoundingClientRect() : { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
		const timeRect = time ? time.getBoundingClientRect() : { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
		const headerRect = header ? header.getBoundingClientRect() : { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
		const live = Array.from(document.querySelectorAll('[role="status"], [aria-live]'))
			.filter((node) => !(node.id === "status-time" && node.getAttribute("aria-live") === "off"));
		const clipRectSet = (value) => Boolean(value && value !== "auto" && value !== "none");
		const clippedByStyle = (nodeStyle) => Boolean(nodeStyle && (
			(nodeStyle.clipPath && nodeStyle.clipPath !== "none") ||
			clipRectSet(nodeStyle.clip) ||
			(nodeStyle.position === "absolute" && nodeStyle.overflow === "hidden" &&
				parseFloat(nodeStyle.width) <= 1) ||
			nodeStyle.display === "none" || nodeStyle.visibility === "hidden"));
		const clippingAncestor = (element) => {
			let ancestor = element ? element.parentElement : null;
			const clipping = ["hidden", "auto", "scroll", "clip"];
			while (ancestor && ancestor !== document.documentElement) {
				const ancestorStyle = getComputedStyle(ancestor);
				if (clipping.includes(ancestorStyle.overflowX) || clipping.includes(ancestorStyle.overflowY) ||
					(ancestorStyle.clipPath && ancestorStyle.clipPath !== "none") ||
					clipRectSet(ancestorStyle.clip) ||
					(ancestorStyle.position === "absolute" && ancestorStyle.overflow === "hidden" &&
						parseFloat(ancestorStyle.width) <= 1)) {
					return (ancestor.id || ancestor.className || ancestor.tagName || "").toString();
				}
				ancestor = ancestor.parentElement;
			}
			return "";
		};
		return {
			state: status ? status.dataset.state || "" : "",
			text: status ? (status.textContent || "").trim() : "",
			role: status ? status.getAttribute("role") || "" : "",
			live: status ? status.getAttribute("aria-live") || "" : "",
			atomic: status ? status.getAttribute("aria-atomic") || "" : "",
			liveCount: live.length,
			liveIsStatus: live.length === 1 && live[0] === status,
			display: style ? style.display : "",
			visibility: style ? style.visibility : "",
			styleClip: style ? style.clipPath : "",
			styleClipRect: style ? style.clip : "",
			clipAncestor: clippedByStyle(style) ? "self" : clippingAncestor(status),
			rect: [rect.left, rect.top, rect.right, rect.bottom, rect.width, rect.height],
			insideViewport: Boolean(status) && rect.width > 0 && rect.height > 0 &&
				rect.left >= 0 && rect.top >= 0 && rect.right <= window.innerWidth && rect.bottom <= window.innerHeight,
			scrollFits: Boolean(status) && status.scrollWidth <= status.clientWidth + 1 &&
				status.scrollHeight <= status.clientHeight + 1,
			scrollWidth: status ? status.scrollWidth : 0,
			scrollHeight: status ? status.scrollHeight : 0,
			clientWidth: status ? status.clientWidth : 0,
			clientHeight: status ? status.clientHeight : 0,
			timeText: time ? (time.textContent || "").trim() : "",
			timeDisplay: timeStyle ? timeStyle.display : "",
			timeVisibility: timeStyle ? timeStyle.visibility : "",
			timeStyleClip: timeStyle ? timeStyle.clipPath : "",
			timeStyleClipRect: timeStyle ? timeStyle.clip : "",
			timeClipAncestor: clippedByStyle(timeStyle) ? "self" : clippingAncestor(time),
			timeRect: [timeRect.left, timeRect.top, timeRect.right, timeRect.bottom, timeRect.width, timeRect.height],
			timeInsideViewport: Boolean(time) && timeRect.width > 0 && timeRect.height > 0 &&
				timeRect.left >= 0 && timeRect.top >= 0 && timeRect.right <= window.innerWidth && timeRect.bottom <= window.innerHeight,
			timeInsideHeader: Boolean(time && header) && timeRect.width > 0 && timeRect.height > 0 &&
				timeRect.left >= headerRect.left && timeRect.right <= headerRect.right &&
				timeRect.top >= headerRect.top && timeRect.bottom <= headerRect.bottom,
			dotFirst: Boolean(dot) && status.firstElementChild === dot,
			dotHidden: dot ? dot.getAttribute("aria-hidden") || "" : "",
			dotText: dot ? dot.textContent : "",
			dotRect: [dotRect.left, dotRect.top, dotRect.width, dotRect.height],
			dotInside: Boolean(dot) && dotRect.left >= statusBox.left - 0.5 && dotRect.right <= statusBox.right + 0.5 &&
				dotRect.top >= statusBox.top - 0.5 && dotRect.bottom <= statusBox.bottom + 0.5 &&
				dotRect.left >= 0 && dotRect.right <= window.innerWidth,
			dotColor: dot ? getComputedStyle(dot).backgroundColor : "",
			dotWant: tokenColor(dotToken),
		};
	})()`)
	if info.State != wantState || info.Text != wantText {
		t.Errorf("status = state %q text %q, want %q %q", info.State, info.Text, wantState, wantText)
	}
	if !info.DotFirst || info.DotHidden != "true" || info.DotText != "" || len(info.DotRect) != 4 ||
		math.Abs(info.DotRect[2]-8) > 0.5 || math.Abs(info.DotRect[3]-8) > 0.5 || !info.DotInside ||
		info.DotWant == "" || info.DotColor != info.DotWant {
		t.Errorf("status dot = first %t aria-hidden %q text %q rect %v whole %t colour %q, want an 8px dot before the text, hidden from screen readers, colour %q for state %q",
			info.DotFirst, info.DotHidden, info.DotText, info.DotRect, info.DotInside, info.DotColor, info.DotWant, info.State)
	}
	if info.Role != "status" || info.Live != "polite" || info.Atomic != "true" ||
		info.LiveCount != 1 || !info.LiveIsStatus {
		t.Errorf("status live region = role %q live %q atomic %q count %d isStatus %t",
			info.Role, info.Live, info.Atomic, info.LiveCount, info.LiveIsStatus)
	}
	if info.Display == "none" || info.Visibility == "hidden" ||
		(info.StyleClip != "" && info.StyleClip != "none") ||
		(info.StyleClipRect != "" && info.StyleClipRect != "auto") || info.ClipAncestor != "" ||
		!info.InsideViewport || !info.ScrollFits || len(info.Rect) != 6 || info.Rect[4] <= 0 || info.Rect[5] <= 0 {
		t.Errorf("status not visibly shown: display %q visibility %q styleClip %q clip %q ancestorClip %q rect %v inside %t scrollFits %t scroll %vx%v client %vx%v",
			info.Display, info.Visibility, info.StyleClip, info.StyleClipRect, info.ClipAncestor, info.Rect, info.InsideViewport, info.ScrollFits, info.ScrollWidth, info.ScrollHeight, info.ClientWidth, info.ClientHeight)
	}
	if wantTimePrefix == "" {
		if info.TimeText != "" {
			t.Errorf("status time text = %q, want empty", info.TimeText)
		}
		return
	}
	if !strings.HasPrefix(info.TimeText, wantTimePrefix) || !strings.HasSuffix(info.TimeText, " ago") {
		t.Errorf("status time text = %q, want %q... ago", info.TimeText, wantTimePrefix)
	}
	if info.TimeDisplay == "none" || info.TimeVisibility == "hidden" ||
		(info.TimeStyleClip != "" && info.TimeStyleClip != "none") ||
		(info.TimeStyleClipRect != "" && info.TimeStyleClipRect != "auto") ||
		info.TimeClipAncestor != "" || len(info.TimeRect) != 6 ||
		info.TimeRect[4] <= 0 || info.TimeRect[5] <= 0 ||
		!info.TimeInsideViewport || !info.TimeInsideHeader {
		t.Errorf("status time not visibly shown: display %q visibility %q styleClip %q clip %q ancestorClip %q rect %v insideViewport %t insideHeader %t",
			info.TimeDisplay, info.TimeVisibility, info.TimeStyleClip, info.TimeStyleClipRect,
			info.TimeClipAncestor, info.TimeRect, info.TimeInsideViewport, info.TimeInsideHeader)
	}
}

func redesignBootContext(t *testing.T, initial time.Time, actions ...chromedp.Action[chromedp.Void]) (context.Context, *redesignNetLog) {
	t.Helper()
	ctx := browser.New(t, browser.WithManualTimers())
	steps := append([]chromedp.Action[chromedp.Void]{redesignInstallClock(initial)}, actions...)
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("installing redesign boot page scripts: %v", err)
	}
	redesignAddInitScript(t, ctx, redesignIntegrationInitSource)
	return ctx, redesignListenNetwork(t, ctx)
}

// TestRedesignBoot verifies that the real host shell shows the incomplete
// state and reloads at most once per 60 seconds when a boot module is blocked,
// including localized messages and an i18n import failure.
func TestRedesignBoot(t *testing.T) {
	h := redesignHarness(t, false)
	client := &http.Client{Timeout: 10 * time.Second}
	initial := time.UnixMilli(1_765_000_000_000)

	t.Run("real host shell and reload throttle", func(t *testing.T) {
		server, loads := redesignBlockingProxy(t, h.URL(), func(r *http.Request) bool {
			return r.URL.Path == "/redesign/kernel.js"
		})
		status, headers, body := redesignHTTPGet(t, client, h.URL()+"/redesign/")
		if status != http.StatusOK {
			t.Fatalf("GET /redesign/ through real host = %d, want 200", status)
		}
		if string(body) != string(redesignEmbedded(t, "redesign/index.html")) {
			t.Error("GET /redesign/ through real host did not return the embedded shell")
		}
		if got := headers.Get("Content-Security-Policy"); got != redesignIntegrationCSP {
			t.Errorf("GET /redesign/ Content-Security-Policy = %q, want %q", got, redesignIntegrationCSP)
		}
		if got := headers.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET /redesign/ X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := headers.Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET /redesign/ Cache-Control = %q, want no-cache", got)
		}

		ctx, _ := redesignBootContext(t, initial)
		if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/redesign/")); err != nil {
			t.Fatalf("opening redesign page with blocked kernel: %v", err)
		}
		loads.Wait(t, 2)
		redesignAssertIncomplete(t, ctx, redesignIntegrationIncomplete)
		stored := redesignEval[string](t, ctx, fmt.Sprintf(`window.sessionStorage.getItem(%s) || ""`, jsString(redesignIntegrationReloadKey)))
		if stored != strconv.FormatInt(initial.UnixMilli(), 10) {
			t.Errorf("stored reload timestamp = %q, want %d", stored, initial.UnixMilli())
		}
		if got := loads.Load(); got != 2 {
			t.Fatalf("loads after first automatic reload = %d, want 2", got)
		}

		at := initial
		redesignAdvanceClock(t, ctx, &at, 59*time.Second)
		if got := loads.Load(); got != 2 {
			t.Fatalf("page reloaded inside the 60 second interval: loads = %d, want 2", got)
		}
		if stored := redesignEval[string](t, ctx, fmt.Sprintf(`window.sessionStorage.getItem(%s) || ""`, jsString(redesignIntegrationReloadKey))); stored != strconv.FormatInt(initial.UnixMilli(), 10) {
			t.Errorf("stored reload timestamp inside interval = %q, want %d", stored, initial.UnixMilli())
		}
		redesignAdvanceClock(t, ctx, &at, time.Second)
		loads.Wait(t, 3)
		redesignAssertIncomplete(t, ctx, redesignIntegrationIncomplete)
		if stored := redesignEval[string](t, ctx, fmt.Sprintf(`window.sessionStorage.getItem(%s) || ""`, jsString(redesignIntegrationReloadKey))); stored != strconv.FormatInt(at.UnixMilli(), 10) {
			t.Errorf("stored reload timestamp after scheduled reload = %q, want current clock %d", stored, at.UnixMilli())
		}
		if got := loads.Load(); got != 3 {
			t.Fatalf("loads after second automatic reload = %d, want 3", got)
		}

		redesignAdvanceClock(t, ctx, &at, 59*time.Second)
		if got := loads.Load(); got != 3 {
			t.Fatalf("page reloaded again inside the next 60 second interval: loads = %d, want 3", got)
		}
		redesignAdvanceClock(t, ctx, &at, time.Second)
		loads.Wait(t, 4)
		redesignAssertIncomplete(t, ctx, redesignIntegrationIncomplete)
		if stored := redesignEval[string](t, ctx, fmt.Sprintf(`window.sessionStorage.getItem(%s) || ""`, jsString(redesignIntegrationReloadKey))); stored != strconv.FormatInt(at.UnixMilli(), 10) {
			t.Errorf("stored reload timestamp after third reload = %q, want current clock %d", stored, at.UnixMilli())
		}
		redesignAssertClean(t, ctx)
	})

	t.Run("localized incomplete message", func(t *testing.T) {
		server, loads := redesignBlockingProxy(t, h.URL(), func(r *http.Request) bool {
			return r.URL.Path == "/redesign/kernel.js"
		})
		ctx, _ := redesignBootContext(t, initial, redesignStoredLocaleScript("zh"))
		if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/redesign/")); err != nil {
			t.Fatalf("opening redesigned page with blocked kernel: %v", err)
		}
		loads.Wait(t, 2)
		redesignAssertIncomplete(t, ctx, "页面文件未完整加载，将自动重新载入")
		if got := redesignEval[string](t, ctx, `document.documentElement.lang`); got != "zh-CN" {
			t.Errorf("html lang after localized boot failure = %q, want zh-CN", got)
		}
		redesignAssertClean(t, ctx)
	})

	t.Run("i18n import failure falls back to English", func(t *testing.T) {
		server, loads := redesignBlockingProxy(t, h.URL(), func(r *http.Request) bool {
			return r.URL.Path == "/shared/i18n.js"
		})
		ctx, _ := redesignBootContext(t, initial)
		if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/redesign/")); err != nil {
			t.Fatalf("opening redesigned page with blocked i18n: %v", err)
		}
		loads.Wait(t, 2)
		redesignAssertIncomplete(t, ctx, redesignIntegrationIncomplete)
		if got := redesignEval[string](t, ctx, `document.documentElement.lang`); got != "en" {
			t.Errorf("html lang when i18n fails to load = %q, want en", got)
		}
		if stored := redesignEval[string](t, ctx, fmt.Sprintf(`window.sessionStorage.getItem(%s) || ""`, jsString(redesignIntegrationReloadKey))); stored != strconv.FormatInt(initial.UnixMilli(), 10) {
			t.Errorf("stored reload timestamp when i18n fails = %q, want %d", stored, initial.UnixMilli())
		}
		if got := loads.Load(); got != 2 {
			t.Fatalf("loads when i18n fails = %d, want 2", got)
		}
		at := initial
		redesignAdvanceClock(t, ctx, &at, 59*time.Second)
		if got := loads.Load(); got != 2 {
			t.Fatalf("page reloaded inside interval when i18n fails: loads = %d, want 2", got)
		}
		redesignAdvanceClock(t, ctx, &at, time.Second)
		loads.Wait(t, 3)
		redesignAssertIncomplete(t, ctx, redesignIntegrationIncomplete)
		redesignAssertClean(t, ctx)
	})
}

// redesignStatusRow is the header layout around the reading status.
type redesignStatusRow struct {
	Rows      int     `json:"rows"`
	Height    float64 `json:"height"`
	Shared    bool    `json:"shared"`
	Text      string  `json:"text"`
	Title     string  `json:"title"`
	Cut       bool    `json:"cut"`
	Ellipsis  bool    `json:"ellipsis"`
	DotWhole  bool    `json:"dotWhole"`
	Inside    bool    `json:"inside"`
	Time      string  `json:"time"`
	TimeShown bool    `json:"timeShown"`
}

func redesignReadStatusRow(t *testing.T, ctx context.Context) redesignStatusRow {
	t.Helper()
	return redesignEval[redesignStatusRow](t, ctx, "(() => {"+dashboard.RedesignHeaderInvariantsJS+`
		const header = document.querySelector("header.topbar");
		const status = document.getElementById("status");
		const label = status.querySelector(".status-text");
		const dot = status.querySelector(".dot");
		const time = document.getElementById("status-time");
		const style = getComputedStyle(label);
		const rect = status.getBoundingClientRect();
		const labelRect = label.getBoundingClientRect();
		const dotRect = dot ? dot.getBoundingClientRect() : { left: 0, right: 0, width: 0 };
		const headerRect = header.getBoundingClientRect();
		const timeRect = time.getBoundingClientRect();
		return {
			rows: headerInvariants().rows,
			height: headerRect.height,
			shared: header.getAttribute("data-status-row") === "shared",
			text: (status.textContent || "").trim(),
			title: status.getAttribute("title") || "",
			cut: label.scrollWidth > label.clientWidth + 1,
			ellipsis: style.textOverflow === "ellipsis" && style.whiteSpace === "nowrap",
			dotWhole: dotRect.width >= 7.5 && dotRect.left >= rect.left - 0.5 && dotRect.right <= labelRect.left + 0.5,
			inside: rect.width > 0 && rect.left >= 0 && rect.right <= window.innerWidth &&
				rect.top >= headerRect.top && rect.bottom <= headerRect.bottom,
			time: (time.textContent || "").trim(),
			timeShown: timeRect.width > 0 && timeRect.left >= headerRect.left && timeRect.right <= headerRect.right,
		};
	})()`)
}

// redesignAssertStatusBesideViews checks the reading status above 900px: on a
// row of its own it is shown whole; beside the views a status that does not
// fit ends in an ellipsis. Its tooltip and its live region keep the full text.
func redesignAssertStatusBesideViews(t *testing.T, ctx context.Context, width int, wantState, wantText, wantTimePrefix string) redesignStatusRow {
	t.Helper()
	row := redesignReadStatusRow(t, ctx)
	if !row.Shared {
		redesignAssertStatusVisible(t, ctx, wantState, wantText, wantTimePrefix)
	} else {
		if row.Text != wantText || row.Cut && !row.Ellipsis || !row.Inside || !row.DotWhole {
			t.Errorf("width %d status beside the views = %+v, want %q whole or ending in an ellipsis after a whole dot", width, row, wantText)
		}
		if wantTimePrefix != "" && (!strings.HasPrefix(row.Time, wantTimePrefix) || !row.TimeShown) {
			t.Errorf("width %d status time = %q shown %t, want %q... shown", width, row.Time, row.TimeShown, wantTimePrefix)
		}
	}
	if row.Title != wantText {
		t.Errorf("width %d status tooltip = %q, want the full text %q", width, row.Title, wantText)
	}
	return row
}

func TestRedesignStatusNarrowVisibility(t *testing.T) {
	h := redesignHarness(t, false, "example/app")
	initial := time.UnixMilli(1_765_000_000_000)
	narrowWidths := []int{360, 400, 520, 521, 600, 760}
	wideWidths := []int{1101, 1150, 1200, 1440}
	setWidth := func(t *testing.T, ctx context.Context, width int) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		redesignSettleFrames(t, ctx)
	}
	checkWidths := func(t *testing.T, ctx context.Context, widths []int, wantState, wantText, wantTimePrefix string) {
		t.Helper()
		for _, width := range widths {
			setWidth(t, ctx, width)
			redesignAssertStatusVisible(t, ctx, wantState, wantText, wantTimePrefix)
		}
	}
	checkWide := func(t *testing.T, ctx context.Context, wantState, wantText, wantTimePrefix string) map[int]redesignStatusRow {
		t.Helper()
		rows := map[int]redesignStatusRow{}
		for _, width := range wideWidths {
			setWidth(t, ctx, width)
			rows[width] = redesignAssertStatusBesideViews(t, ctx, width, wantState, wantText, wantTimePrefix)
		}
		return rows
	}
	sameRows := func(t *testing.T, what string, got, want map[int]redesignStatusRow) {
		t.Helper()
		for _, width := range wideWidths {
			if got[width].Rows != want[width].Rows || math.Abs(got[width].Height-want[width].Height) > 0.5 {
				t.Errorf("width %d %s: header %d rows %.1fpx, want %d rows %.1fpx as after a good read",
					width, what, got[width].Rows, got[width].Height, want[width].Rows, want[width].Height)
			}
		}
	}

	t.Run("incomplete hint", func(t *testing.T) {
		server, loads := redesignBlockingProxy(t, h.URL(), func(r *http.Request) bool {
			return r.URL.Path == "/redesign/kernel.js"
		})
		ctx, _ := redesignBootContext(t, initial)
		if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/redesign/")); err != nil {
			t.Fatalf("opening redesign page with blocked kernel: %v", err)
		}
		loads.Wait(t, 2)
		redesignWaitStatus(t, ctx, 10*time.Second, "incomplete")
		checkWidths(t, ctx, narrowWidths, "incomplete", redesignIntegrationIncomplete, "")
	})

	t.Run("network failure", func(t *testing.T) {
		server, _ := redesignBlockingProxy(t, h.URL(), func(r *http.Request) bool {
			return r.URL.Path == "/api/v1/dashboard"
		})
		ctx := redesignOpenPage(t, server.URL, redesignLanguageScript("en-US"))
		redesignWaitStatus(t, ctx, 10*time.Second, "error")
		checkWidths(t, ctx, narrowWidths, "error", "Cannot reach the service", "")
		checkWide(t, ctx, "error", "Cannot reach the service", "")
	})

	t.Run("stale after previous content", func(t *testing.T) {
		var failing atomic.Bool
		server, _ := redesignBlockingProxy(t, h.URL(), func(r *http.Request) bool {
			return r.URL.Path == "/api/v1/dashboard" && failing.Load()
		})
		ctx := redesignOpenPage(t, server.URL, redesignLanguageScript("en-US"))
		redesignWaitStatus(t, ctx, 10*time.Second, "ok")
		good := checkWide(t, ctx, "ok", "Updated", "")
		refresh := func() {
			t.Helper()
			if !redesignEval[bool](t, ctx, `(() => {
				document.getElementById("refresh-now").click();
				return true;
			})()`) {
				t.Fatal("clicking refresh-now failed")
			}
		}
		failing.Store(true)
		refresh()
		redesignWait(t, ctx, 10*time.Second, "stale status", `document.getElementById("status").dataset.state === "stale"`)
		checkWidths(t, ctx, narrowWidths, "stale", "Cannot reach the service", "content from ")
		sameRows(t, "after a failed read", checkWide(t, ctx, "stale", "Cannot reach the service", "content from "), good)
		failing.Store(false)
		refresh()
		redesignWait(t, ctx, 10*time.Second, "next good read", `document.getElementById("status").dataset.state === "ok"`)
		sameRows(t, "after the next good read", checkWide(t, ctx, "ok", "Updated", ""), good)
	})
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
// the live status region and a one-row header with the project select for more
// than four projects at 1400px.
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
	if shell.Header.Rows != 1 {
		t.Errorf("header rows = %d at 1400px with the project select, want one row", shell.Header.Rows)
	}
	for _, problem := range shell.Header.Problems() {
		t.Errorf("header: %s", problem)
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
	semantics := redesignEval[struct {
		ProjectsTag    string `json:"projectsTag"`
		ProjectsLabel  string `json:"projectsLabel"`
		ViewsLabel     string `json:"viewsLabel"`
		LanguageRole   string `json:"languageRole"`
		LanguageLabel  string `json:"languageLabel"`
		RefreshRole    string `json:"refreshRole"`
		RefreshLabel   string `json:"refreshLabel"`
		SelectLabel    string `json:"selectLabel"`
		TogglePressed  string `json:"togglePressed"`
		ToggleText     string `json:"toggleText"`
		ToggleName     string `json:"toggleName"`
		NowText        string `json:"nowText"`
		NowName        string `json:"nowName"`
		StatusRole     string `json:"statusRole"`
		StatusLive     string `json:"statusLive"`
		StatusAtomic   string `json:"statusAtomic"`
		StatusTimeLive string `json:"statusTimeLive"`
		CurrentKey     string `json:"currentKey"`
	}](t, ctx, `(() => {
		const projectsNav = document.getElementById("projects");
		const language = document.getElementById("language");
		const refresh = document.querySelector(".refresh-controls");
		const select = document.querySelector("#projects select.project-select");
		const toggle = document.getElementById("refresh-toggle");
		const status = document.getElementById("status");
		const time = document.getElementById("status-time");
		const current = document.querySelector('#views [aria-current="page"]');
		return {
			projectsTag: projectsNav ? projectsNav.tagName.toLowerCase() : "",
			projectsLabel: projectsNav ? projectsNav.getAttribute("aria-label") || "" : "",
			viewsLabel: document.getElementById("views")?.getAttribute("aria-label") || "",
			languageRole: language ? language.getAttribute("role") || "" : "",
			languageLabel: language ? language.getAttribute("aria-label") || "" : "",
			refreshRole: refresh ? refresh.getAttribute("role") || "" : "",
			refreshLabel: refresh ? refresh.getAttribute("aria-label") || "" : "",
			selectLabel: select ? select.getAttribute("aria-label") || "" : "",
			togglePressed: toggle ? toggle.getAttribute("aria-pressed") || "" : "",
			toggleText: toggle ? (toggle.textContent || "").trim() : "",
			toggleName: toggle ? toggle.getAttribute("aria-label") || "" : "",
			nowText: (document.getElementById("refresh-now")?.textContent || "").trim(),
			nowName: document.getElementById("refresh-now")?.getAttribute("aria-label") || "",
			statusRole: status ? status.getAttribute("role") || "" : "",
			statusLive: status ? status.getAttribute("aria-live") || "" : "",
			statusAtomic: status ? status.getAttribute("aria-atomic") || "" : "",
			statusTimeLive: time ? time.getAttribute("aria-live") || "" : "",
			currentKey: current ? current.getAttribute("data-focus-key") || "" : "",
		};
	})()`)
	if semantics.ProjectsTag != "nav" || semantics.ProjectsLabel != "Projects" ||
		semantics.ViewsLabel != "Views" ||
		semantics.LanguageRole != "group" || semantics.LanguageLabel != "Language" ||
		semantics.RefreshRole != "group" || semantics.RefreshLabel != "Refresh controls" ||
		semantics.SelectLabel != "Project" ||
		semantics.TogglePressed != "false" || semantics.ToggleText != "Pause" ||
		semantics.ToggleName != "Pause refresh" ||
		semantics.NowText != "Refresh" || semantics.NowName != "Refresh now" ||
		semantics.StatusRole != "status" || semantics.StatusLive != "polite" ||
		semantics.StatusAtomic != "true" || semantics.StatusTimeLive != "off" ||
		semantics.CurrentKey != "nav:now" {
		t.Errorf("screen reader semantics = %+v", semantics)
	}
	redesignAssertHeaderWidths(t, ctx, []string{
		"project-select", "nav:now", "nav:work", "nav:audit", "nav:stats", "nav:replay",
		"refresh-toggle", "refresh-now", "language:en", "language:zh",
	})
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("restoring redesign viewport: %v", err)
	}

	// Keyboard activation of the skip link.
	redesignFocusStart(t, ctx)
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
	beforeRequests := log.waitIdle(t, 10*time.Second, "accessibility initial requests")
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

type redesignHeaderLayout struct {
	ProjectIssues     []string `json:"projectIssues"`
	ControlIssues     []string `json:"controlIssues"`
	FontIssues        []string `json:"fontIssues"`
	TargetIssues      []string `json:"targetIssues"`
	OverlapIssues     []string `json:"overlapIssues"`
	TruncatedLinks    []string `json:"truncatedLinks"`
	SelectPresent     bool     `json:"selectPresent"`
	StatusTimeDisplay string   `json:"statusTimeDisplay"`
	StatusTimeWidth   float64  `json:"statusTimeWidth"`
	StatusTimeText    string   `json:"statusTimeText"`
	StatusTimeTitle   string   `json:"statusTimeTitle"`
	StatusTimeClipped bool     `json:"statusTimeClipped"`
	StatusTimeVisible bool     `json:"statusTimeVisible"`
	StatusVisible     bool     `json:"statusVisible"`

	Header dashboard.RedesignHeaderInvariants `json:"header"`
}

type redesignFocusControl struct {
	Key           string    `json:"key"`
	FocusVisible  bool      `json:"focusVisible"`
	OutlineStyle  string    `json:"outlineStyle"`
	OutlineWidth  float64   `json:"outlineWidth"`
	OutlineOffset float64   `json:"outlineOffset"`
	OutlineColor  string    `json:"outlineColor"`
	Rect          []float64 `json:"rect"`
	Clipped       string    `json:"clipped"`
}

func redesignFocusStart(t *testing.T, ctx context.Context) {
	t.Helper()
	ok := redesignEval[bool](t, ctx, `(() => {
		if (document.activeElement && typeof document.activeElement.blur === "function") {
			document.activeElement.blur();
		}
		const body = document.body;
		const previous = body.getAttribute("tabindex");
		body.setAttribute("tabindex", "-1");
		body.focus();
		if (previous === null) {
			body.removeAttribute("tabindex");
		} else {
			body.setAttribute("tabindex", previous);
		}
		return document.activeElement === body;
	})()`)
	if !ok {
		t.Fatal("failed to move focus to document body")
	}
}

func redesignTabHeaderControls(t *testing.T, ctx context.Context, count int) []redesignFocusControl {
	t.Helper()
	redesignFocusStart(t, ctx)
	out := make([]redesignFocusControl, 0, count)
	for step := 0; step < count+4 && len(out) < count; step++ {
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent("	")); err != nil {
			t.Fatalf("pressing Tab: %v", err)
		}
		info := redesignEval[redesignFocusControl](t, ctx, `(() => {
			const element = document.activeElement;
			if (!element) return { key: "" };
			const style = getComputedStyle(element);
			const rect = element.getBoundingClientRect();
			let clipped = "";
			let ancestor = element.parentElement;
			while (ancestor && ancestor !== document.body) {
				const ancestorStyle = getComputedStyle(ancestor);
				const clipping = ["hidden", "auto", "scroll", "clip"];
				if (clipping.includes(ancestorStyle.overflowX) || clipping.includes(ancestorStyle.overflowY)) {
					clipped = (ancestor.className || ancestor.tagName || "").toString();
					break;
				}
				ancestor = ancestor.parentElement;
			}
			return {
				key: element.getAttribute("data-focus-key") || "",
				focusVisible: element.matches(":focus-visible"),
				outlineStyle: style.outlineStyle,
				outlineWidth: parseFloat(style.outlineWidth) || 0,
				outlineOffset: parseFloat(style.outlineOffset),
				outlineColor: style.outlineColor,
				rect: [rect.left, rect.top, rect.right, rect.bottom],
				clipped,
			};
		})()`)
		if info.Key == "skip-link" {
			continue
		}
		out = append(out, info)
	}
	return out
}

func redesignAssertHeaderWidths(t *testing.T, ctx context.Context, expectedKeys []string) {
	t.Helper()
	for _, width := range []int{360, 400, 521, 760, 820, 1100, 1101, 1150, 1200, 1440} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		redesignSettleFrames(t, ctx)
		layout := redesignEval[redesignHeaderLayout](t, ctx, "(() => {"+dashboard.RedesignHeaderInvariantsJS+`
			const header = document.querySelector("header.topbar");
			const clippingAncestor = (element) => {
				let ancestor = element.parentElement;
				const clipping = ["hidden", "auto", "scroll", "clip"];
				while (ancestor && ancestor !== header) {
					const style = getComputedStyle(ancestor);
					if (clipping.includes(style.overflowX) || clipping.includes(style.overflowY)) {
						return (ancestor.className || ancestor.tagName || "").toString();
					}
					ancestor = ancestor.parentElement;
				}
				return "";
			};
			const issueFor = (element) => {
				const label = element.getAttribute("data-focus-key") || element.tagName.toLowerCase();
				const rect = element.getBoundingClientRect();
				if (rect.width <= 0 || rect.height <= 0 ||
					rect.left < 4 || rect.right > window.innerWidth - 4 ||
					rect.top < 0 || rect.bottom > window.innerHeight - 4) {
					return "rect:" + label + ":" + JSON.stringify([rect.left, rect.top, rect.right, rect.bottom]);
				}
				const clipped = clippingAncestor(element);
				if (clipped !== "") {
					return "clip:" + label + ":" + clipped;
				}
				return "";
			};
			const projectIssues = [];
			for (const element of Array.from(document.querySelectorAll("#projects a, #projects select"))) {
				const issue = issueFor(element);
				if (issue !== "") projectIssues.push(issue);
			}
			const controlIssues = [];
			for (const element of Array.from(document.querySelectorAll("#projects a, #projects select, #views a, #refresh-toggle, #refresh-now, #language button"))) {
				const issue = issueFor(element);
				if (issue !== "") controlIssues.push(issue);
			}
			const truncatedLinks = [];
			for (const link of Array.from(document.querySelectorAll("#projects .nav-link"))) {
				const label = (link.textContent || "").trim();
				if (label.length > 0 && label.length < 22 && link.scrollWidth > link.clientWidth + 1) {
					truncatedLinks.push(label + ":" + link.scrollWidth + ">" + link.clientWidth);
				}
			}
			const statusTime = document.getElementById("status-time");
			const statusTimeStyle = statusTime ? getComputedStyle(statusTime) : null;
			const statusTimeRect = statusTime ? statusTime.getBoundingClientRect() : { width: 0, height: 0, left: 0, right: 0, top: 0, bottom: 0 };
			const status = document.getElementById("status");
			const statusStyle = status ? getComputedStyle(status) : null;
			const statusRect = status ? status.getBoundingClientRect() : { width: 0, height: 0, left: 0, right: 0, top: 0, bottom: 0 };
			const headerRect = header.getBoundingClientRect();
			const clipRectSet = (value) => Boolean(value && value !== "auto" && value !== "none");
			const clippedStyle = (nodeStyle) => Boolean(nodeStyle && (
				(nodeStyle.clipPath && nodeStyle.clipPath !== "none") ||
				clipRectSet(nodeStyle.clip) ||
				(nodeStyle.position === "absolute" && nodeStyle.overflow === "hidden" &&
					parseFloat(nodeStyle.width) <= 1) ||
				nodeStyle.display === "none" || nodeStyle.visibility === "hidden"));
			const ancestorClip = (element) => {
				let ancestor = element ? element.parentElement : null;
				const clipping = ["hidden", "auto", "scroll", "clip"];
				while (ancestor && ancestor !== header) {
					const ancestorStyle = getComputedStyle(ancestor);
					if (clipping.includes(ancestorStyle.overflowX) || clipping.includes(ancestorStyle.overflowY) ||
						(ancestorStyle.clipPath && ancestorStyle.clipPath !== "none") ||
						clipRectSet(ancestorStyle.clip)) {
						return (ancestor.className || ancestor.tagName || "").toString();
					}
					ancestor = ancestor.parentElement;
				}
				return "";
			};
			const statusTimeClipped = clippedStyle(statusTimeStyle) || ancestorClip(statusTime) !== "";
			const statusTimeVisible = !statusTimeClipped && Boolean(statusTimeStyle) &&
				statusTimeStyle.display !== "none" && statusTimeRect.width > 0 && statusTimeRect.height > 0 &&
				statusTimeRect.right <= window.innerWidth - 3.5 && statusTimeRect.left >= 3.5 &&
				statusTimeRect.top >= headerRect.top && statusTimeRect.bottom <= headerRect.bottom &&
				statusTimeRect.left >= headerRect.left && statusTimeRect.right <= headerRect.right;
			const statusVisible = Boolean(statusStyle) && !clippedStyle(statusStyle) &&
				ancestorClip(status) === "" && statusRect.width > 0 && statusRect.height > 0 &&
				statusRect.left >= 3.5 && statusRect.right <= window.innerWidth - 3.5 &&
				statusRect.top >= 3.5 && statusRect.bottom <= window.innerHeight - 3.5;
			const realControls = Array.from(document.querySelectorAll(
				"#projects a, #projects select, #views a, #refresh-toggle, #refresh-now, #language button, .brand"
			)).filter((element) => {
				const elementStyle = getComputedStyle(element);
				const rect = element.getBoundingClientRect();
				return elementStyle.display !== "none" && elementStyle.visibility !== "hidden" &&
					rect.width > 0 && rect.height > 0;
			});
			const fontIssues = [];
			for (const element of Array.from(document.querySelectorAll(
				"header .brand, #projects .nav-link, #projects .project-only, #projects select, #views .nav-link, .badge, #status, #status-time, .tool, .tool-label, .seg"
			))) {
				const elementStyle = getComputedStyle(element);
				const rect = element.getBoundingClientRect();
				if (elementStyle.display === "none" || (rect.width === 0 && rect.height === 0)) {
					continue;
				}
				const size = parseFloat(elementStyle.fontSize);
				if (!Number.isFinite(size) || size < 12) {
					fontIssues.push((element.id || element.className || element.tagName) + ":" + elementStyle.fontSize);
				}
			}
			const targetIssues = [];
			const controlRects = [];
			for (const element of realControls) {
				const key = element.getAttribute("data-focus-key") || element.className || element.tagName;
				const rect = element.getBoundingClientRect();
				if (rect.width < 24 || rect.height < 32) {
					targetIssues.push(key + ":" + rect.width + "x" + rect.height);
				}
				controlRects.push({ key, left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom });
			}
			const overlapIssues = [];
			for (let i = 0; i < controlRects.length; i += 1) {
				for (let j = i + 1; j < controlRects.length; j += 1) {
					const first = controlRects[i];
					const second = controlRects[j];
					const sameRow = first.top < second.bottom - 0.75 && second.top < first.bottom - 0.75;
					if (sameRow && (first.left < second.right - 0.75 && second.left < first.right - 0.75)) {
						overlapIssues.push(first.key + "->" + second.key);
					}
				}
			}
			return {
				projectIssues,
				controlIssues,
				fontIssues,
				targetIssues,
				overlapIssues,
				truncatedLinks,
				selectPresent: Boolean(document.querySelector("#projects select.project-select")),
				statusTimeDisplay: statusTimeStyle ? statusTimeStyle.display : "",
				statusTimeWidth: statusTimeRect.width,
				statusTimeText: statusTime ? (statusTime.textContent || "") : "",
				statusTimeTitle: statusTime ? (statusTime.getAttribute("title") || "") : "",
				statusTimeClipped,
				statusTimeVisible,
				statusVisible,
				header: headerInvariants(),
			};
		})()`)
		for _, problem := range layout.Header.Problems() {
			t.Errorf("width %d header: %s", width, problem)
		}
		if !layout.SelectPresent && layout.Header.Rows != 1 {
			t.Errorf("width %d header with project links has %d rows, want one", width, layout.Header.Rows)
		}
		if len(layout.ProjectIssues) != 0 {
			t.Errorf("width %d project link/select clipping: %v", width, layout.ProjectIssues)
		}
		if len(layout.ControlIssues) != 0 {
			t.Errorf("width %d header control clipping: %v", width, layout.ControlIssues)
		}
		if len(layout.TruncatedLinks) != 0 {
			t.Errorf("width %d truncated project links: %v", width, layout.TruncatedLinks)
		}
		if len(layout.FontIssues) != 0 {
			t.Errorf("width %d header fonts below 12px: %v", width, layout.FontIssues)
		}
		if len(layout.TargetIssues) != 0 {
			t.Errorf("width %d header target sizes below 24x32: %v", width, layout.TargetIssues)
		}
		if len(layout.OverlapIssues) != 0 {
			t.Errorf("width %d header controls overlap: %v", width, layout.OverlapIssues)
		}
		if layout.StatusTimeText == "" || layout.StatusTimeTitle == "" {
			t.Errorf("width %d status time missing text %q title %q",
				width, layout.StatusTimeText, layout.StatusTimeTitle)
		}
		if !strings.HasSuffix(layout.StatusTimeText, " ago") || strings.Contains(strings.ToLower(layout.StatusTimeText), "updated") {
			t.Errorf("width %d status time text = %q, want a single age phrase", width, layout.StatusTimeText)
		}
		if !layout.StatusTimeVisible {
			t.Errorf("width %d status time visible %t clipped %t display %q width %.1f, want visibly shown",
				width, layout.StatusTimeVisible, layout.StatusTimeClipped,
				layout.StatusTimeDisplay, layout.StatusTimeWidth)
		}
		if !layout.StatusVisible {
			t.Errorf("width %d status is not visibly shown inside the viewport", width)
		}
		projectKeys := []string{}
		restKeys := []string{}
		for _, key := range expectedKeys {
			if strings.HasPrefix(key, "project") {
				projectKeys = append(projectKeys, key)
			} else {
				restKeys = append(restKeys, key)
			}
		}
		var wantKeys []string
		if layout.SelectPresent {
			wantKeys = append([]string{"project-select"}, restKeys...)
		} else {
			if len(projectKeys) == 1 && projectKeys[0] == "project-select" {
				t.Errorf("width %d expected project select but links are rendered", width)
			}
			wantKeys = append(projectKeys, restKeys...)
		}
		wantKeys = append([]string{"brand"}, wantKeys...)
		focus := redesignTabHeaderControls(t, ctx, len(wantKeys))
		if len(focus) != len(wantKeys) {
			t.Errorf("width %d header focus count = %d, want %d; got %+v", width, len(focus), len(wantKeys), focus)
			continue
		}
		for index, want := range wantKeys {
			got := focus[index]
			if got.Key != want {
				t.Errorf("width %d header focus %d = %q, want %q", width, index, got.Key, want)
				continue
			}
			if !got.FocusVisible || got.OutlineStyle == "none" || got.OutlineStyle == "" ||
				got.OutlineWidth < 2 || got.OutlineColor == "" || got.OutlineColor == "transparent" ||
				got.OutlineColor == "rgba(0, 0, 0, 0)" {
				t.Errorf("width %d focus outline for %s = visible %t style %q width %.1f color %q",
					width, got.Key, got.FocusVisible, got.OutlineStyle, got.OutlineWidth, got.OutlineColor)
			}
			if got.OutlineOffset > -2 {
				t.Errorf("width %d focus outline for %s offset %.1f, want inset so neighbors cannot occlude it",
					width, got.Key, got.OutlineOffset)
			}
			if len(got.Rect) != 4 || got.Rect[0] < 4 || got.Rect[2] > float64(width)-4 ||
				got.Rect[1] < 0 || got.Rect[3] > 896 {
				t.Errorf("width %d focused control %s rect = %v, want inside viewport", width, got.Key, got.Rect)
			}
			if got.Clipped != "" {
				t.Errorf("width %d focused control %s clipped by %q", width, got.Key, got.Clipped)
			}
		}
	}
}

// TestRedesignProjectLinksKeyboard verifies the real page with project links:
// header layout at all required widths, keyboard focus outlines and activation
// of project, view, refresh and language controls, and screen reader state.
func TestRedesignProjectLinksKeyboard(t *testing.T) {
	h := redesignHarness(t, false, "example/api", "example/app", "example/web")
	base := h.URL()
	ctx, log := redesignOpenPageWithNetwork(t, base, redesignLanguageScript("en-US"))
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("setting redesign viewport: %v", err)
	}
	redesignWaitStatus(t, ctx, 10*time.Second, "ok")
	redesignWait(t, ctx, 10*time.Second, "project links", `document.querySelectorAll("#projects a").length === 4`)
	projects := []string{"example/api", "example/app", "example/web"}
	redesignWaitForObserveAttempts(t, log, projects, 10*time.Second)
	redesignWait(t, ctx, 10*time.Second, "document complete", `document.readyState === "complete"`)
	redesignSettleFrames(t, ctx)
	log.waitIdle(t, 10*time.Second, "project links initial requests")

	links := redesignEval[struct {
		Keys    []string `json:"keys"`
		AllHref string   `json:"allHref"`
		Current string   `json:"current"`
		Select  bool     `json:"select"`
	}](t, ctx, `(() => {
		const anchors = Array.from(document.querySelectorAll("#projects a"));
		const current = anchors.find((node) => node.getAttribute("aria-current") === "page");
		return {
			keys: anchors.map((node) => node.getAttribute("data-focus-key") || ""),
			allHref: anchors[0]?.getAttribute("href") || "",
			current: current?.getAttribute("data-focus-key") || "",
			select: Boolean(document.querySelector("#projects select")),
		};
	})()`)
	wantKeys := []string{"project:all", "project:example/api", "project:example/app", "project:example/web"}
	if strings.Join(links.Keys, "|") != strings.Join(wantKeys, "|") || links.AllHref != "./" ||
		links.Current != "project:all" || links.Select {
		t.Errorf("project links = %+v, want keys %v with all current and no select", links, wantKeys)
	}

	redesignAssertHeaderWidths(t, ctx, []string{
		"project:all", "project:example/api", "project:example/app", "project:example/web",
		"nav:now", "nav:work", "nav:audit", "nav:stats", "nav:replay",
		"refresh-toggle", "refresh-now", "language:en", "language:zh",
	})
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1400, 900)); err != nil {
		t.Fatalf("restoring redesign viewport: %v", err)
	}

	// Activate a project link with Enter; focus and canonical URL update.
	fleetBefore, reportBefore := redesignObserveCounts(log, "example/web")
	redesignEval[bool](t, ctx, `(() => {
		document.querySelector('#projects [data-focus-key="project:example/web"]').focus();
		return document.activeElement?.getAttribute("data-focus-key") === "project:example/web";
	})()`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("activating project link: %v", err)
	}
	redesignWait(t, ctx, 10*time.Second, "keyboard project switch", `(() => {
		const params = new URLSearchParams(window.location.search);
		return params.get("project") === "example/web" && document.getElementById("status")?.dataset.state === "ok" &&
			document.querySelector('#projects [data-focus-key="project:example/web"]')?.getAttribute("aria-current") === "page" &&
			document.activeElement?.getAttribute("data-focus-key") === "project:example/web";
	})()`)
	log.waitFor(t, 10*time.Second, "keyboard project dashboard response", func(requests []redesignNetRequest, pending int) bool {
		return pending == 0 && redesignCountResponses(requests, "/api/v1/dashboard?project=example%2Fweb", http.StatusOK) >= 1
	})
	log.waitFor(t, 10*time.Second, "keyboard project observe attempts", func(requests []redesignNetRequest, pending int) bool {
		if pending != 0 {
			return false
		}
		fleet, report := 0, 0
		for _, request := range requests {
			if request.Status == 0 {
				continue
			}
			if strings.Contains(request.URL, "/api/v1/observe/trains?project=") {
				if project, err := urlQueryProject(request.URL); err == nil && project == "example/web" {
					fleet++
				}
			}
			if strings.Contains(request.URL, "/api/v1/observe/report?project=") {
				if project, err := urlQueryProject(request.URL); err == nil && project == "example/web" {
					report++
				}
			}
		}
		return fleet > fleetBefore && report > reportBefore
	})

	// Activate a view tab with Enter without fetching new data.
	dashboardBefore := redesignCountPageRequests(log.snapshot())
	redesignEval[bool](t, ctx, `(() => {
		document.querySelector('#views [data-focus-key="nav:audit"]').focus();
		return true;
	})()`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("activating view tab: %v", err)
	}
	redesignWait(t, ctx, 5*time.Second, "keyboard view switch", `(() => {
		const params = new URLSearchParams(window.location.search);
		return params.get("project") === "example/web" && params.get("view") === "audit" &&
			document.querySelector('#views [data-focus-key="nav:audit"]')?.getAttribute("aria-current") === "page" &&
			document.activeElement?.getAttribute("data-focus-key") === "nav:audit";
	})()`)
	redesignSettleFrames(t, ctx)
	log.waitIdle(t, 10*time.Second, "keyboard view switch requests")
	if got := redesignCountPageRequests(log.snapshot()); got != dashboardBefore {
		t.Errorf("keyboard view switch made %d new requests, want 0", got-dashboardBefore)
	}

	// Toggle refresh with Space and verify pressed/status updates.
	redesignEval[bool](t, ctx, `(() => {
		document.getElementById("refresh-toggle").focus();
		return document.activeElement?.id === "refresh-toggle";
	})()`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(" ")); err != nil {
		t.Fatalf("pausing refresh with Space: %v", err)
	}
	redesignWait(t, ctx, 5*time.Second, "keyboard pause", `document.getElementById("refresh-toggle").getAttribute("aria-pressed") === "true" &&
		document.getElementById("status").dataset.state === "paused" && document.getElementById("status").textContent === "Paused" &&
		document.activeElement?.id === "refresh-toggle"`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(" ")); err != nil {
		t.Fatalf("resuming refresh with Space: %v", err)
	}
	redesignWait(t, ctx, 5*time.Second, "keyboard resume", `document.getElementById("refresh-toggle").getAttribute("aria-pressed") === "false" &&
		document.getElementById("status").dataset.state === "ok" && document.getElementById("status").textContent === "Updated"`)

	// Switch language with Enter; state, focus and request counts stay stable.
	requestsBeforeLanguage := redesignCountPageRequests(log.snapshot())
	redesignEval[bool](t, ctx, `(() => {
		document.querySelector('#language [data-focus-key="language:zh"]').focus();
		return true;
	})()`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("activating Chinese language button: %v", err)
	}
	redesignWait(t, ctx, 5*time.Second, "keyboard Chinese switch", `document.documentElement.lang === "zh-CN" &&
		document.getElementById("status").textContent === "已更新" &&
		document.querySelector('#language [data-focus-key="language:zh"]').getAttribute("aria-pressed") === "true" &&
		document.activeElement?.getAttribute("data-focus-key") === "language:zh"`)
	redesignSettleFrames(t, ctx)
	log.waitIdle(t, 10*time.Second, "keyboard language switch requests")
	if got := redesignCountPageRequests(log.snapshot()); got != requestsBeforeLanguage {
		t.Errorf("keyboard language switch made %d new requests, want 0", got-requestsBeforeLanguage)
	}
	missing := redesignEval[[]string](t, ctx, `(async () => {
		const i18n = await import("/shared/i18n.js");
		return Array.from(i18n.missingKeys()).sort();
	})()`)
	if len(missing) != 0 {
		t.Errorf("missing keys after keyboard language switch = %v", missing)
	}
	redesignEval[bool](t, ctx, `(() => {
		document.querySelector('#language [data-focus-key="language:en"]').focus();
		return true;
	})()`)
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("activating English language button: %v", err)
	}
	redesignWait(t, ctx, 5*time.Second, "keyboard English switch", `document.documentElement.lang === "en" &&
		document.getElementById("status").textContent === "Updated"`)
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
