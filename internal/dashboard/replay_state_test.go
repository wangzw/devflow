package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type replayStateFetchCall struct {
	URL    string `json:"url"`
	Method string `json:"method"`
	Cache  string `json:"cache"`
}

type replayStateSearch struct {
	Project string `json:"project"`
	From    string `json:"from"`
	To      string `json:"to"`
}

type replayStateRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type replayStateModelInspection struct {
	ModelKeys      []string         `json:"modelKeys"`
	NowIsDate      bool             `json:"nowIsDate"`
	NowMs          int64            `json:"nowMs"`
	FromIsDate     bool             `json:"fromIsDate"`
	FromMs         int64            `json:"fromMs"`
	ToIsDate       bool             `json:"toIsDate"`
	ToMs           int64            `json:"toMs"`
	RawSinceIsDate bool             `json:"rawSinceIsDate"`
	RawSinceMs     int64            `json:"rawSinceMs"`
	BucketSeconds  float64          `json:"bucketSeconds"`
	Projects       []string         `json:"projects"`
	ItemsIsMap     bool             `json:"itemsIsMap"`
	ItemIDs        []int64          `json:"itemIds"`
	ItemTitles     []string         `json:"itemTitles"`
	Initial        []map[string]any `json:"initial"`
	Events         []map[string]any `json:"events"`
	EventIDs       []int64          `json:"eventIds"`
	Waits          []map[string]any `json:"waits"`
	Pendings       []map[string]any `json:"pendings"`
	Decisions      []map[string]any `json:"decisions"`
	Anomalies      []map[string]any `json:"anomalies"`
	Gaps           []map[string]any `json:"gaps"`
	Sessions       []map[string]any `json:"sessions"`
	SessionNames   []string         `json:"sessionNames"`
	Drops          []map[string]any `json:"drops"`
}

type replayStateLoadInspection struct {
	Ok       bool                        `json:"ok"`
	RawKeys  []string                    `json:"rawKeys"`
	State    string                      `json:"state"`
	Detail   string                      `json:"detail"`
	Projects []string                    `json:"projects"`
	HasModel bool                        `json:"hasModel"`
	Model    *replayStateModelInspection `json:"model"`
}

type replayStateLoadRun struct {
	Error      string                    `json:"error"`
	Inspection replayStateLoadInspection `json:"inspection"`
	Requests   []replayStateFetchCall    `json:"requests"`
}

type replayStateTelemetryInspection struct {
	Ok          bool             `json:"ok"`
	Keys        []string         `json:"keys"`
	Detail      string           `json:"detail"`
	Records     []map[string]any `json:"records"`
	RecordIDs   []int64          `json:"recordIds"`
	RecordNames []string         `json:"recordNames"`
	Next        any              `json:"next"`
	NextIsNull  bool             `json:"nextIsNull"`
}

type replayStateTelemetryRun struct {
	Error      string                         `json:"error"`
	Inspection replayStateTelemetryInspection `json:"inspection"`
	Requests   []replayStateFetchCall         `json:"requests"`
}

const replayStateHarnessScript = `(() => {
  window.__replayStateFetch = (steps) => {
    const requests = [];
    const fetchFn = async (url, init) => {
      const index = requests.length;
      requests.push({
        url: String(url),
        method: init && init.method ? String(init.method) : "",
        cache: init && init.cache ? String(init.cache) : "",
      });
      const step = steps[index];
      if (!step) {
        throw new Error("unexpected request " + String(url));
      }
      if (step.networkError) {
        throw new TypeError("Failed to fetch");
      }
      const bodyText = step.rawBody !== undefined ? step.rawBody : JSON.stringify(step.body);
      return new Response(bodyText, {
        status: step.status === undefined ? 200 : step.status,
        headers: { "Content-Type": step.contentType || "application/json" },
      });
    };
    return { fetchFn: fetchFn, requests: requests };
  };
  window.__replayStateInspectLoad = (result) => {
    if (!result) {
      return { ok: false, rawKeys: [] };
    }
    const rawKeys = Object.keys(result).sort();
    if (result.ok) {
      const model = result.model;
      return {
        ok: true,
        rawKeys: rawKeys,
        hasModel: true,
        model: {
          modelKeys: Object.keys(model).sort(),
          nowIsDate: model.now instanceof Date,
          nowMs: model.now instanceof Date ? model.now.getTime() : null,
          fromIsDate: model.from instanceof Date,
          fromMs: model.from instanceof Date ? model.from.getTime() : null,
          toIsDate: model.to instanceof Date,
          toMs: model.to instanceof Date ? model.to.getTime() : null,
          rawSinceIsDate: model.rawSince instanceof Date,
          rawSinceMs: model.rawSince instanceof Date ? model.rawSince.getTime() : null,
          bucketSeconds: model.bucketSeconds,
          projects: model.projects,
          itemsIsMap: model.items instanceof Map,
          itemIds: model.items instanceof Map ? Array.from(model.items.keys()) : [],
          itemTitles: model.items instanceof Map ? Array.from(model.items.values()).map((item) => item.title) : [],
          initial: model.initial,
          events: model.events,
          eventIds: model.events.map((event) => event.id),
          waits: model.waits,
          pendings: model.pendings,
          decisions: model.decisions,
          anomalies: model.anomalies,
          gaps: model.gaps,
          sessions: model.sessions,
          sessionNames: model.sessions.map((session) => session.session),
          drops: model.drops,
        },
      };
    }
    return {
      ok: false,
      rawKeys: rawKeys,
      state: result.state,
      detail: result.detail,
      projects: result.projects,
      hasModel: Object.prototype.hasOwnProperty.call(result, "model"),
    };
  };
  window.__replayStateInspectTelemetry = (result) => {
    if (!result) {
      return { ok: false, keys: [] };
    }
    if (result.ok) {
      return {
        ok: true,
        keys: Object.keys(result).sort(),
        records: result.records,
        recordIds: result.records.map((record) => record.id),
        recordNames: result.records.map((record) => record.name),
        next: result.next,
        nextIsNull: result.next === null,
      };
    }
    return {
      ok: false,
      keys: Object.keys(result).sort(),
      detail: result.detail,
    };
  };
  return true;
})()`

func openReplayStatePage(t *testing.T) context.Context {
	t.Helper()
	files := http.FileServerFS(WebFS())
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.GET("/*path", func(c *gin.Context) {
		if c.Request.URL.Path == "/" {
			c.Header("Content-Type", "text/html; charset=utf-8")
			_, _ = c.Writer.WriteString("<!doctype html><html><body></body></html>")
			return
		}
		files.ServeHTTP(c.Writer, c.Request)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, chromedp.Navigate(server.URL+"/")); err != nil {
		t.Fatalf("failed to open page: %v", err)
	}
	exports := evalValue[[]string](t, ctx, `(async () => {
		window.__replayState = await import("/replay/state.js");
		return Object.keys(window.__replayState).sort();
	})()`)
	wantExports := []string{"buildSearch", "fetchTelemetry", "loadReplay", "parseSearch", "quickRange"}
	if !slices.Equal(exports, wantExports) {
		t.Fatalf("state.js exports = %v, want %v", exports, wantExports)
	}
	if !evalValue[bool](t, ctx, replayStateHarnessScript) {
		t.Fatal("failed to install replay state test harness")
	}
	return ctx
}

func replayStateSample(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "replay", name+".json"))
	if err != nil {
		t.Fatalf("read sample %s: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse sample %s: %v", name, err)
	}
	return doc
}

func replayStateOKStep(body map[string]any) map[string]any {
	return map[string]any{"status": http.StatusOK, "body": body}
}

func replayStateProblemStep(status int, body map[string]any) map[string]any {
	return map[string]any{"status": status, "body": body}
}

func evalReplayStateFn[T any](t *testing.T, ctx context.Context, name string, args ...any) T {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("encode arguments for %s: %v", name, err)
	}
	expr := fmt.Sprintf(`(async () => {
		const fn = window.__replayState[%s];
		return await fn.apply(null, %s);
	})()`, jsLiteral(name), string(encoded))
	return evalValue[T](t, ctx, expr)
}

func runReplayStateLoad(t *testing.T, ctx context.Context, query map[string]any, steps []map[string]any) replayStateLoadRun {
	t.Helper()
	input, err := json.Marshal(map[string]any{"query": query, "steps": steps})
	if err != nil {
		t.Fatalf("encode loadReplay input: %v", err)
	}
	expr := fmt.Sprintf(`(async () => {
		const input = %s;
		const harness = window.__replayStateFetch(input.steps);
		let result;
		try {
			result = await window.__replayState.loadReplay(input.query, harness.fetchFn);
		} catch (error) {
			return { error: String(error && error.stack || error), requests: harness.requests };
		}
		return {
			inspection: window.__replayStateInspectLoad(result),
			requests: harness.requests,
		};
	})()`, string(input))
	run := evalValue[replayStateLoadRun](t, ctx, expr)
	if run.Error != "" {
		t.Fatalf("loadReplay threw: %s", run.Error)
	}
	return run
}

func runReplayStateTelemetry(t *testing.T, ctx context.Context, query map[string]any, steps []map[string]any) replayStateTelemetryRun {
	t.Helper()
	input, err := json.Marshal(map[string]any{"query": query, "steps": steps})
	if err != nil {
		t.Fatalf("encode fetchTelemetry input: %v", err)
	}
	expr := fmt.Sprintf(`(async () => {
		const input = %s;
		const harness = window.__replayStateFetch(input.steps);
		let result;
		try {
			result = await window.__replayState.fetchTelemetry(input.query, harness.fetchFn);
		} catch (error) {
			return { error: String(error && error.stack || error), requests: harness.requests };
		}
		return {
			inspection: window.__replayStateInspectTelemetry(result),
			requests: harness.requests,
		};
	})()`, string(input))
	run := evalValue[replayStateTelemetryRun](t, ctx, expr)
	if run.Error != "" {
		t.Fatalf("fetchTelemetry threw: %s", run.Error)
	}
	return run
}

func replayStateParseRequest(t *testing.T, call replayStateFetchCall, path string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(call.URL)
	if err != nil {
		t.Fatalf("parse request URL %q: %v", call.URL, err)
	}
	if parsed.Path != path {
		t.Errorf("request path = %q, want %q", parsed.Path, path)
	}
	if call.Method != http.MethodGet {
		t.Errorf("request method = %q, want GET", call.Method)
	}
	if call.Cache != "no-store" {
		t.Errorf("request cache = %q, want no-store", call.Cache)
	}
	return parsed
}

func replayStateMillis(t *testing.T, value string) int64 {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse time %q: %v", value, err)
	}
	return parsed.UnixMilli()
}

func replayStateExpectFailure(t *testing.T, run replayStateLoadRun, state, detail string, projects []string) {
	t.Helper()
	ins := run.Inspection
	if ins.Ok {
		t.Fatalf("loadReplay result is ok, want state %s", state)
	}
	if ins.State != state {
		t.Errorf("state = %q, want %q", ins.State, state)
	}
	if ins.Detail != detail {
		t.Errorf("detail = %q, want %q", ins.Detail, detail)
	}
	if !slices.Equal(ins.Projects, projects) {
		t.Errorf("projects = %v, want %v", ins.Projects, projects)
	}
	if ins.HasModel {
		t.Error("loadReplay failure result has a model")
	}
	if want := []string{"detail", "ok", "projects", "state"}; !slices.Equal(ins.RawKeys, want) {
		t.Errorf("failure result keys = %v, want %v", ins.RawKeys, want)
	}
}

// TestReplayQueryParseSearchAndBuildSearch checks URL query decoding and
// encoding and the omission of empty values.
func TestReplayQueryParseSearchAndBuildSearch(t *testing.T) {
	ctx := openReplayStatePage(t)
	encodedFull := "project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00"
	full := replayStateSearch{
		Project: "example/app",
		From:    "2026-12-17T10:00:00+08:00",
		To:      "2026-12-17T18:00:00+08:00",
	}

	for _, search := range []string{encodedFull, "?" + encodedFull} {
		if got := evalReplayStateFn[replayStateSearch](t, ctx, "parseSearch", search); got != full {
			t.Errorf("parseSearch(%q) = %+v, want %+v", search, got, full)
		}
	}
	if got := evalReplayStateFn[replayStateSearch](t, ctx, "parseSearch", ""); got != (replayStateSearch{}) {
		t.Errorf("parseSearch(empty) = %+v, want empty", got)
	}
	mixed := "?project=example%2Fapp&extra=1&from=&to=2026-12-17T18%3A00%3A00%2B08%3A00"
	wantMixed := replayStateSearch{Project: "example/app", To: "2026-12-17T18:00:00+08:00"}
	if got := evalReplayStateFn[replayStateSearch](t, ctx, "parseSearch", mixed); got != wantMixed {
		t.Errorf("parseSearch(%q) = %+v, want %+v", mixed, got, wantMixed)
	}

	buildCases := []struct {
		name  string
		query any
		want  string
	}{
		{"full", map[string]any{"project": full.Project, "from": full.From, "to": full.To}, encodedFull},
		{"project only", map[string]any{"project": "example/app", "from": "", "to": ""}, "project=example%2Fapp"},
		{"from only", map[string]any{"project": "", "from": full.From, "to": ""}, "from=2026-12-17T10%3A00%3A00%2B08%3A00"},
		{"to only", map[string]any{"project": "", "from": "", "to": full.To}, "to=2026-12-17T18%3A00%3A00%2B08%3A00"},
		{"all empty", map[string]any{"project": "", "from": "", "to": ""}, ""},
		{"missing keys", map[string]any{}, ""},
		{"null values", map[string]any{"project": nil, "from": nil, "to": nil}, ""},
		{"null query", nil, ""},
	}
	for _, tc := range buildCases {
		if got := evalReplayStateFn[string](t, ctx, "buildSearch", tc.query); got != tc.want {
			t.Errorf("buildSearch(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}

	special := replayStateSearch{
		Project: "example/app + more",
		From:    "2026-12-17T10:00:00.123+08:00",
		To:      "2026-12-17T18:00:00+08:00",
	}
	encodedSpecial := evalReplayStateFn[string](t, ctx, "buildSearch", map[string]any{
		"project": special.Project,
		"from":    special.From,
		"to":      special.To,
	})
	if got := evalReplayStateFn[replayStateSearch](t, ctx, "parseSearch", "?"+encodedSpecial); got != special {
		t.Errorf("parseSearch(buildSearch(%+v)) = %+v", special, got)
	}

	dateQuery := evalValue[string](t, ctx, `(async () => window.__replayState.buildSearch({from: new Date("2026-12-17T02:00:00.000Z")}))()`)
	if want := "from=2026-12-17T02%3A00%3A00.000Z"; dateQuery != want {
		t.Errorf("buildSearch(Date) = %q, want %q", dateQuery, want)
	}
}

// TestReplayQueryQuickRange checks the last 1, 7 and 31 days derived from now
// and RangeError on invalid times or days.
func TestReplayQueryQuickRange(t *testing.T) {
	ctx := openReplayStatePage(t)
	nowISO := "2026-12-19T12:00:00.000Z"
	now, err := time.Parse(time.RFC3339Nano, nowISO)
	if err != nil {
		t.Fatalf("parse now: %v", err)
	}
	cases := []struct {
		days int
		from string
	}{
		{1, "2026-12-18T12:00:00.000Z"},
		{7, "2026-12-12T12:00:00.000Z"},
		{31, "2026-11-18T12:00:00.000Z"},
	}
	for _, tc := range cases {
		expr := fmt.Sprintf(
			`(async () => window.__replayState.quickRange(new Date(%s), %d))()`,
			jsLiteral(nowISO), tc.days,
		)
		got := evalValue[replayStateRange](t, ctx, expr)
		want := replayStateRange{From: tc.from, To: nowISO}
		if got != want {
			t.Errorf("quickRange(%d days) = %+v, want %+v", tc.days, got, want)
		}
		from, err := time.Parse(time.RFC3339Nano, got.From)
		if err != nil {
			t.Errorf("quickRange(%d days) from %q is not RFC 3339: %v", tc.days, got.From, err)
			continue
		}
		to, err := time.Parse(time.RFC3339Nano, got.To)
		if err != nil {
			t.Errorf("quickRange(%d days) to %q is not RFC 3339: %v", tc.days, got.To, err)
			continue
		}
		if wantSpan := time.Duration(tc.days) * 24 * time.Hour; to.Sub(from) != wantSpan {
			t.Errorf("quickRange(%d days) span = %v, want %v", tc.days, to.Sub(from), wantSpan)
		}
		if to.Sub(now) != 0 {
			t.Errorf("quickRange(%d days) to = %v, want now %v", tc.days, to, now)
		}
	}

	withOffset := evalReplayStateFn[replayStateRange](t, ctx, "quickRange", "2026-12-19T20:00:00+08:00", 7)
	wantOffset := replayStateRange{From: "2026-12-12T12:00:00.000Z", To: "2026-12-19T12:00:00.000Z"}
	if withOffset != wantOffset {
		t.Errorf("quickRange(offset string, 7 days) = %+v, want %+v", withOffset, wantOffset)
	}

	invalidCases := []struct {
		name string
		expr string
	}{
		{"invalid Date", `window.__replayState.quickRange(new Date("bad"), 7)`},
		{"unparseable string", `window.__replayState.quickRange("not-a-time", 7)`},
		{"zero days", `window.__replayState.quickRange("2026-12-19T12:00:00.000Z", 0)`},
		{"negative days", `window.__replayState.quickRange("2026-12-19T12:00:00.000Z", -1)`},
		{"NaN days", `window.__replayState.quickRange("2026-12-19T12:00:00.000Z", NaN)`},
		{"Infinity days", `window.__replayState.quickRange("2026-12-19T12:00:00.000Z", Infinity)`},
	}
	for _, tc := range invalidCases {
		expr := fmt.Sprintf(`(async () => {
			try {
				%s;
				return "no error";
			} catch (error) {
				return error instanceof RangeError ? "RangeError" : "other: " + String(error);
			}
		})()`, tc.expr)
		if got := evalValue[string](t, ctx, expr); got != "RangeError" {
			t.Errorf("quickRange(%s) error = %q, want RangeError", tc.name, got)
		}
	}
}

// TestReplayPagingMergesEventsAndSessions checks event and session continuation
// requests, complete order-preserving merging, and first-page-only fields.
func TestReplayPagingMergesEventsAndSessions(t *testing.T) {
	ctx := openReplayStatePage(t)
	first := replayStateSample(t, "state-first")
	query := map[string]any{
		"project": "example/app",
		"from":    first["from"],
		"to":      first["to"],
	}
	steps := []map[string]any{
		replayStateOKStep(first),
		replayStateOKStep(replayStateSample(t, "state-events-2")),
		replayStateOKStep(replayStateSample(t, "state-events-3")),
		replayStateOKStep(replayStateSample(t, "state-sessions-2")),
		replayStateOKStep(replayStateSample(t, "state-sessions-3")),
	}
	run := runReplayStateLoad(t, ctx, query, steps)
	ins := run.Inspection
	if !ins.Ok || !ins.HasModel || ins.Model == nil {
		t.Fatalf("loadReplay result = %+v, want ok model", ins)
	}
	if want := []string{"model", "ok"}; !slices.Equal(ins.RawKeys, want) {
		t.Errorf("success result keys = %v, want %v", ins.RawKeys, want)
	}

	model := ins.Model
	wantModelKeys := []string{
		"anomalies", "bucketSeconds", "decisions", "drops", "events", "from",
		"gaps", "initial", "items", "now", "pendings", "projects", "rawSince",
		"sessions", "to", "waits",
	}
	if !slices.Equal(model.ModelKeys, wantModelKeys) {
		t.Errorf("model keys = %v, want %v", model.ModelKeys, wantModelKeys)
	}
	if !model.NowIsDate || model.NowMs != replayStateMillis(t, "2026-12-17T18:00:00+08:00") {
		t.Errorf("model.now = date %v ms %d, want first page now", model.NowIsDate, model.NowMs)
	}
	if !model.FromIsDate || model.FromMs != replayStateMillis(t, "2026-12-17T10:00:00+08:00") {
		t.Errorf("model.from = date %v ms %d, want 10:00+08:00", model.FromIsDate, model.FromMs)
	}
	if !model.ToIsDate || model.ToMs != replayStateMillis(t, "2026-12-17T18:00:00+08:00") {
		t.Errorf("model.to = date %v ms %d, want 18:00+08:00", model.ToIsDate, model.ToMs)
	}
	if !model.RawSinceIsDate || model.RawSinceMs != replayStateMillis(t, "2026-09-19T15:00:00+08:00") {
		t.Errorf("model.rawSince = date %v ms %d, want 2026-09-19T15:00+08:00", model.RawSinceIsDate, model.RawSinceMs)
	}
	if model.BucketSeconds != 60 {
		t.Errorf("model.bucketSeconds = %v, want 60", model.BucketSeconds)
	}
	if want := []string{"example/app", "example/lib"}; !slices.Equal(model.Projects, want) {
		t.Errorf("model.projects = %v, want %v", model.Projects, want)
	}
	if !model.ItemsIsMap {
		t.Error("model.items is not a Map")
	}
	if want := []int64{1, 2}; !slices.Equal(model.ItemIDs, want) {
		t.Errorf("model.items keys = %v, want %v", model.ItemIDs, want)
	}
	if want := []string{"Unit one", "Unit two"}; !slices.Equal(model.ItemTitles, want) {
		t.Errorf("model.items titles = %v, want %v", model.ItemTitles, want)
	}
	if want := []int64{101, 102, 103, 104, 105}; !slices.Equal(model.EventIDs, want) {
		t.Errorf("model.events ids = %v, want %v", model.EventIDs, want)
	}
	if len(model.Events) != 5 {
		t.Errorf("model.events count = %d, want 5", len(model.Events))
	}
	if len(model.Events) > 3 && model.Events[3]["backfilled"] != true {
		t.Errorf("fourth event backfilled = %v, want true", model.Events[3]["backfilled"])
	}
	if want := []string{"architect-a", "engineer-1", "engineer-2", "engineer-3", "engineer-4"}; !slices.Equal(model.SessionNames, want) {
		t.Errorf("model.sessions names = %v, want %v", model.SessionNames, want)
	}
	if len(model.Sessions) != 5 {
		t.Errorf("model.sessions count = %d, want 5", len(model.Sessions))
	}
	if len(model.Sessions) > 1 {
		buckets, ok := model.Sessions[1]["buckets"].([]any)
		if !ok || len(buckets) != 1 {
			t.Errorf("first-page session buckets = %v, want one bucket", model.Sessions[1]["buckets"])
		}
	}
	if len(model.Initial) != 1 || model.Initial[0]["status"] != "submitted" || model.Initial[0]["rework"] != true {
		t.Errorf("model.initial = %+v, want first-page submitted rework state", model.Initial)
	}
	if len(model.Waits) != 1 || model.Waits[0]["reason"] != "waiting for a load slot" {
		t.Errorf("model.waits = %+v, want first-page wait", model.Waits)
	}
	if len(model.Pendings) != 1 || model.Pendings[0]["question"] != "Deploy to the test environment?" {
		t.Errorf("model.pendings = %+v, want first-page pending", model.Pendings)
	}
	if len(model.Decisions) != 1 || model.Decisions[0]["choice"] != "Deploy" {
		t.Errorf("model.decisions = %+v, want first-page decision", model.Decisions)
	}
	if len(model.Anomalies) != 1 || model.Anomalies[0]["text"] != "issue 5 is missing" {
		t.Errorf("model.anomalies = %+v, want first-page anomaly", model.Anomalies)
	}
	if len(model.Gaps) != 1 || model.Gaps[0]["from"] != "2026-12-17T15:49:00+08:00" || model.Gaps[0]["to"] != "2026-12-17T16:52:00+08:00" {
		t.Errorf("model.gaps = %+v, want first-page gap", model.Gaps)
	}
	if len(model.Drops) != 1 || model.Drops[0]["day"] != "2026-12-17" || model.Drops[0]["reason"] != "malformed" || model.Drops[0]["count"] != float64(3) {
		t.Errorf("model.drops = %+v, want first-page drop", model.Drops)
	}

	baseQuery := "project=example%2Fapp&from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00"
	cursor1 := `{"display_at":"2026-12-17T10:30:00+08:00","id":102}`
	cursor2 := `{"display_at":"2026-12-17T14:30:00+08:00","id":104}`
	wantURLs := []string{
		"/api/v1/replay?" + baseQuery,
		"/api/v1/replay?" + baseQuery + "&after=" + url.QueryEscape(cursor1),
		"/api/v1/replay?" + baseQuery + "&after=" + url.QueryEscape(cursor2),
		"/api/v1/replay?" + baseQuery + "&sessions_after=" + url.QueryEscape("engineer-2"),
		"/api/v1/replay?" + baseQuery + "&sessions_after=" + url.QueryEscape("engineer-4"),
	}
	if len(run.Requests) != len(wantURLs) {
		t.Fatalf("request count = %d, want %d: %+v", len(run.Requests), len(wantURLs), run.Requests)
	}
	for i, want := range wantURLs {
		call := run.Requests[i]
		replayStateParseRequest(t, call, "/api/v1/replay")
		if call.URL != want {
			t.Errorf("request %d URL = %q, want %q", i, call.URL, want)
		}
	}
	for i, call := range run.Requests {
		parsed := replayStateParseRequest(t, call, "/api/v1/replay")
		values := parsed.Query()
		if values.Has("after") && values.Has("sessions_after") {
			t.Errorf("request %d has both after and sessions_after: %s", i, call.URL)
		}
		if values.Get("project") != "example/app" {
			t.Errorf("request %d project = %q, want example/app", i, values.Get("project"))
		}
		if values.Get("from") != "2026-12-17T10:00:00+08:00" || values.Get("to") != "2026-12-17T18:00:00+08:00" {
			t.Errorf("request %d range = %q..%q", i, values.Get("from"), values.Get("to"))
		}
	}
}

// TestReplayPagingExplicitRangeUsesFirstPageResponse checks that continuation
// requests use the first-page response range text when the query gives an
// explicit range in another offset, and that a continuation response with a
// different range instant is stale.
func TestReplayPagingExplicitRangeUsesFirstPageResponse(t *testing.T) {
	ctx := openReplayStatePage(t)
	projects := []string{"example/app", "example/lib"}
	first := replayStateSample(t, "state-first")
	responseFrom := first["from"].(string)
	responseTo := first["to"].(string)
	query := map[string]any{
		"project": "example/app",
		"from":    "2026-12-17T02:00:00Z",
		"to":      "2026-12-17T10:00:00Z",
	}

	t.Run("successful paging", func(t *testing.T) {
		steps := []map[string]any{
			replayStateOKStep(replayStateSample(t, "state-first")),
			replayStateOKStep(replayStateSample(t, "state-events-2")),
			replayStateOKStep(replayStateSample(t, "state-events-3")),
			replayStateOKStep(replayStateSample(t, "state-sessions-2")),
			replayStateOKStep(replayStateSample(t, "state-sessions-3")),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		ins := run.Inspection
		if !ins.Ok || !ins.HasModel || ins.Model == nil {
			t.Fatalf("loadReplay result = %+v, want ok model", ins)
		}
		if ins.Model.FromMs != replayStateMillis(t, responseFrom) || ins.Model.ToMs != replayStateMillis(t, responseTo) {
			t.Errorf("model range = %d..%d, want first-page %s..%s", ins.Model.FromMs, ins.Model.ToMs, responseFrom, responseTo)
		}
		if want := []int64{101, 102, 103, 104, 105}; !slices.Equal(ins.Model.EventIDs, want) {
			t.Errorf("merged event ids = %v, want %v", ins.Model.EventIDs, want)
		}
		if want := []string{"architect-a", "engineer-1", "engineer-2", "engineer-3", "engineer-4"}; !slices.Equal(ins.Model.SessionNames, want) {
			t.Errorf("merged sessions = %v, want %v", ins.Model.SessionNames, want)
		}

		continuationBase := "project=example%2Fapp&from=" + url.QueryEscape(responseFrom) + "&to=" + url.QueryEscape(responseTo)
		cursor1 := `{"display_at":"2026-12-17T10:30:00+08:00","id":102}`
		cursor2 := `{"display_at":"2026-12-17T14:30:00+08:00","id":104}`
		wantURLs := []string{
			"/api/v1/replay?project=example%2Fapp&from=2026-12-17T02%3A00%3A00Z&to=2026-12-17T10%3A00%3A00Z",
			"/api/v1/replay?" + continuationBase + "&after=" + url.QueryEscape(cursor1),
			"/api/v1/replay?" + continuationBase + "&after=" + url.QueryEscape(cursor2),
			"/api/v1/replay?" + continuationBase + "&sessions_after=" + url.QueryEscape("engineer-2"),
			"/api/v1/replay?" + continuationBase + "&sessions_after=" + url.QueryEscape("engineer-4"),
		}
		if len(run.Requests) != len(wantURLs) {
			t.Fatalf("request count = %d, want %d: %+v", len(run.Requests), len(wantURLs), run.Requests)
		}
		for i, want := range wantURLs {
			call := run.Requests[i]
			parsed := replayStateParseRequest(t, call, "/api/v1/replay")
			if call.URL != want {
				t.Errorf("request %d URL = %q, want %q", i, call.URL, want)
			}
			if i == 0 {
				if parsed.Query().Get("from") != "2026-12-17T02:00:00Z" || parsed.Query().Get("to") != "2026-12-17T10:00:00Z" {
					t.Errorf("first request range = %q..%q, want explicit query range", parsed.Query().Get("from"), parsed.Query().Get("to"))
				}
				continue
			}
			if got := parsed.Query().Get("from"); got != responseFrom {
				t.Errorf("request %d from = %q, want first-page response %q", i, got, responseFrom)
			}
			if got := parsed.Query().Get("to"); got != responseTo {
				t.Errorf("request %d to = %q, want first-page response %q", i, got, responseTo)
			}
		}
	})

	t.Run("event continuation range differs", func(t *testing.T) {
		firstPage := replayStateSample(t, "state-first")
		firstPage["sessions_next"] = nil
		page := replayStateSample(t, "state-events-2")
		page["from"] = "2026-12-17T10:00:05+08:00"
		page["next"] = nil
		steps := []map[string]any{
			replayStateOKStep(firstPage),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("from"); got != responseFrom {
			t.Errorf("continuation from = %q, want %q", got, responseFrom)
		}
		if got := second.Query().Get("to"); got != responseTo {
			t.Errorf("continuation to = %q, want %q", got, responseTo)
		}
	})

	t.Run("session continuation range differs", func(t *testing.T) {
		firstPage := replayStateSample(t, "state-first")
		firstPage["next"] = nil
		page := replayStateSample(t, "state-sessions-2")
		page["to"] = "2026-12-17T18:00:05+08:00"
		page["sessions_next"] = nil
		steps := []map[string]any{
			replayStateOKStep(firstPage),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("from"); got != responseFrom {
			t.Errorf("continuation from = %q, want %q", got, responseFrom)
		}
		if got := second.Query().Get("to"); got != responseTo {
			t.Errorf("continuation to = %q, want %q", got, responseTo)
		}
	})
}

// TestReplayPagingDefaultRange checks that continuation requests carry the
// time range resolved by the first page when the URL omits from and/or to, and
// that merged events and sessions stay within that range.
func TestReplayPagingDefaultRange(t *testing.T) {
	ctx := openReplayStatePage(t)
	first := replayStateSample(t, "state-first")
	firstFrom := first["from"].(string)
	firstTo := first["to"].(string)
	fromMs := replayStateMillis(t, firstFrom)
	toMs := replayStateMillis(t, firstTo)

	cases := []struct {
		name  string
		query map[string]any
		first string
	}{
		{
			name:  "both omitted",
			query: map[string]any{"project": "example/app"},
			first: "/api/v1/replay?project=example%2Fapp",
		},
		{
			name:  "from omitted",
			query: map[string]any{"project": "example/app", "to": firstTo},
			first: "/api/v1/replay?project=example%2Fapp&to=" + url.QueryEscape(firstTo),
		},
		{
			name:  "to omitted",
			query: map[string]any{"project": "example/app", "from": firstFrom},
			first: "/api/v1/replay?project=example%2Fapp&from=" + url.QueryEscape(firstFrom),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := []map[string]any{
				replayStateOKStep(replayStateSample(t, "state-first")),
				replayStateOKStep(replayStateSample(t, "state-events-2")),
				replayStateOKStep(replayStateSample(t, "state-events-3")),
				replayStateOKStep(replayStateSample(t, "state-sessions-2")),
				replayStateOKStep(replayStateSample(t, "state-sessions-3")),
			}
			run := runReplayStateLoad(t, ctx, tc.query, steps)
			ins := run.Inspection
			if !ins.Ok || !ins.HasModel || ins.Model == nil {
				t.Fatalf("loadReplay result = %+v, want ok model", ins)
			}
			model := ins.Model
			if model.FromMs != fromMs || model.ToMs != toMs {
				t.Errorf("model range = %d..%d, want first-page %d..%d", model.FromMs, model.ToMs, fromMs, toMs)
			}

			baseQuery := "project=example%2Fapp&from=" + url.QueryEscape(firstFrom) + "&to=" + url.QueryEscape(firstTo)
			cursor1 := `{"display_at":"2026-12-17T10:30:00+08:00","id":102}`
			cursor2 := `{"display_at":"2026-12-17T14:30:00+08:00","id":104}`
			wantURLs := []string{
				tc.first,
				"/api/v1/replay?" + baseQuery + "&after=" + url.QueryEscape(cursor1),
				"/api/v1/replay?" + baseQuery + "&after=" + url.QueryEscape(cursor2),
				"/api/v1/replay?" + baseQuery + "&sessions_after=" + url.QueryEscape("engineer-2"),
				"/api/v1/replay?" + baseQuery + "&sessions_after=" + url.QueryEscape("engineer-4"),
			}
			if len(run.Requests) != len(wantURLs) {
				t.Fatalf("request count = %d, want %d: %+v", len(run.Requests), len(wantURLs), run.Requests)
			}
			for i, want := range wantURLs {
				call := run.Requests[i]
				replayStateParseRequest(t, call, "/api/v1/replay")
				if call.URL != want {
					t.Errorf("request %d URL = %q, want %q", i, call.URL, want)
				}
			}

			if want := []int64{101, 102, 103, 104, 105}; !slices.Equal(model.EventIDs, want) {
				t.Errorf("merged event ids = %v, want %v", model.EventIDs, want)
			}
			for _, event := range model.Events {
				at, ok := event["display_at"].(string)
				if !ok {
					t.Fatalf("event %v has no display_at: %+v", event["id"], event)
				}
				if ms := replayStateMillis(t, at); ms < fromMs || ms > toMs {
					t.Errorf("event %v display_at %s outside first-page range %s..%s", event["id"], at, firstFrom, firstTo)
				}
			}
			wantSessions := []string{"architect-a", "engineer-1", "engineer-2", "engineer-3", "engineer-4"}
			if !slices.Equal(model.SessionNames, wantSessions) {
				t.Errorf("merged sessions = %v, want %v", model.SessionNames, wantSessions)
			}
			for _, session := range model.Sessions {
				buckets, ok := session["buckets"].([]any)
				if !ok {
					t.Fatalf("session %v buckets are not a list: %+v", session["session"], session)
				}
				for _, raw := range buckets {
					bucket, ok := raw.(map[string]any)
					if !ok {
						t.Fatalf("session %v bucket is not an object: %+v", session["session"], raw)
					}
					start, ok := bucket["start"].(string)
					if !ok {
						t.Fatalf("session %v bucket has no start: %+v", session["session"], bucket)
					}
					if ms := replayStateMillis(t, start); ms < fromMs || ms > toMs {
						t.Errorf("session %v bucket start %s outside first-page range %s..%s", session["session"], start, firstFrom, firstTo)
					}
				}
			}
		})
	}
}

// TestReplayPagingContinuationRangeMismatch checks that a continuation
// response whose from or to is missing, unparseable or differs from the
// first-page range is stale.
func TestReplayPagingContinuationRangeMismatch(t *testing.T) {
	ctx := openReplayStatePage(t)
	projects := []string{"example/app", "example/lib"}
	query := map[string]any{"project": "example/app"}
	wantFrom := "2026-12-17T10:00:00+08:00"
	wantTo := "2026-12-17T18:00:00+08:00"
	expectContinuationRange := func(t *testing.T, run replayStateLoadRun) {
		t.Helper()
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("from"); got != wantFrom {
			t.Errorf("continuation from = %q, want %q", got, wantFrom)
		}
		if got := second.Query().Get("to"); got != wantTo {
			t.Errorf("continuation to = %q, want %q", got, wantTo)
		}
	}

	t.Run("event continuation from differs", func(t *testing.T) {
		first := replayStateSample(t, "state-first")
		first["sessions_next"] = nil
		page := replayStateSample(t, "state-events-2")
		page["from"] = "2026-12-17T10:00:05+08:00"
		page["next"] = nil
		steps := []map[string]any{
			replayStateOKStep(first),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("from"); got != wantFrom {
			t.Errorf("continuation from = %q, want %q", got, wantFrom)
		}
		if got := second.Query().Get("to"); got != wantTo {
			t.Errorf("continuation to = %q, want %q", got, wantTo)
		}
	})

	t.Run("session continuation to differs", func(t *testing.T) {
		first := replayStateSample(t, "state-first")
		first["next"] = nil
		page := replayStateSample(t, "state-sessions-2")
		page["to"] = "2026-12-17T18:00:05+08:00"
		page["sessions_next"] = nil
		steps := []map[string]any{
			replayStateOKStep(first),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("from"); got != wantFrom {
			t.Errorf("continuation from = %q, want %q", got, wantFrom)
		}
		if got := second.Query().Get("to"); got != wantTo {
			t.Errorf("continuation to = %q, want %q", got, wantTo)
		}
	})

	t.Run("event continuation without range", func(t *testing.T) {
		first := replayStateSample(t, "state-first")
		first["sessions_next"] = nil
		page := replayStateSample(t, "state-events-2")
		delete(page, "from")
		delete(page, "to")
		page["next"] = nil
		steps := []map[string]any{
			replayStateOKStep(first),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		expectContinuationRange(t, run)
	})

	t.Run("event continuation from unparseable", func(t *testing.T) {
		first := replayStateSample(t, "state-first")
		first["sessions_next"] = nil
		page := replayStateSample(t, "state-events-2")
		page["from"] = "not-a-time"
		page["next"] = nil
		steps := []map[string]any{
			replayStateOKStep(first),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		expectContinuationRange(t, run)
	})

	t.Run("event continuation to unparseable", func(t *testing.T) {
		first := replayStateSample(t, "state-first")
		first["sessions_next"] = nil
		page := replayStateSample(t, "state-events-2")
		page["to"] = "not-a-time"
		page["next"] = nil
		steps := []map[string]any{
			replayStateOKStep(first),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		expectContinuationRange(t, run)
	})

	t.Run("session continuation without range", func(t *testing.T) {
		first := replayStateSample(t, "state-first")
		first["next"] = nil
		page := replayStateSample(t, "state-sessions-2")
		delete(page, "from")
		delete(page, "to")
		page["sessions_next"] = nil
		steps := []map[string]any{
			replayStateOKStep(first),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		expectContinuationRange(t, run)
	})
}

// TestReplayStateContinuationFailures checks stale classification for
// continuation failures and non-advancing cursors.
func TestReplayStateContinuationFailures(t *testing.T) {
	ctx := openReplayStatePage(t)
	projects := []string{"example/app", "example/lib"}
	internalDetail := "Internal service error; the ledger was not changed"
	cursor1 := `{"display_at":"2026-12-17T10:30:00+08:00","id":102}`
	firstFrom := "2026-12-17T10:00:00+08:00"
	firstTo := "2026-12-17T18:00:00+08:00"

	first := func() map[string]any { return replayStateSample(t, "state-first") }
	events2 := func() map[string]any { return replayStateSample(t, "state-events-2") }
	events3 := func() map[string]any { return replayStateSample(t, "state-events-3") }
	eventsQuery := func() map[string]any {
		doc := first()
		return map[string]any{"project": "example/app", "from": doc["from"], "to": doc["to"]}
	}

	t.Run("event continuation error", func(t *testing.T) {
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateProblemStep(http.StatusInternalServerError, replayStateSample(t, "state-internal-error")),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", internalDetail, projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("after"); got != cursor1 {
			t.Errorf("continuation after = %q, want %q", got, cursor1)
		}
		if second.Query().Has("sessions_after") {
			t.Error("event continuation request has sessions_after")
		}
	})

	t.Run("event continuation network failure", func(t *testing.T) {
		steps := []map[string]any{
			replayStateOKStep(first()),
			{"networkError": true},
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
	})

	t.Run("event continuation malformed response", func(t *testing.T) {
		bad := map[string]any{"now": "2026-12-17T18:00:00+08:00", "from": "2026-12-17T10:00:00+08:00", "to": "2026-12-17T18:00:00+08:00", "events": "none", "next": nil}
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateOKStep(bad),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
	})

	t.Run("event cursor does not advance", func(t *testing.T) {
		page := events3()
		page["next"] = first()["next"]
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("after"); got != cursor1 {
			t.Errorf("continuation after = %q, want %q", got, cursor1)
		}
	})

	t.Run("event cursor cycle", func(t *testing.T) {
		cursorB := map[string]any{"display_at": "2026-12-17T11:30:00+08:00", "id": 200}
		page2 := events3()
		page2["next"] = cursorB
		page3 := events3()
		page3["next"] = first()["next"]
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateOKStep(page2),
			replayStateOKStep(page3),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 3 {
			t.Fatalf("request count = %d, want 3", len(run.Requests))
		}
	})

	t.Run("event page with next but no events", func(t *testing.T) {
		page := map[string]any{
			"now":    "2026-12-17T18:00:05+08:00",
			"from":   "2026-12-17T10:00:00+08:00",
			"to":     "2026-12-17T18:00:00+08:00",
			"events": []any{},
			"next":   map[string]any{"display_at": "2026-12-17T11:00:00+08:00", "id": 900},
		}
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
	})

	t.Run("first page object sessions cursor", func(t *testing.T) {
		page := first()
		page["next"] = nil
		page["sessions_next"] = map[string]any{"session": "engineer-2"}
		terminal := map[string]any{
			"now":           "2026-12-17T18:00:05+08:00",
			"from":          firstFrom,
			"to":            firstTo,
			"sessions":      []any{},
			"sessions_next": nil,
		}
		steps := []map[string]any{
			replayStateOKStep(page),
			replayStateOKStep(terminal),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
	})

	t.Run("session continuation object cursor", func(t *testing.T) {
		firstPage := first()
		firstPage["next"] = nil
		page := replayStateSample(t, "state-sessions-2")
		page["sessions_next"] = map[string]any{"session": "engineer-4"}
		terminal := map[string]any{
			"now":           "2026-12-17T18:00:20+08:00",
			"from":          firstFrom,
			"to":            firstTo,
			"sessions":      []any{},
			"sessions_next": nil,
		}
		steps := []map[string]any{
			replayStateOKStep(firstPage),
			replayStateOKStep(page),
			replayStateOKStep(terminal),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("sessions_after"); got != "engineer-2" {
			t.Errorf("session continuation sessions_after = %q, want engineer-2", got)
		}
	})

	t.Run("session page with next but no sessions", func(t *testing.T) {
		firstPage := first()
		firstPage["next"] = nil
		page := map[string]any{
			"now":           "2026-12-17T18:00:15+08:00",
			"from":          firstFrom,
			"to":            firstTo,
			"sessions":      []any{},
			"sessions_next": "engineer-3",
		}
		terminal := map[string]any{
			"now":           "2026-12-17T18:00:20+08:00",
			"from":          firstFrom,
			"to":            firstTo,
			"sessions":      []any{},
			"sessions_next": nil,
		}
		steps := []map[string]any{
			replayStateOKStep(firstPage),
			replayStateOKStep(page),
			replayStateOKStep(terminal),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay")
		if got := second.Query().Get("sessions_after"); got != "engineer-2" {
			t.Errorf("session continuation sessions_after = %q, want engineer-2", got)
		}
	})

	t.Run("session continuation error after event pages", func(t *testing.T) {
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateOKStep(events2()),
			replayStateOKStep(events3()),
			replayStateProblemStep(http.StatusInternalServerError, replayStateSample(t, "state-internal-error")),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", internalDetail, projects)
		if len(run.Requests) != 4 {
			t.Fatalf("request count = %d, want 4", len(run.Requests))
		}
		for i := 0; i < 3; i++ {
			parsed := replayStateParseRequest(t, run.Requests[i], "/api/v1/replay")
			if parsed.Query().Has("sessions_after") {
				t.Errorf("request %d before session continuation has sessions_after", i)
			}
		}
		fourth := replayStateParseRequest(t, run.Requests[3], "/api/v1/replay")
		if got := fourth.Query().Get("sessions_after"); got != "engineer-2" {
			t.Errorf("session continuation sessions_after = %q, want engineer-2", got)
		}
		if fourth.Query().Has("after") {
			t.Error("session continuation request has after")
		}
	})

	t.Run("session continuation network failure", func(t *testing.T) {
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateOKStep(events2()),
			replayStateOKStep(events3()),
			{"networkError": true},
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 4 {
			t.Fatalf("request count = %d, want 4", len(run.Requests))
		}
	})

	t.Run("session cursor does not advance", func(t *testing.T) {
		page := replayStateSample(t, "state-sessions-2")
		page["sessions_next"] = "engineer-2"
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateOKStep(events2()),
			replayStateOKStep(events3()),
			replayStateOKStep(page),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 4 {
			t.Fatalf("request count = %d, want 4", len(run.Requests))
		}
		fourth := replayStateParseRequest(t, run.Requests[3], "/api/v1/replay")
		if got := fourth.Query().Get("sessions_after"); got != "engineer-2" {
			t.Errorf("session continuation sessions_after = %q, want engineer-2", got)
		}
	})

	t.Run("session cursor cycle", func(t *testing.T) {
		page2 := map[string]any{
			"now":           "2026-12-17T18:00:15+08:00",
			"from":          "2026-12-17T10:00:00+08:00",
			"to":            "2026-12-17T18:00:00+08:00",
			"sessions":      []any{map[string]any{"session": "engineer-2", "buckets": []any{}, "days": []any{}}},
			"sessions_next": "engineer-3",
		}
		page3 := map[string]any{
			"now":           "2026-12-17T18:00:20+08:00",
			"from":          "2026-12-17T10:00:00+08:00",
			"to":            "2026-12-17T18:00:00+08:00",
			"sessions":      []any{map[string]any{"session": "engineer-3", "buckets": []any{}, "days": []any{}}},
			"sessions_next": "engineer-2",
		}
		steps := []map[string]any{
			replayStateOKStep(first()),
			replayStateOKStep(events2()),
			replayStateOKStep(events3()),
			replayStateOKStep(page2),
			replayStateOKStep(page3),
		}
		run := runReplayStateLoad(t, ctx, eventsQuery(), steps)
		replayStateExpectFailure(t, run, "stale", "", projects)
		if len(run.Requests) != 5 {
			t.Fatalf("request count = %d, want 5", len(run.Requests))
		}
	})
}

// TestReplayStateClassifications checks the five failure and empty states with
// the preserved detail and project list.
func TestReplayStateClassifications(t *testing.T) {
	ctx := openReplayStatePage(t)
	projects := []string{"example/app", "example/lib"}
	baseQuery := map[string]any{
		"project": "example/app",
		"from":    "2026-12-17T10:00:00+08:00",
		"to":      "2026-12-17T18:00:00+08:00",
	}

	t.Run("no-project lists available projects", func(t *testing.T) {
		query := map[string]any{"project": "", "from": "2026-12-17T10:00:00+08:00", "to": "2026-12-17T18:00:00+08:00"}
		steps := []map[string]any{
			replayStateProblemStep(http.StatusBadRequest, replayStateSample(t, "state-missing-project")),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "no-project", "project is required", projects)
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
		parsed := replayStateParseRequest(t, run.Requests[0], "/api/v1/replay")
		if parsed.Query().Has("project") {
			t.Errorf("request has project: %s", run.Requests[0].URL)
		}
		if got, want := run.Requests[0].URL,
			"/api/v1/replay?from=2026-12-17T10%3A00%3A00%2B08%3A00&to=2026-12-17T18%3A00%3A00%2B08%3A00"; got != want {
			t.Errorf("request URL = %q, want %q", got, want)
		}
	})

	t.Run("no-projects when missing project lists none", func(t *testing.T) {
		query := map[string]any{"project": "", "from": "", "to": ""}
		steps := []map[string]any{
			replayStateProblemStep(http.StatusBadRequest, replayStateSample(t, "state-no-projects")),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "no-projects", "project is required", []string{})
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
		if got := run.Requests[0].URL; got != "/api/v1/replay" {
			t.Errorf("request URL = %q, want /api/v1/replay", got)
		}
	})

	t.Run("unknown-project", func(t *testing.T) {
		query := map[string]any{"project": "example/missing", "from": "", "to": ""}
		steps := []map[string]any{
			replayStateProblemStep(http.StatusNotFound, replayStateSample(t, "state-unknown-project")),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "unknown-project", "project example/missing is not registered", projects)
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
		parsed := replayStateParseRequest(t, run.Requests[0], "/api/v1/replay")
		if got := parsed.Query().Get("project"); got != "example/missing" {
			t.Errorf("request project = %q, want example/missing", got)
		}
	})

	t.Run("unknown-project with no registered projects", func(t *testing.T) {
		body := replayStateSample(t, "state-unknown-project")
		body["projects"] = []any{}
		query := map[string]any{"project": "example/missing", "from": "", "to": ""}
		steps := []map[string]any{replayStateProblemStep(http.StatusNotFound, body)}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "no-projects", "project example/missing is not registered", []string{})
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
	})

	t.Run("invalid range keeps detail", func(t *testing.T) {
		query := map[string]any{
			"project": "example/app",
			"from":    "2026-11-01T00:00:00+08:00",
			"to":      "2026-12-17T18:00:00+08:00",
		}
		steps := []map[string]any{
			replayStateProblemStep(http.StatusBadRequest, replayStateSample(t, "state-invalid-range")),
		}
		run := runReplayStateLoad(t, ctx, query, steps)
		replayStateExpectFailure(t, run, "invalid", "from and to must be at most 31 days apart", projects)
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
		parsed := replayStateParseRequest(t, run.Requests[0], "/api/v1/replay")
		if got := parsed.Query().Get("project"); got != "example/app" {
			t.Errorf("request project = %q, want example/app", got)
		}
		if got := parsed.Query().Get("from"); got != "2026-11-01T00:00:00+08:00" {
			t.Errorf("request from = %q, want 2026-11-01T00:00:00+08:00", got)
		}
		if got := parsed.Query().Get("to"); got != "2026-12-17T18:00:00+08:00" {
			t.Errorf("request to = %q, want 2026-12-17T18:00:00+08:00", got)
		}
	})

	t.Run("internal error is stale", func(t *testing.T) {
		steps := []map[string]any{
			replayStateProblemStep(http.StatusInternalServerError, replayStateSample(t, "state-internal-error")),
		}
		run := runReplayStateLoad(t, ctx, baseQuery, steps)
		replayStateExpectFailure(t, run, "stale", "Internal service error; the ledger was not changed", []string{})
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
	})

	t.Run("network failure is stale", func(t *testing.T) {
		steps := []map[string]any{{"networkError": true}}
		run := runReplayStateLoad(t, ctx, baseQuery, steps)
		replayStateExpectFailure(t, run, "stale", "", []string{})
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
	})

	t.Run("non-JSON response is stale", func(t *testing.T) {
		steps := []map[string]any{
			{"status": http.StatusBadGateway, "rawBody": "<html>bad gateway</html>", "contentType": "text/html"},
		}
		run := runReplayStateLoad(t, ctx, baseQuery, steps)
		replayStateExpectFailure(t, run, "stale", "", []string{})
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
	})

	t.Run("malformed first page is stale", func(t *testing.T) {
		body := map[string]any{
			"now":      "2026-12-17T18:00:00+08:00",
			"from":     "2026-12-17T10:00:00+08:00",
			"to":       "2026-12-17T18:00:00+08:00",
			"projects": []any{},
		}
		steps := []map[string]any{replayStateOKStep(body)}
		run := runReplayStateLoad(t, ctx, baseQuery, steps)
		replayStateExpectFailure(t, run, "stale", "", []string{})
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
	})
}

// TestReplayTelemetryQueryPagingAndFailure checks telemetry detail pagination
// and its failure results.
func TestReplayTelemetryQueryPagingAndFailure(t *testing.T) {
	ctx := openReplayStatePage(t)
	query := map[string]any{
		"session": "engineer-1",
		"from":    "2026-12-17T14:00:00+08:00",
		"to":      "2026-12-17T14:15:00+08:00",
	}

	t.Run("pages records in order", func(t *testing.T) {
		steps := []map[string]any{
			replayStateOKStep(replayStateSample(t, "state-telemetry-1")),
			replayStateOKStep(replayStateSample(t, "state-telemetry-2")),
			replayStateOKStep(replayStateSample(t, "state-telemetry-3")),
		}
		run := runReplayStateTelemetry(t, ctx, query, steps)
		ins := run.Inspection
		if !ins.Ok {
			t.Fatalf("fetchTelemetry result = %+v, want ok", ins)
		}
		if want := []string{"next", "ok", "records"}; !slices.Equal(ins.Keys, want) {
			t.Errorf("telemetry result keys = %v, want %v", ins.Keys, want)
		}
		if want := []int64{501, 502, 503, 504, 505}; !slices.Equal(ins.RecordIDs, want) {
			t.Errorf("record ids = %v, want %v", ins.RecordIDs, want)
		}
		wantNames := []string{"api_request", "tool_result", "api_error", "tool_result", "api_request"}
		if !slices.Equal(ins.RecordNames, wantNames) {
			t.Errorf("record names = %v, want %v", ins.RecordNames, wantNames)
		}
		if len(ins.Records) != 5 {
			t.Errorf("record count = %d, want 5", len(ins.Records))
		}
		if !ins.NextIsNull || ins.Next != nil {
			t.Errorf("final next = %v (null %v), want null", ins.Next, ins.NextIsNull)
		}
		if len(ins.Records) > 0 {
			attrs, ok := ins.Records[0]["attrs"].(map[string]any)
			if !ok || attrs["model"] != "claude-sonnet" {
				t.Errorf("first record attrs = %v, want model claude-sonnet", ins.Records[0]["attrs"])
			}
		}

		baseQuery := "session=engineer-1&from=2026-12-17T14%3A00%3A00%2B08%3A00&to=2026-12-17T14%3A15%3A00%2B08%3A00"
		cursor1 := `{"at":"2026-12-17T14:10:05+08:00","id":502}`
		cursor2 := `{"at":"2026-12-17T14:10:30+08:00","id":504}`
		wantURLs := []string{
			"/api/v1/replay/telemetry?" + baseQuery,
			"/api/v1/replay/telemetry?" + baseQuery + "&after=" + url.QueryEscape(cursor1),
			"/api/v1/replay/telemetry?" + baseQuery + "&after=" + url.QueryEscape(cursor2),
		}
		if len(run.Requests) != len(wantURLs) {
			t.Fatalf("request count = %d, want %d: %+v", len(run.Requests), len(wantURLs), run.Requests)
		}
		for i, want := range wantURLs {
			call := run.Requests[i]
			replayStateParseRequest(t, call, "/api/v1/replay/telemetry")
			if call.URL != want {
				t.Errorf("request %d URL = %q, want %q", i, call.URL, want)
			}
		}
	})

	t.Run("accepts Date query values", func(t *testing.T) {
		run := evalValue[replayStateTelemetryRun](t, ctx, `(async () => {
			const harness = window.__replayStateFetch([{status: 200, body: {records: [], next: null}}]);
			const result = await window.__replayState.fetchTelemetry({
				session: "engineer-1",
				from: new Date("2026-12-17T06:00:00.000Z"),
				to: new Date("2026-12-17T06:15:00.000Z"),
			}, harness.fetchFn);
			return {
				inspection: window.__replayStateInspectTelemetry(result),
				requests: harness.requests,
			};
		})()`)
		if run.Error != "" {
			t.Fatalf("fetchTelemetry threw: %s", run.Error)
		}
		if !run.Inspection.Ok {
			t.Fatalf("Date query result = %+v, want ok", run.Inspection)
		}
		if len(run.Requests) != 1 {
			t.Fatalf("request count = %d, want 1", len(run.Requests))
		}
		want := "/api/v1/replay/telemetry?session=engineer-1&from=2026-12-17T06%3A00%3A00.000Z&to=2026-12-17T06%3A15%3A00.000Z"
		if run.Requests[0].URL != want {
			t.Errorf("request URL = %q, want %q", run.Requests[0].URL, want)
		}
	})

	failureTests := []struct {
		name   string
		steps  []map[string]any
		detail string
	}{
		{
			name: "first page invalid argument",
			steps: []map[string]any{replayStateProblemStep(http.StatusBadRequest, map[string]any{
				"type": "urn:devflow:invalid-argument", "title": "Bad Request", "status": 400,
				"detail": "from and to must be at most 24 hours apart",
			})},
			detail: "from and to must be at most 24 hours apart",
		},
		{
			name:   "first page network failure",
			steps:  []map[string]any{{"networkError": true}},
			detail: "",
		},
		{
			name:   "first page malformed JSON",
			steps:  []map[string]any{{"status": http.StatusOK, "rawBody": "{", "contentType": "application/json"}},
			detail: "",
		},
		{
			name: "continuation unknown session",
			steps: []map[string]any{
				replayStateOKStep(replayStateSample(t, "state-telemetry-1")),
				replayStateProblemStep(http.StatusNotFound, map[string]any{
					"type": "urn:devflow:unknown-session", "title": "Not Found", "status": 404,
					"detail": "session engineer-1 is not registered",
				}),
			},
			detail: "session engineer-1 is not registered",
		},
		{
			name: "continuation network failure",
			steps: []map[string]any{
				replayStateOKStep(replayStateSample(t, "state-telemetry-1")),
				{"networkError": true},
			},
			detail: "",
		},
		{
			name: "continuation malformed response",
			steps: []map[string]any{
				replayStateOKStep(replayStateSample(t, "state-telemetry-1")),
				replayStateOKStep(map[string]any{"records": "none", "next": nil}),
			},
			detail: "",
		},
		{
			name: "empty continuation page with cursor",
			steps: []map[string]any{
				replayStateOKStep(replayStateSample(t, "state-telemetry-1")),
				replayStateOKStep(map[string]any{
					"records": []any{},
					"next":    map[string]any{"at": "2026-12-17T14:10:30+08:00", "id": 504},
				}),
			},
			detail: "",
		},
		{
			name: "empty first page with cursor",
			steps: []map[string]any{
				replayStateOKStep(map[string]any{
					"records": []any{},
					"next":    map[string]any{"at": "2026-12-17T14:10:05+08:00", "id": 502},
				}),
			},
			detail: "",
		},
	}
	for _, tc := range failureTests {
		t.Run(tc.name, func(t *testing.T) {
			run := runReplayStateTelemetry(t, ctx, query, tc.steps)
			ins := run.Inspection
			if ins.Ok {
				t.Fatalf("fetchTelemetry result is ok, want failure with detail %q", tc.detail)
			}
			if ins.Detail != tc.detail {
				t.Errorf("detail = %q, want %q", ins.Detail, tc.detail)
			}
			if want := []string{"detail", "ok"}; !slices.Equal(ins.Keys, want) {
				t.Errorf("failure keys = %v, want %v", ins.Keys, want)
			}
			if len(run.Requests) != len(tc.steps) {
				t.Errorf("request count = %d, want %d", len(run.Requests), len(tc.steps))
			}
			for _, call := range run.Requests {
				replayStateParseRequest(t, call, "/api/v1/replay/telemetry")
			}
		})
	}

	t.Run("continuation cursor does not advance", func(t *testing.T) {
		first := replayStateSample(t, "state-telemetry-1")
		page := replayStateSample(t, "state-telemetry-3")
		page["next"] = first["next"]
		steps := []map[string]any{
			replayStateOKStep(first),
			replayStateOKStep(page),
		}
		run := runReplayStateTelemetry(t, ctx, query, steps)
		ins := run.Inspection
		if ins.Ok {
			t.Fatal("fetchTelemetry result is ok, want failure for non-advancing cursor")
		}
		if ins.Detail != "" {
			t.Errorf("detail = %q, want empty", ins.Detail)
		}
		if len(run.Requests) != 2 {
			t.Fatalf("request count = %d, want 2", len(run.Requests))
		}
	})

	t.Run("continuation cursor cycle", func(t *testing.T) {
		first := replayStateSample(t, "state-telemetry-1")
		cursorB := `{"at":"2026-12-17T14:10:30+08:00","id":504}`
		page2 := replayStateSample(t, "state-telemetry-3")
		page2["next"] = map[string]any{"at": "2026-12-17T14:10:30+08:00", "id": 504}
		page3 := replayStateSample(t, "state-telemetry-3")
		page3["next"] = first["next"]
		steps := []map[string]any{
			replayStateOKStep(first),
			replayStateOKStep(page2),
			replayStateOKStep(page3),
		}
		run := runReplayStateTelemetry(t, ctx, query, steps)
		if run.Inspection.Ok {
			t.Fatal("fetchTelemetry result is ok, want failure for cursor cycle")
		}
		if len(run.Requests) != 3 {
			t.Fatalf("request count = %d, want 3", len(run.Requests))
		}
		second := replayStateParseRequest(t, run.Requests[1], "/api/v1/replay/telemetry")
		if got := second.Query().Get("after"); got != `{"at":"2026-12-17T14:10:05+08:00","id":502}` {
			t.Errorf("second after = %q", got)
		}
		third := replayStateParseRequest(t, run.Requests[2], "/api/v1/replay/telemetry")
		if got := third.Query().Get("after"); got != cursorB {
			t.Errorf("third after = %q, want %q", got, cursorB)
		}
	})
}
