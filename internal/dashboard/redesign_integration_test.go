package dashboard_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/vislake/speed/pkg/core/coretest"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

const redesignIntegrationProject = "example/app"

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

	Type      network.ResourceType
	Initiator network.InitiatorType
}

// sentByPage reports whether the document or a navigation of its frame started
// the request. Full Chrome fetches the page icon on its own, initiator "other".
func (r redesignNetRequest) sentByPage() bool {
	return r.Initiator != network.InitiatorTypeOther || r.Type == network.ResourceTypeDocument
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
			Type:   event.Type,
		}
		if event.Initiator != nil {
			request.Initiator = event.Initiator.Type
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

// sentByPageCount counts the requests the page itself sent.
func (l *redesignNetLog) sentByPageCount() int {
	n := 0
	for _, request := range l.snapshot() {
		if request.sentByPage() {
			n++
		}
	}
	return n
}

func (l *redesignNetLog) waitFor(t *testing.T, timeout time.Duration, what string, match func([]redesignNetRequest, int) bool) []redesignNetRequest {
	t.Helper()
	deadline := time.NewTimer(coretest.Scale(timeout))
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
	limit := coretest.Scale(timeout)
	waitCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	last := "no evaluation finished before the limit"
	for {
		matched, err := chromedp.Run(waitCtx, chromedp.Evaluate[bool](expr, chromedp.EvalAwaitPromise))
		if err == nil && matched {
			return
		}
		if waitCtx.Err() != nil {
			t.Fatalf("timed out waiting for %s (limit %v): %s", what, limit, last)
		}
		if err != nil {
			last = fmt.Sprintf("last evaluation error: %v", err)
		} else {
			last = "last evaluation returned false"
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

func redesignHarness(t *testing.T, projects ...string) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t,
		testkit.WithTrain(),
		testkit.WithConfig(func(c *host.Config) {
			c.Observe.Enabled = true
			c.Observe.Metrics = false
		}),
	)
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
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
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
	capture := redesignEval[struct {
		Initialized bool                   `json:"initialized"`
		Violations  []redesignCSPViolation `json:"violations"`
		Errors      []string               `json:"errors"`
	}](t, ctx, `(() => ({
		initialized: Array.isArray(window.__redesignCSPViolations) && Array.isArray(window.__redesignConsoleErrors),
		violations: Array.isArray(window.__redesignCSPViolations) ? window.__redesignCSPViolations.slice() : [],
		errors: Array.isArray(window.__redesignConsoleErrors) ? window.__redesignConsoleErrors.slice() : [],
	}))()`)
	if !capture.Initialized {
		t.Fatal("redesign CSP or console capture was not initialized")
	}
	if len(capture.Violations) != 0 {
		t.Errorf("redesign CSP violations = %+v, want none", capture.Violations)
	}
	if len(capture.Errors) != 0 {
		t.Errorf("redesign console errors = %v, want none", capture.Errors)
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
	Lang           string   `json:"lang"`
	StatusState    string   `json:"statusState"`
	StatusText     string   `json:"statusText"`
	PausedPressed  string   `json:"pausedPressed"`
	CurrentView    string   `json:"currentView"`
	NowTab         string   `json:"nowTab"`
	ProjectValue   string   `json:"projectValue"`
	ProjectOptions []string `json:"projectOptions"`
	MissingKeys    []string `json:"missingKeys"`
	ContentText    string   `json:"contentText"`
	CardTitles     []string `json:"cardTitles"`
	Title          string   `json:"title"`
}

func redesignReadShell(t *testing.T, ctx context.Context) redesignShellState {
	t.Helper()
	return redesignEval[redesignShellState](t, ctx, `(async () => {
		const i18n = await import("/shared/i18n.js");
		const status = document.getElementById("status");
		const select = document.querySelector("#projects select.project-select");
		const nowTab = document.querySelector('#views [data-focus-key="nav:now"]');
		return {
			lang: document.documentElement.lang,
			statusState: status ? status.dataset.state || "" : "",
			statusText: status ? (status.textContent || "").trim() : "",
			pausedPressed: document.getElementById("refresh-toggle")?.getAttribute("aria-pressed") || "",
			currentView: document.querySelector('#views [aria-current="page"]')?.getAttribute("data-focus-key") || "",
			nowTab: nowTab ? Array.from(nowTab.childNodes)
				.filter((child) => child.nodeType === Node.TEXT_NODE)
				.map((child) => child.textContent || "")
				.join("")
				.trim() : "",
			projectValue: select ? select.value : "",
			projectOptions: select ? Array.from(select.options).map((option) => option.textContent || "") : [],
			missingKeys: Array.from(i18n.missingKeys()).sort(),
			contentText: (document.getElementById("content")?.textContent || "").trim(),
			cardTitles: Array.from(document.querySelectorAll("#content .card-text")).map((node) => node.textContent || ""),
			title: document.title,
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

// TestRedesignIntegration verifies the real page against the real host with the
// dashboard and observe services: it boots with the seeded ledger using only
// same-origin GET requests, and a language switch keeps the project, view, pause,
// focus, scroll and address without new requests while recorded text stays
// verbatim.
func TestRedesignIntegration(t *testing.T) {
	h := redesignHarness(t, redesignIntegrationProjects...)
	redesignSeedData(t, h)
	base := h.URL()

	ctx, log := redesignOpenPageWithNetwork(t, base, redesignLanguageScript("en-US"))
	redesignWaitStatus(t, ctx, 10*time.Second, "ok")
	redesignWait(t, ctx, 10*time.Second, "project dropdown", `Boolean(document.querySelector("#projects select.project-select"))`)
	redesignWaitForObserveResponses(t, log, redesignIntegrationProjects, 10*time.Second)
	redesignWait(t, ctx, 10*time.Second, "document complete", `document.readyState === "complete"`)
	redesignSettleFrames(t, ctx)
	log.waitIdle(t, 10*time.Second, "initial page load requests")

	shell := redesignReadShell(t, ctx)
	if shell.Lang != "en" || shell.StatusState != "ok" || shell.StatusText != "Updated" {
		t.Errorf("initial shell = lang %q state %q text %q, want en/ok/Updated",
			shell.Lang, shell.StatusState, shell.StatusText)
	}
	if len(shell.ProjectOptions) != 6 || shell.ProjectOptions[0] != "All projects (5)" {
		t.Errorf("project dropdown options = %v, want All projects (5) and five projects", shell.ProjectOptions)
	}
	if !strings.Contains(shell.ContentText, "Needs you") ||
		!strings.Contains(shell.ContentText, "Cannot reach the service") {
		t.Errorf("#content should render the Now view with the seeded pending item, got %q", shell.ContentText)
	}
	if shell.Title != "(1) devflow Dashboard" {
		t.Errorf("document title = %q, want (1) devflow Dashboard with one pending item", shell.Title)
	}
	if len(shell.MissingKeys) != 0 {
		t.Errorf("missing Chinese keys on initial render = %v", shell.MissingKeys)
	}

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
	redesignWait(t, ctx, 10*time.Second, "work view and pause", `window.location.search === "?project=example%2Fapp&view=work" && document.getElementById("refresh-toggle").getAttribute("aria-pressed") === "true"`)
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
	if before.StatusState != "paused" || before.StatusText != "Paused" || before.PausedPressed != "true" {
		t.Fatalf("paused state before language switch = state %q text %q pressed %q",
			before.StatusState, before.StatusText, before.PausedPressed)
	}
	requestsBefore := len(log.snapshot())
	locationBefore := redesignEval[string](t, ctx, `window.location.href`)

	redesignEval[bool](t, ctx, `(() => {
		document.querySelector('#language [data-focus-key="language:zh"]').click();
		return true;
	})()`)
	redesignWait(t, ctx, 10*time.Second, "Chinese header", `document.documentElement.lang === "zh-CN" && document.getElementById("status").textContent === "已暂停"`)
	redesignSettleFrames(t, ctx)
	zh := redesignReadShell(t, ctx)
	if zh.Lang != "zh-CN" || zh.StatusState != "paused" || zh.StatusText != "已暂停" || zh.PausedPressed != "true" {
		t.Errorf("Chinese shell = lang %q state %q status %q pressed %q, want zh-CN and still paused",
			zh.Lang, zh.StatusState, zh.StatusText, zh.PausedPressed)
	}
	if zh.CurrentView != "nav:work" || zh.ProjectValue != "example/app" {
		t.Errorf("view and project after language switch = %q / %q, want nav:work / example/app", zh.CurrentView, zh.ProjectValue)
	}
	if zh.NowTab != "当前" || !slices.Equal(zh.CardTitles, []string{"Now"}) {
		t.Errorf("Now tab %q and recorded card titles %v, want 当前 and the untranslated ledger title Now", zh.NowTab, zh.CardTitles)
	}
	if len(zh.MissingKeys) != 0 {
		t.Errorf("missing Chinese keys after language switch = %v", zh.MissingKeys)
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
	if stored := redesignEval[string](t, ctx, `window.localStorage.getItem("devflow.dashboard.locale") || ""`); stored != "zh" {
		t.Errorf("stored locale = %q, want zh", stored)
	}
	redesignAssertRequests(t, base, log.snapshot())
	redesignAssertClean(t, ctx)
}
