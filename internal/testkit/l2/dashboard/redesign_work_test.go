package dashboard

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/browser"
)

const redesignWorkCSPHeader = "default-src 'self'; frame-ancestors 'none'"

const redesignWorkCaptureSource = `(() => {
  window.__workConsoleErrors = [];
  window.__workCSPViolations = [];
  window.__workDashboardDone = 0;
  const originalError = console.error.bind(console);
  console.error = (...args) => {
    window.__workConsoleErrors.push(args.map((arg) => {
      if (arg instanceof Error) return arg.name + ": " + arg.message;
      return String(arg);
    }).join(" "));
    originalError(...args);
  };
  document.addEventListener("securitypolicyviolation", (event) => {
    window.__workCSPViolations.push({
      violatedDirective: String(event.violatedDirective || ""),
      blockedURI: String(event.blockedURI || ""),
      sourceFile: String(event.sourceFile || ""),
      lineNumber: Number(event.lineNumber || 0),
    });
  });
  const originalFetch = window.fetch.bind(window);
  window.fetch = (...args) => {
    const target = String(args[0]);
    return originalFetch(...args).then((response) => {
      if (!target.includes("/api/v1/dashboard")) return response;
      return {
        status: response.status,
        ok: response.ok,
        headers: response.headers,
        json: async () => {
          const body = await response.json();
          window.__workDashboardDone += 1;
          return body;
        },
        text: async () => {
          const body = await response.text();
          window.__workDashboardDone += 1;
          return body;
        },
      };
    });
  };
})();`

type redesignWorkCaptureState struct {
	Ready      bool `json:"ready"`
	Errors     []string
	Violations []redesignWorkCSPViolation
}

type redesignWorkCSPViolation struct {
	ViolatedDirective string `json:"violatedDirective"`
	BlockedURI        string `json:"blockedURI"`
	SourceFile        string `json:"sourceFile"`
	LineNumber        int    `json:"lineNumber"`
}

type redesignWorkFixture struct {
	architect *testkit.FakeSession
	task1     int64
	task2     int64
	progress  []int64
	ready     int64
	blocked1  int64
	blocked2  int64
	finished  int64
	task2Unit int64
	webRoot   int64
}

func redesignWorkSetup(t *testing.T) (*testkit.Harness, redesignWorkFixture) {
	t.Helper()
	h := testkit.NewHarness(t)
	h.Start()
	h.Register(pageProject)
	h.Register(pageOtherProject)
	h.Settle()

	architect := h.Session(pageProject, "architect-work")
	engineer := h.Session(pageProject, "engineer-work")
	webArchitect := h.Session(pageOtherProject, "architect-work-web")
	webEngineer := h.Session(pageOtherProject, "engineer-work-web")

	fixture := redesignWorkFixture{architect: architect}
	fixture.task1 = pageCreateItems(t, architect, []map[string]any{
		{"kind": "task", "title": "Work integration task"},
	}).Items[0].ID
	fixture.task2 = pageCreateItems(t, architect, []map[string]any{
		{"kind": "task", "title": "Second work task"},
	}).Items[0].ID

	progressItems := make([]map[string]any, 0, 11)
	for i := 1; i <= 11; i++ {
		progressItems = append(progressItems, map[string]any{
			"kind":   "unit",
			"title":  fmt.Sprintf("Work progress %02d", i),
			"parent": strconv.FormatInt(fixture.task1, 10),
		})
	}
	progressOut := pageCreateItems(t, architect, progressItems)
	fixture.progress = make([]int64, len(progressOut.Items))
	for i, item := range progressOut.Items {
		fixture.progress[i] = item.ID
	}
	pageRecordEvents(t, architect, "dispatched", fixture.progress, map[string]any{"assignee": "engineer-work"})
	pageRecordEvents(t, engineer, "started", fixture.progress, nil)

	fixture.ready = pageCreateItems(t, architect, []map[string]any{
		{"kind": "unit", "title": "Work ready unit", "parent": strconv.FormatInt(fixture.task1, 10)},
	}).Items[0].ID
	pageRecordEvents(t, architect, "dispatched", []int64{fixture.ready}, map[string]any{"assignee": "engineer-work"})

	fixture.blocked1 = pageCreateItems(t, architect, []map[string]any{{
		"kind":   "unit",
		"title":  "Work blocked one",
		"parent": strconv.FormatInt(fixture.task1, 10),
		"depends_on": []map[string]any{{
			"on": strconv.FormatInt(fixture.ready, 10), "until": "landed", "blocks": "start", "reason": "wait for the ready unit",
		}},
	}}).Items[0].ID
	pageRecordEvents(t, architect, "dispatched", []int64{fixture.blocked1}, map[string]any{"assignee": "engineer-work"})

	fixture.blocked2 = pageCreateItems(t, architect, []map[string]any{{
		"kind":   "unit",
		"title":  "Work blocked two",
		"parent": strconv.FormatInt(fixture.task1, 10),
		"depends_on": []map[string]any{{
			"on": strconv.FormatInt(fixture.blocked1, 10), "until": "landed", "blocks": "start", "reason": "wait for the first blocked unit",
		}},
	}}).Items[0].ID
	pageRecordEvents(t, architect, "dispatched", []int64{fixture.blocked2}, map[string]any{"assignee": "engineer-work"})

	fixture.finished = pageCreateItems(t, architect, []map[string]any{
		{"kind": "unit", "title": "Work finished unit", "parent": strconv.FormatInt(fixture.task1, 10)},
	}).Items[0].ID
	pageRecordEvents(t, architect, "completed", []int64{fixture.finished}, nil)

	fixture.task2Unit = pageCreateItems(t, architect, []map[string]any{
		{"kind": "unit", "title": "Second task unit", "parent": strconv.FormatInt(fixture.task2, 10)},
	}).Items[0].ID
	pageRecordEvents(t, architect, "dispatched", []int64{fixture.task2Unit}, map[string]any{"assignee": "engineer-work"})

	fixture.webRoot = pageCreateItems(t, webArchitect, []map[string]any{
		{"kind": "unit", "title": "Web root integration unit"},
	}).Items[0].ID
	pageRecordEvents(t, webArchitect, "dispatched", []int64{fixture.webRoot}, map[string]any{"assignee": "engineer-work-web"})
	pageRecordEvents(t, webEngineer, "started", []int64{fixture.webRoot}, nil)
	h.Settle()
	return h, fixture
}

func redesignWorkCards(project string, id int64) string {
	return fmt.Sprintf("card:%s:%d", project, id)
}

func redesignWorkClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		node.click();
		return true;
	})()`, pageJS(selector))
	if !pageEval[bool](t, ctx, expr) {
		t.Fatalf("redesign work: cannot click %s", selector)
	}
}

func redesignWorkWaitDashboardDone(t *testing.T, ctx context.Context, previous int) {
	t.Helper()
	pageWait(t, ctx, 10*time.Second, "dashboard refresh response",
		fmt.Sprintf(`window.__workDashboardDone > %d`, previous))
	pageNextFrames(t, ctx)
}

func redesignWorkCapture(t *testing.T, ctx context.Context) redesignWorkCaptureState {
	t.Helper()
	return pageEval[redesignWorkCaptureState](t, ctx, `(() => ({
		ready: Array.isArray(window.__workConsoleErrors) && Array.isArray(window.__workCSPViolations) &&
			typeof window.__workDashboardDone === "number",
		errors: Array.isArray(window.__workConsoleErrors) ? window.__workConsoleErrors.slice() : [],
		violations: Array.isArray(window.__workCSPViolations) ? window.__workCSPViolations.slice() : [],
	}))()`)
}

func redesignWorkAssertClean(t *testing.T, ctx context.Context) {
	t.Helper()
	capture := redesignWorkCapture(t, ctx)
	if !capture.Ready {
		t.Fatal("redesign work: console/CSP capture was not initialized")
	}
	if len(capture.Errors) != 0 {
		t.Errorf("redesign work: console errors = %v, want none", capture.Errors)
	}
	if len(capture.Violations) != 0 {
		t.Errorf("redesign work: CSP violations = %+v, want none", capture.Violations)
	}
}

func redesignWorkRequestPaths(log *pageRequestLog) []pageRequest {
	return log.snapshot()
}

func redesignWorkCountRequestPath(log *pageRequestLog, wantPath string) int {
	count := 0
	for _, entry := range log.snapshot() {
		parsed, err := url.Parse(entry.URL)
		if err == nil && parsed.Path == wantPath {
			count++
		}
	}
	return count
}

func redesignWorkAssertReadOnlyRequests(t *testing.T, log *pageRequestLog, base string) map[string]int {
	t.Helper()
	seen := map[string]int{}
	entries := redesignWorkRequestPaths(log)
	if len(entries) == 0 {
		t.Fatal("redesign work: browser recorded no requests")
	}
	allowedAPI := map[string]bool{
		"/api/v1/dashboard":      true,
		"/api/v1/observe/trains": true,
		"/api/v1/observe/report": true,
	}
	for _, entry := range entries {
		if entry.Method != http.MethodGet {
			t.Errorf("redesign work: request %s %s was not GET", entry.Method, entry.URL)
		}
		parsed, err := url.Parse(entry.URL)
		if err != nil {
			t.Errorf("redesign work: parsing request URL %q: %v", entry.URL, err)
			continue
		}
		if strings.HasPrefix(parsed.Path, "/api/v1/") && !allowedAPI[parsed.Path] &&
			!strings.HasPrefix(parsed.Path, "/api/v1/observe/trains/") {
			t.Errorf("redesign work: unexpected API request %s", entry.URL)
		}
		seen[parsed.Path]++
	}
	for _, want := range []string{
		"/redesign/", "/redesign/boot.js", "/redesign/kernel.js", "/redesign/views.js",
		"/redesign/views/work.js", "/redesign/views/units.js", "/redesign/style.css",
		"/api/v1/dashboard",
	} {
		if seen[want] == 0 {
			t.Errorf("redesign work: browser did not request %s; seen=%v (base %s)", want, seen, base)
		}
	}
	return seen
}

func redesignWorkAssertCSP(t *testing.T, base string) {
	t.Helper()
	paths := []string{
		"/redesign/?view=work",
		"/redesign/boot.js",
		"/redesign/app.js",
		"/redesign/kernel.js",
		"/redesign/model.js",
		"/redesign/patch.js",
		"/redesign/views.js",
		"/redesign/views/work.js",
		"/redesign/views/units.js",
		"/redesign/style.css",
		"/shared/tokens.css",
		"/shared/base.css",
		"/shared/components.css",
		"/shared/i18n.js",
		"/shared/locale-zh.js",
		"/shared/time.js",
		"/shared/ui.js",
		"/trains.js",
	}
	for _, path := range paths {
		status, header, body := pageHTTPGet(t, base+path)
		if status != http.StatusOK || len(body) == 0 {
			t.Errorf("redesign work: GET %s = %d bytes %d, want 200 non-empty", path, status, len(body))
		}
		if got := header.Get("Content-Security-Policy"); got != redesignWorkCSPHeader {
			t.Errorf("redesign work: GET %s CSP = %q, want %q", path, got, redesignWorkCSPHeader)
		}
		if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("redesign work: GET %s nosniff = %q", path, got)
		}
	}
	status, header, body := pageHTTPGet(t, base+"/redesign/?view=work")
	if status != http.StatusOK || !bytes.Contains(body, []byte(`id="content"`)) ||
		!bytes.Contains(body, []byte("boot.js")) || bytes.Contains(body, []byte("devflow Replay")) {
		t.Errorf("redesign work: shell body = %d, %s", status, body)
	}
	if header.Get("Content-Security-Policy") != redesignWorkCSPHeader {
		t.Errorf("redesign work: shell CSP = %q", header.Get("Content-Security-Policy"))
	}
}

func redesignWorkAssertLegacyPages(t *testing.T, base string) {
	t.Helper()
	cases := []struct {
		path    string
		markers []string
		forbid  []string
	}{
		{
			path:    "/",
			markers: []string{"<title>devflow Dashboard</title>", `id="units"`, `id="mark-viewed"`, "/app.js"},
			forbid:  []string{"/redesign/kernel.js", "view=work"},
		},
		{
			path:    "/replay/",
			markers: []string{"<title>devflow Replay</title>", `id="replay-selection"`, `id="back-link"`, "/replay/app.js"},
			forbid:  []string{"/redesign/kernel.js", "/redesign/views/work.js"},
		},
	}
	for _, tc := range cases {
		status, header, body := pageHTTPGet(t, base+tc.path)
		if status != http.StatusOK {
			t.Errorf("redesign work: legacy GET %s = %d, want 200", tc.path, status)
		}
		if got := header.Get("Content-Security-Policy"); got != redesignWorkCSPHeader {
			t.Errorf("redesign work: legacy GET %s CSP = %q, want %q", tc.path, got, redesignWorkCSPHeader)
		}
		if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("redesign work: legacy GET %s nosniff = %q", tc.path, got)
		}
		for _, marker := range tc.markers {
			if !bytes.Contains(body, []byte(marker)) {
				t.Errorf("redesign work: legacy GET %s missing %q", tc.path, marker)
			}
		}
		for _, forbidden := range tc.forbid {
			if bytes.Contains(body, []byte(forbidden)) {
				t.Errorf("redesign work: legacy GET %s contains redesign marker %q", tc.path, forbidden)
			}
		}
	}
	for _, path := range []string{"/app.js", "/style.css", "/replay/app.js", "/replay/style.css"} {
		status, _, body := pageHTTPGet(t, base+path)
		if status != http.StatusOK || len(body) == 0 {
			t.Errorf("redesign work: legacy asset %s = %d bytes %d, want 200 non-empty", path, status, len(body))
		}
	}
}

// TestRedesignWorkRealBrowser checks the Work Board and Plan against a real service: data, address, state across refreshes and read-only requests.
func TestRedesignWorkRealBrowser(t *testing.T) {
	h, fixture := redesignWorkSetup(t)
	base := h.URL()
	ledgerBefore := pageShowRaw(t, fixture.architect)

	t.Run("board and plan flow preserves state and address", func(t *testing.T) {
		ctx := browser.New(t, browser.WithManualTimers())
		pageInstallScriptOnNewDocument(t, ctx, redesignWorkCaptureSource)
		requests := pageListenRequests(t, ctx)
		pageNavigate(t, ctx, base+"/redesign/?view=work")
		pageWaitStatus(t, ctx, 10*time.Second, "ok")
		firstProgressCard := fmt.Sprintf("#work .card[data-key=%s]", pageJS(redesignWorkCards(pageProject, fixture.progress[0])))
		pageWait(t, ctx, 10*time.Second, "board Work card", fmt.Sprintf(`Boolean(document.querySelector(%s))`, pageJS(firstProgressCard)))
		pageWait(t, ctx, 10*time.Second, "Board title", `document.querySelector("#work .panel-head h2")?.textContent === "Board"`)
		if got := pageEval[string](t, ctx, `document.querySelector('#views [data-focus-key="nav:work"]')?.getAttribute("aria-current") || ""`); got != "page" {
			t.Errorf("board nav current = %q, want page", got)
		}
		params := pageEval[map[string]string](t, ctx, `Object.fromEntries(new URLSearchParams(window.location.search))`)
		if params["view"] != "work" || params["layout"] != "" {
			t.Errorf("board address params = %v, want view=work without layout", params)
		}
		stages := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#work .board-column")).map((node) => node.dataset.stage || "")`)
		if strings.Join(stages, "|") != "queued|in-progress|in-review|ready|done" {
			t.Errorf("board stages = %v", stages)
		}
		counts := pageEval[map[string]int](t, ctx, `Object.fromEntries(Array.from(document.querySelectorAll("#work .board-column")).map((column) => [column.dataset.stage, column.querySelectorAll(".card").length]))`)
		if counts["queued"] != 4 || counts["in-progress"] != 8 || counts["in-review"] != 0 ||
			counts["ready"] != 0 || counts["done"] != 1 {
			t.Errorf("initial board card counts = %v, want queued 4, in-progress 8, in-review 0, ready 0, done 1", counts)
		}
		if got := strings.TrimSpace(pageText(t, ctx, `#work .board-column[data-stage="queued"] .board-note`)); got != "2 waiting on dependencies" {
			t.Errorf("queued blocked note = %q", got)
		}
		if got := strings.TrimSpace(pageText(t, ctx, `#work .board-column[data-stage="ready"] .empty`)); got != "None" {
			t.Errorf("ready empty text = %q, want None", got)
		}
		if got := strings.TrimSpace(pageText(t, ctx, `#work .board-column[data-stage="in-review"] .empty`)); got != "None" {
			t.Errorf("in-review empty text = %q, want None", got)
		}
		doneCardSelector := fmt.Sprintf(`#work .card[data-key=%s]`, pageJS(redesignWorkCards(pageProject, fixture.finished)))
		if got := strings.TrimSpace(pageText(t, ctx, doneCardSelector+" .card-text")); got != "Work finished unit" {
			t.Errorf("done card title = %q, want Work finished unit", got)
		}
		readyCardSelector := fmt.Sprintf(`#work .card[data-key=%s]`, pageJS(redesignWorkCards(pageProject, fixture.ready)))
		blockedCardSelector := fmt.Sprintf(`#work .card[data-key=%s]`, pageJS(redesignWorkCards(pageProject, fixture.blocked1)))
		pageWait(t, ctx, 10*time.Second, "queued cards", fmt.Sprintf(`Boolean(document.querySelector(%s) && document.querySelector(%s))`, pageJS(readyCardSelector), pageJS(blockedCardSelector)))
		if got := pageEval[bool](t, ctx, fmt.Sprintf(`Boolean(document.querySelector(%s)?.querySelector(".summary-blocked"))`, pageJS(blockedCardSelector))); got {
			t.Error("blocked card carries a blocked-count tag")
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.querySelector(".card-foot .waits-for")?.firstElementChild?.textContent || ""`, pageJS(blockedCardSelector))); got != "after" {
			t.Errorf("blocked card waits-for lead = %q, want after", got)
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.querySelector(".card-session")?.textContent || ""`, pageJS(readyCardSelector))); got != "engineer-work" {
			t.Errorf("ready card session = %q, want engineer-work", got)
		}

		inProgressPager := `#work .board-column[data-stage="in-progress"] .pager-more`
		if got := strings.TrimSpace(pageText(t, ctx, inProgressPager)); !strings.Contains(got, "Show 4 more") || !strings.Contains(got, "4 not shown") || strings.Contains(got, "In progress") {
			t.Errorf("in-progress pager text = %q", got)
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("title") || ""`, pageJS(inProgressPager))); got != "4 In progress" {
			t.Errorf("in-progress pager tooltip = %q, want 4 In progress", got)
		}
		if got := pageEval[int](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.children.length ?? -1`, pageJS(inProgressPager))); got != 3 {
			t.Errorf("in-progress pager children = %d, want the shared icon and two labels", got)
		}
		redesignWorkClick(t, ctx, inProgressPager)
		pageWait(t, ctx, 10*time.Second, "in-progress pager shows all", `document.querySelectorAll('#work .board-column[data-stage="in-progress"] .card').length === 12`)
		if pageEval[bool](t, ctx, `Boolean(document.querySelector('#work .board-column[data-stage="in-progress"] .pager-more'))`) {
			t.Error("in-progress pager remains after showing all cards")
		}
		webCardSelector := fmt.Sprintf(`#work .card[data-key=%s]`, pageJS(redesignWorkCards(pageOtherProject, fixture.webRoot)))
		pageWait(t, ctx, 10*time.Second, "web root card", fmt.Sprintf(`Boolean(document.querySelector(%s))`, pageJS(webCardSelector)))
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.querySelector(".card-session")?.textContent || ""`, pageJS(webCardSelector))); got != "engineer-work-web" {
			t.Errorf("web root card session = %q, want engineer-work-web", got)
		}

		redesignWorkClick(t, ctx, firstProgressCard)
		pageWait(t, ctx, 10*time.Second, "board card expanded", fmt.Sprintf(`(() => {
			const card = document.querySelector(%s);
			return Boolean(card && card.getAttribute("aria-expanded") === "true" &&
				card.querySelector(".card-detail")?.hidden === false &&
				card.querySelector(".card-detail .details"));
		})()`, pageJS(firstProgressCard)))
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.querySelector(".card-detail")?.textContent || ""`, pageJS(firstProgressCard))); !strings.Contains(got, "engineer-work") {
			t.Errorf("expanded card detail = %q, want engineer-work", got)
		}

		beforeRefresh := pageEval[int](t, ctx, `window.__workDashboardDone`)
		h.Clock().Advance(5 * time.Second)
		h.Settle()
		if err := browser.Advance(ctx, 5*time.Second); err != nil {
			t.Fatalf("advancing redesign timers: %v", err)
		}
		redesignWorkWaitDashboardDone(t, ctx, beforeRefresh)
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") || ""`, pageJS(firstProgressCard))); got != "true" {
			t.Errorf("expanded card after refresh = %q, want true", got)
		}
		if pageEval[bool](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.querySelector(".card-detail")?.hidden !== true`, pageJS(firstProgressCard))) != true {
			t.Error("expanded card detail hidden after refresh")
		}
		if got := pageEval[int](t, ctx, `document.querySelectorAll('#work .board-column[data-stage="in-progress"] .card').length`); got != 12 {
			t.Errorf("in-progress card count after refresh = %d, want 12", got)
		}
		if pageEval[bool](t, ctx, `Boolean(document.querySelector('#work .board-column[data-stage="in-progress"] .pager-more'))`) {
			t.Error("pager returned after refresh")
		}
		if got := pageEval[string](t, ctx, `window.location.search`); got != "?view=work" {
			t.Errorf("board address after refresh = %q, want ?view=work", got)
		}

		beforeSwitch := pageEval[int](t, ctx, `window.__workDashboardDone`)
		redesignWorkClick(t, ctx, `#work [data-focus-key="work-mode:plan"]`)
		planParams := pageEval[map[string]string](t, ctx, `Object.fromEntries(new URLSearchParams(window.location.search))`)
		if planParams["view"] != "work" || planParams["layout"] != "plan" {
			t.Errorf("plan address params = %v, want view=work layout=plan", planParams)
		}
		pageWait(t, ctx, 10*time.Second, "Plan layout", `document.querySelector("#work .panel-head h2")?.textContent === "Plan" && Boolean(document.querySelector("#work .plan"))`)
		pageNextFrames(t, ctx)
		if got := pageEval[int](t, ctx, `window.__workDashboardDone`); got != beforeSwitch {
			t.Errorf("layout switch dashboard responses = %d, want %d", got, beforeSwitch)
		}
		task1Group := fmt.Sprintf("plan:task:%s:%d", pageProject, fixture.task1)
		task2Group := fmt.Sprintf("plan:task:%s:%d", pageProject, fixture.task2)
		rootGroup := "plan:task:root"
		task1Selector := fmt.Sprintf("#work .plan-group[data-key=%s]", pageJS(task1Group))
		task2Toggle := fmt.Sprintf("#work [data-focus-key=%s]", pageJS(task2Group))
		rootToggle := fmt.Sprintf("#work [data-focus-key=%s]", pageJS(rootGroup))
		pageWait(t, ctx, 10*time.Second, "task groups rendered", fmt.Sprintf(`Boolean(document.querySelector(%s) && document.querySelector(%s) && document.querySelector(%s))`, pageJS(task1Selector), pageJS(task2Toggle), pageJS(rootToggle)))
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.querySelector(".plan-toggle")?.getAttribute("aria-expanded") || ""`, pageJS(task1Selector))); got != "true" {
			t.Errorf("task1 default expansion = %q, want true", got)
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") || ""`, pageJS(task2Toggle))); got != "false" {
			t.Errorf("task2 initial expansion = %q, want false", got)
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") || ""`, pageJS(rootToggle))); got != "false" {
			t.Errorf("root initial expansion = %q, want false", got)
		}
		columnTitles := pageEval[[]string](t, ctx, fmt.Sprintf(`Array.from(document.querySelectorAll(%s)).map((heading) => Array.from(heading.childNodes).filter((node) => node.nodeType === 3).map((node) => node.textContent).join("").trim())`, pageJS(task1Selector+" .plan-column .plan-head h4")))
		for _, want := range []string{"Moving now", "Ready to start", "Step 1", "Step 2"} {
			found := false
			for _, title := range columnTitles {
				if title == want {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("task1 plan columns = %v, missing %q", columnTitles, want)
			}
		}
		flightColumn := fmt.Sprintf("#work .plan-column[data-key=%s]", pageJS(task1Group+":flight"))
		pageWait(t, ctx, 10*time.Second, "flight column", fmt.Sprintf(`Boolean(document.querySelector(%s))`, pageJS(flightColumn)))
		if got := pageEval[int](t, ctx, fmt.Sprintf(`document.querySelectorAll(%s).length`, pageJS(flightColumn+" .plan-node"))); got != 10 {
			t.Errorf("flight column initial nodes = %d, want 10", got)
		}
		redesignWorkClick(t, ctx, flightColumn+" .pager-more")
		pageWait(t, ctx, 10*time.Second, "flight column pager shows all", fmt.Sprintf(`document.querySelectorAll(%s).length === 11`, pageJS(flightColumn+" .plan-node")))

		redesignWorkClick(t, ctx, task2Toggle)
		pageWait(t, ctx, 10*time.Second, "task2 opened", fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") === "true" && Boolean(document.querySelector(%s))`, pageJS(task2Toggle), pageJS(fmt.Sprintf(`.plan-node[data-unit=%s]`, pageJS(fmt.Sprintf("%s:%d", pageProject, fixture.task2Unit))))))
		redesignWorkClick(t, ctx, rootToggle)
		pageWait(t, ctx, 10*time.Second, "root opened", fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") === "true" && Boolean(document.querySelector(%s))`, pageJS(rootToggle), pageJS(fmt.Sprintf(`.plan-node[data-unit=%s]`, pageJS(fmt.Sprintf("%s:%d", pageOtherProject, fixture.webRoot))))))

		readyNode := fmt.Sprintf(`.plan-node[data-unit=%s]`, pageJS(fmt.Sprintf("%s:%d", pageProject, fixture.ready)))
		redesignWorkClick(t, ctx, readyNode)
		pageWait(t, ctx, 10*time.Second, "plan node selected", fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-pressed") === "true" && Boolean(document.querySelector("#work .plan-selected"))`, pageJS(readyNode)))
		if got := strings.TrimSpace(pageText(t, ctx, "#work .plan-selected-title")); got != "Work ready unit" {
			t.Errorf("selected detail title = %q, want Work ready unit", got)
		}
		if got := pageText(t, ctx, "#work .plan-selected"); !strings.Contains(got, "engineer-work") {
			t.Errorf("selected detail = %q, want engineer-work", got)
		}

		beforePlanRefresh := pageEval[int](t, ctx, `window.__workDashboardDone`)
		h.Clock().Advance(5 * time.Second)
		h.Settle()
		if err := browser.Advance(ctx, 5*time.Second); err != nil {
			t.Fatalf("advancing redesign timers in Plan: %v", err)
		}
		redesignWorkWaitDashboardDone(t, ctx, beforePlanRefresh)
		if got := pageEval[int](t, ctx, fmt.Sprintf(`document.querySelectorAll(%s).length`, pageJS(flightColumn+" .plan-node"))); got != 11 {
			t.Errorf("flight column nodes after Plan refresh = %d, want 11", got)
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") || ""`, pageJS(task2Toggle))); got != "true" {
			t.Errorf("task2 expansion after refresh = %q, want true", got)
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") || ""`, pageJS(rootToggle))); got != "true" {
			t.Errorf("root expansion after refresh = %q, want true", got)
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-pressed") || ""`, pageJS(readyNode))); got != "true" {
			t.Errorf("selected node after refresh = %q, want true", got)
		}
		if got := strings.TrimSpace(pageText(t, ctx, "#work .plan-selected-title")); got != "Work ready unit" {
			t.Errorf("selected title after refresh = %q, want Work ready unit", got)
		}
		planSearch := pageEval[string](t, ctx, `window.location.search`)
		if planSearch != "?view=work&layout=plan" {
			t.Errorf("plan address = %q, want ?view=work&layout=plan", planSearch)
		}

		redesignWorkClick(t, ctx, `#work [data-focus-key="work-mode:board"]`)
		pageWait(t, ctx, 10*time.Second, "Board restored", `document.querySelector("#work .panel-head h2")?.textContent === "Board" && Boolean(document.querySelector("#work .board"))`)
		pageNextFrames(t, ctx)
		boardParams := pageEval[map[string]string](t, ctx, `Object.fromEntries(new URLSearchParams(window.location.search))`)
		if boardParams["view"] != "work" || boardParams["layout"] != "" {
			t.Errorf("board params after switch back = %v, want view=work without layout", boardParams)
		}
		if got := pageEval[int](t, ctx, `document.querySelectorAll('#work .board-column[data-stage="in-progress"] .card').length`); got != 12 {
			t.Errorf("board paged cards after returning = %d, want 12", got)
		}
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") || ""`, pageJS(firstProgressCard))); got != "true" {
			t.Errorf("board expanded card after returning = %q, want true", got)
		}
		if got := pageEval[bool](t, ctx, `(() => { window.history.back(); return true; })()`); !got {
			t.Fatal("triggering browser history back")
		}
		pageWait(t, ctx, 10*time.Second, "Plan restored from history", `window.location.search === "?view=work&layout=plan" && document.querySelector("#work .panel-head h2")?.textContent === "Plan" && Boolean(document.querySelector("#work .plan-selected"))`)
		if got := pageEval[string](t, ctx, fmt.Sprintf(`document.querySelector(%s)?.getAttribute("aria-expanded") || ""`, pageJS(task2Toggle))); got != "true" {
			t.Errorf("task2 expansion after history restore = %q, want true", got)
		}
		redesignWorkAssertClean(t, ctx)
		redesignWorkAssertReadOnlyRequests(t, requests, base)
	})

	t.Run("direct plan entry resources and legacy pages", func(t *testing.T) {
		ctx := browser.New(t, browser.WithManualTimers())
		pageInstallScriptOnNewDocument(t, ctx, redesignWorkCaptureSource)
		requests := pageListenRequests(t, ctx)
		pageNavigate(t, ctx, base+"/redesign/?view=work&layout=plan")
		pageWaitStatus(t, ctx, 10*time.Second, "ok")
		pageWait(t, ctx, 10*time.Second, "direct Plan entry", `window.location.search === "?view=work&layout=plan" && document.querySelector("#work .panel-head h2")?.textContent === "Plan" && Boolean(document.querySelector("#work .plan-group .plan-toggle[aria-expanded='true']"))`)
		params := pageEval[map[string]string](t, ctx, `Object.fromEntries(new URLSearchParams(window.location.search))`)
		if params["view"] != "work" || params["layout"] != "plan" {
			t.Errorf("direct Plan address params = %v", params)
		}
		if got := pageEval[string](t, ctx, `document.querySelector('#views [data-focus-key="nav:work"]')?.getAttribute("aria-current") || ""`); got != "page" {
			t.Errorf("direct Plan nav current = %q, want page", got)
		}
		task1Group := fmt.Sprintf("plan:task:%s:%d", pageProject, fixture.task1)
		pageWait(t, ctx, 10*time.Second, "direct Plan default group", fmt.Sprintf(`document.querySelector(%s)?.querySelector(".plan-toggle")?.getAttribute("aria-expanded") === "true"`, pageJS(fmt.Sprintf("#work .plan-group[data-key=%s]", pageJS(task1Group)))))
		if pageEval[bool](t, ctx, `Boolean(document.querySelector("#work .plan-selected"))`) {
			t.Error("direct Plan entry has an unexpected selection")
		}
		pageNextFrames(t, ctx)
		redesignWorkAssertClean(t, ctx)
		redesignWorkAssertReadOnlyRequests(t, requests, base)
		if got := redesignWorkCountRequestPath(requests, "/redesign/views/work.js"); got < 1 {
			t.Errorf("work view resource requests = %d, want at least 1", got)
		}
		if got := redesignWorkCountRequestPath(requests, "/redesign/views/units.js"); got < 1 {
			t.Errorf("units view resource requests = %d, want at least 1", got)
		}
		redesignWorkAssertCSP(t, base)
		redesignWorkAssertLegacyPages(t, base)
	})

	t.Run("legacy pages still render in browser", func(t *testing.T) {
		ctx := browser.New(t, browser.WithManualTimers())
		pageInstallScriptOnNewDocument(t, ctx, redesignWorkCaptureSource)
		requests := pageListenRequests(t, ctx)
		pageNavigate(t, ctx, base+"/")
		pageWait(t, ctx, 10*time.Second, "legacy dashboard rendered",
			`document.getElementById("status")?.dataset.state === "ok" && Boolean(document.getElementById("units") && document.getElementById("mark-viewed"))`)
		if pageEval[bool](t, ctx, `Boolean(document.querySelector('script[src*="/redesign/"]')) || Boolean(document.getElementById("work"))`) {
			t.Error("legacy dashboard loaded redesign assets or work view")
		}
		pageNextFrames(t, ctx)
		redesignWorkAssertClean(t, ctx)

		pageNavigate(t, ctx, base+"/replay/")
		pageWait(t, ctx, 10*time.Second, "legacy replay rendered",
			`Boolean(document.getElementById("replay-selection") && document.getElementById("back-link"))`)
		if pageEval[bool](t, ctx, `Boolean(document.querySelector('script[src*="/redesign/"]')) || Boolean(document.getElementById("work"))`) {
			t.Error("legacy replay loaded redesign assets or work view")
		}
		pageNextFrames(t, ctx)
		redesignWorkAssertClean(t, ctx)
		for _, entry := range requests.snapshot() {
			if entry.Method != http.MethodGet {
				t.Errorf("legacy page request %s %s was not GET", entry.Method, entry.URL)
			}
		}
	})

	t.Run("done column leaves out a unit that ended eight days ago", func(t *testing.T) {
		dh := testkit.NewHarness(t)
		dh.Start()
		dh.Register(pageProject)
		dh.Settle()
		architect := dh.Session(pageProject, "architect-done-window")
		task := pageCreateItems(t, architect, []map[string]any{
			{"kind": "task", "title": "Done window task"},
		}).Items[0].ID
		units := pageCreateItems(t, architect, []map[string]any{
			{"kind": "unit", "title": "Ended eight days ago", "parent": strconv.FormatInt(task, 10)},
			{"kind": "unit", "title": "Ended yesterday", "parent": strconv.FormatInt(task, 10)},
		}).Items
		old, recent := units[0].ID, units[1].ID
		pageRecordEvents(t, architect, "completed", []int64{old}, nil)
		dataAdvance(t, dh, 7*24*time.Hour)
		pageRecordEvents(t, architect, "completed", []int64{recent}, nil)
		dataAdvance(t, dh, 24*time.Hour)

		ctx := browser.New(t, browser.WithManualTimers())
		pageInstallScriptOnNewDocument(t, ctx, redesignWorkCaptureSource)
		pageNavigate(t, ctx, dh.URL()+"/redesign/?view=work")
		pageWaitStatus(t, ctx, 10*time.Second, "ok")
		recentCard := fmt.Sprintf(`#work .board-column[data-stage="done"] .card[data-key=%s]`, pageJS(redesignWorkCards(pageProject, recent)))
		pageWait(t, ctx, 10*time.Second, "recent done card", fmt.Sprintf(`Boolean(document.querySelector(%s))`, pageJS(recentCard)))
		done := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll('#work .board-column[data-stage="done"] .card')).map((node) => node.dataset.unit || "")`)
		want := fmt.Sprintf("%s:%d", pageProject, recent)
		if len(done) != 1 || done[0] != want {
			t.Errorf("done column units = %v, want only %s; the unit that ended eight days ago must be left out", done, want)
		}
		if got := strings.TrimSpace(pageText(t, ctx, `#work .board-column[data-stage="done"] .board-head .count`)); got != "1" {
			t.Errorf("done column count = %q, want 1", got)
		}
		summary := pageEval[map[string]string](t, ctx, fmt.Sprintf(`(() => {
			const card = document.querySelector(%s);
			return {
				status: card?.querySelector(".card-meta .pill")?.textContent || "",
				time: card?.querySelector(".card-meta .card-time")?.textContent || "",
				task: card?.querySelector(".card-meta .card-task")?.textContent || "",
				role: card?.getAttribute("role") || "",
			};
		})()`, pageJS(recentCard)))
		wantSummary := map[string]string{
			"status": "Completed",
			"time":   "1d ago",
			"task":   fmt.Sprintf("task task %d", task),
			"role":   "",
		}
		for key, value := range wantSummary {
			if summary[key] != value {
				t.Errorf("done card %s = %q, want %q", key, summary[key], value)
			}
		}
		redesignWorkAssertClean(t, ctx)
	})

	ledgerAfter := pageShowRaw(t, fixture.architect)
	if !bytes.Equal(ledgerBefore, ledgerAfter) {
		t.Errorf("ledger.show changed after Work page interactions\nbefore: %s\nafter: %s", ledgerBefore, ledgerAfter)
	}
}
