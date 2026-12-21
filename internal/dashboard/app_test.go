package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type appRequest struct {
	method   string
	path     string
	rawQuery string
	query    url.Values
	header   http.Header
	replies  chan appReply
}

type appReply struct {
	status      int
	contentType string
	body        []byte
	abort       bool
}

const observePathPrefix = "/api/v1/observe/"

type scriptedAPI struct {
	requests        chan appRequest
	observeRequests chan appRequest
	cancelled       chan appRequest
	observeScripted atomic.Bool
	observeSeen     atomic.Int32
	dropping        atomic.Bool
}

func newScriptedAPI() *scriptedAPI {
	return &scriptedAPI{
		requests:        make(chan appRequest, 64),
		observeRequests: make(chan appRequest, 64),
		cancelled:       make(chan appRequest, 64),
	}
}

func (a *scriptedAPI) recordCancelled(req appRequest) {
	select {
	case a.cancelled <- req:
	default:
	}
}

// scriptObserve routes observe requests through observeRequests so tests can
// script FleetView, ReportView and TrainView responses. Without it observe
// paths return 404 immediately, matching an observe-disabled deployment.
func (a *scriptedAPI) scriptObserve() {
	a.observeScripted.Store(true)
}

func (a *scriptedAPI) observeRequestCount() int32 {
	return a.observeSeen.Load()
}

func dropHTTPConnection(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

func (a *scriptedAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	observe := strings.HasPrefix(r.URL.Path, observePathPrefix)
	if observe {
		a.observeSeen.Add(1)
		if !a.observeScripted.Load() {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"urn:devflow:not-found","detail":"observe is not enabled"}`))
			return
		}
	}
	if a.dropping.Load() {
		dropHTTPConnection(w)
		return
	}
	req := appRequest{
		method:   r.Method,
		path:     r.URL.Path,
		rawQuery: r.URL.RawQuery,
		query:    r.URL.Query(),
		header:   r.Header.Clone(),
		replies:  make(chan appReply, 1),
	}
	target := a.requests
	if observe {
		target = a.observeRequests
	}
	select {
	case target <- req:
	case <-r.Context().Done():
		a.recordCancelled(req)
		return
	}
	var reply appReply
	select {
	case reply = <-req.replies:
	case <-r.Context().Done():
		a.recordCancelled(req)
		return
	}
	if reply.abort {
		dropHTTPConnection(w)
		return
	}
	if reply.contentType != "" {
		w.Header().Set("Content-Type", reply.contentType)
	}
	if reply.status == 0 {
		reply.status = http.StatusOK
	}
	w.WriteHeader(reply.status)
	_, _ = w.Write(reply.body)
}

type appLink struct {
	Href     string `json:"href"`
	Text     string `json:"text"`
	Current  string `json:"current"`
	FocusKey string `json:"focusKey"`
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

func openAppPage(t *testing.T, api http.Handler, location string, opts ...browser.Option) (context.Context, string) {
	t.Helper()
	return openAppPageAt(t, servePage(t, api), location, opts...)
}

func openAppPageAt(t *testing.T, base, location string, opts ...browser.Option) (context.Context, string) {
	t.Helper()
	return openAppPageAtWithSetup(t, base, location, opts)
}

const appTestTimezone = "UTC"

func appLocalTime(rfc string) string {
	parsed, err := time.Parse(time.RFC3339, rfc)
	if err != nil {
		panic(fmt.Sprintf("invalid test timestamp %q: %v", rfc, err))
	}
	return parsed.UTC().Format("2006-01-02 15:04:05") + " UTC+00:00"
}

func openAppPageAtWithSetup(t *testing.T, base, location string, opts []browser.Option, actions ...chromedp.Action[chromedp.Void]) (context.Context, string) {
	t.Helper()
	allOpts := append([]browser.Option{browser.WithManualTimers()}, opts...)
	ctx := browser.New(t, allOpts...)
	steps := append([]chromedp.Action[chromedp.Void]{installFetchCounter(), homepageTimezoneAction(appTestTimezone)}, actions...)
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("failed to install page script: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+location)); err != nil {
		t.Fatalf("failed to open page: %v", err)
	}
	return ctx, base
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

func setAppClock(t *testing.T, ctx context.Context, at time.Time) {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { window.sessionStorage.setItem(%s, %s); return true; })()`,
		jsLiteral(appClockStorageKey),
		strconv.FormatInt(at.UnixMilli(), 10),
	)
	if !evalValue[bool](t, ctx, expr) {
		t.Fatal("failed to set fake clock time")
	}
}

const appLastReloadStorageKey = "devflow.dashboard.last-reload-at"

func seedAppLastReloadOnce(at time.Time) chromedp.Action[chromedp.Void] {
	value := strconv.FormatInt(at.UnixMilli(), 10)
	source := fmt.Sprintf(`(() => {
  const marker = "devflow.testkit.last-reload-seeded";
  try {
    if (window.sessionStorage.getItem(marker) !== null) {
      return;
    }
    window.sessionStorage.setItem(marker, "1");
    window.sessionStorage.setItem(%s, %s);
  } catch (_) {}
})();`, jsLiteral(appLastReloadStorageKey), value)
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func resetAppStatusState(t *testing.T, ctx context.Context) {
	t.Helper()
	if !evalValue[bool](t, ctx, `(() => {
		const status = document.getElementById("status");
		if (!status) return false;
		status.dataset.state = "loading";
		return true;
	})()`) {
		t.Fatal("failed to reset status state")
	}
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

func waitAppRequest(t *testing.T, api *scriptedAPI) appRequest {
	t.Helper()
	select {
	case req := <-api.requests:
		return req
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the page to make a request")
		return appRequest{}
	}
}

// waitAppRequestOrState returns the next dashboard request if the page sends
// one before reaching state, and reports false once the page is in state.
func waitAppRequestOrState(t *testing.T, ctx context.Context, api *scriptedAPI, state string, timeout time.Duration) (appRequest, bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	expr := fmt.Sprintf(
		`(() => { const node = document.getElementById("status"); return Boolean(node && node.dataset.state === %s); })()`,
		jsLiteral(state),
	)
	for {
		select {
		case req := <-api.requests:
			return req, true
		default:
		}
		if matched, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expr)); err == nil && matched {
			return appRequest{}, false
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for state %s or a new read request", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertNoAppRequest(t *testing.T, ctx context.Context, before int) {
	t.Helper()
	if after := appFetch(t, ctx).Count; after != before {
		t.Fatalf("the page made a new read after advancing: fetch count went from %d to %d", before, after)
	}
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

func waitAppObserveSettled(t *testing.T, ctx context.Context, count int) appFetchState {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { const state = globalThis.__devflowFetchCounter; return Boolean(state && state.observeCount === %d && state.observeSettled === %d); })()`,
		count, count,
	)
	waitAppCondition(t, ctx, expr)
	return appFetch(t, ctx)
}

func settleAppFrames(t *testing.T, ctx context.Context) {
	t.Helper()
	evalValue[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)
}

func replyApp(t *testing.T, req appRequest, status int, contentType string, body []byte) {
	t.Helper()
	if req.replies == nil {
		t.Fatal("request has no reply channel")
	}
	select {
	case req.replies <- appReply{status: status, contentType: contentType, body: body}:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out sending reply to page")
	}
}

func abortApp(t *testing.T, api *scriptedAPI, req appRequest) {
	t.Helper()
	if req.replies == nil {
		t.Fatal("request has no reply channel")
	}
	api.dropping.Store(true)
	select {
	case req.replies <- appReply{abort: true}:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out sending abort notice to page")
	}
}

func replySample(t *testing.T, req appRequest, name string) {
	t.Helper()
	replyApp(t, req, http.StatusOK, "application/json", sample(t, name))
}

func assertDashboardRequest(t *testing.T, req appRequest, rawQuery string) {
	t.Helper()
	if req.method != http.MethodGet {
		t.Errorf("request method = %q, want GET", req.method)
	}
	if req.path != "/api/v1/dashboard" {
		t.Errorf("request path = %q, want /api/v1/dashboard", req.path)
	}
	if req.rawQuery != rawQuery {
		t.Errorf("request query = %q, want %q", req.rawQuery, rawQuery)
	}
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

func waitAppStatusContains(t *testing.T, ctx context.Context, part string) {
	t.Helper()
	expr := fmt.Sprintf(
		`(() => { const text = %s; return Boolean(text !== null && text.includes(%s)); })()`,
		appStatusTextExpr(), jsLiteral(part),
	)
	waitAppCondition(t, ctx, expr)
}

const incompleteStatusMessage = "The page did not load completely; it will reload automatically"

func waitAppIncompleteStatus(t *testing.T, ctx context.Context) {
	t.Helper()
	waitAppState(t, ctx, "incomplete")
	if live := appStatusLiveText(t, ctx); live != incompleteStatusMessage {
		t.Errorf("live region text in incomplete state = %q, want %q", live, incompleteStatusMessage)
	}
	status := queryStatusText(t, ctx)
	assertContains(t, status, incompleteStatusMessage, "incomplete state")
	assertNotContains(t, status, "Cannot reach the service", "incomplete state")
}

func sampleDocument(t *testing.T, name string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(sample(t, name), &doc); err != nil {
		t.Fatalf("failed to parse sample %s: %v", name, err)
	}
	return doc
}

func marshalDocument(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("failed to encode test sample: %v", err)
	}
	return data
}

func appSampleWithNow(t *testing.T, now, question string) []byte {
	t.Helper()
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = now
	if question != "" {
		waiting, ok := doc["waiting"].([]any)
		if !ok || len(waiting) == 0 {
			t.Fatal("walkthrough sample has no waiting entry")
		}
		first, ok := waiting[0].(map[string]any)
		if !ok {
			t.Fatal("walkthrough sample waiting entry is invalid")
		}
		first["question"] = question
	}
	return marshalDocument(t, doc)
}

func rewriteSampleProject(value any, project string) {
	switch typed := value.(type) {
	case map[string]any:
		if _, ok := typed["project"].(string); ok {
			typed["project"] = project
		}
		for _, child := range typed {
			rewriteSampleProject(child, project)
		}
	case []any:
		for _, child := range typed {
			rewriteSampleProject(child, project)
		}
	}
}

func appSampleProjectWithNow(t *testing.T, project, now, question string) []byte {
	t.Helper()
	doc := sampleDocument(t, "walkthrough")
	rewriteSampleProject(doc, project)
	doc["projects"] = []any{project}
	doc["now"] = now
	if question != "" {
		waiting := doc["waiting"].([]any)
		waiting[0].(map[string]any)["question"] = question
	}
	return marshalDocument(t, doc)
}

func appUnexpectedEmptyMarkers(t *testing.T, ctx context.Context) int {
	t.Helper()
	return evalValue[int](t, ctx, `Array.from(document.querySelectorAll('main section [data-empty]'))
		.filter((el) => !el.matches('#units .unit-column > [data-empty]')).length`)
}

func appStatusTextExpr() string {
	return `(() => {
		const status = document.getElementById("status");
		if (!status) return null;
		let text = status.textContent || "";
		const time = document.getElementById("status-time");
		if (time && !status.contains(time)) {
			text += " " + (time.textContent || "");
		}
		return text;
	})()`
}

func queryStatusText(t *testing.T, ctx context.Context) string {
	t.Helper()
	value := evalValue[*string](t, ctx, appStatusTextExpr())
	if value == nil {
		t.Fatal("cannot find #status")
	}
	return *value
}

func appStatusLiveText(t *testing.T, ctx context.Context) string {
	t.Helper()
	return evalValue[string](t, ctx, `(() => {
		const status = document.getElementById("status");
		if (!status) return "";
		const live = status.querySelector('[role="status"], [aria-live]');
		return (live || status).textContent || "";
	})()`)
}

func installConsoleErrorCapture(t *testing.T, ctx context.Context) {
	t.Helper()
	evalValue[bool](t, ctx, `(() => {
		window.__appConsoleErrors = [];
		window.__appOrigConsoleError = console.error.bind(console);
		console.error = (...args) => {
			window.__appConsoleErrors.push(args.map((arg) => {
				if (arg instanceof Error) return arg.name + ": " + arg.message;
				return String(arg);
			}).join(" "));
			window.__appOrigConsoleError(...args);
		};
		return true;
	})()`)
}

func appConsoleErrors(t *testing.T, ctx context.Context) []string {
	t.Helper()
	return evalValue[[]string](t, ctx, `window.__appConsoleErrors ? window.__appConsoleErrors.slice() : []`)
}

func restoreConsoleErrorCapture(t *testing.T, ctx context.Context) {
	t.Helper()
	evalValue[bool](t, ctx, `(() => {
		if (window.__appOrigConsoleError) {
			console.error = window.__appOrigConsoleError;
			window.__appOrigConsoleError = null;
		}
		return true;
	})()`)
}

type appLinkStyle struct {
	Href        string `json:"href"`
	Current     bool   `json:"current"`
	FontWeight  string `json:"fontWeight"`
	Decoration  string `json:"decoration"`
	BorderWidth string `json:"borderWidth"`
	BorderStyle string `json:"borderStyle"`
	BorderColor string `json:"borderColor"`
}

func appProjectLinkStyles(t *testing.T, ctx context.Context) []appLinkStyle {
	t.Helper()
	return evalValue[[]appLinkStyle](t, ctx, `Array.from(document.querySelectorAll("nav#projects a")).map((a) => {
		const s = getComputedStyle(a);
		return {
			href: a.getAttribute("href") || "",
			current: a.getAttribute("aria-current") === "page",
			fontWeight: s.fontWeight,
			decoration: s.textDecorationLine,
			borderWidth: [s.borderTopWidth, s.borderRightWidth, s.borderBottomWidth, s.borderLeftWidth].join(" "),
			borderStyle: [s.borderTopStyle, s.borderRightStyle, s.borderBottomStyle, s.borderLeftStyle].join(" "),
			borderColor: [s.borderTopColor, s.borderRightColor, s.borderBottomColor, s.borderLeftColor].join(" "),
		};
	})`)
}

func linkStylesDiffer(a, b appLinkStyle) bool {
	return a.FontWeight != b.FontWeight ||
		a.Decoration != b.Decoration ||
		a.BorderWidth != b.BorderWidth ||
		a.BorderStyle != b.BorderStyle ||
		a.BorderColor != b.BorderColor
}

type appChartPoint struct {
	Date  string `json:"date"`
	Value string `json:"value"`
	Label string `json:"label"`
	Title string `json:"title"`
}

type appChart struct {
	Key        string          `json:"key"`
	Title      string          `json:"title"`
	Unit       string          `json:"unit"`
	Current    string          `json:"current"`
	Range      string          `json:"range"`
	Label      string          `json:"label"`
	DetailsKey string          `json:"detailsKey"`
	Summary    string          `json:"summary"`
	Open       bool            `json:"open"`
	Points     []appChartPoint `json:"points"`
}

func appStatsCharts(t *testing.T, ctx context.Context) []appChart {
	t.Helper()
	return evalValue[[]appChart](t, ctx, `Array.from(document.querySelectorAll("#stats .stat-chart")).map((fig) => {
		const plot = fig.querySelector(".chart-plot");
		const details = fig.querySelector(":scope > details.trend-details");
		const summary = details ? details.querySelector(":scope > summary") : null;
		return {
			key: fig.dataset.chartKey || "",
			title: fig.querySelector(".chart-title")?.textContent || "",
			unit: fig.querySelector(".chart-unit")?.textContent || "",
			current: fig.querySelector(".chart-current")?.textContent || "",
			range: fig.querySelector(".chart-range")?.textContent || "",
			label: plot ? (plot.getAttribute("aria-label") || "") : "",
			detailsKey: details ? (details.dataset.key || "") : "",
			summary: summary ? (summary.textContent || "") : "",
			open: Boolean(details && details.open),
			points: plot ? Array.from(plot.querySelectorAll("[data-point]")).map((p) => ({
				date: p.dataset.date || "",
				value: p.dataset.value || "",
				label: p.dataset.label || "",
				title: p.dataset.tooltip || (p.querySelector("title")?.textContent || ""),
			})) : [],
		};
	})`)
}

func assertNoStatsPlaceholders(t *testing.T, ctx context.Context) {
	t.Helper()
	if n := countNodes(t, ctx, "#stats .stat-chart, #stats .key-card, #stats .reported-content, #stats .stats-window"); n != 0 {
		t.Errorf("found %d statistics placeholders before the first successful read", n)
	}
	if body := strings.TrimSpace(queryText(t, ctx, "#stats [data-section-body]")); body != "" {
		t.Errorf("statistics body before the first successful read = %q, want empty", body)
	}
}

func servePageWith(t *testing.T, api http.Handler, override func(*http.Request, http.ResponseWriter) bool) string {
	t.Helper()
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.HandleMethodNotAllowed = true
	engine.GET("/*path", func(c *gin.Context) {
		if c.Request.URL.Path == "/api/v1/dashboard" || strings.HasPrefix(c.Request.URL.Path, observePathPrefix) {
			api.ServeHTTP(c.Writer, c.Request)
			return
		}
		if override != nil && override(c.Request, c.Writer) {
			return
		}
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	return server.URL
}

func navLinks(t *testing.T, ctx context.Context) []appLink {
	t.Helper()
	return evalValue[[]appLink](t, ctx,
		`Array.from(document.querySelectorAll("nav#projects a")).map((a) => ({ href: a.getAttribute("href"), text: a.textContent, current: a.getAttribute("aria-current") || "", focusKey: a.dataset.focusKey || "" }))`)
}

type appTopReplayLink struct {
	Href    string `json:"href"`
	Current string `json:"current"`
}

func topReplayLink(t *testing.T, ctx context.Context) appTopReplayLink {
	t.Helper()
	return evalValue[appTopReplayLink](t, ctx, `(() => {
		const link = document.getElementById("replay-link");
		if (!link) return { href: "", current: "missing" };
		return { href: link.getAttribute("href") || "", current: link.getAttribute("aria-current") || "" };
	})()`)
}

type appReplayNavLink struct {
	Href    string `json:"href"`
	Project string `json:"project"`
	Current string `json:"current"`
}

func replayNavLinks(t *testing.T, ctx context.Context) []appReplayNavLink {
	t.Helper()
	return evalValue[[]appReplayNavLink](t, ctx,
		`Array.from(document.querySelectorAll("nav#projects a.replay-link[data-project]")).map((a) => ({
			href: a.getAttribute("href") || "",
			project: a.getAttribute("data-project") || "",
			current: a.getAttribute("aria-current") || "",
		}))`)
}

func replayNamedLinks(t *testing.T, ctx context.Context) []string {
	t.Helper()
	return evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("a")).filter((a) => a.textContent.trim() === "Replay").map((a) => a.id || "")`)
}

func sectionHiddenStates(t *testing.T, ctx context.Context) []bool {
	t.Helper()
	return evalValue[[]bool](t, ctx, `Array.from(document.querySelectorAll("main > section")).map((s) => s.hidden)`)
}

func allFalse(values []bool) bool {
	for _, value := range values {
		if value {
			return false
		}
	}
	return true
}

func allTrue(values []bool) bool {
	for _, value := range values {
		if !value {
			return false
		}
	}
	return true
}

type appSectionState struct {
	ID          string `json:"id"`
	Heading     string `json:"heading"`
	HasToggle   bool   `json:"hasToggle"`
	Expanded    string `json:"expanded"`
	Controls    string `json:"controls"`
	BodyID      string `json:"bodyId"`
	BodyHidden  bool   `json:"bodyHidden"`
	BodyDisplay string `json:"bodyDisplay"`
	Count       string `json:"count"`
	Label       string `json:"label"`
	OuterHidden bool   `json:"outerHidden"`
}

func appSectionStates(t *testing.T, ctx context.Context) []appSectionState {
	t.Helper()
	return evalValue[[]appSectionState](t, ctx, `Array.from(document.querySelectorAll("main > section")).map((section) => {
		const toggle = section.querySelector(":scope > h2 > .section-toggle");
		const body = section.querySelector(":scope > [data-section-body]");
		const controls = toggle ? (toggle.getAttribute("aria-controls") || "") : "";
		const target = controls === "" ? null : document.getElementById(controls);
		const count = section.querySelector(":scope > h2 [data-section-count]");
		const label = section.querySelector(":scope > h2 .section-toggle-label");
		return {
			id: section.id,
			heading: (section.querySelector(":scope > h2")?.textContent || "").trim(),
			hasToggle: Boolean(toggle),
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			controls: controls,
			bodyId: target ? target.id : "",
			bodyHidden: body ? body.hidden : false,
			bodyDisplay: body ? getComputedStyle(body).display : "",
			count: count ? count.textContent : "",
			label: label ? label.textContent : (section.querySelector(":scope > h2")?.textContent || "").trim(),
			outerHidden: section.hidden,
		};
	})`)
}

func appOpenUnitCardIDs(t *testing.T, ctx context.Context) []string {
	t.Helper()
	return evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("#units .unit-card")).filter((card) => {
		const toggle = card.querySelector(".unit-toggle");
		const details = toggle ? document.getElementById(toggle.getAttribute("aria-controls") || "") : null;
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && details && !details.hidden);
	}).map((card) => card.dataset.id || "")`)
}

func appToggleSelector(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		node.click();
		return true;
	})()`, jsLiteral(selector))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("cannot click %s", selector)
	}
}

func withOuterHidden(states []appSectionState) []appSectionState {
	out := make([]appSectionState, len(states))
	for i, state := range states {
		state.OuterHidden = true
		out[i] = state
	}
	return out
}

// TestAppRequestCadenceAndInFlightSkip checks the loading state, the first
// immediate request, requests at 5 and 10 seconds measured from the start, and
// skipping a tick while the previous request is still in flight.
func TestAppRequestCadenceAndInFlightSkip(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")

	if state := evalValue[string](t, ctx, `document.getElementById("status").dataset.state`); state != "loading" {
		t.Errorf("#status data-state before first read = %q, want loading", state)
	}
	assertContains(t, queryStatusText(t, ctx), "Loading...", "status before first read")
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("found %d empty markers before first read", n)
	}
	assertNotContains(t, queryText(t, ctx, "main"), "None", "sections before first read")
	assertNoStatsPlaceholders(t, ctx)
	beforeOverview := readHomepageOverview(t, ctx)
	if !beforeOverview.Hidden || beforeOverview.Display != "none" || len(beforeOverview.Items) != 0 {
		t.Errorf("overview before first read = %+v, want hidden and empty", beforeOverview)
	}
	beforeFirst := appSectionStates(t, ctx)
	wantLabels := map[string]string{
		"needs": "Needs you", "anomalies": "Agent anomalies", "tasks": "Tasks", "decisions": "Decisions",
	}
	for _, state := range beforeFirst {
		want, collapsible := wantLabels[state.ID]
		if !collapsible {
			if state.HasToggle || state.BodyHidden || state.Count != "" {
				t.Errorf("section %s before first read = %+v, want open without a count", state.ID, state)
			}
			continue
		}
		if state.Label != want || !state.HasToggle || state.Expanded != "false" || state.Count != "" ||
			state.Controls != state.ID+"-body" || state.BodyID != state.ID+"-body" ||
			!state.BodyHidden || state.BodyDisplay != "none" {
			t.Errorf("section %s before first read = %+v, want collapsed with an empty count", state.ID, state)
		}
	}

	replyApp(t, first, http.StatusOK, "application/json", homepageIntegrationBatchSample(t, "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	overviewAfterFirst := readHomepageOverview(t, ctx)
	if overviewAfterFirst.Hidden || overviewAfterFirst.Display == "none" {
		t.Errorf("overview after first read is hidden: %+v", overviewAfterFirst)
	}
	assertHomepageOverviewItems(t, overviewAfterFirst, walkthroughOverviewExpectations())
	afterFirst := appSectionStates(t, ctx)
	wantCounts := map[string]string{
		"needs":     "(1)",
		"anomalies": "(active 1 · main issue not recorded)",
		"tasks":     "(2)",
		"decisions": "(6 · 2 user)",
	}
	for _, state := range afterFirst {
		if want, ok := wantCounts[state.ID]; ok {
			if state.Count != want || state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none" {
				t.Errorf("section %s after first read = %+v, want count %q collapsed", state.ID, state, want)
			}
		}
	}

	before := appFetch(t, ctx).Count
	if !evalValue[bool](t, ctx, `(() => {
		const section = document.querySelector("#needs .section-toggle");
		const card = document.querySelector("#units .unit-card .unit-toggle");
		const column = document.querySelector('#units .unit-column[data-column="ready-to-land"] .column-toggle');
		if (!section || !card || !column) return false;
		const columnBody = document.getElementById(column.getAttribute("aria-controls") || "");
		if (!columnBody) return false;
		section.click();
		card.click();
		column.click();
		const details = document.getElementById(card.getAttribute("aria-controls") || "");
		const changed = section.getAttribute("aria-expanded") === "true" && !document.getElementById("needs-body").hidden &&
			card.getAttribute("aria-expanded") === "true" && details && !details.hidden &&
			column.getAttribute("aria-expanded") === "true" && !columnBody.hidden &&
			column.closest(".unit-column").dataset.expanded === "true";
		section.click();
		card.click();
		column.click();
		if (!changed || section.getAttribute("aria-expanded") !== "false" ||
			!document.getElementById("needs-body").hidden || card.getAttribute("aria-expanded") !== "false" ||
			!details || !details.hidden ||
			column.getAttribute("aria-expanded") !== "false" || !columnBody.hidden ||
			column.closest(".unit-column").dataset.expanded !== "false") {
			return false;
		}
		const anomalyToggle = document.querySelector("#anomalies .section-toggle");
		const decisionToggle = document.querySelector("#decisions .section-toggle");
		if (!anomalyToggle || !decisionToggle) return false;
		anomalyToggle.click();
		decisionToggle.click();
		const filterButton = document.querySelector('#decisions .decision-filter-button[data-decision-filter="anomaly_dismissal"]');
		const allButton = document.querySelector('#decisions .decision-filter-button[data-decision-filter="all"]');
		const groupSummary = document.querySelector("#anomalies details.anomaly-group > summary.anomaly-group-summary");
		const batchSummary = document.querySelector("#decisions details.decision-batch > summary");
		const rowSummary = document.querySelector('#decisions details[data-key="decision:example/app:101"] > summary');
		if (!filterButton || !allButton || !groupSummary || !batchSummary || !rowSummary) return false;
		filterButton.click();
		groupSummary.click();
		batchSummary.click();
		rowSummary.click();
		const controlsChanged = filterButton.getAttribute("aria-pressed") === "true" &&
			allButton.getAttribute("aria-pressed") === "false" &&
			document.querySelector("#anomalies details.anomaly-group").open &&
			document.querySelector("#decisions details.decision-batch").open &&
			document.querySelector('#decisions details[data-key="decision:example/app:101"]').open;
		allButton.click();
		anomalyToggle.click();
		decisionToggle.click();
		return controlsChanged && allButton.getAttribute("aria-pressed") === "true" &&
			filterButton.getAttribute("aria-pressed") === "false";
	})()`) {
		t.Error("clicking section, unit, decision filter, batch, group and row controls did not toggle and restore their state")
	}
	assertNoAppRequest(t, ctx, before)
	advanceApp(t, ctx, 4900*time.Millisecond)
	assertNoAppRequest(t, ctx, before)

	advanceApp(t, ctx, 100*time.Millisecond)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")

	advanceApp(t, ctx, 3*time.Second)
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:02:00+08:00", ""))
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:02:00+08:00"))

	before = appFetch(t, ctx).Count
	advanceApp(t, ctx, 1900*time.Millisecond)
	assertNoAppRequest(t, ctx, before)

	advanceApp(t, ctx, 100*time.Millisecond)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")

	before = appFetch(t, ctx).Count
	advanceApp(t, ctx, 5*time.Second)
	assertNoAppRequest(t, ctx, before)

	replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:03:00+08:00", ""))
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:03:00+08:00"))

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:04:00+08:00", ""))
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:04:00+08:00"))
}

// TestAppFailureKeepsContentAndRecovers checks that a first failure leaves the
// sections untouched, failures keep the last displayed content and its now,
// display failures restore the sections, and recovery updates them.
func TestAppFailureKeepsContentAndRecovers(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replyApp(t, first, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status on first failure")
	assertContains(t, status, "no content loaded yet", "status on first failure")
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("found %d empty markers in sections on first failure", n)
	}
	assertNotContains(t, queryText(t, ctx, "main"), "None", "sections on first failure")
	assertNoStatsPlaceholders(t, ctx)
	if overview := readHomepageOverview(t, ctx); !overview.Hidden || len(overview.Items) != 0 {
		t.Errorf("overview on first failure = %+v, want hidden and empty", overview)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	if overview := readHomepageOverview(t, ctx); overview.Hidden || overview.Display == "none" {
		t.Errorf("overview after recovery from first failure is hidden: %+v", overview)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry after recovery")

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status on read failure")
	assertContains(t, status, appLocalTime("2026-12-17T10:00:00+08:00"), "status on read failure")
	assertNotContains(t, status, appLocalTime("2026-12-17T10:05:00+08:00"), "status on read failure")
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content kept after failure")
	assertContains(t, queryText(t, ctx, "#tasks"), "Deliver the Dashboard web page", "content kept after failure")

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "New question"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "New question", "content after recovery")

	advanceApp(t, ctx, 5*time.Second)
	fifth := waitAppRequest(t, api)
	assertDashboardRequest(t, fifth, "")
	installConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		window.__appOrigCreateElement = document.createElement.bind(document);
		document.createElement = function () { throw new Error("display failed"); };
		return true;
	})()`)
	replyApp(t, fifth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:06:00+08:00", "Question that should not appear"))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status on display failure")
	assertContains(t, status, appLocalTime("2026-12-17T10:05:00+08:00"), "status on display failure")
	assertNotContains(t, status, appLocalTime("2026-12-17T10:06:00+08:00"), "status on display failure")
	waitingText := queryText(t, ctx, "#needs")
	assertContains(t, waitingText, "New question", "content kept after display failure")
	assertNotContains(t, waitingText, "Question that should not appear", "content kept after display failure")
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || !strings.Contains(strings.Join(errors, "\n"), "display failed") {
		t.Errorf("console.error output on display failure = %v, want display error", errors)
	}
	restoreConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => { document.createElement = window.__appOrigCreateElement; return true; })()`)

	advanceApp(t, ctx, 5*time.Second)
	sixth := waitAppRequest(t, api)
	assertDashboardRequest(t, sixth, "")
	replyApp(t, sixth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:07:00+08:00", "Back to normal"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:07:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Back to normal", "content after display recovery")

	advanceApp(t, ctx, 5*time.Second)
	seventh := waitAppRequest(t, api)
	assertDashboardRequest(t, seventh, "")
	replyApp(t, seventh, http.StatusOK, "application/json", []byte(`{"waiting": `))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status on non-JSON response")
	assertContains(t, status, appLocalTime("2026-12-17T10:07:00+08:00"), "status on non-JSON response")
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Back to normal", "content kept after non-JSON response")
}

type appSectionContent struct {
	ID     string `json:"id"`
	HTML   string `json:"html"`
	Hidden bool   `json:"hidden"`
}

func appSectionContents(t *testing.T, ctx context.Context) []appSectionContent {
	t.Helper()
	return evalValue[[]appSectionContent](t, ctx, `Array.from(document.querySelectorAll("main > section")).map((section) => ({
		id: section.id,
		html: section.innerHTML,
		hidden: section.hidden,
	}))`)
}

// TestAppDisplayFailureRestoresAllSections checks that when a later section
// throws partway through rendering, all eight sections, their collapse and
// count state, expanded details and expanded unit cards return to their
// previous state.
func TestAppDisplayFailureRestoresAllSections(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 400)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}

	first := waitAppRequest(t, api)
	firstDoc := sampleDocument(t, "walkthrough")
	firstDoc["now"] = "2026-12-17T10:00:00+08:00"
	active := firstDoc["active"].(map[string]any)
	rootUnits := active["units"].([]any)
	rootUnit := rootUnits[0].(map[string]any)
	extraBlockers := make([]any, 0, 5)
	for i := 1; i <= 5; i++ {
		extraBlockers = append(extraBlockers, map[string]any{
			"kind": "pending",
			"text": fmt.Sprintf("Extra blocker %d", i),
			"item": nil,
		})
	}
	rootUnit["blocked"] = extraBlockers
	homepageIntegrationAddDismissalBatch(t, firstDoc)
	replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, firstDoc))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	waitTrainsContains(t, ctx, "Trains data unavailable.")
	expandSection(t, ctx, "needs")
	expandSection(t, ctx, "anomalies")
	expandSection(t, ctx, "decisions")
	expandUnitColumn(t, ctx, "ready-to-land")
	expandUnitCard(t, ctx, `#units .unit-card[data-id="12"]`)
	expandUnitCard(t, ctx, `#units .unit-card[data-id="18"]`)
	clickDecisionFilter(t, ctx, `#decisions .decision-filter-button[data-decision-filter="anomaly_dismissal"]`)
	clickDecisionSummary(t, ctx, "dismissal batch", `#decisions details.decision-batch`)
	if !evalValue[bool](t, ctx, `(() => {
		const summary = document.querySelector("#anomalies details.anomaly-group > summary.anomaly-group-summary");
		if (!summary) return false;
		summary.click();
		return true;
	})()`) {
		t.Fatal("cannot open anomaly group before display failure")
	}
	opened := evalValue[bool](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const decisions = document.querySelector('#decisions details[data-key="decision:example/app:101"]');
		const blockers = document.querySelector('#units details[data-key="units-blockers-more"]');
		const replay = document.getElementById("replay-link");
		if (!method || !token || !decisions || !blockers || !replay) return false;
		method.open = true;
		token.open = true;
		decisions.open = true;
		const summary = blockers.querySelector(":scope > summary");
		if (!summary) return false;
		summary.click();
		replay.focus();
		return blockers.open && document.activeElement === replay;
	})()`)
	if !opened {
		t.Fatal("no expandable details in sample")
	}
	layoutBefore := evalValue[struct {
		ScrollY   float64 `json:"scrollY"`
		BoardLeft float64 `json:"boardLeft"`
		BoardKey  string  `json:"boardKey"`
	}](t, ctx, `(() => {
		const board = document.querySelector("#units .units-board");
		if (board) board.scrollLeft = 60;
		window.scrollTo(0, 120);
		return {
			scrollY: window.scrollY,
			boardLeft: board ? board.scrollLeft : 0,
			boardKey: board ? (board.dataset.scrollKey || "") : "",
		};
	})()`)
	if layoutBefore.ScrollY <= 0 {
		t.Fatalf("page did not scroll, scrollY = %v", layoutBefore.ScrollY)
	}
	if layoutBefore.BoardLeft <= 0 || layoutBefore.BoardKey != "units-board" {
		t.Fatalf("units board did not scroll or lacks scroll key: %+v", layoutBefore)
	}
	before := appSectionContents(t, ctx)
	if len(before) != 8 {
		t.Fatalf("section count = %d, want 8", len(before))
	}
	beforeStates := appSectionStates(t, ctx)
	beforeUnits := appOpenUnitCardIDs(t, ctx)
	if !slices.Equal(beforeUnits, []string{"18", "12"}) {
		t.Fatalf("expanded unit cards before failure = %v, want [18 12]", beforeUnits)
	}
	beforeColumns := appOpenUnitColumnKeys(t, ctx)
	if !slices.Equal(beforeColumns, []string{"ready-to-land"}) {
		t.Fatalf("expanded unit columns before failure = %v, want [ready-to-land]", beforeColumns)
	}
	beforeView := readDecisionFilterView(t, ctx)
	if !slices.Equal(beforeView.Pressed, []string{"false", "false", "false", "true"}) ||
		!beforeView.FoldOpen || beforeView.FoldHidden || beforeView.Expanded != "true" {
		t.Fatalf("decision filter view before failure = %+v", beforeView)
	}
	if !evalValue[bool](t, ctx, `Boolean(document.querySelector("#anomalies details.anomaly-group")?.open)`) {
		t.Fatal("anomaly group not open before display failure")
	}
	beforeOverviewHTML := evalValue[string](t, ctx, `document.getElementById("overview").innerHTML`)
	beforeOverviewState := evalValue[struct {
		Hidden bool `json:"hidden"`
		Items  int  `json:"items"`
	}](t, ctx, `(() => {
		const nav = document.getElementById("overview");
		return {
			hidden: nav ? nav.hidden : true,
			items: nav ? nav.querySelectorAll(".overview-item").length : 0,
		};
	})()`)
	beforeSettled := appFetch(t, ctx).Settled

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	installConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		window.__appCloneCount = 0;
		window.__appOrigCloneNode = Node.prototype.cloneNode;
		Node.prototype.cloneNode = function (...args) {
			window.__appCloneCount += 1;
			return window.__appOrigCloneNode.apply(this, args);
		};
		window.__appOrigGetElementById = document.getElementById.bind(document);
		document.getElementById = function (id) {
			if (id === "sessions") {
				throw new Error("display failed midway");
			}
			return window.__appOrigGetElementById(id);
		};
		return true;
	})()`)
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:06:00+08:00"
	waiting := doc["waiting"].([]any)
	waiting[0].(map[string]any)["question"] = "New question during display"
	doc["waiting"] = append(waiting, map[string]any{
		"project":        "example/app",
		"id":             2,
		"kind":           "decision",
		"question":       "Second question during display",
		"raised_by":      "architect",
		"raised_at":      "2026-12-17T09:30:00+08:00",
		"item":           nil,
		"context":        "Second waiting entry",
		"options":        []any{"Yes", "No"},
		"recommendation": "Yes",
	})
	decisions := doc["decisions"].([]any)
	decisions[0].(map[string]any)["question"] = "New decision during display"
	stats := doc["stats"].([]any)
	stats[0].(map[string]any)["tokens"].(map[string]any)["sum"] = 999999
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "stale")
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)

	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status after display failed midway")
	assertContains(t, status, appLocalTime("2026-12-17T10:00:00+08:00"), "status after display failed midway")
	assertNotContains(t, status, appLocalTime("2026-12-17T10:06:00+08:00"), "status after display failed midway")
	after := appSectionContents(t, ctx)
	if len(after) != len(before) {
		t.Fatalf("section count after display failure = %d, want %d", len(after), len(before))
	}
	for i := range before {
		if after[i].ID != before[i].ID {
			t.Errorf("section %d id = %q, want %q", i, after[i].ID, before[i].ID)
			continue
		}
		if after[i].HTML != before[i].HTML {
			t.Errorf("section %s content differs after display failure midway", before[i].ID)
		}
		if after[i].Hidden != before[i].Hidden {
			t.Errorf("section %s hidden state changed from %v to %v after display failure midway", before[i].ID, before[i].Hidden, after[i].Hidden)
		}
	}
	afterStates := appSectionStates(t, ctx)
	if !slices.Equal(afterStates, beforeStates) {
		t.Errorf("section collapse/count states after display failure midway = %+v, want %+v", afterStates, beforeStates)
	}
	afterUnits := appOpenUnitCardIDs(t, ctx)
	if !slices.Equal(afterUnits, beforeUnits) {
		t.Errorf("expanded unit cards after display failure midway = %v, want %v", afterUnits, beforeUnits)
	}
	afterColumns := appOpenUnitColumnKeys(t, ctx)
	if !slices.Equal(afterColumns, beforeColumns) {
		t.Errorf("expanded unit columns after display failure midway = %v, want %v", afterColumns, beforeColumns)
	}
	assertHomepageDecisionView(t, ctx, beforeView)
	if !evalValue[bool](t, ctx, `(() => {
		const group = document.querySelector("#anomalies details.anomaly-group");
		const batch = document.querySelector("#decisions details.decision-batch");
		return Boolean(group && group.open && batch && batch.open);
	})()`) {
		t.Error("anomaly group or decision batch open state changed after display failure midway")
	}
	afterOverviewHTML := evalValue[string](t, ctx, `document.getElementById("overview").innerHTML`)
	afterOverviewState := evalValue[struct {
		Hidden bool `json:"hidden"`
		Items  int  `json:"items"`
	}](t, ctx, `(() => {
		const nav = document.getElementById("overview");
		return {
			hidden: nav ? nav.hidden : true,
			items: nav ? nav.querySelectorAll(".overview-item").length : 0,
		};
	})()`)
	if afterOverviewHTML != beforeOverviewHTML || afterOverviewState != beforeOverviewState {
		t.Errorf("overview after display failure midway = %+v items, want %+v and unchanged HTML", afterOverviewState, beforeOverviewState)
	}
	if open := evalValue[bool](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const decisions = document.querySelector('#decisions details[data-key="decision:example/app:101"]');
		const blockers = document.querySelector('#units details[data-key="units-blockers-more"]');
		const column = document.querySelector('#units .unit-column[data-column="ready-to-land"]');
		const columnToggle = column ? column.querySelector(".column-toggle") : null;
		const columnBody = columnToggle ? document.getElementById(columnToggle.getAttribute("aria-controls") || "") : null;
		const openCard = (id) => {
			const card = document.querySelector('#units .unit-card[data-id="' + id + '"]');
			const toggle = card ? card.querySelector(".unit-toggle") : null;
			const details = toggle ? document.getElementById(toggle.getAttribute("aria-controls") || "") : null;
			return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && details && !details.hidden);
		};
		const focused = document.getElementById("replay-link");
		return Boolean(method && token && method.open && token.open && decisions && decisions.open &&
			blockers && blockers.open &&
			column && column.dataset.expanded === "true" && columnToggle &&
			columnToggle.getAttribute("aria-expanded") === "true" && columnBody && !columnBody.hidden &&
			openCard("12") && openCard("18") &&
			focused && document.activeElement === focused);
	})()`); !open {
		t.Error("expanded details, section, column, card state or focus did not stay unchanged after display failure midway")
	}
	layoutAfter := evalValue[struct {
		ScrollY   float64 `json:"scrollY"`
		BoardLeft float64 `json:"boardLeft"`
		Clone     int     `json:"clone"`
	}](t, ctx, `(() => {
		const board = document.querySelector("#units .units-board");
		return {
			scrollY: window.scrollY,
			boardLeft: board ? board.scrollLeft : 0,
			clone: window.__appCloneCount,
		};
	})()`)
	if layoutAfter.Clone != 0 {
		t.Errorf("display path cloned %d nodes, want 0 without snapshot restoration", layoutAfter.Clone)
	}
	if math.Abs(layoutAfter.ScrollY-layoutBefore.ScrollY) > 1 {
		t.Errorf("scrollY after display failure = %v, want %v", layoutAfter.ScrollY, layoutBefore.ScrollY)
	}
	if math.Abs(layoutAfter.BoardLeft-layoutBefore.BoardLeft) > 0.5 {
		t.Errorf("units board scrollLeft after display failure = %v, want %v", layoutAfter.BoardLeft, layoutBefore.BoardLeft)
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || !strings.Contains(strings.Join(errors, "\n"), "display failed midway") {
		t.Errorf("console.error output on display failure midway = %v, want display error", errors)
	}
	restoreConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		document.getElementById = window.__appOrigGetElementById;
		Node.prototype.cloneNode = window.__appOrigCloneNode;
		delete window.__appOrigGetElementById;
		delete window.__appOrigCloneNode;
		return true;
	})()`)

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusOK, "application/json", homepageIntegrationBatchSample(t, "2026-12-17T10:07:00+08:00", "Back to normal"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:07:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Back to normal", "content after display recovery")
	if states := appSectionStates(t, ctx); !slices.Equal(states, beforeStates) {
		t.Errorf("section collapse/count states after display recovery = %+v, want %+v", states, beforeStates)
	}
	if units := appOpenUnitCardIDs(t, ctx); !slices.Equal(units, beforeUnits) {
		t.Errorf("expanded unit cards after display recovery = %v, want %v", units, beforeUnits)
	}
	if columns := appOpenUnitColumnKeys(t, ctx); !slices.Equal(columns, beforeColumns) {
		t.Errorf("expanded unit columns after display recovery = %v, want %v", columns, beforeColumns)
	}
	if column := homepageUnitColumnStateFor(t, ctx, "ready-to-land"); column.Expanded != "true" || column.BodyHidden || !column.BodyVisible {
		t.Errorf("ready-to-land column after display recovery = %+v, want expanded visible", column)
	}
	assertHomepageDecisionView(t, ctx, beforeView)
	if !evalValue[bool](t, ctx, `(() => {
		const group = document.querySelector("#anomalies details.anomaly-group");
		const batch = document.querySelector("#decisions details.decision-batch");
		return Boolean(group && group.open && batch && batch.open);
	})()`) {
		t.Error("anomaly group or decision batch open state changed after display recovery")
	}
	if overview := readHomepageOverview(t, ctx); overview.Hidden || overview.Display == "none" {
		t.Errorf("overview after display recovery is hidden: %+v", overview)
	} else {
		assertHomepageOverviewItems(t, overview, walkthroughOverviewExpectations())
	}
}

// TestAppTimeout checks that a request that does not return within 10 seconds
// is cancelled as a failure and that the normal 5-second retry continues.
func TestAppTimeout(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")

	before := appFetch(t, ctx).Count
	advanceApp(t, ctx, 10*time.Second)
	waitAppState(t, ctx, "stale")
	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status after timeout")
	assertContains(t, status, "no content loaded yet", "status after timeout")
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("found %d empty markers in sections after timeout failure", n)
	}
	assertNotContains(t, queryText(t, ctx, "main"), "None", "sections after timeout failure")
	assertNoStatsPlaceholders(t, ctx)
	assertNoAppRequest(t, ctx, before)

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:01:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:01:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry after timeout retry")
}

// TestAppUnknownProject checks the unknown-project display and retry.
func TestAppUnknownProject(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/?project=missing%2Frepo")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "project=missing%2Frepo")
	if got := first.query.Get("project"); got != "missing/repo" {
		t.Errorf("requested project = %q, want missing/repo", got)
	}
	if overview := readHomepageOverview(t, ctx); !overview.Hidden || len(overview.Items) != 0 {
		t.Errorf("overview before first response = %+v, want hidden and empty", overview)
	}
	replyApp(t, first, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
	waitAppState(t, ctx, "unknown-project")

	if overview := readHomepageOverview(t, ctx); !overview.Hidden || overview.Display != "none" {
		t.Errorf("overview in unknown-project state = %+v, want hidden", overview)
	}
	if hidden := sectionHiddenStates(t, ctx); !allTrue(hidden) {
		t.Errorf("section hidden states in unknown-project state = %v, want all hidden", hidden)
	}
	for _, state := range appSectionStates(t, ctx) {
		if !state.OuterHidden || state.Count != "" {
			t.Errorf("section %s in unknown-project state = %+v, want outer hidden with empty count", state.ID, state)
		}
		if state.HasToggle && (state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none") {
			t.Errorf("section %s inner collapse state changed by unknown project: %+v", state.ID, state)
		}
	}
	status := queryStatusText(t, ctx)
	assertContains(t, status, "missing/repo", "unknown-project state")
	assertContains(t, status, "is not registered", "unknown-project state")
	assertContains(t, status, "available projects: example/app", "unknown-project state")
	if text := queryText(t, ctx, `#status a[href="/"]`); text != "All projects" {
		t.Errorf("link text in unknown-project state = %q, want All projects", text)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "project=missing%2Frepo")
	replyApp(t, second, http.StatusOK, "application/json", appSampleProjectWithNow(t, "missing/repo", "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	recoveredOverview := readHomepageOverview(t, ctx)
	if recoveredOverview.Hidden || recoveredOverview.Display == "none" {
		t.Errorf("overview hidden after unknown-project recovery: %+v", recoveredOverview)
	}
	assertHomepageOverviewItems(t, recoveredOverview, walkthroughOverviewExpectations())
	if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
		t.Errorf("section hidden states after unknown-project recovery = %v, want all visible", hidden)
	}
	for _, state := range appSectionStates(t, ctx) {
		if state.OuterHidden {
			t.Errorf("section %s stayed hidden after unknown-project recovery", state.ID)
		}
		if want, ok := map[string]string{
			"needs":     "(1)",
			"anomalies": "(active 1 · main issue not recorded)",
			"tasks":     "(2)",
			"decisions": "(4 · 2 user)",
		}[state.ID]; ok {
			if state.Count != want || state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none" {
				t.Errorf("section %s after unknown-project recovery = %+v, want count %q collapsed", state.ID, state, want)
			}
		}
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry after recovery")
	expandSection(t, ctx, "needs")
	if n := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item[data-id="1"]').getClientRects().length`); n == 0 {
		t.Error("waiting entry after unknown-project recovery should be visible after expanding Needs you")
	}
}

// TestAppNoProjects checks the no-projects display.
func TestAppNoProjects(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "empty")
	waitAppState(t, ctx, "no-projects")
	assertContains(t, queryStatusText(t, ctx), "No projects registered", "no-projects state")
	noProjectsOverview := readHomepageOverview(t, ctx)
	if noProjectsOverview.Hidden || noProjectsOverview.Display == "none" {
		t.Errorf("overview hidden in no-projects state: %+v", noProjectsOverview)
	}
	assertHomepageOverviewItems(t, noProjectsOverview, zeroOverviewExpectations())
	wantEmptyBodies := map[string][]string{
		"needs":     {"Nothing is waiting for you."},
		"anomalies": {"These anomalies are handled by agent sessions, not by you.", "No anomalies."},
		"tasks":     {"No open task."},
		"decisions": {"None"},
	}
	for _, state := range appSectionStates(t, ctx) {
		want, collapsible := map[string]string{
			"needs": "(0)", "anomalies": "(0)", "tasks": "(0)", "decisions": "(0)",
		}[state.ID]
		if !collapsible {
			if state.HasToggle || state.BodyHidden || state.Count != "" {
				t.Errorf("section %s in no-projects state = %+v, want open without a count", state.ID, state)
			}
			continue
		}
		if state.Count != want || state.Expanded != "false" || !state.BodyHidden || state.BodyDisplay != "none" {
			t.Errorf("section %s in no-projects state = %+v, want count %q collapsed", state.ID, state, want)
		}
		bodyText := queryText(t, ctx, "#"+state.ID+" [data-section-body]")
		for _, part := range wantEmptyBodies[state.ID] {
			assertContains(t, bodyText, part, "hidden "+state.ID+" body in no-projects state")
		}
	}

	wantNav := []appLink{{Href: "/", Text: "All projects", Current: "page", FocusKey: "project:all"}}
	if got := navLinks(t, ctx); !slices.Equal(got, wantNav) {
		t.Errorf("project nav = %+v, want %+v", got, wantNav)
	}
	if got := topReplayLink(t, ctx); got != (appTopReplayLink{Href: "/replay/"}) {
		t.Errorf("top replay link = %+v, want href /replay/ without aria-current", got)
	}
	if got := replayNavLinks(t, ctx); len(got) != 0 {
		t.Errorf("project replay nav links = %+v, want none", got)
	}
	if got := replayNamedLinks(t, ctx); !slices.Equal(got, []string{"replay-link"}) {
		t.Errorf("links named Replay = %v, want only the top replay link", got)
	}
	wantEmpties := map[string][]string{
		"needs":     {"Nothing is waiting for you."},
		"anomalies": {"No anomalies."},
		"tasks":     {"No open task."},
		"units":     {"None", "None", "None", "None", "None"},
		"sessions":  {"None"},
		"decisions": {"None"},
		"stats":     {"None"},
	}
	for id, want := range wantEmpties {
		empties := attrTexts(t, ctx, fmt.Sprintf("#%s [data-empty]", id))
		if !slices.Equal(empties, want) {
			t.Errorf("section %s empty markers = %v, want %v", id, empties, want)
		}
	}
	top := readHomepageTopBlockers(t, ctx)
	if top.Heading != "Top blockers (0)" || top.Count != "(0)" || top.Empty != "No blocked units." ||
		top.EmptyData || top.MainItems != 0 || top.MorePresent {
		t.Errorf("no-projects Top blockers = %+v, want empty state without fake counts", top)
	}
	for _, key := range []string{"queued", "in-progress", "in-review", "ready-to-land", "done"} {
		column := homepageUnitColumnStateFor(t, ctx, key)
		if !slices.Contains(column.Classes, "is-empty") || column.Count != "0" || !column.CountVisible ||
			column.EmptyText != "None" || !column.EmptyData || column.TogglePresent || column.BodyPresent ||
			column.Cards != 0 || column.VisibleCards != 0 {
			t.Errorf("no-projects %s column = %+v, want compact empty column", key, column)
		}
	}
	if n := countNodes(t, ctx, "#stats .stat-chart, #stats .key-card, #stats .reported-content, #stats .stats-window"); n != 0 {
		t.Errorf("no-projects statistics rendered %d chart or key card nodes, want 0", n)
	}
	assertNoNullish(t, ctx)
}

// TestAppProjectParameterAndLinks checks the project query encoding, the nav
// links and current-project comparison, and switching with an ordinary link.
func TestAppProjectParameterAndLinks(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, base := openAppPage(t, api, "/?project=example%2Fapp")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "project=example%2Fapp")
	if got := first.query.Get("project"); got != "example/app" {
		t.Errorf("requested project = %q, want example/app", got)
	}
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	wantProjectNav := []appLink{
		{Href: "/", Text: "All projects", Current: "", FocusKey: "project:all"},
		{Href: "/?project=example%2Fapp", Text: "example/app", Current: "page", FocusKey: "project:example/app"},
	}
	if got := navLinks(t, ctx); !slices.Equal(got, wantProjectNav) {
		t.Errorf("project nav = %+v, want %+v", got, wantProjectNav)
	}
	if got := replayNavLinks(t, ctx); len(got) != 0 {
		t.Errorf("project replay nav links = %+v, want none", got)
	}
	if got := replayNamedLinks(t, ctx); !slices.Equal(got, []string{"replay-link"}) {
		t.Errorf("links named Replay = %v, want only the top replay link", got)
	}
	if got := evalValue[string](t, ctx, `document.getElementById("replay-link").dataset.focusKey || ""`); got != "replay-link" {
		t.Errorf("top replay link focus key = %q, want replay-link", got)
	}
	if got := topReplayLink(t, ctx); got != (appTopReplayLink{Href: "/replay/?project=example%2Fapp"}) {
		t.Errorf("top replay link = %+v, want href /replay/?project=example%%2Fapp without aria-current", got)
	}

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/?project=EXAMPLE%2FAPP")); err != nil {
		t.Fatalf("failed to switch project: %v", err)
	}
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "project=EXAMPLE%2FAPP")
	if got := second.query.Get("project"); got != "EXAMPLE/APP" {
		t.Errorf("requested project = %q, want EXAMPLE/APP", got)
	}
	replySample(t, second, "walkthrough")
	waitAppState(t, ctx, "ok")
	if got := navLinks(t, ctx); !slices.Equal(got, wantProjectNav) {
		t.Errorf("project nav with different case = %+v, want %+v", got, wantProjectNav)
	}
	if got := topReplayLink(t, ctx); got != (appTopReplayLink{Href: "/replay/?project=EXAMPLE%2FAPP"}) {
		t.Errorf("top replay link with different case = %+v, want href /replay/?project=EXAMPLE%%2FAPP", got)
	}

	switched := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('nav#projects a[href="/"]');
		if (!link) return false;
		window.__appSwitchToken = "pending";
		requestAnimationFrame(() => link.click());
		return true;
	})()`)
	if !switched {
		t.Fatal("cannot find the All projects link")
	}
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replySample(t, third, "walkthrough")
	waitAppCondition(t, ctx, `(() => window.__appSwitchToken === undefined && document.readyState === "complete" && document.getElementById("status")?.dataset.state === "ok")()`)
	if search := evalValue[string](t, ctx, `window.location.search`); search != "" {
		t.Errorf("query string after switching to All projects = %q, want empty", search)
	}
	wantAllNav := []appLink{
		{Href: "/", Text: "All projects", Current: "page", FocusKey: "project:all"},
		{Href: "/?project=example%2Fapp", Text: "example/app", Current: "", FocusKey: "project:example/app"},
	}
	if got := navLinks(t, ctx); !slices.Equal(got, wantAllNav) {
		t.Errorf("nav after switching to All projects = %+v, want %+v", got, wantAllNav)
	}
	if got := topReplayLink(t, ctx); got != (appTopReplayLink{Href: "/replay/"}) {
		t.Errorf("top replay link after switching to All projects = %+v, want href /replay/", got)
	}
}

// TestAppProjectReplayLinks checks the project replay links and top replay
// link with and without a selected project, including aria-current rules.
func TestAppProjectReplayLinks(t *testing.T) {
	t.Parallel()
	replyWalkthroughWithProjects := func(t *testing.T, req appRequest, projects []string) {
		t.Helper()
		doc := sampleDocument(t, "walkthrough")
		doc["projects"] = projects
		replyApp(t, req, http.StatusOK, "application/json", marshalDocument(t, doc))
	}

	t.Run("no project", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/")
		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "")
		replyWalkthroughWithProjects(t, first, []string{"example/app", "example/lib"})
		waitAppState(t, ctx, "ok")

		if got := topReplayLink(t, ctx); got != (appTopReplayLink{Href: "/replay/"}) {
			t.Errorf("top replay link = %+v, want href /replay/", got)
		}
		wantNav := []appLink{
			{Href: "/", Text: "All projects", Current: "page", FocusKey: "project:all"},
			{Href: "/?project=example%2Fapp", Text: "example/app", Current: "", FocusKey: "project:example/app"},
			{Href: "/?project=example%2Flib", Text: "example/lib", Current: "", FocusKey: "project:example/lib"},
		}
		if got := navLinks(t, ctx); !slices.Equal(got, wantNav) {
			t.Errorf("project nav = %+v, want %+v", got, wantNav)
		}
		if got := replayNavLinks(t, ctx); len(got) != 0 {
			t.Errorf("project replay nav links = %+v, want none", got)
		}
		if got := replayNamedLinks(t, ctx); !slices.Equal(got, []string{"replay-link"}) {
			t.Errorf("links named Replay = %v, want only the top replay link", got)
		}
	})

	t.Run("selected project", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/?project=example%2Fapp")
		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "project=example%2Fapp")
		replyWalkthroughWithProjects(t, first, []string{"example/app", "example/lib"})
		waitAppState(t, ctx, "ok")

		if got := topReplayLink(t, ctx); got != (appTopReplayLink{Href: "/replay/?project=example%2Fapp"}) {
			t.Errorf("top replay link = %+v, want href /replay/?project=example%%2Fapp", got)
		}
		wantNav := []appLink{
			{Href: "/", Text: "All projects", Current: "", FocusKey: "project:all"},
			{Href: "/?project=example%2Fapp", Text: "example/app", Current: "page", FocusKey: "project:example/app"},
			{Href: "/?project=example%2Flib", Text: "example/lib", Current: "", FocusKey: "project:example/lib"},
		}
		if got := navLinks(t, ctx); !slices.Equal(got, wantNav) {
			t.Errorf("project nav = %+v, want %+v", got, wantNav)
		}
		if got := replayNavLinks(t, ctx); len(got) != 0 {
			t.Errorf("project replay nav links = %+v, want none", got)
		}
		if got := replayNamedLinks(t, ctx); !slices.Equal(got, []string{"replay-link"}) {
			t.Errorf("links named Replay = %v, want only the top replay link", got)
		}
	})
}

// TestReplayShellBackLink checks that the replay page keeps the selected
// project in the back link and links to the dashboard root without one.
func TestReplayShellBackLink(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	base := servePage(t, api)

	t.Run("with project", func(t *testing.T) {
		ctx, _ := openAppPageAt(t, base, "/replay/?project=example%2Fapp")
		waitAppCondition(t, ctx, `(() => {
			const link = document.getElementById("back-link");
			return document.readyState === "complete" && Boolean(link && link.getAttribute("href") === "/?project=example%2Fapp");
		})()`)
		if got := evalValue[string](t, ctx, `document.getElementById("back-link").textContent`); got != "Back to dashboard" {
			t.Errorf("back link text = %q, want Back to dashboard", got)
		}
		if got := evalValue[string](t, ctx, `document.getElementById("back-link").getAttribute("aria-current") || ""`); got != "" {
			t.Errorf("back link aria-current = %q, want empty", got)
		}
	})

	t.Run("without project", func(t *testing.T) {
		ctx, _ := openAppPageAt(t, base, "/replay/")
		waitAppCondition(t, ctx, `document.readyState === "complete" && Boolean(document.getElementById("back-link"))`)
		if got := evalValue[string](t, ctx, `document.getElementById("back-link").getAttribute("href")`); got != "/" {
			t.Errorf("back link href = %q, want /", got)
		}
	})
}

// TestAppPageUnderCSP opens the full walkthrough page through PageHeaders
// without allowing CSP violations, so the browser fixture fails the test if
// the page triggers any.
func TestAppPageUnderCSP(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry under CSP")
	if n := countNodes(t, ctx, "#stats .stat-chart"); n != 14 {
		t.Errorf("statistics charts under CSP = %d, want 14", n)
	}
}

// TestAppInlineScriptBlocked checks that an inline script inserted into the
// page does not execute under the Content Security Policy.
func TestAppInlineScriptBlocked(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/", browser.AllowCSPViolations())

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	ran := evalValue[bool](t, ctx, `(async () => {
		window.__inlineRan = false;
		const script = document.createElement("script");
		script.textContent = "window.__inlineRan = true;";
		document.head.append(script);
		await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
		return window.__inlineRan;
	})()`)
	if ran {
		t.Fatal("inline script inserted into page executed")
	}
}

type appRecordingWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *appRecordingWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *appRecordingWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += n
	return n, err
}

// TestAppFaviconRequestSucceeds checks that the page links /favicon.ico and a
// browser request for it returns 200 rather than 404.
func TestAppFaviconRequestSucceeds(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	files := http.FileServerFS(WebFS())
	var mu sync.Mutex
	requested := false
	status := 0
	bodyBytes := 0
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.HandleMethodNotAllowed = true
	engine.GET("/*path", func(c *gin.Context) {
		if c.Request.URL.Path == "/api/v1/dashboard" {
			api.ServeHTTP(c.Writer, c.Request)
			return
		}
		if c.Request.URL.Path == "/favicon.ico" {
			rec := &appRecordingWriter{ResponseWriter: c.Writer}
			files.ServeHTTP(rec, c.Request)
			mu.Lock()
			requested = true
			status = rec.status
			bodyBytes = rec.bytes
			mu.Unlock()
			return
		}
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	ctx, _ := openAppPageAt(t, server.URL, "/")
	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	if href := evalValue[string](t, ctx, `(() => {
		const link = document.querySelector('link[rel="icon"]');
		return link ? (link.getAttribute("href") || "") : "";
	})()`); href != "/favicon.ico" {
		t.Errorf("favicon link href = %q, want /favicon.ico", href)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		gotRequested, gotStatus, gotBytes := requested, status, bodyBytes
		mu.Unlock()
		if gotRequested {
			if gotStatus != http.StatusOK {
				t.Errorf("GET /favicon.ico status = %d, want 200", gotStatus)
			}
			if gotBytes == 0 {
				t.Error("GET /favicon.ico returned an empty body")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("browser did not request /favicon.ico")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type methodLog struct {
	mu      sync.Mutex
	methods []string
	urls    []string
}

func (m *methodLog) record(r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.methods = append(m.methods, r.Method)
	m.urls = append(m.urls, r.URL.String())
}

func (m *methodLog) snapshot() ([]string, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.methods), slices.Clone(m.urls)
}

func serveRecordedPage(t *testing.T, api http.Handler) (string, *methodLog) {
	t.Helper()
	log := &methodLog{}
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.Use(func(c *gin.Context) {
		log.record(c.Request)
		c.Next()
	})
	engine.HandleMethodNotAllowed = true
	engine.GET("/*path", func(c *gin.Context) {
		if c.Request.URL.Path == "/api/v1/dashboard" {
			api.ServeHTTP(c.Writer, c.Request)
			return
		}
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	return server.URL, log
}

func waitAppClickNavigation(t *testing.T, ctx context.Context) {
	t.Helper()
	const ready = `(() => window.__appClickToken === undefined && document.readyState === "complete" && (document.getElementById("status")?.dataset.state === "ok" || Boolean(document.getElementById("back-link"))))()`
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := browser.WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Evaluate[bool](ready))
	})
	if err != nil {
		t.Fatalf("failed waiting for page after click: %v", err)
	}
}

func clickAppLink(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const link = document.querySelector(%s);
		if (!link) return false;
		window.__appClickToken = "pending";
		requestAnimationFrame(() => link.click());
		return true;
	})()`, jsLiteral(selector))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("cannot find link %s", selector)
	}
}

// TestAppClicksSendOnlyGET clicks every clickable element on the rendered page
// and the unknown-project page and checks that the browser only sends GET.
func TestAppClicksSendOnlyGET(t *testing.T) {
	t.Parallel()
	walkthrough := homepageIntegrationBatchSample(t, "2026-12-17T10:00:00+08:00", "")
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("project") == "missing/repo" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(walkthrough)
	})
	base, log := serveRecordedPage(t, api)
	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, installFetchCounter()); err != nil {
		t.Fatalf("failed to install fetch counter: %v", err)
	}

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to open page: %v", err)
	}
	waitAppState(t, ctx, "ok")
	for _, selector := range []string{
		`#decisions .decision-filter-button[data-decision-filter="anomaly_dismissal"]`,
		`#decisions details.decision-batch > summary`,
		`#anomalies details.anomaly-group > summary.anomaly-group-summary`,
		`#decisions details.decision-row > summary`,
	} {
		if n := countNodes(t, ctx, selector); n == 0 {
			t.Errorf("clickable element %s missing from page", selector)
		}
	}

	beforeClicksFetch := appFetch(t, ctx).Count
	beforeClicksURL := evalValue[string](t, ctx, `window.location.href`)
	if !evalValue[bool](t, ctx, `(() => {
		const column = document.querySelector('#units .unit-column[data-column="ready-to-land"] .column-toggle');
		const card = document.querySelector('#units .unit-card[data-id="18"]');
		const toggle = card ? card.querySelector(".unit-toggle") : null;
		const title = card ? card.querySelector(".unit-title .title") : null;
		if (!column || !toggle || !title) return false;
		const columnBody = document.getElementById(column.getAttribute("aria-controls") || "");
		const details = document.getElementById(toggle.getAttribute("aria-controls") || "");
		if (!columnBody || !details) return false;
		column.click();
		const columnOpened = column.getAttribute("aria-expanded") === "true" && !columnBody.hidden &&
			column.closest(".unit-column").dataset.expanded === "true";
		toggle.click();
		const detailsOpened = toggle.getAttribute("aria-expanded") === "true" && !details.hidden;
		title.click();
		const cardCollapsed = toggle.getAttribute("aria-expanded") === "false" && details.hidden;
		title.click();
		const cardReopened = toggle.getAttribute("aria-expanded") === "true" && !details.hidden;
		return columnOpened && detailsOpened && cardCollapsed && cardReopened;
	})()`) {
		t.Fatal("column toggle, card and Details clicks did not toggle their state")
	}
	settleAppFrames(t, ctx)
	if after := appFetch(t, ctx).Count; after != beforeClicksFetch {
		t.Errorf("column/card/details clicks changed fetch count from %d to %d", beforeClicksFetch, after)
	}
	if afterURL := evalValue[string](t, ctx, `window.location.href`); afterURL != beforeClicksURL {
		t.Errorf("column/card/details clicks navigated from %q to %q", beforeClicksURL, afterURL)
	}

	links := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("a[href]"))
		.filter((a) => (a.getAttribute("href") || "").startsWith("/"))
		.map((a) => a.getAttribute("href"))`)
	if len(links) < 2 {
		t.Fatalf("links on page = %v, want at least All projects and project links", links)
	}
	externalOK := evalValue[bool](t, ctx, `(() => {
		const external = Array.from(document.querySelectorAll("a[href]"))
			.filter((a) => (a.getAttribute("href") || "").startsWith("https://"));
		return external.length > 0 && external.every((a) =>
			(a.getAttribute("href") || "").startsWith("https://github.com/") &&
			a.getAttribute("target") === "_blank" &&
			(a.getAttribute("rel") || "").split(/\s+/).includes("noopener"));
	})()`)
	if !externalOK {
		t.Error("external issue links should point to GitHub with target=_blank and rel=noopener")
	}
	for i := range links {
		if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
			t.Fatalf("failed to reopen page: %v", err)
		}
		waitAppState(t, ctx, "ok")
		expr := fmt.Sprintf(`(() => {
			const links = Array.from(document.querySelectorAll("a[href]"))
				.filter((a) => (a.getAttribute("href") || "").startsWith("/"));
			if (links.length <= %d) return false;
			window.__appClickToken = "pending";
			requestAnimationFrame(() => links[%d].click());
			return true;
		})()`, i, i)
		if !evalValue[bool](t, ctx, expr) {
			t.Fatalf("cannot find link %d", i)
		}
		waitAppClickNavigation(t, ctx)
	}

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to reopen page: %v", err)
	}
	waitAppState(t, ctx, "ok")
	clicked := evalValue[int](t, ctx, `(() => {
		const nodes = Array.from(document.querySelectorAll("button, summary, input, select, textarea, [role='button'], [onclick]")).filter((el) => el.tagName !== "A");
		for (const node of nodes) {
			node.click();
		}
		return nodes.length;
	})()`)
	if clicked == 0 {
		t.Fatal("no clickable expandable element on page")
	}
	_ = evalValue[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to reopen page for fragment links: %v", err)
	}
	waitAppState(t, ctx, "ok")
	// The fixture's single example/app project issues one fleet and one report
	// observe request in the background refresh started after status turns ok.
	waitAppObserveSettled(t, ctx, 2)
	fragmentHrefs := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('a[href^="#"]'))
		.map((a) => a.getAttribute("href"))`)
	for _, want := range []string{"#needs", "#units", "#tasks"} {
		if !slices.Contains(fragmentHrefs, want) {
			t.Errorf("fragment links = %v, missing %q", fragmentHrefs, want)
		}
	}
	_, fragmentBefore := log.snapshot()
	if !evalValue[bool](t, ctx, `(() => {
		for (const selector of ['#overview [data-overview-key="needs"]', '#tasks .task-units-link', '#units .task-view-link']) {
			const node = document.querySelector(selector);
			if (!node) return false;
			node.click();
		}
		return true;
	})()`) {
		t.Fatal("cannot find overview or internal anchor links")
	}
	_ = evalValue[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)
	_, fragmentAfter := log.snapshot()
	if len(fragmentAfter) != len(fragmentBefore) {
		t.Errorf("overview/internal anchor clicks made %d requests, want 0: %v", len(fragmentAfter)-len(fragmentBefore), fragmentAfter[len(fragmentBefore):])
	}
	if hash := evalValue[string](t, ctx, `window.location.hash`); hash != "" {
		t.Errorf("overview/internal anchor clicks changed URL hash to %q", hash)
	}

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/?project=missing%2Frepo")); err != nil {
		t.Fatalf("failed to open unknown project: %v", err)
	}
	waitAppState(t, ctx, "unknown-project")
	clickAppLink(t, ctx, `#status a[href="/"]`)
	waitAppClickNavigation(t, ctx)

	methods, urls := log.snapshot()
	if len(methods) == 0 {
		t.Fatal("no requests from the page were recorded")
	}
	for i, method := range methods {
		if method != http.MethodGet {
			t.Errorf("clicking the page element made a %s request: %s", method, urls[i])
		}
	}
	if methods[0] != http.MethodGet || !strings.HasPrefix(urls[0], "/") {
		t.Errorf("first request = %s %s", methods[0], urls[0])
	}
}

func appActiveLinkHref(t *testing.T, ctx context.Context) string {
	t.Helper()
	return evalValue[string](t, ctx, `(() => {
		const active = document.activeElement;
		if (!active || active.tagName !== "A") return "";
		return active.getAttribute("href") || "";
	})()`)
}

// TestAppProjectLinkFocusPreserved checks that refreshing the page keeps
// keyboard focus on a project link in the navigation and on the "all projects"
// link shown for an unknown project, including when the project list changes.
func TestAppProjectLinkFocusPreserved(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	focused := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('nav#projects a[href="/?project=example%2Fapp"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`)
	if !focused {
		t.Fatal("cannot find or focus the example/app nav link")
	}
	if got := appActiveLinkHref(t, ctx); got != "/?project=example%2Fapp" {
		t.Fatalf("focused link = %q, want %q", got, "/?project=example%2Fapp")
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:01:00+08:00"
	projects, ok := doc["projects"].([]any)
	if !ok {
		t.Fatal("walkthrough sample projects is not an array")
	}
	doc["projects"] = append(projects, "example/extra")
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:01:00+08:00"))
	if got := appActiveLinkHref(t, ctx); got != "/?project=example%2Fapp" {
		t.Errorf("focused link after adding project = %q, want %q", got, "/?project=example%2Fapp")
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:02:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:02:00+08:00"))
	if got := appActiveLinkHref(t, ctx); got != "/?project=example%2Fapp" {
		t.Errorf("focused link after removing project = %q, want %q", got, "/?project=example%2Fapp")
	}

	unknownAPI := newScriptedAPI()
	unknownCtx, _ := openAppPage(t, unknownAPI, "/?project=missing%2Frepo")
	unknownFirst := waitAppRequest(t, unknownAPI)
	replyApp(t, unknownFirst, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
	waitAppState(t, unknownCtx, "unknown-project")

	focused = evalValue[bool](t, unknownCtx, `(() => {
		const link = document.querySelector('#status a[href="/"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`)
	if !focused {
		t.Fatal("cannot find or focus the All projects link in unknown-project state")
	}

	advanceApp(t, unknownCtx, 5*time.Second)
	unknownSecond := waitAppRequest(t, unknownAPI)
	replyApp(t, unknownSecond, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app, example/lib"}`))
	waitAppCondition(t, unknownCtx, `(() => {
		const status = document.getElementById("status");
		return Boolean(status && status.textContent.includes("example/lib"));
	})()`)
	if got := appActiveLinkHref(t, unknownCtx); got != "/" {
		t.Errorf("focused link after refreshing unknown project = %q, want /", got)
	}

	beforeSettled := appFetch(t, unknownCtx).Settled
	advanceApp(t, unknownCtx, 5*time.Second)
	unknownThird := waitAppRequest(t, unknownAPI)
	replyApp(t, unknownThird, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app, example/lib"}`))
	waitAppRequestSettled(t, unknownCtx, beforeSettled)
	settleAppFrames(t, unknownCtx)
	if got := appActiveLinkHref(t, unknownCtx); got != "/" {
		t.Errorf("focused link after refreshing identical unknown project content = %q, want /", got)
	}
}

// TestAppNetworkFailureAndNonUnknown404 checks the stale display when the
// server drops the connection and for a 404 that is not unknown-project.
func TestAppNetworkFailureAndNonUnknown404(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	installConsoleErrorCapture(t, ctx)

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replyApp(t, first, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	abortApp(t, api, second)
	waitAppState(t, ctx, "stale")
	api.dropping.Store(false)
	settleAppFrames(t, ctx)
	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status after connection drop")
	assertContains(t, status, appLocalTime("2026-12-17T10:00:00+08:00"), "status after connection drop")
	assertNotContains(t, status, appLocalTime("2026-12-17T10:05:00+08:00"), "status after connection drop")
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "content kept after connection drop")
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console.error output on network failure = %v, want empty", errors)
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "Question after recovery"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Question after recovery", "content after connection recovery")

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusNotFound, "application/problem+json", []byte(`{"type":"about:blank","detail":"does not exist"}`))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status on a 404 that is not unknown-project")
	assertContains(t, status, appLocalTime("2026-12-17T10:05:00+08:00"), "status on a 404 that is not unknown-project")
	if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
		t.Errorf("section hidden states after non-unknown-project 404 = %v, want all visible", hidden)
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Question after recovery", "content kept after non-unknown-project 404")
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console.error output on non-unknown-project 404 = %v, want empty", errors)
	}
	restoreConsoleErrorCapture(t, ctx)
}

func assertCurrentProjectLinkDistinct(t *testing.T, ctx context.Context, wantHref string) {
	t.Helper()
	styles := appProjectLinkStyles(t, ctx)
	var current *appLinkStyle
	var others []appLinkStyle
	for i := range styles {
		if styles[i].Current {
			if current != nil {
				t.Fatalf("multiple project links have aria-current=page: %+v", styles)
			}
			current = &styles[i]
			continue
		}
		others = append(others, styles[i])
	}
	if current == nil {
		t.Fatalf("no project link has aria-current=page: %+v", styles)
	}
	if current.Href != wantHref {
		t.Errorf("current project link = %q, want %q", current.Href, wantHref)
	}
	if len(others) == 0 {
		t.Fatalf("no other project links to compare: %+v", styles)
	}
	for _, other := range others {
		if linkStylesDiffer(*current, other) {
			return
		}
	}
	t.Errorf("current project link %+v looks identical to other links %+v", *current, others)
}

// TestAppCurrentProjectStyleDistinct checks that the link marked aria-current
// differs visually from the other project links, not only by color.
func TestAppCurrentProjectStyleDistinct(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, base := openAppPage(t, api, "/?project=example%2Fapp")

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	assertCurrentProjectLinkDistinct(t, ctx, "/?project=example%2Fapp")

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to open All projects: %v", err)
	}
	second := waitAppRequest(t, api)
	replySample(t, second, "walkthrough")
	waitAppState(t, ctx, "ok")
	assertCurrentProjectLinkDistinct(t, ctx, "/")
}

type samplePhaseTrendPoint struct {
	Date          string  `json:"date"`
	MedianSeconds float64 `json:"median_seconds"`
	Count         float64 `json:"count"`
}

type samplePhase struct {
	Kind          string                  `json:"kind"`
	Name          string                  `json:"name"`
	FromLabel     string                  `json:"from_label"`
	ToLabel       string                  `json:"to_label"`
	MedianSeconds float64                 `json:"median_seconds"`
	Count         float64                 `json:"count"`
	Trend         []samplePhaseTrendPoint `json:"trend"`
}

type sampleCountTrendPoint struct {
	Date  string  `json:"date"`
	Count float64 `json:"count"`
}

type sampleSumTrendPoint struct {
	Date string  `json:"date"`
	Sum  float64 `json:"sum"`
}

type sampleOutcomeTrendPoint struct {
	Date               string  `json:"date"`
	UnitsLanded        float64 `json:"units_landed"`
	UnitsCompleted     float64 `json:"units_completed"`
	WorkItemsCompleted float64 `json:"work_items_completed"`
	TasksCompleted     float64 `json:"tasks_completed"`
}

type sampleOutcomeStats struct {
	UnitsLanded        float64                   `json:"units_landed"`
	UnitsCompleted     float64                   `json:"units_completed"`
	WorkItemsCompleted float64                   `json:"work_items_completed"`
	TasksCompleted     float64                   `json:"tasks_completed"`
	Trend              []sampleOutcomeTrendPoint `json:"trend"`
}

type sampleStats struct {
	Phases   []samplePhase `json:"phases"`
	Returned struct {
		Count float64                 `json:"count"`
		Trend []sampleCountTrendPoint `json:"trend"`
	} `json:"returned"`
	CI struct {
		MedianSeconds *float64 `json:"median_seconds"`
		Count         float64  `json:"count"`
		Trend         []struct {
			Date          string   `json:"date"`
			MedianSeconds *float64 `json:"median_seconds"`
			Count         float64  `json:"count"`
		} `json:"trend"`
	} `json:"ci"`
	Tokens struct {
		Sum           float64               `json:"sum"`
		Input         float64               `json:"input"`
		Output        float64               `json:"output"`
		CacheRead     float64               `json:"cache_read"`
		CacheCreation float64               `json:"cache_creation"`
		Trend         []sampleSumTrendPoint `json:"trend"`
	} `json:"tokens"`
	Outcomes sampleOutcomeStats `json:"outcomes"`
}

type sampleStatsPage struct {
	Stats []sampleStats `json:"stats"`
}

func appFormatDuration(seconds float64) string {
	total := int(seconds)
	plural := func(count int, unit string) string {
		if count == 1 {
			return fmt.Sprintf("%d %s", count, unit)
		}
		return fmt.Sprintf("%d %ss", count, unit)
	}
	switch {
	case total < 60:
		return "under 1 minute"
	case total < 3600:
		return plural(total/60, "minute")
	case total < 86400:
		hours := total / 3600
		minutes := (total % 3600) / 60
		if minutes == 0 {
			return plural(hours, "hour")
		}
		return plural(hours, "hour") + " " + plural(minutes, "minute")
	default:
		days := total / 86400
		hours := (total % 86400) / 3600
		if hours == 0 {
			return plural(days, "day")
		}
		return plural(days, "day") + " " + plural(hours, "hour")
	}
}

func sampleStatsOf(t *testing.T, name string) sampleStats {
	t.Helper()
	var parsed sampleStatsPage
	if err := json.Unmarshal(sample(t, name), &parsed); err != nil {
		t.Fatalf("failed to parse %s statistics: %v", name, err)
	}
	if len(parsed.Stats) != 1 {
		t.Fatalf("%s sample statistics count = %d, want 1", name, len(parsed.Stats))
	}
	return parsed.Stats[0]
}

func chartForTest(t *testing.T, charts []appChart, key string) appChart {
	t.Helper()
	for _, chart := range charts {
		if chart.Key == key {
			return chart
		}
	}
	t.Fatalf("statistics chart %q not found in %+v", key, charts)
	return appChart{}
}

func appKeyCardText(t *testing.T, ctx context.Context, card, selector string) string {
	t.Helper()
	return queryText(t, ctx, fmt.Sprintf(`#stats .key-card[data-card=%s] %s`, jsLiteral(card), selector))
}

func appZeroTrend(template []any, fields ...string) []any {
	out := make([]any, 0, len(template))
	for _, raw := range template {
		point, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		copied := make(map[string]any, len(point))
		for key, value := range point {
			copied[key] = value
		}
		for _, field := range fields {
			if _, ok := copied[field]; ok {
				copied[field] = float64(0)
			}
		}
		out = append(out, copied)
	}
	return out
}

// TestAppStatsChartsUseSampleData checks that each statistics chart has the
// frozen headings, values and data table and plots the dates and values from
// the sample, and that a null CI median is shown as none.
func TestAppStatsChartsUseSampleData(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	stats := sampleStatsOf(t, "walkthrough")
	charts := appStatsCharts(t, ctx)
	wantKeys := []string{
		"chart:example/app:phase-compare",
		"chart:example/app:phase:unit:started..submitted",
		"chart:example/app:phase:unit:submitted..approved",
		"chart:example/app:phase:unit:submitted..returned",
		"chart:example/app:phase:work-item:started..completed",
		"chart:example/app:phase:task:started..completed",
		"chart:example/app:ci",
		"chart:example/app:outcomes:units_landed",
		"chart:example/app:outcomes:units_completed",
		"chart:example/app:outcomes:work_items_completed",
		"chart:example/app:outcomes:tasks_completed",
		"chart:example/app:returned",
		"chart:example/app:tokens",
		"chart:example/app:token-classes",
	}
	if len(charts) != len(wantKeys) {
		t.Fatalf("statistics chart count = %d, want %d", len(charts), len(wantKeys))
	}
	for i, chart := range charts {
		if chart.Key != wantKeys[i] {
			t.Errorf("chart %d key = %q, want %q", i, chart.Key, wantKeys[i])
		}
		if chart.Title == "" || chart.Unit == "" || chart.Current == "" ||
			chart.Range != "Date range: 2026-11-18 to 2026-12-17" {
			t.Errorf("chart %q headings = %+v, want title, unit, current and 30-day range", chart.Key, chart)
		}
		for _, part := range []string{chart.Title, chart.Unit, chart.Current, chart.Range} {
			if !strings.Contains(chart.Label, part) {
				t.Errorf("chart %q aria-label = %q, should contain %q", chart.Key, chart.Label, part)
			}
		}
		if chart.DetailsKey != chart.Key || chart.Summary != "Data table" || chart.Open {
			t.Errorf("chart %q data table = key %q summary %q open %v", chart.Key, chart.DetailsKey, chart.Summary, chart.Open)
		}
	}

	compare := chartForTest(t, charts, "chart:example/app:phase-compare")
	if compare.Title != "Phase duration" || compare.Unit != "Median time per transition" ||
		compare.Current != "Slowest: 2 hours (Task (In progress → Completed))" {
		t.Errorf("phase compare headings = %+v", compare)
	}
	wantCompareLabels := []string{
		"Unit (In progress → Submitted)", "Unit (Submitted → Approved)",
		"Unit (Submitted → Returned)", "Work item (In progress → Completed)",
		"Task (In progress → Completed)",
	}
	wantCompareValues := []string{"3600", "1800", "1200", "900", "7200"}
	if len(compare.Points) != len(wantCompareLabels) {
		t.Fatalf("phase compare rows = %d, want %d", len(compare.Points), len(wantCompareLabels))
	}
	for i, point := range compare.Points {
		if point.Label != wantCompareLabels[i] || point.Value != wantCompareValues[i] ||
			!strings.Contains(point.Title, wantCompareLabels[i]) {
			t.Errorf("phase compare row %d = %+v, want %q value %q", i, point, wantCompareLabels[i], wantCompareValues[i])
		}
	}

	kindNames := map[string]string{"task": "Task", "unit": "Unit", "work-item": "Work item"}
	for _, phase := range stats.Phases {
		key := fmt.Sprintf("chart:example/app:phase:%s:%s", phase.Kind, phase.Name)
		chart := chartForTest(t, charts, key)
		wantTitle := fmt.Sprintf("Time for %s (%s → %s)", kindNames[phase.Kind], phase.FromLabel, phase.ToLabel)
		if chart.Title != wantTitle || chart.Unit != "Median duration" {
			t.Errorf("phase chart %q headings = %+v, want title %q", key, chart, wantTitle)
		}
		if len(chart.Points) != len(phase.Trend) {
			t.Errorf("phase chart %q points = %d, want %d", key, len(chart.Points), len(phase.Trend))
			continue
		}
		for i, point := range phase.Trend {
			actual := chart.Points[i]
			value := strconv.FormatFloat(point.MedianSeconds, 'f', -1, 64)
			label := appFormatDuration(point.MedianSeconds)
			if actual.Date != point.Date || actual.Value != value || actual.Label != label ||
				!strings.Contains(actual.Title, point.Date) || !strings.Contains(actual.Title, label) {
				t.Errorf("phase chart %q point %d = %+v, want date %s value %s label %s",
					key, i, actual, point.Date, value, label)
			}
		}
	}

	ci := chartForTest(t, charts, "chart:example/app:ci")
	if ci.Title != "CI duration" || ci.Unit != "Median duration" ||
		ci.Current != "Latest: 9 minutes (2026-12-16)" {
		t.Errorf("CI chart headings = %+v", ci)
	}
	if len(ci.Points) != len(stats.CI.Trend) {
		t.Errorf("CI chart points = %d, want %d", len(ci.Points), len(stats.CI.Trend))
	} else {
		for i, point := range stats.CI.Trend {
			if point.MedianSeconds == nil {
				t.Fatalf("sample CI trend point %d has null median", i)
			}
			actual := ci.Points[i]
			value := strconv.FormatFloat(*point.MedianSeconds, 'f', -1, 64)
			label := appFormatDuration(*point.MedianSeconds)
			if actual.Date != point.Date || actual.Value != value || actual.Label != label ||
				!strings.Contains(actual.Title, point.Date) || !strings.Contains(actual.Title, label) {
				t.Errorf("CI chart point %d = %+v, want date %s value %s label %s",
					i, actual, point.Date, value, label)
			}
		}
	}

	returned := chartForTest(t, charts, "chart:example/app:returned")
	if returned.Title != "Returns" || returned.Unit != "Returns per day" ||
		returned.Current != "Latest: 0 (2026-12-17)" {
		t.Errorf("returns chart headings = %+v", returned)
	}
	if len(returned.Points) != len(stats.Returned.Trend) {
		t.Errorf("returns chart points = %d, want %d", len(returned.Points), len(stats.Returned.Trend))
	} else {
		for i, point := range stats.Returned.Trend {
			actual := returned.Points[i]
			value := strconv.FormatFloat(point.Count, 'f', -1, 64)
			if actual.Date != point.Date || actual.Value != value {
				t.Errorf("returns chart point %d = %+v, want date %s value %s", i, actual, point.Date, value)
			}
		}
	}

	outcomeFields := []struct {
		field string
		title string
	}{
		{"units_landed", "Units landed"},
		{"units_completed", "Units completed"},
		{"work_items_completed", "Work items completed"},
		{"tasks_completed", "Tasks completed"},
	}
	for _, tc := range outcomeFields {
		key := "chart:example/app:outcomes:" + tc.field
		chart := chartForTest(t, charts, key)
		if chart.Title != tc.title || chart.Unit != "Count per day" {
			t.Errorf("outcome chart %q headings = %+v", key, chart)
		}
		if len(chart.Points) != len(stats.Outcomes.Trend) {
			t.Errorf("outcome chart %q points = %d, want %d", key, len(chart.Points), len(stats.Outcomes.Trend))
			continue
		}
		for i, point := range stats.Outcomes.Trend {
			var value float64
			switch tc.field {
			case "units_landed":
				value = point.UnitsLanded
			case "units_completed":
				value = point.UnitsCompleted
			case "work_items_completed":
				value = point.WorkItemsCompleted
			case "tasks_completed":
				value = point.TasksCompleted
			}
			actual := chart.Points[i]
			want := strconv.FormatFloat(value, 'f', -1, 64)
			if actual.Date != point.Date || actual.Value != want {
				t.Errorf("outcome chart %q point %d = %+v, want date %s value %s", key, i, actual, point.Date, want)
			}
		}
	}

	tokens := chartForTest(t, charts, "chart:example/app:tokens")
	if tokens.Title != "Token usage by day" || tokens.Unit != "Tokens" ||
		tokens.Current != "Latest: 10K tokens (exact 10,000)" {
		t.Errorf("token chart headings = %+v", tokens)
	}
	if len(tokens.Points) != len(stats.Tokens.Trend) {
		t.Errorf("token chart points = %d, want %d", len(tokens.Points), len(stats.Tokens.Trend))
	} else {
		for i, point := range stats.Tokens.Trend {
			actual := tokens.Points[i]
			value := strconv.FormatFloat(point.Sum, 'f', -1, 64)
			if actual.Date != point.Date || actual.Value != value {
				t.Errorf("token chart point %d = %+v, want date %s value %s", i, actual, point.Date, value)
			}
		}
		last := tokens.Points[len(tokens.Points)-1]
		if last.Label != "10K" || !strings.Contains(last.Title, "10,000 tokens") ||
			!strings.Contains(last.Title, "Input 5,000") {
			t.Errorf("token chart last point = %+v", last)
		}
	}

	classes := chartForTest(t, charts, "chart:example/app:token-classes")
	if classes.Title != "Token usage by class" || classes.Unit != "Tokens" ||
		classes.Current != "Total: 120K tokens (exact 120,000)" {
		t.Errorf("token class chart headings = %+v", classes)
	}
	wantClassLabels := []string{"Input", "Cache read", "Output", "Cache creation"}
	wantClassValues := []string{"60000", "30000", "20000", "10000"}
	wantClassTitles := []string{
		"Input: 60K (Exact: 60,000, 50.0%)",
		"Cache read: 30K (Exact: 30,000, 25.0%)",
		"Output: 20K (Exact: 20,000, 16.7%)",
		"Cache creation: 10K (Exact: 10,000, 8.3%)",
	}
	if len(classes.Points) != len(wantClassLabels) {
		t.Fatalf("token class rows = %d, want %d", len(classes.Points), len(wantClassLabels))
	}
	for i, point := range classes.Points {
		if point.Label != wantClassLabels[i] || point.Value != wantClassValues[i] || point.Title != wantClassTitles[i] {
			t.Errorf("token class row %d = %+v, want %q %q %q",
				i, point, wantClassLabels[i], wantClassValues[i], wantClassTitles[i])
		}
	}

	doc := sampleDocument(t, "walkthrough")
	statsEntries, ok := doc["stats"].([]any)
	if !ok || len(statsEntries) == 0 {
		t.Fatal("walkthrough sample has no statistics entry")
	}
	stat, ok := statsEntries[0].(map[string]any)
	if !ok {
		t.Fatal("walkthrough sample statistics entry is invalid")
	}
	doc["now"] = "2026-12-17T10:05:00+08:00"
	stat["ci"] = map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}}
	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppRequestSettled(t, ctx, beforeSettled)
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	settleAppFrames(t, ctx)
	if got := appKeyCardText(t, ctx, "ci-duration", ".stat-value"); got != "None" {
		t.Errorf("CI value when CI is null = %q, want None", got)
	}
	if got := appKeyCardText(t, ctx, "ci-duration", ".stat-meta"); got != "No CI records in the last 30 days" {
		t.Errorf("CI meta when CI is null = %q", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:ci"] .chart-current`); got != "Latest: None" {
		t.Errorf("CI chart current when CI is null = %q, want Latest: None", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:ci"] .chart-empty`); got != "No CI records in the last 30 days" {
		t.Errorf("CI chart empty when CI is null = %q", got)
	}
}

// TestAppStatsMissingFieldsAndZeroStates checks missing statistics objects,
// all-zero 30-day data and reported content without charts in the app flow.
func TestAppStatsMissingFieldsAndZeroStates(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	assertNoStatsPlaceholders(t, ctx)

	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:00:00+08:00"
	entry := doc["stats"].([]any)[0].(map[string]any)
	returned := entry["returned"].(map[string]any)
	entry["phases"] = []any{}
	entry["returned"] = map[string]any{
		"count": float64(0),
		"trend": appZeroTrend(returned["trend"].([]any), "count"),
	}
	delete(entry, "ci")
	delete(entry, "tokens")
	delete(entry, "reported_content")
	delete(entry, "outcomes")
	replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))

	if got := queryText(t, ctx, `#stats article.stats .stats-project`); got != "example/app" {
		t.Errorf("missing-fields project heading = %q", got)
	}
	if got := queryText(t, ctx, `#stats article.stats .stats-window`); got != "Window: 2026-11-18 to 2026-12-17 (last 30 local calendar days)" {
		t.Errorf("missing-fields window = %q", got)
	}
	if got := appKeyCardText(t, ctx, "returns", ".stat-value"); got != "0 times" {
		t.Errorf("missing-fields returns = %q, want 0 times", got)
	}
	for _, card := range []string{"ci-duration", "tokens", "units-finished"} {
		if got := appKeyCardText(t, ctx, card, ".stat-value"); got != "Unavailable" {
			t.Errorf("missing-fields %s value = %q, want Unavailable", card, got)
		}
		if got := appKeyCardText(t, ctx, card, ".stat-meta"); got != "Unavailable" {
			t.Errorf("missing-fields %s meta = %q, want Unavailable", card, got)
		}
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:phase-compare"] .chart-current`); got != "None" {
		t.Errorf("missing-fields phase compare current = %q, want None", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:phase-compare"] .chart-empty`); got != "No completed items in the last 30 days" {
		t.Errorf("missing-fields phase compare empty = %q", got)
	}
	if got := queryText(t, ctx, `#stats .phase-trends-empty`); got != "No phase trends in the last 30 days" {
		t.Errorf("missing-fields phase trends note = %q", got)
	}
	for _, key := range []string{
		"chart:example/app:ci", "chart:example/app:tokens", "chart:example/app:token-classes",
		"chart:example/app:outcomes:units_landed", "chart:example/app:outcomes:units_completed",
		"chart:example/app:outcomes:work_items_completed", "chart:example/app:outcomes:tasks_completed",
	} {
		if got := queryText(t, ctx, fmt.Sprintf(`#stats [data-chart-key=%s] .chart-current`, jsLiteral(key))); got != "Unavailable" {
			t.Errorf("missing-fields chart %s current = %q, want Unavailable", key, got)
		}
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:returned"] .chart-current`); got != "Latest: 0 (2026-12-17)" {
		t.Errorf("missing-fields returns current = %q", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:returned"] .chart-empty`); got != "No returns in the last 30 days" {
		t.Errorf("missing-fields returns empty = %q", got)
	}
	for _, field := range []string{"required", "missing", "mismatched", "corrected"} {
		if got := queryText(t, ctx, fmt.Sprintf(`#stats .reported-content dd[data-field=%s]`, jsLiteral(field))); got != "Unavailable" {
			t.Errorf("missing-fields reported content %s = %q, want Unavailable", field, got)
		}
	}
	if got := countNodes(t, ctx, `#stats .reported-content svg, #stats .reported-content canvas, #stats .reported-content .stat-chart, #stats .reported-content .chart`); got != 0 {
		t.Errorf("missing-fields reported content charts = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart`); got != 9 {
		t.Errorf("missing-fields statistics charts = %d, want 9", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart > details.trend-details`); got != 9 {
		t.Errorf("missing-fields data tables = %d, want 9", got)
	}

	zeroDoc := sampleDocument(t, "walkthrough")
	zeroDoc["now"] = "2026-12-17T10:05:00+08:00"
	zeroEntry := zeroDoc["stats"].([]any)[0].(map[string]any)
	returnedTrend := zeroEntry["returned"].(map[string]any)["trend"].([]any)
	tokensTrend := zeroEntry["tokens"].(map[string]any)["trend"].([]any)
	outcomesTrend := zeroEntry["outcomes"].(map[string]any)["trend"].([]any)
	zeroEntry["phases"] = []any{}
	zeroEntry["returned"] = map[string]any{"count": float64(0), "trend": appZeroTrend(returnedTrend, "count")}
	zeroEntry["ci"] = map[string]any{"median_seconds": nil, "count": float64(0), "trend": []any{}}
	zeroEntry["tokens"] = map[string]any{
		"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
		"trend": appZeroTrend(tokensTrend, "sum", "input", "output", "cache_read", "cache_creation"),
	}
	zeroEntry["outcomes"] = map[string]any{
		"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0,
		"trend": appZeroTrend(outcomesTrend, "units_landed", "units_completed", "work_items_completed", "tasks_completed"),
	}
	zeroEntry["reported_content"] = map[string]any{"required": 0, "missing": 0, "mismatched": 0, "corrected": 0}
	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, zeroDoc))
	waitAppRequestSettled(t, ctx, beforeSettled)
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	settleAppFrames(t, ctx)

	for _, want := range []struct {
		card, selector, value string
	}{
		{"returns", ".stat-value", "0 times"},
		{"returns", ".stat-meta", "Last 30 days"},
		{"ci-duration", ".stat-value", "None"},
		{"ci-duration", ".stat-meta", "No CI records in the last 30 days"},
		{"tokens", ".stat-value", "0 tokens"},
		{"tokens", ".stat-meta", "Exact: 0 tokens"},
		{"units-finished", ".stat-value", "0"},
		{"units-finished", ".stat-meta", "0 landed · 0 completed"},
	} {
		if got := appKeyCardText(t, ctx, want.card, want.selector); got != want.value {
			t.Errorf("zero key card %s %s = %q, want %q", want.card, want.selector, got, want.value)
		}
	}
	if got := queryText(t, ctx, `#stats article.stats .stats-window`); got != "Window: 2026-11-18 to 2026-12-17 (last 30 local calendar days)" {
		t.Errorf("zero window = %q", got)
	}
	emptyCharts := map[string]string{
		"chart:example/app:ci":                            "No CI records in the last 30 days",
		"chart:example/app:returned":                      "No returns in the last 30 days",
		"chart:example/app:tokens":                        "No attributed tokens in the last 30 days",
		"chart:example/app:token-classes":                 "No attributed tokens in the last 30 days",
		"chart:example/app:outcomes:units_landed":         "No units landed in the last 30 days",
		"chart:example/app:outcomes:units_completed":      "No units completed in the last 30 days",
		"chart:example/app:outcomes:work_items_completed": "No work items completed in the last 30 days",
		"chart:example/app:outcomes:tasks_completed":      "No tasks completed in the last 30 days",
	}
	for key, want := range emptyCharts {
		if got := queryText(t, ctx, fmt.Sprintf(`#stats [data-chart-key=%s] .chart-empty`, jsLiteral(key))); got != want {
			t.Errorf("zero chart %s empty text = %q, want %q", key, got, want)
		}
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:tokens"] .chart-current`); got != "Latest: 0 tokens (exact 0)" {
		t.Errorf("zero token chart current = %q", got)
	}
	if got := queryText(t, ctx, `#stats [data-chart-key="chart:example/app:token-classes"] .chart-current`); got != "Total: 0 tokens (exact 0)" {
		t.Errorf("zero token class current = %q", got)
	}
	for _, field := range []string{"required", "missing", "mismatched", "corrected"} {
		if got := queryText(t, ctx, fmt.Sprintf(`#stats .reported-content dd[data-field=%s]`, jsLiteral(field))); got != "0" {
			t.Errorf("zero reported content %s = %q, want 0", field, got)
		}
	}
	if got := countNodes(t, ctx, `#stats .reported-content svg, #stats .reported-content canvas, #stats .reported-content .stat-chart, #stats .reported-content .chart`); got != 0 {
		t.Errorf("zero reported content charts = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart`); got != 9 {
		t.Errorf("zero statistics charts = %d, want 9", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart > details.trend-details[open]`); got != 0 {
		t.Errorf("zero open data tables = %d, want 0", got)
	}
}

// TestAppStatsRefreshNoRedraw checks that an unchanged 5-second refresh keeps
// open statistics details, focus, scroll and chart nodes, and refreshed values
// update the cards, charts and table.
func TestAppStatsRefreshNoRedraw(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))

	before := evalValue[struct {
		Open    bool    `json:"open"`
		Focus   string  `json:"focus"`
		ScrollY float64 `json:"scrollY"`
	}](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		if (!method || !token) return { open: false };
		window.__statsMethodDetails = method;
		window.__statsTokenDetails = token;
		window.__statsTokenChart = document.querySelector('#stats [data-chart-key="chart:example/app:tokens"]');
		method.open = true;
		token.open = true;
		const summary = token.querySelector(":scope > summary");
		summary.focus();
		window.scrollTo(0, 200);
		return {
			open: method.open && token.open,
			focus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			scrollY: window.scrollY,
		};
	})()`)
	if !before.Open || before.Focus != "chart:example/app:tokens" || before.ScrollY <= 0 {
		t.Fatalf("initial statistics open/focus/scroll = %+v", before)
	}
	requestCount := appFetch(t, ctx).Count
	assertNoAppRequest(t, ctx, requestCount)

	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", ""))
	waitAppRequestSettled(t, ctx, beforeSettled)
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	settleAppFrames(t, ctx)
	unchanged := evalValue[struct {
		SameMethod bool    `json:"sameMethod"`
		SameToken  bool    `json:"sameToken"`
		SameChart  bool    `json:"sameChart"`
		MethodOpen bool    `json:"methodOpen"`
		TokenOpen  bool    `json:"tokenOpen"`
		Focus      string  `json:"focus"`
		ScrollY    float64 `json:"scrollY"`
		Card       string  `json:"card"`
		Current    string  `json:"current"`
	}](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const chart = document.querySelector('#stats [data-chart-key="chart:example/app:tokens"]');
		const card = document.querySelector('#stats .key-card[data-card="tokens"]');
		return {
			sameMethod: method === window.__statsMethodDetails,
			sameToken: token === window.__statsTokenDetails,
			sameChart: chart === window.__statsTokenChart,
			methodOpen: Boolean(method && method.open),
			tokenOpen: Boolean(token && token.open),
			focus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			scrollY: window.scrollY,
			card: card ? (card.querySelector(".stat-value")?.textContent || "") : "",
			current: chart ? (chart.querySelector(".chart-current")?.textContent || "") : "",
		};
	})()`)
	if !unchanged.SameMethod || !unchanged.SameToken || !unchanged.SameChart ||
		!unchanged.MethodOpen || !unchanged.TokenOpen {
		t.Errorf("unchanged refresh rebuilt or closed statistics details: %+v", unchanged)
	}
	if unchanged.Focus != before.Focus || unchanged.ScrollY != before.ScrollY {
		t.Errorf("unchanged refresh focus/scroll = %q/%v, want %q/%v",
			unchanged.Focus, unchanged.ScrollY, before.Focus, before.ScrollY)
	}
	if unchanged.Card != "120K tokens" || unchanged.Current != "Latest: 10K tokens (exact 10,000)" {
		t.Errorf("unchanged refresh token card/current = %q / %q", unchanged.Card, unchanged.Current)
	}

	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:10:00+08:00"
	entry := doc["stats"].([]any)[0].(map[string]any)
	tokens := entry["tokens"].(map[string]any)
	tokens["sum"] = float64(150000)
	tokens["input"] = float64(80000)
	tokens["output"] = float64(25000)
	tokens["cache_read"] = float64(30000)
	tokens["cache_creation"] = float64(15000)
	trend := tokens["trend"].([]any)
	lastPoint := trend[len(trend)-1].(map[string]any)
	lastPoint["sum"] = float64(40000)
	lastPoint["input"] = float64(20000)
	lastPoint["output"] = float64(6000)
	lastPoint["cache_read"] = float64(12000)
	lastPoint["cache_creation"] = float64(2000)
	beforeSettled = appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppRequestSettled(t, ctx, beforeSettled)
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:10:00+08:00"))
	settleAppFrames(t, ctx)
	updated := evalValue[struct {
		Replaced   bool     `json:"replaced"`
		MethodOpen bool     `json:"methodOpen"`
		TokenOpen  bool     `json:"tokenOpen"`
		Focus      string   `json:"focus"`
		Card       string   `json:"card"`
		Meta       string   `json:"meta"`
		Current    string   `json:"current"`
		Classes    string   `json:"classes"`
		LastValue  string   `json:"lastValue"`
		LastTable  []string `json:"lastTable"`
		ScrollY    float64  `json:"scrollY"`
	}](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const chart = document.querySelector('#stats [data-chart-key="chart:example/app:tokens"]');
		const classes = document.querySelector('#stats [data-chart-key="chart:example/app:token-classes"]');
		const card = document.querySelector('#stats .key-card[data-card="tokens"]');
		const points = chart ? Array.from(chart.querySelectorAll('[data-point]')) : [];
		const last = points.length ? points[points.length - 1] : null;
		const rows = token ? Array.from(token.querySelectorAll('tbody tr')) : [];
		const lastRow = rows.length
			? Array.from(rows[rows.length - 1].children).map((td) => td.textContent || '')
			: [];
		return {
			replaced: chart !== window.__statsTokenChart,
			methodOpen: Boolean(method && method.open),
			tokenOpen: Boolean(token && token.open),
			focus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			card: card ? (card.querySelector(".stat-value")?.textContent || "") : "",
			meta: card ? (card.querySelector(".stat-meta")?.textContent || "") : "",
			current: chart ? (chart.querySelector(".chart-current")?.textContent || "") : "",
			classes: classes ? (classes.querySelector(".chart-current")?.textContent || "") : "",
			lastValue: last ? (last.dataset.value || "") : "",
			lastTable: lastRow,
			scrollY: window.scrollY,
		};
	})()`)
	if updated.Replaced {
		t.Error("changed statistics content replaced the token chart instead of patching it in place")
	}
	if !updated.MethodOpen || !updated.TokenOpen {
		t.Errorf("changed refresh closed statistics details: method=%v token=%v", updated.MethodOpen, updated.TokenOpen)
	}
	if updated.Focus != before.Focus || updated.ScrollY != before.ScrollY {
		t.Errorf("changed refresh focus/scroll = %q/%v, want %q/%v",
			updated.Focus, updated.ScrollY, before.Focus, before.ScrollY)
	}
	if updated.Card != "150K tokens" || updated.Meta != "Exact: 150,000 tokens" ||
		updated.Current != "Latest: 40K tokens (exact 40,000)" ||
		updated.Classes != "Total: 150K tokens (exact 150,000)" || updated.LastValue != "40000" {
		t.Errorf("updated statistics card/current/classes/point = %q / %q / %q / %q",
			updated.Card, updated.Current, updated.Classes, updated.LastValue)
	}
	if !slices.Equal(updated.LastTable, []string{"2026-12-17", "40,000", "20,000", "6,000", "12,000", "2,000"}) {
		t.Errorf("updated token table last row = %v", updated.LastTable)
	}
}

// TestAppStatsChartClickKeyboardAndTooltip checks that a real click focuses a
// chart plot, real arrow/Home/End/Escape keys move and clear the tooltip, and
// chart interaction sends no extra requests.
func TestAppStatsChartClickKeyboardAndTooltip(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("set desktop viewport: %v", err)
	}

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	settleAppFrames(t, ctx)
	if n := countNodes(t, ctx, `#stats .chart-tooltip[role="tooltip"][hidden]`); n != 14 {
		t.Errorf("hidden chart tooltips = %d, want 14", n)
	}

	point := evalValue[*struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}](t, ctx, `(() => {
		const plot = document.querySelector('#stats [data-focus-key="chart-plot:chart:example/app:ci"]');
		if (!plot) return null;
		plot.scrollIntoView({ block: "center" });
		const rect = plot.getBoundingClientRect();
		return { x: rect.left + 4, y: rect.top + 4 };
	})()`)
	if point == nil {
		t.Fatal("cannot find CI chart plot")
	}
	if _, err := chromedp.Run(ctx, chromedp.MouseClickXY(point.X, point.Y)); err != nil {
		t.Fatalf("mouse click on CI chart: %v", err)
	}
	if got := evalValue[string](t, ctx, `document.activeElement && document.activeElement.dataset
		? (document.activeElement.dataset.focusKey || "") : ""`); got != "chart-plot:chart:example/app:ci" {
		t.Fatalf("focused chart after click = %q, want chart-plot:chart:example/app:ci", got)
	}
	requestCount := appFetch(t, ctx).Count

	type appTipState struct {
		Hidden     bool   `json:"hidden"`
		Text       string `json:"text"`
		Active     int    `json:"active"`
		ActiveDate string `json:"activeDate"`
		WithinPlot bool   `json:"withinPlot"`
	}
	readTip := func() appTipState {
		t.Helper()
		return evalValue[appTipState](t, ctx, `(() => {
			const plot = document.querySelector('#stats [data-focus-key="chart-plot:chart:example/app:ci"]');
			const tooltip = plot ? plot.querySelector(':scope > .chart-tooltip') : null;
			const active = plot ? plot.querySelector('[data-point][data-active="true"]') : null;
			const plotRect = plot ? plot.getBoundingClientRect() : null;
			const tipRect = tooltip ? tooltip.getBoundingClientRect() : null;
			return {
				hidden: tooltip ? tooltip.hidden : true,
				text: tooltip ? tooltip.textContent : "",
				active: plot ? plot.querySelectorAll('[data-point][data-active="true"]').length : 0,
				activeDate: active ? (active.dataset.date || "") : "",
				withinPlot: Boolean(plotRect && tipRect && !tooltip.hidden &&
					tipRect.left >= plotRect.left - 1 && tipRect.right <= plotRect.right + 1 &&
					tipRect.top >= plotRect.top - 1 && tipRect.bottom <= plotRect.bottom + 1),
			};
		})()`)
	}
	press := func(keys string) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent(keys)); err != nil {
			t.Fatalf("key event %q failed: %v", keys, err)
		}
	}
	if initial := readTip(); !initial.Hidden || initial.Active != 0 || initial.Text != "" {
		t.Errorf("initial CI tooltip = %+v, want hidden and empty", initial)
	}
	press(kb.ArrowRight)
	if firstTip := readTip(); firstTip.Hidden || firstTip.Active != 1 ||
		firstTip.ActiveDate != "2026-12-15" || firstTip.Text != "2026-12-15: 10 minutes, 3 runs" ||
		!firstTip.WithinPlot {
		t.Errorf("CI first point tooltip = %+v", firstTip)
	}
	press(kb.ArrowRight)
	if secondTip := readTip(); secondTip.Hidden || secondTip.ActiveDate != "2026-12-16" ||
		secondTip.Text != "2026-12-16: 9 minutes, 4 runs" {
		t.Errorf("CI second point tooltip = %+v", secondTip)
	}
	press(kb.End)
	if endTip := readTip(); endTip.ActiveDate != "2026-12-16" {
		t.Errorf("CI End active date = %q", endTip.ActiveDate)
	}
	press(kb.ArrowLeft)
	if leftTip := readTip(); leftTip.ActiveDate != "2026-12-15" {
		t.Errorf("CI ArrowLeft active date = %q", leftTip.ActiveDate)
	}
	press(kb.Home)
	if homeTip := readTip(); homeTip.ActiveDate != "2026-12-15" {
		t.Errorf("CI Home active date = %q", homeTip.ActiveDate)
	}
	press(kb.Escape)
	if cleared := readTip(); !cleared.Hidden || cleared.Active != 0 || cleared.Text != "" {
		t.Errorf("CI Escape tooltip = %+v, want hidden and cleared", cleared)
	}
	assertNoAppRequest(t, ctx, requestCount)
}

// TestAppDelayedTrendKeepsLatestContent holds /trend.js while the first read
// times out and the second read arrives, then lets it finish and checks that a
// stale read does not clear the newer content or make the status inconsistent.
func TestAppDelayedTrendKeepsLatestContent(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	files := http.FileServerFS(WebFS())
	trendRequested := make(chan struct{}, 4)
	releaseTrend := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseTrend) })
	}
	t.Cleanup(release)
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		if r.URL.Path != "/trend.js" {
			return false
		}
		select {
		case trendRequested <- struct{}{}:
		default:
		}
		select {
		case <-releaseTrend:
			files.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
		return true
	})
	ctx, _ := openAppPageAt(t, base, "/")

	first := waitAppRequest(t, api)
	replyApp(t, first, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:00:00+08:00", "First question"))
	select {
	case <-trendRequested:
	case <-time.After(5 * time.Second):
		t.Fatal("page did not request /trend.js")
	}

	assertConsistent := func(label string) {
		t.Helper()
		waiting := countNodes(t, ctx, "#needs .waiting-item")
		status := queryStatusText(t, ctx)
		if waiting > 0 && strings.Contains(status, "no content loaded yet") {
			t.Errorf("%s: sections have %d items, but status says %q", label, waiting, status)
		}
	}

	advanceApp(t, ctx, 10*time.Second)
	waitAppState(t, ctx, "stale")
	settleAppFrames(t, ctx)
	assertConsistent("after first read timeout")

	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "Second question"))
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	assertConsistent("after second response arrives")

	release()
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	settleAppFrames(t, ctx)
	waitingText := queryText(t, ctx, "#needs")
	assertContains(t, waitingText, "Second question", "content after releasing trend module")
	assertNotContains(t, waitingText, "First question", "content after releasing trend module")
	assertConsistent("after second read completes and shows ok")
}

func appStatusLiveRegionCount(t *testing.T, ctx context.Context) int {
	t.Helper()
	return evalValue[int](t, ctx, `(() => {
		const status = document.getElementById("status");
		if (!status) return 0;
		let count = 0;
		if (status.getAttribute("role") === "status" || status.hasAttribute("aria-live")) {
			count += 1;
		}
		count += status.querySelectorAll('[role="status"], [aria-live]').length;
		return count;
	})()`)
}

func appStatusMutations(t *testing.T, ctx context.Context) int {
	t.Helper()
	return evalValue[int](t, ctx, `window.__statusMutations || 0`)
}

// TestAppLiveStatusRegionQuiet checks that the status live region changes on
// state transitions but not on every successful refresh, while the content
// time sits outside the live region.
func TestAppLiveStatusRegionQuiet(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	settleAppFrames(t, ctx)

	if got := evalValue[string](t, ctx, `document.getElementById("status-time").textContent`); got != "content as of "+appLocalTime("2026-12-17T10:00:00+08:00") {
		t.Errorf("#status-time = %q, want local status time with UTC offset", got)
	}
	if status := queryStatusText(t, ctx); strings.Contains(status, "2026-12-17 10:00:00") || strings.Contains(status, "UTC+08:00") {
		t.Errorf("status shows the server-local time literal: %q", status)
	}

	if count := appStatusLiveRegionCount(t, ctx); count != 1 {
		t.Errorf("live region count in #status = %d, want 1", count)
	}
	if live := appStatusLiveText(t, ctx); strings.Contains(live, "02:00:00") || strings.Contains(live, "content as of") {
		t.Errorf("live region text %q must not include content time", live)
	}
	timeOutsideLive := evalValue[bool](t, ctx, `(() => {
		const status = document.getElementById("status");
		if (!status) return false;
		const live = status.querySelector('[role="status"], [aria-live]') || status;
		const time = document.getElementById("status-time");
		return Boolean(time && !live.contains(time));
	})()`)
	if !timeOutsideLive {
		t.Error("content time must be outside the live region")
	}

	if !evalValue[bool](t, ctx, `(() => {
		const status = document.getElementById("status");
		const live = status.querySelector('[role="status"], [aria-live]') || status;
		window.__statusMutations = 0;
		window.__statusObserver = new MutationObserver((records) => {
			window.__statusMutations += records.length;
		});
		window.__statusObserver.observe(live, { childList: true, subtree: true, characterData: true });
		return true;
	})()`) {
		t.Fatal("failed to install status live region observer")
	}

	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", ""))
	waitAppRequestSettled(t, ctx, beforeSettled)
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	settleAppFrames(t, ctx)
	if got := appStatusMutations(t, ctx); got != 0 {
		t.Errorf("between two successful reads differing only in now, live region had %d DOM mutations, want 0", got)
	}

	beforeSettled = appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	if got := appStatusMutations(t, ctx); got != 1 {
		t.Errorf("live region had %d DOM mutations going from ok to stale, want 1", got)
	}
	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "stale state")
	assertContains(t, status, appLocalTime("2026-12-17T10:05:00+08:00"), "stale state")
	if live := appStatusLiveText(t, ctx); strings.Contains(live, "02:05:00") || strings.Contains(live, "content as of") {
		t.Errorf("live region text in stale state %q must not include content time", live)
	}

	beforeSettled = appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	replyApp(t, fourth, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	if got := appStatusMutations(t, ctx); got != 1 {
		t.Errorf("after two identical failures in a row, live region had %d DOM mutations, want still 1", got)
	}
	if state := evalValue[string](t, ctx, `document.getElementById("status").dataset.state`); state != "stale" {
		t.Errorf("#status data-state after consecutive failures = %q, want stale", state)
	}
}

// TestAppMissingSectionsAreStale checks that a 200 response missing any of the
// required arrays enters stale without replacing the displayed content.
func TestAppMissingSectionsAreStale(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	replyApp(t, first, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	displayed := appLocalTime("2026-12-17T10:00:00+08:00")
	statsBefore := queryText(t, ctx, `#stats article.stats`)
	statsChartsBefore := countNodes(t, ctx, `#stats .stat-chart`)

	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing waiting", func(doc map[string]any) { delete(doc, "waiting") }},
		{"empty object", func(doc map[string]any) {
			for key := range doc {
				delete(doc, key)
			}
		}},
		{"projects is not an array", func(doc map[string]any) { doc["projects"] = "example/app" }},
		{"missing anomalies", func(doc map[string]any) { delete(doc, "anomalies") }},
		{"anomalies is null", func(doc map[string]any) { doc["anomalies"] = nil }},
		{"stats is not an array", func(doc map[string]any) { doc["stats"] = map[string]any{} }},
		{"finished missing", func(doc map[string]any) { delete(doc, "finished") }},
		{"decisions is null", func(doc map[string]any) { doc["decisions"] = nil }},
		{"sessions is not an array", func(doc map[string]any) { doc["sessions"] = "x" }},
		{"active missing", func(doc map[string]any) { delete(doc, "active") }},
		{"active.tasks is not an array", func(doc map[string]any) {
			active, ok := doc["active"].(map[string]any)
			if ok {
				active["tasks"] = nil
			}
		}},
		{"active.units is not an array", func(doc map[string]any) {
			active, ok := doc["active"].(map[string]any)
			if ok {
				active["units"] = map[string]any{}
			}
		}},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beforeSettled := appFetch(t, ctx).Settled
			advanceApp(t, ctx, 5*time.Second)
			req := waitAppRequest(t, api)
			assertDashboardRequest(t, req, "")
			doc := sampleDocument(t, "walkthrough")
			doc["now"] = "2026-12-17T11:00:00+08:00"
			tc.mutate(doc)
			replyApp(t, req, http.StatusOK, "application/json", marshalDocument(t, doc))
			waitAppState(t, ctx, "stale")
			waitAppRequestSettled(t, ctx, beforeSettled)
			settleAppFrames(t, ctx)

			status := queryStatusText(t, ctx)
			assertContains(t, status, "Cannot reach the service", "status on response missing sections")
			assertContains(t, status, displayed, "status on response missing sections")
			assertNotContains(t, status, appLocalTime("2026-12-17T11:00:00+08:00"), "status on response missing sections")
			assertNotContains(t, status, "11:00:00", "status on response missing sections")
			if n := countNodes(t, ctx, "#needs .waiting-item"); n == 0 {
				t.Errorf("response missing sections cleared existing waiting content")
			}
			if got := queryText(t, ctx, `#stats article.stats`); got != statsBefore {
				t.Errorf("response missing sections changed displayed statistics")
			}
			if got := countNodes(t, ctx, `#stats .stat-chart`); got != statsChartsBefore {
				t.Errorf("response missing sections changed statistics charts from %d to %d", statsChartsBefore, got)
			}
			if n := appUnexpectedEmptyMarkers(t, ctx); n != 0 {
				t.Errorf("response missing sections wrote %d unexpected empty markers", n)
			}

			recovered := fmt.Sprintf("2026-12-17T10:%02d:00+08:00", i+1)
			advanceApp(t, ctx, 5*time.Second)
			next := waitAppRequest(t, api)
			assertDashboardRequest(t, next, "")
			replyApp(t, next, http.StatusOK, "application/json", appSampleWithNow(t, recovered, ""))
			waitAppState(t, ctx, "ok")
			waitAppStatusContains(t, ctx, appLocalTime(recovered))
			displayed = appLocalTime(recovered)
		})
	}
}

// TestAppUnknownProjectThenFailure checks that a failure after an
// unknown-project response keeps the explanation and "all projects" link and
// does not claim content is displayed when the sections stay hidden.
func TestAppUnknownProjectThenFailure(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/?project=missing%2Frepo")

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	expandSection(t, ctx, "needs")
	beforeStates := appSectionStates(t, ctx)

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
	waitAppState(t, ctx, "unknown-project")
	if overview := readHomepageOverview(t, ctx); !overview.Hidden || overview.Display != "none" {
		t.Errorf("overview in unknown-project state = %+v, want hidden", overview)
	}
	if got := appSectionStates(t, ctx); !slices.Equal(got, withOuterHidden(beforeStates)) {
		t.Errorf("section states in unknown-project state = %+v, want only outer sections hidden", got)
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	status := queryStatusText(t, ctx)
	assertContains(t, status, "is not registered", "detail after unknown project disconnect")
	assertContains(t, status, "available projects: example/app", "detail after unknown project disconnect")
	assertNotContains(t, status, "content as of", "status after unknown project disconnect")
	assertNotContains(t, status, appLocalTime("2026-12-17T10:00:00+08:00"), "status after unknown project disconnect")
	if text := queryText(t, ctx, `#status a[href="/"]`); text != "All projects" {
		t.Errorf("All projects link text after unknown project disconnect = %q, want All projects", text)
	}
	if overview := readHomepageOverview(t, ctx); !overview.Hidden || overview.Display != "none" {
		t.Errorf("overview after unknown project failure = %+v, want hidden", overview)
	}
	if got := appSectionStates(t, ctx); !slices.Equal(got, withOuterHidden(beforeStates)) {
		t.Errorf("section states after unknown project failure = %+v, want inner states preserved", got)
	}

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	replyApp(t, fourth, http.StatusOK, "application/json", appSampleProjectWithNow(t, "missing/repo", "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
		t.Errorf("section hidden states after recovery = %v, want all visible", hidden)
	}
	overview := readHomepageOverview(t, ctx)
	if overview.Hidden || overview.Display == "none" {
		t.Fatalf("overview after recovery = %+v, want visible", overview)
	}
	assertHomepageOverviewItems(t, overview, walkthroughOverviewExpectations())
	for _, state := range appSectionStates(t, ctx) {
		before, ok := findSectionState(beforeStates, state.ID)
		if !ok {
			t.Errorf("section %s missing before recovery", state.ID)
			continue
		}
		if state.OuterHidden != before.OuterHidden || state.HasToggle != before.HasToggle ||
			state.Expanded != before.Expanded || state.Controls != before.Controls ||
			state.BodyID != before.BodyID || state.BodyHidden != before.BodyHidden ||
			state.BodyDisplay != before.BodyDisplay || state.Label != before.Label {
			t.Errorf("section %s state after recovery = %+v, want collapse state of %+v", state.ID, state, before)
		}
		if want, ok := map[string]string{
			"needs":     "(1)",
			"anomalies": "(active 1 · main issue not recorded)",
			"tasks":     "(2)",
			"decisions": "(4 · 2 user)",
		}[state.ID]; ok && state.Count != want {
			t.Errorf("section %s count after recovery = %q, want %q", state.ID, state.Count, want)
		}
	}
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry after recovery")
	if n := evalValue[int](t, ctx, `document.querySelector('#needs .waiting-item[data-id="1"]').getClientRects().length`); n == 0 {
		t.Error("expanded Needs you content should be visible after recovery")
	}
}

type appStatusStyles struct {
	Incomplete map[string]string `json:"incomplete"`
	Stale      map[string]string `json:"stale"`
}

// TestAppModuleLoadFailureRetriesAfterNextRead checks that a first failure of
// /trend.js or /render.js after data was read shows the incomplete hint without
// reloading, and that the next read retries the load and recovers with the same
// project selected, reloading only when the retry still fails.
func TestAppModuleLoadFailureRetriesAfterNextRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		path string
	}{
		{"trend.js", "/trend.js"},
		{"render.js", "/render.js"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newScriptedAPI()
			var pageLoads atomic.Int32
			var mu sync.Mutex
			failedOnce := false
			base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
				switch r.URL.Path {
				case "/":
					pageLoads.Add(1)
				case tc.path:
					mu.Lock()
					first := !failedOnce
					failedOnce = true
					mu.Unlock()
					if first {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return true
					}
				}
				return false
			})
			ctx, _ := openAppPageAt(t, base, "/?project=example%2Fapp")

			first := waitAppRequest(t, api)
			assertDashboardRequest(t, first, "project=example%2Fapp")
			replySample(t, first, "walkthrough")
			waitAppIncompleteStatus(t, ctx)
			settleAppFrames(t, ctx)
			if got := pageLoads.Load(); got != 1 {
				t.Fatalf("page load count after first web file failure = %d, want 1", got)
			}
			if overview := readHomepageOverview(t, ctx); !overview.Hidden || len(overview.Items) != 0 {
				t.Errorf("overview after first web file failure = %+v, want hidden and empty", overview)
			}

			advanceApp(t, ctx, 5*time.Second)
			next := waitAppRequest(t, api)
			assertDashboardRequest(t, next, "project=example%2Fapp")
			replySample(t, next, "walkthrough")
			reloaded := false
			for {
				req, gotRequest := waitAppRequestOrState(t, ctx, api, "ok", 5*time.Second)
				if !gotRequest {
					break
				}
				reloaded = true
				assertDashboardRequest(t, req, "project=example%2Fapp")
				replySample(t, req, "walkthrough")
			}
			wantLoads := int32(1)
			if reloaded {
				wantLoads = 2
			}
			if got := pageLoads.Load(); got != wantLoads {
				t.Errorf("page load count after recovery = %d, want %d", got, wantLoads)
			}
			waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
			if search := evalValue[string](t, ctx, `window.location.search`); search != "?project=example%2Fapp" {
				t.Errorf("query string after recovery = %q, want ?project=example%%2Fapp", search)
			}
			recoveredOverview := readHomepageOverview(t, ctx)
			if recoveredOverview.Hidden || recoveredOverview.Display == "none" {
				t.Errorf("overview after recovery is hidden: %+v", recoveredOverview)
			}
			assertHomepageOverviewItems(t, recoveredOverview, walkthroughOverviewExpectations())
			wantNav := []appLink{
				{Href: "/", Text: "All projects", Current: "", FocusKey: "project:all"},
				{Href: "/?project=example%2Fapp", Text: "example/app", Current: "page", FocusKey: "project:example/app"},
			}
			if got := navLinks(t, ctx); !slices.Equal(got, wantNav) {
				t.Errorf("project nav after recovery = %+v, want %+v", got, wantNav)
			}
			assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry after recovery")
		})
	}
}

// TestAppModuleLoadFailureThenServiceOutage checks that after a first web file
// failure, failed data reads show the service-unreachable message without
// reloading, and that the page recovers when the service answers again.
func TestAppModuleLoadFailureThenServiceOutage(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var pageLoads atomic.Int32
	var mu sync.Mutex
	failedOnce := false
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		if r.URL.Path == "/" {
			pageLoads.Add(1)
		}
		if api.dropping.Load() {
			dropHTTPConnection(w)
			return true
		}
		if r.URL.Path == "/trend.js" {
			mu.Lock()
			first := !failedOnce
			failedOnce = true
			mu.Unlock()
			if first {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return true
			}
		}
		return false
	})
	ctx, _ := openAppPageAt(t, base, "/?project=example%2Fapp")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "project=example%2Fapp")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count after first web file failure = %d, want 1", got)
	}

	api.dropping.Store(true)
	for i := 1; i <= 2; i++ {
		resetAppStatusState(t, ctx)
		beforeSettled := appFetch(t, ctx).Settled
		advanceApp(t, ctx, 5*time.Second)
		waitAppState(t, ctx, "stale")
		waitAppRequestSettled(t, ctx, beforeSettled)
		settleAppFrames(t, ctx)
		status := queryStatusText(t, ctx)
		assertContains(t, status, "Cannot reach the service", "status on service-stopping response")
		assertNotContains(t, status, incompleteStatusMessage, "status on service-stopping response")
		if got := pageLoads.Load(); got != 1 {
			t.Fatalf("page load count on read failure %d = %d, want 1", i, got)
		}
	}

	api.dropping.Store(false)
	resetAppStatusState(t, ctx)
	advanceApp(t, ctx, 5*time.Second)
	next := waitAppRequest(t, api)
	assertDashboardRequest(t, next, "project=example%2Fapp")
	replySample(t, next, "walkthrough")
	reloaded := false
	for {
		req, gotRequest := waitAppRequestOrState(t, ctx, api, "ok", 5*time.Second)
		if !gotRequest {
			break
		}
		reloaded = true
		assertDashboardRequest(t, req, "project=example%2Fapp")
		replySample(t, req, "walkthrough")
	}
	wantLoads := int32(1)
	if reloaded {
		wantLoads = 2
	}
	if got := pageLoads.Load(); got != wantLoads {
		t.Errorf("page load count after service recovery = %d, want %d", got, wantLoads)
	}
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry after service recovery")
}

// TestAppModuleLoadFailureReloadThrottle checks that a web file that keeps
// failing shows the hint on the first failure, reloads once on the next read
// that still fails, and then reloads no more than once every 60 seconds, with
// manual timers and a stand-in clock.
func TestAppModuleLoadFailureReloadThrottle(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var pageLoads atomic.Int32
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		switch r.URL.Path {
		case "/":
			pageLoads.Add(1)
		case "/trend.js":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	initial := time.UnixMilli(1_765_000_000_000)
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installAppClock(initial))

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count after first web file failure = %d, want 1", got)
	}

	resetAppStatusState(t, ctx)
	setAppClock(t, ctx, initial.Add(5*time.Second))
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replySample(t, second, "walkthrough")

	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("page load count after second web file failure = %d, want 2", got)
	}
	replySample(t, third, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("page reloaded immediately after reload; load count = %d", got)
	}

	runFailedTick := func(at time.Time) {
		t.Helper()
		resetAppStatusState(t, ctx)
		setAppClock(t, ctx, at)
		advanceApp(t, ctx, 5*time.Second)
		req := waitAppRequest(t, api)
		assertDashboardRequest(t, req, "")
		replySample(t, req, "walkthrough")
		waitAppIncompleteStatus(t, ctx)
		settleAppFrames(t, ctx)
	}

	for step := 2; step <= 12; step++ {
		runFailedTick(initial.Add(time.Duration(step*5) * time.Second))
		if got := pageLoads.Load(); got != 2 {
			t.Fatalf("page load count %d seconds after web file failure = %d, want 2", step*5, got)
		}
	}

	resetAppStatusState(t, ctx)
	setAppClock(t, ctx, initial.Add(65*time.Second))
	advanceApp(t, ctx, 5*time.Second)
	due := waitAppRequest(t, api)
	assertDashboardRequest(t, due, "")
	replySample(t, due, "walkthrough")

	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	if got := pageLoads.Load(); got != 3 {
		t.Fatalf("page load count 60 seconds after web file failure = %d, want 3", got)
	}
	replySample(t, fourth, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 3 {
		t.Fatalf("page reloaded again after the second reload; load count = %d", got)
	}
}

// TestAppModuleLoadFailureReloadTreatsFutureTimestampAsUnset checks that a
// recorded reload time later than now is ignored, so the next failed retry
// still reloads and replaces the record with the current time.
func TestAppModuleLoadFailureReloadTreatsFutureTimestampAsUnset(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var pageLoads atomic.Int32
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		switch r.URL.Path {
		case "/":
			pageLoads.Add(1)
		case "/trend.js":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	initial := time.UnixMilli(1_765_000_000_000)
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installAppClock(initial), seedAppLastReloadOnce(initial.Add(10*time.Minute)))

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count after first web file failure = %d, want 1", got)
	}

	reloadedAt := initial.Add(5 * time.Second)
	resetAppStatusState(t, ctx)
	setAppClock(t, ctx, reloadedAt)
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replySample(t, second, "walkthrough")

	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("with stored time later than now, page load count after another failure = %d, want 2", got)
	}
	if stored := evalValue[string](t, ctx, fmt.Sprintf(`window.sessionStorage.getItem(%s)`, jsLiteral(appLastReloadStorageKey))); stored != strconv.FormatInt(reloadedAt.UnixMilli(), 10) {
		t.Errorf("stored time after reload = %q, want %d", stored, reloadedAt.UnixMilli())
	}
	replySample(t, third, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("page reloaded again after reload; load count = %d", got)
	}

	resetAppStatusState(t, ctx)
	setAppClock(t, ctx, initial.Add(10*time.Second))
	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replySample(t, fourth, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("page load count within 5 seconds after rewriting stored time = %d, want 2", got)
	}
}

// TestAppModuleLoadFailureWithoutSessionStorage checks that an unusable
// sessionStorage disables automatic reloading while the page still shows the
// incomplete hint with the same styling as stale.
func TestAppModuleLoadFailureWithoutSessionStorage(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var pageLoads atomic.Int32
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		switch r.URL.Path {
		case "/":
			pageLoads.Add(1)
		case "/render.js":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, disableAppSessionStorage())

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count when sessionStorage is unavailable = %d, want 1", got)
	}
	if n := countNodes(t, ctx, "#stats svg"); n != 0 {
		t.Errorf("found %d trend charts when web files failed", n)
	}
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("found %d empty markers in sections when web files failed", n)
	}

	styles := evalValue[appStatusStyles](t, ctx, `(() => {
		const properties = [
			"backgroundColor", "color", "borderLeftStyle", "borderLeftColor",
			"borderLeftWidth", "borderTopWidth", "borderRightWidth", "borderBottomWidth",
			"borderRadius",
		];
		const read = (node) => {
			const computed = getComputedStyle(node);
			const result = {};
			for (const property of properties) {
				result[property] = computed[property];
			}
			return result;
		};
		const status = document.getElementById("status");
		const incomplete = read(status);
		const probe = document.createElement("p");
		probe.id = "status";
		probe.dataset.state = "stale";
		status.parentNode.append(probe);
		const stale = read(probe);
		probe.remove();
		return { incomplete: incomplete, stale: stale };
	})()`)
	if len(styles.Stale) == 0 || len(styles.Incomplete) == 0 {
		t.Fatal("status styles were not read")
	}
	if styles.Incomplete["borderLeftStyle"] != "dashed" {
		t.Errorf("incomplete state left border style = %q, want dashed", styles.Incomplete["borderLeftStyle"])
	}
	for property, want := range styles.Stale {
		if got := styles.Incomplete[property]; got != want {
			t.Errorf("incomplete state %s = %q, stale is %q", property, got, want)
		}
	}

	evalValue[bool](t, ctx, `(() => {
		const status = document.getElementById("status");
		if (!status) return false;
		status.dataset.state = "loading";
		return true;
	})()`)
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replySample(t, second, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count after sessionStorage unavailable and another failure = %d, want 1", got)
	}
}

// TestAppServiceFailureDoesNotReload checks that a data read failure keeps the
// existing service-unreachable message and does not reload the page.
func TestAppServiceFailureDoesNotReload(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var pageLoads atomic.Int32
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		if r.URL.Path == "/" {
			pageLoads.Add(1)
		}
		return false
	})
	ctx, _ := openAppPageAt(t, base, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	abortApp(t, api, first)
	waitAppState(t, ctx, "stale")
	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "status when service is unreachable")
	assertContains(t, status, "no content loaded yet", "status when service is unreachable")
	assertNotContains(t, status, incompleteStatusMessage, "status when service is unreachable")
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count when service is unreachable = %d, want 1", got)
	}

	api.dropping.Store(false)
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replySample(t, second, "walkthrough")
	waitAppState(t, ctx, "ok")
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count after service recovery = %d, want 1", got)
	}
}

// TestAppRenderModuleLoadFailureLogged checks that a failed render module load
// is reported with console.error without reloading on the first failure, and
// that the page renders after the next read retries the load.
func TestAppRenderModuleLoadFailureLogged(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var mu sync.Mutex
	failedOnce := false
	var pageLoads atomic.Int32
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		switch r.URL.Path {
		case "/":
			pageLoads.Add(1)
		case "/render.js":
			mu.Lock()
			first := !failedOnce
			failedOnce = true
			mu.Unlock()
			if first {
				http.Error(w, "unavailable", http.StatusInternalServerError)
				return true
			}
		}
		return false
	})
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installPersistentConsoleErrorCapture())

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Errorf("page load count after first render.js failure = %d, want 1", got)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replySample(t, second, "walkthrough")
	for {
		req, gotRequest := waitAppRequestOrState(t, ctx, api, "ok", 5*time.Second)
		if !gotRequest {
			break
		}
		assertDashboardRequest(t, req, "")
		replySample(t, req, "walkthrough")
	}
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	recoveredOverview := readHomepageOverview(t, ctx)
	if recoveredOverview.Hidden || recoveredOverview.Display == "none" {
		t.Errorf("overview after render module recovery is hidden: %+v", recoveredOverview)
	}
	assertHomepageOverviewItems(t, recoveredOverview, walkthroughOverviewExpectations())
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry after module recovery")
	if n := appUnexpectedEmptyMarkers(t, ctx); n != 0 {
		t.Errorf("found %d unexpected empty markers in sections after module recovery", n)
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || strings.TrimSpace(strings.Join(errors, "\n")) == "" {
		t.Errorf("console.error output on render.js load failure = %v, want that error", errors)
	}
}

// TestAppTrendModuleLoadFailureRetries checks that a first /trend.js failure
// shows the hint without reloading, that the next failed read reloads the
// page, and that the page recovers with charts once trend.js is available.
func TestAppTrendModuleLoadFailureRetries(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var trendFailing atomic.Bool
	trendFailing.Store(true)
	var pageLoads atomic.Int32
	var renderRequests atomic.Int32
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		switch r.URL.Path {
		case "/":
			pageLoads.Add(1)
		case "/trend.js":
			if trendFailing.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return true
			}
		case "/render.js":
			renderRequests.Add(1)
		}
		return false
	})
	initial := time.UnixMilli(1_765_000_000_000)
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installAppClock(initial), installPersistentConsoleErrorCapture())

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("page load count after first trend module failure = %d, want 1", got)
	}
	if n := countNodes(t, ctx, "#stats svg"); n != 0 {
		t.Errorf("found %d trend charts when trend module load failed", n)
	}
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("found %d empty markers in sections on first module load failure", n)
	}
	if overview := readHomepageOverview(t, ctx); !overview.Hidden || len(overview.Items) != 0 {
		t.Errorf("overview on first module load failure = %+v, want hidden and empty", overview)
	}
	if n := renderRequests.Load(); n != 0 {
		t.Errorf("render.js was requested %d times when trend module failed; /trend.js should load first", n)
	}
	if result := evalValue[string](t, ctx, `import("/render.js").then(() => "resolved", () => "rejected")`); result != "rejected" {
		t.Errorf("result of import(\"/render.js\") when trend.js returns 503 = %q, want rejected", result)
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || strings.TrimSpace(strings.Join(errors, "\n")) == "" {
		t.Errorf("console.error output on trend.js load failure = %v, want that error", errors)
	}

	resetAppStatusState(t, ctx)
	setAppClock(t, ctx, initial.Add(5*time.Second))
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replySample(t, second, "walkthrough")

	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("page load count after second trend module failure = %d, want 2", got)
	}
	replySample(t, third, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("page reloaded again within 60 seconds; load count = %d", got)
	}

	resetAppStatusState(t, ctx)
	setAppClock(t, ctx, initial.Add(65*time.Second))
	advanceApp(t, ctx, 5*time.Second)
	due := waitAppRequest(t, api)
	assertDashboardRequest(t, due, "")
	trendFailing.Store(false)
	replySample(t, due, "walkthrough")
	reloaded := false
	for {
		req, gotRequest := waitAppRequestOrState(t, ctx, api, "ok", 5*time.Second)
		if !gotRequest {
			break
		}
		reloaded = true
		assertDashboardRequest(t, req, "")
		replySample(t, req, "walkthrough")
	}
	wantLoads := int32(2)
	if reloaded {
		wantLoads = 3
	}
	if got := pageLoads.Load(); got != wantLoads {
		t.Fatalf("page load count after trend module recovery = %d, want %d", got, wantLoads)
	}
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "Decision needed", "waiting entry after trend module recovery")
	if n := countNodes(t, ctx, "#stats svg"); n <= 0 {
		t.Errorf("trend chart count after trend module recovery = %d, want greater than 0", n)
	}
}

const (
	appLastViewedKeyAll     = "devflow.dashboard.last-viewed:all"
	appLastViewedKeyProject = "devflow.dashboard.last-viewed:project:example%2Fapp"
)

type appRefreshControlState struct {
	ToggleText   string `json:"toggleText"`
	NowText      string `json:"nowText"`
	ToggleKey    string `json:"toggleKey"`
	NowKey       string `json:"nowKey"`
	MarkerHidden bool   `json:"markerHidden"`
	MarkerText   string `json:"markerText"`
	MarkerRole   string `json:"markerRole"`
	MarkerLive   string `json:"markerLive"`
	MarkText     string `json:"markText"`
	MarkKey      string `json:"markKey"`
	TimeSibling  bool   `json:"timeSibling"`
}

func readAppRefreshControls(t *testing.T, ctx context.Context) appRefreshControlState {
	t.Helper()
	return evalValue[appRefreshControlState](t, ctx, `(() => {
		const toggle = document.getElementById("refresh-toggle");
		const now = document.getElementById("refresh-now");
		const marker = document.getElementById("changed-marker");
		const mark = document.getElementById("mark-viewed");
		const status = document.getElementById("status");
		const time = document.getElementById("status-time");
		return {
			toggleText: toggle ? (toggle.textContent || "").trim() : "",
			nowText: now ? (now.textContent || "").trim() : "",
			toggleKey: toggle ? (toggle.dataset.focusKey || "") : "",
			nowKey: now ? (now.dataset.focusKey || "") : "",
			markerHidden: marker ? marker.hidden : true,
			markerText: marker ? (marker.textContent || "").trim() : "",
			markerRole: marker ? (marker.getAttribute("role") || "") : "",
			markerLive: marker ? (marker.getAttribute("aria-live") || "") : "",
			markText: mark ? (mark.textContent || "").trim() : "",
			markKey: mark ? (mark.dataset.focusKey || "") : "",
			timeSibling: Boolean(status && time && !status.contains(time) && status.nextElementSibling === time),
		};
	})()`)
}

func appLocalStorageValue(t *testing.T, ctx context.Context, key string) *string {
	t.Helper()
	return evalValue[*string](t, ctx, fmt.Sprintf(
		`(() => { try { return window.localStorage.getItem(%s); } catch (_) { return null; } })()`,
		jsLiteral(key),
	))
}

func assertAppLastViewedSignature(t *testing.T, label string, raw *string) string {
	t.Helper()
	if raw == nil {
		t.Fatalf("%s: no stored last-viewed signature", label)
	}
	value := *raw
	if !strings.HasPrefix(value, "v1:") {
		t.Fatalf("%s: stored value = %q, want v1: prefix", label, value)
	}
	digest := strings.TrimPrefix(value, "v1:")
	if digest == "" || strings.Trim(digest, "0123456789abcdef") != "" {
		t.Fatalf("%s: stored value = %q, want opaque hex digest", label, value)
	}
	for _, secret := range []string{"Decision needed", "example/app", "Question", "Updated", "Session"} {
		if strings.Contains(value, secret) {
			t.Errorf("%s: stored signature %q leaks display content %q", label, value, secret)
		}
	}
	return value
}

func TestAppPauseResumeAndManualRefresh(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))

	statusBefore := queryStatusText(t, ctx)
	liveBefore := appStatusLiveText(t, ctx)
	fetchBefore := appFetch(t, ctx).Count
	appToggleSelector(t, ctx, "#refresh-toggle")
	control := readAppRefreshControls(t, ctx)
	if control.ToggleText != "Resume refresh" || control.ToggleKey != "refresh-toggle" ||
		control.NowText != "Refresh now" || control.NowKey != "refresh-now" ||
		!control.MarkerHidden || !control.TimeSibling {
		t.Errorf("refresh controls after pausing = %+v", control)
	}
	if got := queryStatusText(t, ctx); got != statusBefore {
		t.Errorf("pausing changed status from %q to %q", statusBefore, got)
	}
	if got := appStatusLiveText(t, ctx); got != liveBefore {
		t.Errorf("pausing changed live status from %q to %q", liveBefore, got)
	}
	assertNoAppRequest(t, ctx, fetchBefore)

	advanceApp(t, ctx, 5*time.Second)
	assertNoAppRequest(t, ctx, fetchBefore)

	appToggleSelector(t, ctx, "#refresh-now")
	manual := waitAppRequest(t, api)
	assertDashboardRequest(t, manual, "")
	if got := appFetch(t, ctx).Count; got != fetchBefore+1 {
		t.Errorf("manual refresh fetch count = %d, want %d", got, fetchBefore+1)
	}
	if got := queryStatusText(t, ctx); got != statusBefore {
		t.Errorf("starting manual refresh changed status from %q to %q", statusBefore, got)
	}
	appToggleSelector(t, ctx, "#refresh-now")
	if got := appFetch(t, ctx).Count; got != fetchBefore+1 {
		t.Errorf("manual refresh during in-flight request changed fetch count to %d, want %d", got, fetchBefore+1)
	}
	replyApp(t, manual, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "Manual refresh question"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	if got := readAppRefreshControls(t, ctx); got.ToggleText != "Resume refresh" {
		t.Errorf("manual refresh changed refresh toggle text to %q", got.ToggleText)
	}

	beforePausedAdvance := appFetch(t, ctx).Count
	advanceApp(t, ctx, 5*time.Second)
	assertNoAppRequest(t, ctx, beforePausedAdvance)

	appToggleSelector(t, ctx, "#refresh-toggle")
	if got := readAppRefreshControls(t, ctx); got.ToggleText != "Pause refresh" {
		t.Errorf("refresh toggle text after resume = %q, want Pause refresh", got.ToggleText)
	}
	assertNoAppRequest(t, ctx, beforePausedAdvance)
	advanceApp(t, ctx, 4900*time.Millisecond)
	assertNoAppRequest(t, ctx, beforePausedAdvance)
	advanceApp(t, ctx, 100*time.Millisecond)
	scheduled := waitAppRequest(t, api)
	assertDashboardRequest(t, scheduled, "")
	replyApp(t, scheduled, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:06:00+08:00", "Manual refresh question"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:06:00+08:00"))

	appToggleSelector(t, ctx, "#refresh-toggle")
	beforeTimeout := appFetch(t, ctx).Count
	appToggleSelector(t, ctx, "#refresh-now")
	timedOut := waitAppRequest(t, api)
	assertDashboardRequest(t, timedOut, "")
	if got := appFetch(t, ctx).Count; got != beforeTimeout+1 {
		t.Errorf("paused manual refresh fetch count = %d, want %d", got, beforeTimeout+1)
	}
	appToggleSelector(t, ctx, "#refresh-now")
	if got := appFetch(t, ctx).Count; got != beforeTimeout+1 {
		t.Errorf("second manual click while in flight changed fetch count to %d, want %d", got, beforeTimeout+1)
	}
	advanceApp(t, ctx, 10*time.Second)
	waitAppState(t, ctx, "stale")
	assertNoAppRequest(t, ctx, beforeTimeout+1)
	status := queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "paused manual timeout")
	assertContains(t, status, appLocalTime("2026-12-17T10:06:00+08:00"), "paused manual timeout")
	if got := readAppRefreshControls(t, ctx); got.ToggleText != "Resume refresh" || !got.TimeSibling {
		t.Errorf("controls after manual timeout = %+v", got)
	}
}

func TestAppPauseKeepsInFlightRequest(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	advanceApp(t, ctx, 5*time.Second)
	inflight := waitAppRequest(t, api)
	assertDashboardRequest(t, inflight, "")
	appToggleSelector(t, ctx, "#refresh-toggle")
	if got := readAppRefreshControls(t, ctx).ToggleText; got != "Resume refresh" {
		t.Errorf("refresh toggle text after pausing in flight = %q", got)
	}
	before := appFetch(t, ctx).Count
	appToggleSelector(t, ctx, "#refresh-now")
	assertNoAppRequest(t, ctx, before)
	replyApp(t, inflight, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "In-flight question"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	assertContains(t, queryText(t, ctx, `#needs .waiting-item[data-id="1"]`), "In-flight question", "in-flight response while paused")
	if got := readAppRefreshControls(t, ctx).ToggleText; got != "Resume refresh" {
		t.Errorf("in-flight completion changed refresh toggle text to %q", got)
	}
	before = appFetch(t, ctx).Count
	advanceApp(t, ctx, 5*time.Second)
	assertNoAppRequest(t, ctx, before)
}

func TestAppChangedMarkerAndStorage(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, base := openAppPage(t, api, "/")
	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	control := readAppRefreshControls(t, ctx)
	if !control.MarkerHidden || control.MarkerRole != "status" || control.MarkerLive != "polite" ||
		control.MarkText != "Mark as viewed" || control.MarkKey != "mark-viewed" ||
		!strings.Contains(control.MarkerText, "Changed since last viewed") {
		t.Errorf("initial changed marker = %+v", control)
	}
	baseline := assertAppLastViewedSignature(t, "baseline", appLocalStorageValue(t, ctx, appLastViewedKeyAll))
	keys := evalValue[[]string](t, ctx, `Object.keys(window.localStorage)`)
	if !slices.Equal(keys, []string{appLastViewedKeyAll}) {
		t.Errorf("localStorage keys after baseline = %v, want only %q", keys, appLastViewedKeyAll)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	if got := readAppRefreshControls(t, ctx).MarkerHidden; !got {
		t.Error("changed marker shown when only now changed")
	}
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != baseline {
		t.Errorf("stored signature after now-only refresh = %v, want %q", got, baseline)
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:10:00+08:00", "Updated question"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:10:00+08:00"))
	if got := readAppRefreshControls(t, ctx); got.MarkerHidden {
		t.Errorf("changed marker stayed hidden after content changed: %+v", got)
	}
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != baseline {
		t.Errorf("stored signature changed before Mark as viewed: %v, want %q", got, baseline)
	}

	statusBeforeMark := queryStatusText(t, ctx)
	fetchBeforeMark := appFetch(t, ctx).Count
	appToggleSelector(t, ctx, "#mark-viewed")
	if got := readAppRefreshControls(t, ctx); !got.MarkerHidden {
		t.Errorf("changed marker stayed visible after Mark as viewed: %+v", got)
	}
	assertNoAppRequest(t, ctx, fetchBeforeMark)
	if got := queryStatusText(t, ctx); got != statusBeforeMark {
		t.Errorf("Mark as viewed changed status from %q to %q", statusBeforeMark, got)
	}
	marked := assertAppLastViewedSignature(t, "marked", appLocalStorageValue(t, ctx, appLastViewedKeyAll))
	if marked == baseline {
		t.Error("Mark as viewed did not update the stored signature")
	}

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to reload page: %v", err)
	}
	reloaded := waitAppRequest(t, api)
	assertDashboardRequest(t, reloaded, "")
	replyApp(t, reloaded, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:15:00+08:00", "Updated question"))
	waitAppState(t, ctx, "ok")
	if got := readAppRefreshControls(t, ctx).MarkerHidden; !got {
		t.Error("changed marker shown after reload with same viewed content")
	}
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != marked {
		t.Errorf("stored signature after reload = %v, want %q", got, marked)
	}
	advanceApp(t, ctx, 5*time.Second)
	later := waitAppRequest(t, api)
	assertDashboardRequest(t, later, "")
	replyApp(t, later, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:20:00+08:00", "Another question"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:20:00+08:00"))
	if got := readAppRefreshControls(t, ctx).MarkerHidden; got {
		t.Error("changed marker stayed hidden after later content change")
	}
}

func TestAppChangedMarkerProjectScope(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, base := openAppPage(t, api, "/")
	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	allBaseline := assertAppLastViewedSignature(t, "all baseline", appLocalStorageValue(t, ctx, appLastViewedKeyAll))

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/?project=example%2Fapp")); err != nil {
		t.Fatalf("failed to open project view: %v", err)
	}
	projectReq := waitAppRequest(t, api)
	assertDashboardRequest(t, projectReq, "project=example%2Fapp")
	replyApp(t, projectReq, http.StatusOK, "application/json", appSampleProjectWithNow(t, "example/app", "2026-12-17T10:00:00+08:00", "Project question"))
	waitAppState(t, ctx, "ok")
	if got := readAppRefreshControls(t, ctx).MarkerHidden; !got {
		t.Error("project view changed marker shown on first load")
	}
	projectBaseline := assertAppLastViewedSignature(t, "project baseline", appLocalStorageValue(t, ctx, appLastViewedKeyProject))
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != allBaseline {
		t.Errorf("project view changed all-projects signature = %v, want %q", got, allBaseline)
	}
	keys := evalValue[[]string](t, ctx, `Object.keys(window.localStorage).sort()`)
	wantKeys := []string{appLastViewedKeyAll, appLastViewedKeyProject}
	slices.Sort(wantKeys)
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("localStorage keys with project scope = %v, want %v", keys, wantKeys)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "project=example%2Fapp")
	replyApp(t, second, http.StatusOK, "application/json", appSampleProjectWithNow(t, "example/app", "2026-12-17T10:05:00+08:00", "Project changed"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
	if got := readAppRefreshControls(t, ctx).MarkerHidden; got {
		t.Error("project marker stayed hidden after project content changed")
	}
	appToggleSelector(t, ctx, "#mark-viewed")
	marked := assertAppLastViewedSignature(t, "project marked", appLocalStorageValue(t, ctx, appLastViewedKeyProject))
	if marked == projectBaseline {
		t.Error("project Mark as viewed did not update project signature")
	}
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != allBaseline {
		t.Errorf("project Mark as viewed changed all-projects signature = %v, want %q", got, allBaseline)
	}
}

func TestAppChangedMarkerIgnoresFailures(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	baseline := assertAppLastViewedSignature(t, "baseline", appLocalStorageValue(t, ctx, appLastViewedKeyAll))

	advanceApp(t, ctx, 5*time.Second)
	failure := waitAppRequest(t, api)
	replyApp(t, failure, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	if got := readAppRefreshControls(t, ctx).MarkerHidden; !got {
		t.Error("failed read showed changed marker")
	}
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != baseline {
		t.Errorf("failed read changed stored signature = %v, want %q", got, baseline)
	}

	advanceApp(t, ctx, 5*time.Second)
	unknown := waitAppRequest(t, api)
	replyApp(t, unknown, http.StatusNotFound, "application/problem+json", []byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
	waitAppState(t, ctx, "unknown-project")
	if got := readAppRefreshControls(t, ctx).MarkerHidden; !got {
		t.Error("unknown project showed changed marker")
	}
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != baseline {
		t.Errorf("unknown project changed stored signature = %v, want %q", got, baseline)
	}

	advanceApp(t, ctx, 5*time.Second)
	recovered := waitAppRequest(t, api)
	replyApp(t, recovered, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "Recovered question"))
	waitAppState(t, ctx, "ok")
	if got := readAppRefreshControls(t, ctx).MarkerHidden; got {
		t.Error("recovered changed content kept marker hidden")
	}
	if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != baseline {
		t.Errorf("showing changed marker changed stored signature = %v, want %q", got, baseline)
	}
}

func seedAppLastViewedStorage(key, value string) chromedp.Action[chromedp.Void] {
	source := fmt.Sprintf(`(() => {
  try {
    if (window.sessionStorage.getItem("devflow.testkit.last-viewed-seeded") !== null) {
      return;
    }
    window.sessionStorage.setItem("devflow.testkit.last-viewed-seeded", "1");
    window.localStorage.setItem(%s, %s);
  } catch (_) {}
})();`, jsLiteral(key), jsLiteral(value))
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

func disableAppLocalStorage() chromedp.Action[chromedp.Void] {
	source := `(() => {
  Object.defineProperty(window, "localStorage", {
    configurable: true,
    get() {
      throw new DOMException("localStorage is unavailable", "SecurityError");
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

func failAppLastViewedWrites() chromedp.Action[chromedp.Void] {
	source := `(() => {
  const original = Storage.prototype.setItem;
  Storage.prototype.setItem = function (key, value) {
    if (this === window.localStorage && String(key).startsWith("devflow.dashboard.last-viewed:")) {
      throw new DOMException("storage quota exceeded", "QuotaExceededError");
    }
    return original.call(this, key, value);
  };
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

func TestAppChangedMarkerStorageFallback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		setup    chromedp.Action[chromedp.Void]
		seeded   string
		preserve bool
	}{
		{name: "getter throws", setup: disableAppLocalStorage()},
		{name: "setItem throws", setup: failAppLastViewedWrites()},
		{name: "malformed value", setup: seedAppLastViewedStorage(appLastViewedKeyAll, "garbage"), seeded: "garbage", preserve: true},
		{name: "unknown version", setup: seedAppLastViewedStorage(appLastViewedKeyAll, "v2:abcd"), seeded: "v2:abcd", preserve: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := newScriptedAPI()
			base := servePage(t, api)
			ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installPersistentConsoleErrorCapture(), tc.setup)
			first := waitAppRequest(t, api)
			assertDashboardRequest(t, first, "")
			replySample(t, first, "walkthrough")
			waitAppState(t, ctx, "ok")
			if got := readAppRefreshControls(t, ctx).MarkerHidden; !got {
				t.Error("changed marker shown on first successful load with fallback storage")
			}

			advanceApp(t, ctx, 5*time.Second)
			second := waitAppRequest(t, api)
			replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "Fallback changed"))
			waitAppState(t, ctx, "ok")
			waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:05:00+08:00"))
			if got := readAppRefreshControls(t, ctx).MarkerHidden; got {
				t.Error("changed marker stayed hidden after content changed with fallback storage")
			}
			beforeMark := appFetch(t, ctx).Count
			appToggleSelector(t, ctx, "#mark-viewed")
			if got := readAppRefreshControls(t, ctx).MarkerHidden; !got {
				t.Error("Mark as viewed did not hide changed marker with fallback storage")
			}
			assertNoAppRequest(t, ctx, beforeMark)

			advanceApp(t, ctx, 5*time.Second)
			third := waitAppRequest(t, api)
			replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:10:00+08:00", "Fallback changed again"))
			waitAppState(t, ctx, "ok")
			waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:10:00+08:00"))
			if got := readAppRefreshControls(t, ctx).MarkerHidden; got {
				t.Error("changed marker stayed hidden after later change with fallback storage")
			}
			if tc.preserve {
				if got := appLocalStorageValue(t, ctx, appLastViewedKeyAll); got == nil || *got != tc.seeded {
					t.Errorf("malformed storage value = %v, want preserved %q", got, tc.seeded)
				}
			}
			if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
				t.Errorf("storage fallback logged console errors: %v", errors)
			}
		})
	}
}

// TestAppOverviewRefreshRollbackAndFocus checks the overview stays hidden
// before the first successful render, updates its counts on five-second
// refreshes while keeping focus, and keeps its old counts and focus across read
// and display failures.
func TestAppOverviewRefreshRollbackAndFocus(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	if initial := readHomepageOverview(t, ctx); !initial.Hidden || len(initial.Items) != 0 {
		t.Fatalf("overview before first render = %+v, want hidden and empty", initial)
	}
	withWaiting := func(now string, extra int) []byte {
		t.Helper()
		doc := sampleDocument(t, "walkthrough")
		doc["now"] = now
		waiting := append([]any{}, doc["waiting"].([]any)...)
		for i := 0; i < extra; i++ {
			waiting = append(waiting, map[string]any{
				"project":        "example/app",
				"id":             2 + i,
				"kind":           "decision",
				"question":       "Additional refresh question",
				"raised_by":      "architect",
				"raised_at":      "2026-12-17T09:30:00+08:00",
				"item":           nil,
				"context":        "Additional waiting entry",
				"options":        []any{"Yes", "No"},
				"recommendation": "Yes",
			})
		}
		doc["waiting"] = waiting
		return marshalDocument(t, doc)
	}
	expectOverviewNeeds := func(want string) {
		t.Helper()
		state := readHomepageOverview(t, ctx)
		if state.Hidden || state.Display == "none" || len(state.Items) != 11 {
			t.Fatalf("overview = %+v, want 11 visible items", state)
		}
		if state.Items[0].Key != "needs" || state.Items[0].Count != want {
			t.Errorf("overview Needs you = %+v, want %s", state.Items[0], want)
		}
	}
	expectFocus := func() {
		t.Helper()
		if focusKey := evalValue[string](t, ctx, `document.activeElement && document.activeElement.dataset
			? (document.activeElement.dataset.focusKey || "")
			: ""`); focusKey != "overview:needs" {
			t.Errorf("focus key = %q, want overview:needs", focusKey)
		}
	}

	replyApp(t, first, http.StatusOK, "application/json", withWaiting("2026-12-17T10:00:00+08:00", 0))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:00+08:00"))
	overview := readHomepageOverview(t, ctx)
	if overview.Hidden || overview.Display == "none" {
		t.Fatalf("overview after first render is hidden: %+v", overview)
	}
	assertHomepageOverviewItems(t, overview, walkthroughOverviewExpectations())
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#overview [data-overview-key="needs"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`) {
		t.Fatal("cannot focus Needs you overview link")
	}
	expectFocus()

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", withWaiting("2026-12-17T10:00:05+08:00", 1))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:05+08:00"))
	expectOverviewNeeds("2")
	expectFocus()
	if got := appFetch(t, ctx).Count; got != 2 {
		t.Errorf("fetch count after refresh = %d, want 2", got)
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	assertContains(t, queryStatusText(t, ctx), "Cannot reach the service", "overview refresh read failure")
	expectOverviewNeeds("2")
	expectFocus()

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	installConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		window.__appOrigGetElementById = document.getElementById.bind(document);
		document.getElementById = function (id) {
			if (id === "sessions") {
				throw new Error("display failed during overview refresh");
			}
			return window.__appOrigGetElementById(id);
		};
		return true;
	})()`)
	replyApp(t, fourth, http.StatusOK, "application/json", withWaiting("2026-12-17T10:00:10+08:00", 2))
	waitAppState(t, ctx, "stale")
	settleAppFrames(t, ctx)
	expectOverviewNeeds("2")
	expectFocus()
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || !strings.Contains(strings.Join(errors, "\n"), "display failed during overview refresh") {
		t.Errorf("console.error output on overview display failure = %v", errors)
	}
	restoreConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		document.getElementById = window.__appOrigGetElementById;
		delete window.__appOrigGetElementById;
		return true;
	})()`)

	advanceApp(t, ctx, 5*time.Second)
	fifth := waitAppRequest(t, api)
	assertDashboardRequest(t, fifth, "")
	replyApp(t, fifth, http.StatusOK, "application/json", withWaiting("2026-12-17T10:00:15+08:00", 1))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, appLocalTime("2026-12-17T10:00:15+08:00"))
	expectOverviewNeeds("2")
	expectFocus()
}
