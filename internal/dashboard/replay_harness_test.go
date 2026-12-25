package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core/coretest"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

// replayRequest is one request the replay page sent to /api/v1/replay or
// /api/v1/replay/telemetry, held until the test answers it.
type replayRequest struct {
	Method   string
	Path     string
	RawQuery string
	Query    url.Values
	api      *replayAPI
	reply    chan replayReply
}

type replayReply struct {
	status int
	body   []byte
	abort  bool
}

// replayAPI hands the page's data requests to the test in arrival order.
type replayAPI struct {
	requests chan replayRequest
	dropping atomic.Bool
	mu       sync.Mutex
	// refused holds the path and query of every data request the test
	// answered with an error status or whose connection it dropped.
	refused map[string]bool
}

func (a *replayAPI) refuse(path, rawQuery string) {
	location := path
	if rawQuery != "" {
		location += "?" + rawQuery
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refused == nil {
		a.refused = map[string]bool{}
	}
	a.refused[location] = true
}

// refusedAt reports whether the test refused a data request to location (a
// path with query).
func (a *replayAPI) refusedAt(location string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refused[location]
}

func dropConnection(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

func (a *replayAPI) serve(w http.ResponseWriter, r *http.Request) {
	if a.dropping.Load() {
		a.refuse(r.URL.Path, r.URL.RawQuery)
		dropConnection(w)
		return
	}
	req := replayRequest{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawQuery: r.URL.RawQuery,
		Query:    r.URL.Query(),
		api:      a,
		reply:    make(chan replayReply, 1),
	}
	select {
	case a.requests <- req:
	case <-r.Context().Done():
		return
	}
	var reply replayReply
	select {
	case reply = <-req.reply:
	case <-r.Context().Done():
		return
	}
	if reply.abort {
		dropConnection(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(reply.status)
	_, _ = w.Write(reply.body)
}

// Next returns the next data request the page sent, failing t when none
// arrives within pageWaitBase widened by coretest.Scale.
func (a *replayAPI) Next(t *testing.T) replayRequest {
	t.Helper()
	select {
	case req := <-a.requests:
		return req
	case <-time.After(coretest.Scale(pageWaitBase)):
		t.Fatal("timed out waiting for a replay data request")
		return replayRequest{}
	}
}

// Expect returns the next data request and checks that it is a GET of path.
func (a *replayAPI) Expect(t *testing.T, path string) replayRequest {
	t.Helper()
	req := a.Next(t)
	if req.Method != http.MethodGet {
		t.Errorf("replay request %s %s, want GET", req.Method, req.Path)
	}
	if req.Path != path {
		t.Errorf("replay request path = %q, want %q", req.Path, path)
	}
	return req
}

// Quiet fails t if the page has sent a data request nobody took.
func (a *replayAPI) Quiet(t *testing.T) {
	t.Helper()
	select {
	case req := <-a.requests:
		t.Errorf("unexpected replay request %s %s?%s", req.Method, req.Path, req.RawQuery)
	default:
	}
}

// JSON answers the request with status and body encoded as JSON.
func (r replayRequest) JSON(t *testing.T, status int, body any) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode replay reply: %v", err)
	}
	r.send(t, replayReply{status: status, body: data})
}

// Abort drops the connection of req and of every later data request until
// Resume, so the page's fetch rejects even when the browser retries it.
func (a *replayAPI) Abort(t *testing.T, req replayRequest) {
	t.Helper()
	a.dropping.Store(true)
	req.send(t, replayReply{abort: true})
}

// Resume lets data requests through to the test again after Abort.
func (a *replayAPI) Resume() {
	a.dropping.Store(false)
}

func (r replayRequest) send(t *testing.T, reply replayReply) {
	t.Helper()
	if r.api != nil && (reply.abort || reply.status >= http.StatusBadRequest) {
		r.api.refuse(r.Path, r.RawQuery)
	}
	select {
	case r.reply <- reply:
	case <-time.After(coretest.Scale(pageWaitBase)):
		t.Fatal("timed out answering a replay request")
	}
}

// jsonEqual reports whether a and b encode to the same JSON.
func jsonEqual(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(x) == string(y)
}

// replayTestdata reads testdata/replay/<name>.json as a generic document.
func replayTestdata(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "replay", name+".json"))
	if err != nil {
		t.Fatalf("read replay fixture %s: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse replay fixture %s: %v", name, err)
	}
	return doc
}

// replayServe starts a server that serves the embedded web files with the
// page headers, the replay page at /replay/ and /replay as a redirect, and
// passes the replay data paths to api.
func replayServe(t *testing.T, api *replayAPI) string {
	t.Helper()
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.HandleMethodNotAllowed = true
	page := func(c *gin.Context) {
		path := c.Request.URL.Path
		switch path {
		case "/api/v1/replay", "/api/v1/replay/telemetry":
			if api == nil {
				c.Status(http.StatusNotFound)
				return
			}
			api.serve(c.Writer, c.Request)
		case "/replay":
			location := "/replay/"
			if c.Request.URL.RawQuery != "" {
				location += "?" + c.Request.URL.RawQuery
			}
			c.Redirect(http.StatusMovedPermanently, location)
		case "/replay/":
			data, err := fs.ReadFile(WebFS(), "replay/index.html")
			if err != nil {
				c.Status(http.StatusInternalServerError)
				return
			}
			c.Header("Cache-Control", "no-cache")
			c.Data(http.StatusOK, "text/html; charset=utf-8", data)
		case "/":
			c.Data(http.StatusOK, "text/html; charset=utf-8", []byte("<!doctype html><html><body></body></html>"))
		default:
			files.ServeHTTP(c.Writer, c.Request)
		}
	}
	engine.GET("/*path", page)
	engine.HEAD("/*path", page)
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	return server.URL
}

// replayWatchSource records, from the first script of every document, the
// page's console errors and warnings, Content Security Policy violations and
// fetch calls.
const replayWatchSource = `(() => {
  const watch = { problems: [], violations: [], fetches: [] };
  window.__replayWatch = watch;
  for (const level of ["error", "warn"]) {
    const original = console[level].bind(console);
    console[level] = (...args) => {
      watch.problems.push(level + ": " + args.map((arg) => arg instanceof Error ? arg.name + ": " + arg.message : String(arg)).join(" "));
      original(...args);
    };
  }
  document.addEventListener("securitypolicyviolation", (event) => {
    watch.violations.push(String(event.violatedDirective) + " " + String(event.blockedURI));
  });
  const fetchOriginal = window.fetch.bind(window);
  window.fetch = (input, init) => {
    const options = init && typeof init === "object" ? init : {};
    watch.fetches.push({
      url: typeof input === "string" ? input : (input && input.url) || "",
      method: typeof options.method === "string" ? options.method : "GET",
      cache: typeof options.cache === "string" ? options.cache : "",
    });
    return fetchOriginal(input, init);
  };
})();`

// replayNetRequest is one request the browser made, as the network domain
// reported it.
type replayNetRequest struct {
	Method string
	URL    string
}

// replayNetFailure is a line the browser itself logged for a failed request,
// such as "Failed to load resource: the server responded with a status of
// 404 (Not Found)".
type replayNetFailure struct {
	URL  string
	Text string
}

type replayNetLog struct {
	mu       sync.Mutex
	requests []replayNetRequest
	failures []replayNetFailure
}

func (l *replayNetLog) handle(ev any) {
	switch event := ev.(type) {
	case *network.EventRequestWillBeSent:
		if event.Request != nil {
			l.mu.Lock()
			l.requests = append(l.requests, replayNetRequest{Method: event.Request.Method, URL: event.Request.URL})
			l.mu.Unlock()
		}
	case *cdplog.EventEntryAdded:
		if entry := event.Entry; entry != nil && entry.Source == cdplog.EntrySourceNetwork && entry.Level == cdplog.EntryLevelError {
			l.mu.Lock()
			l.failures = append(l.failures, replayNetFailure{URL: entry.URL, Text: strings.TrimSpace(entry.Text)})
			l.mu.Unlock()
		}
	}
}

func (l *replayNetLog) snapshot() []replayNetRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]replayNetRequest(nil), l.requests...)
}

func (l *replayNetLog) failed() []replayNetFailure {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]replayNetFailure(nil), l.failures...)
}

// replayPage is the replay page open in a browser with manual timers.
type replayPage struct {
	ctx  context.Context
	base string
	api  *replayAPI
	net  *replayNetLog
}

type replayPageOptions struct {
	timezone string
	locale   string
}

// replayPageOption configures openReplayPage.
type replayPageOption func(*replayPageOptions)

// withReplayTimezone sets the browser's time zone (UTC by default).
func withReplayTimezone(zone string) replayPageOption {
	return func(o *replayPageOptions) { o.timezone = zone }
}

// withReplayLocale stores an interface language choice before the page loads.
func withReplayLocale(locale string) replayPageOption {
	return func(o *replayPageOptions) { o.locale = locale }
}

func replayInitScript(source string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		runNow := false
		_, err := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source:         source,
			RunImmediately: &runNow,
		})
		return err
	})
}

// openReplayPage serves the page with a scripted data interface and opens
// location (a path with query) in a new browser page.
func openReplayPage(t *testing.T, location string, opts ...replayPageOption) *replayPage {
	t.Helper()
	options := replayPageOptions{timezone: "UTC"}
	for _, opt := range opts {
		opt(&options)
	}
	api := &replayAPI{requests: make(chan replayRequest, 64)}
	base := replayServe(t, api)
	ctx := browser.New(t, browser.WithManualTimers())
	netLog := &replayNetLog{}
	if err := chromedp.Listen(ctx, netLog.handle); err != nil {
		t.Fatalf("listen for network requests: %v", err)
	}
	zone := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: options.timezone})
		return err
	})
	steps := []chromedp.Action[chromedp.Void]{zone, replayInitScript(replayWatchSource)}
	if options.locale != "" {
		steps = append(steps, replayInitScript(fmt.Sprintf(
			`(() => { try { localStorage.setItem("devflow.dashboard.locale", %s); } catch (_) {} })();`,
			replayJS(options.locale),
		)))
	}
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("prepare replay page: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+location)); err != nil {
		t.Fatalf("open replay page: %v", err)
	}
	return &replayPage{ctx: ctx, base: base, api: api, net: netLog}
}

// replayJS encodes value as a JavaScript string literal.
func replayJS(value string) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// replayEval evaluates expr in the page, awaiting a promise result.
func replayEval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	value, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
	if err != nil {
		t.Fatalf("evaluate in page: %v\n%s", err, expr)
	}
	return value
}

// waitFor polls the boolean expression expr until it holds, for at most
// pageWaitBase widened by coretest.Scale.
func (p *replayPage) waitFor(t *testing.T, what, expr string) {
	t.Helper()
	pollCtx, cancel := context.WithTimeout(p.ctx, coretest.Scale(pageWaitBase))
	defer cancel()
	err := browser.WaitFor(pollCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Poll[bool](expr, chromedp.WithPollingTimeout(0)))
	})
	if err != nil {
		t.Fatalf("waiting for %s: %v", what, err)
	}
}

// waitState waits until #status carries data-state state.
func (p *replayPage) waitState(t *testing.T, state string) {
	t.Helper()
	p.waitFor(t, "status "+state, fmt.Sprintf(`document.getElementById("status")?.dataset.state === %s`, replayJS(state)))
}

// advance runs the page's timers due within d.
func (p *replayPage) advance(t *testing.T, d time.Duration) {
	t.Helper()
	if err := browser.Advance(p.ctx, d); err != nil {
		t.Fatalf("advance page timers by %v: %v", d, err)
	}
}

// click clicks the first element matching selector, failing t when none does.
func (p *replayPage) click(t *testing.T, selector string) {
	t.Helper()
	if !replayEval[bool](t, p.ctx, fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		node.click();
		return true;
	})()`, replayJS(selector))) {
		t.Fatalf("no element matches %s", selector)
	}
}

// key sends a key press with the given DOM key value to the focused element.
func (p *replayPage) key(t *testing.T, key string) {
	t.Helper()
	if _, err := chromedp.Run(p.ctx, chromedp.KeyEvent(key)); err != nil {
		t.Fatalf("press %q: %v", key, err)
	}
}

// location returns the page's path and query.
func (p *replayPage) location(t *testing.T) string {
	t.Helper()
	return replayEval[string](t, p.ctx, `location.pathname + location.search`)
}

type replayWatch struct {
	Problems   []string `json:"problems"`
	Violations []string `json:"violations"`
	Fetches    []struct {
		URL    string `json:"url"`
		Method string `json:"method"`
		Cache  string `json:"cache"`
	} `json:"fetches"`
}

// watch returns what the page's watch script recorded so far.
func (p *replayPage) watch(t *testing.T) replayWatch {
	t.Helper()
	return replayEval[replayWatch](t, p.ctx, `window.__replayWatch || { problems: [], violations: [], fetches: [] }`)
}

// waitNetworkFailure waits, for at most pageWaitBase widened by
// coretest.Scale, until the browser has logged the failure of the request to
// location (a path with query).
func (p *replayPage) waitNetworkFailure(t *testing.T, location string) {
	t.Helper()
	pollCtx, cancel := context.WithTimeout(p.ctx, coretest.Scale(pageWaitBase))
	defer cancel()
	err := browser.WaitFor(pollCtx, func(context.Context) (bool, error) {
		return slices.ContainsFunc(p.net.failed(), func(failure replayNetFailure) bool { return failure.URL == p.base+location }), nil
	})
	if err != nil {
		t.Fatalf("waiting for the browser to log the failure of %s: %v (logged: %+v)", location, err, p.net.failed())
	}
}

// cleanProblems returns what assertClean reports, one problem a line.
func (p *replayPage) cleanProblems(t *testing.T) []string {
	t.Helper()
	var problems []string
	watch := p.watch(t)
	if len(watch.Problems) != 0 {
		problems = append(problems, fmt.Sprintf("console problems = %q, want none", watch.Problems))
	}
	if len(watch.Violations) != 0 {
		problems = append(problems, fmt.Sprintf("CSP violations = %q, want none", watch.Violations))
	}
	for _, call := range watch.Fetches {
		if call.Method != http.MethodGet || call.Cache != "no-store" {
			problems = append(problems, fmt.Sprintf("fetch %s %s cache %q, want GET with no-store", call.Method, call.URL, call.Cache))
		}
	}
	requests := p.net.snapshot()
	if len(requests) == 0 {
		problems = append(problems, "the browser made no requests")
	}
	for _, request := range requests {
		// The browser draws the date and time fields' picker icon from a data:
		// URL of its own; it never leaves the browser.
		if strings.HasPrefix(request.URL, "data:") {
			continue
		}
		if request.Method != http.MethodGet {
			problems = append(problems, fmt.Sprintf("request %s %s, want GET", request.Method, request.URL))
		}
		if !strings.HasPrefix(request.URL, p.base+"/") {
			problems = append(problems, fmt.Sprintf("request %s is outside the page's origin %s", request.URL, p.base))
		}
	}
	for _, failure := range p.net.failed() {
		if location, ok := strings.CutPrefix(failure.URL, p.base); ok && p.api.refusedAt(location) {
			continue
		}
		problems = append(problems, fmt.Sprintf("the browser logged a failed request: %s (%s)", failure.Text, failure.URL))
	}
	return problems
}

// assertClean checks that the page logged no error or warning, violated no
// Content Security Policy directive, fetched only with GET and no-store, made
// only GET requests to its own origin (data: URLs are not requests), and had
// no request fail other than the data requests the test refused, whose
// failure the browser logs on its own.
func (p *replayPage) assertClean(t *testing.T) {
	t.Helper()
	for _, problem := range p.cleanProblems(t) {
		t.Error(problem)
	}
}

// TestReplayPageCleanCheck checks how the page check treats the line the
// browser itself logs for a failed request: left out for a read the test
// refused by design, a problem for any other request.
func TestReplayPageCleanCheck(t *testing.T) {
	t.Parallel()
	p := openReplayPage(t, "/replay/?project=example%2Fmissing")
	p.api.Expect(t, "/api/v1/replay").JSON(t, http.StatusNotFound, map[string]any{
		"type": "urn:devflow:unknown-project", "detail": "project example/missing is not registered", "projects": []any{"example/app"},
	})
	p.waitState(t, "unknown-project")
	p.waitNetworkFailure(t, "/api/v1/replay?project=example%2Fmissing")
	if problems := p.cleanProblems(t); len(problems) != 0 {
		t.Errorf("problems after a read the test refused = %q, want none", problems)
	}
	replayEval[bool](t, p.ctx, `new Promise((resolve) => {
		const image = document.createElement("img");
		image.addEventListener("error", () => resolve(true), { once: true });
		image.src = "/replay/missing.png";
		document.body.append(image);
	})`)
	p.waitNetworkFailure(t, "/replay/missing.png")
	problems := p.cleanProblems(t)
	if len(problems) != 1 || !strings.Contains(problems[0], p.base+"/replay/missing.png") || !strings.Contains(problems[0], "404") {
		t.Errorf("problems after an unexpected failed request = %q, want its network line alone", problems)
	}
}
