package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type replayPageView struct {
	StatusState    string            `json:"statusState"`
	StatusText     string            `json:"statusText"`
	Path           string            `json:"path"`
	Search         string            `json:"search"`
	Project        string            `json:"project"`
	ProjectOptions []string          `json:"projectOptions"`
	From           string            `json:"from"`
	To             string            `json:"to"`
	BackHref       string            `json:"backHref"`
	PlayState      string            `json:"playState"`
	PlayText       string            `json:"playText"`
	CurrentTime    string            `json:"currentTime"`
	TimelineMin    string            `json:"timelineMin"`
	TimelineMax    string            `json:"timelineMax"`
	TimelineValue  string            `json:"timelineValue"`
	Speed          string            `json:"speed"`
	SessionFilter  string            `json:"sessionFilter"`
	SessionOptions []string          `json:"sessionOptions"`
	Counts         map[string]string `json:"counts"`
}

type replayPageEntryView struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	At         string `json:"at"`
	Session    string `json:"session"`
	Action     string `json:"action"`
	Part       string `json:"part"`
	Text       string `json:"text"`
	Causes     string `json:"causes"`
	Backfilled bool   `json:"backfilled"`
}

type replayPageElementView struct {
	Kind   string `json:"kind"`
	Level  string `json:"level"`
	WaitID string `json:"waitId"`
	Start  string `json:"start"`
	End    string `json:"end"`
	Day    string `json:"day"`
	Text   string `json:"text"`
}

type replayPageSessionView struct {
	Session  string                  `json:"session"`
	Elements []replayPageElementView `json:"elements"`
}

type replayPageDetailView struct {
	Name       string            `json:"name"`
	At         string            `json:"at"`
	Text       string            `json:"text"`
	Fields     map[string]string `json:"fields"`
	ResultAttr string            `json:"resultAttr"`
}

const replayPageInspectScript = `(() => {
  const text = (selector) => {
    const node = document.querySelector(selector);
    return node ? (node.textContent || "") : "";
  };
  const attr = (selector, name) => {
    const node = document.querySelector(selector);
    return node ? (node.getAttribute(name) || "") : "";
  };
  const value = (selector) => {
    const node = document.querySelector(selector);
    return node && typeof node.value === "string" ? node.value : "";
  };
  const selectValues = (selector) => Array.from(document.querySelectorAll(selector + " option")).map((option) => option.value);
  return {
    statusState: attr("#status", "data-state"),
    statusText: text("#status"),
    path: window.location.pathname,
    search: window.location.search,
    project: value("#replay-project"),
    projectOptions: selectValues("#replay-project"),
    from: value("#replay-from"),
    to: value("#replay-to"),
    backHref: attr("#back-link", "href"),
    playState: attr("#replay-play", "data-state"),
    playText: text("#replay-play"),
    currentTime: attr("#replay-current-time", "data-time"),
    timelineMin: attr("#replay-timeline", "min"),
    timelineMax: attr("#replay-timeline", "max"),
    timelineValue: value("#replay-timeline"),
    speed: value("#replay-speed"),
    sessionFilter: value("#replay-session-filter"),
    sessionOptions: selectValues("#replay-session-filter"),
    counts: {
      "in-progress": text('#replay-counts [data-count="in-progress"] .count-value'),
      review: text('#replay-counts [data-count="review"] .count-value'),
      approved: text('#replay-counts [data-count="approved"] .count-value'),
    },
  };
})()`

const replayPageEntriesScript = `Array.from(document.querySelectorAll("#replay-events article.replay-entry")).map((article) => {
  const fields = {};
  for (const node of article.querySelectorAll("[data-field]")) {
    fields[node.dataset.field] = node.textContent || "";
  }
  const part = article.querySelector("[data-part]");
  return {
    kind: article.dataset.kind || "",
    id: article.dataset.id || "",
    at: article.dataset.at || "",
    session: fields.session || "",
    action: fields.action || "",
    part: part ? part.dataset.part || "" : "",
    text: article.textContent || "",
    causes: fields.causes || "",
    backfilled: Boolean(article.querySelector('[data-backfilled="true"]')),
  };
})`

const replayPageSessionsScript = `Array.from(document.querySelectorAll("#replay-sessions article.replay-session")).map((row) => ({
  session: row.dataset.session || "",
  elements: Array.from(row.querySelectorAll("[data-kind]")).map((node) => ({
    kind: node.dataset.kind || "",
    level: node.dataset.level || "",
    waitId: node.dataset.waitId || "",
    start: node.dataset.start || "",
    end: node.dataset.end || "",
    day: node.dataset.day || "",
    text: node.textContent || "",
  })),
}))`

const replayPageDetailsScript = `Array.from(document.querySelectorAll("#replay-details [data-record-name]")).map((node) => {
  const fields = {};
  for (const field of node.querySelectorAll("[data-field]")) {
    fields[field.dataset.field] = field.textContent || "";
  }
  const result = node.querySelector('[data-field="result"]');
  return {
    name: node.dataset.recordName || "",
    at: node.dataset.at || "",
    text: node.textContent || "",
    fields: fields,
    resultAttr: result ? (result.dataset.result || "") : "",
  };
})`

func replayPageSample(t *testing.T, name string) map[string]any {
	t.Helper()
	return replayStateSample(t, name)
}

func replayPageEchoRange(t *testing.T, base map[string]any, req appRequest) map[string]any {
	t.Helper()
	doc := replayPageCopy(t, base)
	from := req.query.Get("from")
	to := req.query.Get("to")
	if from != "" {
		doc["from"] = from
	}
	if to != "" {
		doc["to"] = to
	}
	return doc
}

func replayPageCopy(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshaling replay sample: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshaling replay sample: %v", err)
	}
	return out
}

func replayPageReplyJSON(t *testing.T, req appRequest, status int, doc any) {
	t.Helper()
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshaling replay response: %v", err)
	}
	replyApp(t, req, status, "application/json", body)
}

func replayPageOpen(t *testing.T, api *scriptedAPI, location string) (context.Context, string) {
	t.Helper()
	return openAppPage(t, api, location)
}

func replayPageNextRequest(t *testing.T, api *scriptedAPI, path string) appRequest {
	t.Helper()
	req := waitAppRequest(t, api)
	if req.method != http.MethodGet {
		t.Errorf("request method = %q, want GET", req.method)
	}
	if req.path != path {
		t.Errorf("request path = %q, want %q", req.path, path)
	}
	return req
}

func replayPageInspect(t *testing.T, ctx context.Context) replayPageView {
	t.Helper()
	return evalValue[replayPageView](t, ctx, replayPageInspectScript)
}

func replayPageEntries(t *testing.T, ctx context.Context) []replayPageEntryView {
	t.Helper()
	return evalValue[[]replayPageEntryView](t, ctx, replayPageEntriesScript)
}

func replayPageSessions(t *testing.T, ctx context.Context) []replayPageSessionView {
	t.Helper()
	return evalValue[[]replayPageSessionView](t, ctx, replayPageSessionsScript)
}

func replayPageDetails(t *testing.T, ctx context.Context) []replayPageDetailView {
	t.Helper()
	return evalValue[[]replayPageDetailView](t, ctx, replayPageDetailsScript)
}

func replayPageClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		node.click();
		return true;
	})()`, jsLiteral(selector))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("replay page: click target %s not found", selector)
	}
}

func replayPageSetValue(t *testing.T, ctx context.Context, selector, value string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		node.value = %s;
		node.dispatchEvent(new Event("change", { bubbles: true }));
		return true;
	})()`, jsLiteral(selector), jsLiteral(value))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("replay page: cannot set %s to %q", selector, value)
	}
}

func replayPageSetRange(t *testing.T, ctx context.Context, from, to string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const fromNode = document.getElementById("replay-from");
		const toNode = document.getElementById("replay-to");
		if (!fromNode || !toNode) return false;
		fromNode.value = %s;
		toNode.value = %s;
		fromNode.dispatchEvent(new Event("change", { bubbles: true }));
		return true;
	})()`, jsLiteral(from), jsLiteral(to))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("replay page: cannot set range to %q..%q", from, to)
	}
}

func replayPageSeek(t *testing.T, ctx context.Context, offsetMs int64) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.getElementById("replay-timeline");
		if (!node) return false;
		node.value = %s;
		node.dispatchEvent(new Event("input", { bubbles: true }));
		return true;
	})()`, jsLiteral(fmt.Sprintf("%d", offsetMs)))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatal("replay page: cannot seek timeline")
	}
}

func replayPageWait(t *testing.T, ctx context.Context, expr string) {
	t.Helper()
	waitAppCondition(t, ctx, expr)
}

func replayPageCurrentTime(t *testing.T, ctx context.Context) string {
	t.Helper()
	return evalValue[string](t, ctx, `(() => {
		const node = document.getElementById("replay-current-time");
		return node ? (node.getAttribute("data-time") || "") : "";
	})()`)
}

func replayPageSearchValue(t *testing.T, rawURL string) url.Values {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse URL %q: %v", rawURL, err)
	}
	return parsed.Query()
}

// TestReplayPageStatesAndFixedText checks the empty, unknown, invalid and
// stale states, their fixed English text, selectors, back link and that the
// page does not play in any of them.
func TestReplayPageStatesAndFixedText(t *testing.T) {
	t.Parallel()

	t.Run("no project", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := replayPageOpen(t, api, "/replay/")
		req := replayPageNextRequest(t, api, "/api/v1/replay")
		if req.rawQuery != "" {
			t.Errorf("no-project request query = %q, want empty", req.rawQuery)
		}
		replayPageReplyJSON(t, req, http.StatusBadRequest, replayPageSample(t, "state-missing-project"))
		waitAppState(t, ctx, "no-project")

		view := replayPageInspect(t, ctx)
		if view.StatusText != "Choose a project" {
			t.Errorf("no-project status text = %q, want Choose a project", view.StatusText)
		}
		wantOptions := []string{"", "example/app", "example/lib"}
		if !slices.Equal(view.ProjectOptions, wantOptions) {
			t.Errorf("project options = %v, want %v", view.ProjectOptions, wantOptions)
		}
		if view.Project != "" {
			t.Errorf("project selection = %q, want empty", view.Project)
		}
		if view.BackHref != "/" {
			t.Errorf("back link = %q, want /", view.BackHref)
		}
		if view.From != "" || view.To != "" {
			t.Errorf("time inputs = %q, %q, want empty", view.From, view.To)
		}
		if view.PlayState != "paused" || view.PlayText != "Play" {
			t.Errorf("play button = %q/%q, want paused/Play", view.PlayState, view.PlayText)
		}
		if view.CurrentTime != "" {
			t.Errorf("current time = %q, want empty", view.CurrentTime)
		}
		replayPageClick(t, ctx, "#replay-play")
		advanceApp(t, ctx, 5*time.Second)
		if got := replayPageCurrentTime(t, ctx); got != "" {
			t.Errorf("current time after play and advance = %q, want unchanged empty", got)
		}
	})

	t.Run("no projects", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := replayPageOpen(t, api, "/replay/")
		req := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageReplyJSON(t, req, http.StatusBadRequest, replayPageSample(t, "state-no-projects"))
		waitAppState(t, ctx, "no-projects")

		view := replayPageInspect(t, ctx)
		if view.StatusText != "No projects registered" {
			t.Errorf("no-projects status text = %q, want No projects registered", view.StatusText)
		}
		wantOptions := []string{""}
		if !slices.Equal(view.ProjectOptions, wantOptions) {
			t.Errorf("project options = %v, want %v", view.ProjectOptions, wantOptions)
		}
		if view.BackHref != "/" {
			t.Errorf("back link = %q, want /", view.BackHref)
		}
		if view.PlayState != "paused" || view.CurrentTime != "" {
			t.Errorf("play state/time = %q/%q, want paused and empty", view.PlayState, view.CurrentTime)
		}
	})

	t.Run("unknown project", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fmissing")
		req := replayPageNextRequest(t, api, "/api/v1/replay")
		if got := req.query.Get("project"); got != "example/missing" {
			t.Errorf("requested project = %q, want example/missing", got)
		}
		replayPageReplyJSON(t, req, http.StatusNotFound, replayPageSample(t, "state-unknown-project"))
		waitAppState(t, ctx, "unknown-project")

		view := replayPageInspect(t, ctx)
		wantText := "Project example/missing is not registered"
		if view.StatusText != wantText {
			t.Errorf("unknown-project status text = %q, want %q", view.StatusText, wantText)
		}
		wantOptions := []string{"", "example/app", "example/lib"}
		if !slices.Equal(view.ProjectOptions, wantOptions) {
			t.Errorf("project options = %v, want %v", view.ProjectOptions, wantOptions)
		}
		if view.Project != "" {
			t.Errorf("project selection = %q, want placeholder", view.Project)
		}
		if view.BackHref != "/?project=example%2Fmissing" {
			t.Errorf("back link = %q, want /?project=example%%2Fmissing", view.BackHref)
		}
		if view.PlayState != "paused" || view.CurrentTime != "" {
			t.Errorf("play state/time = %q/%q, want paused and empty", view.PlayState, view.CurrentTime)
		}
	})

	t.Run("invalid range", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		from := "2026-11-01T00:00:00Z"
		to := "2026-12-17T00:00:00Z"
		location := "/replay/?project=example%2Fapp&from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
		ctx, _ := replayPageOpen(t, api, location)
		req := replayPageNextRequest(t, api, "/api/v1/replay")
		if req.query.Get("project") != "example/app" || req.query.Get("from") != from || req.query.Get("to") != to {
			t.Errorf("invalid request query = %v, want project/from/to preserved", req.query)
		}
		replayPageReplyJSON(t, req, http.StatusBadRequest, replayPageSample(t, "state-invalid-range"))
		waitAppState(t, ctx, "invalid")

		view := replayPageInspect(t, ctx)
		wantText := "from and to must be at most 31 days apart"
		if view.StatusText != wantText {
			t.Errorf("invalid status text = %q, want %q", view.StatusText, wantText)
		}
		if view.Project != "example/app" {
			t.Errorf("project selection = %q, want example/app", view.Project)
		}
		if view.From != from || view.To != to {
			t.Errorf("time inputs = %q, %q, want %q, %q", view.From, view.To, from, to)
		}
		if view.BackHref != "/?project=example%2Fapp" {
			t.Errorf("back link = %q, want /?project=example%%2Fapp", view.BackHref)
		}
		if view.PlayState != "paused" || view.CurrentTime != "" {
			t.Errorf("play state/time = %q/%q, want paused and empty", view.PlayState, view.CurrentTime)
		}
		replayPageClick(t, ctx, "#replay-play")
		advanceApp(t, ctx, 5*time.Second)
		if got := replayPageCurrentTime(t, ctx); got != "" {
			t.Errorf("current time after play and advance = %q, want unchanged empty", got)
		}
	})

	t.Run("stale", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp")
		req := replayPageNextRequest(t, api, "/api/v1/replay")
		abortApp(t, api, req)
		waitAppState(t, ctx, "stale")

		view := replayPageInspect(t, ctx)
		if view.StatusText != "Cannot reach the service" {
			t.Errorf("stale status text = %q, want Cannot reach the service", view.StatusText)
		}
		if view.Project != "" {
			t.Errorf("project selection = %q, want placeholder", view.Project)
		}
		if view.BackHref != "/?project=example%2Fapp" {
			t.Errorf("back link = %q, want /?project=example%%2Fapp", view.BackHref)
		}
		if view.PlayState != "paused" || view.CurrentTime != "" {
			t.Errorf("play state/time = %q/%q, want paused and empty", view.PlayState, view.CurrentTime)
		}
	})
}

// TestReplayPageSelectionAndRefresh checks that changing project, time inputs
// and quick ranges rewrites the URL with history.replaceState, refetches, and
// survives a refresh.
func TestReplayPageSelectionAndRefresh(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	baseSample := replayPageSample(t, "timeline-playback")
	baseSample["projects"] = []any{"example/app", "example/lib"}

	ctx, base := replayPageOpen(t, api, "/replay/?project=example%2Fapp")
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	if first.query.Get("project") != "example/app" || first.query.Get("from") != "" || first.query.Get("to") != "" {
		t.Errorf("initial query = %v, want project only", first.query)
	}
	replayPageReplyJSON(t, first, http.StatusOK, baseSample)
	waitAppState(t, ctx, "ok")

	view := replayPageInspect(t, ctx)
	if view.Search != "?project=example%2Fapp" {
		t.Errorf("search after load = %q, want ?project=example%%2Fapp", view.Search)
	}
	if view.From != "2026-12-17T02:00:00.000Z" || view.To != "2026-12-17T10:00:00.000Z" {
		t.Errorf("default time inputs = %q, %q, want model from/to", view.From, view.To)
	}
	if view.PlayState != "paused" {
		t.Errorf("play state after load = %q, want paused", view.PlayState)
	}
	before := replayPageCurrentTime(t, ctx)
	advanceApp(t, ctx, 3*time.Second)
	if got := replayPageCurrentTime(t, ctx); got != before {
		t.Errorf("current time changed without play: %q -> %q", before, got)
	}

	replayPageSetValue(t, ctx, "#replay-project", "example/lib")
	projectChange := replayPageNextRequest(t, api, "/api/v1/replay")
	if projectChange.query.Get("project") != "example/lib" ||
		projectChange.query.Get("from") != "" || projectChange.query.Get("to") != "" {
		t.Errorf("project change query = %v, want project example/lib without unselected times", projectChange.query)
	}
	if got := replayPageInspect(t, ctx).Search; got != "?project=example%2Flib" {
		t.Errorf("search after project change = %q, want ?project=example%%2Flib", got)
	}
	replayPageReplyJSON(t, projectChange, http.StatusOK, baseSample)
	waitAppState(t, ctx, "ok")

	replayPageClick(t, ctx, `[data-range="7d"]`)
	rangeReq := replayPageNextRequest(t, api, "/api/v1/replay")
	wantFrom := "2026-12-10T10:00:00.000Z"
	wantTo := "2026-12-17T10:00:00.000Z"
	if rangeReq.query.Get("project") != "example/lib" ||
		rangeReq.query.Get("from") != wantFrom || rangeReq.query.Get("to") != wantTo {
		t.Errorf("quick range query = %v, want project example/lib from %s to %s", rangeReq.query, wantFrom, wantTo)
	}
	view = replayPageInspect(t, ctx)
	searchValues := replayPageSearchValue(t, "http://example.invalid"+view.Search)
	if searchValues.Get("project") != "example/lib" ||
		searchValues.Get("from") != wantFrom || searchValues.Get("to") != wantTo {
		t.Errorf("search after quick range = %q", view.Search)
	}
	if view.From != wantFrom || view.To != wantTo {
		t.Errorf("time inputs after quick range = %q, %q, want %q, %q", view.From, view.To, wantFrom, wantTo)
	}
	replayPageReplyJSON(t, rangeReq, http.StatusOK, replayPageEchoRange(t, baseSample, rangeReq))
	waitAppState(t, ctx, "ok")

	currentSearch := replayPageInspect(t, ctx).Search
	replayPageNavigate(t, ctx, base+"/replay/"+currentSearch)
	refresh := replayPageNextRequest(t, api, "/api/v1/replay")
	if refresh.query.Get("project") != "example/lib" ||
		refresh.query.Get("from") != wantFrom || refresh.query.Get("to") != wantTo {
		t.Errorf("refresh query = %v, want project example/lib from %s to %s", refresh.query, wantFrom, wantTo)
	}
	replayPageReplyJSON(t, refresh, http.StatusOK, replayPageEchoRange(t, baseSample, refresh))
	waitAppState(t, ctx, "ok")

	view = replayPageInspect(t, ctx)
	if view.Project != "example/lib" {
		t.Errorf("project selection after refresh = %q, want example/lib", view.Project)
	}
	if view.From != wantFrom || view.To != wantTo {
		t.Errorf("time inputs after refresh = %q, %q, want %q, %q", view.From, view.To, wantFrom, wantTo)
	}
	if view.Search != currentSearch {
		t.Errorf("search after refresh = %q, want %q", view.Search, currentSearch)
	}
	if view.BackHref != "/?project=example%2Flib" {
		t.Errorf("back link after refresh = %q, want /?project=example%%2Flib", view.BackHref)
	}

	manualFrom := "2026-12-17T03:00:00Z"
	manualTo := "2026-12-17T04:00:00Z"
	replayPageSetRange(t, ctx, manualFrom, manualTo)
	manualReq := replayPageNextRequest(t, api, "/api/v1/replay")
	if manualReq.query.Get("project") != "example/lib" ||
		manualReq.query.Get("from") != manualFrom || manualReq.query.Get("to") != manualTo {
		t.Errorf("manual range query = %v, want %s..%s", manualReq.query, manualFrom, manualTo)
	}
	manualView := replayPageInspect(t, ctx)
	manualSearch := replayPageSearchValue(t, "http://example.invalid"+manualView.Search)
	if manualSearch.Get("from") != manualFrom || manualSearch.Get("to") != manualTo {
		t.Errorf("search after manual range = %q, want %q..%q", manualView.Search, manualFrom, manualTo)
	}
	replayPageReplyJSON(t, manualReq, http.StatusOK, replayPageEchoRange(t, baseSample, manualReq))
	waitAppState(t, ctx, "ok")
}

// TestReplayPageProjectNameCaseInsensitive checks that the project selector
// matches registered names case-insensitively and uses the canonical name for
// the address, back link and later selections.
func TestReplayPageProjectNameCaseInsensitive(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		location   string
		registered string
	}{
		{"uppercase request canonical lower", "/replay/?project=EXAMPLE%2FAPP", "example/app"},
		{"lowercase request canonical mixed", "/replay/?project=example%2fapp", "Example/App"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := newScriptedAPI()
			sample := replayPageSample(t, "timeline-playback")
			sample["projects"] = []any{tc.registered}
			ctx, _ := replayPageOpen(t, api, tc.location)
			first := replayPageNextRequest(t, api, "/api/v1/replay")
			replayPageReplyJSON(t, first, http.StatusOK, sample)
			waitAppState(t, ctx, "ok")

			view := replayPageInspect(t, ctx)
			if view.Project != tc.registered {
				t.Errorf("project selection = %q, want canonical %q", view.Project, tc.registered)
			}
			wantOptions := []string{"", tc.registered}
			if !slices.Equal(view.ProjectOptions, wantOptions) {
				t.Errorf("project options = %v, want %v", view.ProjectOptions, wantOptions)
			}
			wantBack := "/?project=" + url.QueryEscape(tc.registered)
			if view.BackHref != wantBack {
				t.Errorf("back link = %q, want %q", view.BackHref, wantBack)
			}
			search := replayPageSearchValue(t, "http://example.invalid"+view.Search)
			if search.Get("project") != tc.registered {
				t.Errorf("address project = %q, want canonical %q (search %q)", search.Get("project"), tc.registered, view.Search)
			}

			replayPageClick(t, ctx, `[data-range="7d"]`)
			rangeReq := replayPageNextRequest(t, api, "/api/v1/replay")
			if rangeReq.query.Get("project") != tc.registered {
				t.Errorf("quick range request project = %q, want canonical %q", rangeReq.query.Get("project"), tc.registered)
			}
			rangeSearch := replayPageSearchValue(t, "http://example.invalid"+replayPageInspect(t, ctx).Search)
			if rangeSearch.Get("project") != tc.registered {
				t.Errorf("address project after quick range = %q, want canonical %q", rangeSearch.Get("project"), tc.registered)
			}
			replayPageReplyJSON(t, rangeReq, http.StatusOK, replayPageEchoRange(t, sample, rangeReq))
			waitAppState(t, ctx, "ok")
			if got := replayPageInspect(t, ctx).Project; got != tc.registered {
				t.Errorf("project selection after quick range = %q, want canonical %q", got, tc.registered)
			}
		})
	}
}

func replayPageNavigate(t *testing.T, ctx context.Context, target string) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.Navigate(target)); err != nil {
		t.Fatalf("navigate to %s: %v", target, err)
	}
}

// TestReplayPageQuickRanges checks the three quick ranges against the latest
// data's now time.
func TestReplayPageQuickRanges(t *testing.T) {
	t.Parallel()
	now := "2026-12-17T18:00:00+08:00"
	want := []struct {
		rangeName string
		days      int
	}{
		{"1d", 1},
		{"7d", 7},
		{"31d", 31},
	}
	api := newScriptedAPI()
	baseSample := replayPageSample(t, "timeline-playback")
	baseSample["now"] = now
	ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp")
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, first, http.StatusOK, baseSample)
	waitAppState(t, ctx, "ok")

	for _, tc := range want {
		replayPageClick(t, ctx, fmt.Sprintf(`[data-range="%s"]`, tc.rangeName))
		req := replayPageNextRequest(t, api, "/api/v1/replay")
		from := req.query.Get("from")
		to := req.query.Get("to")
		if to != "2026-12-17T10:00:00.000Z" {
			t.Errorf("%s range to = %q, want 2026-12-17T10:00:00.000Z", tc.rangeName, to)
		}
		wantFrom := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC).Add(-time.Duration(tc.days) * 24 * time.Hour).Format("2006-01-02T15:04:05.000Z")
		if from != wantFrom {
			t.Errorf("%s range from = %q, want %q", tc.rangeName, from, wantFrom)
		}
		view := replayPageInspect(t, ctx)
		if view.From != from || view.To != to {
			t.Errorf("%s range inputs = %q, %q, want %q, %q", tc.rangeName, view.From, view.To, from, to)
		}
		search := replayPageSearchValue(t, "http://example.invalid"+view.Search)
		if search.Get("from") != from || search.Get("to") != to {
			t.Errorf("%s range search = %q, want %s..%s", tc.rangeName, view.Search, from, to)
		}
		replayPageReplyJSON(t, req, http.StatusOK, replayPageEchoRange(t, baseSample, req))
		waitAppState(t, ctx, "ok")
	}
}

// TestReplayPagePagingBeforePlayback checks that the page stays loading and
// does not play until event and session continuation pages are fetched, and
// that all pages are merged.
func TestReplayPagePagingBeforePlayback(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00")

	first := replayPageNextRequest(t, api, "/api/v1/replay")
	if first.query.Get("after") != "" || first.query.Get("sessions_after") != "" {
		t.Errorf("first request query = %v, want no cursors", first.query)
	}
	replayPageReplyJSON(t, first, http.StatusOK, replayPageSample(t, "state-first"))

	events2 := replayPageNextRequest(t, api, "/api/v1/replay")
	if !strings.Contains(events2.query.Get("after"), `"id":102`) || events2.query.Get("sessions_after") != "" {
		t.Errorf("events page 2 query = %v, want after cursor for event 102", events2.query)
	}
	waitAppState(t, ctx, "loading")
	replayPageClick(t, ctx, "#replay-play")
	advanceApp(t, ctx, 10*time.Second)
	if got := replayPageInspect(t, ctx); got.StatusState != "loading" || got.CurrentTime != "" || got.PlayState != "paused" {
		t.Fatalf("while event page 2 is pending: state=%q time=%q play=%q, want loading, empty, paused",
			got.StatusState, got.CurrentTime, got.PlayState)
	}
	replayPageReplyJSON(t, events2, http.StatusOK, replayPageSample(t, "state-events-2"))

	events3 := replayPageNextRequest(t, api, "/api/v1/replay")
	if !strings.Contains(events3.query.Get("after"), `"id":104`) {
		t.Errorf("events page 3 query = %v, want after cursor for event 104", events3.query)
	}
	if got := replayPageInspect(t, ctx); got.StatusState != "loading" {
		t.Fatalf("while event page 3 is pending state = %q, want loading", got.StatusState)
	}
	replayPageReplyJSON(t, events3, http.StatusOK, replayPageSample(t, "state-events-3"))

	sessions2 := replayPageNextRequest(t, api, "/api/v1/replay")
	if sessions2.query.Get("sessions_after") != "engineer-2" || sessions2.query.Get("after") != "" {
		t.Errorf("sessions page 2 query = %v, want sessions_after engineer-2", sessions2.query)
	}
	if got := replayPageInspect(t, ctx); got.StatusState != "loading" {
		t.Fatalf("while session page 2 is pending state = %q, want loading", got.StatusState)
	}
	replayPageReplyJSON(t, sessions2, http.StatusOK, replayPageSample(t, "state-sessions-2"))

	sessions3 := replayPageNextRequest(t, api, "/api/v1/replay")
	if sessions3.query.Get("sessions_after") != "engineer-4" {
		t.Errorf("sessions page 3 query = %v, want sessions_after engineer-4", sessions3.query)
	}
	if got := replayPageInspect(t, ctx); got.StatusState != "loading" {
		t.Fatalf("while session page 3 is pending state = %q, want loading", got.StatusState)
	}
	replayPageReplyJSON(t, sessions3, http.StatusOK, replayPageSample(t, "state-sessions-3"))
	waitAppState(t, ctx, "ok")

	view := replayPageInspect(t, ctx)
	wantOptions := []string{"", "architect-a", "engineer-1", "engineer-2", "engineer-3", "engineer-4"}
	if !slices.Equal(view.SessionOptions, wantOptions) {
		t.Errorf("session options = %v, want %v", view.SessionOptions, wantOptions)
	}
	if view.PlayState != "paused" {
		t.Errorf("play state after ok = %q, want paused", view.PlayState)
	}
	duration := int64(8 * time.Hour / time.Millisecond)
	replayPageSeek(t, ctx, duration)
	entries := replayPageEntries(t, ctx)
	var eventIDs []string
	for _, entry := range entries {
		if entry.Kind == "event" {
			eventIDs = append(eventIDs, entry.ID)
		}
	}
	for _, id := range []string{"101", "102", "103", "104", "105"} {
		if !slices.Contains(eventIDs, id) {
			t.Errorf("merged events = %v, missing event %s", eventIDs, id)
		}
	}
}

// TestReplayPagePlaybackControls checks play, pause, speed, seek, previous and
// next, current time, counts and the ordered event list.
func TestReplayPagePlaybackControls(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	sample := replayPageSample(t, "timeline-playback")
	ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp")
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, first, http.StatusOK, sample)
	waitAppState(t, ctx, "ok")

	fromMs := time.Date(2026, 12, 17, 10, 0, 0, 0, time.FixedZone("CST", 8*3600)).UnixMilli()
	if got := replayPageCurrentTime(t, ctx); got != time.UnixMilli(fromMs).UTC().Format("2006-01-02T15:04:05.000Z") {
		t.Errorf("initial current time = %q, want from time", got)
	}
	view := replayPageInspect(t, ctx)
	if view.Counts["in-progress"] != "0" || view.Counts["review"] != "0" || view.Counts["approved"] != "0" {
		t.Errorf("initial counts = %v, want all zero", view.Counts)
	}
	if view.TimelineMax != fmt.Sprintf("%d", int64(8*time.Hour/time.Millisecond)) {
		t.Errorf("timeline max = %q, want 8 hours in ms", view.TimelineMax)
	}

	replayPageSetValue(t, ctx, "#replay-speed", "3")
	replayPageClick(t, ctx, "#replay-play")
	waitAppCondition(t, ctx, `document.getElementById("replay-play").dataset.state === "playing"`)
	advanceApp(t, ctx, 10*time.Second)
	wantHalf := time.UnixMilli(fromMs).Add(30 * time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	if got := replayPageCurrentTime(t, ctx); got != wantHalf {
		t.Errorf("current time after 10s at 3 minutes/s = %q, want %q", got, wantHalf)
	}
	if got := replayPageInspect(t, ctx).Counts; got["in-progress"] != "1" || got["review"] != "0" ||
		got["approved"] != "0" {
		t.Errorf("counts at 10:30 = %v, want 1,0,0", got)
	}
	replayPageClick(t, ctx, "#replay-play")
	waitAppCondition(t, ctx, `document.getElementById("replay-play").dataset.state === "paused"`)
	advanceApp(t, ctx, 5*time.Second)
	if got := replayPageCurrentTime(t, ctx); got != wantHalf {
		t.Errorf("current time after pause and advance = %q, want %q", got, wantHalf)
	}

	seek1430 := int64((4*time.Hour + 30*time.Minute) / time.Millisecond)
	replayPageSeek(t, ctx, seek1430)
	want1430 := time.UnixMilli(fromMs).Add(4*time.Hour + 30*time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	if got := replayPageCurrentTime(t, ctx); got != want1430 {
		t.Errorf("current time after seek to 14:30 = %q, want %q", got, want1430)
	}
	if got := replayPageInspect(t, ctx).Counts; got["in-progress"] != "1" || got["review"] != "1" ||
		got["approved"] != "0" {
		t.Errorf("counts at 14:30 = %v, want 1,1,0", got)
	}
	entries := replayPageEntries(t, ctx)
	if len(entries) != 3 {
		t.Errorf("entries at 14:30 = %d, want 3: %+v", len(entries), entries)
	}

	replayPageClick(t, ctx, "#replay-next")
	want1447 := time.UnixMilli(fromMs).Add(4*time.Hour + 47*time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	if got := replayPageCurrentTime(t, ctx); got != want1447 {
		t.Errorf("current time after next = %q, want %q", got, want1447)
	}
	replayPageClick(t, ctx, "#replay-prev")
	want1412 := time.UnixMilli(fromMs).Add(4*time.Hour + 12*time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	if got := replayPageCurrentTime(t, ctx); got != want1412 {
		t.Errorf("current time after prev = %q, want %q", got, want1412)
	}

	seek1500 := int64(5 * time.Hour / time.Millisecond)
	replayPageSeek(t, ctx, seek1500)
	if got := replayPageInspect(t, ctx).Counts; got["in-progress"] != "0" || got["review"] != "2" ||
		got["approved"] != "0" {
		t.Errorf("counts at 15:00 = %v, want 0,2,0", got)
	}
	entries = replayPageEntries(t, ctx)
	if len(entries) != 4 || entries[3].ID != "204" {
		t.Errorf("entries at 15:00 = %+v, want 4 entries ending in 204", entries)
	}

	seek1750 := int64((7*time.Hour + 50*time.Minute) / time.Millisecond)
	replayPageSeek(t, ctx, seek1750)
	replayPageSetValue(t, ctx, "#replay-speed", "60")
	replayPageClick(t, ctx, "#replay-play")
	waitAppCondition(t, ctx, `document.getElementById("replay-play").dataset.state === "playing"`)
	advanceApp(t, ctx, time.Second)
	toStr := time.UnixMilli(fromMs).Add(8 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	if got := replayPageCurrentTime(t, ctx); got != toStr {
		t.Errorf("current time at end = %q, want %q", got, toStr)
	}
	if got := replayPageInspect(t, ctx).PlayState; got != "paused" {
		t.Errorf("play state at end = %q, want paused", got)
	}
}

func replayPageWithSessions(t *testing.T, doc map[string]any, names ...string) map[string]any {
	t.Helper()
	out := replayPageCopy(t, doc)
	sessions := make([]any, 0, len(names))
	for _, name := range names {
		sessions = append(sessions, map[string]any{
			"session": name,
			"buckets": []any{},
			"days":    []any{},
		})
	}
	out["sessions"] = sessions
	return out
}

// TestReplayPageSessionFilter checks that the session selector filters the
// events and session rows, including service events and session attribution.
func TestReplayPageSessionFilter(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	sample := replayPageWithSessions(t, replayPageSample(t, "events-model"), "architect-a", "engineer-1", "engineer-2")
	decisions := sample["decisions"].([]any)
	sample["decisions"] = append(decisions, map[string]any{
		"id": 33, "source": "session", "question": "Engineer recorded decision?",
		"options": []any{}, "choice": "Yes", "reason": "Engineer reason",
		"undo": "Revert", "by": "engineer-1", "at": "2026-12-17T14:20:00+08:00",
		"corrections": []any{},
	})
	ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00")
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, first, http.StatusOK, sample)
	waitAppState(t, ctx, "ok")

	if got := replayPageInspect(t, ctx).SessionOptions; !slices.Equal(got, []string{"", "architect-a", "engineer-1", "engineer-2"}) {
		t.Fatalf("session options = %v, want all sessions", got)
	}
	duration := int64(8 * time.Hour / time.Millisecond)
	replayPageSeek(t, ctx, duration)
	allEntries := replayPageEntries(t, ctx)
	if !replayPageHasEntry(allEntries, "event", "2", "") {
		t.Errorf("all sessions do not include service event 2")
	}
	if !replayPageHasEntry(allEntries, "event", "7", "") ||
		!replayPageHasEntry(allEntries, "wait", "13", "end") {
		t.Errorf("all sessions do not include engineer-2 event and architect-a wait end")
	}
	allCount := len(allEntries)

	replayPageSetValue(t, ctx, "#replay-session-filter", "engineer-1")
	filtered := replayPageEntries(t, ctx)
	if len(filtered) == 0 || len(filtered) >= allCount {
		t.Fatalf("engineer-1 filter entries = %d, want between 1 and %d", len(filtered), allCount)
	}
	for _, entry := range filtered {
		if entry.Session != "engineer-1" {
			t.Errorf("engineer-1 filter includes entry attributed to %q: %+v", entry.Session, entry)
		}
	}
	if replayPageHasEntry(filtered, "event", "2", "") {
		t.Error("engineer-1 filter includes service event 2")
	}
	if replayPageHasEntry(filtered, "event", "7", "") {
		t.Error("engineer-1 filter includes engineer-2 event 7")
	}
	if !replayPageHasEntry(filtered, "event", "14", "") {
		t.Error("engineer-1 filter omits engineer-1 event 14")
	}
	if !replayPageHasEntry(filtered, "wait", "11", "start") || !replayPageHasEntry(filtered, "wait", "11", "end") {
		t.Error("engineer-1 filter omits its wait start or end")
	}
	if replayPageHasEntry(filtered, "wait", "13", "start") || replayPageHasEntry(filtered, "wait", "13", "end") {
		t.Error("engineer-1 filter includes engineer-2/architect-a wait 13")
	}
	if replayPageHasEntry(filtered, "pending", "21", "raise") {
		t.Error("engineer-1 filter includes pending raise by architect-a")
	}
	if !replayPageHasEntry(filtered, "pending", "21", "resolve") {
		t.Error("engineer-1 filter omits pending resolve by engineer-1")
	}
	if replayPageHasEntry(filtered, "decision", "31", "") || replayPageHasEntry(filtered, "decision", "32", "") ||
		!replayPageHasEntry(filtered, "decision", "33", "") {
		t.Error("engineer-1 filter decision attribution is wrong")
	}
	for _, part := range []string{"raised", "dismissed", "cleared"} {
		if !replayPageHasEntry(filtered, "anomaly", "41", part) {
			t.Errorf("engineer-1 filter omits anomaly 41 %s", part)
		}
	}
	if replayPageHasEntry(filtered, "anomaly", "42", "") || replayPageHasEntry(filtered, "anomaly", "43", "") {
		t.Error("engineer-1 filter includes anomalies for other recipients")
	}
	sessions := replayPageSessions(t, ctx)
	if len(sessions) != 1 || sessions[0].Session != "engineer-1" {
		t.Errorf("sessions rows with engineer-1 filter = %+v, want only engineer-1", sessions)
	}

	replayPageSetValue(t, ctx, "#replay-session-filter", "architect-a")
	architectEntries := replayPageEntries(t, ctx)
	for _, entry := range architectEntries {
		if !replayPageAttributedTo(entry, "architect-a") {
			t.Errorf("architect-a filter includes entry attributed to %q: %+v", entry.Session, entry)
		}
	}
	if !replayPageHasEntry(architectEntries, "decision", "31", "") ||
		replayPageHasEntry(architectEntries, "decision", "33", "") {
		t.Error("architect-a filter decision attribution is wrong")
	}
	if !replayPageHasEntry(architectEntries, "pending", "21", "raise") ||
		replayPageHasEntry(architectEntries, "pending", "21", "resolve") {
		t.Error("architect-a filter pending attribution is wrong")
	}
	if !replayPageHasEntry(architectEntries, "wait", "13", "end") ||
		replayPageHasEntry(architectEntries, "wait", "13", "start") {
		t.Error("architect-a filter wait end attribution is wrong")
	}

	replayPageSetValue(t, ctx, "#replay-session-filter", "engineer-2")
	engineer2Entries := replayPageEntries(t, ctx)
	if !replayPageHasEntry(engineer2Entries, "wait", "12", "start") ||
		!replayPageHasEntry(engineer2Entries, "wait", "12", "end") {
		t.Error("engineer-2 filter omits its service-ended wait start or end")
	}
	if !replayPageHasEntry(engineer2Entries, "anomaly", "42", "raised") {
		t.Error("engineer-2 filter omits anomaly 42 raised")
	}

	replayPageSetValue(t, ctx, "#replay-session-filter", "")
	restored := replayPageEntries(t, ctx)
	if len(restored) != allCount {
		t.Errorf("restored entries = %d, want %d", len(restored), allCount)
	}
	if len(replayPageSessions(t, ctx)) != 3 {
		t.Errorf("restored session rows = %d, want 3", len(replayPageSessions(t, ctx)))
	}
}

func replayPageAttributedTo(entry replayPageEntryView, session string) bool {
	for _, name := range strings.Split(entry.Session, ", ") {
		if name == session {
			return true
		}
	}
	return false
}

func replayPageHasEntry(entries []replayPageEntryView, kind, id, part string) bool {
	for _, entry := range entries {
		if entry.Kind == kind && entry.ID == id && (part == "" || entry.Part == part) {
			return true
		}
	}
	return false
}

// TestReplayPageBusyDetails checks that clicking a busy segment loads all
// pages of the telemetry details endpoint and renders the records.
func TestReplayPageBusyDetails(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	sample := replayPageSample(t, "sessions-details")
	ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp&from=2026-09-18T00%3A00%3A00%2B08%3A00&to=2026-09-19T18%3A00%3A00%2B08%3A00")
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, first, http.StatusOK, sample)
	waitAppState(t, ctx, "ok")

	replayPageClick(t, ctx, `#replay-sessions article.replay-session[data-session="engineer-1"] [data-kind="busy"]`)
	telemetry1 := replayPageNextRequest(t, api, "/api/v1/replay/telemetry")
	if telemetry1.query.Get("session") != "engineer-1" ||
		telemetry1.query.Get("from") != "2026-09-19T08:30:00.000Z" ||
		telemetry1.query.Get("to") != "2026-09-19T08:35:00.000Z" ||
		telemetry1.query.Get("after") != "" {
		t.Errorf("telemetry page 1 query = %v, want busy segment 16:30..16:35", telemetry1.query)
	}
	replayPageReplyJSON(t, telemetry1, http.StatusOK, replayPageSample(t, "sessions-details-1"))

	telemetry2 := replayPageNextRequest(t, api, "/api/v1/replay/telemetry")
	if !strings.Contains(telemetry2.query.Get("after"), `"id":602`) {
		t.Errorf("telemetry page 2 query = %v, want after cursor 602", telemetry2.query)
	}
	replayPageReplyJSON(t, telemetry2, http.StatusOK, replayPageSample(t, "sessions-details-2"))

	telemetry3 := replayPageNextRequest(t, api, "/api/v1/replay/telemetry")
	if !strings.Contains(telemetry3.query.Get("after"), `"id":604`) {
		t.Errorf("telemetry page 3 query = %v, want after cursor 604", telemetry3.query)
	}
	replayPageReplyJSON(t, telemetry3, http.StatusOK, replayPageSample(t, "sessions-details-3"))

	replayPageWait(t, ctx, `document.querySelectorAll("#replay-details [data-record-name]").length === 5`)
	details := replayPageDetails(t, ctx)
	wantNames := []string{"api_request", "tool_result", "api_error", "tool_result", "api_request"}
	if len(details) != len(wantNames) {
		t.Fatalf("details = %d, want %d: %+v", len(details), len(wantNames), details)
	}
	for i, wantName := range wantNames {
		if details[i].Name != wantName {
			t.Errorf("detail %d name = %q, want %q", i, details[i].Name, wantName)
		}
	}
	if details[4].ResultAttr != "failure" {
		t.Errorf("last api_request result = %q, want failure", details[4].ResultAttr)
	}
	if !strings.Contains(details[0].Text, "Model request: model claude-sonnet-4-5") {
		t.Errorf("first request text = %q, want model name", details[0].Text)
	}
	if !strings.Contains(details[1].Text, "Tool call:") || !strings.Contains(details[1].Text, "tool Bash") {
		t.Errorf("tool detail text = %q, want tool name", details[1].Text)
	}
	for _, detail := range details {
		for _, forbidden := range []string{"DO NOT SHOW PROMPT", "SECRET_PROMPT", "SECRET_COMMAND", "PROMPT2", "rm -rf"} {
			if strings.Contains(detail.Text, forbidden) {
				t.Errorf("detail %s contains hidden content %q: %s", detail.Name, forbidden, detail.Text)
			}
		}
	}
}

// TestReplayPageFailureKeepsSelection checks that invalid input and network
// failure keep the selector and time range values and stop playback.
func TestReplayPageFailureKeepsSelection(t *testing.T) {
	t.Parallel()

	t.Run("invalid range", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp")
		first := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageReplyJSON(t, first, http.StatusOK, replayPageSample(t, "timeline-playback"))
		waitAppState(t, ctx, "ok")
		replayPageClick(t, ctx, "#replay-play")
		waitAppCondition(t, ctx, `document.getElementById("replay-play").dataset.state === "playing"`)
		advanceApp(t, ctx, 2*time.Second)
		playingAt := replayPageCurrentTime(t, ctx)

		from := "2026-11-01T00:00:00Z"
		to := "2026-12-17T00:00:00Z"
		replayPageSetRange(t, ctx, from, to)
		invalid := replayPageNextRequest(t, api, "/api/v1/replay")
		if invalid.query.Get("from") != from || invalid.query.Get("to") != to {
			t.Errorf("invalid request query = %v, want %s..%s", invalid.query, from, to)
		}
		replayPageReplyJSON(t, invalid, http.StatusBadRequest, replayPageSample(t, "state-invalid-range"))
		waitAppState(t, ctx, "invalid")

		view := replayPageInspect(t, ctx)
		if view.Project != "example/app" {
			t.Errorf("project selection = %q, want example/app", view.Project)
		}
		if view.From != from || view.To != to {
			t.Errorf("time inputs = %q, %q, want %q, %q", view.From, view.To, from, to)
		}
		if view.PlayState != "paused" {
			t.Errorf("play state after error = %q, want paused", view.PlayState)
		}
		if view.CurrentTime != playingAt {
			t.Errorf("current time after error = %q, want last %q", view.CurrentTime, playingAt)
		}
		advanceApp(t, ctx, 5*time.Second)
		if got := replayPageCurrentTime(t, ctx); got != playingAt {
			t.Errorf("current time advanced after error: %q -> %q", playingAt, got)
		}
	})

	t.Run("network failure", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp")
		first := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageReplyJSON(t, first, http.StatusOK, replayPageSample(t, "timeline-playback"))
		waitAppState(t, ctx, "ok")

		entered := "2026-12-17T03:00:00Z"
		api.dropping.Store(true)
		replayPageSetValue(t, ctx, "#replay-from", entered)
		waitAppState(t, ctx, "stale")

		view := replayPageInspect(t, ctx)
		if view.StatusText != "Cannot reach the service" {
			t.Errorf("stale text = %q, want Cannot reach the service", view.StatusText)
		}
		if view.Project != "example/app" {
			t.Errorf("project selection = %q, want example/app", view.Project)
		}
		if view.From != entered {
			t.Errorf("from input = %q, want %q", view.From, entered)
		}
		if view.PlayState != "paused" {
			t.Errorf("play state = %q, want paused", view.PlayState)
		}
	})
}

const replayPageDetailsCountExpr = `document.querySelectorAll("#replay-details [data-record-name]").length`

func replayPageCompleteBusyDetails(t *testing.T, ctx context.Context, api *scriptedAPI) {
	t.Helper()
	replayPageClick(t, ctx, `#replay-sessions article.replay-session[data-session="engineer-1"] [data-kind="busy"]`)
	for _, name := range []string{"sessions-details-1", "sessions-details-2", "sessions-details-3"} {
		req := replayPageNextRequest(t, api, "/api/v1/replay/telemetry")
		replayPageReplyJSON(t, req, http.StatusOK, replayPageSample(t, name))
	}
	replayPageWait(t, ctx, replayPageDetailsCountExpr+" === 5")
}

// TestReplayPageDetailsClearedOnSelectionChange checks that changing the time,
// project or session filter clears loaded telemetry details and that a late
// telemetry response for the previous selection does not render.
func TestReplayPageDetailsClearedOnSelectionChange(t *testing.T) {
	t.Parallel()

	t.Run("time project and filter changes", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		sample := replayPageSample(t, "sessions-details")
		sample["projects"] = []any{"example/app", "example/lib"}
		ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp&from=2026-09-18T00%3A00%3A00%2B08%3A00&to=2026-09-19T18%3A00%3A00%2B08%3A00")
		first := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageReplyJSON(t, first, http.StatusOK, sample)
		waitAppState(t, ctx, "ok")

		replayPageCompleteBusyDetails(t, ctx, api)
		if got := len(replayPageDetails(t, ctx)); got != 5 {
			t.Fatalf("details before selection change = %d, want 5", got)
		}

		newFrom := "2026-09-19T00:00:00+08:00"
		replayPageSetValue(t, ctx, "#replay-from", newFrom)
		rangeReq := replayPageNextRequest(t, api, "/api/v1/replay")
		if rangeReq.query.Get("from") != newFrom {
			t.Errorf("time change request from = %q, want %q", rangeReq.query.Get("from"), newFrom)
		}
		replayPageReplyJSON(t, rangeReq, http.StatusOK, replayPageEchoRange(t, sample, rangeReq))
		waitAppState(t, ctx, "ok")
		replayPageWait(t, ctx, replayPageDetailsCountExpr+" === 0")

		replayPageCompleteBusyDetails(t, ctx, api)
		replayPageSetValue(t, ctx, "#replay-project", "example/lib")
		projectReq := replayPageNextRequest(t, api, "/api/v1/replay")
		if projectReq.query.Get("project") != "example/lib" {
			t.Errorf("project change request project = %q, want example/lib", projectReq.query.Get("project"))
		}
		replayPageReplyJSON(t, projectReq, http.StatusOK, replayPageEchoRange(t, sample, projectReq))
		waitAppState(t, ctx, "ok")
		replayPageWait(t, ctx, replayPageDetailsCountExpr+" === 0")

		replayPageCompleteBusyDetails(t, ctx, api)
		replayPageSetValue(t, ctx, "#replay-session-filter", "engineer-1")
		if got := len(replayPageDetails(t, ctx)); got != 0 {
			t.Errorf("details after session filter change = %d, want 0", got)
		}
	})

	t.Run("late telemetry response ignored", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		sample := replayPageSample(t, "sessions-details")
		sample["projects"] = []any{"example/app", "example/lib"}
		ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp&from=2026-09-18T00%3A00%3A00%2B08%3A00&to=2026-09-19T18%3A00%3A00%2B08%3A00")
		first := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageReplyJSON(t, first, http.StatusOK, sample)
		waitAppState(t, ctx, "ok")

		replayPageClick(t, ctx, `#replay-sessions article.replay-session[data-session="engineer-1"] [data-kind="busy"]`)
		telemetry := replayPageNextRequest(t, api, "/api/v1/replay/telemetry")

		replayPageSetValue(t, ctx, "#replay-project", "example/lib")
		projectReq := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageReplyJSON(t, projectReq, http.StatusOK, replayPageEchoRange(t, sample, projectReq))
		waitAppState(t, ctx, "ok")

		before := appFetch(t, ctx).Settled
		replayPageReplyJSON(t, telemetry, http.StatusOK, replayPageSample(t, "sessions-details-3"))
		waitAppRequestSettled(t, ctx, before)
		settleAppFrames(t, ctx)
		if got := len(replayPageDetails(t, ctx)); got != 0 {
			t.Errorf("late telemetry response rendered %d details, want 0", got)
		}
	})
}

// TestReplayPageEventCauses checks that the events list renders registered
// ledger cause text and says No registered cause when a cause is not
// registered.
func TestReplayPageEventCauses(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	sample := replayPageSample(t, "events-model")
	ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00")
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, first, http.StatusOK, sample)
	waitAppState(t, ctx, "ok")
	replayPageSeek(t, ctx, int64(8*time.Hour/time.Millisecond))

	entries := replayPageEntries(t, ctx)
	findEvent := func(id string) replayPageEntryView {
		t.Helper()
		for _, entry := range entries {
			if entry.Kind == "event" && entry.ID == id {
				return entry
			}
		}
		t.Fatalf("event %s not found in entries: %+v", id, entries)
		return replayPageEntryView{}
	}
	if got := findEvent("2").Causes; got != "Train 3 (example/app): landed unit 17" {
		t.Errorf("event 2 causes = %q, want registered cause text", got)
	}
	if got := findEvent("1").Causes; got != "No registered cause" {
		t.Errorf("event 1 causes = %q, want No registered cause", got)
	}
	if got := findEvent("8").Causes; got != "Decision 31 (example/app): Ship the replay page?; Unit 7 (example/app#7) Submitted (deleted)" {
		t.Errorf("event 8 causes = %q, want both registered causes with deleted marker", got)
	}
}

// TestReplayPageHistoryReplaceState checks that selections use
// history.replaceState rather than adding history entries.
func TestReplayPageHistoryReplaceState(t *testing.T) {
	t.Parallel()
	sentinel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>sentinel</title>"))
	}))
	t.Cleanup(sentinel.Close)
	api := newScriptedAPI()
	baseSample := replayPageSample(t, "timeline-playback")
	baseSample["projects"] = []any{"example/app", "example/lib"}
	base := servePage(t, api)
	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, chromedp.Navigate(sentinel.URL+"/")); err != nil {
		t.Fatalf("navigate to sentinel: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/replay/?project=example%2Fapp")); err != nil {
		t.Fatalf("navigate to replay: %v", err)
	}
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, first, http.StatusOK, baseSample)
	waitAppState(t, ctx, "ok")

	historyLen := func() int {
		return evalValue[int](t, ctx, `window.history.length`)
	}
	baseline := historyLen()
	if baseline < 2 {
		t.Fatalf("initial history.length = %d, want at least 2", baseline)
	}
	checkLength := func(label string) {
		t.Helper()
		if got := historyLen(); got != baseline {
			t.Errorf("%s: history.length = %d, want unchanged %d", label, got, baseline)
		}
	}

	replayPageSetValue(t, ctx, "#replay-project", "example/lib")
	projectReq := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, projectReq, http.StatusOK, baseSample)
	waitAppState(t, ctx, "ok")
	checkLength("project change")

	replayPageClick(t, ctx, `[data-range="7d"]`)
	rangeReq := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, rangeReq, http.StatusOK, replayPageEchoRange(t, baseSample, rangeReq))
	waitAppState(t, ctx, "ok")
	checkLength("quick range")

	replayPageSetRange(t, ctx, "2026-12-17T03:00:00Z", "2026-12-17T04:00:00Z")
	manualReq := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, manualReq, http.StatusOK, replayPageEchoRange(t, baseSample, manualReq))
	waitAppState(t, ctx, "ok")
	checkLength("manual range")

	currentHref := evalValue[string](t, ctx, `window.location.href`)
	if !strings.Contains(currentHref, "from=2026-12-17T03%3A00%3A00Z") {
		t.Errorf("current replay URL = %q, want manual range in address", currentHref)
	}
	evalValue[bool](t, ctx, `(() => { window.history.back(); return true; })()`)
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := browser.WaitFor(waitCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Evaluate[bool](
			fmt.Sprintf(`window.location.href !== %s`, jsLiteral(currentHref)),
			chromedp.EvalAwaitPromise,
		))
	})
	cancel()
	if err != nil {
		t.Fatalf("waiting for history.back navigation: %v", err)
	}
	afterBack := evalValue[string](t, ctx, `window.location.href`)
	if !strings.HasPrefix(afterBack, sentinel.URL) {
		t.Errorf("history.back() returned to %q, want sentinel %q instead of a previous replay selection", afterBack, sentinel.URL)
	}
}

func replayPageRangeSample(t *testing.T, name string, projects []any, from, to, now string) map[string]any {
	t.Helper()
	sample := replayPageSample(t, name)
	sample["projects"] = projects
	sample["from"] = from
	sample["to"] = to
	sample["now"] = now
	return sample
}

// TestReplayPageStaleLoadSequenceIgnored checks that a slow response from an
// earlier selection does not overwrite the state, inputs, model, playback or
// address of a later selection, for both successful and failed later replies.
func TestReplayPageStaleLoadSequenceIgnored(t *testing.T) {
	t.Parallel()

	t.Run("second reply succeeds", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		projects := []any{"example/app", "example/lib"}
		initial := replayPageRangeSample(t, "timeline-playback", projects, "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00", "2026-12-17T18:00:00+08:00")
		ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp")
		first := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageReplyJSON(t, first, http.StatusOK, initial)
		waitAppState(t, ctx, "ok")

		replayPageSetValue(t, ctx, "#replay-project", "example/lib")
		stale := replayPageNextRequest(t, api, "/api/v1/replay")
		if stale.query.Get("project") != "example/lib" {
			t.Errorf("first selection request project = %q, want example/lib", stale.query.Get("project"))
		}
		replayPageSetValue(t, ctx, "#replay-project", "example/app")
		second := replayPageNextRequest(t, api, "/api/v1/replay")
		if second.query.Get("project") != "example/app" {
			t.Errorf("second selection request project = %q, want example/app", second.query.Get("project"))
		}
		secondSample := replayPageRangeSample(t, "timeline-playback", projects, "2026-12-18T10:00:00+08:00", "2026-12-18T12:00:00+08:00", "2026-12-18T12:00:00+08:00")
		replayPageReplyJSON(t, second, http.StatusOK, secondSample)
		waitAppState(t, ctx, "ok")

		replayPageSetValue(t, ctx, "#replay-speed", "3")
		replayPageClick(t, ctx, "#replay-play")
		waitAppCondition(t, ctx, `document.getElementById("replay-play").dataset.state === "playing"`)
		advanceApp(t, ctx, 10*time.Second)
		wantTime := "2026-12-18T02:30:00.000Z"
		assertSecond := func(label string) {
			t.Helper()
			view := replayPageInspect(t, ctx)
			if view.StatusState != "ok" {
				t.Errorf("%s: status = %q, want ok", label, view.StatusState)
			}
			if view.Project != "example/app" {
				t.Errorf("%s: project = %q, want example/app", label, view.Project)
			}
			if view.From != "2026-12-18T02:00:00.000Z" || view.To != "2026-12-18T04:00:00.000Z" {
				t.Errorf("%s: inputs = %q, %q, want second model times", label, view.From, view.To)
			}
			if view.Search != "?project=example%2Fapp" {
				t.Errorf("%s: search = %q, want ?project=example%%2Fapp", label, view.Search)
			}
			if view.BackHref != "/?project=example%2Fapp" {
				t.Errorf("%s: back link = %q, want /?project=example%%2Fapp", label, view.BackHref)
			}
			if view.TimelineMax != "7200000" {
				t.Errorf("%s: timeline max = %q, want 7200000", label, view.TimelineMax)
			}
			if view.PlayState != "playing" {
				t.Errorf("%s: play state = %q, want playing", label, view.PlayState)
			}
			if got := replayPageCurrentTime(t, ctx); got != wantTime {
				t.Errorf("%s: current time = %q, want %q", label, got, wantTime)
			}
		}
		assertSecond("after second reply")

		before := appFetch(t, ctx).Settled
		staleSample := replayPageRangeSample(t, "timeline-playback", projects, "2026-12-17T10:00:00+08:00", "2026-12-17T18:00:00+08:00", "2026-12-17T18:00:00+08:00")
		replayPageReplyJSON(t, stale, http.StatusOK, staleSample)
		waitAppRequestSettled(t, ctx, before)
		settleAppFrames(t, ctx)
		assertSecond("after stale reply")
		advanceApp(t, ctx, time.Second)
		if got := replayPageCurrentTime(t, ctx); got != "2026-12-18T02:33:00.000Z" {
			t.Errorf("current time after stale reply and advance = %q, want second playback to continue", got)
		}
	})

	t.Run("second reply fails", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		projects := []any{"example/app", "example/lib"}
		initial := replayPageRangeSample(t, "timeline-playback", projects, "2026-12-16T10:00:00+08:00", "2026-12-16T18:00:00+08:00", "2026-12-16T18:00:00+08:00")
		ctx, _ := replayPageOpen(t, api, "/replay/?project=example%2Fapp")
		first := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageReplyJSON(t, first, http.StatusOK, initial)
		waitAppState(t, ctx, "ok")

		replayPageSetValue(t, ctx, "#replay-project", "example/lib")
		stale := replayPageNextRequest(t, api, "/api/v1/replay")
		replayPageSetValue(t, ctx, "#replay-project", "example/app")
		second := replayPageNextRequest(t, api, "/api/v1/replay")
		if second.query.Get("project") != "example/app" {
			t.Errorf("second selection request project = %q, want example/app", second.query.Get("project"))
		}
		replayPageReplyJSON(t, second, http.StatusBadRequest, replayPageSample(t, "state-invalid-range"))
		waitAppState(t, ctx, "invalid")

		wantTime := replayPageCurrentTime(t, ctx)
		assertSecond := func(label string) {
			t.Helper()
			view := replayPageInspect(t, ctx)
			if view.StatusState != "invalid" {
				t.Errorf("%s: status = %q, want invalid", label, view.StatusState)
			}
			if view.StatusText != "from and to must be at most 31 days apart" {
				t.Errorf("%s: status text = %q, want invalid range detail", label, view.StatusText)
			}
			if view.Project != "example/app" {
				t.Errorf("%s: project = %q, want example/app", label, view.Project)
			}
			if view.From != "2026-12-16T02:00:00.000Z" || view.To != "2026-12-16T10:00:00.000Z" {
				t.Errorf("%s: inputs = %q, %q, want unchanged initial times", label, view.From, view.To)
			}
			if view.Search != "?project=example%2Fapp" {
				t.Errorf("%s: search = %q, want ?project=example%%2Fapp", label, view.Search)
			}
			if view.BackHref != "/?project=example%2Fapp" {
				t.Errorf("%s: back link = %q, want /?project=example%%2Fapp", label, view.BackHref)
			}
			if view.PlayState != "paused" {
				t.Errorf("%s: play state = %q, want paused", label, view.PlayState)
			}
			if got := replayPageCurrentTime(t, ctx); got != wantTime {
				t.Errorf("%s: current time = %q, want unchanged %q", label, got, wantTime)
			}
		}
		assertSecond("after error reply")

		before := appFetch(t, ctx).Settled
		staleSample := replayPageRangeSample(t, "timeline-playback", projects, "2026-12-18T10:00:00+08:00", "2026-12-18T12:00:00+08:00", "2026-12-18T12:00:00+08:00")
		replayPageReplyJSON(t, stale, http.StatusOK, staleSample)
		waitAppRequestSettled(t, ctx, before)
		settleAppFrames(t, ctx)
		assertSecond("after stale reply")
		replayPageClick(t, ctx, "#replay-play")
		advanceApp(t, ctx, 5*time.Second)
		if got := replayPageCurrentTime(t, ctx); got != wantTime {
			t.Errorf("current time changed after clicking play in invalid state: %q -> %q", wantTime, got)
		}
	})
}

// TestReplayPageToInputChange checks that changing only the to input updates
// the address and sends the new to with the current from input.
func TestReplayPageToInputChange(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	sample := replayPageSample(t, "timeline-playback")
	sample["projects"] = []any{"example/app"}
	from := "2026-12-17T10:00:00+08:00"
	to := "2026-12-17T18:00:00+08:00"
	location := "/replay/?project=example%2Fapp&from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
	ctx, _ := replayPageOpen(t, api, location)
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, first, http.StatusOK, sample)
	waitAppState(t, ctx, "ok")

	view := replayPageInspect(t, ctx)
	currentFrom := view.From
	if currentFrom == "" {
		t.Fatal("from input is empty after load")
	}
	newTo := "2026-12-17T17:30:00Z"
	replayPageSetValue(t, ctx, "#replay-to", newTo)
	req := replayPageNextRequest(t, api, "/api/v1/replay")
	if req.query.Get("project") != "example/app" {
		t.Errorf("request project = %q, want example/app", req.query.Get("project"))
	}
	if req.query.Get("from") != currentFrom {
		t.Errorf("request from = %q, want current from %q", req.query.Get("from"), currentFrom)
	}
	if req.query.Get("to") != newTo {
		t.Errorf("request to = %q, want new to %q", req.query.Get("to"), newTo)
	}
	view = replayPageInspect(t, ctx)
	if view.From != currentFrom {
		t.Errorf("from input after to change = %q, want unchanged %q", view.From, currentFrom)
	}
	if view.To != newTo {
		t.Errorf("to input after to change = %q, want %q", view.To, newTo)
	}
	search := replayPageSearchValue(t, "http://example.invalid"+view.Search)
	if search.Get("project") != "example/app" || search.Get("from") != currentFrom || search.Get("to") != newTo {
		t.Errorf("address after to change = %q, want project/from/to updated", view.Search)
	}

	replayPageReplyJSON(t, req, http.StatusOK, replayPageEchoRange(t, sample, req))
	waitAppState(t, ctx, "ok")
	view = replayPageInspect(t, ctx)
	if view.From != currentFrom {
		t.Errorf("from input after reload = %q, want %q", view.From, currentFrom)
	}
	if view.To != "2026-12-17T17:30:00.000Z" {
		t.Errorf("to input after reload = %q, want 2026-12-17T17:30:00.000Z", view.To)
	}
}

type replayPageOptionView struct {
	Value    string `json:"value"`
	Text     string `json:"text"`
	Children int    `json:"children"`
}

type replayPageFieldView struct {
	Field    string `json:"field"`
	Text     string `json:"text"`
	Children int    `json:"children"`
}

type replayPageNodeTextView struct {
	Text     string `json:"text"`
	Children int    `json:"children"`
}

type replayPageEventNodeView struct {
	Kind                  string                `json:"kind"`
	Fields                []replayPageFieldView `json:"fields"`
	DirectElementChildren []string              `json:"directElementChildren"`
}

type replayPageDetailNodeView struct {
	Name          string                   `json:"name"`
	Text          string                   `json:"text"`
	FieldChildren []replayPageNodeTextView `json:"fieldChildren"`
	ChildTags     []string                 `json:"childTags"`
}

type replayPageXSSView struct {
	XSS            string                     `json:"xss"`
	Forbidden      int                        `json:"forbidden"`
	ProjectOptions []replayPageOptionView     `json:"projectOptions"`
	SessionOptions []replayPageOptionView     `json:"sessionOptions"`
	AllFields      []replayPageFieldView      `json:"allFields"`
	SessionNames   []replayPageNodeTextView   `json:"sessionNames"`
	WaitSegments   []replayPageNodeTextView   `json:"waitSegments"`
	UnitTitles     []replayPageNodeTextView   `json:"unitTitles"`
	EventNodes     []replayPageEventNodeView  `json:"eventNodes"`
	DetailNodes    []replayPageDetailNodeView `json:"detailNodes"`
}

const replayPageXSSScript = `(() => {
  const options = (selector) => Array.from(document.querySelectorAll(selector + " option")).map((option) => ({
    value: option.value,
    text: option.textContent || "",
    children: option.children.length,
  }));
  const leaf = (node) => ({ text: node.textContent || "", children: node.children.length });
  const events = Array.from(document.querySelectorAll("#replay-events article.replay-entry")).map((article) => ({
    kind: article.dataset.kind || "",
    fields: Array.from(article.querySelectorAll("[data-field]")).map((node) => ({
      field: node.dataset.field || "",
      text: node.textContent || "",
      children: node.children.length,
    })),
    directElementChildren: Array.from(article.children)
      .filter((child) => child.tagName !== "SPAN")
      .map((child) => child.tagName),
  }));
  return {
    xss: typeof window.__xss,
    forbidden: document.querySelectorAll("main img, main script, main iframe, main object, main embed, header img, header script, header iframe, header object, header embed, #replay-events img, #replay-events script, #replay-sessions img, #replay-sessions script, #replay-units img, #replay-units script, #replay-details img, #replay-details script, #replay-project img, #replay-project script, #replay-session-filter img, #replay-session-filter script").length,
    projectOptions: options("#replay-project"),
    sessionOptions: options("#replay-session-filter"),
    allFields: Array.from(document.querySelectorAll("#replay-events [data-field], #replay-details [data-field]")).map((node) => ({
      field: node.dataset.field || "",
      text: node.textContent || "",
      children: node.children.length,
    })),
    sessionNames: Array.from(document.querySelectorAll("#replay-sessions .session-name")).map(leaf),
    waitSegments: Array.from(document.querySelectorAll('#replay-sessions [data-kind="wait"]')).map(leaf),
    unitTitles: Array.from(document.querySelectorAll("#replay-units .replay-unit-title")).map(leaf),
    eventNodes: events,
    detailNodes: Array.from(document.querySelectorAll("#replay-details [data-record-name]")).map((node) => ({
      name: node.dataset.recordName || "",
      text: node.textContent || "",
      fieldChildren: Array.from(node.querySelectorAll("[data-field]")).map(leaf),
      childTags: Array.from(node.children).map((child) => child.tagName),
    })),
  };
})()`

// TestReplayPageEscapesInjectedContent checks that project names, entries,
// event reasons and notes, session names, wait and anomaly text and telemetry
// attributes are rendered as literal text without creating elements or
// executing scripts.
func TestReplayPageEscapesInjectedContent(t *testing.T) {
	t.Parallel()
	const (
		xssProject  = "Proj\"<img src=x onerror=\"window.__xss='project'\">\nline & <b>two</b>"
		xssItem     = "Item <script>window.__xss='item'</script> \"quoted\"\nsecond line"
		xssReason   = "Reason <img src=x onerror=\"window.__xss='reason'\"> 'single'\nline2"
		xssNote     = "Note </span><script>window.__xss='note'</script>\nline3"
		xssCause    = "Cause <img src=x onerror=\"window.__xss='cause'\">\nline4"
		xssSession  = "Session <img src=x onerror=\"window.__xss='session'\"> \"quoted\"\nline5"
		xssWait     = "Wait <script>window.__xss='wait'</script> 'x'\nline6"
		xssTarget   = "Target <img src=x onerror=\"window.__xss='target'\">\nline7"
		xssAnomaly  = "Anomaly <img src=x onerror=\"window.__xss='anomaly'\">\nline8"
		xssModel    = "Model <img src=x onerror=\"window.__xss='model'\">\nline9"
		xssTool     = "Tool <script>window.__xss='tool'</script>\nline10"
		xssError    = "Error <img src=x onerror=\"window.__xss='error'\">\nline11"
		fromText    = "2026-12-17T02:00:00Z"
		toText      = "2026-12-17T04:00:00Z"
		rawSince    = "2026-09-19T07:00:00Z"
		eventStart  = "2026-12-17T02:05:00Z"
		eventReturn = "2026-12-17T02:20:00Z"
		waitStart   = "2026-12-17T02:06:00Z"
		waitEnd     = "2026-12-17T02:16:00Z"
		anomalyAt   = "2026-12-17T02:25:00Z"
	)
	item := map[string]any{
		"id": 12, "kind": "unit", "title": xssItem, "issue": nil, "status": "Submitted", "parent": nil,
	}
	itemEvent := map[string]any{
		"id": 12, "kind": "unit", "title": xssItem, "issue": nil, "status": "Submitted",
	}
	tokens := map[string]any{"input": 1, "output": 1, "cache_read": 0, "cache_creation": 0, "sum": 2}
	sample := map[string]any{
		"now":            toText,
		"from":           fromText,
		"to":             toText,
		"projects":       []any{xssProject, "example/app"},
		"bucket_seconds": 60,
		"raw_since":      rawSince,
		"items":          []any{item},
		"initial":        []any{},
		"events": []any{
			map[string]any{
				"id": 1, "at": eventStart, "occurred_at": eventStart, "display_at": eventStart,
				"by": xssSession, "item": itemEvent, "event": "started", "commit": "", "note": "",
				"reason": xssReason, "causes": []any{map[string]any{
					"kind": "decision", "id": 5, "text": xssCause, "deleted": false,
				}}, "corrected_at": nil, "backfilled": false,
			},
			map[string]any{
				"id": 2, "at": eventReturn, "occurred_at": nil, "display_at": eventReturn,
				"by": xssSession, "item": itemEvent, "event": "returned", "commit": "",
				"note": xssNote, "reason": "", "causes": []any{}, "corrected_at": nil, "backfilled": false,
			},
		},
		"waits": []any{map[string]any{
			"id": 71, "item": itemEvent, "kind": "answer", "waited_session": xssTarget,
			"waited_item": nil, "reason": xssWait,
			"started_at": waitStart, "started_by": xssSession, "start_occurred_at": nil,
			"ended_at": waitEnd, "ended_by": xssSession, "ended_how": "self", "end_occurred_at": nil,
		}},
		"pendings":  []any{},
		"decisions": []any{},
		"anomalies": []any{map[string]any{
			"id": 41, "kind": "issue-unrecorded", "item": itemEvent, "text": xssAnomaly,
			"recipients": []any{xssSession}, "raised_at": anomalyAt,
			"dismissed_at": nil, "dismiss_reason": nil, "dismiss_decision": nil, "cleared_at": nil,
		}},
		"gaps": []any{},
		"sessions": []any{map[string]any{
			"session": xssSession,
			"buckets": []any{map[string]any{
				"start": fromText, "active_seconds": 60, "requests": 1, "errors": 0,
				"tool_calls": 1, "tool_failures": 0, "compactions": 0, "subagents": 0, "tokens": tokens,
			}},
			"days": []any{},
		}},
		"sessions_next": nil,
		"next":          nil,
		"drops":         []any{},
	}
	location := "/replay/?" + (url.Values{
		"project": {"example/app"},
		"from":    {fromText},
		"to":      {toText},
	}).Encode()
	api := newScriptedAPI()
	ctx, _ := replayPageOpen(t, api, location)
	first := replayPageNextRequest(t, api, "/api/v1/replay")
	replayPageReplyJSON(t, first, http.StatusOK, sample)
	waitAppState(t, ctx, "ok")

	replayPageSeek(t, ctx, int64(2*time.Hour/time.Millisecond))
	replayPageClick(t, ctx, `#replay-sessions article.replay-session [data-kind="busy"]`)
	telemetry := replayPageNextRequest(t, api, "/api/v1/replay/telemetry")
	replayPageReplyJSON(t, telemetry, http.StatusOK, map[string]any{
		"records": []any{
			map[string]any{"id": 1, "name": "api_request", "at": eventStart, "attrs": map[string]any{
				"model": xssModel, "input_tokens": 1, "output_tokens": 2, "duration_ms": 10, "success": true,
			}},
			map[string]any{"id": 2, "name": "tool_result", "at": eventStart, "attrs": map[string]any{
				"tool_name": xssTool, "success": true, "duration_ms": 20,
			}},
			map[string]any{"id": 3, "name": "api_error", "at": eventStart, "attrs": map[string]any{
				"model": xssModel, "duration_ms": 30, "status_code": 500, "error": xssError,
			}},
		},
		"next": nil,
	})
	replayPageWait(t, ctx, `document.querySelectorAll("#replay-details [data-record-name]").length === 3`)

	view := evalValue[replayPageXSSView](t, ctx, replayPageXSSScript)
	if view.XSS != "undefined" {
		t.Errorf("window.__xss was set to %q", view.XSS)
	}
	if view.Forbidden != 0 {
		t.Errorf("injected elements found in page containers: %d", view.Forbidden)
	}
	projectOptionFound := false
	for _, option := range view.ProjectOptions {
		if option.Value == xssProject {
			projectOptionFound = true
			if option.Text != xssProject || option.Children != 0 {
				t.Errorf("malicious project option text=%q children=%d, want literal text and no children", option.Text, option.Children)
			}
		}
	}
	if !projectOptionFound {
		t.Errorf("malicious project %q missing from project options %+v", xssProject, view.ProjectOptions)
	}
	sessionOptionFound := false
	for _, option := range view.SessionOptions {
		if option.Value == xssSession {
			sessionOptionFound = true
			if option.Text != xssSession || option.Children != 0 {
				t.Errorf("malicious session option text=%q children=%d, want literal text and no children", option.Text, option.Children)
			}
		}
	}
	if !sessionOptionFound {
		t.Errorf("malicious session %q missing from session options %+v", xssSession, view.SessionOptions)
	}

	fieldsBy := map[string][]string{}
	for _, field := range view.AllFields {
		if field.Children != 0 {
			t.Errorf("field %s has %d element children, want none", field.Field, field.Children)
		}
		fieldsBy[field.Field] = append(fieldsBy[field.Field], field.Text)
	}
	expectField := func(name, want string) {
		t.Helper()
		if !slices.Contains(fieldsBy[name], want) {
			t.Errorf("field %s texts = %q, want literal %q", name, fieldsBy[name], want)
		}
	}
	expectField("reason", xssReason)
	expectField("reason", xssNote)
	expectField("causes", xssCause)
	expectField("reason", xssWait)
	expectField("text", xssAnomaly)
	expectField("session", xssSession)
	for _, text := range fieldsBy["item"] {
		if !strings.Contains(text, xssItem) {
			continue
		}
		goto itemFound
	}
	t.Errorf("no item field contains literal item title %q: %q", xssItem, fieldsBy["item"])
itemFound:
	for _, text := range fieldsBy["wait-kind"] {
		if !strings.Contains(text, xssTarget) {
			continue
		}
		goto targetFound
	}
	t.Errorf("no wait-kind field contains literal target %q: %q", xssTarget, fieldsBy["wait-kind"])
targetFound:
	for _, event := range view.EventNodes {
		if len(event.DirectElementChildren) != 0 {
			t.Errorf("event %s has non-span child elements %v", event.Kind, event.DirectElementChildren)
		}
	}
	if len(view.SessionNames) != 1 || view.SessionNames[0].Text != xssSession || view.SessionNames[0].Children != 0 {
		t.Errorf("session names = %+v, want literal %q without children", view.SessionNames, xssSession)
	}
	if len(view.WaitSegments) != 1 || view.WaitSegments[0].Children != 0 ||
		!strings.Contains(view.WaitSegments[0].Text, xssWait) ||
		!strings.Contains(view.WaitSegments[0].Text, xssTarget) ||
		!strings.Contains(view.WaitSegments[0].Text, xssItem) {
		t.Errorf("wait segments = %+v, want literal wait, target and item text without children", view.WaitSegments)
	}
	if len(view.UnitTitles) != 1 || view.UnitTitles[0].Text != xssItem || view.UnitTitles[0].Children != 0 {
		t.Errorf("unit titles = %+v, want literal %q without children", view.UnitTitles, xssItem)
	}
	if len(view.DetailNodes) != 3 {
		t.Fatalf("detail nodes = %d, want 3: %+v", len(view.DetailNodes), view.DetailNodes)
	}
	for _, detail := range view.DetailNodes {
		for _, tag := range detail.ChildTags {
			if tag != "SPAN" {
				t.Errorf("detail %s has child tag %s, want only field spans", detail.Name, tag)
			}
		}
		for _, field := range detail.FieldChildren {
			if field.Children != 0 {
				t.Errorf("detail %s field has %d element children, want none", detail.Name, field.Children)
			}
		}
	}
	detailContains := func(name, part string) bool {
		for _, detail := range view.DetailNodes {
			if detail.Name == name && strings.Contains(detail.Text, part) {
				return true
			}
		}
		return false
	}
	if !detailContains("api_request", xssModel) {
		t.Errorf("api_request detail does not show literal model %q: %+v", xssModel, view.DetailNodes)
	}
	if !detailContains("tool_result", xssTool) {
		t.Errorf("tool_result detail does not show literal tool %q: %+v", xssTool, view.DetailNodes)
	}
	if !detailContains("api_error", xssError) {
		t.Errorf("api_error detail does not show literal error %q: %+v", xssError, view.DetailNodes)
	}
}
