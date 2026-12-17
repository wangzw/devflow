package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type appRequest struct {
	method   string
	path     string
	rawQuery string
	query    url.Values
	replies  chan appReply
}

type appReply struct {
	status      int
	contentType string
	body        []byte
	abort       bool
}

type scriptedAPI struct {
	requests chan appRequest
	dropping atomic.Bool
}

func newScriptedAPI() *scriptedAPI {
	return &scriptedAPI{
		requests: make(chan appRequest, 64),
	}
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
	if a.dropping.Load() {
		dropHTTPConnection(w)
		return
	}
	req := appRequest{
		method:   r.Method,
		path:     r.URL.Path,
		rawQuery: r.URL.RawQuery,
		query:    r.URL.Query(),
		replies:  make(chan appReply, 1),
	}
	select {
	case a.requests <- req:
	case <-r.Context().Done():
		return
	}
	var reply appReply
	select {
	case reply = <-req.replies:
	case <-r.Context().Done():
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
	Href    string `json:"href"`
	Text    string `json:"text"`
	Current string `json:"current"`
}

const fetchCounterScript = `(() => {
  if (globalThis.__devflowFetchCounter) {
    return;
  }
  const original = globalThis.fetch.bind(globalThis);
  const state = { count: 0, settled: 0 };
  globalThis.__devflowFetchCounter = state;
  globalThis.fetch = (...args) => {
    state.count += 1;
    const pending = original(...args);
    pending.then(
      () => { state.settled += 1; },
      () => { state.settled += 1; },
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

type appFetchState struct {
	Count   int `json:"count"`
	Settled int `json:"settled"`
}

func appFetch(t *testing.T, ctx context.Context) appFetchState {
	t.Helper()
	return evalValue[appFetchState](t, ctx, `globalThis.__devflowFetchCounter || { count: 0, settled: 0 }`)
}

func openAppPage(t *testing.T, api http.Handler, location string, opts ...browser.Option) (context.Context, string) {
	t.Helper()
	return openAppPageAt(t, servePage(t, api), location, opts...)
}

func openAppPageAt(t *testing.T, base, location string, opts ...browser.Option) (context.Context, string) {
	t.Helper()
	return openAppPageAtWithSetup(t, base, location, opts)
}

func openAppPageAtWithSetup(t *testing.T, base, location string, opts []browser.Option, actions ...chromedp.Action[chromedp.Void]) (context.Context, string) {
	t.Helper()
	allOpts := append([]browser.Option{browser.WithManualTimers()}, opts...)
	ctx := browser.New(t, allOpts...)
	steps := append([]chromedp.Action[chromedp.Void]{installFetchCounter()}, actions...)
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("安装页面脚本失败：%v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+location)); err != nil {
		t.Fatalf("打开页面失败：%v", err)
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
		t.Fatal("设置替身时刻失败")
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
		t.Fatal("重置状态失败")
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
      throw new DOMException("sessionStorage 不可用", "SecurityError");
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
		t.Fatal("等待页面发起请求超时")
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
			t.Fatalf("等待状态 %s 或新的读取请求超时", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertNoAppRequest(t *testing.T, ctx context.Context, before int) {
	t.Helper()
	if after := appFetch(t, ctx).Count; after != before {
		t.Fatalf("推进后页面发起了新的读取：fetch 次数从 %d 变为 %d", before, after)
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

func settleAppFrames(t *testing.T, ctx context.Context) {
	t.Helper()
	evalValue[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)
}

func replyApp(t *testing.T, req appRequest, status int, contentType string, body []byte) {
	t.Helper()
	if req.replies == nil {
		t.Fatal("请求没有应答通道")
	}
	select {
	case req.replies <- appReply{status: status, contentType: contentType, body: body}:
	case <-time.After(5 * time.Second):
		t.Fatal("向页面发送应答超时")
	}
}

func abortApp(t *testing.T, api *scriptedAPI, req appRequest) {
	t.Helper()
	if req.replies == nil {
		t.Fatal("请求没有应答通道")
	}
	api.dropping.Store(true)
	select {
	case req.replies <- appReply{abort: true}:
	case <-time.After(5 * time.Second):
		t.Fatal("向页面发送断开通知超时")
	}
}

func replySample(t *testing.T, req appRequest, name string) {
	t.Helper()
	replyApp(t, req, http.StatusOK, "application/json", sample(t, name))
}

func assertDashboardRequest(t *testing.T, req appRequest, rawQuery string) {
	t.Helper()
	if req.method != http.MethodGet {
		t.Errorf("请求方法 = %q，应为 GET", req.method)
	}
	if req.path != "/api/v1/dashboard" {
		t.Errorf("请求路径 = %q，应为 /api/v1/dashboard", req.path)
	}
	if req.rawQuery != rawQuery {
		t.Errorf("请求查询串 = %q，应为 %q", req.rawQuery, rawQuery)
	}
}

func advanceApp(t *testing.T, ctx context.Context, d time.Duration) {
	t.Helper()
	if err := browser.Advance(ctx, d); err != nil {
		t.Fatalf("推进页面计时器 %v 失败：%v", d, err)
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
		t.Fatalf("等待页面条件失败：%v", err)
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

const incompleteStatusMessage = "网页没有加载完整，稍后自动重新载入"

func waitAppIncompleteStatus(t *testing.T, ctx context.Context) {
	t.Helper()
	waitAppState(t, ctx, "incomplete")
	if live := appStatusLiveText(t, ctx); live != incompleteStatusMessage {
		t.Errorf("incomplete 时实时区域文字 = %q，应为 %q", live, incompleteStatusMessage)
	}
	status := queryStatusText(t, ctx)
	assertContains(t, status, incompleteStatusMessage, "incomplete 状态")
	assertNotContains(t, status, "连不上服务", "incomplete 状态")
}

func sampleDocument(t *testing.T, name string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(sample(t, name), &doc); err != nil {
		t.Fatalf("解析样本 %s 失败：%v", name, err)
	}
	return doc
}

func marshalDocument(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("编码测试样本失败：%v", err)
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
			t.Fatal("walkthrough 样本缺少等人处理条目")
		}
		first, ok := waiting[0].(map[string]any)
		if !ok {
			t.Fatal("walkthrough 样本的等人处理条目不合法")
		}
		first["question"] = question
	}
	return marshalDocument(t, doc)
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
		t.Fatal("找不到 #status")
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
	Title string `json:"title"`
}

type appChart struct {
	Label  string          `json:"label"`
	Points []appChartPoint `json:"points"`
}

func appStatsCharts(t *testing.T, ctx context.Context) []appChart {
	t.Helper()
	return evalValue[[]appChart](t, ctx, `Array.from(document.querySelectorAll("#stats svg")).map((svg) => ({
		label: svg.getAttribute("aria-label") || "",
		points: Array.from(svg.querySelectorAll("circle")).map((c) => {
			const title = c.querySelector("title");
			return {
				date: c.getAttribute("data-date") || "",
				value: c.getAttribute("data-value") || "",
				title: (title && title.textContent) || c.getAttribute("title") || "",
			};
		}),
	}))`)
}

func servePageWith(t *testing.T, api http.Handler, override func(*http.Request, http.ResponseWriter) bool) string {
	t.Helper()
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.HandleMethodNotAllowed = true
	engine.GET("/*path", func(c *gin.Context) {
		if c.Request.URL.Path == "/api/v1/dashboard" {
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
		`Array.from(document.querySelectorAll("nav#projects a")).map((a) => ({ href: a.getAttribute("href"), text: a.textContent, current: a.getAttribute("aria-current") || "" }))`)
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
		t.Errorf("首次读取前 #status 的 data-state = %q，应为 loading", state)
	}
	assertContains(t, queryStatusText(t, ctx), "正在读取", "首次读取前状态")
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("首次读取前出现了 %d 个空标记", n)
	}
	assertNotContains(t, queryText(t, ctx, "main"), "没有", "首次读取前的区块")

	replyApp(t, first, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")

	before := appFetch(t, ctx).Count
	advanceApp(t, ctx, 4900*time.Millisecond)
	assertNoAppRequest(t, ctx, before)

	advanceApp(t, ctx, 100*time.Millisecond)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")

	advanceApp(t, ctx, 3*time.Second)
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:02:00+08:00", ""))
	waitAppStatusContains(t, ctx, "2026-12-17 10:02:00")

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
	waitAppStatusContains(t, ctx, "2026-12-17 10:03:00")

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:04:00+08:00", ""))
	waitAppStatusContains(t, ctx, "2026-12-17 10:04:00")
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
	assertContains(t, status, "连不上服务", "首次失败状态")
	assertContains(t, status, "还没有读到内容", "首次失败状态")
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("首次就失败时区块出现了 %d 个空标记", n)
	}
	assertNotContains(t, queryText(t, ctx, "main"), "没有", "首次就失败时的区块")

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:00:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "恢复后的等人处理")

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "连不上服务", "读取失败状态")
	assertContains(t, status, "2026-12-17 10:00:00", "读取失败状态")
	assertNotContains(t, status, "10:05:00", "读取失败状态")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "失败后保留内容")
	assertContains(t, queryText(t, ctx, "#active"), "交付 Dashboard 网页", "失败后保留内容")

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "新的问题"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:05:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "新的问题", "恢复后的内容")

	advanceApp(t, ctx, 5*time.Second)
	fifth := waitAppRequest(t, api)
	assertDashboardRequest(t, fifth, "")
	installConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		window.__appOrigCreateElement = document.createElement.bind(document);
		document.createElement = function () { throw new Error("显示失败"); };
		return true;
	})()`)
	replyApp(t, fifth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:06:00+08:00", "不应显示的问题"))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "连不上服务", "显示失败状态")
	assertContains(t, status, "2026-12-17 10:05:00", "显示失败状态")
	assertNotContains(t, status, "10:06:00", "显示失败状态")
	waitingText := queryText(t, ctx, "#waiting")
	assertContains(t, waitingText, "新的问题", "显示失败后保留内容")
	assertNotContains(t, waitingText, "不应显示的问题", "显示失败后保留内容")
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || !strings.Contains(strings.Join(errors, "\n"), "显示失败") {
		t.Errorf("显示失败时 console.error 的输出 = %v，应包含显示异常", errors)
	}
	restoreConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => { document.createElement = window.__appOrigCreateElement; return true; })()`)

	advanceApp(t, ctx, 5*time.Second)
	sixth := waitAppRequest(t, api)
	assertDashboardRequest(t, sixth, "")
	replyApp(t, sixth, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:07:00+08:00", "恢复正常"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:07:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "恢复正常", "显示恢复后的内容")

	advanceApp(t, ctx, 5*time.Second)
	seventh := waitAppRequest(t, api)
	assertDashboardRequest(t, seventh, "")
	replyApp(t, seventh, http.StatusOK, "application/json", []byte(`{"waiting": `))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "连不上服务", "非 JSON 应答状态")
	assertContains(t, status, "2026-12-17 10:07:00", "非 JSON 应答状态")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "恢复正常", "非 JSON 应答后保留内容")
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
// throws partway through rendering, all seven sections and their nested open
// details return to their previous content.
func TestAppDisplayFailureRestoresAllSections(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")
	opened := evalValue[bool](t, ctx, `(() => {
		const stats = document.querySelector("#stats details");
		const sessions = document.querySelector("#sessions details");
		if (!stats || !sessions) return false;
		stats.open = true;
		sessions.open = true;
		return true;
	})()`)
	if !opened {
		t.Fatal("样本里找不到可展开的 details")
	}
	before := appSectionContents(t, ctx)
	if len(before) != 7 {
		t.Fatalf("区块数 = %d，应为 7", len(before))
	}
	beforeSettled := appFetch(t, ctx).Settled

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	installConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		window.__appOrigGetElementById = document.getElementById.bind(document);
		document.getElementById = function (id) {
			if (id === "sessions") {
				throw new Error("显示中途失败");
			}
			return window.__appOrigGetElementById(id);
		};
		return true;
	})()`)
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:06:00+08:00"
	waiting := doc["waiting"].([]any)
	waiting[0].(map[string]any)["question"] = "显示中途的新问题"
	decisions := doc["decisions"].([]any)
	decisions[0].(map[string]any)["question"] = "显示中途的新决策"
	stats := doc["stats"].([]any)
	stats[0].(map[string]any)["tokens"].(map[string]any)["sum"] = 999999
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "stale")
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)

	status := queryStatusText(t, ctx)
	assertContains(t, status, "连不上服务", "显示中途失败后的状态")
	assertContains(t, status, "2026-12-17 10:00:00", "显示中途失败后的状态")
	assertNotContains(t, status, "10:06:00", "显示中途失败后的状态")
	after := appSectionContents(t, ctx)
	if len(after) != len(before) {
		t.Fatalf("显示失败后区块数 = %d，应为 %d", len(after), len(before))
	}
	for i := range before {
		if after[i].ID != before[i].ID {
			t.Errorf("第 %d 个区块 id = %q，应为 %q", i, after[i].ID, before[i].ID)
			continue
		}
		if after[i].HTML != before[i].HTML {
			t.Errorf("区块 %s 的内容在显示中途失败后与刷新前不同", before[i].ID)
		}
		if after[i].Hidden != before[i].Hidden {
			t.Errorf("区块 %s 的 hidden 状态在显示中途失败后从 %v 变成 %v", before[i].ID, before[i].Hidden, after[i].Hidden)
		}
	}
	if open := evalValue[bool](t, ctx, `(() => {
		const stats = document.querySelector("#stats details");
		const sessions = document.querySelector("#sessions details");
		return Boolean(stats && sessions && stats.open && sessions.open);
	})()`); !open {
		t.Error("显示中途失败后展开的 details 没有保持展开")
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || !strings.Contains(strings.Join(errors, "\n"), "显示中途失败") {
		t.Errorf("显示中途失败时 console.error 的输出 = %v，应包含显示异常", errors)
	}
	restoreConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		document.getElementById = window.__appOrigGetElementById;
		delete window.__appOrigGetElementById;
		return true;
	})()`)

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:07:00+08:00", "恢复正常"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:07:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "恢复正常", "显示恢复后的内容")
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
	assertContains(t, status, "连不上服务", "超时后的状态")
	assertContains(t, status, "还没有读到内容", "超时后的状态")
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("超时失败时区块出现了 %d 个空标记", n)
	}
	assertNotContains(t, queryText(t, ctx, "main"), "没有", "超时失败时的区块")
	assertNoAppRequest(t, ctx, before)

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:01:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:01:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "超时重试后的等人处理")
}

// TestAppUnknownProject checks the unknown-project display and retry.
func TestAppUnknownProject(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/?project=missing%2Frepo")

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "project=missing%2Frepo")
	if got := first.query.Get("project"); got != "missing/repo" {
		t.Errorf("请求的 project = %q，应为 missing/repo", got)
	}
	replyApp(t, first, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"可选项目：example/app"}`))
	waitAppState(t, ctx, "unknown-project")

	if hidden := sectionHiddenStates(t, ctx); !allTrue(hidden) {
		t.Errorf("unknown-project 时区块的 hidden 状态 = %v，应全部隐藏", hidden)
	}
	status := queryStatusText(t, ctx)
	assertContains(t, status, "missing/repo", "unknown-project 状态")
	assertContains(t, status, "没有登记", "unknown-project 状态")
	assertContains(t, status, "可选项目：example/app", "unknown-project 状态")
	if text := queryText(t, ctx, `#status a[href="/"]`); text != "全部项目" {
		t.Errorf("unknown-project 状态里的链接文字 = %q，应为 全部项目", text)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "project=missing%2Frepo")
	replySample(t, second, "walkthrough")
	waitAppState(t, ctx, "ok")
	if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
		t.Errorf("unknown-project 恢复后区块的 hidden 状态 = %v，应全部显示", hidden)
	}
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "恢复后的等人处理")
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
	assertContains(t, queryStatusText(t, ctx), "还没有登记项目", "no-projects 状态")

	wantNav := []appLink{{Href: "/", Text: "全部项目", Current: "page"}}
	if got := navLinks(t, ctx); !slices.Equal(got, wantNav) {
		t.Errorf("项目导航 = %+v，应为 %+v", got, wantNav)
	}
	for _, id := range []string{"waiting", "active", "anomalies", "stats", "finished", "decisions", "sessions"} {
		empties := attrTexts(t, ctx, fmt.Sprintf("#%s [data-empty]", id))
		if !slices.Equal(empties, []string{"没有"}) {
			t.Errorf("区块 %s 的空标记 = %v，应为 [没有]", id, empties)
		}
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
		t.Errorf("请求的 project = %q，应为 example/app", got)
	}
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	wantProjectNav := []appLink{
		{Href: "/", Text: "全部项目", Current: ""},
		{Href: "/?project=example%2Fapp", Text: "example/app", Current: "page"},
	}
	if got := navLinks(t, ctx); !slices.Equal(got, wantProjectNav) {
		t.Errorf("项目导航 = %+v，应为 %+v", got, wantProjectNav)
	}

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/?project=EXAMPLE%2FAPP")); err != nil {
		t.Fatalf("切换项目失败：%v", err)
	}
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "project=EXAMPLE%2FAPP")
	if got := second.query.Get("project"); got != "EXAMPLE/APP" {
		t.Errorf("请求的 project = %q，应为 EXAMPLE/APP", got)
	}
	replySample(t, second, "walkthrough")
	waitAppState(t, ctx, "ok")
	if got := navLinks(t, ctx); !slices.Equal(got, wantProjectNav) {
		t.Errorf("大小写不同时项目导航 = %+v，应为 %+v", got, wantProjectNav)
	}

	switched := evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('nav#projects a[href="/"]');
		if (!link) return false;
		window.__appSwitchToken = "pending";
		requestAnimationFrame(() => link.click());
		return true;
	})()`)
	if !switched {
		t.Fatal("找不到“全部项目”链接")
	}
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replySample(t, third, "walkthrough")
	waitAppCondition(t, ctx, `(() => window.__appSwitchToken === undefined && document.readyState === "complete" && document.getElementById("status")?.dataset.state === "ok")()`)
	if search := evalValue[string](t, ctx, `window.location.search`); search != "" {
		t.Errorf("切换到全部项目后地址查询串 = %q，应为空", search)
	}
	wantAllNav := []appLink{
		{Href: "/", Text: "全部项目", Current: "page"},
		{Href: "/?project=example%2Fapp", Text: "example/app", Current: ""},
	}
	if got := navLinks(t, ctx); !slices.Equal(got, wantAllNav) {
		t.Errorf("切换到全部项目后的导航 = %+v，应为 %+v", got, wantAllNav)
	}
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
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "CSP 下的等人处理")
	if n := countNodes(t, ctx, "#stats svg"); n == 0 {
		t.Error("CSP 下的统计走势图没有画出来")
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
		t.Fatal("插入页面的内联脚本执行了")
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
	const ready = `(() => window.__appClickToken === undefined && document.readyState === "complete" && document.getElementById("status")?.dataset.state === "ok")()`
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := browser.WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Evaluate[bool](ready))
	})
	if err != nil {
		t.Fatalf("等待点击后的页面失败：%v", err)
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
		t.Fatalf("找不到链接 %s", selector)
	}
}

// TestAppClicksSendOnlyGET clicks every clickable element on the rendered page
// and the unknown-project page and checks that the browser only sends GET.
func TestAppClicksSendOnlyGET(t *testing.T) {
	t.Parallel()
	walkthrough := sample(t, "walkthrough")
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("project") == "missing/repo" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"urn:devflow:unknown-project","detail":"可选项目：example/app"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(walkthrough)
	})
	base, log := serveRecordedPage(t, api)
	ctx := browser.New(t, browser.WithManualTimers())

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("打开页面失败：%v", err)
	}
	waitAppState(t, ctx, "ok")

	links := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("a[href]")).map((a) => a.getAttribute("href"))`)
	if len(links) < 2 {
		t.Fatalf("页面上的链接 = %v，至少应有“全部项目”和项目链接", links)
	}
	for i := range links {
		if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
			t.Fatalf("重新打开页面失败：%v", err)
		}
		waitAppState(t, ctx, "ok")
		expr := fmt.Sprintf(`(() => {
			const links = document.querySelectorAll("a[href]");
			if (links.length <= %d) return false;
			window.__appClickToken = "pending";
			requestAnimationFrame(() => links[%d].click());
			return true;
		})()`, i, i)
		if !evalValue[bool](t, ctx, expr) {
			t.Fatalf("找不到第 %d 个链接", i)
		}
		waitAppClickNavigation(t, ctx)
	}

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("重新打开页面失败：%v", err)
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
		t.Fatal("页面上没有可点击的展开元素")
	}
	_ = evalValue[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)

	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/?project=missing%2Frepo")); err != nil {
		t.Fatalf("打开未登记项目失败：%v", err)
	}
	waitAppState(t, ctx, "unknown-project")
	clickAppLink(t, ctx, `#status a[href="/"]`)
	waitAppClickNavigation(t, ctx)

	methods, urls := log.snapshot()
	if len(methods) == 0 {
		t.Fatal("没有记录到页面发出的请求")
	}
	for i, method := range methods {
		if method != http.MethodGet {
			t.Errorf("点击页面元素时发出了 %s 请求：%s", method, urls[i])
		}
	}
	if methods[0] != http.MethodGet || !strings.HasPrefix(urls[0], "/") {
		t.Errorf("第一个请求 = %s %s", methods[0], urls[0])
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
		t.Fatal("找不到 example/app 的导航链接或无法聚焦")
	}
	if got := appActiveLinkHref(t, ctx); got != "/?project=example%2Fapp" {
		t.Fatalf("聚焦后的链接 = %q，应为 %q", got, "/?project=example%2Fapp")
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:01:00+08:00"
	projects, ok := doc["projects"].([]any)
	if !ok {
		t.Fatal("walkthrough 样本的 projects 不是数组")
	}
	doc["projects"] = append(projects, "example/extra")
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:01:00")
	if got := appActiveLinkHref(t, ctx); got != "/?project=example%2Fapp" {
		t.Errorf("项目增加后聚焦的链接 = %q，应为 %q", got, "/?project=example%2Fapp")
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:02:00+08:00", ""))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:02:00")
	if got := appActiveLinkHref(t, ctx); got != "/?project=example%2Fapp" {
		t.Errorf("项目减少后聚焦的链接 = %q，应为 %q", got, "/?project=example%2Fapp")
	}

	unknownAPI := newScriptedAPI()
	unknownCtx, _ := openAppPage(t, unknownAPI, "/?project=missing%2Frepo")
	unknownFirst := waitAppRequest(t, unknownAPI)
	replyApp(t, unknownFirst, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"可选项目：example/app"}`))
	waitAppState(t, unknownCtx, "unknown-project")

	focused = evalValue[bool](t, unknownCtx, `(() => {
		const link = document.querySelector('#status a[href="/"]');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`)
	if !focused {
		t.Fatal("找不到 unknown-project 状态里的“全部项目”链接或无法聚焦")
	}

	advanceApp(t, unknownCtx, 5*time.Second)
	unknownSecond := waitAppRequest(t, unknownAPI)
	replyApp(t, unknownSecond, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"可选项目：example/app、example/lib"}`))
	waitAppCondition(t, unknownCtx, `(() => {
		const status = document.getElementById("status");
		return Boolean(status && status.textContent.includes("example/lib"));
	})()`)
	if got := appActiveLinkHref(t, unknownCtx); got != "/" {
		t.Errorf("未登记项目刷新后聚焦的链接 = %q，应为 /", got)
	}

	beforeSettled := appFetch(t, unknownCtx).Settled
	advanceApp(t, unknownCtx, 5*time.Second)
	unknownThird := waitAppRequest(t, unknownAPI)
	replyApp(t, unknownThird, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"可选项目：example/app、example/lib"}`))
	waitAppRequestSettled(t, unknownCtx, beforeSettled)
	settleAppFrames(t, unknownCtx)
	if got := appActiveLinkHref(t, unknownCtx); got != "/" {
		t.Errorf("未登记项目相同内容刷新后聚焦的链接 = %q，应为 /", got)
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
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	abortApp(t, api, second)
	waitAppState(t, ctx, "stale")
	api.dropping.Store(false)
	settleAppFrames(t, ctx)
	status := queryStatusText(t, ctx)
	assertContains(t, status, "连不上服务", "连接断开后的状态")
	assertContains(t, status, "2026-12-17 10:00:00", "连接断开后的状态")
	assertNotContains(t, status, "10:05:00", "连接断开后的状态")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "连接断开后保留内容")
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("网络失败时 console.error 的输出 = %v，应为空", errors)
	}

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "恢复之后的问题"))
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:05:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "恢复之后的问题", "连接恢复后的内容")

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	assertDashboardRequest(t, fourth, "")
	replyApp(t, fourth, http.StatusNotFound, "application/problem+json", []byte(`{"type":"about:blank","detail":"不存在"}`))
	waitAppState(t, ctx, "stale")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "连不上服务", "非 unknown-project 的 404 状态")
	assertContains(t, status, "2026-12-17 10:05:00", "非 unknown-project 的 404 状态")
	if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
		t.Errorf("非 unknown-project 的 404 后区块的 hidden 状态 = %v，应全部显示", hidden)
	}
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "恢复之后的问题", "非 unknown-project 的 404 后保留内容")
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("非 unknown-project 的 404 时 console.error 的输出 = %v，应为空", errors)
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
				t.Fatalf("有多个 aria-current=page 的项目链接：%+v", styles)
			}
			current = &styles[i]
			continue
		}
		others = append(others, styles[i])
	}
	if current == nil {
		t.Fatalf("没有 aria-current=page 的项目链接：%+v", styles)
	}
	if current.Href != wantHref {
		t.Errorf("当前项目链接 = %q，应为 %q", current.Href, wantHref)
	}
	if len(others) == 0 {
		t.Fatalf("没有其他项目链接可供比较：%+v", styles)
	}
	for _, other := range others {
		if linkStylesDiffer(*current, other) {
			return
		}
	}
	t.Errorf("当前项目链接 %+v 与其他链接 %+v 的外观完全相同", *current, others)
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
		t.Fatalf("打开全部项目失败：%v", err)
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
	FromLabel     string                  `json:"from_label"`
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
		} `json:"trend"`
	} `json:"ci"`
	Tokens struct {
		Sum   float64               `json:"sum"`
		Trend []sampleSumTrendPoint `json:"trend"`
	} `json:"tokens"`
}

type sampleStatsPage struct {
	Stats []sampleStats `json:"stats"`
}

type appExpectedChartPoint struct {
	date  string
	value float64
}

type appExpectedChart struct {
	labelParts []string
	duration   bool
	points     []appExpectedChartPoint
}

func appFormatDuration(seconds float64) string {
	total := int(seconds)
	switch {
	case total < 60:
		return "不到 1 分钟"
	case total < 3600:
		return fmt.Sprintf("%d 分钟", total/60)
	case total < 86400:
		hours := total / 3600
		minutes := (total % 3600) / 60
		if minutes == 0 {
			return fmt.Sprintf("%d 小时", hours)
		}
		return fmt.Sprintf("%d 小时 %d 分", hours, minutes)
	default:
		days := total / 86400
		hours := (total % 86400) / 3600
		if hours == 0 {
			return fmt.Sprintf("%d 天", days)
		}
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	}
}

func chartValueMatchesExact(got string, accepted []string, allowCommas bool) bool {
	candidates := []string{got}
	if allowCommas {
		candidates = append(candidates, strings.ReplaceAll(got, ",", ""))
	}
	for _, candidate := range candidates {
		for _, want := range accepted {
			if candidate == want {
				return true
			}
		}
	}
	return false
}

func chartTitleMatches(got string, accepted []string, allowCommas bool) bool {
	if allowCommas {
		got = strings.ReplaceAll(got, ",", "")
	}
	for _, want := range accepted {
		if strings.Contains(got, want) {
			return true
		}
	}
	return false
}

func expectedWalkthroughCharts(t *testing.T) []appExpectedChart {
	t.Helper()
	var parsed sampleStatsPage
	if err := json.Unmarshal(sample(t, "walkthrough"), &parsed); err != nil {
		t.Fatalf("解析 walkthrough 统计失败：%v", err)
	}
	if len(parsed.Stats) != 1 {
		t.Fatalf("walkthrough 样本的统计条目数 = %d，应为 1", len(parsed.Stats))
	}
	stats := parsed.Stats[0]
	kindNames := map[string]string{"task": "任务", "unit": "单元", "work-item": "工作项"}
	var charts []appExpectedChart
	for _, phase := range stats.Phases {
		kind := kindNames[phase.Kind]
		if kind == "" {
			kind = phase.Kind
		}
		chart := appExpectedChart{
			labelParts: []string{kind, phase.FromLabel},
			duration:   true,
		}
		for _, point := range phase.Trend {
			chart.points = append(chart.points, appExpectedChartPoint{date: point.Date, value: point.MedianSeconds})
		}
		charts = append(charts, chart)
	}
	returned := appExpectedChart{labelParts: []string{"退回次数"}}
	for _, point := range stats.Returned.Trend {
		returned.points = append(returned.points, appExpectedChartPoint{date: point.Date, value: point.Count})
	}
	charts = append(charts, returned)

	ci := appExpectedChart{labelParts: []string{"CI"}, duration: true}
	for _, point := range stats.CI.Trend {
		value := 0.0
		if point.MedianSeconds != nil {
			value = *point.MedianSeconds
		}
		ci.points = append(ci.points, appExpectedChartPoint{date: point.Date, value: value})
	}
	charts = append(charts, ci)

	tokens := appExpectedChart{labelParts: []string{"token"}}
	for _, point := range stats.Tokens.Trend {
		tokens.points = append(tokens.points, appExpectedChartPoint{date: point.Date, value: point.Sum})
	}
	charts = append(charts, tokens)
	return charts
}

// TestAppStatsChartsUseSampleData checks that each statistics chart is labeled
// with its statistic and plots the dates and values from the sample's matching
// trend, and that a null CI median is shown as none.
func TestAppStatsChartsUseSampleData(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")

	first := waitAppRequest(t, api)
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")

	expected := expectedWalkthroughCharts(t)
	charts := appStatsCharts(t, ctx)
	if len(charts) != len(expected) {
		t.Fatalf("走势图数目 = %d，应为 %d", len(charts), len(expected))
	}
	for i, want := range expected {
		got := charts[i]
		for _, part := range want.labelParts {
			if !strings.Contains(got.Label, part) {
				t.Errorf("第 %d 张图的 aria-label = %q，应包含 %q", i, got.Label, part)
			}
		}
		if len(got.Points) != len(want.points) {
			t.Errorf("第 %d 张图（%q）的点数 = %d，应为 %d", i, got.Label, len(got.Points), len(want.points))
			continue
		}
		for j, point := range want.points {
			actual := got.Points[j]
			if actual.Date != point.date {
				t.Errorf("第 %d 张图第 %d 个点的日期 = %q，应为 %q", i, j, actual.Date, point.date)
			}
			raw := strconv.FormatFloat(point.value, 'f', -1, 64)
			accepted := []string{raw}
			if want.duration {
				accepted = append(accepted, appFormatDuration(point.value))
			}
			if !chartValueMatchesExact(actual.Value, accepted, !want.duration) {
				t.Errorf("第 %d 张图第 %d 个点的值 = %q，应为 %v 之一", i, j, actual.Value, accepted)
			}
			if !chartTitleMatches(actual.Title, accepted, !want.duration) {
				t.Errorf("第 %d 张图第 %d 个点的提示 = %q，应包含 %v 之一", i, j, actual.Title, accepted)
			}
		}
	}

	doc := sampleDocument(t, "walkthrough")
	stats, ok := doc["stats"].([]any)
	if !ok || len(stats) == 0 {
		t.Fatal("walkthrough 样本缺少统计条目")
	}
	stat, ok := stats[0].(map[string]any)
	if !ok {
		t.Fatal("walkthrough 样本的统计条目不合法")
	}
	stat["ci"] = map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}}
	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	ciValue := evalValue[string](t, ctx, `(() => {
		for (const group of document.querySelectorAll("#stats .stat-group")) {
			const heading = group.querySelector("h4");
			if (heading && heading.textContent.includes("CI")) {
				const value = group.querySelector(".stat-value");
				return value ? value.textContent : "";
			}
		}
		return "";
	})()`)
	if ciValue != "暂无" {
		t.Errorf("CI 为 null 时的数值 = %q，应为 暂无", ciValue)
	}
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
	replyApp(t, first, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:00:00+08:00", "第一次的问题"))
	select {
	case <-trendRequested:
	case <-time.After(5 * time.Second):
		t.Fatal("页面没有请求 /trend.js")
	}

	assertConsistent := func(label string) {
		t.Helper()
		waiting := countNodes(t, ctx, "#waiting article")
		status := queryStatusText(t, ctx)
		if waiting > 0 && strings.Contains(status, "还没有读到内容") {
			t.Errorf("%s：区块有 %d 项，但状态写着 %q", label, waiting, status)
		}
	}

	advanceApp(t, ctx, 10*time.Second)
	waitAppState(t, ctx, "stale")
	settleAppFrames(t, ctx)
	assertConsistent("第一次读取超时后")

	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", "第二次的问题"))
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	assertConsistent("第二次应答到达后")

	release()
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "2026-12-17 10:05:00")
	settleAppFrames(t, ctx)
	waitingText := queryText(t, ctx, "#waiting")
	assertContains(t, waitingText, "第二次的问题", "放行走势模块后的内容")
	assertNotContains(t, waitingText, "第一次的问题", "放行走势模块后的内容")
	assertConsistent("第二次读取完成并显示 ok 后")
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
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")
	settleAppFrames(t, ctx)

	if count := appStatusLiveRegionCount(t, ctx); count != 1 {
		t.Errorf("#status 里的实时区域数目 = %d，应为 1", count)
	}
	if live := appStatusLiveText(t, ctx); strings.Contains(live, "10:00:00") || strings.Contains(live, "内容截至") {
		t.Errorf("实时区域文字 %q 不应包含内容的时刻", live)
	}
	timeOutsideLive := evalValue[bool](t, ctx, `(() => {
		const status = document.getElementById("status");
		if (!status) return false;
		const live = status.querySelector('[role="status"], [aria-live]') || status;
		const time = document.getElementById("status-time");
		return Boolean(time && !live.contains(time));
	})()`)
	if !timeOutsideLive {
		t.Error("内容的时刻应位于实时区域之外")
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
		t.Fatal("安装状态实时区域的观察器失败")
	}

	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusOK, "application/json", appSampleWithNow(t, "2026-12-17T10:05:00+08:00", ""))
	waitAppRequestSettled(t, ctx, beforeSettled)
	waitAppStatusContains(t, ctx, "2026-12-17 10:05:00")
	settleAppFrames(t, ctx)
	if got := appStatusMutations(t, ctx); got != 0 {
		t.Errorf("只有 now 不同的两次成功读取之间，实时区域发生了 %d 次 DOM 变动，应为 0", got)
	}

	beforeSettled = appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	if got := appStatusMutations(t, ctx); got != 1 {
		t.Errorf("从 ok 变为 stale 时实时区域发生了 %d 次 DOM 变动，应为 1", got)
	}
	status := queryStatusText(t, ctx)
	assertContains(t, status, "连不上服务", "stale 状态")
	assertContains(t, status, "2026-12-17 10:05:00", "stale 状态")
	if live := appStatusLiveText(t, ctx); strings.Contains(live, "10:05:00") || strings.Contains(live, "内容截至") {
		t.Errorf("stale 时实时区域文字 %q 不应包含内容的时刻", live)
	}

	beforeSettled = appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	replyApp(t, fourth, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	if got := appStatusMutations(t, ctx); got != 1 {
		t.Errorf("连续两次相同失败后实时区域共发生 %d 次 DOM 变动，应仍为 1", got)
	}
	if state := evalValue[string](t, ctx, `document.getElementById("status").dataset.state`); state != "stale" {
		t.Errorf("连续失败后 #status 的 data-state = %q，应为 stale", state)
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
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")
	displayed := "2026-12-17 10:00:00"

	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"缺 waiting", func(doc map[string]any) { delete(doc, "waiting") }},
		{"空对象", func(doc map[string]any) {
			for key := range doc {
				delete(doc, key)
			}
		}},
		{"projects 不是数组", func(doc map[string]any) { doc["projects"] = "example/app" }},
		{"anomalies 为 null", func(doc map[string]any) { doc["anomalies"] = nil }},
		{"stats 不是数组", func(doc map[string]any) { doc["stats"] = map[string]any{} }},
		{"finished 缺失", func(doc map[string]any) { delete(doc, "finished") }},
		{"decisions 为 null", func(doc map[string]any) { doc["decisions"] = nil }},
		{"sessions 不是数组", func(doc map[string]any) { doc["sessions"] = "x" }},
		{"active 缺失", func(doc map[string]any) { delete(doc, "active") }},
		{"active.tasks 不是数组", func(doc map[string]any) {
			active, ok := doc["active"].(map[string]any)
			if ok {
				active["tasks"] = nil
			}
		}},
		{"active.units 不是数组", func(doc map[string]any) {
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
			assertContains(t, status, "连不上服务", "缺少区块的应答状态")
			assertContains(t, status, displayed, "缺少区块的应答状态")
			assertNotContains(t, status, "11:00:00", "缺少区块的应答状态")
			if n := countNodes(t, ctx, "#waiting article"); n == 0 {
				t.Errorf("缺少区块的应答清空了已有的等人处理内容")
			}
			if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
				t.Errorf("缺少区块的应答写入了 %d 个空标记", n)
			}

			recovered := fmt.Sprintf("2026-12-17T10:%02d:00+08:00", i+1)
			advanceApp(t, ctx, 5*time.Second)
			next := waitAppRequest(t, api)
			assertDashboardRequest(t, next, "")
			replyApp(t, next, http.StatusOK, "application/json", appSampleWithNow(t, recovered, ""))
			waitAppState(t, ctx, "ok")
			waitAppStatusContains(t, ctx, strings.ReplaceAll(recovered, "T", " ")[:19])
			displayed = fmt.Sprintf("2026-12-17 10:%02d:00", i+1)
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

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	replyApp(t, second, http.StatusNotFound, "application/problem+json",
		[]byte(`{"type":"urn:devflow:unknown-project","detail":"可选项目：example/app"}`))
	waitAppState(t, ctx, "unknown-project")

	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	replyApp(t, third, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	status := queryStatusText(t, ctx)
	assertContains(t, status, "没有登记", "未登记项目后断开的说明")
	assertContains(t, status, "可选项目：example/app", "未登记项目后断开的说明")
	assertNotContains(t, status, "内容截至", "未登记项目后断开的状态")
	assertNotContains(t, status, "2026-12-17 10:00:00", "未登记项目后断开的状态")
	if text := queryText(t, ctx, `#status a[href="/"]`); text != "全部项目" {
		t.Errorf("未登记项目后断开时“全部项目”链接文字 = %q，应为 全部项目", text)
	}

	advanceApp(t, ctx, 5*time.Second)
	fourth := waitAppRequest(t, api)
	replySample(t, fourth, "walkthrough")
	waitAppState(t, ctx, "ok")
	if hidden := sectionHiddenStates(t, ctx); !allFalse(hidden) {
		t.Errorf("恢复后区块的 hidden 状态 = %v，应全部显示", hidden)
	}
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "恢复后的等人处理")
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
				t.Fatalf("网页文件首次失败后页面载入次数 = %d，应为 1", got)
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
				t.Errorf("恢复后页面载入次数 = %d，应为 %d", got, wantLoads)
			}
			waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")
			if search := evalValue[string](t, ctx, `window.location.search`); search != "?project=example%2Fapp" {
				t.Errorf("恢复后的地址查询串 = %q，应为 ?project=example%%2Fapp", search)
			}
			wantNav := []appLink{
				{Href: "/", Text: "全部项目", Current: ""},
				{Href: "/?project=example%2Fapp", Text: "example/app", Current: "page"},
			}
			if got := navLinks(t, ctx); !slices.Equal(got, wantNav) {
				t.Errorf("恢复后的项目导航 = %+v，应为 %+v", got, wantNav)
			}
			assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "恢复后的等人处理")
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
		t.Fatalf("网页文件首次失败后页面载入次数 = %d，应为 1", got)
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
		assertContains(t, status, "连不上服务", "服务停止应答时的状态")
		assertNotContains(t, status, incompleteStatusMessage, "服务停止应答时的状态")
		if got := pageLoads.Load(); got != 1 {
			t.Fatalf("第 %d 次读取失败时页面载入次数 = %d，应为 1", i, got)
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
		t.Errorf("服务恢复后页面载入次数 = %d，应为 %d", got, wantLoads)
	}
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "服务恢复后的等人处理")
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
		t.Fatalf("网页文件首次失败后页面载入次数 = %d，应为 1", got)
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
		t.Fatalf("网页文件再次失败后页面载入次数 = %d，应为 2", got)
	}
	replySample(t, third, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("重新载入后立刻又载入了页面，载入次数 = %d", got)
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
			t.Fatalf("网页文件失败后 %d 秒页面载入次数 = %d，应为 2", step*5, got)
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
		t.Fatalf("网页文件失败满 60 秒后页面载入次数 = %d，应为 3", got)
	}
	replySample(t, fourth, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 3 {
		t.Fatalf("第二次重新载入后又载入了页面，载入次数 = %d", got)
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
		t.Fatalf("网页文件首次失败后页面载入次数 = %d，应为 1", got)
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
		t.Fatalf("记录的时刻晚于现在时，再次失败后页面载入次数 = %d，应为 2", got)
	}
	if stored := evalValue[string](t, ctx, fmt.Sprintf(`window.sessionStorage.getItem(%s)`, jsLiteral(appLastReloadStorageKey))); stored != strconv.FormatInt(reloadedAt.UnixMilli(), 10) {
		t.Errorf("重新载入后记录的时刻 = %q，应为 %d", stored, reloadedAt.UnixMilli())
	}
	replySample(t, third, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("重新载入后又载入了页面，载入次数 = %d", got)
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
		t.Fatalf("记录的时刻改写后 5 秒内页面载入次数 = %d，应为 2", got)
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
		t.Fatalf("sessionStorage 不可用时页面载入次数 = %d，应为 1", got)
	}
	if n := countNodes(t, ctx, "#stats svg"); n != 0 {
		t.Errorf("网页文件失败时出现了 %d 张走势图", n)
	}
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("网页文件失败时区块出现了 %d 个空标记", n)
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
		t.Fatal("没有读到状态样式")
	}
	if styles.Incomplete["borderLeftStyle"] != "dashed" {
		t.Errorf("incomplete 状态左边框样式 = %q，应为 dashed", styles.Incomplete["borderLeftStyle"])
	}
	for property, want := range styles.Stale {
		if got := styles.Incomplete[property]; got != want {
			t.Errorf("incomplete 状态 %s = %q，stale 为 %q", property, got, want)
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
		t.Fatalf("sessionStorage 不可用并再次失败后页面载入次数 = %d，应为 1", got)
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
	assertContains(t, status, "连不上服务", "连不上服务时的状态")
	assertContains(t, status, "还没有读到内容", "连不上服务时的状态")
	assertNotContains(t, status, incompleteStatusMessage, "连不上服务时的状态")
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("连不上服务时页面载入次数 = %d，应为 1", got)
	}

	api.dropping.Store(false)
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replySample(t, second, "walkthrough")
	waitAppState(t, ctx, "ok")
	if got := pageLoads.Load(); got != 1 {
		t.Fatalf("服务恢复后页面载入次数 = %d，应为 1", got)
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
		t.Errorf("render.js 首次失败后页面载入次数 = %d，应为 1", got)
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
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "模块恢复后的等人处理")
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("模块恢复后区块出现了 %d 个空标记", n)
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || strings.TrimSpace(strings.Join(errors, "\n")) == "" {
		t.Errorf("render.js 加载失败时 console.error 的输出 = %v，应有该异常", errors)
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
		t.Fatalf("走势模块首次失败后页面载入次数 = %d，应为 1", got)
	}
	if n := countNodes(t, ctx, "#stats svg"); n != 0 {
		t.Errorf("走势模块加载失败时出现了 %d 张走势图", n)
	}
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("首次模块加载失败时区块出现了 %d 个空标记", n)
	}
	if n := renderRequests.Load(); n != 0 {
		t.Errorf("走势模块失败时 render.js 被请求了 %d 次，应先加载 /trend.js", n)
	}
	if result := evalValue[string](t, ctx, `import("/render.js").then(() => "resolved", () => "rejected")`); result != "rejected" {
		t.Errorf("trend.js 503 时 import(\"/render.js\") 的结果 = %q，应为 rejected", result)
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || strings.TrimSpace(strings.Join(errors, "\n")) == "" {
		t.Errorf("trend.js 加载失败时 console.error 的输出 = %v，应有该异常", errors)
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
		t.Fatalf("走势模块再次失败后页面载入次数 = %d，应为 2", got)
	}
	replySample(t, third, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 2 {
		t.Fatalf("60 秒内又载入了页面，载入次数 = %d", got)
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
		t.Fatalf("走势模块恢复后页面载入次数 = %d，应为 %d", got, wantLoads)
	}
	waitAppStatusContains(t, ctx, "2026-12-17 10:00:00")
	assertContains(t, queryText(t, ctx, `#waiting [data-id="1"]`), "要决定", "走势模块恢复后的等人处理")
	if n := countNodes(t, ctx, "#stats svg"); n <= 0 {
		t.Errorf("走势模块恢复后走势图数 = %d，应大于 0", n)
	}
}
