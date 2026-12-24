package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

const (
	redesignReloadStorageKey = "devflow.dashboard.redesign.last-reload-at"
	redesignIncompleteText   = "The page did not load completely; it will reload automatically"
)

// TestRedesignShell verifies the served entry of the redesigned page: booting in
// the stored language, the skip link, and the throttled reload after a startup
// failure.
func TestRedesignShell(t *testing.T) {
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
		requests := newRedesignShellRequests()
		if err := chromedp.Listen(ctx, requests.handle); err != nil {
			t.Fatalf("listening for page requests: %v", err)
		}
		if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/redesign/")); err != nil {
			t.Fatalf("failed to open redesign shell: %v", err)
		}
		waitAppCondition(t, ctx, `(() => {
			if (document.readyState !== "complete") return false;
			if (document.documentElement.lang !== "zh-CN") return false;
			const status = document.getElementById("status");
			if (!status || status.dataset.state !== "error") return false;
			if ((status.textContent || "").trim() !== "连不上服务") return false;
			if (document.querySelectorAll("#views > a").length !== 5) return false;
			return performance.getEntriesByType("resource").some((entry) => entry.name.endsWith("/redesign/app.js"));
		})()`)
		settleAppFrames(t, ctx)

		type linkInfo struct {
			Href    string `json:"href"`
			Current string `json:"current"`
		}
		views := evalValue[[]linkInfo](t, ctx, `Array.from(document.querySelectorAll("#views > a")).map((node) => ({
			href: node.getAttribute("href") || "",
			current: node.getAttribute("aria-current") || "",
		}))`)
		wantViews := []linkInfo{
			{"./", "page"},
			{"./?view=work", ""},
			{"./?view=audit", ""},
			{"./?view=stats", ""},
			{"/replay/", ""},
		}
		if !slices.Equal(views, wantViews) {
			t.Errorf("header tabs = %+v, want %+v", views, wantViews)
		}

		if !evalValue[bool](t, ctx, `(() => {
			if (document.activeElement && typeof document.activeElement.blur === "function") {
				document.activeElement.blur();
			}
			const body = document.body;
			body.setAttribute("tabindex", "-1");
			body.focus();
			body.removeAttribute("tabindex");
			return document.activeElement === body;
		})()`) {
			t.Fatal("failed to move focus to document body")
		}
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\t")); err != nil {
			t.Fatalf("pressing Tab: %v", err)
		}
		if got := evalValue[string](t, ctx, `document.activeElement?.getAttribute("data-focus-key") || ""`); got != "skip-link" {
			t.Fatalf("first Tab stop = %q, want skip-link", got)
		}
		requests.waitIdle(t, 10*time.Second)
		sentBefore := len(requests.snapshot())
		originBefore := evalValue[float64](t, ctx, `performance.timeOrigin`)
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
			t.Fatalf("activating skip link: %v", err)
		}
		waitAppCondition(t, ctx, `window.location.hash === "#content" && document.activeElement === document.getElementById("content")`)
		settleAppFrames(t, ctx)
		if origin := evalValue[float64](t, ctx, `performance.timeOrigin`); origin != originBefore {
			t.Errorf("skip link activation reloaded the page: timeOrigin %v, want %v", origin, originBefore)
		}
		var sent []redesignShellRequest
		for _, request := range requests.snapshot()[sentBefore:] {
			if request.sentByPage() {
				sent = append(sent, request)
			}
		}
		if len(sent) != 0 {
			t.Errorf("skip link activation made %d new requests %+v, want 0", len(sent), sent)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("startup failure reload throttle", func(t *testing.T) {
		t.Parallel()
		initial := time.UnixMilli(1_765_000_000_000)
		base, loads := serveRedesignFailingStartup(t, "/redesign/app.js")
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
		base, loads := serveRedesignFailingStartup(t, "/redesign/app.js")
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
		base, loads := serveRedesignFailingStartup(t, "/redesign/app.js")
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
		base, loads := serveRedesignFailingStartup(t, "/redesign/app.js")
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

	t.Run("startup failure of the language module falls back to English", func(t *testing.T) {
		t.Parallel()
		initial := time.UnixMilli(1_765_000_000_000)
		base, loads := serveRedesignFailingStartup(t, "/shared/i18n.js")
		ctx := openRedesignTestPage(t, base, "/redesign/", installAppClock(initial))
		loads.Wait(t, 2)
		assertRedesignIncomplete(t, ctx)
		if got := evalValue[string](t, ctx, `document.documentElement.lang`); got != "en" {
			t.Errorf("html lang when i18n fails to load = %q, want en", got)
		}
		if stored := redesignStoredReloadAt(t, ctx); stored != strconv.FormatInt(initial.UnixMilli(), 10) {
			t.Errorf("stored reload time when i18n fails = %q, want %d", stored, initial.UnixMilli())
		}
		if got := loads.Load(); got != 2 {
			t.Fatalf("page loads when i18n fails = %d, want 2", got)
		}
	})
}

type redesignShellRequest struct {
	URL       string
	Type      network.ResourceType
	Initiator network.InitiatorType
}

// sentByPage reports whether the document or a navigation of its frame started
// the request. Full Chrome fetches the page icon on its own, initiator "other",
// after load and again after a fragment navigation.
func (r redesignShellRequest) sentByPage() bool {
	return r.Initiator != network.InitiatorTypeOther || r.Type == network.ResourceTypeDocument
}

// redesignShellRequests records each request when it is sent, so a request
// still in flight at a check is already counted.
type redesignShellRequests struct {
	mu      sync.Mutex
	sent    []redesignShellRequest
	pending map[network.RequestID]struct{}
	changed chan struct{}
}

func newRedesignShellRequests() *redesignShellRequests {
	return &redesignShellRequests{
		pending: make(map[network.RequestID]struct{}),
		changed: make(chan struct{}),
	}
}

func (l *redesignShellRequests) handle(ev any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch event := ev.(type) {
	case *network.EventRequestWillBeSent:
		request := redesignShellRequest{URL: event.Request.URL, Type: event.Type}
		if event.Initiator != nil {
			request.Initiator = event.Initiator.Type
		}
		l.sent = append(l.sent, request)
		l.pending[event.RequestID] = struct{}{}
	case *network.EventResponseReceived:
		delete(l.pending, event.RequestID)
	case *network.EventLoadingFailed:
		delete(l.pending, event.RequestID)
	default:
		return
	}
	close(l.changed)
	l.changed = make(chan struct{})
}

func (l *redesignShellRequests) snapshot() []redesignShellRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sent)
}

func (l *redesignShellRequests) waitIdle(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		l.mu.Lock()
		sent, pending, changed := len(l.sent), len(l.pending), l.changed
		l.mu.Unlock()
		if sent > 0 && pending == 0 {
			return
		}
		select {
		case <-changed:
		case <-deadline.C:
			t.Fatalf("page requests did not settle: %d sent, %d pending", sent, pending)
		}
	}
}

func serveRedesignFailingStartup(t *testing.T, blocked string) (string, *redesignShellLoads) {
	t.Helper()
	loads := newRedesignShellLoads()
	base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
		if r.URL.Path == "/redesign/" {
			loads.Inc()
		}
		if r.URL.Path == blocked {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	return base, loads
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
